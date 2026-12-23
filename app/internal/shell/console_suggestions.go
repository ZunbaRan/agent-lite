package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// consoleSugItem represents one contextual suggestion chip above the Board/IM composer.
type consoleSugItem struct {
	label  string
	prompt string
	fill   bool
	chip   capability.Chip
}

// projectDisplayTitle resolves a mounted or stored project ID into its user-facing title.
func (s *Shell) projectDisplayTitle(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if s.mem != nil {
		resolved := s.mem.ResolveProjectAlias(id)
		if p, err := s.mem.GetProject(resolved); err == nil && strings.TrimSpace(p.Title) != "" {
			return strings.TrimSpace(p.Title)
		}
	}
	return id
}

// consoleComposerSuggestions computes up to 3 context-aware suggestions for the
// active chat session:
//   - After conversation turns: Layer 1 async LLM contextual follow-ups first,
//     then agent show_chips, then turn-content-derived follow-ups.
//   - On a brand-new / empty chat: dynamically grounded in the active session's
//     role (specialist Bot, Bot Group, mounted Project) or live workspace state
//     (open todos, active projects, specialist bots, time of day).
func (s *Shell) consoleComposerSuggestions() []consoleSugItem {
	if s.chat.running || s.console.attachMenuOpen || s.needsSetup() || s.isWorkbenchSessionActive() {
		return nil
	}

	var out []consoleSugItem
	seen := map[string]bool{}
	add := func(it consoleSugItem) {
		if len(out) >= 3 {
			return
		}
		lbl := strings.TrimSpace(it.label)
		if lbl == "" {
			return
		}
		key := strings.ToLower(lbl)
		if seen[key] {
			return
		}
		seen[key] = true
		it.label = lbl
		if it.prompt == "" && it.chip.ID == "" {
			it.prompt = lbl
		}
		out = append(out, it)
	}

	if len(s.chat.msgs) > 0 {
		// While async Layer 1 LLM SuggestNext is in flight right after TurnDone or
		// session restore, hold briefly so stale fallback chips don't double-jump.
		if s.panelPendingNextSugs() {
			return nil
		}
		if s.settings.get().smartSuggestEnabled() && len(s.sug.nextItems) > 0 {
			for _, it := range s.sug.nextItems {
				add(consoleSugItem{label: it.Prompt, prompt: it.Prompt})
			}
			if len(out) > 0 {
				return out
			}
		}
		if s.chat.turnHadChips && len(s.chat.chips) > 0 {
			for _, ch := range s.chat.chips {
				lbl := s.localizeChipLabel(ch)
				add(consoleSugItem{label: lbl, chip: ch})
			}
			if len(out) > 0 {
				return out
			}
		}
		s.deriveTurnContextualSuggestions(add)
		return out
	}

	s.deriveEmptySessionSuggestions(add)
	return out
}

// deriveTurnContextualSuggestions derives context-sensitive follow-ups from the
// latest user/assistant turn when LLM SuggestNext is disabled or unavailable.
func (s *Shell) deriveTurnContextualSuggestions(add func(consoleSugItem)) {
	uText, aText := s.latestTurnText()
	combined := strings.ToLower(uText + "\n" + aText)
	zh := s.uiChinese || containsCJK(uText+aText)
	tr := func(cn, en string) string {
		if zh {
			return cn
		}
		return en
	}

	rec := s.activeSession()
	mounts := normalizedMounts(rec)
	aTrim := strings.TrimSpace(aText)
	askedQuestion := strings.HasSuffix(aTrim, "？") || strings.HasSuffix(aTrim, "?") ||
		strings.Contains(aTrim, "要不要") || strings.Contains(aTrim, "是否需要") || strings.Contains(aTrim, "还是")

	if askedQuestion {
		add(consoleSugItem{label: tr("按你建议的方案继续推进", "Proceed with your recommended approach")})
	}

	switch {
	case containsAny(combined, "bug", "error", "panic", "crash", "报错", "异常", "失败", "卡死", "不生效", "修复"):
		add(consoleSugItem{label: tr("定位根因并给出具体修复步骤", "Pinpoint the root cause and fix steps")})
		add(consoleSugItem{label: tr("列出还需要排查的边界情况", "List remaining edge cases to check")})
		add(consoleSugItem{label: tr("把这个问题记入待办跟进", "Track this issue as a todo")})

	case containsAny(combined, "项目", "project", "团队", "server", "同步", "synced", "快照", "提案"):
		if len(mounts) > 0 {
			title := oneLine(s.projectDisplayTitle(mounts[0]), 14)
			add(consoleSugItem{label: fmt.Sprintf(tr("梳理「%s」下一步行动项", "Outline next actions for %q"), title)})
		} else {
			add(consoleSugItem{label: tr("查看当前项目的待推进事项", "Check open action items across projects")})
		}
		add(consoleSugItem{label: tr("把刚才讨论的结论沉淀到笔记", "Save the key takeaways as a note")})
		add(consoleSugItem{label: tr("拆解成可执行的待办清单", "Break this down into actionable todos")})

	case containsAny(combined, "代码", "架构", "接口", "函数", "性能", "sql", "api", "diff", "refactor", "并发"):
		add(consoleSugItem{label: tr("检查边界条件与潜在风险", "Check edge cases and potential risks")})
		add(consoleSugItem{label: tr("整理成简明的落地步骤清单", "Turn this into a concise implementation checklist")})
		add(consoleSugItem{label: tr("给出可直接验证的测试方案", "Provide a concrete verification plan")})

	case containsAny(combined, "待办", "todo", "任务", "日程", "提醒", "计划", "安排", "schedule", "remind"):
		add(consoleSugItem{label: tr("按优先级排一下先做哪一件", "Prioritize what to tackle first")})
		add(consoleSugItem{label: tr("开启 25 分钟专注计时推进第一项", "Start a 25-minute focus timer on item #1")})
		add(consoleSugItem{label: tr("查看还有哪些未完成待办", "Show remaining open todos")})

	case containsAny(combined, "方案", "报告", "文案", "邮件", "汇报", "总结", "纪要", "draft", "summary"):
		add(consoleSugItem{label: tr("精简成可直接发出的定稿版本", "Tighten into a ready-to-send version")})
		add(consoleSugItem{label: tr("把核心行动项提取成待办", "Extract action items into todos")})
		add(consoleSugItem{label: tr("把这份内容保存为笔记", "Save this as a note")})
	}

	add(consoleSugItem{label: tr("提炼刚才对话的结论与下一步", "Summarize takeaways and next steps")})
	add(consoleSugItem{label: tr("把关键行动项拆成待办", "Turn key actions into todos")})
	add(consoleSugItem{label: tr("展开讲讲具体细节", "Elaborate on the key details")})
}

// deriveEmptySessionSuggestions generates live workspace-grounded starter pills
// when a chat has 0 messages (tailored to Bot role, Group, Mounted Project, or
// live Todos / Projects / Bots / Time of Day).
func (s *Shell) deriveEmptySessionSuggestions(add func(consoleSugItem)) {
	rec := s.activeSession()

	// 1. Specialist Bot 1-on-1 chat: ground starters in this Bot's actual specialty.
	if rec != nil && rec.Kind == "bot" && rec.BotID != "" {
		b := s.botProfileOrStub(rec.BotID)
		roleLow := strings.ToLower(b.Name + " " + b.Role + " " + b.SystemPrompt)
		switch {
		case containsAny(roleLow, "bug", "排查", "缺陷", "测试", "qa", "猎手"):
			add(consoleSugItem{label: s.tr("帮你结构化记录并排查一个新发现的异常", "Log and root-cause a newly observed bug")})
			add(consoleSugItem{label: s.tr("梳理当前改动最容易踩坑的边界用例", "List high-risk edge cases for recent changes")})
			add(consoleSugItem{label: s.tr("按严重级别盘点近期需要优先修复的问题", "Triage top issues by severity")})
		case containsAny(roleLow, "架构", "评审", "代码", "arch", "review"):
			add(consoleSugItem{label: s.tr("评审一段设计方案的并发与扩展性风险", "Review concurrency and scaling risks in a design")})
			add(consoleSugItem{label: s.tr("对比两种实现路径的复杂度与取舍", "Compare trade-offs between two implementation approaches")})
			add(consoleSugItem{label: s.tr("帮我制定模块重构的安全拆分步骤", "Plan safe incremental refactoring steps")})
		case containsAny(roleLow, "文档", "写作", "文案", "doc", "纪要"):
			add(consoleSugItem{label: s.tr("把零散要点整理成结构清晰的方案文档", "Turn rough notes into a structured spec")})
			add(consoleSugItem{label: s.tr("帮我润色一段对外沟通或汇报文字", "Polish a draft message or status update")})
			add(consoleSugItem{label: s.tr("提炼一份长材料里的关键结论", "Distill key takeaways from long material")})
		default:
			if role := strings.TrimSpace(b.Role); role != "" {
				add(consoleSugItem{label: fmt.Sprintf(s.tr("围绕「%s」帮我推进一项任务", "Help me with a task in %q"), oneLine(role, 14))})
			}
			add(consoleSugItem{label: fmt.Sprintf(s.tr("介绍一下 %s 最擅长的协作方式", "Show how %s can help best"), oneLine(b.Name, 12))})
			add(consoleSugItem{label: s.tr("帮我把当前目标拆成可执行步骤", "Break my current goal into concrete steps")})
		}
		return
	}

	// 2. Multi-Bot Group chat.
	if rec != nil && rec.Kind == "bot_group" {
		add(consoleSugItem{label: s.tr("请各位从各自专业视角评估当前方案的风险", "Have each bot assess risks from their specialty")})
		add(consoleSugItem{label: s.tr("围绕一个目标分工拆解执行步骤", "Split a goal into tasks across specialists")})
		add(consoleSugItem{label: s.tr("汇总各方建议并给出统一结论", "Synthesize everyone's input into one decision")})
		return
	}

	// 3. Project-mounted conversation: reference the actual mounted project by name.
	mounts := normalizedMounts(rec)
	if len(mounts) > 0 {
		title := oneLine(s.projectDisplayTitle(mounts[0]), 16)
		add(consoleSugItem{label: fmt.Sprintf(s.tr("梳理「%s」当前进展与卡点", "Review progress and blockers in %q"), title)})
		add(consoleSugItem{label: fmt.Sprintf(s.tr("检索「%s」资料并整理下一步待办", "Search %q notes and list next todos"), title)})
		add(consoleSugItem{label: s.tr("把今天要推进的事项排个优先级", "Prioritize what to move forward today")})
		return
	}

	// 4. Main Chat / unmounted new chat: ground in real live todos, projects, bots & time of day.
	if s.data != nil && s.data.Todos != nil {
		open := s.data.Todos.List(apps.FilterOpen)
		if len(open) == 1 && strings.TrimSpace(open[0].Title) != "" {
			add(consoleSugItem{label: fmt.Sprintf(s.tr("推进待办「%s」", "Work on todo %q"), oneLine(open[0].Title, 16))})
		} else if len(open) > 1 {
			add(consoleSugItem{label: fmt.Sprintf(s.tr("梳理当前 %d 项未完成待办的优先级", "Prioritize my %d open todos"), len(open))})
		}
	}

	if s.mem != nil {
		projs := s.mem.ListProjects(false)
		if len(projs) > 0 {
			slices.SortFunc(projs, func(a, b memory.ProjectMeta) int {
				return b.UpdatedAt.Compare(a.UpdatedAt)
			})
			top := oneLine(projs[0].Title, 16)
			if top != "" {
				add(consoleSugItem{label: fmt.Sprintf(s.tr("看看「%s」接下来该推进什么", "Check next steps for project %q"), top)})
			}
		}
	}

	if s.botSvc != nil && s.botSvc.Roster != nil {
		for _, b := range s.botSvc.Roster.List(false) {
			if !b.IsMain && !b.Stopped && strings.TrimSpace(b.Handle) != "" {
				add(consoleSugItem{
					label:  fmt.Sprintf(s.tr("让 @%s 协同处理一项专项任务", "Delegate a task to @%s"), b.Handle),
					prompt: fmt.Sprintf("@%s ", b.Handle),
					fill:   true,
				})
				break
			}
		}
	}

	hour := 12
	if s.data != nil {
		hour = s.data.Now().Hour()
	}
	switch {
	case hour < 12:
		add(consoleSugItem{label: s.tr("规划今天最值得优先推进的三件事", "Plan the top 3 priorities for today")})
	case hour < 18:
		add(consoleSugItem{label: s.tr("快速理清手头事项与下午推进节奏", "Organize current tasks for the afternoon")})
	default:
		add(consoleSugItem{label: s.tr("复盘今日进展并整理明日待办清单", "Recap today's progress and tomorrow's todos")})
	}
	add(consoleSugItem{label: s.tr("帮我把一个想法快速拆成行动清单", "Turn an idea into a concrete action checklist")})
	add(consoleSugItem{label: s.tr("记录一条灵感或备忘到笔记", "Capture a quick thought into notes")})
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func (s *Shell) activateConsoleSuggestion(it consoleSugItem) {
	if it.fill {
		s.setConsoleDraft(it.prompt)
		s.focusInput = true
		s.invalidate()
		return
	}
	if it.chip.ID != "" {
		s.runChip(it.chip)
		s.invalidate()
		return
	}
	if strings.TrimSpace(it.prompt) != "" {
		s.consoleSendIM(it.prompt)
	}
}

// renderConsoleComposerSuggestions renders context-aware suggestion chips above
// the Board/IM composer with a staggered float-up entrance animation, and hides
// them immediately as soon as the user starts typing in the input box.
//
// Holding a calm 30px shelf prevents the chat viewport and input capsule from
// jumping vertically on the first keystroke, on Send, or on TurnDone.
func (s *Shell) renderConsoleComposerSuggestions(inSig *ui.Signal[string]) {
	ui.Box().Key("c-chat-sugs-slot").Style(
		style.Width(style.Fill), style.MinHeight(30), style.NoShrink(true),
	).Children(func() {
		ui.Show(func() bool {
			_ = s.revSig().Get()
			_ = s.streamBusySig().Get()
			draft := ""
			if inSig != nil {
				draft = inSig.Get()
			} else {
				draft = s.console.inputDraft
			}
			if s.chat.running || s.console.attachMenuOpen || s.needsSetup() {
				return false
			}
			// Hide immediately the moment the user types anything or attaches a file.
			if draft != "" || s.hasPendingAttachments() {
				return false
			}
			return len(s.consoleComposerSuggestions()) > 0
		}, func() {
			sugs := s.consoleComposerSuggestions()
			if len(sugs) == 0 {
				return
			}
			outer := ui.Box().Key("c-chat-sugs-wrap").Style(style.Width(style.Fill), style.NoShrink(true))
			if s.panel != nil {
				outer.Style(
					style.Enter(style.Opacity(0)),
					style.Exit(style.Opacity(0)),
					ui.Animate(&ui.Transition{
						Opacity:      true,
						Animation:    ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut},
						ExitDuration: 130 * time.Millisecond,
						ExitEase:     curveOut,
					}),
				)
			}
			outer.Children(func() {
				seq := s.sug.revealSeq
				row := ui.Row().Key(fmt.Sprintf("c-chat-sugs-%d", seq)).Style(style.Gap(8), style.Wrap(true))
				row.Children(func() {
					for i, sug := range sugs {
						sug := sug
						chip := ui.Box().Key(fmt.Sprintf("csug-%d-%d-%s", seq, i, sug.label)).Style(
							style.Height(30), style.Padding(0, 12), style.Radius(10), style.Align(style.Center),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
							style.Hover(style.Background(theme.SurfaceHigh)),
							style.Pressed(style.Scale(0.97)),
							style.Cursor(style.CursorPointer),
						)
						if s.panel != nil {
							delay := time.Duration(i) * 45 * time.Millisecond
							chip.Style(
								style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 10, Scale: 0.96})),
								style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: 4, Scale: 0.98})),
								ui.Animate(&ui.Transition{
									Opacity:      true,
									Pose:         true,
									Animation:    ui.Animation{Duration: 250 * time.Millisecond, Delay: delay, Ease: ui.EaseOut},
									ExitDuration: 120 * time.Millisecond,
									ExitEase:     curveOut,
								}),
							)
						}
						chip.Role(ui.RoleButton).Label(sug.label).Children(func() {
							ui.Text(sug.label).Style(
								style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2),
								style.SingleLine(true), style.Margin(style.AutoMargin, 0),
							)
						}).OnClick(func() {
							s.activateConsoleSuggestion(sug)
						})
					}
				})
			})
		})
	})
}
