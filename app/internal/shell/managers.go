package shell

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/mcpserver"
	"agentlite/internal/plugin"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

func (s *Shell) reloadAgentAsync(msg string) {
	if msg != "" {
		s.toast(msg)
	}
	if s.backend != nil && !s.needsSetup() {
		go func() { _ = s.backend.Restart() }()
	}
}

// ---------- 1. MCP Servers Manager (builtin:mcp) ----------

func (f *fragment) mcpManagerView() {
	s := f.s
	servers, err := s.mcpStore.List()
	if err != nil {
		f.err = err.Error()
	}
	toolCount := len(mcpserver.Tools())

	ui.Row().Key("top").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		fine(fmt.Sprintf("%d servers · %d built-in tools", len(servers), toolCount)).Style(style.Grow(1))
		mini("reload", "Reload").OnClick(func() {
			s.reloadAgentAsync("Reloading MCP servers…")
		})
		addLbl := "+ Add"
		if f.editing == "new" {
			addLbl = "Cancel"
		}
		mini("add", addLbl).OnClick(func() {
			if f.editing == "new" {
				f.editing, f.err = "", ""
			} else {
				f.editing, f.mcpExposure, f.err = "new", 1, ""
				s.setStr(f.inst+":name", &f.editT, "")
				s.setStr(f.inst+":target", &f.mcpTarget, "")
			}
			s.invalidate()
		})
	})

	if f.err != "" {
		ui.Text(f.err).Key("err").Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
	}

	if f.editing == "new" {
		nameSig := s.strSig(f.inst+":name", &f.editT)
		targetSig := s.strSig(f.inst+":target", &f.mcpTarget)
		ui.Column().Key("addform").Style(style.Gap(7), style.Padding(10), style.Radius(14), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
			lab("Add external MCP server")
			f.input("name", &f.editT, "Name, e.g. github or linear", "Server name")
			f.input("target", &f.mcpTarget, "https://… or command, e.g. npx -y @mcp/server", "URL or command")
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				fine("Exposure").Style(style.Grow(1))
				seg("exp", f.mcpExposure, func(v int) {
					f.mcpExposure = v
					s.invalidate()
				}, "Direct", "Code", "Defer")
			})
			ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
				btnEl("Save server", btnPrimary, true).Disabled(func() bool {
					return strings.TrimSpace(nameSig.Get()) == "" || strings.TrimSpace(targetSig.Get()) == ""
				}).OnClick(func() {
					srv := buildMCPServer(nameSig.Peek(), targetSig.Peek(), f.mcpExposure)
					if err := s.mcpStore.Upsert(srv); err != nil {
						f.err = err.Error()
						s.invalidate()
					} else {
						f.editing, f.err = "", ""
						s.setStr(f.inst+":name", &f.editT, "")
						s.setStr(f.inst+":target", &f.mcpTarget, "")
						s.reloadAgentAsync("Saved MCP server " + srv.Name)
					}
				})
			})
		})
	}

	ui.ScrollView().Key("list").Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(8)).Children(func() {
			for _, srv := range servers {
				srv := srv
				enabled := srv.IsEnabled()
				ui.Column().Key(srv.Name).Style(style.Gap(7), style.Padding(11), style.Radius(15), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						dotCol := theme.Mint
						if !enabled {
							dotCol = theme.Ink3
						}
						ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(dotCol))
						ui.Text(srv.Name).Style(style.Font(theme.Display), style.FontSize(14.5), style.FontWeight(800), style.Grow(1), style.SingleLine(true))
						if srv.Builtin {
							statusPill("Built-in", theme.OkBg, theme.OkFg)
						} else {
							sw("en-"+srv.Name, "Enable "+srv.Name, enabled, func(next bool) {
								if err := s.mcpStore.SetEnabled(srv.Name, next); err != nil {
									f.err = err.Error()
									s.invalidate()
								} else {
									s.reloadAgentAsync("Updated " + srv.Name)
								}
							})
						}
					})
					ui.Text(srv.TransportSummary()).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					if srv.Description != "" {
						ui.Text(srv.Description).Style(style.FontSize(12), style.TextColor(theme.Ink2))
					}
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						if srv.Builtin {
							statusPill(fmt.Sprintf("%d tools · direct", toolCount), theme.RunBg, theme.RunFg)
							ui.Spacer()
							mini("tools", "Tools →").OnClick(func() {
								s.openFragment("builtin:tools", nil, "user")
							})
						} else {
							expIdx := max(0, slices.Index(sysmgr.Exposures, srv.EffectiveExposure()))
							seg("exp-"+srv.Name, expIdx, func(v int) {
								if err := s.mcpStore.SetExposure(srv.Name, sysmgr.Exposures[v]); err != nil {
									f.err = err.Error()
									s.invalidate()
								} else {
									s.reloadAgentAsync("Set " + srv.Name + " → " + sysmgr.Exposures[v])
								}
							}, "Direct", "Code", "Defer", "Hide")
							ui.Spacer()
							iconButton("del-"+srv.Name, "Delete "+srv.Name, "✕").OnClick(func() {
								if err := s.mcpStore.Delete(srv.Name); err != nil {
									f.err = err.Error()
									s.invalidate()
								} else {
									s.reloadAgentAsync("Removed MCP server " + srv.Name)
								}
							})
						}
					})
				})
			}
			fine("External servers are stored in pi-agent/mcp.json and connect through pi-go automatically.").Style(style.Padding(4, 2))
		})
	})
}

func buildMCPServer(name, target string, expIdx int) sysmgr.MCPServer {
	exp := "codemode"
	if expIdx >= 0 && expIdx < len(sysmgr.Exposures) {
		exp = sysmgr.Exposures[expIdx]
	}
	target = strings.TrimSpace(target)
	t := true
	srv := sysmgr.MCPServer{
		Name:     strings.TrimSpace(name),
		Exposure: exp,
		Enabled:  &t,
	}
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		srv.Type = "streamable-http"
		srv.URL = target
	} else {
		fields := strings.Fields(target)
		srv.Type = "stdio"
		if len(fields) > 0 {
			srv.Command = fields[0]
			if len(fields) > 1 {
				srv.Args = fields[1:]
			}
		}
	}
	return srv
}

// ---------- 2. Skills Manager (builtin:skills) ----------

func (f *fragment) skillsManagerView() {
	s := f.s
	skills, err := s.skStore.List()
	if err != nil {
		f.err = err.Error()
	}
	st := s.settings.get()

	// Editor / Preview subview
	if f.editing != "" {
		isNew := f.editing == "new"
		var cur *sysmgr.Skill
		for i := range skills {
			if skills[i].ID == f.editing {
				cur = &skills[i]
				break
			}
		}
		readOnly := cur != nil && cur.Builtin

		ui.Row().Key("edtop").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			mini("back", "← Back").OnClick(func() {
				f.editing, f.err = "", ""
				s.invalidate()
			})
			title := "New skill"
			if cur != nil {
				title = cur.Name
			}
			ui.Text(title).Style(style.Font(theme.Display), style.FontSize(14), style.FontWeight(800), style.Grow(1), style.SingleLine(true))
			if cur != nil && !cur.Builtin {
				iconButton("delsk", "Delete skill", "✕").OnClick(func() {
					if err := s.skStore.Delete(cur.ID); err != nil {
						f.err = err.Error()
						s.invalidate()
					} else {
						f.editing, f.err = "", ""
						s.reloadAgentAsync("Deleted skill " + cur.Name)
					}
				})
			}
		})
		if f.err != "" {
			ui.Text(f.err).Key("err").Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
		}
		if readOnly {
			ui.ScrollView().Key("ro").Style(style.Grow(1)).Children(func() {
				ui.Column().Style(style.Gap(8), style.Padding(10), style.Radius(13), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					statusPill("Built-in · always active", theme.OkBg, theme.OkFg).Style(style.AlignSelf(style.Start))
					ui.Text(cur.Content).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.5)).Selectable()
				})
			})
			return
		}
		idSig := s.strSig(f.inst+":skid", &f.editT)
		bodySig := s.strSig(f.inst+":skbody", &f.editX)
		if isNew {
			f.input("skid", &f.editT, "Skill name, e.g. weekly-report", "Skill name")
		}
		ui.Column().Key("body").Style(style.Grow(1), style.Gap(6)).Children(func() {
			field(s.bindArea(f.inst+":skbody", &f.editX, nil).Placeholder("Write instructions in Markdown (SKILL.md)…").Key("skbody").Label("Skill instructions")).Style(style.Grow(1))
			ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
				btnEl("Save skill", btnPrimary, true).Disabled(func() bool {
					id := f.editing
					if isNew {
						id = idSig.Get()
					}
					return strings.TrimSpace(id) == "" || strings.TrimSpace(bodySig.Get()) == ""
				}).OnClick(func() {
					id := f.editing
					if isNew {
						id = idSig.Peek()
					}
					saved, err := s.skStore.Save(id, bodySig.Peek())
					if err != nil {
						f.err = err.Error()
						s.invalidate()
					} else {
						f.editing, f.err = "", ""
						s.setStr(f.inst+":skid", &f.editT, "")
						s.setStr(f.inst+":skbody", &f.editX, "")
						s.reloadAgentAsync("Saved skill " + saved.Name)
					}
				})
			})
		})
		return
	}

	// List view
	ui.Row().Key("top").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		fine(fmt.Sprintf(s.tr("%d 项技能 · 按需渐进加载", "%d skills · progressive via skill_read"), len(skills))).Style(style.Grow(1))
		mini("new", s.tr("+ 新建", "+ New")).OnClick(func() {
			f.editing, f.err = "new", ""
			s.setStr(f.inst+":skid", &f.editT, "")
			s.setStr(f.inst+":skbody", &f.editX, "# My Skill\n\n- ")
			s.invalidate()
		})
	})
	if f.err != "" {
		ui.Text(f.err).Key("err").Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
	}

	ui.ScrollView().Key("list").Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(8)).Children(func() {
			for _, sk := range skills {
				sk := sk
				enabled := !slices.Contains(st.DisabledSkills, sk.ID)
				skName, skDesc := s.skillDisplay(sk.ID, sk.Name, sk.Description)
				ui.Column().Key(sk.ID).Style(style.Gap(6), style.Padding(11), style.Radius(15), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(skName).Style(style.Font(theme.Display), style.FontSize(14), style.FontWeight(800), style.Grow(1), style.SingleLine(true))
						if sk.Builtin {
							statusPill(s.tr("内置", "Built-in"), theme.OkBg, theme.OkFg)
						} else {
							statusPill(s.tr("自定义", "User"), theme.RunBg, theme.RunFg)
							sw("sk-"+sk.ID, "Enable "+sk.Name, enabled, func(next bool) {
								s.settings.update(func(x *Settings) {
									x.DisabledSkills = slices.DeleteFunc(x.DisabledSkills, func(v string) bool { return v == sk.ID })
									if !next {
										x.DisabledSkills = append(x.DisabledSkills, sk.ID)
									}
								})
								s.reloadAgentAsync("Updated skill " + sk.Name)
							})
						}
					})
					ui.Text(skDesc).Style(style.FontSize(12), style.TextColor(theme.Ink2))
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						if s.settings.get().DeveloperMode {
							ui.Text(sk.ID).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true))
						} else {
							ui.Spacer()
						}
						btnLbl := s.tr("编辑", "Edit")
						if sk.Builtin {
							btnLbl = s.tr("查看", "View")
						}
						mini("ed-"+sk.ID, btnLbl).OnClick(func() {
							f.editing, f.err = sk.ID, ""
							s.setStr(f.inst+":skid", &f.editT, sk.Name)
							s.setStr(f.inst+":skbody", &f.editX, sk.Content)
							s.invalidate()
						})
					})
				})
			}
			if s.settings.get().DeveloperMode {
				fine("User skills live in pi-agent/skills/<id>/SKILL.md and reload on save.").Style(style.Padding(4, 2))
			}
		})
	})
}

// ---------- 3. Apps & Plugins Manager (builtin:apps) ----------

func (f *fragment) appsManagerView() {
	s := f.s
	st := s.settings.get()
	all := s.plugins.All()

	ui.Row().Key("atop").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		fine(s.tr(fmt.Sprintf("%d 个桌面应用", len(all)), fmt.Sprintf("%d desktop apps", len(all)))).Style(style.Grow(1))
		mini("rescan", s.tr("刷新", "Refresh")).OnClick(func() {
			s.plugins.Reload()
			s.reloadAgentAsync(s.tr("已重新扫描应用", "Rescanned apps"))
		})
	})
	tealSeed := theme.Seed(theme.SeedTeal)
	tabsSeed("apptabs", tealSeed, f.filter, func(idx int) {
		f.filter = idx
		s.invalidate()
	}, s.tr("全部", "All"), s.tr("个人", "Personal"), s.tr("系统", "System"), s.tr("自定义", "Custom"))
	qSig := s.strSig(f.inst+":appq", &f.query)
	f.input("appq", &f.query, s.tr("搜索应用（支持中英文）", "Search apps"), s.tr("搜索应用", "Search apps"))

	ui.ScrollView().Key("list").Style(style.Grow(1)).Children(func() {
		ui.Dynamic(func() {
			q := qSig.Get()
			if q == "" && f.query != "" {
				q = f.query
			}
			ui.Column().Style(style.Gap(8)).Children(func() {
				shown := 0
				for _, p := range all {
					p := p
					m := p.Manifest
					if f.filter == 1 && m.Category != plugin.CategoryPersonal {
						continue
					}
					if f.filter == 2 && m.Category != plugin.CategorySystem {
						continue
					}
					if f.filter == 3 && m.Category != plugin.CategoryCustom {
						continue
					}
					appName, appDesc := s.appDisplay(p)
					if strings.TrimSpace(q) != "" {
						hay := m.ID + " " + m.Name + " " + m.Description + " " + appName + " " + appDesc + " " + appMatchAliases(m.PrimaryView, m.Name)
						if !apps.Matches(hay, q) {
							continue
						}
					}
					shown++
					viewID := m.PrimaryView
					isOpen := s.frags.byID(viewID) != nil
					disabled := slices.Contains(st.DisabledApps, viewID)
					expanded := f.selected == m.ID
					appSeed := theme.Seed(m.Tone)
					if m.Tone == "" {
						appSeed = theme.Seed(m.PrimaryView)
					}

					var capLabels []string
					for _, cp := range s.reg.All() {
						if cp.ID == viewID || (cp.App == m.ID && m.Category != plugin.CategorySystem) {
							capLabels = append(capLabels, cp.Label)
						}
					}

					ui.Column().Key(m.ID).Style(style.Gap(6), style.Padding(11), style.Radius(16), style.Background(theme.Paper2)).Children(func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							// V6 Option B rule: card stays locked to Teal/neutral; only the 26px App Clover shows target App Seed + Lucide icon.
							kit.CloverIcon("cl-"+m.ID, appSeed, s.appIcon(m.ID), 26)
							ui.Text(appName).Style(style.Font(theme.Display), style.FontSize(14), style.FontWeight(800), style.Grow(1), style.SingleLine(true))
							if !p.Builtin {
								kit.SeedPill(s.tr("自定义", "Custom"), tealSeed)
							}
							if isOpen {
								statusPill(s.tr("已打开", "Running"), theme.OkBg, theme.OkFg)
							}
							openLbl := s.tr("打开", "Open")
							if isOpen {
								openLbl = s.tr("切换", "Focus")
							}
							mini("open-"+m.ID, openLbl).OnClick(func() {
								s.openFragment(viewID, nil, "user")
							})
						})
						ui.Text(appDesc).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							if st.DeveloperMode {
								ui.Text(viewID).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true))
							} else {
								ui.Spacer()
							}
							if len(capLabels) > 0 {
								lbl := s.tr(fmt.Sprintf("%d 项功能 ▾", len(capLabels)), fmt.Sprintf("%d abilities ▾", len(capLabels)))
								if expanded {
									lbl = s.tr("收起 ▴", "Hide ▴")
								}
								mini("det-"+m.ID, lbl).OnClick(func() {
									if expanded {
										f.selected = ""
									} else {
										f.selected = m.ID
									}
									s.invalidate()
								})
							}
						})
						if expanded {
							ui.Column().Key("exp").Style(style.Gap(5), style.Padding(8, 0, 2, 0)).Children(func() {
								ui.Box().Style(style.Height(1), style.Background(theme.Line))
								for i, cl := range capLabels {
									ui.Row().Key(i).Style(style.Gap(6), style.Align(style.Center)).Children(func() {
										ui.Box().Style(style.Width(5), style.Height(5), style.Radius(2.5), style.Background(tealSeed.Primary))
										ui.Text(cl).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
									})
								}
								if m.Category != plugin.CategorySystem {
									enabled := !disabled
									ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Padding(4, 0, 0, 0)).Children(func() {
										fine("Show in suggestions").Style(style.Grow(1))
										sw("app-"+m.ID, "Enable "+m.Name, enabled, func(next bool) {
											s.settings.update(func(x *Settings) {
												x.DisabledApps = slices.DeleteFunc(x.DisabledApps, func(v string) bool { return v == viewID })
												if !next {
													x.DisabledApps = append(x.DisabledApps, viewID)
												}
											})
											s.invalidate()
										})
									})
								}
							})
						}
					})
				}
				if shown == 0 {
					kit.EmptyState("No plugins in this category yet. Drop a plugin folder into plugins/ and click Rescan.")
				}
			})
		})
	})
}

// externalPluginView renders a discovered external plugin card using pkg/kit
// primitives (Phase 4 plugs the declarative L2 views.json engine right here).
func (f *fragment) externalPluginView(p plugin.Plugin) {
	if f.l2PluginView(p) {
		return
	}
	m := p.Manifest
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(10)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				kit.Pill(strings.ToUpper(m.Kind), "run")
				kit.Pill(m.PrimaryView, "ok")
			})
			if m.Description != "" {
				ui.Text(m.Description).Style(style.FontSize(13), style.LineHeight(1.5))
			}
			if len(m.Collections) > 0 {
				kit.SectionLabel("Collections")
				kit.SurfaceCard().Children(func() {
					ui.Text(strings.Join(m.Collections, ", ")).Style(style.Font(mono), style.FontSize(11.5))
				})
			}
			if p.SkillMD != "" {
				kit.SectionLabel("Skill Contract (skill.md)")
				kit.SurfaceCard().Children(func() {
					ui.Text(p.SkillMD).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2))
				})
			}
		})
	})
}
