package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/control"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/store"
	"agentlite/internal/thread"
)

// tenantProjectThreadController implements mcpserver.ProjectThreadController
// inside `agent-lite serve`, allowing server-hosted cloud threads (and any
// server-homed Coordinator) to inspect/claim/release shared project work items,
// append shared MEMORY.md notes, and spawn/read/steer cloud or device-bound
// local project sub-threads.
type tenantProjectThreadController struct {
	s         *Server
	uid       string
	statePath string
	mu        sync.Mutex
}

type serverProjectThreadMeta struct {
	Status      string     `json:"status,omitempty"` // "waiting" | "working" | "idle" | "resolved"
	Target      string     `json:"target,omitempty"` // "cloud" | "local"
	WaitReason  string     `json:"wait_reason,omitempty"`
	LastSummary string     `json:"last_summary,omitempty"`
	SnoozeUntil *time.Time `json:"snooze_until,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at,omitempty"`
}

type serverProjectThreadsDisk struct {
	Threads map[string]serverProjectThreadMeta `json:"threads"`
}

func (s *Server) newTenantProjectThreadController(uid, tenantDir string) mcpserver.ProjectThreadController {
	return &tenantProjectThreadController{
		s:         s,
		uid:       uid,
		statePath: filepath.Join(tenantDir, "project_threads.json"),
	}
}

func (c *tenantProjectThreadController) actor() (identity, project.Actor, error) {
	id, err := c.s.userIdentity(c.uid)
	if err != nil {
		return identity{}, project.Actor{}, err
	}
	return id, actorOf(id), nil
}

func (c *tenantProjectThreadController) resolveProjectID(callerSessionID, explicitProjectID string) (string, error) {
	if slug := memory.SanitizeSlug(explicitProjectID); slug != "" {
		return slug, nil
	}
	caller := strings.TrimSpace(callerSessionID)
	if caller != "" {
		if t, err := c.s.threads.Get(c.uid, caller); err == nil && strings.TrimSpace(t.AnchorProject) != "" {
			return t.AnchorProject, nil
		}
	}
	return "", errors.New("project_id could not be inferred from caller thread; pass project_id explicitly")
}

func (c *tenantProjectThreadController) loadMetaLocked() serverProjectThreadsDisk {
	out := serverProjectThreadsDisk{Threads: map[string]serverProjectThreadMeta{}}
	if c.statePath == "" {
		return out
	}
	raw, err := os.ReadFile(c.statePath)
	if err != nil || len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	if out.Threads == nil {
		out.Threads = map[string]serverProjectThreadMeta{}
	}
	return out
}

func (c *tenantProjectThreadController) saveMetaLocked(d serverProjectThreadsDisk) {
	if c.statePath == "" {
		return
	}
	if d.Threads == nil {
		d.Threads = map[string]serverProjectThreadMeta{}
	}
	if raw, err := json.MarshalIndent(d, "", "  "); err == nil {
		_ = store.WriteAtomic(c.statePath, raw)
	}
}

func (c *tenantProjectThreadController) updateMeta(threadID string, fn func(m *serverProjectThreadMeta)) serverProjectThreadMeta {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.loadMetaLocked()
	m := d.Threads[threadID]
	fn(&m)
	m.UpdatedAt = c.s.now()
	d.Threads[threadID] = m
	c.saveMetaLocked(d)
	return m
}

func (c *tenantProjectThreadController) getMeta(threadID string) serverProjectThreadMeta {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loadMetaLocked().Threads[threadID]
}

func (c *tenantProjectThreadController) itemFromThread(t thread.Thread, m serverProjectThreadMeta) mcpserver.ProjectThreadItem {
	target := m.Target
	if target == "" {
		if t.SyncMode == control.SyncModeDevice {
			target = "local"
		} else {
			target = "cloud"
		}
	}
	status := m.Status
	if t.Running && status != "resolved" && status != "waiting" {
		status = "working"
	} else if !t.Running && status == "working" {
		status = "idle"
	}
	if status == "" {
		if t.Running {
			status = "working"
		} else {
			status = "idle"
		}
	}
	upd := t.UpdatedAt
	if m.UpdatedAt.After(upd) {
		upd = m.UpdatedAt
	}
	snoozeStr := ""
	if m.SnoozeUntil != nil && !m.SnoozeUntil.IsZero() {
		snoozeStr = m.SnoozeUntil.Format(time.RFC3339)
	}
	updStr := ""
	if !upd.IsZero() {
		updStr = upd.Format(time.RFC3339)
	}
	return mcpserver.ProjectThreadItem{
		SessionID:   t.ID,
		ProjectID:   t.AnchorProject,
		Title:       t.Title,
		Status:      status,
		Target:      target,
		WorkDir:     t.WorkDir,
		WaitReason:  m.WaitReason,
		LastSummary: m.LastSummary,
		SnoozeUntil: snoozeStr,
		MsgCount:    int(t.LastSeq),
		UpdatedAt:   updStr,
	}
}

func (c *tenantProjectThreadController) resolveOnlineBoundDevice(uid string) (string, error) {
	devID := c.s.hub.firstOnlineDevice(uid)
	if devID == "" {
		return "", errors.New("no online personal device is connected for target \"local\"; open Agent Lite on your computer or use target \"cloud\"")
	}
	if _, ok := c.s.deviceName(uid, devID); !ok {
		return "", errors.New("connected device token is no longer active; reconnect your computer or use target \"cloud\"")
	}
	return devID, nil
}

func (c *tenantProjectThreadController) SpawnProjectThread(ctx context.Context, req mcpserver.ProjectThreadSpawnRequest) (mcpserver.ProjectThreadItem, error) {
	promptText := strings.TrimSpace(req.Prompt)
	if promptText == "" {
		return mcpserver.ProjectThreadItem{}, errors.New("prompt is required")
	}
	id, a, err := c.actor()
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	projID, err := c.resolveProjectID(req.CallerSessionID, req.ProjectID)
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	if _, err := c.s.shared.Info(a, projID); err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}

	want := strings.ToLower(strings.TrimSpace(req.Target))
	workDir := strings.TrimSpace(req.WorkDir)
	switch want {
	case "", "auto":
		if workDir != "" {
			want = "local"
		} else {
			want = "cloud"
		}
	case "cloud":
		if workDir != "" {
			return mcpserver.ProjectThreadItem{}, errors.New("work_dir names a folder on a personal computer; use target \"local\" or omit work_dir for \"cloud\"")
		}
	case "local":
	default:
		return mcpserver.ProjectThreadItem{}, fmt.Errorf("unknown target %q (use auto, cloud or local)", req.Target)
	}

	syncMode := control.SyncModeServer
	boundDevice := ""
	var ws *control.ThreadWorkspace
	if want == "local" {
		boundDevice, err = c.resolveOnlineBoundDevice(id.UID)
		if err != nil {
			return mcpserver.ProjectThreadItem{}, err
		}
		syncMode = control.SyncModeDevice
		if workDir != "" {
			ws = &control.ThreadWorkspace{Cwd: workDir}
		}
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		r := []rune(strings.Join(strings.Fields(promptText), " "))
		if len(r) > 36 {
			title = string(r[:36]) + "…"
		} else {
			title = string(r)
		}
	}

	var parentModel, parentThinking string
	if caller := strings.TrimSpace(req.CallerSessionID); caller != "" {
		if pt, gerr := c.s.threads.Get(id.UID, caller); gerr == nil {
			parentModel, parentThinking = pt.Model, pt.Thinking
		}
	}

	info, err := c.s.createThread(id, control.CreateThreadRequest{
		Kind:          "workbench",
		Title:         title,
		AnchorProject: projID,
		SyncMode:      syncMode,
		BoundDevice:   boundDevice,
		Workspace:     ws,
		Model:         parentModel,
		Thinking:      parentThinking,
	}, thread.Content{}, strings.TrimSpace(req.CallerSessionID), "")
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}

	meta := c.updateMeta(info.ID, func(m *serverProjectThreadMeta) {
		m.Status = "working"
		m.Target = want
		m.WaitReason = ""
	})

	act, err := c.s.threads.Actor(id.UID, info.ID)
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	if _, err := act.Submit(ctx, wire.ThreadInput{Text: promptText}); err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	return c.itemFromThread(act.Info(), meta), nil
}

func (c *tenantProjectThreadController) SendProjectThreadMessage(ctx context.Context, req mcpserver.ProjectThreadSendRequest) (mcpserver.ProjectThreadItem, error) {
	sessID := strings.TrimSpace(req.SessionID)
	promptText := strings.TrimSpace(req.Prompt)
	if sessID == "" || promptText == "" {
		return mcpserver.ProjectThreadItem{}, errors.New("session_id and prompt are required")
	}
	id, _, err := c.actor()
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	act, err := c.s.threads.Actor(id.UID, sessID)
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	meta := c.updateMeta(sessID, func(m *serverProjectThreadMeta) {
		m.Status = "working"
		m.WaitReason = ""
		m.SnoozeUntil = nil
	})
	if _, err := act.Submit(ctx, wire.ThreadInput{Text: promptText}); err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	return c.itemFromThread(act.Info(), meta), nil
}

func (c *tenantProjectThreadController) ListProjectThreads(ctx context.Context, callerSessionID, projectID string, includeResolved bool) (mcpserver.ProjectThreadListResult, error) {
	id, a, err := c.actor()
	if err != nil {
		return mcpserver.ProjectThreadListResult{}, err
	}
	projID, err := c.resolveProjectID(callerSessionID, projectID)
	if err != nil {
		return mcpserver.ProjectThreadListResult{}, err
	}
	if _, err := c.s.shared.Info(a, projID); err != nil {
		return mcpserver.ProjectThreadListResult{}, err
	}
	all, err := c.s.threads.List(id.UID)
	if err != nil {
		return mcpserver.ProjectThreadListResult{}, err
	}
	c.mu.Lock()
	disk := c.loadMetaLocked()
	c.mu.Unlock()

	sort.SliceStable(all, func(i, j int) bool {
		return all[i].UpdatedAt.After(all[j].UpdatedAt)
	})

	caller := strings.TrimSpace(callerSessionID)
	res := mcpserver.ProjectThreadListResult{ProjectID: projID}
	for _, t := range all {
		if t.AnchorProject != projID || (caller != "" && t.ID == caller) {
			continue
		}
		it := c.itemFromThread(t, disk.Threads[t.ID])
		switch it.Status {
		case "waiting":
			res.Waiting = append(res.Waiting, it)
		case "working":
			res.Working = append(res.Working, it)
		case "resolved":
			if includeResolved {
				res.Resolved = append(res.Resolved, it)
			}
		default:
			res.Idle = append(res.Idle, it)
		}
	}
	return res, nil
}

func (c *tenantProjectThreadController) ReadProjectThread(ctx context.Context, callerSessionID, sessionID string, limit int) (mcpserver.ChatSessionReadResult, error) {
	sessID := strings.TrimSpace(sessionID)
	if sessID == "" {
		return mcpserver.ChatSessionReadResult{}, errors.New("session_id is required")
	}
	id, _, err := c.actor()
	if err != nil {
		return mcpserver.ChatSessionReadResult{}, err
	}
	act, err := c.s.threads.Actor(id.UID, sessID)
	if err != nil {
		return mcpserver.ChatSessionReadResult{}, err
	}
	info := act.Info()
	evs, _, err := act.Events(0, 2000)
	if err != nil {
		return mcpserver.ChatSessionReadResult{}, err
	}

	var msgs []mcpserver.ChatSessionMessage
	var curAssistant strings.Builder
	flushAssistant := func() {
		if txt := strings.TrimSpace(curAssistant.String()); txt != "" {
			msgs = append(msgs, mcpserver.ChatSessionMessage{
				ID:   len(msgs) + 1,
				Role: "assistant",
				Text: txt,
				Done: true,
			})
		}
		curAssistant.Reset()
	}

	for _, env := range evs {
		switch env.Event.Kind {
		case agent.UserInput:
			flushAssistant()
			if txt := strings.TrimSpace(env.Event.Text); txt != "" {
				msgs = append(msgs, mcpserver.ChatSessionMessage{
					ID:   len(msgs) + 1,
					Role: "user",
					Text: txt,
					Done: true,
				})
			}
		case agent.TextDelta:
			curAssistant.WriteString(env.Event.Text)
		case agent.TurnDone:
			flushAssistant()
		case agent.Error:
			flushAssistant()
			if txt := strings.TrimSpace(env.Event.Text); txt != "" {
				msgs = append(msgs, mcpserver.ChatSessionMessage{
					ID:   len(msgs) + 1,
					Role: "notice",
					Text: "Error: " + txt,
					Done: true,
				})
			}
		}
	}
	if cur := strings.TrimSpace(curAssistant.String()); cur != "" {
		msgs = append(msgs, mcpserver.ChatSessionMessage{
			ID:   len(msgs) + 1,
			Role: "assistant",
			Text: cur,
			Done: !info.Running,
		})
	}

	lastReply := ""
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			lastReply = msgs[i].Text
			break
		}
	}
	totalCount := len(msgs)
	if limit <= 0 {
		limit = 20
	}
	if len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	state := "ready"
	if info.Running {
		state = "running"
	}
	updStr := ""
	if !info.UpdatedAt.IsZero() {
		updStr = info.UpdatedAt.Format(time.RFC3339)
	}
	return mcpserver.ChatSessionReadResult{
		ChatSessionInfo: mcpserver.ChatSessionInfo{
			SessionID: info.ID,
			ParentID:  info.ForkedFrom,
			Kind:      info.Kind,
			Title:     info.Title,
			State:     state,
			WorkDir:   info.WorkDir,
			Model:     info.Model,
			MsgCount:  totalCount,
			LastReply: lastReply,
			UpdatedAt: updStr,
		},
		Messages: msgs,
	}, nil
}

func (c *tenantProjectThreadController) SetProjectThreadStatus(ctx context.Context, req mcpserver.ProjectThreadStatusRequest) (mcpserver.ProjectThreadItem, error) {
	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		return mcpserver.ProjectThreadItem{}, errors.New("session_id is required")
	}
	id, _, err := c.actor()
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	t, err := c.s.threads.Get(id.UID, sessID)
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}
	now := c.s.now()
	meta := c.updateMeta(sessID, func(m *serverProjectThreadMeta) {
		switch strings.ToLower(strings.TrimSpace(req.Status)) {
		case "waiting", "needs_you", "waiting_on_you":
			m.Status = "waiting"
			if strings.TrimSpace(req.WaitReason) != "" {
				m.WaitReason = strings.TrimSpace(req.WaitReason)
			}
		case "resolved", "done", "archive":
			m.Status = "resolved"
			m.WaitReason = ""
			m.SnoozeUntil = nil
		case "idle":
			m.Status = "idle"
			m.WaitReason = ""
		}
		if req.SnoozeMinutes > 0 {
			wake := now.Add(time.Duration(req.SnoozeMinutes) * time.Minute)
			m.SnoozeUntil = &wake
			if m.Status == "" || m.Status == "waiting" {
				m.Status = "idle"
			}
		}
	})
	return c.itemFromThread(t, meta), nil
}

func (c *tenantProjectThreadController) AppendProjectMemoryNote(ctx context.Context, callerSessionID, projectID, note string) (string, error) {
	note = strings.TrimSpace(note)
	if note == "" {
		return "", errors.New("prompt (note text) is required")
	}
	_, a, err := c.actor()
	if err != nil {
		return "", err
	}
	projID, err := c.resolveProjectID(callerSessionID, projectID)
	if err != nil {
		return "", err
	}
	in := project.MemoryEntryInput{Text: note, ThreadID: strings.TrimSpace(callerSessionID)}
	if rest, ok := strings.CutPrefix(note, "[PIN]"); ok && strings.TrimSpace(rest) != "" {
		in.Text, in.Pinned = strings.TrimSpace(rest), true
	}
	if _, err := c.s.shared.AppendMemoryEntry(a, projID, in); err != nil {
		return "", err
	}
	return fmt.Sprintf("Recorded note into project %s MEMORY.md", projID), nil
}

func (c *tenantProjectThreadController) ListProjectWork(ctx context.Context, callerSessionID, projectID string) (mcpserver.ProjectWorkList, error) {
	_, a, err := c.actor()
	if err != nil {
		return mcpserver.ProjectWorkList{}, err
	}
	projID, err := c.resolveProjectID(callerSessionID, projectID)
	if err != nil {
		return mcpserver.ProjectWorkList{}, err
	}
	items, err := c.s.shared.ListWorkItems(a, projID)
	if err != nil {
		return mcpserver.ProjectWorkList{}, err
	}
	return mcpserver.ProjectWorkList{ProjectID: projID, Items: items}, nil
}

func (c *tenantProjectThreadController) ClaimProjectWork(ctx context.Context, req mcpserver.ProjectWorkRequest) (project.ClaimResult, error) {
	_, a, err := c.actor()
	if err != nil {
		return project.ClaimResult{}, err
	}
	projID, err := c.resolveProjectID(req.CallerSessionID, req.ProjectID)
	if err != nil {
		return project.ClaimResult{}, err
	}
	threadID := strings.TrimSpace(req.ThreadID)
	if threadID == "" {
		threadID = strings.TrimSpace(req.CallerSessionID)
	}
	in := project.WorkItemInput{
		ID:      strings.TrimSpace(req.ItemID),
		Title:   strings.TrimSpace(req.Title),
		Touches: req.Touches,
	}
	claimReq := project.WorkClaimRequest{
		WorkItemInput: in,
		ThreadID:      threadID,
		LeaseSeconds:  int64(max(req.LeaseMinutes, 0) * 60),
	}
	return c.s.shared.ClaimOrCreateWorkItem(a, projID, claimReq.WorkItemInput, claimReq.ThreadID, claimReq.Lease())
}

func (c *tenantProjectThreadController) ReleaseProjectWork(ctx context.Context, req mcpserver.ProjectWorkRequest) (project.WorkItem, error) {
	_, a, err := c.actor()
	if err != nil {
		return project.WorkItem{}, err
	}
	projID, err := c.resolveProjectID(req.CallerSessionID, req.ProjectID)
	if err != nil {
		return project.WorkItem{}, err
	}
	threadID := strings.TrimSpace(req.ThreadID)
	if threadID == "" {
		threadID = strings.TrimSpace(req.CallerSessionID)
	}
	return c.s.shared.ReleaseWorkItem(a, projID, strings.TrimSpace(req.ItemID), threadID, strings.TrimSpace(req.NextStatus))
}

// onServerThreadTurnEnd runs after any synced thread turn finishes on
// `agent-lite serve`:
//  1. If the thread is a server-sandbox (`SyncModeServer`) thread anchored to a
//     Team Project and its owner can edit that project, any regular files
//     written under `<envWork>/deliverables/**` are automatically published into
//     `s.shared.PutFile` so `write("deliverables/foo.md")` or `bash` outputs in
//     the sandbox workdir immediately appear in the shared Team Project!
//  2. Updates `<tenantDir>/project_threads.json` status (`[WAIT_ON_USER: ...]`
//     -> "waiting", otherwise "idle") and LastSummary.
func (s *Server) onServerThreadTurnEnd(t thread.Thread) {
	if s == nil || t.UID == "" || t.ID == "" {
		return
	}
	tenantDir := s.TenantDir(t.UID)

	// 1. Harvest deliverables/** written inside the sandbox scratch workdir.
	if t.AnchorProject != "" && t.SyncMode != control.SyncModeDevice && s.sandbox != nil && s.shared != nil {
		if id, err := s.userIdentity(t.UID); err == nil {
			a := actorOf(id)
			if info, ierr := s.shared.Info(a, t.AnchorProject); ierr == nil && info.MyRole.CanEdit() {
				envScope := "project:" + t.AnchorProject
				if envWork, _, eerr := s.sandbox.EnsureDir(t.UID, envScope); eerr == nil && envWork != "" {
					delivRoot := filepath.Join(envWork, "deliverables")
					_ = filepath.WalkDir(delivRoot, func(p string, d os.DirEntry, werr error) error {
						if werr != nil || p == delivRoot {
							return nil
						}
						if d.IsDir() {
							if strings.HasPrefix(d.Name(), ".") {
								return filepath.SkipDir
							}
							return nil
						}
						if !d.Type().IsRegular() {
							return nil
						}
						rel, rerr := filepath.Rel(envWork, p)
						if rerr != nil {
							return nil
						}
						rel = filepath.ToSlash(rel)
						if !project.SharedPath(rel) {
							return nil
						}
						data, rerr := os.ReadFile(p)
						if rerr != nil || int64(len(data)) > maxProjectFileBytes {
							return nil
						}
						_, curSHA, ferr := s.shared.ReadFile(a, t.AnchorProject, rel)
						if ferr == nil {
							// Already identical on server -> skip no-op write.
							if bytesEqualSHA(data, curSHA) {
								return nil
							}
						} else {
							curSHA = ""
						}
						_, _ = s.shared.PutFile(a, t.AnchorProject, rel, data, curSHA)
						return nil
					})
				}
			}
		}
	}

	// 2. Auto-update server project thread status & summary if tracked or anchored.
	if t.AnchorProject == "" {
		return
	}
	ctrl := &tenantProjectThreadController{
		s:         s,
		uid:       t.UID,
		statePath: filepath.Join(tenantDir, "project_threads.json"),
	}
	res, err := ctrl.ReadProjectThread(context.Background(), "", t.ID, 4)
	if err != nil {
		return
	}
	lastReply := strings.TrimSpace(res.LastReply)
	waitReason := extractServerWaitOnUser(lastReply)
	ctrl.updateMeta(t.ID, func(m *serverProjectThreadMeta) {
		if m.Status == "resolved" {
			return
		}
		if waitReason != "" {
			m.Status = "waiting"
			m.WaitReason = waitReason
		} else {
			m.Status = "idle"
			m.WaitReason = ""
		}
		if lastReply != "" {
			r := []rune(strings.Join(strings.Fields(lastReply), " "))
			if len(r) > 160 {
				m.LastSummary = string(r[:160]) + "…"
			} else {
				m.LastSummary = string(r)
			}
		}
	})
}

func bytesEqualSHA(data []byte, hexSHA string) bool {
	if hexSHA == "" {
		return false
	}
	return strings.EqualFold(memory.ContentHash(string(data)), hexSHA)
}

func extractServerWaitOnUser(reply string) string {
	idx := strings.LastIndex(reply, "[WAIT_ON_USER:")
	if idx < 0 {
		return ""
	}
	rest := reply[idx+len("[WAIT_ON_USER:"):]
	end := strings.Index(rest, "]")
	if end < 0 {
		return strings.TrimSpace(rest)
	}
	return strings.TrimSpace(rest[:end])
}
