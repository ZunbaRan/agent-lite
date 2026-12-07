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
	"agentlite/internal/card"
	"agentlite/internal/plugindsl"
	"agentlite/internal/sysmgr"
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
		save("card-"+id[:indexColon(id)]+"-"+id[indexColon(id)+1:], ui.NewTester(f.view, float32(w), float32(h)))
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
		save("card-"+id[8:], ui.NewTester(f.view, float32(w), float32(h)))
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

// TestV5Snapshots renders all V5 Phase 1-4 surfaces (Theme 2.0 skins,
// Interactive UI v2 with onevra charts, MCP/Skills/Apps managers, Blueprint
// Board with 3px chrome, horizontal Sidecar, and L2 Quick Ledger) to PNGs.
func TestV5Snapshots(t *testing.T) {
	dir := os.Getenv("AL_SNAP")
	if dir == "" {
		t.Skip("set AL_SNAP to a folder to draw V5 snapshots")
	}
	defer theme.SetSkin(theme.SkinPaper)
	theme.RegisterFonts()
	os.MkdirAll(dir, 0o755)

	save := func(name string, tt *ui.Tester) {
		tt.Frame()
		settle(tt)
		img := tt.Image()
		bg := image.NewRGBA(img.Bounds())
		draw.Draw(bg, bg.Bounds(), &image.Uniform{color.RGBA{0x18, 0x16, 0x1F, 0xFF}}, image.Point{}, draw.Src)
		draw.Draw(bg, bg.Bounds(), img, image.Point{}, draw.Over)
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		_ = png.Encode(f, bg)
		_ = f.Close()
	}

	e := newEnv(t)
	// Seed external MCP, user Skill, L2 Quick Ledger plugin, and notes.
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{
		Name: "agent-browser", Command: "agent-browser", Args: []string{"mcp"},
		Exposure: "codemode", Description: "Vercel AI browser automation",
	})
	_, _ = e.s.skStore.Save("weekly-report", "# Weekly Report\n\n- Summarize Done, Next, and Risks in 3 crisp bullets.")
	tpl := plugindsl.LedgerTemplate()
	_, _ = plugindsl.InstallBundle(e.s.plugins.Dir(), tpl)
	_ = e.s.pb.EnsureSchema(context.Background(), tpl.Schema)
	for _, r := range tpl.SeedRecords["ledger_entries"] {
		_, _ = e.s.pb.Create(context.Background(), "ledger_entries", r)
	}
	e.s.plugins.Reload()
	note, _, _ := e.data.Notes.Add("Agent Lite V5 QA\nChecking Theme 2.0, Blueprint Board 3px chrome, and L2 Quick Ledger.", nil)

	// 1. Interactive UI v2 card in Warm Paper, Dark Ink, and Frosted Glass
	iuiCard := card.Card{
		Title: "Q4 Growth Snapshot",
		Tone:  "blue",
		Blocks: []card.Block{
			{Type: "kpi_grid", KPIs: []card.KPI{
				{Label: "MRR", Value: "$142K", Delta: "+38.4%", Tone: "ok"},
				{Label: "Retention", Value: "94.2%", Delta: "+6.1pp", Tone: "ok"},
				{Label: "L2 Apps", Value: "1,284", Delta: "+52%", Tone: "ok"},
			}},
			{Type: "chart", Chart: &card.ChartSpec{
				Kind:   "bar",
				Labels: []string{"Aug", "Sep", "Oct", "Nov", "Dec"},
				Series: []card.ChartSeries{{Name: "ARR", Values: []float64{78, 84, 109, 142, 168}}},
				Unit:   "K",
				Height: 130,
			}},
			{Type: "simulator", Sim: &card.SimSpec{
				Label: "Q1 Growth", Unit: "%", Min: 10, Max: 80, Step: 5, Default: 38,
				OutputLabel: "Est. ARR", OutputUnit: "K", Formula: "percent", Base: 142, Factor: 12,
			}},
		},
	}
	e.s.showCard(iuiCard)

	theme.SetSkin(theme.SkinPaper)
	save("v5-iui-paper", ui.NewTester(e.s.PanelView, panelW, 680))
	theme.SetSkin(theme.SkinDark)
	save("v5-iui-dark", ui.NewTester(e.s.PanelView, panelW, 680))
	theme.SetSkin(theme.SkinGlass)
	e.s.settings.update(func(x *Settings) { x.Theme = theme.SkinGlass })
	sf := e.s.openFragment("builtin:settings", nil, "user")
	save("v5-settings-glass", ui.NewTester(sf.view, 340, 520))

	theme.SetSkin(theme.SkinPaper)
	e.s.settings.update(func(x *Settings) { x.Theme = theme.SkinPaper })
	// 2. Three built-in Manager cards (MCP / Skills / Apps)
	mf := e.s.openFragment("builtin:mcp", nil, "user")
	save("v5-card-mcp", ui.NewTester(mf.view, 360, 480))
	skf := e.s.openFragment("builtin:skills", nil, "user")
	save("v5-card-skills", ui.NewTester(skf.view, 360, 480))
	af := e.s.openFragment("builtin:apps", nil, "user")
	save("v5-card-apps", ui.NewTester(af.view, 360, 480))

	// 3. Paradigm A: Blueprint Board (System Console) with 3px accent chrome
	e.s.openFragment("todo:list", nil, "user") // decoupled card
	e.s.AssembleBoard("system-console")
	save("v5-board-console", ui.NewTester(e.s.boardView, 940, 740))
	e.s.SplitBoard()

	// 4. Paradigm B: Horizontal Master-Detail Sidecar (Note detail)
	nf := e.s.openFragment("note:list", nil, "user")
	e.s.openSidecar(nf, "note", note.ID)
	save("v5-sidecar-note", ui.NewTester(e.s.sidecarView, sidecarW, sidecarH))
	e.s.closeSidecar()

	// 5. Phase 4: L2 Self-Built App (Quick Ledger)
	lf := e.s.openFragment("ledger:main", nil, "user")
	save("v5-l2-ledger", ui.NewTester(lf.view, 360, 520))

	// 6. V6 Material 3 Expressive redesigned built-in apps (Today, Focus Timer, Todos, Panel suggestions)
	_, _, _ = e.data.Todos.Add(apps.NewTodo{Title: "Ship V6 M3 Expressive native desktop"}, apps.NewTodo{Title: "Verify 7-Seed HCT contrast in Dark mode"})
	_, _, _ = e.data.Reminders.Set("Design review", e.data.Now().Add(45*time.Minute))
	tf := e.s.openFragment("today:brief", nil, "user")
	save("v6-today-paper", ui.NewTester(tf.view, 356, 520))
	tmf := e.s.openFragment("timer:list", nil, "user")
	save("v6-timer-paper", ui.NewTester(tmf.view, 356, 460))
	todof := e.s.openFragment("todo:list", nil, "user")
	save("v6-todos-paper", ui.NewTester(todof.view, 356, 460))

	// Panel with Option B suggestions (clean Iris panel, colored target Clover logos)
	e2 := newEnv(t)
	_, _, _ = e2.data.Todos.Add(apps.NewTodo{Title: "Review V6 native snapshots"})
	save("v6-panel-sugs", ui.NewTester(e2.s.PanelView, panelW, 560))

	// Dark theme check on Today + Quick Ledger
	theme.SetSkin(theme.SkinDark)
	save("v6-today-dark", ui.NewTester(tf.view, 356, 520))
	save("v6-ledger-dark", ui.NewTester(lf.view, 360, 520))
}
