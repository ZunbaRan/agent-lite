package macos

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAppShotHelpers(t *testing.T) {
	validPNG := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("fake-ihdr")...)
	shot := AppShot{
		AppName:     "Xcode",
		WindowTitle: "AgentLite.xcodeproj",
		WindowID:    42,
		ImagePNG:    validPNG,
		AXSummary:   "Build Succeeded",
		CapturedAt:  time.Now(),
	}

	if !shot.HasImage() {
		t.Fatalf("expected HasImage() == true for valid PNG header")
	}

	emptyShot := AppShot{AppName: "Terminal", ImagePNG: []byte("not-a-png")}
	if emptyShot.HasImage() {
		t.Fatalf("expected HasImage() == false for non-PNG payload")
	}

	summary := shot.Summary()
	if !strings.Contains(summary, "Xcode — AgentLite.xcodeproj") {
		t.Fatalf("Summary missing header: %q", summary)
	}
	if !strings.Contains(summary, "Build Succeeded") {
		t.Fatalf("Summary missing AXSummary: %q", summary)
	}

	noAX := AppShot{AppName: "Finder", WindowTitle: "Downloads"}
	if got := noAX.Summary(); got != "Finder — Downloads" {
		t.Fatalf("unexpected Summary without AX: got %q", got)
	}
}

func TestCaptureForegroundAppShotGracefulFallback(t *testing.T) {
	shot, err := CaptureForegroundAppShot("Agent Lite")
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		if err == nil {
			t.Fatalf("expected error on an unsupported platform")
		}
		return
	}

	// On darwin and windows, CaptureForegroundAppShot must never panic and must either:
	// - succeed with valid PNG + AppName + WindowID,
	// - return os.ErrPermission when Screen Recording is not granted (with metadata populated), or
	// - return ErrNoForegroundWindow in a completely headless session.
	if err == nil {
		if shot.AppName == "" || shot.WindowID <= 0 {
			t.Fatalf("expected populated AppName and WindowID on success, got %+v", shot)
		}
		if !shot.HasImage() {
			t.Fatalf("expected valid PNG bytes on success, len=%d", len(shot.ImagePNG))
		}
		if shot.CapturedAt.IsZero() {
			t.Fatalf("expected non-zero CapturedAt")
		}
		return
	}
	if errors.Is(err, os.ErrPermission) {
		if shot.AppName == "" || shot.WindowID <= 0 || shot.CapturedAt.IsZero() {
			t.Fatalf("expected metadata to remain populated on permission fallback, got %+v", shot)
		}
		return
	}
	if errors.Is(err, ErrNoForegroundWindow) {
		return
	}
	// In sandboxed or CI environments screencapture itself can fail even if preflight passed;
	// verify metadata is still cleanly returned.
	if shot.WindowID <= 0 {
		t.Fatalf("unexpected error without window metadata: %v", err)
	}
}
