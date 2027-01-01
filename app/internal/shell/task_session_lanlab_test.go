//go:build lanlab

package shell

import (
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pi"
	"agentlite/internal/project"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/ui"
)

// Three separate processes, fresh stores and passports. Only the pinned invite
// crosses the setup channel. All task coordination goes through Agent Lite.
type sessionLab struct {
	t                   *testing.T
	s                   *Shell
	view                *ui.Tester
	dir, pid, run, role string
}

func (l *sessionLab) check(err error) {
	l.t.Helper()
	if err != nil {
		l.t.Fatal(err)
	}
}

func (l *sessionLab) wait(label string, ok func() bool) {
	l.t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		settle(l.view)
		if ok() {
			l.t.Log("PASS", label)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	l.shot("timeout")
	l.t.Fatal("timed out:", label)
}

func (l *sessionLab) click(label string) {
	l.t.Helper()
	if err := l.view.Click(label); err != nil {
		l.shot("before-click-error")
		l.t.Fatalf("click %q: %v", label, err)
	}
	settle(l.view)
}

func (l *sessionLab) shot(name string) {
	l.t.Helper()
	f, err := os.Create(filepath.Join(l.dir, l.role+"-"+name+".png"))
	l.check(err)
	err = png.Encode(f, l.view.Image())
	closeErr := f.Close()
	l.check(err)
	l.check(closeErr)
}

func (l *sessionLab) room(label string) {
	l.t.Helper()
	_, err := l.s.PostProjectRoomMessage(l.t.Context(), l.pid, label, nil)
	l.check(err)
}

func (l *sessionLab) saw(label string) bool {
	messages, _, err := l.s.ListProjectRoomState(l.t.Context(), l.pid)
	l.check(err)
	for _, m := range messages {
		if m.Body == label {
			return true
		}
	}
	return false
}

func (l *sessionLab) read() project.TaskSession {
	l.t.Helper()
	d, err := l.s.teamProjects().TaskSession(l.t.Context(), l.pid, l.run)
	l.check(err)
	return d
}

func (l *sessionLab) open() *taskSessionPanel {
	l.s.console.activeProjectID = l.pid
	l.s.console.projectDetailTab = "room"
	l.s.consoleSwitchView(cViewProjectDetail)
	l.s.openTaskSession(l.pid, l.run)
	settle(l.view)
	v := lanCollab(l.s).sessionPanel
	if v == nil || v.data.Run.ID != l.run {
		l.t.Fatal("missing task panel")
	}
	return v
}

func (l *sessionLab) denied() {
	ctx := l.t.Context()
	if _, err := l.s.teamProjects().TaskSession(ctx, l.pid, l.run); !errors.Is(err, project.ErrForbidden) {
		l.t.Fatalf("observer read: %v", err)
	}
	_, runs, err := l.s.ListProjectRoomState(ctx, l.pid)
	l.check(err)
	if len(runs) != 1 || runs[0].Assignee != "" || runs[0].AssigneeHandle != "" || runs[0].AssignedToMe {
		l.t.Fatal("restricted assignment visible in project room")
	}
}

func TestThreeMachineSession(t *testing.T) {
	role, dir := os.Getenv("AL_LAB_ROLE"), os.Getenv("AL_LAB_DIR")
	if role == "" || dir == "" {
		t.Skip("requires three isolated lab processes")
	}
	names := map[string]string{"observer": "小陈", "runner": "小林", "controller": "小周"}
	if names[role] == "" {
		t.Fatal("invalid role")
	}
	theme.RegisterFonts()
	e, view := setupWorkbenchTestEnv(t)
	view.Resize(1280, 1050)
	s := e.s
	s.SetTeamDataDir(t.TempDir())
	s.team.inline = true
	defer s.Close()
	defer s.closeAllSessionRuntimes()
	_, err := s.SaveLocalPassportProfile(names[role], "lab"+role, "#3860c1")
	l := &sessionLab{t: t, s: s, view: view, dir: dir, role: role}
	l.check(err)
	ctx := t.Context()
	if role == "observer" {
		loc, err := s.projectStore().Create(ctx, project.CreateInput{Title: "星港采购 · 三机联调", Scope: project.ScopePersonal})
		l.check(err)
		share, err := s.ShareProjectOnLAN(ctx, loc.ID, "editor")
		l.check(err)
		l.pid = share.ProjectID
		path := filepath.Join(dir, "invite")
		l.check(os.WriteFile(path+".part", []byte(share.InviteLink), 0600))
		l.check(os.Rename(path+".part", path))
		t.Log("isolated LAN project hosted", l.pid)
	} else {
		invite, err := os.ReadFile(filepath.Join(dir, "invite"))
		l.check(err)
		dev, _ := s.teamCore()
		_, parsed, err := dev.JoinInviteURL(ctx, strings.TrimSpace(string(invite)), "", "")
		if err != nil {
			t.Fatalf("joining isolated host failed (%T)", err)
		}
		s.syncTeamPeerLinksAndProjects()
		_, err = s.joinProjectOnSpecificOrAnyHost(ctx, parsed.ServerID, parsed.ProjectID)
		l.check(err)
		l.pid = parsed.ProjectID
		t.Log("joined", l.pid, role)
	}
	if role == "runner" {
		l.runner()
		return
	}
	l.wait("public project task", func() bool {
		_, runs, err := s.ListProjectRoomState(ctx, l.pid)
		l.check(err)
		if len(runs) == 0 {
			return false
		}
		if len(runs) != 1 {
			t.Fatal("expected fresh project")
		}
		l.run = runs[0].ID
		return true
	})
	if role == "observer" {
		l.observer()
		return
	}
	l.controller()
}

func (l *sessionLab) observer() {
	t, s := l.t, l.s
	l.denied()
	l.room("observer-ready")
	l.wait("observer checks active delegation", func() bool { return l.saw("delegated") })
	l.denied()
	l.room("restricted-ok")
	l.wait("observer invited read-only", func() bool { return l.saw("check-viewer") })
	d := l.read()
	if d.Role != project.RoleViewer || len(d.Turns) < 2 || d.Turns[0].Preview != "" || d.Turns[1].Preview == "" {
		t.Fatal("wrong read-only scope")
	}
	if _, err := s.teamProjects().PostTaskSessionMessage(t.Context(), l.pid, l.run, "must be rejected"); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("viewer wrote: %v", err)
	}
	if _, err := s.teamProjects().ActOnTaskSession(t.Context(), l.pid, l.run, project.SessionAction{Op: "send", Body: "denied", Number: d.LastCommand + 1, Epoch: d.Epoch}); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("viewer command: %v", err)
	}
	v := l.open()
	if l.view.HasExactText("指挥 AI") || !l.view.HasText("你有只读权限") {
		t.Fatal("wrong viewer controls")
	}
	l.shot("read-only")
	l.room("viewer-ok")
	l.wait("live access revoked", func() bool { return v.data.Run.ID == "" && v.problem != "" })
	if !l.view.HasText("你没有这条协作会话的查看权限") || l.view.HasText("交接说明") || l.view.HasText("对比上一版") {
		t.Fatal("revoked panel still contains private data")
	}
	l.denied()
	l.shot("removed")
	l.room("removed-ok")
	l.wait("controller ready to exercise lease expiry", func() bool { return l.saw("check-expiry") })
	lanCollab(s).lanHost.Server().AdvanceLabClock(31 * time.Minute)
	l.room("past-deadline")
	l.wait("clients finished", func() bool { return l.saw("runner-finished") })
}

func (l *sessionLab) runner() {
	t, s, ctx := l.t, l.s, l.t.Context()
	var peer, observer string
	l.wait("three project members", func() bool {
		ms, err := s.teamProjects().RefreshMembers(ctx, l.pid)
		l.check(err)
		for _, m := range ms {
			switch m.Handle {
			case "labcontroller":
				peer = m.UID
			case "labobserver":
				observer = m.UID
			}
		}
		return len(ms) == 3 && peer != "" && observer != ""
	})
	bin, agentDir := os.Getenv("AL_LAB_PI"), os.Getenv("AL_LAB_AGENT_DIR")
	if bin == "" || agentDir == "" {
		t.Fatal("runner needs a tool-free local Pi configuration")
	}
	cwd := t.TempDir()
	s.backendFactory = func(id, dir, _ string) (agent.Backend, error) {
		if dir == "" {
			dir = filepath.Join(cwd, "sessions")
		}
		b := pi.New(pi.Config{
			Bin: bin, Env: map[string]string{"AL_LAB_PI_BIN": os.Getenv("AL_LAB_PI_BIN")},
			AgentDir: agentDir, Cwd: cwd, SessionDir: dir,
			Provider: os.Getenv("AL_LAB_PROVIDER"), Model: os.Getenv("AL_LAB_MODEL"),
			Thinking: "off", Logf: func(string, ...any) {},
		})
		return b, b.Start()
	}
	post, err := s.postProjectRoomMessage(ctx, l.pid, "@agent 复核采购合同第 6 条。原文为验收后 30 日内付款。请用一句话复述付款期限。", nil, roomTaskOptions{restricted: true, local: true, members: []string{peer}})
	l.check(err)
	if post.TaskRun == nil {
		t.Fatal("missing task")
	}
	l.run = post.TaskRun.ID
	l.wait("third member cannot read task session", func() bool { return l.saw("observer-ready") })
	l.check(s.startRoomTaskRun(ctx, l.pid, *post.TaskRun, ProjTargetLocal))
	sid := s.linkedThreadForTaskRun(l.run)
	if sid == "" {
		t.Fatal("missing execution thread")
	}
	l.wait("original model turn", func() bool {
		d := l.read()
		if d.Run.Status == project.TaskRunFailed {
			t.Fatal("initial model turn failed")
		}
		return d.Run.Status == project.TaskRunLanded
	})
	if !strings.Contains(taskReplyDraft(s.sessionMsgsLocked(sid)), "30") {
		t.Fatal("unexpected initial model answer")
	}
	v := l.open()
	l.click("写交接说明")
	n := v.note
	if n == nil {
		t.Fatal("missing draft")
	}
	n.fields[0].Set("已核对采购合同 v1，验收后 30 日内付款。")
	n.fields[1].Set("请给出改为验收后 15 日内付款的建议条款，只写一句话。")
	n.fields[2].Set("只做内部复核，请勿外发。")
	settle(l.view)
	l.click("发送交接说明")
	l.click("指定成员 · 权限")
	l.click("设为负责人")
	if v.data.Assignee != peer {
		t.Fatal("wrong assignee")
	}
	l.click("转交控制…")
	l.click("确认转交 30 分钟")
	if v.data.Controller != peer || v.data.SharePreview {
		t.Fatal("incorrect initial grant")
	}
	l.shot("delegation")
	l.room("delegated")
	l.wait("steps-only receipt and return", func() bool {
		return len(v.data.Turns) == 1 && v.data.Turns[0].Status == "done" && v.data.Controller == ""
	})
	if v.data.Turns[0].Preview != "" || v.data.Assignee != peer {
		t.Fatal("privacy or assignment changed on return")
	}
	l.click("转交控制…")
	l.click("同时分享回复预览")
	l.click("确认转交 30 分钟")
	l.wait("preview receipt", func() bool { return len(v.data.Turns) >= 2 && v.data.Turns[1].Status == "done" })
	// Publish only the reviewed synthetic clause, never arbitrary model text.
	revised := strings.TrimSpace(v.data.Turns[1].Preview)
	if strings.Join(strings.Fields(revised), "") != "验收后15日内付款。" {
		t.Fatal("the model did not retain the new term from the previous turn")
	}
	t.Log("PASS model retained the revised term across delegation changes")
	a, err := s.teamProjects().PublishArtifact(ctx, l.pid, project.ArtifactInput{Title: "付款条款", Kind: "markdown", Content: []byte("验收后 30 日内付款。\n")})
	l.check(err)
	_, err = s.teamProjects().UpdateArtifact(ctx, l.pid, a.ID, project.ArtifactInput{ExpectedRevisionID: a.HeadRevisionID, Content: []byte(revised + "\n")})
	l.check(err)
	l.room("versions-ready")
	l.wait("linked revision v2", func() bool {
		return len(v.data.Turns) >= 2 && len(v.data.Turns[1].Versions) == 1 && v.data.Turns[1].Versions[0].Number == 2
	})
	l.wait("remote stop acknowledged", func() bool {
		return len(v.data.Turns) == 4 && v.data.Turns[2].Status == "stopped" && v.data.Turns[3].Status == "done"
	})
	l.click("收回控制")
	l.wait("controller disconnected and rejoined", func() bool { return l.saw("reconnected") })
	for _, r := range []project.Role{project.RoleViewer, ""} {
		s.changeTaskSession(v, sid, project.SessionAction{Op: "member", UID: observer, Role: r})
		settle(l.view)
		if v.data.Rights[observer] != r {
			t.Fatal("failed to update observer")
		}
		if r != "" {
			l.room("check-viewer")
			l.wait("read-only can view but cannot send", func() bool { return l.saw("viewer-ok") })
		}
	}
	l.wait("revocation reached observer", func() bool { return l.saw("removed-ok") })
	l.click("转交控制…")
	l.click("确认转交 30 分钟")
	if v.data.Controller != peer {
		t.Fatal("expected new grant")
	}
	l.wait("server expired the lease on both clients", func() bool {
		return v.data.Controller == "" && v.data.Assignee == peer && l.saw("expired-ok")
	})
	l.shot("closed")
	l.room("runner-finished")
}

func (l *sessionLab) controller() {
	t, s, ctx := l.t, l.s, l.t.Context()
	l.wait("restricted while delegated", func() bool { return l.saw("restricted-ok") })
	v := l.open()
	if v.data.Assignee != v.data.Me || v.data.Me == "" || v.data.Controller != v.data.Me || v.data.SharePreview {
		t.Fatal("missing delegation")
	}
	l.click("把下一步放入草稿")
	if !strings.Contains(v.draft.Peek(), "15") || len(v.data.Turns) != 0 {
		t.Fatal("draft executed or missing")
	}
	l.shot("handoff")
	l.click("指挥 AI")
	for i := 0; i < 2; i++ {
		if i == 1 {
			l.wait("reply preview explicitly enabled", func() bool { return v.data.Controller == v.data.Me && v.data.SharePreview })
			v.draft.Set("沿用你上一轮建议的新付款期限，不用原来的天数。只按“验收后 X 日内付款。”输出一句话，X 用阿拉伯数字替换。")
			l.click("指挥 AI")
		}
		live := false
		l.wait("live steps and terminal receipt", func() bool {
			if len(v.data.Turns) <= i {
				return false
			}
			a := v.data.Turns[i]
			if a.Status == "failed" {
				t.Fatal("runner failed")
			}
			if a.Status == "running" && !live {
				live = true
				if i == 0 {
					l.shot("running")
				} else {
					l.shot("preview-running")
				}
			}
			return a.Status == "done"
		})
		if !live {
			t.Fatal("execution never seen live")
		}
		d := v.data
		if i == 0 {
			if d.Turns[0].Preview != "" {
				t.Fatal("preview exposed")
			}
			for _, a := range d.Activity {
				if a.Preview != "" {
					t.Fatal("preview in activity")
				}
			}
			l.shot("steps")
			l.click("交还控制")
		} else if !strings.Contains(d.Turns[1].Preview, "15") {
			t.Fatal("missing preview")
		}
	}
	l.wait("published revisions", func() bool { return l.saw("versions-ready") })
	for _, label := range []string{"关联交付物", "选择版本", "关联 v2", "对比上一版"} {
		l.click(label)
	}
	if !strings.Contains(strings.ReplaceAll(v.versions.result.text, " ", ""), "15日") || !strings.Contains(v.versions.result.text, "30 日") {
		t.Fatal("missing changed lines")
	}
	l.shot("diff")
	l.view.Resize(760, 840)
	settle(l.view)
	l.shot("narrow")
	l.view.Resize(1280, 1050)
	settle(l.view)
	v.draft.Set("请分 30 个小段列出企业采购合同付款期限的常见表述，只作内部交流。")
	l.click("指挥 AI")
	l.wait("stop available", func() bool {
		return len(v.data.Turns) == 3 && v.data.Turns[2].Status == "running" && l.view.HasExactText("停止 AI")
	})
	old := v.data.Epoch
	l.click("停止 AI")
	l.wait("control revoked", func() bool { return len(v.data.Turns) == 4 && v.data.Controller == "" })
	if _, err := s.teamProjects().ActOnTaskSession(ctx, l.pid, l.run, project.SessionAction{Op: "send", Epoch: old, Number: 5, Body: "denied"}); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("stale grant: %v", err)
	}
	dev, _ := s.teamCore()
	team := s.teamProjects()
	host, ok := team.HostConnFor(l.pid)
	if !ok {
		t.Fatal("no host to reconnect")
	}
	dev.StopPeerLinks()
	team.DisconnectPeer(host.ServerID, false)
	if _, err := team.TaskSession(ctx, l.pid, l.run); err == nil {
		t.Fatal("unexpected offline access")
	}
	s.syncTeamPeerLinksAndProjects()
	l.wait("reconnected without replay", func() bool {
		d := l.read()
		return d.Controller == "" && d.Assignee == d.Me && len(d.Turns) == 4 && len(d.Turns[1].Versions) == 1 && d.Turns[0].Preview == "" && d.Turns[2].Status == "stopped"
	})
	l.room("reconnected")
	l.wait("new post-reconnect grant", func() bool { return v.data.Controller != "" && v.data.Controller == v.data.Me })
	active := v.data.Epoch
	l.room("check-expiry")
	l.wait("isolated server clock passed grant deadline", func() bool { return l.saw("past-deadline") })
	if _, err := team.ActOnTaskSession(ctx, l.pid, l.run, project.SessionAction{Op: "send", Epoch: active, Number: 5, Body: "must not run"}); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("expired grant accepted: %v", err)
	}
	l.wait("expired controller lost control but retained assignment", func() bool {
		return v.data.Controller == "" && v.data.Assignee == v.data.Me && len(v.data.Turns) == 4 && !l.view.HasExactText("指挥 AI")
	})
	l.shot("expired")
	l.room("expired-ok")
}
