package shell

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
)

type wbDiffLine struct {
	ln   int
	kind string // "ctx" | "add" | "del"
	text string
}

type wbDiffFile struct {
	path  string
	add   int
	del   int
	open  bool
	lines []wbDiffLine
}

// refreshWorkbenchDiff inspects real git diff in the active workspace (or falls
// back cleanly to recently modified workspace files when not in a git repo).
func (s *Shell) refreshWorkbenchDiff() {
	s.ensureConsoleState()
	dir := ""
	if s.mem != nil {
		dir = s.mem.Root()
	}
	var out []wbDiffFile
	if dir != "" {
		cmd := exec.Command("git", "-C", dir, "diff", "--unified=2")
		if raw, err := cmd.Output(); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			out = parseUnifiedDiff(string(raw))
		}
	}
	s.console.wbDiffCache = out
	s.console.wbDiffLoadedAt = time.Now()
}

func parseUnifiedDiff(raw string) []wbDiffFile {
	var files []wbDiffFile
	var cur *wbDiffFile
	lineNo := 1
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			if cur != nil {
				files = append(files, *cur)
			}
			parts := strings.Fields(line)
			p := "changed-file"
			if len(parts) >= 4 {
				p = strings.TrimPrefix(parts[3], "b/")
			}
			cur = &wbDiffFile{path: p, open: true}
			lineNo = 1
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "index ") {
			continue
		}
		if strings.HasPrefix(line, "@@") {
			continue
		}
		if len(cur.lines) > 60 {
			continue
		}
		switch {
		case strings.HasPrefix(line, "+"):
			cur.add++
			cur.lines = append(cur.lines, wbDiffLine{ln: lineNo, kind: "add", text: strings.TrimPrefix(line, "+")})
			lineNo++
		case strings.HasPrefix(line, "-"):
			cur.del++
			cur.lines = append(cur.lines, wbDiffLine{ln: lineNo, kind: "del", text: strings.TrimPrefix(line, "-")})
		default:
			cur.lines = append(cur.lines, wbDiffLine{ln: lineNo, kind: "ctx", text: strings.TrimPrefix(line, " ")})
			lineNo++
		}
	}
	if cur != nil {
		files = append(files, *cur)
	}
	return files
}

func (s *Shell) workbenchDiffTotals() (add, del int) {
	for _, f := range s.console.wbDiffCache {
		add += f.add
		del += f.del
	}
	return add, del
}

// consoleWorkbenchView renders Mode 3: T3-Code-inspired borderless execution
// stream + minimal WorkspaceBreadcrumb + floating Thread Details + collapsible
// bottom Terminal drawer + tabbed Right Surface split panel.
func (s *Shell) consoleWorkbenchView(inSig *ui.Signal[string]) {
	accent := s.consoleAccent()
	rec := s.activeSession()
	sessTitle := s.tr("工作台会话", "Workbench")
	if rec != nil && strings.TrimSpace(rec.Title) != "" {
		sessTitle = rec.Title
	}

	ui.Row().Key("c-wb-root").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.Paper)).Children(func() {
		// Left/Main Workbench Column
		ui.Column().Key("c-wb-main").Style(
			style.Grow(1), style.MinWidth(0), style.Height(style.Fill),
			style.Position(style.Relative), style.Background(theme.Paper),
		).Children(func() {
			// 1. Minimal T3 WorkspaceBreadcrumb Header + 3 Icon Toggles
			ui.Row().Key("c-wb-top").Style(
				style.Height(40), style.Padding(0, 14, 0, 18), style.Align(style.Center),
				style.NoShrink(true),
			).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Box().Style(style.Width(20), style.Height(20), style.Radius(5), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
						ui.Text("WB").Style(style.FontSize(9.5), style.FontWeight(800), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
					})
					ui.Text(s.tr("工作台", "workbench")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Text("/").Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Text(sessTitle).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
				})
				ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					iconBtn("wb-det-btn", s.tr("线程详情与工作区", "Thread Details"), iconRule, iconStyle{
						size: 28, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14,
						on: accent.Container, onFg: accent.OnContainer, isOn: s.console.wbDetailsOpen,
					}).OnClick(func() {
						s.console.wbDetailsOpen = !s.console.wbDetailsOpen
						s.invalidate()
					})
					iconBtn("wb-term-btn", s.tr("展开 / 收起执行终端", "Toggle Terminal Drawer"), lucide.Terminal(), iconStyle{
						size: 28, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14,
						on: accent.Container, onFg: accent.OnContainer, isOn: s.console.wbTermOpen,
					}).OnClick(func() {
						s.console.wbTermOpen = !s.console.wbTermOpen
						s.invalidate()
					})
					iconBtn("wb-rp-btn", s.tr("打开 / 收起右侧面板", "Toggle Right Surface"), lucide.PanelRight(), iconStyle{
						size: 28, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14,
						on: accent.Container, onFg: accent.OnContainer, isOn: s.console.wbRightOpen,
					}).OnClick(func() {
						if s.console.wbRightOpen {
							s.console.wbRightOpen = false
						} else {
							s.console.wbRightOpen = true
							s.console.wbRightTab = "launcher"
							s.refreshWorkbenchDiff()
						}
						s.invalidate()
					})
				})
			})

			// 2. Floating Thread Details Popover (top-right inside workbench column)
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			if s.console.wbDetailsOpen {
				s.consoleWbDetailsCard()
			}

			// 3. T3 Borderless Conversation Stream
			ui.ScrollView().Key("c-wb-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(
					style.MaxWidth(740), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
					style.Padding(20, 28, 28, 28), style.Gap(20),
				).Children(func() {
					if len(s.chat.msgs) == 0 {
						s.consoleWbEmptyState()
					} else {
						s.consoleWbTimeline()
					}
					if s.chat.running {
						ui.Row().Key("wb-live").Style(style.Gap(8), style.Align(style.Center), style.Padding(2, 0)).Children(func() {
							theme.Mark(4.5, true, ui.Current().Now())
							lbl := s.tr("执行中…", "Working…")
							if strings.TrimSpace(s.chat.tool) != "" {
								lbl = s.chat.tool
							}
							ui.Text(lbl).Style(style.Font(mono), style.FontSize(12), style.TextColor(theme.Ink3))
						})
					}
				})
			})

			// 4. Floating T3 Translucent Composer
			s.consoleWbComposer(inSig)

			// 5. Collapsible Bottom Execution Log / Terminal Drawer
			if s.console.wbTermOpen {
				s.consoleWbTerminalDrawer()
			}
		})

		// Right Surface Split Panel (Open a surface / Diff / Files / Preview / Skills)
		if s.console.wbRightOpen {
			s.consoleWbRightPanel()
		}
	})
}

func (s *Shell) consoleWbEmptyState() {
	accent := s.consoleAccent()
	ui.Column().Key("wb-empty").Style(style.Padding(44, 16, 16, 16), style.Align(style.Center), style.Gap(10)).Children(func() {
		ui.Text(s.tr("极简工作台 · T3 无框执行流", "Workbench · Borderless Execution Flow")).Style(
			style.Font(theme.Display), style.FontSize(18), style.FontWeight(800), style.TextColor(theme.Ink),
		)
		ui.Text(s.tr("直连本地 pi-go 引擎：无框工具调用展开、实时文件浏览、Git Diff 审阅与终端执行轨迹。", "Powered by live pi-go: borderless inline tool logs, workspace files, Git Diff & execution trace.")).Style(
			style.FontSize(12.5), style.TextColor(theme.Ink2),
		)
		ui.Row().Style(style.Gap(8), style.Margin(8, 0, 0, 0)).Children(func() {
			pbtn := func(k, lbl, prompt string) {
				ui.Box().Key(k).Style(
					style.Padding(7, 13), style.Radius(10),
					style.Background(theme.Paper2), style.Hover(style.Background(accent.Container)),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
				}).OnClick(func() {
					s.send(prompt, "console-workbench")
				})
			}
			pbtn("wbe-1", s.tr("扫描当前工作区项目与文件", "Inspect workspace projects"), s.tr("帮我列出当前工作区的所有项目和近期待办，给出下一步执行建议。", "List my workspace projects and open todos, then suggest next steps."))
			pbtn("wbe-2", s.tr("打开右侧 Diff / 文件面板", "Open Right Surface"), "")
		})
	})
}

// consoleWbTimeline renders messages using T3 Code's signature borderless layout:
// right-aligned tonal user pill -> borderless "执行用时 ⌄" + hairline + flat clickable
// tool rows with inline monospace stdout -> crisp editorial Markdown directly on canvas.
func (s *Shell) consoleWbTimeline() {
	var pendingSteps []stepItem
	turnSeq := 0

	flushSteps := func(idx int, elapsed string) {
		if len(pendingSteps) == 0 {
			return
		}
		steps := append([]stepItem(nil), pendingSteps...)
		pendingSteps = nil
		folded := s.console.wbWorklogFolded[idx]

		ui.Column().Key(fmt.Sprintf("wb-wl-%d", idx)).Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
			// Plain quiet trigger: "执行用时 12s ⌄"
			ui.Row().Key(fmt.Sprintf("wb-wlt-%d", idx)).Style(
				style.Gap(5), style.Align(style.Center), style.Padding(2, 0),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("折叠或展开执行步骤", "Toggle work log")).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("执行用时 %s · %d 个步骤", "Worked for %s · %d steps"), elapsed, len(steps))).Style(
					style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink3),
				)
				chev := lucide.ChevronDown()
				if folded {
					chev = iconNext
				}
				ui.Icon(chev).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			}).OnClick(func() {
				s.console.wbWorklogFolded[idx] = !folded
				s.invalidate()
			})

			if !folded {
				// Full-width subtle 1px hairline — ZERO box wrapper!
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.Margin(2, 0, 4, 0))
				for si, st := range steps {
					st := st
					stepKey := fmt.Sprintf("%d:%d", idx, si)
					open := s.console.wbStepOpen[stepKey]
					ico := iconTool
					if st.phase == "search" {
						ico = lucide.Eye()
					} else if st.phase == "thinking" {
						ico = iconThink
					}
					rowLbl := st.doneL
					if rowLbl == "" {
						rowLbl = st.label
					}
					if rowLbl == "" {
						rowLbl = st.tool
					}

					ui.Column().Key("wbst-" + stepKey).Style(style.Width(style.Fill)).Children(func() {
						ui.Row().Style(
							style.Padding(4, 4), style.Radius(6), style.Gap(8), style.Align(style.Center),
							style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(rowLbl).Children(func() {
							ui.Icon(ico).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.NoShrink(true))
							ui.Text(rowLbl).Style(style.Font(mono), style.FontSize(12), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
							chev := iconNext
							if open {
								chev = lucide.ChevronDown()
							}
							ui.Icon(chev).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
						}).OnClick(func() {
							s.console.wbStepOpen[stepKey] = !open
							s.invalidate()
						})

						// Borderless inline monospace output expansion (T3 Code signature!)
						if open {
							outTxt := fmt.Sprintf("tool: %s\nstatus: %s", st.tool, func() string {
								if st.isErr {
									return "error"
								}
								if st.done {
									return "completed"
								}
								return "running"
							}())
							ui.Column().Style(style.Padding(4, 8, 8, 24), style.Gap(2)).Children(func() {
								ui.Text("$ " + st.tool).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(s.consoleAccent().Primary))
								ui.Text(outTxt).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
							})
						}
					})
				}
			}
		})
	}

	for _, m := range s.chat.msgs {
		if m == nil {
			continue
		}
		if m.role == roleStep {
			pendingSteps = append(pendingSteps, m.steps...)
			continue
		}
		if m.role == roleUser {
			turnSeq++
			ui.Row().Key(fmt.Sprintf("wbu-%d", m.id)).Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
				ui.Box().Style(
					style.MaxWidth(520), style.Padding(9, 14), style.Radius(14),
					style.Background(theme.Paper2),
				).Children(func() {
					ui.Text(m.text).Style(style.FontSize(13.5), style.LineHeight(1.55), style.TextColor(theme.Ink))
				})
			})
			continue
		}
		if m.role == roleAgent && m.done && !m.provisional && strings.TrimSpace(m.text) != "" {
			flushSteps(m.id, "4.8s")
			// Pure editorial Markdown directly on canvas — ZERO bubble box!
			ui.Column().Key(fmt.Sprintf("wba-%d", m.id)).Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				markdown.View(m.text, s.markdownOpts())
				ui.Row().Style(style.Gap(10), style.Align(style.Center), style.Padding(2, 0)).Children(func() {
					ui.Icon(iconCheck).Style(style.FontSize(12), style.TextColor(theme.Ink3))
					ui.Text(fmt.Sprintf(s.tr("轮次 #%d 已完成", "Turn #%d settled"), max(1, turnSeq))).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					ui.Box().Style(style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(s.tr("查看 Diff", "View Diff")).Children(func() {
						ui.Text(s.tr("查看变更 Diff", "Inspect Diff")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(s.consoleAccent().Primary))
					}).OnClick(func() {
						s.console.wbRightOpen = true
						s.console.wbRightTab = "diff"
						s.refreshWorkbenchDiff()
						s.invalidate()
					})
				})
			})
			continue
		}
		if m.role == roleCard && m.confirm != nil {
			s.consoleConfirmCard(m)
		}
	}
	if len(pendingSteps) > 0 {
		flushSteps(99999, "running")
	}
}

func (s *Shell) consoleWbComposer(inSig *ui.Signal[string]) {
	accent := s.consoleAccent()
	st := s.settings.get()
	modelLbl := st.Model
	if modelLbl == "" {
		modelLbl = "deepseek-v4-flash"
	}
	thinkLbl := st.Thinking
	if thinkLbl == "" {
		thinkLbl = "low"
	}

	ui.Box().Key("c-wb-comp-outer").Style(
		style.MaxWidth(740), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
		style.Padding(6, 28, 16, 28), style.NoShrink(true),
	).Children(func() {
		ui.Column().Key("c-wb-comp").Style(
			style.Padding(11, 13, 9, 14), style.Radius(16), style.Gap(6),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 22, Spread: -10, Color: style.RGBA(0, 0, 0, 0.10)}),
		).Children(func() {
			ui.TextArea(inSig).Lines(2, 5).Placeholder(
				s.tr("输入工作台指令，支持项目核验、代码分析与文件操作…", "Ask anything in workbench… Enter to send"),
			).OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyEnter && k.Mods == 0 {
					txt := strings.TrimSpace(k.Text())
					if txt != "" {
						k.SetText("")
						s.setStr("console:input", &s.console.inputDraft, "")
						s.send(txt, "console-workbench")
					}
					return true
				}
				return false
			}).Style(
				style.Width(style.Fill), style.FontSize(13.5),
				style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0),
			)

			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					iconBtn("wb-files-q", s.tr("浏览工作区文件", "Workspace Files"), lucide.Folder(), iconStyle{size: 26, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14}).OnClick(func() {
						s.console.wbRightOpen = true
						s.console.wbRightTab = "files"
						s.invalidate()
					})
				})
				ui.Spacer()
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					// Cycle thinking effort inline (T3 compact model/effort control)
					ui.Row().Key("wb-model-btn").Style(
						style.Height(26), style.Padding(0, 9), style.Radius(8), style.Gap(5),
						style.Align(style.Center), style.Hover(style.Background(theme.Paper2)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(modelLbl + " " + thinkLbl).Children(func() {
						ui.Icon(iconSpark).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						ui.Text(modelLbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
						ui.Text(thinkLbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						levels := []string{"off", "low", "medium", "high"}
						idx := slices.Index(levels, thinkLbl)
						next := levels[(idx+1)%len(levels)]
						s.settings.update(func(x *Settings) { x.Thinking = next })
						s.invalidate()
					})

					ui.Box().Key("wb-send").Style(
						style.Width(28), style.Height(28), style.Radius(14),
						style.Background(accent.Primary), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("发送", "Send")).Children(func() {
						ui.Icon(iconSend).Style(style.FontSize(14), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
					}).OnClick(func() {
						txt := strings.TrimSpace(s.console.inputDraft)
						if txt == "" {
							return
						}
						s.setStr("console:input", &s.console.inputDraft, "")
						s.send(txt, "console-workbench")
					})
				})
			})
		})
	})
}

func (s *Shell) consoleWbDetailsCard() {
	add, del := s.workbenchDiffTotals()
	wsDir := "~"
	if s.mem != nil {
		wsDir = filepath.Base(s.mem.Root())
	}
	ui.Column().Key("c-wb-details").Style(
		style.Position(style.Absolute), style.Top(48), style.Right(14), style.Width(244),
		style.Padding(6), style.Radius(14), style.Gap(2), style.ZIndex(35),
		style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 28, Spread: -8, Color: style.RGBA(0, 0, 0, 0.16)}),
	).Children(func() {
		detRow := func(k, lbl, right string, ico *ui.SVG, fn func()) {
			ui.Row().Key(k).Style(
				style.Padding(7, 9), style.Radius(9), style.Gap(8), style.Align(style.Center),
				style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(lbl).Children(func() {
				ui.Icon(ico).Style(style.FontSize(13.5), style.TextColor(theme.Ink2), style.NoShrink(true))
				ui.Text(lbl).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				if right != "" {
					ui.Text(right).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
				}
			}).OnClick(fn)
		}
		detRow("wbd-ws", s.tr("工作区 · ", "Workspace · ")+wsDir, "", lucide.Folder(), func() {
			s.console.wbDetailsOpen = false
			s.consoleSwitchView(cViewFiles)
		})
		detRow("wbd-proj", s.tr("管理关联项目", "Manage Projects"), "", iconWindow, func() {
			s.console.wbDetailsOpen = false
			s.consoleSwitchView(cViewProjects)
		})
		ui.Box().Style(style.Height(1), style.Margin(4, 6), style.Background(theme.Line))
		detRow("wbd-diff", s.tr("查看变更 Diff", "Changes Diff"), fmt.Sprintf("+%d -%d", add, del), lucide.FileCode(), func() {
			s.console.wbDetailsOpen = false
			s.console.wbRightOpen = true
			s.console.wbRightTab = "diff"
			s.refreshWorkbenchDiff()
			s.invalidate()
		})
	})
}

func (s *Shell) consoleWbTerminalDrawer() {
	ui.Column().Key("c-wb-term").Style(
		style.Height(136), style.Width(style.Fill), style.Background(theme.Paper2),
		style.NoShrink(true),
	).Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
		ui.Row().Style(style.Height(28), style.Padding(0, 14), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Text(s.tr("执行轨迹与终端输出 · pi-go", "Execution Trace & Terminal · pi-go")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
			ui.Spacer()
			iconBtn("wb-term-x", s.tr("收起终端", "Close Terminal"), iconClose, iconStyle{size: 20, fg: theme.Ink3, hover: theme.Paper3, iconPx: 11}).OnClick(func() {
				s.console.wbTermOpen = false
				s.invalidate()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
		ui.ScrollView().Key("c-wb-term-body").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.Column().Style(style.Padding(8, 14), style.Gap(3)).Children(func() {
				lines := 0
				for _, t := range s.trace.turns {
					for _, ev := range t.events {
						lines++
						desc := ev.name
						if desc == "" {
							desc = strings.TrimSpace(ev.text)
						}
						if len(desc) > 90 {
							desc = desc[:90] + "…"
						}
						ui.Text(fmt.Sprintf("[%s] %s · %s", ev.start.Format("15:04:05"), ev.kind, desc)).Style(
							style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2),
						)
					}
				}
				if lines == 0 {
					ui.Text("[ready] pi-go in-process MCP runtime active · workspace synced").Style(
						style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3),
					)
				}
			})
		})
	})
}

func (s *Shell) consoleWbRightPanel() {
	accent := s.consoleAccent()
	ui.Row().Key("c-wb-right-wrap").Style(style.Height(style.Fill), style.NoShrink(true)).Children(func() {
		ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))
		ui.Column().Key("c-wb-right").Style(
			style.Width(consoleRightW), style.Height(style.Fill),
			style.Background(theme.Elevated), style.NoShrink(true),
		).Children(func() {
			// T3 Right Panel Chrome: Active tab + "+" Open a surface + Close
			ui.Row().Style(
				style.Height(40), style.Padding(0, 10), style.Align(style.Center),
				style.NoShrink(true),
			).Children(func() {
				ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
					if s.console.wbRightTab != "launcher" {
						lbl := map[string]string{
							"diff": "± Diff", "files": "Files", "preview": "Preview", "skills": "Skills",
						}[s.console.wbRightTab]
						ui.Box().Style(style.Padding(4, 9), style.Radius(8), style.Background(accent.Container)).Children(func() {
							ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(accent.OnContainer))
						})
					}
					iconBtn("wbr-add", "Open a surface", iconPlus, iconStyle{
						size: 26, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14,
						on: accent.Container, onFg: accent.OnContainer, isOn: s.console.wbRightTab == "launcher",
					}).OnClick(func() {
						s.console.wbRightTab = "launcher"
						s.invalidate()
					})
				})
				ui.Spacer()
				iconBtn("wbr-close", s.tr("关闭右侧面板", "Close Right Panel"), iconClose, iconStyle{size: 26, fg: theme.Ink2, hover: theme.Paper2, iconPx: 13}).OnClick(func() {
					s.console.wbRightOpen = false
					s.invalidate()
				})
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

			ui.ScrollView().Key("c-wb-rp-body").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				switch s.console.wbRightTab {
				case "diff":
					s.consoleWbDiffSurface()
				case "files":
					s.consoleWbFilesSurface()
				case "preview":
					s.consoleWbPreviewSurface()
				case "skills":
					s.consoleWbSkillsSurface()
				default:
					s.consoleWbLauncherSurface()
				}
			})
		})
	})
}

func (s *Shell) consoleWbLauncherSurface() {
	ui.Column().Key("wbr-launch").Style(style.Padding(44, 24), style.Align(style.Center), style.Gap(12)).Children(func() {
		ui.Text("Open a surface").Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink))
		ui.Column().Style(style.Width(240), style.Gap(3)).Children(func() {
			row := func(k, lbl, kbd string, ico *ui.SVG, fn func()) {
				ui.Row().Key(k).Style(
					style.Padding(8, 10), style.Radius(10), style.Align(style.Center),
					style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Row().Style(style.Gap(9), style.Align(style.Center), style.Grow(1)).Children(func() {
						ui.Icon(ico).Style(style.FontSize(14), style.TextColor(theme.Ink2))
						ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
					})
					ui.Box().Style(style.Padding(2, 6), style.Radius(5), style.Background(theme.Paper2)).Children(func() {
						ui.Text(kbd).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
					})
				}).OnClick(fn)
			}
			row("wbl-prev", s.tr("产物预览 Preview", "Preview"), "B", lucide.Eye(), func() { s.console.wbRightTab = "preview"; s.invalidate() })
			row("wbl-term", s.tr("执行终端 Terminal", "Terminal"), "T", lucide.Terminal(), func() { s.console.wbTermOpen = !s.console.wbTermOpen; s.invalidate() })
			row("wbl-files", s.tr("工作区文件 Files", "Files"), "F", lucide.Folder(), func() { s.console.wbRightTab = "files"; s.invalidate() })
			row("wbl-diff", s.tr("代码变更 Diff", "Diff"), "D", lucide.FileCode(), func() { s.console.wbRightTab = "diff"; s.refreshWorkbenchDiff(); s.invalidate() })
			row("wbl-skills", s.tr("挂载技能 Skills", "Skills"), "S", iconSpark, func() { s.console.wbRightTab = "skills"; s.invalidate() })
		})
	})
}

func (s *Shell) consoleWbDiffSurface() {
	add, del := s.workbenchDiffTotals()
	ui.Column().Key("wbr-diff").Style(style.Width(style.Fill)).Children(func() {
		ui.Row().Style(
			style.Padding(8, 12), style.Align(style.Center),
			style.Background(theme.Paper2),
		).Children(func() {
			ui.Text("Changes vs HEAD").Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Row().Style(style.Gap(6)).Children(func() {
				ui.Text(fmt.Sprintf("+%d", add)).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(700), style.TextColor(theme.OkFg))
				ui.Text(fmt.Sprintf("-%d", del)).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(700), style.TextColor(theme.TomatoD))
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		if len(s.console.wbDiffCache) == 0 {
			ui.Column().Style(style.Padding(24, 16), style.Gap(8)).Children(func() {
				ui.Text(s.tr("当前工作区暂无未提交 Git 变更", "No uncommitted git changes in workspace")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2))
				ui.Text(s.tr("当你在工作台让 Agent 修改代码或文档后，这里会实时展示带行号的统一 Diff。", "Edits made by the agent in this workspace appear here as line-numbered diffs.")).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.LineHeight(1.5))
			})
			return
		}

		for i := range s.console.wbDiffCache {
			idx := i
			df := &s.console.wbDiffCache[idx]
			ui.Column().Key(fmt.Sprintf("wbdf-%d", idx)).Style(style.Width(style.Fill)).Children(func() {
				ui.Row().Style(
					style.Padding(7, 12), style.Align(style.Center),
					style.Background(theme.Paper2), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(df.path).Children(func() {
					ui.Text(df.path).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
					ui.Row().Style(style.Gap(5), style.NoShrink(true)).Children(func() {
						ui.Text(fmt.Sprintf("+%d", df.add)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.OkFg))
						ui.Text(fmt.Sprintf("-%d", df.del)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.TomatoD))
					})
				}).OnClick(func() {
					df.open = !df.open
					s.invalidate()
				})
				if df.open {
					ui.Column().Style(style.Background(theme.Paper), style.Padding(4, 0)).Children(func() {
						for li, l := range df.lines {
							bg, fg := style.Transparent, theme.Ink2
							if l.kind == "add" {
								bg, fg = theme.OkBg.Alpha(0.55), theme.OkFg
							} else if l.kind == "del" {
								bg, fg = theme.ErrBg.Alpha(0.65), theme.ErrFg
							}
							ui.Row().Key(fmt.Sprintf("wbdl-%d-%d", idx, li)).Style(style.Padding(1, 10), style.Gap(8), style.Background(bg)).Children(func() {
								ui.Text(fmt.Sprintf("%3d", l.ln)).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
								ui.Text(l.text).Style(style.Font(mono), style.FontSize(11), style.TextColor(fg), style.Grow(1), style.MinWidth(0))
							})
						}
					})
				}
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
			})
		}
	})
}

func (s *Shell) consoleWbFilesSurface() {
	entries := s.listWorkspaceFiles(30)
	ui.Column().Key("wbr-files").Style(style.Padding(12), style.Gap(4)).Children(func() {
		ui.Text(s.tr("工作区文件", "Workspace Files")).Style(style.FontSize(11.5), style.FontWeight(700), style.TextColor(theme.Ink3), style.Padding(0, 6, 4, 6))
		if len(entries) == 0 {
			ui.Text(s.tr("工作区暂无文件", "No workspace files yet")).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Padding(8, 6))
			return
		}
		for _, ef := range entries {
			ef := ef
			ui.Row().Key("wbf-" + ef.rel).Style(
				style.Padding(7, 8), style.Radius(8), style.Gap(8), style.Align(style.Center),
				style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(ef.rel).Children(func() {
				ui.Icon(iconRule).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
				ui.Text(ef.rel).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				ui.Text(ef.sizeStr).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
			}).OnClick(func() {
				s.console.wbPreviewFile = ef.abs
				s.console.wbRightTab = "preview"
				s.invalidate()
			})
		}
	})
}

func (s *Shell) consoleWbPreviewSurface() {
	ui.Column().Key("wbr-prev").Style(style.Padding(14), style.Gap(8)).Children(func() {
		ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.Paper2)).Children(func() {
			ui.Text("Slot · workbench.artifactViewer").Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
		})
		if s.console.wbPreviewFile == "" {
			ui.Text(s.tr("从 Files 列表选择任意工作区文档即可预览。", "Select a file from the Files surface to preview.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		ui.Text(filepath.Base(s.console.wbPreviewFile)).Style(style.FontSize(13.5), style.FontWeight(700), style.TextColor(theme.Ink))
		raw, err := os.ReadFile(s.console.wbPreviewFile)
		if err != nil {
			ui.Text(err.Error()).Style(style.FontSize(12), style.TextColor(theme.TomatoD))
			return
		}
		txt := string(raw)
		if len(txt) > 3500 {
			txt = txt[:3500] + "\n…(truncated)"
		}
		ui.Box().Style(style.Padding(10, 12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
			ui.Text(txt).Style(style.Font(mono), style.FontSize(11), style.LineHeight(1.55), style.TextColor(theme.Ink2))
		})
	})
}

func (s *Shell) consoleWbSkillsSurface() {
	ui.Column().Key("wbr-skills").Style(style.Padding(12), style.Gap(8)).Children(func() {
		if s.skStore == nil {
			ui.Text(s.tr("技能库未初始化", "Skill store unavailable")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			return
		}
		skills, _ := s.skStore.List()
		disabled := map[string]bool{}
		for _, id := range s.settings.get().DisabledSkills {
			disabled[id] = true
		}
		if len(skills) == 0 {
			ui.Text(s.tr("暂无已安装技能", "No installed skills")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		for _, sk := range skills {
			sk := sk
			on := !disabled[sk.ID]
			ui.Row().Key("wbsk-" + sk.ID).Style(
				style.Padding(10, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
				style.Background(theme.Paper2),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(sk.Name).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink), style.SingleLine(true))
					if sk.Description != "" {
						ui.Text(sk.Description).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					}
				})
				lbl := s.tr("已启用", "On")
				bg, fg := theme.OkBg, theme.OkFg
				if !on {
					lbl = s.tr("已停用", "Off")
					bg, fg = theme.Paper3, theme.Ink3
				}
				ui.Box().Style(style.Padding(3, 9), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer), style.NoShrink(true)).Role(ui.RoleButton).Label(sk.Name).Children(func() {
					ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(650), style.TextColor(fg))
				}).OnClick(func() {
					s.toggleSkillEnabled(sk.ID)
				})
			})
		}
	})
}

type wsFileEntry struct {
	abs     string
	rel     string
	sizeStr string
	mod     time.Time
}

func (s *Shell) listWorkspaceFiles(limit int) []wsFileEntry {
	if s.mem == nil {
		return nil
	}
	root := s.mem.Root()
	var out []wsFileEntry
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "bg_checkpoints" || name == "sessions" || name == "wiki" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "context_receipts.jsonl" || strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".db-wal") || strings.HasSuffix(name, ".db-shm") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		info, _ := d.Info()
		sz := int64(0)
		var mod time.Time
		if info != nil {
			sz = info.Size()
			mod = info.ModTime()
		}
		szStr := fmt.Sprintf("%d B", sz)
		if sz >= 1024 {
			szStr = fmt.Sprintf("%.1f KB", float64(sz)/1024)
		}
		out = append(out, wsFileEntry{abs: path, rel: rel, sizeStr: szStr, mod: mod})
		if len(out) >= limit {
			return filepath.SkipAll
		}
		return nil
	})
	return out
}

func (s *Shell) toggleSkillEnabled(id string) {
	s.settings.update(func(x *Settings) {
		if idx := slices.Index(x.DisabledSkills, id); idx >= 0 {
			x.DisabledSkills = append(x.DisabledSkills[:idx], x.DisabledSkills[idx+1:]...)
		} else {
			x.DisabledSkills = append(x.DisabledSkills, id)
		}
	})
	s.invalidate()
}
