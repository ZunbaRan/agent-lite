package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Mode controls the agent's 3-tier execution and filesystem permission posture.
type Mode string

const (
	// ModeAsk requires confirmation on all writes and command executions.
	ModeAsk Mode = "ask"
	// ModeAutoSafe auto-approves read-only and workspace-scoped safe commands/edits,
	// asking on external paths, network mutations, or destructive actions.
	ModeAutoSafe Mode = "auto-safe"
	// ModeFull allows all operations except catastrophic root/system destruction.
	ModeFull Mode = "full"
)

// RiskLevel indicates the estimated blast radius of a tool invocation.
type RiskLevel string

const (
	RiskLow      RiskLevel = "low"
	RiskMedium   RiskLevel = "medium"
	RiskHigh     RiskLevel = "high"
	RiskCritical RiskLevel = "critical"
)

// Decision is the classification outcome for a single tool invocation.
// Exactly one of Allow, Ask, or Deny is true.
type Decision struct {
	Allow     bool
	Ask       bool
	Deny      bool
	Reason    string
	RiskLevel RiskLevel
}

func allow(risk RiskLevel, reason string) Decision {
	return Decision{Allow: true, RiskLevel: risk, Reason: reason}
}

func ask(risk RiskLevel, reason string) Decision {
	return Decision{Ask: true, RiskLevel: risk, Reason: reason}
}

func deny(reason string) Decision {
	return Decision{Deny: true, RiskLevel: RiskCritical, Reason: reason}
}

// ParseMode parses a user-supplied mode string, defaulting to ModeAsk (fail-closed)
// when empty or unrecognized.
func ParseMode(s string) Mode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(ModeAsk):
		return ModeAsk
	case string(ModeAutoSafe), "autosafe", "auto_safe":
		return ModeAutoSafe
	case string(ModeFull):
		return ModeFull
	default:
		return ModeAsk
	}
}

// ClassifyToolCall classifies a tool call against the active permission Mode
// and workspaceRoot. Mounted project roots can also be passed via
// input["mounted_roots"] ([]string) or by calling ClassifyToolCallWithRoots.
func ClassifyToolCall(mode Mode, workspaceRoot, toolName string, input map[string]any) Decision {
	return ClassifyToolCallWithRoots(mode, workspaceRoot, extractStringSlice(input, "mounted_roots", "allowed_roots"), toolName, input)
}

// ClassifyToolCallWithRoots classifies a tool call against mode, workspaceRoot,
// and any additional mounted project roots.
func ClassifyToolCallWithRoots(mode Mode, workspaceRoot string, mountedRoots []string, toolName string, input map[string]any) Decision {
	m := ParseMode(string(mode))
	roots := normalizeRoots(workspaceRoot, mountedRoots)
	tool := strings.ToLower(strings.TrimSpace(toolName))

	switch tool {
	case "read", "read_file", "view_file", "list_dir", "glob", "grep", "search":
		return classifyReadTool(m, workspaceRoot, roots, input)
	case "write", "write_file", "edit", "edit_file", "patch", "replace_file_content", "multi_edit":
		return classifyWriteTool(m, workspaceRoot, roots, input)
	case "bash", "shell", "exec", "run_command", "terminal":
		cmd := extractString(input, "command", "cmd", "script")
		return classifyBashCommand(m, workspaceRoot, roots, cmd)
	default:
		switch m {
		case ModeFull:
			return allow(RiskMedium, fmt.Sprintf("full mode allows tool %q", toolName))
		default:
			return ask(RiskMedium, fmt.Sprintf("unclassified tool %q requires confirmation in %s mode", toolName, m))
		}
	}
}

func classifyReadTool(mode Mode, workspaceRoot string, roots []string, input map[string]any) Decision {
	rawPath := extractString(input, "path", "file_path", "filePath", "target_file", "dir", "directory")
	if rawPath == "" {
		return allow(RiskLow, "read-only tool without external path")
	}
	resolved := resolveTargetPath(workspaceRoot, rawPath)
	if isSensitiveCredentialPath(resolved) {
		if mode == ModeFull {
			return allow(RiskHigh, "full mode allows reading sensitive path")
		}
		return ask(RiskHigh, fmt.Sprintf("reading sensitive path %s requires confirmation", resolved))
	}
	if isWithinAnyRoot(resolved, roots) {
		return allow(RiskLow, "read within workspace or mounted project root")
	}
	if mode == ModeFull {
		return allow(RiskMedium, "full mode allows read outside workspace")
	}
	return ask(RiskMedium, fmt.Sprintf("read outside workspace (%s) requires confirmation", resolved))
}

func classifyWriteTool(mode Mode, workspaceRoot string, roots []string, input map[string]any) Decision {
	rawPath := extractString(input, "path", "file_path", "filePath", "target_file")
	if rawPath == "" {
		if mode == ModeFull {
			return allow(RiskMedium, "full mode allows file write")
		}
		return ask(RiskMedium, "file write target path is unspecified")
	}
	resolved := resolveTargetPath(workspaceRoot, rawPath)
	if isCatastrophicSystemPath(resolved) {
		return deny(fmt.Sprintf("writing to critical system path %s is denied", resolved))
	}
	inRoots := isWithinAnyRoot(resolved, roots)

	switch mode {
	case ModeFull:
		if inRoots {
			return allow(RiskLow, "full mode allows workspace write")
		}
		return allow(RiskHigh, "full mode allows external file write")
	case ModeAutoSafe:
		if inRoots {
			return allow(RiskLow, "auto-safe allows write within workspace or mounted root")
		}
		return ask(RiskHigh, fmt.Sprintf("write outside workspace (%s) requires confirmation", resolved))
	default: // ModeAsk
		if inRoots {
			return ask(RiskMedium, fmt.Sprintf("ask mode requires confirmation to write %s", resolved))
		}
		return ask(RiskHigh, fmt.Sprintf("write outside workspace (%s) requires confirmation", resolved))
	}
}

// Catastrophic command patterns denied across ALL modes including ModeFull.
var catastrophicPatterns = []*regexp.Regexp{
	// rm targeting /, /*, ~, $HOME, or critical root system directories.
	regexp.MustCompile(`(?i)(?:^|[;&|]\s*|\bsudo\s+)rm\s+[^\n;|&]*-[^\s]*r[^\s]*f[^\s]*(?:\s+--no-preserve-root)?\s+(?:/+(?:\*|\s|$)|~(?:/|\s|$)|\$HOME(?:/|\s|$)|/(?:System|Library|Applications|Users|bin|sbin|usr|etc|var|dev|boot|root)(?:/\*?)?(?:\s|$))`),
	regexp.MustCompile(`(?i)(?:^|[;&|]\s*|\bsudo\s+)rm\s+[^\n;|&]*-[^\s]*f[^\s]*r[^\s]*(?:\s+--no-preserve-root)?\s+(?:/+(?:\*|\s|$)|~(?:/|\s|$)|\$HOME(?:/|\s|$)|/(?:System|Library|Applications|Users|bin|sbin|usr|etc|var|dev|boot|root)(?:/\*?)?(?:\s|$))`),
	regexp.MustCompile(`(?i)(?:^|[;&|]\s*|\bsudo\s+)rm\s+(?:-r\s+-f|-f\s+-r|--recursive\s+--force|--force\s+--recursive)\s+(?:/+(?:\*|\s|$)|~(?:/|\s|$)|\$HOME(?:/|\s|$)|/(?:System|Library|Applications|Users|bin|sbin|usr|etc|var|dev|boot|root)(?:/\*?)?(?:\s|$))`),
	// Disk format / raw block overwrite / macOS diskutil erase.
	regexp.MustCompile(`(?i)\bmkfs(?:\.[a-z0-9]+)?\b`),
	regexp.MustCompile(`(?i)\bdd\b[^\n;|&]*\bof=/dev/(?:disk|rdisk|sd|nvme|hd)`),
	regexp.MustCompile(`(?i)\bdiskutil\s+(?:eraseDisk|eraseVolume|partitionDisk|zeroDisk|secureErase|apfs\s+deleteContainer)\b`),
	// Fork bomb.
	regexp.MustCompile(`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
	// Recursive chmod/chown of root filesystem.
	regexp.MustCompile(`(?i)\b(?:chmod|chown)\s+[^\n;|&]*-R[^\n;|&]*\s+/(?:\s|$)`),
	// System shutdown/reboot/halt.
	regexp.MustCompile(`(?i)(?:^|[;&|]\s*|\bsudo\s+)(?:shutdown|reboot|halt|poweroff)\b`),
}

// High-risk pipe-to-shell patterns (e.g. curl ... | sh).
var pipeToShellRe = regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^\n]*\|\s*(?:sudo\s+)?(?:ba|z|da|k)?sh\b`)

// Output redirection regex (matches >, >>, 1>, 2>, &>).
var outputRedirRe = regexp.MustCompile(`(?:^|[^0-9])(?:[0-9&])?>{1,2}\s*([^\s;&|]+)`)

func classifyBashCommand(mode Mode, workspaceRoot string, roots []string, rawCmd string) Decision {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return ask(RiskLow, "empty bash command")
	}

	// 1. Always block catastrophic root/system destruction in ALL modes.
	for _, pat := range catastrophicPatterns {
		if pat.MatchString(cmd) {
			return deny("catastrophic system/root destruction command is blocked in all modes")
		}
	}

	// 2. Full mode allows everything else.
	if mode == ModeFull {
		if pipeToShellRe.MatchString(cmd) || hasDestructiveToken(cmd) {
			return allow(RiskHigh, "full mode allows elevated command")
		}
		return allow(RiskMedium, "full mode allows bash execution")
	}

	// 3. Ask mode always asks on bash execution, still reporting accurate risk level.
	if mode == ModeAsk {
		risk := estimateBashRisk(cmd, workspaceRoot, roots)
		return ask(risk, "ask mode requires confirmation for bash commands")
	}

	// 4. ModeAutoSafe: analyze command thoroughly.
	if pipeToShellRe.MatchString(cmd) {
		return ask(RiskHigh, "piping downloaded content directly into a shell requires confirmation")
	}
	if strings.Contains(cmd, "$(") || strings.Contains(cmd, "`") {
		return ask(RiskHigh, "command substitution requires confirmation in auto-safe mode")
	}

	// Check output redirections: safe only if targeting /dev/null or inside workspace roots.
	for _, m := range outputRedirRe.FindAllStringSubmatch(cmd, -1) {
		target := strings.Trim(m[1], `"'`)
		if target == "" || target == "/dev/null" || strings.HasPrefix(target, "&") {
			continue
		}
		resolved := resolveTargetPath(workspaceRoot, target)
		if isCatastrophicSystemPath(resolved) {
			return deny(fmt.Sprintf("redirection to critical system path %s is denied", resolved))
		}
		if !isWithinAnyRoot(resolved, roots) {
			return ask(RiskHigh, fmt.Sprintf("output redirection outside workspace (%s) requires confirmation", resolved))
		}
		// Writing via redirection inside workspace is not strictly read-only; ask in auto-safe unless safe.
		return ask(RiskMedium, fmt.Sprintf("shell output redirection to %s requires confirmation in auto-safe mode", target))
	}

	segments := splitShellSegments(cmd)
	if len(segments) == 0 {
		return ask(RiskMedium, "unable to parse bash command safely")
	}

	for _, seg := range segments {
		d := classifySingleAutoSafeSegment(seg, workspaceRoot, roots)
		if !d.Allow {
			return d
		}
	}
	return allow(RiskLow, "auto-safe allows read-only / workspace-scoped safe command")
}

func estimateBashRisk(cmd, workspaceRoot string, roots []string) RiskLevel {
	if pipeToShellRe.MatchString(cmd) || hasDestructiveToken(cmd) {
		return RiskHigh
	}
	for _, m := range outputRedirRe.FindAllStringSubmatch(cmd, -1) {
		target := strings.Trim(m[1], `"'`)
		if target != "" && target != "/dev/null" && !strings.HasPrefix(target, "&") {
			if !isWithinAnyRoot(resolveTargetPath(workspaceRoot, target), roots) {
				return RiskHigh
			}
		}
	}
	segments := splitShellSegments(cmd)
	allSafe := len(segments) > 0
	for _, seg := range segments {
		if !classifySingleAutoSafeSegment(seg, workspaceRoot, roots).Allow {
			allSafe = false
			break
		}
	}
	if allSafe {
		return RiskLow
	}
	return RiskMedium
}

func hasDestructiveToken(cmd string) bool {
	low := strings.ToLower(cmd)
	highRisk := []string{
		"sudo ", "rm -rf", "rm -fr", "git push --force", "git push -f",
		"git reset --hard", "git clean -f", "chmod ", "chown ", "launchctl ",
		"kill -9", "pkill ", "osascript ", "ssh ", "scp ",
	}
	for _, tok := range highRisk {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

var readOnlyCommands = map[string]bool{
	"ls": true, "ll": true, "la": true, "cat": true, "head": true, "tail": true,
	"wc": true, "pwd": true, "echo": true, "printf": true, "which": true,
	"type": true, "uname": true, "date": true, "whoami": true, "id": true,
	"rg": true, "grep": true, "egrep": true, "fgrep": true, "ag": true,
	"fd": true, "tree": true, "stat": true, "file": true, "diff": true,
	"cmp": true, "sort": true, "uniq": true, "cut": true, "tr": true,
	"basename": true, "dirname": true, "realpath": true, "readlink": true,
	"shasum": true, "sha256sum": true, "md5": true, "md5sum": true,
	"jq": true, "true": true, "false": true, "test": true,
}

var safeGitSubcommands = map[string]bool{
	"status": true, "diff": true, "log": true, "show": true, "branch": true,
	"rev-parse": true, "ls-files": true, "ls-tree": true, "describe": true,
	"shortlog": true, "blame": true, "tag": true, "remote": true,
}

var safeGoSubcommands = map[string]bool{
	"test": true, "vet": true, "list": true, "version": true, "env": true,
	"doc": true, "build": true,
}

func classifySingleAutoSafeSegment(seg, workspaceRoot string, roots []string) Decision {
	tokens := tokenizeSegment(seg)
	// Strip leading VAR=val assignments.
	for len(tokens) > 0 && isEnvAssign(tokens[0]) {
		tokens = tokens[1:]
	}
	if len(tokens) == 0 {
		return ask(RiskLow, "empty command segment")
	}

	bin := filepath.Base(tokens[0])
	args := tokens[1:]

	// Explicitly flag privileged/destructive/network commands as High risk.
	switch bin {
	case "sudo", "su", "doas":
		return ask(RiskHigh, "privileged command execution requires confirmation")
	case "rm", "rmdir", "unlink", "shred":
		return ask(RiskHigh, fmt.Sprintf("destructive command %q requires confirmation", bin))
	case "curl", "wget", "ssh", "scp", "rsync", "nc", "ncat", "telnet", "ftp":
		return ask(RiskHigh, fmt.Sprintf("network command %q requires confirmation", bin))
	case "chmod", "chown", "chgrp", "kill", "killall", "pkill", "launchctl", "osascript":
		return ask(RiskHigh, fmt.Sprintf("system-mutating command %q requires confirmation", bin))
	}

	// Verify no explicit path argument escapes workspace roots or targets sensitive files.
	if badPath, reason := checkArgsPaths(bin, args, workspaceRoot, roots); badPath != "" {
		return ask(RiskHigh, reason)
	}

	if readOnlyCommands[bin] {
		// Special guard: git/sed/awk/find handled separately; `branch -D` etc. handled under git.
		return allow(RiskLow, fmt.Sprintf("read-only command %q allowed in auto-safe mode", bin))
	}

	switch bin {
	case "cd":
		// cd is safe only if target stays within workspace roots (or no arg / ".").
		if len(args) == 0 {
			return ask(RiskMedium, "cd to home directory leaves workspace")
		}
		resolved := resolveTargetPath(workspaceRoot, args[0])
		if isWithinAnyRoot(resolved, roots) {
			return allow(RiskLow, "cd within workspace allowed in auto-safe mode")
		}
		return ask(RiskHigh, fmt.Sprintf("cd outside workspace (%s) requires confirmation", resolved))

	case "find":
		// Disallow mutating find actions (-delete, -exec, -execdir, -ok).
		for _, a := range args {
			switch a {
			case "-delete", "-exec", "-execdir", "-ok", "-okdir":
				return ask(RiskHigh, fmt.Sprintf("find with %s requires confirmation", a))
			}
		}
		return allow(RiskLow, "read-only find allowed in auto-safe mode")

	case "sed":
		for _, a := range args {
			if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
				return ask(RiskMedium, "in-place sed edit requires confirmation in auto-safe mode")
			}
		}
		return allow(RiskLow, "read-only sed allowed in auto-safe mode")

	case "awk":
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "system(") {
			return ask(RiskHigh, "awk system() execution requires confirmation")
		}
		return allow(RiskLow, "read-only awk allowed in auto-safe mode")

	case "git":
		sub, subArgs := extractGitSubcommand(args)
		if sub == "" {
			return ask(RiskMedium, "ambiguous git command requires confirmation")
		}
		// Reject mutating flags on otherwise read-only git subcommands (e.g. git branch -D, git tag -d, git remote add/set-url).
		if sub == "branch" || sub == "tag" {
			for _, a := range subArgs {
				if a == "-d" || a == "-D" || a == "-m" || a == "-M" || a == "-f" || a == "--delete" || a == "--force" {
					return ask(RiskHigh, fmt.Sprintf("mutating git %s %s requires confirmation", sub, a))
				}
			}
		}
		if sub == "remote" {
			for _, a := range subArgs {
				if a == "add" || a == "remove" || a == "rm" || a == "rename" || a == "set-url" {
					return ask(RiskHigh, fmt.Sprintf("mutating git remote %s requires confirmation", a))
				}
			}
		}
		if safeGitSubcommands[sub] {
			return allow(RiskLow, fmt.Sprintf("read-only git %s allowed in auto-safe mode", sub))
		}
		if sub == "push" || sub == "reset" || sub == "clean" || sub == "rebase" || sub == "checkout" {
			return ask(RiskHigh, fmt.Sprintf("git %s requires confirmation in auto-safe mode", sub))
		}
		return ask(RiskMedium, fmt.Sprintf("git %s requires confirmation in auto-safe mode", sub))

	case "go":
		if len(args) == 0 {
			return allow(RiskLow, "go help allowed")
		}
		sub := args[0]
		if safeGoSubcommands[sub] {
			// Guard `go build -o /outside/path`
			for i := 1; i < len(args); i++ {
				if args[i] == "-o" && i+1 < len(args) {
					outPath := resolveTargetPath(workspaceRoot, args[i+1])
					if !isWithinAnyRoot(outPath, roots) {
						return ask(RiskHigh, fmt.Sprintf("go build -o outside workspace (%s) requires confirmation", outPath))
					}
				}
			}
			return allow(RiskLow, fmt.Sprintf("workspace-scoped go %s allowed in auto-safe mode", sub))
		}
		return ask(RiskMedium, fmt.Sprintf("go %s requires confirmation in auto-safe mode", sub))

	case "pytest", "jest", "vitest":
		return allow(RiskLow, fmt.Sprintf("test runner %q allowed in auto-safe mode", bin))

	case "cargo":
		if len(args) > 0 && (args[0] == "test" || args[0] == "check" || args[0] == "clippy" || args[0] == "metadata") {
			return allow(RiskLow, fmt.Sprintf("cargo %s allowed in auto-safe mode", args[0]))
		}
		return ask(RiskMedium, "cargo command requires confirmation in auto-safe mode")

	case "npm", "pnpm", "yarn":
		if len(args) > 0 && (args[0] == "test" || (args[0] == "run" && len(args) > 1 && (args[1] == "test" || args[1] == "lint" || args[1] == "typecheck"))) {
			return allow(RiskLow, fmt.Sprintf("%s test/lint allowed in auto-safe mode", bin))
		}
		return ask(RiskMedium, fmt.Sprintf("%s command requires confirmation in auto-safe mode", bin))

	default:
		return ask(RiskMedium, fmt.Sprintf("command %q requires confirmation in auto-safe mode", bin))
	}
}

func checkArgsPaths(bin string, args []string, workspaceRoot string, roots []string) (string, string) {
	if len(roots) == 0 {
		return "", ""
	}
	skipFirstPositional := bin == "rg" || bin == "grep" || bin == "egrep" || bin == "fgrep" || bin == "sed" || bin == "awk"
	seenPositional := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		// Skip flags unless it's -C <dir> for git.
		if bin == "git" && a == "-C" && i+1 < len(args) {
			resolved := resolveTargetPath(workspaceRoot, args[i+1])
			if !isWithinAnyRoot(resolved, roots) {
				return resolved, fmt.Sprintf("git -C outside workspace (%s) requires confirmation", resolved)
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		if skipFirstPositional && !seenPositional {
			seenPositional = true
			continue
		}
		seenPositional = true
		if looksLikeExternalPath(a) {
			resolved := resolveTargetPath(workspaceRoot, a)
			if resolved == "/dev/null" {
				continue
			}
			if isSensitiveCredentialPath(resolved) {
				return resolved, fmt.Sprintf("accessing sensitive path %s requires confirmation", resolved)
			}
			if !isWithinAnyRoot(resolved, roots) {
				return resolved, fmt.Sprintf("accessing path outside workspace (%s) requires confirmation", resolved)
			}
		}
	}
	return "", ""
}

func looksLikeExternalPath(tok string) bool {
	if tok == "" {
		return false
	}
	if strings.HasPrefix(tok, "/") || strings.HasPrefix(tok, "~/") || tok == "~" {
		return true
	}
	if tok == ".." || strings.HasPrefix(tok, "../") || strings.Contains(tok, "/../") {
		return true
	}
	return false
}

func extractGitSubcommand(args []string) (string, []string) {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" {
			i += 2
			continue
		}
		if strings.HasPrefix(a, "-") {
			i++
			continue
		}
		return a, args[i+1:]
	}
	return "", nil
}

// DefaultPrivateBotsRoot returns ~/.agent_lite/private-bots (or AGENT_LITE_PRIVATE_BOTS_ROOT).
func DefaultPrivateBotsRoot() string {
	if env := strings.TrimSpace(os.Getenv("AGENT_LITE_PRIVATE_BOTS_ROOT")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".agent_lite", "private-bots")
	}
	return filepath.Join(home, ".agent_lite", "private-bots")
}

// SeatbeltOptions configures macOS Seatbelt SBPL generation with kernel-level
// Private Bot directory isolation for non-Private sessions.
type SeatbeltOptions struct {
	AllowedReadDirs  []string
	AllowedWriteDirs []string
	DeniedSubpaths   []string
	AllowNetwork     bool
	IsPrivateSession bool
	PrivateBotsRoot  string // defaults to DefaultPrivateBotsRoot() when empty
}

// ClassifySessionToolCall extends ClassifyToolCallWithRoots with an unconditional
// application-layer block preventing non-Private sessions from reading, writing,
// or executing shell commands targeting <private-bots-root> even in ModeFull.
func ClassifySessionToolCall(mode Mode, workspaceRoot string, mountedRoots []string, privateBotsRoot string, isPrivateSession bool, toolName string, input map[string]any) Decision {
	if !isPrivateSession {
		privRoot := strings.TrimSpace(privateBotsRoot)
		if privRoot == "" {
			privRoot = DefaultPrivateBotsRoot()
		}
		cleanPriv := resolveTargetPath("", privRoot)
		if cleanPriv != "" {
			privRoots := []string{cleanPriv}
			rawPath := extractString(input, "path", "file_path", "filePath", "target_file", "dir", "directory")
			if rawPath != "" {
				resolved := resolveTargetPath(workspaceRoot, rawPath)
				if isWithinAnyRoot(resolved, privRoots) {
					return deny(fmt.Sprintf("access to Private Bot vault (%s) is strictly denied for non-private sessions", cleanPriv))
				}
			}
			cmd := extractString(input, "command", "cmd", "script")
			if cmd != "" && (strings.Contains(cmd, "private-bots") || referencesProtectedRoot(cmd, workspaceRoot, privRoots)) {
				return deny(fmt.Sprintf("shell access to Private Bot vault (%s) is strictly denied for non-private sessions", cleanPriv))
			}
		}
	}
	return ClassifyToolCallWithRoots(mode, workspaceRoot, mountedRoots, toolName, input)
}

func referencesProtectedRoot(cmd, workspaceRoot string, protectedRoots []string) bool {
	for _, seg := range splitShellSegments(cmd) {
		for _, tok := range tokenizeSegment(seg) {
			if strings.HasPrefix(tok, "-") || isEnvAssign(tok) {
				continue
			}
			if looksLikeExternalPath(tok) || strings.Contains(tok, "/") {
				resolved := resolveTargetPath(workspaceRoot, tok)
				if isWithinAnyRoot(resolved, protectedRoots) {
					return true
				}
			}
		}
	}
	return false
}

// BuildSessionSeatbeltProfile generates a macOS sandbox-exec SBPL profile that
// automatically appends `(deny file-read* file-write* (subpath "<private-bots-root>"))`
// for all non-Private sessions, blocking shell subprocesses at the XNU kernel layer.
func BuildSessionSeatbeltProfile(opts SeatbeltOptions) string {
	denied := append([]string(nil), opts.DeniedSubpaths...)
	if !opts.IsPrivateSession {
		privRoot := strings.TrimSpace(opts.PrivateBotsRoot)
		if privRoot == "" {
			privRoot = DefaultPrivateBotsRoot()
		}
		if privRoot != "" {
			denied = append(denied, privRoot)
		}
	}
	return BuildSeatbeltProfileWithDeny(opts.AllowedReadDirs, opts.AllowedWriteDirs, denied, opts.AllowNetwork)
}

// BuildSeatbeltProfile generates a macOS sandbox-exec SBPL profile allowing
// read access to allowedReadDirs, read+write access to allowedWriteDirs, and
// optional network access.
func BuildSeatbeltProfile(allowedReadDirs, allowedWriteDirs []string, allowNetwork bool) string {
	return BuildSeatbeltProfileWithDeny(allowedReadDirs, allowedWriteDirs, nil, allowNetwork)
}

// BuildSeatbeltProfileWithDeny generates a macOS sandbox-exec SBPL profile and
// appends explicit `(deny file-read* file-write* (subpath ...))` directives AFTER
// all allow rules so Seatbelt's last-match-wins evaluator enforces kernel-level
// subpath isolation even when a parent directory was allowed.
func BuildSeatbeltProfileWithDeny(allowedReadDirs, allowedWriteDirs, deniedSubpaths []string, allowNetwork bool) string {
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(deny default)\n\n")
	b.WriteString("; Base process & system runtime permissions\n")
	b.WriteString("(allow process-exec)\n")
	b.WriteString("(allow process-fork)\n")
	b.WriteString("(allow process-info* (target self))\n")
	b.WriteString("(allow signal (target self))\n")
	b.WriteString("(allow sysctl-read)\n")
	b.WriteString("(allow mach-lookup)\n")
	b.WriteString("(allow ipc-posix-shm-read-data)\n")
	b.WriteString("(allow file-read-metadata)\n\n")

	b.WriteString("; Essential macOS system read paths\n")
	systemReadPaths := []string{
		"/System/Library",
		"/Library/Frameworks",
		"/usr/lib",
		"/usr/bin",
		"/usr/share",
		"/bin",
		"/sbin",
		"/private/var/db",
		"/dev/null",
		"/dev/urandom",
		"/dev/random",
		"/dev/tty",
		"/dev/dtracehelper",
	}
	b.WriteString("(allow file-read* (literal \"/\"))\n")
	for _, p := range systemReadPaths {
		fmt.Fprintf(&b, "(allow file-read* (subpath %q))\n", escapeSBPLPath(p))
	}
	b.WriteString("(allow file-map-executable (subpath \"/System/Library\") (subpath \"/Library/Frameworks\") (subpath \"/usr/lib\") (subpath \"/usr/bin\") (subpath \"/bin\") (subpath \"/sbin\"))\n")
	b.WriteString("(allow file-write* (literal \"/dev/null\"))\n")
	b.WriteString("(allow file-write* (literal \"/dev/tty\"))\n\n")

	if len(allowedReadDirs) > 0 {
		b.WriteString("; Allowed read directories\n")
		seen := map[string]bool{}
		for _, dir := range allowedReadDirs {
			clean := cleanSBPLDir(dir)
			if clean == "" || seen[clean] {
				continue
			}
			seen[clean] = true
			fmt.Fprintf(&b, "(allow file-read* (subpath %q))\n", clean)
		}
		b.WriteByte('\n')
	}

	if len(allowedWriteDirs) > 0 {
		b.WriteString("; Allowed read+write directories\n")
		seen := map[string]bool{}
		for _, dir := range allowedWriteDirs {
			clean := cleanSBPLDir(dir)
			if clean == "" || seen[clean] {
				continue
			}
			seen[clean] = true
			fmt.Fprintf(&b, "(allow file-read* file-write* (subpath %q))\n", clean)
		}
		b.WriteByte('\n')
	}

	if len(deniedSubpaths) > 0 {
		b.WriteString("; Kernel-enforced denied subpaths (e.g. Private Bot one-way vault isolation)\n")
		seen := map[string]bool{}
		for _, dir := range deniedSubpaths {
			for _, clean := range expandSBPLCanonicalVariants(dir) {
				if clean == "" || seen[clean] {
					continue
				}
				seen[clean] = true
				fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %q))\n", clean)
			}
		}
		b.WriteByte('\n')
	}

	if allowNetwork {
		b.WriteString("; Network access enabled\n")
		b.WriteString("(allow network*)\n")
	} else {
		b.WriteString("; Network access disabled\n")
		b.WriteString("(deny network*)\n")
	}
	return b.String()
}

func cleanSBPLDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	dir = escapeSBPLPath(dir)
	dir = expandHome(dir)
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	dir = evalSymlinksNearestAncestor(filepath.Clean(dir))
	return escapeSBPLPath(filepath.Clean(dir))
}

func expandSBPLCanonicalVariants(dir string) []string {
	raw := strings.TrimSpace(dir)
	if raw == "" {
		return nil
	}
	raw = escapeSBPLPath(expandHome(raw))
	if abs, err := filepath.Abs(raw); err == nil {
		raw = filepath.Clean(abs)
	}
	canon := evalSymlinksNearestAncestor(raw)
	if canon != raw && canon != "" {
		return []string{escapeSBPLPath(canon), escapeSBPLPath(raw)}
	}
	return []string{escapeSBPLPath(canon)}
}

func escapeSBPLPath(p string) string {
	// Strip CR/LF/NUL to prevent SBPL injection; fmt %q handles quotes & backslashes.
	p = strings.ReplaceAll(p, "\n", "")
	p = strings.ReplaceAll(p, "\r", "")
	p = strings.ReplaceAll(p, "\x00", "")
	return p
}

func normalizeRoots(workspaceRoot string, mountedRoots []string) []string {
	var out []string
	add := func(r string) {
		r = strings.TrimSpace(r)
		if r == "" {
			return
		}
		r = expandHome(r)
		if abs, err := filepath.Abs(r); err == nil {
			r = abs
		}
		if eval, err := filepath.EvalSymlinks(r); err == nil {
			r = eval
		}
		r = filepath.Clean(r)
		for _, existing := range out {
			if existing == r {
				return
			}
		}
		out = append(out, r)
	}
	add(workspaceRoot)
	for _, mr := range mountedRoots {
		add(mr)
	}
	return out
}

func resolveTargetPath(workspaceRoot, raw string) string {
	p := strings.TrimSpace(raw)
	p = expandHome(p)
	if !filepath.IsAbs(p) && strings.TrimSpace(workspaceRoot) != "" {
		ws := expandHome(strings.TrimSpace(workspaceRoot))
		p = filepath.Join(ws, p)
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return evalSymlinksNearestAncestor(filepath.Clean(p))
}

func evalSymlinksNearestAncestor(p string) string {
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(eval)
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(p)
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{eval}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func isWithinAnyRoot(target string, roots []string) bool {
	if len(roots) == 0 {
		return false
	}
	cleanTarget := filepath.Clean(target)
	for _, root := range roots {
		rel, err := filepath.Rel(root, cleanTarget)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

func isCatastrophicSystemPath(p string) bool {
	clean := filepath.Clean(p)
	if clean == "/" {
		return true
	}
	criticalPrefixes := []string{
		"/System",
		"/bin",
		"/sbin",
		"/usr/bin",
		"/usr/sbin",
		"/usr/lib",
		"/etc/sudoers",
		"/etc/passwd",
		"/etc/shadow",
		"/etc/master.passwd",
		"/private/etc/sudoers",
		"/private/etc/passwd",
		"/private/etc/master.passwd",
		"/dev/disk",
		"/dev/rdisk",
		"/dev/sda",
	}
	for _, pref := range criticalPrefixes {
		if clean == pref || strings.HasPrefix(clean, pref+"/") {
			return true
		}
	}
	return false
}

func isSensitiveCredentialPath(p string) bool {
	clean := filepath.Clean(p)
	low := strings.ToLower(clean)
	patterns := []string{
		"/.ssh/",
		"/.aws/",
		"/.gnupg/",
		"/etc/shadow",
		"/etc/master.passwd",
		"/private/etc/master.passwd",
		"/library/keychains/",
	}
	for _, pat := range patterns {
		if strings.Contains(low, pat) {
			return true
		}
	}
	return false
}

func isSensitiveScriptFile(p string) bool {
	clean := filepath.Clean(p)
	if isSensitiveCredentialPath(clean) {
		return true
	}
	low := strings.ToLower(filepath.ToSlash(clean))
	base := strings.ToLower(filepath.Base(clean))

	if base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env") {
		return true
	}
	switch base {
	case "setting.json", "settings.json", "auth.json", "credentials.json",
		"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa", ".netrc", ".npmrc", ".pypirc":
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".kdbx"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	for _, seg := range []string{"/.ssh", "/.aws", "/.gnupg", "/.agent_lite/setting.json", "/.git/credentials"} {
		if strings.HasSuffix(low, seg) || strings.Contains(low, seg+"/") {
			return true
		}
	}
	return false
}

// ValidateScriptReadPath resolves rawPath against workspaceRoot and verifies
// that a read-only check_script is allowed to read it: the resolved target
// (after ~ expansion, .. cleaning, and ancestor symlink resolution) must lie
// strictly within workspaceRoot or mountedRoots, must not target any sensitive
// credential/config file (.env, setting.json, ~/.ssh, keychains, private keys),
// and must be approved by ClassifyToolCallWithRoots in ModeAutoSafe.
func ValidateScriptReadPath(workspaceRoot string, mountedRoots []string, rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", fmt.Errorf("file path is required")
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", fmt.Errorf("invalid NUL byte in path")
	}
	roots := normalizeRoots(workspaceRoot, mountedRoots)
	if len(roots) == 0 {
		return "", fmt.Errorf("workspace root is not configured for script file access")
	}
	resolved := resolveTargetPath(workspaceRoot, trimmed)
	if isSensitiveScriptFile(resolved) {
		return "", fmt.Errorf("access to sensitive credential or config path %q is denied", rawPath)
	}
	if !isWithinAnyRoot(resolved, roots) {
		return "", fmt.Errorf("path %q resolves outside allowed workspace roots", rawPath)
	}
	dec := ClassifyToolCallWithRoots(ModeAutoSafe, workspaceRoot, mountedRoots, "read", map[string]any{"path": resolved})
	if !dec.Allow {
		return "", fmt.Errorf("sandbox denied read of %q: %s", rawPath, dec.Reason)
	}
	return resolved, nil
}

// ValidateScriptGlob expands a glob pattern confined to workspaceRoot /
// mountedRoots and returns up to maxMatches validated, non-sensitive file paths.
// Patterns escaping allowed roots or explicitly targeting sensitive paths return an error.
func ValidateScriptGlob(workspaceRoot string, mountedRoots []string, pattern string, maxMatches int) ([]string, error) {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" {
		return nil, fmt.Errorf("glob pattern is required")
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return nil, fmt.Errorf("invalid NUL byte in glob pattern")
	}
	roots := normalizeRoots(workspaceRoot, mountedRoots)
	if len(roots) == 0 {
		return nil, fmt.Errorf("workspace root is not configured for script glob access")
	}
	if maxMatches <= 0 {
		maxMatches = 200
	}

	// Determine the static prefix before any glob meta-character (*, ?, [)
	// and ensure the base directory / literal target cannot escape roots or target secrets.
	expanded := expandHome(trimmed)
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(roots[0], expanded)
	}
	staticPrefix := expanded
	if idx := strings.IndexAny(expanded, "*?["); idx >= 0 {
		staticPrefix = expanded[:idx]
		if dir := filepath.Dir(staticPrefix); dir != "" {
			staticPrefix = dir
		}
	}
	resolvedAnchor := evalSymlinksNearestAncestor(filepath.Clean(staticPrefix))
	if isSensitiveScriptFile(resolvedAnchor) || isSensitiveScriptFile(expanded) {
		return nil, fmt.Errorf("glob pattern %q targets a sensitive path", pattern)
	}
	if !isWithinAnyRoot(resolvedAnchor, roots) {
		return nil, fmt.Errorf("glob pattern %q escapes allowed workspace roots", pattern)
	}

	// Build clean glob pattern under resolved workspace root if relative.
	globPat := expanded
	if !filepath.IsAbs(trimmed) && !strings.HasPrefix(trimmed, "~") {
		globPat = filepath.Join(roots[0], trimmed)
	}
	matches, err := filepath.Glob(globPat)
	if err != nil {
		return nil, fmt.Errorf("invalid glob pattern %q: %w", pattern, err)
	}

	out := make([]string, 0, min(len(matches), maxMatches))
	for _, m := range matches {
		validPath, verr := ValidateScriptReadPath(workspaceRoot, mountedRoots, m)
		if verr != nil {
			// If the pattern had no wildcards and targeted a sensitive/escaped file directly, propagate the error.
			if !strings.ContainsAny(trimmed, "*?[") {
				return nil, verr
			}
			continue
		}
		if rel, rerr := filepath.Rel(roots[0], validPath); rerr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			out = append(out, filepath.ToSlash(rel))
		} else {
			out = append(out, validPath)
		}
		if len(out) >= maxMatches {
			break
		}
	}
	return out, nil
}

func extractString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func extractStringSlice(m map[string]any, keys ...string) []string {
	if m == nil {
		return nil
	}
	for _, k := range keys {
		v, ok := m[k]
		if !ok {
			continue
		}
		switch s := v.(type) {
		case []string:
			return s
		case []any:
			var out []string
			for _, item := range s {
				if str, ok := item.(string); ok && strings.TrimSpace(str) != "" {
					out = append(out, str)
				}
			}
			return out
		}
	}
	return nil
}

// splitShellSegments splits a shell command line on unquoted &&, ||, ;, |, and newlines.
func splitShellSegments(cmd string) []string {
	var segs []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false

	flush := func() {
		s := strings.TrimSpace(cur.String())
		if s != "" {
			segs = append(segs, s)
		}
		cur.Reset()
	}

	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && !inSingle {
			cur.WriteByte(c)
			escaped = true
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(c)
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(c)
			continue
		}
		if !inSingle && !inDouble {
			if c == '\n' || c == ';' {
				flush()
				continue
			}
			if c == '|' {
				if i+1 < len(cmd) && cmd[i+1] == '|' {
					i++
				}
				flush()
				continue
			}
			if c == '&' && i+1 < len(cmd) && cmd[i+1] == '&' {
				i++
				flush()
				continue
			}
		}
		cur.WriteByte(c)
	}
	flush()
	return segs
}

// tokenizeSegment splits a single shell segment into unquoted tokens.
func tokenizeSegment(seg string) []string {
	var tokens []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	flush := func() {
		if hasToken || cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
			hasToken = false
		}
	}

	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			hasToken = true
			continue
		}
		if c == '\\' && !inSingle {
			escaped = true
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if !inSingle && !inDouble && (c == ' ' || c == '\t') {
			flush()
			continue
		}
		cur.WriteByte(c)
		hasToken = true
	}
	flush()
	return tokens
}

func isEnvAssign(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	name := tok[:eq]
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}
