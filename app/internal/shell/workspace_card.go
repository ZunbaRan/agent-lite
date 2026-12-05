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
// (builtin:workspace): a prominent Main Workspace hero card at top, scoped
// Projects in the middle, disposable Side Chats below, plus a second tab for
// transparent local Markdown memory inspection & editing.
func (f *fragment) workspaceCardView(c *ui.Context) {
	s := f.s
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	tab := f.filter // 0 = 工作区 (Sessions & Projects), 1 = 记忆库 (Markdown Memory)
	if tab < 0 || tab > 1 {
		tab = 0
	}

	ui.Column(c.Key("ws-root")).Gap(12).Children(func() {
		// Top segmented switcher: 工作区 | 记忆库
		if next, changed := segSeed(c, "ws-tabs", theme.Seed(theme.SeedIris), tab,
			s.tr("工作区与旁聊", "Workspace"),
			s.tr("本地记忆库", "Memory"),
		); changed {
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

	// 1. PROMINENT HERO CARD: 主工作区 · 默认主聊 (visibly larger & richer than side chats)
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
				ui.Text(c, s.tr("永续连续对话 · 长期记忆与工具互通", "Continuous thread · Full long-term memory")).
					FontSize(11).TextColor(seed.OnContainer.Alpha(0.78)).SingleLine()
			})
		})

		// Latest preview inside Main Workspace
		preview := s.tr("日常都在这里聊，所有偏好与进展自动沉淀。", "Your everyday lifeline — preferences and context live here.")
		if mainRec != nil && strings.TrimSpace(mainRec.Preview) != "" {
			preview = mainRec.Preview
		}
		ui.Box(c).Padding(8, 10).Radius(12).Background(theme.Elevated.Alpha(0.72)).Children(func() {
			ui.Text(c, preview).FontSize(12).TextColor(theme.Ink2).LineHeight(1.42)
		})

		// Workspace summary strip + quick memory / folder actions
		memCount := len(memSum.Projects) + len(memSum.Areas) + len(memSum.Daily) + 2
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			stats := fmt.Sprintf(s.tr("%d 项目 · %d 记忆 · %d 旁聊", "%d projects · %d memories · %d side"),
				len(memSum.Projects), memCount, len(sides))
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

	// 2. SCOPED PROJECTS inside the same unified workspace
	ui.Column(c.Key("ws-projects")).Gap(6).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			lab(c, s.tr("项目空间", "PROJECTS")).Grow(1)
			addingProj := f.fields["add_proj"] == "1"
			addBtn := ui.Box(c.Key("ws-add-proj-toggle")).Padding(3, 8).Radius(999).Background(theme.Paper2).
				Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("新建项目", "New project")).Shrink(0)
			if addBtn.Hovered() {
				addBtn.Background(theme.Ink.Alpha(0.1))
			}
			lbl := s.tr("+ 项目", "+ Project")
			if addingProj {
				lbl = s.tr("取消", "Cancel")
			}
			if addBtn.Children(func() {
				ui.Text(c, lbl).FontSize(10.5).FontWeight(700).TextColor(theme.Ink2).SingleLine()
			}).Clicked() {
				if addingProj {
					f.fields["add_proj"] = ""
					f.draft = ""
				} else {
					f.fields["add_proj"] = "1"
				}
			}
		})

		if f.fields["add_proj"] == "1" {
			ui.Row(c.Key("ws-new-proj-row")).Gap(6).AlignItems(ui.Center).Children(func() {
				inp := f.input(c, "ws-proj-name", &f.draft, s.tr("输入项目名称，如 Q4发布…", "Project name…"), s.tr("项目名称", "Project name"))
				inp.Grow(1)
				if btnEl(c, s.tr("创建", "Create"), btnPrimary, true).Clicked() || inp.Submitted() {
					name := strings.TrimSpace(f.draft)
					if name != "" && s.mem != nil {
						if _, err := s.mem.CreateProject(name, ""); err != nil {
							s.toast(err.Error())
						} else {
							f.draft = ""
							f.fields["add_proj"] = ""
							s.toast(s.tr("已创建项目空间：", "Created project: ") + name)
						}
					}
				}
			})
		}

		if len(memSum.Projects) == 0 {
			ui.Box(c).Padding(8, 10).Radius(12).Background(theme.Paper2.Alpha(0.65)).Children(func() {
				ui.Text(c, s.tr("暂无专项项目 · 点击「+ 项目」建立独立项目记忆切片", "No projects yet — click + Project to slice memory per project")).
					FontSize(11).TextColor(theme.Ink3).LineHeight(1.38)
			})
		} else {
			for i, p := range memSum.Projects {
				proj := p
				row := ui.Row(c.Key(fmt.Sprintf("ws-proj-%d-%s", i, proj.Name))).Padding(7, 10).Radius(12).Gap(8).
					AlignItems(ui.Center).Background(theme.Paper2.Alpha(0.55)).Cursor(ui.CursorPointer)
				if row.Hovered() {
					row.Background(theme.Paper2)
				}
				var launchSide bool
				rowClicked := row.Children(func() {
					ui.Icon(c, lucide.Folder()).FontSize(13).TextColor(seed.Primary).Shrink(0)
					ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
						ui.Text(c, proj.Title).FontSize(12.5).FontWeight(650).TextColor(theme.Ink).SingleLine()
						if proj.Preview != "" {
							ui.Text(c, proj.Preview).FontSize(10.5).TextColor(theme.Ink3).SingleLine()
						}
					})
					sb := ui.Box(c.Key("ws-proj-chat-"+proj.Name)).Padding(3, 8).Radius(999).Background(theme.Elevated).
						Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("开旁聊", "Side chat")).
						Tooltip(s.tr("以此项目上下文开启旁聊", "Start a side chat for this project")).Shrink(0)
					if sb.Hovered() {
						sb.Background(seed.Container)
					}
					if sb.Children(func() {
						ui.Text(c, s.tr("+ 旁聊", "+ Chat")).FontSize(10).FontWeight(700).TextColor(seed.Primary).SingleLine()
					}).Clicked() {
						launchSide = true
					}
				}).Clicked()
				if launchSide {
					s.startSideChat(proj.Title, proj.Name)
				} else if rowClicked {
					f.filter = 1
					f.selected = "project:" + proj.Name
					f.loadMemoryEditor(s, "project", proj.Name)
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
				ui.Text(c, s.tr("旁聊用于临时深挖或专项实验，不污染主聊上下文，删掉也不丢已沉淀的长期记忆。", "Side chats isolate temporary deep-dives without cluttering Main Chat. Deleting one never erases saved memory.")).
					FontSize(11).TextColor(theme.Ink3).LineHeight(1.42)
			})
		} else {
			for i, rec := range sides {
				r := rec
				active := s.sess.activeID == r.ID
				row := ui.Row(c.Key(fmt.Sprintf("ws-side-%d-%s", i, r.ID))).Padding(9, 10).Radius(14).Gap(8).
					AlignItems(ui.Center).Cursor(ui.CursorPointer)
				if active {
					row.Background(theme.Seed(theme.SeedTeal).Container.Alpha(0.85)).
						Border(1.2, theme.Seed(theme.SeedTeal).Primary.Alpha(0.55))
				} else if row.Hovered() {
					row.Background(theme.Paper2)
				}
				var doPromote, doDelete bool
				clicked := row.Children(func() {
					dotCol := theme.Ink3.Alpha(0.45)
					if active {
						dotCol = theme.Seed(theme.SeedTeal).Primary
					}
					ui.Box(c).Size(7, 7).Radius(4).Background(dotCol).Shrink(0)
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
							ui.Text(c, r.Title).FontSize(12.5).FontWeight(650).TextColor(theme.Ink).Grow(1).MinWidth(0).SingleLine()
							if r.Project != "" {
								ui.Box(c).Padding(1, 6).Radius(999).Background(theme.Paper2).Shrink(0).Children(func() {
									ui.Text(c, "#"+r.Project).FontSize(9.5).FontWeight(650).TextColor(theme.Ink2).SingleLine()
								})
							}
							if ts := relativeTimeShort(r.UpdatedAt, now, s.uiChinese); ts != "" {
								ui.Text(c, ts).FontSize(10).TextColor(theme.Ink3).Shrink(0).SingleLine()
							}
						})
						if r.Preview != "" {
							ui.Text(c, r.Preview).FontSize(11).TextColor(theme.Ink3).SingleLine()
						}
					})
					// Hover / active quick actions: Promote to memory & Delete
					showActions := row.Hovered() || active
					if showActions {
						pb := ui.Box(c.Key("ws-prom-"+r.ID)).Size(24, 24).Radius(12).
							Cursor(ui.CursorPointer).Role(ui.RoleButton).
							Label(s.tr("沉淀到记忆", "Save to memory")).Tooltip(s.tr("将要点沉淀到记忆库", "Promote highlights to memory")).Shrink(0)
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
							Label(s.tr("删除旁聊", "Delete side chat")).Tooltip(s.tr("删除此旁聊（不影响已沉淀记忆）", "Delete side chat (keeps saved memory)")).Shrink(0)
						if db.Hovered() {
							db.Background(theme.Elevated)
						}
						if db.Children(func() {
							ui.Icon(c, iconTrash).FontSize(12).TextColor(theme.TomatoD).Margin(ui.Auto)
						}).Clicked() {
							doDelete = true
						}
					}
				}).Clicked()

				switch {
				case doDelete:
					s.deleteSideChat(r.ID)
				case doPromote:
					s.promoteSideChatToMemory(r.ID)
				case clicked:
					s.switchSession(r.ID)
				}
			}
		}
	})
}

func (f *fragment) loadMemoryEditor(s *Shell, scope, name string) {
	if s.mem == nil {
		return
	}
	txt, _, err := s.mem.Read(scope, name)
	if err == nil {
		f.editX = txt
	}
	f.fields["mem_scope"] = scope
	f.fields["mem_name"] = name
}

func (f *fragment) workspaceMemoryTab(c *ui.Context) {
	s := f.s
	if s.mem == nil {
		emptyState(c, s.tr("记忆库未初始化", "Memory store unavailable"))
		return
	}
	sum := s.mem.List()

	// If editing/viewing a specific Markdown memory file, show clean inline editor.
	if f.selected != "" {
		scope := f.fields["mem_scope"]
		name := f.fields["mem_name"]
		title := "MEMORY.md"
		switch scope {
		case "user":
			title = "USER.md · " + s.tr("用户画像", "User Profile")
		case "core":
			title = "MEMORY.md · " + s.tr("核心索引", "Core Index")
		case "project":
			title = s.tr("项目记忆 · ", "Project · ") + name
		case "daily":
			title = s.tr("每日日志 · ", "Daily Log · ") + name
		case "area":
			title = s.tr("领域记忆 · ", "Area · ") + name
		}
		ui.Column(c.Key("ws-mem-editor")).Gap(8).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				back := ui.Box(c.Key("ws-mem-back")).Padding(4, 9).Radius(999).Background(theme.Paper2).
					Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr("返回", "Back")).Shrink(0)
				if back.Children(func() {
					ui.Text(c, s.tr("← 返回", "← Back")).FontSize(11).FontWeight(700).TextColor(theme.Ink2).SingleLine()
				}).Clicked() {
					f.selected = ""
				}
				ui.Text(c, title).FontSize(12.5).FontWeight(700).TextColor(theme.Ink).Grow(1).MinWidth(0).SingleLine()
			})
			ed := ui.TextInput(c.Key("ws-mem-txt"), &f.editX).Multiline(true).Height(280).
				Padding(10, 12).Radius(14).Background(theme.Paper2).FontSize(12).TextColor(theme.Ink)
			if ed.Changed() {
				f.typedAt = s.data.Now()
			}
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if btnEl(c, s.tr("保存修改", "Save"), btnPrimary, true).Clicked() {
					if _, err := s.mem.Write(scope, name, f.editX); err != nil {
						s.toast(err.Error())
					} else {
						s.toast(s.tr("记忆已保存到本地 Markdown", "Saved to local Markdown"))
					}
				}
				if scope == "project" && name != "" {
					if btnEl(c, s.tr("归档项目", "Archive"), btnGhost, true).Clicked() {
						if err := s.mem.ArchiveProject(name); err == nil {
							f.selected = ""
							s.toast(s.tr("已归档项目记忆", "Project archived"))
						}
					}
				}
			})
		})
		return
	}

	// Overview of all local Markdown memory files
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
				Background(theme.Paper2.Alpha(0.6)).Cursor(ui.CursorPointer)
			if r.Hovered() {
				r.Background(theme.Paper2)
			}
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
				f.selected = scope + ":" + name
				f.loadMemoryEditor(s, scope, name)
			}
		}

		lab(c, s.tr("L1 全局核心记忆", "L1 GLOBAL CORE"))
		memItem("mem-user", "user", "", s.tr("用户画像 (USER.md)", "User Profile (USER.md)"),
			firstNonEmpty(sum.User.Preview, s.tr("称呼、偏好与沟通风格", "Preferences and style")), lucide.Users())
		memItem("mem-core", "core", "", s.tr("核心索引 (MEMORY.md)", "Core Index (MEMORY.md)"),
			fmt.Sprintf(s.tr("%d 行 · %s", "%d lines · %s"), sum.Core.Lines, firstNonEmpty(sum.Core.Preview, s.tr("全局共识与项目路由", "Durable facts & router"))), lucide.BookOpen())

		if len(sum.Projects) > 0 {
			lab(c, s.tr("L2 项目切片记忆", "L2 PROJECT MEMORY"))
			for i, p := range sum.Projects {
				memItem(fmt.Sprintf("mem-p-%d", i), "project", p.Name, p.Title,
					firstNonEmpty(p.Preview, p.Name+".md"), lucide.Folder())
			}
		}

		if len(sum.Daily) > 0 {
			lab(c, s.tr("L3 每日流水日志", "L3 DAILY LOGS"))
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
