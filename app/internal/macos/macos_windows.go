//go:build windows

package macos

import (
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Win32 side of the desktop integration. The package keeps its name: on
// Windows these answer the same questions AppKit does on macOS.

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	shcore = windows.NewLazySystemDLL("shcore.dll")

	procGetAsyncKeyState    = user32.NewProc("GetAsyncKeyState")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
	procSetForegroundWindow        = user32.NewProc("SetForegroundWindow")
	procGetWindowLong              = user32.NewProc("GetWindowLongW")
	procSetWindowLong              = user32.NewProc("SetWindowLongW")
	procGetWindowLongPtr           = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtr           = user32.NewProc("SetWindowLongPtrW")
	procSetLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")
	procShowWindow                 = user32.NewProc("ShowWindow")
	procSendInput                  = user32.NewProc("SendInput")
	procGetWindowText              = user32.NewProc("GetWindowTextW")
	procGetWindowRect       = user32.NewProc("GetWindowRect")
	procGetWindow           = user32.NewProc("GetWindow")
	procIsIconic            = user32.NewProc("IsIconic")
	procIsHungAppWindow     = user32.NewProc("IsHungAppWindow")
	procPrintWindow         = user32.NewProc("PrintWindow")
	procGetDC               = user32.NewProc("GetDC")
	procReleaseDC           = user32.NewProc("ReleaseDC")
	procEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")

	procGetDpiForMonitor = shcore.NewProc("GetDpiForMonitor")
)

const (
	vkLButton = 0x01
	vkRButton = 0x02
	vkEscape  = 0x1B
	vkKeyV    = 0x56

	smSwapButton     = 23
	smXVirtualScreen = 76
	smYVirtualScreen = 77
	smCXVirtual      = 78
	smCYVirtual      = 79

	swpNoSize       = 0x0001
	swpNoMove       = 0x0002
	swpNoZOrder     = 0x0004
	swpNoActivate   = 0x0010
	swpFrameChanged = 0x0020

	swRestore = 9

	hwndBottom  = uintptr(1)
	hwndTopmost = ^uintptr(0) // -1

	wsExToolWindow = 0x00000080

	inputKeyboard  uint32 = 1
	keyEventFKeyUp uint32 = 0x0002
)

func systemMetric(index int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(index))
	return int(int32(r))
}

// keyDown reports whether a key or mouse button is down right now.
func keyDown(vk int) bool {
	r, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
	return r&0x8000 != 0
}

// LeftMouseDown reports whether the primary mouse button is pressed anywhere
// on screen: the right one where the user has swapped them, since
// GetAsyncKeyState reads the physical buttons.
func LeftMouseDown() bool {
	if systemMetric(smSwapButton) != 0 {
		return keyDown(vkRButton)
	}
	return keyDown(vkLButton)
}

// WatchOutsideClick has no event-driven monitor here; the shell's cursor
// polling sees clicks outside its windows through LeftMouseDown.
func WatchOutsideClick(func()) func() { return func() {} }

// MoveWindow moves a window without resizing, raising or activating it. x and
// y are the screen's DIPs, as every position of the app is, and SetWindowPos
// takes pixels: it reports false where the displays differ in scale, whose
// mapping only the window's own SetPosition knows, for the caller to use that.
func MoveWindow(handle uintptr, x, y, height, primaryScreenH int) bool {
	if handle == 0 {
		return false
	}
	dpi, ok := commonDPI()
	if !ok {
		return false
	}
	r, _, _ := procSetWindowPos.Call(handle, 0, uintptr(dipToPixel(x, dpi)), uintptr(dipToPixel(y, dpi)), 0, 0,
		swpNoSize|swpNoZOrder|swpNoActivate)
	return r != 0
}

var (
	monitorMu   sync.Mutex
	monitorDPIs []int
	// Callbacks are never freed, so there is one.
	monitorEnum = sync.OnceValue(func() uintptr {
		return windows.NewCallback(func(monitor, _, _, _ uintptr) uintptr {
			var dx, dy uint32
			if r, _, _ := procGetDpiForMonitor.Call(monitor, 0, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy))); r != 0 {
				dx = 0
			}
			monitorDPIs = append(monitorDPIs, int(dx))
			return 1
		})
	})
)

// commonDPI returns the DPI all displays share, if they do.
func commonDPI() (int, bool) {
	if procGetDpiForMonitor.Find() != nil {
		return 0, false
	}
	monitorMu.Lock()
	defer monitorMu.Unlock()
	monitorDPIs = monitorDPIs[:0]
	procEnumDisplayMonitors.Call(0, 0, monitorEnum(), 0)
	return sharedDPI(monitorDPIs)
}

func setZOrder(handle, after uintptr) {
	if handle != 0 {
		procSetWindowPos.Call(handle, after, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	}
}

// SetBottomLayer puts a window under every other, above the desktop.
func SetBottomLayer(handle uintptr) { setZOrder(handle, hwndBottom) }

// SetFloatLayer keeps a window above the other apps' windows.
func SetFloatLayer(handle uintptr) { setZOrder(handle, hwndTopmost) }

// SendWindowBack places a window behind the others without hiding it.
func SendWindowBack(handle uintptr) { setZOrder(handle, hwndBottom) }

func getWindowLongPtr(handle uintptr, idx int) uintptr {
	if procGetWindowLongPtr.Find() == nil {
		r, _, _ := procGetWindowLongPtr.Call(handle, uintptr(idx))
		return r
	}
	r, _, _ := procGetWindowLong.Call(handle, uintptr(idx))
	return r
}

func setWindowLongPtr(handle uintptr, idx int, val uintptr) uintptr {
	if procSetWindowLongPtr.Find() == nil {
		r, _, _ := procSetWindowLongPtr.Call(handle, uintptr(idx), val)
		return r
	}
	r, _, _ := procSetWindowLong.Call(handle, uintptr(idx), val)
	return r
}

// SetWindowClickThrough toggles WS_EX_TRANSPARENT + WS_EX_LAYERED on a Win32 HWND.
func SetWindowClickThrough(handle uintptr, ignore bool) {
	if handle == 0 {
		return
	}
	const gwlExStyle = -20
	cur := getWindowLongPtr(handle, gwlExStyle)
	next := ToggleWin32ClickThroughStyle(cur, ignore)
	setWindowLongPtr(handle, gwlExStyle, next)
	procSetWindowPos.Call(handle, 0, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChanged)
}

// SetWindowAlpha applies Win32 layered window translucency in [0.05, 1.0].
func SetWindowAlpha(handle uintptr, alpha float64) {
	if handle == 0 {
		return
	}
	const gwlExStyle = -20
	cur := getWindowLongPtr(handle, gwlExStyle)
	next := ApplyWin32LayeredStyle(cur)
	if next != cur {
		setWindowLongPtr(handle, gwlExStyle, next)
	}
	procSetLayeredWindowAttributes.Call(handle, 0, uintptr(OpacityToByte(alpha)), win32LWAAlpha)
}

// FrontApp returns the foreground Windows app name and PID.
func FrontApp() FrontAppRecord {
	hwnd := windows.GetForegroundWindow()
	if hwnd == 0 {
		return FrontAppRecord{}
	}
	pid := windowPID(hwnd)
	return FrontAppRecord{
		Name: processName(pid),
		PID:  int(pid),
	}
}

// ActivateAppByBundleOrPID brings a previously recorded external Windows app to
// the foreground by PID (or process name fallback), ignoring this process and
// refusing forbidden password managers / security panes.
func ActivateAppByBundleOrPID(bundleID string, pid int) bool {
	self := windows.GetCurrentProcessId()
	if pid > 0 && uint32(pid) == self {
		return false
	}
	if IsForbiddenPasteTarget(bundleID) {
		return false
	}
	wantName := strings.TrimSuffix(strings.TrimSpace(bundleID), ".exe")
	for hwnd := topWindow(); hwnd != 0; hwnd = nextWindow(hwnd) {
		if !windows.IsWindowVisible(hwnd) || isToolWindow(hwnd) {
			continue
		}
		wpid := windowPID(hwnd)
		if wpid == 0 || wpid == self {
			continue
		}
		pname := processName(wpid)
		match := false
		if pid > 0 && int(wpid) == pid {
			match = true
		} else if pid <= 0 && wantName != "" && strings.EqualFold(pname, wantName) {
			match = true
		}
		if !match {
			continue
		}
		if IsForbiddenPasteTarget(pname) {
			return false
		}
		if r, _, _ := procIsIconic.Call(uintptr(hwnd)); r != 0 {
			procShowWindow.Call(uintptr(hwnd), swRestore)
		}
		r, _, _ := procSetForegroundWindow.Call(uintptr(hwnd))
		return r != 0
	}
	return false
}

// winKeyInput matches the Win32 INPUT struct layout on amd64 (40 bytes).
type winKeyInput struct {
	Type  uint32
	_     uint32
	VK    uint16
	Scan  uint16
	Flags uint32
	Time  uint32
	_     uint32
	Extra uintptr
	_     [8]byte // union padding to match MOUSEINPUT (32 bytes)
}

// PasteIntoFrontApp synthesizes Ctrl+V via Win32 SendInput into the foreground window.
func PasteIntoFrontApp() error {
	if cur := FrontApp(); IsForbiddenPasteTarget(cur.Name, cur.BundleID) {
		label := strings.TrimSpace(cur.Name)
		if label == "" {
			label = strings.TrimSpace(cur.BundleID)
		}
		return forbiddenTargetError(label)
	}
	inputs := [4]winKeyInput{
		{Type: inputKeyboard, VK: vkControl},
		{Type: inputKeyboard, VK: vkKeyV},
		{Type: inputKeyboard, VK: vkKeyV, Flags: keyEventFKeyUp},
		{Type: inputKeyboard, VK: vkControl, Flags: keyEventFKeyUp},
	}
	sent, _, err := procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(inputs[0]),
	)
	if int(sent) != len(inputs) {
		return fmt.Errorf("macos: SendInput Ctrl+V sent %d/%d: %w", sent, len(inputs), err)
	}
	return nil
}

// WatchGlobalEsc polls Escape key transitions while a desktop guide overlay is active.
func WatchGlobalEsc(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	stopCh := make(chan struct{})
	var stopped atomic.Bool
	var once sync.Once
	go func() {
		ticker := time.NewTicker(30 * time.Millisecond)
		defer ticker.Stop()
		wasDown := keyDown(vkEscape)
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				if stopped.Load() {
					return
				}
				down := keyDown(vkEscape)
				if down && !wasDown && !stopped.Load() {
					fn()
				}
				wasDown = down
			}
		}
	}()
	return func() {
		stopped.Store(true)
		once.Do(func() { close(stopCh) })
	}
}

func windowPID(hwnd windows.HWND) uint32 {
	var pid uint32
	_, _ = windows.GetWindowThreadProcessId(hwnd, &pid)
	return pid
}

// processName is the name of a process's program, without ".exe".
func processName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	name := filepath.Base(windows.UTF16ToString(buf[:n]))
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".exe") {
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

// FrontAppName returns the program name of the foreground window's app.
func FrontAppName() string {
	hwnd := windows.GetForegroundWindow()
	if hwnd == 0 {
		return ""
	}
	return processName(windowPID(hwnd))
}

// IsAppActive reports whether the foreground window is this process's.
func IsAppActive() bool {
	hwnd := windows.GetForegroundWindow()
	return hwnd != 0 && windowPID(hwnd) == windows.GetCurrentProcessId()
}

// ActivateApp brings this process's topmost ordinary window to the
// foreground, as far as Windows lets a background app do so.
func ActivateApp() {
	if IsAppActive() {
		return
	}
	self := windows.GetCurrentProcessId()
	for hwnd := topWindow(); hwnd != 0; hwnd = nextWindow(hwnd) {
		if windowPID(hwnd) != self || !windows.IsWindowVisible(hwnd) || isToolWindow(hwnd) {
			continue
		}
		procSetForegroundWindow.Call(uintptr(hwnd))
		return
	}
}

// topWindow and nextWindow walk the top-level windows, front to back.
func topWindow() windows.HWND {
	const gwChild = 5
	r, _, _ := procGetWindow.Call(uintptr(windows.GetDesktopWindow()), gwChild)
	return windows.HWND(r)
}

func nextWindow(hwnd windows.HWND) windows.HWND {
	const gwHwndNext = 2
	r, _, _ := procGetWindow.Call(uintptr(hwnd), gwHwndNext)
	return windows.HWND(r)
}

func isToolWindow(hwnd windows.HWND) bool {
	gwlExStyle := -20
	r, _, _ := procGetWindowLong.Call(uintptr(hwnd), uintptr(gwlExStyle))
	return r&wsExToolWindow != 0
}

// virtualScreen is all displays together, in pixels.
func virtualScreen() image.Rectangle {
	x, y := systemMetric(smXVirtualScreen), systemMetric(smYVirtualScreen)
	return image.Rect(x, y, x+systemMetric(smCXVirtual), y+systemMetric(smCYVirtual))
}

type bitmapInfoHeader struct {
	Size                         uint32
	Width, Height                int32
	Planes, BitCount             uint16
	Compression, SizeImage       uint32
	XPelsPerMeter, YPelsPerMeter int32
	ClrUsed, ClrImportant        uint32
}

// captureRect copies r, in the screen's pixels, off the screen.
func captureRect(r image.Rectangle) (*image.RGBA, error) {
	r = r.Intersect(virtualScreen())
	return drawBitmap(r.Dx(), r.Dy(), func(screen, mem uintptr) error {
		const srcCopy, captureBlt = 0x00CC0020, 0x40000000
		ok, _, err := procBitBlt.Call(mem, 0, 0, uintptr(r.Dx()), uintptr(r.Dy()), screen, uintptr(r.Min.X), uintptr(r.Min.Y), srcCopy|captureBlt)
		if ok == 0 {
			return fmt.Errorf("macos: BitBlt: %w", err)
		}
		return nil
	})
}

// drawBitmap returns what draw puts into a w by h bitmap, given the screen's
// device context and the bitmap's.
func drawBitmap(w, h int, draw func(screen, mem uintptr) error) (*image.RGBA, error) {
	if w <= 0 || h <= 0 || w > 1<<15 || h > 1<<15 {
		return nil, fmt.Errorf("macos: nothing to capture in %dx%d pixels", w, h)
	}
	// A window's device context belongs to the thread that got it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	screen, _, _ := procGetDC.Call(0)
	if screen == 0 {
		return nil, errors.New("macos: no screen device context")
	}
	defer procReleaseDC.Call(0, screen)
	mem, _, _ := procCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, errors.New("macos: CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(mem)
	bitmap, _, _ := procCreateCompatibleBitmap.Call(screen, uintptr(w), uintptr(h))
	if bitmap == 0 {
		return nil, errors.New("macos: CreateCompatibleBitmap failed")
	}
	defer procDeleteObject.Call(bitmap)
	old, _, _ := procSelectObject.Call(mem, bitmap)
	err := draw(screen, mem)
	// GetDIBits needs the bitmap out of the device context.
	procSelectObject.Call(mem, old)
	if err != nil {
		return nil, err
	}

	info := bitmapInfoHeader{
		Width:    int32(w),
		Height:   -int32(h), // top row first
		Planes:   1,
		BitCount: 32,
	}
	info.Size = uint32(unsafe.Sizeof(info))
	pix := make([]byte, w*h*4)
	lines, _, callErr := procGetDIBits.Call(mem, bitmap, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&info)), 0)
	if int(lines) != h {
		return nil, fmt.Errorf("macos: GetDIBits: %w", callErr)
	}
	return bgrxToRGBA(pix, w, h)
}

// CaptureScreen saves all displays as one picture at outPath: a JPEG where
// its name says so, as the shell's does, and otherwise a PNG.
func CaptureScreen(outPath string) error {
	img, err := captureRect(virtualScreen())
	if err != nil {
		return err
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A reader never sees half a picture.
	tmp, err := os.CreateTemp(dir, ".capture-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	switch strings.ToLower(filepath.Ext(outPath)) {
	case ".jpg", ".jpeg":
		err = jpeg.Encode(tmp, img, &jpeg.Options{Quality: 85})
	default:
		var data []byte
		if data, err = encodePNGFast(img); err == nil {
			_, err = tmp.Write(data)
		}
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), outPath)
}

// Windows asks for no permission for any of these, so nothing is ever missing.

func ScreenRecordingGranted() bool { return true }
func RequestScreenRecording() bool { return true }
func AccessibilityGranted() bool   { return true }
func FullDiskAccessGranted() bool  { return true }
func NotificationsGranted() bool   { return true }
func RefreshNotificationsGranted() {}
func RequestNotifications()        {}
func OpenPrivacyPane(string)       {}
func ResetPermissions(string) error {
	return nil
}

// Permissions reports everything granted: Windows has no counterpart to
// macOS's privacy permissions for a desktop app.
func Permissions() PermissionStatus {
	return PermissionStatus{ScreenRecording: true, Accessibility: true, FullDiskAccess: true, Notifications: true}
}

// What has no counterpart here, or none yet. The clipboard watcher compares
// contents where there is no change count.

func PasteboardChangeCount() int             { return 0 }
func PasteboardTypes() []string              { return nil }
func FrontAppBundleID() string               { return "" }
func SelfBundleID() string                   { return "" }
func DesktopLevel() int                      { return 0 }
func NormalLevel() int                       { return 0 }
func DisableWindowAnimation(handle uintptr)  {}
func WindowLevel(handle uintptr) int         { return 0 }
func WindowNumber(handle uintptr) int        { return int(handle) }
func WindowBounds() []Frame                  { return nil }
func ActiveBrowserPage([]string) BrowserPage { return BrowserPage{} }
