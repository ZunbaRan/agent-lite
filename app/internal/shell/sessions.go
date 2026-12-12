package shell

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/worktree"
)

const (
	mainSessionID          = "main"
	sweetSpotCompactTokens = 96_000
	autoCompactCooldown    = 15 * time.Minute
)

// SessionRecord tracks one conversation thread inside Agent Lite's single
// personal workspace: one permanent Main Chat ("main") plus zero or more
// isolated, disposable Side Chats ("side-*").
type SessionRecord struct {
	ID                string    `json:"id"`
	Kind              string    `json:"kind"` // "main" | "side" | "workbench"
	Title             string    `json:"title"`
	Project           string    `json:"project,omitempty"`          // legacy single bound slug (synced with MountedProjects)
	MountedProjects   []string  `json:"mounted_projects,omitempty"` // dynamically mounted top-level Project directories
	SessionFile       string    `json:"session_file,omitempty"`
	Preview           string    `json:"preview,omitempty"`
	MsgCount          int       `json:"msg_count"`
	Promoted          bool      `json:"promoted,omitempty"`
	Unread            bool      `json:"unread,omitempty"`
	ParentID          string    `json:"parent_id,omitempty"`
	RelationKind      string    `json:"relation_kind,omitempty"` // "" | "side_task" | "fork"
	ForkedFromEntryID string    `json:"forked_from_entry_id,omitempty"`
	ForkedFromTitle   string    `json:"forked_from_title,omitempty"`
	WorkDir           string    `json:"work_dir,omitempty"`
	WorktreePath      string    `json:"worktree_path,omitempty"`
	WorktreeBranch    string    `json:"worktree_branch,omitempty"`
	Model             string    `json:"model,omitempty"`
	Thinking          string    `json:"thinking,omitempty"`
	PermissionMode    string    `json:"permission_mode,omitempty"` // "ask" | "auto-safe" | "full"
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

type sessionsDisk struct {
	ActiveID string          `json:"active_id"`
	Sessions []SessionRecord `json:"sessions"`
}

type cachedChatState struct {
	msgs                []*message
	chips               []capability.Chip
	sessionLang         string
	scopeSent           bool
	running             bool
	tool                string
	mountedSig          string
	worktreeSig         string
	pendingImages       []agent.ImageAttachment
	queuedCount         int
	sideTaskAnnotations []sideTaskAnnotation
}

type queuedPrompt struct {
	sessID string
	text   string
	origin string
}

type sessionsState struct {
	activeID        string
	records         []SessionRecord
	cache           map[string]*cachedChatState
	scopeSent       bool           // whether [chat_scope: ...] has been sent in the active session
	mountedSig      string         // signature of mounted projects sent to active session (triggers tail refresh on change)
	worktreeSig     string         // signature of worktree/work_dir sent to active session (triggers tail refresh on change)
	restoring       bool           // true while RestoreMainSession is hydrating persisted JSONL history
	postCompaction  bool           // true right after compaction: inject fresh L0 INDEX digest on next turn
	compacting      bool           // guards concurrent proactive sweet-spot compaction
	lastCompactAt   time.Time      // cooldown for proactive sweet-spot compaction
	compactionQueue []queuedPrompt // prompts buffered while compaction is in progress; auto-flushed when ready
	compactFlushGen uint64
}

func (s *Shell) initSessions() {
	s.sess.cache = map[string]*cachedChatState{}
	now := s.data.Now()
	if s.dir != nil {
		var disk sessionsDisk
		if err := s.dir.Load("sessions.json", &disk); err == nil {
			s.sess.records = disk.Sessions
		}
	}
	mainIdx := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == mainSessionID })
	if mainIdx < 0 {
		s.sess.records = append([]SessionRecord{{
			ID:        mainSessionID,
			Kind:      "main",
			Title:     s.tr("主工作区", "Main Workspace"),
			CreatedAt: now,
			UpdatedAt: now,
		}}, s.sess.records...)
	} else if mainIdx > 0 {
		mainRec := s.sess.records[mainIdx]
		s.sess.records = append([]SessionRecord{mainRec}, append(s.sess.records[:mainIdx], s.sess.records[mainIdx+1:]...)...)
	}
	s.sess.activeID = mainSessionID
}

func (s *Shell) saveSessions() {
	if s.dir == nil {
		return
	}
	_ = s.dir.Save("sessions.json", sessionsDisk{
		ActiveID: s.sess.activeID,
		Sessions: s.sess.records,
	})
}

func (s *Shell) isMainSession() bool {
	return s.sess.activeID == "" || s.sess.activeID == mainSessionID
}

func (s *Shell) activeSession() *SessionRecord {
	id := s.sess.activeID
	if id == "" {
		id = mainSessionID
	}
	for i := range s.sess.records {
		if s.sess.records[i].ID == id {
			return &s.sess.records[i]
		}
	}
	return nil
}

func (s *Shell) mainSession() *SessionRecord {
	for i := range s.sess.records {
		if s.sess.records[i].ID == mainSessionID {
			return &s.sess.records[i]
		}
	}
	return nil
}

func (s *Shell) sessionByID(id string) *SessionRecord {
	if id == "" {
		id = mainSessionID
	}
	for i := range s.sess.records {
		if s.sess.records[i].ID == id {
			return &s.sess.records[i]
		}
	}
	return nil
}

// ActiveWorkDir returns the effective working directory for rec:
// 1) rec.WorktreePath if set and exists on disk,
// 2) rec.WorkDir if set and exists on disk,
// 3) s.mem.Root() fallback.
func (s *Shell) ActiveWorkDir(rec *SessionRecord) string {
	if rec != nil {
		if wt := strings.TrimSpace(rec.WorktreePath); wt != "" {
			if fi, err := os.Stat(wt); err == nil && fi.IsDir() {
				return wt
			}
		}
		if wd := strings.TrimSpace(rec.WorkDir); wd != "" {
			if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
				return wd
			}
		}
	}
	if s != nil && s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		return s.mem.Root()
	}
	return ""
}

// ActiveWorkDirForSession returns the effective working directory for sessionID.
func (s *Shell) ActiveWorkDirForSession(sessionID string) string {
	if s == nil {
		return ""
	}
	return s.ActiveWorkDir(s.sessionByID(sessionID))
}

// EffectiveSessionModelThinking resolves the model and thinking level for
// sessionID: session override -> global settings -> ("deepseek-v4-flash", "low").
func (s *Shell) EffectiveSessionModelThinking(sessionID string) (model, thinking string) {
	return s.wbEffectiveModelThinking(s.sessionByID(sessionID))
}

// ResolveUserEntryIDForTurn finds the exact pi-go user entry ID for a 1-based
// user turn number (preferring the recorded message.entryID, falling back to
// positional turn-index lookup in SessionMessages rather than substring matching).
func (s *Shell) ResolveUserEntryIDForTurn(sessionID string, turnNum int, fallbackMsgID int) string {
	if s == nil {
		return ""
	}
	if sessionID == "" {
		sessionID = s.sess.activeID
		if sessionID == "" {
			sessionID = mainSessionID
		}
	}
	var msgs []*message
	if sessionID == s.sess.activeID || (s.sess.activeID == "" && sessionID == mainSessionID) {
		msgs = s.chat.msgs
	} else if st := s.sess.cache[sessionID]; st != nil {
		msgs = st.msgs
	}
	if fallbackMsgID > 0 {
		for _, m := range msgs {
			if m != nil && m.id == fallbackMsgID && strings.TrimSpace(m.entryID) != "" {
				return strings.TrimSpace(m.entryID)
			}
		}
	}
	if turnNum > 0 {
		seen := 0
		for _, m := range msgs {
			if m != nil && m.role == roleUser {
				seen++
				if seen == turnNum && strings.TrimSpace(m.entryID) != "" {
					return strings.TrimSpace(m.entryID)
				}
			}
		}
	}
	b := s.backendForSession(sessionID)
	sc, ok := b.(agent.SessionController)
	if !ok || sc == nil {
		return ""
	}
	sm := sc.SessionMessages()
	var userEntries []string
	for _, m := range sm {
		if m.Role == "user" && strings.TrimSpace(m.EntryID) != "" {
			userEntries = append(userEntries, strings.TrimSpace(m.EntryID))
		}
	}
	if turnNum > 0 && turnNum <= len(userEntries) {
		return userEntries[turnNum-1]
	}
	return ""
}

// syncUserEntryIDs backfills pi-go entryIDs onto live roleUser bubbles in exact
// chronological turn order so Rewind/Fork never have to fall back to substring matching.
func (s *Shell) syncUserEntryIDs(sessionID string, msgs []*message) {
	if s == nil || len(msgs) == 0 {
		return
	}
	if sessionID == "" {
		sessionID = mainSessionID
	}
	b := s.backendForSession(sessionID)
	sc, ok := b.(agent.SessionController)
	if !ok || sc == nil {
		return
	}
	var uiUsers []*message
	needFill := false
	for _, m := range msgs {
		if m != nil && m.role == roleUser {
			uiUsers = append(uiUsers, m)
			if m.entryID == "" {
				needFill = true
			}
		}
	}
	if !needFill || len(uiUsers) == 0 {
		return
	}
	sm := sc.SessionMessages()
	var smUsers []agent.SessionMessage
	for _, m := range sm {
		if m.Role == "user" && strings.TrimSpace(m.EntryID) != "" {
			smUsers = append(smUsers, m)
		}
	}
	if len(smUsers) == 0 {
		return
	}
	// Align by exact positional index when lengths match; otherwise align from
	// the trailing end so newly appended live turns receive their exact entryIDs.
	if len(uiUsers) == len(smUsers) {
		for i := range uiUsers {
			if uiUsers[i].entryID == "" {
				uiUsers[i].entryID = smUsers[i].EntryID
			}
		}
		return
	}
	uiIdx := len(uiUsers) - 1
	smIdx := len(smUsers) - 1
	for uiIdx >= 0 && smIdx >= 0 {
		if uiUsers[uiIdx].entryID != "" {
			if uiUsers[uiIdx].entryID == smUsers[smIdx].EntryID {
				smIdx--
			}
			uiIdx--
			continue
		}
		uiUsers[uiIdx].entryID = smUsers[smIdx].EntryID
		uiIdx--
		smIdx--
	}
}

func (s *Shell) sideSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.ID != mainSessionID && r.RelationKind != "side_task" {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b SessionRecord) int {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		if b.UpdatedAt.After(a.UpdatedAt) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out
}

// MarkPostCompaction flags that the active session just compacted, so the next
// user turn appends a one-shot L0 INDEX digest without mutating SYSTEM.md.
func (s *Shell) MarkPostCompaction() {
	s.onMain(func() {
		s.sess.postCompaction = true
		s.sess.compacting = false
		s.sess.lastCompactAt = s.data.Now()
		s.flushCompactionQueue()
	})
}

func isCompactionBusyErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "compaction is in progress") ||
		strings.Contains(low, "compaction in progress")
}

// enqueueCompactionPrompt buffers a user message sent while context compaction
// is running, displays a calm localized status notice instead of a raw error,
// and schedules an automatic flush as soon as compaction completes.
func (s *Shell) enqueueCompactionPrompt(sessID, text, origin string) {
	if sessID == "" {
		sessID = s.sess.activeID
		if sessID == "" {
			sessID = mainSessionID
		}
	}
	wasEmpty := len(s.sess.compactionQueue) == 0
	s.sess.compactionQueue = append(s.sess.compactionQueue, queuedPrompt{
		sessID: sessID,
		text:   text,
		origin: origin,
	})
	if wasEmpty {
		s.notice(s.tr("正在整理上下文，完成后自动发送…", "Organizing context — your message will send automatically once ready…"), false)
	}
	s.scheduleCompactionQueueRetry()
	s.invalidate()
}

// scheduleCompactionQueueRetry runs a gentle background backoff (up to 30s) in
// case compaction was initiated internally by pi-go without setting s.sess.compacting.
func (s *Shell) scheduleCompactionQueueRetry() {
	s.sess.compactFlushGen++
	gen := s.sess.compactFlushGen
	go func() {
		for attempt := 0; attempt < 20; attempt++ {
			time.Sleep(1500 * time.Millisecond)
			done := make(chan bool, 1)
			s.onMain(func() {
				if s.sess.compactFlushGen != gen || len(s.sess.compactionQueue) == 0 {
					done <- true
					return
				}
				if s.chat.running {
					done <- false
					return
				}
				// Clear compacting flag and try flushing the head item; if pi-go
				// is still compacting, send() will re-enqueue it seamlessly.
				s.sess.compacting = false
				s.flushCompactionQueue()
				done <- len(s.sess.compactionQueue) == 0
			})
			if <-done {
				return
			}
		}
	}()
}

// flushCompactionQueue pops and dispatches the next buffered prompt once
// compaction finishes and the active session is idle.
func (s *Shell) flushCompactionQueue() {
	if s.sess.compacting || s.chat.running || len(s.sess.compactionQueue) == 0 {
		return
	}
	next := s.sess.compactionQueue[0]
	s.sess.compactionQueue = s.sess.compactionQueue[1:]
	if next.sessID != "" && next.sessID != s.sess.activeID {
		s.switchSession(next.sessID)
	}
	s.send(next.text, next.origin)
}

// maybeCompactMainSession triggers proactive sweet-spot compaction on Main Chat
// (~96K tokens, well before DeepSeek's 1M window) when idle, keeping latency
// low and firing boundary Event distillation via OnSessionCompact.
func (s *Shell) maybeCompactMainSession() {
	if !s.isMainSession() || s.chat.running || s.pendingConfirm() || s.sess.compacting {
		return
	}
	sc, ok := s.backend.(agent.SessionController)
	if !ok {
		return
	}
	if !s.sess.lastCompactAt.IsZero() && s.data.Now().Sub(s.sess.lastCompactAt) < autoCompactCooldown {
		return
	}
	u := s.sessionUsage()
	// Use TRUE live context window tokens (not cumulative multi-turn sum!) so
	// we never prematurely compact on Turn 8 and bust DeepSeek's 50x KV-Cache.
	ctxToks := u.ContextTokens
	if ctxToks < sweetSpotCompactTokens {
		return
	}
	s.sess.compacting = true
	s.sess.lastCompactAt = s.data.Now()
	go func() {
		err := sc.Compact("Summarize key ongoing topics, decisions, active event slugs, and unfinished tasks concisely.")
		s.onMain(func() {
			s.sess.compacting = false
			if err == nil {
				s.sess.postCompaction = true
			}
			s.flushCompactionQueue()
		})
	}()
}

// RestoreMainSession binds or restores the permanent Main Chat's persisted JSONL
// file right after the backend starts so Main Chat stays continuous across launches.
func (s *Shell) RestoreMainSession() {
	sc, ok := s.backend.(agent.SessionController)
	if !ok {
		return
	}
	s.onMain(func() {
		rec := s.mainSession()
		if rec == nil {
			return
		}
		file := rec.SessionFile
		if file != "" {
			if fi, err := os.Stat(file); err != nil || fi.Size() == 0 {
				file = "" // stale path from a zero-message launch
			}
		}
		if file == "" {
			if adopted := s.findLatestUnclaimedSessionFile(); adopted != "" {
				file = adopted
				rec.SessionFile = adopted
				s.saveSessions()
			}
		}
		if file != "" {
			s.sess.restoring = true
			go func() {
				msgs, err := sc.SwitchSession(file)
				s.onMain(func() {
					s.sess.restoring = false
					if err != nil || !s.isMainSession() {
						return
					}
					if len(s.chat.msgs) == 0 && len(msgs) > 0 {
						s.hydrateRestoredMessages(msgs)
						s.sess.scopeSent = true
						s.pro.userTurns = max(s.pro.userTurns, len(msgs)/2)
						s.pro.openChecked = true
						s.pro.guidedThisSession = true
						if m := s.mainSession(); m != nil {
							m.SessionFile = file
							if m.MsgCount < len(msgs) {
								m.MsgCount = len(msgs)
							}
							lastTxt := strings.TrimSpace(strings.ReplaceAll(msgs[len(msgs)-1].Text, "\n", " "))
							if r := []rune(lastTxt); len(r) > 68 {
								lastTxt = string(r[:68]) + "…"
							}
							if lastTxt != "" {
								m.Preview = lastTxt
							}
							s.saveSessions()
						}
					}
				})
			}()
			return
		}
		// Genuinely fresh workspace with zero prior sessions: track the active live file.
		go func() {
			if f := sc.CurrentSessionFile(); f != "" {
				sc.SetSessionName("主工作区")
				s.onMain(func() {
					if m := s.mainSession(); m != nil {
						m.SessionFile = f
						s.saveSessions()
					}
				})
			}
		}()
	})
}

func (s *Shell) findLatestUnclaimedSessionFile() string {
	dir := s.sessionDir
	if dir == "" {
		return ""
	}
	claimed := map[string]bool{}
	for _, r := range s.sess.records {
		if r.ID != mainSessionID && r.SessionFile != "" {
			claimed[filepath.Clean(r.SessionFile)] = true
		}
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var bestPath string
	var bestMod time.Time
	for _, de := range des {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		p := filepath.Join(dir, de.Name())
		if claimed[filepath.Clean(p)] {
			continue
		}
		fi, err := de.Info()
		if err != nil || fi.Size() == 0 {
			continue
		}
		if bestPath == "" || fi.ModTime().After(bestMod) {
			bestPath = p
			bestMod = fi.ModTime()
		}
	}
	return bestPath
}

func (s *Shell) sessionMessagesToMsgs(msgs []agent.SessionMessage) []*message {
	if len(msgs) == 0 {
		return nil
	}
	if len(msgs) > 80 {
		msgs = msgs[len(msgs)-80:]
	}
	var out []*message
	for _, m := range msgs {
		var ts time.Time
		if m.Timestamp > 0 {
			ts = time.UnixMilli(m.Timestamp)
		}
		if m.Role == "user" {
			out = append(out, &message{role: roleUser, text: m.Text, done: true, createdAt: ts, entryID: m.EntryID})
			continue
		}
		if len(m.Steps) > 0 {
			steps := make([]stepItem, 0, len(m.Steps))
			for _, st := range m.Steps {
				var stTime time.Time
				if st.Timestamp > 0 {
					stTime = time.UnixMilli(st.Timestamp)
				}
				dur := time.Duration(st.DurationMs) * time.Millisecond
				if st.Kind == "think" {
					ex := thinkingOneLineSummary(st.Text)
					steps = append(steps, stepItem{
						kind:      "think",
						tool:      "reasoning",
						phase:     "thinking",
						label:     ex,
						doneL:     ex,
						text:      st.Text,
						startedAt: stTime,
						dur:       dur,
						done:      true,
					})
					continue
				}
				phase, lbl := s.classifyToolPhase(st.Tool)
				item := buildRichToolStep(st.Tool, st.ToolID, st.Args, phase, lbl, stTime)
				item.result = st.Result
				item.isErr = st.IsError
				item.dur = dur
				item.done = true
				steps = append(steps, item)
			}
			out = append(out, &message{role: roleStep, done: true, steps: steps, createdAt: ts})
		}
		if strings.TrimSpace(m.Text) != "" {
			out = append(out, &message{
				role:      roleAgent,
				text:      m.Text,
				done:      true,
				createdAt: ts,
				elapsed:   time.Duration(m.ElapsedMs) * time.Millisecond,
				model:     m.Model,
				entryID:   m.EntryID,
			})
		}
	}
	return out
}

func (s *Shell) hydrateRestoredMessages(msgs []agent.SessionMessage) {
	for _, m := range s.sessionMessagesToMsgs(msgs) {
		s.addMsg(m)
	}
}

// chatScopePrefix emits a KV-Cache-safe tail context block on Turn 1, after
// Compaction, or whenever mounted Project directories change — NEVER mutating
// static SYSTEM.md so prompt-cache hit rates remain near 98%.
func (s *Shell) chatScopePrefix() string {
	var sb strings.Builder
	needIndex := false
	rec := s.activeSession()
	sessID := mainSessionID
	if rec != nil && rec.ID != "" {
		sessID = rec.ID
	}
	mounts := normalizedMounts(rec)
	mountSig := strings.Join(mounts, ",")
	wtPath, wtBranch, workDir := "", "", ""
	if rec != nil {
		wtPath = strings.TrimSpace(rec.WorktreePath)
		wtBranch = strings.TrimSpace(rec.WorktreeBranch)
		workDir = strings.TrimSpace(rec.WorkDir)
	}
	wtSig := wtPath + "|" + wtBranch + "|" + workDir

	if !s.sess.scopeSent {
		s.sess.scopeSent = true
		needIndex = true
		if rec == nil || rec.ID == mainSessionID {
			sb.WriteString("[chat_scope: main]\n")
		} else if rec.Kind == "workbench" {
			if len(mounts) > 0 {
				fmt.Fprintf(&sb, "[chat_scope: workbench | projects:%s | title:%s]\n", mountSig, rec.Title)
			} else {
				fmt.Fprintf(&sb, "[chat_scope: workbench | title:%s]\n", rec.Title)
			}
		} else if len(mounts) > 0 {
			fmt.Fprintf(&sb, "[chat_scope: side | event:%s | projects:%s | title:%s]\n", mounts[0], mountSig, rec.Title)
		} else {
			fmt.Fprintf(&sb, "[chat_scope: side | unbound | title:%s]\n", rec.Title)
		}
	}
	if s.sess.postCompaction {
		s.sess.postCompaction = false
		needIndex = true
	}
	mountChanged := mountSig != s.sess.mountedSig
	wtChanged := wtSig != s.sess.worktreeSig
	if needIndex || mountChanged || wtChanged {
		s.sess.mountedSig = mountSig
		s.sess.worktreeSig = wtSig
		if s.mem != nil {
			sb.WriteString("[session_context]\n")
			kind := "main"
			if rec != nil && rec.Kind == "workbench" {
				kind = "workbench"
			} else if rec != nil && rec.Kind == "side" {
				kind = "side"
			}
			sessDir, _ := s.mem.SessionDir(sessID)
			fmt.Fprintf(&sb, "session_id: %s | kind: %s | session_dir: %s\n", sessID, kind, sessDir)
			if wtPath != "" {
				fmt.Fprintf(&sb, "[worktree: path=%s branch=%s]\n", wtPath, wtBranch)
			} else if workDir != "" {
				fmt.Fprintf(&sb, "[work_dir: %s]\n", workDir)
			}
			sb.WriteString("dir_model: 1:N decoupled — session_dir owns this chat's temp drafts/artifacts; projects/<id>/ are separate directories. Unmounting/archiving/revoking a project never interrupts this session.\n")
			if rulesBlock, _ := s.mem.RenderActiveRulesBlock(); rulesBlock != "" {
				sb.WriteString("[active_rules]\n")
				sb.WriteString(rulesBlock)
				sb.WriteString("\n[/active_rules]\n")
			}
			if s.connStore != nil {
				if connSum := s.connStore.ActiveSummaryForPrompt(); connSum != "" {
					sb.WriteString("[connected_connectors]\n")
					sb.WriteString(connSum)
					sb.WriteString("\n[/connected_connectors]\n")
				}
			}
			if st := s.settings.get(); st.EffectiveAgentName() != "" {
				fmt.Fprintf(&sb, "[agent_identity: name=%q id=%q lan_a2a=%v]\n", st.EffectiveAgentName(), st.AgentID, st.EffectiveA2AEnabled())
			}
			if kind == "side" && len(mounts) == 0 {
				sb.WriteString("rule: unbound side chat — keep drafts in session_dir only; do NOT precipitate into any Project unless mounted.\n")
			}
			if pw := s.mem.PersonalWiki(); pw != nil {
				if nav := strings.TrimSpace(pw.ReadNavigationDigest(20)); nav != "" {
					fmt.Fprintf(&sb, "personal_wiki_dir: %s\n%s\n", pw.Root(), nav)
				}
			}
			if len(mounts) > 0 {
				sb.WriteString("mounted_projects:\n")
				for _, pid := range mounts {
					if pd := s.mem.ReadProjectContextDigest(pid); pd != "" {
						sb.WriteString(pd + "\n")
					}
				}
			}
			sb.WriteString("[/session_context]\n")
			if needIndex {
				if digest := s.mem.ActiveIndexDigest(memory.DefaultDigestItems); digest != "" {
					sb.WriteString("[active_events_l0]\n")
					sb.WriteString(digest)
					sb.WriteString("\n[/active_events_l0]\n")
				}
			}
		}
	}
	return sb.String()
}

func (s *Shell) recordSessionActivity(isUser bool, text string) {
	s.recordSessionActivityFor(s.sess.activeID, isUser, text)
}

func (s *Shell) recordSessionActivityFor(sessionID string, isUser bool, text string) {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	var rec *SessionRecord
	for i := range s.sess.records {
		if s.sess.records[i].ID == sessionID {
			rec = &s.sess.records[i]
			break
		}
	}
	if rec == nil {
		return
	}
	clean := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
	if r := []rune(clean); len(r) > 68 {
		clean = string(r[:68]) + "…"
	}
	if clean != "" {
		rec.Preview = clean
	}
	rec.MsgCount++
	rec.UpdatedAt = s.data.Now()
	if isUser && rec.Kind == "side" && (rec.Title == "" || rec.Title == "新旁聊" || rec.Title == "New Side Chat") {
		title := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
		if r := []rune(title); len(r) > 20 {
			title = string(r[:20]) + "…"
		}
		if title != "" {
			rec.Title = title
			if sc, ok := s.backendForSession(sessionID).(agent.SessionController); ok {
				t := title
				go sc.SetSessionName(t)
			}
		}
	}
	if sc, ok := s.backendForSession(sessionID).(agent.SessionController); ok {
		if f := sc.CurrentSessionFile(); f != "" && f != rec.SessionFile {
			rec.SessionFile = f
		}
	}
	// Record 100% verbatim turn into pure-Go SQLite FTS5 state.db for ~20ms session_search.
	if s.sessDB != nil && strings.TrimSpace(text) != "" {
		roleStr := "assistant"
		if isUser {
			roleStr = "user"
		}
		_, _ = s.sessDB.RecordMessage(memory.SessionLogEntry{
			SessionID:     rec.ID,
			SessionKind:   rec.Kind,
			SessionTitle:  rec.Title,
			BoundProjects: normalizedMounts(rec),
			Promoted:      rec.Promoted,
			Role:          roleStr,
			Content:       text,
			CreatedAt:     rec.UpdatedAt,
		})
		if !isUser && rec.ID == mainSessionID {
			s.maybeAutoDreamAsync()
		}
	}
	s.saveSessions()
}

func (s *Shell) stashCurrentSession() {
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	id := s.sess.activeID
	if id == "" {
		id = mainSessionID
	}
	s.sess.cache[id] = &cachedChatState{
		msgs:                slices.Clone(s.chat.msgs),
		chips:               slices.Clone(s.chat.chips),
		sessionLang:         s.chat.sessionLang,
		scopeSent:           s.sess.scopeSent,
		running:             s.chat.running,
		tool:                s.chat.tool,
		mountedSig:          s.sess.mountedSig,
		worktreeSig:         s.sess.worktreeSig,
		pendingImages:       slices.Clone(s.chat.pendingImages),
		queuedCount:         s.chat.queuedCount,
		sideTaskAnnotations: slices.Clone(s.chat.sideTaskAnnotations),
	}
	if rec := s.activeSession(); rec != nil && rec.SessionFile == "" {
		if sc, ok := s.backendForSession(id).(agent.SessionController); ok {
			if f := sc.CurrentSessionFile(); f != "" {
				rec.SessionFile = f
			}
		}
	}
}

func (s *Shell) abortActiveTurnForSwitch() {
	if s.chat.running {
		go s.backend.Abort()
	}
	for _, m := range s.chat.msgs {
		if m.confirm != nil && m.confirm.state == confirmPending {
			s.answerConfirm(m.confirm, false)
		}
	}
	s.chat.running, s.chat.tool = false, ""
	s.lite.bubbles = nil
	s.resetLiteTurnFade()
	s.clearSmartSuggestions(true)
	s.cancelProactivePending()
}

// startSideChat opens a brand-new isolated Side Chat (optionally mounted to a
// Project) without disturbing or aborting any running Main Chat turn.
func (s *Shell) startSideChat(title, eventSlug string) {
	if s.backendFactory == nil {
		s.abortActiveTurnForSwitch()
	}
	s.stashCurrentSession()

	now := s.data.Now()
	title = strings.TrimSpace(title)
	if title == "" {
		if eventSlug != "" {
			title = eventSlug
		} else {
			title = s.tr("新旁聊", "New Side Chat")
		}
	}
	id := fmt.Sprintf("side-%d", now.UnixNano()%1e9)
	slug := memory.SanitizeSlug(eventSlug)
	var mounts []string
	if slug != "" {
		mounts = []string{slug}
	}
	rec := SessionRecord{
		ID:              id,
		Kind:            "side",
		Title:           title,
		Project:         slug,
		MountedProjects: mounts,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if s.mem != nil {
		_, _ = s.mem.SessionDir(id)
	}
	s.sess.records = append(s.sess.records, rec)
	s.sess.activeID = id
	s.sess.scopeSent = false
	s.sess.mountedSig = ""
	s.sess.worktreeSig = ""
	s.chat.msgs = nil
	s.chat.chips = nil
	s.chat.running = false
	s.chat.tool = ""
	s.chat.sessionLang = ""
	s.chat.pendingImages = nil
	s.chat.queuedCount = 0
	s.chat.sideTaskAnnotations = nil
	s.chat.sel = -1
	s.uiChinese = s.preferredLanguage() == LangZH
	s.resetProactive()
	s.addSetupCards()
	s.rankChips()
	s.saveSessions()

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
					for i := range s.sess.records {
						if s.sess.records[i].ID == id {
							s.sess.records[i].SessionFile = f
							s.saveSessions()
							break
						}
					}
				})
			} else {
				s.markSessionBackendBound(id, "")
			}
			if effModel != "" || effThinking != "" {
				_ = targetBackend.SetModel(effModel, effThinking)
			}
		}()
	} else if s.backendFactory == nil && targetBackend != nil {
		go targetBackend.NewSession()
	}
	s.focusInput = true
	s.invalidate()
	if s.panel != nil || s.enforcePermGate {
		s.maybeProactiveOnOpen()
	}
}

// switchSession switches the active chat panel to the permanent Main Chat or
// any existing Side Chat WITHOUT aborting running turns in concurrent mode.
func (s *Shell) switchSession(id string) {
	if id == "" {
		id = mainSessionID
	}
	if id == s.sess.activeID {
		s.focusInput = true
		s.invalidate()
		return
	}
	var target *SessionRecord
	for i := range s.sess.records {
		if s.sess.records[i].ID == id {
			target = &s.sess.records[i]
			break
		}
	}
	if target == nil {
		return
	}
	if s.backendFactory == nil {
		s.abortActiveTurnForSwitch()
	}
	s.stashCurrentSession()

	target.Unread = false
	s.sess.activeID = target.ID
	cached := s.sess.cache[target.ID]
	if cached != nil {
		s.chat.msgs = slices.Clone(cached.msgs)
		s.chat.chips = slices.Clone(cached.chips)
		s.chat.sessionLang = cached.sessionLang
		s.sess.scopeSent = cached.scopeSent
		s.chat.running = cached.running
		s.chat.tool = cached.tool
		s.sess.mountedSig = cached.mountedSig
		s.sess.worktreeSig = cached.worktreeSig
		s.chat.pendingImages = slices.Clone(cached.pendingImages)
		s.chat.queuedCount = cached.queuedCount
		s.chat.sideTaskAnnotations = slices.Clone(cached.sideTaskAnnotations)
	} else {
		s.chat.msgs = nil
		s.chat.chips = nil
		s.chat.sessionLang = ""
		s.sess.scopeSent = target.MsgCount > 0
		s.chat.running = false
		s.chat.tool = ""
		s.sess.mountedSig = ""
		s.sess.worktreeSig = ""
		s.chat.pendingImages = nil
		s.chat.queuedCount = 0
		s.chat.sideTaskAnnotations = nil
	}
	s.chat.sel = -1
	if s.chat.sessionLang != "" {
		s.uiChinese = s.chat.sessionLang == LangZH
	} else {
		s.uiChinese = s.preferredLanguage() == LangZH
	}
	s.saveSessions()

	targetID := target.ID
	file := strings.TrimSpace(target.SessionFile)
	targetTitle := target.Title
	effModel, effThinking := s.EffectiveSessionModelThinking(targetID)
	alreadyHasDedicated := s.hasDedicatedRuntime(targetID)
	targetBackend := s.backendForSession(targetID)

	// CRITICAL (P0-2 / LIVE-P0-4): pi-go's SwitchSession & NewSessionFile call
	// rt.Abort immediately. NEVER invoke either on a running session or an
	// already-bound dedicated backend!
	if s.chat.running {
		s.rankChips()
		s.focusInput = true
		s.invalidate()
		return
	}

	if sc, ok := targetBackend.(agent.SessionController); ok {
		needHydrate := cached == nil
		curFile := strings.TrimSpace(sc.CurrentSessionFile())
		_, wasBound := s.sessionBackendBound(targetID)

		fileExists := false
		if file != "" {
			if fi, err := os.Stat(file); err == nil && !fi.IsDir() {
				fileExists = true
			}
		}

		sameFileLoaded := fileExists && curFile != "" && filepath.Clean(curFile) == filepath.Clean(file)
		dedicatedAlreadyLive := s.backendFactory != nil && alreadyHasDedicated &&
			(targetID == mainSessionID || sameFileLoaded || (!fileExists && (wasBound || curFile != "" || cached != nil)))

		if dedicatedAlreadyLive {
			// Backend already owns this live session: never call SwitchSession/NewSessionFile.
			if sameFileLoaded {
				s.markSessionBackendBound(targetID, file)
			}
			if needHydrate && len(s.chat.msgs) == 0 {
				if msgs := sc.SessionMessages(); len(msgs) > 0 {
					s.hydrateRestoredMessages(msgs)
					s.sess.scopeSent = true
				}
			}
			if effModel != "" || effThinking != "" {
				go func() {
					s.waitSessionReady(targetID)
					mu := s.sessionLock(targetID)
					mu.Lock()
					defer mu.Unlock()
					_ = targetBackend.SetModel(effModel, effThinking)
				}()
			}
		} else if fileExists {
			// Cold load (or single-backend switch) with a persisted JSONL file:
			// serialize with beginSessionInit + sessionLock so an immediate Prompt
			// waits for SwitchSession to finish instead of being aborted mid-flight.
			doneInit := s.beginSessionInit(targetID)
			go func() {
				mu := s.sessionLock(targetID)
				mu.Lock()
				defer mu.Unlock()
				defer doneInit()
				msgs, err := sc.SwitchSession(file)
				if err == nil {
					s.markSessionBackendBound(targetID, file)
					if effModel != "" || effThinking != "" {
						_ = targetBackend.SetModel(effModel, effThinking)
					}
					if needHydrate && len(msgs) > 0 {
						s.onMain(func() {
							if s.sess.activeID == targetID && len(s.chat.msgs) == 0 {
								s.hydrateRestoredMessages(msgs)
								s.sess.scopeSent = true
							}
						})
					}
				}
			}()
		} else if s.backendFactory == nil || (!alreadyHasDedicated && curFile == "" && !wasBound) {
			doneInit := s.beginSessionInit(targetID)
			go func() {
				mu := s.sessionLock(targetID)
				mu.Lock()
				defer mu.Unlock()
				defer doneInit()
				if nf, err := sc.NewSessionFile(targetTitle); err == nil && nf != "" {
					s.markSessionBackendBound(targetID, nf)
					s.onMain(func() {
						for i := range s.sess.records {
							if s.sess.records[i].ID == targetID {
								s.sess.records[i].SessionFile = nf
								s.saveSessions()
								break
							}
						}
					})
				} else {
					s.markSessionBackendBound(targetID, "")
				}
				if effModel != "" || effThinking != "" {
					_ = targetBackend.SetModel(effModel, effThinking)
				}
			}()
		} else {
			if effModel != "" || effThinking != "" {
				go func() {
					s.waitSessionReady(targetID)
					mu := s.sessionLock(targetID)
					mu.Lock()
					defer mu.Unlock()
					_ = targetBackend.SetModel(effModel, effThinking)
				}()
			}
		}
	} else if targetBackend != nil && (effModel != "" || effThinking != "") {
		_ = targetBackend.SetModel(effModel, effThinking)
	}

	s.rankChips()
	s.focusInput = true
	s.invalidate()
}

// deleteSideChat deletes a Side Chat thread and closes its dedicated runtime.
// Unbound side chats NEVER precipitate into any Project; bound side chats with
// >= 4 turns may quietly distill takeaways into their mounted Project.
func (s *Shell) deleteSideChat(id string) {
	if id == "" || id == mainSessionID {
		return
	}
	idx := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == id })
	if idx < 0 {
		return
	}
	rec := s.sess.records[idx]
	mounts := normalizedMounts(&rec)
	transcript := s.collectSessionTranscript(id, rec)
	if !rec.Promoted && len(mounts) > 0 && rec.MsgCount >= 4 && s.mem != nil && s.distiller != nil && transcript != "" {
		boundSlug := mounts[0]
		go func(r SessionRecord, tr, targetSlug string) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			existingOV := ""
			existingNotesTail := ""
			existingOV, _, _ = s.mem.Read("event", targetSlug)
			if rawNotes, _, err := s.mem.Read("event_notes", targetSlug); err == nil {
				if rs := []rune(strings.TrimSpace(rawNotes)); len(rs) > 700 {
					existingNotesTail = string(rs[len(rs)-700:])
				} else {
					existingNotesTail = strings.TrimSpace(rawNotes)
				}
			}
			plan, err := s.distiller.DistillMemory(ctx, memory.DistillInput{
				SourceLabel:       "关闭旁聊自动提炼 · " + r.Title,
				BoundEvent:        targetSlug,
				ExistingOverview:  existingOV,
				ExistingNotesTail: existingNotesTail,
				AllowNewEvent:     false,
				ActiveIndex:       s.mem.ActiveIndexDigest(memory.DefaultDigestItems),
				UserProfile:       s.mem.StaticUserPrompt(),
				Transcript:        tr,
			})
			if err == nil {
				allowMerge := existingOV != "" && memory.SanitizeSlug(plan.EventSlug) == targetSlug
				_, _ = s.mem.ApplyDistillPlanWithMerge(plan, false, allowMerge)
			}
		}(rec, transcript, boundSlug)
	}

	s.closeSessionRuntime(id)
	if wtPath := strings.TrimSpace(rec.WorktreePath); wtPath != "" {
		s.cleanupSessionWorktree(rec)
	}
	wasActive := s.sess.activeID == id
	if wasActive {
		s.switchSession(mainSessionID)
	}
	idx = slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == id })
	if idx >= 0 {
		s.sess.records = slices.Delete(s.sess.records, idx, idx+1)
	}
	delete(s.sess.cache, id)
	if rec.SessionFile != "" {
		_ = os.Remove(rec.SessionFile)
	}
	s.saveSessions()
	s.notifyWorkspaceCard(s.tr("已删除旁聊（沉淀记忆已保留）", "Side chat deleted (saved memory kept)"))
	s.invalidate()
}

func (s *Shell) cleanupSessionWorktree(rec SessionRecord) {
	wtPath := strings.TrimSpace(rec.WorktreePath)
	if wtPath == "" {
		return
	}
	base := ""
	if strings.TrimSpace(s.agentDir) != "" {
		base = filepath.Join(s.agentDir, "worktrees")
	}
	mgr := worktree.NewManager(base, worktree.DefaultMaxWorktrees)
	var repoCandidates []string
	if wd := strings.TrimSpace(rec.WorkDir); wd != "" {
		repoCandidates = append(repoCandidates, wd)
	}
	if s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		for _, pid := range normalizedMounts(&rec) {
			repoCandidates = append(repoCandidates, filepath.Join(s.mem.Root(), "projects", pid))
		}
		repoCandidates = append(repoCandidates, s.mem.Root())
	}
	repoCandidates = append(repoCandidates, wtPath)

	repoDir := ""
	for _, cand := range repoCandidates {
		if cand == "" {
			continue
		}
		if out, err := exec.Command("git", "-C", cand, "rev-parse", "--show-toplevel").Output(); err == nil {
			if top := strings.TrimSpace(string(out)); top != "" {
				repoDir = top
				break
			}
		}
	}
	if repoDir == "" {
		repoDir = wtPath
	}
	_, _ = mgr.RemoveWithBackup(repoDir, wtPath)
	if br := strings.TrimSpace(rec.WorktreeBranch); strings.HasPrefix(br, "agentlite/") {
		_ = exec.Command("git", "-C", repoDir, "branch", "-D", br).Run()
	}
}

func (s *Shell) notifyWorkspaceCard(msg string) {
	if f := s.frags.byID("builtin:workspace"); f != nil {
		f.cardToast(msg, nil)
		return
	}
	s.toast(msg)
}

func (s *Shell) collectSessionTranscript(id string, rec SessionRecord) string {
	var msgs []*message
	if id == s.sess.activeID {
		msgs = s.chat.msgs
	} else if c := s.sess.cache[id]; c != nil {
		msgs = c.msgs
	}
	var lines []string
	for _, m := range msgs {
		if m.role != roleUser && m.role != roleAgent {
			continue
		}
		t := strings.TrimSpace(strings.ReplaceAll(m.text, "\n", " "))
		if t == "" {
			continue
		}
		if r := []rune(t); len(r) > 220 {
			t = string(r[:220]) + "…"
		}
		prefix := "助理"
		if m.role == roleUser {
			prefix = "我"
		}
		lines = append(lines, fmt.Sprintf("- %s：%s", prefix, t))
	}
	if len(lines) > 16 {
		lines = lines[len(lines)-16:]
	}
	if len(lines) == 0 && rec.Preview != "" {
		lines = append(lines, "- "+rec.Preview)
	}
	return strings.Join(lines, "\n")
}

// promoteSideChatToMemory runs boundary distillation on a Side Chat (using the
// fast Flash distiller when configured, or clean deterministic fallback offline)
// and persists the result into the linked Event's L1/L2 files or daily log.
func (s *Shell) promoteSideChatToMemory(id string) {
	if s.mem == nil {
		return
	}
	var rec *SessionRecord
	for i := range s.sess.records {
		if s.sess.records[i].ID == id {
			rec = &s.sess.records[i]
			break
		}
	}
	if rec == nil {
		return
	}
	transcript := s.collectSessionTranscript(id, *rec)
	if transcript == "" {
		s.toast(s.tr("这条旁聊还没有可沉淀的内容", "Nothing to save from this side chat yet"))
		return
	}
	rec.Promoted = true
	if s.sessDB != nil {
		_ = s.sessDB.MarkSessionPromoted(rec.ID, normalizedMounts(rec))
	}
	s.saveSessions()

	if s.distiller != nil {
		rCopy := *rec
		s.notifyWorkspaceCard(s.tr("正在后台沉淀要点…", "Distilling side chat…"))
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			existingOV := ""
			existingNotesTail := ""
			if rCopy.Project != "" {
				existingOV, _, _ = s.mem.Read("event", rCopy.Project)
				if rawNotes, _, err := s.mem.Read("event_notes", rCopy.Project); err == nil {
					if rs := []rune(strings.TrimSpace(rawNotes)); len(rs) > 700 {
						existingNotesTail = string(rs[len(rs)-700:])
					} else {
						existingNotesTail = strings.TrimSpace(rawNotes)
					}
				}
			}
			plan, err := s.distiller.DistillMemory(ctx, memory.DistillInput{
				SourceLabel:       "旁聊沉淀 · " + rCopy.Title,
				BoundEvent:        rCopy.Project,
				ExistingOverview:  existingOV,
				ExistingNotesTail: existingNotesTail,
				AllowNewEvent:     true,
				ActiveIndex:       s.mem.ActiveIndexDigest(memory.DefaultDigestItems),
				UserProfile:       s.mem.StaticUserPrompt(),
				Transcript:        transcript,
			})
			if err == nil {
				allowMerge := existingOV != "" && memory.SanitizeSlug(plan.EventSlug) == rCopy.Project
				if summary, aerr := s.mem.ApplyDistillPlanWithMerge(plan, true, allowMerge); aerr == nil {
					toastMsg := s.localizeDistillToast(summary, rCopy.Title)
					s.onMain(func() {
						s.notifyWorkspaceCard(toastMsg)
					})
					return
				}
			}
			// Graceful deterministic fallback if distiller failed/timed out.
			s.onMain(func() {
				s.promoteSideChatDeterministic(rCopy, transcript)
			})
		}()
		return
	}

	s.promoteSideChatDeterministic(*rec, transcript)
}

func (s *Shell) promoteSideChatDeterministic(rec SessionRecord, transcript string) {
	note := fmt.Sprintf("**旁聊沉淀：%s**\n%s", rec.Title, transcript)
	scope, name := "daily", "today"
	if rec.Project != "" {
		scope, name = "event", rec.Project
	}
	if _, err := s.mem.Append(scope, name, note); err != nil {
		s.notifyWorkspaceCard(s.tr("沉淀失败：", "Save failed: ") + err.Error())
		return
	}
	if rec.Project != "" {
		s.notifyWorkspaceCard(s.tr("已沉淀到事项笔记", "Saved to event notes"))
	} else {
		s.notifyWorkspaceCard(s.tr("已沉淀到今日杂事日志", "Saved to today's daily log"))
	}
	s.invalidate()
}

func (s *Shell) localizeDistillToast(summary, fallbackTitle string) string {
	if !s.isZH() {
		return "Saved to memory · " + summary
	}
	resolveTitle := func(slug string) string {
		slug = strings.TrimSpace(slug)
		if s.mem != nil && slug != "" {
			for _, ev := range s.mem.List().Events {
				if ev.Name == slug && ev.Title != "" {
					return ev.Title
				}
			}
		}
		if strings.TrimSpace(fallbackTitle) != "" {
			return strings.TrimSpace(fallbackTitle)
		}
		return slug
	}
	switch {
	case strings.HasPrefix(summary, "updated event "):
		t := resolveTitle(strings.TrimPrefix(summary, "updated event "))
		return "已沉淀到「" + t + "」✓"
	case strings.HasPrefix(summary, "created event "):
		t := resolveTitle(strings.TrimPrefix(summary, "created event "))
		return "已新建并沉淀到「" + t + "」✓"
	case strings.Contains(summary, "daily"):
		return "已沉淀到今日杂事日志 ✓"
	case strings.Contains(summary, "USER.md"):
		return "已更新个人画像 ✓"
	case strings.HasPrefix(summary, "discarded"):
		return "无新增持久要点，已跳过"
	default:
		return "已沉淀到记忆库 ✓"
	}
}

func (s *Shell) toggleWorkspaceCard() {
	if f := s.frags.byID("builtin:workspace"); f != nil {
		s.closeFragment(f, "user")
		return
	}
	s.openFragment("builtin:workspace", nil, "user")
}

func relativeTimeShort(t, now time.Time, zh bool) string {
	if t.IsZero() {
		return ""
	}
	d := now.Sub(t)
	if d < time.Minute {
		if zh {
			return "刚刚"
		}
		return "now"
	}
	if d < time.Hour {
		m := int(d.Minutes())
		if zh {
			return fmt.Sprintf("%d分钟前", m)
		}
		return fmt.Sprintf("%dm", m)
	}
	if d < 24*time.Hour {
		h := int(d.Hours())
		if zh {
			return fmt.Sprintf("%d小时前", h)
		}
		return fmt.Sprintf("%dh", h)
	}
	return t.Format("01/02")
}
