//go:build !darwin && !windows

package macos

import "errors"

// Stubs so other platforms compile. The clipboard watcher falls back to
// comparing contents, and cards stay normal windows.

func PasteboardChangeCount() int                  { return 0 }
func PasteboardTypes() []string                   { return nil }
func FrontAppBundleID() string                    { return "" }
func SelfBundleID() string                        { return "" }
func DesktopLevel() int                           { return 0 }
func NormalLevel() int                            { return 0 }
func SetBottomLayer(handle uintptr)               {}
func SetFloatLayer(handle uintptr)                {}
func DisableWindowAnimation(handle uintptr)       {}
func WindowLevel(handle uintptr) int              { return 0 }
func WindowNumber(handle uintptr) int             { return 0 }
func LeftMouseDown() bool                         { return false }
func WatchOutsideClick(func()) func()             { return func() {} }
func MoveWindow(uintptr, int, int, int, int) bool { return false }
func WindowBounds() []Frame                       { return nil }
func FrontAppName() string                        { return "" }
func ActivateApp()                                {}
func IsAppActive() bool                           { return true }
func SendWindowBack(uintptr)                      {}
func SetWindowClickThrough(uintptr, bool)         {}
func SetWindowAlpha(uintptr, float64)             {}
func FrontApp() FrontAppRecord                    { return FrontAppRecord{} }
func ActivateAppByBundleOrPID(string, int) bool   { return false }
func PasteIntoFrontApp() error                    { return errors.ErrUnsupported }
func WatchGlobalEsc(func()) func()                { return func() {} }
func ActiveBrowserPage([]string) BrowserPage      { return BrowserPage{} }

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
