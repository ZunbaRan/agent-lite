package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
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

	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/modules"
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

// Compile-time checks that *Shell satisfies mcpserver.ModuleController and ModuleSkillProvider.
var (
	_ mcpserver.ModuleController    = (*Shell)(nil)
	_ mcpserver.ModuleSkillProvider = (*Shell)(nil)
)

// ProjectPanelViewSpec describes a module-contributed project detail panel.
type ProjectPanelViewSpec = modules.ProjectPanelSpec

// ModuleActionSpec declares one native backend operation exposed by a Module
// to Agent Lite via `module_control(action:"call", ...)`.
type ModuleActionSpec struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	Handler       string `json:"handler,omitempty"` // "native" | "llm" | "sidecar" | "storage"
	LLMPrompt     string `json:"llm_prompt,omitempty"`
	ParamsHint    string `json:"params_hint,omitempty"` // e.g. `{"title":"...","due":"2026-12-20"}`
	ReadOnly      bool   `json:"read_only,omitempty"`
	ExposeToAgent bool   `json:"expose_to_agent,omitempty"`
}

// ModulePageSpec declares one standalone page owned by a developer Module.
type ModulePageSpec struct {
	ID             string         `json:"id"`
	Title          string         `json:"title"`
	Subtitle       string         `json:"subtitle,omitempty"`
	Icon           string         `json:"icon,omitempty"`
	Entry          string         `json:"entry,omitempty"`    // relative web entry (e.g. web/index.html) for dynamic WebView modules
	Endpoint       string         `json:"endpoint,omitempty"` // optional backend HTTP path for manifest-backed pages
	Board          bool           `json:"board,omitempty"`
	FullBleed      bool           `json:"full_bleed,omitempty"`
	SurfaceEnabled bool           `json:"surface_enabled,omitempty"`
	SurfaceWidth   int            `json:"surface_width,omitempty"`
	SurfaceHeight  int            `json:"surface_height,omitempty"`
	RenderPage     func(s *Shell) `json:"-"` // optional in-process Go UI renderer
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
	ID             string                  `json:"id"`
	Name           string                  `json:"name"`
	Version        string                  `json:"version"`
	Description    string                  `json:"description,omitempty"`
	Author         string                  `json:"author,omitempty"`
	Seed           string                  `json:"seed,omitempty"`
	BackendURL     string                  `json:"backend_url,omitempty"` // optional local HTTP backend (loopback only)
	Backend        modules.BackendSpec     `json:"backend,omitzero"`      // v2 backend spec (e.g. sidecar)
	SourcePath     string                  `json:"source_path,omitempty"` // directory on disk for dynamically installed modules
	SourceKind     string                  `json:"source_kind,omitempty"` // "marketplace" | "local_zip" | "local_dir" | ""
	TrustLevel     string                  `json:"trust_level,omitempty"` // "official" | "signed" | "unsigned"
	Builtin        bool                    `json:"builtin,omitempty"`
	Generation     uint64                  `json:"generation,omitempty"`
	PendingRestart bool                    `json:"pending_restart,omitempty"`
	PendingVersion string                  `json:"pending_version,omitempty"`
	Enabled        bool                    `json:"enabled"`
	Categories     []ModuleProjectCategory `json:"project_categories,omitempty"`
	Pages          []ModulePageSpec        `json:"pages,omitempty"`
	ProjectPanels  []ProjectPanelViewSpec  `json:"project_panels,omitempty"`
	Actions        []ModuleActionSpec      `json:"actions,omitempty"`
	Permissions    modules.PermissionsSpec `json:"permissions,omitzero"`
	SkillName      string                  `json:"skill_name,omitempty"`
	SkillMarkdown  string                  `json:"skill_markdown,omitempty"`

	// In-process Go developer hooks (nil for manifest/WebView/HTTP-backed disk modules).
	RenderProjectPanel func(s *Shell, p memory.ProjectMeta)                                                        `json:"-"`
	HandleAction       func(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) `json:"-"`
}

type moduleRegistryState struct {
	mu             sync.RWMutex
	owner          *Shell
	modules        map[string]*AgentLiteModule
	builtinIDs     map[string]bool
	order          []string
	loadedDir      string
	genCounter     uint64
	disabledIDs    map[string]bool
	syncedSkillIDs map[string]bool
	lastAction     map[string]string
	lastErr        map[string]string
}

var (
	modRegMu sync.Mutex
	modRegs  = map[*Shell]*moduleRegistryState{}

	builtinModMu              sync.Mutex
	builtinModuleInstallers   []func(*Shell)
	installedModuleEnhancers  = map[string]func(*Shell, *AgentLiteModule){}
)

// registerInstalledModuleEnhancer binds an optional in-process native Go
// enhancer to an installable disk module ID (e.g. `strict-office`), keeping the
// base binary 100% free of heavy external assets until the `.almod` is installed.
func registerInstalledModuleEnhancer(modID string, fn func(*Shell, *AgentLiteModule)) {
	if strings.TrimSpace(modID) == "" || fn == nil {
		return
	}
	builtinModMu.Lock()
	installedModuleEnhancers[strings.TrimSpace(modID)] = fn
	builtinModMu.Unlock()
}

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
		owner:          s,
		modules:        map[string]*AgentLiteModule{},
		builtinIDs:     map[string]bool{},
		disabledIDs:    map[string]bool{},
		syncedSkillIDs: map[string]bool{},
		lastAction:     map[string]string{},
		lastErr:        map[string]string{},
	}
	modRegs[s] = r
	modRegMu.Unlock()

	// Restore persisted disabled flags before registering builtins & disk modules.
	if modDir := s.modulesDir(); modDir != "" {
		st := modules.NewStateStore(modDir)
		if recs, err := st.ListInstalled(); err == nil {
			r.mu.Lock()
			for id, rec := range recs {
				if !rec.Enabled {
					r.disabledIDs[id] = true
				}
			}
			r.mu.Unlock()
		}
	}

	builtinModMu.Lock()
	installers := append(([]func(*Shell))(nil), builtinModuleInstallers...)
	builtinModMu.Unlock()
	for _, fn := range installers {
		fn(s)
	}
	// Activate any pending_restart module upgrades on startup before scanning disk.
	if modDir := s.modulesDir(); modDir != "" {
		st := modules.NewStateStore(modDir)
		inst := modules.NewInstaller(modDir, s.modulesDataRoot(), control.AppVersion, s.builtinModuleIDSet(), st)
		_, _ = inst.ActivatePending()
	}
	r.ReloadFromDisk(s.modulesDir())
	s.syncModuleSkills()
	return r
}

func (s *Shell) builtinModuleIDSet() map[string]bool {
	out := map[string]bool{}
	modRegMu.Lock()
	r := modRegs[s]
	modRegMu.Unlock()
	if r == nil {
		return out
	}
	r.mu.RLock()
	for id := range r.builtinIDs {
		out[id] = true
	}
	for id, m := range r.modules {
		if m != nil && m.SourcePath == "" {
			out[id] = true
		}
	}
	r.mu.RUnlock()
	return out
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
	cp.Builtin = true
	r.builtinIDs[cp.ID] = true
	if !r.disabledIDs[cp.ID] {
		cp.Enabled = true
	} else {
		cp.Enabled = false
	}
	if _, exists := r.modules[cp.ID]; !exists {
		r.order = append(r.order, cp.ID)
	}
	r.modules[cp.ID] = &cp
	r.mu.Unlock()
	s.syncModuleSkills()
}

// ReloadFromDisk scans <DataDir>/modules/ using the v2/v1 modules.Installer
// outside the registry write lock, rejects any disk module colliding with a
// built-in ID, and publishes the refreshed snapshot atomically.
func (r *moduleRegistryState) ReloadFromDisk(dir string) int {
	// Snapshot builtin IDs and disabled overrides without holding write lock during disk I/O.
	r.mu.RLock()
	builtinSet := make(map[string]bool, len(r.builtinIDs)+len(r.modules))
	for id := range r.builtinIDs {
		builtinSet[id] = true
	}
	for id, m := range r.modules {
		if m != nil && m.SourcePath == "" {
			builtinSet[id] = true
		}
	}
	owner := r.owner
	r.mu.RUnlock()

	var dataRoot string
	if owner != nil {
		dataRoot = owner.modulesDataRoot()
	}

	var scanned []AgentLiteModule
	if strings.TrimSpace(dir) != "" {
		st := modules.NewStateStore(dir)
		inst := modules.NewInstaller(dir, dataRoot, control.AppVersion, builtinSet, st)
		installed, err := inst.LoadInstalled()
		if err == nil {
			for _, im := range installed {
				if builtinSet[im.Manifest.ID] {
					continue
				}
				scanned = append(scanned, convertInstalledModule(im))
			}
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadedDir = dir
	r.genCounter++
	gen := r.genCounter

	var keepOrder []string
	for _, id := range r.order {
		if m := r.modules[id]; m != nil && m.SourcePath == "" {
			keepOrder = append(keepOrder, id)
		} else {
			delete(r.modules, id)
		}
	}
	r.order = keepOrder

	loaded := 0
	for i := range scanned {
		mod := scanned[i]
		if r.builtinIDs[mod.ID] {
			continue
		}
		if existing := r.modules[mod.ID]; existing != nil && existing.SourcePath == "" {
			continue
		}
		mod.Generation = gen
		if r.disabledIDs[mod.ID] {
			mod.Enabled = false
		}
		builtinModMu.Lock()
		enh := installedModuleEnhancers[mod.ID]
		builtinModMu.Unlock()
		if enh != nil && owner != nil {
			enh(owner, &mod)
		}
		if _, exists := r.modules[mod.ID]; !exists {
			r.order = append(r.order, mod.ID)
		}
		cp := mod
		r.modules[mod.ID] = &cp
		loaded++
	}
	return loaded
}

func convertInstalledModule(im modules.InstalledModule) AgentLiteModule {
	m := im.Manifest
	mod := AgentLiteModule{
		ID:             m.ID,
		Name:           m.Name,
		Version:        m.Version,
		Description:    m.Description,
		Author:         m.Author,
		Seed:           m.Seed,
		BackendURL:     m.Backend.URL,
		Backend:        m.Backend,
		SourcePath:     im.Dir,
		SourceKind:     im.Record.SourceKind,
		TrustLevel:     im.Record.TrustLevel,
		PendingRestart: im.Record.PendingRestart,
		PendingVersion: im.Record.PendingVersion,
		Enabled:        im.Record.Enabled,
		Permissions:    m.Permissions,
		SkillName:      m.Skill.Name,
		SkillMarkdown:  m.SkillMarkdown,
	}
	if strings.TrimSpace(mod.SkillMarkdown) == "" {
		skillRel := strings.TrimSpace(m.Skill.Entry)
		if skillRel == "" {
			skillRel = "SKILL.md"
		}
		if !filepath.IsAbs(skillRel) && !strings.Contains(skillRel, "..") {
			if skRaw, err := os.ReadFile(filepath.Join(im.Dir, filepath.FromSlash(skillRel))); err == nil {
				if trimmed := strings.TrimSpace(string(skRaw)); trimmed != "" {
					mod.SkillMarkdown = trimmed
				}
			}
		}
	}
	if strings.TrimSpace(mod.SkillName) == "" && strings.TrimSpace(mod.SkillMarkdown) != "" {
		mod.SkillName = mod.ID
	}
	for _, c := range m.Categories {
		catID := c.ID
		if m.SchemaVersion >= 2 {
			catID = modules.NamespacedCategoryID(m.ID, c.ID)
		}
		mod.Categories = append(mod.Categories, ModuleProjectCategory{
			ID:          catID,
			Label:       c.Label,
			Description: c.Description,
			SortOrder:   c.SortOrder,
		})
	}
	for _, p := range m.Pages {
		mod.Pages = append(mod.Pages, ModulePageSpec{
			ID:             p.ID,
			Title:          p.Title,
			Subtitle:       p.Subtitle,
			Icon:           p.Icon,
			Entry:          p.Entry,
			Endpoint:       p.Endpoint,
			Board:          p.Board,
			SurfaceEnabled: p.Surface.Enabled,
			SurfaceWidth:   p.Surface.Width,
			SurfaceHeight:  p.Surface.Height,
		})
	}
	for _, pp := range m.ProjectPanels {
		cp := pp
		if m.SchemaVersion >= 2 {
			nsCats := make([]string, 0, len(pp.Categories))
			for _, cid := range pp.Categories {
				nsCats = append(nsCats, modules.NamespacedCategoryID(m.ID, cid))
			}
			cp.Categories = nsCats
		}
		mod.ProjectPanels = append(mod.ProjectPanels, cp)
	}
	for _, a := range m.Actions {
		mod.Actions = append(mod.Actions, ModuleActionSpec{
			Name:          a.Name,
			Description:   a.Description,
			Handler:       a.Handler,
			LLMPrompt:     a.LLMPrompt,
			ParamsHint:    a.ParamsHint,
			ReadOnly:      a.ReadOnly,
			ExposeToAgent: a.ExposeToAgent,
		})
	}
	return mod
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
	if enabled {
		delete(r.disabledIDs, id)
	} else {
		r.disabledIDs[id] = true
	}
	if m := r.modules[id]; m != nil {
		m.Enabled = enabled
	}
	loadedDir := r.loadedDir
	owner := r.owner
	r.mu.Unlock()

	// Persist enabled/disabled state so restarts remember user choice.
	if loadedDir == "" && owner != nil {
		loadedDir = owner.modulesDir()
	}
	if loadedDir != "" {
		st := modules.NewStateStore(loadedDir)
		_ = st.SetEnabled(id, enabled)
	}
	// Immediately revoke Gateway tokens, stop Sidecar & destroy live WebViews when disabled.
	if !enabled && owner != nil {
		if rt := owner.moduleRuntime(); rt != nil && rt.tokens != nil {
			rt.tokens.RevokeModule(id)
		}
		owner.stopModuleSidecar(id)
		owner.destroyModuleWebViews(id)
		if id == strictOfficeModuleID {
			owner.closeStrictOffice()
		}
		if id == artifactBuilderModuleID {
			owner.closeArtifactBuilder()
		}
		if id == readexModuleID {
			owner.closeReadex()
		}
	}
}

// ResolveProjectPanel finds an enabled module's declarative WebView panel
// registered for a given project kind/category.
func (r *moduleRegistryState) ResolveProjectPanel(kind string) (AgentLiteModule, ProjectPanelViewSpec, bool) {
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return AgentLiteModule{}, ProjectPanelViewSpec{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, id := range r.order {
		m := r.modules[id]
		if m == nil || !m.Enabled {
			continue
		}
		for _, pp := range m.ProjectPanels {
			if strings.TrimSpace(pp.Entry) == "" {
				continue
			}
			for _, cat := range pp.Categories {
				if cat == kind || modules.NamespacedCategoryID(m.ID, cat) == kind {
					return *m, pp, true
				}
			}
		}
	}
	return AgentLiteModule{}, ProjectPanelViewSpec{}, false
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
// into s.skStore only when no non-bundled user skill owns that ID, and cleans
// up skills from disabled/removed modules without ever touching user skills.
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
		// Never overwrite a pre-existing user-authored skill with the same ID;
		// the module skill remains safely accessible via skill_read("module:<id>").
		if existing, ok := s.skStore.Read(sid, nil); ok && !strings.Contains(existing.Content, "bundled-module-skill:") {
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
		if existing, ok := s.skStore.Read(oldID, nil); ok && !strings.Contains(existing.Content, "bundled-module-skill:") {
			continue
		}
		_ = s.skStore.Delete(oldID)
	}
	for sid, content := range active {
		_, _ = s.skStore.Save(sid, content)
	}
}

// ReadModuleSkill implements mcpserver.ModuleSkillProvider, serving bundled
// module SKILL.md directly from enabled modules under the `module:<id>` namespace.
func (s *Shell) ReadModuleSkill(id string) (string, string, bool) {
	id = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(id), "module:"))
	if id == "" {
		return "", "", false
	}
	for _, m := range s.moduleRegistry().All() {
		if !m.Enabled {
			continue
		}
		if strings.TrimSpace(m.SkillMarkdown) == "" && strings.TrimSpace(m.SkillName) == "" {
			continue
		}
		sid := moduleSkillIDFor(m)
		if m.ID == id || sid == id {
			if content := buildBundledModuleSkillMarkdown(m); content != "" {
				return m.ID, content, true
			}
		}
	}
	return "", "", false
}

// ModuleSkillCatalogSection implements mcpserver.ModuleSkillProvider.
func (s *Shell) ModuleSkillCatalogSection() string {
	var sb strings.Builder
	for _, m := range s.moduleRegistry().All() {
		if !m.Enabled {
			continue
		}
		if strings.TrimSpace(m.SkillMarkdown) == "" && len(m.Actions) == 0 {
			continue
		}
		brief := summarizeSkillBrief(m.SkillMarkdown)
		if brief == "" {
			brief = m.Description
		}
		fmt.Fprintf(&sb, "- module:%s (%s): %s\n", m.ID, m.Name, brief)
	}
	if sb.Len() == 0 {
		return ""
	}
	return "\nInstalled Modules (read-only via module_control):\n" + sb.String()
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
		return fmt.Errorf("module %q does not declare any callable actions", mod.ID)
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

func validateLoopbackBackendURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid backend_url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("backend_url must use http or https")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("backend_url host %q must be loopback (127.0.0.1 / ::1 / localhost)", host)
}

// InvokeModuleAction dispatches a backend action to either an in-process Go
// AgentLiteModule handler, declarative LLM/storage action, or a loopback HTTP
// BackendURL (without following redirects).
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
		if spec.Name != action {
			continue
		}
		if spec.LLMPrompt != "" || strings.EqualFold(spec.Handler, "llm") {
			input, _ := payload["text"].(string)
			if strings.TrimSpace(input) == "" && len(payload) > 0 {
				if raw, err := json.Marshal(payload); err == nil {
					input = string(raw)
				}
			}
			sysPrompt := spec.LLMPrompt
			if strings.TrimSpace(sysPrompt) == "" {
				sysPrompt = spec.Description
			}
			reply, err := s.CallPluginLLM(ctx, mod.ID, sysPrompt, input, 1024)
			if err != nil {
				return ModuleActionResult{}, err
			}
			return ModuleActionResult{OK: true, Message: reply, Data: map[string]any{"text": reply}}, nil
		}
		if strings.EqualFold(spec.Handler, "storage") {
			return s.invokeModuleStorageAction(mod.ID, payload)
		}
		if strings.EqualFold(spec.Handler, "sidecar") {
			return s.invokeModuleSidecarAction(ctx, mod, action, payload)
		}
	}
	if strings.EqualFold(mod.Backend.Type, "sidecar") {
		return s.invokeModuleSidecarAction(ctx, mod, action, payload)
	}
	if strings.TrimSpace(mod.BackendURL) != "" {
		if err := validateLoopbackBackendURL(mod.BackendURL); err != nil {
			return ModuleActionResult{}, err
		}
		endpoint := strings.TrimRight(mod.BackendURL, "/") + "/actions/" + url.PathEscape(strings.TrimPrefix(action, "/"))
		body, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return ModuleActionResult{}, err
		}
		req.Header.Set("Content-Type", "application/json")
		client := &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		resp, err := client.Do(req)
		if err != nil {
			return ModuleActionResult{}, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return ModuleActionResult{}, fmt.Errorf("module backend redirect blocked (status %d)", resp.StatusCode)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		var out ModuleActionResult
		if err := json.Unmarshal(raw, &out); err != nil {
			return ModuleActionResult{OK: resp.StatusCode < 300, Message: strings.TrimSpace(string(raw))}, nil
		}
		return out, nil
	}
	return ModuleActionResult{}, fmt.Errorf("module %q has no backend handler configured", modID)
}

func (s *Shell) invokeModuleStorageAction(modID string, payload map[string]any) (ModuleActionResult, error) {
	rt := s.moduleRuntime()
	if rt == nil {
		return ModuleActionResult{}, fmt.Errorf("module storage unavailable")
	}
	op, _ := payload["op"].(string)
	key, _ := payload["key"].(string)
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "", "list":
		prefix, _ := payload["prefix"].(string)
		keys, err := rt.KVList(modID, prefix)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Data: map[string]any{"keys": keys}}, nil
	case "get":
		raw, found, err := rt.KVGet(modID, key)
		if err != nil {
			return ModuleActionResult{}, err
		}
		var val any
		if found {
			_ = json.Unmarshal(raw, &val)
		}
		return ModuleActionResult{OK: true, Data: map[string]any{"key": key, "found": found, "value": val}}, nil
	case "set":
		raw, err := json.Marshal(payload["value"])
		if err != nil {
			return ModuleActionResult{}, err
		}
		if err := rt.KVSet(modID, key, raw); err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Message: "saved", Data: map[string]any{"key": key}}, nil
	case "delete":
		if err := rt.KVDelete(modID, key); err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Message: "deleted", Data: map[string]any{"key": key}}, nil
	default:
		return ModuleActionResult{}, fmt.Errorf("unsupported storage op %q", op)
	}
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

	if page.RenderPage == nil && strings.TrimSpace(page.Entry) != "" {
		s.renderConsoleModuleWebPage(mod, page)
		return
	}
	if page.FullBleed && page.RenderPage != nil {
		page.RenderPage(s)
		return
	}

	s.consolePage("c-mod-page-"+mod.ID+"-"+page.ID, page.Title,
		fmt.Sprintf("%s · %s", mod.Name, page.Subtitle),
		func() {
			s.consoleQuietBtn("mod-pg-back", s.tr("← 返回模块", "← Modules"), func() {
				s.openExtensionsTab("modules")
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
