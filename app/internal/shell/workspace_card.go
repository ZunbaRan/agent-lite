package shell

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// workspaceCardView renders the left slide-out Agent Workbench card
// (builtin:workspace): a prominent Main Workspace hero card at top, L0/L1/L2
// Active Events in the middle, disposable Side Chats below, plus a second tab
// for transparent local Markdown inspection & editing (with UI edit locks).
func (f *fragment) workspaceCardView(c *ui.Context) {
	s := f.s
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	tab := f.filter // 0 = 工作区 (Main + Events + Side Chats), 1 = 记忆库 (L0/L1/L2 Markdown)
	if tab < 0 || tab > 1 {
		tab = 0
	}

	ui.Column(c.Key("ws-root")).Gap(12).Children(func() {
		if next, changed := segSeed(c, "ws-tabs", theme.Seed(theme.SeedIris), tab,
			s.tr("工作区与旁聊", "Workspace"),
			s.tr("本地记忆库", "Memory"),
		); changed {
			f.clearMemoryEditorLock(s)
			f.filter = next
			f.selected = ""
		}

		if tab == 0 {
			f.workspaceSessionsTab(c)
		} else {
			f.workspaceMemoryTab(c)
		}
	})
}

func (f *fragment) workspaceSessionsTab(c *ui.Context) {
	s := f.s
	seed := theme.Seed(theme.SeedIris)
	var memSum memory.Summary
	if s.mem != nil {
		memSum = s.mem.List()
	}
	mainRec := s.mainSession()
	sides := s.sideSessions()
	inMain := s.isMainSession()
	now := s.data.Now()

	// 1. PROMINENT HERO CARD: 主工作区 · 默认主聊
	heroBg := seed.Container.Alpha(0.55)
	heroBorder := seed.Primary.Alpha(0.28)
	if inMain {
		heroBg = seed.Container
		heroBorder = seed.Primary
	}
	hero := ui.Column(c.Key("ws-main-hero")).Padding(15, 16).Radius(20).Gap(10).
		Background(heroBg).Border(1.6, heroBorder).
		Cursor(ui.CursorPointer).Role(ui.RoleButton).
		Label(s.tr("主工作区默认主聊", "Main Workspace Chat"))
	if hero.Hovered() && !inMain {
		hero.Background(seed.Container.Alpha(0.82))
	}
	if hero.Children(func() {
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(36, 36).Radius(12).Background(seed.Primary).Shrink(0).Children(func() {
				ui.Icon(c, lucide.Sparkles()).FontSize(17).TextColor(seed.OnPrimary).Margin(ui.Auto)
			})
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, s.tr("主工作区", "Main Workspace")).Font(theme.Display).FontSize(16).FontWeight(800).TextColor(theme.Ink).SingleLine()
					badgeText := s.tr("默认主聊", "Main")
					badgeBg := theme.Elevated.Alpha(0.85)
					badgeFg := seed.Primary
					if inMain {
						badgeText = s.tr("● 当前", "● Active")
						badgeBg = seed.Primary
						badgeFg = seed.OnPrimary
					}
					ui.Box(c).Padding(2, 7).Radius(999).Background(badgeBg).Shrink(0).Children(func() {
						ui.Text(c, badgeText).FontSize(10).FontWeight(700).TextColor(badgeFg).SingleLine()
					})
				})
				ui.Text(c, s.tr("永续连续对话 · L0/L1/L2 分层上下文", "Continuous thread · L0/L1/L2 context")).
					FontSize(11).TextColor(seed.OnContainer.Alpha(0.78)).SingleLine()
			})
		})

		preview := s.tr("日常都在这里聊，压缩与旁聊收尾时自动沉淀到对应事项。", "Your everyday lifeline — distilled into events cleanly at boundaries.")
		if mainRec != nil && strings.TrimSpace(mainRec.Preview) != "" {
			preview = mainRec.Preview
		}
		ui.Box(c).Padding(8, 10).Radius(12).Background(theme.Elevated.Alpha(0.72)).Children(func() {
			ui.Text(c, preview).FontSize(12).TextColor(theme.Ink2).LineHeight(1.42)
		})

		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			stats := fmt.Sprintf(s.tr("%d 事项 · %d 日志 · %d 旁聊", "%d events · %d daily · %d side"),
				len(memSum.Events), len(memSum.Daily), len(sides))
			ui.Text(c, stats).FontSize(10.5).FontWeight(600).TextColor(seed.OnContainer.Alpha(0.75)).Grow(1).SingleLine()
			memBtn := ui.Box(c.Key("ws-open-mem")).Padding(4, 9).Radius(999).Background(theme.Elevated).
				Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("看记忆", "Memory")).Shrink(0)
			if memBtn.Hovered() {
				memBtn.Background(theme.Paper2)
			}
			if memBtn.Children(func() {
				ui.Text(c, s.tr("记忆 →", "Memory →")).FontSize(10.5).FontWeight(700).TextColor(seed.Primary).SingleLine()
			}).Clicked() {
				f.filter = 1
			}
		})
	}).Clicked() {
		s.switchSession(mainSessionID)
	}

	// 2. ACTIVE EVENTS (L0/L1/L2 ongoing topics inside the unified workspace)
	ui.Column(c.Key("ws-events")).Gap(6).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			lab(c, s.tr("活跃事项 · EVENTS", "ACTIVE EVENTS")).Grow(1)
			addingEv := f.fields["add_proj"] == "1"
			addBtn := ui.Box(c.Key("ws-add-proj-toggle")).Padding(3, 8).Radius(999).Background(theme.Paper2).
				Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("新建事项", "New event")).Shrink(0)
			if addBtn.Hovered() {
				addBtn.Background(theme.Ink.Alpha(0.1))
			}
			lbl := s.tr("+ 事项", "+ Event")
			if addingEv {
				lbl = s.tr("取消", "Cancel")
			}
			if addBtn.Children(func() {
				ui.Text(c, lbl).FontSize(10.5).FontWeight(700).TextColor(theme.Ink2).SingleLine()
			}).Clicked() {
				if addingEv {
					f.fields["add_proj"] = ""
					f.draft = ""
				} else {
					f.fields["add_proj"] = "1"
				}
			}
		})

		if f.fields["add_proj"] == "1" {
			ui.Row(c.Key("ws-new-proj-row")).Gap(6).AlignItems(ui.Center).Children(func() {
				inp := f.input(c, "ws-proj-name", &f.draft, s.tr("输入事项名称，如 Q4发布…", "Event name…"), s.tr("事项名称", "Event name"))
				inp.Grow(1)
				if btnEl(c, s.tr("创建", "Create"), btnPrimary, true).Clicked() || inp.Submitted() {
					name := strings.TrimSpace(f.draft)
					if name != "" && s.mem != nil {
						if _, err := s.mem.CreateEvent(name, ""); err != nil {
							s.toast(err.Error())
						} else {
							f.draft = ""
							f.fields["add_proj"] = ""
							s.toast(s.tr("已创建事项：", "Created event: ") + name)
						}
					}
				}
			})
		}

		if len(memSum.Events) == 0 {
			ui.Box(c).Padding(8, 10).Radius(12).Background(theme.Paper2.Alpha(0.65)).Children(func() {
				ui.Text(c, s.tr("暂无活跃事项 · 点击「+ 事项」建立 L1 总览 + L2 笔记空间", "No active events yet — click + Event to organize ongoing work")).
					FontSize(11).TextColor(theme.Ink3).LineHeight(1.38)
			})
		} else {
			for i, ev := range memSum.Events {
				item := ev
				row := ui.Row(c.Key(fmt.Sprintf("ws-ev-%d-%s", i, item.Name))).Padding(7, 10).Radius(12).Gap(8).
					AlignItems(ui.Center).Background(theme.Paper2.Alpha(0.55))
				evPose := ui.Pose{}
				if row.Hovered() {
					row.Background(theme.Paper2)
					evPose = ui.Pose{X: 2}
				}
				row.AnimatePose(evPose, snap)
				var launchSide, openEv bool
				row.Children(func() {
					// Primary clickable region and secondary "+ 旁聊" button are sibling
					// AXButtons so VoiceOver & keyboard navigation can reach both cleanly.
					mainBtn := ui.Row(c.Key("ws-ev-open-"+item.Name)).Grow(1).MinWidth(0).Gap(8).AlignItems(ui.Center).
						Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(item.Title)
					if mainBtn.Children(func() {
						ui.Icon(c, lucide.Folder()).FontSize(13).TextColor(seed.Primary).Shrink(0)
						ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
							ui.Text(c, item.Title).FontSize(12.5).FontWeight(650).TextColor(theme.Ink).SingleLine()
							if item.Preview != "" {
								ui.Text(c, item.Preview).FontSize(10.5).TextColor(theme.Ink3).SingleLine()
							}
						})
					}).Clicked() {
						openEv = true
					}
					sb := ui.Box(c.Key("ws-ev-chat-"+item.Name)).Padding(3, 8).Radius(999).Background(theme.Elevated).
						Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("开旁聊："+item.Title, "Side chat: "+item.Title)).
						Tooltip(s.tr("绑定此事项开启旁聊", "Start a side chat bound to this event")).Shrink(0)
					if sb.Hovered() {
						sb.Background(seed.Container)
					}
					if sb.Children(func() {
						ui.Text(c, s.tr("+ 旁聊", "+ Chat")).FontSize(10).FontWeight(700).TextColor(seed.Primary).SingleLine()
					}).Clicked() {
						launchSide = true
					}
				})
				if launchSide {
					s.startSideChat(item.Title, item.Name)
				} else if openEv {
					f.filter = 1
					f.openMemoryEditor(s, "event", item.Name)
				}
			}
		}
	})

	// 3. SIDE CHATS (Isolated, disposable sub-sessions)
	ui.Column(c.Key("ws-sides")).Gap(6).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			lab(c, s.tr("旁聊 · 临时会话", "SIDE CHATS")).Grow(1)
			newSide := ui.Box(c.Key("ws-new-side")).Padding(4, 10).Radius(999).Background(theme.Ink).
				Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("新建旁聊", "New Side Chat")).Shrink(0)
			if newSide.Hovered() {
				newSide.Background(theme.Ink.Alpha(0.85))
			}
			if newSide.Children(func() {
				ui.Text(c, s.tr("+ 新建旁聊", "+ Side Chat")).FontSize(10.5).FontWeight(700).TextColor(theme.White).SingleLine()
			}).Clicked() {
				s.startSideChat("", "")
			}
		})

		if len(sides) == 0 {
			ui.Box(c).Padding(10, 12).Radius(14).Background(theme.Paper2.Alpha(0.55)).Children(func() {
				ui.Text(c, s.tr("旁聊用于临时深挖或专项实验，不污染主聊上下文；删掉或点沉淀时自动保留要点。", "Side chats isolate temporary deep-dives without cluttering Main Chat. Key insights can be distilled into events.")).
					FontSize(11).TextColor(theme.Ink3).LineHeight(1.42)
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
				row := ui.Row(c.Key(fmt.Sprintf("ws-side-%d-%s", i, r.ID))).Padding(9, 10).Radius(14).Gap(6).
					AlignItems(ui.Center)
				sidePose := ui.Pose{}
				if active {
					row.Background(theme.Seed(theme.SeedTeal).Container.Alpha(0.85)).
						Border(1.2, theme.Seed(theme.SeedTeal).Primary.Alpha(0.55))
				} else if row.Hovered() {
					row.Background(theme.Paper2)
					sidePose = ui.Pose{X: 2}
				}
				row.AnimatePose(sidePose, snap)
				var doPromote, doDelete, doSwitch bool
				showActions := row.Hovered() || active
				row.Children(func() {
					// Primary switch button + sibling Promote/Delete buttons so macOS
					// Accessibility never swallows secondary icon buttons under a parent button.
					mainCol := ui.Column(c.Key("ws-side-open-"+r.ID)).Grow(1).MinWidth(0).Gap(5).
						Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(r.Title)
					if mainCol.Children(func() {
						ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
							dotCol := theme.Ink3.Alpha(0.45)
							if active {
								dotCol = theme.Seed(theme.SeedTeal).Primary
							}
							ui.Box(c).Size(7, 7).Radius(4).Background(dotCol).Shrink(0)
							ui.Text(c, r.Title).FontSize(12.5).FontWeight(700).TextColor(theme.Ink).Grow(1).MinWidth(0).SingleLine()
						})
						// Line 2: human Event badge (not raw slug) + relative time + preview
						ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(0, 0, 0, 14).Children(func() {
							if r.Project != "" {
								evLbl := evTitle[r.Project]
								if evLbl == "" {
									evLbl = r.Project
								}
								if rs := []rune(evLbl); len(rs) > 12 {
									evLbl = string(rs[:12]) + "…"
								}
								ui.Box(c).Padding(1, 7).Radius(999).Background(theme.Elevated.Alpha(0.85)).Shrink(0).Children(func() {
									ui.Text(c, evLbl).FontSize(10).FontWeight(650).TextColor(theme.Ink2).SingleLine()
								})
							}
							if r.Preview != "" {
								ui.Text(c, r.Preview).FontSize(11).TextColor(theme.Ink3).Grow(1).MinWidth(0).SingleLine()
							} else {
								ui.Spacer(c)
							}
							if ts := relativeTimeShort(r.UpdatedAt, now, s.uiChinese); ts != "" {
								ui.Text(c, ts).FontSize(10).TextColor(theme.Ink3).Shrink(0).SingleLine()
							}
						})
					}).Clicked() {
						doSwitch = true
					}
					if showActions {
						ui.Row(c.Key("ws-side-acts-"+r.ID)).Gap(4).AlignItems(ui.Center).Shrink(0).Children(func() {
							pb := ui.Box(c.Key("ws-prom-"+r.ID)).Size(24, 24).Radius(12).
								Cursor(ui.CursorPointer).Role(ui.RoleButton).
								Label(s.tr("沉淀到记忆", "Distill to memory")).Tooltip(s.tr("提炼要点并沉淀到事项/日志", "Distill highlights to event or daily log")).Shrink(0)
							if pb.Hovered() {
								pb.Background(theme.Elevated)
							}
							if pb.Children(func() {
								ui.Icon(c, lucide.Bookmark()).FontSize(12).TextColor(seed.Primary).Margin(ui.Auto)
							}).Clicked() {
								doPromote = true
							}

							db := ui.Box(c.Key("ws-del-"+r.ID)).Size(24, 24).Radius(12).
								Cursor(ui.CursorPointer).Role(ui.RoleButton).
								Label(s.tr("删除旁聊", "Delete side chat")).Tooltip(s.tr("删除此旁聊（保留已沉淀记忆）", "Delete side chat (keeps saved memory)")).Shrink(0)
							if db.Hovered() {
								db.Background(theme.Elevated)
							}
							if db.Children(func() {
								ui.Icon(c, iconTrash).FontSize(12).TextColor(theme.TomatoD).Margin(ui.Auto)
							}).Clicked() {
								doDelete = true
							}
						})
					}
				})

				switch {
				case doDelete:
					s.deleteSideChat(r.ID)
				case doPromote:
					s.promoteSideChatToMemory(r.ID)
				case doSwitch:
					s.switchSession(r.ID)
				}
			}
		}
	})
}

func (f *fragment) openMemoryEditor(s *Shell, scope, name string) {
	f.clearMemoryEditorLock(s)
	f.selected = scope + ":" + name
	f.fields["mem_scope"] = scope
	f.fields["mem_name"] = name
	if s.mem != nil {
		txt, _, err := s.mem.Read(scope, name)
		if err == nil {
			f.editX = txt
		}
		if scope != "index" {
			s.mem.SetEditing(scope, name, true)
		}
	}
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

func (f *fragment) workspaceMemoryTab(c *ui.Context) {
	s := f.s
	if s.mem == nil {
		emptyState(c, s.tr("记忆库未初始化", "Memory store unavailable"))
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
		edCol := ui.Column(c.Key("ws-mem-editor")).Gap(8)
		s.enter(c, edCol, "ws:ed:"+f.selected, poseFadeUp, ui.Pose{}, curve(curveOut, 240))
		edCol.Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				back := ui.Box(c.Key("ws-mem-back")).Padding(4, 9).Radius(999).Background(theme.Paper2).
					Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("返回", "Back")).Shrink(0)
				if back.Children(func() {
					ui.Text(c, s.tr("← 返回", "← Back")).FontSize(11).FontWeight(700).TextColor(theme.Ink2).SingleLine()
				}).Clicked() {
					f.clearMemoryEditorLock(s)
					f.selected = ""
				}
				ui.Text(c, title).FontSize(12).FontWeight(700).TextColor(theme.Ink).Grow(1).MinWidth(0).SingleLine()
			})

			// For Events, offer 1-click switch between L1 OVERVIEW.md and L2 notes.md!
			if scope == "event" || scope == "event_notes" {
				sel := 0
				if scope == "event_notes" {
					sel = 1
				}
				if next, changed := segSeed(c, "ws-ev-tier", theme.Seed(theme.SeedIris), sel,
					s.tr("L1 总览 (OVERVIEW)", "L1 Overview"),
					s.tr("L2 笔记 (notes)", "L2 Notes"),
				); changed {
					targetScope := "event"
					if next == 1 {
						targetScope = "event_notes"
					}
					f.openMemoryEditor(s, targetScope, name)
				}
			}

			if readOnly {
				ui.Scroll(c.Key("ws-ro-scroll")).Height(310).Children(func() {
					ui.Box(c).Padding(10, 12).Radius(14).Background(theme.Paper2).Children(func() {
						ui.Text(c, f.editX).FontSize(11.5).TextColor(theme.Ink2).LineHeight(1.48).Selectable()
					})
				})
				fine(c, s.tr("事项索引由 Agent Lite 自动维护，无需手动编辑。", "INDEX.md is automatically maintained by Agent Lite."))
			} else {
				ed := field(ui.TextArea(c.Key("ws-mem-txt"), &f.editX).Placeholder(s.tr("输入 Markdown 内容…", "Write Markdown…")).Label(title)).Height(280)
				if ed.Changed() {
					f.typedAt = s.data.Now()
				}
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					if btnEl(c, s.tr("保存修改", "Save"), btnPrimary, true).Clicked() {
						if _, err := s.mem.Write(scope, name, f.editX); err != nil {
							f.cardToast(err.Error(), nil)
						} else {
							f.cardToast(s.tr("已保存到本地 Markdown ✓", "Saved to Markdown ✓"), nil)
						}
					}
					if (scope == "event" || scope == "event_notes") && name != "" {
						if btnEl(c, s.tr("归档事项", "Archive"), btnGhost, true).Clicked() {
							f.clearMemoryEditorLock(s)
							if err := s.mem.ArchiveEvent(name); err == nil {
								f.selected = ""
								f.cardToast(s.tr("已归档并自动更新索引", "Archived & index updated"), nil)
							}
						}
					}
				})
			}
		})
		return
	}

	// Overview of L0 / L1 / L2 local Markdown files
	ui.Column(c.Key("ws-mem-list")).Gap(8).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "~/.agent_lite/workspace").FontSize(10.5).TextColor(theme.Ink3).Grow(1).SingleLine()
			if runtime.GOOS == "darwin" {
				ob := ui.Box(c.Key("ws-open-finder")).Padding(3, 8).Radius(999).Background(theme.Paper2).
					Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("在访达打开", "Reveal in Finder")).Shrink(0)
				if ob.Hovered() {
					ob.Background(theme.Ink.Alpha(0.1))
				}
				if ob.Children(func() {
					ui.Text(c, s.tr("访达打开 ↗", "Finder ↗")).FontSize(10).FontWeight(700).TextColor(theme.Ink2).SingleLine()
				}).Clicked() {
					root := sum.Root
					go func() { _ = exec.Command("open", root).Run() }()
				}
			}
		})

		memItem := func(key, scope, name, label, sub string, icon *ui.SVG) {
			r := ui.Row(c.Key(key)).Padding(9, 10).Radius(13).Gap(9).AlignItems(ui.Center).
				Background(theme.Paper2.Alpha(0.6)).Cursor(ui.CursorPointer).
				Role(ui.RoleButton).Label(label)
			to := ui.Pose{}
			if r.Hovered() {
				r.Background(theme.Paper2)
				to = ui.Pose{X: 2.5}
			}
			r.AnimatePose(to, snap)
			if r.Children(func() {
				ui.Icon(c, icon).FontSize(14).TextColor(theme.Seed(theme.SeedIris).Primary).Shrink(0)
				ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
					ui.Text(c, label).FontSize(12.5).FontWeight(650).TextColor(theme.Ink).SingleLine()
					if sub != "" {
						ui.Text(c, sub).FontSize(10.5).TextColor(theme.Ink3).SingleLine()
					}
				})
				ui.Icon(c, iconNext).FontSize(12).TextColor(theme.Ink3).Shrink(0)
			}).Clicked() {
				f.openMemoryEditor(s, scope, name)
			}
		}

		lab(c, s.tr("核心画像与自动路由", "CORE PROFILE & L0 INDEX"))
		memItem("mem-user", "user", "", s.tr("用户画像 (USER.md)", "User Profile (USER.md)"),
			firstNonEmpty(sum.User.Preview, s.tr("跨事项稳定偏好（唯一常驻提示词）", "Stable cross-event preferences")), lucide.Users())
		memItem("mem-index", "index", "", s.tr("事项路由 (INDEX.md · L0)", "Event Router (INDEX.md · L0)"),
			fmt.Sprintf(s.tr("自动维护 · %d 个活跃事项", "Auto-maintained · %d active events"), len(sum.Events)), lucide.BookOpen())

		if len(sum.Events) > 0 {
			lab(c, s.tr("L1/L2 活跃事项档案", "L1/L2 ACTIVE EVENTS"))
			for i, ev := range sum.Events {
				sub := firstNonEmpty(ev.Preview, ev.Name)
				if ev.NotesLen > 0 {
					sub = fmt.Sprintf("L1+L2 · %s", sub)
				}
				memItem(fmt.Sprintf("mem-ev-%d", i), "event", ev.Name, ev.Title, sub, lucide.Folder())
			}
		}

		if len(sum.Daily) > 0 {
			lab(c, s.tr("杂事与压缩日志 (daily/)", "DAILY CATCH-ALL LOGS"))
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
