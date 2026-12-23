package pigo_test

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	piagent "pi-go/pkg/agent"
	"pi-go/pkg/ai"

	"agentlite/internal/agent/pigo"
	"agentlite/internal/exec"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/promptlayer"
)

// writeOnceStream answers every turn with one write call, then with "ok", and
// records each request.
type writeOnceStream struct {
	mu       sync.Mutex
	requests [][]ai.Message
}

func (p *writeOnceStream) stream(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
	snap := make([]ai.Message, len(tx.Messages))
	for i, m := range tx.Messages {
		snap[i] = m.Clone()
	}
	p.mu.Lock()
	n := len(p.requests)
	p.requests = append(p.requests, snap)
	p.mu.Unlock()
	if n%2 == 1 {
		return textReplyStream(model, "ok")
	}
	s := ai.NewEventStream(8)
	go func() {
		msg := ai.Message{
			Role: ai.RoleAssistant, ContentIsBlocks: true,
			Content: []ai.ContentBlock{ai.ToolCallBlock("tc-"+string(rune('a'+n)), "write", map[string]any{"path": "note.txt", "content": "hi"})},
			API:     model.API, Provider: model.Provider, Model: model.ID, StopReason: ai.StopToolUse, Timestamp: ai.NowMillis(),
		}
		s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
		s.End(&msg)
	}()
	return s
}

func (p *writeOnceStream) all() [][]ai.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}

// prefixOf returns what the model is shown before the conversation: the
// system text and the tools, in the order they were declared.
func prefixOf(msgs []ai.Message) (system string, tools []ai.ToolDeclaration) {
	for _, m := range msgs {
		if m.Role == ai.RoleSystem {
			if txt := m.TextContent(); txt != "" {
				system += txt + "\x00"
			}
			keys := make([]string, 0, len(m.Sections))
			for k := range m.Sections {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				if v := m.Sections[k]; v == nil {
					system += k + "=<nil>\x00"
				} else {
					system += k + "=" + *v + "\x00"
				}
			}
		}
		tools = append(tools, m.ToolsAdded...)
	}
	return system, tools
}

func toolJSON(t *testing.T, tools []ai.ToolDeclaration, sorted bool) string {
	t.Helper()
	tools = slices.Clone(tools)
	if sorted {
		slices.SortFunc(tools, func(a, b ai.ToolDeclaration) int { return cmp.Compare(a.Name, b.Name) })
	}
	raw, err := json.MarshalIndent(tools, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestHybridPrefixParity checks that where a session's tools run is invisible
// in its prefix, and that a device which comes and goes never changes it.
func TestHybridPrefixParity(t *testing.T) {
	_, _, _, srv := newTestMCP(t)
	const l2 = "<project_context id=\"nova\">\n# Project: Nova\n- id: `nova` | kind: research | scope: shared\n</project_context>\n"
	system := promptlayer.JoinPrefix("Canonical L1 for the parity test.", l2)
	cwd := t.TempDir()

	// The device of the synced session: a router whose peer answers at once.
	var online atomic.Bool
	online.Store(true)
	target := exec.Target{UID: "u1", ThreadID: "T-1", SyncMode: "device", DeviceID: "d1", DeviceName: "Mac A"}
	var router *exec.Router
	router = exec.NewRouter(exec.RouterOptions{
		Online: func(string, string) bool { return online.Load() },
		Send: func(uid, deviceID string, f wire.Frame) error {
			if f.Type == wire.TypeCall {
				go router.Result(uid, deviceID, wire.ToolResult{CallID: f.ID, Content: "written on Mac A", CallState: wire.CallDone})
			}
			return nil
		},
	})
	call := func(ctx context.Context, callID, tool string, args map[string]any) (string, bool) {
		return router.Call(ctx, target, callID, tool, args)
	}

	type run struct {
		stream *writeOnceStream
		b      *pigo.Backend
	}
	start := func(routed []piagent.Tool, synced bool) run {
		t.Helper()
		core, studio, worker := srv.SessionServersForKind("T-1", "side", cwd)
		if synced {
			core, studio, worker = srv.SessionServersRouted("T-1", "side", exec.Middleware(call), cwd)
		}
		r := run{stream: &writeOnceStream{}}
		cfg := pigo.Config{
			AgentDir: t.TempDir(), Cwd: cwd, SessionDir: t.TempDir(),
			Provider: "deepseek", Model: "deepseek-v4-flash", Thinking: "off", SystemPrompt: system,
			LiteServer: core, StudioServer: studio, WorkerServer: worker,
			EnableBackgroundTasks: true, BGArtifactDir: filepath.Join(t.TempDir(), "bg"),
			StreamFn: r.stream.stream, RoutedBuiltins: routed,
		}
		if synced {
			cfg.DevicesDigest = func() string { return router.DevicesBlock(target, "/Users/leo/nova") }
			cfg.DeviceReport = func() string { return router.TakeReport(target.ThreadID) }
		}
		r.b = pigo.New(cfg)
		if err := r.b.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = r.b.Close() })
		return r
	}
	turn := func(r run, text string) (result string, isError bool) {
		t.Helper()
		if err := r.b.Prompt(text); err != nil {
			t.Fatalf("Prompt %s: %v", text, err)
		}
		_, _, ends := waitForTurnDone(t, r.b, text)
		if len(ends) != 1 {
			t.Fatalf("%s: tool results %+v", text, ends)
		}
		return ends[0].Result, ends[0].IsError
	}

	local := start(nil, false)
	server := start(exec.GuardedCodingTools(cwd, nil), true)
	device := start(exec.RoutedCodingTools(cwd, func(ctx context.Context, callID, tool string, args map[string]any) (string, bool, error) {
		content, isErr := call(ctx, callID, tool, args)
		return content, isErr, nil
	}), true)

	for _, r := range []run{local, server} {
		if res, isErr := turn(r, "turn-1"); isErr {
			t.Fatalf("write in the session's own folder: %s", res)
		}
	}
	if res, isErr := turn(device, "turn-1"); isErr || !strings.Contains(res, "written on Mac A") {
		t.Fatalf("write on the device: %q (error %v)", res, isErr)
	}

	// ---- The three kinds of session are shown the same prefix ----
	localSys, localTools := prefixOf(local.stream.all()[0])
	serverSys, serverTools := prefixOf(server.stream.all()[0])
	deviceSys, deviceTools := prefixOf(device.stream.all()[0])
	if !strings.Contains(localSys, l2) {
		t.Fatalf("the project layer is missing from the system prompt:\n%s", localSys)
	}
	if localSys != serverSys || localSys != deviceSys {
		t.Fatalf("L1+L2 differ:\nlocal:  %q\nserver: %q\ndevice: %q", localSys, serverSys, deviceSys)
	}
	names := map[string]bool{}
	for _, d := range deviceTools {
		names[d.Name] = true
	}
	for _, want := range []string{"read", "bash", "edit", "write"} {
		if !names[want] {
			t.Fatalf("tool %s is missing: %v", want, names)
		}
	}
	if len(names) <= 4 {
		t.Fatalf("the MCP tools are missing: %v", names)
	}
	// Synced sessions share a cached prefix, so there the order counts too.
	// pi-go registers its own built-ins in map order, which differs from one
	// local session to the next; their declarations must still be the same.
	if a, b := toolJSON(t, serverTools, false), toolJSON(t, deviceTools, false); a != b {
		t.Fatalf("the tools of synced sessions differ:\nserver: %s\ndevice: %s", a, b)
	}
	if a, b := toolJSON(t, localTools, true), toolJSON(t, deviceTools, true); a != b {
		t.Fatalf("the tools of local and synced sessions differ:\nlocal:  %s\ndevice: %s", a, b)
	}

	// ---- The device flaps between turns ----
	for i, up := range []bool{false, true, false, false, true} {
		online.Store(up)
		res, isErr := turn(device, "flap-"+string(rune('1'+i)))
		router.EndTurn(target.ThreadID)
		if up && (isErr || !strings.Contains(res, "written on Mac A")) {
			t.Fatalf("flap %d: online, but the call answered %q", i, res)
		}
		if !up && (!isErr || !strings.Contains(res, "device_offline") || !strings.Contains(res, wire.CallNotStarted)) {
			t.Fatalf("flap %d: offline, but the call answered %q", i, res)
		}
	}
	requests := device.stream.all()
	for i, req := range requests {
		sys, tools := prefixOf(req)
		if sys != deviceSys || toolJSON(t, tools, false) != toolJSON(t, deviceTools, false) {
			t.Fatalf("request %d has another prefix", i)
		}
	}
	// online at first, then off, on, off, (off,) on: presence is told by the
	// transcript, once for each change.
	if n := countText(requests[len(requests)-1], "[devices]"); n != 5 {
		t.Fatalf("[devices] was delivered %d times, want 5", n)
	}
	for name, r := range map[string]run{"local": local, "server": server, "device": device} {
		if n := r.b.PrefixMutations(); n != 0 {
			t.Fatalf("%s: PrefixMutations() = %d, want 0", name, n)
		}
	}
}
