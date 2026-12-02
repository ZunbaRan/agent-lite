//go:build darwin

// Package macos holds the few native calls MyGo does not cover, made through
// purego (no cgo). Window calls must run on the main thread
// (mygo.RunOnMain); the pasteboard and workspace queries may run anywhere.
package macos

import (
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

var (
	sel  = objc.RegisterName
	once sync.Once

	cgWindowListCopyWindowInfo func(option uint32, relativeTo uint32) uintptr
	cgWindowLevelForKey        func(key int32) int32
	cgEventSourceButtonState   func(stateID int32, button uint32) bool
	cfRelease                  func(uintptr)
	objcMsgSetPoint            func(obj objc.ID, sel objc.SEL, p nsPoint)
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
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		purego.RegisterFunc(&objcMsgSetPoint, msgSend)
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
	HasName            bool   // a title came back (needs Screen Recording; we never use it)
	Owner              string // the app's name, as "Safari" (no permission needed)
}

// WindowBounds lists the on-screen windows of all apps, front to back:
// bounds, layer and owner only.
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
			f := Frame{
				Number:  int(num(d, "kCGWindowNumber")),
				PID:     int(num(d, "kCGWindowOwnerPID")),
				Layer:   int(num(d, "kCGWindowLayer")),
				HasName: d.Send(sel("objectForKey:"), nsString("kCGWindowName")) != 0,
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
