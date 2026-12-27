package shell

import (
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// workspaceCardView renders the left slide-out Agent Workbench card
// (builtin:workspace): a prominent Main Workspace hero card at top, L0/L1/L2
// Active Events in the middle, disposable Side Chats below, plus a second tab
// for transparent local Markdown inspection & editing (with UI edit locks).
func (f *fragment) workspaceCardView() {
	s := f.s
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	ui.Column().Key("ws-root").Style(style.Grow(1), style.MinHeight(0), style.Gap(12)).Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			tab := f.filter // 0 = 工作区 (Main + Events + Side Chats), 1 = 记忆库 (L0/L1/L2 Markdown)
			if tab < 0 || tab > 1 {
				tab = 0
			}
			segSeed("ws-tabs", theme.Seed(theme.SeedIris), tab, func(next int) {
				f.clearMemoryEditorLock(s)
				f.filter = next
				f.selected = ""
				s.invalidate()
			},
				s.tr("工作区与旁聊", "Workspace"),
				s.tr("本地记忆库", "Memory"),
			)
		})
		ui.ScrollView().Key("ws-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				tab := f.filter
				if tab < 0 || tab > 1 {
					tab = 0
				}
				ui.Column().Style(style.Gap(12), style.Padding(0, 0, 12, 0)).Children(func() {
					if tab == 0 {
						f.workspaceSessionsTab()
					} else {
						f.workspaceMemoryTab()
					}
				})
			})
		})
	})
}

func (f *fragment) workspaceSessionsTab() {
	s := f.s
	seed := theme.Seed(theme.SeedIris)
	var memSum memory.Summary
	if s.mem != nil {
		memSum = s.mem.List()
	}
	mainRec := s.mainSession()
	sides := s.botSideSessions()
	wbs := s.workbenchSessions()
	inMain := s.isMainSession()
	now := s.data.Now()

	// 1. PROMINENT HERO CARD: 主工作区 · 默认主聊
	heroBg := seed.Container.Alpha(0.55)
	heroBorder := seed.Primary.Alpha(0.28)
	if inMain {
		heroBg = seed.Container
		heroBorder = seed.Primary
	}
	heroSt := style.Of(
		style.Padding(15, 16), style.Radius(20), style.Gap(10),
		style.Background(heroBg), style.BorderWidth(1.6), style.BorderColor(heroBorder),
		style.Cursor(style.CursorPointer),
	)
	if !inMain {
		heroSt = style.Of(heroSt, style.Hover(style.Background(seed.Container.Alpha(0.82))))
	}
	ui.Column().Key("ws-main-hero").Style(heroSt).Role(ui.RoleButton).
		Label(s.tr("主工作区默认主聊", "Main Workspace Chat")).Children(func() {
		ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Width(36), style.Height(36), style.Radius(12), style.Background(seed.Primary), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.Sparkles()).Style(style.FontSize(17), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("主工作区", "Main Workspace")).Style(style.Font(theme.Display), style.FontSize(16), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					badgeText := s.tr("默认主聊", "Main")
					badgeBg := theme.Elevated.Alpha(0.85)
					badgeFg := seed.Primary
					if inMain {
						badgeText = s.tr("● 当前", "● Active")
						badgeBg = seed.Primary
						badgeFg = seed.OnPrimary
					}
					ui.Box().Style(style.Padding(2, 7), style.Radius(999), style.Background(badgeBg), style.NoShrink(true)).Children(func() {
						ui.Text(badgeText).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(badgeFg), style.SingleLine(true))
					})
				})
				ui.Text(s.tr("永续连续对话 · L0/L1/L2 分层上下文", "Continuous thread · L0/L1/L2 context")).
					Style(style.FontSize(11), style.TextColor(seed.OnContainer.Alpha(0.78)), style.SingleLine(true))
			})
		})

		preview := s.tr("日常都在这里聊，压缩与旁聊收尾时自动沉淀到对应事项。", "Your everyday lifeline — distilled into events cleanly at boundaries.")
		if mainRec != nil && strings.TrimSpace(mainRec.Preview) != "" {
			preview = mainRec.Preview
		}
		ui.Box().Style(style.Padding(8, 10), style.Radius(12), style.Background(theme.Elevated.Alpha(0.72))).Children(func() {
			ui.Text(preview).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.LineHeight(1.42))
		})

		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			stats := fmt.Sprintf(s.tr("%d 事项 · %d 日志 · %d 旁聊", "%d events · %d daily · %d side"),
				len(memSum.Events), len(memSum.Daily), len(sides))
			ui.Text(stats).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(seed.OnContainer.Alpha(0.75)), style.Grow(1), style.SingleLine(true))
			ui.Box().Key("ws-open-mem").Style(
				style.Padding(4, 9), style.Radius(999), style.Background(theme.Elevated),
				style.Hover(style.Background(theme.Paper2)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("看记忆", "Memory")).Children(func() {
				ui.Text(s.tr("记忆 →", "Memory →")).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(seed.Primary), style.SingleLine(true))
			}).OnClick(func() {
				f.filter = 1
				s.invalidate()
			})
		})
	}).OnClick(func() {
		s.switchSession(mainSessionID)
	})

	// 2. MOUNTABLE PROJECTS (Top-level projects/<id>/ with independent Knowledge-Wiki)
	var projects []memory.ProjectMeta
	if s.mem != nil {
		projects = s.mem.ListProjects(false)
	}
	activeMounts := s.SessionMountedProjects(s.sess.activeID)
	ui.Column().Key("ws-projects").Style(style.Gap(6)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			lab(s.tr("项目目录 · PROJECTS（可挂载）", "PROJECTS (MOUNTABLE)")).Style(style.Grow(1))
			lbl := s.tr("+ 项目", "+ Project")
			ui.Box().Key("ws-add-prjspace-toggle").Style(
				style.Padding(3, 8), style.Radius(999), style.Background(theme.Paper2),
				style.Hover(style.Background(theme.Ink.Alpha(0.1))),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("新建项目目录", "New project")).Children(func() {
				ui.Text(lbl).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(func() {
				f.fields["add_project_space"] = "1"
				s.invalidate()
			})
		})

		if f.fields["add_project_space"] == "1" {
			// A dialog over the card: the projects under it do not move.
			closePrj := func() {
				f.fields["add_project_space"] = ""
				s.invalidate()
			}
			s.consoleModalDialog(f.inst+"-ws-new-prjspace", s.tr("新建项目目录", "New Project"),
				s.tr("独立目录（sources/ + wiki/ + deliverables/），创建后挂载到当前会话。", "Its own folder (sources/ + wiki/ + deliverables/), mounted to this chat."),
				380, closePrj, func() {
					prjDraft := f.fields["prjspace_draft"]
					prjSig := s.strSig(f.inst+":ws-prjspace-name", &prjDraft)
					createPrj := func() {
						name := strings.TrimSpace(prjSig.Peek())
						if name != "" && s.mem != nil {
							meta, err := s.mem.CreateProjectSpace("", name, "general", "")
							if err != nil {
								s.toast(err.Error())
							} else {
								_ = s.MountProject(s.sess.activeID, meta.ID)
								f.fields["prjspace_draft"] = ""
								prjSig.Set("")
								f.fields["add_project_space"] = ""
								s.toast(s.tr("已创建并挂载项目：", "Created & mounted project: ") + meta.Title)
							}
							s.invalidate()
						}
					}
					s.bindInput(f.inst+":ws-prjspace-name", &prjDraft, func(v string) {
						f.fields["prjspace_draft"] = v
					}).
						Placeholder(s.tr("输入项目名，如 星海并购…", "Project name…")).
						OnSubmit(createPrj).
						Key("ws-prjspace-name").
						Label(s.tr("项目名称", "Project name")).
						Style(style.Width(style.Fill), s.consoleInputStyle())
					modalFooter(func() {
						s.consoleQuietBtn("ws-prjspace-cancel", s.tr("取消", "Cancel"), closePrj)
						s.consolePrimaryBtn("ws-prjspace-create", s.tr("创建", "Create"), createPrj)
					})
				})
		}

		if len(projects) == 0 {
			ui.Box().Style(style.Padding(8, 10), style.Radius(12), style.Background(theme.Paper2.Alpha(0.65))).Children(func() {
				ui.Text(s.tr("暂无项目目录 · 点击「+ 项目」建立独立目录（sources/ + wiki/ + deliverables/），可随时挂载到主聊或旁聊", "No projects yet — create a mountable project directory (sources/ + wiki/ + deliverables/)")).
					Style(style.FontSize(11), style.TextColor(theme.Ink3), style.LineHeight(1.38))
			})
		} else {
			for i, prj := range projects {
				p := prj
				mounted := slices.Contains(activeMounts, p.ID)
				rowBg := theme.Paper2.Alpha(0.55)
				if mounted {
					rowBg = seed.Container.Alpha(0.65)
				}
				ui.Column().Key(fmt.Sprintf("ws-prj-%d-%s", i, p.ID)).Style(
					style.Padding(7, 10), style.Radius(12), style.Gap(5),
					style.Background(rowBg),
				).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Icon(lucide.Folder()).Style(style.FontSize(13), style.TextColor(seed.Primary), style.NoShrink(true))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
							ui.Text(p.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							sub := fmt.Sprintf(s.tr("原件 %d · Wiki %d 页", "%d sources · %d wiki"), p.SourceCount, p.WikiPages)
							if inf, ok := s.teamProjectInfo(p.ID); ok {
								// A Team Project replica: say so, with the caller's role.
								sub = s.tr("团队 · ", "Team · ") + s.roleLabel(inf.MyRole) + " · " + sub
							}
							if p.ExternalMounts > 0 {
								sub += fmt.Sprintf(s.tr(" · 外部目录 %d", " · %d ext"), p.ExternalMounts)
							}
							if p.HasRules {
								sub += s.tr(" · 含规则", " · rules")
							}
							ui.Text(sub).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true))
						})
						mountLbl := s.tr("挂载", "Mount")
						mountBg, mountFg := theme.Elevated, theme.Ink2
						if mounted {
							mountLbl = s.tr("已挂载 ✓", "Mounted ✓")
							mountBg, mountFg = seed.Primary, seed.OnPrimary
						}
						ui.Box().Key("ws-prj-mount-"+p.ID).Style(
							style.Padding(3, 8), style.Radius(999), style.Background(mountBg),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(mountLbl + " " + p.Title).Children(func() {
							ui.Text(mountLbl).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(mountFg), style.SingleLine(true))
						}).OnClick(func() {
							if mounted {
								_ = s.UnmountProject(s.sess.activeID, p.ID)
								s.toast(s.tr("已卸载项目（会话不中断）：", "Unmounted (session stays active): ") + p.Title)
							} else {
								_ = s.MountProject(s.sess.activeID, p.ID)
								s.toast(s.tr("已挂载到当前会话：", "Mounted: ") + p.Title)
							}
						})
						ui.Box().Key("ws-prj-chat-"+p.ID).Style(
							style.Padding(3, 8), style.Radius(999), style.Background(theme.Elevated),
							style.Hover(style.Background(seed.Container)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("开旁聊："+p.Title, "Side chat: "+p.Title)).Children(func() {
							ui.Text(s.tr("+ 旁聊", "+ Chat")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(seed.Primary), style.SingleLine(true))
						}).OnClick(func() {
							s.startSideChat(p.Title, p.ID)
						})
					})
					confirmingPurge := f.fields["confirm_purge_prj"] == p.ID
					roseSeed := theme.Seed(theme.SeedRose)
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Box().Style(style.Grow(1))
						if confirmingPurge {
							ui.Text(s.tr("彻底清除目录与索引？", "Purge files & index?")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.ErrFg), style.SingleLine(true))
							ui.Box().Key("ws-prj-purge-yes-"+p.ID).Style(
								style.Padding(2, 7), style.Radius(999), style.Background(roseSeed.Primary),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(s.tr("确认清除", "Confirm purge")).Children(func() {
								ui.Text(s.tr("确认遗忘", "Purge")).Style(style.FontSize(9.5), style.FontWeight(600), style.TextColor(roseSeed.OnPrimary), style.SingleLine(true))
							}).OnClick(func() {
								f.fields["confirm_purge_prj"] = ""
								if s.mem != nil {
									if rec, err := s.mem.PurgeProject(p.ID, s.sessDB); err != nil {
										s.toast(s.teamErrText(err))
									} else {
										s.UnmountProjectFromAllSessions(p.ID)
										s.toast(fmt.Sprintf(s.tr("已合规清除 #%s（脱敏 %d 条记录，会话未中断）", "Purged %s (%d rows redacted)"), p.Title, rec.RedactedDBRows))
									}
									s.invalidate()
								}
							})
							ui.Box().Key("ws-prj-purge-no-"+p.ID).Style(
								style.Padding(2, 7), style.Radius(999), style.Background(theme.Elevated),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(s.tr("取消清除", "Cancel purge")).Children(func() {
								ui.Text(s.tr("取消", "Cancel")).Style(style.FontSize(9.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
							}).OnClick(func() {
								f.fields["confirm_purge_prj"] = ""
								s.invalidate()
							})
						} else {
							ui.Box().Key("ws-prj-arch-"+p.ID).Style(
								style.Padding(2, 7), style.Radius(999), style.Background(theme.Elevated.Alpha(0.75)),
								style.Hover(style.Background(theme.Elevated)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(s.tr("归档项目："+p.Title, "Archive: "+p.Title)).Children(func() {
								ui.Text(s.tr("归档", "Archive")).Style(style.FontSize(9.5), style.FontWeight(600), style.TextColor(theme.Ink3), style.SingleLine(true))
							}).OnClick(func() {
								if s.mem != nil {
									if err := s.mem.ArchiveProjectSpace(p.ID); err != nil {
										s.toast(s.teamErrText(err))
									} else {
										s.UnmountProjectFromAllSessions(p.ID)
										s.toast(s.tr("已归档项目（会话未中断）：", "Archived (sessions kept): ") + p.Title)
									}
									s.invalidate()
								}
							})
							ui.Box().Key("ws-prj-purge-"+p.ID).Style(
								style.Padding(2, 7), style.Radius(999), style.Background(theme.Elevated.Alpha(0.75)),
								style.Hover(style.Background(theme.ErrBg)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(s.tr("合规清除："+p.Title, "Purge: "+p.Title)).Children(func() {
								ui.Text(s.tr("彻底遗忘", "Purge")).Style(style.FontSize(9.5), style.FontWeight(600), style.TextColor(theme.ErrFg), style.SingleLine(true))
							}).OnClick(func() {
								f.fields["confirm_purge_prj"] = p.ID
								s.invalidate()
							})
						}
					})
				})
			}
		}
	})

	// 2b. ACTIVE EVENTS (Legacy L0/L1/L2 ongoing topics inside the unified workspace)
	ui.Column().Key("ws-events").Style(style.Gap(6)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			lab(s.tr("活跃事项 · EVENTS", "ACTIVE EVENTS")).Style(style.Grow(1))
			lbl := s.tr("+ 事项", "+ Event")
			ui.Box().Key("ws-add-proj-toggle").Style(
				style.Padding(3, 8), style.Radius(999), style.Background(theme.Paper2),
				style.Hover(style.Background(theme.Ink.Alpha(0.1))),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("新建事项", "New event")).Children(func() {
				ui.Text(lbl).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(func() {
				f.fields["add_proj"] = "1"
				s.invalidate()
			})
		})

		if f.fields["add_proj"] == "1" {
			// A dialog over the card: the events under it do not move.
			closeEv := func() {
				f.fields["add_proj"] = ""
				s.setStr(f.inst+":ws-proj-name", &f.draft, "")
				s.invalidate()
			}
			s.consoleModalDialog(f.inst+"-ws-new-proj", s.tr("新建事项", "New Event"),
				s.tr("建立 L1 总览 + L2 笔记空间。", "An overview and a notes space for ongoing work."), 380, closeEv, func() {
					draftSig := s.strSig(f.inst+":ws-proj-name", &f.draft)
					createEv := func() {
						name := strings.TrimSpace(draftSig.Peek())
						if name != "" && s.mem != nil {
							if _, err := s.mem.CreateEvent(name, ""); err != nil {
								s.toast(err.Error())
							} else {
								s.setStr(f.inst+":ws-proj-name", &f.draft, "")
								f.fields["add_proj"] = ""
								s.toast(s.tr("已创建事项：", "Created event: ") + name)
							}
							s.invalidate()
						}
					}
					s.bindInput(f.inst+":ws-proj-name", &f.draft, nil).
						Placeholder(s.tr("输入事项名称，如 Q4发布…", "Event name…")).
						OnSubmit(createEv).
						Key("ws-proj-name").
						Label(s.tr("事项名称", "Event name")).
						Style(style.Width(style.Fill), s.consoleInputStyle())
					modalFooter(func() {
						s.consoleQuietBtn("ws-proj-cancel", s.tr("取消", "Cancel"), closeEv)
						s.consolePrimaryBtn("ws-proj-create", s.tr("创建", "Create"), createEv)
					})
				})
		}

		if len(memSum.Events) == 0 {
			ui.Box().Style(style.Padding(8, 10), style.Radius(12), style.Background(theme.Paper2.Alpha(0.65))).Children(func() {
				ui.Text(s.tr("暂无活跃事项 · 点击「+ 事项」建立 L1 总览 + L2 笔记空间", "No active events yet — click + Event to organize ongoing work")).
					Style(style.FontSize(11), style.TextColor(theme.Ink3), style.LineHeight(1.38))
			})
		} else {
			for i, ev := range memSum.Events {
				item := ev
				ui.Row().Key(fmt.Sprintf("ws-ev-%d-%s", i, item.Name)).Style(
					style.Padding(7, 10), style.Radius(12), style.Gap(8), style.Align(style.Center),
					style.Background(theme.Paper2.Alpha(0.55)),
					style.Hover(style.Background(theme.Paper2), style.X(2)),
					ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
				).Children(func() {
					// Primary clickable region and secondary "+ 旁聊" button are sibling
					// AXButtons so VoiceOver & keyboard navigation can reach both cleanly.
					ui.Row().Key("ws-ev-open-"+item.Name).Style(style.Grow(1), style.MinWidth(0), style.Gap(8), style.Align(style.Center), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(item.Title).Children(func() {
						ui.Icon(lucide.Folder()).Style(style.FontSize(13), style.TextColor(seed.Primary), style.NoShrink(true))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
							ui.Text(item.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							if item.Preview != "" {
								ui.Text(item.Preview).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
							}
						})
					}).OnClick(func() {
						f.filter = 1
						f.openMemoryEditor(s, "event", item.Name)
					})
					ui.Box().Key("ws-ev-chat-"+item.Name).Style(
						style.Padding(3, 8), style.Radius(999), style.Background(theme.Elevated),
						style.Hover(style.Background(seed.Container)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("开旁聊："+item.Title, "Side chat: "+item.Title)).
						Tooltip(s.tr("绑定此事项开启旁聊", "Start a side chat bound to this event")).Children(func() {
						ui.Text(s.tr("+ 旁聊", "+ Chat")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(seed.Primary), style.SingleLine(true))
					}).OnClick(func() {
						s.startSideChat(item.Title, item.Name)
					})
				})
			}
		}
	})

	// 3. SIDE CHATS (Isolated, disposable sub-sessions)
	ui.Column().Key("ws-sides").Style(style.Gap(6)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			lab(s.tr("旁聊 · 临时会话", "SIDE CHATS")).Style(style.Grow(1))
			ui.Box().Key("ws-new-side").Style(
				style.Padding(4, 10), style.Radius(999), style.Background(theme.Ink),
				style.Hover(style.Background(theme.Ink.Alpha(0.85))),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("新建旁聊", "New Side Chat")).Children(func() {
				ui.Text(s.tr("+ 新建旁聊", "+ Side Chat")).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.White), style.SingleLine(true))
			}).OnClick(func() {
				s.startSideChat("", "")
			})
		})

		if len(sides) == 0 {
			ui.Box().Style(style.Padding(10, 12), style.Radius(14), style.Background(theme.Paper2.Alpha(0.55))).Children(func() {
				ui.Text(s.tr("旁聊用于临时深挖或专项实验，不污染主聊上下文；删掉或点沉淀时自动保留要点。", "Side chats isolate temporary deep-dives without cluttering Main Chat. Key insights can be distilled into events.")).
					Style(style.FontSize(11), style.TextColor(theme.Ink3), style.LineHeight(1.42))
			})
		} else {
			// Map event slug -> human title so side chats display friendly Chinese names instead of raw slugs.
			evTitle := map[string]string{}
			for _, ev := range memSum.Events {
				evTitle[ev.Name] = ev.Title
			}
			for i, rec := range sides {
				r := rec
				active := s.sess.activeID == r.ID
				hovered := ui.NewSignal(false)
				rowSt := style.Of(
					style.Padding(9, 10), style.Radius(14), style.Gap(6), style.Align(style.Center),
					ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
				)
				if active {
					rowSt = style.Of(rowSt,
						style.Background(theme.Seed(theme.SeedTeal).Container.Alpha(0.85)),
						style.BorderWidth(1.2), style.BorderColor(theme.Seed(theme.SeedTeal).Primary.Alpha(0.55)),
					)
				} else {
					rowSt = style.Of(rowSt, style.Hover(style.Background(theme.Paper2), style.X(2)))
				}
				ui.Row().Key(fmt.Sprintf("ws-side-%d-%s", i, r.ID)).Style(rowSt).OnHover(func(in bool) {
					hovered.Set(in)
				}).Children(func() {
					// Primary switch button + sibling Promote/Delete buttons so macOS
					// Accessibility never swallows secondary icon buttons under a parent button.
					ui.Column().Key("ws-side-open-"+r.ID).Style(style.Grow(1), style.MinWidth(0), style.Gap(5), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(r.Title).Children(func() {
						ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
							dotCol := theme.Ink3.Alpha(0.45)
							if active {
								dotCol = theme.Seed(theme.SeedTeal).Primary
							}
							ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(dotCol), style.NoShrink(true))
							ui.Text(r.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
						})
						// Line 2: human Event badge (not raw slug) + relative time + preview
						ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Padding(0, 0, 0, 14)).Children(func() {
							if r.Project != "" {
								evLbl := evTitle[r.Project]
								if evLbl == "" {
									evLbl = r.Project
								}
								if rs := []rune(evLbl); len(rs) > 12 {
									evLbl = string(rs[:12]) + "…"
								}
								ui.Box().Style(style.Padding(1, 7), style.Radius(999), style.Background(theme.Elevated.Alpha(0.85)), style.NoShrink(true)).Children(func() {
									ui.Text(evLbl).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
								})
							}
							if r.Preview != "" {
								ui.Text(r.Preview).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
							} else {
								ui.Spacer()
							}
							if ts := relativeTimeShort(r.UpdatedAt, now, s.uiChinese); ts != "" {
								ui.Text(ts).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.NoShrink(true), style.SingleLine(true))
							}
						})
					}).OnClick(func() {
						s.switchSession(r.ID)
					})
					ui.Show(func() bool { return active || hovered.Get() }, func() {
						ui.Row().Key("ws-side-acts-"+r.ID).Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
							ui.Box().Key("ws-prom-"+r.ID).Style(
								style.Width(24), style.Height(24), style.Radius(12),
								style.Hover(style.Background(theme.Elevated)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).
								Label(s.tr("沉淀到记忆", "Distill to memory")).Tooltip(s.tr("提炼要点并沉淀到事项/日志", "Distill highlights to event or daily log")).Children(func() {
								ui.Icon(lucide.Bookmark()).Style(style.FontSize(12), style.TextColor(seed.Primary), style.Margin(style.AutoMargin))
							}).OnClick(func() {
								s.promoteSideChatToMemory(r.ID)
							})

							// Risky worktree sessions arm on the first click and delete on
							// the second (requestDeleteSideChat); others delete at once.
							delBg := style.Transparent
							delTip := s.tr("删除此旁聊（保留已沉淀记忆）", "Delete side chat (keeps saved memory)")
							if s.isSideDeleteArmed(r.ID) {
								delBg = theme.TomatoD.Alpha(0.16)
								delTip = s.tr("worktree 有未保存的工作，再次点击确认删除", "Worktree has unsaved work; click again to confirm delete")
							}
							ui.Box().Key("ws-del-"+r.ID).Style(
								style.Width(24), style.Height(24), style.Radius(12),
								style.Background(delBg), style.Hover(style.Background(theme.Elevated)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).
								Label(s.tr("删除旁聊", "Delete side chat")).Tooltip(delTip).Children(func() {
								ui.Icon(iconTrash).Style(style.FontSize(12), style.TextColor(theme.TomatoD), style.Margin(style.AutoMargin))
							}).OnClick(func() {
								s.requestDeleteSideChat(r.ID, false)
							})
						})
					})
				})
			}
		}
	})

	// 4. WORKBENCH THREADS (Board-only — never loaded into Floating Chat)
	if len(wbs) > 0 {
		ui.Column().Key("ws-workbenches").Style(style.Gap(6)).Children(func() {
			lab(s.tr("工作台线程 · 仅在看板打开", "WORKBENCH THREADS · BOARD ONLY"))
			for i, rec := range wbs {
				wb := rec
				ui.Row().Key(fmt.Sprintf("ws-wb-%d-%s", i, wb.ID)).Style(
					style.Padding(9, 10), style.Radius(14), style.Gap(8), style.Align(style.Center),
					style.Background(theme.Paper2.Alpha(0.55)),
					style.Hover(style.Background(theme.Paper2), style.X(2)),
					ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("在看板打开：", "Open in Board: ") + wb.Title).
					Tooltip(s.tr("工作台线程仅支持看板模式，点击将自动切至看板打开", "Workbench threads open in Board mode")).Children(func() {
					ui.Icon(lucide.Folder()).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.NoShrink(true))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(wb.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						if wb.Preview != "" {
							ui.Text(wb.Preview).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
						} else if ts := relativeTimeShort(wb.UpdatedAt, now, s.uiChinese); ts != "" {
							ui.Text(ts).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true))
						}
					})
					ui.Box().Key("ws-wb-open-badge-"+wb.ID).Style(
						style.Padding(3, 8), style.Radius(999), style.Background(theme.Elevated),
						style.NoShrink(true),
					).Children(func() {
						ui.Text(s.tr("在看板打开 ↗", "Open in Board ↗")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(seed.Primary), style.SingleLine(true))
					})
				}).OnClick(func() {
					s.openWorkbenchInBoard(wb.ID)
				})
			}
		})
	}
}

func (f *fragment) openMemoryEditor(s *Shell, scope, name string) {
	f.clearMemoryEditorLock(s)
	f.selected = scope + ":" + name
	f.fields["mem_scope"] = scope
	f.fields["mem_name"] = name
	if s.mem != nil {
		txt, _, err := s.mem.Read(scope, name)
		if err == nil {
			s.setStr(f.inst+":ws-mem-txt", &f.editX, txt)
		}
		if scope != "index" {
			s.mem.SetEditing(scope, name, true)
		}
	}
	s.invalidate()
}

func (f *fragment) clearMemoryEditorLock(s *Shell) {
	if s.mem == nil || f.fields == nil {
		return
	}
	sc := f.fields["mem_scope"]
	nm := f.fields["mem_name"]
	if sc != "" && sc != "index" {
		s.mem.SetEditing(sc, nm, false)
	}
}

func (f *fragment) workspaceMemoryTab() {
	s := f.s
	if s.mem == nil {
		emptyState(s.tr("记忆库未初始化", "Memory store unavailable"))
		return
	}
	sum := s.mem.List()

	if f.selected != "" {
		scope := f.fields["mem_scope"]
		name := f.fields["mem_name"]
		readOnly := scope == "index"
		title := "INDEX.md"
		switch scope {
		case "user":
			title = "USER.md · " + s.tr("个人画像", "User Profile")
		case "index":
			title = "INDEX.md · " + s.tr("自动路由 (只读)", "Auto Index (Read-only)")
		case "event":
			title = s.tr("L1 总览 · ", "L1 Overview · ") + name
		case "event_notes":
			title = s.tr("L2 笔记 · ", "L2 Notes · ") + name
		case "daily":
			title = s.tr("杂事日志 · ", "Daily Log · ") + name
		}
		edCol := ui.Column().Key("ws-mem-editor").Style(style.Gap(8))
		s.enter(edCol, "ws:ed:"+f.selected, poseFadeUp, style.Transform{}, curve(curveOut, 240))
		edCol.Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Box().Key("ws-mem-back").Style(style.Padding(4, 9), style.Radius(999), style.Background(theme.Paper2), style.Cursor(style.CursorPointer), style.NoShrink(true)).Role(ui.RoleButton).Label(s.tr("返回", "Back")).Children(func() {
					ui.Text(s.tr("← 返回", "← Back")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
				}).OnClick(func() {
					f.clearMemoryEditorLock(s)
					f.selected = ""
					s.invalidate()
				})
				ui.Text(title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			})

			// For Events, offer 1-click switch between L1 OVERVIEW.md and L2 notes.md!
			if scope == "event" || scope == "event_notes" {
				sel := 0
				if scope == "event_notes" {
					sel = 1
				}
				segSeed("ws-ev-tier", theme.Seed(theme.SeedIris), sel, func(next int) {
					targetScope := "event"
					if next == 1 {
						targetScope = "event_notes"
					}
					f.openMemoryEditor(s, targetScope, name)
				},
					s.tr("L1 总览 (OVERVIEW)", "L1 Overview"),
					s.tr("L2 笔记 (notes)", "L2 Notes"),
				)
			}

			if readOnly {
				ui.ScrollView().Key("ws-ro-scroll").Style(style.Height(310)).Children(func() {
					ui.Box().Style(style.Padding(10, 12), style.Radius(14), style.Background(theme.Paper2)).Children(func() {
						ui.Text(f.editX).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.LineHeight(1.48)).Selectable()
					})
				})
				fine(s.tr("事项索引由 Agent Lite 自动维护，无需手动编辑。", "INDEX.md is automatically maintained by Agent Lite."))
			} else {
				s.bindArea(f.inst+":ws-mem-txt", &f.editX, func(string) {
					f.typedAt = s.data.Now()
				}).Placeholder(s.tr("输入 Markdown 内容…", "Write Markdown…")).Key("ws-mem-txt").Label(title).
					Style(fieldStyle(), style.Height(280))
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					btnEl(s.tr("保存修改", "Save"), btnPrimary, true).Key("ws-mem-save").OnClick(func() {
						if _, err := s.mem.Write(scope, name, f.editX); err != nil {
							f.cardToast(err.Error(), nil)
						} else {
							f.cardToast(s.tr("已保存到本地 Markdown ✓", "Saved to Markdown ✓"), nil)
						}
					})
					if (scope == "event" || scope == "event_notes") && name != "" {
						btnEl(s.tr("归档事项", "Archive"), btnGhost, true).Key("ws-mem-archive").OnClick(func() {
							f.clearMemoryEditorLock(s)
							if err := s.mem.ArchiveEvent(name); err == nil {
								f.selected = ""
								f.cardToast(s.tr("已归档并自动更新索引", "Archived & index updated"), nil)
								s.invalidate()
							}
						})
					}
				})
			}
		})
		return
	}

	// Overview of L0 / L1 / L2 local Markdown files
	ui.Column().Key("ws-mem-list").Style(style.Gap(8)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text("~/.agent_lite/workspace").Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true))
			if runtime.GOOS == "darwin" {
				ui.Box().Key("ws-open-finder").Style(
					style.Padding(3, 8), style.Radius(999), style.Background(theme.Paper2),
					style.Hover(style.Background(theme.Ink.Alpha(0.1))),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("在访达打开", "Reveal in Finder")).Children(func() {
					ui.Text(s.tr("访达打开 ↗", "Finder ↗")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
				}).OnClick(func() {
					root := sum.Root
					go func() { _ = exec.Command("open", root).Run() }()
				})
			}
		})

		memItem := func(key, scope, name, label, sub string, icon *ui.SVG) {
			ui.Row().Key(key).Style(
				style.Padding(9, 10), style.Radius(13), style.Gap(9), style.Align(style.Center),
				style.Background(theme.Paper2.Alpha(0.6)),
				style.Hover(style.Background(theme.Paper2), style.X(2.5)),
				ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: snap}),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(label).Children(func() {
				ui.Icon(icon).Style(style.FontSize(14), style.TextColor(theme.Seed(theme.SeedIris).Primary), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					if sub != "" {
						ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					}
				})
				ui.Icon(iconNext).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
			}).OnClick(func() {
				f.openMemoryEditor(s, scope, name)
			})
		}

		lab(s.tr("核心画像与自动路由", "CORE PROFILE & L0 INDEX"))
		memItem("mem-user", "user", "", s.tr("用户画像 (USER.md)", "User Profile (USER.md)"),
			firstNonEmpty(sum.User.Preview, s.tr("跨事项稳定偏好（唯一常驻提示词）", "Stable cross-event preferences")), lucide.Users())
		memItem("mem-index", "index", "", s.tr("事项路由 (INDEX.md · L0)", "Event Router (INDEX.md · L0)"),
			fmt.Sprintf(s.tr("自动维护 · %d 个活跃事项", "Auto-maintained · %d active events"), len(sum.Events)), lucide.BookOpen())

		if len(sum.Events) > 0 {
			lab(s.tr("L1/L2 活跃事项档案", "L1/L2 ACTIVE EVENTS"))
			for i, ev := range sum.Events {
				sub := firstNonEmpty(ev.Preview, ev.Name)
				if ev.NotesLen > 0 {
					sub = fmt.Sprintf("L1+L2 · %s", sub)
				}
				memItem(fmt.Sprintf("mem-ev-%d", i), "event", ev.Name, ev.Title, sub, lucide.Folder())
			}
		}

		if len(sum.Daily) > 0 {
			lab(s.tr("杂事与压缩日志 (daily/)", "DAILY CATCH-ALL LOGS"))
			limit := min(5, len(sum.Daily))
			for i, d := range sum.Daily[:limit] {
				memItem(fmt.Sprintf("mem-d-%d", i), "daily", d.Name, d.Name,
					firstNonEmpty(d.Preview, fmt.Sprintf(s.tr("%d 行记录", "%d lines"), d.Lines)), lucide.Calendar())
			}
		}
	})
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
