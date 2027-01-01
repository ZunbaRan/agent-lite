//go:build !darwin && !windows

package macos

import "errors"

// CaptureForegroundAppShot is only supported on darwin and windows.
func CaptureForegroundAppShot(excludeAppName string) (AppShot, error) {
	return AppShot{}, errors.New("macos: AppShot capture is only supported on darwin and windows")
}
