package shell

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"agentlite/internal/project"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

// Commands and ordinary comments have separate buttons and endpoints.
// Retain the draft if the server declines the operation.
func (s *Shell) changeTaskSession(v *taskSessionPanel, sid string, in project.SessionAction) {
	if v.busy || lanCollab(s).sessionPanel != v {
		return
	}
	t := s.teamProjects()
	if t == nil {
		return
	}
	rt := lanCollab(s)
	key := v.attemptKey()
	isCommand := in.Op == "send" || in.Op == "stop"
	if isCommand {
		if v.data.Controller == "" || v.data.Controller != v.data.Me || !v.data.Role.CanEdit() {
			return
		}
		if prior := rt.attempts[key]; prior != nil {
			if in.Number != prior.Number || prior.Epoch != v.data.Epoch || prior.Op != in.Op {
				return
			}
			in = *prior
		} else {
			if in.Number != 0 {
				return
			}
			in.Number = v.data.LastCommand + 1
			in.Epoch = v.data.Epoch
			if in.Op == "send" {
				in.Body = v.draft.Peek()
				queued, running, _ := taskCommandState(v.data)
				if strings.TrimSpace(in.Body) == "" || v.data.Pending || queued || running {
					return
				}
			}
		}
		rt.attempts[key] = &in
	} else {
		in.Epoch = v.data.Epoch
	}
	if in.Op == "grant" && (sid == "" || !s.taskRelayBound(s.liveFor(v.pid, v.runID, sid))) {
		s.viewsSetNotice(s.tr("原任务未就绪，无法转交", "Original task unavailable"))
		return
	}
	if in.Op == "reclaim" && sid != "" {
		if l := s.taskLive[sid]; l != nil {
			l.disarm()
		}
	}
	v.revision++
	v.busy = true
	v.confirm = ""
	work := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		res, err := t.ActOnTaskSession(ctx, v.pid, v.runID, in)
		finish := func() {
			v.busy = false
			v.dirty = true
			if isCommand && rt.attempts[key] == &in {
				if err == nil || errors.Is(err, project.ErrInvalid) || errors.Is(err, project.ErrForbidden) || errors.Is(err, project.ErrNotFound) || errors.Is(err, project.ErrUnauthorized) {
					delete(rt.attempts, key)
				}
			}
			if active := rt.sessionPanel; active != nil && active.pid == v.pid && active.runID == v.runID {
				active.dirty = true
			}
			if err != nil {
				s.viewsSetNotice(s.teamErrText(err))
				return
			}
			if in.Op == "assign" || in.Op == "member" || in.Op == "restrict" || in.Op == "open" {
				s.markProjectRoomStale(v.pid)
			}
			if in.Op == "send" && v.draft.Peek() == in.Body {
				v.draft.Set("")
				if v.feed != "turns" {
					v.feed = ""
				}
			}
			if sid != "" && !s.quitting {
				if in.Op == "grant" {
					s.armTaskRelay(s.liveFor(v.pid, v.runID, sid), res.Epoch, res.SharePreview)
				} else if !res.Granted && (in.Op == "open" || in.Op == "restrict" || in.Op == "member" || in.Op == "reclaim") {
					if l := s.taskLive[sid]; l != nil {
						l.disarm()
					}
				}
			}
		}
		if s.team.inline {
			finish()
		} else {
			s.onMain(finish)
		}
	}
	if s.team.inline {
		work()
	} else {
		go work()
	}
	s.invalidate()
}

func (s *Shell) renderTaskAccess(v *taskSessionPanel, sid string, cloud bool, help func(string)) {
	data := v.data
	access := s.tr("项目成员", "Project members")
	if data.Restricted {
		access = s.tr("指定成员", "Selected members")
	} else {
		for _, m := range data.Members {
			if data.Rights[m.UID] != m.Role {
				access = s.tr("自定义", "Custom")
				break
			}
		}
	}
	act := func(op, uid string, role project.Role) {
		s.changeTaskSession(v, sid, project.SessionAction{Op: op, UID: uid, Role: role, SharePreview: op == "grant" && v.sharePreview})
	}
	s.renderTaskPeople(v, access, func() { act("reclaim", "", "") }, help)
	if data.Pending && len(data.Turns) == 0 {
		help(s.tr("指令等待执行设备接收", "Command awaiting execution device"))
	}
	if !v.settings {
		return
	}
	ui.Column().Key("cp-session-rights").Style(style.Padding(12), style.Radius(12), style.Width(style.Fill), style.Gap(9), style.Background(theme.SurfaceLowest)).Children(func() {
		help(s.tr("新增成员可查看会话历史和已共享的预览。原讨论、任务卡和文件仍按项目权限可见。更改权限会收回控制。", "New members can read session history and shared previews. Discussion, task card and files keep project permissions. Changing access ends delegation."))
		if data.Executor && cloud {
			help(s.tr("云端任务不支持转交。新建任务时可选择本机执行。", "Cloud tasks cannot be delegated. Choose local execution when starting a new task."))
		}
		if data.Manager {
			help(s.tr("指派负责人方便跟进，不会转交 AI 控制权。", "Assignment tracks responsibility without granting AI control."))
			if data.Restricted {
				if v.confirm == "open" {
					s.consolePrimaryBtn("cp-open-confirm", s.tr("确认公开全部会话历史给项目成员", "Confirm sharing history with project members"), func() { act("open", "", "") })
				} else {
					s.consoleQuietBtn("cp-open", s.tr("改为项目成员可见…", "Share with project…"), func() { v.confirm = "open"; s.invalidate() })
				}
			} else {
				s.consoleTintedBtn("cp-restrict", s.tr("仅保留发起人和执行者", "Limit to creator and runner"), func() { act("restrict", "", "") })
			}
		}
		for _, m := range data.Members {
			uid := m.UID
			role := data.Rights[uid]
			canGrant := data.Executor && sid != "" && !cloud && uid != data.Me && uid != data.Controller && role.CanEdit()
			ui.Column().Key("cp-member-"+uid).Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(5), style.Wrap(true)).Children(func() {
					label := s.tr("不可见", "Hidden")
					if role == project.RoleViewer {
						label = s.tr("只读", "Read")
					}
					if role.CanEdit() {
						label = s.tr("可参与", "Participate")
					}
					if uid == data.Runner {
						label = s.tr("执行者", "Runner")
					} else if uid == data.Creator {
						label = s.tr("发起人", "Creator")
					}
					help("@" + m.Handle + " · " + label)
					if data.Manager && role.CanEdit() {
						if uid == data.Assignee {
							s.consoleQuietBtn("cp-unassign-"+uid, s.tr("取消指派", "Unassign"), func() { act("assign", "", "") })
						} else {
							s.consoleQuietBtn("cp-assign-"+uid, s.tr("设为负责人", "Assign"), func() { act("assign", uid, "") })
						}
					}
					if data.Manager && uid != data.Creator && uid != data.Runner {
						if role != "" {
							s.consoleQuietBtn("cp-deny-"+uid, s.tr("移除", "Hide"), func() { act("member", uid, "") })
						}
						if role != project.RoleViewer {
							s.consoleQuietBtn("cp-read-"+uid, s.tr("设为只读", "Read only"), func() { act("member", uid, project.RoleViewer) })
						}
						if m.Role.CanEdit() && !role.CanEdit() {
							s.consoleQuietBtn("cp-edit-"+uid, s.tr("允许参与", "Allow posting"), func() { act("member", uid, project.RoleEditor) })
						}
					}
					if canGrant {
						s.consoleTintedBtn("cp-grant-"+uid, s.tr("转交控制…", "Delegate…"), func() { v.confirm = "grant:" + uid; v.sharePreview = false; s.invalidate() })
					}
				})
				if v.confirm == "grant:"+uid && canGrant {
					help(fmt.Sprintf(s.tr("仅授权可信成员。@%s 可直接指挥和停止原任务。AI 会沿用原对话上下文、本机环境和额度，本机需保持在线。", "Only delegate to someone you trust. @%s can direct and stop the task using its previous context, this Mac and its quota. Keep this Mac online."), m.Handle))
					var recipients []string
					for _, member := range data.Members {
						if data.Rights[member.UID] != "" {
							recipients = append(recipients, "@"+member.Handle)
						}
					}
					shared := s.tr("可见指令和步骤", "Can see instructions and steps")
					toggle := s.tr("同时分享回复预览", "Also share reply previews")
					if v.sharePreview {
						toggle = "✓ " + toggle
						shared = s.tr("可见指令、步骤和回复预览", "Can see instructions, steps and previews")
					}
					help(shared + " · " + strings.Join(recipients, ", "))
					if !data.Restricted {
						help(s.tr("后续加入的项目成员也可查看历史，如需保密请先限定成员。", "New project members can also read the history. Restrict access first for confidential work."))
					}
					s.consoleQuietBtn("cp-grant-preview", toggle, func() { v.sharePreview = !v.sharePreview; s.invalidate() })
					ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
						s.consoleQuietBtn("cp-grant-cancel", s.tr("取消", "Cancel"), func() { v.confirm = ""; s.invalidate() })
						s.consolePrimaryBtn("cp-confirm-"+uid, s.tr("确认转交 30 分钟", "Delegate for 30 min"), func() { act("grant", uid, "") })
					})
				}
			})
		}
	})
}

func (s *Shell) renderTaskActivity(v *taskSessionPanel, sid string, help func(string)) {
	data := v.data
	ui.Column().Key("cp-live").Style(style.Width(style.Fill), style.Gap(9), style.Padding(13), style.Radius(12), style.Background(theme.SurfaceLowest)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
			ui.Icon(lucide.Activity()).Style(style.FontSize(16), style.TextColor(theme.Blue))
			ui.Text(s.tr("执行动态", "Live execution")).Style(style.FontWeight(600), style.FontSize(13), style.TextColor(theme.Ink))
			if data.Executor && sid != "" && data.Controller == "" {
				l := s.liveFor(v.pid, v.runID, sid)
				if l.active != nil || l.foreignDone != nil {
					help(s.tr("远程指令尚未结束，无法开启预览", "Cannot enable previews until the remote turn ends"))
					return
				}
				label := s.tr("共享本轮回复预览", "Preview current reply")
				if l.text && l.previewEpoch == v.data.Epoch {
					label = s.tr("停止共享预览", "Stop preview")
				}
				s.consoleQuietBtn("cp-live-text", label, func() {
					if l.active != nil || l.foreignDone != nil || !v.data.Executor || v.data.Controller != "" || v.data.Epoch != data.Epoch {
						return
					}
					enable := !l.text || l.previewEpoch != v.data.Epoch
					l.disablePreview()
					if enable {
						l.text = true
						l.previewEpoch = v.data.Epoch
					}
					s.invalidate()
				})
			}
		})
		if len(data.Activity) == 0 {
			if data.Run.Status != "" {
				label, bg, fg := taskRunStatusPill(s, data.Run.Status)
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					s.consolePill(s.tr("初始任务 · ", "Initial task · ")+label, bg, fg)
					if !data.Run.UpdatedAt.IsZero() {
						help(data.Run.UpdatedAt.Local().Format("01-02 15:04"))
					}
				})
			}
			if data.Controller != "" && len(data.Turns) == 0 {
				help(s.tr("已转交，等待控制人发出指令。", "Delegated. Waiting for the first instruction."))
			} else {
				help(s.tr("暂无共享步骤。", "No shared steps yet."))
			}
		}
		limit := 4
		if v.history {
			limit = 40
		}
		if len(data.Activity) > 4 {
			label := s.tr("展开更多步骤", "Earlier steps")
			if v.history {
				label = s.tr("收起", "Collapse")
			}
			ui.Row().Children(func() { s.consoleQuietBtn("cp-more-live", label, func() { v.history = !v.history; s.invalidate() }) })
		}
		phases := map[string]string{
			"running": s.tr("AI 运行中", "AI running"), "thinking": s.tr("分析中", "Thinking"),
			"writing": s.tr("正在生成", "Writing"), "tool": s.tr("调用", "Running"),
			"success": s.tr("已完成", "Finished"), "error": s.tr("工具失败", "Tool error"),
			"done": s.tr("本轮已结束", "Turn complete"), "stopped": s.tr("已停止", "Stopped"),
			"failed":   s.tr("执行失败", "Failed"),
			"approval": s.tr("等待执行者审批", "Awaiting runner approval"),
		}
		tools := map[string]string{
			"read": s.tr("读取文件", "read"), "write": s.tr("写入文件", "write"),
			"edit": s.tr("编辑文件", "edit"), "find": s.tr("查找文件", "find"),
			"grep": s.tr("搜索文本", "grep"), "ls": s.tr("查看目录", "ls"),
			"bash": s.tr("执行命令", "bash"), "web_search": s.tr("搜索网页", "web search"),
			"web_fetch": s.tr("读取网页", "web fetch"), "apply_patch": s.tr("应用补丁", "apply patch"),
			"tool": s.tr("工具", "tool"),
		}
		for _, e := range data.Activity[max(0, len(data.Activity)-limit):] {
			label := phases[e.Phase]
			if e.Number > 0 {
				label = fmt.Sprintf("#%d · %s", e.Number, label)
			}
			if tool := tools[e.Tool]; tool != "" {
				label += " · " + tool
			}
			if e.Characters > 0 {
				label += fmt.Sprintf(s.tr(" · %d 字", " · %d chars"), e.Characters)
			}
			ui.Row().Style(style.Gap(9), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
				dot := theme.Blue
				switch e.Phase {
				case "success", "done":
					dot = theme.OkFg
				case "error", "failed":
					dot = theme.ErrFg
				case "stopped", "approval":
					dot = theme.WaitFg
				}
				ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(dot), style.NoShrink(true))
				ui.Text(label).Style(style.Grow(1), style.MinWidth(0), style.TextColor(theme.Ink), style.FontSize(12))
				ui.Text(time.UnixMilli(e.At).Local().Format("15:04:05")).Style(style.Font(mono), style.TextColor(theme.Ink2), style.FontSize(11))
			})
			if e.Preview != "" && !slices.ContainsFunc(data.Turns, func(turn project.SessionTurn) bool {
				return turn.Number == e.Number && turn.Preview != ""
			}) {
				ui.Text(e.Preview).Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink))
			}
		}
	})
}
