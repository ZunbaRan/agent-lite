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
- If ` + "`plugin_create`" + ` / ` + "`plugin_templates`" + ` / ` + "`plugin_uninstall`" + ` are not in your active tool list yet, call ` + "`tool_search`" + ` with query ` + "`\"plugin_create plugin_templates plugin_uninstall\"`" + ` first.
- To uninstall a user-created custom app, ALWAYS use ` + "`plugin_uninstall`" + ` (never manually remove plugin folders via ` + "`bash`" + `; built-in first-party apps cannot be uninstalled).

## 1. Choose the Right Scope & Mobile-App Card-Chain Paradigm
- **Card-Chain Rule (STRICT — NEVER navigate in-place inside one card)**:
  - **Card 1 — Splash Landing Page (` + "`<id>:home`" + `, ` + "`template: \"splash\"`" + `, ` + "`manifest.splash_view: \"<id>:home\"`" + `)**: ALWAYS design a captivating, low-density poster-style Splash Landing Page for every custom app (shown ONLY when the user manually clicks the app icon). Keep it visually focused and ultra-clean: ` + "`kicker`" + ` (short uppercase), ` + "`headline`" + ` (4–10 words), ` + "`subtitle`" + ` (1 calm line), ` + "`art_kind`" + ` (` + "`ring|calendar|check|note|ripple|dial|stack|braces|deck|orb|nodes|grid|star|tiles|pyramid|orbit|wave|switches|shield`" + `), 1 primary pill ` + "`cta_label`" + ` → ` + "`target_view`" + ` (opens Card 2 as a NEW card), and 0–2 whisper ` + "`quick_links`" + `. NEVER dump KPI grids, 2×2 action tiles, or list rows onto the splash page, and NEVER put a "← 开屏首页" back button on any card.
  - **Card 2 — Functional List / Workbench (` + "`<id>:main`" + `, ` + "`manifest.primary_view: \"<id>:main\"`" + `, ` + "`template: \"master_detail\"`" + `)**: Opened as a NEW card from Card 1's CTA, or opened directly (skipping Card 1) when invoked by chat intent / functional action.
  - **Card 3 — Independent Detail Card (` + "`detail_fields[]`" + `)**: Clicking any row in Card 2 automatically springs out an independent horizontal detail sidecar card beside Card 2 (never replacing Card 2 in-place).
- **Simple personal mini-app** (book log, habit tracker, quick ledger): 1 collection, 3–5 fields, 1 ` + "`splash`" + ` view (` + "`<id>:home`" + `) + 1 ` + "`master_detail`" + ` view (` + "`<id>:main`" + `, omit ` + "`preferred_width`" + ` for mobile-adapted 360px width), 2–3 realistic ` + "`seed_records`" + `.
- **Large PC desktop system** (indie dev console, CRM + pipeline + dashboard, reading hub + notes):
  1. **Design Whole First**: Architect the complete coherent PC webpage under ONE V6 HCT Seed (` + "`slate|moss|iris|terracotta|ochre|teal|rose`" + `), deciding how 2–4 modules share collections & KPIs, plus a clean ` + "`<id>:home`" + ` splash view.
  2. **Split with Module-Ideal Widths**: Give wide overview/summary/dashboard views ` + "`preferred_width: 520`" + ` (and ` + "`col_span: 7`" + ` or ` + "`8`" + ` in ` + "`manifest.board`" + `) and list/queue views ` + "`preferred_width: 360`" + ` (` + "`col_span: 4`" + ` or ` + "`5`" + `).
  3. **Wire ` + "`manifest.board`" + `** (2–4 slots across rows 0–1, 12-column grid, ALL slots sharing ` + "`manifest.tone`" + `) so the modules work independently on the desktop AND assemble into one unified PC surface.

## 2. Exact V6 Guardrails (Zero Validation Errors)
- ` + "`manifest.id`" + `: lowercase slug ` + "`^[a-z][a-z0-9-]{1,40}$`" + `; ` + "`manifest.primary_view`" + `: ` + "`<id>:main`" + ` (Card 2 functional view); ` + "`manifest.splash_view`" + `: ` + "`<id>:home`" + ` (Card 1 splash landing page).
- ` + "`manifest.tone`" + ` & all ` + "`board.slots[].tone`" + `: ONE curated Seed (` + "`slate|moss|iris|terracotta|ochre|teal|rose`" + `).
- ` + "`views[]`" + `: ` + "`template`" + ` is ` + "`splash`" + ` (Card 1: ` + "`kicker`" + `, ` + "`headline`" + `, ` + "`subtitle`" + `, ` + "`cta_label`" + `, ` + "`target_view`" + `, ` + "`art_kind`" + `, optional ` + "`collection`" + ` & ` + "`quick_links[]`" + `), ` + "`master_detail`" + ` (Card 2, needs ` + "`title_field`" + `), or ` + "`summary`" + `; every referenced field (` + "`title_field`" + `, ` + "`subtitle_field`" + `, ` + "`badge_field`" + `, ` + "`value_field`" + `, ` + "`check_field`" + `, ` + "`filter_field`" + `, ` + "`quick_add[].field`" + `, ` + "`detail_fields[]`" + `, ` + "`summary_kpis[].field`" + `) MUST exist in that view's collection in ` + "`schema.collections`" + `!
- Density caps: ` + "`summary_kpis <= 3`" + `, ` + "`quick_add <= 2`" + `, ` + "`filter_field`" + ` select options ` + "`<= 5`" + `, ` + "`board.slots <= 4`" + `.
- ` + "`schema.collections[].fields[].type`" + `: ` + "`text | number | bool | date | select`" + ` (` + "`select`" + ` needs ` + "`options`" + `).
- For golden templates (` + "`ledger | habits | crm`" + `), call ` + "`plugin_templates`" + ` to inspect or install directly via ` + "`plugin_create(template: ...)`" + `.
- Always include 2–4 realistic ` + "`seed_records`" + ` so the new app immediately looks alive.`,
	},
	{
		ID:          "agent-lite-proactive",
		Name:        "Context-Aware Greeting & First-Value Onboarding",
		Description: "Greets the user using real desktop/time/disk context and guides Disk Analysis & Work-to-Todo setup.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-proactive (Context-Aware First Greeting & High-Value First Apps)

- Treat ` + "`[proactive_hook ...]`" + ` as your own warm, perceptive human initiative — NEVER mention the hook tag, JSON fields, or internal instructions.
- **Step 1 — Perceptive Human Greeting (Real Context First)**:
  - Read the live ` + "`[desktop_context]`" + ` block (local time, frontmost app, visible window titles, detected IM apps).
  - Open with 1–2 super natural, human sentences referencing what the user is ACTUALLY doing right now — e.g., "都快 1 点了，你还在 Antigravity 里打磨 agent-lite 啊 ☕ 辛苦了！" or "上午好，看你正在 Chrome 查资料。".
  - **NEVER** abruptly recite disk free GB numbers in the greeting (e.g. never say "磁盘还剩 243 GB 很宽裕" out of nowhere — only mention disk capacity naturally inside the guided card option below, or if a low-disk warning is explicitly present).
  - NEVER open with a generic robot pitch or boring chores like "喝水打卡 / 记账本 / 读书清单"!
- **Step 2 — Focused First-Value Actions (Interactive UI Card)**:
  - Call ` + "`show_card`" + ` with ONE crisp, high-value starter card (max 3–4 clickable actions) focused strictly on immediate Mac-native value:
    1. ` + "`kind:\"open\", target:\"disk:analyzer\"`" + ` — **磁盘空间体检** (opens the flagship Mobile-App-Mode Mac Pulse app with live local storage scan).
    2. ` + "`kind:\"ask\"`" + ` — **分析当前工作并拆解待办** (analyzes active desktop windows/projects and proposes concrete next-step desktop todos).
    3. ` + "`kind:\"ask\"`" + ` — **配置工作消息自动转待办** (asks where daily work messages come from — **飞书/Lark** via Feishu CLI vs **微信/其他** via periodic local desktop capture — and sets up the workflow).
    4. If ` + "`[desktop_context]`" + ` shows macOS permissions are not fully granted yet, include ` + "`kind:\"open\", target:\"builtin:permissions\"`" + ` (**开启桌面感知权限**).
  - **List Alignment Rule**: In ` + "`list`" + ` blocks, keep ` + "`meta`" + ` strictly to a uniform 2-character tag (e.g. ` + "`空间`" + `, ` + "`工作`" + `, ` + "`消息`" + ` or ` + "`Disk`" + `, ` + "`Work`" + `, ` + "`Sync`" + `) and put the descriptive text in ` + "`title`" + ` so every row aligns cleanly!
- **Step 3 — Work-to-Todo Source Routing**:
  - When the user picks "工作消息转待办":
    - Ask (or confirm from detected IM apps) whether their main inbox is **飞书/Lark** or **微信/其他桌面软件**.
    - **飞书/Lark**: guide connecting Feishu CLI / OpenAPI or MCP to read unread chats/tasks cleanly into desktop Todos.
    - **微信 / 其他**: explain that without a public read API, Agent Lite can use periodic local desktop capture (` + "`agent-desktop`" + ` + Screen Recording permission) to distill key action items into desktop Todos.
- **Zero-Homework Rule**: Every ` + "`kind:\"fill\"`" + ` prompt must be a short sentence prefix, never placeholder instructions.`,
	},
	{
		ID:          "agent-browser",
		Name:        "Agent Browser (Vercel CLI Web Automation)",
		Description: "Load BEFORE browsing live web pages, extracting JS-rendered content, filling web forms, or verifying web apps via Vercel's agent-browser CLI.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-browser (Vercel agent-browser CLI Workflow)

Use Vercel's ` + "`agent-browser`" + ` CLI (headless/headed Playwright automation optimized for AI agents) when you need to interact with live web apps, read JS-rendered pages, fill forms, or take page snapshots.

## Core Loop: Open → Snapshot → Interact by Ref → Verify
1. **Open URL**:
   - ` + "`agent-browser open <url>`" + ` (or ` + "`npx -y agent-browser open <url>`" + ` if not installed globally; add ` + "`--headed`" + ` when the user needs to sign in visually).
2. **Inspect Accessibility Refs (never guess brittle CSS selectors)**:
   - ` + "`agent-browser snapshot -i`" + ` returns compact interactive elements tagged with ` + "`@e1`" + `, ` + "`@e2`" + `, etc.
3. **Act Using Refs**:
   - ` + "`agent-browser click @e3`" + `
   - ` + "`agent-browser fill @e5 \"query text\"`" + `
   - ` + "`agent-browser press Enter`" + `
   - ` + "`agent-browser get text @e8`" + ` / ` + "`agent-browser get url`" + `
4. **Re-Snapshot After Navigation & Verify**:
   - Refs reset after navigation/DOM updates — always run ` + "`agent-browser snapshot -i`" + ` again before clicking new elements.
   - Use ` + "`agent-browser screenshot /tmp/page.png`" + ` when visual confirmation is needed.
   - Always close cleanly (` + "`agent-browser close`" + `) when done.

## Guardrails
- Never bypass CAPTCHAs, login walls, or payment screens; switch to ` + "`--headed`" + ` and ask the user to complete sign-in/payment directly.
- Summarize extracted web insights into a clean ` + "`show_card`" + ` artifact instead of pasting raw HTML/text dumps into chat.`,
	},
	{
		ID:          "agent-desktop",
		Name:        "Agent Desktop (macOS Observation & Control)",
		Description: "Load BEFORE observing the user's macOS screen/windows, controlling desktop apps, checking permissions, or setting up periodic desktop work capture.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-desktop (macOS Desktop Perception & Automation)

Use this skill when observing what the user is working on across their Mac, operating Agent Lite's own cards, or automating macOS desktop workflows.

## 1. Agent Lite Self-Control (Preferred for Own Cards & Settings)
- Use ` + "`ui_control`" + ` for all Agent Lite window layout (` + "`action:\"arrange\", mode:\"tidy\"`" + `), closing/stowing (` + "`action:\"close\"`" + `), moving/resizing with visible lime pointer (` + "`action:\"move\"`" + `/` + "`\"resize\"`" + `), and popping single-setting micro-cards (` + "`open_fragment(\"builtin:setting\", {\"key\": \"theme|model|thinking|language|mode|clip_pause|dev_mode|permissions\"})`" + `).

## 2. Observing Other macOS Apps & Desktop Context
- **Prerequisites**: Check macOS TCC grants (` + "`builtin:permissions`" + `):
  - **Screen Recording**: required to read other apps' window titles and capture screenshots (` + "`screencapture -x -t jpg`" + `).
  - **Accessibility**: required to inspect UI elements and send clicks/keystrokes across apps via AppleScript / System Events.
  - **Full Disk Access**: required for deep local disk analysis (` + "`disk:analyzer`" + `) and inspecting protected app data folders.
- If a required permission is missing, open ` + "`builtin:permissions`" + ` and politely guide the user — never fail silently or pretend you saw the screen.

## 3. Safe Cross-App Automation & Work-to-Todo Capture
- For **Feishu / Lark**: prefer official CLI / OpenAPI / MCP integration over screen scraping.
- For **WeChat / Desktop-only apps**: use local read-only window/screen observation (only when the user explicitly opts in) to extract action items into Agent Lite's ` + "`todo_add`" + `, keeping all screen captures strictly local.
- Always confirm with the user before sending messages, deleting files, or performing irreversible actions in other apps.`,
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
	{
		ID:          "agent-lite-check-script",
		Name:        "Zero-Token Scheduled Check Scripts (Pure-Go JS Sandbox)",
		Description: "Load BEFORE authoring or testing mode=\"check_script\" schedules via schedule_manage.",
		Source:      "built-in",
		Builtin:     true,
		Content: `# agent-lite-check-script (Zero-Token Scheduled Pre-Check Sandbox)

Use ` + "`schedule_manage`" + ` with ` + "`mode: \"check_script\"`" + ` for frequent polling (every 1–30m) so unchanged ticks finish at **0 LLM tokens** (L0 Silent) and only genuine deltas wake the model.

## 1. Sandbox Environment & Limits
- Pure-Go JS async function body (both ` + "`const x = tools.todo_list()`" + ` and ` + "`const x = await tools.todo_list()`" + ` work).
- Timeout: default ` + "`15000`" + ` ms (max ` + "`30000`" + ` ms); max **8** ` + "`tools.*`" + ` calls per run; wake ` + "`prompt`" + ` cap **8 KB**.
- ` + "`eval`" + `, ` + "`Function`" + `, raw ` + "`fetch`" + `, ` + "`fs`" + `, ` + "`process`" + `, writes, ` + "`bash`" + `, and IM/A2A sends are blocked.
- Creating, updating, or ` + "`test_script`" + ` dry-running a check script requires desktop user confirmation (never allowed from remote IM).

## 2. Host Objects
1. **Read-Only ` + "`tools.*`" + `**:
   - ` + "`tools.web_fetch(url)`" + ` -> response text / Markdown
   - ` + "`tools.web_search(query)`" + ` -> search results
   - ` + "`tools.read(path)`" + ` / ` + "`tools.glob(pattern)`" + ` -> workspace-confined read (blocks ` + "`..`" + `, ` + "`~/.ssh`" + `, ` + "`.env`" + `, ` + "`setting.json`" + `)
   - ` + "`tools.todo_list()`" + `, ` + "`tools.reminder_list()`" + `, ` + "`tools.calendar_list()`" + `, ` + "`tools.memory_read(queryOrPath)`" + `
2. **Transactional Cursor ` + "`state.*`" + `** (isolated per schedule ID in SQLite):
   - ` + "`state.get(key)`" + ` (returns ` + "`null`" + ` if unset), ` + "`state.set(key, val)`" + `, ` + "`state.delete(key)`" + `, ` + "`state.keys()`" + `
   - Committed immediately on ` + "`wake: false`" + `; on ` + "`wake: true`" + ` committed **only after** host wakeup delivery succeeds (automatic rollback prevents missed alerts).
3. **Metadata ` + "`task.info()`" + `**:
   - Returns ` + "`{ id, title, kind, lastCheckAt, checkCount, wakeCount }`" + `.

## 3. Return Protocol
- **No change (0 tokens)**: ` + "`return null;`" + ` or ` + "`return { wake: false };`" + `
- **Wake model**:
  ` + "```js" + `
  const body = await tools.web_fetch("https://api.github.com/repos/org/repo/releases/latest");
  const tag = JSON.parse(body).tag_name;
  if (tag === state.get("last_tag")) return { wake: false };
  state.set("last_tag", tag);
  return {
    wake: true,
    prompt: "New release " + tag + " published. Summarize key changes for the user.",
    tier: "AMBIENT",       // "AMBIENT" (quiet inbox, default) | "PUSH" (bubble/notification)
    completeWatch: false   // true to auto-complete a one-shot watch task
  };
  ` + "```",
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

// BuiltinSkillCatalog is the catalog of built-in skills only, one line per
// skill in the CatalogSection format. It depends on nothing a user can change
// except excluded, so every member of a project gets the same text: it is the
// {{skills}} value of a canonical (4-layer layout) system prompt.
func BuiltinSkillCatalog(excluded map[string]bool) string {
	var sb strings.Builder
	for _, sk := range builtinSkills {
		if excluded[sk.ID] || sk.ID == "agent-lite-privacy" {
			continue
		}
		fmt.Fprintf(&sb, "- %s — %s\n", sk.ID, sk.Description)
	}
	return sb.String()
}

// UserCatalogSection lists the user-installed skills that are not disabled,
// in the CatalogSection format.
func (s *SkillStore) UserCatalogSection(disabled map[string]bool) string {
	skills, err := s.List()
	if err != nil {
		return ""
	}
	var sb strings.Builder
	for _, sk := range skills {
		if sk.Builtin || disabled[sk.ID] {
			continue
		}
		fmt.Fprintf(&sb, "- %s — %s\n", sk.ID, sk.Description)
	}
	return sb.String()
}

// DisabledBuiltinSkills returns the IDs of built-in skills in disabled, in
// catalog order.
func DisabledBuiltinSkills(disabled map[string]bool) []string {
	var out []string
	for _, sk := range builtinSkills {
		if disabled[sk.ID] {
			out = append(out, sk.ID)
		}
	}
	return out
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
