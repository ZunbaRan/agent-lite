package pigo_test

import (
	"context"
	"sync"
	"testing"

	piagent "pi-go/pkg/agent"
	"pi-go/pkg/ai"

	"agentlite/internal/agent/pigo"
	"agentlite/internal/exec"
)

// declaredTools runs one turn of a backend made from cfg and returns the
// names of the tools the model was shown.
func declaredTools(t *testing.T, cfg pigo.Config) map[string]bool {
	t.Helper()
	_, _, _, srv := newTestMCP(t)
	var mu sync.Mutex
	var first []ai.Message
	cfg.AgentDir, cfg.NoSession = t.TempDir(), true
	cfg.Provider, cfg.Model, cfg.Thinking = "deepseek", "deepseek-v4-flash", "off"
	cfg.SystemPrompt = "Extension test."
	cfg.LiteServer = srv.MCP()
	cfg.StreamFn = func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		mu.Lock()
		if first == nil {
			first = make([]ai.Message, len(tx.Messages))
			for i, m := range tx.Messages {
				first[i] = m.Clone()
			}
		}
		mu.Unlock()
		return textReplyStream(model, "ok")
	}
	b := pigo.New(cfg)
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	if err := b.Prompt("hello"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitForTurnDone(t, b, "hello")

	mu.Lock()
	defer mu.Unlock()
	_, tools := prefixOf(first)
	names := map[string]bool{}
	for _, d := range tools {
		names[d.Name] = true
	}
	if !names["read"] && !names["bash"] {
		t.Fatalf("the request declares no built-in tools, so this test would prove nothing: %v", names)
	}
	return names
}

// Hash-anchored edits are off unless asked for, sit next to the built-in
// read and edit when on, and are left out of a session whose file tools run
// elsewhere: they would touch this machine's disk behind the router's back.
func TestHashlineEditIsOptInAndLocalOnly(t *testing.T) {
	cwd := t.TempDir()

	off := declaredTools(t, pigo.Config{Cwd: cwd})
	if off["hashline_read"] || off["hashline_edit"] {
		t.Fatalf("hashline tools are declared by default: %v", off)
	}

	on := declaredTools(t, pigo.Config{Cwd: cwd, EnableHashlineEdit: true})
	for _, want := range []string{"hashline_read", "hashline_edit", "read", "edit"} {
		if !on[want] {
			t.Fatalf("EnableHashlineEdit: tool %s is missing: %v", want, on)
		}
	}

	var routed []piagent.Tool = exec.GuardedCodingTools(cwd, nil)
	guarded := declaredTools(t, pigo.Config{Cwd: cwd, EnableHashlineEdit: true, RoutedBuiltins: routed})
	if guarded["hashline_read"] || guarded["hashline_edit"] {
		t.Fatalf("hashline tools are declared next to routed file tools: %v", guarded)
	}
}
