// Package mcpserver is the local MCP server the agent drives the app with
// (plan §7.3). It listens on 127.0.0.1 with a random port and a bearer
// token per launch. Tools run in Go next to the UI; destructive ones block
// until the user answers a confirm card.
package mcpserver

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/a2a"
	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/botpool"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/modules/strictoffice"
	"agentlite/internal/pbhost"
	"agentlite/internal/project"
	"agentlite/internal/scriptcheck"
	"agentlite/internal/sysmgr"
	"agentlite/pkg/appkit"
)

// EditableConfirmField describes a single parameter inside a confirmation card
// that the user can tweak inline before approving execution.
type EditableConfirmField struct {
	Key           string `json:"key"`
	Label         string `json:"label"`
	Value         string `json:"value"`
	OriginalValue string `json:"original_value,omitempty"`
}

// ConfirmResponse carries the user's approval decision plus any inline-edited
// arguments, recursively redacted execution input, and approved content digest.
type ConfirmResponse struct {
	Approved      bool              `json:"approved"`
	EditedArgs    map[string]string `json:"edited_args,omitempty"`
	MutatedInput  map[string]any    `json:"mutated_input,omitempty"`
	ContentDigest string            `json:"content_digest,omitempty"`
}

// ConfirmRequest is what a confirm card shows.
type ConfirmRequest struct {
	Title          string                 // "Delete 2 todos?"
	Items          []string               // exactly what will change
	Verb           string                 // the button: "Delete", "Cancel reminders"
	Detail         string
	EditableFields []EditableConfirmField // optional inline-editable parameters
	ReadOnlyArgs   bool                   // true when transport cannot apply edited/redacted args (e.g. external ACP)
}

// OutboundSendVerifyRequest describes a live outbound file/media delivery
// checked immediately before reading/sending bytes.
type OutboundSendVerifyRequest struct {
	SessionID  string
	ToolName   string
	FilePath   string
	RawPath    string
	ArtifactID string
	RevisionID string
	Caption    string
}

// UI is what tools need from the app's interface. Calls come from MCP
// handler goroutines; implementations hop to the main thread themselves.
type UI interface {
	ShowChips(chips []capability.Chip)
	// OpenFragment opens a fragment and returns its instance ID and a
	// content-free summary for the agent.
	OpenFragment(id string, params map[string]string) (instance, summary string, err error)
	UpdateFragment(instance string, params map[string]string) (summary string, err error)
	CloseFragment(instance string) error
	ShowCard(c card.Card)
	// Confirm shows a confirm card and blocks until the user answers or
	// ctx ends. It reports whether the user confirmed.
	Confirm(ctx context.Context, req ConfirmRequest) bool
	// CopyText puts text on the clipboard.
	CopyText(text string) error
	// BeforeTool runs before every tool, with the tool's name and its
	// arguments as JSON. It may wait: while the user's pointer is on the
	// card the tool changes, the agent yields (PROTOTYPE_V4 §2). It
	// returns what runs after the tool, with the result's text.
	BeforeTool(ctx context.Context, name string, args []byte) (after func(result string, isErr bool))
}

// WindowInfo describes one open desktop card/window for simulated-UI control.
type WindowInfo struct {
	Instance string `json:"instance"`
	ID       string `json:"id"`
	Title    string `json:"title"`
	X        int    `json:"x"`
	Y        int    `json:"y"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Group    string `json:"group"`
	Stowed   bool   `json:"stowed,omitempty"`
	InBoard  string `json:"in_board,omitempty"`
	Focused  bool   `json:"focused,omitempty"`
}

// DesktopSnapshot describes the live Agent Lite desktop state.
type DesktopSnapshot struct {
	Arrange     string       `json:"arrange"`
	Mode        string       `json:"mode"`
	Theme       string       `json:"theme"`
	Language    string       `json:"language"`
	SessionLang string       `json:"session_lang,omitempty"`
	ActiveBoard string       `json:"active_board,omitempty"`
	WorkArea    [4]int       `json:"work_area"` // [x, y, width, height]
	Windows     []WindowInfo `json:"windows"`
}

// DesktopController is optionally implemented by UI to give the agent full,
// visible, simulated-UI control over every card, position, size, arrangement,
// board, and app setting (with the agent's own visible pointer & animations).
type DesktopController interface {
	DesktopSnapshot() DesktopSnapshot
	MoveCard(ctx context.Context, target string, x, y *int, dx, dy int, anchor string) (WindowInfo, error)
	ResizeCard(ctx context.Context, target string, width, height int) (WindowInfo, error)
	ArrangeDesktop(ctx context.Context, action, target, group, boardID string) (string, error)
	ControlApp(ctx context.Context, setting, value string) (string, error)
}

// ToolInfo describes a registered tool, for the Tools & hooks card.
type ToolInfo struct {
	Name, Desc string
	Confirm    bool // destructive: blocks on a confirm card
}

var (
	toolsMu sync.Mutex
	tools   = map[string]ToolInfo{}
)

// Tools lists every tool the server registers, by name.
func Tools() []ToolInfo {
	toolsMu.Lock()
	defer toolsMu.Unlock()
	out := make([]ToolInfo, 0, len(tools))
	for _, t := range tools {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ConfirmTimeout is how long a confirm card waits (plan §7.3).
const ConfirmTimeout = 120 * time.Second

// Server is the running MCP server.
type Server struct {
	Data  *apps.Data
	Reg   *capability.Registry
	UI    UI
	Token string
	URL   string

	srv       *mcp.Server // combined server (all tools; backward-compatible for tests & legacy Pi)
	coreSrv   *mcp.Server // lean direct server (everyday tools + skill_read + plugin_records)
	studioSrv *mcp.Server // static direct server (workspace/studio/artifact/governance tools)
	workerSrv *mcp.Server // sandboxed background worker server (skills, data, calc, studio; no UI-clobbering tools)
	http      *http.Server
	ln        net.Listener

	agentDir           string
	pluginsDir         string
	bgArtifactDir      string
	bgTaskLookup       func(taskID string) (string, bool)
	pb                 *pbhost.Host
	onPluginReload     func()
	disabledSkills     func() map[string]bool
	disabledApps       func() map[string]bool
	webAPIKey          func() string
	webBaseURL         string
	webClient          *http.Client
	webCacheMu         sync.Mutex
	webCache           map[string]webCacheEntry
	memStore           *memory.Store
	memoryTarget       func(sessionID string) (project.MemoryTarget, project.Info)
	teamProjects       func() *project.Team // Team Projects of the workspace, see SetTeamProjects
	sessDB             *memory.SessionDB
	wikiLLM            memory.LLMFunc
	projectMounter     func(action, projectID string) ([]string, error)
	ideasScanner       func(ctx context.Context) (string, error)
	onScheduleTrigger  func(sc apps.ScheduledTask)
	connStore          *sysmgr.ConnectorStore
	artifactCardOpener func(c card.Card)
	artifactSvc          *artifact.Service
	artifactOpener       func(sessionID, artifactID, revisionID, mode string)
	deliveryHandler      func(artifact.DeliveryRecord)
	outboundSendVerifier func(context.Context, OutboundSendVerifyRequest) error
	invocationResolver   func(context.Context) Invocation
	allowedRootsResolver func(sessionID string) []string
	bindings           map[*mcp.Server][]toolBinding
	a2aNode            *a2a.Node
	a2aToggle          func(on bool, port int) (a2a.StatusSnapshot, error)
	a2aPrivacyApproved func()
	chatSessionCtrl    ChatSessionController
	projThreadCtrl     ProjectThreadController
	imCtrl             IMController
	moduleCtrl         ModuleController
	loopCtrl           LoopController
	earlySamplesCtrl   EarlySamplesController
	takeoverCtrl       TakeoverController
	scriptStateMu      sync.Mutex
	scriptState        *scriptcheck.StateStore
	ownsScriptState    bool
	appContainer       *appkit.Container
	botSvc             *botpool.Service
	botCallerResolver  BotCallerResolver
	visionMu           sync.RWMutex
	visionOCR          func(ctx context.Context, pngOrFilePath string, rawBytes []byte, langs []string) (string, error)
	visualQA           func(ctx context.Context, artID string, filePath string, kind string, checklist string) (VisualQAReport, error)
	inlineWidgetCapable func(sessionID string) bool
	inlineTurnMu       sync.Mutex
	inlineTurnAliases  map[string]map[string]bool
	inlineTurnPending  map[string]map[string]bool
	inlineTurnSeq      map[string]int
	cuMu               sync.Mutex
	cuDriver           ComputerUseDriver
	cuApproved         map[string]bool
	desktopGuideFn     func(ctx context.Context, req DesktopGuideRequest) error

	studioMu       sync.Mutex
	studioBridge   *oabridge.Server
	ownsStudioSrv  bool
	onStudioOpened func(sessionID string, res oabridge.OpenResult)

	strictOfficeMu       sync.Mutex
	strictOfficeBridge   *strictoffice.Server
	strictOfficeProvider func() *strictoffice.Server
	ownsStrictOfficeSrv  bool
	onStrictOfficeOpened func(sessionID string, res strictoffice.OpenFileResult)

	builderMu       sync.Mutex
	builderBridge   *appbuilder.Server
	builderProvider func() *appbuilder.Server
	ownsBuilderArt  *artifact.Service
	ownsBuilderSrv  bool
	onBuilderOpened func(sessionID string, res appbuilder.OpenAppResult)
}

// New makes a server with every tool. Start listens.
func New(data *apps.Data, reg *capability.Registry, ui UI) *Server {
	s := &Server{Data: data, Reg: reg, UI: ui, Token: randomToken()}
	impl := &mcp.Implementation{Name: "lite", Title: "Agent Lite", Version: "0.1.0"}
	s.srv = mcp.NewServer(impl,
		&mcp.ServerOptions{Instructions: "Agent Lite's UI and personal apps: todos, notes, reminders, timers, clipboard, snippets, skills, memory, web search, and self-built L2 apps."})
	s.coreSrv = newCoreServer()
	s.studioSrv, s.workerSrv = newStudioServer(), newWorkerServer()
	s.bindings = make(map[*mcp.Server][]toolBinding)
	s.addUITools()
	s.addSkillTools()
	s.addMemoryTools()
	s.addWikiAndScheduleTools()
	s.addCalendarIdeasRulesTools()
	s.addConnectorTools()
	for _, srv := range []*mcp.Server{s.srv, s.studioSrv, s.workerSrv} {
		srv.AddReceivingMiddleware(s.artifactInvocation)
	}
	s.addArtifactTools()
	s.addMediaTools()
	s.addWidgetAndVisionTools()
	s.addComputerUseTools()
	s.addA2AAndInboxTools()
	s.addWebTools()
	s.addAppTools()
	s.addPluginTools()
	s.addChatSessionTools()
	s.addProjectThreadTools()
	s.addModuleTools()
	s.addLoopTools()
	s.addControlTools()
	s.addArtifactStudioTools()
	s.addStrictOfficeTools()
	s.addArtifactBuilderTools()
	s.addAppKitTools()
	s.addBotCoordTools()
	s.addIMTools()
	return s
}

type toolBinding struct {
	name string
	add  func(*mcp.Server)
}

var (
	// workbenchExcludedCoreTools omits personal-life CRUD tools, floating Card UI
	// tools, and L2 Custom App record tools from Workbench threads so engineering
	// sessions run with a razor-lean, mainstream Agent-Thread schema.
	workbenchExcludedCoreTools = map[string]bool{
		"todo_add":        true,
		"todo_list":       true,
		"todo_update":     true,
		"todo_complete":   true,
		"todo_delete":     true,
		"reminder_set":    true,
		"reminder_list":   true,
		"reminder_cancel": true,
		"timer_start":     true,
		"timer_list":      true,
		"timer_cancel":    true,
		"note_add":        true,
		"note_search":     true,
		"note_delete":     true,
		"snippet_add":     true,
		"snippet_list":    true,
		"snippet_delete":  true,
		"show_card":       true,
		"show_chips":      true,
		"open_fragment":   true,
		"update_fragment": true,
		"close_fragment":  true,
		"ui_control":      true,
		"catalog_list":    true,
		"plugin_records":  true,
		"clip_copy":       true,
	}
	// workbenchExcludedStudioTools omits personal automation, A2A, L2 Custom App
	// builder, AppKit/Module UI, and Multi-Bot tools from Workbench threads,
	// retaining only pure workspace, child-thread, connector, and traditional Artifact tools.
	workbenchExcludedStudioTools = map[string]bool{
		"a2a_manage":       true,
		"im_manage":        true,
		"im_liaison":       true,
		"inbox_manage":     true,
		"ideas_manage":     true,
		"calendar_manage":  true,
		"schedule_manage":  true,
		"plugin_templates": true,
		"plugin_validate":  true,
		"plugin_create":    true,
		"plugin_uninstall": true,
		"app_control":      true,
		"module_control":   true,
		"loop_manage":      true,
		"list_bots":        true,
		"message_bot":      true,
		"note_bot":         true,
		"post_to_group":    true,
		"delegate_work":    true,
		"read_own_chat":    true,
		"read_group_chat":  true,
		"use_pack":         true,
		"drop_pack":        true,
		"bot_admin":        true,
	}
	// specialistBotExcludedCoreTools trims personal-life CRUD, floating window
	// layout tools, and L2 Custom App record tools from dedicated specialist Bots
	// (`kind == "bot"`), while keeping show_card, quick_calc, web_search, memory, and skill_read.
	specialistBotExcludedCoreTools = map[string]bool{
		"todo_add":        true,
		"todo_list":       true,
		"todo_update":     true,
		"todo_complete":   true,
		"todo_delete":     true,
		"reminder_set":    true,
		"reminder_list":   true,
		"reminder_cancel": true,
		"timer_start":     true,
		"timer_list":      true,
		"timer_cancel":    true,
		"note_add":        true,
		"note_search":     true,
		"note_delete":     true,
		"snippet_add":     true,
		"snippet_list":    true,
		"snippet_delete":  true,
		"show_chips":      true,
		"open_fragment":   true,
		"update_fragment": true,
		"close_fragment":  true,
		"ui_control":      true,
		"catalog_list":    true,
		"plugin_records":  true,
	}
	// specialistBotExcludedStudioTools trims Chief-only, Workbench-only, and heavy
	// L2 Custom App builder schemas from specialist Bots (`kind == "bot"`).
	specialistBotExcludedStudioTools = map[string]bool{
		"chat_session":     true,
		"bot_admin":        true,
		"plugin_templates": true,
		"plugin_validate":  true,
		"plugin_create":    true,
		"plugin_uninstall": true,
		"a2a_manage":       true,
		"im_liaison":       true,
		"inbox_manage":     true,
		"ideas_manage":     true,
		"calendar_manage":  true,
		"module_control":   true,
		"loop_manage":      true,
	}
	// nonMainBotExcludedStudioTools omits Workbench-only and Chief-only tools from
	// regular Muse side chats (while "main" Chief retains full access).
	nonMainBotExcludedStudioTools = map[string]bool{
		"chat_session": true,
		"bot_admin":    true,
	}
)

func newCoreServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "lite", Title: "Agent Lite", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: "Agent Lite's core UI, progressive skill reader, memory, web search, and personal apps."})
}

func newWorkbenchCoreServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "lite", Title: "Agent Lite Workbench", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: "Agent Lite Workbench core tools: progressive skill reader, memory, quick_calc, and web_search."})
}

func newStudioServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "studio", Title: "Agent Lite Studio", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: "Agent Lite workspace, Artifacts v2 delivery, Projects, Rules, Connectors, Modules, and L2 App Studio tools (mounted statically for KV-Cache stability)."})
}
func newWorkerServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "worker", Title: "Agent Lite Background Worker", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: "Background worker tools: skills, memory, web search, personal data (todos/notes/reminders/snippets/records), quick_calc, and L2 app studio. Write your complete report/summary cleanly; the main receptionist presents UI cards to the user upon completion."})
}

// SessionServers gives a dedicated pi-go runtime its own trusted MCP scope.
// In-memory transports start with context.Background and cannot propagate
// a caller's context. Reuse the configured handlers, never the active tab.
func (s *Server) SessionServers(id string, workDir ...string) (studio, worker *mcp.Server) {
	_, studio, worker = s.sessionServersFiltered(id, "", nil, nil, workDir...)
	return studio, worker
}

// SessionServersForKind returns mode-scoped static in-memory MCP servers for a
// session ("main" / "side" => Bot profile; "workbench" => Workbench profile).
// Tool sets remain 100% static across turns inside each session for KV-Cache stability.
func (s *Server) SessionServersForKind(id, kind string, workDir ...string) (core, studio, worker *mcp.Server) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "workbench" {
		return s.sessionServersFiltered(id, k, workbenchExcludedCoreTools, workbenchExcludedStudioTools, workDir...)
	}
	if strings.TrimSpace(id) == "main" || k == "main" {
		// Amphibious Chief ("main") spans Muse, Thread (chat_session), and Multi-Bot (bot_admin).
		return s.sessionServersFiltered(id, k, nil, nil, workDir...)
	}
	if k == "bot" {
		return s.sessionServersFiltered(id, k, specialistBotExcludedCoreTools, specialistBotExcludedStudioTools, workDir...)
	}
	return s.sessionServersFiltered(id, k, nil, nonMainBotExcludedStudioTools, workDir...)
}

// SessionServersRouted is SessionServersForKind for a synced thread on a team
// server: route sees every request first and answers the calls of tools that
// run on the user's device. The tool list is the same with or without it.
func (s *Server) SessionServersRouted(id, kind string, route mcp.Middleware, workDir ...string) (core, studio, worker *mcp.Server) {
	core, studio, worker = s.SessionServersForKind(id, kind, workDir...)
	if route != nil {
		for _, srv := range []*mcp.Server{core, studio, worker} {
			srv.AddReceivingMiddleware(route)
		}
	}
	return core, studio, worker
}

func (s *Server) sessionServersFiltered(id, kind string, excludeCore, excludeStudio map[string]bool, workDir ...string) (core, studio, worker *mcp.Server) {
	inv := Invocation{SessionID: id, Principal: "agent"}
	if len(workDir) > 0 {
		inv.WorkDir = workDir[0]
	}
	bind := func(src, dst *mcp.Server, exclude map[string]bool) {
		for _, b := range s.bindings[src] {
			if exclude != nil && exclude[b.name] {
				continue
			}
			b.add(dst)
		}
		dst.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			scoped := s.artifactInvocation(next)
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				return scoped(WithInvocation(ctx, inv), method, req)
			}
		})
	}
	if kind == "workbench" {
		core = newWorkbenchCoreServer()
	} else {
		core = newCoreServer()
	}
	studio, worker = newStudioServer(), newWorkerServer()
	bind(s.coreSrv, core, excludeCore)
	bind(s.studioSrv, studio, excludeStudio)
	bind(s.workerSrv, worker, nil)
	return core, studio, worker
}

func (s *Server) register(srv *mcp.Server, name string, add func(*mcp.Server)) {
	add(srv)
	if srv == s.coreSrv || srv == s.studioSrv || srv == s.workerSrv {
		s.bindings[srv] = append(s.bindings[srv], toolBinding{name: name, add: add})
	}
}

func randomToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Start listens on a random localhost port.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	s.ln = ln
	s.URL = "http://" + ln.Addr().String() + "/mcp"
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.srv }, nil)
	want := []byte("Bearer " + s.Token)
	s.http = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go s.http.Serve(ln)
	return nil
}

// Close stops listening and releases any owned check-script SQLite store.
func (s *Server) Close() error {
	s.scriptStateMu.Lock()
	if s.ownsScriptState && s.scriptState != nil {
		_ = s.scriptState.Close()
		s.scriptState = nil
		s.ownsScriptState = false
	}
	s.scriptStateMu.Unlock()
	s.studioMu.Lock()
	if s.ownsStudioSrv && s.studioBridge != nil {
		_ = s.studioBridge.Close()
		s.studioBridge = nil
		s.ownsStudioSrv = false
	}
	s.studioMu.Unlock()
	s.strictOfficeMu.Lock()
	if s.ownsStrictOfficeSrv && s.strictOfficeBridge != nil {
		_ = s.strictOfficeBridge.Close()
		s.strictOfficeBridge = nil
		s.ownsStrictOfficeSrv = false
	}
	s.strictOfficeMu.Unlock()
	s.builderMu.Lock()
	if s.ownsBuilderSrv && s.builderBridge != nil {
		_ = s.builderBridge.Close()
		s.builderBridge = nil
		s.ownsBuilderSrv = false
	}
	if s.ownsBuilderArt != nil {
		_ = s.ownsBuilderArt.Close()
		s.ownsBuilderArt = nil
	}
	s.builderMu.Unlock()
	if s.http == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return s.http.Shutdown(ctx)
}

// SetScriptCheckStateStore shares a host-managed check-script SQLite StateStore
// with schedule_manage dry-runs and cleanup.
func (s *Server) SetScriptCheckStateStore(st *scriptcheck.StateStore) {
	s.scriptStateMu.Lock()
	if s.ownsScriptState && s.scriptState != nil && s.scriptState != st {
		_ = s.scriptState.Close()
	}
	s.scriptState = st
	s.ownsScriptState = false
	s.scriptStateMu.Unlock()
}

// MCP returns the combined server with every tool (for legacy Pi and tests).
func (s *Server) MCP() *mcp.Server { return s.srv }

// CoreMCP returns the lean direct-exposure server (everyday tools + skill_read
// + plugin_records), omitting heavy L2 app-builder schemas (~7.8KB saved).
func (s *Server) CoreMCP() *mcp.Server { return s.coreSrv }

// StudioMCP returns the deferred app-builder server (plugin_templates,
// plugin_validate, plugin_create) activated on demand via pi-go tool_search.
func (s *Server) StudioMCP() *mcp.Server { return s.studioSrv }

// WorkerMCP returns the sandboxed background-worker MCP server (skills, calc,
// personal data, and L2 app builder — excluding foreground-only UI tools so
// background workers never clobber foreground chat chips or steal focus).
func (s *Server) WorkerMCP() *mcp.Server { return s.workerSrv }

// SetBGArtifactDir sets the sandboxed root directory where bgworker stores
// task deliverables (<bgArtifactDir>/<task_id>/result.md) for bg_task_read.
func (s *Server) SetBGArtifactDir(dir string) { s.bgArtifactDir = dir }

// SetBGTaskLookup registers a resolver that returns a background task's actual
// persisted outputFile path (so bg_task_read finds custom deliverables such as
// deliverables/*.md even when the agent passed an explicit output_file).
func (s *Server) SetBGTaskLookup(fn func(taskID string) (string, bool)) { s.bgTaskLookup = fn }

// Invocation is supplied by the host, never by tool arguments. Principal is
// the stable consumer identity for comment acknowledgements within a session.
type Invocation struct {
	SessionID, TurnID, ToolCallID, Principal string
	WorkDir                                  string // trusted runtime cwd, never supplied by the model
	RemoteOrigin                             string // non-empty when turn originated from remote IM/A2A channel
}

type invocationKey struct{}

// WithInvocation binds a trusted scope to a server-side connection or request.
func WithInvocation(ctx context.Context, inv Invocation) context.Context {
	return context.WithValue(ctx, invocationKey{}, inv)
}

// InvocationFromContext reports whether the host explicitly bound a scope.
func InvocationFromContext(ctx context.Context) (Invocation, bool) {
	inv, ok := ctx.Value(invocationKey{}).(Invocation)
	return inv, ok
}

// Configure these hooks before serving. Handlers run on MCP goroutines.
// A connection's explicit invocation takes precedence over the resolver.
func (s *Server) SetInvocationResolver(fn func(context.Context) Invocation) {
	s.invocationResolver = fn
}
func (s *Server) SetArtifactService(svc *artifact.Service) { s.artifactSvc = svc }
func (s *Server) SetArtifactOpener(fn func(sessionID, artifactID, revisionID, mode string)) {
	s.artifactOpener = fn
}
func (s *Server) SetDeliveryHandler(fn func(artifact.DeliveryRecord)) { s.deliveryHandler = fn }
func (s *Server) SetOutboundSendVerifier(fn func(context.Context, OutboundSendVerifyRequest) error) {
	s.outboundSendVerifier = fn
}
func (s *Server) SetAllowedRootsResolver(fn func(sessionID string) []string) {
	s.allowedRootsResolver = fn
}

func (s *Server) invocation(ctx context.Context) Invocation {
	inv, ok := InvocationFromContext(ctx)
	if !ok && s.invocationResolver != nil {
		inv = s.invocationResolver(ctx)
	}
	if strings.TrimSpace(inv.SessionID) == "" {
		return Invocation{}
	}
	if strings.TrimSpace(inv.Principal) == "" {
		inv.Principal = "agent"
	}
	return inv
}

// Bind once before BeforeTool can wait for UI interaction. Routing fields
// never belong to the tool schema. Discard spoofed fields before the SDK
// validates the arguments, keeping them out of UI hooks as well.
func (s *Server) artifactInvocation(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if params, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok {
			switch params.Name {
			case "artifact_manage", "artifact_comment", "artifact_builder", "send_media", "send_file", "send_widget", "image_ocr", "artifact_visual_qa", "desktop_inspect", "desktop_act", "desktop_screenshot", "schedule_manage", "app_control", "report_early_samples", "request_takeover":
				if _, explicit := InvocationFromContext(ctx); !explicit {
					ctx = WithInvocation(ctx, s.invocation(ctx))
				}
				var args map[string]json.RawMessage
				if json.Unmarshal(params.Arguments, &args) == nil {
					n := len(args)
					for _, key := range []string{"session_id", "consumer_id", "turn_id", "tool_call_id", "principal", "work_dir", "remote_origin"} {
						delete(args, key)
					}
					if len(args) != n {
						params.Arguments, _ = json.Marshal(args)
					}
				}
			}
		}
		return next(ctx, method, req)
	}
}

// ---------- results ----------

func textResult(text string, structured any) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, StructuredContent: structured}, nil, nil
}

// fail is a tool error the model reads and can act on.
func fail(format string, args ...any) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: sprintf(format, args...)}}}, nil, nil
}

// add registers a tool available to both the foreground core agent and
// background workers (data, skills, calc, plugin records).
func add[In any](s *Server, name, desc string, h func(ctx context.Context, in In) (*mcp.CallToolResult, any, error)) {
	addOn(s, name, desc, h, s.srv, s.coreSrv, s.workerSrv)
}

// addUI registers a foreground-only UI tool (never exposed to background workers
// so workers cannot clobber chat chips or pop unsolicited cards mid-chat).
func addUI[In any](s *Server, name, desc string, h func(ctx context.Context, in In) (*mcp.CallToolResult, any, error)) {
	addOn(s, name, desc, h, s.srv, s.coreSrv)
}

func addStudio[In any](s *Server, name, desc string, h func(ctx context.Context, in In) (*mcp.CallToolResult, any, error)) {
	addOn(s, name, desc, h, s.srv, s.studioSrv, s.workerSrv)
}

// addStudioUI registers a foreground-only deferred studio tool (never exposed
// to background workers, e.g. confirm-gated user app uninstallation).
func addStudioUI[In any](s *Server, name, desc string, h func(ctx context.Context, in In) (*mcp.CallToolResult, any, error)) {
	addOn(s, name, desc, h, s.srv, s.studioSrv)
}

// addRaw registers a foreground-only tool with a hand-crafted compact JSON Schema
// and raw JSON arguments so flexible weak-model normalizers run before decoding.
func addRaw(s *Server, name, desc string, schema json.RawMessage, h func(ctx context.Context, raw json.RawMessage) (*mcp.CallToolResult, error)) {
	addRawOn(s, name, desc, schema, h, s.srv, s.coreSrv)
}

func addStudioRaw(s *Server, name, desc string, schema json.RawMessage, h func(ctx context.Context, raw json.RawMessage) (*mcp.CallToolResult, error)) {
	addRawOn(s, name, desc, schema, h, s.srv, s.studioSrv)
}

func addWorkerRaw(s *Server, name, desc string, schema json.RawMessage, h func(ctx context.Context, raw json.RawMessage) (*mcp.CallToolResult, error)) {
	addRawOn(s, name, desc, schema, h, s.workerSrv)
}

type bgWorkerCtxKey struct{}

func withBGWorker(ctx context.Context) context.Context {
	return context.WithValue(ctx, bgWorkerCtxKey{}, true)
}

func isBGWorker(ctx context.Context) bool {
	v, _ := ctx.Value(bgWorkerCtxKey{}).(bool)
	return v
}

func (s *Server) showCard(ctx context.Context, c card.Card) {
	if isBGWorker(ctx) {
		return
	}
	s.UI.ShowCard(c)
}

func (s *Server) openFragment(ctx context.Context, id string, params map[string]string) (string, string, error) {
	if isBGWorker(ctx) {
		return "", "background", nil
	}
	return s.UI.OpenFragment(id, params)
}

func addRawOn(s *Server, name, desc string, schema json.RawMessage, h func(ctx context.Context, raw json.RawMessage) (*mcp.CallToolResult, error), targets ...*mcp.Server) {
	toolsMu.Lock()
	tools[name] = ToolInfo{Name: name, Desc: desc, Confirm: strings.Contains(desc, "asks the user to confirm")}
	toolsMu.Unlock()
	wrapped := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var raw json.RawMessage
		if req != nil && req.Params != nil {
			raw = req.Params.Arguments
		}
		after := s.UI.BeforeTool(ctx, name, raw)
		res, err := h(ctx, raw)
		text, isErr := "", err != nil
		if err != nil {
			text = err.Error()
		}
		if res != nil {
			isErr = isErr || res.IsError
			for _, c := range res.Content {
				if t, ok := c.(*mcp.TextContent); ok {
					text += t.Text
				}
			}
		}
		after(text, isErr)
		return res, err
	}
	workerWrapped := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var raw json.RawMessage
		if req != nil && req.Params != nil {
			raw = req.Params.Arguments
		}
		return h(withBGWorker(ctx), raw)
	}
	for _, srv := range targets {
		if srv == nil {
			continue
		}
		if srv == s.workerSrv {
			s.register(srv, name, func(srv *mcp.Server) {
				srv.AddTool(&mcp.Tool{Name: name, Description: desc, InputSchema: schema}, workerWrapped)
			})
		} else {
			s.register(srv, name, func(srv *mcp.Server) {
				srv.AddTool(&mcp.Tool{Name: name, Description: desc, InputSchema: schema}, wrapped)
			})
		}
	}
}

func addOn[In any](s *Server, name, desc string, h func(ctx context.Context, in In) (*mcp.CallToolResult, any, error), targets ...*mcp.Server) {
	toolsMu.Lock()
	tools[name] = ToolInfo{Name: name, Desc: desc, Confirm: strings.Contains(desc, "asks the user to confirm")}
	toolsMu.Unlock()
	wrapped := func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		args, _ := json.Marshal(in)
		var after func(string, bool)
		if s.UI != nil {
			after = s.UI.BeforeTool(ctx, name, args)
		}
		res, out, err := h(ctx, in)
		text, isErr := "", err != nil
		if err != nil {
			text = err.Error()
		}
		if res != nil {
			isErr = isErr || res.IsError
			for _, c := range res.Content {
				if t, ok := c.(*mcp.TextContent); ok {
					text += t.Text
				}
			}
		}
		if after != nil {
			after(text, isErr)
		}
		return res, out, err
	}
	workerWrapped := func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		return h(withBGWorker(ctx), in)
	}
	for _, srv := range targets {
		if srv == nil {
			continue
		}
		if srv == s.workerSrv {
			s.register(srv, name, func(srv *mcp.Server) { mcp.AddTool(srv, &mcp.Tool{Name: name, Description: desc}, workerWrapped) })
		} else {
			s.register(srv, name, func(srv *mcp.Server) { mcp.AddTool(srv, &mcp.Tool{Name: name, Description: desc}, wrapped) })
		}
	}
}
