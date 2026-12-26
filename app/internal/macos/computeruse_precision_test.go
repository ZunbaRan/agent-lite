package macos

import (
	"image"
	"image/color"
	"strings"
	"testing"
	"time"
)

func TestForbiddenTargets(t *testing.T) {
	blocked := []string{
		"1Password", "1Password 7", "com.1password.1password", "com.agilebits.onepassword7",
		"Bitwarden", "com.bitwarden.desktop", "Bitwarden Helper (Renderer)",
		"Keychain Access", "keychain access.app", "com.apple.keychainaccess",
		"Passwords", "com.apple.Passwords", " System  Settings ", "System Preferences", "com.apple.systempreferences",
		"SecurityAgent", "com.apple.SecurityAgent", "系统设置", "钥匙串访问",
		"/Applications/1Password.app/Contents/MacOS/1Password",
		"/Applications/Bitwarden.app/Contents/Frameworks/Helper.app/Contents/MacOS/Helper",
		"/System/Library/Frameworks/Security.framework/Versions/A/MachServices/SecurityAgent.bundle/Contents/MacOS/SecurityAgent",
	}
	for _, id := range blocked {
		if !IsForbiddenTarget(id) {
			t.Errorf("%q must be blocked", id)
		}
	}
	for _, id := range []string{"", "Notes", "com.apple.Notes", "Safari", "Password Generator Docs", "4321", "/Applications/Notes.app/Contents/MacOS/Notes", "com.bitwardenish.app"} {
		if IsForbiddenTarget(id) {
			t.Errorf("%q must be allowed", id)
		}
	}
	if !IsForbiddenTarget("Renamed", "com.bitwarden.desktop") {
		t.Error("a blocked bundle ID must win over a harmless name")
	}
}

func node(handle uintptr, title string, y float64) axNode {
	return axNode{
		meta:   AXElementRef{Role: "AXButton", Title: title, W: 50, H: 20},
		handle: handle, hash: handle % 3, relY: y,
	}
}

func refsOf(nodes []axNode) string {
	var out []string
	for _, n := range nodes {
		out = append(out, n.meta.Ref)
	}
	return strings.Join(out, " ")
}

func TestStableRefsSurviveReorderAndRebuild(t *testing.T) {
	equal := func(a, b uintptr) bool { return a == b }
	next := 0
	first := []axNode{node(1, "Save", 0), node(2, "Cancel", 30), node(4, "Row", 60), node(5, "Row", 60)}
	assignStableRefs(nil, first, equal, &next)
	if got := refsOf(first); got != "e1 e2 e3 e4" {
		t.Fatalf("first refs %q", got)
	}

	// Cancel now comes first, Save was rebuilt under a new handle, the two
	// indistinguishable rows were rebuilt too, and one button is new.
	second := []axNode{node(2, "Cancel", 30), node(11, "Save", 0), node(14, "Row", 60), node(15, "Row", 60), node(16, "Help", 90)}
	assignStableRefs(first, second, equal, &next)
	if got := refsOf(second); got != "e2 e1 e5 e6 e7" {
		t.Fatalf("second refs %q: equal handles and unique signatures keep refs, ambiguous ones must not", got)
	}

	// A retired ref never comes back for another element.
	third := []axNode{node(20, "Other", 5)}
	assignStableRefs(second, third, equal, &next)
	if got := refsOf(third); got != "e8" {
		t.Fatalf("third refs %q", got)
	}
}

func TestStableRefsPreferTheNewestSnapshot(t *testing.T) {
	equal := func(a, b uintptr) bool { return a == b }
	next := 9
	a, b := node(1, "Save", 0), node(1, "Save", 0)
	a.meta.Ref, b.meta.Ref = "e3", "e3" // the same element cached at two depths
	cur := []axNode{node(7, "Save", 0)}
	assignStableRefs([]axNode{a, b}, cur, equal, &next)
	if cur[0].meta.Ref != "e3" || next != 9 {
		t.Fatalf("one ref cached twice is not ambiguous, got %q", cur[0].meta.Ref)
	}
}

func elems(refs ...string) []AXElementRef {
	var out []AXElementRef
	for _, r := range refs {
		out = append(out, AXElementRef{Ref: r, Role: "AXButton"})
	}
	return out
}

func TestDiffSnapshot(t *testing.T) {
	base := elems("e1", "e2", "e3", "e4", "e5", "e6")
	cur := elems("e1", "e2", "e3", "e4", "e5", "e7")
	cur[0].Value = "on"
	snap := AXSnapshot{SnapshotID: "s2", Elements: cur}

	got := diffSnapshot(snap, base, "s1", "", false)
	d := got.Diff
	if d == nil || d.Full || d.BaseSnapshotID != "s1" || d.UnchangedCount != 4 || len(got.Elements) != 0 {
		t.Fatalf("diff %+v, %d elements", d, len(got.Elements))
	}
	if len(d.Changed) != 2 || d.Changed[0].Ref != "e1" || d.Changed[1].Ref != "e7" || strings.Join(d.RemovedRefs, " ") != "e6" {
		t.Fatalf("changed %+v removed %v", d.Changed, d.RemovedRefs)
	}

	for name, full := range map[string]AXSnapshot{
		"first inspect": diffSnapshot(snap, nil, "", "", false),
		"forced":        diffSnapshot(snap, base, "s1", "s1", true),
		"other base":    diffSnapshot(snap, base, "s1", "s0", false),
		"mostly new":    diffSnapshot(snap, elems("x1", "x2", "e5"), "s1", "s1", false),
	} {
		if full.Diff == nil || !full.Diff.Full || len(full.Elements) != 6 || len(full.Diff.Changed) != 0 {
			t.Errorf("%s: want a full snapshot, got %+v", name, full.Diff)
		}
	}
	if same := diffSnapshot(AXSnapshot{}, nil, "s1", "", false); same.Diff.Full {
		t.Error("an empty window that stays empty is an empty diff")
	}
}

func TestClassifyDelivery(t *testing.T) {
	val := func(s string) axText { return axText{s: s, ok: true} }
	none := axText{}
	typed := []struct {
		before, after axText
		text, want    string
	}{
		{val("Hi "), val("Hi there"), "there", DeliveryVerified},
		{val("aa"), val("aaa"), "a", DeliveryVerified},
		{val(""), val(""), "hello", DeliveryFailed},
		{val(""), val(""), "send\n", DeliveryUnverified}, // the field may have been submitted
		{val("x"), val("x"), "x", DeliveryUnverified},    // a selection replaced by itself
		{val("teh"), val("the"), "h", DeliveryUnverified},
		{none, val("hello"), "hello", DeliveryUnverified},
		{val(""), none, "hello", DeliveryUnverified},
	}
	for _, c := range typed {
		if got := classifyTypedText(c.before, c.after, c.text); got != c.want {
			t.Errorf("typed %q: %+v -> %+v = %s, want %s", c.text, c.before, c.after, got, c.want)
		}
	}
	set := []struct {
		before, after axText
		text, want    string
	}{
		{val("a"), val("b"), "b", DeliveryVerified},
		{val("b"), val("b"), "b", DeliveryVerified},
		{val("a"), val("line\n"), "line", DeliveryVerified},
		{val("a"), val("a"), "b", DeliveryFailed},
		{val("a"), val("5.00"), "5", DeliveryUnverified},
		{none, none, "b", DeliveryUnverified},
	}
	for _, c := range set {
		if got := classifySetValue(c.before, c.after, c.text); got != c.want {
			t.Errorf("set %q: %+v -> %+v = %s, want %s", c.text, c.before, c.after, got, c.want)
		}
	}
}

func TestPollDeliveryWaitsForSlowApps(t *testing.T) {
	reads := 0
	state := pollDelivery(func() axText {
		reads++
		if reads < 3 {
			return axText{ok: true}
		}
		return axText{s: "hello", ok: true}
	}, func(after axText) string { return classifyTypedText(axText{ok: true}, after, "hello") }, func(time.Duration) {})
	if state != DeliveryVerified || reads != 3 {
		t.Fatalf("state %s after %d reads", state, reads)
	}
}

func TestGuardFocus(t *testing.T) {
	const user, target, third = 10, 20, 30
	cases := []struct {
		name     string
		before   int
		fronts   []int // the front app at each checkpoint
		restores int
		want     focusReport
	}{
		{"nothing happens", user, []int{user, user}, 0, focusReport{}},
		{"early steal", user, []int{target, user}, 1, focusReport{Stolen: true, Restored: true}},
		{"late steal", user, []int{user, target}, 1, focusReport{Stolen: true, Restored: true}},
		{"user moved on", user, []int{third, target}, 0, focusReport{UserSwitched: true}},
		{"target was already in front", target, nil, 0, focusReport{}},
		{"front app unknown", 0, nil, 0, focusReport{}},
	}
	for _, c := range cases {
		restores, checks := 0, 0
		var slept time.Duration
		got := guardFocus(c.before, target,
			func() int { checks++; return c.fronts[checks-1] },
			func(pid int) bool {
				if pid != c.before {
					t.Errorf("%s: restored %d", c.name, pid)
				}
				restores++
				return true
			},
			func(d time.Duration) { slept += d })
		if got != c.want || restores != c.restores || slept > time.Second {
			t.Errorf("%s: %+v, %d restores, slept %s", c.name, got, restores, slept)
		}
	}
}

func TestMenuShortcutMatches(t *testing.T) {
	const cmd, shift, opt, ctrl = cgEventFlagCommand, cgEventFlagShift, cgEventFlagOption, cgEventFlagControl
	cases := []struct {
		item  menuShortcut
		key   string
		flags uint64
		want  bool
	}{
		{menuShortcut{Char: "S"}, "s", cmd, true},
		{menuShortcut{Char: "S"}, "s", cmd | shift, false},
		{menuShortcut{Char: "S", Mods: axMenuModShift}, "s", cmd | shift, true},
		{menuShortcut{Char: "F", Mods: axMenuModControl}, "f", cmd | ctrl, true},
		{menuShortcut{Char: "F", Mods: axMenuModControl | axMenuModNoCommand}, "f", ctrl, true},
		{menuShortcut{Char: "+"}, "=", cmd | shift, true},
		{menuShortcut{Char: "\r"}, "return", cmd, true},
		{menuShortcut{Glyph: 0x64, Mods: axMenuModOption}, "left", cmd | opt, true},
		{menuShortcut{VKey: 0x7E}, "up", cmd, true},
		{menuShortcut{}, "a", cmd, false}, // no shortcut; "a" is key code 0
	}
	for _, c := range cases {
		if got := c.item.matches(macKeyCodes[c.key], c.flags); got != c.want {
			t.Errorf("%+v vs %s/%#x = %v", c.item, c.key, c.flags, got)
		}
	}
}

func TestSkipToolbarStrip(t *testing.T) {
	strip := Frame{Number: 1, PID: 5, W: 1512, H: 88}
	page := Frame{Number: 2, PID: 5, W: 1512, H: 894}
	pick := func(frames ...Frame) int { return frames[skipToolbarStrip(frames, 0)].Number }

	if got := pick(strip, page); got != 2 {
		t.Errorf("fullscreen strip kept, got window %d", got)
	}
	if got := pick(strip, Frame{Number: 8, PID: 9, W: 1512, H: 900}, Frame{Number: 3, PID: 5, W: 1512, H: 40}, page); got != 2 {
		t.Errorf("other processes and a second strip must be passed over, got %d", got)
	}
	for name, behind := range map[string]Frame{
		"another process": {Number: 2, PID: 6, W: 1512, H: 894},
		"another layer":   {Number: 2, PID: 5, Layer: 3, W: 1512, H: 894},
		"under 4x":        {Number: 2, PID: 5, W: 1512, H: 300},
		"much wider":      {Number: 2, PID: 5, W: 3000, H: 894}, // a small dialog over its app
	} {
		if got := pick(strip, behind); got != 1 {
			t.Errorf("%s: strip skipped", name)
		}
	}
	if got := pick(Frame{Number: 1, PID: 5, W: 1512, H: 120}, page); got != 1 {
		t.Error("a 120pt window is not a strip")
	}
}

func TestDecodeWindowPixels(t *testing.T) {
	const (
		bgra    = 0x2000 | 2 // little-endian, premultiplied first: what the window server returns
		rgba    = 0x4000 | 1
		bgrx    = 0x2000 | 6
		orange  = "\x10\x80\xF0"
		padding = "\x00\x00\x00\x00"
	)
	want := color.RGBA{R: 0xF0, G: 0x80, B: 0x10, A: 0xFF}
	check := func(name string, img *image.RGBA, ok bool) {
		t.Helper()
		if !ok || img.Bounds().Dx() != 1 || img.Bounds().Dy() != 2 || img.RGBAAt(0, 1) != want {
			t.Errorf("%s: ok=%v img=%+v", name, ok, img)
		}
	}
	// One pixel wide, two rows, with row padding that the last row lacks.
	img, ok := decodeWindowPixels([]byte(orange+"\xFF"+padding+orange+"\xFF"), 1, 2, 8, 8, 32, bgra)
	check("bgra", img, ok)
	img, ok = decodeWindowPixels([]byte(orange+"\x00"+orange+"\x00"), 1, 2, 4, 8, 32, bgrx)
	check("bgrx", img, ok)
	img, ok = decodeWindowPixels([]byte("\xF0\x80\x10\xFF\xF0\x80\x10\xFF"), 1, 2, 4, 8, 32, rgba)
	check("rgba", img, ok)

	pix := make([]byte, 64)
	for name, call := range map[string]func() (*image.RGBA, bool){
		"transparent":  func() (*image.RGBA, bool) { return decodeWindowPixels(pix, 2, 2, 8, 8, 32, bgra) },
		"short buffer": func() (*image.RGBA, bool) { return decodeWindowPixels(pix, 4, 8, 16, 8, 32, bgrx) },
		"16-bit":       func() (*image.RGBA, bool) { return decodeWindowPixels(pix, 2, 2, 16, 16, 64, rgba) },
		"empty":        func() (*image.RGBA, bool) { return decodeWindowPixels(nil, 0, 0, 0, 8, 32, bgra) },
	} {
		if _, ok := call(); ok {
			t.Errorf("%s: must fall back to screencapture", name)
		}
	}
}
