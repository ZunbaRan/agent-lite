package shell

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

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

func bgStatusMeta(status string) (label string, bg, fg ui.Color) {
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
func (s *Shell) bgStatusStrip(c *ui.Context, compact bool) {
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
		c.After(700 * time.Millisecond)
	}

	outer := ui.Box(c.Key("bgstrip"))
	if !compact {
		outer.Padding(0, 14, 6, 14)
	} else {
		outer.Margin(0, 8, 0, 0).AlignSelf(ui.End)
	}
	outer.Children(func() {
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
			pill := ui.Row(c.Key("bgrun")).Gap(8).AlignItems(ui.Center).Padding(6, 8, 6, 10).Radius(14).
				Background(seed.Container).Border(1, seed.Primary.Alpha(0.26)).
				Cursor(ui.CursorPointer).Role(ui.RoleButton).Label("Background tasks: " + title)
			if pill.Hovered() {
				pill.Border(1, seed.Primary.Alpha(0.5))
			}
			if pill.Children(func() {
				theme.Mark(c, 4.5, true, c.Now())
				ui.Text(c, countLbl).FontSize(10).FontWeight(800).FontFeatures("tnum").
					TextColor(seed.OnPrimary).Background(seed.Primary).Radius(999).Padding(1, 6).NoWrap()
				ui.Text(c, oneLine(title, 26)).FontSize(12).FontWeight(700).TextColor(seed.OnContainer).SingleLine().Grow(1).MinWidth(0)
				ui.Text(c, detail).Font(mono).FontSize(10.5).TextColor(seed.OnContainer).Opacity(0.75).NoWrap()
				ui.Text(c, "View").FontSize(11).FontWeight(750).TextColor(seed.Primary).Padding(2, 6).NoWrap()
			}).Clicked() {
				s.openFragment("builtin:tasks", nil, "user")
			}
			return
		}

		// Completed-only or ambient quiet summary strip (dismissible).
		label := countWord(done, "background task finished", "background tasks finished")
		if len(ambient) > 0 {
			label = oneLine(ambient[len(ambient)-1].Text, 44)
		}
		row := ui.Row(c.Key("bgdone")).Gap(6).AlignItems(ui.Center).Padding(5, 6, 5, 10).Radius(14).
			Background(theme.Paper2).Border(1, theme.Line)
		row.Children(func() {
			ui.Box(c).Size(7, 7).Radius(4).Background(theme.Mint)
			btn := ui.Row(c.Key("bgopen")).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).
				Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(label)
			if btn.Children(func() {
				ui.Text(c, label).FontSize(11.5).FontWeight(650).TextColor(theme.Ink2).SingleLine().Grow(1).MinWidth(0)
				ui.Text(c, "View").FontSize(11).FontWeight(700).TextColor(seed.Primary).NoWrap()
			}).Clicked() {
				s.dismissAmbientNotes()
				s.openFragment("builtin:tasks", nil, "user")
			}
			if iconBtn(c, "bgdismiss", "Dismiss background summary", iconClose, iconStyle{size: 22, fg: theme.Ink3, hover: theme.Paper3, iconPx: 10}) {
				s.bgDismissedSig = sig
				s.dismissAmbientNotes()
			}
		})
	})
}

// bgTasksView renders the `builtin:tasks` desktop card for monitoring,
// inspecting deliverables, or cancelling background workers.
func (f *fragment) bgTasksView(c *ui.Context) {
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
		c.After(700 * time.Millisecond)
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

	ui.Row(c.Key("top")).Gap(6).AlignItems(ui.Center).Children(func() {
		fine(c, summary).Grow(1)
		if running > 0 && ctrl != nil && mini(c, "cancel-all", "Cancel all") {
			ctrl.CancelBGTask("", true)
			s.toast("Cancelled active background tasks")
			s.invalidate()
		}
	})

	if len(tasks) == 0 {
		ui.Column(c.Key("empty")).Gap(8).Padding(16, 12).Radius(16).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
			ui.Text(c, "Main chat stays free while heavy jobs run here.").Font(theme.Display).FontSize(14).FontWeight(750).TextColor(theme.Ink)
			ui.Text(c, "Long multi-step research, writing, or app-building tasks run asynchronously in isolated workers and report back automatically when finished.").FontSize(12).TextColor(theme.Ink2).LineHeight(1.45)
			fine(c, "Example: ask Agent Lite to build a multi-module app or run a deep review in the background while you keep chatting.")
		})
		return
	}

	var col ui.Element
	ui.Scroll(c.Key("list")).Grow(1).Children(func() {
		col = ui.Column(c.Key("rows")).FillWidth().MinWidth(0).Gap(8)
		col.Children(func() {
			for _, t := range tasks {
				t := t
				active := isBGActive(t.Status)
				stLabel, stBg, stFg := bgStatusMeta(t.Status)
				title := strings.TrimSpace(t.Title)
				if title == "" {
					title = t.ID
				}
				ui.Column(c.Key(t.ID)).Gap(7).Padding(11).Radius(15).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						if active {
							theme.Mark(c, 4.5, true, c.Now())
						} else {
							dotCol := theme.Mint
							if t.Status == "failed" {
								dotCol = theme.Tomato
							} else if t.Status == "cancelled" {
								dotCol = theme.Ink3
							}
							ui.Box(c).Size(8, 8).Radius(4).Background(dotCol)
						}
						ui.Text(c, title).Font(theme.Display).FontSize(14).FontWeight(800).Grow(1).MinWidth(0).SingleLine()
						statusPill(c, stLabel, stBg, stFg)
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
					ui.Text(c, strings.Join(meta, " · ")).Font(mono).FontSize(11).FontFeatures("tnum").TextColor(theme.Ink3).SingleLine()

					if active {
						if t.ActiveTool != "" {
							ui.Text(c, "Running "+t.ActiveTool+"…").FontSize(11.5).FontWeight(650).TextColor(seed.Primary).SingleLine()
						}
						kit.WavyProgress(c, "wave-"+t.ID, seed, 1.0, s.panel != nil, c.Now())
					} else if t.Error != "" {
						ui.Text(c, oneLine(t.Error, 140)).FontSize(11.5).TextColor(theme.TomatoD)
					} else if t.Summary != "" {
						ui.Text(c, oneLine(t.Summary, 160)).FontSize(12).TextColor(theme.Ink2).LineHeight(1.4)
					}

					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						if t.Model != "" {
							fine(c, t.Model).Grow(1).SingleLine()
						} else {
							ui.Spacer(c)
						}
						if active && ctrl != nil {
							if mini(c, "cancel-"+t.ID, "Cancel") {
								ctrl.CancelBGTask(t.ID, false)
								s.toast("Cancelled " + title)
								s.invalidate()
							}
						} else if ctrl != nil && (t.OutputFile != "" || t.Summary != "") {
							if mini(c, "copy-"+t.ID, "Copy") {
								if out, err := ctrl.ReadBGOutput(t.ID); err == nil && out != "" {
									s.copyText(out)
									s.toast("Copied deliverable")
								}
							}
							if mini(c, "open-"+t.ID, "Open report") {
								s.openBGDeliverable(t)
							}
						}
					})
				})
			}
		})
	})
	if h := col.LayoutBounds().H; h > 0 {
		f.noteContentHeight(h + 44)
	}
}
