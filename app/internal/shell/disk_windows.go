//go:build windows

package shell

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// diskVolumeUsage returns the size of the volume path is on and what the user
// may still write to it. "/" and "" mean the system drive.
func diskVolumeUsage(path string) (total, free uint64, ok bool) {
	if path == "" || path == "/" || path == `\` {
		path = systemDriveRoot()
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, nil); err != nil {
		return 0, 0, false
	}
	return total, free, true
}

func systemDriveRoot() string {
	if drive := strings.TrimRight(strings.TrimSpace(os.Getenv("SystemDrive")), `\/`); drive != "" {
		return drive + `\`
	}
	return `C:\`
}
