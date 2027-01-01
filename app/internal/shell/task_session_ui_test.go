package shell

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/project"
)

func TestTaskSessionRoomAudienceAndAssignments(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	s := e.s
	ct.Resize(1280, 900)
	s.SetTeamDataDir(t.TempDir())
	s.team.inline = true
	defer s.Close()
	_, _ = s.SaveLocalPassportProfile("林律师", "xiaolin", "#3FA796")
	local, err := s.projectStore().Create(t.Context(), project.CreateInput{Title: "审查", Scope: project.ScopePersonal})
	if err != nil {
		t.Fatal(err)
	}
	share, err := s.ShareProjectOnLAN(t.Context(), local.ID, "editor")
	if err != nil {
		t.Fatal(err)
	}
	pid := share.ProjectID
	s.console.activeProjectID = pid
	s.console.projectDetailTab = "room"
	s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	click := func(label string) {
		t.Helper()
		if err := ct.Click(label); err != nil {
			t.Fatalf("%s: %v, %v", label, err, ct.Texts())
		}
		settle(ct)
	}
	click("@agent")
	if !strings.Contains(strings.Join(ct.Texts(), " "), "本条讨论和任务卡全项目可见") || ct.HasText("本机执行，可转交") {
		t.Fatal(ct.Texts())
	}
	click("指定成员…")
	if !ct.HasText("暂无其他项目成员") {
		t.Fatal(ct.Texts())
	}
	click("仅发起人")
	cache := lanCollab(s).roomCaches[pid]
	if !cache.options.restricted || len(cache.options.members) != 0 {
		t.Fatal(cache.options)
	}
	post, err := s.postProjectRoomMessage(t.Context(), pid, "@agent 核实交付时间", nil, cache.options)
	if err != nil || post.TaskRun == nil {
		t.Fatal(err)
	}
	s.openTaskSession(pid, post.TaskRun.ID)
	settle(ct)
	v := lanCollab(s).sessionPanel
	if !v.data.Restricted || v.data.Me == "" || v.data.Assignee != v.data.Me {
		t.Fatalf("unexpected task: %+v", v.data)
	}
	click("指定成员 · 权限")
	click("取消指派")
	if v.data.Assignee != "" {
		t.Fatal(v.data.Assignee)
	}
	click("← 讨论")
	click("我负责的")
	if !ct.HasText("暂无你负责的任务") || ct.HasText("进入协作会话") {
		t.Fatal(ct.Texts())
	}
	click("全部讨论")
	click("进入协作会话")
	click("指定成员 · 权限")
	click("设为负责人")
	click("← 讨论")
	click("我负责的")
	if !ct.HasText("进入协作会话") || !ct.HasText("负责人 · @xiaolin") {
		t.Fatal(ct.Texts())
	}

	// The original discussion is public even to late joiners. The follow-up
	// and its assignment stay hidden until the creator selects that member.
	peer, _ := setupWorkbenchTestEnv(t)
	mate := peer.s
	mate.SetTeamDataDir(t.TempDir())
	mate.team.inline = true
	defer mate.Close()
	_, _ = mate.SaveLocalPassportProfile("周律师", "dazhou", "#E07A5F")
	dev, _ := mate.teamCore()
	_, parsed, err := dev.JoinInviteURL(t.Context(), share.InviteLink, "", "")
	if err != nil {
		t.Fatal(err)
	}
	mate.syncTeamPeerLinksAndProjects()
	if _, err := mate.joinProjectOnSpecificOrAnyHost(t.Context(), parsed.ServerID, parsed.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := mate.teamProjects().TaskSession(t.Context(), pid, post.TaskRun.ID); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("unexpected read: %v", err)
	}
	msgs, runs, err := mate.ListProjectRoomState(t.Context(), pid)
	if err != nil || len(msgs) != 1 || len(runs) != 1 || runs[0].Assignee != "" || runs[0].AssigneeHandle != "" || runs[0].AssignedToMe {
		t.Fatal(msgs, runs, err)
	}
	click("全部讨论")
	click("指定成员…")
	click("@dazhou")
	if len(cache.options.members) != 1 || !cache.options.restricted {
		t.Fatal(cache.options)
	}
	next, err := s.postProjectRoomMessage(t.Context(), pid, "@agent 核实付款期限", nil, cache.options)
	if err != nil || next.TaskRun == nil {
		t.Fatal(err)
	}
	authorized, err := mate.teamProjects().TaskSession(t.Context(), pid, next.TaskRun.ID)
	if err != nil || !authorized.Restricted || !authorized.Role.CanEdit() || authorized.Me != cache.options.members[0] {
		t.Fatal(authorized, err)
	}
}

func TestTaskSessionUnconfirmedCommand(t *testing.T) {
	e, _ := setupWorkbenchTestEnv(t)
	s := e.s
	defer s.Close()
	v := &taskSessionPanel{pid: "pid", runID: "task", draft: ui.NewSignal(" 保留原文 "), data: project.TaskSession{Epoch: 7, Me: "me", Controller: "me", LastCommand: 4}}
	rt := lanCollab(s)
	key := v.attemptKey()
	attempt := &project.SessionAction{Op: "send", Epoch: 7, Number: 5, Body: v.draft.Peek()}
	rt.attempts[key] = attempt
	s.reconcileTaskCommand(v)
	if rt.attempts[key] != attempt || v.draft.Peek() != attempt.Body {
		t.Fatal("unconfirmed command lost")
	}
	v.data.Me = "other"
	if rt.attempts[v.attemptKey()] != nil {
		t.Fatal("another account could retry the command")
	}
	v.data.Me = "me"
	v.data.LastCommand = 5
	v.data.Turns = []project.SessionTurn{{Epoch: 7, Number: 5, Author: project.Member{UID: "me"}, Action: "send", Body: "保留原文", Status: "unknown"}}
	s.reconcileTaskCommand(v)
	if rt.attempts[key] != nil || v.draft.Peek() != "" {
		t.Fatal("failed to reconcile accepted request")
	}
	rt.attempts[key] = attempt
	v.draft.Set("未提交的后续指令")
	s.reconcileTaskCommand(v)
	if rt.attempts[key] != nil || v.draft.Peek() != "未提交的后续指令" {
		t.Fatal("overwrote newer draft")
	}
}

func TestTaskSessionTurnPresentation(t *testing.T) {
	e, _ := setupWorkbenchTestEnv(t)
	s := e.s
	defer s.Close()
	v := &taskSessionPanel{pid: "pid", runID: "run", draft: ui.NewSignal(""), data: project.TaskSession{
		Run: project.TaskRun{ID: "run", ProjectID: "pid"}, Epoch: 2, Me: "lin", Controller: "lin", Role: project.RoleEditor,
		Turns: []project.SessionTurn{
			{Number: 1, Epoch: 2, Action: "send", Body: "核实交付日期", Status: "unknown"},
			{Number: 2, Epoch: 2, Action: "stop", Target: 1, Status: "done"},
		},
		Messages: []project.RoomMessage{{ID: "synthetic", CommandNumber: 1, Body: "▶ 核实交付日期"}, {ID: "ordinary", Body: "普通留言"}},
	}}
	lanCollab(s).sessionPanel = v
	ct := ui.NewTester(func() { s.renderTaskSession(v, ClaudeProjectConfig{}) }, 860, 860)
	settle(ct)
	if !ct.HasText("结果待确认") || !ct.HasText("停止请求已送达") || ct.HasText("已停止") || ct.HasText("指挥 AI") || !ct.HasText("普通留言") || strings.Count(strings.Join(ct.Texts(), " | "), "核实交付日期") != 1 {
		t.Fatal(ct.Texts())
	}
	v.data.Turns[0].Status = "stopped"
	if q, r, st := taskCommandState(v.data); q || r || st {
		t.Fatal("stopped task still active")
	}
	v.data.Turns = []project.SessionTurn{{Epoch: 2, Number: 3, Action: "send", Status: "claimed"}}
	if q, r, st := taskCommandState(v.data); !q || r || st {
		t.Fatal("claimed task should still be cancelable")
	}
	v.data.Turns[0].Status = "running"
	if q, r, st := taskCommandState(v.data); q || !r || st {
		t.Fatal("started task needs a stop request")
	}
}

func TestTaskSessionReclaimedPreviewStaysOff(t *testing.T) {
	e, _ := setupWorkbenchTestEnv(t)
	s := e.s
	defer s.Close()
	v := &taskSessionPanel{pid: "p", runID: "r", data: project.TaskSession{Executor: true, Epoch: 3}}
	l := s.liveFor(v.pid, v.runID, "sid")
	l.active = &project.SessionCommand{Epoch: 2, Number: 1, Action: "send"}
	l.disarm()
	ct := ui.NewTester(func() { s.renderTaskActivity(v, "sid", func(txt string) { ui.Text(txt) }) }, 720, 480)
	settle(ct)
	if ct.HasText("共享本轮回复预览") || !ct.HasText("远程指令尚未结束") {
		t.Fatal(ct.Texts())
	}
}

func TestTaskSessionHandoffAndTimeline(t *testing.T) {
	for _, labels := range taskNoteLabels {
		n := newTaskNoteDraft("member")
		if text := n.body(labels); text != "" {
			t.Fatal("empty handoff", text)
		}
		n.fields[1].Set("@agent 只是一条留言")
		n.fields[2].Set("先交给小林")
		raw := n.body(labels)
		values := parseTaskNote(raw)
		if values[0] != "" || values[1] != n.fields[1].Peek() || values[2] != n.fields[2].Peek() {
			t.Fatal(raw, values)
		}
		for _, bad := range []string{raw + "\nmore", raw + "\n" + labels[2] + " · again", "【交接说明】\n请提醒我"} {
			if parseTaskNote(bad)[1] != "" {
				t.Fatal("partial note would hide message content")
			}
		}
	}
	d := project.TaskSession{
		Turns:    []project.SessionTurn{{Number: 4, CreatedAt: 5}, {Number: 5, CreatedAt: 12}},
		Messages: []project.RoomMessage{{CreatedAt: time.UnixMilli(6), Body: "review"}, {CreatedAt: time.UnixMilli(12), CommandNumber: 5}},
	}
	items := taskFeed(d)
	if len(items) != 3 || items[0].turn.Number != 5 || items[1].msg.Body != "review" || items[2].turn.Number != 4 {
		t.Fatal(items)
	}
}

func TestTaskSessionLocalApproval(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	s := e.s
	defer s.Close()
	sid := "remote-test-thread"
	release := s.BeginIMForeignTurn(IMForeignTurnScope{SessionID: sid, FromName: "小周"})
	defer release()
	l := s.liveFor("project", "task", sid)
	l.active = &project.SessionCommand{Epoch: 3, Number: 2}
	l.epoch = 3
	l.timer = true // inspect the batch without starting a network upload
	blocked := make(chan bool, 1)
	go func() {
		block, _ := s.CheckIMForeignToolPrivacyForSession(sid, "read", map[string]any{"path": "/example/only-on-runner"})
		blocked <- block
	}()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && len(l.pending) == 0; {
		time.Sleep(5 * time.Millisecond)
		settle(ct)
	}
	msgs := s.sessionMsgsLocked(sid)
	if len(msgs) != 1 || msgs[0].confirm == nil || s.pendingConfirm() {
		t.Fatal("expected a confirmation on the task, not on the active chat")
	}
	s.answerConfirm(msgs[0].confirm, false)
	select {
	case ok := <-blocked:
		if !ok {
			t.Fatal("rejected file read went through")
		}
	case <-time.After(time.Second):
		t.Fatal("approval did not resolve")
	}
	if len(l.pending) != 1 || l.pending[0] != (project.SessionActivity{Number: 2, Phase: "approval"}) || l.batchEpoch != 3 {
		t.Fatalf("approval exposed extra details: %+v", l.pending)
	}
	d := project.TaskSession{Me: "zhou", Controller: "zhou", Runner: "lin", Members: []project.Member{{UID: "lin", DisplayName: "小林"}}, Epoch: 3, Activity: l.pending, Turns: []project.SessionTurn{{Epoch: 3, Number: 2, Status: "running", Action: "send"}}}
	if _, txt, _, _ := s.taskNext(d); !strings.Contains(txt, "小林") {
		t.Fatal(txt)
	}
	d.Executor = true
	if _, txt, _, _ := s.taskNext(d); !strings.Contains(txt, "需要我") {
		t.Fatal(txt)
	}
	d.Activity = append(d.Activity, project.SessionActivity{Number: 2, Phase: "error"})
	if taskWaitingApproval(d, d.Turns[0]) {
		t.Fatal("stale approval after tool result")
	}
}
