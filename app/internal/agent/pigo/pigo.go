// Package pigo adapts the in-process pure-Go pi-go SDK to agent.Backend.
// It runs without Node.js or child processes and binds Agent Lite's local
// MCP server directly in-memory over pipe transports (zero localhost socket),
// while still loading user-configured external servers from <AgentDir>/mcp.json.
package pigo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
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
	"pi-go/ext/contextguard"
	"pi-go/ext/hashline"
	"pi-go/ext/subagent"
	piagent "pi-go/pkg/agent"
	"pi-go/pkg/ai"
	"pi-go/pkg/ai/acp"
	"pi-go/pkg/ai/builtins"
	"pi-go/pkg/ai/copilot"
	"pi-go/pkg/ai/oauth"
	"pi-go/pkg/compaction"
	"pi-go/pkg/extensions"
	pimcp "pi-go/pkg/mcp"
	"pi-go/pkg/runtime"
	"pi-go/pkg/sdk"
	"pi-go/pkg/session"

	"agentlite/internal/agent"
)

// Version is shown in Setup/Settings to identify the built-in runtime.
const Version = "pi-go 1.12.0 (built-in)"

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

	// StudioServer optionally mounts L2 App-Builder tools (plugin_create,
	// plugin_validate, plugin_templates) under "studio" with static direct
	// exposure (matching CoreMCP) so params["tools"] never mutates mid-session
	// via tool_search or emits toolsRemoved across restarts (zero KV-Cache bust).
	StudioServer *gomcp.Server

	// Background worker delegation (pi-go ext/bgworker): when EnableBackgroundTasks
	// is true, the main session acts as a responsive Personal Agent receptionist
	// while delegating long multi-step tasks to isolated background workers
	// (Background Task cards).
	EnableBackgroundTasks bool
	BGArtifactDir         string
	MaxBGConcurrency      int
	WorkerServer          *gomcp.Server // sandboxed MCP server for background workers

	// Built-in multi-specialist subagent delegation (pi-go ext/subagent):
	// enabled by default as a native built-in tool ("subagent") for multi-specialist
	// recon/coding/review (scout, reviewer, oracle, planner, worker, delegate).
	// Subagent supports ephemeral context:"fresh" vs context:"fork" (parent KV-Cache
	// prefix sharing), which is completely distinct from pi-go's permanent
	// session-tree Fork (ForkSessionAt) and ext/bgworker background task cards.
	DisableSubagents       bool
	SubagentArtifactDir    string
	MaxSubagentConcurrency int

	// Optional overrides for tests and extensions.
	MaxTurns           int // >0 caps consecutive LLM turns per run (e.g. 45 for unattended bots/cron/server)
	ExtraMCPEntries    []pimcp.ServerEntry
	AutoEnableCodemode *bool
	StreamFn           ai.StreamFn
	StreamStallTimeout time.Duration // 0 => DefaultStreamStallTimeout (95s); < 0 disables stall watchdog
	Registry           *ai.Registry
	BeforeStart         func() error
	BeforeToolCall      func(toolName string, input map[string]any) (block bool, reason string)
	BeforeChildToolCall func(toolName string, input map[string]any) (block bool, reason string) // optional override for bgworker/subagent child calls (e.g. skip parent turn budget)
	OnCompact           func(sessionLabel, summary string)
	Logf               func(format string, args ...any)

	// FirstTurnMessages returns the transcript-side layer of an anchored
	// project session (the [member_profile] block). The prefix-freeze extension
	// delivers it as a custom message before the first user prompt, and again
	// whenever the session's context no longer carries that exact text (after a
	// compaction dropped it, or after the profile changed). It never touches the
	// system prompt, so PrefixMutations() stays 0. nil keeps today's behaviour.
	FirstTurnMessages func() string
	// ProjectUpdate returns the [project_update] block for the current turn, or
	// "" when the project has nothing new. It is delivered the same way, only
	// when it differs from the block of the previous turn. nil keeps today's
	// behaviour.
	ProjectUpdate func() string

	// RoutedBuiltins replaces the built-in read/bash/edit/write with tools of
	// the same names and schemas that run elsewhere (exec.RoutedCodingTools) or
	// under a guard of their own. Background workers and subagents get the same
	// tools, so no child of the session touches this machine's disk behind the
	// router's back. Empty keeps the built-in tools.
	RoutedBuiltins []piagent.Tool
	// DevicesDigest returns the [devices] block: which device the session's
	// tools run on and whether it is connected. It is delivered on the
	// transcript side, only when it differs from the previous turn's.
	DevicesDigest func() string
	// DeviceReport returns the [device_report] block of late tool outcomes, and
	// forgets it: the block is delivered once.
	DeviceReport func() string
	// CacheKey optionally names the prompt prefix this session shares with
	// others. Providers that route by session ID receive it as such.
	CacheKey string

	// EnableHashlineEdit registers pi-go ext/hashline: hashline_read tags
	// every line LINE#HASH:TEXT and hashline_edit edits by those anchors,
	// next to the built-in read and edit. Off by default. The tools read and
	// write this machine's disk, so they are left out when RoutedBuiltins
	// routes the session's file tools elsewhere.
	EnableHashlineEdit bool

	// ACP configures the live Antigravity ACP driver (custom `agy` binary/args,
	// active Google account profile directory, permission mode, native tool
	// approval callback, and live model discovery).
	ACP ACPRuntimeConfig
}

// ACPRuntimeConfig configures the Antigravity ACP driver owned by Backend.
type ACPRuntimeConfig struct {
	Command            string
	Args               []string
	ProfileDir         string
	Mode               string
	NativeTools        bool
	DiscoveredModels   []ai.Model
	PermissionHandler  func(ctx context.Context, req acp.PermissionRequest) (string, error)
	OnModelsDiscovered func(models []ai.Model)
}

type statsCache struct {
	mu     sync.Mutex
	dirty  bool
	gen    uint64
	cached agent.SessionUsage
}

func (c *statsCache) invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.gen++
	c.dirty = true
	c.mu.Unlock()
}

// Backend implements agent.Backend using pi-go/pkg/sdk completely in-process.
type Backend struct {
	cfg             Config
	inner           *sdk.Backend
	bgCtrl          *bgworker.Controller
	subagentCtrl    *subagent.Controller
	bgProcMgr       *bgproc.Manager
	bgEnv           map[string]string
	subEnv          map[string]string
	hooks           *hookManager
	tokenEcon       *tokenEconState
	armor           *streamArmor
	prefixMutations *atomic.Int64
	compacting      atomic.Bool
	started         atomic.Bool
	stats           *statsCache
	events          chan agent.Event

	mu                sync.Mutex
	reg               *ai.Registry
	acpDriver         *acp.Driver
	acpCfg            ACPRuntimeConfig
	pendingModel      string
	pendingThinking   string
	unsubRT           func()
	closed            bool
	done              chan struct{}
	managedCustomProv map[string]bool

	// copilotSyncMark names the registry and sign-in whose GitHub Copilot models were last
	// synced; copilotSyncAfter delays the retry of a failed sync. Both are guarded by mu.
	copilotSyncMark  string
	copilotSyncAfter time.Time

	// compactMu guards compactRun. It is separate from mu so Abort never waits
	// on unrelated backend bookkeeping while a compaction is in flight.
	compactMu       sync.Mutex
	compactRun      *compactHandle
	precompact      preCompactionState
	interruptedMu   sync.Mutex
	interruptedTurn agent.InterruptedTurn
}

// compactHandle is one in-flight Compact call. The pointer identity lets
// Compact clear only its own registration (func values are not comparable).
type compactHandle struct {
	cancel context.CancelFunc
}

// New constructs a Backend. Call Start before sending prompts.
func New(cfg Config) *Backend {
	oauth.RegisterRefreshers()
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	cfg.Provider, cfg.Model = resolveInitialProviderModel(cfg)
	var extra []pimcp.ServerEntry
	if cfg.LiteServer != nil {
		extra = append(extra, pimcp.ServerEntry{
			Name: "lite",
			Config: pimcp.ServerConfig{
				InMemoryServer: cfg.LiteServer,
				Exposure:       piagent.ExposureDirect,
				Timeout:        900, // 15m covers 2FA/SSO human take-over waits; confirm cards self-bound at 120s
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
				Exposure:       piagent.ExposureDirect,
				Timeout:        900, // 15m covers interactive request_takeover waits (2FA/CAPTCHA/login)
				Description:    "L2 self-built App & PC Board Studio tools (templates, validate, create)",
			},
			Source: "in-memory",
		})
	}
	extra = append(extra, cfg.ExtraMCPEntries...)

	envCopy := make(map[string]string, len(cfg.Env)+3)
	for k, v := range cfg.Env {
		envCopy[k] = v
	}
	applyACPEnv(envCopy, cfg.ACP)

	var inlineExts []extensions.InlineExtension
	var bgCtrl *bgworker.Controller
	var subagentCtrl *subagent.Controller
	var bgEnv map[string]string
	var subEnv map[string]string
	var subArtifactDir string

	// Managed background OS process supervision (pi-go ext/bgproc):
	// replaces `nohup ... & disown` inside synchronous bash with isolated
	// process groups, bounded rolling logs, and clean SIGTERM->SIGKILL teardown.
	bgProcEnv := make(map[string]string, len(envCopy))
	for k, v := range envCopy {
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
		bgEnv = make(map[string]string, len(envCopy)+1)
		for k, v := range envCopy {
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
		enableBuiltin := len(cfg.RoutedBuiltins) == 0
		enableMCP := false
		maxConc := cfg.MaxBGConcurrency
		if maxConc <= 0 {
			maxConc = 3
		}
		var workerExts []extensions.InlineExtension
		childBeforeTool := cfg.BeforeChildToolCall
		if childBeforeTool == nil {
			childBeforeTool = cfg.BeforeToolCall
		}
		if childBeforeTool != nil {
			beforeTool := childBeforeTool
			workerExts = append(workerExts, extensions.NewExtension("bgworker-tool-guard", func(api extensions.API) error {
				api.OnToolCall(func(_ extensions.Context, ev extensions.ToolCallEvent) (*extensions.ToolCallResult, error) {
					if block, reason := beforeTool(ev.ToolName, ev.Input); block {
						return &extensions.ToolCallResult{Block: true, Reason: reason}, nil
					}
					return nil, nil
				})
				return nil
			}))
		}
		bgExt, ctrl := bgworker.NewWithController(bgworker.Options{
			MaxConcurrency:     maxConc,
			DefaultTimeout:     10 * time.Minute,
			ArtifactDir:        cfg.BGArtifactDir,
			Env:                bgEnv,
			EnableBuiltinTools: &enableBuiltin, // enable read/bash/edit/write alongside MCP tools
			NoMCP:              &enableMCP,
			ExtraMCPEntries:    workerMCP,
			CustomTools:        cfg.RoutedBuiltins,
			WorkerExtensions:   workerExts,
			StreamFn:           cfg.StreamFn,
		})
		inlineExts = append(inlineExts, bgExt)
		bgCtrl = ctrl
	}

	// Built-in multi-specialist subagent tool (pi-go ext/subagent):
	// coexists cleanly with ext/bgworker (which continues to own Personal Agent
	// Background Task cards). Supports both context:"fresh" (clean isolated child)
	// and context:"fork" (ephemeral child mirroring parent KV-Cache prefix, never
	// mutating or forking the parent's pi-go session tree).
	if !cfg.DisableSubagents {
		subEnv = make(map[string]string, len(envCopy)+1)
		for k, v := range envCopy {
			subEnv[k] = v
		}
		if cfg.AgentDir != "" {
			subEnv["PI_CODING_AGENT_DIR"] = cfg.AgentDir
		}
		subArtifactDir = strings.TrimSpace(cfg.SubagentArtifactDir)
		if subArtifactDir == "" {
			switch {
			case cfg.SessionDir != "":
				subArtifactDir = filepath.Join(cfg.SessionDir, "subagent_artifacts")
			case cfg.AgentDir != "":
				subArtifactDir = filepath.Join(cfg.AgentDir, "subagent_artifacts")
			}
		}
		maxSubConc := cfg.MaxSubagentConcurrency
		if maxSubConc <= 0 {
			maxSubConc = 4
		}
		var childExts []extensions.InlineExtension
		childBeforeTool := cfg.BeforeChildToolCall
		if childBeforeTool == nil {
			childBeforeTool = cfg.BeforeToolCall
		}
		if childBeforeTool != nil {
			beforeTool := childBeforeTool
			childExts = append(childExts, extensions.NewExtension("subagent-tool-guard", func(api extensions.API) error {
				api.OnToolCall(func(_ extensions.Context, ev extensions.ToolCallEvent) (*extensions.ToolCallResult, error) {
					if block, reason := beforeTool(ev.ToolName, ev.Input); block {
						return &extensions.ToolCallResult{Block: true, Reason: reason}, nil
					}
					return nil, nil
				})
				return nil
			}))
		}
		subExt, sCtrl := subagent.NewWithController(subagent.Options{
			MaxConcurrency:  maxSubConc,
			AgentScope:      subagent.ScopeBoth,
			AgentDir:        cfg.AgentDir,
			DefaultContext:  subagent.ContextFresh,
			ArtifactDir:     subArtifactDir,
			Env:             subEnv,
			CustomTools:     cfg.RoutedBuiltins,
			ChildExtensions: childExts,
			StreamFn:        cfg.StreamFn,
		})
		inlineExts = append(inlineExts, subExt)
		subagentCtrl = sCtrl
	}
	// KV-Cache Prefix Freeze Guard (zero pi-go changes required):
	// 1. Intercepts volatile bgworker "background_tasks" section BEFORE
	//    pi-go folds it into messages[0] (which would bust the entire DeepSeek
	//    prefix KV-Cache mid-session!), redirecting it to an append-only
	//    CustomMessage right before the user prompt whenever it changes.
	// 2. Computes a deterministic SHA-256 hash of the effective system prompt
	//    prefix AND active tool declarations on every turn within a session and
	//    counts any unexpected mid-session prefix/tool mutation (PrefixMutations()).
	prefixMutations := &atomic.Int64{}
	stats := &statsCache{dirty: true}
	{
		var pfMu sync.Mutex
		lastBGDigest := ""
		lastPrefixHash := ""
		lastProjectUpdate := ""
		lastDevices := ""
		firstTurnMessages := cfg.FirstTurnMessages
		projectUpdate := cfg.ProjectUpdate
		inlineExts = append(inlineExts, extensions.NewExtension("kv-cache-prefix-freeze", func(api extensions.API) error {
			api.OnSessionSwitch(func(_ extensions.Context, _ extensions.SessionSwitchEvent) error {
				pfMu.Lock()
				lastBGDigest = ""
				lastPrefixHash = ""
				lastProjectUpdate = ""
				lastDevices = ""
				pfMu.Unlock()
				stats.invalidate()
				return nil
			})
			api.OnBeforeAgentStart(func(ctx extensions.Context, ev extensions.BeforeAgentStartEvent) (*extensions.BeforeAgentStartResult, error) {
				// tail collects this turn's transcript-side messages. Only one
				// custom message can be returned, so they are concatenated in a
				// fixed order: member profile, project update, devices, device
				// report, background tasks.
				var tail []string
				tailType := ""
				if firstTurnMessages != nil {
					if profile := strings.TrimSpace(firstTurnMessages()); profile != "" && !sessionContextHasText(ctx, profile) {
						tail = append(tail, profile)
						tailType = "member_profile"
					}
				}
				if projectUpdate != nil {
					upd := strings.TrimSpace(projectUpdate())
					pfMu.Lock()
					updChanged := upd != lastProjectUpdate
					lastProjectUpdate = upd
					pfMu.Unlock()
					// After a restart the last block is unknown: the transcript says
					// whether this exact block was already delivered.
					if updChanged && upd != "" && !sessionContextHasText(ctx, upd) {
						tail = append(tail, upd)
						if tailType == "" {
							tailType = "project_update"
						}
					}
				}
				if cfg.DevicesDigest != nil {
					// Presence can return to an earlier state, so only the previous
					// block counts, not whether the transcript has the same text.
					dev := strings.TrimSpace(cfg.DevicesDigest())
					pfMu.Lock()
					devChanged := dev != lastDevices
					lastDevices = dev
					pfMu.Unlock()
					if devChanged && dev != "" {
						tail = append(tail, dev)
						if tailType == "" {
							tailType = "devices"
						}
					}
				}
				if cfg.DeviceReport != nil {
					if rep := strings.TrimSpace(cfg.DeviceReport()); rep != "" {
						tail = append(tail, rep)
						if tailType == "" {
							tailType = "device_report"
						}
					}
				}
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
							tail = append(tail, "[background_tasks]\n"+bgSec+"\n[/background_tasks]")
							if tailType == "" {
								tailType = "bg_tasks_digest"
							}
						}
					}
				}
				// Collect active tool names & definitions so any mid-session tool
				// schema addition/removal is detected by PrefixMutations().
				activeNames := api.GetActiveTools()
				var activeTools []extensions.ToolInfo
				if len(activeNames) > 0 {
					activeSet := make(map[string]bool, len(activeNames))
					for _, name := range activeNames {
						activeSet[name] = true
					}
					for _, ti := range api.GetAllTools() {
						if activeSet[ti.Name] {
							activeTools = append(activeTools, ti)
						}
					}
				}
				// Verify byte-level immutability of effective system prompt + tools prefix.
				h := hashSystemPromptDraft(ev.SystemPrompt, ev.SystemPromptOptions, activeTools)
				pfMu.Lock()
				if lastPrefixHash != "" && h != lastPrefixHash {
					prefixMutations.Add(1)
					cfg.Logf("pigo: KV-Cache warning: mid-session system prompt/tools prefix mutated (%s -> %s)", lastPrefixHash[:8], h[:8])
				}
				lastPrefixHash = h
				pfMu.Unlock()
				if len(tail) > 0 {
					return &extensions.BeforeAgentStartResult{Message: &extensions.CustomMessage{
						CustomType: tailType,
						Content:    strings.Join(tail, "\n\n"),
						Display:    false,
					}}, nil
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
	hooks := newHookManager(cfg.AgentDir, cfg.Env, cfg.Logf)
	inlineExts = append(inlineExts, hooks.Extension())

	// Context guard (pi-go ext/contextguard): between turns it clears old
	// tool outputs and offloads the oldest 8 of 16 inline images to disk,
	// leaving notes that name the saved files, and after a compaction it
	// prepends the deterministic 8-field "## Active work" header to the
	// summary. Every change is an append-only context_edit session entry
	// (AppendContextEdit) made in batches, so the prompt prefix stays
	// byte-identical between batches (KV-cache safe). It is registered before
	// the token-economy extension so that its context hook sees the messages
	// as the session recorded them.
	{
		guardOpts := contextguard.Options{
			OnReport: func(r contextguard.Report) {
				if r.ClearedToolResults > 0 || r.OffloadedImages > 0 {
					stats.invalidate()
				}
				if len(r.Errors) > 0 {
					cfg.Logf("pigo: contextguard: %s", strings.Join(r.Errors, "; "))
				}
			},
		}
		if cfg.AgentDir != "" {
			// Else the guard archives next to the session file.
			guardOpts.ArchiveDir = filepath.Join(cfg.AgentDir, "compaction_archives")
		}
		inlineExts = append(inlineExts, contextguard.New(guardOpts))
	}

	// Hash-anchored file edits (pi-go ext/hashline), opt-in.
	if cfg.EnableHashlineEdit {
		if len(cfg.RoutedBuiltins) == 0 {
			inlineExts = append(inlineExts, hashline.New(hashline.Options{}))
		} else {
			cfg.Logf("pigo: EnableHashlineEdit ignored: the session's file tools are routed, and hashline edits the local disk")
		}
	}

	b := &Backend{
		cfg:             cfg,
		acpCfg:          cfg.ACP,
		bgCtrl:          bgCtrl,
		subagentCtrl:    subagentCtrl,
		bgProcMgr:       bgProcMgr,
		bgEnv:           bgEnv,
		subEnv:          subEnv,
		hooks:           hooks,
		tokenEcon:       newTokenEconState(cfg),
		armor:           newStreamArmor(cfg.StreamStallTimeout),
		prefixMutations: prefixMutations,
		stats:           stats,
		events:          make(chan agent.Event, 1024),
		done:            make(chan struct{}),
	}
	b.cfg.Env = envCopy

	effectiveReg := cfg.Registry
	if effectiveReg == nil {
		effectiveReg = runtime.DefaultRegistry()
		b.acpDriver = acp.Register(effectiveReg, toACPDriverConfig(cfg.ACP, cfg.Cwd))
		foldDiscoveredACPModelsIntoRegistry(effectiveReg, cfg.ACP.DiscoveredModels)
	}
	b.reg = effectiveReg

	inlineExts = append(inlineExts, b.armor.Extension())
	{
		onCompact := cfg.OnCompact
		inlineExts = append(inlineExts, extensions.NewExtension("token-economy", func(api extensions.API) error {
			api.OnToolResult(func(_ extensions.Context, ev extensions.ToolResultEvent) (*extensions.ToolResultPatch, error) {
				return b.handleBashStdoutCompress(ev)
			})
			api.OnContext(func(ctx extensions.Context, ev extensions.ContextEvent) ([]ai.Message, error) {
				return b.applyImageOffloadToContext(ctx, ev)
			})
			api.OnSessionBeforeCompact(func(ctx extensions.Context, ev extensions.SessionBeforeCompactEvent) (*extensions.SessionBeforeCompactResult, error) {
				var sm *session.Manager
				if ctx != nil {
					sm = ctx.SessionManager()
				}
				b.writeCompactionArchive(sm)
				if pre := b.takePreparedCompaction(sm, ev.CustomInstructions); pre != nil {
					return &extensions.SessionBeforeCompactResult{Compaction: pre}, nil
				}
				return nil, nil
			})
			api.OnSessionCompact(func(ctx extensions.Context, ev extensions.SessionCompactEvent) error {
				stats.invalidate()
				var sm *session.Manager
				if ctx != nil {
					sm = ctx.SessionManager()
				}
				finalSummary := b.verifyAndPatchCompactionSummary(sm, ev.CompactionEntry)
				if onCompact != nil {
					label := ""
					if sm != nil {
						label = sm.SessionName()
					}
					onCompact(label, finalSummary)
				}
				return nil
			})
			return nil
		}))
	}

	beforeStart := func() error {
		for _, d := range []string{cfg.AgentDir, cfg.Cwd, cfg.SessionDir, cfg.BGArtifactDir, subArtifactDir, bgProcLogDir} {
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

	b.inner = sdk.New(sdk.Config{
		AgentDir:           cfg.AgentDir,
		Cwd:                cfg.Cwd,
		SessionDir:         cfg.SessionDir,
		NoSession:          cfg.NoSession,
		Provider:           cfg.Provider,
		Model:              cfg.Model,
		Thinking:           cfg.Thinking,
		SystemPrompt:       cfg.SystemPrompt,
		// The built-in read/bash/edit/write alongside MCP tools, or the same
		// four, routed.
		BuiltinTools:       len(cfg.RoutedBuiltins) == 0,
		CustomTools:        cfg.RoutedBuiltins,
		NoContextFiles:     true, // never read host AGENTS.md/CLAUDE.md
		NoSkills:           true, // Agent Lite uses its own progressive skill_read catalog
		NoPromptTemplates:  true,
		Extensions:         inlineExts,
		Env:                envCopy,
		ExtraMCPEntries:    extra,
		AutoEnableCodemode: cfg.AutoEnableCodemode,
		StreamFn:           b.wrapStreamFn(cfg.StreamFn),
		Registry:           effectiveReg,
		BeforeStart:        beforeStart,
		TrimToolPrefix:     "mcp__lite__",
		// A message the user sends mid-turn is acted on at once: the tool
		// calls of the turn that have not started yet are skipped.
		SkipRemainingToolsOnSteer: true,
		MaxTurns:                  cfg.MaxTurns,
		Logf:                      cfg.Logf,
	})
	go b.pumpEvents()
	return b
}

// PrefixMutations returns the number of unexpected mid-session system-prompt
// or active-tool prefix mutations detected across turns (healthy steady state is 0).
func (b *Backend) PrefixMutations() int {
	if b.prefixMutations == nil {
		return 0
	}
	return int(b.prefixMutations.Load())
}

func (b *Backend) invalidateStats() {
	b.stats.invalidate()
}

func (b *Backend) emitEvent(ev agent.Event) {
	select {
	case b.events <- ev:
	case <-b.done:
	default:
		b.cfg.Logf("pigo: event channel full, dropping %s", ev.Kind)
	}
}

func (b *Backend) attachRuntimeSubscriptions() {
	rt := b.inner.Runtime()
	b.mu.Lock()
	oldUnsub := b.unsubRT
	b.unsubRT = nil
	if b.closed || rt == nil {
		b.mu.Unlock()
		if oldUnsub != nil {
			oldUnsub()
		}
		return
	}
	unsub := rt.Subscribe(func(sev runtime.SessionEvent) {
		switch runtime.SessionEventType(sev.Type) {
		case runtime.EventCompactionStart:
			b.compacting.Store(true)
			b.emitEvent(agent.Event{
				Kind: agent.CompactionStart,
				Text: sev.Reason,
			})
		case runtime.EventCompactionEnd:
			b.compacting.Store(false)
			b.invalidateStats()
			ev := agent.Event{
				Kind:    agent.CompactionEnd,
				Text:    sev.ErrorMessage,
				IsError: sev.ErrorMessage != "",
				Aborted: sev.Aborted,
			}
			if sev.CompactionResult != nil {
				ev.TokensBefore = sev.CompactionResult.TokensBefore
				ev.TokensAfter = sev.CompactionResult.EstimatedTokensAfter
				if ev.Text == "" {
					ev.Text = sev.CompactionResult.Summary
					if sm := rt.SessionManager(); sm != nil {
						for _, ce := range sm.BuildContextEntries() {
							if ce.Type == session.EntryTypeCompaction && ce.Summary != "" {
								ev.Text = ce.Summary
								break
							}
						}
						if ev.Text != sev.CompactionResult.Summary {
							// The gap-backstop footer (archive path, preserved
							// anchors) grew the persisted summary after pi-go's
							// estimate; report what the next turn really sends.
							ev.TokensAfter = compaction.EstimateProjectedContextTokens(sm.BuildProjection(), sm.GetBranch("")).Tokens
						}
					}
				}
			}
			b.emitEvent(ev)
		}
	})
	b.unsubRT = unsub
	b.mu.Unlock()
	if oldUnsub != nil {
		oldUnsub()
	}
}

// sessionContextHasText reports whether the session's current (compaction-aware)
// context already carries text in one of its messages.
func sessionContextHasText(ctx extensions.Context, text string) bool {
	if ctx == nil || text == "" {
		return false
	}
	sm := ctx.SessionManager()
	if sm == nil {
		return false
	}
	for _, m := range sm.BuildContext().Messages {
		if strings.Contains(m.TextContent(), text) {
			return true
		}
	}
	return false
}

func hashSystemPromptDraft(base string, draft *extensions.SystemPromptDraft, activeTools []extensions.ToolInfo) string {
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
		if len(draft.SelectedTools) > 0 {
			sel := append([]string(nil), draft.SelectedTools...)
			sort.Strings(sel)
			_, _ = h.Write([]byte("\x00sel:"))
			for _, name := range sel {
				_, _ = h.Write([]byte(name))
				_, _ = h.Write([]byte{0})
			}
		}
		if len(draft.HiddenTools) > 0 {
			hid := append([]string(nil), draft.HiddenTools...)
			sort.Strings(hid)
			_, _ = h.Write([]byte("\x00hid:"))
			for _, name := range hid {
				_, _ = h.Write([]byte(name))
				_, _ = h.Write([]byte{0})
			}
		}
		if len(draft.ToolSnippets) > 0 {
			keys := make([]string, 0, len(draft.ToolSnippets))
			for k := range draft.ToolSnippets {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			_, _ = h.Write([]byte("\x00snip:"))
			for _, k := range keys {
				_, _ = h.Write([]byte(k))
				_, _ = h.Write([]byte{'='})
				_, _ = h.Write([]byte(draft.ToolSnippets[k]))
				_, _ = h.Write([]byte{0})
			}
		}
		if len(draft.ToolGuidelines) > 0 {
			keys := make([]string, 0, len(draft.ToolGuidelines))
			for k := range draft.ToolGuidelines {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			_, _ = h.Write([]byte("\x00guide:"))
			for _, k := range keys {
				_, _ = h.Write([]byte(k))
				_, _ = h.Write([]byte{'='})
				for _, g := range draft.ToolGuidelines[k] {
					_, _ = h.Write([]byte(g))
					_, _ = h.Write([]byte{0})
				}
			}
		}
		if len(draft.PromptGuidelines) > 0 {
			_, _ = h.Write([]byte("\x00pguide:"))
			for _, g := range draft.PromptGuidelines {
				_, _ = h.Write([]byte(g))
				_, _ = h.Write([]byte{0})
			}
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
	if len(activeTools) > 0 {
		tools := append([]extensions.ToolInfo(nil), activeTools...)
		sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
		_, _ = h.Write([]byte("\x00tools:"))
		for _, t := range tools {
			_, _ = h.Write([]byte(t.Name))
			_, _ = h.Write([]byte{'\x1f'})
			_, _ = h.Write([]byte(t.Description))
			_, _ = h.Write([]byte{'\x1f'})
			_, _ = h.Write([]byte(t.Exposure))
			_, _ = h.Write([]byte{'\x1f'})
			if len(t.Parameters) > 0 {
				if raw, err := json.Marshal(t.Parameters); err == nil {
					_, _ = h.Write(raw)
				}
			}
			_, _ = h.Write([]byte{'\x1f'})
			if len(t.OutputSchema) > 0 {
				if raw, err := json.Marshal(t.OutputSchema); err == nil {
					_, _ = h.Write(raw)
				}
			}
			_, _ = h.Write([]byte{0})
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
		case ev, ok := <-src:
			if !ok {
				return
			}
			mapped := mapEvent(ev)
			if mapped.Kind == agent.TextDelta {
				mapped.Text = ScrubDSMLTags(mapped.Text)
				if mapped.Text == "" {
					continue
				}
			}
			if mapped.Kind == agent.TurnDone {
				if errMsg := b.armor.takePendingError(); errMsg != "" {
					b.emitEvent(agent.Event{Kind: agent.Error, Text: errMsg})
				}
				b.invalidateStats()
				mapped.EntryID = b.CurrentLeafEntryID()
				b.maybeAutoPreCompact()
			}
			b.emitEvent(mapped)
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
		Details: ev.Details,
		IsError: ev.IsError,
		Aborted: ev.Aborted,
		Status:  mapStatus(ev.Status),
	}
}

// Start initializes the in-process SessionRuntime and connects MCP servers.
func (b *Backend) Start() error {
	b.started.Store(true)
	if err := b.inner.Start(context.Background()); err != nil {
		b.started.Store(false)
		return err
	}
	b.attachRuntimeSubscriptions()
	b.syncOnlineRuntime()
	b.inspectAndRepairSessionTail()
	b.invalidateStats()
	return nil
}

func (b *Backend) syncOnlineRuntime() {
	b.mu.Lock()
	discovered := append([]ai.Model(nil), b.acpCfg.DiscoveredModels...)
	pm, pt := b.pendingModel, b.pendingThinking
	b.pendingModel, b.pendingThinking = "", ""
	b.mu.Unlock()

	if rt := b.inner.Runtime(); rt != nil && rt.Registry() != nil {
		foldDiscoveredACPModelsIntoRegistry(rt.Registry(), discovered)
	}
	_ = b.ReloadAuth()
	if pm != "" || pt != "" {
		_ = b.SetModel(pm, pt)
	}
}

// Prompt sends a user message (or queues a follow-up while busy).
func (b *Backend) Prompt(text string) error {
	b.clearInterruptedTurn()
	return b.inner.Prompt(text)
}

// Abort cancels the active run.
// Abort also cancels an in-flight Compact so a user stop never leaves a
// summarization request running in the background.
func (b *Backend) Abort() error {
	b.cancelCompaction()
	return b.inner.Abort()
}

// cancelCompaction cancels the in-flight Compact call, if any.
func (b *Backend) cancelCompaction() {
	b.compactMu.Lock()
	run := b.compactRun
	b.compactRun = nil
	b.compactMu.Unlock()
	if run != nil {
		run.cancel()
	}
}

// NewSession starts a fresh conversation.
func (b *Backend) NewSession() error {
	b.cancelPreCompact()
	b.clearInterruptedTurn()
	err := b.inner.NewSession()
	if err == nil {
		b.invalidateStats()
	}
	return err
}

// CurrentModelThinking reports the live runtime's currently applied (model, thinking).
func (b *Backend) CurrentModelThinking() (model, thinking string) {
	_, m, t := b.CurrentProviderModelThinking()
	return m, t
}

// CurrentProviderModelThinking reports the live runtime's currently applied
// (provider, model, thinking).
func (b *Backend) CurrentProviderModelThinking() (provider, model, thinking string) {
	rt := b.inner.Runtime()
	if rt == nil || rt.Agent() == nil {
		return "", "", ""
	}
	m := rt.Agent().Model()
	return m.Provider, m.ID, string(rt.Agent().ThinkingLevel())
}

// ReloadAuth refreshes <AgentDir>/auth.json (OpenAI OAuth / API keys) and
// <AgentDir>/models.json (Custom API providers) into the live registry without
// restarting the active session.
func (b *Backend) ReloadAuth() error {
	rt := b.inner.Runtime()
	if rt == nil {
		return nil
	}
	agentDir := strings.TrimSpace(b.cfg.AgentDir)
	if agentDir == "" {
		return nil
	}
	reg := rt.Registry()
	if reg == nil {
		return nil
	}
	oauth.RegisterRefreshers()

	authPath := filepath.Join(agentDir, "auth.json")
	if store := reg.AuthStorage(); store != nil {
		if err := store.Reload(); err != nil {
			return err
		}
	} else {
		store, err := ai.LoadAuthStorage(authPath)
		if err != nil {
			return err
		}
		reg.SetAuthStorage(store)
	}

	// A registry this backend did not receive from its caller carries every pi-go built-in:
	// DeepSeek, OpenAI and Codex, Antigravity ACP, then Anthropic, Claude Subscription,
	// Gemini, OpenRouter, Azure, GitHub Copilot and the presets.
	if b.cfg.Registry == nil {
		registerMissingBuiltins(reg)
	}

	modelsPath := filepath.Join(agentDir, "models.json")
	currentCustom := readModelsJSONProviderIDs(modelsPath)
	b.mu.Lock()
	for prev := range b.managedCustomProv {
		if !currentCustom[prev] && !isBuiltinProviderID(prev) {
			reg.UnregisterProvider(prev)
		}
	}
	b.managedCustomProv = currentCustom
	b.mu.Unlock()

	if err := reg.LoadModelsJSON(modelsPath); err != nil {
		return err
	}
	b.syncCopilotModels(reg, modelsPath)
	return nil
}

// registerMissingBuiltins installs the built-in drivers and providers reg lacks, in the
// order of pi-go's default registry. pi-go's runtime registers them itself when it builds
// the registry, so this only acts on one that predates a provider family.
func registerMissingBuiltins(reg *ai.Registry) {
	if _, ok := reg.Provider(ai.ProviderDeepSeek); !ok {
		builtins.RegisterCore(reg)
	}
	if _, ok := reg.Provider(acp.ProviderID); !ok {
		acp.Register(reg)
	}
	if _, ok := reg.Provider(ai.ProviderOpenRouter); !ok {
		builtins.RegisterExtended(reg)
	}
}

// builtinProviderIDs lists the providers pi-go ships, which models.json may override but
// never owns.
var builtinProviderIDs = sync.OnceValue(func() map[string]bool {
	reg := ai.NewRegistry()
	builtins.Register(reg)
	ids := map[string]bool{acp.ProviderID: true}
	for _, m := range reg.AllModels() {
		ids[m.Provider] = true
	}
	return ids
})

// copilotSyncRetry is how long a failed model sync waits before the next attempt.
const copilotSyncRetry = 2 * time.Minute

// syncCopilotModels replaces the registry's stock GitHub Copilot models with the ones the
// signed-in account may use. It runs once per registry and sign-in, in the background, and
// reapplies models.json afterwards because the sync re-registers the provider.
func (b *Backend) syncCopilotModels(reg *ai.Registry, modelsPath string) {
	store := reg.AuthStorage()
	if store == nil {
		return
	}
	cred, ok := store.ReadType(copilot.ProviderID, ai.CredentialOAuth)
	if !ok {
		return
	}
	sum := sha256.Sum256([]byte(cred.Refresh + "\x00" + cred.AccountID))
	mark := fmt.Sprintf("%p:%s", reg, hex.EncodeToString(sum[:8]))

	b.mu.Lock()
	if b.copilotSyncMark == mark || time.Now().Before(b.copilotSyncAfter) {
		b.mu.Unlock()
		return
	}
	b.copilotSyncMark = mark
	b.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := copilot.RefreshModels(ctx, reg); err != nil {
			b.mu.Lock()
			if b.copilotSyncMark == mark {
				b.copilotSyncMark = ""
				b.copilotSyncAfter = time.Now().Add(copilotSyncRetry)
			}
			b.mu.Unlock()
			b.cfg.Logf("pigo: GitHub Copilot model sync: %v", err)
			return
		}
		if err := reg.LoadModelsJSON(modelsPath); err != nil {
			b.cfg.Logf("pigo: reloading models.json after the GitHub Copilot model sync: %v", err)
		}
	}()
}

// AvailableModels returns all models currently callable with configured auth
// (including OpenAI OAuth, Antigravity ACP, DeepSeek, and Custom API providers).
func (b *Backend) AvailableModels() []ai.Model {
	_ = b.ReloadAuth()
	rt := b.inner.Runtime()
	if rt == nil {
		return nil
	}
	return rt.GetAvailableModels()
}

// SetModel switches model and/or thinking level across DeepSeek, OpenAI OAuth
// (openai / openai-codex), Antigravity ACP, and Custom API providers, skipping
// true no-op updates so session switches never write duplicate model_change
// entries into the session JSONL.
func (b *Backend) SetModel(model, thinking string) error {
	_ = b.ReloadAuth()

	rawModel := strings.TrimSpace(model)
	normThinking := strings.TrimSpace(thinking)
	if b.inner.Runtime() == nil {
		b.mu.Lock()
		if rawModel != "" {
			b.pendingModel = rawModel
		}
		if normThinking != "" {
			b.pendingThinking = normThinking
		}
		b.mu.Unlock()
		return nil
	}
	b.mu.Lock()
	b.pendingModel = ""
	b.pendingThinking = ""
	b.mu.Unlock()
	curProv, curM, curT := b.CurrentProviderModelThinking()

	targetSpec := rawModel
	reqProv := ""
	reqModel := rawModel
	if rt := b.inner.Runtime(); rt != nil && rawModel != "" {
		reg := rt.Registry()
		if slash := strings.IndexByte(rawModel, '/'); slash > 0 {
			candProv := rawModel[:slash]
			candMod := rawModel[slash+1:]
			if _, hasP := reg.Provider(candProv); hasP {
				reqProv = candProv
				reqModel = candMod
			}
		}
		if reqProv == "" {
			if curProv != "" && reg.HasConfiguredAuth(curProv, b.cfg.Env) {
				if m, ok := reg.ResolveModel(curProv, rawModel); ok {
					reqProv = m.Provider
					reqModel = m.ID
					targetSpec = m.Provider + "/" + m.ID
				}
			}
			if reqProv == "" {
				if matched, ok := findModelAcrossRegistry(reg, rawModel, b.cfg.Env); ok {
					reqProv = matched.Provider
					reqModel = matched.ID
					targetSpec = matched.Provider + "/" + matched.ID
				} else if m, ok := reg.ResolveModel(curProv, rawModel); ok {
					reqProv = m.Provider
					reqModel = m.ID
					targetSpec = m.Provider + "/" + m.ID
				}
			}
		}
	}

	if curM != "" || curT != "" {
		provSame := reqProv == "" || strings.EqualFold(curProv, reqProv)
		modelSame := reqModel == "" || strings.EqualFold(curM, reqModel)
		thinkSame := normThinking == "" || strings.EqualFold(curT, normThinking)
		if provSame && modelSame && thinkSame {
			return nil
		}
	}

	err := b.inner.SetModel(targetSpec, thinking)
	if err == nil {
		b.invalidateStats()
	}
	return err
}

func isBuiltinProviderID(id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	return ai.IsReservedProviderID(id) || builtinProviderIDs()[id]
}

func readModelsJSONProviderIDs(path string) map[string]bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var parsed struct {
		Providers map[string]json.RawMessage `json:"providers"`
	}
	if err := json.Unmarshal(ai.StripJSONComments(raw), &parsed); err != nil {
		return nil
	}
	out := make(map[string]bool, len(parsed.Providers))
	for id := range parsed.Providers {
		out[id] = true
	}
	return out
}

func resolveInitialProviderModel(cfg Config) (string, string) {
	prov := strings.TrimSpace(cfg.Provider)
	mod := strings.TrimSpace(cfg.Model)
	if mod == "" {
		return prov, mod
	}
	if slash := strings.IndexByte(mod, '/'); slash > 0 {
		candProv := strings.TrimSpace(mod[:slash])
		candMod := strings.TrimSpace(mod[slash+1:])
		if candProv != "" && candMod != "" {
			if isBuiltinProviderID(candProv) {
				return candProv, candMod
			}
			if cfg.Registry != nil {
				if _, ok := cfg.Registry.Provider(candProv); ok {
					return candProv, candMod
				}
			}
			if strings.TrimSpace(cfg.AgentDir) != "" {
				ids := readModelsJSONProviderIDs(filepath.Join(cfg.AgentDir, "models.json"))
				if ids[candProv] {
					return candProv, candMod
				}
			}
		}
	}
	return prov, mod
}

func findModelAcrossRegistry(reg *ai.Registry, modelID string, env map[string]string) (ai.Model, bool) {
	if reg == nil || strings.TrimSpace(modelID) == "" {
		return ai.Model{}, false
	}
	// Prefer providers that currently have configured auth (e.g. logged-in openai-codex or openai).
	avail := reg.AvailableModels(env)
	for _, m := range avail {
		if strings.EqualFold(m.ID, modelID) {
			return m, true
		}
	}
	for _, m := range reg.AllModels() {
		if strings.EqualFold(m.ID, modelID) {
			return m, true
		}
	}
	return ai.Model{}, false
}

// IsCompacting reports whether context compaction is currently running.
func (b *Backend) IsCompacting() bool {
	if b.compacting.Load() {
		return true
	}
	if rt := b.inner.Runtime(); rt != nil {
		return rt.GetState().IsCompacting
	}
	return false
}

// SetEnv updates an environment variable (e.g. DEEPSEEK_API_KEY) for both the
// active runtime, background workers, built-in subagents, and future restarts.
func (b *Backend) SetEnv(k, v string) {
	b.mu.Lock()
	if b.cfg.Env == nil {
		b.cfg.Env = make(map[string]string)
	}
	b.cfg.Env[k] = v
	if b.bgEnv != nil {
		b.bgEnv[k] = v
	}
	if b.subEnv != nil {
		b.subEnv[k] = v
	}
	b.mu.Unlock()
	b.hooks.SetEnv(k, v)
	b.inner.SetEnv(k, v)
}

// SetACPConfig hot-updates the live Antigravity ACP driver configuration
// (custom `agy` binary, CLI arguments, active Google profile directory,
// permission mode, and discovered model catalog) across the active runtime,
// background workers, and subagents without restarting the session.
func (b *Backend) SetACPConfig(next ACPRuntimeConfig) {
	b.mu.Lock()
	if next.PermissionHandler == nil {
		next.PermissionHandler = b.acpCfg.PermissionHandler
	}
	if next.OnModelsDiscovered == nil {
		next.OnModelsDiscovered = b.acpCfg.OnModelsDiscovered
	}
	b.acpCfg = next
	drv := b.acpDriver
	reg := b.reg
	cwd := b.cfg.Cwd
	b.mu.Unlock()

	if drv != nil {
		dcfg := toACPDriverConfig(next, cwd)
		drv.UpdateConfig(func(c *acp.DriverConfig) {
			c.BinaryPath = dcfg.BinaryPath
			c.Args = dcfg.Args
			c.ProfileDir = dcfg.ProfileDir
			c.Mode = dcfg.Mode
			c.NativeTools = dcfg.NativeTools
			if dcfg.PermissionHandler != nil {
				c.PermissionHandler = dcfg.PermissionHandler
			}
		})
	}
	b.SetEnv("PI_AGY_BINARY", strings.TrimSpace(next.Command))
	b.SetEnv("PI_ACP_PROFILE_DIR", strings.TrimSpace(next.ProfileDir))
	b.SetEnv("PI_ACP_MODE", strings.TrimSpace(next.Mode))

	if reg != nil {
		foldDiscoveredACPModelsIntoRegistry(reg, next.DiscoveredModels)
	}
	if rt := b.inner.Runtime(); rt != nil && rt.Registry() != nil && rt.Registry() != reg {
		foldDiscoveredACPModelsIntoRegistry(rt.Registry(), next.DiscoveredModels)
	}
}

func toACPDriverConfig(c ACPRuntimeConfig, cwd string) acp.DriverConfig {
	args := append([]string(nil), c.Args...)
	return acp.DriverConfig{
		BinaryPath:         strings.TrimSpace(c.Command),
		Args:               args,
		ProfileDir:         strings.TrimSpace(c.ProfileDir),
		Cwd:                strings.TrimSpace(cwd),
		Mode:               strings.TrimSpace(c.Mode),
		NativeTools:        c.NativeTools,
		PermissionHandler:  c.PermissionHandler,
		OnModelsDiscovered: c.OnModelsDiscovered,
	}
}

func applyACPEnv(dst map[string]string, c ACPRuntimeConfig) {
	if dst == nil {
		return
	}
	if v := strings.TrimSpace(c.Command); v != "" {
		dst["PI_AGY_BINARY"] = v
	}
	if v := strings.TrimSpace(c.ProfileDir); v != "" {
		dst["PI_ACP_PROFILE_DIR"] = v
	}
	if v := strings.TrimSpace(c.Mode); v != "" {
		dst["PI_ACP_MODE"] = v
	}
}

func foldDiscoveredACPModelsIntoRegistry(reg *ai.Registry, discovered []ai.Model) {
	if reg == nil || len(discovered) == 0 {
		return
	}
	p, ok := reg.Provider(acp.ProviderID)
	if !ok || p == nil {
		return
	}
	p.Models = acp.MergeDiscoveredModels(p.Models, discovered)
	reg.RegisterProvider(*p)
}

// ACPSelectPermissionOption is the hard transport backstop for external ACP
// `session/request_permission` responses. Because ACP only returns an option ID
// and cannot pass modified/redacted arguments back to the external agent, any
// non-empty editedArgs or input mutation ALWAYS forces rejection so the
// external agent can never execute the original unedited command.
func ACPSelectPermissionOption(options []acp.PermissionOption, allow bool, editedArgs map[string]string, inputMutated bool) string {
	if !allow || len(editedArgs) > 0 || inputMutated {
		return acp.SelectPermissionOption(options, false)
	}
	return acp.SelectPermissionOption(options, true)
}

// ACPFormatPermissionToolCall maps a native `agy acp` `session/request_permission`
// tool payload onto Agent Lite's canonical sandbox tool names and inputs so the
// exact same Human-in-the-Loop approval policy and UI card govern native ACP tools.
func ACPFormatPermissionToolCall(tc acp.PermissionToolCall) (toolName string, input map[string]any) {
	input = make(map[string]any, len(tc.Args)+2)
	for k, v := range tc.Args {
		input[k] = v
	}
	if len(input) == 0 {
		if m, ok := tc.RawInput.(map[string]any); ok {
			for k, v := range m {
				input[k] = v
			}
		}
	}
	rawName := strings.TrimSpace(tc.ToolName)
	if rawName == "" {
		rawName = strings.TrimSpace(tc.Name)
	}
	switch strings.ToLower(strings.TrimSpace(tc.Kind)) {
	case "read", "search", "think":
		if _, ok := input["path"]; !ok && strings.TrimSpace(tc.Title) != "" {
			input["path"] = strings.TrimSpace(tc.Title)
		}
		return "read", input
	case "execute":
		if _, ok := input["command"]; !ok {
			if cmd, ok := input["cmd"].(string); ok && cmd != "" {
				input["command"] = cmd
			} else if strings.TrimSpace(tc.Title) != "" {
				input["command"] = strings.TrimSpace(tc.Title)
			}
		}
		return "bash", input
	case "edit", "move":
		if _, ok := input["path"]; !ok {
			if fp, ok := input["file_path"].(string); ok && fp != "" {
				input["path"] = fp
			} else if strings.TrimSpace(tc.Title) != "" {
				input["path"] = strings.TrimSpace(tc.Title)
			}
		}
		return "edit", input
	case "delete":
		if _, ok := input["command"]; !ok {
			target, _ := input["path"].(string)
			if target == "" {
				target = strings.TrimSpace(tc.Title)
			}
			input["command"] = "rm " + target
		}
		return "bash", input
	default:
		if rawName != "" {
			return rawName, input
		}
		return "acp_native_tool", input
	}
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

// SubagentController returns the built-in ext/subagent controller (nil if disabled).
func (b *Backend) SubagentController() *subagent.Controller {
	return b.subagentCtrl
}

// SubagentProfiles implements agent.SubagentProvider, returning built-in and
// discovered ext/subagent specialist profiles (scout, reviewer, oracle, planner,
// worker, delegate + custom .md agents).
func (b *Backend) SubagentProfiles() []agent.SubagentProfileInfo {
	var profiles []subagent.AgentProfile
	if b.subagentCtrl != nil {
		profiles = b.subagentCtrl.Agents(b.Cwd(), subagent.ScopeBoth)
	} else {
		profiles = subagent.BuiltinAgents()
	}
	out := make([]agent.SubagentProfileInfo, 0, len(profiles))
	for _, p := range profiles {
		ctxMode := string(p.DefaultContext)
		if ctxMode == "" {
			ctxMode = string(subagent.ContextFresh)
		}
		ro := true
		if len(p.Tools) == 0 {
			ro = false
		} else {
			for _, tn := range p.Tools {
				switch strings.ToLower(strings.TrimSpace(tn)) {
				case "write", "edit", "bash":
					ro = false
				}
			}
		}
		out = append(out, agent.SubagentProfileInfo{
			Name:           p.Name,
			Aliases:        append([]string(nil), p.Aliases...),
			Description:    p.Description,
			Source:         p.Source,
			DefaultContext: ctxMode,
			Tools:          append([]string(nil), p.Tools...),
			ReadOnly:       ro,
		})
	}
	return out
}

// ActiveSubagentRuns implements agent.SubagentProvider, returning the number of
// currently running or queued built-in subagent runs.
func (b *Backend) ActiveSubagentRuns() int {
	if b.subagentCtrl == nil {
		return 0
	}
	n := 0
	for _, r := range b.subagentCtrl.ListRuns() {
		if r.Status == subagent.StatusRunning || r.Status == subagent.StatusQueued {
			n++
		}
	}
	return n
}

// SubagentCacheMetrics computes pi-go v1.9.1's 4-dimensional KV-Cache telemetry
// (LatestHitRate, CumulativeHitRate, WarmCumulativeHitRate, PrefixRetentionRate)
// over the active session branch.
func (b *Backend) SubagentCacheMetrics() subagent.CacheMetrics {
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return subagent.CacheMetrics{}
	}
	return subagent.ComputeCacheMetrics(rt.SessionManager().GetBranch(""))
}

// Events returns the ordered agent event channel.
func (b *Backend) Events() <-chan agent.Event { return b.events }

// Status reports the current lifecycle status.
func (b *Backend) Status() agent.Status {
	if !b.started.Load() && b.inner.Runtime() == nil {
		return agent.Offline
	}
	return mapStatus(b.inner.Status())
}

// Restart closes the current SessionRuntime and starts a fresh one.
func (b *Backend) Restart() error {
	b.cancelPreCompact()
	b.started.Store(true)
	if err := b.inner.Restart(); err != nil {
		b.started.Store(false)
		return err
	}
	b.compacting.Store(false)
	b.attachRuntimeSubscriptions()
	b.syncOnlineRuntime()
	b.inspectAndRepairSessionTail()
	b.invalidateStats()
	return nil
}

// Runtime returns the active pi-go SessionRuntime for inspection (e.g. MCP/Skill managers).
func (b *Backend) Runtime() *runtime.SessionRuntime { return b.inner.Runtime() }

// Cwd returns the working directory configured for this backend.
func (b *Backend) Cwd() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cfg.Cwd
}

func modelContextWindow(rt *runtime.SessionRuntime) int {
	if rt == nil || rt.Agent() == nil {
		return 0
	}
	m := rt.Agent().Model()
	if m.ContextWindow > 0 {
		return m.ContextWindow
	}
	low := strings.ToLower(strings.TrimSpace(m.ID))
	switch {
	case strings.HasPrefix(low, "deepseek-v4"):
		return 1_000_000
	case low == "deepseek-chat" || low == "deepseek-reasoner":
		return 128_000
	default:
		return 0
	}
}

// SessionStats reports aggregate token and prompt-cache usage for the active
// session, plus the true active context window size (ContextTokens) and real
// model ContextWindow. Results are cached with zero per-frame allocations and
// invalidated only on TurnDone, OnCompact, SwitchSession, NewSession,
// RewindSessionTo, SetModel, Start, and Restart.
func (b *Backend) SessionStats() agent.SessionUsage {
	if b == nil || b.stats == nil {
		return agent.SessionUsage{}
	}
	b.stats.mu.Lock()
	if !b.stats.dirty {
		u := b.stats.cached
		b.stats.mu.Unlock()
		return u
	}
	gen := b.stats.gen
	b.stats.mu.Unlock()

	u := b.computeSessionStats()

	b.stats.mu.Lock()
	if b.stats.gen == gen {
		b.stats.cached = u
		b.stats.dirty = false
	}
	b.stats.mu.Unlock()
	return u
}

func (b *Backend) computeSessionStats() agent.SessionUsage {
	rt := b.inner.Runtime()
	if rt == nil {
		return agent.SessionUsage{}
	}
	st := rt.GetSessionStats()
	ctxWindow := modelContextWindow(rt)
	ctxTokens := 0
	lastInput := 0
	lastCacheRead := 0
	lastColdStart := false
	if sm := rt.SessionManager(); sm != nil {
		proj := sm.BuildProjection()
		branch := sm.GetBranch("")
		ctxTokens = compaction.EstimateProjectedContextTokens(proj, branch).Tokens

		msgs := proj.Messages
		var lastTS, prevTS int64
		foundLast := false
		for i := len(msgs) - 1; i >= 0; i-- {
			m := msgs[i]
			if m.Role != ai.RoleAssistant || m.Usage == nil {
				continue
			}
			if m.StopReason == ai.StopAborted || m.StopReason == ai.StopError {
				continue
			}
			usageSum := m.Usage.Input + m.Usage.Output + m.Usage.CacheRead + m.Usage.CacheWrite
			if usageSum <= 0 && m.Usage.TotalTokens <= 0 {
				continue
			}
			if !foundLast {
				lastInput = m.Usage.Input + m.Usage.CacheWrite
				lastCacheRead = m.Usage.CacheRead
				lastTS = m.Timestamp
				foundLast = true
			} else {
				prevTS = m.Timestamp
				break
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
		ContextWindow: ctxWindow,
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
	b.cancelPreCompact()
	if err := rt.SwitchSession(context.Background(), sessionPath); err != nil {
		return nil, err
	}
	b.inspectAndRepairSessionTail()
	b.invalidateStats()
	return extractSessionMessages(rt), nil
}

// NewSessionFile starts a fresh JSONL session with an optional display name and
// returns its newly allocated session file path.
func (b *Backend) NewSessionFile(name string) (string, error) {
	rt := b.inner.Runtime()
	if rt == nil {
		return "", fmt.Errorf("agent runtime is not started")
	}
	b.cancelPreCompact()
	b.clearInterruptedTurn()
	if err := rt.NewSession(context.Background(), ""); err != nil {
		return "", err
	}
	if strings.TrimSpace(name) != "" {
		rt.SetSessionName(strings.TrimSpace(name))
	}
	b.invalidateStats()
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

// BranchEntryIDs includes entries outside the compacted context and the
// intermediate tool results folded into an assistant bubble.
func (b *Backend) BranchEntryIDs(leaf string) []string {
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return nil
	}
	branch := rt.SessionManager().GetBranch(leaf)
	ids := make([]string, 0, len(branch))
	for _, entry := range branch {
		ids = append(ids, entry.ID)
	}
	return ids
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
	run := &compactHandle{cancel: cancel}
	b.compactMu.Lock()
	prev := b.compactRun
	b.compactRun = run
	b.compactMu.Unlock()
	if prev != nil {
		// A newer Compact supersedes an older one still waiting on the model.
		prev.cancel()
	}
	defer func() {
		b.compactMu.Lock()
		if b.compactRun == run {
			b.compactRun = nil
		}
		b.compactMu.Unlock()
		cancel()
	}()
	_, err := rt.Compact(ctx, customInstructions)
	b.invalidateStats()
	return err
}

// CurrentLeafEntryID returns the active pi-go session's current leaf entry ID.
func (b *Backend) CurrentLeafEntryID() string {
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return ""
	}
	leaf := rt.SessionManager().LeafID()
	if leaf == nil {
		return ""
	}
	return *leaf
}

// ForkSessionAt creates a new persistent JSONL session file branching from
// targetEntryID (or the current leaf when targetEntryID == "") WITHOUT
// mutating the parent runtime's active session. The child JSONL preserves
// byte-identical prior message entries so KV-Cache prefix hits carry over.
func (b *Backend) ForkSessionAt(targetEntryID, name string) (string, error) {
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return "", fmt.Errorf("agent runtime is not started")
	}
	sm := rt.SessionManager()
	parentFile := sm.SessionFile()
	if parentFile == "" {
		return "", fmt.Errorf("cannot fork in-memory session without persistence")
	}

	leafID := strings.TrimSpace(targetEntryID)
	if leafID == "" {
		if cur := sm.LeafID(); cur != nil {
			leafID = *cur
		}
	} else {
		if _, ok := sm.GetEntry(leafID); !ok {
			return "", fmt.Errorf("session entry %q not found", leafID)
		}
	}

	trimmedName := strings.TrimSpace(name)

	// If the session has 0 entries or hasn't been flushed to disk yet, create a
	// clean persisted child JSONL file without mutating the parent SessionManager.
	_, statErr := os.Stat(parentFile)
	if leafID == "" || statErr != nil {
		var branch []session.Entry
		if leafID != "" {
			branch = sm.GetBranch(leafID)
		}
		return writeStandaloneBranchedSession(sm.Cwd(), sm.SessionDir(), parentFile, branch, trimmedName)
	}

	// Open an independent SessionManager clone on parentFile so CreateBranchedSession
	// writes the branched child file on disk without mutating the live parent sm.
	clone, err := session.Open(parentFile, sm.SessionDir(), sm.Cwd())
	if err != nil {
		return "", fmt.Errorf("open parent session for fork: %w", err)
	}
	if _, ok := clone.GetEntry(leafID); !ok {
		return writeStandaloneBranchedSession(sm.Cwd(), sm.SessionDir(), parentFile, sm.GetBranch(leafID), trimmedName)
	}
	childPath, err := clone.CreateBranchedSession(leafID)
	if err != nil {
		return "", fmt.Errorf("create branched session: %w", err)
	}
	if _, err := os.Stat(childPath); os.IsNotExist(err) {
		if err := writeSessionJSONLFile(childPath, clone.Header(), clone.Entries(), trimmedName); err != nil {
			return "", err
		}
		return childPath, nil
	}
	if trimmedName != "" {
		if _, err := clone.AppendSessionInfo(trimmedName); err != nil {
			return "", fmt.Errorf("append fork session name: %w", err)
		}
	}
	return childPath, nil
}

// ForkSessionFileAt creates a new persistent JSONL session file in sessionDir
// branching from targetEntryID (or the file's current leaf when targetEntryID == "")
// by opening parentFile directly from disk. This allows forking cold background
// or post-restart sessions whose dedicated runtime has not been spawned or bound
// yet, without mutating parentFile.
func ForkSessionFileAt(parentFile, sessionDir, cwd, targetEntryID, name string) (string, error) {
	parentFile = strings.TrimSpace(parentFile)
	if parentFile == "" {
		return "", fmt.Errorf("cannot fork in-memory session without persistence")
	}
	if fi, err := os.Stat(parentFile); err != nil || fi.IsDir() {
		return "", fmt.Errorf("parent session file %q not found", parentFile)
	}
	if strings.TrimSpace(sessionDir) == "" {
		sessionDir = filepath.Dir(parentFile)
	}
	if strings.TrimSpace(cwd) == "" {
		cwd, _ = os.Getwd()
	}

	clone, err := session.Open(parentFile, sessionDir, cwd)
	if err != nil {
		return "", fmt.Errorf("open parent session for fork: %w", err)
	}

	leafID := strings.TrimSpace(targetEntryID)
	if leafID == "" {
		if cur := clone.LeafID(); cur != nil {
			leafID = *cur
		}
	} else {
		if _, ok := clone.GetEntry(leafID); !ok {
			return "", fmt.Errorf("session entry %q not found", leafID)
		}
	}

	trimmedName := strings.TrimSpace(name)
	if leafID == "" {
		return writeStandaloneBranchedSession(cwd, sessionDir, parentFile, nil, trimmedName)
	}
	childPath, err := clone.CreateBranchedSession(leafID)
	if err != nil {
		return "", fmt.Errorf("create branched session: %w", err)
	}
	if _, err := os.Stat(childPath); os.IsNotExist(err) {
		if err := writeSessionJSONLFile(childPath, clone.Header(), clone.Entries(), trimmedName); err != nil {
			return "", err
		}
		return childPath, nil
	}
	if trimmedName != "" {
		if _, err := clone.AppendSessionInfo(trimmedName); err != nil {
			return "", fmt.Errorf("append fork session name: %w", err)
		}
	}
	return childPath, nil
}

func writeStandaloneBranchedSession(cwd, sessionDir, parentFile string, branch []session.Entry, name string) (string, error) {
	childMgr, err := session.Create(cwd, sessionDir, &session.NewSessionOptions{
		ParentSession: parentFile,
	})
	if err != nil {
		return "", fmt.Errorf("create child session: %w", err)
	}
	childPath := childMgr.SessionFile()
	if childPath == "" {
		return "", fmt.Errorf("child session path is empty")
	}
	if err := writeSessionJSONLFile(childPath, childMgr.Header(), branch, name); err != nil {
		return "", err
	}
	return childPath, nil
}

func writeSessionJSONLFile(path string, hdr session.Header, entries []session.Entry, name string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	writeLine := func(v any) error {
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		return enc.Encode(v)
	}
	if err := writeLine(hdr); err != nil {
		return err
	}
	usedIDs := make(map[string]bool, len(entries))
	var lastID *string
	for _, e := range entries {
		if err := writeLine(e); err != nil {
			return err
		}
		usedIDs[e.ID] = true
		idCopy := e.ID
		lastID = &idCopy
	}
	if name != "" {
		infoID := "sinfo001"
		for i := 1; usedIDs[infoID]; i++ {
			infoID = fmt.Sprintf("sinfo%03d", i)
		}
		infoEntry := session.Entry{
			Type:      session.EntryTypeSessionInfo,
			ID:        infoID,
			ParentID:  lastID,
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			Name:      name,
		}
		if err := writeLine(infoEntry); err != nil {
			return err
		}
	}
	return os.WriteFile(path, buf.Bytes(), 0o600)
}

// RewindSessionTo truly rewinds the live pi-go session tree so its leaf
// points to the entry immediately BEFORE beforeEntryID (removing the target
// turn and everything after it from active LLM context), returning the
// updated reconstructed SessionMessages.
func (b *Backend) RewindSessionTo(beforeEntryID string) ([]agent.SessionMessage, error) {
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return nil, fmt.Errorf("agent runtime is not started")
	}
	if rt.IsStreaming() {
		return nil, fmt.Errorf("wait for the current response to finish before rewinding the session")
	}
	targetID := strings.TrimSpace(beforeEntryID)
	if targetID == "" {
		return nil, fmt.Errorf("beforeEntryID is required")
	}
	sm := rt.SessionManager()
	entry, ok := sm.GetEntry(targetID)
	if !ok {
		return nil, fmt.Errorf("session entry %q not found", targetID)
	}

	ctx := context.Background()
	isUserLike := func(e session.Entry) bool {
		if e.Type == session.EntryTypeCustomMessage {
			return true
		}
		return e.Type == session.EntryTypeMessage && e.Message != nil && e.Message.Role == ai.RoleUser
	}

	if isUserLike(entry) {
		// NavigateTree resolves user/custom_message targets to entry.ParentID
		// (or ResetLeaf when ParentID == nil), syncs rt.Agent(), and fires hooks.
		cancelled, err := rt.NavigateTree(ctx, targetID, extensions.NavigateTreeOptions{})
		if err != nil {
			return nil, err
		}
		if cancelled {
			return nil, fmt.Errorf("session rewind cancelled")
		}
	} else if entry.ParentID == nil {
		sm.ResetLeaf()
		rt.Agent().Reset()
	} else {
		parentID := *entry.ParentID
		parent, parentOK := sm.GetEntry(parentID)
		if parentOK && !isUserLike(parent) {
			cancelled, err := rt.NavigateTree(ctx, parentID, extensions.NavigateTreeOptions{})
			if err != nil {
				return nil, err
			}
			if cancelled {
				return nil, fmt.Errorf("session rewind cancelled")
			}
		} else {
			// Parent is user/custom_message: NavigateTree(parentID) would jump
			// before parent, so branch directly to parentID and sync agent memory.
			if err := sm.Branch(parentID); err != nil {
				return nil, err
			}
			restored := sm.BuildContext()
			if len(restored.Messages) > 0 {
				rt.Agent().ReplaceMessages(restored.Messages)
			} else {
				rt.Agent().Reset()
			}
		}
	}

	b.cancelPreCompact()
	b.clearInterruptedTurn()
	b.invalidateStats()
	return extractSessionMessages(rt), nil
}

func toAIImageBlocks(images []agent.ImageAttachment) []ai.ContentBlock {
	if len(images) == 0 {
		return nil
	}
	blocks := make([]ai.ContentBlock, 0, len(images))
	for _, img := range images {
		if strings.TrimSpace(img.Data) == "" {
			continue
		}
		mime := strings.TrimSpace(img.MimeType)
		if mime == "" {
			mime = "image/png"
		}
		blocks = append(blocks, ai.ImageBlock(img.Data, mime))
	}
	return blocks
}

func (b *Backend) promptWithBlocks(text string, blocks []ai.ContentBlock, streamingBehavior string) error {
	b.clearInterruptedTurn()
	rt := b.inner.Runtime()
	if rt == nil || b.Status() == agent.Offline {
		return fmt.Errorf("agent is offline")
	}
	preflightCh := make(chan error, 1)
	go func() {
		_, err := rt.Prompt(context.Background(), text, runtime.PromptOptions{
			Images:            blocks,
			StreamingBehavior: streamingBehavior,
			OnPreflight: func(_ runtime.PromptDisposition) {
				preflightCh <- nil
			},
		})
		select {
		case preflightCh <- err:
		default:
		}
	}()
	return <-preflightCh
}

// Steer injects mid-flight guidance into a running turn (interrupting at the
// next tool boundary). If the runtime is idle, it starts a new turn.
func (b *Backend) Steer(text string, images []agent.ImageAttachment) error {
	rt := b.inner.Runtime()
	if rt == nil || b.Status() == agent.Offline {
		return fmt.Errorf("agent is offline")
	}
	blocks := toAIImageBlocks(images)
	if rt.IsStreaming() || b.Status() == agent.Busy {
		rt.Steer(text, blocks)
		return nil
	}
	return b.promptWithBlocks(text, blocks, "steer")
}

// FollowUp queues a message to run right after the current turn finishes.
// If the runtime is idle, it starts a new turn.
func (b *Backend) FollowUp(text string, images []agent.ImageAttachment) error {
	rt := b.inner.Runtime()
	if rt == nil || b.Status() == agent.Offline {
		return fmt.Errorf("agent is offline")
	}
	blocks := toAIImageBlocks(images)
	if rt.IsStreaming() || b.Status() == agent.Busy {
		rt.FollowUp(text, blocks)
		return nil
	}
	return b.promptWithBlocks(text, blocks, "followUp")
}

// PromptWithImages starts a turn (or queues follow-up if busy) with optional images.
func (b *Backend) PromptWithImages(text string, images []agent.ImageAttachment) error {
	return b.promptWithBlocks(text, toAIImageBlocks(images), "followUp")
}

// LastTurnHooks returns lifecycle hook executions recorded during the latest turn.
func (b *Backend) LastTurnHooks() []agent.HookExecution {
	return b.hooks.LastTurnHooks()
}

// HookConfigPath returns the resolved <AgentDir>/hooks.json path.
func (b *Backend) HookConfigPath() string {
	return b.hooks.ConfigPath()
}

// ReadSessionFileMessages reconstructs user and assistant messages from a
// persisted pi-go JSONL session file on disk without mutating any live runtime.
func ReadSessionFileMessages(sessionPath string) []agent.SessionMessage {
	p := strings.TrimSpace(sessionPath)
	if p == "" {
		return nil
	}
	dir := filepath.Dir(p)
	sm, err := session.Open(p, dir, dir)
	if err != nil || sm == nil {
		return nil
	}
	return extractMessagesFromEntries(sm.GetBranch(""))
}

func extractSessionMessages(rt *runtime.SessionRuntime) []agent.SessionMessage {
	sm := rt.SessionManager()
	if sm == nil {
		return nil
	}
	return extractMessagesFromEntries(sm.BuildContextEntries())
}

func isPresentationOnlyTool(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if idx := strings.LastIndex(low, "__"); idx >= 0 {
		low = low[idx+2:]
	}
	return low == "show_chips"
}

func extractMessagesFromSlice(msgs []ai.Message) []agent.SessionMessage {
	entries := make([]session.Entry, len(msgs))
	for i := range msgs {
		m := msgs[i]
		entries[i] = session.Entry{
			Type:    session.EntryTypeMessage,
			Message: &m,
		}
	}
	return extractMessagesFromEntries(entries)
}

// Pi persists extension metadata under details. Decode only the parts array,
// never the whole message (which may include large inline images).
func messageParts(m ai.Message) []agent.MessagePart {
	var saved, parts []agent.MessagePart
	if details, ok := m.Details.(map[string]any); ok && details["parts"] != nil {
		raw, err := json.Marshal(details["parts"])
		if err != nil || json.Unmarshal(raw, &saved) != nil {
			saved = nil
		}
	}
	hasImages := false
	for _, part := range saved {
		switch part.Kind {
		case "image", "file", "artifact":
			hasImages = hasImages || part.Kind == "image"
			parts = append(parts, part)
		}
	}
	// Prefer explicit image references. Raw tool outputs are not chat attachments.
	if hasImages || !m.ContentIsBlocks || m.Role == ai.RoleToolResult {
		return parts
	}
	for _, b := range m.Content {
		if b.Type != ai.ContentImage {
			continue
		}
		part := agent.MessagePart{ID: b.ID, Kind: "image", Name: b.Name, MIME: b.MimeType}
		// Inspect just the header of legacy user images, without decoding pixels.
		dec := base64.NewDecoder(base64.StdEncoding, strings.NewReader(b.Data))
		if cfg, _, err := image.DecodeConfig(io.LimitReader(dec, 64<<10)); err == nil {
			part.Width, part.Height = cfg.Width, cfg.Height
			part.Size = int64(base64.RawStdEncoding.DecodedLen(len(strings.TrimRight(b.Data, "="))))
		}
		parts = append(parts, part)
	}
	return parts
}

func extractMessagesFromEntries(entries []session.Entry) []agent.SessionMessage {
	edits := make(map[string]session.Entry)
	for _, e := range entries {
		if e.Type == session.EntryTypeContextEdit {
			edits[e.TargetID] = e
		}
	}

	var out []agent.SessionMessage
	var pending *agent.SessionMessage
	var turnStartTS int64
	var lastTS int64
	var userStartTS int64

	flushPending := func() {
		if pending == nil {
			return
		}
		if strings.TrimSpace(pending.Text) == "" && len(pending.Steps) == 0 && len(pending.Parts) == 0 {
			pending = nil
			turnStartTS, lastTS = 0, 0
			return
		}
		if pending.ElapsedMs == 0 {
			start := turnStartTS
			if userStartTS > 0 && (start == 0 || userStartTS < start) {
				start = userStartTS
			}
			if start > 0 && lastTS > start {
				pending.ElapsedMs = lastTS - start
			} else {
				var sum int64
				for _, st := range pending.Steps {
					sum += st.DurationMs
				}
				pending.ElapsedMs = sum
			}
		}
		out = append(out, *pending)
		pending = nil
		turnStartTS, lastTS = 0, 0
	}

	for idx, entry := range entries {
		if entry.Type == session.EntryTypeCompaction && idx > 0 {
			continue
		}
		var editPtr *session.Entry
		if ed, ok := edits[entry.ID]; ok {
			edCopy := ed
			editPtr = &edCopy
		}
		projected := session.ProjectContextEntry(entry, editPtr)
		for _, m := range projected {
			switch m.Role {
			case ai.RoleUser:
				raw := messagePlainText(m)
				txt := stripInternalDirectives(raw)
				parts := messageParts(m)
				if txt == "" && len(parts) == 0 {
					// Synthetic internal hook (e.g. proactive_hook / Background Task):
					// keep any assistant reply separate only if there was already a user turn.
					continue
				}
				flushPending()
				userStartTS = m.Timestamp
				out = append(out, agent.SessionMessage{
					EntryID:   entry.ID,
					Role:      "user",
					Text:      txt,
					Parts:     parts,
					Timestamp: m.Timestamp,
				})

			case ai.RoleAssistant:
				if pending == nil {
					pending = &agent.SessionMessage{
						EntryID:   entry.ID,
						Role:      "assistant",
						Model:     m.Model,
						Timestamp: m.Timestamp,
					}
					turnStartTS = m.Timestamp
				} else {
					pending.EntryID = entry.ID
				}
				pending.Parts = append(pending.Parts, messageParts(m)...)
				if pending.Model == "" && m.Model != "" {
					pending.Model = m.Model
				}
				if m.Timestamp > 0 {
					if turnStartTS == 0 {
						turnStartTS = m.Timestamp
					}
					if m.Timestamp > lastTS {
						lastTS = m.Timestamp
					}
					if pending.Timestamp == 0 {
						pending.Timestamp = m.Timestamp
					}
				}

				var stepTextParts []string
				hasWorkTool := false
				if m.ContentIsBlocks {
					for _, blk := range m.Content {
						switch blk.Type {
						case ai.ContentThinking:
							th := strings.TrimSpace(blk.Thinking)
							if th != "" {
								pending.Steps = append(pending.Steps, agent.SessionStep{
									Kind:      "think",
									Text:      th,
									Timestamp: m.Timestamp,
								})
							}
						case ai.ContentToolCall:
							if isPresentationOnlyTool(blk.Name) {
								continue
							}
							hasWorkTool = true
							argsStr := ""
							if len(blk.Arguments) > 0 {
								if raw, err := json.Marshal(blk.Arguments); err == nil {
									argsStr = string(raw)
								}
							}
							pending.Steps = append(pending.Steps, agent.SessionStep{
								Kind:      "tool",
								Tool:      blk.Name,
								ToolID:    blk.ID,
								Args:      argsStr,
								Timestamp: m.Timestamp,
							})
						case ai.ContentText:
							if t := strings.TrimSpace(ScrubDSMLTags(blk.Text)); t != "" {
								stepTextParts = append(stepTextParts, t)
							}
						}
					}
				} else if t := strings.TrimSpace(ScrubDSMLTags(m.RawText)); t != "" {
					stepTextParts = append(stepTextParts, t)
				}

				msgText := strings.TrimSpace(strings.Join(stepTextParts, "\n\n"))
				if msgText != "" {
					// If a later post-tool answer arrives, replace provisional pre-tool narration;
					// if no prior text existed, store it so pre-tool-only turns still show text.
					if !hasWorkTool || strings.TrimSpace(pending.Text) == "" {
						pending.Text = msgText
					}
				}

			case ai.RoleToolResult:
				if pending == nil {
					continue
				}
				pending.EntryID = entry.ID
				if isPresentationOnlyTool(m.ToolName) {
					continue
				}
				if m.Timestamp > lastTS {
					lastTS = m.Timestamp
				}
				pending.Parts = append(pending.Parts, messageParts(m)...)
				resText := strings.TrimSpace(m.TextContent())
				if len(resText) > 2000 {
					resText = resText[:2000] + "\n… (truncated)"
				}
				var durMs int64
				if m.DurationMs != nil {
					durMs = *m.DurationMs
				}
				stepFiles := ExtractDetailSubjectFiles(m.Details)
				matched := false
				for i := len(pending.Steps) - 1; i >= 0; i-- {
					st := &pending.Steps[i]
					if st.Kind != "tool" {
						continue
					}
					if (m.ToolCallID != "" && st.ToolID == m.ToolCallID) || (m.ToolCallID == "" && st.Tool == m.ToolName && st.Result == "") {
						st.Result = resText
						st.IsError = m.IsError
						if len(stepFiles) > 0 {
							st.Files = stepFiles
						}
						if durMs > 0 {
							st.DurationMs = durMs
						} else if m.Timestamp > 0 && st.Timestamp > 0 && m.Timestamp >= st.Timestamp {
							st.DurationMs = m.Timestamp - st.Timestamp
						}
						matched = true
						break
					}
				}
				if !matched && m.ToolName != "" {
					pending.Steps = append(pending.Steps, agent.SessionStep{
						Kind:       "tool",
						Tool:       m.ToolName,
						ToolID:     m.ToolCallID,
						Result:     resText,
						Files:      stepFiles,
						IsError:    m.IsError,
						DurationMs: durMs,
						Timestamp:  m.Timestamp,
					})
				}
			}
		}
	}
	flushPending()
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
		txt = stripPaired(txt, "[user_annotations]", "[/user_annotations]")
		txt = stripPaired(txt, "[workbench_context]", "[/workbench_context]")
		txt = stripPaired(txt, "<delegated_source>", "</delegated_source>")
		txt = stripPaired(txt, "<bot_inbox_updates>", "</bot_inbox_updates>")
		txt = stripPaired(txt, "<bot_inbox_notes>", "</bot_inbox_notes>")
		txt = stripPaired(txt, "[auto_recall]", "[/auto_recall]")
		txt = stripPaired(txt, "[appshot_context]", "[/appshot_context]")
		txt = stripPaired(txt, "[attached_files]", "[/attached_files]")
		txt = stripPaired(txt, "[contextual_greeting_context]", "[/contextual_greeting_context]")
		txt = stripPaired(txt, "[proactive_hook", "[/proactive_hook]")
		txt = stripPaired(txt, "[snapshot_seed", "[/snapshot_seed]")
		txt = stripPaired(txt, "[view_state]", "[/view_state]")
		txt = stripPaired(txt, "[muse_parallel_turn]", "[/muse_parallel_turn]")
		txt = stripPaired(txt, "<bot_inbox_updates>", "</bot_inbox_updates>")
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
	if idx := strings.Index(txt, "\n\n[side_task_scope:"); idx >= 0 {
		txt = strings.TrimSpace(txt[:idx])
	} else if idx := strings.Index(txt, "[side_task_scope:"); idx >= 0 {
		txt = strings.TrimSpace(txt[:idx])
	}
	return txt
}

// RecordParallelExchange persists a completed parallel Muse reception Q&A pair
// onto the active session branch once idle so both future LLM turns and disk
// session reloads retain full continuity.
func (b *Backend) RecordParallelExchange(userText, assistantText string) error {
	userText = strings.TrimSpace(userText)
	assistantText = strings.TrimSpace(assistantText)
	if userText == "" || assistantText == "" {
		return nil
	}
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return fmt.Errorf("agent runtime is not started")
	}
	if rt.IsStreaming() {
		return fmt.Errorf("agent runtime is busy")
	}
	sm := rt.SessionManager()
	mProv, mID, mThink := b.CurrentProviderModelThinking()
	if _, err := sm.AppendMessage(ai.NewUserTextMessage(userText)); err != nil {
		return err
	}
	asstMsg := ai.Message{
		Role:            ai.RoleAssistant,
		Content:         []ai.ContentBlock{ai.TextBlock(assistantText)},
		ContentIsBlocks: true,
		Provider:        mProv,
		Model:           mID,
		ThinkingLevel:   ai.ThinkingLevel(mThink),
		StopReason:      ai.StopComplete,
		Timestamp:       ai.NowMillis(),
	}
	if _, err := sm.AppendMessage(asstMsg); err != nil {
		return err
	}
	if rt.Agent() != nil {
		rt.Agent().ReplaceMessages(sm.BuildContext().Messages)
	}
	b.invalidateStats()
	return nil
}

// Close shuts down the in-process runtime and stops event forwarding.
func (b *Backend) Close() error {
	b.cancelPreCompact()
	b.cancelCompaction()
	b.mu.Lock()
	unsub := b.unsubRT
	b.unsubRT = nil
	b.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	err := b.inner.Close()
	b.mu.Lock()
	drv := b.acpDriver
	b.acpDriver = nil
	if !b.closed {
		b.closed = true
		close(b.done)
	}
	b.mu.Unlock()
	if drv != nil {
		_ = drv.Close()
	}
	return err
}

var (
	_ agent.Backend                 = (*Backend)(nil)
	_ agent.BackgroundController    = (*Backend)(nil)
	_ agent.StatsProvider           = (*Backend)(nil)
	_ agent.CompactionStateProvider = (*Backend)(nil)
	_ agent.SessionController       = (*Backend)(nil)
	_ agent.SessionTreeController   = (*Backend)(nil)
	_ agent.SteeringController      = (*Backend)(nil)
	_ agent.HookController            = (*Backend)(nil)
	_ agent.TokenEconProvider         = (*Backend)(nil)
	_ agent.InterruptedTurnController = (*Backend)(nil)
	_ agent.PreCompactionController   = (*Backend)(nil)
	_ agent.ParallelExchangeRecorder  = (*Backend)(nil)
)
