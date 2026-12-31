package serve

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	piagent "pi-go/pkg/agent"

	"agentlite/internal/control"
	"agentlite/internal/exec"
	"agentlite/internal/project"
	"agentlite/internal/sandboxrun"
)

// DefaultIdleUnload is how long a tenant with no request and no running turn
// stays loaded.
const DefaultIdleUnload = 30 * time.Minute

var uidRE = regexp.MustCompile(`^u-[a-z2-7]{10}$`)

// Tenant is one user's server-side Agent Lite: a control.Headless rooted at
// <data>/users/<uid>/ in isolated data-dir mode, so its setting.json,
// workspace, sessions and databases all live inside that directory. The
// directory is a valid standalone data directory: stop the server and
// `agent-lite --data <data>/users/<uid>` opens it.
type Tenant struct {
	UID string
	Dir string

	h   *control.Headless
	mux http.Handler

	// Guarded by tenantSet.mu.
	inflight int
	lastUsed time.Time
}

// tenantSet loads tenants on first use and unloads them when idle.
type tenantSet struct {
	s *Server

	mu     sync.Mutex
	live   map[string]*Tenant
	locks  map[string]*sync.Mutex // serializes load and unload of one user
	closed bool
}

func newTenantSet(s *Server) *tenantSet {
	return &tenantSet{s: s, live: map[string]*Tenant{}, locks: map[string]*sync.Mutex{}}
}

func (ts *tenantSet) lockFor(uid string) *sync.Mutex {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	l := ts.locks[uid]
	if l == nil {
		l = &sync.Mutex{}
		ts.locks[uid] = l
	}
	return l
}

// open constructs the tenant of uid. Nothing here is shared between users:
// every store the Headless opens is under the user's own directory.
func (ts *tenantSet) open(uid string) (*Tenant, error) {
	if !uidRE.MatchString(uid) {
		return nil, control.ErrInternal("invalid user id")
	}
	dir := filepath.Join(ts.s.dataDir, "users", uid)
	workspace := control.ResolveWorkspaceDir(dir, true)
	envsRoot := filepath.Join(dir, "envs")
	shellReady := ts.s.opts.ServerShell && ts.s.sandbox.Active()
	guard := tenantToolGuardWithRoots([]string{workspace, envsRoot}, shellReady)
	fullGuard := func(sessionID, cwd, tool string, input map[string]any) (bool, string) {
		block, reason := guard(sessionID, cwd, tool, input)
		if block && ts.s.mayReadShared(uid, cwd, tool, input) {
			return false, ""
		}
		return block, reason
	}
	h, err := control.NewHeadless(control.HeadlessOptions{
		DataDir:     dir,
		Isolated:    true,
		FakeAgent:   ts.s.opts.FakeAgent,
		ConfineRoot: workspace,
		ToolGuard:   fullGuard,
		ExtraAllowedRoots: func(sessionID string) []string {
			if ts.s.sandbox == nil {
				return nil
			}
			w, _, err := ts.s.sandbox.EnsureDir(uid, "session:"+sessionID)
			if err != nil || w == "" {
				return nil
			}
			return []string{w}
		},
		CodingTools: func(sessionID, cwd string) []piagent.Tool {
			g := func(tool string, args map[string]any) (bool, string) {
				return fullGuard(sessionID, cwd, tool, args)
			}
			return exec.SandboxedCodingTools(cwd, g, func(ctx context.Context, command string, timeoutSec int) (string, bool, error) {
				return ts.s.sandbox.RunBash(ctx, sandboxrun.RunRequest{
					UID:            uid,
					Scope:          "session:" + sessionID,
					Command:        command,
					CwdOverride:    cwd,
					TimeoutSeconds: timeoutSec,
				})
			})
		},
		ThreadAnchor: func(threadID string) (string, bool) {
			t, err := ts.s.threads.Get(uid, threadID)
			return t.AnchorProject, err == nil && t.AnchorProject != ""
		},
	})
	if err != nil {
		return nil, control.ErrInternal("open tenant: " + err.Error())
	}
	if mem := h.MemoryStore(); mem != nil {
		mem.SetProjectOverlay(project.NewMemberOverlay(ts.s.shared, mem, uid, ts.s.meta.ServerID, func() (project.Actor, error) {
			id, err := ts.s.userIdentity(uid)
			return actorOf(id), err
		}))
	}
	h.SetProjectThreadController(ts.s.newTenantProjectThreadController(uid, dir))
	return &Tenant{
		UID: uid,
		Dir: dir,
		h:   h,
		mux: control.NewMux(h, control.TransportServer),
	}, nil
}

// acquire returns the user's tenant, loading it if needed, and pins it until
// release is called: a pinned tenant is never unloaded.
func (ts *tenantSet) acquire(uid string) (*Tenant, func(), error) {
	l := ts.lockFor(uid)
	l.Lock()
	defer l.Unlock()

	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return nil, nil, control.ErrBusy("the server is shutting down")
	}
	t := ts.live[uid]
	ts.mu.Unlock()

	if t == nil {
		opened, err := ts.open(uid)
		if err != nil {
			return nil, nil, err
		}
		ts.mu.Lock()
		if ts.closed {
			ts.mu.Unlock()
			_ = opened.h.Close()
			return nil, nil, control.ErrBusy("the server is shutting down")
		}
		ts.live[uid] = opened
		ts.mu.Unlock()
		t = opened
	}

	ts.mu.Lock()
	t.inflight++
	t.lastUsed = ts.s.now()
	ts.mu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			ts.mu.Lock()
			t.inflight--
			t.lastUsed = ts.s.now()
			ts.mu.Unlock()
		})
	}
	return t, release, nil
}

// unload closes the user's tenant. Without force it leaves a tenant that is
// serving a request alone. It reports whether a tenant was closed.
func (ts *tenantSet) unload(uid string, force bool) bool {
	return ts.unloadIf(uid, func(t *Tenant) bool { return force || t.inflight == 0 }, nil)
}

// unloadIf closes the tenant when pinned (checked under the set lock) and
// then idle (checked without it, because it may read the tenant) both agree.
func (ts *tenantSet) unloadIf(uid string, pinned func(t *Tenant) bool, idle func(t *Tenant) bool) bool {
	l := ts.lockFor(uid)
	l.Lock()
	defer l.Unlock()

	ts.mu.Lock()
	t := ts.live[uid]
	if t == nil || !pinned(t) {
		ts.mu.Unlock()
		return false
	}
	ts.mu.Unlock()
	// The per-user lock is held, so no request can pin the tenant meanwhile.
	if idle != nil && !idle(t) {
		return false
	}
	ts.mu.Lock()
	delete(ts.live, uid)
	ts.mu.Unlock()
	_ = t.h.Close()
	return true
}

// unloadIdle closes every tenant that had no request for idleFor and has no
// turn running. It returns how many it closed.
func (ts *tenantSet) unloadIdle(idleFor time.Duration) int {
	if idleFor < 0 {
		return 0
	}
	now := ts.s.now()
	ts.mu.Lock()
	var candidates []string
	for uid, t := range ts.live {
		if t.inflight == 0 && now.Sub(t.lastUsed) >= idleFor {
			candidates = append(candidates, uid)
		}
	}
	ts.mu.Unlock()

	closed := 0
	for _, uid := range candidates {
		ok := ts.unloadIf(uid,
			func(t *Tenant) bool { return t.inflight == 0 && ts.s.now().Sub(t.lastUsed) >= idleFor },
			func(t *Tenant) bool {
				// A turn started with wait=false outlives its request.
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				st, err := t.h.Status(ctx)
				return err != nil || !st.Running
			})
		if ok {
			closed++
		}
	}
	return closed
}

func (ts *tenantSet) loaded() []string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := make([]string, 0, len(ts.live))
	for uid := range ts.live {
		out = append(out, uid)
	}
	sort.Strings(out)
	return out
}

// closeAll refuses new tenants and closes the loaded ones.
func (ts *tenantSet) closeAll() {
	ts.mu.Lock()
	ts.closed = true
	all := ts.live
	ts.live = map[string]*Tenant{}
	ts.mu.Unlock()
	for _, t := range all {
		_ = t.h.Close()
	}
}

// LoadedTenants returns the user IDs whose tenant is in memory, sorted.
func (s *Server) LoadedTenants() []string {
	return s.tenants.loaded()
}

// UnloadIdleTenants runs one pass of the idle sweep and returns how many
// tenants it closed. The server runs the same pass on a timer.
func (s *Server) UnloadIdleTenants() int {
	return s.tenants.unloadIdle(s.idleUnload())
}

// TenantDir returns the data directory of a user's tenant.
func (s *Server) TenantDir(uid string) string {
	return filepath.Join(s.dataDir, "users", uid)
}

// handleV1 serves the unchanged control contract from the caller's tenant.
func (s *Server) handleV1(w http.ResponseWriter, r *http.Request) {
	id, err := s.authenticate(r)
	if err != nil {
		writeError(w, err)
		return
	}
	p := strings.TrimSuffix(r.URL.Path, "/")
	if p == "/v1/server" || strings.HasPrefix(p, "/v1/server/") {
		// A tenant is not a device: it neither joins nor hosts servers.
		writeError(w, control.ErrNotFound("unknown endpoint: "+r.Method+" "+p))
		return
	}
	t, release, err := s.tenants.acquire(id.UID)
	if err != nil {
		writeError(w, err)
		return
	}
	defer release()
	t.mux.ServeHTTP(w, r)
}

// ---------- Tool guard ----------

// Deterministic tool errors of a server-side tenant.
const (
	errShellDisabled   = `{"error":"shell_disabled_on_server"}`
	errBgProcDisabled  = `{"error":"bg_proc_disabled_on_server","hint":"use synchronous bash inside the server sandbox"}`
	errPathOutsideDir  = `{"error":"path_outside_server_workspace"}`
)

// tenantToolGuard confines the agent of a server-side tenant.
func tenantToolGuard(workspace string, serverShell bool) func(sessionID, cwd, toolName string, input map[string]any) (bool, string) {
	return tenantToolGuardWithRoots([]string{workspace}, serverShell)
}

func tenantToolGuardWithRoots(roots []string, serverShell bool) func(sessionID, cwd, toolName string, input map[string]any) (bool, string) {
	return func(_ string, cwd, toolName string, input map[string]any) (bool, string) {
		switch strings.ToLower(strings.TrimSpace(toolName)) {
		case "bg_proc_start":
			return true, errBgProcDisabled
		case "bash", "powershell", "shell", "exec", "run_command", "terminal":
			if !serverShell {
				return true, errShellDisabled
			}
			return false, ""
		case "read", "write", "edit", "ls", "find", "grep",
			"read_file", "write_file", "edit_file", "list_dir", "glob", "search", "multi_edit", "patch":
			if !toolPathInsideAny(roots, cwd, input) {
				return true, errPathOutsideDir
			}
		}
		return false, ""
	}
}

func toolPathInside(workspace, cwd string, input map[string]any) bool {
	return toolPathInsideAny([]string{workspace}, cwd, input)
}

func toolPathInsideAny(roots []string, cwd string, input map[string]any) bool {
	p, ok := toolPath(cwd, input)
	if !ok {
		return false
	}
	for _, r := range roots {
		if strings.TrimSpace(r) != "" && control.PathWithin(r, p) {
			return true
		}
	}
	return false
}

func toolPath(cwd string, input map[string]any) (p string, ok bool) {
	raw := ""
	for _, key := range []string{"path", "file_path", "filePath", "target_file", "dir", "directory"} {
		if v, ok := input[key].(string); ok && strings.TrimSpace(v) != "" {
			raw = strings.TrimSpace(v)
			break
		}
	}
	p = strings.TrimPrefix(raw, "@")
	if p == "" {
		p = cwd
	}
	if strings.HasPrefix(p, "~") {
		return "", false // the tools expand it to the home of the server's OS user
	}
	if !filepath.IsAbs(p) {
		if strings.TrimSpace(cwd) == "" {
			return "", false
		}
		p = filepath.Join(cwd, p)
	}
	return p, true
}

// mayReadShared reports whether a tool call reads or searches a Team Project
// that uid is a member of. The server's own files in _meta stay closed, and
// writing goes through the project tools (or deliverable harvesting).
func (s *Server) mayReadShared(uid, cwd, tool string, input map[string]any) bool {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "read", "read_file", "ls", "find", "grep", "list_dir", "glob", "search":
	default:
		return false
	}
	p, ok := toolPath(cwd, input)
	if !ok {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(s.dataDir, "shared"), filepath.Clean(p))
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	parts := strings.SplitN(filepath.ToSlash(rel), "/", 3) // projects/<id>/<file>
	if len(parts) < 2 || !project.TeamProjectID(parts[1]) {
		return false
	}
	pid := parts[1]
	dir, _, err := s.shared.ProjectDir(project.Actor{UID: uid}, pid)
	return err == nil && control.PathWithin(dir, p) && !control.PathWithin(filepath.Join(dir, "_meta"), p)
}

var errServerStopped = errors.New("serve: server is stopped")
