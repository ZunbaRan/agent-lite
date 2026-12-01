package shell

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

// TestSnapshots draws each surface into PNGs under $AL_SNAP, to compare
// with the prototype by eye. It does nothing without AL_SNAP.
func TestSnapshots(t *testing.T) {
	dir := os.Getenv("AL_SNAP")
	if dir == "" {
		t.Skip("set AL_SNAP to a folder to draw the snapshots")
	}
	theme.RegisterFonts()
	os.MkdirAll(dir, 0o755)
	shot := func(name string, tt *ui.Tester) {
		img := tt.Image()
		// Paint over the prototype's desktop color, so transparent
		// windows read as they do on screen.
		bg := image.NewRGBA(img.Bounds())
		draw.Draw(bg, bg.Bounds(), &image.Uniform{color.RGBA{0x1D, 0x1B, 0x22, 0xFF}}, image.Point{}, draw.Src)
		draw.Draw(bg, bg.Bounds(), img, image.Point{}, draw.Over)
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		png.Encode(f, bg)
		f.Close()
	}
	save := func(name string, tt *ui.Tester) {
		tt.Frame()
		settle(tt)
		shot(name, tt)
	}
	seed := func(e *env) {
		now := *e.now
		at := func(d time.Duration) *time.Time { t := now.Add(d); return &t }
		e.data.Todos.Add(apps.NewTodo{Title: "Send invoice to Lin Studio", Due: at(-26 * time.Hour)})
		e.data.Todos.Add(apps.NewTodo{Title: "Reply to Wang about pricing", Due: at(-3 * time.Hour), DueTime: true})
		e.data.Todos.Add(apps.NewTodo{Title: "Review Q4 roadmap draft", Due: at(3 * time.Hour)})
		e.data.Todos.Add(apps.NewTodo{Title: "Book dentist appointment", Due: at(4 * time.Hour)})
		done, _, _ := e.data.Todos.Add(apps.NewTodo{Title: "Submit expense report", Due: at(1 * time.Hour)})
		e.data.Todos.SetDone([]string{done[0].ID}, true)
		e.data.Notes.Add("Q4 roadmap: open questions\n1. Do we ship the Feishu approvals pilot in Q4 or Q1?\n2. Who owns onboarding copy?", nil)
		e.data.Notes.Add("Lin Studio invoice details\nInvoice #2026-114", nil)
		e.data.Reminders.Set("Stand-up call", now.Add(50*time.Minute))
		e.data.Reminders.Set("Water the plants", now.Add(4*time.Hour))
		e.data.Clips.Add(apps.Captured{Text: "hey team, so basically the launch is gonna slip a bit"})
		e.s.rankChips()
	}
	reply := func(e *env) {
		e.fake.Reply = func(string) []agent.Event {
			return []agent.Event{
				{Kind: agent.ThinkDelta, Text: "Open the Todos window instead of listing everything in text, then offer to plan the day."},
				{Kind: agent.ToolStart, Tool: "open_fragment", ToolID: "a", Args: `{"id":"todo:list","params":{"filter":"today"}}`},
				{Kind: agent.ToolEnd, Tool: "open_fragment", ToolID: "a", Result: "opened f1: 5 open, 2 overdue"},
				{Kind: agent.TextDelta, Text: "You have 4 open for today, 2 of them overdue. I opened the list next to this chat: tick things off there."},
			}
		}
	}

	e := newEnv(t)
	seed(e)
	save("panel-first", ui.NewTester(e.s.PanelView, panelW, panelH))
	save("chips", ui.NewTester(e.s.chipsView, chipsW+2*chipsPad, 130))
	e.s.focusInput = true
	save("panel-sugs", ui.NewTester(e.s.PanelView, panelW, panelH))

	e = newEnv(t)
	seed(e)
	reply(e)
	tt := ui.NewTester(e.s.PanelView, panelW, panelH)
	e.s.send("What do I have to do today?", "typed")
	e.pump(t)
	save("panel-reply", tt)

	e = newEnv(t)
	seed(e)
	e.s.lite.focus = true
	tt = ui.NewTester(e.s.LiteView, liteW+2*litePad, 520)
	save("lite-sugs", tt)
	reply(e)
	e.s.chat.input = "What do I have to do today?"
	e.s.liteSubmit(false)
	e.pump(t)
	e.s.chat.focusIn = false
	save("lite-reply", tt)

	e = newEnv(t)
	seed(e)
	for _, id := range []string{"todo:list", "note:list", "reminder:list", "timer:list", "clip:history", "snippet:list", "today:brief", "builtin:catalog", "builtin:settings"} {
		f := e.s.openFragment(id, nil, "user")
		w, h := cardSize(id)
		save("card-"+id[:indexColon(id)]+"-"+id[indexColon(id)+1:], ui.NewTester(f.view, w, h))
	}
	// The agent at work on the todos.
	todo := e.s.frags.byID("todo:list")
	e.s.trace.turns = append(e.s.trace.turns, &traceTurn{id: 99, n: 1, start: time.Now(), prompt: "Get me ready for stand-up"})
	after := e.s.beforeTool(context.Background(), "todo_add", nil)
	added, _, _ := e.data.Todos.Add(apps.NewTodo{Title: "Chase the vendor", Due: e.now})
	after("ok", false)
	e.s.work["todo"].live = true
	e.s.work["todo"].row = added[0].ID
	tt = ui.NewTester(todo.view, 336, 440)
	tt.Frame()
	tt.Advance(700 * time.Millisecond)
	tt.Frame()
	shot("card-todo-agent", tt)
	e.s.work["todo"].live = false
	e.s.work["todo"].until = time.Time{}
	e.s.trace.turns = nil
	// The trace and its cards.
	reply(e)
	e.s.send("What do I have to do today?", "typed")
	e.pump(t)
	for _, id := range []string{"builtin:trace", "builtin:tools"} {
		f := e.s.openFragment(id, nil, "user")
		w, h := cardSize(id)
		save("card-"+id[8:], ui.NewTester(f.view, w, h))
	}
	tr := e.s.shownTurn()
	e.s.openDetail(traceRef{turn: tr.id, ev: tr.events[1].id})
	f := e.s.frags.byID("builtin:detail")
	save("card-detail", ui.NewTester(f.view, 330, 440))
	tr.events[2].diff = &traceDiff{scope: "Todos", before: []diffRow{{"1", "Submit expense report ✓"}, {"2", "Order printer ink ✓"}, {"3", "Book dentist"}}, after: []diffRow{{"3", "Book dentist"}}}
	e.s.openDiff(traceRef{turn: tr.id, ev: tr.events[2].id})
	f = e.s.frags.byID("builtin:diff")
	save("card-diff", ui.NewTester(f.view, 380, 340))

	save("dock", ui.NewTester(e.s.dockView, 700, dockH+2*dockPad))
	save("ball", ui.NewTester(e.s.ballView, ballWin, ballWin))
	save("petals", ui.NewTester(e.s.petalsView, petalsW, petalsH))
	e.s.openManage()
	save("manage", ui.NewTester(e.s.manageView, 1140, 640))
	e.s.closeManage()
	e.s.stowAll()
	save("shelf", ui.NewTester(e.s.shelfView, 300, 30))
	for _, f := range e.s.frags.open[:3] {
		save("pill-"+f.inst, ui.NewTester(f.view, pillW, pillH))
	}
	e.s.showHint("2 cards made room for Safari")
	e.s.hint.w = 300
	save("hint", ui.NewTester(e.s.hintView, 420, hintH))
}

func indexColon(s string) int {
	for i := range s {
		if s[i] == ':' {
			return i
		}
	}
	return len(s)
}
