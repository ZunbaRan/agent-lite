package macos

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"slices"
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
	WindowID    int            `json:"window_id,omitempty"` // CGWindowID, 0 when unknown
	SnapshotID  string         `json:"snapshot_id,omitempty"`
	Elements    []AXElementRef `json:"elements"`
	// Diff is set by InspectDiff only. Elements is empty when Diff.Full is
	// false: the caller already holds the base snapshot.
	Diff *AXDiff `json:"diff,omitempty"`
}

// AXDiff is what changed since an earlier snapshot of the same window at the
// same depth. Refs are stable, so a ref absent from Changed and RemovedRefs
// still names the same element.
type AXDiff struct {
	BaseSnapshotID string         `json:"base_snapshot_id,omitempty"`
	Changed        []AXElementRef `json:"changed,omitempty"` // new or modified
	RemovedRefs    []string       `json:"removed_refs,omitempty"`
	UnchangedCount int            `json:"unchanged_count"`
	// Full means there is no usable base (first inspect, forced, or more than
	// half the tree moved) and Elements holds the whole tree instead.
	Full bool `json:"full"`
}

// DiffByRef compares two element lists keyed by ref. full is true when
// changed plus removed exceed half of the current tree, where resending
// everything is both shorter and clearer; the other results are then zero.
func DiffByRef[T any](prev, cur []T, ref func(T) string, equal func(a, b T) bool) (changed []T, removed []string, unchanged int, full bool) {
	old := make(map[string]T, len(prev))
	for _, e := range prev {
		old[ref(e)] = e
	}
	seen := make(map[string]bool, len(cur))
	for _, e := range cur {
		r := ref(e)
		seen[r] = true
		if o, ok := old[r]; ok && equal(o, e) {
			unchanged++
		} else {
			changed = append(changed, e)
		}
	}
	for _, e := range prev {
		if r := ref(e); !seen[r] {
			removed = append(removed, r)
		}
	}
	if 2*(len(changed)+len(removed)) > len(cur) {
		return nil, nil, 0, true
	}
	return changed, removed, unchanged, false
}

func axElementsEqual(a, b AXElementRef) bool {
	return a.Ref == b.Ref && a.Role == b.Role && a.Title == b.Title && a.Value == b.Value &&
		a.Description == b.Description && a.Enabled == b.Enabled && a.Focused == b.Focused &&
		a.X == b.X && a.Y == b.Y && a.W == b.W && a.H == b.H && slices.Equal(a.Actions, b.Actions)
}

// diffSnapshot turns a full snapshot into a diff against base. A nil base, or
// one the caller did not ask for, yields a full result.
func diffSnapshot(snap AXSnapshot, base []AXElementRef, baseID, wantBaseID string, forceFull bool) AXSnapshot {
	d := &AXDiff{Full: true}
	snap.Diff = d
	if forceFull || baseID == "" || (wantBaseID != "" && wantBaseID != baseID) {
		return snap
	}
	changed, removed, unchanged, full := DiffByRef(base, snap.Elements,
		func(e AXElementRef) string { return e.Ref }, axElementsEqual)
	d.BaseSnapshotID = baseID
	if full {
		return snap
	}
	d.Full = false
	d.Changed, d.RemovedRefs, d.UnchangedCount = changed, removed, unchanged
	snap.Elements = []AXElementRef{}
	return snap
}

// axNode is one element of an AX walk, with what is needed to recognize it in
// a later walk. relX and relY are relative to the window, so moving the window
// does not change identity.
type axNode struct {
	meta       AXElementRef
	handle     uintptr // retained AXUIElementRef
	hash       uintptr // CFHash(handle)
	path       []int   // child indexes from the window root
	relX, relY float64
}

func (n axNode) signature() string {
	return fmt.Sprintf("%s\x00%s\x00%.0f,%.0f,%.0f,%.0f", n.meta.Role, n.meta.Title, n.relX, n.relY, n.meta.W, n.meta.H)
}

// assignStableRefs sets meta.Ref on every node of cur. An element keeps the ref
// it had in prev when the handles are equal, or else when its
// role+title+bounds are unique on both sides (apps that rebuild their AX
// objects). Everything else gets a fresh number from next, which only grows,
// so a retired ref never comes back to mean something else.
func assignStableRefs(prev, cur []axNode, equal func(a, b uintptr) bool, next *int) {
	claimed := make(map[string]bool, len(cur))
	byHash := make(map[uintptr][]int, len(prev))
	for i, p := range prev {
		byHash[p.hash] = append(byHash[p.hash], i)
	}
	for i := range cur {
		cur[i].meta.Ref = ""
		if cur[i].handle == 0 {
			continue
		}
		for _, j := range byHash[cur[i].hash] {
			p := prev[j]
			if p.handle != 0 && !claimed[p.meta.Ref] && equal(p.handle, cur[i].handle) {
				cur[i].meta.Ref = p.meta.Ref
				claimed[p.meta.Ref] = true
				break
			}
		}
	}

	const ambiguous = "\x00"
	oldBySig := map[string]string{} // signature -> ref, or ambiguous
	for _, p := range prev {
		if claimed[p.meta.Ref] {
			continue
		}
		sig := p.signature()
		if have, ok := oldBySig[sig]; ok && have != p.meta.Ref {
			oldBySig[sig] = ambiguous
		} else if !ok {
			oldBySig[sig] = p.meta.Ref
		}
	}
	newCount := map[string]int{}
	for _, c := range cur {
		if c.meta.Ref == "" {
			newCount[c.signature()]++
		}
	}
	for i := range cur {
		if cur[i].meta.Ref != "" {
			continue
		}
		sig := cur[i].signature()
		if ref, ok := oldBySig[sig]; ok && ref != ambiguous && newCount[sig] == 1 && !claimed[ref] {
			cur[i].meta.Ref = ref
			claimed[ref] = true
			continue
		}
		*next++
		cur[i].meta.Ref = fmt.Sprintf("e%d", *next)
	}
}

const (
	toolbarStripMaxH  = 120
	toolbarStripRatio = 4
)

// skipToolbarStrip returns the index of the window to use in place of frames[i].
// A fullscreen Chrome puts its tab strip and toolbar in a window of their own,
// under 120pt tall, in front of the page. When the next real window of the same
// process on layer 0 is at least four times taller and no wider than the strip
// (give or take a scrollbar), that one is meant.
func skipToolbarStrip(frames []Frame, i int) int {
	f := frames[i]
	if f.Layer != 0 || f.H >= toolbarStripMaxH {
		return i
	}
	for j := i + 1; j < len(frames); j++ {
		g := frames[j]
		if g.PID != f.PID || g.Layer != 0 || g.Number <= 0 {
			continue
		}
		if g.H >= toolbarStripRatio*f.H && f.W >= 0.8*g.W {
			return j
		}
		if g.H >= toolbarStripMaxH {
			return i
		}
	}
	return i
}

// decodeWindowPixels converts a 32-bit CGImage buffer to RGBA. It reports false
// for layouts it does not know and for fully transparent images, so the caller
// can fall back to screencapture.
func decodeWindowPixels(data []byte, w, h, bytesPerRow, bitsPerComponent, bitsPerPixel int, bitmapInfo uint32) (*image.RGBA, bool) {
	const (
		alphaMask      = 0x1F
		floatBit       = 1 << 8
		orderMask      = 0x7000
		order32Little  = 0x2000
		order32Big     = 0x4000
		premulLast     = 1
		premulFirst    = 2
		noneSkipLast   = 5
		noneSkipFirst  = 6
		maxWindowBytes = 1 << 30
	)
	if w <= 0 || h <= 0 || bitsPerComponent != 8 || bitsPerPixel != 32 || bytesPerRow < w*4 ||
		bytesPerRow > maxWindowBytes/h || len(data) < bytesPerRow*(h-1)+w*4 || bitmapInfo&floatBit != 0 {
		return nil, false
	}
	alpha := bitmapInfo & alphaMask
	alphaFirst := alpha == premulFirst || alpha == noneSkipFirst
	if !alphaFirst && alpha != premulLast && alpha != noneSkipLast {
		return nil, false
	}
	// Byte offsets of the channels in memory.
	var r, g, b, a int
	if alphaFirst {
		a, r, g, b = 0, 1, 2, 3
	} else {
		r, g, b, a = 0, 1, 2, 3
	}
	switch bitmapInfo & orderMask {
	case 0, order32Big:
	case order32Little:
		r, g, b, a = 3-r, 3-g, 3-b, 3-a
	default:
		return nil, false
	}
	opaque := alpha == noneSkipFirst || alpha == noneSkipLast

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var anyAlpha byte
	for y := 0; y < h; y++ {
		src := data[y*bytesPerRow:][:w*4]
		dst := img.Pix[y*img.Stride:][:w*4]
		for x := 0; x < len(src); x += 4 {
			dst[x], dst[x+1], dst[x+2] = src[x+r], src[x+g], src[x+b]
			if opaque {
				dst[x+3] = 0xFF
			} else {
				dst[x+3] = src[x+a]
			}
			anyAlpha |= dst[x+3]
		}
	}
	return img, anyAlpha != 0
}

func encodePNGFast(img image.Image) ([]byte, error) {
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&out, img); err != nil {
		return nil, fmt.Errorf("macos: encode PNG: %w", err)
	}
	return out.Bytes(), nil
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
	// FocusRestored means the target took the front and the user's app was put
	// back. FocusPreserved stays false then, since the user saw a flicker.
	FocusRestored bool `json:"focus_restored,omitempty"`
	// Delivery is one of DeliveryVerified, DeliveryUnverified,
	// DeliverySuppressed and DeliveryFailed. Note starts with the same word.
	Delivery string `json:"delivery"`
	Note     string `json:"note,omitempty"`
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
	dst := downscaleImage(src, maxWidth)
	out, err := encodePNGFast(dst)
	if err != nil {
		return nil, 0, 0, err
	}
	return out, dst.Bounds().Dx(), dst.Bounds().Dy(), nil
}

// downscaleImage resamples src to maxWidth, keeping its aspect ratio.
func downscaleImage(src image.Image, maxWidth int) *image.RGBA {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	dstW := maxWidth
	dstH := int(math.Round(float64(srcH) * float64(dstW) / float64(srcW)))
	if dstH < 1 {
		dstH = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	return dst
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
