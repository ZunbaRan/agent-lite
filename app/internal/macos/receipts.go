package macos

import (
	"strings"
	"time"
)

// Delivery states of a background action. They describe what was observed,
// not what was hoped for:
//
//   - verified: the effect was read back from the target's AX tree
//   - unverified: the action was sent, but nothing readable confirms it
//   - suppressed: nothing was sent, because it could not have reached the target
//   - failed: the call errored, or the read-back shows it had no effect
const (
	DeliveryVerified   = "verified"
	DeliveryUnverified = "unverified"
	DeliverySuppressed = "suppressed"
	DeliveryFailed     = "failed"
)

// axText is an AXValue read. ok is false when the element exposes no readable
// string value, which is different from an empty one.
type axText struct {
	s  string
	ok bool
}

// classifySetValue judges ax_set_value from the value before and after.
func classifySetValue(before, after axText, want string) string {
	trim := func(s string) string {
		return strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\r\n")
	}
	switch {
	case !after.ok:
		return DeliveryUnverified
	case trim(after.s) == trim(want):
		return DeliveryVerified
	case before.ok && after.s == before.s:
		return DeliveryFailed
	default:
		// The app took something but reformatted it ("5" became "5.00").
		return DeliveryUnverified
	}
}

// classifyTypedText judges type_text from the focused field's value before and
// after. Text with control characters can submit or move focus, so an
// unchanged field proves nothing there.
func classifyTypedText(before, after axText, typed string) string {
	if !before.ok || !after.ok {
		// Without a baseline, text that was already there can't be told apart.
		return DeliveryUnverified
	}
	if after.s != before.s {
		if strings.Count(after.s, typed) > strings.Count(before.s, typed) {
			return DeliveryVerified
		}
		return DeliveryUnverified // autocorrect, a masked field, a replaced selection
	}
	if strings.ContainsAny(typed, "\r\n\t") || strings.Contains(before.s, typed) {
		return DeliveryUnverified
	}
	return DeliveryFailed
}

// pollDelivery re-reads until classify settles on verified or the time is up:
// apps apply posted events on their own run loop.
func pollDelivery(read func() axText, classify func(after axText) string, sleep func(time.Duration)) string {
	state := DeliveryUnverified
	for _, wait := range []time.Duration{30, 60, 120, 240} {
		sleep(wait * time.Millisecond)
		if state = classify(read()); state == DeliveryVerified {
			break
		}
	}
	return state
}

// focusCheckpoints is when the front app is re-checked after an action. Some
// apps activate themselves a beat after the event that triggered them.
var focusCheckpoints = []time.Duration{250 * time.Millisecond, time.Second}

type focusReport struct {
	Stolen       bool // the target came to the front
	Restored     bool // the user's app is in front again after the last steal
	UserSwitched bool // the user moved on to a third app; hands off
}

// guardFocus watches the front app after a background action and puts the
// user's app back only when the target itself took the front. When a third
// app is in front, the user chose it, and guardFocus stops at once.
func guardFocus(beforePID, targetPID int, front func() int, restore func(pid int) bool, sleep func(time.Duration)) focusReport {
	var rep focusReport
	if beforePID <= 0 || targetPID <= 0 || beforePID == targetPID {
		return rep
	}
	elapsed := time.Duration(0)
	for _, at := range focusCheckpoints {
		sleep(at - elapsed)
		elapsed = at
		switch now := front(); {
		case now <= 0 || now == beforePID:
		case now == targetPID:
			rep.Stolen = true
			rep.Restored = restore(beforePID)
		default:
			rep.UserSwitched = true
			return rep
		}
	}
	return rep
}

// AXMenuItemCmdModifiers bits (HIServices AXAttributeConstants.h). Command is
// implied unless axMenuModNoCommand is set.
const (
	axMenuModShift     = 1 << 0
	axMenuModOption    = 1 << 1
	axMenuModControl   = 1 << 2
	axMenuModNoCommand = 1 << 3
)

// menuShortcut is a menu item's key equivalent as Accessibility reports it.
type menuShortcut struct {
	Char  string // AXMenuItemCmdChar
	VKey  int    // AXMenuItemCmdVirtualKey, 0 when absent
	Glyph int    // AXMenuItemCmdGlyph, 0 when absent
	Mods  int    // AXMenuItemCmdModifiers
}

// menuGlyphKeys maps Menus.h glyphs to virtual key codes.
var menuGlyphKeys = map[int]uint16{
	0x02: 0x30, 0x03: 0x30, // tab
	0x09: 0x31,             // space
	0x0B: 0x24, 0x0C: 0x24, // return
	0x17: 0x33, // delete
	0x1B: 0x35, // escape
	0x64: 0x7B, 0x65: 0x7C, 0x68: 0x7E, 0x6A: 0x7D, // left, right, up, down
}

// menuControlChars maps non-printing key equivalents to virtual key codes.
var menuControlChars = map[string]uint16{
	"\t": 0x30, "\r": 0x24, "\n": 0x24, "\x03": 0x24, "\x1b": 0x35, "\b": 0x33, "\x7f": 0x33,
	"\uf700": 0x7E, "\uf701": 0x7D, "\uf702": 0x7B, "\uf703": 0x7C, // up, down, left, right
}

// shiftedKeys are the US-layout characters shift produces, which menus show
// instead of the base key (Cmd+Shift+= is listed as "+").
var shiftedKeys = map[string]string{
	"+": "=", "_": "-", "{": "[", "}": "]", "|": "\\", ":": ";", "\"": "'",
	"<": ",", ">": ".", "?": "/", "~": "`", "!": "1", "@": "2", "#": "3", "$": "4",
	"%": "5", "^": "6", "&": "7", "*": "8", "(": "9", ")": "0",
}

// matches reports whether the item's shortcut is the chord (code, flags).
func (m menuShortcut) matches(code uint16, flags uint64) bool {
	const chord = cgEventFlagCommand | cgEventFlagShift | cgEventFlagOption | cgEventFlagControl
	want := flags & chord
	var have uint64
	if m.Mods&axMenuModNoCommand == 0 {
		have |= cgEventFlagCommand
	}
	if m.Mods&axMenuModShift != 0 {
		have |= cgEventFlagShift
	}
	if m.Mods&axMenuModOption != 0 {
		have |= cgEventFlagOption
	}
	if m.Mods&axMenuModControl != 0 {
		have |= cgEventFlagControl
	}

	if m.Char != "" {
		if c, ok := menuControlChars[m.Char]; ok {
			return c == code && have == want
		}
		if c, ok := macKeyCodes[strings.ToLower(m.Char)]; ok {
			return c == code && have == want
		}
		if base, ok := shiftedKeys[m.Char]; ok {
			return macKeyCodes[base] == code && have|cgEventFlagShift == want
		}
	}
	if m.VKey > 0 {
		return uint16(m.VKey) == code && have == want
	}
	if c, ok := menuGlyphKeys[m.Glyph]; ok {
		return c == code && have == want
	}
	return false
}
