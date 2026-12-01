package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/agent"
)

// These tests run the real pinned Pi (PI_BIN) against a fake model on
// 127.0.0.1, so they need no key and send nothing off the machine.
//
//	PI_BIN=<userData>/pi-runtime/node_modules/.bin/pi go test ./internal/agent/pi

func fakeModel(t *testing.T, reply func(body map[string]any) (tool, args, text string)) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		tool, args, text := reply(body)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(delta map[string]any, finish any) {
			b, _ := json.Marshal(map[string]any{"id": "x", "object": "chat.completion.chunk", "model": "fake",
				"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
			w.(http.Flusher).Flush()
		}
		if tool != "" {
			send(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_1", "type": "function",
				"function": map[string]any{"name": tool, "arguments": args}}}}, nil)
			send(map[string]any{}, "tool_calls")
		} else {
			for _, p := range strings.SplitAfter(text, " ") {
				send(map[string]any{"role": "assistant", "content": p}, nil)
				time.Sleep(5 * time.Millisecond)
			}
			send(map[string]any{}, "stop")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String() + "/v1"
}

func lastIsTool(body map[string]any) bool {
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		return false
	}
	m, _ := msgs[len(msgs)-1].(map[string]any)
	return m["role"] == "tool"
}

func lastUser(body map[string]any) string {
	msgs, _ := body["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		m, _ := msgs[i].(map[string]any)
		if m["role"] == "user" {
			switch c := m["content"].(type) {
			case string:
				return c
			default:
				b, _ := json.Marshal(c)
				return string(b)
			}
		}
	}
	return ""
}

func start(t *testing.T, reply func(map[string]any) (string, string, string)) (*Backend, chan string) {
	bin := os.Getenv("PI_BIN")
	if bin == "" {
		t.Skip("set PI_BIN to the pinned pi binary")
	}
	if v, err := CheckVersion(bin); err != nil {
		t.Fatalf("version %s: %v", v, err)
	}
	// Lite MCP server with one tool.
	calls := make(chan string, 10)
	srv := mcp.NewServer(&mcp.Implementation{Name: "lite", Version: "0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "show_chips"}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		Chips []struct {
			ID string `json:"id"`
		} `json:"chips"`
	}) (*mcp.CallToolResult, any, error) {
		calls <- "show_chips"
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "OK"}}}, nil, nil
	})
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	hs := &http.Server{Handler: h}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })

	work := t.TempDir()
	agentDir := filepath.Join(work, "agent")
	os.MkdirAll(agentDir, 0o700)
	base := fakeModel(t, reply)
	write := func(name string, v any) {
		b, _ := json.Marshal(v)
		os.WriteFile(filepath.Join(agentDir, name), b, 0o600)
	}
	write("mcp.json", map[string]any{"autoEnableCodemode": false, "mcpServers": map[string]any{"lite": map[string]any{
		"url": "http://" + ln.Addr().String() + "/mcp", "exposure": "direct", "timeout": 300}}})
	write("models.json", map[string]any{"providers": map[string]any{"fake": map[string]any{"baseUrl": base, "api": "openai-completions",
		"apiKey": "none", "models": []any{map[string]any{"id": "fake-model", "contextWindow": 32000, "maxTokens": 1024}}}}})
	os.WriteFile(filepath.Join(agentDir, "SYSTEM.md"), []byte("You are a test.\n"), 0o600)

	b := New(Config{Bin: bin, AgentDir: agentDir, Cwd: filepath.Join(work, "cwd"), SessionDir: filepath.Join(work, "sessions"),
		Provider: "fake", Model: "fake-model", Thinking: "off", Logf: t.Logf})
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	waitStatus(t, b, agent.Ready)
	return b, calls
}

func waitStatus(t *testing.T, b *Backend, s agent.Status) {
	deadline := time.Now().Add(30 * time.Second)
	for b.Status() != s {
		if time.Now().After(deadline) {
			t.Fatalf("status %s, want %s", b.Status(), s)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func collect(t *testing.T, b *Backend) (text string, tools []string, evs []agent.Event) {
	deadline := time.After(30 * time.Second)
	for {
		select {
		case e := <-b.Events():
			evs = append(evs, e)
			switch e.Kind {
			case agent.TextDelta:
				text += e.Text
			case agent.ToolStart:
				tools = append(tools, e.Tool)
			case agent.TurnDone:
				return
			}
		case <-deadline:
			t.Fatalf("no TurnDone; got %+v", evs)
		}
	}
}

func drain(b *Backend) {
	for {
		select {
		case <-b.Events():
		default:
			return
		}
	}
}

func TestPromptToolAndText(t *testing.T) {
	b, calls := start(t, func(body map[string]any) (string, string, string) {
		if !lastIsTool(body) {
			return "mcp__lite__show_chips", `{"chips":[{"id":"todo:list"}]}`, ""
		}
		return "", "", "Line one still line one. Done."
	})
	drain(b)
	if err := b.Prompt("hello"); err != nil {
		t.Fatal(err)
	}
	text, tools, evs := collect(t, b)
	if strings.Join(tools, ",") != "show_chips" {
		t.Errorf("tools %v", tools)
	}
	// The trace gets each call's id, arguments and result.
	var start, end agent.Event
	for _, e := range evs {
		switch e.Kind {
		case agent.ToolStart:
			start = e
		case agent.ToolEnd:
			end = e
		}
	}
	if start.ToolID == "" || start.ToolID != end.ToolID || !strings.Contains(start.Args, "todo:list") || end.Result == "" {
		t.Errorf("tool start %+v, end %+v", start, end)
	}
	if text != "Line one still line one. Done." {
		t.Errorf("text %q", text)
	}
	select {
	case <-calls:
	default:
		t.Error("MCP tool not called")
	}
}

func TestSlashIsNotACommand(t *testing.T) {
	got := make(chan string, 1)
	b, _ := start(t, func(body map[string]any) (string, string, string) {
		select {
		case got <- lastUser(body):
		default:
		}
		return "", "", "ok"
	})
	drain(b)
	b.Prompt("/mcp list")
	collect(t, b)
	if u := <-got; !strings.Contains(u, "/mcp list") {
		t.Errorf("model saw %q", u)
	}
}

func TestRestartAfterCrash(t *testing.T) {
	b, _ := start(t, func(map[string]any) (string, string, string) { return "", "", "ok" })
	b.mu.Lock()
	cmd := b.cmd
	b.mu.Unlock()
	cmd.Process.Kill()
	waitStatus(t, b, agent.Offline)
	waitStatus(t, b, agent.Ready) // supervisor restarts after 1 s
	drain(b)
	if err := b.Prompt("again"); err != nil {
		t.Fatal(err)
	}
	if text, _, _ := collect(t, b); text != "ok" {
		t.Errorf("after restart %q", text)
	}
}
