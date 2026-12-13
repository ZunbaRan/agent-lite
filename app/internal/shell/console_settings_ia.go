package shell

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/macos"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ==================== UNIFIED SETTINGS IA & PORTAL STATE ====================
//
// Solves the core UX friction reported on card-based desktops:
// "First glance is impressive, but after clicking multiple layers to find a
// setting, I cannot find it again next time."
//
// Architecture:
//   1. Single canonical 1D fixed-order Settings tree (all scattered capabilities
//      consolidated under predictable sections).
//   2. Cross-category live keyword + colloquial synonym filter with weighted
//      relevance ranking: Title (100) > Synonym (60) > Subtitle (30) > Category (10).
//   3. Dynamic breadcrumb + smart back button ("← 返回概览" / "← 返回对话") +
//      "最近修改 / 常用设置" quick-access strip + target highlight ring.
//   4. Chat-to-Setting natural-language router with strict action+entity
//      disambiguation (never hijacks normal work requests) + immediate apply
//      with 1-click Undo and canonical portal jump.

type consoleSettingDef struct {
	ID       string
	Tab      string
	TabLabel string
	Title    string
	Subtitle string
	Synonyms string
	GetBool  func() bool
	SetBool  func(bool)
}

type inlineSettingCard struct {
	Kind       string // "model" | "brief" | "clipboard" | "identity" | "rule" | "connector" | "mcp" | "permissions"
	Title      string
	Summary    string
	TargetTab  string
	TargetID   string
	TargetPath string
	Applied    string
	UndoLabel  string
	UndoFn     func()
	Undone     bool
	// Extra metadata for interactive inline controls
	RuleID string
	ConnID string
}

type consoleIAState struct {
	// Settings portal, search, highlight & recent history
	settingsQuery      string
	highlightSettingID string
	highlightSettingAt time.Time
	returnView         string
	lastBreadcrumbItem string
	recentSettingIDs   []string

	// Overview Quick Ask & shared Model/Thinking Popover
	overviewPrompt string
	modelPopOpen   bool
	modelPopAnchor string // "overview" | "chat"

	// Inline MCP add form & persistent Connectors sub-tab ("all" | "conns" | "mcp")
	connSubTab   string
	mcpAddOpen   bool
	mcpAddName   string
	mcpAddTarget string
	mcpAddExpIdx int
	mcpAddErr    string
}

var (
	consoleIAMu sync.Mutex
	consoleIAs  = map[*Shell]*consoleIAState{}
)

func iaExt(s *Shell) *consoleIAState {
	consoleIAMu.Lock()
	st, ok := consoleIAs[s]
	consoleIAMu.Unlock()
	if ok {
		return st
	}
	consoleIAMu.Lock()
	defer consoleIAMu.Unlock()
	if st, ok = consoleIAs[s]; ok {
		return st
	}
	st = &consoleIAState{
		recentSettingIDs: []string{"default-model", "evening-review", "conn-feishu", "clip-record"},
		mcpAddExpIdx:     1,
	}
	consoleIAs[s] = st
	return st
}

// ==================== SHARED FORMATTING & SEMANTIC HELPERS ====================

func (s *Shell) thinkingDepthLabel(lvl string) string {
	switch strings.ToLower(strings.TrimSpace(lvl)) {
	case "off", "none":
		return s.tr("关", "Off")
	case "low", "minimal":
		return s.tr("低", "Low")
	case "medium":
		return s.tr("中", "Med")
	case "high":
		return s.tr("高", "High")
	case "max":
		return s.tr("极深", "Max")
	default:
		return s.tr("低", "Low")
	}
}

// modelCapsuleLabel renders an unambiguous model + thinking depth label with a
// colon ("思考：高" / "思考：低") so Chinese readers never misread "思考中" as a
// live loading spinner.
func (s *Shell) modelCapsuleLabel(model, thinking string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		m = "deepseek-v4-flash"
	}
	lvl := wbClampThinkingForModel(m, thinking)
	return fmt.Sprintf("%s · %s%s", m, s.tr("思考：", "Think: "), s.thinkingDepthLabel(lvl))
}

func (s *Shell) mcpExposureMeta(exp string) (short, desc string, bg, fg style.Color) {
	switch strings.ToLower(strings.TrimSpace(exp)) {
	case "direct":
		return s.tr("Direct · 直连", "Direct"),
			s.tr("对话随时可见", "Always visible in chat"),
			theme.RunBg, theme.RunFg
	case "codemode":
		return s.tr("Code · 脚本", "Code"),
			s.tr("仅代码沙箱调用", "Code sandbox only"),
			theme.Seed(theme.SeedSlate).Container, theme.Seed(theme.SeedSlate).OnContainer
	case "deferred":
		return s.tr("Defer · 按需", "Defer"),
			s.tr("用到时再加载", "Load on demand"),
			theme.WaitBg, theme.WaitFg
	default:
		return s.tr("Hide · 隐藏", "Hide"),
			s.tr("后台运行不暴露", "Runs in background, hidden"),
			theme.SurfaceContainer, theme.Ink2
	}
}

func (s *Shell) settingsTabLabel(tab string) string {
	switch tab {
	case "models":
		return s.tr("模型与智能", "Models & AI")
	case "appearance":
		return s.tr("常规与外观", "General & Appearance")
	case "shortcuts":
		return s.tr("快捷键与简报", "Shortcuts & Briefings")
	case "connectors":
		return s.tr("连接器", "Connectors & MCP")
	case "privacy":
		return s.tr("权限与隐私", "Permissions & Privacy")
	case "domains":
		return s.tr("业务模块边界", "Business Modules")
	case "channels":
		return s.tr("渠道与守护", "Channels & Dreams")
	case "team":
		return s.tr("团队与成员", "Team & A2A")
	case "rules":
		return s.tr("全局与个人规则", "Global & Rules")
	default:
		return s.tr("设置", "Settings")
	}
}

func (s *Shell) applyDefaultModelThinking(model, thinking string) {
	if strings.TrimSpace(model) == "" {
		if s.settings != nil {
			model = s.settings.get().Model
		}
		if model == "" {
			model = Models[0]
		}
	}
	clamped := wbClampThinkingForModel(model, thinking)
	if s.settings != nil {
		s.settings.update(func(x *Settings) {
			x.Model = model
			x.Thinking = clamped
		})
	}
	// Collect s.backend and every active session backend (including side chats)
	// so switching the default model takes effect immediately across sessions.
	type backendTarget struct {
		b        agent.Backend
		model    string
		thinking string
	}
	var targets []backendTarget
	seen := map[agent.Backend]bool{}
	if s.backend != nil {
		seen[s.backend] = true
		targets = append(targets, backendTarget{b: s.backend, model: model, thinking: clamped})
	}
	s.sessRT.mu.Lock()
	for sid, b := range s.sessRT.backends {
		if b == nil || seen[b] {
			continue
		}
		seen[b] = true
		tm, tt := model, clamped
		if rec := s.sessionByID(sid); rec != nil && rec.Kind == "workbench" &&
			(strings.TrimSpace(rec.Model) != "" || strings.TrimSpace(rec.Thinking) != "") {
			tm, tt = s.EffectiveSessionModelThinking(sid)
		}
		targets = append(targets, backendTarget{b: b, model: tm, thinking: tt})
	}
	s.sessRT.mu.Unlock()

	if len(targets) > 0 {
		go func(list []backendTarget) {
			for _, t := range list {
				_ = t.b.SetModel(t.model, t.thinking)
			}
		}(targets)
	}
	s.recordSettingTouch("default-model")
	s.invalidate()
}

func (s *Shell) recordSettingTouch(settingID string) {
	if settingID == "" {
		return
	}
	ia := iaExt(s)
	next := make([]string, 0, 6)
	next = append(next, settingID)
	for _, id := range ia.recentSettingIDs {
		if id != settingID {
			next = append(next, id)
		}
		if len(next) >= 5 {
			break
		}
	}
	ia.recentSettingIDs = next
	for _, def := range s.consoleSettingCatalog() {
		if def.ID == settingID {
			ia.lastBreadcrumbItem = def.Title
			break
		}
	}
}

// NavigateToConsoleSetting is the single-source-of-truth portal used by Lite
// Overview cards, Model Popover, Cmd+K Explore, and Chat inline setting cards.
// It opens Console Settings on the canonical tab, highlights the exact row,
// updates breadcrumbs, and stores returnView for 1-click return.
func (s *Shell) NavigateToConsoleSetting(tab, settingID, returnView string) {
	if tab == "" {
		tab = "models"
	}
	ve := viewsExt(s)
	ia := iaExt(s)
	if returnView != "" && returnView != cViewSettings {
		ia.returnView = returnView
	}
	ve.settingsTab = tab
	if tab == "connectors" {
		if strings.HasPrefix(settingID, "mcp-") {
			ia.connSubTab = "mcp"
		} else {
			ia.connSubTab = "all"
		}
	}
	ia.highlightSettingID = settingID
	ia.highlightSettingAt = time.Now()
	ia.modelPopOpen = false
	ia.settingsQuery = ""
	s.setStr("console:set:query", &ia.settingsQuery, "")

	ia.lastBreadcrumbItem = ""
	for _, def := range s.consoleSettingCatalog() {
		if def.ID == settingID {
			ia.lastBreadcrumbItem = def.Title
			break
		}
	}
	if !s.IsConsoleVisible() {
		s.ShowConsole("setting-portal")
	}
	s.consoleSwitchView(cViewSettings)
	s.invalidate()
}

func (s *Shell) isSettingHighlighted(settingID string) bool {
	ia := iaExt(s)
	return ia.highlightSettingID != "" && ia.highlightSettingID == settingID
}

// ==================== CANONICAL SETTINGS CATALOG & WEIGHTED SEARCH ====================

func (s *Shell) consoleSettingCatalog() []consoleSettingDef {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	defs := []consoleSettingDef{
		{
			ID:       "default-model",
			Tab:      "models",
			TabLabel: s.settingsTabLabel("models"),
			Title:    s.tr("默认模型与思考深度", "Default Model & Thinking Depth"),
			Subtitle: s.modelCapsuleLabel(st.Model, st.Thinking),
			Synonyms: "model llm deepseek flash pro reasoner think 思考 模型 深度 推理 换模型 切换模型",
		},
		{
			ID:       "smart-suggest",
			Tab:      "models",
			TabLabel: s.settingsTabLabel("models"),
			Title:    s.tr("智能建议与 Tab 补全", "Smart Suggestions & Tab Completion"),
			Subtitle: s.tr("输入时自动生成情境建议与快捷补全", "Context-aware suggestions while typing"),
			Synonyms: "suggest autocomplete tab ghost 智能 建议 补全 幽灵",
			GetBool:  func() bool { return s.settings != nil && s.settings.get().smartSuggestEnabled() },
			SetBool: func(v bool) {
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.SmartSuggest = &v })
				}
				if !v {
					s.clearSmartSuggestions(true)
				}
				s.recordSettingTouch("smart-suggest")
				s.invalidate()
			},
		},
		{
			ID:       "theme-skin",
			Tab:      "appearance",
			TabLabel: s.settingsTabLabel("appearance"),
			Title:    s.tr("视觉皮肤与默认呼出形态", "Theme Skin & Default Launch Mode"),
			Subtitle: s.tr("切换纸面 / 深墨 / 磨砂皮肤与轻浮窗启动形态", "Paper, Dark, or Glass skin and launch mode"),
			Synonyms: "theme skin dark light paper glass mode 皮肤 主题 深色 浅色 暗色 纸面 轻浮窗 启动形态",
		},
		{
			ID:       "make-room",
			Tab:      "appearance",
			TabLabel: s.settingsTabLabel("appearance"),
			Title:    s.tr("卡片自动避让其他窗口", "Auto Make-Room for Cards"),
			Subtitle: s.tr("关闭可保持桌面卡片空间位置稳定", "Turn off to keep desktop card positions anchored"),
			Synonyms: "make room avoid layout spatial 避让 漂移 位置 锁定 卡片布局",
			GetBool:  func() bool { return s.settings != nil && s.settings.get().MakeRoom },
			SetBool: func(v bool) {
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.MakeRoom = v })
				}
				s.arrange()
				s.recordSettingTouch("make-room")
				s.invalidate()
			},
		},
		{
			ID:       "update-alerts",
			Tab:      "appearance",
			TabLabel: s.settingsTabLabel("appearance"),
			Title:    s.tr("新版本提醒与自动更新", "Update Alerts & In-Place Updates"),
			Subtitle: s.tr("有新版本时提醒并支持原地更新", "Notify on new versions with in-place updates"),
			Synonyms: "update upgrade version release auto 更新 升级 新版本 自动更新 启动",
			GetBool:  func() bool { return s.settings != nil && s.settings.get().EffectiveUpdateAlerts() },
			SetBool: func(v bool) {
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.UpdateAlerts = &v })
				}
				s.recordSettingTouch("update-alerts")
				s.invalidate()
			},
		},
		{
			ID:       "floating-ball",
			Tab:      "appearance",
			TabLabel: s.settingsTabLabel("appearance"),
			Title:    s.tr("桌面悬浮球与 Dock 图标", "Floating Ball & Dock Icon"),
			Subtitle: s.tr("控制桌面常驻悬浮球与系统程序坞显示", "Toggle desktop floating ball and macOS Dock icon"),
			Synonyms: "ball dock icon floating 悬浮球 球 程序坞 图标 语言 language",
			GetBool:  func() bool { return s.settings != nil && s.settings.get().Ball },
			SetBool: func(v bool) {
				if s.settings != nil {
					s.setBall(v)
				}
				s.recordSettingTouch("floating-ball")
				s.invalidate()
			},
		},
		{
			ID:       "global-hotkeys",
			Tab:      "shortcuts",
			TabLabel: s.settingsTabLabel("shortcuts"),
			Title:    s.tr("全局快捷键速查", "Global Hotkeys"),
			Subtitle: s.tr("轻浮窗 ⌥ Space · 侧边面板 ⌥⇧ Space · 检索 ⌘ K · 设置 ⌘ ,", "Lite ⌥ Space · Panel ⌥⇧ Space · Search ⌘ K · Settings ⌘ ,"),
			Synonyms: "hotkey shortcut keybinding option space 快捷键 热键 呼出 轻浮窗 组合键",
		},
		{
			ID:       "morning-brief",
			Tab:      "shortcuts",
			TabLabel: s.settingsTabLabel("shortcuts"),
			Title:    s.tr("晨间简报（每日 09:00）", "Morning Briefing (09:00)"),
			Subtitle: s.tr("每天早上自动汇总日程与待办焦点", "Daily morning focus summary"),
			Synonyms: "morning brief daily 晨报 晨间 简报 早上 推送 通知 定时",
			GetBool:  func() bool { return s.settings != nil && s.settings.get().TodayBrief },
			SetBool: func(v bool) {
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.TodayBrief = v })
				}
				s.recordSettingTouch("morning-brief")
				s.invalidate()
			},
		},
		{
			ID:       "evening-review",
			Tab:      "shortcuts",
			TabLabel: s.settingsTabLabel("shortcuts"),
			Title:    s.tr("晚间回顾（18:00 后）", "Evening Review (After 18:00)"),
			Subtitle: s.tr("傍晚复盘今日进展并整理明日待办", "Evening wrap-up and tomorrow's plan"),
			Synonyms: "evening review night 晚报 晚间 回顾 18:00 推送 通知 打扰 关掉晚报",
			GetBool:  func() bool { return s.settings != nil && s.settings.get().TodayReview },
			SetBool: func(v bool) {
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.TodayReview = v })
				}
				s.recordSettingTouch("evening-review")
				s.invalidate()
			},
		},
		{
			ID:       "mcp-list",
			Tab:      "connectors",
			TabLabel: s.settingsTabLabel("connectors"),
			Title:    s.tr("外部 MCP 工具服务与暴露策略", "External MCP Servers & Exposure"),
			Subtitle: s.tr("管理 stdio / HTTP MCP 服务与 Direct / Code / Defer / Hide 暴露策略", "Manage MCP servers and Direct/Code/Defer/Hide exposure"),
			Synonyms: "mcp server tool stdio http direct codemode deferred hidden 暴露 策略 工具 扩展 服务",
		},
		{
			ID:       "conn-feishu",
			Tab:      "connectors",
			TabLabel: s.settingsTabLabel("connectors"),
			Title:    s.tr("飞书 / Lark 与外部数据源连接器", "Feishu / Lark & External Connectors"),
			Subtitle: s.tr("管理飞书、GitHub、Notion 等只读与可读写授权", "Manage read-only and read-write connector access"),
			Synonyms: "connector feishu lark github notion linear 连接器 飞书 只读 读写 权限 外部数据源",
		},
		{
			ID:       "auto-approve-local",
			Tab:      "privacy",
			TabLabel: s.settingsTabLabel("privacy"),
			Title:    s.tr("本地操作免审批模式", "Auto-Approve Local Actions"),
			Subtitle: s.tr("日常读文件与本机命令免弹窗执行；A2A、发消息与高危操作仍需确认", "Run routine local reads/commands silently; A2A, outbound & destructive ops still confirm"),
			Synonyms: "auto approve bash sandbox popup confirm 免审批 免打扰 自动批准 弹窗 确认 权限 bash 命令",
			GetBool:  func() bool { return s.settings == nil || s.settings.get().EffectiveAutoApproveLocal() },
			SetBool: func(on bool) {
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.AutoApproveLocal = &on })
				}
				s.recordSettingTouch("auto-approve-local")
				s.invalidate()
			},
		},
		{
			ID:       "perm-screen",
			Tab:      "privacy",
			TabLabel: s.settingsTabLabel("privacy"),
			Title:    s.tr("macOS 系统权限（录屏 / 辅助功能 / 磁盘 / 通知）", "macOS System Permissions"),
			Subtitle: s.tr("检查并授权屏幕录制、辅助功能、完全磁盘访问与通知", "Check and grant Screen Recording, Accessibility, Disk & Notifications"),
			Synonyms: "permission tcc screen recording accessibility disk notification 权限 授权 录屏 屏幕录制 辅助功能 磁盘 通知 macos",
		},
		{
			ID:       "clip-record",
			Tab:      "privacy",
			TabLabel: s.settingsTabLabel("privacy"),
			Title:    s.tr("记录剪贴板历史", "Record Clipboard History"),
			Subtitle: s.tr("关闭即暂停记录本机复制内容，保护敏感信息", "Turn off to pause local clipboard history recording"),
			Synonyms: "clipboard clip copy paste pause privacy 剪贴板 剪切板 暂停 记录 隐私 复制 密码管理器",
			GetBool:  func() bool { return s.settings == nil || !s.settings.get().ClipPaused },
			SetBool: func(record bool) {
				if s.settings != nil {
					s.settings.update(func(x *Settings) {
						x.ClipPaused = !record
						x.ClipResume = time.Time{}
					})
				}
				s.recordSettingTouch("clip-record")
				s.invalidate()
			},
		},
		{
			ID:       "a2a-name",
			Tab:      "team",
			TabLabel: s.settingsTabLabel("team"),
			Title:    s.tr("对外助理名称与局域网 A2A 协同", "Assistant Name & LAN A2A Collaboration"),
			Subtitle: s.tr("当前对外名称：", "Current name: ") + st.EffectiveAgentName(),
			Synonyms: "a2a name identity agent lan peer 助理名称 名字 对外名称 身份 局域网 协同 同伴",
		},
		{
			ID:       "rules-optional",
			Tab:      "rules",
			TabLabel: s.settingsTabLabel("rules"),
			Title:    s.tr("团队协作规则与个人规则（USER.md）", "Team & Personal Rules (USER.md)"),
			Subtitle: s.tr("开关团队口径规范与自定义个人偏好规则", "Toggle team guidelines and edit personal rules"),
			Synonyms: "rule policy user.md email tone 规则 口径 邮件规范 团队规则 个人规则 约束",
		},
		{
			ID:       "channels-launchd",
			Tab:      "channels",
			TabLabel: s.settingsTabLabel("channels"),
			Title:    s.tr("开机自动启动、飞书渠道与记忆整理", "Launch at Login, Channels & Memory Dreams"),
			Subtitle: s.tr("配置开机守护进程、飞书消息接入与夜间记忆归纳", "Configure launchd daemon, Feishu bot bridge & memory dreams"),
			Synonyms: "launchd login autostart startup daemon channel dream 开机 自启 启动 守护 渠道 记忆",
		},
		{
			ID:       "domain-modules",
			Tab:      "domains",
			TabLabel: s.settingsTabLabel("domains"),
			Title:    s.tr("业务模块开关与工作区边界", "Domain Modules & Workspace Slots"),
			Subtitle: s.tr("启停研发、交付、增长模块并联动项目与文件目录", "Toggle product, delivery & growth workspace modules"),
			Synonyms: "domain module slot business 业务 模块 边界 研发 交付 增长 扩展槽",
		},
	}

	// Dynamically index individual configured external MCP servers so searching
	// a specific server name (or "MCP") always surfaces exact servers right on top.
	if s.mcpStore != nil {
		if srvs, err := s.mcpStore.List(); err == nil {
			for _, srv := range srvs {
				srv := srv
				if srv.Builtin {
					continue
				}
				short, desc, _, _ := s.mcpExposureMeta(srv.EffectiveExposure())
				defs = append(defs, consoleSettingDef{
					ID:       "mcp-" + srv.Name,
					Tab:      "connectors",
					TabLabel: s.settingsTabLabel("connectors"),
					Title:    fmt.Sprintf("MCP · %s", srv.Name),
					Subtitle: fmt.Sprintf("%s（%s）· %s", short, desc, srv.TransportSummary()),
					Synonyms: "mcp tool server 外部工具 暴露 " + srv.Name + " " + srv.EffectiveExposure() + " " + srv.Description,
					GetBool:  func() bool { return srv.IsEnabled() },
					SetBool: func(next bool) {
						_ = s.mcpStore.SetEnabled(srv.Name, next)
						s.recordSettingTouch("mcp-" + srv.Name)
						s.reloadAgentAsync(s.tr("已更新 MCP：", "Updated MCP: ") + srv.Name)
					},
				})
			}
		}
	}

	return defs
}

// scoreSettingMatch ranks setting definitions with deterministic relevance:
// Title hit (100) > Colloquial synonym hit (60) > Subtitle hit (30) > Category (10).
// Every query token must match somewhere across the 4 fields.
func scoreSettingMatch(def consoleSettingDef, rawQuery string) int {
	q := strings.ToLower(strings.TrimSpace(rawQuery))
	if q == "" {
		return 0
	}
	title := strings.ToLower(def.Title)
	syns := strings.ToLower(def.Synonyms)
	sub := strings.ToLower(def.Subtitle)
	tab := strings.ToLower(def.TabLabel)

	terms := strings.Fields(q)
	total := 0
	for _, t := range terms {
		switch {
		case strings.Contains(title, t):
			if strings.HasPrefix(title, t) {
				total += 120
			} else {
				total += 100
			}
		case strings.Contains(syns, t):
			total += 60
		case strings.Contains(sub, t):
			total += 30
		case strings.Contains(tab, t):
			total += 10
		default:
			return 0
		}
	}
	return total
}

func (s *Shell) searchConsoleSettings(query string) []consoleSettingDef {
	type scored struct {
		def   consoleSettingDef
		score int
	}
	var hits []scored
	for _, def := range s.consoleSettingCatalog() {
		if sc := scoreSettingMatch(def, query); sc > 0 {
			hits = append(hits, scored{def: def, score: sc})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		return hits[i].score > hits[j].score
	})
	out := make([]consoleSettingDef, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.def)
	}
	return out
}

// ==================== HIGHLIGHTED SETTING CARD WRAPPER ====================

func (s *Shell) consoleSettingHighlightCard(settingID, key string, body func()) {
	s.consoleSettingHighlightCardAny([]string{settingID}, key, body)
}

func (s *Shell) consoleSettingHighlightCardAny(settingIDs []string, key string, body func()) {
	accent := s.consoleAccent()
	hl := false
	for _, id := range settingIDs {
		if s.isSettingHighlighted(id) {
			hl = true
			break
		}
	}
	borderCol := theme.Outline
	borderW := float32(1)
	bg := theme.SurfaceLowest
	if hl {
		borderCol = accent.Primary
		borderW = 2
		bg = accent.Container
	}
	ui.Column().Key(key).Style(
		style.Width(style.Fill), style.Padding(16, 18), style.Radius(16), style.Gap(12),
		style.Background(bg), style.BorderWidth(borderW), style.BorderColor(borderCol),
	).Children(func() {
		if hl {
			ui.Row().Key(key + "-hl-bar").Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				s.consolePill(s.tr("已定位", "Located"), accent.Primary, accent.OnPrimary)
				ui.Text(s.tr("已为你定位到此设置项", "Navigated directly to this setting")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.OnContainer))
			})
		}
		body()
	})
}

// ==================== NEW UNIFIED SETTINGS TABS ====================

func (s *Shell) consoleSettingsModelsTab() {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	curModel := st.Model
	if curModel == "" {
		curModel = Models[0]
	}
	curThink := wbClampThinkingForModel(curModel, st.Thinking)

	s.consoleSettingHighlightCard("default-model", "c-set-models", func() {
		ui.Text(s.tr("默认模型与思考深度", "Default Model & Thinking Depth")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("全局默认模型会同步应用于轻卡概览、主对话与新会话；思考深度按模型能力自动对齐。", "Default model syncs across Overview, Chat, and new sessions; thinking levels align to the selected model.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))

		// Default model selector
		ui.Row().Style(style.Align(style.Center), style.Padding(4, 0)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("默认模型", "Default Model")).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink))
				ui.Text(s.tr("Flash 响应更快，Pro 适合深度分析与复杂任务", "Flash is faster; Pro handles complex reasoning")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			ui.Row().Style(style.Height(32), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				for _, m := range Models {
					m := m
					active := curModel == m
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if active {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					ui.Row().Key("set-mdl-"+m).Style(
						style.Height(26), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(m).Children(func() {
						ui.Text(m).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.applyDefaultModelThinking(m, curThink)
						s.consoleToast(s.tr("已切换默认模型：", "Model switched: ") + s.modelCapsuleLabel(m, curThink))
					})
				}
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		// Thinking depth selector (aligned to wbSupportedThinkingLevels)
		levels := wbSupportedThinkingLevels(curModel)
		ui.Row().Style(style.Align(style.Center), style.Padding(4, 0)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("思考深度", "Thinking Depth")).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink))
				ui.Text(s.tr("当前配置：", "Active: ")+s.modelCapsuleLabel(curModel, curThink)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			ui.Row().Style(style.Height(32), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				for _, lv := range levels {
					lv := lv
					active := curThink == lv
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if active {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					lbl := s.thinkingDepthLabel(lv)
					ui.Row().Key("set-thk-"+lv).Style(
						style.Height(26), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("思考：", "Think: ") + lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.applyDefaultModelThinking(curModel, lv)
						s.consoleToast(s.tr("已更新思考深度：", "Thinking updated: ") + s.modelCapsuleLabel(curModel, lv))
					})
				}
			})
		})
	})

	s.consoleSettingHighlightCard("smart-suggest", "c-set-suggest", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("智能建议与 Tab 补全", "Smart Suggestions & Tab Completion")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("在输入框中根据当前上下文提供一键补全与后续建议芯片。", "Provide context-aware ghost completions and follow-up chips while typing.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			})
			on := st.smartSuggestEnabled()
			s.consoleToggleSwitch("sw-smart-suggest", s.tr("智能建议与 Tab 补全", "Smart Suggestions"), on, func() {
				next := !on
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.SmartSuggest = &next })
				}
				if !next {
					s.clearSmartSuggestions(true)
				}
				s.recordSettingTouch("smart-suggest")
				s.invalidate()
			})
		})
	})
}

func (s *Shell) consoleSettingsShortcutsTab() {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}

	renderHotkeys := func() {
		s.consoleSettingHighlightCard("global-hotkeys", "c-set-hotkeys", func() {
			ui.Text(s.tr("全局快捷键速查", "Global Hotkeys")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr("在任意桌面应用中均可随时呼出 Agent Lite 或直达检索与设置。", "Summon Agent Lite, Search, or Settings from any desktop app.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))

			hkTile := func(k, label, keys string) {
				ui.Row().Key(k).Style(
					style.Grow(1), style.MinWidth(0), style.Padding(10, 12), style.Radius(12),
					style.Background(theme.SurfaceLow), style.Align(style.Center), style.Gap(8),
				).Children(func() {
					ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
					ui.Box().Style(
						style.Padding(3, 8), style.Radius(8), style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Outline), style.NoShrink(true),
					).Children(func() {
						ui.Text(keys).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
					})
				})
			}

			ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
				hkTile("hk-lite", s.tr("呼出轻浮窗", "Toggle Lite Bar"), "⌥ Space")
				hkTile("hk-panel", s.tr("呼出侧边对话卡", "Toggle Side Panel"), "⌥⇧ Space")
			})
			ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
				hkTile("hk-cmdk", s.tr("全局检索（设置 / 对话 / 应用）", "Global Search"), "⌘ K")
				hkTile("hk-set", s.tr("打开设置与能力", "Open Settings"), "⌘ ,")
			})
		})
	}
	renderMorning := func() {
		s.consoleSettingHighlightCard("morning-brief", "c-set-morning", func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
					ui.Text(s.tr("晨间简报（每日 09:00）", "Morning Briefing (09:00)")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("每天早上自动整理今日日程、未完成高优待办与重点提醒。", "Summarize today's schedule, top todos, and reminders each morning.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-morning-brief", s.tr("晨间简报", "Morning Briefing"), st.TodayBrief, func() {
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.TodayBrief = !x.TodayBrief })
					}
					s.recordSettingTouch("morning-brief")
					s.invalidate()
				})
			})
		})
	}
	renderEvening := func() {
		s.consoleSettingHighlightCard("evening-review", "c-set-evening", func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
					ui.Text(s.tr("晚间回顾（18:00 后）", "Evening Review (After 18:00)")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("傍晚自动汇总当日产出与未闭环事项，关闭后不再晚间推送打扰。", "Wrap up the day after 18:00. Turn off to stop evening pushes.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-evening-review", s.tr("晚间回顾", "Evening Review"), st.TodayReview, func() {
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.TodayReview = !x.TodayReview })
					}
					s.recordSettingTouch("evening-review")
					s.invalidate()
				})
			})
		})
	}

	// Fixed permanent order (never reorders/teleports cards mid-interaction!)
	renderHotkeys()
	renderMorning()
	renderEvening()
}

func (s *Shell) consoleSettingsPrivacyTab() {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	items := s.permissionItems()
	missing := 0
	for _, it := range items {
		if !it.granted {
			missing++
		}
	}

	renderPerms := func() {
		s.consoleSettingHighlightCard("perm-screen", "c-set-perms", func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("macOS 系统权限", "macOS System Permissions")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
						if missing == 0 {
							s.consolePill(s.tr("全部已授权", "All Granted"), theme.OkBg, theme.OkFg)
						} else {
							s.consolePill(fmt.Sprintf(s.tr("%d 项待授权", "%d Needed"), missing), theme.WaitBg, theme.WaitFg)
						}
					})
					ui.Text(s.tr("所有感知与权限仅在本机运行生效，绝不上传屏幕内容。", "Permissions stay strictly local on your Mac.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleQuietBtn("cset-perm-refresh", s.tr("刷新状态", "Refresh"), func() {
					macos.RefreshNotificationsGranted()
					s.refreshPermissionsNow()
					s.consoleToast(s.tr("已刷新 macOS 权限状态", "Permissions refreshed"))
				})
			})

			for _, it := range items {
				it := it
				ui.Row().Key("cset-pr-"+it.key).Style(
					style.Padding(7, 12), style.Radius(11), style.Gap(10), style.Align(style.Center),
					style.Background(theme.SurfaceLow),
				).Children(func() {
					ui.Icon(it.icon).Style(style.FontSize(15), style.TextColor(theme.Ink2), style.NoShrink(true))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Text(it.title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
							if it.granted {
								s.consolePill(s.tr("已授权", "Granted"), theme.OkBg, theme.OkFg)
							} else {
								s.consolePill(s.tr("未授权", "Not Granted"), theme.WaitBg, theme.WaitFg)
							}
						})
						ui.Text(it.desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
					if !it.granted {
						s.consoleTintedBtn("cset-grant-"+it.key, s.tr("前往授权", "Grant"), func() {
							macos.OpenPrivacyPane(it.key)
							s.recordSettingTouch("perm-screen")
						})
					}
				})
			}
		})
	}

	// Positive clipboard recording switch (ON = recording, OFF = paused)
	recording := !st.ClipPaused
	renderClip := func() {
		s.consoleSettingHighlightCard("clip-record", "c-set-clip", func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("记录剪贴板历史", "Record Clipboard History")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
						if recording {
							s.consolePill(s.tr("记录中", "Recording"), theme.OkBg, theme.OkFg)
						} else {
							s.consolePill(s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg)
						}
					})
					ui.Text(s.tr("关闭即暂停记录本机复制内容；助理永远无法读取剪贴板明文。", "Turn off to pause recording. The assistant never reads clipboard contents.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-clip-record", s.tr("切换记录剪贴板历史", "Toggle Clipboard Recording"), recording, func() {
					if s.settings != nil {
						s.settings.update(func(x *Settings) {
							x.ClipPaused = !x.ClipPaused
							x.ClipResume = time.Time{}
						})
					}
					s.recordSettingTouch("clip-record")
					s.invalidate()
				})
			})

			if len(st.ClipExclude) > 0 {
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Text(s.tr("永不记录的密码管理器与隐私应用：", "Always excluded password managers & private apps:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
						seen := map[string]bool{}
						var names []string
						for _, bid := range st.ClipExclude {
							lbl := friendlyClipExcludeName(s, bid)
							if !seen[lbl] {
								seen[lbl] = true
								names = append(names, lbl)
							}
						}
						for i, lbl := range names {
							if i >= 6 {
								s.consolePill(fmt.Sprintf("+%d", len(names)-6), theme.SurfaceContainer, theme.Ink2)
								break
							}
							s.consolePill(lbl, theme.SurfaceContainer, theme.Ink2)
						}
					})
				})
			}
		})
	}

	autoLocal := st.EffectiveAutoApproveLocal()
	renderAutoApprove := func() {
		s.consoleSettingHighlightCard("auto-approve-local", "c-set-auto-approve", func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("本地操作免审批模式", "Auto-Approve Local Actions")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
						if autoLocal {
							s.consolePill(s.tr("已开启 · 免打扰", "Enabled"), theme.OkBg, theme.OkFg)
						} else {
							s.consolePill(s.tr("逐条确认", "Ask Each Time"), theme.WaitBg, theme.WaitFg)
						}
					})
					ui.Text(s.tr("日常查看项目、读取本机文件与执行常规命令自动放行，不再弹出 bash 技术确认框；跨人 A2A 分享、对外发送与系统破坏命令始终受保护。", "Routine local reads and workspace commands run silently without technical bash popups. Cross-user A2A, outbound sends, and destructive commands remain protected.")).
						Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				s.consoleToggleSwitch("sw-auto-approve", s.tr("切换本地操作免审批模式", "Toggle Local Auto-Approve"), autoLocal, func() {
					next := !autoLocal
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.AutoApproveLocal = &next })
					}
					s.recordSettingTouch("auto-approve-local")
					s.invalidate()
				})
			})
		})
	}

	// Fixed permanent order (never reorders/teleports cards mid-interaction!)
	renderAutoApprove()
	renderPerms()
	renderClip()
}

func friendlyClipExcludeName(s *Shell, bundleID string) string {
	switch strings.ToLower(strings.TrimSpace(bundleID)) {
	case "com.apple.keychainaccess":
		return s.tr("钥匙串访问", "Keychain Access")
	case "com.apple.passwords":
		return s.tr("Apple 密码", "Apple Passwords")
	case "com.1password.1password", "com.agilebits.onepassword7":
		return "1Password"
	case "com.bitwarden.desktop":
		return "Bitwarden"
	case "com.lastpass.lastpass":
		return "LastPass"
	case "com.dashlane.dashlanephonefinal":
		return "Dashlane"
	case "in.sinew.enpass-desktop":
		return "Enpass"
	case "org.keepassxc.keepassxc":
		return "KeePassXC"
	default:
		if parts := strings.Split(bundleID, "."); len(parts) > 0 {
			return parts[len(parts)-1]
		}
		return bundleID
	}
}

// consoleSettingsMCPSection renders external MCP servers & human-readable
// exposure controls directly inside Settings -> Connectors so MCP is never
// buried in a separate floating card.
func (s *Shell) consoleSettingsMCPSection() {
	ia := iaExt(s)
	s.consoleSettingHighlightCard("mcp-list", "c-set-mcp", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("外部 MCP 工具服务", "External MCP Tool Servers")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("右侧总开关控制启停；暴露策略分 4 档：Direct 直连（对话随时可见）· Code 脚本 · Defer 按需加载 · Hide 隐藏（后台运行但不暴露给模型）。", "Switch starts/stops the server; Exposure has 4 modes: Direct · Code · Defer · Hide (runs hidden).")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			addLbl := s.tr("+ 添加 MCP", "+ Add MCP")
			if ia.mcpAddOpen {
				addLbl = s.tr("取消", "Cancel")
			}
			s.consoleQuietBtn("cset-mcp-add-btn", addLbl, func() {
				ia.mcpAddOpen = !ia.mcpAddOpen
				ia.mcpAddErr = ""
				s.invalidate()
			})
		})

		if ia.mcpAddOpen {
			nameSig := s.strSig("console:mcp:name", &ia.mcpAddName)
			targetSig := s.strSig("console:mcp:target", &ia.mcpAddTarget)
			ui.Column().Key("cset-mcp-form").Style(
				style.Padding(12, 14), style.Radius(12), style.Gap(8),
				style.Background(theme.SurfaceLow),
			).Children(func() {
				if ia.mcpAddErr != "" {
					ui.Text(ia.mcpAddErr).Style(style.FontSize(11.5), style.TextColor(theme.TomatoD))
				}
				ui.Row().Style(style.Gap(8)).Children(func() {
					s.bindInput("console:mcp:name", &ia.mcpAddName, nil).
						Placeholder(s.tr("名称，如 figma-dev", "Name, e.g. github")).
						Key("cset-mcp-name").Style(style.Width(170), s.consoleInputStyle())
					s.bindInput("console:mcp:target", &ia.mcpAddTarget, nil).
						Placeholder(s.tr("命令或 https://… 地址", "Command or https://… URL")).
						Key("cset-mcp-target").Style(style.Grow(1), s.consoleInputStyle())
					s.consolePrimaryBtn("cset-mcp-save", s.tr("保存", "Save"), func() {
						if s.mcpStore == nil {
							return
						}
						n := strings.TrimSpace(nameSig.Peek())
						tgt := strings.TrimSpace(targetSig.Peek())
						if n == "" || tgt == "" {
							ia.mcpAddErr = s.tr("请填写名称与地址/命令", "Name and target are required")
							s.invalidate()
							return
						}
						srv := buildMCPServer(n, tgt, ia.mcpAddExpIdx)
						if err := s.mcpStore.Upsert(srv); err != nil {
							ia.mcpAddErr = err.Error()
							s.invalidate()
							return
						}
						ia.mcpAddOpen = false
						ia.mcpAddErr = ""
						s.setStr("console:mcp:name", &ia.mcpAddName, "")
						s.setStr("console:mcp:target", &ia.mcpAddTarget, "")
						s.recordSettingTouch("mcp-list")
						s.reloadAgentAsync(s.tr("已保存 MCP 服务：", "Saved MCP server: ") + srv.Name)
					})
				})
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("暴露策略：", "Exposure:")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
					for idx, exp := range sysmgr.Exposures {
						idx, exp := idx, exp
						eShort, eDesc, _, _ := s.mcpExposureMeta(exp)
						act := ia.mcpAddExpIdx == idx
						bg, fg, fw := theme.SurfaceLowest, theme.Ink2, style.Weight(500)
						if act {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						ui.Row().Key("cset-mcp-add-exp-"+exp).Style(
							style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(eShort).Tooltip(eDesc).Children(func() {
							ui.Text(eShort).Style(style.FontSize(11), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							ia.mcpAddExpIdx = idx
							s.invalidate()
						})
					}
				})
			})
		}

		if s.mcpStore == nil {
			ui.Text(s.tr("当前运行环境未启用 MCP 存储。", "MCP store not initialized.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			return
		}
		servers, err := s.mcpStore.List()
		if err != nil {
			ui.Text(err.Error()).Style(style.FontSize(12), style.TextColor(theme.TomatoD))
			return
		}

		for _, srv := range servers {
			srv := srv
			enabled := srv.IsEnabled()
			short, desc, pBg, pFg := s.mcpExposureMeta(srv.EffectiveExposure())
			rowHL := s.isSettingHighlighted("mcp-" + srv.Name)
			rowBorder := theme.Line
			if rowHL {
				rowBorder = s.consoleAccent().Primary
			}
			ui.Column().Key("cset-mcp-"+srv.Name).Style(
				style.Padding(11, 13), style.Radius(12), style.Gap(8),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(rowBorder),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(srv.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					if srv.Builtin {
						s.consolePill(s.tr("内置", "Built-in"), theme.OkBg, theme.OkFg)
					}
					s.consolePill(short+" · "+desc, pBg, pFg)
					ui.Spacer()
					if !srv.Builtin {
						s.consoleToggleSwitch("cset-mcp-en-"+srv.Name, srv.Name, enabled, func() {
							_ = s.mcpStore.SetEnabled(srv.Name, !enabled)
							s.recordSettingTouch("mcp-" + srv.Name)
							s.reloadAgentAsync(s.tr("已更新 MCP 状态：", "Updated MCP: ") + srv.Name)
						})
					}
				})
				ui.Text(srv.TransportSummary()).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
				if !srv.Builtin {
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
						curExp := srv.EffectiveExposure()
						for _, exp := range sysmgr.Exposures {
							exp := exp
							eShort, _, _, _ := s.mcpExposureMeta(exp)
							active := curExp == exp
							bg, fg, fw := theme.SurfaceLowest, theme.Ink2, style.Weight(500)
							if active {
								bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
							}
							ui.Row().Key("cset-mcp-exp-"+srv.Name+"-"+exp).Style(
								style.Height(26), style.Padding(0, 10), style.Radius(999), style.Align(style.Center),
								style.Background(bg), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(srv.Name + " " + eShort).Children(func() {
								ui.Text(eShort).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
							}).OnClick(func() {
								_ = s.mcpStore.SetExposure(srv.Name, exp)
								s.recordSettingTouch("mcp-" + srv.Name)
								s.reloadAgentAsync(fmt.Sprintf("%s → %s", srv.Name, eShort))
							})
						}
					})
				}
			})
		}
	})
}

// ==================== SETTINGS STICKY HEADER + TOP BODY (FILTER / RECENT) ====================

// consoleSettingsStickyHeader stays permanently pinned above the Settings
// ScrollView so Back button, Breadcrumb, and Cross-Category Filter never scroll
// out of reach on long pages.
func (s *Shell) consoleSettingsStickyHeader() {
	ve := viewsExt(s)
	ia := iaExt(s)
	accent := s.consoleAccent()

	ui.Column().Key("cset-sticky-wrap").Style(
		style.Width(style.Fill), style.Background(theme.SurfaceLowest), style.NoShrink(true),
	).Children(func() {
		ui.Row().Key("cset-head-bar").Style(
			style.MaxWidth(800), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
			style.Padding(14, 28, 12, 20), style.Align(style.Center), style.Gap(10),
		).Children(func() {
			if ia.returnView != "" && ia.returnView != cViewSettings {
				backLbl := s.tr("← 返回对话", "← Back to Chat")
				if ia.returnView == cViewOverview {
					backLbl = s.tr("← 返回概览", "← Back to Overview")
				}
				s.consoleQuietBtn("cset-back-btn", backLbl, func() {
					target := ia.returnView
					ia.returnView = ""
					ia.highlightSettingID = ""
					s.consoleSwitchView(target)
				})
			}

			// Breadcrumb path
			ui.Row().Key("cset-crumb").Style(style.Gap(5), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Text(s.tr("设置", "Settings")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				ui.Text("/").Style(style.FontSize(12), style.TextColor(theme.Ink3))
				ui.Text(s.settingsTabLabel(ve.settingsTab)).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
				if ia.lastBreadcrumbItem != "" && ia.highlightSettingID != "" {
					ui.Text("/").Style(style.FontSize(12), style.TextColor(theme.Ink3))
					ui.Text(ia.lastBreadcrumbItem).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(accent.Primary), style.SingleLine(true))
				}
			})

			// Compact aligned filter input (width 240px, never fights global ⌘K)
			ui.Row().Key("cset-filter-wrap").Style(
				style.Width(240), style.Height(34), style.Padding(0, 10), style.Radius(999), style.Gap(6),
				style.Align(style.Center), style.Background(theme.SurfaceContainer), style.NoShrink(true),
			).Children(func() {
				ui.Icon(iconSearch).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
				s.bindInput("console:set:query", &ia.settingsQuery, func(string) { s.invalidate() }).
					Placeholder(s.tr("筛选设置项（如 晚报/MCP/剪贴板）", "Filter settings…")).
					Key("cset-filter-in").Style(
						style.Grow(1), style.MinWidth(0), style.FontSize(12), style.TextColor(theme.Ink),
						style.Background(style.Transparent), style.BorderWidth(0),
					)
				if strings.TrimSpace(ia.settingsQuery) != "" {
					ui.Box().Key("cset-filter-clr").Style(style.Padding(1, 5), style.Radius(999), style.Cursor(style.CursorPointer)).
						Role(ui.RoleButton).Label(s.tr("清空筛选", "Clear")).Children(func() {
						ui.Text("×").Style(style.FontSize(13), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						ia.settingsQuery = ""
						s.setStr("console:set:query", &ia.settingsQuery, "")
						s.invalidate()
					})
				}
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
	})
}

func (s *Shell) consoleSettingsTopControls() {
	ia := iaExt(s)

	// If filtering, render live cross-category weighted results immediately
	if q := strings.TrimSpace(ia.settingsQuery); q != "" {
		hits := s.searchConsoleSettings(q)
		s.consoleFilledCard("cset-search-results", func() {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("跨分类匹配到 %d 项设置", "Matched %d settings across all categories"), len(hits))).
					Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Spacer()
				ui.Text(s.tr("按标题 > 同义词 > 分类排序", "Ranked by title & keyword")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
			if len(hits) == 0 {
				ui.Text(s.tr("未找到匹配项，试试搜「模型」「晚报」「飞书」「MCP」「录屏」「剪贴板」。", "No match. Try model, briefing, MCP, permissions, or clipboard.")).
					Style(style.FontSize(12), style.TextColor(theme.Ink3))
				return
			}
			for _, h := range hits {
				h := h
				ui.Row().Key("cset-hit-"+h.ID).Style(
					style.Padding(9, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Text(h.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							s.consolePill(h.TabLabel, theme.SurfaceContainer, theme.Ink2)
						})
						ui.Text(h.Subtitle).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					if h.GetBool != nil && h.SetBool != nil {
						cur := h.GetBool()
						s.consoleToggleSwitch("cset-hit-sw-"+h.ID, h.Title, cur, func() {
							h.SetBool(!cur)
						})
					}
					s.consoleQuietBtn("cset-hit-go-"+h.ID, s.tr("定位 →", "Locate →"), func() {
						s.NavigateToConsoleSetting(h.Tab, h.ID, ia.returnView)
					})
				})
			}
		})
		return
	}

	// Compact single-row 「最近修改与常用设置」 strip (keeps page light & lets below cards stay above fold)
	catalog := s.consoleSettingCatalog()
	byID := make(map[string]consoleSettingDef, len(catalog))
	for _, d := range catalog {
		byID[d.ID] = d
	}
	var recents []consoleSettingDef
	for _, id := range ia.recentSettingIDs {
		if d, ok := byID[id]; ok {
			recents = append(recents, d)
		}
		if len(recents) >= 3 {
			break
		}
	}
	if len(recents) > 0 {
		ui.Row().Key("cset-recent-strip").Style(
			style.Width(style.Fill), style.Padding(8, 12), style.Radius(12), style.Gap(8),
			style.Align(style.Center), style.Background(theme.SurfaceLow),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(5), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.Clock()).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
				ui.Text(s.tr("最近与常用", "Recent")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
			})
			ui.Row().Style(style.Gap(6), style.Grow(1), style.MinWidth(0), style.Wrap(true)).Children(func() {
				for _, r := range recents {
					r := r
					ui.Row().Key("cset-rec-"+r.ID).Style(
						style.Height(26), style.Padding(0, 9), style.Radius(999), style.Gap(4), style.Align(style.Center),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("快速定位：", "Jump to: ") + r.Title).Children(func() {
						ui.Text(r.Title).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
					}).OnClick(func() {
						s.NavigateToConsoleSetting(r.Tab, r.ID, ia.returnView)
					})
				}
			})
		})
	}
}

// ==================== CHAT-TO-SETTING NATURAL LANGUAGE ROUTER ====================

// tryHandleConsoleSettingNL detects explicit natural-language setting requests
// in Console IM Chat. It strictly requires BOTH a configuration action verb
// AND a setting entity so ordinary work requests (like "帮我草拟给客户的阶段验收确认邮件")
// are NEVER hijacked.
func (s *Shell) tryHandleConsoleSettingNL(raw string) bool {
	txt := strings.TrimSpace(raw)
	if txt == "" {
		return false
	}
	lower := strings.ToLower(txt)

	// Guard: explicit work/writing verbs always stay normal LLM chat tasks.
	workVerbs := []string{"草拟", "起草", "写一封", "写一段", "写个", "润色", "翻译", "总结", "分析", "draft ", "write "}
	for _, wv := range workVerbs {
		if strings.Contains(lower, wv) {
			return false
		}
	}

	actionVerbs := []string{
		"改", "换", "切", "调", "设", "关", "停", "开", "启", "恢复", "查看", "检查", "管理", "查", "怎么",
		"switch", "change", "set", "turn off", "turn on", "disable", "enable", "pause", "resume", "stop", "don't", "do not", "check", "open",
	}
	hasAction := false
	for _, av := range actionVerbs {
		if strings.Contains(lower, av) {
			hasAction = true
			break
		}
	}
	if !hasAction {
		return false
	}

	var card *inlineSettingCard
	var reply string

	// 1. Model & Thinking Depth
	// Strictly require explicit model/thinking keywords and ASCII word boundaries
	// so ordinary work prompts containing "project"/"problem"/"prompt"/"progress"/
	// "profile"/"approve" are NEVER hijacked.
	hasProWord := containsASCIIWord(lower, "pro")
	hasFlashWord := containsASCIIWord(lower, "flash")
	hasModelEntity := containsAnyStr(lower, "模型", "deepseek", "v4", "思考深度", "思考模式", "思考等级", "推理深度") ||
		containsASCIIWord(lower, "model") ||
		containsASCIIWord(lower, "thinking") ||
		hasFlashWord ||
		(hasProWord && containsAnyStr(lower, "切换", "换成", "切到", "换到", "换为", "改为", "改成", "switch", "change to"))
	hasThinkEntity := containsAnyStr(lower, "思考", "thinking") &&
		(containsAnyStr(lower, "深度", "模式", "等级", "关", "开", "调", "改", "设", "极深", "中等", "思考高", "思考低", "思考中") ||
			containsASCIIWord(lower, "off") || containsASCIIWord(lower, "low") ||
			containsASCIIWord(lower, "medium") || containsASCIIWord(lower, "high") || containsASCIIWord(lower, "max"))
	if hasModelEntity || hasThinkEntity {
		prev := s.settings.get()
		newModel := prev.Model
		if newModel == "" {
			newModel = Models[0]
		}
		if hasProWord {
			newModel = "deepseek-v4-pro"
		} else if hasFlashWord {
			newModel = "deepseek-v4-flash"
		}
		newThink := prev.Thinking
		switch {
		case containsAnyStr(lower, "关闭思考", "关掉思考", "思考关", "thinking off"):
			newThink = "off"
		case containsAnyStr(lower, "思考极深", "极深") || containsASCIIWord(lower, "max"):
			newThink = "max"
		case containsAnyStr(lower, "思考中", "改中", "调中", "深度中", "中等") || containsASCIIWord(lower, "medium"):
			newThink = "medium"
		case containsAnyStr(lower, "思考高", "调高", "深度高", "改高") || containsASCIIWord(lower, "high"):
			newThink = "high"
		case containsAnyStr(lower, "思考低", "调低", "深度低", "改低") || containsASCIIWord(lower, "low"):
			newThink = "low"
		}
		clamped := wbClampThinkingForModel(newModel, newThink)
		changed := newModel != prev.Model || clamped != wbClampThinkingForModel(prev.Model, prev.Thinking)
		if changed {
			s.applyDefaultModelThinking(newModel, clamped)
		}
		card = &inlineSettingCard{
			Kind:       "model",
			Title:      s.tr("默认模型与思考深度", "Default Model & Thinking Depth"),
			Summary:    s.modelCapsuleLabel(newModel, clamped),
			TargetTab:  "models",
			TargetID:   "default-model",
			TargetPath: s.tr("设置 › 模型与智能", "Settings › Models & AI"),
		}
		if changed {
			card.Applied = s.tr("已更新为 ", "Updated to ") + s.modelCapsuleLabel(newModel, clamped)
			card.UndoLabel = s.tr("撤销", "Undo")
			prevM, prevT := prev.Model, prev.Thinking
			card.UndoFn = func() {
				s.applyDefaultModelThinking(prevM, prevT)
			}
			reply = s.tr("已按你的要求切换默认模型与思考深度，并同步至首页轻卡：", "Switched your default model and thinking depth:")
		} else {
			reply = s.tr("已调出默认模型与思考深度卡片，你可以直接点选切换：", "Here is your quick model & thinking depth control:")
		}
	}

	// 2. Evening Review / Morning Brief / Hotkeys
	if card == nil && containsAnyStr(lower, "晚间回顾", "晚报", "晨间简报", "晨报", "morning brief", "evening review", "快捷键", "热键", "hotkey", "shortcut") {
		prev := s.settings.get()
		isOff := containsAnyStr(lower, "关", "停", "别推", "不要推", "取消", "disable", "turn off", "don't", "do not") || containsASCIIWord(lower, "off")
		isOn := containsAnyStr(lower, "恢复", "开启", "打开", "启用", "enable", "turn on") || (containsAnyStr(lower, "开", "启") && !isOff)
		if containsAnyStr(lower, "晨间", "晨报", "morning brief") {
			card = &inlineSettingCard{
				Kind:       "brief",
				Title:      s.tr("晨间简报（每日 09:00）", "Morning Briefing (09:00)"),
				Summary:    s.tr("每天早上自动整理今日日程、高优待办与重点提醒", "Daily morning focus summary at 09:00"),
				TargetTab:  "shortcuts",
				TargetID:   "morning-brief",
				TargetPath: s.tr("设置 › 快捷键与简报", "Settings › Shortcuts & Briefings"),
			}
			if isOff || isOn {
				want := isOn && !isOff
				prevVal := prev.TodayBrief
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.TodayBrief = want })
				}
				s.recordSettingTouch("morning-brief")
				if want {
					card.Applied = s.tr("已开启晨间简报（每日 09:00）", "Morning Briefing enabled")
				} else {
					card.Applied = s.tr("已关闭晨间简报（每日 09:00 不再推送）", "Morning Briefing disabled")
				}
				card.UndoLabel = s.tr("撤销", "Undo")
				card.UndoFn = func() {
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.TodayBrief = prevVal })
					}
					s.invalidate()
				}
				reply = s.tr("已为你处理晨间简报设置：", "Updated your morning briefing setting:")
			} else {
				reply = s.tr("你可以在下方直接切换晨间简报开关：", "Adjust morning briefing below:")
			}
		} else if containsAnyStr(lower, "晚间", "晚报", "evening review") {
			card = &inlineSettingCard{
				Kind:       "brief",
				Title:      s.tr("晚间回顾与快捷键", "Evening Review & Hotkeys"),
				Summary:    s.tr("轻浮窗快捷键：⌥ Space · 侧边面板：⌥⇧ Space", "Lite hotkey: ⌥ Space · Panel: ⌥⇧ Space"),
				TargetTab:  "shortcuts",
				TargetID:   "evening-review",
				TargetPath: s.tr("设置 › 快捷键与简报", "Settings › Shortcuts & Briefings"),
			}
			if isOff || isOn {
				want := isOn && !isOff
				prevVal := prev.TodayReview
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.TodayReview = want })
				}
				s.recordSettingTouch("evening-review")
				if want {
					card.Applied = s.tr("已开启晚间回顾（18:00 后）", "Evening Review enabled")
				} else {
					card.Applied = s.tr("已关闭晚间回顾（18:00 后不再推送）", "Evening Review disabled")
				}
				card.UndoLabel = s.tr("撤销", "Undo")
				card.UndoFn = func() {
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.TodayReview = prevVal })
					}
					s.invalidate()
				}
				reply = s.tr("已为你处理晚间回顾设置，并附上全局快捷键速查：", "Updated your evening review setting and attached hotkeys:")
			} else {
				reply = s.tr("你可以在下方直接切换晚间回顾开关，或查看全局快捷键：", "Adjust evening review or check global hotkeys below:")
			}
		} else {
			card = &inlineSettingCard{
				Kind:       "brief",
				Title:      s.tr("全局快捷键与定时简报", "Global Hotkeys & Briefings"),
				Summary:    s.tr("轻浮窗：⌥ Space · 侧边对话卡：⌥⇧ Space · 全局检索：⌘ K · 设置：⌘ ,", "Lite: ⌥ Space · Panel: ⌥⇧ Space · Search: ⌘ K · Settings: ⌘ ,"),
				TargetTab:  "shortcuts",
				TargetID:   "global-hotkeys",
				TargetPath: s.tr("设置 › 快捷键与简报", "Settings › Shortcuts & Briefings"),
			}
			reply = s.tr("全局快捷键与简报开关已为你整理在下方：", "Here are your global hotkeys and briefing toggles:")
		}
	}

	// 3. Clipboard History Recording
	if card == nil && containsAnyStr(lower, "剪贴板", "剪切板", "clipboard") {
		prev := s.settings.get()
		isPause := containsAnyStr(lower, "暂停", "关", "停", "别记", "不要记", "pause", "disable", "stop", "turn off", "don't", "do not") || containsASCIIWord(lower, "off")
		isResume := containsAnyStr(lower, "恢复", "开启", "打开", "启用", "重新记录", "resume", "enable", "turn on", "switch on") || (containsAnyStr(lower, "开", "启") && !isPause)
		card = &inlineSettingCard{
			Kind:       "clipboard",
			Title:      s.tr("记录剪贴板历史", "Record Clipboard History"),
			Summary:    s.tr("关闭即暂停记录本机复制内容，密码管理器始终自动排除", "Turn off to pause local clipboard recording"),
			TargetTab:  "privacy",
			TargetID:   "clip-record",
			TargetPath: s.tr("设置 › 权限与隐私", "Settings › Permissions & Privacy"),
		}
		if isPause || isResume {
			wantPaused := isPause && !isResume
			if isPause && containsAnyStr(lower, "别", "不要", "don't", "do not", "stop", "pause", "turn off", "disable") {
				wantPaused = true
			}
			prevPaused := prev.ClipPaused
			if s.settings != nil {
				s.settings.update(func(x *Settings) {
					x.ClipPaused = wantPaused
					x.ClipResume = time.Time{}
				})
			}
			s.recordSettingTouch("clip-record")
			if wantPaused {
				card.Applied = s.tr("已暂停记录剪贴板历史", "Clipboard recording paused")
			} else {
				card.Applied = s.tr("已恢复记录剪贴板历史", "Clipboard recording resumed")
			}
			card.UndoLabel = s.tr("撤销", "Undo")
			card.UndoFn = func() {
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.ClipPaused = prevPaused })
				}
				s.invalidate()
			}
			reply = s.tr("已为你更新剪贴板隐私状态，并同步至首页守护卡片：", "Updated your clipboard privacy status:")
		} else {
			reply = s.tr("你可以直接在下方开关「记录剪贴板历史」：", "Toggle clipboard history recording below:")
		}
	}

	// 3b. Auto-Approve Local Actions (本地操作免审批)
	if card == nil && containsAnyStr(lower, "免审批", "本地操作免审批", "自动批准", "自动放行", "本地审批", "auto-approve", "auto approve") {
		prev := s.settings.get()
		prevVal := prev.EffectiveAutoApproveLocal()
		isOff := containsAnyStr(lower, "关", "停", "取消", "逐条确认", "每次确认", "disable", "turn off", "don't", "do not") || containsASCIIWord(lower, "off")
		isOn := containsAnyStr(lower, "开", "启", "恢复", "enable", "turn on") && !isOff
		card = &inlineSettingCard{
			Kind:       "auto-approve",
			Title:      s.tr("本地操作免审批模式", "Auto-Approve Local Actions"),
			Summary:    s.tr("日常读文件与常规本地命令自动放行；跨人 A2A、对外发送与高危操作仍需确认", "Routine local reads/commands run silently; A2A, outbound & destructive ops still confirm"),
			TargetTab:  "privacy",
			TargetID:   "auto-approve-local",
			TargetPath: s.tr("设置 › 权限与隐私", "Settings › Permissions & Privacy"),
		}
		if isOff || isOn {
			want := isOn && !isOff
			if s.settings != nil {
				s.settings.update(func(x *Settings) {
					v := want
					x.AutoApproveLocal = &v
				})
			}
			s.recordSettingTouch("auto-approve-local")
			if want {
				card.Applied = s.tr("已开启本地操作免审批模式", "Auto-approve local actions enabled")
			} else {
				card.Applied = s.tr("已关闭本地操作免审批（改为逐条确认）", "Auto-approve local actions disabled (ask each time)")
			}
			card.UndoLabel = s.tr("撤销", "Undo")
			card.UndoFn = func() {
				if s.settings != nil {
					s.settings.update(func(x *Settings) {
						v := prevVal
						x.AutoApproveLocal = &v
					})
				}
				s.invalidate()
			}
			reply = s.tr("已为你更新本地操作免审批策略：", "Updated your local auto-approve setting:")
		} else {
			reply = s.tr("你可以在下方直接切换「本地操作免审批模式」：", "Toggle local auto-approve below:")
		}
	}

	// 4. Assistant Display Name — strictly require explicit assistant/agent naming intent
	// so code/file rename requests ("帮我改一下这个变量的名字") are NEVER hijacked.
	hasExplicitAgentName := containsAnyStr(lower, "助理名", "助理的名", "助理改名", "对外名", "对外称呼", "agent name", "assistant name") ||
		(containsAnyStr(lower, "名字", "改名", "昵称", "称呼", "rename") &&
			containsAnyStr(lower, "助理", "助手", "你的名字", "给你改名", "把你改名", "你叫", "agent", "assistant"))
	if card == nil && hasExplicitAgentName {
		prevName := s.settings.get().EffectiveAgentName()
		newName := extractRenamedAssistant(txt)
		card = &inlineSettingCard{
			Kind:       "identity",
			Title:      s.tr("对外助理名称", "Assistant Display Name"),
			Summary:    s.tr("局域网协作与对外沟通时展示的助理名称", "Display name shown to peers in LAN A2A"),
			TargetTab:  "team",
			TargetID:   "a2a-name",
			TargetPath: s.tr("设置 › 团队与成员", "Settings › Team & A2A"),
		}
		if newName != "" && newName != prevName {
			if s.settings != nil {
				s.settings.update(func(x *Settings) { x.AgentName = newName })
			}
			s.syncA2AIdentity()
			ve := viewsExt(s)
			ve.agentNameDraft = newName
			s.setStr("console:set:agentname", &ve.agentNameDraft, newName)
			s.recordSettingTouch("a2a-name")
			card.Applied = fmt.Sprintf(s.tr("对外助理名称已更新为「%s」", "Renamed assistant to %q"), newName)
			card.UndoLabel = s.tr("撤销", "Undo")
			card.UndoFn = func() {
				if s.settings != nil {
					s.settings.update(func(x *Settings) { x.AgentName = prevName })
				}
				s.syncA2AIdentity()
				ve := viewsExt(s)
				ve.agentNameDraft = prevName
				s.setStr("console:set:agentname", &ve.agentNameDraft, prevName)
				s.invalidate()
			}
			reply = s.tr("已为你更新对外助理名称并同步至协作卡片：", "Updated your assistant display name:")
		} else {
			reply = s.tr("你可以直接前往「团队与成员」修改对外助理名称：", "Manage your assistant display name below:")
		}
	}

	// 5. macOS System Permissions
	if card == nil && containsAnyStr(lower, "录屏", "屏幕录制", "系统权限", "辅助功能", "磁盘权限", "permission") {
		items := s.permissionItems()
		missing := 0
		for _, it := range items {
			if !it.granted {
				missing++
			}
		}
		sum := s.tr("4 项 macOS 系统权限全部已授权", "All 4 macOS permissions granted")
		if missing > 0 {
			sum = fmt.Sprintf(s.tr("当前有 %d 项系统权限待授权，点击下方直达权限面板", "%d macOS permissions need attention"), missing)
		}
		card = &inlineSettingCard{
			Kind:       "permissions",
			Title:      s.tr("macOS 系统权限状态", "macOS System Permissions"),
			Summary:    sum,
			TargetTab:  "privacy",
			TargetID:   "perm-screen",
			TargetPath: s.tr("设置 › 权限与隐私", "Settings › Permissions & Privacy"),
		}
		reply = s.tr("已为你核查当前 macOS 系统权限状态：", "Checked your macOS system permissions:")
	}

	// 6. MCP / Connectors
	if card == nil && containsAnyStr(lower, "mcp", "飞书连接器", "连接器", "飞书权限", "读写权限") {
		card = &inlineSettingCard{
			Kind:       "mcp",
			Title:      s.tr("连接器与外部 MCP 工具", "Connectors & External MCP"),
			Summary:    s.tr("统一管理飞书/GitHub 读写权限与 MCP 暴露策略（Direct / Code / Defer / Hide）", "Manage connector permissions and MCP exposure modes"),
			TargetTab:  "connectors",
			TargetID:   "mcp-list",
			TargetPath: s.tr("设置 › 连接器", "Settings › Connectors"),
		}
		if strings.Contains(lower, "飞书") {
			card.TargetID = "conn-feishu"
		}
		reply = s.tr("已为你定位到连接器与外部 MCP 工具配置：", "Here is your quick jump to Connectors & MCP:")
	}

	if card == nil {
		return false
	}

	// Append user bubble + AI bubble with inline interactive setting card
	s.addMsg(&message{
		role: roleUser,
		text: txt,
		done: true,
	})
	s.addMsg(&message{
		role:        roleAgent,
		text:        reply,
		done:        true,
		settingCard: card,
	})
	s.invalidate()
	return true
}

func containsAnyStr(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// containsASCIIWord matches an ASCII token on ASCII word boundaries so "pro"
// matches "switch to pro" or "把模型换pro" or "deepseek-v4-pro", while NEVER
// matching inside "project", "problem", "prompt", "progress", "profile", or "approve".
func containsASCIIWord(s, word string) bool {
	if word == "" {
		return false
	}
	off := 0
	for {
		idx := strings.Index(s[off:], word)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(word)
		leftOK := start == 0 || !isASCIIWordByte(s[start-1])
		rightOK := end == len(s) || !isASCIIWordByte(s[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
	}
}

func extractRenamedAssistant(raw string) string {
	markers := []string{"改成", "改为", "叫作", "叫做", "设为", "rename to ", "name to "}
	for _, mk := range markers {
		idx := strings.Index(strings.ToLower(raw), mk)
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(raw[idx+len(mk):])
		rest = strings.Trim(rest, "「」『』\"'“”。.！! ")
		if rest != "" {
			// Stop at punctuation if user wrote a follow-up clause
			if cut := strings.IndexAny(rest, "，,。！？!?\n"); cut > 0 {
				rest = strings.TrimSpace(rest[:cut])
			}
			if len([]rune(rest)) >= 1 && len([]rune(rest)) <= 24 {
				return rest
			}
		}
	}
	return ""
}

// consoleInlineSettingCard renders the interactive micro-setting card inside an
// AI chat bubble, with live inline controls, 1-click Undo, and canonical portal.
func (s *Shell) consoleInlineSettingCard(m *message) {
	sc := m.settingCard
	if sc == nil {
		return
	}
	accent := s.consoleAccent()
	ui.Column().Key(fmt.Sprintf("c-iset-%d", m.id)).Style(
		style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(9),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(sc.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
			s.consolePill(s.tr("快捷设置", "Quick Setting"), accent.Container, accent.OnContainer)
		})

		if sc.Applied != "" && !sc.Undone {
			ui.Row().Key(fmt.Sprintf("c-iset-app-%d", m.id)).Style(
				style.Padding(7, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.OkBg),
			).Children(func() {
				ui.Text("✓ "+sc.Applied).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.OkFg), style.Grow(1))
				if sc.UndoFn != nil {
					s.consoleQuietBtn(fmt.Sprintf("c-iset-undo-%d", m.id), sc.UndoLabel, func() {
						sc.UndoFn()
						sc.Undone = true
						s.consoleToast(s.tr("已撤销刚才的设置修改", "Setting change undone"))
						s.invalidate()
					})
				}
			})
		} else if sc.Undone {
			ui.Text(s.tr("已撤销修改，恢复为原设置。", "Reverted to previous setting.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		}

		// Live interactive micro-controls per kind
		switch sc.Kind {
		case "model":
			st := s.settings.get()
			curM := st.Model
			if curM == "" {
				curM = Models[0]
			}
			curT := wbClampThinkingForModel(curM, st.Thinking)
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, mdl := range Models {
					mdl := mdl
					active := curM == mdl
					bg, fg := theme.SurfaceLow, theme.Ink2
					if active {
						bg, fg = theme.SecContainer, theme.OnSecContainer
					}
					ui.Row().Key(fmt.Sprintf("c-iset-m-%d-%s", m.id, mdl)).Style(
						style.Height(26), style.Padding(0, 10), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(mdl).Children(func() {
						ui.Text(mdl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg))
					}).OnClick(func() {
						s.applyDefaultModelThinking(mdl, curT)
					})
				}
			})
		case "brief":
			st := s.settings.get()
			if sc.TargetID == "morning-brief" || sc.TargetID == "global-hotkeys" {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(s.tr("晨间简报（每日 09:00）", "Morning Briefing (09:00)")).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1))
					s.consoleToggleSwitch(fmt.Sprintf("c-iset-mb-%d", m.id), s.tr("晨间简报", "Morning Briefing"), st.TodayBrief, func() {
						s.settings.update(func(x *Settings) { x.TodayBrief = !x.TodayBrief })
						s.recordSettingTouch("morning-brief")
						s.invalidate()
					})
				})
			}
			if sc.TargetID != "morning-brief" {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(s.tr("晚间回顾（18:00 后）", "Evening Review (18:00)")).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1))
					s.consoleToggleSwitch(fmt.Sprintf("c-iset-ev-%d", m.id), s.tr("晚间回顾", "Evening Review"), st.TodayReview, func() {
						s.settings.update(func(x *Settings) { x.TodayReview = !x.TodayReview })
						s.recordSettingTouch("evening-review")
						s.invalidate()
					})
				})
			}
			ui.Text(sc.Summary).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		case "auto-approve":
			autoOn := s.settings == nil || s.settings.get().EffectiveAutoApproveLocal()
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(s.tr("本地操作免审批模式", "Auto-Approve Local Actions")).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1))
				s.consoleToggleSwitch(fmt.Sprintf("c-iset-aa-%d", m.id), s.tr("本地操作免审批模式", "Auto-Approve Local Actions"), autoOn, func() {
					next := !autoOn
					if s.settings != nil {
						s.settings.update(func(x *Settings) { x.AutoApproveLocal = &next })
					}
					s.recordSettingTouch("auto-approve-local")
					s.invalidate()
				})
			})
			if sc.Summary != "" {
				ui.Text(sc.Summary).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			}
		case "clipboard":
			rec := s.settings == nil || !s.settings.get().ClipPaused
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(s.tr("记录剪贴板历史", "Record Clipboard History")).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1))
				s.consoleToggleSwitch(fmt.Sprintf("c-iset-cl-%d", m.id), s.tr("记录剪贴板历史", "Record Clipboard History"), rec, func() {
					s.settings.update(func(x *Settings) {
						x.ClipPaused = !x.ClipPaused
						x.ClipResume = time.Time{}
					})
					s.recordSettingTouch("clip-record")
					s.invalidate()
				})
			})
		default:
			if sc.Summary != "" {
				ui.Text(sc.Summary).Style(style.FontSize(12), style.TextColor(theme.Ink2))
			}
		}

		// Canonical Path Footer + Portal Link
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(s.tr("归属：", "Location: ")+sc.TargetPath).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true))
			ui.Row().Key(fmt.Sprintf("c-iset-go-%d", m.id)).Style(
				style.Padding(3, 8), style.Radius(999), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("前往定位 →", "Locate in Settings →")).Children(func() {
				ui.Text(s.tr("前往定位 →", "Locate →")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
			}).OnClick(func() {
				s.NavigateToConsoleSetting(sc.TargetTab, sc.TargetID, cViewChat)
			})
		})
	})
}

// Keep unused import check satisfied cleanly.
var _ = slices.Contains[[]string, string]
