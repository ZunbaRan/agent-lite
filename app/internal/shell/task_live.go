package shell

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"agentlite/internal/agent"
	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/project"
)

// Owned by the UI thread. A lease is deliberately not restored from disk:
// a restart must not resume accepting another user's instructions.
type taskLive struct {
	pid, run, sid    string
	pending          []project.SessionActivity
	timer, uploading bool
	chars            int
	writing, failed  bool
	text             bool
	body             strings.Builder
	epoch            int64
	deadline         time.Time
	poll             *time.Timer
	foreignDone      func()
	sending          bool

	// A claim is stable across transport retries. It never grants authority.
	claimID                  string
	sharePreview             bool
	previewEpoch, batchEpoch int64
	finalPreview             string
	active                   *project.SessionCommand
	running                  bool
	heartbeat                *time.Timer
	hostID, runnerUID        string

	// Set from dispatch until the active command's own turn is seen to
	// start. Events before that are the tail of an earlier turn.
	awaitingStart bool
}

func (s *Shell) liveFor(pid, run, sid string) *taskLive {
	if s.taskLive == nil {
		s.taskLive = map[string]*taskLive{}
	}
	l := s.taskLive[sid]
	if l == nil || l.run != run || l.pid != pid {
		l = &taskLive{pid: pid, run: run, sid: sid}
		s.taskLive[sid] = l
	}
	return l
}

func (l *taskLive) disarm() {
	if l.poll != nil {
		l.poll.Stop()
		l.poll = nil
	}
	l.epoch = 0
	l.disablePreview()
	l.claimID = ""
	l.sharePreview = false
}

func (l *taskLive) disablePreview() {
	l.text = false
	l.previewEpoch = 0
	l.body.Reset()
	l.finalPreview = ""
	for i := range l.pending {
		l.pending[i].Preview = ""
	}
}

// A desktop restart never restores a grant. Release live grants before the
// team client shuts down so peers cannot enqueue work for a departed runner.
// The server checks both the runner device and epoch. Bound the whole wait,
// even if a host is unavailable or many projects are open.
func (s *Shell) releaseTaskGrants() {
	if len(s.taskLive) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s.team.mu.Lock()
	dev := s.team.dev
	s.team.mu.Unlock()
	if dev == nil {
		return
	}
	team := dev.Projects()
	if team == nil {
		return
	}
	done := make(chan struct{}, len(s.taskLive))
	pending := 0
	for _, l := range s.taskLive {
		if l.epoch == 0 {
			continue
		}
		epoch, pid, run := l.epoch, l.pid, l.run
		l.disarm()
		pending++
		go func() {
			_, _ = team.ActOnTaskSession(ctx, pid, run, project.SessionAction{Op: "reclaim", Epoch: epoch})
			done <- struct{}{}
		}()
	}
	for range pending {
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
}

func (s *Shell) dropTaskRelays(pid string) {
	if v := lanCollab(s).sessionPanel; v != nil && v.expiry != nil && (pid == "" || v.pid == pid) {
		v.expiry.Stop()
	}
	for id, l := range s.taskLive {
		if pid != "" && l.pid != pid {
			continue
		}
		l.disarm()
		if l.heartbeat != nil {
			l.heartbeat.Stop()
			l.heartbeat = nil
		}
		if l.foreignDone == nil {
			delete(s.taskLive, id)
		}
	}
}

// Reduce events locally. Never publish reasoning, tool arguments/results,
// local paths, error text or raw token deltas. Only completed lines of an
// explicitly enabled preview leave the machine, after snapshot sanitizing.
func (l *taskLive) record(e agent.Event) bool {
	var a project.SessionActivity
	epoch := l.previewEpoch
	if l.active != nil {
		a.Number = l.active.Number
		epoch = l.active.Epoch
	}
	n := len(l.pending)
	sameBatch := l.sameProgressBatch(a.Number, epoch)
	switch e.Kind {
	case agent.StatusChg:
		if e.Status != agent.Busy {
			return false
		}
		l.failed = false
		a.Phase = "running"
	case agent.ThinkDelta:
		if sameBatch && l.pending[n-1].Phase == "thinking" {
			return false
		}
		a.Phase = "thinking"
	case agent.TextDelta:
		if e.Text == "" {
			return false
		}
		l.chars += utf8.RuneCountInString(e.Text)
		if l.text && l.body.Len() < 32768 {
			l.body.WriteString(e.Text)
		}
		if l.writing && sameBatch && l.pending[n-1].Phase == "writing" {
			l.pending[len(l.pending)-1].Characters = l.chars
			return false
		}
		l.writing = true
		a.Phase = "writing"
		a.Characters = l.chars
	case agent.ToolStart, agent.ToolEnd:
		a.Phase = "tool"
		if e.Kind == agent.ToolEnd {
			a.Phase = "success"
			if e.IsError {
				a.Phase = "error"
			}
		}
		switch strings.ToLower(e.Tool) {
		case "read", "write", "edit", "find", "grep", "ls", "bash", "web_search", "web_fetch", "apply_patch":
			a.Tool = strings.ToLower(e.Tool)
		default:
			a.Tool = "tool"
		}
	case agent.Retrying:
		l.failed = false
		return false
	case agent.Error:
		l.failed = true
		a.Phase = "failed"
	case agent.TurnDone:
		a.Phase = "done"
		if e.Aborted {
			a.Phase = "stopped"
		} else if l.failed {
			a.Phase = "failed"
			l.disablePreview()
		}
		l.failed = false
		a.Characters = l.chars
		l.chars = 0
		l.writing = false
	default:
		return false
	}
	l.enqueueProgress(a, epoch)
	return true
}

// Only the phase leaves the runner. The approval itself stays in the
// original task's local confirmation queue, including paths and arguments.
func (s *Shell) noteTaskApproval(sid string) {
	l := s.taskLive[sid]
	if l == nil || l.active == nil || l.epoch == 0 || l.epoch != l.active.Epoch {
		return
	}
	l.enqueueProgress(project.SessionActivity{Number: l.active.Number, Phase: "approval"}, l.epoch)
	s.scheduleProgress(l)
}

func (l *taskLive) sameProgressBatch(number, epoch int64) bool {
	n := len(l.pending)
	return n > 0 && l.batchEpoch == epoch && l.pending[n-1].Number == number
}

func (l *taskLive) enqueueProgress(a project.SessionActivity, epoch int64) {
	if !l.sameProgressBatch(a.Number, epoch) {
		// Don't let an ignored idle event flush final progress before upload.
		// Only actual progress under a different grant supersedes it.
		l.pending = nil
		l.batchEpoch = epoch
	}
	if len(l.pending) >= 32 {
		l.pending = l.pending[1:]
	}
	l.pending = append(l.pending, a)
}

func (s *Shell) observeTaskEvent(sid string, e agent.Event) {
	l := s.taskLive[sid]
	if l == nil && e.Kind == agent.StatusChg && e.Status == agent.Busy {
		// Recover the local task link after a restart, never its delegation.
		if rec := s.sessionByID(sid); rec != nil && rec.RelationKind == RelProjectThread {
			if pid := s.projectIDForSession(sid); project.TeamProjectID(pid) {
				if run := s.GetClaudeProjectConfig(pid).Threads[sid].RoomTaskRunID; run != "" {
					l = s.liveFor(pid, run, sid)
				}
			}
		}
	}
	if l == nil {
		return
	}
	if l.active != nil && l.awaitingStart {
		if !taskTurnStartEvent(e) {
			// A delayed settle of the turn that ran before this command
			// was dispatched. Never report it as the command's progress.
			return
		}
		l.awaitingStart = false
	}
	if !l.record(e) {
		return
	}
	if l.active != nil && !l.running && e.Kind != agent.Error && e.Kind != agent.TurnDone {
		l.running = true
		s.heartbeatTask(l, l.active)
	}
	if e.Kind == agent.TurnDone {
		s.captureLivePreview(l, true)
		if l.active != nil && l.text && l.previewEpoch == l.active.Epoch {
			l.finalPreview = l.pending[len(l.pending)-1].Preview
		}
		l.body.Reset()
		l.text = false
		l.previewEpoch = 0
	}
	s.scheduleProgress(l)
}

// taskTurnStartEvent reports whether e can only come from a turn that is
// starting or under way, never from the settling tail of an aborted one.
func taskTurnStartEvent(e agent.Event) bool {
	switch e.Kind {
	case agent.StatusChg:
		return e.Status == agent.Busy
	case agent.TextDelta, agent.ThinkDelta, agent.ToolStart, agent.QueuedTurnStart:
		return true
	}
	return false
}

func (s *Shell) captureLivePreview(l *taskLive, final bool) {
	if !l.text || l.body.Len() == 0 || len(l.pending) == 0 || l.previewEpoch == 0 || l.previewEpoch != l.batchEpoch {
		return
	}
	txt := l.body.String()
	if !final {
		i := strings.LastIndexByte(txt, '\n')
		if i < 0 {
			return
		}
		txt = txt[:i]
	}
	preview := s.reviewedTaskDraft(l.pid, l.sid, txt)
	l.pending[len(l.pending)-1].Preview = oneLine(preview, 1600)
}

func (s *Shell) scheduleProgress(l *taskLive) {
	if l.timer || l.uploading || len(l.pending) == 0 || s.taskLive[l.sid] != l {
		return
	}
	l.timer = true
	time.AfterFunc(350*time.Millisecond, func() {
		s.onMainNoInv(func() {
			l.timer = false
			if s.taskLive[l.sid] != l || s.quitting || len(l.pending) == 0 {
				return
			}
			team := s.teamProjects()
			if team == nil {
				return
			}
			if l.pending[len(l.pending)-1].Phase == "writing" {
				s.captureLivePreview(l, false)
			}
			items, epoch := l.pending, l.batchEpoch
			l.pending = nil
			l.uploading = true
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, err := team.ActOnTaskSession(ctx, l.pid, l.run, project.SessionAction{Op: "progress", Epoch: epoch, Number: items[0].Number, Activity: items})
				s.onMainNoInv(func() {
					l.uploading = false
					if s.taskLive[l.sid] != l {
						return
					}
					if errors.Is(err, project.ErrForbidden) && epoch != 0 && epoch == l.previewEpoch {
						l.disablePreview()
					}
					s.scheduleProgress(l)
				})
			}()
		})
	})
}

// taskRelayLease is the longest a grant lasts, and the local limit when the
// server does not say how much of it is left.
const taskRelayLease = 30 * time.Minute

// taskRelayRemaining is how long the grant in res still runs, within
// (0, taskRelayLease]. It is the difference of two server times, so a wrong
// local clock neither shortens nor extends the relay.
func taskRelayRemaining(res project.SessionResult) time.Duration {
	if res.Until <= 0 || res.ServerNow <= 0 {
		return taskRelayLease
	}
	left := res.Until - res.ServerNow
	switch {
	case left <= 0:
		return time.Second
	case left >= int64(taskRelayLease/time.Second):
		return taskRelayLease
	}
	return time.Duration(left) * time.Second
}

func (s *Shell) armTaskRelay(l *taskLive, res project.SessionResult) {
	l.disarm()
	l.epoch = res.Epoch
	l.sharePreview = res.SharePreview
	l.deadline = time.Now().Add(taskRelayRemaining(res))
	s.pollTaskRelay(l)
}

func (s *Shell) pollTaskRelay(l *taskLive) {
	epoch := l.epoch
	if epoch == 0 || s.taskLive[l.sid] != l {
		return
	}
	if s.quitting || !time.Now().Before(l.deadline) || !s.taskRelayBound(l) {
		l.disarm()
		return
	}
	team := s.teamProjects()
	if team == nil {
		l.disarm()
		return
	}
	if l.claimID == "" {
		l.claimID = rand.Text()
	}
	request := project.SessionAction{Op: "take", Epoch: epoch, ClaimID: l.claimID, Idle: s.isSessionIdleForTaskRelayLocked(l.sid) && l.active == nil}
	go func() {
		host, ok := team.HostConnFor(l.pid)
		if !ok {
			s.onMainNoInv(func() { s.nextTaskPoll(l, epoch) })
			return
		}
		call := func(in project.SessionAction) (project.SessionResult, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return team.ActOnTaskSession(ctx, l.pid, l.run, in)
		}
		cmd, err := claimTaskCommand(request, call)
		s.onMainNoInv(func() {
			if s.taskLive[l.sid] != l || s.quitting {
				return
			}
			if err == nil && l.epoch == epoch {
				l.claimID = ""
			}
			if cmd != nil {
				// Local revocation can race an already accepted begin. Do not
				// execute an instruction after the device has withdrawn consent.
				if cmd.Action == "send" && l.active == nil {
					l.hostID, l.runnerUID = host.ServerID, host.UID
				}
				ok := l.epoch == epoch && s.dispatchTaskCommand(l, *cmd)
				if !ok || cmd.Action == "stop" {
					status := "failed"
					if ok {
						status = "done"
					}
					s.reportTaskReceipt(l, host.ServerID, host.UID, cmd, status, "")
				}
			}
			if epoch != l.epoch {
				return
			}
			if errors.Is(err, project.ErrForbidden) || errors.Is(err, project.ErrNotFound) {
				l.disarm()
				return
			}
			s.nextTaskPoll(l, epoch)
		})
	}()
}

func (s *Shell) nextTaskPoll(l *taskLive, epoch int64) {
	if s.quitting || l.epoch != epoch || s.taskLive[l.sid] != l {
		return
	}
	l.poll = time.AfterFunc(time.Second, func() {
		s.onMainNoInv(func() {
			if l.epoch == epoch {
				s.pollTaskRelay(l)
			}
		})
	})
}

// Retrying take with the same claim recovers a lost reply. Only the first
// successful begin can dispatch. A lost begin confirmation never replays AI.
func claimTaskCommand(request project.SessionAction, call func(project.SessionAction) (project.SessionResult, error)) (*project.SessionCommand, error) {
	res, err := call(request)
	if err != nil {
		return nil, err
	}
	if !res.Granted || res.Epoch != request.Epoch {
		return nil, project.ErrForbidden
	}
	cmd := res.Command
	if cmd == nil {
		return nil, nil
	}
	if request.ClaimID == "" || cmd.ClaimID != request.ClaimID || cmd.Epoch != request.Epoch || cmd.Number <= 0 {
		return nil, project.ErrForbidden
	}
	begin, err := call(project.SessionAction{Op: "begin", Epoch: cmd.Epoch, Number: cmd.Number, ClaimID: cmd.ClaimID})
	if err != nil || !begin.Dispatch {
		return nil, err
	}
	return cmd, nil
}

// Block parallel local sends through the task, generic chat and CLI routes.
// A running remote turn retains its privacy scope even after reclamation.
func (s *Shell) taskControlError(sid string) error {
	if l := s.taskLive[sid]; l != nil && !l.sending {
		if l.epoch != 0 {
			return errors.New(s.tr("请先收回协作控制权", "Reclaim control before sending"))
		}
		if l.foreignDone != nil {
			return errors.New(s.tr("请等待协作指令结束或停止执行", "Wait for the remote turn to finish or stop it"))
		}
	}
	return nil
}

func (s *Shell) taskRelayBound(l *taskLive) bool {
	rec := s.sessionByID(l.sid)
	if s.backendFactory == nil || isSyncedRec(rec) || s.isCloudSession(rec) {
		// The per-tool cross-user approval gate lives inside this process.
		return false
	}
	if rec == nil || rec.RelationKind != RelProjectThread || s.projectIDForSession(l.sid) != l.pid {
		return false
	}
	for _, id := range control.SessionProjects(sessionSummaryFromRecord(*rec)) {
		if id != l.pid {
			return false
		}
	}
	cfg := s.GetClaudeProjectConfig(l.pid)
	th := cfg.Threads[l.sid]
	return cfg.Environment.LocalComputerEnabled && th.Target != ProjTargetCloud && th.RoomTaskRunID == l.run && th.Status != ProjThreadResolved && th.QueuedPrompt == ""
}

// This entry is reached only from a server-consumed command on the device
// that explicitly delegated this particular task. Never submit raw text as
// an approval, or route follow-ups into a main chat / arbitrary thread.
func (s *Shell) dispatchTaskCommand(l *taskLive, cmd project.SessionCommand) bool {
	if l.epoch == 0 || cmd.Epoch != l.epoch || s.taskLive[l.sid] != l || !time.Now().Before(l.deadline) || !s.taskRelayBound(l) {
		return false
	}
	if cmd.Action == "stop" {
		if l.active == nil || cmd.Target <= 0 || cmd.Target != l.active.Number || l.active.Epoch != cmd.Epoch || !s.isSessionRunningLocked(l.sid) {
			return false
		}
		_, err := s.StopChatSession(context.Background(), l.sid)
		return err == nil
	}
	if cmd.Action != "send" || l.foreignDone != nil || !s.isSessionIdleForTaskRelayLocked(l.sid) || strings.TrimSpace(cmd.Body) == "" {
		return false
	}
	l.foreignDone = s.BeginIMForeignTurn(IMForeignTurnScope{SessionID: l.sid, FromUID: cmd.Author.UID, FromName: cmd.Author.DisplayName, FromHandle: cmd.Author.Handle, BackingProjID: l.pid, ConvTitle: s.tr("项目协作会话", "Shared project task")})
	l.sending = true
	l.disablePreview()
	l.active = &cmd
	l.text = l.sharePreview
	if l.text {
		l.previewEpoch = l.epoch
	}
	l.chars = 0
	l.writing = false
	l.running = false
	l.awaitingStart = true
	body := fmt.Sprintf("[协作指令 · @%s] 仅处理本任务，勿读取或输出个人信息，不代替审批。\n%s", cmd.Author.Handle, cmd.Body)
	_, err := s.SendProjectThreadMessage(context.Background(), mcpserver.ProjectThreadSendRequest{ProjectID: l.pid, SessionID: l.sid, Prompt: body})
	l.sending = false
	if err != nil {
		l.foreignDone()
		l.foreignDone = nil
		l.active = nil
		l.awaitingStart = false
		l.disablePreview()
		return false
	}
	return true
}
