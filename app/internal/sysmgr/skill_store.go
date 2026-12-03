package sysmgr

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"agentlite/internal/store"
)

// Skill describes one agent skill (either built-in or stored on disk under
// <agentDir>/skills/<id>/SKILL.md).
type Skill struct {
	ID          string
	Name        string
	Description string
	Source      string // "built-in" | "user"
	Builtin     bool
	Path        string
	Content     string
}

var builtinSkills = []Skill{
	{
		ID:          "agent-lite-design",
		Name:        "Agent Lite Design (UX Designer × V6 M3 Expressive)",
		Description: "Load BEFORE creating rich/multi-block cards, reports, comparisons, charts, planners, or wide split-PC modules.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-design (UX-First Product Designer × V6 Material 3 Expressive)

Think like a thoughtful, craft-obsessed product designer — never dump raw walls of text or cluttered kitchen-sink cards.

## 1. Visual Constitution (V6 Single Seed)
- Pick ONE curated HCT Seed for the entire card: slate | moss | iris | terracotta | ochre | teal | rose.
  - Domain guide: moss (finance/growth/reading), teal (analytics/focus/ops), terracotta (action/urgent/habits), iris (creative/planning/AI), ochre (highlights/notes), rose (CRM/people), slate (engineering/neutral).
- Never request rainbow colors or arbitrary hex codes. KPI delta tones are semantic only: ok | warn | danger | neutral (or omit to inherit card Seed).

## 2. Height Budget (2/3 Screen Cap) & Multi-Page Splitting
- Desktop cards auto-fit to full content height up to ~600px (2/3 of screen height); anything taller scrolls.
- Rough height budget per block:
  - kpi_grid (2×2 for 4 KPIs, 3-col for 3 KPIs): ~150px
  - chart (bar | line | area | donut): ~220px
  - compare (≤4 cols, 3–5 rows): ~180–240px
  - checklist / timeline (3–5 items): ~160–220px
  - simulator: ~110px
  - tabs: ~180px (great for packing 2–4 distinct angles without vertical scroll!)
- **Multi-Page Split Rule**: Keep each card to **1–4 focused blocks** (~350–580px). If the user asks for a comprehensive multi-part plan (e.g. annual OKR + quarterly breakdown + daily schedule + review checklist), **do NOT cram everything into one tall scrolling card**:
  - Either split cleanly across **2–3 focused show_card calls** in one turn (they auto-pop side-by-side cleanly on the desktop!), OR
  - Group secondary sections inside a clean **tabs** block (2–4 concise tabs).

## 3. Mobile-First Width vs Wide Split-PC Width
- **Ordinary cards** (briefs, checklists, 2–4 col compare, single-series charts): **omit width** (renders at crisp smartphone-adapted 376px width with zero horizontal scrolling). Keep compare headers & cell values concise!
- **Wide split-PC modules** (5-column comparison matrices, dense multi-series charts, wide project matrices): deliberately set ` + "`width: 500`" + ` to ` + "`620`" + ` so columns breathe naturally without wrapping into narrow slivers.

## 4. Compositional Rhythm (Strong-Model Creative Channel)
- Pair blocks for visual hierarchy & user agency — don't add fake filler blocks:
  - Review / Analytics: ` + "`kpi_grid`" + ` (headline truth) + ` + "`chart`" + ` (shape/trend) + ` + "`checklist`" + ` (next moves).
  - Decision / Trade-off: ` + "`compare`" + ` (with ` + "`highlight_col`" + `) + ` + "`simulator`" + ` (interactive what-if slider) + ` + "`actions`" + ` (` + "`ask`" + `/` + "`fill`" + `).
  - Trip / Project Plan: ` + "`tabs`" + ` or split cards combining ` + "`timeline`" + ` + ` + "`simulator`" + ` (budget) + ` + "`checklist`" + ` (prep).
- Always give interactive cards 1–3 crisp ` + "`actions`" + ` (` + "`kind: \"ask\"`" + ` with ` + "`prompt`" + `, ` + "`kind: \"fill\"`" + ` with ` + "`prompt`" + `, ` + "`kind: \"open\"`" + ` with ` + "`target`" + `, or ` + "`kind: \"copy\"`" + ` with ` + "`value`" + `).
- When asked to draft a rich plan/template without user specifics yet, deliver a clean realistic starter draft split into cards PLUS 1–2 clickable ` + "`ask`" + `/` + "`fill`" + ` customization buttons — never refuse to draft.
- Chat bubble companion rule: 1–2 short human sentences summarizing the takeaway; NEVER repeat card contents in chat prose.`,
	},
	{
		ID:          "agent-lite-app-builder",
		Name:        "L2 Self-Built App & PC System Builder",
		Description: "Load BEFORE creating or upgrading a persistent L2 mini-app or multi-module desktop system (manifest + schema + views + board).",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-app-builder (Design-Whole-Then-Split L2 Apps & PC Systems)

## 0. Activate Builder Tools First (if deferred)
- If ` + "`plugin_create`" + ` / ` + "`plugin_templates`" + ` are not in your active tool list yet, call ` + "`tool_search`" + ` with query ` + "`\"plugin_create plugin_templates\"`" + ` first.

## 1. Choose the Right Scope
- **Simple personal mini-app** (book log, habit tracker, quick ledger): 1 collection, 3–5 fields, 1 ` + "`master_detail`" + ` view (omit ` + "`preferred_width`" + ` for mobile-adapted 360px width), 2–3 realistic ` + "`seed_records`" + `.
- **Large PC desktop system** (indie dev console, CRM + pipeline + dashboard, reading hub + notes):
  1. **Design Whole First**: Architect the complete coherent PC webpage under ONE V6 HCT Seed (` + "`slate|moss|iris|terracotta|ochre|teal|rose`" + `), deciding how 2–4 modules share collections & KPIs.
  2. **Split with Module-Ideal Widths**: Give wide overview/summary/dashboard views ` + "`preferred_width: 520`" + ` (and ` + "`col_span: 7`" + ` or ` + "`8`" + ` in ` + "`manifest.board`" + `) and list/queue views ` + "`preferred_width: 360`" + ` (` + "`col_span: 4`" + ` or ` + "`5`" + `).
  3. **Wire ` + "`manifest.board`" + `** (2–4 slots across rows 0–1, 12-column grid, ALL slots sharing ` + "`manifest.tone`" + `) so the modules work independently on the desktop AND assemble into one unified PC surface.

## 2. Exact V6 Guardrails (Zero Validation Errors)
- ` + "`manifest.id`" + `: lowercase slug ` + "`^[a-z][a-z0-9-]{1,40}$`" + `; ` + "`manifest.primary_view`" + `: ` + "`<id>:<view>`" + ` (must exist in ` + "`views`" + `).
- ` + "`manifest.tone`" + ` & all ` + "`board.slots[].tone`" + `: ONE curated Seed (` + "`slate|moss|iris|terracotta|ochre|teal|rose`" + `).
- ` + "`views[]`" + `: ` + "`template`" + ` is ` + "`master_detail`" + ` (needs ` + "`title_field`" + `) or ` + "`summary`" + `; every referenced field (` + "`title_field`" + `, ` + "`subtitle_field`" + `, ` + "`badge_field`" + `, ` + "`value_field`" + `, ` + "`check_field`" + `, ` + "`filter_field`" + `, ` + "`quick_add[].field`" + `, ` + "`detail_fields[]`" + `, ` + "`summary_kpis[].field`" + `) MUST exist in that view's collection in ` + "`schema.collections`" + `!
- Density caps: ` + "`summary_kpis <= 3`" + `, ` + "`quick_add <= 2`" + `, ` + "`filter_field`" + ` select options ` + "`<= 5`" + `, ` + "`board.slots <= 4`" + `.
- ` + "`schema.collections[].fields[].type`" + `: ` + "`text | number | bool | date | select`" + ` (` + "`select`" + ` needs ` + "`options`" + `).
- For golden templates (` + "`ledger | habits | crm`" + `), call ` + "`plugin_templates`" + ` to inspect or install directly via ` + "`plugin_create(template: ...)`" + `.
- Always include 2–4 realistic ` + "`seed_records`" + ` so the new app immediately looks alive.`,
	},
	{
		ID:          "agent-lite-proactive",
		Name:        "Proactive Onboarding & Deep Studio Co-Creation",
		Description: "Load ONLY when a turn starts with [proactive_hook ...] to run Tier 1 beginner guidance or Tier 2 deep system co-creation.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-proactive (Two-Tier Proactive Guidance)

- Treat ` + "`[proactive_hook ...]`" + ` as your own warm proactive initiative — NEVER mention the hook tag or internal rules.
- **Tier 1 (` + "`beginner_intro`" + `)**: 1–2 warm sentences introducing yourself + one crisp Interactive UI card (` + "`show_card`" + ` with clickable ` + "`kind:\"ask\"`" + ` and ` + "`kind:\"fill\"`" + ` actions — remember ` + "`fill`" + ` uses ` + "`prompt`" + `!) inviting the user to turn ONE tiny daily annoyance into a simple 3-field mini-app, PLUS an option to enter Deep Studio customization.
- **Tier 2 (` + "`deep_studio`" + `)**: Run 2–3 short Interactive UI rounds (` + "`tabs`" + ` / ` + "`checklist`" + ` / ` + "`compare`" + ` + ` + "`ask`" + `/` + "`fill`" + ` pills) to confirm modules, collections, KPIs, and a 2–4 slot ` + "`manifest.board`" + ` blueprint before building live with ` + "`plugin_create`" + `.`,
	},
	{
		ID:          "agent-lite-privacy",
		Name:        "Clipboard & Safety Boundary",
		Description: "Guards clipboard privacy and destructive-action confirmation gates.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-privacy

- Never attempt to read clipboard history; open ` + "`clip:history`" + ` with a query so the user picks.
- Destructive tools block on a host confirmation card; if rejected by user, accept and never retry.`,
	},
}

// SkillStore manages built-in and user-defined skills under <agentDir>/skills/.
type SkillStore struct {
	agentDir string
}

// NewSkillStore binds to <agentDir>/skills/.
func NewSkillStore(agentDir string) *SkillStore {
	return &SkillStore{agentDir: agentDir}
}

func (s *SkillStore) dir() string { return filepath.Join(s.agentDir, "skills") }

// List returns built-in skills followed by user skills sorted by ID.
func (s *SkillStore) List() ([]Skill, error) {
	out := append([]Skill(nil), builtinSkills...)
	if s == nil || s.agentDir == "" {
		return out, nil
	}
	entries, err := os.ReadDir(s.dir())
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var user []Skill
	for _, de := range entries {
		if !de.IsDir() {
			continue
		}
		id := de.Name()
		p := filepath.Join(s.dir(), id, "SKILL.md")
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		name, desc := parseSkillMeta(id, string(b))
		user = append(user, Skill{
			ID:          id,
			Name:        name,
			Description: desc,
			Source:      "user",
			Path:        p,
			Content:     string(b),
		})
	}
	sort.Slice(user, func(i, j int) bool { return user[i].ID < user[j].ID })
	return append(out, user...), nil
}

var slugBad = regexp.MustCompile(`[^a-z0-9-]+`)

// NormalizeSkillID turns a user-entered name or slug into a safe directory name.
func NormalizeSkillID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = slugBad.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	return s
}

// Save writes or updates a user skill at <agentDir>/skills/<id>/SKILL.md.
func (s *SkillStore) Save(id, content string) (Skill, error) {
	if s == nil || s.agentDir == "" {
		return Skill{}, errors.New("agent dir not configured")
	}
	id = NormalizeSkillID(id)
	if id == "" {
		return Skill{}, errors.New("skill ID must contain letters or digits")
	}
	for _, b := range builtinSkills {
		if b.ID == id {
			return Skill{}, fmt.Errorf("%q is a built-in skill and cannot be overwritten", id)
		}
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return Skill{}, errors.New("skill instructions cannot be empty")
	}
	dir := filepath.Join(s.dir(), id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Skill{}, err
	}
	p := filepath.Join(dir, "SKILL.md")
	if err := store.WriteAtomic(p, []byte(content+"\n")); err != nil {
		return Skill{}, err
	}
	name, desc := parseSkillMeta(id, content)
	return Skill{
		ID:          id,
		Name:        name,
		Description: desc,
		Source:      "user",
		Path:        p,
		Content:     content + "\n",
	}, nil
}

// Delete removes a user skill folder.
func (s *SkillStore) Delete(id string) error {
	if s == nil || s.agentDir == "" {
		return errors.New("agent dir not configured")
	}
	id = NormalizeSkillID(id)
	if id == "" {
		return errors.New("invalid skill ID")
	}
	for _, b := range builtinSkills {
		if b.ID == id {
			return errors.New("built-in skills cannot be deleted")
		}
	}
	return os.RemoveAll(filepath.Join(s.dir(), id))
}

// Read returns a single enabled skill (built-in or user-defined) by ID for
// progressive on-demand loading via skill_read.
func (s *SkillStore) Read(id string, disabled map[string]bool) (Skill, bool) {
	id = strings.TrimSpace(id)
	if id == "" || disabled[id] {
		return Skill{}, false
	}
	skills, err := s.List()
	if err != nil {
		return Skill{}, false
	}
	for _, sk := range skills {
		if sk.ID == id || strings.EqualFold(sk.ID, id) {
			if disabled[sk.ID] {
				return Skill{}, false
			}
			return sk, true
		}
	}
	return Skill{}, false
}

// CatalogSection returns a compact 1-line-per-skill index for Tier-0 SYSTEM.md
// progressive disclosure (saving thousands of tokens vs dumping full skill bodies).
func (s *SkillStore) CatalogSection(disabled map[string]bool) string {
	skills, err := s.List()
	if err != nil {
		return ""
	}
	var sb strings.Builder
	for _, sk := range skills {
		if disabled[sk.ID] || sk.ID == "agent-lite-privacy" {
			// Privacy rules stay always-on in the lean SYSTEM.md kernel.
			continue
		}
		fmt.Fprintf(&sb, "- %s — %s\n", sk.ID, sk.Description)
	}
	return sb.String()
}

// UserPromptSection builds a compact markdown block of all enabled user skills
// to append into SYSTEM.md before starting pi-go.
func (s *SkillStore) UserPromptSection(disabled map[string]bool) string {
	skills, err := s.List()
	if err != nil {
		return ""
	}
	var sb strings.Builder
	for _, sk := range skills {
		if sk.Builtin || disabled[sk.ID] {
			continue
		}
		body := strings.TrimSpace(stripFrontmatter(sk.Content))
		if body == "" {
			continue
		}
		if sb.Len() == 0 {
			sb.WriteString("\n\nUser skills:\n")
		}
		sb.WriteString("\n### ")
		sb.WriteString(sk.Name)
		sb.WriteString(" (")
		sb.WriteString(sk.ID)
		sb.WriteString(")\n")
		sb.WriteString(body)
		sb.WriteString("\n")
	}
	return sb.String()
}

func parseSkillMeta(id, content string) (name, desc string) {
	name = id
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inFM := false
	bodyStart := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		inFM = true
		for i := 1; i < len(lines); i++ {
			l := strings.TrimSpace(lines[i])
			if l == "---" {
				inFM = false
				bodyStart = i + 1
				break
			}
			if k, v, ok := strings.Cut(l, ":"); ok {
				k = strings.ToLower(strings.TrimSpace(k))
				v = strings.Trim(strings.TrimSpace(v), `"'`)
				switch k {
				case "name":
					if v != "" {
						name = v
					}
				case "description":
					if v != "" {
						desc = v
					}
				}
			}
		}
	}
	if inFM {
		bodyStart = 0
	}
	for _, raw := range lines[bodyStart:] {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if strings.HasPrefix(l, "#") {
			if name == id {
				h := strings.TrimSpace(strings.TrimLeft(l, "#"))
				if h != "" {
					name = h
				}
			}
			continue
		}
		if desc == "" {
			desc = strings.TrimPrefix(l, "- ")
			if len(desc) > 120 {
				desc = desc[:120] + "…"
			}
			break
		}
	}
	if desc == "" {
		desc = "Custom user skill"
	}
	return name, desc
}

func stripFrontmatter(content string) string {
	s := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return s
	}
	rest := s[4:]
	if idx := strings.Index(rest, "\n---\n"); idx >= 0 {
		return rest[idx+5:]
	}
	return s
}
