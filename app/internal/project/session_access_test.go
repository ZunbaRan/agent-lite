package project

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestTaskSessionAccessAndControl(t *testing.T) {
	s, pid, clock := newSharedForTest(t)
	id := mustPost(t, s, ada, pid, RoomMessageInput{Body: "@agent review"}).TaskRun.ID
	host := ada
	host.DeviceID = "original"
	if _, err := s.UpdateTaskRun(host, pid, id, TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true}); err != nil {
		t.Fatal(err)
	}
	view, err := s.TaskSession(host, pid, id)
	if err != nil || !view.Executor || !view.Manager {
		t.Fatalf("initial: %+v %v", view, err)
	}
	epoch := view.Epoch
	act := func(a Actor, in SessionAction, want error) SessionResult {
		t.Helper()
		if in.Epoch == 0 {
			in.Epoch = epoch
		}
		got, err := s.ActOnTaskSession(a, pid, id, in)
		if !errors.Is(err, want) {
			t.Fatalf("%s %s: %v, want %v", a.At(), in.Op, err, want)
		}
		if err == nil {
			epoch = got.Epoch
		}
		return got
	}
	grant := SessionAction{Op: "grant", UID: bob.UID}
	take := SessionAction{Op: "take", Idle: true, ClaimID: "first"}
	act(ada, grant, ErrForbidden) // same user, different device
	act(bob, SessionAction{Op: "restrict"}, ErrForbidden)
	act(host, SessionAction{Op: "restrict"}, nil)
	if _, err := s.TaskSession(bob, pid, id); !errors.Is(err, ErrForbidden) {
		t.Fatalf("hidden: %v", err)
	}
	if _, err := s.UpdateTaskRun(bob, pid, id, TaskRunUpdate{Summary: "tamper"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("tamper: %v", err)
	}
	act(host, grant, ErrForbidden)
	act(host, SessionAction{Op: "member", UID: vic.UID, Role: RoleEditor}, ErrInvalid)
	act(host, SessionAction{Op: "member", UID: bob.UID, Role: RoleViewer}, nil)
	if _, err := s.PostTaskSessionMessage(bob, pid, id, TaskSessionInput{Body: "read only"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read-only: %v", err)
	}
	act(host, grant, ErrForbidden)
	act(host, SessionAction{Op: "member", UID: bob.UID, Role: RoleEditor}, nil)
	live := SessionAction{Op: "progress", Activity: []SessionActivity{{Phase: "tool", Tool: "read"}, {Phase: "writing", Characters: 4}, {Phase: "writing", Characters: 7}}}
	act(bob, live, ErrForbidden)
	act(host, live, nil)
	act(host, grant, nil)
	send := SessionAction{Op: "send", Number: 1, Body: "private instruction"}
	act(bob, send, nil)
	act(bob, send, nil) // HTTP reply lost, retry must be idempotent
	act(bob, SessionAction{Op: "send", Number: 1, Body: "different"}, ErrInvalid)
	act(bob, take, ErrForbidden)
	act(ada, take, ErrForbidden)
	if act(host, SessionAction{Op: "take", ClaimID: "busy"}, nil).Command != nil {
		t.Fatal("dispatched while busy")
	}
	if got := act(host, take, nil).Command; got == nil || got.Body != send.Body || got.Author.UID != bob.UID {
		t.Fatalf("dispatch: %+v", got)
	}
	if retry := act(host, take, nil); retry.Command == nil || retry.Dispatch || retry.Command.ClaimID != "first" {
		t.Fatalf("lost claim reply: %+v", retry)
	}
	act(host, SessionAction{Op: "receipt", Number: 1, ClaimID: "first", Status: "done"}, ErrInvalid)
	begin := SessionAction{Op: "begin", Number: 1, ClaimID: "first"}
	if !act(host, begin, nil).Dispatch || act(host, begin, nil).Dispatch {
		t.Fatal("begin must dispatch once")
	}
	act(host, SessionAction{Op: "receipt", Number: 1, ClaimID: "first", Status: "running"}, nil)
	if act(host, take, nil).Command != nil {
		t.Fatal("claimed twice")
	}
	if v, err := s.TaskSession(bob, pid, id); err != nil || len(v.Activity) != 2 || v.Activity[1].Characters != 7 || len(v.Messages) != 1 {
		t.Fatalf("activity: %+v %v", v, err)
	}
	if msgs, err := s.RoomMessages(vic, pid, AllRooms, 0, 0); err != nil || len(msgs) != 1 {
		t.Fatalf("public leak: %+v %v", msgs, err)
	}
	act(bob, SessionAction{Op: "stop", Number: 2}, nil)
	if act(host, take, nil).Command != nil {
		t.Fatal("stale claim picked up new work")
	}
	if c := act(host, SessionAction{Op: "take", ClaimID: "interrupt"}, nil).Command; c == nil || c.Action != "stop" || c.Target != 1 {
		t.Fatal("couldn't interrupt running task")
	}
	if !act(host, SessionAction{Op: "begin", Number: 2, ClaimID: "interrupt"}, nil).Dispatch {
		t.Fatal("stop not dispatched")
	}
	act(host, SessionAction{Op: "receipt", Number: 2, ClaimID: "interrupt", Status: "done"}, nil)
	if v, err := s.TaskSession(bob, pid, id); err != nil || len(v.Turns) != 2 || v.Turns[0].Status != "running" || v.Turns[1].Status != "done" {
		t.Fatalf("stop request is not an execution result: %+v %v", v, err)
	}
	act(host, SessionAction{Op: "receipt", Number: 1, ClaimID: "first", Status: "stopped"}, nil)
	send.Number = 3
	act(bob, send, nil)
	old := epoch
	act(host, SessionAction{Op: "reclaim"}, nil)
	act(host, grant, nil)
	act(bob, SessionAction{Op: "stop", Number: 4, Epoch: old}, ErrForbidden)
	if act(host, take, nil).Command != nil {
		t.Fatal("obsolete command survived reclaim")
	}
	send.Number = 4
	act(bob, send, nil)
	clock.advance(31 * time.Minute)
	act(host, take, ErrForbidden)
	v, err := s.TaskSession(host, pid, id)
	if err != nil || v.Controller != "" || v.Pending {
		t.Fatalf("expired: %+v %v", v, err)
	}
	epoch = v.Epoch
	act(host, grant, nil)
	if _, err := s.RemoveMember(host, pid, "@bob"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMember(host, pid, "@bob", RoleEditor); err != nil {
		t.Fatal(err)
	}
	act(host, take, ErrForbidden)
	if _, err := s.TaskSession(bob, pid, id); !errors.Is(err, ErrForbidden) {
		t.Fatal("rejoining restored restricted access")
	}
}

func TestTaskSessionConcurrentDispatch(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	host := ada
	host.DeviceID = "runner"
	id := mustPost(t, s, ada, pid, RoomMessageInput{Body: "@agent work"}).TaskRun.ID
	if _, err := s.UpdateTaskRun(host, pid, id, TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true}); err != nil {
		t.Fatal(err)
	}
	v, _ := s.TaskSession(host, pid, id)
	grant, err := s.ActOnTaskSession(host, pid, id, SessionAction{Op: "grant", UID: bob.UID, Epoch: v.Epoch})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActOnTaskSession(bob, pid, id, SessionAction{Op: "send", Epoch: grant.Epoch, Number: 1, Body: "once"}); err != nil {
		t.Fatal(err)
	}
	results := make(chan *SessionCommand, 8)
	for i := range 8 {
		go func() {
			r, err := s.ActOnTaskSession(host, pid, id, SessionAction{Op: "take", Epoch: grant.Epoch, Idle: true, ClaimID: fmt.Sprintf("claim-%d", i)})
			if err != nil {
				t.Error(err)
			}
			results <- r.Command
		}()
	}
	count := 0
	var claim string
	for range 8 {
		if c := <-results; c != nil {
			count++
			claim = c.ClaimID
		}
	}
	if count != 1 {
		t.Fatalf("claims: %d", count)
	}
	begins := make(chan bool, 8)
	for range 8 {
		go func() {
			r, err := s.ActOnTaskSession(host, pid, id, SessionAction{Op: "begin", Epoch: grant.Epoch, Number: 1, ClaimID: claim})
			if err != nil {
				t.Error(err)
			}
			begins <- r.Dispatch
		}()
	}
	count = 0
	for range 8 {
		if <-begins {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("executions: %d", count)
	}
}

func TestTaskSessionRecoveryAndLateReceipts(t *testing.T) {
	s, pid, clock := newSharedForTest(t)
	host := ada
	host.DeviceID = "run-device"
	id := mustPost(t, s, host, pid, RoomMessageInput{Body: "@agent review"}).TaskRun.ID
	if _, err := s.UpdateTaskRun(host, pid, id, TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true}); err != nil {
		t.Fatal(err)
	}
	get := func() TaskSession {
		t.Helper()
		v, err := s.TaskSession(host, pid, id)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	epoch := get().Epoch
	act := func(a Actor, in SessionAction, want error) SessionResult {
		t.Helper()
		if in.Epoch == 0 {
			in.Epoch = epoch
		}
		r, err := s.ActOnTaskSession(a, pid, id, in)
		if !errors.Is(err, want) {
			t.Fatalf("%s %s # %d: %v, want %v", a.At(), in.Op, in.Number, err, want)
		}
		if err == nil {
			epoch = r.Epoch
		}
		return r
	}
	restart := func() {
		t.Helper()
		next, err := OpenShared(s.root, s.db, s.opts)
		if err != nil {
			t.Fatal(err)
		}
		s = next
	}
	grant := SessionAction{Op: "grant", UID: bob.UID, SharePreview: true}
	act(host, grant, nil)
	send := SessionAction{Op: "send", Number: 1, Body: "submit"}
	take := SessionAction{Op: "take", ClaimID: "claim-1", Idle: true}
	begin := SessionAction{Op: "begin", ClaimID: "claim-1", Number: 1}
	act(bob, send, nil)
	act(host, take, nil)
	restart()
	if r := act(host, take, nil); r.Dispatch || r.Command == nil || r.Command.Number != 1 {
		t.Fatalf("lost take reply: %+v", r)
	}
	if r := act(host, SessionAction{Op: "take", ClaimID: "different", Idle: true}, nil); r.Command != nil {
		t.Fatal("claim stolen after restart")
	}
	act(host, SessionAction{Op: "begin", ClaimID: "different", Number: 1}, ErrForbidden)
	act(bob, SessionAction{Op: "stop", Number: 2}, nil)
	if r := act(host, begin, nil); r.Dispatch {
		t.Fatal("canceled command dispatched")
	}
	if v := get(); v.Pending || len(v.Turns) != 2 || v.Turns[0].Status != "canceled" || v.Turns[1].Status != "done" || v.Turns[1].Target != 0 {
		t.Fatalf("stop without remote execution: %+v", v.Turns)
	}
	send.Number = 3
	take.ClaimID = "claim-3"
	begin.Number, begin.ClaimID = 3, take.ClaimID
	act(bob, send, nil)
	act(host, take, nil)
	old := epoch
	act(host, SessionAction{Op: "reclaim"}, nil)
	begin.Epoch = old
	act(host, begin, ErrForbidden)
	if v := get(); v.Turns[2].Status != "canceled" || v.SharePreview || v.Pending {
		t.Fatalf("reclaimed: %+v", v)
	}
	act(host, grant, nil)
	send.Number = 4
	take.ClaimID = "claim-4"
	begin.Number, begin.ClaimID, begin.Epoch = 4, take.ClaimID, epoch
	act(bob, send, nil)
	act(host, take, nil)
	if !act(host, begin, nil).Dispatch {
		t.Fatal("missed first begin")
	}
	restart()
	if r := act(host, begin, nil); r.Dispatch || r.Command != nil || get().Turns[3].Status != "unknown" {
		t.Fatalf("lost begin reply: %+v", r)
	}
	if r := act(host, take, nil); r.Command != nil {
		t.Fatal("replayed after begin")
	}
	receipt := SessionAction{Op: "receipt", Epoch: epoch, Number: 4, ClaimID: "claim-4", Status: "running"}
	act(ada, receipt, ErrForbidden)
	act(host, receipt, nil)
	if get().Turns[3].Status != "running" {
		t.Fatal("running receipt missing")
	}
	clock.advance(3 * time.Minute)
	if get().Turns[3].Status != "unknown" {
		t.Fatal("stale running still shown as live")
	}
	act(host, receipt, nil)
	act(host, SessionAction{Op: "progress", Epoch: epoch, Activity: []SessionActivity{{Number: 4, Phase: "approval", Preview: "private", Tool: "read", Characters: 77}}}, nil)
	if a := get().Activity; len(a) != 1 || a[0].Phase != "approval" || a[0].Preview != "" || a[0].Tool != "" || a[0].Characters != 0 {
		t.Fatalf("approval must be metadata only: %+v", a)
	}
	progress := SessionAction{Op: "progress", Epoch: epoch, Activity: []SessionActivity{{Number: 4, Phase: "writing", Preview: "shared excerpt"}}}
	act(host, progress, nil)
	if v := get(); len(v.Activity) != 2 || v.Activity[1].Preview != "shared excerpt" {
		t.Fatal(v.Activity)
	}
	act(host, SessionAction{Op: "reclaim"}, nil)
	act(host, grant, nil)
	progress.Activity[0].Preview = "leak"
	act(host, progress, ErrForbidden)
	act(host, receipt, ErrForbidden)
	receipt.Status, receipt.Body = "done", "leak"
	act(host, receipt, nil)
	receipt.Status = "failed"
	act(host, receipt, nil)
	receipt.Status = "running"
	act(host, receipt, nil)
	if v := get(); v.Turns[3].Status != "done" || v.Turns[3].Preview != "" || len(v.Activity) != 2 || v.Activity[1].Preview != "shared excerpt" {
		t.Fatalf("late receipt exposed text or overwrote a final result: %+v", v)
	}
	send.Number = 5
	take.ClaimID = "claim-5"
	begin.Number, begin.ClaimID, begin.Epoch = 5, take.ClaimID, epoch
	act(bob, send, nil)
	act(host, take, nil)
	act(host, begin, nil)
	receipt.Status, receipt.Number, receipt.ClaimID, receipt.Epoch, receipt.Body = "done", 5, take.ClaimID, epoch, "public excerpt"
	act(host, receipt, nil)
	progress.Epoch = epoch
	progress.Activity[0] = SessionActivity{Number: 5, Phase: "done", Preview: "public excerpt"}
	act(host, progress, nil)
	if v := get(); len(v.Turns) != 5 || v.Turns[4].Preview != "public excerpt" || v.Activity[len(v.Activity)-1].Preview != "public excerpt" {
		t.Fatalf("last progress dropped after receipt: %+v", v)
	}
}

func TestTaskSessionPreviewBoundaries(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	host := ada
	host.DeviceID = "runner"
	id := mustPost(t, s, host, pid, RoomMessageInput{Body: "@agent review"}).TaskRun.ID
	if _, err := s.UpdateTaskRun(host, pid, id, TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true}); err != nil {
		t.Fatal(err)
	}
	v, err := s.TaskSession(host, pid, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []int64{0, v.Epoch - 1, v.Epoch} {
		_, err = s.ActOnTaskSession(host, pid, id, SessionAction{Op: "progress", Epoch: epoch, Activity: []SessionActivity{
			{Phase: "writing", Preview: "explicit"},
			{Phase: "thinking", Preview: "private", Tool: "secret data"},
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	v, err = s.TaskSession(host, pid, id)
	if err != nil || len(v.Activity) != 6 || v.Activity[0].Preview != "" || v.Activity[2].Preview != "" || v.Activity[4].Preview != "explicit" || v.Activity[5].Preview != "" || v.Activity[5].Tool != "tool" {
		t.Fatalf("unexpected preview %+v %v", v.Activity, err)
	}
	for _, share := range []bool{false, true} {
		grant, err := s.ActOnTaskSession(host, pid, id, SessionAction{Op: "grant", Epoch: v.Epoch, UID: bob.UID, SharePreview: share})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.ActOnTaskSession(host, pid, id, SessionAction{Op: "progress", Epoch: grant.Epoch, Activity: []SessionActivity{{Phase: "writing", Preview: "unrelated local text"}}})
		if err != nil {
			t.Fatal(err)
		}
		v, err = s.TaskSession(bob, pid, id)
		if err != nil || len(v.Activity) == 0 || v.Activity[len(v.Activity)-1].Preview != "" {
			t.Fatalf("unnumbered preview leaked during a grant (share=%v): %+v %v", share, v.Activity, err)
		}
	}
}

func TestTaskSessionUpgradeClearsUnsupportedLease(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	host := ada
	host.DeviceID = "original"
	id := mustPost(t, s, host, pid, RoomMessageInput{Body: "@agent review"}).TaskRun.ID
	if _, err := s.UpdateTaskRun(host, pid, id, TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true}); err != nil {
		t.Fatal(err)
	}
	// A pre-receipt server persisted Pending without an associated turn.
	if _, err := s.db.Exec("UPDATE project_task_sessions SET data=? WHERE project_id=? AND run_id=?", fmt.Sprintf(`{"Epoch":5,"Controller":%q,"Creator":%q,"Runner":%q,"Device":%q,"Until":%d,"LastCommand":1,"Pending":{"action":"send","number":1,"body":"legacy"}}`, bob.UID, host.UID, host.UID, host.DeviceID, s.now().Add(time.Hour).Unix()), pid, id); err != nil {
		t.Fatal(err)
	}
	d, err := s.TaskSession(host, pid, id)
	if err != nil || !d.Executor || d.Pending || d.Controller != "" || d.Epoch != 6 || d.LastCommand != 1 {
		t.Fatalf("unexpected upgrade: %+v %v", d, err)
	}
	if _, err := s.ActOnTaskSession(host, pid, id, SessionAction{Op: "grant", UID: bob.UID, Epoch: d.Epoch}); err != nil {
		t.Fatal(err)
	}
}

// The lease end and the turn times are server times. Every reply carries the
// server clock they were measured with, so a client never compares them with
// its own.
func TestTaskSessionReportsServerClock(t *testing.T) {
	s, pid, clock := newSharedForTest(t)
	host := ada
	host.DeviceID = "runner"
	id := mustPost(t, s, ada, pid, RoomMessageInput{Body: "@agent work"}).TaskRun.ID
	if _, err := s.UpdateTaskRun(host, pid, id, TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true}); err != nil {
		t.Fatal(err)
	}
	view, err := s.TaskSession(host, pid, id)
	if err != nil || view.ServerNow != clock.now().Unix() || view.Until != 0 {
		t.Fatalf("idle session: now=%d until=%d, %v", view.ServerNow, view.Until, err)
	}
	until := clock.now().Add(30 * time.Minute).Unix()
	grant, err := s.ActOnTaskSession(host, pid, id, SessionAction{Op: "grant", UID: bob.UID, Epoch: view.Epoch})
	if err != nil || !grant.Granted || grant.ServerNow != clock.now().Unix() || grant.Until != until {
		t.Fatalf("grant: %+v %v", grant, err)
	}
	clock.advance(10 * time.Minute)
	view, err = s.TaskSession(bob, pid, id)
	if err != nil || view.ServerNow != clock.now().Unix() || view.Until != until || view.Until-view.ServerNow != 20*60 {
		t.Fatalf("controlled session: now=%d until=%d, %v", view.ServerNow, view.Until, err)
	}
	// A poll that finds nothing to do still reports the time that is left.
	take, err := s.ActOnTaskSession(host, pid, id, SessionAction{Op: "take", Epoch: grant.Epoch, Idle: true, ClaimID: "claim"})
	if err != nil || take.Command != nil || take.ServerNow != clock.now().Unix() || take.Until != until {
		t.Fatalf("take: %+v %v", take, err)
	}
	back, err := s.ActOnTaskSession(host, pid, id, SessionAction{Op: "reclaim", Epoch: grant.Epoch})
	if err != nil || back.Granted || back.Until != 0 || back.ServerNow != clock.now().Unix() {
		t.Fatalf("reclaim: %+v %v", back, err)
	}
}
