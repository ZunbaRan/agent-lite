package shell

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/store"
)

type fakeBGBackend struct {
	*agent.Fake
	mu        sync.Mutex
	tasks     []agent.BGTask
	outputs   map[string]string
	cancelled []string
}

func (f *fakeBGBackend) BGTasks() []agent.BGTask {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]agent.BGTask, len(f.tasks))
	copy(out, f.tasks)
	return out
}

func (f *fakeBGBackend) CancelBGTask(id string, all bool) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for i := range f.tasks {
		if (all || f.tasks[i].ID == id) && isBGActive(f.tasks[i].Status) {
			f.tasks[i].Status = "cancelled"
			ids = append(ids, f.tasks[i].ID)
		}
	}
	f.cancelled = append(f.cancelled, ids...)
	return ids
}

func (f *fakeBGBackend) SteerBGTask(id, message, delivery string) error {
	return nil
}

func (f *fakeBGBackend) ReadBGOutput(id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.outputs[id]; ok {
		return s, nil
	}
	return "", fmt.Errorf("no output for %s", id)
}

type countProactiveSuggester struct {
	mu    sync.Mutex
	calls int
}

func (c *countProactiveSuggester) SuggestNext(context.Context, agent.SuggestContext) (agent.NextSuggestions, error) {
	return agent.NextSuggestions{}, nil
}

func (c *countProactiveSuggester) CompleteDraft(context.Context, string, agent.SuggestContext) (string, error) {
	return "", nil
}

func (c *countProactiveSuggester) DecideProactive(context.Context, agent.ProactiveContext) (agent.ProactiveDecision, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return agent.ProactiveDecision{}, nil
}

func TestBGStatusStripAndTasksCard(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, sh)
	data, err := apps.Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	bg := &fakeBGBackend{
		Fake: agent.NewFake(),
		tasks: []agent.BGTask{
			{ID: "bg-1", Title: "Q4 Competitor Audit", Status: "completed", Model: "deepseek-v4-flash", ElapsedMs: 18400, TurnCount: 3, ToolCallCount: 4, TotalTokens: 3200, OutputFile: "/tmp/bg-1/result.md", Summary: "Key pricing findings ready."},
			{ID: "bg-2", Title: "Build Habit Tracker App", Status: "running", Model: "deepseek-v4-flash", ActiveTool: "plugin_create", ElapsedMs: 6200, TurnCount: 2, ToolCallCount: 2},
		},
		outputs: map[string]string{
			"bg-1": "# Q4 Competitor Audit\n\n- Three pricing tiers compared.\n- Recommendation: launch annual plan.",
		},
	}
	s, err := New(Options{Data: data, Registry: capability.New(), Bus: bus.New(), Backend: bg, Dir: dir, HasKey: true, PiOK: true})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Panel shows compact live BG status strip and opens builtin:tasks on click.
	pt := ui.NewTester(s.PanelView, panelW, panelH)
	settle(pt)
	if !pt.HasText("Build Habit Tracker App") || !pt.HasText("plugin_create") {
		t.Fatalf("expected live BG status strip in PanelView; texts=%q", pt.Texts())
	}
	if err := pt.Click("Background tasks: Build Habit Tracker App"); err != nil {
		t.Fatalf("click BG strip: %v", err)
	}
	f := s.frags.byID("builtin:tasks")
	if f == nil {
		t.Fatalf("expected builtin:tasks card to open")
	}

	// 2. builtin:tasks card renders running + completed tasks, supports Open report and Cancel.
	ft := ui.NewTester(f.view, 368, 490)
	settle(ft)
	for _, want := range []string{"1 running · 1 finished", "Build Habit Tracker App", "Q4 Competitor Audit", "Open report", "Cancel"} {
		if !ft.HasText(want) {
			t.Errorf("builtin:tasks missing %q; texts=%q", want, ft.Texts())
		}
	}

	if err := ft.Click("Open report"); err != nil {
		t.Fatalf("click Open report: %v", err)
	}
	ft.Frame()
	var pinned *fragment
	for _, fr := range s.frags.open {
		if fr.pinnedCard != nil && fr.pinnedCard.Title == "Q4 Competitor Audit" {
			pinned = fr
			break
		}
	}
	if pinned == nil {
		t.Fatalf("expected Open report to pin deliverable card on desktop")
	}

	if err := ft.Click("Cancel"); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	ft.Frame()
	if s.runningBGCount() != 0 {
		t.Fatalf("expected runningBGCount=0 after Cancel, got %d", s.runningBGCount())
	}
	if len(bg.cancelled) != 1 || bg.cancelled[0] != "bg-2" {
		t.Fatalf("expected bg-2 cancelled, got %v", bg.cancelled)
	}
}

func TestAutonomousBGWakeupTurn(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	fake := agent.NewFake()
	sug := &countProactiveSuggester{}
	s, err := New(Options{Data: data, Registry: capability.New(), Bus: bus.New(), Backend: fake, Suggester: sug, Dir: dir, HasKey: true, PiOK: true})
	if err != nil {
		t.Fatal(err)
	}
	s.pro.userTurns = 1 // inside turns 1..5 where proactive hook would normally run

	// Simulate an autonomous reactive wakeup from pi-go ext/bgworker while idle.
	s.applyEvent(agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	if !s.chat.running || !s.bgWakeupTurn {
		t.Fatalf("expected autonomous turn active; running=%v bgWakeup=%v", s.chat.running, s.bgWakeupTurn)
	}
	s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "bg_task_read", ToolID: "r1", Args: `{"task_id":"bg-1"}`})
	s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "bg_task_read", ToolID: "r1", Result: "# Report"})
	s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "后台报告整理完毕，要点已生成。"})
	s.applyEvent(agent.Event{Kind: agent.StatusChg, Status: agent.Ready})
	s.applyEvent(agent.Event{Kind: agent.TurnDone})

	if s.chat.running || s.bgWakeupTurn {
		t.Fatalf("expected turn settled; running=%v bgWakeup=%v", s.chat.running, s.bgWakeupTurn)
	}
	if tr := s.shownTurn(); tr == nil || !strings.Contains(tr.prompt, "background task") || !tr.done {
		t.Fatalf("expected trace turn for background wakeup, got %+v", tr)
	}
	foundMsg := false
	for _, m := range s.chat.msgs {
		if m.role == roleAgent && strings.Contains(m.text, "后台报告整理完毕") && m.done {
			foundMsg = true
		}
	}
	if !foundMsg {
		t.Fatalf("expected finished agent bubble from autonomous wakeup")
	}
	// Proactive hook must NOT fire on autonomous background wakeup turns.
	time.Sleep(80 * time.Millisecond)
	sug.mu.Lock()
	calls := sug.calls
	sug.mu.Unlock()
	if calls != 0 {
		t.Errorf("expected DecideProactive not called on background wakeup, got %d", calls)
	}
}
