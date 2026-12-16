package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// The installer owns the verified version directory. Execute the resolved
// absolute path, never a PATH lookup or an unresolved link from the manifest.
func executable(dir, rel string) (string, error) {
	if dir == "" || rel == "." || !fs.ValidPath(rel) || !filepath.IsLocal(rel) ||
		strings.Contains(rel, "..") || strings.ContainsAny(rel, "\\:\x00") {
		return "", errors.New("unsafe sidecar executable path")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", err
	}
	within, err := filepath.Rel(root, path)
	if err != nil || within == "." || !filepath.IsLocal(within) {
		return "", errors.New("sidecar executable escapes module directory")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	// Require an explicit .exe on Windows so os/exec cannot select a
	// different file by appending a host PATHEXT suffix.
	executable := info.Mode().Perm()&0111 != 0
	if runtime.GOOS == "windows" {
		executable = strings.EqualFold(filepath.Ext(path), ".exe")
	}
	if !info.Mode().IsRegular() || !executable {
		return "", errors.New("sidecar must be a regular executable file")
	}
	return path, nil
}

type initFrame struct {
	ModuleID     string `json:"module_id"`
	DataDir      string `json:"data_dir"`
	HostURL      string `json:"host_url"`
	ModuleToken  string `json:"module_token"`
	ReverseToken string `json:"reverse_token"`
}

// A non-nil process means a child actually started, even on handshake
// failure. Preflight errors do not consume the crash budget.
func (m *module) launch(ctx context.Context, spec LaunchSpec) (*process, error) {
	path, err := executable(spec.ModuleDir, spec.ExecutableRel)
	if err != nil {
		return nil, err
	}
	if spec.DataDir == "" {
		return nil, errors.New("missing sidecar data directory")
	}
	data, err := filepath.Abs(spec.DataDir)
	if err != nil {
		return nil, err
	}
	tmp := filepath.Join(data, "tmp")
	for _, dir := range []string{data, tmp} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		fi, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			return nil, errors.New("unsafe sidecar data directory")
		}
	}

	var secret [32]byte
	if _, err = rand.Read(secret[:]); err != nil {
		return nil, err
	}
	p := &process{token: hex.EncodeToString(secret[:]), done: make(chan struct{}), idle: spec.IdleTimeout}
	frame, err := json.Marshal(initFrame{spec.ModuleID, data, spec.HostGatewayURL, spec.ModuleToken, p.token})
	if err != nil {
		return nil, err
	}
	// The startup deadline must not own the lifetime of a shared process.
	// os/exec copies the frame asynchronously and closes stdin at EOF.
	cmd := exec.CommandContext(context.Background(), path)
	cmd.Dir = spec.ModuleDir
	cmd.Stdin = bytes.NewReader(append(frame, '\n'))
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Env = []string{
		"PATH=" + systemPath, "HOME=" + data, "TMPDIR=" + tmp,
		"AGENTLITE_MODULE_ID=" + spec.ModuleID,
		"AGENTLITE_DATA_DIR=" + data,
		"AGENTLITE_HOST_URL=" + spec.HostGatewayURL,
		"AGENTLITE_MODULE_TOKEN=" + spec.ModuleToken,
		"AGENTLITE_REVERSE_TOKEN=" + p.token,
	}
	configureProcess(cmd)
	// Own the read end independently of cmd.Wait, even when descendants
	// inherit stdout. Never forward sidecar logs or secrets to the host.
	out, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = w
	if err = ctx.Err(); err == nil {
		err = cmd.Start()
	}
	w.Close()
	if err != nil {
		out.Close()
		return nil, err
	}
	p.child = cmd.Process
	go func() {
		p.waitErr = cmd.Wait()
		// Also reap descendants left by an unexpected or cooperative exit.
		signalGroup(p.child, true)
		out.Close()
		close(p.done)
		m.mu.Lock()
		m.exited(p)
		m.mu.Unlock()
	}()

	ready := make(chan int, 1)
	go func() {
		ready <- readPort(out)
		// A chatty sidecar must never block on a full stdout pipe.
		io.Copy(io.Discard, out)
	}()
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case <-p.done:
		return p, p.exitError()
	case port := <-ready:
		if port == 0 {
			err = errors.New("invalid or missing sidecar http-v1 handshake")
		} else {
			p.port = port
			p.endpoint = fmt.Sprintf("http://127.0.0.1:%d", port)
			err = p.health(ctx)
		}
	}
	if err != nil {
		select {
		case <-p.done:
		default:
			signalGroup(p.child, true)
			<-p.done
		}
		return p, err
	}
	return p, nil
}

func readPort(out io.Reader) int {
	scanner := bufio.NewScanner(out)
	for i := 0; i < 64 && scanner.Scan(); i++ {
		var h struct {
			Ready    bool   `json:"ready"`
			Port     int    `json:"port"`
			Protocol string `json:"protocol"`
		}
		if !json.Valid(scanner.Bytes()) {
			continue
		}
		if json.Unmarshal(scanner.Bytes(), &h) != nil || !h.Ready || h.Protocol != "http-v1" || h.Port < 1 || h.Port > 65535 {
			return 0
		}
		return h.Port
	}
	return 0
}
