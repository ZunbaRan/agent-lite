package shell

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// managedApp describes one built-in app or system card surfaced in Apps Manager.
type managedApp struct {
	ID       string // fragment ID to open (e.g. "todo:list", "builtin:mcp")
	AppKey   string // capability App group ("todo", "note", "builtin", …)
	Name     string
	Desc     string
	Category string // "personal" | "system"
	Tone     string // theme tone name
}

var managedAppCatalog = []managedApp{
	{ID: "today:brief", AppKey: "today", Name: "Today", Desc: "Daily brief, overdue items, and evening review", Category: "personal", Tone: "teal"},
	{ID: "todo:list", AppKey: "todo", Name: "Todos", Desc: "Personal task list with due dates and quick add", Category: "personal", Tone: "tomato"},
	{ID: "note:list", AppKey: "note", Name: "Notes", Desc: "Quick notes with instant search and editing", Category: "personal", Tone: "sun"},
	{ID: "reminder:list", AppKey: "reminder", Name: "Reminders", Desc: "Scheduled alerts with snooze and notifications", Category: "personal", Tone: "blue"},
	{ID: "timer:list", AppKey: "timer", Name: "Timers & Focus", Desc: "Countdown timers and 25-min focus sessions", Category: "personal", Tone: "lime"},
	{ID: "clip:history", AppKey: "clip", Name: "Clipboard", Desc: "Local clipboard history (private, never sent to model)", Category: "personal", Tone: "mint"},
	{ID: "snippet:list", AppKey: "snippet", Name: "Snippets", Desc: "Reusable text templates with {placeholders}", Category: "personal", Tone: "pink"},
	{ID: "builtin:mcp", AppKey: "builtin", Name: "MCP Servers", Desc: "Manage in-process and external MCP tool servers", Category: "system", Tone: "blue"},
	{ID: "builtin:skills", AppKey: "builtin", Name: "Skills", Desc: "View, create, and toggle agent instruction skills", Category: "system", Tone: "lilac"},
	{ID: "builtin:settings", AppKey: "builtin", Name: "Settings", Desc: "Model, theme skins, shortcuts, and privacy", Category: "system", Tone: "lilac"},
	{ID: "builtin:trace", AppKey: "builtin", Name: "Agent Trace", Desc: "Live timeline of thoughts, hooks, and tool calls", Category: "system", Tone: "lilac"},
}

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
		fine(c, fmt.Sprintf("%d skills · injected into SYSTEM.md", len(skills))).Grow(1)
		if mini(c, "new", "+ New") {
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
				ui.Column(c.Key(sk.ID)).Gap(6).Padding(11).Radius(15).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, sk.Name).Font(theme.Display).FontSize(14).FontWeight(800).Grow(1).SingleLine()
						if sk.Builtin {
							statusPill(c, "Built-in", theme.OkBg, theme.OkFg)
						} else {
							statusPill(c, "User", theme.RunBg, theme.RunFg)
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
					ui.Text(c, sk.Description).FontSize(12).TextColor(theme.Ink2)
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, sk.ID).Font(mono).FontSize(10.5).TextColor(theme.Ink3).Grow(1).SingleLine()
						btnLbl := "Edit"
						if sk.Builtin {
							btnLbl = "View"
						}
						if mini(c, "ed-"+sk.ID, btnLbl) {
							f.editing, f.editT, f.editX, f.err = sk.ID, sk.Name, sk.Content, ""
						}
					})
				})
			}
			fine(c, "User skills live in pi-agent/skills/<id>/SKILL.md and reload on save.").Padding(4, 2)
		})
	})
}

// ---------- 3. Apps Manager (builtin:apps) ----------

func (f *fragment) appsManagerView(c *ui.Context) {
	s := f.s
	st := s.settings.get()

	tabs(c, "apptabs", &f.filter, "All", "Personal", "System")

	ui.Scroll(c.Key("list")).Grow(1).Children(func() {
		ui.Column(c).Gap(8).Children(func() {
			for _, app := range managedAppCatalog {
				app := app
				if f.filter == 1 && app.Category != "personal" {
					continue
				}
				if f.filter == 2 && app.Category != "system" {
					continue
				}
				isOpen := s.frags.byID(app.ID) != nil
				disabled := slices.Contains(st.DisabledApps, app.ID)
				expanded := f.selected == app.ID
				tone := theme.ToneByName(app.Tone)

				// Count capabilities associated with this app.
				var capLabels []string
				for _, cp := range s.reg.All() {
					if cp.ID == app.ID || (app.AppKey != "builtin" && cp.App == app.AppKey) {
						capLabels = append(capLabels, cp.Label)
					}
				}

				ui.Column(c.Key(app.ID)).Gap(6).Padding(11).Radius(15).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Box(c).Size(10, 10).Radius(5).Background(tone.Fill)
						ui.Text(c, app.Name).Font(theme.Display).FontSize(14).FontWeight(800).Grow(1).SingleLine()
						if isOpen {
							statusPill(c, "Open", theme.OkBg, theme.OkFg)
						}
						if mini(c, "open-"+app.ID, map[bool]string{true: "Focus", false: "Open"}[isOpen]) {
							s.openFragment(app.ID, nil, "user")
						}
					})
					ui.Text(c, app.Desc).FontSize(12).TextColor(theme.Ink2)
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, app.ID).Font(mono).FontSize(10.5).TextColor(theme.Ink3).Grow(1).SingleLine()
						if len(capLabels) > 0 {
							lbl := fmt.Sprintf("%d abilities ▾", len(capLabels))
							if expanded {
								lbl = "Hide ▴"
							}
							if mini(c, "det-"+app.ID, lbl) {
								if expanded {
									f.selected = ""
								} else {
									f.selected = app.ID
								}
							}
						}
					})
					if expanded {
						ui.Column(c.Key("exp")).Gap(5).Padding(8, 0, 2, 0).Children(func() {
							ui.Box(c).Height(1).Background(theme.Line)
							for i, cl := range capLabels {
								ui.Row(c.Key(i)).Gap(6).AlignItems(ui.Center).Children(func() {
									ui.Box(c).Size(5, 5).Radius(2.5).Background(tone.Fill)
									ui.Text(c, cl).FontSize(11.5).TextColor(theme.Ink2)
								})
							}
							if app.Category == "personal" {
								enabled := !disabled
								ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(4, 0, 0, 0).Children(func() {
									fine(c, "Show in suggestions").Grow(1)
									if sw(c, "app-"+app.ID, "Enable "+app.Name, &enabled) {
										s.settings.update(func(x *Settings) {
											x.DisabledApps = slices.DeleteFunc(x.DisabledApps, func(v string) bool { return v == app.ID })
											if !enabled {
												x.DisabledApps = append(x.DisabledApps, app.ID)
											}
										})
									}
								})
							}
						})
					}
				})
			}
		})
	})
}
