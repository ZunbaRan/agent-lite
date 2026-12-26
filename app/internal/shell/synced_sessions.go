package shell

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/control"
	"agentlite/internal/exec"
	"agentlite/internal/hybrid/remote"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
	"agentlite/internal/theme"
)

// Synced sessions in the desktop app.
//
// A session is Local Only unless the user picks a synced mode for it before
// its first message, or promotes it later. The record of a synced session has
// Home "server"; its agent runs on the team server and its backend here is a
// remote.Backend. Threads created on another device appear as stubs. Main is
// always local. With no server connected nothing here renders or runs.

// syncedState is the Shell's synced-session state. hooks is guarded by mu; the
// rest belongs to the UI thread.
type syncedState struct {
	mu    sync.Mutex
	hooks control.DeviceHooks

	names    map[string]string    // device ID -> name
	fresh    map[string]time.Time // threads created here a moment ago
	deleting map[string]bool      // threads whose deletion is under way

	menuFor string // session whose scope menu is open
	full    bool   // promote the whole transcript
	busy    bool
	err     string
	devices []control.ServerDevice // the user's devices, for the rebind menu
}

// SetDeviceHooks tells the Shell how this program runs device tools for
// synced threads. Call it before InitTeamClient.
func (s *Shell) SetDeviceHooks(h control.DeviceHooks) {
	s.synced.mu.Lock()
	s.synced.hooks = h
	s.synced.mu.Unlock()
}

func (s *Shell) deviceHooks() control.DeviceHooks {
	get := func() control.DeviceHooks {
		s.synced.mu.Lock()
		defer s.synced.mu.Unlock()
		return s.synced.hooks
	}
	return control.DeviceHooks{
		CallMCP: func(ctx context.Context, b exec.Binding, tool string, args map[string]any) (string, bool, error) {
			if fn := get().CallMCP; fn != nil {
				return fn(ctx, b, tool, args)
			}
			return "", true, exec.ErrNoSuchTool
		},
		BeforeToolCall: func(b exec.Binding, tool string, args map[string]any) (bool, string) {
			if fn := get().BeforeToolCall; fn != nil {
				return fn(b, tool, args)
			}
			return false, ""
		},
		PersonalAdditions: func(kind string) string {
			if fn := get().PersonalAdditions; fn != nil {
				return fn(kind)
			}
			return ""
		},
		OnThreads: func(list []control.ThreadInfo) {
			s.onMain(func() { s.mergeSyncedThreads(list) })
		},
	}
}

func isSyncedRec(rec *SessionRecord) bool { return rec != nil && rec.Home == control.HomeServer }

// SessionIDForThread returns the session that shows a synced thread, or the
// thread's own ID when none does.
func (s *Shell) SessionIDForThread(threadID string) string {
	for i := range s.sess.records {
		if r := &s.sess.records[i]; isSyncedRec(r) && r.ServerID == threadID {
			return r.ID
		}
	}
	return threadID
}

// connectedDevice returns the TeamDevice while a server is connected. It
// never creates one, so an app that does not use a server stays as it was.
func (s *Shell) connectedDevice() *control.TeamDevice {
	s.team.mu.Lock()
	dev := s.team.dev
	s.team.mu.Unlock()
	if dev == nil {
		return nil
	}
	if t := dev.Projects(); t == nil || !t.Connected() {
		return nil
	}
	return dev
}

// ---------- Records ----------

func applySummary(rec *SessionRecord, sum control.SessionSummary) {
	rec.Title, rec.UpdatedAt, rec.WorkDir = sum.Title, sum.UpdatedAt, sum.WorkDir
	rec.Project, rec.MountedProjects = sum.Project, sum.MountedProjects
	rec.Home, rec.SyncMode, rec.ServerID, rec.BoundDevice = sum.Home, sum.SyncMode, sum.ServerID, sum.BoundDevice
	rec.AnchorProject, rec.PromptLayout, rec.PrefixRev = sum.AnchorProject, sum.PromptLayout, sum.PrefixRev
	rec.ForkedFrom, rec.ForkedFromTitle = sum.ForkedFrom, sum.ForkedFromTitle
}

// StripPersonalRunnerOnFork detaches a forked or cloned session from the
// device its source ran on. A fork belongs to whoever made it: its tools must
// never tunnel to another person's Mac. A synced fork goes on as a server-only
// session, any other one as Local Only.
func StripPersonalRunnerOnFork(rec *SessionRecord) {
	if rec == nil {
		return
	}
	rec.BoundDevice = ""
	if rec.SyncMode == control.SyncModeDevice {
		rec.SyncMode = ""
		if rec.Home == control.HomeServer {
			rec.SyncMode = control.SyncModeServer
		}
	}
}

func recordFromStub(sum control.SessionSummary) SessionRecord {
	rec := SessionRecord{
		ID: sum.ID, Kind: sum.Kind, MsgCount: sum.MsgCount, Model: sum.Model, Thinking: sum.Thinking, CreatedAt: sum.CreatedAt,
	}
	applySummary(&rec, sum)
	return rec
}

// applyThread copies what the server says about a thread onto its record and
// reports whether that changed it.
func (s *Shell) applyThread(rec *SessionRecord, t control.ThreadInfo) bool {
	if t.BoundDevice != "" && t.DeviceName != "" {
		if s.synced.names == nil {
			s.synced.names = map[string]string{}
		}
		s.synced.names[t.BoundDevice] = t.DeviceName
	}
	before := sessionSummaryFromRecord(*rec)
	after := sessionSummaryFromRecord(*rec)
	control.ApplyThreadInfo(&after, t)
	if t.ForkedFrom != "" && t.BoundDevice != "" && t.DeviceName == "" {
		// The server names a thread's device when it is one of the user's
		// own. A fork bound to any other one keeps its source's runner.
		fork := *rec
		applySummary(&fork, after)
		StripPersonalRunnerOnFork(&fork)
		after = sessionSummaryFromRecord(fork)
	}
	if reflect.DeepEqual(before, after) {
		return false
	}
	applySummary(rec, after)
	return true
}

func (s *Shell) markFresh(threadID string) {
	if s.synced.fresh == nil {
		s.synced.fresh = map[string]time.Time{}
	}
	s.synced.fresh[threadID] = time.Now()
}

// mergeSyncedThreads brings the synced records in line with the server's
// list. nil means that this device left its server. Local Only sessions are
// never touched.
func (s *Shell) mergeSyncedThreads(list []control.ThreadInfo) {
	changed := false
	for _, t := range list {
		if s.synced.deleting[t.ID] {
			continue
		}
		i := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return isSyncedRec(&r) && r.ServerID == t.ID })
		if i < 0 {
			s.sess.records = append(s.sess.records, recordFromStub(control.StubSummary(t)))
			i = len(s.sess.records) - 1
			changed = true
		}
		if s.applyThread(&s.sess.records[i], t) {
			changed = true
		}
	}
	var gone []string
	for i := range s.sess.records {
		r := &s.sess.records[i]
		if !isSyncedRec(r) || slices.ContainsFunc(list, func(t control.ThreadInfo) bool { return t.ID == r.ServerID }) {
			continue
		}
		if r.ServerID == "" {
			if r.RelationKind == RelProjectThread || project.TeamProjectID(r.Project) {
				continue // it was sent to the server on purpose: never run it here
			}
			if list == nil { // chosen but never sent: it is a local session again
				s.resetScope(r, "")
				changed = true
			}
			continue
		}
		if list == nil || time.Since(s.synced.fresh[r.ServerID]) > control.StubGrace {
			gone = append(gone, r.ID)
		}
	}
	for _, id := range gone {
		s.dropSyncedRecord(id)
		changed = true
	}
	if changed {
		s.saveSessions()
	}
}

// dropSyncedRecord forgets a thread that was deleted elsewhere.
func (s *Shell) dropSyncedRecord(id string) {
	s.closeSessionRuntime(id)
	if s.sess.activeID == id {
		s.switchSession(mainSessionID)
	}
	s.sess.records = slices.DeleteFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == id })
	delete(s.sess.cache, id)
}

// linkRecord connects a session to the thread that was just created for it.
func (s *Shell) linkRecord(sessionID string, t control.ThreadInfo) {
	s.markFresh(t.ID)
	// The link may already have announced the thread as somebody else's stub.
	s.sess.records = slices.DeleteFunc(s.sess.records, func(r SessionRecord) bool {
		return isSyncedRec(&r) && r.ServerID == t.ID && r.ID != sessionID && r.ID != s.sess.activeID
	})
	if rec := s.sessionByID(sessionID); rec != nil {
		s.applyThread(rec, t)
	}
	s.saveSessions()
	s.invalidate()
}

// adoptThread adds the record of a thread created by this device and, with
// open, shows it.
func (s *Shell) adoptThread(t control.ThreadInfo, open bool) control.SessionSummary {
	s.markFresh(t.ID)
	i := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return isSyncedRec(&r) && r.ServerID == t.ID })
	if i < 0 {
		s.sess.records = append(s.sess.records, recordFromStub(control.StubSummary(t)))
		i = len(s.sess.records) - 1
	}
	s.applyThread(&s.sess.records[i], t)
	sum := sessionSummaryFromRecord(s.sess.records[i])
	s.saveSessions()
	if open {
		s.switchSession(sum.ID)
	}
	s.invalidate()
	return sum
}

// deleteSyncedThread deletes the thread of a record that is being removed.
func (s *Shell) deleteSyncedThread(threadID string) {
	dev := s.connectedDevice()
	if threadID == "" || dev == nil {
		return
	}
	if s.synced.deleting == nil {
		s.synced.deleting = map[string]bool{}
	}
	s.synced.deleting[threadID] = true
	go func() {
		ctx, cancel := teamCtx(30 * time.Second)
		defer cancel()
		err := dev.DeleteThread(ctx, threadID)
		var list []control.ThreadInfo
		if err != nil {
			list, _ = dev.ListThreads(ctx)
		}
		s.onMain(func() {
			delete(s.synced.deleting, threadID)
			if err == nil {
				return
			}
			s.consoleToast(s.tr("服务器上的会话未能删除：", "The session was not deleted on the server: ") + s.teamErrText(err))
			if list != nil {
				s.mergeSyncedThreads(list) // it is still there: show it again
			}
		})
	}()
}

// pushSyncedTitle tells the server about a rename.
func (s *Shell) pushSyncedTitle(rec *SessionRecord) {
	dev := s.connectedDevice()
	if !isSyncedRec(rec) || rec.ServerID == "" || dev == nil {
		return
	}
	id, title := rec.ServerID, rec.Title
	go func() {
		ctx, cancel := teamCtx(30 * time.Second)
		defer cancel()
		if _, err := dev.RenameThread(ctx, id, title); err != nil {
			s.onMain(func() { s.consoleToast(s.teamErrText(err)) })
		}
	}()
}

// ---------- Runtime ----------

// onUI is runOnUI for a goroutine that must not outlive ctx: closing a
// backend on the UI thread waits for its goroutines.
func (s *Shell) onUI(ctx context.Context, fn func()) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runOnUI(fn)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// syncedSpec describes a session to TeamDevice.StartThread and Promote.
func (s *Shell) syncedSpec(rec *SessionRecord, mode string) control.SyncedThreadSpec {
	spec := control.SyncedThreadSpec{
		Kind: "side", Title: rec.Title, SyncMode: mode, Projects: control.SessionProjects(sessionSummaryFromRecord(*rec)),
	}
	if rec.Kind == "workbench" {
		spec.Kind = "workbench"
	}
	spec.Model, spec.Thinking = s.EffectiveSessionModelThinking(rec.ID)
	if mode == control.SyncModeDevice {
		spec.WorkDir = s.ActiveWorkDir(rec)
	}
	return spec
}

// syncedBackend returns the backend of a synced session. It never falls back
// on a local one: the user chose where this conversation lives.
func (s *Shell) syncedBackend(sessionID string) agent.Backend {
	s.teamProjects() // the workspace is attached before the device is used
	dev, _ := s.teamCore()
	rec := s.sessionByID(sessionID)
	threadID := rec.ServerID
	model, thinking := s.EffectiveSessionModelThinking(sessionID)

	s.sessRT.mu.Lock()
	if b, ok := s.sessRT.backends[sessionID]; ok {
		s.sessRT.mu.Unlock()
		return b
	}
	create := func(ctx context.Context) (string, error) {
		var spec control.SyncedThreadSpec
		found := false
		if err := s.onUI(ctx, func() {
			if r := s.sessionByID(sessionID); isSyncedRec(r) {
				spec, found = s.syncedSpec(r, r.SyncMode), true
			}
		}); err != nil {
			return "", err
		}
		if !found {
			return "", errors.New("the session is gone")
		}
		info, err := dev.StartThread(ctx, spec)
		if err != nil {
			return "", err
		}
		return info.ID, s.onUI(ctx, func() { s.linkRecord(sessionID, info) })
	}
	b := dev.OpenThread(threadID, create, func(msgs []agent.SessionMessage) { s.showSyncedHistory(sessionID, msgs) })
	if s.sessRT.backends == nil {
		s.sessRT.backends = map[string]agent.Backend{}
	}
	s.sessRT.backends[sessionID] = b
	s.sessRT.mu.Unlock()

	if model != "" || thinking != "" {
		_ = b.SetModel(model, thinking)
	}
	go s.pumpSessionEvents(sessionID, b)
	return b
}

// showSyncedHistory puts a thread's transcript above whatever the session
// shows already, which can only be messages that wait to be sent.
func (s *Shell) showSyncedHistory(sessionID string, msgs []agent.SessionMessage) {
	if len(msgs) == 0 {
		return
	}
	s.onMain(func() {
		if sessionID == s.activeSessID() {
			waiting := s.chat.msgs
			s.chat.msgs = nil
			s.hydrateRestoredMessages(msgs)
			s.chat.msgs = append(s.chat.msgs, waiting...)
			return
		}
		if s.sess.cache == nil {
			s.sess.cache = map[string]*cachedChatState{}
		}
		st := s.sess.cache[sessionID]
		if st == nil {
			st = &cachedChatState{}
			s.sess.cache[sessionID] = st
		}
		st.msgs = append(s.sessionMessagesToMsgs(msgs), st.msgs...)
	})
}

// startLocalSession starts the local runtime of a new session and gives it a
// transcript file.
func (s *Shell) startLocalSession(id, title string) {
	targetBackend := s.backendForSession(id)
	effModel, effThinking := s.EffectiveSessionModelThinking(id)
	if sc, ok := targetBackend.(agent.SessionController); ok {
		doneInit := s.beginSessionInit(id)
		go func() {
			mu := s.sessionLock(id)
			mu.Lock()
			defer mu.Unlock()
			defer doneInit()
			if f, err := sc.NewSessionFile(title); err == nil && f != "" {
				s.markSessionBackendBound(id, f)
				s.onMain(func() {
					// A synced mode may have been chosen in the meantime.
					if rec := s.sessionByID(id); rec != nil && !isSyncedRec(rec) {
						rec.SessionFile = f
						s.saveSessions()
					}
				})
			} else {
				s.markSessionBackendBound(id, "")
			}
			if effModel != "" || effThinking != "" {
				_ = s.applyBackendModelIfChanged(targetBackend, effModel, effThinking)
			}
		}()
	} else if s.backendFactory == nil && targetBackend != nil {
		go targetBackend.NewSession()
	}
}

// ---------- Scope of a session ----------

// sessionScope says where a session lives and what the user can do about it.
type sessionScope struct {
	Visible bool
	Mode    string // "" (Local Only) | control.SyncModeServer | control.SyncModeDevice
	Label   string
	Hint    string // why it cannot be changed
	Choose  bool   // before the first turn
	Promote bool   // Local Only with turns
	Rebind  bool   // synced, bound to a device
}

func (s *Shell) syncScopeLabel(mode string) string {
	switch mode {
	case control.SyncModeServer:
		return s.tr("同步（仅服务器）", "Synced (server only)")
	case control.SyncModeDevice:
		return s.tr("同步 + 此 Mac", "Synced + this Mac")
	}
	return s.tr("仅本机", "Local Only")
}

func (s *Shell) boundDeviceName(rec *SessionRecord) string {
	if name := s.synced.names[rec.BoundDevice]; name != "" {
		return name
	}
	return s.tr("设备", "device")
}

// sessionHasTurns reports whether anything was said in a session.
func (s *Shell) sessionHasTurns(rec *SessionRecord) bool {
	return rec.MsgCount > 0 || (rec.ID == s.activeSessID() && (s.chat.running || slices.ContainsFunc(s.chat.msgs, func(m *message) bool {
		return m != nil && m.role == roleUser
	})))
}

// scopeDevice returns the connected device for a session whose scope is shown.
// That is nil while no server is connected, and for bots, groups and child
// sessions, which are always local.
func (s *Shell) scopeDevice(rec *SessionRecord) *control.TeamDevice {
	if rec == nil || rec.RelationKind == "side_task" || rec.RelationKind == "delegated" || isClaudeProjectInternalRelation(rec.RelationKind) {
		return nil
	}
	if rec.ID != mainSessionID && rec.Kind != "side" && rec.Kind != "workbench" {
		return nil
	}
	return s.connectedDevice()
}

func (s *Shell) sessionScopeOf(rec *SessionRecord) sessionScope {
	dev := s.scopeDevice(rec)
	if dev == nil {
		return sessionScope{}
	}
	if rec.ID == mainSessionID {
		return sessionScope{Visible: true, Label: s.syncScopeLabel(""), Hint: s.tr("主聊天始终仅保存在本机", "Main Chat always stays on this Mac")}
	}
	sc := sessionScope{Visible: true}
	if isSyncedRec(rec) {
		sc.Mode = rec.SyncMode
	}
	sc.Label = s.syncScopeLabel(sc.Mode)
	switch {
	case isSyncedRec(rec) && rec.ServerID != "":
		if sc.Mode == control.SyncModeDevice {
			sc.Label = s.tr("同步 + ", "Synced + ") + s.boundDeviceName(rec)
			if rec.Kind == "workbench" {
				sc.Hint = s.tr("工作台固定在其设备上", "A workbench stays on its device")
			} else {
				sc.Rebind = true
			}
		}
	case rec.PromptLayout == promptlayer.LayoutP2Vault || dev.CheckSyncable(control.SessionProjects(sessionSummaryFromRecord(*rec))) != nil:
		sc.Hint = s.tr("保密项目的会话只能留在本机", "Sessions of a confidential project stay on this Mac")
	case s.sessionHasTurns(rec):
		sc.Promote = !isSyncedRec(rec)
	default:
		sc.Choose = true
	}
	return sc
}

// sessionBadge is the session list's short form of the scope, "" while no
// server is connected.
func (s *Shell) sessionBadge(rec *SessionRecord) string {
	if s.scopeDevice(rec) == nil {
		return ""
	}
	if !isSyncedRec(rec) {
		return s.tr("仅本机", "Local Only")
	}
	badge := s.tr("已同步", "Synced")
	if rec.SyncMode == control.SyncModeDevice && rec.BoundDevice != "" {
		badge += " · " + s.boundDeviceName(rec)
	}
	return badge
}

// resetScope changes the mode of a session nothing was said in yet, and drops
// the runtime that was prepared for the old mode.
func (s *Shell) resetScope(rec *SessionRecord, mode string) {
	s.closeSessionRuntime(rec.ID)
	rec.SessionFile, rec.SyncMode = "", mode
	rec.Home = ""
	if mode != "" {
		rec.Home = control.HomeServer
	}
	id, title := rec.ID, rec.Title
	if mode == "" {
		s.startLocalSession(id, title)
	} else {
		s.backendForSession(id) // the thread itself is created by the first message
	}
}

// setSessionScope applies the user's choice in the scope pill.
func (s *Shell) setSessionScope(id, mode string) error {
	rec := s.sessionByID(id)
	if rec == nil {
		return control.ErrNotFound("session not found: " + id)
	}
	sc := s.sessionScopeOf(rec)
	if !sc.Choose {
		if sc.Hint != "" {
			return errors.New(sc.Hint)
		}
		return errors.New(s.tr("会话开始后不能再更改位置", "Where a session lives is chosen before its first message"))
	}
	if mode != "" && mode != control.SyncModeServer && mode != control.SyncModeDevice {
		return control.ErrInvalidArg("unknown sync mode " + mode)
	}
	if mode != sc.Mode {
		s.resetScope(rec, mode)
		s.saveSessions()
	}
	s.synced.menuFor, s.synced.err = "", ""
	s.invalidate()
	return nil
}

// ---------- Promote and rebind ----------

// promoteWork collects what a promotion needs on the UI thread and returns
// the part that talks to the server.
func (s *Shell) promoteWork(req control.PromoteSessionRequest) (func(ctx context.Context) (control.ThreadInfo, error), error) {
	rec := s.sessionByID(req.SessionID)
	if rec == nil {
		return nil, control.ErrNotFound("session not found: " + req.SessionID)
	}
	if isSyncedRec(rec) {
		return nil, control.ErrInvalidArg("this session is already synced")
	}
	if rec.Kind == "bot" || rec.Kind == "bot_group" {
		return nil, control.ErrInvalidArg("bot conversations stay on this device")
	}
	dev := s.connectedDevice()
	if dev == nil {
		return nil, control.ErrInvalidArg("no team server is connected")
	}
	read, _ := s.threadSource(rec.ID)
	src := control.PromoteSource{SyncedThreadSpec: s.syncedSpec(rec, req.SyncMode), SessionID: rec.ID, SessionFile: rec.SessionFile}
	return func(ctx context.Context) (control.ThreadInfo, error) {
		src.Messages = read().Messages
		return dev.Promote(ctx, req, src)
	}, nil
}

// syncedAct runs a menu action off the UI thread. done runs on it.
func (s *Shell) syncedAct(work func(ctx context.Context) (done func(), err error)) {
	if s.synced.busy {
		return
	}
	s.synced.busy, s.synced.err = true, ""
	s.invalidate()
	go func() {
		ctx, cancel := teamCtx(2 * time.Minute)
		defer cancel()
		done, err := work(ctx)
		s.onMain(func() {
			s.synced.busy = false
			if err != nil {
				s.synced.err = s.teamErrText(err)
			} else if done != nil {
				done()
			}
		})
	}()
}

func (s *Shell) promoteFromMenu(id, mode string) {
	work, err := s.promoteWork(control.PromoteSessionRequest{SessionID: id, Full: s.synced.full, SyncMode: mode})
	if err != nil {
		s.synced.err = s.teamErrText(err)
		s.invalidate()
		return
	}
	s.syncedAct(func(ctx context.Context) (func(), error) {
		info, err := work(ctx)
		return func() {
			s.synced.menuFor = ""
			s.adoptThread(info, s.activeSessID() == id)
			s.consoleToast(s.tr("已在服务器上继续；原会话仍保留在本机", "Continued on the server; the original session stays on this Mac"))
		}, err
	})
}

func (s *Shell) rebindFromMenu(threadID, deviceID string) {
	dev := s.connectedDevice()
	if dev == nil {
		return
	}
	s.syncedAct(func(ctx context.Context) (func(), error) {
		info, err := dev.RebindThread(ctx, threadID, deviceID)
		return func() {
			s.synced.menuFor = ""
			s.adoptThread(info, false)
		}, err
	})
}

func (s *Shell) toggleScopeMenu(rec *SessionRecord, sc sessionScope) {
	if rec == nil {
		return // deleted in the meantime
	}
	id := rec.ID
	s.synced.err = ""
	if s.synced.menuFor == id {
		s.synced.menuFor = ""
		s.invalidate()
		return
	}
	s.synced.menuFor, s.synced.full = id, false
	s.invalidate()
	dev := s.connectedDevice()
	if !sc.Rebind || dev == nil {
		return
	}
	self := dev.DeviceIdentity()
	s.syncedAct(func(ctx context.Context) (func(), error) {
		all, err := dev.ServerListDevices(ctx)
		all = slices.DeleteFunc(all, func(d control.ServerDevice) bool { return d.Revoked || d.UID != self.UID })
		return func() { s.synced.devices = all }, err
	})
}

// renderScopePill draws the scope pill above the composer, and its menu.
func (s *Shell) renderScopePill() {
	rec := s.activeSession()
	sc := s.sessionScopeOf(rec)
	if !sc.Visible {
		return
	}
	id := rec.ID
	canOpen := sc.Choose || sc.Promote || sc.Rebind
	ui.Column().Key("c-scope").Style(style.Gap(6), style.Width(style.Fill), style.NoShrink(true)).Children(func() {
		ui.Row().Key("c-scope-row").Style(style.Gap(6), style.Align(style.Center), style.Padding(0, 2)).Children(func() {
			switch {
			case sc.Choose:
				s.consoleQuietBtn("c-scope-pill", sc.Label, func() { s.toggleScopeMenu(s.sessionByID(id), sc) }).
					Label(s.tr("会话位置：", "Where this session lives: ") + sc.Label)
			default:
				s.consolePill(sc.Label, theme.SurfaceContainer, theme.Ink2)
			}
			if sc.Promote {
				s.consoleGhostBtn("c-scope-promote", s.tr("同步到服务器…", "Sync to server…"), func() { s.toggleScopeMenu(s.sessionByID(id), sc) })
			}
			if sc.Rebind {
				s.consoleGhostBtn("c-scope-rebind", s.tr("换绑设备", "Change device"), func() { s.toggleScopeMenu(s.sessionByID(id), sc) })
			}
			if sc.Hint != "" {
				ui.Text(sc.Hint).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
		})
		if s.synced.menuFor != id || !canOpen {
			return
		}
		ui.Column().Key("c-scope-menu").Style(
			style.Gap(8), style.Padding(10, 12), style.Radius(14), style.Background(theme.SurfaceLow),
		).Children(func() {
			switch {
			case sc.Choose:
				s.scopeText(s.tr("默认仅本机。同步的会话由团队服务器运行，只有你能看到。", "Local Only is the default. A synced session runs on the team server; only you can see it."))
				ui.Row().Key("c-scope-opts").Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, mode := range []string{"", control.SyncModeServer, control.SyncModeDevice} {
						mode := mode
						pick := func() {
							if err := s.setSessionScope(id, mode); err != nil {
								s.synced.err = err.Error()
								s.invalidate()
							}
						}
						if mode == sc.Mode {
							s.consoleTintedBtn("c-scope-opt-"+mode, s.syncScopeLabel(mode), pick)
						} else {
							s.consoleQuietBtn("c-scope-opt-"+mode, s.syncScopeLabel(mode), pick)
						}
					}
				})
			case sc.Promote:
				what := s.tr("将发送：交接摘要", "Will send: a handoff brief")
				other := s.tr("改为发送完整对话", "Send the full transcript instead")
				if s.synced.full {
					what = s.tr("将发送：完整对话", "Will send: the full transcript")
					other = s.tr("改为只发送交接摘要", "Send only a handoff brief")
				}
				s.scopeText(what)
				ui.Row().Key("c-scope-opts").Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, mode := range []string{control.SyncModeServer, control.SyncModeDevice} {
						mode := mode
						s.consoleQuietBtn("c-scope-up-"+mode, s.syncScopeLabel(mode), func() { s.promoteFromMenu(id, mode) })
					}
					s.consoleGhostBtn("c-scope-full", other, func() {
						s.synced.full = !s.synced.full
						s.invalidate()
					})
				})
			case sc.Rebind:
				s.scopeText(s.tr("选择运行此会话工具的设备：", "Choose the device that runs this session's tools:"))
				thread, bound := rec.ServerID, rec.BoundDevice
				ui.Row().Key("c-scope-opts").Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for _, d := range s.synced.devices {
						d := d
						name := d.Name
						if d.Current {
							name += s.tr("（此 Mac）", " (this Mac)")
						}
						if d.DeviceID == bound {
							s.consoleTintedBtn("c-scope-dev-"+d.DeviceID, name, func() {})
							continue
						}
						s.consoleQuietBtn("c-scope-dev-"+d.DeviceID, name, func() { s.rebindFromMenu(thread, d.DeviceID) })
					}
				})
			}
			if s.synced.busy {
				s.scopeText(s.tr("请稍候…", "Working…"))
			}
			if s.synced.err != "" {
				ui.Text(s.synced.err).Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
			}
		})
	})
}

func (s *Shell) scopeText(t string) {
	ui.Text(t).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
}

// renderSessionBadge draws the badge of a session list row.
func (s *Shell) renderSessionBadge(rec *SessionRecord) {
	badge := s.sessionBadge(rec)
	if badge == "" {
		return
	}
	ui.Text(strings.TrimSpace(badge)).Key("c-sync-badge-"+rec.ID).Style(
		style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true), style.NoShrink(true), style.MaxWidth(110),
	)
}

// ---------- control.TeamBackend ----------

func (b *ControlBridge) PromoteSession(ctx context.Context, req control.PromoteSessionRequest) (control.SessionSummary, error) {
	b.teamDevice() // attach the workspace before the UI thread is taken
	var work func(ctx context.Context) (control.ThreadInfo, error)
	var err error
	b.s.runOnUI(func() {
		if req.SessionID = b.resolveSessionIDLocked(req.SessionID); req.SessionID == "" {
			req.SessionID = b.s.activeSessID()
		}
		work, err = b.s.promoteWork(req)
	})
	if err != nil {
		return control.SessionSummary{}, err
	}
	info, err := work(ctx)
	if err != nil {
		return control.SessionSummary{}, err
	}
	var out control.SessionSummary
	b.s.runOnUI(func() { out = b.s.adoptThread(info, false) })
	return out, nil
}

func (b *ControlBridge) RebindSessionDevice(ctx context.Context, sessionID, deviceID string) (control.SessionSummary, error) {
	dev := b.teamDevice()
	threadID := strings.TrimSpace(sessionID)
	var err error
	b.s.runOnUI(func() {
		rec := b.s.sessionByID(b.resolveSessionIDLocked(b.s.SessionIDForThread(threadID)))
		switch {
		case threadID == "":
			err = control.ErrInvalidArg("session id is required")
		case rec != nil && (!isSyncedRec(rec) || rec.ServerID == ""):
			err = control.ErrInvalidArg("a Local Only session has no bound device")
		case rec != nil:
			threadID = rec.ServerID
		}
	})
	if err != nil {
		return control.SessionSummary{}, err
	}
	info, err := dev.RebindThread(ctx, threadID, deviceID)
	if err != nil {
		return control.SessionSummary{}, err
	}
	var out control.SessionSummary
	b.s.runOnUI(func() { out = b.s.adoptThread(info, false) })
	return out, nil
}

// newSyncedSession creates a synced session right away and shows it.
func (b *ControlBridge) newSyncedSession(ctx context.Context, kind string, req control.NewSessionRequest) (control.SessionSummary, error) {
	spec := control.SyncedThreadSpec{Kind: kind, Title: req.Title, SyncMode: req.SyncMode, WorkDir: req.WorkDir, Device: req.BoundDevice}
	for _, p := range []string{req.AnchorProject, req.Project} {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(spec.Projects, p) {
			spec.Projects = append(spec.Projects, p)
		}
	}
	info, err := b.teamDevice().StartThread(ctx, spec)
	if err != nil {
		return control.SessionSummary{}, err
	}
	var out control.SessionSummary
	b.s.runOnUI(func() { out = b.s.adoptThread(info, true) })
	return out, nil
}

// syncedMessages reads the transcript of a synced session this app has not
// opened yet. ok is false for every other session.
func (b *ControlBridge) syncedMessages(ctx context.Context, id string, limit int) (resp control.SessionMessagesResponse, ok bool, err error) {
	threadID := ""
	b.s.runOnUI(func() {
		if id = strings.TrimSpace(id); id == "" {
			return
		}
		id = b.resolveSessionIDLocked(b.s.SessionIDForThread(id))
		if rec := b.s.sessionByID(id); isSyncedRec(rec) && id != b.s.activeSessID() && b.s.sess.cache[id] == nil {
			threadID = rec.ServerID
		}
	})
	if threadID == "" {
		return resp, false, nil
	}
	msgs, _, err := remote.LoadHistory(ctx, b.teamDevice().ThreadAPI(), threadID)
	if err != nil {
		return resp, true, err
	}
	resp = control.SessionMessagesResponse{SessionID: id, Messages: control.MessageSummaries(msgs, limit)}
	return resp, true, nil
}
