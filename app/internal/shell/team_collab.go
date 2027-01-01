package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/artifact"
	"agentlite/internal/control"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// Shared snapshots, proposals and deliverables of a Team Project in the
// desktop app: the cards of the 会话 and 文件 tabs, and the thread side of
// sharing and forking. A project that is not a Team Project shows none of it.

const collabMaxAge = time.Minute

// collabData is what the server last said about one project. It is guarded by
// teamProjState.mu.
type collabData struct {
	snaps []project.SnapshotMeta
	props []project.Proposal // pending ones
	arts  []project.Artifact
	err   error

	at   time.Time
	gen  int // raised whenever the project changed on the server
	busy bool
}

// collabUI is the view state of the cards. It belongs to the UI thread.
type collabUI struct {
	acting string // the action that is running, "" when none is

	snapOpen  string
	snap      project.Snapshot
	delArmed  string // snapshot whose delete button was pressed once
	propOpen  string
	conflicts map[string]string // proposal ID -> why it could not be applied

	shareSession string // thread whose share form is open
	shareTitle   string
	shareNote    string
	shareFrom    string
	shareTo      string
	sharePreview *project.Snapshot

	artOpen    string
	artText    string
	artPublish bool // the publish picker is open
}

const (
	collabKeyTitle = "console:collab:title"
	collabKeyNote  = "console:collab:note"
	collabKeyFrom  = "console:collab:from"
	collabKeyTo    = "console:collab:to"
)

// TeamProjects returns the workspace's Team Project registry, or nil.
func (s *Shell) TeamProjects() *project.Team { return s.teamProjects() }

// collabStale makes the cards of a project load again.
func (s *Shell) collabStale(id string) {
	st := teamProj(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if d := st.collab[id]; d != nil {
		d.gen++
		d.at = time.Time{}
	}
}

// collabFor returns what is known about a Team Project's shared items and
// refreshes it in the background.
func (s *Shell) collabFor(id string) (collabData, bool) {
	if !s.isTeamProject(id) {
		return collabData{}, false
	}
	t := s.teamProjects()
	if t == nil {
		return collabData{}, false
	}
	if !t.Connected() {
		return collabData{err: project.ErrOffline}, true
	}
	st := teamProj(s)
	st.mu.Lock()
	d := st.collab[id]
	if d == nil {
		d = &collabData{}
		st.collab[id] = d
	}
	load := !d.busy && time.Since(d.at) > collabMaxAge
	if load {
		d.busy = true
	}
	gen, view := d.gen, *d
	st.mu.Unlock()
	if !load {
		return view, true
	}
	run := func() {
		ctx, cancel := teamCtx(20 * time.Second)
		defer cancel()
		store := t.All()
		snaps, serr := store.Snapshots(ctx, id)
		props, perr := store.Proposals(ctx, id, project.ProposalPending)
		arts, aerr := t.Artifacts(ctx, id)
		st.mu.Lock()
		defer st.mu.Unlock()
		d.busy, d.at = false, time.Now()
		if d.gen != gen {
			d.at = time.Time{} // it changed again while loading
		}
		d.err = nil
		for _, err := range []error{serr, perr, aerr} {
			if err != nil && d.err == nil {
				d.err = err
			}
		}
		if serr == nil {
			d.snaps = snaps
		}
		if perr == nil {
			d.props = props
		}
		if aerr == nil {
			d.arts = arts
		}
		view = *d
	}
	if s.team.inline {
		run()
		return view, true
	}
	go func() {
		run()
		s.onMain(func() {})
	}()
	// The goroutine writes view when it is done, so the caller gets a copy
	// taken before that.
	st.mu.Lock()
	defer st.mu.Unlock()
	return *d, true
}

// collabRun runs one action against the server off the UI thread. A second
// action does not start while one is running.
func (s *Shell) collabRun(name string, work func(ctx context.Context) error, done func(err error)) {
	cu := &teamProj(s).cu
	if cu.acting != "" {
		return
	}
	cu.acting = name
	run := func() error {
		ctx, cancel := teamCtx(time.Minute)
		defer cancel()
		return work(ctx)
	}
	finish := func(err error) {
		cu.acting = ""
		done(err)
		s.invalidate()
	}
	if s.team.inline {
		finish(run())
		return
	}
	s.invalidate()
	go func() {
		err := run()
		s.onMain(func() { finish(err) })
	}()
}

// proposedNotice explains a write that was kept as a proposal, or as a
// private note, because of the member's role.
func (s *Shell) proposedNotice(err error) (string, bool) {
	var pe *project.ProposedError
	if !errors.As(err, &pe) {
		return "", false
	}
	switch {
	case pe.PrivatePath != "":
		return s.tr("你是查看者：内容已存入你的私有项目笔记", "You are a viewer: saved to your private project notes"), true
	case pe.Proposal.Op == project.OpSetRules:
		return s.tr("已提交提议，等待所有者审阅", "Submitted as a proposal for an owner to review"), true
	}
	return s.tr("已提交提议，等待编辑者审阅", "Submitted as a proposal for an editor to review"), true
}

// ---------- Threads: share and fork ----------

// teamProjectOf returns the first Team Project a thread belongs to.
func (s *Shell) teamProjectOf(rec *SessionRecord) string {
	if rec == nil {
		return ""
	}
	for _, id := range control.SessionProjects(sessionSummaryFromRecord(*rec)) {
		if s.isTeamProject(id) {
			return id
		}
	}
	return ""
}

// threadSource prepares a thread for sharing. Call it on the UI thread; the
// returned function reads the transcript and may run anywhere.
func (s *Shell) threadSource(sessionID string) (func() control.ThreadSource, bool) {
	rec := s.sessionByID(sessionID)
	if rec == nil {
		return nil, false
	}
	src := control.ThreadSource{
		Kind: rec.Kind, PrefixRev: rec.PrefixRev,
		Projects: control.SessionProjects(sessionSummaryFromRecord(*rec)),
	}
	file := strings.TrimSpace(rec.SessionFile)
	var live agent.SessionController
	if rec.ID != mainSessionID && s.sessionHasBackend(rec.ID) {
		live, _ = s.backendForSession(rec.ID).(agent.SessionController)
	}
	var msgs []*message
	if rec.ID == s.activeSessID() {
		msgs = s.chat.msgs
	} else if cached := s.sess.cache[rec.ID]; cached != nil {
		msgs = cached.msgs
	}
	shown := shownMessages(msgs)
	return func() control.ThreadSource {
		if file != "" {
			src.Messages = pigo.ReadSessionFileMessages(file)
		}
		if len(src.Messages) == 0 && live != nil {
			src.Messages = live.SessionMessages()
		}
		if len(src.Messages) == 0 {
			src.Messages = shown
		}
		return src
	}, true
}

// shownMessages converts the bubbles of a thread, for a backend that keeps
// no transcript of its own.
func shownMessages(msgs []*message) []agent.SessionMessage {
	var out []agent.SessionMessage
	var steps []agent.SessionStep
	for _, m := range msgs {
		if m == nil {
			continue
		}
		switch m.role {
		case roleStep:
			for _, st := range m.steps {
				if st.kind != "think" && st.tool != "" {
					steps = append(steps, agent.SessionStep{Kind: "tool", Tool: st.tool, Args: st.args, IsError: st.isErr})
				}
			}
		case roleUser, roleAgent:
			sm := agent.SessionMessage{Role: "user", Text: m.text}
			if m.role == roleAgent {
				sm.Role, sm.Model, sm.Steps, steps = "assistant", m.model, steps, nil
			}
			if !m.createdAt.IsZero() {
				sm.Timestamp = m.createdAt.UnixMilli()
			}
			out = append(out, sm)
		}
	}
	return out
}

// openShareForm opens the share form of a thread in its project's 会话 tab.
func (s *Shell) openShareForm(rec SessionRecord, projectID string) {
	cu := &teamProj(s).cu
	cu.shareSession, cu.sharePreview = rec.ID, nil
	s.setStr(collabKeyTitle, &cu.shareTitle, rec.Title)
	s.setStr(collabKeyNote, &cu.shareNote, "")
	s.setStr(collabKeyFrom, &cu.shareFrom, "")
	s.setStr(collabKeyTo, &cu.shareTo, "")
	s.console.activeProjectID = projectID
	s.console.projectDetailTab = "tasks"
	s.consoleSwitchView(cViewProjectDetail)
}

// shareRequest reads the share form.
func (s *Shell) shareRequest(projectID string) (control.ShareSnapshotRequest, error) {
	cu := &teamProj(s).cu
	req := control.ShareSnapshotRequest{
		ProjectID: projectID, SessionID: cu.shareSession,
		Title: strings.TrimSpace(s.strSig(collabKeyTitle, &cu.shareTitle).Peek()),
		Note:  strings.TrimSpace(s.strSig(collabKeyNote, &cu.shareNote).Peek()),
	}
	num := func(key string, ptr *string) (int, error) {
		v := strings.TrimSpace(s.strSig(key, ptr).Peek())
		if v == "" {
			return 0, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return 0, errors.New(s.tr("消息范围请填写从 1 开始的序号", "The range takes message numbers from 1"))
		}
		return n, nil
	}
	var err error
	if req.From, err = num(collabKeyFrom, &cu.shareFrom); err != nil {
		return req, err
	}
	req.To, err = num(collabKeyTo, &cu.shareTo)
	return req, err
}

// shareThread builds the snapshot of the open form. With send false it is
// only shown to its author.
func (s *Shell) shareThread(projectID string, send bool) {
	cu := &teamProj(s).cu
	req, err := s.shareRequest(projectID)
	if err != nil {
		s.viewsSetNotice(err.Error())
		return
	}
	read, ok := s.threadSource(req.SessionID)
	if !ok {
		return
	}
	dev, _ := s.teamCore()
	var built project.Snapshot
	s.collabRun("share", func(ctx context.Context) error {
		var err error
		if send {
			_, err = dev.ShareThread(ctx, req, read())
		} else {
			built, _, err = dev.BuildThreadSnapshot(ctx, req, read())
		}
		return err
	}, func(err error) {
		switch {
		case err != nil:
			s.viewsSetNotice(s.tr("分享失败：", "Could not share: ") + s.teamErrText(err))
		case send:
			cu.shareSession, cu.sharePreview = "", nil
			s.collabStale(projectID)
			s.viewsSetNotice(s.tr("已分享快照；你的私有会话仍然只在本机", "Snapshot shared; the thread itself stays on this Mac"))
		default:
			cu.sharePreview = &built
		}
	})
}

// forkFromSnapshot opens a new Local Only thread anchored to the snapshot's
// project. The snapshot goes in front of the first message; the frozen prefix
// is the one every thread of the project gets.
func (s *Shell) forkFromSnapshot(snap project.Snapshot, title string) (SessionRecord, error) {
	if s.mem == nil {
		return SessionRecord{}, errors.New("no memory workspace")
	}
	if title = strings.TrimSpace(title); title == "" {
		title = control.SnapshotForkTitle(snap)
	}
	s.startSideChat(title, snap.ProjectID)
	rec := s.activeSession()
	if rec == nil {
		return SessionRecord{}, errors.New("the thread was not created")
	}
	if err := control.SaveSnapshotSeed(s.mem, rec.ID, snap); err != nil {
		s.deleteSideChat(rec.ID)
		return SessionRecord{}, err
	}
	rec.ForkedFrom = control.SnapshotForkRef(snap.ID)
	rec.ForkedFromTitle = "@" + strings.TrimPrefix(snap.Author.Handle, "@")
	s.saveSessions()
	s.teamProjectMounted(snap.ProjectID)
	return *rec, nil
}

// takeSnapshotSeed returns the seed of a forked thread once, for the first
// message that is really sent.
func (s *Shell) takeSnapshotSeed(sessID string) string {
	rec := s.sessionByID(sessID)
	if rec == nil || s.mem == nil {
		return ""
	}
	seed := control.TakeSnapshotSeed(s.mem, rec.ID, rec.ForkedFrom)
	if seed == "" {
		return ""
	}
	return seed + "\n"
}

// returnSnapshotSeed puts the seed back after the message that carried it
// could not be sent.
func (s *Shell) returnSnapshotSeed(sessID, wire string) {
	if s.mem != nil && strings.Contains(wire, "[snapshot_seed id=") {
		control.ReturnSnapshotSeed(s.mem, sessID)
	}
}

// snapshotLineageChip shows where a forked thread came from.
func (s *Shell) snapshotLineageChip(key string, rec *SessionRecord) {
	if rec == nil || !control.IsSnapshotFork(rec.ForkedFrom) {
		return
	}
	who := rec.ForkedFromTitle
	if who == "" {
		who = s.tr("团队成员", "a teammate")
	}
	accent := s.consoleAccent()
	label := fmt.Sprintf(s.tr("Fork 自 %s 的快照", "Forked from %s's snapshot"), who)
	ui.Box().Key(key).Style(
		style.Padding(2, 8), style.Radius(999), style.Background(accent.Container), style.NoShrink(true),
	).Children(func() {
		ui.Text(label).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer), style.SingleLine(true))
	})
}

// shareSnapshotAction is the "分享快照到项目" button of a thread header. It
// shows on threads that belong to a Team Project.
func (s *Shell) shareSnapshotAction(key string, rec *SessionRecord) {
	if rec == nil || rec.MsgCount == 0 {
		return
	}
	pid := s.teamProjectOf(rec)
	if pid == "" {
		return
	}
	cp := *rec
	label := s.tr("分享快照到项目", "Share Snapshot to Project")
	ui.Row().Key(key).Style(
		style.Height(26), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).
		Tooltip(s.tr("把这段私有会话的只读副本分享给项目成员", "Share a read-only copy of this private thread with the project")).
		Children(func() {
			ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
		}).OnClick(func() { s.openShareForm(cp, pid) })
}

// ---------- 会话 tab ----------

func (s *Shell) collabHeading(title string, trailing string) {
	ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
		ui.Text(title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Spacer()
		if trailing != "" {
			ui.Text(trailing).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
		}
	})
}

func (s *Shell) collabHint(text string) {
	ui.Text(text).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink3))
}

func collabMonoBox(key, text string) {
	ui.Box().Key(key).Style(style.Padding(12, 14), style.Radius(12), style.Background(theme.SurfaceLow), style.Width(style.Fill)).Children(func() {
		ui.Text(text).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.6), style.TextColor(theme.Ink2))
	})
}

func snapshotAuthor(m project.Member) string { return "@" + strings.TrimPrefix(m.Handle, "@") }

// collabWriteMode lets a viewer choose what becomes of their writes.
func (s *Shell) collabWriteMode(p memory.ProjectMeta) {
	t := s.teamProjects()
	inf, ok := s.teamProjectInfo(p.ID)
	if !ok || t == nil || inf.MyRole.CanEdit() {
		return
	}
	private := t.WriteMode(p.ID) == project.WriteModePrivate
	next, label := project.WriteModePrivate, s.tr("改为仅存私有笔记", "Keep mine private instead")
	hint := s.tr("你是查看者：你和你的 Agent 写入项目的内容会成为提议，由编辑者审阅。", "You are a viewer: what you and your agent write becomes a proposal for an editor to review.")
	if private {
		next, label = project.WriteModePropose, s.tr("改为提交提议", "Submit proposals instead")
		hint = s.tr("你是查看者：你和你的 Agent 写入项目的内容只存入你的私有笔记。", "You are a viewer: what you and your agent write stays in your private notes.")
	}
	ui.Row().Key("pd-write-mode").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(hint).Style(style.Grow(1), style.MinWidth(0), style.FontSize(12), style.TextColor(theme.Ink3))
		s.consoleQuietBtn("pd-write-mode-btn", label, func() {
			if err := t.SetWriteMode(p.ID, next); err != nil {
				s.viewsSetNotice(s.teamErrText(err))
				return
			}
			s.invalidate()
		})
	})
}

// collabShareForm is the inline form below a thread row.
func (s *Shell) collabShareForm(p memory.ProjectMeta) {
	cu := &teamProj(s).cu
	ui.Column().Key("pd-share-form").Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(8), style.Width(style.Fill),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		s.collabHint(s.tr("分享的是只读副本：内部上下文、工具输出、本机路径和密钥不会带上，会话本身也不会被访问。", "This shares a read-only copy. Internal context, tool output, local paths and secrets are left out, and nobody gets access to the thread."))
		s.bindInput(collabKeyTitle, &cu.shareTitle, nil).Placeholder(s.tr("快照标题", "Snapshot title")).
			Key("pd-share-title").Style(style.Width(style.Fill), s.consoleInputStyle())
		s.bindInput(collabKeyNote, &cu.shareNote, nil).Placeholder(s.tr("一句话说明为什么分享（可选）", "Why you are sharing it (optional)")).
			Key("pd-share-note").Style(style.Width(style.Fill), s.consoleInputStyle())
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.bindInput(collabKeyFrom, &cu.shareFrom, nil).Placeholder(s.tr("从第几条", "From message")).
				Key("pd-share-from").Style(style.Width(130), s.consoleInputStyle())
			s.bindInput(collabKeyTo, &cu.shareTo, nil).Placeholder(s.tr("到第几条", "To message")).
				Key("pd-share-to").Style(style.Width(130), s.consoleInputStyle())
			ui.Text(s.tr("留空为整段会话", "Empty means the whole thread")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		})
		if cu.sharePreview != nil {
			s.collabSnapshotBody("pd-share-preview", *cu.sharePreview)
		}
		ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
			s.consoleQuietBtn("pd-share-cancel", s.tr("取消", "Cancel"), func() {
				cu.shareSession, cu.sharePreview = "", nil
				s.invalidate()
			})
			s.consoleTintedBtn("pd-share-see", s.tr("预览内容", "Preview"), func() { s.shareThread(p.ID, false) })
			label := s.tr("确认分享", "Share")
			if cu.acting == "share" {
				label = s.tr("处理中…", "Working…")
			}
			s.consolePrimaryBtn("pd-share-ok", label, func() { s.shareThread(p.ID, true) })
		})
	})
}

// collabSnapshotBody shows a snapshot's messages, read-only.
func (s *Shell) collabSnapshotBody(key string, snap project.Snapshot) {
	const maxMessages, maxRunes = 40, 1200
	author := snapshotAuthor(snap.Author)
	if author == "@" {
		author = s.tr("你", "You")
	}
	ui.Column().Key(key).Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(10), style.Width(style.Fill), style.Background(theme.SurfaceLow),
	).Children(func() {
		for i, m := range snap.Messages {
			if i == maxMessages {
				s.collabHint(fmt.Sprintf(s.tr("还有 %d 条消息未显示", "%d more messages not shown"), len(snap.Messages)-i))
				break
			}
			who := "Agent"
			if m.Role == "user" {
				who = author
			}
			ui.Column().Key(fmt.Sprintf("%s-%d", key, i)).Style(style.Gap(3), style.Width(style.Fill)).Children(func() {
				ui.Text(fmt.Sprintf("%d · %s", i+1, who)).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
				if m.Text != "" {
					ui.Text(truncateRunes(m.Text, maxRunes, "…")).Style(style.FontSize(12.5), style.LineHeight(1.6), style.TextColor(theme.Ink))
				}
				for _, tl := range m.Tools {
					ui.Text("· "+tl).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
				}
			})
		}
		for _, a := range snap.Artifacts {
			ui.Text(s.tr("交付物：", "Deliverable: ")+a.Title).Key(key+"-art-"+a.ID).Style(style.FontSize(12), style.TextColor(theme.Ink2))
		}
	})
}

// collabSnapshotsCard is 团队共享快照.
func (s *Shell) collabSnapshotsCard(p memory.ProjectMeta, d collabData) {
	t := s.teamProjects()
	cu := &teamProj(s).cu
	inf, _ := s.teamProjectInfo(p.ID)
	s.consoleCard("pd-collab-snaps", func() {
		s.collabHeading(fmt.Sprintf(s.tr("团队共享快照（%d）", "Shared Snapshots (%d)"), len(d.snaps)), s.teamServerName())
		if d.err != nil {
			s.collabHint(s.tr("暂时无法刷新：", "Could not refresh: ") + s.teamErrText(d.err))
		}
		if len(d.snaps) == 0 {
			if d.err == nil {
				s.collabHint(s.tr("还没有共享快照。在上方会话旁点「分享快照」，成员即可阅读并从那里继续。", "Nothing shared yet. Use Share Snapshot on a thread above; members can read it and continue from it."))
			}
			return
		}
		for _, sm := range d.snaps {
			sm := sm
			ui.Column().Key("pd-snap-"+sm.ID).Style(
				style.Padding(10, 12), style.Radius(10), style.Gap(8), style.Width(style.Fill), style.Background(theme.Paper2),
			).Children(func() {
				ui.Text(sm.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(fmt.Sprintf(s.tr("%s · %s · %d 条消息", "%s · %s · %d messages"), snapshotAuthor(sm.Author), sm.CreatedAt.Local().Format("01-02 15:04"), sm.MessageCount)).
					Style(style.FontSize(11), style.TextColor(theme.Ink3))
				if sm.Note != "" {
					ui.Text(sm.Note).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2))
				}
				open := cu.snapOpen == sm.ID
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					label := s.tr("预览", "Preview")
					if open {
						label = s.tr("收起", "Close")
					}
					s.consoleQuietBtn("pd-snap-see-"+sm.ID, label, func() { s.collabToggleSnapshot(p.ID, sm.ID) })
					s.consoleTintedBtn("pd-snap-fork-"+sm.ID, s.tr("继续 / Fork 到我的私有对话", "Continue / Fork to My Private Chat"), func() { s.collabFork(p.ID, sm.ID) })
					if inf.MyRole.CanManage() || (t != nil && sm.Author.UID != "" && sm.Author.UID == t.Me().UID) {
						del := s.tr("删除", "Delete")
						if cu.delArmed == sm.ID {
							del = s.tr("确认删除？", "Really delete?")
						}
						s.consoleQuietBtn("pd-snap-del-"+sm.ID, del, func() { s.collabDeleteSnapshot(p.ID, sm.ID) })
					}
				})
				if open {
					if cu.snap.ID == sm.ID {
						s.collabSnapshotBody("pd-snap-body-"+sm.ID, cu.snap)
					} else {
						s.collabHint(s.tr("正在读取…", "Loading…"))
					}
				}
			})
		}
	})
}

func (s *Shell) collabToggleSnapshot(pid, id string) {
	cu := &teamProj(s).cu
	if cu.snapOpen == id {
		cu.snapOpen = ""
		s.invalidate()
		return
	}
	t := s.teamProjects()
	if t == nil || cu.acting != "" {
		return
	}
	cu.snapOpen = id
	if cu.snap.ID == id {
		s.invalidate()
		return
	}
	var snap project.Snapshot
	s.collabRun("snap", func(ctx context.Context) (err error) {
		snap, err = t.All().Snapshot(ctx, pid, id)
		return err
	}, func(err error) {
		if err != nil {
			cu.snapOpen = ""
			s.viewsSetNotice(s.teamErrText(err))
			return
		}
		cu.snap = snap
	})
}

func (s *Shell) collabFork(pid, id string) {
	t := s.teamProjects()
	if t == nil {
		return
	}
	var snap project.Snapshot
	s.collabRun("fork", func(ctx context.Context) (err error) {
		snap, err = t.All().Snapshot(ctx, pid, id)
		return err
	}, func(err error) {
		if err == nil {
			_, err = s.forkFromSnapshot(snap, "")
		}
		if err != nil {
			s.viewsSetNotice(s.tr("Fork 失败：", "Fork failed: ") + s.teamErrText(err))
			return
		}
		s.consoleSwitchView(cViewChat)
	})
}

func (s *Shell) collabDeleteSnapshot(pid, id string) {
	cu := &teamProj(s).cu
	if cu.delArmed != id {
		cu.delArmed = id
		s.invalidate()
		return
	}
	t := s.teamProjects()
	if t == nil {
		return
	}
	s.collabRun("snap-del", func(ctx context.Context) error {
		return t.All().DeleteSnapshot(ctx, pid, id)
	}, func(err error) {
		cu.delArmed = ""
		if err != nil {
			s.viewsSetNotice(s.tr("删除失败：", "Could not delete: ") + s.teamErrText(err))
			return
		}
		if cu.snapOpen == id {
			cu.snapOpen = ""
		}
		s.collabStale(pid)
		s.viewsSetNotice(s.tr("已删除快照；已有的 Fork 不受影响", "Snapshot deleted; existing forks keep their copy"))
	})
}

func (s *Shell) proposalLabel(pr project.Proposal) string {
	switch pr.Op {
	case project.OpAppendNote:
		return s.tr("追加项目笔记", "Append a note")
	case project.OpUpdateOverview:
		return s.tr("更新项目概览", "Update the overview")
	case project.OpSetRules:
		return s.tr("修改项目规则", "Change the rules")
	case project.OpAddSource:
		return s.tr("添加源文件 ", "Add source ") + pr.Path
	case project.OpWikiWrite:
		return s.tr("更新 Wiki ", "Update wiki page ") + pr.Path
	}
	return s.tr("更新 ", "Update ") + pr.Path
}

// collabProposalsCard is 待审提议. It is shown while proposals are pending.
func (s *Shell) collabProposalsCard(p memory.ProjectMeta, d collabData) {
	if len(d.props) == 0 {
		return
	}
	t := s.teamProjects()
	cu := &teamProj(s).cu
	inf, _ := s.teamProjectInfo(p.ID)
	s.consoleCard("pd-collab-props", func() {
		s.collabHeading(fmt.Sprintf(s.tr("待审提议（%d）", "Pending Proposals (%d)"), len(d.props)), "")
		for _, pr := range d.props {
			pr := pr
			ui.Column().Key("pd-prop-"+pr.ID).Style(
				style.Padding(10, 12), style.Radius(10), style.Gap(8), style.Width(style.Fill), style.Background(theme.Paper2),
			).Children(func() {
				ui.Text(s.proposalLabel(pr)).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(snapshotAuthor(pr.Author)+" · "+pr.CreatedAt.Local().Format("01-02 15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				if pr.Note != "" {
					ui.Text(pr.Note).Style(style.FontSize(12), style.TextColor(theme.Ink2))
				}
				if why := cu.conflicts[pr.ID]; why != "" {
					ui.Text(why).Key("pd-prop-why-"+pr.ID).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.WaitFg))
				}
				open := cu.propOpen == pr.ID
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					label := s.tr("预览", "Preview")
					if open {
						label = s.tr("收起", "Close")
					}
					s.consoleQuietBtn("pd-prop-see-"+pr.ID, label, func() {
						cu.propOpen = pr.ID
						if open {
							cu.propOpen = ""
						}
						s.invalidate()
					})
					if pr.CanDecide(inf.MyRole) {
						if cu.conflicts[pr.ID] != "" {
							s.consoleTintedBtn("pd-prop-force-"+pr.ID, s.tr("仍然合入并覆盖", "Merge Anyway"), func() { s.collabDecide(p.ID, pr.ID, project.DecisionApplyForced) })
						} else {
							s.consolePrimaryBtn("pd-prop-ok-"+pr.ID, s.tr("合入", "Merge"), func() { s.collabDecide(p.ID, pr.ID, project.DecisionApply) })
						}
						s.consoleQuietBtn("pd-prop-no-"+pr.ID, s.tr("驳回", "Reject"), func() { s.collabDecide(p.ID, pr.ID, project.DecisionReject) })
					}
					if t != nil && pr.Author.UID != "" && pr.Author.UID == t.Me().UID {
						s.consoleQuietBtn("pd-prop-undo-"+pr.ID, s.tr("撤回", "Withdraw"), func() { s.collabDecide(p.ID, pr.ID, project.DecisionWithdraw) })
					}
				})
				if open {
					body := truncateRunes(pr.Content, 6000, "\n…")
					if pr.Encoding != "" {
						body = s.tr("（二进制文件，无法预览）", "(binary file, no preview)")
					}
					collabMonoBox("pd-prop-body-"+pr.ID, body)
				}
			})
		}
	})
}

func (s *Shell) collabDecide(pid, id, decision string) {
	t := s.teamProjects()
	if t == nil {
		return
	}
	cu := &teamProj(s).cu
	var decidedProp project.Proposal
	s.collabRun("decide", func(ctx context.Context) error {
		var err error
		decidedProp, err = t.All().DecideProposal(ctx, pid, id, decision)
		return err
	}, func(err error) {
		if decidedProp.ID != "" {
			s.ObserveLoopProposalDecision(pid, decidedProp)
		}
		s.collabStale(pid)
		var ce *project.ConflictError
		switch {
		case errors.As(err, &ce), errors.Is(err, memory.ErrVersionConflict):
			if cu.conflicts == nil {
				cu.conflicts = map[string]string{}
			}
			cu.conflicts[id] = s.tr("提议提交后，该文件已被修改。合入会覆盖较新的内容，请先核对。", "The file changed after this was proposed. Merging replaces the newer content; check it first.")
		case err != nil:
			s.viewsSetNotice(s.teamErrText(err))
		default:
			delete(cu.conflicts, id)
			switch decision {
			case project.DecisionReject:
				s.viewsSetNotice(s.tr("已驳回提议", "Proposal rejected"))
			case project.DecisionWithdraw:
				s.viewsSetNotice(s.tr("已撤回提议", "Proposal withdrawn"))
			default:
				s.viewsSetNotice(s.tr("已合入提议", "Proposal merged"))
			}
		}
	})
}

// ---------- 文件 tab: shared deliverables ----------

func (s *Shell) collabArtifactsCard(p memory.ProjectMeta) {
	d, ok := s.collabFor(p.ID)
	if !ok {
		return
	}
	cu := &teamProj(s).cu
	inf, _ := s.teamProjectInfo(p.ID)
	s.consoleCard("pd-team-arts", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("团队交付物（%d）", "Shared Deliverables (%d)"), len(d.arts))).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			if inf.MyRole.CanEdit() && s.artifactSvc != nil {
				s.consoleTintedBtn("pd-art-pub", s.tr("发布成果到项目", "Publish an Artifact"), func() {
					cu.artPublish = !cu.artPublish
					s.invalidate()
				})
			}
		})
		if d.err != nil {
			s.collabHint(s.tr("暂时无法刷新：", "Could not refresh: ") + s.teamErrText(d.err))
		}
		if cu.artPublish && inf.MyRole.CanEdit() {
			s.collabPublishPicker(p)
		}
		if len(d.arts) == 0 {
			if d.err == nil {
				s.collabHint(s.tr("还没有团队交付物。发布后，成员可以查看，编辑者可以更新新版本。", "No shared deliverables yet. Members can read what you publish; editors can add revisions."))
			}
			return
		}
		for _, a := range d.arts {
			a := a
			open := cu.artOpen == a.ID
			ui.Column().Key("pd-art-"+a.ID).Style(
				style.Padding(10, 12), style.Radius(10), style.Gap(8), style.Width(style.Fill), style.Background(theme.Paper2),
			).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(a.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						ui.Text(fmt.Sprintf("%s · v%d · %s · %s", a.Kind, a.Revision, a.Author, a.UpdatedAt.Local().Format("01-02 15:04"))).
							Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					label := s.tr("打开", "Open")
					if open {
						label = s.tr("收起", "Close")
					}
					s.consoleQuietBtn("pd-art-open-"+a.ID, label, func() { s.collabToggleArtifact(p.ID, a.ID) })
					s.consoleQuietBtn("pd-art-save-"+a.ID, s.tr("下载", "Download"), func() { s.collabDownloadArtifact(p.ID, a) })
				})
				if open {
					body := cu.artText
					if body == "" {
						body = s.tr("正在读取…", "Loading…")
					}
					collabMonoBox("pd-art-body-"+a.ID, body)
				}
			})
		}
	})
}

func (s *Shell) collabToggleArtifact(pid, id string) {
	cu := &teamProj(s).cu
	if cu.artOpen == id {
		cu.artOpen, cu.artText = "", ""
		s.invalidate()
		return
	}
	t := s.teamProjects()
	if t == nil || cu.acting != "" {
		return
	}
	cu.artOpen, cu.artText = id, ""
	var data []byte
	s.collabRun("art", func(ctx context.Context) (err error) {
		data, err = t.ArtifactContent(ctx, pid, id, "")
		return err
	}, func(err error) {
		switch {
		case err != nil:
			cu.artOpen = ""
			s.viewsSetNotice(s.teamErrText(err))
		case !utf8.Valid(data):
			cu.artText = s.tr("（此格式无法内联预览，请下载后查看）", "(no inline preview for this format; download it)")
		case len(data) == 0:
			cu.artText = s.tr("（空文件）", "(empty)")
		default:
			cu.artText = truncateRunes(string(data), 8000, "\n…")
		}
	})
}

// collabDownloadArtifact saves a deliverable to ~/Downloads and shows it
// there. The file comes from a teammate, so it is not opened.
func (s *Shell) collabDownloadArtifact(pid string, a project.Artifact) {
	t := s.teamProjects()
	home, err := os.UserHomeDir()
	if t == nil || err != nil {
		return
	}
	path := ""
	s.collabRun("art-save", func(ctx context.Context) error {
		data, err := t.ArtifactContent(ctx, pid, a.ID, "")
		if err != nil {
			return err
		}
		path, err = saveDeliverable(filepath.Join(home, "Downloads"), a, data)
		return err
	}, func(err error) {
		if err != nil {
			s.viewsSetNotice(s.tr("下载失败：", "Download failed: ") + s.teamErrText(err))
			return
		}
		if runtime.GOOS == "darwin" && !s.team.inline {
			_ = exec.Command("open", "-R", path).Start()
		}
		s.viewsSetNotice(s.tr("已保存到 ", "Saved to ") + path)
	})
}

// saveDeliverable writes data under dir without replacing an existing file.
func saveDeliverable(dir string, a project.Artifact, data []byte) (string, error) {
	name := strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '-'
		}
		return r
	}, strings.TrimSpace(a.Title))
	if name = strings.TrimLeft(name, ". "); name == "" {
		name = a.ID
	}
	// A title may contain dots, so only the kind says which extension is
	// missing; for other kinds the title is usually the file's own name.
	ext := map[string]string{"markdown": ".md", "html": ".html", "svg": ".svg", "mermaid": ".mmd", "text": ".txt"}[a.Kind]
	if ext == "" {
		ext = filepath.Ext(name)
	}
	if strings.EqualFold(filepath.Ext(name), ext) {
		name = name[:len(name)-len(ext)]
	}
	for i := 1; i < 1000; i++ {
		p := filepath.Join(dir, name+ext)
		if i > 1 {
			p = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", name, i, ext))
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		return p, errors.Join(err, f.Close())
	}
	return "", errors.New("too many files of that name")
}

// collabPublishPicker lists the member's own artifacts.
func (s *Shell) collabPublishPicker(p memory.ProjectMeta) {
	const most = 12
	list, err := s.artifactSvc.List(artifact.ListFilter{})
	ui.Column().Key("pd-art-picker").Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(8), style.Width(style.Fill),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		s.collabHint(s.tr("选择成果库中的成果。发布的是当前版本的副本，原件仍留在本机。", "Pick one from your library. A copy of its current version is published; the original stays here."))
		if err != nil || len(list) == 0 {
			s.collabHint(s.tr("成果库还是空的。", "Your library is empty."))
			return
		}
		if len(list) > most {
			list = list[:most]
		}
		for _, a := range list {
			a := a
			ui.Row().Key("pd-art-pick-"+a.ID).Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(a.Title).Style(style.Grow(1), style.MinWidth(0), style.FontSize(12.5), style.TextColor(theme.Ink), style.SingleLine(true))
				ui.Text(a.Kind).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				s.consoleQuietBtn("pd-art-pick-ok-"+a.ID, s.tr("发布", "Publish"), func() {
					s.collabPublish(p.ID, a.ID)
				}).Label(s.tr("发布 ", "Publish ") + a.Title)
			})
		}
	})
}

func (s *Shell) collabPublish(pid, artifactID string) {
	cu := &teamProj(s).cu
	req := control.PublishArtifactRequest{ProjectID: pid, ArtifactID: artifactID}
	publish := s.artifactPublisher(req)
	var out project.Artifact
	s.collabRun("publish", func(ctx context.Context) (err error) {
		out, err = publish(ctx)
		return err
	}, func(err error) {
		if err != nil {
			s.viewsSetNotice(s.tr("发布失败：", "Could not publish: ") + s.teamErrText(err))
			return
		}
		cu.artPublish = false
		s.collabStale(pid)
		s.viewsSetNotice(s.tr("已发布到团队项目：", "Published to the project: ") + out.Title)
	})
}

// artifactPublisher prepares the publication of an artifact of the library or
// of a file. Call it on the UI thread; the returned function may run anywhere.
func (s *Shell) artifactPublisher(req control.PublishArtifactRequest) func(ctx context.Context) (project.Artifact, error) {
	dev, _ := s.teamCore()
	lib := s.artifactSvc
	// An artifact made in a thread that can see a vault project stays here,
	// whether or not the artifact itself names the project.
	vault := false
	if id := strings.TrimSpace(req.ArtifactID); id != "" && lib != nil {
		if a, err := lib.Get(id); err == nil && a.SessionID != "" {
			if rec := s.sessionByID(a.SessionID); rec != nil {
				vault = slices.ContainsFunc(control.SessionProjects(sessionSummaryFromRecord(*rec)), s.isVaultProject)
			}
		}
	}
	return func(ctx context.Context) (project.Artifact, error) {
		if vault {
			return project.Artifact{}, control.ProjectAPIError(project.ErrVault)
		}
		return dev.PublishFrom(ctx, lib, req)
	}
}

func (s *Shell) isVaultProject(id string) bool {
	if s.mem == nil {
		return false
	}
	local := s.ProjectRegistry().Local()
	ctx := context.Background()
	if inf, err := local.EnforcedInfo(ctx, id); err == nil && inf.EffScope == project.ScopeIsolated {
		return true
	}
	inf, err := local.Info(ctx, id)
	return err == nil && inf.EffScope == project.ScopeIsolated
}
