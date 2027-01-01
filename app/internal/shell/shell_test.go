package shell

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/store"
)

type env struct {
	s    *Shell
	fake *agent.Fake
	data *apps.Data
	now  *time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 14, 0, 0, 0, sh)
	data, err := apps.Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	fake := agent.NewFake()
	s, err := New(Options{Data: data, Registry: capability.New(), Bus: bus.New(), Backend: fake, Dir: dir, HasKey: true, PiOK: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.closeAllSessionRuntimes)
	return &env{s: s, fake: fake, data: data, now: &now}
}

// pump applies the fake agent's events until the turn is done.
func (e *env) pump(t *testing.T) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-e.fake.Events():
			e.s.applyEvent(ev)
			if ev.Kind == agent.TurnDone {
				return
			}
		case <-deadline:
			t.Fatal("turn never finished")
		}
	}
}

// settle lets entrances finish, then builds a frame so that what the
// tester finds is where it now shows (poses move without a rebuild).
func settle(tt *ui.Tester) {
	tt.Advance(2 * time.Second)
	tt.Frame()
}

func TestFirstRunChips(t *testing.T) {
	e := newEnv(t)
	tt := ui.NewTester(e.s.chipsView, chipsW+2*chipsPad, 200)
	for _, l := range []string{"What can you do?", "Add a todo", "Remind me in 10 minutes", "Clipboard history"} {
		if !tt.HasText(l) {
			t.Errorf("missing starter chip %q; texts %q", l, tt.Texts())
		}
	}
}

func TestOpenChipOpensFragmentWithoutModel(t *testing.T) {
	e := newEnv(t)
	tt := ui.NewTester(e.s.chipsView, chipsW+2*chipsPad, 200)
	settle(tt) // the chips are dealt in first
	if err := tt.Click("Clipboard history"); err != nil {
		t.Fatal(err)
	}
	if f := e.s.frags.byID("clip:history"); f == nil {
		t.Fatal("fragment not open")
	}
	if len(e.fake.Prompts) != 0 {
		t.Error("open chip called the model")
	}
	if !strings.Contains(e.s.bus.Take(*e.now), "user sees clip:history") {
		t.Error("open not in context queue")
	}
}

func TestCardLimitClosesOldest(t *testing.T) {
	e := newEnv(t)
	ids := []string{"todo:list", "note:list", "reminder:list", "timer:list", "clip:history", "snippet:list",
		"today:brief", "builtin:catalog", "builtin:settings", "builtin:windows"}
	for _, id := range ids {
		e.s.openFragment(id, nil, "test")
	}
	// Opening one already open brings it forward, no duplicate.
	e.s.openFragment("timer:list", map[string]string{"query": "x"}, "test")
	if len(e.s.frags.open) != len(ids) {
		t.Fatalf("open %d, want %d", len(e.s.frags.open), len(ids))
	}
	for i := 0; len(e.s.frags.open) < MaxFragments; i++ {
		e.s.openFragment(fmt.Sprint("x:", i), nil, "test")
	}
	e.s.openFragment("x:last", nil, "test")
	if len(e.s.frags.open) != MaxFragments || e.s.frags.byID("todo:list") != nil {
		t.Errorf("past the limit the oldest should close; open %v", e.s.frags.instances())
	}
}

func TestStowAndRestore(t *testing.T) {
	e := newEnv(t)
	e.s.openFragment("todo:list", nil, "test")
	e.s.openFragment("note:list", nil, "test")
	e.s.stowAll()
	if e.s.stowedCount() != 2 {
		t.Fatalf("stowed %d", e.s.stowedCount())
	}
	// While everything is stowed, a card the agent opens goes to the shelf
	// marked new; one the user opens comes out.
	a := e.s.openFragment("reminder:list", nil, "agent")
	if !a.stowed || !a.fresh {
		t.Errorf("agent card stowed=%v fresh=%v", a.stowed, a.fresh)
	}
	u := e.s.openFragment("timer:list", nil, "chip")
	if u.stowed {
		t.Error("the user's card went to the shelf")
	}
	e.s.restoreCard(a)
	if a.stowed || a.fresh || e.s.stowedCount() != 2 {
		t.Errorf("restore one: stowed=%v fresh=%v count=%d", a.stowed, a.fresh, e.s.stowedCount())
	}
	e.s.restoreAll()
	if e.s.stowedCount() != 0 {
		t.Errorf("after restore, %d stowed", e.s.stowedCount())
	}
}

func TestHiddenGroupKeepsItsCards(t *testing.T) {
	e := newEnv(t)
	todo := e.s.openFragment("todo:list", nil, "test")
	clip := e.s.openFragment("clip:history", nil, "test")
	e.s.focusGroup("tools")
	if e.s.showing(todo) || !e.s.showing(clip) {
		t.Errorf("focus tools: todo showing %v, clip showing %v", e.s.showing(todo), e.s.showing(clip))
	}
	// Opening a card of a hidden group shows its group again.
	e.s.openFragment("todo:list", nil, "chip")
	if !e.s.showing(todo) {
		t.Error("todo still hidden")
	}
	e.s.moveToGroup(clip, "personal")
	if e.s.groupOf(clip) != "personal" {
		t.Error("move to group")
	}
}

func TestLiteSuggestionsThenCards(t *testing.T) {
	e := newEnv(t)
	e.s.settings.update(func(x *Settings) { x.Language = LangEN })
	e.s.lite.focus = true // the capsule opens focused
	tt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(tt) // the capsule springs out of the ball first
	// Empty: compact Option A suggestion chips (without noisy reason tags or floating black heading).
	if !tt.HasText("Add a todo") || !tt.HasText("What can you do?") || tt.HasText("SUGGESTED FOR RIGHT NOW") {
		t.Fatalf("suggestions unexpected: %q", tt.Texts())
	}
	// Typing narrows them, and offers to complete the first match.
	tt.Type("Remind")
	tt.Frame()
	if tt.HasText("Add a todo") || !tt.HasText(" me in 10 minutes") {
		t.Errorf("typing should filter suggestions: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if e.s.chat.input != "Remind me in 10 minutes" {
		t.Errorf("Tab should complete the ghost text; input %q", e.s.chat.input)
	}
	e.s.chat.input = ""
	// Four questions: the newest whole, two older as a line, the first gone.
	for _, q := range []string{"first question", "second question", "third question", "fourth question"} {
		e.s.chat.input = q
		e.s.liteSubmit(false)
		e.pump(t)
	}
	tt.Frame()
	all := strings.Join(tt.Texts(), " | ")
	if strings.Contains(all, "first question") || !strings.Contains(all, "second question") || !strings.Contains(all, "fourth question") {
		t.Errorf("cards: %q", all)
	}
	if tt.HasText("Add a todo") {
		t.Error("suggestions should give way to the cards")
	}
	settle(tt)
	// Dismiss empties it, as a new opening does.
	if err := tt.Click("Dismiss"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if strings.Contains(strings.Join(tt.Texts(), " "), "fourth question") {
		t.Error("clear left the cards")
	}
}

func TestSendShowsReplyAndContext(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	e.s.bus.Publish(bus.Event{Name: "todo:item:completed", Text: `user completed todo "Send invoice"`})
	tt := ui.NewTester(e.s.PanelView, panelW, panelH)
	tt.Click("Message")
	tt.Type("hello")
	tt.Key(0, ui.KeyEnter)
	e.pump(t)
	tt.Frame()
	if len(e.fake.Prompts) != 1 {
		t.Fatalf("prompts %v", e.fake.Prompts)
	}
	p := e.fake.Prompts[0]
	if !strings.HasPrefix(p, "[context]\n- now: Tue 2026-11-10 14:00 +08:00\n- user completed todo") || !strings.HasSuffix(p, "hello") {
		t.Errorf("prompt %q", p)
	}
	if !tt.HasText("hello") {
		t.Error("user message missing")
	}
	if !strings.Contains(strings.Join(tt.Texts(), " "), "You said") {
		t.Errorf("reply missing: %q", tt.Texts())
	}
}

func TestQuickAnswerCopiesWithoutModel(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	tt := ui.NewTester(e.s.PanelView, panelW, panelH)
	tt.Click("Message")
	tt.Type("1280*0.85")
	tt.Frame()
	if !tt.HasText("= 1,088") {
		t.Fatalf("no answer; texts %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	if e.s.testClipboard != "1088" {
		t.Errorf("copied %q", e.s.testClipboard)
	}
	if len(e.fake.Prompts) != 0 {
		t.Error("quick answer called the model")
	}
}

func TestConfirmCancelChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	added, _, _ := e.data.Todos.Add(apps.NewTodo{Title: "a"})
	tt := ui.NewTester(e.s.PanelView, panelW, panelH)
	result := make(chan bool, 1)
	go func() {
		result <- e.s.confirm(context.Background(), mcpserver.ConfirmRequest{Title: "Delete 1 todo?", Items: []string{"a"}, Verb: "Delete"})
	}()
	// The confirm card is added from the handler goroutine; wait for it.
	for i := 0; i < 100 && !tt.HasText("Delete 1 todo?"); i++ {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatal(err)
	}
	if ok := <-result; ok {
		t.Error("cancel confirmed")
	}
	tt.Frame()
	if !tt.HasText("Cancelled · nothing changed") {
		t.Error("no cancelled state")
	}
	if _, ok := e.data.Todos.Get(added[0].ID); !ok {
		t.Error("todo gone")
	}
}

func TestConfirmExpires(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if e.s.confirm(ctx, mcpserver.ConfirmRequest{Title: "x", Verb: "Delete"}) {
		t.Error("timeout confirmed")
	}
	e.s.runQueued()
	m := e.s.chat.msgs[len(e.s.chat.msgs)-1]
	if m.confirm == nil || m.confirm.state != confirmExpired {
		t.Error("not marked expired")
	}
}

func TestUndoCard(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	_, undo, _ := e.data.Todos.Add(apps.NewTodo{Title: "x"})
	e.s.showCard(card.Card{Title: "Added a todo", Undo: undo})
	tt := ui.NewTester(e.s.PanelView, panelW, panelH)
	if err := tt.Click("Undo"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.data.Todos.List(apps.FilterAll)); n != 0 {
		t.Errorf("undo left %d", n)
	}
	if !tt.HasText("Undone") {
		t.Error("not shown as undone")
	}
}

func TestFreshCopyChip(t *testing.T) {
	e := newEnv(t)
	e.data.Clips.Add(apps.Captured{Text: "buy milk\ncall bank\nbook flights"})
	e.s.rankChips()
	if e.s.chat.chips[0].Label != "Make todos from copied text (3 lines)" {
		t.Fatalf("first chip %q", e.s.chat.chips[0].Label)
	}
	tt := ui.NewTester(e.s.chipsView, chipsW+2*chipsPad, 200)
	settle(tt)
	if err := tt.Click("Make todos from copied text (3 lines)"); err != nil {
		t.Fatal(err)
	}
	e.pump(t)
	if len(e.fake.Prompts) != 1 || !strings.Contains(e.fake.Prompts[0], "call bank") {
		t.Errorf("prompt %v", e.fake.Prompts)
	}
}

func TestTodoFragment(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	f := e.s.openFragment("todo:list", nil, "test")
	tt := ui.NewTester(f.view, fragW, fragH)
	settle(tt) // the card swings open first
	tt.Click("Add a todo")
	tt.Type("call bank tomorrow 4pm")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	list := e.data.Todos.List(apps.FilterAll)
	if len(list) != 1 || list[0].Title != "call bank" || !list[0].DueTime {
		t.Fatalf("todos %+v", list)
	}
	// Today filter hides tomorrow's; Open shows it.
	settle(tt)
	if err := tt.Click("Open 1"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !tt.HasText("call bank") || !tt.HasText("Tomorrow 16:00") {
		t.Errorf("texts %q", tt.Texts())
	}
	if !strings.Contains(e.s.bus.Take(*e.now), `user added todo "call bank"`) {
		t.Error("add not in context")
	}
}

func TestClipFragmentSummaryHasNoContent(t *testing.T) {
	e := newEnv(t)
	e.data.Clips.Add(apps.Captured{Text: "tracking 1Z999AA1"})
	e.data.Clips.Add(apps.Captured{Text: "other"})
	f := e.s.openFragment("clip:history", map[string]string{"query": "tracking"}, "agent")
	if sum := f.summary(); strings.Contains(sum, "1Z999") || !strings.HasPrefix(sum, "1 match") {
		t.Errorf("summary %q", sum)
	}
	tt := ui.NewTester(f.view, fragW, fragH)
	if !tt.HasText("tracking 1Z999AA1") || tt.HasText("other") {
		t.Errorf("filtered view %q", tt.Texts())
	}
}

func TestSnippetPlaceholders(t *testing.T) {
	e := newEnv(t)
	e.data.Snippets.Add("Delivery", "Hi {name}, it ships today.")
	f := e.s.openFragment("snippet:list", nil, "test")
	tt := ui.NewTester(f.view, fragW, fragH)
	settle(tt)
	tt.Click("Delivery")
	settle(tt)
	// Clicking a snippet with placeholders opens Card 3 (independent sidecar), never mutating Card 2 in-place.
	if kind, _, _ := e.s.SidecarOpen(); kind != "snippet_fill" {
		t.Fatalf("expected snippet_fill sidecar to open, got %q", kind)
	}
	st := ui.NewTester(e.s.sidecarView, sidecarW, sidecarH)
	settle(st)
	st.Click("name")
	st.Type("Wang")
	st.Frame()
	st.Click("Copy")
	if e.s.testClipboard != "Hi Wang, it ships today." {
		t.Errorf("copied %q", e.s.testClipboard)
	}
}

func TestTimerFragment(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	f := e.s.openFragment("timer:list", nil, "test")
	tt := ui.NewTester(f.view, fragW, fragH)
	settle(tt)
	if err := tt.Click("Focus 25"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if r := e.data.Timers.Running(); len(r) != 1 || r[0].Kind != apps.KindFocus {
		t.Fatalf("running %v", r)
	}
	if !tt.HasText("25:00") {
		t.Errorf("texts %q", tt.Texts())
	}
	if d, label, kind, ok := parseTimer("tea 4 min"); !ok || d != 4*time.Minute || label != "tea" || kind != apps.KindTimer {
		t.Errorf("parse tea: %v %q %v %v", d, label, kind, ok)
	}
	if d, label, kind, ok := parseTimer("focus report"); !ok || d != apps.DefaultFocus || label != "report" || kind != apps.KindFocus {
		t.Errorf("parse focus: %v %q %v %v", d, label, kind, ok)
	}
}

func TestSetupCardBlocksSend(t *testing.T) {
	dir, _ := store.Open(t.TempDir())
	data, _ := apps.Open(dir, nil)
	fake := agent.NewFake()
	s, _ := New(Options{Data: data, Registry: capability.New(), Bus: bus.New(), Backend: fake, Dir: dir, HasKey: false, PiOK: true,
		OnKey: func(k string) error { return nil }})
	tt := ui.NewTester(s.PanelView, panelW, panelH)
	if !tt.HasText("Connect DeepSeek") {
		t.Fatalf("no setup card: %q", tt.Texts())
	}
	s.send("hello", "typed")
	if len(fake.Prompts) != 0 {
		t.Error("sent without a key")
	}
	tt.Frame()
	if err := tt.Click("DeepSeek API key"); err != nil {
		t.Fatalf("click api key input: %v", err)
	}
	tt.Type("sk-test-not-a-real-key-000000")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save: %v", err)
	}
	tt.Frame()
	if tt.HasText("Connect DeepSeek") || !s.hasKey {
		t.Error("setup card stayed")
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "sk-test") {
			t.Error("key shown on screen")
		}
	}
}

func TestChatPanelPersistsAndStowsWithDock(t *testing.T) {
	e := newEnv(t)
	if got := e.s.Settings().Mode; got != ModeLite {
		t.Fatalf("default Mode = %q, want %q", got, ModeLite)
	}
	if got := e.s.Settings().CardsLayer; got != "floating" {
		t.Fatalf("default CardsLayer = %q, want floating", got)
	}

	e.s.showPanel("user")
	if !e.s.panelShowing() || e.s.dockWindowCount() != 1 {
		t.Fatalf("after showPanel: showing=%v dockCount=%d", e.s.panelShowing(), e.s.dockWindowCount())
	}
	// Chat alone must NOT spawn the Dock dot beside the floating ball.
	if e.s.shouldShowDock() {
		t.Fatalf("shouldShowDock() = true with only Chat open; want false until another App card opens")
	}
	// Blurring must NEVER auto-hide the main Chat panel.
	e.s.blurred()
	if !e.s.panelShowing() {
		t.Fatalf("blurred() auto-hid the main Chat panel; expected it to stay open like an App card")
	}

	// Open a regular App card: now Dock appears, and Stow stows BOTH Chat and the App card.
	e.s.openFragment("todo:list", nil, "test")
	if !e.s.shouldShowDock() || e.s.dockWindowCount() != 2 {
		t.Fatalf("with todo:list open: shouldShowDock=%v dockWindowCount=%d", e.s.shouldShowDock(), e.s.dockWindowCount())
	}
	e.s.stowAll()
	if e.s.panelShowing() || !e.s.panelStowed || e.s.stowedCount() != 2 {
		t.Fatalf("after stowAll: panelShowing=%v panelStowed=%v stowedCount=%d", e.s.panelShowing(), e.s.panelStowed, e.s.stowedCount())
	}
	// Restore brings both Chat and the App card back.
	e.s.restoreAll()
	if !e.s.panelShowing() || e.s.panelStowed || e.s.stowedCount() != 0 {
		t.Fatalf("after restoreAll: panelShowing=%v panelStowed=%v stowedCount=%d", e.s.panelShowing(), e.s.panelStowed, e.s.stowedCount())
	}

	// Only explicit close hides Chat permanently (not stowed).
	e.s.hidePanel()
	if e.s.panelShowing() || e.s.panelStowed {
		t.Fatalf("after hidePanel: panelShowing=%v panelStowed=%v", e.s.panelShowing(), e.s.panelStowed)
	}
}

func TestLiteDefaultModeAndActivityBubblesLifecycle(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.Local)
	e.s.lite.nowFn = func() time.Time { return now }

	// Complete Turn 1 so a session reply bubble is visible.
	e.fake.Reply = func(string) []agent.Event {
		return []agent.Event{
			{Kind: agent.TextDelta, Text: "First session answer"},
		}
	}
	e.s.chat.input = "First question"
	e.s.liteSubmit(false)
	e.pump(t)

	// Advance past Turn 1's ephemeral activity bubbles so only Turn 1's reply stays.
	now = now.Add(4 * time.Second)

	// Start Turn 2 manually (simulating a live multi-stage turn without finishing yet).
	e.s.setLanguage(LangEN)
	e.s.addMsg(&message{role: roleUser, text: "Check my todos and calculate", done: true})
	e.s.chat.running = true
	e.s.litePushPhase(phaseThinking, "Thinking…", "")

	tt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(tt)
	// Previous session message bubble must NOT be clobbered while Turn 2 is thinking!
	if !tt.HasText("First session answer") {
		t.Fatalf("Turn 1 reply was clobbered during Turn 2 thinking: %q", tt.Texts())
	}
	// Single quiet status line shows live status, without stacked phase-tag bubbles.
	if !tt.HasText("Thinking…") {
		t.Fatalf("missing quiet Thinking status line: %q", tt.Texts())
	}
	if slices.Contains(tt.Texts(), "Think") {
		t.Fatalf("Lite mode should not render stacked Think phase bubbles: %q", tt.Texts())
	}

	// Transition to Search tool -> Tool call -> Output streaming (no stacked phase bubbles).
	now = now.Add(400 * time.Millisecond)
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "todo_list"})
	tt.Frame()
	if !tt.HasText("Searching todos…") || slices.Contains(tt.Texts(), "Search") {
		t.Fatalf("expected quiet status line without Search bubble tag: %q", tt.Texts())
	}
	if !tt.HasText("First session answer") {
		t.Fatalf("Turn 1 reply clobbered during Search phase: %q", tt.Texts())
	}

	now = now.Add(400 * time.Millisecond)
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "todo_list"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "quick_calc"})
	tt.Frame()
	if !tt.HasText("Calculating…") || slices.Contains(tt.Texts(), "Tool") {
		t.Fatalf("expected quiet status line without Tool bubble tag: %q", tt.Texts())
	}

	now = now.Add(400 * time.Millisecond)
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "quick_calc"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "Second session answer"})
	tt.Frame()
	if slices.Contains(tt.Texts(), "Output") || !tt.HasText("Second session answer") {
		t.Fatalf("expected live streaming reply handoff without Output bubble tag: %q", tt.Texts())
	}

	// Finish Turn 2 and verify the complete reply remains visible and phase pill settles cleanly.
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	now = now.Add(4 * time.Second)
	settle(tt)
	if !tt.HasText("Second session answer") && !tt.HasText("Second") {
		t.Fatalf("reply card vanished after TurnDone: %q", tt.Texts())
	}
	if tt.HasText("Drafting reply…") || tt.HasText("Thinking…") {
		t.Fatalf("expected live phase pill folded away after TurnDone: %q", tt.Texts())
	}
}

func TestCatalogCleanExpressiveNoHardcodedDemo(t *testing.T) {
	e := newEnv(t)

	// 1. Fresh Panel and Lite views stay clean (no hardcoded "体验 10 秒互动演示" bloat).
	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)
	if pt.HasText("体验 10 秒互动演示") {
		t.Fatalf("empty panel must not render hardcoded demo button: %q", pt.Texts())
	}
	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(lt)
	if lt.HasText("体验 10 秒互动演示") {
		t.Fatalf("empty lite view must not render hardcoded demo bubble: %q", lt.Texts())
	}

	// 2. Redesigned Everything catalog retains V6 Hero strip & ConnectedGroup filters.
	cat := e.s.openFragment("builtin:catalog", nil, "user")
	ct := ui.NewTester(cat.view, 364, 520)
	settle(ct)
	for _, want := range []string{"全部", "打开应用", "让助理执行"} {
		if !ct.HasText(want) {
			t.Fatalf("redesigned Everything catalog missing %q; texts=%q", want, ct.Texts())
		}
	}
}

func TestAgentLoopIntermediateOutputsAndHiddenSteps(t *testing.T) {
	e := newEnv(t)
	e.fake.Reply = func(string) []agent.Event {
		return []agent.Event{
			{Kind: agent.TextDelta, Text: "我先帮你看一下今天的待办。"},
			{Kind: agent.ToolStart, Tool: "todo_list"},
			{Kind: agent.ToolEnd, Tool: "todo_list"},
			{Kind: agent.TextDelta, Text: "列表为空，我顺便算一下预算。"},
			{Kind: agent.ToolStart, Tool: "quick_calc"},
			{Kind: agent.ToolEnd, Tool: "quick_calc"},
			{Kind: agent.TextDelta, Text: "算好了，总共 120 元。"},
		}
	}
	e.s.send("查待办并算一下预算", "typed")
	e.pump(t)

	pt := ui.NewTester(e.s.PanelView, panelW, 900)
	settle(pt)
	// Mid-loop human-facing commentary AND final answer render naturally as bubbles,
	// while technical roleStep tool logs stay hidden from the Chat stream.
	for _, want := range []string{
		"我先帮你看一下今天的待办。",
		"列表为空，我顺便算一下预算。",
		"算好了，总共 120 元。",
	} {
		if !pt.HasText(want) {
			t.Fatalf("chat loop missing expected agent bubble %q; texts=%q", want, pt.Texts())
		}
	}
	all := strings.Join(pt.Texts(), " | ")
	for _, forbid := range []string{
		"Checked todos",
		"Calculated",
		"steps",
	} {
		if strings.Contains(all, forbid) {
			t.Fatalf("chat stream leaked technical step text %q: %q", forbid, all)
		}
	}
	// Trace still preserves the full intermediate narration for auditability.
	if len(e.s.trace.turns) == 0 {
		t.Fatalf("expected trace turn recorded")
	}
	lastTurn := e.s.trace.turns[len(e.s.trace.turns)-1]
	foundTraceText := false
	for _, ev := range lastTurn.events {
		if strings.Contains(ev.text, "我先帮你看一下今天的待办。") {
			foundTraceText = true
			break
		}
	}
	if !foundTraceText {
		t.Fatalf("expected intermediate narration preserved in trace")
	}
}

func TestTallInteractiveUIAutoPopAndAppLauncherFilter(t *testing.T) {
	e := newEnv(t)
	e.s.autoPopUI = true

	// A tall Interactive UI card (> half panelH) auto-pops out onto the desktop,
	// leaving a compact Artifact stub in Chat.
	e.s.showCard(card.Card{
		Title: "给读书清单加什么",
		Tone:  "moss",
		Blocks: []card.Block{
			{Type: "compare", Compare: &card.CompareSpec{
				Headers: []string{"想加的东西", "用处"},
				Rows: [][]string{
					{"阅读笔记", "记录读时的想法"},
					{"摘录/金句", "存下打动你的句子"},
					{"阅读进度", "页码/百分比"},
					{"开始日期", "算读了多久"},
				},
			}},
			{Type: "checklist", Checks: []card.CheckItem{
				{Label: "看书单现状"},
				{Label: "挑要加的功能"},
				{Label: "一键生效"},
			}},
		},
	})
	var pinned *fragment
	for _, f := range e.s.frags.open {
		if f.pinnedCard != nil && f.pinnedCard.Title == "给读书清单加什么" {
			pinned = f
			break
		}
	}
	if pinned == nil {
		t.Fatalf("expected tall Interactive UI card to auto-pop onto desktop")
	}
	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)
	if !pt.HasText("给读书清单加什么") || !pt.HasText("查看") {
		t.Fatalf("expected compact artifact stub in Chat: %q", pt.Texts())
	}
	// Inline table rows should NOT clog the Chat panel anymore.
	if pt.HasText("存下打动你的句子") {
		t.Fatalf("popped-out card body should not render inline inside Chat: %q", pt.Texts())
	}
	// Even a compact Artifact card auto-pins to the desktop by default now.
	e.s.showCard(card.Card{
		Title:  "今日简报",
		Blocks: []card.Block{{Type: "kv", Pairs: [][2]string{{"待办", "0 条"}}}},
	})
	compactPinned := false
	for _, f := range e.s.frags.open {
		if f.pinnedCard != nil && f.pinnedCard.Title == "今日简报" {
			compactPinned = true
			break
		}
	}
	if !compactPinned {
		t.Fatalf("expected compact Artifact card to auto-pin onto desktop by default")
	}

	// Bottom App Launcher chips live-filter by Chinese/English keywords without Ask chips.
	e.s.chat.input = "待办"
	appsMatched := e.s.appLauncherChips()
	foundTodo := false
	for _, ch := range appsMatched {
		if ch.Kind != capability.Open {
			t.Errorf("appLauncherChips must only contain Open app chips, got %+v", ch)
		}
		if ch.ID == "todo:list" {
			foundTodo = true
		}
	}
	if !foundTodo {
		t.Fatalf("expected typing '待办' to match todo:list in bottom App Launcher, got %+v", appsMatched)
	}
}

func TestProactiveHookOnOpenAndEarlyTurns(t *testing.T) {
	// 1. Session-open proactive hook initiates a real Agent message with NO fake user bubble.
	e := newEnv(t)
	fs := &fakeSuggester{
		proDecision: agent.ProactiveDecision{
			ShouldEngage: true,
			Mode:         "welcome_intro",
			Reason:       "empty session, no custom apps yet",
			Directive:    "Greet the user warmly and invite them to co-create a simple personal app via show_card.",
		},
	}
	e.s.suggester = fs
	e.fake.Reply = func(prompt string) []agent.Event {
		if !strings.Contains(prompt, "[proactive_hook") {
			t.Errorf("expected proactive hook directive in prompt, got %q", prompt)
		}
		return []agent.Event{{Kind: agent.TextDelta, Text: "嗨！我是你的桌面个人助手，想一起做个顺手的小应用吗？"}}
	}

	e.s.maybeProactiveOnOpen()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.pro.guidedThisSession {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !e.s.pro.guidedThisSession {
		t.Fatalf("expected session_open proactive hook to engage")
	}
	e.pump(t)
	// Verify NO fake roleUser bubble was injected for the proactive intro.
	for _, m := range e.s.chat.msgs {
		if m.role == roleUser {
			t.Fatalf("proactive intro must not inject a fake user bubble: %+v", m)
		}
	}
	pt := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(pt)
	if !pt.HasText("嗨！我是你的桌面个人助手") {
		t.Fatalf("expected proactive agent intro message in chat: %q", pt.Texts())
	}

	// 2. Interactive card `fill` action prefills the composer cleanly for custom user ideas.
	e.s.cardAction(nil, card.Action{Kind: "fill", Label: "说说我的想法", Prompt: "我想做一个小应用，用来"})
	if e.s.chat.input != "我想做一个小应用，用来" {
		t.Fatalf("fill action input = %q, want prefilled starter", e.s.chat.input)
	}
}

func TestLitePreviousBubbleDelayedFadeOut(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)
	e.s.lite.nowFn = func() time.Time { return now }

	// Turn 1 arrives and renders in Lite mode.
	e.s.addMsg(&message{role: roleUser, text: "first question", done: true})
	e.s.addMsg(&message{role: roleAgent, text: "First answer stays readable", done: true})

	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 520)
	lt.Frame()
	if !lt.HasText("First answer stays readable") {
		t.Fatalf("expected first answer in Lite view; texts=%q", lt.Texts())
	}

	// Turn 2 arrives: Turn 1 should stay visible during the 1s hold window.
	e.s.addMsg(&message{role: roleUser, text: "second question", done: true})
	e.s.addMsg(&message{role: roleAgent, text: "Second answer arrives", done: true})
	lt.Frame()

	now = now.Add(500 * time.Millisecond)
	e.s.invalidate()
	lt.Frame()
	if !lt.HasText("First answer stays readable") || !lt.HasText("Second answer arrives") {
		t.Fatalf("expected previous bubble to remain visible during 1s hold; texts=%q", lt.Texts())
	}

	// At 1200ms (inside the 450ms fade-out window), Turn 1 is still mounted while fading out.
	now = now.Add(700 * time.Millisecond)
	e.s.invalidate()
	lt.Frame()
	if !lt.HasText("First answer stays readable") {
		t.Fatalf("expected previous bubble still fading at 1.2s; texts=%q", lt.Texts())
	}

	// After 1s hold + 450ms fade-out (total 1.6s), Turn 1 is removed and Turn 2 stays.
	now = now.Add(400 * time.Millisecond)
	e.s.invalidate()
	lt.Frame()
	if lt.HasText("First answer stays readable") {
		t.Fatalf("expected previous bubble to disappear after 1s hold + 450ms fade-out; texts=%q", lt.Texts())
	}
	if !lt.HasText("Second answer arrives") {
		t.Fatalf("expected newest bubble to stay visible; texts=%q", lt.Texts())
	}
}
