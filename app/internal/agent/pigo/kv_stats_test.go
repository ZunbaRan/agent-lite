package pigo_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pi-go/pkg/ai"
	"pi-go/pkg/session"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/botpool"
	"agentlite/internal/botroster"
)

func drainTurnDone(t *testing.T, ch <-chan agent.Event, timeout time.Duration) (events []agent.Event) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-ch:
			events = append(events, ev)
			if ev.Kind == agent.TurnDone {
				return events
			}
		case <-deadline:
			t.Fatalf("timed out waiting for TurnDone (got %d events)", len(events))
		}
	}
}

// TestKV_StudioServerStaticDirectExposureAndNoRestartToolsRemoved verifies P0 #4:
// StudioServer tools are mounted statically (ExposureDirect) from Turn 1 so
// tool_search never mutates params["tools"] mid-session and restarting a
// persisted session never emits toolsRemoved.
func TestKV_StudioServerStaticDirectExposureAndNoRestartToolsRemoved(t *testing.T) {
	_, _, _, srv := newTestMCP(t)
	agentDir := t.TempDir()
	cwdDir := t.TempDir()
	sessDir := t.TempDir()

	var mu sync.Mutex
	var turnToolsAdded [][]string
	var turnToolsRemoved [][]string

	makeStreamFn := func() ai.StreamFn {
		return func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			s := ai.NewEventStream(8)
			go func() {
				var added, removed []string
				for _, m := range tx.Messages {
					for _, td := range m.ToolsAdded {
						added = append(added, td.Name)
					}
					for _, rm := range m.ToolsRemoved {
						removed = append(removed, rm.Name)
					}
				}
				mu.Lock()
				turnToolsAdded = append(turnToolsAdded, added)
				turnToolsRemoved = append(turnToolsRemoved, removed)
				mu.Unlock()

				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("ok")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Usage:           &ai.Usage{Input: 1000, CacheRead: 9000, Output: 20},
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "ok", Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			}()
			return s
		}
	}

	b1 := pigo.New(pigo.Config{
		AgentDir:     agentDir,
		Cwd:          cwdDir,
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Static studio test.",
		LiteServer:   srv.CoreMCP(),
		StudioServer: srv.StudioMCP(),
		StreamFn:     makeStreamFn(),
	})
	if err := b1.Start(); err != nil {
		t.Fatalf("b1.Start: %v", err)
	}
	sessFile := b1.CurrentSessionFile()
	if err := b1.Prompt("turn 1"); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	drainTurnDone(t, b1.Events(), 5*time.Second)

	if err := b1.Prompt("turn 2"); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	drainTurnDone(t, b1.Events(), 5*time.Second)

	if muts := b1.PrefixMutations(); muts != 0 {
		t.Fatalf("expected 0 prefix mutations across turns 1-2, got %d", muts)
	}
	_ = b1.Close()

	// Cold restart: reopen the persisted JSONL session in a brand-new Backend.
	b2 := pigo.New(pigo.Config{
		AgentDir:     agentDir,
		Cwd:          cwdDir,
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Static studio test.",
		LiteServer:   srv.CoreMCP(),
		StudioServer: srv.StudioMCP(),
		StreamFn:     makeStreamFn(),
	})
	if err := b2.Start(); err != nil {
		t.Fatalf("b2.Start: %v", err)
	}
	defer b2.Close()

	if _, err := b2.SwitchSession(sessFile); err != nil {
		t.Fatalf("SwitchSession: %v", err)
	}
	if err := b2.Prompt("turn 3 after restart"); err != nil {
		t.Fatalf("Prompt 3: %v", err)
	}
	drainTurnDone(t, b2.Events(), 5*time.Second)

	if muts := b2.PrefixMutations(); muts != 0 {
		t.Fatalf("expected 0 prefix mutations after restart, got %d", muts)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(turnToolsAdded) < 3 {
		t.Fatalf("expected 3 turns recorded, got %d", len(turnToolsAdded))
	}
	sawStudioOnTurn1 := false
	for _, name := range turnToolsAdded[0] {
		if strings.HasPrefix(name, "mcp__studio__") {
			sawStudioOnTurn1 = true
			break
		}
	}
	if !sawStudioOnTurn1 {
		t.Fatalf("expected mcp__studio__* tools exposed statically on Turn 1, got %v", turnToolsAdded[0])
	}
	for i, rem := range turnToolsRemoved {
		if len(rem) > 0 {
			t.Fatalf("turn %d unexpectedly emitted toolsRemoved=%v (KV cache bust!)", i+1, rem)
		}
	}
}

// TestKV_PrefixMutationsDetectsActiveToolChange verifies that hashSystemPromptDraft
// includes active tool declarations so any mid-session tool set mutation bumps
// PrefixMutations().
func TestKV_PrefixMutationsDetectsActiveToolChange(t *testing.T) {
	_, _, _, srv := newTestMCP(t)
	streamFn := func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(4)
		go func() {
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock("ok")},
				ContentIsBlocks: true,
				API:             model.API,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Timestamp:       ai.NowMillis(),
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Tool mutation detector.",
		LiteServer:   srv.CoreMCP(),
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("turn 1"); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)
	if b.PrefixMutations() != 0 {
		t.Fatalf("expected 0 mutations on turn 1, got %d", b.PrefixMutations())
	}

	// Mutate active tool list mid-session; next turn must catch the mutation.
	b.Runtime().SetActiveToolsByName([]string{"read"})
	if err := b.Prompt("turn 2"); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)
	if b.PrefixMutations() < 1 {
		t.Fatalf("expected PrefixMutations() >= 1 after mid-session active tool mutation, got %d", b.PrefixMutations())
	}
}

// TestKV_SetModelSkipsNoOpDuplicatesAndUpdatesContextWindow verifies that
// calling SetModel with an unchanged (model, thinking) does not write duplicate
// model_change/thinking_level_change JSONL entries, and that ContextWindow
// reflects the active model's real window.
func TestKV_SetModelSkipsNoOpDuplicatesAndUpdatesContextWindow(t *testing.T) {
	sessDir := t.TempDir()
	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "SetModel dedup test.",
		StreamFn: func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			s := ai.NewEventStream(4)
			go func() {
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("hi")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			}()
			return s
		},
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	// Seed JSONL on disk with 1 turn.
	if err := b.Prompt("hello"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	if u := b.SessionStats(); u.ContextWindow != 1_000_000 {
		t.Fatalf("deepseek-v4-flash ContextWindow = %d, want 1000000", u.ContextWindow)
	}

	sessFile := b.CurrentSessionFile()
	countModelEntries := func() (modelChg, thinkChg int) {
		raw, err := os.ReadFile(sessFile)
		if err != nil {
			return 0, 0
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var e session.Entry
			if json.Unmarshal([]byte(line), &e) == nil {
				switch e.Type {
				case session.EntryTypeModelChange:
					modelChg++
				case session.EntryTypeThinkingLevelChange:
					thinkChg++
				}
			}
		}
		return modelChg, thinkChg
	}
	mBefore, tBefore := countModelEntries()

	// Repeated identical SetModel calls must be complete no-ops.
	for i := 0; i < 5; i++ {
		if err := b.SetModel("deepseek-v4-flash", "low"); err != nil {
			t.Fatalf("SetModel no-op %d: %v", i, err)
		}
	}
	mAfter, tAfter := countModelEntries()
	if mAfter != mBefore || tAfter != tBefore {
		t.Fatalf("no-op SetModel wrote duplicate JSONL entries: model %d->%d, thinking %d->%d", mBefore, mAfter, tBefore, tAfter)
	}

	// Genuine model change to deepseek-chat updates ContextWindow to 128k.
	if err := b.SetModel("deepseek-chat", "off"); err != nil {
		t.Fatalf("SetModel deepseek-chat: %v", err)
	}
	if u := b.SessionStats(); u.ContextWindow != 128_000 {
		t.Fatalf("deepseek-chat ContextWindow = %d, want 128000", u.ContextWindow)
	}
}

// TestSessionStats_CachedZeroAllocAndSkipsAborted verifies P0 #5 & #6:
//   - Repeated SessionStats() calls allocate 0 B/op (cached).
//   - CacheWrite is included in ContextTokens and LastInput.
//   - Aborted / Error / zero-usage assistant turns do NOT plunge ContextTokens or
//     LastCacheRead to 0.
func TestSessionStats_CachedZeroAllocAndSkipsAborted(t *testing.T) {
	var turn atomic.Int32
	streamFn := func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(8)
		go func() {
			n := turn.Add(1)
			switch n {
			case 1:
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("Turn 1 answer")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Usage: &ai.Usage{
						Input:      5000,
						CacheRead:  20000,
						CacheWrite: 1000,
						Output:     500,
					},
					Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "Turn 1 answer", Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			case 2:
				// Simulate aborted turn with zero/tiny usage.
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("partial")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopAborted,
					Usage:           &ai.Usage{},
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventError, Reason: ai.StopAborted, Error: &msg})
				s.End(&msg)
			}
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Stats cache test.",
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("first turn"); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	u1 := b.SessionStats()
	if u1.ContextWindow != 1_000_000 {
		t.Fatalf("ContextWindow = %d, want 1000000", u1.ContextWindow)
	}
	if u1.ContextTokens != 26500 {
		t.Fatalf("ContextTokens = %d, want 26500 (Input+CacheRead+CacheWrite+Output)", u1.ContextTokens)
	}
	if u1.LastInput != 6000 || u1.LastCacheRead != 20000 {
		t.Fatalf("LastInput=%d LastCacheRead=%d, want 6000 / 20000", u1.LastInput, u1.LastCacheRead)
	}

	// Verify 0 allocations on cached steady-state calls (0 B/frame!).
	allocs := testing.AllocsPerRun(50, func() {
		u := b.SessionStats()
		if u.ContextTokens != 26500 {
			t.Fatalf("unexpected cached ContextTokens=%d", u.ContextTokens)
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op on cached SessionStats(), got %v", allocs)
	}

	// Concurrent reads under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = b.SessionStats()
			}
		}()
	}
	wg.Wait()

	// Turn 2 aborts with zero usage: ContextTokens and LastCacheRead must NOT plunge to 0!
	if err := b.Prompt("aborted turn"); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	u2 := b.SessionStats()
	if u2.ContextTokens < 26500 {
		t.Fatalf("aborted turn plunged ContextTokens to %d (want >= 26500)", u2.ContextTokens)
	}
	if u2.LastCacheRead != 20000 || u2.LastInput != 6000 {
		t.Fatalf("aborted turn overwrote LastInput/LastCacheRead: got %d / %d", u2.LastInput, u2.LastCacheRead)
	}
}

// TestSessionStats_DropsImmediatelyAfterCompactionAndEmitsEvents verifies P0 #5
// and P1 compaction events: Compact() emits CompactionStart + CompactionEnd and
// SessionStats().ContextTokens drops immediately without needing another turn.
func TestSessionStats_DropsImmediatelyAfterCompactionAndEmitsEvents(t *testing.T) {
	var callNum atomic.Int32
	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(8)
		go func() {
			n := callNum.Add(1)
			// Detect compaction summarization request by system/user prompt content.
			isCompactCall := false
			for _, m := range tx.Messages {
				if strings.Contains(m.TextContent(), "Summarize") || strings.Contains(m.TextContent(), "checkpoint") || strings.Contains(m.TextContent(), "compaction") {
					isCompactCall = true
				}
			}
			if isCompactCall && n > 6 {
				summary := "## Goal\nRetain anchor facts.\n## Progress\nCompleted turns 1-6."
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock(summary)},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Usage:           &ai.Usage{Input: 2000, Output: 200},
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: summary, Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
				return
			}
			// Simulate large assistant replies and high pre-compaction context usage (~133.6k).
			body := strings.Repeat("Detailed technical discussion block for context build-up. ", 400)
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock(body)},
				ContentIsBlocks: true,
				API:             model.API,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Usage: &ai.Usage{
					Input:     3600,
					CacheRead: 129_000,
					Output:    1000,
				},
				Timestamp: ai.NowMillis(),
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: body, Partial: &msg})
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		SessionDir:   t.TempDir(),
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Compaction stats test.",
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	// Populate enough turns (>20k kept recent tokens) so pi-go PrepareCompaction has a valid cut point.
	bigPrompt := strings.Repeat("Project specification section with concrete numbers and requirements. ", 350)
	for i := 0; i < 6; i++ {
		if err := b.Prompt(bigPrompt); err != nil {
			t.Fatalf("Prompt %d: %v", i, err)
		}
		drainTurnDone(t, b.Events(), 5*time.Second)
	}

	preStats := b.SessionStats()
	if preStats.ContextTokens < 130_000 {
		t.Fatalf("expected pre-compaction ContextTokens >= 130000, got %d", preStats.ContextTokens)
	}

	// Trigger compaction and verify CompactionStart + CompactionEnd events.
	if err := b.Compact("Summarize key facts concisely."); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	sawStart := false
	sawEnd := false
	var endEv agent.Event
	deadline := time.After(3 * time.Second)
	for !(sawStart && sawEnd) {
		select {
		case ev := <-b.Events():
			switch ev.Kind {
			case agent.CompactionStart:
				sawStart = true
			case agent.CompactionEnd:
				sawEnd = true
				endEv = ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for CompactionStart/End (sawStart=%v sawEnd=%v)", sawStart, sawEnd)
		}
	}
	if endEv.IsError || endEv.Aborted {
		t.Fatalf("expected clean CompactionEnd, got %+v", endEv)
	}
	if endEv.TokensBefore < 130_000 || endEv.TokensAfter <= 0 || endEv.TokensAfter >= endEv.TokensBefore {
		t.Fatalf("expected CompactionEnd TokensBefore > TokensAfter > 0, got before=%d after=%d", endEv.TokensBefore, endEv.TokensAfter)
	}

	postStats := b.SessionStats()
	if postStats.ContextTokens >= preStats.ContextTokens {
		t.Fatalf("expected SessionStats().ContextTokens to drop immediately after Compact(): before=%d after=%d",
			preStats.ContextTokens, postStats.ContextTokens)
	}
	if postStats.ContextTokens != endEv.TokensAfter {
		t.Fatalf("expected post-compaction ContextTokens (%d) == CompactionEnd.TokensAfter (%d)",
			postStats.ContextTokens, endEv.TokensAfter)
	}
	if b.IsCompacting() {
		t.Fatalf("expected IsCompacting() == false after Compact completes")
	}
}

// TestKV_MultiBotRosterChurnAndDropPackZeroPrefixMutations verifies Issue #3 Red Line #1:
// Adding/renaming/deleting peer Bots or calling use_pack + drop_pack inside a live
// multi-step pigo.Backend tool loop produces ZERO mid-session KV-Cache prefix mutations
// (b.PrefixMutations() == 0 && capSess.PrefixMutations() == 0).
func TestKV_MultiBotRosterChurnAndDropPackZeroPrefixMutations(t *testing.T) {
	_, _, _, srv := newTestMCP(t)
	tmp := t.TempDir()
	svc, err := botpool.OpenService(botpool.ServiceOptions{
		StateDir: tmp + "/state",
		MainName: "Studio-Chief",
		PackCatalogProvider: func() []botroster.CapabilityPackSpec {
			return []botroster.CapabilityPackSpec{
				{Name: "arch-pack", Kind: "skill", Summary: "Architecture checklist", FullContent: "FULL_ARCH_RULES", State: botroster.StateCatalog},
			}
		},
	})
	if err != nil {
		t.Fatalf("OpenService: %v", err)
	}
	defer svc.Close()

	botA, err := svc.Roster.Create(botroster.CreateBotRequest{
		Name:   "主审Bot",
		Handle: "reviewer",
		Role:   "Code reviewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetBotService(svc, func(string) (string, string) {
		return botA.ID, botroster.FormatForegroundAddr(botA.ID)
	})
	capSess, err := svc.CapabilitySession(botA.ID)
	if err != nil {
		t.Fatal(err)
	}
	frozenPrompt := capSess.OnTurnStart()

	var step atomic.Int32
	streamFn := func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(8)
		n := step.Add(1)
		go func() {
			var msg ai.Message
			switch n {
			case 1:
				// Step 1 inside Turn 1: call list_bots, use_pack, and drop_pack in one multi-tool step!
				tc1 := ai.ToolCallBlock("c-list", "mcp__studio__list_bots", map[string]any{})
				tc2 := ai.ToolCallBlock("c-use", "mcp__studio__use_pack", map[string]any{"name": "arch-pack"})
				tc3 := ai.ToolCallBlock("c-drop", "mcp__studio__drop_pack", map[string]any{"name": "arch-pack"})
				msg = ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{tc1, tc2, tc3},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopToolUse,
					Usage:           &ai.Usage{Input: 500, CacheRead: 4000, Output: 40},
					Timestamp:       ai.NowMillis(),
				}
			default:
				msg = ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("done")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Usage:           &ai.Usage{Input: 500, CacheRead: 4500, Output: 10},
					Timestamp:       ai.NowMillis(),
				}
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: msg.StopReason, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	coreSrv, studioSrv, _ := srv.SessionServersForKind(botA.ID, "bot")
	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		SessionDir:   t.TempDir(),
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: frozenPrompt,
		LiteServer:   coreSrv,
		StudioServer: studioSrv,
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("b.Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("Turn 1 with use_pack + drop_pack"); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	// Churn teammates (create, rename, delete) between turns -> active Bot's prefix stays 100% untouched!
	peer, _ := svc.Roster.Create(botroster.CreateBotRequest{Name: "新队友", Handle: "peer1"})
	renamed := "改名队友"
	_, _ = svc.Roster.Update(peer.ID, botroster.UpdateBotPatch{Name: &renamed})
	_ = svc.Roster.Delete(peer.ID)
	capSess.OnTurnEnd()

	if err := b.Prompt("Turn 2 after teammate churn and deferred drop_pack"); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected pigo.Backend.PrefixMutations() == 0, got %d", muts)
	}
	if capMuts := capSess.PrefixMutations(); capMuts != 0 {
		t.Fatalf("expected TurnCapabilitySession.PrefixMutations() == 0, got %d", capMuts)
	}
}
