package pigo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"pi-go/pkg/extensions"

	"agentlite/internal/agent"
)

const (
	defaultHookTimeoutMs  = 5000
	maxHookTimeoutMs      = 60000
	maxTurnHookExecutions = 128
	maxHookOutputBytes    = 8 * 1024
)

// hookWaitDelay is how long Wait waits for the hook's pipes to close after it
// exits or times out before closing them forcibly.
const hookWaitDelay = 2 * time.Second

type hookConfigFile struct {
	Hooks []hookRule `json:"hooks"`
}

type hookRule struct {
	Event     string `json:"event"`
	Name      string `json:"name"`
	Command   string `json:"command"`
	ToolMatch string `json:"tool_match,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
	Enabled   *bool  `json:"enabled,omitempty"`
}

func (r hookRule) isEnabled() bool {
	if r.Enabled == nil {
		return true
	}
	return *r.Enabled
}

type hookStdinPayload struct {
	Event     string         `json:"event"`
	Tool      string         `json:"tool,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	SessionID string         `json:"session_id,omitempty"`
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = l.buf.Write(p)
		} else {
			_, _ = l.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	return strings.TrimSpace(l.buf.String())
}

// hookManager loads <AgentDir>/hooks.json on demand, executes matching shell
// hooks inside pi-go lifecycle callbacks, and records per-turn executions in a
// bounded ring buffer.
type hookManager struct {
	configPath string
	logf       func(format string, args ...any)

	mu            sync.Mutex
	env           map[string]string
	loaded        bool
	lastModTime   time.Time
	lastSize      int64
	lastErrMod    time.Time
	cachedRules   []hookRule
	turnHistory   []agent.HookExecution
}

func newHookManager(agentDir string, env map[string]string, logf func(format string, args ...any)) *hookManager {
	var cfgPath string
	if strings.TrimSpace(agentDir) != "" {
		cfgPath = filepath.Join(agentDir, "hooks.json")
	}
	envCopy := make(map[string]string, len(env))
	for k, v := range env {
		envCopy[k] = v
	}
	return &hookManager{
		configPath: cfgPath,
		env:        envCopy,
		logf:       logf,
	}
}

func (hm *hookManager) ConfigPath() string {
	if hm == nil {
		return ""
	}
	return hm.configPath
}

func (hm *hookManager) SetEnv(k, v string) {
	if hm == nil {
		return
	}
	hm.mu.Lock()
	if hm.env == nil {
		hm.env = make(map[string]string)
	}
	hm.env[k] = v
	hm.mu.Unlock()
}

func (hm *hookManager) ClearTurnHistory() {
	if hm == nil {
		return
	}
	hm.mu.Lock()
	hm.turnHistory = hm.turnHistory[:0]
	hm.mu.Unlock()
}

func (hm *hookManager) LastTurnHooks() []agent.HookExecution {
	if hm == nil {
		return nil
	}
	hm.mu.Lock()
	defer hm.mu.Unlock()
	if len(hm.turnHistory) == 0 {
		return nil
	}
	out := make([]agent.HookExecution, len(hm.turnHistory))
	copy(out, hm.turnHistory)
	return out
}

func (hm *hookManager) record(exec agent.HookExecution) {
	hm.mu.Lock()
	if len(hm.turnHistory) >= maxTurnHookExecutions {
		copy(hm.turnHistory, hm.turnHistory[1:])
		hm.turnHistory[len(hm.turnHistory)-1] = exec
	} else {
		hm.turnHistory = append(hm.turnHistory, exec)
	}
	hm.mu.Unlock()
}

func (hm *hookManager) loadRules() []hookRule {
	if hm == nil || hm.configPath == "" {
		return nil
	}
	fi, err := os.Stat(hm.configPath)
	if err != nil {
		if os.IsNotExist(err) {
			hm.mu.Lock()
			hm.loaded = false
			hm.cachedRules = nil
			hm.mu.Unlock()
		}
		return nil
	}

	hm.mu.Lock()
	if hm.loaded && fi.ModTime().Equal(hm.lastModTime) && fi.Size() == hm.lastSize {
		rules := hm.cachedRules
		hm.mu.Unlock()
		return rules
	}
	hm.mu.Unlock()

	raw, err := os.ReadFile(hm.configPath)
	if err != nil {
		return nil
	}
	var cfg hookConfigFile
	if err := json.Unmarshal(raw, &cfg); err != nil {
		hm.mu.Lock()
		if !fi.ModTime().Equal(hm.lastErrMod) {
			hm.lastErrMod = fi.ModTime()
			if hm.logf != nil {
				hm.logf("pigo: invalid hooks.json (%s): %v", hm.configPath, err)
			}
		}
		hm.mu.Unlock()
		return nil
	}

	filtered := make([]hookRule, 0, len(cfg.Hooks))
	for _, r := range cfg.Hooks {
		if !r.isEnabled() || strings.TrimSpace(r.Command) == "" || strings.TrimSpace(r.Event) == "" {
			continue
		}
		filtered = append(filtered, r)
	}

	hm.mu.Lock()
	hm.loaded = true
	hm.lastModTime = fi.ModTime()
	hm.lastSize = fi.Size()
	hm.cachedRules = filtered
	hm.mu.Unlock()
	return filtered
}

func (hm *hookManager) matchingRules(eventName, toolName string) []hookRule {
	all := hm.loadRules()
	if len(all) == 0 {
		return nil
	}
	trimmedTool := strings.TrimPrefix(strings.TrimPrefix(toolName, "mcp__lite__"), "mcp__studio__")
	lowTool := strings.ToLower(toolName)
	lowTrimmed := strings.ToLower(trimmedTool)

	var matched []hookRule
	for _, r := range all {
		if !strings.EqualFold(strings.TrimSpace(r.Event), eventName) {
			continue
		}
		if m := strings.TrimSpace(r.ToolMatch); m != "" {
			if toolName == "" {
				continue
			}
			lm := strings.ToLower(m)
			if !strings.Contains(lowTool, lm) && !strings.Contains(lowTrimmed, lm) {
				continue
			}
		}
		matched = append(matched, r)
	}
	return matched
}

func (hm *hookManager) envSlice() []string {
	hm.mu.Lock()
	extra := make(map[string]string, len(hm.env))
	for k, v := range hm.env {
		extra[k] = v
	}
	hm.mu.Unlock()

	if len(extra) == 0 {
		return os.Environ()
	}
	base := os.Environ()
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			if _, override := extra[kv[:idx]]; override {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

// powershellHookScript makes PowerShell exit with the command's own exit code,
// as sh -c does: -Command alone turns any failure into 1, and a hook blocks
// with 2.
func powershellHookScript(command string) string {
	return command + "\n" +
		"$hookOK = $?\n" +
		"if ($hookOK) { exit 0 }\n" +
		"if ($LASTEXITCODE) { exit $LASTEXITCODE }\n" +
		"exit 1"
}

func (hm *hookManager) runHook(rule hookRule, eventName, cwd string, payload hookStdinPayload) (blocked bool, reason string) {
	name := strings.TrimSpace(rule.Name)
	if name == "" {
		name = eventName
	}
	timeoutMs := rule.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = defaultHookTimeoutMs
	} else if timeoutMs > maxHookTimeoutMs {
		timeoutMs = maxHookTimeoutMs
	}

	stdinBytes, _ := json.Marshal(payload)

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	cmd := hookCommand(ctx, rule.Command)
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Env = hm.envSlice()
	cmd.Stdin = bytes.NewReader(stdinBytes)
	// Own process group, killed as a whole on timeout; WaitDelay bounds how
	// long a grandchild that inherited stdout/stderr can keep Wait blocked.
	configureHookProcessGroup(cmd)
	cmd.WaitDelay = hookWaitDelay

	stdout := &limitedBuffer{max: maxHookOutputBytes}
	stderr := &limitedBuffer{max: maxHookOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	start := time.Now()
	err := cmd.Run()
	durMs := time.Since(start).Milliseconds()
	if err != nil && errors.Is(err, exec.ErrWaitDelay) {
		// The hook itself exited successfully, but something it started kept
		// the output pipes open past WaitDelay. Kill the leftovers; unless the
		// timeout also fired, the hook counts as having succeeded.
		if kerr := killHookProcessGroup(cmd); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) && hm.logf != nil {
			hm.logf("pigo: hook %q: kill leftover processes: %v", name, kerr)
		}
		if ctx.Err() == nil {
			err = nil
		}
	}

	rec := agent.HookExecution{
		Event:      eventName,
		Name:       name,
		Command:    rule.Command,
		DurationMs: durMs,
		Timestamp:  start.UnixMilli(),
	}

	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			rec.Error = fmt.Sprintf("hook timed out after %dms", timeoutMs)
		} else {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 2 && (eventName == "PreToolUse" || eventName == "PreCompact") {
				msg := stderr.String()
				if msg == "" {
					msg = stdout.String()
				}
				if msg == "" {
					msg = fmt.Sprintf("blocked by hook %q", name)
				}
				rec.Blocked = true
				rec.Error = msg
				hm.record(rec)
				return true, msg
			}
			msg := stderr.String()
			if msg == "" {
				msg = stdout.String()
			}
			if msg == "" {
				msg = err.Error()
			}
			rec.Error = msg
		}
	}

	hm.record(rec)
	return false, ""
}

func sessionIDFromExtCtx(ctx extensions.Context) string {
	if ctx == nil {
		return ""
	}
	if sm := ctx.SessionManager(); sm != nil {
		return sm.SessionID()
	}
	return ""
}

func (hm *hookManager) Extension() extensions.InlineExtension {
	return extensions.NewExtension("lifecycle-hooks", func(api extensions.API) error {
		api.OnSessionStart(func(ctx extensions.Context, _ extensions.SessionStartEvent) error {
			rules := hm.matchingRules("SessionStart", "")
			if len(rules) == 0 {
				return nil
			}
			payload := hookStdinPayload{
				Event:     "SessionStart",
				SessionID: sessionIDFromExtCtx(ctx),
			}
			for _, r := range rules {
				hm.runHook(r, "SessionStart", ctx.Cwd(), payload)
			}
			return nil
		})

		api.OnBeforeAgentStart(func(_ extensions.Context, _ extensions.BeforeAgentStartEvent) (*extensions.BeforeAgentStartResult, error) {
			hm.ClearTurnHistory()
			return nil, nil
		})

		api.OnToolCall(func(ctx extensions.Context, ev extensions.ToolCallEvent) (*extensions.ToolCallResult, error) {
			rules := hm.matchingRules("PreToolUse", ev.ToolName)
			if len(rules) == 0 {
				return nil, nil
			}
			payload := hookStdinPayload{
				Event:     "PreToolUse",
				Tool:      ev.ToolName,
				Input:     ev.Input,
				SessionID: sessionIDFromExtCtx(ctx),
			}
			for _, r := range rules {
				if blocked, reason := hm.runHook(r, "PreToolUse", ctx.Cwd(), payload); blocked {
					return &extensions.ToolCallResult{
						Block:  true,
						Reason: reason,
					}, nil
				}
			}
			return nil, nil
		})

		api.OnToolResult(func(ctx extensions.Context, ev extensions.ToolResultEvent) (*extensions.ToolResultPatch, error) {
			rules := hm.matchingRules("PostToolUse", ev.ToolName)
			if len(rules) == 0 {
				return nil, nil
			}
			payload := hookStdinPayload{
				Event:     "PostToolUse",
				Tool:      ev.ToolName,
				Input:     ev.Input,
				SessionID: sessionIDFromExtCtx(ctx),
			}
			for _, r := range rules {
				hm.runHook(r, "PostToolUse", ctx.Cwd(), payload)
			}
			return nil, nil
		})

		api.OnAgentEnd(func(ctx extensions.Context, _ extensions.AgentEndEvent) error {
			rules := hm.matchingRules("Stop", "")
			if len(rules) == 0 {
				return nil
			}
			payload := hookStdinPayload{
				Event:     "Stop",
				SessionID: sessionIDFromExtCtx(ctx),
			}
			for _, r := range rules {
				hm.runHook(r, "Stop", ctx.Cwd(), payload)
			}
			return nil
		})

		api.OnSessionBeforeCompact(func(ctx extensions.Context, _ extensions.SessionBeforeCompactEvent) (*extensions.SessionBeforeCompactResult, error) {
			rules := hm.matchingRules("PreCompact", "")
			if len(rules) == 0 {
				return nil, nil
			}
			payload := hookStdinPayload{
				Event:     "PreCompact",
				SessionID: sessionIDFromExtCtx(ctx),
			}
			for _, r := range rules {
				if blocked, _ := hm.runHook(r, "PreCompact", ctx.Cwd(), payload); blocked {
					return &extensions.SessionBeforeCompactResult{Cancel: true}, nil
				}
			}
			return nil, nil
		})

		return nil
	})
}
