package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"agentlite/internal/capability"
)

// Registry manages all first-party and external disk-discovered plugins.
type Registry struct {
	mu      sync.RWMutex
	dir     string // <userData>/plugins
	caps    *capability.Registry
	plugins []Plugin
	byID    map[string]Plugin
	byView  map[string]Plugin
	errs    []string // discovery/validation errors for diagnostics
}

// NewRegistry creates a Registry preloaded with first-party plugins and
// discovers any external plugins located in pluginsDir.
func NewRegistry(pluginsDir string, caps *capability.Registry) *Registry {
	r := &Registry{
		dir:    pluginsDir,
		caps:   caps,
		byID:   map[string]Plugin{},
		byView: map[string]Plugin{},
	}
	r.Reload()
	return r
}

// Dir returns the external plugins directory on disk.
func (r *Registry) Dir() string { return r.dir }

// Errors returns non-fatal plugin discovery/validation warnings from the last Reload.
func (r *Registry) Errors() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.errs))
	copy(out, r.errs)
	return out
}

// Reload resets the registry to first-party plugins, re-scans pluginsDir, and
// synchronizes all discovered capabilities into the capability registry.
func (r *Registry) Reload() {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Unregister previously registered external capabilities.
	if r.caps != nil {
		for _, old := range r.plugins {
			if old.Builtin {
				continue
			}
			for _, cp := range old.Manifest.ToCapabilities() {
				r.caps.Unregister(cp.ID)
			}
		}
	}

	r.plugins = nil
	r.byID = map[string]Plugin{}
	r.byView = map[string]Plugin{}
	r.errs = nil

	for _, p := range firstPartyPlugins {
		r.addLocked(p)
	}

	if r.dir == "" {
		return
	}
	entries, err := os.ReadDir(r.dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		r.errs = append(r.errs, fmt.Sprintf("read plugins dir: %v", err))
		return
	}

	var ext []Plugin
	for _, de := range entries {
		if !de.IsDir() || strings.HasPrefix(de.Name(), ".") {
			continue
		}
		pdir := filepath.Join(r.dir, de.Name())
		p, err := LoadDir(pdir)
		if err != nil {
			r.errs = append(r.errs, fmt.Sprintf("%s: %v", de.Name(), err))
			continue
		}
		if _, dup := r.byID[p.Manifest.ID]; dup {
			r.errs = append(r.errs, fmt.Sprintf("%s: duplicate plugin ID %q", de.Name(), p.Manifest.ID))
			continue
		}
		ext = append(ext, p)
	}
	sort.Slice(ext, func(i, j int) bool { return ext[i].Manifest.ID < ext[j].Manifest.ID })
	for _, p := range ext {
		r.addLocked(p)
		if r.caps != nil {
			for _, cp := range p.Manifest.ToCapabilities() {
				r.caps.Register(cp)
			}
		}
	}
}

func (r *Registry) addLocked(p Plugin) {
	r.plugins = append(r.plugins, p)
	r.byID[p.Manifest.ID] = p
	if p.Manifest.PrimaryView != "" {
		r.byView[p.Manifest.PrimaryView] = p
	}
	if p.Manifest.SplashView != "" {
		r.byView[p.Manifest.SplashView] = p
	}
	for _, c := range p.Manifest.ToCapabilities() {
		if c.Fragment != "" {
			r.byView[c.Fragment] = p
		}
	}
}

// LoadDir reads and validates one plugin directory containing manifest.json
// and optional skill.md / views.json / schema.pb.json.
func LoadDir(dir string) (Plugin, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return Plugin{}, fmt.Errorf("missing manifest.json: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Plugin{}, fmt.Errorf("parse manifest.json: %w", err)
	}
	if m.Kind == "" {
		m.Kind = KindL2
	}
	if m.Category == "" {
		m.Category = CategoryCustom
	}
	if m.Tone == "" {
		m.Tone = "blue"
	}
	if err := m.Validate(); err != nil {
		return Plugin{}, err
	}
	p := Plugin{
		Manifest: m,
		Dir:      dir,
	}
	for _, name := range []string{"skill.md", "SKILL.md"} {
		if sb, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			p.SkillMD = strings.TrimSpace(string(sb))
			break
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "views.json")); err == nil {
		p.ViewsPath = filepath.Join(dir, "views.json")
	}
	if _, err := os.Stat(filepath.Join(dir, "schema.pb.json")); err == nil {
		p.SchemaPath = filepath.Join(dir, "schema.pb.json")
	}
	return p, nil
}

// All returns every registered plugin in order (first-party followed by external).
func (r *Registry) All() []Plugin {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Plugin, len(r.plugins))
	copy(out, r.plugins)
	return out
}

// Get returns a plugin by its manifest ID.
func (r *Registry) Get(id string) (Plugin, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.byID[id]
	return p, ok
}

// ByView returns the plugin owning a fragment/view ID (e.g. "ledger:main").
func (r *Registry) ByView(viewID string) (Plugin, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.byView[viewID]
	return p, ok
}

// CatalogSection builds a compact 1-line-per-plugin index for Tier-0 SYSTEM.md
// progressive disclosure (the agent calls skill_read("plugin:<id>") only when
// it actually needs that plugin's full skill.md, collection fields, or views).
func (r *Registry) CatalogSection(disabled map[string]bool) string {
	all := r.All()
	var sb strings.Builder
	for _, p := range all {
		if p.Builtin || disabled[p.Manifest.PrimaryView] || disabled[p.Manifest.ID] {
			continue
		}
		cols := ""
		if len(p.Manifest.Collections) > 0 {
			cols = ", collections: " + strings.Join(p.Manifest.Collections, ",")
		}
		desc := strings.TrimSpace(p.Manifest.Description)
		if desc == "" {
			desc = p.Manifest.Name
		}
		fmt.Fprintf(&sb, "- plugin:%s — %s (view %s%s): %s\n", p.Manifest.ID, p.Manifest.Name, p.Manifest.PrimaryView, cols, desc)
	}
	return sb.String()
}

// PromptSection builds a SYSTEM.md block summarizing all enabled external
// plugins and their skill.md instructions.
func (r *Registry) PromptSection(disabled map[string]bool) string {
	all := r.All()
	var sb strings.Builder
	for _, p := range all {
		if p.Builtin || disabled[p.Manifest.PrimaryView] || disabled[p.Manifest.ID] {
			continue
		}
		if sb.Len() == 0 {
			sb.WriteString("\n\nInstalled plugins:\n")
		}
		fmt.Fprintf(&sb, "\n### %s (%s · %s)\n", p.Manifest.Name, p.Manifest.ID, p.Manifest.PrimaryView)
		if p.Manifest.Description != "" {
			sb.WriteString(p.Manifest.Description + "\n")
		}
		if p.SkillMD != "" {
			sb.WriteString(p.SkillMD + "\n")
		}
	}
	return sb.String()
}
