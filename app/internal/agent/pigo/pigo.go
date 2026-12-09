// Package pigo adapts the in-process pure-Go pi-go SDK to agent.Backend.
// It runs without Node.js or child processes and binds Agent Lite's local
// MCP server directly in-memory over pipe transports (zero localhost socket),
// while still loading user-configured external servers from <AgentDir>/mcp.json.
package pigo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"pi-go/ext/bgproc"
	"pi-go/ext/bgworker"
	piagent "pi-go/pkg/agent"
	"pi-go/pkg/ai"
	"pi-go/pkg/extensions"
	pimcp "pi-go/pkg/mcp"
	"pi-go/pkg/runtime"
	"pi-go/pkg/sdk"

	"agentlite/internal/agent"
)

// Version is shown in Setup/Settings to identify the built-in runtime.
const Version = "pi-go 1.7.2 (built-in)"

// Config configures an in-process pi-go backend.
type Config struct {
	AgentDir     string
	Cwd          string
	SessionDir   string
	NoSession    bool
	Provider     string
	Model        string
	Thinking     string
	SystemPrompt string
	Env          map[string]string

	// LiteServer is Agent Lite's in-process *mcp.Server. When non-nil, it is
	// mounted under the "lite" namespace with direct tool exposure and a 300s
	// timeout (covering the 120s destructive confirmation card).
	LiteServer *gomcp.Server

	// StudioServer optionally mounts heavy L2 App-Builder tools (plugin_create,
	// plugin_validate, plugin_templates) under "studio" with deferred exposure
	// (activated on demand via pi-go tool_search) to cut Turn-1 token cost.
	StudioServer *gomcp.Server

	// Background worker delegation (pi-go ext/bgworker): when EnableBackgroundTasks
	// is true, the main session acts as a responsive Personal Agent receptionist
	// while delegating long multi-step tasks to isolated background workers.
	EnableBackgroundTasks bool
	BGArtifactDir         string
	MaxBGConcurrency      int
	WorkerServer          *gomcp.Server // sandboxed MCP server for background workers

	// Optional overrides for tests and extensions.
	ExtraMCPEntries    []pimcp.ServerEntry
	AutoEnableCodemode *bool
	StreamFn           ai.StreamFn
	Registry           *ai.Registry
	BeforeStart        func() error
	BeforeToolCall     func(toolName string, input map[string]any) (block bool, reason string)
	OnCompact          func(sessionLabel, summary string)
	Logf               func(format string, args ...any)
}

// Backend implements agent.Backend using pi-go/pkg/sdk completely in-process.
type Backend struct {
	cfg             Config
	inner           *sdk.Backend
	bgCtrl          *bgworker.Controller
	bgProcMgr       *bgproc.Manager
	bgEnv           map[string]string
	prefixMutations *atomic.Int64
	events          chan agent.Event

	mu     sync.Mutex
	closed bool
	done   chan struct{}
}

// New constructs a Backend. Call Start before sending prompts.
func New(cfg Config) *Backend {
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	var extra []pimcp.ServerEntry
	if cfg.LiteServer != nil {
		extra = append(extra, pimcp.ServerEntry{
			Name: "lite",
			Config: pimcp.ServerConfig{
				InMemoryServer: cfg.LiteServer,
				Exposure:       piagent.ExposureDirect,
				Timeout:        300, // covers the 120s confirm card wait (S4)
				Description:    "Agent Lite UI and personal apps",
			},
			Source: "in-memory",
		})
	}
	if cfg.StudioServer != nil {
		extra = append(extra, pimcp.ServerEntry{
			Name: "studio",
			Config: pimcp.ServerConfig{
				InMemoryServer: cfg.StudioServer,
				Exposure:       piagent.ExposureDeferred,
				Timeout:        300,
				Description:    "L2 self-built App & PC Board Studio tools (templates, validate, create)",
			},
			Source: "in-memory",
		})
	}
	extra = append(extra, cfg.ExtraMCPEntries...)

	envCopy := make(map[string]string, len(cfg.Env))
	for k, v := range cfg.Env {
		envCopy[k] = v
	}

	var inlineExts []extensions.InlineExtension
	var bgCtrl *bgworker.Controller
	var bgEnv map[string]string

	// Managed background OS process supervision (pi-go ext/bgproc):
	// replaces `nohup ... & disown` inside synchronous bash with isolated
	// process groups, bounded rolling logs, and clean SIGTERM->SIGKILL teardown.
	bgProcEnv := make(map[string]string, len(cfg.Env))
	for k, v := range cfg.Env {
		bgProcEnv[k] = v
	}
	var bgProcLogDir string
	if cfg.AgentDir != "" {
		bgProcLogDir = filepath.Join(cfg.AgentDir, "bgproc_logs")
	}
	bgProcExt, bgProcMgr := bgproc.NewWithManager(bgproc.Options{
		LogDir:              bgProcLogDir,
		KeepOnSessionSwitch: true,
		Env:                 bgProcEnv,
	})
	inlineExts = append(inlineExts, bgProcExt)

	if cfg.EnableBackgroundTasks {
		bgEnv = make(map[string]string, len(cfg.Env)+1)
		for k, v := range cfg.Env {
			bgEnv[k] = v
		}
		if cfg.AgentDir != "" {
			bgEnv["PI_CODING_AGENT_DIR"] = cfg.AgentDir
		}
		var workerMCP []pimcp.ServerEntry
		if cfg.WorkerServer != nil {
			workerMCP = append(workerMCP, pimcp.ServerEntry{
				Name: "lite",
				Config: pimcp.ServerConfig{
					InMemoryServer: cfg.WorkerServer,
					Exposure:       piagent.ExposureDirect,
					Timeout:        300,
					Description:    "Agent Lite background worker tools (skills, calc, personal data, L2 studio)",
				},
				Source: "in-memory",
			})
		}
		enableBuiltin := true
		enableMCP := false
		maxConc := cfg.MaxBGConcurrency
		if maxConc <= 0 {
			maxConc = 3
		}
		bgExt, ctrl := bgworker.NewWithController(bgworker.Options{
			MaxConcurrency:     maxConc,
			DefaultTimeout:     10 * time.Minute,
			ArtifactDir:        cfg.BGArtifactDir,
			Env:                bgEnv,
			EnableBuiltinTools: &enableBuiltin, // enable read/bash/edit/write alongside MCP tools
			NoMCP:              &enableMCP,
			ExtraMCPEntries:    workerMCP,
			StreamFn:           cfg.StreamFn,
		})
		inlineExts = append(inlineExts, bgExt)
		bgCtrl = ctrl
	}
	// KV-Cache Prefix Freeze Guard (zero pi-go changes required):
	// 1. Intercepts volatile bgworker "background_tasks" section BEFORE
	//    pi-go folds it into messages[0] (which would bust the entire DeepSeek
	//    prefix KV-Cache mid-session!), redirecting it to an append-only
	//    CustomMessage right before the user prompt whenever it changes.
	// 2. Computes a deterministic SHA-256 hash of the effective system prompt
	//    prefix on every turn within a session and counts any unexpected
	//    mid-session prefix mutation (exposed via Backend.PrefixMutations()).
	prefixMutations := &atomic.Int64{}
	{
		var pfMu sync.Mutex
		lastBGDigest := ""
		lastPrefixHash := ""
		inlineExts = append(inlineExts, extensions.NewExtension("kv-cache-prefix-freeze", func(api extensions.API) error {
			api.OnSessionSwitch(func(_ extensions.Context, _ extensions.SessionSwitchEvent) error {
				pfMu.Lock()
				lastBGDigest = ""
				lastPrefixHash = ""
				pfMu.Unlock()
				return nil
			})
			api.OnBeforeAgentStart(func(_ extensions.Context, ev extensions.BeforeAgentStartEvent) (*extensions.BeforeAgentStartResult, error) {
				var outMsg *extensions.CustomMessage
				if ev.SystemPromptOptions != nil && len(ev.SystemPromptOptions.CustomSections) > 0 {
					if bgSec, ok := ev.SystemPromptOptions.CustomSections["background_tasks"]; ok {
						delete(ev.SystemPromptOptions.CustomSections, "background_tasks")
						bgSec = strings.TrimSpace(bgSec)
						pfMu.Lock()
						changed := bgSec != "" && bgSec != lastBGDigest
						if changed {
							lastBGDigest = bgSec
						}
						pfMu.Unlock()
						if changed {
							outMsg = &extensions.CustomMessage{
								CustomType: "bg_tasks_digest",
								Content:    "[background_tasks]\n" + bgSec + "\n[/background_tasks]",
								Display:    false,
							}
						}
					}
				}
				// Verify byte-level immutability of effective system prompt prefix.
				h := hashSystemPromptDraft(ev.SystemPrompt, ev.SystemPromptOptions)
				pfMu.Lock()
				if lastPrefixHash != "" && h != lastPrefixHash {
					prefixMutations.Add(1)
					cfg.Logf("pigo: KV-Cache warning: mid-session system prompt prefix mutated (%s -> %s)", lastPrefixHash[:8], h[:8])
				}
				lastPrefixHash = h
				pfMu.Unlock()
				if outMsg != nil {
					return &extensions.BeforeAgentStartResult{Message: outMsg}, nil
				}
				return nil, nil
			})
			return nil
		}))
	}
	if cfg.BeforeToolCall != nil {
		beforeTool := cfg.BeforeToolCall
		inlineExts = append(inlineExts, extensions.NewExtension("a2a-tool-guard", func(api extensions.API) error {
			api.OnToolCall(func(_ extensions.Context, ev extensions.ToolCallEvent) (*extensions.ToolCallResult, error) {
				if block, reason := beforeTool(ev.ToolName, ev.Input); block {
					return &extensions.ToolCallResult{Block: true, Reason: reason}, nil
				}
				return nil, nil
			})
			return nil
		}))
	}
	if cfg.OnCompact != nil {
		onCompact := cfg.OnCompact
		inlineExts = append(inlineExts, extensions.NewExtension("memory-compaction-flush", func(api extensions.API) error {
			api.OnSessionCompact(func(ctx extensions.Context, ev extensions.SessionCompactEvent) error {
				label := ""
				if sm := ctx.SessionManager(); sm != nil {
					label = sm.SessionName()
				}
				onCompact(label, ev.CompactionEntry.Summary)
				return nil
			})
			return nil
		}))
	}

	beforeStart := func() error {
		for _, d := range []string{cfg.AgentDir, cfg.Cwd, cfg.SessionDir, cfg.BGArtifactDir, bgProcLogDir} {
			if d != "" {
				if err := os.MkdirAll(d, 0o700); err != nil {
					return err
				}
			}
		}
		if cfg.BeforeStart != nil {
			return cfg.BeforeStart()
		}
		return nil
	}

	inner := sdk.New(sdk.Config{
		AgentDir:           cfg.AgentDir,
		Cwd:                cfg.Cwd,
		SessionDir:         cfg.SessionDir,
		NoSession:          cfg.NoSession,
		Provider:           cfg.Provider,
		Model:              cfg.Model,
		Thinking:           cfg.Thinking,
		SystemPrompt:       cfg.SystemPrompt,
		BuiltinTools:       true, // enable built-in read/bash/edit/write alongside MCP tools
		NoContextFiles:     true,  // never read host AGENTS.md/CLAUDE.md
		NoSkills:           true,  // Agent Lite uses its own progressive skill_read catalog
		NoPromptTemplates:  true,
		Extensions:         inlineExts,
		Env:                envCopy,
		ExtraMCPEntries:    extra,
		AutoEnableCodemode: cfg.AutoEnableCodemode,
		StreamFn:           cfg.StreamFn,
		Registry:           cfg.Registry,
		BeforeStart:        beforeStart,
		TrimToolPrefix:     "mcp__lite__",
		Logf:               cfg.Logf,
	})

	b := &Backend{
		cfg:             cfg,
		inner:           inner,
		bgCtrl:          bgCtrl,
		bgProcMgr:       bgProcMgr,
		bgEnv:           bgEnv,
		prefixMutations: prefixMutations,
		events:          make(chan agent.Event, 1024),
		done:            make(chan struct{}),
	}
	go b.pumpEvents()
	return b
}

// PrefixMutations returns the number of unexpected mid-session system-prompt
// prefix mutations detected across turns (healthy steady state is 0).
func (b *Backend) PrefixMutations() int {
	if b.prefixMutations == nil {
		return 0
	}
	return int(b.prefixMutations.Load())
}

func hashSystemPromptDraft(base string, draft *extensions.SystemPromptDraft) string {
	h := sha256.New()
	_, _ = h.Write([]byte(base))
	if draft != nil {
		if draft.ForceSystemPrompt != nil {
			_, _ = h.Write([]byte("\x00force:"))
			_, _ = h.Write([]byte(*draft.ForceSystemPrompt))
		}
		if draft.AppendSystemPrompt != "" {
			_, _ = h.Write([]byte("\x00append:"))
			_, _ = h.Write([]byte(draft.AppendSystemPrompt))
		}
		if len(draft.CustomSections) > 0 {
			keys := make([]string, 0, len(draft.CustomSections))
			for k := range draft.CustomSections {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			_, _ = h.Write([]byte("\x00sec:"))
			for _, k := range keys {
				_, _ = h.Write([]byte(k))
				_, _ = h.Write([]byte{'='})
				_, _ = h.Write([]byte(draft.CustomSections[k]))
				_, _ = h.Write([]byte{0})
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (b *Backend) pumpEvents() {
	src := b.inner.Events()
	for {
		select {
		case <-b.done:
			return
		case ev := <-src:
			mapped := mapEvent(ev)
			select {
			case b.events <- mapped:
			case <-b.done:
				return
			default:
				b.cfg.Logf("pigo: event channel full, dropping %s", mapped.Kind)
			}
		}
	}
}

func mapStatus(s sdk.Status) agent.Status {
	switch s {
	case sdk.Starting:
		return agent.Starting
	case sdk.Ready:
		return agent.Ready
	case sdk.Busy:
		return agent.Busy
	default:
		return agent.Offline
	}
}

func mapEvent(ev sdk.Event) agent.Event {
	tool := strings.TrimPrefix(ev.Tool, "mcp__studio__")
	return agent.Event{
		Kind:    agent.EventKind(ev.Kind),
		Text:    ev.Text,
		Tool:    tool,
		ToolID:  ev.ToolID,
		Args:    ev.Args,
		Result:  ev.Result,
		IsError: ev.IsError,
		Aborted: ev.Aborted,
		Status:  mapStatus(ev.Status),
	}
}

// Start initializes the in-process SessionRuntime and connects MCP servers.
func (b *Backend) Start() error {
	return b.inner.Start(context.Background())
}

// Prompt sends a user message (or queues a follow-up while busy).
func (b *Backend) Prompt(text string) error { return b.inner.Prompt(text) }

// Abort cancels the active run.
func (b *Backend) Abort() error { return b.inner.Abort() }

// NewSession starts a fresh conversation.
func (b *Backend) NewSession() error { return b.inner.NewSession() }

// SetModel switches model and/or thinking level.
func (b *Backend) SetModel(model, thinking string) error { return b.inner.SetModel(model, thinking) }

// SetEnv updates an environment variable (e.g. DEEPSEEK_API_KEY) for both the
// active runtime, background workers, and future restarts.
func (b *Backend) SetEnv(k, v string) {
	b.mu.Lock()
	if b.bgEnv != nil {
		b.bgEnv[k] = v
	}
	b.mu.Unlock()
	b.inner.SetEnv(k, v)
}

// BGTasks returns point-in-time snapshots of all background worker tasks.
func (b *Backend) BGTasks() []agent.BGTask {
	if b.bgCtrl == nil {
		return nil
	}
	snaps := b.bgCtrl.Snapshots()
	out := make([]agent.BGTask, len(snaps))
	for i, s := range snaps {
		tool := strings.TrimPrefix(strings.TrimPrefix(s.ActiveTool, "mcp__lite__"), "mcp__studio__")
		out[i] = agent.BGTask{
			ID:            s.ID,
			Title:         s.Title,
			Mode:          string(s.Mode),
			Status:        string(s.Status),
			Model:         s.Model,
			OutputFile:    s.OutputFile,
			ActiveTool:    tool,
			ToolCallCount: s.ToolCallCount,
			TurnCount:     s.TurnCount,
			TotalTokens:   s.TotalTokens,
			ElapsedMs:     s.ElapsedMs,
			Summary:       s.Summary,
			Error:         s.Error,
		}
	}
	return out
}

// CancelBGTask cancels one or all active background worker tasks.
func (b *Backend) CancelBGTask(id string, all bool) []string {
	if b.bgCtrl == nil {
		return nil
	}
	return b.bgCtrl.Cancel(id, all, false)
}

// SteerBGTask injects mid-flight steering or follow-up guidance into a running worker.
func (b *Backend) SteerBGTask(id, message, delivery string) error {
	if b.bgCtrl == nil {
		return fmt.Errorf("background tasks are not enabled")
	}
	return b.bgCtrl.SteerTask(id, message, delivery)
}

// ReadBGOutput reads a completed background task's full deliverable file.
func (b *Backend) ReadBGOutput(id string) (string, error) {
	if b.bgCtrl == nil {
		return "", fmt.Errorf("background tasks are not enabled")
	}
	snap, ok := b.bgCtrl.Snapshot(id)
	if !ok {
		return "", fmt.Errorf("background task %q not found", id)
	}
	if snap.OutputFile == "" {
		return snap.Summary, nil
	}
	raw, err := os.ReadFile(snap.OutputFile)
	if err != nil {
		if snap.Summary != "" {
			return snap.Summary, nil
		}
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// Events returns the ordered agent event channel.
func (b *Backend) Events() <-chan agent.Event { return b.events }

// Status reports the current lifecycle status.
func (b *Backend) Status() agent.Status { return mapStatus(b.inner.Status()) }

// Restart closes the current SessionRuntime and starts a fresh one.
func (b *Backend) Restart() error { return b.inner.Restart() }

// Runtime returns the active pi-go SessionRuntime for inspection (e.g. MCP/Skill managers).
func (b *Backend) Runtime() *runtime.SessionRuntime { return b.inner.Runtime() }

// SessionStats reports aggregate token and prompt-cache usage for the active
// session, plus the true active context window size (ContextTokens) from the
// latest assistant turn in the active post-compaction context.
func (b *Backend) SessionStats() agent.SessionUsage {
	rt := b.inner.Runtime()
	if rt == nil {
		return agent.SessionUsage{}
	}
	st := rt.GetSessionStats()
	ctxTokens := 0
	lastInput := 0
	lastCacheRead := 0
	lastColdStart := false
	if sm := rt.SessionManager(); sm != nil {
		msgs := sm.BuildContext().Messages
		var lastTS, prevTS int64
		foundLast := false
		for i := len(msgs) - 1; i >= 0; i-- {
			m := msgs[i]
			if m.Role == ai.RoleAssistant && m.Usage != nil {
				if !foundLast {
					ctxTokens = m.Usage.Input + m.Usage.CacheRead + m.Usage.Output
					lastInput = m.Usage.Input
					lastCacheRead = m.Usage.CacheRead
					lastTS = m.Timestamp
					foundLast = true
				} else {
					prevTS = m.Timestamp
					break
				}
			}
		}
		if foundLast && lastInput+lastCacheRead > 0 {
			lastPct := (lastCacheRead * 100) / (lastInput + lastCacheRead)
			const idleTTLMs = int64(30 * 60 * 1000) // 30 min idle gap -> expected cold start / TTL re-warm
			if lastPct < 50 && (prevTS == 0 || (lastTS > prevTS && lastTS-prevTS >= idleTTLMs)) {
				lastColdStart = true
			}
		}
	}
	return agent.SessionUsage{
		Input:         st.Tokens.Input,
		Output:        st.Tokens.Output,
		CacheRead:     st.Tokens.CacheRead,
		CacheWrite:    st.Tokens.CacheWrite,
		Total:         st.Tokens.Total,
		ContextTokens: ctxTokens,
		Cost:          st.Cost,
		LastInput:     lastInput,
		LastCacheRead: lastCacheRead,
		LastColdStart: lastColdStart,
	}
}

// CurrentSessionFile returns the active JSONL session path on disk.
func (b *Backend) CurrentSessionFile() string {
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return ""
	}
	return rt.SessionManager().SessionFile()
}

// SwitchSession switches the live pi-go runtime to sessionPath and returns its
// user/assistant dialogue bubbles for UI hydration.
func (b *Backend) SwitchSession(sessionPath string) ([]agent.SessionMessage, error) {
	rt := b.inner.Runtime()
	if rt == nil {
		return nil, fmt.Errorf("agent runtime is not started")
	}
	if err := rt.SwitchSession(context.Background(), sessionPath); err != nil {
		return nil, err
	}
	return extractSessionMessages(rt), nil
}

// NewSessionFile starts a fresh JSONL session with an optional display name and
// returns its newly allocated session file path.
func (b *Backend) NewSessionFile(name string) (string, error) {
	rt := b.inner.Runtime()
	if rt == nil {
		return "", fmt.Errorf("agent runtime is not started")
	}
	if err := rt.NewSession(context.Background(), ""); err != nil {
		return "", err
	}
	if strings.TrimSpace(name) != "" {
		rt.SetSessionName(strings.TrimSpace(name))
	}
	if sm := rt.SessionManager(); sm != nil {
		return sm.SessionFile(), nil
	}
	return "", nil
}

// SetSessionName updates the active session's metadata name inside its JSONL file.
func (b *Backend) SetSessionName(name string) {
	rt := b.inner.Runtime()
	if rt == nil || strings.TrimSpace(name) == "" {
		return
	}
	rt.SetSessionName(strings.TrimSpace(name))
}

// SessionMessages returns the user/assistant dialogue messages of the active session.
func (b *Backend) SessionMessages() []agent.SessionMessage {
	rt := b.inner.Runtime()
	if rt == nil {
		return nil
	}
	return extractSessionMessages(rt)
}

// Compact triggers pi-go's native context compaction at Agent Lite's sweet-spot
// token threshold (well before DeepSeek's 1M context window) so Main Chat stays
// sharp and fires OnSessionCompact for boundary Event distillation.
func (b *Backend) Compact(customInstructions string) error {
	rt := b.inner.Runtime()
	if rt == nil {
		return fmt.Errorf("agent runtime is not started")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	_, err := rt.Compact(ctx, customInstructions)
	return err
}

func extractSessionMessages(rt *runtime.SessionRuntime) []agent.SessionMessage {
	sm := rt.SessionManager()
	if sm == nil {
		return nil
	}
	ctx := sm.BuildContext()
	var out []agent.SessionMessage
	for _, m := range ctx.Messages {
		switch m.Role {
		case ai.RoleUser:
			txt := messagePlainText(m)
			txt = stripInternalDirectives(txt)
			if txt == "" {
				continue
			}
			out = append(out, agent.SessionMessage{Role: "user", Text: txt})
		case ai.RoleAssistant:
			txt := messagePlainText(m)
			if txt == "" {
				continue
			}
			out = append(out, agent.SessionMessage{Role: "assistant", Text: txt})
		}
	}
	return out
}

func messagePlainText(m ai.Message) string {
	if !m.ContentIsBlocks {
		return strings.TrimSpace(m.RawText)
	}
	var parts []string
	for _, blk := range m.Content {
		if blk.Type == ai.ContentText {
			if t := strings.TrimSpace(blk.Text); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

// stripInternalDirectives removes runtime context blocks ([context]...[/context],
// [active_events_l0]...[/active_events_l0]), single-line directives ([session_lang:...],
// [chat_scope:...]), and drops synthetic internal hooks ([proactive_hook], [Background Task])
// completely so they NEVER leak into visible chat bubbles on session restore.
func stripInternalDirectives(txt string) string {
	txt = strings.TrimSpace(txt)
	if txt == "" {
		return ""
	}
	// Strip paired multi-line runtime blocks regardless of position at the front.
	stripPaired := func(s, openTag, closeTag string) string {
		for {
			s = strings.TrimSpace(s)
			if !strings.HasPrefix(s, openTag) {
				return s
			}
			end := strings.Index(s, closeTag)
			if end < 0 {
				return ""
			}
			s = strings.TrimSpace(s[end+len(closeTag):])
		}
	}
	for {
		before := txt
		txt = stripPaired(txt, "[context]", "[/context]")
		txt = stripPaired(txt, "[active_events_l0]", "[/active_events_l0]")
		txt = stripPaired(txt, "[session_context]", "[/session_context]")
		txt = stripPaired(txt, "[auto_recall]", "[/auto_recall]")
		txt = stripPaired(txt, "[contextual_greeting_context]", "[/contextual_greeting_context]")
		txt = stripPaired(txt, "[proactive_hook", "[/proactive_hook]")
		lines := strings.Split(txt, "\n")
		i := 0
		for i < len(lines) {
			ln := strings.TrimSpace(lines[i])
			if ln == "" ||
				strings.HasPrefix(ln, "[session_lang:") ||
				strings.HasPrefix(ln, "[chat_scope:") {
				i++
				continue
			}
			break
		}
		txt = strings.TrimSpace(strings.Join(lines[i:], "\n"))
		if txt == before {
			break
		}
	}
	if txt == "" ||
		strings.Contains(txt, "[proactive_hook") ||
		strings.HasPrefix(txt, "[Background Task") ||
		strings.HasPrefix(txt, "[context]") {
		return ""
	}
	return txt
}

// Close shuts down the in-process runtime and stops event forwarding.
func (b *Backend) Close() error {
	err := b.inner.Close()
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		close(b.done)
	}
	b.mu.Unlock()
	return err
}

var (
	_ agent.Backend              = (*Backend)(nil)
	_ agent.BackgroundController = (*Backend)(nil)
	_ agent.StatsProvider        = (*Backend)(nil)
	_ agent.SessionController    = (*Backend)(nil)
)
