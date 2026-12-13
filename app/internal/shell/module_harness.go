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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// ==================== AGENT LITE MODULE HARNESS INTERFACE ====================
//
// Agent Lite Modules are developer-authored, pluggable vertical business
// extensions (similar to DeepSeek Harness extensions) — distinct from:
//   - Agent Plugins (standard prompt/skill/hook/MCP bundles)
//   - Apps (built-in utility mini-apps & AI-generated custom user apps)
//
// A developer Module combines full interactive UI with backend logic code and
// mounts cleanly into TWO exact host surfaces:
//   1. Project Card Classification & Custom Project Workspace
//      (project category grouping on Projects page + custom project detail panel)
//   2. Module-Owned Dedicated Pages
//      (standalone interactive pages mounted into the Board with backend actions)
//
// Modules can be registered in-process (compiled Go AgentLiteModule) OR
// dynamically installed on disk under <DataDir>/modules/<id>/module.json with
// an optional local HTTP backend endpoint for live action dispatch.

// ModulePageSpec declares one standalone page owned by a developer Module.
type ModulePageSpec struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Subtitle    string `json:"subtitle,omitempty"`
	Icon        string `json:"icon,omitempty"`
	Endpoint    string `json:"endpoint,omitempty"` // optional backend HTTP path for manifest-backed pages
	RenderPage  func(s *Shell) `json:"-"`        // optional in-process Go UI renderer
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
	ID          string                  `json:"id"`
	Name        string                  `json:"name"`
	Version     string                  `json:"version"`
	Description string                  `json:"description,omitempty"`
	Author      string                  `json:"author,omitempty"`
	BackendURL  string                  `json:"backend_url,omitempty"` // optional local HTTP backend (e.g. http://127.0.0.1:9100)
	SourcePath  string                  `json:"source_path,omitempty"` // directory on disk for dynamically installed modules
	Enabled     bool                    `json:"enabled"`
	Categories  []ModuleProjectCategory `json:"project_categories,omitempty"`
	Pages       []ModulePageSpec        `json:"pages,omitempty"`

	// In-process Go developer hooks (nil for manifest/HTTP-backed disk modules).
	RenderProjectPanel func(s *Shell, p memory.ProjectMeta)                                          `json:"-"`
	HandleAction       func(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) `json:"-"`
}

type moduleRegistryState struct {
	mu           sync.RWMutex
	modules      map[string]*AgentLiteModule
	order        []string
	loadedDir    string
	disabledIDs  map[string]bool
	lastAction   map[string]string
	lastErr      map[string]string
}

var (
	modRegMu sync.Mutex
	modRegs  = map[*Shell]*moduleRegistryState{}
)

func (s *Shell) moduleRegistry() *moduleRegistryState {
	modRegMu.Lock()
	r, ok := modRegs[s]
	modRegMu.Unlock()
	if ok {
		return r
	}
	modRegMu.Lock()
	defer modRegMu.Unlock()
	if r, ok = modRegs[s]; ok {
		return r
	}
	r = &moduleRegistryState{
		modules:     map[string]*AgentLiteModule{},
		disabledIDs: map[string]bool{},
		lastAction:  map[string]string{},
		lastErr:     map[string]string{},
	}
	modRegs[s] = r
	r.ReloadFromDisk(s.modulesDir())
	return r
}

func (s *Shell) modulesDir() string {
	if s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		return filepath.Join(s.mem.Root(), "modules")
	}
	if strings.TrimSpace(s.agentDir) != "" {
		return filepath.Join(filepath.Dir(s.agentDir), "modules")
	}
	return ""
}

// RegisterModule registers an in-process Go AgentLiteModule (developer SDK hook).
func (s *Shell) RegisterModule(mod AgentLiteModule) {
	if strings.TrimSpace(mod.ID) == "" {
		return
	}
	r := s.moduleRegistry()
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := mod
	if !r.disabledIDs[cp.ID] {
		cp.Enabled = true
	}
	if _, exists := r.modules[cp.ID]; !exists {
		r.order = append(r.order, cp.ID)
	}
	r.modules[cp.ID] = &cp
}

// ReloadFromDisk scans <DataDir>/modules/<id>/module.json for dynamically
// installed developer modules without disturbing in-process Go modules.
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
		mPath := filepath.Join(dir, ent.Name(), "module.json")
		raw, err := os.ReadFile(mPath)
		if err != nil {
			continue
		}
		var mod AgentLiteModule
		if err := json.Unmarshal(raw, &mod); err != nil || strings.TrimSpace(mod.ID) == "" {
			continue
		}
		mod.SourcePath = filepath.Join(dir, ent.Name())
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

// InvokeModuleAction dispatches a backend action to either an in-process Go
// AgentLiteModule handler or the module's local HTTP BackendURL.
func (s *Shell) InvokeModuleAction(ctx context.Context, modID, action string, payload map[string]any) (ModuleActionResult, error) {
	mod, ok := s.moduleRegistry().Lookup(modID)
	if !ok {
		return ModuleActionResult{}, fmt.Errorf("module %q not found or disabled", modID)
	}
	if mod.HandleAction != nil {
		return mod.HandleAction(ctx, action, payload)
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
