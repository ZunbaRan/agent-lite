package shell

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestDiskVolumeUsage(t *testing.T) {
	dir := t.TempDir()
	total, free, ok := diskVolumeUsage(dir)
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if !ok {
			t.Fatalf("expected diskVolumeUsage(%q) ok=true on %s", dir, runtime.GOOS)
		}
		if total == 0 || free > total {
			t.Fatalf("unexpected diskVolumeUsage(%q): total=%d free=%d", dir, total, free)
		}
	}
	if _, _, badOK := diskVolumeUsage(filepath.Join(dir, "does-not-exist")); badOK {
		t.Fatalf("expected diskVolumeUsage on missing path to return ok=false")
	}
}
