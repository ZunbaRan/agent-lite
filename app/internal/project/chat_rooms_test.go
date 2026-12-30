package project

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseRoomMentions(t *testing.T) {
	type m = RoomMention
	cases := []struct {
		body string
		want []RoomMention
	}{
		{"", nil},
		{"no mention here, a@b.com is an address", nil},
		{"@agent draft the plan", []m{{MentionAgent, "agent", "@agent"}}},
		{"Hey @Agent, and @AGENT again.", []m{{MentionAgent, "agent", "@Agent"}}},
		{"@mia can you look? cc @Leo-2.", []m{{MentionMember, "mia", "@mia"}, {MentionMember, "leo-2", "@Leo-2"}}},
		{"see @thing:wi-2 and @thing:plan.md.", []m{{MentionThing, "wi-2", "@thing:wi-2"}, {MentionThing, "plan.md", "@thing:plan.md"}}},
		{"@thing: names nothing, @thing alone is a handle", []m{{MentionMember, "thing", "@thing"}}},
		{"(@mia) [@agent] “@leo”", []m{{MentionMember, "mia", "@mia"}, {MentionAgent, "agent", "@agent"}, {MentionMember, "leo", "@leo"}}},
		{"中文里@mia也算，@agent。", []m{{MentionMember, "mia", "@mia"}, {MentionAgent, "agent", "@agent"}}},
		{"@@ @ @- @.", nil},
		{"@mia @mia @MIA", []m{{MentionMember, "mia", "@mia"}}},
		{"@agentx is a member, not the agent", []m{{MentionMember, "agentx", "@agentx"}}},
	}
	for _, tc := range cases {
		got := ParseRoomMentions(tc.body)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseRoomMentions(%q)\n got %+v\nwant %+v", tc.body, got, tc.want)
		}
		if again := ParseRoomMentions(tc.body); !reflect.DeepEqual(again, got) {
			t.Errorf("ParseRoomMentions(%q) is not deterministic", tc.body)
		}
	}
	if got := ParseRoomMentions(strings.Repeat("@a1 @b2 @c3 @d4 @e5 @f6 @g7 @h8 ", 8) + "@u1 @u2 @u3 @u4 @u5 @u6 @u7 @u8 @u9 @v1 @v2 @v3 @v4 @v5 @v6 @v7 @v8 @v9 @w1 @w2 @w3 @w4 @w5 @w6 @w7 @w8 @w9"); len(got) != roomMentionsMax {
		t.Errorf("a message has at most %d mentions, got %d", roomMentionsMax, len(got))
	}
}

func TestTaskRunStateMachine(t *testing.T) {
	all := []string{TaskRunQueued, TaskRunRunning, TaskRunReady, TaskRunLanding, TaskRunLanded, TaskRunNeedsRebase, TaskRunNeedsDecision, TaskRunFailed}
	for _, to := range all {
		if to != TaskRunLanded && taskRunCanMove(TaskRunLanded, to) {
			t.Errorf("a landed run became %s", to)
		}
		if !taskRunCanMove(to, to) {
			t.Errorf("%s → %s is an update of the same state", to, to)
		}
	}
	yes := [][2]string{
		{TaskRunQueued, TaskRunRunning}, {TaskRunRunning, TaskRunReady}, {TaskRunReady, TaskRunLanding}, {TaskRunLanding, TaskRunLanded},
		{TaskRunRunning, TaskRunLanded}, {TaskRunRunning, TaskRunFailed}, {TaskRunQueued, TaskRunFailed}, {TaskRunLanding, TaskRunNeedsRebase},
		{TaskRunRunning, TaskRunNeedsDecision}, {TaskRunNeedsDecision, TaskRunQueued}, {TaskRunNeedsRebase, TaskRunQueued},
		{TaskRunNeedsRebase, TaskRunRunning}, {TaskRunFailed, TaskRunQueued}, {TaskRunFailed, TaskRunRunning}, {TaskRunReady, TaskRunRunning},
	}
	for _, mv := range yes {
		if !taskRunCanMove(mv[0], mv[1]) {
			t.Errorf("%s → %s must be allowed", mv[0], mv[1])
		}
	}
	no := [][2]string{
		{TaskRunRunning, TaskRunQueued}, {TaskRunReady, TaskRunQueued}, {TaskRunLanding, TaskRunQueued},
		{TaskRunFailed, TaskRunLanded}, {TaskRunFailed, TaskRunReady}, {TaskRunQueued, "paused"}, {TaskRunLanded, TaskRunFailed},
	}
	for _, mv := range no {
		if taskRunCanMove(mv[0], mv[1]) {
			t.Errorf("%s → %s must be refused", mv[0], mv[1])
		}
	}
}

func workItem(t *testing.T, s *Shared, pid, id string) WorkItem {
	t.Helper()
	items, err := s.ListWorkItems(ada, pid)
	if err != nil {
		t.Fatalf("ListWorkItems: %v", err)
	}
	for _, w := range items {
		if w.ID == id {
			return w
		}
	}
	t.Fatalf("no work item %s on the board", id)
	return WorkItem{}
}

func mustPost(t *testing.T, s *Shared, a Actor, pid string, in RoomMessageInput) RoomPostResult {
	t.Helper()
	res, err := s.PostRoomMessage(a, pid, in)
	if err != nil {
		t.Fatalf("PostRoomMessage(%q): %v", in.Body, err)
	}
	return res
}

func mustMove(t *testing.T, s *Shared, a Actor, pid, runID, status string) TaskRun {
	t.Helper()
	run, err := s.UpdateTaskRun(a, pid, runID, TaskRunUpdate{Status: status})
	if err != nil {
		t.Fatalf("UpdateTaskRun(%s → %s): %v", runID, status, err)
	}
	return run
}

func TestRoomMessagesAndParallelTaskRuns(t *testing.T) {
	s, pid, clock := newSharedForTest(t)

	// A viewer reads the room and writes nothing.
	if _, err := s.PostRoomMessage(vic, pid, RoomMessageInput{Body: "hello"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a viewer posted: %v", err)
	}
	if _, err := s.PostRoomMessage(bob, pid, RoomMessageInput{Body: "   "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an empty message: %v", err)
	}
	if _, err := s.PostRoomMessage(bob, pid, RoomMessageInput{Body: "x", RoomID: "Bad Room!"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an invalid room id: %v", err)
	}

	hello := mustPost(t, s, bob, pid, RoomMessageInput{Body: "hello @ada, shall we start?"})
	if hello.TaskRun != nil || hello.Message.Seq != 1 || hello.Message.RoomID != DefaultRoomID ||
		hello.Message.Author != "@bob" || hello.Message.DisplayName != "Bob" || hello.Message.AuthorKind != AuthorMember {
		t.Fatalf("a plain message: %+v (run %v)", hello.Message, hello.TaskRun)
	}
	if want := []RoomMention{{MentionMember, "ada", "@ada"}}; !reflect.DeepEqual(hello.Message.Mentions, want) {
		t.Fatalf("mentions = %+v", hello.Message.Mentions)
	}

	// @agent asks for work. With touched paths the run takes a lease.
	first := mustPost(t, s, ada, pid, RoomMessageInput{Body: "@agent draft the launch plan\nwith dates", ReplyTo: hello.Message.ID, Touches: []string{"./deliverables/plan.md"}})
	run1 := first.TaskRun
	if run1 == nil || run1.Status != TaskRunQueued || first.Message.TaskRunID != run1.ID || run1.SourceMsgID != first.Message.ID ||
		run1.SourceMsgSeq != 2 || run1.RequestedBy != "@ada" || run1.Title != "draft the launch plan" || run1.Prompt != first.Message.Body {
		t.Fatalf("the run of an @agent message: %+v", run1)
	}
	if run1.WorkItemID == "" || run1.ClaimEpoch != 1 || len(run1.OverlapWarnings) != 0 || !reflect.DeepEqual(run1.Touches, []string{"deliverables/plan.md"}) {
		t.Fatalf("the run's lease: %+v", run1)
	}
	if w := workItem(t, s, pid, run1.WorkItemID); w.Status != WorkClaimed || w.ClaimedBy != "@ada" || w.ThreadID != "taskrun:"+run1.ID ||
		!w.LeaseUntil.Equal(clock.now().Add(TaskRunLease)) {
		t.Fatalf("the run's work item: %+v", w)
	}

	// A second run over the same files is not held up: it is warned.
	second := mustPost(t, s, bob, pid, RoomMessageInput{Body: "@agent tidy all deliverables", TaskTitle: "Tidy deliverables", Touches: []string{"deliverables/**"}})
	run2 := second.TaskRun
	if run2 == nil || run2.Status != TaskRunQueued || run2.WorkItemID == "" || run2.WorkItemID == run1.WorkItemID || run2.Title != "Tidy deliverables" {
		t.Fatalf("a parallel run: %+v", run2)
	}
	if len(run2.OverlapWarnings) != 1 || !strings.Contains(run2.OverlapWarnings[0], run1.WorkItemID) || !strings.Contains(run2.OverlapWarnings[0], "@ada") {
		t.Fatalf("overlap warnings of the parallel run: %v", run2.OverlapWarnings)
	}
	// A run somewhere else is not warned.
	third := mustPost(t, s, bob, pid, RoomMessageInput{Body: "@agent check the wiki", Touches: []string{"wiki/faq.md"}})
	run3 := third.TaskRun
	if run3 == nil || len(run3.OverlapWarnings) != 0 {
		t.Fatalf("a run on other files: %+v", run3)
	}

	// What an agent writes starts nothing, whatever it mentions.
	reply := mustPost(t, s, bob, pid, RoomMessageInput{Body: "@agent says: done, see plan.md", AuthorKind: "agent", ReplyTo: first.Message.ID})
	if reply.TaskRun != nil || reply.Message.AuthorKind != AuthorAgent || reply.Message.ReplyTo != first.Message.ID {
		t.Fatalf("an agent's message: %+v (run %v)", reply.Message, reply.TaskRun)
	}
	// SpawnTaskRun asks without a mention; with nothing named it takes no lease.
	bare := mustPost(t, s, ada, pid, RoomMessageInput{Body: "please summarise yesterday", SpawnTaskRun: true})
	if bare.TaskRun == nil || bare.TaskRun.WorkItemID != "" || bare.TaskRun.ClaimEpoch != 0 || bare.TaskRun.Title != "please summarise yesterday" {
		t.Fatalf("a run without a lease: %+v", bare.TaskRun)
	}
	other := mustPost(t, s, ada, pid, RoomMessageInput{Body: "side talk", RoomID: "design"})
	if other.Message.Seq != 7 || other.Message.RoomID != "design" {
		t.Fatalf("another room shares the project's sequence: %+v", other.Message)
	}

	// Reading: the latest ones, or what came after a sequence.
	latest, err := s.RoomMessages(vic, pid, "", 0, 2)
	if err != nil || len(latest) != 2 || latest[0].Seq != 5 || latest[1].Seq != 6 {
		t.Fatalf("the latest two of the main room: %+v, %v", latest, err)
	}
	after, err := s.RoomMessages(ada, pid, DefaultRoomID, 4, 0)
	if err != nil || len(after) != 2 || after[0].Seq != 5 || after[0].Body != reply.Message.Body || !after[0].CreatedAt.Equal(reply.Message.CreatedAt) {
		t.Fatalf("after seq 4: %+v, %v", after, err)
	}
	if all, err := s.RoomMessages(ada, pid, AllRooms, 0, 0); err != nil || len(all) != 7 || all[0].Seq != 1 {
		t.Fatalf("every room: %d, %v", len(all), err)
	}
	if design, _ := s.RoomMessages(ada, pid, "design", 0, 0); len(design) != 1 {
		t.Fatalf("the design room: %+v", design)
	}
	if _, err := s.RoomMessages(Actor{UID: "u-nobody", Handle: "nobody"}, pid, "", 0, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a stranger read the room: %v", err)
	}
	runs, err := s.TaskRuns(vic, pid)
	if err != nil || len(runs) != 4 || runs[0].ID != bare.TaskRun.ID || runs[3].ID != run1.ID { // newest first
		t.Fatalf("TaskRuns: %d, %v", len(runs), err)
	}

	// ---- Run 1 lands: the lease is released as done.
	if _, err := s.UpdateTaskRun(vic, pid, run1.ID, TaskRunUpdate{Status: TaskRunRunning}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a viewer moved a run: %v", err)
	}
	if _, err := s.UpdateTaskRun(bob, pid, run1.ID, TaskRunUpdate{Status: "paused"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown status: %v", err)
	}
	if _, err := s.UpdateTaskRun(bob, pid, "run-nope", TaskRunUpdate{Status: TaskRunRunning}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown run: %v", err)
	}
	clock.advance(20 * time.Minute)
	got, err := s.UpdateTaskRun(bob, pid, run1.ID, TaskRunUpdate{Status: TaskRunRunning, RunnerNode: "bob-mac", ClaimEpoch: run1.ClaimEpoch})
	if err != nil || got.Status != TaskRunRunning || got.RunnerNode != "bob-mac" || !got.UpdatedAt.After(run1.UpdatedAt) {
		t.Fatalf("running: %+v, %v", got, err)
	}
	// The update was a sign of life: the lease started over.
	if w := workItem(t, s, pid, run1.WorkItemID); !w.LeaseUntil.Equal(clock.now().Add(TaskRunLease)) || w.ClaimEpoch != 1 {
		t.Fatalf("the lease was not renewed: %+v", w)
	}
	clock.advance(20 * time.Minute) // 40 minutes after the claim, 20 after the renewal
	mustMove(t, s, bob, pid, run1.ID, TaskRunReady)
	if got, err = s.UpdateTaskRun(bob, pid, run1.ID, TaskRunUpdate{Status: TaskRunLanding, Summary: "Plan drafted.", ProposalID: "prop-1", ArtifactID: "art-1"}); err != nil {
		t.Fatalf("landing: %v", err)
	}
	if got = mustMove(t, s, bob, pid, run1.ID, TaskRunLanded); got.Status != TaskRunLanded || got.Summary != "Plan drafted." || got.ProposalID != "prop-1" || got.ArtifactID != "art-1" {
		t.Fatalf("landed: %+v", got)
	}
	if w := workItem(t, s, pid, run1.WorkItemID); w.Status != WorkDone || w.Held(clock.now()) {
		t.Fatalf("a landed run releases its item as done: %+v", w)
	}
	if _, err := s.UpdateTaskRun(bob, pid, run1.ID, TaskRunUpdate{Status: TaskRunRunning}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a landed run moved again: %v", err)
	}
	if got, err = s.UpdateTaskRun(bob, pid, run1.ID, TaskRunUpdate{Summary: "Plan drafted and merged."}); err != nil || got.Status != TaskRunLanded || got.Summary != "Plan drafted and merged." {
		t.Fatalf("a note on a landed run: %+v, %v", got, err)
	}

	// ---- Run 2's lease ran out and somebody else took the item: it cannot land.
	if w := workItem(t, s, pid, run2.WorkItemID); w.Held(clock.now()) {
		t.Fatalf("run 2's lease should have run out by now: %+v", w)
	}
	stolen, err := s.ClaimWorkItem(ada, pid, run2.WorkItemID, "thread-ada", nil, 0)
	if err != nil || stolen.Conflict || stolen.Item.ClaimEpoch != 2 {
		t.Fatalf("taking over an expired item: %+v, %v", stolen, err)
	}
	if got = mustMove(t, s, bob, pid, run2.ID, TaskRunLanded); got.Status != TaskRunNeedsRebase {
		t.Fatalf("a run whose item was taken landed: %+v", got)
	}
	if w := workItem(t, s, pid, run2.WorkItemID); w.Status != WorkClaimed || w.ClaimedBy != "@ada" || w.ThreadID != "thread-ada" {
		t.Fatalf("the new holder lost the item: %+v", w)
	}
	if _, err := s.UpdateTaskRun(bob, pid, run2.ID, TaskRunUpdate{Status: TaskRunRunning}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("restarting a run whose item somebody else holds: %v", err)
	}

	// ---- Run 3's lease only ran out: needs_rebase, then it starts over.
	if got = mustMove(t, s, bob, pid, run3.ID, TaskRunLanded); got.Status != TaskRunNeedsRebase {
		t.Fatalf("a run with an expired lease landed: %+v", got)
	}
	// Nobody took the item meanwhile, so going back to work renews the
	// lease under the epoch the run has.
	if got = mustMove(t, s, bob, pid, run3.ID, TaskRunRunning); got.Status != TaskRunRunning || got.ClaimEpoch != 1 {
		t.Fatalf("back to work after an expired lease: %+v", got)
	}
	if w := workItem(t, s, pid, run3.WorkItemID); !w.Held(clock.now()) || w.ClaimEpoch != 1 || w.ThreadID != "taskrun:"+run3.ID {
		t.Fatalf("the item after going back to work: %+v", w)
	}
	// A runner that believes in another epoch does not land.
	if got, err = s.UpdateTaskRun(bob, pid, run3.ID, TaskRunUpdate{Status: TaskRunLanded, ClaimEpoch: 7}); err != nil || got.Status != TaskRunNeedsRebase {
		t.Fatalf("landing with a wrong epoch: %+v, %v", got, err)
	}
	if got = mustMove(t, s, bob, pid, run3.ID, TaskRunFailed); got.Status != TaskRunFailed {
		t.Fatalf("failed: %+v", got)
	}
	if w := workItem(t, s, pid, run3.WorkItemID); w.Status != WorkOpen || w.ClaimedBy != "" {
		t.Fatalf("a failed run gives its item back: %+v", w)
	}
	// A retry takes the item anew: a new holder, a new epoch.
	if got = mustMove(t, s, ada, pid, run3.ID, TaskRunQueued); got.Status != TaskRunQueued || got.ClaimEpoch != 2 {
		t.Fatalf("a retried run: %+v", got)
	}
	if w := workItem(t, s, pid, run3.WorkItemID); !w.Held(clock.now()) || w.ClaimEpoch != 2 || w.ClaimedBy != "@bob" {
		t.Fatalf("the item of a retried run: %+v", w)
	}

	// ---- A run without a lease just moves.
	if got = mustMove(t, s, ada, pid, bare.TaskRun.ID, TaskRunLanded); got.Status != TaskRunLanded {
		t.Fatalf("a run without a lease: %+v", got)
	}
	runs, _ = s.TaskRuns(ada, pid)
	status := map[string]string{}
	for _, r := range runs {
		status[r.ID] = r.Status
	}
	if status[run1.ID] != TaskRunLanded || status[run2.ID] != TaskRunNeedsRebase || status[run3.ID] != TaskRunQueued || status[bare.TaskRun.ID] != TaskRunLanded {
		t.Fatalf("final statuses: %v", status)
	}
}

func TestRoomChangeEventsAndGuests(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	var kinds []string
	s.opts.OnChange = func(ev ChangeEvent) {
		if ev.ProjectID == pid {
			kinds = append(kinds, ev.Kind)
		}
	}
	res := mustPost(t, s, ada, pid, RoomMessageInput{Body: "@agent go", Touches: []string{"a.md"}})
	if !reflect.DeepEqual(kinds, []string{ChangeKindChat, ChangeKindTaskRuns, "claims"}) {
		t.Fatalf("events of a message with a run: %v", kinds)
	}
	kinds = nil
	mustMove(t, s, ada, pid, res.TaskRun.ID, TaskRunRunning)
	if !reflect.DeepEqual(kinds, []string{ChangeKindTaskRuns, "claims"}) {
		t.Fatalf("events of a run update: %v", kinds)
	}

	// A web guest has the role of its link, in the project of its link.
	viewer, editor := WebGuestActor(pid, "  Zhou \n Wei ", RoleViewer), WebGuestActor(pid, "", RoleEditor)
	if !viewer.Guest() || viewer.Name() != "Zhou Wei" || editor.Name() != "Guest" || WebGuestActor(pid, "x", RoleOwner).guest != RoleViewer {
		t.Fatalf("guest actors: %+v %+v", viewer, editor)
	}
	if _, err := s.RoomMessages(viewer, pid, "", 0, 0); err != nil {
		t.Fatalf("a guest viewer reads the room: %v", err)
	}
	if _, err := s.PostRoomMessage(viewer, pid, RoomMessageInput{Body: "hi"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a guest viewer posted: %v", err)
	}
	post, err := s.PostRoomMessage(editor, pid, RoomMessageInput{Body: "@agent hello from the browser", AuthorKind: "agent"})
	if err != nil || post.Message.AuthorKind != AuthorGuest || post.Message.Author != "@guest" || post.TaskRun == nil || post.TaskRun.RequestedBy != "@guest" {
		t.Fatalf("a guest editor's message: %+v, %v", post, err)
	}
	if _, err := s.PostRoomMessage(WebGuestActor("t-zzzzzzzz77", "x", RoleEditor), pid, RoomMessageInput{Body: "hi"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a guest of another project posted: %v", err)
	}
	if _, err := s.ExportMigrationBundle(editor, pid); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a guest exported the project: %v", err)
	}
	if err := s.Purge(editor, pid); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a guest purged the project: %v", err)
	}
}
