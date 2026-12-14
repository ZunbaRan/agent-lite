package shell

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// connectorsCardView renders the dedicated `builtin:connectors` desktop card.
// Connectors are independent external data/service pipelines (NOT Apps, NOT Artifacts),
// compatible with standard Claude Code / OpenAI Codex / Antigravity Plugin+MCP packages
// and surfaced with Muse-style Just-in-Time 1-Click Read-only ergonomics.
func (f *fragment) connectorsCardView() {
	s := f.s
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	seed := theme.Seed(theme.SeedTeal)
	iris := theme.Seed(theme.SeedIris)

	ui.Column().Key("conn-root").Style(style.Grow(1), style.MinHeight(0), style.Gap(10)).Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()

			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("独立外部管道 · CONNECTORS", "CONNECTORS · PLUGIN/MCP")).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(seed.Primary))
					ui.Text(s.tr("兼容 Claude Code / Codex / MCP 标准包 · 默认仅只读", "Compatible with standard Plugin+MCP packages · Read-only default")).
						Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				importing := f.fields["import_plugin"] == "1"
				btnLbl := s.tr("+ 导入 Plugin", "+ Import Plugin")
				if importing {
					btnLbl = s.tr("取消", "Cancel")
				}
				ui.Box().Key("conn-import-toggle").Style(
					style.Padding(4, 9), style.Radius(999), style.Background(seed.Primary),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(btnLbl).Children(func() {
					ui.Text(btnLbl).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.SingleLine(true))
				}).OnClick(func() {
					if importing {
						f.fields["import_plugin"] = ""
					} else {
						f.fields["import_plugin"] = "1"
					}
					s.invalidate()
				})
			})

			if f.fields["import_plugin"] == "1" {
				dirDraft := f.fields["plugin_dir"]
				dirSig := s.strSig(f.inst+":conn-plugdir", &dirDraft)
				doImport := func() {
					p := strings.TrimSpace(dirSig.Peek())
					if p == "" || s.connStore == nil {
						return
					}
					imp, err := s.connStore.ImportPluginDir(p, true)
					if err != nil {
						s.toast(err.Error())
						return
					}
					f.fields["plugin_dir"] = ""
					dirSig.Set("")
					f.fields["import_plugin"] = ""
					s.sess.scopeSent = false
					s.toast(fmt.Sprintf(s.tr("已导入并连接 Plugin：%s（仅只读）", "Imported & connected plugin: %s (read-only)"), imp.Name))
					s.invalidate()
				}
				ui.Column().Style(style.Padding(10), style.Radius(13), style.Gap(6), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					ui.Text(s.tr("输入本地标准 Plugin 目录（含 plugin.json / .claude-plugin/plugin.json + mcp.json + skills/）", "Local Plugin directory (plugin.json + mcp.json + skills/)")).
						Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						s.bindInput(f.inst+":conn-plugdir", &dirDraft, func(v string) { f.fields["plugin_dir"] = v }).
							Placeholder("/path/to/my-plugin").OnSubmit(doImport).Key("conn-in-dir").Label("Plugin directory").Style(fieldStyle(), style.Grow(1))
						btnEl(s.tr("导入连接", "Import"), btnPrimary, true).Key("conn-in-go").OnClick(doImport)
					})
				})
			}
		})

		ui.ScrollView().Key("conn-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				if s.connStore == nil {
					emptyState(s.tr("连接器模块未初始化。", "Connector store unavailable."))
					return
				}
				all := s.connStore.List()
				var active, avail []sysmgr.Connector
				for _, c := range all {
					if c.Status == sysmgr.ConnDisconnected {
						avail = append(avail, c)
					} else {
						active = append(active, c)
					}
				}

				ui.Column().Style(style.Gap(10), style.Padding(0, 0, 12, 0)).Children(func() {
					if len(active) > 0 {
						lab(fmt.Sprintf(s.tr("已接入连接器 · %d", "ACTIVE CONNECTORS · %d"), len(active)))
						for _, c := range active {
							f.connectorRow(c, seed, iris)
						}
					}

					lab(fmt.Sprintf(s.tr("按需连接目录 · %d（首日零配置，用到再连）", "AVAILABLE CATALOG · %d (JUST-IN-TIME)"), len(avail)))
					for _, c := range avail {
						f.connectorRow(c, seed, iris)
					}
				})
			})
		})
	})
}

func (f *fragment) connectorRow(c sysmgr.Connector, seed, iris theme.SeedPalette) {
	s := f.s
	connected := c.Status == sysmgr.ConnConnected
	paused := c.Status == sysmgr.ConnPaused

	bg := theme.Paper2
	border := theme.Line
	if connected {
		bg = seed.Container.Alpha(0.42)
		border = seed.Primary.Alpha(0.35)
	}

	ui.Column().Key("conn-"+c.ID).Style(
		style.Padding(10, 12), style.Radius(14), style.Gap(6),
		style.Background(bg), style.BorderWidth(1), style.BorderColor(border),
	).Children(func() {
		ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
			iconCol := theme.Ink3
			if connected {
				iconCol = seed.Primary
			}
			ui.Icon(lucide.Cable()).Style(style.FontSize(14), style.TextColor(iconCol), style.NoShrink(true))
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
				ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
					ui.Text(c.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					if c.Source == "plugin" {
						statusPill("Plugin", iris.Container, iris.Primary)
					}
				})
				ui.Text(c.Description).Style(style.FontSize(10.5), style.TextColor(theme.Ink2), style.LineHeight(1.35))
			})
		})

		// Bundle & audit metadata line
		var meta []string
		meta = append(meta, c.AuthKind)
		if len(c.MCPServers) > 0 {
			meta = append(meta, fmt.Sprintf("MCP %d", len(c.MCPServers)))
		}
		if len(c.SkillIDs) > 0 {
			meta = append(meta, fmt.Sprintf("Skills %d", len(c.SkillIDs)))
		}
		if c.HooksCount > 0 {
			meta = append(meta, fmt.Sprintf("Hooks %d", c.HooksCount))
		}
		if c.LastAccessAt != nil {
			meta = append(meta, fmt.Sprintf(s.tr("最近访问 %s (%d次)", "last %s (%dx)"), c.LastAccessAt.Format("01-02 15:04"), c.AccessCount))
		}
		ui.Text(strings.Join(meta, " · ")).Style(style.Font(mono), style.FontSize(9.5), style.TextColor(theme.Ink3), style.SingleLine(true))

		// Action row
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			if connected || paused {
				permLbl := s.tr("仅只读", "Read-only")
				permBg, permFg := theme.Elevated, seed.Primary
				if c.Permission == sysmgr.PermReadWrite {
					permLbl = s.tr("可读写（写前确认）", "Read-write")
					permBg, permFg = theme.WaitBg, theme.WaitFg
				}
				ui.Box().Key("conn-perm-"+c.ID).Style(
					style.Padding(3, 8), style.Radius(999), style.Background(permBg),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(permLbl).Children(func() {
					ui.Text(permLbl).Style(style.FontSize(9.5), style.FontWeight(600), style.TextColor(permFg), style.SingleLine(true))
				}).OnClick(func() {
					next := sysmgr.PermReadWrite
					if c.Permission == sysmgr.PermReadWrite {
						next = sysmgr.PermReadOnly
					}
					if _, err := s.connStore.SetPermission(c.ID, next); err == nil {
						s.sess.scopeSent = false
						s.toast(fmt.Sprintf("%s -> %s", c.Name, next))
						s.invalidate()
					}
				})
				ui.Box().Style(style.Grow(1))
				if paused {
					mini("conn-res-"+c.ID, s.tr("恢复", "Resume")).OnClick(func() {
						_, _ = s.connStore.Resume(c.ID)
						s.sess.scopeSent = false
						s.invalidate()
					})
				} else {
					mini("conn-pause-"+c.ID, s.tr("暂停", "Pause")).OnClick(func() {
						_, _ = s.connStore.Pause(c.ID)
						s.sess.scopeSent = false
						s.invalidate()
					})
				}
				mini("conn-disc-"+c.ID, s.tr("断开", "Disconnect")).OnClick(func() {
					_, _ = s.connStore.Disconnect(c.ID)
					s.sess.scopeSent = false
					s.toast(s.tr("已断开并清除凭证：", "Disconnected: ") + c.Name)
					s.invalidate()
				})
			} else {
				ui.Box().Style(style.Grow(1))
				ui.Box().Key("conn-go-"+c.ID).Style(
					style.Padding(4, 10), style.Radius(999), style.Background(seed.Primary),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("1-Click 连接（只读）", "Connect (Read-only)")).Children(func() {
					ui.Text(s.tr("1-Click 连接（只读）", "Connect (Read-only)")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.SingleLine(true))
				}).OnClick(func() {
					if _, err := s.connStore.Connect(c.ID, nil); err != nil {
						s.toast(err.Error())
						return
					}
					s.sess.scopeSent = false
					s.toast(s.tr("已连接（默认仅只读）：", "Connected (read-only): ") + c.Name)
					s.invalidate()
				})
			}
		})
	})
}
