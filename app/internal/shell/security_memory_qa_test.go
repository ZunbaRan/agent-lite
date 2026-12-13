package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bgmgr"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
)

func TestP0_8_ShellStrictProjectIsolation(t *testing.T) {
	e := newEnv(t)
	memDir := t.TempDir()
	memStore := memory.Open(memDir)
	sdb, err := memory.OpenSessionDB(filepath.Join(memDir, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()
	e.s.mem = memStore
	e.s.sessDB = sdb
	e.s.autoWiki = memory.NewAutoWikiEngine(memStore, sdb, memory.AutoWikiConfig{})

	pub, _ := memStore.CreateProjectSpace("open-proj", "开放项目", "general", "Public description")
	sec, _ := memStore.CreateProjectSpace("secret-proj", "高度机密项目", "matter", "TOPSECRET_CANARY_42")
	if err := memStore.SetProjectScope(sec.ID, "isolated"); err != nil {
		t.Fatalf("SetProjectScope: %v", err)
	}
	secTodos, _, _ := e.s.data.Todos.Add(apps.NewTodo{Title: "机密待办 TOPSECRET_TODO"})
	if len(secTodos) > 0 {
		_, _ = e.s.data.Todos.SetScheduleMeta(secTodos[0].ID, nil, nil, sec.ID, "", nil)
	}
	pubTodos, _, _ := e.s.data.Todos.Add(apps.NewTodo{Title: "公开待办 PUBLIC_TODO"})
	if len(pubTodos) > 0 {
		_, _ = e.s.data.Todos.SetScheduleMeta(pubTodos[0].ID, nil, nil, pub.ID, "", nil)
	}

	// Record long Chinese main transcript to also test UTF-8 safe tail truncation.
	_, _ = sdb.RecordMessage(memory.SessionLogEntry{
		SessionID: mainSessionID, SessionKind: "main", Role: "user",
		Content: strings.Repeat("主聊中文长文本记录测试", 300), CreatedAt: time.Now().Add(-10 * time.Minute),
	})
	_, _ = sdb.RecordMessage(memory.SessionLogEntry{
		SessionID: "side-sec", SessionKind: "side", BoundProjects: []string{sec.ID}, Role: "user",
		Content: "高度机密项目 TOPSECRET_CANARY_42 对话内容", CreatedAt: time.Now().Add(-10 * time.Minute),
	})

	snap := e.s.BuildReadOnlyIdeasSnapshot()
	if !utf8.ValidString(snap) {
		t.Fatalf("BuildReadOnlyIdeasSnapshot produced invalid UTF-8")
	}
	if strings.Contains(snap, "TOPSECRET_CANARY_42") || strings.Contains(snap, "TOPSECRET_TODO") || strings.Contains(snap, "高度机密项目") {
		t.Fatalf("isolated project leaked into BuildReadOnlyIdeasSnapshot:\n%s", snap)
	}
	if !strings.Contains(snap, "PUBLIC_TODO") || !strings.Contains(snap, "开放项目") {
		t.Fatalf("expected public project/todo in BuildReadOnlyIdeasSnapshot, got:\n%s", snap)
	}

	// Main Chat autoRecallPrefix must NOT leak isolated project even if mentioned.
	e.s.sess.activeID = mainSessionID
	recall := e.s.autoRecallPrefix("高度机密项目 TOPSECRET_CANARY_42")
	if strings.Contains(recall, "TOPSECRET_CANARY_42") || strings.Contains(recall, "高度机密项目") {
		t.Fatalf("isolated project leaked into Main Chat autoRecallPrefix:\n%s", recall)
	}
}

func TestP0_9_SettingsConcurrentRaceAndMaxThinking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "setting.json")
	st, err := loadSettings(nil, path)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}

	// Verify "max" thinking persists cleanly across reload.
	st.update(func(s *Settings) {
		s.Thinking = "max"
	})
	reloaded, err := loadSettings(nil, path)
	if err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	if got := reloaded.get().Thinking; got != "max" {
		t.Fatalf("expected Thinking='max' to persist across restart, got %q", got)
	}

	// Concurrent map mutations + reads + atomic saves under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				st.update(func(s *Settings) {
					s.Used["cap-"+string(rune('a'+id))]++
					if s.CardGroups == nil {
						s.CardGroups = map[string]string{}
					}
					s.CardGroups["card-1"] = "personal"
					if s.CardSizes == nil {
						s.CardSizes = map[string][2]int{}
					}
					s.CardSizes["card-1"] = [2]int{400 + i, 300}
					s.PinnedApps = append(s.PinnedApps[:0], "todo", "notes")
				})
				snap := st.get()
				snap.Used["mutated-copy"] = 999
				snap.CardGroups["mutated-copy"] = "x"
			}
		}(g)
	}
	wg.Wait()

	// Final persisted file must be valid JSON.
	if _, err := loadSettings(nil, path); err != nil {
		t.Fatalf("settings file corrupted after concurrent saves: %v", err)
	}
}

func TestP0_10_ClipboardPausePrivacyGuard(t *testing.T) {
	last := 10
	wasPaused := false

	// Normal copy triggers capture.
	if !clipPollStep(false, 11, &last, &wasPaused) {
		t.Fatalf("expected normal copy to capture")
	}
	// Pause and copy secret (count advances 11 -> 12 -> 13).
	if clipPollStep(true, 12, &last, &wasPaused) {
		t.Fatalf("must not capture while paused")
	}
	if clipPollStep(true, 13, &last, &wasPaused) {
		t.Fatalf("must not capture while paused")
	}
	// Copy right before resume (count 14) and resume: MUST NOT retroactively capture!
	if clipPollStep(false, 14, &last, &wasPaused) {
		t.Fatalf("must not retroactively capture copy made during pause on resume")
	}
	if last != 14 {
		t.Fatalf("expected last synced to 14 on resume, got %d", last)
	}
	// Next copy AFTER resume (count 15) captures normally.
	if !clipPollStep(false, 15, &last, &wasPaused) {
		t.Fatalf("expected new copy after resume to capture")
	}
}

func TestP1_11_SessionScopedA2AToolPrivacy(t *testing.T) {
	e := newEnv(t)
	e.s.a2aConfirm = func(_ context.Context, _ mcpserver.ConfirmRequest) bool { return false }
	e.s.a2aMu.Lock()
	e.s.a2aTurn = a2aTurnState{
		active:    true,
		sessionID: mainSessionID,
		fromName:  "PeerBot",
		fromAddr:  "192.168.1.9:19820",
		subject:   "Need files",
		kind:      "question",
	}
	e.s.a2aMu.Unlock()

	// Main session sensitive tool is blocked when owner declines.
	if block, _ := e.s.CheckA2AToolPrivacyForSession(mainSessionID, "read", map[string]any{"path": "/tmp/a"}); !block {
		t.Fatalf("expected A2A privacy gate to block sensitive tool on main session")
	}
	// Concurrent Workbench/Side Chat MUST NOT be blocked by main's A2A turn!
	if block, reason := e.s.CheckA2AToolPrivacyForSession("side-workbench-1", "read", map[string]any{"path": "/tmp/a"}); block {
		t.Fatalf("main A2A turn leaked and blocked concurrent workbench: %s", reason)
	}
}

type cancellingBGBackend struct {
	*agent.Fake
	mu        sync.Mutex
	tasks     []agent.BGTask
	cancelled []string
}

func (b *cancellingBGBackend) BGTasks() []agent.BGTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]agent.BGTask, len(b.tasks))
	copy(out, b.tasks)
	return out
}

func (b *cancellingBGBackend) CancelBGTask(id string, all bool) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cancelled = append(b.cancelled, id)
	return []string{id}
}

func (b *cancellingBGBackend) SteerBGTask(string, string, string) error { return nil }
func (b *cancellingBGBackend) ReadBGOutput(string) (string, error)      { return "", nil }

type recordingCronBackend struct {
	*agent.Fake
	mu      sync.Mutex
	prompts []string
}

func (b *recordingCronBackend) Prompt(text string) error {
	b.mu.Lock()
	b.prompts = append(b.prompts, text)
	b.mu.Unlock()
	return nil
}

func (b *recordingCronBackend) promptCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.prompts)
}

func TestP1_12_13_SchedulesDeliveryCronCleanupAndBGWatchdog(t *testing.T) {
	e := newEnv(t)
	memStore := memory.Open(t.TempDir())
	e.s.mem = memStore

	// 1. ActionNotify with DeliveryMode="inbox" writes to Inbox!
	sc, err := e.s.data.Schedules.Add(apps.NewSchedule{
		Title:        "Morning Digest",
		Kind:         apps.ScheduleInterval,
		Action:       apps.ActionNotify,
		DeliveryMode: "inbox",
		Interval:     time.Minute,
		Prompt:       "Daily summary body",
	})
	if err != nil {
		t.Fatalf("Schedules.Add: %v", err)
	}
	e.s.scheduleFired(sc)
	inboxItems := e.s.data.Inbox.List("all", "all")
	foundInbox := false
	for _, it := range inboxItems {
		if it.Title == "Morning Digest" && strings.Contains(it.Body, "Daily summary body") {
			foundInbox = true
		}
	}
	if !foundInbox {
		t.Fatalf("expected DeliveryMode='inbox' to write to Inbox, got %+v", inboxItems)
	}

	// 2. Ephemeral cron-* session records single History entry and cleans up backend + dir on TurnDone.
	sc2, err := e.s.data.Schedules.Add(apps.NewSchedule{
		Title:        "Cron Prompt",
		Kind:         apps.ScheduleInterval,
		Action:       apps.ActionPrompt,
		DeliveryMode: "inbox",
		Interval:     time.Minute,
		Prompt:       "Check status",
	})
	if err != nil {
		t.Fatalf("Schedules.Add 2: %v", err)
	}
	cronSessID := "cron-" + sc2.ID
	cronBackend := &recordingCronBackend{Fake: agent.NewFake()}
	e.s.backendFactory = func(sessionID, sessionDir, bgDir string) (agent.Backend, error) {
		return cronBackend, nil
	}
	e.s.scheduleFired(sc2)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cronBackend.promptCount() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cronBackend.promptCount() != 1 {
		t.Fatalf("expected cron prompt dispatched once, got %d", cronBackend.promptCount())
	}
	// Simulate cron TurnDone event directly.
	e.s.applySessionEvent(cronSessID, agent.Event{Kind: agent.TextDelta, Text: "Status is green"})
	e.s.applySessionEvent(cronSessID, agent.Event{Kind: agent.TurnDone})

	gotSc2, _ := e.s.data.Schedules.Get(sc2.ID)
	if len(gotSc2.History) != 1 {
		t.Fatalf("expected exactly 1 History entry (no double recording), got %d: %+v", len(gotSc2.History), gotSc2.History)
	}
	// Wait for async cleanupCronSession (both backend map entry and session dir).
	cronDir := filepath.Join(memStore.Root(), "sessions", memory.SanitizeSlug(cronSessID))
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.sessRT.mu.Lock()
		_, stillThere := e.s.sessRT.backends[cronSessID]
		e.s.sessRT.mu.Unlock()
		_, statErr := os.Stat(cronDir)
		if !stillThere && os.IsNotExist(statErr) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.s.sessRT.mu.Lock()
	_, stillThere := e.s.sessRT.backends[cronSessID]
	e.s.sessRT.mu.Unlock()
	if stillThere {
		t.Fatalf("expected ephemeral cron backend %s to be cleaned up after TurnDone", cronSessID)
	}
	if _, err := os.Stat(cronDir); !os.IsNotExist(err) {
		t.Fatalf("expected ephemeral cron dir %s to be removed", cronDir)
	}

	// 3. checkBGWatchdog detects cross-turn spin loop (omitting TurnCount) AND cancels worker!
	e2 := newEnv(t)
	bgStore, err := bgmgr.Open(t.TempDir(), bgmgr.WatchdogConfig{
		StallTimeout:       5 * time.Minute,
		MaxConsecutiveErrs: 5,
		MaxRepeatedSteps:   3,
	})
	if err != nil {
		t.Fatalf("bgmgr.Open: %v", err)
	}
	cbg := &cancellingBGBackend{Fake: agent.NewFake()}
	e2.s.backend = cbg
	e2.s.bgStore = bgStore

	for turn := 1; turn <= 3; turn++ {
		cbg.mu.Lock()
		cbg.tasks = []agent.BGTask{{
			ID: "bg-spin-1", Title: "Spinning Worker", Status: "running",
			OriginSessionID: mainSessionID, ActiveTool: "web_search",
			ToolCallCount: turn, TurnCount: turn,
		}}
		cbg.mu.Unlock()
		e2.s.checkBGWatchdog()
	}
	cbg.mu.Lock()
	cancelled := append([]string(nil), cbg.cancelled...)
	cbg.mu.Unlock()
	if len(cancelled) == 0 || cancelled[0] != "bg-spin-1" {
		t.Fatalf("expected watchdog to cancel spinning worker bg-spin-1, cancelled=%v", cancelled)
	}
}
