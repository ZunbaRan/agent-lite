// Package modules manages on-disk Agent Lite modules independently of the UI.
package modules

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"agentlite/internal/pbhost"
)

type ManifestV2 struct {
	SchemaVersion  int                `json:"schema_version"`
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	Version        string             `json:"version"`
	MinHostVersion string             `json:"min_host_version,omitempty"`
	Description    string             `json:"description,omitempty"`
	Author         string             `json:"author,omitempty"`
	Seed           string             `json:"seed,omitempty"`
	Icon           string             `json:"icon,omitempty"`
	Pages          []PageSpec              `json:"pages,omitempty"`
	Categories     []CategorySpec          `json:"project_categories,omitempty"`
	ProjectPanels  []ProjectPanelSpec      `json:"project_panels,omitempty"`
	Collections    []pbhost.CollectionSpec `json:"collections,omitempty"`
	Actions        []ActionSpec            `json:"actions,omitempty"`
	Controls       []ControlSpec           `json:"controls,omitempty"`
	Skill          SkillSpec               `json:"skill,omitzero"`
	Backend        BackendSpec             `json:"backend,omitzero"`
	ArtifactTypes  []ArtifactTypeSpec      `json:"artifact_types,omitempty"`
	LoopPack       *LoopPackSpec           `json:"loop_pack,omitempty"`
	Permissions    PermissionsSpec         `json:"permissions,omitzero"`

	// Legacy inline content cannot be represented by a file path.
	SkillMarkdown string `json:"skill_markdown,omitempty"`
}

type PageSpec struct {
	ID       string      `json:"id"`
	Title    string      `json:"title"`
	Subtitle string      `json:"subtitle,omitempty"`
	Icon     string      `json:"icon,omitempty"`
	Entry    string      `json:"entry,omitempty"`
	Endpoint string      `json:"endpoint,omitempty"`
	Board    bool        `json:"board,omitempty"`
	Surface  SurfaceSpec `json:"surface,omitzero"`
}

type SurfaceSpec struct {
	Enabled bool `json:"enabled"`
	Width   int  `json:"width,omitempty"`
	Height  int  `json:"height,omitempty"`
}

type CategorySpec struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	SortOrder   int    `json:"sort_order,omitempty"`
}

type ProjectPanelSpec struct {
	ID                string   `json:"id"`
	Slot              string   `json:"slot"`
	Categories        []string `json:"categories,omitempty"`
	Entry             string   `json:"entry"`
	Height            int      `json:"height,omitempty"`
	ScrollToContainer bool     `json:"scroll_to_container,omitempty"`
}

type ActionSpec struct {
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	Handler       string `json:"handler"`
	Risk          string `json:"risk,omitempty"` // "read" | "write" | "confirm" (.almod v3)
	LLMPrompt     string `json:"llm_prompt,omitempty"`
	ParamsHint    string `json:"params_hint,omitempty"`
	InputSchema   string `json:"input_schema,omitempty"`
	OutputSchema  string `json:"output_schema,omitempty"`
	ReadOnly      bool   `json:"read_only,omitempty"`
	ExposeToAgent bool   `json:"expose_to_agent"`
}

// ControlSpec declares a zero-WebView native addressable/detachable micro-control in .almod v3.
type ControlSpec struct {
	ID             string         `json:"id"`
	Kind           string         `json:"kind,omitempty"` // "button" | "toggle" | "field" | "select" | "kpi" | "widget"
	Label          string         `json:"label"`
	Subtitle       string         `json:"subtitle,omitempty"`
	BindKVKey      string         `json:"bind_kv_key,omitempty"`
	BindCountQuery string         `json:"bind_count_query,omitempty"`
	Action         string         `json:"action,omitempty"`
	DefaultArgs    map[string]any `json:"default_args,omitempty"`
	Detachable     bool           `json:"detachable,omitempty"`
	CompactSize    [2]int         `json:"compact_size,omitempty"`
}

type SkillSpec struct {
	Name  string `json:"name"`
	Entry string `json:"entry,omitempty"`
}

type BackendSpec struct {
	Type        string            `json:"type,omitempty"`
	Protocol    string            `json:"protocol,omitempty"`
	Executables map[string]string `json:"executables,omitempty"`
	Activation  string            `json:"activation,omitempty"`
	URL         string            `json:"url,omitempty"`
}

// ArtifactTypeSpec declares an interactive local file-backed artifact studio type.
type ArtifactTypeSpec struct {
	Slug       string `json:"slug"`
	Title      string `json:"title"`
	Detect     string `json:"detect"`
	ContentDir string `json:"content_dir,omitempty"`
	Store      string `json:"store,omitempty"`
	Entry      string `json:"entry,omitempty"`
}

type PermissionsSpec struct {
	LLM             LLMPermission          `json:"llm,omitzero"`
	Storage         StoragePermission      `json:"storage,omitzero"`
	ProjectRead     ProjectReadPermission  `json:"project_read,omitzero"`
	ProjectWrite    ProjectWritePermission `json:"project_write,omitzero"`
	Network         NetworkPermission      `json:"network,omitzero"`
	LAN             bool                   `json:"lan,omitempty"`
	NativeExecution bool                   `json:"native_execution,omitempty"`
}

type LLMPermission struct {
	Tiers           []string `json:"tiers,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	DailyTokenLimit int      `json:"daily_token_limit,omitempty"`
}

type StoragePermission struct {
	MaxMB int `json:"max_mb,omitempty"`
}

type ProjectReadPermission struct {
	Scope string `json:"scope,omitempty"`
}

type ProjectWritePermission struct {
	Scope string `json:"scope,omitempty"`
}

type NetworkPermission struct {
	Hosts []string `json:"hosts,omitempty"`
}

// ParseManifest retains the source schema version. Legacy actions were all
// exposed to the agent and an llm_prompt took precedence over the HTTP backend.
func ParseManifest(raw []byte) (ManifestV2, error) {
	var wire struct {
		ManifestV2
		Schema          *int           `json:"schema_version"`
		CategoriesAlias []CategorySpec `json:"categories"`
		SkillName       string         `json:"skill_name"`
		BackendURL      string         `json:"backend_url"`
	}
	legacy := 1
	wire.Schema = &legacy
	if err := json.Unmarshal(raw, &wire); err != nil {
		return ManifestV2{}, err
	}
	if wire.Schema == nil {
		return ManifestV2{}, fmt.Errorf("schema_version cannot be null")
	}
	m := wire.ManifestV2
	m.SchemaVersion = *wire.Schema
	if m.ID == "" {
		return ManifestV2{}, fmt.Errorf("missing module id")
	}
	if wire.CategoriesAlias != nil {
		if m.Categories != nil {
			return ManifestV2{}, fmt.Errorf("conflicting categories and project_categories")
		}
		m.Categories = wire.CategoriesAlias
	}
	switch m.SchemaVersion {
	case 1:
		if wire.BackendURL != "" {
			m.Backend = BackendSpec{Type: "http", URL: wire.BackendURL}
		}
		if wire.SkillName != "" {
			m.Skill.Name = wire.SkillName
		}
		if m.SkillMarkdown != "" && m.Skill.Name == "" {
			m.Skill.Name = m.ID
		}
		if m.Skill.Name != "" && m.SkillMarkdown == "" && m.Skill.Entry == "" {
			m.Skill.Entry = "SKILL.md"
		}
		for i := range m.Actions {
			a := &m.Actions[i]
			a.ExposeToAgent = true
			if a.Handler == "" {
				switch {
				case a.LLMPrompt != "":
					a.Handler = "llm"
				case m.Backend.URL != "":
					a.Handler = "sidecar"
				default:
					a.Handler = "native"
				}
			}
		}
	case 2:
		for i := range m.Actions {
			a := &m.Actions[i]
			if a.Risk == "" {
				if a.ReadOnly {
					a.Risk = "read"
				} else {
					a.Risk = "write"
				}
			} else if a.Risk == "read" {
				a.ReadOnly = true
			}
		}
	case 3:
		for i := range m.Actions {
			a := &m.Actions[i]
			if a.Handler == "" {
				switch {
				case a.LLMPrompt != "":
					a.Handler = "llm"
				case m.Backend.Type != "" || m.Backend.URL != "":
					a.Handler = "sidecar"
				case len(m.Collections) > 0:
					a.Handler = "storage"
				default:
					a.Handler = "native"
				}
			}
			if a.Risk == "" {
				if a.ReadOnly {
					a.Risk = "read"
				} else {
					a.Risk = "write"
				}
			}
			if a.Risk == "read" {
				a.ReadOnly = true
			}
		}
		for i := range m.Controls {
			c := &m.Controls[i]
			if strings.TrimSpace(c.Kind) == "" {
				c.Kind = "button"
			}
			if c.Detachable && c.CompactSize == ([2]int{}) {
				c.CompactSize = [2]int{220, 72}
			}
		}
	default:
		return ManifestV2{}, fmt.Errorf("unsupported schema_version %d", m.SchemaVersion)
	}
	return m, nil
}

var moduleIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func checkID(id string, builtins map[string]bool) error {
	if !moduleIDPattern.MatchString(id) {
		return fmt.Errorf("invalid module id %q", id)
	}
	if builtins[id] {
		return fmt.Errorf("module id %q is built in", id)
	}
	return nil
}

// Check portable slash-separated paths even when installing on Unix.
func safePath(p string) bool {
	return p != "." && fs.ValidPath(p) && filepath.IsLocal(p) && !strings.ContainsAny(p, "\\:\x00")
}

func validVersionDir(v string) bool {
	return v != "" && strings.TrimSpace(v) == v && safePath(v) && !strings.Contains(v, "/")
}

func ValidateManifest(m ManifestV2, builtinIDs map[string]bool) error {
	if err := checkID(m.ID, builtinIDs); err != nil {
		return err
	}
	if !validVersionDir(m.Version) {
		return fmt.Errorf("invalid module version %q", m.Version)
	}
	if m.SchemaVersion != 0 && m.SchemaVersion != 1 && m.SchemaVersion != 2 && m.SchemaVersion != 3 {
		return fmt.Errorf("unsupported schema_version %d", m.SchemaVersion)
	}
	if len(m.Collections) > 0 {
		if err := (pbhost.Schema{Collections: m.Collections}).Validate(); err != nil {
			return err
		}
	}
	paths := []string{m.Icon, m.Skill.Entry}
	seen := map[string]bool{}
	unique := func(kind, id string) error {
		key := kind + ":" + id
		if strings.TrimSpace(id) == "" || strings.TrimSpace(id) != id || seen[key] {
			return fmt.Errorf("empty, invalid or duplicate %s %q", kind, id)
		}
		seen[key] = true
		return nil
	}
	for _, p := range m.Pages {
		if err := unique("page", p.ID); err != nil {
			return err
		}
		paths = append(paths, p.Entry, p.Icon)
	}
	for _, c := range m.Categories {
		if strings.TrimSpace(c.ID) == "" || c.ID == m.ID+"." {
			return fmt.Errorf("empty category id")
		}
		if err := unique("category", NamespacedCategoryID(m.ID, c.ID)); err != nil {
			return err
		}
	}
	for _, p := range m.ProjectPanels {
		if err := unique("project panel", p.ID); err != nil {
			return err
		}
		paths = append(paths, p.Entry)
	}
	declaredActions := map[string]bool{}
	for _, a := range m.Actions {
		if err := unique("action", a.Name); err != nil {
			return err
		}
		declaredActions[a.Name] = true
		switch a.Handler {
		case "native", "sidecar", "llm", "storage":
		default:
			return fmt.Errorf("invalid handler %q for %s", a.Handler, a.Name)
		}
		switch a.Risk {
		case "", "read", "write", "confirm":
		default:
			return fmt.Errorf("invalid risk %q for action %s", a.Risk, a.Name)
		}
		paths = append(paths, a.InputSchema, a.OutputSchema)
	}
	validCtrlKinds := []string{"button", "toggle", "field", "select", "kpi", "widget"}
	for _, ctrl := range m.Controls {
		if err := unique("control", ctrl.ID); err != nil {
			return err
		}
		kind := ctrl.Kind
		if kind == "" {
			kind = "button"
		}
		if !slices.Contains(validCtrlKinds, kind) {
			return fmt.Errorf("invalid control kind %q for %s", ctrl.Kind, ctrl.ID)
		}
		if strings.TrimSpace(ctrl.Label) == "" {
			return fmt.Errorf("empty label for control %q", ctrl.ID)
		}
		if act := strings.TrimSpace(ctrl.Action); act != "" && !strings.HasPrefix(act, "action://") {
			if !declaredActions[act] {
				return fmt.Errorf("control %q references undeclared action %q", ctrl.ID, act)
			}
		}
	}
	for _, at := range m.ArtifactTypes {
		if err := unique("artifact_type", at.Slug); err != nil {
			return err
		}
		if strings.TrimSpace(at.Detect) == "" {
			return fmt.Errorf("artifact_type %q missing detect marker", at.Slug)
		}
		paths = append(paths, at.Detect, at.ContentDir, at.Entry)
	}
	for _, v := range m.Backend.Executables {
		paths = append(paths, v)
	}
	if lpPaths, err := validateLoopPack(m); err != nil {
		return err
	} else {
		paths = append(paths, lpPaths...)
	}
	for _, p := range paths {
		if p != "" && !safePath(p) {
			return fmt.Errorf("unsafe module path %q", p)
		}
	}
	return nil
}

func NamespacedCategoryID(moduleID, catID string) string {
	if strings.HasPrefix(catID, moduleID+".") {
		return catID
	}
	return moduleID + "." + catID
}

var semverPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*))?(?:\+[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*)?$`)
var numeric = regexp.MustCompile(`^[0-9]+$`)

func semverParts(s string) []string {
	parts := semverPattern.FindStringSubmatch(strings.TrimSpace(s))
	if parts != nil {
		for _, id := range strings.Split(parts[4], ".") {
			if len(id) > 1 && id[0] == '0' && numeric.MatchString(id) {
				return nil
			}
		}
	}
	return parts
}

// Compare numeric identifiers by length first so large versions never overflow.
func compareVersions(a, b string) (int, bool) {
	x, y := semverParts(a), semverParts(b)
	if x == nil || y == nil {
		return 0, false
	}
	for i := 1; i <= 3; i++ {
		if d := len(x[i]) - len(y[i]); d != 0 {
			return d, true
		}
		if d := strings.Compare(x[i], y[i]); d != 0 {
			return d, true
		}
	}
	if x[4] == "" || y[4] == "" {
		return strings.Compare(y[4], x[4]), true
	}
	l, r := strings.Split(x[4], "."), strings.Split(y[4], ".")
	for i := 0; i < min(len(l), len(r)); i++ {
		if l[i] == r[i] {
			continue
		}
		ln, rn := numeric.MatchString(l[i]), numeric.MatchString(r[i])
		if ln != rn {
			if ln {
				return -1, true
			}
			return 1, true
		}
		if ln && len(l[i]) != len(r[i]) {
			return len(l[i]) - len(r[i]), true
		}
		return strings.Compare(l[i], r[i]), true
	}
	return len(l) - len(r), true
}

func HostVersionSatisfies(hostVer, minVer string) bool {
	if minVer == "" {
		return true
	}
	d, ok := compareVersions(hostVer, minVer)
	return ok && d >= 0
}
