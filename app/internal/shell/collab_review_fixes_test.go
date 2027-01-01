package shell

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
	"agentlite/internal/project"
)

// A turn woken by another user may read the shared project behind the
// conversation, and nothing else of the owner's, without asking. Each tool is
// checked by the parameter it really reads: project_space by "id",
// wiki_manage by "target".
func TestIMForeignGateSharedProjectScope(t *testing.T) {
	e := newEnv(t)
	confirms := 0
	e.s.a2aConfirm = func(context.Context, mcpserver.ConfirmRequest) bool {
		confirms++
		return false
	}
	const sid, backing = "im-bot-review-dm", "t-sharedaaaa"
	defer e.s.BeginIMForeignTurn(IMForeignTurnScope{
		SessionID: sid, FromName: "大周", FromHandle: "dazhou", ConvID: "dm-1", BackingProjID: backing,
	})()

	type call struct {
		tool  string
		input map[string]any
	}
	for _, c := range []call{
		{"mcp__studio__project_space", map[string]any{"action": "read_notes", "id": backing}},
		{"mcp__studio__project_space", map[string]any{"action": "read_rules", "id": backing}},
		{"mcp__studio__project_space", map[string]any{"action": "read_subpage", "id": backing, "filename": "issues"}},
		{"mcp__studio__project_space", map[string]any{"action": "read_deliverable", "id": " " + backing + " ", "filename": "report.md"}},
		{"mcp__worker__project_space", map[string]any{"action": "LIST_DELIVERABLES", "id": backing}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "index", "target": "project:" + backing}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "read", "target": "project:" + backing, "slug": "_index"}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "search", "target": "project:" + backing, "query": "付款"}},
	} {
		if block, reason := e.s.CheckIMForeignToolPrivacyForSession(sid, c.tool, c.input); block {
			t.Errorf("%s %v on the backing project was blocked: %s", c.tool, c.input, reason)
		}
	}
	if confirms != 0 {
		t.Fatalf("reads of the backing project asked the owner %d times", confirms)
	}

	for _, c := range []call{
		// list names every project on this device, whatever ID comes with it.
		{"mcp__studio__project_space", map[string]any{"action": "list"}},
		{"mcp__studio__project_space", map[string]any{"action": "list", "id": backing}},
		{"mcp__studio__project_space", map[string]any{"action": "list", "project_id": backing}},
		// Another project, and the ignored project_id naming the shared one.
		{"mcp__studio__project_space", map[string]any{"action": "read_notes", "id": "p-private"}},
		{"mcp__studio__project_space", map[string]any{"action": "read_notes", "id": "p-private", "project_id": backing}},
		{"mcp__studio__project_space", map[string]any{"action": "read_notes", "project_id": backing}},
		{"mcp__studio__project_space", map[string]any{"action": "read_notes"}},
		// Writes and the old generic read names always ask.
		{"mcp__studio__project_space", map[string]any{"action": "append_note", "id": backing}},
		{"mcp__studio__project_space", map[string]any{"action": "get", "id": backing}},
		// The personal wiki: no target, "personal", or a spoofed project ID.
		{"mcp__studio__wiki_manage", map[string]any{"action": "read", "slug": "profile"}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "read", "target": "personal", "slug": "profile"}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "read", "project_id": backing, "slug": "profile"}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "search", "id": backing, "query": "salary"}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "index", "target": "personal", "project_id": backing}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "read", "target": "project:p-private"}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "read", "target": backing}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "list", "target": "project:" + backing}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "write", "target": "project:" + backing, "slug": "x"}},
		// Safe for an A2A inbox turn, not for a remote controller's prompt.
		{"mcp__lite__skill_read", map[string]any{"id": "personal-skill"}},
		{"skill_read", map[string]any{"id": "personal-skill"}},
		{"mcp__lite__show_card", map[string]any{"title": "x"}},
		{"mcp__lite__close_fragment", map[string]any{"id": "todo:list"}},
	} {
		before := confirms
		block, reason := e.s.CheckIMForeignToolPrivacyForSession(sid, c.tool, c.input)
		if !block || !strings.Contains(reason, "declined") {
			t.Errorf("%s %v must be blocked when the owner declines, got block=%v reason=%q", c.tool, c.input, block, reason)
		}
		if confirms != before+1 {
			t.Errorf("%s %v must ask the owner exactly once, asked %d times", c.tool, c.input, confirms-before)
		}
	}

	// Without a backing project nothing of a project or wiki is exempt.
	const bare = "im-bot-no-project"
	defer e.s.BeginIMForeignTurn(IMForeignTurnScope{SessionID: bare, FromName: "大周", ConvID: "dm-2"})()
	for _, c := range []call{
		{"mcp__studio__project_space", map[string]any{"action": "read_notes", "id": ""}},
		{"mcp__studio__wiki_manage", map[string]any{"action": "read", "target": "project:"}},
	} {
		if block, _ := e.s.CheckIMForeignToolPrivacyForSession(bare, c.tool, c.input); !block {
			t.Errorf("%s %v was allowed with no backing project", c.tool, c.input)
		}
	}

	// The A2A inbox safe list is a separate gate and keeps its entries.
	for _, tool := range []string{"skill_read", "show_card", "close_fragment"} {
		if !a2aAutonomousSafeTools[tool] || isA2APrivacySensitiveTool(tool, "") {
			t.Errorf("%s left the A2A autonomous safe list", tool)
		}
	}
}

// Stopping a delegated thread that is not on screen must answer the approval
// it is waiting for, as stopping the visible turn does. Otherwise the tool
// call stays blocked in confirmForSession until the two-minute timeout.
func TestStopChatSessionRejectsBackgroundApproval(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	s := e.s
	defer s.Close()
	const sid = "remote-stop-thread"
	s.sess.records = append(s.sess.records, SessionRecord{ID: sid, Kind: "workbench", Title: "review"})
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	partial := &message{role: roleAgent, text: "half a reply"}
	st := &cachedChatState{msgs: []*message{partial}, running: true, tool: "read"}
	s.sess.cache[sid] = st
	if s.activeSessID() == sid {
		t.Fatal("the stopped session must be in the background")
	}
	release := s.BeginIMForeignTurn(IMForeignTurnScope{SessionID: sid, FromName: "小周"})
	defer release()

	type verdict struct {
		block  bool
		reason string
	}
	blocked := make(chan verdict, 1)
	go func() {
		block, reason := s.CheckIMForeignToolPrivacyForSession(sid, "read", map[string]any{"path": "/example/only-on-runner"})
		blocked <- verdict{block, reason}
	}()
	pending := func() *confirmCard {
		for _, m := range s.sessionMsgsLocked(sid) {
			if m.confirm != nil {
				return m.confirm
			}
		}
		return nil
	}
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && pending() == nil; {
		time.Sleep(5 * time.Millisecond)
		settle(ct)
	}
	cc := pending()
	if cc == nil || cc.state != confirmPending || s.pendingConfirm() {
		t.Fatal("expected a pending approval on the background thread only")
	}

	if _, err := s.StopChatSession(t.Context(), sid); err != nil {
		t.Fatal(err)
	}
	if cc.state != confirmNo {
		t.Fatalf("approval state after stop = %v, want rejected", cc.state)
	}
	if st.running || st.tool != "" || !partial.done {
		t.Fatalf("stop left the thread unsettled: running=%v tool=%q done=%v", st.running, st.tool, partial.done)
	}
	select {
	case v := <-blocked:
		if !v.block || !strings.Contains(v.reason, "declined") {
			t.Fatalf("stopped approval let the call through: %+v", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the tool call is still waiting for an approval after stop")
	}
	// A second stop finds nothing pending and must not block on the answer.
	if _, err := s.StopChatSession(t.Context(), sid); err != nil {
		t.Fatal(err)
	}
}

// statusBackend is a backend whose reported state the test sets directly.
type statusBackend struct {
	*agent.Fake
	mu     sync.Mutex
	status agent.Status
}

func (b *statusBackend) Status() agent.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *statusBackend) set(st agent.Status) {
	b.mu.Lock()
	b.status = st
	b.mu.Unlock()
}

// After a stop the thread is marked not running at once, while its backend
// is still winding the aborted turn down. Until that ends the relay must not
// call the device idle, take a remote command, or dispatch one; and the late
// settle of the old turn must not close a command dispatched after it.
func TestTaskRelayWaitsForAbortWindDown(t *testing.T) {
	e, _ := setupWorkbenchTestEnv(t)
	s := e.s
	defer s.Close()
	const pid, run, sid = "relay-winddown", "run-1", "relay-winddown-thread"
	s.sess.records = append(s.sess.records, SessionRecord{ID: sid, Kind: "workbench", Project: pid, Title: "review", RelationKind: RelProjectThread})
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	s.sess.cache[sid] = &cachedChatState{}
	if _, err := s.UpdateClaudeProjectConfig(pid, func(c *ClaudeProjectConfig) {
		c.Threads[sid] = ClaudeThreadState{SessionID: sid, RoomTaskRunID: run, Status: ProjThreadIdle, Title: "review"}
	}); err != nil {
		t.Fatal(err)
	}
	backend := &statusBackend{Fake: agent.NewFake(), status: agent.Busy}
	spawned := 0
	s.backendFactory = func(string, string, string) (agent.Backend, error) {
		spawned++
		return backend, nil
	}
	s.sessRT.mu.Lock()
	if s.sessRT.backends == nil {
		s.sessRT.backends = map[string]agent.Backend{}
	}
	s.sessRT.backends[sid] = backend
	s.sessRT.mu.Unlock()

	l := s.liveFor(pid, run, sid)
	l.epoch = 7
	l.deadline = time.Now().Add(time.Minute)
	l.timer = true // inspect the batch without starting a network upload
	if !s.taskRelayBound(l) {
		t.Fatal("test setup: the thread is not bound to the task relay")
	}
	cmd := project.SessionCommand{ClaimID: "claim-1", Action: "send", Body: "继续复核第 6 条", Epoch: 7, Number: 1, Author: project.Member{UID: "u-zhou", Handle: "zhou", DisplayName: "小周"}}

	// (1) Not running by the flag, busy by the backend: not idle.
	if s.isSessionRunningLocked(sid) {
		t.Fatal("test setup: the thread must not be marked running")
	}
	if s.isSessionIdleForTaskRelayLocked(sid) {
		t.Fatal("a thread whose backend is still busy was reported idle")
	}
	if s.dispatchTaskCommand(l, cmd) {
		t.Fatal("a remote command was dispatched into a turn that is winding down")
	}
	if _, foreign := s.IMForeignTurnForSession(sid); foreign || l.active != nil || l.foreignDone != nil || l.awaitingStart || len(backend.PromptsCopy()) != 0 {
		t.Fatalf("a refused dispatch left state behind: active=%v prompts=%v", l.active, backend.PromptsCopy())
	}

	// (2) Idle once the backend has settled; a running flag still wins.
	backend.set(agent.Ready)
	if !s.isSessionIdleForTaskRelayLocked(sid) {
		t.Fatal("a settled thread was not reported idle")
	}
	s.sess.cache[sid].running = true
	if s.isSessionIdleForTaskRelayLocked(sid) {
		t.Fatal("a running thread was reported idle")
	}
	s.sess.cache[sid].running = false
	// A thread with no backend attached is idle, and asking spawns none.
	if !s.isSessionIdleForTaskRelayLocked("never-started-thread") || spawned != 0 {
		t.Fatalf("the idle check spawned %d backends", spawned)
	}

	// (3) A command was dispatched; the aborted turn before it settles late.
	begin := func() {
		t.Helper()
		l.foreignDone = s.BeginIMForeignTurn(IMForeignTurnScope{SessionID: sid, FromName: "小周", BackingProjID: pid})
		active := cmd
		l.active = &active
		l.awaitingStart = true
		l.pending = nil
	}
	begin()
	s.observeTaskEvent(sid, agent.Event{Kind: agent.TurnDone, Aborted: true})
	s.onDelegatedTurnFinishedLocked(sid, true, "")
	s.observeTaskEvent(sid, agent.Event{Kind: agent.StatusChg, Status: agent.Ready})
	if _, foreign := s.IMForeignTurnForSession(sid); !foreign || l.active == nil || l.foreignDone == nil || !l.awaitingStart {
		t.Fatal("the late settle of an earlier turn closed the new remote turn and its privacy scope")
	}
	if len(l.pending) != 0 {
		t.Fatalf("the earlier turn was reported as the command's progress: %+v", l.pending)
	}
	// Its own turn starts, then settles: that one does close it.
	s.observeTaskEvent(sid, agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	if l.awaitingStart || !l.running || len(l.pending) != 1 || l.pending[0].Phase != "running" || l.pending[0].Number != cmd.Number {
		t.Fatalf("the command's own start was not seen: awaiting=%v running=%v pending=%+v", l.awaitingStart, l.running, l.pending)
	}
	s.observeTaskEvent(sid, agent.Event{Kind: agent.TurnDone})
	s.onDelegatedTurnFinishedLocked(sid, false, "")
	if _, foreign := s.IMForeignTurnForSession(sid); foreign || l.active != nil || l.foreignDone != nil || l.awaitingStart {
		t.Fatal("the command's own settle did not close it")
	}

	// (4) A dispatch that fails never starts, and is still cleaned up.
	begin()
	s.onDelegatedDispatchError(sid, "no agent backend available")
	s.runQueued()
	if _, foreign := s.IMForeignTurnForSession(sid); foreign || l.active != nil || l.foreignDone != nil || l.awaitingStart {
		t.Fatal("a failed dispatch left the remote turn open")
	}
}

// The lease end and the heartbeat times come from the server. The refresh
// delay is measured against the server clock of the same reply, so it is the
// same whatever the client clock says.
func TestTaskRefreshDelayIgnoresClientClock(t *testing.T) {
	server := time.Date(2026, 11, 10, 6, 0, 0, 0, time.UTC)
	held := project.TaskSession{Controller: "u-zhou", Epoch: 4, ServerNow: server.Unix(), Until: server.Add(20 * time.Minute).Unix()}
	running := held
	running.Turns = []project.SessionTurn{
		{Epoch: 3, Number: 1, Status: "running", UpdatedAt: server.Add(-time.Hour).UnixMilli()}, // an earlier grant
		{Epoch: 4, Number: 2, Status: "running", UpdatedAt: server.Add(-10 * time.Second).UnixMilli()},
	}
	stale := held
	stale.Turns = []project.SessionTurn{{Epoch: 4, Number: 2, Status: "running", UpdatedAt: server.Add(-10 * time.Minute).UnixMilli()}}
	ended := held
	ended.Until = server.Add(-time.Minute).Unix()

	for _, skew := range []time.Duration{0, 3 * time.Second, -3 * time.Second, 45 * time.Minute, -45 * time.Minute, 26 * time.Hour, -26 * time.Hour} {
		client := server.Add(skew)
		for _, tc := range []struct {
			name string
			data project.TaskSession
			want time.Duration
		}{
			{"grant end", held, 20*time.Minute + time.Second},
			{"heartbeat", running, 111 * time.Second},
			{"stale heartbeat", stale, 30 * time.Second},
			{"ended grant", ended, time.Second},
		} {
			if got := taskRefreshDelay(tc.data, client); got != tc.want {
				t.Errorf("%s, client clock %v off: delay %v, want %v", tc.name, skew, got, tc.want)
			}
		}
	}

	// An older server sends no clock: the client clock is all there is.
	legacy := held
	legacy.ServerNow = 0
	if got := taskRefreshDelay(legacy, server.Add(5*time.Minute)); got != 15*time.Minute+time.Second {
		t.Errorf("no server clock: delay %v", got)
	}

	// The timer itself: armed for a held session, none for a free one.
	e, _ := setupWorkbenchTestEnv(t)
	s := e.s
	defer s.Close()
	v := &taskSessionPanel{pid: "p", runID: "r"}
	fast := held
	fast.ServerNow, fast.Until = time.Now().Add(-26*time.Hour).Unix(), time.Now().Add(-26*time.Hour+20*time.Minute).Unix()
	v.scheduleTaskRefresh(s, fast)
	if v.expiry == nil {
		t.Fatal("no refresh timer for a controlled session")
	}
	v.scheduleTaskRefresh(s, project.TaskSession{})
	if v.expiry != nil {
		t.Fatal("a refresh timer for a session nobody controls")
	}
}

// The relay's local deadline is the time the server says is left, never
// more than a full lease and never the client's idea of the time.
func TestTaskRelayRemaining(t *testing.T) {
	const now = int64(1_800_000_000)
	for _, tc := range []struct {
		name string
		res  project.SessionResult
		want time.Duration
	}{
		{"full lease", project.SessionResult{ServerNow: now, Until: now + 1800}, 30 * time.Minute},
		{"part of a lease", project.SessionResult{ServerNow: now, Until: now + 90}, 90 * time.Second},
		{"over a lease", project.SessionResult{ServerNow: now, Until: now + 86400}, 30 * time.Minute},
		{"absurd end", project.SessionResult{ServerNow: 1, Until: 1 << 62}, 30 * time.Minute},
		{"already over", project.SessionResult{ServerNow: now, Until: now - 5}, time.Second},
		{"no end", project.SessionResult{ServerNow: now}, 30 * time.Minute},
		{"no server clock", project.SessionResult{Until: now + 90}, 30 * time.Minute},
		{"older server", project.SessionResult{}, 30 * time.Minute},
	} {
		if got := taskRelayRemaining(tc.res); got != tc.want || got <= 0 || got > taskRelayLease {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
