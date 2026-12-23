package serve

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pi-go/pkg/ai"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/exec"
	"agentlite/internal/hybrid/link"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/lanhub"
	"agentlite/internal/project"
	"agentlite/internal/thread"
)

// scriptedModel is a model that plays prepared steps, one per request, and
// records what it was asked. Without a step left it answers "ok".
type scriptedModel struct {
	mu       sync.Mutex
	steps    []ai.ContentBlock
	requests [][]ai.Message
}

func (m *scriptedModel) play(steps ...ai.ContentBlock) {
	m.mu.Lock()
	m.steps = append(m.steps, steps...)
	m.mu.Unlock()
}

func (m *scriptedModel) stream(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
	snap := make([]ai.Message, len(tx.Messages))
	for i, msg := range tx.Messages {
		snap[i] = msg.Clone()
	}
	m.mu.Lock()
	m.requests = append(m.requests, snap)
	step := ai.TextBlock("ok")
	if len(m.steps) > 0 {
		step, m.steps = m.steps[0], m.steps[1:]
	}
	m.mu.Unlock()

	s := ai.NewEventStream(8)
	go func() {
		stop := ai.StopComplete
		if step.Type != ai.ContentText {
			stop = ai.StopToolUse
		}
		msg := ai.Message{
			Role: ai.RoleAssistant, Content: []ai.ContentBlock{step}, ContentIsBlocks: true,
			API: model.API, Provider: model.Provider, Model: model.ID, StopReason: stop, Timestamp: ai.NowMillis(),
		}
		if stop == ai.StopComplete {
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: step.Text, Partial: &msg})
		}
		s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: stop, Message: &msg})
		s.End(&msg)
	}()
	return s
}

// lastRequest is the non-system text of the newest request.
func (m *scriptedModel) lastRequest() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.requests) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, msg := range m.requests[len(m.requests)-1] {
		if msg.Role != ai.RoleSystem {
			sb.WriteString(msg.TextContent() + "\n")
		}
	}
	return sb.String()
}

func threadEvents(t *testing.T, cli *control.Client, id string, since uint64) control.ThreadEventsResponse {
	t.Helper()
	var res control.ThreadEventsResponse
	path := "/v2/threads/" + id + "/events?since=" + strconv.FormatUint(since, 10)
	if _, err := cli.Do(context.Background(), http.MethodGet, path, nil, &res); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return res
}

func countKind(events []wire.EventEnvelope, kind agent.EventKind) int {
	n := 0
	for _, e := range events {
		if e.Event.Kind == kind {
			n++
		}
	}
	return n
}

// say sends one message and returns the events of its whole turn.
func say(t *testing.T, cli *control.Client, id, text string) []wire.EventEnvelope {
	t.Helper()
	before := threadEvents(t, cli, id, 0).LastSeq
	sendInput(t, cli, id, text)
	return turnAfter(t, cli, id, before)
}

func sendInput(t *testing.T, cli *control.Client, id, text string) {
	t.Helper()
	if _, err := cli.Do(context.Background(), http.MethodPost, "/v2/threads/"+id+"/input", wire.ThreadInput{Text: text}, nil); err != nil {
		t.Fatalf("input %q: %v", text, err)
	}
}

func turnAfter(t *testing.T, cli *control.Client, id string, since uint64) []wire.EventEnvelope {
	t.Helper()
	var res control.ThreadEventsResponse
	eventually(t, "the turn to end", func() bool {
		res = threadEvents(t, cli, id, since)
		return !res.Running && countKind(res.Events, agent.TurnDone) > 0
	})
	return res.Events
}

func toolResults(events []wire.EventEnvelope) []agent.Event {
	var out []agent.Event
	for _, e := range events {
		if e.Event.Kind == agent.ToolEnd {
			out = append(out, e.Event)
		}
	}
	return out
}

func TestLocalOnlyRemainsDefaultWhenConnected(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t, t.TempDir())
	dataDir := t.TempDir()
	h, err := control.NewHeadless(control.HeadlessOptions{DataDir: dataDir, FakeAgent: true})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if _, err := h.ServerJoin(ctx, control.ServerJoinRequest{
		URL: srv.LocalURL(), Code: srv.BootstrapCode(), DisplayName: "Leo", Handle: "leo", DeviceName: "Leo-Mac",
	}); err != nil {
		t.Fatalf("join: %v", err)
	}

	for _, req := range []control.NewSessionRequest{
		{Kind: "side", Title: "Private"},
		{Kind: "workbench", Title: "Private bench", Home: "local"},
	} {
		rec, err := h.NewSession(ctx, req)
		if err != nil {
			t.Fatalf("NewSession: %v", err)
		}
		if rec.Home == control.HomeServer || rec.ServerID != "" || rec.SyncMode != "" {
			t.Fatalf("a session nobody asked to sync is synced: %+v", rec)
		}
		if _, err := h.ChatSend(ctx, control.ChatSendRequest{SessionID: rec.ID, Text: "stay here"}, nil); err != nil {
			t.Fatalf("ChatSend: %v", err)
		}
	}
	if _, err := h.ChatSend(ctx, control.ChatSendRequest{SessionID: "main", Text: "me too"}, nil); err != nil {
		t.Fatalf("ChatSend main: %v", err)
	}
	cli := clientFor(t, srv, control.LoadServerClient(dataDir).Token)
	var list control.ThreadsResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v2/threads", nil, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Threads) != 0 {
		t.Fatalf("the server knows of local sessions: %+v", list.Threads)
	}

	// Only the explicit choice creates a thread.
	rec, err := h.NewSession(ctx, control.NewSessionRequest{Title: "Shared with my laptop", Home: control.HomeServer})
	if err != nil {
		t.Fatalf("NewSession synced: %v", err)
	}
	if rec.Home != control.HomeServer || rec.SyncMode != control.SyncModeServer || rec.ServerID == "" {
		t.Fatalf("synced session: %+v", rec)
	}
	res, err := h.ChatSend(ctx, control.ChatSendRequest{SessionID: rec.ID, Text: "hello server"}, nil)
	if err != nil {
		t.Fatalf("ChatSend synced: %v", err)
	}
	if !strings.Contains(res.Reply, "hello server") {
		t.Fatalf("reply of the synced session: %+v", res)
	}
	msgs, err := h.SessionMessages(ctx, rec.ID, 0)
	if err != nil || len(msgs.Messages) != 2 {
		t.Fatalf("transcript of the synced session: %+v, %v", msgs, err)
	}
}

func TestSyncedServerOnlyThreadAndPrivacy(t *testing.T) {
	ctx := context.Background()
	c := newCollabTeam(t)
	mei := clientFor(t, c.srv, c.meiToken)

	info, err := c.mei.StartThread(ctx, control.SyncedThreadSpec{Kind: "side", Title: "API split", SyncMode: control.SyncModeServer, Projects: []string{c.pid}})
	if err != nil {
		t.Fatalf("StartThread: %v", err)
	}
	if info.AnchorProject != c.pid || info.PrefixRev == "" || info.BoundDevice != "" {
		t.Fatalf("thread: %+v", info)
	}

	// ---- Chat through the remote backend ----
	b := c.mei.OpenThread(info.ID, nil, nil)
	defer b.Close()
	if err := b.Prompt("Split it by resource"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	var reply strings.Builder
	deadline := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-b.Events():
			switch ev.Kind {
			case agent.TextDelta:
				reply.WriteString(ev.Text)
			case agent.UserInput:
				t.Fatalf("the sender's own message came back: %+v", ev)
			case agent.Error:
				t.Fatalf("error event: %s", ev.Text)
			case agent.TurnDone:
				done = true
			}
		case <-deadline:
			t.Fatal("the turn did not end")
		}
	}
	if reply.String() != "You said: Split it by resource" {
		t.Fatalf("reply = %q", reply.String())
	}

	// ---- The log on disk, and its replay ----
	uid := c.mei.DeviceIdentity().UID
	raw, err := os.ReadFile(filepath.Join(c.srv.threads.Dir(thread.Thread{ID: info.ID, UID: uid}), thread.EventsFile))
	if err != nil {
		t.Fatalf("event log: %v", err)
	}
	all := threadEvents(t, mei, info.ID, 0)
	if lines := strings.Count(string(raw), "\n"); lines != len(all.Events) || uint64(lines) != all.LastSeq {
		t.Fatalf("%d lines on disk, %d events, last seq %d", lines, len(all.Events), all.LastSeq)
	}
	for i, e := range all.Events {
		if e.Seq != uint64(i)+1 {
			t.Fatalf("event %d has seq %d", i, e.Seq)
		}
	}
	if all.Events[0].Event.Kind != agent.UserInput || all.Events[0].Event.Text != "Split it by resource" {
		t.Fatalf("first event: %+v", all.Events[0])
	}
	tail := threadEvents(t, mei, info.ID, all.LastSeq-1)
	if len(tail.Events) != 1 || tail.Events[0].Seq != all.LastSeq || tail.Events[0].Event.Kind != agent.TurnDone {
		t.Fatalf("replay of the last event: %+v", tail)
	}

	// ---- Nobody else gets in: not a co-owner who is the server's admin,
	// not another member of the project ----
	for name, token := range map[string]string{"leo (owner, admin)": c.leo.token, "vic (viewer)": c.vic.token} {
		cli := clientFor(t, c.srv, token)
		title := "mine now"
		for _, call := range []struct {
			method, sub string
			body        any
		}{
			{http.MethodGet, "", nil},
			{http.MethodGet, "/events?since=0", nil},
			{http.MethodPost, "/input", wire.ThreadInput{Text: "hi"}},
			{http.MethodPost, "/abort", nil},
			{http.MethodPatch, "", control.PatchThreadRequest{Title: &title}},
			{http.MethodDelete, "", nil},
		} {
			_, err := cli.Do(ctx, call.method, "/v2/threads/"+info.ID+call.sub, call.body, nil)
			if err == nil {
				t.Fatalf("%s: %s %s succeeded", name, call.method, call.sub)
			}
			if st := apiErr(t, err).Status; st != http.StatusNotFound && st != http.StatusForbidden {
				t.Fatalf("%s: %s %s answered %d", name, call.method, call.sub, st)
			}
		}
		var list control.ThreadsResponse
		if _, err := cli.Do(ctx, http.MethodGet, "/v2/threads", nil, &list); err != nil || len(list.Threads) != 0 {
			t.Fatalf("%s sees threads %+v, %v", name, list.Threads, err)
		}
		if got := wsSubscribe(t, c.srv, token, info.ID); got.Status != http.StatusNotFound && got.Status != http.StatusForbidden {
			t.Fatalf("%s: ws sub answered %+v", name, got)
		}
	}
	if after := threadEvents(t, mei, info.ID, 0); after.LastSeq != all.LastSeq {
		t.Fatalf("somebody else changed the thread: %d -> %d", all.LastSeq, after.LastSeq)
	}
}

// wsSubscribe subscribes to a thread and returns the refusal.
func wsSubscribe(t *testing.T, srv *Server, token, threadID string) wire.ErrorBody {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := lanhub.DialWS(ctx, link.WSURL(srv.LocalURL()), map[string]string{"Authorization": "Bearer " + token})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	guard := time.AfterFunc(5*time.Second, func() { _ = conn.Close() })
	defer guard.Stop()
	sub := wire.New(wire.TypeSub, wire.Sub{})
	sub.ID, sub.Thread = "sub-1", threadID
	for _, f := range []wire.Frame{wire.New(wire.TypeHello, wire.Hello{}), sub} {
		if err := conn.SendReliable(f); err != nil {
			t.Fatalf("send %s: %v", f.Type, err)
		}
	}
	for {
		raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("no refusal arrived: %v", err)
		}
		f, err := wire.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		switch f.Type {
		case wire.TypeEvent:
			t.Fatalf("an event of somebody else's thread arrived: %s", raw)
		case wire.TypeError:
			if f.Thread != threadID {
				continue
			}
			var body wire.ErrorBody
			if err := json.Unmarshal(f.Body, &body); err != nil {
				t.Fatal(err)
			}
			return body
		}
	}
}

// macDevice is a device with an executor and a link the test can cut.
type macDevice struct {
	srv   *Server
	token string
	exec  *exec.LocalExecutor
	// welcomed gets a value once the device answered a welcome.
	welcomed chan struct{}

	mu  sync.Mutex
	lnk *link.Link
}

// connect returns when the server has welcomed the device and the device has
// sent its journal.
func (d *macDevice) connect(t *testing.T) {
	t.Helper()
	lnk := link.New(link.Options{
		URL: d.srv.LocalURL(), Token: d.token, PingEvery: 200 * time.Millisecond,
		Roles: []string{wire.RoleClient, wire.RoleExecutor}, ToolHash: exec.ToolHash(),
		OnWelcome: func(w wire.Welcome) {
			d.exec.HandleWelcome(w)
			d.welcomed <- struct{}{}
		},
		OnCall: d.exec.HandleCall, OnCancel: d.exec.HandleCancel,
	})
	d.mu.Lock()
	d.lnk = lnk
	d.mu.Unlock()
	lnk.Start()
	select {
	case <-d.welcomed:
	case <-time.After(10 * time.Second):
		t.Fatal("the device was not welcomed")
	}
}

func (d *macDevice) disconnect() {
	d.mu.Lock()
	lnk := d.lnk
	d.lnk = nil
	d.mu.Unlock()
	if lnk != nil {
		lnk.Stop()
	}
}

func (d *macDevice) send(f wire.Frame) error {
	d.mu.Lock()
	lnk := d.lnk
	d.mu.Unlock()
	if lnk == nil {
		return link.ErrOffline
	}
	return lnk.Send(f)
}

func TestSyncedDeviceExecutorAndFailForward(t *testing.T) {
	ctx := context.Background()
	model := &scriptedModel{}
	srv, err := New(Options{
		DataDir: t.TempDir(), Listen: "127.0.0.1:0", Name: "Test Team", FakeAgent: true, Logf: func(string, ...any) {},
		FailForwardTimeout: 150 * time.Millisecond, ThreadStreamFn: model.stream,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	me := redeem(t, srv, control.ServerRedeemRequest{Code: srv.BootstrapCode(), DisplayName: "Leo", Handle: "leo", DeviceName: "Mac A", Platform: "darwin"})
	cli := clientFor(t, srv, me.Token)

	// ---- Mac A ----
	workDir := t.TempDir()
	started, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	mac := &macDevice{srv: srv, token: me.Token, welcomed: make(chan struct{}, 8)}
	mac.exec = exec.NewLocalExecutor(exec.ExecutorOptions{
		DataDir: t.TempDir(), Send: mac.send,
		BeforeToolCall: func(_ exec.Binding, _ string, args map[string]any) (bool, string) {
			if p, _ := args["path"].(string); p == "slow.txt" {
				close(started)
				<-gate
			}
			return false, ""
		},
	})
	t.Cleanup(func() {
		release()
		mac.disconnect()
		mac.exec.Close()
	})
	mac.connect(t)

	create := func(title string) control.ThreadInfo {
		t.Helper()
		var info control.ThreadInfo
		if _, err := cli.Do(ctx, http.MethodPost, "/v2/threads", control.CreateThreadRequest{
			Kind: "workbench", Title: title, SyncMode: control.SyncModeDevice, BoundDevice: me.DeviceID,
			Workspace: &control.ThreadWorkspace{Cwd: workDir},
		}, &info); err != nil {
			t.Fatalf("create %s: %v", title, err)
		}
		return info
	}
	online := func(id string, want bool) {
		t.Helper()
		eventually(t, "the device's presence", func() bool {
			var info control.ThreadInfo
			_, err := cli.Do(ctx, http.MethodGet, "/v2/threads/"+id, nil, &info)
			return err == nil && info.DeviceOnline == want
		})
	}
	th := create("Device work")
	online(th.ID, true)

	// ---- A thread the user never bound on this Mac is refused by the Mac ----
	stray := create("Unbound")
	model.play(ai.ToolCallBlock("tc-0", "write", map[string]any{"path": "stray.txt", "content": "no"}), ai.TextBlock("refused"))
	if got := toolResults(say(t, cli, stray.ID, "write a file")); len(got) != 1 || !got[0].IsError || !strings.Contains(got[0].Result, "thread_not_bound_to_device") {
		t.Fatalf("unbound thread: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(workDir, "stray.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unbound thread wrote a file: %v", err)
	}

	// ---- write and read run in Mac A's folder ----
	if err := mac.exec.Bind(exec.Binding{ThreadID: th.ID, ServerID: me.ServerID, Kind: "workbench", Cwd: workDir}); err != nil {
		t.Fatal(err)
	}
	model.play(
		ai.ToolCallBlock("tc-1", "write", map[string]any{"path": "hello.txt", "content": "hello from Mac A"}),
		ai.ToolCallBlock("tc-2", "read", map[string]any{"path": "hello.txt"}),
		ai.TextBlock("written"),
	)
	got := toolResults(say(t, cli, th.ID, "write hello.txt and read it back"))
	if len(got) != 2 || got[0].IsError || got[1].IsError || !strings.Contains(got[1].Result, "hello from Mac A") {
		t.Fatalf("tools on the device: %+v", got)
	}
	if raw, err := os.ReadFile(filepath.Join(workDir, "hello.txt")); err != nil || string(raw) != "hello from Mac A" {
		t.Fatalf("hello.txt on Mac A: %q, %v", raw, err)
	}
	if req := model.lastRequest(); !strings.Contains(req, "[devices]") || !strings.Contains(req, "Mac A | online") {
		t.Fatalf("the model was not told about the device:\n%s", req)
	}

	// ---- Mac A vanishes in the middle of a call ----
	model.play(
		ai.ToolCallBlock("tc-3", "write", map[string]any{"path": "slow.txt", "content": "late"}),
		ai.ToolCallBlock("tc-4", "read", map[string]any{"path": "hello.txt"}),
		ai.TextBlock("going on without the device"),
	)
	before := threadEvents(t, cli, th.ID, 0).LastSeq
	sendInput(t, cli, th.ID, "write slow.txt")
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the call never reached Mac A")
	}
	mac.disconnect()
	turn := turnAfter(t, cli, th.ID, before)
	got = toolResults(turn)
	if len(got) != 2 {
		t.Fatalf("tool results after the disconnect: %+v", got)
	}
	for i, state := range []string{wire.CallUnknown, wire.CallNotStarted} {
		if !got[i].IsError || !strings.Contains(got[i].Result, "device_offline") || !strings.Contains(got[i].Result, `"call_state":"`+state+`"`) {
			t.Fatalf("result %d: want call_state %s, got %+v", i, state, got[i])
		}
	}
	if last := turn[len(turn)-1].Event; last.Kind != agent.TurnDone || last.Aborted || countKind(turn, agent.Error) != 0 {
		t.Fatalf("the turn did not end cleanly: %+v", turn)
	}

	// ---- The write finishes while Mac A is offline; the next turn says so ----
	release()
	eventually(t, "the late write", func() bool {
		raw, err := os.ReadFile(filepath.Join(workDir, "slow.txt"))
		return err == nil && string(raw) == "late" && mac.exec.Running() == 0
	})
	say(t, cli, th.ID, "are you there?")
	if req := model.lastRequest(); !strings.Contains(req, "Mac A | offline") || strings.Contains(req, "[device_report]") {
		t.Fatalf("offline turn:\n%s", req)
	}

	// ---- Mac A is back: its journal settles the unknown call, once ----
	mac.connect(t)
	online(th.ID, true)
	before = threadEvents(t, cli, th.ID, 0).LastSeq
	// Over the socket the message comes after the journal, not beside it.
	in := wire.New(wire.TypeInput, wire.ThreadInput{Key: "k-1", Text: "and now?"})
	in.ID, in.Thread = "k-1", th.ID
	if err := mac.send(in); err != nil {
		t.Fatalf("send over the link: %v", err)
	}
	turnAfter(t, cli, th.ID, before)
	req := model.lastRequest()
	if strings.Count(req, "[device_report]") != 1 || !strings.Contains(req, "write on Mac A finished after the connection was lost") {
		t.Fatalf("no device report:\n%s", req)
	}
	if i, j := strings.LastIndex(req, "[devices]"), strings.Index(req, "[device_report]"); i < 0 || i > j || !strings.Contains(req[i:j], "Mac A | online") {
		t.Fatalf("[devices] must come first and say online:\n%s", req)
	}
	say(t, cli, th.ID, "again")
	if req := model.lastRequest(); strings.Count(req, "[device_report]") != 1 {
		t.Fatalf("the report was repeated:\n%s", req)
	}
}

func TestPromoteAndVaultIsolation(t *testing.T) {
	ctx := context.Background()
	c := newCollabTeam(t)
	model := &scriptedModel{}
	c.srv.opts.ThreadStreamFn = model.stream // before any thread is open
	mei := clientFor(t, c.srv, c.meiToken)

	// ---- A local session with a real transcript file ----
	model.play(ai.TextBlock("I split it by resource."))
	local := pigo.New(pigo.Config{
		AgentDir: t.TempDir(), Cwd: t.TempDir(), SessionDir: t.TempDir(),
		Provider: "deepseek", Model: "deepseek-v4-flash", Thinking: "off", SystemPrompt: "Local.", StreamFn: model.stream,
	})
	if err := local.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer local.Close()
	if err := local.Prompt("[context]\nnow: PRIVATE-CONTEXT\n[/context]\nHow should the API be split?"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.After(10 * time.Second); ; {
		var ev agent.Event
		select {
		case ev = <-local.Events():
		case <-deadline:
			t.Fatal("the local turn did not end")
		}
		if ev.Kind == agent.TurnDone {
			break
		}
	}
	src := control.PromoteSource{
		SyncedThreadSpec: control.SyncedThreadSpec{Kind: "side", Title: "API split", Projects: []string{c.pid}},
		SessionID:        "side-1", SessionFile: local.CurrentSessionFile(), Messages: local.SessionMessages(),
	}

	// ---- The default sends a brief, and nothing the app added ----
	brief, err := c.mei.Promote(ctx, control.PromoteSessionRequest{}, src)
	if err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if brief.ForkedFrom != "side-1" || brief.AnchorProject != c.pid || brief.SyncMode != control.SyncModeServer {
		t.Fatalf("promoted thread: %+v", brief)
	}
	shown, _ := json.Marshal(threadEvents(t, mei, brief.ID, 0))
	if !strings.Contains(string(shown), "How should the API be split?") || strings.Contains(string(shown), "PRIVATE-CONTEXT") {
		t.Fatalf("handoff brief: %s", shown)
	}
	say(t, mei, brief.ID, "Go on")
	if req := model.lastRequest(); !strings.Contains(req, "[handoff_brief]") || !strings.Contains(req, "How should the API be split?") {
		t.Fatalf("the model did not get the brief:\n%s", req)
	}

	// ---- --full imports the transcript itself ----
	full, err := c.mei.Promote(ctx, control.PromoteSessionRequest{Full: true}, src)
	if err != nil {
		t.Fatalf("Promote --full: %v", err)
	}
	events := threadEvents(t, mei, full.ID, 0).Events
	if countKind(events, agent.UserInput) != 1 || events[0].Event.Text != "How should the API be split?" {
		t.Fatalf("imported events: %+v", events)
	}
	say(t, mei, full.ID, "Continue")
	if req := model.lastRequest(); !strings.Contains(req, "I split it by resource.") || strings.Contains(req, "[handoff_") {
		t.Fatalf("the imported session was not resumed:\n%s", req)
	}

	// ---- A vault stays on its device ----
	if _, err := c.meiMem.CreateProjectSpace("secret-deal", "Secret Deal", "client-delivery", ""); err != nil {
		t.Fatal(err)
	}
	if err := c.meiMem.SetProjectScope("secret-deal", "isolated"); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), project.ErrVault.Error()) {
			t.Fatalf("%s: want the vault refusal, got %v", what, err)
		}
		if st := apiErr(t, err).Status; st != http.StatusBadRequest {
			t.Fatalf("%s answered %d", what, st)
		}
	}
	src.Projects = []string{c.pid, "secret-deal"} // mounted is enough
	for _, isFull := range []bool{false, true} {
		_, err = c.mei.Promote(ctx, control.PromoteSessionRequest{Full: isFull}, src)
		refused("Promote on the device", err)
	}
	_, err = c.mei.StartThread(ctx, control.SyncedThreadSpec{Projects: []string{"secret-deal"}})
	refused("StartThread on the device", err)

	// The server refuses too, whatever client asks.
	create := control.CreateThreadRequest{Kind: "side", AnchorProject: "secret-deal", AnchorScope: "isolated"}
	_, err = mei.Do(ctx, http.MethodPost, "/v2/threads", create, nil)
	refused("POST /v2/threads", err)
	raw, rerr := os.ReadFile(src.SessionFile)
	if rerr != nil {
		t.Fatal(rerr)
	}
	_, err = mei.Do(ctx, http.MethodPost, "/v2/threads/import", control.ImportThreadRequest{CreateThreadRequest: create, SessionJSONL: string(raw)}, nil)
	refused("POST /v2/threads/import", err)

	var list control.ThreadsResponse
	if _, err := mei.Do(ctx, http.MethodGet, "/v2/threads", nil, &list); err != nil || len(list.Threads) != 2 {
		t.Fatalf("a refused thread was stored: %+v, %v", list.Threads, err)
	}
}

func TestProjectAutomationsAndRefresh(t *testing.T) {
	ctx := context.Background()
	c := newCollabTeam(t)
	c.srv.opts.AutomationLoopback = true // the source below listens on loopback
	mei, vic := clientFor(t, c.srv, c.meiToken), clientFor(t, c.srv, c.vic.token)
	path := "/v2/projects/" + c.pid + "/automations"

	var content atomic.Value
	content.Store("v1\n")
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(content.Load().(string)))
	}))
	defer source.Close()

	// ---- CRUD ----
	every := 60
	create := control.ProjectAutomationRequest{IntervalSeconds: &every, Refresh: &apps.ProjectRefresh{URLOrPath: source.URL + "/feed", Target: "sources/feed.md"}}
	forbidden := func(what string, err error) {
		t.Helper()
		if err == nil || apiErr(t, err).Status != http.StatusForbidden {
			t.Fatalf("a viewer may not %s: %v", what, err)
		}
	}
	_, err := vic.Do(ctx, http.MethodPost, path, create, nil)
	forbidden("create", err)
	var auto apps.ScheduledTask
	if _, err := mei.Do(ctx, http.MethodPost, path, create, &auto); err != nil {
		t.Fatalf("an editor creates: %v", err)
	}
	if auto.ProjectID != c.pid || auto.RunsOn != apps.RunsOnServer || auto.Action != apps.ActionProjectRefresh || auto.NextRunAt == nil {
		t.Fatalf("automation: %+v", auto)
	}
	title := "Feed"
	_, err = vic.Do(ctx, http.MethodPatch, path+"/"+auto.ID, control.ProjectAutomationRequest{Title: &title}, nil)
	forbidden("change", err)
	if _, err := mei.Do(ctx, http.MethodPatch, path+"/"+auto.ID, control.ProjectAutomationRequest{Title: &title}, &auto); err != nil || auto.Title != title {
		t.Fatalf("an editor changes: %+v, %v", auto, err)
	}
	_, err = vic.Do(ctx, http.MethodDelete, path+"/"+auto.ID, nil, nil)
	forbidden("delete", err)
	list := func() []apps.ScheduledTask {
		t.Helper()
		var res control.ProjectAutomationsResponse
		if _, err := vic.Do(ctx, http.MethodGet, path, nil, &res); err != nil {
			t.Fatalf("a viewer lists: %v", err)
		}
		return res.Automations
	}
	if got := list(); len(got) != 1 || got[0].ID != auto.ID {
		t.Fatalf("list: %+v", got)
	}

	// ---- project_refresh ----
	var elapsed atomic.Int64
	c.srv.setClock(func() time.Time { return time.Now().Add(time.Duration(elapsed.Load())) })
	run := func() {
		elapsed.Add(int64(2 * time.Minute))
		c.srv.RunDueAutomations()
	}
	who := project.AutomationActor()
	read := func(rel string) (string, string) {
		t.Helper()
		data, hash, err := c.srv.shared.ReadFile(who, c.pid, rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data), hash
	}
	seq := func() uint64 {
		t.Helper()
		m, err := c.srv.shared.Manifest(who, c.pid, 0)
		if err != nil {
			t.Fatal(err)
		}
		return m.Seq
	}
	notes := func() int {
		text, _ := read("notes.md")
		return strings.Count(text, "refreshed sources/feed.md")
	}

	run()
	if got, _ := read("sources/feed.md"); got != "v1\n" || notes() != 1 {
		t.Fatalf("first run: %q, %d notes", got, notes())
	}
	if text, _ := read("notes.md"); !strings.Contains(text, "@automation") {
		t.Fatalf("the note names no @automation:\n%s", text)
	}
	written := seq()
	run()
	if seq() != written || notes() != 1 {
		t.Fatalf("an unchanged source was written again: seq %d -> %d, %d notes", written, seq(), notes())
	}
	if got := list()[0]; got.RunCount != 2 || got.LastStatus != "ok" || got.LastSummary != "unchanged" {
		t.Fatalf("after the second run: %+v", got)
	}
	content.Store("v2\n")
	run()
	if got, _ := read("sources/feed.md"); got != "v2\n" || notes() != 2 {
		t.Fatalf("changed source: %q, %d notes", got, notes())
	}

	if _, err := mei.Do(ctx, http.MethodDelete, path+"/"+auto.ID, nil, nil); err != nil {
		t.Fatalf("an editor deletes: %v", err)
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("after the delete: %+v", got)
	}
}
