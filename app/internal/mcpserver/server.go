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

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/pbhost"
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

	srv  *mcp.Server
	http *http.Server
	ln   net.Listener

	pluginsDir     string
	pb             *pbhost.Host
	onPluginReload func()
}

// New makes a server with every tool. Start listens.
func New(data *apps.Data, reg *capability.Registry, ui UI) *Server {
	s := &Server{Data: data, Reg: reg, UI: ui, Token: randomToken()}
	s.srv = mcp.NewServer(&mcp.Implementation{Name: "lite", Title: "Agent Lite", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: "Agent Lite's UI and personal apps: todos, notes, reminders, timers, clipboard, snippets, and self-built L2 apps."})
	s.addUITools()
	s.addAppTools()
	s.addPluginTools()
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

// MCP returns the underlying server, for in-memory tests.
func (s *Server) MCP() *mcp.Server { return s.srv }

// ---------- results ----------

func textResult(text string, structured any) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, StructuredContent: structured}, nil, nil
}

// fail is a tool error the model reads and can act on.
func fail(format string, args ...any) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: sprintf(format, args...)}}}, nil, nil
}

func add[In any](s *Server, name, desc string, h func(ctx context.Context, in In) (*mcp.CallToolResult, any, error)) {
	toolsMu.Lock()
	tools[name] = ToolInfo{Name: name, Desc: desc, Confirm: strings.Contains(desc, "asks the user to confirm")}
	toolsMu.Unlock()
	mcp.AddTool(s.srv, &mcp.Tool{Name: name, Description: desc},
		func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
			args, _ := json.Marshal(in)
			after := s.UI.BeforeTool(ctx, name, args)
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
			after(text, isErr)
			return res, out, err
		})
}
