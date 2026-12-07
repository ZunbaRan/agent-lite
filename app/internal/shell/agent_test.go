package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
)

// A turn's trace: the hook that added the context, the thinking, the tool
// call with its arguments and result, the reply, the end.
func TestTraceRecordsATurn(t *testing.T) {
	e := newEnv(t)
	e.fake.Reply = func(string) []agent.Event {
		return []agent.Event{
			{Kind: agent.ThinkDelta, Text: "Open the todos."},
			{Kind: agent.ToolStart, Tool: "todo_list", ToolID: "t1", Args: `{"filter":"today"}`},
			{Kind: agent.ToolEnd, Tool: "todo_list", ToolID: "t1", Result: "0 todos (today):"},
			{Kind: agent.TextDelta, Text: "Nothing due today."},
		}
	}
	e.s.send("What do I have to do today?", "typed")
	e.pump(t)
	tr := e.s.shownTurn()
	if tr == nil || !tr.done {
		t.Fatalf("turn %+v", tr)
	}
	var kinds []string
	for _, ev := range tr.events {
		kinds = append(kinds, string(ev.kind)+":"+ev.name+":"+string(ev.status))
	}
	want := "hook:before_prompt:ok think:reasoning:ok tool:todo_list:ok text:assistant message:ok settle:agent_settled:ok"
	if got := strings.Join(kinds, " "); got != want {
		t.Errorf("events\n got %s\nwant %s", got, want)
	}
	if ev := tr.events[2]; !strings.Contains(ev.args, `"filter": "today"`) || ev.result == "" {
		t.Errorf("tool step args %q result %q", ev.args, ev.result)
	}
	// The reply shows a quiet trace icon button (when DeveloperMode is on) that opens Trace.
	e.s.settings.update(func(x *Settings) { x.DeveloperMode = true })
	tt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(tt)
	if !tt.HasText("Open trace for this turn") {
		t.Fatalf("missing trace icon button in %q", tt.Texts())
	}
	if tt.HasText(tr.label()) {
		t.Fatalf("noisy step count %q should be hidden from chat stream", tr.label())
	}
	if err := tt.Click("Open trace for this turn"); err != nil {
		t.Fatal(err)
	}
	f := e.s.frags.byID("builtin:trace")
	if f == nil {
		t.Fatal("trace card not open")
	}
	ft := ui.NewTester(f.view, 330, 470)
	settle(ft)
	for _, s := range []string{"Turn 1", "before_prompt", "todo_list()", "agent_settled"} {
		if !ft.HasText(s) {
			t.Errorf("trace card lacks %q: %q", s, ft.Texts())
		}
	}
	// A step opens its detail.
	if err := ft.Click("todo_list"); err != nil {
		t.Fatal(err)
	}
	d := e.s.frags.byID("builtin:detail")
	if d == nil {
		t.Fatal("detail not open")
	}
	dt := ui.NewTester(d.view, 330, 440)
	settle(dt)
	if !dt.HasText("mcp__lite__todo_list") || !dt.HasText("MCP tool call") {
		t.Errorf("detail %q", dt.Texts())
	}
}

// A tool that writes to an open card: the card shows the agent at work,
// the new row glows, and the trace can compare before and after.
func TestAgentWritesOnTheCard(t *testing.T) {
	e := newEnv(t)
	f := e.s.openFragment("todo:list", nil, "user")
	e.s.trace.turns = append(e.s.trace.turns, &traceTurn{id: 1, n: 1, start: time.Now()})
	after := e.s.beforeTool(context.Background(), "todo_add", nil)
	if w := e.s.working(f); w == nil || w.verb != "adding" || !w.live {
		t.Fatalf("work %+v", w)
	}
	added, _, _ := e.data.Todos.Add(apps.NewTodo{Title: "Chase the vendor"})
	after("added", false)
	if fx := e.s.fx(added[0].ID); fx == nil || fx.kind != "ag" {
		t.Errorf("new row effect %+v", fx)
	}
	d := e.s.trace.pending["todo_add"]
	if d == nil {
		t.Fatal("no before/after for the trace")
	}
	if a, _ := d.changes(); len(a) != 1 || a[0] != added[0].ID {
		t.Errorf("added %v", a)
	}
	// Reading the list flags what is overdue.
	past := e.now.Add(-48 * time.Hour)
	od, _, _ := e.data.Todos.Add(apps.NewTodo{Title: "Send invoice", Due: &past})
	e.s.beforeTool(context.Background(), "todo_list", nil)("", false)
	if fx := e.s.fx(od[0].ID); fx == nil || fx.kind != "flag" {
		t.Errorf("overdue row effect %+v", fx)
	}
	// While stowed, the card counts what changed.
	e.s.stowAll()
	e.s.beforeTool(context.Background(), "todo_add", nil)
	e.data.Todos.Add(apps.NewTodo{Title: "One more"})
	e.s.afterWork("todo", "todo_add", []string{"x"}, nil, false)
	if f.newN != 1 {
		t.Errorf("stowed card new %d", f.newN)
	}
}

// The agent waits while the user's pointer is on the card it would write
// to, and the trace says so.
func TestAgentYieldsToTheUser(t *testing.T) {
	e := newEnv(t)
	f := e.s.openFragment("todo:list", nil, "user")
	e.s.trace.turns = append(e.s.trace.turns, &traceTurn{id: 1, n: 1, start: time.Now()})
	f.hovered = true
	done := make(chan struct{})
	go func() {
		e.s.yield(context.Background(), "todo")
		close(done)
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("wrote under the user's hand")
	default:
	}
	e.s.mainWait(func() { f.hovered = false })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("never resumed")
	}
	tr := e.s.trace.turns[0]
	if len(tr.events) == 0 || tr.events[0].name != "before_tool · yield" || tr.events[0].status != stOK {
		t.Errorf("trace %+v", tr.events)
	}
}

// Manage: drag a card onto another lane and it joins that group.
func TestManageMovesACard(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	clip := e.s.openFragment("clip:history", nil, "user")
	e.s.openManage()
	tt := ui.NewTester(e.s.manageView, 1200, 800)
	settle(tt)
	from, ok := tt.Find("Clipboard")
	if !ok {
		t.Fatalf("no mini card: %q", tt.Texts())
	}
	to, ok := tt.Find("Group Personal")
	if !ok {
		t.Fatal("no Personal lane")
	}
	x, y := from.X+from.W/2, from.Y+from.H/2
	tt.Press(ui.Point{X: x, Y: y}, 0)
	for i := 1; i <= 10; i++ {
		tt.MoveTo(ui.Point{X: x + (to.X+40-x)*float32(i)/10, Y: y + (to.Y+60-y)*float32(i)/10})
		tt.Frame()
	}
	tt.Release(ui.Point{X: to.X + 40, Y: to.Y + 60})
	tt.Frame()
	if g := e.s.groupOf(clip); g != "personal" {
		t.Errorf("clipboard in %q after the drop", g)
	}
	// Renaming a lane renames the group.
	e.s.renameGroup("tools", "Utilities")
	if e.s.groupByID("tools").Name != "Utilities" {
		t.Error("rename")
	}
	if id := e.s.addGroup(); e.s.groupByID(id).Name == "" || len(e.s.groups()) != 4 {
		t.Errorf("new group %q, groups %d", id, len(e.s.groups()))
	}
}

// The first time 8 cards are open in Tidy, they pile up by group, once.
func TestAutoPileAtEight(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"todo:list", "note:list", "reminder:list", "timer:list", "clip:history", "snippet:list", "today:brief", "builtin:catalog"} {
		e.s.openFragment(id, nil, "user")
	}
	if st := e.s.settings.get(); st.Arrange != "group" || !st.AutoPiled {
		t.Fatalf("arrange %q piled %v", st.Arrange, st.AutoPiled)
	}
	e.s.setArrange("tidy")
	e.s.openFragment("builtin:settings", nil, "user")
	if e.s.settings.get().Arrange != "tidy" {
		t.Error("it piled up a second time")
	}
}

// The panel's suggestions show when the input has focus, and Esc closes
// them before the panel.
func TestPanelSuggestions(t *testing.T) {
	e := newEnv(t)
	e.s.settings.update(func(x *Settings) { x.Language = LangEN })
	e.s.focusInput = true
	tt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(tt)
	if !tt.HasText("SUGGESTED FOR RIGHT NOW") {
		t.Fatalf("no suggestions: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("SUGGESTED FOR RIGHT NOW") {
		t.Error("Esc should close the suggestions")
	}
}

// Built-in tools (bash/read/edit/write) render cleanly as built-in calls in
// trace detail and chat labels, and core views satisfy MyGo 1.0 reactive
// invariants (no untracked reads, no owned writes, no static effects, idle zero frames).
func TestBuiltinToolsTraceAndReactiveInvariants(t *testing.T) {
	e := newEnv(t)
	e.s.settings.update(func(x *Settings) { x.Language = LangEN; x.DeveloperMode = true })
	e.fake.Reply = func(string) []agent.Event {
		return []agent.Event{
			{Kind: agent.ToolStart, Tool: "bash", ToolID: "b1", Args: `{"command":"sw_vers"}`},
			{Kind: agent.ToolEnd, Tool: "bash", ToolID: "b1", Result: "ProductName: macOS"},
			{Kind: agent.ToolStart, Tool: "read", ToolID: "r1", Args: `{"path":"README.md"}`},
			{Kind: agent.ToolEnd, Tool: "read", ToolID: "r1", Result: "# Agent Lite"},
			{Kind: agent.TextDelta, Text: "Checked system version and README."},
		}
	}
	e.s.send("Check macOS version", "typed")
	e.pump(t)

	// Built-in tool labels and trace detail show "Built-in tool call" without mcp__lite__ prefix.
	tr := e.s.shownTurn()
	if tr == nil || len(tr.events) < 3 {
		t.Fatalf("unexpected trace turn: %+v", tr)
	}
	var bashEv *traceEvent
	for _, ev := range tr.events {
		if ev.name == "bash" {
			bashEv = ev
			break
		}
	}
	if bashEv == nil {
		t.Fatalf("missing bash event in trace: %+v", tr.events)
	}
	e.s.openDetail(traceRef{turn: tr.id, ev: bashEv.id})
	df := e.s.frags.byID("builtin:detail")
	if df == nil {
		t.Fatal("detail card not open")
	}
	dt := ui.NewTester(df.view, 340, 440)
	settle(dt)
	if !dt.HasText("Built-in tool call") || !dt.HasText("bash") {
		t.Errorf("builtin detail texts = %q", dt.Texts())
	}
	if dt.HasText("mcp__lite__bash") {
		t.Errorf("built-in bash should not have mcp__lite__ prefix: %q", dt.Texts())
	}

	// Verify runtime MyGo 1.0 reactive invariants and zero-frame idle on core views.
	checkView := func(name string, view func(), w, h float32) {
		t.Helper()
		tt := ui.NewTester(view, w, h)
		settle(tt)
		if u := tt.Untracked(); len(u) > 0 {
			t.Errorf("%s untracked signal reads: %v", name, u)
		}
		if ow := tt.OwnedWrites(); len(ow) > 0 {
			t.Errorf("%s owned writes: %v", name, ow)
		}
		if se := tt.StaticEffects(); len(se) > 0 {
			t.Errorf("%s static effects: %v", name, se)
		}
		if tt.Animating() || tt.FrameRequested() {
			t.Errorf("%s still animating=%v frameRequested=%v when idle", name, tt.Animating(), tt.FrameRequested())
		}
	}
	checkView("PanelView", e.s.PanelView, panelW, panelH)
	checkView("LiteView", e.s.LiteView, liteW+2*litePad, 520)
	checkView("ballView", e.s.ballView, ballWin, ballWin)
	for _, id := range []string{"todo:list", "builtin:settings", "builtin:workspace", "builtin:trace"} {
		f := e.s.openFragment(id, nil, "user")
		w, h := cardSize(id)
		checkView(id, f.view, float32(w), float32(h))
	}
}
