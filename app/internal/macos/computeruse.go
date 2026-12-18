package macos

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"strings"

	xdraw "golang.org/x/image/draw"
)

// AXElementRef describes an actionable or labeled Accessibility element within
// an inspected macOS application window.
type AXElementRef struct {
	Ref         string   `json:"ref"`
	Role        string   `json:"role"`
	Title       string   `json:"title,omitempty"`
	Value       string   `json:"value,omitempty"`
	Description string   `json:"description,omitempty"`
	Enabled     bool     `json:"enabled"`
	Focused     bool     `json:"focused,omitempty"`
	X           float64  `json:"x"`
	Y           float64  `json:"y"`
	W           float64  `json:"w"`
	H           float64  `json:"h"`
	Actions     []string `json:"actions,omitempty"`
}

// AXSnapshot captures the Accessibility hierarchy and window geometry of a
// target macOS application without bringing it to the foreground.
type AXSnapshot struct {
	PID         int            `json:"pid"`
	BundleID    string         `json:"bundle_id,omitempty"`
	AppName     string         `json:"app_name,omitempty"`
	WindowTitle string         `json:"window_title,omitempty"`
	WinX        float64        `json:"win_x"`
	WinY        float64        `json:"win_y"`
	WinW        float64        `json:"win_w"`
	WinH        float64        `json:"win_h"`
	Elements    []AXElementRef `json:"elements"`
}

// BackgroundAction specifies a zero-focus-steal interaction against a target
// macOS application via either direct Accessibility actions or PID-targeted CGEvents.
type BackgroundAction struct {
	Kind        string   `json:"kind"` // "ax_press"|"ax_set_value"|"ax_confirm"|"click"|"double_click"|"right_click"|"type_text"|"key_combo"|"scroll"
	Ref         string   `json:"ref,omitempty"`
	X           float64  `json:"x,omitempty"`
	Y           float64  `json:"y,omitempty"`
	CoordSpace  string   `json:"coord_space,omitempty"` // "window"|"screenshot1280"
	ScreenshotW int      `json:"screenshot_w,omitempty"`
	ScreenshotH int      `json:"screenshot_h,omitempty"`
	Text        string   `json:"text,omitempty"`
	Key         string   `json:"key,omitempty"`
	Modifiers   []string `json:"modifiers,omitempty"`
	DeltaX      int32    `json:"delta_x,omitempty"`
	DeltaY      int32    `json:"delta_y,omitempty"`
}

// ActionOutcome reports focus-preservation telemetry for a background action.
type ActionOutcome struct {
	FocusPreserved bool   `json:"focus_preserved"`
	FrontAppBefore string `json:"front_app_before"`
	FrontAppAfter  string `json:"front_app_after"`
	Note           string `json:"note,omitempty"`
}

func downscalePNGMaxWidth(rawPNG []byte, maxWidth int) ([]byte, int, int, error) {
	if len(rawPNG) == 0 {
		return nil, 0, 0, errors.New("macos: empty PNG bytes")
	}
	if maxWidth <= 0 {
		maxWidth = 1280
	}
	src, err := png.Decode(bytes.NewReader(rawPNG))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("macos: decode PNG: %w", err)
	}
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, 0, 0, errors.New("macos: decoded PNG has zero dimensions")
	}
	if srcW <= maxWidth {
		return rawPNG, srcW, srcH, nil
	}

	dstW := maxWidth
	dstH := int(math.Round(float64(srcH) * float64(dstW) / float64(srcW)))
	if dstH < 1 {
		dstH = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)

	var out bytes.Buffer
	if err := png.Encode(&out, dst); err != nil {
		return nil, 0, 0, fmt.Errorf("macos: encode downscaled PNG: %w", err)
	}
	return out.Bytes(), dstW, dstH, nil
}

func resolveActionScreenPoint(act BackgroundAction, winX, winY, winW, winH float64, cachedShotW, cachedShotH int) (float64, float64, error) {
	space := strings.ToLower(strings.TrimSpace(act.CoordSpace))
	switch space {
	case "", "window":
		return winX + act.X, winY + act.Y, nil
	case "screen":
		return act.X, act.Y, nil
	case "screenshot1280":
		if winW <= 0 || winH <= 0 {
			return 0, 0, errors.New("macos: target window bounds unavailable for screenshot1280 mapping")
		}
		shotW, shotH := act.ScreenshotW, act.ScreenshotH
		if shotW <= 0 || shotH <= 0 {
			if cachedShotW > 0 && cachedShotH > 0 {
				shotW, shotH = cachedShotW, cachedShotH
			} else {
				shotW = 1280
				shotH = int(math.Round(winH * float64(shotW) / winW))
				if shotH < 1 {
					shotH = 1
				}
			}
		}
		sx := winX + (act.X/float64(shotW))*winW
		sy := winY + (act.Y/float64(shotH))*winH
		return sx, sy, nil
	default:
		return 0, 0, fmt.Errorf("macos: unknown coord_space %q", act.CoordSpace)
	}
}

const cgEventFlagSecondaryFn uint64 = 1 << 23 // kCGEventFlagMaskSecondaryFn

var macKeyCodes = map[string]uint16{
	"a": 0x00, "s": 0x01, "d": 0x02, "f": 0x03, "h": 0x04, "g": 0x05, "z": 0x06, "x": 0x07,
	"c": 0x08, "v": 0x09, "b": 0x0B, "q": 0x0C, "w": 0x0D, "e": 0x0E, "r": 0x0F, "y": 0x10,
	"t": 0x11, "1": 0x12, "2": 0x13, "3": 0x14, "4": 0x15, "6": 0x16, "5": 0x17, "=": 0x18,
	"9": 0x19, "7": 0x1A, "-": 0x1B, "8": 0x1C, "0": 0x1D, "]": 0x1E, "o": 0x1F, "u": 0x20,
	"[": 0x21, "i": 0x22, "p": 0x23, "l": 0x25, "j": 0x26, "'": 0x27, "k": 0x28, ";": 0x29,
	"\\": 0x2A, ",": 0x2B, "/": 0x2C, "n": 0x2D, "m": 0x2E, ".": 0x2F, "`": 0x32,

	"return": 0x24, "enter": 0x24,
	"tab":   0x30,
	"space": 0x31, " ": 0x31,
	"delete": 0x33, "backspace": 0x33,
	"escape": 0x35, "esc": 0x35,
	"forward_delete": 0x75, "del": 0x75,
	"home":   0x73,
	"end":    0x77,
	"pageup": 0x74, "page_up": 0x74,
	"pagedown": 0x79, "page_down": 0x79,
	"left":  0x7B, "arrowleft": 0x7B,
	"right": 0x7C, "arrowright": 0x7C,
	"down":  0x7D, "arrowdown": 0x7D,
	"up":    0x7E, "arrowup": 0x7E,

	"f1": 0x7A, "f2": 0x78, "f3": 0x63, "f4": 0x76,
	"f5": 0x60, "f6": 0x61, "f7": 0x62, "f8": 0x64,
	"f9": 0x65, "f10": 0x6D, "f11": 0x67, "f12": 0x6F,
}

func parseModifierFlag(mod string) (uint64, bool) {
	switch strings.ToLower(strings.TrimSpace(mod)) {
	case "cmd", "command", "meta", "super", "⌘":
		return cgEventFlagCommand, true
	case "shift", "⇧":
		return cgEventFlagShift, true
	case "opt", "option", "alt", "⌥":
		return cgEventFlagOption, true
	case "ctrl", "control", "⌃":
		return cgEventFlagControl, true
	case "fn":
		return cgEventFlagSecondaryFn, true
	default:
		return 0, false
	}
}

func resolveKeyCombo(key string, modifiers []string) (uint16, uint64, error) {
	var flags uint64
	for _, m := range modifiers {
		if m = strings.TrimSpace(m); m == "" {
			continue
		}
		f, ok := parseModifierFlag(m)
		if !ok {
			return 0, 0, fmt.Errorf("macos: unknown modifier %q", m)
		}
		flags |= f
	}

	rawKey := strings.TrimSpace(key)
	if rawKey == "" {
		return 0, 0, errors.New("macos: empty key in key_combo")
	}

	// Support shorthand chords like "cmd+shift+k" in Key.
	if strings.Contains(rawKey, "+") && rawKey != "+" {
		parts := strings.Split(rawKey, "+")
		for i := 0; i < len(parts)-1; i++ {
			f, ok := parseModifierFlag(parts[i])
			if !ok {
				return 0, 0, fmt.Errorf("macos: unknown modifier %q in key %q", parts[i], key)
			}
			flags |= f
		}
		rawKey = strings.TrimSpace(parts[len(parts)-1])
	}

	code, ok := macKeyCodes[strings.ToLower(rawKey)]
	if !ok {
		return 0, 0, fmt.Errorf("macos: unsupported key %q", key)
	}
	return code, flags, nil
}
