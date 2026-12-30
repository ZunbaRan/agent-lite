package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
)

type museParallelExchange struct {
	userText      string
	assistantText string
}

type museActiveRunner struct {
	rxSessID     string
	parentSessID string
	backend      agent.Backend
}

type museReceptionState struct {
	mu          sync.Mutex
	active      map[string]*museActiveRunner
	pendingSync map[string][]museParallelExchange
}

var (
	museStatesMu sync.Mutex
	museStates   = map[*Shell]*museReceptionState{}
)

func museExt(s *Shell) *museReceptionState {
	museStatesMu.Lock()
	defer museStatesMu.Unlock()
	st := museStates[s]
	if st == nil {
		st = &museReceptionState{
			active:      map[string]*museActiveRunner{},
			pendingSync: map[string][]museParallelExchange{},
		}
		museStates[s] = st
	}
	return st
}

// settleQueuedTurnBoundary closes any open assistant bubble from the just-finished
// sub-turn and promotes the next queuedFollowUp user bubble into active execution
// so its incoming reply renders strictly BELOW that user question.
func settleQueuedTurnBoundary(msgs []*message, queuedCount *int) (settledAgents []*message, promotedUser *message) {
	cut := activeTranscriptEnd(msgs)
	for i := 0; i < cut; i++ {
		m := msgs[i]
		if m != nil && m.role == roleAgent && !m.done && !m.museParallel {
			m.done = true
			m.deltas = deltaBuffer{}
			settledAgents = append(settledAgents, m)
		}
	}
	for _, m := range msgs {
		if m != nil && m.role == roleUser && m.queuedFollowUp {
			m.queuedFollowUp = false
			promotedUser = m
			break
		}
	}
	if promotedUser != nil && queuedCount != nil && *queuedCount > 0 {
		*queuedCount--
	}
	return settledAgents, promotedUser
}

// museParallelBGTasks collects background tasks spawned by concurrent Muse
// receptionists and attributes them to their originating parent session.
func (s *Shell) museParallelBGTasks() []agent.BGTask {
	if s == nil {
		return nil
	}
	st := museExt(s)
	st.mu.Lock()
	runners := make([]*museActiveRunner, 0, len(st.active))
	for _, r := range st.active {
		runners = append(runners, r)
	}
	st.mu.Unlock()

	var out []agent.BGTask
	for _, r := range runners {
		if ctrl, ok := r.backend.(agent.BackgroundController); ok && ctrl != nil {
			for _, t := range ctrl.BGTasks() {
				if t.OriginSessionID == "" || strings.HasPrefix(t.OriginSessionID, "muse-rx-") {
					t.OriginSessionID = r.parentSessID
				}
				out = append(out, t)
			}
		}
	}
	return out
}

func hasActiveBackendBGTasks(b agent.Backend) bool {
	ctrl, ok := b.(agent.BackgroundController)
	if !ok || ctrl == nil {
		return false
	}
	for _, t := range ctrl.BGTasks() {
		if isBGActive(t.Status) {
			return true
		}
	}
	return false
}

// tryDispatchMuseParallelTurn handles a new user message sent in Muse mode
// (Main Chat, Muse Side Chat, or Lite) while an earlier foreground turn is
// still running. Instead of pushing the user into a serial FollowUp queue, it
// forks an ephemeral KV-Cache-sharing snapshot receptionist to answer (or
// dispatch a background task) immediately right below the user's new bubble,
// while the earlier turn finishes uninterrupted above it.
func (s *Shell) tryDispatchMuseParallelTurn(activeSessID, fullDisplayText, wirePayload string, req queuedPrompt, apps []string) bool {
	if s == nil || s.backendFactory == nil || s.isWorkbenchSessionActive() {
		return false
	}
	rec := s.sessionByID(activeSessID)
	if rec != nil && (rec.Kind == "workbench" || rec.Kind == "bot_group" || isSyncedRec(rec)) {
		return false
	}
	parentBackend := s.backendForSession(activeSessID)
	if parentBackend == nil {
		return false
	}
	parentFile := ""
	if sc, ok := parentBackend.(agent.SessionController); ok && sc != nil {
		parentFile = strings.TrimSpace(sc.CurrentSessionFile())
	}
	if parentFile == "" && rec != nil {
		parentFile = strings.TrimSpace(rec.SessionFile)
	}
	if parentFile == "" {
		return false
	}
	if fi, err := os.Stat(parentFile); err != nil || fi.IsDir() || fi.Size() == 0 {
		return false
	}

	sessCwd := s.ActiveWorkDirForSession(activeSessID)
	if strings.TrimSpace(sessCwd) == "" && s.mem != nil {
		sessCwd = s.mem.Root()
	}
	effModel, effThinking := s.EffectiveSessionModelThinking(activeSessID)

	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	uMsg := &message{
		id:           s.nextMsgID(),
		role:         roleUser,
		text:         fullDisplayText,
		done:         true,
		museParallel: true,
		ctx:          apps,
		createdAt:    now,
	}
	aMsg := &message{
		id:           s.nextMsgID(),
		role:         roleAgent,
		museParallel: true,
		model:        effModel,
		createdAt:    now,
	}
	s.reserveUserMedia(uMsg, req.imgs, req.files)
	s.chat.msgs = append(s.chat.msgs, uMsg, aMsg)
	if len(s.chat.msgs) > 200 {
		s.chat.msgs = s.chat.msgs[len(s.chat.msgs)-200:]
	}
	streamExt(s).ensureMsgSigs(aMsg)
	s.markStreamUserMsg(uMsg.id)
	s.markPanelUserSend()
	s.recordSessionActivity(true, fullDisplayText)
	s.recordBotOwnChatTurn(activeSessID, true, fullDisplayText)

	rxSessID := fmt.Sprintf("muse-rx-%d", time.Now().UnixNano())
	rxDir, err := os.MkdirTemp("", "agentlite-muse-rx-*")
	if err != nil {
		// Revert appended bubbles only if temp dir allocation fails.
		s.chat.msgs = s.chat.msgs[:max(0, len(s.chat.msgs)-2)]
		return false
	}

	mst := museExt(s)
	go func() {
		cleanupDir := true
		var rxBackend agent.Backend
		defer func() {
			if rxBackend != nil {
				// Wait if this receptionist dispatched a background worker task so the worker finishes cleanly.
				for hasActiveBackendBGTasks(rxBackend) {
					time.Sleep(1500 * time.Millisecond)
				}
				mst.mu.Lock()
				delete(mst.active, rxSessID)
				mst.mu.Unlock()
				_ = rxBackend.Close()
			}
			if cleanupDir {
				_ = os.RemoveAll(rxDir)
			}
		}()

		childPath, forkErr := pigo.ForkSessionFileAt(parentFile, rxDir, sessCwd, "", "Muse Reception")
		if forkErr != nil {
			s.failMuseParallelBubble(activeSessID, aMsg, forkErr.Error())
			return
		}
		b, spawnErr := s.backendFactory(rxSessID, rxDir, filepath.Join(rxDir, "bg_artifacts"))
		if spawnErr != nil || b == nil {
			errTxt := "failed to start parallel receptionist"
			if spawnErr != nil {
				errTxt = spawnErr.Error()
			}
			s.failMuseParallelBubble(activeSessID, aMsg, errTxt)
			return
		}
		rxBackend = b
		mst.mu.Lock()
		mst.active[rxSessID] = &museActiveRunner{
			rxSessID:     rxSessID,
			parentSessID: activeSessID,
			backend:      rxBackend,
		}
		mst.mu.Unlock()

		if sc, ok := rxBackend.(agent.SessionController); ok && sc != nil {
			if _, swErr := sc.SwitchSession(childPath); swErr != nil {
				s.failMuseParallelBubble(activeSessID, aMsg, swErr.Error())
				return
			}
		}
		if effModel != "" || effThinking != "" {
			_ = rxBackend.SetModel(effModel, effThinking)
		}

		parallelPrompt := "[muse_parallel_turn]\n" +
			"The user sent this new message in Muse mode while an earlier foreground turn is still finishing in parallel above. " +
			"Answer this new message directly and concisely right now (1–3 sentences), or if it is a new multi-step/heavy job, immediately offload it via bg_task_dispatch / subagent and confirm in 1–2 sentences. " +
			"Do NOT repeat or redo the earlier parallel turn.\n" +
			"[/muse_parallel_turn]\n\n" + wirePayload

		var sendErr error
		if multi, ok := rxBackend.(agent.SteeringController); ok && len(req.imgs) > 0 {
			sendErr = multi.PromptWithImages(parallelPrompt, req.imgs)
		} else {
			sendErr = rxBackend.Prompt(parallelPrompt)
		}
		if sendErr != nil {
			s.failMuseParallelBubble(activeSessID, aMsg, sendErr.Error())
			return
		}

		started := time.Now()
		for ev := range rxBackend.Events() {
			switch ev.Kind {
			case agent.TextDelta:
				delta := ev.Text
				if delta == "" {
					continue
				}
				s.onMainNoInv(func() {
					first := aMsg.appendTextDelta(delta)
					s.notifyStreamTextDelta(aMsg)
					if first {
						s.invalidate()
					}
				})
			case agent.Error:
				errTxt := strings.TrimSpace(ev.Text)
				if errTxt != "" {
					s.onMain(func() {
						if strings.TrimSpace(aMsg.text) == "" {
							aMsg.text = errTxt
							aMsg.isErr = true
							s.notifyStreamTextDelta(aMsg)
						}
						s.invalidate()
					})
				}
			case agent.TurnDone:
				elapsed := time.Since(started)
				s.onMain(func() {
					aMsg.done = true
					aMsg.elapsed = elapsed
					aMsg.deltas = deltaBuffer{}
					if !s.chat.running {
						aMsg.museParallel = false
						uMsg.museParallel = false
					}
					s.syncStreamMsgState(aMsg)
					reply := strings.TrimSpace(aMsg.text)
					if reply != "" {
						s.recordSessionActivityFor(activeSessID, false, reply)
						mst.mu.Lock()
						mst.pendingSync[activeSessID] = append(mst.pendingSync[activeSessID], museParallelExchange{
							userText:      fullDisplayText,
							assistantText: reply,
						})
						mst.mu.Unlock()
						s.flushCompletedMuseExchanges(activeSessID)
					}
					s.invalidate()
				})
				return
			}
		}
	}()
	return true
}

func (s *Shell) failMuseParallelBubble(sessID string, aMsg *message, errText string) {
	s.onMain(func() {
		aMsg.text = errText
		aMsg.isErr = true
		aMsg.done = true
		aMsg.museParallel = false
		s.syncStreamMsgState(aMsg)
		_ = sessID
		s.invalidate()
	})
}

// flushCompletedMuseExchanges writes finished parallel Muse Q&A exchanges back
// onto the parent session's JSONL branch as soon as the parent backend is idle,
// keeping both LLM context and post-restart session history 100% continuous.
func (s *Shell) flushCompletedMuseExchanges(sessionID string) {
	if s == nil {
		return
	}
	sid := normalizeSessID(sessionID)
	if s.isSessionRunning(sid) || s.isSessionCompacting(sid) {
		return
	}
	b := s.backendForSession(sid)
	rec, ok := b.(agent.ParallelExchangeRecorder)
	if !ok || rec == nil {
		return
	}
	mst := museExt(s)
	mst.mu.Lock()
	items := mst.pendingSync[sid]
	delete(mst.pendingSync, sid)
	mst.mu.Unlock()
	if len(items) == 0 {
		return
	}
	go func() {
		s.waitSessionReady(sid)
		mu := s.sessionLock(sid)
		mu.Lock()
		defer mu.Unlock()
		for _, it := range items {
			if err := rec.RecordParallelExchange(it.userText, it.assistantText); err != nil {
				// Re-queue if the parent started another turn concurrently.
				mst.mu.Lock()
				mst.pendingSync[sid] = append([]museParallelExchange{it}, mst.pendingSync[sid]...)
				mst.mu.Unlock()
				return
			}
		}
	}()
}
