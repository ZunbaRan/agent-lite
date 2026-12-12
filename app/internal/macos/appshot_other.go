//go:build !darwin

package macos

import (
	"bytes"
	"errors"
	"strings"
	"time"
)

// ErrNoForegroundWindow is returned when no eligible visible foreground window is found.
var ErrNoForegroundWindow = errors.New("macos: no eligible foreground window found")

// AppShot holds a point-in-time visual and contextual snapshot of the
// frontmost non-excluded macOS application window.
type AppShot struct {
	AppName     string
	WindowTitle string
	WindowID    int
	ImagePNG    []byte
	AXSummary   string
	CapturedAt  time.Time
}

var pngMagic = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// HasImage reports whether ImagePNG contains a valid PNG payload.
func (a AppShot) HasImage() bool {
	return len(a.ImagePNG) >= 8 && bytes.Equal(a.ImagePNG[:8], pngMagic)
}

// Summary returns a concise human-readable description combining AppName,
// WindowTitle, and AXSummary (if available).
func (a AppShot) Summary() string {
	var parts []string
	if strings.TrimSpace(a.AppName) != "" {
		parts = append(parts, strings.TrimSpace(a.AppName))
	}
	if strings.TrimSpace(a.WindowTitle) != "" {
		parts = append(parts, strings.TrimSpace(a.WindowTitle))
	}
	header := strings.Join(parts, " — ")
	ax := strings.TrimSpace(a.AXSummary)
	if ax == "" || ax == header {
		return header
	}
	if header == "" {
		return ax
	}
	return header + "\n" + ax
}

// CaptureForegroundAppShot is only supported on darwin.
func CaptureForegroundAppShot(excludeAppName string) (AppShot, error) {
	return AppShot{}, errors.New("macos: AppShot capture is only supported on darwin")
}
