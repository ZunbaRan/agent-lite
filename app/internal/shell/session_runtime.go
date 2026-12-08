package shell

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bgmgr"
	"agentlite/internal/bus"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// BackendFactory constructs an isolated agent.Backend for a concurrent session
// (e.g. a Side Chat with its own <workspace>/sessions/<id>/ and bg_artifacts/).
type BackendFactory func(sessionID, sessionDir, bgArtifactDir string) (agent.Backend, error)

// backendForSession returns the dedicated agent.Backend for sessionID.
// Main Chat uses s.backend; Side Chats lazily spawn isolated runtimes when
// s.backendFactory is configured so switching sessions NEVER aborts running turns
// and background workers wake up their originating session directly.
func (s *Shell) backendForSession(sessionID string) agent.Backend {
	if sessionID == "" || sessionID == mainSessionID {
		return s.backend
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

	var sessDir, bgDir string
	if s.mem != nil {
		if d, err := s.mem.SessionDir(sessionID); err == nil {
			sessDir = d
			bgDir = d + "/bg_artifacts"
		}
	}
	b, err := s.backendFactory(sessionID, sessDir, bgDir)
	if err != nil {
		log.Printf("shell: spawn concurrent runtime for %s failed: %v (falling back to primary)", sessionID, err)
		return s.backend
	}

	s.sessRT.mu.Lock()
	if existing, ok := s.sessRT.backends[sessionID]; ok {
		s.sessRT.mu.Unlock()
		go existing.Close()
		return existing
	}
	s.sessRT.backends[sessionID] = b
	s.sessRT.mu.Unlock()

	go s.pumpSessionEvents(sessionID, b)
	return b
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
	s.sessRT.mu.Lock()
	b, ok := s.sessRT.backends[sessionID]
	delete(s.sessRT.backends, sessionID)
	s.sessRT.mu.Unlock()
	if ok && b != nil {
		go b.Close()
	}
}

// closeAllSessionRuntimes cleans up all spawned side-chat runtimes on app quit.
func (s *Shell) closeAllSessionRuntimes() {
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
}

// pumpSessionEvents forwards events from a dedicated side-chat backend to the
// main UI thread without colliding with the currently viewed session.
func (s *Shell) pumpSessionEvents(sessionID string, b agent.Backend) {
	for ev := range b.Events() {
		e := ev
		s.onMain(func() {
			s.applySessionEvent(sessionID, e)
		})
	}
}

// applySessionEvent routes an agent event to the active chat if sessionID is
// currently focused, or updates that session's background cache silently when
// the user is viewing a different session.
func (s *Shell) applySessionEvent(sessionID string, e agent.Event) {
	if sessionID == "" {
		sessionID = mainSessionID
	}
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
	case agent.StatusChg:
		if e.Status == agent.Busy {
			st.running = true
		} else if e.Status == agent.Ready || e.Status == agent.Offline {
			st.running = false
			st.tool = ""
		}
	case agent.TextDelta:
		st.running = true
		var last *message
		if n := len(st.msgs); n > 0 && st.msgs[n-1].role == roleAgent && !st.msgs[n-1].done {
			last = st.msgs[n-1]
		} else {
			last = &message{role: roleAgent}
			st.msgs = append(st.msgs, last)
		}
		last.text += e.Text
		st.tool = ""
	case agent.ToolStart:
		st.running = true
		_, lbl := s.classifyToolPhase(e.Tool)
		st.tool = lbl
	case agent.ToolEnd:
		st.tool = ""
	case agent.Error:
		st.msgs = append(st.msgs, &message{role: roleNotice, text: e.Text, isErr: true, done: true})
	case agent.TurnDone:
		st.running = false
		st.tool = ""
		var replyText string
		for _, m := range st.msgs {
			if m.role == roleAgent {
				m.done = true
				if strings.TrimSpace(m.text) != "" {
					replyText = m.text
				}
			}
		}
		if !e.Aborted && strings.TrimSpace(replyText) != "" {
			s.recordSessionActivityFor(sessionID, false, replyText)
		}
		// Mark unread and surface a lightweight notification linking back to this session.
		title := sessionID
		for i := range s.sess.records {
			if s.sess.records[i].ID == sessionID {
				s.sess.records[i].Unread = true
				if s.sess.records[i].Title != "" {
					title = s.sess.records[i].Title
				}
				break
			}
		}
		s.saveSessions()
		if !e.Aborted {
			s.toast(fmt.Sprintf(s.tr("后台会话「%s」已回复，可在工作区切换查看", "Session %q finished in background"), title))
		}
	}
	s.invalidate()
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
				cur = append(cur, slug)
			}
			s.sess.records[i].MountedProjects = cur
			if s.sess.records[i].Kind == "side" && s.sess.records[i].Project == "" {
				s.sess.records[i].Project = slug
			}
			s.saveSessions()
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

// ---------- Scheduled Task Execution & Knowledge-Wiki Dreaming ----------

func (s *Shell) scheduleFired(sc apps.ScheduledTask) {
	s.pulseUntil = time.Now().Add(4 * time.Second)
	s.pulseRun++
	s.bus.Publish(bus.Event{
		Name: "schedule:task:fired",
		Text: fmt.Sprintf("scheduled task %q (%s/%s) fired", sc.Title, sc.Kind, sc.Action),
	})
	s.usage.log("schedule_fired", map[string]any{"kind": string(sc.Kind), "action": string(sc.Action)})

	switch sc.Action {
	case apps.ActionNotify:
		body := sc.Prompt
		if body == "" {
			body = sc.Title
		}
		s.notify("sc-"+sc.ID, sc.Title, body)
		s.showCard(card.Card{
			Title: sc.Title,
			Tone:  theme.SeedIris,
			Blocks: []card.Block{
				{Type: "markdown", Text: body},
			},
		})
		if s.data != nil && s.data.Schedules != nil {
			s.data.Schedules.RecordOutcome(sc.ID, "ok", "")
		}

	case apps.ActionWikiDream:
		go s.runWikiDreamForSchedule(sc)

	case apps.ActionPrompt:
		targetSess := sc.TargetSession
		if targetSess == "" {
			targetSess = mainSessionID
		}
		prompt := strings.TrimSpace(sc.Prompt)
		if prompt == "" {
			prompt = sc.Title
		}
		// Mount any projects specified on the schedule before firing.
		for _, p := range sc.MountedProjects {
			_ = s.MountProject(targetSess, p)
		}
		msg := fmt.Sprintf("[scheduled_task: %s | id:%s | kind:%s]\n%s", sc.Title, sc.ID, sc.Kind, prompt)
		b := s.backendForSession(targetSess)
		if b != nil {
			go func() {
				if err := b.Prompt(msg); err != nil {
					if s.data != nil && s.data.Schedules != nil {
						s.data.Schedules.RecordOutcome(sc.ID, "error", err.Error())
					}
					return
				}
				if s.data != nil && s.data.Schedules != nil {
					s.data.Schedules.RecordOutcome(sc.ID, "ok", "")
				}
			}()
		}
	}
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
	// 1. Personal wiki Dreaming from recent main-session verbatim transcript.
	if s.sessDB != nil {
		if tr, err := s.sessDB.RecentTranscript(mainSessionID, 60); err == nil && strings.TrimSpace(tr) != "" {
			rep, err := memory.CompileWiki(ctx, s.mem.PersonalWiki(), s.wikiLLM, memory.CompileInput{
				Kind:        memory.CompileKindTranscript,
				SourceLabel: "dream:" + time.Now().Format("2006-01-02"),
				Sources:     map[string]string{"main_transcript.txt": tr},
			})
			if err != nil {
				if s.data != nil && s.data.Schedules != nil {
					s.data.Schedules.RecordOutcome(sc.ID, "error", err.Error())
				}
				return
			}
			notes = append(notes, fmt.Sprintf("Personal wiki: %d pages (%d merges)", rep.IndexEntries, rep.MergesApplied))
		}
	}
	// 2. Compile any projects attached to this schedule.
	for _, pid := range sc.MountedProjects {
		pw, err := s.mem.ProjectWiki(pid)
		if err != nil {
			continue
		}
		srcs, err := s.mem.LoadProjectSources(pid)
		if err != nil || len(srcs) == 0 {
			continue
		}
		rep, err := memory.CompileWiki(ctx, pw, s.wikiLLM, memory.CompileInput{
			Kind:        memory.CompileKindCorpus,
			SourceLabel: "project:" + pid,
			Sources:     srcs,
		})
		if err == nil {
			notes = append(notes, fmt.Sprintf("Project %s: %d pages", pid, rep.IndexEntries))
		}
	}
	summary := "Wiki Dream complete"
	if len(notes) > 0 {
		summary = strings.Join(notes, " · ")
	}
	if s.data != nil && s.data.Schedules != nil {
		s.data.Schedules.RecordOutcome(sc.ID, "ok", "")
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
			s.bgStore.RecordProgress(t.ID, t.ActiveTool, t.ToolCallCount, false)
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
		s.notify("bg-wd-"+a.TaskID, s.tr("后台任务异常挂起", "Background Task Suspended"), a.Title+": "+a.Detail)
		s.toast(fmt.Sprintf(s.tr("后台任务「%s」已挂起（%s），可在任务面板恢复", "Background task %q suspended (%s)"), a.Title, a.Reason))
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
// recall right before the user's message, preserving static System Prompt KV-Cache.
func (s *Shell) autoRecallPrefix(userText string) string {
	if s.autoWiki == nil {
		return ""
	}
	return s.autoWiki.BuildAutoRecall(userText, s.SessionMountedProjects(s.sess.activeID))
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
		if ran && err == nil && rep.IndexEntries > 0 {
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
