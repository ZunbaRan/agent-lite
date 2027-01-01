package project

import (
	"errors"
	"slices"
	"testing"
)

func TestTaskSessionScope(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	run := mustPost(t, s, ada, pid, RoomMessageInput{Body: "@agent review"}).TaskRun
	other := mustPost(t, s, bob, pid, RoomMessageInput{Body: "@agent annotate"}).TaskRun
	room := taskRoomPrefix + run.ID
	guest := WebGuestActor(pid, "Guest", RoleEditor)
	for _, in := range []RoomMessageInput{{RoomID: room, Body: "hi", SpawnTaskRun: true}, {RoomID: room, Body: "hi", AuthorKind: AuthorAgent}} {
		if _, err := s.PostRoomMessage(bob, pid, in); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	if _, err := s.PostTaskSessionMessage(guest, pid, run.ID, TaskSessionInput{Body: "hi"}); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := s.PostTaskSessionMessage(bob, pid, run.ID, TaskSessionInput{Body: "hello"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{room, AllRooms} {
		if _, err := s.RoomMessages(guest, pid, name, 0, 0); !errors.Is(err, ErrForbidden) {
			t.Fatal(err)
		}
	}
	if otherRoom, err := s.TaskSession(ada, pid, other.ID); err != nil || len(otherRoom.Messages) != 0 {
		t.Fatalf("cross-task leak: %+v %v", otherRoom, err)
	}
}

func TestTaskSessionSingleExecutor(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	run := mustPost(t, s, ada, pid, RoomMessageInput{Body: "@agent review"}).TaskRun
	results := make(chan error, 2)
	for _, a := range []Actor{ada, bob} {
		a.DeviceID = a.Handle
		go func() {
			started, err := s.UpdateTaskRun(a, pid, run.ID, TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true, RunnerNode: "@untrusted"})
			if err == nil && started.RunnerNode != a.At() {
				t.Errorf("incorrect runner %s", started.RunnerNode)
			}
			results <- err
		}()
	}
	first, second := <-results, <-results
	if first == nil {
		first, second = second, first
	}
	if second != nil || !errors.Is(first, ErrInvalid) {
		t.Fatalf("expected exactly one start, got %v and %v", first, second)
	}
}

func TestRestrictedTaskSessionAndAssignments(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	host := ada
	host.DeviceID = "runner"
	guest := WebGuestActor(pid, "Guest", RoleEditor)
	input := RoomMessageInput{Body: "@agent review", RestrictSession: true, SessionMembers: []string{"not-a-member"}}
	if _, err := s.PostRoomMessage(host, pid, input); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown initial member: %v", err)
	}
	if _, err := s.PostRoomMessage(guest, pid, input); !errors.Is(err, ErrForbidden) {
		t.Fatalf("untrusted restricted task: %v", err)
	}
	input.SessionMembers = []string{host.UID, vic.UID}
	run := mustPost(t, s, host, pid, input).TaskRun
	if run.Assignee != "" {
		t.Fatal("public task contains private assignment")
	}
	get := func(a Actor, want string) {
		t.Helper()
		runs, err := s.TaskRuns(a, pid)
		if err != nil || len(runs) != 1 || runs[0].Assignee != want || runs[0].AssignedToMe != (want != "" && want == a.UID) || (runs[0].AssigneeHandle == "") != (want == "") {
			t.Fatalf("assignment for %s: %+v %v, want %q", a.At(), runs, err, want)
		}
	}
	get(host, host.UID)
	get(vic, host.UID)
	get(bob, "")
	get(guest, "")
	get(AutomationActor(), "")
	if _, err := s.TaskSession(bob, pid, run.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unexpected reader: %v", err)
	}
	if v, err := s.TaskSession(vic, pid, run.ID); err != nil || !v.Restricted || v.Role != RoleViewer || v.Assignee != host.UID {
		t.Fatalf("initial access: %+v %v", v, err)
	}
	start := TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true}
	if _, err := s.UpdateTaskRun(bob, pid, run.ID, start); !errors.Is(err, ErrForbidden) {
		t.Fatalf("restricted start: %v", err)
	}
	if _, err := s.UpdateTaskRun(host, pid, run.ID, start); err != nil {
		t.Fatal(err)
	}
	v, _ := s.TaskSession(host, pid, run.ID)
	epoch := v.Epoch
	act := func(a Actor, in SessionAction, want error) {
		t.Helper()
		in.Epoch = epoch
		r, err := s.ActOnTaskSession(a, pid, run.ID, in)
		if !errors.Is(err, want) {
			t.Fatalf("%s %s: %v, want %v", a.At(), in.Op, err, want)
		}
		if err == nil {
			epoch = r.Epoch
		}
	}
	assign := SessionAction{Op: "assign", UID: bob.UID}
	act(host, assign, ErrForbidden)
	act(host, SessionAction{Op: "assign", UID: vic.UID}, ErrForbidden)
	act(host, SessionAction{Op: "member", UID: bob.UID, Role: RoleEditor}, nil)
	act(bob, assign, ErrForbidden)
	act(host, SessionAction{Op: "grant", UID: bob.UID}, nil)
	grant := epoch
	var last ChangeEvent
	s.opts.OnChange = func(ev ChangeEvent) { last = ev }
	act(host, assign, nil)
	if last.Kind != ChangeKindSessionAssignment || len(last.Notify) != 3 {
		t.Fatalf("assignment event: %+v", last)
	}
	get(bob, bob.UID)
	get(guest, "")
	get(host, bob.UID)
	if v, err := s.TaskSession(bob, pid, run.ID); err != nil || v.Epoch != grant || v.Controller != bob.UID || v.Executor || v.Manager {
		t.Fatalf("assignment changed control: %+v %v", v, err)
	}
	act(host, SessionAction{Op: "assign"}, nil)
	get(bob, "")
	act(host, assign, nil)
	act(host, SessionAction{Op: "member", UID: bob.UID, Role: RoleViewer}, nil)
	get(bob, "")
	if v, err := s.TaskSession(host, pid, run.ID); err != nil || v.Controller != "" || v.Assignee != "" {
		t.Fatalf("demotion: %+v %v", v, err)
	}
	act(host, SessionAction{Op: "member", UID: bob.UID, Role: RoleEditor}, nil)
	act(host, assign, nil)
	if _, err := s.RemoveMember(host, pid, bob.At()); err != nil {
		t.Fatal(err)
	}
	get(host, "")
	if _, err := s.PostTaskSessionMessage(host, pid, run.ID, TaskSessionInput{Body: "after removal"}); err != nil {
		t.Fatal(err)
	}
	if last.Kind != ChangeKindSession || len(last.Notify) != 2 || slices.Contains(last.Notify, bob.UID) {
		t.Fatalf("removed member received updates: %+v", last)
	}
	if _, err := s.SetMember(host, pid, bob.At(), RoleEditor); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TaskSession(bob, pid, run.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("restricted rejoin: %v", err)
	}
	act(host, SessionAction{Op: "open"}, nil)
	act(host, SessionAction{Op: "member", UID: bob.UID, Role: RoleViewer}, nil)
	if _, err := s.RemoveMember(host, pid, bob.At()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMember(host, pid, bob.At(), RoleEditor); err != nil {
		t.Fatal(err)
	}
	if v, err := s.TaskSession(bob, pid, run.ID); err != nil || v.Role != RoleViewer {
		t.Fatalf("open rejoin bypassed demotion: %+v %v", v, err)
	}
}
