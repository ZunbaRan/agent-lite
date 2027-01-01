//go:build !darwin && !windows

package macos

// WatchDoubleTapCmd returns a no-op stop function where there is no watcher.
func WatchDoubleTapCmd(onTrigger func()) (stop func()) {
	return func() {}
}
