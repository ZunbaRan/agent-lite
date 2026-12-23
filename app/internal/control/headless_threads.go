package control

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/exec"
	"agentlite/internal/hybrid/remote"
)

func jsonString(raw, key string) string {
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

// headlessDeviceHooks makes this process an executor for the synced threads
// bound to this device, and keeps sessions.json in step with the server.
func (h *Headless) headlessDeviceHooks() DeviceHooks {
	hooks := DeviceHooks{
		CallMCP: func(ctx context.Context, b exec.Binding, tool string, args map[string]any) (string, bool, error) {
			select {
			case <-h.ready: // the link may be up before NewHeadless returns
			case <-ctx.Done():
				return "", true, ctx.Err()
			}
			core, studio, _ := h.mcpSrv.SessionServersForKind(b.ThreadID, b.Kind, b.Cwd)
			return exec.CallServerTool(ctx, []*gomcp.Server{core, studio}, tool, args)
		},
		OnThreads: h.mergeThreadStubs,
	}
	if h.toolGuard != nil {
		hooks.BeforeToolCall = func(b exec.Binding, tool string, args map[string]any) (bool, string) {
			return h.toolGuard(b.ThreadID, b.Cwd, tool, args)
		}
	}
	return hooks
}

func isSynced(rec SessionSummary) bool { return rec.Home == HomeServer }

// mergeThreadStubs updates the synced entries of sessions.json from the
// server's list. Local Only sessions are never touched.
func (h *Headless) mergeThreadStubs(list []ThreadInfo) {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	before, _ := json.Marshal(disk)
	for _, t := range list {
		i := slices.IndexFunc(disk.Sessions, func(r SessionSummary) bool { return isSynced(r) && r.ServerID == t.ID })
		if i < 0 {
			disk.Sessions = append(disk.Sessions, StubSummary(t))
			continue
		}
		ApplyThreadInfo(&disk.Sessions[i], t)
	}
	disk.Sessions = slices.DeleteFunc(disk.Sessions, func(r SessionSummary) bool {
		if !isSynced(r) || slices.ContainsFunc(list, func(t ThreadInfo) bool { return t.ID == r.ServerID }) {
			return false
		}
		return list == nil || time.Since(r.CreatedAt) > StubGrace
	})
	if !slices.ContainsFunc(disk.Sessions, func(r SessionSummary) bool { return r.ID == disk.ActiveID }) {
		disk.ActiveID = "main"
	}
	if after, _ := json.Marshal(disk); string(after) != string(before) {
		_ = h.saveSessionsLocked(disk)
	}
}

// refreshThreadStubs brings the list up to date for a caller that is about to
// read it. An unreachable server leaves it as it was.
func (h *Headless) refreshThreadStubs(ctx context.Context) {
	if !h.team.loadServerClient().Connected() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if list, err := h.team.ListThreads(ctx); err == nil {
		if list == nil {
			list = []ThreadInfo{}
		}
		h.mergeThreadStubs(list)
	}
}

// addStub stores the entry of a thread that was just created and makes it the
// active session.
func (h *Headless) addStub(info ThreadInfo, extra func(rec *SessionSummary)) (SessionSummary, error) {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	i := slices.IndexFunc(disk.Sessions, func(r SessionSummary) bool { return isSynced(r) && r.ServerID == info.ID })
	if i < 0 { // else the link was faster
		disk.Sessions = append(disk.Sessions, StubSummary(info))
		i = len(disk.Sessions) - 1
	}
	if extra != nil {
		extra(&disk.Sessions[i])
	}
	disk.ActiveID = disk.Sessions[i].ID
	if err := h.saveSessionsLocked(disk); err != nil {
		return SessionSummary{}, ErrInternal(err.Error())
	}
	return disk.Sessions[i], nil
}

func (h *Headless) newSyncedSession(ctx context.Context, req NewSessionRequest) (SessionSummary, error) {
	var projects []string
	for _, p := range []string{req.AnchorProject, req.Project} {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(projects, p) {
			projects = append(projects, p)
		}
	}
	info, err := h.team.StartThread(ctx, SyncedThreadSpec{
		Kind: req.Kind, Title: req.Title, SyncMode: req.SyncMode, Projects: projects, WorkDir: req.WorkDir, Device: req.BoundDevice,
	})
	if err != nil {
		return SessionSummary{}, err
	}
	return h.addStub(info, nil)
}

func (h *Headless) sessionRecord(id string) (SessionSummary, error) {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	if id = strings.TrimSpace(id); id == "" {
		id = disk.ActiveID
	}
	for _, r := range disk.Sessions {
		if r.ID == id || (isSynced(r) && r.ServerID == id) {
			return r, nil
		}
	}
	return SessionSummary{}, ErrNotFound("session not found: " + id)
}

// PromoteSession continues a Local Only session as a synced one. The session
// itself stays on this device, unchanged.
func (h *Headless) PromoteSession(ctx context.Context, req PromoteSessionRequest) (SessionSummary, error) {
	rec, err := h.sessionRecord(req.SessionID)
	if err != nil {
		return SessionSummary{}, err
	}
	if isSynced(rec) {
		return SessionSummary{}, ErrInvalidArg("this session is already synced")
	}
	kind := rec.Kind
	if kind != "workbench" {
		kind = "side"
	}
	info, err := h.team.Promote(ctx, req, PromoteSource{
		SyncedThreadSpec: SyncedThreadSpec{
			Kind: kind, Title: rec.Title, Projects: SessionProjects(rec), WorkDir: rec.WorkDir, Model: rec.Model, Thinking: rec.Thinking,
		},
		SessionID: rec.ID, SessionFile: rec.SessionFile, Messages: h.threadMessages(rec),
	})
	if err != nil {
		return SessionSummary{}, err
	}
	return h.addStub(info, func(s *SessionSummary) { s.MsgCount = 1 })
}

// RebindSessionDevice binds a synced session to a device.
func (h *Headless) RebindSessionDevice(ctx context.Context, sessionID, deviceID string) (SessionSummary, error) {
	threadID := strings.TrimSpace(sessionID)
	rec, err := h.sessionRecord(sessionID)
	switch {
	case err == nil && !isSynced(rec):
		return SessionSummary{}, ErrInvalidArg("a Local Only session has no bound device")
	case err == nil:
		threadID = rec.ServerID
	}
	info, err := h.team.RebindThread(ctx, threadID, deviceID)
	if err != nil {
		return SessionSummary{}, err
	}
	return h.addStub(info, func(s *SessionSummary) { ApplyThreadInfo(s, info) })
}

func (h *Headless) DeviceExecutorStatus(ctx context.Context) (DeviceExecutorStatusResponse, error) {
	return h.team.DeviceExecutorStatus(ctx)
}

func (h *Headless) ListProjectAutomations(ctx context.Context, projectID string) ([]apps.ScheduledTask, error) {
	return h.team.ListProjectAutomations(ctx, projectID)
}

func (h *Headless) SaveProjectAutomation(ctx context.Context, projectID string, req ProjectAutomationRequest) (apps.ScheduledTask, error) {
	return h.team.SaveProjectAutomation(ctx, projectID, req)
}

func (h *Headless) DeleteProjectAutomation(ctx context.Context, projectID, id string) (DeleteResponse, error) {
	return h.team.DeleteProjectAutomation(ctx, projectID, id)
}

// remoteBackendLocked returns the backend of a synced session. h.mu is held.
func (h *Headless) remoteBackendLocked(rec SessionSummary) (agent.Backend, error) {
	if rec.ServerID == "" {
		return nil, ErrInvalidArg("this session has no thread on the team server")
	}
	if h.sessBackends == nil {
		h.sessBackends = map[string]agent.Backend{}
	}
	if b := h.sessBackends[rec.ID]; b != nil {
		return b, nil
	}
	b := h.team.OpenThread(rec.ServerID, nil, nil)
	h.sessBackends[rec.ID] = b
	return b, nil
}

// remoteMessages reads a synced session's transcript from the server.
func (h *Headless) remoteMessages(ctx context.Context, rec SessionSummary) ([]agent.SessionMessage, error) {
	msgs, _, err := remote.LoadHistory(ctx, h.team.ThreadAPI(), rec.ServerID)
	return msgs, err
}

// MessageSummaries lists messages the way SessionMessages answers. limit > 0
// keeps the last ones.
func MessageSummaries(msgs []agent.SessionMessage, limit int) []ChatMessageSummary {
	out := make([]ChatMessageSummary, 0, len(msgs))
	for i, m := range msgs {
		out = append(out, ChatMessageSummary{
			ID: i + 1, EntryID: m.EntryID, Role: m.Role, Text: m.Text,
			CreatedAt: time.UnixMilli(m.Timestamp), ElapsedMs: m.ElapsedMs,
		})
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// deleteSyncedSession deletes the thread behind a synced session.
func (h *Headless) deleteSyncedSession(ctx context.Context, rec SessionSummary) error {
	if rec.ServerID == "" {
		return nil
	}
	if err := h.team.DeleteThread(ctx, rec.ServerID); err != nil {
		return err
	}
	h.mu.Lock()
	b := h.sessBackends[rec.ID]
	delete(h.sessBackends, rec.ID)
	h.mu.Unlock()
	if b != nil {
		_ = b.Close()
	}
	return nil
}

var errSyncedCompact = errors.New("a synced session is compacted by the team server")

// drainEvents drops what happened in a thread before the message that is
// about to be sent.
func drainEvents(b agent.Backend) {
	for {
		select {
		case _, ok := <-b.Events():
			if !ok {
				return
			}
		default:
			return
		}
	}
}
