package pigo_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pi-go/pkg/ai"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
)

func TestStripANSIAndCR(t *testing.T) {
	raw := "\x1b[32mCompiling\x1b[0m \x1b]8;;https://example.com\x07crate\x1b]8;;\x07\r\n" +
		"Downloading 10%\rDownloading 55%\rDownloading 100%\n" +
		"\x1b[1;34mDone!\x1b[0m"
	got := pigo.StripANSIAndCR(raw)
	want := "Compiling crate\nDownloading 100%\nDone!"
	if got != want {
		t.Fatalf("StripANSIAndCR:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestCompressBashOutput_AllCommandFamiliesAndErrorPreservation(t *testing.T) {
	t.Run("go_test_passing_folds_noise", func(t *testing.T) {
		var sb strings.Builder
		for i := 0; i < 30; i++ {
			fmt.Fprintf(&sb, "=== RUN   TestFeature%02d\n--- PASS: TestFeature%02d (0.01s)\n", i, i)
		}
		for i := 0; i < 15; i++ {
			fmt.Fprintf(&sb, "ok  \tagentlite/internal/pkg%02d\t0.12s\n", i)
		}
		for i := 0; i < 10; i++ {
			fmt.Fprintf(&sb, "?   \tagentlite/internal/empty%02d\t[no test files]\n", i)
		}
		raw := sb.String()
		comp, saved, changed := pigo.CompressBashOutput("cd app && CGO_ENABLED=0 go test -v ./...", raw, false)
		if !changed || saved <= 0 || len(comp) >= len(raw) {
			t.Fatalf("expected compression with savedTokens>0, got changed=%v saved=%d len=%d->%d", changed, saved, len(raw), len(comp))
		}
		if !strings.Contains(comp, "collapsed") {
			t.Fatalf("expected collapsed summary marker in %q", comp)
		}
	})

	t.Run("exit_failure_preserved_100_percent_verbatim", func(t *testing.T) {
		failing := "\x1b[31m--- FAIL: TestBroken (0.01s)\n    broken_test.go:19: Error: boom\npanic: nil deref\n\ngoroutine 7 [running]:\nmain.go:42 +0x38\nFAIL\tagentlite/pkg\t0.02s\x1b[0m\n\nCommand exited with code 1"
		comp, saved, changed := pigo.CompressBashOutput("go test ./...", failing, true)
		if changed || saved != 0 || comp != failing {
			t.Fatalf("exit-failure output MUST remain 100%% verbatim: changed=%v saved=%d", changed, saved)
		}
	})

	t.Run("mixed_passing_and_diagnostics_preserves_every_error_and_stack", func(t *testing.T) {
		var sb strings.Builder
		for i := 0; i < 25; i++ {
			fmt.Fprintf(&sb, "ok  \tagentlite/internal/okpkg%02d\t0.05s\n", i)
		}
		diag := "--- FAIL: TestEdgeCase (0.02s)\n" +
			"    edge_test.go:88: Error: unexpected nil slice\n" +
			"panic: runtime error: index out of range [2] with length 0\n" +
			"goroutine 42 [running]:\n" +
			"\t/Users/dev/project/edge_test.go:91 +0x1a4\n" +
			"FAIL\tagentlite/internal/broken\t0.03s"
		sb.WriteString(diag)
		// Even when isError=false (e.g. `go test ./... || true`), diagnostics stay 100% verbatim.
		comp, _, changed := pigo.CompressBashOutput("go test ./... || true", sb.String(), false)
		if !changed {
			t.Fatalf("expected passing prefix lines to fold")
		}
		for _, line := range strings.Split(diag, "\n") {
			if !strings.Contains(comp, line) {
				t.Fatalf("diagnostic line lost during compression: %q\ncompressed:\n%s", line, comp)
			}
		}
	})

	t.Run("git_status_and_cargo_and_pytest_and_npm_and_find", func(t *testing.T) {
		// git status with conflict line preserved
		var gs strings.Builder
		gs.WriteString("On branch main\nUntracked files:\n")
		gs.WriteString("\tboth modified:   app/critical_conflict.go\n")
		for i := 0; i < 60; i++ {
			fmt.Fprintf(&gs, "\tbuild/cache/artifact_%03d.tmp\n", i)
		}
		cGit, _, okGit := pigo.CompressBashOutput("git status", gs.String(), false)
		if !okGit || !strings.Contains(cGit, "both modified:   app/critical_conflict.go") || !strings.Contains(cGit, "collapsed") {
			t.Fatalf("unexpected git status fold:\n%s", cGit)
		}

		// cargo build
		var cg strings.Builder
		for i := 0; i < 25; i++ {
			fmt.Fprintf(&cg, "   Compiling dep_crate_%02d v0.4.%d\n", i, i)
		}
		cg.WriteString("    Finished `dev` profile [unoptimized + debuginfo] target(s) in 4.12s\n")
		cCargo, _, okCargo := pigo.CompressBashOutput("cargo build", cg.String(), false)
		if !okCargo || !strings.Contains(cCargo, "Finished `dev`") || !strings.Contains(cCargo, "collapsed") {
			t.Fatalf("unexpected cargo fold:\n%s", cCargo)
		}

		// pytest
		var pt strings.Builder
		for i := 0; i < 25; i++ {
			fmt.Fprintf(&pt, "tests/test_api.py::test_case_%02d PASSED [ %2d%%]\n", i, i*4)
		}
		pt.WriteString("============================== 25 passed in 0.84s ==============================\n")
		cPy, _, okPy := pigo.CompressBashOutput("pytest -v", pt.String(), false)
		if !okPy || !strings.Contains(cPy, "25 passed in 0.84s") || !strings.Contains(cPy, "collapsed") {
			t.Fatalf("unexpected pytest fold:\n%s", cPy)
		}

		// npm install
		var np strings.Builder
		for i := 0; i < 30; i++ {
			fmt.Fprintf(&np, "npm http fetch GET 200 https://registry.npmjs.org/pkg-%02d 12ms\n", i)
		}
		np.WriteString("added 142 packages in 3s\n")
		cNpm, _, okNpm := pigo.CompressBashOutput("npm install", np.String(), false)
		if !okNpm || !strings.Contains(cNpm, "added 142 packages") || !strings.Contains(cNpm, "collapsed") {
			t.Fatalf("unexpected npm fold:\n%s", cNpm)
		}

		// find listing with mid-output Permission denied preserved
		var fd strings.Builder
		for i := 0; i < 90; i++ {
			if i == 45 {
				fd.WriteString("find: ./secret: Permission denied\n")
			}
			fmt.Fprintf(&fd, "./module/file_%03d.ts\n", i)
		}
		cFind, _, okFind := pigo.CompressBashOutput("find . -maxdepth 3", fd.String(), false)
		if !okFind || !strings.Contains(cFind, "Permission denied") || !strings.Contains(cFind, "collapsed") {
			t.Fatalf("unexpected find fold:\n%s", cFind)
		}
	})
}

func TestBackend_BashDenoiserCreationTimeOnlyAndZeroPrefixMutations(t *testing.T) {
	_, _, _, srv := newTestMCP(t)
	cwd := t.TempDir()
	sampleFile := filepath.Join(cwd, "sample.txt")
	const sampleContent = "line-1: exact\nline-2: untouched\nline-3: content\n"
	if err := os.WriteFile(sampleFile, []byte(sampleContent), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var step atomic.Int32
	var seenBashToolResult string
	var seenReadToolResult string
	var turn1ToolMsgSnapshot string
	var turn2ToolMsgSnapshot string

	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(8)
		n := step.Add(1)
		go func() {
			var msg ai.Message
			switch n {
			case 1:
				// Execute both bash (noisy ANSI + 100-line find/ls output) and read (must NEVER be touched!).
				tcBash := ai.ToolCallBlock("tc-bash-1", "bash", map[string]any{
					"command": `i=1; while [ $i -le 85 ]; do printf "\033[32m./item_%03d.go\033[0m\n" "$i"; i=$((i+1)); done`,
				})
				tcRead := ai.ToolCallBlock("tc-read-1", "read", map[string]any{
					"path": sampleFile,
				})
				tcTodo := ai.ToolCallBlock("tc-todo-1", "mcp__lite__todo_add", map[string]any{
					"items": []any{map[string]any{"title": "Verify denoiser"}},
				})
				msg = ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{tcBash, tcRead, tcTodo},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopToolUse,
					Timestamp:       ai.NowMillis(),
				}
			case 2:
				mu.Lock()
				for _, m := range tx.Messages {
					if m.Role == ai.RoleToolResult && m.ToolCallID == "tc-bash-1" {
						seenBashToolResult = m.TextContent()
						turn1ToolMsgSnapshot = seenBashToolResult
					}
					if m.Role == ai.RoleToolResult && m.ToolCallID == "tc-read-1" {
						seenReadToolResult = m.TextContent()
					}
				}
				mu.Unlock()
				msg = ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("Turn 1 complete")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Timestamp:       ai.NowMillis(),
				}
			default:
				mu.Lock()
				for _, m := range tx.Messages {
					if m.Role == ai.RoleToolResult && m.ToolCallID == "tc-bash-1" {
						turn2ToolMsgSnapshot = m.TextContent()
					}
				}
				mu.Unlock()
				msg = ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("Turn 2 complete")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Timestamp:       ai.NowMillis(),
				}
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: msg.StopReason, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          cwd,
		SessionDir:   t.TempDir(),
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Bash denoiser KV safety test.",
		LiteServer:   srv.CoreMCP(),
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	var econ agent.TokenEconProvider = b

	if err := b.Prompt("run noisy bash and read file"); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	drainTurnDone(t, b.Events(), 10*time.Second)

	if err := b.Prompt("follow up turn"); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	drainTurnDone(t, b.Events(), 10*time.Second)

	mu.Lock()
	bashRes := seenBashToolResult
	readRes := seenReadToolResult
	t1Snap := turn1ToolMsgSnapshot
	t2Snap := turn2ToolMsgSnapshot
	mu.Unlock()

	if strings.Contains(bashRes, "\x1b[") {
		t.Fatalf("expected ANSI escape codes stripped from bash output, got %q", bashRes)
	}
	if !strings.Contains(readRes, "line-2: untouched") {
		t.Fatalf("expected read tool output completely untouched, got %q", readRes)
	}
	if t1Snap == "" || t1Snap != t2Snap {
		t.Fatalf("historical bash toolResult mutated between turns!\nturn1=%q\nturn2=%q", t1Snap, t2Snap)
	}

	stats := econ.TokenEconStats()
	if stats.CompressedCommands != 1 || stats.SavedTokens <= 0 {
		t.Fatalf("expected CompressedCommands=1 and SavedTokens>0, got %+v", stats)
	}
	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected PrefixMutations() == 0, got %d", muts)
	}
}
