package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	piagent "pi-go/pkg/agent"
	"pi-go/pkg/ai"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
	"agentlite/internal/sysmgr"
)

// canonicalWorkbenchExcluded are the built-in skills a Workbench is not shown.
var canonicalWorkbenchExcluded = map[string]bool{
	"agent-lite-design": true, "agent-lite-app-builder": true, "agent-lite-proactive": true,
	"agent-lite-check-script": true, "koi-pond": true, "pixel-stroll": true, "legal-practice": true,
}

// CanonicalSystemPrompt renders L1, the system text every member's thread of
// this kind starts with. It is the same on a device and on a team server and
// holds nothing personal.
func CanonicalSystemPrompt(kind string) string {
	tmpl := DefaultSystemPrompt
	var excluded map[string]bool
	if kind == "workbench" {
		tmpl, excluded = DefaultWorkbenchSystemPrompt, canonicalWorkbenchExcluded
	}
	out := strings.Replace(tmpl, "{{skills}}", sysmgr.BuiltinSkillCatalog(excluded), 1)
	out = strings.Replace(out, "{{memory}}", promptlayer.CanonicalMemoryPlaceholder, 1)
	return strings.Replace(out, "{{capabilities}}", capability.New().SystemList(), 1)
}

var canonicalL1Hash = sync.OnceValue(func() string {
	sum := sha256.Sum256([]byte(CanonicalSystemPrompt("side") + "\x00" + CanonicalSystemPrompt("workbench")))
	return hex.EncodeToString(sum[:4])
})

// CanonicalL1Hash identifies the canonical system text of this build.
func CanonicalL1Hash() string { return canonicalL1Hash() }

// DefaultUnattendedMaxTurns bounds consecutive LLM tool-loop rounds in a single
// unattended or server-hosted run so runaway tool loops halt cleanly.
const DefaultUnattendedMaxTurns = 45

// SyncedBackendOptions describes the backend of one synced thread.
type SyncedBackendOptions struct {
	ThreadID string
	Kind     string // "main" | "side" | "workbench"
	MaxTurns int    // 0 defaults to DefaultUnattendedMaxTurns (45)
	// SessionDir holds the thread's transcript; Cwd is its folder on the server.
	SessionDir string
	Cwd        string
	Model      string // "" uses the user's settings
	Thinking   string

	SystemPrompt      string
	FirstTurnMessages func() string
	ProjectUpdate     func() string
	DevicesDigest     func() string
	DeviceReport      func() string
	CacheKey          string

	RoutedBuiltins []piagent.Tool
	// Route answers the calls of tools that run on the user's device.
	Route          gomcp.Middleware
	BeforeToolCall func(toolName string, input map[string]any) (block bool, reason string)

	StreamFn ai.StreamFn // tests
}

// NewSyncedBackend starts the agent backend of a synced thread in this
// (server-side) data directory. The caller owns it and closes it.
func (h *Headless) NewSyncedBackend(o SyncedBackendOptions) (agent.Backend, error) {
	if h.fakeAgent && o.StreamFn == nil {
		return agent.NewFake(), nil
	}
	st := h.readSettingsMap()
	apiKey := h.effectiveAPIKey(st)
	if apiKey == "" && o.StreamFn == nil {
		return nil, ErrInvalidArg("DeepSeek API key not configured for this account on the team server (set it in the server's web console or with `agent-lite setting set api-key sk-...` against the server)")
	}
	if o.Model == "" {
		o.Model = mapStr(st, "model", "deepseek-v4-flash")
	}
	if o.Thinking == "" {
		o.Thinking = mapStr(st, "thinking", "low")
	}
	for _, dir := range []string{o.SessionDir, o.Cwd} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, ErrInternal(err.Error())
		}
	}
	h.mu.Lock()
	h.mcpSrv.SetWebSearch(func() string { return apiKey })
	core, studio, worker := h.mcpSrv.SessionServersRouted(o.ThreadID, o.Kind, o.Route, o.Cwd)
	h.mu.Unlock()

	maxTurns := o.MaxTurns
	if maxTurns <= 0 {
		maxTurns = DefaultUnattendedMaxTurns
	}
	pg := pigo.New(pigo.Config{
		AgentDir:              h.agentDir,
		Cwd:                   o.Cwd,
		SessionDir:            o.SessionDir,
		Provider:              "deepseek",
		Model:                 o.Model,
		Thinking:              o.Thinking,
		SystemPrompt:          o.SystemPrompt,
		MaxTurns:              maxTurns,
		Env:                   map[string]string{"DEEPSEEK_API_KEY": apiKey},
		LiteServer:            core,
		StudioServer:          studio,
		EnableBackgroundTasks: true,
		BGArtifactDir:         filepath.Join(o.SessionDir, "bg_artifacts"),
		MaxBGConcurrency:      2,
		WorkerServer:          worker,
		BeforeToolCall:        o.BeforeToolCall,
		FirstTurnMessages:     o.FirstTurnMessages,
		ProjectUpdate:         o.ProjectUpdate,
		DevicesDigest:         o.DevicesDigest,
		DeviceReport:          o.DeviceReport,
		RoutedBuiltins:        o.RoutedBuiltins,
		CacheKey:              o.CacheKey,
		StreamFn:              o.StreamFn,
	})
	if err := pg.Start(); err != nil {
		return nil, ErrInternal("start pigo backend: " + err.Error())
	}
	return pg, nil
}

// SyncedWorkDir returns (creating it) the folder of a synced thread inside
// this account's workspace on the server.
func (h *Headless) SyncedWorkDir(threadID string) (string, error) {
	return h.mem.SessionDir(threadID)
}

// MemoryStore returns the workspace store of this account. The team server
// attaches the member's Team Projects to it.
func (h *Headless) MemoryStore() *memory.Store { return h.mem }

// SyncedMemberProfile renders the [member_profile] block of a thread that
// runs on the server only, from what this account keeps on the server.
func (h *Headless) SyncedMemberProfile(opts promptlayer.MemberProfileOpts) string {
	opts.Layout = promptlayer.LayoutP2
	opts.UserProfile = h.mem.StaticUserPrompt()
	disabled := h.disabledSkillsMap()
	var add strings.Builder
	if h.skSt != nil {
		if user := h.skSt.UserCatalogSection(disabled); user != "" {
			add.WriteString("Installed skills (load with skill_read):\n" + user)
		}
	}
	if off := sysmgr.DisabledBuiltinSkills(disabled); len(off) > 0 {
		add.WriteString("Built-in skills turned off (do not use): " + strings.Join(off, ", ") + "\n")
	}
	opts.PersonalAdditions = strings.TrimSpace(add.String())
	return promptlayer.BuildMemberProfile(opts)
}

// IsVaultProject reports whether id names an isolated project of this
// workspace. Its content never becomes part of a synced thread.
func (h *Headless) IsVaultProject(id string) bool {
	if h.mem == nil || strings.TrimSpace(id) == "" {
		return false
	}
	return isVault(h.headlessProjects().Local(), id)
}

func isVault(local *project.Local, id string) bool {
	inf, err := local.EnforcedInfo(context.Background(), id)
	if err != nil {
		return false
	}
	if inf.EffScope == project.ScopeIsolated {
		return true
	}
	shown, err := local.Info(context.Background(), id)
	return err == nil && shown.EffScope == project.ScopeIsolated
}
