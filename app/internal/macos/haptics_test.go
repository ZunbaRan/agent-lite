package macos

import (
	"sync"
	"testing"
	"time"
)

func TestHapticConstants(t *testing.T) {
	if HapticGeneric != 0 || HapticAlignment != 1 || HapticLevelChange != 2 {
		t.Fatalf("unexpected HapticPattern enum values: generic=%d alignment=%d levelChange=%d",
			HapticGeneric, HapticAlignment, HapticLevelChange)
	}
}

func TestHapticGateDebounceAndRatchet(t *testing.T) {
	var g hapticGate
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	// First pulse passes immediately.
	if !g.allow(t0) {
		t.Fatalf("expected initial haptic pulse to be allowed")
	}
	// Pulses within 18ms are debounced.
	if g.allow(t0.Add(5 * time.Millisecond)) {
		t.Fatalf("expected pulse at +5ms to be debounced")
	}
	if g.allow(t0.Add(17 * time.Millisecond)) {
		t.Fatalf("expected pulse at +17ms to be debounced")
	}
	// Pulse at >= 18ms passes.
	if !g.allow(t0.Add(18 * time.Millisecond)) {
		t.Fatalf("expected pulse at +18ms to be allowed")
	}

	// Ratchet velocity mapping: |v| < 340 -> HapticLevelChange; |v| >= 340 -> HapticAlignment.
	var rg hapticGate
	pat, ok := rg.ratchet(t0, 120, false)
	if !ok || pat != HapticLevelChange {
		t.Fatalf("slow scroll: got (%v, %v), want (HapticLevelChange, true)", pat, ok)
	}
	pat, ok = rg.ratchet(t0.Add(20*time.Millisecond), -339.9, false)
	if !ok || pat != HapticLevelChange {
		t.Fatalf("negative slow scroll: got (%v, %v), want (HapticLevelChange, true)", pat, ok)
	}
	pat, ok = rg.ratchet(t0.Add(40*time.Millisecond), 340, false)
	if !ok || pat != HapticAlignment {
		t.Fatalf("threshold fast scroll: got (%v, %v), want (HapticAlignment, true)", pat, ok)
	}
	pat, ok = rg.ratchet(t0.Add(60*time.Millisecond), -820, false)
	if !ok || pat != HapticAlignment {
		t.Fatalf("negative fast scroll: got (%v, %v), want (HapticAlignment, true)", pat, ok)
	}

	// Edge bump emits HapticGeneric and enforces 80ms edge cooldown.
	tEdge := t0.Add(80 * time.Millisecond)
	pat, ok = rg.ratchet(tEdge, 100, true)
	if !ok || pat != HapticGeneric {
		t.Fatalf("first edge bump: got (%v, %v), want (HapticGeneric, true)", pat, ok)
	}
	if _, ok := rg.ratchet(tEdge.Add(30*time.Millisecond), 100, true); ok {
		t.Fatalf("expected edge bump at +30ms to be suppressed by 80ms edge cooldown")
	}
	if _, ok := rg.ratchet(tEdge.Add(79*time.Millisecond), 100, true); ok {
		t.Fatalf("expected edge bump at +79ms to be suppressed by 80ms edge cooldown")
	}
	// Non-edge ratchet ticks still work after 18ms even while edge cooldown is active.
	pat, ok = rg.ratchet(tEdge.Add(25*time.Millisecond), 500, false)
	if !ok || pat != HapticAlignment {
		t.Fatalf("non-edge tick during edge cooldown: got (%v, %v), want (HapticAlignment, true)", pat, ok)
	}
	// Edge bump succeeds once >= 80ms since last edge AND >= 18ms since last haptic.
	pat, ok = rg.ratchet(tEdge.Add(80*time.Millisecond), 50, true)
	if !ok || pat != HapticGeneric {
		t.Fatalf("edge bump after 80ms cooldown: got (%v, %v), want (HapticGeneric, true)", pat, ok)
	}
}

func TestPerformAndRatchetHapticLiveNoPanic(t *testing.T) {
	// Rapid 120Hz concurrent invocations must be safe and debounced in-process.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				PerformHaptic(HapticPattern(i % 3))
				RatchetHaptic(float64(i*120), i%4 == 0)
			}
		}(g)
	}
	wg.Wait()
}
