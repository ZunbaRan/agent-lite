package scriptcheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"

	"agentlite/internal/sandbox"
)

const (
	// DefaultTimeout is the default wall-clock budget for one check_script run.
	DefaultTimeout = 15 * time.Second
	// MaxTimeout is the hard upper bound for wall-clock execution time.
	MaxTimeout = 30 * time.Second
	// MaxToolCalls caps total tools.* calls within a single script execution.
	MaxToolCalls = 8
	// MaxPromptBytes caps the wake prompt returned to the host model (8 KiB).
	MaxPromptBytes = 8 * 1024
	// MaxReadBytes caps bytes read by a single tools.read(path) call (128 KiB).
	MaxReadBytes = 128 * 1024
	// MaxWebFetchBytes caps raw HTTP response bytes read by tools.web_fetch (256 KiB).
	MaxWebFetchBytes = 256 * 1024
	// MaxWebFetchRunes caps text runes returned by tools.web_fetch to the script.
	MaxWebFetchRunes = 14000
	// MaxGlobMatches caps matched paths returned by tools.glob.
	MaxGlobMatches = 200
)

var (
	// ErrTimeout indicates the check script exceeded its wall-clock deadline.
	ErrTimeout = errors.New("check script timed out")
	// ErrToolLimit indicates the check script exceeded MaxToolCalls.
	ErrToolLimit = errors.New("check script tool call limit exceeded")
)

// WhitelistedTools lists the exact read-only host tools exposed to check scripts,
// used in desktop confirmation cards and documentation.
var WhitelistedTools = []string{
	"tools.web_fetch(url)",
	"tools.web_search(query)",
	"tools.read(path)",
	"tools.glob(pattern)",
	"tools.todo_list()",
	"tools.reminder_list()",
	"tools.calendar_list()",
	"tools.memory_read(queryOrPath)",
}

// TaskMeta holds read-only schedule metadata surfaced via task.info().
type TaskMeta struct {
	ID          string
	Title       string
	Kind        string
	LastCheckAt time.Time
	CheckCount  int
	WakeCount   int
}

// HostTools wires read-only workspace and personal-app providers into tools.*.
type HostTools struct {
	WorkspaceRoot string
	MountedRoots  []string

	WebFetch     func(ctx context.Context, rawURL string) (string, error)
	WebSearch    func(ctx context.Context, query string) (any, error)
	TodoList     func(ctx context.Context) (any, error)
	ReminderList func(ctx context.Context) (any, error)
	CalendarList func(ctx context.Context) (any, error)
	MemoryRead   func(ctx context.Context, queryOrPath string) (any, error)
	HTTPClient   *http.Client
}

// RunRequest configures one sandboxed execution of a check script.
type RunRequest struct {
	ScheduleID string
	Script     string
	Timeout    time.Duration
	DryRun     bool
	Task       TaskMeta
	Tools      HostTools
}

// Result reports the outcome of one check script execution.
type Result struct {
	Wake            bool          `json:"wake"`
	Prompt          string        `json:"prompt,omitempty"`
	PromptTruncated bool          `json:"prompt_truncated,omitempty"`
	Tier            string        `json:"tier,omitempty"` // "AMBIENT" | "PUSH" when Wake==true
	CompleteWatch   bool          `json:"complete_watch,omitempty"`
	ToolCalls       int           `json:"tool_calls"`
	Duration        time.Duration `json:"duration"`
	StateDiff       StateDiff     `json:"state_diff"`
	// CommitState persists staged state mutations when Wake==true && !DryRun.
	// Callers MUST invoke CommitState() only after wakeup delivery succeeds.
	CommitState func() error `json:"-"`
}

// Executor runs check scripts in isolated pure-Go goja VMs backed by StateStore.
type Executor struct {
	state *StateStore
}

// NewExecutor constructs a check-script executor backed by stateStore (optional nil
// falls back to ephemeral in-memory state per run).
func NewExecutor(stateStore *StateStore) *Executor {
	return &Executor{state: stateStore}
}

// StateStore returns the underlying SQLite StateStore.
func (e *Executor) StateStore() *StateStore {
	if e == nil {
		return nil
	}
	return e.state
}

// NormalizeTimeout clamps a configured timeout into (0, MaxTimeout], defaulting
// non-positive durations to DefaultTimeout.
func NormalizeTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultTimeout
	}
	if d > MaxTimeout {
		return MaxTimeout
	}
	return d
}

// Run executes req.Script inside a locked-down goja VM and enforces transactional
// KV cursor semantics:
//   - On error or timeout: staged state is discarded (0 writes).
//   - On DryRun: returns StateDiff and Result without writing to SQLite.
//   - On Wake==false: commits StateDiff immediately before returning.
//   - On Wake==true: defers SQLite commit to Result.CommitState so cursor advances
//     only after host wakeup delivery succeeds.
func (e *Executor) Run(ctx context.Context, req RunRequest) (Result, error) {
	start := time.Now()
	nopCommit := func() error { return nil }

	scriptSrc := strings.TrimSpace(req.Script)
	if scriptSrc == "" {
		return Result{CommitState: nopCommit}, errors.New("check script source is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := NormalizeTimeout(req.Timeout)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var initialState map[string]any
	if e != nil && e.state != nil && strings.TrimSpace(req.ScheduleID) != "" {
		loaded, err := e.state.LoadScheduleState(req.ScheduleID)
		if err != nil {
			return Result{CommitState: nopCommit}, fmt.Errorf("load check script state: %w", err)
		}
		initialState = loaded
	}
	staged := newStagedState(initialState)

	vm := goja.New()
	vm.SetMaxCallStackSize(256)

	if err := lockdownGlobals(vm); err != nil {
		return Result{CommitState: nopCommit}, fmt.Errorf("sandbox init failed: %w", err)
	}

	var (
		abortMu  sync.Mutex
		abortErr error
	)
	setAbort := func(err error) {
		abortMu.Lock()
		if abortErr == nil {
			abortErr = err
		}
		abortMu.Unlock()
		vm.Interrupt(err)
	}
	getAbort := func() error {
		abortMu.Lock()
		defer abortMu.Unlock()
		return abortErr
	}

	toolCalls := 0
	guardToolCall := func(name string) {
		if runCtx.Err() != nil {
			setAbort(fmt.Errorf("%w after %s", ErrTimeout, timeout))
			panic(vm.NewGoError(ErrTimeout))
		}
		toolCalls++
		if toolCalls > MaxToolCalls {
			err := fmt.Errorf("%w: %s exceeded max %d calls", ErrToolLimit, name, MaxToolCalls)
			setAbort(err)
			panic(vm.NewGoError(err))
		}
	}

	if err := bindHostObjects(vm, runCtx, req, staged, guardToolCall); err != nil {
		return Result{CommitState: nopCommit}, err
	}

	// Watchdog goroutine interrupts tight CPU loops (e.g. while(true){}) immediately.
	doneWatch := make(chan struct{})
	go func() {
		select {
		case <-doneWatch:
			return
		case <-runCtx.Done():
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				setAbort(fmt.Errorf("%w (%s)", ErrTimeout, timeout))
			} else if runCtx.Err() != nil {
				setAbort(runCtx.Err())
			}
		}
	}()

	// Wrap script in an async IIFE with a trailing newline so trailing // comments
	// cannot swallow the closing delimiter, and both sync and await calls work.
	wrapped := "(async function() {\n\"use strict\";\n" + req.Script + "\n})()"
	prog, compileErr := goja.Compile("check_script.js", wrapped, false)
	if compileErr != nil {
		close(doneWatch)
		return Result{Duration: time.Since(start), CommitState: nopCommit}, fmt.Errorf("syntax error: %w", compileErr)
	}

	val, runErr := vm.RunProgram(prog)
	close(doneWatch)

	if ab := getAbort(); ab != nil {
		return Result{ToolCalls: toolCalls, Duration: time.Since(start), CommitState: nopCommit}, ab
	}
	if runErr != nil {
		var intr *goja.InterruptedError
		if errors.As(runErr, &intr) {
			if ab := getAbort(); ab != nil {
				return Result{ToolCalls: toolCalls, Duration: time.Since(start), CommitState: nopCommit}, ab
			}
			return Result{ToolCalls: toolCalls, Duration: time.Since(start), CommitState: nopCommit}, fmt.Errorf("%w: %v", ErrTimeout, intr.Value())
		}
		return Result{ToolCalls: toolCalls, Duration: time.Since(start), CommitState: nopCommit}, cleanJSError(runErr)
	}

	// Unwrap the outer async IIFE Promise once goja finishes draining microtasks.
	unwrapped, err := unwrapPromiseResult(val)
	if err != nil {
		if ab := getAbort(); ab != nil {
			return Result{ToolCalls: toolCalls, Duration: time.Since(start), CommitState: nopCommit}, ab
		}
		return Result{ToolCalls: toolCalls, Duration: time.Since(start), CommitState: nopCommit}, err
	}

	parsed, err := parseScriptReturn(vm, unwrapped)
	if err != nil {
		return Result{ToolCalls: toolCalls, Duration: time.Since(start), CommitState: nopCommit}, err
	}

	diff := staged.diff()
	parsed.ToolCalls = toolCalls
	parsed.Duration = time.Since(start)
	parsed.StateDiff = diff
	parsed.CommitState = nopCommit

	if req.DryRun || e == nil || e.state == nil || strings.TrimSpace(req.ScheduleID) == "" || !diff.HasChanges() {
		return parsed, nil
	}

	if !parsed.Wake {
		// Noop (0 LLM tokens): commit KV state immediately.
		if err := e.state.ApplyStateDiff(req.ScheduleID, diff); err != nil {
			return Result{ToolCalls: toolCalls, Duration: parsed.Duration, CommitState: nopCommit}, fmt.Errorf("commit check script state: %w", err)
		}
		return parsed, nil
	}

	// Wake==true: defer state persistence until host confirms wakeup delivery succeeded.
	schedID := req.ScheduleID
	storeRef := e.state
	var once sync.Once
	var commitErr error
	parsed.CommitState = func() error {
		once.Do(func() {
			commitErr = storeRef.ApplyStateDiff(schedID, diff)
		})
		return commitErr
	}
	return parsed, nil
}

func lockdownGlobals(vm *goja.Runtime) error {
	deny := func(goja.FunctionCall) goja.Value {
		panic(vm.NewTypeError("dynamic code execution (eval/Function) is disabled in check_script sandbox"))
	}
	if err := vm.Set("__blockedExec", deny); err != nil {
		return err
	}
	const preamble = `(function() {
		var deny = globalThis.__blockedExec;
		var ctors = [
			Function,
			(async function(){}).constructor,
			(function*(){}).constructor
		];
		for (var i = 0; i < ctors.length; i++) {
			var C = ctors[i];
			if (C && C.prototype) {
				try {
					Object.defineProperty(C.prototype, "constructor", {
						value: deny,
						writable: false,
						configurable: false
					});
				} catch (_) {}
			}
		}
		try {
			Object.defineProperty(globalThis, "eval", {
				value: deny,
				writable: false,
				configurable: false
			});
		} catch (_) {}
		try {
			Object.defineProperty(globalThis, "Function", {
				value: deny,
				writable: false,
				configurable: false
			});
		} catch (_) {}
		var hidden = ["fetch", "XMLHttpRequest", "WebSocket", "process", "require", "fs", "child_process", "Deno", "Bun"];
		for (var j = 0; j < hidden.length; j++) {
			try {
				Object.defineProperty(globalThis, hidden[j], {
					value: undefined,
					writable: false,
					configurable: false
				});
			} catch (_) {}
		}
		delete globalThis.__blockedExec;
	})();`
	_, err := vm.RunString(preamble)
	return err
}

func bindHostObjects(
	vm *goja.Runtime,
	ctx context.Context,
	req RunRequest,
	staged *stagedState,
	guardToolCall func(name string),
) error {
	throwErr := func(err error) {
		panic(vm.NewGoError(err))
	}

	// 1. tools.* (strictly 8 read-only whitelisted functions)
	toolsObj := vm.NewObject()
	_ = toolsObj.Set("web_fetch", func(rawURL string) string {
		guardToolCall("tools.web_fetch")
		out, err := execWebFetch(ctx, req.Tools, rawURL)
		if err != nil {
			throwErr(err)
		}
		return out
	})
	_ = toolsObj.Set("web_search", func(query string) any {
		guardToolCall("tools.web_search")
		q := strings.TrimSpace(query)
		if q == "" {
			throwErr(errors.New("tools.web_search: query is required"))
		}
		if req.Tools.WebSearch == nil {
			throwErr(errors.New("tools.web_search is not configured"))
		}
		res, err := req.Tools.WebSearch(ctx, q)
		if err != nil {
			throwErr(err)
		}
		return res
	})
	_ = toolsObj.Set("read", func(path string) string {
		guardToolCall("tools.read")
		resolved, err := sandbox.ValidateScriptReadPath(req.Tools.WorkspaceRoot, req.Tools.MountedRoots, path)
		if err != nil {
			throwErr(err)
		}
		txt, err := sandboxReadFile(resolved, MaxReadBytes)
		if err != nil {
			throwErr(err)
		}
		return txt
	})
	_ = toolsObj.Set("glob", func(pattern string) []string {
		guardToolCall("tools.glob")
		matches, err := sandbox.ValidateScriptGlob(req.Tools.WorkspaceRoot, req.Tools.MountedRoots, pattern, MaxGlobMatches)
		if err != nil {
			throwErr(err)
		}
		return matches
	})
	_ = toolsObj.Set("todo_list", func() any {
		guardToolCall("tools.todo_list")
		if req.Tools.TodoList == nil {
			return []any{}
		}
		res, err := req.Tools.TodoList(ctx)
		if err != nil {
			throwErr(err)
		}
		return res
	})
	_ = toolsObj.Set("reminder_list", func() any {
		guardToolCall("tools.reminder_list")
		if req.Tools.ReminderList == nil {
			return []any{}
		}
		res, err := req.Tools.ReminderList(ctx)
		if err != nil {
			throwErr(err)
		}
		return res
	})
	_ = toolsObj.Set("calendar_list", func() any {
		guardToolCall("tools.calendar_list")
		if req.Tools.CalendarList == nil {
			return []any{}
		}
		res, err := req.Tools.CalendarList(ctx)
		if err != nil {
			throwErr(err)
		}
		return res
	})
	_ = toolsObj.Set("memory_read", func(queryOrPath string) any {
		guardToolCall("tools.memory_read")
		if req.Tools.MemoryRead == nil {
			return ""
		}
		res, err := req.Tools.MemoryRead(ctx, queryOrPath)
		if err != nil {
			throwErr(err)
		}
		return res
	})

	// 2. state.* (per-schedule buffered KV cursor)
	stateObj := vm.NewObject()
	_ = stateObj.Set("get", func(key string) goja.Value {
		v, ok, err := staged.get(key)
		if err != nil {
			throwErr(err)
		}
		if !ok || v == nil {
			return goja.Null()
		}
		return vm.ToValue(v)
	})
	_ = stateObj.Set("set", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) < 2 {
			throwErr(errors.New("state.set requires (key, value)"))
		}
		key := call.Arguments[0].String()
		valArg := call.Arguments[1]
		if goja.IsUndefined(valArg) {
			_, err := staged.del(key)
			if err != nil {
				throwErr(err)
			}
			return goja.Undefined()
		}
		if err := staged.set(key, valArg.Export()); err != nil {
			throwErr(err)
		}
		return goja.Undefined()
	})
	_ = stateObj.Set("delete", func(key string) bool {
		existed, err := staged.del(key)
		if err != nil {
			throwErr(err)
		}
		return existed
	})
	_ = stateObj.Set("keys", func() []string {
		return staged.keys()
	})

	// 3. task.info() (read-only task telemetry)
	taskObj := vm.NewObject()
	_ = taskObj.Set("info", func() goja.Value {
		info := vm.NewObject()
		_ = info.Set("id", req.Task.ID)
		_ = info.Set("title", req.Task.Title)
		_ = info.Set("kind", req.Task.Kind)
		if req.Task.LastCheckAt.IsZero() {
			_ = info.Set("lastCheckAt", goja.Null())
		} else {
			_ = info.Set("lastCheckAt", req.Task.LastCheckAt.Format(time.RFC3339))
		}
		_ = info.Set("checkCount", req.Task.CheckCount)
		_ = info.Set("wakeCount", req.Task.WakeCount)
		_, _ = vm.RunString("Object.freeze")
		if freezeFn, ok := goja.AssertFunction(vm.Get("Object").ToObject(vm).Get("freeze")); ok {
			_, _ = freezeFn(goja.Undefined(), info)
		}
		return info
	})

	if err := vm.Set("tools", toolsObj); err != nil {
		return err
	}
	if err := vm.Set("state", stateObj); err != nil {
		return err
	}
	if err := vm.Set("task", taskObj); err != nil {
		return err
	}
	_, err := vm.RunString(`Object.freeze(tools); Object.freeze(state); Object.freeze(task);`)
	return err
}

func execWebFetch(ctx context.Context, tools HostTools, rawURL string) (string, error) {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return "", errors.New("tools.web_fetch: url is required")
	}
	if len(u) > 8192 {
		return "", errors.New("tools.web_fetch: url exceeds 8192 bytes")
	}
	parsed, err := url.Parse(u)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("tools.web_fetch: url must use http:// or https://; got %q", rawURL)
	}
	if parsed.User != nil {
		return "", errors.New("tools.web_fetch: url must not contain embedded credentials")
	}

	if tools.WebFetch != nil {
		txt, err := tools.WebFetch(ctx, u)
		if err != nil {
			return "", err
		}
		return truncateRunes(txt, MaxWebFetchRunes), nil
	}

	client := tools.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 12 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("too many redirects")
				}
				if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
					return fmt.Errorf("redirect to disallowed scheme %q", req.URL.Scheme)
				}
				if req.URL.User != nil {
					return errors.New("redirect URL contains embedded credentials")
				}
				return nil
			},
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "AgentLite-ScriptCheck/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxWebFetchBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("tools.web_fetch HTTP %d: %s", resp.StatusCode, truncateRunes(strings.TrimSpace(string(body)), 240))
	}
	return truncateRunes(string(body), MaxWebFetchRunes), nil
}

func unwrapPromiseResult(val goja.Value) (goja.Value, error) {
	if val == nil || goja.IsUndefined(val) || goja.IsNull(val) {
		return val, nil
	}
	p, ok := val.Export().(*goja.Promise)
	if !ok {
		return val, nil
	}
	switch p.State() {
	case goja.PromiseStateFulfilled:
		return p.Result(), nil
	case goja.PromiseStateRejected:
		res := p.Result()
		if res == nil || goja.IsUndefined(res) || goja.IsNull(res) {
			return nil, errors.New("check script rejected without error reason")
		}
		if ex := res.Export(); ex != nil {
			if err, isErr := ex.(error); isErr {
				return nil, err
			}
		}
		return nil, errors.New(res.String())
	default:
		return nil, errors.New("check script returned an unresolved pending Promise")
	}
}

func parseScriptReturn(vm *goja.Runtime, val goja.Value) (Result, error) {
	if val == nil || goja.IsUndefined(val) || goja.IsNull(val) {
		return Result{Wake: false}, nil
	}
	obj, ok := val.(*goja.Object)
	if !ok {
		return Result{}, fmt.Errorf("check script must return null, undefined, or { wake: boolean, ... }; got %T", val.Export())
	}
	wakeVal := obj.Get("wake")
	if wakeVal == nil || goja.IsUndefined(wakeVal) || !wakeVal.ToBoolean() {
		return Result{Wake: false}, nil
	}

	promptVal := obj.Get("prompt")
	if promptVal == nil || goja.IsUndefined(promptVal) || goja.IsNull(promptVal) {
		return Result{}, errors.New("check script returned wake:true without a non-empty prompt")
	}
	rawPrompt := strings.TrimSpace(promptVal.String())
	if rawPrompt == "" {
		return Result{}, errors.New("check script returned wake:true with an empty prompt")
	}
	prompt, truncated := truncateUTF8Bytes(rawPrompt, MaxPromptBytes)

	tier := "AMBIENT"
	if tierVal := obj.Get("tier"); tierVal != nil && !goja.IsUndefined(tierVal) && !goja.IsNull(tierVal) {
		t := strings.ToUpper(strings.TrimSpace(tierVal.String()))
		if t != "" {
			if t != "AMBIENT" && t != "PUSH" {
				return Result{}, fmt.Errorf("invalid wake tier %q (expected AMBIENT or PUSH)", tierVal.String())
			}
			tier = t
		}
	}

	completeWatch := false
	if cwVal := obj.Get("completeWatch"); cwVal != nil && !goja.IsUndefined(cwVal) && !goja.IsNull(cwVal) {
		completeWatch = cwVal.ToBoolean()
	}

	_ = vm
	return Result{
		Wake:            true,
		Prompt:          prompt,
		PromptTruncated: truncated,
		Tier:            tier,
		CompleteWatch:   completeWatch,
	}, nil
}

func cleanJSError(err error) error {
	var jsEx *goja.Exception
	if errors.As(err, &jsEx) {
		if val := jsEx.Value(); val != nil {
			if ex := val.Export(); ex != nil {
				if goErr, ok := ex.(error); ok {
					return goErr
				}
			}
		}
	}
	return err
}

func truncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}
	const suffix = "\n…(truncated)"
	if maxBytes <= len(suffix) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut], true
	}
	limit := maxBytes - len(suffix)
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	if cut == 0 && limit > 0 {
		_, size := utf8.DecodeRuneInString(s)
		if size <= limit {
			cut = size
		}
	} else if cut < len(s) {
		_, size := utf8.DecodeRuneInString(s[cut:])
		if cut+size <= limit {
			cut += size
		}
	}
	return s[:cut] + suffix, true
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes]) + "…(truncated)"
}

func sandboxReadFile(resolved string, maxBytes int) (string, error) {
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("cannot read directory %q", resolved)
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxBytes {
		txt, _ := truncateUTF8Bytes(string(raw[:maxBytes]), maxBytes)
		return txt, nil
	}
	return string(raw), nil
}
