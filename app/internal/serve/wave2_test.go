package serve

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/hybrid/link"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// ---------- Helpers ----------

func redeemActor(res control.ServerRedeemResponse) project.Actor {
	return project.Actor{UID: res.UID, Handle: res.Handle, DisplayName: res.DisplayName}
}

func connTo(srv *Server, res control.ServerRedeemResponse) project.ServerConn {
	return project.ServerConn{
		URL: srv.LocalURL(), Token: res.Token, ServerID: srv.Meta().ServerID, ServerName: srv.Meta().Name,
		UID: res.UID, Handle: res.Handle, DisplayName: res.DisplayName,
	}
}

func newLANServer(t *testing.T, name string) *Server {
	t.Helper()
	srv, err := New(Options{
		DataDir: t.TempDir(), Listen: "127.0.0.1:0", Name: name, FakeAgent: true,
		LANOnly: true, Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return srv
}

func hostOf(t *testing.T, srv *Server) control.ServerRedeemResponse {
	t.Helper()
	host, err := srv.EnsureLocalAdminDevice("Leo", "leo", "d-host", "Host", control.AppVersion)
	if err != nil {
		t.Fatalf("EnsureLocalAdminDevice: %v", err)
	}
	return host
}

func memberOf(t *testing.T, srv *Server, by control.ServerRedeemResponse, pid, role, name string) control.ServerRedeemResponse {
	t.Helper()
	code := mustInvite(t, srv, InviteRequest{ProjectID: pid, ProjectRole: role, CreatedBy: by.UID})
	return redeem(t, srv, control.ServerRedeemRequest{Code: code, DisplayName: name, Handle: strings.ToLower(name)})
}

// rawDo sends a request and returns the answer as it is: status, headers and
// body. headers are name, value pairs.
func rawDo(t *testing.T, method, target string, body []byte, headers ...string) (int, http.Header, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: read body: %v", method, target, err)
	}
	return resp.StatusCode, resp.Header, data
}

// watcher is a device's WebSocket link that keeps what the server pushed.
type watcher struct {
	lnk *link.Link

	mu       sync.Mutex
	changed  []wire.Changed
	presence []wire.Presence
}

func watch(t *testing.T, srv *Server, token string) *watcher {
	t.Helper()
	w := &watcher{}
	w.lnk = link.New(link.Options{
		URL: srv.LocalURL(), Token: token, PingEvery: 200 * time.Millisecond,
		OnChanged:  func(c wire.Changed) { w.mu.Lock(); w.changed = append(w.changed, c); w.mu.Unlock() },
		OnPresence: func(p wire.Presence) { w.mu.Lock(); w.presence = append(w.presence, p); w.mu.Unlock() },
	})
	w.lnk.Start()
	t.Cleanup(w.lnk.Stop)
	eventually(t, "the link to connect", w.lnk.Connected)
	return w
}

func (w *watcher) sawChange(kind, pid string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.changed {
		if c.ID == pid && (kind == "" || c.Kind == kind) {
			return true
		}
	}
	return false
}

func (w *watcher) sawOnline(handle string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, p := range w.presence {
		if p.Handle == handle && p.Online {
			return true
		}
	}
	return false
}

// ---------- Rooms and task runs ----------

func TestRoomAndTaskRunRoutes(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t, t.TempDir())
	base := srv.LocalURL()
	host := hostOf(t, srv)
	pid := mustProject(t, srv, host, "Launch")
	mia := memberOf(t, srv, host, pid, "editor", "Mia")
	vic := memberOf(t, srv, host, pid, "viewer", "Vic")
	chat, runsURL := base+"/v2/projects/"+pid+"/chat", base+"/v2/projects/"+pid+"/task-runs"
	seen := watch(t, srv, host.Token)

	// A viewer reads and does not write; nobody gets in without a token.
	if st := call(t, nil, http.MethodPost, chat, vic.Token, project.RoomMessageInput{Body: "hello"}, nil); st != http.StatusForbidden {
		t.Fatalf("POST chat by a viewer = %d, want 403", st)
	}
	if st := call(t, nil, http.MethodGet, chat, "", nil, nil); st != http.StatusUnauthorized {
		t.Fatalf("GET chat without a token = %d, want 401", st)
	}
	if st := call(t, nil, http.MethodPost, chat, mia.Token, project.RoomMessageInput{Body: "  "}, nil); st != http.StatusBadRequest {
		t.Fatalf("an empty message = %d, want 400", st)
	}

	var plain project.RoomPostResult
	if st := call(t, nil, http.MethodPost, chat, mia.Token, project.RoomMessageInput{Body: "morning @leo"}, &plain); st != 200 ||
		plain.TaskRun != nil || plain.Message.Seq != 1 || plain.Message.Author != "@mia" || plain.Message.RoomID != project.DefaultRoomID {
		t.Fatalf("POST chat: %d %+v", st, plain)
	}
	var asked project.RoomPostResult
	if st := call(t, nil, http.MethodPost, chat, mia.Token, project.RoomMessageInput{Body: "@agent draft the plan", Touches: []string{"deliverables/plan.md"}}, &asked); st != 200 {
		t.Fatalf("POST chat with @agent = %d", st)
	}
	run := asked.TaskRun
	if run == nil || run.Status != project.TaskRunQueued || run.WorkItemID == "" || run.ClaimEpoch != 1 || asked.Message.TaskRunID != run.ID {
		t.Fatalf("an @agent message starts a queued run with a lease: %+v", run)
	}
	var second project.RoomPostResult
	if st := call(t, nil, http.MethodPost, chat, host.Token, project.RoomMessageInput{Body: "@agent polish every deliverable", Touches: []string{"deliverables/**"}}, &second); st != 200 ||
		second.TaskRun == nil || len(second.TaskRun.OverlapWarnings) != 1 {
		t.Fatalf("a parallel run is started and warned: %d %+v", st, second.TaskRun)
	}

	var page project.RoomMessagesResponse
	if st := call(t, nil, http.MethodGet, chat, vic.Token, nil, &page); st != 200 || len(page.Messages) != 3 || page.Messages[0].Body != "morning @leo" {
		t.Fatalf("GET chat: %d %+v", st, page)
	}
	if st := call(t, nil, http.MethodGet, chat+"?after=2&limit=5", vic.Token, nil, &page); st != 200 || len(page.Messages) != 1 || page.Messages[0].Seq != 3 {
		t.Fatalf("GET chat after 2: %d %+v", st, page)
	}
	if st := call(t, nil, http.MethodGet, chat+"?after=3", vic.Token, nil, &page); st != 200 || page.Messages == nil || len(page.Messages) != 0 {
		t.Fatalf("GET chat after the end: %d %+v", st, page)
	}
	if st := call(t, nil, http.MethodGet, chat+"?after=abc", vic.Token, nil, nil); st != http.StatusBadRequest {
		t.Fatalf("GET chat with a bad cursor = %d, want 400", st)
	}
	if st := call(t, nil, http.MethodDelete, chat, mia.Token, nil, nil); st != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE chat = %d, want 405", st)
	}

	var list project.TaskRunsResponse
	if st := call(t, nil, http.MethodGet, runsURL, vic.Token, nil, &list); st != 200 || len(list.TaskRuns) != 2 {
		t.Fatalf("GET task-runs: %d %+v", st, list)
	}
	one := runsURL + "/" + run.ID
	if st := call(t, nil, http.MethodPatch, one, vic.Token, project.TaskRunUpdate{Status: project.TaskRunRunning}, nil); st != http.StatusForbidden {
		t.Fatalf("PATCH task-run by a viewer = %d, want 403", st)
	}
	var got project.TaskRun
	if st := call(t, nil, http.MethodPatch, one, mia.Token, project.TaskRunUpdate{Status: project.TaskRunRunning, RunnerNode: "mia-mac"}, &got); st != 200 ||
		got.Status != project.TaskRunRunning || got.RunnerNode != "mia-mac" {
		t.Fatalf("PATCH task-run: %d %+v", st, got)
	}
	if st := call(t, nil, http.MethodPatch, one, mia.Token, project.TaskRunUpdate{Status: project.TaskRunQueued}, nil); st != http.StatusBadRequest {
		t.Fatalf("a running run going back to queued = %d, want 400", st)
	}
	if st := call(t, nil, http.MethodPost, one, mia.Token, project.TaskRunUpdate{Status: project.TaskRunLanded, Summary: "Done."}, &got); st != 200 ||
		got.Status != project.TaskRunLanded || got.Summary != "Done." {
		t.Fatalf("POST task-run landed: %d %+v", st, got)
	}
	if st := call(t, nil, http.MethodPatch, runsURL+"/run-nope", mia.Token, project.TaskRunUpdate{Status: project.TaskRunRunning}, nil); st != http.StatusNotFound {
		t.Fatalf("PATCH of an unknown run = %d, want 404", st)
	}
	if st := call(t, nil, http.MethodDelete, one, mia.Token, nil, nil); st != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE task-run = %d, want 405", st)
	}
	// The lease of the landed run was released as done.
	items, err := srv.shared.ListWorkItems(redeemActor(host), pid)
	if err != nil {
		t.Fatal(err)
	}
	done := false
	for _, w := range items {
		done = done || (w.ID == run.WorkItemID && w.Status == project.WorkDone)
	}
	if !done {
		t.Fatalf("the landed run's work item is not done: %+v", items)
	}

	// Members hear about the room and its runs over the WebSocket.
	eventually(t, "changed frames for the room and its runs", func() bool {
		return seen.sawChange(project.ChangeKindChat, pid) && seen.sawChange(project.ChangeKindTaskRuns, pid)
	})

	// The same through the client and through a Team with a replica.
	cli := project.NewClient(connTo(srv, mia))
	msgs, err := cli.RoomMessages(ctx, pid, "", 0, 2)
	if err != nil || len(msgs) != 2 || msgs[1].Seq != 3 {
		t.Fatalf("Client.RoomMessages: %+v, %v", msgs, err)
	}
	posted, err := cli.PostRoomMessage(ctx, pid, project.RoomMessageInput{Body: "summarise please", SpawnTaskRun: true})
	if err != nil || posted.TaskRun == nil || posted.TaskRun.WorkItemID != "" {
		t.Fatalf("Client.PostRoomMessage: %+v, %v", posted, err)
	}
	if runs, err := cli.TaskRuns(ctx, pid); err != nil || len(runs) != 3 {
		t.Fatalf("Client.TaskRuns: %d, %v", len(runs), err)
	}
	if upd, err := cli.UpdateTaskRun(ctx, pid, posted.TaskRun.ID, project.TaskRunUpdate{Status: project.TaskRunFailed, Summary: "no model"}); err != nil ||
		upd.Status != project.TaskRunFailed || upd.Summary != "no model" {
		t.Fatalf("Client.UpdateTaskRun: %+v, %v", upd, err)
	}
	if _, err := project.NewClient(connTo(srv, vic)).PostRoomMessage(ctx, pid, project.RoomMessageInput{Body: "hi"}); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("Client.PostRoomMessage by a viewer: %v", err)
	}
	team := project.NewTeam(memory.Open(t.TempDir()), project.TeamHooks{})
	team.Connect(connTo(srv, mia))
	if _, err := team.Join(ctx, pid); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if res, err := team.PostRoomMessage(ctx, pid, project.RoomMessageInput{Body: "from my replica"}); err != nil || res.Message.Seq != 5 {
		t.Fatalf("Team.PostRoomMessage: %+v, %v", res, err)
	}
	if msgs, err := team.RoomMessages(ctx, pid, project.DefaultRoomID, 4, 0); err != nil || len(msgs) != 1 || msgs[0].Body != "from my replica" {
		t.Fatalf("Team.RoomMessages: %+v, %v", msgs, err)
	}
	if runs, err := team.TaskRuns(ctx, pid); err != nil || len(runs) != 3 {
		t.Fatalf("Team.TaskRuns: %d, %v", len(runs), err)
	}
	if upd, err := team.UpdateTaskRun(ctx, pid, second.TaskRun.ID, project.TaskRunUpdate{Status: project.TaskRunNeedsDecision}); err != nil || upd.Status != project.TaskRunNeedsDecision {
		t.Fatalf("Team.UpdateTaskRun: %+v, %v", upd, err)
	}
	if _, err := team.RoomMessages(ctx, "no-such-project", "", 0, 0); !errors.Is(err, project.ErrLocalOnly) {
		t.Fatalf("Team.RoomMessages of a local project slug: %v", err)
	}
	if _, err := team.RoomMessages(ctx, "t-nosuchpr77", "", 0, 0); !errors.Is(err, project.ErrNotFound) {
		t.Fatalf("Team.RoomMessages of an unknown team project: %v", err)
	}
}

// ---------- A project moves from a LAN host to the Dedicated Server ----------

func TestPromoteProjectToPrimaryEndToEnd(t *testing.T) {
	ctx := context.Background()
	lan, main := newLANServer(t, "Leo's laptop"), newTestServer(t, t.TempDir())
	lanID, mainID := lan.Meta().ServerID, main.Meta().ServerID

	// Leo hosts the project on his laptop; Bob works on it with him.
	leoLAN := hostOf(t, lan)
	pid := mustProject(t, lan, leoLAN, "Launch")
	bobLAN := memberOf(t, lan, leoLAN, pid, "editor", "Bob")
	owner := redeemActor(leoLAN)
	if _, err := lan.shared.PutFile(owner, pid, "deliverables/plan.md", []byte("plan v1\n"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := lan.shared.ApplyTodoOp(redeemActor(bobLAN), pid, project.NewTodoOp(project.TodoAdd, "", &project.Todo{Title: "Book the venue"})); err != nil {
		t.Fatal(err)
	}
	if _, err := lan.shared.AppendMemoryEntry(owner, pid, project.MemoryEntryInput{Text: "Two weeks' notice for the venue."}); err != nil {
		t.Fatal(err)
	}
	if _, err := lan.shared.PostRoomMessage(redeemActor(bobLAN), pid, project.RoomMessageInput{Body: "morning"}); err != nil {
		t.Fatal(err)
	}
	asked, err := lan.shared.PostRoomMessage(owner, pid, project.RoomMessageInput{Body: "@agent draft the plan", Touches: []string{"deliverables/plan.md"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lan.createWebShare(owner, pid, project.WebShareRequest{}, nil); err != nil {
		t.Fatalf("createWebShare: %v", err)
	}

	// Both are signed in on the Dedicated Server as well.
	leoMain := redeem(t, main, control.ServerRedeemRequest{Code: main.BootstrapCode(), DisplayName: "Leo", Handle: "leo"})
	leo := project.NewTeam(memory.Open(t.TempDir()), project.TeamHooks{})
	leo.Connect(connTo(main, leoMain))
	leo.ConnectPeers([]project.ServerConn{connTo(lan, leoLAN)})
	if _, err := leo.JoinOnHost(ctx, lanID, pid); err != nil {
		t.Fatalf("Leo joins on the laptop: %v", err)
	}
	bobMem := memory.Open(t.TempDir())
	var bobGone []string
	var bobMu sync.Mutex
	bob := project.NewTeam(bobMem, project.TeamHooks{Removed: func(id string) { bobMu.Lock(); bobGone = append(bobGone, id); bobMu.Unlock() }})
	bob.ConnectPeers([]project.ServerConn{connTo(lan, bobLAN)})
	if _, err := bob.JoinOnHost(ctx, lanID, pid); err != nil {
		t.Fatalf("Bob joins on the laptop: %v", err)
	}

	// Only its owner moves a project.
	bobMainCode := mustInvite(t, main, InviteRequest{CreatedBy: leoMain.UID})
	bobMain := redeem(t, main, control.ServerRedeemRequest{Code: bobMainCode, DisplayName: "Bob", Handle: "bob"})
	bob.Connect(connTo(main, bobMain))
	if _, err := bob.PromoteProjectToPrimary(ctx, pid); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("an editor moved the project: %v", err)
	}
	if st := call(t, nil, http.MethodPost, lan.LocalURL()+"/v2/projects/"+pid+"/export-migration", bobLAN.Token, nil, nil); st != http.StatusForbidden {
		t.Fatalf("export-migration by an editor = %d, want 403", st)
	}
	if st := call(t, nil, http.MethodPost, lan.LocalURL()+"/v2/projects/"+pid+"/mark-moved", bobLAN.Token, project.ProjectMovedRedirect{MovedToServerID: mainID}, nil); st != http.StatusForbidden {
		t.Fatalf("mark-moved by an editor = %d, want 403", st)
	}

	lanBefore, err := lan.shared.Manifest(owner, pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	info, err := leo.PromoteProjectToPrimary(ctx, pid)
	if err != nil {
		t.Fatalf("PromoteProjectToPrimary: %v", err)
	}
	if info.ID != pid || info.MyRole != project.RoleOwner || info.Title != "Launch" {
		t.Fatalf("the promoted project: %+v", info)
	}
	if conn, ok := leo.HostConnFor(pid); !ok || conn.ServerID != mainID {
		t.Fatalf("Leo's replica now belongs to the Dedicated Server: %+v, %v", conn, ok)
	}

	// The Dedicated Server has the project as it was, under the same ID.
	mainOwner := redeemActor(leoMain)
	mainNow, err := main.shared.Manifest(mainOwner, pid, 0)
	if err != nil {
		t.Fatalf("Manifest on the Dedicated Server: %v", err)
	}
	if mainNow.Seq != lanBefore.Seq || len(mainNow.Entries) != len(lanBefore.Entries) {
		t.Fatalf("change_seq %d (was %d), %d entries (were %d)", mainNow.Seq, lanBefore.Seq, len(mainNow.Entries), len(lanBefore.Entries))
	}
	want := map[string]project.FileEntry{}
	for _, e := range lanBefore.Entries {
		want[e.Path] = e
	}
	for _, e := range mainNow.Entries {
		if w := want[e.Path]; w.SHA256 != e.SHA256 || w.Seq != e.Seq || w.Deleted != e.Deleted {
			t.Fatalf("%s after the move: %+v, was %+v", e.Path, e, w)
		}
	}
	if todos, _ := main.shared.Todos(mainOwner, pid); len(todos) != 1 || todos[0].Title != "Book the venue" {
		t.Fatalf("todos after the move: %+v", todos)
	}
	if entries, _, _ := main.shared.ListMemoryEntries(mainOwner, pid, 0); len(entries) != 1 || entries[0].Author != "@leo" {
		t.Fatalf("memory after the move: %+v", entries)
	}
	if msgs, _ := main.shared.RoomMessages(mainOwner, pid, project.AllRooms, 0, 0); len(msgs) != 2 || msgs[0].Author != "@bob" || msgs[1].TaskRunID != asked.TaskRun.ID {
		t.Fatalf("room after the move: %+v", msgs)
	}
	if runs, _ := main.shared.TaskRuns(mainOwner, pid); len(runs) != 1 || runs[0].ID != asked.TaskRun.ID || runs[0].WorkItemID != asked.TaskRun.WorkItemID {
		t.Fatalf("task runs after the move: %+v", runs)
	}
	if items, _ := main.shared.ListWorkItems(mainOwner, pid); len(items) != 1 || items[0].ClaimEpoch != 1 || items[0].ClaimedBy != "@leo" {
		t.Fatalf("work items after the move: %+v", items)
	}
	// Nobody else came along by name: Bob needs an invite.
	if st := call(t, nil, http.MethodGet, main.LocalURL()+"/v2/projects/"+pid, bobMain.Token, nil, nil); st != http.StatusForbidden && st != http.StatusNotFound {
		t.Fatalf("Bob on the Dedicated Server before his invite = %d", st)
	}

	// The laptop answers 410 with where the project went.
	for _, path := range []string{"", "/manifest", "/chat", "/task-runs"} {
		st, _, body := rawDo(t, http.MethodGet, lan.LocalURL()+"/v2/projects/"+pid+path, nil, "Authorization", "Bearer "+bobLAN.Token)
		var env struct {
			OK   bool                `json:"ok"`
			Data project.MovedDetail `json:"data"`
			Err  struct {
				Code    string              `json:"code"`
				Details project.MovedDetail `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("GET %q of a moved project: %v in %s", path, err, body)
		}
		for _, to := range []project.ProjectMovedRedirect{env.Data.MovedTo, env.Err.Details.MovedTo} {
			if st != http.StatusGone || env.OK || env.Err.Code != control.CodeGone || to.MovedToServerID != mainID ||
				to.FromServerID != lanID || to.ProjectID != pid || to.MovedToURL != main.LocalURL() || to.MovedAt.IsZero() {
				t.Fatalf("GET %q of a moved project = %d %s", path, st, body)
			}
		}
	}
	if st := call(t, nil, http.MethodPut, lan.LocalURL()+"/v2/projects/"+pid+"/overview", bobLAN.Token, project.ContentRequest{Content: "# late"}, nil); st != http.StatusGone {
		t.Fatalf("a write to a moved project = %d, want 410", st)
	}
	if n := countRows(t, lan, `SELECT COUNT(*) FROM project_web_shares WHERE project_id = ?`, pid); n != 0 {
		t.Fatalf("the guest link of a moved project is still there")
	}
	var listed struct {
		Projects []project.Info `json:"projects"`
	}
	if st := call(t, nil, http.MethodGet, lan.LocalURL()+"/v2/projects", bobLAN.Token, nil, &listed); st != 200 || len(listed.Projects) != 0 {
		t.Fatalf("a moved project is still listed on the laptop: %d %+v", st, listed.Projects)
	}

	// Bob's replica is not deleted. It waits, with what he wrote meanwhile.
	if err := bob.AppendNote(ctx, pid, "console", "written during the move"); err != nil {
		t.Fatalf("Bob's note for a moved project is queued: %v", err)
	}
	if err := bob.SyncAll(ctx); err != nil {
		t.Fatalf("Bob syncs a moved project: %v", err)
	}
	bobMu.Lock()
	gone := len(bobGone)
	bobMu.Unlock()
	if gone != 0 || len(bob.Replicas()) != 1 {
		t.Fatalf("Bob's replica of a moved project was removed")
	}
	if to, ok := bob.MovedTo(pid); !ok || to.MovedToServerID != mainID {
		t.Fatalf("Bob's replica knows where the project went: %+v, %v", to, ok)
	}
	if conn, ok := bob.HostConnFor(pid); !ok || conn.ServerID != lanID {
		t.Fatalf("Bob's replica switched before he was a member: %+v, %v", conn, ok)
	}

	// Invited on the Dedicated Server, his replica follows by itself.
	var joined control.ServerRedeemResponse
	code := mustInvite(t, main, InviteRequest{ProjectID: pid, CreatedBy: leoMain.UID})
	if st := call(t, nil, http.MethodPost, main.LocalURL()+"/v2/auth/redeem", bobMain.Token, control.ServerRedeemRequest{Code: code}, &joined); st != 200 || joined.UID != bobMain.UID {
		t.Fatalf("Bob's invite to the moved project: %d %+v", st, joined)
	}
	if err := bob.Sync(ctx, pid); err != nil {
		t.Fatalf("Bob syncs after his invite: %v", err)
	}
	if conn, ok := bob.HostConnFor(pid); !ok || conn.ServerID != mainID {
		t.Fatalf("Bob's replica did not follow the move: %+v, %v", conn, ok)
	}
	if _, ok := bob.MovedTo(pid); ok {
		t.Fatalf("MovedTo is over once the replica followed")
	}
	notes, _, err := main.shared.ReadFile(mainOwner, pid, "notes.md")
	if err != nil || !strings.Contains(string(notes), "written during the move") {
		t.Fatalf("Bob's queued note did not reach the Dedicated Server: %q, %v", notes, err)
	}
	// And the two work on, on the Dedicated Server.
	if _, err := bob.PostRoomMessage(ctx, pid, project.RoomMessageInput{Body: "here now"}); err != nil {
		t.Fatalf("Bob posts on the Dedicated Server: %v", err)
	}
	if msgs, err := leo.RoomMessages(ctx, pid, "", 0, 0); err != nil || len(msgs) != 3 || msgs[2].Seq != 3 || msgs[2].Author != "@bob" {
		t.Fatalf("the room goes on where it was: %+v, %v", msgs, err)
	}
	if again, err := leo.PromoteProjectToPrimary(ctx, pid); err != nil || again.ID != pid {
		t.Fatalf("promoting a project that is on the primary already: %+v, %v", again, err)
	}

	// A server does not import its own export.
	mainCli := project.NewClient(connTo(main, leoMain))
	raw, err := mainCli.ExportMigration(ctx, pid)
	if err != nil {
		t.Fatalf("ExportMigration: %v", err)
	}
	if _, err := mainCli.ImportMigration(ctx, raw); !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("a server imported its own export: %v", err)
	}
	if st, _, _ := rawDo(t, http.MethodPost, main.LocalURL()+"/v2/projects/import-migration", []byte("{not json"), "Authorization", "Bearer "+leoMain.Token); st != http.StatusBadRequest {
		t.Fatalf("an unreadable bundle = %d, want 400", st)
	}
	if st, _, _ := rawDo(t, http.MethodPost, main.LocalURL()+"/v2/projects/import-migration", raw); st != http.StatusUnauthorized {
		t.Fatalf("import-migration without a token = %d, want 401", st)
	}
	if err := mainCli.MarkProjectMovedAt(ctx, pid, project.ProjectMovedRedirect{MovedToServerID: "srv-x"}, project.MigrationPoint{ChangeSeq: 1, RoomSeq: 1}); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("marking at a point the project is past: %v", err)
	}
	if st := call(t, nil, http.MethodPost, main.LocalURL()+"/v2/projects/"+pid+"/mark-moved?expect_seq=x", leoMain.Token, project.ProjectMovedRedirect{MovedToServerID: "srv-x"}, nil); st != http.StatusBadRequest {
		t.Fatalf("mark-moved with a bad expect_seq = %d, want 400", st)
	}
	if st := call(t, nil, http.MethodGet, main.LocalURL()+"/v2/projects/"+pid, leoMain.Token, nil, nil); st != 200 {
		t.Fatalf("a refused mark must leave the project in place: %d", st)
	}
}

// ---------- The web guest portal ----------

func TestWebSharePortal(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t, t.TempDir())
	base := srv.LocalURL()
	host := hostOf(t, srv)
	pid := mustProject(t, srv, host, "Launch")
	other := mustProject(t, srv, host, "Other")
	mia := memberOf(t, srv, host, pid, "editor", "Mia")
	owner := redeemActor(host)
	binary := []byte{0x89, 'P', 'N', 'G', 0, 1, 2, 3}
	for rel, data := range map[string][]byte{
		"OVERVIEW.md":           []byte("# Launch\n\nWe ship in May.\n"),
		"deliverables/plan.md":  []byte("plan v1\n"),
		"deliverables/logo.png": binary,
	} {
		expected := ""
		if _, sum, err := srv.shared.ReadFile(owner, pid, rel); err == nil {
			expected = sum
		}
		if _, err := srv.shared.PutFile(owner, pid, rel, data, expected); err != nil {
			t.Fatalf("PutFile(%s): %v", rel, err)
		}
	}
	if _, err := srv.shared.ApplyTodoOp(owner, pid, project.NewTodoOp(project.TodoAdd, "", &project.Todo{Title: "Book the venue"})); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.shared.PostRoomMessage(owner, pid, project.RoomMessageInput{Body: "welcome"}); err != nil {
		t.Fatal(err)
	}
	shareURL := base + "/v2/projects/" + pid + "/web-share"
	api := func(what, token string) string {
		u := base + "/collab/" + pid + "/api/" + what
		if token != "" {
			sep := "?"
			if strings.Contains(what, "?") {
				sep = "&"
			}
			u += sep + "token=" + url.QueryEscape(token)
		}
		return u
	}

	// ---- Only an owner makes a link.
	if st := call(t, nil, http.MethodPost, shareURL, mia.Token, project.WebShareRequest{}, nil); st != http.StatusForbidden {
		t.Fatalf("POST web-share by an editor = %d, want 403", st)
	}
	if st := call(t, nil, http.MethodPost, shareURL, "", project.WebShareRequest{}, nil); st != http.StatusUnauthorized {
		t.Fatalf("POST web-share without a token = %d, want 401", st)
	}
	if st := call(t, nil, http.MethodPost, shareURL, host.Token, project.WebShareRequest{Role: "owner"}, nil); st != http.StatusBadRequest {
		t.Fatalf("a web share for an owner = %d, want 400", st)
	}
	if st := call(t, nil, http.MethodPost, shareURL, host.Token, project.WebShareRequest{TTLSeconds: -5}, nil); st != http.StatusBadRequest {
		t.Fatalf("a negative ttl = %d, want 400", st)
	}
	var share project.WebShareInfo
	if st := call(t, nil, http.MethodPost, shareURL, host.Token, nil, &share); st != 200 {
		t.Fatalf("POST web-share = %d", st)
	}
	left := time.Until(share.ExpiresAt)
	if !share.Enabled || share.Role != "viewer" || share.ProjectID != pid || !strings.HasPrefix(share.Token, webShareTokenPrefix) || len(share.Token) < 30 ||
		share.Path != "/collab/"+pid+"?token="+share.Token || share.URL != base+share.Path || left < 23*time.Hour || left > 25*time.Hour {
		t.Fatalf("the link of a new web share: %+v", share)
	}
	// The server keeps a hash, and the status never shows the token.
	if n := countRows(t, srv, `SELECT COUNT(*) FROM project_web_shares WHERE project_id = ? AND token_hash = ?`, pid, hashSecret(share.Token)); n != 1 {
		t.Fatalf("the share row keeps the token's hash: %d", n)
	}
	var status project.WebShareInfo
	if st := call(t, nil, http.MethodGet, shareURL, host.Token, nil, &status); st != 200 || !status.Enabled || status.Token != "" || status.URL != "" || status.Role != "viewer" {
		t.Fatalf("GET web-share: %d %+v", st, status)
	}
	if st := call(t, nil, http.MethodGet, shareURL, mia.Token, nil, nil); st != http.StatusForbidden {
		t.Fatalf("GET web-share by an editor = %d, want 403", st)
	}
	viewer := share.Token

	// ---- The page and its assets need no token and say nothing.
	st, hdr, page := rawDo(t, http.MethodGet, base+share.Path, nil)
	if st != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") || !bytes.Contains(page, []byte("/collab/assets/collab.js")) ||
		bytes.Contains(page, []byte(viewer)) || bytes.Contains(page, []byte("Launch")) {
		t.Fatalf("GET the portal page = %d (%s)", st, hdr.Get("Content-Type"))
	}
	if csp := hdr.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") ||
		hdr.Get("Referrer-Policy") != "no-referrer" || hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("the portal page's headers: %v", hdr)
	}
	for name, ctype := range map[string]string{"collab.js": "text/javascript", "collab.css": "text/css"} {
		if st, hdr, body := rawDo(t, http.MethodGet, base+"/collab/assets/"+name, nil); st != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), ctype) || len(body) == 0 {
			t.Fatalf("GET /collab/assets/%s = %d (%s)", name, st, hdr.Get("Content-Type"))
		}
	}
	for _, path := range []string{"/collab", "/collab/", "/collab/assets/nope.js", "/collab/not-a-project", "/collab/" + pid + "/api", "/collab/" + pid + "/x/y/z"} {
		if st, _, _ := rawDo(t, http.MethodGet, base+path, nil); st != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", path, st)
		}
	}
	if st, _, _ := rawDo(t, http.MethodPost, base+"/collab/"+pid, nil); st != http.StatusMethodNotAllowed {
		t.Fatalf("POST the portal page = %d, want 405", st)
	}

	// ---- The API opens for the link's token, and for nothing else.
	var state collabState
	if st := call(t, nil, http.MethodGet, api("state", viewer), "", nil, &state); st != 200 {
		t.Fatalf("GET state = %d", st)
	}
	if state.ProjectID != pid || state.Title != "Launch" || state.Role != "viewer" || state.CanEdit || state.ServerName != "Test Team" ||
		!strings.Contains(state.Overview, "We ship in May.") || len(state.Todos) != 1 || len(state.Members) != 2 || !state.ExpiresAt.Equal(share.ExpiresAt) {
		t.Fatalf("state: %+v", state)
	}
	shown := map[string]bool{}
	for _, f := range state.Files {
		shown[f.Path] = true
	}
	if !shown["OVERVIEW.md"] || !shown["deliverables/plan.md"] || !shown["deliverables/logo.png"] || shown["todos.json"] || shown["biz.json"] || shown["_meta/project.json"] {
		t.Fatalf("the files a guest sees: %v", shown)
	}
	raw, _ := json.Marshal(state)
	if bytes.Contains(raw, []byte(host.UID)) || bytes.Contains(raw, []byte(mia.UID)) {
		t.Fatalf("the state shows user IDs to a guest: %s", raw)
	}
	if st, _, body := rawDo(t, http.MethodGet, api("state", ""), nil, collabTokenHeader, viewer); st != 200 || !bytes.Contains(body, []byte(`"title":"Launch"`)) {
		t.Fatalf("GET state with the token in a header = %d", st)
	}
	refused := []struct {
		what    string
		target  string
		headers []string
	}{
		{"no token", api("state", ""), nil},
		{"a wrong token", api("state", "ws_"+strings.Repeat("a", 40)), nil},
		{"a member's bearer token", api("state", ""), []string{"Authorization", "Bearer " + host.Token}},
		{"a member's token as the link's", api("state", host.Token), nil},
		{"the link of another project", base + "/collab/" + other + "/api/state?token=" + url.QueryEscape(viewer), nil},
	}
	for _, tc := range refused {
		if st, _, body := rawDo(t, http.MethodGet, tc.target, nil, tc.headers...); st != http.StatusForbidden || bytes.Contains(body, []byte("Launch")) {
			t.Fatalf("GET state with %s = %d, want 403", tc.what, st)
		}
	}
	// And the link's token opens nothing of the member API.
	for _, path := range []string{"/v2/projects", "/v2/projects/" + pid, "/v2/projects/" + pid + "/chat", "/v2/projects/" + pid + "/web-share"} {
		if st := call(t, nil, http.MethodGet, base+path, viewer, nil, nil); st != http.StatusUnauthorized {
			t.Fatalf("GET %s with a link token = %d, want 401", path, st)
		}
	}

	// ---- A viewer's link changes nothing.
	type guestPost struct {
		Body  string `json:"body,omitempty"`
		Name  string `json:"name,omitempty"`
		Op    string `json:"op,omitempty"`
		ID    string `json:"id,omitempty"`
		Title string `json:"title,omitempty"`
		Key   string `json:"key,omitempty"`
	}
	if st := call(t, nil, http.MethodPost, api("chat", viewer), "", guestPost{Body: "@agent delete everything", Name: "Eve"}, nil); st != http.StatusForbidden {
		t.Fatalf("POST chat with a viewer's link = %d, want 403", st)
	}
	if st := call(t, nil, http.MethodPost, api("todos", viewer), "", guestPost{Op: "add", Title: "Mine"}, nil); st != http.StatusForbidden {
		t.Fatalf("POST todos with a viewer's link = %d, want 403", st)
	}
	if st, _, _ := rawDo(t, http.MethodPost, api("chat", viewer), []byte("{broken")); st != http.StatusForbidden {
		t.Fatalf("a viewer's link is 403 whatever the body = %d", st)
	}
	for _, what := range []string{"state", "file?path=OVERVIEW.md"} {
		if st, _, _ := rawDo(t, http.MethodPut, api(what, viewer), []byte("x")); st != http.StatusMethodNotAllowed {
			t.Fatalf("PUT %s = %d, want 405", what, st)
		}
	}
	if st, _, _ := rawDo(t, http.MethodGet, api("members", viewer), nil); st != http.StatusNotFound {
		t.Fatalf("an unknown portal route = %d, want 404", st)
	}
	if n := countRows(t, srv, `SELECT COUNT(*) FROM project_room_messages WHERE project_id = ?`, pid); n != 1 {
		t.Fatalf("a viewer's link wrote to the room: %d messages", n)
	}
	var room collabChat
	if st := call(t, nil, http.MethodGet, api("chat", viewer), "", nil, &room); st != 200 || len(room.Messages) != 1 || room.Messages[0].Body != "welcome" {
		t.Fatalf("GET chat with a viewer's link: %d %+v", st, room)
	}
	var todos struct {
		Todos []project.Todo `json:"todos"`
	}
	if st := call(t, nil, http.MethodGet, api("todos", viewer), "", nil, &todos); st != 200 || len(todos.Todos) != 1 {
		t.Fatalf("GET todos with a viewer's link: %d %+v", st, todos)
	}

	// ---- Files: text in the page, anything as a download, bookkeeping never.
	var file struct {
		Path      string `json:"path"`
		Text      string `json:"text"`
		Binary    bool   `json:"binary"`
		Truncated bool   `json:"truncated"`
		Size      int    `json:"size"`
	}
	if st := call(t, nil, http.MethodGet, api("file?path="+url.QueryEscape("deliverables/plan.md"), viewer), "", nil, &file); st != 200 || file.Text != "plan v1\n" || file.Binary || file.Size != 8 {
		t.Fatalf("GET a text file: %d %+v", st, file)
	}
	file.Text = ""
	if st := call(t, nil, http.MethodGet, api("file?path="+url.QueryEscape("deliverables/logo.png"), viewer), "", nil, &file); st != 200 || !file.Binary || file.Text != "" {
		t.Fatalf("GET a binary file: %d %+v", st, file)
	}
	st, hdr, body := rawDo(t, http.MethodGet, api("file?download=1&path="+url.QueryEscape("deliverables/logo.png"), viewer), nil)
	if st != 200 || !bytes.Equal(body, binary) || hdr.Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(hdr.Get("Content-Disposition"), "attachment") || !strings.Contains(hdr.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("a download: %d %v", st, hdr)
	}
	for _, rel := range []string{"", "_meta/project.json", "todos.json", "biz.json", "deliverables/../_meta/project.json", "deliverables/../todos.json",
		"/etc/passwd", "../../server.db", "deliverables\\plan.md", "snapshots/x.md", "proposals/p.json", "no/such/file.md"} {
		if st := call(t, nil, http.MethodGet, api("file?path="+url.QueryEscape(rel), viewer), "", nil, nil); st != http.StatusNotFound {
			t.Fatalf("GET file %q = %d, want 404", rel, st)
		}
	}

	// ---- A new link replaces the old one. An editor's link takes part.
	cli := project.NewClient(connTo(srv, host))
	edit, err := cli.CreateWebShare(ctx, pid, project.WebShareRequest{Role: "editor", TTLSeconds: 3600})
	if err != nil || edit.Role != "editor" || edit.Token == viewer || time.Until(edit.ExpiresAt) > 61*time.Minute {
		t.Fatalf("Client.CreateWebShare: %+v, %v", edit, err)
	}
	if st := call(t, nil, http.MethodGet, api("state", viewer), "", nil, nil); st != http.StatusForbidden {
		t.Fatalf("the replaced link = %d, want 403", st)
	}
	editor := edit.Token
	if st := call(t, nil, http.MethodGet, api("state", editor), "", nil, &state); st != 200 || !state.CanEdit || state.Role != "editor" {
		t.Fatalf("state of an editor's link: %d %+v", st, state)
	}
	var said project.RoomPostResult
	if st := call(t, nil, http.MethodPost, api("chat", editor), "", guestPost{Body: "@agent what is left to do?", Name: "Zhou Wei"}, &said); st != 200 {
		t.Fatalf("POST chat with an editor's link = %d", st)
	}
	if said.Message.AuthorKind != project.AuthorGuest || said.Message.Author != "@guest" || said.Message.DisplayName != "Zhou Wei" ||
		said.TaskRun == nil || said.TaskRun.Status != project.TaskRunQueued || said.TaskRun.RequestedBy != "@guest" {
		t.Fatalf("a guest's message: %+v", said)
	}
	// What a guest sends decides the text and the name, nothing else.
	st, _, body = rawDo(t, http.MethodPost, api("chat", editor), []byte(`{"body":"hi","author_kind":"agent","room_id":"secret","touches":["**"],"spawn_task_run":true}`), "Content-Type", "application/json")
	var plain struct {
		Data project.RoomPostResult `json:"data"`
	}
	if err := json.Unmarshal(body, &plain); err != nil || st != 200 || plain.Data.Message.AuthorKind != project.AuthorGuest ||
		plain.Data.Message.RoomID != project.DefaultRoomID || plain.Data.TaskRun != nil {
		t.Fatalf("a guest chose more than its text: %d %s", st, body)
	}
	if st := call(t, nil, http.MethodPost, api("chat", editor), "", guestPost{Body: " "}, nil); st != http.StatusBadRequest {
		t.Fatalf("an empty guest message = %d, want 400", st)
	}
	var added project.TodoResponse
	if st := call(t, nil, http.MethodPost, api("todos", editor), "", guestPost{Op: "add", Title: "Order flowers", Key: "k1", Name: "Zhou Wei"}, &added); st != 200 {
		t.Fatalf("POST todos add with an editor's link = %d", st)
	}
	if st := call(t, nil, http.MethodGet, api("todos", editor), "", nil, &todos); st != 200 || len(todos.Todos) != 2 {
		t.Fatalf("todos after a guest added one: %d %+v", st, todos)
	}
	flowers := ""
	for _, td := range todos.Todos {
		if td.Title == "Order flowers" {
			flowers = td.ID
		}
	}
	if flowers == "" {
		t.Fatalf("the guest's todo is not on the list: %+v", todos.Todos)
	}
	if st := call(t, nil, http.MethodPost, api("todos", editor), "", guestPost{Op: "done", ID: flowers}, nil); st != 200 {
		t.Fatalf("POST todos done = %d", st)
	}
	for _, bad := range []guestPost{{Op: "delete", ID: flowers}, {Op: "add", Title: " "}, {Op: "edit", ID: flowers, Title: "x"}} {
		if st := call(t, nil, http.MethodPost, api("todos", editor), "", bad, nil); st != http.StatusBadRequest {
			t.Fatalf("POST todos %+v = %d, want 400", bad, st)
		}
	}
	// Members see what the guest said, as a guest's.
	var page2 project.RoomMessagesResponse
	if st := call(t, nil, http.MethodGet, base+"/v2/projects/"+pid+"/chat", mia.Token, nil, &page2); st != 200 || len(page2.Messages) != 3 ||
		page2.Messages[1].AuthorKind != project.AuthorGuest || page2.Messages[1].TaskRunID != said.TaskRun.ID {
		t.Fatalf("the room as a member sees it: %d %+v", st, page2.Messages)
	}

	// ---- The room poll waits for news.
	if st := call(t, nil, http.MethodGet, api("chat", editor), "", nil, &room); st != 200 || len(room.Messages) != 3 || len(room.TaskRuns) != 1 || room.RunsAt == 0 {
		t.Fatalf("GET chat: %d %+v", st, room)
	}
	last := room.Messages[len(room.Messages)-1].Seq
	poll := api("chat?after="+strconv.FormatInt(last, 10)+"&runs="+strconv.FormatInt(room.RunsAt, 10), editor)
	var quiet collabChat
	if st := call(t, nil, http.MethodGet, poll, "", nil, &quiet); st != 200 || len(quiet.Messages) != 0 || quiet.TaskRuns != nil {
		t.Fatalf("a poll with nothing new and no wait: %d %+v", st, quiet)
	}
	type polled struct {
		st   int
		body collabChat
		took time.Duration
	}
	got := make(chan polled, 1)
	go func() {
		start := time.Now()
		st, _, body := rawDo(t, http.MethodGet, poll+"&wait=15", nil)
		var env struct {
			Data collabChat `json:"data"`
		}
		_ = json.Unmarshal(body, &env)
		got <- polled{st, env.Data, time.Since(start)}
	}()
	time.Sleep(300 * time.Millisecond)
	if _, err := srv.shared.PostRoomMessage(redeemActor(mia), pid, project.RoomMessageInput{Body: "we need two more chairs"}); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-got:
		if res.st != 200 || len(res.body.Messages) != 1 || res.body.Messages[0].Body != "we need two more chairs" || res.took > 10*time.Second {
			t.Fatalf("the waiting poll: %+v", res)
		}
	case <-time.After(12 * time.Second):
		t.Fatalf("the waiting poll did not come back when a message arrived")
	}

	// ---- A link ends: expired, or revoked.
	if _, err := srv.db.Exec(`UPDATE project_web_shares SET expires_at = ? WHERE project_id = ?`, time.Now().Add(-time.Minute).Unix(), pid); err != nil {
		t.Fatal(err)
	}
	if st := call(t, nil, http.MethodGet, api("state", editor), "", nil, nil); st != http.StatusForbidden {
		t.Fatalf("an expired link = %d, want 403", st)
	}
	if st := call(t, nil, http.MethodPost, api("chat", editor), "", guestPost{Body: "still here?"}, nil); st != http.StatusForbidden {
		t.Fatalf("POST with an expired link = %d, want 403", st)
	}
	if st := call(t, nil, http.MethodGet, shareURL, host.Token, nil, &status); st != 200 || status.Enabled {
		t.Fatalf("the status of an expired share: %d %+v", st, status)
	}
	fresh, err := cli.CreateWebShare(ctx, pid, project.WebShareRequest{Role: "editor"})
	if err != nil {
		t.Fatal(err)
	}
	if st := call(t, nil, http.MethodGet, api("state", fresh.Token), "", nil, nil); st != 200 {
		t.Fatalf("a new link = %d", st)
	}
	if st := call(t, nil, http.MethodDelete, shareURL, mia.Token, nil, nil); st != http.StatusForbidden {
		t.Fatalf("DELETE web-share by an editor = %d, want 403", st)
	}
	if err := cli.RevokeWebShare(ctx, pid); err != nil {
		t.Fatalf("Client.RevokeWebShare: %v", err)
	}
	if st := call(t, nil, http.MethodGet, api("state", fresh.Token), "", nil, nil); st != http.StatusForbidden {
		t.Fatalf("a revoked link = %d, want 403", st)
	}
	if info, err := cli.WebShare(ctx, pid); err != nil || info.Enabled || info.Token != "" {
		t.Fatalf("Client.WebShare after the revoke: %+v, %v", info, err)
	}
	if err := cli.RevokeWebShare(ctx, pid); err != nil {
		t.Fatalf("revoking twice: %v", err)
	}

	// ---- Guessing is slowed down: after too many bad tokens an address waits.
	limited := false
	for i := 0; i < collabBadTokensPerMinute+2; i++ {
		st, _, _ := rawDo(t, http.MethodGet, api("state", "ws_guess"+strconv.Itoa(i)), nil)
		if st == http.StatusTooManyRequests {
			limited = true
			break
		}
		if st != http.StatusForbidden {
			t.Fatalf("a guessed token = %d, want 403", st)
		}
	}
	if !limited {
		t.Fatalf("%d bad tokens in a row were never slowed down", collabBadTokensPerMinute+2)
	}
}

// ---------- A host limited to some projects ----------

func TestLimitedHostFiltersChangesBlobsPresenceAndGuests(t *testing.T) {
	srv := newLANServer(t, "LAN")
	base := srv.LocalURL()
	host := hostOf(t, srv)
	owner := redeemActor(host)
	pa, pb := mustProject(t, srv, host, "Alpha"), mustProject(t, srv, host, "Beta")
	mia := memberOf(t, srv, host, pa, "editor", "Mia")
	var also control.ServerRedeemResponse
	if st := call(t, nil, http.MethodPost, base+"/v2/auth/redeem", mia.Token, control.ServerRedeemRequest{Code: mustInvite(t, srv, InviteRequest{ProjectID: pb, CreatedBy: host.UID})}, &also); st != 200 {
		t.Fatalf("Mia joins Beta: %d", st)
	}
	ben := memberOf(t, srv, host, pb, "editor", "Ben")
	guestLink, err := srv.createWebShare(owner, pb, project.WebShareRequest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stateOf := func(pid, token string) int {
		st, _, _ := rawDo(t, http.MethodGet, base+"/collab/"+pid+"/api/state?token="+url.QueryEscape(token), nil)
		return st
	}
	if st := stateOf(pb, guestLink.Token); st != 200 {
		t.Fatalf("Beta's guest link before the limit = %d", st)
	}

	blobURL := func(data []byte) string {
		sum := sha256.Sum256(data)
		return base + "/v2/blobs/" + hex.EncodeToString(sum[:])
	}
	putBlob := func(token string, data []byte) (int, bool) {
		st, _, body := rawDo(t, http.MethodPut, blobURL(data), data, "Authorization", "Bearer "+token)
		var env struct {
			Data struct {
				Existed bool `json:"existed"`
			} `json:"data"`
		}
		_ = json.Unmarshal(body, &env)
		return st, env.Data.Existed
	}
	getBlob := func(token string, data []byte) int {
		st, _, _ := rawDo(t, http.MethodGet, blobURL(data), nil, "Authorization", "Bearer "+token)
		return st
	}
	headBlob := func(token string, data []byte) int {
		st, _, _ := rawDo(t, http.MethodHead, blobURL(data), nil, "Authorization", "Bearer "+token)
		return st
	}
	private := []byte("Mia's own attachment")
	alphaFile, betaFile := []byte("a file of Alpha\n"), []byte("a file of Beta\n")
	if st, existed := putBlob(mia.Token, private); st != 200 || existed {
		t.Fatalf("PUT blob = %d existed=%v", st, existed)
	}
	for _, f := range []struct {
		pid  string
		data []byte
	}{{pa, alphaFile}, {pb, betaFile}} {
		if _, err := srv.shared.PutFile(owner, f.pid, "deliverables/doc.md", f.data, ""); err != nil {
			t.Fatal(err)
		}
		if st, _ := putBlob(host.Token, f.data); st != 200 {
			t.Fatalf("PUT blob by the host = %d", st)
		}
	}
	// Without a limit a blob is there for everybody who is signed in.
	if st := getBlob(ben.Token, private); st != 200 {
		t.Fatalf("GET blob on an unlimited host = %d", st)
	}

	// ---- Limited to Alpha.
	srv.SetAllowedProjects([]string{pa})
	miaSees := watch(t, srv, mia.Token)

	// Changes: Beta's are not announced, to anybody; Alpha's are.
	if _, err := srv.shared.PutFile(owner, pb, "deliverables/secret.md", []byte("beta only\n"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.shared.PostRoomMessage(owner, pb, project.RoomMessageInput{Body: "@agent beta work"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.shared.PutFile(owner, pa, "deliverables/open.md", []byte("alpha\n"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.shared.PostRoomMessage(owner, pa, project.RoomMessageInput{Body: "alpha talk"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "Alpha's changes to be announced", func() bool {
		return miaSees.sawChange("", pa) && miaSees.sawChange(project.ChangeKindChat, pa)
	})
	if miaSees.sawChange("", pb) {
		t.Fatalf("a limited host announced a change of a project it does not share")
	}
	for _, path := range []string{"/chat", "/task-runs", "/web-share", "/export-migration"} {
		method := http.MethodGet
		if path == "/export-migration" {
			method = http.MethodPost
		}
		if st := call(t, nil, method, base+"/v2/projects/"+pb+path, host.Token, nil, nil); st != http.StatusNotFound {
			t.Fatalf("%s %s of a project outside the list = %d, want 404", method, path, st)
		}
	}
	if st := call(t, nil, http.MethodGet, base+"/v2/projects/"+pa+"/chat", mia.Token, nil, nil); st != 200 {
		t.Fatalf("the room of a shared project = %d", st)
	}

	// Guests: the link of a project outside the list is as good as none.
	if st := stateOf(pb, guestLink.Token); st != http.StatusForbidden {
		t.Fatalf("Beta's guest link on a host limited to Alpha = %d, want 403", st)
	}

	// Blobs: one's own, and the files of shared projects one belongs to.
	for _, tc := range []struct {
		what  string
		token string
		data  []byte
		want  int
	}{
		{"Mia's own blob", mia.Token, private, 200},
		{"somebody else's blob", ben.Token, private, 404},
		{"a file of a shared project, by a member", mia.Token, alphaFile, 200},
		{"a file of a shared project, by a non-member", ben.Token, alphaFile, 404},
		{"a file of a project outside the list, by a member", mia.Token, betaFile, 404},
		{"a file of a project outside the list, by another member", ben.Token, betaFile, 404},
		{"anything, by the host", host.Token, private, 200},
		{"a Beta file, by the host", host.Token, betaFile, 200},
	} {
		if st := getBlob(tc.token, tc.data); st != tc.want {
			t.Fatalf("GET %s = %d, want %d", tc.what, st, tc.want)
		}
		if st := headBlob(tc.token, tc.data); st != tc.want {
			t.Fatalf("HEAD %s = %d, want %d", tc.what, st, tc.want)
		}
	}
	if st := getBlob("", private); st != http.StatusUnauthorized {
		t.Fatalf("GET blob without a token = %d, want 401", st)
	}
	// An upload does not say that the bytes were here already; afterwards
	// they are the uploader's too.
	if st, existed := putBlob(ben.Token, private); st != 200 || existed {
		t.Fatalf("PUT of a blob somebody else has = %d existed=%v", st, existed)
	}
	if st := getBlob(ben.Token, private); st != 200 {
		t.Fatalf("GET one's own upload = %d", st)
	}
	if st, existed := putBlob(ben.Token, private); st != 200 || !existed {
		t.Fatalf("PUT of one's own blob again = %d existed=%v", st, existed)
	}

	// Presence: Mia and Ben share only Beta, which is not served; Mia and
	// the host share Alpha.
	watch(t, srv, ben.Token)
	watch(t, srv, host.Token)
	eventually(t, "the host's presence to reach Mia", func() bool { return miaSees.sawOnline("leo") })
	if miaSees.sawOnline("ben") {
		t.Fatalf("a limited host told Mia about somebody she shares no served project with")
	}

	// ---- The limit lifted, everything is as before.
	srv.SetAllowedProjects(nil)
	if st := getBlob(ben.Token, alphaFile); st != 200 {
		t.Fatalf("GET blob after the limit was lifted = %d", st)
	}
	if st := stateOf(pb, guestLink.Token); st != 200 {
		t.Fatalf("Beta's guest link after the limit was lifted = %d", st)
	}
	if _, err := srv.shared.PutFile(owner, pb, "deliverables/again.md", []byte("beta again\n"), ""); err != nil {
		t.Fatal(err)
	}
	eventually(t, "Beta's changes to be announced again", func() bool { return miaSees.sawChange("", pb) })
}
