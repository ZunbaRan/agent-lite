package shell

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/applog"
	"agentlite/internal/theme"
)

// ==================== COMPOSABLE TEAR-OUT / DOCK-BACK SURFACES ====================
//
// Every L3 Board module, Project workspace, Settings category, and individual
// Setting item has a canonical Surface ID and ONE single-source-of-truth
// renderer that works identically inside Board (HostBoard) or torn out onto
// the desktop as a floating card (HostFloatingCard) via "surface:<id>".

type SurfaceHost string

const (
	HostBoard        SurfaceHost = "board"
	HostFloatingCard SurfaceHost = "floating-card"
)

type SurfaceKind string

const (
	SurfaceKindArtifact    SurfaceKind = "artifact"
	SurfaceKindModule      SurfaceKind = "module"
	SurfaceKindProject     SurfaceKind = "project"
	SurfaceKindSettingsCat SurfaceKind = "settings-category"
	SurfaceKindSettingItem SurfaceKind = "setting-item"
	SurfaceKindBuiltinApp  SurfaceKind = "builtin-app"
	SurfaceKindNote        SurfaceKind = "note"    // note:<noteID>, one sticky note
	SurfaceKindSession     SurfaceKind = "session" // session:<sessID>, one conversation
)

type SurfaceSpec struct {
	ID          string      `json:"id"`
	Kind        SurfaceKind `json:"kind"`
	Title       string      `json:"title"`
	Subtitle    string      `json:"subtitle,omitempty"`
	Category    string      `json:"category,omitempty"`     // settings tab for setting:*
	BoardView   string      `json:"board_view"`             // cView* constant
	TargetParam string      `json:"target_param,omitempty"` // projectID | settingsTab | settingItemID
	DefaultW    int         `json:"default_w"`
	DefaultH    int         `json:"default_h"`
	Tone        string      `json:"tone,omitempty"`
	Seed        string      `json:"seed,omitempty"`
}

type SurfaceStatus struct {
	ID         string      `json:"id"`
	FragmentID string      `json:"fragment_id"`
	Instance   string      `json:"instance,omitempty"`
	Kind       SurfaceKind `json:"kind"`
	Title      string      `json:"title"`
	TornOut    bool        `json:"torn_out"`
	Stowed     bool        `json:"stowed,omitempty"`
}

type surfaceExtState struct {
	renderHost SurfaceHost
	fragment   *fragment                 // the floating card being built; nil on the Board
	depth      int                       // nesting of surface builds; 0 between builds
	panes      map[*ui.Context]*cardPane // card windows, for event handlers
	skillBase  map[string]string         // by skill ID: the file text its draft started from
}

var (
	surfaceExtMu sync.Mutex
	surfaceExts  = map[*Shell]*surfaceExtState{}
)

func surfaceExt(s *Shell) *surfaceExtState {
	surfaceExtMu.Lock()
	st, ok := surfaceExts[s]
	surfaceExtMu.Unlock()
	if ok {
		return st
	}
	surfaceExtMu.Lock()
	defer surfaceExtMu.Unlock()
	if st, ok = surfaceExts[s]; ok {
		return st
	}
	st = &surfaceExtState{renderHost: HostBoard}
	surfaceExts[s] = st
	return st
}

func (s *Shell) currentSurfaceHost() SurfaceHost {
	st := surfaceExt(s)
	if st.renderHost == "" {
		return HostBoard
	}
	return st.renderHost
}

func (s *Shell) renderWithSurfaceHost(host SurfaceHost, fn func()) {
	seed := ""
	if host == HostBoard {
		seed = s.currentConsoleViewSeed()
	} else if len(lookStack) > 0 {
		seed = curLook().Identity.Name
	}
	s.renderWithSurfaceHostSeed(host, seed, fn)
}

func (s *Shell) renderWithSurfaceHostSeed(host SurfaceHost, seed string, fn func()) {
	// Inside a card, nested surfaces belong to the same card.
	s.renderWithSurfaceFragment(host, seed, surfaceExt(s).fragment, fn)
}

// ==================== PURE SURFACE ID NORMALIZATION ====================

var settingIDAliases = map[string]string{
	"model":              "default-model",
	"model-thinking":     "default-model",
	"model_thinking":     "default-model",
	"thinking":           "default-model",
	"think":              "default-model",
	"default_model":      "default-model",
	"default-model":      "default-model",
	"theme":              "theme-skin",
	"skin":               "theme-skin",
	"mode":               "theme-skin",
	"theme_skin":         "theme-skin",
	"theme-skin":         "theme-skin",
	"ball":               "floating-ball",
	"dock-icon":          "floating-ball",
	"dock_icon":          "floating-ball",
	"dock":               "floating-ball",
	"floating_ball":      "floating-ball",
	"floating-ball":      "floating-ball",
	"lang":               "language",
	"language":           "language",
	"api_key":            "api-key",
	"apikey":             "api-key",
	"key":                "api-key",
	"api-key":            "api-key",
	"provider":           "providers",
	"providers":          "providers",
	"custom_api":         "providers",
	"openai_auth":        "providers",
	"antigravity_acp":    "providers",
	"devmode":            "developer-mode",
	"dev_mode":           "developer-mode",
	"dev-mode":           "developer-mode",
	"developer":          "developer-mode",
	"developer_mode":     "developer-mode",
	"developer-mode":     "developer-mode",
	"smart_suggest":      "smart-suggest",
	"suggest":            "smart-suggest",
	"suggestions":        "smart-suggest",
	"smart-suggest":      "smart-suggest",
	"auto_approve":       "auto-approve-local",
	"auto-approve":       "auto-approve-local",
	"auto_approve_local": "auto-approve-local",
	"auto-approve-local": "auto-approve-local",
	"permissions":        "perm-screen",
	"permission":         "perm-screen",
	"perms":              "perm-screen",
	"perm":               "perm-screen",
	"perm_screen":        "perm-screen",
	"perm-screen":        "perm-screen",
	"clip_paused":        "clip-record",
	"clip_pause":         "clip-record",
	"clip-pause":         "clip-record",
	"clipboard":          "clip-record",
	"clip_record":        "clip-record",
	"clip-record":        "clip-record",
	"brief":              "morning-brief",
	"today_brief":        "morning-brief",
	"today-brief":        "morning-brief",
	"morning_brief":      "morning-brief",
	"morning-brief":      "morning-brief",
	"review":             "evening-review",
	"today_review":       "evening-review",
	"today-review":       "evening-review",
	"evening_review":     "evening-review",
	"evening-review":     "evening-review",
	"agent_name":         "a2a-name",
	"agent-name":         "a2a-name",
	"a2a_name":           "a2a-name",
	"a2a-name":           "a2a-name",
	"make_room":          "make-room",
	"room":               "make-room",
	"make-room":          "make-room",
	"update_alerts":      "update-alerts",
	"updates":            "update-alerts",
	"update-alerts":      "update-alerts",
	"login":              "channels-launchd",
	"launchd":            "channels-launchd",
	"channels":           "channels-launchd",
	"channels_launchd":   "channels-launchd",
	"channels-launchd":   "channels-launchd",
	"hotkeys":            "global-hotkeys",
	"shortcuts":          "global-hotkeys",
	"global_hotkeys":     "global-hotkeys",
	"global-hotkeys":     "global-hotkeys",
	"mcp":                "mcp-list",
	"mcp_list":           "mcp-list",
	"mcp-list":           "mcp-list",
	"feishu":             "conn-feishu",
	"connectors":         "conn-feishu",
	"conn_feishu":        "conn-feishu",
	"conn-feishu":        "conn-feishu",
	"rules":              "rules-optional",
	"rules_optional":     "rules-optional",
	"rules-optional":     "rules-optional",
	"domains":             "domain-modules",
	"domain_modules":      "domain-modules",
	"domain-modules":      "domain-modules",
	"inline_html_widgets": "inline-html-widgets",
	"inline-html-widgets": "inline-html-widgets",
	"widget_m0_probe":     "widget-m0-probe",
	"widget-m0-probe":     "widget-m0-probe",
}

func normalizeSettingItemID(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	k = strings.TrimPrefix(k, "surface:")
	k = strings.TrimPrefix(k, "setting:")
	k = strings.TrimSpace(k)
	if canon, ok := settingIDAliases[k]; ok {
		return canon
	}
	return k
}

// casedSurfaceSchemes are the schemes whose payload is an opaque ID: only the
// scheme is lowercased, the ID keeps its case.
var casedSurfaceSchemes = []string{
	"artifact:", "note:", "session:", "microapp:",
	"studio:", "studio-artboard:", "readex-lab:", "readex-qa:",
}

// cutSchemeFold is strings.CutPrefix that ignores the prefix's case.
func cutSchemeFold(id, scheme string) (string, bool) {
	if len(id) < len(scheme) || !strings.EqualFold(id[:len(scheme)], scheme) {
		return id, false
	}
	return strings.TrimSpace(id[len(scheme):]), true
}

// NormalizeSurfaceID normalizes any surface or fragment ID into its canonical
// surface ID form (stripping optional "surface:" prefix and mapping ergonomic
// setting aliases). IDs are lowercase, except the payload of a
// casedSurfaceSchemes ID.
func NormalizeSurfaceID(raw string) string {
	id := strings.TrimSpace(raw)
	for {
		rest, ok := cutSchemeFold(id, "surface:")
		if !ok {
			break
		}
		id = rest
	}
	for _, scheme := range casedSurfaceSchemes {
		if payload, ok := cutSchemeFold(id, scheme); ok {
			if payload == "" {
				return ""
			}
			return scheme + payload
		}
	}
	id = strings.ToLower(id)
	if id == "" {
		return ""
	}
	if id == "settings" {
		return "settings:models"
	}
	if strings.HasPrefix(id, "settings:") {
		cat := strings.TrimSpace(strings.TrimPrefix(id, "settings:"))
		if cat == "" {
			return "settings:models"
		}
		if tab := canonSettingsTabOrEmpty(cat); tab != "" {
			cat = tab // today's name of an old tab; unknown tabs stay unknown
		}
		return "settings:" + cat
	}
	if strings.HasPrefix(id, "setting:") {
		item := normalizeSettingItemID(id)
		if item == "" {
			return ""
		}
		return "setting:" + item
	}
	if strings.HasPrefix(id, "project:") {
		pid := strings.TrimSpace(strings.TrimPrefix(id, "project:"))
		if pid == "" {
			return ""
		}
		return "project:" + pid
	}
	if strings.HasPrefix(id, "app:") {
		aid := strings.TrimSpace(strings.TrimPrefix(id, "app:"))
		if aid == "" {
			return ""
		}
		return "app:" + aid
	}
	if strings.HasPrefix(id, "module:") {
		mid := strings.TrimSpace(strings.TrimPrefix(id, "module:"))
		if mid == "" {
			return ""
		}
		return "module:" + mid
	}
	return id
}

// SurfaceFragmentID returns the floating-card fragment ID for surfaceID ("surface:<norm>").
func SurfaceFragmentID(surfaceID string) string {
	norm := NormalizeSurfaceID(surfaceID)
	if norm == "" {
		return ""
	}
	return "surface:" + norm
}

// ParseSurfaceFragmentID extracts the canonical surface ID from a "surface:<id>" fragment ID.
func ParseSurfaceFragmentID(fragID string) (surfaceID string, ok bool) {
	raw := strings.TrimSpace(fragID)
	if !strings.HasPrefix(strings.ToLower(raw), "surface:") {
		return "", false
	}
	sid := NormalizeSurfaceID(raw)
	if sid == "" {
		return "", false
	}
	return sid, true
}

// isCompactSettingSurface reports whether a single setting item fits in a compact
// floating card (380x210) vs a rich setting card (440x360).
func isCompactSettingSurface(itemID string) bool {
	if strings.HasPrefix(itemID, "mcp-") && itemID != "mcp-list" {
		return true
	}
	switch itemID {
	case "smart-suggest", "make-room", "update-alerts", "floating-ball",
		"language", "morning-brief", "evening-review",
		"auto-approve-local", "clip-record", "developer-mode":
		return true
	}
	return false
}

// surfaceDefaultSize returns the canonical floating-card dimensions for a normalized surface ID.
func surfaceDefaultSize(normID string) (int, int) {
	switch {
	case strings.HasPrefix(normID, "artifact:"):
		return 680, 620
	case strings.HasPrefix(normID, "setting:"):
		itemID := strings.TrimPrefix(normID, "setting:")
		if isCompactSettingSurface(itemID) {
			return 380, 210
		}
		switch itemID {
		case "default-model", "theme-skin":
			return 440, 240
		}
		return 440, 360
	case strings.HasPrefix(normID, "app:"):
		return cardSize(strings.TrimPrefix(normID, "app:"))
	case strings.HasPrefix(normID, "module:"):
		if normID == "module:"+readexModuleID+"/"+readexPageID {
			return 1180, 780
		}
		if normID == "module:"+loopsModuleID+"/"+loopsPageID {
			return 400, 640
		}
		return 540, 520
	case strings.HasPrefix(normID, "settings:"):
		return 400, 640
	case strings.HasPrefix(normID, "note:"):
		return 360, 380
	case strings.HasPrefix(normID, "session:"):
		return 400, 540
	case strings.HasPrefix(normID, "microapp:"):
		return 480, 640
	case strings.HasPrefix(normID, "studio:"):
		return 400, 640
	case strings.HasPrefix(normID, "studio-artboard:"):
		return 420, 640
	case strings.HasPrefix(normID, "readex-lab:"):
		return 480, 560
	case strings.HasPrefix(normID, "readex-qa:"):
		return 400, 520
	case strings.HasPrefix(normID, "loop-insight:"):
		return 400, 640
	case strings.HasPrefix(normID, "project:"),
		normID == "overview", normID == "calendar":
		return 640, 600
	}
	switch normID {
	case "inbox", "attention", "tasks", "automations", "ideas", "hooks",
		"skills", "resources", "feed", "projects", "files":
		return 420, 640
	}
	return 560, 580
}

// surfaceCardSize is used by cardSize(id) for "surface:*" fragments.
func surfaceCardSize(fragID string) (int, int, bool) {
	sid, ok := ParseSurfaceFragmentID(fragID)
	if !ok {
		return 0, 0, false
	}
	w, h := surfaceDefaultSize(sid)
	return w, h, true
}

// ==================== SURFACE CATALOG & LOOKUP ====================

// canonicalSettingsCategories are all 19 Settings pages, in sidebar order.
var canonicalSettingsCategories = []string{
	"appearance",
	"models",
	"shortcuts",
	"privacy",
	"bots",
	"channels",
	"connectors",
	"mcp",
	"skills",
	"rules",
	"briefings",
	"hooks",
	"memory",
	"plugins",
	"agents",
	"apps",
	"modules",
	"team",
	"developer",
}

func (s *Shell) moduleSurfaceSpecs() []SurfaceSpec {
	return []SurfaceSpec{
		{
			ID: "chat", Kind: SurfaceKindModule,
			Title: s.tr("对话", "Chat"), Subtitle: s.tr("主对话与工作台会话", "Main chat & workbench sessions"),
			BoardView: cViewChat, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: consoleViewSeed(cViewChat),
		},
		{
			ID: "attention", Kind: SurfaceKindModule,
			Title: s.tr("需要我", "My Attention"), Subtitle: s.tr("待确认动作、收件箱与未读任务", "Pending approvals, inbox & unread items"),
			BoardView: cViewAttention, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewAttention),
		},
		{
			ID: "inbox", Kind: SurfaceKindModule,
			Title: s.tr("待办", "Todos"), Subtitle: s.tr("审批请求、协作提醒与个人待办", "Approvals, collaboration & todos"),
			BoardView: cViewInbox, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewInbox),
		},
		{
			ID: "files", Kind: SurfaceKindModule,
			Title: s.tr("文件", "Files"), Subtitle: s.tr("团队共享资料与个人私有云盘", "Team shared docs & personal files"),
			BoardView: cViewFiles, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewFiles),
		},
		{
			ID: "projects", Kind: SurfaceKindModule,
			Title: s.tr("项目", "Projects"), Subtitle: s.tr("统一项目工作区与专属模块", "Unified project workspaces"),
			BoardView: cViewProjects, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewProjects),
		},
		{
			ID: "tasks", Kind: SurfaceKindModule,
			Title: s.tr("后台任务", "Background Tasks"), Subtitle: s.tr("后台运行中的任务与执行队列", "Background tasks & queue"),
			BoardView: cViewTasks, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewTasks),
		},
		{
			ID: "calendar", Kind: SurfaceKindModule,
			Title: s.tr("日程", "Calendar"), Subtitle: s.tr("项目里程碑、专注时段与会议", "Milestones, focus blocks & meetings"),
			BoardView: cViewCalendar, DefaultW: 640, DefaultH: 600, Tone: "agent", Seed: consoleViewSeed(cViewCalendar),
		},
		{
			ID: "ideas", Kind: SurfaceKindModule,
			Title: s.tr("点子", "Ideas"), Subtitle: s.tr("主动扫描生成的行动建议", "Proactive workspace suggestions"),
			BoardView: cViewIdeas, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewIdeas),
		},
		{
			ID: "automations", Kind: SurfaceKindModule,
			Title: s.tr("任务", "Tasks"), Subtitle: s.tr("一次性任务与周期任务", "One-shot & recurring tasks"),
			BoardView: cViewAutomations, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewAutomations),
		},
		{
			ID: "extensions", Kind: SurfaceKindModule,
			Title: s.tr("扩展", "Extensions"), Subtitle: s.tr("Plugins、Skills、Connectors、Hooks、Agent、App 与模块", "Plugins, Skills, Connectors, Hooks, Agent, App & Modules"),
			BoardView: cViewExtensions, DefaultW: 620, DefaultH: 600, Tone: "agent", Seed: consoleViewSeed(cViewExtensions),
		},
		{
			ID: "hooks", Kind: SurfaceKindModule,
			Title: s.tr("Hooks", "Hooks"), Subtitle: s.tr("会话与工具调用前后的本地钩子", "Local shell hooks"),
			BoardView: cViewHooks, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewHooks),
		},
		{
			ID: "skills", Kind: SurfaceKindModule,
			Title: s.tr("技能", "Skills"), Subtitle: s.tr("内置与团队共享的工作流技能", "Built-in & team workflow skills"),
			BoardView: cViewSkills, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewSkills),
		},
		{
			ID: "resources", Kind: SurfaceKindModule,
			Title: s.tr("成果库", "Artifacts"), Subtitle: s.tr("正式文档、表格、卡片与内置应用", "Docs, tables, cards & built-in apps"),
			BoardView: cViewResources, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewResources),
		},
		{
			ID: "feed", Kind: SurfaceKindModule,
			Title: s.tr("动态", "Feed"), Subtitle: s.tr("简报与订阅来源的更新", "Briefings & updates from your sources"),
			BoardView: cViewFeed, DefaultW: 420, DefaultH: 640, Tone: "agent", Seed: consoleViewSeed(cViewFeed),
		},
	}
}

// SurfaceCatalog returns every tear-outable Board surface: all modules,
// active projects (project:<id>), all 19 settings categories (settings:<cat>),
// and every individual setting item (setting:<itemID>, including dynamic mcp-*).
func (s *Shell) SurfaceCatalog() []SurfaceSpec {
	out := s.moduleSurfaceSpecs()

	if s.mem != nil {
		for _, p := range s.mem.ListProjects(false) {
			w, h := surfaceDefaultSize("project:" + p.ID)
			dm := viewsExt(s).projectDomain(p)
			seed := dm.Seed
			if seed == "" {
				seed = theme.SeedSlate
			}
			out = append(out, SurfaceSpec{
				ID:          "project:" + p.ID,
				Kind:        SurfaceKindProject,
				Title:       p.Title,
				Subtitle:    p.Description,
				BoardView:   cViewProjectDetail,
				TargetParam: p.ID,
				DefaultW:    w,
				DefaultH:    h,
				Tone:        "agent",
				Seed:        seed,
			})
		}
	}

	for _, cat := range canonicalSettingsCategories {
		w, h := surfaceDefaultSize("settings:" + cat)
		out = append(out, SurfaceSpec{
			ID:          "settings:" + cat,
			Kind:        SurfaceKindSettingsCat,
			Title:       s.tr("设置 · ", "Settings · ") + s.settingsTabLabel(cat),
			Subtitle:    s.settingsTabLabel(cat),
			Category:    cat,
			BoardView:   cViewSettings,
			TargetParam: cat,
			DefaultW:    w,
			DefaultH:    h,
			Tone:        "agent",
			Seed:        theme.SeedSlate,
		})
	}

	for _, def := range s.consoleSettingCatalog() {
		sid := "setting:" + def.ID
		w, h := surfaceDefaultSize(sid)
		out = append(out, SurfaceSpec{
			ID:          sid,
			Kind:        SurfaceKindSettingItem,
			Title:       def.Title,
			Subtitle:    def.Subtitle,
			Category:    def.Tab,
			BoardView:   cViewSettings,
			TargetParam: def.ID,
			DefaultW:    w,
			DefaultH:    h,
			Tone:        "agent",
			Seed:        theme.SeedSlate,
		})
	}

	for _, appSpec := range s.builtinAppSurfaceSpecs() {
		out = append(out, appSpec)
	}

	// Installed Agent Lite Module dedicated pages can also pop out as standalone
	// floating desktop cards ("module:<modID>/<pageID>").
	for _, mp := range s.moduleRegistry().ActivePages() {
		target := mp.Module.ID + "/" + mp.Page.ID
		sid := "module:" + target
		w, h := surfaceDefaultSize(sid)
		if mp.Page.SurfaceWidth > 0 {
			w = mp.Page.SurfaceWidth
		}
		if mp.Page.SurfaceHeight > 0 {
			h = mp.Page.SurfaceHeight
		}
		sub := mp.Module.Name
		if strings.EqualFold(strings.TrimSpace(sub), strings.TrimSpace(mp.Page.Title)) {
			sub = ""
		}
		out = append(out, SurfaceSpec{
			ID:          sid,
			Kind:        SurfaceKindModule,
			Title:       mp.Page.Title,
			Subtitle:    sub,
			BoardView:   cViewModulePage,
			TargetParam: target,
			DefaultW:    w,
			DefaultH:    h,
			Tone:        "agent",
			Seed:        s.moduleSeed(mp.Module),
		})
	}

	return out
}

// builtinAppSurfaceSpecs lists all built-in utility apps that dock cleanly into
// Board (cViewBuiltinApp) and tear out onto the desktop as native floating cards.
// User-created custom apps (!p.Builtin) are strictly excluded.
func (s *Shell) builtinAppSurfaceSpecs() []SurfaceSpec {
	defs := []struct {
		fragID string
		zh, en string
		subZh  string
		subEn  string
		seed   string
	}{
		{"today:brief", "今日概览", "Today Brief", "每日摘要、逾期提醒与晚间收尾回顾", "Daily focus, overdue items & evening wrap-up", theme.SeedTeal},
		{"todo:list", "待办", "Todos", "每日待办、优先级与快速勾选", "Tasks, priorities & quick toggles", theme.SeedIris},
		{"note:list", "笔记", "Notes", "随时记录灵感、摘录与草稿", "Quick notes, drafts & excerpts", theme.SeedOchre},
		{"reminder:list", "提醒", "Reminders", "一次性与周期桌面提醒", "One-shot & recurring reminders", theme.SeedTerracotta},
		{"timer:list", "专注计时", "Focus Timer", "倒计时与 25 分钟番茄钟专注模式", "Countdown & 25-min Pomodoro timer", theme.SeedTeal},
		{"clip:history", "剪贴板", "Clipboard", "本机复制记录检索与一键回填", "Local clipboard search & paste", theme.SeedSlate},
		{"snippet:list", "常用片段", "Snippets", "可复用文本模板，支持变量占位快速填充", "Reusable text templates & snippets", theme.SeedMoss},
		{"disk:analyzer", "磁盘体检", "Mac Pulse", "本机磁盘占用分析与清理建议", "Local disk usage & cleanup insights", theme.SeedTeal},
	}
	out := make([]SurfaceSpec, 0, len(defs))
	for _, d := range defs {
		w, h := cardSize(d.fragID)
		out = append(out, SurfaceSpec{
			ID:          "app:" + d.fragID,
			Kind:        SurfaceKindBuiltinApp,
			Title:       s.tr(d.zh, d.en),
			Subtitle:    s.tr(d.subZh, d.subEn),
			BoardView:   cViewBuiltinApp,
			TargetParam: d.fragID,
			DefaultW:    w,
			DefaultH:    h,
			Tone:        "agent",
			Seed:        d.seed,
		})
	}
	return out
}

// isCustomAppFragment reports whether fragID belongs to a user-created custom
// plugin app or standalone pinned card, which intentionally stay outside Board
// docking ("custom app 不参与").
func (s *Shell) isCustomAppFragment(fragID string) bool {
	if fragID == "" || strings.HasPrefix(fragID, "pinned:") {
		return true
	}
	if s.plugins != nil {
		if p, ok := s.plugins.ByView(fragID); ok && !p.Builtin {
			return true
		}
	}
	return false
}

// builtinFragmentToSurface maps ANY built-in app fragment ID (opened from Chat,
// Petals, Explore, Artifacts, or tools) to its canonical Board Surface ID so
// built-in apps can dock into Board and tear back out seamlessly.
// Custom user apps always return ("", false).
func (s *Shell) builtinFragmentToSurface(fragID string) (string, bool) {
	if s.isCustomAppFragment(fragID) {
		return "", false
	}
	switch fragID {
	case "builtin:artifacts":
		return "resources", true
	case "builtin:inbox":
		return "inbox", true
	case "calendar:view", "calendar:gantt":
		return "calendar", true
	case "builtin:tasks":
		return "tasks", true
	case "builtin:ideas":
		return "ideas", true
	case "builtin:skills":
		return "skills", true
	case "builtin:workspace":
		return "files", true
	case "builtin:settings":
		return "settings:models", true
	case "builtin:permissions":
		return "settings:privacy", true
	case "builtin:connectors":
		return "settings:connectors", true
	case "builtin:mcp":
		return "setting:mcp-list", true
	case "builtin:rules":
		return "settings:rules", true
	case "builtin:a2a":
		return "setting:a2a-name", true
	case "today:brief", "todo:list", "note:list", "reminder:list", "timer:list",
		"clip:history", "snippet:list", "disk:analyzer":
		return "app:" + fragID, true
	case "builtin:catalog", "builtin:apps":
		return "extensions", true
	}
	return "", false
}

// fragmentDockSurfaceID returns the canonical Board surface ID that floating
// fragment f can dock into, or ("", false) for custom apps, ephemeral trace
// cards, or any fragment whose mapped surface is not currently in SurfaceCatalog.
func (s *Shell) fragmentDockSurfaceID(f *fragment) (string, bool) {
	if f == nil || f.pinnedCard != nil {
		return "", false
	}
	var sid string
	var ok bool
	if parsed, isSurf := ParseSurfaceFragmentID(f.id); isSurf {
		sid, ok = parsed, true
	} else if f.id == "builtin:setting" {
		raw := ""
		if f.params != nil {
			for _, k := range []string{"item", "id", "setting", "key"} {
				if v := strings.TrimSpace(f.params[k]); v != "" {
					raw = v
					break
				}
			}
		}
		if raw != "" {
			sid, ok = NormalizeSurfaceID("setting:"+raw), true
		} else {
			sid, ok = "settings:models", true
		}
	} else {
		sid, ok = s.builtinFragmentToSurface(f.id)
	}
	if !ok || sid == "" {
		return "", false
	}
	if _, exists := s.LookupSurface(sid); !exists {
		return "", false
	}
	return sid, true
}

// DockFragmentToBoard closes floating fragment f (whether "surface:*" or a
// built-in app like "builtin:artifacts" / "builtin:catalog" / "todo:list") and
// docks straight into its canonical view inside L3 Board.
func (s *Shell) DockFragmentToBoard(f *fragment) error {
	if f == nil {
		return fmt.Errorf("nil fragment")
	}
	sid, ok := s.fragmentDockSurfaceID(f)
	if !ok {
		return fmt.Errorf("fragment %q does not dock into Board", f.id)
	}
	// Pre-select the matching Extensions sub-tab when docking 功能大全 / App.
	if f.id == "builtin:catalog" || f.id == "builtin:apps" {
		extUI(s).tab = "apps"
	}
	s.saveNoteCard(f)
	s.closeFragment(f, "dock")
	return s.DockSurfaceToBoard(sid)
}

// LookupSurface resolves a raw surface ID (including aliases and optional
// "surface:" prefix) into its canonical SurfaceSpec.
func (s *Shell) LookupSurface(id string) (SurfaceSpec, bool) {
	norm := NormalizeSurfaceID(id)
	if norm == "" {
		return SurfaceSpec{}, false
	}
	if key, ok := strings.CutPrefix(norm, "artifact:"); ok {
		if key == "" || s.artifactSvc == nil {
			return SurfaceSpec{}, false
		}
		a, err := s.artifactSvc.Get(key)
		if err != nil {
			return SurfaceSpec{}, false
		}
		w, h := surfaceDefaultSize(norm)
		return SurfaceSpec{ID: norm, Kind: SurfaceKindArtifact, TargetParam: key, Title: a.Title, BoardView: cViewChat, DefaultW: w, DefaultH: h, Seed: theme.SeedMoss}, true
	}
	if key, ok := strings.CutPrefix(norm, "note:"); ok {
		if s.data == nil {
			return SurfaceSpec{}, false
		}
		n, found := s.data.Notes.Get(key)
		if !found {
			return SurfaceSpec{}, false
		}
		w, h := surfaceDefaultSize(norm)
		return SurfaceSpec{ID: norm, Kind: SurfaceKindNote, TargetParam: key, Title: n.Title(), Subtitle: s.tr("笔记", "Note"), BoardView: cViewBuiltinApp, DefaultW: w, DefaultH: h, Tone: "agent", Seed: theme.SeedOchre}, true
	}
	if key, ok := strings.CutPrefix(norm, "session:"); ok {
		rec := s.sessionByID(key)
		if rec == nil {
			return SurfaceSpec{}, false
		}
		title := strings.TrimSpace(rec.Title)
		if title == "" {
			title = s.tr("对话", "Chat")
		}
		w, h := surfaceDefaultSize(norm)
		return SurfaceSpec{ID: norm, Kind: SurfaceKindSession, TargetParam: key, Title: title, Subtitle: s.tr("会话", "Session"), BoardView: cViewChat, DefaultW: w, DefaultH: h, Tone: "agent", Seed: consoleViewSeed(cViewChat)}, true
	}
	// A project that was published to a team server was re-keyed to the
	// server's ID; project_aliases.json keeps "project:<old-id>" resolving.
	if pid, ok := strings.CutPrefix(norm, "project:"); ok && s.mem != nil {
		if cur := s.mem.ResolveProjectAlias(pid); cur != "" && cur != pid {
			norm = "project:" + cur
		}
	}
	for _, spec := range s.SurfaceCatalog() {
		if strings.EqualFold(spec.ID, norm) {
			return spec, true
		}
	}
	if spec, ok := s.lookupSpatialDynamicSurface(norm, id); ok {
		return spec, true
	}
	return SurfaceSpec{}, false
}

// ActiveTornOutSurfaces returns all currently open floating cards backed by a
// Board surface (both "surface:*" cards and dockable built-in apps).
func (s *Shell) ActiveTornOutSurfaces() []SurfaceStatus {
	out := make([]SurfaceStatus, 0)
	for _, f := range s.frags.open {
		sid, ok := s.fragmentDockSurfaceID(f)
		if !ok {
			continue
		}
		spec, found := s.LookupSurface(sid)
		kind := SurfaceKindModule
		title := f.title()
		canonID := sid
		if found {
			kind = spec.Kind
			title = spec.Title
			canonID = spec.ID
		}
		out = append(out, SurfaceStatus{
			ID:         canonID,
			FragmentID: f.id,
			Instance:   f.inst,
			Kind:       kind,
			Title:      title,
			TornOut:    true,
			Stowed:     f.stowed || f.autoStow,
		})
	}
	return out
}

// IsSurfaceTornOut reports whether the given surface ID currently has an open
// floating desktop card.
func (s *Shell) IsSurfaceTornOut(id string) bool {
	spec, ok := s.LookupSurface(id)
	if !ok {
		return false
	}
	if spec.Kind == SurfaceKindBuiltinApp {
		return s.frags.byID(spec.TargetParam) != nil || s.frags.byID(SurfaceFragmentID(spec.ID)) != nil
	}
	return s.frags.byID(SurfaceFragmentID(spec.ID)) != nil
}

// ==================== TEAR-OUT & DOCK-BACK LIFECYCLE ====================

// TearOutSurface opens (or focuses/restores if already open) any Board module,
// Project, Settings category, individual Setting item, or Built-in App as a
// live floating desktop card.
func (s *Shell) TearOutSurface(id string) (*fragment, error) {
	return s.TearOutSurfaceWithOrigin(id, "user")
}

// TearOutSurfaceWithOrigin opens or refreshes a floating desktop card while respecting
// non-interactive origins ("reload" / "agent") so background refreshes never steal focus.
func (s *Shell) TearOutSurfaceWithOrigin(id, origin string) (*fragment, error) {
	if origin == "" {
		origin = "user"
	}
	spec, ok := s.LookupSurface(id)
	if !ok {
		return nil, fmt.Errorf("unknown surface %q", id)
	}
	applog.Info("ui", "surface_tear_out", "surface", spec.ID, "kind", spec.Kind, "origin", origin)
	if spec.Kind == SurfaceKindBuiltinApp {
		f := s.openFragment(spec.TargetParam, nil, origin)
		s.invalidate()
		return f, nil
	}
	if spec.Kind == SurfaceKindArtifact {
		if _, err := s.mountSurfaceArtifact(spec.TargetParam); err != nil {
			return nil, err
		}
	}
	if spec.Kind == SurfaceKindSession {
		s.prepareSessionCard(spec.TargetParam, false)
	}
	fragID := SurfaceFragmentID(spec.ID)
	f := s.openFragment(fragID, map[string]string{"surface": spec.ID}, origin)
	s.invalidate()
	return f, nil
}

// DockSurfaceToBoard closes the floating card for id (if open), opens/focuses
// the L3 Board, and navigates directly to that exact module, project, settings
// category, highlighted setting item, or built-in app.
func (s *Shell) DockSurfaceToBoard(id string) error {
	spec, ok := s.LookupSurface(id)
	if !ok {
		return fmt.Errorf("unknown surface %q", id)
	}
	artifactSession := ""
	if spec.Kind == SurfaceKindArtifact && s.artifactSvc != nil {
		if a, err := s.artifactSvc.Get(spec.TargetParam); err == nil && a.SessionID != "" && a.SessionID != s.activeSessID() {
			// The Board shows an artifact beside its own session.
			if s.sessionByID(a.SessionID) == nil {
				return fmt.Errorf("the session of artifact %q no longer exists", spec.TargetParam)
			}
			artifactSession = a.SessionID
		}
	}
	applog.Info("ui", "surface_dock", "surface", spec.ID, "view", spec.BoardView)
	if f := s.frags.byID(SurfaceFragmentID(spec.ID)); f != nil {
		s.saveNoteCard(f)
		s.closeFragment(f, "dock")
	}
	if spec.Kind == SurfaceKindBuiltinApp {
		if f := s.frags.byID(spec.TargetParam); f != nil {
			s.closeFragment(f, "dock")
		}
	} else {
		// Also close any legacy built-in fragment mapped to this Board surface
		// (e.g. "builtin:artifacts" when docking "resources").
		for _, openF := range append([]*fragment(nil), s.frags.open...) {
			if mapped, mok := s.builtinFragmentToSurface(openF.id); mok && mapped == spec.ID {
				s.closeFragment(openF, "dock")
			}
		}
	}
	s.ShowConsole("dock")
	prevFrame := s.currentConsoleNavFrame()
	switch spec.Kind {
	case SurfaceKindArtifact:
		if artifactSession != "" {
			s.switchSession(artifactSession)
		}
		c := s.artifacts()
		if d := c.document(spec.TargetParam); d != nil && d.session == s.activeSessID() {
			c.mount(d, HostBoard)
			s.consoleSwitchView(cViewChat)
		} else {
			return c.Open(OpenArtifactIntent{ArtifactID: spec.TargetParam, Host: HostBoard})
		}
	case SurfaceKindNote:
		if s.console.view != "" {
			s.pushConsoleNavFrame(prevFrame)
		}
		s.console.activeBuiltinAppID = "note:list"
		iaExt(s).navRestoring = true
		s.consoleSwitchView(cViewBuiltinApp)
		iaExt(s).navRestoring = false
	case SurfaceKindSession:
		s.switchSession(spec.TargetParam)
		s.consoleSwitchView(cViewChat)
	case SurfaceKindModule:
		if s.console.view != "" {
			s.pushConsoleNavFrame(prevFrame)
		}
		if spec.BoardView == cViewModulePage {
			if modID, pageID, ok := strings.Cut(spec.TargetParam, "/"); ok {
				s.console.activeModuleID = modID
				s.console.activeModulePageID = pageID
			}
		}
		iaExt(s).navRestoring = true
		s.consoleSwitchView(spec.BoardView)
		iaExt(s).navRestoring = false
	case SurfaceKindBuiltinApp:
		if s.console.view != "" {
			s.pushConsoleNavFrame(prevFrame)
		}
		s.console.activeBuiltinAppID = spec.TargetParam
		iaExt(s).navRestoring = true
		s.consoleSwitchView(cViewBuiltinApp)
		iaExt(s).navRestoring = false
	case SurfaceKindProject:
		if s.console.view != "" {
			s.pushConsoleNavFrame(prevFrame)
		}
		s.console.activeProjectID = spec.TargetParam
		iaExt(s).navRestoring = true
		s.consoleSwitchView(cViewProjectDetail)
		iaExt(s).navRestoring = false
	case SurfaceKindSettingsCat:
		if s.console.view != "" {
			s.pushConsoleNavFrame(prevFrame)
		}
		ve := viewsExt(s)
		ia := iaExt(s)
		ve.settingsTab = canonSettingsTab(spec.TargetParam)
		ia.highlightSettingID = ""
		ia.lastBreadcrumbItem = ""
		ia.settingsQuery = ""
		s.setStr("console:set:query", &ia.settingsQuery, "")
		ia.navRestoring = true
		s.consoleSwitchView(cViewSettings)
		ia.navRestoring = false
	case SurfaceKindSettingItem:
		if s.console.view != "" {
			s.pushConsoleNavFrame(prevFrame)
		}
		s.NavigateToConsoleSetting(spec.Category, spec.TargetParam, "")
	default:
		s.consoleSwitchView(cViewChat)
	}
	s.invalidate()
	if s.console.win != nil {
		s.console.win.Show()
		s.console.win.Focus()
		s.console.win.Update(func() {})
	}
	return nil
}

// ==================== SINGLE-SOURCE-OF-TRUTH SURFACE RENDERER ====================

func (s *Shell) surfaceIcon(spec SurfaceSpec) *ui.SVG {
	switch spec.Kind {
	case SurfaceKindSettingItem, SurfaceKindSettingsCat:
		return lucide.Settings()
	case SurfaceKindProject:
		return lucide.Folder()
	case SurfaceKindArtifact:
		return lucide.FileText()
	case SurfaceKindNote:
		return lucide.Pencil()
	case SurfaceKindSession:
		return lucide.MessageSquare()
	}
	switch spec.ID {
	case "overview":
		return lucide.LayoutGrid()
	case "chat":
		return lucide.MessageSquare()
	case "attention":
		return lucide.Bell()
	case "inbox":
		return lucide.Inbox()
	case "files":
		return lucide.FolderOpen()
	case "projects":
		return lucide.Folder()
	case "tasks":
		return lucide.ListChecks()
	case "calendar":
		return lucide.Calendar()
	case "ideas":
		return lucide.Lightbulb()
	case "automations":
		return lucide.Clock()
	case "hooks":
		return lucide.Webhook()
	case "skills":
		return lucide.Sparkles()
	case "resources":
		return lucide.Layers()
	case "feed":
		return lucide.Rss()
	default:
		return lucide.Layers()
	}
}

func (s *Shell) surfaceGlyph(spec SurfaceSpec) string {
	switch spec.Kind {
	case SurfaceKindSettingItem, SurfaceKindSettingsCat:
		return "⚙"
	case SurfaceKindProject:
		return "▤"
	case SurfaceKindNote:
		return "✎"
	}
	switch spec.ID {
	case "overview":
		return "☀"
	case "inbox", "attention":
		return "✉"
	case "tasks", "automations":
		return "⚡"
	case "calendar":
		return "▦"
	case "ideas", "skills":
		return "✦"
	default:
		return "◈"
	}
}

// renderSurfaceBody renders ANY canonical SurfaceSpec using one shared renderer
// whether mounted inside L3 Board (HostBoard) or torn out into a floating card
// (HostFloatingCard).
func (s *Shell) renderSurfaceBody(spec SurfaceSpec, host SurfaceHost, f *fragment) {
	if s.renderSpatialDynamicSurface(spec, host, f) {
		return
	}
	// render builds content for this host and card. It runs inside every
	// reactive scope below, because a scope builds again on its own.
	render := func(fn func()) { s.renderWithSurfaceFragment(host, spec.Seed, f, fn) }
	switch spec.Kind {
	case SurfaceKindArtifact:
		lookDynamic(func() {
			_ = s.revSig().Get()
			if host != HostFloatingCard {
				d := s.artifacts().document(spec.TargetParam)
				if d == nil || d.session != s.activeSessID() || d.host == nil || d.host.where != host {
					fine(s.tr("请切回原会话", "Return to the original session"))
					return
				}
				d.host.win = s.moduleSurfaceContext(host, f).Window
				render(func() { s.renderArtifactViewer(d.host) })
				return
			}
			// A card keeps its artifact whichever session is active.
			d := s.surfaceArtifactDoc(spec.TargetParam)
			if d == nil || d.host == nil || d.host.where != HostFloatingCard {
				render(func() {
					fine(s.tr("文档尚未载入。", "This document is not loaded."))
					mini("surf-art-load", s.tr("载入文档", "Load document")).OnClick(func() {
						if _, err := s.mountSurfaceArtifact(spec.TargetParam); err != nil {
							s.toast(err.Error())
						}
						s.invalidate()
					})
				})
				return
			}
			d.host.win = s.moduleSurfaceContext(host, f).Window
			render(func() { s.renderArtifactViewer(d.host) })
		})
	case SurfaceKindNote, SurfaceKindSession:
		body := func() {
			render(func() {
				if spec.Kind == SurfaceKindNote {
					s.renderNoteCardBody(spec.TargetParam, f)
				} else {
					s.renderSessionCardBody(spec.TargetParam, f)
				}
			})
		}
		if host != HostFloatingCard {
			body()
			return
		}
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			_ = s.trackSurfaceCardResize(f)
			body()
		})
	case SurfaceKindSettingItem:
		if host == HostFloatingCard {
			sv := ui.ScrollView().Key("surf-scroll-" + spec.ID)
			if f != nil {
				sv = sv.TrackScroll(f.pageScroll())
			}
			sv.Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				lookDynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					_ = s.trackSurfaceCardResize(f)
					render(func() {
						ui.Column().Key("surf-set-item-"+spec.TargetParam).Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
							if !s.renderSettingItem(spec.TargetParam, host) {
								fine(s.tr("该设置项暂不可用。", "This setting is unavailable."))
							}
						})
					})
				})
			})
			return
		}
		render(func() {
			s.renderSettingItem(spec.TargetParam, host)
		})

	case SurfaceKindSettingsCat:
		if host == HostFloatingCard {
			sv := ui.ScrollView().Key("surf-scroll-" + spec.ID)
			if f != nil {
				sv = sv.TrackScroll(f.pageScroll())
			}
			sv.Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				lookDynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					_ = s.trackSurfaceCardResize(f)
					render(func() {
						ui.Column().Key("surf-set-cat-"+spec.TargetParam).Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
							s.renderSettingsCategoryTab(spec.TargetParam)
						})
					})
				})
			})
			return
		}
		render(func() {
			s.renderSettingsCategoryTab(spec.TargetParam)
		})

	case SurfaceKindProject:
		renderProj := func() {
			render(func() {
				s.consoleProjectDetailIn(spec.TargetParam, s.moduleSurfaceContext(host, f))
			})
		}
		if host == HostFloatingCard {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				_ = s.trackSurfaceCardResize(f)
				renderProj()
			})
			return
		}
		renderProj()

	case SurfaceKindModule:
		// Ensure chat signals exist outside ui.Dynamic when tearing out Chat.
		var inSig *ui.Signal[string]
		var imFocusSig, wbFocusSig *ui.Signal[bool]
		if spec.BoardView == cViewChat {
			s.ensureConsoleState()
			inSig = s.strSig("console:input", &s.console.inputDraft)
			if s.console.imFocusSig == nil {
				s.console.imFocusSig = ui.NewSignal(false)
			}
			if s.console.wbFocusSig == nil {
				s.console.wbFocusSig = ui.NewSignal(false)
			}
			imFocusSig = s.console.imFocusSig
			wbFocusSig = s.console.wbFocusSig
		}
		renderMod := func() {
			render(func() {
				switch spec.BoardView {
				case cViewOverview:
					s.consoleOverviewView()
				case cViewAttention:
					s.consoleAttentionView()
				case cViewProjects:
					s.consoleProjectsView()
				case cViewFiles:
					s.consoleFilesView()
				case cViewInbox:
					s.consoleInboxView()
				case cViewIdeas:
					s.consoleIdeasView()
				case cViewTasks:
					s.consoleTasksView()
				case cViewCalendar:
					s.consoleCalendarView()
				case cViewSkills:
					s.consoleSkillsView()
				case cViewResources:
					s.consoleResourcesView()
				case cViewAutomations:
					s.consoleAutomationsView()
				case cViewExtensions: // retired: its tabs are Settings pages
					s.consoleSettingsView()
				case cViewHooks:
					s.consoleHooksView()
				case cViewFeed:
					s.consoleFeedView()
				case cViewModulePage:
					if modID, pageID, ok := strings.Cut(spec.TargetParam, "/"); ok {
						if mod, found := s.moduleRegistry().Lookup(modID); found {
							rendered := false
							for _, pg := range mod.Pages {
								if pg.ID != pageID {
									continue
								}
								if pg.RenderPage != nil {
									pg.RenderPage(s)
									rendered = true
								} else if strings.TrimSpace(pg.Entry) != "" {
									rc := s.moduleSurfaceContext(host, f)
									if rc.Host == HostBoard && f == nil {
										rc.InstanceID = "console:" + mod.ID + ":" + pg.ID
									}
									s.renderExternalModulePage(rc, mod, pg)
									rendered = true
								}
								break
							}
							if !rendered {
								fine(s.tr("该模块页面未启用或已卸载。", "Module page unavailable."))
							}
						} else {
							fine(s.tr("该模块未启用或已卸载。", "Module unavailable."))
						}
					} else {
						fine(s.tr("该模块页面参数无效。", "Invalid module page target."))
					}
				case cViewChat:
					if s.isWorkbenchSessionActive() {
						s.consoleWorkbenchView(inSig, wbFocusSig)
					} else {
						s.consoleChatView(inSig, imFocusSig)
					}
				default:
					fine(s.tr("该模块视图暂不可用。", "This module view is unavailable."))
				}
			})
		}
		if host == HostFloatingCard {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				_ = s.trackSurfaceCardResize(f)
				renderMod()
			})
			return
		}
		renderMod()

	default:
		fine(s.tr("未知面板类型。", "Unknown surface kind."))
	}
}

// renderSettingsCategoryTab renders the canonical body of a single Settings category.
func (s *Shell) renderSettingsCategoryTab(tab string) {
	// A torn-out Settings category is the same page with the same kit.
	withSettingsKit(func() {
		ui.Column().Key("c-set-cat-"+tab).Style(style.Width(style.Fill), style.Gap(sgCardGap)).Children(func() {
			s.consoleSettingsPage(canonSettingsTab(tab))
		})
	})
}

// ==================== SHARED BOARD HEADER TEAR-OUT BUTTON ====================

// renderTearOutBtn renders an icon-only pop-out / dock-back button (↗ / ↙)
// with hover tooltip. Hidden automatically when already inside a HostFloatingCard.
func (s *Shell) renderTearOutBtn(surfaceID, key string) {
	if s.currentSurfaceHost() == HostFloatingCard {
		return
	}
	norm := NormalizeSurfaceID(surfaceID)
	if norm == "" {
		return
	}
	accent := s.consoleAccent()
	tornOut := s.IsSurfaceTornOut(norm)

	if tornOut {
		ui.Row().Key(key).Style(
			style.Width(28), style.Height(28), style.Radius(999),
			style.Align(style.Center), style.Justify(style.Center),
			style.Background(accent.Container), style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("放回看板", "Dock") + " " + norm).Tooltip(s.tr("收回桌面悬浮卡片到看板", "Dock floating card back to Board")).Children(func() {
			ui.Icon(lucide.ArrowDownLeft()).Style(style.FontSize(14), style.TextColor(accent.OnContainer), style.NoShrink(true))
		}).OnClick(func() {
			_ = s.DockSurfaceToBoard(norm)
		})
		return
	}

	ui.Row().Key(key).Style(
		style.Width(28), style.Height(28), style.Radius(999),
		style.Align(style.Center), style.Justify(style.Center),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(s.tr("弹出卡片", "Pop out") + " " + norm).Tooltip(s.tr("弹出为独立桌面悬浮卡片", "Pop out as floating desktop card")).Children(func() {
		ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(14), style.TextColor(theme.Ink2), style.NoShrink(true))
	}).OnClick(func() {
		f, err := s.TearOutSurface(norm)
		if err == nil && f != nil && f.win != nil {
			f.win.Show()
			f.win.Focus()
		}
	})
}

// consolePageSurfaceID maps a consolePage key to its canonical Board surface ID.
func (s *Shell) consolePageSurfaceID(pageKey string) string {
	switch pageKey {
	case "c-projects":
		return "projects"
	case "c-proj-detail":
		if s.console.activeProjectID != "" {
			return "project:" + s.console.activeProjectID
		}
		return ""
	case "c-files":
		return "files"
	case "c-inbox":
		return "inbox"
	case "c-ideas":
		return "ideas"
	case "c-tasks":
		return "tasks"
	case "c-cal":
		return "calendar"
	case "c-skills":
		return "skills"
	case "c-resources":
		return "resources"
	case "c-automations":
		return "automations"
	case "c-hooks":
		return "hooks"
	case "c-builtin-app":
		if s.console.activeBuiltinAppID != "" {
			return "app:" + s.console.activeBuiltinAppID
		}
		return ""
	default:
		return ""
	}
}

// boardAppFrag returns a persistent board-hosted *fragment instance for a
// built-in utility app so its exact single-source-of-truth f.body() renders
// natively inside L3 Board while retaining filter/scroll/input state.
func (s *Shell) boardAppFrag(fragID string) *fragment {
	if s.console.boardAppFrags == nil {
		s.console.boardAppFrags = map[string]*fragment{}
	}
	if f, ok := s.console.boardAppFrags[fragID]; ok && f != nil {
		return f
	}
	f := &fragment{
		s:      s,
		id:     fragID,
		inst:   "board:" + fragID,
		params: map[string]string{},
		fields: map[string]string{},
	}
	s.console.boardAppFrags[fragID] = f
	return f
}

// consoleBuiltinAppView renders any docked Built-in Utility App inside L3 Board
// using the exact same single-source-of-truth f.body() renderer, paired with a
// crisp header ("← 返回资源库" + "↗ 拆出卡片") so users can freely dock and tear out.
func (s *Shell) consoleBuiltinAppView() {
	fragID := strings.TrimSpace(s.console.activeBuiltinAppID)
	if fragID == "" {
		s.consoleSwitchView(cViewResources)
		return
	}
	sid := "app:" + fragID
	title := fragID
	subtitle := s.tr("内置应用 · 支持在看板内使用或一键拆出为独立桌面浮卡", "Built-in app · use docked in Board or tear out as a floating desktop card")
	if spec, ok := s.LookupSurface(sid); ok {
		title = spec.Title
		if spec.Subtitle != "" {
			subtitle = spec.Subtitle
		}
	}
	backLbl := s.tr("← 返回上一页", "← Back")
	switch s.topConsoleNavView() {
	case cViewSettings:
		backLbl = s.tr("← 返回设置", "← Settings")
	case cViewResources, "":
		backLbl = s.tr("← 返回成果库", "← Artifacts")
	}
	f := s.boardAppFrag(fragID)
	s.consolePage("c-builtin-app", title, subtitle,
		func() {
			if s.currentSurfaceHost() != HostFloatingCard {
				if s.IsSurfaceTornOut(sid) {
					s.consoleTintedBtn("c-bapp-tear", s.tr("↙ 收回看板", "↙ Dock to Board"), func() {
						_ = s.DockSurfaceToBoard(sid)
					})
				} else {
					s.consoleTintedBtn("c-bapp-tear", s.tr("↗ 弹出小卡片", "↗ Pop out Card"), func() {
						torn, err := s.TearOutSurface(sid)
						if err == nil && torn != nil && torn.win != nil {
							torn.win.Show()
							torn.win.Focus()
						}
					})
				}
			}
			s.consoleQuietBtn("c-bapp-back", backLbl, func() {
				s.leaveConsoleBack()
			})
		},
		func() {
			s.consoleCard("c-bapp-host-"+fragID, func() {
				ui.Column().Key("c-bapp-body-"+fragID).Style(style.Width(style.Fill), style.MinHeight(460), style.Gap(8)).Children(func() {
					f.body()
				})
			})
		},
	)
}

// ==================== JSON BRIDGE HELPERS (CONTROL IPC) ====================

// SurfaceCatalogJSON returns the JSON-encoded slice of all SurfaceSpecs.
func (s *Shell) SurfaceCatalogJSON() []byte {
	b, _ := json.Marshal(s.SurfaceCatalog())
	return b
}

// ActiveSurfacesJSON returns the JSON-encoded slice of currently torn-out SurfaceStatuses.
func (s *Shell) ActiveSurfacesJSON() []byte {
	b, _ := json.Marshal(s.ActiveTornOutSurfaces())
	return b
}
