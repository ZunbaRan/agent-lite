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
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/pbhost"
	"agentlite/internal/sysmgr"
)

// ConfirmRequest is what a confirm card shows.
type ConfirmRequest struct {
	Title  string   // "Delete 2 todos?"
	Items  []string // exactly what will change
	Verb   string   // the button: "Delete", "Cancel reminders"
	Detail string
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
	studioSrv *mcp.Server // deferred builder server (plugin_templates, plugin_validate, plugin_create)
	workerSrv *mcp.Server // sandboxed background worker server (skills, data, calc, studio; no UI-clobbering tools)
	http      *http.Server
	ln        net.Listener

	agentDir       string
	pluginsDir     string
	bgArtifactDir  string
	bgTaskLookup   func(taskID string) (string, bool)
	pb             *pbhost.Host
	onPluginReload func()
	disabledSkills func() map[string]bool
	disabledApps   func() map[string]bool
	webAPIKey      func() string
	webBaseURL     string
	webClient      *http.Client
	webCacheMu     sync.Mutex
	webCache       map[string]webCacheEntry
	memStore       *memory.Store
	sessDB         *memory.SessionDB
	wikiLLM        memory.LLMFunc
	projectMounter     func(action, projectID string) ([]string, error)
	ideasScanner       func(ctx context.Context) (string, error)
	onScheduleTrigger  func(sc apps.ScheduledTask)
	connStore          *sysmgr.ConnectorStore
	artifactCardOpener func(c card.Card)
	a2aNode            *a2a.Node
	a2aToggle          func(on bool, port int) (a2a.StatusSnapshot, error)
	a2aPrivacyApproved func()
	chatSessionCtrl    ChatSessionController
	moduleCtrl         ModuleController
}

// New makes a server with every tool. Start listens.
func New(data *apps.Data, reg *capability.Registry, ui UI) *Server {
	s := &Server{Data: data, Reg: reg, UI: ui, Token: randomToken()}
	impl := &mcp.Implementation{Name: "lite", Title: "Agent Lite", Version: "0.1.0"}
	s.srv = mcp.NewServer(impl,
		&mcp.ServerOptions{Instructions: "Agent Lite's UI and personal apps: todos, notes, reminders, timers, clipboard, snippets, skills, memory, web search, and self-built L2 apps."})
	s.coreSrv = mcp.NewServer(impl,
		&mcp.ServerOptions{Instructions: "Agent Lite's core UI, progressive skill reader, memory, web search, and personal apps."})
	s.studioSrv = mcp.NewServer(&mcp.Implementation{Name: "studio", Title: "Agent Lite App Studio", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: "L2 self-built App & PC Board Studio tools (templates, validation, creation). Load on demand via tool_search when building or editing custom apps."})
	s.workerSrv = mcp.NewServer(&mcp.Implementation{Name: "worker", Title: "Agent Lite Background Worker", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: "Background worker tools: skills, memory, web search, personal data (todos/notes/reminders/snippets/records), quick_calc, and L2 app studio. Write your complete report/summary cleanly; the main receptionist presents UI cards to the user upon completion."})
	s.addUITools()
	s.addSkillTools()
	s.addMemoryTools()
	s.addWikiAndScheduleTools()
	s.addCalendarIdeasRulesTools()
	s.addConnectorTools()
	s.addArtifactTools()
	s.addA2AAndInboxTools()
	s.addWebTools()
	s.addAppTools()
	s.addPluginTools()
	s.addChatSessionTools()
	s.addModuleTools()
	return s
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

// Close stops listening.
func (s *Server) Close() error {
	if s.http == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return s.http.Shutdown(ctx)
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
			srv.AddTool(&mcp.Tool{Name: name, Description: desc, InputSchema: schema}, workerWrapped)
		} else {
			srv.AddTool(&mcp.Tool{Name: name, Description: desc, InputSchema: schema}, wrapped)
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
			mcp.AddTool(srv, &mcp.Tool{Name: name, Description: desc}, workerWrapped)
		} else {
			mcp.AddTool(srv, &mcp.Tool{Name: name, Description: desc}, wrapped)
		}
	}
}
