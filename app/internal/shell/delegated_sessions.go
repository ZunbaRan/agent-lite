package shell

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/applog"
	"agentlite/internal/mcpserver"
)

// ==================== INDEPENDENT CHILD SESSIONS (QODER-STYLE) ====================
//
// Persistent, visible Parent -> Child delegated conversations:
//   - Displayed nested under their parent in the sidebar tree ("└ <title>").
//   - Start with a fresh isolated context (self-contained prompt + <delegated_source>).
//   - Persist across turns: parent can read_chat_session, send_message_to_chat_session
//     (preserving child context), wait_chat_sessions (up to 8), and stop_chat_session.
//   - Support "supervise" callback mode ([监督回调]) that wakes the parent session
//     automatically when the child finishes a turn.
//   - Enforce Nested Delegation Guard (off by default, opt-in via Settings) and
//     Sibling Isolation Guard (children cannot directly message sibling threads).

type delegatedState struct {
	mu               sync.Mutex
	waiters          map[chan struct{}]struct{}
	pendingSupervise map[string]bool // childID -> awaiting supervise callback on next TurnDone
}

var (
	delegMu       sync.Mutex
	delegExts     = map[*Shell]*delegatedState{}
	delegChildSeq atomic.Uint64
)

func delegExt(s *Shell) *delegatedState {
	delegMu.Lock()
	st, ok := delegExts[s]
	delegMu.Unlock()
	if ok {
		return st
	}
	delegMu.Lock()
	defer delegMu.Unlock()
	if st, ok = delegExts[s]; ok {
		return st
	}
	st = &delegatedState{
		waiters:          map[chan struct{}]struct{}{},
		pendingSupervise: map[string]bool{},
	}
	delegExts[s] = st
	return st
}

func (s *Shell) broadcastDelegatedChange() {
	st := delegExt(s)
	st.mu.Lock()
	for ch := range st.waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	st.mu.Unlock()
}

func (s *Shell) armSuperviseCallback(childID string, mode string) {
	st := delegExt(s)
	st.mu.Lock()
	if strings.EqualFold(strings.TrimSpace(mode), "supervise") {
		st.pendingSupervise[childID] = true
	} else if strings.EqualFold(strings.TrimSpace(mode), "none") {
		delete(st.pendingSupervise, childID)
	}
	st.mu.Unlock()
}

func (s *Shell) consumeSuperviseCallback(childID string) bool {
	st := delegExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.pendingSupervise[childID] {
		delete(st.pendingSupervise, childID)
		return true
	}
	return false
}

// CheckDelegationPolicyForSession is invoked from BeforeToolCall with the exact
// calling sessionID. It injects caller_session_id for chat session tools and
// enforces Nested Delegation + Sibling Isolation guards.
func (s *Shell) CheckDelegationPolicyForSession(sessionID, toolName string, input map[string]any) (block bool, reason string) {
	base := normalizedToolName(toolName)
	action := ""
	if input != nil {
		if a, ok := input["action"].(string); ok {
			action = strings.ToLower(strings.TrimSpace(a))
		}
	}
	if base == "project_thread" {
		if sessionID == "" {
			sessionID = mainSessionID
		}
		if input != nil {
			if cur, _ := input["caller_session_id"].(string); strings.TrimSpace(cur) == "" {
				input["caller_session_id"] = sessionID
			}
		}
		if action == "spawn" || action == "create" {
			var callerRel string
			var nestedAllowed bool
			s.runOnUI(func() {
				if r := s.sessionByID(sessionID); r != nil {
					callerRel = r.RelationKind
				}
				if s.settings != nil {
					nestedAllowed = s.settings.get().NestedDelegation
				}
			})
			if callerRel == RelProjectThread && !nestedAllowed {
				return true, "Project sub-threads cannot spawn nested sub-threads unless nested delegation is enabled; complete the task directly or report back to the Project Coordinator."
			}
		}
		return false, ""
	}
	isCreate := base == "create_chat_session" || (base == "chat_session" && (action == "create" || action == "spawn"))
	isSend := base == "send_message_to_chat_session" || (base == "chat_session" && (action == "send" || action == "message"))
	if !isCreate && !isSend {
		return false, ""
	}
	if sessionID == "" {
		sessionID = mainSessionID
	}
	if input != nil {
		if cur, _ := input["caller_session_id"].(string); strings.TrimSpace(cur) == "" {
			input["caller_session_id"] = sessionID
		}
	}

	var caller *SessionRecord
	var nestedAllowed bool
	s.runOnUI(func() {
		if r := s.sessionByID(sessionID); r != nil {
			cp := *r
			caller = &cp
		}
		if s.settings != nil {
			nestedAllowed = s.settings.get().NestedDelegation
		}
	})

	if isCreate {
		if caller == nil || (caller.Kind != "workbench" && caller.ID != mainSessionID && !caller.IsMainBot()) {
			return true, "Independent child sessions (父子线程) can only be spawned from Workbench (workspace) sessions or the Main Chief Agent (main), not from non-main side/specialist Bot threads."
		}
		if caller.RelationKind == "delegated" && !nestedAllowed {
			return true, "Nested delegation is disabled (chatSession.nestedDelegation=false): delegated child sessions cannot spawn further child sessions. Ask the user to enable 「允许多层委派」 in Settings → Developer Mode, or execute the work directly."
		}
		return false, ""
	}

	if isSend && caller != nil && caller.RelationKind == "delegated" {
		targetID := ""
		if input != nil {
			targetID, _ = input["session_id"].(string)
		}
		targetID = strings.TrimSpace(targetID)
		if targetID != "" && targetID != caller.ParentID {
			isOwnChild := false
			s.runOnUI(func() {
				if tr := s.sessionByID(targetID); tr != nil && tr.ParentID == caller.ID {
					isOwnChild = true
				}
			})
			if !isOwnChild {
				return true, fmt.Sprintf("Sibling isolation: delegated child session %q cannot message sibling session %q directly. Report back to parent %q instead.", caller.ID, targetID, caller.ParentID)
			}
		}
	}
	return false, ""
}

// delegatedChildrenOf returns direct delegated (and forked) child sessions of
// parentID sorted newest-first for Qoder-style sidebar tree nesting.
func (s *Shell) delegatedChildrenOf(parentID string) []SessionRecord {
	if parentID == "" {
		return nil
	}
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.ParentID == parentID && r.RelationKind == "delegated" {
			out = append(out, r)
		}
	}
	return out
}

// isSessionRunningLocked reports whether sessionID currently has an active turn.
// Must be called on the UI thread.
func (s *Shell) isSessionRunningLocked(sessionID string) bool {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	if s.activeSessID() == sessionID {
		return s.chat.running
	}
	if st := s.sess.cache[sessionID]; st != nil {
		return st.running
	}
	return false
}

func (s *Shell) sessionMsgsLocked(sessionID string) []*message {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	if s.activeSessID() == sessionID {
		return s.chat.msgs
	}
	if st := s.sess.cache[sessionID]; st != nil {
		return st.msgs
	}
	return nil
}

func (s *Shell) sessionInfoLocked(rec SessionRecord) mcpserver.ChatSessionInfo {
	running := s.isSessionRunningLocked(rec.ID)
	state := "ready"
	if running {
		state = "running"
	}
	msgs := s.sessionMsgsLocked(rec.ID)
	lastReply := rec.Preview
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m != nil && m.role == roleAgent && strings.TrimSpace(m.text) != "" {
			lastReply = oneLine(m.text, 220)
			break
		}
	}
	msgCount := rec.MsgCount
	if len(msgs) > msgCount {
		msgCount = len(msgs)
	}
	return mcpserver.ChatSessionInfo{
		SessionID:    rec.ID,
		ParentID:     rec.ParentID,
		RelationKind: rec.RelationKind,
		Kind:         rec.Kind,
		Title:        rec.Title,
		State:        state,
		CallbackMode: rec.CallbackMode,
		WorkDir:      rec.WorkDir,
		Model:        rec.Model,
		MsgCount:     msgCount,
		Unread:       rec.Unread,
		LastReply:    lastReply,
		UpdatedAt:    rec.UpdatedAt.Format(time.RFC3339),
	}
}

// CreateDelegatedChatSession creates a persistent independent child session
// attached under CallerSessionID and immediately starts executing req.Prompt
// inside an isolated runtime without disturbing the user's active view.
func (s *Shell) CreateDelegatedChatSession(ctx context.Context, req mcpserver.CreateChatSessionRequest) (mcpserver.ChatSessionInfo, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return mcpserver.ChatSessionInfo{}, fmt.Errorf("prompt is required")
	}
	// Independent child sessions (父子线程) belong to Workspace (workbench) mode.
	kind := "workbench"
	cbMode := strings.ToLower(strings.TrimSpace(req.CallbackMode))
	if cbMode != "none" {
		cbMode = "supervise"
	}

	var (
		rec         SessionRecord
		parentTitle string
		turnCtx     string
		createErr   error
	)

	s.runOnUI(func() {
		callerID := strings.TrimSpace(req.CallerSessionID)
		if callerID == "" {
			callerID = s.activeSessID()
		}
		if callerID == "" {
			callerID = mainSessionID
		}
		caller := s.sessionByID(callerID)
		if caller == nil || (caller.Kind != "workbench" && caller.ID != mainSessionID && !caller.IsMainBot()) {
			createErr = fmt.Errorf("independent child sessions (父子线程) are only available from workbench sessions or main chief agent")
			return
		}
		parentTitle = caller.Title
		if caller.RelationKind == "delegated" && (s.settings == nil || !s.settings.get().NestedDelegation) {
			createErr = fmt.Errorf("nested delegation is disabled: enable 「允许多层委派」 in Settings → Developer Mode first")
			return
		}

		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = oneLine(prompt, 24)
		}
		if title == "" {
			title = s.tr("独立子会话", "Child Session")
		}
		now := time.Now()
		if s.data != nil {
			now = s.data.Now()
		}
		seq := delegChildSeq.Add(1)
		id := fmt.Sprintf("child-%d-%d", now.Unix(), seq)
		workDir := strings.TrimSpace(req.WorkDir)
		if workDir == "" {
			workDir = s.explicitBoundWorkDir(s.sessionByID(callerID))
		}
		var mounts []string
		if p := strings.TrimSpace(req.Project); p != "" {
			mounts = []string{p}
		}
		rec = SessionRecord{
			ID:              id,
			Kind:            kind,
			Title:           title,
			Project:         strings.TrimSpace(req.Project),
			MountedProjects: mounts,
			ParentID:        callerID,
			RelationKind:    "delegated",
			CallbackMode:    cbMode,
			WorkDir:         workDir,
			Model:           strings.TrimSpace(req.Model),
			Thinking:        strings.TrimSpace(req.Thinking),
			Preview:         oneLine(prompt, 80),
			MsgCount:        1,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if s.sess.cache == nil {
			s.sess.cache = map[string]*cachedChatState{}
		}
		s.sess.cache[id] = &cachedChatState{
			msgs: []*message{
				{id: s.nextMsgID(), role: roleUser, text: prompt, done: true, createdAt: now},
			},
			running: true,
		}
		s.sess.records = append(s.sess.records, rec)
		turnCtx, _ = s.assembleTurnContext(id, prompt)
		s.saveSessions()
		s.invalidate()
	})
	if createErr != nil {
		return mcpserver.ChatSessionInfo{}, createErr
	}

	s.armSuperviseCallback(rec.ID, cbMode)
	applog.Info("session", "delegated_create",
		"child", rec.ID,
		"parent", rec.ParentID,
		"kind", rec.Kind,
		"title", rec.Title,
		"callback_mode", cbMode,
	)

	// Build self-contained wire prompt with unified session context ([context],
	// [session_lang], [session_context]/[active_rules], [auto_recall]) + <delegated_source>.
	wirePrompt := fmt.Sprintf(
		"%s<delegated_source>\nparent_session_id: %s\nparent_title: %s\nchild_session_id: %s\n</delegated_source>\n\n%s",
		turnCtx, rec.ParentID, parentTitle, rec.ID, prompt,
	)

	// Dispatch asynchronously on the child's isolated runtime.
	go s.dispatchToSessionRuntime(rec.ID, wirePrompt, false, true)

	var info mcpserver.ChatSessionInfo
	s.runOnUI(func() {
		if r := s.sessionByID(rec.ID); r != nil {
			info = s.sessionInfoLocked(*r)
		} else {
			info = s.sessionInfoLocked(rec)
		}
	})
	return info, nil
}

// SendMessageToChatSession sends a follow-up prompt to an existing persistent
// child session, preserving its full conversation history.
func (s *Shell) SendMessageToChatSession(ctx context.Context, req mcpserver.SendChatSessionMessageRequest) (mcpserver.SendChatSessionMessageResult, error) {
	sessID := strings.TrimSpace(req.SessionID)
	prompt := strings.TrimSpace(req.Prompt)
	if sessID == "" || prompt == "" {
		return mcpserver.SendChatSessionMessageResult{}, fmt.Errorf("session_id and prompt are required")
	}

	var (
		res     mcpserver.SendChatSessionMessageResult
		sendErr error
		queued  bool
		cbMode  string
		turnCtx string
	)
	s.runOnUI(func() {
		if sendErr = s.taskControlError(sessID); sendErr != nil {
			return
		}
		rec := s.sessionByID(sessID)
		if rec == nil {
			sendErr = fmt.Errorf("session %q not found", sessID)
			return
		}
		callerID := strings.TrimSpace(req.CallerSessionID)
		if callerID != "" {
			if caller := s.sessionByID(callerID); caller != nil && caller.RelationKind == "delegated" {
				if sessID != caller.ParentID && rec.ParentID != caller.ID {
					sendErr = fmt.Errorf("sibling isolation: child session %q cannot message %q", callerID, sessID)
					return
				}
			}
		}

		cbMode = strings.ToLower(strings.TrimSpace(req.CallbackMode))
		if cbMode == "supervise" || cbMode == "none" {
			rec.CallbackMode = cbMode
		} else {
			cbMode = rec.CallbackMode
		}

		now := time.Now()
		if s.data != nil {
			now = s.data.Now()
		}
		isActive := s.activeSessID() == sessID
		if isActive {
			queued = s.chat.running
			s.addMsg(&message{role: roleUser, text: prompt, done: true})
			s.chat.running = true
			if !queued {
				s.beginStreamTurn()
			}
			s.markLatestUserMsgShimmer()
		} else {
			if s.sess.cache == nil {
				s.sess.cache = map[string]*cachedChatState{}
			}
			st := s.sess.cache[sessID]
			if st == nil {
				st = &cachedChatState{}
				s.sess.cache[sessID] = st
			}
			queued = st.running
			st.msgs = append(st.msgs, &message{
				id:        s.nextMsgID(),
				role:      roleUser,
				text:      prompt,
				done:      true,
				createdAt: now,
			})
			st.running = true
		}
		rec.UpdatedAt = now
		rec.MsgCount++
		rec.Preview = oneLine(prompt, 80)
		turnCtx, _ = s.assembleTurnContext(sessID, prompt)
		s.saveSessions()
		s.invalidate()

		res = mcpserver.SendChatSessionMessageResult{
			SessionID: rec.ID,
			Title:     rec.Title,
			State:     "running",
			Queued:    queued,
		}
	})
	if sendErr != nil {
		return mcpserver.SendChatSessionMessageResult{}, sendErr
	}

	if cbMode != "" {
		s.armSuperviseCallback(sessID, cbMode)
	}
	applog.Info("session", "delegated_send", "session", sessID, "queued", queued, "callback_mode", cbMode)

	go s.dispatchToSessionRuntime(sessID, turnCtx+prompt, queued, false)
	return res, nil
}

// dispatchToSessionRuntime spawns/binds the session's dedicated backend and
// sends prompt (or FollowUp when queued=true). Runs on a background goroutine.
func (s *Shell) dispatchToSessionRuntime(sessID, wirePrompt string, queued, isNew bool) {
	s.dispatchMediaToSessionRuntime(sessID, wirePrompt, queued, isNew, false, nil, promptMedia{})
}

// dispatchMediaToSessionRuntime also hands over the attachments of m, the
// message shown for the prompt, and archives them once they are taken. steer
// puts the prompt into the running turn, or queues it where that fails.
func (s *Shell) dispatchMediaToSessionRuntime(sessID, wirePrompt string, queued, isNew, steer bool, m *message, media promptMedia) {
	mu := s.sessionLock(sessID)
	mu.Lock()
	defer mu.Unlock()

	b := s.backendForSession(sessID)
	if b == nil {
		if !media.empty() {
			s.onMainNoInv(m.finishMediaWrite)
		}
		s.onDelegatedDispatchError(sessID, "no agent backend available")
		return
	}

	if isNew {
		if sc, ok := b.(agent.SessionController); ok {
			var title string
			s.runOnUI(func() {
				if r := s.sessionByID(sessID); r != nil {
					title = r.Title
				}
			})
			if sf, err := sc.NewSessionFile(title); err == nil && sf != "" {
				s.markSessionBackendBound(sessID, sf)
				s.onMain(func() {
					if r := s.sessionByID(sessID); r != nil {
						r.SessionFile = sf
						s.saveSessions()
					}
				})
			}
		}
	}

	var prior map[string]bool
	sc, _ := b.(agent.SessionController)
	if !media.empty() {
		prior = priorUserEntries(sc)
	}
	multi, _ := b.(agent.SteeringController)
	var err error
	switch {
	case steer && multi != nil && multi.Steer(wirePrompt, media.imgs) == nil:
	case queued && multi != nil:
		err = multi.FollowUp(wirePrompt, media.imgs)
	case len(media.imgs) > 0 && multi != nil:
		err = multi.PromptWithImages(wirePrompt, media.imgs)
	default:
		err = b.Prompt(wirePrompt)
	}
	if err == nil && !media.empty() {
		s.userPromptAccepted(sessID, m, sc, prior, media.imgs, media.files)
	}
	if err != nil {
		if !media.empty() {
			s.onMainNoInv(m.finishMediaWrite)
		}
		applog.Error("session", "delegated_dispatch_err", "session", sessID, "err", err)
		s.onDelegatedDispatchError(sessID, err.Error())
	}
}

func (s *Shell) onDelegatedDispatchError(sessID, errText string) {
	s.onMain(func() {
		if l := s.taskLive[sessID]; l != nil {
			// The turn never started, so no start event will follow. Its
			// cleanup below must not be mistaken for an earlier turn's tail.
			l.awaitingStart = false
		}
		s.observeTaskEvent(sessID, agent.Event{Kind: agent.Error})
		if s.activeSessID() == sessID {
			s.chat.running = false
			s.notice(errText, true)
			s.notifyStreamTurnDone()
			s.notifyStreamRunStateChange()
		} else if st := s.sess.cache[sessID]; st != nil {
			st.running = false
			st.msgs = append(st.msgs, &message{
				id:        s.nextMsgID(),
				role:      roleNotice,
				text:      errText,
				isErr:     true,
				done:      true,
				createdAt: time.Now(),
			})
		}
		s.onDelegatedTurnFinishedLocked(sessID, false, errText)
		s.invalidate()
	})
}

// ReadChatSession reads a session's status and recent messages cleanly.
func (s *Shell) ReadChatSession(ctx context.Context, sessionID string, limit int) (mcpserver.ChatSessionReadResult, error) {
	if limit <= 0 {
		limit = 20
	}
	var (
		res     mcpserver.ChatSessionReadResult
		readErr error
	)
	s.runOnUI(func() {
		rec := s.sessionByID(sessionID)
		if rec == nil {
			readErr = fmt.Errorf("session %q not found", sessionID)
			return
		}
		info := s.sessionInfoLocked(*rec)
		rawMsgs := s.sessionMsgsLocked(sessionID)
		out := make([]mcpserver.ChatSessionMessage, 0, len(rawMsgs))
		for _, m := range rawMsgs {
			if m == nil || m.role == roleStep || strings.TrimSpace(m.text) == "" {
				continue
			}
			roleStr := "assistant"
			switch m.role {
			case roleUser:
				roleStr = "user"
			case roleNotice:
				roleStr = "notice"
			}
			out = append(out, mcpserver.ChatSessionMessage{
				ID:          m.id,
				Role:        roleStr,
				Text:        m.text,
				Done:        m.done,
				Provisional: m.provisional,
			})
		}
		if len(out) > limit {
			out = out[len(out)-limit:]
		}
		res = mcpserver.ChatSessionReadResult{
			ChatSessionInfo: info,
			Messages:        out,
		}
	})
	return res, readErr
}

// ListChatSessions lists discoverable sessions (optionally filtered by parentID).
func (s *Shell) ListChatSessions(ctx context.Context, parentID string, limit int) ([]mcpserver.ChatSessionInfo, error) {
	if limit <= 0 {
		limit = 20
	}
	var out []mcpserver.ChatSessionInfo
	s.runOnUI(func() {
		for _, r := range s.sess.records {
			if r.RelationKind == "side_task" {
				continue
			}
			if parentID != "" && r.ParentID != parentID {
				continue
			}
			out = append(out, s.sessionInfoLocked(r))
			if len(out) >= limit {
				break
			}
		}
	})
	return out, nil
}

// WaitChatSessions blocks until any or all target sessions reach "ready" state
// (or until timeout / context cancellation). Zero busy-polling.
func (s *Shell) WaitChatSessions(ctx context.Context, sessionIDs []string, timeout time.Duration, mode string) (mcpserver.WaitChatSessionsResult, error) {
	if len(sessionIDs) == 0 {
		return mcpserver.WaitChatSessionsResult{}, fmt.Errorf("session_ids is required")
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}

	st := delegExt(s)
	ch := make(chan struct{}, 1)
	st.mu.Lock()
	st.waiters[ch] = struct{}{}
	st.mu.Unlock()
	defer func() {
		st.mu.Lock()
		delete(st.waiters, ch)
		st.mu.Unlock()
	}()

	check := func() (infos []mcpserver.ChatSessionInfo, done bool) {
		s.runOnUI(func() {
			readyCount := 0
			for _, id := range sessionIDs {
				rec := s.sessionByID(strings.TrimSpace(id))
				if rec == nil {
					infos = append(infos, mcpserver.ChatSessionInfo{SessionID: id, State: "not_found"})
					readyCount++
					continue
				}
				info := s.sessionInfoLocked(*rec)
				infos = append(infos, info)
				if info.State != "running" {
					// Explicit wait already observed this child's terminal state;
					// consume any pending supervise callback so the parent isn't
					// woken redundantly after wait returns.
					s.consumeSuperviseCallback(rec.ID)
					readyCount++
				}
			}
			if mode == "any" {
				done = readyCount > 0
			} else {
				done = readyCount >= len(sessionIDs)
			}
		})
		return infos, done
	}

	if infos, done := check(); done {
		return mcpserver.WaitChatSessionsResult{TimedOut: false, Sessions: infos}, nil
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ch:
			if infos, done := check(); done {
				return mcpserver.WaitChatSessionsResult{TimedOut: false, Sessions: infos}, nil
			}
		case <-timer.C:
			infos, _ := check()
			return mcpserver.WaitChatSessionsResult{TimedOut: true, Sessions: infos}, nil
		case <-ctx.Done():
			infos, _ := check()
			return mcpserver.WaitChatSessionsResult{TimedOut: true, Sessions: infos}, ctx.Err()
		}
	}
}

// StopChatSession aborts an in-flight turn on sessionID cleanly without losing history.
func (s *Shell) StopChatSession(ctx context.Context, sessionID string) (mcpserver.ChatSessionInfo, error) {
	var (
		info    mcpserver.ChatSessionInfo
		stopErr error
		backend agent.Backend
	)
	s.runOnUI(func() {
		rec := s.sessionByID(sessionID)
		if rec == nil {
			stopErr = fmt.Errorf("session %q not found", sessionID)
			return
		}
		if s.activeSessID() == sessionID {
			s.stopActiveTurn()
		} else if st := s.sess.cache[sessionID]; st != nil {
			// Mirror stopActiveTurn: a background approval must not keep
			// its confirmForSession caller blocked after the stop.
			for _, m := range st.msgs {
				if m.confirm != nil && m.confirm.state == confirmPending {
					s.answerConfirm(m.confirm, false)
				}
				if m.role == roleAgent && !m.done {
					m.done = true
				}
			}
			st.running = false
			st.tool = ""
		}
		backend = s.backendForSession(sessionID)
		info = s.sessionInfoLocked(*rec)
		s.invalidate()
	})
	if stopErr != nil {
		return mcpserver.ChatSessionInfo{}, stopErr
	}
	if backend != nil {
		go func(b agent.Backend) { _ = b.Abort() }(backend)
	}
	s.broadcastDelegatedChange()
	applog.Info("session", "delegated_stop", "session", sessionID)
	return info, nil
}

// delegatedTurnStatus is the 执行结果 line of a [监督回调]. errText is the
// error the child's turn reported (see takeTurnError); a turn that reported
// one is never "成功完成", even when it was also cut short.
func delegatedTurnStatus(aborted bool, errText string) string {
	switch {
	case strings.TrimSpace(errText) != "":
		return "执行出错: " + oneLine(errText, 120)
	case aborted:
		return "已中止"
	default:
		return "成功完成"
	}
}

// onDelegatedTurnFinishedLocked must be called on the UI thread whenever a
// session finishes a turn (at TurnDone, with the error the turn reported, or
// when dispatching the turn failed). It notifies WaitChatSessions
// waiters, marks unread if backgrounded, and fires a [监督回调] wakeup into the
// parent session when CallbackMode == "supervise".
func (s *Shell) onDelegatedTurnFinishedLocked(sessID string, aborted bool, errText string) {
	s.broadcastDelegatedChange()
	s.onClaudeProjectTurnFinishedLocked(sessID, aborted, errText)
	if l := s.taskLive[sessID]; l != nil && l.active != nil && !l.awaitingStart {
		// While awaitingStart is set this settle belongs to an earlier turn
		// that was still winding down; it must not close the remote turn
		// that was dispatched after it.
		s.finishTaskCommand(l, aborted, errText)
	}

	rec := s.sessionByID(sessID)
	if rec == nil || rec.RelationKind != "delegated" {
		return
	}
	if s.activeSessID() != sessID {
		rec.Unread = true
		s.saveSessions()
	}

	if !s.consumeSuperviseCallback(sessID) {
		return
	}
	parentID := strings.TrimSpace(rec.ParentID)
	if parentID == "" || s.quitting {
		return
	}
	if s.sessionByID(parentID) == nil {
		return
	}

	statusStr := delegatedTurnStatus(aborted, errText)

	excerpt := ""
	msgs := s.sessionMsgsLocked(sessID)
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m != nil && m.role == roleAgent && strings.TrimSpace(m.text) != "" {
			excerpt = oneLine(m.text, 240)
			break
		}
	}

	cbText := fmt.Sprintf(
		"[监督回调] 你委派的独立子会话本轮已结束。\n\n目标会话: %s\n会话 ID: %s\n执行结果: %s\n完成时间: %s",
		rec.Title, rec.ID, statusStr, time.Now().Format(time.RFC3339),
	)
	if excerpt != "" {
		cbText += "\n结果摘要: " + excerpt
	}
	cbText += "\n\n你可以使用 chat_session(action:\"read\", session_id:\"" + rec.ID + "\") 查看完整对话，或使用 chat_session(action:\"send\", session_id:\"" + rec.ID + "\", prompt:\"...\") 继续追加指令。"

	applog.Info("session", "supervise_callback", "child", rec.ID, "parent", parentID, "status", statusStr)

	s.startCallbackTurnLocked(parentID, cbText)
}

// startCallbackTurnLocked gives sessID a turn that the user did not type, or
// queues the text behind the turn it is running. Call it on the UI thread.
func (s *Shell) startCallbackTurnLocked(sessID, wireText string) {
	running := s.isSessionRunningLocked(sessID)
	if s.activeSessID() == sessID {
		s.chat.running = true
		if !running {
			s.beginStreamTurn()
		}
	} else if st := s.sess.cache[sessID]; st != nil {
		st.running = true
	}
	go s.dispatchToSessionRuntime(sessID, wireText, running, false)
}
