package shell

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agentlite/internal/project"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

// This view is a projection of the authorized session only. A local transcript
// or a workspace file is never a fallback for missing shared information.
func taskRule() {
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.NoShrink(true), style.Background(theme.Line))
}

func taskDisplayName(m project.Member) string {
	if name := strings.TrimSpace(m.DisplayName); name != "" {
		return name
	}
	if m.Handle != "" {
		return "@" + strings.TrimPrefix(m.Handle, "@")
	}
	return "—"
}

func taskAvatar(m project.Member, self bool) {
	bg, ink := theme.SurfaceHigh, theme.Ink2
	if self {
		bg, ink = theme.SecContainer, theme.OnSecContainer
	}
	name := strings.TrimPrefix(taskDisplayName(m), "@")
	initial, _ := utf8.DecodeRuneInString(name)
	if unicode.Is(unicode.Han, initial) && utf8.RuneCountInString(name) == 2 {
		initial, _ = utf8.DecodeLastRuneInString(name)
	}
	ui.Box().Style(style.Width(26), style.Height(26), style.Radius(13), style.Background(bg), style.NoShrink(true)).Children(func() {
		ui.Text(strings.ToUpper(string(initial))).Style(style.FontWeight(600), style.FontSize(12), style.TextColor(ink), style.Margin(style.AutoMargin))
	})
}

func taskPerson(d project.TaskSession, uid string) project.Member {
	for _, m := range d.Members {
		if m.UID == uid && uid != "" {
			return m
		}
	}
	return project.Member{}
}

// A late progress update from another command must not reopen approval.
func taskWaitingApproval(d project.TaskSession, t project.SessionTurn) bool {
	if t.Epoch != d.Epoch || t.Status != "running" || d.Controller == "" {
		return false
	}
	for i := len(d.Activity) - 1; i >= 0; i-- {
		if a := d.Activity[i]; a.Number == t.Number {
			return a.Phase == "approval"
		}
	}
	return false
}

// Stop receipts describe delivery only. Keep showing the actual send's status
// until its runner acknowledges the effect of the stop.
func (s *Shell) taskNext(d project.TaskSession) (string, string, style.Color, style.Color) {
	label, bg, fg := taskRunStatusPill(s, d.Run.Status)
	next := ""
	for i := len(d.Turns) - 1; i >= 0; i-- {
		t := d.Turns[i]
		if t.Action != "send" {
			continue
		}
		label = fmt.Sprintf("#%d · %s", t.Number, s.taskTurnStatus(t))
		bg, fg = theme.WaitBg, theme.WaitFg
		switch t.Status {
		case "unknown":
			next = s.tr("请先与执行者核实结果，避免重复执行。", "Check the result with the runner before sending again.")
		case "failed":
			bg, fg = theme.ErrBg, theme.ErrFg
			next = s.tr("请执行者检查原任务中的错误，再决定是否重试。", "Ask the runner to check the original error before retrying.")
		case "running":
			bg, fg = theme.RunBg, theme.RunFg
			next = s.tr("正在执行本轮指令，可查看最新步骤。", "This instruction is running. Follow progress in activity.")
			if _, _, stopping := taskCommandState(d); stopping {
				next = s.tr("已请求停止，等待原设备确认。", "Stop requested. Awaiting confirmation from the runner.")
			} else if taskWaitingApproval(d, t) {
				bg, fg = theme.WaitBg, theme.WaitFg
				label = fmt.Sprintf(s.tr("#%d · 等待审批", "#%d · Awaiting approval"), t.Number)
				if d.Executor {
					next = s.tr("请在「需要我」中核对这次工具请求。", "Review the tool request in My Attention.")
				} else {
					next = fmt.Sprintf(s.tr("等待执行者 %s 在原设备上确认工具请求。", "Waiting for %s to review the tool request on the original device."), taskDisplayName(taskPerson(d, d.Runner)))
				}
			}
		case "claimed", "queued":
			next = s.tr("等待原设备开始执行，请保持设备在线。", "Waiting for the original device to start. Keep it online.")
		case "done":
			bg, fg = theme.OkBg, theme.OkFg
			if len(t.Versions) > 0 {
				pin := t.Versions[len(t.Versions)-1]
				next = fmt.Sprintf(s.tr("可复核本轮交付物《%s》v%d。", "Review the linked version of %s · v%d."), oneLine(pin.Title, 42), pin.Number)
			}
		case "stopped", "canceled":
			bg, fg = theme.SurfaceHigh, theme.Ink2
		}
		break
	}
	if len(d.Turns) == 0 && d.Controller != "" && d.Run.Status == project.TaskRunLanded {
		label, bg, fg = s.tr("已转交", "Delegated"), theme.RunBg, theme.RunFg
	}
	if next == "" {
		switch {
		case !d.Role.CanEdit():
			next = s.tr("你可以查看已共享的进展和版本。", "You can view shared activity and versions.")
		case d.Controller != "" && d.Controller == d.Me:
			next = s.tr("你已获得 AI 控制权，可在下方发出下一条指令。", "You have control. Send the next instruction below.")
		case d.Controller != "":
			next = taskDisplayName(taskPerson(d, d.Controller)) + s.tr(" 正在控制 AI，你可以留言补充要求。", " controls AI. You can leave a comment.")
		case d.Run.Status == project.TaskRunQueued && len(d.Turns) == 0:
			next = s.tr("尚未启动。可在讨论区的任务卡上开始执行。", "Start this task from the task card in the discussion.")
		case d.Assignee != "" && d.Assignee == d.Me && !d.Executor:
			next = s.tr("由你跟进。先查看交接留言，需要指挥 AI 时请执行者转交控制。", "You own this task. Check the comments and ask the runner for AI control if needed.")
		case d.Executor:
			next = s.tr("你是执行者，可在原线程继续处理，或写下交接说明。", "Continue in your thread or write a handoff for your team.")
		default:
			next = s.tr("你可以留言补充要求，或私下与自己的 AI 讨论。", "Leave a comment or discuss privately with your assistant.")
		}
	}
	return label, next, bg, fg
}

func (s *Shell) renderTaskBrief(v *taskSessionPanel, help func(string)) {
	d := v.data
	run := d.Run
	prompt := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(run.Prompt), "@agent "))
	title := strings.TrimSpace(run.Title)
	if title == "" {
		title = prompt
	}
	if title == "" {
		title = s.tr("协作任务", "Shared task")
	}
	title = oneLine(title, 70)
	ui.Column().Style(style.Gap(7), style.Width(style.Fill)).Children(func() {
		ui.Text(title).Style(style.FontSize(21), style.FontWeight(600), style.TextColor(theme.Ink), style.LineHeight(1.3))
		ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
			if run.RequestedBy != "" {
				help(s.tr("发起人 ", "From ") + run.RequestedBy)
			}
			if !run.CreatedAt.IsZero() {
				help(run.CreatedAt.Local().Format("01-02 15:04"))
			}
			if len(d.Turns) > 0 && run.Status != "" {
				label, _, _ := taskRunStatusPill(s, run.Status)
				help(s.tr("初始任务 · ", "Initial task · ") + label)
			}
		})
		if prompt != "" && prompt != title {
			text := prompt
			long := utf8.RuneCountInString(prompt) > 240 || strings.Count(prompt, "\n") > 5
			if long && !v.showPrompt {
				text = oneLine(text, 200)
			}
			ui.Text(text).Style(style.LineHeight(1.55), style.FontSize(13.5), style.TextColor(theme.Ink2))
			if long {
				label := s.tr("展开任务要求", "Show full brief")
				if v.showPrompt {
					label = s.tr("收起任务要求", "Collapse brief")
				}
				ui.Row().Children(func() {
					s.consoleQuietBtn("cp-brief-prompt", label, func() { v.showPrompt = !v.showPrompt; v.refreshView() })
				})
			}
		}
	})
	label, next, bg, fg := s.taskNext(d)
	ui.Row().Key("cp-what-next").Style(style.Padding(12, 14), style.Radius(12), style.Width(style.Fill), style.Gap(10), style.Align(style.Center), style.Wrap(true), style.Background(theme.SurfaceContainer)).Children(func() {
		if label != "" {
			s.consolePill(label, bg, fg)
		}
		ui.Text(next).Style(style.Grow(1), style.MinWidth(0), style.FontSize(13), style.FontWeight(500), style.LineHeight(1.48), style.TextColor(theme.Ink))
		if d.Executor && len(d.Turns) > 0 && taskWaitingApproval(d, d.Turns[len(d.Turns)-1]) {
			s.consoleTintedBtn("cp-review-approval", s.tr("查看审批", "Review request"), func() {
				s.consoleSwitchView(cViewAttention)
				s.invalidate()
			})
		}
	})
	if run.Summary != "" && run.Summary != "执行详情请进入协作会话查看" && run.Summary != "See the shared session for details" {
		help(s.tr("初始摘要 · ", "Initial summary · ") + run.Summary)
	}
}

func (s *Shell) taskVisibility(n int) string {
	return fmt.Sprintf(s.tr("%d 人可见", "Visible to %d"), n)
}

func taskReaders(d project.TaskSession) []string {
	readers := []string{}
	for _, m := range d.Members {
		if d.Rights[m.UID] != "" {
			readers = append(readers, taskDisplayName(m))
		}
	}
	return readers
}

func (s *Shell) renderTaskPeople(v *taskSessionPanel, access string, reclaim func(), help func(string)) {
	d := v.data
	readers := taskReaders(d)
	ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(7), style.Wrap(true), style.Align(style.Center)).Children(func() {
			ui.Icon(lucide.Users()).Style(style.FontSize(16), style.TextColor(theme.Blue))
			ui.Text(s.tr("协作分工", "People")).Style(style.FontWeight(600), style.FontSize(14), style.TextColor(theme.Ink))
			ui.Spacer()
			s.consoleQuietBtn("cp-access", access+" · "+s.tr("权限", "Access"), func() { v.settings = !v.settings; v.confirm = ""; s.invalidate() })
		})
		seat := func(label, uid, empty string) {
			ui.Row().Style(style.Width(style.Fill), style.Gap(9), style.Align(style.Center)).Children(func() {
				ui.Text(label).Style(style.Width(80), style.FontSize(12), style.TextColor(theme.Ink2))
				m := taskPerson(d, uid)
				if m.UID == "" {
					help(empty)
					return
				}
				taskAvatar(m, uid == d.Me)
				name := taskDisplayName(m)
				if uid == d.Me {
					name += s.tr("（我）", " (me)")
				}
				ui.Text(name).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.FontWeight(600), style.FontSize(13), style.TextColor(theme.Ink))
				if m.DisplayName != "" && m.Handle != "" {
					help(oneLine("@"+m.Handle, 18))
				}
			})
		}
		seat(s.tr("负责人", "Assignee"), d.Assignee, s.tr("尚未指派", "Unassigned"))
		seat(s.tr("执行者", "Runner"), d.Runner, s.tr("未绑定设备", "No device bound"))
		control := d.Controller
		if control == "" {
			control = d.Runner
		}
		seat(s.tr("AI 控制人", "AI control"), control, s.tr("未转交", "Not delegated"))
		if d.Controller != "" {
			ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
				ui.Icon(lucide.Clock()).Style(style.FontSize(14), style.TextColor(theme.Blue))
				help(s.tr("授权至 ", "Granted until ") + time.Unix(d.Until, 0).Local().Format("15:04"))
				if d.Executor || d.Me == d.Controller {
					ui.Spacer()
					label := s.tr("交还控制", "Return control")
					if d.Executor {
						label = s.tr("收回控制", "Reclaim control")
					}
					s.consoleTintedBtn("cp-reclaim", label, reclaim)
				}
			})
		}
		taskRule()
		ui.Row().Style(style.Align(style.Center), style.Gap(7), style.Wrap(true)).Children(func() {
			ui.Icon(lucide.Lock()).Style(style.FontSize(15), style.TextColor(theme.Blue))
			ui.Text(s.taskVisibility(len(readers))).Style(style.FontWeight(600), style.FontSize(13), style.TextColor(theme.Ink))
			if d.Controller != "" {
				mode := s.tr("仅共享步骤", "Steps only")
				if d.SharePreview {
					mode = s.tr("共享步骤和回复预览", "Steps and previews")
				}
				s.consolePill(mode, theme.SecContainer, theme.OnSecContainer)
			}
		})
		if len(readers) > 0 {
			names := strings.Join(readers[:min(5, len(readers))], "、")
			if len(readers) > 5 {
				names += fmt.Sprintf(s.tr("，另有 %d 人", " and %d more"), len(readers)-5)
			}
			help(names)
		}
	})
}

// Interleave shared comments and command receipts. An echoed command in
// Messages is represented once by its richer turn entry.
type taskFeedEntry struct {
	at   int64
	msg  *project.RoomMessage
	turn *project.SessionTurn
}

func taskFeed(d project.TaskSession) []taskFeedEntry {
	items := make([]taskFeedEntry, 0, len(d.Messages)+len(d.Turns))
	for i := range d.Turns {
		t := &d.Turns[i]
		items = append(items, taskFeedEntry{at: t.CreatedAt, turn: t})
	}
	for i := range d.Messages {
		m := &d.Messages[i]
		if m.CommandNumber != 0 && len(d.Turns) > 0 && m.CommandNumber >= d.Turns[0].Number {
			continue
		}
		items = append(items, taskFeedEntry{at: m.CreatedAt.UnixMilli(), msg: m})
	}
	slices.SortStableFunc(items, func(a, b taskFeedEntry) int { return cmp.Compare(b.at, a.at) })
	return items
}

func (s *Shell) renderTaskFeed(v *taskSessionPanel, sid string, toThread func(), help func(string)) {
	d := v.data
	items := taskFeed(d)
	pins := 0
	for _, t := range d.Turns {
		pins += len(t.Versions)
	}
	ui.Row().Style(style.Width(style.Fill), style.Gap(5), style.Wrap(true), style.Align(style.Center)).Children(func() {
		tab := func(id, label string, n int) {
			s.renderProjectTabPill("cp-log-"+id, label, n, false, v.feed == id, func() {
				v.feed = id
				v.allTurns = false
				v.versions = taskVersionPanel{}
				v.refreshView()
			})
		}
		tab("", s.tr("全部动态", "All updates"), len(items))
		tab("turns", s.tr("执行记录", "Instructions"), len(d.Turns))
		tab("messages", s.tr("留言", "Comments"), len(items)-len(d.Turns))
		tab("files", s.tr("交付物", "Deliverables"), pins)
	})
	shown := 0
	for _, item := range items {
		t, m := item.turn, item.msg
		if v.feed == "turns" && t == nil || v.feed == "messages" && m == nil || v.feed == "files" && (t == nil || len(t.Versions) == 0) {
			continue
		}
		if shown >= 8 && !v.allTurns {
			s.consoleQuietBtn("cp-turn-more", s.tr("查看更早记录", "Earlier entries"), func() { v.allTurns = true; v.refreshView() })
			break
		}
		shown++
		if t != nil {
			if v.feed == "files" {
				help(fmt.Sprintf(s.tr("指令 #%d · %s", "Instruction #%d · %s"), t.Number, taskDisplayName(t.Author)))
				s.renderTaskVersions(v, *t, help)
			} else {
				s.renderTaskTurn(v, *t, help)
			}
			continue
		}
		values := parseTaskNote(m.Body)
		ui.Column().Key("cp-session-msg-"+m.ID).Style(style.Width(style.Fill), style.Gap(8), style.Radius(14), style.Padding(14, 16), style.BorderColor(theme.Line), style.BorderWidth(1), style.Background(theme.SurfaceLowest)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
				author := project.Member{Handle: strings.TrimPrefix(m.Author, "@"), DisplayName: m.DisplayName}
				taskAvatar(author, false)
				ui.Text(taskDisplayName(author)).Style(style.FontWeight(600), style.FontSize(13), style.TextColor(theme.Ink))
				if values[1] != "" {
					s.consolePill(s.tr("交接说明", "Handoff"), theme.SecContainer, theme.OnSecContainer)
				} else {
					help(s.tr("留言", "Comment"))
				}
				ui.Spacer()
				help(m.CreatedAt.Local().Format("01-02 15:04"))
			})
			if values[1] != "" {
				s.renderTaskNote(values)
				if d.Controller != "" && d.Controller == d.Me && d.Role.CanEdit() && v.note == nil {
					ui.Row().Children(func() {
						s.consoleTintedBtn("cp-note-adopt-"+m.ID, s.tr("把下一步放入草稿", "Draft next step"), func() {
							if v.data.Epoch != d.Epoch || v.data.Me != d.Me || v.data.Controller != v.data.Me {
								return
							}
							if strings.TrimSpace(v.draft.Peek()) != "" {
								s.viewsSetNotice(s.tr("请先处理当前草稿", "Finish your current draft first"))
								s.invalidate()
								return
							}
							v.draft.Set(values[1])
						})
					})
				}
			} else {
				ui.Text(m.Body).Style(style.FontSize(13.5), style.TextColor(theme.Ink), style.LineHeight(1.52))
			}
			if m.CommandNumber == 0 && d.Role.CanEdit() && sid != "" && d.Controller == "" {
				ui.Row().Children(func() {
					s.consoleQuietBtn("cp-session-adopt-"+m.ID, s.tr("带入执行线程草稿 →", "Review in task draft →"), func() { s.prepareTaskFollowup(sid, *m); toThread() })
				})
			}
		})
	}
	if shown == 0 {
		switch v.feed {
		case "files":
			help(s.tr("尚未关联版本。负责人或管理者可从执行记录中关联项目交付物。", "No versions linked. Assignees and managers can link shared versions from an instruction."))
		case "turns":
			help(s.tr("转交后发出的 AI 指令和停止请求会记录在这里。", "Delegated instructions and stop requests will appear here."))
		default:
			help(s.tr("还没有会话留言。普通留言只发给会话成员。", "No comments yet. Comments are shared only with session members."))
		}
	}
	if len(d.Messages) == 120 || len(d.Turns) == 120 {
		help(s.tr("最多显示最近 120 条消息和 120 条指令。", "Showing up to 120 recent messages and 120 commands."))
	}
}
