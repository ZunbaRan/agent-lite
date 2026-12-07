package shell

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/card"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// bgController returns the optional background worker controller if the active
// backend supports pi-go ext/bgworker delegation.
func (s *Shell) bgController() agent.BackgroundController {
	if s.backend == nil {
		return nil
	}
	ctrl, _ := s.backend.(agent.BackgroundController)
	return ctrl
}

// bgTasks returns all background worker snapshots ordered with active tasks
// first (running/queued), then newest tasks first.
func (s *Shell) bgTasks() []agent.BGTask {
	ctrl := s.bgController()
	if ctrl == nil {
		return nil
	}
	tasks := ctrl.BGTasks()
	if len(tasks) <= 1 {
		return tasks
	}
	out := slices.Clone(tasks)
	slices.SortStableFunc(out, func(a, b agent.BGTask) int {
		ra, rb := bgStatusRank(a.Status), bgStatusRank(b.Status)
		if ra != rb {
			return ra - rb
		}
		return bgTaskNum(b.ID) - bgTaskNum(a.ID)
	})
	return out
}

func bgStatusRank(st string) int {
	switch st {
	case "running":
		return 0
	case "queued":
		return 1
	case "completed":
		return 2
	case "failed":
		return 3
	default:
		return 4
	}
}

func bgTaskNum(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "bg-"))
	return n
}

func isBGActive(st string) bool {
	return st == "running" || st == "queued"
}

// runningBGCount returns how many background tasks are currently queued or running.
func (s *Shell) runningBGCount() int {
	ctrl := s.bgController()
	if ctrl == nil {
		return 0
	}
	n := 0
	for _, t := range ctrl.BGTasks() {
		if isBGActive(t.Status) {
			n++
		}
	}
	return n
}

func fmtBGElapsed(ms int64) string {
	if ms < 1000 {
		return "<1s"
	}
	sec := ms / 1000
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
}

func fmtBGTokens(n int) string {
	if n <= 0 {
		return ""
	}
	if n < 1000 {
		return fmt.Sprintf("%d tok", n)
	}
	return fmt.Sprintf("%.1fk tok", float64(n)/1000.0)
}

func bgStatusMeta(status string) (label string, bg, fg style.Color) {
	switch status {
	case "running":
		return "Running", theme.RunBg, theme.RunFg
	case "queued":
		return "Queued", theme.WaitBg, theme.WaitFg
	case "completed":
		return "Done", theme.OkBg, theme.OkFg
	case "failed":
		return "Failed", theme.ErrBg, theme.ErrFg
	case "cancelled":
		return "Cancelled", theme.Paper3, theme.Ink2
	default:
		return status, theme.Paper3, theme.Ink2
	}
}

func bgSignature(tasks []agent.BGTask) string {
	var b strings.Builder
	for _, t := range tasks {
		fmt.Fprintf(&b, "%s:%s;", t.ID, t.Status)
	}
	return b.String()
}

// openBGDeliverable reads a background task's full markdown output and opens
// it as a standalone auto-sized desktop card with Copy support.
func (s *Shell) openBGDeliverable(t agent.BGTask) {
	ctrl := s.bgController()
	if ctrl == nil {
		return
	}
	body, err := ctrl.ReadBGOutput(t.ID)
	if err != nil {
		s.toast("Couldn't read task output: " + err.Error())
		return
	}
	if strings.TrimSpace(body) == "" {
		body = t.Summary
	}
	if strings.TrimSpace(body) == "" {
		body = "_No output captured for this task._"
	}
	title := strings.TrimSpace(t.Title)
	if title == "" {
		title = t.ID
	}
	s.pinCard(&card.Card{
		Title: title,
		Tone:  theme.SeedIris,
		Blocks: []card.Block{
			{Type: "markdown", Text: body},
		},
		Actions: []card.Action{
			{ID: "copy", Label: "Copy", Kind: "copy", Value: body},
		},
	})
}

// bgStatusStrip renders a compact, unobtrusive live status pill in the Chat
// panel (or Lite mode when active) showing background workers in flight.
// Renders nothing (0px, 0 idle frames) when no background tasks exist.
func (s *Shell) bgStatusStrip(compact bool) {
	c := ui.Current()
	tasks := s.bgTasks()
	ambient := s.activeAmbientNotes()
	if len(tasks) == 0 && len(ambient) == 0 {
		return
	}
	running := 0
	done := 0
	var primary agent.BGTask
	for _, t := range tasks {
		if isBGActive(t.Status) {
			if running == 0 {
				primary = t
			}
			running++
		} else {
			done++
		}
	}
	if compact && running == 0 {
		return
	}
	sig := bgSignature(tasks)
	if running == 0 && len(ambient) == 0 && s.bgDismissedSig == sig {
		return
	}
	seed := theme.Seed(theme.SeedIris)
	if running > 0 && s.panel != nil {
		cancel := c.After(700*time.Millisecond, func() { s.invalidate() })
		ui.OnCleanup(cancel)
	}

	outerSt := style.Padding(0, 14, 6, 14)
	if compact {
		outerSt = style.Of(style.Margin(0, 8, 0, 0), style.AlignSelf(style.End))
	}
	ui.Box().Key("bgstrip").Style(outerSt).Children(func() {
		if running > 0 {
			title := strings.TrimSpace(primary.Title)
			if title == "" {
				title = primary.ID
			}
			detail := fmtBGElapsed(primary.ElapsedMs)
			if primary.ActiveTool != "" {
				detail = primary.ActiveTool + " · " + detail
			}
			countLbl := "BG"
			if running > 1 {
				countLbl = fmt.Sprintf("BG %d", running)
			}
			pill := ui.Row().Key("bgrun").Style(
				style.Gap(8), style.Align(style.Center), style.Padding(6, 8, 6, 10), style.Radius(14),
				style.Background(seed.Container), style.BorderWidth(1), style.BorderColor(seed.Primary.Alpha(0.26)),
				style.Hover(style.BorderColor(seed.Primary.Alpha(0.5))),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label("Background tasks: " + title)
			pill.Children(func() {
				theme.Mark(4.5, true, c.Now())
				ui.Text(countLbl).Style(style.FontSize(10), style.FontWeight(800), style.FontFeatures("tnum"), style.TextColor(seed.OnPrimary), style.Background(seed.Primary), style.Radius(999), style.Padding(1, 6), style.NoWrap(true))
				ui.Text(oneLine(title, 26)).Style(style.FontSize(12), style.FontWeight(700), style.TextColor(seed.OnContainer), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
				ui.Text(detail).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(seed.OnContainer), style.Opacity(0.75), style.NoWrap(true))
				ui.Text("View").Style(style.FontSize(11), style.FontWeight(750), style.TextColor(seed.Primary), style.Padding(2, 6), style.NoWrap(true))
			}).OnClick(func() {
				s.openFragment("builtin:tasks", nil, "user")
			})
			return
		}

		// Completed-only or ambient quiet summary strip (dismissible).
		label := countWord(done, "background task finished", "background tasks finished")
		if len(ambient) > 0 {
			label = oneLine(ambient[len(ambient)-1].Text, 44)
		}
		row := ui.Row().Key("bgdone").Style(style.Gap(6), style.Align(style.Center), style.Padding(5, 6, 5, 10), style.Radius(14), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line))
		row.Children(func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(theme.Mint))
			btn := ui.Row().Key("bgopen").Style(style.Grow(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(label)
			btn.Children(func() {
				ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.Ink2), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
				ui.Text("View").Style(style.FontSize(11), style.FontWeight(700), style.TextColor(seed.Primary), style.NoWrap(true))
			}).OnClick(func() {
				s.dismissAmbientNotes()
				s.openFragment("builtin:tasks", nil, "user")
			})
			iconBtn("bgdismiss", "Dismiss background summary", iconClose, iconStyle{size: 22, fg: theme.Ink3, hover: theme.Paper3, iconPx: 10}).OnClick(func() {
				s.bgDismissedSig = sig
				s.dismissAmbientNotes()
				s.invalidate()
			})
		})
	})
}

// bgTasksView renders the `builtin:tasks` desktop card for monitoring,
// inspecting deliverables, or cancelling background workers.
func (f *fragment) bgTasksView() {
	c := ui.Current()
	s := f.s
	seed := theme.Seed(theme.SeedIris)
	ctrl := s.bgController()
	tasks := s.bgTasks()

	running := 0
	done := 0
	for _, t := range tasks {
		if isBGActive(t.Status) {
			running++
		} else {
			done++
		}
	}
	if running > 0 && s.panel != nil {
		cancel := c.After(700*time.Millisecond, func() { s.invalidate() })
		ui.OnCleanup(cancel)
	}

	summary := "No background tasks yet"
	if len(tasks) > 0 {
		switch {
		case running > 0 && done > 0:
			summary = fmt.Sprintf("%d running · %d finished", running, done)
		case running > 0:
			summary = fmt.Sprintf("%d running in background", running)
		default:
			summary = fmt.Sprintf("%d finished", done)
		}
	}

	ui.Row().Key("top").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		fine(summary).Style(style.Grow(1))
		if running > 0 && ctrl != nil {
			mini("cancel-all", "Cancel all").OnClick(func() {
				ctrl.CancelBGTask("", true)
				s.toast("Cancelled active background tasks")
				s.invalidate()
			})
		}
	})

	if len(tasks) == 0 {
		ui.Column().Key("empty").Style(style.Gap(8), style.Padding(16, 12), style.Radius(16), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
			ui.Text("Main chat stays free while heavy jobs run here.").Style(style.Font(theme.Display), style.FontSize(14), style.FontWeight(750), style.TextColor(theme.Ink))
			ui.Text("Long multi-step research, writing, or app-building tasks run asynchronously in isolated workers and report back automatically when finished.").Style(style.FontSize(12), style.TextColor(theme.Ink2), style.LineHeight(1.45))
			fine("Example: ask Agent Lite to build a multi-module app or run a deep review in the background while you keep chatting.")
		})
		return
	}

	var col ui.Element
	ui.ScrollView().Key("list").Style(style.Grow(1)).Children(func() {
		col = ui.Column().Key("rows").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(8))
		col.Children(func() {
			for _, t := range tasks {
				t := t
				active := isBGActive(t.Status)
				stLabel, stBg, stFg := bgStatusMeta(t.Status)
				title := strings.TrimSpace(t.Title)
				if title == "" {
					title = t.ID
				}
				ui.Column().Key(t.ID).Style(style.Gap(7), style.Padding(11), style.Radius(15), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						if active {
							theme.Mark(4.5, true, c.Now())
						} else {
							dotCol := theme.Mint
							if t.Status == "failed" {
								dotCol = theme.Tomato
							} else if t.Status == "cancelled" {
								dotCol = theme.Ink3
							}
							ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(dotCol))
						}
						ui.Text(title).Style(style.Font(theme.Display), style.FontSize(14), style.FontWeight(800), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
						statusPill(stLabel, stBg, stFg)
					})

					var meta []string
					meta = append(meta, t.ID, fmtBGElapsed(t.ElapsedMs))
					if t.TurnCount > 0 {
						meta = append(meta, countWord(t.TurnCount, "turn", "turns"))
					}
					if t.ToolCallCount > 0 {
						meta = append(meta, countWord(t.ToolCallCount, "tool", "tools"))
					}
					if tok := fmtBGTokens(t.TotalTokens); tok != "" {
						meta = append(meta, tok)
					}
					ui.Text(strings.Join(meta, " · ")).Style(style.Font(mono), style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(theme.Ink3), style.SingleLine(true))

					if active {
						if t.ActiveTool != "" {
							ui.Text("Running "+t.ActiveTool+"…").Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(seed.Primary), style.SingleLine(true))
						}
						kit.WavyProgress("wave-"+t.ID, seed, 1.0, s.panel != nil, c.Now())
					} else if t.Error != "" {
						ui.Text(oneLine(t.Error, 140)).Style(style.FontSize(11.5), style.TextColor(theme.TomatoD))
					} else if t.Summary != "" {
						ui.Text(oneLine(t.Summary, 160)).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.LineHeight(1.4))
					}

					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						if t.Model != "" {
							fine(t.Model).Style(style.Grow(1), style.SingleLine(true))
						} else {
							ui.Spacer()
						}
						if active && ctrl != nil {
							mini("cancel-"+t.ID, "Cancel").OnClick(func() {
								ctrl.CancelBGTask(t.ID, false)
								s.toast("Cancelled " + title)
								s.invalidate()
							})
						} else if ctrl != nil && (t.OutputFile != "" || t.Summary != "") {
							mini("copy-"+t.ID, "Copy").OnClick(func() {
								if out, err := ctrl.ReadBGOutput(t.ID); err == nil && out != "" {
									s.copyText(out)
									s.toast("Copied deliverable")
								}
							})
							mini("open-"+t.ID, "Open report").OnClick(func() {
								s.openBGDeliverable(t)
							})
						}
					})
				})
			}
		})
	})
	sz := col.Size()
	ui.Effect(func() {
		if h := sz.Get().Height; h > 0 {
			f.noteContentHeight(h + 44)
		}
	})
}
