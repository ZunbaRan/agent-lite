package pigo_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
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

func makeSolidTestPNG(t *testing.T, w, h int, c color.NRGBA) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestBackend_ContextImagesOffloadPersistenceAndZeroMutationFastPath(t *testing.T) {
	agentDir := t.TempDir()
	cwdDir := t.TempDir()
	sessDir := t.TempDir()

	var mu sync.Mutex
	var lastImageCount int
	var lastOffloadPlaceholders int

	makeStream := func() ai.StreamFn {
		return func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			s := ai.NewEventStream(8)
			go func() {
				imgs := 0
				placeholders := 0
				for _, m := range tx.Messages {
					for _, blk := range m.Content {
						if blk.Type == ai.ContentImage {
							imgs++
						}
						if blk.Type == ai.ContentText && strings.Contains(blk.Text, "[Image offloaded from model context by user") {
							placeholders++
						}
					}
				}
				mu.Lock()
				lastImageCount = imgs
				lastOffloadPlaceholders = placeholders
				mu.Unlock()

				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("ack")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Usage:           &ai.Usage{Input: 800, CacheRead: 3200, Output: 12},
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			}()
			return s
		}
	}

	b := pigo.New(pigo.Config{
		AgentDir:     agentDir,
		Cwd:          cwdDir,
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Context image offload KV test.",
		StreamFn:     makeStream(),
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	img1 := makeSolidTestPNG(t, 128, 96, color.NRGBA{R: 220, G: 50, B: 50, A: 255})
	img2 := makeSolidTestPNG(t, 96, 160, color.NRGBA{R: 50, G: 180, B: 80, A: 255})
	img3 := makeSolidTestPNG(t, 140, 140, color.NRGBA{R: 40, G: 90, B: 220, A: 255})

	// Turn 1 with 2 images.
	if err := b.PromptWithImages("inspect first two screenshots", []agent.ImageAttachment{
		{Data: img1, MimeType: "image/png"},
		{Data: img2, MimeType: "image/png"},
	}); err != nil {
		t.Fatalf("PromptWithImages 1: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	// Turn 2 with 1 image (offloadedSet is empty -> OnContext takes zero-copy nil fast path).
	if err := b.PromptWithImages("inspect third screenshot", []agent.ImageAttachment{
		{Data: img3, MimeType: "image/png"},
	}); err != nil {
		t.Fatalf("PromptWithImages 2: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	mu.Lock()
	if lastImageCount != 3 || lastOffloadPlaceholders != 0 {
		mu.Unlock()
		t.Fatalf("expected 3 live images & 0 placeholders when offloadedSet empty, got %d / %d", lastImageCount, lastOffloadPlaceholders)
	}
	mu.Unlock()

	items := b.ContextImages()
	if len(items) != 3 {
		t.Fatalf("expected 3 ContextImageItems, got %d", len(items))
	}
	for i, it := range items {
		if it.ID == "" || !strings.Contains(it.ID, ":") || it.Offloaded {
			t.Fatalf("unexpected item[%d]: %+v", i, it)
		}
		if it.EstTokens < 256 || it.EstTokens > 1600 {
			t.Fatalf("expected EstTokens in [256, 1600], got %d", it.EstTokens)
		}
		if len(it.ThumbPNG) == 0 {
			t.Fatalf("expected non-empty <=64x64 ThumbPNG on item[%d]", i)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(it.ThumbPNG))
		if err != nil || cfg.Width > 64 || cfg.Height > 64 {
			t.Fatalf("invalid thumbnail PNG on item[%d]: cfg=%+v err=%v", i, cfg, err)
		}
	}
	if items[0].Turn != 1 || items[1].Turn != 1 || items[2].Turn != 2 {
		t.Fatalf("unexpected Turn numbers: %d, %d, %d", items[0].Turn, items[1].Turn, items[2].Turn)
	}

	// Offload first image explicitly and verify persistence + targeted replacement.
	if err := b.SetContextImageOffloaded(items[0].ID, true); err != nil {
		t.Fatalf("SetContextImageOffloaded: %v", err)
	}
	offFile := filepath.Join(sessDir, "offloaded_images.json")
	rawOff, err := os.ReadFile(offFile)
	if err != nil || !strings.Contains(string(rawOff), items[0].ID) {
		t.Fatalf("expected offloaded_images.json to contain %s, err=%v raw=%s", items[0].ID, err, string(rawOff))
	}

	if err := b.Prompt("turn 3 after offloading image 0"); err != nil {
		t.Fatalf("Prompt 3: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	mu.Lock()
	if lastImageCount != 2 || lastOffloadPlaceholders != 1 {
		mu.Unlock()
		t.Fatalf("expected 2 live images & 1 placeholder, got %d / %d", lastImageCount, lastOffloadPlaceholders)
	}
	mu.Unlock()

	// Original chat bubbles in SessionMessages() must still retain all image parts!
	sessMsgs := b.SessionMessages()
	totalChatImgParts := 0
	for _, sm := range sessMsgs {
		for _, pt := range sm.Parts {
			if pt.Kind == "image" {
				totalChatImgParts++
			}
		}
	}
	if totalChatImgParts != 3 {
		t.Fatalf("expected all 3 chat image parts to remain visible in SessionMessages(), got %d", totalChatImgParts)
	}

	// KeepLatestContextImages(1) offloads image 1 as well, keeping only latest image 2.
	changed, err := b.KeepLatestContextImages(1)
	if err != nil || changed != 1 {
		t.Fatalf("KeepLatestContextImages(1) = (%d, %v), want (1, nil)", changed, err)
	}
	snap := b.TokenEconStats()
	if snap.TotalImages != 3 || snap.ActiveImages != 1 || snap.OffloadedImages != 2 || snap.OffloadedTokens <= 0 {
		t.Fatalf("unexpected TokenEconStats after KeepLatestContextImages(1): %+v", snap)
	}

	sessFile := b.CurrentSessionFile()
	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected PrefixMutations() == 0, got %d", muts)
	}
	_ = b.Close()

	// Reopen in a fresh Backend to verify persisted offloaded_images.json reloads cleanly.
	b2 := pigo.New(pigo.Config{
		AgentDir:     agentDir,
		Cwd:          cwdDir,
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Context image offload KV test.",
		StreamFn:     makeStream(),
	})
	if err := b2.Start(); err != nil {
		t.Fatalf("b2.Start: %v", err)
	}
	defer b2.Close()

	if _, err := b2.SwitchSession(sessFile); err != nil {
		t.Fatalf("SwitchSession: %v", err)
	}
	snap2 := b2.TokenEconStats()
	if snap2.ActiveImages != 1 || snap2.OffloadedImages != 2 {
		t.Fatalf("expected persisted offload state reloaded on restart, got %+v", snap2)
	}

	// KeepLatestContextImages(-1) restores all images!
	restored, err := b2.KeepLatestContextImages(-1)
	if err != nil || restored != 2 {
		t.Fatalf("KeepLatestContextImages(-1) = (%d, %v), want (2, nil)", restored, err)
	}
	if err := b2.Prompt("turn 4 with all images restored"); err != nil {
		t.Fatalf("Prompt 4: %v", err)
	}
	drainTurnDone(t, b2.Events(), 5*time.Second)

	mu.Lock()
	if lastImageCount != 3 || lastOffloadPlaceholders != 0 {
		mu.Unlock()
		t.Fatalf("expected all 3 images restored to LLM context, got %d / %d", lastImageCount, lastOffloadPlaceholders)
	}
	mu.Unlock()
	if muts := b2.PrefixMutations(); muts != 0 {
		t.Fatalf("expected b2.PrefixMutations() == 0, got %d", muts)
	}
}

func TestBackend_CompactionLosslessArchiveAndGapBackstop(t *testing.T) {
	sessDir := t.TempDir()

	var mu sync.Mutex
	var compactCallbackSummary string
	var postCompactContextDump string
	var callNum atomic.Int32

	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(8)
		go func() {
			n := callNum.Add(1)
			isCompactCall := false
			var dump strings.Builder
			for _, m := range tx.Messages {
				txt := m.TextContent()
				dump.WriteString(txt)
				dump.WriteByte('\n')
				if strings.Contains(txt, "<conversation>") || strings.Contains(txt, "Summarize concisely.") {
					isCompactCall = true
				}
			}

			if isCompactCall && n == 7 {
				// Summarizer deliberately omits hard identifiers (file path, project slug, URL, L1 marker, open item)!
				incompleteSummary := "## Goal\nRefactor payment module.\n## Progress\nDiscussed high-level design."
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock(incompleteSummary)},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Usage:           &ai.Usage{Input: 2000, Output: 120},
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: incompleteSummary, Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
				return
			}

			mu.Lock()
			postCompactContextDump = dump.String()
			mu.Unlock()

			// Non-repetitive large reply so KeepRecentTokens cut point triggers cleanly.
			var body strings.Builder
			for k := 0; k < 260; k++ {
				body.WriteString("Detailed architecture analysis segment #")
				body.WriteString(strings.Repeat("x", (k%7)+1))
				body.WriteString(" covering ledger settlement invariants and storage bounds. ")
			}
			replyText := body.String()
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock(replyText)},
				ContentIsBlocks: true,
				API:             model.API,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Usage:           &ai.Usage{Input: 4000, CacheRead: 125_000, Output: 1200},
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
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Compaction archive & gap-backstop test.",
		StreamFn:     streamFn,
		OnCompact: func(_, summary string) {
			mu.Lock()
			compactCallbackSummary = summary
			mu.Unlock()
		},
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	anchorHeader := "[project:aurora-ledger] Consult AGENTS.md and [L1:kv-freeze-rule] for app/internal/payments/settlement.go and https://specs.aurora.internal/v3/ledger.\n- [ ] Enforce idempotency key uniqueness\n"
	filler := strings.Repeat(" Context specification details with varied technical constraints.", 280)
	for i := 0; i < 6; i++ {
		prompt := filler
		if i == 0 {
			prompt = anchorHeader + filler
		}
		if err := b.Prompt(prompt); err != nil {
			t.Fatalf("Prompt %d: %v", i, err)
		}
		drainTurnDone(t, b.Events(), 5*time.Second)
	}

	if err := b.Compact("Summarize concisely."); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	var endEv agent.Event
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-b.Events():
			if ev.Kind == agent.CompactionEnd {
				endEv = ev
				goto compacted
			}
		case <-deadline:
			t.Fatalf("timed out waiting for CompactionEnd")
		}
	}
compacted:
	if endEv.IsError || endEv.Aborted {
		t.Fatalf("unexpected CompactionEnd error: %+v", endEv)
	}

	econStats := b.TokenEconStats()
	if !econStats.LastGapVerified {
		t.Fatalf("expected LastGapVerified == true after compaction")
	}
	if econStats.LastArchivePath == "" {
		t.Fatalf("expected LastArchivePath to be recorded")
	}
	archBytes, err := os.ReadFile(econStats.LastArchivePath)
	if err != nil {
		t.Fatalf("read compaction archive %s: %v", econStats.LastArchivePath, err)
	}
	archText := string(archBytes)
	for _, must := range []string{
		"Lossless Compaction Transcript Archive",
		"app/internal/payments/settlement.go",
		"aurora-ledger",
		"https://specs.aurora.internal/v3/ledger",
		"AGENTS.md",
		"Enforce idempotency key uniqueness",
	} {
		if !strings.Contains(archText, must) {
			t.Fatalf("archive missing %q", must)
		}
	}

	// Verify gap-backstop appended [Key Context Preserved] to OnCompact, CompactionEnd, and live next-turn LLM context!
	if err := b.Prompt("next turn after compaction"); err != nil {
		t.Fatalf("post-compact Prompt: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	mu.Lock()
	cbSum := compactCallbackSummary
	ctxDump := postCompactContextDump
	mu.Unlock()

	for _, target := range []struct {
		name string
		text string
	}{
		{"OnCompact summary", cbSum},
		{"CompactionEnd.Text", endEv.Text},
		{"Post-compaction LLM context", ctxDump},
	} {
		for _, want := range []string{
			"[Key Context Preserved]",
			"app/internal/payments/settlement.go",
			"aurora-ledger",
			"https://specs.aurora.internal/v3/ledger",
			"AGENTS.md",
			"Enforce idempotency key uniqueness",
		} {
			if !strings.Contains(target.text, want) {
				t.Fatalf("%s missing preserved identifier %q:\n%s", target.name, want, target.text)
			}
		}
	}
}
