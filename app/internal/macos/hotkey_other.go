//go:build !darwin

package macos

// WatchDoubleTapCmd returns a no-op stop function on non-darwin platforms.
func WatchDoubleTapCmd(onTrigger func()) (stop func()) {
	return func() {}
}
