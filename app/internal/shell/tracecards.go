package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

// The agent's internals as cards (prototype scenarios 7–8): Trace, Tools &
// hooks, Detail and Before → After, in graph.

// evTone is a step's color: hooks gray-violet, thinking lilac, tools the
// tone of the card they touch, the reply ink, the end mint (tomato if it
// stopped).
func evTone(e *traceEvent) theme.Tone {
	switch e.kind {
	case evHook:
		return theme.Tone{Fill: theme.Hook, On: theme.White}
	case evThink:
		return theme.Tone{Fill: theme.Lilac, On: theme.Ink}
	case evText:
		return theme.Tone{Fill: theme.Graph, On: theme.White}
	case evSettle:
		if e.status == stErr {
			return theme.Tone{Fill: theme.Tomato, On: theme.Ink}
		}
		return theme.Tone{Fill: theme.Mint, On: theme.Ink}
	}
	if e.app != "" {
		return theme.ToneFor(e.app)
	}
	return theme.Tone{Fill: theme.Lilac, On: theme.Ink}
}

// evTypeLabel are the quiet phase headers of the trace: what the agent
// is doing, in lower case and one colour (tracePhase picks the tool's).
var evTypeLabel = map[traceKind]string{evHook: "hook", evThink: "thinking", evTool: "running", evText: "replying", evSettle: "done"}

// tracePhase is a step's phase header: thinking, exploring (it reads or
// searches), making (it writes or edits) or running (anything else it
// runs). Hooks, the reply and the end keep their own word.
func tracePhase(e *traceEvent) string {
	if e.kind != evTool {
		if e.kind == evSettle && e.status == stErr {
			return "stopped"
		}
		return evTypeLabel[e.kind]
	}
	t := normalizedToolName(e.name)
	switch {
	case t == "read" || t == "web_search" || t == "memory" || t == "grep" || t == "glob" || t == "ls" ||
		strings.Contains(t, "search") || strings.Contains(t, "find") || strings.Contains(t, "query") ||
		strings.Contains(t, "lookup") || strings.HasSuffix(t, "_list") || strings.HasSuffix(t, "_get") ||
		strings.HasSuffix(t, "_history") || strings.HasSuffix(t, "_status") || strings.HasPrefix(t, "read_"):
		return "exploring"
	case t == "edit" || t == "write" || t == "show_card" || t == "show_chips" ||
		strings.HasSuffix(t, "_add") || strings.HasSuffix(t, "_create") || strings.HasSuffix(t, "_update") ||
		strings.HasSuffix(t, "_set") || strings.HasSuffix(t, "_save") || strings.HasPrefix(t, "write_"):
		return "making"
	}
	return "running"
}

// traceDotColor is a step's dot on the line: one quiet ink for every
// phase, and a hue only for an error.
func traceDotColor(e *traceEvent) style.Color {
	if e.status == stErr {
		return theme.TomatoD
	}
	return theme.Ink3
}

// breatheDraw breathes a live dot by its shadow's spread, on the shared
// 30fps grid, and holds still (asks for no frames) while the app is in
// the background: the dot's own box never changes size.
func (s *Shell) breatheDraw(dot ui.Element, size float32, col style.Color) {
	if s.panel == nil {
		return
	}
	dot.Draw(func(p *ui.Painter, r ui.Rect) {
		if p.ReduceMotion() {
			return
		}
		t := float32(theme.MotionRan(p.Now())%theme.BreathePeriod) / float32(theme.BreathePeriod)
		k, alpha := theme.BreatheAt(t)
		p.Shadow(r, min(r.W, r.H)/2, 0, 0, 0, max(2, size*0.6)*k, col.Alpha(alpha))
		s.requestLoopTick(p)
	})
	theme.RepaintOnMotionChange(dot)
}

var builtinToolInfo = []struct{ name, desc string }{
	{"bash", "Run local shell commands in the workspace (non-interactive bash)."},
	{"read", "Read local files and images from disk."},
	{"edit", "Apply targeted search-and-replace edits to local files."},
	{"write", "Create or overwrite local files on disk."},
}

func isBuiltinTool(name string) bool {
	switch name {
	case "bash", "read", "edit", "write":
		return true
	}
	return false
}

// navb is the round previous / next button of the turn bar.
func navb(key, label string, icon *ui.SVG, disabled bool) ui.Element {
	st := style.Of(
		style.Width(28), style.Height(28), style.Radius(14),
		style.Background(theme.SurfaceContainer),
	)
	if disabled {
		st = style.Of(st, style.Opacity(0.35))
	} else {
		st = style.Of(
			st,
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(theme.SecContainer)),
			style.Pressed(style.Scale(0.92)),
			snapMotion(),
		)
	}
	b := ui.Box().Key(key).Group().Style(st).Label(label).Tooltip(label).Role(ui.RoleButton).Disabled(disabled)
	return b.Children(func() {
		icSt := style.Of(style.FontSize(12), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
		if !disabled {
			icSt = style.Of(icSt, style.GroupHover(style.TextColor(theme.OnSecContainer)))
		}
		ui.Icon(icon).Style(icSt)
	})
}

// liveDot marks a turn still running: a quiet ink dot breathing by its
// shadow (no scale, no hue) and the word.
func (s *Shell) liveDot() {
	ui.Row().Key("live").Style(style.Gap(5), style.Align(style.Center)).Children(func() {
		dot := ui.Box().Key("dot").Style(
			style.Width(7), style.Height(7), style.Radius(3.5), style.Background(theme.Ink2), style.NoShrink(true),
		)
		s.breatheDraw(dot, 7, theme.Ink2)
		ui.Text("live").Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
	})
}

func (f *fragment) traceView() {
	c := ui.Current()
	s := f.s
	t := s.shownTurn()
	if t == nil {
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(10), style.Padding(26, 10)).Children(func() {
			theme.Mark(18, false, c.Now())
			ui.Text("Send a message. Every hook, thought and tool call shows up here as it happens.").Style(style.TextColor(theme.Ink3), style.TextAlign(style.Center))
			btnEl("Browse tools & hooks →", btnPrimary, true).Key("trace-browse-empty").OnClick(func() {
				f.visit("builtin:tools")
			})
		})
		return
	}
	idx := -1
	for i, x := range s.trace.turns {
		if x == t {
			idx = i
		}
	}
	ui.Row().Key("turnbar").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		navb("prev", "Previous turn", iconBack, idx <= 0).OnClick(func() {
			if idx > 0 {
				s.trace.shown = s.trace.turns[idx-1].id
				s.invalidate()
			}
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
			ui.Textf("Turn %d", t.n).Style(style.FontSize(12), style.FontWeight(600))
			ui.Text("“"+oneLine(t.prompt, 80)+"”").Style(style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true))
		})
		if !t.done {
			s.liveDot()
		} else {
			ui.Text(fmtDur(t.total)).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
		}
		navb("next", "Next turn", iconNext, idx < 0 || idx >= len(s.trace.turns)-1).OnClick(func() {
			if idx >= 0 && idx < len(s.trace.turns)-1 {
				s.trace.shown = s.trace.turns[idx+1].id
				s.invalidate()
			}
		})
	})
	if !t.done {
		cancel := c.After(100*time.Millisecond, func() { s.invalidate() })
		ui.OnCleanup(cancel)
	}
	if u := s.sessionUsage(); u.Input+u.CacheRead+u.Output > 0 {
		pct, ok := u.LastCacheHitRate()
		cumPct, cumOK := u.CacheHitRate()
		ui.Row().Key("cache-strip").Style(style.Padding(6, 10), style.Radius(12), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line), style.Gap(8), style.Align(style.Center)).Children(func() {
			if ok {
				bg, fg := theme.Paper, theme.Ink2
				if pct >= 50 {
					bg, fg = theme.OkBg, theme.OkFg
				}
				statusPill(fmt.Sprintf("Cache %d%%", pct), bg, fg)
			}
			if u.LastColdStart {
				statusPill(s.tr("冷启动/TTL重热", "Cold / TTL"), theme.Paper, theme.Ink2)
			}
			detail := fmt.Sprintf("%s cached · %s miss · %s out",
				fmtShortTokens(u.CacheRead), fmtShortTokens(u.Input), fmtShortTokens(u.Output))
			if cumOK && u.LastInput+u.LastCacheRead > 0 {
				detail = fmt.Sprintf(s.tr("累计 %d%% · %s", "Avg %d%% · %s"), cumPct, detail)
			}
			fine(detail).Style(style.Grow(1), style.SingleLine(true))
		})
	}
	ui.ScrollView().Key("tl").Style(style.Grow(1)).Children(func() {
		ui.Column().Children(func() {
			for i, e := range t.events {
				f.evRow(t, e, i == 0, i == len(t.events)-1)
			}
		})
	})
	ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
		btnEl("Tools & hooks →", btnPrimary, true).Key("trace-browse").OnClick(func() {
			f.visit("builtin:tools")
		})
		fine("Click a step for details")
	})
}

// evRow is one step: a dot on the line, its type, its name, how long.
func (f *fragment) evRow(t *traceTurn, e *traceEvent, first, last bool) {
	s := f.s
	sel := s.trace.detail.turn == t.id && s.trace.detail.ev == e.id && s.frags.byID("builtin:detail") != nil
	rowSt := style.Of(
		style.Gap(8), style.Padding(7, 8, 7, 4), style.Margin(0, -4), style.Radius(12),
		style.Align(style.Start), style.Cursor(style.CursorPointer),
	)
	if sel {
		rowSt = style.Of(rowSt, style.Background(theme.SecContainer))
	} else {
		rowSt = style.Of(rowSt, style.Hover(style.Background(theme.SurfaceLow), style.X(2)))
	}
	r := ui.Row().Key(e.id).Style(rowSt).Label(e.name).Role(ui.RoleButton)
	s.enter(r, fmt.Sprint("f:", f.inst, ":ev:", e.id), poseEvIn, style.Transform{}, curve(curveCalm, 340))
	r.Children(func() {
		// the line and the dot
		ui.Box().Key("rail").Style(style.Width(22), style.AlignSelf(style.Stretch)).Children(func() {
			lineSt := style.Of(style.Position(style.Absolute), style.Left(10), style.Width(2), style.Background(theme.Line))
			switch {
			case first && last:
				lineSt = style.Of(lineSt, style.Height(0))
			case first:
				lineSt = style.Of(lineSt, style.Top(14), style.Bottom(-7))
			case last:
				lineSt = style.Of(lineSt, style.Top(-7), style.Height(21))
			default:
				lineSt = style.Of(lineSt, style.Top(-7), style.Bottom(-7))
			}
			ui.Box().Key("line").Style(lineSt)
			// A dot on the line, with a paper ring that cuts the line.
			// Positioned absolutely after line so it always paints on top.
			dotBg := traceDotColor(e)
			dotSt := style.Of(
				style.Position(style.Absolute), style.Left(4), style.Top(2),
				style.Width(14), style.Height(14), style.Radius(7),
				style.Background(dotBg),
				style.BorderWidth(2), style.BorderColor(theme.SurfaceLowest),
			)
			if e.kind == evHook {
				dotSt = style.Of(dotSt, style.Left(5.5), style.Top(4), style.Width(11), style.Height(11), style.Radius(2), style.Rotate(45))
			}
			if e.status == stWait {
				dotSt = style.Of(dotSt, style.Background(theme.SurfaceLowest), style.BorderWidth(2.5), style.BorderColor(dotBg))
			}
			dot := ui.Box().Key("dot").Style(dotSt)
			if e.status == stRun {
				s.breatheDraw(dot, 10, dotBg)
			}
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
			phaseCol := theme.Ink3
			if e.status == stErr {
				phaseCol = theme.TomatoD
			}
			ui.Text(tracePhase(e)).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(phaseCol))
			name := e.name
			if e.kind == evTool {
				name += "()"
			}
			ui.Text(name).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.SingleLine(true))
			if e.kind == evThink && strings.TrimSpace(e.text) != "" {
				ui.Text(oneLine(e.text, 220)).Style(style.FontSize(12), style.Italic(true), style.TextColor(theme.Ink2), style.LineHeight(1.45), style.Margin(2, 0, 0, 0))
			}
		})
		dur := fmtDur(e.dur)
		col := theme.Ink3
		switch e.status {
		case stRun:
			dur, col = "running", theme.Ink2
		case stWait:
			dur, col = "waiting", theme.Ink2
		case stErr:
			col = theme.TomatoD
		}
		durSt := style.Of(style.Font(mono), style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(col), style.Padding(12, 0, 0, 0))
		if e.status == stRun || e.status == stWait {
			durSt = style.Of(durSt, style.FontWeight(500))
		}
		ui.Text(dur).Style(durSt)
	}).OnClick(func() {
		s.openDetail(traceRef{turn: t.id, ev: e.id})
	})
}

// toolsView lists every MCP tool, built-in tool, and hook, with how often each ran.
func (f *fragment) toolsView() {
	s := f.s
	groups := []struct{ name, prefix string }{
		{"MCP tools · UI · server “lite”", ""}, {"MCP tools · Todos", "todo_"}, {"MCP tools · Notes", "note_"},
		{"MCP tools · Reminders", "reminder_"}, {"MCP tools · Timers", "timer_"}, {"MCP tools · Snippets", "snippet_"},
	}
	all := mcpserver.Tools()
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(10)).Children(func() {
			for _, g := range groups {
				var rows []mcpserver.ToolInfo
				for _, t := range all {
					app := toolApp(t.Name)
					if (g.prefix == "" && app == "") || (g.prefix != "" && strings.HasPrefix(t.Name, g.prefix)) {
						rows = append(rows, t)
					}
				}
				if len(rows) == 0 {
					continue
				}
				lab(g.name)
				ui.Column().Key(g.name).Style(style.Gap(2)).Children(func() {
					for _, t := range rows {
						t := t
						tone := theme.ToneFor(toolApp(t.Name))
						if toolApp(t.Name) == "" {
							tone = theme.Tone{Fill: theme.Lilac}
						}
						f.lrow(t.Name, tone.Fill, false, t.Name, t.Confirm, firstSentence(t.Desc), s.trace.counts[t.Name]).OnClick(func() {
							s.openDetail(traceRef{tool: t.Name})
						})
					}
				})
			}
			lab("Built-in tools · Local shell & files")
			ui.Column().Key("builtin-tools").Style(style.Gap(2)).Children(func() {
				for _, bt := range builtinToolInfo {
					bt := bt
					f.lrow("builtin:"+bt.name, theme.Seed(theme.SeedIris).Primary, false, bt.name, false, bt.desc, s.trace.counts[bt.name]).OnClick(func() {
						s.openDetail(traceRef{tool: bt.name})
					})
				}
			})
			lab("Hooks · run by Agent Lite")
			ui.Column().Key("hooks").Style(style.Gap(2)).Children(func() {
				for _, h := range hooks {
					h := h
					f.lrow(h.name, theme.Hook, true, h.name, false, h.desc, s.trace.counts[h.name]).OnClick(func() {
						s.openDetail(traceRef{hook: h.name})
					})
				}
			})
		})
	})
}

func firstSentence(s string) string {
	if i := strings.Index(s, ". "); i > 0 {
		return s[:i+1]
	}
	return s
}

// lrow is a row of Tools & hooks.
func (f *fragment) lrow(key string, dot style.Color, hook bool, name string, confirm bool, desc string, n int) ui.Element {
	r := ui.Row().Key(key).Style(
		style.Gap(9), style.Padding(7, 8), style.Margin(0, -6), style.Radius(12),
		style.Align(style.Center), style.Cursor(style.CursorPointer),
		style.Hover(style.Background(theme.Paper2), style.X(3)),
	).Label(name).Role(ui.RoleButton)
	f.s.enter(r, "f:"+f.inst+":l:"+key, poseDealIn, style.Transform{}, curve(curveSpring, 500))
	return r.Children(func() {
		dotSt := style.Of(style.Width(10), style.Height(10), style.Radius(3), style.Background(dot))
		if hook {
			dotSt = style.Of(style.Width(8), style.Height(8), style.Radius(1.5), style.Background(dot), style.Rotate(45))
		}
		ui.Box().Style(dotSt)
		ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
				ui.Text(name).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.SingleLine(true), style.Shrink(1))
				if confirm {
					ui.Text("CONFIRM").Style(style.FontSize(10), style.FontWeight(600), style.LetterSpacing(0.4), style.TextColor(theme.White), style.Background(theme.TomatoD), style.Radius(5), style.Padding(0, 5))
				}
			})
			ui.Text(desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.MaxLines(2))
		})
		slate := theme.Seed(theme.SeedSlate)
		cntSt := style.Of(style.Font(mono), style.FontSize(11), style.Background(theme.SurfaceContainer), style.TextColor(theme.Ink2), style.Radius(999), style.Padding(1, 8), style.MinWidth(12), style.TextAlign(style.Center))
		if n > 0 {
			cntSt = style.Of(cntSt, style.Background(slate.Container), style.TextColor(slate.OnContainer))
		}
		ui.Text(fmt.Sprint(n)).Style(cntSt)
	})
}

// detailView is one step, tool or hook.
func (f *fragment) detailView() {
	c := ui.Current()
	s := f.s
	r := s.trace.detail
	kv := func(rows [][2]string, pill func()) {
		ui.Column().Key("kv").Style(style.Gap(4)).Children(func() {
			if pill != nil {
				ui.Row().Key("status").Style(style.Gap(12)).Children(func() {
					ui.Text("Status").Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Width(52))
					pill()
				})
			}
			for i, p := range rows {
				ui.Row().Key(i).Style(style.Gap(12)).Children(func() {
					ui.Text(p[0]).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Width(52))
					ui.Text(p[1]).Style(style.Font(mono), style.FontSize(11.5), style.Grow(1)).Selectable()
				})
			}
		})
	}
	code := func(label, body string) {
		if body == "" {
			return
		}
		lab(label)
		ui.Text(body).Key(label).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.Background(theme.SurfaceLow), style.TextColor(theme.Ink), style.Radius(12), style.Padding(10, 12), style.MaxLines(40)).Selectable()
	}
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(10)).Children(func() {
			switch {
			case r.tool != "":
				kind := "MCP tool"
				fullName := "mcp__lite__" + r.tool
				desc := ""
				if isBuiltinTool(r.tool) {
					kind = "Built-in tool"
					fullName = r.tool
					for _, bt := range builtinToolInfo {
						if bt.name == r.tool {
							desc = bt.desc
						}
					}
				} else {
					for _, t := range mcpserver.Tools() {
						if t.Name == r.tool {
							desc = t.Desc
							if t.Confirm {
								kind += " · destructive"
							}
						}
					}
				}
				kv([][2]string{{"Kind", kind}, {"Name", fullName}, {"Calls", fmt.Sprint(s.trace.counts[r.tool])}},
					func() { statusPill("Registered", theme.OkBg, theme.OkFg) })
				ui.Text(desc).Style(style.LineHeight(1.45))
				if last := s.lastCall(r.tool); last.ev != 0 {
					btnEl("Open last call →", btnPrimary, true).Key("detail-last-tool").OnClick(func() {
						s.trace.detail = last
						s.invalidate()
					})
				}
			case r.hook != "":
				desc := ""
				for _, h := range hooks {
					if h.name == r.hook {
						desc = h.desc
					}
				}
				kv([][2]string{{"Kind", "Host hook"}, {"Name", r.hook}, {"Calls", fmt.Sprint(s.trace.counts[r.hook])}},
					func() { statusPill("Active", theme.OkBg, theme.OkFg) })
				ui.Text(desc).Style(style.LineHeight(1.45))
				if last := s.lastCall(r.hook); last.ev != 0 {
					btnEl("Open last call →", btnPrimary, true).Key("detail-last-hook").OnClick(func() {
						s.trace.detail = last
						s.invalidate()
					})
				}
			default:
				e := s.findEv(r)
				if e == nil {
					fine("That step is no longer in the trace.")
					return
				}
				if e.status == stRun || e.status == stWait {
					cancel := c.After(200*time.Millisecond, func() { s.invalidate() })
					ui.OnCleanup(cancel)
				}
				kinds := map[traceKind]string{evHook: "Hook", evThink: "Thinking", evTool: "MCP tool call", evText: "Assistant text", evSettle: "Turn end"}
				kindLabel := kinds[e.kind]
				full := e.name
				if e.kind == evTool {
					if isBuiltinTool(e.name) {
						kindLabel = "Built-in tool call"
					} else {
						full = "mcp__lite__" + e.name
					}
				}
				rows := [][2]string{{"Kind", kindLabel}, {"Name", full}}
				if e.status != stRun && e.status != stWait {
					rows = append(rows, [2]string{"Time", fmtDur(e.dur)})
				}
				kv(rows, func() {
					switch e.status {
					case stOK:
						statusPill("OK", theme.OkBg, theme.OkFg)
					case stRun:
						statusPill("Running", theme.RunBg, theme.RunFg)
					case stWait:
						statusPill("Waiting for user", theme.WaitBg, theme.WaitFg)
					case stErr:
						statusPill("Failed", theme.ErrBg, theme.ErrFg)
					}
				})
				if e.kind == evThink {
					lab("Thought")
					ui.Text(strings.TrimSpace(e.text)).Style(style.Italic(true), style.LineHeight(1.55), style.Background(theme.SurfaceLow), style.TextColor(theme.Ink2), style.Radius(12), style.Padding(10, 12)).Selectable()
				}
				if e.kind == evText {
					lab("Text")
					ui.Text(strings.TrimSpace(e.text)).Style(style.LineHeight(1.55)).Selectable()
				}
				code("Arguments", e.args)
				code("Result", e.result)
				if e.diff != nil {
					tone := evTone(e)
					ui.Row().Key("diffbtn").Style(
						style.Justify(style.Center), style.Align(style.Center),
						style.MinHeight(40), style.Radius(14), style.Background(tone.Fill),
						style.Cursor(style.CursorPointer),
						style.Hover(style.Y(-2), style.Rotate(-0.6)),
						style.Pressed(style.Scale(0.94)),
						ui.Animate(&ui.Transition{Pose: true, Animation: curve(curveSpring, 450)}),
					).Label("Compare before / after").Children(func() {
						ui.Text("Compare before / after →").Style(style.FontWeight(600), style.TextColor(tone.On))
					}).OnClick(func() {
						s.openDiff(r)
					})
				}
			}
		})
	})
}

// lastCall is the newest step that ran a tool or hook.
func (s *Shell) lastCall(name string) traceRef {
	for i := len(s.trace.turns) - 1; i >= 0; i-- {
		t := s.trace.turns[i]
		for j := len(t.events) - 1; j >= 0; j-- {
			if t.events[j].name == name {
				return traceRef{turn: t.id, ev: t.events[j].id}
			}
		}
	}
	return traceRef{}
}

// diffView compares the snapshots around a tool.
func (f *fragment) diffView() {
	s := f.s
	e := s.findEv(s.trace.diff)
	if e == nil || e.diff == nil {
		fine("Nothing to compare.")
		return
	}
	d := e.diff
	after := map[string]string{}
	for _, r := range d.after {
		after[r.id] = r.text
	}
	before := map[string]string{}
	for _, r := range d.before {
		before[r.id] = r.text
	}
	rm, ad, ch := 0, 0, 0
	for _, r := range d.before {
		a, ok := after[r.id]
		switch {
		case !ok:
			rm++
		case a != r.text:
			ch++
		}
	}
	for _, r := range d.after {
		if _, ok := before[r.id]; !ok {
			ad++
		}
	}
	ui.Row().Style(style.Gap(6)).Children(func() {
		statusPill(fmt.Sprintf("− %d removed", rm), theme.ErrBg, theme.ErrFg)
		statusPill(fmt.Sprintf("+ %d added", ad), theme.OkBg, theme.OkFg)
		if ch > 0 {
			statusPill(fmt.Sprintf("~ %d changed", ch), theme.WaitBg, theme.WaitFg)
		}
	})
	drow := func(key, text, kind string, i int) {
		st := style.Of(style.FontSize(12), style.Radius(8), style.Padding(5, 8), style.Background(theme.White), style.BorderWidth(1), style.BorderColor(theme.Line))
		switch kind {
		case "rm":
			st = style.Of(st, style.Background(theme.ErrBg), style.TextColor(theme.ErrFg), style.Strikethrough(true), style.BorderWidth(0), style.BorderColor(style.Transparent))
		case "add":
			st = style.Of(st, style.Background(theme.OkBg), style.TextColor(theme.OkFg), style.FontWeight(600), style.BorderWidth(0), style.BorderColor(style.Transparent))
		case "chg":
			st = style.Of(st, style.Background(theme.WaitBg), style.TextColor(theme.WaitFg), style.BorderWidth(0), style.BorderColor(style.Transparent))
		}
		t := ui.Text(text).Key(key).Style(st)
		s.enter(t, "f:"+f.inst+":d:"+key, poseDealIn, style.Transform{}, stagger(curve(curveSpring, 450), 0, 50*time.Millisecond, min(i, 8)))
	}
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Row().Style(style.Gap(10), style.Align(style.Start)).Children(func() {
			ui.Column().Key("b").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(4)).Children(func() {
				lab("Before").Style(style.Margin(0, 0, 2, 0))
				for i, r := range d.before {
					kind := ""
					if a, ok := after[r.id]; !ok {
						kind = "rm"
					} else if a != r.text {
						kind = "chg"
					}
					drow("b"+r.id, r.text, kind, i)
				}
			})
			ui.Column().Key("a").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(4)).Children(func() {
				lab("After").Style(style.Margin(0, 0, 2, 0))
				for i, r := range d.after {
					kind := ""
					if b, ok := before[r.id]; !ok {
						kind = "add"
					} else if b != r.text {
						kind = "chg"
					}
					drow("a"+r.id, r.text, kind, i)
				}
			})
		})
	})
	toolFull := e.name
	if !isBuiltinTool(e.name) {
		toolFull = "mcp__lite__" + e.name
	}
	fine("Snapshot of “" + d.scope + "” taken right before and right after " + toolFull + ".")
}
