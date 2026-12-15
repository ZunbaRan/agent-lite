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
	LLMPrompt    string          `json:"llm_prompt,omitempty"`
	Version      string          `json:"version,omitempty"`
	Kind         string          `json:"kind,omitempty"`         // first-party | l2 | l3
	Category     string          `json:"category,omitempty"`     // personal | system | custom
	Tone         string          `json:"tone,omitempty"`         // V6 HCT Seed: slate|moss|iris|terracotta|ochre|teal|rose
	Icon         string          `json:"icon,omitempty"`         // Lucide icon name (see ValidIcons); every App has its own icon
	PrimaryView  string          `json:"primary_view,omitempty"` // default functional app:view fragment ID (Card 2, used for direct/intent launch)
	SplashView   string          `json:"splash_view,omitempty"`  // optional visual-first splash landing view ID (Card 1, opened on manual click)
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

// ValidIcons lists the curated Lucide icon names available for first-party and
// self-built L2/L3 Apps. Every App picks one so desktop cards, launcher chips,
// and petals are visually distinct at a glance.
var ValidIcons = []string{
	"sun", "circle-check", "file-text", "bell", "timer", "clipboard-list", "code",
	"plug", "sparkles", "settings", "activity", "cpu", "layout-grid", "layers",
	"wallet", "droplet", "book-open", "flame", "heart", "calendar", "users",
	"briefcase", "shopping-cart", "utensils", "dumbbell", "plane", "music",
	"camera", "bookmark", "inbox", "chart-bar", "target", "lightbulb", "coffee",
	"folder", "star", "zap", "package", "globe", "message-square", "clock", "tag",
	"hard-drive", "shield-check",
}

var validIconSet = func() map[string]string {
	m := map[string]string{}
	for _, n := range ValidIcons {
		m[n] = n
	}
	// Forgiving aliases for common LLM names.
	m["check-circle"] = "circle-check"
	m["check"] = "circle-check"
	m["clipboard"] = "clipboard-list"
	m["code-2"] = "code"
	m["bar-chart"] = "chart-bar"
	m["bar-chart-2"] = "chart-bar"
	m["book"] = "book-open"
	m["note"] = "file-text"
	m["notes"] = "file-text"
	m["money"] = "wallet"
	m["finance"] = "wallet"
	m["water"] = "droplet"
	m["habit"] = "flame"
	m["crm"] = "briefcase"
	m["deal"] = "briefcase"
	m["chat"] = "message-square"
	m["grid"] = "layout-grid"
	return m
}()

// CanonicalIcon normalizes an icon name (or common alias) into one of ValidIcons.
func CanonicalIcon(name string) (string, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	key = strings.ReplaceAll(key, "_", "-")
	canon, ok := validIconSet[key]
	return canon, ok
}

// InferIcon picks a sensible semantic Lucide icon for an App when manifest.icon
// is omitted (such as older saved plugins on disk).
func InferIcon(id, name, desc string) string {
	hay := strings.ToLower(id + " " + name + " " + desc)
	switch {
	case strings.Contains(hay, "ledger") || strings.Contains(hay, "expense") || strings.Contains(hay, "budget") || strings.Contains(hay, "记账") || strings.Contains(hay, "账单") || strings.Contains(hay, "支出"):
		return "wallet"
	case strings.Contains(hay, "water") || strings.Contains(hay, "drink") || strings.Contains(hay, "喝水") || strings.Contains(hay, "饮水"):
		return "droplet"
	case strings.Contains(hay, "habit") || strings.Contains(hay, "streak") || strings.Contains(hay, "打卡") || strings.Contains(hay, "习惯"):
		return "flame"
	case strings.Contains(hay, "book") || strings.Contains(hay, "read") || strings.Contains(hay, "读书") || strings.Contains(hay, "书单"):
		return "book-open"
	case strings.Contains(hay, "crm") || strings.Contains(hay, "deal") || strings.Contains(hay, "client") || strings.Contains(hay, "客户") || strings.Contains(hay, "项目"):
		return "briefcase"
	case strings.Contains(hay, "shop") || strings.Contains(hay, "buy") || strings.Contains(hay, "购物") || strings.Contains(hay, "清单"):
		return "shopping-cart"
	case strings.Contains(hay, "food") || strings.Contains(hay, "meal") || strings.Contains(hay, "recipe") || strings.Contains(hay, "食谱") || strings.Contains(hay, "饮食"):
		return "utensils"
	case strings.Contains(hay, "workout") || strings.Contains(hay, "gym") || strings.Contains(hay, "fitness") || strings.Contains(hay, "运动") || strings.Contains(hay, "健身"):
		return "dumbbell"
	case strings.Contains(hay, "travel") || strings.Contains(hay, "trip") || strings.Contains(hay, "flight") || strings.Contains(hay, "旅行") || strings.Contains(hay, "行程"):
		return "plane"
	case strings.Contains(hay, "music") || strings.Contains(hay, "podcast") || strings.Contains(hay, "音乐") || strings.Contains(hay, "播客"):
		return "music"
	case strings.Contains(hay, "health") || strings.Contains(hay, "mood") || strings.Contains(hay, "健康") || strings.Contains(hay, "情绪"):
		return "heart"
	case strings.Contains(hay, "calendar") || strings.Contains(hay, "schedule") || strings.Contains(hay, "日程"):
		return "calendar"
	case strings.Contains(hay, "chart") || strings.Contains(hay, "metric") || strings.Contains(hay, "ops") || strings.Contains(hay, "看板") || strings.Contains(hay, "统计"):
		return "chart-bar"
	case strings.Contains(hay, "goal") || strings.Contains(hay, "okr") || strings.Contains(hay, "目标"):
		return "target"
	case strings.Contains(hay, "idea") || strings.Contains(hay, "灵感") || strings.Contains(hay, "想法"):
		return "lightbulb"
	case strings.Contains(hay, "coffee") || strings.Contains(hay, "咖啡"):
		return "coffee"
	case strings.Contains(hay, "contact") || strings.Contains(hay, "team") || strings.Contains(hay, "人脉"):
		return "users"
	case strings.Contains(hay, "todo") || strings.Contains(hay, "task") || strings.Contains(hay, "待办"):
		return "circle-check"
	case strings.Contains(hay, "note") || strings.Contains(hay, "笔记"):
		return "file-text"
	case strings.Contains(hay, "remind") || strings.Contains(hay, "提醒"):
		return "bell"
	case strings.Contains(hay, "timer") || strings.Contains(hay, "focus") || strings.Contains(hay, "专注"):
		return "timer"
	case strings.Contains(hay, "today") || strings.Contains(hay, "今日"):
		return "sun"
	default:
		return "layers"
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
	if strings.TrimSpace(m.Icon) != "" {
		if _, ok := CanonicalIcon(m.Icon); !ok {
			errs = append(errs, fmt.Sprintf("icon %q is not a supported Lucide icon (examples: wallet, flame, book-open, droplet, briefcase, calendar, chart-bar, heart, shopping-cart, target, layers)", m.Icon))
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
