package exec

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	piagent "pi-go/pkg/agent"
	"pi-go/pkg/ai"
	"pi-go/pkg/tools"

	"agentlite/internal/hybrid/wire"
	"agentlite/internal/store"
)

const (
	// BindingsFile and JournalFile live in the device's data directory.
	BindingsFile = "device_bindings.json"
	JournalFile  = "device_journal.json"

	maxResultBytes = 512 << 10
)

// Results of a call the device refuses. The tool did not run.
const (
	errNotBound      = `{"error":"thread_not_bound_to_device","call_state":"not_started"}`
	errNotDeviceTool = `{"error":"not_a_device_tool","call_state":"not_started"}`
	errOutsideRoots  = `{"error":"path_outside_bound_folders","call_state":"not_started"}`
)

// Binding is the user's consent, given on this device, that one synced thread
// may run tools here.
type Binding struct {
	ThreadID string   `json:"thread_id"`
	ServerID string   `json:"server_id"` // the team server the thread lives on
	Kind     string   `json:"kind,omitempty"`
	Cwd      string   `json:"cwd"`
	Roots    []string `json:"roots,omitempty"` // folders the file tools may touch; none means Cwd only
}

func (b Binding) allows(path string) bool {
	if PathWithin(b.Cwd, path) {
		return true
	}
	for _, r := range b.Roots {
		if PathWithin(r, path) {
			return true
		}
	}
	return false
}

// ExecutorOptions configures a LocalExecutor.
type ExecutorOptions struct {
	DataDir string
	// Send queues a frame for the server; an error means the link is down.
	Send func(f wire.Frame) error
	// CallMCP runs one of this device's own MCP tools. nil means the device
	// has none.
	CallMCP func(ctx context.Context, b Binding, tool string, args map[string]any) (content string, isError bool, err error)
	// BeforeToolCall is the device's permission guard.
	BeforeToolCall func(b Binding, tool string, args map[string]any) (block bool, reason string)
	Now            func() time.Time
}

// LocalExecutor runs the tool calls a team server sends to this device, for
// the threads the user bound to it and no others.
type LocalExecutor struct {
	opts    ExecutorOptions
	journal *deviceJournal

	mu       sync.Mutex
	serverID string
	bindings map[string]Binding
	running  map[string]context.CancelFunc
	closed   bool
	wg       sync.WaitGroup
}

// NewLocalExecutor loads the device's bindings and journal.
func NewLocalExecutor(opts ExecutorOptions) *LocalExecutor {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	e := &LocalExecutor{
		opts:     opts,
		journal:  openJournal(filepath.Join(opts.DataDir, JournalFile)),
		bindings: map[string]Binding{},
		running:  map[string]context.CancelFunc{},
	}
	if raw, err := os.ReadFile(filepath.Join(opts.DataDir, BindingsFile)); err == nil {
		var disk map[string]Binding
		if json.Unmarshal(raw, &disk) == nil && disk != nil {
			e.bindings = disk
		}
	}
	return e
}

func (e *LocalExecutor) saveLocked() error {
	raw, err := json.MarshalIndent(e.bindings, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteAtomic(filepath.Join(e.opts.DataDir, BindingsFile), append(raw, '\n'))
}

// Bind records the consent for one thread. It replaces an earlier one.
func (e *LocalExecutor) Bind(b Binding) error {
	b.ThreadID, b.Cwd = strings.TrimSpace(b.ThreadID), strings.TrimSpace(b.Cwd)
	if b.ThreadID == "" || !filepath.IsAbs(b.Cwd) {
		return fmt.Errorf("exec: a binding needs a thread and an absolute folder")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	old, had := e.bindings[b.ThreadID]
	e.bindings[b.ThreadID] = b
	if err := e.saveLocked(); err != nil {
		if had {
			e.bindings[b.ThreadID] = old
		} else {
			delete(e.bindings, b.ThreadID)
		}
		return err
	}
	return nil
}

// Unbind withdraws the consent for a thread.
func (e *LocalExecutor) Unbind(threadID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.bindings[threadID]; !ok {
		return nil
	}
	delete(e.bindings, threadID)
	return e.saveLocked()
}

// Binding returns the consent for a thread.
func (e *LocalExecutor) Binding(threadID string) (Binding, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	b, ok := e.bindings[threadID]
	return b, ok
}

// Bindings returns every consent, ordered by thread.
func (e *LocalExecutor) Bindings() []Binding {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Binding, 0, len(e.bindings))
	for _, b := range e.bindings {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ThreadID < out[j].ThreadID })
	return out
}

// Running returns the number of calls in progress.
func (e *LocalExecutor) Running() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.running)
}

// HandleWelcome notes the server this device now talks to and tells it how
// the calls of the previous connection went. It does not block.
func (e *LocalExecutor) HandleWelcome(w wire.Welcome) {
	entries := e.journal.all()
	e.mu.Lock()
	e.serverID = w.ServerID
	var j wire.Journal
	for _, en := range entries {
		// Outcomes belong to the server that asked for them.
		if b, ok := e.bindings[en.ThreadID]; ok && b.ServerID == w.ServerID {
			j.Entries = append(j.Entries, en)
		}
	}
	for id := range e.running {
		j.Running = append(j.Running, id)
	}
	e.mu.Unlock()
	sort.Strings(j.Running)
	_ = e.opts.Send(wire.New(wire.TypeJournal, j))
}

// HandleCancel stops a call nobody waits for.
func (e *LocalExecutor) HandleCancel(c wire.CancelCall) {
	e.mu.Lock()
	cancel := e.running[c.CallID]
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// HandleCall starts a call and returns at once.
func (e *LocalExecutor) HandleCall(c wire.ToolCall) {
	if done, ok := e.journal.find(c.CallID); ok {
		// Already ran: say so again, never run it twice.
		e.reply(c, wire.ToolResult{CallID: c.CallID, Content: done.Content, IsError: done.IsError, CallState: wire.CallDone})
		return
	}
	limit := time.Duration(c.TimeoutMs) * time.Millisecond
	if limit <= 0 {
		limit = DefaultCallTimeout
	}
	e.mu.Lock()
	b, bound := e.bindings[c.ThreadID]
	_, dup := e.running[c.CallID]
	if e.closed || dup {
		e.mu.Unlock()
		return
	}
	if !bound || b.ServerID != e.serverID {
		e.mu.Unlock()
		e.reply(c, refused(c, errNotBound))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	e.running[c.CallID] = cancel
	e.wg.Add(1)
	e.mu.Unlock()

	go func() {
		defer e.wg.Done()
		defer cancel()
		res := e.execute(ctx, b, c)
		res.CallID = c.CallID
		res.Content = clipBytes(res.Content, maxResultBytes)
		if res.CallState == "" {
			res.CallState = wire.CallDone
		}
		// Journal first: if the frame is lost, the next welcome repeats it.
		if res.CallState == wire.CallDone {
			_ = e.journal.add(wire.JournalEntry{
				CallID: c.CallID, ThreadID: c.ThreadID, Tool: c.Tool, Content: res.Content, IsError: res.IsError,
				FinishedAt: e.opts.Now().UnixMilli(),
			})
		}
		e.mu.Lock()
		delete(e.running, c.CallID)
		e.mu.Unlock()
		e.reply(c, res)
	}()
}

func refused(c wire.ToolCall, content string) wire.ToolResult {
	return wire.ToolResult{CallID: c.CallID, Content: content, IsError: true, CallState: wire.CallNotStarted}
}

func (e *LocalExecutor) reply(c wire.ToolCall, res wire.ToolResult) {
	f := wire.New(wire.TypeResult, res)
	f.ID, f.Thread = c.CallID, c.ThreadID
	_ = e.opts.Send(f)
}

func (e *LocalExecutor) execute(ctx context.Context, b Binding, c wire.ToolCall) (res wire.ToolResult) {
	defer func() {
		if p := recover(); p != nil {
			res = wire.ToolResult{Content: fmt.Sprintf("the tool crashed: %v", p), IsError: true}
		}
	}()
	name := BaseToolName(c.Tool)
	args := c.Args
	if args == nil {
		args = map[string]any{}
	}
	var coding *piagent.Tool
	switch {
	case IsCodingTool(name):
		for _, t := range tools.DefaultCodingTools(b.Cwd) {
			if t.Name == name {
				coding = &t
				break
			}
		}
		if coding == nil {
			return refused(c, errNotDeviceTool)
		}
		if coding.PrepareArguments != nil {
			args = coding.PrepareArguments(args)
		}
		if p, _ := args["path"].(string); name != "bash" && strings.TrimSpace(p) != "" {
			if !b.allows(tools.ResolvePath(p, b.Cwd)) {
				return refused(c, errOutsideRoots)
			}
		}
	case PlacementOf(name) != PlacementDevice || e.opts.CallMCP == nil:
		return refused(c, errNotDeviceTool)
	}
	if guard := e.opts.BeforeToolCall; guard != nil {
		if block, reason := guard(b, name, args); block {
			return refused(c, reason)
		}
	}
	if coding == nil {
		content, isErr, err := e.opts.CallMCP(ctx, b, name, args)
		if err != nil {
			return wire.ToolResult{Content: err.Error(), IsError: true}
		}
		return wire.ToolResult{Content: content, IsError: isErr}
	}
	out, err := coding.Execute(ctx, c.CallID, args, func(piagent.ToolResult) {}, &piagent.ToolCallContext{Cwd: b.Cwd})
	if err != nil {
		return wire.ToolResult{Content: err.Error(), IsError: true}
	}
	return wire.ToolResult{Content: blocksText(out.Content), IsError: out.IsError}
}

func blocksText(blocks []ai.ContentBlock) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == ai.ContentText {
			parts = append(parts, b.Text)
		} else {
			parts = append(parts, "(non-text output is not available in a synced session)")
		}
	}
	return strings.Join(parts, "\n")
}

// Close cancels the running calls and waits for them to end.
func (e *LocalExecutor) Close() {
	e.mu.Lock()
	e.closed = true
	for _, cancel := range e.running {
		cancel()
	}
	e.mu.Unlock()
	e.wg.Wait()
}
