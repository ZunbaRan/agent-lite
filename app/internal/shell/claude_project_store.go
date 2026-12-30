package shell

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/applog"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// ==================== CLAUDE PROJECT STORE & ENVIRONMENT MODEL ====================
//
// Implements Anthropic Claude Projects (2026 Orchestrator Edition) persistence:
//   1. Per-project config & thread state in <workspace>/projects/<slug>/_meta/claude_project.json
//      (Coordinator session ID, dual Coordinator/Thread models, Notifications, Auto-Memory,
//      Cloud/Local Environment repos/network/trusted local folders, and 3-tier Thread statuses:
//      Waiting on you / Working / Idle / Resolved).
//   2. Per-project secret Environment Variables in <appDataDir>/project_env_secrets.json (0600)
//      so API keys never leak into project directories or Git repositories.
//   3. Per-project Auto-Memory file at <workspace>/projects/<slug>/MEMORY.md read by every thread.

const (
	ProjThreadWorking  = "working"
	ProjThreadWaiting  = "waiting" // "Waiting on you" (needs approval/answer or waiting for offline Mac)
	ProjThreadIdle     = "idle"
	ProjThreadResolved = "resolved"

	ProjTargetAuto  = "auto"
	ProjTargetCloud = "cloud"
	ProjTargetLocal = "local"

	ProjNotifyNeedsYou   = "needs_you"
	ProjNotifyEveryReply = "every_reply"
	ProjNotifyNever      = "never"
)

// ClaudeProjectRepo binds a Git repository (remote URL and/or local checkout)
// into every thread spawned under a Claude Project.
type ClaudeProjectRepo struct {
	URL       string `json:"url,omitempty"`
	Branch    string `json:"branch,omitempty"`
	LocalPath string `json:"local_path,omitempty"`
}

// ClaudeProjectEnv configures both the Cloud Environment and "Your computer"
// trusted local folders for a Project.
type ClaudeProjectEnv struct {
	Name                 string              `json:"name,omitempty"`
	Repos                []ClaudeProjectRepo `json:"repos,omitempty"`
	NetworkAccess        string              `json:"network_access,omitempty"` // "full" | "limited" | "none"
	AllowedDomains       []string            `json:"allowed_domains,omitempty"`
	AllowPackageManagers bool                `json:"allow_package_managers"`
	SetupScript          string              `json:"setup_script,omitempty"`
	LocalComputerEnabled bool                `json:"local_computer_enabled"`
	TrustedFolders       []string            `json:"trusted_folders,omitempty"`
}

// ClaudeThreadState tracks one independent task sub-thread managed by a
// Project's Main Chat (Coordinator).
type ClaudeThreadState struct {
	SessionID       string     `json:"session_id"`
	Title           string     `json:"title"`
	Status          string     `json:"status"` // "working" | "waiting" | "idle" | "resolved"
	Target          string     `json:"target"` // "cloud" | "local"
	WorkDir         string     `json:"work_dir,omitempty"`
	WaitReason      string     `json:"wait_reason,omitempty"`
	LastSummary     string     `json:"last_summary,omitempty"`
	QueuedForDevice string     `json:"queued_for_device,omitempty"`
	QueuedPrompt    string     `json:"queued_prompt,omitempty"`
	SnoozeUntil     *time.Time `json:"snooze_until,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// ClaudeProjectConfig is persisted per project in projects/<slug>/_meta/claude_project.json.
type ClaudeProjectConfig struct {
	Version              int                          `json:"version"`
	ProjectID            string                       `json:"project_id"`
	CoordinatorSessionID string                       `json:"coordinator_session_id"`
	CoordinatorEnabled   bool                         `json:"coordinator_enabled"`
	CoordinatorModel     string                       `json:"coordinator_model,omitempty"`
	CoordinatorThinking  string                       `json:"coordinator_thinking,omitempty"`
	ThreadModel          string                       `json:"thread_model,omitempty"`
	ThreadThinking       string                       `json:"thread_thinking,omitempty"`
	NotifyPolicy         string                       `json:"notify_policy,omitempty"` // "needs_you" | "every_reply" | "never"
	InitialGoal          string                       `json:"initial_goal,omitempty"`
	AutoMemory           bool                         `json:"auto_memory"`
	DefaultTarget        string                       `json:"default_target,omitempty"` // "auto" | "cloud" | "local"
	ActiveLocalFolder    string                       `json:"active_local_folder,omitempty"`
	Environment          ClaudeProjectEnv             `json:"environment"`
	Threads              map[string]ClaudeThreadState `json:"threads,omitempty"`
	PinnedArtifacts      []string                     `json:"pinned_artifacts,omitempty"`
	BoundChannels        []string                     `json:"bound_channels,omitempty"` // e.g. "feishu:oc_xxx", "telegram:12345", "feishu:*", "telegram:*"
	ContinueOnReset      bool                         `json:"continue_on_reset"`
	MigratedFrom         string                       `json:"migrated_from,omitempty"` // the local project this Team Project was published from
	UpdatedAt            time.Time                    `json:"updated_at"`
}

type projectSecretsDisk struct {
	Projects map[string]map[string]string `json:"projects"`
}

type claudeProjStoreExt struct {
	mu      sync.Mutex
	configs map[string]*ClaudeProjectConfig
	secLoad bool
	secrets map[string]map[string]string // projectID -> envKey -> envVal
	// IM chat -> bound projectID (in-memory + synced with BoundChannels)
	chatBindings map[string]string

	// Local threads being spawned: thread ID -> the Git checkout they are
	// about to use (see isolateThreadWorkDir).
	spawnMu  sync.Mutex
	spawning map[string]string

	// Claim boards of Team Projects as last read from the server.
	workMu sync.Mutex
	work   map[string]*workBoardCache
}

var (
	cpStoreMu  sync.Mutex
	cpStoreMap = map[*Shell]*claudeProjStoreExt{}
)

func cpStore(s *Shell) *claudeProjStoreExt {
	cpStoreMu.Lock()
	defer cpStoreMu.Unlock()
	if st, ok := cpStoreMap[s]; ok {
		return st
	}
	st := &claudeProjStoreExt{
		configs:      map[string]*ClaudeProjectConfig{},
		secrets:      map[string]map[string]string{},
		chatBindings: map[string]string{},
		spawning:     map[string]string{},
		work:         map[string]*workBoardCache{},
	}
	cpStoreMap[s] = st
	return st
}

func defaultClaudeProjectConfig(projectID, title string) *ClaudeProjectConfig {
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		slug = projectID
	}
	envName := strings.TrimSpace(title)
	if envName == "" {
		envName = slug
	}
	return &ClaudeProjectConfig{
		Version:              1,
		ProjectID:            slug,
		CoordinatorSessionID: "proj-coord-" + slug,
		CoordinatorEnabled:   true,
		NotifyPolicy:         ProjNotifyNeedsYou,
		AutoMemory:           true,
		DefaultTarget:        ProjTargetAuto,
		ContinueOnReset:      true,
		Environment: ClaudeProjectEnv{
			Name:                 envName,
			NetworkAccess:        "full",
			AllowPackageManagers: true,
			LocalComputerEnabled: true,
		},
		Threads: map[string]ClaudeThreadState{},
	}
}

func (c *ClaudeProjectConfig) normalize(projectID, title string, serverOnly bool) {
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		slug = projectID
	}
	if c.Version <= 0 {
		c.Version = 1
	}
	c.ProjectID = slug
	if strings.TrimSpace(c.CoordinatorSessionID) == "" {
		c.CoordinatorSessionID = "proj-coord-" + slug
	}
	switch c.NotifyPolicy {
	case ProjNotifyNeedsYou, ProjNotifyEveryReply, ProjNotifyNever:
	default:
		c.NotifyPolicy = ProjNotifyNeedsYou
	}
	switch c.DefaultTarget {
	case ProjTargetAuto, ProjTargetCloud, ProjTargetLocal:
	default:
		c.DefaultTarget = ProjTargetAuto
	}
	switch c.Environment.NetworkAccess {
	case "full", "limited", "none":
	default:
		c.Environment.NetworkAccess = "full"
	}
	if strings.TrimSpace(c.Environment.Name) == "" {
		if strings.TrimSpace(title) != "" {
			c.Environment.Name = strings.TrimSpace(title)
		} else {
			c.Environment.Name = slug
		}
	}
	if c.Threads == nil {
		c.Threads = map[string]ClaudeThreadState{}
	}
	if serverOnly {
		c.enforceServerOnly()
	} else if project.TeamProjectID(slug) {
		// Client LAN-peer co-creation project: project files/room/claims sync with
		// the peer host, while each teammate's Coordinator & threads run locally.
		if c.DefaultTarget == ProjTargetCloud {
			c.DefaultTarget = ProjTargetLocal
		}
		c.Environment.LocalComputerEnabled = true
	}
}

// enforceServerOnly makes c the configuration of a Team Project: it runs on
// the server only, so nothing in it names this Mac. Threads that ran here
// before the project was published stay readable, as resolved ones.
func (c *ClaudeProjectConfig) enforceServerOnly() {
	c.ActiveLocalFolder = ""
	c.DefaultTarget = ProjTargetCloud
	c.Environment.TrustedFolders = nil
	c.Environment.LocalComputerEnabled = false
	var repos []ClaudeProjectRepo
	for _, rp := range c.Environment.Repos {
		if rp.LocalPath = ""; strings.TrimSpace(rp.URL) != "" {
			repos = append(repos, rp)
		}
	}
	c.Environment.Repos = repos
	if c.Threads == nil {
		c.Threads = map[string]ClaudeThreadState{}
	}
	for id, th := range c.Threads {
		if th.Target == ProjTargetCloud || (th.Status == ProjThreadResolved && th.QueuedPrompt == "") {
			continue
		}
		th.Target, th.Status = ProjTargetLocal, ProjThreadResolved
		th.WaitReason, th.QueuedForDevice, th.QueuedPrompt, th.SnoozeUntil = "", "", "", nil
		c.Threads[id] = th
	}
	if own := "proj-coord-" + c.ProjectID; !strings.HasPrefix(c.CoordinatorSessionID, own) {
		c.retireCoordinator(own)
	}
}

// retireCoordinator makes nextID the Main Chat and keeps the previous one, a
// conversation that ran on this Mac, as a resolved thread.
func (c *ClaudeProjectConfig) retireCoordinator(nextID string) {
	if old := strings.TrimSpace(c.CoordinatorSessionID); old != "" && old != nextID {
		now := time.Now()
		c.Threads[old] = ClaudeThreadState{
			SessionID: old, Title: "主控对话（发布前）", Status: ProjThreadResolved, Target: ProjTargetLocal,
			CreatedAt: now, UpdatedAt: now,
		}
	}
	c.CoordinatorSessionID = nextID
}

func (c *ClaudeProjectConfig) clone() ClaudeProjectConfig {
	if c == nil {
		return ClaudeProjectConfig{}
	}
	cp := *c
	cp.Environment.Repos = slices.Clone(c.Environment.Repos)
	cp.Environment.AllowedDomains = slices.Clone(c.Environment.AllowedDomains)
	cp.Environment.TrustedFolders = slices.Clone(c.Environment.TrustedFolders)
	cp.PinnedArtifacts = slices.Clone(c.PinnedArtifacts)
	cp.BoundChannels = slices.Clone(c.BoundChannels)
	cp.Threads = make(map[string]ClaudeThreadState, len(c.Threads))
	for k, v := range c.Threads {
		if v.SnoozeUntil != nil {
			t := *v.SnoozeUntil
			v.SnoozeUntil = &t
		}
		cp.Threads[k] = v
	}
	return cp
}

func (s *Shell) claudeProjectConfigPath(projectID string) string {
	if s == nil || s.mem == nil {
		return ""
	}
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return ""
	}
	return filepath.Join(s.mem.Root(), "projects", slug, "_meta", "claude_project.json")
}

func (s *Shell) claudeProjectMemoryPath(projectID string) string {
	if s == nil || s.mem == nil {
		return ""
	}
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return ""
	}
	return filepath.Join(s.mem.Root(), "projects", slug, "MEMORY.md")
}

func (s *Shell) projectSecretsPath() string {
	if s != nil && s.dir != nil && strings.TrimSpace(s.dir.Path()) != "" {
		return filepath.Join(s.dir.Path(), "project_env_secrets.json")
	}
	if s != nil && s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		return filepath.Join(s.mem.Root(), ".project_env_secrets.json")
	}
	return ""
}

func (s *Shell) loadClaudeProjectLocked(st *claudeProjStoreExt, projectID string) *ClaudeProjectConfig {
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		slug = strings.TrimSpace(projectID)
	}
	if slug == "" {
		return defaultClaudeProjectConfig("default", "Project")
	}
	if cfg, ok := st.configs[slug]; ok && cfg != nil {
		return cfg
	}
	title := slug
	desc := ""
	if s != nil && s.mem != nil {
		for _, pm := range s.mem.ListProjects(true) {
			if pm.ID == slug {
				title = pm.Title
				desc = pm.Description
				break
			}
		}
	}
	serverOnly := s.isPrimaryServerTeamProject(slug)
	cfg := defaultClaudeProjectConfig(slug, title)
	cfg.InitialGoal = strings.TrimSpace(desc)
	cfg.normalize(slug, title, serverOnly)

	if p := s.claudeProjectConfigPath(slug); p != "" {
		if raw, err := os.ReadFile(p); err == nil && len(raw) > 0 {
			loaded := &ClaudeProjectConfig{}
			if json.Unmarshal(raw, loaded) == nil {
				loaded.normalize(slug, title, serverOnly)
				cfg = loaded
			}
		}
	}
	st.configs[slug] = cfg
	for _, ch := range cfg.BoundChannels {
		ch = strings.TrimSpace(ch)
		if ch != "" {
			st.chatBindings[ch] = slug
		}
	}
	return cfg
}

func (s *Shell) saveClaudeProjectLocked(cfg *ClaudeProjectConfig) error {
	if cfg == nil {
		return nil
	}
	cfg.UpdatedAt = time.Now()
	p := s.claudeProjectConfigPath(cfg.ProjectID)
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// GetClaudeProjectConfig returns a defensive copy of projectID's configuration.
func (s *Shell) GetClaudeProjectConfig(projectID string) ClaudeProjectConfig {
	st := cpStore(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	cfg := s.loadClaudeProjectLocked(st, projectID)
	return cfg.clone()
}

// UpdateClaudeProjectConfig mutates projectID's configuration atomically and persists it.
func (s *Shell) UpdateClaudeProjectConfig(projectID string, fn func(cfg *ClaudeProjectConfig)) (ClaudeProjectConfig, error) {
	st := cpStore(s)
	st.mu.Lock()
	cfg := s.loadClaudeProjectLocked(st, projectID)
	fn(cfg)
	cfg.normalize(projectID, cfg.Environment.Name, s.isPrimaryServerTeamProject(cfg.ProjectID))
	for k, v := range st.chatBindings {
		if v == cfg.ProjectID && !slices.Contains(cfg.BoundChannels, k) {
			delete(st.chatBindings, k)
		}
	}
	for _, ch := range cfg.BoundChannels {
		ch = strings.TrimSpace(ch)
		if ch != "" {
			st.chatBindings[ch] = cfg.ProjectID
		}
	}
	err := s.saveClaudeProjectLocked(cfg)
	out := cfg.clone()
	st.mu.Unlock()
	return out, err
}

// MigrateClaudeProjectOnPublish carries the cockpit configuration of a local
// project over to the Team Project it was published as. What binds it to this
// Mac stays behind: local folders, trusted folders, checkout paths and the
// .env secrets, which remain stored under oldID only. It is safe to repeat.
// Call it on the UI thread.
func (s *Shell) MigrateClaudeProjectOnPublish(oldID, newID string) {
	if s == nil {
		return
	}
	oldSlug, newSlug := memory.SanitizeSlug(oldID), memory.SanitizeSlug(newID)
	if oldSlug == "" || newSlug == "" || oldSlug == newSlug {
		return
	}
	st := cpStore(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	src := st.configs[oldSlug]
	delete(st.configs, oldSlug)
	if src == nil || src.UpdatedAt.IsZero() { // not loaded, or only a default nobody saved
		src = nil
		if raw, err := os.ReadFile(s.claudeProjectConfigPath(oldSlug)); err == nil {
			loaded := &ClaudeProjectConfig{}
			if json.Unmarshal(raw, loaded) == nil {
				src = loaded
			}
		}
	}
	// Publishing moves the project's directory, so the file loaded for newID
	// is usually the old project's own.
	dst := s.loadClaudeProjectLocked(st, newSlug)
	serverOnly := s.isPrimaryServerTeamProject(newSlug)
	if src != nil && dst.MigratedFrom != oldSlug {
		moved := src.clone()
		if moved.CoordinatorSessionID == "" {
			moved.CoordinatorSessionID = "proj-coord-" + oldSlug
		}
		moved.ProjectID = newSlug
		moved.normalize(newSlug, src.Environment.Name, serverOnly)
		dst = &moved
		st.configs[newSlug] = dst
	}
	dst.MigratedFrom = oldSlug
	if serverOnly {
		dst.enforceServerOnly()
		for id, th := range dst.Threads {
			// An archived thread nobody ever wrote in has nothing to show.
			if rec := s.sessionByID(id); th.Target != ProjTargetCloud && (rec == nil || rec.MsgCount == 0) {
				delete(dst.Threads, id)
			}
		}
	} else {
		dst.normalize(newSlug, dst.Environment.Name, false)
	}
	for ch, id := range st.chatBindings {
		if id == oldSlug {
			st.chatBindings[ch] = newSlug
		}
	}
	if err := s.saveClaudeProjectLocked(dst); err != nil {
		applog.Warn("project", "migrate_config_failed", "project", newSlug, "error", err.Error())
	}
}

// ==================== SECRET ENVIRONMENT VARIABLES ====================

func (s *Shell) loadProjectSecretsLocked(st *claudeProjStoreExt) {
	if st.secLoad {
		return
	}
	st.secLoad = true
	p := s.projectSecretsPath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) == 0 {
		return
	}
	var disk projectSecretsDisk
	if json.Unmarshal(raw, &disk) == nil && disk.Projects != nil {
		st.secrets = disk.Projects
	}
}

func (s *Shell) saveProjectSecretsLocked(st *claudeProjStoreExt) error {
	p := s.projectSecretsPath()
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(projectSecretsDisk{Projects: st.secrets}, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// GetProjectEnvVars returns a copy of projectID's secret environment variables.
func (s *Shell) GetProjectEnvVars(projectID string) map[string]string {
	slug := memory.SanitizeSlug(projectID)
	st := cpStore(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.loadProjectSecretsLocked(st)
	src := st.secrets[slug]
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// SetProjectEnvVarsFromDotEnv parses .env lines (KEY=VALUE, # comments, quoted
// multiline or spaced strings) and persists them to project_env_secrets.json.
func (s *Shell) SetProjectEnvVarsFromDotEnv(projectID, raw string) error {
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return fmt.Errorf("invalid project id")
	}
	if s.isPrimaryServerTeamProject(slug) {
		return fmt.Errorf("team projects run on the server and do not use this device's environment variables")
	}
	parsed := parseDotEnvMap(raw)
	st := cpStore(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.loadProjectSecretsLocked(st)
	if len(parsed) == 0 {
		delete(st.secrets, slug)
	} else {
		st.secrets[slug] = parsed
	}
	return s.saveProjectSecretsLocked(st)
}

// FormatProjectEnvVarsDotEnv serializes projectID's env vars as sorted KEY=VAL lines.
func (s *Shell) FormatProjectEnvVarsDotEnv(projectID string) string {
	m := s.GetProjectEnvVars(projectID)
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte('\n')
		}
		v := m[k]
		if strings.ContainsAny(v, " \t\n\"#") {
			escaped := strings.ReplaceAll(v, `\`, `\\`)
			escaped = strings.ReplaceAll(escaped, `"`, `\"`)
			escaped = strings.ReplaceAll(escaped, "\n", `\n`)
			sb.WriteString(k + `="` + escaped + `"`)
		} else {
			sb.WriteString(k + "=" + v)
		}
	}
	return sb.String()
}

func parseDotEnvMap(raw string) map[string]string {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		ln := strings.TrimSpace(lines[i])
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		ln = strings.TrimPrefix(ln, "export ")
		eq := strings.IndexByte(ln, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(ln[:eq])
		if key == "" {
			continue
		}
		val := strings.TrimSpace(ln[eq+1:])
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			inner := val[1 : len(val)-1]
			inner = strings.ReplaceAll(inner, `\n`, "\n")
			inner = strings.ReplaceAll(inner, `\"`, `"`)
			inner = strings.ReplaceAll(inner, `\\`, `\`)
			val = inner
		} else if strings.HasPrefix(val, `"`) && !strings.HasSuffix(val, `"`) {
			var multi strings.Builder
			multi.WriteString(strings.TrimPrefix(val, `"`))
			for i+1 < len(lines) {
				i++
				next := lines[i]
				if idx := strings.IndexByte(next, '"'); idx >= 0 {
					multi.WriteByte('\n')
					multi.WriteString(next[:idx])
					break
				}
				multi.WriteByte('\n')
				multi.WriteString(next)
			}
			val = multi.String()
		} else if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
			val = val[1 : len(val)-1]
		}
		out[key] = val
	}
	return out
}

// ==================== PROJECT AUTO-MEMORY (MEMORY.md) ====================

// ReadProjectAutoMemory reads projects/<slug>/MEMORY.md (returning "" if absent).
func (s *Shell) ReadProjectAutoMemory(projectID string) string {
	p := s.claudeProjectMemoryPath(projectID)
	if p == "" {
		return ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// WriteProjectAutoMemory overwrites projects/<slug>/MEMORY.md cleanly.
func (s *Shell) WriteProjectAutoMemory(projectID, content string) error {
	st := cpStore(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return s.writeProjectAutoMemoryLocked(projectID, content)
}

func (s *Shell) writeProjectAutoMemoryLocked(projectID, content string) error {
	p := s.claudeProjectMemoryPath(projectID)
	if p == "" {
		return fmt.Errorf("project workspace unavailable")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	trimmed := strings.TrimSpace(content)
	if trimmed != "" {
		trimmed += "\n"
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(trimmed), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// AppendProjectAutoMemory appends a timestamped durable lesson to MEMORY.md
// when AutoMemory is enabled on projectID. The file is read and written under
// one lock, so notes from several threads at once are all kept. A Team
// Project's notes go to the server's log instead: see AppendProjectMemoryNote.
func (s *Shell) AppendProjectAutoMemory(projectID, note string) error {
	note = strings.TrimSpace(note)
	if note == "" {
		return nil
	}
	st := cpStore(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if !s.loadClaudeProjectLocked(st, projectID).AutoMemory {
		return fmt.Errorf("auto-memory is disabled for project %q", projectID)
	}
	cur := s.ReadProjectAutoMemory(projectID)
	if cur == "" {
		cur = "# Project Auto-Memory (MEMORY.md)\n\n"
	} else {
		cur += "\n"
	}
	stamp := time.Now().Format("2006-01-02 15:04")
	if !strings.HasPrefix(note, "-") && !strings.HasPrefix(note, "*") {
		cur += fmt.Sprintf("- [%s] %s", stamp, note)
	} else {
		cur += note
	}
	return s.writeProjectAutoMemoryLocked(projectID, cur)
}

func canonicalPathAllowingMissingTail(raw string) (string, error) {
	absPath, err := filepath.Abs(expandHomeTilde(strings.TrimSpace(raw)))
	if err != nil {
		return "", err
	}
	absPath = filepath.Clean(absPath)
	cur := absPath
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return absPath, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// IsProjectTrustedPath checks whether targetPath resides under one of the
// TrustedFolders ("Folders Agent can use without asking") configured on any
// project associated with sessionID.
func (s *Shell) IsProjectTrustedPath(sessionID, targetPath string) bool {
	if s == nil || strings.TrimSpace(targetPath) == "" {
		return false
	}
	absTarget, err := canonicalPathAllowingMissingTail(targetPath)
	if err != nil {
		return false
	}

	projID := s.projectGrantForSession(sessionID)
	if projID == "" {
		return false
	}
	cfg := s.GetClaudeProjectConfig(projID)
	if !cfg.Environment.LocalComputerEnabled {
		return false
	}
	var allowedRoots []string
	allowedRoots = append(allowedRoots, cfg.Environment.TrustedFolders...)
	if strings.TrimSpace(cfg.ActiveLocalFolder) != "" {
		allowedRoots = append(allowedRoots, cfg.ActiveLocalFolder)
	}
	for _, rp := range cfg.Environment.Repos {
		if strings.TrimSpace(rp.LocalPath) != "" {
			allowedRoots = append(allowedRoots, rp.LocalPath)
		}
	}
	for _, root := range allowedRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absRoot, err := canonicalPathAllowingMissingTail(root)
		if err != nil {
			continue
		}
		if absTarget == absRoot || strings.HasPrefix(absTarget, absRoot+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func expandHomeTilde(p string) string {
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			return h
		}
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

// projectGrantForSession returns the project whose .env secrets and trusted
// folders sessionID may use, or "". That is the project the session was
// created for: its Main Chat, one of its threads, or a chat anchored to it.
// Mounting a project never grants them (mounting fills rec.Project of a plain
// side chat, hence the second check), and a Team Project never has any: it
// runs on the server.
func (s *Shell) projectGrantForSession(sessionID string) string {
	if s == nil {
		return ""
	}
	rec := s.sessionByID(strings.TrimSpace(sessionID))
	if rec == nil {
		return ""
	}
	slug := memory.SanitizeSlug(rec.Project)
	if slug == "" || s.isPrimaryServerTeamProject(slug) {
		return ""
	}
	if !isClaudeProjectInternalRelation(rec.RelationKind) && memory.SanitizeSlug(rec.AnchorProject) != slug {
		return ""
	}
	return slug
}

// projectIDForSession returns the owning Claude Project slug if sessionID is
// either a Project Coordinator or a Project Sub-Thread. The record decides: a
// published project has a new ID, which the "proj-coord-<slug>" of an older
// Main Chat does not follow.
func (s *Shell) projectIDForSession(sessionID string) string {
	if s == nil {
		return ""
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	rec := s.sessionByID(sessionID)
	if rec != nil {
		if slug := memory.SanitizeSlug(rec.Project); slug != "" {
			return slug
		}
		if rec.AnchorProject != "" {
			return rec.AnchorProject
		}
	}
	if strings.HasPrefix(sessionID, "proj-coord-") {
		return strings.TrimPrefix(sessionID, "proj-coord-")
	}
	if rec != nil {
		if len(rec.MountedProjects) > 0 {
			return rec.MountedProjects[0]
		}
	}
	return ""
}
