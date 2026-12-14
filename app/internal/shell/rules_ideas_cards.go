package shell

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

// ---------- Ideas Quiet Inbox Card (`builtin:ideas`, PRD PRO-03) ----------

func (f *fragment) ideasCardView() {
	s := f.s
	seed := theme.Seed(theme.SeedOchre)

	ui.Column().Key("ideas-root").Style(style.Grow(1), style.MinHeight(0), style.Gap(10)).Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			lastAt, lastRes := s.data.Ideas.LastScanInfo()
			sub := s.tr("每小时后台只读分析 · 仅写 Ideas 列表 · 宁缺毋滥", "Hourly read-all / write-ideas-only scan · zero-noise")
			if lastAt != nil {
				sub = fmt.Sprintf(s.tr("上次扫描 %s · %s", "Last scan %s · %s"), lastAt.Format("01-02 15:04"), lastRes)
			}
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("静默主动洞察 · IDEAS", "QUIET PROACTIVE IDEAS")).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(seed.Primary))
					ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				ui.Box().Key("ideas-scan-now").Style(
					style.Padding(4, 10), style.Radius(999), style.Background(seed.Primary),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("立即扫描", "Scan now")).Children(func() {
					ui.Text(s.tr("立即扫描", "Scan now")).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.SingleLine(true))
				}).OnClick(func() {
					s.toast(s.tr("正在后台只读分析工作区…", "Running quiet Ideas analysis…"))
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
						defer cancel()
						msg, err := s.RunIdeasScanNow(ctx)
						s.onMain(func() {
							if err != nil {
								s.toast(err.Error())
							} else {
								s.toast(msg)
							}
							s.invalidate()
						})
					}()
				})
			})
		})

		ui.ScrollView().Key("ideas-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				active := s.data.Ideas.List(apps.IdeaActive)
				ui.Column().Style(style.Gap(8), style.Padding(0, 0, 12, 0)).Children(func() {
					if len(active) == 0 {
						ui.Column().Style(
							style.Padding(16, 14), style.Radius(16), style.Gap(6),
							style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							ui.Text(s.tr("当前没有新的高价值建议", "No new high-signal ideas right now")).Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(s.tr("内置每小时扫描只读取项目、记忆、日历和待办，绝不强行硬凑建议，也绝不修改你的任何文件。有真正值得提醒的遗漏或机会才会安静停在这里。", "The built-in hourly analyzer reads projects, wiki, calendar & todos read-only and never invents filler. Real high-signal suggestions appear here quietly.")).
								Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.LineHeight(1.45))
						})
						return
					}
					for _, it := range active {
						it := it
						ui.Column().Key("idea-"+it.ID).Style(
							style.Padding(12), style.Radius(15), style.Gap(6),
							style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(seed.Primary.Alpha(0.28)),
						).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Icon(lucide.Lightbulb()).Style(style.FontSize(13), style.TextColor(seed.Primary), style.NoShrink(true))
								ui.Text(it.Title).Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
								if it.ProjectID != "" {
									statusPill("#"+it.ProjectID, seed.Container, seed.Primary)
								}
							})
							if it.Rationale != "" {
								ui.Text(it.Rationale).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.LineHeight(1.42))
							}
							if it.Source != "" {
								ui.Text(s.tr("依据：", "Source: ")+it.Source).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true))
							}
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Box().Key("idea-run-"+it.ID).Style(
									style.Padding(4, 9), style.Radius(999), style.Background(seed.Primary),
									style.Cursor(style.CursorPointer), style.NoShrink(true),
								).Role(ui.RoleButton).Label(s.tr("执行", "Execute")).Children(func() {
									ui.Text(s.tr("执行 / 生成草稿", "Run")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.SingleLine(true))
								}).OnClick(func() {
									_, _ = s.data.Ideas.SetStatus(it.ID, apps.IdeaActed)
									if it.ProjectID != "" {
										_ = s.MountProject(s.sess.activeID, it.ProjectID)
									}
									prompt := strings.TrimSpace(it.SuggestedPrompt)
									if prompt == "" {
										prompt = strings.TrimSpace(it.Title)
									}
									if s.IsConsoleVisible() {
										s.consoleSwitchView(cViewChat)
									} else {
										s.showPanel("ideas")
									}
									s.send(prompt, "")
									s.invalidate()
								})
								mini("idea-auto-"+it.ID, s.tr("转为自动任务", "To Automation")).OnClick(func() {
									prompt := strings.TrimSpace(it.SuggestedPrompt)
									if prompt == "" {
										prompt = strings.TrimSpace(it.Title)
									}
									ns := apps.NewSchedule{
										Title:        it.Title,
										Kind:         apps.ScheduleInterval,
										Action:       apps.ActionPrompt,
										Category:     "watch",
										Condition:    it.Rationale,
										Interval:     time.Hour,
										Prompt:       prompt,
										DeliveryMode: "inbox",
									}
									if it.ProjectID != "" {
										ns.MountedProjects = []string{it.ProjectID}
									}
									if _, err := s.data.Schedules.Add(ns); err == nil {
										_, _ = s.data.Ideas.SetStatus(it.ID, apps.IdeaConverted)
										s.toast(s.tr("已转为后台自动任务：", "Converted to automation: ") + it.Title)
										s.invalidate()
									}
								})
								ui.Box().Style(style.Grow(1))
								mini("idea-dis-"+it.ID, s.tr("忽略", "Dismiss")).OnClick(func() {
									_, _ = s.data.Ideas.SetStatus(it.ID, apps.IdeaDismissed)
									s.toast(s.tr("已忽略（7 天内不再重复建议同类主题）", "Dismissed (suppressed 7d)"))
									s.invalidate()
								})
							})
						})
					}
				})
			})
		})
	})
}

// ---------- 3-Tier Rules Center & CTX-05 Context Receipts Card (`builtin:rules`) ----------

func (f *fragment) rulesCardView() {
	s := f.s
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	seed := theme.Seed(theme.SeedSlate)
	iris := theme.Seed(theme.SeedIris)

	ui.Column().Key("rules-root").Style(style.Grow(1), style.MinHeight(0), style.Gap(10)).Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			tab := f.filter
			if tab < 0 || tab > 1 {
				tab = 0
			}
			segSeed("rules-tabs", iris, tab, func(next int) {
				f.filter = next
				s.invalidate()
			},
				s.tr("三层规则治理", "3-Tier Rules"),
				s.tr("参考依据底单 (CTX-05)", "Evidence Receipts"),
			)
			// Keep the L2 add-rule form pinned above the scroll container so typing
			// never jumps scroll position or hides the Save button.
			if tab == 0 && f.fields["add_opt_rule"] == "1" {
				tDraft := f.fields["opt_title"]
				bDraft := f.fields["opt_body"]
				tSig := s.strSig(f.inst+":opt-title", &tDraft)
				bSig := s.strSig(f.inst+":opt-body", &bDraft)
				saveOpt := func() {
					t := strings.TrimSpace(tSig.Peek())
					b := strings.TrimSpace(bSig.Peek())
					if t == "" || b == "" {
						return
					}
					if _, err := s.mem.SetOptionalRule("", t, b, true); err != nil {
						s.toast(err.Error())
						return
					}
					f.fields["opt_title"] = ""
					f.fields["opt_body"] = ""
					tSig.Set("")
					bSig.Set("")
					f.fields["add_opt_rule"] = ""
					s.toast(s.tr("已启用 L2 规则：", "Added L2 rule: ") + t)
					s.invalidate()
				}
				ui.Column().Key("opt-add-form").Style(
					style.Padding(10), style.Radius(13), style.Gap(6),
					style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(iris.Primary.Alpha(0.35)),
				).Children(func() {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("新增 L2 可选规则", "New L2 Optional Rule")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(iris.Primary), style.Grow(1))
						mini("opt-form-cancel", s.tr("取消", "Cancel")).OnClick(func() {
							f.fields["add_opt_rule"] = ""
							s.invalidate()
						})
					})
					s.bindInput(f.inst+":opt-title", &tDraft, func(v string) { f.fields["opt_title"] = v }).
						Placeholder(s.tr("规则名称，如 跨境并购审查标准…", "Rulebook title…")).Key("opt-in-t").Label(s.tr("规则名称", "Title")).Style(fieldStyle())
					s.bindInput(f.inst+":opt-body", &bDraft, func(v string) { f.fields["opt_body"] = v }).
						Placeholder(s.tr("输入规则正文（不可覆盖 L1 强制红线）…", "Rule content…")).OnSubmit(saveOpt).Key("opt-in-b").Label(s.tr("规则正文", "Body")).Style(fieldStyle())
					btnEl(s.tr("保存并启用", "Save & Enable"), btnPrimary, true).Key("opt-in-save").OnClick(saveOpt)
				})
			}
		})

		ui.ScrollView().Key("rules-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				if f.filter == 1 {
					f.contextReceiptsTab()
					return
				}
				f.threeTierRulesTab(seed, iris)
			})
		})
	})
}

func (f *fragment) threeTierRulesTab(seed, iris theme.SeedPalette) {
	s := f.s
	if s.mem == nil {
		emptyState(s.tr("工作区未初始化。", "Workspace unavailable."))
		return
	}
	snap := s.mem.ListRules()

	ui.Column().Key("rules-3tier").Style(style.Gap(10), style.Padding(0, 0, 12, 0)).Children(func() {
		// Priority banner
		ui.Box().Style(style.Padding(8, 10), style.Radius(12), style.Background(iris.Container.Alpha(0.6))).Children(func() {
			ui.Text(s.tr("生效优先级：L1 全局强制（锁定） > L2 全局可选（按条线开关） > L3 个人规则（USER.md） > 项目规则（AGENTS.md）", "Priority: L1 Mandatory (Locked) > L2 Optional (Toggleable) > L3 Personal (USER.md) > Project (AGENTS.md)")).
				Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(iris.OnContainer), style.LineHeight(1.38))
		})

		// Tier 1: Mandatory (Locked)
		lab(s.tr("L1 · 全局强制规则（锁定不可关闭）", "L1 · GLOBAL MANDATORY (LOCKED)"))
		ui.Column().Style(
			style.Padding(11), style.Radius(14), style.Gap(5),
			style.Background(theme.Paper2), style.BorderWidth(1.2), style.BorderColor(seed.Primary.Alpha(0.45)),
		).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Icon(lucide.Lock()).Style(style.FontSize(12), style.TextColor(seed.Primary))
				ui.Text(snap.Mandatory.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
				statusPill("LOCKED", seed.Container, seed.Primary)
			})
			ui.Text(snap.Mandatory.Content).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.LineHeight(1.42))
		})

		// Tier 2: Optional Toggleable Rules
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			lab(s.tr("L2 · 全局可选规则（按条线开关）", "L2 · OPTIONAL DOMAIN RULES")).Style(style.Grow(1))
			adding := f.fields["add_opt_rule"] == "1"
			lbl := s.tr("+ 新增规则", "+ Add Rule")
			if adding {
				lbl = s.tr("取消", "Cancel")
			}
			mini("opt-rule-add-btn", lbl).OnClick(func() {
				if adding {
					f.fields["add_opt_rule"] = ""
				} else {
					f.fields["add_opt_rule"] = "1"
				}
				s.invalidate()
			})
		})

		if len(snap.Optional) == 0 {
			ui.Box().Style(style.Padding(10), style.Radius(12), style.Background(theme.Paper2.Alpha(0.7))).Children(func() {
				ui.Text(s.tr("暂无可选业务规则 · 点击「+ 新增规则」或在对话中让 Agent 整理并添加", "No optional domain rulebooks yet.")).
					Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
		} else {
			for _, opt := range snap.Optional {
				opt := opt
				ui.Column().Key("opt-"+opt.Slug).Style(
					style.Padding(10), style.Radius(13), style.Gap(5),
					style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(opt.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						bg, fg, lbl := theme.Elevated, theme.Ink3, s.tr("已关闭", "OFF")
						if opt.Enabled {
							bg, fg, lbl = iris.Primary, iris.OnPrimary, s.tr("已启用", "ON")
						}
						ui.Box().Key("opt-tog-"+opt.Slug).Style(
							style.Padding(3, 9), style.Radius(999), style.Background(bg),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							_, _ = s.mem.ToggleOptionalRule(opt.Slug, !opt.Enabled)
							s.sess.scopeSent = false // refresh session context next turn
							s.invalidate()
						})
					})
					ui.Text(oneLine(opt.Content, 160)).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.LineHeight(1.38))
				})
			}
		}

		// Tier 3: Personal & Active Mounted Project Rules
		lab(s.tr("L3 · 个人规则（USER.md）与当前项目规则", "L3 · PERSONAL & PROJECT RULES"))
		ui.Column().Style(style.Padding(10), style.Radius(13), style.Gap(5), style.Background(theme.Paper2)).Children(func() {
			ui.Text(s.tr("个人规则（USER.md，私有且服从 L1 红线）", "Personal (USER.md)")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
			body := snap.Personal.Content
			if body == "" {
				body = s.tr("（尚未配置个人偏好）", "(Empty)")
			}
			ui.Text(oneLine(body, 200)).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.LineHeight(1.4))
			if mounts := s.SessionMountedProjects(s.sess.activeID); len(mounts) > 0 {
				for _, pid := range mounts {
					if pr := s.mem.ReadProjectRules(pid); pr != "" {
						ui.Text(fmt.Sprintf("#%s AGENTS.md: %s", pid, oneLine(pr, 120))).Style(style.FontSize(10.5), style.TextColor(iris.Primary))
					}
				}
			}
		})
	})
}

func (f *fragment) contextReceiptsTab() {
	s := f.s
	if s.mem == nil {
		emptyState(s.tr("工作区未初始化。", "Workspace unavailable."))
		return
	}
	recs := s.mem.RecentContextReceipts(20)
	ui.Column().Key("ctx-receipts").Style(style.Gap(8), style.Padding(0, 0, 12, 0)).Children(func() {
		if len(recs) == 0 {
			emptyState(s.tr("暂无参考依据底单 · 发送一轮对话后将自动记录每轮引用的规则、挂载项目与召回来源。", "No CTX-05 receipts yet — send a chat turn to record assembly provenance."))
			return
		}
		for i, r := range recs {
			ui.Column().Key(fmt.Sprintf("cr-%d", i)).Style(
				style.Padding(10), style.Radius(13), style.Gap(4),
				style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(r.Timestamp.Format("01-02 15:04:05")).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3))
					statusPill(r.SessionKind+"/"+r.SessionID, theme.Elevated, theme.Ink2)
					ui.Box().Style(style.Grow(1))
				})
				if r.PromptPreview != "" {
					ui.Text("“"+r.PromptPreview+"”").Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink))
				}
				if len(r.ActiveRules) > 0 {
					ui.Text(s.tr("生效规则：", "Rules: ")+strings.Join(r.ActiveRules, ", ")).Style(style.FontSize(10), style.TextColor(theme.Ink2))
				}
				if len(r.MountedProjects) > 0 {
					ui.Text(s.tr("挂载项目：", "Mounted: ")+strings.Join(r.MountedProjects, ", ")).Style(style.FontSize(10), style.TextColor(theme.Ink2))
				}
				if r.PassiveProjectHit != "" {
					ui.Text(s.tr("被动命中项目：", "Passive hit: ")+r.PassiveProjectHit).Style(style.FontSize(10), style.TextColor(theme.Seed(theme.SeedIris).Primary))
				}
				if len(r.AmbiguityCandidates) > 0 {
					ui.Text(s.tr("歧义拦截候选：", "Ambiguity guard: ")+strings.Join(r.AmbiguityCandidates, ", ")).Style(style.FontSize(10), style.TextColor(theme.ErrFg))
				}
				if len(r.AutoRecallSources) > 0 {
					ui.Text(s.tr("召回线索：", "Recall: ")+strings.Join(r.AutoRecallSources, " · ")).Style(style.FontSize(10), style.TextColor(theme.Ink3))
				}
				if len(r.ExcludedProjects) > 0 {
					ui.Text(s.tr("已排除未挂载/归档：", "Excluded: ")+strings.Join(r.ExcludedProjects, ", ")).Style(style.FontSize(9.5), style.TextColor(theme.Ink3))
				}
			})
		}
	})
}
