//go:build !darwin

package macos

// Stubs so other platforms compile. The clipboard watcher falls back to
// comparing contents, and cards stay normal windows.

func PasteboardChangeCount() int      { return 0 }
func PasteboardTypes() []string       { return nil }
func FrontAppBundleID() string        { return "" }
func SelfBundleID() string            { return "" }
func DesktopLevel() int               { return 0 }
func NormalLevel() int                { return 0 }
func SetBottomLayer(handle uintptr)          {}
func SetFloatLayer(handle uintptr)           {}
func DisableWindowAnimation(handle uintptr)  {}
func WindowLevel(handle uintptr) int  { return 0 }
func WindowNumber(handle uintptr) int { return 0 }
func LeftMouseDown() bool                               { return false }
func WatchOutsideClick(func()) func()                   { return func() {} }
func MoveWindow(uintptr, int, int, int, int) bool       { return false }
func WindowBounds() []Frame                  { return nil }
func FrontAppName() string                   { return "" }
func ActivateApp()                           {}
func IsAppActive() bool                      { return true }
func SendWindowBack(uintptr)                 {}
func ActiveBrowserPage([]string) BrowserPage { return BrowserPage{} }

type BrowserPage struct {
	Browser string
	Title   string
	URL     string
}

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

func ScreenRecordingGranted() bool  { return false }
func RequestScreenRecording() bool  { return false }
func AccessibilityGranted() bool    { return false }
func FullDiskAccessGranted() bool   { return false }
func NotificationsGranted() bool    { return false }
func RefreshNotificationsGranted()  {}
func RequestNotifications()         {}
func Permissions() PermissionStatus { return PermissionStatus{} }
func OpenPrivacyPane(string)        {}
func ResetPermissions(string) error { return nil }
func CaptureScreen(string) error    { return nil }

type Frame struct {
	Number, PID, Layer int
	X, Y, W, H         float64
	HasName            bool
	Owner              string
	Name               string
}
