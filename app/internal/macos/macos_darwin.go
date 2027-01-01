//go:build darwin

// Package macos holds the few native calls MyGo does not cover, made through
// purego (no cgo). Window calls must run on the main thread
// (mygo.RunOnMain); the pasteboard and workspace queries may run anywhere.
package macos

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

var (
	sel  = objc.RegisterName
	once sync.Once

	cgWindowListCopyWindowInfo     func(option uint32, relativeTo uint32) uintptr
	cgWindowLevelForKey            func(key int32) int32
	cgEventSourceButtonState       func(stateID int32, button uint32) bool
	cgEventPost                    func(tap uint32, event uintptr)
	cgPreflightScreenCaptureAccess func() bool
	cgRequestScreenCaptureAccess   func() bool
	axIsProcessTrusted             func() bool
	cfRelease                      func(uintptr)
	objcMsgSetPoint                func(obj objc.ID, sel objc.SEL, p nsPoint)
	objcMsgSetFloat64              func(obj objc.ID, sel objc.SEL, v float64)
)

type nsPoint struct {
	X, Y float64
}

func load() {
	once.Do(func() {
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_GLOBAL)
		if err != nil {
			panic(err)
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL)
		if err != nil {
			panic(err)
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL); err != nil {
			panic(err)
		}
		libobjc, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL)
		if err != nil {
			panic(err)
		}
		msgSend, err := purego.Dlsym(libobjc, "objc_msgSend")
		if err != nil {
			panic(err)
		}
		purego.RegisterLibFunc(&cgWindowListCopyWindowInfo, cg, "CGWindowListCopyWindowInfo")
		purego.RegisterLibFunc(&cgWindowLevelForKey, cg, "CGWindowLevelForKey")
		purego.RegisterLibFunc(&cgEventSourceButtonState, cg, "CGEventSourceButtonState")
		if sym, err := purego.Dlsym(cg, "CGEventPost"); err == nil && sym != 0 {
			purego.RegisterFunc(&cgEventPost, sym)
		}
		purego.RegisterLibFunc(&cgPreflightScreenCaptureAccess, cg, "CGPreflightScreenCaptureAccess")
		purego.RegisterLibFunc(&cgRequestScreenCaptureAccess, cg, "CGRequestScreenCaptureAccess")
		if appSvc, err := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_GLOBAL); err == nil {
			purego.RegisterLibFunc(&axIsProcessTrusted, appSvc, "AXIsProcessTrusted")
		}
		_, _ = purego.Dlopen("/System/Library/Frameworks/UserNotifications.framework/UserNotifications", purego.RTLD_GLOBAL)
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		purego.RegisterFunc(&objcMsgSetPoint, msgSend)
		purego.RegisterFunc(&objcMsgSetFloat64, msgSend)
	})
}

// pool runs fn inside an autorelease pool, for calls from goroutines.
// The goroutine stays on one OS thread until the pool is drained: draining
// a pool on a different thread than the one that made it crashes.
func pool(fn func()) {
	load()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(sel("new"))
	defer p.Send(sel("drain"))
	fn()
}

func nsString(s string) objc.ID {
	b := append([]byte(s), 0)
	return objc.ID(objc.GetClass("NSString")).Send(sel("stringWithUTF8String:"), unsafe.Pointer(&b[0]))
}

func goString(s objc.ID) string {
	if s == 0 {
		return ""
	}
	n := objc.Send[uint](s, sel("lengthOfBytesUsingEncoding:"), uint(4)) // NSUTF8StringEncoding
	if n == 0 {
		return ""
	}
	buf := make([]byte, n+1)
	if !objc.Send[bool](s, sel("getCString:maxLength:encoding:"), unsafe.Pointer(&buf[0]), uint(len(buf)), uint(4)) {
		return ""
	}
	return string(buf[:n])
}

func generalPasteboard() objc.ID {
	return objc.ID(objc.GetClass("NSPasteboard")).Send(sel("generalPasteboard"))
}

// PasteboardChangeCount returns the general pasteboard's change count. It
// moves every time any app writes to the clipboard.
func PasteboardChangeCount() (n int) {
	pool(func() { n = objc.Send[int](generalPasteboard(), sel("changeCount")) })
	return n
}

// PasteboardTypes returns the raw type identifiers on the general pasteboard,
// such as public.utf8-plain-text or org.nspasteboard.ConcealedType.
func PasteboardTypes() (out []string) {
	pool(func() {
		arr := generalPasteboard().Send(sel("types"))
		if arr == 0 {
			return
		}
		for i := range objc.Send[uint](arr, sel("count")) {
			out = append(out, goString(arr.Send(sel("objectAtIndex:"), i)))
		}
	})
	return out
}

// FrontAppBundleID returns the bundle identifier of the active app. Call it
// on the main thread (mygo.RunOnMain): NSWorkspace updates the front app
// from the main run loop.
func FrontAppBundleID() (id string) {
	pool(func() {
		ws := objc.ID(objc.GetClass("NSWorkspace")).Send(sel("sharedWorkspace"))
		app := ws.Send(sel("frontmostApplication"))
		if app != 0 {
			id = goString(app.Send(sel("bundleIdentifier")))
		}
	})
	return id
}

// SelfBundleID is this app's bundle identifier ("" outside a bundle).
func SelfBundleID() (id string) {
	pool(func() {
		b := objc.ID(objc.GetClass("NSBundle")).Send(sel("mainBundle"))
		if b != 0 {
			id = goString(b.Send(sel("bundleIdentifier")))
		}
	})
	return id
}

// Level keys for CGWindowLevelForKey.
const (
	keyDesktop       = 2
	keyNormal        = 4
	keyDesktopIcon   = 18
	collJoinAll      = 1 << 0
	collStationary   = 1 << 4
	collIgnoresCycle = 1 << 6
)

// DesktopLevel is the level just above Finder's desktop icons, below every
// normal app window: where bottom-layer cards live. (Desktop level + 1 would
// put cards under the icons.)
func DesktopLevel() int { load(); return int(cgWindowLevelForKey(keyDesktopIcon)) + 1 }

// NormalLevel is the level of ordinary app windows.
func NormalLevel() int { load(); return int(cgWindowLevelForKey(keyNormal)) }

// SetBottomLayer puts a window on the bottom layer: above the desktop, below
// app windows, on every Space, stationary in Mission Control and out of the
// window cycle. Main thread only.
func SetBottomLayer(handle uintptr) {
	load()
	w := objc.ID(handle)
	w.Send(sel("setLevel:"), DesktopLevel())
	w.Send(sel("setCollectionBehavior:"), uint(collJoinAll|collStationary|collIgnoresCycle))
}

// keyFloating is kCGFloatingWindowLevelKey: where MyGo's panels float.
const keyFloating = 5

// SetFloatLayer puts a window back above app windows, on every Space, as
// a panel. Main thread only.
func SetFloatLayer(handle uintptr) {
	load()
	w := objc.ID(handle)
	w.Send(sel("setLevel:"), int(cgWindowLevelForKey(keyFloating)))
	w.Send(sel("setCollectionBehavior:"), uint(collJoinAll|collIgnoresCycle))
}

// DisableWindowAnimation sets NSWindowAnimationBehaviorNone (2) on an
// NSWindow/NSPanel so AppKit WindowServer never plays a secondary panel
// dissolve on orderOut: after Agent Lite's own GPU exit transition finishes.
// Main thread only.
func DisableWindowAnimation(handle uintptr) {
	if handle == 0 {
		return
	}
	load()
	objc.ID(handle).Send(sel("setAnimationBehavior:"), int(2))
}

// WindowLevel returns a window's level. Main thread only.
func WindowLevel(handle uintptr) int {
	load()
	return objc.Send[int](objc.ID(handle), sel("level"))
}

// LeftMouseDown reports whether the primary mouse button is currently pressed
// anywhere on screen (no special permissions required).
func LeftMouseDown() bool {
	load()
	return cgEventSourceButtonState(0, 0)
}

// WatchOutsideClick registers an AppKit global mouse-down monitor that invokes
// fn on the main thread whenever the user clicks outside this application
// (blank desktop space or another app). Unlike polling, this catches even brief
// trackpad taps with zero latency and requires no extra macOS permissions.
// Must be called on the main thread.
func WatchOutsideClick(fn func()) func() {
	load()
	const (
		leftMouseDownMask  uint64 = 1 << 1
		rightMouseDownMask uint64 = 1 << 3
	)
	block := objc.NewBlock(func(_ objc.Block, _ objc.ID) {
		fn()
	})
	nsEvent := objc.ID(objc.GetClass("NSEvent"))
	mon := nsEvent.Send(sel("addGlobalMonitorForEventsMatchingMask:handler:"), leftMouseDownMask|rightMouseDownMask, block)
	return func() {
		if mon != 0 {
			nsEvent.Send(sel("removeMonitor:"), mon)
			mon = 0
		}
		block.Release()
	}
}

// MoveWindow translates an NSWindow's origin via setFrameOrigin: without
// forcing a synchronous display:YES redraw, keeping multi-window glides
// smooth at 60fps. x and y are top-left screen points; primaryScreenH is the
// primary display's full height in points. Main thread only.
func MoveWindow(handle uintptr, x, y, height, primaryScreenH int) bool {
	if handle == 0 || primaryScreenH <= 0 {
		return false
	}
	load()
	objcMsgSetPoint(objc.ID(handle), sel("setFrameOrigin:"), nsPoint{
		X: float64(x),
		Y: float64(primaryScreenH - y - height),
	})
	return true
}

// WindowNumber returns the window server number, which WindowBounds reports.
func WindowNumber(handle uintptr) int {
	load()
	return objc.Send[int](objc.ID(handle), sel("windowNumber"))
}

// Frame is a window's place in screen points, top-left origin, as the
// window server reports it.
type Frame struct {
	Number, PID, Layer int
	X, Y, W, H         float64
	HasName            bool   // a title came back (requires Screen Recording)
	Owner              string // the app's name, as "Safari" (no permission needed)
	Name               string // the window title (empty unless Screen Recording granted)
}

// PermissionStatus reports live macOS TCC & notification privacy grants for Agent Lite.
type PermissionStatus struct {
	ScreenRecording bool
	Accessibility   bool
	FullDiskAccess  bool
	Notifications   bool
}

func (p PermissionStatus) AllGranted() bool {
	return p.ScreenRecording && p.Accessibility && p.FullDiskAccess && p.Notifications
}

func (p PermissionStatus) GrantedCount() int {
	n := 0
	if p.ScreenRecording {
		n++
	}
	if p.Accessibility {
		n++
	}
	if p.FullDiskAccess {
		n++
	}
	if p.Notifications {
		n++
	}
	return n
}

// ScreenRecordingGranted checks macOS Screen Recording permission without prompting.
func ScreenRecordingGranted() bool {
	load()
	if cgPreflightScreenCaptureAccess == nil {
		return false
	}
	return cgPreflightScreenCaptureAccess()
}

// RequestScreenRecording asks macOS to register Agent Lite in Screen Recording settings.
func RequestScreenRecording() bool {
	load()
	if cgRequestScreenCaptureAccess == nil {
		return false
	}
	return cgRequestScreenCaptureAccess()
}

// AccessibilityGranted checks macOS Accessibility (AX) permission.
func AccessibilityGranted() bool {
	load()
	if axIsProcessTrusted == nil {
		return false
	}
	return axIsProcessTrusted()
}

// FullDiskAccessGranted probes a TCC-protected directory (read-only stat/open)
// to determine whether Full Disk Access is granted.
func FullDiskAccessGranted() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	probes := []string{
		filepath.Join(home, "Library", "Application Support", "com.apple.TCC", "TCC.db"),
		filepath.Join(home, "Library", "Safari", "Bookmarks.plist"),
		filepath.Join(home, "Library", "Mail"),
	}
	for _, p := range probes {
		if f, err := os.Open(p); err == nil {
			_ = f.Close()
			return true
		}
	}
	return false
}

var (
	notifMu        sync.RWMutex
	notifGranted   bool
	notifCheckedAt time.Time
	notifChecking  bool
)

// RefreshNotificationsGranted asynchronously queries UNUserNotificationCenter
// off the main thread and updates the cached status. Safe to call repeatedly.
func RefreshNotificationsGranted() {
	if SelfBundleID() == "" {
		return
	}
	notifMu.Lock()
	if notifChecking {
		notifMu.Unlock()
		return
	}
	notifChecking = true
	notifMu.Unlock()

	go func() {
		defer func() {
			notifMu.Lock()
			notifChecking = false
			notifMu.Unlock()
		}()
		pool(func() {
			cls := objc.GetClass("UNUserNotificationCenter")
			if cls == 0 {
				return
			}
			center := objc.ID(cls).Send(sel("currentNotificationCenter"))
			if center == 0 {
				return
			}
			done := make(chan bool, 1)
			var once sync.Once
			var blk objc.Block
			blk = objc.NewBlock(func(_ objc.Block, settings objc.ID) {
				ok := false
				if settings != 0 {
					// UNAuthorizationStatus: 0=NotDetermined, 1=Denied, 2=Authorized, 3=Provisional, 4=Ephemeral
					st := int64(settings.Send(sel("authorizationStatus")))
					ok = (st == 2 || st == 3 || st == 4)
				}
				select {
				case done <- ok:
				default:
				}
				once.Do(func() { blk.Release() })
			})
			center.Send(sel("getNotificationSettingsWithCompletionHandler:"), blk)
			select {
			case ok := <-done:
				notifMu.Lock()
				notifGranted = ok
				notifCheckedAt = time.Now()
				notifMu.Unlock()
			case <-time.After(3 * time.Second):
				// Do NOT release blk on timeout; macOS still holds a reference
				// and will release it once the callback fires.
			}
		})
	}()
}

// NotificationsGranted returns the cached macOS UNUserNotificationCenter
// authorization status in O(1) without ever blocking the AppKit main thread,
// refreshing asynchronously when the cache is older than 5 seconds.
func NotificationsGranted() bool {
	if SelfBundleID() == "" {
		return false
	}
	notifMu.RLock()
	ok := notifGranted
	stale := notifCheckedAt.IsZero() || time.Since(notifCheckedAt) > 5*time.Second
	notifMu.RUnlock()
	if stale {
		RefreshNotificationsGranted()
	}
	return ok
}

// RequestNotifications triggers the native macOS notification authorization prompt.
func RequestNotifications() {
	if SelfBundleID() == "" {
		return
	}
	go func() {
		pool(func() {
			cls := objc.GetClass("UNUserNotificationCenter")
			if cls == 0 {
				return
			}
			center := objc.ID(cls).Send(sel("currentNotificationCenter"))
			if center == 0 {
				return
			}
			done := make(chan bool, 1)
			var once sync.Once
			var blk objc.Block
			blk = objc.NewBlock(func(_ objc.Block, granted bool, _ objc.ID) {
				select {
				case done <- granted:
				default:
				}
				once.Do(func() { blk.Release() })
			})
			// UNAuthorizationOptionBadge(1) | Sound(2) | Alert(4) = 7
			center.Send(sel("requestAuthorizationWithOptions:completionHandler:"), uint64(7), blk)
			select {
			case granted := <-done:
				notifMu.Lock()
				notifGranted = granted
				notifCheckedAt = time.Now()
				notifMu.Unlock()
			case <-time.After(30 * time.Second):
			}
		})
	}()
}

// Permissions returns the current macOS privacy status across all four capabilities.
func Permissions() PermissionStatus {
	return PermissionStatus{
		ScreenRecording: ScreenRecordingGranted(),
		Accessibility:   AccessibilityGranted(),
		FullDiskAccess:  FullDiskAccessGranted(),
		Notifications:   NotificationsGranted(),
	}
}

// OpenPrivacyPane opens the exact macOS System Settings privacy pane.
func OpenPrivacyPane(kind string) {
	url := "x-apple.systempreferences:com.apple.preference.security?Privacy"
	switch kind {
	case "screen":
		RequestScreenRecording()
		url = "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"
	case "accessibility":
		url = "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"
	case "disk":
		url = "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles"
	case "notifications":
		RequestNotifications()
		url = "x-apple.systempreferences:com.apple.Notifications-Settings.extension"
	case "local_network":
		url = "x-apple.systempreferences:com.apple.preference.security?Privacy_LocalNetwork"
	}
	_ = exec.Command("open", url).Start()
}

// ResetPermissions clears stale macOS TCC authorization entries for this app's
// bundle ID (e.g. after updating an ad-hoc signed build whose cdhash changed).
// kind may be "screen", "accessibility", "disk", or "" / "all".
func ResetPermissions(kind string) error {
	bundleID := strings.TrimSpace(SelfBundleID())
	if bundleID == "" {
		bundleID = "dev.agentlite.app"
	}
	var services []string
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "screen":
		services = []string{"ScreenCapture"}
	case "accessibility":
		services = []string{"Accessibility"}
	case "disk":
		services = []string{"SystemPolicyAllFiles"}
	default:
		services = []string{"All", "ScreenCapture", "Accessibility", "SystemPolicyAllFiles"}
	}
	var lastErr error
	anyOK := false
	for _, svc := range services {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		err := exec.CommandContext(ctx, "tccutil", "reset", svc, bundleID).Run()
		cancel()
		if err == nil {
			anyOK = true
		} else {
			lastErr = err
		}
	}
	RefreshNotificationsGranted()
	if !anyOK && lastErr != nil {
		return lastErr
	}
	return nil
}

// CaptureScreen captures the main display silently into path (JPEG) when Screen
// Recording permission is granted.
func CaptureScreen(path string) error {
	if !ScreenRecordingGranted() {
		return os.ErrPermission
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "screencapture", "-x", "-t", "jpg", path).Run()
}

// FrontAppName returns the localized name of the currently active application.
func FrontAppName() (name string) {
	pool(func() {
		ws := objc.ID(objc.GetClass("NSWorkspace")).Send(sel("sharedWorkspace"))
		app := ws.Send(sel("frontmostApplication"))
		if app != 0 {
			name = goString(app.Send(sel("localizedName")))
		}
	})
	return name
}

// ActivateApp brings Agent Lite to the front above other macOS applications
// (essential when the user clicks a system notification for an LSUIElement app).
// Must be called on the main thread.
func ActivateApp() {
	load()
	app := objc.ID(objc.GetClass("NSApplication")).Send(sel("sharedApplication"))
	if app != 0 {
		app.Send(sel("activateIgnoringOtherApps:"), true)
	}
}

// WindowBounds lists the on-screen windows of all apps, front to back:
// bounds, layer, owner, and (when Screen Recording is granted) window title.
func WindowBounds() (out []Frame) {
	pool(func() {
		const onScreenOnly, excludeDesktop = 1 << 0, 1 << 4
		ref := cgWindowListCopyWindowInfo(onScreenOnly|excludeDesktop, 0)
		if ref == 0 {
			return
		}
		defer cfRelease(ref)
		arr := objc.ID(ref) // CFArray is toll-free bridged to NSArray
		num := func(d objc.ID, k string) float64 {
			v := d.Send(sel("objectForKey:"), nsString(k))
			if v == 0 {
				return 0
			}
			return objc.Send[float64](v, sel("doubleValue"))
		}
		for i := range objc.Send[uint](arr, sel("count")) {
			d := arr.Send(sel("objectAtIndex:"), i)
			b := d.Send(sel("objectForKey:"), nsString("kCGWindowBounds"))
			nameObj := d.Send(sel("objectForKey:"), nsString("kCGWindowName"))
			f := Frame{
				Number:  int(num(d, "kCGWindowNumber")),
				PID:     int(num(d, "kCGWindowOwnerPID")),
				Layer:   int(num(d, "kCGWindowLayer")),
				HasName: nameObj != 0,
			}
			if nameObj != 0 {
				f.Name = goString(nameObj)
			}
			if o := d.Send(sel("objectForKey:"), nsString("kCGWindowOwnerName")); o != 0 {
				f.Owner = goString(o)
			}
			if b != 0 {
				f.X, f.Y, f.W, f.H = num(b, "X"), num(b, "Y"), num(b, "Width"), num(b, "Height")
			}
			out = append(out, f)
		}
	})
	return out
}

// BrowserPage holds the active tab title and privacy-sanitized URL of an open
// macOS browser window.
type BrowserPage struct {
	Browser string
	Title   string
	URL     string
}

// ActiveBrowserPage queries the frontmost running browser listed in
// candidateOwners (never launching closed browsers), preferring in-process
// AXManualAccessibility AXWebArea extraction when Accessibility is granted and
// falling back cleanly to osascript with a short 800ms timeout.
func ActiveBrowserPage(candidateOwners []string) BrowserPage {
	if len(candidateOwners) == 0 {
		if page, ok := activeBrowserPageAX(nil); ok && page.URL != "" {
			return page
		}
		return BrowserPage{}
	}
	for _, owner := range candidateOwners {
		if page, ok := activeBrowserPageAX([]string{owner}); ok && page.URL != "" {
			return page
		}
		browser, script := browserActiveTabScript(owner)
		if script == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
		out, err := exec.CommandContext(ctx, "osascript", "-e", script).Output()
		cancel()
		if err != nil {
			continue
		}
		lines := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)
		title := ""
		rawURL := ""
		if len(lines) > 0 {
			title = strings.TrimSpace(lines[0])
		}
		if len(lines) > 1 {
			rawURL = strings.TrimSpace(lines[1])
		}
		if title == "" && rawURL == "" {
			continue
		}
		return BrowserPage{
			Browser: browser,
			Title:   title,
			URL:     sanitizeBrowserURL(rawURL),
		}
	}
	return BrowserPage{}
}

func browserActiveTabScript(owner string) (string, string) {
	low := strings.ToLower(strings.TrimSpace(owner))
	switch {
	case strings.Contains(low, "google chrome") || low == "chrome":
		return "Google Chrome", `tell application "Google Chrome" to if (count of windows) > 0 then return (title of active tab of front window) & "\n" & (URL of active tab of front window)`
	case low == "arc":
		return "Arc", `tell application "Arc" to if (count of windows) > 0 then return (title of active tab of front window) & "\n" & (URL of active tab of front window)`
	case low == "safari":
		return "Safari", `tell application "Safari" to if (count of windows) > 0 then return (name of current tab of front window) & "\n" & (URL of current tab of front window)`
	case strings.Contains(low, "microsoft edge") || low == "edge":
		return "Microsoft Edge", `tell application "Microsoft Edge" to if (count of windows) > 0 then return (title of active tab of front window) & "\n" & (URL of active tab of front window)`
	case strings.Contains(low, "brave"):
		return "Brave Browser", `tell application "Brave Browser" to if (count of windows) > 0 then return (title of active tab of front window) & "\n" & (URL of active tab of front window)`
	case low == "chromium":
		return "Chromium", `tell application "Chromium" to if (count of windows) > 0 then return (title of active tab of front window) & "\n" & (URL of active tab of front window)`
	default:
		return "", ""
	}
}

func sanitizeBrowserURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	clean := u.Scheme + "://" + u.Host + u.Path
	if r := []rune(clean); len(r) > 96 {
		clean = string(r[:96]) + "…"
	}
	return clean
}

// IsAppActive reports whether this process is currently the frontmost active
// macOS application.
func IsAppActive() bool {
	load()
	app := objc.ID(objc.GetClass("NSApplication")).Send(sel("sharedApplication"))
	if app == 0 {
		return false
	}
	return objc.Send[bool](app, sel("isActive"))
}

// SendWindowBack places an NSWindow behind other applications' windows without
// hiding it, so background CLI commands or silent updates never cover an active
// browser or video player. Main thread only.
func SendWindowBack(handle uintptr) {
	if handle == 0 {
		return
	}
	load()
	objc.ID(handle).Send(sel("orderBack:"), uintptr(0))
}

// SetWindowClickThrough toggles mouse pass-through on an NSWindow via
// setIgnoresMouseEvents:. Main thread only.
func SetWindowClickThrough(handle uintptr, ignore bool) {
	if handle == 0 {
		return
	}
	load()
	objc.ID(handle).Send(sel("setIgnoresMouseEvents:"), ignore)
}

// SetWindowAlpha sets an NSWindow's alphaValue in [0.05, 1.0]. Main thread only.
func SetWindowAlpha(handle uintptr, alpha float64) {
	if handle == 0 {
		return
	}
	load()
	objcMsgSetFloat64(objc.ID(handle), sel("setAlphaValue:"), ClampWindowOpacity(alpha))
}

// FrontApp returns the localized name, bundle ID, and PID of the currently
// frontmost macOS application.
func FrontApp() (rec FrontAppRecord) {
	pool(func() {
		ws := objc.ID(objc.GetClass("NSWorkspace")).Send(sel("sharedWorkspace"))
		app := ws.Send(sel("frontmostApplication"))
		if app != 0 {
			rec.Name = goString(app.Send(sel("localizedName")))
			rec.BundleID = goString(app.Send(sel("bundleIdentifier")))
			rec.PID = int(objc.Send[int32](app, sel("processIdentifier")))
		}
	})
	return rec
}

// ActivateAppByBundleOrPID brings a previously recorded external macOS
// application to the front (ignoring this process itself and refusing any
// forbidden password manager / security pane).
func ActivateAppByBundleOrPID(bundleID string, pid int) bool {
	selfPID := os.Getpid()
	selfBundle := strings.TrimSpace(SelfBundleID())
	bundleID = strings.TrimSpace(bundleID)
	if pid == selfPID {
		return false
	}
	if bundleID != "" && selfBundle != "" && strings.EqualFold(bundleID, selfBundle) {
		return false
	}
	if IsForbiddenPasteTarget(bundleID) {
		return false
	}
	if pid > 0 {
		var pidName, pidBundle string
		pool(func() {
			app := objc.ID(objc.GetClass("NSRunningApplication")).Send(sel("runningApplicationWithProcessIdentifier:"), int32(pid))
			if app != 0 {
				pidName = goString(app.Send(sel("localizedName")))
				pidBundle = goString(app.Send(sel("bundleIdentifier")))
			}
		})
		if IsForbiddenPasteTarget(pidName, pidBundle) {
			return false
		}
		if bringToFront(pid) {
			return true
		}
	}
	if bundleID == "" {
		return false
	}
	var resolvedPID int
	pool(func() {
		arr := objc.ID(objc.GetClass("NSRunningApplication")).Send(sel("runningApplicationsWithBundleIdentifier:"), nsString(bundleID))
		if arr == 0 {
			return
		}
		n := objc.Send[uint](arr, sel("count"))
		for i := range n {
			app := arr.Send(sel("objectAtIndex:"), i)
			if app == 0 {
				continue
			}
			candName := goString(app.Send(sel("localizedName")))
			candBundle := goString(app.Send(sel("bundleIdentifier")))
			if IsForbiddenPasteTarget(candName, candBundle) {
				continue
			}
			cand := int(objc.Send[int32](app, sel("processIdentifier")))
			if cand > 0 && cand != selfPID {
				resolvedPID = cand
				return
			}
		}
	})
	if resolvedPID > 0 {
		return bringToFront(resolvedPID)
	}
	return false
}

// PasteIntoFrontApp synthesizes Cmd+V into the currently active macOS app.
// Intended solely for explicit user-triggered Quick Paste-Back actions.
func PasteIntoFrontApp() error {
	if cur := FrontApp(); IsForbiddenPasteTarget(cur.Name, cur.BundleID) {
		label := strings.TrimSpace(cur.Name)
		if label == "" {
			label = strings.TrimSpace(cur.BundleID)
		}
		return forbiddenTargetError(label)
	}
	loadComputerUseCG()
	if !AccessibilityGranted() {
		return fmt.Errorf("macos: accessibility permission required to paste: %w", os.ErrPermission)
	}
	if cgEventPost == nil || cgEventCreateKeyboardEvent == nil {
		return errors.New("macos: CGEvent keyboard paste symbols unavailable")
	}
	var src uintptr
	if cgEventSourceCreate != nil {
		src = cgEventSourceCreate(cgEventSourceStatePrivate)
		if src != 0 {
			defer cfRelease(src)
		}
	}
	const (
		kVKAnsiV      uint16 = 0x09
		kCGHIDEventTp uint32 = 0
	)
	down := cgEventCreateKeyboardEvent(src, kVKAnsiV, true)
	up := cgEventCreateKeyboardEvent(src, kVKAnsiV, false)
	if down == 0 || up == 0 {
		if down != 0 {
			cfRelease(down)
		}
		if up != 0 {
			cfRelease(up)
		}
		return errors.New("macos: failed to allocate CGEvent for Cmd+V")
	}
	defer cfRelease(down)
	defer cfRelease(up)
	if cgEventSetFlags != nil {
		cgEventSetFlags(down, cgEventFlagCommand)
		cgEventSetFlags(up, cgEventFlagCommand)
	}
	cgEventPost(kCGHIDEventTp, down)
	cgEventPost(kCGHIDEventTp, up)
	return nil
}

// WatchGlobalEsc installs a global AppKit key-down monitor that invokes fn
// whenever the Escape key (keyCode 53) is pressed while another app has focus.
// Must be called on the main thread; returns a cleanup function.
func WatchGlobalEsc(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	load()
	const (
		keyDownMask uint64 = 1 << 10 // NSEventMaskKeyDown
		vkEscape    uint16 = 53      // kVK_Escape
	)
	var stopped atomic.Bool
	var once sync.Once
	block := objc.NewBlock(func(_ objc.Block, ev objc.ID) {
		if stopped.Load() {
			return
		}
		if ev != 0 && objc.Send[uint16](ev, sel("keyCode")) == vkEscape {
			fn()
		}
	})
	nsEvent := objc.ID(objc.GetClass("NSEvent"))
	mon := nsEvent.Send(sel("addGlobalMonitorForEventsMatchingMask:handler:"), keyDownMask, block)
	return func() {
		stopped.Store(true)
		once.Do(func() {
			if mon != 0 {
				nsEvent.Send(sel("removeMonitor:"), mon)
				mon = 0
			}
			block.Release()
		})
	}
}
