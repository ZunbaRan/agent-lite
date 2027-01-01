package macos

import (
	"math"
	"strings"
)

// FrontAppRecord identifies the currently active external desktop application.
type FrontAppRecord struct {
	Name     string
	BundleID string
	PID      int
}

// IsForbiddenPasteTarget reports whether any identifier (app name, bundle ID,
// or Windows executable name) refers to a password manager, credential store,
// or system security pane that must never be captured or auto-pasted into.
func IsForbiddenPasteTarget(identifiers ...string) bool {
	if IsForbiddenTarget(identifiers...) {
		return true
	}
	for _, id := range identifiers {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.HasSuffix(lower, ".exe") {
			base := strings.TrimSpace(trimmed[:len(trimmed)-4])
			if base != "" && IsForbiddenTarget(base) {
				return true
			}
		}
	}
	return false
}

// Win32 extended window style flags used by SetWindowClickThrough and SetWindowAlpha.
const (
	win32WSExTransparent uintptr = 0x00000020
	win32WSExLayered     uintptr = 0x00080000
	win32LWAAlpha        uintptr = 0x00000002
)

// ClampWindowOpacity clamps a floating overlay/sticker opacity into [0.05, 1.0].
func ClampWindowOpacity(alpha float64) float64 {
	if math.IsNaN(alpha) || math.IsInf(alpha, 0) {
		return 1.0
	}
	if alpha < 0.05 {
		return 0.05
	}
	if alpha > 1.0 {
		return 1.0
	}
	return alpha
}

// OpacityToByte maps normalized opacity [0.05..1.0] to a Win32 layered window alpha byte.
func OpacityToByte(alpha float64) byte {
	v := math.Round(ClampWindowOpacity(alpha) * 255.0)
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}

// ApplyWin32LayeredStyle ensures WS_EX_LAYERED is set on a Win32 extended style bitmask.
func ApplyWin32LayeredStyle(exStyle uintptr) uintptr {
	return exStyle | win32WSExLayered
}

// ToggleWin32ClickThroughStyle updates a Win32 extended style bitmask to enable
// or disable mouse pass-through while preserving WS_EX_LAYERED for translucency.
func ToggleWin32ClickThroughStyle(exStyle uintptr, ignore bool) uintptr {
	exStyle |= win32WSExLayered
	if ignore {
		return exStyle | win32WSExTransparent
	}
	return exStyle &^ win32WSExTransparent
}
