package shell

import (
	"slices"
	"strings"

	"agentlite/internal/agent"
)

func (s *Shell) setPromptRetry(notice *message, req queuedPrompt) {
	notice.actionL = s.tr("重试", "Retry")
	notice.action = func() {
		if !s.chat.running && s.activeSessID() == req.sessID {
			s.dispatchAttachmentsWithContext(req.text, "retry", false, req.imgs, req.files, false, req.wbPrefix)
		}
	}
}

func (s *Shell) retryLastUser(notice *message, sid string, msgs []*message) {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil || m.role != roleUser {
			continue
		}
		if m.retry != nil {
			s.setPromptRetry(notice, *m.retry)
		} else if m.text != "" && len(m.parts) == 0 {
			s.setPromptRetry(notice, queuedPrompt{sessID: sid, text: m.text})
		}
		return
	}
}

// submitUserPrompt shares the preflight boundary across active, queued and
// background sends. Only an accepted request can write durable attachments.
func (s *Shell) submitUserPrompt(m *message, req queuedPrompt, wire string, queued, steer bool) {
	sid := req.sessID
	s.clearSessionInterrupted(sid)
	b := s.backendForSession(sid)
	m.retry = &req
	m.awaitingPrompt = true
	s.reserveUserMedia(m, req.imgs, req.files)
	hasMedia := len(req.imgs)+len(req.files) > 0
	if hasMedia {
		m.mediaWrites++
	}
	go func() {
		s.waitSessionReady(sid)
		mu := s.sessionLock(sid)
		mu.Lock()
		sc, _ := b.(agent.SessionController)
		prior := priorUserEntries(sc)
		var err error
		multi, _ := b.(agent.SteeringController)
		switch {
		case b == nil:
			// The session's runtime failed to spawn; never fall back to
			// another session's runtime.
			err = s.sessionBackendUnavailable(sid)
		case steer && multi != nil:
			err = multi.Steer(wire, req.imgs)
		case queued && multi != nil:
			err = multi.FollowUp(wire, req.imgs)
		case len(req.imgs) > 0 && multi != nil:
			err = multi.PromptWithImages(wire, req.imgs)
		default:
			err = b.Prompt(wire)
		}
		mu.Unlock()
		if err != nil {
			s.returnSnapshotSeed(sid, wire)
			s.onMain(func() {
				if hasMedia {
					defer m.finishMediaWrite()
				}
				m.retry = nil
				if !queued && isCompactionBusyErr(err) {
					if sid == s.activeSessID() {
						s.chat.running = false
						s.liteFinishTurn()
						s.chat.msgs = slices.DeleteFunc(s.chat.msgs, func(x *message) bool { return x == m })
					} else if st := s.sess.cache[sid]; st != nil {
						st.running = false
						st.msgs = slices.DeleteFunc(st.msgs, func(x *message) bool { return x == m })
					}
					s.enqueueCompactionAttachments(sid, req.text, req.origin, req.imgs, req.files)
					return
				}
				label := s.tr("发送失败：", "Couldn't send: ")
				if steer {
					label = s.tr("插话失败：", "Steer failed: ")
				} else if queued {
					label = s.tr("排队发送失败：", "Queue failed: ")
				}
				s.appendSessionError(req, label+err.Error(), queued && !steer, !queued)
			})
			return
		}
		s.userPromptAccepted(sid, m, sc, prior, req.imgs, req.files)
	}()
}

func priorUserEntries(sc agent.SessionController) map[string]bool {
	prior := map[string]bool{}
	if sc != nil {
		for _, sm := range sc.SessionMessages() {
			if sm.Role == "user" && sm.EntryID != "" {
				prior[sm.EntryID] = true
			}
		}
	}
	return prior
}

// userPromptAccepted ties m to its entry in the session file and archives
// its attachments, once the backend took it. Runs off the main thread.
func (s *Shell) userPromptAccepted(sid string, m *message, sc agent.SessionController, prior map[string]bool, imgs []agent.ImageAttachment, files []string) {
	hasMedia := len(imgs)+len(files) > 0
	var entries []agent.SessionMessage
	if sc != nil {
		entries = sc.SessionMessages()
	}
	s.onMainNoInv(func() {
		if hasMedia {
			defer m.finishMediaWrite()
		}
		m.awaitingPrompt = false
		if sc != nil {
			m.priorUsers = prior
			// A fast settled event may already have overtaken this callback.
			if m.retry == nil {
				entries = sc.SessionMessages()
			}
		}
		var msgs []*message
		if sid == s.activeSessID() {
			msgs = s.chat.msgs
		} else if st := s.sess.cache[sid]; st != nil {
			msgs = st.msgs
		}
		if !slices.Contains(msgs, m) {
			return
		}
		s.bindNewUserEntries(sid, msgs, entries)
		s.archiveUserMedia(sid, m, imgs, files)
	})
}

// Pi can return from Prompt before writing the user message. Never use the
// previous tail as a fallback. Reconcile again when the turn settles.
func (s *Shell) bindNewUserEntries(sid string, msgs []*message, entries []agent.SessionMessage) {
	used := map[string]bool{}
	for _, m := range msgs {
		if m != nil && m.role == roleUser && m.entryID != "" {
			used[m.entryID] = true
		}
	}
	for _, m := range msgs {
		if m == nil || m.role != roleUser || m.entryID != "" || m.awaitingPrompt || m.priorUsers == nil {
			continue
		}
		for _, e := range entries {
			if e.Role != "user" || e.EntryID == "" || used[e.EntryID] || m.priorUsers[e.EntryID] {
				continue
			}
			if e.Text != "" && strings.TrimSpace(e.Text) != strings.TrimSpace(m.text) {
				continue
			}
			m.entryID = e.EntryID
			m.priorUsers = nil
			used[e.EntryID] = true
			s.bindUserMedia(sid, m)
			break
		}
	}
}

func (s *Shell) syncSessionEntries(sid string, msgs []*message) {
	needSync := false
	for _, m := range msgs {
		if m == nil {
			continue
		}
		m.retry = nil // an error notice retains its own snapshot
		if m.priorUsers != nil || m.needsReceipt {
			needSync = true
		}
	}
	if !needSync {
		return
	}
	if sc, ok := s.backendForSession(sid).(agent.SessionController); ok {
		entries := sc.SessionMessages()
		s.bindNewUserEntries(sid, msgs, entries)
		s.bindAssistantReceipts(sid, entries, msgs)
	}
}
