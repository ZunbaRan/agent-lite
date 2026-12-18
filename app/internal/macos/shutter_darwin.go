//go:build darwin

package macos

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

var shutterFileMu sync.Mutex

func ensureShutterWAVFile() (string, error) {
	shutterFileMu.Lock()
	defer shutterFileMu.Unlock()

	target := filepath.Join(os.TempDir(), "agent-lite-shutter-v1.wav")
	wav := SynthesizeShutterWAV()
	if info, err := os.Stat(target); err == nil && info.Size() == int64(len(wav)) {
		return target, nil
	}

	tmp := fmt.Sprintf("%s.tmp-%d", target, os.Getpid())
	if err := os.WriteFile(tmp, wav, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return target, nil
}

// PlayShutterSound caches the synthesized 5-harmonic shutter WAV at
// os.TempDir()/agent-lite-shutter-v1.wav and plays it asynchronously via afplay.
func PlayShutterSound() {
	path, err := ensureShutterWAVFile()
	if err != nil || path == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "/usr/bin/afplay", "-v", "0.65", path).Run()
	}()
}
