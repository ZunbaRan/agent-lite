package shell

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/project"
	"agentlite/internal/store"
)

// Only this metadata may survive a restart. Never spool a prompt, preview,
// bearer token, tool output or an instruction that could start another turn.
type taskReceipt struct {
	ServerID, UID, ProjectID, RunID, ClaimID, Status string
	Epoch, Number, At                                int64
}

type receiptHost interface {
	HostConnFor(string) (project.ServerConn, bool)
	ActOnTaskSession(context.Context, string, string, project.SessionAction) (project.SessionResult, error)
}

type taskReceiptOutbox struct {
	mu              sync.Mutex
	ctx             context.Context
	cancel          context.CancelFunc
	closed, resumed bool
	wg              sync.WaitGroup
}

func (b *taskReceiptOutbox) start(work func(context.Context)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if b.ctx == nil {
		b.ctx, b.cancel = context.WithCancel(context.Background())
	}
	b.wg.Go(func() { work(b.ctx) })
}

func (b *taskReceiptOutbox) close() {
	b.mu.Lock()
	b.closed = true
	if b.cancel != nil {
		b.cancel()
	}
	b.mu.Unlock()
	b.wg.Wait()
}

const receiptFolder = "task-receipts"

func (b *taskReceiptOutbox) resume(dir *store.Dir, team receiptHost) {
	if dir == nil || team == nil {
		return
	}
	b.mu.Lock()
	if b.resumed {
		b.mu.Unlock()
		return
	}
	b.resumed = true
	b.mu.Unlock()
	b.start(func(ctx context.Context) {
		files, _ := os.ReadDir(filepath.Join(dir.Path(), receiptFolder))
		for _, file := range files {
			if ctx.Err() != nil {
				return
			}
			if !file.Type().IsRegular() || filepath.Ext(file.Name()) != ".json" {
				continue
			}
			info, err := file.Info()
			if err != nil || info.Size() > 8192 {
				continue
			}
			name := filepath.Join(receiptFolder, file.Name())
			var r taskReceipt
			if dir.Load(name, &r) != nil || (r.Status != "done" && r.Status != "failed" && r.Status != "stopped") || r.ClaimID == "" || r.UID == "" || r.ServerID == "" {
				continue
			}
			b.start(func(ctx context.Context) { r.deliver(ctx, team, filepath.Join(dir.Path(), name), "") })
		}
	})
}

func (b *taskReceiptOutbox) submit(dir *store.Dir, team receiptHost, r taskReceipt, preview string) {
	b.start(func(ctx context.Context) {
		path := ""
		if r.Status != "running" && dir != nil {
			name := filepath.Join(receiptFolder, rand.Text()+".json")
			if err := dir.Save(name, r); err == nil {
				path = filepath.Join(dir.Path(), name)
			}
		}
		r.deliver(ctx, team, path, preview)
	})
}

// Running is a replaceable heartbeat. Retry only terminal acknowledgements.
// The optional text is discarded on the first attempt, even if the host is offline.
func (r taskReceipt) deliver(ctx context.Context, team receiptHost, path, preview string) {
	for wait := 2 * time.Second; ctx.Err() == nil; wait = min(time.Minute, wait*2) {
		expired := time.Since(time.UnixMilli(r.At)) >= 24*time.Hour
		err := project.ErrOffline
		if host, ok := team.HostConnFor(r.ProjectID); !expired && ok && host.ServerID == r.ServerID && host.UID == r.UID {
			attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err = team.ActOnTaskSession(attempt, r.ProjectID, r.RunID, project.SessionAction{Op: "receipt", Epoch: r.Epoch, Number: r.Number, ClaimID: r.ClaimID, Status: r.Status, Body: preview})
			cancel()
		}
		if expired || err == nil || errors.Is(err, project.ErrNotFound) || errors.Is(err, project.ErrGone) || (preview == "" && (errors.Is(err, project.ErrForbidden) || errors.Is(err, project.ErrInvalid))) {
			if path != "" {
				_ = os.Remove(path)
			}
			return
		}
		if r.Status == "running" {
			return
		}
		preview = ""
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (s *Shell) reportTaskReceipt(l *taskLive, serverID, uid string, cmd *project.SessionCommand, status, preview string) {
	team := s.teamProjects()
	if team == nil {
		return
	}
	r := taskReceipt{ServerID: serverID, UID: uid, ProjectID: l.pid, RunID: l.run, ClaimID: cmd.ClaimID, Epoch: cmd.Epoch, Number: cmd.Number, At: time.Now().UnixMilli(), Status: status}
	s.taskReceipts.submit(s.dir, team, r, preview)
}

func (s *Shell) heartbeatTask(l *taskLive, cmd *project.SessionCommand) {
	if s.quitting || s.taskLive[l.sid] != l || l.active != cmd || !l.running {
		return
	}
	s.reportTaskReceipt(l, l.hostID, l.runnerUID, cmd, "running", "")
	l.heartbeat = time.AfterFunc(40*time.Second, func() {
		s.onMainNoInv(func() { s.heartbeatTask(l, cmd) })
	})
}

func (s *Shell) finishTaskCommand(l *taskLive, aborted bool, errText string) {
	if l.heartbeat != nil {
		l.heartbeat.Stop()
		l.heartbeat = nil
	}
	status, preview := "done", ""
	switch {
	case aborted:
		status = "stopped"
	case strings.TrimSpace(errText) != "":
		status = "failed"
	case l.epoch == l.active.Epoch && l.sharePreview:
		preview = l.finalPreview
	}
	s.reportTaskReceipt(l, l.hostID, l.runnerUID, l.active, status, preview)
	if l.foreignDone != nil {
		l.foreignDone()
		l.foreignDone = nil
	}
	l.active = nil
	l.running = false
	l.awaitingStart = false
	l.finalPreview = ""
	l.body.Reset()
	l.text = false
	l.previewEpoch = 0
}
