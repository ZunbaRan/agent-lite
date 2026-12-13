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
	SurfaceKindModule      SurfaceKind = "module"
	SurfaceKindProject     SurfaceKind = "project"
	SurfaceKindSettingsCat SurfaceKind = "settings-category"
	SurfaceKindSettingItem SurfaceKind = "setting-item"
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
	st := surfaceExt(s)
	prev := st.renderHost
	if host == "" {
		host = HostBoard
	}
	st.renderHost = host
	defer func() { st.renderHost = prev }()
	fn()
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
	"domains":            "domain-modules",
	"domain_modules":     "domain-modules",
	"domain-modules":     "domain-modules",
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

// NormalizeSurfaceID normalizes any surface or fragment ID into its canonical
// lowercase surface ID form (stripping optional "surface:" prefix and mapping
// ergonomic setting aliases).
func NormalizeSurfaceID(raw string) string {
	id := strings.ToLower(strings.TrimSpace(raw))
	for strings.HasPrefix(id, "surface:") {
		id = strings.TrimSpace(strings.TrimPrefix(id, "surface:"))
	}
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
	case strings.HasPrefix(normID, "settings:"):
		return 520, 580
	case strings.HasPrefix(normID, "project:"),
		normID == "overview", normID == "files", normID == "calendar":
		return 640, 600
	default:
		return 560, 580
	}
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

var canonicalSettingsCategories = []string{
	"models",
	"appearance",
	"shortcuts",
	"connectors",
	"privacy",
	"domains",
	"channels",
	"team",
	"rules",
}

func (s *Shell) moduleSurfaceSpecs() []SurfaceSpec {
	return []SurfaceSpec{
		{
			ID: "overview", Kind: SurfaceKindModule,
			Title: s.tr("概览", "Overview"), Subtitle: s.tr("今日焦点、交付上下文与系统守护", "Today's focus, work context & system guard"),
			BoardView: cViewOverview, DefaultW: 640, DefaultH: 600, Tone: "agent", Seed: theme.SeedSlate,
		},
		{
			ID: "chat", Kind: SurfaceKindModule,
			Title: s.tr("对话", "Chat"), Subtitle: s.tr("主对话与工作台会话", "Main chat & workbench sessions"),
			BoardView: cViewChat, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedIris,
		},
		{
			ID: "attention", Kind: SurfaceKindModule,
			Title: s.tr("需要我", "My Attention"), Subtitle: s.tr("待确认动作、收件箱与未读任务", "Pending approvals, inbox & unread items"),
			BoardView: cViewAttention, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedOchre,
		},
		{
			ID: "inbox", Kind: SurfaceKindModule,
			Title: s.tr("待办与收件箱", "Inbox & Todos"), Subtitle: s.tr("审批请求、跨人协作与个人待办", "Approvals, collaboration & todos"),
			BoardView: cViewInbox, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedIris,
		},
		{
			ID: "files", Kind: SurfaceKindModule,
			Title: s.tr("文件空间", "File Space"), Subtitle: s.tr("团队共享资料与个人私有云盘", "Team shared docs & personal files"),
			BoardView: cViewFiles, DefaultW: 640, DefaultH: 600, Tone: "agent", Seed: theme.SeedTeal,
		},
		{
			ID: "projects", Kind: SurfaceKindModule,
			Title: s.tr("项目", "Projects"), Subtitle: s.tr("统一项目工作区与业务扩展槽", "Unified project workspaces"),
			BoardView: cViewProjects, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedSlate,
		},
		{
			ID: "tasks", Kind: SurfaceKindModule,
			Title: s.tr("任务与周期任务", "Tasks & Schedules"), Subtitle: s.tr("定时任务、间隔轮询与后台队列", "Scheduled tasks & background queue"),
			BoardView: cViewTasks, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedTerracotta,
		},
		{
			ID: "calendar", Kind: SurfaceKindModule,
			Title: s.tr("日程", "Calendar"), Subtitle: s.tr("项目里程碑、专注时段与会议", "Milestones, focus blocks & meetings"),
			BoardView: cViewCalendar, DefaultW: 640, DefaultH: 600, Tone: "agent", Seed: theme.SeedOchre,
		},
		{
			ID: "ideas", Kind: SurfaceKindModule,
			Title: s.tr("点子", "Ideas"), Subtitle: s.tr("主动扫描生成的行动建议", "Proactive workspace suggestions"),
			BoardView: cViewIdeas, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedOchre,
		},
		{
			ID: "automations", Kind: SurfaceKindModule,
			Title: s.tr("自动化", "Automations"), Subtitle: s.tr("周期巡检与条件监控任务", "Recurring automations & monitors"),
			BoardView: cViewAutomations, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedTeal,
		},
		{
			ID: "hooks", Kind: SurfaceKindModule,
			Title: s.tr("生命周期 Hooks", "Lifecycle Hooks"), Subtitle: s.tr("会话与工具调用前后的本地钩子", "Local shell lifecycle hooks"),
			BoardView: cViewHooks, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedSlate,
		},
		{
			ID: "skills", Kind: SurfaceKindModule,
			Title: s.tr("技能", "Skills"), Subtitle: s.tr("内置与团队共享的工作流技能", "Built-in & team workflow skills"),
			BoardView: cViewSkills, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedIris,
		},
		{
			ID: "resources", Kind: SurfaceKindModule,
			Title: s.tr("资源库", "Artifacts"), Subtitle: s.tr("Agent 产物卡片与交付文件", "Agent cards & deliverable files"),
			BoardView: cViewResources, DefaultW: 560, DefaultH: 580, Tone: "agent", Seed: theme.SeedMoss,
		},
	}
}

// SurfaceCatalog returns every tear-outable Board surface: all 13 modules,
// active projects (project:<id>), all 9 settings categories (settings:<cat>),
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

	return out
}

// LookupSurface resolves a raw surface ID (including aliases and optional
// "surface:" prefix) into its canonical SurfaceSpec.
func (s *Shell) LookupSurface(id string) (SurfaceSpec, bool) {
	norm := NormalizeSurfaceID(id)
	if norm == "" {
		return SurfaceSpec{}, false
	}
	for _, spec := range s.SurfaceCatalog() {
		if strings.EqualFold(spec.ID, norm) {
			return spec, true
		}
	}
	return SurfaceSpec{}, false
}

// ActiveTornOutSurfaces returns all currently open floating "surface:*" cards.
func (s *Shell) ActiveTornOutSurfaces() []SurfaceStatus {
	out := make([]SurfaceStatus, 0)
	for _, f := range s.frags.open {
		sid, ok := ParseSurfaceFragmentID(f.id)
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
	return s.frags.byID(SurfaceFragmentID(spec.ID)) != nil
}

// ==================== TEAR-OUT & DOCK-BACK LIFECYCLE ====================

// TearOutSurface opens (or focuses/restores if already open) any Board module,
// Project, Settings category, or individual Setting item as a live floating
// desktop card ("surface:<id>").
func (s *Shell) TearOutSurface(id string) (*fragment, error) {
	spec, ok := s.LookupSurface(id)
	if !ok {
		return nil, fmt.Errorf("unknown surface %q", id)
	}
	applog.Info("ui", "surface_tear_out", "surface", spec.ID, "kind", spec.Kind)
	fragID := SurfaceFragmentID(spec.ID)
	f := s.openFragment(fragID, map[string]string{"surface": spec.ID}, "user")
	s.invalidate()
	return f, nil
}

// DockSurfaceToBoard closes the floating card for id (if open), opens/focuses
// the L3 Board, and navigates directly to that exact module, project, settings
// category, or highlighted setting item.
func (s *Shell) DockSurfaceToBoard(id string) error {
	spec, ok := s.LookupSurface(id)
	if !ok {
		return fmt.Errorf("unknown surface %q", id)
	}
	applog.Info("ui", "surface_dock", "surface", spec.ID, "view", spec.BoardView)
	if f := s.frags.byID(SurfaceFragmentID(spec.ID)); f != nil {
		s.closeFragment(f, "dock")
	}
	s.ShowConsole("dock")
	switch spec.Kind {
	case SurfaceKindModule:
		s.consoleSwitchView(spec.BoardView)
	case SurfaceKindProject:
		s.console.activeProjectID = spec.TargetParam
		s.consoleSwitchView(cViewProjectDetail)
	case SurfaceKindSettingsCat:
		ve := viewsExt(s)
		ia := iaExt(s)
		ve.settingsTab = spec.TargetParam
		ia.highlightSettingID = ""
		ia.lastBreadcrumbItem = ""
		ia.settingsQuery = ""
		s.setStr("console:set:query", &ia.settingsQuery, "")
		s.consoleSwitchView(cViewSettings)
	case SurfaceKindSettingItem:
		s.NavigateToConsoleSetting(spec.Category, spec.TargetParam, "")
	default:
		s.consoleSwitchView(cViewOverview)
	}
	s.invalidate()
	return nil
}

// ==================== SINGLE-SOURCE-OF-TRUTH SURFACE RENDERER ====================

func (s *Shell) surfaceIcon(spec SurfaceSpec) *ui.SVG {
	switch spec.Kind {
	case SurfaceKindSettingItem, SurfaceKindSettingsCat:
		return lucide.Settings()
	case SurfaceKindProject:
		return lucide.Folder()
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
	switch spec.Kind {
	case SurfaceKindSettingItem:
		if host == HostFloatingCard {
			ui.ScrollView().Key("surf-scroll-" + spec.ID).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					s.renderWithSurfaceHost(host, func() {
						ui.Column().Key("surf-set-item-" + spec.TargetParam).Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
							if !s.renderSettingItem(spec.TargetParam, host) {
								fine(s.tr("该设置项暂不可用。", "This setting is unavailable."))
							}
						})
					})
				})
			})
			return
		}
		s.renderWithSurfaceHost(host, func() {
			s.renderSettingItem(spec.TargetParam, host)
		})

	case SurfaceKindSettingsCat:
		if host == HostFloatingCard {
			ui.ScrollView().Key("surf-scroll-" + spec.ID).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					s.renderWithSurfaceHost(host, func() {
						ui.Column().Key("surf-set-cat-" + spec.TargetParam).Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
							s.renderSettingsCategoryTab(spec.TargetParam)
						})
					})
				})
			})
			return
		}
		s.renderWithSurfaceHost(host, func() {
			s.renderSettingsCategoryTab(spec.TargetParam)
		})

	case SurfaceKindProject:
		renderProj := func() {
			s.renderWithSurfaceHost(host, func() {
				s.consoleProjectDetailFor(spec.TargetParam)
			})
		}
		if host == HostFloatingCard {
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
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
			s.renderWithSurfaceHost(host, func() {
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
				case cViewHooks:
					s.consoleHooksView()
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
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				renderMod()
			})
			return
		}
		renderMod()

	default:
		fine(s.tr("未知面板类型。", "Unknown surface kind."))
	}
	_ = f
}

// renderSettingsCategoryTab renders the canonical body of a single Settings category.
func (s *Shell) renderSettingsCategoryTab(tab string) {
	switch tab {
	case "models":
		s.consoleSettingsModelsTab()
	case "appearance":
		s.consoleSettingsAppearanceTab()
	case "shortcuts":
		s.consoleSettingsShortcutsTab()
	case "privacy":
		s.consoleSettingsPrivacyTab()
	case "channels":
		s.consoleSettingsChannelsDreamsTab()
	case "team":
		s.consoleSettingsTeamTab()
	case "rules":
		s.consoleSettingsRulesTab()
	case "connectors":
		s.consoleSettingsConnectorsTab()
	default:
		s.consoleSettingsDomainsTab()
	}
}

// ==================== SHARED BOARD HEADER TEAR-OUT BUTTON ====================

// renderTearOutBtn renders the subtle "↗ 拆出卡片" (or "已拆出 · 放回") pill in
// Board module headers and individual Setting cards. Hidden automatically when
// already rendering inside a HostFloatingCard.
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
		lbl := s.tr("已拆出 · 放回", "Torn out · Dock")
		ui.Row().Key(key).Style(
			style.Height(26), style.Padding(0, 9), style.Radius(999), style.Gap(4), style.Align(style.Center),
			style.Background(accent.Container), style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(lbl + " " + norm).Tooltip(s.tr("收回桌面悬浮卡片到看板", "Dock floating card back to Board")).Children(func() {
			ui.Icon(lucide.ArrowDownLeft()).Style(style.FontSize(12), style.TextColor(accent.OnContainer), style.NoShrink(true))
			ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer), style.SingleLine(true))
		}).OnClick(func() {
			_ = s.DockSurfaceToBoard(norm)
		})
		return
	}

	lbl := s.tr("拆出卡片", "Tear out")
	ui.Row().Key(key).Style(
		style.Height(26), style.Padding(0, 9), style.Radius(999), style.Gap(4), style.Align(style.Center),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(lbl + " " + norm).Tooltip(s.tr("拆出为独立桌面悬浮卡片", "Tear out as floating desktop card")).Children(func() {
		ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.NoShrink(true))
		ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
	}).OnClick(func() {
		_, _ = s.TearOutSurface(norm)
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
	default:
		return ""
	}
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
