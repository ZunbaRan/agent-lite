package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bgmgr"
	"agentlite/internal/bus"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/sandbox"
	"agentlite/internal/theme"
)

// BackendFactory constructs an isolated agent.Backend for a concurrent session
// (e.g. a Side Chat with its own <workspace>/sessions/<id>/ and bg_artifacts/).
type BackendFactory func(sessionID, sessionDir, bgArtifactDir string) (agent.Backend, error)

// isSessionIdleForTaskRelayLocked reports whether sid can take a remote
// command now: no turn is marked running, and any backend already attached
// to it has stopped working. A stopped turn clears the running flag at once
// while its backend is still winding down, and a prompt sent then would join
// the aborted run. It never spawns a backend. Call it on the UI thread.
func (s *Shell) isSessionIdleForTaskRelayLocked(sid string) bool {
	if s.isSessionRunningLocked(sid) {
		return false
	}
	var b agent.Backend
	if sid == "" || sid == mainSessionID || s.backendFactory == nil {
		b = s.backend
	} else {
		s.sessRT.mu.Lock()
		b = s.sessRT.backends[sid]
		s.sessRT.mu.Unlock()
	}
	return b == nil || b.Status() != agent.Busy
}

// backendForSession returns the dedicated agent.Backend for sessionID.
// Main Chat uses s.backend; Side Chats lazily spawn isolated runtimes when
// s.backendFactory is configured so switching sessions NEVER aborts running turns
// and background workers wake up their originating session directly.
//
// It fails closed: when a side session's runtime cannot be spawned it returns
// nil (never the Main Chat's backend, which would silently run the session's
// work in the main conversation), shows the error in that session once per
// failure episode, and retries the factory after sessionBackendRetryBackoff.
// Callers must handle nil; promptSessionBackend and sessionBackendUnavailable
// turn it into a SessionBackendError.
func (s *Shell) backendForSession(sessionID string) agent.Backend {
	if sessionID == "" || sessionID == mainSessionID {
		return s.backend
	}
	if isSyncedRec(s.sessionByID(sessionID)) {
		return s.syncedBackend(sessionID)
	}
	if s.backendFactory == nil {
		return s.backend
	}
	s.sessRT.mu.Lock()
	if s.sessRT.backends == nil {
		s.sessRT.backends = map[string]agent.Backend{}
	}
	if b, ok := s.sessRT.backends[sessionID]; ok {
		s.sessRT.mu.Unlock()
		return b
	}
	s.sessRT.mu.Unlock()

	if s.recentBackendSpawnFailure(sessionID) != nil {
		return nil
	}
	var sessDir, bgDir string
	if s.mem != nil {
		if d, err := s.mem.SessionDir(sessionID); err == nil {
			sessDir = d
			bgDir = d + "/bg_artifacts"
		}
	}
	b, err := s.backendFactory(sessionID, sessDir, bgDir)
	if err == nil && b == nil {
		err = errNilSessionBackend
	}
	if err != nil {
		log.Printf("shell: spawn concurrent runtime for %s failed: %v (no fallback to the main runtime; retry in %s)", sessionID, err, sessionBackendRetryBackoff)
		s.noteBackendSpawnFailure(sessionID, err)
		return nil
	}
	s.clearBackendSpawnFailure(sessionID)

	s.sessRT.mu.Lock()
	if existing, ok := s.sessRT.backends[sessionID]; ok {
		s.sessRT.mu.Unlock()
		if b != nil {
			go b.Close()
		}
		return existing
	}
	if s.sessRT.backends == nil {
		s.sessRT.backends = map[string]agent.Backend{}
	}
	s.sessRT.backends[sessionID] = b
	s.sessRT.mu.Unlock()

	if effModel, effThinking := s.EffectiveSessionModelThinking(sessionID); effModel != "" || effThinking != "" {
		_ = b.SetModel(effModel, effThinking)
	}

	go s.pumpSessionEvents(sessionID, b)
	return b
}

// sessionLock returns a stable per-session mutex used to serialize cold
// SwitchSession/NewSessionFile calls against Prompt/FollowUp/Steer dispatches.
func (s *Shell) sessionLock(sessionID string) *sync.Mutex {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	s.sessRT.mu.Lock()
	defer s.sessRT.mu.Unlock()
	if s.sessRT.sessionMu == nil {
		s.sessRT.sessionMu = map[string]*sync.Mutex{}
	}
	m, ok := s.sessRT.sessionMu[sessionID]
	if !ok {
		m = &sync.Mutex{}
		s.sessRT.sessionMu[sessionID] = m
	}
	return m
}

// beginSessionInit registers a completion barrier for an asynchronous cold
// SwitchSession/NewSessionFile on sessionID so any immediate Prompt waits
// cleanly instead of racing and getting aborted.
func (s *Shell) beginSessionInit(sessionID string) func() {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	ch := make(chan struct{})
	s.sessRT.mu.Lock()
	if s.sessRT.pendingInit == nil {
		s.sessRT.pendingInit = map[string]chan struct{}{}
	}
	prev := s.sessRT.pendingInit[sessionID]
	s.sessRT.pendingInit[sessionID] = ch
	s.sessRT.mu.Unlock()
	if prev != nil {
		<-prev
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			s.sessRT.mu.Lock()
			if s.sessRT.pendingInit[sessionID] == ch {
				delete(s.sessRT.pendingInit, sessionID)
			}
			s.sessRT.mu.Unlock()
			close(ch)
		})
	}
}

// waitSessionReady blocks until any in-flight cold SwitchSession/NewSessionFile
// for sessionID has completed.
func (s *Shell) waitSessionReady(sessionID string) {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	for {
		s.sessRT.mu.Lock()
		ch := s.sessRT.pendingInit[sessionID]
		s.sessRT.mu.Unlock()
		if ch == nil {
			return
		}
		<-ch
	}
}

func (s *Shell) markSessionBackendBound(sessionID, file string) {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	if file == "" {
		file = "_live_"
	} else {
		file = filepath.Clean(file)
	}
	s.sessRT.mu.Lock()
	if s.sessRT.loadedFile == nil {
		s.sessRT.loadedFile = map[string]string{}
	}
	s.sessRT.loadedFile[sessionID] = file
	s.sessRT.mu.Unlock()
}

func (s *Shell) sessionBackendBound(sessionID string) (string, bool) {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	s.sessRT.mu.Lock()
	defer s.sessRT.mu.Unlock()
	f, ok := s.sessRT.loadedFile[sessionID]
	return f, ok
}

// RestartSessionBackend tears down and re-spawns the dedicated backend for
// sessID so dynamic Cwd changes (e.g. enabling or disabling a Git Worktree)
// take effect immediately while resuming the session's persisted JSONL history.
func (s *Shell) RestartSessionBackend(sessID string) {
	if s == nil {
		return
	}
	if sessID == "" {
		sessID = s.sess.activeID
	}
	if sessID == "" || sessID == mainSessionID || s.backendFactory == nil || isSyncedRec(s.sessionByID(sessID)) {
		return
	}
	s.sessRT.mu.Lock()
	oldB, ok := s.sessRT.backends[sessID]
	delete(s.sessRT.backends, sessID)
	delete(s.sessRT.loadedFile, sessID)
	s.sessRT.mu.Unlock()
	if ok && oldB != nil {
		go oldB.Close()
	}

	b := s.backendForSession(sessID)
	if b == nil {
		return
	}
	rec := s.sessionByID(sessID)
	effModel, effThinking := s.EffectiveSessionModelThinking(sessID)
	if sc, ok := b.(agent.SessionController); ok && rec != nil && strings.TrimSpace(rec.SessionFile) != "" {
		file := rec.SessionFile
		if _, err := os.Stat(file); err == nil {
			doneInit := s.beginSessionInit(sessID)
			go func() {
				mu := s.sessionLock(sessID)
				mu.Lock()
				defer mu.Unlock()
				defer doneInit()
				if _, err := sc.SwitchSession(file); err == nil {
					s.markSessionBackendBound(sessID, file)
					s.captureBackendInterruptedTurn(sessID, b)
				}
				if effModel != "" || effThinking != "" {
					_ = b.SetModel(effModel, effThinking)
				}
			}()
			return
		}
	}
	s.markSessionBackendBound(sessID, "")
	if effModel != "" || effThinking != "" {
		_ = b.SetModel(effModel, effThinking)
	}
}

// LookupBGTaskOutput searches Main Chat and every concurrent session backend
// for a background task's persisted deliverable path (wired to MCP bg_task_read).
func (s *Shell) LookupBGTaskOutput(taskID string) (string, bool) {
	if s == nil || strings.TrimSpace(taskID) == "" {
		return "", false
	}
	for _, t := range s.allBGTasks() {
		if t.ID == taskID && strings.TrimSpace(t.OutputFile) != "" {
			return t.OutputFile, true
		}
	}
	return "", false
}

// UpdateAllBackendsEnv propagates an environment update (e.g. updated
// DEEPSEEK_API_KEY) to every live concurrent sub-session backend.
func (s *Shell) UpdateAllBackendsEnv(k, v string) {
	if s == nil {
		return
	}
	type envSetter interface {
		SetEnv(k, v string)
	}
	s.sessRT.mu.Lock()
	var list []agent.Backend
	for _, b := range s.sessRT.backends {
		if b != nil {
			list = append(list, b)
		}
	}
	s.sessRT.mu.Unlock()
	for _, b := range list {
		if es, ok := b.(envSetter); ok {
			es.SetEnv(k, v)
		}
	}
}

// TriggerSchedule invokes scheduleFired on the main thread (used by MCP
// schedule_manage(action="run_now") to actually execute triggered tasks).
func (s *Shell) TriggerSchedule(sc apps.ScheduledTask) {
	if s == nil {
		return
	}
	s.onMain(func() {
		s.scheduleFired(sc)
	})
}

// hasDedicatedRuntime reports whether sessionID has its own isolated backend.
func (s *Shell) hasDedicatedRuntime(sessionID string) bool {
	if sessionID == "" || sessionID == mainSessionID {
		return s.backendFactory != nil
	}
	s.sessRT.mu.Lock()
	defer s.sessRT.mu.Unlock()
	_, ok := s.sessRT.backends[sessionID]
	return ok
}

// closeSessionRuntime shuts down a side chat's isolated runtime when deleted.
func (s *Shell) closeSessionRuntime(sessionID string) {
	if sessionID == "" || sessionID == mainSessionID {
		return
	}
	s.closeSessionPTY(sessionID)
	s.sessRT.mu.Lock()
	b, ok := s.sessRT.backends[sessionID]
	delete(s.sessRT.backends, sessionID)
	delete(s.sessRT.loadedFile, sessionID)
	delete(s.sessRT.sessionMu, sessionID)
	s.sessRT.mu.Unlock()
	if ok && b != nil {
		go b.Close()
	}
}

// closeAllSessionRuntimes cleans up all spawned side-chat runtimes on app quit.
func (s *Shell) closeAllSessionRuntimes() {
	s.closeAllPTYSessions()
	s.sessRT.mu.Lock()
	all := s.sessRT.backends
	s.sessRT.backends = nil
	s.sessRT.mu.Unlock()
	for _, b := range all {
		if b != nil {
			_ = b.Close()
		}
	}
	if s.sessDB != nil {
		_ = s.sessDB.Close()
	}
	s.closeScriptCheckStateStore()
	s.closeBotRoomBackends()
	s.closeInlineWidgets()
	s.closeWidgetBridge()
	s.cleanupDesktopOverlays()
	s.cleanupDropPortal()
	s.cleanupApprovalDiffState()
	s.cleanupTakeoverState()
	s.cleanupSidecarReviewState()
	if s.botSvc != nil {
		_ = s.botSvc.Close()
		s.botSvc = nil
	}
}

// pumpSessionEvents forwards events from a dedicated side-chat backend to the
// main UI thread without colliding with the currently viewed session.
func (s *Shell) pumpSessionEvents(sessionID string, b agent.Backend) {
	for ev := range b.Events() {
		e := ev
		s.onMainNoInv(func() {
			s.applySessionEvent(sessionID, e)
		})
	}
}

// applySessionEvent routes an agent event to the active chat if sessionID is
// currently focused, or updates that session's background cache silently when
// the user is viewing a different session.
func (s *Shell) applySessionEvent(sessionID string, e agent.Event) {
	if toolApp(e.Tool) == "artifact" {
		e.Args, e.Result = "", ""
	}
	if sessionID == "" {
		sessionID = mainSessionID
	}
	// Per-turn error state is keyed by the session that produced the event,
	// even if the user switches sessions before its TurnDone (PM-188).
	s.observeTaskEvent(sessionID, e)
	s.noteTurnEvent(sessionID, e)
	if sessionID == s.sess.activeID || (s.sess.activeID == "" && sessionID == mainSessionID) {
		s.applyEvent(e)
		return
	}
	// Background update for a non-active session! Never clobber s.chat.
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	st := s.sess.cache[sessionID]
	if st == nil {
		st = &cachedChatState{}
		s.sess.cache[sessionID] = st
	}
	switch e.Kind {
	case agent.UserInput: // sent from another device
		st.msgs = append(st.msgs, &message{id: s.nextMsgID(), role: roleUser, text: e.Text, done: true, createdAt: time.Now()})
		s.recordSessionActivityFor(sessionID, true, e.Text)
	case agent.StatusChg:
		if e.Status == agent.Busy {
			st.running = true
		} else if e.Status == agent.Ready || e.Status == agent.Offline {
			st.running = false
			st.tool = ""
		}
	case agent.ThinkDelta:
		st.running = true
		if e.Text != "" {
			if n := len(st.msgs); n > 0 && st.msgs[n-1].role == roleStep {
				stepMsg := st.msgs[n-1]
				if k := len(stepMsg.steps); k > 0 && stepMsg.steps[k-1].kind == "think" && !stepMsg.steps[k-1].done {
					stepMsg.steps[k-1].appendThinking(e.Text)
				} else {
					ex := thinkingOneLineSummary(e.Text)
					stepMsg.steps = append(stepMsg.steps, stepItem{
						kind: "think", tool: "reasoning", phase: "thinking",
						label: ex, doneL: ex, text: e.Text, startedAt: time.Now(),
					})
				}
			} else {
				ex := thinkingOneLineSummary(e.Text)
				st.msgs = append(st.msgs, &message{
					id: s.nextMsgID(), role: roleStep, done: true, createdAt: time.Now(),
					steps: []stepItem{{
						kind: "think", tool: "reasoning", phase: "thinking",
						label: ex, doneL: ex, text: e.Text, startedAt: time.Now(),
					}},
				})
			}
		}
	case agent.TextDelta:
		st.running = true
		for i := len(st.msgs) - 1; i >= 0; i-- {
			if st.msgs[i].role == roleUser {
				break
			}
			if st.msgs[i].role == roleStep {
				for j := range st.msgs[i].steps {
					if st.msgs[i].steps[j].kind == "think" && !st.msgs[i].steps[j].done {
						st.msgs[i].steps[j].done = true
					}
				}
			}
		}
		var last *message
		createdNew := false
		endIdx := activeTranscriptEnd(st.msgs)
		if endIdx > 0 && st.msgs[endIdx-1].role == roleAgent && !st.msgs[endIdx-1].done && !st.msgs[endIdx-1].museParallel {
			last = st.msgs[endIdx-1]
		} else {
			// A fresh post-tool reply has started: drop any earlier provisional
			// pre-tool narration bubbles from the current turn so background
			// turns never render duplicate bubbles.
			st.msgs = pruneCachedProvisionalMsgs(st.msgs)
			endIdx = activeTranscriptEnd(st.msgs)
			last = &message{id: s.nextMsgID(), role: roleAgent, createdAt: time.Now()}
			st.msgs = slices.Insert(st.msgs, endIdx, last)
			createdNew = true
		}
		last.appendTextDelta(e.Text)
		st.tool = ""
		if s.isReadexCardSession(sessionID) {
			s.syncReadexCardStreamMsg(last)
			if createdNew {
				s.notifyReadexCardSessionEvent(sessionID)
			}
		}
	case agent.ToolStart:
		st.running = true
		for i := len(st.msgs) - 1; i >= 0; i-- {
			if st.msgs[i].role == roleUser {
				break
			}
			if st.msgs[i].role == roleStep {
				for j := range st.msgs[i].steps {
					if st.msgs[i].steps[j].kind == "think" && !st.msgs[i].steps[j].done {
						st.msgs[i].steps[j].done = true
					}
				}
			}
		}
		phase, lbl := s.classifyToolPhase(e.Tool)
		st.tool = lbl
		toolBase := normalizedToolName(e.Tool)
		if n := len(st.msgs); n > 0 && st.msgs[n-1].role == roleAgent && !st.msgs[n-1].done {
			last := st.msgs[n-1]
			switch toolBase {
			case "show_chips":
				if last.preChipsLen == 0 {
					last.preChipsLen = len(last.text)
				}
				last.needBreak = true
			case "show_card":
				last.done = true
			default:
				last.done = true
				last.provisional = true
			}
		}
		if toolBase != "show_chips" {
			item := buildRichToolStep(e.Tool, e.ToolID, e.Args, phase, lbl, time.Now())
			endIdx := activeTranscriptEnd(st.msgs)
			if endIdx > 0 && st.msgs[endIdx-1].role == roleStep {
				st.msgs[endIdx-1].steps = append(st.msgs[endIdx-1].steps, item)
			} else {
				st.msgs = slices.Insert(st.msgs, endIdx, &message{id: s.nextMsgID(), role: roleStep, done: true, createdAt: time.Now(), steps: []stepItem{item}})
			}
		}
	case agent.QueuedTurnStart:
		settleQueuedTurnBoundary(st.msgs, &st.queuedCount)
	case agent.ToolEnd:
		st.tool = ""
		var matchedArgs string
		for i := len(st.msgs) - 1; i >= 0; i-- {
			if st.msgs[i].role == roleUser {
				break
			}
			if st.msgs[i].role != roleStep {
				continue
			}
			for j := len(st.msgs[i].steps) - 1; j >= 0; j-- {
				item := &st.msgs[i].steps[j]
				if item.kind == "think" || item.done {
					continue
				}
				if (e.ToolID != "" && item.toolID == e.ToolID) || (e.ToolID == "" && (e.Tool == "" || item.tool == e.Tool)) {
					item.done = true
					item.isErr = e.IsError
					item.result = e.Result
					matchedArgs = item.args
					if files := extractStepSubjectFiles(e.Details); len(files) > 0 {
						item.files = files
					}
					if !item.startedAt.IsZero() && item.dur == 0 {
						item.dur = time.Since(item.startedAt)
					}
					break
				}
			}
		}
		s.observeToolEndBatchProgress(sessionID, e.Tool, matchedArgs, e.Result, e.IsError)
		s.observeToolEndForSkillRecorder(sessionID, e.Tool, matchedArgs, e.Result, e.IsError)
	case agent.Error:
		st.running = false
		st.msgs = append(st.msgs, &message{id: s.nextMsgID(), role: roleNotice, text: e.Text, isErr: true, done: true, createdAt: time.Now()})
		s.retryLastUser(st.msgs[len(st.msgs)-1], sessionID, st.msgs)
		// The turn is reported at its TurnDone, which every backend emits after
		// an Error; noteTurnEvent remembered the error for it. Reporting here
		// too would announce a failure that a following retry may still fix.
	case agent.TurnDone:
		turnErr, turnErrored := s.takeTurnError(sessionID)
		s.settleUnattendedRun(sessionID)
		s.resetEarlySidecarTurn(sessionID)
		s.ResetTurnBudget(sessionID)
		st.running = false
		st.tool = ""
		s.activitySyncRun(sessionID)
		// pi-go drains all queued follow-ups before emitting EventAgentSettled -> TurnDone.
		st.queuedCount = 0
		effModel, _ := s.EffectiveSessionModelThinking(sessionID)
		// Settle provisional pre-tool narration in the current turn: drop if a
		// final post-tool reply arrived, or promote if it was the only reply.
		st.msgs = settleCachedTurnProvisional(st.msgs)
		var replyText string
		var lastAgent *message
		for _, m := range st.msgs {
			m.queuedFollowUp = false
			if m.museParallel {
				if m.done {
					m.museParallel = false
				}
				continue
			}
			if m.role == roleAgent {
				if !m.done && m.model == "" {
					m.model = effModel
				}
				m.done = true
				m.deltas = deltaBuffer{}
				if m.preChipsLen > 0 && m.preChipsLen < len(m.text) {
					m.text = dedupePostChipsRepeat(m.text[:m.preChipsLen], m.text[m.preChipsLen:])
					m.preChipsLen = 0
				}
				if !m.provisional {
					lastAgent = m
					if strings.TrimSpace(m.text) != "" {
						replyText = m.text
					}
				}
			}
			if m.role == roleStep {
				for i := range m.steps {
					if !m.steps[i].done {
						if !m.steps[i].startedAt.IsZero() && m.steps[i].dur == 0 {
							m.steps[i].dur = time.Since(m.steps[i].startedAt)
						}
						m.steps[i].done = true
					}
				}
			}
		}
		if lastAgent != nil {
			if lastAgent.model == "" {
				lastAgent.model = effModel
			}
			if e.EntryID != "" {
				s.rekeyReadexMessageLabs(sessionID, lastAgent.id, e.EntryID)
				lastAgent.entryID = e.EntryID
			}
			if s.isReadexCardSession(sessionID) {
				s.syncReadexCardStreamMsg(lastAgent)
			}
			if hc, ok := s.backendForSession(sessionID).(agent.HookController); ok && hc != nil {
				if hooks := hc.LastTurnHooks(); len(hooks) > 0 {
					lastAgent.hooks = slices.Clone(hooks)
				}
			}
		}
		s.syncSessionEntries(sessionID, st.msgs)
		if strings.HasPrefix(sessionID, "cron-") {
			schedID := strings.TrimPrefix(sessionID, "cron-")
			trimmed := strings.TrimSpace(replyText)
			wakeTier := s.consumeCronWakeTier(sessionID)
			if s.data != nil && s.data.Schedules != nil {
				sc, hasSc := s.data.Schedules.Get(schedID)
				dirTier, cleaned := parseDeliveryDirective(trimmed)
				switch {
				case turnErrored:
					// The backend reported an Error before TurnDone: never "ok", and
					// never deliver a partial reply as if the run had succeeded.
					s.data.Schedules.RecordRunSummary(schedID, "error", "", turnErr)
				case e.Aborted:
					s.data.Schedules.RecordRunSummary(schedID, "aborted", "scheduled run aborted", "")
				case dirTier == DeliverySilent:
					s.data.Schedules.RecordRunSummary(schedID, "ok", "NO_REPLY", "")
				default:
					if cleaned == "" {
						cleaned = trimmed
					}
					summary := oneLine(cleaned, 180)
					s.data.Schedules.RecordRunSummary(schedID, "ok", summary, "")
					if hasSc {
						isFeedSched := strings.EqualFold(strings.TrimSpace(sc.DeliveryMode), "feed") ||
							(s.data != nil && s.data.Feeds != nil && s.data.Feeds.HasSourceForSchedule(sc.ID))
						if isFeedSched {
							feedSc := sc
							feedSc.DeliveryMode = "feed"
							s.deliverScheduleOutput(feedSc, cleaned)
						} else if dirTier == DeliveryAmbient || strings.EqualFold(wakeTier, "AMBIENT") {
							s.recordAmbientNote(sc.Title + ": " + summary)
							ambSc := sc
							ambSc.DeliveryMode = "inbox"
							s.deliverScheduleOutput(ambSc, cleaned)
						} else if strings.EqualFold(wakeTier, "PUSH") {
							pushSc := sc
							if pushSc.DeliveryMode == "" || pushSc.DeliveryMode == "inbox" {
								pushSc.DeliveryMode = "both"
							}
							s.deliverScheduleOutput(pushSc, cleaned)
						} else {
							s.deliverScheduleOutput(sc, cleaned)
						}
					}
				}
			}
			delete(s.sess.cache, sessionID)
			s.activityForget(sessionID)
			primary := s.backend
			go s.cleanupCronSession(sessionID, primary)
			s.invalidate()
			return
		}
		if !e.Aborted && strings.TrimSpace(replyText) != "" {
			s.recordSessionActivityFor(sessionID, false, replyText)
			s.recordBotOwnChatTurn(sessionID, false, replyText)
		}
		s.finishScheduledTurn(sessionID, e.Aborted, turnErr, turnErrored, replyText)
		s.onDelegatedTurnFinishedLocked(sessionID, e.Aborted, turnErr)
		s.SyncTeamProjects()
		// Mark unread and surface a lightweight notification linking back to this session.
		// Side Tasks currently visible in the right-hand split pane stay quiet without background toasts.
		title := sessionID
		isVisibleSideTask := false
		for i := range s.sess.records {
			if s.sess.records[i].ID == sessionID {
				isReadexCard := s.sess.records[i].RelationKind == "side_task" && s.sess.records[i].SideSurface == "readex"
				if (s.sess.records[i].RelationKind == "side_task" && s.console.sideTaskPaneOpen && s.console.activeSideTaskID == sessionID) || isReadexCard {
					isVisibleSideTask = true
				} else {
					s.sess.records[i].Unread = true
				}
				if s.sess.records[i].Title != "" {
					title = s.sess.records[i].Title
				}
				break
			}
		}
		s.saveSessions()
		if !isVisibleSideTask {
			switch {
			case turnErrored:
				s.toast(fmt.Sprintf(s.tr("后台会话「%s」执行出错，可在工作区切换查看", "Session %q failed in background"), title))
			case !e.Aborted:
				s.toast(fmt.Sprintf(s.tr("后台会话「%s」已回复，可在工作区切换查看", "Session %q finished in background"), title))
			}
		}
	}
	s.activityOnEvent(sessionID, e)
	if s.isReadexCardSession(sessionID) {
		switch e.Kind {
		case agent.Error, agent.TurnDone:
			s.notifyReadexCardSessionEvent(sessionID)
		}
		return
	}
	switch e.Kind {
	case agent.StatusChg, agent.Error, agent.TurnDone:
		s.invalidate()
	default:
		// Only refresh on throttled interval if this background session is the
		// currently visible right-hand Side Task pane; never rebuild ConsoleView
		// on hidden background TextDelta / ThinkDelta streams.
		if s.console.sideTaskPaneOpen && s.console.activeSideTaskID == sessionID && s.shouldStreamInvalidate() {
			s.invalidate()
		}
	}
}

func pruneCachedProvisionalMsgs(msgs []*message) []*message {
	start := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil && msgs[i].role == roleUser {
			start = i + 1
			break
		}
	}
	kept := make([]*message, 0, len(msgs))
	for i, m := range msgs {
		if i >= start && m != nil && m.role == roleAgent && m.provisional && len(m.parts) == 0 {
			if strings.TrimSpace(m.text) == "" {
				continue
			}
			m.done = true
		}
		kept = append(kept, m)
	}
	return kept
}

func settleCachedTurnProvisional(msgs []*message) []*message {
	start := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil && msgs[i].role == roleUser {
			start = i + 1
			break
		}
	}
	hasFinal := false
	finalText := ""
	lastProv := -1
	for i := start; i < len(msgs); i++ {
		m := msgs[i]
		if m == nil || m.role != roleAgent || strings.TrimSpace(m.text) == "" {
			continue
		}
		if m.provisional {
			lastProv = i
		} else {
			hasFinal = true
			finalText = strings.TrimSpace(m.text)
		}
	}
	if !hasFinal && lastProv >= 0 {
		msgs[lastProv].provisional = false
		msgs[lastProv].done = true
	}
	kept := make([]*message, 0, len(msgs))
	for i, m := range msgs {
		if i >= start && m != nil && m.role == roleAgent && m.provisional && len(m.parts) == 0 {
			trimmed := strings.TrimSpace(m.text)
			if trimmed == "" || (hasFinal && trimmed == finalText) {
				continue
			}
			m.done = true
		}
		kept = append(kept, m)
	}
	return kept
}

// SessionSandboxPolicy returns the effective sandbox.Mode and mounted/worktree
// root paths for sessionID (see EffectiveSessionPermission for the mode).
// Catastrophic commands remain denied in all modes, and A2A/outbound actions
// remain gated separately.
func (s *Shell) SessionSandboxPolicy(sessionID string) (sandbox.Mode, []string) {
	if s == nil {
		return sandbox.ModeAutoSafe, nil
	}
	mode, _ := s.EffectiveSessionPermission(sessionID)
	var roots []string
	wsRoot := ""
	if s.mem != nil {
		wsRoot = s.mem.Root()
	}
	if rec := s.sessionByID(sessionID); rec != nil {
		if strings.TrimSpace(rec.WorktreePath) != "" {
			roots = append(roots, rec.WorktreePath)
		}
		if strings.TrimSpace(rec.WorkDir) != "" {
			roots = append(roots, rec.WorkDir)
		}
		if wsRoot != "" {
			for _, pid := range normalizedMounts(rec) {
				roots = append(roots, filepath.Join(wsRoot, "projects", pid))
			}
		}
	}
	roots = append(roots, s.ProjectTrustedRootsForSession(sessionID)...)
	return mode, roots
}

func formatSandboxConfirmPreview(toolName string, input map[string]any, dec sandbox.Decision) (items []string, detail string) {
	var preview string
	if len(input) > 0 {
		for _, key := range []string{"command", "cmd", "script"} {
			if raw, ok := input[key]; ok {
				if str, ok := raw.(string); ok && strings.TrimSpace(str) != "" {
					preview = strings.TrimSpace(str)
					items = append(items, fmt.Sprintf("命令: %s", preview))
					break
				}
			}
		}
		if preview == "" {
			for _, key := range []string{"path", "file_path", "file", "target"} {
				if raw, ok := input[key]; ok {
					if str, ok := raw.(string); ok && strings.TrimSpace(str) != "" {
						preview = strings.TrimSpace(str)
						items = append(items, fmt.Sprintf("目标: %s", preview))
						break
					}
				}
			}
		}
		if preview == "" {
			if b, err := json.Marshal(input); err == nil && len(b) > 2 {
				s := string(b)
				if rs := []rune(s); len(rs) > 240 {
					s = string(rs[:240]) + "…"
				}
				preview = s
				items = append(items, fmt.Sprintf("参数: %s", s))
			}
		}
	}
	reason := strings.TrimSpace(dec.Reason)
	if reason != "" {
		items = append(items, reason)
	}
	switch {
	case preview != "" && reason != "":
		detail = fmt.Sprintf("%s\n%s: %s", reason, toolName, preview)
	case preview != "":
		detail = fmt.Sprintf("%s: %s", toolName, preview)
	default:
		detail = reason
	}
	return items, detail
}

// ConfirmSandboxTool prompts the user when sandbox classification returns Ask
// in interactive UI mode, or falls back to fail-closed blocking in headless mode.
func (s *Shell) ConfirmSandboxTool(mode sandbox.Mode, toolName string, dec sandbox.Decision) (block bool, reason string) {
	if s == nil {
		return false, ""
	}
	return s.ConfirmSandboxToolForSession(s.sess.activeID, mode, toolName, nil, dec)
}

// ConfirmToolOptions controls optional confirmation behavior such as
// read-only external ACP transports and explicit workspace root validation.
type ConfirmToolOptions struct {
	ReadOnlyArgs bool
	WorkspaceDir string
}

func isShellBypassToolName(toolName string) bool {
	switch normalizedToolName(toolName) {
	case "bash", "bg_proc_start", "terminal_exec":
		return true
	}
	return false
}

// ValidateToolCallHardPolicies runs all hard security denials (module tamper
// guard, child session policy, delegation policy, A2A/IM privacy gate,
// controlled connector bash bypass, and sandbox hard denies including
// private-bot vault boundaries) WITHOUT incrementing turn-budget counters or
// prompting the user. Used both pre-execution and to re-validate user-edited
// or auto-redacted arguments.
func (s *Shell) ValidateToolCallHardPolicies(sessionID, workspaceDir, toolName string, input map[string]any) (block bool, reason string) {
	if s == nil {
		return false, ""
	}
	if blk, rsn := s.CheckModuleTamperGuard(toolName, input); blk {
		return true, rsn
	}
	if blk, rsn := s.CheckChildSessionToolPolicy(sessionID, toolName); blk {
		return true, rsn
	}
	if blk, rsn := s.CheckDelegationPolicyForSession(sessionID, toolName, input); blk {
		return true, rsn
	}
	if blk, rsn := s.CheckA2AToolPrivacyForSession(sessionID, toolName, input); blk {
		return true, rsn
	}
	if isShellBypassToolName(toolName) && s.ConnectorStore() != nil {
		cmdStr, _ := input["command"].(string)
		if cmdStr == "" {
			cmdStr, _ = input["cmd"].(string)
		}
		if cmdStr != "" {
			if blk, rsn := s.ConnectorStore().CheckControlledBashBypass(cmdStr); blk {
				return true, rsn
			}
		}
	}
	wsDir := strings.TrimSpace(workspaceDir)
	if wsDir == "" && s.mem != nil {
		wsDir = s.mem.Root()
	}
	mode, mountedRoots := s.SessionSandboxPolicy(sessionID)
	dec := sandbox.ClassifySessionToolCall(mode, wsDir, mountedRoots, s.PrivateBotsRoot(), s.IsPrivateBotSession(sessionID), toolName, input)
	if dec.Deny {
		return true, dec.Reason
	}
	return false, ""
}

// ConfirmSandboxToolForSession routes a sandbox approval prompt to sessionID
// (never hijacking a different foreground session) and carries the exact
// command/tool arguments into the confirmation card and modal detail.
func (s *Shell) ConfirmSandboxToolForSession(sessionID string, mode sandbox.Mode, toolName string, input map[string]any, dec sandbox.Decision) (block bool, reason string) {
	block, reason, _, _ = s.ConfirmSandboxToolForSessionWithOptions(sessionID, mode, toolName, input, dec, ConfirmToolOptions{})
	return block, reason
}

// ConfirmACPToolForSession prompts the user for an external ACP agent tool call
// with ReadOnlyArgs enforced: editing and one-click auto-redaction are disabled
// (detected secrets are shown read-only so the user can decline), and any
// unexpected edited/mutated arguments cause immediate fail-closed rejection.
func (s *Shell) ConfirmACPToolForSession(sessionID string, mode sandbox.Mode, toolName string, input map[string]any, dec sandbox.Decision, workspaceDir string) (block bool, reason string, editedArgs map[string]string, mutated bool) {
	return s.ConfirmSandboxToolForSessionWithOptions(sessionID, mode, toolName, input, dec, ConfirmToolOptions{
		ReadOnlyArgs: true,
		WorkspaceDir: workspaceDir,
	})
}

// ConfirmSandboxToolForSessionWithOptions implements full sandbox confirmation:
//   - Recursive secret pre-check runs BEFORE any 30-min namespace grant check.
//   - External ACP calls run read-only and reject if any edit/redaction occurs.
//   - Edited/redacted inputs are re-validated against all hard policies without
//     re-incrementing turn-budget counters.
//   - Approved outbound sends bind payload + attachment SHA-256 snapshots.
func (s *Shell) ConfirmSandboxToolForSessionWithOptions(sessionID string, mode sandbox.Mode, toolName string, input map[string]any, dec sandbox.Decision, opts ConfirmToolOptions) (block bool, reason string, editedArgs map[string]string, mutated bool) {
	if s == nil {
		return false, "", nil, false
	}
	// Run recursive secret pre-check BEFORE the 30-minute namespace grant
	// fast-path so an existing grant can NEVER let a secret-bearing payload
	// slip through unchecked.
	scanPaths := extractAttachmentPathsFromInputWithRoots(input, s.outboundLookupRoots(sessionID))
	findings := ScanOutboundInputSecrets(input, "", scanPaths)

	// Ask mode remembers an approval for sandboxGrantTTL per (session, tool
	// namespace). GrantNamespace refuses shell/filesystem tools and High or
	// Critical risk decisions, so those always prompt.
	grantNS, grantable := sandbox.GrantNamespace(toolName, dec)
	grantable = grantable && sandbox.ParseMode(string(mode)) == sandbox.ModeAsk
	if len(findings) == 0 && grantable && s.sandboxGrants().allowed(sessionID, grantNS) {
		return false, "", nil, false
	}
	if s.panel != nil || s.IsConsoleVisible() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		items, detail := formatSandboxConfirmPreview(toolName, input, dec)
		if grantable && len(findings) == 0 && !opts.ReadOnlyArgs {
			items = append(items, fmt.Sprintf(s.tr("允许后 %d 分钟内，本会话的 %s 调用不再询问", "Once allowed, %[2]s calls in this session won't ask again for %[1]d minutes"), int(sandboxGrantTTL/time.Minute), grantNS))
		}
		var editableFields []EditableConfirmField
		if !opts.ReadOnlyArgs {
			editableFields = extractEditableConfirmFields(toolName, input)
		}
		preset := &confirmCardExt{
			sessionID:     sessionID,
			readOnlyArgs:  opts.ReadOnlyArgs,
			secrets:       findings,
			scanFilePaths: scanPaths,
		}
		if !opts.ReadOnlyArgs && input != nil {
			preset.execInput = deepCloneInputMap(input)
		}
		resp := s.confirmForSessionExtended(ctx, sessionID, mcpserver.ConfirmRequest{
			Verb:           s.tr("允许执行", "Allow"),
			Title:          fmt.Sprintf(s.tr("权限确认 · %s (%s)", "Permission Check · %s (%s)"), toolName, string(mode)),
			Items:          items,
			Detail:         detail,
			EditableFields: editableFields,
			ReadOnlyArgs:   opts.ReadOnlyArgs,
		}, preset)
		if !resp.Approved {
			return true, dec.Reason, nil, false
		}
		if opts.ReadOnlyArgs {
			// Hard backstop: ACP transport cannot carry edited/redacted args.
			if len(resp.EditedArgs) > 0 || len(resp.MutatedInput) > 0 {
				return true, "external ACP tool cannot execute with edited or redacted arguments", resp.EditedArgs, true
			}
			return false, "", nil, false
		}
		if len(resp.MutatedInput) > 0 {
			applyConfirmMutatedInput(input, resp.MutatedInput)
			mutated = true
		}
		if len(resp.EditedArgs) > 0 {
			applyConfirmEditedArgs(input, resp.EditedArgs)
			mutated = true
		}
		if mutated {
			if blk, rsn := s.ValidateToolCallHardPolicies(sessionID, opts.WorkspaceDir, toolName, input); blk {
				return true, rsn, resp.EditedArgs, true
			}
		}
		if isOutboundSendTool(toolName, input) {
			if _, err := s.BindOutboundToolApproval(sessionID, toolName, input); err != nil {
				return true, fmt.Sprintf("outbound approval failed closed: %v", err), resp.EditedArgs, mutated
			}
		}
		if grantable && len(findings) == 0 {
			s.sandboxGrants().grant(sessionID, grantNS)
		}
		return false, "", resp.EditedArgs, mutated
	}
	if len(findings) > 0 {
		return true, "outbound secret detected; interactive review and redaction required", nil, false
	}
	if mode == sandbox.ModeAsk || dec.RiskLevel == sandbox.RiskHigh || dec.RiskLevel == sandbox.RiskCritical {
		return true, dec.Reason, nil, false
	}
	return false, "", nil, false
}

// CheckSessionToolPolicy enforces the active session's 3-tier PermissionMode
// ("ask" | "auto-safe" | "full", defaulting to ModeAutoSafe) via sandbox
// classification inside pi-go's BeforeToolCall hook.
func (s *Shell) CheckSessionToolPolicy(sessionID, toolName string, input map[string]any) (bool, string) {
	if s == nil {
		return false, ""
	}
	workspaceRoot := ""
	if s.mem != nil {
		workspaceRoot = s.mem.Root()
	}
	if blk, rsn := s.ValidateToolCallHardPolicies(sessionID, workspaceRoot, toolName, input); blk {
		return true, rsn
	}
	mode, mountedRoots := s.SessionSandboxPolicy(sessionID)
	dec := sandbox.ClassifySessionToolCall(mode, workspaceRoot, mountedRoots, s.PrivateBotsRoot(), s.IsPrivateBotSession(sessionID), toolName, input)
	if dec.Deny {
		return true, dec.Reason
	}
	if dec.Allow {
		return false, ""
	}
	// MCP tools are classified by the sandbox itself (read-only internal
	// tools allowed; external and mutating ones ask in ModeAsk), so an Ask
	// here always goes to the user.
	if dec.Ask {
		return s.ConfirmSandboxToolForSession(sessionID, mode, toolName, input, dec)
	}
	return false, ""
}

// allBGTasks aggregates background worker tasks across Main Chat and every
// active Side Chat runtime, tagging each task with its OriginSessionID.
func (s *Shell) allBGTasks() []agent.BGTask {
	var out []agent.BGTask
	if ctrl, ok := s.backend.(agent.BackgroundController); ok && ctrl != nil {
		for _, t := range ctrl.BGTasks() {
			if t.OriginSessionID == "" {
				t.OriginSessionID = mainSessionID
			}
			out = append(out, t)
		}
	}
	s.sessRT.mu.Lock()
	var sideIDs []string
	var sideBackends []agent.Backend
	for sid, b := range s.sessRT.backends {
		sideIDs = append(sideIDs, sid)
		sideBackends = append(sideBackends, b)
	}
	s.sessRT.mu.Unlock()

	for i, b := range sideBackends {
		if ctrl, ok := b.(agent.BackgroundController); ok && ctrl != nil {
			for _, t := range ctrl.BGTasks() {
				if t.OriginSessionID == "" {
					t.OriginSessionID = sideIDs[i]
				}
				out = append(out, t)
			}
		}
	}
	out = append(out, s.museParallelBGTasks()...)
	return out
}

// steerBGTask steers a running background worker on whichever session owns it.
func (s *Shell) steerBGTask(taskID, originSessionID, guidance string) error {
	b := s.backendForSession(originSessionID)
	ctrl, ok := b.(agent.BackgroundController)
	if !ok || ctrl == nil {
		return fmt.Errorf("background controller unavailable for session %s", originSessionID)
	}
	return ctrl.SteerBGTask(taskID, guidance, "steer")
}

// cancelBGTaskInSession cancels a task on its origin session (or across all sessions when all=true).
func (s *Shell) cancelBGTaskInSession(taskID, originSessionID string, all bool) []string {
	var cancelled []string
	if all {
		if ctrl, ok := s.backend.(agent.BackgroundController); ok && ctrl != nil {
			cancelled = append(cancelled, ctrl.CancelBGTask("", true)...)
		}
		s.sessRT.mu.Lock()
		for _, b := range s.sessRT.backends {
			if ctrl, ok := b.(agent.BackgroundController); ok && ctrl != nil {
				cancelled = append(cancelled, ctrl.CancelBGTask("", true)...)
			}
		}
		s.sessRT.mu.Unlock()
		return cancelled
	}
	b := s.backendForSession(originSessionID)
	if ctrl, ok := b.(agent.BackgroundController); ok && ctrl != nil {
		cancelled = append(cancelled, ctrl.CancelBGTask(taskID, false)...)
	}
	return cancelled
}

// ---------- Dynamic Project Mounting (Main Chat & Side Chats) ----------

// SessionMountedProjects returns the normalized list of mounted project IDs for sessionID.
func (s *Shell) SessionMountedProjects(sessionID string) []string {
	if sessionID == "" {
		sessionID = s.sess.activeID
		if sessionID == "" {
			sessionID = mainSessionID
		}
	}
	for i := range s.sess.records {
		if s.sess.records[i].ID == sessionID {
			return normalizedMounts(&s.sess.records[i])
		}
	}
	return nil
}

func normalizedMounts(rec *SessionRecord) []string {
	if rec == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range rec.MountedProjects {
		sl := memory.SanitizeSlug(p)
		if sl != "" && !seen[sl] {
			seen[sl] = true
			out = append(out, sl)
		}
	}
	if rec.Project != "" {
		sl := memory.SanitizeSlug(rec.Project)
		if sl != "" && !seen[sl] {
			seen[sl] = true
			out = append(out, sl)
		}
	}
	return out
}

// MountProject dynamically mounts a top-level Project directory onto sessionID
// (main or side chat) without mutating static system prompts.
func (s *Shell) MountProject(sessionID, projectID string) error {
	if sessionID == "" {
		sessionID = s.sess.activeID
		if sessionID == "" {
			sessionID = mainSessionID
		}
	}
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return fmt.Errorf("project id is required")
	}
	if s.mem != nil {
		// The ID a project had before it was published still mounts it.
		if cur := s.mem.ResolveProjectAlias(slug); cur != "" {
			slug = cur
		}
		if _, err := s.mem.GetProject(slug); err != nil {
			// Also allow mounting legacy events/<slug> seamlessly if present.
			if _, _, evErr := s.mem.Read("event", slug); evErr != nil {
				return fmt.Errorf("project %q not found", slug)
			}
		}
	}
	for i := range s.sess.records {
		if s.sess.records[i].ID == sessionID {
			cur := normalizedMounts(&s.sess.records[i])
			if !slices.Contains(cur, slug) {
				// Only a new mount is checked: a mount persisted earlier keeps working.
				if err := s.vaultMountRefusal(&s.sess.records[i], slug); err != nil {
					return err
				}
				cur = append(cur, slug)
			}
			s.sess.records[i].MountedProjects = cur
			if s.sess.records[i].Kind == "side" && s.sess.records[i].Project == "" {
				s.sess.records[i].Project = slug
			}
			s.saveSessions()
			s.teamProjectMounted(slug) // a mounted Team Project is hydrated in full
			s.invalidate()
			return nil
		}
	}
	return fmt.Errorf("session %q not found", sessionID)
}

// UnmountProject detaches a Project directory from sessionID so the agent
// immediately stops seeing it on subsequent turns (while keeping session history).
func (s *Shell) UnmountProject(sessionID, projectID string) error {
	if sessionID == "" {
		sessionID = s.sess.activeID
		if sessionID == "" {
			sessionID = mainSessionID
		}
	}
	slug := memory.SanitizeSlug(projectID)
	for i := range s.sess.records {
		if s.sess.records[i].ID == sessionID {
			cur := normalizedMounts(&s.sess.records[i])
			var next []string
			for _, p := range cur {
				if p != slug {
					next = append(next, p)
				}
			}
			s.sess.records[i].MountedProjects = next
			if memory.SanitizeSlug(s.sess.records[i].Project) == slug {
				if len(next) > 0 {
					s.sess.records[i].Project = next[0]
				} else {
					s.sess.records[i].Project = ""
				}
			}
			s.saveSessions()
			s.invalidate()
			return nil
		}
	}
	return fmt.Errorf("session %q not found", sessionID)
}

// UnmountProjectFromAllSessions detaches projectID from Main Chat and every
// Side Chat WITHOUT interrupting, aborting, or closing any active session
// (PRD 5.4 & 5.5: Session ∥ Project 1:N decoupled directory model).
// Returns the IDs of sessions from which projectID was detached.
func (s *Shell) UnmountProjectFromAllSessions(projectID string) []string {
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return nil
	}
	var affected []string
	for i := range s.sess.records {
		rec := &s.sess.records[i]
		cur := normalizedMounts(rec)
		if !slices.Contains(cur, slug) {
			continue
		}
		var next []string
		for _, p := range cur {
			if p != slug {
				next = append(next, p)
			}
		}
		rec.MountedProjects = next
		if memory.SanitizeSlug(rec.Project) == slug {
			if len(next) > 0 {
				rec.Project = next[0]
			} else {
				rec.Project = ""
			}
		}
		affected = append(affected, rec.ID)
	}
	if len(affected) > 0 {
		s.saveSessions()
		s.invalidate()
	}
	return affected
}

// ---------- Scheduled Task Execution & Knowledge-Wiki Dreaming ----------

// scheduleExecutionSession selects an isolated execution session for scheduled
// ActionPrompt tasks so autonomous wakeups NEVER hijack or contaminate the
// user's foreground workbench or side chat.
func (s *Shell) scheduleExecutionSession(sc apps.ScheduledTask) string {
	target := strings.TrimSpace(sc.TargetSession)
	active := s.sess.activeID
	if active == "" {
		active = mainSessionID
	}
	cronID := "cron-bg"
	if strings.TrimSpace(sc.ID) != "" {
		cronID = "cron-" + strings.TrimSpace(sc.ID)
	}
	if s.backendFactory != nil {
		// Always isolate scheduled prompts from active foreground sessions and
		// any workbench/side session so foreground thinking/tools/timing stay clean.
		if target == "" || target == mainSessionID || target == active {
			return cronID
		}
		if rec := s.sessionByID(target); rec != nil && (rec.Kind == "workbench" || rec.Kind == "side") {
			return cronID
		}
		return target
	}
	// Single-backend fallback: never claim a workbench/side session.
	return mainSessionID
}

// deliverScheduleOutput routes scheduled task output according to sc.DeliveryMode
// ("inbox" writes to Inbox; "notify" pops card/toast + HITL; "both" does both).
func (s *Shell) deliverScheduleOutput(sc apps.ScheduledTask, body string) {
	mode := strings.ToLower(strings.TrimSpace(sc.DeliveryMode))
	if mode == "" {
		mode = "inbox"
	}
	// Standalone 「动态」 (Feed) delivery: scheduled monitoring tasks bound to FeedSources
	// (or with DeliveryMode="feed") populate Feeds exclusively and NEVER pollute Todos/Inbox.
	if s.data != nil && s.data.Feeds != nil && (mode == "feed" || s.data.Feeds.HasSourceForSchedule(sc.ID)) {
		posts := s.data.Feeds.IngestScheduleOutput(sc, body)
		if len(posts) > 0 && s.IsConsoleVisible() {
			s.consoleToast(s.tr("动态已更新：", "Feed updated: ") + posts[0].Title)
		}
		if mode == "feed" {
			return
		}
	}
	if (mode == "inbox" || mode == "both") && s.data != nil && s.data.Inbox != nil {
		projID := ""
		if len(sc.MountedProjects) > 0 {
			projID = sc.MountedProjects[0]
		}
		_, _ = s.data.Inbox.Add(apps.NewInboxItem{
			Kind:      apps.InboxTriage,
			Title:     sc.Title,
			Body:      body,
			Source:    "自动化任务 · " + sc.Title,
			ProjectID: projID,
		})
	}
	if mode == "notify" || mode == "both" {
		if s.IsConsoleVisible() {
			s.consoleToast(sc.Title + " · " + oneLine(body, 64))
		} else {
			s.showCard(card.Card{
				Title: sc.Title,
				Tone:  theme.SeedIris,
				Blocks: []card.Block{
					{Type: "markdown", Text: body},
				},
			})
		}
		s.surfaceHITL(hitlNotice{
			ID:      "sc-" + sc.ID,
			Title:   sc.Title,
			Body:    body,
			Group:   "hitl-schedule",
			MsgID:   s.chat.next,
			PopLite: true,
		})
	}
}

// cleanupCronSession closes and removes a temporary cron-* backend and its
// ephemeral <workspace>/sessions/cron-* directory after firing completes.
func (s *Shell) cleanupCronSession(sessionID string, primary agent.Backend) {
	if !strings.HasPrefix(sessionID, "cron-") {
		return
	}
	s.sessRT.mu.Lock()
	b := s.sessRT.backends[sessionID]
	delete(s.sessRT.backends, sessionID)
	delete(s.sessRT.loadedFile, sessionID)
	delete(s.sessRT.sessionMu, sessionID)
	delete(s.sessRT.pendingInit, sessionID)
	s.sessRT.mu.Unlock()
	if b != nil && b != primary {
		_ = b.Close()
	}
	if s.mem != nil {
		slug := memory.SanitizeSlug(sessionID)
		if slug != "" && strings.HasPrefix(slug, "cron-") {
			_ = os.RemoveAll(filepath.Join(s.mem.Root(), "sessions", slug))
		}
	}
}

func (s *Shell) scheduleFired(sc apps.ScheduledTask) {
	if sc.EffectiveMode() == apps.ScheduleModeCheckScript {
		s.scheduleCheckScriptFired(sc)
		return
	}
	s.pulseUntil = time.Now().Add(4 * time.Second)
	s.pulseRun++
	// Publish with empty Text so bus listeners receive the event while the
	// user-prompt [context] queue is NEVER polluted with autonomous cron text.
	s.bus.Publish(bus.Event{
		Name: "schedule:task:fired",
	})
	s.usage.log("schedule_fired", map[string]any{"kind": string(sc.Kind), "action": string(sc.Action)})

	switch sc.Action {
	case apps.ActionNotify:
		body := sc.Prompt
		if body == "" {
			body = sc.Title
		}
		s.deliverScheduleOutput(sc, body)
		if s.data != nil && s.data.Schedules != nil {
			s.data.Schedules.RecordOutcome(sc.ID, "ok", "")
		}

	case apps.ActionWikiDream:
		go s.runWikiDreamForSchedule(sc)

	case apps.ActionIdeasScan:
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			summary, err := s.RunIdeasScanNow(ctx)
			if s.data != nil && s.data.Schedules != nil {
				if err != nil {
					s.data.Schedules.RecordRunSummary(sc.ID, "error", "", err.Error())
				} else {
					s.data.Schedules.RecordRunSummary(sc.ID, "ok", summary, "")
				}
			}
		}()

	case apps.ActionPrompt:
		targetSess := s.scheduleExecutionSession(sc)
		prompt := strings.TrimSpace(sc.Prompt)
		if prompt == "" {
			prompt = sc.Title
		}
		// Only mount projects when targeting an existing user session record
		// (isolated cron-* sessions receive project context via prompt header).
		var projPrefix string
		if len(sc.MountedProjects) > 0 {
			if strings.HasPrefix(targetSess, "cron-") {
				projPrefix = fmt.Sprintf("\n[mounted_projects: %s]", strings.Join(sc.MountedProjects, ","))
			} else {
				for _, p := range sc.MountedProjects {
					_ = s.MountProject(targetSess, p)
				}
			}
		}
		extra := ""
		if sc.Category == "watch" && sc.Condition != "" {
			extra = fmt.Sprintf("\n[Watch condition: %s — if satisfied, call schedule_manage(action:\"complete_watch\", id:%q) and report concisely; if NOT satisfied yet, output NO_REPLY so the user is never disturbed.]", sc.Condition, sc.ID)
		} else if sc.Category == "monitor" {
			extra = "\n[Prompt-driven web monitoring: check the requested websites/topics via web_search; if nothing genuinely new changed, output NO_REPLY; if notable updates exist, summarize with exact links.]"
		}
		msg := fmt.Sprintf("[scheduled_task: %s | id:%s | kind:%s | category:%s]%s\n%s%s", sc.Title, sc.ID, sc.Kind, sc.Category, projPrefix, prompt, extra)
		// In single-backend mode, never inject into an active foreground workbench/side chat.
		if s.backendFactory == nil && !s.isMainSession() {
			if s.data != nil && s.data.Schedules != nil {
				s.data.Schedules.RecordRunSummary(sc.ID, "skipped", "isolated runtime unavailable while workbench is active", "")
			}
			return
		}
		// Unattended turns stop once today's unattended spend reaches the cap;
		// check before a backend is spawned for the run.
		if err := s.unattendedSpendGate(); err != nil {
			log.Printf("shell: scheduled task %s not started: %v", sc.ID, err)
			if s.data != nil && s.data.Schedules != nil {
				s.data.Schedules.RecordRunSummary(sc.ID, "skipped", err.Error(), err.Error())
			}
			return
		}
		b := s.backendForSession(targetSess)
		if b != nil {
			isEphemeralCron := strings.HasPrefix(targetSess, "cron-")
			primary := s.backend
			s.beginUnattendedRun(targetSess, b)
			// TurnDone records the single authoritative History entry: the cron-*
			// branch for ephemeral sessions, the scheduled-outcome hook otherwise
			// (so a turn that errors is never recorded as "ok" at dispatch time).
			if !isEphemeralCron {
				s.expectScheduledOutcome(targetSess, sc.ID)
			}
			go func() {
				s.waitSessionReady(targetSess)
				if err := b.Prompt(msg); err != nil {
					s.abandonUnattendedRun(targetSess)
					if !isEphemeralCron {
						s.forgetScheduledOutcome(targetSess, sc.ID)
					}
					if s.data != nil && s.data.Schedules != nil {
						s.data.Schedules.RecordRunSummary(sc.ID, "error", "", err.Error())
					}
					if isEphemeralCron {
						s.cleanupCronSession(targetSess, primary)
					}
					return
				}
			}()
		} else {
			// The session's runtime failed to spawn (backendForSession fails
			// closed): record the run as failed instead of dropping it silently.
			err := s.sessionBackendUnavailable(targetSess)
			log.Printf("shell: scheduled task %s not started: %v", sc.ID, err)
			if s.data != nil && s.data.Schedules != nil {
				s.data.Schedules.RecordRunSummary(sc.ID, "error", "", err.Error())
			}
		}
	}
}

// isolatedProjectSet returns the set of project IDs marked with scope "isolated"
// in either memory.ProjectMeta or legacy console_biz.json (when ProjectMeta.Scope
// has not yet been set).
func (s *Shell) isolatedProjectSet() map[string]bool {
	out := map[string]bool{}
	var bizScopes map[string]string
	if s != nil {
		_, bizScopes, _, _ = s.bizLoadMetaMaps()
	}
	if s != nil && s.mem != nil {
		for _, p := range s.mem.ListProjects(true) {
			biz := bizScopes[p.ID]
			// Only an explicit scope counts here, as before: the Kind fallback of
			// project.EffectiveScope labels a project but never isolates it.
			if p.Origin == nil && strings.TrimSpace(p.Scope) == "" && strings.TrimSpace(biz) == "" {
				continue
			}
			if sc, _ := project.EffectiveScope(p, biz); sc == project.ScopeIsolated {
				out[p.ID] = true
			}
		}
	}
	for pid, sc := range bizScopes {
		if !strings.EqualFold(strings.TrimSpace(sc), "isolated") {
			continue
		}
		sl := memory.SanitizeSlug(pid)
		if sl == "" {
			continue
		}
		if s != nil && s.mem != nil {
			if meta, err := s.mem.GetProject(sl); err == nil && strings.TrimSpace(meta.Scope) != "" && !strings.EqualFold(strings.TrimSpace(meta.Scope), "isolated") {
				continue
			}
		}
		out[sl] = true
	}
	return out
}

// syncLegacyIsolatedScopes backfills ProjectMeta.Scope="isolated" for any
// pre-existing console_biz.json isolated projects whose ProjectMeta.Scope is empty.
func (s *Shell) syncLegacyIsolatedScopes() {
	if s == nil || s.mem == nil {
		return
	}
	_, bizScopes, _, _ := s.bizLoadMetaMaps()
	for pid, sc := range bizScopes {
		if !strings.EqualFold(strings.TrimSpace(sc), "isolated") {
			continue
		}
		if meta, err := s.mem.GetProject(pid); err == nil && strings.TrimSpace(meta.Scope) == "" {
			_ = s.mem.SetProjectScope(pid, "isolated")
		}
	}
}

// BuildReadOnlyIdeasSnapshot compiles a compact, strictly READ-ONLY snapshot of
// the user's workspace (USER.md, Personal Wiki index, active Projects, Calendar,
// Todos, Reminders, Automations, recent main transcript) for the built-in hourly
// Ideas background analyzer.
func (s *Shell) BuildReadOnlyIdeasSnapshot() string {
	s.syncLegacyIsolatedScopes()
	isolated := s.isolatedProjectSet()
	isIsolatedProj := func(pid string) bool {
		if pid == "" {
			return false
		}
		return isolated[memory.SanitizeSlug(pid)] || isolated[pid]
	}
	var sb strings.Builder
	if s.mem != nil {
		if u, _, err := s.mem.Read("user", ""); err == nil && strings.TrimSpace(u) != "" {
			sb.WriteString("[USER.md]\n" + strings.TrimSpace(u) + "\n\n")
		}
		if pw := s.mem.PersonalWiki(); pw != nil {
			if nav := strings.TrimSpace(pw.ReadNavigationDigest(12)); nav != "" {
				sb.WriteString("[personal_wiki]\n" + nav + "\n\n")
			}
		}
		if projs := s.mem.ListProjects(false); len(projs) > 0 {
			var lines []string
			for _, p := range projs {
				if isIsolatedProj(p.ID) {
					continue
				}
				if len(lines) >= 6 {
					break
				}
				entry := fmt.Sprintf("- #%s (%s): %s", p.ID, p.Title, p.Description)
				if notes, err := s.mem.ReadRecentNotes(p.ID, 3, ""); err == nil && !strings.Contains(notes, "no timeline notes") {
					entry += "\n  " + oneLine(notes, 180)
				}
				lines = append(lines, entry)
			}
			if len(lines) > 0 {
				sb.WriteString("[active_projects]\n" + strings.Join(lines, "\n") + "\n\n")
			}
		}
	}
	if s.data != nil {
		if s.data.Calendar != nil {
			if evs := s.data.Calendar.Upcoming(7); len(evs) > 0 {
				var lines []string
				for _, ev := range evs {
					if isIsolatedProj(ev.ProjectID) {
						continue
					}
					lines = append(lines, fmt.Sprintf("- %s (%s → %s, #%s)", ev.Title, ev.StartAt.Format("01-02 15:04"), ev.EndAt.Format("15:04"), ev.ProjectID))
				}
				if len(lines) > 0 {
					sb.WriteString("[upcoming_calendar_7d]\n" + strings.Join(lines, "\n") + "\n\n")
				}
			}
		}
		if s.data.Todos != nil {
			if tds := s.data.Todos.List(apps.FilterOpen); len(tds) > 0 {
				var lines []string
				for _, td := range tds {
					if isIsolatedProj(td.ProjectID) {
						continue
					}
					if len(lines) >= 10 {
						break
					}
					due := ""
					if td.Due != nil {
						due = " due:" + td.Due.Format("01-02")
					}
					lines = append(lines, fmt.Sprintf("- %s%s #%s", td.Title, due, td.ProjectID))
				}
				if len(lines) > 0 {
					sb.WriteString("[open_todos]\n" + strings.Join(lines, "\n") + "\n\n")
				}
			}
		}
		if s.data.Reminders != nil {
			if rems := s.data.Reminders.Upcoming(); len(rems) > 0 {
				sb.WriteString("[upcoming_reminders]\n")
				for i, rm := range rems {
					if i >= 6 {
						break
					}
					fmt.Fprintf(&sb, "- %s @ %s\n", rm.Text, rm.At.Format("01-02 15:04"))
				}
				sb.WriteString("\n")
			}
		}
	}
	if s.sessDB != nil {
		if tr, err := s.sessDB.RecentTranscript(mainSessionID, 12); err == nil && strings.TrimSpace(tr) != "" {
			if rs := []rune(tr); len(rs) > 1600 {
				tr = string(rs[len(rs)-1600:])
			}
			sb.WriteString("[recent_main_transcript]\n" + tr + "\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

// RunIdeasScanNow executes one read-all / write-ideas-only Ideas analysis pass.
// Never modifies projects, memory, calendar, or todos; stays quiet if 0 ideas qualify.
func (s *Shell) RunIdeasScanNow(ctx context.Context) (string, error) {
	if s.data == nil || s.data.Ideas == nil {
		return "", fmt.Errorf("ideas store is not configured")
	}
	if s.wikiLLM == nil {
		return "Ideas scan skipped: model not configured", nil
	}
	snap := s.BuildReadOnlyIdeasSnapshot()
	added, err := s.data.Ideas.RunAnalysis(ctx, apps.IdeasLLMFunc(s.wikiLLM), snap)
	if err != nil {
		return "", err
	}
	if len(added) == 0 {
		return "Ideas 扫描完成：无新增高价值建议（保持安静）", nil
	}
	return fmt.Sprintf("Ideas 扫描完成：静默新增 %d 条建议（可在 Ideas 卡片查看）", len(added)), nil
}

func (s *Shell) runWikiDreamForSchedule(sc apps.ScheduledTask) {
	if s.mem == nil || s.wikiLLM == nil {
		if s.data != nil && s.data.Schedules != nil {
			s.data.Schedules.RecordOutcome(sc.ID, "skipped", "wiki compiler LLM not configured")
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	var notes []string
	// Every step that fails is collected: a Dream with any failed step is
	// recorded as "error", never "ok" (PM-188), while the steps that did
	// succeed are still reported in the summary.
	var failures []string
	// 1. Personal wiki Dreaming from recent main-session verbatim transcript.
	if s.sessDB != nil {
		tr, err := s.sessDB.RecentTranscript(mainSessionID, 60)
		switch {
		case err != nil:
			failures = append(failures, "read main transcript: "+err.Error())
		case strings.TrimSpace(tr) != "":
			rep, err := memory.CompileWiki(ctx, s.mem.PersonalWiki(), s.wikiLLM, memory.CompileInput{
				Kind:        memory.CompileKindTranscript,
				SourceLabel: "dream:" + time.Now().Format("2006-01-02"),
				Sources:     map[string]string{"main_transcript.txt": tr},
			})
			if err != nil {
				failures = append(failures, "personal wiki: "+err.Error())
			} else {
				notes = append(notes, fmt.Sprintf("Personal wiki: %d pages (%d merges)", rep.IndexEntries, rep.MergesApplied))
			}
		}
	}
	// 2. Compile any projects attached to this schedule.
	for _, pid := range sc.MountedProjects {
		if ctx.Err() != nil {
			failures = append(failures, fmt.Sprintf("project %s: %v", pid, ctx.Err()))
			continue
		}
		pw, err := s.mem.ProjectWiki(pid)
		if err != nil {
			failures = append(failures, fmt.Sprintf("project %s: open wiki: %v", pid, err))
			continue
		}
		srcs, err := s.mem.LoadProjectSources(pid)
		if err != nil {
			failures = append(failures, fmt.Sprintf("project %s: load sources: %v", pid, err))
			continue
		}
		if len(srcs) == 0 {
			continue
		}
		rep, err := memory.CompileWiki(ctx, pw, s.wikiLLM, memory.CompileInput{
			Kind:        memory.CompileKindCorpus,
			SourceLabel: "project:" + pid,
			Sources:     srcs,
		})
		if err != nil {
			failures = append(failures, fmt.Sprintf("project %s: %v", pid, err))
			continue
		}
		notes = append(notes, fmt.Sprintf("Project %s: %d pages", pid, rep.IndexEntries))
	}
	summary := "Wiki Dream complete"
	if len(notes) > 0 {
		summary = strings.Join(notes, " · ")
	}
	if len(failures) > 0 {
		errText := strings.Join(failures, "; ")
		log.Printf("shell: wiki dream for schedule %s failed: %s", sc.ID, errText)
		if s.data != nil && s.data.Schedules != nil {
			partial := ""
			if len(notes) > 0 {
				partial = summary
			}
			s.data.Schedules.RecordRunSummary(sc.ID, "error", partial, errText)
		}
		s.onMain(func() {
			s.toast(s.tr("Wiki Dream 执行出错：", "Wiki Dream failed: ") + oneLine(errText, 120))
		})
		return
	}
	if s.data != nil && s.data.Schedules != nil {
		s.data.Schedules.RecordRunSummary(sc.ID, "ok", summary, "")
	}
	s.onMain(func() {
		s.toast(summary)
	})
}

// checkBGWatchdog runs pure-code stall/error detection on tracked background
// tasks and surfaces any tripped checkpoints cleanly.
func (s *Shell) checkBGWatchdog() {
	if s.bgStore == nil {
		return
	}
	for _, t := range s.allBGTasks() {
		if t.Status == "running" {
			if _, ok := s.bgStore.Get(t.ID); !ok {
				_ = s.bgStore.Register(bgmgr.Checkpoint{
					TaskID:          t.ID,
					Title:           t.Title,
					Mode:            t.Mode,
					OriginSessionID: t.OriginSessionID,
					MountedProjects: s.SessionMountedProjects(t.OriginSessionID),
					ArtifactPath:    t.OutputFile,
					Status:          bgmgr.StatusRunning,
				})
			}
			stepSig := strings.TrimSpace(t.ActiveTool)
			s.bgStore.RecordProgressWithSig(t.ID, t.ActiveTool, stepSig, t.ToolCallCount, t.Error != "")
		} else if t.Status == "completed" || t.Status == "failed" || t.Status == "cancelled" {
			if cp, ok := s.bgStore.Get(t.ID); ok && cp.Status == bgmgr.StatusRunning {
				st := bgmgr.StatusCompleted
				if t.Status == "failed" {
					st = bgmgr.StatusFailed
				} else if t.Status == "cancelled" {
					st = bgmgr.StatusCancelled
				}
				_ = s.bgStore.Complete(t.ID, st, &bgmgr.HandoffPacket{
					TaskID:          t.ID,
					TaskTitle:       t.Title,
					OriginSessionID: t.OriginSessionID,
					ArtifactPath:    t.OutputFile,
					Conclusion:      t.Summary,
					WakeupTier:      "AMBIENT",
				})
			}
		}
	}
	alerts := s.bgStore.CheckWatchdog()
	for _, a := range alerts {
		// Actually cancel the runaway/stalled worker so it stops consuming tokens
		// and does not continue mutating state after watchdog suspension.
		s.cancelBGTaskInSession(a.TaskID, a.OriginSessionID, false)
		// PRD MON-03: Unified progress+watchdog loop pushes anomalies straight to
		// the originating session's main thread (reusing the completion wakeup channel)
		// so the main agent can self-steer or present a decision card to the user.
		cp, _ := s.bgStore.Get(a.TaskID)
		wakeup := bgmgr.FormatAnomalyWakeup(a, cp)
		// The wakeup is an unattended turn: it is subject to the daily
		// unattended spend cap. The HITL notice below reaches the user either way.
		if err := s.unattendedSpendGate(); err != nil {
			log.Printf("shell: watchdog wakeup for task %s not sent to %s: %v", a.TaskID, a.OriginSessionID, err)
		} else if b := s.backendForSession(a.OriginSessionID); b != nil {
			originID := a.OriginSessionID
			taskID := a.TaskID
			s.beginUnattendedRun(originID, b)
			go func() {
				if err := b.Prompt(wakeup); err != nil {
					s.abandonUnattendedRun(originID)
					log.Printf("shell: watchdog wakeup for task %s to %s failed: %v", taskID, originID, err)
				}
			}()
		} else {
			// The origin session has no runtime (spawn failed closed); the HITL
			// notice below still reaches the user.
			log.Printf("shell: watchdog wakeup for task %s not sent: %v", a.TaskID, s.sessionBackendUnavailable(a.OriginSessionID))
		}
		s.surfaceHITL(hitlNotice{
			ID:         "bg-wd-" + a.TaskID,
			Title:      s.tr("后台任务异常挂起，需要介入", "Background Task Needs Input"),
			Subtitle:   a.Title,
			Body:       a.Detail,
			Group:      "hitl-bg",
			TargetCard: "builtin:tasks",
			PopLite:    true,
		})
		s.toast(fmt.Sprintf(s.tr("后台任务「%s」已挂起（%s），已通知发起会话主线程", "Background task %q suspended (%s); origin thread notified"), a.Title, a.Reason))
	}
}

// resumeBGCheckpoint resumes a suspended background checkpoint in its origin session.
func (s *Shell) resumeBGCheckpoint(taskID, decision string) error {
	if s.bgStore == nil {
		return fmt.Errorf("checkpoint store unavailable")
	}
	cp, prompt, err := s.bgStore.Resume(taskID, decision)
	if err != nil {
		return err
	}
	b := s.backendForSession(cp.OriginSessionID)
	if b == nil {
		return fmt.Errorf("no backend for origin session %s", cp.OriginSessionID)
	}
	go func() {
		_ = b.Prompt(prompt)
	}()
	s.toast(fmt.Sprintf(s.tr("已在原会话「%s」恢复任务：%s", "Resumed task %q in session %s"), cp.Title, cp.OriginSessionID))
	return nil
}

// ---------- OpenViking-inspired Auto-Recall & Auto-Compile Hooks ----------

// autoRecallPrefix runs fast (~3ms, 0 LLM cost) automatic Knowledge-Wiki + FTS5
// recall plus Main Chat passive Project hit / ambiguity guard (PRD 5.4) right
// before the user's message, preserving static System Prompt KV-Cache.
// Everything is wrapped inside [auto_recall]...[/auto_recall] so restored chat
// history automatically strips it cleanly.
func (s *Shell) autoRecallPrefix(userText string) string {
	return s.autoRecallPrefixFor(s.activeSessID(), userText)
}

func (s *Shell) autoRecallPrefixFor(sessionID, userText string) string {
	sessID := normalizeSessID(sessionID)
	sessKind := s.SessionKind(sessID)
	s.syncLegacyIsolatedScopes()
	isolated := s.isolatedProjectSet()
	mounts := s.SessionMountedProjects(sessID)
	// Strictly prevent isolated projects from being recalled in Main Chat.
	if sessKind == "main" && len(mounts) > 0 && len(isolated) > 0 {
		var filtered []string
		for _, pid := range mounts {
			if isolated[memory.SanitizeSlug(pid)] || isolated[pid] {
				continue
			}
			filtered = append(filtered, pid)
		}
		mounts = filtered
	}
	var innerParts []string
	var recallSources []string
	var passiveHit string
	var ambiguityCands []string

	if s.autoWiki != nil {
		if raw := s.autoWiki.BuildAutoRecall(userText, mounts); raw != "" {
			body := strings.TrimPrefix(raw, "[auto_recall]\n")
			body = strings.TrimSuffix(body, "\n[/auto_recall]\n")
			body = strings.TrimSpace(body)
			// Isolate independent workbenches and side chats from unrelated
			// cross-session verbatim transcript hits so conversations never bleed
			// between parallel workbenches (LIVE-P1-7).
			if sessKind != "main" {
				body = stripPastTranscriptHits(body)
			}
			if body != "" {
				innerParts = append(innerParts, body)
				for _, l := range strings.Split(body, "\n") {
					if strings.HasPrefix(l, "- ") {
						recallSources = append(recallSources, oneLine(strings.TrimPrefix(l, "- "), 64))
					}
				}
			}
		}
	}

	// Deterministic Project routing engine (PRD 5.1 / 5.4): handles project creation
	// signals, 7-day cooldowns, off-topic/switch hints (Main Chat, Side Chat & Workbench),
	// passive hits, multi-project disambiguation, explicit multi-project reads,
	// and unbound session isolation in ~1ms with zero extra LLM calls.
	if s.mem != nil && strings.TrimSpace(userText) != "" {
		dec := s.mem.AnalyzeProjectRouting(memory.ProjectRoutingRequest{
			UserText:        userText,
			SessionKind:     sessKind,
			MountedProjects: mounts,
		})
		s.noteRoutingDecision(sessID, dec)
		if hint := s.mem.FormatRoutingHint(dec); hint != "" {
			innerParts = append(innerParts, hint)
		}
		switch dec.Kind {
		case memory.RoutePassiveHit, memory.RouteSwitchHint:
			if len(dec.MatchedProjects) > 0 {
				passiveHit = dec.MatchedProjects[0].ID
			}
		case memory.RouteAmbiguity:
			for _, p := range dec.MatchedProjects {
				ambiguityCands = append(ambiguityCands, p.ID)
			}
		}
	}

	// PRD CTX-05: Record append-only context assembly evidence receipt.
	if s.mem != nil && strings.TrimSpace(userText) != "" {
		_, activeRules := s.mem.RenderActiveRulesBlock()
		var excluded []string
		for _, p := range s.mem.ListProjects(true) {
			if p.Archived || (!slices.Contains(mounts, p.ID) && p.ID != passiveHit) {
				excluded = append(excluded, p.ID)
			}
		}
		_ = s.mem.RecordContextReceipt(memory.ContextReceipt{
			SessionID:           sessID,
			SessionKind:         sessKind,
			PromptPreview:       userText,
			ActiveRules:         activeRules,
			MountedProjects:     slices.Clone(mounts),
			PassiveProjectHit:   passiveHit,
			AmbiguityCandidates: ambiguityCands,
			AutoRecallSources:   recallSources,
			ExcludedProjects:    excluded,
		})
	}

	if len(innerParts) == 0 {
		return ""
	}
	return "[auto_recall]\n" + strings.Join(innerParts, "\n") + "\n[/auto_recall]\n"
}

// stripPastTranscriptHits removes the cross-session "past_transcript_hits:"
// section from BuildAutoRecall output so isolated workbenches and side chats
// never receive verbatim snippets from other concurrent workbenches.
func stripPastTranscriptHits(body string) string {
	idx := strings.Index(body, "past_transcript_hits:")
	if idx < 0 {
		return body
	}
	return strings.TrimSpace(body[:idx])
}

// maybeAutoDreamAsync checks the main-session watermark (with tail protection)
// and quietly runs Knowledge-Wiki Dreaming in the background when crossed.
func (s *Shell) maybeAutoDreamAsync() {
	if s.autoWiki == nil || s.wikiLLM == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ran, rep, err := s.autoWiki.MaybeAutoDream(ctx, s.wikiLLM)
		if err != nil {
			log.Printf("auto-wiki dream failed: %v", err)
			return
		}
		if ran && rep.IndexEntries > 0 {
			log.Printf("auto-wiki dream: compiled %d pages (%d merges)", rep.IndexEntries, rep.MergesApplied)
		}
	}()
}

// maybeAutoCompileProjectsAsync checks if any Project's sources/ directory
// changed on disk and quietly compiles its Knowledge-Wiki in the background.
func (s *Shell) maybeAutoCompileProjectsAsync() {
	if s.autoWiki == nil || s.wikiLLM == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		reports, _ := s.autoWiki.MaybeAutoCompileProjects(ctx, s.wikiLLM)
		for _, rep := range reports {
			r := rep
			log.Printf("auto-wiki project compile: %s -> %d pages (%d conflicts)", r.WikiRoot, r.IndexEntries, r.ConflictsAdded)
			s.onMain(func() {
				s.invalidate()
			})
		}
	}()
}
