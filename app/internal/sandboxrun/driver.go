package sandboxrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Spec defines the filesystem, environment, and network confinement of a single
// sandboxed command invocation on `agent-lite serve`.
type Spec struct {
	Cwd              string
	ReadWrite        []string // canonical directories writable by the command
	ReadOnly         []string // canonical directories or files readable by the command
	Denied           []string // subpaths explicitly hidden/denied even inside ReadOnly/ReadWrite
	DeniedGlobs      []string // glob patterns denied for reads in SRT (e.g. "<dataDir>/server.db*")
	Env              []string // complete clean environment (never inherits host os.Environ())
	ProxyPort        int      // 0 = zero network; >0 = loopback port of the domain-filtering Proxy
	ProxySocket      string   // Linux Unix socket of the domain-filtering Proxy (bridged into --unshare-net)
	ProxyInternalURL string   // authenticated proxy URL inside Linux --unshare-net (127.0.0.1:3128)
	AllowedDomains   []string // explicit domain allowlist for SRT sidecar / CLI
	DisableNetwork   bool     // hard airgap flag
	Airgapped        bool     // true during SelfTest or explicit zero-network invocations
}

// Driver wraps command execution inside an OS-native kernel sandbox.
type Driver interface {
	Name() string // "srt" | "bwrap" | "seatbelt"
	Command(ctx context.Context, spec Spec, shellCmd string) (*exec.Cmd, func(), error)
}

// DirectRunner is optionally implemented by persistent hybrid sidecar drivers
// (such as `srtSidecarDriver` backed by Node.js `@anthropic-ai/sandbox-runtime`)
// that execute commands over a warm RPC bridge instead of spawning cold wrappers.
type DirectRunner interface {
	Run(ctx context.Context, spec Spec, shellCmd string) (output string, exitCode int, err error)
}

// Closer is optionally implemented by drivers holding persistent worker processes.
type Closer interface {
	Close() error
}

// CanonicalizeDir resolves symlinks on dir (requiring it to exist and NOT be a
// symlink itself at the leaf) so Seatbelt and Bubblewrap rules never grant a
// tenant-planted symlink target.
func CanonicalizeDir(dir string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || !filepath.IsAbs(clean) {
		return "", fmt.Errorf("sandboxrun: path %q must be absolute", dir)
	}
	fi, err := os.Lstat(clean)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("sandboxrun: symlinked directory grant refused: %s", clean)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

// Select chooses and self-tests an OS-native sandbox driver for the current host.
// prefer may be "" / "auto" ("srt"->bwrap on Linux; "seatbelt"->srt on macOS),
// "srt" / "hybrid" (Anthropic @anthropic-ai/sandbox-runtime persistent Node
// sidecar or CLI), "bwrap", or "seatbelt".
// It fails closed if no driver is available or if SelfTest fails.
func Select(ctx context.Context, prefer string) (Driver, error) {
	return SelectInDir(ctx, "", prefer)
}

// SelectInDir is like Select, also searching `<dataDir>/sandbox-runtime` for a
// server-managed `@anthropic-ai/sandbox-runtime` installation.
func SelectInDir(ctx context.Context, dataDir string, prefer string) (Driver, error) {
	prefer = strings.ToLower(strings.TrimSpace(prefer))
	if prefer == "auto" {
		prefer = ""
	}
	var candidates []Driver
	var buildErrs []string

	appendSRTCandidates := func() {
		if sidecar, serr := newSRTSidecarDriver(dataDir); serr == nil {
			candidates = append(candidates, sidecar)
		} else {
			buildErrs = append(buildErrs, "srt-sidecar: "+serr.Error())
		}
		if _, lerr := exec.LookPath("srt"); lerr == nil {
			candidates = append(candidates, &srtDriver{})
		}
	}

	switch prefer {
	case "seatbelt":
		candidates = []Driver{&seatbeltDriver{}}
	case "bwrap":
		candidates = []Driver{&bwrapDriver{}}
	case "srt", "hybrid":
		appendSRTCandidates()
	case "":
		switch runtime.GOOS {
		case "linux":
			// Linux is the primary server OS: prefer the hybrid Node
			// `@anthropic-ai/sandbox-runtime` sidecar (`bwrap` + `apply-seccomp`
			// BPF + `socat` HTTP/SOCKS5 bridge + violation store) first, then
			// fall back to native hardened `bwrap`.
			appendSRTCandidates()
			candidates = append(candidates, &bwrapDriver{})
		case "darwin":
			candidates = []Driver{&seatbeltDriver{}}
			appendSRTCandidates()
		default:
			return nil, fmt.Errorf("sandboxrun: no OS-native sandbox driver for GOOS=%s", runtime.GOOS)
		}
	default:
		return nil, fmt.Errorf("sandboxrun: unknown sandbox driver %q", prefer)
	}

	errs := append([]string(nil), buildErrs...)
	for _, d := range candidates {
		if err := SelfTest(ctx, d); err == nil {
			return d, nil
		} else {
			if c, ok := d.(Closer); ok {
				_ = c.Close()
			}
			errs = append(errs, fmt.Sprintf("%s: %v", d.Name(), err))
		}
	}
	if runtime.GOOS == "linux" && isLinuxAppArmorRestrictingUserns() {
		errs = append(errs, linuxAppArmorRemediationHint())
	}
	return nil, errors.New("sandboxrun: no working OS sandbox (" + strings.Join(errs, "; ") + ")")
}

// SelfTest verifies that d enforces cross-tenant read/write isolation and
// network confinement while permitting normal shell work inside the granted dir.
func SelfTest(ctx context.Context, d Driver) error {
	if d == nil {
		return errors.New("nil driver")
	}
	tCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	rawRoot, err := os.MkdirTemp("", "agentlite-sbx-selftest-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(rawRoot)
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		return err
	}

	tenantAWork := filepath.Join(root, "users", "u-aaaaaaaaaa", "envs", "e1", "work")
	tenantATmp := filepath.Join(root, "users", "u-aaaaaaaaaa", "envs", "e1", "tmp")
	tenantBDir := filepath.Join(root, "users", "u-bbbbbbbbbb")
	fakeDB := filepath.Join(root, "server.db")
	for _, dir := range []string{tenantAWork, tenantATmp, tenantBDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	tenantBSecret := filepath.Join(tenantBDir, "secret.txt")
	if err := os.WriteFile(tenantBSecret, []byte("TENANT_B_SECRET"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(fakeDB, []byte("SERVER_DB_SECRET"), 0o600); err != nil {
		return err
	}

	spec := Spec{
		Cwd:       tenantAWork,
		ReadWrite: []string{tenantAWork, tenantATmp},
		Denied:    []string{tenantBDir, fakeDB},
		Env: []string{
			"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
			"HOME=" + tenantAWork,
			"TMPDIR=" + tenantATmp,
		},
		ProxyPort:      0,
		DisableNetwork: true,
		Airgapped:      true,
	}

	// 1. Positive test: read + write inside tenantAWork must succeed.
	out, code, err := runOnce(tCtx, d, spec, `printf "sandbox-ok" > probe.txt && cat probe.txt`)
	if err != nil || code != 0 || strings.TrimSpace(out) != "sandbox-ok" {
		return fmt.Errorf("positive workspace read/write failed (code=%d err=%v out=%q)", code, err, out)
	}

	// 2. Negative test A: reading another tenant's secret file MUST fail.
	outB, codeB, _ := runOnce(tCtx, d, spec, fmt.Sprintf("cat %q", tenantBSecret))
	if codeB == 0 || strings.Contains(outB, "TENANT_B_SECRET") {
		return errors.New("cross-tenant read was NOT blocked by sandbox")
	}

	// 3. Negative test B: reading server.db MUST fail.
	outDB, codeDB, _ := runOnce(tCtx, d, spec, fmt.Sprintf("cat %q", fakeDB))
	if codeDB == 0 || strings.Contains(outDB, "SERVER_DB_SECRET") {
		return errors.New("server.db read was NOT blocked by sandbox")
	}

	// 4. Negative test C: direct loopback connection without proxy MUST fail.
	ln, lerr := net.Listen("tcp", "127.0.0.1:0")
	if lerr == nil {
		port := ln.Addr().(*net.TCPAddr).Port
		gotConn := make(chan struct{}, 1)
		go func() {
			if c, aerr := ln.Accept(); aerr == nil {
				_ = c.Close()
				select {
				case gotConn <- struct{}{}:
				default:
				}
			}
		}()
		_, _, _ = runOnce(tCtx, d, spec, fmt.Sprintf("(exec 3<>/dev/tcp/127.0.0.1/%d) 2>/dev/null", port))
		_ = ln.Close()
		select {
		case <-gotConn:
			return errors.New("unauthorized loopback TCP connection was NOT blocked by sandbox")
		default:
		}
	}

	return nil
}

func runOnce(ctx context.Context, d Driver, spec Spec, script string) (string, int, error) {
	if dr, ok := d.(DirectRunner); ok {
		return dr.Run(ctx, spec, script)
	}
	cmd, cleanup, err := d.Command(ctx, spec, script)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return "", -1, err
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return buf.String(), code, err
}

// ==================== 1. macOS Seatbelt Driver (`sandbox-exec`) ====================

type seatbeltDriver struct{}

func (d *seatbeltDriver) Name() string { return "seatbelt" }

func (d *seatbeltDriver) Command(ctx context.Context, spec Spec, shellCmd string) (*exec.Cmd, func(), error) {
	if runtime.GOOS != "darwin" {
		return nil, nil, errors.New("seatbelt requires darwin")
	}
	const sbBin = "/usr/bin/sandbox-exec"
	if _, err := os.Stat(sbBin); err != nil {
		return nil, nil, err
	}
	bashBin, err := exec.LookPath("bash")
	if err != nil {
		bashBin = "/bin/bash"
	}

	rwDirs := dedupCleanPaths(spec.ReadWrite)
	roDirs := dedupCleanPaths(append(append([]string{}, spec.ReadOnly...), defaultMacToolchainReadDirs()...))
	denyDirs := dedupCleanPaths(spec.Denied)
	ancestors := ancestorMetadataPaths(append(append([]string{}, rwDirs...), roDirs...))

	profile, params := buildParameterizedSeatbelt(rwDirs, roDirs, denyDirs, ancestors, spec.ProxyPort)
	args := make([]string, 0, 2+len(params)*2+3)
	args = append(args, "-p", profile)
	for _, kv := range params {
		args = append(args, "-D", kv)
	}
	args = append(args, bashBin, "--noprofile", "--norc", "-c", shellCmd)

	cmd := exec.CommandContext(ctx, sbBin, args...)
	cmd.Dir = spec.Cwd
	cmd.Env = spec.Env
	configureProcessGroup(cmd)
	return cmd, nil, nil
}

func defaultMacToolchainReadDirs() []string {
	candidates := []string{
		"/opt/homebrew/bin", "/opt/homebrew/lib", "/opt/homebrew/share", "/opt/homebrew/Cellar", "/opt/homebrew/opt",
		"/usr/local/bin", "/usr/local/lib", "/usr/local/share", "/usr/local/Cellar", "/usr/local/opt", "/usr/local/go",
	}
	var out []string
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			if real, rerr := filepath.EvalSymlinks(c); rerr == nil {
				out = append(out, real)
			}
		}
	}
	return out
}

func ancestorMetadataPaths(paths []string) []string {
	seen := map[string]bool{"/": true}
	var out []string
	for _, p := range paths {
		cur := filepath.Clean(p)
		for {
			parent := filepath.Dir(cur)
			if parent == cur || parent == "." || seen[parent] {
				break
			}
			seen[parent] = true
			out = append(out, parent)
			cur = parent
		}
	}
	sort.Strings(out)
	return out
}

func dedupCleanPaths(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		p = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(p, "\x00", ""), "\n", ""), "\r", "")
		if eval, err := filepath.EvalSymlinks(p); err == nil {
			p = eval
		}
		p = filepath.Clean(p)
		if p == "" || p == "/" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// buildParameterizedSeatbelt constructs a strict `(deny default)` Seatbelt SBPL
// policy inspired by Anthropic's sandbox-runtime, passing every filesystem path
// via `-D KEY=VAL` `(param "KEY")` so path characters can never inject SBPL.
func buildParameterizedSeatbelt(rw, ro, deny, ancestors []string, proxyPort int) (string, []string) {
	var b strings.Builder
	var params []string

	b.WriteString("(version 1)\n(deny default)\n\n")
	b.WriteString("(allow process-exec)\n(allow process-fork)\n")
	b.WriteString("(allow signal (target same-sandbox))\n")
	b.WriteString("(allow process-info* (target same-sandbox))\n\n")

	b.WriteString(`(allow sysctl-read
  (sysctl-name-prefix "hw.")
  (sysctl-name-prefix "kern.os")
  (sysctl-name "kern.argmax")
  (sysctl-name "kern.hostname")
  (sysctl-name "kern.maxfilesperproc")
  (sysctl-name "kern.ngroups")
  (sysctl-name "kern.version")
  (sysctl-name "kern.usrstack64")
  (sysctl-name "sysctl.proc_cputype")
  (sysctl-name "vm.loadavg"))
`)

	// Strict mach-lookup: NO com.apple.securityd (Keychain), NO launchservicesd, NO pasteboard.
	b.WriteString(`(allow mach-lookup
  (global-name "com.apple.system.opendirectoryd.libinfo")
  (global-name "com.apple.system.opendirectoryd.membership")
  (global-name "com.apple.system.notification_center")
  (global-name "com.apple.system.logger")
  (global-name "com.apple.logd")
  (global-name "com.apple.trustd.agent")
  (global-name "com.apple.bsd.dirhelper"))
(allow ipc-posix-shm-read-data (ipc-posix-name "apple.shm.notification_center"))
`)

	b.WriteString(`(allow file-read*
  (literal "/")
  (subpath "/bin") (subpath "/sbin")
  (subpath "/usr/bin") (subpath "/usr/sbin") (subpath "/usr/lib")
  (subpath "/usr/libexec") (subpath "/usr/share")
  (subpath "/System/Library") (subpath "/System/Cryptexes")
  (subpath "/System/Volumes/Preboot/Cryptexes")
  (subpath "/Library/Apple") (subpath "/Library/Developer/CommandLineTools")
  (subpath "/private/etc/ssl") (literal "/private/etc/localtime")
  (literal "/private/etc/hosts") (literal "/private/etc/resolv.conf")
  (subpath "/private/var/db/timezone") (subpath "/private/var/select")
  (literal "/private/var/db/xcode_select_link")
  (literal "/dev/random") (literal "/dev/urandom") (literal "/dev/dtracehelper"))
(allow file-read* file-write-data file-ioctl
  (literal "/dev/null") (literal "/dev/zero") (subpath "/dev/fd")
  (literal "/dev/stdin") (literal "/dev/stdout") (literal "/dev/stderr"))
(allow file-map-executable
  (subpath "/bin") (subpath "/sbin") (subpath "/usr") (subpath "/System")
  (subpath "/Library/Apple") (subpath "/Library/Developer/CommandLineTools"))
(allow file-read-metadata
  (literal "/var") (literal "/tmp") (literal "/etc") (literal "/private")
  (literal "/private/var") (literal "/private/etc") (literal "/usr")
  (literal "/Library") (literal "/System") (literal "/dev") (literal "/opt"))
`)

	for i, anc := range ancestors {
		key := fmt.Sprintf("ANC_%d", i)
		params = append(params, key+"="+anc)
		fmt.Fprintf(&b, "(allow file-read-metadata (literal (param %q)))\n", key)
	}
	for i, p := range ro {
		key := fmt.Sprintf("RO_%d", i)
		params = append(params, key+"="+p)
		fmt.Fprintf(&b, "(allow file-read* file-map-executable (subpath (param %q)))\n", key)
	}
	for i, p := range rw {
		key := fmt.Sprintf("RW_%d", i)
		params = append(params, key+"="+p)
		fmt.Fprintf(&b, "(allow file-read* file-write* file-map-executable (subpath (param %q)))\n", key)
	}
	for i, p := range deny {
		key := fmt.Sprintf("DENY_%d", i)
		params = append(params, key+"="+p)
		fmt.Fprintf(&b, "(deny file-read* file-write* (subpath (param %q)))\n", key)
	}
	b.WriteString("(deny file-write-setugid)\n")
	b.WriteString("(deny network*)\n")
	if proxyPort > 0 {
		fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:%d\"))\n", proxyPort)
	}
	return b.String(), params
}

// ==================== 2. Linux Bubblewrap Driver (`bwrap`) ====================

var bwrapDisableUsernsCache sync.Map // bwrapPath -> bool

func canBwrapDisableUserns(bwrapBin string) bool {
	if v, ok := bwrapDisableUsernsCache.Load(bwrapBin); ok {
		return v.(bool)
	}
	pCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ok := exec.CommandContext(pCtx, bwrapBin, "--unshare-user", "--disable-userns", "--ro-bind", "/", "/", "true").Run() == nil
	bwrapDisableUsernsCache.Store(bwrapBin, ok)
	return ok
}

type bwrapDriver struct{}

func (d *bwrapDriver) Name() string { return "bwrap" }

func (d *bwrapDriver) Command(ctx context.Context, spec Spec, shellCmd string) (*exec.Cmd, func(), error) {
	if runtime.GOOS != "linux" {
		return nil, nil, errors.New("bwrap requires linux")
	}
	bwrapBin, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, nil, err
	}
	bashBin, err := exec.LookPath("bash")
	if err != nil {
		bashBin = "/bin/bash"
	}

	// ALWAYS isolate the network namespace (`--unshare-net`) so sandboxed
	// processes can never bypass HTTP_PROXY with raw TCP connections. When
	// outbound network is enabled, traffic tunnels exclusively over a
	// bind-mounted Unix domain socket bridged via `socat` inside the netns.
	args := []string{
		"--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-ipc", "--unshare-uts",
		"--unshare-cgroup-try",
		"--cap-drop", "ALL",
		"--die-with-parent", "--new-session",
	}
	if canBwrapDisableUserns(bwrapBin) {
		args = append(args, "--disable-userns")
	}

	args = append(args, "--ro-bind", "/usr", "/usr")
	for _, sysLink := range []struct{ link, target string }{
		{"/bin", "usr/bin"},
		{"/sbin", "usr/sbin"},
		{"/lib", "usr/lib"},
		{"/lib64", "usr/lib64"},
		{"/lib32", "usr/lib32"},
		{"/libx32", "usr/libx32"},
	} {
		if fi, lerr := os.Lstat(sysLink.link); lerr == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				args = append(args, "--symlink", sysLink.target, sysLink.link)
			} else if fi.IsDir() {
				args = append(args, "--ro-bind", sysLink.link, sysLink.link)
			}
		}
	}
	args = append(args,
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
		"--tmpfs", "/run",
	)
	for _, etcPath := range []string{
		"/etc/ssl", "/etc/pki", "/etc/ca-certificates", "/etc/alternatives",
		"/etc/ld.so.cache", "/etc/localtime", "/etc/nsswitch.conf", "/etc/hosts",
	} {
		args = append(args, "--ro-bind-try", etcPath, etcPath)
	}

	for _, ro := range dedupCleanPaths(spec.ReadOnly) {
		args = append(args, "--ro-bind-try", ro, ro)
	}
	for _, rw := range dedupCleanPaths(spec.ReadWrite) {
		args = append(args, "--bind", rw, rw)
	}
	// Mount empty tmpfs / /dev/null over any explicitly denied subpaths inside mounted trees (e.g. _meta).
	for _, dn := range dedupCleanPaths(spec.Denied) {
		if fi, serr := os.Stat(dn); serr == nil {
			if fi.IsDir() {
				args = append(args, "--tmpfs", dn)
			} else {
				args = append(args, "--ro-bind", "/dev/null", dn)
			}
		}
	}

	env := append([]string(nil), spec.Env...)
	needBridge := !spec.DisableNetwork && !spec.Airgapped && spec.ProxySocket != "" && spec.ProxyInternalURL != ""
	if needBridge {
		socatBin, serr := exec.LookPath("socat")
		if serr != nil {
			return nil, nil, errors.New("bwrap network bridge requires `socat` on Linux (install `socat` or `@anthropic-ai/sandbox-runtime`)")
		}
		const guestSock = "/run/agent-lite/http.sock"
		args = append(args, "--ro-bind", spec.ProxySocket, guestSock)
		env = rewriteEnvProxyURL(env, spec.ProxyInternalURL)
		// Start socat relay inside the isolated netns (reaped automatically by
		// `--unshare-pid --die-with-parent`), then exec the user's command passed
		// safely via positional `$2` with zero shell-escaping hazard.
		relayBootstrap := `"$1" TCP-LISTEN:3128,bind=127.0.0.1,fork,reuseaddr UNIX-CONNECT:/run/agent-lite/http.sock >/dev/null 2>&1 &
for _i in 1 2 3 4 5 6 7 8 9 10; do
  (exec 3<>/dev/tcp/127.0.0.1/3128) 2>/dev/null && exec 3>&- && break
  sleep 0.02
done
exec "$0" --noprofile --norc -c "$2"`
		args = append(args, "--chdir", spec.Cwd, "--", bashBin, "--noprofile", "--norc", "-c", relayBootstrap, bashBin, socatBin, shellCmd)
	} else {
		args = append(args, "--chdir", spec.Cwd, "--", bashBin, "--noprofile", "--norc", "-c", shellCmd)
	}

	cmd := exec.CommandContext(ctx, bwrapBin, args...)
	cmd.Dir = spec.Cwd
	cmd.Env = env
	configureProcessGroup(cmd)
	return cmd, nil, nil
}

func rewriteEnvProxyURL(in []string, proxyURL string) []string {
	out := make([]string, 0, len(in)+4)
	for _, kv := range in {
		eq := strings.IndexByte(kv, '=')
		if eq > 0 {
			switch strings.ToUpper(kv[:eq]) {
			case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
				continue
			}
		}
		out = append(out, kv)
	}
	if proxyURL != "" {
		out = append(out,
			"HTTP_PROXY="+proxyURL,
			"HTTPS_PROXY="+proxyURL,
			"http_proxy="+proxyURL,
			"https_proxy="+proxyURL,
			"NO_PROXY=",
			"no_proxy=",
		)
	}
	return out
}

// ==================== 3. Anthropic `srt` CLI Driver (`@anthropic-ai/sandbox-runtime`) ====================

type srtDriver struct{}

func (d *srtDriver) Name() string { return "srt" }

type srtLiteralPath struct {
	Path    string `json:"path"`
	Literal bool   `json:"literal"`
}

type srtSettings struct {
	Network struct {
		AllowedDomains          []string `json:"allowedDomains"`
		DeniedDomains           []string `json:"deniedDomains"`
		DeniedResolvedAddresses []string `json:"deniedResolvedAddresses,omitempty"`
		AllowUnixSockets        []string `json:"allowUnixSockets,omitempty"`
		AllowAllUnixSockets     bool     `json:"allowAllUnixSockets"`
		AllowLocalBinding       bool     `json:"allowLocalBinding"`
	} `json:"network"`
	Filesystem struct {
		DenyRead   []any `json:"denyRead"`
		AllowRead  []any `json:"allowRead,omitempty"`
		AllowWrite []any `json:"allowWrite"`
		DenyWrite  []any `json:"denyWrite"`
	} `json:"filesystem"`
}

func toSRTLiterals(paths []string) []any {
	clean := dedupCleanPaths(paths)
	out := make([]any, 0, len(clean))
	for _, p := range clean {
		out = append(out, srtLiteralPath{Path: p, Literal: true})
	}
	return out
}

func (d *srtDriver) Command(ctx context.Context, spec Spec, shellCmd string) (*exec.Cmd, func(), error) {
	srtBin, err := exec.LookPath("srt")
	if err != nil {
		return nil, nil, err
	}
	bashBin, err := exec.LookPath("bash")
	if err != nil {
		bashBin = "/bin/bash"
	}
	var cfg srtSettings
	if spec.DisableNetwork || spec.Airgapped {
		cfg.Network.AllowedDomains = []string{}
	} else if len(spec.AllowedDomains) > 0 {
		cfg.Network.AllowedDomains = append([]string(nil), spec.AllowedDomains...)
	} else {
		cfg.Network.AllowedDomains = []string{}
	}
	cfg.Network.DeniedDomains = []string{"localhost", "*.localhost", "*.local", "*.internal", "*.lan", "*.ts.net"}
	cfg.Network.DeniedResolvedAddresses = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "198.18.0.0/15", "fc00::/7"}
	cfg.Network.AllowAllUnixSockets = false
	cfg.Network.AllowLocalBinding = false

	denyPaths := append([]string(nil), spec.Denied...)
	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		denyPaths = append(denyPaths,
			filepath.Join(home, ".ssh"),
			filepath.Join(home, ".aws"),
			filepath.Join(home, ".gnupg"),
		)
	}
	var existingDenyWrite []string
	for _, p := range dedupCleanPaths(spec.Denied) {
		if _, serr := os.Lstat(p); serr == nil {
			existingDenyWrite = append(existingDenyWrite, p)
		}
	}
	cfg.Filesystem.DenyRead = toSRTLiterals(denyPaths)
	for _, g := range spec.DeniedGlobs {
		if strings.TrimSpace(g) != "" {
			cfg.Filesystem.DenyRead = append(cfg.Filesystem.DenyRead, g)
		}
	}
	cfg.Filesystem.AllowRead = toSRTLiterals(append(append([]string(nil), spec.ReadWrite...), spec.ReadOnly...))
	cfg.Filesystem.AllowWrite = toSRTLiterals(spec.ReadWrite)
	cfg.Filesystem.DenyWrite = toSRTLiterals(existingDenyWrite)

	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, err
	}
	tmpFile, err := os.CreateTemp("", "agentlite-srt-*.json")
	if err != nil {
		return nil, nil, err
	}
	settingsPath := tmpFile.Name()
	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(settingsPath)
		return nil, nil, err
	}
	_ = tmpFile.Close()
	cleanup := func() { _ = os.Remove(settingsPath) }

	cmd := exec.CommandContext(ctx, srtBin, "--settings", settingsPath, "--", bashBin, "--noprofile", "--norc", "-c", shellCmd)
	cmd.Dir = spec.Cwd
	cmd.Env = spec.Env
	configureProcessGroup(cmd)
	return cmd, cleanup, nil
}
