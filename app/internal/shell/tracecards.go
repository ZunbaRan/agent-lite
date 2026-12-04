package shell

import (
	"fmt"
	"strings"
	"time"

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

var evTypeLabel = map[traceKind]string{evHook: "HOOK", evThink: "THINK", evTool: "TOOL CALL", evText: "REPLY", evSettle: "DONE"}

// navb is the round previous / next button of the turn bar.
func navb(c *ui.Context, key, label string, icon *ui.SVG, disabled bool) bool {
	b := ui.Box(c.Key(key)).Size(28, 28).Radius(14).Background(theme.Paper2).Label(label).Tooltip(label)
	fg := theme.Ink
	switch {
	case disabled:
		b.Opacity(0.35)
	case b.Hovered():
		b.Background(theme.Ink).Cursor(ui.CursorPointer)
		fg = theme.White
	default:
		b.Cursor(ui.CursorPointer)
	}
	if !disabled && b.Pressed() {
		b.AnimatePose(ui.Pose{Scale: 0.85}, snap)
	} else {
		b.AnimatePose(ui.Pose{}, snap)
	}
	return b.Children(func() { ui.Icon(c, icon).FontSize(12).TextColor(fg).Margin(ui.Auto) }).Clicked() && !disabled
}

// liveDot is the prototype's pulsing "LIVE".
func liveDot(c *ui.Context, color ui.Color) {
	ui.Row(c.Key("live")).Gap(5).AlignItems(ui.Center).Children(func() {
		d := ui.Box(c.Key("dot")).Size(7, 7).Radius(3.5).Background(color)
		k := d.Loop("livep", time.Second, ui.Bounce(ui.EaseInOut))
		d.Scale(1-0.5*k, 1-0.5*k).Opacity(1 - 0.5*k)
		ui.Text(c, "LIVE").FontSize(11).FontWeight(700).TextColor(theme.TomatoD)
	})
}

func (f *fragment) traceView(c *ui.Context) {
	s := f.s
	t := s.shownTurn()
	if t == nil {
		ui.Column(c).Grow(1).AlignItems(ui.Center).Justify(ui.Center).Gap(10).Padding(26, 10).Children(func() {
			theme.Mark(c, 18, false, c.Now())
			ui.Text(c, "Send a message. Every hook, thought and tool call shows up here as it happens.").TextColor(theme.Ink3).TextAlign(ui.Center)
			if btnEl(c, "Browse tools & hooks →", btnPrimary, true).Clicked() {
				s.openFragment("builtin:tools", nil, "user")
			}
		})
		return
	}
	idx := -1
	for i, x := range s.trace.turns {
		if x == t {
			idx = i
		}
	}
	ui.Row(c.Key("turnbar")).Gap(6).AlignItems(ui.Center).Children(func() {
		if navb(c, "prev", "Previous turn", iconBack, idx <= 0) {
			s.trace.shown = s.trace.turns[idx-1].id
		}
		ui.Column(c).Grow(1).MinWidth(0).Children(func() {
			ui.Text(c, fmt.Sprintf("Turn %d", t.n)).FontSize(12).FontWeight(700)
			ui.Text(c, "“"+oneLine(t.prompt, 80)+"”").FontSize(12).TextColor(theme.Ink3).SingleLine()
		})
		if !t.done {
			liveDot(c, theme.Tomato)
		} else {
			ui.Text(c, fmtDur(t.total)).Font(mono).FontSize(11.5).TextColor(theme.Ink3)
		}
		if navb(c, "next", "Next turn", iconNext, idx < 0 || idx >= len(s.trace.turns)-1) {
			s.trace.shown = s.trace.turns[idx+1].id
		}
	})
	if !t.done {
		c.After(100 * time.Millisecond)
	}
	if u := s.sessionUsage(); u.Input+u.CacheRead+u.Output > 0 {
		pct, ok := u.CacheHitRate()
		ui.Row(c.Key("cache-strip")).Padding(6, 10).Radius(12).Background(theme.Paper2).Border(1, theme.Line).Gap(8).AlignItems(ui.Center).Children(func() {
			if ok {
				bg, fg := theme.Paper, theme.Ink2
				if pct >= 50 {
					bg, fg = theme.OkBg, theme.OkFg
				}
				statusPill(c, fmt.Sprintf("Cache %d%%", pct), bg, fg)
			}
			fine(c, fmt.Sprintf("%s cached · %s miss · %s out",
				fmtShortTokens(u.CacheRead), fmtShortTokens(u.Input), fmtShortTokens(u.Output))).Grow(1).SingleLine()
		})
	}
	ui.Scroll(c.Key("tl")).Grow(1).Children(func() {
		ui.Column(c).Children(func() {
			for i, e := range t.events {
				f.evRow(c, t, e, i == 0, i == len(t.events)-1)
			}
		})
	})
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		if btnEl(c, "Tools & hooks →", btnPrimary, true).Clicked() {
			s.openFragment("builtin:tools", nil, "user")
		}
		fine(c, "Click a step for details")
	})
}

// evRow is one step: a dot on the line, its type, its name, how long.
func (f *fragment) evRow(c *ui.Context, t *traceTurn, e *traceEvent, first, last bool) {
	s := f.s
	tone := evTone(e)
	sel := s.trace.detail.turn == t.id && s.trace.detail.ev == e.id && s.frags.byID("builtin:detail") != nil
	r := ui.Row(c.Key(e.id)).Gap(8).Padding(7, 8, 7, 4).Margin(0, -4).Radius(12).AlignItems(ui.Start).Cursor(ui.CursorPointer).
		Label(e.name).Role(ui.RoleButton)
	to := ui.Pose{}
	switch {
	case sel:
		r.Background(theme.White).Border(1.5, tone.Fill)
	case r.Hovered():
		r.Background(theme.Paper2)
		to = ui.Pose{X: 3}
	}
	s.enter(c, r, fmt.Sprint("f:", f.inst, ":ev:", e.id), poseEvIn, to, curve(curveSpring, 600))
	if r.Children(func() {
		// the line and the dot
		ui.Box(c.Key("rail")).Width(22).AlignSelf(ui.Stretch).Children(func() {
			line := ui.Box(c.Key("line")).Absolute().Left(10).Width(2).Background(theme.Line)
			switch {
			case first && last:
				line.Height(0)
			case first:
				line.Top(14).Bottom(-7)
			case last:
				line.Top(-7).Height(21)
			default:
				line.Top(-7).Bottom(-7)
			}
			// A dot on the line, with a paper ring that cuts the line.
			// Positioned absolutely after line so it always paints on top.
			d := ui.Box(c.Key("dot")).Absolute().Left(4).Top(2).Size(14, 14).Radius(7).Background(tone.Fill).Shadow(0, 0, 0, 3, theme.Paper)
			if e.kind == evHook {
				d.Left(5.5).Top(4).Size(11, 11).Radius(2).Rotate(45)
			}
			switch e.status {
			case stRun:
				k := d.Loop("evrun", 900*time.Millisecond, ui.Bounce(ui.EaseInOut))
				d.Shadow(0, 0, 0, 3+4*k, tone.Fill.Alpha(0.35))
			case stWait:
				w := float32(3)
				if (time.Now().UnixMilli()/600)%2 == 1 {
					w = 7
				}
				d.Background(theme.Paper).InsetShadow(0, 0, 0, w, tone.Fill)
				c.After(200 * time.Millisecond)
			case stErr:
				if e.kind != evSettle {
					d.Background(theme.TomatoD)
				}
			}
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			typ := evTypeLabel[e.kind]
			if e.kind == evSettle && e.status == stErr {
				typ = "STOPPED"
			}
			ui.Text(c, typ).Font(mono).FontSize(9.5).FontWeight(700).LetterSpacing(0.76).TextColor(theme.Ink3)
			name := e.name
			if e.kind == evTool {
				name += "()"
			}
			ui.Text(c, name).Font(mono).FontSize(12).FontWeight(600).SingleLine()
			if e.kind == evThink && strings.TrimSpace(e.text) != "" {
				ui.Text(c, oneLine(e.text, 220)).FontSize(12).Italic().TextColor(theme.Ink2).LineHeight(1.45).Margin(2, 0, 0, 0)
			}
		})
		dur := fmtDur(e.dur)
		col := theme.Ink3
		switch e.status {
		case stRun:
			dur, col = "running", theme.TomatoD
		case stWait:
			dur, col = "waiting", theme.TomatoD
		}
		dt := ui.Text(c, dur).Font(mono).FontSize(10.5).TextColor(col).Padding(12, 0, 0, 0)
		if e.status == stRun || e.status == stWait {
			dt.FontWeight(700)
		}
	}).Clicked() {
		s.openDetail(traceRef{turn: t.id, ev: e.id})
	}
}

// toolsView lists every MCP tool and hook, with how often each ran.
func (f *fragment) toolsView(c *ui.Context) {
	s := f.s
	groups := []struct{ name, prefix string }{
		{"MCP tools · UI · server “lite”", ""}, {"MCP tools · Todos", "todo_"}, {"MCP tools · Notes", "note_"},
		{"MCP tools · Reminders", "reminder_"}, {"MCP tools · Timers", "timer_"}, {"MCP tools · Snippets", "snippet_"},
	}
	all := mcpserver.Tools()
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(10).Children(func() {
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
				lab(c, g.name)
				ui.Column(c.Key(g.name)).Gap(2).Children(func() {
					for _, t := range rows {
						t := t
						tone := theme.ToneFor(toolApp(t.Name))
						if toolApp(t.Name) == "" {
							tone = theme.Tone{Fill: theme.Lilac}
						}
						if f.lrow(c, t.Name, tone.Fill, false, t.Name, t.Confirm, firstSentence(t.Desc), s.trace.counts[t.Name]) {
							s.openDetail(traceRef{tool: t.Name})
						}
					}
				})
			}
			lab(c, "Hooks · run by Agent Lite")
			ui.Column(c.Key("hooks")).Gap(2).Children(func() {
				for _, h := range hooks {
					h := h
					if f.lrow(c, h.name, theme.Hook, true, h.name, false, h.desc, s.trace.counts[h.name]) {
						s.openDetail(traceRef{hook: h.name})
					}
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
func (f *fragment) lrow(c *ui.Context, key string, dot ui.Color, hook bool, name string, confirm bool, desc string, n int) bool {
	r := ui.Row(c.Key(key)).Gap(9).Padding(7, 8).Margin(0, -6).Radius(12).AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(name).Role(ui.RoleButton)
	to := ui.Pose{}
	if r.Hovered() {
		r.Background(theme.Paper2)
		to = ui.Pose{X: 3}
	}
	f.s.enter(c, r, "f:"+f.inst+":l:"+key, poseDealIn, to, curve(curveSpring, 500))
	return r.Children(func() {
		d := ui.Box(c).Size(10, 10).Radius(3).Background(dot)
		if hook {
			d.Size(8, 8).Radius(1.5).Rotate(45)
		}
		ui.Column(c).Grow(1).MinWidth(0).Children(func() {
			ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
				ui.Text(c, name).Font(mono).FontSize(12).FontWeight(600).SingleLine().Shrink(1)
				if confirm {
					ui.Text(c, "CONFIRM").FontSize(10).FontWeight(800).LetterSpacing(0.4).TextColor(theme.White).Background(theme.TomatoD).Radius(5).Padding(0, 5)
				}
			})
			ui.Text(c, desc).FontSize(11.5).TextColor(theme.Ink3).MaxLines(2)
		})
		cnt := ui.Text(c, fmt.Sprint(n)).Font(mono).FontSize(11).Background(theme.Paper2).Radius(999).Padding(1, 8).MinWidth(12).TextAlign(ui.Center)
		if n > 0 {
			cnt.Background(theme.Ink).TextColor(theme.White)
		}
	}).Clicked()
}

// detailView is one step, tool or hook.
func (f *fragment) detailView(c *ui.Context) {
	s := f.s
	r := s.trace.detail
	kv := func(rows [][2]string, pill func()) {
		ui.Column(c.Key("kv")).Gap(4).Children(func() {
			if pill != nil {
				ui.Row(c.Key("status")).Gap(12).Children(func() {
					ui.Text(c, "Status").FontSize(12).TextColor(theme.Ink3).Width(52)
					pill()
				})
			}
			for i, p := range rows {
				ui.Row(c.Key(i)).Gap(12).Children(func() {
					ui.Text(c, p[0]).FontSize(12).TextColor(theme.Ink3).Width(52)
					ui.Text(c, p[1]).Font(mono).FontSize(11.5).Grow(1).Selectable()
				})
			}
		})
	}
	code := func(label, body string) {
		if body == "" {
			return
		}
		lab(c, label)
		ui.Text(c.Key(label), body).Font(mono).FontSize(11.5).LineHeight(1.55).Background(theme.Ink).TextColor(ui.Hex("#EDE9F5")).
			Radius(12).Padding(10, 12).Selectable().MaxLines(40)
	}
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Gap(10).Children(func() {
			switch {
			case r.tool != "":
				var info mcpserver.ToolInfo
				for _, t := range mcpserver.Tools() {
					if t.Name == r.tool {
						info = t
					}
				}
				kind := "MCP tool"
				if info.Confirm {
					kind += " · destructive"
				}
				kv([][2]string{{"Kind", kind}, {"Name", "mcp__lite__" + r.tool}, {"Calls", fmt.Sprint(s.trace.counts[r.tool])}},
					func() { statusPill(c, "Registered", theme.OkBg, theme.OkFg) })
				ui.Text(c, info.Desc).LineHeight(1.45)
				if last := s.lastCall(r.tool); last.ev != 0 && btnEl(c, "Open last call →", btnPrimary, true).Clicked() {
					s.trace.detail = last
				}
			case r.hook != "":
				desc := ""
				for _, h := range hooks {
					if h.name == r.hook {
						desc = h.desc
					}
				}
				kv([][2]string{{"Kind", "Host hook"}, {"Name", r.hook}, {"Calls", fmt.Sprint(s.trace.counts[r.hook])}},
					func() { statusPill(c, "Active", theme.OkBg, theme.OkFg) })
				ui.Text(c, desc).LineHeight(1.45)
				if last := s.lastCall(r.hook); last.ev != 0 && btnEl(c, "Open last call →", btnPrimary, true).Clicked() {
					s.trace.detail = last
				}
			default:
				e := s.findEv(r)
				if e == nil {
					fine(c, "That step is no longer in the trace.")
					return
				}
				if e.status == stRun || e.status == stWait {
					c.After(200 * time.Millisecond)
				}
				kinds := map[traceKind]string{evHook: "Hook", evThink: "Thinking", evTool: "MCP tool call", evText: "Assistant text", evSettle: "Turn end"}
				full := e.name
				if e.kind == evTool {
					full = "mcp__lite__" + e.name
				}
				rows := [][2]string{{"Kind", kinds[e.kind]}, {"Name", full}}
				if e.status != stRun && e.status != stWait {
					rows = append(rows, [2]string{"Time", fmtDur(e.dur)})
				}
				kv(rows, func() {
					switch e.status {
					case stOK:
						statusPill(c, "OK", theme.OkBg, theme.OkFg)
					case stRun:
						statusPill(c, "Running", theme.RunBg, theme.RunFg)
					case stWait:
						statusPill(c, "Waiting for user", theme.WaitBg, theme.WaitFg)
					case stErr:
						statusPill(c, "Failed", theme.ErrBg, theme.ErrFg)
					}
				})
				if e.kind == evThink {
					lab(c, "Thought")
					ui.Text(c, strings.TrimSpace(e.text)).Italic().LineHeight(1.55).Background(ui.Hex("#F1ECFF")).TextColor(ui.Hex("#3B2A7A")).Radius(12).Padding(10, 12).Selectable()
				}
				if e.kind == evText {
					lab(c, "Text")
					ui.Text(c, strings.TrimSpace(e.text)).LineHeight(1.55).Selectable()
				}
				code("Arguments", e.args)
				code("Result", e.result)
				if e.diff != nil {
					tone := evTone(e)
					b := ui.Row(c.Key("diffbtn")).Justify(ui.Center).AlignItems(ui.Center).MinHeight(40).Radius(14).Background(tone.Fill).Cursor(ui.CursorPointer).Label("Compare before / after")
					to := ui.Pose{}
					switch {
					case b.Pressed():
						to = ui.Pose{Scale: 0.94}
					case b.Hovered():
						to = ui.Pose{Y: -2, Rotate: -0.6}
					}
					b.AnimatePose(to, curve(curveSpring, 450))
					if b.Children(func() {
						ui.Text(c, "Compare before / after →").FontWeight(700).TextColor(tone.On)
					}).Clicked() {
						s.openDiff(r)
					}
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
func (f *fragment) diffView(c *ui.Context) {
	s := f.s
	e := s.findEv(s.trace.diff)
	if e == nil || e.diff == nil {
		fine(c, "Nothing to compare.")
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
	ui.Row(c).Gap(6).Children(func() {
		statusPill(c, fmt.Sprintf("− %d removed", rm), theme.ErrBg, theme.ErrFg)
		statusPill(c, fmt.Sprintf("+ %d added", ad), theme.OkBg, theme.OkFg)
		if ch > 0 {
			statusPill(c, fmt.Sprintf("~ %d changed", ch), theme.WaitBg, theme.WaitFg)
		}
	})
	drow := func(key, text, kind string, i int) {
		t := ui.Text(c.Key(key), text).FontSize(12).Radius(8).Padding(5, 8).Background(theme.White).Border(1, theme.Line)
		switch kind {
		case "rm":
			t.Background(theme.ErrBg).TextColor(theme.ErrFg).Strikethrough().Border(0, ui.Transparent)
		case "add":
			t.Background(theme.OkBg).TextColor(theme.OkFg).FontWeight(600).Border(0, ui.Transparent)
		case "chg":
			t.Background(theme.WaitBg).TextColor(ui.Hex("#5E4100")).Border(0, ui.Transparent)
		}
		s.enter(c, t, "f:"+f.inst+":d:"+key, poseDealIn, ui.Pose{}, stagger(curve(curveSpring, 450), 0, 50*time.Millisecond, min(i, 8)))
	}
	ui.Scroll(c).Grow(1).Children(func() {
		ui.Row(c).Gap(10).AlignItems(ui.Start).Children(func() {
			ui.Column(c.Key("b")).Grow(1).Basis(0).MinWidth(0).Gap(4).Children(func() {
				lab(c, "Before").Margin(0, 0, 2, 0)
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
			ui.Column(c.Key("a")).Grow(1).Basis(0).MinWidth(0).Gap(4).Children(func() {
				lab(c, "After").Margin(0, 0, 2, 0)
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
	fine(c, "Snapshot of “"+d.scope+"” taken right before and right after mcp__lite__"+e.name+".")
}
