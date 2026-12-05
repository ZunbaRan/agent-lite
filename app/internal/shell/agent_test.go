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
	tt.Press(x, y)
	for i := 1; i <= 10; i++ {
		tt.Move(x+(to.X+40-x)*float32(i)/10, y+(to.Y+60-y)*float32(i)/10)
		tt.Frame()
	}
	tt.Release(to.X+40, to.Y+60)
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
