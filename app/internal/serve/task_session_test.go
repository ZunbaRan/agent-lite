package serve

import (
	"errors"
	"net/http"
	"testing"

	"agentlite/internal/memory"
	"agentlite/internal/project"
)

func TestTaskSessionAcrossMembers(t *testing.T) {
	ctx := t.Context()
	srv := newTestServer(t, t.TempDir())
	host := hostOf(t, srv)
	pid := mustProject(t, srv, host, "Task session")
	mia := memberOf(t, srv, host, pid, "editor", "Mia")
	vic := memberOf(t, srv, host, pid, "viewer", "Vic")
	owner := project.NewClient(connTo(srv, host))
	res, err := owner.PostRoomMessage(ctx, pid, project.RoomMessageInput{Body: "@agent review"})
	if err != nil || res.TaskRun == nil {
		t.Fatal(err)
	}
	id := res.TaskRun.ID
	endpoint := srv.LocalURL() + "/v2/projects/" + pid + "/task-runs/" + id + "/session"
	if st := call(t, nil, http.MethodGet, endpoint, "", nil, nil); st != 401 {
		t.Fatal(st)
	}
	team := project.NewTeam(memory.Open(t.TempDir()), project.TeamHooks{})
	team.Connect(connTo(srv, mia))
	if _, err = team.Join(ctx, pid); err != nil {
		t.Fatal(err)
	}
	first, err := team.PostTaskSessionMessage(ctx, pid, id, "@agent check deadlines")
	if err != nil || first.Author != "@mia" || first.ReplyTo != res.Message.ID || first.TaskRunID != "" {
		t.Fatalf("post = %+v, %v", first, err)
	}
	var second project.RoomMessage
	if st := call(t, nil, http.MethodPost, endpoint, host.Token, project.TaskSessionInput{Body: "checking now"}, &second); st != 200 || second.Author != "@leo" {
		t.Fatalf("owner post: %d %+v", st, second)
	}
	got, err := team.TaskSession(ctx, pid, id)
	if err != nil || got.Role != project.RoleEditor || got.Run.ID != id || len(got.Messages) != 2 || got.Messages[0].ID != first.ID || got.Messages[1].ID != second.ID {
		t.Fatalf("read: %+v %v", got, err)
	}
	var view project.TaskSession
	if st := call(t, nil, http.MethodGet, endpoint, vic.Token, nil, &view); st != 200 || view.Role != project.RoleViewer || len(view.Messages) != 2 {
		t.Fatalf("view: %d %+v", st, view)
	}
	if st := call(t, nil, http.MethodPost, endpoint, vic.Token, project.TaskSessionInput{Body: "no"}, nil); st != 403 {
		t.Fatalf("viewer wrote: %d", st)
	}
	if runs, err := team.TaskRuns(ctx, pid); err != nil || len(runs) != 1 || runs[0].Status != project.TaskRunQueued {
		t.Fatalf("a suggestion started work: %+v %v", runs, err)
	}
	if msgs, err := team.RoomMessages(ctx, pid, "", 0, 0); err != nil || len(msgs) != 1 {
		t.Fatalf("room leaked: %+v %v", msgs, err)
	}
	if _, err := team.PostTaskSessionMessage(ctx, pid, "run-unknown", "hello"); !errors.Is(err, project.ErrNotFound) {
		t.Errorf("missing task: %v", err)
	}
	h := project.NewTeam(memory.Open(t.TempDir()), project.TeamHooks{})
	h.Connect(connTo(srv, host))
	if _, err := h.Join(ctx, pid); err != nil {
		t.Fatal(err)
	}
	if _, err := h.UpdateTaskRun(ctx, pid, id, project.TaskRunUpdate{Status: project.TaskRunRunning, StartIfQueued: true}); err != nil {
		t.Fatal(err)
	}
	v, err := h.TaskSession(ctx, pid, id)
	if err != nil || !v.Executor || v.Runner != host.UID {
		t.Fatalf("runner: %+v %v", v, err)
	}
	grant, err := h.ActOnTaskSession(ctx, pid, id, project.SessionAction{Op: "grant", UID: mia.UID, Epoch: v.Epoch})
	if err != nil || !grant.Granted {
		t.Fatalf("grant: %+v %v", grant, err)
	}
	if _, err := team.ActOnTaskSession(ctx, pid, id, project.SessionAction{Op: "send", Body: "recheck", Epoch: grant.Epoch, Number: 1}); err != nil {
		t.Fatal(err)
	}
	taken, err := h.ActOnTaskSession(ctx, pid, id, project.SessionAction{Op: "take", Epoch: grant.Epoch, Idle: true, ClaimID: "host-one"})
	if err != nil || taken.Command == nil || taken.Command.Author.UID != mia.UID || taken.Command.Body != "recheck" {
		t.Fatalf("take: %+v %v", taken, err)
	}
	begin := project.SessionAction{Op: "begin", Epoch: grant.Epoch, Number: 1, ClaimID: "host-one"}
	if r, err := h.ActOnTaskSession(ctx, pid, id, begin); err != nil || !r.Dispatch || r.Command == nil || r.Command.Body != "recheck" {
		t.Fatalf("begin: %+v %v", r, err)
	}
	if r, err := h.ActOnTaskSession(ctx, pid, id, begin); err != nil || r.Dispatch {
		t.Fatalf("duplicate dispatch: %+v %v", r, err)
	}
	if _, err := h.ActOnTaskSession(ctx, pid, id, project.SessionAction{Op: "progress", Epoch: grant.Epoch, Activity: []project.SessionActivity{{Number: 1, Phase: "writing", Characters: 3, Preview: "not shared"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ActOnTaskSession(ctx, pid, id, project.SessionAction{Op: "receipt", Epoch: grant.Epoch, Number: 1, ClaimID: "host-one", Status: "done", Body: "not shared"}); err != nil {
		t.Fatal(err)
	}
	if v, err := team.TaskSession(ctx, pid, id); err != nil || len(v.Activity) != 1 || v.Activity[0].Characters != 3 || v.Activity[0].Preview != "" || len(v.Turns) != 1 || v.Turns[0].Status != "done" || v.Turns[0].Preview != "" {
		t.Fatalf("live: %+v %v", v, err)
	}
	if _, err := h.ActOnTaskSession(ctx, pid, id, project.SessionAction{Op: "restrict", Epoch: grant.Epoch}); err != nil {
		t.Fatal(err)
	}
	if st := call(t, nil, http.MethodGet, endpoint, mia.Token, nil, nil); st != 403 {
		t.Fatalf("hidden: %d", st)
	}
	if _, err := srv.shared.RemoveMember(project.Actor{UID: host.UID, Handle: host.Handle}, pid, "@mia"); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		if st := call(t, nil, method, endpoint, mia.Token, project.TaskSessionInput{Body: "after removal"}, nil); st != 403 {
			t.Fatalf("removed user %s: %d", method, st)
		}
	}
}

func TestTaskSessionRestrictedCreationNeedsDedicatedRoute(t *testing.T) {
	ctx := t.Context()
	srv := newTestServer(t, t.TempDir())
	host := hostOf(t, srv)
	pid := mustProject(t, srv, host, "Restricted")
	mia := memberOf(t, srv, host, pid, "editor", "Mia")
	vic := memberOf(t, srv, host, pid, "viewer", "Vic")
	owner := project.NewClient(connTo(srv, host))
	in := project.RoomMessageInput{Body: "@agent review", RestrictSession: true, SessionMembers: []string{mia.UID}}
	path := srv.LocalURL() + "/v2/projects/" + pid + "/chat"
	if st := call(t, nil, http.MethodPost, path, host.Token, in, nil); st != http.StatusBadRequest {
		t.Fatalf("restricted session accepted on legacy route: %d", st)
	}
	if st := call(t, nil, http.MethodPost, path+"/restricted", host.Token, project.RoomMessageInput{Body: "@agent review"}, nil); st != http.StatusBadRequest {
		t.Fatalf("missing restriction accepted: %d", st)
	}
	res, err := owner.PostRoomMessage(ctx, pid, in)
	if err != nil || res.TaskRun == nil {
		t.Fatalf("post: %+v %v", res, err)
	}
	session := srv.LocalURL() + "/v2/projects/" + pid + "/task-runs/" + res.TaskRun.ID + "/session"
	var view project.TaskSession
	if st := call(t, nil, http.MethodGet, session, mia.Token, nil, &view); st != 200 || !view.Restricted || view.Role != project.RoleEditor {
		t.Fatalf("selected member: %d %+v", st, view)
	}
	if st := call(t, nil, http.MethodGet, session, vic.Token, nil, nil); st != 403 {
		t.Fatalf("unselected member: %d", st)
	}
	if tasks, err := project.NewClient(connTo(srv, vic)).TaskRuns(ctx, pid); err != nil || len(tasks) != 1 || tasks[0].Assignee != "" || tasks[0].AssigneeHandle != "" {
		t.Fatalf("public task projection: %+v %v", tasks, err)
	}
	assign := project.SessionAction{Op: "assign", UID: mia.UID, Epoch: view.Epoch}
	// The pre-cutover route is gone: an old client must not reach the lease.
	if st := call(t, nil, http.MethodPost, session+"/control", host.Token, assign, nil); st != http.StatusNotFound {
		t.Fatalf("legacy control route: %d, want 404", st)
	}
	if tasks, err := project.NewClient(connTo(srv, mia)).TaskRuns(ctx, pid); err != nil || len(tasks) != 1 || tasks[0].Assignee != host.UID || tasks[0].AssignedToMe {
		t.Fatalf("legacy control route changed the task: %+v %v", tasks, err)
	}
	if st := call(t, nil, http.MethodPost, session+"/control-v2", host.Token, assign, nil); st != 200 {
		t.Fatalf("control authorization: %d", st)
	}
	if tasks, err := project.NewClient(connTo(srv, mia)).TaskRuns(ctx, pid); err != nil || len(tasks) != 1 || tasks[0].Assignee != mia.UID || !tasks[0].AssignedToMe {
		t.Fatalf("assignment: %+v %v", tasks, err)
	}
}
