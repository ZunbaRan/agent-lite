// Package plugin implements Agent Lite V5's unified plugin contract (Phase 3):
// first-party built-in apps and external L2/L3 self-built plugins share one
// manifest.json + skill.md + app:view addressing and capability registry.
package plugin

import (
	"fmt"
	"regexp"
	"strings"

	"agentlite/internal/capability"
)

// Kind identifies how a plugin is implemented.
const (
	KindFirstParty = "first-party" // compiled into Agent Lite
	KindL2         = "l2"          // declarative views.json + PocketBase schema.pb.json
	KindL3         = "l3"          // standalone compiled binary (future Phase 4.5)
)

// Category groups plugins inside the Apps Manager.
const (
	CategoryPersonal = "personal"
	CategorySystem   = "system"
	CategoryCustom   = "custom"
)

// Manifest is the canonical manifest.json schema for every plugin.
type Manifest struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Version      string          `json:"version,omitempty"`
	Kind         string          `json:"kind,omitempty"`         // first-party | l2 | l3
	Category     string          `json:"category,omitempty"`     // personal | system | custom
	Tone         string          `json:"tone,omitempty"`         // V6 HCT Seed: slate|moss|iris|terracotta|ochre|teal|rose
	PrimaryView  string          `json:"primary_view,omitempty"` // default app:view fragment ID to open (auto-inferred if omitted)
	Capabilities []CapabilityDef `json:"capabilities,omitempty"`
	Collections  []string        `json:"collections,omitempty"` // PocketBase collection names (L2)
	Board        *BoardSpec      `json:"board,omitempty"`       // optional pre-designed Paradigm A blueprint
}

// CapabilityDef declares one app:view or ask capability exposed by a plugin.
type CapabilityDef struct {
	ID       string `json:"id"`
	Kind     string `json:"kind,omitempty"` // "open" (default) | "ask"
	Label    string `json:"label"`
	When     string `json:"when"`
	Fragment string `json:"fragment,omitempty"`
	Prompt   string `json:"prompt,omitempty"`
}

// BoardSpec declares an optional Paradigm A pre-designed board layout.
type BoardSpec struct {
	ID    string          `json:"id"`
	Title string          `json:"title"`
	Desc  string          `json:"desc,omitempty"`
	Slots []BoardSlotSpec `json:"slots"`
}

// BoardSlotSpec places one fragment into a 12-column board grid row.
type BoardSlotSpec struct {
	FragmentID string `json:"fragment_id"`
	Label      string `json:"label"`
	Tone       string `json:"tone,omitempty"`
	Row        int    `json:"row,omitempty"`
	ColSpan    int    `json:"col_span,omitempty"`
}

// Plugin is a loaded plugin (first-party or discovered from disk).
type Plugin struct {
	Manifest   Manifest
	SkillMD    string
	Dir        string // disk directory for external plugins; empty for first-party
	ViewsPath  string // optional views.json path (L2)
	SchemaPath string // optional schema.pb.json path (L2)
	Builtin    bool
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,40}$`)

// CanonicalTone normalizes a curated V6 HCT Seed or legacy tone alias into one
// of the 7 official Seeds. Returns ("", false) for arbitrary hex/unknown colors.
func CanonicalTone(tone string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case "slate", "blue":
		return "slate", true
	case "moss", "mint", "lime":
		return "moss", true
	case "iris", "lilac":
		return "iris", true
	case "terracotta", "tomato":
		return "terracotta", true
	case "ochre", "sun":
		return "ochre", true
	case "teal":
		return "teal", true
	case "rose", "pink":
		return "rose", true
	default:
		return "", false
	}
}

// Validate checks a plugin manifest and returns an actionable error for agents.
func (m Manifest) Validate() error {
	var errs []string
	if !idPattern.MatchString(m.ID) {
		errs = append(errs, fmt.Sprintf("id %q must match ^[a-z][a-z0-9-]{1,40}$", m.ID))
	}
	if strings.TrimSpace(m.Name) == "" {
		errs = append(errs, "name is required")
	}
	if strings.TrimSpace(m.Tone) != "" {
		if _, ok := CanonicalTone(m.Tone); !ok {
			errs = append(errs, fmt.Sprintf("tone %q is not an allowed V6 HCT Seed (choose one of: slate, moss, iris, terracotta, ochre, teal, rose)", m.Tone))
		}
	}
	if strings.TrimSpace(m.PrimaryView) == "" || !strings.Contains(m.PrimaryView, ":") {
		errs = append(errs, fmt.Sprintf("primary_view must use app:view format (e.g. %s:main), got %q", m.ID, m.PrimaryView))
	}
	for i, c := range m.Capabilities {
		if strings.TrimSpace(c.ID) == "" || !strings.Contains(c.ID, ":") {
			errs = append(errs, fmt.Sprintf("capabilities[%d].id must use app:view format, got %q", i, c.ID))
		}
		if strings.TrimSpace(c.Label) == "" {
			errs = append(errs, fmt.Sprintf("capabilities[%d].label is required", i))
		}
		if strings.TrimSpace(c.When) == "" {
			errs = append(errs, fmt.Sprintf("capabilities[%d].when is required", i))
		}
		k := c.Kind
		if k == "" {
			k = "open"
		}
		if k != "open" && k != "ask" {
			errs = append(errs, fmt.Sprintf("capabilities[%d].kind must be open|ask, got %q", i, c.Kind))
		}
		if k == "ask" && strings.TrimSpace(c.Prompt) == "" {
			errs = append(errs, fmt.Sprintf("capabilities[%d]: ask capability requires prompt", i))
		}
	}
	if m.Board != nil {
		if strings.TrimSpace(m.Board.ID) == "" || strings.TrimSpace(m.Board.Title) == "" {
			errs = append(errs, "board requires id and title")
		}
		if len(m.Board.Slots) == 0 {
			errs = append(errs, "board requires at least one slot")
		}
		if len(m.Board.Slots) > 4 {
			errs = append(errs, fmt.Sprintf("board has %d slots; max 4 slots per board to prevent visual overload", len(m.Board.Slots)))
		}
		appSeed, hasAppSeed := CanonicalTone(m.Tone)
		for i, sl := range m.Board.Slots {
			if strings.TrimSpace(sl.Tone) == "" {
				continue
			}
			slotSeed, ok := CanonicalTone(sl.Tone)
			if !ok {
				errs = append(errs, fmt.Sprintf("board.slots[%d].tone %q is not an allowed V6 HCT Seed (slate|moss|iris|terracotta|ochre|teal|rose)", i, sl.Tone))
			} else if hasAppSeed && slotSeed != appSeed {
				errs = append(errs, fmt.Sprintf("board.slots[%d].tone %q conflicts with manifest.tone %q (V6 Per-App Single Seed rule: keep all slots of one App on the same Seed)", i, sl.Tone, m.Tone))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid plugin manifest: %s", strings.Join(errs, "; "))
	}
	return nil
}

// ToCapabilities converts a plugin's declared capabilities to capability.Capability entries.
func (m Manifest) ToCapabilities() []capability.Capability {
	out := make([]capability.Capability, 0, max(1, len(m.Capabilities)))
	if len(m.Capabilities) == 0 && m.PrimaryView != "" {
		when := m.Description
		if when == "" {
			when = "the user wants to open " + m.Name
		}
		out = append(out, capability.Capability{
			ID:       m.PrimaryView,
			Kind:     capability.Open,
			App:      m.ID,
			Label:    m.Name,
			When:     when,
			Fragment: m.PrimaryView,
		})
		return out
	}
	for _, cd := range m.Capabilities {
		k := capability.Open
		if cd.Kind == "ask" {
			k = capability.Ask
		}
		frag := cd.Fragment
		if k == capability.Open && frag == "" {
			frag = cd.ID
		}
		out = append(out, capability.Capability{
			ID:       cd.ID,
			Kind:     k,
			App:      m.ID,
			Label:    cd.Label,
			When:     cd.When,
			Fragment: frag,
			Prompt:   cd.Prompt,
		})
	}
	return out
}
