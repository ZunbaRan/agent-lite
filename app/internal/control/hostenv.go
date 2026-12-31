package control

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	loginPathSentinelBegin = "__AGENTLITE_PATH_BEGIN__"
	loginPathSentinelEnd   = "__AGENTLITE_PATH_END__"
	loginPathProbeTimeout  = 1200 * time.Millisecond
)

var hydrateLoginPathOnce sync.Once

// HydrateProcessLoginPath enriches the current process PATH when launched from
// a desktop GUI environment (Finder, Dock, LaunchServices, or launchd), where
// macOS/Linux normally supply only "/usr/bin:/bin:/usr/sbin:/sbin" without
// Homebrew, ~/.local/bin, nvm/fnm/volta/mise, Go, Cargo, or user shell exports.
//
// Call this once at the very start of main() before spawning goroutines so
// os.Setenv("PATH", ...) is race-free across all in-process tools, PTY shells,
// MCP stdio subprocesses, and ACP agents.
func HydrateProcessLoginPath() string {
	hydrateLoginPathOnce.Do(func() {
		if runtime.GOOS == "windows" {
			return
		}
		orig := os.Getenv("PATH")
		home, _ := os.UserHomeDir()

		var shellDirs []string
		if isBareLaunchdPath(orig) {
			shellDirs = probeLoginShellPath(home, loginPathProbeTimeout)
		}

		merged := buildHydratedPath(orig, home, shellDirs, dirExistsOnDisk)
		if merged != "" && merged != orig {
			_ = os.Setenv("PATH", merged)
		}
	})
	return os.Getenv("PATH")
}

func dirExistsOnDisk(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// isBareLaunchdPath reports whether raw looks like the minimal launchd/init
// PATH lacking user and package-manager binary directories.
func isBareLaunchdPath(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return true
	}
	for _, seg := range filepath.SplitList(raw) {
		seg = filepath.Clean(strings.TrimSpace(seg))
		switch seg {
		case "", ".", "/usr/bin", "/bin", "/usr/sbin", "/sbin",
			"/System/Cryptexes/App/usr/bin":
			continue
		default:
			if strings.HasPrefix(seg, "/var/run/com.apple.security.cryptexd/") {
				continue
			}
			return false
		}
	}
	return true
}

func probeLoginShellPath(home string, timeout time.Duration) []string {
	sh := strings.TrimSpace(os.Getenv("SHELL"))
	if sh == "" || !filepath.IsAbs(sh) {
		if runtime.GOOS == "darwin" {
			sh = "/bin/zsh"
		} else {
			sh = "/bin/sh"
		}
	}
	if _, err := os.Stat(sh); err != nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// Use -ilc for zsh/bash so PATH additions placed in ~/.zshrc or ~/.bashrc
	// (such as nvm, conda, or Homebrew shellenv) are picked up alongside ~/.zprofile.
	flag := "-lc"
	base := filepath.Base(sh)
	if base == "zsh" || base == "bash" {
		flag = "-ilc"
	}
	script := `printf '` + loginPathSentinelBegin + `%s` + loginPathSentinelEnd + `' "$PATH"`
	cmd := exec.CommandContext(ctx, sh, flag, script)
	cmd.WaitDelay = 250 * time.Millisecond
	if home != "" {
		cmd.Dir = home
	}
	cmd.Env = []string{
		"HOME=" + home,
		"USER=" + os.Getenv("USER"),
		"LOGNAME=" + os.Getenv("LOGNAME"),
		"SHELL=" + sh,
		"TERM=dumb",
		"DISABLE_AUTO_UPDATE=true",
		"ZSH_TMUX_AUTOSTART=false",
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
	}
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return extractSentinelPath(string(out))
}

func extractSentinelPath(out string) []string {
	start := strings.LastIndex(out, loginPathSentinelBegin)
	if start < 0 {
		return nil
	}
	rest := out[start+len(loginPathSentinelBegin):]
	end := strings.Index(rest, loginPathSentinelEnd)
	if end < 0 {
		return nil
	}
	return filepath.SplitList(rest[:end])
}

func buildHydratedPath(orig, home string, shellDirs []string, exists func(string) bool) string {
	var ordered []string
	seen := map[string]bool{}
	add := func(dir string, requireExists bool) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if home != "" && (dir == "~" || strings.HasPrefix(dir, "~/")) {
			if dir == "~" {
				dir = home
			} else {
				dir = filepath.Join(home, dir[2:])
			}
		}
		dir = filepath.Clean(dir)
		if !filepath.IsAbs(dir) || seen[dir] {
			return
		}
		if requireExists && exists != nil && !exists(dir) {
			return
		}
		seen[dir] = true
		ordered = append(ordered, dir)
	}

	// 1. Entries returned by the user's login shell profile take highest priority.
	for _, d := range shellDirs {
		add(d, true)
	}

	// 2. Standard user-level toolchain & version-manager directories.
	if home != "" {
		add(filepath.Join(home, ".local", "bin"), true)
		for _, d := range versionedNodeBinDirs(home) {
			add(d, true)
		}
		for _, rel := range []string{
			".volta/bin",
			".asdf/shims",
			".local/share/mise/shims",
			"go/bin",
			".cargo/bin",
			".bun/bin",
			".deno/bin",
			".pyenv/shims",
			".orbstack/bin",
			".nix-profile/bin",
		} {
			add(filepath.Join(home, filepath.FromSlash(rel)), true)
		}
	}

	// 3. Preserve whatever explicit entries were already in the incoming PATH
	// ahead of fallback system defaults (unless bare system dirs, which still
	// stay in order if nothing above superseded them).
	var sysTail []string
	for _, d := range filepath.SplitList(orig) {
		clean := filepath.Clean(strings.TrimSpace(d))
		switch clean {
		case "/usr/bin", "/bin", "/usr/sbin", "/sbin":
			sysTail = append(sysTail, clean)
		default:
			add(clean, false)
		}
	}

	// 4. Standard macOS / Linux package manager & developer binary roots.
	for _, d := range []string{
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		"/usr/local/bin",
		"/usr/local/sbin",
		"/usr/local/go/bin",
		"/opt/local/bin",
		"/opt/local/sbin",
		"/nix/var/nix/profiles/default/bin",
		"/run/current-system/sw/bin",
		"/Applications/Docker.app/Contents/Resources/bin",
		"/snap/bin",
	} {
		add(d, true)
	}

	// 5. macOS /etc/paths and /etc/paths.d/* entries.
	if runtime.GOOS == "darwin" {
		for _, d := range readMacSystemPaths() {
			add(d, true)
		}
	}

	// 6. Core POSIX system paths always remain reachable at the tail.
	for _, d := range sysTail {
		add(d, false)
	}
	for _, d := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		add(d, false)
	}

	return strings.Join(ordered, string(os.PathListSeparator))
}

func versionedNodeBinDirs(home string) []string {
	var out []string
	nvm, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin"))
	slices.SortFunc(nvm, func(a, b string) int {
		return compareSemverDesc(filepath.Base(filepath.Dir(a)), filepath.Base(filepath.Dir(b)))
	})
	out = append(out, nvm...)

	for _, pattern := range []string{
		filepath.Join(home, "Library", "Application Support", "fnm", "node-versions", "*", "installation", "bin"),
		filepath.Join(home, ".local", "share", "fnm", "node-versions", "*", "installation", "bin"),
	} {
		matches, _ := filepath.Glob(pattern)
		slices.SortFunc(matches, func(a, b string) int {
			return compareSemverDesc(filepath.Base(filepath.Dir(filepath.Dir(a))), filepath.Base(filepath.Dir(filepath.Dir(b))))
		})
		out = append(out, matches...)
	}
	return out
}

func compareSemverDesc(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(a, "v"), ".")
	pb := strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var xa, xb int
		if i < len(pa) {
			xa, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			xb, _ = strconv.Atoi(pb[i])
		}
		if xa != xb {
			return xb - xa
		}
	}
	return 0
}

func readMacSystemPaths() []string {
	var out []string
	readLines := func(p string) {
		raw, err := os.ReadFile(p)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, line)
			}
		}
	}
	readLines("/etc/paths")
	if entries, err := os.ReadDir("/etc/paths.d"); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				readLines(filepath.Join("/etc/paths.d", e.Name()))
			}
		}
	}
	return out
}
