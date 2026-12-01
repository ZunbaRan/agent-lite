// Package pi runs Pi in RPC mode as the agent (plan §6.2–6.3): one
// long-lived child process from the app's own pinned install, supervised
// and restarted with backoff, spoken to in JSONL over stdin and stdout.
package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
)

// Version is the pinned Pi version.
const Version = "1.4.0"

// Package is Pi's npm package.
const Package = "@earendil-works/pi-coding-agent"

// Config says how to start Pi.
type Config struct {
	Bin        string // the pinned pi binary
	AgentDir   string // PI_CODING_AGENT_DIR: SYSTEM.md, mcp.json, models.json
	Cwd        string // an empty folder the app owns
	SessionDir string
	Provider   string // "deepseek"
	Model      string // "deepseek-v4-flash"
	Thinking   string // "low"
	// Env adds variables: DEEPSEEK_API_KEY, LITE_MCP_TOKEN. Values are
	// never logged.
	Env map[string]string
	// BeforeStart runs before each start, to rewrite mcp.json and SYSTEM.md.
	BeforeStart func() error
	Logf        func(format string, args ...any)
}

// Backend is the Pi agent.
type Backend struct {
	cfg    Config
	events chan agent.Event

	mu       sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	status   agent.Status
	busy     bool
	seq      int
	pending  map[string]chan response
	closing  bool
	restarts int
	gen      int // process generation, so a dead process's reader stops quietly
	exited   chan struct{}
}

type response struct {
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

// New makes a backend; Start launches it.
func New(cfg Config) *Backend {
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	return &Backend{cfg: cfg, events: make(chan agent.Event, 1024), status: agent.Starting, pending: map[string]chan response{}}
}

// CheckVersion runs `pi --version` and compares it with the pin.
func CheckVersion(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = envWithPath(os.Environ(), PathWithNode())
	out, err := cmd.Output()
	if err != nil {
		if len(NodeDirs()) == 0 {
			return "", errors.New("Node.js isn't installed. Install it from nodejs.org, then reopen Agent Lite")
		}
		return "", fmt.Errorf("running %s --version: %w", bin, err)
	}
	v := strings.TrimSpace(string(out))
	if v != Version {
		return v, fmt.Errorf("pi %s found, %s needed", v, Version)
	}
	return v, nil
}

// Start launches Pi.
func (b *Backend) Start() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.startLocked()
}

func (b *Backend) args() []string {
	return []string{"--mode", "rpc",
		"--provider", b.cfg.Provider, "--model", b.cfg.Model, "--thinking", b.cfg.Thinking,
		"--no-builtin-tools", "--no-context-files", "--no-skills", "--no-prompt-templates", "--no-themes",
		"--session-dir", b.cfg.SessionDir, "--offline"}
}

func (b *Backend) startLocked() error {
	if b.cfg.BeforeStart != nil {
		if err := b.cfg.BeforeStart(); err != nil {
			return err
		}
	}
	for _, d := range []string{b.cfg.AgentDir, b.cfg.Cwd, b.cfg.SessionDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	cmd := exec.Command(b.cfg.Bin, b.args()...)
	cmd.Dir = b.cfg.Cwd
	env := []string{
		"PATH=" + pathWithNode(b.cfg.Bin),
		"HOME=" + os.Getenv("HOME"),
		"LANG=" + firstNonEmpty(os.Getenv("LANG"), "en_US.UTF-8"),
		"PI_CODING_AGENT_DIR=" + b.cfg.AgentDir,
		"PI_OFFLINE=1",
	}
	for k, v := range b.cfg.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	b.setStatusLocked(agent.Starting)
	if err := cmd.Start(); err != nil {
		b.setStatusLocked(agent.Offline)
		return fmt.Errorf("starting pi: %w", err)
	}
	b.gen++
	gen := b.gen
	b.cmd, b.stdin, b.busy = cmd, stdin, false
	b.exited = make(chan struct{})
	exited := b.exited
	go b.readStdout(gen, stdout)
	go b.readStderr(stderr)
	go b.wait(gen, cmd, exited)
	go func() {
		// The process is ready once it answers a command.
		if _, err := b.call(map[string]any{"type": "get_state"}, 30*time.Second); err != nil {
			b.cfg.Logf("pi: no answer to get_state: %v", err)
			return
		}
		b.mu.Lock()
		if b.gen == gen && b.status == agent.Starting {
			b.restarts = 0
			b.setStatusLocked(agent.Ready)
		}
		b.mu.Unlock()
	}()
	return nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// NodeDirs lists folders that may hold node, for apps opened from Finder:
// they get launchd's PATH, without what a shell profile adds (nvm, Volta,
// fnm, asdf, Homebrew). Newest nvm version first.
func NodeDirs() []string {
	home, _ := os.UserHomeDir()
	var dirs []string
	if node, err := exec.LookPath("node"); err == nil {
		dirs = append(dirs, filepath.Dir(node))
	}
	nvm, _ := filepath.Glob(filepath.Join(home, ".nvm/versions/node/*/bin"))
	slices.SortFunc(nvm, func(a, b string) int {
		return compareVersions(filepath.Base(filepath.Dir(b)), filepath.Base(filepath.Dir(a)))
	})
	dirs = append(dirs, nvm...)
	fnm, _ := filepath.Glob(filepath.Join(home, "Library/Application Support/fnm/node-versions/*/installation/bin"))
	dirs = append(dirs, fnm...)
	dirs = append(dirs, filepath.Join(home, ".volta/bin"), filepath.Join(home, ".asdf/shims"), "/opt/homebrew/bin", "/usr/local/bin")
	var out []string
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, "node")); err == nil && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// compareVersions compares "v24.1.0"-style names numerically.
func compareVersions(a, b string) int {
	pa, pb := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x - y
		}
	}
	return 0
}

// PathWithNode is PATH with node's folder in front, so Pi's launcher
// (#!/usr/bin/env node) finds it.
func PathWithNode() string {
	path := os.Getenv("PATH")
	dirs := NodeDirs()
	if len(dirs) > 0 {
		path = dirs[0] + ":" + path
	}
	return path
}

func pathWithNode(string) string { return PathWithNode() }

// envWithPath returns env with PATH replaced.
func envWithPath(env []string, path string) []string {
	out := slices.DeleteFunc(slices.Clone(env), func(e string) bool { return strings.HasPrefix(e, "PATH=") })
	return append(out, "PATH="+path)
}

func (b *Backend) setStatusLocked(s agent.Status) {
	if b.status == s {
		return
	}
	b.status = s
	b.emit(agent.Event{Kind: agent.StatusChg, Status: s})
}

func (b *Backend) emit(e agent.Event) {
	select {
	case b.events <- e:
	default:
		b.cfg.Logf("pi: event queue full, dropping %s", e.Kind)
	}
}

func (b *Backend) readStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		b.cfg.Logf("pi stderr: %s", redact(sc.Text()))
	}
}

// redact hides anything that looks like a key in a log line.
func redact(s string) string {
	for _, p := range []string{"sk-", "Bearer "} {
		if i := strings.Index(s, p); i >= 0 {
			end := i + len(p)
			for end < len(s) && s[end] != ' ' && s[end] != '"' {
				end++
			}
			s = s[:i+len(p)] + "…" + s[end:]
		}
	}
	return s
}

// readStdout splits records only on LF: JSON strings may hold U+2028.
func (b *Backend) readStdout(gen int, r io.Reader) {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		if len(line) > 0 {
			b.handle(gen, line)
		}
		if err != nil {
			return
		}
	}
}

func (b *Backend) handle(gen int, line []byte) {
	var head struct {
		Type    string `json:"type"`
		ID      string `json:"id"`
		Method  string `json:"method"`
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		b.cfg.Logf("pi: not JSON on stdout (%d bytes)", len(line))
		return
	}
	switch head.Type {
	case "response":
		var resp response
		_ = json.Unmarshal(line, &resp)
		b.mu.Lock()
		ch := b.pending[head.ID]
		delete(b.pending, head.ID)
		b.mu.Unlock()
		if ch != nil {
			ch <- resp
		}
	case "extension_ui_request":
		// Not used in the MVP. Dialogs must be answered or Pi waits;
		// fire-and-forget methods need no answer.
		switch head.Method {
		case "select", "confirm", "input", "editor":
			b.send(map[string]any{"type": "extension_ui_response", "id": head.ID, "cancelled": true})
		}
	case "agent_start":
		b.mu.Lock()
		b.busy = true
		if b.gen == gen {
			b.setStatusLocked(agent.Busy)
		}
		b.mu.Unlock()
	case "agent_settled":
		var ev struct {
			Aborted bool `json:"aborted"`
		}
		_ = json.Unmarshal(line, &ev)
		b.mu.Lock()
		b.busy = false
		if b.gen == gen {
			b.setStatusLocked(agent.Ready)
		}
		b.mu.Unlock()
		b.emit(agent.Event{Kind: agent.TurnDone, Aborted: ev.Aborted})
	case "message_update":
		var ev struct {
			AME struct {
				Type  string `json:"type"`
				Delta string `json:"delta"`
			} `json:"assistantMessageEvent"`
		}
		if json.Unmarshal(line, &ev) == nil && ev.AME.Delta != "" {
			switch ev.AME.Type {
			case "text_delta":
				b.emit(agent.Event{Kind: agent.TextDelta, Text: ev.AME.Delta})
			case "thinking_delta":
				b.emit(agent.Event{Kind: agent.ThinkDelta, Text: ev.AME.Delta})
			}
		}
	case "message_end":
		var ev struct {
			Message struct {
				Role         string `json:"role"`
				StopReason   string `json:"stopReason"`
				ErrorMessage string `json:"errorMessage"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &ev) == nil && ev.Message.Role == "assistant" && ev.Message.StopReason == "error" {
			b.emit(agent.Event{Kind: agent.Error, Text: friendlyError(ev.Message.ErrorMessage)})
		}
	case "tool_execution_start", "tool_execution_end":
		var ev struct {
			ToolName   string          `json:"toolName"`
			ToolCallID string          `json:"toolCallId"`
			Args       json.RawMessage `json:"args"`
			Result     json.RawMessage `json:"result"`
			IsError    bool            `json:"isError"`
		}
		_ = json.Unmarshal(line, &ev)
		e := agent.Event{Kind: agent.ToolStart, Tool: strings.TrimPrefix(ev.ToolName, "mcp__lite__"), ToolID: ev.ToolCallID, IsError: ev.IsError}
		if head.Type == "tool_execution_end" {
			e.Kind, e.Result = agent.ToolEnd, resultText(ev.Result)
		} else {
			e.Args = clip(string(ev.Args), 4000)
		}
		b.emit(e)
	case "auto_retry_start":
		var ev struct {
			ErrorMessage string `json:"errorMessage"`
		}
		_ = json.Unmarshal(line, &ev)
		b.emit(agent.Event{Kind: agent.Retrying, Text: friendlyError(ev.ErrorMessage)})
	case "auto_retry_end":
		var ev struct {
			Success    bool   `json:"success"`
			FinalError string `json:"finalError"`
		}
		if json.Unmarshal(line, &ev) == nil && !ev.Success {
			b.emit(agent.Event{Kind: agent.Error, Text: friendlyError(ev.FinalError)})
		}
	case "extension_error":
		b.cfg.Logf("pi: extension error")
	}
}

// resultText is a tool result's text parts, or its JSON, cut short: the
// trace shows it.
func resultText(raw json.RawMessage) string {
	var r struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &r) == nil && len(r.Content) > 0 {
		var b strings.Builder
		for _, c := range r.Content {
			if c.Type == "text" {
				b.WriteString(c.Text)
			}
		}
		if b.Len() > 0 {
			return clip(b.String(), 4000)
		}
	}
	return clip(string(raw), 4000)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// friendlyError turns a provider error into a line for the user.
func friendlyError(msg string) string {
	m := strings.ToLower(msg)
	switch {
	case strings.Contains(m, "401") || strings.Contains(m, "unauthorized") || strings.Contains(m, "invalid api key") || strings.Contains(m, "authentication"):
		return "DeepSeek rejected the API key. Check it in Settings."
	case strings.Contains(m, "402") || strings.Contains(m, "insufficient balance"):
		return "The DeepSeek account has no balance left."
	case strings.Contains(m, "429") || strings.Contains(m, "rate limit"):
		return "DeepSeek is rate limiting requests. Try again in a moment."
	case strings.Contains(m, "fetch failed") || strings.Contains(m, "enotfound") || strings.Contains(m, "econnrefused") || strings.Contains(m, "network") || strings.Contains(m, "timeout"):
		return "Can't reach DeepSeek. Check the network connection."
	case strings.Contains(m, "5") && (strings.Contains(m, "overloaded") || strings.Contains(m, "server error") || strings.Contains(m, "503") || strings.Contains(m, "500")):
		return "DeepSeek is having trouble. Try again in a moment."
	}
	if msg == "" {
		return "The model returned an error."
	}
	return "The model returned an error: " + redact(shorten(msg, 160))
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (b *Backend) wait(gen int, cmd *exec.Cmd, exited chan struct{}) {
	err := cmd.Wait()
	close(exited)
	b.mu.Lock()
	if b.gen != gen {
		b.mu.Unlock()
		return
	}
	for id, ch := range b.pending {
		ch <- response{Error: "pi exited"}
		delete(b.pending, id)
	}
	wasBusy := b.busy
	b.busy = false
	b.cmd = nil
	if b.closing {
		b.mu.Unlock()
		return
	}
	b.cfg.Logf("pi exited: %v", err)
	b.setStatusLocked(agent.Offline)
	if wasBusy {
		b.emit(agent.Event{Kind: agent.Error, Text: "The agent stopped unexpectedly."})
		b.emit(agent.Event{Kind: agent.TurnDone, Aborted: true})
	}
	b.restarts++
	n := b.restarts
	b.mu.Unlock()
	if n > 5 {
		b.cfg.Logf("pi: gave up restarting after %d tries", n-1)
		return
	}
	delay := []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second}[n-1]
	time.Sleep(delay)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closing || b.cmd != nil {
		return
	}
	if err := b.startLocked(); err != nil {
		b.cfg.Logf("pi restart: %v", err)
	}
}

func (b *Backend) send(m map[string]any) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	b.mu.Lock()
	w := b.stdin
	b.mu.Unlock()
	if w == nil {
		return errors.New("agent is offline")
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

func (b *Backend) call(m map[string]any, timeout time.Duration) (json.RawMessage, error) {
	b.mu.Lock()
	b.seq++
	id := fmt.Sprintf("c%d", b.seq)
	ch := make(chan response, 1)
	b.pending[id] = ch
	b.mu.Unlock()
	m["id"] = id
	if err := b.send(m); err != nil {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
		return nil, err
	}
	select {
	case r := <-ch:
		if !r.Success {
			if r.Error == "" {
				r.Error = "command failed"
			}
			return nil, errors.New(r.Error)
		}
		return r.Data, nil
	case <-time.After(timeout):
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
		return nil, fmt.Errorf("%v timed out", m["type"])
	}
}

// Prompt sends a message, as a follow-up while a run is going.
func (b *Backend) Prompt(text string) error {
	// Text starting with "/" would run a Pi command.
	if strings.HasPrefix(text, "/") {
		text = " " + text
	}
	m := map[string]any{"type": "prompt", "message": text}
	b.mu.Lock()
	if b.busy {
		m["streamingBehavior"] = "followUp"
	}
	st := b.status
	b.mu.Unlock()
	if st == agent.Offline {
		return errors.New("agent is offline")
	}
	_, err := b.call(m, 30*time.Second)
	return err
}

// Abort stops the current run.
func (b *Backend) Abort() error {
	_, err := b.call(map[string]any{"type": "abort"}, 10*time.Second)
	return err
}

// NewSession starts a new conversation.
func (b *Backend) NewSession() error {
	_, err := b.call(map[string]any{"type": "new_session"}, 10*time.Second)
	return err
}

// SetModel switches model and thinking level.
func (b *Backend) SetModel(model, thinking string) error {
	if model != "" {
		if _, err := b.call(map[string]any{"type": "set_model", "provider": b.cfg.Provider, "modelId": model}, 10*time.Second); err != nil {
			return err
		}
		b.mu.Lock()
		b.cfg.Model = model
		b.mu.Unlock()
	}
	if thinking != "" {
		if _, err := b.call(map[string]any{"type": "set_thinking_level", "level": thinking}, 10*time.Second); err != nil {
			return err
		}
		b.mu.Lock()
		b.cfg.Thinking = thinking
		b.mu.Unlock()
	}
	return nil
}

// SetEnv changes a variable for the next start (a new API key).
func (b *Backend) SetEnv(k, v string) {
	b.mu.Lock()
	if b.cfg.Env == nil {
		b.cfg.Env = map[string]string{}
	}
	b.cfg.Env[k] = v
	b.mu.Unlock()
}

// Events streams what the agent does.
func (b *Backend) Events() <-chan agent.Event { return b.events }

// Status reports the process state.
func (b *Backend) Status() agent.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

// Restart stops Pi if it runs and starts it again.
func (b *Backend) Restart() error {
	b.mu.Lock()
	cmd, exited := b.cmd, b.exited
	b.closing = true
	b.mu.Unlock()
	if cmd != nil {
		b.stop(cmd, exited)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closing = false
	b.restarts = 0
	b.cmd = nil
	return b.startLocked()
}

// Close stops Pi: close stdin, wait, then signal.
func (b *Backend) Close() error {
	b.mu.Lock()
	b.closing = true
	cmd, exited := b.cmd, b.exited
	b.mu.Unlock()
	if cmd != nil {
		b.stop(cmd, exited)
	}
	return nil
}

func (b *Backend) stop(cmd *exec.Cmd, done chan struct{}) {
	b.mu.Lock()
	if b.stdin != nil {
		b.stdin.Close()
		b.stdin = nil
	}
	b.mu.Unlock()
	select {
	case <-done:
		return
	case <-time.After(2 * time.Second):
	}
	_ = cmd.Process.Signal(os.Interrupt)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
	}
}
