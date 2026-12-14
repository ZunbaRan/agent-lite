package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/plugin"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// splashLink is a whisper-quiet borderless quick-entry link shown below the
// splash screen's primary pill CTA. Clicking it opens the functional Card 2
// and immediately dismisses this transient Card 1 splash so it never lingers
// on the desktop.
type splashLink struct {
	Label      string
	TargetView string
	Params     map[string]string
}

type splashSpec struct {
	AppID        string
	Title        string
	Kicker       string
	Headline     string
	Subtitle     string
	HeroNum      string
	HeroCaption  string
	ArtKind      string // "ring"|"sun"|"calendar"|"check"|"note"|"ripple"|"dial"|"stack"|"braces"|"deck"|"orb"|"nodes"|"grid"|"star"|"tiles"|"pyramid"|"orbit"|"wave"|"switches"|"shield"
	Seed         string
	IconName     string
	CTALabel     string
	TargetView   string
	TargetParams map[string]string
	Links        []splashLink
}

// appLandingPagesEnabled controls whether manual app launches open the Card 1
// Splash Landing Page ("splash:*" / manifest.splash_view) before entering the
// app's functional primary_view.
//
// Turned OFF for now so manual clicks from Petals, Explore, and App Catalog
// land directly on each app's functional view (todo:list, calendar:view,
// disk:analyzer, etc.). All splash specs, artwork, and rendering code below
// are kept completely intact so landing pages can be re-enabled anytime by
// switching this flag back to true.
const appLandingPagesEnabled = false

// splashIDFor maps a plugin ID or primary functional view ID to its Card 1
// Splash Landing Page ID. Returns "" when app landing pages are disabled or
// if viewOrID is not a splash-backed app.
func (s *Shell) splashIDFor(viewOrID string) string {
	if !appLandingPagesEnabled {
		return ""
	}
	key := strings.TrimSpace(viewOrID)
	if key == "" {
		return ""
	}
	if strings.HasPrefix(key, "splash:") {
		return key
	}
	// External custom L2/L3 plugin: honor declared SplashView first, else generic splash:<id>.
	if s.plugins != nil {
		if p, ok := s.plugins.Get(key); ok && !p.Builtin {
			if p.Manifest.SplashView != "" {
				return p.Manifest.SplashView
			}
			return "splash:" + p.Manifest.ID
		}
		if p, ok := s.plugins.ByView(key); ok && !p.Builtin {
			if p.Manifest.SplashView != "" {
				return p.Manifest.SplashView
			}
			return "splash:" + p.Manifest.ID
		}
	}
	switch strings.ToLower(key) {
	case "mac-pulse", "disk:analyzer":
		return "splash:mac-pulse"
	case "today", "today:brief":
		return "splash:today"
	case "calendar", "calendar:view":
		return "splash:calendar"
	case "todo", "todo:list":
		return "splash:todo"
	case "note", "note:list":
		return "splash:note"
	case "reminder", "reminder:list":
		return "splash:reminder"
	case "timer", "timer:list":
		return "splash:timer"
	case "clip", "clip:history":
		return "splash:clip"
	case "snippet", "snippet:list":
		return "splash:snippet"
	case "artifacts", "builtin:artifacts":
		return "splash:artifacts"
	case "ideas", "builtin:ideas":
		return "splash:ideas"
	case "connectors", "builtin:connectors":
		return "splash:connectors"
	case "mcp-manager", "mcp", "builtin:mcp":
		return "splash:mcp-manager"
	case "skills-manager", "skills", "builtin:skills":
		return "splash:skills-manager"
	case "apps", "builtin:apps":
		return "splash:apps"
	case "rules", "builtin:rules":
		return "splash:rules"
	case "bg-tasks", "tasks", "builtin:tasks":
		return "splash:bg-tasks"
	case "trace", "builtin:trace":
		return "splash:trace"
	case "settings", "builtin:settings":
		return "splash:settings"
	case "permissions", "builtin:permissions":
		return "splash:permissions"
	case "inbox", "builtin:inbox":
		return "splash:inbox"
	case "a2a", "builtin:a2a":
		return "splash:a2a"
	}
	return ""
}

// primaryViewFor resolves an app/plugin ID (or splash:* ID) directly to its
// functional primary_view ID so openAppManual bypasses Card 1 cleanly when
// appLandingPagesEnabled is false.
func (s *Shell) primaryViewFor(viewOrID string) string {
	key := strings.TrimSpace(viewOrID)
	if key == "" {
		return ""
	}
	if strings.HasPrefix(key, "splash:") {
		if spec, ok := s.splashSpecFor(key); ok && spec.TargetView != "" {
			return spec.TargetView
		}
		key = strings.TrimPrefix(key, "splash:")
	}
	if s.plugins != nil {
		if p, ok := s.plugins.Get(key); ok && p.Manifest.PrimaryView != "" {
			return p.Manifest.PrimaryView
		}
		if p, ok := s.plugins.ByView(key); ok {
			if !p.Builtin && p.Manifest.SplashView == key && p.Manifest.PrimaryView != "" {
				return p.Manifest.PrimaryView
			}
			return key
		}
	}
	switch strings.ToLower(key) {
	case "mac-pulse":
		return "disk:analyzer"
	case "today":
		return "today:brief"
	case "calendar":
		return "calendar:view"
	case "todo":
		return "todo:list"
	case "note":
		return "note:list"
	case "reminder":
		return "reminder:list"
	case "timer":
		return "timer:list"
	case "clip":
		return "clip:history"
	case "snippet":
		return "snippet:list"
	case "artifacts":
		return "builtin:artifacts"
	case "ideas":
		return "builtin:ideas"
	case "connectors":
		return "builtin:connectors"
	case "mcp-manager", "mcp":
		return "builtin:mcp"
	case "skills-manager", "skills":
		return "builtin:skills"
	case "apps":
		return "builtin:apps"
	case "rules":
		return "builtin:rules"
	case "bg-tasks", "tasks":
		return "builtin:tasks"
	case "trace":
		return "builtin:trace"
	case "settings":
		return "builtin:settings"
	case "permissions":
		return "builtin:permissions"
	case "inbox":
		return "builtin:inbox"
	case "a2a":
		return "builtin:a2a"
	}
	return key
}

// openAppManual opens Card 1 (the Splash Landing Page) when
// appLandingPagesEnabled is true, or lands straight on the app's functional
// primary_view when landing pages are disabled. Functional/intent invocations
// call openFragment directly.
func (s *Shell) openAppManual(viewOrID, by string) *fragment {
	if sid := s.splashIDFor(viewOrID); sid != "" {
		return s.openFragment(sid, nil, by)
	}
	return s.openFragment(s.primaryViewFor(viewOrID), nil, by)
}

func isSplashID(id string) bool {
	return strings.HasPrefix(id, "splash:")
}

func (f *fragment) isSplashCard() bool {
	if isSplashID(f.id) {
		return true
	}
	if f.s != nil && f.s.plugins != nil {
		if p, ok := f.s.plugins.ByView(f.id); ok && !p.Builtin && p.Manifest.SplashView == f.id {
			return true
		}
	}
	return false
}

func (s *Shell) splashSpecFor(splashID string) (splashSpec, bool) {
	appID := strings.TrimPrefix(splashID, "splash:")
	now := s.data.Now()

	switch appID {
	case "mac-pulse":
		freeStr := "—"
		pctStr := ""
		if total, free, ok := diskVolumeUsage("/"); ok && total > 0 {
			freeStr = fmt.Sprintf("%.0f GB", float64(free)/(1024*1024*1024))
			usedPct := int(float64(total-free) * 100 / float64(total))
			pctStr = fmt.Sprintf(s.tr("已用 %d%% · 本机磁盘实时体检", "%d%% used · live Mac storage check"), usedPct)
		} else {
			pctStr = s.tr("分析磁盘空间占用与当前工作焦点", "Analyze Mac storage and live work radar")
		}
		return splashSpec{
			AppID: appID, Title: s.tr("磁盘体检", "Mac Pulse"), Kicker: "MAC STORAGE & RADAR",
			Headline: s.tr("空间清晰，状态一目了然", "Clear space, calm Mac"),
			Subtitle: pctStr, HeroNum: freeStr, HeroCaption: "FREE",
			ArtKind: "ring", Seed: theme.SeedTeal, IconName: "hard-drive",
			CTALabel: s.tr("进入空间全景", "Open Storage Radar"), TargetView: "disk:analyzer",
			Links: []splashLink{
				{Label: s.tr("占用排行", "Top Items"), TargetView: "disk:analyzer", Params: map[string]string{"tab": "1"}},
				{Label: s.tr("工作雷达", "Work Radar"), TargetView: "disk:analyzer", Params: map[string]string{"tab": "2"}},
			},
		}, true

	case "today":
		todayTodos := len(s.data.Todos.List(apps.FilterToday))
		todayEvs := 0
		if s.data.Calendar != nil {
			ds := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			todayEvs = len(s.data.Calendar.InRange(ds, ds.Add(24*time.Hour)))
		}
		return splashSpec{
			AppID: appID, Title: s.tr("今日概览", "Today"), Kicker: strings.ToUpper(now.Format("Jan 02 · Mon")),
			Headline: s.tr("今天，聚焦最重要的小事", "Focus on what matters today"),
			Subtitle: fmt.Sprintf(s.tr("%d 场日程 · %d 项今日待办", "%d events · %d todos for today"), todayEvs, todayTodos),
			HeroNum:  now.Format("02"), HeroCaption: strings.ToUpper(now.Format("Jan")),
			ArtKind: "sun", Seed: theme.SeedTeal, IconName: "sun",
			CTALabel: s.tr("展开今日简报", "Open Today Brief"), TargetView: "today:brief",
			Links: []splashLink{
				{Label: s.tr("晚间回顾", "Evening Review"), TargetView: "today:brief", Params: map[string]string{"mode": "review"}},
			},
		}, true

	case "calendar":
		dayCount := 0
		if s.data.Calendar != nil {
			ds := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			dayCount = len(s.data.Calendar.InRange(ds, ds.Add(24*time.Hour)))
		}
		sub := s.tr("月历、甘特图与待办提醒双向联动", "Monthly grid, Gantt timeline & linked items")
		if dayCount > 0 {
			sub = fmt.Sprintf(s.tr("今天共有 %d 项日程安排", "%d scheduled events today"), dayCount)
		}
		return splashSpec{
			AppID: appID, Title: s.tr("日程", "Calendar"), Kicker: strings.ToUpper(now.Format("2006 · January")),
			Headline: s.tr("时间有节奏，安排不遗漏", "Your schedule, calmly laid out"),
			Subtitle: sub, HeroNum: now.Format("02"), HeroCaption: strings.ToUpper(now.Format("Mon")),
			ArtKind: "calendar", Seed: theme.SeedIris, IconName: "calendar",
			CTALabel: s.tr("打开月历表", "Open Calendar"), TargetView: "calendar:view",
			Links: []splashLink{
				{Label: s.tr("甘特图 ↗", "Gantt ↗"), TargetView: "calendar:gantt"},
				{Label: s.tr("待办", "Todos"), TargetView: "todo:list"},
			},
		}, true

	case "todo":
		openN := len(s.data.Todos.List(apps.FilterOpen))
		doneN := len(s.data.Todos.List(apps.FilterDone))
		hl := s.tr("把想做的事，一件件勾掉", "Clear your mind, one task at a time")
		if openN > 0 {
			hl = fmt.Sprintf(s.tr("还有 %d 件小事等你勾掉", "%d open tasks waiting"), openN)
		}
		return splashSpec{
			AppID: appID, Title: s.tr("待办", "Todos"), Kicker: "FOCUS LIST",
			Headline: hl,
			Subtitle: fmt.Sprintf(s.tr("已完成 %d 项 · 支持与日程双向关联", "%d completed · linked with Calendar"), doneN),
			HeroNum:  fmt.Sprintf("%d", openN), HeroCaption: "OPEN",
			ArtKind: "check", Seed: theme.SeedTerracotta, IconName: "circle-check",
			CTALabel: s.tr("进入待办清单", "Open Todos"), TargetView: "todo:list",
			Links: []splashLink{
				{Label: s.tr("今日焦点", "Today"), TargetView: "todo:list", Params: map[string]string{"filter": "today"}},
				{Label: s.tr("日程", "Calendar"), TargetView: "calendar:view"},
			},
		}, true

	case "note":
		nCount := len(s.data.Notes.Recent("", 0))
		return splashSpec{
			AppID: appID, Title: s.tr("笔记", "Notes"), Kicker: fmt.Sprintf("%d NOTES", nCount),
			Headline: s.tr("灵光一闪，安静落纸", "Quiet space for quick thoughts"),
			Subtitle: fmt.Sprintf(s.tr("已收好 %d 篇笔记，点击任意条目独立展开详情", "%d notes saved · opens details in a separate card"), nCount),
			HeroNum:  fmt.Sprintf("%d", nCount), HeroCaption: "NOTES",
			ArtKind: "note", Seed: theme.SeedOchre, IconName: "file-text",
			CTALabel: s.tr("打开全部笔记", "Open Notes"), TargetView: "note:list",
		}, true

	case "reminder":
		remList := s.data.Reminders.All()
		sub := s.tr("到点轻声提示，支持一键推迟与日程联动", "Gentle desktop alerts with quick snooze")
		heroNum := fmt.Sprintf("%d", len(remList))
		heroCap := "UPCOMING"
		if len(remList) > 0 {
			heroNum = remList[0].At.Format("15:04")
			heroCap = "NEXT"
			sub = fmt.Sprintf(s.tr("下一条：%s", "Next: %s"), apps.Shorten(remList[0].Text, 24))
		}
		return splashSpec{
			AppID: appID, Title: s.tr("提醒", "Reminders"), Kicker: "GENTLE ALERTS",
			Headline: s.tr("重要的事，到点轻声叫你", "Never miss the right moment"),
			Subtitle: sub, HeroNum: heroNum, HeroCaption: heroCap,
			ArtKind: "ripple", Seed: theme.SeedIris, IconName: "bell",
			CTALabel: s.tr("查看全部提醒", "Open Reminders"), TargetView: "reminder:list",
		}, true

	case "timer":
		running := s.data.Timers.Running()
		hl := s.tr("进入 25 分钟安静时间", "Step into 25 quiet minutes")
		hero := "25:00"
		if len(running) > 0 {
			hl = fmt.Sprintf(s.tr("%d 个计时正在运行", "%d timer running now"), len(running))
			rem := running[0].Remaining(now)
			if rem < 0 {
				rem = 0
			}
			sec := int(rem.Seconds())
			hero = fmt.Sprintf("%02d:%02d", sec/60, sec%60)
		}
		return splashSpec{
			AppID: appID, Title: s.tr("专注计时", "Timers"), Kicker: "DEEP WORK",
			Headline: hl,
			Subtitle: s.tr("番茄专注与倒计时，结束轻提醒不打扰", "Pomodoro focus & countdowns without noise"),
			HeroNum:  hero, HeroCaption: "FOCUS",
			ArtKind: "dial", Seed: theme.SeedTerracotta, IconName: "timer",
			CTALabel: s.tr("打开专注计时", "Open Timers"), TargetView: "timer:list",
		}, true

	case "clip":
		clipN := len(s.data.Clips.Search("", "", 0))
		return splashSpec{
			AppID: appID, Title: s.tr("剪贴板", "Clipboard"), Kicker: "LOCAL ONLY · PRIVATE",
			Headline: s.tr("只留在本机，从不上传", "Local history, never sent to AI"),
			Subtitle: fmt.Sprintf(s.tr("私密收好最近 %d 条文字、链接与截图", "%d private items stored locally"), clipN),
			HeroNum:  fmt.Sprintf("%d", clipN), HeroCaption: "ITEMS",
			ArtKind: "stack", Seed: theme.SeedRose, IconName: "clipboard-list",
			CTALabel: s.tr("翻看剪贴历史", "Open Clipboard"), TargetView: "clip:history",
			Links: []splashLink{
				{Label: s.tr("链接", "Links"), TargetView: "clip:history", Params: map[string]string{"kind": "link"}},
				{Label: s.tr("图片", "Images"), TargetView: "clip:history", Params: map[string]string{"kind": "image"}},
				{Label: s.tr("置顶", "Pinned"), TargetView: "clip:history", Params: map[string]string{"kind": "pinned"}},
			},
		}, true

	case "snippet":
		snN := len(s.data.Snippets.List(""))
		return splashSpec{
			AppID: appID, Title: s.tr("常用片段", "Snippets"), Kicker: "REUSABLE TEMPLATES",
			Headline: s.tr("把重复的话，缩成一次轻点", "Turn repeated text into one tap"),
			Subtitle: fmt.Sprintf(s.tr("已保存 %d 个带 {变量} 的快捷模板", "%d templates with {placeholders}"), snN),
			HeroNum:  "{ }", HeroCaption: fmt.Sprintf("%d SAVED", snN),
			ArtKind: "braces", Seed: theme.SeedRose, IconName: "code",
			CTALabel: s.tr("打开模板库", "Open Snippets"), TargetView: "snippet:list",
		}, true

	case "artifacts":
		cardN := 0
		if s.data.Artifacts != nil {
			cardN = len(s.data.Artifacts.ListCards("", ""))
		}
		return splashSpec{
			AppID: appID, Title: s.tr("成果库", "Artifacts"), Kicker: "FORMAL DELIVERABLES",
			Headline: s.tr("正式作品，整洁归档", "Finished work, neatly curated"),
			Subtitle: fmt.Sprintf(s.tr("收录应用/看板、%d 张独立卡片与项目交付文件", "Apps & Boards, %d standalone cards & deliverables"), cardN),
			HeroNum:  fmt.Sprintf("%d", cardN), HeroCaption: "CARDS",
			ArtKind: "deck", Seed: theme.SeedIris, IconName: "layers",
			CTALabel: s.tr("浏览成果库", "Open Artifacts"), TargetView: "builtin:artifacts",
		}, true

	case "ideas":
		activeN := 0
		if s.data.Ideas != nil {
			activeN = len(s.data.Ideas.List(apps.IdeaActive))
		}
		hl := s.tr("安静守望，只在值得时开口", "Quietly watching, zero noise")
		sub := s.tr("每小时后台只读分析，暂无待审建议", "Hourly read-only reflection · inbox quiet")
		if activeN > 0 {
			sub = fmt.Sprintf(s.tr("沉淀了 %d 条高价值建议等你过目", "%d high-signal suggestions waiting"), activeN)
		}
		return splashSpec{
			AppID: appID, Title: s.tr("主动洞察 · Ideas", "Ideas"), Kicker: "QUIET REFLECTION",
			Headline: hl, Subtitle: sub,
			HeroNum:  fmt.Sprintf("%d", activeN), HeroCaption: "IDEAS",
			ArtKind: "orb", Seed: theme.SeedOchre, IconName: "lightbulb",
			CTALabel: s.tr("查看洞察箱", "Open Ideas"), TargetView: "builtin:ideas",
		}, true

	case "connectors":
		connN := 0
		if s.connStore != nil {
			for _, c := range s.connStore.List() {
				if c.Status != sysmgr.ConnDisconnected {
					connN++
				}
			}
		}
		return splashSpec{
			AppID: appID, Title: s.tr("连接器 · Connectors", "Connectors"), Kicker: "EXTERNAL PIPELINES",
			Headline: fmt.Sprintf(s.tr("%d 条外部通道，只读守门", "%d pipelines · read-only first"), connN),
			Subtitle: s.tr("兼容标准 Plugin+MCP 外部服务，用到再连", "Just-in-time Plugin+MCP connections"),
			HeroNum:  fmt.Sprintf("%d", connN), HeroCaption: "ACTIVE",
			ArtKind: "nodes", Seed: theme.SeedTeal, IconName: "plug",
			CTALabel: s.tr("管理连接通道", "Open Connectors"), TargetView: "builtin:connectors",
		}, true

	case "mcp-manager":
		srvN := 1
		if s.mcpStore != nil {
			if list, err := s.mcpStore.List(); err == nil {
				srvN = len(list) + 1
			}
		}
		return splashSpec{
			AppID: appID, Title: s.tr("扩展工具", "MCP Servers"), Kicker: "PROTOCOL RUNTIME",
			Headline: fmt.Sprintf(s.tr("%d 个底层服务，稳定在线", "%d MCP servers online"), srvN),
			Subtitle: s.tr("管理内置与外部 MCP 协议节点与工具暴露策略", "Manage in-process & external MCP servers"),
			HeroNum:  fmt.Sprintf("%d", srvN), HeroCaption: "SERVERS",
			ArtKind: "grid", Seed: theme.SeedSlate, IconName: "plug",
			CTALabel: s.tr("检查 MCP 服务", "Open MCP Servers"), TargetView: "builtin:mcp",
		}, true

	case "skills-manager":
		skN := 0
		if s.skStore != nil {
			if list, err := s.skStore.List(); err == nil {
				skN = len(list)
			}
		}
		return splashSpec{
			AppID: appID, Title: s.tr("助理技能", "Skills"), Kicker: "ON-DEMAND CRAFT",
			Headline: fmt.Sprintf(s.tr("%d 项专长，按需唤醒", "%d skills ready on demand"), skN),
			Subtitle: s.tr("平时零上下文负担，遇到对应场景立刻出手", "Loaded only when needed · zero bloat"),
			HeroNum:  fmt.Sprintf("%d", skN), HeroCaption: "SKILLS",
			ArtKind: "star", Seed: theme.SeedIris, IconName: "sparkles",
			CTALabel: s.tr("浏览技能库", "Open Skills"), TargetView: "builtin:skills",
		}, true

	case "apps":
		appN := 0
		if s.plugins != nil {
			appN = len(s.plugins.All())
		}
		return splashSpec{
			AppID: appID, Title: s.tr("我的应用", "Apps"), Kicker: "EVERYTHING IS AN APP",
			Headline: s.tr("万物皆 App，随心组装", "Everything is a modular App"),
			Subtitle: fmt.Sprintf(s.tr("共 %d 个桌面应用就绪，随时定制你的专属应用", "%d apps installed · build custom apps anytime"), appN),
			HeroNum:  fmt.Sprintf("%d", appN), HeroCaption: "APPS",
			ArtKind: "tiles", Seed: theme.SeedTeal, IconName: "layout-grid",
			CTALabel: s.tr("进入应用中心", "Open App Center"), TargetView: "builtin:apps",
		}, true

	case "rules":
		ruleN := 0
		if s.mem != nil {
			snap := s.mem.ListRules()
			ruleN = 2 + len(snap.Optional) // Mandatory + Personal + Optional rules
		}
		return splashSpec{
			AppID: appID, Title: s.tr("三层规则中心", "Rules Center"), Kicker: "3-TIER GOVERNANCE",
			Headline: s.tr("三层边界清晰，有据可查", "Three clear tiers, full receipts"),
			Subtitle: fmt.Sprintf(s.tr("当前 %d 条生效规则 · 每次对话留存 CTX-05 回执", "%d active rules · audited with CTX-05 receipts"), ruleN),
			HeroNum:  fmt.Sprintf("%d", ruleN), HeroCaption: "RULES",
			ArtKind: "pyramid", Seed: theme.SeedSlate, IconName: "shield-check",
			CTALabel: s.tr("查看三层规则", "Open Rules Center"), TargetView: "builtin:rules",
		}, true

	case "bg-tasks":
		runN := s.runningBGCount()
		schedN := 0
		if s.data.Schedules != nil {
			schedN = len(s.data.Schedules.List(true))
		}
		hl := s.tr("后台静默值守，稳步推进", "Quiet workers running in background")
		if runN > 0 {
			hl = fmt.Sprintf(s.tr("%d 位专员正在后台推进", "%d background workers active"), runN)
		}
		return splashSpec{
			AppID: appID, Title: s.tr("后台任务", "Background Tasks"), Kicker: "ASYNC WORKERS",
			Headline: hl,
			Subtitle: fmt.Sprintf(s.tr("%d 项定时监控 · 异常自动唤醒原会话", "%d scheduled monitors · anomaly alerts on"), schedN),
			HeroNum:  fmt.Sprintf("%d", runN), HeroCaption: "RUNNING",
			ArtKind: "orbit", Seed: theme.SeedIris, IconName: "cpu",
			CTALabel: s.tr("查看任务进度", "Open Background Tasks"), TargetView: "builtin:tasks",
		}, true

	case "trace":
		turnN := len(s.trace.turns)
		return splashSpec{
			AppID: appID, Title: s.tr("执行轨迹", "Agent Trace"), Kicker: "LIVE TELEMETRY",
			Headline: s.tr("每一步思考，透明可见", "Every thought and tool, transparent"),
			Subtitle: fmt.Sprintf(s.tr("已记录 %d 轮完整调用与 Hook 轨迹", "%d turns traced with full tool details"), turnN),
			HeroNum:  fmt.Sprintf("%d", turnN), HeroCaption: "TURNS",
			ArtKind: "wave", Seed: theme.SeedIris, IconName: "activity",
			CTALabel: s.tr("打开实时时间线", "Open Trace"), TargetView: "builtin:trace",
		}, true

	case "settings":
		st := s.settings.get()
		modelLbl := st.Model
		if modelLbl == "" {
			modelLbl = "Default Model"
		}
		skin := st.Theme
		if skin == "" {
			skin = "paper"
		}
		return splashSpec{
			AppID: appID, Title: s.tr("偏好设置", "Settings"), Kicker: strings.ToUpper(skin + " · " + st.Language),
			Headline: s.tr("按你的习惯，微调一切", "Tuned gently to your style"),
			Subtitle: fmt.Sprintf(s.tr("当前模型 %s · 本地隐私优先", "Model %s · local privacy first"), apps.Shorten(modelLbl, 28)),
			HeroNum:  strings.ToUpper(st.Language), HeroCaption: strings.ToUpper(skin),
			ArtKind: "switches", Seed: theme.SeedSlate, IconName: "settings",
			CTALabel: s.tr("进入偏好设置", "Open Settings"), TargetView: "builtin:settings",
		}, true

	case "permissions":
		st := s.currentPermissions()
		granted := st.GrantedCount()
		total := 4
		hl := s.tr("本机感知与通知权限已就绪", "All Mac permissions ready")
		sub := s.tr("所有感知仅在本地运行生效，绝不外泄", "All permissions stay strictly on your Mac")
		if granted < total {
			hl = fmt.Sprintf(s.tr("再点亮 %d 项，完整解锁", "%d more to unlock full perception"), total-granted)
		}
		return splashSpec{
			AppID: appID, Title: s.tr("系统权限授权", "Mac Permissions"), Kicker: "MACOS PRIVACY",
			Headline: hl, Subtitle: sub,
			HeroNum:  fmt.Sprintf("%d / %d", granted, total), HeroCaption: "GRANTED",
			ArtKind: "shield", Seed: theme.SeedIris, IconName: "shield-check",
			CTALabel: s.tr("查看权限状态", "Open Permissions"), TargetView: "builtin:permissions",
		}, true

	case "inbox":
		pending := 0
		if s.data != nil && s.data.Inbox != nil {
			pending = s.data.Inbox.PendingCount()
		}
		hl := s.tr("收件箱很安静，暂无待拍板", "Inbox zero, all clear")
		sub := s.tr("A2A 来信、对外审批、期限草稿与未归档事项都会汇入这里", "A2A messages, approvals, deadline drafts & triage")
		if pending > 0 {
			hl = fmt.Sprintf(s.tr("%d 件事项等你拍板", "%d items waiting for you"), pending)
		}
		return splashSpec{
			AppID: appID, Title: s.tr("收件箱 · Inbox", "Inbox"), Kicker: "ACTIONABLE INBOX",
			Headline: hl, Subtitle: sub,
			HeroNum:  fmt.Sprintf("%d", pending), HeroCaption: "PENDING",
			ArtKind: "stack", Seed: theme.SeedTerracotta, IconName: "inbox",
			CTALabel: s.tr("打开收件箱", "Open Inbox"), TargetView: "builtin:inbox",
			Links: []splashLink{
				{Label: s.tr("局域网 A2A ↗", "LAN A2A ↗"), TargetView: "builtin:a2a"},
			},
		}, true

	case "a2a":
		node := s.A2ANode()
		st := node.Status()
		hl := s.tr("开启局域网 A2A，让助理互通", "Connect with teammate agents on LAN")
		sub := s.tr("手动开启后暴露身份与收发接口，扫描局域网即可直接通信", "Expose identity & message endpoints on your local network")
		heroNum := "OFF"
		heroCap := "LAN A2A"
		if st.Running {
			hl = fmt.Sprintf(s.tr("%s 在线 · %d 位局域网节点", "%s online · %d LAN peers"), st.Identity.AgentName, st.OnlinePeers)
			sub = fmt.Sprintf(s.tr("本机暴露地址：%s", "Listening on %s"), st.ListenAddr)
			heroNum = fmt.Sprintf("%d", st.OnlinePeers)
			heroCap = "PEERS"
		}
		return splashSpec{
			AppID: appID, Title: s.tr("局域网 A2A 通信", "LAN A2A"), Kicker: "AGENT-TO-AGENT MESH",
			Headline: hl, Subtitle: sub,
			HeroNum:  heroNum, HeroCaption: heroCap,
			ArtKind: "nodes", Seed: theme.SeedTeal, IconName: "globe",
			CTALabel: s.tr("打开局域网通信", "Open LAN A2A"), TargetView: "builtin:a2a",
			Links: []splashLink{
				{Label: s.tr("收件箱 ↗", "Inbox ↗"), TargetView: "builtin:inbox"},
			},
		}, true
	}

	// Dynamic fallback splash for any custom L2/L3 plugin that doesn't define its own views.json splash.
	if s.plugins != nil {
		if p, ok := s.plugins.Get(appID); ok {
			seed := p.Manifest.Tone
			if seed == "" {
				seed = theme.SeedTeal
			}
			desc := strings.TrimSpace(p.Manifest.Description)
			if desc == "" {
				desc = s.tr("自定义专属微应用", "Custom personal mini-app")
			}
			return splashSpec{
				AppID: appID, Title: p.Manifest.Name, Kicker: "CUSTOM APP",
				Headline: p.Manifest.Name, Subtitle: desc,
				HeroNum: "APP", HeroCaption: strings.ToUpper(p.Manifest.ID),
				ArtKind: "tiles", Seed: seed, IconName: p.Manifest.Icon,
				CTALabel: fmt.Sprintf(s.tr("打开 %s", "Open %s"), p.Manifest.Name), TargetView: p.Manifest.PrimaryView,
			}, true
		}
	}
	return splashSpec{}, false
}

// splashCardView renders a poster-grade, low-density Mobile-App-Mode Splash
// Landing Page (Card 1). Clicking the primary pill CTA or any whisper link
// ALWAYS spawns Card 2 as a brand-new desktop card (never in-card jump, never
// adds a "<- 开屏首页" back button on Card 2).
func (f *fragment) splashCardView() {
	s := f.s
	spec, ok := s.splashSpecFor(f.id)
	if !ok {
		emptyState(s.tr("未找到该应用的开屏首页。", "Splash page unavailable."))
		return
	}
	f.renderSplashSurface(spec)
}

func (f *fragment) renderSplashSurface(spec splashSpec) {
	s := f.s
	seed := theme.Seed(spec.Seed)

	ui.Column().Key("sp-root-"+spec.AppID).Style(
		style.Grow(1), style.MinHeight(0),
		style.Align(style.Center), style.Justify(style.SpaceBetween),
		style.Padding(10, 12, 14, 12), style.Gap(12),
	).Children(func() {
		// 1. Generous Poster Art Stage (~55% height, calm & captivating)
		ui.Box().Key("sp-art").Style(
			style.Width(style.Fill), style.Height(216),
			style.Radius(24), style.Background(seed.Container.Alpha(0.52)),
			style.Align(style.Center), style.Justify(style.Center),
		).Children(func() {
			renderSplashArtwork(spec, seed)
		})

		// 2. Ultra-clean centered copy (Kicker + 1 Headline + 1 Calm Subtitle)
		ui.Column().Key("sp-copy").Style(style.Align(style.Center), style.Gap(6), style.Padding(0, 6)).Children(func() {
			if spec.Kicker != "" {
				ui.Text(spec.Kicker).Style(
					style.Font(mono), style.FontSize(10), style.FontWeight(600),
					style.LetterSpacing(0.8), style.TextColor(seed.Primary), style.SingleLine(true),
				)
			}
			ui.Text(spec.Headline).Style(
				style.Font(theme.Display), style.FontSize(20), style.FontWeight(600),
				style.LetterSpacing(-0.35), style.TextColor(theme.Ink),
			)
			if spec.Subtitle != "" {
				ui.Text(spec.Subtitle).Style(
					style.FontSize(12.5), style.LineHeight(1.45), style.TextColor(theme.Ink2),
				)
			}
		})

		// 3. Single Primary Pill CTA + Whisper Text Links (opens Card 2 & dismisses Splash)
		ui.Column().Key("sp-act").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(12)).Children(func() {
			cta := ui.Box().Key("sp-cta-"+spec.AppID).Style(
				style.Width(248), style.Padding(12, 20), style.Radius(999),
				style.Background(seed.Primary), style.Cursor(style.CursorPointer),
				style.Hover(style.Scale(1.02)), style.Pressed(style.Scale(0.97)),
				ui.Animate(&ui.Transition{Pose: true, Animation: curve(curveSpring, 380)}),
			).Role(ui.RoleButton).Label(spec.CTALabel)
			cta.Children(func() {
				ui.Text(spec.CTALabel).Style(
					style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(600),
					style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin), style.SingleLine(true),
				)
			}).OnClick(func() {
				if spec.TargetView != "" {
					s.closeFragment(f, "splash-enter")
					s.openFragment(spec.TargetView, spec.TargetParams, "splash")
				}
			})

			if len(spec.Links) > 0 {
				ui.Row().Key("sp-links").Style(style.Gap(18), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					for i, lk := range spec.Links {
						lk := lk
						ui.Box().Key(fmt.Sprintf("splk-%d", i)).Style(
							style.Padding(2, 4), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lk.Label).Children(func() {
							ui.Text(lk.Label).Style(
								style.FontSize(12), style.FontWeight(600),
								style.TextColor(theme.Ink3), style.Hover(style.TextColor(seed.Primary)),
								style.SingleLine(true),
							)
						}).OnClick(func() {
							if lk.TargetView != "" {
								s.closeFragment(f, "splash-enter")
								s.openFragment(lk.TargetView, lk.Params, "splash")
							}
						})
					}
				})
			}
		})
	})
}

// renderSplashArtwork draws clean native MyGo geometric poster art tailored to
// each App's character while staying strictly inside its V6 HCT Seed palette.
func renderSplashArtwork(spec splashSpec, seed theme.SeedPalette) {
	ico := lucideIconByName(spec.IconName)
	switch spec.ArtKind {
	case "calendar":
		// Tear-off physical desk calendar sculpture.
		ui.Column().Style(
			style.Width(134), style.Height(144), style.Radius(24),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Overflow(style.Clip),
		).Children(func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(36), style.Background(seed.Primary), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(spec.HeroCaption).Style(style.Font(mono), style.FontSize(11), style.FontWeight(600), style.LetterSpacing(1.4), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(4)).Children(func() {
				ui.Text(spec.HeroNum).Style(style.Font(theme.Display), style.FontSize(46), style.FontWeight(600), style.LetterSpacing(-1.5), style.TextColor(theme.Ink))
				ui.Row().Style(style.Gap(5)).Children(func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(seed.Primary))
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(seed.Primary.Alpha(0.5)))
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(seed.Primary.Alpha(0.24)))
				})
			})
		})

	case "pyramid":
		// 3-tier Rules governance pyramid.
		ui.Column().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Box().Style(style.Width(92), style.Height(30), style.Radius(12), style.Background(seed.Primary), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text("L1 LOCKED").Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
			})
			ui.Box().Style(style.Width(134), style.Height(30), style.Radius(12), style.Background(seed.Primary.Alpha(0.56)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text("L2 OPTIONAL").Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
			})
			ui.Box().Style(style.Width(176), style.Height(30), style.Radius(12), style.Background(seed.Primary.Alpha(0.24)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text("L3 PERSONAL").Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
			})
		})

	case "switches":
		// Tactile dual toggle-switch sculpture for Settings.
		ui.Column().Style(style.Align(style.Center), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Width(138), style.Height(42), style.Radius(21), style.Background(seed.Primary), style.Padding(5, 6), style.Align(style.Center), style.Justify(style.End)).Children(func() {
				ui.Box().Style(style.Width(30), style.Height(30), style.Radius(15), style.Background(seed.OnPrimary))
			})
			ui.Row().Style(style.Width(138), style.Height(42), style.Radius(21), style.Background(theme.Paper), style.BorderWidth(1.5), style.BorderColor(seed.Primary.Alpha(0.32)), style.Padding(5, 6), style.Align(style.Center), style.Justify(style.Start)).Children(func() {
				ui.Box().Style(style.Width(30), style.Height(30), style.Radius(15), style.Background(seed.Primary))
			})
		})

	case "tiles", "grid":
		// Expressive 2x2 tile grid for Apps / MCP.
		ui.Column().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
			ui.Row().Style(style.Gap(10)).Children(func() {
				ui.Box().Style(style.Width(54), style.Height(54), style.Radius(16), style.Background(seed.Primary), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Icon(ico).Style(style.FontSize(22), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
				})
				ui.Box().Style(style.Width(54), style.Height(54), style.Radius(16), style.Background(theme.Paper), style.BorderWidth(1.5), style.BorderColor(seed.Primary.Alpha(0.3)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Text(spec.HeroNum).Style(style.Font(theme.Display), style.FontSize(18), style.FontWeight(600), style.TextColor(seed.Primary), style.Margin(style.AutoMargin))
				})
			})
			ui.Row().Style(style.Gap(10)).Children(func() {
				ui.Box().Style(style.Width(54), style.Height(54), style.Radius(16), style.Background(seed.Primary.Alpha(0.24)))
				ui.Box().Style(style.Width(54), style.Height(54), style.Radius(16), style.Background(seed.Primary.Alpha(0.45)))
			})
		})

	case "braces":
		// Oversized typography card for Snippets.
		ui.Column().Style(
			style.Width(156), style.Height(112), style.Radius(26),
			style.Background(theme.Paper), style.BorderWidth(1.5), style.BorderColor(seed.Primary.Alpha(0.28)),
			style.Align(style.Center), style.Justify(style.Center), style.Gap(2),
		).Children(func() {
			ui.Text("{ }").Style(style.Font(mono), style.FontSize(42), style.FontWeight(600), style.TextColor(seed.Primary))
			ui.Text(spec.HeroCaption).Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink3))
		})

	case "wave":
		// Expressive vertical pulse bars for Trace.
		heights := []float32{28, 66, 44, 92, 54, 78, 36}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			for i, h := range heights {
				op := float32(0.38)
				if i == 3 || i == 5 {
					op = 1
				} else if i == 1 || i == 4 {
					op = 0.68
				}
				ui.Box().Key(fmt.Sprintf("wv-%d", i)).Style(
					style.Width(12), style.Height(h), style.Radius(6),
					style.Background(seed.Primary.Alpha(op)),
				)
			}
		})

	case "note", "stack", "deck":
		// Layered paper / artifact card stack sculpture.
		ui.Column().Style(
			style.Width(136), style.Height(144), style.Radius(24),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Padding(16), style.Gap(10), style.Justify(style.SpaceBetween),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				ui.Box().Style(style.Width(34), style.Height(34), style.Radius(11), style.Background(seed.Primary), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Icon(ico).Style(style.FontSize(17), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
				})
				ui.Text(spec.HeroNum).Style(style.Font(theme.Display), style.FontSize(22), style.FontWeight(600), style.TextColor(theme.Ink))
			})
			ui.Column().Style(style.Gap(7)).Children(func() {
				ui.Box().Style(style.Width(style.Fill), style.Height(7), style.Radius(4), style.Background(seed.Primary.Alpha(0.42)))
				ui.Box().Style(style.Width(82), style.Height(6), style.Radius(3), style.Background(seed.Primary.Alpha(0.24)))
				ui.Box().Style(style.Width(58), style.Height(6), style.Radius(3), style.Background(seed.Primary.Alpha(0.14)))
			})
		})

	default:
		// Concentric glowing medallion (ring / sun / check / ripple / dial / orb / nodes / star / orbit / shield).
		ui.Box().Style(
			style.Width(156), style.Height(156), style.Radius(78),
			style.Background(seed.Primary.Alpha(0.12)),
			style.BorderWidth(2), style.BorderColor(seed.Primary.Alpha(0.24)),
			style.Align(style.Center), style.Justify(style.Center),
		).Children(func() {
			ui.Column().Style(
				style.Width(112), style.Height(112), style.Radius(56),
				style.Background(seed.Primary), style.Margin(style.AutoMargin),
				style.Align(style.Center), style.Justify(style.Center), style.Gap(2),
			).Children(func() {
				if spec.HeroNum != "" && len([]rune(spec.HeroNum)) <= 6 {
					ui.Text(spec.HeroNum).Style(style.Font(theme.Display), style.FontSize(24), style.FontWeight(600), style.LetterSpacing(-0.5), style.TextColor(seed.OnPrimary))
					if spec.HeroCaption != "" {
						ui.Text(spec.HeroCaption).Style(style.Font(mono), style.FontSize(9.5), style.FontWeight(600), style.LetterSpacing(1.0), style.TextColor(seed.OnPrimary.Alpha(0.84)))
					}
				} else {
					ui.Icon(ico).Style(style.FontSize(34), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
				}
			})
		})
	}
}

// splashTitle returns the clean header title for a splash:* card.
func (s *Shell) splashTitle(splashID string) string {
	if spec, ok := s.splashSpecFor(splashID); ok {
		return spec.Title
	}
	return strings.TrimPrefix(splashID, "splash:")
}

// splashSeed returns the V6 HCT Seed name for a splash:* card.
func (s *Shell) splashSeed(splashID string) string {
	if spec, ok := s.splashSpecFor(splashID); ok && spec.Seed != "" {
		return spec.Seed
	}
	return theme.SeedIris
}

// splashIcon returns the Lucide icon for a splash:* card.
func (s *Shell) splashIcon(splashID string) *ui.SVG {
	if spec, ok := s.splashSpecFor(splashID); ok {
		return lucideIconByName(spec.IconName)
	}
	return lucideIconByName("layers")
}

// isCustomSplashPlugin reports whether a plugin explicitly declares a custom SplashView.
func isCustomSplashPlugin(p plugin.Plugin, viewID string) bool {
	return !p.Builtin && p.Manifest.SplashView != "" && p.Manifest.SplashView == viewID
}
