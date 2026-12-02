package mcpserver

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/store"
)

type fakeUI struct {
	mu      sync.Mutex
	chips   []capability.Chip
	cards   []card.Card
	opened  []string
	answer  func(ConfirmRequest) bool // nil waits for ctx
	asked   []ConfirmRequest
	copied  []string
	summary func(id string, p map[string]string) string
}

func (u *fakeUI) ShowChips(c []capability.Chip) { u.mu.Lock(); u.chips = c; u.mu.Unlock() }
func (u *fakeUI) OpenFragment(id string, p map[string]string) (string, string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.opened = append(u.opened, id)
	s := "ok"
	if u.summary != nil {
		s = u.summary(id, p)
	}
	return "f1", s, nil
}
func (u *fakeUI) UpdateFragment(string, map[string]string) (string, error) { return "ok", nil }
func (u *fakeUI) CloseFragment(string) error                               { return nil }
func (u *fakeUI) ShowCard(c card.Card)                                     { u.mu.Lock(); u.cards = append(u.cards, c); u.mu.Unlock() }
func (u *fakeUI) CopyText(t string) error {
	u.mu.Lock()
	u.copied = append(u.copied, t)
	u.mu.Unlock()
	return nil
}
func (u *fakeUI) BeforeTool(context.Context, string, []byte) func(string, bool) {
	return func(string, bool) {}
}
func (u *fakeUI) Confirm(ctx context.Context, r ConfirmRequest) bool {
	u.mu.Lock()
	u.asked = append(u.asked, r)
	a := u.answer
	u.mu.Unlock()
	if a != nil {
		return a(r)
	}
	<-ctx.Done()
	return false
}

func setup(t *testing.T) (*mcp.ClientSession, *fakeUI, *apps.Data) {
	t.Helper()
	st, _ := store.Open(t.TempDir())
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, sh)
	d, err := apps.Open(st, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	ui := &fakeUI{}
	s := New(d, capability.New(), ui)
	ct, stt := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.MCP().Connect(ctx, stt, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, ui, d
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func TestToolList(t *testing.T) {
	cs, _, _ := setup(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	want := "show_chips open_fragment update_fragment close_fragment show_card catalog_list quick_calc clip_copy todo_list todo_add todo_complete todo_update todo_delete note_add note_search note_delete reminder_set reminder_list reminder_cancel timer_start timer_list timer_cancel snippet_list snippet_add snippet_delete plugin_templates plugin_validate plugin_create plugin_records"
	for _, w := range strings.Fields(want) {
		if !strings.Contains(" "+strings.Join(names, " ")+" ", " "+w+" ") {
			t.Errorf("missing tool %s", w)
		}
	}
	for _, n := range names {
		if strings.Contains(n, "clip_list") || strings.Contains(n, "clip_search") || strings.Contains(n, "clip_read") {
			t.Errorf("tool %s would let the agent read the clipboard history", n)
		}
	}
}

func TestShowChips(t *testing.T) {
	cs, ui, _ := setup(t)
	text, isErr := call(t, cs, "show_chips", map[string]any{"chips": []map[string]any{{"id": "todo:nope"}}})
	if !isErr || !strings.Contains(text, "todo:list") {
		t.Errorf("invalid id: %v %q", isErr, text)
	}
	if ui.chips != nil {
		t.Error("invalid chips shown")
	}
	_, isErr = call(t, cs, "show_chips", map[string]any{"chips": []map[string]any{{"id": "todo:list"}, {"id": "timer:start"}}})
	if isErr || len(ui.chips) != 2 || ui.chips[0].Source != "agent" {
		t.Errorf("valid chips: %v %+v", isErr, ui.chips)
	}
}

func TestTodoAddAndUndo(t *testing.T) {
	cs, ui, d := setup(t)
	text, isErr := call(t, cs, "todo_add", map[string]any{"items": []map[string]any{
		{"title": "Send invoice", "due": "2026-11-11T16:00"},
		{"title": "Book flights", "due": "friday"},
		{"title": "Call mom"},
	}})
	if isErr {
		t.Fatal(text)
	}
	all := d.Todos.List(apps.FilterAll)
	if len(all) != 3 || len(ui.cards) != 1 || ui.cards[0].Undo == nil {
		t.Fatalf("%d todos, %d cards", len(all), len(ui.cards))
	}
	var inv apps.Todo
	for _, x := range all {
		if x.Title == "Send invoice" {
			inv = x
		}
	}
	if !inv.DueTime || inv.Due == nil || inv.Due.Hour() != 16 {
		t.Errorf("invoice %+v", inv)
	}
	ui.cards[0].Undo()
	if n := len(d.Todos.List(apps.FilterAll)); n != 0 {
		t.Errorf("undo left %d", n)
	}
	_, isErr = call(t, cs, "todo_add", map[string]any{"items": []map[string]any{{"title": "x", "due": "someday maybe"}}})
	if !isErr {
		t.Error("bad due accepted")
	}
}

func TestDeleteConfirm(t *testing.T) {
	cs, ui, d := setup(t)
	added, _, _ := d.Todos.Add(apps.NewTodo{Title: "a"}, apps.NewTodo{Title: "b"})
	ids := []string{added[0].ID, added[1].ID}

	ui.answer = func(ConfirmRequest) bool { return false }
	text, _ := call(t, cs, "todo_delete", map[string]any{"ids": ids})
	if text != "rejected by user" || len(d.Todos.List(apps.FilterAll)) != 2 {
		t.Errorf("cancel: %q", text)
	}
	if r := ui.asked[0]; r.Title != "Delete 2 todos?" || strings.Join(r.Items, ",") != "a,b" {
		t.Errorf("confirm card %+v", r)
	}
	ui.answer = func(ConfirmRequest) bool { return true }
	text, _ = call(t, cs, "todo_delete", map[string]any{"ids": ids})
	if text != "deleted 2" || len(d.Todos.List(apps.FilterAll)) != 0 {
		t.Errorf("confirm: %q", text)
	}
	_, isErr := call(t, cs, "todo_delete", map[string]any{"ids": []string{"t-missing"}})
	if !isErr {
		t.Error("unknown id accepted")
	}
}

func TestClipSearchIsContentFree(t *testing.T) {
	cs, ui, d := setup(t)
	d.Clips.Add(apps.Captured{Text: "tracking number 1Z999AA10123456784"})
	ui.summary = func(id string, p map[string]string) string {
		return "3 matches" // the shell's summary: counts only
	}
	text, isErr := call(t, cs, "open_fragment", map[string]any{"id": "clip:history", "params": map[string]any{"query": "tracking"}})
	if isErr || strings.Contains(text, "1Z999") || !strings.Contains(text, "3 matches") {
		t.Errorf("open_fragment: %q", text)
	}
	_, isErr = call(t, cs, "clip_copy", map[string]any{"text": "hello"})
	if isErr || ui.copied[0] != "hello" {
		t.Error("clip_copy")
	}
}

func TestQuickCalcAndTimer(t *testing.T) {
	cs, ui, d := setup(t)
	text, _ := call(t, cs, "quick_calc", map[string]any{"expr": "1280*0.85"})
	if text != "1,088" {
		t.Errorf("calc %q", text)
	}
	text, isErr := call(t, cs, "timer_start", map[string]any{"kind": "focus", "label": "report"})
	if isErr || len(d.Timers.Running()) != 1 || ui.opened[len(ui.opened)-1] != "timer:list" {
		t.Errorf("timer: %q", text)
	}
	_, isErr = call(t, cs, "timer_start", map[string]any{"kind": "egg"})
	if !isErr {
		t.Error("bad kind accepted")
	}
}

func TestReminderAndCard(t *testing.T) {
	cs, ui, d := setup(t)
	_, isErr := call(t, cs, "reminder_set", map[string]any{"text": "Call the bank", "at": "2026-11-10T16:00"})
	if isErr || len(d.Reminders.Upcoming()) != 1 {
		t.Fatal("reminder not set")
	}
	_, isErr = call(t, cs, "reminder_set", map[string]any{"text": "late", "at": "2026-11-09T16:00"})
	if !isErr {
		t.Error("past reminder accepted")
	}
	text, isErr := call(t, cs, "show_card", map[string]any{"card": map[string]any{"title": "x", "blocks": []map[string]any{{"type": "unknown_widget"}}}})
	if !isErr || !strings.Contains(text, "markdown, list, kv") {
		t.Errorf("bad card: %q", text)
	}
	n := len(ui.cards)
	_, isErr = call(t, cs, "show_card", map[string]any{"card": map[string]any{"title": "Rewritten", "blocks": []map[string]any{{"type": "markdown", "text": "Hi"}},
		"actions": []map[string]any{{"id": "c", "label": "Copy", "kind": "copy", "value": "Hi"}}}})
	if isErr || len(ui.cards) != n+1 {
		t.Error("good card rejected")
	}
	_, isErr = call(t, cs, "show_card", map[string]any{"card": map[string]any{
		"title": "Metrics", "tone": "blue",
		"blocks": []map[string]any{
			{"type": "kpi_grid", "kpis": []map[string]any{{"label": "MRR", "value": "$142K", "delta": "+38%", "tone": "ok"}}},
			{"type": "chart", "chart": map[string]any{"kind": "bar", "labels": []string{"Oct", "Nov"}, "series": []map[string]any{{"name": "ARR", "values": []float64{109, 142}}}}},
		},
	}})
	if isErr || len(ui.cards) != n+2 {
		t.Error("interactive UI v2 card rejected")
	}
}
