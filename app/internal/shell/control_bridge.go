package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/botcoord"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/card"
	"agentlite/internal/control"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
)

// Cross-boundary optional interfaces implemented by peer engineers:
//   - unify-surfaces-eng (surfaces.go & setting_items.go)
//   - unify-l2-l3-eng (unified_state.go)
// Using interface assertions guarantees standalone compilation AND instant live
// parity automatically when all files are present.

type liveSurfaceController interface {
	TearOutSurface(id string) (*fragment, error)
	DockSurfaceToBoard(id string) error
	SurfaceCatalogJSON() []byte
	ActiveSurfacesJSON() []byte
	SettingsSnapshotJSON() []byte
	GetSettingJSON(id string) ([]byte, bool)
	SetSettingAnyJSON(id string, value any) ([]byte, error)
}

type liveModeController interface {
	ActiveMode() string
	SwitchMode(mode, source string) error
	DraftText(sessID string) string
	SetDraftText(sessID, text string)
}

// ControlBridge adapts a live *Shell to control.Backend for Unix socket IPC.
type ControlBridge struct {
	s        *Shell
	dataDir  string
	sockPath string
}

// NewControlBridge wraps s as a live control.Backend.
func NewControlBridge(s *Shell, dataDir, sockPath string) *ControlBridge {
	// The team routes (team_server_bridge.go) and Settings -> Team keep
	// server_client.json in the same data directory the socket reports.
	s.SetTeamDataDir(dataDir)
	return &ControlBridge{s: s, dataDir: dataDir, sockPath: sockPath}
}

func currentGoroutineID() int64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	const prefix = "goroutine "
	if n <= len(prefix) {
		return 0
	}
	var id int64
	for i := len(prefix); i < n; i++ {
		c := buf[i]
		if c < '0' || c > '9' {
			break
		}
		id = id*10 + int64(c-'0')
	}
	return id
}

// runOnUI executes fn synchronously on the UI thread when windows are live,
// or under s.testMu when running headless (s.panel == nil) so it never deadlocks.
// Re-entering runOnUI from the active UI goroutine (or active testMu owner) runs
// fn inline immediately so nested callers can never deadlock the main thread.
func (s *Shell) runOnUI(fn func()) {
	gid := currentGoroutineID()
	if s.panel == nil {
		if gid != 0 && s.testUIGID.Load() == gid {
			fn()
			return
		}
		s.testMu.Lock()
		s.testUIGID.Store(gid)
		defer func() {
			s.testUIGID.Store(0)
			s.testMu.Unlock()
		}()
		fn()
		return
	}
	if gid != 0 && s.uiGID.Load() == gid {
		fn()
		return
	}
	done := make(chan struct{})
	s.panel.Update(func() {
		if innerGID := currentGoroutineID(); innerGID != 0 {
			s.uiGID.Store(innerGID)
		}
		defer close(done)
		fn()
		// s.panel.Update only triggers contentChanged() on s.panel; explicitly
		// pump s.console.win so an open (even unfocused) Console repaints immediately.
		if s.console.win != nil && s.console.win.IsVisible() {
			s.console.win.Update(func() {})
		}
	})
	<-done
}

func (b *ControlBridge) workspaceDir() string {
	if b.s.mem != nil {
		return b.s.mem.Root()
	}
	if b.dataDir != "" {
		return filepath.Join(b.dataDir, "workspace")
	}
	return memory.DefaultWorkspaceDir()
}

func (b *ControlBridge) currentModeLocked() string {
	if mc, ok := any(b.s).(liveModeController); ok {
		if m := strings.TrimSpace(mc.ActiveMode()); m != "" {
			return m
		}
	}
	switch {
	case b.s.IsConsoleVisible():
		return "board"
	case b.s.liteVisible():
		return "lite"
	case b.s.panelShowing():
		return "chat"
	default:
		return "hidden"
	}
}

func (b *ControlBridge) activeSurfacesLocked() []control.SurfaceStatus {
	if sc, ok := any(b.s).(liveSurfaceController); ok {
		var out []control.SurfaceStatus
		if raw := sc.ActiveSurfacesJSON(); len(raw) > 0 && json.Unmarshal(raw, &out) == nil {
			return out
		}
	}
	var out []control.SurfaceStatus
	for _, f := range b.s.frags.open {
		if f == nil || !strings.HasPrefix(f.id, "surface:") {
			continue
		}
		sid := strings.TrimPrefix(f.id, "surface:")
		out = append(out, control.SurfaceStatus{
			ID:         sid,
			FragmentID: f.id,
			Instance:   f.inst,
			Kind:       inferSurfaceKind(sid),
			Title:      f.title(),
			TornOut:    true,
			Stowed:     f.stowed,
		})
	}
	return out
}

func (b *ControlBridge) openCardsLocked() []control.CardSummary {
	out := make([]control.CardSummary, 0, len(b.s.frags.open))
	for _, f := range b.s.frags.open {
		if f == nil {
			continue
		}
		var params map[string]string
		if len(f.params) > 0 {
			params = make(map[string]string, len(f.params))
			for k, v := range f.params {
				params[k] = v
			}
		}
		out = append(out, control.CardSummary{
			Instance: f.inst,
			ID:       f.id,
			Title:    f.title(),
			Stowed:   f.stowed,
			Params:   params,
		})
	}
	return out
}

func inferSurfaceKind(sid string) string {
	switch {
	case strings.HasPrefix(sid, "project:"):
		return "project"
	case strings.HasPrefix(sid, "settings:"):
		return "settings-category"
	case strings.HasPrefix(sid, "setting:"):
		return "setting-item"
	default:
		return "module"
	}
}

// ---------- Status & Mode ----------

func (b *ControlBridge) Status(ctx context.Context) (control.StatusResponse, error) {
	var resp control.StatusResponse
	b.s.runOnUI(func() {
		st := b.s.settings.get()
		u := b.s.sessionUsage()
		kvPct, hasKV := u.LastCacheHitRate()
		surfaces := b.activeSurfacesLocked()
		cards := b.openCardsLocked()
		dataDir := b.dataDir
		if dataDir == "" && b.s.dir != nil {
			dataDir = filepath.Dir(b.s.dir.Path())
		}
		resp = control.StatusResponse{
			Version:         control.AppVersion,
			PID:             os.Getpid(),
			DataDir:         dataDir,
			WorkspaceDir:    b.workspaceDir(),
			SocketPath:      b.sockPath,
			Mode:            b.currentModeLocked(),
			ActiveSessionID: b.s.activeSessID(),
			Running:         b.s.chat.running,
			Model:           st.Model,
			Thinking:        st.Thinking,
			Theme:           st.Theme,
			Language:        st.Language,
			HasKey:          b.s.hasKey,
			KVHitPct:        kvPct,
			HasKVHit:        hasKV,
			ContextTokens:   u.ContextTokens,
			ContextWindow:   u.ContextWindow,
			Usage:           control.UsageFromAgent(u),
			TornOutCount:    len(surfaces),
			OpenCardsCount:  len(cards),
			OpenSurfaces:    surfaces,
			OpenCards:       cards,
			MemoryStats:     control.CollectMemoryStats(b.s.mem),
		}
	})
	return resp, nil
}

func (b *ControlBridge) SetMode(ctx context.Context, req control.ModeRequest) (control.ModeResponse, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = "cli"
	}
	var resp control.ModeResponse
	var retErr error
	b.s.runOnUI(func() {
		prev := b.currentModeLocked()
		if mode == "hide" || mode == "hidden" {
			b.s.hideLite()
			b.s.hidePanel()
			b.s.HideConsole()
			resp = control.ModeResponse{Mode: "hidden", Previous: prev}
			return
		}
		if mc, ok := any(b.s).(liveModeController); ok {
			if err := mc.SwitchMode(mode, source); err != nil {
				retErr = control.ErrInvalidArg(err.Error())
				return
			}
			resp = control.ModeResponse{Mode: b.currentModeLocked(), Previous: prev}
			return
		}
		switch mode {
		case "lite":
			b.s.HideConsole()
			b.s.hidePanel()
			b.s.showLite(source)
			resp = control.ModeResponse{Mode: "lite", Previous: prev}
		case "chat", "panel":
			b.s.HideConsole()
			b.s.hideLite()
			b.s.showPanel(source)
			resp = control.ModeResponse{Mode: "chat", Previous: prev}
		case "board", "console":
			b.s.hideLite()
			b.s.hidePanel()
			b.s.ShowConsole(source)
			resp = control.ModeResponse{Mode: "board", Previous: prev}
		default:
			retErr = control.ErrInvalidArg("invalid mode: " + req.Mode + " (use lite|chat|board|hide)")
		}
	})
	return resp, retErr
}

// ---------- Surfaces ----------

func (b *ControlBridge) surfaceCatalogLocked() []control.SurfaceSpec {
	if sc, ok := any(b.s).(liveSurfaceController); ok {
		var cat []control.SurfaceSpec
		if raw := sc.SurfaceCatalogJSON(); len(raw) > 0 && json.Unmarshal(raw, &cat) == nil {
			return cat
		}
	}
	var projs []memory.ProjectMeta
	if b.s.mem != nil {
		projs = b.s.mem.ListProjects(false)
	}
	var srvs []sysmgr.MCPServer
	if b.s.mcpStore != nil {
		srvs, _ = b.s.mcpStore.List()
	}
	return control.CanonicalSurfaceCatalog(projs, srvs)
}

func (b *ControlBridge) ListSurfaces(ctx context.Context) (control.SurfacesResponse, error) {
	var resp control.SurfacesResponse
	b.s.runOnUI(func() {
		resp = control.SurfacesResponse{
			Catalog: b.surfaceCatalogLocked(),
			TornOut: b.activeSurfacesLocked(),
		}
	})
	return resp, nil
}

func (b *ControlBridge) TearOutSurface(ctx context.Context, id string) (control.SurfaceStatus, error) {
	canon := control.NormalizeSurfaceID(id)
	if canon == "" {
		return control.SurfaceStatus{}, control.ErrInvalidArg("surface id is required")
	}
	var resp control.SurfaceStatus
	var retErr error
	b.s.runOnUI(func() {
		if sc, ok := any(b.s).(liveSurfaceController); ok {
			f, err := sc.TearOutSurface(canon)
			if err != nil {
				retErr = control.ErrNotFound(err.Error())
				return
			}
			for _, st := range b.activeSurfacesLocked() {
				if st.ID == canon || (f != nil && st.FragmentID == f.id) {
					resp = st
					return
				}
			}
			if f != nil {
				resp = control.SurfaceStatus{
					ID:         strings.TrimPrefix(f.id, "surface:"),
					FragmentID: f.id,
					Instance:   f.inst,
					Kind:       inferSurfaceKind(canon),
					Title:      f.title(),
					TornOut:    true,
					Stowed:     f.stowed,
				}
			}
			return
		}
		// Fallback before unify-surfaces-eng lands.
		var matched *control.SurfaceSpec
		for _, sp := range b.surfaceCatalogLocked() {
			if sp.ID == canon {
				cp := sp
				matched = &cp
				break
			}
		}
		if matched == nil {
			retErr = control.ErrNotFound("unknown surface: " + id)
			return
		}
		fragID := "surface:" + matched.ID
		f := b.s.openFragment(fragID, map[string]string{"surface": matched.ID}, "cli")
		resp = control.SurfaceStatus{
			ID:         matched.ID,
			FragmentID: fragID,
			Instance:   f.inst,
			Kind:       matched.Kind,
			Title:      matched.Title,
			TornOut:    true,
			Stowed:     f.stowed,
		}
	})
	return resp, retErr
}

func (b *ControlBridge) DockSurface(ctx context.Context, id string) (control.SurfaceDockResponse, error) {
	canon := control.NormalizeSurfaceID(id)
	if canon == "" {
		return control.SurfaceDockResponse{}, control.ErrInvalidArg("surface id is required")
	}
	var resp control.SurfaceDockResponse
	var retErr error
	b.s.runOnUI(func() {
		boardView := ""
		for _, sp := range b.surfaceCatalogLocked() {
			if sp.ID == canon {
				boardView = sp.BoardView
				break
			}
		}
		if sc, ok := any(b.s).(liveSurfaceController); ok {
			if err := sc.DockSurfaceToBoard(canon); err != nil {
				retErr = control.ErrNotFound(err.Error())
				return
			}
			resp = control.SurfaceDockResponse{ID: canon, Docked: true, BoardView: boardView}
			return
		}
		if boardView == "" {
			retErr = control.ErrNotFound("unknown surface: " + id)
			return
		}
		if f := b.s.frags.byID("surface:" + canon); f != nil {
			b.s.closeFragment(f, "dock")
		}
		b.s.ShowConsole("dock")
		resp = control.SurfaceDockResponse{ID: canon, Docked: true, BoardView: boardView}
	})
	return resp, retErr
}

// ---------- Chat & Compaction ----------

func (b *ControlBridge) ChatSend(ctx context.Context, req control.ChatSendRequest, emit control.StreamEmitter) (control.ChatSendResponse, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return control.ChatSendResponse{}, control.ErrInvalidArg("text is required")
	}

	var (
		sessID         string
		groupID        string
		beforeMsgCount int
		beforeGroupSeq int64
		retErr         error
	)
	start := time.Now()
	b.s.runOnUI(func() {
		if target := b.resolveSessionIDLocked(req.SessionID); target != "" && target != b.s.activeSessID() {
			if b.s.sessionByID(target) == nil {
				retErr = control.ErrNotFound("session not found: " + strings.TrimSpace(req.SessionID))
				return
			}
			b.s.switchSession(target)
			if b.s.IsConsoleVisible() {
				b.s.consoleSwitchView(cViewChat)
			}
		}
		sessID = b.s.activeSessID()
		if retErr = b.s.taskControlError(sessID); retErr != nil {
			return
		}
		if rec := b.s.sessionByID(sessID); rec != nil && rec.Kind == "bot_group" && rec.GroupID != "" {
			groupID = rec.GroupID
			if b.s.botSvc != nil {
				if grp, ok := b.s.botSvc.Rooms.GetGroup(groupID); ok {
					beforeGroupSeq = grp.LatestSeq
				}
			}
		}
		beforeMsgCount = len(b.s.chat.msgs)
		if req.Steer {
			b.s.sendSteer(text, "cli")
		} else {
			b.s.send(text, "cli")
		}
	})
	if retErr != nil {
		return control.ChatSendResponse{}, retErr
	}

	if !req.ShouldWait() {
		return control.ChatSendResponse{
			SessionID: sessID,
			Running:   true,
			ElapsedMs: time.Since(start).Milliseconds(),
		}, nil
	}

	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	sentLen := 0
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()

	for {
		var (
			running bool
			reply   string
			u       agent.SessionUsage
		)
		b.s.runOnUI(func() {
			running = b.s.chat.running
			if groupID != "" && b.s.botSvc != nil {
				entries, _ := b.s.botSvc.Rooms.ReadLedger(groupID, false)
				var parts []string
				for _, e := range entries {
					if e.Seq > beforeGroupSeq && e.SenderKind != "user" && strings.TrimSpace(e.Text) != "" {
						parts = append(parts, fmt.Sprintf("[%s]: %s", e.SenderName, strings.TrimSpace(e.Text)))
					}
				}
				reply = strings.Join(parts, "\n\n")
			} else {
				reply = collectLatestReply(b.s.chat.msgs, beforeMsgCount)
			}
			u = b.s.sessionUsage()
		})
		if emit != nil && len(reply) > sentLen {
			delta := reply[sentLen:]
			sentLen = len(reply)
			_ = emit(control.StreamEvent{Type: "delta", Text: delta})
		}
		if !running {
			kvPct, hasKV := u.LastCacheHitRate()
			return control.ChatSendResponse{
				SessionID:     sessID,
				Text:          reply,
				Reply:         reply,
				Running:       false,
				ElapsedMs:     time.Since(start).Milliseconds(),
				Usage:         control.UsageFromAgent(u),
				KVHitPct:      kvPct,
				HasKVHit:      hasKV,
				ContextTokens: u.ContextTokens,
				ContextWindow: u.ContextWindow,
			}, nil
		}
		select {
		case <-waitCtx.Done():
			return control.ChatSendResponse{}, control.ErrInternal("chat wait timed out: " + waitCtx.Err().Error())
		case <-ticker.C:
		}
	}
}

func collectLatestReply(msgs []*message, afterIdx int) string {
	if afterIdx < 0 {
		afterIdx = 0
	}
	var parts []string
	for i := afterIdx; i < len(msgs); i++ {
		m := msgs[i]
		if m != nil && m.role == roleAgent && !m.provisional && strings.TrimSpace(m.text) != "" {
			parts = append(parts, m.text)
		}
	}
	if len(parts) == 0 {
		// Fall back to any agent message after afterIdx if all were provisional.
		for i := len(msgs) - 1; i >= afterIdx; i-- {
			if m := msgs[i]; m != nil && m.role == roleAgent && strings.TrimSpace(m.text) != "" {
				return strings.TrimSpace(m.text)
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func (b *ControlBridge) Compact(ctx context.Context, req control.CompactRequest) (control.CompactResponse, error) {
	var (
		sessID       string
		target       agent.Backend
		tokensBefore int
		retErr       error
	)
	b.s.runOnUI(func() {
		sessID = strings.TrimSpace(req.SessionID)
		if sessID == "" {
			sessID = b.s.activeSessID()
		}
		if b.s.sessionByID(sessID) == nil {
			retErr = control.ErrNotFound("session not found: " + sessID)
			return
		}
		if b.s.isSessionRunning(sessID) {
			retErr = control.ErrBusy("session is currently running a turn")
			return
		}
		if b.s.isSessionCompacting(sessID) {
			retErr = control.ErrBusy("compaction is already in progress")
			return
		}
		target = b.s.backendForSession(sessID)
		if sp, ok := target.(agent.StatsProvider); ok && sp != nil {
			tokensBefore = sp.SessionStats().ContextTokens
		}
	})
	if retErr != nil {
		return control.CompactResponse{}, retErr
	}

	sc, ok := target.(agent.SessionController)
	if !ok || sc == nil {
		return control.CompactResponse{
			SessionID:    sessID,
			Started:      true,
			TokensBefore: tokensBefore,
			TokensAfter:  tokensBefore,
			Summary:      "compaction not supported by current backend",
		}, nil
	}

	instr := strings.TrimSpace(req.Instructions)
	if instr == "" {
		instr = "Summarize key ongoing topics, decisions, active project/event slugs, and unfinished tasks concisely."
	}

	b.s.runOnUI(func() {
		b.s.ensureCompactionMaps()
		b.s.setSessionCompacting(sessID, true)
		b.s.setSessionLastCompactAt(sessID, b.s.data.Now())
	})

	b.s.waitSessionReady(sessID)
	mu := b.s.sessionLock(sessID)
	mu.Lock()
	err := sc.Compact(instr)
	mu.Unlock()

	tokensAfter := 0
	if sp, ok := target.(agent.StatsProvider); ok && sp != nil {
		tokensAfter = sp.SessionStats().ContextTokens
	}
	b.s.runOnUI(func() {
		b.s.finishCompactionRun(sessID, tokensBefore, tokensAfter, err, true)
	})
	if err != nil {
		return control.CompactResponse{}, control.ErrInternal("compact failed: " + err.Error())
	}
	return control.CompactResponse{
		SessionID:    sessID,
		Started:      true,
		TokensBefore: tokensBefore,
		TokensAfter:  tokensAfter,
	}, nil
}

// ---------- Sessions ----------

func sessionSummaryFromRecord(r SessionRecord) control.SessionSummary {
	return control.SessionSummary{
		ID:              r.ID,
		Kind:            r.Kind,
		Title:           r.Title,
		Project:         r.Project,
		MountedProjects: slices.Clone(r.MountedProjects),
		SessionFile:     r.SessionFile,
		Preview:         r.Preview,
		MsgCount:        r.MsgCount,
		WorkDir:         r.WorkDir,
		Model:           r.Model,
		Thinking:        r.Thinking,
		CreatedAt:       r.CreatedAt,
		UpdatedAt:       r.UpdatedAt,
		Home:            r.Home,
		SyncMode:        r.SyncMode,
		ServerID:        r.ServerID,
		BoundDevice:     r.BoundDevice,
		AnchorProject:   r.AnchorProject,
		PromptLayout:    r.PromptLayout,
		PrefixRev:       r.PrefixRev,
		ForkedFrom:      r.ForkedFrom,
		ForkedFromTitle: r.ForkedFromTitle,
	}
}

func (b *ControlBridge) ListSessions(ctx context.Context) (control.SessionsResponse, error) {
	var resp control.SessionsResponse
	b.s.runOnUI(func() {
		list := make([]control.SessionSummary, 0, len(b.s.sess.records))
		for _, r := range b.s.sess.records {
			list = append(list, sessionSummaryFromRecord(r))
		}
		resp = control.SessionsResponse{
			ActiveID: b.s.activeSessID(),
			Sessions: list,
		}
	})
	return resp, nil
}

// resolveSessionIDLocked accepts canonical Shell session IDs ("main", "wb-*",
// "side-*", "bot-sess-*", "grp-sess-*") as well as Bot IDs ("bot-*"), Bot
// ActiveSession segment IDs ("sess-bot-*"), Bot @handles, and Group IDs ("grp-*")
// so CLI commands work seamlessly with IDs returned by `bot list` / `group list`.
func (b *ControlBridge) resolveSessionIDLocked(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" {
		return ""
	}
	if b.s.sessionByID(id) != nil {
		return id
	}
	if b.s.botSvc != nil {
		if b.s.botSvc.Roster != nil {
			handleCand := strings.TrimPrefix(strings.ToLower(id), "@")
			for _, bp := range b.s.botSvc.Roster.List(true) {
				if bp.ID == id || bp.ActiveSession == id || strings.EqualFold(bp.Handle, handleCand) {
					if bp.IsMain {
						return mainSessionID
					}
					cand := "bot-sess-" + bp.ID
					if b.s.sessionByID(cand) != nil {
						return cand
					}
				}
			}
		}
		if b.s.botSvc.Rooms != nil {
			if grp, ok := b.s.botSvc.Rooms.GetGroup(id); ok {
				cand := "grp-sess-" + grp.ID
				if b.s.sessionByID(cand) != nil {
					return cand
				}
			}
		}
	}
	return id
}

func (b *ControlBridge) NewSession(ctx context.Context, req control.NewSessionRequest) (control.SessionSummary, error) {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "side"
	}
	if kind != "side" && kind != "workbench" {
		return control.SessionSummary{}, control.ErrInvalidArg("kind must be side or workbench")
	}
	if req.Home == control.HomeServer {
		return b.newSyncedSession(ctx, kind, req)
	}
	// A session created for a project is anchored before its backend starts;
	// when that is not possible both entry points fall back to a dynamic mount.
	proj := memory.SanitizeSlug(req.AnchorProject)
	if proj == "" {
		proj = memory.SanitizeSlug(req.Project)
	}
	forkedFrom := strings.TrimSpace(req.ForkedFrom)
	var resp control.SessionSummary
	b.s.runOnUI(func() {
		prevActive := b.s.activeSessID()
		keepHiddenFocus := !b.s.IsConsoleVisible() && prevActive != ""
		var created *SessionRecord
		if kind == "workbench" {
			var rec SessionRecord
			if proj != "" {
				rec = b.s.StartWorkbenchSessionForProject(req.Title, proj, req.WorkDir)
			} else {
				rec = b.s.StartWorkbenchSession(req.Title, req.WorkDir)
			}
			created = b.s.sessionByID(rec.ID)
			resp = sessionSummaryFromRecord(rec)
		} else {
			sideProject := req.Project
			if strings.TrimSpace(sideProject) == "" {
				sideProject = req.AnchorProject
			}
			b.s.startSideChat(req.Title, sideProject, req.WorkDir)
			created = b.s.activeSession()
			if created != nil {
				resp = sessionSummaryFromRecord(*created)
			}
		}
		if created != nil && forkedFrom != "" {
			created.ForkedFrom = forkedFrom
			b.s.saveSessions()
			resp = sessionSummaryFromRecord(*created)
		}
		// When the desktop console window is hidden, creating a session over the
		// background CLI/IPC socket must not hijack the hidden UI's active session.
		if keepHiddenFocus && b.s.activeSessID() != prevActive && b.s.sessionByID(prevActive) != nil {
			b.s.switchSession(prevActive)
		}
	})
	return resp, nil
}

func (b *ControlBridge) SwitchSession(ctx context.Context, id string) (control.SwitchSessionResponse, error) {
	rawID := strings.TrimSpace(id)
	if rawID == "" {
		return control.SwitchSessionResponse{}, control.ErrInvalidArg("session id is required")
	}
	var resp control.SwitchSessionResponse
	var retErr error
	b.s.runOnUI(func() {
		target := b.resolveSessionIDLocked(rawID)
		if b.s.sessionByID(target) == nil {
			retErr = control.ErrNotFound("session not found: " + rawID)
			return
		}
		b.s.switchSession(target)
		if b.s.IsConsoleVisible() {
			b.s.consoleSwitchView(cViewChat)
		}
		resp = control.SwitchSessionResponse{ActiveID: b.s.activeSessID()}
	})
	return resp, retErr
}

func (b *ControlBridge) DeleteSession(ctx context.Context, id string) (control.DeleteResponse, error) {
	rawID := strings.TrimSpace(id)
	if rawID == "" || rawID == mainSessionID {
		return control.DeleteResponse{}, control.ErrInvalidArg("cannot delete main session")
	}
	var resolvedID string
	var retErr error
	b.s.runOnUI(func() {
		resolvedID = b.resolveSessionIDLocked(rawID)
		if resolvedID == mainSessionID {
			retErr = control.ErrInvalidArg("cannot delete main session")
			return
		}
		rec := b.s.sessionByID(resolvedID)
		if rec == nil {
			retErr = control.ErrNotFound("session not found: " + rawID)
			return
		}
		prevActive := b.s.activeSessID()
		switch rec.Kind {
		case "workbench":
			if _, err := b.s.deleteWorkbenchSession(resolvedID); err != nil {
				retErr = control.ErrInternal(err.Error())
			}
		case "bot":
			if err := b.s.DeleteSpecialistBotSession(rec.BotID); err != nil {
				retErr = control.ErrInternal(err.Error())
			}
		case "bot_group":
			if err := b.s.DeleteBotGroupSession(rec.GroupID); err != nil {
				retErr = control.ErrInternal(err.Error())
			}
		default:
			if _, err := b.s.deleteSideChat(resolvedID); err != nil {
				retErr = control.ErrInternal(err.Error())
			}
		}
		if retErr == nil && prevActive != "" && prevActive != resolvedID && b.s.activeSessID() != prevActive && b.s.sessionByID(prevActive) != nil {
			b.s.switchSession(prevActive)
		}
	})
	if retErr != nil {
		return control.DeleteResponse{}, retErr
	}
	return control.DeleteResponse{Deleted: true, ID: resolvedID}, nil
}

func (b *ControlBridge) SessionMessages(ctx context.Context, id string, limit int) (control.SessionMessagesResponse, error) {
	if resp, ok, err := b.syncedMessages(ctx, id, limit); ok {
		return resp, err
	}
	var resp control.SessionMessagesResponse
	var retErr error
	b.s.runOnUI(func() {
		rawID := strings.TrimSpace(id)
		if rawID == "" {
			id = b.s.activeSessID()
		} else {
			id = b.resolveSessionIDLocked(rawID)
		}
		rec := b.s.sessionByID(id)
		if rec == nil {
			retErr = control.ErrNotFound("session not found: " + rawID)
			return
		}
		var out []control.ChatMessageSummary
		if rec.Kind == "bot_group" && rec.GroupID != "" && b.s.botSvc != nil {
			entries, _ := b.s.botSvc.Rooms.ReadLedger(rec.GroupID, false)
			for _, e := range entries {
				role := "assistant"
				txt := e.Text
				if e.SenderKind == "user" {
					role = "user"
				} else if e.SenderName != "" {
					txt = fmt.Sprintf("[%s]: %s", e.SenderName, e.Text)
				}
				out = append(out, control.ChatMessageSummary{
					ID:        int(e.Seq),
					Role:      role,
					Text:      txt,
					CreatedAt: e.CreatedAt,
				})
			}
		} else {
			var msgs []*message
			if id == b.s.activeSessID() {
				msgs = b.s.chat.msgs
			} else if cached := b.s.sess.cache[id]; cached != nil {
				msgs = cached.msgs
			}
			for _, m := range msgs {
				if m == nil || (m.role != roleUser && m.role != roleAgent) {
					continue
				}
				r := "assistant"
				if m.role == roleUser {
					r = "user"
				}
				out = append(out, control.ChatMessageSummary{
					ID:        m.id,
					EntryID:   m.entryID,
					Role:      r,
					Text:      m.text,
					Model:     m.model,
					CreatedAt: m.createdAt,
					ElapsedMs: m.elapsed.Milliseconds(),
				})
			}
			// Cold session fallback: reconstruct directly from persisted JSONL session_file.
			if len(out) == 0 && strings.TrimSpace(rec.SessionFile) != "" {
				diskMsgs := pigo.ReadSessionFileMessages(rec.SessionFile)
				for idx, dm := range diskMsgs {
					out = append(out, control.ChatMessageSummary{
						ID:        idx + 1,
						EntryID:   dm.EntryID,
						Role:      dm.Role,
						Text:      dm.Text,
						Model:     dm.Model,
						CreatedAt: time.UnixMilli(dm.Timestamp),
						ElapsedMs: dm.ElapsedMs,
					})
				}
			}
		}
		if limit > 0 && len(out) > limit {
			out = out[len(out)-limit:]
		}
		resp = control.SessionMessagesResponse{SessionID: id, Messages: out}
	})
	return resp, retErr
}

func (b *ControlBridge) SessionStats(ctx context.Context, id string) (control.SessionStatsResponse, error) {
	var resp control.SessionStatsResponse
	var retErr error
	b.s.runOnUI(func() {
		rawID := strings.TrimSpace(id)
		if rawID == "" {
			id = b.s.activeSessID()
		} else {
			id = b.resolveSessionIDLocked(rawID)
		}
		rec := b.s.sessionByID(id)
		if rec == nil {
			retErr = control.ErrNotFound("session not found: " + rawID)
			return
		}
		var u agent.SessionUsage
		if bk := b.s.backendForSession(id); bk != nil {
			if sp, ok := bk.(agent.StatsProvider); ok && sp != nil {
				u = sp.SessionStats()
			}
		}
		kvPct, hasKV := u.LastCacheHitRate()
		model, thinking := b.s.EffectiveSessionModelThinking(id)
		resp = control.SessionStatsResponse{
			SessionID:     id,
			Running:       b.s.isSessionRunning(id),
			MsgCount:      rec.MsgCount,
			Model:         model,
			Thinking:      thinking,
			KVHitPct:      kvPct,
			HasKVHit:      hasKV,
			ContextTokens: u.ContextTokens,
			ContextWindow: u.ContextWindow,
			Usage:         control.UsageFromAgent(u),
		}
	})
	return resp, retErr
}

// ---------- Settings ----------

func (b *ControlBridge) listSettingsItemsLocked() []control.SettingItemSnapshot {
	if sc, ok := any(b.s).(liveSurfaceController); ok {
		var items []control.SettingItemSnapshot
		if raw := sc.SettingsSnapshotJSON(); len(raw) > 0 && json.Unmarshal(raw, &items) == nil {
			return items
		}
	}
	st := b.s.settings.get()
	keyMask := ""
	if strings.TrimSpace(st.DeepSeekAPIKey) != "" || b.s.hasKey {
		keyMask = "configured"
	}
	items := []control.SettingItemSnapshot{
		{ID: "default-model", Tab: "models", TabLabel: b.s.settingsTabLabel("models"), Title: "Default Model & Thinking Depth", Subtitle: b.s.modelCapsuleLabel(st.Model, st.Thinking), Type: "composite", Value: map[string]any{"model": st.Model, "thinking": st.Thinking}, Options: Models},
		{ID: "api-key", Tab: "models", TabLabel: b.s.settingsTabLabel("models"), Title: "DeepSeek API Key", Subtitle: "Stored in setting.json", Type: "string", Value: keyMask},
		{ID: "smart-suggest", Tab: "models", TabLabel: b.s.settingsTabLabel("models"), Title: "Smart Suggestions & Tab Completion", Subtitle: "Context-aware suggestions", Type: "bool", Value: st.smartSuggestEnabled()},
		{ID: "theme-skin", Tab: "appearance", TabLabel: b.s.settingsTabLabel("appearance"), Title: "Theme Skin & Default Launch Mode", Subtitle: "Paper, Dark, or Glass", Type: "enum", Value: st.Theme, Options: theme.Skins},
		{ID: "language", Tab: "appearance", TabLabel: b.s.settingsTabLabel("appearance"), Title: "Interface Language", Subtitle: "zh or en", Type: "enum", Value: st.Language, Options: Languages},
		{ID: "make-room", Tab: "appearance", TabLabel: b.s.settingsTabLabel("appearance"), Title: "Auto Make-Room for Cards", Subtitle: "Avoid other app windows", Type: "bool", Value: st.MakeRoom},
		{ID: "floating-ball", Tab: "appearance", TabLabel: b.s.settingsTabLabel("appearance"), Title: "Floating Ball & Dock Icon", Subtitle: "Floating ball visibility", Type: "bool", Value: st.Ball},
		{ID: "update-alerts", Tab: "appearance", TabLabel: b.s.settingsTabLabel("appearance"), Title: "Update Alerts", Subtitle: "Notify on new releases", Type: "bool", Value: st.EffectiveUpdateAlerts()},
		{ID: "developer-mode", Tab: "appearance", TabLabel: b.s.settingsTabLabel("appearance"), Title: "Developer Mode", Subtitle: "Cache %, diagnostics", Type: "bool", Value: st.DeveloperMode},
		{ID: "global-hotkeys", Tab: "shortcuts", TabLabel: b.s.settingsTabLabel("shortcuts"), Title: "Global Hotkeys", Subtitle: st.Shortcut, Type: "string", Value: st.Shortcut},
		{ID: "morning-brief", Tab: "shortcuts", TabLabel: b.s.settingsTabLabel("shortcuts"), Title: "Morning Briefing", Subtitle: "Daily 09:00", Type: "bool", Value: st.TodayBrief},
		{ID: "evening-review", Tab: "shortcuts", TabLabel: b.s.settingsTabLabel("shortcuts"), Title: "Evening Review", Subtitle: "After 18:00", Type: "bool", Value: st.TodayReview},
		{ID: "mcp-list", Tab: "connectors", TabLabel: b.s.settingsTabLabel("connectors"), Title: "External MCP Servers", Subtitle: "Manage external MCP tools", Type: "composite", Value: b.mcpNamesLocked()},
		{ID: "conn-feishu", Tab: "connectors", TabLabel: b.s.settingsTabLabel("connectors"), Title: "Feishu / Lark Connectors", Subtitle: "External connectors", Type: "composite", Value: st.Feishu},
		{ID: "auto-approve-local", Tab: "privacy", TabLabel: b.s.settingsTabLabel("privacy"), Title: "Auto-Approve Local Actions", Subtitle: "Skip routine local popups", Type: "bool", Value: st.EffectiveAutoApproveLocal()},
		{ID: "perm-screen", Tab: "privacy", TabLabel: b.s.settingsTabLabel("privacy"), Title: "macOS System Permissions", Subtitle: "TCC permissions", Type: "composite", Value: "system"},
		{ID: "clip-record", Tab: "privacy", TabLabel: b.s.settingsTabLabel("privacy"), Title: "Record Clipboard History", Subtitle: "Clipboard watcher active", Type: "bool", Value: !st.ClipPaused},
		{ID: "domain-modules", Tab: "domains", TabLabel: b.s.settingsTabLabel("domains"), Title: "Domain Modules", Subtitle: "Workspace modules", Type: "composite", Value: st.DisabledApps},
		{ID: "channels-launchd", Tab: "channels", TabLabel: b.s.settingsTabLabel("channels"), Title: "Channels & Launchd", Subtitle: "Daemon and channels", Type: "composite", Value: st.Mode},
		{ID: "a2a-name", Tab: "team", TabLabel: b.s.settingsTabLabel("team"), Title: "Assistant Name & A2A", Subtitle: st.EffectiveAgentName(), Type: "string", Value: st.EffectiveAgentName()},
		{ID: "a2a-enabled", Tab: "team", TabLabel: b.s.settingsTabLabel("team"), Title: "LAN A2A Node Enabled", Subtitle: "Enable LAN peer discovery & messaging", Type: "bool", Value: st.EffectiveA2AEnabled()},
		{ID: "a2a-pairing", Tab: "team", TabLabel: b.s.settingsTabLabel("team"), Title: "LAN A2A Pairing Token", Subtitle: "Shared token for LAN peers", Type: "string", Value: strings.TrimSpace(st.A2APairingToken)},
		{ID: "rules-optional", Tab: "rules", TabLabel: b.s.settingsTabLabel("rules"), Title: "Team & Personal Rules", Subtitle: "USER.md & org rules", Type: "composite", Value: "rules"},
	}
	if b.s.mcpStore != nil {
		if srvs, err := b.s.mcpStore.List(); err == nil {
			for _, srv := range srvs {
				if srv.Builtin {
					continue
				}
				items = append(items, control.SettingItemSnapshot{
					ID:       "mcp-" + srv.Name,
					Tab:      "connectors",
					TabLabel: b.s.settingsTabLabel("connectors"),
					Title:    "MCP · " + srv.Name,
					Subtitle: srv.EffectiveExposure() + " · " + srv.TransportSummary(),
					Type:     "bool",
					Value:    srv.IsEnabled(),
				})
			}
		}
	}
	return items
}

func (b *ControlBridge) mcpNamesLocked() []string {
	if b.s.mcpStore == nil {
		return nil
	}
	srvs, err := b.s.mcpStore.List()
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range srvs {
		if !s.Builtin {
			out = append(out, s.Name)
		}
	}
	return out
}

func (b *ControlBridge) ListSettings(ctx context.Context) (control.SettingsListResponse, error) {
	var resp control.SettingsListResponse
	b.s.runOnUI(func() {
		st := b.s.settings.get()
		st.DeepSeekAPIKey = ""
		raw, _ := json.Marshal(st)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if b.s.hasKey {
			m["deepseek_api_key"] = "configured"
		}
		resp = control.SettingsListResponse{
			Settings: m,
			Items:    b.listSettingsItemsLocked(),
		}
	})
	return resp, nil
}

func (b *ControlBridge) GetSetting(ctx context.Context, id string) (control.SettingItemSnapshot, error) {
	canon := control.NormalizeSettingID(id)
	var resp control.SettingItemSnapshot
	var retErr error
	b.s.runOnUI(func() {
		if sc, ok := any(b.s).(liveSurfaceController); ok {
			if raw, found := sc.GetSettingJSON(canon); found && json.Unmarshal(raw, &resp) == nil {
				return
			}
		}
		for _, it := range b.listSettingsItemsLocked() {
			if it.ID == canon {
				resp = it
				return
			}
		}
		retErr = control.ErrNotFound("setting not found: " + id)
	})
	return resp, retErr
}

func (b *ControlBridge) SetSetting(ctx context.Context, id string, value any) (control.SettingItemSnapshot, error) {
	rawLower := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(id, "surface:"), "setting:")))
	canon := control.NormalizeSettingID(id)
	if canon == "" {
		return control.SettingItemSnapshot{}, control.ErrInvalidArg("setting id is required")
	}
	var resp control.SettingItemSnapshot
	var retErr error
	b.s.runOnUI(func() {
		if sc, ok := any(b.s).(liveSurfaceController); ok {
			raw, err := sc.SetSettingAnyJSON(canon, value)
			if err != nil {
				retErr = control.ErrInvalidArg(err.Error())
				return
			}
			if json.Unmarshal(raw, &resp) == nil {
				return
			}
		}
		if err := b.applySettingFallbackLocked(rawLower, canon, value); err != nil {
			retErr = err
			return
		}
		for _, it := range b.listSettingsItemsLocked() {
			if it.ID == canon {
				resp = it
				return
			}
		}
		retErr = control.ErrNotFound("setting not found: " + id)
	})
	return resp, retErr
}

func (b *ControlBridge) applySettingFallbackLocked(rawLower, canon string, value any) error {
	if strings.HasPrefix(canon, "mcp-") && b.s.mcpStore != nil {
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		srvName := strings.TrimPrefix(canon, "mcp-")
		if err := b.s.mcpStore.SetEnabled(srvName, v); err != nil {
			return control.ErrNotFound(err.Error())
		}
		b.s.invalidate()
		return nil
	}
	switch canon {
	case "default-model":
		cur := b.s.settings.get()
		model, thinking := cur.Model, cur.Thinking
		switch v := value.(type) {
		case map[string]any:
			if mv, ok := v["model"].(string); ok && strings.TrimSpace(mv) != "" {
				model = strings.TrimSpace(mv)
			}
			if tv, ok := v["thinking"].(string); ok && strings.TrimSpace(tv) != "" {
				thinking = strings.ToLower(strings.TrimSpace(tv))
			}
		default:
			s := strings.TrimSpace(fmt.Sprint(value))
			if rawLower == "thinking" {
				thinking = strings.ToLower(s)
			} else if parts := strings.SplitN(s, ":", 2); len(parts) == 2 {
				model = strings.TrimSpace(parts[0])
				thinking = strings.ToLower(strings.TrimSpace(parts[1]))
			} else if slices.Contains(Thinkings, strings.ToLower(s)) {
				thinking = strings.ToLower(s)
			} else {
				model = s
			}
		}
		if !slices.Contains(Models, model) {
			return control.ErrInvalidArg("invalid model: " + model)
		}
		if !slices.Contains(Thinkings, thinking) {
			return control.ErrInvalidArg("invalid thinking: " + thinking)
		}
		b.s.applyDefaultModelThinking(model, thinking)
	case "api-key":
		k := strings.TrimSpace(fmt.Sprint(value))
		if b.s.onKey != nil {
			if err := b.s.onKey(k); err != nil {
				return control.ErrInvalidArg(err.Error())
			}
		} else {
			b.s.SaveAPIKey(k)
			b.s.hasKey = k != ""
		}
	case "smart-suggest":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.settings.update(func(x *Settings) { x.SmartSuggest = &v })
		if !v {
			b.s.clearSmartSuggestions(true)
		}
		b.s.invalidate()
	case "theme-skin":
		skin := strings.ToLower(strings.TrimSpace(fmt.Sprint(value)))
		if !slices.Contains(theme.Skins, skin) {
			return control.ErrInvalidArg("invalid theme skin: " + skin)
		}
		b.s.settings.update(func(x *Settings) { x.Theme = skin })
		theme.SetSkin(skin)
		b.s.invalidate()
	case "language":
		lang := strings.ToLower(strings.TrimSpace(fmt.Sprint(value)))
		if !slices.Contains(Languages, lang) {
			return control.ErrInvalidArg("invalid language: " + lang)
		}
		b.s.setLanguage(lang)
	case "make-room":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.settings.update(func(x *Settings) { x.MakeRoom = v })
		b.s.arrange()
		b.s.invalidate()
	case "floating-ball":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.setBall(v)
		b.s.invalidate()
	case "update-alerts":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.settings.update(func(x *Settings) { x.UpdateAlerts = &v })
		b.s.invalidate()
	case "developer-mode":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.settings.update(func(x *Settings) { x.DeveloperMode = v })
		b.s.invalidate()
	case "morning-brief":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.settings.update(func(x *Settings) { x.TodayBrief = v })
		b.s.invalidate()
	case "evening-review":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.settings.update(func(x *Settings) { x.TodayReview = v })
		b.s.invalidate()
	case "auto-approve-local":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.settings.update(func(x *Settings) { x.AutoApproveLocal = &v })
		b.s.invalidate()
	case "clip-record":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		b.s.settings.update(func(x *Settings) {
			x.ClipPaused = !v
			x.ClipResume = time.Time{}
		})
		b.s.invalidate()
	case "a2a-name":
		name := strings.TrimSpace(fmt.Sprint(value))
		b.s.applyAgentNameSetting(name)
	case "a2a-enabled":
		v, err := bridgeBool(value)
		if err != nil {
			return err
		}
		if _, err := b.s.SetA2AEnabled(v, 0); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
	case "a2a-pairing":
		tok := strings.TrimSpace(fmt.Sprint(value))
		b.s.setA2APairingToken(tok)
		b.s.syncA2AIdentity()
	default:
		return control.ErrNotFound("unsupported setting: " + canon)
	}
	return nil
}

func bridgeBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes", "on", "enable", "enabled":
			return true, nil
		case "false", "0", "no", "off", "disable", "disabled":
			return false, nil
		}
	case float64:
		return x != 0, nil
	case int:
		return x != 0, nil
	}
	return false, control.ErrInvalidArg(fmt.Sprintf("expected boolean value, got %v", v))
}

// ---------- Projects ----------

func (b *ControlBridge) ListProjects(ctx context.Context, includeArchived bool) (control.ProjectsResponse, error) {
	var resp control.ProjectsResponse
	b.s.runOnUI(func() {
		var projs []memory.ProjectMeta
		if b.s.mem != nil {
			projs = b.s.mem.ListProjects(includeArchived)
		}
		resp = control.ProjectsResponse{
			Projects: projs,
			Mounted:  b.s.SessionMountedProjects(b.s.activeSessID()),
		}
	})
	return resp, nil
}

func (b *ControlBridge) CreateProject(ctx context.Context, req control.CreateProjectRequest) (memory.ProjectMeta, error) {
	if b.s.mem == nil {
		return memory.ProjectMeta{}, control.ErrInternal("memory store unavailable")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(req.Name)
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = title
	}
	if id == "" {
		return memory.ProjectMeta{}, control.ErrInvalidArg("project name or id is required")
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = strings.TrimSpace(req.Summary)
	}
	if req.Publish {
		// A Team Project is created on the server, which names it.
		if !strings.EqualFold(strings.TrimSpace(req.Scope), "shared") {
			return memory.ProjectMeta{}, control.ErrInvalidArg("only a shared project can be created on the team server")
		}
		team := b.s.teamProjects()
		if team == nil || !team.Connected() {
			return memory.ProjectMeta{}, control.ErrInvalidArg("no team server connected (run `agent-lite server join <url> --code <code>`)")
		}
		inf, cerr := team.CreateShared(ctx, project.CreateInput{Title: title, Kind: req.Kind, Description: desc})
		if cerr != nil {
			return memory.ProjectMeta{}, control.ProjectAPIError(cerr)
		}
		b.s.runOnUI(func() { b.s.invalidate() })
		return inf.ProjectMeta, nil
	}
	meta, err := b.s.mem.CreateProjectSpace(id, title, req.Kind, desc)
	if err != nil {
		return memory.ProjectMeta{}, control.ErrInvalidArg(err.Error())
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if req.Isolated && scope == "" {
		scope = "isolated"
	}
	if scope != "" {
		if err := b.s.mem.SetProjectScope(meta.ID, scope); err != nil {
			return memory.ProjectMeta{}, control.ErrInvalidArg(err.Error())
		}
		if updated, err := b.s.mem.GetProject(meta.ID); err == nil {
			meta = updated
		}
	}
	if wd := strings.TrimSpace(req.WorkDir); wd != "" {
		_, _ = b.s.mem.BindExternalFolder(meta.ID, wd, "")
		if updated, err := b.s.mem.GetProject(meta.ID); err == nil {
			meta = updated
		}
	}
	b.s.runOnUI(func() { b.s.invalidate() })
	return meta, nil
}

func (b *ControlBridge) SetProjectScope(ctx context.Context, id, scope string) (memory.ProjectMeta, error) {
	if b.s.mem == nil {
		return memory.ProjectMeta{}, control.ErrInternal("memory store unavailable")
	}
	if err := b.s.mem.SetProjectScope(id, scope); err != nil {
		return memory.ProjectMeta{}, control.ErrInvalidArg(err.Error())
	}
	meta, err := b.s.mem.GetProject(id)
	if err != nil {
		return memory.ProjectMeta{}, control.ErrNotFound(err.Error())
	}
	b.s.runOnUI(func() { b.s.invalidate() })
	return meta, nil
}

func (b *ControlBridge) MountProject(ctx context.Context, projectID, sessionID string) (control.ProjectMountResponse, error) {
	var resp control.ProjectMountResponse
	var retErr error
	b.s.runOnUI(func() {
		if strings.TrimSpace(sessionID) == "" {
			sessionID = b.s.activeSessID()
		}
		if err := b.s.MountProject(sessionID, projectID); err != nil {
			if errors.Is(err, project.ErrVault) {
				retErr = control.ErrInvalidArg(err.Error())
			} else {
				retErr = control.ErrNotFound(err.Error())
			}
			return
		}
		resp = control.ProjectMountResponse{
			SessionID: sessionID,
			Mounted:   b.s.SessionMountedProjects(sessionID),
		}
	})
	return resp, retErr
}

func (b *ControlBridge) UnmountProject(ctx context.Context, projectID, sessionID string) (control.ProjectMountResponse, error) {
	var resp control.ProjectMountResponse
	var retErr error
	b.s.runOnUI(func() {
		if strings.TrimSpace(sessionID) == "" {
			sessionID = b.s.activeSessID()
		}
		if err := b.s.UnmountProject(sessionID, projectID); err != nil {
			retErr = control.ErrNotFound(err.Error())
			return
		}
		resp = control.ProjectMountResponse{
			SessionID: sessionID,
			Mounted:   b.s.SessionMountedProjects(sessionID),
		}
	})
	return resp, retErr
}

func (b *ControlBridge) DeleteProject(ctx context.Context, id string) (control.DeleteProjectResponse, error) {
	if b.s.mem == nil {
		return control.DeleteProjectResponse{}, control.ErrInternal("memory store unavailable")
	}
	slug := memory.SanitizeSlug(id)
	receipt, err := b.s.mem.PurgeProject(slug, b.s.sessDB)
	if err != nil {
		return control.DeleteProjectResponse{}, control.ErrNotFound(err.Error())
	}
	b.s.runOnUI(func() {
		b.s.UnmountProjectFromAllSessions(slug)
		b.s.invalidate()
	})
	return control.DeleteProjectResponse{Deleted: true, ID: slug, Receipt: &receipt}, nil
}

// ---------- Personal Apps ----------

func (b *ControlBridge) ListTodos(ctx context.Context, filter string) ([]apps.Todo, error) {
	return control.ListTodosShared(b.s.data, filter), nil
}

func (b *ControlBridge) CreateTodo(ctx context.Context, req control.CreateTodoRequest) (apps.Todo, error) {
	return control.CreateTodoShared(b.s.data, req)
}

func (b *ControlBridge) ToggleTodo(ctx context.Context, id string, done *bool) (apps.Todo, error) {
	return control.ToggleTodoShared(b.s.data, id, done)
}

func (b *ControlBridge) DeleteTodo(ctx context.Context, id string) (control.DeleteResponse, error) {
	return control.DeleteTodoShared(b.s.data, id)
}

func (b *ControlBridge) ListNotes(ctx context.Context, query string, limit int) ([]apps.Note, error) {
	return b.s.data.Notes.Recent(query, limit), nil
}

func (b *ControlBridge) CreateNote(ctx context.Context, req control.CreateNoteRequest) (apps.Note, error) {
	return control.CreateNoteShared(b.s.data, req)
}

func (b *ControlBridge) DeleteNote(ctx context.Context, id string) (control.DeleteResponse, error) {
	removed, _, err := b.s.data.Notes.Delete([]string{id})
	if err != nil {
		return control.DeleteResponse{}, control.ErrInternal(err.Error())
	}
	if len(removed) == 0 {
		return control.DeleteResponse{}, control.ErrNotFound("note not found: " + id)
	}
	return control.DeleteResponse{Deleted: true, ID: id}, nil
}

func (b *ControlBridge) ListReminders(ctx context.Context, all bool) ([]apps.Reminder, error) {
	if all {
		return b.s.data.Reminders.All(), nil
	}
	return b.s.data.Reminders.Upcoming(), nil
}

func (b *ControlBridge) CreateReminder(ctx context.Context, req control.CreateReminderRequest) (apps.Reminder, error) {
	return control.CreateReminderShared(b.s.data, req)
}

func (b *ControlBridge) DeleteReminder(ctx context.Context, id string) (control.DeleteResponse, error) {
	removed, _, err := b.s.data.Reminders.Cancel([]string{id})
	if err != nil {
		return control.DeleteResponse{}, control.ErrInternal(err.Error())
	}
	if len(removed) == 0 {
		return control.DeleteResponse{}, control.ErrNotFound("reminder not found: " + id)
	}
	return control.DeleteResponse{Deleted: true, ID: id}, nil
}

func (b *ControlBridge) ListTimers(ctx context.Context) ([]apps.Timer, error) {
	return b.s.data.Timers.Running(), nil
}

func (b *ControlBridge) CreateTimer(ctx context.Context, req control.CreateTimerRequest) (apps.Timer, error) {
	return control.CreateTimerShared(b.s.data, req)
}

func (b *ControlBridge) DeleteTimer(ctx context.Context, id string) (control.DeleteResponse, error) {
	removed, _ := b.s.data.Timers.Cancel([]string{id})
	if len(removed) == 0 {
		return control.DeleteResponse{}, control.ErrNotFound("timer not found: " + id)
	}
	return control.DeleteResponse{Deleted: true, ID: id}, nil
}

func (b *ControlBridge) ListSchedules(ctx context.Context, includeCompleted bool) ([]apps.ScheduledTask, error) {
	return b.s.data.Schedules.List(includeCompleted), nil
}

func (b *ControlBridge) CreateSchedule(ctx context.Context, req control.CreateScheduleRequest) (apps.ScheduledTask, error) {
	sc, err := control.CreateScheduleShared(b.s.data, req)
	if err == nil {
		b.s.onMain(func() { b.s.invalidate() })
	}
	return sc, err
}

func (b *ControlBridge) TestScheduleScript(ctx context.Context, req control.TestScheduleScriptRequest) (control.TestScheduleScriptResponse, error) {
	res, err := b.s.TestCheckScript(
		ctx,
		req.ScheduleID,
		req.Title,
		req.Kind,
		req.CheckScript,
		req.ScriptTimeoutMs,
		req.MountedProjects,
	)
	if err != nil {
		return control.TestScheduleScriptResponse{}, control.ErrInvalidArg("check script error: " + err.Error())
	}
	return control.TestScheduleScriptResponse{
		DryRun:          true,
		Wake:            res.Wake,
		Prompt:          res.Prompt,
		PromptTruncated: res.PromptTruncated,
		Tier:            res.Tier,
		CompleteWatch:   res.CompleteWatch,
		ToolCalls:       res.ToolCalls,
		DurationMs:      res.Duration.Milliseconds(),
		StateUpdated:    res.StateDiff.Updated,
		StateDeleted:    res.StateDiff.Deleted,
	}, nil
}

func (b *ControlBridge) DeleteSchedule(ctx context.Context, id string) (control.DeleteResponse, error) {
	if err := b.s.data.Schedules.Delete(id); err != nil {
		return control.DeleteResponse{}, control.ErrNotFound(err.Error())
	}
	b.s.deleteScheduleScriptState(id)
	b.s.onMain(func() { b.s.invalidate() })
	return control.DeleteResponse{Deleted: true, ID: id}, nil
}

func (b *ControlBridge) ListInbox(ctx context.Context, kind, status string) ([]apps.InboxItem, error) {
	return b.s.data.Inbox.List(kind, status), nil
}

func (b *ControlBridge) CreateInbox(ctx context.Context, req control.CreateInboxRequest) (apps.InboxItem, error) {
	it, err := b.s.data.Inbox.Add(apps.NewInboxItem{
		Title:  req.Title,
		Body:   req.Body,
		Kind:   req.Kind,
		Source: req.Source,
	})
	if err != nil {
		return apps.InboxItem{}, control.ErrInvalidArg(err.Error())
	}
	return it, nil
}

func (b *ControlBridge) ResolveInbox(ctx context.Context, id string, req control.ResolveInboxRequest) (apps.InboxItem, error) {
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = apps.InboxDone
	}
	it, err := b.s.data.Inbox.SetStatus(id, status, req.Resolution)
	if err != nil {
		return apps.InboxItem{}, control.ErrNotFound(err.Error())
	}
	return it, nil
}

func (b *ControlBridge) DeleteInbox(ctx context.Context, id string) (control.DeleteResponse, error) {
	if err := b.s.data.Inbox.Delete(id); err != nil {
		return control.DeleteResponse{}, control.ErrNotFound(err.Error())
	}
	return control.DeleteResponse{Deleted: true, ID: id}, nil
}

func (b *ControlBridge) ListIdeas(ctx context.Context, status string) (control.IdeasResponse, error) {
	lastAt, lastRes := b.s.data.Ideas.LastScanInfo()
	return control.IdeasResponse{
		Ideas:      b.s.data.Ideas.List(apps.IdeaStatus(strings.TrimSpace(status))),
		LastScanAt: lastAt,
		LastResult: lastRes,
	}, nil
}

func (b *ControlBridge) ActionIdeas(ctx context.Context, req control.IdeasActionRequest) (control.IdeasResponse, error) {
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "scan":
		_, _ = b.s.RunIdeasScanNow(ctx)
	default:
		if strings.TrimSpace(req.Title) != "" {
			b.s.data.Ideas.AddCandidate(apps.IdeaCandidate{
				Title:           req.Title,
				Rationale:       req.Rationale,
				SuggestedPrompt: req.SuggestedPrompt,
				SuggestedKind:   req.SuggestedKind,
				ProjectID:       req.ProjectID,
			})
		}
	}
	return b.ListIdeas(ctx, "")
}

func (b *ControlBridge) DismissIdea(ctx context.Context, id string) (apps.Idea, error) {
	it, err := b.s.data.Ideas.SetStatus(id, apps.IdeaDismissed)
	if err != nil {
		return apps.Idea{}, control.ErrNotFound(err.Error())
	}
	return it, nil
}

func (b *ControlBridge) ListArtifacts(ctx context.Context, kind, projectID, query string) (control.ArtifactsResponse, error) {
	return control.ListArtifactsShared(b.s.data, b.workspaceDir(), kind, projectID, query), nil
}

func (b *ControlBridge) DeleteArtifact(ctx context.Context, id string) (control.DeleteResponse, error) {
	if err := b.s.data.Artifacts.DeleteCard(id); err != nil {
		return control.DeleteResponse{}, control.ErrNotFound(err.Error())
	}
	return control.DeleteResponse{Deleted: true, ID: id}, nil
}

func (b *ControlBridge) ListClips(ctx context.Context, query string, limit int) ([]apps.Clip, error) {
	return b.s.data.Clips.Search(query, apps.ClipAll, limit), nil
}

func (b *ControlBridge) CreateClip(ctx context.Context, req control.CreateClipRequest) (apps.Clip, error) {
	clip, _, err := b.s.data.Clips.Add(apps.Captured{Text: req.Text, Source: req.Source})
	if err != nil {
		return apps.Clip{}, control.ErrInvalidArg(err.Error())
	}
	return clip, nil
}

func (b *ControlBridge) DeleteClip(ctx context.Context, id string) (control.DeleteResponse, error) {
	removed, _ := b.s.data.Clips.Delete([]string{id})
	if len(removed) == 0 {
		return control.DeleteResponse{}, control.ErrNotFound("clip not found: " + id)
	}
	return control.DeleteResponse{Deleted: true, ID: id}, nil
}

func (b *ControlBridge) QuickEval(ctx context.Context, query string) (control.QuickResponse, error) {
	return control.QuickEvalShared(b.s.data.Now(), query)
}

// ---------- Skills & MCP ----------

func (b *ControlBridge) ListSkills(ctx context.Context) ([]control.SkillItem, error) {
	if b.s.skStore == nil {
		return nil, nil
	}
	st := b.s.settings.get()
	disabled := map[string]bool{}
	for _, id := range st.DisabledSkills {
		disabled[id] = true
	}
	skills, err := b.s.skStore.List()
	if err != nil {
		return nil, control.ErrInternal(err.Error())
	}
	out := make([]control.SkillItem, 0, len(skills))
	for _, sk := range skills {
		out = append(out, control.SkillItem{
			ID:          sk.ID,
			Name:        sk.Name,
			Description: sk.Description,
			Enabled:     !disabled[sk.ID],
			Path:        sk.Path,
		})
	}
	return out, nil
}

func (b *ControlBridge) ToggleSkill(ctx context.Context, name string, enabled *bool) (control.SkillItem, error) {
	id := sysmgr.NormalizeSkillID(name)
	if id == "" {
		return control.SkillItem{}, control.ErrInvalidArg("skill name is required")
	}
	var wantEnabled bool
	b.s.runOnUI(func() {
		b.s.settings.update(func(x *Settings) {
			isDisabled := slices.Contains(x.DisabledSkills, id)
			if enabled != nil {
				wantEnabled = *enabled
			} else {
				wantEnabled = isDisabled
			}
			if wantEnabled {
				x.DisabledSkills = slices.DeleteFunc(x.DisabledSkills, func(v string) bool { return v == id })
			} else if !slices.Contains(x.DisabledSkills, id) {
				x.DisabledSkills = append(x.DisabledSkills, id)
			}
		})
		b.s.invalidate()
	})
	return control.SkillItem{ID: id, Name: id, Enabled: wantEnabled}, nil
}

func (b *ControlBridge) ListMCP(ctx context.Context) ([]sysmgr.MCPServer, error) {
	if b.s.mcpStore == nil {
		return nil, nil
	}
	srvs, err := b.s.mcpStore.List()
	if err != nil {
		return nil, control.ErrInternal(err.Error())
	}
	return srvs, nil
}

func (b *ControlBridge) ToggleMCP(ctx context.Context, name string, enabled *bool) (sysmgr.MCPServer, error) {
	if b.s.mcpStore == nil {
		return sysmgr.MCPServer{}, control.ErrInternal("mcp store unavailable")
	}
	srvs, err := b.s.mcpStore.List()
	if err != nil {
		return sysmgr.MCPServer{}, control.ErrInternal(err.Error())
	}
	var cur *sysmgr.MCPServer
	for i := range srvs {
		if srvs[i].Name == name {
			cp := srvs[i]
			cur = &cp
			break
		}
	}
	if cur == nil {
		return sysmgr.MCPServer{}, control.ErrNotFound("mcp server not found: " + name)
	}
	next := !cur.IsEnabled()
	if enabled != nil {
		next = *enabled
	}
	if err := b.s.mcpStore.SetEnabled(name, next); err != nil {
		return sysmgr.MCPServer{}, control.ErrInvalidArg(err.Error())
	}
	cur.Enabled = &next
	b.s.runOnUI(func() { b.s.invalidate() })
	return *cur, nil
}

// ---------- Memory ----------

func (b *ControlBridge) MemorySearch(ctx context.Context, query string, limit int) (control.MemorySearchResponse, error) {
	return control.MemorySearchShared(b.s.mem, query, limit)
}

func (b *ControlBridge) MemoryProfile(ctx context.Context) (control.MemoryProfileResponse, error) {
	return control.MemoryProfileShared(b.s.mem)
}

func (b *ControlBridge) UpdateMemoryProfile(ctx context.Context, req control.UpdateProfileRequest) (control.MemoryProfileResponse, error) {
	resp, err := control.UpdateMemoryProfileShared(b.s.mem, req)
	if err == nil {
		b.s.runOnUI(func() { b.s.invalidate() })
	}
	return resp, err
}

func (b *ControlBridge) MemoryWiki(ctx context.Context, project, slug string) (control.MemoryWikiResponse, error) {
	return control.MemoryWikiShared(b.s.mem, project, slug)
}

func (b *ControlBridge) MemoryEvents(ctx context.Context) (memory.Summary, error) {
	if b.s.mem == nil {
		return memory.Summary{}, nil
	}
	return b.s.mem.List(), nil
}

func (b *ControlBridge) MemoryConflicts(ctx context.Context, project string) (control.MemoryConflictsResponse, error) {
	return control.MemoryConflictsShared(b.s.mem, project)
}

func (b *ControlBridge) ResolveMemoryConflict(ctx context.Context, req control.ResolveConflictRequest) (memory.WikiPage, error) {
	pg, err := control.ResolveMemoryConflictShared(b.s.mem, req)
	if err == nil {
		b.s.runOnUI(func() { b.s.invalidate() })
	}
	return pg, err
}

func (b *ControlBridge) MemoryDream(ctx context.Context, req control.DreamRequest) (control.DreamResponse, error) {
	resp, err := control.MemoryDreamShared(b.s.mem, req)
	if err == nil {
		b.s.runOnUI(func() { b.s.invalidate() })
	}
	return resp, err
}

func (b *ControlBridge) MemoryRules(ctx context.Context) (memory.RulesSnapshot, error) {
	if b.s.mem == nil {
		return memory.RulesSnapshot{}, nil
	}
	return b.s.mem.ListRules(), nil
}

func (b *ControlBridge) ToggleMemoryRule(ctx context.Context, id string, enabled *bool) (memory.RuleItem, error) {
	item, err := control.ToggleMemoryRuleShared(b.s.mem, id, enabled)
	if err == nil {
		b.s.runOnUI(func() { b.s.invalidate() })
	}
	return item, err
}

// ---------- Cards ----------

func (b *ControlBridge) ListCards(ctx context.Context) (control.CardsListResponse, error) {
	var resp control.CardsListResponse
	b.s.runOnUI(func() {
		resp = control.CardsListResponse{
			Cards:   b.openCardsLocked(),
			Arrange: b.s.settings.get().Arrange,
		}
	})
	return resp, nil
}

func (b *ControlBridge) OpenCard(ctx context.Context, req control.OpenCardRequest) (control.CardSummary, error) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		return control.CardSummary{}, control.ErrInvalidArg("card id is required")
	}
	var resp control.CardSummary
	b.s.runOnUI(func() {
		f := b.s.openFragment(id, req.Params, "cli")
		resp = control.CardSummary{
			Instance: f.inst,
			ID:       f.id,
			Title:    f.title(),
			Stowed:   f.stowed,
			Params:   req.Params,
		}
	})
	return resp, nil
}

func (b *ControlBridge) CloseCard(ctx context.Context, req control.CloseCardRequest) (control.CloseCardResponse, error) {
	var closed int
	var retErr error
	b.s.runOnUI(func() {
		if req.All {
			all := append([]*fragment(nil), b.s.frags.open...)
			for _, f := range all {
				b.s.closeFragment(f, "cli")
				closed++
			}
			return
		}
		target := strings.TrimSpace(req.ID)
		if target == "" {
			retErr = control.ErrInvalidArg("card id or all=true is required")
			return
		}
		f := b.s.frags.byInst(target)
		if f == nil {
			f = b.s.frags.byID(target)
		}
		if f == nil && !strings.HasPrefix(target, "surface:") {
			f = b.s.frags.byID("surface:" + control.NormalizeSurfaceID(target))
		}
		if f == nil {
			retErr = control.ErrNotFound("card not open: " + target)
			return
		}
		b.s.closeFragment(f, "cli")
		closed = 1
	})
	return control.CloseCardResponse{Closed: closed}, retErr
}

func (b *ControlBridge) ShowCard(ctx context.Context, req control.ShowCardRequest) (control.CardSummary, error) {
	var c card.Card
	if req.Card != nil {
		c = *req.Card
	} else {
		if strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Body) == "" {
			return control.CardSummary{}, control.ErrInvalidArg("card title or body is required")
		}
		c = card.Card{
			Title: strings.TrimSpace(req.Title),
			Tone:  strings.TrimSpace(req.Tone),
			Blocks: []card.Block{
				{Type: "text", Text: strings.TrimSpace(req.Body)},
			},
		}
	}
	b.s.runOnUI(func() {
		b.s.showCard(c)
	})
	return control.CardSummary{
		ID:    "card:inline",
		Title: c.Title,
	}, nil
}

func (b *ControlBridge) ArrangeCards(ctx context.Context, mode string) (control.ArrangeCardsResponse, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if !slices.Contains(Arranges, m) {
		return control.ArrangeCardsResponse{}, control.ErrInvalidArg("invalid arrange mode: " + mode + " (use tidy|stack|group|free)")
	}
	b.s.runOnUI(func() {
		b.s.setArrange(m)
	})
	return control.ArrangeCardsResponse{Arrange: m}, nil
}

// ---------- Addressable Controls & ActionBus (Issue #2) ----------

func (b *ControlBridge) ListControls(ctx context.Context, appID string) (control.ControlsListResponse, error) {
	var (
		snaps  []appkit.ControlSnapshot
		pinned []string
		err    error
	)
	b.s.runOnUI(func() {
		c := b.s.AppContainer()
		snaps, err = c.ListControls(ctx, appID)
		pinned = c.PinnedControls()
	})
	if err != nil {
		return control.ControlsListResponse{}, mapBridgeAppKitErr(err)
	}
	return control.ControlsListResponse{
		Controls: snaps,
		Pinned:   pinned,
		Count:    len(snaps),
	}, nil
}

func (b *ControlBridge) InspectControl(ctx context.Context, controlURI string) (appkit.ControlSnapshot, error) {
	if strings.TrimSpace(controlURI) == "" {
		return appkit.ControlSnapshot{}, control.ErrInvalidArg("control uri is required")
	}
	var (
		snap appkit.ControlSnapshot
		err  error
	)
	b.s.runOnUI(func() {
		snap, err = b.s.AppContainer().InspectControl(ctx, controlURI)
	})
	if err != nil {
		return appkit.ControlSnapshot{}, mapBridgeAppKitErr(err)
	}
	return snap, nil
}

func (b *ControlBridge) InvokeControl(ctx context.Context, req control.ControlInvokeRequest) (appkit.ActionResult, error) {
	c := b.s.AppContainer()
	actx := appkit.WithInvocation(ctx, appkit.InvocationMeta{
		SessionID:  strings.TrimSpace(req.SessionID),
		Principal:  "cli",
		ControlURI: strings.TrimSpace(req.ControlURI),
	})
	var (
		res appkit.ActionResult
		err error
	)
	switch {
	case strings.TrimSpace(req.ActionURI) != "":
		raw := strings.TrimSpace(req.ActionURI)
		if _, _, canon, ok := appkit.ResolveActionURI(req.AppID, raw); ok {
			raw = canon
		}
		res, err = c.Bus().Dispatch(actx, raw, req.Args)
	case strings.TrimSpace(req.ControlURI) != "":
		res, err = c.Bus().InvokeControl(actx, req.ControlURI, req.Args)
	default:
		return appkit.ActionResult{}, control.ErrInvalidArg("provide control_uri or action_uri")
	}
	if err != nil {
		return appkit.ActionResult{}, mapBridgeAppKitErr(err)
	}
	b.s.runOnUI(func() {
		b.s.invalidate()
		b.s.refreshPinDockWindow()
	})
	return res, nil
}

func (b *ControlBridge) PinControl(_ context.Context, controlURI string) (appkit.ControlSnapshot, error) {
	if strings.TrimSpace(controlURI) == "" {
		return appkit.ControlSnapshot{}, control.ErrInvalidArg("control_uri is required")
	}
	var (
		snap appkit.ControlSnapshot
		err  error
	)
	b.s.runOnUI(func() {
		snap, err = b.s.PinControlToDock(controlURI)
	})
	if err != nil {
		return appkit.ControlSnapshot{}, mapBridgeAppKitErr(err)
	}
	return snap, nil
}

func (b *ControlBridge) UnpinControl(_ context.Context, controlURI string) (control.ControlUnpinResponse, error) {
	if strings.TrimSpace(controlURI) == "" {
		return control.ControlUnpinResponse{}, control.ErrInvalidArg("control_uri is required")
	}
	var (
		pinned []string
		err    error
	)
	b.s.runOnUI(func() {
		err = b.s.UnpinControlFromDock(controlURI)
		pinned = b.s.AppContainer().PinnedControls()
	})
	if err != nil {
		return control.ControlUnpinResponse{}, mapBridgeAppKitErr(err)
	}
	return control.ControlUnpinResponse{
		Unpinned: controlURI,
		Pinned:   pinned,
	}, nil
}

func (b *ControlBridge) UndoControl(ctx context.Context, req control.ControlUndoRequest) (appkit.LedgerEntry, error) {
	entry, err := b.s.AppContainer().Bus().Undo(ctx, req.LedgerID, req.AppID)
	if err != nil {
		return appkit.LedgerEntry{}, mapBridgeAppKitErr(err)
	}
	b.s.runOnUI(func() {
		b.s.invalidate()
		b.s.refreshPinDockWindow()
	})
	return entry, nil
}

func mapBridgeAppKitErr(err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), "not found") {
		return control.ErrNotFound(err.Error())
	}
	return control.ErrInvalidArg(err.Error())
}

// ---------- Identity, Multi-Bot, Group & Coordination Live Bridge ----------

func (b *ControlBridge) GetIdentity(ctx context.Context) (control.IdentityResponse, error) {
	var resp control.IdentityResponse
	b.s.runOnUI(func() {
		st := b.s.Settings()
		cfgName := strings.TrimSpace(st.AgentName)
		mach := ResolveMachineAgentName()
		resp = control.IdentityResponse{
			EffectiveName:  st.EffectiveAgentName(),
			ConfiguredName: cfgName,
			MachineName:    mach,
			UsingMachine:   cfgName == "",
			AgentID:        strings.TrimSpace(st.AgentID),
		}
	})
	return resp, nil
}

func (b *ControlBridge) SetIdentity(ctx context.Context, req control.SetIdentityRequest) (control.IdentityResponse, error) {
	next := strings.TrimSpace(req.Name)
	if req.Clear {
		next = ""
	}
	b.s.runOnUI(func() {
		b.s.applyAgentNameSetting(next)
	})
	return b.GetIdentity(ctx)
}

func (b *ControlBridge) ListBots(ctx context.Context, includePrivate bool) (control.BotsListResponse, error) {
	svc := b.s.BotService()
	if svc == nil {
		return control.BotsListResponse{}, control.ErrInternal("bot service unavailable")
	}
	bots := svc.Roster.List(includePrivate)
	return control.BotsListResponse{Bots: bots, Count: len(bots)}, nil
}

func (b *ControlBridge) CreateBot(ctx context.Context, req control.BotCreateRequest) (botroster.BotProfile, error) {
	var (
		out botroster.BotProfile
		err error
	)
	b.s.runOnUI(func() {
		out, _, err = b.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
			Name:           req.Name,
			Handle:         req.Handle,
			Role:           req.Role,
			SystemPrompt:   req.SystemPrompt,
			Private:        req.Private,
			Model:          req.Model,
			Thinking:       req.Thinking,
			WorkDir:        req.WorkDir,
			PermissionMode: req.PermissionMode,
			MCPStates:      req.MCPStates,
			SkillStates:    req.SkillStates,
		})
	})
	if err != nil {
		return botroster.BotProfile{}, control.ErrInvalidArg(err.Error())
	}
	return out, nil
}

func (b *ControlBridge) UpdateBot(ctx context.Context, req control.BotUpdateRequest) (botroster.BotProfile, error) {
	svc := b.s.BotService()
	if svc == nil {
		return botroster.BotProfile{}, control.ErrInternal("bot service unavailable")
	}
	target, ok := svc.Roster.Get(req.ID, true)
	if !ok {
		return botroster.BotProfile{}, control.ErrNotFound("bot not found: " + req.ID)
	}
	var (
		out botroster.BotProfile
		err error
	)
	b.s.runOnUI(func() {
		out, err = b.s.UpdateBotProfileAndSession(target.ID, botroster.UpdateBotPatch{
			Name:           req.Name,
			Handle:         req.Handle,
			Role:           req.Role,
			SystemPrompt:   req.SystemPrompt,
			Private:        req.Private,
			Model:          req.Model,
			Thinking:       req.Thinking,
			WorkDir:        req.WorkDir,
			PermissionMode: req.PermissionMode,
			MCPStates:      req.MCPStates,
			SkillStates:    req.SkillStates,
		})
	})
	if err != nil {
		return botroster.BotProfile{}, control.ErrInvalidArg(err.Error())
	}
	return out, nil
}

func (b *ControlBridge) StopBot(ctx context.Context, id string) (botroster.BotProfile, error) {
	svc := b.s.BotService()
	if svc == nil {
		return botroster.BotProfile{}, control.ErrInternal("bot service unavailable")
	}
	target, ok := svc.Roster.Get(id, true)
	if !ok {
		return botroster.BotProfile{}, control.ErrNotFound("bot not found: " + id)
	}
	bp, err := svc.Roster.Stop(target.ID)
	if err != nil {
		return botroster.BotProfile{}, control.ErrInvalidArg(err.Error())
	}
	b.s.runOnUI(func() { b.s.invalidate() })
	return bp, nil
}

func (b *ControlBridge) DeleteBot(ctx context.Context, id string) (control.DeleteResponse, error) {
	svc := b.s.BotService()
	if svc == nil {
		return control.DeleteResponse{}, control.ErrInternal("bot service unavailable")
	}
	target, ok := svc.Roster.Get(id, true)
	if !ok {
		return control.DeleteResponse{}, control.ErrNotFound("bot not found: " + id)
	}
	var err error
	b.s.runOnUI(func() {
		err = b.s.DeleteSpecialistBotSession(target.ID)
	})
	if err != nil {
		return control.DeleteResponse{}, control.ErrInvalidArg(err.Error())
	}
	return control.DeleteResponse{ID: target.ID, Deleted: true}, nil
}

func (b *ControlBridge) ListGroups(ctx context.Context) (control.GroupsListResponse, error) {
	svc := b.s.BotService()
	if svc == nil {
		return control.GroupsListResponse{}, control.ErrInternal("bot service unavailable")
	}
	grps := svc.Rooms.ListGroups()
	return control.GroupsListResponse{Groups: grps, Count: len(grps)}, nil
}

func (b *ControlBridge) CreateGroup(ctx context.Context, req control.GroupCreateRequest) (botroom.GroupProfile, error) {
	var (
		grp botroom.GroupProfile
		err error
	)
	b.s.runOnUI(func() {
		grp, _, err = b.s.CreateBotGroupSession(botroom.CreateGroupRequest{
			Name:               req.Name,
			Mode:               botroom.ParseRoomMode(req.Mode),
			AdminBotID:         req.AdminBotID,
			MemberIDs:          req.Members,
			ScopeKey:           req.ScopeKey,
			BridgePrivateBrief: req.BridgePrivateBrief,
		})
	})
	if err != nil {
		return botroom.GroupProfile{}, control.ErrInvalidArg(err.Error())
	}
	return grp, nil
}

func (b *ControlBridge) InviteGroupMember(ctx context.Context, req control.GroupMemberRequest) (botroom.GroupProfile, error) {
	svc := b.s.BotService()
	if svc == nil {
		return botroom.GroupProfile{}, control.ErrInternal("bot service unavailable")
	}
	grp, err := svc.Rooms.InviteMember(req.GroupID, req.BotID)
	if err != nil {
		return botroom.GroupProfile{}, control.ErrInvalidArg(err.Error())
	}
	b.s.runOnUI(func() { b.s.invalidate() })
	return grp, nil
}

func (b *ControlBridge) RemoveGroupMember(ctx context.Context, req control.GroupMemberRequest) (botroom.GroupProfile, error) {
	svc := b.s.BotService()
	if svc == nil {
		return botroom.GroupProfile{}, control.ErrInternal("bot service unavailable")
	}
	grp, err := svc.Rooms.RemoveMember(req.GroupID, req.BotID)
	if err != nil {
		return botroom.GroupProfile{}, control.ErrInvalidArg(err.Error())
	}
	b.s.runOnUI(func() { b.s.invalidate() })
	return grp, nil
}

func (b *ControlBridge) PostGroupMessage(ctx context.Context, req control.GroupPostRequest) (control.GroupPostResponse, error) {
	svc := b.s.BotService()
	if svc == nil {
		return control.GroupPostResponse{}, control.ErrInternal("bot service unavailable")
	}
	grp, ok := svc.Rooms.GetGroup(req.GroupID)
	if !ok {
		return control.GroupPostResponse{}, control.ErrNotFound("group not found: " + req.GroupID)
	}
	entry, disp, err := svc.PostToGroup(ctx, req.SenderID, grp.ID, req.Message, req.Intent, req.Targets)
	if err != nil {
		return control.GroupPostResponse{}, control.ErrInvalidArg(err.Error())
	}
	b.s.runOnUI(func() { b.s.invalidate() })
	return control.GroupPostResponse{Entry: entry, Dispatched: disp}, nil
}

func (b *ControlBridge) CoordStatus(ctx context.Context) (botcoord.StatusSnapshot, error) {
	svc := b.s.BotService()
	if svc == nil {
		return botcoord.StatusSnapshot{}, control.ErrInternal("bot service unavailable")
	}
	return svc.Coord.Status()
}

func (b *ControlBridge) CoordWaits(ctx context.Context, botID string) (control.CoordWaitsResponse, error) {
	svc := b.s.BotService()
	if svc == nil {
		return control.CoordWaitsResponse{}, control.ErrInternal("bot service unavailable")
	}
	waits, err := svc.Coord.ListOpenWaits(botID)
	if err != nil {
		return control.CoordWaitsResponse{}, control.ErrInternal(err.Error())
	}
	return control.CoordWaitsResponse{Waits: waits, Count: len(waits)}, nil
}

func (b *ControlBridge) CoordResume(ctx context.Context, workID string) (botcoord.WorkRecord, error) {
	svc := b.s.BotService()
	if svc == nil {
		return botcoord.WorkRecord{}, control.ErrInternal("bot service unavailable")
	}
	wk, err := svc.Coord.ResumeWork(workID)
	if err != nil {
		return botcoord.WorkRecord{}, control.ErrInvalidArg(err.Error())
	}
	b.s.runOnUI(func() { b.s.invalidate() })
	return wk, nil
}

func (b *ControlBridge) CoordStop(ctx context.Context, req control.CoordWorkActionRequest) (control.DeleteResponse, error) {
	svc := b.s.BotService()
	if svc == nil {
		return control.DeleteResponse{}, control.ErrInternal("bot service unavailable")
	}
	if strings.TrimSpace(req.BotID) != "" {
		if err := svc.Coord.StopBotWorks(req.BotID); err != nil {
			return control.DeleteResponse{}, control.ErrInvalidArg(err.Error())
		}
		b.s.runOnUI(func() { b.s.invalidate() })
		return control.DeleteResponse{ID: req.BotID, Deleted: true}, nil
	}
	if strings.TrimSpace(req.WorkID) == "" {
		return control.DeleteResponse{}, control.ErrInvalidArg("work_id or bot_id is required")
	}
	if _, err := svc.Coord.StopWork(req.WorkID); err != nil {
		return control.DeleteResponse{}, control.ErrInvalidArg(err.Error())
	}
	b.s.runOnUI(func() { b.s.invalidate() })
	return control.DeleteResponse{ID: req.WorkID, Deleted: true}, nil
}
