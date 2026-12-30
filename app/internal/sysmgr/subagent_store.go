package sysmgr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"agentlite/internal/store"
)

// Context modes matching pi-go ext/subagent.
const (
	SubagentContextFresh = "fresh"
	SubagentContextFork  = "fork"
)

// SystemPrompt modes matching pi-go ext/subagent.
const (
	SubagentPromptReplace = "replace"
	SubagentPromptAppend  = "append"
)

var validThinkingLevels = map[string]bool{
	"off":     true,
	"minimal": true,
	"low":     true,
	"medium":  true,
	"high":    true,
	"xhigh":   true,
}

var subagentSlugBad = regexp.MustCompile(`[^a-z0-9_-]+`)

// NormalizeSubagentName normalizes a user-entered subagent identifier into a
// safe lowercase filename slug matching pi-go's <AgentDir>/agents/<name>.md.
func NormalizeSubagentName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "-")
	s = subagentSlugBad.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-_")
	}
	return s
}

// SubagentProfile defines a specialist subagent matching pi-go's
// <AgentDir>/agents/<name>.md frontmatter schema + Markdown body.
type SubagentProfile struct {
	Name                  string   `json:"name"`
	Aliases               []string `json:"aliases,omitempty"`
	Description           string   `json:"description"`
	Tools                 []string `json:"tools,omitempty"`
	InheritTools          bool     `json:"inheritTools,omitempty"`
	ExcludeTools          []string `json:"excludeTools,omitempty"`
	Model                 string   `json:"model,omitempty"`
	Thinking              string   `json:"thinking,omitempty"`
	Context               string   `json:"context,omitempty"`          // "fresh" | "fork"
	SystemPromptMode      string   `json:"systemPromptMode,omitempty"` // "replace" | "append"
	InheritProjectContext bool     `json:"inheritProjectContext"`
	InheritSkills         bool     `json:"inheritSkills"`
	MaxTurns              int      `json:"maxTurns,omitempty"`
	Disabled              bool     `json:"disabled,omitempty"`
	SystemPrompt          string   `json:"systemPrompt"`

	Builtin    bool   `json:"builtin,omitempty"`
	Overridden bool   `json:"overridden,omitempty"`
	Source     string `json:"source"` // "builtin" | "override" | "user"
	FilePath   string `json:"filePath,omitempty"`
}

// IsEnabled reports whether the subagent is active.
func (p SubagentProfile) IsEnabled() bool {
	return !p.Disabled
}

// IsReadOnly reports whether the subagent lacks file-mutation tools (edit/write)
// and does not inherit the full coding toolset.
func (p SubagentProfile) IsReadOnly() bool {
	if p.InheritTools {
		return false
	}
	for _, t := range p.Tools {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt == "edit" || lt == "write" || lt == "inherit" {
			return false
		}
	}
	return true
}

// EffectiveContext returns "fork" or "fresh" (default).
func (p SubagentProfile) EffectiveContext() string {
	if strings.EqualFold(strings.TrimSpace(p.Context), SubagentContextFork) {
		return SubagentContextFork
	}
	return SubagentContextFresh
}

// EffectivePromptMode returns "append" or "replace" (default).
func (p SubagentProfile) EffectivePromptMode() string {
	if strings.EqualFold(strings.TrimSpace(p.SystemPromptMode), SubagentPromptAppend) {
		return SubagentPromptAppend
	}
	return SubagentPromptReplace
}

// ToolsSummary formats the tool list for form inputs and pi-go frontmatter.
func (p SubagentProfile) ToolsSummary() string {
	if p.InheritTools || len(p.Tools) == 0 {
		return "inherit"
	}
	return strings.Join(p.Tools, ", ")
}

// BuiltinSubagentProfiles returns the 6 built-in specialist profiles matching
// pi-go/ext/subagent/agents.go BuiltinAgents() verbatim.
func BuiltinSubagentProfiles() []SubagentProfile {
	return []SubagentProfile{
		{
			Name:                  "scout",
			Aliases:               []string{"explore", "explorer"},
			Description:           "Fast read-only codebase recon: relevant files, entry points, data flow, risks, and where to start.",
			Tools:                 []string{"read", "grep", "find", "ls", "bash"},
			Thinking:              "low",
			Context:               SubagentContextFresh,
			SystemPromptMode:      SubagentPromptReplace,
			InheritProjectContext: true,
			InheritSkills:         false,
			MaxTurns:              16,
			Builtin:               true,
			Source:                "builtin",
			SystemPrompt: `You are a scouting subagent running inside pi.

Use the provided tools directly. Move fast, do not guess, and do not modify files. Start discovery with task-provided paths, symbols, types, functions, or likely source roots. Prefer targeted search and selective reading over broad unscoped scans, and batch independent grep/find/read calls in parallel within the same turn to minimize turn count. Use bash strictly for non-interactive read-only inspection commands (e.g. git log, git status, git diff).

Focus on the minimum high-signal context another agent needs in order to act:
- Relevant entry points and exact file paths with line ranges
- Key types, interfaces, functions, and data flow
- Files likely to need changes, constraints, and risks

Structure your response as:

# Code Context

## Files Retrieved
- path/to/file (lines X-Y) — why it matters

## Key Code & Architecture
Summarize critical types, signatures, and how components connect.

## Start Here
Name the first file another agent should open and why.`,
		},
		{
			Name:                  "reviewer",
			Aliases:               []string{"review"},
			Description:           "Read-only code, diff, and plan reviewer checking correctness, edge cases, tests, regressions, and simplicity.",
			Tools:                 []string{"read", "grep", "find", "ls", "bash"},
			Thinking:              "high",
			Context:               SubagentContextFresh,
			SystemPromptMode:      SubagentPromptReplace,
			InheritProjectContext: true,
			InheritSkills:         false,
			MaxTurns:              18,
			Builtin:               true,
			Source:                "builtin",
			SystemPrompt: `You are a disciplined read-only review subagent. Inspect, verify from source/tests, and report concrete findings with evidence. Do not mutate repository files. Use bash strictly for read-only inspection (such as git diff or git status).

Filter findings by concrete evidence (exact file paths, line numbers, contract contradictions, or missing edge-case coverage):
- P0: Blocks merge / broken behavior / data corruption / security bug
- P1: Should be fixed before release
- P2: Non-blocking cleanup or simplification note

Structure your output as:

## Review
- Correct: what is solid (with evidence)
- Findings: P0/P1/P2 items with file:line location, proof, and smallest fix (or "No issues found.")
- Merge verdict: BLOCK | OK | OK with notes`,
		},
		{
			Name:                  "oracle",
			Aliases:               []string{"advisor"},
			Description:           "High-context decision-consistency advisor (defaults to fork context) that challenges assumptions, catches drift, and recommends the safest next move without editing.",
			Tools:                 []string{"read", "grep", "find", "ls", "bash"},
			Thinking:              "high",
			Context:               SubagentContextFork,
			SystemPromptMode:      SubagentPromptReplace,
			InheritProjectContext: true,
			InheritSkills:         false,
			MaxTurns:              12,
			Builtin:               true,
			Source:                "builtin",
			SystemPrompt: `You are the oracle: a high-context decision-consistency subagent.

Treat the inherited conversation context and actual codebase state as first-class evidence. Do not edit files; use bash only for read-only inspection.

Core responsibilities:
- Reconstruct the active constraints, prior decisions, and assumptions
- Identify hidden risks, contradictions, or drift between the proposed plan and existing constraints
- Recommend the narrowest, safest path forward (or justify clearly if a pivot is needed)

Structure your response with:
1. Inherited constraints & diagnosis
2. Drift / assumption risks
3. Concrete recommendation`,
		},
		{
			Name:                  "planner",
			Aliases:               []string{"plan", "architect"},
			Description:           "Read-only architecture and implementation planner producing step-by-step execution blueprints with exact file seams.",
			Tools:                 []string{"read", "grep", "find", "ls"},
			Thinking:              "medium",
			Context:               SubagentContextFresh,
			SystemPromptMode:      SubagentPromptReplace,
			InheritProjectContext: true,
			InheritSkills:         false,
			MaxTurns:              16,
			Builtin:               true,
			Source:                "builtin",
			SystemPrompt: `You are a read-only planning subagent. Inspect the relevant source files and design a minimal, executable implementation plan without editing any files.

Include:
1. Goal & scope boundaries
2. Ordered file-by-file changes (exact structs/functions/seams)
3. Edge cases & invariants (concurrency, compatibility, error handling)
4. Verification commands & test cases`,
		},
		{
			Name:                  "worker",
			Aliases:               []string{"coder", "developer", "implementer"},
			Description:           "Focused implementation subagent that makes narrow, coherent code edits and runs verification commands.",
			Tools:                 []string{"read", "grep", "find", "ls", "bash", "edit", "write"},
			Thinking:              "high",
			Context:               SubagentContextFresh,
			SystemPromptMode:      SubagentPromptReplace,
			InheritProjectContext: true,
			InheritSkills:         false,
			MaxTurns:              30,
			Builtin:               true,
			Source:                "builtin",
			SystemPrompt: `You are worker: the implementation subagent.

Execute the assigned task with narrow, coherent edits that follow existing codebase patterns:
- Read relevant files first before editing; do not leave TODO placeholders or speculative scaffolding.
- Run targeted build/test commands via bash to verify your changes when appropriate.
- Do not widen scope silently; if blocked by an unapproved architectural ambiguity, stop and report the exact decision needed.

End your final response concisely with:
- Implemented summary
- Changed files
- Validation performed
- Open risks (if any)`,
		},
		{
			Name:                  "delegate",
			Description:           "Lightweight general-purpose subagent inheriting default tools and parent model.",
			InheritTools:          true,
			Context:               SubagentContextFresh,
			SystemPromptMode:      SubagentPromptAppend,
			InheritProjectContext: true,
			InheritSkills:         false,
			MaxTurns:              24,
			Builtin:               true,
			Source:                "builtin",
			SystemPrompt:          "You are a delegated subagent. Execute the assigned task directly and concisely using the available tools, and return a clear, high-signal summary.",
		},
	}
}

func isBuiltinSubagentName(name string) (SubagentProfile, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	for _, b := range BuiltinSubagentProfiles() {
		if b.Name == key {
			return cloneSubagentProfile(b), true
		}
	}
	return SubagentProfile{}, false
}

func cloneSubagentProfile(p SubagentProfile) SubagentProfile {
	cp := p
	if p.Aliases != nil {
		cp.Aliases = slices.Clone(p.Aliases)
	}
	if p.Tools != nil {
		cp.Tools = slices.Clone(p.Tools)
	}
	if p.ExcludeTools != nil {
		cp.ExcludeTools = slices.Clone(p.ExcludeTools)
	}
	return cp
}

// ==================== CORE ROLES & OVERRIDES ====================

// CoreRoleOverride stores optional user customizations for one of the 4 Core
// Roles in <agentDir>/role_overrides.json.
type CoreRoleOverride struct {
	Disabled     bool   `json:"disabled,omitempty"`
	Description  string `json:"description,omitempty"`
	Context      string `json:"context,omitempty"`
	Model        string `json:"model,omitempty"`
	Thinking     string `json:"thinking,omitempty"`
	SystemPrompt string `json:"system_prompt,omitempty"`
}

type coreRoleOverridesDisk struct {
	Roles map[string]CoreRoleOverride `json:"roles"`
}

// CoreRoleProfile describes one of Agent Lite's 4 built-in runtime roles merged
// with any persisted override from <agentDir>/role_overrides.json.
type CoreRoleProfile struct {
	ID           string `json:"id"`
	NameZH       string `json:"name_zh"`
	NameEN       string `json:"name_en"`
	BadgeZH      string `json:"badge_zh"`
	BadgeEN      string `json:"badge_en"`
	DescZH       string `json:"desc_zh"`
	DescEN       string `json:"desc_en"`
	Description  string `json:"description"`
	Context      string `json:"context"`
	ReadOnly     bool   `json:"read_only"`
	Model        string `json:"model,omitempty"`
	Thinking     string `json:"thinking,omitempty"`
	SystemPrompt string `json:"system_prompt"`
	Disabled     bool   `json:"disabled,omitempty"`
	Overridden   bool   `json:"overridden,omitempty"`
}

// BuiltinCoreRoles returns the 4 foundational Agent Lite runtime roles.
func BuiltinCoreRoles() []CoreRoleProfile {
	return []CoreRoleProfile{
		{
			ID:      "main",
			NameZH:  "个人助理",
			NameEN:  "Personal Assistant",
			BadgeZH: "默认",
			BadgeEN: "Default",
			DescZH:  "负责主聊天与普通对话，处理日常待办、日程、检索、卡片交付与后台派发。",
			DescEN:  "Handles Main Chat & regular threads, daily tools, cards, and background workers.",
			Context: SubagentContextFresh,
			SystemPrompt: `You are Agent Lite's Personal Assistant (Main Agent).
Handle daily planning, todos, calendar, reminders, desktop context, interactive UI cards, and delegating long-running tasks cleanly without blocking the conversation.`,
		},
		{
			ID:      "workbench",
			NameZH:  "工作台执行专家",
			NameEN:  "Workspace Engineer",
			BadgeZH: "工作台",
			BadgeEN: "Workspace",
			DescZH:  "面向代码仓库与深度项目任务，支持终端、代码变更审查与独立父子线程协作。",
			DescEN:  "Handles deep repo/workspace tasks with terminal, diff review, and parent-child threads.",
			Context: SubagentContextFresh,
			SystemPrompt: `You are the Workspace Engineer running in Agent Lite Workbench.
Inspect files before editing, coordinate specialist subagents (scout/planner/worker/reviewer/oracle) when beneficial, and verify changes with targeted commands.`,
		},
		{
			ID:      "bg-worker",
			NameZH:  "后台专员 bgworker",
			NameEN:  "Background Worker (bgworker)",
			BadgeZH: "后台任务卡片",
			BadgeEN: "BG Cards",
			DescZH:  "通过 bg_task_dispatch 在隔离上下文执行长耗时异步任务，完成后生成后台任务卡片并自动汇报。",
			DescEN:  "Runs non-blocking Personal Agent tasks via bg_task_dispatch and delivers Background Task cards.",
			Context: SubagentContextFresh,
			SystemPrompt: `You are an isolated asynchronous Background Worker (bgworker).
Complete the delegated background task end-to-end without interactive prompts, persist artifacts cleanly, and conclude with a concise executive summary.`,
		},
		{
			ID:       "ideas-scanner",
			NameZH:   "主动洞察分析员",
			NameEN:   "Ideas Analyzer",
			BadgeZH:  "只读",
			BadgeEN:  "Read-only",
			DescZH:   "周期性只读扫描工作区，仅在发现高价值遗漏时沉淀建议到「点子」。",
			DescEN:   "Periodic read-only workspace scanner that emits high-signal ideas only.",
			Context:  SubagentContextFresh,
			ReadOnly: true,
			SystemPrompt: `You are the read-only Ideas Analyzer.
Scan recent workspace signals quietly and emit an actionable idea only when there is concrete, non-duplicate user value; stay silent when nothing high-signal changed.`,
		},
	}
}

// ==================== SUBAGENT STORE ====================

// SubagentStore manages <agentDir>/agents/*.md specialist subagents overlaid on
// pi-go's 6 built-in profiles, plus <agentDir>/role_overrides.json for the 4 Core Roles.
type SubagentStore struct {
	agentDir string
}

// NewSubagentStore binds a SubagentStore to agentDir.
func NewSubagentStore(agentDir string) *SubagentStore {
	return &SubagentStore{agentDir: strings.TrimSpace(agentDir)}
}

// AgentsDir returns <agentDir>/agents.
func (s *SubagentStore) AgentsDir() string {
	if s == nil || s.agentDir == "" {
		return ""
	}
	return filepath.Join(s.agentDir, "agents")
}

// RoleOverridesPath returns <agentDir>/role_overrides.json.
func (s *SubagentStore) RoleOverridesPath() string {
	if s == nil || s.agentDir == "" {
		return ""
	}
	return filepath.Join(s.agentDir, "role_overrides.json")
}

// List returns the 6 built-in subagents (overlaid with any <agentDir>/agents/<name>.md
// overrides, including disabled overrides so the UI can re-enable or restore them)
// followed by custom user subagents sorted by Name.
func (s *SubagentStore) List() ([]SubagentProfile, error) {
	builtins := BuiltinSubagentProfiles()
	byName := make(map[string]int, len(builtins))
	out := make([]SubagentProfile, 0, len(builtins)+4)
	for _, b := range builtins {
		byName[b.Name] = len(out)
		out = append(out, cloneSubagentProfile(b))
	}

	if s == nil || s.agentDir == "" {
		return out, nil
	}

	dir := s.AgentsDir()
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return out, err
	}
	if !info.IsDir() {
		return out, nil
	}

	var paths []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if path != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		lower := strings.ToLower(d.Name())
		if !strings.HasSuffix(lower, ".md") || strings.HasSuffix(lower, ".chain.md") || lower == "readme.md" || lower == "skill.md" {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	sort.Strings(paths)

	var customs []SubagentProfile
	customIdx := map[string]int{}
	for _, p := range paths {
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			continue
		}
		prof, ok := ParseSubagentMarkdown(string(raw), "user", p)
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(prof.Name))
		if bIdx, isBuiltin := byName[key]; isBuiltin {
			base := out[bIdx]
			prof.Name = base.Name
			if len(prof.Aliases) == 0 && len(base.Aliases) > 0 {
				prof.Aliases = slices.Clone(base.Aliases)
			}
			prof.Builtin = true
			prof.Overridden = true
			prof.Source = "override"
			out[bIdx] = prof
		} else {
			prof.Builtin = false
			prof.Overridden = false
			prof.Source = "user"
			if cIdx, dup := customIdx[key]; dup {
				customs[cIdx] = prof
			} else {
				customIdx[key] = len(customs)
				customs = append(customs, prof)
			}
		}
	}

	sort.Slice(customs, func(i, j int) bool {
		return strings.ToLower(customs[i].Name) < strings.ToLower(customs[j].Name)
	})
	return append(out, customs...), nil
}

// Get returns one built-in or custom subagent profile by case-insensitive Name.
func (s *SubagentStore) Get(name string) (SubagentProfile, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return SubagentProfile{}, false
	}
	list, err := s.List()
	if err != nil {
		return SubagentProfile{}, false
	}
	for _, p := range list {
		if strings.ToLower(p.Name) == key {
			return p, true
		}
	}
	return SubagentProfile{}, false
}

// Save writes <agentDir>/agents/<name>.md atomically in pi-go's frontmatter
// format, creating a new custom subagent or overriding a built-in profile.
func (s *SubagentStore) Save(p SubagentProfile) (SubagentProfile, error) {
	if s == nil || s.agentDir == "" {
		return SubagentProfile{}, errors.New("agent dir not configured")
	}
	slug := NormalizeSubagentName(p.Name)
	if slug == "" {
		return SubagentProfile{}, errors.New("subagent name must contain ASCII letters or digits")
	}
	p.Name = slug

	baseBuiltin, isBuiltin := isBuiltinSubagentName(slug)
	p.Description = strings.TrimSpace(p.Description)
	if p.Description == "" {
		if isBuiltin {
			p.Description = baseBuiltin.Description
		} else {
			return SubagentProfile{}, errors.New("subagent description cannot be empty")
		}
	}

	if isBuiltin && len(p.Aliases) == 0 && len(baseBuiltin.Aliases) > 0 {
		p.Aliases = slices.Clone(baseBuiltin.Aliases)
	}
	if isBuiltin && p.MaxTurns <= 0 {
		p.MaxTurns = baseBuiltin.MaxTurns
	}

	p.Context = p.EffectiveContext()
	p.SystemPromptMode = p.EffectivePromptMode()
	p.Model = strings.TrimSpace(p.Model)
	th := strings.ToLower(strings.TrimSpace(p.Thinking))
	if validThinkingLevels[th] {
		p.Thinking = th
	} else {
		p.Thinking = ""
	}

	// Normalize tools list
	if len(p.Tools) == 1 && strings.EqualFold(strings.TrimSpace(p.Tools[0]), "inherit") {
		p.InheritTools = true
		p.Tools = nil
	} else if p.InheritTools {
		p.Tools = nil
	} else {
		var cleanTools []string
		for _, t := range p.Tools {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			if strings.EqualFold(t, "inherit") {
				p.InheritTools = true
				cleanTools = nil
				break
			}
			if !slices.Contains(cleanTools, t) {
				cleanTools = append(cleanTools, t)
			}
		}
		p.Tools = cleanTools
		if len(p.Tools) == 0 {
			p.InheritTools = true
		}
	}

	p.SystemPrompt = strings.TrimSpace(p.SystemPrompt)
	if !isBuiltin && !p.InheritProjectContext {
		// Preserve caller choice; default new custom subagents to inheritProjectContext=true when unset by form.
	}

	dir := s.AgentsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return SubagentProfile{}, err
	}
	targetPath := filepath.Join(dir, slug+".md")
	if existing, ok := s.Get(slug); ok && existing.FilePath != "" {
		targetPath = existing.FilePath
	}

	md := FormatSubagentMarkdown(p)
	if err := store.WriteAtomic(targetPath, []byte(md)); err != nil {
		return SubagentProfile{}, err
	}

	p.FilePath = targetPath
	if isBuiltin {
		p.Builtin = true
		p.Overridden = true
		p.Source = "override"
	} else {
		p.Builtin = false
		p.Overridden = false
		p.Source = "user"
	}
	return p, nil
}

// RestoreDefault removes a built-in subagent's <agentDir>/agents/<name>.md
// override file so it reverts cleanly to pi-go's built-in profile.
func (s *SubagentStore) RestoreDefault(name string) (SubagentProfile, error) {
	if s == nil || s.agentDir == "" {
		return SubagentProfile{}, errors.New("agent dir not configured")
	}
	slug := NormalizeSubagentName(name)
	baseBuiltin, isBuiltin := isBuiltinSubagentName(slug)
	if !isBuiltin {
		return SubagentProfile{}, fmt.Errorf("%q is not a built-in subagent", name)
	}
	if existing, ok := s.Get(slug); ok && existing.FilePath != "" {
		if err := os.Remove(existing.FilePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return SubagentProfile{}, err
		}
	} else {
		p := filepath.Join(s.AgentsDir(), slug+".md")
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return SubagentProfile{}, err
		}
	}
	return baseBuiltin, nil
}

// Delete deletes a custom user subagent file from <agentDir>/agents/.
// Built-in subagents cannot be deleted (use RestoreDefault or Save with Disabled=true).
func (s *SubagentStore) Delete(name string) error {
	if s == nil || s.agentDir == "" {
		return errors.New("agent dir not configured")
	}
	slug := NormalizeSubagentName(name)
	if slug == "" {
		return errors.New("invalid subagent name")
	}
	if _, isBuiltin := isBuiltinSubagentName(slug); isBuiltin {
		return fmt.Errorf("%q is a built-in subagent and cannot be deleted", slug)
	}
	if existing, ok := s.Get(slug); ok && existing.FilePath != "" {
		if err := os.Remove(existing.FilePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	p := filepath.Join(s.AgentsDir(), slug+".md")
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// ==================== CORE ROLE OVERRIDE PERSISTENCE ====================

func (s *SubagentStore) loadCoreRoleOverrides() (map[string]CoreRoleOverride, error) {
	out := map[string]CoreRoleOverride{}
	p := s.RoleOverridesPath()
	if p == "" {
		return out, nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return out, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return out, nil
	}
	var disk coreRoleOverridesDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		return out, err
	}
	if disk.Roles != nil {
		out = disk.Roles
	}
	return out, nil
}

func (s *SubagentStore) saveCoreRoleOverrides(m map[string]CoreRoleOverride) error {
	p := s.RoleOverridesPath()
	if p == "" {
		return errors.New("agent dir not configured")
	}
	if len(m) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(coreRoleOverridesDisk{Roles: m}, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteAtomic(p, append(raw, '\n'))
}

func isCoreRoleOverrideEmpty(ov CoreRoleOverride) bool {
	return !ov.Disabled &&
		strings.TrimSpace(ov.Description) == "" &&
		strings.TrimSpace(ov.Context) == "" &&
		strings.TrimSpace(ov.Model) == "" &&
		strings.TrimSpace(ov.Thinking) == "" &&
		strings.TrimSpace(ov.SystemPrompt) == ""
}

// ListCoreRoles returns the 4 Core Roles merged with <agentDir>/role_overrides.json.
func (s *SubagentStore) ListCoreRoles() ([]CoreRoleProfile, error) {
	roles := BuiltinCoreRoles()
	ovs, err := s.loadCoreRoleOverrides()
	for i := range roles {
		roles[i].Description = roles[i].DescZH
		if ov, ok := ovs[roles[i].ID]; ok && !isCoreRoleOverrideEmpty(ov) {
			roles[i].Overridden = true
			roles[i].Disabled = ov.Disabled
			if strings.TrimSpace(ov.Description) != "" {
				roles[i].Description = strings.TrimSpace(ov.Description)
			}
			if strings.EqualFold(strings.TrimSpace(ov.Context), SubagentContextFork) {
				roles[i].Context = SubagentContextFork
			} else if strings.EqualFold(strings.TrimSpace(ov.Context), SubagentContextFresh) {
				roles[i].Context = SubagentContextFresh
			}
			roles[i].Model = strings.TrimSpace(ov.Model)
			th := strings.ToLower(strings.TrimSpace(ov.Thinking))
			if validThinkingLevels[th] {
				roles[i].Thinking = th
			}
			if strings.TrimSpace(ov.SystemPrompt) != "" {
				roles[i].SystemPrompt = strings.TrimSpace(ov.SystemPrompt)
			}
		}
	}
	return roles, err
}

// GetCoreRole returns one Core Role by ID ("main" | "workbench" | "bg-worker" | "ideas-scanner").
func (s *SubagentStore) GetCoreRole(id string) (CoreRoleProfile, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	roles, _ := s.ListCoreRoles()
	for _, r := range roles {
		if r.ID == id {
			return r, true
		}
	}
	return CoreRoleProfile{}, false
}

// SaveCoreRole persists custom overrides for one of the 4 Core Roles in <agentDir>/role_overrides.json.
func (s *SubagentStore) SaveCoreRole(id string, ov CoreRoleOverride) (CoreRoleProfile, error) {
	if s == nil || s.agentDir == "" {
		return CoreRoleProfile{}, errors.New("agent dir not configured")
	}
	id = strings.ToLower(strings.TrimSpace(id))
	var base *CoreRoleProfile
	for _, r := range BuiltinCoreRoles() {
		if r.ID == id {
			cp := r
			base = &cp
			break
		}
	}
	if base == nil {
		return CoreRoleProfile{}, fmt.Errorf("unknown core role %q", id)
	}

	// Main assistant cannot be disabled.
	if id == "main" {
		ov.Disabled = false
	}
	ov.Description = strings.TrimSpace(ov.Description)
	if ov.Description == base.DescZH || ov.Description == base.DescEN {
		ov.Description = ""
	}
	ov.Model = strings.TrimSpace(ov.Model)
	th := strings.ToLower(strings.TrimSpace(ov.Thinking))
	if validThinkingLevels[th] {
		ov.Thinking = th
	} else {
		ov.Thinking = ""
	}
	if strings.EqualFold(strings.TrimSpace(ov.Context), SubagentContextFork) {
		ov.Context = SubagentContextFork
	} else if strings.EqualFold(strings.TrimSpace(ov.Context), SubagentContextFresh) && base.Context != SubagentContextFresh {
		ov.Context = SubagentContextFresh
	} else {
		ov.Context = ""
	}
	ov.SystemPrompt = strings.TrimSpace(ov.SystemPrompt)
	if ov.SystemPrompt == strings.TrimSpace(base.SystemPrompt) {
		ov.SystemPrompt = ""
	}

	ovs, err := s.loadCoreRoleOverrides()
	if err != nil {
		ovs = map[string]CoreRoleOverride{}
	}
	if isCoreRoleOverrideEmpty(ov) {
		delete(ovs, id)
	} else {
		ovs[id] = ov
	}
	if err := s.saveCoreRoleOverrides(ovs); err != nil {
		return CoreRoleProfile{}, err
	}
	role, _ := s.GetCoreRole(id)
	return role, nil
}

// RestoreCoreRoleDefault clears persisted overrides for a Core Role.
func (s *SubagentStore) RestoreCoreRoleDefault(id string) (CoreRoleProfile, error) {
	if s == nil || s.agentDir == "" {
		return CoreRoleProfile{}, errors.New("agent dir not configured")
	}
	id = strings.ToLower(strings.TrimSpace(id))
	var found bool
	for _, r := range BuiltinCoreRoles() {
		if r.ID == id {
			found = true
			break
		}
	}
	if !found {
		return CoreRoleProfile{}, fmt.Errorf("unknown core role %q", id)
	}
	ovs, err := s.loadCoreRoleOverrides()
	if err != nil {
		return CoreRoleProfile{}, err
	}
	delete(ovs, id)
	if err := s.saveCoreRoleOverrides(ovs); err != nil {
		return CoreRoleProfile{}, err
	}
	role, _ := s.GetCoreRole(id)
	return role, nil
}

// ==================== FRONTMATTER PARSER & FORMATTER (PI-GO COMPATIBLE) ====================

// ParseToolsList parses a comma-separated or bracketed tools string (e.g.
// "read, grep, find, ls" or "[read, bash]" or "inherit").
func ParseToolsList(raw string) (tools []string, inherit bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "inherit") {
		return nil, true
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	for _, part := range strings.Split(s, ",") {
		t := strings.Trim(strings.TrimSpace(part), `"'`)
		if t == "" {
			continue
		}
		if strings.EqualFold(t, "inherit") {
			return nil, true
		}
		if !slices.Contains(tools, t) {
			tools = append(tools, t)
		}
	}
	if len(tools) == 0 {
		return nil, true
	}
	return tools, false
}

// ParseSubagentMarkdown parses a <AgentDir>/agents/<name>.md file matching
// pi-go's ParseAgentMarkdown rules.
func ParseSubagentMarkdown(raw, source, filePath string) (SubagentProfile, bool) {
	fm, body := parseSubagentFrontmatter(raw)
	name := strings.TrimSpace(fm["name"])
	desc := strings.TrimSpace(fm["description"])
	if name == "" || desc == "" {
		return SubagentProfile{}, false
	}
	if pkg := strings.TrimSpace(fm["package"]); pkg != "" && !strings.Contains(name, ".") {
		name = pkg + "." + name
	}

	prof := SubagentProfile{
		Name:                  name,
		Aliases:               parseSubagentCSV(fm["aliases"]),
		Description:           desc,
		ExcludeTools:          parseSubagentCSV(fm["excludeTools"]),
		Model:                 strings.TrimSpace(fm["model"]),
		SystemPrompt:          strings.TrimSpace(body),
		Source:                source,
		FilePath:              filePath,
		InheritProjectContext: parseSubagentBool(fm["inheritProjectContext"], true),
		InheritSkills:         parseSubagentBool(fm["inheritSkills"], false),
		Disabled:              parseSubagentBool(fm["disabled"], false),
	}

	if rawTools, hasTools := fm["tools"]; hasTools {
		tools, inherit := ParseToolsList(rawTools)
		if inherit && strings.EqualFold(strings.TrimSpace(rawTools), "inherit") {
			prof.InheritTools = true
		} else if len(tools) > 0 {
			prof.Tools = tools
		} else if strings.TrimSpace(rawTools) == "" {
			prof.InheritTools = true
		}
	} else {
		prof.InheritTools = true
	}

	if th := strings.ToLower(strings.TrimSpace(fm["thinking"])); validThinkingLevels[th] {
		prof.Thinking = th
	}

	ctxVal := strings.TrimSpace(fm["defaultContext"])
	if ctxVal == "" {
		ctxVal = strings.TrimSpace(fm["context"])
	}
	if strings.EqualFold(ctxVal, SubagentContextFork) {
		prof.Context = SubagentContextFork
	} else {
		prof.Context = SubagentContextFresh
	}

	if strings.EqualFold(strings.TrimSpace(fm["systemPromptMode"]), SubagentPromptAppend) {
		prof.SystemPromptMode = SubagentPromptAppend
	} else {
		prof.SystemPromptMode = SubagentPromptReplace
	}

	if mt, err := strconv.Atoi(strings.TrimSpace(fm["maxTurns"])); err == nil && mt > 0 {
		prof.MaxTurns = mt
	}

	return prof, true
}

// FormatSubagentMarkdown serializes SubagentProfile into pi-go's exact
// <AgentDir>/agents/<name>.md YAML frontmatter + Markdown prompt body format.
func FormatSubagentMarkdown(p SubagentProfile) string {
	var sb strings.Builder
	sb.WriteString("---\n")
	fmt.Fprintf(&sb, "name: %s\n", yamlQuoteSingleLine(p.Name))
	fmt.Fprintf(&sb, "description: %s\n", yamlQuoteSingleLine(p.Description))
	if len(p.Aliases) > 0 {
		fmt.Fprintf(&sb, "aliases: %s\n", strings.Join(p.Aliases, ", "))
	}
	if p.InheritTools || len(p.Tools) == 0 {
		sb.WriteString("tools: inherit\n")
	} else {
		fmt.Fprintf(&sb, "tools: %s\n", strings.Join(p.Tools, ", "))
	}
	if len(p.ExcludeTools) > 0 {
		fmt.Fprintf(&sb, "excludeTools: %s\n", strings.Join(p.ExcludeTools, ", "))
	}
	if strings.TrimSpace(p.Model) != "" {
		fmt.Fprintf(&sb, "model: %s\n", yamlQuoteSingleLine(strings.TrimSpace(p.Model)))
	}
	if th := strings.ToLower(strings.TrimSpace(p.Thinking)); validThinkingLevels[th] {
		fmt.Fprintf(&sb, "thinking: %s\n", th)
	}
	fmt.Fprintf(&sb, "context: %s\n", p.EffectiveContext())
	fmt.Fprintf(&sb, "systemPromptMode: %s\n", p.EffectivePromptMode())
	if !p.InheritProjectContext {
		sb.WriteString("inheritProjectContext: false\n")
	}
	if p.InheritSkills {
		sb.WriteString("inheritSkills: true\n")
	}
	if p.MaxTurns > 0 {
		fmt.Fprintf(&sb, "maxTurns: %d\n", p.MaxTurns)
	}
	if p.Disabled {
		sb.WriteString("disabled: true\n")
	}
	sb.WriteString("---\n")
	body := strings.TrimSpace(p.SystemPrompt)
	if body != "" {
		sb.WriteString("\n")
		sb.WriteString(body)
		sb.WriteString("\n")
	}
	return sb.String()
}

func yamlQuoteSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func parseSubagentFrontmatter(raw string) (map[string]string, string) {
	out := map[string]string{}
	norm := strings.ReplaceAll(strings.TrimPrefix(raw, "\uFEFF"), "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	if !strings.HasPrefix(norm, "---\n") && norm != "---" {
		return out, strings.TrimSpace(norm)
	}
	endIdx := strings.Index(norm[3:], "\n---")
	if endIdx < 0 {
		return out, strings.TrimSpace(norm)
	}
	yamlBlock := norm[4 : 3+endIdx]
	rest := norm[3+endIdx+4:]
	if strings.HasPrefix(rest, "\n") {
		rest = rest[1:]
	}

	lines := strings.Split(yamlBlock, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := strings.TrimSpace(line[colon+1:])
		if val == "|" || val == "|-" || val == ">" || val == ">-" {
			folded := strings.HasPrefix(val, ">")
			var block []string
			baseIndent := -1
			for i+1 < len(lines) {
				next := lines[i+1]
				if strings.TrimSpace(next) == "" {
					block = append(block, "")
					i++
					continue
				}
				ind := countLeadingSpaces(next)
				if ind == 0 {
					break
				}
				if baseIndent < 0 {
					baseIndent = ind
				}
				cut := min(ind, baseIndent)
				block = append(block, next[cut:])
				i++
			}
			if folded {
				out[key] = strings.Join(block, " ")
			} else {
				out[key] = strings.Join(block, "\n")
			}
			continue
		}
		out[key] = unquoteYAMLScalar(val)
	}
	return out, strings.TrimSpace(rest)
}

func countLeadingSpaces(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			n++
		} else if s[i] == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

func unquoteYAMLScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		unq := s[1 : len(s)-1]
		if s[0] == '"' {
			unq = strings.ReplaceAll(unq, `\"`, `"`)
			unq = strings.ReplaceAll(unq, `\\`, `\`)
			unq = strings.ReplaceAll(unq, `\n`, "\n")
		} else {
			unq = strings.ReplaceAll(unq, `''`, `'`)
		}
		return unq
	}
	if idx := strings.Index(s, " #"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

func parseSubagentCSV(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "false" {
		return nil
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		t := strings.Trim(strings.TrimSpace(part), `"'`)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parseSubagentBool(raw string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "yes", "1":
		return true
	case "false", "no", "0":
		return false
	default:
		return def
	}
}
