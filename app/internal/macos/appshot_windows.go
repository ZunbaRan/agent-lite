//go:build windows

package macos

import (
	"fmt"
	"image"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// shellWindowClasses are the desktop and the taskbar.
var shellWindowClasses = map[string]bool{
	"Progman":                true,
	"WorkerW":                true,
	"Shell_TrayWnd":          true,
	"Shell_SecondaryTrayWnd": true,
}

// CaptureForegroundAppShot captures the foreground window, or, when that is
// this app's own or excludeAppName's, the frontmost one behind it that is not.
func CaptureForegroundAppShot(excludeAppName string) (AppShot, error) {
	front := windows.GetForegroundWindow()
	hwnd, app := front, ""
	if app = appShotTarget(front, excludeAppName); app == "" {
		for hwnd = topWindow(); hwnd != 0; hwnd = nextWindow(hwnd) {
			if app = appShotTarget(hwnd, excludeAppName); app != "" {
				break
			}
		}
	}
	if app == "" {
		return AppShot{}, ErrNoForegroundWindow
	}

	shot := AppShot{
		AppName:     app,
		WindowTitle: windowTitle(hwnd),
		WindowID:    int(hwnd),
		CapturedAt:  time.Now(),
	}
	shot.AXSummary = app
	if shot.WindowTitle != "" {
		shot.AXSummary = app + ": " + shot.WindowTitle
	}

	img, err := captureWindow(hwnd, hwnd == front)
	if err != nil {
		return shot, err
	}
	shot.ImagePNG, err = encodePNGFast(img)
	return shot, err
}

// appShotTarget returns the app of a window worth a picture, or "".
func appShotTarget(hwnd windows.HWND, exclude string) string {
	if hwnd == 0 || !windows.IsWindowVisible(hwnd) || isCloaked(hwnd) {
		return ""
	}
	if r, _, _ := procIsIconic.Call(uintptr(hwnd)); r != 0 {
		return ""
	}
	if b := windowRect(hwnd); b.Dx() < 80 || b.Dy() < 60 {
		return ""
	}
	pid := windowPID(hwnd)
	if pid == uint32(os.Getpid()) || shellWindowClasses[windowClass(hwnd)] {
		return ""
	}
	name := processName(pid)
	if name == "" {
		name = windowTitle(hwnd) // an elevated app's process cannot be asked
	}
	exclude = strings.ToLower(strings.TrimSpace(exclude))
	if exclude != "" && strings.Contains(strings.ToLower(name), exclude) {
		return ""
	}
	return name
}

// captureWindow copies a window's pixels. The foreground window is copied off
// the screen; one behind others is asked to draw itself, since the screen
// shows what covers it.
func captureWindow(hwnd windows.HWND, foreground bool) (*image.RGBA, error) {
	bounds := windowRect(hwnd)
	if !foreground {
		if hung, _, _ := procIsHungAppWindow.Call(uintptr(hwnd)); hung == 0 {
			if img, err := printWindow(hwnd, bounds); err == nil {
				return img, nil
			}
		}
	}
	return captureRect(bounds)
}

func printWindow(hwnd windows.HWND, bounds image.Rectangle) (*image.RGBA, error) {
	return drawBitmap(bounds.Dx(), bounds.Dy(), func(_, mem uintptr) error {
		const renderFullContent = 2 // also what the GPU draws
		if r, _, err := procPrintWindow.Call(uintptr(hwnd), mem, renderFullContent); r == 0 {
			return fmt.Errorf("macos: PrintWindow: %w", err)
		}
		return nil
	})
}

func windowRect(hwnd windows.HWND) image.Rectangle {
	var r windows.Rect
	if ok, _, _ := procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&r))); ok == 0 {
		return image.Rectangle{}
	}
	return image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))
}

func windowTitle(hwnd windows.HWND) string {
	var buf [512]uint16
	n, _, _ := procGetWindowText.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return strings.TrimSpace(windows.UTF16ToString(buf[:n]))
}

func windowClass(hwnd windows.HWND) string {
	var buf [256]uint16
	n, err := windows.GetClassName(hwnd, &buf[0], int32(len(buf)))
	if err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// isCloaked reports whether a window only seems visible: on another virtual
// desktop, or a suspended Store app's.
func isCloaked(hwnd windows.HWND) bool {
	var cloaked uint32
	err := windows.DwmGetWindowAttribute(hwnd, windows.DWMWA_CLOAKED, unsafe.Pointer(&cloaked), uint32(unsafe.Sizeof(cloaked)))
	return err == nil && cloaked != 0
}
