//go:build darwin

package macos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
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

var pngMagic = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

var systemWindowOwners = map[string]bool{
	"window server":       true,
	"control center":      true,
	"notification center": true,
	"dock":                true,
	"systemuiserver":      true,
	"spotlight":           true,
	"loginwindow":         true,
}

// CaptureForegroundAppShot finds the frontmost visible normal window (layer == 0)
// excluding excludeAppName and this process, captures a PNG screenshot of that
// window, and collects an Accessibility/AppleScript text summary when permitted.
// Missing Accessibility permission never causes an error: PNG + AppName +
// WindowTitle are returned gracefully.
func CaptureForegroundAppShot(excludeAppName string) (AppShot, error) {
	frames := WindowBounds()
	target, ok := selectForegroundWindow(frames, excludeAppName, os.Getpid())
	if !ok {
		return AppShot{}, ErrNoForegroundWindow
	}

	shot := AppShot{
		AppName:     strings.TrimSpace(target.Owner),
		WindowTitle: strings.TrimSpace(target.Name),
		WindowID:    target.Number,
		CapturedAt:  time.Now(),
	}

	// Enrich browser window title / URL if the target is a known browser.
	browserPage := ActiveBrowserPage([]string{shot.AppName})
	if shot.WindowTitle == "" && browserPage.Title != "" {
		shot.WindowTitle = browserPage.Title
	}

	// Best-effort Accessibility / AppleScript text summary (never fatal).
	axText := ""
	if AccessibilityGranted() {
		axText = captureAXTextViaAppleScript(target.PID, shot.AppName)
	}
	shot.AXSummary = buildAXSummary(shot.AppName, shot.WindowTitle, browserPage.URL, axText)

	// Window pixels in memory, or screencapture when that is unavailable.
	if !ScreenRecordingGranted() {
		return shot, os.ErrPermission
	}
	pngBytes, err := captureWindowPNG(target.Number)
	if err != nil {
		return shot, err
	}
	shot.ImagePNG = pngBytes
	return shot, nil
}

// selectForegroundWindow picks the frontmost normal-layer visible window that
// is not excluded by name, not owned by selfPID, and not macOS system chrome.
func selectForegroundWindow(frames []Frame, excludeAppName string, selfPID int) (Frame, bool) {
	excl := strings.ToLower(strings.TrimSpace(excludeAppName))
	for i, f := range frames {
		if f.Layer != 0 || f.Number <= 0 {
			continue
		}
		if f.W < 80 || f.H < 60 {
			continue
		}
		if selfPID > 0 && f.PID == selfPID {
			continue
		}
		owner := strings.TrimSpace(f.Owner)
		if owner == "" {
			continue
		}
		lowOwner := strings.ToLower(owner)
		if systemWindowOwners[lowOwner] {
			continue
		}
		if excl != "" && (lowOwner == excl || strings.Contains(lowOwner, excl)) {
			continue
		}
		return frames[skipToolbarStrip(frames, i)], true
	}
	return Frame{}, false
}

var (
	captureCGOnce sync.Once

	cgWindowListCreateImage func(screenBounds cgRect, listOption uint32, windowID uint32, imageOption uint32) uintptr
	cgImageGetWidth         func(image uintptr) uintptr
	cgImageGetHeight        func(image uintptr) uintptr
	cgImageGetBytesPerRow   func(image uintptr) uintptr
	cgImageGetBitsPerComp   func(image uintptr) uintptr
	cgImageGetBitsPerPixel  func(image uintptr) uintptr
	cgImageGetBitmapInfo    func(image uintptr) uint32
	cgImageGetDataProvider  func(image uintptr) uintptr
	cgDataProviderCopyData  func(provider uintptr) uintptr
	cfDataGetBytePtr        func(data uintptr) unsafe.Pointer
	cfDataGetLength         func(data uintptr) int
)

func loadCaptureCG() bool {
	load()
	captureCGOnce.Do(func() {
		if cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_GLOBAL); err == nil {
			// Obsoleted in the macOS 15 SDK but still exported at run time.
			regOpt(&cgWindowListCreateImage, cg, "CGWindowListCreateImage")
			regOpt(&cgImageGetWidth, cg, "CGImageGetWidth")
			regOpt(&cgImageGetHeight, cg, "CGImageGetHeight")
			regOpt(&cgImageGetBytesPerRow, cg, "CGImageGetBytesPerRow")
			regOpt(&cgImageGetBitsPerComp, cg, "CGImageGetBitsPerComponent")
			regOpt(&cgImageGetBitsPerPixel, cg, "CGImageGetBitsPerPixel")
			regOpt(&cgImageGetBitmapInfo, cg, "CGImageGetBitmapInfo")
			regOpt(&cgImageGetDataProvider, cg, "CGImageGetDataProvider")
			regOpt(&cgDataProviderCopyData, cg, "CGDataProviderCopyData")
		}
		if cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL); err == nil {
			regOpt(&cfDataGetBytePtr, cf, "CFDataGetBytePtr")
			regOpt(&cfDataGetLength, cf, "CFDataGetLength")
		}
	})
	return cgWindowListCreateImage != nil && cgImageGetWidth != nil && cgImageGetHeight != nil &&
		cgImageGetBytesPerRow != nil && cgImageGetBitsPerComp != nil && cgImageGetBitsPerPixel != nil &&
		cgImageGetBitmapInfo != nil && cgImageGetDataProvider != nil && cgDataProviderCopyData != nil &&
		cfDataGetBytePtr != nil && cfDataGetLength != nil
}

// captureWindowPixels reads one window's pixels straight from the window
// server, without its shadow and without touching the disk. It reports false
// when the call is unavailable or returns nothing usable.
func captureWindowPixels(windowID int) (img *image.RGBA, ok bool) {
	if windowID <= 0 || !loadCaptureCG() {
		return nil, false
	}
	const (
		includingWindow     = 1 << 3 // kCGWindowListOptionIncludingWindow
		boundsIgnoreFraming = 1 << 0 // kCGWindowImageBoundsIgnoreFraming
	)
	pool(func() {
		// CGRectNull asks for exactly the window's own bounds.
		null := cgRect{X: math.Inf(1), Y: math.Inf(1)}
		cgImg := cgWindowListCreateImage(null, includingWindow, uint32(windowID), boundsIgnoreFraming)
		if cgImg == 0 {
			return
		}
		defer cfRelease(cgImg)
		data := cgDataProviderCopyData(cgImageGetDataProvider(cgImg)) // the provider is borrowed, the data is ours
		if data == 0 {
			return
		}
		defer cfRelease(data)
		ptr, n := cfDataGetBytePtr(data), cfDataGetLength(data)
		if ptr == nil || n <= 0 {
			return
		}
		img, ok = decodeWindowPixels(unsafe.Slice((*byte)(ptr), n),
			int(cgImageGetWidth(cgImg)), int(cgImageGetHeight(cgImg)), int(cgImageGetBytesPerRow(cgImg)),
			int(cgImageGetBitsPerComp(cgImg)), int(cgImageGetBitsPerPixel(cgImg)), cgImageGetBitmapInfo(cgImg))
	})
	return img, ok
}

// captureWindowPNG returns a window as PNG at its native resolution.
func captureWindowPNG(windowID int) ([]byte, error) {
	if img, ok := captureWindowPixels(windowID); ok {
		if data, err := encodePNGFast(img); err == nil {
			return data, nil
		}
	}
	return captureWindowPNGWithTool(windowID)
}

// captureWindowPNGWithTool is the fallback: screencapture and a temp file.
func captureWindowPNGWithTool(windowID int) ([]byte, error) {
	if windowID <= 0 {
		return nil, fmt.Errorf("macos: invalid window id %d", windowID)
	}
	tmpFile, err := os.CreateTemp("", "agentlite-appshot-*.png")
	if err != nil {
		return nil, fmt.Errorf("macos: create temp screenshot file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "screencapture", "-x", "-o", "-t", "png", "-l", strconv.Itoa(windowID), tmpPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("macos: screencapture window %d failed: %w (%s)", windowID, err, strings.TrimSpace(string(out)))
	}

	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("macos: read captured png: %w", err)
	}
	if len(data) < 8 || !bytes.Equal(data[:8], pngMagic) {
		return nil, errors.New("macos: captured file is not a valid PNG")
	}
	return data, nil
}

// captureAXTextViaAppleScript attempts to extract the front window title and a
// bounded excerpt of visible static text / text areas from the target process
// using System Events. Returns empty string on timeout or failure.
func captureAXTextViaAppleScript(pid int, appName string) string {
	if pid <= 0 && strings.TrimSpace(appName) == "" {
		return ""
	}
	var targetExpr string
	if pid > 0 {
		targetExpr = fmt.Sprintf("first application process whose unix id is %d", pid)
	} else {
		escaped := strings.ReplaceAll(appName, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		targetExpr = fmt.Sprintf(`first application process whose name is "%s"`, escaped)
	}

	script := fmt.Sprintf(`
tell application "System Events"
	try
		set proc to (%s)
		if (count of windows of proc) is 0 then return ""
		set w to front window of proc
		set outLines to {}
		try
			set wTitle to name of w
			if wTitle is not "" then set end of outLines to wTitle
		end try
		try
			set texts to value of static texts of w
			repeat with t in texts
				if t is not missing value then
					set s to t as text
					if s is not "" then set end of outLines to s
				end if
				if (count of outLines) >= 24 then exit repeat
			end repeat
		end try
		set AppleScript's text item delimiters to linefeed
		return outLines as text
	on error
		return ""
	end try
end tell`, targetExpr)

	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "osascript", "-e", script).Output()
	if err != nil {
		return ""
	}
	return cleanAXExcerpt(string(out), 1000)
}

func buildAXSummary(appName, windowTitle, browserURL, axExcerpt string) string {
	var lines []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		lines = append(lines, s)
	}
	if appName != "" && windowTitle != "" {
		add(appName + ": " + windowTitle)
	} else if appName != "" {
		add(appName)
	} else if windowTitle != "" {
		add(windowTitle)
	}
	if browserURL != "" {
		add("URL: " + browserURL)
	}
	for _, rawLine := range strings.Split(axExcerpt, "\n") {
		if strings.TrimSpace(rawLine) == strings.TrimSpace(windowTitle) {
			continue
		}
		add(rawLine)
	}
	return cleanAXExcerpt(strings.Join(lines, "\n"), 1200)
}

func cleanAXExcerpt(raw string, maxRunes int) string {
	var cleaned []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		cleaned = append(cleaned, line)
	}
	joined := strings.Join(cleaned, "\n")
	if maxRunes > 0 {
		r := []rune(joined)
		if len(r) > maxRunes {
			return string(r[:maxRunes]) + "…"
		}
	}
	return joined
}
