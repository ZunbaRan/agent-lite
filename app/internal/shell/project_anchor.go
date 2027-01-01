package shell

import (
	"context"
	"fmt"
	"os/user"
	"slices"
	"strings"
	"sync"

	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
)

// Anchored project sessions (spec 9.2).
//
// A thread created *for* a project ("进入项目对话", "在工作台打开") is anchored:
// its record names the project, the prompt layout (p2, or p2v for an isolated
// project) and the frozen prefix revision before its backend is spawned, so
// the backend factory can build canonical L1 + frozen L2 as the system prompt.
// A project mounted later onto any thread stays a dynamic mount, exactly as in
// v0.10.1. A record without PromptLayout is a v1 thread and nothing here
// changes how it behaves.

// SessionAnchor is the frozen prompt layout of one session, as the backend
// factory needs it.
type SessionAnchor struct {
	ProjectID string // "" for a v1 session
	Layout    string // promptlayer.LayoutV1 | LayoutP2 | LayoutP2Vault
	PrefixRev string
	Kind      string // "side" | "workbench" | ...
	WorkDir   string // the workbench's bound directory, "" otherwise
}

// Anchored reports whether the session uses one of the project layouts.
func (a SessionAnchor) Anchored() bool {
	return a.ProjectID != "" && a.PrefixRev != "" && promptlayer.IsProjectLayout(a.Layout)
}

// anchorState is per-Shell state kept beside the Shell, like viewsExt.
type anchorState struct {
	mu        sync.Mutex
	reg       *project.LocalRegistry
	regMem    *memory.Store // the store reg was built on
	lastRoute map[string]memory.ProjectRoutingDecision // session ID → last turn's routing decision
}

var (
	anchorExtMu sync.Mutex
	anchorExt   = map[*Shell]*anchorState{}
)

func anchorStateFor(s *Shell) *anchorState {
	anchorExtMu.Lock()
	defer anchorExtMu.Unlock()
	st, ok := anchorExt[s]
	if !ok {
		st = &anchorState{lastRoute: map[string]memory.ProjectRoutingDecision{}}
		anchorExt[s] = st
	}
	return st
}

// localMember is the single member of every local project: this device's user.
func localMember() project.Member {
	m := project.Member{Handle: "me", Role: project.RoleOwner}
	if u, err := user.Current(); err == nil {
		if h := memory.SanitizeSlug(u.Username); h != "" {
			m.Handle = h
		}
	}
	return m
}

// ProjectRegistry returns the project registry of this workspace. It is safe
// to call from any goroutine.
func (s *Shell) ProjectRegistry() *project.LocalRegistry {
	st := anchorStateFor(s)
	var mem *memory.Store
	if s != nil {
		mem = s.mem
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.reg == nil || st.regMem != mem {
		st.regMem = mem
		st.reg = project.NewLocalRegistry(mem, s.shellLocalProjectHooks())
	}
	return st.reg
}

// projectPrefixLayoutEnabled reports the `project-prefix-layout` setting
// (default on). Off restores pure v0.10.1 behaviour for new project threads.
func (s *Shell) projectPrefixLayoutEnabled() bool {
	if s == nil || s.settings == nil {
		return true
	}
	return s.settings.get().EffectiveProjectPrefixLayout()
}

// anchorRecordToProject anchors rec, a record that is not yet in s.sess.records
// and has no backend, to projectID. It reports false, leaving rec untouched,
// whenever the 4-layer layout cannot be honoured: the caller then keeps the
// v1 behaviour (a dynamic mount), which is always safe.
func (s *Shell) anchorRecordToProject(rec *SessionRecord, projectID string) bool {
	if s == nil || rec == nil || s.mem == nil {
		return false
	}
	// Without per-session backends every thread shares Main's system prompt.
	if s.backendFactory == nil || !s.projectPrefixLayoutEnabled() {
		return false
	}
	if rec.Kind != "side" && rec.Kind != "workbench" {
		return false
	}
	slug := memory.SanitizeSlug(projectID)
	if slug == "" || rec.ID == "" || rec.ID == mainSessionID {
		return false
	}
	if s.sessionHasBackend(rec.ID) {
		return false
	}
	local := s.ProjectRegistry().Local()
	inf, err := local.EnforcedInfo(context.Background(), slug)
	if err != nil || inf.Archived || inf.ID == "" {
		return false // a legacy event, or an unknown or archived project
	}
	block, err := local.Prefix(context.Background(), inf.ID, "")
	if err != nil || block.Rev == "" {
		return false
	}
	rec.AnchorProject = inf.ID
	rec.PromptLayout = promptlayer.LayoutForScope(inf.EffScope)
	rec.PrefixRev = block.Rev
	return true
}

// sessionHasBackend reports whether a backend was already spawned for, or
// bound to, sessionID.
func (s *Shell) sessionHasBackend(sessionID string) bool {
	if _, bound := s.sessionBackendBound(sessionID); bound {
		return true
	}
	s.sessRT.mu.Lock()
	defer s.sessRT.mu.Unlock()
	_, live := s.sessRT.backends[sessionID]
	return live
}

// SessionAnchor returns the frozen layout of sessionID. The backend factory
// calls it when it spawns the session's backend.
func (s *Shell) SessionAnchor(sessionID string) SessionAnchor {
	if s == nil {
		return SessionAnchor{}
	}
	rec := s.sessionByID(normalizeSessID(sessionID))
	if rec == nil {
		return SessionAnchor{}
	}
	a := SessionAnchor{Kind: strings.ToLower(strings.TrimSpace(rec.Kind))}
	if rec.Kind == "workbench" {
		a.WorkDir = strings.TrimSpace(rec.WorkDir)
	}
	if !promptlayer.IsProjectLayout(rec.PromptLayout) || rec.AnchorProject == "" || rec.PrefixRev == "" {
		return a
	}
	a.ProjectID = rec.AnchorProject
	a.Layout = rec.PromptLayout
	a.PrefixRev = rec.PrefixRev
	return a
}

// StartWorkbenchSessionForProject opens a workbench for a project. The record
// is anchored before the backend is spawned; when anchoring is not possible it
// falls back to today's behaviour, a v1 workbench with the project mounted.
func (s *Shell) StartWorkbenchSessionForProject(title, projectID string, workDir ...string) SessionRecord {
	rec := s.startWorkbenchSession(title, projectID, workDir...)
	slug := memory.SanitizeSlug(projectID)
	if slug == "" || rec.AnchorProject != "" {
		return rec
	}
	_ = s.MountProject(rec.ID, slug)
	if r := s.sessionByID(rec.ID); r != nil {
		rec = *r
	}
	return rec
}

// OpenOrResumeProjectWorkbench jumps to the most recently updated standalone
// Workbench session anchored or mounted to p.ID, creating a new one only when
// none exists yet (preventing duplicate workbench tabs on repeated clicks).
func (s *Shell) OpenOrResumeProjectWorkbench(p memory.ProjectMeta) SessionRecord {
	slug := memory.SanitizeSlug(p.ID)
	if slug != "" {
		var best *SessionRecord
		for i := range s.sess.records {
			r := &s.sess.records[i]
			if r.Kind != "workbench" || isClaudeProjectInternalRelation(r.RelationKind) {
				continue
			}
			if r.AnchorProject == slug || r.Project == slug || slices.Contains(r.MountedProjects, slug) {
				if best == nil || r.UpdatedAt.After(best.UpdatedAt) {
					best = r
				}
			}
		}
		if best != nil {
			s.switchSession(best.ID)
			s.consoleSwitchView(cViewChat)
			return *best
		}
	}
	return s.StartWorkbenchSessionForProject(p.Title, p.ID)
}

// workbenchOwnerProject resolves the owning project of a Workbench session so
// the header can show a 1-click "← 回到项目" return pill.
func (s *Shell) workbenchOwnerProject(rec *SessionRecord) (memory.ProjectMeta, bool) {
	if s == nil || s.mem == nil || rec == nil {
		return memory.ProjectMeta{}, false
	}
	var candidates []string
	if rec.AnchorProject != "" {
		candidates = append(candidates, rec.AnchorProject)
	}
	if rec.Project != "" && !slices.Contains(candidates, rec.Project) {
		candidates = append(candidates, rec.Project)
	}
	for _, m := range normalizedMounts(rec) {
		if m != "" && !slices.Contains(candidates, m) {
			candidates = append(candidates, m)
		}
	}
	for _, pid := range candidates {
		if pm, err := s.mem.GetProject(pid); err == nil && pm.ID != "" && !pm.Archived {
			return pm, true
		}
	}
	return memory.ProjectMeta{}, false
}

// noteRoutingDecision remembers the turn's project routing decision so the
// memory tools called later in the same turn can resolve their target.
func (s *Shell) noteRoutingDecision(sessionID string, dec memory.ProjectRoutingDecision) {
	st := anchorStateFor(s)
	st.mu.Lock()
	st.lastRoute[normalizeSessID(sessionID)] = dec
	st.mu.Unlock()
}

func (s *Shell) lastRoutingDecision(sessionID string) memory.ProjectRoutingDecision {
	st := anchorStateFor(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.lastRoute[normalizeSessID(sessionID)]
}

// MemoryTargetForSession says where durable knowledge from the session's
// current turn is written (spec 10.1), and returns the target project's view
// when the target is a project. Sessions that never touched a vault or an
// anchored project resolve to personal memory, which is v0.10.1 behaviour.
func (s *Shell) MemoryTargetForSession(sessionID string) (project.MemoryTarget, project.Info) {
	personal := project.MemoryTarget{Mode: project.MemoryPersonal}
	if s == nil || s.mem == nil {
		return personal, project.Info{}
	}
	sessID := normalizeSessID(sessionID)
	rec := s.sessionByID(sessID)
	if rec == nil {
		return personal, project.Info{}
	}
	anchor := ""
	if promptlayer.IsProjectLayout(rec.PromptLayout) {
		anchor = rec.AnchorProject
	}
	reg := s.ProjectRegistry()
	tgt := project.EnforcedMemoryTargetFor(reg, anchor, normalizedMounts(rec), s.lastRoutingDecision(sessID))
	if tgt.Mode != project.MemoryProject || tgt.Project == "" {
		return tgt, project.Info{}
	}
	inf, err := reg.Local().EnforcedInfo(context.Background(), tgt.Project)
	if err != nil {
		return personal, project.Info{}
	}
	return tgt, inf
}

// vaultMountRefusal enforces the vault mount rule (spec 10.4): an isolated
// project may not be newly mounted onto a v1 thread that is already running
// with USER.md in its system prompt, because the vault's content would then
// share a context with the personal profile. Mounts that already exist are
// never re-checked, so sessions persisted before this rule keep working.
func (s *Shell) vaultMountRefusal(rec *SessionRecord, slug string) error {
	if s == nil || rec == nil || s.mem == nil {
		return nil
	}
	if promptlayer.IsProjectLayout(rec.PromptLayout) {
		// An anchored thread has no USER.md in its prefix; p2v has none anywhere.
		return nil
	}
	// Enforced scope: a project that is only labelled isolated by its Kind
	// mounts as it always did.
	inf, err := s.ProjectRegistry().Local().EnforcedInfo(context.Background(), slug)
	if err != nil || inf.EffScope != project.ScopeIsolated {
		return nil
	}
	bound := rec.ID == mainSessionID || rec.MsgCount > 0 || strings.TrimSpace(rec.SessionFile) != "" || s.sessionHasBackend(rec.ID)
	if !bound {
		return nil
	}
	if strings.TrimSpace(s.mem.StaticUserPrompt()) == "" {
		return nil
	}
	return fmt.Errorf("%w: 保密项目需在独立会话中打开：project %q is isolated and cannot be mounted onto a conversation that already carries your personal profile; open it from the project page (进入项目对话 / 在工作台打开) instead", project.ErrVault, slug)
}
