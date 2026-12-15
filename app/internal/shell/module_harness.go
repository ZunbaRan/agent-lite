package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ==================== AGENT LITE MODULE HARNESS INTERFACE ====================
//
// Agent Lite Modules are developer-authored, pluggable vertical business
// extensions (similar to DeepSeek Harness extensions) — distinct from:
//   - Agent Plugins (standard prompt/skill/hook/MCP bundles)
//   - Apps (built-in utility mini-apps & AI-generated custom user apps)
//
// A developer Module combines full interactive UI with backend logic code,
// declared native actions, and a bundled read-only SKILL, mounting cleanly into:
//   1. Project Card Classification & Custom Project Workspace
//      (project category grouping on Projects page + custom project detail panel)
//   2. Module-Owned Dedicated Pages
//      (standalone interactive pages mounted into the Board with backend actions)
//   3. Tamper-Proof Agent Control Surface (`module_control`)
//      (Agent Lite can invoke declared native actions and summon module views,
//      while module code and `modules_data/` storage remain strictly tamper-proof.)
//
// Modules can be registered in-process (compiled Go AgentLiteModule) OR
// dynamically installed on disk under <DataDir>/modules/<id>/module.json with
// an optional SKILL.md and local HTTP backend endpoint for live action dispatch.

// Compile-time check that *Shell satisfies mcpserver.ModuleController.
var _ mcpserver.ModuleController = (*Shell)(nil)

// ModuleActionSpec declares one native backend operation exposed by a Module
// to Agent Lite via `module_control(action:"call", ...)`.
type ModuleActionSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	LLMPrompt   string `json:"llm_prompt,omitempty"`
	ParamsHint  string `json:"params_hint,omitempty"` // e.g. `{"title":"...","due":"2026-12-20"}`
	ReadOnly    bool   `json:"read_only,omitempty"`
}

// ModulePageSpec declares one standalone page owned by a developer Module.
type ModulePageSpec struct {
	ID         string         `json:"id"`
	Title      string         `json:"title"`
	Subtitle   string         `json:"subtitle,omitempty"`
	Icon       string         `json:"icon,omitempty"`
	Endpoint   string         `json:"endpoint,omitempty"` // optional backend HTTP path for manifest-backed pages
	RenderPage func(s *Shell) `json:"-"`                  // optional in-process Go UI renderer
}

// ModuleProjectCategory defines how a Module classifies & arranges project
// cards on the Projects page (影响「项目里的卡片分类排列」).
type ModuleProjectCategory struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	SortOrder   int    `json:"sort_order,omitempty"`
}

// ModuleActionResult is the structured payload returned by a Module backend action.
type ModuleActionResult struct {
	OK      bool           `json:"ok"`
	Message string         `json:"message,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
}

// AgentLiteModule is the canonical pluggable Harness interface for developers
// extending Agent Lite with vertical business pages and backend logic.
type AgentLiteModule struct {
	ID            string                  `json:"id"`
	Name          string                  `json:"name"`
	Version       string                  `json:"version"`
	Description   string                  `json:"description,omitempty"`
	Author        string                  `json:"author,omitempty"`
	Seed          string                  `json:"seed,omitempty"`
	BackendURL    string                  `json:"backend_url,omitempty"` // optional local HTTP backend (e.g. http://127.0.0.1:9100)
	SourcePath    string                  `json:"source_path,omitempty"` // directory on disk for dynamically installed modules
	Enabled       bool                    `json:"enabled"`
	Categories    []ModuleProjectCategory `json:"project_categories,omitempty"`
	Pages         []ModulePageSpec        `json:"pages,omitempty"`
	Actions       []ModuleActionSpec      `json:"actions,omitempty"`
	SkillName     string                  `json:"skill_name,omitempty"`
	SkillMarkdown string                  `json:"skill_markdown,omitempty"`

	// In-process Go developer hooks (nil for manifest/HTTP-backed disk modules).
	RenderProjectPanel func(s *Shell, p memory.ProjectMeta)                                                        `json:"-"`
	HandleAction       func(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) `json:"-"`
}

type moduleRegistryState struct {
	mu             sync.RWMutex
	modules        map[string]*AgentLiteModule
	order          []string
	loadedDir      string
	disabledIDs    map[string]bool
	syncedSkillIDs map[string]bool
	lastAction     map[string]string
	lastErr        map[string]string
}

var (
	modRegMu sync.Mutex
	modRegs  = map[*Shell]*moduleRegistryState{}

	builtinModMu            sync.Mutex
	builtinModuleInstallers []func(*Shell)
)

// registerBuiltinModuleInstaller registers a compiled-in module installer hook
// (typically from init() in a dedicated module_*.go file) so new vertical
// modules self-register with zero edits to module_harness.go.
func registerBuiltinModuleInstaller(fn func(*Shell)) {
	if fn == nil {
		return
	}
	builtinModMu.Lock()
	builtinModuleInstallers = append(builtinModuleInstallers, fn)
	builtinModMu.Unlock()
}

func (s *Shell) moduleRegistry() *moduleRegistryState {
	modRegMu.Lock()
	r, ok := modRegs[s]
	if ok {
		modRegMu.Unlock()
		return r
	}
	r = &moduleRegistryState{
		modules:        map[string]*AgentLiteModule{},
		disabledIDs:    map[string]bool{},
		syncedSkillIDs: map[string]bool{},
		lastAction:     map[string]string{},
		lastErr:        map[string]string{},
	}
	modRegs[s] = r
	modRegMu.Unlock()

	builtinModMu.Lock()
	installers := append(([]func(*Shell))(nil), builtinModuleInstallers...)
	builtinModMu.Unlock()
	for _, fn := range installers {
		fn(s)
	}
	r.ReloadFromDisk(s.modulesDir())
	s.syncModuleSkills()
	return r
}

func (s *Shell) moduleWorkspaceRoot() string {
	if s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		return filepath.Clean(s.mem.Root())
	}
	if strings.TrimSpace(s.agentDir) != "" {
		return filepath.Clean(filepath.Dir(s.agentDir))
	}
	return ""
}

func (s *Shell) modulesDir() string {
	root := s.moduleWorkspaceRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, "modules")
}

func (s *Shell) modulesDataRoot() string {
	root := s.moduleWorkspaceRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, "modules_data")
}

var modIDSafeRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func sanitizeModuleID(raw string) string {
	id := strings.TrimSpace(raw)
	id = modIDSafeRe.ReplaceAllString(id, "-")
	id = strings.Trim(id, "-_")
	if id == "" {
		return "default"
	}
	return id
}

// moduleDataDir returns the isolated persistent storage directory for a module
// (<memRoot>/modules_data/<modID>, or <agentDir>/../modules_data/<modID>
// fallback), automatically creating it on access.
func (s *Shell) moduleDataDir(modID string) string {
	root := s.modulesDataRoot()
	if root == "" {
		return ""
	}
	dir := filepath.Join(root, sanitizeModuleID(modID))
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// RegisterModule registers an in-process Go AgentLiteModule (developer SDK hook).
func (s *Shell) RegisterModule(mod AgentLiteModule) {
	if strings.TrimSpace(mod.ID) == "" {
		return
	}
	r := s.moduleRegistry()
	r.mu.Lock()
	cp := mod
	if !r.disabledIDs[cp.ID] {
		cp.Enabled = true
	}
	if _, exists := r.modules[cp.ID]; !exists {
		r.order = append(r.order, cp.ID)
	}
	r.modules[cp.ID] = &cp
	r.mu.Unlock()
	s.syncModuleSkills()
}

// ReloadFromDisk scans <DataDir>/modules/<id>/module.json (and optional
// <DataDir>/modules/<id>/SKILL.md) for dynamically installed developer modules
// without disturbing in-process Go modules.
func (r *moduleRegistryState) ReloadFromDisk(dir string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadedDir = dir
	// Drop previous disk-backed modules before rescanning.
	var keepOrder []string
	for _, id := range r.order {
		if m := r.modules[id]; m != nil && m.SourcePath == "" {
			keepOrder = append(keepOrder, id)
		} else {
			delete(r.modules, id)
		}
	}
	r.order = keepOrder
	if strings.TrimSpace(dir) == "" {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	loaded := 0
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		modDir := filepath.Join(dir, ent.Name())
		mPath := filepath.Join(modDir, "module.json")
		raw, err := os.ReadFile(mPath)
		if err != nil {
			continue
		}
		var mod AgentLiteModule
		if err := json.Unmarshal(raw, &mod); err != nil || strings.TrimSpace(mod.ID) == "" {
			continue
		}
		mod.SourcePath = modDir
		if strings.TrimSpace(mod.SkillMarkdown) == "" {
			if skRaw, skErr := os.ReadFile(filepath.Join(modDir, "SKILL.md")); skErr == nil {
				if trimmed := strings.TrimSpace(string(skRaw)); trimmed != "" {
					mod.SkillMarkdown = trimmed
				}
			}
		}
		if strings.TrimSpace(mod.SkillName) == "" && strings.TrimSpace(mod.SkillMarkdown) != "" {
			mod.SkillName = mod.ID
		}
		mod.Enabled = !r.disabledIDs[mod.ID]
		if _, exists := r.modules[mod.ID]; !exists {
			r.order = append(r.order, mod.ID)
		}
		cp := mod
		r.modules[mod.ID] = &cp
		loaded++
	}
	return loaded
}

func (r *moduleRegistryState) All() []AgentLiteModule {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]AgentLiteModule, 0, len(r.order))
	for _, id := range r.order {
		if m := r.modules[id]; m != nil {
			out = append(out, *m)
		}
	}
	return out
}

func (r *moduleRegistryState) Lookup(id string) (AgentLiteModule, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.modules[id]
	if !ok || m == nil || !m.Enabled {
		return AgentLiteModule{}, false
	}
	return *m, true
}

func (r *moduleRegistryState) SetEnabled(id string, enabled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if enabled {
		delete(r.disabledIDs, id)
	} else {
		r.disabledIDs[id] = true
	}
	if m := r.modules[id]; m != nil {
		m.Enabled = enabled
	}
}

// ActivePages returns all dedicated pages registered by currently enabled modules.
func (r *moduleRegistryState) ActivePages() []struct {
	Module AgentLiteModule
	Page   ModulePageSpec
} {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []struct {
		Module AgentLiteModule
		Page   ModulePageSpec
	}
	for _, id := range r.order {
		m := r.modules[id]
		if m == nil || !m.Enabled {
			continue
		}
		for _, pg := range m.Pages {
			out = append(out, struct {
				Module AgentLiteModule
				Page   ModulePageSpec
			}{Module: *m, Page: pg})
		}
	}
	return out
}

// ActiveProjectCategories returns all project card classification groups
// contributed by enabled modules.
func (r *moduleRegistryState) ActiveProjectCategories() []ModuleProjectCategory {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []ModuleProjectCategory
	for _, id := range r.order {
		m := r.modules[id]
		if m == nil || !m.Enabled {
			continue
		}
		out = append(out, m.Categories...)
	}
	slices.SortStableFunc(out, func(a, b ModuleProjectCategory) int {
		if a.SortOrder != b.SortOrder {
			if a.SortOrder < b.SortOrder {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func moduleSkillIDFor(m AgentLiteModule) string {
	if id := sysmgr.NormalizeSkillID(m.SkillName); id != "" {
		return id
	}
	if id := sysmgr.NormalizeSkillID(m.ID); id != "" {
		return id
	}
	return ""
}

func buildBundledModuleSkillMarkdown(m AgentLiteModule) string {
	body := strings.TrimSpace(m.SkillMarkdown)
	if body == "" && len(m.Actions) == 0 {
		return ""
	}
	var sb strings.Builder
	if body != "" {
		sb.WriteString(body)
	} else {
		fmt.Fprintf(&sb, "# %s (%s)\n\n", m.Name, m.ID)
		if m.Description != "" {
			sb.WriteString(m.Description + "\n")
		}
	}
	if len(m.Actions) > 0 && !strings.Contains(body, "## Native Actions") {
		sb.WriteString("\n\n## Native Actions (`module_control`)\n")
		for _, a := range m.Actions {
			mode := "write"
			if a.ReadOnly {
				mode = "read-only"
			}
			line := fmt.Sprintf("- `%s` (%s): %s", a.Name, mode, a.Description)
			if strings.TrimSpace(a.ParamsHint) != "" {
				line += " | params: `" + strings.TrimSpace(a.ParamsHint) + "`"
			}
			sb.WriteString(line + "\n")
		}
	}
	if !strings.Contains(body, "bundled-module-skill:") {
		fmt.Fprintf(&sb, "\n<!-- bundled-module-skill:%s (read-only; managed by Agent Lite Module Harness) -->\n", m.ID)
	}
	return strings.TrimSpace(sb.String())
}

// syncModuleSkills synchronizes bundled read-only skills from enabled modules
// into s.skStore so they appear in Extensions -> Skills and skill_read(), and
// cleans up skills from disabled/removed modules without touching user skills.
func (s *Shell) syncModuleSkills() {
	if s == nil || s.skStore == nil {
		return
	}
	r := s.moduleRegistry()
	mods := r.All()
	active := map[string]string{}
	for _, m := range mods {
		if !m.Enabled {
			continue
		}
		if strings.TrimSpace(m.SkillMarkdown) == "" && strings.TrimSpace(m.SkillName) == "" {
			continue
		}
		sid := moduleSkillIDFor(m)
		if sid == "" {
			continue
		}
		if content := buildBundledModuleSkillMarkdown(m); content != "" {
			active[sid] = content
		}
	}

	r.mu.Lock()
	if r.syncedSkillIDs == nil {
		r.syncedSkillIDs = map[string]bool{}
	}
	var toRemove []string
	for oldID := range r.syncedSkillIDs {
		if _, ok := active[oldID]; !ok {
			toRemove = append(toRemove, oldID)
			delete(r.syncedSkillIDs, oldID)
		}
	}
	for sid := range active {
		r.syncedSkillIDs[sid] = true
	}
	r.mu.Unlock()

	for _, oldID := range toRemove {
		_ = s.skStore.Delete(oldID)
	}
	for sid, content := range active {
		_, _ = s.skStore.Save(sid, content)
	}
}

func summarizeSkillBrief(md string) string {
	s := strings.ReplaceAll(md, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	start := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				start = i + 1
				break
			}
		}
	}
	for _, raw := range lines[start:] {
		l := strings.TrimSpace(raw)
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "<!--") {
			continue
		}
		l = strings.TrimPrefix(l, "- ")
		if r := []rune(l); len(r) > 140 {
			return string(r[:140]) + "…"
		}
		return l
	}
	return ""
}

// ListModules implements mcpserver.ModuleController.
func (s *Shell) ListModules() []mcpserver.ModuleSummary {
	mods := s.moduleRegistry().All()
	out := make([]mcpserver.ModuleSummary, 0, len(mods))
	for _, m := range mods {
		if !m.Enabled {
			continue
		}
		sm := mcpserver.ModuleSummary{
			ID:          m.ID,
			Name:        m.Name,
			Version:     m.Version,
			Description: m.Description,
			SkillName:   m.SkillName,
			SkillBrief:  summarizeSkillBrief(m.SkillMarkdown),
		}
		if sm.SkillName == "" && strings.TrimSpace(m.SkillMarkdown) != "" {
			sm.SkillName = m.ID
		}
		for _, c := range m.Categories {
			sm.Categories = append(sm.Categories, mcpserver.ModuleCategoryInfo{
				ID:          c.ID,
				Label:       c.Label,
				Description: c.Description,
			})
		}
		for _, p := range m.Pages {
			sm.Pages = append(sm.Pages, mcpserver.ModulePageInfo{
				ID:       p.ID,
				Title:    p.Title,
				Subtitle: p.Subtitle,
			})
		}
		for _, a := range m.Actions {
			sm.Actions = append(sm.Actions, mcpserver.ModuleActionInfo{
				Name:        a.Name,
				Description: a.Description,
				ParamsHint:  a.ParamsHint,
				ReadOnly:    a.ReadOnly,
			})
		}
		out = append(out, sm)
	}
	return out
}

func validateDeclaredModuleAction(mod AgentLiteModule, operation string) error {
	if len(mod.Actions) == 0 {
		return nil
	}
	allowed := make([]string, 0, len(mod.Actions))
	for _, a := range mod.Actions {
		allowed = append(allowed, a.Name)
		if a.Name == operation {
			return nil
		}
	}
	return fmt.Errorf("module %q does not declare action %q (allowed: %s)", mod.ID, operation, strings.Join(allowed, ", "))
}

// CallModuleAction implements mcpserver.ModuleController, enforcing declared
// action whitelists whenever a module declares Actions.
func (s *Shell) CallModuleAction(ctx context.Context, modID, operation string, payload map[string]any) (mcpserver.ModuleActionOutput, error) {
	modID = strings.TrimSpace(modID)
	operation = strings.TrimSpace(operation)
	if modID == "" || operation == "" {
		return mcpserver.ModuleActionOutput{}, fmt.Errorf("module_id and operation are required")
	}
	mod, ok := s.moduleRegistry().Lookup(modID)
	if !ok {
		return mcpserver.ModuleActionOutput{}, fmt.Errorf("module %q not found or disabled", modID)
	}
	if err := validateDeclaredModuleAction(mod, operation); err != nil {
		return mcpserver.ModuleActionOutput{}, err
	}
	res, err := s.InvokeModuleAction(ctx, modID, operation, payload)
	if err != nil {
		return mcpserver.ModuleActionOutput{}, err
	}
	s.runOnUI(func() {
		s.invalidate()
	})
	return mcpserver.ModuleActionOutput{
		OK:      res.OK,
		Message: res.Message,
		Data:    res.Data,
	}, nil
}

// OpenModulePage implements mcpserver.ModuleController, switching the desktop
// Board to cViewModulePage on the UI thread and opening Console if needed.
func (s *Shell) OpenModulePage(modID, pageID string) error {
	modID = strings.TrimSpace(modID)
	pageID = strings.TrimSpace(pageID)
	mod, ok := s.moduleRegistry().Lookup(modID)
	if !ok {
		return fmt.Errorf("module %q not found or disabled", modID)
	}
	if len(mod.Pages) == 0 {
		return fmt.Errorf("module %q has no dedicated pages", modID)
	}
	targetPageID := ""
	if pageID == "" {
		targetPageID = mod.Pages[0].ID
	} else {
		for _, pg := range mod.Pages {
			if pg.ID == pageID {
				targetPageID = pg.ID
				break
			}
		}
		if targetPageID == "" {
			return fmt.Errorf("module %q has no page %q", modID, pageID)
		}
	}
	s.runOnUI(func() {
		s.ensureConsoleState()
		// Always show/raise Console when Agent explicitly summons a module page.
		s.ShowConsole("module_control")
		s.console.activeModuleID = mod.ID
		s.console.activeModulePageID = targetPageID
		s.consoleSwitchView(cViewModulePage)
	})
	return nil
}

// OpenModuleProject implements mcpserver.ModuleController, switching the desktop
// Board to cViewProjectDetail for projectID on the UI thread.
func (s *Shell) OpenModuleProject(projectID string) error {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return fmt.Errorf("project_id is required")
	}
	if s.mem != nil {
		if _, err := s.mem.GetProject(projectID); err != nil {
			return fmt.Errorf("project %q not found: %w", projectID, err)
		}
	}
	s.runOnUI(func() {
		s.ensureConsoleState()
		// Always show/raise Console when Agent explicitly summons a project.
		s.ShowConsole("module_control")
		s.console.activeProjectID = projectID
		s.consoleSwitchView(cViewProjectDetail)
	})
	return nil
}

// ModuleSkillPromptSnippet implements mcpserver.ModuleController, returning a
// concise read-only summary of enabled modules' bundled skills and declared
// actions so Agent Lite knows how to control them via module_control.
func (s *Shell) ModuleSkillPromptSnippet() string {
	mods := s.moduleRegistry().All()
	var enabled []AgentLiteModule
	for _, m := range mods {
		if m.Enabled {
			enabled = append(enabled, m)
		}
	}
	if len(enabled) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Installed Agent Lite Modules (control ONLY via tool_search(\"module_control\"); NEVER edit module code or modules_data/ files directly):\n")
	for _, m := range enabled {
		fmt.Fprintf(&sb, "### %s (module_id: `%s`", m.Name, m.ID)
		if m.Version != "" {
			fmt.Fprintf(&sb, ", v%s", m.Version)
		}
		sb.WriteString(")\n")
		if skName := moduleSkillIDFor(m); skName != "" && strings.TrimSpace(m.SkillMarkdown) != "" {
			fmt.Fprintf(&sb, "- Bundled Skill (read-only): `%s`\n", skName)
		}
		if len(m.Categories) > 0 {
			var cats []string
			for _, c := range m.Categories {
				cats = append(cats, fmt.Sprintf("`%s` (%s)", c.ID, c.Label))
			}
			fmt.Fprintf(&sb, "- Project Categories: %s\n", strings.Join(cats, ", "))
		}
		if len(m.Pages) > 0 {
			var pages []string
			for _, p := range m.Pages {
				pages = append(pages, fmt.Sprintf("`%s` (%s)", p.ID, p.Title))
			}
			fmt.Fprintf(&sb, "- Board Pages: %s\n", strings.Join(pages, ", "))
		}
		if len(m.Actions) > 0 {
			sb.WriteString("- Declared Actions:\n")
			for _, a := range m.Actions {
				mode := "write"
				if a.ReadOnly {
					mode = "read-only"
				}
				fmt.Fprintf(&sb, "  - `%s` [%s]: %s", a.Name, mode, a.Description)
				if strings.TrimSpace(a.ParamsHint) != "" {
					fmt.Fprintf(&sb, " (params: %s)", strings.TrimSpace(a.ParamsHint))
				}
				sb.WriteString("\n")
			}
		}
		if md := strings.TrimSpace(m.SkillMarkdown); md != "" {
			if r := []rune(md); len(r) > 1200 {
				md = string(r[:1200]) + "\n…(truncated; call skill_read for full bundled skill)"
			}
			sb.WriteString("- Skill Guide:\n")
			sb.WriteString(md)
			sb.WriteString("\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

// ==================== TAMPER-PROOF MODULE SANDBOX GUARD ====================

const moduleTamperGuardReason = `Tamper-proof module sandbox: direct modification of module code or module data files is forbidden. Use module_control(action:"call", ...) to interact with installed modules via their native API.`

var (
	moduleBashTargetRe = regexp.MustCompile(`(?i)(?:^|[\s"'=/(:;])(?:\./|\.\./)*modules(?:_data)?(?:/|[\s"'&|;)]|$)`)
	moduleBashRedirRe  = regexp.MustCompile(`(?:^|[^0-9])(?:[0-9&])?>{1,2}\|?\s*([^\s;&|]+)`)
	moduleBashSegRe    = regexp.MustCompile(`\s*(?:&&|\|\||[;|\n])\s*`)
)

var moduleTamperWriteTools = map[string]bool{
	"write":                true,
	"write_file":           true,
	"edit":                 true,
	"edit_file":            true,
	"patch":                true,
	"replace_file_content": true,
	"multi_edit":           true,
	"delete_file":          true,
	"remove_file":          true,
	"unlink":               true,
	"rm":                   true,
	"mv":                   true,
	"move_file":            true,
	"rename_file":          true,
	"mkdir":                true,
	"create_file":          true,
	"append_file":          true,
	"copy_file":            true,
}

var moduleTamperBashTools = map[string]bool{
	"bash":        true,
	"shell":       true,
	"exec":        true,
	"run_command": true,
	"terminal":    true,
}

var moduleReadOnlyBashCmds = map[string]bool{
	"ls": true, "ll": true, "la": true, "cat": true, "head": true, "tail": true,
	"wc": true, "stat": true, "file": true, "grep": true, "egrep": true, "fgrep": true,
	"rg": true, "jq": true, "sort": true, "uniq": true, "cut": true, "tr": true,
	"pwd": true, "echo": true, "printf": true, "tree": true, "shasum": true,
	"sha256sum": true, "md5": true, "md5sum": true, "diff": true, "cmp": true,
	"realpath": true, "readlink": true, "basename": true, "dirname": true,
	"find": true, "true": true, "false": true, "test": true,
}

// CheckModuleTamperGuard enforces the strict tamper-proof module sandbox across
// every session tool call: Agent Lite may only interact with installed modules
// via `module_control` (declared native actions & opening pages/projects), never
// by directly writing, editing, deleting, or mutating `modules/` or
// `modules_data/` files.
func (s *Shell) CheckModuleTamperGuard(toolName string, input map[string]any) (block bool, reason string) {
	tool := strings.ToLower(strings.TrimSpace(toolName))
	tool = strings.TrimPrefix(tool, "mcp__lite__")
	tool = strings.TrimPrefix(tool, "mcp__studio__")
	tool = strings.TrimPrefix(tool, "mcp__worker__")
	if tool == "" || tool == "module_control" {
		return false, ""
	}

	protectedRoots := s.protectedModuleRoots()

	if moduleTamperWriteTools[tool] {
		for _, p := range collectToolInputPaths(input) {
			if s.isProtectedModulePath(p, protectedRoots) {
				return true, moduleTamperGuardReason
			}
		}
		return false, ""
	}

	if moduleTamperBashTools[tool] {
		cmd := extractModuleToolString(input, "command", "cmd", "script")
		if cmd == "" {
			return false, ""
		}
		if !bashReferencesProtectedModule(cmd, protectedRoots) {
			return false, ""
		}
		if !isStrictReadOnlyModuleBash(cmd) {
			return true, moduleTamperGuardReason
		}
	}

	if tool == "subagent" {
		for _, p := range collectToolInputPaths(input) {
			if s.isProtectedModulePath(p, protectedRoots) {
				return true, moduleTamperGuardReason
			}
		}
	}

	return false, ""
}

func (s *Shell) protectedModuleRoots() []string {
	var roots []string
	addRoot := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		roots = append(roots, clean)
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" && resolved != clean {
			roots = append(roots, filepath.Clean(resolved))
		} else if parent := filepath.Dir(clean); parent != clean {
			if pRes, err := filepath.EvalSymlinks(parent); err == nil && pRes != "" {
				alt := filepath.Join(pRes, filepath.Base(clean))
				if alt != clean {
					roots = append(roots, filepath.Clean(alt))
				}
			}
		}
	}
	if s != nil {
		addRoot(s.modulesDir())
		addRoot(s.modulesDataRoot())
	}
	return roots
}

func (s *Shell) isProtectedModulePath(raw string, protectedRoots []string) bool {
	p := strings.TrimSpace(strings.Trim(raw, `"'`))
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, p[2:])
		}
	}
	cleanRaw := filepath.ToSlash(filepath.Clean(p))
	for _, seg := range strings.Split(cleanRaw, "/") {
		if seg == "modules" || seg == "modules_data" {
			return true
		}
	}

	var candidates []string
	if filepath.IsAbs(p) {
		candidates = append(candidates, filepath.Clean(p))
	} else {
		if s != nil {
			if ws := s.moduleWorkspaceRoot(); ws != "" {
				candidates = append(candidates, filepath.Clean(filepath.Join(ws, p)))
			}
		}
		if abs, err := filepath.Abs(p); err == nil {
			candidates = append(candidates, filepath.Clean(abs))
		}
	}
	for _, c := range candidates {
		if resolved, err := filepath.EvalSymlinks(c); err == nil && resolved != "" {
			candidates = append(candidates, filepath.Clean(resolved))
		} else if parent := filepath.Dir(c); parent != c {
			if pRes, err := filepath.EvalSymlinks(parent); err == nil && pRes != "" {
				candidates = append(candidates, filepath.Clean(filepath.Join(pRes, filepath.Base(c))))
			}
		}
	}
	for _, cand := range candidates {
		candSlash := filepath.ToSlash(cand)
		for _, root := range protectedRoots {
			rootSlash := filepath.ToSlash(root)
			if candSlash == rootSlash || strings.HasPrefix(candSlash, rootSlash+"/") {
				return true
			}
		}
	}
	return false
}

func collectToolInputPaths(input map[string]any) []string {
	if len(input) == 0 {
		return nil
	}
	keys := []string{
		"path", "file_path", "filePath", "target_file", "target",
		"dest", "destination", "to", "from", "source", "src",
		"dir", "directory", "old_path", "new_path", "file",
	}
	var out []string
	for _, k := range keys {
		if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	// Also inspect nested slices (e.g. multi-file edits).
	for _, listKey := range []string{"files", "paths", "edits"} {
		switch arr := input[listKey].(type) {
		case []any:
			for _, item := range arr {
				switch iv := item.(type) {
				case string:
					if strings.TrimSpace(iv) != "" {
						out = append(out, iv)
					}
				case map[string]any:
					out = append(out, collectToolInputPaths(iv)...)
				}
			}
		case []string:
			for _, iv := range arr {
				if strings.TrimSpace(iv) != "" {
					out = append(out, iv)
				}
			}
		}
	}
	return out
}

func extractModuleToolString(input map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func bashReferencesProtectedModule(cmd string, protectedRoots []string) bool {
	if moduleBashTargetRe.MatchString(cmd) {
		return true
	}
	cmdSlash := filepath.ToSlash(cmd)
	for _, root := range protectedRoots {
		if root == "" {
			continue
		}
		if strings.Contains(cmdSlash, filepath.ToSlash(root)) {
			return true
		}
	}
	return false
}

func isStrictReadOnlyModuleBash(cmd string) bool {
	// Reject command substitution or heredocs immediately (fail-closed).
	if strings.Contains(cmd, "$(") || strings.Contains(cmd, "`") || strings.Contains(cmd, "<<") {
		return false
	}
	// Reject any output redirection except to /dev/null or fd duplication (&1/&2).
	for _, m := range moduleBashRedirRe.FindAllStringSubmatch(cmd, -1) {
		target := strings.Trim(m[1], `"'`)
		if target == "" || target == "/dev/null" || strings.HasPrefix(target, "&") {
			continue
		}
		return false
	}
	segs := moduleBashSegRe.Split(strings.TrimSpace(cmd), -1)
	if len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		// Skip leading VAR=val env assignments.
		idx := 0
		for idx < len(fields) && strings.Contains(fields[idx], "=") && !strings.HasPrefix(fields[idx], "-") {
			idx++
		}
		if idx >= len(fields) {
			return false
		}
		bin := filepath.Base(strings.Trim(fields[idx], `"'`))
		bin = strings.ToLower(bin)
		if !moduleReadOnlyBashCmds[bin] {
			return false
		}
		// Guard mutating flags on find.
		if bin == "find" {
			for _, arg := range fields[idx+1:] {
				low := strings.ToLower(arg)
				if low == "-delete" || low == "-exec" || low == "-execdir" || low == "-ok" || low == "-okdir" {
					return false
				}
			}
		}
	}
	return true
}

// InvokeModuleAction dispatches a backend action to either an in-process Go
// AgentLiteModule handler or the module's local HTTP BackendURL.
func (s *Shell) InvokeModuleAction(ctx context.Context, modID, action string, payload map[string]any) (ModuleActionResult, error) {
	mod, ok := s.moduleRegistry().Lookup(modID)
	if !ok {
		return ModuleActionResult{}, fmt.Errorf("module %q not found or disabled", modID)
	}
	if err := validateDeclaredModuleAction(mod, action); err != nil {
		return ModuleActionResult{}, err
	}
	if mod.HandleAction != nil {
		return mod.HandleAction(ctx, action, payload)
	}
	for _, spec := range mod.Actions {
		if spec.Name == action && spec.LLMPrompt != "" {
			input, _ := payload["text"].(string)
			reply, err := s.CallPluginLLM(ctx, mod.ID, spec.LLMPrompt, input, 512)
			if err != nil {
				return ModuleActionResult{}, err
			}
			return ModuleActionResult{OK: true, Message: reply, Data: map[string]any{"text": reply}}, nil
		}
	}
	if strings.TrimSpace(mod.BackendURL) != "" {
		url := strings.TrimRight(mod.BackendURL, "/") + "/actions/" + strings.TrimPrefix(action, "/")
		body, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return ModuleActionResult{}, err
		}
		req.Header.Set("Content-Type", "application/json")
		client := &http.Client{Timeout: 8 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return ModuleActionResult{}, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		var out ModuleActionResult
		if err := json.Unmarshal(raw, &out); err != nil {
			return ModuleActionResult{OK: resp.StatusCode < 300, Message: strings.TrimSpace(string(raw))}, nil
		}
		return out, nil
	}
	return ModuleActionResult{}, fmt.Errorf("module %q has no backend handler configured", modID)
}

// consoleModulePageView renders a developer Module's dedicated Board page
// (cViewModulePage).
func (s *Shell) consoleModulePageView() {
	reg := s.moduleRegistry()
	modID := strings.TrimSpace(s.console.activeModuleID)
	pageID := strings.TrimSpace(s.console.activeModulePageID)
	mod, ok := reg.Lookup(modID)
	if !ok {
		s.consoleSwitchView(cViewExtensions)
		return
	}
	var page ModulePageSpec
	found := false
	for _, pg := range mod.Pages {
		if pg.ID == pageID || (pageID == "" && !found) {
			page = pg
			found = true
			break
		}
	}
	if !found {
		s.consoleSwitchView(cViewExtensions)
		return
	}

	s.consolePage("c-mod-page-"+mod.ID+"-"+page.ID, page.Title,
		fmt.Sprintf("%s · %s", mod.Name, page.Subtitle),
		func() {
			s.consoleQuietBtn("mod-pg-back", s.tr("← 返回扩展", "← Extensions"), func() {
				s.consoleSwitchView(cViewExtensions)
			})
		},
		func() {
			if page.RenderPage != nil {
				page.RenderPage(s)
				return
			}
			// Manifest / HTTP backend-backed module page host
			s.consoleCard("c-mod-pg-host", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Icon(lucide.Blocks()).Style(style.FontSize(16), style.TextColor(s.consoleAccent().Primary))
					ui.Text(page.Title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
					s.consolePill("v"+mod.Version, theme.SurfaceContainer, theme.Ink2)
				})
				if page.Subtitle != "" {
					ui.Text(page.Subtitle).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
				}
				if strings.TrimSpace(mod.BackendURL) != "" {
					ui.Text(fmt.Sprintf(s.tr("模块后端服务：%s%s", "Module backend: %s%s"), mod.BackendURL, page.Endpoint)).Style(
						style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3),
					)
				}
				reg.mu.RLock()
				lastMsg := reg.lastAction[mod.ID+":"+page.ID]
				lastErr := reg.lastErr[mod.ID+":"+page.ID]
				reg.mu.RUnlock()
				if lastErr != "" {
					ui.Text(lastErr).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
				} else if lastMsg != "" {
					ui.Box().Style(style.Padding(10, 12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
						ui.Text(lastMsg).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink2))
					})
				}
			})
		},
	)
}
