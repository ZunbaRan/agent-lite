//go:build !darwin

package macos

// The types macos_darwin.go declares next to what fills them in.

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

type Frame struct {
	Number, PID, Layer int
	X, Y, W, H         float64
	HasName            bool
	Owner              string
	Name               string
}
