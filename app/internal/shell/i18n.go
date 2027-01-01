package shell

import (
	"runtime"
	"strings"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/plugin"
)

// Lightweight bilingual UI localization (zh default, en optional).
// Follows Settings().Language for all UI chrome while keeping active chat
// session language independently locked until New Chat.

var nonDarwinShortcutReplacer = strings.NewReplacer(
	"⌥⌘I", "Ctrl+Shift+I",
	"⌘⌥M", "Ctrl+Alt+M",
	"⌥⇧ Space", "Alt+Shift+Space",
	"⌥ Space", "Alt+Space",
	"⌘Enter", "Ctrl+Enter",
	"⌘ ", "Ctrl+",
	"⌘", "Ctrl+",
	"⌥ ", "Alt+",
	"⌥", "Alt+",
	"⌃ ", "Ctrl+",
	"⌃", "Ctrl+",
	"⇧ ", "Shift+",
)

// platformText keeps Apple key glyphs (⌘/⌥/⌃/⇧) on macOS and converts them to
// native Ctrl/Alt/Shift labels on Windows & Linux (avoiding missing-glyph tofu boxes).
func platformText(str string) string {
	if runtime.GOOS == "darwin" || !strings.ContainsAny(str, "⌘⌥⌃⇧") {
		return str
	}
	return nonDarwinShortcutReplacer.Replace(str)
}

func cmdKey(key string) string {
	if runtime.GOOS == "darwin" {
		return "⌘" + key
	}
	return "Ctrl+" + key
}

func (s *Shell) isZH() bool {
	if s == nil || s.settings == nil {
		return true
	}
	return s.settings.get().Language != LangEN
}

func (s *Shell) tr(zh, en string) string {
	if s.isZH() {
		return platformText(zh)
	}
	return platformText(en)
}

type biCopy struct{ zh, en string }

var capLabels = map[string]biCopy{
	"today:brief":      {"今日概览", "Today"},
	"today:review":     {"晚间回顾", "Evening review"},
	"todo:list":        {"待办", "Todos"},
	"calendar:view":    {"日程", "Calendar"},
	"calendar:gantt":   {"甘特图日程", "Gantt timeline"},
	"builtin:ideas":    {"点子", "Ideas"},
	"builtin:rules":    {"规则", "Rules"},
	"builtin:connectors": {"连接器", "Connectors"},
	"builtin:artifacts":  {"成果库", "Artifacts"},
	"builtin:inbox":      {"待办", "Todos"},
	"builtin:a2a":        {"局域网 A2A 通信", "LAN A2A"},
	"todo:add":         {"记一条待办", "Add a todo"},
	"todo:plan-day":    {"帮我规划今天", "Plan my day"},
	"todo:clean-done":  {"清理已完成待办", "Clear finished todos"},
	"todo:review-open": {"查看未完成待办", "Review open todos"},
	"note:list":        {"笔记", "Notes"},
	"note:capture":     {"快速记一条笔记", "Save a quick note"},
	"note:add":         {"记一条笔记", "Save a note"},
	"reminder:list":    {"提醒", "Reminders"},
	"reminder:set":     {"设一个提醒", "Set a reminder"},
	"timer:list":       {"专注计时", "Focus timer"},
	"timer:start":      {"专注 25 分钟", "Focus for 25 minutes"},
	"timer:focus":      {"开始 25 分钟专注", "Start 25m focus"},
	"clip:history":     {"剪贴板", "Clipboard"},
	"snippet:list":     {"常用片段", "Snippets"},
	"text:rewrite":           {"润色文字", "Rewrite text"},
	"text:rewrite-clipboard": {"润色刚复制的文本", "Rewrite clipboard text"},
	"text:translate":         {"翻译文字", "Translate text"},
	"text:translate-clipboard": {"翻译刚复制的文本", "Translate copied text"},
	"text:summarize":         {"总结要点", "Summarize text"},
	"quick:calc":       {"快速计算与换算", "Quick calculate"},
	"builtin:apps":     {"我的应用", "Apps"},
	"builtin:mcp":      {"扩展工具服务", "Tool servers"},
	"builtin:skills":   {"助理技能", "Skills"},
	"builtin:tasks":    {"后台任务", "Background tasks"},
	"builtin:settings":    {"偏好设置", "Settings"},
	"builtin:setting":     {"快捷设置", "Quick setting"},
	"builtin:permissions": {"系统权限授权", "Mac permissions"},
	"builtin:update":      {"新版本升级", "App Update"},
	"builtin:workspace":   {"工作区与旁聊", "Workspace & Side Chats"},
	"disk:analyzer":       {"磁盘体检", "Mac Pulse"},
	"builtin:trace":       {"执行轨迹", "Agent trace"},
	"builtin:catalog":     {"我能做什么", "What can you do?"},
}

var capUserDescs = map[string]biCopy{
	"today:brief":      {"一眼查看今天的待办、日程提醒与专注进度", "See today's tasks, upcoming reminders, and focus pace"},
	"today:review":     {"收尾今天的工作，把未完成项一键顺延到明天", "Wrap up your day and move unfinished tasks to tomorrow"},
	"todo:list":        {"管理你的待办事项、截止时间与完成进度", "Manage tasks, due dates, and progress"},
	"calendar:view":    {"日程管理并与待办、提醒、项目双向联动", "Manage events bidirectionally linked with todos, reminders & projects"},
	"calendar:gantt":   {"一屏纵览跨项目日程、待办跨度与提醒里程碑", "Horizontal Gantt timeline across events, todos, reminders & projects"},
	"builtin:ideas":    {"每小时后台静默只读分析，宁缺毋滥产出高价值行动建议", "Hourly read-only quiet analyzer producing high-signal suggestions"},
	"builtin:rules":    {"管理全局强制/可选/个人三层规则与 CTX-05 参考依据底单", "Manage 3-tier Rules governance and CTX-05 context assembly receipts"},
	"builtin:connectors": {"独立外部能力与数据管道（兼容 Claude Code / Codex / MCP 标准包，默认仅只读）", "Independent external data/service pipelines (standard Plugin+MCP packages, Read-only JIT)"},
	"builtin:artifacts":  {"统一浏览应用/看板、独立交互卡片与正式交付产物（不含后台过程稿）", "Browse Apps & Boards, Standalone Interactive UI cards, and formal deliverables"},
	"builtin:inbox":      {"集中处理局域网 A2A 来信、对外审批、待确认期限草稿与未归档收件", "Actionable inbox for LAN A2A messages, approvals, deadline drafts & triage"},
	"builtin:a2a":        {"手动开启后暴露本机身份与收发接口，扫描并直连局域网内其他 Agent Lite 通信", "Manually enable LAN A2A to expose identity & send/receive messages with peer Agent Lite nodes"},
	"todo:add":         {"一句话记下新待办，自动识别时间", "Capture a new task with natural due dates"},
	"todo:plan-day":    {"根据今天的待办和提醒，排一份轻松可执行的计划", "Turn your open tasks into a clear plan for today"},
	"todo:clean-done":  {"一键清理已经勾选完成的待办事项，保持列表清爽", "Clear out finished tasks to keep your list tidy"},
	"todo:review-open": {"梳理所有未完成任务，按轻重缓急排个序", "Review and prioritize all open tasks"},
	"note:list":        {"随时记录灵感与备忘，支持即时搜索和侧边编辑", "Capture quick notes with instant search and detail editing"},
	"note:capture":     {"说一句话，让助理立刻帮你记成一条笔记", "Jot down a quick note in one sentence"},
	"note:add":         {"让助理帮你把想法整理成一条笔记", "Ask the assistant to save a note for you"},
	"reminder:list":    {"查看与管理定时提醒，支持稍后推迟", "View and manage scheduled alerts with snooze"},
	"reminder:set":     {"说一句时间，到点在桌面温柔提醒你", "Set a timed desktop alert in one sentence"},
	"timer:list":       {"倒计时与番茄钟，助你保持专注节奏", "Countdown timers and 25-minute focus sessions"},
	"timer:start":      {"立刻开启一轮 25 分钟番茄专注倒计时", "Start a 25-minute focus session right away"},
	"timer:focus":      {"立刻开启一轮 25 分钟专注倒计时", "Start a 25-minute focus session right away"},
	"clip:history":     {"本机剪贴板记录，支持图片缩略图与置顶（隐私不上传）", "Local clipboard history with image previews and pins (private)"},
	"snippet:list":     {"常用地址、回复模板与变量占位符，一点即复制", "Reusable text templates with placeholders"},
	"text:rewrite":     {"把一段文字改写得更自然、清晰或正式", "Polish text to sound clearer, warmer, or more concise"},
	"text:translate":   {"中英文自然互译，保留原意与语气", "Translate cleanly between Chinese and English"},
	"text:summarize":   {"把长段落提炼成 3 条清晰结论", "Distill long passages into key takeaways"},
	"quick:calc":       {"精准计算、单位换算、时区与日期推算", "Exact arithmetic, unit conversions, time zones, and date math"},
	"builtin:apps":     {"浏览、启动或管理内置工具与你的专属小应用", "Browse and launch built-in tools and custom mini-apps"},
	"builtin:mcp":      {"管理内置与外部扩展工具连接", "Manage built-in and external tool connections"},
	"builtin:skills":   {"查看或自定义助理的工作规范与技能", "View or customize assistant skills and guidelines"},
	"builtin:tasks":    {"查看后台长任务进度与产出结果", "Monitor background tasks and view deliverables"},
	"builtin:settings":    {"调整模型、语言、外观、快捷键与桌面卡片习惯", "Configure model, language, appearance, shortcuts, and desktop cards"},
	"builtin:setting":     {"只弹出单个设置项的极简调节卡片", "Pop a focused single-setting micro-card"},
	"builtin:permissions": {"引导开启屏幕录制、辅助功能、完全磁盘访问与通知权限", "Guide macOS Screen Recording, Accessibility, Full Disk Access, and Notifications"},
	"builtin:update":      {"查看新版本更新说明并一键原地升级", "Review release notes and upgrade in-place"},
	"builtin:workspace":   {"在主工作区、项目空间与旁聊之间切换，并查看编辑本地 Markdown 记忆库", "Switch between Main Workspace, projects, and side chats, or edit local Markdown memory"},
	"disk:analyzer":       {"本机磁盘体检、大文件排行与当前工作雷达", "Mac storage health, top space hogs, and live work radar"},
	"builtin:trace":       {"查看每轮思考过程、工具调用与缓存命中详情", "Inspect reasoning steps, tool calls, and cache usage"},
	"builtin:catalog":     {"浏览全部可用应用与快捷能力", "Browse every app and quick action"},
}

// capDisplay returns human-readable label and second-person description for
// UI display (never leaking raw third-person LLM trigger rules to end users).
func (s *Shell) capDisplay(cp capability.Capability) (label, desc string) {
	zh := s.isZH()
	if bc, ok := capLabels[cp.ID]; ok {
		if zh {
			label = bc.zh
		} else {
			label = bc.en
		}
	} else {
		label = cp.Label
	}
	if bc, ok := capUserDescs[cp.ID]; ok {
		if zh {
			desc = bc.zh
		} else {
			desc = bc.en
		}
	} else if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(cp.When)), "the user ") {
		desc = cp.When
	}
	return label, desc
}

// capSearchText builds a bilingual search haystack so searching in either
// Chinese ("剪贴板", "待办") or English ("clip", "todo") always matches.
func (s *Shell) capSearchText(cp capability.Capability, groupName string) string {
	var b strings.Builder
	b.WriteString(cp.ID)
	b.WriteByte(' ')
	b.WriteString(cp.Label)
	b.WriteByte(' ')
	b.WriteString(groupName)
	b.WriteByte(' ')
	b.WriteString(appMatchAliases(cp.ID, cp.Label))
	if bc, ok := capLabels[cp.ID]; ok {
		b.WriteByte(' ')
		b.WriteString(bc.zh)
		b.WriteByte(' ')
		b.WriteString(bc.en)
	}
	if bc, ok := capUserDescs[cp.ID]; ok {
		b.WriteByte(' ')
		b.WriteString(bc.zh)
		b.WriteByte(' ')
		b.WriteString(bc.en)
	}
	return b.String()
}

var builtinAppCopy = map[string][2]biCopy{
	"today":          {{"今日概览", "Today"}, {"每日摘要、逾期提醒与晚间收尾回顾", "Daily brief, overdue items, and evening review"}},
	"todo":           {{"待办", "Todos"}, {"个人任务列表，支持截止时间、快速添加与详情编辑", "Personal task list with due dates, quick add, and detail editing"}},
	"note":           {{"笔记", "Notes"}, {"轻量笔记，支持即时搜索与侧边展开编辑", "Quick notes with instant search and detail view"}},
	"reminder":       {{"提醒", "Reminders"}, {"定时提醒，支持稍后推迟与桌面通知", "Scheduled alerts with snooze and notifications"}},
	"timer":          {{"专注计时", "Focus Timer"}, {"倒计时与 25 分钟番茄钟专注模式", "Countdown timers and 25-min focus sessions"}},
	"clip":           {{"剪贴板", "Clipboard"}, {"本机剪贴板历史，含图片预览与置顶（私密不上传）", "Local clipboard history with previews and pins (private)"}},
	"snippet":        {{"常用片段", "Snippets"}, {"可复用文本模板，支持变量占位快速填充", "Reusable text templates with placeholders"}},
	"mcp-manager":    {{"扩展工具", "MCP Servers"}, {"管理内置及外部连接的扩展工具服务", "Manage built-in and external tool servers"}},
	"skills-manager": {{"助理技能", "Skills"}, {"查看、开关或编写助理的专项能力规范", "View, create, and toggle assistant skills"}},
	"settings":       {{"偏好设置", "Settings"}, {"模型、语言、外观主题、快捷键与隐私设置", "Model, language, theme, shortcuts, and privacy"}},
	"mac-pulse":      {{"磁盘体检", "Mac Pulse"}, {"本机磁盘空间体检、大目录排行与当前工作分析", "Mac storage scan, top space items, and live work radar"}},
	"permissions":    {{"权限授权", "Mac Permissions"}, {"一站式查看并引导授权屏幕录制、辅助功能、完全磁盘访问与通知权限", "Check and grant Screen Recording, Accessibility, Full Disk Access, and Notifications"}},
	"trace":          {{"执行轨迹", "Agent Trace"}, {"实时查看思考步骤、工具调用与缓存命中", "Live timeline of thoughts, tool calls, and cache stats"}},
	"bg-tasks":       {{"后台任务", "Background Tasks"}, {"监控耗时后台任务的执行进度与产出结果", "Monitor and inspect background task progress"}},
	"calendar":       {{"日程", "Calendar"}, {"日程排期、甘特图时间轴，并与待办、提醒、项目双向联动", "Calendar schedule, Gantt timeline, and linked todos & reminders"}},
	"ideas":          {{"点子", "Ideas"}, {"每小时后台静默只读分析，宁缺毋滥产出高价值建议", "Quiet hourly read-only proactive suggestions inbox"}},
	"rules":          {{"规则", "Rules"}, {"管理全局强制/可选/个人规则与参考依据", "Rules governance (Mandatory, Optional, Personal)"}},
	"connectors":     {{"连接器", "Connectors"}, {"独立外部能力管道（兼容 Claude Code / Codex / MCP 标准包，默认只读）", "Independent external data/service pipelines (standard Plugin+MCP, Read-only JIT)"}},
	"artifacts":      {{"成果库", "Artifacts"}, {"统一浏览应用、卡片、文档与表格", "Unified library of Apps, Cards, Docs, and Tables"}},
	"inbox":          {{"待办", "Todos"}, {"统一处理局域网协作来信、对外审批与个人待办", "Unified actionable inbox for collaboration, approvals & todos"}},
	"a2a":            {{"局域网 A2A 通信", "LAN A2A"}, {"手动开启局域网 A2A 暴露本机身份与收发接口，扫描并直连同事的 Agent Lite", "Manual local-network Agent-to-Agent discovery, identity exposure, and direct messaging"}},
}

func (s *Shell) appDisplay(p plugin.Plugin) (name, desc string) {
	if pair, ok := builtinAppCopy[p.Manifest.ID]; ok {
		return s.tr(pair[0].zh, pair[0].en), s.tr(pair[1].zh, pair[1].en)
	}
	return p.Manifest.Name, p.Manifest.Description
}

var builtinSkillCopy = map[string][2]biCopy{
	"agent-lite-design":      {{"视觉与卡片设计规范", "Visual & Card Design"}, {"帮助助理把复杂信息整理成图表、对比表、时间线和清爽桌面卡片", "Guides the assistant to design crisp charts, comparisons, timelines, and desktop cards"}},
	"agent-lite-app-builder": {{"专属小应用构建能力", "Custom Mini-App Builder"}, {"按你的日常习惯实时生成可持久化存储的桌面小应用", "Builds persistent personal mini-apps tailored to your workflow"}},
	"agent-lite-proactive":   {{"情境开场与智能引导", "Context-Aware Onboarding"}, {"基于当前桌面与时间自然打招呼，并引导磁盘体检与工作转待办", "Greets you with live desktop context and guides disk & work analysis"}},
	"agent-browser":          {{"浏览器自动化（Vercel）", "Agent Browser (Vercel)"}, {"使用 Vercel agent-browser CLI 打开网页、快照元素并自动化操作", "Automate live web pages and forms using Vercel's agent-browser CLI"}},
	"agent-desktop":          {{"桌面感知与控制", "Agent Desktop"}, {"感知本机活跃窗口、管理权限并安全操作 Mac 桌面应用", "Observe active macOS windows, check permissions, and automate desktop workflows"}},
	"agent-lite-privacy":     {{"隐私与安全边界", "Privacy & Safety Guardrails"}, {"严格保护剪贴板隐私，删除或取消操作前必须征得你确认", "Protects clipboard privacy and requires confirmation before destructive actions"}},
}

func (s *Shell) skillDisplay(id, name, desc string) (string, string) {
	if s.settings.get().DeveloperMode {
		return name, desc
	}
	if pair, ok := builtinSkillCopy[id]; ok {
		return s.tr(pair[0].zh, pair[0].en), s.tr(pair[1].zh, pair[1].en)
	}
	return name, desc
}

// localizeChipLabel translates ranked capability chip labels (including dynamic
// clipboard / overdue labels) into natural Chinese when Language is zh.
func (s *Shell) localizeChipLabel(ch capability.Chip) string {
	lbl := strings.TrimSpace(ch.Label)
	if !s.isZH() {
		return lbl
	}
	switch {
	case strings.EqualFold(lbl, "Rewrite clipboard text"):
		return "润色刚复制的文本"
	case strings.EqualFold(lbl, "Translate copied text"):
		return "翻译刚复制的文本"
	case strings.EqualFold(lbl, "Remind me in 10 minutes"):
		return "10 分钟后提醒我"
	case strings.HasPrefix(lbl, "Make todos from copied text (") && strings.HasSuffix(lbl, " lines)"):
		n := strings.TrimSuffix(strings.TrimPrefix(lbl, "Make todos from copied text ("), " lines)")
		return "把刚复制的 " + n + " 行转成待办"
	case strings.HasSuffix(lbl, " overdue todos"):
		n := strings.TrimSuffix(lbl, " overdue todos")
		return n + " 项逾期待办"
	case strings.HasSuffix(lbl, " overdue todo"):
		n := strings.TrimSuffix(lbl, " overdue todo")
		return n + " 项逾期待办"
	}
	if cp, ok := s.reg.Get(ch.ID); ok {
		zhLbl, _ := s.capDisplay(cp)
		if zhLbl != "" {
			return zhLbl
		}
	}
	return lbl
}

func (s *Shell) localizeWhy(why string) string {
	if !s.isZH() {
		return why
	}
	low := strings.ToLower(strings.TrimSpace(why))
	switch low {
	case "morning":
		return "早间"
	case "evening":
		return "晚间"
	case "recent":
		return "最近"
	case "new to you":
		return "探索"
	case "try it":
		return "试试"
	case "just copied":
		return "刚复制"
	case "next":
		return "下一步"
	case "due today":
		return "今日到期"
	case "running":
		return "进行中"
	case "unseen":
		return "未读"
	case "todo":
		return "待办"
	case "note":
		return "笔记"
	case "timer":
		return "计时"
	case "reminder":
		return "提醒"
	}
	if strings.HasSuffix(low, " overdue") {
		n := strings.TrimSpace(strings.TrimSuffix(low, " overdue"))
		if n != "" {
			return n + " 项逾期"
		}
		return "已逾期"
	}
	return why
}

// localizeDayLabel converts apps.DayLabel ("today 09:45", "tomorrow 10:00",
// "yesterday 18:20", "Thu", "Thu 15:00", "Dec 18", "Dec 18 14:30") to natural
// Chinese when Language is zh.
func (s *Shell) localizeDayLabel(raw string) string {
	if !s.isZH() {
		return raw
	}
	t := strings.TrimSpace(raw)
	if t == "" {
		return raw
	}
	low := strings.ToLower(t)
	switch {
	case low == "today":
		return "今天"
	case strings.HasPrefix(low, "today "):
		return "今天 " + t[len("today "):]
	case low == "tomorrow":
		return "明天"
	case strings.HasPrefix(low, "tomorrow "):
		return "明天 " + t[len("tomorrow "):]
	case low == "yesterday":
		return "昨天"
	case strings.HasPrefix(low, "yesterday "):
		return "昨天 " + t[len("yesterday "):]
	}
	fields := strings.Fields(t)
	if len(fields) == 0 {
		return raw
	}
	w0 := strings.ToLower(fields[0])
	weekdays := map[string]string{
		"mon": "周一", "monday": "周一",
		"tue": "周二", "tuesday": "周二",
		"wed": "周三", "wednesday": "周三",
		"thu": "周四", "thursday": "周四",
		"fri": "周五", "friday": "周五",
		"sat": "周六", "saturday": "周六",
		"sun": "周日", "sunday": "周日",
	}
	if zhDay, ok := weekdays[w0]; ok {
		if len(fields) == 1 {
			return zhDay
		}
		return zhDay + " " + strings.Join(fields[1:], " ")
	}
	months := map[string]string{
		"jan": "1月", "feb": "2月", "mar": "3月", "apr": "4月",
		"may": "5月", "jun": "6月", "jul": "7月", "aug": "8月",
		"sep": "9月", "oct": "10月", "nov": "11月", "dec": "12月",
	}
	if zhMon, ok := months[w0]; ok && len(fields) >= 2 {
		dayNum := strings.TrimRight(fields[1], ",")
		allDigits := len(dayNum) > 0
		for i := 0; i < len(dayNum); i++ {
			if dayNum[i] < '0' || dayNum[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			out := zhMon + dayNum + "日"
			if len(fields) > 2 {
				out += " " + strings.Join(fields[2:], " ")
			}
			return out
		}
	}
	return raw
}

// localizeActionTitle translates built-in MCP action card titles ("Added a todo",
// "Added 3 todos", "Saved a note", "Reminder set", "Completed 2", etc.) into
// Chinese when zh.
func (s *Shell) localizeActionTitle(title string) string {
	if !s.isZH() {
		return title
	}
	t := strings.TrimSpace(title)
	switch t {
	case "Added a todo":
		return "已添加待办"
	case "Reminder set":
		return "已设置提醒"
	case "Saved note", "Saved a note":
		return "已保存笔记"
	case "Snippet saved", "Saved a snippet":
		return "已保存常用片段"
	case "Timer started":
		return "已开始计时"
	case "Focus started":
		return "已开启专注"
	}
	switch {
	case strings.HasPrefix(t, "Added ") && strings.Contains(t, " todo"):
		rest := strings.TrimPrefix(t, "Added ")
		rest = strings.NewReplacer(" todos", " 条待办", " todo", " 条待办").Replace(rest)
		return "已添加 " + rest
	case strings.HasPrefix(t, "Completed "):
		return "已完成 " + strings.TrimPrefix(t, "Completed ") + " 项"
	case strings.HasPrefix(t, "Updated "):
		return "已更新 " + strings.TrimPrefix(t, "Updated ") + " 项"
	case strings.HasPrefix(t, "Deleted "):
		rest := strings.TrimPrefix(t, "Deleted ")
		rest = strings.NewReplacer(" todos", " 条待办", " todo", " 条待办", " notes", " 条笔记", " note", " 条笔记", " snippets", " 条片段", " snippet", " 条片段").Replace(rest)
		return "已删除 " + rest
	case strings.HasPrefix(t, "Cancelled "):
		rest := strings.TrimPrefix(t, "Cancelled ")
		rest = strings.NewReplacer(" reminders", " 条提醒", " reminder", " 条提醒").Replace(rest)
		return "已取消 " + rest
	case strings.HasPrefix(t, "Stopped "):
		rest := strings.TrimPrefix(t, "Stopped ")
		rest = strings.NewReplacer(" timers", " 个计时器", " timer", " 个计时器").Replace(rest)
		return "已停止 " + rest
	}
	return title
}

// localizeConfirmTitle translates destructive confirmation titles (e.g.
// "Delete 3 todos?", "Cancel 1 reminder?") into natural Chinese when zh.
func (s *Shell) localizeConfirmTitle(title string) string {
	if !s.isZH() {
		return title
	}
	t := strings.TrimSpace(title)
	q := strings.HasSuffix(t, "?")
	core := strings.TrimSuffix(t, "?")
	repl := strings.NewReplacer(
		" finished todos", " 条已完成待办",
		" finished todo", " 条已完成待办",
		" todos", " 条待办",
		" todo", " 条待办",
		" notes", " 条笔记",
		" note", " 条笔记",
		" reminders", " 条提醒",
		" reminder", " 条提醒",
		" snippets", " 条常用片段",
		" snippet", " 条常用片段",
		" timers", " 个计时器",
		" timer", " 个计时器",
	)
	out := ""
	switch {
	case strings.HasPrefix(core, "Delete "):
		out = "确认删除 " + repl.Replace(strings.TrimPrefix(core, "Delete "))
	case strings.HasPrefix(core, "Cancel "):
		out = "确认取消 " + repl.Replace(strings.TrimPrefix(core, "Cancel "))
	case strings.HasPrefix(core, "Clear "):
		out = "确认清理 " + repl.Replace(strings.TrimPrefix(core, "Clear "))
	case strings.HasPrefix(core, "Stop "):
		out = "确认停止 " + repl.Replace(strings.TrimPrefix(core, "Stop "))
	default:
		return title
	}
	if q {
		out += "？"
	}
	return out
}

// localizeConfirmVerb translates destructive confirmation button verbs.
func (s *Shell) localizeConfirmVerb(verb string) string {
	if !s.isZH() {
		return verb
	}
	switch strings.TrimSpace(verb) {
	case "Delete":
		return "确认删除"
	case "Cancel":
		return "确认取消"
	case "Stop":
		return "确认停止"
	case "Clear":
		return "确认清理"
	case "Confirm":
		return "确认"
	}
	return verb
}

// localizeActionLabel translates built-in MCP action card button labels.
func (s *Shell) localizeActionLabel(label string) string {
	if !s.isZH() {
		return label
	}
	switch strings.TrimSpace(label) {
	case "Open Todos":
		return "打开待办"
	case "Open Notes":
		return "打开笔记"
	case "Open Reminders":
		return "打开提醒"
	case "Open Timers":
		return "打开计时器"
	case "Open Snippets":
		return "打开常用片段"
	case "Open Today":
		return "打开今日概览"
	case "Open Clipboard":
		return "打开剪贴板"
	case "Undo":
		return "撤销"
	case "Undone":
		return "已撤销"
	case "Copy":
		return "复制"
	case "Copied":
		return "已复制"
	}
	return label
}

// localizeClipPreview converts generated Clipboard labels like "Image 722×198"
// into natural Chinese when Language is zh, and auto-masks plaintext API keys
// (e.g. sk-...) so secrets are never exposed on screen in Clipboard History.
func (s *Shell) localizeClipPreview(cl apps.Clip) string {
	p := cl.Preview()
	if cl.Kind == apps.ClipText {
		p = maskSensitiveClipPreview(p)
	}
	if !s.isZH() {
		return p
	}
	if cl.Kind == apps.ClipImage && strings.HasPrefix(p, "Image ") {
		return "图片 " + strings.TrimPrefix(p, "Image ")
	}
	if cl.Kind == apps.ClipFile && strings.HasSuffix(p, " files") {
		return strings.TrimSuffix(p, " files") + " 个文件"
	}
	return p
}

func maskSensitiveClipPreview(p string) string {
	t := strings.TrimSpace(p)
	low := strings.ToLower(t)
	idx := strings.Index(low, "sk-")
	if idx < 0 {
		return p
	}
	end := idx + 3
	for end < len(t) {
		c := t[end]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			end++
		} else {
			break
		}
	}
	tok := t[idx:end]
	if len(tok) < 16 {
		return p
	}
	masked := tok[:5] + "••••••" + tok[len(tok)-4:]
	return t[:idx] + masked + t[end:]
}
