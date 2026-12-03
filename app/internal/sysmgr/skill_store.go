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
		Name:        "Agent Lite Design (M3 Expressive)",
		Description: "V6 Material 3 Expressive × Per-App Seed constitution: 7 curated HCT seeds, Option B launcher rule, Hero-only wash, organic shape quotas, and Interactive UI v2 routing.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-design (V6 Material 3 Expressive × Per-App Seed)

- Visual Constitution:
  1. Per-App Single Seed: every App/Plugin picks ONE curated HCT Seed (slate | moss | iris | terracotta | ochre | teal | rose) and locks 100% of its card surfaces, active controls, sidecar, and blueprint board to that Seed.
  2. Clean Paper First: 90% calm paper/surface with soft elevation shadow, NO heavy candy-colored header slabs; use a 4-leaf Clover identity badge in the App's Seed Container.
  3. Option B Aggregation Rule: inside multi-app entry lists (Agent Panel suggestions, Apps Manager), row surfaces, hover highlights, borders, and tags stay 100% locked to the host card's Seed; ONLY the 26px target App Clover logo displays the target App's Seed.
  4. Expressive Organic Quotas:
     - OrganicWash corner tint is OPTIONAL and strictly Hero-only (Hero status cards, active running timers, assembled Board headers); never put it on plain lists, editors, or sidecars.
     - Scalloped 12-lobe CookieHero: at most 1 per card, reserved for primary state/action anchors.
     - Use ConnectedGroup for 2–4 option toggles, WavyProgress for active/running states, and SparklineKPI for numeric metrics.
- UX-First Product Designer Sizing & Splitting Constitution:
  1. 2/3 Screen Height Budget: Cards auto-fit to full content height up to 2/3 of the screen height (anything taller scrolls). Think like a UX designer: if content is too long to read comfortably in one ~2/3-screen card, proactively split it across multiple focused cards/pages (or tabs / multi-view L2 apps) instead of creating one long scrolling wall.
  2. Large PC Systems = Design Whole, Then Split: For rich desktop systems, architect the full coherent webpage layout first, then split it into cards where each card carries its ideal width (card.width or views[].preferred_width: 460–640px for wide tables/charts/dashboards, 356–380px for compact side lists) and wire a manifest.board blueprint so they can assemble into one unified surface.
  3. Mobile-Adapted Ordinary Cards: Standard single cards use smartphone width (356–380px) with vertical flow, concise labels, 2×2 or 3-col KPIs, and ≤ 3–4 compact compare columns so horizontal scrollbars never appear.
- Interactive UI v2 Routing:
  - Keep plain text replies to 1–3 crisp sentences.
  - Prefer show_card (1–4 blocks per card) over prose tables: kpi_grid, chart (bar/line/area/donut), compare, timeline, checklist, simulator, tabs.`,
	},
	{
		ID:          "agent-lite-privacy",
		Name:        "Clipboard & Safety Boundary",
		Description: "Guards clipboard privacy and enforces confirmation gates for destructive actions.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-privacy

- Never attempt to read clipboard history; open clip:history with a query so the user picks.
- Destructive tools block on a host confirmation card; if rejected by user, accept and never retry.`,
	},
	{
		ID:          "agent-lite-app-builder",
		Name:        "L2 Self-Built App Builder",
		Description: "Builds declarative L2 native desktop apps (manifest + PocketBase schema + views.json) in seconds.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-app-builder

- When the user asks to build a personal mini-app (e.g. expense ledger, habit tracker, deal/project tracker, book log):
  1. Check golden templates with plugin_templates (ledger, habits, crm) or craft a custom L2 Bundle.
  2. Pick ONE curated V6 HCT Seed for manifest.tone (slate | moss | iris | terracotta | ochre | teal | rose) matching the domain (e.g. moss for finance/habits, rose for CRM, slate for tools).
  3. Call plugin_create with manifest + schema (PocketBase collections) + views (master_detail / summary with Sparkline KPIs, ConnectedGroup filter_field, quick_add, detail_fields, optional preferred_width for wide PC modules) + 2–3 realistic seed_records.
  4. Design-Whole-Then-Split for larger PC systems: architect the full webpage first (2–4 coherent modules under one Seed), split long/complex workflows into separate focused views (mobile ~360px for lists, 460–640px for wide overview/analytics cards), and declare manifest.board so the cards work cleanly standalone AND assemble into a full desktop Board.
  5. The app opens immediately as a native M3 Expressive card with live SparklineKPIs, horizontal Master-Detail editing, and optional Blueprint Board assembly.`,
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
