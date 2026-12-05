package shell

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
)

const mainSessionID = "main"

// SessionRecord tracks one conversation thread inside Agent Lite's single
// personal workspace: one permanent Main Chat ("main") plus zero or more
// isolated, disposable Side Chats ("side-*").
type SessionRecord struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"` // "main" | "side"
	Title       string    `json:"title"`
	Project     string    `json:"project,omitempty"`
	SessionFile string    `json:"session_file,omitempty"`
	Preview     string    `json:"preview,omitempty"`
	MsgCount    int       `json:"msg_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type sessionsDisk struct {
	ActiveID string          `json:"active_id"`
	Sessions []SessionRecord `json:"sessions"`
}

type cachedChatState struct {
	msgs        []*message
	chips       []capability.Chip
	sessionLang string
	scopeSent   bool
}

type sessionsState struct {
	activeID  string
	records   []SessionRecord
	cache     map[string]*cachedChatState
	scopeSent bool // whether [chat_scope: ...] has been sent in the active session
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
	// Guarantee permanent Main Chat always exists as record 0.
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
	// Always boot into the unified Main Workspace chat (Personal Agent lifeline).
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

func (s *Shell) sideSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.ID != mainSessionID {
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
		if rec.SessionFile != "" {
			if _, err := os.Stat(rec.SessionFile); err == nil {
				file := rec.SessionFile
				go func() {
					msgs, err := sc.SwitchSession(file)
					if err != nil {
						return
					}
					s.onMain(func() {
						if !s.isMainSession() || len(s.chat.msgs) > 0 {
							return
						}
						s.hydrateRestoredMessages(msgs)
						if len(msgs) > 0 {
							s.sess.scopeSent = true
							s.pro.userTurns = max(s.pro.userTurns, len(msgs)/2)
						}
					})
				}()
				return
			}
		}
		// Fresh main session: capture the live session file allocated by pi-go.
		go func() {
			if f := sc.CurrentSessionFile(); f != "" {
				sc.SetSessionName("主工作区")
				s.onMain(func() {
					if m := s.mainSession(); m != nil && m.SessionFile == "" {
						m.SessionFile = f
						s.saveSessions()
					}
				})
			}
		}()
	})
}

func (s *Shell) hydrateRestoredMessages(msgs []agent.SessionMessage) {
	if len(msgs) == 0 {
		return
	}
	// Keep the most recent 80 dialogue turns cleanly hydrated.
	if len(msgs) > 80 {
		msgs = msgs[len(msgs)-80:]
	}
	for _, m := range msgs {
		r := roleAgent
		if m.Role == "user" {
			r = roleUser
		}
		s.addMsg(&message{role: r, text: m.Text, done: true})
	}
}

// chatScopePrefix emits a one-time scope tag on the first turn of a session so
// the model enforces Main vs Side Chat memory write asymmetry.
func (s *Shell) chatScopePrefix() string {
	if s.sess.scopeSent {
		return ""
	}
	s.sess.scopeSent = true
	rec := s.activeSession()
	if rec == nil || rec.ID == mainSessionID {
		return "[chat_scope: main]\n"
	}
	if rec.Project != "" {
		return fmt.Sprintf("[chat_scope: side | project:%s | title:%s]\n", rec.Project, rec.Title)
	}
	return fmt.Sprintf("[chat_scope: side | title:%s]\n", rec.Title)
}

func (s *Shell) recordSessionActivity(isUser bool, text string) {
	rec := s.activeSession()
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
	// Auto-title a fresh Side Chat from its first user message.
	if isUser && rec.Kind == "side" && (rec.Title == "" || rec.Title == "新旁聊" || rec.Title == "New Side Chat") {
		title := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
		if r := []rune(title); len(r) > 20 {
			title = string(r[:20]) + "…"
		}
		if title != "" {
			rec.Title = title
			if sc, ok := s.backend.(agent.SessionController); ok {
				t := title
				go sc.SetSessionName(t)
			}
		}
	}
	if rec.SessionFile == "" {
		if sc, ok := s.backend.(agent.SessionController); ok {
			if f := sc.CurrentSessionFile(); f != "" {
				rec.SessionFile = f
			}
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
		msgs:        slices.Clone(s.chat.msgs),
		chips:       slices.Clone(s.chat.chips),
		sessionLang: s.chat.sessionLang,
		scopeSent:   s.sess.scopeSent,
	}
	if rec := s.activeSession(); rec != nil && rec.SessionFile == "" {
		if sc, ok := s.backend.(agent.SessionController); ok {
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

// startSideChat opens a brand-new isolated Side Chat (optionally bound to a
// project slug) without disturbing the permanent Main Chat.
func (s *Shell) startSideChat(title, project string) {
	s.abortActiveTurnForSwitch()
	s.stashCurrentSession()

	now := s.data.Now()
	title = strings.TrimSpace(title)
	if title == "" {
		if project != "" {
			title = project
		} else {
			title = s.tr("新旁聊", "New Side Chat")
		}
	}
	id := fmt.Sprintf("side-%d", now.UnixNano()%1e9)
	rec := SessionRecord{
		ID:        id,
		Kind:      "side",
		Title:     title,
		Project:   memory.SanitizeSlug(project),
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.sess.records = append(s.sess.records, rec)
	s.sess.activeID = id
	s.sess.scopeSent = false
	s.chat.msgs = nil
	s.chat.chips = nil
	s.chat.sessionLang = ""
	s.uiChinese = s.preferredLanguage() == LangZH
	s.resetProactive()
	s.addSetupCards()
	s.rankChips()
	s.saveSessions()

	if sc, ok := s.backend.(agent.SessionController); ok {
		go func() {
			if f, err := sc.NewSessionFile(title); err == nil && f != "" {
				s.onMain(func() {
					for i := range s.sess.records {
						if s.sess.records[i].ID == id {
							s.sess.records[i].SessionFile = f
							s.saveSessions()
							break
						}
					}
				})
			}
		}()
	} else {
		go s.backend.NewSession()
	}
	s.focusInput = true
	s.invalidate()
}

// switchSession switches the active chat panel to the permanent Main Chat or
// any existing Side Chat, restoring its live history & backend session context.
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
	s.abortActiveTurnForSwitch()
	s.stashCurrentSession()

	s.sess.activeID = target.ID
	cached := s.sess.cache[target.ID]
	if cached != nil {
		s.chat.msgs = slices.Clone(cached.msgs)
		s.chat.chips = slices.Clone(cached.chips)
		s.chat.sessionLang = cached.sessionLang
		s.sess.scopeSent = cached.scopeSent
	} else {
		s.chat.msgs = nil
		s.chat.chips = nil
		s.chat.sessionLang = ""
		s.sess.scopeSent = target.MsgCount > 0
	}
	if s.chat.sessionLang != "" {
		s.uiChinese = s.chat.sessionLang == LangZH
	} else {
		s.uiChinese = s.preferredLanguage() == LangZH
	}
	s.saveSessions()

	if sc, ok := s.backend.(agent.SessionController); ok {
		file := target.SessionFile
		targetID := target.ID
		needHydrate := cached == nil
		go func() {
			if file != "" {
				if _, err := os.Stat(file); err == nil {
					msgs, err := sc.SwitchSession(file)
					if err == nil && needHydrate && len(msgs) > 0 {
						s.onMain(func() {
							if s.sess.activeID == targetID && len(s.chat.msgs) == 0 {
								s.hydrateRestoredMessages(msgs)
								s.sess.scopeSent = true
							}
						})
					}
					return
				}
			}
			// Session file not yet created on disk: allocate a clean one.
			if nf, err := sc.NewSessionFile(target.Title); err == nil && nf != "" {
				s.onMain(func() {
					for i := range s.sess.records {
						if s.sess.records[i].ID == targetID {
							s.sess.records[i].SessionFile = nf
							s.saveSessions()
							break
						}
					}
				})
			}
		}()
	}

	s.rankChips()
	s.focusInput = true
	s.invalidate()
}

// deleteSideChat deletes a Side Chat thread without touching any workspace memory.
func (s *Shell) deleteSideChat(id string) {
	if id == "" || id == mainSessionID {
		return
	}
	idx := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == id })
	if idx < 0 {
		return
	}
	rec := s.sess.records[idx]
	wasActive := s.sess.activeID == id
	if wasActive {
		s.switchSession(mainSessionID)
	}
	// Re-find index after potential switch.
	idx = slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == id })
	if idx >= 0 {
		s.sess.records = slices.Delete(s.sess.records, idx, idx+1)
	}
	delete(s.sess.cache, id)
	if rec.SessionFile != "" {
		_ = os.Remove(rec.SessionFile)
	}
	s.saveSessions()
	s.toast(s.tr("已删除旁聊（已沉淀的长期记忆保留）", "Side chat deleted (saved memory kept)"))
	s.invalidate()
}

// promoteSideChatToMemory distills a Side Chat's key exchanges into the linked
// project memory (or today's daily log) so insights survive deletion.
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
		if r := []rune(t); len(r) > 140 {
			t = string(r[:140]) + "…"
		}
		prefix := "助理"
		if m.role == roleUser {
			prefix = "我"
		}
		lines = append(lines, fmt.Sprintf("- %s：%s", prefix, t))
	}
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	if len(lines) == 0 {
		if rec.Preview != "" {
			lines = append(lines, "- "+rec.Preview)
		} else {
			s.toast(s.tr("这条旁聊还没有可沉淀的内容", "Nothing to save from this side chat yet"))
			return
		}
	}
	note := fmt.Sprintf("**旁聊沉淀：%s**\n%s", rec.Title, strings.Join(lines, "\n"))
	scope, name := "daily", "today"
	if rec.Project != "" {
		scope, name = "project", rec.Project
	}
	if _, err := s.mem.Append(scope, name, note); err != nil {
		s.toast(s.tr("沉淀失败：", "Save failed: ") + err.Error())
		return
	}
	if rec.Project != "" {
		s.toast(s.tr("已沉淀到项目记忆：", "Saved to project memory: ") + rec.Project)
	} else {
		s.toast(s.tr("已沉淀到今日记忆日志", "Saved to today's memory log"))
	}
	s.invalidate()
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
