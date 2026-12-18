//go:build !darwin

package macos

// PlayShutterSound is a no-op on non-darwin platforms.
func PlayShutterSound() {}
