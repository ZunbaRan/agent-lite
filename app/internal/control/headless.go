package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	piagent "pi-go/pkg/agent"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/botcoord"
	"agentlite/internal/botpool"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/modules"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/pbhost"
	"agentlite/internal/project"
	"agentlite/internal/quick"
	"agentlite/internal/refs"
	"agentlite/internal/scriptcheck"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
)

// HeadlessOptions configures a standalone headless Backend.
type HeadlessOptions struct {
	DataDir      string
	WorkspaceDir string
	SettingPath  string
	AgentDir     string
	SessionDir   string
	Isolated     bool // true when --data or AGENT_LITE_DATA is set
	FakeAgent    bool // true when AGENT_LITE_FAKE=1 or tests inject fake backend
	Backend      agent.Backend

	// ConfineRoot, when set, makes this Headless a confined tenant of a team
	// server: every working directory a request names (session, project,
	// bot) must lie inside it. Empty keeps today's behaviour.
	ConfineRoot string
	// ToolGuard, when set, is asked before every tool call of every agent
	// backend this Headless starts. cwd is that backend's working directory.
	// Returning block == true refuses the call with reason as the tool error.
	ToolGuard func(sessionID, cwd, toolName string, input map[string]any) (block bool, reason string)
	// CodingTools, when set (e.g. by multi-tenant `agent-lite serve`), replaces
	// the built-in read/bash/edit/write tools on every backend this Headless starts.
	CodingTools func(sessionID, cwd string) []piagent.Tool
	// ExtraAllowedRoots, when set, supplies additional canonical directories
	// (such as a session's persistent cloud environment workdir) to MCP and tool guards.
	ExtraAllowedRoots func(sessionID string) []string
	// TeamHost, when set, lets /v1/server/host/* start and stop a team server
	// inside this process. nil reports hosting as unsupported.
	TeamHost TeamHost
	// ThreadAnchor, when set, tells the project a synced thread of this
	// account is anchored to. Synced threads are not in the session list.
	ThreadAnchor func(threadID string) (projectID string, ok bool)
}

type headlessSessionsDisk struct {
	ActiveID string           `json:"active_id"`
	Sessions []SessionSummary `json:"sessions"`
}

// Headless implements Backend directly on top of Agent Lite's shared Go core
// (store, apps, memory, quick, sysmgr, pigo/fake) with zero GUI windows.
type Headless struct {
	dataDir      string
	workspaceDir string
	settingPath  string
	agentDir     string
	sessionDir   string
	fakeAgent    bool
	confineRoot  string
	toolGuard    func(sessionID, cwd, toolName string, input map[string]any) (bool, string)
	codingTools  func(sessionID, cwd string) []piagent.Tool
	extraRoots   func(sessionID string) []string
	team         *TeamDevice
	threadAnchor func(threadID string) (string, bool)

	dir       *store.Dir
	data      *apps.Data
	mem       *memory.Store
	sessDB    *memory.SessionDB
	refGraph  *refs.Graph
	mcpSt     *sysmgr.MCPStore
	skSt    *sysmgr.SkillStore
	connSt  *sysmgr.ConnectorStore
	reg       *capability.Registry
	mcpSrv    *mcpserver.Server
	artifacts *artifact.Service
	pb        *pbhost.Host
	appKit    *appkit.Container
	botSvc    *botpool.Service

	mu         sync.Mutex
	settingsMu sync.Mutex
	sessMu      sync.Mutex
	sessLoadErr error
	chatMu      sync.Mutex
	backend      agent.Backend
	sessBackends map[string]agent.Backend
	backendErr   error
	ready        chan struct{} // closed when NewHeadless is done
	running      bool
	lastUsage    agent.SessionUsage
}

// NewHeadless opens all persistent stores for dataDir and returns a standalone Backend.
func NewHeadless(opts HeadlessOptions) (*Headless, error) {
	dataDir := strings.TrimSpace(opts.DataDir)
	isolated := opts.Isolated
	if dataDir == "" {
		if env := strings.TrimSpace(os.Getenv("AGENT_LITE_DATA")); env != "" {
			dataDir = env
			isolated = true
		} else {
			dataDir = DefaultDataDir()
		}
	} else {
		isolated = true
	}

	settingPath := strings.TrimSpace(opts.SettingPath)
	if settingPath == "" {
		settingPath = ResolveSettingPath(dataDir, isolated)
	}
	workspaceDir := strings.TrimSpace(opts.WorkspaceDir)
	if workspaceDir == "" {
		workspaceDir = ResolveWorkspaceDir(dataDir, isolated)
	}
	agentDir := strings.TrimSpace(opts.AgentDir)
	if agentDir == "" {
		agentDir = filepath.Join(dataDir, "pi-agent")
	}
	sessionDir := strings.TrimSpace(opts.SessionDir)
	if sessionDir == "" {
		sessionDir = filepath.Join(dataDir, "sessions")
	}

	dir, err := store.Open(filepath.Join(dataDir, "data"))
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		return nil, fmt.Errorf("open apps: %w", err)
	}
	mem := memory.Open(workspaceDir)
	_ = mem.EnsureInitialized()
	sessDB, _ := memory.OpenSessionDB(filepath.Join(workspaceDir, "state.db"))

	reg := capability.New()
	h := &Headless{
		dataDir:      dataDir,
		workspaceDir: workspaceDir,
		settingPath:  settingPath,
		agentDir:     agentDir,
		sessionDir:   sessionDir,
		fakeAgent:    opts.FakeAgent || os.Getenv("AGENT_LITE_FAKE") == "1",
		confineRoot:  strings.TrimSpace(opts.ConfineRoot),
		toolGuard:    opts.ToolGuard,
		codingTools:  opts.CodingTools,
		extraRoots:   opts.ExtraAllowedRoots,
		threadAnchor: opts.ThreadAnchor,
		team:         NewTeamDevice(dataDir, opts.TeamHost),
		dir:          dir,
		data:         data,
		mem:          mem,
		sessDB:       sessDB,
		mcpSt:        sysmgr.NewMCPStore(agentDir),
		skSt:         sysmgr.NewSkillStore(agentDir),
		reg:          reg,
		backend:      opts.Backend,
		ready:        make(chan struct{}),
	}
	defer close(h.ready)
	h.connSt = sysmgr.NewConnectorStore(agentDir, h.mcpSt, h.skSt)
	h.team.AttachHooks(h.headlessDeviceHooks())
	h.team.AttachWorkspace(mem, h.headlessTeamHooks())
	h.mcpSrv = mcpserver.New(data, reg, &headlessUI{})
	if rg, rerr := refs.Open(filepath.Join(workspaceDir, "refs.db")); rerr == nil {
		h.refGraph = rg
		h.mcpSrv.RegisterRefTools(rg)
	}
	if artSvc, aerr := artifact.Open(filepath.Join(dataDir, "artifacts")); aerr == nil {
		h.artifacts = artSvc
		h.mcpSrv.SetArtifactService(artSvc)
	}
	h.mcpSrv.SetConnectorStore(h.connSt)
	h.mcpSrv.SetMemoryStore(mem)
	h.mcpSrv.SetMemoryTargetResolver(h.memoryTargetForSession)
	h.mcpSrv.SetTeamProjects(h.team.Projects)
	h.mcpSrv.SetSessionDB(sessDB)
	h.mcpSrv.SetArtifactStudioEnabled(h.IsArtifactStudioEnabled)
	h.mcpSrv.SetSkillRuntime(agentDir, filepath.Join(dataDir, "plugins"), h.disabledSkillsMap, h.disabledAppsMap)
	h.mcpSrv.SetAllowedRootsResolver(func(sessionID string) []string {
		var roots []string
		h.sessMu.Lock()
		disk := h.loadSessionsLocked()
		for _, s := range disk.Sessions {
			if s.ID == sessionID && strings.TrimSpace(s.WorkDir) != "" {
				roots = append(roots, strings.TrimSpace(s.WorkDir))
				break
			}
		}
		h.sessMu.Unlock()
		if sd, err := mem.SessionDir(sessionID); err == nil {
			roots = append(roots, sd)
		}
		if h.extraRoots != nil {
			roots = append(roots, h.extraRoots(sessionID)...)
		}
		roots = append(roots, workspaceDir)
		return roots
	})
	h.initAppContainer()
	privRoot := filepath.Join(dataDir, "private-bots")
	if !isolated {
		privRoot = ""
	}
	if botSvc, berr := botpool.OpenService(botpool.ServiceOptions{
		StateDir:        filepath.Join(dataDir, "state"),
		PrivateBotsRoot: privRoot,
		GlobalWorkspace: workspaceDir,
		MainName:        h.effectiveAgentName(),
	}); berr == nil {
		h.botSvc = botSvc
		h.mcpSrv.SetBotService(botSvc, nil)
	}
	return h, nil
}

// SetProjectThreadController attaches a server- or host-managed Claude Project
// thread orchestrator onto this Headless instance's built-in MCP server.
func (h *Headless) SetProjectThreadController(ctrl mcpserver.ProjectThreadController) {
	if h == nil || h.mcpSrv == nil {
		return
	}
	h.mcpSrv.SetProjectThreadController(ctrl)
}

// Close shuts down any lazily started LLM backend and closes the session DB.
func (h *Headless) Close() error {
	if h == nil {
		return nil
	}
	h.team.Close()
	h.mu.Lock()
	b := h.backend
	h.backend = nil
	sbs := h.sessBackends
	h.sessBackends = nil
	h.mu.Unlock()
	if b != nil {
		_ = b.Close()
	}
	for _, sb := range sbs {
		if sb != nil {
			_ = sb.Close()
		}
	}
	h.closeAppContainer()
	if h.artifacts != nil {
		_ = h.artifacts.Close()
		h.artifacts = nil
	}
	if h.sessDB != nil {
		_ = h.sessDB.Close()
	}
	if h.refGraph != nil {
		_ = h.refGraph.Close()
		h.refGraph = nil
	}
	if h.botSvc != nil {
		_ = h.botSvc.Close()
	}
	return nil
}

// ---------- Lossless Settings Persistence ----------

func (h *Headless) readSettingsMap() map[string]any {
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	return h.readSettingsMapLocked()
}

func (h *Headless) readSettingsMapLocked() map[string]any {
	m := map[string]any{
		"model":              "deepseek-v4-flash",
		"thinking":           "low",
		"language":           "zh",
		"theme":              theme.SkinPaper,
		"shortcut":           "Alt+Shift+Space",
		"ball":               true,
		"dock_icon":          true,
		"mode":               "lite",
		"arrange":            "tidy",
		"cards_layer":        "floating",
		"card_motion":        "hinge",
		"make_room":          true,
		"clip_paused":        false,
		"today_brief":        true,
		"today_review":       true,
		"smart_suggest":      true,
		"auto_approve_local": true,
		"update_alerts":      true,
		"developer_mode":     false,
		"agent_name":         "",
	}
	if b, err := os.ReadFile(h.settingPath); err == nil && len(b) > 0 {
		var disk map[string]any
		if json.Unmarshal(b, &disk) == nil {
			for k, v := range disk {
				m[k] = v
			}
		}
	} else if h.dir != nil {
		var disk map[string]any
		if h.dir.Load("settings.json", &disk) == nil {
			for k, v := range disk {
				m[k] = v
			}
		}
	}
	return m
}

func (h *Headless) updateSettingsMap(fn func(m map[string]any) error) (map[string]any, error) {
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	m := h.readSettingsMapLocked()
	if err := fn(m); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(h.settingPath), 0o700); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if err := store.WriteAtomic(h.settingPath, b); err != nil {
		return nil, err
	}
	return m, nil
}

func mapStr(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return def
}

func mapBool(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

func mapStringSlice(m map[string]any, key string) []string {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	switch xs := v.(type) {
	case []string:
		return slices.Clone(xs)
	case []any:
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func coerceBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes", "on", "enable", "enabled":
			return true, nil
		case "false", "0", "no", "off", "disable", "disabled":
			return false, nil
		}
	case float64:
		return x != 0, nil
	case int:
		return x != 0, nil
	}
	return false, ErrInvalidArg(fmt.Sprintf("expected boolean value, got %v", v))
}

func coerceString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func (h *Headless) effectiveAPIKey(m map[string]any) string {
	if k := mapStr(m, "deepseek_api_key", ""); k != "" {
		return k
	}
	return strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
}

// ---------- Sessions Persistence (compatible with shell/sessions.go) ----------

func (h *Headless) loadSessionsLocked() headlessSessionsDisk {
	var disk headlessSessionsDisk
	if h.dir != nil {
		if err := h.dir.Load("sessions.json", &disk); err != nil {
			h.sessLoadErr = err
		} else {
			h.sessLoadErr = nil
		}
	}
	now := h.data.Now()
	mainIdx := slices.IndexFunc(disk.Sessions, func(r SessionSummary) bool { return r.ID == "main" })
	if mainIdx < 0 {
		disk.Sessions = append([]SessionSummary{{
			ID:        "main",
			Kind:      "main",
			Title:     "Main Workspace",
			CreatedAt: now,
			UpdatedAt: now,
		}}, disk.Sessions...)
	}
	if strings.TrimSpace(disk.ActiveID) == "" {
		disk.ActiveID = "main"
	}
	return disk
}

func (h *Headless) saveSessionsLocked(disk headlessSessionsDisk) error {
	if h.dir == nil {
		return nil
	}
	if h.sessLoadErr != nil {
		return fmt.Errorf("refusing to overwrite unreadable sessions.json: %w", h.sessLoadErr)
	}
	return h.dir.Save("sessions.json", disk)
}

// ---------- Status & Mode ----------

func (h *Headless) Status(ctx context.Context) (StatusResponse, error) {
	st := h.readSettingsMap()
	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	h.sessMu.Unlock()

	h.mu.Lock()
	running := h.running
	u := h.lastUsage
	b := h.backend
	h.mu.Unlock()
	if sp, ok := b.(agent.StatsProvider); ok && sp != nil {
		u = sp.SessionStats()
	}
	kvPct, hasKV := u.LastCacheHitRate()
	memStats := CollectMemoryStats(h.mem)

	return StatusResponse{
		Version:         AppVersion,
		PID:             os.Getpid(),
		DataDir:         h.dataDir,
		WorkspaceDir:    h.workspaceDir,
		Mode:            "headless",
		ActiveSessionID: disk.ActiveID,
		Running:         running,
		Model:           mapStr(st, "model", "deepseek-v4-flash"),
		Thinking:        mapStr(st, "thinking", "low"),
		Theme:           mapStr(st, "theme", theme.SkinPaper),
		Language:        mapStr(st, "language", "zh"),
		HasKey:          h.fakeAgent || h.effectiveAPIKey(st) != "",
		KVHitPct:        kvPct,
		HasKVHit:        hasKV,
		ContextTokens:   u.ContextTokens,
		ContextWindow:   u.ContextWindow,
		Usage:           UsageFromAgent(u),
		MemoryStats:     memStats,
	}, nil
}

func (h *Headless) SetMode(ctx context.Context, req ModeRequest) (ModeResponse, error) {
	raw := strings.ToLower(strings.TrimSpace(req.Mode))
	var persisted, canonical string
	switch raw {
	case "lite":
		persisted, canonical = "lite", "lite"
	case "chat", "panel":
		persisted, canonical = "panel", "chat"
	case "board", "console":
		persisted, canonical = "console", "board"
	case "hide", "hidden":
		return ModeResponse{Mode: "headless", Previous: "headless"}, nil
	default:
		return ModeResponse{}, ErrInvalidArg("invalid mode: " + req.Mode + " (use lite|chat|board|hide)")
	}
	prev := "lite"
	_, err := h.updateSettingsMap(func(m map[string]any) error {
		prev = mapStr(m, "mode", "lite")
		m["mode"] = persisted
		return nil
	})
	if err != nil {
		return ModeResponse{}, ErrInternal(err.Error())
	}
	return ModeResponse{Mode: canonical, Previous: normalizeModeLabel(prev)}, nil
}

func normalizeModeLabel(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "panel", "chat":
		return "chat"
	case "console", "board":
		return "board"
	case "lite":
		return "lite"
	default:
		return m
	}
}

// ---------- Surfaces ----------

func (h *Headless) ListSurfaces(ctx context.Context) (SurfacesResponse, error) {
	var projs []memory.ProjectMeta
	if h.mem != nil {
		projs = h.mem.ListProjects(false)
	}
	var srvs []sysmgr.MCPServer
	if h.mcpSt != nil {
		srvs, _ = h.mcpSt.List()
	}
	return SurfacesResponse{
		Catalog: CanonicalSurfaceCatalog(projs, srvs),
		TornOut: []SurfaceStatus{},
	}, nil
}

func (h *Headless) TearOutSurface(ctx context.Context, id string) (SurfaceStatus, error) {
	return SurfaceStatus{}, ErrUnsupportedHeadless("surface tear-out requires a running Agent Lite desktop instance")
}

func (h *Headless) DockSurface(ctx context.Context, id string) (SurfaceDockResponse, error) {
	return SurfaceDockResponse{}, ErrUnsupportedHeadless("surface dock requires a running Agent Lite desktop instance")
}

// ---------- Chat & Compaction ----------

func (h *Headless) codingToolsFor(sessionID, cwd string) []piagent.Tool {
	if h == nil || h.codingTools == nil {
		return nil
	}
	return h.codingTools(sessionID, cwd)
}

func (h *Headless) ensureBackendLocked() (agent.Backend, error) {
	if h.backend != nil {
		return h.backend, nil
	}
	if h.fakeAgent {
		h.backend = agent.NewFake()
		return h.backend, nil
	}
	st := h.readSettingsMap()
	apiKey := h.effectiveAPIKey(st)
	if apiKey == "" {
		return nil, ErrInvalidArg("DeepSeek API key not configured (set via `agent-lite setting set api-key sk-...`, DEEPSEEK_API_KEY, or AGENT_LITE_FAKE=1)")
	}
	model := mapStr(st, "model", "deepseek-v4-flash")
	thinking := mapStr(st, "thinking", "low")
	h.mcpSrv.SetWebSearch(func() string { return apiKey })
	pg := pigo.New(pigo.Config{
		AgentDir:       h.agentDir,
		Cwd:            h.workspaceDir,
		SessionDir:     h.sessionDir,
		Provider:       "deepseek",
		Model:          model,
		Thinking:       thinking,
		Env:            map[string]string{"DEEPSEEK_API_KEY": apiKey},
		LiteServer:     h.mcpSrv.CoreMCP(),
		StudioServer:   h.mcpSrv.StudioMCP(),
		BeforeToolCall: h.toolGuardFor("main", h.workspaceDir),
		RoutedBuiltins: h.codingToolsFor("main", h.workspaceDir),
	})
	if err := pg.Start(); err != nil {
		return nil, ErrInternal("start pigo backend: " + err.Error())
	}
	h.backend = pg
	return h.backend, nil
}

func (h *Headless) ensureBackendForSessionLocked(rec SessionSummary) (agent.Backend, error) {
	if isSynced(rec) {
		return h.remoteBackendLocked(rec)
	}
	if h.backend != nil || h.fakeAgent {
		return h.ensureBackendLocked()
	}
	if h.sessBackends == nil {
		h.sessBackends = map[string]agent.Backend{}
	}
	if existing, ok := h.sessBackends[rec.ID]; ok && existing != nil {
		return existing, nil
	}
	st := h.readSettingsMap()
	apiKey := h.effectiveAPIKey(st)
	if apiKey == "" {
		return nil, ErrInvalidArg("DeepSeek API key not configured (set via `agent-lite setting set api-key sk-...`, DEEPSEEK_API_KEY, or AGENT_LITE_FAKE=1)")
	}
	model := mapStr(st, "model", "deepseek-v4-flash")
	thinking := mapStr(st, "thinking", "low")
	h.mcpSrv.SetWebSearch(func() string { return apiKey })
	h.mcpSrv.SetSkillRuntime(h.agentDir, filepath.Join(h.dataDir, "plugins"), h.disabledSkillsMap, h.disabledAppsMap)

	sDir := h.sessionDir
	if rec.ID != "" && rec.ID != "main" {
		sDir = filepath.Join(h.workspaceDir, "sessions", rec.ID)
	}
	_ = os.MkdirAll(sDir, 0o700)

	effCwd := strings.TrimSpace(rec.WorkDir)
	if effCwd == "" {
		if rec.ID == "" || rec.ID == "main" {
			effCwd = h.workspaceDir
		} else {
			effCwd = sDir
		}
	}
	_ = os.MkdirAll(effCwd, 0o700)

	kind := strings.ToLower(strings.TrimSpace(rec.Kind))
	if kind == "" {
		if rec.ID == "main" {
			kind = "main"
		} else {
			kind = "side"
		}
	}
	coreSrv, studioSrv, workerSrv := h.mcpSrv.SessionServersForKind(rec.ID, kind, effCwd)
	sysPrompt := h.buildHeadlessSystemPrompt(rec.ID, kind)

	pg := pigo.New(pigo.Config{
		AgentDir:              h.agentDir,
		Cwd:                   effCwd,
		SessionDir:            sDir,
		Provider:              "deepseek",
		Model:                 model,
		Thinking:              thinking,
		SystemPrompt:          sysPrompt,
		Env:                   map[string]string{"DEEPSEEK_API_KEY": apiKey},
		LiteServer:            coreSrv,
		StudioServer:          studioSrv,
		EnableBackgroundTasks: h.confineRoot == "",
		BGArtifactDir:         filepath.Join(sDir, "bg_artifacts"),
		MaxBGConcurrency:      2,
		WorkerServer:          workerSrv,
		BeforeToolCall:        h.toolGuardFor(rec.ID, effCwd),
		RoutedBuiltins:        h.codingToolsFor(rec.ID, effCwd),
	})
	if err := pg.Start(); err != nil {
		return nil, ErrInternal("start pigo backend: " + err.Error())
	}
	h.sessBackends[rec.ID] = pg
	return pg, nil
}

func (h *Headless) ChatSend(ctx context.Context, req ChatSendRequest, emit StreamEmitter) (ChatSendResponse, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return ChatSendResponse{}, ErrInvalidArg("text is required")
	}

	h.chatMu.Lock()
	defer h.chatMu.Unlock()

	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		sessID = disk.ActiveID
	}
	var targetRec *SessionSummary
	for i := range disk.Sessions {
		if disk.Sessions[i].ID == sessID {
			cp := disk.Sessions[i]
			targetRec = &cp
			break
		}
	}
	if targetRec == nil {
		if resolved, ok := h.resolveOrMaterializeBotSessionLocked(&disk, sessID); ok {
			sessID = resolved.ID
			targetRec = &resolved
		}
	}
	if targetRec == nil {
		h.sessMu.Unlock()
		return ChatSendResponse{}, ErrNotFound("session not found: " + sessID)
	}
	sessFile := targetRec.SessionFile
	h.sessMu.Unlock()

	h.mu.Lock()
	b, err := h.ensureBackendForSessionLocked(*targetRec)
	if err != nil {
		h.mu.Unlock()
		return ChatSendResponse{}, err
	}
	h.running = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.running = false
		h.mu.Unlock()
	}()

	if sc, ok := b.(agent.SessionController); ok && sc != nil && sessFile != "" && sc.CurrentSessionFile() != sessFile {
		_, _ = sc.SwitchSession(sessFile)
	}

	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if isSynced(*targetRec) {
		drainEvents(b)
	}
	start := time.Now()
	prompt := text
	if seed := PendingSnapshotSeed(h.mem, targetRec.ID, targetRec.ForkedFrom, targetRec.MsgCount); seed != "" {
		prompt = seed + "\n\n" + text
	}
	if err := b.Prompt(prompt); err != nil {
		return ChatSendResponse{}, ErrInternal("prompt failed: " + err.Error())
	}

	var replyBuf strings.Builder
	var turnErr error
	evCh := b.Events()
loop:
	for {
		select {
		case <-runCtx.Done():
			if isSynced(*targetRec) {
				return ChatSendResponse{}, ErrInternal("stopped waiting; the turn goes on at the team server: " + runCtx.Err().Error())
			}
			_ = b.Abort()
			return ChatSendResponse{}, ErrInternal("chat timed out or cancelled: " + runCtx.Err().Error())
		case ev, ok := <-evCh:
			if !ok {
				break loop
			}
			switch ev.Kind {
			case agent.TextDelta:
				replyBuf.WriteString(ev.Text)
				if emit != nil {
					_ = emit(StreamEvent{Type: "delta", Text: ev.Text})
				}
			case agent.ThinkDelta:
				if emit != nil {
					_ = emit(StreamEvent{Type: "think", Text: ev.Text})
				}
			case agent.ToolStart:
				if emit != nil {
					_ = emit(StreamEvent{Type: "tool_start", Tool: ev.Tool, ToolID: ev.ToolID, Args: ev.Args})
				}
			case agent.ToolEnd:
				if emit != nil {
					_ = emit(StreamEvent{Type: "tool_end", Tool: ev.Tool, ToolID: ev.ToolID, Result: ev.Result, IsError: ev.IsError})
				}
			case agent.Error:
				turnErr = errors.New(ev.Text)
				if emit != nil {
					_ = emit(StreamEvent{Type: "error", Text: ev.Text, IsError: true})
				}
			case agent.TurnDone:
				break loop
			}
		}
	}
	if turnErr != nil && replyBuf.Len() == 0 {
		return ChatSendResponse{}, ErrInternal(turnErr.Error())
	}

	var u agent.SessionUsage
	if sp, ok := b.(agent.StatsProvider); ok && sp != nil {
		u = sp.SessionStats()
		h.mu.Lock()
		h.lastUsage = u
		h.mu.Unlock()
	}
	kvPct, hasKV := u.LastCacheHitRate()
	reply := strings.TrimSpace(replyBuf.String())

	// Persist session file link & message count metadata.
	h.sessMu.Lock()
	disk = h.loadSessionsLocked()
	for i := range disk.Sessions {
		if disk.Sessions[i].ID == sessID {
			disk.Sessions[i].MsgCount += 2
			disk.Sessions[i].Preview = apps.Shorten(reply, 80)
			disk.Sessions[i].UpdatedAt = h.data.Now()
			if sc, ok := b.(agent.SessionController); ok && sc != nil {
				if sf := sc.CurrentSessionFile(); sf != "" {
					disk.Sessions[i].SessionFile = sf
				}
			}
			break
		}
	}
	_ = h.saveSessionsLocked(disk)
	h.sessMu.Unlock()

	return ChatSendResponse{
		SessionID:     sessID,
		Text:          reply,
		Reply:         reply,
		Running:       false,
		ElapsedMs:     time.Since(start).Milliseconds(),
		Usage:         UsageFromAgent(u),
		KVHitPct:      kvPct,
		HasKVHit:      hasKV,
		ContextTokens: u.ContextTokens,
		ContextWindow: u.ContextWindow,
	}, nil
}

func (h *Headless) Compact(ctx context.Context, req CompactRequest) (CompactResponse, error) {
	h.chatMu.Lock()
	defer h.chatMu.Unlock()

	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		sessID = disk.ActiveID
	}
	synced := slices.ContainsFunc(disk.Sessions, func(r SessionSummary) bool { return r.ID == sessID && isSynced(r) })
	h.sessMu.Unlock()
	if synced {
		return CompactResponse{}, ErrInvalidArg(errSyncedCompact.Error())
	}

	h.mu.Lock()
	b, err := h.ensureBackendLocked()
	h.mu.Unlock()
	if err != nil {
		return CompactResponse{}, err
	}
	sc, ok := b.(agent.SessionController)
	if !ok || sc == nil {
		return CompactResponse{SessionID: sessID, Started: true, Summary: "compaction simulated on fake backend"}, nil
	}
	var before, after int
	if sp, ok := b.(agent.StatsProvider); ok && sp != nil {
		before = sp.SessionStats().ContextTokens
	}
	instr := strings.TrimSpace(req.Instructions)
	if instr == "" {
		instr = "Summarize key ongoing topics, decisions, active project slugs, and unfinished tasks concisely."
	}
	if err := sc.Compact(instr); err != nil {
		return CompactResponse{}, ErrInternal("compact failed: " + err.Error())
	}
	if sp, ok := b.(agent.StatsProvider); ok && sp != nil {
		after = sp.SessionStats().ContextTokens
	}
	return CompactResponse{
		SessionID:    sessID,
		Started:      true,
		TokensBefore: before,
		TokensAfter:  after,
	}, nil
}

// ---------- Sessions ----------

func (h *Headless) ListSessions(ctx context.Context) (SessionsResponse, error) {
	h.refreshThreadStubs(ctx)
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	return SessionsResponse{ActiveID: disk.ActiveID, Sessions: disk.Sessions}, nil
}

func (h *Headless) NewSession(ctx context.Context, req NewSessionRequest) (SessionSummary, error) {
	if err := h.confinePath("work_dir", req.WorkDir); err != nil {
		return SessionSummary{}, err
	}
	if req.Home == HomeServer {
		return h.newSyncedSession(ctx, req)
	}
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "side"
	}
	if kind != "side" && kind != "workbench" {
		return SessionSummary{}, ErrInvalidArg("kind must be side or workbench")
	}
	prefix := "side"
	if kind == "workbench" {
		prefix = "wb"
	}
	now := h.data.Now()
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "New " + kind
	}
	rec := SessionSummary{
		ID:        apps.NewID(prefix),
		Kind:      kind,
		Title:     title,
		WorkDir:   strings.TrimSpace(req.WorkDir),
		CreatedAt: now,
		UpdatedAt: now,
	}
	proj := memory.SanitizeSlug(req.Project)
	if proj == "" {
		proj = memory.SanitizeSlug(req.AnchorProject)
	}
	if proj != "" {
		// Headless sessions keep the v1 prompt layout: the project is a mount.
		rec.Project = proj
		rec.MountedProjects = []string{proj}
	}
	rec.ForkedFrom = strings.TrimSpace(req.ForkedFrom)
	disk.Sessions = append(disk.Sessions, rec)
	disk.ActiveID = rec.ID
	if err := h.saveSessionsLocked(disk); err != nil {
		return SessionSummary{}, ErrInternal(err.Error())
	}
	return rec, nil
}

func (h *Headless) SwitchSession(ctx context.Context, id string) (SwitchSessionResponse, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return SwitchSessionResponse{}, ErrInvalidArg("session id is required")
	}
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	if !slices.ContainsFunc(disk.Sessions, func(r SessionSummary) bool { return r.ID == id }) {
		return SwitchSessionResponse{}, ErrNotFound("session not found: " + id)
	}
	disk.ActiveID = id
	if err := h.saveSessionsLocked(disk); err != nil {
		return SwitchSessionResponse{}, ErrInternal(err.Error())
	}
	return SwitchSessionResponse{ActiveID: id}, nil
}

func (h *Headless) DeleteSession(ctx context.Context, id string) (DeleteResponse, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == "main" {
		return DeleteResponse{}, ErrInvalidArg("cannot delete main session")
	}
	if rec, err := h.sessionRecord(id); err == nil && isSynced(rec) {
		if err := h.deleteSyncedSession(ctx, rec); err != nil {
			return DeleteResponse{}, err
		}
		id = rec.ID
	}
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	idx := slices.IndexFunc(disk.Sessions, func(r SessionSummary) bool { return r.ID == id })
	if idx < 0 {
		return DeleteResponse{}, ErrNotFound("session not found: " + id)
	}
	disk.Sessions = slices.Delete(disk.Sessions, idx, idx+1)
	if disk.ActiveID == id {
		disk.ActiveID = "main"
	}
	if err := h.saveSessionsLocked(disk); err != nil {
		return DeleteResponse{}, ErrInternal(err.Error())
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func (h *Headless) SessionMessages(ctx context.Context, id string, limit int) (SessionMessagesResponse, error) {
	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	if id == "" {
		id = disk.ActiveID
	}
	var found *SessionSummary
	for i := range disk.Sessions {
		if disk.Sessions[i].ID == id {
			cp := disk.Sessions[i]
			found = &cp
			break
		}
	}
	h.sessMu.Unlock()
	if found == nil {
		return SessionMessagesResponse{}, ErrNotFound("session not found: " + id)
	}
	var out []ChatMessageSummary
	if isSynced(*found) {
		msgs, err := h.remoteMessages(ctx, *found)
		if err != nil {
			return SessionMessagesResponse{}, err
		}
		return SessionMessagesResponse{SessionID: id, Messages: MessageSummaries(msgs, limit)}, nil
	}
	h.mu.Lock()
	b := h.backend
	h.mu.Unlock()
	if sc, ok := b.(agent.SessionController); ok && sc != nil && (found.SessionFile == "" || sc.CurrentSessionFile() == found.SessionFile) {
		for _, m := range sc.SessionMessages() {
			out = append(out, ChatMessageSummary{
				EntryID:   m.EntryID,
				Role:      m.Role,
				Text:      m.Text,
				Model:     m.Model,
				CreatedAt: time.UnixMilli(m.Timestamp),
				ElapsedMs: m.ElapsedMs,
			})
		}
	}
	if len(out) == 0 && strings.TrimSpace(found.SessionFile) != "" {
		for idx, dm := range pigo.ReadSessionFileMessages(found.SessionFile) {
			out = append(out, ChatMessageSummary{
				ID:        idx + 1,
				EntryID:   dm.EntryID,
				Role:      dm.Role,
				Text:      dm.Text,
				Model:     dm.Model,
				CreatedAt: time.UnixMilli(dm.Timestamp),
				ElapsedMs: dm.ElapsedMs,
			})
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return SessionMessagesResponse{SessionID: id, Messages: out}, nil
}

func (h *Headless) SessionStats(ctx context.Context, id string) (SessionStatsResponse, error) {
	st := h.readSettingsMap()
	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	if id == "" {
		id = disk.ActiveID
	}
	var rec *SessionSummary
	for i := range disk.Sessions {
		if disk.Sessions[i].ID == id {
			cp := disk.Sessions[i]
			rec = &cp
			break
		}
	}
	h.sessMu.Unlock()
	if rec == nil {
		return SessionStatsResponse{}, ErrNotFound("session not found: " + id)
	}
	h.mu.Lock()
	running := h.running
	u := h.lastUsage
	b := h.backend
	h.mu.Unlock()
	if sp, ok := b.(agent.StatsProvider); ok && sp != nil {
		u = sp.SessionStats()
	}
	kvPct, hasKV := u.LastCacheHitRate()
	model := rec.Model
	if model == "" {
		model = mapStr(st, "model", "deepseek-v4-flash")
	}
	thinking := rec.Thinking
	if thinking == "" {
		thinking = mapStr(st, "thinking", "low")
	}
	return SessionStatsResponse{
		SessionID:     id,
		Running:       running,
		MsgCount:      rec.MsgCount,
		Model:         model,
		Thinking:      thinking,
		KVHitPct:      kvPct,
		HasKVHit:      hasKV,
		ContextTokens: u.ContextTokens,
		ContextWindow: u.ContextWindow,
		Usage:         UsageFromAgent(u),
	}, nil
}

// ---------- Settings (Full 21+ Catalog Parity) ----------

func (h *Headless) buildSettingItems(st map[string]any) []SettingItemSnapshot {
	model := mapStr(st, "model", "deepseek-v4-flash")
	thinking := mapStr(st, "thinking", "low")
	skin := mapStr(st, "theme", theme.SkinPaper)
	lang := mapStr(st, "language", "zh")
	hasKey := h.effectiveAPIKey(st) != ""
	keyMask := ""
	if hasKey {
		keyMask = "configured"
	}

	items := []SettingItemSnapshot{
		{ID: "default-model", Tab: "models", TabLabel: "Models & AI", Title: "Default Model & Thinking Depth", Subtitle: model + " · " + thinking, Type: "composite", Value: map[string]any{"model": model, "thinking": thinking}, Options: []string{"deepseek-v4-flash", "deepseek-v4-pro"}},
		{ID: "api-key", Tab: "models", TabLabel: "Models & AI", Title: "DeepSeek API Key", Subtitle: "Stored in setting.json", Type: "string", Value: keyMask},
		{ID: "smart-suggest", Tab: "models", TabLabel: "Models & AI", Title: "Smart Suggestions & Tab Completion", Subtitle: "Context-aware suggestions while typing", Type: "bool", Value: mapBool(st, "smart_suggest", true)},
		{ID: "theme-skin", Tab: "appearance", TabLabel: "General & Appearance", Title: "Theme Skin & Default Launch Mode", Subtitle: "Paper, Dark, or Glass skin", Type: "enum", Value: skin, Options: theme.Skins},
		{ID: "language", Tab: "appearance", TabLabel: "General & Appearance", Title: "Interface Language", Subtitle: "zh or en", Type: "enum", Value: lang, Options: []string{"zh", "en"}},
		{ID: "make-room", Tab: "appearance", TabLabel: "General & Appearance", Title: "Auto Make-Room for Cards", Subtitle: "Move cards out of other apps' way", Type: "bool", Value: mapBool(st, "make_room", true)},
		{ID: "floating-ball", Tab: "appearance", TabLabel: "General & Appearance", Title: "Floating Ball & Dock Icon", Subtitle: "Desktop floating ball visibility", Type: "bool", Value: mapBool(st, "ball", true)},
		{ID: "update-alerts", Tab: "appearance", TabLabel: "General & Appearance", Title: "Update Alerts & In-Place Updates", Subtitle: "Notify on new versions", Type: "bool", Value: mapBool(st, "update_alerts", true)},
		{ID: "developer-mode", Tab: "appearance", TabLabel: "General & Appearance", Title: "Developer Mode", Subtitle: "Cache %, event dots, diagnostics", Type: "bool", Value: mapBool(st, "developer_mode", false)},
		{ID: "global-hotkeys", Tab: "shortcuts", TabLabel: "Shortcuts & Briefings", Title: "Global Hotkeys", Subtitle: "Lite Option+Space, Panel Option+Shift+Space", Type: "string", Value: mapStr(st, "shortcut", "Alt+Shift+Space")},
		{ID: "morning-brief", Tab: "shortcuts", TabLabel: "Shortcuts & Briefings", Title: "Morning Briefing (09:00)", Subtitle: "Daily morning focus summary", Type: "bool", Value: mapBool(st, "today_brief", true)},
		{ID: "evening-review", Tab: "shortcuts", TabLabel: "Shortcuts & Briefings", Title: "Evening Review (After 18:00)", Subtitle: "Evening wrap-up and tomorrow's plan", Type: "bool", Value: mapBool(st, "today_review", true)},
		{ID: "mcp-list", Tab: "connectors", TabLabel: "Connectors & MCP", Title: "External MCP Servers & Exposure", Subtitle: "Manage external MCP servers", Type: "composite", Value: h.mcpNames()},
		{ID: "conn-feishu", Tab: "connectors", TabLabel: "Connectors & MCP", Title: "Feishu / Lark & External Connectors", Subtitle: "Manage Feishu & connector access", Type: "composite", Value: st["feishu"]},
		{ID: "auto-approve-local", Tab: "privacy", TabLabel: "Permissions & Privacy", Title: "Auto-Approve Local Actions", Subtitle: "Run routine local reads/commands silently", Type: "bool", Value: mapBool(st, "auto_approve_local", true)},
		{ID: "perm-screen", Tab: "privacy", TabLabel: "Permissions & Privacy", Title: "macOS System Permissions", Subtitle: "Screen Recording, Accessibility, Disk & Notifications", Type: "composite", Value: "system"},
		{ID: "clip-record", Tab: "privacy", TabLabel: "Permissions & Privacy", Title: "Record Clipboard History", Subtitle: "Pause or resume local clipboard history", Type: "bool", Value: !mapBool(st, "clip_paused", false)},
		{ID: "domain-modules", Tab: "domains", TabLabel: "Business Modules", Title: "Domain Modules & Workspace Slots", Subtitle: "Toggle product, delivery & growth modules", Type: "composite", Value: mapStringSlice(st, "disabled_apps")},
		{ID: "channels-launchd", Tab: "channels", TabLabel: "Channels & Dreams", Title: "Launch at Login, Channels & Memory Dreams", Subtitle: "Configure launchd daemon & channels", Type: "composite", Value: mapStr(st, "mode", "lite")},
		{ID: "a2a-name", Tab: "team", TabLabel: "Team & A2A", Title: "Assistant Name & LAN A2A Collaboration", Subtitle: "External display name", Type: "string", Value: h.effectiveAgentNameFromMap(st)},
		{ID: "rules-optional", Tab: "rules", TabLabel: "Global & Rules", Title: "Team & Personal Rules (USER.md)", Subtitle: "Manage team guidelines and personal rules", Type: "composite", Value: "rules"},
	}

	if h.mcpSt != nil {
		if srvs, err := h.mcpSt.List(); err == nil {
			for _, srv := range srvs {
				if srv.Builtin {
					continue
				}
				items = append(items, SettingItemSnapshot{
					ID:       "mcp-" + srv.Name,
					Tab:      "connectors",
					TabLabel: "Connectors & MCP",
					Title:    "MCP · " + srv.Name,
					Subtitle: srv.EffectiveExposure() + " · " + srv.TransportSummary(),
					Type:     "bool",
					Value:    srv.IsEnabled(),
				})
			}
		}
	}
	return items
}

func (h *Headless) mcpNames() []string {
	if h.mcpSt == nil {
		return nil
	}
	srvs, err := h.mcpSt.List()
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range srvs {
		if !s.Builtin {
			out = append(out, s.Name)
		}
	}
	return out
}

func (h *Headless) ListSettings(ctx context.Context) (SettingsListResponse, error) {
	st := h.readSettingsMap()
	sanitized := make(map[string]any, len(st))
	for k, v := range st {
		if k == "deepseek_api_key" {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				sanitized[k] = "configured"
			}
			continue
		}
		sanitized[k] = v
	}
	return SettingsListResponse{
		Settings: sanitized,
		Items:    h.buildSettingItems(st),
	}, nil
}

func (h *Headless) GetSetting(ctx context.Context, id string) (SettingItemSnapshot, error) {
	canon := NormalizeSettingID(id)
	st := h.readSettingsMap()
	for _, it := range h.buildSettingItems(st) {
		if it.ID == canon {
			return it, nil
		}
	}
	return SettingItemSnapshot{}, ErrNotFound("setting not found: " + id)
}

func (h *Headless) SetSetting(ctx context.Context, id string, value any) (SettingItemSnapshot, error) {
	rawLower := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(id, "surface:"), "setting:")))
	canon := NormalizeSettingID(id)
	if canon == "" {
		return SettingItemSnapshot{}, ErrInvalidArg("setting id is required")
	}

	if strings.HasPrefix(canon, "mcp-") && h.mcpSt != nil {
		srvName := strings.TrimPrefix(canon, "mcp-")
		b, err := coerceBool(value)
		if err != nil {
			return SettingItemSnapshot{}, err
		}
		if err := h.mcpSt.SetEnabled(srvName, b); err != nil {
			return SettingItemSnapshot{}, ErrNotFound(err.Error())
		}
		return h.GetSetting(ctx, canon)
	}

	_, err := h.updateSettingsMap(func(m map[string]any) error {
		switch canon {
		case "default-model":
			switch v := value.(type) {
			case map[string]any:
				if mv, ok := v["model"].(string); ok && strings.TrimSpace(mv) != "" {
					if err := validateModel(mv); err != nil {
						return err
					}
					m["model"] = strings.TrimSpace(mv)
				}
				if tv, ok := v["thinking"].(string); ok && strings.TrimSpace(tv) != "" {
					if err := validateThinking(tv); err != nil {
						return err
					}
					m["thinking"] = strings.ToLower(strings.TrimSpace(tv))
				}
			default:
				s := coerceString(value)
				if rawLower == "thinking" {
					if err := validateThinking(s); err != nil {
						return err
					}
					m["thinking"] = strings.ToLower(s)
					return nil
				}
				if parts := strings.SplitN(s, ":", 2); len(parts) == 2 {
					if err := validateModel(parts[0]); err != nil {
						return err
					}
					if err := validateThinking(parts[1]); err != nil {
						return err
					}
					m["model"] = strings.TrimSpace(parts[0])
					m["thinking"] = strings.ToLower(strings.TrimSpace(parts[1]))
				} else if slices.Contains([]string{"off", "low", "medium", "high", "max"}, strings.ToLower(s)) {
					m["thinking"] = strings.ToLower(s)
				} else {
					if err := validateModel(s); err != nil {
						return err
					}
					m["model"] = s
				}
			}
		case "api-key":
			k := coerceString(value)
			if k != "" && (!strings.HasPrefix(k, "sk-") || len(k) < 10) {
				return ErrInvalidArg("invalid DeepSeek API key (expected sk-...)")
			}
			m["deepseek_api_key"] = k
		case "smart-suggest":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			m["smart_suggest"] = b
		case "theme-skin":
			s := strings.ToLower(coerceString(value))
			if !slices.Contains(theme.Skins, s) {
				return ErrInvalidArg("invalid theme skin: " + s + " (use paper|dark|glass)")
			}
			m["theme"] = s
		case "language":
			s := strings.ToLower(coerceString(value))
			if s != "zh" && s != "en" {
				return ErrInvalidArg("invalid language: " + s + " (use zh|en)")
			}
			m["language"] = s
		case "make-room":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			m["make_room"] = b
		case "floating-ball":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			if rawLower == "dock-icon" || rawLower == "dock" {
				m["dock_icon"] = b
			} else {
				m["ball"] = b
			}
		case "update-alerts":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			m["update_alerts"] = b
		case "developer-mode":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			m["developer_mode"] = b
		case "global-hotkeys":
			s := coerceString(value)
			if s == "" {
				return ErrInvalidArg("shortcut cannot be empty")
			}
			m["shortcut"] = s
		case "morning-brief":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			m["today_brief"] = b
		case "evening-review":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			m["today_review"] = b
		case "auto-approve-local":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			m["auto_approve_local"] = b
		case "clip-record":
			b, err := coerceBool(value)
			if err != nil {
				return err
			}
			m["clip_paused"] = !b
		case "a2a-name":
			s := strings.TrimSpace(coerceString(value))
			m["agent_name"] = s
			if h.botSvc != nil {
				eff := s
				if eff == "" {
					eff = botroster.ResolveMachineAgentName()
				}
				h.botSvc.Roster.SyncMainName(eff)
			}
		default:
			return ErrNotFound("unsupported or read-only setting: " + id)
		}
		return nil
	})
	if err != nil {
		return SettingItemSnapshot{}, err
	}
	return h.GetSetting(ctx, canon)
}

func validateModel(m string) error {
	m = strings.TrimSpace(m)
	if m != "deepseek-v4-flash" && m != "deepseek-v4-pro" {
		return ErrInvalidArg("invalid model: " + m + " (use deepseek-v4-flash|deepseek-v4-pro)")
	}
	return nil
}

func validateThinking(t string) error {
	t = strings.ToLower(strings.TrimSpace(t))
	if !slices.Contains([]string{"off", "low", "medium", "high", "max"}, t) {
		return ErrInvalidArg("invalid thinking level: " + t + " (use off|low|medium|high|max)")
	}
	return nil
}

// ---------- Projects ----------

func (h *Headless) ListProjects(ctx context.Context, includeArchived bool) (ProjectsResponse, error) {
	projs := h.mem.ListProjects(includeArchived)
	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	var mounted []string
	for _, r := range disk.Sessions {
		if r.ID == disk.ActiveID {
			mounted = slices.Clone(r.MountedProjects)
			break
		}
	}
	h.sessMu.Unlock()
	return ProjectsResponse{Projects: projs, Mounted: mounted}, nil
}

func (h *Headless) CreateProject(ctx context.Context, req CreateProjectRequest) (memory.ProjectMeta, error) {
	if err := h.confinePath("work_dir", req.WorkDir); err != nil {
		return memory.ProjectMeta{}, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(req.Name)
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = title
	}
	if id == "" {
		return memory.ProjectMeta{}, ErrInvalidArg("project name or id is required")
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = strings.TrimSpace(req.Summary)
	}
	if req.Publish {
		// A Team Project is created on the server, which names it.
		if !strings.EqualFold(strings.TrimSpace(req.Scope), "shared") {
			return memory.ProjectMeta{}, ErrInvalidArg("only a shared project can be created on the team server")
		}
		team, terr := h.team.connectedTeam()
		if terr != nil {
			return memory.ProjectMeta{}, terr
		}
		inf, cerr := team.CreateShared(ctx, project.CreateInput{Title: title, Kind: req.Kind, Description: desc})
		if cerr != nil {
			return memory.ProjectMeta{}, ProjectAPIError(cerr)
		}
		return inf.ProjectMeta, nil
	}
	meta, err := h.mem.CreateProjectSpace(id, title, req.Kind, desc)
	if err != nil {
		return memory.ProjectMeta{}, ErrInvalidArg(err.Error())
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if req.Isolated && scope == "" {
		scope = "isolated"
	}
	if scope != "" {
		if err := h.mem.SetProjectScope(meta.ID, scope); err != nil {
			return memory.ProjectMeta{}, ErrInvalidArg(err.Error())
		}
		if updated, err := h.mem.GetProject(meta.ID); err == nil {
			meta = updated
		}
	}
	if wd := strings.TrimSpace(req.WorkDir); wd != "" {
		_, _ = h.mem.BindExternalFolder(meta.ID, wd, "")
		if updated, err := h.mem.GetProject(meta.ID); err == nil {
			meta = updated
		}
	}
	return meta, nil
}

func (h *Headless) SetProjectScope(ctx context.Context, id, scope string) (memory.ProjectMeta, error) {
	if err := h.mem.SetProjectScope(id, scope); err != nil {
		return memory.ProjectMeta{}, ErrInvalidArg(err.Error())
	}
	meta, err := h.mem.GetProject(id)
	if err != nil {
		return memory.ProjectMeta{}, ErrNotFound(err.Error())
	}
	return meta, nil
}

func (h *Headless) MountProject(ctx context.Context, projectID, sessionID string) (ProjectMountResponse, error) {
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return ProjectMountResponse{}, ErrInvalidArg("project id is required")
	}
	if _, err := h.mem.GetProject(slug); err != nil {
		return ProjectMountResponse{}, ErrNotFound(err.Error())
	}
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	if strings.TrimSpace(sessionID) == "" {
		sessionID = disk.ActiveID
	}
	for i := range disk.Sessions {
		if disk.Sessions[i].ID == sessionID {
			if !slices.Contains(disk.Sessions[i].MountedProjects, slug) {
				// Vault mount rule: only a new mount is checked.
				if err := h.vaultMountRefusal(disk.Sessions[i], slug); err != nil {
					return ProjectMountResponse{}, err
				}
				disk.Sessions[i].MountedProjects = append(disk.Sessions[i].MountedProjects, slug)
			}
			if disk.Sessions[i].Kind == "side" && disk.Sessions[i].Project == "" {
				disk.Sessions[i].Project = slug
			}
			_ = h.saveSessionsLocked(disk)
			return ProjectMountResponse{SessionID: sessionID, Mounted: slices.Clone(disk.Sessions[i].MountedProjects)}, nil
		}
	}
	return ProjectMountResponse{}, ErrNotFound("session not found: " + sessionID)
}

// headlessProjects is the project registry of the headless workspace.
func (h *Headless) headlessProjects() *project.LocalRegistry {
	return project.NewLocalRegistry(h.mem, project.LocalHooks{})
}

// vaultMountRefusal mirrors the desktop rule (spec 10.4): an isolated project
// is not newly mounted onto a v1 session that already runs with USER.md in
// its system prompt.
func (h *Headless) vaultMountRefusal(rec SessionSummary, slug string) error {
	if h.mem == nil || rec.PromptLayout != "" {
		return nil
	}
	inf, err := h.headlessProjects().Local().EnforcedInfo(context.Background(), slug)
	if err != nil || inf.EffScope != project.ScopeIsolated {
		return nil
	}
	bound := rec.ID == "main" || rec.MsgCount > 0 || strings.TrimSpace(rec.SessionFile) != ""
	if !bound || strings.TrimSpace(h.mem.StaticUserPrompt()) == "" {
		return nil
	}
	return ErrInvalidArg("保密项目需在独立会话中打开: project " + slug + " is isolated; create a new session for it (session new --project " + slug + ") instead of mounting it onto a conversation that already carries your personal profile")
}

// memoryTargetForSession tells the memory tools where a session's durable
// knowledge is written. A session with no vault and no published project
// mounted resolves to personal memory, which is the previous behaviour.
func (h *Headless) memoryTargetForSession(sessionID string) (project.MemoryTarget, project.Info) {
	personal := project.MemoryTarget{Mode: project.MemoryPersonal}
	if h == nil || h.mem == nil {
		return personal, project.Info{}
	}
	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	h.sessMu.Unlock()
	idx := slices.IndexFunc(disk.Sessions, func(r SessionSummary) bool { return r.ID == sessionID })
	anchor := ""
	var mounts []string
	switch {
	case idx >= 0:
		rec := disk.Sessions[idx]
		if rec.PromptLayout != "" {
			anchor = rec.AnchorProject
		}
		mounts = rec.MountedProjects
	case h.threadAnchor != nil:
		anchor, _ = h.threadAnchor(sessionID)
	}
	if anchor == "" && len(mounts) == 0 {
		return personal, project.Info{}
	}
	reg := h.headlessProjects()
	tgt := project.EnforcedMemoryTargetFor(reg, anchor, mounts, memory.ProjectRoutingDecision{})
	if tgt.Mode != project.MemoryProject || tgt.Project == "" {
		return tgt, project.Info{}
	}
	inf, err := reg.Local().EnforcedInfo(context.Background(), tgt.Project)
	if err != nil {
		return personal, project.Info{}
	}
	return tgt, inf
}

func (h *Headless) UnmountProject(ctx context.Context, projectID, sessionID string) (ProjectMountResponse, error) {
	slug := memory.SanitizeSlug(projectID)
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	if strings.TrimSpace(sessionID) == "" {
		sessionID = disk.ActiveID
	}
	for i := range disk.Sessions {
		if disk.Sessions[i].ID == sessionID {
			disk.Sessions[i].MountedProjects = slices.DeleteFunc(disk.Sessions[i].MountedProjects, func(p string) bool {
				return memory.SanitizeSlug(p) == slug
			})
			if memory.SanitizeSlug(disk.Sessions[i].Project) == slug {
				disk.Sessions[i].Project = ""
			}
			_ = h.saveSessionsLocked(disk)
			return ProjectMountResponse{SessionID: sessionID, Mounted: slices.Clone(disk.Sessions[i].MountedProjects)}, nil
		}
	}
	return ProjectMountResponse{}, ErrNotFound("session not found: " + sessionID)
}

func (h *Headless) DeleteProject(ctx context.Context, id string) (DeleteProjectResponse, error) {
	slug := memory.SanitizeSlug(id)
	receipt, err := h.mem.PurgeProject(slug, h.sessDB)
	if err != nil {
		return DeleteProjectResponse{}, ErrNotFound(err.Error())
	}
	// Detach from all persisted sessions cleanly.
	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	changed := false
	for i := range disk.Sessions {
		before := len(disk.Sessions[i].MountedProjects)
		disk.Sessions[i].MountedProjects = slices.DeleteFunc(disk.Sessions[i].MountedProjects, func(p string) bool {
			return memory.SanitizeSlug(p) == slug
		})
		if len(disk.Sessions[i].MountedProjects) != before {
			changed = true
		}
		if memory.SanitizeSlug(disk.Sessions[i].Project) == slug {
			disk.Sessions[i].Project = ""
			changed = true
		}
	}
	if changed {
		_ = h.saveSessionsLocked(disk)
	}
	h.sessMu.Unlock()
	return DeleteProjectResponse{Deleted: true, ID: slug, Receipt: &receipt}, nil
}

// ---------- Personal Apps ----------

func (h *Headless) ListTodos(ctx context.Context, filter string) ([]apps.Todo, error) {
	return listTodosShared(h.data, filter), nil
}

func (h *Headless) CreateTodo(ctx context.Context, req CreateTodoRequest) (apps.Todo, error) {
	return createTodoShared(h.data, req)
}

func (h *Headless) ToggleTodo(ctx context.Context, id string, done *bool) (apps.Todo, error) {
	return toggleTodoShared(h.data, id, done)
}

func (h *Headless) DeleteTodo(ctx context.Context, id string) (DeleteResponse, error) {
	return deleteTodoShared(h.data, id)
}

func (h *Headless) ListNotes(ctx context.Context, query string, limit int) ([]apps.Note, error) {
	return h.data.Notes.Recent(query, limit), nil
}

func (h *Headless) CreateNote(ctx context.Context, req CreateNoteRequest) (apps.Note, error) {
	return createNoteShared(h.data, req)
}

func (h *Headless) DeleteNote(ctx context.Context, id string) (DeleteResponse, error) {
	removed, _, err := h.data.Notes.Delete([]string{id})
	if err != nil {
		return DeleteResponse{}, ErrInternal(err.Error())
	}
	if len(removed) == 0 {
		return DeleteResponse{}, ErrNotFound("note not found: " + id)
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func (h *Headless) ListReminders(ctx context.Context, all bool) ([]apps.Reminder, error) {
	if all {
		return h.data.Reminders.All(), nil
	}
	return h.data.Reminders.Upcoming(), nil
}

func (h *Headless) CreateReminder(ctx context.Context, req CreateReminderRequest) (apps.Reminder, error) {
	return createReminderShared(h.data, req)
}

func (h *Headless) DeleteReminder(ctx context.Context, id string) (DeleteResponse, error) {
	removed, _, err := h.data.Reminders.Cancel([]string{id})
	if err != nil {
		return DeleteResponse{}, ErrInternal(err.Error())
	}
	if len(removed) == 0 {
		return DeleteResponse{}, ErrNotFound("reminder not found: " + id)
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func (h *Headless) ListTimers(ctx context.Context) ([]apps.Timer, error) {
	return h.data.Timers.Running(), nil
}

func (h *Headless) CreateTimer(ctx context.Context, req CreateTimerRequest) (apps.Timer, error) {
	return createTimerShared(h.data, req)
}

func (h *Headless) DeleteTimer(ctx context.Context, id string) (DeleteResponse, error) {
	removed, _ := h.data.Timers.Cancel([]string{id})
	if len(removed) == 0 {
		return DeleteResponse{}, ErrNotFound("timer not found: " + id)
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func (h *Headless) ListSchedules(ctx context.Context, includeCompleted bool) ([]apps.ScheduledTask, error) {
	return h.data.Schedules.List(includeCompleted), nil
}

func (h *Headless) CreateSchedule(ctx context.Context, req CreateScheduleRequest) (apps.ScheduledTask, error) {
	return createScheduleShared(h.data, req)
}

func (h *Headless) TestScheduleScript(ctx context.Context, req TestScheduleScriptRequest) (TestScheduleScriptResponse, error) {
	dbPath := ":memory:"
	if strings.TrimSpace(h.dataDir) != "" {
		dbPath = filepath.Join(h.dataDir, "scriptcheck_state.db")
	}
	st, err := scriptcheck.OpenStateStore(dbPath)
	if err != nil {
		return TestScheduleScriptResponse{}, ErrInternal("open check script state store: " + err.Error())
	}
	defer st.Close()

	scriptSrc := strings.TrimSpace(req.CheckScript)
	meta := scriptcheck.TaskMeta{
		ID:    strings.TrimSpace(req.ScheduleID),
		Title: strings.TrimSpace(req.Title),
		Kind:  strings.TrimSpace(req.Kind),
	}
	mounted := slices.Clone(req.MountedProjects)
	timeoutMs := req.ScriptTimeoutMs
	if meta.ID != "" && h.data != nil && h.data.Schedules != nil {
		if sc, ok := h.data.Schedules.Get(meta.ID); ok {
			if scriptSrc == "" {
				scriptSrc = sc.CheckScript
			}
			if meta.Title == "" {
				meta.Title = sc.Title
			}
			if meta.Kind == "" {
				meta.Kind = string(sc.Kind)
			}
			if timeoutMs <= 0 {
				timeoutMs = sc.ScriptTimeoutMs
			}
			if len(mounted) == 0 {
				mounted = slices.Clone(sc.MountedProjects)
			}
			meta.LastCheckAt = sc.LastCheckAt
			meta.CheckCount = sc.CheckCount
			meta.WakeCount = sc.WakeCount
		}
	}
	if scriptSrc == "" {
		return TestScheduleScriptResponse{}, ErrInvalidArg("check_script is required")
	}
	if meta.Title == "" {
		meta.Title = "Dry-Run Check"
	}
	if meta.Kind == "" {
		meta.Kind = string(apps.ScheduleInterval)
	}

	exec := scriptcheck.NewExecutor(st)
	res, runErr := exec.Run(ctx, scriptcheck.RunRequest{
		ScheduleID: meta.ID,
		Script:     scriptSrc,
		Timeout:    time.Duration(apps.NormalizeScriptTimeoutMs(timeoutMs)) * time.Millisecond,
		DryRun:     true,
		Task:       meta,
		Tools: scriptcheck.BuildHostTools(scriptcheck.HostToolsConfig{
			Data:            h.data,
			Memory:          h.mem,
			WorkspaceRoot:   h.workspaceDir,
			MountedProjects: mounted,
		}),
	})
	if runErr != nil {
		return TestScheduleScriptResponse{}, ErrInvalidArg("check script error: " + runErr.Error())
	}
	return TestScheduleScriptResponse{
		DryRun:          true,
		Wake:            res.Wake,
		Prompt:          res.Prompt,
		PromptTruncated: res.PromptTruncated,
		Tier:            res.Tier,
		CompleteWatch:   res.CompleteWatch,
		ToolCalls:       res.ToolCalls,
		DurationMs:      res.Duration.Milliseconds(),
		StateUpdated:    res.StateDiff.Updated,
		StateDeleted:    res.StateDiff.Deleted,
	}, nil
}

func (h *Headless) DeleteSchedule(ctx context.Context, id string) (DeleteResponse, error) {
	if err := h.data.Schedules.Delete(id); err != nil {
		return DeleteResponse{}, ErrNotFound(err.Error())
	}
	if strings.TrimSpace(h.dataDir) != "" {
		if st, err := scriptcheck.OpenStateStore(filepath.Join(h.dataDir, "scriptcheck_state.db")); err == nil {
			_ = st.DeleteScheduleState(id)
			_ = st.Close()
		}
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func (h *Headless) ListInbox(ctx context.Context, kind, status string) ([]apps.InboxItem, error) {
	return h.data.Inbox.List(kind, status), nil
}

func (h *Headless) CreateInbox(ctx context.Context, req CreateInboxRequest) (apps.InboxItem, error) {
	it, err := h.data.Inbox.Add(apps.NewInboxItem{
		Title:  req.Title,
		Body:   req.Body,
		Kind:   req.Kind,
		Source: req.Source,
	})
	if err != nil {
		return apps.InboxItem{}, ErrInvalidArg(err.Error())
	}
	return it, nil
}

func (h *Headless) ResolveInbox(ctx context.Context, id string, req ResolveInboxRequest) (apps.InboxItem, error) {
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = apps.InboxDone
	}
	it, err := h.data.Inbox.SetStatus(id, status, req.Resolution)
	if err != nil {
		return apps.InboxItem{}, ErrNotFound(err.Error())
	}
	return it, nil
}

func (h *Headless) DeleteInbox(ctx context.Context, id string) (DeleteResponse, error) {
	if err := h.data.Inbox.Delete(id); err != nil {
		return DeleteResponse{}, ErrNotFound(err.Error())
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func (h *Headless) ListIdeas(ctx context.Context, status string) (IdeasResponse, error) {
	lastAt, lastRes := h.data.Ideas.LastScanInfo()
	return IdeasResponse{
		Ideas:      h.data.Ideas.List(apps.IdeaStatus(strings.TrimSpace(status))),
		LastScanAt: lastAt,
		LastResult: lastRes,
	}, nil
}

func (h *Headless) ActionIdeas(ctx context.Context, req IdeasActionRequest) (IdeasResponse, error) {
	if strings.EqualFold(strings.TrimSpace(req.Action), "add") || strings.TrimSpace(req.Title) != "" {
		h.data.Ideas.AddCandidate(apps.IdeaCandidate{
			Title:           req.Title,
			Rationale:       req.Rationale,
			SuggestedPrompt: req.SuggestedPrompt,
			SuggestedKind:   req.SuggestedKind,
			ProjectID:       req.ProjectID,
		})
	}
	return h.ListIdeas(ctx, "")
}

func (h *Headless) DismissIdea(ctx context.Context, id string) (apps.Idea, error) {
	it, err := h.data.Ideas.SetStatus(id, apps.IdeaDismissed)
	if err != nil {
		return apps.Idea{}, ErrNotFound(err.Error())
	}
	return it, nil
}

func (h *Headless) ListArtifacts(ctx context.Context, kind, projectID, query string) (ArtifactsResponse, error) {
	return listArtifactsShared(h.data, h.workspaceDir, kind, projectID, query), nil
}

func (h *Headless) DeleteArtifact(ctx context.Context, id string) (DeleteResponse, error) {
	if err := h.data.Artifacts.DeleteCard(id); err != nil {
		return DeleteResponse{}, ErrNotFound(err.Error())
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func (h *Headless) ListClips(ctx context.Context, query string, limit int) ([]apps.Clip, error) {
	return h.data.Clips.Search(query, apps.ClipAll, limit), nil
}

func (h *Headless) CreateClip(ctx context.Context, req CreateClipRequest) (apps.Clip, error) {
	clip, _, err := h.data.Clips.Add(apps.Captured{Text: req.Text, Source: req.Source})
	if err != nil {
		return apps.Clip{}, ErrInvalidArg(err.Error())
	}
	return clip, nil
}

func (h *Headless) DeleteClip(ctx context.Context, id string) (DeleteResponse, error) {
	removed, _ := h.data.Clips.Delete([]string{id})
	if len(removed) == 0 {
		return DeleteResponse{}, ErrNotFound("clip not found: " + id)
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func (h *Headless) QuickEval(ctx context.Context, query string) (QuickResponse, error) {
	return quickEvalShared(h.data.Now(), query)
}

// ---------- Skills & MCP ----------

func (h *Headless) ListSkills(ctx context.Context) ([]SkillItem, error) {
	st := h.readSettingsMap()
	disabled := map[string]bool{}
	for _, id := range mapStringSlice(st, "disabled_skills") {
		disabled[id] = true
	}
	skills, err := h.skSt.List()
	if err != nil {
		return nil, ErrInternal(err.Error())
	}
	out := make([]SkillItem, 0, len(skills))
	for _, sk := range skills {
		out = append(out, SkillItem{
			ID:          sk.ID,
			Name:        sk.Name,
			Description: sk.Description,
			Enabled:     !disabled[sk.ID],
			Path:        sk.Path,
		})
	}
	return out, nil
}

func (h *Headless) ToggleSkill(ctx context.Context, name string, enabled *bool) (SkillItem, error) {
	id := sysmgr.NormalizeSkillID(name)
	if id == "" {
		return SkillItem{}, ErrInvalidArg("skill name is required")
	}
	var wantEnabled bool
	_, err := h.updateSettingsMap(func(m map[string]any) error {
		cur := mapStringSlice(m, "disabled_skills")
		isDisabled := slices.Contains(cur, id)
		if enabled != nil {
			wantEnabled = *enabled
		} else {
			wantEnabled = isDisabled
		}
		if wantEnabled {
			cur = slices.DeleteFunc(cur, func(x string) bool { return x == id })
		} else if !slices.Contains(cur, id) {
			cur = append(cur, id)
		}
		m["disabled_skills"] = cur
		return nil
	})
	if err != nil {
		return SkillItem{}, ErrInternal(err.Error())
	}
	return SkillItem{ID: id, Name: id, Enabled: wantEnabled}, nil
}

func (h *Headless) ListMCP(ctx context.Context) ([]sysmgr.MCPServer, error) {
	srvs, err := h.mcpSt.List()
	if err != nil {
		return nil, ErrInternal(err.Error())
	}
	return srvs, nil
}

func (h *Headless) ToggleMCP(ctx context.Context, name string, enabled *bool) (sysmgr.MCPServer, error) {
	srvs, err := h.mcpSt.List()
	if err != nil {
		return sysmgr.MCPServer{}, ErrInternal(err.Error())
	}
	var cur *sysmgr.MCPServer
	for i := range srvs {
		if srvs[i].Name == name {
			cp := srvs[i]
			cur = &cp
			break
		}
	}
	if cur == nil {
		return sysmgr.MCPServer{}, ErrNotFound("mcp server not found: " + name)
	}
	next := !cur.IsEnabled()
	if enabled != nil {
		next = *enabled
	}
	if err := h.mcpSt.SetEnabled(name, next); err != nil {
		return sysmgr.MCPServer{}, ErrInvalidArg(err.Error())
	}
	cur.Enabled = &next
	return *cur, nil
}

// ---------- Memory ----------

func (h *Headless) MemorySearch(ctx context.Context, query string, limit int) (MemorySearchResponse, error) {
	return MemorySearchShared(h.mem, query, limit)
}

func (h *Headless) MemoryProfile(ctx context.Context) (MemoryProfileResponse, error) {
	return MemoryProfileShared(h.mem)
}

func (h *Headless) UpdateMemoryProfile(ctx context.Context, req UpdateProfileRequest) (MemoryProfileResponse, error) {
	return UpdateMemoryProfileShared(h.mem, req)
}

func (h *Headless) MemoryWiki(ctx context.Context, project, slug string) (MemoryWikiResponse, error) {
	return MemoryWikiShared(h.mem, project, slug)
}

func (h *Headless) MemoryEvents(ctx context.Context) (memory.Summary, error) {
	return h.mem.List(), nil
}

func (h *Headless) MemoryConflicts(ctx context.Context, project string) (MemoryConflictsResponse, error) {
	return MemoryConflictsShared(h.mem, project)
}

func (h *Headless) ResolveMemoryConflict(ctx context.Context, req ResolveConflictRequest) (memory.WikiPage, error) {
	return ResolveMemoryConflictShared(h.mem, req)
}

func (h *Headless) MemoryDream(ctx context.Context, req DreamRequest) (DreamResponse, error) {
	return MemoryDreamShared(h.mem, req)
}

func (h *Headless) MemoryRules(ctx context.Context) (memory.RulesSnapshot, error) {
	return h.mem.ListRules(), nil
}

func (h *Headless) ToggleMemoryRule(ctx context.Context, id string, enabled *bool) (memory.RuleItem, error) {
	return ToggleMemoryRuleShared(h.mem, id, enabled)
}

// ---------- Cards ----------

func (h *Headless) ListCards(ctx context.Context) (CardsListResponse, error) {
	st := h.readSettingsMap()
	return CardsListResponse{Cards: []CardSummary{}, Arrange: mapStr(st, "arrange", "tidy")}, nil
}

func (h *Headless) OpenCard(ctx context.Context, req OpenCardRequest) (CardSummary, error) {
	return CardSummary{}, ErrUnsupportedHeadless("opening floating cards requires a running Agent Lite desktop instance")
}

func (h *Headless) CloseCard(ctx context.Context, req CloseCardRequest) (CloseCardResponse, error) {
	return CloseCardResponse{}, ErrUnsupportedHeadless("closing floating cards requires a running Agent Lite desktop instance")
}

func (h *Headless) ShowCard(ctx context.Context, req ShowCardRequest) (CardSummary, error) {
	return CardSummary{}, ErrUnsupportedHeadless("showing interactive cards requires a running Agent Lite desktop instance")
}

func (h *Headless) ArrangeCards(ctx context.Context, mode string) (ArrangeCardsResponse, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if !slices.Contains([]string{"tidy", "stack", "group", "free"}, m) {
		return ArrangeCardsResponse{}, ErrInvalidArg("invalid arrange mode: " + mode + " (use tidy|stack|group|free)")
	}
	_, err := h.updateSettingsMap(func(st map[string]any) error {
		st["arrange"] = m
		return nil
	})
	if err != nil {
		return ArrangeCardsResponse{}, ErrInternal(err.Error())
	}
	return ArrangeCardsResponse{Arrange: m}, nil
}

// ---------- Shared Pure-Go Helpers (reusable by both Headless & Shell ControlBridge) ----------

func UsageFromAgent(u agent.SessionUsage) UsageSnapshot {
	return UsageSnapshot{
		Input:         u.Input,
		Output:        u.Output,
		CacheRead:     u.CacheRead,
		CacheWrite:    u.CacheWrite,
		Total:         u.Total,
		ContextTokens: u.ContextTokens,
		ContextWindow: u.ContextWindow,
		Cost:          u.Cost,
		LastInput:     u.LastInput,
		LastCacheRead: u.LastCacheRead,
		LastColdStart: u.LastColdStart,
	}
}

func CollectMemoryStats(mem *memory.Store) MemoryStatsSnapshot {
	if mem == nil {
		return MemoryStatsSnapshot{}
	}
	sum := mem.List()
	projs := mem.ListProjects(false)
	pages := mem.PersonalWiki().ListPages()
	conflicts := 0
	for _, pg := range pages {
		if pg.Conflicts > 0 {
			conflicts += pg.Conflicts
		}
	}
	return MemoryStatsSnapshot{
		Projects:  len(projs),
		WikiPages: len(pages),
		Events:    len(sum.Events),
		Daily:     len(sum.Daily),
		Conflicts: conflicts,
	}
}

func listTodosShared(data *apps.Data, filter string) []apps.Todo {
	f := apps.Filter(strings.ToLower(strings.TrimSpace(filter)))
	if f == "" {
		f = apps.FilterOpen
	}
	if !slices.Contains(apps.ValidFilters, f) {
		f = apps.FilterOpen
	}
	return data.Todos.List(f)
}

func createTodoShared(data *apps.Data, req CreateTodoRequest) (apps.Todo, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return apps.Todo{}, ErrInvalidArg("todo title is required")
	}
	var due *time.Time
	dueTime := false
	if strings.TrimSpace(req.Due) != "" {
		t, hasTime, err := ParseTimeInput(req.Due, data.Now())
		if err != nil {
			return apps.Todo{}, ErrInvalidArg("invalid due date: " + err.Error())
		}
		due = &t
		dueTime = hasTime
	}
	added, _, err := data.Todos.Add(apps.NewTodo{Title: title, Due: due, DueTime: dueTime})
	if err != nil {
		return apps.Todo{}, ErrInvalidArg(err.Error())
	}
	todo := added[0]
	if req.Project != "" || req.Priority != "" {
		if updated, err := data.Todos.SetScheduleMeta(todo.ID, nil, nil, req.Project, req.Priority, nil); err == nil {
			todo = updated
		}
	}
	return todo, nil
}

func toggleTodoShared(data *apps.Data, id string, done *bool) (apps.Todo, error) {
	cur, ok := data.Todos.Get(id)
	if !ok {
		return apps.Todo{}, ErrNotFound("todo not found: " + id)
	}
	target := !cur.Done
	if done != nil {
		target = *done
	}
	changed, _, err := data.Todos.SetDone([]string{id}, target)
	if err != nil {
		return apps.Todo{}, ErrInternal(err.Error())
	}
	if len(changed) > 0 {
		return changed[0], nil
	}
	if updated, ok := data.Todos.Get(id); ok {
		return updated, nil
	}
	return cur, nil
}

func deleteTodoShared(data *apps.Data, id string) (DeleteResponse, error) {
	removed, _, err := data.Todos.Delete([]string{id})
	if err != nil {
		return DeleteResponse{}, ErrInternal(err.Error())
	}
	if len(removed) == 0 {
		return DeleteResponse{}, ErrNotFound("todo not found: " + id)
	}
	return DeleteResponse{Deleted: true, ID: id}, nil
}

func createNoteShared(data *apps.Data, req CreateNoteRequest) (apps.Note, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		body := strings.TrimSpace(req.Body)
		title := strings.TrimSpace(req.Title)
		switch {
		case title != "" && body != "":
			text = title + "\n" + body
		case title != "":
			text = title
		default:
			text = body
		}
	}
	if text == "" {
		return apps.Note{}, ErrInvalidArg("note text/body is required")
	}
	note, _, err := data.Notes.Add(text, req.Tags)
	if err != nil {
		return apps.Note{}, ErrInvalidArg(err.Error())
	}
	return note, nil
}

func createReminderShared(data *apps.Data, req CreateReminderRequest) (apps.Reminder, error) {
	if strings.TrimSpace(req.Text) == "" {
		return apps.Reminder{}, ErrInvalidArg("reminder text is required")
	}
	if strings.TrimSpace(req.At) == "" {
		return apps.Reminder{}, ErrInvalidArg("reminder time (--at) is required")
	}
	at, _, err := ParseTimeInput(req.At, data.Now())
	if err != nil {
		return apps.Reminder{}, ErrInvalidArg("invalid reminder time: " + err.Error())
	}
	rem, _, err := data.Reminders.SetLinked(req.Text, at, req.Project, "", "")
	if err != nil {
		return apps.Reminder{}, ErrInvalidArg(err.Error())
	}
	return rem, nil
}

func createTimerShared(data *apps.Data, req CreateTimerRequest) (apps.Timer, error) {
	var dur time.Duration
	if req.Seconds > 0 {
		dur = time.Duration(req.Seconds) * time.Second
	} else if s := strings.TrimSpace(req.Duration); s != "" {
		if d, err := time.ParseDuration(s); err == nil {
			dur = d
		} else if n, err := strconv.Atoi(s); err == nil {
			dur = time.Duration(n) * time.Second
		} else {
			return apps.Timer{}, ErrInvalidArg("invalid duration: " + s)
		}
	}
	kind := apps.TimerKind(strings.ToLower(strings.TrimSpace(req.Kind)))
	tm, err := data.Timers.Start(dur, req.Label, kind)
	if err != nil {
		return apps.Timer{}, ErrInvalidArg(err.Error())
	}
	return tm, nil
}

func createScheduleShared(data *apps.Data, req CreateScheduleRequest) (apps.ScheduledTask, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(req.Name)
	}
	kind := apps.ScheduleKind(strings.ToLower(strings.TrimSpace(req.Kind)))
	var runAt *time.Time
	var interval time.Duration
	if kind == "" {
		switch {
		case strings.TrimSpace(req.Cron) != "":
			kind = apps.ScheduleCron
		case req.IntervalSeconds > 0:
			kind = apps.ScheduleInterval
		case strings.TrimSpace(req.RunAt) != "":
			kind = apps.ScheduleOnce
		}
	}
	if req.IntervalSeconds > 0 {
		interval = time.Duration(req.IntervalSeconds) * time.Second
	}
	if strings.TrimSpace(req.RunAt) != "" {
		t, _, err := ParseTimeInput(req.RunAt, data.Now())
		if err != nil {
			return apps.ScheduledTask{}, ErrInvalidArg("invalid run_at: " + err.Error())
		}
		runAt = &t
	}
	sc, err := data.Schedules.Add(apps.NewSchedule{
		Title:           title,
		Kind:            kind,
		Action:          apps.ScheduleAction(strings.ToLower(strings.TrimSpace(req.Action))),
		Mode:            req.Mode,
		CheckScript:     req.CheckScript,
		ScriptTimeoutMs: req.ScriptTimeoutMs,
		RunAt:           runAt,
		Interval:        interval,
		CronExpr:        req.Cron,
		Prompt:          req.Prompt,
		TargetSession:   req.TargetSession,
	})
	if err != nil {
		return apps.ScheduledTask{}, ErrInvalidArg(err.Error())
	}
	return sc, nil
}

func listArtifactsShared(data *apps.Data, workspaceDir, kind, projectID, query string) ArtifactsResponse {
	k := strings.ToLower(strings.TrimSpace(kind))
	var out ArtifactsResponse
	if k == "" || k == "all" || k == "cards" {
		out.Cards = data.Artifacts.ListCards(projectID, query)
	}
	if k == "" || k == "all" || k == "files" {
		out.Files = data.Artifacts.ListFiles(workspaceDir, projectID, query)
	}
	return out
}

func quickEvalShared(now time.Time, query string) (QuickResponse, error) {
	if strings.TrimSpace(query) == "" {
		return QuickResponse{}, ErrInvalidArg("query is required")
	}
	ans, ok := quick.Ask(query, now)
	if !ok {
		return QuickResponse{Matched: false}, nil
	}
	return QuickResponse{Matched: true, Kind: ans.Kind, Text: ans.Text, Copy: ans.Copy}, nil
}

// ParseTimeInput accepts RFC3339, Go durations ("10m", "2h"), ISO dates ("2026-12-31"),
// or natural language ("tomorrow 4pm", "in 10 minutes", "10分钟后").
func ParseTimeInput(raw string, now time.Time) (time.Time, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, errors.New("empty time")
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(d), true, nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04", s, now.Location()); err == nil {
		return t, true, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, now.Location()); err == nil {
		return t, false, nil
	}
	if p, ok := apps.ParseDate(s, now); ok {
		return p.At, p.HasTime, nil
	}
	return time.Time{}, false, fmt.Errorf("cannot parse time %q", raw)
}

// ---------- Shared Memory Helpers ----------

func MemorySearchShared(mem *memory.Store, query string, limit int) (MemorySearchResponse, error) {
	if mem == nil {
		return MemorySearchResponse{Query: query}, nil
	}
	if strings.TrimSpace(query) == "" {
		return MemorySearchResponse{}, ErrInvalidArg("search query (q) is required")
	}
	if limit <= 0 {
		limit = 10
	}
	return MemorySearchResponse{
		Query: query,
		Hits:  mem.Search(query, limit),
		Wiki:  mem.PersonalWiki().Search(query, limit),
	}, nil
}

func MemoryProfileShared(mem *memory.Store) (MemoryProfileResponse, error) {
	if mem == nil {
		return MemoryProfileResponse{}, nil
	}
	content, hash, err := mem.Read("user", "")
	if err != nil {
		return MemoryProfileResponse{}, ErrInternal(err.Error())
	}
	return MemoryProfileResponse{
		Content: content,
		Hash:    hash,
		Path:    filepath.Join(mem.Root(), "USER.md"),
	}, nil
}

func UpdateMemoryProfileShared(mem *memory.Store, req UpdateProfileRequest) (MemoryProfileResponse, error) {
	if mem == nil {
		return MemoryProfileResponse{}, ErrInternal("memory store unavailable")
	}
	var (
		hash string
		err  error
	)
	if req.Append {
		hash, err = mem.Append("user", "", req.Content)
	} else {
		hash, err = mem.Write("user", "", req.Content)
	}
	if err != nil {
		return MemoryProfileResponse{}, ErrInvalidArg(err.Error())
	}
	content, _, _ := mem.Read("user", "")
	return MemoryProfileResponse{
		Content: content,
		Hash:    hash,
		Path:    filepath.Join(mem.Root(), "USER.md"),
	}, nil
}

func MemoryWikiShared(mem *memory.Store, project, slug string) (MemoryWikiResponse, error) {
	if mem == nil {
		return MemoryWikiResponse{}, nil
	}
	w := mem.PersonalWiki()
	if strings.TrimSpace(project) != "" {
		pw, err := mem.ProjectWiki(project)
		if err != nil {
			return MemoryWikiResponse{}, ErrNotFound(err.Error())
		}
		w = pw
	}
	if strings.TrimSpace(slug) != "" {
		pg, err := w.ReadPage(slug)
		if err != nil {
			return MemoryWikiResponse{}, ErrNotFound(err.Error())
		}
		return MemoryWikiResponse{Project: project, Page: &pg}, nil
	}
	return MemoryWikiResponse{Project: project, Pages: w.ListPages()}, nil
}

func MemoryConflictsShared(mem *memory.Store, project string) (MemoryConflictsResponse, error) {
	if mem == nil {
		return MemoryConflictsResponse{}, nil
	}
	w := mem.PersonalWiki()
	if strings.TrimSpace(project) != "" {
		pw, err := mem.ProjectWiki(project)
		if err != nil {
			return MemoryConflictsResponse{}, ErrNotFound(err.Error())
		}
		w = pw
	}
	pages := w.ListPages()
	var conflicts []memory.WikiPage
	for _, pg := range pages {
		if pg.Conflicts > 0 {
			conflicts = append(conflicts, pg)
		}
	}
	return MemoryConflictsResponse{Project: project, Conflicts: conflicts}, nil
}

func ResolveMemoryConflictShared(mem *memory.Store, req ResolveConflictRequest) (memory.WikiPage, error) {
	if mem == nil {
		return memory.WikiPage{}, ErrInternal("memory store unavailable")
	}
	if strings.TrimSpace(req.Slug) == "" {
		return memory.WikiPage{}, ErrInvalidArg("slug is required")
	}
	w := mem.PersonalWiki()
	if strings.TrimSpace(req.Project) != "" {
		pw, err := mem.ProjectWiki(req.Project)
		if err != nil {
			return memory.WikiPage{}, ErrNotFound(err.Error())
		}
		w = pw
	}
	pg, err := w.ResolveConflict(req.Slug, req.Resolution)
	if err != nil {
		return memory.WikiPage{}, ErrNotFound(err.Error())
	}
	return pg, nil
}

func MemoryDreamShared(mem *memory.Store, req DreamRequest) (DreamResponse, error) {
	if mem == nil {
		return DreamResponse{}, ErrInternal("memory store unavailable")
	}
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if act == "" {
		act = "propose"
	}
	switch act {
	case "propose":
		p, err := mem.BuildDreamProposal()
		if err != nil {
			return DreamResponse{}, ErrInternal(err.Error())
		}
		return DreamResponse{Action: "propose", Proposal: p}, nil
	case "list":
		ps, err := mem.ListDreamProposals()
		if err != nil {
			return DreamResponse{}, ErrInternal(err.Error())
		}
		return DreamResponse{Action: "list", Proposals: ps}, nil
	case "apply":
		if strings.TrimSpace(req.ID) == "" {
			return DreamResponse{}, ErrInvalidArg("proposal id is required for apply")
		}
		bak, err := mem.ApplyDreamProposal(req.ID)
		if err != nil {
			return DreamResponse{}, ErrInvalidArg(err.Error())
		}
		return DreamResponse{Action: "apply", BackupPath: bak}, nil
	case "discard":
		if strings.TrimSpace(req.ID) == "" {
			return DreamResponse{}, ErrInvalidArg("proposal id is required for discard")
		}
		if err := mem.DiscardDreamProposal(req.ID); err != nil {
			return DreamResponse{}, ErrInvalidArg(err.Error())
		}
		return DreamResponse{Action: "discard", Discarded: true}, nil
	default:
		return DreamResponse{}, ErrInvalidArg("invalid dream action: " + act + " (use propose|list|apply|discard)")
	}
}

func ToggleMemoryRuleShared(mem *memory.Store, id string, enabled *bool) (memory.RuleItem, error) {
	if mem == nil {
		return memory.RuleItem{}, ErrInternal("memory store unavailable")
	}
	snap := mem.ListRules()
	slug := memory.SanitizeSlug(id)
	next := true
	found := false
	for _, r := range snap.Optional {
		if r.Slug == slug {
			found = true
			next = !r.Enabled
			break
		}
	}
	if !found {
		return memory.RuleItem{}, ErrNotFound("optional rule not found: " + id)
	}
	if enabled != nil {
		next = *enabled
	}
	item, err := mem.ToggleOptionalRule(slug, next)
	if err != nil {
		return memory.RuleItem{}, ErrInvalidArg(err.Error())
	}
	return item, nil
}

// Exported shared app helpers so shell/control_bridge.go stays concise and 100% consistent.
func ListTodosShared(data *apps.Data, filter string) []apps.Todo {
	return listTodosShared(data, filter)
}
func CreateTodoShared(data *apps.Data, req CreateTodoRequest) (apps.Todo, error) {
	return createTodoShared(data, req)
}
func ToggleTodoShared(data *apps.Data, id string, done *bool) (apps.Todo, error) {
	return toggleTodoShared(data, id, done)
}
func DeleteTodoShared(data *apps.Data, id string) (DeleteResponse, error) {
	return deleteTodoShared(data, id)
}
func CreateNoteShared(data *apps.Data, req CreateNoteRequest) (apps.Note, error) {
	return createNoteShared(data, req)
}
func CreateReminderShared(data *apps.Data, req CreateReminderRequest) (apps.Reminder, error) {
	return createReminderShared(data, req)
}
func CreateTimerShared(data *apps.Data, req CreateTimerRequest) (apps.Timer, error) {
	return createTimerShared(data, req)
}
func CreateScheduleShared(data *apps.Data, req CreateScheduleRequest) (apps.ScheduledTask, error) {
	return createScheduleShared(data, req)
}
func ListArtifactsShared(data *apps.Data, workspaceDir, kind, projectID, query string) ArtifactsResponse {
	return listArtifactsShared(data, workspaceDir, kind, projectID, query)
}
func QuickEvalShared(now time.Time, query string) (QuickResponse, error) {
	return quickEvalShared(now, query)
}

func (h *Headless) effectiveAgentNameFromMap(st map[string]any) string {
	if raw := strings.TrimSpace(mapStr(st, "agent_name", "")); raw != "" {
		return raw
	}
	return botroster.ResolveMachineAgentName()
}

func (h *Headless) effectiveAgentName() string {
	return h.effectiveAgentNameFromMap(h.readSettingsMap())
}

// ---------- Identity, Multi-Bot, Group & Coordination Headless Handlers ----------

func (h *Headless) GetIdentity(ctx context.Context) (IdentityResponse, error) {
	st := h.readSettingsMap()
	cfgName := strings.TrimSpace(mapStr(st, "agent_name", ""))
	machName := botroster.ResolveMachineAgentName()
	eff := cfgName
	if eff == "" {
		eff = machName
	}
	return IdentityResponse{
		EffectiveName:  eff,
		ConfiguredName: cfgName,
		MachineName:    machName,
		UsingMachine:   cfgName == "",
		AgentID:        strings.TrimSpace(mapStr(st, "agent_id", "")),
	}, nil
}

func (h *Headless) SetIdentity(ctx context.Context, req SetIdentityRequest) (IdentityResponse, error) {
	next := strings.TrimSpace(req.Name)
	if req.Clear {
		next = ""
	}
	_, err := h.updateSettingsMap(func(m map[string]any) error {
		m["agent_name"] = next
		return nil
	})
	if err != nil {
		return IdentityResponse{}, err
	}
	if h.botSvc != nil {
		eff := next
		if eff == "" {
			eff = botroster.ResolveMachineAgentName()
		}
		h.botSvc.Roster.SyncMainName(eff)
	}
	return h.GetIdentity(ctx)
}

func (h *Headless) ListBots(ctx context.Context, includePrivate bool) (BotsListResponse, error) {
	if h.botSvc == nil {
		return BotsListResponse{}, ErrInternal("bot service unavailable")
	}
	bots := h.botSvc.Roster.List(includePrivate)
	return BotsListResponse{Bots: bots, Count: len(bots)}, nil
}

func (h *Headless) CreateBot(ctx context.Context, req BotCreateRequest) (botroster.BotProfile, error) {
	if h.botSvc == nil {
		return botroster.BotProfile{}, ErrInternal("bot service unavailable")
	}
	if err := h.confinePath("work_dir", req.WorkDir); err != nil {
		return botroster.BotProfile{}, err
	}
	bp, err := h.botSvc.Roster.Create(botroster.CreateBotRequest{
		Name:           req.Name,
		Handle:         req.Handle,
		Role:           req.Role,
		SystemPrompt:   req.SystemPrompt,
		Private:        req.Private,
		Model:          req.Model,
		Thinking:       req.Thinking,
		WorkDir:        req.WorkDir,
		PermissionMode: req.PermissionMode,
		MCPStates:      req.MCPStates,
		SkillStates:    req.SkillStates,
	})
	if err != nil {
		return botroster.BotProfile{}, ErrInvalidArg(err.Error())
	}
	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	_, _ = h.resolveOrMaterializeBotSessionLocked(&disk, bp.ID)
	h.sessMu.Unlock()
	return bp, nil
}

func (h *Headless) resolveBotProfileForSession(raw string) (botroster.BotProfile, bool) {
	if h == nil || h.botSvc == nil {
		return botroster.BotProfile{}, false
	}
	q := strings.TrimSpace(raw)
	if q == "" || q == "main" {
		return botroster.BotProfile{}, false
	}
	q = strings.TrimPrefix(q, "bot-sess-")
	if strings.HasPrefix(q, "sess-bot-") {
		// active_session format: sess-bot-xxxxxxxx-part1 -> bot-xxxxxxxx
		rem := strings.TrimPrefix(q, "sess-")
		if idx := strings.Index(rem, "-part"); idx > 0 {
			q = rem[:idx]
		} else {
			q = rem
		}
	}
	bp, ok := h.botSvc.Roster.Get(q, true)
	if !ok || bp.ID == botroster.MainBotID {
		return botroster.BotProfile{}, false
	}
	return bp, true
}

func (h *Headless) resolveOrMaterializeBotSessionLocked(disk *headlessSessionsDisk, rawID string) (SessionSummary, bool) {
	bp, ok := h.resolveBotProfileForSession(rawID)
	if !ok {
		return SessionSummary{}, false
	}
	canonID := "bot-sess-" + bp.ID
	for i := range disk.Sessions {
		if disk.Sessions[i].ID == canonID {
			if strings.TrimSpace(disk.Sessions[i].WorkDir) == "" && strings.TrimSpace(bp.WorkDir) != "" {
				disk.Sessions[i].WorkDir = strings.TrimSpace(bp.WorkDir)
				_ = h.saveSessionsLocked(*disk)
			}
			return disk.Sessions[i], true
		}
	}
	now := h.data.Now()
	rec := SessionSummary{
		ID:        canonID,
		Kind:      "bot",
		Title:     bp.Name,
		WorkDir:   strings.TrimSpace(bp.WorkDir),
		CreatedAt: now,
		UpdatedAt: now,
	}
	disk.Sessions = append(disk.Sessions, rec)
	_ = h.saveSessionsLocked(*disk)
	return rec, true
}

func (h *Headless) disabledSkillsMap() map[string]bool {
	out := map[string]bool{}
	if h == nil {
		return out
	}
	st := h.readSettingsMap()
	for _, id := range mapStringSlice(st, "disabled_skills") {
		id = strings.TrimSpace(id)
		if id != "" {
			out[id] = true
		}
	}
	return out
}

func (h *Headless) disabledAppsMap() map[string]bool {
	out := map[string]bool{}
	if h == nil {
		return out
	}
	st := h.readSettingsMap()
	for _, id := range mapStringSlice(st, "disabled_apps") {
		id = strings.TrimSpace(id)
		if id != "" {
			out[id] = true
		}
	}
	return out
}

func isModuleDisabledInStateJSON(statePath, modID string) (bool, bool) {
	b, err := os.ReadFile(statePath)
	if err != nil || len(b) == 0 {
		return false, false
	}
	var root map[string]any
	if json.Unmarshal(b, &root) != nil || root == nil {
		return false, false
	}
	checkVal := func(v any) (bool, bool) {
		switch tv := v.(type) {
		case bool:
			return !tv, true
		case map[string]any:
			if en, ok := tv["enabled"].(bool); ok {
				return !en, true
			}
			if dis, ok := tv["disabled"].(bool); ok {
				return dis, true
			}
		}
		return false, false
	}
	for _, key := range []string{modID, "module:" + modID, "plugin:" + modID} {
		if v, exists := root[key]; exists {
			if dis, ok := checkVal(v); ok {
				return dis, true
			}
		}
		if mods, ok := root["modules"].(map[string]any); ok {
			if v, exists := mods[key]; exists {
				if dis, ok := checkVal(v); ok {
					return dis, true
				}
			}
		}
	}
	if disList, ok := root["disabled"].([]any); ok {
		for _, item := range disList {
			if s, ok := item.(string); ok {
				s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "module:"), "plugin:")
				if s == modID {
					return true, true
				}
			}
		}
	}
	return false, false
}

// IsArtifactStudioEnabled reports whether the built-in `artifact-studio` module
// is enabled in Headless settings and module registry state files.
func (h *Headless) IsArtifactStudioEnabled() bool {
	if h == nil {
		return false
	}
	modID := oabridge.BuiltinModuleID
	for _, m := range []map[string]bool{h.disabledAppsMap(), h.disabledSkillsMap()} {
		if m[modID] || m["module:"+modID] || m["plugin:"+modID] {
			return false
		}
	}
	seen := map[string]bool{}
	for _, base := range []string{h.workspaceDir, h.dataDir} {
		base = strings.TrimSpace(base)
		if base == "" {
			continue
		}
		modDir := filepath.Clean(filepath.Join(base, "modules"))
		if seen[modDir] {
			continue
		}
		seen[modDir] = true
		if rec, found, err := modules.NewStateStore(modDir).GetInstalled(modID); err == nil && found && !rec.Enabled {
			return false
		}
		if dis, ok := isModuleDisabledInStateJSON(filepath.Join(modDir, "state.json"), modID); ok && dis {
			return false
		}
	}
	return true
}

func (h *Headless) buildHeadlessSystemPrompt(sessID, kind string) string {
	memSnap := ""
	if h.mem != nil {
		memSnap = strings.TrimSpace(h.mem.StaticUserPrompt())
	}
	if memSnap == "" {
		memSnap = "(No saved user preferences yet.)"
	}
	studioEnabled := h.IsArtifactStudioEnabled()
	if kind == "bot" {
		if bp, ok := h.resolveBotProfileForSession(sessID); ok {
			var prefix string
			if cs, err := h.botSvc.CapabilitySession(bp.ID); err == nil {
				prefix = cs.OnTurnStart()
			} else {
				prefix = botroster.BuildBotSystemPrompt(bp, nil)
			}
			studioLine := ""
			if studioEnabled {
				studioLine = "- Output routing ladder: (1) explaining formulas/parameter trade-offs -> inline ```readex `<Lab>` block (`$...$`/`$$...$$` math, honor `[view_state]`); (2) persistent user-entered records/tools -> `skill_read(\"module:artifacts-builder\")` + `artifact_builder`; (3) collaborative `docs`, `design` (.html), `design-system`, `slides`, `sheets`, `whiteboard`, or `verify` -> `skill_read(\"module:artifact-studio\")` FIRST + `artifact_studio` (`check` `problems: 0`); (4) bespoke freeform DOM/Canvas widgets -> `send_widget`.\n"
			}
			tail := "## Specialist Execution & Verification Rules\n" +
				"- You have full local execution (`bash`, `read`, `write`, `edit`, `grep`, `find`, `ls`, `subagent`, `bg_proc_*`) plus `quick_calc`, `web_search`, `memory`, `artifact_studio`, `artifact_manage`, `send_file`, `send_media`, `send_widget`, and `show_card`.\n" +
				"- Use `quick_calc` for arithmetic, unit conversions, and time zones; verify code changes with real tests (`pytest`, `go test -race`, `node --test`) and keep git repos clean (`__pycache__`/temp files removed before final commits).\n" +
				studioLine +
				"- User Profile (USER.md):\n" + memSnap
			return strings.TrimSpace(prefix) + "\n\n" + tail
		}
	}
	renderTemplate := func(raw string, isWB bool) string {
		disabled := h.disabledSkillsMap()
		if isWB {
			for _, ex := range []string{"agent-lite-design", "agent-lite-app-builder", "agent-lite-proactive", "agent-lite-check-script", "koi-pond", "pixel-stroll", "legal-practice"} {
				disabled[ex] = true
			}
		}
		skillsIdx := ""
		if h.skSt != nil {
			skillsIdx = h.skSt.CatalogSection(disabled)
		}
		if studioEnabled {
			skillsIdx += "\n- module:artifact-studio (Artifacts Studio): Create, revise, validate, review, and share Docs, Design (.html), Design System, Slides, Sheets, Whiteboard, and Verify studio artifacts via artifact_studio.\n"
		}
		out := strings.Replace(raw, "{{skills}}", skillsIdx, 1)
		out = strings.Replace(out, "{{memory}}", memSnap, 1)
		if h.reg != nil {
			out = strings.Replace(out, "{{capabilities}}", h.reg.SystemList(), 1)
		} else {
			out = strings.Replace(out, "{{capabilities}}", "", 1)
		}
		if !studioEnabled {
			var filtered []string
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, "module:artifact-studio") {
					continue
				}
				filtered = append(filtered, line)
			}
			out = strings.Join(filtered, "\n")
		}
		return out
	}
	if kind == "workbench" {
		if b, err := os.ReadFile(filepath.Join(h.agentDir, "SYSTEM_WORKBENCH.md")); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return renderTemplate(string(b), true)
		}
		return renderTemplate(DefaultWorkbenchSystemPrompt, true)
	}
	if b, err := os.ReadFile(filepath.Join(h.agentDir, "SYSTEM.md")); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return renderTemplate(string(b), false)
	}
	return renderTemplate(DefaultSystemPrompt, false)
}

func (h *Headless) UpdateBot(ctx context.Context, req BotUpdateRequest) (botroster.BotProfile, error) {
	if h.botSvc == nil {
		return botroster.BotProfile{}, ErrInternal("bot service unavailable")
	}
	target, ok := h.botSvc.Roster.Get(req.ID, true)
	if !ok {
		return botroster.BotProfile{}, ErrNotFound("bot not found: " + req.ID)
	}
	if req.WorkDir != nil {
		if err := h.confinePath("work_dir", *req.WorkDir); err != nil {
			return botroster.BotProfile{}, err
		}
	}
	bp, err := h.botSvc.Roster.Update(target.ID, botroster.UpdateBotPatch{
		Name:           req.Name,
		Handle:         req.Handle,
		Role:           req.Role,
		SystemPrompt:   req.SystemPrompt,
		Private:        req.Private,
		Model:          req.Model,
		Thinking:       req.Thinking,
		WorkDir:        req.WorkDir,
		PermissionMode: req.PermissionMode,
		MCPStates:      req.MCPStates,
		SkillStates:    req.SkillStates,
	})
	if err != nil {
		return botroster.BotProfile{}, ErrInvalidArg(err.Error())
	}
	h.botSvc.InvalidateCapabilitySession(target.ID)
	return bp, nil
}

func (h *Headless) StopBot(ctx context.Context, id string) (botroster.BotProfile, error) {
	if h.botSvc == nil {
		return botroster.BotProfile{}, ErrInternal("bot service unavailable")
	}
	target, ok := h.botSvc.Roster.Get(id, true)
	if !ok {
		return botroster.BotProfile{}, ErrNotFound("bot not found: " + id)
	}
	bp, err := h.botSvc.Roster.Stop(target.ID)
	if err != nil {
		return botroster.BotProfile{}, ErrInvalidArg(err.Error())
	}
	return bp, nil
}

func (h *Headless) DeleteBot(ctx context.Context, id string) (DeleteResponse, error) {
	if h.botSvc == nil {
		return DeleteResponse{}, ErrInternal("bot service unavailable")
	}
	target, ok := h.botSvc.Roster.Get(id, true)
	if !ok {
		return DeleteResponse{}, ErrNotFound("bot not found: " + id)
	}
	if err := h.botSvc.Roster.Delete(target.ID); err != nil {
		return DeleteResponse{}, ErrInvalidArg(err.Error())
	}
	return DeleteResponse{ID: target.ID, Deleted: true}, nil
}

func (h *Headless) ListGroups(ctx context.Context) (GroupsListResponse, error) {
	if h.botSvc == nil {
		return GroupsListResponse{}, ErrInternal("bot service unavailable")
	}
	grps := h.botSvc.Rooms.ListGroups()
	return GroupsListResponse{Groups: grps, Count: len(grps)}, nil
}

func (h *Headless) CreateGroup(ctx context.Context, req GroupCreateRequest) (botroom.GroupProfile, error) {
	if h.botSvc == nil {
		return botroom.GroupProfile{}, ErrInternal("bot service unavailable")
	}
	grp, err := h.botSvc.Rooms.CreateGroup(botroom.CreateGroupRequest{
		Name:               req.Name,
		Mode:               botroom.ParseRoomMode(req.Mode),
		AdminBotID:         req.AdminBotID,
		MemberIDs:          req.Members,
		ScopeKey:           req.ScopeKey,
		BridgePrivateBrief: req.BridgePrivateBrief,
	})
	if err != nil {
		return botroom.GroupProfile{}, ErrInvalidArg(err.Error())
	}
	return grp, nil
}

func (h *Headless) InviteGroupMember(ctx context.Context, req GroupMemberRequest) (botroom.GroupProfile, error) {
	if h.botSvc == nil {
		return botroom.GroupProfile{}, ErrInternal("bot service unavailable")
	}
	grp, err := h.botSvc.Rooms.InviteMember(req.GroupID, req.BotID)
	if err != nil {
		return botroom.GroupProfile{}, ErrInvalidArg(err.Error())
	}
	return grp, nil
}

func (h *Headless) RemoveGroupMember(ctx context.Context, req GroupMemberRequest) (botroom.GroupProfile, error) {
	if h.botSvc == nil {
		return botroom.GroupProfile{}, ErrInternal("bot service unavailable")
	}
	grp, err := h.botSvc.Rooms.RemoveMember(req.GroupID, req.BotID)
	if err != nil {
		return botroom.GroupProfile{}, ErrInvalidArg(err.Error())
	}
	return grp, nil
}

func (h *Headless) PostGroupMessage(ctx context.Context, req GroupPostRequest) (GroupPostResponse, error) {
	if h.botSvc == nil {
		return GroupPostResponse{}, ErrInternal("bot service unavailable")
	}
	grp, ok := h.botSvc.Rooms.GetGroup(req.GroupID)
	if !ok {
		return GroupPostResponse{}, ErrNotFound("group not found: " + req.GroupID)
	}
	entry, disp, err := h.botSvc.PostToGroup(ctx, req.SenderID, grp.ID, req.Message, req.Intent, req.Targets)
	if err != nil {
		return GroupPostResponse{}, ErrInvalidArg(err.Error())
	}
	return GroupPostResponse{Entry: entry, Dispatched: disp}, nil
}

func (h *Headless) CoordStatus(ctx context.Context) (botcoord.StatusSnapshot, error) {
	if h.botSvc == nil {
		return botcoord.StatusSnapshot{}, ErrInternal("bot service unavailable")
	}
	return h.botSvc.Coord.Status()
}

func (h *Headless) CoordWaits(ctx context.Context, botID string) (CoordWaitsResponse, error) {
	if h.botSvc == nil {
		return CoordWaitsResponse{}, ErrInternal("bot service unavailable")
	}
	waits, err := h.botSvc.Coord.ListOpenWaits(botID)
	if err != nil {
		return CoordWaitsResponse{}, ErrInternal(err.Error())
	}
	return CoordWaitsResponse{Waits: waits, Count: len(waits)}, nil
}

func (h *Headless) CoordResume(ctx context.Context, workID string) (botcoord.WorkRecord, error) {
	if h.botSvc == nil {
		return botcoord.WorkRecord{}, ErrInternal("bot service unavailable")
	}
	if strings.TrimSpace(workID) == "" {
		return botcoord.WorkRecord{}, ErrInvalidArg("work_id is required")
	}
	wk, err := h.botSvc.Coord.ResumeWork(workID)
	if err != nil {
		return botcoord.WorkRecord{}, ErrInvalidArg(err.Error())
	}
	return wk, nil
}

func (h *Headless) CoordStop(ctx context.Context, req CoordWorkActionRequest) (DeleteResponse, error) {
	if h.botSvc == nil {
		return DeleteResponse{}, ErrInternal("bot service unavailable")
	}
	if strings.TrimSpace(req.BotID) != "" {
		if err := h.botSvc.Coord.StopBotWorks(req.BotID); err != nil {
			return DeleteResponse{}, ErrInvalidArg(err.Error())
		}
		return DeleteResponse{ID: req.BotID, Deleted: true}, nil
	}
	if strings.TrimSpace(req.WorkID) == "" {
		return DeleteResponse{}, ErrInvalidArg("work_id or bot_id is required")
	}
	if _, err := h.botSvc.Coord.StopWork(req.WorkID); err != nil {
		return DeleteResponse{}, ErrInvalidArg(err.Error())
	}
	return DeleteResponse{ID: req.WorkID, Deleted: true}, nil
}

// headlessUI is a minimal no-op mcpserver.UI for standalone pigo runs.
type headlessUI struct{}

func (*headlessUI) ShowChips([]capability.Chip)                                     {}
func (*headlessUI) OpenFragment(id string, _ map[string]string) (string, string, error) {
	return "headless-" + id, "headless mode: no GUI window", nil
}
func (*headlessUI) UpdateFragment(string, map[string]string) (string, error) {
	return "headless mode: no GUI window", nil
}
func (*headlessUI) CloseFragment(string) error                              { return nil }
func (*headlessUI) ShowCard(card.Card)                                      {}
func (*headlessUI) Confirm(context.Context, mcpserver.ConfirmRequest) bool  { return false }
func (*headlessUI) CopyText(string) error                                   { return nil }
func (*headlessUI) BeforeTool(context.Context, string, []byte) func(string, bool) {
	return func(string, bool) {}
}
