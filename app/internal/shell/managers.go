package shell

import (
	"fmt"
	"slices"
	"strings"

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

func (f *fragment) mcpManagerView(c *ui.Context) {
	s := f.s
	servers, err := s.mcpStore.List()
	if err != nil {
		f.err = err.Error()
	}
	toolCount := len(mcpserver.Tools())

	ui.Row(c.Key("top")).Gap(6).AlignItems(ui.Center).Children(func() {
		fine(c, fmt.Sprintf("%d servers · %d built-in tools", len(servers), toolCount)).Grow(1)
		if mini(c, "reload", "Reload") {
			s.reloadAgentAsync("Reloading MCP servers…")
		}
		addLbl := "+ Add"
		if f.editing == "new" {
			addLbl = "Cancel"
		}
		if mini(c, "add", addLbl) {
			if f.editing == "new" {
				f.editing, f.err = "", ""
			} else {
				f.editing, f.editT, f.mcpTarget, f.mcpExposure, f.err = "new", "", "", 1, ""
			}
		}
	})

	if f.err != "" {
		ui.Text(c.Key("err"), f.err).FontSize(11.5).FontWeight(600).TextColor(theme.TomatoD)
	}

	if f.editing == "new" {
		ui.Column(c.Key("addform")).Gap(7).Padding(10).Radius(14).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
			lab(c, "Add external MCP server")
			f.input(c, "name", &f.editT, "Name, e.g. github or linear", "Server name")
			f.input(c, "target", &f.mcpTarget, "https://… or command, e.g. npx -y @mcp/server", "URL or command")
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				fine(c, "Exposure").Grow(1)
				if v, ok := seg(c, "exp", f.mcpExposure, "Direct", "Code", "Defer"); ok {
					f.mcpExposure = v
				}
			})
			ui.Row(c).Gap(6).Justify(ui.End).Children(func() {
				if btnEl(c, "Save server", btnPrimary, true).Disabled(strings.TrimSpace(f.editT) == "" || strings.TrimSpace(f.mcpTarget) == "").Clicked() {
					srv := buildMCPServer(f.editT, f.mcpTarget, f.mcpExposure)
					if err := s.mcpStore.Upsert(srv); err != nil {
						f.err = err.Error()
					} else {
						f.editing, f.editT, f.mcpTarget, f.err = "", "", "", ""
						s.reloadAgentAsync("Saved MCP server " + srv.Name)
					}
				}
			})
		})
	}

	ui.Scroll(c.Key("list")).Grow(1).Children(func() {
		ui.Column(c).Gap(8).Children(func() {
			for _, srv := range servers {
				srv := srv
				enabled := srv.IsEnabled()
				ui.Column(c.Key(srv.Name)).Gap(7).Padding(11).Radius(15).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						dotCol := theme.Mint
						if !enabled {
							dotCol = theme.Ink3
						}
						ui.Box(c).Size(8, 8).Radius(4).Background(dotCol)
						ui.Text(c, srv.Name).Font(theme.Display).FontSize(14.5).FontWeight(800).Grow(1).SingleLine()
						if srv.Builtin {
							statusPill(c, "Built-in", theme.OkBg, theme.OkFg)
						} else {
							if sw(c, "en-"+srv.Name, "Enable "+srv.Name, &enabled) {
								if err := s.mcpStore.SetEnabled(srv.Name, enabled); err != nil {
									f.err = err.Error()
								} else {
									s.reloadAgentAsync("Updated " + srv.Name)
								}
							}
						}
					})
					ui.Text(c, srv.TransportSummary()).Font(mono).FontSize(11).TextColor(theme.Ink3).SingleLine()
					if srv.Description != "" {
						ui.Text(c, srv.Description).FontSize(12).TextColor(theme.Ink2)
					}
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						if srv.Builtin {
							statusPill(c, fmt.Sprintf("%d tools · direct", toolCount), theme.RunBg, theme.RunFg)
							ui.Spacer(c)
							if mini(c, "tools", "Tools →") {
								s.openFragment("builtin:tools", nil, "user")
							}
						} else {
							expIdx := max(0, slices.Index(sysmgr.Exposures, srv.EffectiveExposure()))
							if v, ok := seg(c, "exp-"+srv.Name, expIdx, "Direct", "Code", "Defer", "Hide"); ok {
								if err := s.mcpStore.SetExposure(srv.Name, sysmgr.Exposures[v]); err != nil {
									f.err = err.Error()
								} else {
									s.reloadAgentAsync("Set " + srv.Name + " → " + sysmgr.Exposures[v])
								}
							}
							ui.Spacer(c)
							if iconButton(c, "del-"+srv.Name, "Delete "+srv.Name, "✕") {
								if err := s.mcpStore.Delete(srv.Name); err != nil {
									f.err = err.Error()
								} else {
									s.reloadAgentAsync("Removed MCP server " + srv.Name)
								}
							}
						}
					})
				})
			}
			fine(c, "External servers are stored in pi-agent/mcp.json and connect through pi-go automatically.").Padding(4, 2)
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

func (f *fragment) skillsManagerView(c *ui.Context) {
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

		ui.Row(c.Key("edtop")).Gap(8).AlignItems(ui.Center).Children(func() {
			if mini(c, "back", "← Back") {
				f.editing, f.err = "", ""
			}
			title := "New skill"
			if cur != nil {
				title = cur.Name
			}
			ui.Text(c, title).Font(theme.Display).FontSize(14).FontWeight(800).Grow(1).SingleLine()
			if cur != nil && !cur.Builtin {
				if iconButton(c, "delsk", "Delete skill", "✕") {
					if err := s.skStore.Delete(cur.ID); err != nil {
						f.err = err.Error()
					} else {
						f.editing, f.err = "", ""
						s.reloadAgentAsync("Deleted skill " + cur.Name)
					}
				}
			}
		})
		if f.err != "" {
			ui.Text(c.Key("err"), f.err).FontSize(11.5).FontWeight(600).TextColor(theme.TomatoD)
		}
		if readOnly {
			ui.Scroll(c.Key("ro")).Grow(1).Children(func() {
				ui.Column(c).Gap(8).Padding(10).Radius(13).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
					statusPill(c, "Built-in · always active", theme.OkBg, theme.OkFg).AlignSelf(ui.Start)
					ui.Text(c, cur.Content).Font(mono).FontSize(11.5).LineHeight(1.5).Selectable()
				})
			})
			return
		}
		if isNew {
			f.input(c, "skid", &f.editT, "Skill name, e.g. weekly-report", "Skill name")
		}
		ui.Column(c.Key("body")).Grow(1).Gap(6).Children(func() {
			field(ui.TextArea(c.Key("skbody"), &f.editX).Placeholder("Write instructions in Markdown (SKILL.md)…").Label("Skill instructions")).Grow(1)
			ui.Row(c).Gap(6).Justify(ui.End).Children(func() {
				id := f.editing
				if isNew {
					id = f.editT
				}
				if btnEl(c, "Save skill", btnPrimary, true).Disabled(strings.TrimSpace(id) == "" || strings.TrimSpace(f.editX) == "").Clicked() {
					saved, err := s.skStore.Save(id, f.editX)
					if err != nil {
						f.err = err.Error()
					} else {
						f.editing, f.editT, f.editX, f.err = "", "", "", ""
						s.reloadAgentAsync("Saved skill " + saved.Name)
					}
				}
			})
		})
		return
	}

	// List view
	ui.Row(c.Key("top")).Gap(6).AlignItems(ui.Center).Children(func() {
		fine(c, fmt.Sprintf(s.tr("%d 项技能 · 按需渐进加载", "%d skills · progressive via skill_read"), len(skills))).Grow(1)
		if mini(c, "new", s.tr("+ 新建", "+ New")) {
			f.editing, f.editT, f.editX, f.err = "new", "", "# My Skill\n\n- ", ""
		}
	})
	if f.err != "" {
		ui.Text(c.Key("err"), f.err).FontSize(11.5).FontWeight(600).TextColor(theme.TomatoD)
	}

	ui.Scroll(c.Key("list")).Grow(1).Children(func() {
		ui.Column(c).Gap(8).Children(func() {
			for _, sk := range skills {
				sk := sk
				enabled := !slices.Contains(st.DisabledSkills, sk.ID)
				skName, skDesc := s.skillDisplay(sk.ID, sk.Name, sk.Description)
				ui.Column(c.Key(sk.ID)).Gap(6).Padding(11).Radius(15).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, skName).Font(theme.Display).FontSize(14).FontWeight(800).Grow(1).SingleLine()
						if sk.Builtin {
							statusPill(c, s.tr("内置", "Built-in"), theme.OkBg, theme.OkFg)
						} else {
							statusPill(c, s.tr("自定义", "User"), theme.RunBg, theme.RunFg)
							if sw(c, "sk-"+sk.ID, "Enable "+sk.Name, &enabled) {
								s.settings.update(func(x *Settings) {
									x.DisabledSkills = slices.DeleteFunc(x.DisabledSkills, func(v string) bool { return v == sk.ID })
									if !enabled {
										x.DisabledSkills = append(x.DisabledSkills, sk.ID)
									}
								})
								s.reloadAgentAsync("Updated skill " + sk.Name)
							}
						}
					})
					ui.Text(c, skDesc).FontSize(12).TextColor(theme.Ink2)
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						if s.settings.get().DeveloperMode {
							ui.Text(c, sk.ID).Font(mono).FontSize(10.5).TextColor(theme.Ink3).Grow(1).SingleLine()
						} else {
							ui.Spacer(c)
						}
						btnLbl := s.tr("编辑", "Edit")
						if sk.Builtin {
							btnLbl = s.tr("查看", "View")
						}
						if mini(c, "ed-"+sk.ID, btnLbl) {
							f.editing, f.editT, f.editX, f.err = sk.ID, sk.Name, sk.Content, ""
						}
					})
				})
			}
			if s.settings.get().DeveloperMode {
				fine(c, "User skills live in pi-agent/skills/<id>/SKILL.md and reload on save.").Padding(4, 2)
			}
		})
	})
}

// ---------- 3. Apps & Plugins Manager (builtin:apps) ----------

func (f *fragment) appsManagerView(c *ui.Context) {
	s := f.s
	st := s.settings.get()
	all := s.plugins.All()

	ui.Row(c.Key("atop")).Gap(6).AlignItems(ui.Center).Children(func() {
		fine(c, s.tr(fmt.Sprintf("%d 个桌面应用", len(all)), fmt.Sprintf("%d desktop apps", len(all)))).Grow(1)
		if mini(c, "rescan", s.tr("刷新", "Refresh")) {
			s.plugins.Reload()
			s.reloadAgentAsync(s.tr("已重新扫描应用", "Rescanned apps"))
		}
	})
	tealSeed := theme.Seed(theme.SeedTeal)
	tabsSeed(c, "apptabs", tealSeed, &f.filter, s.tr("全部", "All"), s.tr("个人", "Personal"), s.tr("系统", "System"), s.tr("自定义", "Custom"))
	f.input(c, "appq", &f.query, s.tr("搜索应用（支持中英文）", "Search apps"), s.tr("搜索应用", "Search apps"))

	ui.Scroll(c.Key("list")).Grow(1).Children(func() {
		ui.Column(c).Gap(8).Children(func() {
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
				if strings.TrimSpace(f.query) != "" {
					hay := m.ID + " " + m.Name + " " + m.Description + " " + appName + " " + appDesc + " " + appMatchAliases(m.PrimaryView, m.Name)
					if !apps.Matches(hay, f.query) {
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

				ui.Column(c.Key(m.ID)).Gap(6).Padding(11).Radius(16).Background(theme.Paper2).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						// V6 Option B rule: card stays locked to Teal/neutral; only the 26px App Clover shows target App Seed + Lucide icon.
						kit.CloverIcon(c, "cl-"+m.ID, appSeed, s.appIcon(m.ID), 26)
						ui.Text(c, appName).Font(theme.Display).FontSize(14).FontWeight(800).Grow(1).SingleLine()
						if !p.Builtin {
							kit.SeedPill(c, s.tr("自定义", "Custom"), tealSeed)
						}
						if isOpen {
							statusPill(c, s.tr("已打开", "Running"), theme.OkBg, theme.OkFg)
						}
						openLbl := s.tr("打开", "Open")
						if isOpen {
							openLbl = s.tr("切换", "Focus")
						}
						if mini(c, "open-"+m.ID, openLbl) {
							s.openFragment(viewID, nil, "user")
						}
					})
					ui.Text(c, appDesc).FontSize(12).TextColor(theme.Ink2)
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						if st.DeveloperMode {
							ui.Text(c, viewID).Font(mono).FontSize(10.5).TextColor(theme.Ink3).Grow(1).SingleLine()
						} else {
							ui.Spacer(c)
						}
						if len(capLabels) > 0 {
							lbl := s.tr(fmt.Sprintf("%d 项功能 ▾", len(capLabels)), fmt.Sprintf("%d abilities ▾", len(capLabels)))
							if expanded {
								lbl = s.tr("收起 ▴", "Hide ▴")
							}
							if mini(c, "det-"+m.ID, lbl) {
								if expanded {
									f.selected = ""
								} else {
									f.selected = m.ID
								}
							}
						}
					})
					if expanded {
						ui.Column(c.Key("exp")).Gap(5).Padding(8, 0, 2, 0).Children(func() {
							ui.Box(c).Height(1).Background(theme.Line)
							for i, cl := range capLabels {
								ui.Row(c.Key(i)).Gap(6).AlignItems(ui.Center).Children(func() {
									ui.Box(c).Size(5, 5).Radius(2.5).Background(tealSeed.Primary)
									ui.Text(c, cl).FontSize(11.5).TextColor(theme.Ink2)
								})
							}
							if m.Category != plugin.CategorySystem {
								enabled := !disabled
								ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(4, 0, 0, 0).Children(func() {
									fine(c, "Show in suggestions").Grow(1)
									if sw(c, "app-"+m.ID, "Enable "+m.Name, &enabled) {
										s.settings.update(func(x *Settings) {
											x.DisabledApps = slices.DeleteFunc(x.DisabledApps, func(v string) bool { return v == viewID })
											if !enabled {
												x.DisabledApps = append(x.DisabledApps, viewID)
											}
										})
									}
								})
							}
						})
					}
				})
			}
			if shown == 0 {
				kit.EmptyState(c, "No plugins in this category yet. Drop a plugin folder into plugins/ and click Rescan.")
			}
		})
	})
}

// externalPluginView renders a discovered external plugin card using pkg/kit
// primitives (Phase 4 plugs the declarative L2 views.json engine right here).
func (f *fragment) externalPluginView(c *ui.Context, p plugin.Plugin) {
	if f.l2PluginView(c, p) {
		return
	}
	m := p.Manifest
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(10).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				kit.Pill(c, strings.ToUpper(m.Kind), "run")
				kit.Pill(c, m.PrimaryView, "ok")
			})
			if m.Description != "" {
				ui.Text(c, m.Description).FontSize(13).LineHeight(1.5)
			}
			if len(m.Collections) > 0 {
				kit.SectionLabel(c, "Collections")
				kit.SurfaceCard(c).Children(func() {
					ui.Text(c, strings.Join(m.Collections, ", ")).Font(mono).FontSize(11.5)
				})
			}
			if p.SkillMD != "" {
				kit.SectionLabel(c, "Skill Contract (skill.md)")
				kit.SurfaceCard(c).Children(func() {
					ui.Text(c, p.SkillMD).FontSize(12).LineHeight(1.5).TextColor(theme.Ink2)
				})
			}
		})
	})
}
