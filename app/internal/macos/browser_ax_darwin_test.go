//go:build darwin

package macos

import "testing"

func TestCanonicalBrowserNameCoversAllSupportedBrowsers(t *testing.T) {
	cases := []struct {
		bundle string
		name   string
		want   string
	}{
		{"com.google.Chrome", "", "Google Chrome"},
		{"", "Google Chrome", "Google Chrome"},
		{"com.apple.Safari", "Safari", "Safari"},
		{"company.thebrowser.Browser", "Arc", "Arc"},
		{"com.brave.Browser", "Brave Browser", "Brave Browser"},
		{"com.microsoft.edgemac", "Microsoft Edge", "Microsoft Edge"},
		{"com.vivaldi.Vivaldi", "Vivaldi", "Vivaldi"},
		{"com.operasoftware.Opera", "Opera", "Opera"},
		{"org.mozilla.firefox", "Firefox", "Firefox"},
		{"app.zen-browser.zen", "Zen", "Zen"},
		{"", "Kaze", "Kaze"},
		{"company.thebrowser.dia", "Dia", "Dia"},
		{"com.kagi.kagimacOS", "Orion", "Orion"},
	}
	for _, tc := range cases {
		got, ok := canonicalBrowserName(tc.bundle, tc.name)
		if !ok || got != tc.want {
			t.Fatalf("canonicalBrowserName(%q, %q) = (%q, %v), want (%q, true)",
				tc.bundle, tc.name, got, ok, tc.want)
		}
	}
	if got, ok := canonicalBrowserName("com.apple.Terminal", "Terminal"); ok {
		t.Fatalf("Terminal should not be matched as a browser, got %q", got)
	}
}

func TestChooseBetterWebAreaLargestAndLaterSiblingTieBreak(t *testing.T) {
	var best *webAreaCandidate

	small := webAreaCandidate{title: "Sidebar", url: "https://example.com/side", area: 300 * 800, order: 1}
	if !chooseBetterWebArea(best, small) {
		t.Fatalf("expected initial positive-area candidate to win")
	}
	best = &small

	main1 := webAreaCandidate{title: "Tab 1", url: "https://example.com/1", area: 1200 * 800, order: 2}
	if !chooseBetterWebArea(best, main1) {
		t.Fatalf("expected larger AXWebArea to replace smaller one")
	}
	best = &main1

	// Equal-area later sibling must win tie-break.
	main2 := webAreaCandidate{title: "Tab 2", url: "https://example.com/2", area: 1200 * 800, order: 5}
	if !chooseBetterWebArea(best, main2) {
		t.Fatalf("expected equal-area later sibling to win tie-break")
	}
	best = &main2

	// Smaller subsequent element (e.g. embedded iframe) must NOT replace main area.
	iframe := webAreaCandidate{title: "Embed", url: "https://embed.example.com", area: 400 * 250, order: 9}
	if chooseBetterWebArea(best, iframe) {
		t.Fatalf("smaller iframe AXWebArea must not replace larger top-level AXWebArea")
	}
}

func TestAXCoreFoundationBindingsAndActiveBrowserPageSafe(t *testing.T) {
	if !axReady() {
		t.Fatalf("expected ApplicationServices & CoreFoundation AX purego bindings to load on darwin")
	}
	if kCFBooleanTrueRef == 0 || cfGetTypeID(kCFBooleanTrueRef) != cfBooleanGetTypeID() || !cfBooleanGetValue(kCFBooleanTrueRef) {
		t.Fatalf("expected kCFBooleanTrueRef to be a true CFBooleanRef singleton")
	}
	pool(func() {
		cf := newCFString("https://agentlite.dev/docs?token=secret")
		if cf == 0 {
			t.Fatalf("expected CFStringCreateWithCString to return non-zero ref")
		}
		defer cfRelease(cf)
		if got := cfRefToString(cf); got != "https://agentlite.dev/docs?token=secret" {
			t.Fatalf("cfRefToString roundtrip mismatch: got %q", got)
		}
	})
	// Calling ActiveBrowserPage with a non-running browser must never launch it or panic.
	_ = ActiveBrowserPage([]string{"NonExistentBrowserXYZ"})
}
