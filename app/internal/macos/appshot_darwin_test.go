//go:build darwin

package macos

import (
	"strings"
	"testing"
)

func TestSelectForegroundWindowFiltersCorrectly(t *testing.T) {
	frames := []Frame{
		{Number: 1, PID: 10, Layer: 25, W: 1440, H: 24, Owner: "Window Server", Name: "Menubar"},
		{Number: 2, PID: 20, Layer: 0, W: 30, H: 30, Owner: "TinyHelper", Name: "Status"},
		{Number: 3, PID: 999, Layer: 0, W: 800, H: 600, Owner: "Agent Lite", Name: "Main"},
		{Number: 4, PID: 30, Layer: 0, W: 1000, H: 700, Owner: "Control Center", Name: "Overlay"},
		{Number: 5, PID: 40, Layer: 3, W: 900, H: 600, Owner: "Safari", Name: "Floating"},
		{Number: 6, PID: 50, Layer: 0, W: 1200, H: 800, Owner: "Google Chrome", Name: "GitHub - PR #42"},
		{Number: 7, PID: 60, Layer: 0, W: 900, H: 600, Owner: "Terminal", Name: "zsh"},
	}

	got, ok := selectForegroundWindow(frames, "Agent Lite", 999)
	if !ok {
		t.Fatalf("expected to select a foreground window")
	}
	if got.Number != 6 || got.Owner != "Google Chrome" {
		t.Fatalf("selected wrong window: got %+v, want #6 Google Chrome", got)
	}

	// Exclude Google Chrome too -> should fall through to Terminal (#7).
	got2, ok := selectForegroundWindow(frames, "chrome", 999)
	if !ok {
		t.Fatalf("expected fallback window")
	}
	if got2.Number != 7 || got2.Owner != "Terminal" {
		t.Fatalf("selected wrong fallback window: got %+v, want #7 Terminal", got2)
	}

	// Empty list returns ok=false.
	if _, ok := selectForegroundWindow(nil, "Agent Lite", 999); ok {
		t.Fatalf("expected ok=false for empty frame list")
	}
}

func TestBuildAXSummaryAndTruncation(t *testing.T) {
	s := buildAXSummary("Safari", "Docs", "https://example.com/docs", "Docs\n  Line   one  \nLine one\nLine two")
	if !strings.Contains(s, "Safari: Docs") {
		t.Fatalf("missing app/title header: %q", s)
	}
	if !strings.Contains(s, "URL: https://example.com/docs") {
		t.Fatalf("missing URL: %q", s)
	}
	if strings.Count(s, "Line one") != 1 {
		t.Fatalf("expected duplicate lines to be deduplicated: %q", s)
	}
	if !strings.Contains(s, "Line two") {
		t.Fatalf("missing second AX line: %q", s)
	}

	long := strings.Repeat("a", 50)
	trunc := cleanAXExcerpt(long, 10)
	if len([]rune(trunc)) != 11 || !strings.HasSuffix(trunc, "…") {
		t.Fatalf("unexpected truncation: %q", trunc)
	}
}
