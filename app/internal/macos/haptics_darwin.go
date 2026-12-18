//go:build darwin

package macos

import (
	"math"
	"sync"
	"time"

	"github.com/ebitengine/purego/objc"
)

// HapticPattern selects an AppKit NSHapticFeedbackPattern for Force Touch trackpads.
type HapticPattern int

const (
	HapticGeneric     HapticPattern = 0
	HapticAlignment   HapticPattern = 1
	HapticLevelChange HapticPattern = 2
)

const (
	hapticMinInterval  = 18 * time.Millisecond
	hapticEdgeCooldown = 80 * time.Millisecond
	// NSHapticFeedbackPerformanceTimeNow = 1
	nsHapticPerformanceTimeNow uint = 1
)

type hapticGate struct {
	mu       sync.Mutex
	lastAt   time.Time
	lastEdge time.Time
}

func (g *hapticGate) allow(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.lastAt.IsZero() && now.Sub(g.lastAt) < hapticMinInterval {
		return false
	}
	g.lastAt = now
	return true
}

func (g *hapticGate) ratchet(now time.Time, velocityPxPerSec float64, atEdge bool) (HapticPattern, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.lastAt.IsZero() && now.Sub(g.lastAt) < hapticMinInterval {
		return 0, false
	}
	if atEdge {
		if !g.lastEdge.IsZero() && now.Sub(g.lastEdge) < hapticEdgeCooldown {
			return 0, false
		}
		g.lastEdge = now
		g.lastAt = now
		return HapticGeneric, true
	}
	g.lastAt = now
	if math.Abs(velocityPxPerSec) < 340 {
		return HapticLevelChange, true
	}
	return HapticAlignment, true
}

var defaultHapticGate hapticGate

func performHapticRaw(pattern HapticPattern) {
	pool(func() {
		cls := objc.GetClass("NSHapticFeedbackManager")
		if cls == 0 {
			return
		}
		performer := objc.ID(cls).Send(sel("defaultPerformer"))
		if performer == 0 {
			return
		}
		performer.Send(sel("performFeedbackPattern:performanceTime:"), int(pattern), nsHapticPerformanceTimeNow)
	})
}

// PerformHaptic triggers an in-process Force Touch trackpad haptic pulse using
// NSHapticFeedbackManager.defaultPerformer with an 18ms debounce so rapid scroll
// frames never flood AppKit/IOKit.
func PerformHaptic(pattern HapticPattern) {
	if !defaultHapticGate.allow(time.Now()) {
		return
	}
	performHapticRaw(pattern)
}

// RatchetHaptic emits velocity-aware scroll/detent haptic feedback:
//   - atEdge == true -> HapticGeneric with an 80ms edge cooldown
//   - |velocityPxPerSec| < 340 -> HapticLevelChange
//   - |velocityPxPerSec| >= 340 -> HapticAlignment
func RatchetHaptic(velocityPxPerSec float64, atEdge bool) {
	pat, ok := defaultHapticGate.ratchet(time.Now(), velocityPxPerSec, atEdge)
	if !ok {
		return
	}
	performHapticRaw(pat)
}
