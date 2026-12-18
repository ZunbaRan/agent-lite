//go:build !darwin

package macos

import (
	"math"
	"sync"
	"time"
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

func PerformHaptic(pattern HapticPattern)                  {}
func RatchetHaptic(velocityPxPerSec float64, atEdge bool) {}
