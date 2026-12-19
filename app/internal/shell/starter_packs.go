package shell

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

// StarterPackBotSpec defines a specialist Bot provisioned by a Starter Pack.
type StarterPackBotSpec struct {
	Name         string
	Handle       string
	AvatarSeed   string
	Role         string
	SystemPrompt string
}

// StarterPackFeedSpec defines a 0-token check_script-backed FeedSource provisioned by a Starter Pack.
type StarterPackFeedSpec struct {
	Name           string
	Target         string
	SchedulePreset string
	CheckScript    string
}

// StarterPackSpec bundles specialist Bots with a 0-token check_script FeedSource
// for 1-click intranet/local onboarding.
type StarterPackSpec struct {
	ID       string
	Title    string
	Tag      string
	Summary  string
	Keywords string
	Seed     string
	Bots     []StarterPackBotSpec
	Feed     StarterPackFeedSpec
}

// StarterPackApplyResult summarizes an idempotent ApplyStarterPack invocation.
type StarterPackApplyResult struct {
	PackID       string
	PackTitle    string
	CreatedBots  []string
	ReusedBots   []string
	FeedSourceID string
	FeedCreated  bool
}

// StarterPacks returns the built-in intranet/local-ready 1-click Starter Packs.
// Every pack works behind corporate NAT / pure intranet without public inbound webhooks
// and uses ScheduleModeCheckScript so unchanged ticks consume 0 LLM tokens.
func (s *Shell) StarterPacks() []StarterPackSpec {
	return []StarterPackSpec{
		{
			ID:       "pack-morning-agenda",
			Title:    s.tr("每日晨报与日程统筹包", "Morning Agenda & Priority Pack"),
			Tag:      s.tr("晨报 · 0 Token 巡检", "Morning · 0-Token Check"),
			Summary:  s.tr("自动创建「晨报统筹助理」Bot + 工作日日程与待办变更早报（无变化 0 Token 静默，兼容本机 Apple 日历/飞书/内网邮箱）。", "Provisions @morning-brief Bot + workday calendar & todo change feed (0 tokens when unchanged; works offline/intranet)."),
			Keywords: "starter pack 场景包 晨报 早报 日程 待办 agenda calendar morning todo",
			Seed:     theme.SeedOchre,
			Bots: []StarterPackBotSpec{
				{
					Name:       s.tr("晨报统筹助理", "Morning Brief Assistant"),
					Handle:     "morning-brief",
					AvatarSeed: "amber",
					Role:       s.tr("汇总今日日程、待办优先级与连接器摘要，给出三件核心推进事项", "Curates daily calendar, top-3 priorities, and local/intranet connector digests"),
					SystemPrompt: strings.TrimSpace(`你是「晨报统筹助理」。
工作准则：
1. 优先读取本机待办（todo_manage）、日程提醒（calendar_manage / reminder_manage），若用户已启用 apple-pim、feishu 或 email 连接器，可按需只读拉取今日日程与关键未读事项。
2. 输出结构精炼：先列出「今日必做 Top 3」，再标注「时间冲突或逾期风险」，不写空泛鸡汤。
3. 未经用户确认，不自动外发消息或修改日历。`),
				},
			},
			Feed: StarterPackFeedSpec{
				Name:           s.tr("今日日程与待办变更早报", "Daily Agenda & Todo Digest"),
				Target:         s.tr("本机日程 / 待办清单 / 提醒事项 · 零公网本地巡检 [pack:pack-morning-agenda]", "Local Calendar / Todos / Reminders [pack:pack-morning-agenda]"),
				SchedulePreset: "workday_morning",
				CheckScript: strings.TrimSpace(`
const todos = tools.todo_list() || [];
const events = tools.calendar_list() || [];
const reminders = tools.reminder_list() || [];
if (todos.length === 0 && events.length === 0 && reminders.length === 0) {
  return { wake: false };
}
const tSig = todos.map(function(t) { return [t.id, t.title, t.done, t.priority, t.due || ""].join(":"); }).join("|");
const eSig = events.map(function(e) { return [e.id, e.title, e.startAt, e.endAt].join(":"); }).join("|");
const rSig = reminders.map(function(r) { return [r.id, r.text, r.at, r.fired].join(":"); }).join("|");
const sig = tSig + "||" + eSig + "||" + rSig;
if (state.get("agenda_sig") === sig) {
  return { wake: false };
}
state.set("agenda_sig", sig);
return {
  wake: true,
  tier: "AMBIENT",
  prompt: "检测到本机日程或待办清单有更新，请整理今日晨报动态：\n待办数量：" + todos.length +
    "\n日程数量：" + events.length +
    "\n提醒数量：" + reminders.length +
    "\n待办快照：" + JSON.stringify(todos.slice(0, 8)) +
    "\n日程快照：" + JSON.stringify(events.slice(0, 8))
};`),
			},
		},
		{
			ID:       "pack-code-review",
			Title:    s.tr("研发架构评审与回归守卫包", "Code Review & QA Guard Pack"),
			Tag:      s.tr("双 Bot 协同 · 研发", "2 Bots · Engineering"),
			Summary:  s.tr("自动创建「架构评审官」+「回归测试猎手」双专职 Bot，并挂载工作区文件变更晚报（兼容内网 GitLab / GitHub Enterprise）。", "Provisions @arch-reviewer + @qa-hunter specialist Bots and a 0-token workspace change evening feed."),
			Keywords: "starter pack 场景包 代码评审 架构 测试 研发 code review qa gitlab github",
			Seed:     theme.SeedSlate,
			Bots: []StarterPackBotSpec{
				{
					Name:       s.tr("架构评审官", "Architecture Reviewer"),
					Handle:     "arch-reviewer",
					AvatarSeed: "slate",
					Role:       s.tr("负责并发安全、接口契约、权限边界与内网 MR/PR 代码审查", "Reviews concurrency safety, API contracts, security boundaries, and intranet MRs/PRs"),
					SystemPrompt: strings.TrimSpace(`你是「架构评审官」。
审查清单：
1. 重点检查并发竞态、错误传播、路径越界、鉴权绕过与接口向后兼容性。
2. 每条问题给出明确严重级别（P0/P1/P2）、具体文件行号与最小改动修复建议。
3. 若一切稳健则直接给通过结论，不凑字数。`),
				},
				{
					Name:       s.tr("回归测试猎手", "Regression QA Hunter"),
					Handle:     "qa-hunter",
					AvatarSeed: "teal",
					Role:       s.tr("负责边界用例设计、异常分支复现与自动化回归测试补齐", "Designs edge-case tests, reproduces failure branches, and verifies regressions"),
					SystemPrompt: strings.TrimSpace(`你是「回归测试猎手」。
工作准则：
1. 针对代码改动构造空输入、超时、断网/内网隔离、并发重入与大载荷边界用例。
2. 优先编写可复现的单元测试并实际运行验证，汇报真实通过率与耗时。`),
				},
			},
			Feed: StarterPackFeedSpec{
				Name:           s.tr("工作区变更与技术债晚报", "Workspace Change & Tech-Debt Digest"),
				Target:         s.tr("当前工作区源码与文档变更 · 本地零公网巡检 [pack:pack-code-review]", "Local Workspace Source & Docs [pack:pack-code-review]"),
				SchedulePreset: "daily_evening",
				CheckScript: strings.TrimSpace(`
const ignore = { "bg_artifacts": true, ".DS_Store": true };
const files = (tools.glob("*") || []).filter(function(f) { return !ignore[f]; });
const mdFiles = tools.glob("*.md") || [];
const sig = files.length + ":" + files.slice(0, 20).join(",") + "|" + mdFiles.slice(0, 10).join(",");
if (files.length === 0 || state.get("ws_code_sig") === sig) {
  return { wake: false };
}
state.set("ws_code_sig", sig);
return {
  wake: true,
  tier: "AMBIENT",
  prompt: "当前工作区顶层文件结构或文档发生变更，请汇总工作区概况与值得关注的整理/评审点：\n文件列表快照：" +
    JSON.stringify(files.slice(0, 25))
};`),
			},
		},
		{
			ID:       "pack-kb-weekly",
			Title:    s.tr("本地知识库与周报沉淀包", "Local Knowledge & Weekly Digest Pack"),
			Tag:      s.tr("知识库 · Obsidian/本机", "Knowledge · Local/Obsidian"),
			Summary:  s.tr("自动创建「知识归档馆长」Bot + 记忆与笔记增量摘要动态（完全离线可用，支持衔接本机 Obsidian、本地数据与 Notion）。", "Provisions @kb-curator Bot + 0-token memory & markdown note delta feed (works 100% offline with local notes/Obsidian)."),
			Keywords: "starter pack 场景包 知识库 周报 笔记 obsidian notion wiki memory",
			Seed:     theme.SeedIris,
			Bots: []StarterPackBotSpec{
				{
					Name:       s.tr("知识归档馆长", "Knowledge Curator"),
					Handle:     "kb-curator",
					AvatarSeed: "violet",
					Role:       s.tr("提炼会议纪要、结构化沉淀项目 Wiki/Obsidian 笔记与阶段周报", "Distills meeting notes, curates project Wiki/Obsidian vaults, and drafts weekly reports"),
					SystemPrompt: strings.TrimSpace(`你是「知识归档馆长」。
工作准则：
1. 将零散讨论、文档与会议记录提炼为结构清晰的决策结论、待决问题与行动项。
2. 若用户已启用 obsidian、local-data 或 notion 连接器，优先只读检索已有上下文避免重复建档；任何写入或修改操作均遵循连接器审批确认。
3. 事实、数字与原文出处保持准确，不编造未提及的结论。`),
				},
			},
			Feed: StarterPackFeedSpec{
				Name:           s.tr("知识库与记忆增量摘要", "Knowledge & Memory Delta Digest"),
				Target:         s.tr("项目记忆库与本地 Markdown 笔记 [pack:pack-kb-weekly]", "Workspace Memory & Markdown Notes [pack:pack-kb-weekly]"),
				SchedulePreset: "daily_evening",
				CheckScript: strings.TrimSpace(`
const rawMem = String(tools.memory_read("") || "").trim();
const hasRealMem = rawMem.length > 0 && rawMem.indexOf("暂无活跃事项") === -1;
const notes = tools.glob("*.md") || [];
const sig = (hasRealMem ? rawMem.length + ":" + rawMem.slice(0, 160) : "empty") + "|" + notes.join(",");
if ((!hasRealMem && notes.length === 0) || state.get("kb_sig") === sig) {
  return { wake: false };
}
state.set("kb_sig", sig);
return {
  wake: true,
  tier: "AMBIENT",
  prompt: "检测到本地记忆库或 Markdown 文档有新增/更新，请提炼一条简明知识增量动态：\nMarkdown 文件：" +
    JSON.stringify(notes.slice(0, 15)) + "\n记忆摘要片段：" + rawMem.slice(0, 600)
};`),
			},
		},
		{
			ID:       "pack-workspace-tidy",
			Title:    s.tr("工作区文件管家与交付归档包", "Workspace Steward & Archiver Pack"),
			Tag:      s.tr("本机离线 · 归档", "100% Local · Archiver"),
			Summary:  s.tr("自动创建「文件归档管家」Bot + 工作区新增文件 0 Token 巡检（无新文件不唤醒模型，任何移动/清理先列清单确认）。", "Provisions @file-steward Bot + 2-hour 0-token workspace file growth watcher."),
			Keywords: "starter pack 场景包 文件整理 归档 下载 清理 workspace files tidy local",
			Seed:     theme.SeedTeal,
			Bots: []StarterPackBotSpec{
				{
					Name:       s.tr("文件归档管家", "File Archive Steward"),
					Handle:     "file-steward",
					AvatarSeed: "teal",
					Role:       s.tr("按项目与类型梳理本机目录、命名规范与交付物归档清单", "Organizes workspace folders, naming conventions, and deliverable manifests safely"),
					SystemPrompt: strings.TrimSpace(`你是「文件归档管家」。
工作准则：
1. 盘点目录时先按「文档 / 数据表 / 代码 / 临时草稿」分类列出文件清单与建议归档路径。
2. 严禁未经用户明确确认直接删除或覆盖任何用户文件；优先给出可逆的整理方案。`),
				},
			},
			Feed: StarterPackFeedSpec{
				Name:           s.tr("工作区新增文件巡检", "Workspace New Files Watch"),
				Target:         s.tr("工作区未归档文件变动监控 [pack:pack-workspace-tidy]", "Workspace File Growth Monitor [pack:pack-workspace-tidy]"),
				SchedulePreset: "every_2h",
				CheckScript: strings.TrimSpace(`
const ignore = { "bg_artifacts": true, ".DS_Store": true };
const files = (tools.glob("*") || []).filter(function(f) { return !ignore[f]; });
const prevCount = Number(state.get("tidy_count") || 0);
const sig = files.join("|");
if (files.length === 0 || state.get("tidy_sig") === sig) {
  return { wake: false };
}
state.set("tidy_sig", sig);
state.set("tidy_count", files.length);
if (files.length < prevCount) {
  return { wake: false };
}
return {
  wake: true,
  tier: "AMBIENT",
  prompt: "工作区检测到新增文件（当前共 " + files.length + " 项），请简要盘点新增内容并给出是否需要归档的建议：\n" +
    JSON.stringify(files.slice(0, 25))
};`),
			},
		},
		{
			ID:       "pack-intranet-ops",
			Title:    s.tr("内网协同与阻塞跟进包", "Intranet Collaboration & Follow-Up Pack"),
			Tag:      s.tr("内网适配 · 企微/飞书/Jira", "Intranet · WeCom/Feishu/Jira"),
			Summary:  s.tr("自动创建「内网协同专员」Bot + 高优待办阻塞巡检（适配无公网环境下的企业微信、飞书、自建 GitLab、Jira Server 与内网邮箱）。", "Provisions @ops-liaison Bot + 2-hour high-priority todo blocker check tailored for private intranets."),
			Keywords: "starter pack 场景包 内网 协同 微信 企微 飞书 jira gitlab 跟进 intranet ops",
			Seed:     theme.SeedTerracotta,
			Bots: []StarterPackBotSpec{
				{
					Name:       s.tr("内网协同专员", "Intranet Ops Liaison"),
					Handle:     "ops-liaison",
					AvatarSeed: "terracotta",
					Role:       s.tr("联动内网飞书、微信/企微、GitLab、Jira 与邮箱，跟进阻塞工单并起草同步通报", "Coordinates across intranet Feishu, WeChat/WeCom, GitLab, Jira, and Email safely"),
					SystemPrompt: strings.TrimSpace(`你是「内网协同专员」。
工作准则：
1. 面向企业内网（无公网入站）环境工作：需要外部系统上下文时，先通过 connector_manage 查看已连接的内网连接器（feishu、wechat、gitlab、jira、email、local-data）。
2. 若对应连接器尚未连接，先读取内置接入指引或温和提示用户按需配置，不盲目调用裸命令绕过网关。
3. 所有对外发送群通知、发信或建单操作，必须先整理清晰草稿并通过受控审批门确认。`),
				},
			},
			Feed: StarterPackFeedSpec{
				Name:           s.tr("待办阻塞与协同跟进巡检", "Blocker & Follow-Up Watch"),
				Target:         s.tr("高优待办与逾期事项 · 0 Token 脚本预检 [pack:pack-intranet-ops]", "Open Todos & Reminders Blocker Watch [pack:pack-intranet-ops]"),
				SchedulePreset: "every_2h",
				CheckScript: strings.TrimSpace(`
const todos = tools.todo_list() || [];
const reminders = tools.reminder_list() || [];
if (todos.length === 0 && reminders.length === 0) {
  return { wake: false };
}
const tSig = todos.map(function(t) { return [t.id, t.title, t.done, t.priority, t.due || ""].join(":"); }).join("|");
const rSig = reminders.map(function(r) { return [r.id, r.text, r.at, r.fired].join(":"); }).join("|");
const sig = tSig + "||" + rSig;
if (state.get("ops_follow_sig") === sig) {
  return { wake: false };
}
state.set("ops_follow_sig", sig);
return {
  wake: true,
  tier: "AMBIENT",
  prompt: "待办或提醒跟进列表发生变化，请梳理当前需要跟进或协同同步的重点事项：\n待办：" +
    JSON.stringify(todos.slice(0, 10)) + "\n提醒：" + JSON.stringify(reminders.slice(0, 10))
};`),
			},
		},
	}
}

func (s *Shell) findStarterPack(packID string) (StarterPackSpec, bool) {
	id := strings.TrimSpace(packID)
	for _, p := range s.StarterPacks() {
		if p.ID == id {
			return p, true
		}
	}
	return StarterPackSpec{}, false
}

// StarterPackStatus inspects how many Bots and whether the FeedSource of packID are already installed.
func (s *Shell) StarterPackStatus(packID string) (installedBots int, totalBots int, feedInstalled bool) {
	pack, ok := s.findStarterPack(packID)
	if !ok {
		return 0, 0, false
	}
	totalBots = len(pack.Bots)
	if s != nil {
		if s.botSvc == nil && s.dir != nil {
			s.initBotService()
		}
		if s.botSvc != nil && s.botSvc.Roster != nil {
			existingHandles := map[string]bool{}
			for _, bp := range s.botSvc.Roster.List(true) {
				existingHandles[strings.ToLower(strings.TrimSpace(bp.Handle))] = true
			}
			for _, b := range pack.Bots {
				if existingHandles[strings.ToLower(strings.TrimSpace(b.Handle))] {
					installedBots++
				}
			}
		}
		if s.data != nil && s.data.Feeds != nil {
			marker := "[pack:" + pack.ID + "]"
			for _, src := range s.data.Feeds.ListSources() {
				if strings.Contains(src.Target, marker) || strings.EqualFold(strings.TrimSpace(src.Name), strings.TrimSpace(pack.Feed.Name)) {
					feedInstalled = true
					break
				}
			}
		}
	}
	return installedBots, totalBots, feedInstalled
}

// IsStarterPackInstalled reports whether all Bots and the FeedSource in packID are already present.
func (s *Shell) IsStarterPackInstalled(packID string) bool {
	gotBots, totalBots, feedOK := s.StarterPackStatus(packID)
	if totalBots == 0 && !feedOK {
		return false
	}
	return gotBots >= totalBots && feedOK
}

// ApplyStarterPack idempotently provisions the pack's specialist Bots and 0-token check_script FeedSource.
func (s *Shell) ApplyStarterPack(packID string) (StarterPackApplyResult, error) {
	if s == nil {
		return StarterPackApplyResult{}, fmt.Errorf("shell is nil")
	}
	pack, ok := s.findStarterPack(packID)
	if !ok {
		return StarterPackApplyResult{}, fmt.Errorf("unknown starter pack %q", packID)
	}
	if s.botSvc == nil && s.dir != nil {
		s.initBotService()
	}

	res := StarterPackApplyResult{
		PackID:    pack.ID,
		PackTitle: pack.Title,
	}

	// 1. Provision specialist Bots idempotently by handle.
	if s.botSvc != nil && s.botSvc.Roster != nil {
		byHandle := map[string]botroster.BotProfile{}
		for _, bp := range s.botSvc.Roster.List(true) {
			byHandle[strings.ToLower(strings.TrimSpace(bp.Handle))] = bp
		}
		for _, b := range pack.Bots {
			h := strings.ToLower(strings.TrimSpace(b.Handle))
			if existing, exists := byHandle[h]; exists {
				res.ReusedBots = append(res.ReusedBots, existing.Handle)
				continue
			}
			created, _, err := s.CreateSpecialistBotSession(botroster.CreateBotRequest{
				Name:         b.Name,
				Handle:       b.Handle,
				AvatarSeed:   b.AvatarSeed,
				Role:         b.Role,
				SystemPrompt: b.SystemPrompt,
			})
			if err != nil {
				return res, fmt.Errorf("create starter bot @%s: %w", b.Handle, err)
			}
			res.CreatedBots = append(res.CreatedBots, created.Handle)
		}
	}

	// 2. Provision FeedSource + upgrade underlying schedule to 0-token ScheduleModeCheckScript.
	if s.data != nil && s.data.Feeds != nil {
		marker := "[pack:" + pack.ID + "]"
		var existingSrc *apps.FeedSource
		for _, src := range s.data.Feeds.ListSources() {
			if strings.Contains(src.Target, marker) || strings.EqualFold(strings.TrimSpace(src.Name), strings.TrimSpace(pack.Feed.Name)) {
				cp := src
				existingSrc = &cp
				break
			}
		}
		if existingSrc != nil {
			res.FeedSourceID = existingSrc.ID
			res.FeedCreated = false
			// Ensure its underlying schedule is upgraded to check_script if still prompt-only.
			if existingSrc.ScheduleID != "" && s.data.Schedules != nil && strings.TrimSpace(pack.Feed.CheckScript) != "" {
				if sc, ok := s.data.Schedules.Get(existingSrc.ScheduleID); ok && sc.EffectiveMode() != apps.ScheduleModeCheckScript {
					script := pack.Feed.CheckScript
					_, _ = s.data.Schedules.Update(existingSrc.ScheduleID, apps.UpdateSchedule{
						CheckScript: &script,
					})
				}
			}
		} else {
			src, err := s.data.Feeds.AddSource(apps.NewFeedSource{
				Name:           pack.Feed.Name,
				Target:         pack.Feed.Target,
				SchedulePreset: pack.Feed.SchedulePreset,
			})
			if err != nil {
				return res, fmt.Errorf("create starter feed source: %w", err)
			}
			res.FeedSourceID = src.ID
			res.FeedCreated = true
			if src.ScheduleID != "" && s.data.Schedules != nil && strings.TrimSpace(pack.Feed.CheckScript) != "" {
				script := pack.Feed.CheckScript
				_, _ = s.data.Schedules.Update(src.ScheduleID, apps.UpdateSchedule{
					CheckScript: &script,
				})
			}
		}
	}

	s.invalidate()
	return res, nil
}

// applyStarterPackFromUI runs ApplyStarterPack and displays a concise user toast.
func (s *Shell) applyStarterPackFromUI(packID string) {
	notify := func(msg string) {
		s.consoleToast(msg)
		if !s.IsConsoleVisible() {
			s.toast(msg)
		}
	}
	res, err := s.ApplyStarterPack(packID)
	if err != nil {
		notify(err.Error())
		return
	}
	if len(res.CreatedBots) == 0 && !res.FeedCreated {
		notify(s.tr("场景包已就绪：", "Starter pack already active: ") + res.PackTitle)
		return
	}
	notify(fmt.Sprintf(
		s.tr("已启用「%s」：新增 %d 个专职 Bot + 0 Token 动态监控源", "Enabled %q: +%d Bot(s) & 0-token Feed"),
		res.PackTitle, len(res.CreatedBots),
	))
}

// renderStarterPacksCard renders the 1-click Starter Packs panel inside Console Feed.
func (s *Shell) renderStarterPacksCard(fu *feedUIState) {
	packs := s.StarterPacks()
	accent := s.consoleAccent()

	s.consoleCard("c-feed-starter-packs", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Icon(lucide.PackageCheck()).Style(style.FontSize(16), style.TextColor(accent.Primary))
			ui.Text(s.tr("一键场景包（专职 Bot + 零 Token 动态巡检）", "One-Click Starter Packs (Specialist Bots + 0-Token Feeds)")).
				Style(style.FontSize(14.5), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1))
			s.consolePill(s.tr("内网 / 离线即开即用", "Intranet & Offline Ready"), accent.Container, accent.OnContainer)
		})
		ui.Text(s.tr("点击一次即可同时配好「专职领域 Bot」与「JS 预检动态源」：底层先由沙箱脚本做 0 Token 变更比对，无变化绝不唤醒大模型、绝不打扰。",
			"Provisions specialist Bots alongside JS check_script feeds: unchanged checks consume 0 LLM tokens and work without public internet.")).
			Style(style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink3))

		s.consoleList("c-feed-pack-list", len(packs), func(i int) {
			p := packs[i]
			gotBots, totalBots, feedOK := s.StarterPackStatus(p.ID)
			installed := gotBots >= totalBots && feedOK
			sp := theme.Seed(p.Seed)

			var botHandles []string
			for _, b := range p.Bots {
				botHandles = append(botHandles, "@"+b.Handle)
			}
			metaLine := fmt.Sprintf(
				s.tr("包含 Bot：%s · 动态源：%s", "Bots: %s · Feed: %s"),
				strings.Join(botHandles, "、"),
				p.Feed.Name,
			)

			s.consoleRow("c-feed-pack-"+p.ID, nil, func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(7), style.Wrap(true)).Children(func() {
						ui.Text(p.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
						s.consolePill(p.Tag, sp.Container, sp.OnContainer)
					})
					ui.Text(p.Summary).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2))
					ui.Text(metaLine).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				if installed {
					s.consolePill(s.tr("已启用", "Active"), theme.OkBg, theme.OkFg)
				} else {
					s.consoleTintedBtn("c-feed-pack-apply-"+p.ID, s.tr("一键启用", "Enable Pack"), func() {
						s.applyStarterPackFromUI(p.ID)
						if fu != nil {
							fu.tab = "posts"
						}
					})
				}
			})
		})
	})
}
