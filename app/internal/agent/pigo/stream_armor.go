package pigo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"pi-go/pkg/agent"
	"pi-go/pkg/ai"
	"pi-go/pkg/extensions"
)

const (
	// DefaultStreamStallTimeout cancels a hung active LLM stream when no SSE
	// events arrive within 95s (paused automatically while any tool/confirm card runs).
	DefaultStreamStallTimeout = 95 * time.Second

	// Degenerate repetition loop thresholds for ThinkDelta / TextDelta streams.
	RepetitionMinBlockRunes = 96
	RepetitionMinRepeats    = 5
	maxRepetitionTailRunes  = 8192
	maxRepetitionBlockCheck = 1024

	// Within-turn identical tool-call circuit breaker thresholds.
	CircuitBreakerErrorThreshold  = 3
	CircuitBreakerRepeatThreshold = 6
	CircuitBreakerBlockReason     = "Circuit breaker: identical tool call repeated without progress; change approach or ask the user."

	// Tool-argument runaway detector thresholds (AssistantEventToolCallDelta).
	// Once one tool call's streamed arguments pass ToolArgsRunawayMinBytes, the
	// last ToolArgsRunawayTailBytes are checked (every
	// ToolArgsRunawayCheckEveryBytes) for a unit of at most
	// ToolArgsRunawayMaxUnitRunes runes repeating over the whole window, with
	// at most 1/ToolArgsRunawayMismatchDivisor positions deviating.
	ToolArgsRunawayMinBytes        = 16 * 1024
	ToolArgsRunawayTailBytes       = 8 * 1024
	ToolArgsRunawayCheckEveryBytes = 1024
	ToolArgsRunawayMaxUnitRunes    = 256
	ToolArgsRunawayMinRepeats      = 8
	ToolArgsRunawayMismatchDivisor = 64
	toolArgsRunawayErrorText       = "Tool-argument runaway loop detected: model kept repeating the same fragment inside a tool call's arguments; stopped stream before the tool ran so you can retry or rephrase."
)

var (
	// Matches complete DeepSeek DSML tags with either fullwidth `｜` (U+FF5C) or ASCII `|`.
	dsmlCompleteTagRe = regexp.MustCompile(`(?i)</?(?:｜|\|)\s*DSML\s*(?:｜|\|)[^>]*>`)
	// Matches an unclosed trailing DSML tag at the very end of a finalized message.
	dsmlTrailingOpenRe = regexp.MustCompile(`(?i)</?(?:｜|\|)\s*DSML\s*(?:｜|\|)[^>]*$`)
)

var dsmlCanonicalPrefixes = []string{
	"<｜DSML｜",
	"</｜DSML｜",
	"<|DSML|",
	"</|DSML|",
}

// ScrubDSMLTags removes leaked DeepSeek `<｜DSML｜...>` / `</｜DSML｜...>` /
// `<|DSML|...>` tags from text.
func ScrubDSMLTags(s string) string {
	if s == "" || (!strings.Contains(s, "DSML") && !strings.Contains(s, "dsml")) {
		return s
	}
	out := dsmlCompleteTagRe.ReplaceAllString(s, "")
	out = dsmlTrailingOpenRe.ReplaceAllString(out, "")
	return out
}

// dsmlStreamScrubber strips DSML tags across arbitrary streaming TextDelta chunk boundaries.
type dsmlStreamScrubber struct {
	pending string
}

func isPotentialDSMLPrefix(tail string) bool {
	if tail == "" || tail[0] != '<' || len(tail) > 512 {
		return false
	}
	if strings.IndexByte(tail, '>') >= 0 {
		return false
	}
	lowTail := strings.ToLower(tail)
	for _, pfx := range dsmlCanonicalPrefixes {
		lowPfx := strings.ToLower(pfx)
		if len(lowTail) <= len(lowPfx) {
			if strings.HasPrefix(lowPfx, lowTail) {
				return true
			}
		} else if strings.HasPrefix(lowTail, lowPfx) {
			// Already matched `<｜DSML｜...` and waiting for closing `>`.
			return true
		}
	}
	return false
}

func (f *dsmlStreamScrubber) Push(delta string) string {
	if f.pending == "" && strings.IndexByte(delta, '<') < 0 {
		return delta
	}
	buf := f.pending + delta
	f.pending = ""

	if strings.Contains(buf, "DSML") || strings.Contains(buf, "dsml") {
		buf = dsmlCompleteTagRe.ReplaceAllString(buf, "")
	}

	lastLt := strings.LastIndexByte(buf, '<')
	if lastLt >= 0 && strings.IndexByte(buf[lastLt:], '>') < 0 {
		tail := buf[lastLt:]
		if isPotentialDSMLPrefix(tail) {
			f.pending = tail
			return buf[:lastLt]
		}
	}
	return buf
}

func (f *dsmlStreamScrubber) Flush() string {
	if f.pending == "" {
		return ""
	}
	rem := ScrubDSMLTags(f.pending)
	f.pending = ""
	return rem
}

func scrubMessageDSML(msg *ai.Message) bool {
	if msg == nil || msg.Role != ai.RoleAssistant {
		return false
	}
	changed := false
	if !msg.ContentIsBlocks {
		cleaned := ScrubDSMLTags(msg.RawText)
		if cleaned != msg.RawText {
			msg.RawText = cleaned
			changed = true
		}
		return changed
	}
	for i := range msg.Content {
		if msg.Content[i].Type == ai.ContentText {
			cleaned := ScrubDSMLTags(msg.Content[i].Text)
			if cleaned != msg.Content[i].Text {
				msg.Content[i].Text = cleaned
				changed = true
			}
		}
	}
	return changed
}

// --- Loose Tool-Call JSON Repair / Coercion ---

// RepairLooseToolJSON repairs common malformed LLM tool-argument JSON strings:
//   - strips Markdown ```json ... ``` / ``` ... ``` fences (even unclosed trailing fences)
//   - escapes raw control characters / invalid backslashes inside JSON string literals
//   - removes trailing commas before `}` or `]` outside string literals
//   - balances a single missing trailing `}` (or `]}`) after a closed value
//
// It never closes an unterminated string literal (PM-043): a string cut off
// mid-value means the model's output was truncated, and "repairing" it would
// run the tool with silently shortened content (e.g. a half-written file).
func RepairLooseToolJSON(raw string) (string, map[string]any, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "{}", map[string]any{}, nil
	}

	tryParseObj := func(candidate string) (map[string]any, bool) {
		var v any
		if err := json.Unmarshal([]byte(candidate), &v); err != nil {
			return nil, false
		}
		m, ok := v.(map[string]any)
		if !ok || m == nil {
			return nil, false
		}
		return m, true
	}

	if m, ok := tryParseObj(s); ok {
		return s, m, nil
	}

	// 1. Strip Markdown code fences (```json ... ``` or unclosed ```json ...).
	s = stripLooseMarkdownFence(s)
	if m, ok := tryParseObj(s); ok {
		return s, m, nil
	}

	// If leading prose precedes `{`, slice from the first `{`.
	if brace := strings.IndexByte(s, '{'); brace > 0 {
		s = strings.TrimSpace(s[brace:])
	}

	// 2. Escape raw control characters and invalid backslashes inside strings.
	s = ai.RepairJSON(s)

	// 3. Strip trailing commas before `}` or `]` outside string literals.
	s = stripTrailingJSONCommas(s)
	if m, ok := tryParseObj(s); ok {
		return s, m, nil
	}

	// 4. Balance a single missing trailing `}` (or `]}`), then re-strip
	// trailing commas. Refused when the text ends inside a string literal.
	if balanced, ok := balanceSingleMissingClose(s); ok {
		balanced = stripTrailingJSONCommas(balanced)
		if m, ok := tryParseObj(balanced); ok {
			return balanced, m, nil
		}
	}

	// Final fallback: trim trailing junk after the last `}` if extra commentary followed.
	if lastBrace := strings.LastIndexByte(s, '}'); lastBrace > 0 && lastBrace < len(s)-1 {
		trimmedObj := stripTrailingJSONCommas(s[:lastBrace+1])
		if m, ok := tryParseObj(trimmedObj); ok {
			return trimmedObj, m, nil
		}
	}

	return "", nil, errors.New("unable to repair malformed tool arguments JSON")
}

func stripLooseMarkdownFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		rest := s[3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			firstLine := strings.TrimSpace(rest[:nl])
			if firstLine == "" || strings.EqualFold(firstLine, "json") || strings.EqualFold(firstLine, "jsonc") || strings.EqualFold(firstLine, "javascript") {
				s = strings.TrimSpace(rest[nl+1:])
			}
		} else if len(rest) >= 4 && strings.EqualFold(rest[:4], "json") {
			s = strings.TrimSpace(rest[4:])
		} else {
			s = strings.TrimSpace(rest)
		}
	}
	if strings.HasSuffix(s, "```") {
		s = strings.TrimSpace(s[:len(s)-3])
	}
	return s
}

func stripTrailingJSONCommas(s string) string {
	var out bytes.Buffer
	out.Grow(len(s))
	inString := false
	escaped := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			out.WriteByte(c)
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out.WriteByte(c)
			continue
		}
		if c == ',' {
			// Look ahead past whitespace to see if next non-space token is `}` or `]` or EOF.
			j := i + 1
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r') {
				j++
			}
			if j >= len(s) || s[j] == '}' || s[j] == ']' {
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.String()
}

// balanceSingleMissingClose appends a single missing `}` (or `]}`) to s. It
// reports false, leaving s unchanged, when s ends inside an unclosed string
// literal (escapes honored): closing it would hide a truncated value (PM-043).
func balanceSingleMissingClose(s string) (string, bool) {
	var stack []byte
	inString := false
	escaped := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) > 0 && stack[len(stack)-1] == c {
				stack = stack[:len(stack)-1]
			}
		}
	}

	if inString {
		return s, false
	}
	out := strings.TrimRight(s, " \t\n\r,")

	// Balance up to a missing inner `]` + missing outer `}` (including the common single missing `}`).
	if len(stack) == 1 && stack[0] == '}' {
		return out + "}", true
	}
	if len(stack) == 2 && stack[1] == ']' && stack[0] == '}' {
		return out + "]}", true
	}
	return out, true
}

func extractRawFromArgumentsError(argErr string) string {
	const marker = "Received arguments:\n"
	if idx := strings.Index(argErr, marker); idx >= 0 {
		return argErr[idx+len(marker):]
	}
	return argErr
}

func repairMessageToolCalls(msg *ai.Message) bool {
	if msg == nil || msg.Role != ai.RoleAssistant || !msg.ContentIsBlocks {
		return false
	}
	changed := false
	for i := range msg.Content {
		blk := &msg.Content[i]
		if blk.Type != ai.ContentToolCall || blk.ArgumentsError == "" {
			continue
		}
		raw := extractRawFromArgumentsError(blk.ArgumentsError)
		if _, parsed, err := RepairLooseToolJSON(raw); err == nil && parsed != nil {
			blk.Arguments = parsed
			blk.ArgumentsError = ""
			changed = true
		}
	}
	return changed
}

// --- Degenerate Reasoning / Text Repetition Detector ---

// DetectDegenerateRepetition reports whether s ends with (or contains) the exact
// same non-trivial block of >= minBlockRunes repeated >= minRepeats times back-to-back.
func DetectDegenerateRepetition(s string, minBlockRunes, minRepeats int) bool {
	if minBlockRunes <= 0 {
		minBlockRunes = RepetitionMinBlockRunes
	}
	if minRepeats < 2 {
		minRepeats = RepetitionMinRepeats
	}
	if len(s) < minBlockRunes*minRepeats {
		return false
	}
	runes := []rune(s)
	if len(runes) < minBlockRunes*minRepeats {
		return false
	}
	// Scan prefixes cleanly so detection triggers even if a few trailing chars followed the 5th repeat.
	for end := minBlockRunes * minRepeats; end <= len(runes); end += 16 {
		if hasTailBlockRepeat(runes[:end], minBlockRunes, minRepeats) {
			return true
		}
	}
	return hasTailBlockRepeat(runes, minBlockRunes, minRepeats)
}

func primitivePeriodRunes(block []rune) int {
	n := len(block)
	if n <= 1 {
		return n
	}
	pi := make([]int, n)
	for i := 1; i < n; i++ {
		j := pi[i-1]
		for j > 0 && block[i] != block[j] {
			j = pi[j-1]
		}
		if block[i] == block[j] {
			j++
		}
		pi[i] = j
	}
	p := n - pi[n-1]
	if p > 0 && n%p == 0 {
		return p
	}
	return n
}

func hasTailBlockRepeat(runes []rune, minBlockRunes, minRepeats int) bool {
	n := len(runes)
	maxL := min(n/minRepeats, maxRepetitionBlockCheck)
	if maxL < minBlockRunes {
		return false
	}
	last := runes[n-1]
	for L := minBlockRunes; L <= maxL; L++ {
		// Fast O(1) anchor filter before slice comparisons.
		if runes[n-1-L] != last || runes[n-1-2*L] != last || runes[n-L] != runes[n-2*L] {
			continue
		}
		block := runes[n-L : n]
		matched := true
		for k := 2; k <= minRepeats; k++ {
			if !slices.Equal(runes[n-k*L:n-(k-1)*L], block) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		// Ensure the block's true primitive period is >= minBlockRunes (so short
		// dividers like "---" or <96-rune phrases don't false-positive at 2*P or 20*P).
		if primitivePeriodRunes(block) < minBlockRunes {
			continue
		}
		// Require non-trivial content (at least 8 non-space runes).
		nonSpace := 0
		for _, r := range block {
			if !unicode.IsSpace(r) {
				nonSpace++
				if nonSpace >= 8 {
					return true
				}
			}
		}
	}
	return false
}

type rollingRepeatDetector struct {
	buf       []rune
	sinceLast int
}

func (d *rollingRepeatDetector) AppendAndCheck(delta string) bool {
	if delta == "" {
		return false
	}
	for _, r := range delta {
		d.buf = append(d.buf, r)
		d.sinceLast++
	}
	if len(d.buf) > maxRepetitionTailRunes {
		excess := len(d.buf) - maxRepetitionTailRunes
		copy(d.buf, d.buf[excess:])
		d.buf = d.buf[:maxRepetitionTailRunes]
	}
	minNeed := RepetitionMinBlockRunes * RepetitionMinRepeats
	if len(d.buf) < minNeed {
		return false
	}
	if hasTailBlockRepeat(d.buf, RepetitionMinBlockRunes, RepetitionMinRepeats) {
		return true
	}
	// If a huge single delta pushed well past the 5th repetition boundary, also scan windows inside the new tail.
	if d.sinceLast >= 32 {
		startEnd := max(minNeed, len(d.buf)-d.sinceLast)
		d.sinceLast = 0
		for end := startEnd; end < len(d.buf); end += 8 {
			if hasTailBlockRepeat(d.buf[:end], RepetitionMinBlockRunes, RepetitionMinRepeats) {
				return true
			}
		}
	}
	return false
}

// --- Tool-Argument Runaway Detector ---

// DetectToolArgsRunaway reports whether the tail of args is dominated by one
// repeating unit of at most maxUnitRunes runes: every rune of the window
// equals the rune one unit earlier, except for at most
// len(window)/ToolArgsRunawayMismatchDivisor positions, and the unit repeats
// at least ToolArgsRunawayMinRepeats times. Args shorter than
// ToolArgsRunawayMinBytes never trip.
func DetectToolArgsRunaway(args string, maxUnitRunes int) bool {
	if len(args) < ToolArgsRunawayMinBytes {
		return false
	}
	if maxUnitRunes <= 0 {
		maxUnitRunes = ToolArgsRunawayMaxUnitRunes
	}
	return hasDominantRepeatingUnit(toolArgsTailRunes([]byte(args)), maxUnitRunes)
}

// toolArgsTailRunes returns the last ToolArgsRunawayTailBytes of b as runes,
// starting on a rune boundary.
func toolArgsTailRunes(b []byte) []rune {
	if len(b) > ToolArgsRunawayTailBytes {
		cut := len(b) - ToolArgsRunawayTailBytes
		for cut < len(b) && !utf8.RuneStart(b[cut]) {
			cut++
		}
		b = b[cut:]
	}
	return []rune(string(b))
}

func hasDominantRepeatingUnit(window []rune, maxUnitRunes int) bool {
	n := len(window)
	if n == 0 {
		return false
	}
	budget := n / ToolArgsRunawayMismatchDivisor
	maxP := min(maxUnitRunes, n/ToolArgsRunawayMinRepeats)
	for p := 1; p <= maxP; p++ {
		mismatches := 0
		for i := p; i < n; i++ {
			if window[i] != window[i-p] {
				mismatches++
				if mismatches > budget {
					break
				}
			}
		}
		if mismatches <= budget {
			return true
		}
	}
	return false
}

// toolArgsRunawayDetector accumulates one streaming tool call's argument
// deltas, keeping only a bounded tail.
type toolArgsRunawayDetector struct {
	total      int
	sinceCheck int
	tail       []byte
}

func (d *toolArgsRunawayDetector) Reset() {
	d.total = 0
	d.sinceCheck = 0
	d.tail = d.tail[:0]
}

func (d *toolArgsRunawayDetector) AppendAndCheck(delta string) bool {
	if delta == "" {
		return false
	}
	d.total += len(delta)
	d.sinceCheck += len(delta)
	d.tail = append(d.tail, delta...)
	if len(d.tail) > 2*ToolArgsRunawayTailBytes {
		cut := len(d.tail) - ToolArgsRunawayTailBytes
		for cut < len(d.tail) && !utf8.RuneStart(d.tail[cut]) {
			cut++
		}
		d.tail = append(d.tail[:0], d.tail[cut:]...)
	}
	if d.total < ToolArgsRunawayMinBytes || d.sinceCheck < ToolArgsRunawayCheckEveryBytes {
		return false
	}
	d.sinceCheck = 0
	return hasDominantRepeatingUnit(toolArgsTailRunes(d.tail), ToolArgsRunawayMaxUnitRunes)
}

// --- Within-Turn Circuit Breaker & Stream Armor State ---

// CanonicalToolCallHash computes a deterministic SHA-256 hash of (toolName, canonicalArgs).
func CanonicalToolCallHash(toolName string, args map[string]any) string {
	normName := strings.TrimSpace(toolName)
	if args == nil {
		args = map[string]any{}
	}
	rawArgs, _ := json.Marshal(args) // Go's encoding/json deterministically sorts map keys.
	h := sha256.New()
	_, _ = h.Write([]byte(normName))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(rawArgs)
	return hex.EncodeToString(h.Sum(nil))
}

func hashToolExecutionResult(res *agent.ToolResult, isErr bool) string {
	h := sha256.New()
	if isErr {
		_, _ = h.Write([]byte("err:1\x00"))
	} else {
		_, _ = h.Write([]byte("err:0\x00"))
	}
	if res != nil {
		for _, c := range res.Content {
			_, _ = h.Write([]byte(c.Type))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(c.Text))
			_, _ = h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

type streamArmor struct {
	stallTimeout    time.Duration
	activeToolExecs atomic.Int32

	mu                 sync.Mutex
	lastCallSig        string
	lastOutHash        string
	consecutiveErrors  int
	consecutiveSameOut int
	userPromptReset    bool
	inFlightSigs       map[string]string
	blockedCallIDs     map[string]bool
	pendingError       string
}

func newStreamArmor(stallTimeout time.Duration) *streamArmor {
	if stallTimeout == 0 {
		stallTimeout = DefaultStreamStallTimeout
	}
	return &streamArmor{
		stallTimeout:   stallTimeout,
		inFlightSigs:   make(map[string]string),
		blockedCallIDs: make(map[string]bool),
	}
}

func (sa *streamArmor) resetCircuitBreaker() {
	sa.mu.Lock()
	sa.lastCallSig = ""
	sa.lastOutHash = ""
	sa.consecutiveErrors = 0
	sa.consecutiveSameOut = 0
	sa.userPromptReset = false
	clear(sa.inFlightSigs)
	clear(sa.blockedCallIDs)
	sa.mu.Unlock()
}

func (sa *streamArmor) setPendingError(msg string) {
	sa.mu.Lock()
	if sa.pendingError == "" {
		sa.pendingError = msg
	}
	sa.mu.Unlock()
}

func (sa *streamArmor) takePendingError() string {
	sa.mu.Lock()
	msg := sa.pendingError
	sa.pendingError = ""
	sa.mu.Unlock()
	return msg
}

func (sa *streamArmor) Extension() extensions.InlineExtension {
	return extensions.NewExtension("stream-armor", func(api extensions.API) error {
		api.OnSessionStart(func(_ extensions.Context, _ extensions.SessionStartEvent) error {
			sa.activeToolExecs.Store(0)
			sa.resetCircuitBreaker()
			return nil
		})
		api.OnSessionSwitch(func(_ extensions.Context, _ extensions.SessionSwitchEvent) error {
			sa.activeToolExecs.Store(0)
			sa.resetCircuitBreaker()
			return nil
		})
		api.OnBeforeAgentStart(func(_ extensions.Context, _ extensions.BeforeAgentStartEvent) (*extensions.BeforeAgentStartResult, error) {
			sa.mu.Lock()
			sa.userPromptReset = true
			sa.pendingError = ""
			sa.mu.Unlock()
			sa.resetCircuitBreaker()
			return nil, nil
		})
		api.OnAgentStart(func(_ extensions.Context, _ extensions.AgentStartEvent) error {
			sa.activeToolExecs.Store(0)
			sa.resetCircuitBreaker()
			return nil
		})
		api.OnMessageStart(func(_ extensions.Context, ev extensions.MessageEvent) error {
			if ev.Message.Role == ai.RoleUser {
				sa.resetCircuitBreaker()
			}
			return nil
		})
		api.OnTurnStart(func(_ extensions.Context, ev extensions.TurnStartEvent) error {
			sa.mu.Lock()
			needReset := ev.TurnIndex == 0 || sa.userPromptReset
			sa.mu.Unlock()
			if needReset {
				sa.resetCircuitBreaker()
			}
			return nil
		})
		api.OnMessageEnd(func(_ extensions.Context, ev extensions.MessageEvent) (*ai.Message, error) {
			if ev.Message.Role != ai.RoleAssistant {
				return nil, nil
			}
			cp := ev.Message.Clone()
			c1 := scrubMessageDSML(&cp)
			c2 := repairMessageToolCalls(&cp)
			if c1 || c2 {
				return &cp, nil
			}
			return nil, nil
		})
		api.OnToolCall(func(_ extensions.Context, ev extensions.ToolCallEvent) (*extensions.ToolCallResult, error) {
			sig := CanonicalToolCallHash(ev.ToolName, ev.Input)
			sa.mu.Lock()
			defer sa.mu.Unlock()
			if sig == sa.lastCallSig && (sa.consecutiveErrors >= CircuitBreakerErrorThreshold || sa.consecutiveSameOut >= CircuitBreakerRepeatThreshold) {
				if ev.ToolCallID != "" {
					sa.blockedCallIDs[ev.ToolCallID] = true
				}
				return &extensions.ToolCallResult{
					Block:  true,
					Reason: CircuitBreakerBlockReason,
				}, nil
			}
			if ev.ToolCallID != "" {
				sa.inFlightSigs[ev.ToolCallID] = sig
			}
			return nil, nil
		})
		api.OnToolExecutionStart(func(_ extensions.Context, _ extensions.ToolExecutionEvent) error {
			sa.activeToolExecs.Add(1)
			return nil
		})
		api.OnToolExecutionEnd(func(_ extensions.Context, ev extensions.ToolExecutionEvent) error {
			for {
				cur := sa.activeToolExecs.Load()
				if cur <= 0 || sa.activeToolExecs.CompareAndSwap(cur, cur-1) {
					break
				}
			}

			sa.mu.Lock()
			defer sa.mu.Unlock()

			if ev.ToolCallID != "" && sa.blockedCallIDs[ev.ToolCallID] {
				delete(sa.blockedCallIDs, ev.ToolCallID)
				delete(sa.inFlightSigs, ev.ToolCallID)
				return nil
			}

			sig, ok := sa.inFlightSigs[ev.ToolCallID]
			if ev.ToolCallID != "" {
				delete(sa.inFlightSigs, ev.ToolCallID)
			}
			if !ok {
				sig = CanonicalToolCallHash(ev.ToolName, ev.Args)
			}
			outHash := hashToolExecutionResult(ev.Result, ev.IsError)

			if sig != sa.lastCallSig {
				sa.lastCallSig = sig
				sa.lastOutHash = outHash
				sa.consecutiveSameOut = 1
				if ev.IsError {
					sa.consecutiveErrors = 1
				} else {
					sa.consecutiveErrors = 0
				}
				return nil
			}

			if ev.IsError {
				sa.consecutiveErrors++
			} else {
				sa.consecutiveErrors = 0
			}
			if outHash == sa.lastOutHash {
				sa.consecutiveSameOut++
			} else {
				sa.lastOutHash = outHash
				sa.consecutiveSameOut = 1
			}
			return nil
		})
		api.OnAgentEnd(func(_ extensions.Context, _ extensions.AgentEndEvent) error {
			sa.activeToolExecs.Store(0)
			return nil
		})
		return nil
	})
}

// wrapStreamFn wraps the backend's StreamFn with:
//  1. Live DSML orphan tag scrubbing across streaming TextDelta chunks + final Message
//  2. Automatic loose JSON repair on finished assistant ToolCall blocks
//  3. Degenerate reasoning/text repetition loop detection (>=96 runes x >=5 repeats -> Abort + Error)
//     and tool-argument runaway detection (>16 KB args dominated by a <=256-rune unit -> Abort + Error)
//  4. 95s stream-idle stall watchdog (paused while any tool/HITL confirmation card is running)
func (b *Backend) wrapStreamFn(base ai.StreamFn) ai.StreamFn {
	return func(sCtx context.Context, model ai.Model, tx ai.TranscriptContext, sOpts ai.StreamOptions) *ai.EventStream {
		fn := base
		if fn == nil {
			if rt := b.inner.Runtime(); rt != nil && rt.Registry() != nil {
				fn = rt.Registry().Stream
			}
		}
		if fn == nil {
			s := ai.NewEventStream(1)
			errMsg := ai.Message{
				Role:         ai.RoleAssistant,
				StopReason:   ai.StopError,
				ErrorMessage: "model stream unavailable",
				Timestamp:    ai.NowMillis(),
			}
			s.End(&errMsg)
			return s
		}

		// OpenAI's Responses API takes its prompt cache key from the session ID.
		// Other providers cache by prefix or use the ID as an identity.
		if b.cfg.CacheKey != "" && strings.Contains(model.API, "responses") {
			sOpts.SessionID = b.cfg.CacheKey
		}

		reqCtx, reqCancel := context.WithCancel(sCtx)
		upstream := fn(reqCtx, model, tx, sOpts)
		if upstream == nil {
			reqCancel()
			return nil
		}

		guarded := ai.NewEventStream(32)
		stallTimeout := b.armor.stallTimeout

		go func() {
			defer reqCancel()

			upEvents := upstream.Events()
			drainRemaining := func() {
				go func() {
					for range upEvents {
					}
				}()
			}

			var dsml dsmlStreamScrubber
			var thinkLoop rollingRepeatDetector
			var textLoop rollingRepeatDetector
			var toolArgs toolArgsRunawayDetector
			var lastPartial *ai.Message

			var lastActivity atomic.Int64
			lastActivity.Store(time.Now().UnixNano())

			var ticker *time.Ticker
			var tickCh <-chan time.Time
			if stallTimeout > 0 {
				interval := min(stallTimeout/4, 250*time.Millisecond)
				if interval < 5*time.Millisecond {
					interval = 5 * time.Millisecond
				}
				ticker = time.NewTicker(interval)
				defer ticker.Stop()
				tickCh = ticker.C
			}

			abortWithWatchdogError := func(errText string) {
				b.armor.setPendingError(errText)
				reqCancel()
				go func() { _ = b.Abort() }()

				var final ai.Message
				if lastPartial != nil {
					final = lastPartial.Clone()
				} else {
					final = ai.Message{
						Role:            ai.RoleAssistant,
						Content:         []ai.ContentBlock{},
						ContentIsBlocks: true,
						API:             model.API,
						Provider:        model.Provider,
						Model:           model.ID,
						Timestamp:       ai.NowMillis(),
					}
				}
				scrubMessageDSML(&final)
				final.StopReason = ai.StopAborted
				final.ErrorMessage = errText
				guarded.Push(ai.AssistantMessageEvent{
					Type:   ai.AssistantEventError,
					Reason: ai.StopAborted,
					Error:  &final,
				})
				guarded.End(&final)
				drainRemaining()
			}

			for {
				select {
				case <-sCtx.Done():
					reqCancel()
					grace := time.NewTimer(25 * time.Millisecond)
					select {
					case _, ok := <-upEvents:
						grace.Stop()
						if !ok {
							final := upstream.Result()
							scrubMessageDSML(&final)
							repairMessageToolCalls(&final)
							guarded.End(&final)
							return
						}
					case <-grace.C:
					}
					var final ai.Message
					if lastPartial != nil {
						final = lastPartial.Clone()
					} else {
						final = ai.Message{
							Role:       ai.RoleAssistant,
							StopReason: ai.StopAborted,
							Timestamp:  ai.NowMillis(),
						}
					}
					scrubMessageDSML(&final)
					final.StopReason = ai.StopAborted
					guarded.End(&final)
					drainRemaining()
					return

				case <-tickCh:
					// Pause stall timer while any tool execution / 120s HITL confirm card is active.
					if b.armor.activeToolExecs.Load() > 0 {
						lastActivity.Store(time.Now().UnixNano())
						continue
					}
					idle := time.Duration(time.Now().UnixNano() - lastActivity.Load())
					if idle >= stallTimeout {
						abortWithWatchdogError(fmt.Sprintf(
							"Model stream stalled for %s without progress; cancelled hung request so you can retry.",
							stallTimeout.Round(time.Millisecond),
						))
						return
					}

				case ev, ok := <-upEvents:
					if !ok {
						if rem := dsml.Flush(); rem != "" {
							var p *ai.Message
							if lastPartial != nil {
								cp := lastPartial.Clone()
								scrubMessageDSML(&cp)
								p = &cp
							}
							guarded.Push(ai.AssistantMessageEvent{
								Type:    ai.AssistantEventTextDelta,
								Delta:   rem,
								Partial: p,
							})
						}
						final := upstream.Result()
						scrubMessageDSML(&final)
						repairMessageToolCalls(&final)
						guarded.End(&final)
						return
					}

					lastActivity.Store(time.Now().UnixNano())
					if ev.Partial != nil {
						cp := ev.Partial.Clone()
						scrubMessageDSML(&cp)
						repairMessageToolCalls(&cp)
						ev.Partial = &cp
						lastPartial = &cp
					}
					if ev.Message != nil {
						cp := ev.Message.Clone()
						scrubMessageDSML(&cp)
						repairMessageToolCalls(&cp)
						ev.Message = &cp
						lastPartial = &cp
					}

					switch ev.Type {
					case ai.AssistantEventThinkingDelta:
						if thinkLoop.AppendAndCheck(ev.Delta) {
							abortWithWatchdogError("Reasoning loop detected: model repeated the same reasoning block multiple times; stopped stream so you can retry or rephrase.")
							return
						}
					case ai.AssistantEventTextDelta:
						if textLoop.AppendAndCheck(ev.Delta) {
							abortWithWatchdogError("Output repetition loop detected: model repeated the same text block multiple times; stopped stream so you can retry or rephrase.")
							return
						}
						cleaned := dsml.Push(ev.Delta)
						if cleaned == "" {
							continue
						}
						ev.Delta = cleaned
					case ai.AssistantEventToolCallStart, ai.AssistantEventToolCallEnd:
						// Tool calls stream one after another; each gets its own budget.
						toolArgs.Reset()
					case ai.AssistantEventToolCallDelta:
						if toolArgs.AppendAndCheck(ev.Delta) {
							abortWithWatchdogError(toolArgsRunawayErrorText)
							return
						}
					case ai.AssistantEventTextEnd, ai.AssistantEventDone:
						if rem := dsml.Flush(); rem != "" {
							guarded.Push(ai.AssistantMessageEvent{
								Type:    ai.AssistantEventTextDelta,
								Delta:   rem,
								Partial: lastPartial,
							})
						}
					}

					guarded.Push(ev)
				}
			}
		}()

		return guarded
	}
}
