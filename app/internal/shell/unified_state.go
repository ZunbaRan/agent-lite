package shell

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/applog"
	"agentlite/internal/theme"
)

// Canonical UI surface modes (backward-compatible with ModeLite / ModePanel / ModeConsole).
const (
	ModeChat  = "chat"  // alias of ModePanel ("panel")
	ModeBoard = "board" // alias of ModeConsole ("console")
)

// SessionDraft holds the single source of truth for a session's in-progress
// composer state across L1 Lite, L2 Chat (Panel), and L3 Board (Console).
type SessionDraft struct {
	SessionID           string                  `json:"session_id"`
	Text                string                  `json:"text"`
	AttachedText        string                  `json:"attached_text,omitempty"`
	PendingImages       []agent.ImageAttachment `json:"-"`
	PendingImageCount   int                     `json:"pending_image_count,omitempty"`
	PendingFiles        []string                `json:"pending_files,omitempty"`
	PendingFileCount    int                     `json:"pending_file_count,omitempty"`
	ReplyQuoteText      string                  `json:"reply_quote_text,omitempty"`
	ReplyQuoteFrom      string                  `json:"reply_quote_from,omitempty"`
	ReplyQuoteMsgID     int                     `json:"reply_quote_msg_id,omitempty"`
	SideTaskAnnotations []sideTaskAnnotation    `json:"-"`
	UpdatedAt           time.Time               `json:"updated_at,omitempty"`
	rev                 uint64
}

type unifiedState struct {
	activeMode      string
	liteOpen        bool
	lastDraftSessID string
	drafts          map[string]*SessionDraft
	sigRevs         map[*ui.Signal[string]]uint64
	lastSafeNotice  string
}

var (
	unifiedMu     sync.Mutex
	unifiedStates = map[*Shell]*unifiedState{}
)

func unifiedExt(s *Shell) *unifiedState {
	unifiedMu.Lock()
	st, ok := unifiedStates[s]
	unifiedMu.Unlock()
	if ok {
		return st
	}
	unifiedMu.Lock()
	defer unifiedMu.Unlock()
	if st, ok = unifiedStates[s]; ok {
		return st
	}
	st = &unifiedState{
		activeMode: "hidden",
		drafts:     map[string]*SessionDraft{},
		sigRevs:    map[*ui.Signal[string]]uint64{},
	}
	unifiedStates[s] = st
	return st
}

// ==================== UNIFIED MODE BUS ====================

// NormalizeUIMode maps any canonical or legacy mode token to "lite", "chat",
// or "board". Unknown strings return ("", false).
func NormalizeUIMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ModeLite:
		return ModeLite, true
	case ModeChat, ModePanel:
		return ModeChat, true
	case ModeBoard, ModeConsole:
		return ModeBoard, true
	default:
		return "", false
	}
}

// liteShowing reports whether Lite is active (real window visible live, or
// tracked open in headless mode).
func (s *Shell) liteShowing() bool {
	if s.lite.win != nil {
		return s.lite.win.IsVisible() && !s.lite.closing
	}
	return unifiedExt(s).liteOpen
}

// ActiveMode returns the currently visible top-level surface mode:
// "board" | "chat" | "lite" | "hidden".
func (s *Shell) ActiveMode() string {
	if s == nil {
		return "hidden"
	}
	if s.IsConsoleVisible() {
		return ModeBoard
	}
	if s.panelShowing() {
		return ModeChat
	}
	if s.liteShowing() {
		return ModeLite
	}
	return "hidden"
}

// SwitchMode transitions cleanly between L1 Lite, L2 Chat, and L3 Board while
// preserving the active session's draft text, attachments, reply quote, and
// any running agent stream.
func (s *Shell) SwitchMode(mode, source string) error {
	rawNorm := strings.ToLower(strings.TrimSpace(mode))
	applog.Info("ui", "mode_switch", "to", rawNorm, "source", source, "session", s.activeSessID())
	if rawNorm == "hide" || rawNorm == "hidden" {
		s.flushActiveDraft()
		u := unifiedExt(s)
		u.liteOpen = false
		u.activeMode = "hidden"
		if s.IsConsoleVisible() {
			s.HideConsole()
		}
		if s.panelShowing() {
			s.hidePanel()
		}
		if s.liteVisible() {
			s.hideLite()
		}
		s.invalidate()
		return nil
	}
	canon, ok := NormalizeUIMode(mode)
	if !ok {
		return fmt.Errorf("unknown UI mode %q (want lite, chat, board, or hide)", mode)
	}
	if source == "" {
		source = "mode"
	}
	// Capture any live composer edits before changing surfaces.
	s.flushActiveDraft()
	u := unifiedExt(s)

	switch canon {
	case ModeLite:
		if s.needsSetup() && s.panel != nil {
			// Setup wizard lives in Panel on live desktop.
			u.liteOpen = false
			u.activeMode = ModeChat
			s.showPanel(source)
			s.applySessionDraftToLive(s.DraftSessionID())
			return nil
		}
		switched, _ := s.EnsureLiteSafeSession()
		fromBoard := s.IsConsoleVisible()
		if fromBoard {
			s.console.lastModeSwitchAt = time.Now()
			if s.settings != nil {
				s.settings.update(func(x *Settings) { x.Ball = true })
			}
			if s.ball != nil {
				s.showBall()
			}
		}
		if s.panelShowing() {
			s.hidePanel()
		}
		u.liteOpen = true
		u.activeMode = ModeLite
		s.showLitePreserveDraft(source, true)
		if fromBoard {
			if s.lite.win != nil {
				s.lite.win.Focus()
			}
			s.HideConsole()
		}
		if switched {
			msg := s.tr("轻浮窗已自动切回主聊天（工作台会话保留在看板中）", "Lite switched to Main Chat (Workbench stays in Board)")
			u.lastSafeNotice = msg
			s.showHint(msg)
		}
		s.applySessionDraftToLive(s.DraftSessionID())
		s.invalidate()
		return nil

	case ModeChat:
		switched, _ := s.EnsureChatSafeSession()
		u.liteOpen = false
		if s.IsConsoleVisible() {
			s.HideConsole()
		}
		if s.lite.win != nil {
			s.lite.hidden = true
			s.lite.closing = false
			s.lite.barHidden = false
			s.lite.barClosing = false
			s.lite.win.Hide()
		}
		u.activeMode = ModeChat
		s.showPanel(source)
		if switched {
			msg := s.tr("悬浮 Chat 仅支持 Bot 对话，已切回主聊天（工作台保留在看板中）", "Floating Chat supports Bot threads only — switched to Main Chat (Workbench stays in Board)")
			if rec := s.activeSession(); rec != nil && !s.isMainSession() && strings.TrimSpace(rec.Title) != "" {
				msg = fmt.Sprintf(s.tr("悬浮 Chat 仅支持 Bot 对话，已切回「%s」（工作台保留在看板中）", "Floating Chat supports Bot threads only — switched to %q (Workbench stays in Board)"), rec.Title)
			}
			u.lastSafeNotice = msg
			s.toast(msg)
		}
		s.applySessionDraftToLive(s.DraftSessionID())
		s.invalidate()
		return nil

	case ModeBoard:
		u.liteOpen = false
		if s.liteVisible() {
			s.hideLite()
		}
		if s.panelShowing() {
			s.hidePanel()
		}
		u.activeMode = ModeBoard
		s.ShowConsole(source)
		s.applySessionDraftToLive(s.DraftSessionID())
		s.invalidate()
		return nil
	}
	return nil
}

// ZoomUpMode steps up one surface level (bound to ⌘E):
// Lite → Chat → Board (and Board → Chat as a quick zoom toggle).
func (s *Shell) ZoomUpMode(source string) string {
	if source == "" {
		source = "zoom-up"
	}
	switch s.ActiveMode() {
	case ModeLite:
		_ = s.SwitchMode(ModeChat, source)
		return ModeChat
	case ModeChat:
		_ = s.SwitchMode(ModeBoard, source)
		return ModeBoard
	case ModeBoard:
		_ = s.SwitchMode(ModeChat, "zoom-toggle")
		return ModeChat
	default:
		_ = s.SwitchMode(ModeChat, source)
		return ModeChat
	}
}

// ZoomDownMode steps down one surface level:
// Board → Chat → Lite → hidden.
func (s *Shell) ZoomDownMode(source string) string {
	if source == "" {
		source = "zoom-down"
	}
	switch s.ActiveMode() {
	case ModeBoard:
		_ = s.SwitchMode(ModeChat, source)
		return ModeChat
	case ModeChat:
		_ = s.SwitchMode(ModeLite, source)
		return ModeLite
	case ModeLite:
		u := unifiedExt(s)
		u.liteOpen = false
		u.activeMode = "hidden"
		s.hideLite()
		s.invalidate()
		return "hidden"
	default:
		return "hidden"
	}
}

// EnsureLiteSafeSession guards L1 Lite from silently firing a casual message
// into a coding Workbench, specialist Bot, or Multi-Bot Group session. When the
// active session is Board-exclusive, it stashes the draft and anchors safely
// back to the amphibious Main Chat ("main").
func (s *Shell) EnsureLiteSafeSession() (switched bool, prevSessionID string) {
	rec := s.activeSession()
	if rec == nil || rec.ID == mainSessionID || (rec.Kind != "workbench" && rec.Kind != "bot" && rec.Kind != "bot_group") {
		return false, ""
	}
	prevSessionID = rec.ID
	s.flushActiveDraft()
	s.switchSession(mainSessionID)
	s.applySessionDraftToLive(mainSessionID)
	return true, prevSessionID
}

// ActiveSessionBadgeLabel returns a concise badge label when the active session
// is NOT Main Chat (e.g. a Side Chat), or "" when already in Main Chat.
func (s *Shell) ActiveSessionBadgeLabel() string {
	if s.isMainSession() {
		return ""
	}
	rec := s.activeSession()
	if rec == nil {
		return ""
	}
	title := strings.TrimSpace(rec.Title)
	if title == "" {
		title = s.tr("旁聊", "Side Chat")
	}
	prefix := s.tr("旁聊 · ", "Side · ")
	switch rec.Kind {
	case "workbench":
		prefix = s.tr("工作台 · ", "Workbench · ")
	case "bot":
		prefix = "Bot · "
	case "bot_group":
		prefix = s.tr("群聊 · ", "Group · ")
	}
	return prefix + oneLine(title, 22)
}

// ==================== PER-SESSION UNIFIED DRAFT BUS ====================

func normalizeDraftSessionID(sessID string) string {
	id := strings.TrimSpace(sessID)
	if id == "" {
		return mainSessionID
	}
	return id
}

// DraftSessionID returns the normalized active session ID.
func (s *Shell) DraftSessionID() string {
	return normalizeDraftSessionID(s.sess.activeID)
}

func (s *Shell) ensureDraftEntry(sessID string) *SessionDraft {
	u := unifiedExt(s)
	id := normalizeDraftSessionID(sessID)
	d, ok := u.drafts[id]
	if !ok || d == nil {
		d = &SessionDraft{SessionID: id}
		u.drafts[id] = d
	}
	return d
}

// flushActiveDraft snapshots live composer fields/signals into the unified bus
// for the currently loaded draft session.
func (s *Shell) flushActiveDraft() {
	u := unifiedExt(s)
	sessID := u.lastDraftSessID
	if sessID == "" {
		sessID = s.DraftSessionID()
		u.lastDraftSessID = sessID
	}
	d := s.ensureDraftEntry(sessID)
	if sessID == s.DraftSessionID() {
		// Prefer non-stale live signal / struct text if it diverged from stored text.
		liveText := d.Text
		if s.console.inputDraft != liveText && s.console.inputDraft != "" {
			liveText = s.console.inputDraft
		}
		if s.chat.input != liveText && s.chat.input != "" {
			liveText = s.chat.input
		}
		if sig, ok := s.strSigs["chat:input"]; ok && sig != nil {
			if v := sig.Peek(); v != d.Text && v != "" {
				liveText = v
			}
		}
		if sig, ok := s.strSigs["console:input"]; ok && sig != nil {
			if v := sig.Peek(); v != d.Text && v != "" {
				liveText = v
			}
		}
		d.Text = liveText
		d.AttachedText = s.chat.attached
		d.PendingImages = slices.Clone(s.chat.pendingImages)
		d.PendingImageCount = len(d.PendingImages)
		d.PendingFiles = slices.Clone(s.chat.pendingFiles)
		d.PendingFileCount = len(d.PendingFiles)
		d.ReplyQuoteText = s.console.replyQuoteText
		d.ReplyQuoteFrom = s.console.replyQuoteFrom
		d.ReplyQuoteMsgID = s.console.replyQuoteMsgID
		d.SideTaskAnnotations = slices.Clone(s.chat.sideTaskAnnotations)
		s.ensureConsoleState()
		s.console.drafts[sessID] = d.Text
	}
}

// applySessionDraftToLive pushes sessID's unified draft into both chat:input
// and console:input signals plus live attachment/quote fields.
func (s *Shell) applySessionDraftToLive(sessID string) {
	u := unifiedExt(s)
	id := normalizeDraftSessionID(sessID)
	d := s.ensureDraftEntry(id)
	u.lastDraftSessID = id
	s.ensureConsoleState()
	s.console.draftSessID = id
	s.console.drafts[id] = d.Text
	s.setStr("chat:input", &s.chat.input, d.Text)
	s.setStr("console:input", &s.console.inputDraft, d.Text)
	if sig, ok := s.strSigs["chat:input"]; ok && sig != nil {
		u.sigRevs[sig] = d.rev
	}
	if sig, ok := s.strSigs["console:input"]; ok && sig != nil {
		u.sigRevs[sig] = d.rev
	}
	s.chat.attached = d.AttachedText
	s.console.replyQuoteText = d.ReplyQuoteText
	s.console.replyQuoteFrom = d.ReplyQuoteFrom
	s.console.replyQuoteMsgID = d.ReplyQuoteMsgID
	if len(s.chat.pendingImages) == 0 && len(d.PendingImages) > 0 {
		s.chat.pendingImages = slices.Clone(d.PendingImages)
	}
	if len(s.chat.pendingFiles) == 0 && len(d.PendingFiles) > 0 {
		s.chat.pendingFiles = slices.Clone(d.PendingFiles)
	}
	if len(s.chat.sideTaskAnnotations) == 0 && len(d.SideTaskAnnotations) > 0 {
		s.chat.sideTaskAnnotations = slices.Clone(d.SideTaskAnnotations)
	}
}

// DraftForSession returns a value snapshot of sessID's unified draft state.
func (s *Shell) DraftForSession(sessID string) SessionDraft {
	id := normalizeDraftSessionID(sessID)
	d := s.ensureDraftEntry(id)
	out := SessionDraft{
		SessionID:           id,
		Text:                d.Text,
		AttachedText:        d.AttachedText,
		PendingImages:       slices.Clone(d.PendingImages),
		PendingImageCount:   len(d.PendingImages),
		PendingFiles:        slices.Clone(d.PendingFiles),
		PendingFileCount:    len(d.PendingFiles),
		ReplyQuoteText:      d.ReplyQuoteText,
		ReplyQuoteFrom:      d.ReplyQuoteFrom,
		ReplyQuoteMsgID:     d.ReplyQuoteMsgID,
		SideTaskAnnotations: slices.Clone(d.SideTaskAnnotations),
		UpdatedAt:           d.UpdatedAt,
	}
	if id == s.DraftSessionID() {
		if out.AttachedText == "" && s.chat.attached != "" {
			out.AttachedText = s.chat.attached
		}
		if len(s.chat.pendingImages) > 0 {
			out.PendingImages = slices.Clone(s.chat.pendingImages)
			out.PendingImageCount = len(out.PendingImages)
		}
		if len(s.chat.pendingFiles) > 0 {
			out.PendingFiles = slices.Clone(s.chat.pendingFiles)
			out.PendingFileCount = len(out.PendingFiles)
		}
		if out.ReplyQuoteText == "" && s.console.replyQuoteText != "" {
			out.ReplyQuoteText = s.console.replyQuoteText
			out.ReplyQuoteFrom = s.console.replyQuoteFrom
			out.ReplyQuoteMsgID = s.console.replyQuoteMsgID
		}
		if len(s.chat.sideTaskAnnotations) > 0 {
			out.SideTaskAnnotations = slices.Clone(s.chat.sideTaskAnnotations)
		}
	}
	return out
}

// DraftText returns the current draft text for sessID (defaults to active session).
func (s *Shell) DraftText(sessID string) string {
	id := sessID
	if strings.TrimSpace(id) == "" {
		id = s.DraftSessionID()
	} else {
		id = normalizeDraftSessionID(id)
	}
	d := s.ensureDraftEntry(id)
	if id == s.DraftSessionID() && d.Text == "" {
		if s.chat.input != "" {
			return s.chat.input
		}
		if s.console.inputDraft != "" {
			return s.console.inputDraft
		}
	}
	return d.Text
}

// SetDraftText updates sessID's draft text and, when sessID is the active
// session, synchronizes BOTH chat:input and console:input signals immediately.
func (s *Shell) SetDraftText(sessID, text string) {
	id := sessID
	if strings.TrimSpace(id) == "" {
		id = s.DraftSessionID()
	} else {
		id = normalizeDraftSessionID(id)
	}
	u := unifiedExt(s)
	d := s.ensureDraftEntry(id)
	d.Text = text
	d.UpdatedAt = time.Now()
	d.rev++
	s.ensureConsoleState()
	s.console.drafts[id] = text
	if id == s.DraftSessionID() {
		u.lastDraftSessID = id
		s.console.draftSessID = id
		s.setStr("chat:input", &s.chat.input, text)
		s.setStr("console:input", &s.console.inputDraft, text)
		if sig, ok := s.strSigs["chat:input"]; ok && sig != nil {
			u.sigRevs[sig] = d.rev
		}
		if sig, ok := s.strSigs["console:input"]; ok && sig != nil {
			u.sigRevs[sig] = d.rev
		}
	}
}

// SetDraftAttached stores attached clipboard/reference text for sessID.
func (s *Shell) SetDraftAttached(sessID, attached string) {
	id := sessID
	if strings.TrimSpace(id) == "" {
		id = s.DraftSessionID()
	} else {
		id = normalizeDraftSessionID(id)
	}
	d := s.ensureDraftEntry(id)
	d.AttachedText = attached
	d.UpdatedAt = time.Now()
	if id == s.DraftSessionID() {
		s.chat.attached = attached
		s.invalidate()
	}
}

// SetDraftReplyQuote stores a reply quote for sessID.
func (s *Shell) SetDraftReplyQuote(sessID, from, text string, msgID int) {
	id := sessID
	if strings.TrimSpace(id) == "" {
		id = s.DraftSessionID()
	} else {
		id = normalizeDraftSessionID(id)
	}
	d := s.ensureDraftEntry(id)
	d.ReplyQuoteFrom = from
	d.ReplyQuoteText = text
	d.ReplyQuoteMsgID = msgID
	d.UpdatedAt = time.Now()
	if id == s.DraftSessionID() {
		s.console.replyQuoteFrom = from
		s.console.replyQuoteText = text
		s.console.replyQuoteMsgID = msgID
		s.invalidate()
	}
}

// ClearDraftReplyQuote clears the reply quote for sessID.
func (s *Shell) ClearDraftReplyQuote(sessID string) {
	s.SetDraftReplyQuote(sessID, "", "", 0)
}

const inlineQuoteFixedRunes = 18

// formatInlineQuoteSnippet formats a composer quote as "❝ <fixed-length>..."
// without raw markdown `> ` syntax.
func formatInlineQuoteSnippet(raw string) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if clean == "" {
		return ""
	}
	r := []rune(clean)
	if len(r) > inlineQuoteFixedRunes {
		return "❝ " + string(r[:inlineQuoteFixedRunes]) + "..."
	}
	return "❝ " + clean
}

func inlineQuoteHighlightColor() style.Color {
	if theme.IsDark() {
		return style.RGB(108, 166, 226)
	}
	return theme.Blue
}

// AppendDraftQuote attaches or appends a text-selection quote onto sessID's
// inline composer quote token and focuses the input.
func (s *Shell) AppendDraftQuote(sessID, quote string) {
	q := strings.TrimSpace(quote)
	if q == "" {
		return
	}
	id := sessID
	if strings.TrimSpace(id) == "" {
		id = s.DraftSessionID()
	} else {
		id = normalizeDraftSessionID(id)
	}
	d := s.ensureDraftEntry(id)
	next := q
	if prev := strings.TrimSpace(d.ReplyQuoteText); prev != "" {
		next = prev + "\n" + q
	}
	s.SetDraftReplyQuote(id, "", next, 0)
	s.focusInput = true
	s.invalidate()
}

// consumeDraftQuoteMarkdown prepends any active composer quote as a clean
// Markdown blockquote onto body and clears the composer quote state.
func (s *Shell) consumeDraftQuoteMarkdown(body string) string {
	q := strings.TrimSpace(s.console.replyQuoteText)
	if q == "" {
		return body
	}
	from := strings.TrimSpace(s.console.replyQuoteFrom)
	quoted := strings.ReplaceAll(q, "\n", "\n> ")
	var hdr string
	if from != "" {
		hdr = fmt.Sprintf("> 回复 %s：%s", from, quoted)
	} else {
		hdr = "> " + quoted
	}
	s.ClearDraftReplyQuote(s.DraftSessionID())
	if strings.TrimSpace(body) == "" {
		return hdr
	}
	return hdr + "\n\n" + body
}

// renderInlineComposerQuote renders the bold-blue "❝ <fixed-length>..." inline
// quote span right inside the composer input line; clicking it or pressing
// Backspace at caret index 0 removes the entire quote atomically.
func (s *Shell) renderInlineComposerQuote(key string, focusFn func()) {
	snippet := formatInlineQuoteSnippet(s.console.replyQuoteText)
	if snippet == "" {
		return
	}
	qCol := inlineQuoteHighlightColor()
	ui.Row().Key(key).KeepFocus().Style(
		style.Padding(3, 6), style.Radius(7), style.Align(style.Center),
		style.Hover(style.Background(qCol.Alpha(0.12))),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).
		Label(s.tr("取消引用回复", "Clear reply quote")).
		Tooltip(s.tr("点击或按退格键移除整段引用", "Click or press Backspace to remove quote")).
		Children(func() {
			ui.Text(snippet).Style(
				style.FontSize(13), style.FontWeight(700), style.TextColor(qCol), style.SingleLine(true),
			)
		}).OnClick(func() {
		s.ClearDraftReplyQuote(s.DraftSessionID())
		if focusFn != nil {
			focusFn()
		}
	})
}

// ClearDraft resets all draft fields (text, attachment, images, reply quote)
// for sessID across all 3 surfaces.
func (s *Shell) ClearDraft(sessID string) {
	id := sessID
	if strings.TrimSpace(id) == "" {
		id = s.DraftSessionID()
	} else {
		id = normalizeDraftSessionID(id)
	}
	u := unifiedExt(s)
	d := s.ensureDraftEntry(id)
	d.Text = ""
	d.AttachedText = ""
	d.PendingImages = nil
	d.PendingImageCount = 0
	d.PendingFiles = nil
	d.PendingFileCount = 0
	d.ReplyQuoteText = ""
	d.ReplyQuoteFrom = ""
	d.ReplyQuoteMsgID = 0
	d.SideTaskAnnotations = nil
	d.UpdatedAt = time.Now()
	d.rev++
	s.ensureConsoleState()
	s.console.drafts[id] = ""
	if id == s.DraftSessionID() {
		u.lastDraftSessID = id
		s.console.draftSessID = id
		s.setStr("chat:input", &s.chat.input, "")
		s.setStr("console:input", &s.console.inputDraft, "")
		if sig, ok := s.strSigs["chat:input"]; ok && sig != nil {
			u.sigRevs[sig] = d.rev
		}
		if sig, ok := s.strSigs["console:input"]; ok && sig != nil {
			u.sigRevs[sig] = d.rev
		}
		s.chat.attached = ""
		s.console.replyQuoteText = ""
		s.console.replyQuoteFrom = ""
		s.console.replyQuoteMsgID = 0
	}
}

// SyncDraftSignal keeps a surface's input signal (chat:input or console:input)
// synchronized with the Unified Draft Bus across session switches and cross-mode edits.
func (s *Shell) SyncDraftSignal(sig *ui.Signal[string]) {
	if sig == nil {
		return
	}
	u := unifiedExt(s)
	s.ensureConsoleState()
	cur := s.DraftSessionID()

	if u.lastDraftSessID == "" {
		u.lastDraftSessID = cur
		s.console.draftSessID = cur
		d := s.ensureDraftEntry(cur)
		// Reconcile any pre-populated text from signal, chat, or console without clobbering it.
		curText := d.Text
		if curText == "" {
			if v := sig.Peek(); v != "" {
				curText = v
			} else if s.chat.input != "" {
				curText = s.chat.input
			} else if s.console.inputDraft != "" {
				curText = s.console.inputDraft
			}
		}
		d.Text = curText
		s.console.drafts[cur] = curText
		if sig.Peek() != curText {
			sig.Set(curText)
		}
		if s.chat.input != curText {
			s.setStr("chat:input", &s.chat.input, curText)
		}
		if s.console.inputDraft != curText {
			s.setStr("console:input", &s.console.inputDraft, curText)
		}
		u.sigRevs[sig] = d.rev
		return
	}

	if u.lastDraftSessID != cur {
		// Stash outgoing session's live composer state before loading cur.
		prev := s.ensureDraftEntry(u.lastDraftSessID)
		prevVal := sig.Peek()
		prev.Text = prevVal
		prev.AttachedText = s.chat.attached
		prev.UpdatedAt = time.Now()
		prev.rev++
		s.console.drafts[u.lastDraftSessID] = prevVal

		// Load incoming session's unified draft.
		next := s.ensureDraftEntry(cur)
		u.lastDraftSessID = cur
		s.console.draftSessID = cur
		s.setStr("chat:input", &s.chat.input, next.Text)
		s.setStr("console:input", &s.console.inputDraft, next.Text)
		if sig.Peek() != next.Text {
			sig.Set(next.Text)
		}
		u.sigRevs[sig] = next.rev
		if chatSig, ok := s.strSigs["chat:input"]; ok && chatSig != nil {
			u.sigRevs[chatSig] = next.rev
		}
		if conSig, ok := s.strSigs["console:input"]; ok && conSig != nil {
			u.sigRevs[conSig] = next.rev
		}
		s.chat.attached = next.AttachedText
		s.console.replyQuoteText = next.ReplyQuoteText
		s.console.replyQuoteFrom = next.ReplyQuoteFrom
		s.console.replyQuoteMsgID = next.ReplyQuoteMsgID
		return
	}

	// Same session: only push bus text into sig if another surface bumped d.rev.
	d := s.ensureDraftEntry(cur)
	if lastRev, seen := u.sigRevs[sig]; !seen || lastRev != d.rev {
		if d.rev > 0 && sig.Peek() != d.Text {
			sig.Set(d.Text)
		}
		u.sigRevs[sig] = d.rev
	}
}

// ==================== UNIFIED SETTINGS & CONTROL ACTIONS ====================

// ApplyThemeSkin is the single handler for theme skin switching across L1/L2/L3,
// settings cards, and CLI: validates, sets runtime tokens, persists Settings.Theme,
// pushes themeSig, records setting touch, and invalidates all open windows.
func (s *Shell) ApplyThemeSkin(skin string) error {
	norm := strings.ToLower(strings.TrimSpace(skin))
	switch norm {
	case "light", theme.SkinPaper:
		norm = theme.SkinPaper
	case "soft", "soft-dark", "soft_dark", theme.SkinSoftDark:
		norm = theme.SkinSoftDark
	case theme.SkinDark:
		norm = theme.SkinDark
	case theme.SkinGlass:
		norm = theme.SkinGlass
	default:
		return fmt.Errorf("unsupported theme skin %q (want paper, softdark, dark, or glass)", skin)
	}
	theme.SetSkin(norm)
	if s.settings != nil {
		s.settings.update(func(x *Settings) { x.Theme = norm })
	}
	s.themeSig().Set(theme.Pieces())
	s.syncAllWindowVibrancy()
	s.recordSettingTouch("theme-skin")
	s.invalidate()
	return nil
}

// ApplyModelThinking is the single handler for switching model & thinking depth
// across L2 Chat, L3 Board, Settings, and CLI. It validates inputs, persists
// Settings, updates the active session record, and propagates to s.backend and
// all live backends in s.sessRT.backends.
func (s *Shell) ApplyModelThinking(model, thinking string) error {
	m := strings.TrimSpace(model)
	if m == "" {
		if s.settings != nil {
			m = strings.TrimSpace(s.settings.get().Model)
		}
		if m == "" {
			m = Models[0]
		}
	} else if !slices.Contains(Models, m) {
		return fmt.Errorf("unsupported model %q (supported: %s)", m, strings.Join(Models, ", "))
	}

	rawThink := strings.ToLower(strings.TrimSpace(thinking))
	if rawThink != "" && !slices.Contains(Thinkings, rawThink) {
		return fmt.Errorf("unsupported thinking level %q (supported: %s)", thinking, strings.Join(Thinkings, ", "))
	}
	if rawThink == "" {
		if s.settings != nil {
			rawThink = s.settings.get().Thinking
		}
	}
	clamped := wbClampThinkingForModel(m, rawThink)

	if s.settings != nil {
		s.settings.update(func(x *Settings) {
			x.Model = m
			x.Thinking = clamped
		})
	}
	if rec := s.activeSession(); rec != nil {
		rec.Model = m
		rec.Thinking = clamped
		s.saveSessions()
	}

	type backendTarget struct {
		b        agent.Backend
		model    string
		thinking string
	}
	var targets []backendTarget
	seen := map[agent.Backend]bool{}
	if s.backend != nil {
		seen[s.backend] = true
		targets = append(targets, backendTarget{b: s.backend, model: m, thinking: clamped})
	}
	activeID := s.DraftSessionID()
	s.sessRT.mu.Lock()
	for sid, b := range s.sessRT.backends {
		if b == nil || seen[b] {
			continue
		}
		seen[b] = true
		tm, tt := m, clamped
		if sid != activeID {
			if rec := s.sessionByID(sid); rec != nil && rec.Kind == "workbench" &&
				(strings.TrimSpace(rec.Model) != "" || strings.TrimSpace(rec.Thinking) != "") {
				tm, tt = s.EffectiveSessionModelThinking(sid)
			}
		}
		targets = append(targets, backendTarget{b: b, model: tm, thinking: tt})
	}
	s.sessRT.mu.Unlock()

	if len(targets) > 0 {
		if s.panel == nil {
			for _, t := range targets {
				_ = s.applyBackendModelIfChanged(t.b, t.model, t.thinking)
			}
		} else {
			go func(list []backendTarget) {
				for _, t := range list {
					_ = s.applyBackendModelIfChanged(t.b, t.model, t.thinking)
				}
			}(targets)
		}
	}
	s.recordSettingTouch("default-model")
	s.invalidate()
	return nil
}

// ApplyAutoApproveLocal updates the routine local auto-approval setting cleanly.
func (s *Shell) ApplyAutoApproveLocal(on bool) {
	v := on
	if s.settings != nil {
		s.settings.update(func(x *Settings) { x.AutoApproveLocal = &v })
	}
	s.recordSettingTouch("auto-approve-local")
	s.invalidate()
}

// shouldShowContextPill reports whether RenderUnifiedContextPill will render
// for the current session stats.
func (s *Shell) shouldShowContextPill(compact bool) bool {
	u := s.sessionUsage()
	devMode := s.settings != nil && s.settings.get().DeveloperMode
	_, hasCache := u.LastCacheHitRate()
	if compact {
		return u.ContextTokens > 0 || u.Total > 0
	}
	return u.ContextTokens > 0 || (devMode && hasCache)
}

// RenderUnifiedContextPill renders the single canonical Context Occupancy &
// KV Cache pill shared by L2 Chat (panel.go, compact=false) and L3 Board IM
// Chat (console.go, compact=true).
//
// - Non-compact: "上下文 XX% · X.Xk/96k" (or "Cache XX%" when ContextTokens==0 in DeveloperMode)
// - Compact: "上下文 XX%"
// - Tooltip: unified occupancy vs 96k compaction budget + real model window + KV Cache Hit %
// - Click: triggers compactActiveSession("") when > 25% (or opens Trace in DeveloperMode)
func (s *Shell) RenderUnifiedContextPill(key string, compact bool) {
	u := s.sessionUsage()
	devMode := s.settings != nil && s.settings.get().DeveloperMode
	cachePct, hasCache := u.LastCacheHitRate()
	if compact {
		if u.ContextTokens <= 0 && u.Total <= 0 {
			return
		}
	} else {
		if u.ContextTokens <= 0 && !(devMode && hasCache) {
			return
		}
	}

	lbl, tip, ctxPct, ctxWarn := s.formatContextMeter(u.ContextTokens, cachePct, hasCache, u, true)
	if u.ContextTokens == 0 && hasCache {
		lbl = fmt.Sprintf("Cache %d%%", cachePct)
	} else if compact && u.ContextTokens == 0 {
		lbl = s.tr("上下文 0%", "Context 0%")
	}

	bg, fg := theme.SurfaceContainer, theme.Ink2
	switch {
	case ctxPct >= 90:
		bg, fg = theme.ErrBg, theme.ErrFg
	case ctxWarn || ctxPct >= 75:
		bg, fg = theme.WaitBg, theme.WaitFg
	case compact || (hasCache && cachePct >= 50):
		bg, fg = theme.OkBg, theme.OkFg
	}

	if compact {
		pill := ui.Row().Key(key).Style(
			style.Height(24), style.Padding(0, 8), style.Radius(999), style.Gap(5), style.Align(style.Center),
			style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(lbl).Tooltip(tip).Children(func() {
			ui.Text(lbl).Style(style.Font(mono), style.FontSize(10), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(fg), style.SingleLine(true))
		})
		s.attachContextStewardPopover(pill, key, ctxPct, cachePct, hasCache, u)
		return
	}

	pill := ui.Box().Key(key).Style(
		style.Padding(1, 5), style.Radius(999), style.Background(bg),
		style.NoShrink(true), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(lbl).Tooltip(tip).Children(func() {
		ui.Text(lbl).Style(style.FontSize(9.5), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(fg), style.SingleLine(true))
	})
	s.attachContextStewardPopover(pill, key, ctxPct, cachePct, hasCache, u)
}

// RenderUnifiedModelCapsule renders the shared Model + Thinking Depth capsule
// for both L2 Chat ("panel") and L3 Board ("chat" | "overview").
func (s *Shell) RenderUnifiedModelCapsule(anchor string) {
	if anchor != "panel" {
		s.consoleModelCapsuleBtn(anchor)
		return
	}
	ia := iaExt(s)
	openHere := ia.modelPopOpen && ia.modelPopAnchor == "panel"
	curModel, curThink := s.EffectiveSessionModelThinking(s.DraftSessionID())
	bg, fg := style.Transparent, theme.Ink3
	if openHere {
		bg, fg = theme.SecContainer, theme.OnSecContainer
	}
	shortLbl := s.modelShort()
	tip := s.tr("切换模型与思考深度：", "Switch model & thinking: ") + s.modelCapsuleLabel(curModel, curThink)

	ui.Row().Key("p-mdl-cap").Style(
		style.Padding(1, 5), style.Radius(999), style.Gap(2), style.Align(style.Center),
		style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(shortLbl).Tooltip(tip).Children(func() {
		ui.Text("· "+shortLbl).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(fg), style.LineHeight(1), style.SingleLine(true))
		ui.Icon(lucide.ChevronDown()).Style(style.FontSize(10), style.TextColor(fg))
	}).OnClick(func() {
		wasHere := ia.modelPopOpen && ia.modelPopAnchor == "panel"
		s.closeConsolePopovers()
		if !wasHere {
			ia.modelPopOpen = true
			ia.modelPopAnchor = "panel"
		}
		s.invalidate()
	})
}

// renderPanelModelPopover renders the unified Model/Thinking switcher popover
// inside L2 Chat using ApplyModelThinking (exact same control logic as L3 Board).
func (s *Shell) renderPanelModelPopover() {
	ia := iaExt(s)
	if !ia.modelPopOpen || ia.modelPopAnchor != "panel" {
		return
	}
	curModel, curThink := s.EffectiveSessionModelThinking(s.DraftSessionID())
	levels := wbSupportedThinkingLevels(curModel)

	ui.Column().Key("p-mdl-pop").Style(
		style.Margin(4, 12, 4, 12), style.Padding(12, 14), style.Radius(16), style.Gap(8),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Shadow(theme.Elev2), style.NoShrink(true),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("模型与思考深度", "Model & Thinking")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
			ui.Box().Key("p-mdl-pop-x").Style(style.Padding(2, 6), style.Radius(999), style.Cursor(style.CursorPointer)).
				Role(ui.RoleButton).Label(s.tr("关闭", "Close")).Children(func() {
				ui.Text("×").Style(style.FontSize(13), style.TextColor(theme.Ink3))
			}).OnClick(func() {
				ia.modelPopOpen = false
				s.invalidate()
			})
		})
		if len(Models) <= 2 {
			ui.Row().Style(style.Gap(6)).Children(func() {
				for _, m := range Models {
					m := m
					act := curModel == m
					bg, fg, fw := theme.SurfaceLow, theme.Ink, style.Weight(500)
					if act {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					ui.Row().Key("p-mpop-m-"+m).Style(
						style.Grow(1), style.Padding(6, 10), style.Radius(10), style.Gap(5), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(m).Children(func() {
						ui.Text(m).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
						if act {
							ui.Icon(lucide.Check()).Style(style.FontSize(12), style.TextColor(fg))
						}
					}).OnClick(func() {
						_ = s.ApplyModelThinking(m, wbClampThinkingForModel(m, curThink))
					})
				}
			})
		} else {
			groups := s.groupedCatalogModels(Models)
			ui.ScrollView().Key("p-mdl-pop-scroll").TrackScroll(s.consoleScrollState("panel-mdl-pop")).Style(style.Width(style.Fill), style.MaxHeight(210)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(5)).Children(func() {
					for _, grp := range groups {
						grp := grp
						if len(groups) > 1 {
							ui.Text(grp.title).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink3), style.Padding(2, 2, 0, 2))
						}
						ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
							for _, m := range grp.models {
								m := m
								act := curModel == m
								bg, fg, fw := theme.SurfaceLow, theme.Ink, style.Weight(500)
								if act {
									bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
								}
								_, disp := catalogModelDisplayMeta(m)
								ui.Row().Key("p-mpop-m-"+m).Style(
									style.Padding(5, 9), style.Radius(9), style.Gap(4), style.Align(style.Center),
									style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(m).Tooltip(m).Children(func() {
									ui.Text(disp).Style(style.FontSize(11), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
									if act {
										ui.Icon(lucide.Check()).Style(style.FontSize(11), style.TextColor(fg))
									}
								}).OnClick(func() {
									_ = s.ApplyModelThinking(m, wbClampThinkingForModel(m, curThink))
								})
							}
						})
					}
				})
			})
		}
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("思考深度", "Thinking")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			ui.Spacer()
			ui.Row().Style(style.Padding(2), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Wrap(true)).Children(func() {
				for _, lv := range levels {
					lv := lv
					act := curThink == lv
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if act {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					lbl := s.thinkingDepthLabel(lv)
					ui.Row().Key("p-mpop-t-"+lv).Style(
						style.Height(22), style.Padding(0, 8), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("思考：", "Think: ") + lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						_ = s.ApplyModelThinking(curModel, lv)
					})
				}
			})
		})
	})
}
