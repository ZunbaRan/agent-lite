package shell

import (
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
	"agentlite/internal/project"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/ui"
)

func TestTaskSessionDesktopRoundTrip(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	s := e.s
	ct.Resize(1280, 800)
	s.SetTeamDataDir(t.TempDir())
	s.team.inline = true
	defer s.Close()
	_, _ = s.SaveLocalPassportProfile("小林", "xiaolin", "#3FA796")
	local, err := s.projectStore().Create(t.Context(), project.CreateInput{Title: "采购项目", Scope: project.ScopePersonal})
	if err != nil {
		t.Fatal(err)
	}
	share, err := s.ShareProjectOnLAN(t.Context(), local.ID, "editor")
	if err != nil {
		t.Fatal(err)
	}
	pid := share.ProjectID
	posted, err := s.PostProjectRoomMessage(t.Context(), pid, "@agent 审查付款条款", nil)
	if err != nil || posted.TaskRun == nil {
		t.Fatal(err)
	}
	run := posted.TaskRun
	if _, err := s.TransitionProjectTaskRun(t.Context(), pid, run.ID, project.TaskRunRunning, "working"); err != nil {
		t.Fatal(err)
	}
	// The executor's project sub-thread exists locally, with private content.
	sid := "local-private-sub"
	s.sess.records = append(s.sess.records, SessionRecord{ID: sid, Kind: "workbench", Project: pid, Title: "review", RelationKind: RelProjectThread})
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	s.sess.cache[sid] = &cachedChatState{msgs: []*message{{role: roleUser, text: "private notes", done: true}, {role: roleAgent, text: "draft only", done: true}}}
	cfg, err := s.UpdateClaudeProjectConfig(pid, func(c *ClaudeProjectConfig) {
		c.Threads[sid] = ClaudeThreadState{SessionID: sid, RoomTaskRunID: run.ID, Status: ProjThreadIdle, Title: "review"}
	})
	if err != nil || s.taskSessionExecutor(cfg, run.ID) != sid {
		t.Fatalf("link: %v", err)
	}
	if got := s.reviewedTaskDraft(pid, sid, "Output /Users/alice/Desktop/report.docx"); strings.Contains(got, "alice") || !strings.Contains(got, "report.docx") {
		t.Fatalf("path redaction: %q", got)
	}
	s.sessionByID(sid).MountedProjects = []string{pid, "private-other"}
	if got := s.reviewedTaskDraft(pid, sid, "not for sharing"); got != "" {
		t.Fatal("mixed project draft")
	}
	s.sessionByID(sid).MountedProjects = []string{pid}
	s.console.activeProjectID = pid
	s.console.projectDetailTab = "room"
	s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	click := func(label string) {
		t.Helper()
		if err := ct.Click(label); err != nil {
			t.Fatalf("%s: %v %s", label, err, strings.Join(ct.Texts(), " | "))
		}
		settle(ct)
	}
	click("进入协作会话")
	v := lanCollab(s).sessionPanel
	if v == nil || v.data.Run.ID != run.ID || !v.data.Role.CanEdit() {
		t.Fatalf("panel: %+v", v)
	}
	if ct.HasText("private notes") || ct.HasText("draft only") {
		t.Fatal("private content visible")
	}
	if !v.data.Executor {
		t.Fatal("missing execution device")
	}
	click("项目成员 · 权限")
	click("仅保留发起人和执行者")
	if !v.data.Restricted {
		t.Fatal("failed to restrict session")
	}
	click("指定成员 · 权限")
	click("共享本轮回复预览")
	click("停止共享预览")
	click("将 AI 回复放入草稿")
	if v.draft.Peek() != "draft only" {
		t.Fatalf("review draft %q", v.draft.Peek())
	}
	if room, err := s.teamProjects().TaskSession(t.Context(), pid, run.ID); err != nil || len(room.Messages) != 0 {
		t.Fatalf("auto publish: %+v %v", room, err)
	}
	v.draft.Set("@agent 检查付款期限")
	click("发送到协作会话")
	if v.draft.Peek() != "" || len(v.data.Messages) != 1 {
		t.Fatalf("send: %+v", v)
	}
	s.strSig("cp:sub:in:"+sid, nil).Set("prior draft")
	click("带入执行线程草稿 →")
	if got := cpUI(s).subDrafts[sid]; !strings.Contains(got, "检查付款期限") || !strings.HasPrefix(got, "prior draft") {
		t.Fatal(got)
	}
	if s.isSessionRunningLocked(sid) || len(s.sessionMsgsLocked(sid)) != 2 {
		t.Fatal("suggestion ran without confirmation")
	}
	click("返回协作会话")
	if !ct.HasText("@agent 检查付款期限") {
		t.Fatalf("missing shared message: %v", ct.Texts())
	}
	click("私下问我的 AI")
	aside := s.activeSession()
	if aside == nil || aside.Kind != "side" || aside.Project != "" || len(aside.MountedProjects) > 0 || s.chat.running {
		t.Fatalf("bad private aside: %+v", aside)
	}
	draft := s.DraftText(aside.ID)
	if !strings.Contains(draft, "检查付款期限") || strings.Contains(draft, "private notes") || strings.Contains(draft, "draft only") {
		t.Fatalf("private draft: %q", draft)
	}
	if msgs, err := s.teamProjects().TaskSession(t.Context(), pid, run.ID); err != nil || len(msgs.Messages) != 1 {
		t.Fatalf("aside modified team session: %+v %v", msgs, err)
	}
	s.console.activeProjectID = pid
	s.console.projectDetailTab = "room"
	s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	click("← 讨论")
	if lanCollab(s).sessionPanel != nil {
		t.Fatal("panel did not close")
	}
}

func TestTaskSessionNeverPreviewsPreviousTurn(t *testing.T) {
	for _, m := range []*message{{role: roleUser, text: "waiting"}, {role: roleAgent, done: false, text: "partial"}, {role: roleAgent, done: true, provisional: true, text: "draft"}} {
		msgs := []*message{{role: roleAgent, text: "older", done: true}, {role: roleUser, text: "new", done: true}, m}
		if got := taskReplyDraft(msgs); got != "" {
			t.Fatal(got)
		}
	}
}

type stoppableTaskBackend struct {
	*agent.Fake
	events chan agent.Event
}

func (b *stoppableTaskBackend) Events() <-chan agent.Event { return b.events }
func (b *stoppableTaskBackend) Prompt(string) error {
	b.events <- agent.Event{Kind: agent.StatusChg, Status: agent.Busy}
	return nil
}
func (b *stoppableTaskBackend) Abort() error {
	b.events <- agent.Event{Kind: agent.TurnDone, Aborted: true}
	return nil
}

func TestTaskSessionDesktopDelegation(t *testing.T) {
	for _, scenario := range []string{"steps", "preview", "reclaim", "stop", "quit"} {
		t.Run(scenario, func(t *testing.T) { testTaskSessionDesktopDelegation(t, scenario) })
	}
}

func testTaskSessionDesktopDelegation(t *testing.T, scenario string) {
	preview := scenario == "preview" || scenario == "reclaim"
	dir := os.Getenv("AL_SNAP")
	if dir != "" {
		theme.RegisterFonts()
	}
	snapshot := func(view *ui.Tester, name string) {
		t.Helper()
		if dir == "" || scenario == "reclaim" || scenario == "stop" || (!preview && name != "steps" && name != "delegate") {
			return
		}
		f, err := os.Create(filepath.Join(dir, "task-session-"+name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err = png.Encode(f, view.Image()); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	host, ct := setupWorkbenchTestEnv(t)
	s := host.s
	ct.Resize(1280, 1000)
	s.SetTeamDataDir(t.TempDir())
	s.team.inline = true
	defer s.Close()
	_, _ = s.SaveLocalPassportProfile("小林", "xiaolin", "#3FA796")
	loc, err := s.projectStore().Create(ctx, project.CreateInput{Title: "星港采购项目", Scope: project.ScopePersonal})
	if err != nil {
		t.Fatal(err)
	}
	share, err := s.ShareProjectOnLAN(ctx, loc.ID, "editor")
	if err != nil {
		t.Fatal(err)
	}
	pid := share.ProjectID
	peer, pc := setupWorkbenchTestEnv(t)
	mate := peer.s
	pc.Resize(1280, 1000)
	mate.SetTeamDataDir(t.TempDir())
	mate.team.inline = true
	defer mate.Close()
	_, _ = mate.SaveLocalPassportProfile("小周", "xiaozhou", "#E07A5F")
	dev, _ := mate.teamCore()
	_, parsed, err := dev.JoinInviteURL(ctx, share.InviteLink, "", "")
	if err != nil {
		t.Fatal(err)
	}
	mate.syncTeamPeerLinksAndProjects()
	if _, err := mate.joinProjectOnSpecificOrAnyHost(ctx, parsed.ServerID, parsed.ProjectID); err != nil {
		t.Fatal(err)
	}
	post, err := s.PostProjectRoomMessage(ctx, pid, "@agent 复核采购合同的付款条款", nil)
	if err != nil || post.TaskRun == nil {
		t.Fatal(err)
	}
	run := post.TaskRun.ID
	if _, err := s.TransitionProjectTaskRun(ctx, pid, run, project.TaskRunRunning, "正在审查付款条款"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionProjectTaskRun(ctx, pid, run, project.TaskRunLanded, "初审已完成"); err != nil {
		t.Fatal(err)
	}
	sid := "bound-subthread"
	s.sess.records = append(s.sess.records, SessionRecord{ID: sid, Kind: "workbench", Project: pid, Title: "审查", RelationKind: RelProjectThread})
	if _, err := s.UpdateClaudeProjectConfig(pid, func(c *ClaudeProjectConfig) {
		c.Threads[sid] = ClaudeThreadState{SessionID: sid, RoomTaskRunID: run, Status: ProjThreadIdle, Title: "审查"}
	}); err != nil {
		t.Fatal(err)
	}
	fake := agent.NewFake()
	replyAllowed := make(chan struct{})
	fake.Reply = func(string) []agent.Event {
		select {
		case <-replyAllowed:
		case <-ctx.Done():
			return nil
		}
		return []agent.Event{
			{Kind: agent.ThinkDelta, Text: "PRIVATE_REASONING"},
			{Kind: agent.ToolStart, Tool: "read", Args: "PRIVATE_TOOL_ARGS"},
			{Kind: agent.ToolEnd, Tool: "read", Result: "PRIVATE_TOOL_RESULT"},
			{Kind: agent.TextDelta, Text: "完成复核，付款期限为验收后 15 日。详见 /Users/alice/Desktop/result.docx"},
		}
	}
	s.backendFactory = func(id, _, _ string) (agent.Backend, error) {
		if id != sid {
			t.Errorf("wrong runtime %s", id)
		}
		if scenario == "stop" {
			return &stoppableTaskBackend{fake, make(chan agent.Event, 8)}, nil
		}
		return fake, nil
	}
	defer s.closeAllSessionRuntimes()
	for _, sh := range []*Shell{s, mate} {
		sh.console.activeProjectID = pid
		sh.console.projectDetailTab = "room"
		sh.consoleSwitchView(cViewProjectDetail)
		sh.openTaskSession(pid, run)
	}
	settle(ct)
	actions := []string{"项目成员 · 权限", "仅保留发起人和执行者", "允许参与", "设为负责人", "转交控制…"}
	if preview {
		actions = append(actions, "同时分享回复预览")
	}
	for _, label := range append(actions, "确认转交 30 分钟") {
		if label == "转交控制…" && scenario == "preview" {
			before := lanCollab(s).sessionPanel
			before.draft.Set("未发出的个人草稿")
			if err := ct.Click("写交接说明"); err != nil {
				t.Fatal(err)
			}
			settle(ct)
			n := before.note
			if n == nil {
				t.Fatal("missing handoff composer")
			}
			n.fields[0].Set("已核对采购合同 v1，第 6 条约定验收后 30 日内付款。")
			n.fields[1].Set("请核实能否改成 15 日，并标出起算条件。")
			n.fields[2].Set("先交小林复核，暂不发给供应商。")
			settle(ct)
			snapshot(ct, "compose")
			if err := ct.Click("发送交接说明"); err != nil {
				t.Fatal(err)
			}
			settle(ct)
			if before.note != nil || before.draft.Peek() != "未发出的个人草稿" || len(before.data.Messages) != 1 || len(before.data.Turns) != 0 || len(fake.PromptsCopy()) != 0 {
				t.Fatalf("handoff changed the task or draft: %+v", before.data)
			}
			before.draft.Set("")
		}
		if label == "确认转交 30 分钟" {
			if preview {
				snapshot(ct, "opt-in")
			} else {
				snapshot(ct, "delegate")
			}
		}
		if err := ct.Click(label); err != nil {
			t.Fatalf("host %s: %v %v", label, err, ct.Texts())
		}
		settle(ct)
	}
	if !ct.HasText("收回控制") {
		t.Fatalf("no delegation: %v", ct.Texts())
	}
	if _, err := s.SendProjectThreadMessage(ctx, mcpserver.ProjectThreadSendRequest{ProjectID: pid, SessionID: sid, Prompt: "race"}); err == nil {
		t.Fatal("concurrent local prompt")
	}
	settle(pc)
	v := lanCollab(mate).sessionPanel
	if v.data.Assignee != v.data.Me || v.data.SharePreview != preview {
		t.Fatalf("assignment or preview state: %+v", v.data)
	}
	if scenario == "quit" {
		s.releaseTaskGrants()
		d, err := mate.teamProjects().TaskSession(ctx, pid, run)
		if err != nil || d.Controller != "" || d.Assignee != d.Me || s.taskControlError(sid) != nil {
			t.Fatalf("shutdown left a grant or changed assignment: %+v, %v", d, err)
		}
		return
	}
	if scenario == "preview" {
		if !pc.HasText("请核实能否改成 15 日，并标出起算条件。") || pc.HasText("未发出的个人草稿") {
			t.Fatal(pc.Texts())
		}
		if err := pc.Click("把下一步放入草稿"); err != nil {
			t.Fatal(err)
		}
		settle(pc)
		if v.draft.Peek() != "请核实能否改成 15 日，并标出起算条件。" || len(fake.PromptsCopy()) != 0 {
			t.Fatal("adopting handoff must only edit the draft")
		}
		snapshot(pc, "handoff")
	}
	v.draft.Set("核对第 6 条的付款期限，按验收后 15 日给出修改建议。")
	if err := pc.Click("指挥 AI"); err != nil {
		t.Fatalf("peer: %v %v", err, pc.Texts())
	}
	settle(pc)
	deadline := time.Now().Add(12 * time.Second)
	var data project.TaskSession
	sawLive := false
	for time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
		settle(ct)
		settle(pc) // the peer must refresh from a project event, without clicking Refresh
		data = v.data
		if len(data.Activity) == 0 {
			continue
		}
		last := data.Activity[len(data.Activity)-1]
		if !sawLive && last.Phase == "running" {
			if !s.IsSessionCrossOwnerForeign(sid) || !data.Restricted {
				t.Fatal("missing remote turn privacy gate or session restriction")
			}
			sawLive = true
			snapshot(pc, "running")
			switch scenario {
			case "reclaim":
				if err := ct.Click("收回控制"); err != nil {
					t.Fatal(err)
				}
				settle(ct)
				if !s.IsSessionCrossOwnerForeign(sid) || s.taskControlError(sid) == nil || ct.HasText("共享本轮回复预览") {
					t.Fatal("reclaim must keep the in-flight privacy gate and prevent reopening preview")
				}
			case "stop":
				if err := pc.Click("停止 AI"); err != nil {
					t.Fatalf("%v %v", err, pc.Texts())
				}
				settle(pc)
			}
			close(replyAllowed)
		}
		if scenario == "stop" && len(data.Turns) == 2 && data.Turns[0].Status == "stopped" && data.Turns[1].Status == "done" {
			if data.Turns[1].Target != data.Turns[0].Number || s.IsSessionCrossOwnerForeign(sid) {
				t.Fatal(data.Turns)
			}
			return
		}
		if scenario == "reclaim" && len(data.Turns) == 1 && data.Turns[0].Status == "done" {
			raw, _ := json.Marshal(data)
			if data.Controller != "" || data.SharePreview || data.Turns[0].Preview != "" || strings.Contains(string(raw), "完成复核") || s.IsSessionCrossOwnerForeign(sid) || s.taskControlError(sid) != nil {
				t.Fatalf("unexpected content or control after reclaim: %s", raw)
			}
			return
		}
		if last.Phase == "done" && len(data.Turns) == 1 && data.Turns[0].Status == "done" {
			break
		}
	}
	if scenario == "reclaim" || scenario == "stop" {
		t.Fatalf("missing %s completion: %+v", scenario, data.Turns)
	}
	if !sawLive {
		t.Fatalf("no live progress reached observer: %+v", data.Activity)
	}
	if len(data.Turns) != 1 || data.Turns[0].Status != "done" || (data.Turns[0].Preview != "") != preview {
		t.Fatalf("unexpected receipt: %+v", data.Turns)
	}
	if preview {
		snapshot(pc, "control")
	} else {
		snapshot(pc, "steps")
	}
	raw, _ := json.Marshal(data)
	if got := fake.PromptsCopy(); len(got) != 1 || !strings.Contains(got[0], "核对第 6 条的付款期限") || len(host.fake.PromptsCopy()) != 0 {
		t.Fatalf("dispatch: %v %s", got, raw)
	}
	if strings.Contains(string(raw), "PRIVATE_") || strings.Contains(string(raw), "alice") || strings.Contains(string(raw), "完成复核") != preview || !strings.Contains(string(raw), "read") {
		t.Fatalf("preview: %s", raw)
	}
	if preview {
		a, err := s.teamProjects().PublishArtifact(ctx, pid, project.ArtifactInput{Title: "付款条款", Kind: "markdown", Content: []byte("验收后 30 日内付款。\n")})
		if err != nil {
			t.Fatal(err)
		}
		rev, err := s.teamProjects().UpdateArtifact(ctx, pid, a.ID, project.ArtifactInput{ExpectedRevisionID: a.HeadRevisionID, Content: []byte("验收后 15 日内付款。\n")})
		if err != nil {
			t.Fatal(err)
		}
		settle(pc)
		for _, label := range []string{"关联交付物", "选择版本", "关联 v2", "对比上一版"} {
			if err := pc.Click(label); err != nil {
				t.Fatalf("%s: %v %s", label, err, strings.Join(pc.Texts(), " | "))
			}
			settle(pc)
		}
		pins := v.data.Turns[0].Versions
		diff := v.versions.result.text
		if len(pins) != 1 || pins[0].RevisionID != rev.HeadRevisionID || !strings.Contains(diff, "30 日") || !strings.Contains(diff, "15 日") {
			t.Fatalf("revision panel: %+v / %q (%v)", pins, diff, pc.Texts())
		}
		if dir != "" {
			pc.Resize(1280, 1180)
			settle(pc)
		}
		snapshot(pc, "diff")
		for _, label := range []string{"交付物", "留言", "执行记录", "全部动态", "并排打开项目助手", "展开协作会话"} {
			if err := pc.Click(label); err != nil {
				t.Fatal(label, err, pc.Texts())
			}
			settle(pc)
			hasNote := pc.HasText("请核实能否改成 15 日，并标出起算条件。")
			hasFile := pc.HasText("对比上一版")
			if hasNote != (label != "交付物" && label != "执行记录") || hasFile != (label != "留言") {
				t.Fatalf("wrong view %s: %v", label, pc.Texts())
			}
		}
		if v.withAssistant || v.feed != "" {
			t.Fatal("workspace did not return")
		}
		if dir != "" {
			pc.Resize(920, 760)
			settle(pc)
			snapshot(pc, "compact")
		}
		pc.Resize(760, 810)
		settle(pc)
		snapshot(pc, "narrow")
		if !pc.HasText("2 人可见") || !pc.HasText("AI 控制人 · 小周") || pc.HasText("执行动态") {
			t.Fatal(pc.Texts())
		}
		for _, label := range []string{"分工、权限与步骤", "收起分工与步骤"} {
			if err := pc.Click(label); err != nil {
				t.Fatal(err)
			}
			settle(pc)
			if pc.HasText("执行动态") != (label == "分工、权限与步骤") {
				t.Fatal(label, pc.Texts())
			}
		}
	}
	if s.IsSessionCrossOwnerForeign(sid) {
		t.Fatal("foreign turn still active")
	}
	if err := ct.Click("收回控制"); err != nil {
		t.Fatalf("reclaim: %v %v", err, ct.Texts())
	}
	settle(ct)
	if _, err := mate.teamProjects().ActOnTaskSession(ctx, pid, run, project.SessionAction{Op: "stop", Number: 2, Epoch: data.Epoch}); err == nil {
		t.Fatal("revoked controller could still stop")
	}
}
