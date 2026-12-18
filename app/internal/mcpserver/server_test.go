package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/memory"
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
	want := "show_chips open_fragment update_fragment close_fragment show_card bg_task_read skill_read memory web_search catalog_list quick_calc clip_copy todo_list todo_add todo_complete todo_update todo_delete note_add note_search note_delete reminder_set reminder_list reminder_cancel timer_start timer_list timer_cancel snippet_list snippet_add snippet_delete plugin_templates plugin_validate plugin_create plugin_uninstall plugin_records artifact_manage artifact_comment send_media send_file send_widget image_ocr artifact_visual_qa desktop_inspect desktop_act desktop_screenshot"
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

func TestToolSchemaBudgetAudit(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, sh)
	d, err := apps.Open(st, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	s := New(d, capability.New(), &fakeUI{})
	measure := func(label string, srv *mcp.Server) int {
		ct, stt := mcp.NewInMemoryTransports()
		ctx := context.Background()
		if _, err := srv.Connect(ctx, stt, nil); err != nil {
			t.Fatal(err)
		}
		c := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
		cs, err := c.Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Close()
		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		type item struct {
			name  string
			bytes int
		}
		var items []item
		total := 0
		for _, tl := range res.Tools {
			b, _ := json.Marshal(tl)
			items = append(items, item{name: tl.Name, bytes: len(b)})
			total += len(b)
		}
		sort.Slice(items, func(i, j int) bool { return items[i].bytes > items[j].bytes })
		t.Logf("[%s] tools=%d, total schema bytes=%d (~%d tokens)", label, len(items), total, total/3)
		for _, it := range items[:min(5, len(items))] {
			t.Logf("  %-22s %5d bytes", it.name, it.bytes)
		}
		return total
	}
	allB := measure("combined", s.MCP())
	coreB := measure("core-direct", s.CoreMCP())
	studioB := measure("studio-deferred", s.StudioMCP())
	if coreB >= allB-1200 {
		t.Errorf("expected CoreMCP (%d B) to offload studio tools vs combined (%d B)", coreB, allB)
	}
	if coreB > 11500 {
		t.Errorf("expected CoreMCP (%d B) to stay lean under 11.5KB", coreB)
	}
	if studioB < 1200 {
		t.Errorf("expected studio schemas (%d B) to be isolated in StudioMCP", studioB)
	}
}

func TestSkillReadAndWeakModelCardFloor(t *testing.T) {
	cs, ui, _ := setup(t)

	// 1. Progressive skill_read returns rich design playbook on demand.
	txt, isErr := call(t, cs, "skill_read", map[string]any{"id": "agent-lite-design"})
	if isErr || !strings.Contains(txt, "2/3") || !strings.Contains(txt, "V6") {
		t.Fatalf("skill_read(agent-lite-design) unexpected: isErr=%v txt=%q", isErr, txt)
	}
	// Empty ID returns catalog list cleanly.
	listTxt, isErr := call(t, cs, "skill_read", map[string]any{"id": ""})
	if isErr || !strings.Contains(listTxt, "agent-lite-app-builder") {
		t.Fatalf("skill_read('') unexpected: isErr=%v txt=%q", isErr, listTxt)
	}

	// 2. Weak-model safety floor auto-heals rainbow tone, pie->donut, and fill.value->fill.prompt!
	n0 := len(ui.cards)
	txt, isErr = call(t, cs, "show_card", map[string]any{"card": map[string]any{
		"title": "Rainbow Recovery",
		"tone":  "neon-green",
		"blocks": []map[string]any{
			{"type": "chart", "chart": map[string]any{
				"kind":   "pie",
				"labels": []string{"A", "B"},
				"series": []map[string]any{{"values": []float64{40, 60}}},
			}},
		},
		"actions": []map[string]any{
			{"label": "Try it", "kind": "fill", "value": "帮我建个小应用："},
		},
	}})
	if isErr || len(ui.cards) != n0+1 {
		t.Fatalf("expected weak-model auto-heal to accept card, got isErr=%v txt=%q", isErr, txt)
	}
	got := ui.cards[len(ui.cards)-1]
	if got.Tone != "slate" && got.Tone != "moss" {
		t.Errorf("expected canonical V6 seed tone, got %q", got.Tone)
	}
	if got.Blocks[0].Chart.Kind != "donut" {
		t.Errorf("expected pie->donut normalization, got %q", got.Blocks[0].Chart.Kind)
	}
	if got.Actions[0].Prompt != "帮我建个小应用：" || got.Actions[0].ID == "" {
		t.Errorf("expected fill.value->prompt + auto ID, got %+v", got.Actions[0])
	}

	// 3. Pathological kitchen-sink card (>4 KPIs) is rejected with actionable UX split guidance.
	var tooMany []map[string]any
	for i := 0; i < 6; i++ {
		tooMany = append(tooMany, map[string]any{"label": "M", "value": "1"})
	}
	txt, isErr = call(t, cs, "show_card", map[string]any{"card": map[string]any{
		"title":  "Overcrowded",
		"blocks": []map[string]any{{"type": "kpi_grid", "kpis": tooMany}},
	}})
	if !isErr || !strings.Contains(txt, "max 4") {
		t.Errorf("expected design floor rejection for 6 KPIs, got isErr=%v txt=%q", isErr, txt)
	}

	// 4. Weak-model show_chips floor keeps valid IDs when mixed with a tool name.
	_, isErr = call(t, cs, "show_chips", map[string]any{"chips": []map[string]any{{"id": "quick_calc"}, {"id": "todo:list"}}})
	if isErr || len(ui.chips) != 1 || ui.chips[0].ID != "todo:list" {
		t.Errorf("expected show_chips mixed-valid recovery, got isErr=%v chips=%+v", isErr, ui.chips)
	}

	// 5. Forgiving plugin_validate accepts short view ID + extra "label" + op "max".
	txt, isErr = call(t, cs, "plugin_validate", map[string]any{"bundle": map[string]any{
		"manifest": map[string]any{"id": "dev-hub", "name": "Dev Hub", "tone": "teal", "board": map[string]any{
			"id": "dev-board", "title": "Dev Hub",
			"slots": []map[string]any{{"fragment_id": "overview", "label": "Overview", "row": 0, "col_span": 8}},
		}},
		"schema": map[string]any{"collections": []map[string]any{
			{"name": "items", "fields": []map[string]any{{"name": "title", "type": "text"}, {"name": "score", "type": "number"}}},
		}},
		"views": map[string]any{"views": []map[string]any{
			{"id": "overview", "label": "Overview", "template": "master_detail", "collection": "items", "title_field": "title", "preferred_width": 520,
				"summary_kpis": []map[string]any{{"label": "Peak", "op": "max", "field": "score"}}},
		}},
	}})
	if isErr || !strings.Contains(txt, "OK") {
		t.Errorf("expected plugin_validate flexible healing to succeed, got isErr=%v txt=%q", isErr, txt)
	}
}

func TestWorkerMCPSandboxAndBGTaskRead(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, sh)
	d, err := apps.Open(st, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	ui := &fakeUI{}
	s := New(d, capability.New(), ui)
	bgDir := t.TempDir()
	s.SetBGArtifactDir(bgDir)

	// 1. WorkerMCP must exclude foreground UI tools and clipboard history readers,
	// while retaining data, skill_read, quick_calc, and L2 studio tools.
	ctx := context.Background()
	ct, stt := mcp.NewInMemoryTransports()
	if _, err := s.WorkerMCP().Connect(ctx, stt, nil); err != nil {
		t.Fatal(err)
	}
	wClient := mcp.NewClient(&mcp.Implementation{Name: "worker-test"}, nil)
	wcs, err := wClient.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer wcs.Close()

	wRes, err := wcs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	wSet := map[string]bool{}
	for _, tl := range wRes.Tools {
		wSet[tl.Name] = true
	}
	for _, forbidden := range []string{"show_chips", "show_card", "open_fragment", "update_fragment", "close_fragment", "bg_task_read", "clip_list", "clip_search", "clip_read"} {
		if wSet[forbidden] {
			t.Errorf("WorkerMCP must not expose foreground/private tool %q", forbidden)
		}
	}
	for _, required := range []string{"skill_read", "memory", "web_search", "quick_calc", "todo_list", "todo_add", "note_add", "plugin_templates", "plugin_validate", "plugin_create", "plugin_records"} {
		if !wSet[required] {
			t.Errorf("WorkerMCP missing required worker tool %q", required)
		}
	}

	// Worker data writes must stay silent (no unsolicited foreground ShowCard popups).
	if txt, isErr := call(t, wcs, "note_add", map[string]any{"text": "BG worker note\nQuiet write"}); isErr {
		t.Fatalf("worker note_add failed: %q", txt)
	}
	if len(d.Notes.Recent("BG worker", 0)) != 1 {
		t.Errorf("expected worker note saved in store")
	}
	if len(ui.cards) != 0 {
		t.Errorf("expected 0 foreground UI cards from worker write, got %d", len(ui.cards))
	}

	// Worker memory access must be strictly read-only (blocks event pollution).
	ms := memory.Open(t.TempDir())
	s.SetMemoryStore(ms)
	if _, err := ms.Write("event", "launch", "# Launch\n- Date: 12/28"); err != nil {
		t.Fatal(err)
	}
	if txt, isErr := call(t, wcs, "memory", map[string]any{"action": "read", "scope": "event", "name": "launch"}); isErr || !strings.Contains(txt, "12/28") {
		t.Fatalf("worker memory read should succeed: isErr=%v txt=%q", isErr, txt)
	}
	for _, act := range []string{"write", "append", "archive"} {
		txt, isErr := call(t, wcs, "memory", map[string]any{"action": act, "scope": "event", "name": "rogue", "content": "# Rogue"})
		if !isErr || !strings.Contains(txt, "read-only") {
			t.Errorf("worker memory %s should be blocked read-only; got isErr=%v txt=%q", act, isErr, txt)
		}
	}

	// 2. bg_task_read on CoreMCP must read valid deliverables and block path traversal.
	coreCT, coreST := mcp.NewInMemoryTransports()
	if _, err := s.CoreMCP().Connect(ctx, coreST, nil); err != nil {
		t.Fatal(err)
	}
	mClient := mcp.NewClient(&mcp.Implementation{Name: "main-test"}, nil)
	mcs, err := mClient.Connect(ctx, coreCT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mcs.Close()

	taskDir := filepath.Join(bgDir, "bg-1")
	if err := os.MkdirAll(taskDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "result.md"), []byte("# Deep Report\n\nAll metrics verified."), 0o600); err != nil {
		t.Fatal(err)
	}

	txt, isErr := call(t, mcs, "bg_task_read", map[string]any{"task_id": "bg-1"})
	if isErr || !strings.Contains(txt, "Deep Report") {
		t.Fatalf("bg_task_read(bg-1) unexpected: isErr=%v txt=%q", isErr, txt)
	}
	// Custom output_file registered via SetBGTaskLookup must also resolve cleanly!
	customOut := filepath.Join(t.TempDir(), "deliverables", "custom-report.md")
	_ = os.MkdirAll(filepath.Dir(customOut), 0o700)
	_ = os.WriteFile(customOut, []byte("# Custom Deliverable\n\nVerified custom output_file."), 0o600)
	s.SetBGTaskLookup(func(taskID string) (string, bool) {
		if taskID == "bg-2" {
			return customOut, true
		}
		return "", false
	})
	if txt2, isErr2 := call(t, mcs, "bg_task_read", map[string]any{"task_id": "bg-2"}); isErr2 || !strings.Contains(txt2, "Custom Deliverable") {
		t.Fatalf("bg_task_read(bg-2) custom output_file failed: isErr=%v txt=%q", isErr2, txt2)
	}
	for _, bad := range []string{"../secret", "bg-1/../../etc/passwd", "arbitrary", ""} {
		_, isErr = call(t, mcs, "bg_task_read", map[string]any{"task_id": bad})
		if !isErr {
			t.Errorf("bg_task_read(%q) should have rejected invalid task_id", bad)
		}
	}
	_, isErr = call(t, mcs, "bg_task_read", map[string]any{"task_id": "bg-99"})
	if !isErr {
		t.Errorf("bg_task_read(bg-99) should fail when output file does not exist")
	}
}

// Exercise the HTTP handler without requiring a loopback listener.
type webTestTransport struct{ http.Handler }

func (h webTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

func TestWebSearchAndFetch(t *testing.T) {
	var gotAuth string
	var gotSearch dsSearchRequest
	var gotFetch dsFetchRequest

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/tools/search":
			if err := json.NewDecoder(r.Body).Decode(&gotSearch); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if gotSearch.Query == "trigger-error" {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(dsSearchResponse{
				Results: []dsSearchResult{
					{
						Title:    "DeepSeek Search API",
						SiteName: "DeepSeek",
						Date:     "2026-11-12T16:00:00+00:00",
						URL:      "https://api-docs.deepseek.com/tools/search",
						Summary:  "Standalone search endpoint returning ranked results.",
					},
				},
			})
		case "/v1/tools/fetch":
			if err := json.NewDecoder(r.Body).Decode(&gotFetch); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(dsFetchResponse{
				Title:   "DeepSeek Docs",
				Content: "# Quick Start\n\nUse POST /v1/tools/fetch.",
			})
		default:
			http.NotFound(w, r)
		}
	})

	st, _ := store.Open(t.TempDir())
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, sh)
	d, err := apps.Open(st, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	s := New(d, capability.New(), &fakeUI{})
	apiKey := ""
	s.SetWebSearch(func() string { return apiKey })
	s.SetWebSearchBaseURL("https://search.test")
	s.webClient = &http.Client{Transport: webTestTransport{handler}}
	t.Setenv("DEEPSEEK_API_KEY", "")

	ct, stt := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.CoreMCP().Connect(ctx, stt, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "web-test"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	// 1. Missing args -> actionable error.
	if _, isErr := call(t, cs, "web_search", map[string]any{}); !isErr {
		t.Errorf("expected error when both query and url are empty")
	}

	// 2. Missing API key -> clear configuration message.
	txt, isErr := call(t, cs, "web_search", map[string]any{"query": "test"})
	if !isErr || !strings.Contains(txt, "API key") {
		t.Errorf("expected missing API key error, got isErr=%v txt=%q", isErr, txt)
	}

	// 3. Dynamic API key update takes effect immediately for search.
	apiKey = "sk-test-secret-key-123456"
	longQuery := strings.Repeat("检", 150)
	txt, isErr = call(t, cs, "web_search", map[string]any{"query": longQuery, "count": 99})
	if isErr {
		t.Fatalf("web_search(query) failed: %q", txt)
	}
	if gotAuth != "Bearer "+apiKey {
		t.Errorf("unexpected Authorization header: %q", gotAuth)
	}
	if len([]rune(gotSearch.Query)) != maxWebQueryRunes {
		t.Errorf("expected query truncated to %d runes, got %d", maxWebQueryRunes, len([]rune(gotSearch.Query)))
	}
	if gotSearch.Count != maxWebSearchCount {
		t.Errorf("expected count clamped to %d, got %d", maxWebSearchCount, gotSearch.Count)
	}
	if !strings.Contains(txt, "DeepSeek Search API") || !strings.Contains(txt, "2026-11-12") {
		t.Errorf("unexpected search output: %q", txt)
	}

	// 4. URL fetch mode.
	txt, isErr = call(t, cs, "web_search", map[string]any{"url": "https://api-docs.deepseek.com/"})
	if isErr || gotFetch.URL != "https://api-docs.deepseek.com/" || !strings.Contains(txt, "# DeepSeek Docs") {
		t.Errorf("web_search(url) unexpected: isErr=%v url=%q txt=%q", isErr, gotFetch.URL, txt)
	}

	// 5. Rejects invalid URLs & credentials in URL.
	for _, bad := range []string{"file:///etc/passwd", "https://user:pass@example.com/a"} {
		if _, isErr := call(t, cs, "web_search", map[string]any{"url": bad}); !isErr {
			t.Errorf("expected web_search(url=%q) to fail", bad)
		}
	}

	// 6. Upstream HTTP error never leaks the API key.
	txt, isErr = call(t, cs, "web_search", map[string]any{"query": "trigger-error"})
	if !isErr || !strings.Contains(txt, "rate limit exceeded") || strings.Contains(txt, apiKey) {
		t.Errorf("unexpected upstream error output: isErr=%v txt=%q", isErr, txt)
	}
}

func TestWebSearchLive(t *testing.T) {
	if os.Getenv("AGENT_LITE_LIVE_WEB") != "1" {
		t.Skip("set AGENT_LITE_LIVE_WEB=1 to run live DeepSeek Search/Fetch test")
	}
	home, _ := os.UserHomeDir()
	raw, err := os.ReadFile(filepath.Join(home, ".agent_lite", "setting.json"))
	if err != nil {
		t.Fatalf("read setting.json: %v", err)
	}
	var cfg struct {
		DeepSeekAPIKey string `json:"deepseek_api_key"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || strings.TrimSpace(cfg.DeepSeekAPIKey) == "" {
		t.Fatalf("missing deepseek_api_key in ~/.agent_lite/setting.json")
	}

	st, _ := store.Open(t.TempDir())
	d, err := apps.Open(st, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	s := New(d, capability.New(), &fakeUI{})
	s.SetWebSearch(func() string { return cfg.DeepSeekAPIKey })

	ct, stt := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.CoreMCP().Connect(ctx, stt, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "live-web"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	txt, isErr := call(t, cs, "web_search", map[string]any{"query": "DeepSeek API search pricing", "count": 2})
	if isErr || !strings.Contains(txt, "http") {
		t.Fatalf("live search failed: isErr=%v txt=%q", isErr, txt)
	}
	t.Logf("LIVE SEARCH:\n%s", truncateRunesWithEllipsis(txt, 500))

	txt, isErr = call(t, cs, "web_search", map[string]any{"url": "https://api-docs.deepseek.com/news/news261113/"})
	if isErr || !strings.Contains(txt, "DeepSeek") {
		t.Fatalf("live fetch failed: isErr=%v txt=%q", isErr, txt)
	}
	t.Logf("LIVE FETCH:\n%s", truncateRunesWithEllipsis(txt, 500))
}
