package macos

import (
	"math"
	"os"
	"testing"
)

func TestClampWindowOpacityAndByte(t *testing.T) {
	cases := []struct {
		in   float64
		want float64
		b    byte
	}{
		{0.0, 0.05, 13},
		{-0.5, 0.05, 13},
		{0.35, 0.35, 89},
		{0.88, 0.88, 224},
		{1.0, 1.0, 255},
		{1.8, 1.0, 255},
		{math.NaN(), 1.0, 255},
		{math.Inf(1), 1.0, 255},
	}
	for _, tc := range cases {
		if got := ClampWindowOpacity(tc.in); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("ClampWindowOpacity(%v) = %v, want %v", tc.in, got, tc.want)
		}
		if gotB := OpacityToByte(tc.in); gotB != tc.b {
			t.Errorf("OpacityToByte(%v) = %d, want %d", tc.in, gotB, tc.b)
		}
	}
}

func TestToggleWin32ClickThroughStyle(t *testing.T) {
	base := uintptr(0x00000008) // WS_EX_TOPMOST
	on := ToggleWin32ClickThroughStyle(base, true)
	if on&win32WSExLayered == 0 || on&win32WSExTransparent == 0 || on&base == 0 {
		t.Fatalf("expected WS_EX_LAYERED | WS_EX_TRANSPARENT | base, got 0x%x", on)
	}
	off := ToggleWin32ClickThroughStyle(on, false)
	if off&win32WSExLayered == 0 {
		t.Fatalf("expected WS_EX_LAYERED preserved when disabling click-through, got 0x%x", off)
	}
	if off&win32WSExTransparent != 0 {
		t.Fatalf("expected WS_EX_TRANSPARENT cleared, got 0x%x", off)
	}
	if off&base == 0 {
		t.Fatalf("expected base flags preserved, got 0x%x", off)
	}
	layered := ApplyWin32LayeredStyle(base)
	if layered != base|win32WSExLayered {
		t.Fatalf("ApplyWin32LayeredStyle(0x%x) = 0x%x, want 0x%x", base, layered, base|win32WSExLayered)
	}
}

func TestDesktopMagicZeroHandleAndSelfGuards(t *testing.T) {
	// Zero handles must be safe no-ops on every OS.
	SetWindowClickThrough(0, true)
	SetWindowClickThrough(0, false)
	SetWindowAlpha(0, 0.75)

	// Activating our own PID must always refuse cleanly.
	if ActivateAppByBundleOrPID("", os.Getpid()) {
		t.Fatal("ActivateAppByBundleOrPID must refuse activating our own PID")
	}
	if ActivateAppByBundleOrPID("", 0) {
		t.Fatal("ActivateAppByBundleOrPID with empty bundle and zero PID must return false")
	}

	// Forbidden password managers and security apps must always be blocked.
	for _, blocked := range []string{
		"1Password", "1Password.exe", "com.1password.1password",
		"Keychain Access", "com.apple.keychainaccess",
		"Bitwarden", "Bitwarden.exe", "com.bitwarden.desktop",
		"KeePassXC", "KeePassXC.exe", "org.keepassxc.keepassxc",
		"Dashlane", "LastPass", "Enpass",
	} {
		if !IsForbiddenPasteTarget(blocked) {
			t.Errorf("IsForbiddenPasteTarget(%q) = false, want true", blocked)
		}
		if ActivateAppByBundleOrPID(blocked, 0) {
			t.Errorf("ActivateAppByBundleOrPID(%q, 0) must refuse forbidden target", blocked)
		}
	}
	for _, safe := range []string{"Slack", "com.tinyspeck.slackmacgap", "Notes", "Code.exe"} {
		if IsForbiddenPasteTarget(safe) {
			t.Errorf("IsForbiddenPasteTarget(%q) = true, want false", safe)
		}
	}
}
