package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ==================== MODE 2 OVERVIEW: ASSISTANT-FIRST 4-CARD BENTO ====================
//
// Validated across 2 zero-context blind UX rounds (docs/chat-lite-card-ia/):
//   - Top Quick Ask bar with embedded clickable Model/Thinking Popover ("思考：低/高/极深/关")
//   - Exactly 4 locked-coordinate Assistant Bento cards (never reordered by MRU)
//   - System status compressed into 1 compact card (<25% visual weight)
//   - Every status badge & footer link acts as a single-source-of-truth portal
//     into the canonical Settings row with highlight & smart Back button.

func (s *Shell) consoleGreetingPrefix() string {
	h := time.Now().Hour()
	switch {
	case h < 12:
		return s.tr("早上好", "Good morning")
	case h < 18:
		return s.tr("下午好", "Good afternoon")
	default:
		return s.tr("晚上好", "Good evening")
	}
}

func (s *Shell) consoleOverviewCardHeader(key, title string, ico *ui.SVG, right func()) {
	accent := s.consoleAccent()
	ui.Row().Key(key).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
		ui.Box().Style(
			style.Width(28), style.Height(28), style.Radius(9),
			style.Background(accent.Container), style.NoShrink(true),
		).Children(func() {
			ui.Icon(ico).Style(style.FontSize(14), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
		})
		ui.Text(title).Style(style.FontSize(14.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
		if right != nil {
			right()
		}
	})
}

func (s *Shell) consolePortalLink(key, label string, onClick func()) {
	accent := s.consoleAccent()
	ui.Row().Key(key).Style(
		style.Padding(4, 8), style.Radius(999), style.Align(style.Center),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(accent.Primary), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleModelCapsuleBtn renders the reusable clickable Model + Thinking Depth
// capsule ("deepseek-v4-flash · 思考：低 ⌄") shared by Overview & Chat header.
func (s *Shell) consoleModelCapsuleBtn(anchor string) {
	ia := iaExt(s)
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	curModel := st.Model
	if curModel == "" {
		curModel = Models[0]
	}
	curThink := wbClampThinkingForModel(curModel, st.Thinking)
	openHere := ia.modelPopOpen && ia.modelPopAnchor == anchor
	bg := theme.SurfaceContainer
	if openHere {
		bg = theme.SecContainer
	}
	label := s.modelCapsuleLabel(curModel, curThink)

	ui.Row().Key("c-mdl-cap-"+anchor).Style(
		style.Height(30), style.Padding(0, 11), style.Radius(999), style.Gap(5), style.Align(style.Center),
		style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Tooltip(s.tr("切换默认模型与思考深度", "Switch default model & thinking depth")).Children(func() {
		ui.Text(label).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
		ui.Icon(lucide.ChevronDown()).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
	}).OnClick(func() {
		wasHere := ia.modelPopOpen && ia.modelPopAnchor == anchor
		s.closeConsolePopovers()
		if !wasHere {
			ia.modelPopOpen = true
			ia.modelPopAnchor = anchor
		}
		s.invalidate()
	})
}

type catalogModelGroup struct {
	providerID string
	title      string
	models     []string
}

func (s *Shell) providerGroupLabel(providerID string) string {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "", "deepseek":
		return "DeepSeek"
	case "openai-codex":
		return s.tr("OpenAI · ChatGPT Plan", "OpenAI · ChatGPT Plan")
	case "openai":
		return "OpenAI"
	case "antigravity":
		return "Google Antigravity · ACP"
	case "claude-subscription":
		return s.tr("Claude 订阅", "Claude Subscription")
	case "anthropic":
		return "Anthropic"
	case "google":
		return "Google Gemini"
	case "github-copilot":
		return "GitHub Copilot"
	case "openrouter":
		return "OpenRouter"
	default:
		if s.settings != nil {
			for _, cp := range s.settings.get().CustomProviders {
				if strings.EqualFold(strings.TrimSpace(cp.ID), providerID) && strings.TrimSpace(cp.DisplayName) != "" {
					return strings.TrimSpace(cp.DisplayName)
				}
			}
		}
		return providerID
	}
}

func (s *Shell) groupedCatalogModels(models []string) []catalogModelGroup {
	hideUnauthedDeepSeek := false
	if s != nil && s.settings != nil {
		st := s.settings.get()
		hideUnauthedDeepSeek = !hasDeepSeekAuth(st) && HasConfiguredModelAuth(st, s.agentDir)
	}
	var groups []catalogModelGroup
	idxByProv := map[string]int{}
	for _, m := range models {
		prov, _ := catalogModelDisplayMeta(m)
		if hideUnauthedDeepSeek && prov == "deepseek" {
			continue
		}
		if idx, ok := idxByProv[prov]; ok {
			groups[idx].models = append(groups[idx].models, m)
			continue
		}
		idxByProv[prov] = len(groups)
		groups = append(groups, catalogModelGroup{
			providerID: prov,
			title:      s.providerGroupLabel(prov),
			models:     []string{m},
		})
	}
	return groups
}

func (s *Shell) modelOptionSubtitle(modelSpec string) string {
	prov, disp := catalogModelDisplayMeta(modelSpec)
	if prov == "deepseek" {
		if strings.Contains(strings.ToLower(modelSpec), "pro") {
			return s.tr("推理更强，适合深度分析与复杂任务", "Stronger reasoning for complex tasks")
		}
		return s.tr("响应更快，适合日常问答", "Fast responses for everyday tasks")
	}
	levels := wbSupportedThinkingLevels(modelSpec)
	lbls := make([]string, 0, len(levels))
	for _, lv := range levels {
		lbls = append(lbls, s.thinkingDepthLabel(lv))
	}
	thinkInfo := strings.Join(lbls, " / ")
	if disp != "" && !strings.HasSuffix(modelSpec, "/"+disp) {
		return fmt.Sprintf("%s · %s%s", disp, s.tr("思考：", "Think: "), thinkInfo)
	}
	return s.tr("思考档位：", "Thinking: ") + thinkInfo
}

// consoleModelPopover renders the lightweight Elev2 Popover for switching
// default model and thinking depth in-place without leaving Overview or Chat.
func (s *Shell) consoleModelPopover(returnView string) {
	ia := iaExt(s)
	if !ia.modelPopOpen {
		return
	}
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	curModel := st.Model
	if curModel == "" {
		curModel = Models[0]
	}
	curThink := wbClampThinkingForModel(curModel, st.Thinking)
	levels := wbSupportedThinkingLevels(curModel)
	groups := s.groupedCatalogModels(Models)

	ui.Column().Key("c-mdl-pop").Style(
		style.Width(340), style.Padding(14, 16), style.Radius(16), style.Gap(10),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Shadow(theme.Elev2),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("默认模型", "Default Model")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
			ui.Box().Key("c-mdl-pop-x").Style(style.Padding(2, 6), style.Radius(999), style.Cursor(style.CursorPointer)).
				Role(ui.RoleButton).Label(s.tr("关闭", "Close")).Children(func() {
				ui.Text("×").Style(style.FontSize(14), style.TextColor(theme.Ink3))
			}).OnClick(func() {
				ia.modelPopOpen = false
				s.invalidate()
			})
		})

		ui.ScrollView().Key("c-mdl-pop-scroll").TrackScroll(s.consoleScrollState("mdl-pop")).Style(style.Width(style.Fill), style.MaxHeight(310)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				for _, grp := range groups {
					grp := grp
					if len(groups) > 1 {
						ui.Text(grp.title).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink3), style.Padding(2, 4, 0, 4))
					}
					for _, m := range grp.models {
						m := m
						act := curModel == m
						bg, fg, fw := theme.SurfaceLow, theme.Ink, style.Weight(500)
						if act {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						sub := s.modelOptionSubtitle(m)
						ui.Row().Key("mpop-m-"+m).Style(
							style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(m).Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
								ui.Text(m).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
								ui.Text(sub).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
							})
							if act {
								ui.Icon(lucide.Check()).Style(style.FontSize(14), style.TextColor(fg), style.NoShrink(true))
							}
						}).OnClick(func() {
							nextThink := wbClampThinkingForModel(m, curThink)
							s.applyDefaultModelThinking(m, nextThink)
							s.consoleToast(s.tr("已切换：", "Switched: ") + s.modelCapsuleLabel(m, nextThink))
						})
					}
				}
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("思考深度", "Thinking")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
			ui.Spacer()
			ui.Row().Style(style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Wrap(true)).Children(func() {
				for _, lv := range levels {
					lv := lv
					act := curThink == lv
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if act {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					lbl := s.thinkingDepthLabel(lv)
					ui.Row().Key("mpop-t-"+lv).Style(
						style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("思考：", "Think: ") + lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						s.applyDefaultModelThinking(curModel, lv)
						s.consoleToast(s.tr("思考深度：", "Thinking: ") + s.modelCapsuleLabel(curModel, lv))
					})
				}
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consolePortalLink("mpop-portal", s.tr("前往完整模型设置 →", "All Model Settings →"), func() {
				s.NavigateToConsoleSetting("models", "default-model", returnView)
			})
		})
	})
}

func (s *Shell) consoleOverviewView() {
	ia := iaExt(s)
	accent := s.consoleAccent()
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}

	var openTodos []apps.Todo
	if s.data != nil && s.data.Todos != nil {
		openTodos = s.data.Todos.List(apps.FilterOpen)
	}
	var upcomingEvents []apps.CalendarEvent
	if s.data != nil && s.data.Calendar != nil {
		upcomingEvents = s.data.Calendar.Upcoming(7)
	}
	var pendingInbox []apps.InboxItem
	if s.data != nil && s.data.Inbox != nil {
		pendingInbox = s.data.Inbox.List("", "pending")
	}

	// Build concise, human summary line (zero PRD jargon)
	summaryLine := fmt.Sprintf(
		s.tr("%s，今天有 %d 项待办与 %d 项待确认", "%s — %d open todos & %d pending items"),
		s.consoleGreetingPrefix(), len(openTodos), len(pendingInbox),
	)
	dateStr := time.Now().Format("01 月 02 日")

	qSig := s.strSig("console:overview:prompt", &ia.overviewPrompt)
	submitQuickAsk := func() {
		txt := strings.TrimSpace(qSig.Peek())
		if txt == "" {
			return
		}
		ia.overviewPrompt = ""
		s.setStr("console:overview:prompt", &ia.overviewPrompt, "")
		ia.modelPopOpen = false
		s.switchSession(mainSessionID)
		s.consoleSwitchView(cViewChat)
		s.consoleSendIM(txt)
	}

	ui.ScrollView().Key("c-ov-scroll").TrackScroll(s.consoleScrollState("overview")).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ovPad := style.Padding(20, 24, 28, 24)
		if s.currentSurfaceHost() == HostFloatingCard {
			ovPad = style.Padding(6, 4, 16, 4)
		}
		ui.Column().Key("c-ov-wrap").Style(
			style.MaxWidth(1120), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
			ovPad, style.Gap(14), style.Position(style.Relative),
		).Children(func() {
			// Header row: Warm Assistant Greeting + Date + Tear-Out button
			ui.Row().Key("c-ov-head").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(summaryLine).Style(
					style.Font(theme.Display), style.FontSize(20), style.FontWeight(600),
					style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true),
				)
				ui.Text(dateStr).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.NoShrink(true))
			})

			// Outside-click scrim for overview model popover (below c-ov-ask-wrap ZIndex 35)
			if ia.modelPopOpen && ia.modelPopAnchor == "overview" {
				ui.Box().Key("c-ov-mpop-scrim").Style(
					style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					style.Background(style.Transparent), style.ZIndex(34),
				).OnClick(func() {
					ia.modelPopOpen = false
					s.invalidate()
				})
			}

			// Top Quick Ask Composer Bar + Inline Model/Depth Popover
			ui.Box().Key("c-ov-ask-wrap").Style(style.Width(style.Fill), style.Position(style.Relative), style.ZIndex(35)).Children(func() {
				ui.Row().Key("c-ov-ask-bar").Style(
					style.Width(style.Fill), style.Height(50), style.Padding(0, 10, 0, 16), style.Radius(28), style.Gap(10),
					style.Align(style.Center), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Outline), style.Shadow(theme.Elev1),
				).Children(func() {
					ui.Icon(iconSpark).Style(style.FontSize(15), style.TextColor(accent.Primary), style.NoShrink(true))
					s.bindInput("console:overview:prompt", &ia.overviewPrompt, nil).
						Placeholder(s.tr("给助理交代任务，或直接说「把模型换 Pro / 关掉晚间回顾」…", "Ask your assistant, or say \"switch to Pro / turn off evening review\"…")).
						OnSubmit(submitQuickAsk).Key("c-ov-ask-in").Style(
							style.Grow(1), style.MinWidth(0), style.FontSize(13.5), style.TextColor(theme.Ink),
							style.Background(style.Transparent), style.BorderWidth(0),
						)

					s.consoleModelCapsuleBtn("overview")

					ui.Box().Key("c-ov-send").Style(
						style.Width(32), style.Height(32), style.Radius(999),
						style.Background(accent.Primary), style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("发送", "Send")).Children(func() {
						ui.Icon(lucide.ArrowUp()).Style(style.FontSize(15), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
					}).OnClick(submitQuickAsk)
				})

				if ia.modelPopOpen && ia.modelPopAnchor == "overview" {
					ui.Box().Key("c-ov-mpop-pos").Style(
						style.Position(style.Absolute), style.Top(56), style.Right(12), style.ZIndex(50),
					).Children(func() {
						s.consoleModelPopover(cViewOverview)
					})
				}
			})

			// ROW 1: Card 1 (今日焦点 · 58%) + Card 2 (近期交付与上下文 · 42%)
			ui.Row().Key("c-ov-row1").Style(style.Width(style.Fill), style.Gap(14), style.Align(style.Stretch)).Children(func() {
				// Card 1: 今日焦点 (Hero)
				lk := curLook()
				ui.Column().Key("c-ov-card-focus").Style(
					style.Grow(58), style.MinWidth(0), style.Padding(lk.PadTileV, lk.PadTileH), style.Radius(lk.ROuter), style.Gap(12),
					style.Background(lk.Tile), style.BorderWidth(lk.TileBorderW), style.BorderColor(lk.TileBorder),
				).Children(func() {
					s.consoleOverviewCardHeader("ov-h-focus", s.tr("今日焦点", "Today's Focus"), lucide.CalendarClock(), func() {
						// Clickable Evening Review status pill -> canonical setting (trailing › signals clickability)
						evLbl := s.tr("晚间回顾 · 18:00 开启", "Evening Review · On")
						evBg, evFg := theme.OkBg, theme.OkFg
						if !st.TodayReview {
							evLbl = s.tr("晚间回顾 · 已关闭", "Evening Review · Off")
							evBg, evFg = theme.SurfaceContainer, theme.Ink2
						}
						ui.Row().Key("ov-ev-pill").Style(
							style.Padding(4, 10), style.Radius(999), style.Gap(4), style.Align(style.Center),
							style.Background(evBg), style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(evLbl).Children(func() {
							ui.Text(evLbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(evFg), style.SingleLine(true))
							ui.Text("›").Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(evFg))
						}).OnClick(func() {
							s.NavigateToConsoleSetting("shortcuts", "evening-review", cViewOverview)
						})
					})

					// Next event highlight strip
					ui.Row().Key("ov-next-ev").Style(
						style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(10),
						style.Align(style.Center), style.Background(theme.SurfaceLow),
					).Children(func() {
						if len(upcomingEvents) > 0 {
							ev := upcomingEvents[0]
							s.consolePill(ev.StartAt.Format("15:04"), accent.Container, accent.OnContainer)
							ui.Text(ev.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						} else {
							s.consolePill(s.tr("日程", "Schedule"), accent.Container, accent.OnContainer)
							ui.Text(s.tr("今日暂无临近会议，适合专注推进重点工作", "No imminent meetings — good time for deep focus")).
								Style(style.FontSize(12.5), style.TextColor(theme.Ink2), style.Grow(1), style.SingleLine(true))
						}
					})

					// Up to 3 live checkable todos (<=1-layer interaction)
					if len(openTodos) == 0 {
						ui.Text(s.tr("当前没有未完成待办，可在上方输入框直接吩咐助理新建。", "No open todos right now.")).
							Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.Padding(6, 2))
					} else {
						ui.Column().Style(style.Gap(6)).Children(func() {
							for i, td := range openTodos {
								if i >= 3 {
									break
								}
								td := td
								ui.Row().Key("ov-td-"+td.ID).Style(
									style.Padding(6, 8), style.Radius(10), style.Gap(8), style.Align(style.Center),
									style.Hover(style.Background(theme.SurfaceLow)), style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(td.Title).Children(func() {
									ui.Box().Style(
										style.Width(16), style.Height(16), style.Radius(5),
										style.BorderWidth(1.5), style.BorderColor(theme.Outline), style.NoShrink(true),
									)
									ui.Text(td.Title).Style(style.FontSize(13), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
								}).OnClick(func() {
									if s.data != nil && s.data.Todos != nil {
										_, _, _ = s.data.Todos.SetDone([]string{td.ID}, true)
										s.consoleToast(s.tr("已完成待办：", "Completed: ") + td.Title)
										s.invalidate()
									}
								})
							}
						})
					}

					ui.Spacer()
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
					ui.Row().Style(style.Height(30), style.Align(style.Center)).Children(func() {
						s.consoleTintedBtn("ov-sum-today", s.tr("在对话中总结今日", "Summarize Today in Chat"), func() {
							s.switchSession(mainSessionID)
							s.consoleSwitchView(cViewChat)
							s.consoleSendIM(s.tr("帮我汇总今天的日程安排、待办事项和优先推进建议", "Summarize my schedule, open todos, and top priorities for today"))
						})
						ui.Spacer()
						s.consolePortalLink("ov-go-brief", s.tr("简报与快捷键 →", "Briefings & Hotkeys →"), func() {
							s.NavigateToConsoleSetting("shortcuts", "evening-review", cViewOverview)
						})
					})
				})

				// Card 2: 近期交付与上下文 (Work deliverables & projects)
				ui.Column().Key("c-ov-card-work").Style(
					style.Grow(42), style.MinWidth(0), style.Padding(16, 18), style.Radius(18), style.Gap(12),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				).Children(func() {
					var projCount int
					var projects []struct{ id, title, desc string }
					if s.mem != nil {
						for _, p := range s.mem.ListProjects(false) {
							projects = append(projects, struct{ id, title, desc string }{p.ID, p.Title, p.Description})
						}
						projCount = len(projects)
					}
					s.consoleOverviewCardHeader("ov-h-work", s.tr("近期交付与上下文", "Recent Work & Context"), lucide.FileText(), func() {
						s.consolePill(fmt.Sprintf(s.tr("%d 个项目", "%d Projects"), projCount), theme.SurfaceContainer, theme.Ink2)
					})

					if len(projects) == 0 {
						// Offer 2 clean quick-start work cards so fresh workspaces still feel alive
						quickStarters := []struct{ key, title, sub, prompt string }{
							{"qs-1", s.tr("整理今日工作进展与风险", "Draft Today's Progress Update"), s.tr("在主对话中梳理今日产出", "Start in Main Chat"), s.tr("帮我梳理今天的主要工作进展和风险点", "Summarize today's progress and risks")},
							{"qs-2", s.tr("查看团队文件与成果库", "Browse Files & Artifacts"), s.tr("一键直达项目交付物", "Open Artifacts"), ""},
						}
						for _, qs := range quickStarters {
							qs := qs
							ui.Row().Key(qs.key).Style(
								style.Padding(10, 12), style.Radius(12), style.Gap(8), style.Align(style.Center),
								style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(qs.title).Children(func() {
								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
									ui.Text(qs.title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
									ui.Text(qs.sub).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
								})
								ui.Text("→").Style(style.FontSize(13), style.TextColor(accent.Primary))
							}).OnClick(func() {
								if qs.prompt != "" {
									s.switchSession(mainSessionID)
									s.consoleSwitchView(cViewChat)
									s.consoleSendIM(qs.prompt)
								} else {
									s.consoleSwitchView(cViewResources)
								}
							})
						}
					} else {
						ui.Column().Style(style.Gap(8)).Children(func() {
							for i, p := range projects {
								if i >= 3 {
									break
								}
								p := p
								desc := p.desc
								if desc == "" {
									desc = s.tr("点击打开项目空间", "Open project workspace")
								}
								ui.Row().Key("ov-proj-"+p.id).Style(
									style.Padding(10, 12), style.Radius(12), style.Gap(8), style.Align(style.Center),
									style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(p.title).Children(func() {
									ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
										ui.Text(p.title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
										ui.Text(desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
									})
									ui.Text(s.tr("进入 →", "Open →")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary), style.NoShrink(true))
								}).OnClick(func() {
									s.console.activeProjectID = p.id
									s.consoleSwitchView(cViewProjectDetail)
								})
							}
						})
					}

					ui.Spacer()
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
					ui.Row().Style(style.Height(30), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("点击项目或文档快速续做", "Pick up where you left off")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
						ui.Spacer()
						s.consolePortalLink("ov-go-rules", s.tr("工作区与规则 →", "Workspace & Rules →"), func() {
							s.NavigateToConsoleSetting("rules", "rules-optional", cViewOverview)
						})
					})
				})
			})

			// ROW 2: Card 3 (协作与待确认 · 50%) + Card 4 (连接与系统守护 · 50%)
			ui.Row().Key("c-ov-row2").Style(style.Width(style.Fill), style.Gap(14), style.Align(style.Stretch)).Children(func() {
				// Card 3: 协作与待确认
				lk3 := curLook()
				ui.Column().Key("c-ov-card-collab").Style(
					style.Grow(50), style.MinWidth(0), style.Padding(lk3.PadTileV, lk3.PadTileH), style.Radius(lk3.ROuter), style.Gap(12),
					style.Background(lk3.Tile), style.BorderWidth(lk3.TileBorderW), style.BorderColor(lk3.TileBorder),
				).Children(func() {
					s.consoleOverviewCardHeader("ov-h-collab", s.tr("协作与待确认", "Collaboration & Approvals"), lucide.Inbox(), func() {
						if len(pendingInbox) > 2 {
							lbl := fmt.Sprintf(s.tr("查看全部 %d 项 ›", "View all %d ›"), len(pendingInbox))
							ui.Row().Key("ov-ibx-all").Style(
								style.Padding(4, 10), style.Radius(999), style.Align(style.Center),
								style.Background(accent.Container), style.Hover(style.Background(theme.SurfaceHigh)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(lbl).Children(func() {
								ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.OnContainer), style.SingleLine(true))
							}).OnClick(func() {
								s.consoleSwitchView(cViewInbox)
							})
						} else if len(pendingInbox) > 0 {
							s.consolePill(fmt.Sprintf(s.tr("%d 项待处理", "%d Pending"), len(pendingInbox)), accent.Container, accent.OnContainer)
						} else {
							s.consolePill(s.tr("协同在线", "Ready"), theme.OkBg, theme.OkFg)
						}
					})

					if len(pendingInbox) == 0 {
						ui.Text(s.tr("当前没有待审批的协作请求或同伴助理来信。", "No pending approvals or peer assistant messages.")).
							Style(style.FontSize(lk3.Type.Meta), style.TextColor(theme.Ink3), style.Padding(6, 2))
					} else {
						shownN := min(len(pendingInbox), 2)
						s.consoleList("ov-ibx-list", shownN, func(i int) {
							it := pendingInbox[i]
							s.consoleRow("ov-ibx-"+it.ID, nil, func() {
								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
									ui.Text(it.Title).Style(style.FontSize(lk3.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
									if it.Body != "" {
										ui.Text(it.Body).Style(style.FontSize(lk3.Type.Meta), style.TextColor(theme.Ink3), style.SingleLine(true))
									}
								})
								s.consoleTintedBtn("ov-ibx-ok-"+it.ID, s.tr("批准", "Approve"), func() {
									if s.data != nil && s.data.Inbox != nil {
										if _, err := s.data.Inbox.SetStatus(it.ID, apps.InboxDone, "approved from overview"); err != nil {
											s.consoleToast(s.tr("批准失败：", "Approve failed: ") + err.Error())
										} else {
											s.consoleToast(s.tr("已批准：", "Approved: ") + it.Title)
										}
										s.invalidate()
									}
								})
								s.consoleQuietBtn("ov-ibx-later-"+it.ID, s.tr("稍后", "Later"), func() {
									s.consoleSwitchView(cViewInbox)
								})
							})
						})
					}

					ui.Spacer()
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("对外助理名称：", "Assistant: ")+st.EffectiveAgentName()).
							Style(style.FontSize(12), style.TextColor(theme.Ink2), style.SingleLine(true))
						ui.Spacer()
						s.consolePortalLink("ov-go-team", s.tr("团队与助理身份 →", "Team & Identity →"), func() {
							s.NavigateToConsoleSetting("team", "a2a-name", cViewOverview)
						})
					})
				})

				// Card 4: 连接与系统守护 (Single compact status card, all 4 rows clickable portals)
				ui.Column().Key("c-ov-card-guard").Style(
					style.Grow(50), style.MinWidth(0), style.Padding(16, 18), style.Radius(18), style.Gap(10),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				).Children(func() {
					perms := s.permissionItems()
					var missingNames []string
					for _, p := range perms {
						if !p.granted {
							missingNames = append(missingNames, p.title)
						}
					}
					s.consoleOverviewCardHeader("ov-h-guard", s.tr("连接与系统守护", "Connections & System Guard"), lucide.ShieldCheck(), func() {
						if len(missingNames) > 0 {
							s.consolePill(fmt.Sprintf(s.tr("%d 项待授权", "%d Needed"), len(missingNames)), theme.WaitBg, theme.WaitFg)
						} else {
							s.consolePill(s.tr("权限就绪", "Permissions OK"), theme.OkBg, theme.OkFg)
						}
					})

					guardRow := func(key, title, badge string, bBg, bFg style.Color, onClick func()) {
						ui.Row().Key(key).Style(
							style.Padding(8, 12), style.Radius(11), style.Gap(8), style.Align(style.Center),
							style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(title).Children(func() {
							ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
							s.consolePill(badge, bBg, bFg)
							ui.Text("›").Style(style.FontSize(14), style.TextColor(theme.Ink3), style.NoShrink(true))
						}).OnClick(onClick)
					}

					// Row 1: Feishu / Lark connector status
					larkLbl, larkBg, larkFg := s.tr("未连接", "Disconnected"), theme.SurfaceContainer, theme.Ink2
					if s.connStore != nil {
						if c, ok := s.connStore.Get("feishu"); ok {
							switch c.Status {
							case sysmgr.ConnConnected:
								if c.Permission == sysmgr.PermReadWrite {
									larkLbl, larkBg, larkFg = s.tr("可读写", "Read/Write"), theme.OkBg, theme.OkFg
								} else {
									larkLbl, larkBg, larkFg = s.tr("仅只读", "Read-only"), theme.WaitBg, theme.WaitFg
								}
							case sysmgr.ConnPaused:
								larkLbl, larkBg, larkFg = s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg
							}
						}
					}
					guardRow("ov-g-lark", s.tr("飞书 / Lark", "Feishu / Lark"), larkLbl, larkBg, larkFg, func() {
						s.NavigateToConsoleSetting("connectors", "conn-feishu", cViewOverview)
					})

					// Row 2: External MCP tools summary (using shared semantic color mapping!)
					mcpLbl, mcpBg, mcpFg := s.tr("内置就绪", "Built-in Ready"), theme.RunBg, theme.RunFg
					if s.mcpStore != nil {
						if srvs, err := s.mcpStore.List(); err == nil {
							extCount := 0
							for _, srv := range srvs {
								if !srv.Builtin {
									extCount++
									if extCount == 1 {
										short, _, bg, fg := s.mcpExposureMeta(srv.EffectiveExposure())
										mcpLbl, mcpBg, mcpFg = srv.Name+" · "+short, bg, fg
									}
								}
							}
							if extCount > 1 {
								mcpLbl = fmt.Sprintf(s.tr("%d 项外部 MCP", "%d External MCPs"), extCount)
							}
						}
					}
					guardRow("ov-g-mcp", s.tr("外部 MCP 工具", "External MCP Tools"), mcpLbl, mcpBg, mcpFg, func() {
						s.NavigateToConsoleSetting("connectors", "mcp-list", cViewOverview)
					})

					// Row 3: macOS System Permissions (strictly aligned with top badge count!)
					permLbl, permBg, permFg := s.tr("全部已授权", "All Granted"), theme.OkBg, theme.OkFg
					if len(missingNames) == 1 {
						permLbl, permBg, permFg = missingNames[0]+s.tr("：未授权", ": Needed"), theme.WaitBg, theme.WaitFg
					} else if len(missingNames) >= 2 {
						permLbl, permBg, permFg = fmt.Sprintf(s.tr("%s等 %d 项未授权", "%s + %d needed"), missingNames[0], len(missingNames)), theme.WaitBg, theme.WaitFg
					}
					guardRow("ov-g-perm", s.tr("macOS 系统权限", "macOS Permissions"), permLbl, permBg, permFg, func() {
						s.NavigateToConsoleSetting("privacy", "perm-screen", cViewOverview)
					})

					// Row 4: Clipboard history (positive wording)
					clipLbl, clipBg, clipFg := s.tr("记录中", "Recording"), theme.OkBg, theme.OkFg
					if st.ClipPaused {
						clipLbl, clipBg, clipFg = s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg
					}
					guardRow("ov-g-clip", s.tr("剪贴板历史", "Clipboard History"), clipLbl, clipBg, clipFg, func() {
						s.NavigateToConsoleSetting("privacy", "clip-record", cViewOverview)
					})

					ui.Spacer()
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						s.consolePortalLink("ov-go-mcp", s.tr("管理连接与 MCP →", "Connectors & MCP →"), func() {
							s.NavigateToConsoleSetting("connectors", "mcp-list", cViewOverview)
						})
						ui.Spacer()
						s.consolePortalLink("ov-go-priv", s.tr("权限与隐私 →", "Permissions →"), func() {
							s.NavigateToConsoleSetting("privacy", "perm-screen", cViewOverview)
						})
					})
				})
			})
		})
	})
}
