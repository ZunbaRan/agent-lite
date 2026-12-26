package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/macos"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// ---------- Material Design 3 Expressive Spotlight "探索" Hub (explore.go) ----------
//
// Centered floating Spotlight-style Explore window (pure M3 Expressive solid
// tonal Paper surfaces — zero glassmorphism / zero translucent blur):
//   - Empty state: Pinned-on-ball strip, 4 scenario-grouped App Launcher grids
//     (every built-in & custom L2 App with 1-click 📌 Pin to floating ball),
//     and curated "Try it" starter playbooks.
//   - Query state: Top "Agent Lite 探索问答" AI synthesis card (with numbered
//     local references, fast LLM answer on Enter, follow-up chips, and 1-click
//     jump into Chat) + instant local search across Apps, FTS5 Chat History,
//     Notes/Todos/Calendar/Reminders/Snippets, Projects/Wiki/Artifacts, Inbox,
//     and async macOS Spotlight (`mdfind`) local files.

const (
	exploreW   = 700
	exploreH   = 590
	explorePad = 20
)

type exploreFileHit struct {
	Name string
	Path string
	Dir  string
}

type exploreActionItem struct {
	recallGroup string // only for live desktop cards

	key      string
	category string // "app" | "playbook" | "chat" | "personal" | "project" | "inbox" | "file"
	title    string
	sub      string
	badge    string
	seed     string
	icon     *ui.SVG
	appID    string // non-empty for pinnable apps
	filePath string // non-empty for local files ("让助理读" action)
	getBool  func() bool
	setBool  func(bool)
	run       func()
	floatRun  func() // optional secondary action: open as standalone floating card
	besideRun func() // optional Cmd+Enter action: open beside in Side Task / right split
}

type exploreState struct {
	cardOrder map[string]int // stable fragment instances for this visit

	win   *mygo.Window
	open  bool
	run   uint64
	query string
	tab   int // 0: All | 1: Apps | 2: Chats | 3: Personal | 4: Projects/Wiki | 5: Files | 6: Inbox | 7: Settings | 8: Cards
	sel   int
	focus bool

	// Async macOS mdfind local file search (debounced, never blocks UI).
	fileGen     uint64
	fileQuery   string
	fileHits    []exploreFileHit
	fileLoading bool
	fileTimer   *time.Timer
	fileCancel  context.CancelFunc
	fileSearch  func(ctx context.Context, query string) []exploreFileHit // optional test override

	// Embedded Agent Lite "探索问答" fast synthesis card.
	aiGen       uint64
	aiQuery     string
	aiLoading   bool
	aiAnswer    string
	aiFollowUps []string
	aiErr       string
	aiCancel    context.CancelFunc
}

type exploreAppEntry struct {
	ID       string
	Title    string
	Sub      string
	Seed     string
	Group    string // "daily" | "ai" | "knowledge" | "system"
	Keywords string // Chinese/English intent synonyms for fuzzy lookup
}

type explorePlaybook struct {
	Title  string
	Prompt string
	Tag    string
	Seed   string
}

func (s *Shell) exploreOpen() bool {
	if s.panel == nil {
		return s.explore.open
	}
	return s.explore.win != nil && s.explore.win.IsVisible()
}

func (s *Shell) toggleExplore() {
	if s.exploreOpen() {
		s.hideExplore()
		return
	}
	s.openExplore()
}

func (s *Shell) openExplore() { s.openExploreTab(0) }

func (s *Shell) openExploreTab(tab int) {
	s.cancelExploreAsync()
	s.explore.cardOrder = make(map[string]int, len(s.frags.open))
	for _, f := range s.frags.open {
		s.explore.cardOrder[f.inst] = f.z + 1
	}
	s.hidePetals()
	s.explore.open = true
	s.explore.run++
	s.explore.sel = 0
	s.explore.tab = tab
	s.explore.focus = true
	s.explore.query = ""
	s.explore.aiAnswer = ""
	s.explore.aiErr = ""
	s.explore.aiQuery = ""
	s.setStr("explore:q", &s.explore.query, "")

	if s.panel == nil {
		s.invalidate()
		return
	}
	if s.explore.win == nil {
		s.explore.win = mygo.NewWindow(mygo.WindowOptions{
			Title:         s.tr("探索 · Agent Lite", "Explore · Agent Lite"),
			Panel:         true,
			Hidden:        true,
			Frameless:     true,
			Transparent:   true,
			DisableShadow: true,
			DisableResize: true,
			Width:         exploreW + 2*explorePad,
			Height:        exploreH + 2*explorePad,
			Content:       ui.View(s.exploreView),
		})
		s.explore.win.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting {
				return
			}
			e.PreventDefault()
			s.hideExplore()
		})
	}
	// Center horizontally on the active display, slightly above vertical center (Spotlight geometry).
	work := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
	w := min(exploreW, max(540, work.Width-48))
	h := min(exploreH, max(440, work.Height-80))
	x := work.X + (work.Width-w)/2 - explorePad
	y := work.Y + max(28, (work.Height-h)*38/100) - explorePad
	s.explore.win.SetBounds(rect{X: x, Y: y, Width: w + 2*explorePad, Height: h + 2*explorePad})
	s.explore.win.Show()
	macos.SetFloatLayer(s.explore.win.NativeHandle())
	s.usage.log("explore_open", nil)
	s.invalidate()
}

func (s *Shell) hideExplore() {
	if !s.explore.open && (s.explore.win == nil || !s.explore.win.IsVisible()) {
		return
	}
	s.explore.open = false
	s.explore.cardOrder = nil
	s.explore.focus = false
	s.cancelExploreAsync()
	if s.explore.win != nil {
		s.explore.win.Hide()
	}
	s.invalidate()
}

func (s *Shell) cancelExploreAsync() {
	s.explore.aiGen++
	s.explore.fileGen++
	if s.explore.fileTimer != nil {
		s.explore.fileTimer.Stop()
		s.explore.fileTimer = nil
	}
	if s.explore.fileCancel != nil {
		s.explore.fileCancel()
		s.explore.fileCancel = nil
	}
	if s.explore.aiCancel != nil {
		s.explore.aiCancel()
		s.explore.aiCancel = nil
	}
	s.explore.fileLoading = false
	s.explore.aiLoading = false
}

func (s *Shell) switchExploreTab(tab int) {
	prev := s.explore.tab
	s.explore.tab, s.explore.sel = tab, 0
	if tab == exploreCards {
		s.cancelExploreAsync()
	} else if prev == exploreCards {
		s.setExploreQuery(s.explore.query)
		return
	}
	s.invalidate()
}

func (s *Shell) setExploreQuery(q string) {
	s.setStr("explore:q", &s.explore.query, q)
	s.explore.sel = 0
	trimmed := strings.TrimSpace(q)
	if trimmed != s.explore.aiQuery {
		if s.explore.aiCancel != nil {
			s.explore.aiCancel()
			s.explore.aiCancel = nil
		}
		s.explore.aiLoading = false
		s.explore.aiAnswer = ""
		s.explore.aiFollowUps = nil
		s.explore.aiErr = ""
	}
	if trimmed == "" || s.explore.tab == exploreCards {
		if s.explore.fileTimer != nil {
			s.explore.fileTimer.Stop()
		}
		if s.explore.fileCancel != nil {
			s.explore.fileCancel()
		}
		s.explore.fileQuery = ""
		s.explore.fileHits = nil
		s.explore.fileLoading = false
		s.invalidate()
		return
	}
	s.scheduleExploreFileSearch(trimmed)
	s.invalidate()
}

func (s *Shell) scheduleExploreFileSearch(q string) {
	if len([]rune(q)) < 2 {
		s.explore.fileHits = nil
		s.explore.fileLoading = false
		return
	}
	if s.explore.fileTimer != nil {
		s.explore.fileTimer.Stop()
	}
	if s.explore.fileCancel != nil {
		s.explore.fileCancel()
		s.explore.fileCancel = nil
	}
	s.explore.fileGen++
	gen := s.explore.fileGen
	s.explore.fileQuery = q
	s.explore.fileLoading = true

	runSearch := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		s.onMain(func() {
			if s.explore.fileGen != gen {
				cancel()
				return
			}
			s.explore.fileCancel = cancel
		})
		var hits []exploreFileHit
		if s.explore.fileSearch != nil {
			hits = s.explore.fileSearch(ctx, q)
		} else {
			hits = searchLocalMacFiles(ctx, q, 8)
		}
		cancel()
		s.onMain(func() {
			if s.explore.fileGen != gen {
				return
			}
			s.explore.fileHits = hits
			s.explore.fileLoading = false
			s.invalidate()
		})
	}

	if s.panel == nil {
		go runSearch()
		return
	}
	s.explore.fileTimer = time.AfterFunc(220*time.Millisecond, runSearch)
}

// searchLocalMacFiles queries macOS Spotlight's pre-built metadata index via
// `mdfind -name` (sub-50ms, zero disk crawl) for matching user files.
func searchLocalMacFiles(ctx context.Context, query string, limit int) []exploreFileHit {
	if runtime.GOOS != "darwin" {
		return nil
	}
	q := strings.TrimSpace(query)
	if q == "" || limit <= 0 {
		return nil
	}
	home, _ := os.UserHomeDir()
	args := []string{}
	if home != "" {
		args = append(args, "-onlyin", home)
	}
	args = append(args, "-name", q)
	out, err := exec.CommandContext(ctx, "mdfind", args...).Output()
	if err != nil {
		return nil
	}
	var hits []exploreFileHit
	seen := map[string]bool{}
	for _, raw := range strings.Split(string(out), "\n") {
		p := strings.TrimSpace(raw)
		if p == "" || seen[p] {
			continue
		}
		// Skip noisy caches, build dirs, and hidden internals.
		if strings.Contains(p, "/Library/Caches/") || strings.Contains(p, "/.git/") ||
			strings.Contains(p, "/node_modules/") || strings.Contains(p, "/.Trash/") ||
			strings.Contains(p, "/.agent_lite/") || strings.Contains(p, "/Application Support/") {
			continue
		}
		seen[p] = true
		dir := filepath.Dir(p)
		if home != "" && strings.HasPrefix(dir, home) {
			dir = "~" + strings.TrimPrefix(dir, home)
		}
		hits = append(hits, exploreFileHit{
			Name: filepath.Base(p),
			Path: p,
			Dir:  dir,
		})
		if len(hits) >= limit {
			break
		}
	}
	return hits
}

// exploreAppCatalog returns all built-in + custom L2 apps grouped for the
// Material Design 3 Expressive Explore desktop.
func (s *Shell) exploreAppCatalog() []exploreAppEntry {
	disabled := map[string]bool{}
	if s.settings != nil {
		for _, id := range s.settings.get().DisabledApps {
			disabled[id] = true
		}
	}
	entries := []exploreAppEntry{
		// Group 1: 日常效率
		{ID: "today", Title: s.tr("今日简报", "Today"), Sub: s.tr("今日到期、提醒与聚焦概览", "Daily focus & due items"), Seed: theme.SeedIris, Group: "daily", Keywords: "today brief 日报 简报 今日 安排"},
		{ID: "todo", Title: s.tr("待办清单", "Todos"), Sub: s.tr("任务清单、截止日期与勾选", "Tasks & deadlines"), Seed: theme.SeedTerracotta, Group: "daily", Keywords: "todo task 待办 任务 清单 事项"},
		{ID: "calendar", Title: s.tr("日程与甘特图", "Calendar & Gantt"), Sub: s.tr("日程排期与跨项目甘特时间线", "Schedule & cross-project Gantt"), Seed: theme.SeedIris, Group: "daily", Keywords: "calendar gantt schedule 日历 日程 甘特图 排期 时间线"},
		{ID: "reminder", Title: s.tr("定时提醒", "Reminders"), Sub: s.tr("到点弹窗与系统通知提醒", "Scheduled alerts & nudges"), Seed: theme.SeedOchre, Group: "daily", Keywords: "reminder alert alarm 提醒 闹钟 到点"},
		{ID: "timer", Title: s.tr("专注计时", "Focus Timer"), Sub: s.tr("番茄钟倒计时与休息节奏", "Pomodoro & focus timer"), Seed: theme.SeedTerracotta, Group: "daily", Keywords: "timer focus pomodoro 计时 番茄 倒计时 专注"},
		{ID: "note", Title: s.tr("随手笔记", "Notes"), Sub: s.tr("速记、草稿与全文检索", "Quick notes & search"), Seed: theme.SeedMoss, Group: "daily", Keywords: "note memo 笔记 备忘 速记 记录"},
		{ID: "clip", Title: s.tr("剪贴板历史", "Clipboard"), Sub: s.tr("本机复制记录与一键回填", "Local clipboard history"), Seed: theme.SeedRose, Group: "daily", Keywords: "clipboard clip copy 剪贴板 复制 粘贴"},
		{ID: "snippet", Title: s.tr("常用片段", "Snippets"), Sub: s.tr("模板文本与变量填充", "Reusable templates"), Seed: theme.SeedOchre, Group: "daily", Keywords: "snippet template 片段 模板 常用语"},

		// Group 2: AI 协作与自动化
		{ID: "inbox", Title: s.tr("收件箱", "Inbox"), Sub: s.tr("A2A 来信、审批与待拍板事项", "A2A messages, approvals & triage"), Seed: theme.SeedTerracotta, Group: "ai", Keywords: "inbox message 收件箱 来信 审批 通知"},
		{ID: "a2a", Title: s.tr("局域网 A2A", "LAN A2A"), Sub: s.tr("局域网助理互联与隐私授权通信", "LAN peer-to-peer Agent mesh"), Seed: theme.SeedTeal, Group: "ai", Keywords: "a2a lan peer 局域网 传消息 联调 同事 助理 通信"},
		{ID: "ideas", Title: s.tr("主动洞察", "Ideas"), Sub: s.tr("定时巡检与轻提示工作建议", "Proactive workspace ideas"), Seed: theme.SeedOchre, Group: "ai", Keywords: "ideas schedule monitor cron 洞察 定时 监控 自动化 盯"},
		{ID: "bg-tasks", Title: s.tr("后台任务", "Background Tasks"), Sub: s.tr("长任务并发执行与进度追踪", "Async background workers"), Seed: theme.SeedIris, Group: "ai", Keywords: "background worker task 后台 任务 并发 调研"},
		{ID: "apps", Title: s.tr("我的应用", "My Apps"), Sub: s.tr("管理内置与助理为你造的小应用", "Built-in & custom mini-apps"), Seed: theme.SeedTeal, Group: "ai", Keywords: "app plugin custom 应用 小应用 造应用 插件"},
		{ID: "modules-market", Title: s.tr("模块市场", "Modules Marketplace"), Sub: s.tr("安装与开发自定义 Module（支持内网/离线 .almod 与宿主模型调用）", "Install & scaffold custom HostBroker modules (online, intranet & .almod)"), Seed: theme.SeedIris, Group: "ai", Keywords: "module modules marketplace almod sdk 模块 模块市场 商店 扩展 插件 内网"},

		// Group 3: 知识与成果
		{ID: "workspace", Title: s.tr("工作区与项目", "Workspace & Projects"), Sub: s.tr("主聊、旁聊、项目挂载与记忆库", "Sessions, projects & memory"), Seed: theme.SeedIris, Group: "knowledge", Keywords: "workspace project memory wiki 工作区 项目 旁聊 记忆 知识库"},
		{ID: "artifacts", Title: s.tr("成果库", "Artifacts"), Sub: s.tr("沉淀的交互卡片与正式交付文件", "Saved cards & deliverables"), Seed: theme.SeedMoss, Group: "knowledge", Keywords: "artifact deliverable card 成果 报告 交付 卡片"},
		{ID: "connectors", Title: s.tr("连接器", "Connectors"), Sub: s.tr("一键接入飞书、微信/企微、Notion、GitLab 等内网与本地服务", "Bounded external & intranet/local connectors"), Seed: theme.SeedTeal, Group: "knowledge", Keywords: "connector feishu lark wechat wecom notion obsidian apple gitlab jira github email 连接器 飞书 微信 企业微信 内网 外部"},
		{ID: "rules", Title: s.tr("规则治理", "Rules"), Sub: s.tr("三层规则优先级与上下文回执", "L1/L2/L3 rules & receipts"), Seed: theme.SeedSlate, Group: "knowledge", Keywords: "rule policy AGENTS 规则 约束 审计 治理"},

		// Group 4: 本机与系统
		{ID: "mac-pulse", Title: s.tr("磁盘体检", "Mac Pulse"), Sub: s.tr("磁盘空间深度体检与大缓存定位", "Mac disk analyzer & radar"), Seed: theme.SeedTeal, Group: "system", Keywords: "disk storage cache mac 磁盘 空间 清理 缓存 体检 雷达"},
		{ID: "permissions", Title: s.tr("系统权限", "Permissions"), Sub: s.tr("录屏、辅助功能、磁盘与通知授权", "macOS TCC permissions"), Seed: theme.SeedIris, Group: "system", Keywords: "permission tcc screen 权限 授权 录屏 辅助 通知"},
		{ID: "settings", Title: s.tr("偏好设置", "Settings"), Sub: s.tr("助理名称、模型、外观、快捷键", "Name, model, theme & hotkeys"), Seed: theme.SeedSlate, Group: "system", Keywords: "settings model theme key 设置 偏好 模型 皮肤 快捷键 名字"},
		{ID: "mcp-manager", Title: s.tr("MCP 工具", "MCP Tools"), Sub: s.tr("管理内置与外部 MCP 扩展服务", "MCP servers & tools"), Seed: theme.SeedSlate, Group: "system", Keywords: "mcp tool server 工具 扩展"},
		{ID: "skills-manager", Title: s.tr("助理技能", "Skills"), Sub: s.tr("查看与编辑渐进式 Skill 指令", "Progressive agent skills"), Seed: theme.SeedMoss, Group: "system", Keywords: "skill prompt 技能 提示词"},
	}
	var out []exploreAppEntry
	for _, e := range entries {
		if !disabled[e.ID] {
			out = append(out, e)
		}
	}
	// Append user-created custom L2 apps seamlessly into "ai" group.
	if s.plugins != nil {
		for _, p := range s.plugins.All() {
			if p.Builtin || disabled[p.Manifest.ID] {
				continue
			}
			seed := p.Manifest.Tone
			if seed == "" {
				seed = theme.SeedTeal
			}
			out = append(out, exploreAppEntry{
				ID:       p.Manifest.ID,
				Title:    p.Manifest.Name,
				Sub:      p.Manifest.Description,
				Seed:     seed,
				Group:    "ai",
				Keywords: strings.ToLower(p.Manifest.ID + " " + p.Manifest.Name + " " + p.Manifest.Description + " 自定义 app"),
			})
		}
	}
	return out
}

func (s *Shell) explorePlaybooks() []explorePlaybook {
	return []explorePlaybook{
		{
			Title:  s.tr("每天定时盯网页动态", "Daily Web Monitor"),
			Prompt: s.tr("每天早上 8:30 帮我盯一下 AI 行业最新重要动态并汇总给我", "Every morning at 8:30, monitor the latest AI industry updates and summarize them"),
			Tag:    s.tr("定时监控", "Monitor"),
			Seed:   theme.SeedOchre,
		},
		{
			Title:  s.tr("造一个专属小应用", "Build a Mini-App"),
			Prompt: s.tr("帮我做一个每日喝水打卡小应用，带进度环和每日记录", "Build me a daily water-intake tracker mini-app with progress and history"),
			Tag:    s.tr("造 App", "L2 App"),
			Seed:   theme.SeedTeal,
		},
		{
			Title:  s.tr("甘特图看本周排期", "Gantt Timeline"),
			Prompt: s.tr("打开甘特图，帮我梳理接下来 7 天的日程和待办优先级", "Open the Gantt timeline and organize my upcoming 7 days of schedule and todos"),
			Tag:    s.tr("甘特图", "Gantt"),
			Seed:   theme.SeedIris,
		},
		{
			Title:  s.tr("扫描局域网同事助理", "Scan LAN Peers"),
			Prompt: s.tr("帮我扫描一下局域网里有哪些在线的 Agent Lite 同事助理", "Scan the local network for online Agent Lite peer assistants"),
			Tag:    "A2A",
			Seed:   theme.SeedTeal,
		},
		{
			Title:  s.tr("给 Mac 做磁盘体检", "Mac Disk Health"),
			Prompt: s.tr("打开磁盘体检，帮我分析一下 Mac 磁盘空间和可清理的大缓存", "Open Mac Pulse and analyze my disk usage and cleanable caches"),
			Tag:    s.tr("磁盘体检", "Disk"),
			Seed:   theme.SeedMoss,
		},
		{
			Title:  s.tr("新建项目知识空间", "New Project Space"),
			Prompt: s.tr("帮我创建一个新的项目空间来沉淀当前手头工作的资料与决策", "Help me create a new Project space to organize my current work and decisions"),
			Tag:    s.tr("项目空间", "Project"),
			Seed:   theme.SeedTerracotta,
		},
	}
}

func (s *Shell) openExploreApp(appID string) {
	inConsole := s.IsConsoleVisible()
	ret := s.console.view
	s.hideExplore()
	if inConsole {
		switch appID {
		case "today":
			s.consoleSwitchView(cViewInbox)
			return
		case "todo", "inbox":
			s.consoleSwitchView(cViewInbox)
			return
		case "calendar":
			s.consoleSwitchView(cViewCalendar)
			return
		case "a2a":
			s.NavigateToConsoleSetting("team", "a2a-name", ret)
			return
		case "ideas":
			s.consoleSwitchView(cViewIdeas)
			return
		case "bg-tasks":
			s.consoleSwitchView(cViewTasks)
			return
		case "workspace":
			s.consoleSwitchView(cViewProjects)
			return
		case "artifacts":
			s.consoleSwitchView(cViewResources)
			return
		case "connectors":
			s.NavigateToConsoleSetting("connectors", "conn-feishu", ret)
			return
		case "rules":
			s.NavigateToConsoleSetting("rules", "rules-optional", ret)
			return
		case "permissions":
			s.NavigateToConsoleSetting("privacy", "perm-screen", ret)
			return
		case "settings":
			s.clearConsoleSettingsQuery()
			s.consoleSwitchView(cViewSettings)
			return
		case "mcp-manager":
			s.NavigateToConsoleSetting("connectors", "mcp-list", ret)
			return
		case "skills-manager":
			s.consoleSwitchView(cViewSkills)
			return
		case "modules-market":
			s.OpenModulesMarketplace("", "")
			return
		}
	}
	if appID == "modules-market" {
		s.OpenModulesMarketplace("", "")
		return
	}
	if appID == "workspace" {
		s.openFragment("builtin:workspace", nil, "explore")
		return
	}
	s.openAppManual(appID, "explore")
}

// exploreFloatingSurfaceID maps an Explore appID to its canonical TearOutSurface ID
// when a unified Surface floating card exists (providing symmetrical "放回看板" docking).
func exploreFloatingSurfaceID(appID string) string {
	switch appID {
	case "calendar":
		return "calendar"
	case "inbox":
		return "inbox"
	case "ideas":
		return "ideas"
	case "bg-tasks":
		return "tasks"
	case "artifacts":
		return "resources"
	case "skills-manager":
		return "skills"
	case "workspace":
		return "projects"
	case "settings":
		return "settings:models"
	case "mcp-manager", "connectors":
		return "settings:connectors"
	case "rules":
		return "settings:rules"
	case "permissions":
		return "settings:privacy"
	case "a2a":
		return "settings:team"
	default:
		return ""
	}
}

// openExploreAppFloating opens a built-in app or Board module directly as a
// standalone desktop floating card from ⌘K Explore (without adding detach buttons
// inside Board pages).
func (s *Shell) openExploreAppFloating(appID string) *fragment {
	s.hideExplore()
	if sid := exploreFloatingSurfaceID(appID); sid != "" {
		if f, err := s.TearOutSurface(sid); err == nil && f != nil {
			return f
		}
	}
	if _, ok := s.LookupSurface(appID); ok {
		if f, err := s.TearOutSurface(appID); err == nil && f != nil {
			return f
		}
	}
	return s.openAppManual(appID, "explore")
}

func (s *Shell) runExploreInChat(prompt string) {
	p := strings.TrimSpace(prompt)
	if p == "" {
		return
	}
	inConsole := s.IsConsoleVisible()
	s.hideExplore()
	if inConsole {
		s.consoleSwitchView(cViewChat)
		s.consoleSendIM(p)
		return
	}
	s.showPanel("explore")
	s.send(p, "explore")
}

// collectExploreResults runs fast deterministic local search across Apps,
// Playbooks, FTS5 Chat History, Personal Data, Projects/Wiki/Artifacts, Inbox,
// and async mdfind local files.
func (s *Shell) collectExploreResults(q string, tab int) []exploreActionItem {
	if tab == exploreCards {
		return s.recallItems(q)
	}
	ql := strings.ToLower(strings.TrimSpace(q))
	if ql == "" {
		return nil
	}
	terms := strings.Fields(ql)
	matchText := func(haystack string) bool {
		h := strings.ToLower(haystack)
		for _, t := range terms {
			if !strings.Contains(h, t) {
				return false
			}
		}
		return true
	}

	var out []exploreActionItem
	allow := func(tabIdx int) bool { return tab == 0 || tab == tabIdx }

	if allow(1) {
		out = append(out, s.recallItems(ql)...)
		for _, link := range []cardLink{{"calendar:gantt", s.tr("甘特图", "Gantt")}, {"calendar:view", s.tr("月历", "Month")}} {
			if !s.pageAllowed(link.id) || !matchText("日程 calendar "+link.title+" "+strings.TrimPrefix(link.id, "calendar:")) {
				continue
			}
			out = append(out, exploreActionItem{key: "open:" + link.id, category: "app", title: s.tr("打开日程 › ", "Open Calendar › ") + link.title, sub: s.tr("直接打开视图", "Open view"), seed: theme.SeedIris, icon: s.appIcon(link.id), run: func() {
				if !s.pageAllowed(link.id) {
					return
				}
				s.hideExplore()
				s.openFragment(link.id, nil, "explore")
			}})
		}
	}

	// 1. Apps & Playbooks (tab 1) — ranked ABOVE Settings so exact app queries like "待办" surface first.
	if allow(1) {
		if matchText("桌面磁贴栏 磁贴 桌面微控件 pin dock") {
			pinnedN := len(s.AppContainer().PinnedControls())
			sub := s.tr("在屏幕右上角打开轻量微控件磁贴栏（若为空自动固定待办速览）", "Show top-right desktop Pin Dock (pins Todos KPI if empty)")
			if pinnedN > 0 {
				sub = fmt.Sprintf(s.tr("当前已固定 %d 个微控件 · 点击定位并置顶显示", "%d controls pinned · click to bring to front"), pinnedN)
			}
			out = append(out, exploreActionItem{
				key:      "open:pindock",
				category: "app",
				title:    s.tr("桌面磁贴栏", "Desktop Pin Dock"),
				sub:      sub,
				badge:    s.tr("磁贴", "Pin Dock"),
				seed:     theme.SeedTeal,
				icon:     lucide.Pin(),
				run: func() {
					s.hideExplore()
					if len(s.AppContainer().PinnedControls()) == 0 {
						_, _ = s.PinControlToDock("surface:control:todos:open-kpi")
					} else {
						s.syncPinDockWindow()
					}
					s.consoleToast(s.tr("已在屏幕右上角显示「桌面磁贴栏」", "Desktop Pin Dock shown at top-right"))
				},
			})
		}
		if matchText("固化 提炼 技能 工作流 solidify workflow skill save") {
			out = append(out, exploreActionItem{
				key:      "act:solidify-skill",
				category: "playbook",
				title:    s.tr("将当前对话固化为个人技能 (SKILL.md)", "Save Current Chat as Personal Skill"),
				sub:      s.tr("自动提炼当前会话的指令目标与工具调用链路，脱敏保存至技能库复用", "Distill active session prompts & tool chain into a sanitized reusable SKILL.md"),
				badge:    s.tr("固化", "Solidify"),
				seed:     theme.SeedIris,
				icon:     lucide.BookmarkPlus(),
				run: func() {
					inConsole := s.IsConsoleVisible()
					s.hideExplore()
					s.solidifyActiveSessionSkillFromUI()
					if inConsole {
						s.consoleSwitchView(cViewSkills)
					}
				},
			})
		}
		if matchText("固化 转为 动态 监控 定时 solidify feed monitor schedule") {
			out = append(out, exploreActionItem{
				key:      "act:solidify-feed",
				category: "playbook",
				title:    s.tr("将当前对话转为每日动态监控源", "Turn Current Chat into Daily Feed Monitor"),
				sub:      s.tr("以当前会话主题一键创建周期动态监控源，持续跟踪后续进展", "Create a recurring scheduled Feed source from the current conversation topic"),
				badge:    s.tr("动态", "Feed"),
				seed:     theme.SeedOchre,
				icon:     lucide.Rss(),
				run: func() {
					inConsole := s.IsConsoleVisible()
					s.hideExplore()
					s.solidifyActiveSessionFeedFromUI()
					if inConsole {
						s.consoleSwitchView(cViewFeed)
					}
				},
			})
		}
		if matchText("导出 诊断 脱敏 日志 trace diagnostic export debug bug") {
			out = append(out, exploreActionItem{
				key:      "act:export-trace",
				category: "app",
				title:    s.tr("导出当前会话脱敏诊断 Trace", "Export Sanitized Session Diagnostic Trace"),
				sub:      s.tr("自动抹除 API Key / PAT / Webhook 密钥与本机账户路径，生成 JSON 诊断包并复制路径", "Scrubs API keys, tokens, passwords & home path into ~/Downloads/agent-lite-trace-*.json"),
				badge:    s.tr("诊断", "Trace"),
				seed:     theme.SeedSlate,
				icon:     lucide.FileCode(),
				run: func() {
					s.hideExplore()
					s.exportActiveSessionTraceFromUI()
				},
			})
		}
		count := 0
		for _, ap := range s.exploreAppCatalog() {
			if !matchText(ap.Title + " " + ap.Sub + " " + ap.ID + " " + ap.Keywords) {
				continue
			}
			ap := ap
			out = append(out, exploreActionItem{
				key:      "app:" + ap.ID,
				category: "app",
				title:    ap.Title,
				sub:      ap.Sub,
				badge:    s.tr("应用", "App"),
				seed:     ap.Seed,
				icon:     s.appIcon(ap.ID),
				appID:    ap.ID,
				run:      func() { s.openExploreApp(ap.ID) },
				floatRun: func() { s.openExploreAppFloating(ap.ID) },
			})
			count++
			if tab == 0 && count >= 4 {
				break
			}
		}
		for i, pb := range s.explorePlaybooks() {
			if !matchText(pb.Title + " " + pb.Prompt + " " + pb.Tag) {
				continue
			}
			pb := pb
			out = append(out, exploreActionItem{
				key:      fmt.Sprintf("pb:%d", i),
				category: "playbook",
				title:    pb.Title,
				sub:      pb.Prompt,
				badge:    s.tr("玩法", "Try"),
				seed:     pb.Seed,
				icon:     lucide.Zap(),
				run:      func() { s.runExploreInChat(pb.Prompt) },
			})
		}
		for _, pk := range s.StarterPacks() {
			if !matchText(pk.Title + " " + pk.Summary + " " + pk.Tag + " " + pk.Keywords) {
				continue
			}
			pk := pk
			badge := s.tr("场景包", "Pack")
			if s.IsStarterPackInstalled(pk.ID) {
				badge = s.tr("场景包 · 已启用", "Pack · Active")
			}
			out = append(out, exploreActionItem{
				key:      "pack:" + pk.ID,
				category: "playbook",
				title:    pk.Title,
				sub:      pk.Summary,
				badge:    badge,
				seed:     pk.Seed,
				icon:     lucide.PackageCheck(),
				run: func() {
					inConsole := s.IsConsoleVisible()
					s.hideExplore()
					s.applyStarterPackFromUI(pk.ID)
					if inConsole {
						s.consoleSwitchView(cViewFeed)
					}
				},
			})
		}
	}

	// 1b. Canonical Settings & Capabilities (weighted: Title > Synonym > Subtitle > Category)
	if tab == 0 || tab == 7 {
		setHits := s.searchConsoleSettings(q)
		limit := 4
		if tab == 7 {
			limit = 12
		}
		for i, sh := range setHits {
			if i >= limit {
				break
			}
			sh := sh
			out = append(out, exploreActionItem{
				key:      "setting:" + sh.ID,
				category: "setting",
				title:    sh.Title,
				sub:      s.tr("设置 › ", "Settings › ") + sh.TabLabel + " · " + sh.Subtitle,
				badge:    sh.TabLabel,
				seed:     theme.SeedSlate,
				icon:     iconGear,
				getBool:  sh.GetBool,
				setBool:  sh.SetBool,
				run: func() {
					ret := s.console.view
					s.hideExplore()
					s.NavigateToConsoleSetting(sh.Tab, sh.ID, ret)
				},
			})
		}
	}

	// 2. Chat History via SQLite FTS5 (tab 2)
	if allow(2) && s.sessDB != nil {
		limit := 4
		if tab == 2 {
			limit = 12
		}
		if hits, err := s.sessDB.SearchSessions(q, memory.SessionSearchOpts{Limit: limit, Window: 0}); err == nil {
			for _, h := range hits {
				h := h
				sessTitle := h.SessionTitle
				if sessTitle == "" {
					if h.SessionKind == "main" {
						sessTitle = s.tr("主对话", "Main Chat")
					} else {
						sessTitle = h.SessionID
					}
				}
				who := s.tr("我", "Me")
				if h.Role == "assistant" {
					who = s.settings.get().EffectiveAgentName()
				}
				out = append(out, exploreActionItem{
					key:      fmt.Sprintf("chat:%d", h.MessageID),
					category: "chat",
					title:    sessTitle + " · " + h.CreatedAt.Format("01-02 15:04"),
					sub:      who + ": " + oneLine(h.Content, 110),
					badge:    s.tr("聊天", "Chat"),
					seed:     theme.SeedIris,
					icon:     lucide.MessageSquare(),
					run: func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						s.switchSession(h.SessionID)
						if inConsole {
							s.consoleSwitchView(cViewChat)
						} else {
							s.showPanel("explore")
						}
					},
					besideRun: func() {
						s.hideExplore()
						s.ShowConsole("explore-beside")
						s.consoleSwitchView(cViewChat)
						_, _ = s.StartSideTask(s.activeSessID(), truncateRunes(sessTitle, 28, "…"))
						s.setStr("console:sidetask-input", &s.console.sideTaskDraft, "> "+oneLine(h.Content, 160)+"\n\n")
					},
				})
			}
		}
	}

	// 3. Personal Data: Notes, Todos, Calendar, Reminders, Snippets (tab 3)
	if allow(3) && s.data != nil {
		capN := 3
		if tab == 3 {
			capN = 8
		}
		// Notes
		if s.data.Notes != nil {
			nCount := 0
			for _, n := range s.data.Notes.Recent(q, capN) {
				n := n
				out = append(out, exploreActionItem{
					key:      "note:" + n.ID,
					category: "personal",
					title:    n.Title(),
					sub:      oneLine(n.Text, 100),
					badge:    s.tr("笔记", "Note"),
					seed:     theme.SeedMoss,
					icon:     lucide.FileText(),
					run: func() {
						s.hideExplore()
						if f := s.openFragment("note:list", nil, "explore"); f != nil {
							s.openSidecar(f, "note", n.ID)
						}
					},
				})
				nCount++
				if nCount >= capN {
					break
				}
			}
		}
		// Todos
		if s.data.Todos != nil {
			tCount := 0
			for _, td := range s.data.Todos.List(apps.FilterAll) {
				if !matchText(td.Title + " " + td.ProjectID) {
					continue
				}
				td := td
				st := s.tr("未完成", "Open")
				if td.Done {
					st = s.tr("已完成", "Done")
				}
				out = append(out, exploreActionItem{
					key:      "todo:" + td.ID,
					category: "personal",
					title:    td.Title,
					sub:      st,
					badge:    s.tr("待办", "Todo"),
					seed:     theme.SeedTerracotta,
					icon:     lucide.CircleCheck(),
					run: func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						if inConsole {
							s.consoleSwitchView(cViewInbox)
							return
						}
						if f := s.openFragment("todo:list", nil, "explore"); f != nil {
							s.openSidecar(f, "todo", td.ID)
						}
					},
				})
				tCount++
				if tCount >= capN {
					break
				}
			}
		}
		// Calendar
		if s.data.Calendar != nil {
			cCount := 0
			for _, ev := range s.data.Calendar.List() {
				if !matchText(ev.Title + " " + ev.Notes + " " + ev.ProjectID) {
					continue
				}
				ev := ev
				out = append(out, exploreActionItem{
					key:      "cal:" + ev.ID,
					category: "personal",
					title:    ev.Title,
					sub:      ev.StartAt.Format("01-02 15:04") + " → " + ev.EndAt.Format("15:04"),
					badge:    s.tr("日程", "Calendar"),
					seed:     theme.SeedIris,
					icon:     lucide.Calendar(),
					run: func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						if inConsole {
							s.consoleSwitchView(cViewCalendar)
							return
						}
						if f := s.openFragment("calendar:view", nil, "explore"); f != nil {
							s.openSidecar(f, "calendar_event", ev.ID)
						}
					},
				})
				cCount++
				if cCount >= capN {
					break
				}
			}
		}
		// Reminders
		if s.data.Reminders != nil {
			rCount := 0
			for _, r := range s.data.Reminders.All() {
				if !matchText(r.Text) {
					continue
				}
				r := r
				out = append(out, exploreActionItem{
					key:      "rem:" + r.ID,
					category: "personal",
					title:    r.Text,
					sub:      r.At.Format("01-02 15:04"),
					badge:    s.tr("提醒", "Reminder"),
					seed:     theme.SeedOchre,
					icon:     lucide.Bell(),
					run: func() {
						s.hideExplore()
						if f := s.openFragment("reminder:list", nil, "explore"); f != nil {
							s.openSidecar(f, "reminder", r.ID)
						}
					},
				})
				rCount++
				if rCount >= capN {
					break
				}
			}
		}
		// Snippets
		if s.data.Snippets != nil {
			sCount := 0
			for _, sn := range s.data.Snippets.List(q) {
				sn := sn
				out = append(out, exploreActionItem{
					key:      "snip:" + sn.ID,
					category: "personal",
					title:    sn.Title,
					sub:      oneLine(sn.Text, 90),
					badge:    s.tr("片段", "Snippet"),
					seed:     theme.SeedOchre,
					icon:     lucide.Bookmark(),
					run: func() {
						s.hideExplore()
						if f := s.openFragment("snippet:list", nil, "explore"); f != nil {
							s.openSidecar(f, "snippet_edit", sn.ID)
						}
					},
				})
				sCount++
				if sCount >= capN {
					break
				}
			}
		}
	}

	// 4. Projects, Knowledge-Wiki & Artifacts (tab 4)
	if allow(4) {
		capP := 4
		if tab == 4 {
			capP = 10
		}
		if s.mem != nil {
			pCount := 0
			for _, p := range s.mem.ListProjects(false) {
				if !matchText(p.ID + " " + p.Title + " " + p.Description) {
					continue
				}
				p := p
				out = append(out, exploreActionItem{
					key:      "proj:" + p.ID,
					category: "project",
					title:    "#" + p.Title,
					sub:      oneLine(p.Description, 90),
					badge:    s.tr("项目", "Project"),
					seed:     theme.SeedIris,
					icon:     lucide.Folder(),
					run: func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						if inConsole {
							s.console.activeProjectID = p.ID
							s.console.projectDetailTab = "business"
							s.consoleSwitchView(cViewProjectDetail)
							return
						}
						s.openFragment("builtin:workspace", nil, "explore")
					},
				})
				pCount++
				if pCount >= capP {
					break
				}
			}
			for _, wh := range s.mem.Search(q, capP) {
				wh := wh
				out = append(out, exploreActionItem{
					key:      "mem:" + wh.Scope + ":" + wh.Name,
					category: "project",
					title:    wh.Name,
					sub:      oneLine(wh.Snippet, 100),
					badge:    s.tr("记忆", "Memory"),
					seed:     theme.SeedMoss,
					icon:     lucide.BookOpen(),
					run: func() {
						s.runExploreInChat(fmt.Sprintf(s.tr("帮我查看并汇总记忆 %s (%s) 里关于「%s」的内容", "Summarize memory %s (%s) regarding %q"), wh.Name, wh.Scope, q))
					},
				})
			}
		}
		if s.data != nil && s.data.Artifacts != nil {
			aCount := 0
			for _, ca := range s.data.Artifacts.ListCards("", q) {
				ca := ca
				out = append(out, exploreActionItem{
					key:      "art:" + ca.ID,
					category: "project",
					title:    ca.Title,
					sub:      s.tr("已沉淀交互卡片 · ", "Saved card · ") + ca.UpdatedAt.Format("01-02 15:04"),
					badge:    s.tr("成果", "Artifact"),
					seed:     theme.SeedMoss,
					icon:     lucide.Layers(),
					run: func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						if inConsole {
							viewsExt(s).resPreviewKey = "card:" + ca.ID
							s.consoleSwitchView(cViewResources)
							return
						}
						s.ReopenArtifactCard(ca.Card)
					},
				})
				aCount++
				if aCount >= capP {
					break
				}
			}
		}
	}

	// 5. Local Mac Files via async mdfind (tab 5)
	if allow(5) {
		capF := 4
		if tab == 5 {
			capF = 10
		}
		for i, fh := range s.explore.fileHits {
			if i >= capF {
				break
			}
			fh := fh
			out = append(out, exploreActionItem{
				key:      "file:" + fh.Path,
				category: "file",
				title:    fh.Name,
				sub:      fh.Dir,
				badge:    s.tr("本机文件", "File"),
				seed:     theme.SeedSlate,
				icon:     lucide.FileText(),
				filePath: fh.Path,
				run: func() {
					s.hideExplore()
					if runtime.GOOS == "darwin" {
						_ = exec.Command("open", "-R", fh.Path).Start()
					}
				},
			})
		}
	}

	// 6. Unified Inbox (tab 6)
	if allow(6) && s.data != nil && s.data.Inbox != nil {
		capI := 3
		if tab == 6 {
			capI = 10
		}
		iCount := 0
		for _, it := range s.data.Inbox.List("", "") {
			if !matchText(it.Title + " " + it.Body + " " + it.FromName + " " + it.ReplyBody) {
				continue
			}
			it := it
			out = append(out, exploreActionItem{
				key:      "ibx:" + it.ID,
				category: "inbox",
				title:    it.Title,
				sub:      oneLine(it.Body, 100),
				badge:    s.tr("收件箱", "Inbox"),
				seed:     theme.SeedTerracotta,
				icon:     lucide.Inbox(),
				run: func() {
					inConsole := s.IsConsoleVisible()
					s.hideExplore()
					if inConsole {
						viewsExt(s).inboxExpandedID = it.ID
						s.consoleSwitchView(cViewInbox)
						return
					}
					if f := s.openFragment("builtin:inbox", nil, "explore"); f != nil {
						s.openSidecar(f, "inbox_item", it.ID)
					}
				},
			})
			iCount++
			if iCount >= capI {
				break
			}
		}
	}

	return out
}

// triggerExploreAIAnswer runs a fast, grounded Flash synthesis right inside the
// top M3 Expressive "Agent Lite 探索问答" card using the matched local sources.
func (s *Shell) triggerExploreAIAnswer(query string, items []exploreActionItem) {
	if s.explore.tab == exploreCards {
		return
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return
	}
	// If no fast LLM client is configured (e.g. offline/fake), jump straight into Chat.
	if s.wikiLLM == nil {
		s.runExploreInChat(q)
		return
	}
	if s.explore.aiCancel != nil {
		s.explore.aiCancel()
	}
	s.explore.aiGen++
	gen := s.explore.aiGen
	s.explore.aiQuery = q
	s.explore.aiLoading = true
	s.explore.aiAnswer = ""
	s.explore.aiFollowUps = nil
	s.explore.aiErr = ""
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	s.explore.aiCancel = cancel
	s.invalidate()

	var refs strings.Builder
	refCount := 0
	for _, it := range items {
		if it.category == "app" || it.category == "playbook" || it.category == "recall" {
			continue
		}
		refCount++
		fmt.Fprintf(&refs, "%d. [%s] %s — %s\n", refCount, it.badge, it.title, it.sub)
		if refCount >= 8 {
			break
		}
	}
	refBlock := strings.TrimSpace(refs.String())
	if refBlock == "" {
		refBlock = "(未在本地聊天/笔记/项目中命中直接条目，请直接基于常识或 Agent Lite 功能给出简洁建议)"
	}

	sysPrompt := "你是 Agent Lite 的全局「探索」快速问答引擎。请严格根据下方检索到的本机参考资料（若无命中则直接简洁回答），返回纯 JSON（不要 markdown 代码块）：{\"answer\":\"2-4句精炼中文结论，若引用资料请用[1][2]标注\",\"follow_ups\":[\"延伸问题1\",\"延伸问题2\",\"延伸问题3\"]}。"
	userPrompt := fmt.Sprintf("用户检索词：%s\n\n本机参考资料：\n%s", q, refBlock)

	go func() {
		raw, err := s.wikiLLM(ctx, sysPrompt, userPrompt, 420)
		cancel()
		var parsed struct {
			Answer    string   `json:"answer"`
			FollowUps []string `json:"follow_ups"`
		}
		if err == nil {
			clean := strings.TrimSpace(raw)
			clean = strings.TrimPrefix(clean, "```json")
			clean = strings.TrimPrefix(clean, "```")
			clean = strings.TrimSuffix(clean, "```")
			clean = strings.TrimSpace(clean)
			if jerr := json.Unmarshal([]byte(clean), &parsed); jerr != nil || strings.TrimSpace(parsed.Answer) == "" {
				parsed.Answer = strings.TrimSpace(raw)
			}
		}
		s.onMain(func() {
			if s.explore.aiGen != gen {
				return
			}
			s.explore.aiLoading = false
			if err != nil {
				s.explore.aiErr = err.Error()
			} else {
				s.explore.aiAnswer = strings.TrimSpace(parsed.Answer)
				if len(parsed.FollowUps) > 3 {
					parsed.FollowUps = parsed.FollowUps[:3]
				}
				s.explore.aiFollowUps = parsed.FollowUps
			}
			s.invalidate()
		})
	}()
}

// exploreView renders the Material Design 3 Expressive Spotlight "探索" hub.
func (s *Shell) exploreView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))

	qSig := s.strSig("explore:q", &s.explore.query)

	ui.Shortcut(0, ui.KeyEscape, func() {
		s.hideExplore()
	})
	ui.Shortcut(ui.Cmd, ui.KeyK, func() { s.hideExplore() })

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		slate := theme.Seed(theme.SeedSlate)
		pad := float32(0)
		if s.panel != nil {
			pad = explorePad
		}

		ui.Box().Key("exp-wrap").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(pad)).Children(func() {
			cardBox := ui.Column().Key("exp-card").Style(
				style.Width(style.Fill), style.Height(style.Fill),
				style.Radius(28), style.Background(theme.SurfaceLow), style.Overflow(style.Clip),
				style.Shadow(theme.Elev3),
			)
			s.enter(cardBox, fmt.Sprintf("exp:%d", s.explore.run), style.Transform{Y: -12, Scale: 0.97}, style.Transform{}, curve(curveSpring, 340))

			cardBox.Children(func() {
				// 1. Spotlight Search Input Header — kept OUTSIDE ui.Dynamic so TextInput
				// keeps a stable element & focus/IME state across every keystroke.
				ui.Row().Key("exp-hdr").Style(style.Padding(14, 16, 10, 18), style.Gap(10), style.Align(style.Center), style.NoShrink(true)).DragWindow().Children(func() {
					ui.Box().Style(style.Width(30), style.Height(30), style.Radius(15), style.Background(theme.SecContainer), style.NoShrink(true)).Children(func() {
						ui.Icon(lucide.Search()).Style(style.FontSize(14), style.TextColor(slate.Primary), style.Margin(style.AutoMargin))
					})
					in := ui.TextInput(qSig).
						Placeholder(func() string {
							_ = s.revSig().Get()
							if s.explore.tab == exploreCards {
								return s.tr("按卡片名称、日期或状态查找…", "Find a card by name, date or status…")
							}
							return s.tr("搜索卡片、设置、应用、聊天记录、项目或本机文件…", "Search cards, settings, apps, chats, projects or files…")
						}).
						OnChange(func() {
							s.setExploreQuery(qSig.Peek())
						}).
						OnTextKey(func(k ui.TextKey) bool {
							curQ := strings.TrimSpace(k.Text())
							var items []exploreActionItem
							if curQ != "" {
								items = s.collectExploreResults(curQ, s.explore.tab)
							} else if s.explore.tab != 0 && s.explore.tab != 1 {
								items = s.collectExploreCategoryBrowse(s.explore.tab)
							}
							switch {
							case k.Key == ui.KeyDown && k.Mods == 0:
								if len(items) > 0 {
									s.explore.sel = (s.explore.sel + 1) % len(items)
									s.invalidate()
								}
								return true
							case k.Key == ui.KeyUp && k.Mods == 0:
								if len(items) > 0 {
									s.explore.sel = (s.explore.sel - 1 + len(items)) % len(items)
									s.invalidate()
								}
								return true
							case k.Key == ui.KeyEscape && k.Mods == 0:
								s.hideExplore()
								return true
							case k.Key == ui.KeyTab && k.Mods == 0:
								order := []int{0, exploreCards, 7, 1, 2, 3, 4, 5, 6}
								curIdx := slices.Index(order, s.explore.tab)
								if curIdx < 0 {
									curIdx = 0
								}
								s.switchExploreTab(order[(curIdx+1)%len(order)])
								return true
							case k.Key == ui.KeyEnter && k.Mods == ui.Cmd:
								if s.explore.sel >= 0 && s.explore.sel < len(items) {
									it := items[s.explore.sel]
									switch {
									case it.besideRun != nil:
										it.besideRun()
										return true
									case it.floatRun != nil:
										it.floatRun()
										return true
									}
								}
								if curQ != "" {
									s.hideExplore()
									s.ShowConsole("explore-beside")
									s.consoleSwitchView(cViewChat)
									_, _ = s.StartSideTask(s.activeSessID(), truncateRunes(curQ, 28, "…"))
									s.setStr("console:sidetask-input", &s.console.sideTaskDraft, curQ)
									return true
								}
								return false
							case k.Key == ui.KeyEnter && k.Mods == ui.Alt:
								if s.explore.sel >= 0 && s.explore.sel < len(items) && items[s.explore.sel].floatRun != nil {
									items[s.explore.sel].floatRun()
									return true
								}
								return false
							case k.Key == ui.KeyEnter && k.Mods == 0:
								if curQ == "" {
									if s.explore.sel >= 0 && s.explore.sel < len(items) {
										items[s.explore.sel].run()
									}
									return true
								}
								if s.explore.sel >= 0 && s.explore.sel < len(items) && (s.explore.tab != 0 || items[s.explore.sel].category == "setting" || items[s.explore.sel].category == "recall") {
									items[s.explore.sel].run()
									return true
								}
								if s.explore.tab == exploreCards {
									return true
								}
								if s.explore.aiAnswer != "" && s.explore.aiQuery == curQ {
									s.runExploreInChat(curQ)
									return true
								}
								s.triggerExploreAIAnswer(curQ, items)
								return true
							}
							return false
						})
					in.Key("exp-search-input").Style(style.Grow(1), style.MinWidth(0), style.FontSize(15.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Background(style.Transparent), style.BorderWidth(0))
					if s.explore.focus {
						in.AutoFocus()
						s.explore.focus = false
					}
					ui.Dynamic(func() {
						_ = s.themeSig().Get()
						trimmed := strings.TrimSpace(qSig.Get())
						if trimmed == "" {
							return
						}
						mini("exp-clear", s.tr("清除", "Clear")).OnClick(func() {
							s.setExploreQuery("")
						})
						_ = s.revSig().Get()
						if s.explore.tab == exploreCards {
							return
						}
						ui.Box().Key("exp-ask-pill").Style(
							style.Padding(5, 11), style.Radius(999), style.Background(slate.Primary),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("问助理", "Ask Agent")).Children(func() {
							ui.Text(s.tr("问助理", "Ask")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(slate.OnPrimary), style.NoWrap(true))
						}).OnClick(func() {
							items := s.collectExploreResults(trimmed, s.explore.tab)
							s.triggerExploreAIAnswer(trimmed, items)
						})
					})
					iconBtn("exp-close", s.tr("关闭探索", "Close Explore"), iconClose, iconStyle{size: 28, fg: theme.Ink3, hover: theme.SurfaceHigh, turn: 90, iconPx: 13}).OnClick(s.hideExplore)
				})

				// Reactive Tabs + Scrollable Body
				ui.Dynamic(func() {
					_ = s.revSig().Get()
					_ = s.themeSig().Get()
					q := qSig.Get()
					trimmed := strings.TrimSpace(q)

					// 2. Scope Filter Pills Row (Quiet M3E tonal chips; Settings sits right next to All)
					tabs := []struct {
						id  int
						lbl string
					}{
						{0, s.tr("全部", "All")},
						{exploreCards, fmt.Sprintf(s.tr("卡片 %d", "Cards %d"), s.recallCount())},
						{7, s.tr("设置", "Settings")},
						{1, s.tr("应用", "Apps")},
						{2, s.tr("聊天记录", "Chats")},
						{3, s.tr("笔记/待办", "Personal")},
						{4, s.tr("项目/知识", "Knowledge")},
						{5, s.tr("本机文件", "Files")},
						{6, s.tr("收件箱", "Inbox")},
					}
					ui.Row().Key("exp-tabs").Style(style.Padding(0, 18, 10, 18), style.Gap(6), style.Wrap(true), style.NoShrink(true)).Children(func() {
						for _, t := range tabs {
							idx, lbl := t.id, t.lbl
							active := s.explore.tab == idx
							bg, fg, fw := theme.SurfaceContainer, theme.Ink2, style.Weight(500)
							if active {
								bg, fg, fw = theme.SecContainer, theme.OnSecContainer, 600
							}
							ui.Box().Key(fmt.Sprintf("exp-tab-%d", idx)).Style(
								style.Padding(5, 11), style.Radius(999), style.Background(bg),
								style.Hover(style.Background(theme.SurfaceHigh)),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(lbl).Children(func() {
								ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.NoWrap(true))
							}).OnClick(func() {
								s.switchExploreTab(idx)
							})
						}
					})
					ui.Box().Style(style.Height(1), style.Background(theme.Line), style.NoShrink(true))

					// 3. Scrollable Main Body: Empty Explore Desktop / Category Browse OR Global Search + Agent Lite Q&A
					bodyKey := "exp-body"
					if s.explore.tab == exploreCards {
						bodyKey = fmt.Sprintf("exp-cards-%d", s.explore.run)
					}
					ui.ScrollView().Key(bodyKey).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
						ui.Column().Style(style.Padding(14, 18, 18, 18), style.Gap(14)).Children(func() {
							if s.explore.tab == exploreCards {
								s.recallList(trimmed)
							} else if trimmed == "" {
								if s.explore.tab == 0 || s.explore.tab == 1 {
									s.exploreEmptyBody()
								} else {
									s.exploreEmptyCategoryBody(s.explore.tab)
								}
							} else {
								items := s.collectExploreResults(trimmed, s.explore.tab)
								s.exploreResultsBody(trimmed, items)
							}
						})
					})
				})

				// 4. Bottom Keyboard Hint Footer
				ui.Box().Style(style.Height(1), style.Background(theme.Line), style.NoShrink(true))
				ui.Row().Key("exp-foot").Style(style.Padding(8, 18), style.Background(theme.Surface), style.Gap(12), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					ui.Text(func() string {
						_ = s.revSig().Get()
						if s.explore.tab == exploreCards {
							return s.tr("只查找已打开和已收起的卡片，回车返回选中的卡片", "Search open and stowed cards only. Press Enter to resume.")
						}
						return s.tr("探索 · 固定常用应用到悬浮球，或直接搜索全局历史与本机文件", "Explore · Pin favorite apps to the orb, or search history & local files")
					}).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true))
					ui.Text(func() string {
						_ = s.revSig().Get()
						if s.explore.tab == exploreCards {
							return "↑↓ · ↵ · Tab · Esc"
						}
						return "↑↓ · ↵ · ⌥↵ 浮卡 · Tab · Esc"
					}).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3), style.NoWrap(true))
				})
			})
		})
	})
}

// collectExploreCategoryBrowse populates items for a specific non-App category
// tab when the search box is empty, so clicking "设置 / 聊天记录 / 笔记/待办 /
// 项目/知识 / 本机文件 / 收件箱" shows ONLY that category instead of the 4 App grids.
func (s *Shell) collectExploreCategoryBrowse(tab int) []exploreActionItem {
	if tab == exploreCards {
		return s.recallItems("")
	}
	var out []exploreActionItem
	switch tab {
	case 7: // Settings
		for _, sh := range s.consoleSettingSearchCatalog() {
			sh := sh
			out = append(out, exploreActionItem{
				key:      "setting:" + sh.ID,
				category: "setting",
				title:    sh.Title,
				sub:      s.tr("设置 › ", "Settings › ") + sh.TabLabel + " · " + sh.Subtitle,
				badge:    sh.TabLabel,
				seed:     theme.SeedSlate,
				icon:     iconGear,
				getBool:  sh.GetBool,
				setBool:  sh.SetBool,
				run: func() {
					ret := s.console.view
					s.hideExplore()
					s.NavigateToConsoleSetting(sh.Tab, sh.ID, ret)
				},
			})
		}
	case 2: // Chat History / Sessions
		recs := slices.Clone(s.sess.records)
		slices.SortFunc(recs, func(a, b SessionRecord) int {
			if a.UpdatedAt.After(b.UpdatedAt) {
				return -1
			}
			if b.UpdatedAt.After(a.UpdatedAt) {
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		for i, r := range recs {
			if i >= 15 {
				break
			}
			r := r
			title := strings.TrimSpace(r.Title)
			if title == "" {
				if r.ID == mainSessionID {
					title = s.tr("主对话", "Main Chat")
				} else {
					title = r.ID
				}
			}
			sub := strings.TrimSpace(r.Preview)
			if sub == "" && !r.UpdatedAt.IsZero() {
				sub = r.UpdatedAt.Format("01-02 15:04")
			}
			badge := s.tr("对话", "Chat")
			if r.Kind == "workbench" {
				badge = s.tr("工作台", "Workbench")
			}
			out = append(out, exploreActionItem{
				key:      "sess:" + r.ID,
				category: "chat",
				title:    title,
				sub:      sub,
				badge:    badge,
				seed:     theme.SeedIris,
				icon:     lucide.MessageSquare(),
				run: func() {
					inConsole := s.IsConsoleVisible()
					s.hideExplore()
					s.switchSession(r.ID)
					if inConsole {
						s.consoleSwitchView(cViewChat)
					} else {
						s.showPanel("explore")
					}
				},
			})
		}
	case 3: // Personal Data (Notes, Todos, Calendar, Reminders)
		if s.data != nil {
			if s.data.Todos != nil {
				for i, td := range s.data.Todos.List(apps.FilterOpen) {
					if i >= 6 {
						break
					}
					td := td
					out = append(out, exploreActionItem{
						key:      "todo:" + td.ID,
						category: "personal",
						title:    td.Title,
						sub:      s.tr("未完成待办", "Open todo"),
						badge:    s.tr("待办", "Todo"),
						seed:     theme.SeedTerracotta,
						icon:     lucide.CircleCheck(),
						run: func() {
							inConsole := s.IsConsoleVisible()
							s.hideExplore()
							if inConsole {
								s.consoleSwitchView(cViewInbox)
								return
							}
							if f := s.openFragment("todo:list", nil, "explore"); f != nil {
								s.openSidecar(f, "todo", td.ID)
							}
						},
					})
				}
			}
			if s.data.Notes != nil {
				for _, n := range s.data.Notes.Recent("", 6) {
					n := n
					out = append(out, exploreActionItem{
						key:      "note:" + n.ID,
						category: "personal",
						title:    n.Title(),
						sub:      oneLine(n.Text, 100),
						badge:    s.tr("笔记", "Note"),
						seed:     theme.SeedMoss,
						icon:     lucide.FileText(),
						run: func() {
							s.hideExplore()
							if f := s.openFragment("note:list", nil, "explore"); f != nil {
								s.openSidecar(f, "note", n.ID)
							}
						},
					})
				}
			}
			if s.data.Calendar != nil {
				for i, ev := range s.data.Calendar.Upcoming(14) {
					if i >= 5 {
						break
					}
					ev := ev
					out = append(out, exploreActionItem{
						key:      "cal:" + ev.ID,
						category: "personal",
						title:    ev.Title,
						sub:      ev.StartAt.Format("01-02 15:04") + " → " + ev.EndAt.Format("15:04"),
						badge:    s.tr("日程", "Calendar"),
						seed:     theme.SeedIris,
						icon:     lucide.Calendar(),
						run: func() {
							inConsole := s.IsConsoleVisible()
							s.hideExplore()
							if inConsole {
								s.consoleSwitchView(cViewCalendar)
								return
							}
							if f := s.openFragment("calendar:view", nil, "explore"); f != nil {
								s.openSidecar(f, "calendar_event", ev.ID)
							}
						},
					})
				}
			}
		}
	case 4: // Projects & Artifacts
		if s.mem != nil {
			for i, p := range s.mem.ListProjects(false) {
				if i >= 10 {
					break
				}
				p := p
				out = append(out, exploreActionItem{
					key:      "proj:" + p.ID,
					category: "project",
					title:    "#" + p.Title,
					sub:      oneLine(p.Description, 90),
					badge:    s.tr("项目", "Project"),
					seed:     theme.SeedIris,
					icon:     lucide.Folder(),
					run: func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						if inConsole {
							s.console.activeProjectID = p.ID
							s.console.projectDetailTab = "business"
							s.consoleSwitchView(cViewProjectDetail)
							return
						}
						s.openFragment("builtin:workspace", nil, "explore")
					},
				})
			}
		}
		if s.data != nil && s.data.Artifacts != nil {
			for i, ca := range s.data.Artifacts.ListCards("", "") {
				if i >= 6 {
					break
				}
				ca := ca
				out = append(out, exploreActionItem{
					key:      "art:" + ca.ID,
					category: "project",
					title:    ca.Title,
					sub:      s.tr("已沉淀交互卡片 · ", "Saved card · ") + ca.UpdatedAt.Format("01-02 15:04"),
					badge:    s.tr("成果", "Artifact"),
					seed:     theme.SeedMoss,
					icon:     lucide.Layers(),
					run: func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						if inConsole {
							viewsExt(s).resPreviewKey = "card:" + ca.ID
							s.consoleSwitchView(cViewResources)
							return
						}
						s.ReopenArtifactCard(ca.Card)
					},
				})
			}
		}
	case 5: // Local / Workspace Files
		for _, rel := range s.consoleSampleWorkspaceFiles(12) {
			rel := rel
			abs := ""
			if s.mem != nil {
				abs = filepath.Join(s.mem.Root(), filepath.FromSlash(rel))
			}
			out = append(out, exploreActionItem{
				key:      "wsfile:" + rel,
				category: "file",
				title:    filepath.Base(rel),
				sub:      rel,
				badge:    s.tr("工作区文件", "Workspace"),
				seed:     theme.SeedSlate,
				icon:     lucide.FileText(),
				filePath: abs,
				run: func() {
					inConsole := s.IsConsoleVisible()
					s.hideExplore()
					if inConsole {
						s.console.selectedFilePath = abs
						if abs != "" {
							raw, _ := os.ReadFile(abs)
							s.console.filePreviewBody = truncateRunes(string(raw), 1600, "\n…")
						}
						s.consoleSwitchView(cViewFiles)
						return
					}
					if runtime.GOOS == "darwin" && abs != "" {
						_ = exec.Command("open", "-R", abs).Start()
					}
				},
			})
		}
	case 6: // Inbox
		if s.data != nil && s.data.Inbox != nil {
			for i, it := range s.data.Inbox.List("", "") {
				if i >= 12 {
					break
				}
				it := it
				out = append(out, exploreActionItem{
					key:      "ibx:" + it.ID,
					category: "inbox",
					title:    it.Title,
					sub:      oneLine(it.Body, 100),
					badge:    s.tr("收件箱", "Inbox"),
					seed:     theme.SeedTerracotta,
					icon:     lucide.Inbox(),
					run: func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						if inConsole {
							viewsExt(s).inboxExpandedID = it.ID
							s.consoleSwitchView(cViewInbox)
							return
						}
						if f := s.openFragment("builtin:inbox", nil, "explore"); f != nil {
							s.openSidecar(f, "inbox_item", it.ID)
						}
					},
				})
			}
		}
	}
	return out
}

func (s *Shell) exploreEmptyCategoryBody(tab int) {
	items := s.collectExploreCategoryBrowse(tab)
	titles := map[int]string{
		7: s.tr("全部设置", "All Settings"),
		2: s.tr("最近对话与工作台会话", "Recent Chats & Workbenches"),
		3: s.tr("笔记 · 待办 · 日程", "Notes, Todos & Calendar"),
		4: s.tr("项目与成果库", "Projects & Artifacts"),
		5: s.tr("工作区文件（输入文件名可搜全盘 Spotlight）", "Workspace Files (type a name to search Mac)"),
		6: s.tr("收件箱", "Inbox"),
	}
	title := titles[tab]
	if len(items) == 0 {
		emptyHint := s.tr("当前分类暂无内容，可直接输入关键词搜索。", "No items in this category yet. Type keywords to search.")
		if tab == 5 {
			emptyHint = s.tr("输入 2 个以上字符即可通过本机 Spotlight 检索 Mac 文件。", "Type 2+ characters to search local Mac files via Spotlight.")
		}
		ui.Column().Key(fmt.Sprintf("exp-cat-empty-%d", tab)).Style(
			style.Padding(22, 16), style.Radius(16), style.Gap(6), style.Align(style.Center),
			style.Background(theme.SurfaceLowest),
		).Children(func() {
			ui.Text(title).Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(emptyHint).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		})
		return
	}
	ui.Column().Key(fmt.Sprintf("exp-cat-%d", tab)).Style(style.Gap(6)).Children(func() {
		ui.Text(fmt.Sprintf("%s (%d)", title, len(items))).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
		for idx, it := range items {
			it := it
			selected := idx == s.explore.sel
			sp := theme.Seed(it.seed)
			bg := theme.SurfaceLowest
			if selected {
				bg = theme.SecContainer
			}
			ui.Row().Key("exp-cat-it-"+it.key).Style(
				style.Padding(9, 12), style.Radius(14), style.Gap(10), style.Align(style.Center),
				style.Background(bg),
				style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(it.title).Children(func() {
				kit.CloverIcon("exp-cat-ico-"+it.key, sp, it.icon, 26)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(it.title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						statusPill(it.badge, theme.SurfaceContainer, theme.Ink2)
					})
					if it.sub != "" {
						ui.Text(it.sub).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true))
					}
				})
				if it.category == "setting" {
					if it.getBool != nil && it.setBool != nil {
						cur := it.getBool()
						s.consoleToggleSwitch("exp-csw-"+it.key, it.title, cur, func() {
							it.setBool(!cur)
						})
					}
					mini("exp-cloc-"+it.key, s.tr("定位 →", "Locate →")).OnClick(it.run)
				}
			}).OnClick(it.run)
		}
	})
}

func (s *Shell) exploreEmptyBody() {
	slate := theme.Seed(theme.SeedSlate)
	pinned := s.settings.get().PinnedApps

	// Pinned-on-ball strip (if any).
	if len(pinned) > 0 {
		ui.Column().Key("exp-pinned").Style(style.Gap(7)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Icon(lucide.Pin()).Style(style.FontSize(12), style.TextColor(slate.Primary))
				ui.Text(s.tr("已固定到悬浮球（最多 3 个）", "Pinned to Floating Ball (max 3)")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
			})
			ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
				catalog := s.exploreAppCatalog()
				for _, pid := range pinned {
					pid := pid
					title := pid
					for _, ap := range catalog {
						if ap.ID == pid {
							title = ap.Title
							break
						}
					}
					ui.Row().Key("pin-chip-"+pid).Style(
						style.Padding(5, 8, 5, 10), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Background(theme.SecContainer),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(title).Children(func() {
						ui.Text(title).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.NoWrap(true))
						ui.Box().Key("unpin-"+pid).Style(style.Width(18), style.Height(18), style.Radius(9), style.Hover(style.Background(theme.SurfaceHigh))).Role(ui.RoleButton).Label("Unpin "+title).Children(func() {
							ui.Icon(lucide.X()).Style(style.FontSize(10), style.TextColor(theme.OnSecContainer), style.Margin(style.AutoMargin))
						}).OnClick(func() {
							s.settings.togglePinnedApp(pid)
							s.toast(s.tr("已取消悬浮球固定：", "Unpinned: ") + title)
							s.invalidate()
						})
					}).OnClick(func() {
						s.openExploreApp(pid)
					})
				}
			})
		})
	}

	// Curated "Try it" starter playbooks (calm Quiet M3E outlined pills).
	if s.explore.tab == 0 || s.explore.tab == 1 {
		ui.Column().Key("exp-try").Style(style.Gap(7)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Icon(lucide.Sparkles()).Style(style.FontSize(12), style.TextColor(slate.Primary))
				ui.Text(s.tr("一句话试试看 · 点击直接交给助理", "Try asking Agent Lite")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
			})
			ui.Row().Style(style.Gap(7), style.Wrap(true)).Children(func() {
				for i, pb := range s.explorePlaybooks() {
					pb := pb
					ui.Row().Key(fmt.Sprintf("try-%d", i)).Group().Style(
						style.Padding(6, 12, 6, 10), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
						style.Hover(style.Background(theme.SecContainer), style.BorderColor(slate.Primary.Alpha(0.28))),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(pb.Title).Tooltip(pb.Prompt).Children(func() {
						ui.Text(pb.Tag).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(slate.Primary), style.NoWrap(true))
						ui.Text(pb.Title).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.GroupHover(style.TextColor(theme.OnSecContainer)), style.NoWrap(true))
					}).OnClick(func() {
						s.runExploreInChat(pb.Prompt)
					})
				}
			})
		})

		ui.Column().Key("exp-starter-packs").Style(style.Gap(7)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Icon(lucide.PackageCheck()).Style(style.FontSize(12), style.TextColor(slate.Primary))
				ui.Text(s.tr("一键场景包 · 自动配好专职 Bot 与 0 Token 动态巡检", "One-Click Starter Packs · Bots + 0-Token Feeds")).
					Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
			})
			ui.Row().Style(style.Gap(7), style.Wrap(true)).Children(func() {
				for _, pk := range s.StarterPacks() {
					pk := pk
					installed := s.IsStarterPackInstalled(pk.ID)
					sp := theme.Seed(pk.Seed)
					bg := theme.SurfaceLowest
					bd := theme.Outline
					if installed {
						bg = theme.OkBg
						bd = theme.OkFg.Alpha(0.25)
					}
					ui.Row().Key("exp-pack-" + pk.ID).Group().Style(
						style.Padding(6, 12, 6, 10), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Background(bg), style.BorderWidth(1), style.BorderColor(bd),
						style.Hover(style.Background(theme.SecContainer), style.BorderColor(sp.Primary.Alpha(0.32))),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(pk.Title).Tooltip(pk.Summary).Children(func() {
						tagTxt := pk.Tag
						if installed {
							tagTxt = s.tr("已启用", "Active")
						}
						ui.Text(tagTxt).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(sp.Primary), style.NoWrap(true))
						ui.Text(pk.Title).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.GroupHover(style.TextColor(theme.OnSecContainer)), style.NoWrap(true))
					}).OnClick(func() {
						inConsole := s.IsConsoleVisible()
						s.hideExplore()
						s.applyStarterPackFromUI(pk.ID)
						if inConsole {
							s.consoleSwitchView(cViewFeed)
						}
					})
				}
			})
		})
	}

	// 4 Scenario-Grouped App Launcher Grids.
	groups := []struct {
		key   string
		title string
	}{
		{"daily", s.tr("日常效率", "Daily Productivity")},
		{"ai", s.tr("AI 协作与自动化", "AI Collaboration & Automation")},
		{"knowledge", s.tr("知识与成果", "Knowledge & Artifacts")},
		{"system", s.tr("本机与系统", "Mac & System")},
	}
	catalog := s.exploreAppCatalog()
	for _, g := range groups {
		var list []exploreAppEntry
		for _, ap := range catalog {
			if ap.Group == g.key {
				list = append(list, ap)
			}
		}
		if len(list) == 0 {
			continue
		}
		ui.Column().Key("exp-grp-"+g.key).Style(style.Gap(8)).Children(func() {
			ui.Text(g.title).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3), style.LetterSpacing(0.3))
			for i := 0; i < len(list); i += 2 {
				ui.Row().Key(fmt.Sprintf("eg-%s-%d", g.key, i)).Style(style.Gap(8)).Children(func() {
					s.exploreAppTile(list[i])
					if i+1 < len(list) {
						s.exploreAppTile(list[i+1])
					} else {
						ui.Box().Style(style.Grow(1), style.MinWidth(0))
					}
				})
			}
		})
	}
}

func (s *Shell) exploreAppTile(ap exploreAppEntry) {
	sp := theme.Seed(ap.Seed)
	slate := theme.Seed(theme.SeedSlate)
	isPinned := s.settings != nil && s.settings.isAppPinned(ap.ID)
	ui.Row().Key("app-tile-"+ap.ID).Style(
		style.Grow(1), style.MinWidth(0), style.Padding(10, 10, 10, 12), style.Radius(16), style.Gap(10), style.Align(style.Center),
		style.Background(theme.SurfaceLowest),
		style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(ap.Title).Children(func() {
		kit.CloverIcon("ap-ico-"+ap.ID, sp, s.appIcon(ap.ID), 28)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(ap.Title).Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			ui.Text(ap.Sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
		})
		floatTip := s.tr("浮卡打开", "Pop Out")
		ui.Box().Key("tile-float-"+ap.ID).Style(
			style.Width(26), style.Height(26), style.Radius(13), style.Background(theme.SurfaceLow),
			style.NoShrink(true),
			style.Hover(style.Background(theme.SecContainer)),
		).Role(ui.RoleButton).Label(ap.Title + " " + floatTip).Tooltip(s.tr("作为桌面浮卡独立打开", "Open as floating card")).Children(func() {
			ui.Icon(lucide.ExternalLink()).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			s.openExploreAppFloating(ap.ID)
		})
		pinBg, pinFg := theme.SurfaceLow, theme.Ink3
		pinIcon := lucide.Pin()
		pinTip := s.tr("固定到悬浮球", "Pin to floating ball")
		if isPinned {
			pinBg, pinFg = theme.SecContainer, slate.Primary
			pinTip = s.tr("已固定到悬浮球（点击取消）", "Pinned to ball (click to unpin)")
		}
		ui.Box().Key("tile-pin-"+ap.ID).Style(
			style.Width(26), style.Height(26), style.Radius(13), style.Background(pinBg),
			style.NoShrink(true),
			style.Hover(style.Background(theme.SecContainer)),
		).Role(ui.RoleButton).Label(pinTip).Tooltip(pinTip).Children(func() {
			ui.Icon(pinIcon).Style(style.FontSize(12), style.TextColor(pinFg), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			nowPinned := s.settings.togglePinnedApp(ap.ID)
			if nowPinned {
				s.toast(s.tr("已固定到悬浮球：", "Pinned to ball: ") + ap.Title)
			} else {
				s.toast(s.tr("已取消悬浮球固定：", "Unpinned: ") + ap.Title)
			}
			s.invalidate()
		})
	}).OnClick(func() {
		s.openExploreApp(ap.ID)
	})
}

func (s *Shell) exploreResultsBody(query string, items []exploreActionItem) {
	slate := theme.Seed(theme.SeedSlate)

	// Collect non-app, non-setting references for the top Agent Lite Q&A card.
	var refs []exploreActionItem
	hasSettings := false
	for _, it := range items {
		if it.category == "setting" {
			hasSettings = true
			continue
		}
		if it.category != "app" && it.category != "playbook" && it.category != "recall" {
			refs = append(refs, it)
		}
	}

	// 0. If canonical Settings match, show them FIRST right above AI Q&A so searching
	// "MCP", "晚报", "剪贴板" feels instantaneous with zero scrolling.
	renderSection := func(cats []string, title string) {
		var secItems []struct {
			idx int
			it  exploreActionItem
		}
		for idx, it := range items {
			if slices.Contains(cats, it.category) {
				secItems = append(secItems, struct {
					idx int
					it  exploreActionItem
				}{idx: idx, it: it})
			}
		}
		if len(secItems) == 0 {
			return
		}
		ui.Column().Key("exp-sec-"+cats[0]).Style(style.Gap(6)).Children(func() {
			ui.Text(fmt.Sprintf("%s (%d)", title, len(secItems))).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
			for _, entry := range secItems {
				it := entry.it
				selected := entry.idx == s.explore.sel
				sp := theme.Seed(it.seed)
				bg := theme.SurfaceLowest
				if selected {
					bg = theme.SecContainer
				}
				ui.Row().Key("exp-it-"+it.key).Style(
					style.Padding(9, 12), style.Radius(14), style.Gap(10), style.Align(style.Center),
					style.Background(bg),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(it.title).Children(func() {
					kit.CloverIcon("exp-it-ico-"+it.key, sp, it.icon, 26)
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Text(it.title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
							statusPill(it.badge, theme.SurfaceContainer, theme.Ink2)
						})
						if it.sub != "" {
							ui.Text(it.sub).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true))
						}
					})
					if it.category == "setting" {
						if it.getBool != nil && it.setBool != nil {
							cur := it.getBool()
							s.consoleToggleSwitch("exp-sw-"+it.key, it.title, cur, func() {
								it.setBool(!cur)
							})
						}
						mini("exp-loc-"+it.key, s.tr("定位 →", "Locate →")).OnClick(it.run)
					} else if it.appID != "" {
						appID := it.appID
						mini("exp-rfloat-"+appID, s.tr("浮卡打开", "Pop Out")).
							Tooltip(s.tr("作为桌面悬浮卡片独立打开 (⌥↵)", "Open as floating card (⌥↵)")).
							OnClick(func() {
								s.openExploreAppFloating(appID)
							})
						pinned := s.settings != nil && s.settings.isAppPinned(appID)
						lbl := s.tr("固定", "Pin")
						if pinned {
							lbl = s.tr("已固定", "Pinned")
						}
						mini("exp-rpin-"+appID, lbl).OnClick(func() {
							s.settings.togglePinnedApp(appID)
							s.invalidate()
						})
					} else if it.filePath != "" {
						fp := it.filePath
						mini("exp-fread-"+it.key, s.tr("让助理读", "Ask Agent")).OnClick(func() {
							s.runExploreInChat(fmt.Sprintf(s.tr("请帮我读取并总结这个本地文件：%s", "Please read and summarize this local file: %s"), fp))
						})
					}
				}).OnClick(it.run)
			}
		})
	}

	renderSection([]string{"recall"}, s.tr("返回已打开的卡片", "Return to open cards"))
	if hasSettings {
		renderSection([]string{"setting"}, s.tr("设置", "Settings"))
	}

	// 1. Top Quiet M3E "Agent Lite 探索问答" Card (hidden when user is strictly browsing Settings tab or query only hit settings)
	if (s.explore.tab == 0 && (!hasSettings || len(refs) > 0)) || s.explore.aiLoading || s.explore.aiAnswer != "" {
		ui.Column().Key("exp-ai-card").Style(
			style.Padding(13, 15), style.Radius(18), style.Gap(10),
			style.Background(theme.SurfaceLowest),
		).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Width(26), style.Height(26), style.Radius(13), style.Background(theme.SecContainer), style.NoShrink(true)).Children(func() {
					ui.Icon(lucide.Sparkles()).Style(style.FontSize(13), style.TextColor(slate.Primary), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.tr("Agent Lite 探索问答", "Agent Lite Instant Answer")).Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					refSub := s.tr("回车或点击右侧按钮，结合本机记录即时回答", "Press Enter to synthesize an instant answer from local context")
					if i := s.explore.sel; i >= 0 && i < len(items) && items[i].category == "recall" {
						refSub = s.tr("回车返回选中卡片，点击「综合回答」提问", "Enter returns to the card. Click Synthesize to ask.")
					} else if len(refs) > 0 {
						refSub = fmt.Sprintf(s.tr("已检索到 %d 条相关本机参考资料", "Found %d local references"), len(refs))
					}
					ui.Text(refSub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				if !s.explore.aiLoading && (s.explore.aiAnswer == "" || s.explore.aiQuery != query) {
					btnEl(s.tr("综合回答", "Synthesize"), btnPrimary, true).Key("exp-ai-run").OnClick(func() {
						s.triggerExploreAIAnswer(query, items)
					})
				}
				mini("exp-ai-chat", s.tr("在 Chat 中深入 ↗", "Ask in Chat ↗")).OnClick(func() {
					s.runExploreInChat(query)
				})
			})

			if s.explore.aiLoading {
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Text(s.tr("正在综合本机资料为你整理答案…", "Synthesizing answer from local references…")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(slate.Primary))
					kit.WavyProgress("exp-ai-wave", slate, 1, s.panel != nil, s.liteNow())
				})
			} else if s.explore.aiErr != "" {
				ui.Text(s.tr("速答暂不可用：", "Quick answer unavailable: ")+s.explore.aiErr).Style(style.FontSize(11.5), style.TextColor(theme.TomatoD))
			} else if s.explore.aiAnswer != "" && s.explore.aiQuery == query {
				ui.Box().Style(style.Padding(10, 12), style.Radius(14), style.Background(theme.SurfaceLow)).Children(func() {
					ui.Text(s.explore.aiAnswer).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.LineHeight(1.6)).Selectable()
				})
				if len(s.explore.aiFollowUps) > 0 {
					ui.Column().Style(style.Gap(5)).Children(func() {
						for i, fq := range s.explore.aiFollowUps {
							fq := fq
							ui.Row().Key(fmt.Sprintf("exp-fq-%d", i)).Style(
								style.Padding(6, 10), style.Radius(12), style.Gap(7), style.Align(style.Center),
								style.Background(theme.SurfaceLow),
								style.Hover(style.Background(theme.SecContainer)), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(fq).Children(func() {
								ui.Icon(lucide.Search()).Style(style.FontSize(11), style.TextColor(slate.Primary), style.NoShrink(true))
								ui.Text(fq).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
								ui.Icon(lucide.ChevronRight()).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
							}).OnClick(func() {
								s.runExploreInChat(fq)
							})
						}
					})
				}
			}

			// Compact numbered reference strip (clickable, Slate primaryContainer pills).
			if len(refs) > 0 {
				maxRefs := min(3, len(refs))
				ui.Column().Style(style.Gap(4)).Children(func() {
					for i := 0; i < maxRefs; i++ {
						r := refs[i]
						ui.Row().Key(fmt.Sprintf("exp-ref-%d-%s", i, r.key)).Style(
							style.Padding(5, 9), style.Radius(10), style.Gap(7), style.Align(style.Center),
							style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(r.title).Children(func() {
							ui.Box().Style(style.Width(18), style.Height(18), style.Radius(9), style.Background(slate.Container), style.NoShrink(true)).Children(func() {
								ui.Text(fmt.Sprint(i + 1)).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(slate.OnContainer), style.Margin(style.AutoMargin))
							})
							ui.Text(r.badge).Style(style.FontSize(10), style.FontWeight(500), style.TextColor(theme.Ink3), style.NoWrap(true))
							ui.Text(r.title).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						}).OnClick(r.run)
					}
				})
			}
		})
	}

	// 2. Local File search loading hint
	if s.explore.fileLoading && (s.explore.tab == 0 || s.explore.tab == 5) {
		fine(s.tr("正在通过本机 Spotlight 索引检索文件…", "Searching local Mac files via Spotlight index…"))
	}

	// 3. Grouped Instant Local Search Results
	if len(items) == 0 && !s.explore.fileLoading {
		ui.Column().Style(
			style.Padding(18), style.Radius(16), style.Gap(6), style.Align(style.Center),
			style.Background(theme.SurfaceLowest),
		).Children(func() {
			ui.Text(s.tr("本地暂未直接命中「"+query+"」", "No direct local match for "+query)).Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr("按回车或点上方按钮，直接让 Agent Lite 帮你联网搜索或综合回答。", "Press Enter to let Agent Lite answer or search the web for you.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		})
		return
	}

	sections := []struct {
		cats  []string
		title string
	}{
		{[]string{"app", "playbook"}, s.tr("应用与玩法", "Apps & Playbooks")},
		{[]string{"chat"}, s.tr("历史聊天记录", "Chat History")},
		{[]string{"personal"}, s.tr("笔记 · 待办 · 日程 · 提醒", "Personal Data")},
		{[]string{"project"}, s.tr("项目 · 知识库 · 成果", "Projects, Wiki & Artifacts")},
		{[]string{"inbox"}, s.tr("收件箱", "Inbox")},
		{[]string{"file"}, s.tr("本机文件", "Local Mac Files")},
	}

	for _, sec := range sections {
		renderSection(sec.cats, sec.title)
	}
}
