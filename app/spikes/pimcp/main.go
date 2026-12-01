// Command pimcp is spike S3/S4 (and the harness for S5): it runs the lite MCP
// server, a fake OpenAI-compatible model on 127.0.0.1, and Pi in RPC mode, and
// checks that Pi declares only the lite tools, calls them, and waits for a
// blocking confirm (confirmed, rejected, and aborted).
//
// With -live and DEEPSEEK_API_KEY set it uses the real deepseek provider
// instead of the fake model, for latency (S5).
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	piBin    = flag.String("pi", "", "path to the pinned pi binary")
	work     = flag.String("work", "", "scratch directory (agent dir, cwd, home, sessions)")
	live     = flag.Bool("live", false, "use the real deepseek provider (needs DEEPSEEK_API_KEY)")
	runs     = flag.Int("runs", 1, "live: number of timed prompts")
	thinking = flag.String("thinking", "low", "live: thinking level")
)

// ---------- lite MCP server ----------

type chip struct {
	ID string `json:"id" jsonschema:"capability ID from the registry"`
}
type showChipsIn struct {
	Chips []chip `json:"chips" jsonschema:"1 to 4 chips"`
}
type empty struct{}
type confirmIn struct {
	What string `json:"what" jsonschema:"what will be deleted"`
}

var valid = map[string]bool{"todo:list": true, "todo:add": true, "reminder:set": true, "note:capture": true}

type liteServer struct {
	mu        sync.Mutex
	calls     []string
	decisions chan string // "confirm", "cancel"; nothing = wait for ctx/timeout
	ctxDone   chan struct{}
}

func (s *liteServer) note(x string) {
	s.mu.Lock()
	s.calls = append(s.calls, x)
	s.mu.Unlock()
	log.Printf("[mcp] %s", x)
}

func (s *liteServer) build() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "lite", Version: "0.0.1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "show_chips", Description: "Show 1-4 capability chips under the reply."},
		func(ctx context.Context, req *mcp.CallToolRequest, in showChipsIn) (*mcp.CallToolResult, empty, error) {
			var bad []string
			for _, c := range in.Chips {
				if !valid[c.ID] {
					bad = append(bad, c.ID)
				}
			}
			if len(bad) > 0 || len(in.Chips) == 0 || len(in.Chips) > 4 {
				s.note(fmt.Sprintf("show_chips rejected %v", bad))
				ids := make([]string, 0, len(valid))
				for k := range valid {
					ids = append(ids, k)
				}
				sort.Strings(ids)
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{
					Text: fmt.Sprintf("expected 1-4 chips with ids from %v; unknown: %v", ids, bad)}}}, empty{}, nil
			}
			s.note(fmt.Sprintf("show_chips %d", len(in.Chips)))
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "OK"}}}, empty{}, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "todo_delete", Description: "Delete todos. The user is asked to confirm."},
		func(ctx context.Context, req *mcp.CallToolRequest, in confirmIn) (*mcp.CallToolResult, empty, error) {
			s.note("todo_delete waiting")
			t := time.NewTimer(120 * time.Second)
			defer t.Stop()
			select {
			case d := <-s.decisions:
				s.note("todo_delete " + d)
				if d == "confirm" {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "deleted 2"}}}, empty{}, nil
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "rejected by user"}}}, empty{}, nil
			case <-ctx.Done():
				s.note("todo_delete ctx done: " + ctx.Err().Error())
				select {
				case s.ctxDone <- struct{}{}:
				default:
				}
				return nil, empty{}, ctx.Err()
			case <-t.C:
				s.note("todo_delete timeout")
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "rejected by user"}}}, empty{}, nil
			}
		})
	return srv
}

// ---------- fake model ----------

type fakeModel struct {
	mu       sync.Mutex
	requests []map[string]any
	script   func(n int, body map[string]any) (tool string, args string, text string)
}

func (f *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.requests = append(f.requests, body)
	n := len(f.requests)
	f.mu.Unlock()
	tool, args, text := f.script(n, body)
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if fl != nil {
			fl.Flush()
		}
	}
	base := map[string]any{"id": fmt.Sprintf("c%d", n), "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": "fake"}
	chunk := func(delta map[string]any, finish any) map[string]any {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		m["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}
		return m
	}
	if tool != "" {
		send(chunk(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"index": 0, "id": fmt.Sprintf("call_%d", n), "type": "function",
			"function": map[string]any{"name": tool, "arguments": args}}}}, nil))
		send(chunk(map[string]any{}, "tool_calls"))
	} else {
		for _, part := range strings.SplitAfter(text, " ") {
			send(chunk(map[string]any{"role": "assistant", "content": part}, nil))
		}
		send(chunk(map[string]any{}, "stop"))
	}
	usage := map[string]any{}
	for k, v := range base {
		usage[k] = v
	}
	usage["choices"] = []any{}
	usage["usage"] = map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
	send(usage)
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func toolNames(body map[string]any) []string {
	var out []string
	ts, _ := body["tools"].([]any)
	for _, t := range ts {
		m, _ := t.(map[string]any)
		fn, _ := m["function"].(map[string]any)
		if name, ok := fn["name"].(string); ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// toolLike returns the declared tool name ending in suffix (Pi prefixes MCP tools).
func toolLike(body map[string]any, suffix string) string {
	for _, n := range toolNames(body) {
		if strings.HasSuffix(n, suffix) {
			return n
		}
	}
	return suffix
}

func lastIsToolResult(body map[string]any) (string, bool) {
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		return "", false
	}
	m, _ := msgs[len(msgs)-1].(map[string]any)
	if m["role"] != "tool" {
		return "", false
	}
	switch c := m["content"].(type) {
	case string:
		return c, true
	default:
		b, _ := json.Marshal(c)
		return string(b), true
	}
}

// ---------- Pi RPC client (minimal) ----------

type rpc struct {
	cmd    *exec.Cmd
	stdin  *bufio.Writer
	events chan map[string]any
	mu     sync.Mutex
	seq    int
}

func startPi(env []string, cwd string, args ...string) (*rpc, error) {
	cmd := exec.Command(*piBin, args...)
	cmd.Env = env
	cmd.Dir = cwd
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	errp, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	r := &rpc{cmd: cmd, stdin: bufio.NewWriter(in), events: make(chan map[string]any, 1024)}
	go func() {
		br := bufio.NewReader(out)
		for {
			line, err := br.ReadBytes('\n') // split only on LF (U+2028 safe)
			line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
			if len(line) > 0 {
				var m map[string]any
				if json.Unmarshal(line, &m) == nil {
					r.events <- m
				} else {
					log.Printf("[pi stdout, not json] %.200s", line)
				}
			}
			if err != nil {
				close(r.events)
				return
			}
		}
	}()
	go func() {
		sc := bufio.NewScanner(errp)
		for sc.Scan() {
			log.Printf("[pi stderr] %s", sc.Text())
		}
	}()
	return r, nil
}

func (r *rpc) send(m map[string]any) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	id := fmt.Sprintf("r%d", r.seq)
	m["id"] = id
	b, _ := json.Marshal(m)
	r.stdin.Write(b)
	r.stdin.WriteByte('\n')
	r.stdin.Flush()
	return id
}

// until reads events until pred returns true or the timeout passes.
func (r *rpc) until(d time.Duration, pred func(map[string]any) bool) (map[string]any, error) {
	t := time.After(d)
	for {
		select {
		case e, ok := <-r.events:
			if !ok {
				return nil, fmt.Errorf("pi exited")
			}
			if typ, _ := e["type"].(string); typ != "message_update" {
				log.Printf("[pi] %s %s", typ, brief(e))
			}
			if pred(e) {
				return e, nil
			}
		case <-t:
			return nil, fmt.Errorf("timeout after %s", d)
		}
	}
}

func brief(e map[string]any) string {
	parts := []string{}
	for _, k := range []string{"id", "command", "success", "error", "toolName"} {
		if v, ok := e[k]; ok {
			parts = append(parts, fmt.Sprintf("%s=%v", k, v))
		}
	}
	if d, ok := e["data"].(map[string]any); ok {
		if v, ok := d["disposition"]; ok {
			parts = append(parts, fmt.Sprintf("disposition=%v", v))
		}
	}
	return strings.Join(parts, " ")
}

func isType(t string) func(map[string]any) bool {
	return func(e map[string]any) bool { return e["type"] == t }
}

// ---------- main ----------

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func token() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func listen(h http.Handler) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	go http.Serve(ln, h)
	return ln.Addr().String()
}

func main() {
	flag.Parse()
	log.SetFlags(log.Lmicroseconds)
	if *piBin == "" || *work == "" {
		log.Fatal("need -pi and -work")
	}
	agentDir := filepath.Join(*work, "pi-agent")
	cwd := filepath.Join(*work, "pi-cwd")
	home := filepath.Join(*work, "home")
	sessions := filepath.Join(*work, "sessions")
	for _, d := range []string{agentDir, cwd, home, sessions} {
		must(os.MkdirAll(d, 0o700))
	}

	// MCP server with bearer token.
	ls := &liteServer{decisions: make(chan string, 1), ctxDone: make(chan struct{}, 1)}
	srv := ls.build()
	tok := token()
	var protoMu sync.Mutex
	protos := map[string]bool{}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	mcpAddr := listen(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tok {
			log.Printf("[mcp] rejected request without token")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if v := r.Header.Get("Mcp-Protocol-Version"); v != "" {
			protoMu.Lock()
			protos[v] = true
			protoMu.Unlock()
		}
		h.ServeHTTP(w, r)
	}))
	// A request without the token must fail.
	resp, err := http.Post("http://"+mcpAddr+"/mcp", "application/json", strings.NewReader("{}"))
	must(err)
	resp.Body.Close()
	tokenOK := resp.StatusCode == http.StatusUnauthorized

	mcpJSON := map[string]any{
		"autoEnableCodemode": false,
		"mcpServers": map[string]any{
			"lite": map[string]any{
				"url":         "http://" + mcpAddr + "/mcp",
				"headers":     map[string]any{"Authorization": "Bearer ${LITE_MCP_TOKEN}"},
				"exposure":    "direct",
				"timeout":     300,
				"description": "Agent Lite UI and personal apps",
			},
		},
	}
	writeJSON(filepath.Join(agentDir, "mcp.json"), mcpJSON)
	must(os.WriteFile(filepath.Join(agentDir, "SYSTEM.md"), []byte("You are Agent Lite. Keep replies short. After each reply, call show_chips.\n"), 0o600))

	fake := &fakeModel{}
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home, // anything Pi writes under ~ lands in the scratch home
		"PI_CODING_AGENT_DIR=" + agentDir,
		"LITE_MCP_TOKEN=" + tok,
		"PI_OFFLINE=1",
	}
	provider, model := "fake", "fake-model"
	if *live {
		key := os.Getenv("DEEPSEEK_API_KEY")
		if key == "" {
			log.Fatal("-live needs DEEPSEEK_API_KEY")
		}
		env = append(env, "DEEPSEEK_API_KEY="+key)
		provider, model = "deepseek", "deepseek-v4-flash"
	} else {
		fakeAddr := listen(fake)
		writeJSON(filepath.Join(agentDir, "models.json"), map[string]any{
			"providers": map[string]any{
				"fake": map[string]any{
					"baseUrl": "http://" + fakeAddr + "/v1",
					"api":     "openai-completions",
					"apiKey":  "not-a-key",
					"models":  []any{map[string]any{"id": "fake-model", "name": "fake-model", "contextWindow": 32000, "maxTokens": 1024}},
				},
			},
		})
	}
	think := *thinking
	if !*live {
		think = "off"
	}
	args := []string{"--mode", "rpc", "--provider", provider, "--model", model, "--thinking", think,
		"--no-builtin-tools", "--no-context-files", "--no-skills", "--no-prompt-templates", "--no-themes",
		"--session-dir", sessions, "--offline"}

	t0 := time.Now()
	pi, err := startPi(env, cwd, args...)
	must(err)
	id := pi.send(map[string]any{"type": "get_state"})
	_, err = pi.until(30*time.Second, func(e map[string]any) bool { return e["type"] == "response" && e["id"] == id })
	must(err)
	startup := time.Since(t0)

	if *live {
		runLive(pi, startup)
		return
	}

	report := map[string]any{"startup_to_get_state_ms": startup.Milliseconds(), "token_required": tokenOK}

	// --- S3: tools declared, show_chips called (also an invalid ID first, then recovery).
	fake.script = func(n int, body map[string]any) (string, string, string) {
		res, isTool := lastIsToolResult(body)
		switch {
		case !isTool:
			return toolLike(body, "show_chips"), `{"chips":[{"id":"todo:bogus"}]}`, ""
		case strings.Contains(res, "unknown"):
			return toolLike(body, "show_chips"), `{"chips":[{"id":"todo:list"},{"id":"reminder:set"}]}`, ""
		default:
			return "", "", "Here you go. "
		}
	}
	p0 := time.Now()
	pi.send(map[string]any{"type": "prompt", "message": "hello"})
	var firstDelta time.Duration
	_, err = pi.until(60*time.Second, func(e map[string]any) bool {
		if e["type"] == "message_update" && firstDelta == 0 {
			if ame, ok := e["assistantMessageEvent"].(map[string]any); ok && ame["type"] == "text_delta" {
				firstDelta = time.Since(p0)
			}
		}
		return e["type"] == "agent_settled"
	})
	must(err)
	fake.mu.Lock()
	report["tools_declared"] = toolNames(fake.requests[0])
	report["model_requests"] = len(fake.requests)
	if sys, ok := fake.requests[0]["messages"].([]any); ok && len(sys) > 0 {
		m, _ := sys[0].(map[string]any)
		s, _ := m["content"].(string)
		report["system_prompt_is_ours"] = strings.HasPrefix(s, "You are Agent Lite")
		report["system_prompt_len"] = len(s)
	}
	fake.mu.Unlock()
	report["first_text_delta_ms_fake"] = firstDelta.Milliseconds()
	report["turn_ms_fake"] = time.Since(p0).Milliseconds()
	protoMu.Lock()
	report["mcp_protocol_versions"] = keys(protos)
	protoMu.Unlock()

	// --- S4a: confirm path.
	deleteScript := func(n int, body map[string]any) (string, string, string) {
		res, isTool := lastIsToolResult(body)
		if !isTool {
			return toolLike(body, "todo_delete"), `{"what":"2 finished todos"}`, ""
		}
		return "", "", "Result: " + res
	}
	fake.script = deleteScript
	report["s4_confirm"] = confirmRun(pi, ls, "confirm", 3*time.Second)
	report["s4_cancel"] = confirmRun(pi, ls, "cancel", 1*time.Second)

	// --- S4b: abort while waiting.
	pi.send(map[string]any{"type": "prompt", "message": "delete finished todos again"})
	_, err = pi.until(30*time.Second, func(e map[string]any) bool { return e["type"] == "tool_execution_start" })
	must(err)
	time.Sleep(1 * time.Second)
	a0 := time.Now()
	pi.send(map[string]any{"type": "abort"})
	_, err = pi.until(30*time.Second, isType("agent_settled"))
	abortSettled := time.Since(a0)
	handlerSawCancel := false
	select {
	case <-ls.ctxDone:
		handlerSawCancel = true
	case <-time.After(3 * time.Second):
	}
	report["s4_abort"] = map[string]any{"settled": err == nil, "settle_ms": abortSettled.Milliseconds(), "handler_ctx_cancelled": handlerSawCancel}
	// Drain any stale decision.
	select {
	case <-ls.decisions:
	default:
	}

	// --- Leak check: what got written under the scratch HOME.
	var homeFiles []string
	filepath.Walk(home, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(home, p)
			homeFiles = append(homeFiles, rel)
		}
		return nil
	})
	report["files_written_under_home"] = homeFiles
	var agentFiles []string
	entries, _ := os.ReadDir(agentDir)
	for _, e := range entries {
		agentFiles = append(agentFiles, e.Name())
	}
	report["agent_dir_files"] = agentFiles
	ls.mu.Lock()
	report["mcp_calls"] = ls.calls
	ls.mu.Unlock()

	pi.stdin.Flush()
	pi.cmd.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- pi.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		pi.cmd.Process.Kill()
	}
	b, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(b))
}

func confirmRun(pi *rpc, ls *liteServer, decision string, wait time.Duration) map[string]any {
	pi.send(map[string]any{"type": "prompt", "message": "delete finished todos"})
	_, err := pi.until(30*time.Second, func(e map[string]any) bool { return e["type"] == "tool_execution_start" })
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	time.Sleep(wait) // Pi must keep waiting while the user decides
	ls.decisions <- decision
	var resultText string
	_, err = pi.until(30*time.Second, func(e map[string]any) bool {
		if e["type"] == "tool_execution_end" {
			b, _ := json.Marshal(e["result"])
			resultText = string(b)
		}
		return e["type"] == "agent_settled"
	})
	if len(resultText) > 160 {
		resultText = resultText[:160]
	}
	return map[string]any{"settled": err == nil, "waited_ms": wait.Milliseconds(), "tool_result": resultText}
}

func runLive(pi *rpc, startup time.Duration) {
	type row struct{ ttft, total time.Duration }
	var rows []row
	for i := 0; i < *runs; i++ {
		if i > 0 {
			id := pi.send(map[string]any{"type": "new_session"})
			pi.until(30*time.Second, func(e map[string]any) bool { return e["type"] == "response" && e["id"] == id })
		}
		p0 := time.Now()
		var ttft time.Duration
		pi.send(map[string]any{"type": "prompt", "message": "hello"})
		_, err := pi.until(120*time.Second, func(e map[string]any) bool {
			if e["type"] == "message_update" && ttft == 0 {
				if ame, ok := e["assistantMessageEvent"].(map[string]any); ok && ame["type"] == "text_delta" {
					ttft = time.Since(p0)
				}
			}
			return e["type"] == "agent_settled"
		})
		must(err)
		rows = append(rows, row{ttft, time.Since(p0)})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ttft < rows[j].ttft })
	fmt.Printf("startup_ms=%d thinking=%s runs=%d\n", startup.Milliseconds(), *thinking, len(rows))
	for _, r := range rows {
		fmt.Printf("ttft_ms=%d total_ms=%d\n", r.ttft.Milliseconds(), r.total.Milliseconds())
	}
	pi.cmd.Process.Kill()
}

func writeJSON(path string, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	must(os.WriteFile(path, b, 0o600))
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
