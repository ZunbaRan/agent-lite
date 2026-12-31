package sandboxrun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

const (
	defaultBashTimeout = 5 * time.Minute
	maxBashTimeout     = 30 * time.Minute
	setupTimeout       = 10 * time.Minute
	maxOutputBytes     = 512 << 10
	maxSetupLogBytes   = 256 << 10
)

var envKeyNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Reserved environment keys that user recipes / .env files may never override.
var reservedEnvKeys = map[string]bool{
	"HOME": true, "TMPDIR": true, "TMP": true, "TEMP": true,
	"PATH": true, "SHELL": true, "USER": true, "LOGNAME": true,
	"BASH_ENV": true, "ENV": true, "CDPATH": true, "IFS": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true,
	"http_proxy": true, "https_proxy": true, "all_proxy": true, "no_proxy": true,
	"GIT_SSH_COMMAND": true, "DEEPSEEK_API_KEY": true,
}

func isReservedEnvKey(k string) bool {
	up := strings.ToUpper(strings.TrimSpace(k))
	if reservedEnvKeys[up] || reservedEnvKeys[k] {
		return true
	}
	for _, pfx := range []string{"LD_", "DYLD_", "AGENT_LITE_"} {
		if strings.HasPrefix(up, pfx) {
			return true
		}
	}
	return false
}

// ParseDotEnv safely parses .env lines (KEY=VALUE, single/double quotes,
// leading `export `, and `#` comments) with ZERO shell or `$VAR` expansion.
func ParseDotEnv(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(s, "export "); ok {
			s = strings.TrimSpace(rest)
		}
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(s[:eq])
		if !envKeyNameRE.MatchString(key) || isReservedEnvKey(key) {
			continue
		}
		val := strings.TrimSpace(s[eq+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			q := val[0]
			val = val[1 : len(val)-1]
			if q == '"' {
				val = strings.ReplaceAll(val, `\n`, "\n")
				val = strings.ReplaceAll(val, `\"`, `"`)
				val = strings.ReplaceAll(val, `\\`, `\`)
			}
		} else if idx := strings.Index(val, " #"); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		out[key] = val
	}
	return out
}

// Recipe configures a persistent cloud environment for a user's project or thread.
type Recipe struct {
	Name           string            `json:"name,omitempty"`
	SetupScript    string            `json:"setup_script,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	DotEnv         string            `json:"dot_env,omitempty"` // write-only raw .env convenience input
	AllowedDomains []string          `json:"allowed_domains,omitempty"`
	DisableNetwork bool              `json:"disable_network,omitempty"`
}

// SetupState records the last idempotent SetupScript run for an environment.
type SetupState struct {
	Hash       string    `json:"hash"`
	Status     string    `json:"status"` // "idle" | "running" | "ready" | "failed"
	ExitCode   int       `json:"exit_code,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
	LogPreview string    `json:"log_preview,omitempty"`
}

// EnvInfo summarizes one persistent cloud environment on the server (secrets redacted:
// only VariableNames are returned over GET /v2/envs).
type EnvInfo struct {
	EnvID          string     `json:"env_id"`
	Scope          string     `json:"scope"` // "default" | "project:<id>" | "thread:<id>"
	WorkDir        string     `json:"work_dir"`
	SandboxDriver  string     `json:"sandbox_driver"`
	SandboxActive  bool       `json:"sandbox_active"`
	SetupScript    string     `json:"setup_script,omitempty"`
	VariableNames  []string   `json:"variable_names,omitempty"`
	AllowedDomains []string   `json:"allowed_domains,omitempty"`
	DisableNetwork bool       `json:"disable_network,omitempty"`
	Setup          SetupState `json:"setup"`
}

// RunRequest describes one sandboxed shell command inside a user's persistent cloud environment.
type RunRequest struct {
	UID            string
	Scope          string   // e.g. "project:tp_xxx" or "thread:T-xxx" or "default"
	Command        string   // bash -c script
	CwdOverride    string   // optional subdirectory inside WorkDir or tenant workspace
	ExtraReadOnly  []string // e.g. shared Team Project directory
	ExtraDenied    []string // e.g. shared Team Project _meta directory
	TimeoutSeconds int
}

type envEntry struct {
	mu    sync.Mutex
	proxy *Proxy
}

// Manager owns all persistent cloud environments (<dataDir>/users/<uid>/envs/<slug>/)
// and their OS-native sandbox driver + per-environment domain-filtering proxies.
// Because Manager lives on serve.Server (outside tenantSet), unloading an idle
// tenant after 30 minutes NEVER deletes installed packages or workspace files.
type Manager struct {
	dataDir string
	driver  Driver
	initErr error

	mu   sync.Mutex
	envs map[string]*envEntry
}

// NewManager initializes the server's cloud environment manager and runs the
// OS-native sandbox startup self-test when enableShell is true.
func NewManager(ctx context.Context, dataDir string, enableShell bool, preferDriver string) *Manager {
	m := &Manager{
		dataDir: dataDir,
		envs:    map[string]*envEntry{},
	}
	if !enableShell {
		m.initErr = errors.New("server shell is disabled")
		return m
	}
	drv, err := SelectInDir(ctx, dataDir, preferDriver)
	if err != nil {
		m.initErr = err
		return m
	}
	m.driver = drv
	return m
}

// Active reports whether an OS-native sandbox driver passed SelfTest and is ready.
func (m *Manager) Active() bool { return m != nil && m.driver != nil }

// DriverName returns the active sandbox driver ("seatbelt", "bwrap", "srt") or "".
func (m *Manager) DriverName() string {
	if m == nil || m.driver == nil {
		return ""
	}
	return m.driver.Name()
}

// InitError returns why sandboxing is inactive (nil when Active() is true).
func (m *Manager) InitError() error {
	if m == nil {
		return errors.New("sandbox manager not configured")
	}
	return m.initErr
}

// Close tears down all active environment proxies and any persistent sidecar workers.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	all := m.envs
	m.envs = map[string]*envEntry{}
	drv := m.driver
	m.mu.Unlock()
	for _, e := range all {
		e.mu.Lock()
		if e.proxy != nil {
			_ = e.proxy.Close()
			e.proxy = nil
		}
		e.mu.Unlock()
	}
	if c, ok := drv.(Closer); ok {
		_ = c.Close()
	}
}

var scopeSanitizeRE = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func normalizeEnvID(scope string) (envID, cleanScope string) {
	cleanScope = strings.TrimSpace(scope)
	if cleanScope == "" {
		cleanScope = "default"
	}
	slug := scopeSanitizeRE.ReplaceAllString(strings.ReplaceAll(cleanScope, ":", "_"), "-")
	slug = strings.Trim(slug, "-._")
	if slug == "" {
		slug = "default"
	}
	if len(slug) > 64 {
		sum := sha256.Sum256([]byte(cleanScope))
		slug = slug[:48] + "-" + hex.EncodeToString(sum[:6])
	}
	return slug, cleanScope
}

func (m *Manager) envRoot(uid, envID string) string {
	return filepath.Join(m.dataDir, "users", uid, "envs", envID)
}

func (m *Manager) entryFor(uid, envID string) *envEntry {
	key := uid + "/" + envID
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.envs[key]
	if e == nil {
		e = &envEntry{}
		m.envs[key] = e
	}
	return e
}

// EnsureDir creates (or opens) the persistent environment directories for (uid, scope)
// and returns the canonical `<env>/work` directory path.
func (m *Manager) EnsureDir(uid, scope string) (workDir string, info EnvInfo, err error) {
	if m == nil || strings.TrimSpace(uid) == "" {
		return "", EnvInfo{}, errors.New("sandboxrun: user id is required")
	}
	envID, cleanScope := normalizeEnvID(scope)
	root := m.envRoot(uid, envID)
	work := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	tmp := filepath.Join(root, "tmp")
	for _, d := range []string{root, work, home, tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", EnvInfo{}, err
		}
	}
	canonWork, err := CanonicalizeDir(work)
	if err != nil {
		return "", EnvInfo{}, err
	}
	rec := loadRecipe(root)
	st := loadSetupState(root)
	return canonWork, m.buildInfo(envID, cleanScope, canonWork, rec, st), nil
}

// Inspect returns the current metadata and setup state of (uid, scope) with secret values redacted.
func (m *Manager) Inspect(uid, scope string) (EnvInfo, error) {
	_, info, err := m.EnsureDir(uid, scope)
	return info, err
}

// List returns all persistent cloud environments already provisioned for uid.
func (m *Manager) List(uid string) ([]EnvInfo, error) {
	if m == nil || strings.TrimSpace(uid) == "" {
		return nil, nil
	}
	envsBase := filepath.Join(m.dataDir, "users", uid, "envs")
	entries, err := os.ReadDir(envsBase)
	if err != nil {
		if os.IsNotExist(err) {
			return []EnvInfo{}, nil
		}
		return nil, err
	}
	out := make([]EnvInfo, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		id := ent.Name()
		root := filepath.Join(envsBase, id)
		work := filepath.Join(root, "work")
		_ = os.MkdirAll(work, 0o700)
		canonWork, cerr := CanonicalizeDir(work)
		if cerr != nil {
			continue
		}
		rec := loadRecipe(root)
		st := loadSetupState(root)
		scope := rec.Name
		if scope == "" {
			scope = id
		}
		out = append(out, m.buildInfo(id, scope, canonWork, rec, st))
	}
	return out, nil
}

// UpdateRecipe saves an updated Recipe (merging `.env` text into `Env`, keeping
// existing secret values unless overwritten, and refreshing live proxy allowlists).
func (m *Manager) UpdateRecipe(uid, scope string, patch Recipe) (EnvInfo, error) {
	workDir, _, err := m.EnsureDir(uid, scope)
	if err != nil {
		return EnvInfo{}, err
	}
	envID, cleanScope := normalizeEnvID(scope)
	root := m.envRoot(uid, envID)
	ent := m.entryFor(uid, envID)
	ent.mu.Lock()
	defer ent.mu.Unlock()

	cur := loadRecipe(root)
	if cur.Env == nil {
		cur.Env = map[string]string{}
	}
	cur.Name = cleanScope
	cur.SetupScript = strings.TrimSpace(patch.SetupScript)
	cur.DisableNetwork = patch.DisableNetwork
	cur.AllowedDomains = normalizeProxyPolicy(ProxyPolicy{AllowedDomains: patch.AllowedDomains}).AllowedDomains

	if patch.Env != nil {
		// Explicit map replaces non-reserved keys; empty value deletes key.
		next := map[string]string{}
		for k, v := range patch.Env {
			k = strings.TrimSpace(k)
			if !envKeyNameRE.MatchString(k) || isReservedEnvKey(k) || v == "" {
				continue
			}
			next[k] = v
		}
		cur.Env = next
	}
	if strings.TrimSpace(patch.DotEnv) != "" {
		for k, v := range ParseDotEnv(patch.DotEnv) {
			if v == "" {
				delete(cur.Env, k)
			} else {
				cur.Env[k] = v
			}
		}
	}
	cur.DotEnv = "" // never store raw unparsed DotEnv blob redundantly

	raw, err := json.MarshalIndent(cur, "", "  ")
	if err != nil {
		return EnvInfo{}, err
	}
	if err := store.WriteAtomic(filepath.Join(root, "recipe.json"), append(raw, '\n')); err != nil {
		return EnvInfo{}, err
	}
	if ent.proxy != nil {
		ent.proxy.SetPolicy(ProxyPolicy{
			DisableNetwork: cur.DisableNetwork,
			AllowedDomains: cur.AllowedDomains,
		})
	}
	st := loadSetupState(root)
	return m.buildInfo(envID, cleanScope, workDir, cur, st), nil
}

func (m *Manager) buildInfo(envID, scope, workDir string, rec Recipe, st SetupState) EnvInfo {
	var names []string
	for k := range rec.Env {
		names = append(names, k)
	}
	sort.Strings(names)
	if st.Status == "" {
		st.Status = "idle"
	}
	return EnvInfo{
		EnvID:          envID,
		Scope:          scope,
		WorkDir:        workDir,
		SandboxDriver:  m.DriverName(),
		SandboxActive:  m.Active(),
		SetupScript:    rec.SetupScript,
		VariableNames:  names,
		AllowedDomains: rec.AllowedDomains,
		DisableNetwork: rec.DisableNetwork,
		Setup:          st,
	}
}

func loadRecipe(root string) Recipe {
	var rec Recipe
	if raw, err := os.ReadFile(filepath.Join(root, "recipe.json")); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &rec)
	}
	if rec.Env == nil {
		rec.Env = map[string]string{}
	}
	return rec
}

func loadSetupState(root string) SetupState {
	var st SetupState
	if raw, err := os.ReadFile(filepath.Join(root, "state.json")); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	return st
}

func saveSetupState(root string, st SetupState) {
	if raw, err := json.MarshalIndent(st, "", "  "); err == nil {
		_ = store.WriteAtomic(filepath.Join(root, "state.json"), append(raw, '\n'))
	}
}

func computeSetupHash(driverName string, rec Recipe) string {
	if strings.TrimSpace(rec.SetupScript) == "" {
		return ""
	}
	var keys []string
	for k := range rec.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	domains := append([]string(nil), rec.AllowedDomains...)
	sort.Strings(domains)
	payload, _ := json.Marshal(struct {
		OS, Arch, Driver, Script string
		Keys, Domains            []string
	}{runtime.GOOS, runtime.GOARCH, driverName, strings.TrimSpace(rec.SetupScript), keys, domains})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:12])
}

// RunBash executes a shell command inside the user's persistent cloud environment,
// automatically running any pending hash-stamped SetupScript first and enforcing
// OS-native filesystem, process-group, and domain-proxy isolation.
func (m *Manager) RunBash(ctx context.Context, req RunRequest) (output string, isError bool, err error) {
	if !m.Active() {
		reason := "server shell disabled"
		if m.initErr != nil {
			reason = m.initErr.Error()
		}
		return fmt.Sprintf(`{"error":"sandbox_unavailable","reason":%q}`, reason), true, nil
	}
	if strings.TrimSpace(req.UID) == "" {
		return `{"error":"missing_tenant_uid"}`, true, nil
	}
	workDir, _, err := m.EnsureDir(req.UID, req.Scope)
	if err != nil {
		return "", true, err
	}
	envID, _ := normalizeEnvID(req.Scope)
	root := m.envRoot(req.UID, envID)
	canonHome, err := CanonicalizeDir(filepath.Join(root, "home"))
	if err != nil {
		return "", true, err
	}
	canonTmp, err := CanonicalizeDir(filepath.Join(root, "tmp"))
	if err != nil {
		return "", true, err
	}
	canonData, err := filepath.EvalSymlinks(m.dataDir)
	if err != nil {
		canonData = filepath.Clean(m.dataDir)
	}

	ent := m.entryFor(req.UID, envID)
	ent.mu.Lock()
	rec := loadRecipe(root)
	_, usesDirectSidecar := m.driver.(DirectRunner)
	var proxyPort int
	var proxyURL string
	var proxySock string
	var proxyInternalURL string
	if !rec.DisableNetwork && !usesDirectSidecar {
		if ent.proxy == nil {
			px, perr := StartProxy(ProxyPolicy{
				DisableNetwork: rec.DisableNetwork,
				AllowedDomains: rec.AllowedDomains,
			})
			if perr != nil {
				ent.mu.Unlock()
				return "", true, perr
			}
			ent.proxy = px
		} else {
			ent.proxy.SetPolicy(ProxyPolicy{
				DisableNetwork: rec.DisableNetwork,
				AllowedDomains: rec.AllowedDomains,
			})
		}
		proxyPort = ent.proxy.Port()
		proxyURL = ent.proxy.ProxyURL()
		proxySock = ent.proxy.UnixSocketPath()
		proxyInternalURL = ent.proxy.ProxyURLForPort(3128)
	}

	cwd := workDir
	if sub := strings.TrimSpace(req.CwdOverride); sub != "" {
		if cand, cerr := CanonicalizeDir(sub); cerr == nil && pathInside(workDir, cand) {
			cwd = cand
		}
	}

	// Build clean sandbox environment from scratch (never leaking host secrets!).
	envList := buildCleanEnv(canonHome, canonTmp, proxyURL, rec.Env)
	denied := buildDeniedPaths(canonData, req.UID, envID, req.ExtraDenied)
	spec := Spec{
		Cwd:              cwd,
		ReadWrite:        []string{workDir, canonHome, canonTmp},
		ReadOnly:         req.ExtraReadOnly,
		Denied:           denied,
		DeniedGlobs:      []string{filepath.Join(canonData, "server.db*")},
		Env:              envList,
		ProxyPort:        proxyPort,
		ProxySocket:      proxySock,
		ProxyInternalURL: proxyInternalURL,
		AllowedDomains:   rec.AllowedDomains,
		DisableNetwork:   rec.DisableNetwork,
	}

	// Run idempotent hash-stamped SetupScript if configured and not yet ready for current hash.
	wantHash := computeSetupHash(m.driver.Name(), rec)
	if wantHash != "" {
		st := loadSetupState(root)
		if st.Hash != wantHash || st.Status != "ready" {
			sCtx, sCancel := context.WithTimeout(ctx, setupTimeout)
			sOut, sCode, sErr := execSandboxed(sCtx, m.driver, spec, rec.SetupScript)
			sCancel()
			redactedSetup := redactSecrets(clipUTF8(sOut, maxSetupLogBytes), rec.Env)
			_ = store.WriteAtomic(filepath.Join(root, "setup.log"), []byte(redactedSetup))
			if sErr != nil || sCode != 0 {
				saveSetupState(root, SetupState{
					Hash:       wantHash,
					Status:     "failed",
					ExitCode:   sCode,
					UpdatedAt:  time.Now().UTC(),
					LogPreview: clipUTF8(redactedSetup, 1024),
				})
				ent.mu.Unlock()
				return fmt.Sprintf("cloud environment setup_script failed (exit %d):\n%s", sCode, clipUTF8(redactedSetup, 4096)), true, nil
			}
			saveSetupState(root, SetupState{
				Hash:       wantHash,
				Status:     "ready",
				ExitCode:   0,
				UpdatedAt:  time.Now().UTC(),
				LogPreview: clipUTF8(redactedSetup, 512),
			})
		}
	}
	ent.mu.Unlock()

	timeout := defaultBashTimeout
	if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
		if timeout > maxBashTimeout {
			timeout = maxBashTimeout
		}
	}
	rCtx, rCancel := context.WithTimeout(ctx, timeout)
	defer rCancel()

	out, code, runErr := execSandboxed(rCtx, m.driver, spec, req.Command)
	cleanOut := redactSecrets(clipUTF8(out, maxOutputBytes), rec.Env)
	if errors.Is(rCtx.Err(), context.DeadlineExceeded) {
		return fmt.Sprintf("command timed out after %s\n%s", timeout, cleanOut), true, nil
	}
	if runErr != nil || code != 0 {
		if strings.TrimSpace(cleanOut) == "" && runErr != nil {
			cleanOut = runErr.Error()
		}
		return fmt.Sprintf("%s\n(exit code %d)", strings.TrimRight(cleanOut, "\n"), code), true, nil
	}
	return cleanOut, false, nil
}

func execSandboxed(ctx context.Context, d Driver, spec Spec, script string) (string, int, error) {
	if dr, ok := d.(DirectRunner); ok {
		return dr.Run(ctx, spec, script)
	}
	cmd, cleanup, err := d.Command(ctx, spec, script)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return "", -1, err
	}
	var buf limitedBuffer
	buf.max = maxOutputBytes + 4096
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return buf.String(), code, err
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			p = p[:rem]
		}
		_, _ = l.buf.Write(p)
	}
	return origLen, nil
}

func (l *limitedBuffer) String() string { return l.buf.String() }

func buildCleanEnv(homeDir, tmpDir, proxyURL string, userVars map[string]string) []string {
	basePath := "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	if runtime.GOOS == "darwin" {
		basePath = "/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/local/go/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	}
	m := map[string]string{
		"PATH":            basePath,
		"HOME":            homeDir,
		"TMPDIR":          tmpDir,
		"LANG":            "en_US.UTF-8",
		"LC_ALL":          "en_US.UTF-8",
		"TERM":            "xterm-256color",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_SSH_COMMAND": fmt.Sprintf("ssh -F %s/.ssh/config -o UserKnownHostsFile=%s/.ssh/known_hosts", homeDir, homeDir),
	}
	for k, v := range userVars {
		if envKeyNameRE.MatchString(k) && !isReservedEnvKey(k) {
			m[k] = v
		}
	}
	if proxyURL != "" {
		m["HTTP_PROXY"] = proxyURL
		m["HTTPS_PROXY"] = proxyURL
		m["http_proxy"] = proxyURL
		m["https_proxy"] = proxyURL
		m["NO_PROXY"] = ""
		m["no_proxy"] = ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

func buildDeniedPaths(canonData, uid, envID string, extra []string) []string {
	out := append([]string{}, extra...)
	// Explicitly deny server-level databases/keys, the managed SRT runtime dir,
	// other users' tenant dirs (plus `<dataDir>/users` broadly for SRT's
	// deny-then-allow model), and sensitive tenant files outside <env>/{work,home,tmp}.
	// Only add optional/ephemeral files (like SQLite WAL/SHM) when present on
	// disk so Linux bwrap never creates 0-byte mount-point placeholder files in
	// the SQLite directory (`DeniedGlobs` covers `server.db*` dynamically).
	for _, core := range []string{
		filepath.Join(canonData, "server.db"),
		filepath.Join(canonData, "server.json"),
	} {
		if _, err := os.Lstat(core); err == nil {
			out = append(out, core)
		}
	}
	for _, wal := range []string{
		filepath.Join(canonData, "server.db-wal"),
		filepath.Join(canonData, "server.db-shm"),
	} {
		if _, err := os.Lstat(wal); err == nil {
			out = append(out, wal)
		}
	}
	usersDir := filepath.Join(canonData, "users")
	if entries, err := os.ReadDir(usersDir); err == nil {
		for _, e := range entries {
			if e.Name() != uid {
				out = append(out, filepath.Join(usersDir, e.Name()))
			}
		}
	}
	myDir := filepath.Join(usersDir, uid)
	for _, sub := range []string{"setting.json", "data", "sessions", "pi-agent", "private-bots", "state"} {
		p := filepath.Join(myDir, sub)
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	envRoot := filepath.Join(myDir, "envs", envID)
	if envEntries, err := os.ReadDir(filepath.Join(myDir, "envs")); err == nil {
		for _, e := range envEntries {
			if e.Name() != envID {
				out = append(out, filepath.Join(myDir, "envs", e.Name()))
			}
		}
	}
	for _, metaFile := range []string{"recipe.json", "state.json", "setup.log"} {
		p := filepath.Join(envRoot, metaFile)
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func pathInside(root, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

func isSecretLikeEnvVar(key, val string) bool {
	if len(val) < 8 {
		return false
	}
	up := strings.ToUpper(key)
	for _, kw := range []string{"TOKEN", "SECRET", "KEY", "PASS", "PWD", "AUTH", "CRED", "PRIVATE", "BEARER", "COOKIE", "SIGN"} {
		if strings.Contains(up, kw) {
			return true
		}
	}
	for _, pfx := range []string{"sk-", "ghp_", "gho_", "github_pat_", "xoxb-", "xoxp-", "AIza", "AKIA"} {
		if strings.HasPrefix(val, pfx) {
			return true
		}
	}
	return false
}

func redactSecrets(text string, envVars map[string]string) string {
	if text == "" || len(envVars) == 0 {
		return text
	}
	out := text
	for k, v := range envVars {
		if isSecretLikeEnvVar(k, v) {
			out = strings.ReplaceAll(out, v, "[redacted:"+k+"]")
		}
	}
	return out
}

func clipUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxBytes], "") + "\n…(truncated)"
}
