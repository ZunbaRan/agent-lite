package sandboxrun

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultSRTPackageSpec pins the vetted `@anthropic-ai/sandbox-runtime` release
// provisioned by `agent-lite serve --install-sandbox` and Linux deployment scripts.
const DefaultSRTPackageSpec = "@anthropic-ai/sandbox-runtime@0.0.84"

//go:embed srt_worker.mjs
var embeddedSRTWorkerMJS []byte

// InstallStatus summarizes the server host's hybrid sandbox toolchain status.
type InstallStatus struct {
	Platform        string   `json:"platform"`
	RuntimeDir      string   `json:"runtime_dir"`
	NodePath        string   `json:"node_path,omitempty"`
	NPMPath         string   `json:"npm_path,omitempty"`
	SRTModulePath   string   `json:"srt_module_path,omitempty"`
	BwrapPath       string   `json:"bwrap_path,omitempty"`
	SocatPath       string   `json:"socat_path,omitempty"`
	RipgrepPath     string   `json:"ripgrep_path,omitempty"`
	ActiveDriver    string   `json:"active_driver,omitempty"`
	AppArmorBlocked bool     `json:"apparmor_blocked,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

// InstallSRTRuntime provisions `@anthropic-ai/sandbox-runtime` inside
// `<dataDir>/sandbox-runtime` (isolated 0700 directory never mounted into
// tenant sandboxes), checks Linux kernel/tool prerequisites (`bwrap`, `socat`,
// `rg`, AppArmor userns sysctl), and runs `Select` + `SelfTest`.
func InstallSRTRuntime(ctx context.Context, dataDir string, packageSpec string, logf func(string, ...any)) (InstallStatus, error) {
	if strings.TrimSpace(dataDir) == "" {
		return InstallStatus{}, errors.New("sandboxrun: dataDir is required")
	}
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return InstallStatus{}, err
	}
	rtDir := filepath.Join(absData, "sandbox-runtime")
	st := InspectHostToolchain(absData)
	st.RuntimeDir = rtDir

	if st.NodePath == "" || st.NPMPath == "" {
		return st, errors.New("node and npm are required to install @anthropic-ai/sandbox-runtime (on Linux run scripts/setup-linux-server.sh or install nodejs + npm)")
	}
	if runtime.GOOS == "linux" {
		var missing []string
		if st.BwrapPath == "" {
			missing = append(missing, "bubblewrap (bwrap)")
		}
		if st.SocatPath == "" {
			missing = append(missing, "socat")
		}
		if len(missing) > 0 {
			st.Warnings = append(st.Warnings, "missing Linux OS packages required by srt: "+strings.Join(missing, ", ")+" (e.g. `apt-get install -y bubblewrap socat ripgrep`)")
		}
		if st.AppArmorBlocked {
			st.Warnings = append(st.Warnings, linuxAppArmorRemediationHint())
		}
	}

	if err := os.MkdirAll(rtDir, 0o700); err != nil {
		return st, fmt.Errorf("create %s: %w", rtDir, err)
	}
	pkgJSON := filepath.Join(rtDir, "package.json")
	if _, err := os.Stat(pkgJSON); os.IsNotExist(err) {
		if werr := os.WriteFile(pkgJSON, []byte("{\n  \"name\": \"agent-lite-sandbox-runtime\",\n  \"private\": true\n}\n"), 0o600); werr != nil {
			return st, werr
		}
	}
	spec := strings.TrimSpace(packageSpec)
	if spec == "" {
		spec = DefaultSRTPackageSpec
	}
	if logf != nil {
		logf("installing %s into %s …", spec, rtDir)
	}
	iCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(iCtx, st.NPMPath, "install", "--prefix", rtDir, "--no-audit", "--no-fund", "--loglevel=error", spec)
	cmd.Dir = rtDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return st, fmt.Errorf("npm install %s failed: %w\n%s", spec, err, strings.TrimSpace(string(out)))
	}

	modPath := ResolveSRTModuleIndex(absData)
	st.SRTModulePath = modPath
	if modPath == "" {
		return st, errors.New("npm install succeeded, but @anthropic-ai/sandbox-runtime/dist/index.js was not found")
	}

	drv, err := SelectInDir(ctx, absData, "srt")
	if err != nil {
		return st, err
	}
	if c, ok := drv.(Closer); ok {
		_ = c.Close()
	}
	st.ActiveDriver = drv.Name()
	return st, nil
}

// InspectHostToolchain probes the current server machine for Node, npm,
// `@anthropic-ai/sandbox-runtime`, `bwrap`, `socat`, `rg`, and Ubuntu 24.04+
// AppArmor user-namespace restrictions.
func InspectHostToolchain(dataDir string) InstallStatus {
	st := InstallStatus{
		Platform:   runtime.GOOS + "/" + runtime.GOARCH,
		RuntimeDir: filepath.Join(dataDir, "sandbox-runtime"),
	}
	if p, err := exec.LookPath("node"); err == nil {
		st.NodePath = p
	}
	if p, err := exec.LookPath("npm"); err == nil {
		st.NPMPath = p
	}
	if p, err := exec.LookPath("bwrap"); err == nil {
		st.BwrapPath = p
	}
	if p, err := exec.LookPath("socat"); err == nil {
		st.SocatPath = p
	}
	if p, err := exec.LookPath("rg"); err == nil {
		st.RipgrepPath = p
	}
	st.SRTModulePath = ResolveSRTModuleIndex(dataDir)
	if runtime.GOOS == "linux" {
		st.AppArmorBlocked = isLinuxAppArmorRestrictingUserns() && !probeLinuxBwrapUserns(st.BwrapPath)
	}
	return st
}

// ResolveSRTModuleIndex locates `@anthropic-ai/sandbox-runtime/dist/index.js`
// from explicit env override, server-managed `<dataDir>/sandbox-runtime`,
// `srt` binary symlink target on PATH, or standard global npm directories.
func ResolveSRTModuleIndex(dataDir string) string {
	var candidates []string

	if envMod := strings.TrimSpace(os.Getenv("AGENT_LITE_SRT_MODULE")); envMod != "" {
		if strings.HasSuffix(envMod, ".js") {
			candidates = append(candidates, envMod)
		} else {
			candidates = append(candidates,
				filepath.Join(envMod, "dist", "index.js"),
				filepath.Join(envMod, "node_modules", "@anthropic-ai", "sandbox-runtime", "dist", "index.js"),
			)
		}
	}
	if strings.TrimSpace(dataDir) != "" {
		candidates = append(candidates,
			filepath.Join(dataDir, "sandbox-runtime", "node_modules", "@anthropic-ai", "sandbox-runtime", "dist", "index.js"),
		)
	}
	if srtBin, err := exec.LookPath("srt"); err == nil && srtBin != "" {
		if realBin, rerr := filepath.EvalSymlinks(srtBin); rerr == nil {
			// Global npm links `bin/srt -> ../lib/node_modules/@anthropic-ai/sandbox-runtime/dist/cli.js`
			binDir := filepath.Dir(realBin)
			candidates = append(candidates,
				filepath.Join(binDir, "index.js"),
				filepath.Join(filepath.Dir(binDir), "dist", "index.js"),
			)
		}
	}
	candidates = append(candidates,
		"/usr/local/lib/node_modules/@anthropic-ai/sandbox-runtime/dist/index.js",
		"/usr/lib/node_modules/@anthropic-ai/sandbox-runtime/dist/index.js",
		"/opt/homebrew/lib/node_modules/@anthropic-ai/sandbox-runtime/dist/index.js",
	)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".npm-global", "lib", "node_modules", "@anthropic-ai", "sandbox-runtime", "dist", "index.js"),
			filepath.Join(home, ".local", "lib", "node_modules", "@anthropic-ai", "sandbox-runtime", "dist", "index.js"),
		)
	}

	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			if abs, aerr := filepath.Abs(c); aerr == nil {
				return abs
			}
			return c
		}
	}
	return ""
}

func fileURLFromPath(absPath string) string {
	slash := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{Scheme: "file", Path: slash}
	return u.String()
}

// ==================== Hybrid Go + Node `srtSidecarDriver` ====================

type srtSidecarDriver struct {
	dataDir    string
	nodeBin    string
	modulePath string
	workerPath string
	workDir    string
	ownsDir    bool

	mu           sync.Mutex
	strictWorker *srtWorkerProc
	publicWorker *srtWorkerProc
	closed       bool
}

func newSRTSidecarDriver(dataDir string) (*srtSidecarDriver, error) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		return nil, errors.New("node runtime not found on PATH")
	}
	modPath := ResolveSRTModuleIndex(dataDir)
	if modPath == "" {
		return nil, errors.New("@anthropic-ai/sandbox-runtime not installed (run `agent-lite serve --install-sandbox` or `npm install -g @anthropic-ai/sandbox-runtime`)")
	}

	var hostDir string
	ownsDir := false
	if strings.TrimSpace(dataDir) != "" {
		hostDir = filepath.Join(dataDir, "sandbox-runtime")
		if err := os.MkdirAll(hostDir, 0o700); err != nil {
			return nil, err
		}
	} else {
		tmp, terr := os.MkdirTemp("", "agentlite-srt-sidecar-*")
		if terr != nil {
			return nil, terr
		}
		hostDir = tmp
		ownsDir = true
	}
	workerScript := filepath.Join(hostDir, "srt_worker.mjs")
	if err := os.WriteFile(workerScript, embeddedSRTWorkerMJS, 0o600); err != nil {
		if ownsDir {
			_ = os.RemoveAll(hostDir)
		}
		return nil, err
	}
	return &srtSidecarDriver{
		dataDir:    dataDir,
		nodeBin:    nodeBin,
		modulePath: modPath,
		workerPath: workerScript,
		workDir:    hostDir,
		ownsDir:    ownsDir,
	}, nil
}

func (d *srtSidecarDriver) Name() string { return "srt" }

func (d *srtSidecarDriver) Command(ctx context.Context, spec Spec, shellCmd string) (*exec.Cmd, func(), error) {
	// Fallback shim if a caller directly wants an *exec.Cmd; normal execution
	// uses DirectRunner.Run against the warm persistent Node sidecar.
	cli := &srtDriver{}
	return cli.Command(ctx, spec, shellCmd)
}

func (d *srtSidecarDriver) getWorker(ctx context.Context, publicMode bool) (*srtWorkerProc, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, errors.New("sandboxrun: srt sidecar driver is closed")
	}
	slot := &d.strictWorker
	mode := "strict"
	if publicMode {
		slot = &d.publicWorker
		mode = "public"
	}
	if *slot != nil && (*slot).alive() {
		return *slot, nil
	}
	if *slot != nil {
		_ = (*slot).close()
		*slot = nil
	}
	w, err := startSRTWorkerProc(ctx, d.nodeBin, d.workerPath, d.modulePath, mode, d.workDir)
	if err != nil {
		return nil, err
	}
	*slot = w
	return w, nil
}

func (d *srtSidecarDriver) Run(ctx context.Context, spec Spec, shellCmd string) (string, int, error) {
	publicMode := !spec.DisableNetwork && len(spec.AllowedDomains) == 0 && spec.ProxyPort > 0
	// Also use publicMode when DisableNetwork is false and AllowedDomains is empty
	// even if Go skipped starting a redundant Go proxy for SRT.
	if !spec.DisableNetwork && len(spec.AllowedDomains) == 0 {
		// Note: SelfTest runs with ProxyPort == 0 and DisableNetwork == true (airgapped).
		if spec.ProxyPort > 0 || !spec.Airgapped {
			publicMode = !spec.DisableNetwork
		}
	}
	if spec.DisableNetwork {
		publicMode = false
	}

	w, err := d.getWorker(ctx, publicMode)
	if err != nil {
		return "", -1, err
	}
	bashBin, berr := exec.LookPath("bash")
	if berr != nil {
		bashBin = "/bin/bash"
	}
	timeoutMs := int(defaultBashTimeout / time.Millisecond)
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 {
			timeoutMs = int(rem / time.Millisecond)
			if timeoutMs < 1000 {
				timeoutMs = 1000
			}
		}
	}
	req := srtRPCRequest{
		Type:           "exec",
		Command:        shellCmd,
		BashBin:        bashBin,
		Cwd:            spec.Cwd,
		ReadWrite:      dedupCleanPaths(spec.ReadWrite),
		ReadOnly:       dedupCleanPaths(spec.ReadOnly),
		Denied:         dedupCleanPaths(spec.Denied),
		DeniedGlobs:    spec.DeniedGlobs,
		Env:            spec.Env,
		AllowedDomains: spec.AllowedDomains,
		DisableNetwork: spec.DisableNetwork,
		TimeoutMs:      timeoutMs,
		MaxBytes:       maxOutputBytes + 4096,
	}
	resp, err := w.exec(ctx, req)
	if err != nil {
		return "", -1, err
	}
	if !resp.OK {
		return resp.Output, -1, errors.New(resp.Error)
	}
	if resp.TimedOut {
		return resp.Output, 124, context.DeadlineExceeded
	}
	if resp.ExitCode != 0 && resp.Error != "" {
		return resp.Output, resp.ExitCode, errors.New(resp.Error)
	}
	return resp.Output, resp.ExitCode, nil
}

func (d *srtSidecarDriver) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	sw := d.strictWorker
	pw := d.publicWorker
	d.strictWorker = nil
	d.publicWorker = nil
	owns := d.ownsDir
	dir := d.workDir
	d.mu.Unlock()

	if sw != nil {
		_ = sw.close()
	}
	if pw != nil {
		_ = pw.close()
	}
	if owns && dir != "" {
		_ = os.RemoveAll(dir)
	}
	return nil
}

// ==================== Node Worker Process Wire Client ====================

type srtRPCRequest struct {
	ID             string   `json:"id"`
	Type           string   `json:"type"`
	TargetID       string   `json:"targetId,omitempty"`
	Command        string   `json:"command,omitempty"`
	BashBin        string   `json:"bashBin,omitempty"`
	Cwd            string   `json:"cwd,omitempty"`
	ReadWrite      []string `json:"readWrite,omitempty"`
	ReadOnly       []string `json:"readOnly,omitempty"`
	Denied         []string `json:"denied,omitempty"`
	DeniedGlobs    []string `json:"deniedGlobs,omitempty"`
	Env            []string `json:"env,omitempty"`
	AllowedDomains []string `json:"allowedDomains,omitempty"`
	DisableNetwork bool     `json:"disableNetwork,omitempty"`
	TimeoutMs      int      `json:"timeoutMs,omitempty"`
	MaxBytes       int      `json:"maxBytes,omitempty"`
}

type srtRPCFrame struct {
	ID       string   `json:"id,omitempty"`
	Type     string   `json:"type"`
	OK       bool     `json:"ok"`
	Output   string   `json:"output,omitempty"`
	ExitCode int      `json:"exitCode,omitempty"`
	TimedOut bool     `json:"timedOut,omitempty"`
	Error    string   `json:"error,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

type srtWorkerProc struct {
	cmd        *exec.Cmd
	lifeCancel context.CancelFunc
	stdin      io.WriteCloser
	seq        atomic.Uint64

	writeMu sync.Mutex
	mu      sync.Mutex
	pending map[string]chan srtRPCFrame
	dead    bool
	deadErr error
	doneCh  chan struct{}
}

func startSRTWorkerProc(ctx context.Context, nodeBin, workerPath, modulePath, mode, workDir string) (*srtWorkerProc, error) {
	modURL := fileURLFromPath(modulePath)
	// Use a dedicated worker-lifetime context (NOT the short-lived per-call ctx)
	// so `exec.CommandContext` permits `configureProcessGroup`'s `cmd.Cancel`
	// while keeping the warm sidecar alive across requests.
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(lifeCtx, nodeBin, workerPath, modURL, mode)
	cmd.Dir = workDir
	// Scrub host secrets from the Node sidecar supervisor environment as well;
	// keep only PATH, HOME, TMPDIR, LANG, and SRT container flags.
	home, _ := os.UserHomeDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + os.TempDir(),
		"LANG=en_US.UTF-8",
		"NODE_NO_WARNINGS=1",
	}
	if v := os.Getenv("AGENT_LITE_SRT_WEAKER_NESTED"); v != "" {
		env = append(env, "AGENT_LITE_SRT_WEAKER_NESTED="+v)
	}
	cmd.Env = env
	configureProcessGroup(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		lifeCancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		lifeCancel()
		return nil, err
	}
	var stderrBuf limitedBuffer
	stderrBuf.max = 16 << 10
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		lifeCancel()
		return nil, err
	}

	w := &srtWorkerProc{
		cmd:        cmd,
		lifeCancel: lifeCancel,
		stdin:      stdin,
		pending:    map[string]chan srtRPCFrame{},
		doneCh:     make(chan struct{}),
	}
	readyCh := make(chan srtRPCFrame, 1)

	go func() {
		defer close(w.doneCh)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		sentReady := false
		for sc.Scan() {
			var f srtRPCFrame
			if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
				continue
			}
			if f.Type == "ready" && !sentReady {
				sentReady = true
				readyCh <- f
				continue
			}
			if f.ID != "" {
				w.mu.Lock()
				ch := w.pending[f.ID]
				delete(w.pending, f.ID)
				w.mu.Unlock()
				if ch != nil {
					ch <- f
				}
			}
		}
		waitErr := cmd.Wait()
		errText := strings.TrimSpace(stderrBuf.String())
		if errText == "" && waitErr != nil {
			errText = waitErr.Error()
		}
		if errText == "" {
			errText = "srt sidecar worker exited unexpectedly"
		}
		w.mu.Lock()
		w.dead = true
		w.deadErr = errors.New(errText)
		pending := w.pending
		w.pending = map[string]chan srtRPCFrame{}
		w.mu.Unlock()
		if !sentReady {
			readyCh <- srtRPCFrame{Type: "ready", OK: false, Error: errText}
		}
		for _, ch := range pending {
			ch <- srtRPCFrame{OK: false, Error: errText}
		}
	}()

	bootCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case rf := <-readyCh:
		if !rf.OK {
			_ = w.close()
			return nil, fmt.Errorf("srt sidecar init failed: %s", rf.Error)
		}
		return w, nil
	case <-bootCtx.Done():
		_ = w.close()
		return nil, fmt.Errorf("srt sidecar init timed out: %w (%s)", bootCtx.Err(), strings.TrimSpace(stderrBuf.String()))
	}
}

func (w *srtWorkerProc) alive() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.dead
}

func (w *srtWorkerProc) sendRaw(req srtRPCRequest) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	_, err = w.stdin.Write(raw)
	return err
}

func (w *srtWorkerProc) exec(ctx context.Context, req srtRPCRequest) (srtRPCFrame, error) {
	id := fmt.Sprintf("r-%d", w.seq.Add(1))
	req.ID = id
	ch := make(chan srtRPCFrame, 1)

	w.mu.Lock()
	if w.dead {
		err := w.deadErr
		w.mu.Unlock()
		return srtRPCFrame{}, err
	}
	w.pending[id] = ch
	w.mu.Unlock()

	if err := w.sendRaw(req); err != nil {
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		return srtRPCFrame{}, err
	}

	select {
	case resp := <-ch:
		return resp, nil
	case <-ctx.Done():
		_ = w.sendRaw(srtRPCRequest{Type: "cancel", TargetID: id})
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		return srtRPCFrame{}, ctx.Err()
	}
}

func (w *srtWorkerProc) close() error {
	if w == nil {
		return nil
	}
	_ = w.sendRaw(srtRPCRequest{ID: "bye", Type: "shutdown"})
	_ = w.stdin.Close()
	select {
	case <-w.doneCh:
	case <-time.After(1500 * time.Millisecond):
		if w.lifeCancel != nil {
			w.lifeCancel()
		}
		if w.cmd != nil && w.cmd.Cancel != nil {
			_ = w.cmd.Cancel()
		} else if w.cmd != nil && w.cmd.Process != nil {
			_ = w.cmd.Process.Kill()
		}
		<-w.doneCh
	}
	if w.lifeCancel != nil {
		w.lifeCancel()
	}
	return nil
}

// ==================== Linux Kernel / AppArmor Diagnostics ====================

func isLinuxAppArmorRestrictingUserns() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	raw, err := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == "1"
}

func probeLinuxBwrapUserns(bwrapBin string) bool {
	if runtime.GOOS != "linux" || bwrapBin == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bwrapBin, "--unshare-user", "--ro-bind", "/", "/", "true")
	return cmd.Run() == nil
}

func linuxAppArmorRemediationHint() string {
	return "Ubuntu 24.04+ AppArmor blocks unprivileged user namespaces (`kernel.apparmor_restrict_unprivileged_userns=1`); run `sudo ./scripts/setup-linux-server.sh` to install `/etc/apparmor.d/bwrap` or allow userns for bwrap"
}
