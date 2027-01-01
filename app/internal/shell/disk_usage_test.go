package shell

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestDiskVolumeUsage(t *testing.T) {
	dir := t.TempDir()
	total, free, ok := diskVolumeUsage(dir)
	switch runtime.GOOS {
	case "darwin", "linux", "windows":
		if !ok {
			t.Fatalf("expected diskVolumeUsage(%q) ok=true on %s", dir, runtime.GOOS)
		}
		if total == 0 || free > total {
			t.Fatalf("unexpected diskVolumeUsage(%q): total=%d free=%d", dir, total, free)
		}
	}
	if _, _, rootOK := diskVolumeUsage("/"); rootOK != ok {
		t.Fatalf("diskVolumeUsage(%q) ok=%v, want %v", "/", rootOK, ok)
	}
	if _, _, badOK := diskVolumeUsage(filepath.Join(dir, "does-not-exist")); badOK {
		t.Fatalf("expected diskVolumeUsage on missing path to return ok=false")
	}
}
