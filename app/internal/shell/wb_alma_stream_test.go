package shell

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agentlite/internal/agent"
)

func TestWbAdaptivePacerInterBurstSmoothnessAndTailSettle(t *testing.T) {
	t0 := time.Unix(1710000000, 0)
	chunk1 := "第一段分析：使用自适应突发间隔匀整吐字 pacing algorithm across network bursts. "
	p := newWbAdaptivePacer(chunk1, false, t0)

	// Step 120ms (half of initial 240ms catch-up): must reveal roughly half, never dumping 100% on frame 1.
	now := t0
	for range 7 {
		now = now.Add(16 * time.Millisecond)
		p.Step(now)
	}
	if p.shown <= 0 || p.shown >= len(chunk1) {
		t.Fatalf("expected partial smooth progress at ~112ms, got shown=%d / %d", p.shown, len(chunk1))
	}
	if !utf8.ValidString(p.pacedText.Peek()) {
		t.Fatalf("pacedText split UTF-8 rune: %q", p.pacedText.Peek())
	}

	// Drain remainder of chunk1 by ~260ms.
	for range 12 {
		now = now.Add(16 * time.Millisecond)
		p.Step(now)
	}
	if p.shown != len(chunk1) {
		t.Fatalf("expected chunk1 fully paced by ~300ms, got %d / %d", p.shown, len(chunk1))
	}

	// Arrive chunk2 after a slow 480ms model burst gap: pacer must learn gap=480ms
	// and spread chunk2 smoothly across ~480ms instead of dumping it in <180ms and stalling!
	t1 := t0.Add(480 * time.Millisecond)
	chunk2 := "第二段结论：当模型每 480ms 才返回一段增量时，文字在整个间隔期内匀速流淌而不断流停顿。"
	full := chunk1 + chunk2
	p.Ingest(full, false, t1)
	if p.gap < 450*time.Millisecond || p.gap > 500*time.Millisecond {
		t.Fatalf("expected learned inter-burst gap ~480ms, got %v", p.gap)
	}

	now = t1
	// After 220ms (less than half of 480ms gap), chunk2 must STILL be pacing smoothly (not already dumped & stalled!).
	for range 13 {
		now = now.Add(16 * time.Millisecond)
		p.Step(now)
	}
	revealedInChunk2 := p.shown - len(chunk1)
	if revealedInChunk2 <= 0 || revealedInChunk2 >= len(chunk2)-6 {
		t.Fatalf("expected chunk2 to pace evenly across 480ms gap (at 208ms got %d / %d bytes)", revealedInChunk2, len(chunk2))
	}
	if !utf8.ValidString(p.pacedText.Peek()) {
		t.Fatalf("pacedText split UTF-8 rune mid-chunk2: %q", p.pacedText.Peek())
	}

	// Now TurnDone fires while tail bytes are still buffered: pacer MUST NOT snap/cut off
	// pacedDone immediately; it drains remaining tail smoothly within ~200ms first!
	p.Ingest(full, true, now)
	if p.pacedDone.Peek() {
		t.Fatalf("pacedDone must remain false while post-TurnDone tail bytes are still revealing")
	}
	stepsToDrain := 0
	for range 20 {
		now = now.Add(16 * time.Millisecond)
		_, more := p.Step(now)
		stepsToDrain++
		if !more {
			break
		}
	}
	if p.shown != len(full) || p.pacedText.Peek() != full {
		t.Fatalf("expected full text revealed after tail drain, got %d / %d", p.shown, len(full))
	}
	if !p.pacedDone.Peek() {
		t.Fatalf("expected pacedDone=true once final tail word released")
	}
	if stepsToDrain < 2 || stepsToDrain > 16 {
		t.Fatalf("expected post-TurnDone tail to glide out over 2..16 frames (~32-256ms), took %d frames", stepsToDrain)
	}
}

func TestWorkbenchSkipsTurnJellyWhileMainChatKeepsBotMuseJelly(t *testing.T) {
	e := seedConsoleChatEnv(t)
	s := e.s
	s.ShowConsole("test")

	// Switch to a Workbench session: TurnDone MUST NOT schedule elastic jelly bounce on prose!
	_ = s.StartWorkbenchSession("WB Calm Prose")
	s.chat.msgs = []*message{
		{id: 501, role: roleUser, text: "重构流式输出", done: true, turn: 1},
		{id: 502, role: roleAgent, text: "已完成工作台流式输出优化，长文收尾保持沉稳静止。", done: false, turn: 1},
	}
	s.chat.next = 502
	s.chat.running = true
	s.beginStreamTurn()

	s.applyEvent(agent.Event{Kind: agent.TurnDone})
	if streamExt(s).jellyPending[502] {
		t.Fatalf("Workbench mode must NOT arm jellyPending bounce on finished prose")
	}
}

func TestWbSmoothScrollerContinuousVelocityNoLineWrapJerk(t *testing.T) {
	sc := newWbSmoothScroller()
	sc.Reset(true, 0)
	sc.SetTarget(24) // one 24px wrapped line

	// First 8.3ms frame at 120Hz from rest (v0=0): critically-damped 2nd-order spring
	// launches gently (< 1.0px on frame 1) instead of 1st-order exponential's instant 2.3px velocity spike!
	y1, apply, keep := sc.Step(0, 24, time.Second/120)
	if !apply || !keep {
		t.Fatalf("expected active step on frame 1")
	}
	if y1 <= 0 || y1 > 1.0 {
		t.Fatalf("expected gentle C^1 zero-jerk launch on frame 1 (0 < y1 <= 1.0px), got %v", y1)
	}

	// Mid-glide line wrap (+24px -> target 48px) preserves positive velocity seamlessly.
	cur := y1
	for range 10 {
		cur, _, _ = sc.Step(cur, 24, time.Second/120)
	}
	velBeforeWrap := sc.vel
	if velBeforeWrap <= 0 {
		t.Fatalf("expected positive cruise velocity mid-glide, got %v", velBeforeWrap)
	}
	sc.SetTarget(48)
	if sc.vel != velBeforeWrap {
		t.Fatalf("SetTarget on line wrap must preserve continuous velocity: %v -> %v", velBeforeWrap, sc.vel)
	}
	nextAfterWrap, _, _ := sc.Step(cur, 48, time.Second/120)
	if nextAfterWrap <= cur || nextAfterWrap > 48 || strings.Contains("", "unreachable") {
		t.Fatalf("expected monotonic continuation across line wrap: %v -> %v", cur, nextAfterWrap)
	}
}
