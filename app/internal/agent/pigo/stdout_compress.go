package pigo

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"pi-go/pkg/ai"
	"pi-go/pkg/extensions"
)

var (
	// ANSI CSI (\x1b[...X), OSC (\x1b]...BEL or ST), and single-char Fe escapes.
	ansiEscapeRe = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

	compilerDiagRe = regexp.MustCompile(`^[^\s:]+\.(?:go|rs|ts|tsx|js|jsx|py|c|cc|cpp|h|java|kt|swift):\d+(?::\d+)?:`)
	stackFrameRe   = regexp.MustCompile(`^(?:\s+at\s+\S+|\t[^\s]+:\d+|\s*File "[^"]+", line \d+|goroutine \d+ \[)`)
	progressPctRe  = regexp.MustCompile(`(?i)(?:^\s*\d{1,3}%\s*[\[\(|#=\->]|[\[\(][#=\->\s]{4,}[\]\)]\s*\d{1,3}%|^\s*(?:downloading|fetching|extracting|resolving|unpacking)\b.*\b\d{1,3}%\s*$)`)
	pytestDotsRe   = regexp.MustCompile(`^\S+::\S+\s+PASSED(?:\s+\[\s*\d+%\])?\s*$|^\S+\.(?:py|ts|js)\s+\.{3,}(?:\s+\[\s*\d+%\])?\s*$`)
)

// StripANSIAndCR removes ANSI CSI/OSC escape sequences and collapses terminal
// carriage-return (\r) progress-bar overwrites while preserving normal line breaks.
func StripANSIAndCR(s string) string {
	if s == "" {
		return ""
	}
	hasESC := strings.IndexByte(s, '\x1b') >= 0
	hasCR := strings.IndexByte(s, '\r') >= 0
	if !hasESC && !hasCR {
		return s
	}
	out := s
	if hasESC {
		out = ansiEscapeRe.ReplaceAllString(out, "")
	}
	if strings.IndexByte(out, '\r') >= 0 {
		lines := strings.Split(out, "\n")
		for i, ln := range lines {
			// Strip trailing \r from standard CRLF first.
			ln = strings.TrimSuffix(ln, "\r")
			if strings.IndexByte(ln, '\r') >= 0 {
				parts := strings.Split(ln, "\r")
				chosen := ""
				for j := len(parts) - 1; j >= 0; j-- {
					if parts[j] != "" {
						chosen = parts[j]
						break
					}
				}
				ln = chosen
			}
			lines[i] = ln
		}
		out = strings.Join(lines, "\n")
	}
	return out
}

// isDiagnosticLine reports whether a line looks like a failure, error, panic,
// compiler diagnostic, or stack trace frame that must ALWAYS be kept verbatim.
func isDiagnosticLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if compilerDiagRe.MatchString(trimmed) || stackFrameRe.MatchString(line) {
		return true
	}
	for _, tok := range []string{
		"FAIL", "Error", "ERROR", "error:", "error[", "ERR!", "ERR_",
		"panic:", "panicked at", "fatal:", "FATAL", "Traceback (most recent call last)",
		"AssertionError", "Exception:", "Segmentation fault", "SIGSEGV",
		"Permission denied", "No such file or directory", "undefined:", "cannot ",
	} {
		if strings.Contains(line, tok) {
			return true
		}
	}
	return false
}

func isFailureBlockStart(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "--- FAIL:") ||
		strings.HasPrefix(trimmed, "FAIL\t") ||
		strings.HasPrefix(trimmed, "FAIL ") ||
		strings.HasPrefix(trimmed, "FAILED ") ||
		strings.HasPrefix(trimmed, "● ") ||
		strings.HasPrefix(trimmed, "panic:") ||
		strings.Contains(trimmed, "panicked at") ||
		strings.HasPrefix(trimmed, "Traceback (most recent call last)") ||
		strings.HasPrefix(trimmed, "goroutine ") ||
		strings.HasPrefix(trimmed, "error[E") ||
		strings.HasPrefix(trimmed, "npm ERR!") ||
		strings.HasPrefix(trimmed, "ERR_PNPM") ||
		compilerDiagRe.MatchString(trimmed)
}

func isFailureBlockReset(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "ok  \t") ||
		strings.HasPrefix(trimmed, "ok \t") ||
		strings.HasPrefix(trimmed, "?   \t") ||
		strings.HasPrefix(trimmed, "=== RUN ") ||
		strings.HasPrefix(trimmed, "--- PASS:") ||
		(strings.HasPrefix(trimmed, "test ") && strings.HasSuffix(trimmed, " ... ok"))
}

type bashCmdKind int

const (
	cmdGeneric bashCmdKind = iota
	cmdGoTest
	cmdGitStatus
	cmdGitLog
	cmdTestRunner // pytest, jest, vitest
	cmdCargo
	cmdNodePkg // npm, pnpm, yarn
	cmdListing // ls, find
)

func classifyBashCommand(command, cleaned string) bashCmdKind {
	low := strings.ToLower(strings.TrimSpace(command))
	// Inspect subcommands across chained `&&` / `;` invocations.
	segments := strings.FieldsFunc(low, func(r rune) bool {
		return r == ';' || r == '\n'
	})
	var tokens []string
	for _, seg := range segments {
		for _, sub := range strings.Split(seg, "&&") {
			sub = strings.TrimSpace(sub)
			if sub != "" {
				tokens = append(tokens, sub)
			}
		}
	}
	for i := len(tokens) - 1; i >= 0; i-- {
		seg := tokens[i]
		// Strip leading env assignments like CGO_ENABLED=0 GOOS=darwin.
		fields := strings.Fields(seg)
		for len(fields) > 0 && strings.Contains(fields[0], "=") && !strings.HasPrefix(fields[0], "-") {
			fields = fields[1:]
		}
		if len(fields) == 0 {
			continue
		}
		head := fields[0]
		if idx := strings.LastIndexByte(head, '/'); idx >= 0 {
			head = head[idx+1:]
		}
		rest := ""
		if len(fields) > 1 {
			rest = fields[1]
		}
		switch {
		case head == "go" && rest == "test":
			return cmdGoTest
		case head == "git" && rest == "status":
			return cmdGitStatus
		case head == "git" && rest == "log":
			return cmdGitLog
		case head == "pytest" || head == "py.test" || head == "jest" || head == "vitest" ||
			(head == "npx" && (rest == "jest" || rest == "vitest")) ||
			(head == "python" || head == "python3") && strings.Contains(seg, "pytest"):
			return cmdTestRunner
		case head == "cargo" && (rest == "test" || rest == "build" || rest == "check"):
			return cmdCargo
		case head == "npm" || head == "pnpm" || head == "yarn":
			return cmdNodePkg
		case (head == "ls" || head == "find") && !strings.Contains(seg, "|"):
			return cmdListing
		}
	}

	// Fallback heuristic from output shape when invoked through make/scripts.
	if strings.Contains(cleaned, "=== RUN   Test") || strings.Contains(cleaned, "[no test files]") {
		return cmdGoTest
	}
	return cmdGeneric
}

// CompressBashOutput strips ANSI/CR terminal noise and smart-folds repetitive
// passing lines from common CLI commands while preserving 100% of exit failures,
// FAIL/Error/panic lines, compiler errors, and stack traces verbatim.
// It returns (compressed, savedTokens, changed) where changed is true ONLY when
// len(compressed) < len(raw).
func CompressBashOutput(command, raw string, isError bool) (string, int, bool) {
	if isError || raw == "" {
		return raw, 0, false
	}

	cleaned := StripANSIAndCR(raw)
	kind := classifyBashCommand(command, cleaned)

	folded := foldProgressLines(cleaned)
	switch kind {
	case cmdGoTest:
		folded = foldGoTestOutput(folded)
	case cmdGitStatus:
		folded = foldGitStatusOutput(folded)
	case cmdGitLog:
		folded = foldGitLogOutput(folded)
	case cmdTestRunner:
		folded = foldTestRunnerOutput(folded)
	case cmdCargo:
		folded = foldCargoOutput(folded)
	case cmdNodePkg:
		folded = foldNodePkgOutput(folded)
	case cmdListing:
		folded = foldListingOutput(folded)
	}

	if len(folded) >= len(raw) {
		return raw, 0, false
	}
	origRunes := utf8.RuneCountInString(raw)
	compRunes := utf8.RuneCountInString(folded)
	saved := max(0, (origRunes-compRunes)/4)
	return folded, saved, true
}

func foldProgressLines(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) < 6 {
		return s
	}
	out := make([]string, 0, len(lines))
	progStreak := 0
	var lastProg string
	flushProg := func() {
		if progStreak == 0 {
			return
		}
		if progStreak > 3 {
			out = append(out, fmt.Sprintf("[... collapsed %d progress lines ...]", progStreak-1))
		}
		out = append(out, lastProg)
		progStreak = 0
		lastProg = ""
	}
	for _, ln := range lines {
		if !isDiagnosticLine(ln) && progressPctRe.MatchString(ln) {
			progStreak++
			lastProg = ln
			continue
		}
		flushProg()
		out = append(out, ln)
	}
	flushProg()
	return strings.Join(out, "\n")
}

func foldGoTestOutput(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= 10 {
		return s
	}

	isGoPassNoise := func(ln string) (kind string) {
		t := strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(t, "=== RUN "), strings.HasPrefix(t, "=== PAUSE "), strings.HasPrefix(t, "=== CONT "):
			return "run"
		case strings.HasPrefix(t, "--- PASS:"), (strings.HasPrefix(t, "PASS") && t == "PASS"):
			return "pass"
		case strings.HasPrefix(ln, "ok  \t") || strings.HasPrefix(ln, "ok \t"):
			return "ok"
		case strings.HasPrefix(ln, "?   \t") && strings.Contains(ln, "[no test files]"):
			return "notest"
		default:
			return ""
		}
	}

	noiseTotal := 0
	for _, ln := range lines {
		if !isDiagnosticLine(ln) && isGoPassNoise(ln) != "" {
			noiseTotal++
		}
	}
	if noiseTotal <= 8 {
		return s
	}

	var out []string
	inFailure := false
	keptOK := 0
	collapsed := 0
	okCount, noTestCount, passCount := 0, 0, 0

	flushCollapsed := func() {
		if collapsed == 0 {
			return
		}
		out = append(out, fmt.Sprintf("[... collapsed %d passing go test lines (%d ok, %d no-test, %d PASS) ...]",
			collapsed, okCount, noTestCount, passCount))
		collapsed = 0
		okCount, noTestCount, passCount = 0, 0, 0
	}

	for _, ln := range lines {
		if isFailureBlockStart(ln) {
			flushCollapsed()
			inFailure = true
			out = append(out, ln)
			continue
		}
		if inFailure {
			if isFailureBlockReset(ln) && !isDiagnosticLine(ln) {
				inFailure = false
			} else {
				out = append(out, ln)
				continue
			}
		}
		if isDiagnosticLine(ln) {
			flushCollapsed()
			out = append(out, ln)
			continue
		}
		nk := isGoPassNoise(ln)
		if nk == "" {
			flushCollapsed()
			out = append(out, ln)
			continue
		}
		switch nk {
		case "ok":
			okCount++
			if keptOK < 3 {
				keptOK++
				out = append(out, ln)
				continue
			}
		case "notest":
			noTestCount++
		case "pass":
			passCount++
		}
		collapsed++
	}
	flushCollapsed()
	return strings.Join(out, "\n")
}

func foldGitStatusOutput(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= 35 {
		return s
	}
	isConflict := func(ln string) bool {
		t := strings.TrimSpace(ln)
		return strings.HasPrefix(t, "both modified:") ||
			strings.HasPrefix(t, "both added:") ||
			strings.HasPrefix(t, "UU ") ||
			strings.HasPrefix(t, "AA ") ||
			isDiagnosticLine(ln)
	}
	isEntry := func(ln string) bool {
		if ln == "" || isConflict(ln) {
			return false
		}
		if strings.HasPrefix(ln, "\t") || strings.HasPrefix(ln, "  ") {
			t := strings.TrimSpace(ln)
			return !strings.HasPrefix(t, "(use \"git ")
		}
		// Short format ` M path`, `?? path`, `A  path`
		if len(ln) > 3 && ln[2] == ' ' {
			c0, c1 := ln[0], ln[1]
			const statusChars = " MADRCU?!"
			return strings.IndexByte(statusChars, c0) >= 0 && strings.IndexByte(statusChars, c1) >= 0
		}
		return false
	}

	var out []string
	keptEntries := 0
	collapsed := 0
	flush := func() {
		if collapsed > 0 {
			out = append(out, fmt.Sprintf("[... collapsed %d git status file entries ...]", collapsed))
			collapsed = 0
		}
	}
	for _, ln := range lines {
		if isEntry(ln) {
			if keptEntries < 20 {
				keptEntries++
				out = append(out, ln)
			} else {
				collapsed++
			}
			continue
		}
		flush()
		out = append(out, ln)
	}
	flush()
	return strings.Join(out, "\n")
}

func foldGitLogOutput(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= 45 {
		return s
	}
	for _, ln := range lines {
		if isDiagnosticLine(ln) {
			return s
		}
	}
	const keepHead = 30
	const keepTail = 5
	if len(lines) <= keepHead+keepTail+5 {
		return s
	}
	omitted := len(lines) - keepHead - keepTail
	out := make([]string, 0, keepHead+keepTail+1)
	out = append(out, lines[:keepHead]...)
	out = append(out, fmt.Sprintf("[... collapsed %d git log lines ...]", omitted))
	out = append(out, lines[len(lines)-keepTail:]...)
	return strings.Join(out, "\n")
}

func foldTestRunnerOutput(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= 12 {
		return s
	}
	isPassLine := func(ln string) bool {
		t := strings.TrimSpace(ln)
		if t == "" || isDiagnosticLine(ln) {
			return false
		}
		return pytestDotsRe.MatchString(t) ||
			strings.HasPrefix(t, "PASS ") ||
			strings.HasPrefix(t, "✓ ") ||
			strings.HasPrefix(t, "✔ ") ||
			strings.HasPrefix(t, "√ ")
	}
	passTotal := 0
	for _, ln := range lines {
		if isPassLine(ln) {
			passTotal++
		}
	}
	if passTotal <= 8 {
		return s
	}

	var out []string
	inFailure := false
	kept := 0
	collapsed := 0
	flush := func() {
		if collapsed > 0 {
			out = append(out, fmt.Sprintf("[... collapsed %d passing test lines ...]", collapsed))
			collapsed = 0
		}
	}
	for _, ln := range lines {
		if isFailureBlockStart(ln) {
			flush()
			inFailure = true
			out = append(out, ln)
			continue
		}
		if inFailure {
			out = append(out, ln)
			continue
		}
		if isPassLine(ln) {
			if kept < 3 {
				kept++
				out = append(out, ln)
			} else {
				collapsed++
			}
			continue
		}
		flush()
		out = append(out, ln)
	}
	flush()
	return strings.Join(out, "\n")
}

func foldCargoOutput(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= 10 {
		return s
	}
	isCargoNoise := func(ln string) bool {
		if isDiagnosticLine(ln) {
			return false
		}
		t := strings.TrimSpace(ln)
		for _, pfx := range []string{"Compiling ", "Downloading ", "Downloaded ", "Checking ", "Fresh ", "Locking "} {
			if strings.HasPrefix(t, pfx) {
				return true
			}
		}
		return strings.HasPrefix(t, "test ") && strings.HasSuffix(t, " ... ok")
	}

	noiseTotal := 0
	for _, ln := range lines {
		if isCargoNoise(ln) {
			noiseTotal++
		}
	}
	if noiseTotal <= 6 {
		return s
	}

	var out []string
	inFailure := false
	kept := 0
	collapsed := 0
	flush := func() {
		if collapsed > 0 {
			out = append(out, fmt.Sprintf("[... collapsed %d cargo build/test lines ...]", collapsed))
			collapsed = 0
		}
	}
	for _, ln := range lines {
		if isFailureBlockStart(ln) {
			flush()
			inFailure = true
			out = append(out, ln)
			continue
		}
		if inFailure {
			out = append(out, ln)
			continue
		}
		if isCargoNoise(ln) {
			if kept < 3 {
				kept++
				out = append(out, ln)
			} else {
				collapsed++
			}
			continue
		}
		flush()
		out = append(out, ln)
	}
	flush()
	return strings.Join(out, "\n")
}

func foldNodePkgOutput(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= 12 {
		return s
	}
	isPkgNoise := func(ln string) bool {
		if isDiagnosticLine(ln) {
			return false
		}
		t := strings.TrimSpace(ln)
		for _, pfx := range []string{
			"Progress: resolved ", "Packages: +", "npm http ", "npm timing ",
			"npm info ", "├── ", "└── ", "│   ", "├─ ", "└─ ",
			"GET 200 ", "resolving ", "fetching ", "linking ",
		} {
			if strings.HasPrefix(t, pfx) {
				return true
			}
		}
		return false
	}

	var out []string
	kept := 0
	collapsed := 0
	flush := func() {
		if collapsed > 0 {
			out = append(out, fmt.Sprintf("[... collapsed %d package manager progress lines ...]", collapsed))
			collapsed = 0
		}
	}
	for _, ln := range lines {
		if isPkgNoise(ln) {
			if kept < 3 {
				kept++
				out = append(out, ln)
			} else {
				collapsed++
			}
			continue
		}
		flush()
		out = append(out, ln)
	}
	flush()
	return strings.Join(out, "\n")
}

func foldListingOutput(s string) string {
	lines := strings.Split(s, "\n")
	const threshold = 60
	const headKeep = 25
	const tailKeep = 10
	if len(lines) <= threshold {
		return s
	}
	var out []string
	out = append(out, lines[:headKeep]...)
	collapsed := 0
	var midDiags []string
	for _, ln := range lines[headKeep : len(lines)-tailKeep] {
		if isDiagnosticLine(ln) {
			midDiags = append(midDiags, ln)
		} else {
			collapsed++
		}
	}
	out = append(out, midDiags...)
	if collapsed > 0 {
		out = append(out, fmt.Sprintf("[... collapsed %d listing lines (total %d lines) ...]", collapsed, len(lines)))
	}
	out = append(out, lines[len(lines)-tailKeep:]...)
	return strings.Join(out, "\n")
}

func (b *Backend) handleBashStdoutCompress(ev extensions.ToolResultEvent) (*extensions.ToolResultPatch, error) {
	if ev.ToolName != "bash" || ev.IsError || len(ev.Content) == 0 {
		return nil, nil
	}
	cmd, _ := ev.Input["command"].(string)

	var patched []ai.ContentBlock
	totalSaved := 0
	anyReduced := false

	for i, blk := range ev.Content {
		if blk.Type != ai.ContentText || blk.Text == "" {
			if patched != nil {
				patched = append(patched, blk)
			}
			continue
		}
		comp, saved, changed := CompressBashOutput(cmd, blk.Text, ev.IsError)
		if !changed {
			if patched != nil {
				patched = append(patched, blk)
			}
			continue
		}
		if patched == nil {
			patched = make([]ai.ContentBlock, 0, len(ev.Content))
			patched = append(patched, ev.Content[:i]...)
		}
		cp := blk
		cp.Text = comp
		patched = append(patched, cp)
		totalSaved += saved
		anyReduced = true
	}

	if !anyReduced {
		return nil, nil
	}
	if b != nil && b.tokenEcon != nil {
		b.tokenEcon.savedTokens.Add(int64(totalSaved))
		b.tokenEcon.compressedCmds.Add(1)
	}
	return &extensions.ToolResultPatch{Content: patched}, nil
}
