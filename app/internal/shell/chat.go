package shell

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/applog"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/quick"
)

type role int

const (
	roleUser role = iota
	roleAgent
	roleCard
	roleNotice // status and errors from the app, not the model
	roleStep   // inline Agent Loop tool step group rendered between intermediate outputs
)

// deltaBuffer keeps published strings immutable while appending in amortized
// linear time. Use a pointer because steps and message snapshots can be copied.
// A restored or edited string seeds a new buffer on its first append.
type deltaBuffer struct {
	b *strings.Builder
}

func (d *deltaBuffer) append(text *string, delta string) {
	if delta == "" {
		return
	}
	if d.b == nil || d.b.String() != *text {
		d.b = new(strings.Builder)
		d.b.Grow(len(*text) + len(delta))
		d.b.WriteString(*text)
	}
	d.b.WriteString(delta)
	*text = d.b.String()
}

type stepItem struct {
	kind      string // "think" | "cmd" | "read" | "tool"
	tool      string
	toolID    string
	phase     string // "thinking" | "search" | "tool" | "output"
	label     string // live status e.g. "git status -sb" or "Searching todos…"
	doneL     string // finished T3 1-line summary e.g. "git status -sb", "Read console.go"
	text      string // full reasoning text when kind == "think"
	deltas    deltaBuffer
	args      string   // JSON tool arguments
	result    string   // raw tool result / stdout
	files     []string // modified/written file paths extracted from structured tool Details
	startedAt time.Time
	dur       time.Duration
	done      bool
	isErr     bool
}

type confirmState int

const (
	confirmPending confirmState = iota
	confirmYes
	confirmNo
	confirmExpired
)

type confirmCard struct {
	req    mcpserver.ConfirmRequest
	answer chan bool
	state  confirmState
	hook   *traceEvent // the confirm_gate step in the trace
}

type message struct {
	queuedFollowUp bool // already displayed, still behind the in-flight reply
	museParallel   bool // concurrent Muse receptionist exchange anchored below an in-flight turn
	mediaWrites    int  // main-thread count of outstanding archive and binding jobs
	afterMedia     func()
	needsReceipt   bool
	retry          *queuedPrompt   // immutable payload until the turn settles
	awaitingPrompt bool              // unaccepted prompts must never claim an entry
	priorUsers     map[string]bool   // Pi entries present before this dispatch
	parts          []agent.MessagePart
	pendingImgs    map[string]string // in-memory base64 user image drafts until durable archiving completes
	msgPartsSig    *ui.Signal[int]
	id             int
	role           role
	text           string
	deltas         deltaBuffer
	visibleText    bool // a non-whitespace delta has arrived
	done           bool
	provisional    bool // roleAgent: emitted before a ToolStart; collapsed into Trace once a final post-tool reply arrives
	needBreak      bool // roleAgent: insert paragraph break before next TextDelta after an inline presentation tool (show_chips)
	preChipsLen    int  // roleAgent: byte length before a trailing show_chips call (used to deduplicate parrot repeats on TurnDone)
	card           *card.Card
	cardRef        *inlineCardRef
	confirm        *confirmCard
	settingCard    *inlineSettingCard
	steps          []stepItem // roleStep: consecutive tool steps inside an Agent Loop turn
	isErr          bool
	action         func() // a notice's button, as Restart
	actionL        string
	setup          string                // "key" or "pi": a setup card
	turn           int                   // the trace turn it belongs to
	ctx            []string              // a user message: the apps of the events sent with it
	createdAt      time.Time             // timestamp for T3 worklog & turn footer
	elapsed        time.Duration         // completed assistant turn elapsed time
	model          string                // model ID that produced this assistant message
	entryID        string                // pi-go session tree entry ID for true Fork & Rewind
	hooks          []agent.HookExecution // lifecycle hooks executed during this assistant turn
}

func (m *message) pendingImage(p agent.MessagePart) string {
	if m == nil || len(m.pendingImgs) == 0 || p.ID == "" {
		return ""
	}
	return m.pendingImgs[p.ID]
}

// appendTextDelta shares paragraph boundaries between foreground and cached
// sessions. Only inspect the new bytes for the first visible token.
func (m *message) appendTextDelta(delta string) (firstVisible bool) {
	if m.deltas.b == nil || m.deltas.b.String() != m.text {
		m.visibleText = strings.TrimSpace(m.text) != ""
	}
	if (!m.visibleText || m.needBreak) && strings.TrimSpace(delta) != "" {
		firstVisible = !m.visibleText
		if m.needBreak && m.visibleText && !strings.HasSuffix(m.text, "\n") {
			m.deltas.append(&m.text, "\n\n")
		}
		m.needBreak = false
		m.visibleText = true
	}
	m.deltas.append(&m.text, delta)
	return firstVisible
}

func (st *stepItem) appendThinking(delta string) {
	st.deltas.append(&st.text, delta)
	st.label = thinkingOneLineSummary(st.text)
	st.doneL = st.label
}

// sideTaskAnnotation is a numbered quote attached from a child Side Task back
// into its parent session's composer.
type sideTaskAnnotation struct {
	ID            string
	SideSessionID string
	Title         string
	Excerpt       string
}

// chat is the conversation in the panel. It is read and changed on the
// main thread only.
type chat struct {
	activeAssistantID int
	msgs              []*message
	chips             []capability.Chip
	input             string
	status            agent.Status
	tool              string // what a running tool is doing, for the status line
	running           bool
	next              int
	turnHadChips      bool
	sessionLang       string // locked on Turn 1 of a session ("zh"|"en"); changing Settings mid-session leaves the active session untouched

	answer    quick.Answer
	hasAnswer bool

	attached            string                  // clipboard text the user attached, sent with the next message
	pendingImages       []agent.ImageAttachment // AppShot / multimodal images queued for next prompt/steer/follow-up
	pendingFiles        []string                // local file/folder paths dropped or pasted into composer (sent by location)
	queuedCount         int                     // number of follow-up messages queued behind an active running turn
	sideTaskAnnotations []sideTaskAnnotation    // numbered Side Task excerpts quoted back into parent composer

	keyInput       string
	keyError       string
	setupProvider  string
	setupAgentName string
	setupNameInit  bool
	installing     bool

	// suggestions (suggest.go)
	focusIn   bool
	blurAt    time.Time
	sugClosed bool
	sel       int // picked with the arrow keys; -1 for none

	// throttled live streaming invalidation (Mode 3 workbench)
	lastStreamInv time.Time
}

const streamInvalidateInterval = 85 * time.Millisecond

func (s *Shell) nextMsgID() int {
	s.chat.next++
	return s.chat.next
}

func (s *Shell) shouldStreamInvalidate() bool {
	now := time.Now()
	if s.chat.lastStreamInv.IsZero() || now.Sub(s.chat.lastStreamInv) >= streamInvalidateInterval {
		s.chat.lastStreamInv = now
		return true
	}
	return false
}

// Keep steps, cards and post-tool replies before prompts submitted mid-turn
// or concurrent Muse receptionist exchanges anchored at the bottom.
func activeTranscriptEnd(msgs []*message) int {
	end := len(msgs)
	for i := end - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil {
			continue
		}
		if m.museParallel {
			end = i
			continue
		}
		if m.role == roleUser {
			if !m.queuedFollowUp {
				break
			}
			end = i
		}
	}
	return end
}

func (s *Shell) addMsg(m *message) *message {
	m.id = s.nextMsgID()
	if m.createdAt.IsZero() {
		if s.data != nil {
			m.createdAt = s.data.Now()
		} else {
			m.createdAt = time.Now()
		}
	}
	if t := s.curTurn(); t != nil && m.turn == 0 {
		m.turn = t.id
	}
	at := len(s.chat.msgs)
	if s.chat.running && (m.role == roleAgent || m.role == roleStep || m.role == roleCard) {
		at = activeTranscriptEnd(s.chat.msgs)
	}
	s.chat.msgs = slices.Insert(s.chat.msgs, at, m)
	if m.role == roleAgent && !m.done {
		s.chat.activeAssistantID = m.id
	}
	if len(s.chat.msgs) > 200 {
		s.chat.msgs = s.chat.msgs[len(s.chat.msgs)-200:]
	}
	s.invalidate()
	return m
}

func (s *Shell) setChatInput(v string) {
	s.setStr("chat:input", &s.chat.input, v)
}

func (s *Shell) notice(text string, isErr bool) *message {
	m := s.addMsg(&message{role: roleNotice, text: text, isErr: isErr, done: true})
	s.invalidate()
	return m
}

func (s *Shell) preferredLanguage() string {
	if s.settings.get().Language == LangEN {
		return LangEN
	}
	return LangZH
}

func (s *Shell) activeSessionLang() string {
	if s.chat.sessionLang != "" {
		return s.chat.sessionLang
	}
	return s.preferredLanguage()
}

func (s *Shell) setLanguage(lang string) {
	if lang != LangEN {
		lang = LangZH
	}
	s.settings.update(func(x *Settings) { x.Language = lang })
	// Only update live UI suggestion language when no conversation has locked
	// the active session yet (active sessions stay consistent until New Chat).
	if s.chat.sessionLang == "" {
		s.uiChinese = lang == LangZH
	}
	s.invalidate()
}

func langDisplayName(lang string) string {
	if lang == LangEN {
		return "English"
	}
	return "中文"
}

// lockSessionLangPrefix locks the language for the current session on its very
// first turn and returns the one-time session directive prefix. Subsequent
// turns in the same session return "" so switching Language in Settings never
// mutates the ongoing session or busts KV prompt cache.
func (s *Shell) lockSessionLangPrefix() string {
	return s.lockSessionLangPrefixFor(s.activeSessID())
}

func (s *Shell) lockSessionLangPrefixFor(sessionID string) string {
	sessID := normalizeSessID(sessionID)
	isActive := sessID == s.activeSessID()
	var langPtr *string
	if isActive {
		langPtr = &s.chat.sessionLang
	} else {
		if s.sess.cache == nil {
			s.sess.cache = map[string]*cachedChatState{}
		}
		st := s.sess.cache[sessID]
		if st == nil {
			st = &cachedChatState{}
			if rec := s.sessionByID(sessID); rec != nil && rec.MsgCount > 0 {
				st.sessionLang = s.preferredLanguage()
			}
			s.sess.cache[sessID] = st
		}
		langPtr = &st.sessionLang
	}
	if *langPtr != "" {
		return ""
	}
	lang := s.preferredLanguage()
	*langPtr = lang
	if isActive {
		s.uiChinese = lang == LangZH
	}
	if lang == LangEN {
		return "[session_lang: en] Always reply in English for this entire session unless the user explicitly asks to switch languages.\n"
	}
	return "[session_lang: zh] 本次会话默认全程使用简体中文回复（包含进度更新与卡片标题），除非用户明确要求切换语言。\n"
}

// assembleTurnContext builds the unified KV-Cache-safe per-turn wire prefix
// across ALL send paths (idle, busy FollowUp/Steer, compaction queue, delegated
// child sessions). Only Main Chat drains the global desktop event bus; isolated
// sessions (Workbench / Side Chat / Delegated Child) receive timestamp-only
// [context] so personal desktop events never bleed across sessions or get stolen
// from Main Chat.
func (s *Shell) assembleTurnContext(sessionID, cleanUserText string) (prefix string, ctxApps []string) {
	sessID := normalizeSessID(sessionID)
	if isSyncedRec(s.sessionByID(sessID)) {
		return "", nil // what this Mac knows about the user stays here
	}
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	var ctxBlock string
	if sessID == mainSessionID && s.bus != nil {
		for _, q := range s.bus.Queued() {
			ctxApps = append(ctxApps, eventApp(q))
		}
		ctxBlock = s.bus.Take(now)
	} else {
		ctxBlock = bus.FormatNow(now)
	}
	langPrefix := s.lockSessionLangPrefixFor(sessID)
	scopePrefix := s.chatScopePrefixFor(sessID)
	seed := s.takeSnapshotSeed(sessID) // a forked snapshot, once
	autoRecall := s.autoRecallPrefixFor(sessID, cleanUserText)
	botInbox := s.drainBotForegroundInboxPrefix(sessID)
	return ctxBlock + langPrefix + scopePrefix + seed + autoRecall + botInbox, ctxApps
}

// send sends text to the agent with the context block in front.
// When the active session is already running, send routes through
// SteeringController.FollowUp (queueing behind the running turn) cleanly.
func (s *Shell) send(text, origin string) {
	applog.Info("chat", "user_send", "origin", origin, "session", s.activeSessID(), "chars", len([]rune(text)), "running", s.chat.running)
	curRec := s.activeSession()
	if ok, msg := s.checkCloudSendAllowed(s.isCloudSession(curRec)); !ok {
		s.addMsg(&message{role: roleNotice, text: msg, isErr: true, done: true})
		s.consoleToast(s.tr("云端服务器不可达，无法发送对话", "Cloud server unreachable — cannot send message"))
		s.invalidate()
		return
	}
	if curRec != nil && curRec.Kind == "bot_group" {
		s.sendBotGroupUserMessage(curRec, text)
		return
	}
	if s.handleBotNewPartCommand(curRec, text) {
		return
	}
	s.dispatchUserMessage(text, origin, false)
}

// sendSteer sends mid-flight steering guidance into an already running turn via
// SteeringController.Steer (or dispatches normally if idle).
func (s *Shell) sendSteer(text, origin string) {
	applog.Info("chat", "user_steer", "origin", origin, "session", s.activeSessID(), "chars", len([]rune(text)))
	if ok, msg := s.checkCloudSendAllowed(s.isCloudSession(s.activeSession())); !ok {
		s.addMsg(&message{role: roleNotice, text: msg, isErr: true, done: true})
		s.consoleToast(s.tr("云端服务器不可达，无法发送对话", "Cloud server unreachable — cannot send message"))
		s.invalidate()
		return
	}
	s.dispatchUserMessage(text, origin, true)
}

// buildAnnotationsPrefix formats any attached Side Task reference pills cleanly
// and clears them once consumed into an outgoing user prompt.
func (s *Shell) consumeSideTaskAnnotationsPrefix() string {
	if len(s.chat.sideTaskAnnotations) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, ann := range s.chat.sideTaskAnnotations {
		title := strings.TrimSpace(ann.Title)
		if title == "" {
			title = s.tr("侧边任务", "Side Task")
		}
		fmt.Fprintf(&sb, "[Side Task Reference #%d: %s]\n%s\n\n", i+1, title, strings.TrimSpace(ann.Excerpt))
	}
	s.chat.sideTaskAnnotations = nil
	return sb.String()
}

// The dedicated [user_annotations] envelope is stripped by Pi on history reads,
// avoiding any tag collision with [session_context] while keeping restored
// bubbles identical to live sends.
const commentContextStart = "[user_annotations]\n<user_annotations>"
const commentContextEnd = "</user_annotations>\n[/user_annotations]\n"
const legacyCommentContextStart = "[session_context]\n<user_annotations>"
const legacyCommentContextEnd = "</user_annotations>\n[/session_context]\n"

type promptAnnotation struct {
	XMLName    xml.Name `xml:"annotation"`
	Number     int      `xml:"number,attr"`
	ID         string   `xml:"id,attr"`
	Kind       string   `xml:"kind,attr,omitempty"`
	ArtifactID string   `xml:"artifact_id,attr,omitempty"`
	RevisionID string   `xml:"revision_id,attr,omitempty"`
	Image      int      `xml:"image,attr,omitempty"`
	Source     string   `xml:"source"`
	Location   string   `xml:"location"`
	Quote      string   `xml:"quote"`
	Comment    string   `xml:"comment"`
}

func (s *Shell) consumeComposerComments(imgs *[]agent.ImageAttachment) string {
	items := s.composerComments()
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(commentContextStart + "\n")
	for i, c := range items {
		a := promptAnnotation{
			Number: i + 1, ID: c.ID, Kind: c.SourceKind, Source: c.SourceTitle, Location: c.Location,
			ArtifactID: c.ArtifactID, RevisionID: c.RevisionID, Quote: c.SelectedText, Comment: c.Comment,
		}
		if c.CropImage != nil {
			*imgs = append(*imgs, *c.CropImage)
			a.Image = len(*imgs)
		}
		data, _ := xml.MarshalIndent(a, "  ", "  ")
		// Prevent excerpts containing Pi's closing directive from ending the envelope.
		safe := strings.ReplaceAll(string(data), "[/user_annotations]", "&#91;/user_annotations]")
		safe = strings.ReplaceAll(safe, "[/session_context]", "&#91;/session_context]")
		b.WriteString(safe)
		b.WriteByte('\n')
	}
	b.WriteString(commentContextEnd)
	s.clearComposerComments()
	return b.String()
}

func splitCommentEnvelope(text string) (xmlInner, body string, ok bool) {
	if strings.HasPrefix(text, commentContextStart) {
		if prefix, rest, found := strings.Cut(text, commentContextEnd); found {
			return strings.TrimPrefix(prefix, "[user_annotations]\n") + "</user_annotations>", rest, true
		}
	}
	if strings.HasPrefix(text, legacyCommentContextStart) {
		if prefix, rest, found := strings.Cut(text, legacyCommentContextEnd); found {
			return strings.TrimPrefix(prefix, "[session_context]\n") + "</user_annotations>", rest, true
		}
	}
	return "", text, false
}

// Retries and compaction queues carry the original wire text and images.
// Split only our own envelope, never arbitrary XML in a newly typed prompt.
func commentDisplayText(text string) string {
	if _, body, ok := splitCommentEnvelope(text); ok {
		return body
	}
	return text
}

func queuedComments(text string, imgs []agent.ImageAttachment) []ComposerComment {
	xmlInner, _, ok := splitCommentEnvelope(text)
	if !ok {
		return nil
	}
	var block struct {
		Items []promptAnnotation `xml:"annotation"`
	}
	if xml.Unmarshal([]byte(xmlInner), &block) != nil {
		return nil
	}
	var items []ComposerComment
	for _, a := range block.Items {
		c := ComposerComment{
			ID: a.ID, SourceKind: a.Kind, SourceTitle: a.Source, Location: a.Location,
			ArtifactID: a.ArtifactID, RevisionID: a.RevisionID, SelectedText: a.Quote, Comment: a.Comment,
		}
		if a.Image > 0 && a.Image <= len(imgs) {
			c.CropImage = &imgs[a.Image-1]
		}
		items = append(items, c)
	}
	return items
}

// formatAppShotContextPrefix emits a compact [appshot_context]...[/appshot_context]
// block carrying foreground window title and Accessibility/URL summary from
// attached AppShots so both vision models and text-only models (e.g. deepseek-v4-pro)
// receive complete window context.
func formatAppShotContextPrefix(imgs []agent.ImageAttachment) string {
	if len(imgs) == 0 {
		return ""
	}
	var parts []string
	for i, img := range imgs {
		app := strings.TrimSpace(img.AppName)
		win := strings.TrimSpace(img.WindowTitle)
		ax := strings.TrimSpace(img.AXSummary)
		fp := strings.TrimSpace(img.FilePath)
		if app == "" && win == "" && ax == "" && fp == "" {
			continue
		}
		var sb strings.Builder
		if app != "" || win != "" || ax != "" {
			fmt.Fprintf(&sb, "AppShot #%d", i+1)
			if app != "" {
				fmt.Fprintf(&sb, " | app: %s", app)
			}
			if win != "" {
				fmt.Fprintf(&sb, " | window: %s", win)
			}
			if fp != "" {
				fmt.Fprintf(&sb, " | path: %s", fp)
			}
			if ax != "" {
				sb.WriteString("\n")
				sb.WriteString(ax)
			}
		} else {
			fmt.Fprintf(&sb, "Image #%d | file: %s", i+1, fp)
		}
		parts = append(parts, sb.String())
	}
	if len(parts) == 0 {
		return ""
	}
	return "[appshot_context]\n" + strings.Join(parts, "\n---\n") + "\n[/appshot_context]\n"
}

// appendSessionError routes a send/steer/queue error notice to the exact
// session that originated the request instead of clobbering whichever session
// happens to be active when the async callback returns (P1-8).
func (s *Shell) appendSessionError(req queuedPrompt, errText string, decQueue, clearRunning bool) {
	sessID := req.sessID
	if sessID == "" {
		sessID = mainSessionID
	}
	activeID := s.sess.activeID
	if activeID == "" {
		activeID = mainSessionID
	}
	// A failed retry may refer to a comment edited while it was in flight.
	// Preserve the latest edit and never introduce duplicate inspector IDs.
	restore := func(current []ComposerComment) []ComposerComment {
		missing := slices.DeleteFunc(slices.Clone(req.comments), func(sent ComposerComment) bool {
			return slices.ContainsFunc(current, func(c ComposerComment) bool { return c.ID == sent.ID })
		})
		return append(missing, current...)
	}
	if activeID == sessID {
		if len(req.comments) > 0 {
			s.setComposerComments(restore(s.composerComments()))
		}
		if clearRunning {
			s.chat.running = false
			s.liteFinishTurn()
			s.notifyStreamTurnDone()
			s.notifyStreamRunStateChange()
			s.activitySyncRun(sessID)
		}
		if decQueue && s.chat.queuedCount > 0 {
			s.chat.queuedCount--
		}
		m := s.notice(errText, true)
		s.setPromptRetry(m, req)
		return
	}
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	st := s.sess.cache[sessID]
	if st == nil {
		st = &cachedChatState{}
		s.sess.cache[sessID] = st
	}
	if len(req.comments) > 0 {
		st.composerComments = restore(st.composerComments)
	}
	if clearRunning {
		st.running = false
		s.activitySyncRun(sessID)
	}
	if decQueue && st.queuedCount > 0 {
		st.queuedCount--
	}
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	st.msgs = append(st.msgs, &message{
		id:        s.nextMsgID(),
		role:      roleNotice,
		text:      errText,
		isErr:     true,
		done:      true,
		createdAt: now,
	})
	s.setPromptRetry(st.msgs[len(st.msgs)-1], req)
	if rec := s.sessionByID(sessID); rec != nil {
		rec.Unread = true
		s.saveSessions()
	}
	s.invalidate()
}

func originConsumesDraft(origin string) bool {
	switch origin {
	case "image-annotation", "image-multi-pin", "drop-portal", "drop_portal":
		return false
	default:
		return true
	}
}

func (s *Shell) dispatchUserMessage(text, origin string, steer bool) {
	imgs := slices.Clone(s.chat.pendingImages)
	s.dispatchUserMessageWithImages(text, origin, steer, imgs)
}

func (s *Shell) dispatchUserMessageWithWorkbenchContext(text, origin string, steer bool, wbPrefix string) {
	imgs := slices.Clone(s.chat.pendingImages)
	files := slices.Clone(s.chat.pendingFiles)
	s.dispatchAttachmentsWithContext(text, origin, steer, imgs, files, true, wbPrefix)
}

func (s *Shell) dispatchUserMessageWithImages(text, origin string, steer bool, imgs []agent.ImageAttachment) {
	consumeDraft := originConsumesDraft(origin)
	var files []string
	if consumeDraft {
		files = slices.Clone(s.chat.pendingFiles)
	}
	s.dispatchAttachmentsWithContext(text, origin, steer, imgs, files, consumeDraft, "")
}

// dispatchUserMessageWithAttachments dispatches text with explicit local file
// paths and image attachments. When consumeDraft is false (e.g. Drop Portal,
// Lightbox annotations), unrelated composer draft text, pending files, pending
// images, and composer comments remain untouched. Returns true only when the
// message was actually dispatched or queued.
func (s *Shell) dispatchUserMessageWithAttachments(text, origin string, consumeDraft bool, files []string, images []agent.ImageAttachment) bool {
	if s == nil {
		return false
	}
	if !originConsumesDraft(origin) {
		consumeDraft = false
	}
	applog.Info("chat", "user_send", "origin", origin, "session", s.activeSessID(), "chars", len([]rune(text)), "running", s.chat.running)
	curRec := s.activeSession()
	if ok, msg := s.checkCloudSendAllowed(s.isCloudSession(curRec)); !ok {
		s.addMsg(&message{role: roleNotice, text: msg, isErr: true, done: true})
		s.consoleToast(s.tr("云端服务器不可达，无法发送对话", "Cloud server unreachable — cannot send message"))
		s.invalidate()
		return false
	}
	if curRec != nil && curRec.Kind == "bot_group" {
		s.sendBotGroupUserMessage(curRec, text)
		return true
	}
	if s.handleBotNewPartCommand(curRec, text) {
		return true
	}
	return s.dispatchAttachmentsWithContext(text, origin, false, images, files, consumeDraft, "")
}

func (s *Shell) dispatchAttachments(text, origin string, steer bool, imgs []agent.ImageAttachment, files []string, consumeDraft bool) {
	s.dispatchAttachmentsWithContext(text, origin, steer, imgs, files, consumeDraft, "")
}

func (s *Shell) dispatchAttachmentsWithContext(text, origin string, steer bool, imgs []agent.ImageAttachment, files []string, consumeDraft bool, wbPrefix string) bool {
	if err := s.taskControlError(s.activeSessID()); err != nil {
		s.consoleToast(err.Error())
		return false
	}
	text = strings.TrimSpace(text)
	imgs = slices.Clone(imgs)
	files = slices.Clone(files)
	clearDraft := func() {
		if consumeDraft {
			s.chat.pendingImages = nil
			s.chat.pendingFiles = nil
			s.setChatInput("")
		}
	}
	hasComments := consumeDraft && s.hasComposerComments()
	hasViewState := consumeDraft && s.hasDirtySessionViewState(s.activeSessID())
	if text == "" && len(imgs) == 0 && len(files) == 0 && !hasComments && !hasViewState && wbPrefix == "" {
		return false
	}
	if text == "" {
		switch {
		case hasComments:
			text = s.tr("请根据批注处理。", "Please address my comments.")
		case len(imgs) > 0 && len(files) > 0:
			text = s.tr("请结合我附带的图片和本地文件帮我分析处理。", "Please analyze the attached images and local files.")
		case len(imgs) > 0:
			text = s.tr("请结合这张图片帮我分析处理。", "Please analyze the attached image.")
		case len(files) > 0:
			text = s.tr("请查看我附带的本地文件。", "Please inspect the attached local file(s).")
		case hasViewState:
			text = s.tr("请结合我刚调整的实验参数继续分析。", "Please analyze based on the updated lab parameters.")
		case wbPrefix != "":
			text = s.tr("请结合当前工作台选中的上下文帮我分析处理。", "Please inspect the attached workbench context.")
		}
	}
	if s.needsSetup() {
		s.refreshSetupAuthState()
	}
	if s.needsSetup() {
		if !s.piOK {
			s.notice(s.tr("请先完成初始化配置：需要连接模型服务商并安装运行环境。", "Finish setup first: connect a model provider and install the agent runtime."), true)
		} else {
			n := s.notice(s.tr(
				"尚未配置模型服务商或登录账号，请先在引导卡连接服务商，或前往「设置 → 模型」登录账号 / 填写 API Key。",
				"Finish setup first: connect a model provider above, or sign in / enter an API key in Settings → Models.",
			), true)
			if n != nil {
				n.actionL = s.tr("前往模型设置", "Open Model Settings")
				n.action = func() {
					s.NavigateToConsoleSetting(setTabModels, "providers", s.console.view)
				}
			}
		}
		return false
	}
	// A user-initiated message is never an incoming A2A peer privacy turn.
	s.clearA2ATurn()

	var comments []ComposerComment
	wireText, fullDisplayText := text, text
	cleanQueryText := text
	if consumeDraft {
		if vs := s.consumeSessionViewStatePrefix(s.activeSessID()); vs != "" {
			wbPrefix = vs + wbPrefix
		}
		fullDisplayText = s.consumeSideTaskAnnotationsPrefix() + text
		comments = s.composerComments()
		if len(comments) > 0 {
			fullDisplayText += "\n\n💬 " + s.commentCount(len(comments))
		}
		wireText = s.consumeComposerComments(&imgs) + fullDisplayText
	} else if _, body, ok := splitCommentEnvelope(text); ok {
		fullDisplayText = body
		cleanQueryText = body
		comments = queuedComments(text, imgs)
		// An explicit retry consumes only its unchanged, restored pills.
		// Keep edits and newer comments for the user's next prompt.
		if origin == "retry" {
			remaining := slices.DeleteFunc(slices.Clone(s.composerComments()), func(c ComposerComment) bool {
				return slices.ContainsFunc(comments, func(sent ComposerComment) bool { return c.ID == sent.ID && c.Comment == sent.Comment })
			})
			s.setComposerComments(remaining)
		}
	}
	if !s.chat.running && s.isSessionCompacting(s.activeSessID()) {
		clearDraft()
		s.chat.hasAnswer = false
		s.enqueueCompactionAttachmentsWithContext(s.activeSessID(), wireText, origin, imgs, files, wbPrefix)
		return true
	}
	activeSessID := s.activeSessID()
	req := queuedPrompt{sessID: activeSessID, text: wireText, wbPrefix: wbPrefix, origin: origin, imgs: imgs, files: files, comments: comments}
	appShotPrefix := formatAppShotContextPrefix(imgs)
	filesWirePrefix := formatAttachedFilesWirePrefix(files)

	// When a turn is already running:
	// - In Muse mode (Main Chat / Side Chat / Lite) on normal Enter, spawn an
	//   instant KV-Cache-sharing parallel receptionist right below the new bubble
	//   so the user never stalls in a serial FollowUp queue!
	// - In Workbench mode (or explicit ⌘Enter Steer, or unpersisted mock backends),
	//   route through FollowUp / Steer with exact QueuedTurnStart ordering.
	if s.chat.running {
		clearDraft()
		s.chat.hasAnswer = false
		ctxPrefix, apps := s.assembleTurnContext(activeSessID, cleanQueryText)
		fullWire := ctxPrefix + wbPrefix + appShotPrefix + filesWirePrefix + wireText
		if !steer && s.tryDispatchMuseParallelTurn(activeSessID, fullDisplayText, fullWire, req, apps) {
			s.invalidate()
			return true
		}
		uMsg := s.addMsg(&message{role: roleUser, text: fullDisplayText, done: true, queuedFollowUp: true, ctx: apps})
		s.markStreamUserMsg(uMsg.id)
		s.markWbUserSend()
		s.markPanelUserSend()
		s.recordSessionActivity(true, fullDisplayText)
		s.recordBotOwnChatTurn(activeSessID, true, fullDisplayText)
		if _, ok := s.backendForSession(activeSessID).(agent.SteeringController); steer && ok {
			s.notice(s.tr("已发送插话纠偏指令，将在当前步骤边界生效", "Steering guidance sent — applies at next tool boundary"), false)
		} else {
			steer = false
			s.chat.queuedCount++
		}
		s.submitUserPrompt(uMsg, req, fullWire, true, steer)
		s.invalidate()
		return true
	}

	if consumeDraft && origin != "retry" && !s.isWorkbenchSessionActive() && wbPrefix == "" && len(imgs) == 0 && len(files) == 0 && wireText == text && isGreetingPrompt(text) {
		s.handleGreetingPrompt(text, origin)
		return true
	}
	// If user bypassed the inline permission card with a normal task, stop nagging.
	if s.pro.pendingUserGreeting != "" || len(s.chat.msgs) > 0 {
		before := len(s.chat.msgs)
		s.chat.msgs = removeSetupKind(s.chat.msgs, "permissions")
		if len(s.chat.msgs) != before {
			s.pro.permWatchGen++
			s.pro.pendingUserGreeting = ""
			s.settings.update(func(x *Settings) { x.PermPromptSeen = true })
		}
	}
	clearDraft()
	ctxPrefix, apps := s.assembleTurnContext(activeSessID, cleanQueryText)
	t := s.traceBegin(fullDisplayText, ctxPrefix)
	userMsg := s.addMsg(&message{role: roleUser, text: fullDisplayText, done: true, turn: t.id, ctx: apps})
	s.markStreamUserMsg(userMsg.id)
	s.markWbUserSend()
	s.markPanelUserSend()
	s.recordSessionActivity(true, fullDisplayText)
	s.recordBotOwnChatTurn(activeSessID, true, fullDisplayText)
	s.pro.userTurns++
	s.cancelProactivePending()
	s.settings.recordPrompt(cleanQueryText)
	s.clearSmartSuggestions(true)
	s.chat.hasAnswer = false
	s.chat.running = true
	s.chat.turnHadChips = false
	s.chat.sel = -1
	s.usage.log("prompt_sent", map[string]any{"origin": origin})
	s.turnStart = time.Now()
	s.firstToken = 0
	s.toolCalls, s.toolErrors = 0, 0
	s.activityBegin(activeSessID)
	s.litePushPhase(phaseThinking, s.tr("思考中…", "Thinking…"), "")
	s.beginStreamTurn()
	s.markPanelUserSend()
	s.notifyStreamRunStateChange()
	s.invalidate()
	wirePayload := ctxPrefix + wbPrefix + appShotPrefix + filesWirePrefix + wireText
	s.submitUserPrompt(userMsg, req, wirePayload, false, false)
	return true
}

// runChip runs a chip: open fragments directly, ask through the agent.
func (s *Shell) runChip(ch capability.Chip) {
	s.usage.log("chip_click", map[string]any{"id": ch.ID, "kind": string(ch.Kind), "source": ch.Source})
	s.settings.used(ch.ID)
	c, ok := s.reg.Get(ch.ID)
	if !ok {
		return
	}
	if c.Kind == capability.Open {
		if c.Fragment == "builtin:settings" {
			s.openFragment("builtin:settings", nil, "chip")
			return
		}
		s.openFragment(c.Fragment, ch.Params, "chip")
		return
	}
	s.send(s.reg.Prompt(ch), "chip")
}

// beginAutonomousTurn initializes turn state when the backend wakes up on its
// own (for example, pi-go ext/bgworker delivering a completed background
// worker report to the idle main session).
func (s *Shell) beginAutonomousTurn() {
	c := &s.chat
	if c.running {
		return
	}
	s.cancelProactivePending()
	s.clearSmartSuggestions(true)
	s.traceBegin("[background task update]", "")
	c.running = true
	c.turnHadChips = false
	c.sel = -1
	s.bgWakeupTurn = true
	s.turnStart = time.Now()
	s.firstToken = 0
	s.toolCalls, s.toolErrors = 0, 0
	s.activityBegin(s.activeSessID())
	s.beginStreamTurn()
	s.markPanelUserSend()
	s.notifyStreamRunStateChange()
	s.litePushPhase(phaseOutput, s.tr("后台任务已完成…", "Background task ready…"), "")
	if !s.panelShowing() && !s.liteVisible() {
		s.pulseUntil = time.Now().Add(3 * time.Second)
		s.pulseRun++
	}
}

// applyEvent updates the chat with an agent event.
func (s *Shell) applyEvent(e agent.Event) {
	c := &s.chat
	// Track Error events for this turn's TurnDone (PM-188). Idempotent when
	// applySessionEvent already noted the same event for this session.
	s.noteTurnEvent(s.activeSessID(), e)
	if !c.running && ((e.Kind == agent.StatusChg && e.Status == agent.Busy) ||
		e.Kind == agent.TextDelta || e.Kind == agent.ThinkDelta || e.Kind == agent.ToolStart) {
		s.beginAutonomousTurn()
	}
	if e.Kind != agent.TurnDone { // it clears running below, and is followed there
		s.activityOnEvent(s.activeSessID(), e)
	}
	turnID := 0
	if t := s.curTurn(); t != nil {
		turnID = t.id
	}
	if toolApp(e.Tool) == "artifact" {
		e.Args, e.Result = "", ""
	}
	s.traceAgent(e)
	switch e.Kind {
	case agent.UserInput: // sent from another device
		s.addMsg(&message{role: roleUser, text: e.Text, done: true})
		s.recordSessionActivity(true, e.Text)
	case agent.StatusChg:
		c.status = e.Status
		if e.Status == agent.Offline {
			c.tool = ""
		}
		s.invalidate()
	case agent.ThinkDelta:
		if !s.isWorkbenchSessionActive() {
			// Thinking tokens are recorded in trace above; avoid triggering UI tree
			// invalidations on every single reasoning delta in IM/Lite modes.
			return
		}
		addedMsg, stepMsgID := s.appendThinkStep(e.Text)
		if stepMsgID > 0 {
			s.wbOnLiveStep(stepMsgID)
		}
		s.notifyWbStepsChange()
		if s.IsConsoleVisible() {
			// If appendThinkStep created a brand-new roleStep message, s.addMsg
			// already invalidated once to mount the worklog. Subsequent reasoning
			// deltas stream reactively via wbStepsSig with ZERO full-window rebuilds!
			return
		}
		if !addedMsg && !s.shouldStreamInvalidate() {
			return
		}
	case agent.TextDelta:
		if s.isWorkbenchSessionActive() {
			if s.finishOpenThinkSteps() {
				s.notifyWbStepsChange()
			}
		}
		if s.firstToken == 0 {
			s.firstToken = time.Since(s.turnStart)
		}
		last := s.lastAgentMsg()
		created := false
		if last == nil {
			// A fresh post-tool reply has started: collapse any earlier
			// provisional pre-tool narration bubbles from this turn into Trace.
			s.pruneProvisionalMsgs(turnID, false)
			last = s.addMsg(&message{role: roleAgent})
			created = true
			s.litePushPhase(phaseOutput, s.tr("组织回复中…", "Drafting reply…"), "")
		}
		firstVisible := last.appendTextDelta(e.Text) || created
		toolCleared := c.tool != ""
		c.tool = ""
		s.notifyStreamTextDelta(last)
		if firstVisible || toolCleared {
			s.notifyStreamBusyChange()
			s.chat.lastStreamInv = time.Now()
		} else {
			// Reactive per-message Signal drives native markdown.Stream directly in
			// ALL active modes (Console IM, Workbench, Mode 1 Panel & Lite) — ZERO full-window s.invalidate()!
			return
		}
	case agent.ToolStart:
		applog.Debug("chat", "tool_start", "session", s.activeSessID(), "tool", e.Tool, "tool_id", e.ToolID)
		s.toolCalls++
		if s.isWorkbenchSessionActive() {
			if s.finishOpenThinkSteps() {
				s.notifyWbStepsChange()
			}
		}
		toolBase := normalizedToolName(e.Tool)
		phase, label := s.classifyToolPhase(e.Tool)
		if toolBase == "show_chips" {
			// Silent trailing show_chips across ALL modes (Console IM, Workbench, Mode 1
			// Panel & Lite): record boundary on the active agent message WITHOUT setting
			// c.tool or invalidating the view tree (avoids tearing down markdown.Stream &
			// blinking blank!).
			if last := s.lastAgentMsg(); last != nil {
				if last.preChipsLen == 0 {
					last.preChipsLen = len(last.text)
				}
				last.needBreak = true
			}
			return
		}
		c.tool = label
		s.litePushPhase(phase, label, e.Tool)
		closedAgent := false
		if last := s.lastAgentMsg(); last != nil {
			switch toolBase {
			case "show_chips":
				// show_chips is a non-intrusive trailing presentation tool; never
				// mark or discard the confirmed answer that preceded it. Record
				// its byte boundary so TurnDone can strip any accidental parrot
				// restatement if the model echoes itself after show_chips.
				if last.preChipsLen == 0 {
					last.preChipsLen = len(last.text)
				}
				last.needBreak = true
			case "show_card":
				// A card message will follow in the stream; close the text bubble
				// cleanly without marking it provisional so the intro stays visible.
				last.done = true
				s.syncStreamMsgState(last)
				closedAgent = true
			default:
				// Pre-tool narration before a work tool: shown softly while tools
				// run, collapsed into Trace once a final post-tool reply arrives,
				// and promoted on TurnDone if it was the turn's only reply.
				last.done = true
				last.provisional = true
				s.syncStreamMsgState(last)
				closedAgent = true
			}
		}
		s.notifyStreamBusyChange()
		if s.isWorkbenchSessionActive() && toolBase != "show_chips" {
			st := buildRichToolStep(e.Tool, e.ToolID, e.Args, phase, label, time.Now())
			_, stepMsgID := s.appendRichStep(st)
			if stepMsgID > 0 {
				s.wbOnLiveStep(stepMsgID)
			}
			s.wbAppendLog("tool", fmt.Sprintf("%s · %s", st.tool, st.doneL))
			s.notifyWbStepsChange()
			if s.IsConsoleVisible() && !closedAgent {
				// If appendRichStep created a new roleStep message, s.addMsg already
				// invalidated once to mount it; otherwise wbStepsSig + busySig update
				// the mounted worklog reactively with ZERO full-window rebuilds!
				return
			}
		}
	case agent.ToolEnd:
		applog.Debug("chat", "tool_end", "session", s.activeSessID(), "tool", e.Tool, "tool_id", e.ToolID, "is_err", e.IsError)
		if e.IsError {
			s.toolErrors++
		}
		s.liteCompleteToolPhase(e.Tool, e.IsError)
		s.finishToolStepRich(e.Tool, e.ToolID, e.Result, e.Details, e.IsError)
		matchedArgs := e.Args
		if matchedArgs == "" {
			if t := s.curTurn(); t != nil {
				for i := len(t.events) - 1; i >= 0; i-- {
					ev := t.events[i]
					if ev.kind == evTool && ((e.ToolID != "" && ev.toolID == e.ToolID) || (e.ToolID == "" && ev.name == e.Tool)) {
						matchedArgs = ev.args
						break
					}
				}
			}
		}
		s.observeToolEndBatchProgress(s.activeSessID(), e.Tool, matchedArgs, e.Result, e.IsError)
		s.observeToolEndForSkillRecorder(s.activeSessID(), e.Tool, matchedArgs, e.Result, e.IsError)
		toolBase := normalizedToolName(e.Tool)
		if toolBase == "show_chips" {
			// Keep active markdown.Stream mounted cleanly with zero full rebuild across ALL modes.
			return
		}
		c.tool = ""
		if c.running && toolBase != "show_chips" {
			s.litePushPhase(phaseThinking, s.tr("思考中…", "Thinking…"), "")
		}
		s.notifyStreamBusyChange()
		if s.IsConsoleVisible() && s.isWorkbenchSessionActive() {
			s.notifyWbStepsChange()
			// Reactive wbStepsSig + busySig update the mounted worklog & tool status
			// with ZERO full-window s.invalidate()!
			return
		}
	case agent.CompactionStart, agent.CompactionEnd:
		s.handleSessionCompactionEvent(s.activeSessID(), e)
		return
	case agent.QueuedTurnStart:
		settled, _ := settleQueuedTurnBoundary(c.msgs, &c.queuedCount)
		c.activeAssistantID = 0
		for _, m := range settled {
			s.syncStreamMsgState(m)
		}
		s.notifyStreamBusyChange()
		s.invalidate()
		return
	case agent.Retrying:
		c.tool = s.tr("重试中：", "Retrying: ") + e.Text
		s.litePushPhase(phaseTool, c.tool, "retry")
		s.notifyStreamBusyChange()
	case agent.Error:
		s.clearA2ATurn()
		m := s.notice(e.Text, true)
		s.retryLastUser(m, s.activeSessID(), c.msgs[:activeTranscriptEnd(c.msgs)])
	case agent.TurnDone:
		turnSessID := s.activeSessID()
		turnErr, turnErrored := s.takeTurnError(turnSessID)
		s.settleUnattendedRun(turnSessID)
		s.resetEarlySidecarTurn(turnSessID)
		s.ResetTurnBudget(turnSessID)
		wasProactive := s.pro.activeTurn
		s.pro.activeTurn = false
		wasBGWakeup := s.bgWakeupTurn
		s.bgWakeupTurn = false
		c.running, c.tool = false, ""
		s.activitySyncRun(turnSessID)
		// pi-go drains all queued follow-ups before emitting EventAgentSettled -> TurnDone.
		c.queuedCount = 0
		c.activeAssistantID = 0
		if c.status == agent.Busy {
			c.status = agent.Ready
		}
		c.sugClosed, c.sel = false, -1
		s.liteFinishTurn()
		s.workDone()
		s.chipsRound++
		turnElapsed := time.Duration(0)
		if !s.turnStart.IsZero() {
			turnElapsed = time.Since(s.turnStart)
		}
		activeModel, _ := s.EffectiveSessionModelThinking(s.sess.activeID)
		for _, m := range c.msgs {
			m.queuedFollowUp = false
			if m.museParallel {
				if m.done {
					m.museParallel = false
				}
				continue
			}
			if m.role == roleAgent {
				if !m.done {
					if m.elapsed == 0 && turnElapsed > 0 {
						m.elapsed = turnElapsed
					}
					if m.model == "" {
						m.model = activeModel
					}
				}
				m.done = true
				m.deltas = deltaBuffer{}
				if m.preChipsLen > 0 && m.preChipsLen < len(m.text) {
					m.text = dedupePostChipsRepeat(m.text[:m.preChipsLen], m.text[m.preChipsLen:])
					m.preChipsLen = 0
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
		s.notifyStreamTurnDone()
		s.notifyStreamRunStateChange()
		tier, _ := s.settleTurnMessages(turnID, wasBGWakeup || wasProactive)
		if s.isWorkbenchSessionActive() {
			s.wbOnTurnDone(turnID)
			s.notifyWbStepsChange()
		}
		s.panelOnTurnDone(turnID)
		s.SyncTeamProjects() // push what the turn wrote into Team Project replicas
		turnReply := ""
		if last := s.lastCompletedAgentMsg(turnID); last != nil {
			turnReply = last.text
			if e.EntryID != "" {
				s.rekeyReadexMessageLabs(turnSessID, last.id, e.EntryID)
				last.entryID = e.EntryID
			}
			if hc, ok := s.backendForSession(s.sess.activeID).(agent.HookController); ok && hc != nil {
				if hooks := hc.LastTurnHooks(); len(hooks) > 0 {
					last.hooks = slices.Clone(hooks)
				}
			}
			if !e.Aborted && strings.TrimSpace(last.text) != "" {
				if !s.isWorkbenchSessionActive() {
					s.markStreamTurnJelly(last.id)
				}
				s.recordSessionActivity(false, last.text)
				s.recordBotOwnChatTurn(s.activeSessID(), false, last.text)
				if !turnErrored && !wasBGWakeup && s.toolCalls > 0 {
					s.MaybeScheduleSkillSuggestion(turnSessID, last.id, s.toolCalls)
				}
			}
		}
		s.finishScheduledTurn(turnSessID, e.Aborted, turnErr, turnErrored, turnReply)
		s.onDelegatedTurnFinishedLocked(turnSessID, e.Aborted, turnErr)
		u := s.sessionUsage()
		kvPct, hasKV := u.LastCacheHitRate()
		applog.Info("chat", "turn_done",
			"session", s.activeSessID(),
			"turn", turnID,
			"model", activeModel,
			"elapsed", turnElapsed,
			"aborted", e.Aborted,
			"errored", turnErrored,
			"tool_calls", s.toolCalls,
			"tool_errors", s.toolErrors,
			"kv_hit_pct", kvPct,
			"has_kv", hasKV,
			"ctx_tokens", u.ContextTokens,
			"ctx_window", u.ContextWindow,
		)
		s.syncSessionEntries(s.activeSessID(), c.msgs)
		if e.Aborted {
			s.notice(s.tr("已停止。", "Stopped."), false)
		} else if wasBGWakeup && !s.panelShowing() && !s.liteVisible() {
			switch tier {
			case DeliveryBubble:
				if s.IsConsoleVisible() {
					s.consoleToast(s.tr("后台任务已完成，可在任务页查看结果", "Background task finished"))
				} else {
					var lastID int
					if last := s.lastCompletedAgentMsg(turnID); last != nil {
						lastID = last.id
					}
					// Proactively pop in Lite mode + send privacy-safe linked OS notification
					// (clicking jumps straight to Chat mode + Background Tasks card).
					s.surfaceHITL(hitlNotice{
						ID:         "bg-done-" + fmt.Sprint(time.Now().Unix()),
						Title:      s.tr("后台任务已完成", "Agent Lite · Background Ready"),
						Body:       s.tr("点击在 Chat 模式查看结果卡片", "A background task finished. Click to view in Chat mode."),
						Group:      "hitl-bg",
						MsgID:      lastID,
						TargetCard: "builtin:tasks",
						PopLite:    true,
					})
				}
			case DeliveryAmbient:
				s.pulseUntil = time.Now().Add(2 * time.Second)
				s.pulseRun++
			case DeliverySilent:
				// Completely silent: no bubble, no pulse, no OS notification.
			}
		}
		s.usage.log("turn", map[string]any{"ttft_ms": s.firstToken.Milliseconds(), "total_ms": time.Since(s.turnStart).Milliseconds(),
			"tool_calls": s.toolCalls, "tool_errors": s.toolErrors, "delivery": int(tier)})
		// The agent sent no chips: the ranker's stay, refreshed.
		if !c.turnHadChips {
			s.rankChips()
		}
		// Layer 1: asynchronously generate context-aware next-prompt + follow-ups.
		s.refreshNextSuggestions()
		// Proactive Hook (Turns 1..5): decide if Agent should proactively follow up with Interactive UI.
		activeSessID := s.activeSessID()
		if !wasProactive && !wasBGWakeup && !e.Aborted {
			s.maybeProactiveAfterTurn()
			s.maybeCompactSession(activeSessID)
		}
		if s.sessionCompactionQueueLen(activeSessID) > 0 && !s.isSessionCompacting(activeSessID) {
			s.flushCompactionQueueFor(activeSessID)
		}
		s.flushCompletedMuseExchanges(activeSessID)
		s.finishA2ATurn()
	}
	s.invalidate()
}

func (s *Shell) appendToolStep(tool, phase, label string) {
	st := buildRichToolStep(tool, "", "", phase, label, time.Now())
	s.appendRichStep(st)
}

func (s *Shell) appendRichStep(item stepItem) (createdMsg bool, stepMsgID int) {
	curTurn := 0
	if t := s.curTurn(); t != nil {
		curTurn = t.id
	}
	if n := activeTranscriptEnd(s.chat.msgs); n > 0 {
		if last := s.chat.msgs[n-1]; last.role == roleStep && (curTurn == 0 || last.turn == curTurn) {
			last.steps = append(last.steps, item)
			return false, last.id
		}
	}
	m := s.addMsg(&message{role: roleStep, done: true, turn: curTurn, steps: []stepItem{item}})
	return true, m.id
}

func (s *Shell) appendThinkStep(delta string) (createdMsg bool, stepMsgID int) {
	if delta == "" {
		return false, 0
	}
	curTurn := 0
	if t := s.curTurn(); t != nil {
		curTurn = t.id
	}
	if n := activeTranscriptEnd(s.chat.msgs); n > 0 {
		if last := s.chat.msgs[n-1]; last.role == roleStep && (curTurn == 0 || last.turn == curTurn) {
			if k := len(last.steps); k > 0 && last.steps[k-1].kind == "think" && !last.steps[k-1].done {
				last.steps[k-1].appendThinking(delta)
				return false, last.id
			}
			excerpt := thinkingOneLineSummary(delta)
			last.steps = append(last.steps, stepItem{
				kind:      "think",
				tool:      "reasoning",
				phase:     "thinking",
				label:     excerpt,
				doneL:     excerpt,
				text:      delta,
				startedAt: time.Now(),
			})
			return false, last.id
		}
	}
	excerpt := thinkingOneLineSummary(delta)
	m := s.addMsg(&message{
		role: roleStep,
		done: true,
		turn: curTurn,
		steps: []stepItem{{
			kind:      "think",
			tool:      "reasoning",
			phase:     "thinking",
			label:     excerpt,
			doneL:     excerpt,
			text:      delta,
			startedAt: time.Now(),
		}},
	})
	return true, m.id
}

func (s *Shell) finishOpenThinkSteps() bool {
	changed := false
	for i := activeTranscriptEnd(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m.role == roleUser {
			break
		}
		if m.role != roleStep {
			continue
		}
		for j := len(m.steps) - 1; j >= 0; j-- {
			if m.steps[j].kind == "think" && !m.steps[j].done {
				m.steps[j].done = true
				if !m.steps[j].startedAt.IsZero() && m.steps[j].dur == 0 {
					m.steps[j].dur = time.Since(m.steps[j].startedAt)
				}
				changed = true
			}
		}
	}
	return changed
}

func (s *Shell) finishToolStep(tool string, isErr bool) {
	s.finishToolStepRich(tool, "", "", nil, isErr)
}

func (s *Shell) finishToolStepRich(tool, toolID, result string, details any, isErr bool) {
	stepFiles := extractStepSubjectFiles(details)
	for i := activeTranscriptEnd(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m.role == roleUser {
			break
		}
		if m.role != roleStep {
			continue
		}
		for j := len(m.steps) - 1; j >= 0; j-- {
			st := &m.steps[j]
			if st.kind == "think" || st.done {
				continue
			}
			idMatch := toolID != "" && st.toolID == toolID
			nameMatch := toolID == "" && (tool == "" || st.tool == tool)
			if idMatch || nameMatch {
				st.done = true
				st.isErr = isErr
				if result != "" {
					st.result = result
				}
				if len(stepFiles) > 0 {
					st.files = stepFiles
				}
				if !st.startedAt.IsZero() && st.dur == 0 {
					st.dur = time.Since(st.startedAt)
				}
				return
			}
		}
	}
}

func thinkingOneLineSummary(txt string) string {
	// Stop at the preview boundary. Fields/Join over a growing reasoning
	// block would copy its entire contents on every token and repaint.
	var preview [96]rune
	n, space := 0, false
	for _, r := range txt {
		if unicode.IsSpace(r) {
			space = n > 0
			continue
		}
		if space && n < len(preview) {
			preview[n] = ' '
			n++
			space = false
		}
		if n == len(preview) {
			return string(preview[:]) + "…"
		}
		preview[n] = r
		n++
	}
	if n == 0 {
		return "Thinking…"
	}
	return string(preview[:n])
}

func buildRichToolStep(tool, toolID, argsJSON, phase, liveLabel string, startedAt time.Time) stepItem {
	kind, inferredPhase, summary := formatToolStepMeta(tool, argsJSON)
	if inferredPhase != "" {
		phase = inferredPhase
	}
	doneL := summary
	if doneL == "" {
		doneL = stepDoneLabel(tool)
	}
	lbl := doneL
	if lbl == "" {
		lbl = liveLabel
	}
	return stepItem{
		kind:      kind,
		tool:      tool,
		toolID:    toolID,
		phase:     phase,
		label:     lbl,
		doneL:     doneL,
		args:      prettyJSON(argsJSON),
		startedAt: startedAt,
	}
}

func formatToolStepMeta(tool, argsJSON string) (kind, phase, summary string) {
	base := strings.ToLower(strings.TrimSpace(tool))
	if idx := strings.LastIndex(base, "__"); idx >= 0 {
		base = base[idx+2:]
	}
	argsMap := map[string]any{}
	if strings.TrimSpace(argsJSON) != "" {
		_ = json.Unmarshal([]byte(argsJSON), &argsMap)
	}
	strArg := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := argsMap[k]; ok {
				switch x := v.(type) {
				case string:
					if t := strings.TrimSpace(x); t != "" {
						return t
					}
				}
			}
		}
		return ""
	}
	compactLine := func(s string, maxRunes int) string {
		s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
		r := []rune(s)
		if len(r) > maxRunes {
			return string(r[:maxRunes]) + "…"
		}
		return s
	}
	shortPath := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		parts := strings.Split(filepath.ToSlash(p), "/")
		if len(parts) > 3 {
			return strings.Join(parts[len(parts)-3:], "/")
		}
		return p
	}

	switch base {
	case "bash", "run_cmd", "shell", "exec", "terminal":
		cmd := strArg("command", "cmd", "script")
		if cmd != "" {
			return "cmd", "tool", compactLine(cmd, 92)
		}
		return "cmd", "tool", stepDoneLabel(tool)
	case "read", "read_file", "view_file", "cat":
		p := strArg("path", "file_path", "file")
		if p != "" {
			return "read", "search", "Read " + shortPath(p)
		}
		return "read", "search", "Read file"
	case "grep", "search", "find", "glob", "list_dir", "ls":
		q := strArg("pattern", "query", "path", "dir")
		if q != "" {
			return "read", "search", fmt.Sprintf("%s %s", base, compactLine(q, 72))
		}
		return "read", "search", stepDoneLabel(tool)
	case "edit", "edit_file", "write", "write_file":
		p := strArg("path", "file_path", "file")
		verb := "Edit"
		if strings.HasPrefix(base, "write") {
			verb = "Write"
		}
		if p != "" {
			return "tool", "tool", verb + " " + shortPath(p)
		}
		return "tool", "tool", stepDoneLabel(tool)
	case "skill_read":
		name := strArg("name", "skill")
		if name != "" {
			return "read", "search", "Read skill/" + name
		}
		return "read", "search", "Read skill"
	default:
		action := strArg("action", "op", "mode", "command")
		target := strArg("query", "path", "slug", "project", "title", "name", "url", "id")
		if action != "" && target != "" {
			return "tool", "", fmt.Sprintf("%s · %s %s", base, action, compactLine(target, 56))
		}
		if action != "" {
			return "tool", "", fmt.Sprintf("%s · %s", base, action)
		}
		if target != "" {
			return "tool", "", fmt.Sprintf("%s · %s", base, compactLine(target, 64))
		}
		if base != "" {
			return "tool", "", base
		}
		return "tool", "", stepDoneLabel(tool)
	}
}

func stepDoneLabel(tool string) string {
	t := strings.ToLower(strings.TrimSpace(tool))
	if idx := strings.LastIndex(t, "__"); idx >= 0 {
		t = t[idx+2:]
	}
	switch {
	case t == "bash":
		return "Ran shell command"
	case t == "read":
		return "Read file"
	case t == "edit":
		return "Edited file"
	case t == "write":
		return "Wrote file"
	case t == "show_card":
		return "Rendered UI card"
	case t == "subagent":
		return "Delegated to specialist subagent"
	case t == "bg_task_dispatch":
		return "Started background task"
	case t == "bg_task_status":
		return "Checked background tasks"
	case t == "bg_task_steer":
		return "Updated background task"
	case t == "bg_task_cancel":
		return "Cancelled background task"
	case t == "bg_task_read":
		return "Read background deliverable"
	case t == "skill_read":
		return "Loaded design skill"
	case t == "tool_search":
		return "Loaded studio tools"
	case t == "open_fragment" || t == "update_fragment":
		return "Opened desktop card"
	case t == "quick_calc":
		return "Calculated"
	case t == "web_search":
		return "Searched the web"
	case t == "memory":
		return "Updated workspace memory"
	case strings.Contains(t, "plugin_create") || strings.Contains(t, "create_l2_app"):
		return "Built custom app"
	case strings.Contains(t, "plugin_uninstall"):
		return "Uninstalled custom app"
	case strings.HasPrefix(t, "todo_list"):
		return "Checked todos"
	case strings.HasPrefix(t, "todo_"):
		return "Updated todos"
	case strings.HasPrefix(t, "note_list") || strings.HasPrefix(t, "note_search"):
		return "Searched notes"
	case strings.HasPrefix(t, "note_"):
		return "Updated notes"
	case strings.HasPrefix(t, "reminder_list"):
		return "Checked reminders"
	case strings.HasPrefix(t, "reminder_"):
		return "Updated reminders"
	case strings.HasPrefix(t, "timer_"):
		return "Updated timer"
	case strings.HasPrefix(t, "clip_"):
		return "Searched clipboard"
	case strings.HasPrefix(t, "snippet_"):
		return "Checked snippets"
	case strings.HasPrefix(t, "pb_") || strings.HasPrefix(t, "record_"):
		return "Updated app records"
	case t != "":
		return "Ran " + t
	default:
		return "Completed step"
	}
}

func stepGroupSummary(steps []stepItem) (summary string, phase string, live bool) {
	if len(steps) == 0 {
		return "", phaseTool, false
	}
	phase = steps[len(steps)-1].phase
	for i := len(steps) - 1; i >= 0; i-- {
		if !steps[i].done {
			live = true
			phase = steps[i].phase
			if len(steps) == 1 {
				return steps[i].label, phase, true
			}
			return fmt.Sprintf("%s (%d steps)", steps[i].label, len(steps)), phase, true
		}
	}
	// Deduplicate concise completed summaries (like Codex "Searched notes · Updated todos").
	var labels []string
	seen := map[string]bool{}
	for _, st := range steps {
		if st.doneL != "" && !seen[st.doneL] {
			seen[st.doneL] = true
			labels = append(labels, st.doneL)
		}
	}
	if len(labels) == 0 {
		return fmt.Sprintf("Ran %d steps", len(steps)), phase, false
	}
	if len(labels) <= 2 {
		return strings.Join(labels, " · "), phase, false
	}
	return fmt.Sprintf("%s · +%d more", strings.Join(labels[:2], " · "), len(steps)-2), phase, false
}

func (s *Shell) lastAgentMsg() *message {
	// The session cache restores messages independently of the active ID.
	// Recover the open bubble on return, never a closed pre-tool reply or a
	// concurrent Muse reception bubble anchored below activeTranscriptEnd.
	var open *message
	for i := activeTranscriptEnd(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m == nil || m.role != roleAgent || m.done || m.museParallel {
			continue
		}
		if m.id == s.chat.activeAssistantID {
			return m
		}
		if open == nil {
			open = m
		}
	}
	if open != nil {
		s.chat.activeAssistantID = open.id
	}
	return open
}

// lastCompletedAgentMsg returns the final non-empty assistant bubble from the
// just-finished turn (after m.done has been flipped to true) so TurnDone
// reliably indexes assistant replies into state.db and feeds auto-dreaming.
func (s *Shell) lastCompletedAgentMsg(turnID int) *message {
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m.role != roleAgent || strings.TrimSpace(m.text) == "" {
			continue
		}
		if turnID > 0 && m.turn > 0 && m.turn != turnID {
			if m.turn < turnID {
				break
			}
			continue
		}
		return m
	}
	return nil
}

func normalizedToolName(tool string) string {
	t := strings.ToLower(strings.TrimSpace(tool))
	if idx := strings.LastIndex(t, "__"); idx >= 0 {
		t = t[idx+2:]
	}
	return t
}

// dedupePostChipsRepeat prevents a double-reply parrot bubble when an LLM
// writes its answer before show_chips and then restates the same answer after
// show_chips returns, while still preserving genuinely new follow-up lines.
func dedupePostChipsRepeat(before, after string) string {
	a := strings.TrimSpace(before)
	b := strings.TrimSpace(after)
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	aSet := map[rune]bool{}
	for _, r := range a {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			aSet[unicode.ToLower(r)] = true
		}
	}
	shared, total := 0, 0
	for _, r := range b {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			total++
			if aSet[unicode.ToLower(r)] {
				shared++
			}
		}
	}
	if total > 0 && float64(shared)/float64(total) >= 0.45 {
		return a
	}
	return a + "\n\n" + b
}

// classifyToolPhase maps a tool name to a Lite execution phase
// ("search" | "tool" | "output") and concise user-facing label.
func (s *Shell) classifyToolPhase(tool string) (phase, label string) {
	t := normalizedToolName(tool)
	switch {
	case t == "bash":
		return phaseTool, s.tr("执行本机命令…", "Running shell command…")
	case t == "read":
		return phaseSearch, s.tr("读取本地文件…", "Reading file…")
	case t == "edit":
		return phaseTool, s.tr("修改本地文件…", "Editing file…")
	case t == "write":
		return phaseTool, s.tr("写入本地文件…", "Writing file…")
	case t == "show_chips":
		return phaseOutput, s.tr("生成快捷建议…", "Choosing next steps…")
	case t == "show_card":
		return phaseOutput, s.tr("生成卡片…", "Composing card…")
	case t == "ui_control":
		return phaseTool, s.tr("操作桌面卡片…", "Arranging desktop…")
	case t == "subagent":
		return phaseTool, s.tr("委派专家子代理…", "Running specialist subagent…")
	case t == "bg_task_dispatch":
		return phaseTool, s.tr("交由后台处理…", "Delegating to background…")
	case t == "bg_task_status":
		return phaseSearch, s.tr("查看后台任务…", "Checking background tasks…")
	case t == "bg_task_steer":
		return phaseTool, s.tr("更新后台任务…", "Updating background task…")
	case t == "bg_task_cancel":
		return phaseTool, s.tr("取消后台任务…", "Cancelling background task…")
	case t == "bg_task_read":
		return phaseSearch, s.tr("读取任务结果…", "Reading task deliverable…")
	case t == "web_search":
		return phaseSearch, s.tr("联网检索…", "Searching the web…")
	case t == "memory":
		return phaseSearch, s.tr("读写工作区记忆…", "Accessing memory…")
	case strings.Contains(t, "search") || strings.Contains(t, "find") || strings.Contains(t, "query") ||
		strings.Contains(t, "lookup") || strings.Contains(t, "web") || strings.HasSuffix(t, "_list") ||
		strings.HasSuffix(t, "_get") || strings.HasSuffix(t, "_history") || strings.HasPrefix(t, "read_"):
		switch {
		case strings.HasPrefix(t, "todo_"):
			return phaseSearch, s.tr("查看待办…", "Searching todos…")
		case strings.HasPrefix(t, "note_"):
			return phaseSearch, s.tr("查找笔记…", "Searching notes…")
		case strings.HasPrefix(t, "reminder_"):
			return phaseSearch, s.tr("查看提醒…", "Checking reminders…")
		case strings.HasPrefix(t, "clip_"):
			return phaseSearch, s.tr("检索剪贴板…", "Searching clipboard…")
		case strings.HasPrefix(t, "snippet_"):
			return phaseSearch, s.tr("查找常用片段…", "Searching snippets…")
		case strings.HasPrefix(t, "pb_") || strings.HasPrefix(t, "record_"):
			return phaseSearch, s.tr("查询记录…", "Querying records…")
		default:
			return phaseSearch, s.tr("查找信息…", "Searching…")
		}
	case t == "open_fragment" || t == "update_fragment":
		return phaseTool, s.tr("打开桌面卡片…", "Opening card…")
	case strings.Contains(t, "create_l2_app") || strings.Contains(t, "plugin"):
		return phaseTool, s.tr("构建小应用…", "Building app…")
	case strings.HasPrefix(t, "todo_"):
		return phaseTool, s.tr("更新待办…", "Updating todos…")
	case strings.HasPrefix(t, "note_"):
		return phaseTool, s.tr("保存笔记…", "Updating notes…")
	case strings.HasPrefix(t, "reminder_"):
		return phaseTool, s.tr("设置提醒…", "Setting reminder…")
	case strings.HasPrefix(t, "timer_"):
		return phaseTool, s.tr("设置计时器…", "Setting timer…")
	case strings.HasPrefix(t, "snippet_"):
		return phaseTool, s.tr("更新片段…", "Updating snippets…")
	case t == "quick_calc":
		return phaseTool, s.tr("计算中…", "Calculating…")
	default:
		if t != "" {
			return phaseTool, s.tr("处理中…", "Running "+t+"…")
		}
		return phaseTool, s.tr("处理中…", "Working…")
	}
}

func toolStatus(tool string) string {
	var zero *Shell
	_, label := zero.classifyToolPhase(tool)
	return label
}

// rankChips refreshes the ranker's chips.
func (s *Shell) rankChips() {
	st := s.settings.get()
	b := s.data.Brief()
	state := capability.State{
		Now:       s.data.Now(),
		UIChinese: s.uiChinese,
		Overdue:   len(b.Overdue),
		DueToday:  len(b.DueToday),
		Timers:    len(b.Timers),
		Recent:    st.Recent,
		Used:      st.Used,
	}
	for _, r := range s.data.Reminders.Unseen() {
		state.UnseenReminders = append(state.UnseenReminders, r.Text)
	}
	if !st.TodayReview && state.Now.Hour() >= 18 {
		state.Used["today:review"]++ // keep it out of the time-of-day slot
	}
	if cl, ok := s.data.Clips.Latest(); ok && (cl.Kind == "text" || cl.Kind == "link") {
		state.Copied = &capability.Copied{Text: cl.Text, Kind: string(cl.Kind), Lines: cl.Lines(),
			Age: state.Now.Sub(cl.Used), Foreign: foreign(cl.Text, s.uiChinese)}
	}
	s.ranked = s.reg.Rank(state)
	s.chat.chips = s.ranked
	if s.panel != nil && s.panel.IsVisible() {
		for i, ch := range s.chat.chips {
			s.usage.log("chip_shown", map[string]any{"id": ch.ID, "source": "ranker", "rank": i})
		}
	}
}

// newChat clears the conversation.
func (s *Shell) newChat() {
	// Clicking "+" / Cmd+N opens a fresh isolated Side Chat while preserving
	// the permanent Main Workspace chat intact (Muse-style Personal Agent UX).
	s.startSideChat("", "")
}

func (s *Shell) stop() {
	s.liteFinishTurn()
	s.stopActiveTurn()
}

// ---------- confirm ----------

// confirm shows a confirm card in the active session and blocks the calling
// goroutine until the user answers or ctx ends.
func (s *Shell) confirm(ctx context.Context, req mcpserver.ConfirmRequest) bool {
	return s.confirmForSession(ctx, s.sess.activeID, req)
}

// confirmForSession routes a confirm card to sessionID (writing into
// s.sess.cache[sessionID].msgs when sessionID is not the currently viewed
// session so background approvals never hijack another foreground workbench)
// and blocks until answered or ctx ends.
func (s *Shell) confirmForSession(ctx context.Context, sessionID string, req mcpserver.ConfirmRequest) bool {
	return s.confirmForSessionWithResponse(ctx, sessionID, req).Approved
}

func (s *Shell) answerConfirm(cc *confirmCard, yes bool) {
	if cc.state != confirmPending {
		return
	}
	cc.state = confirmNo
	if yes {
		cc.state = confirmYes
		cc.hook.finish(stOK, "confirmed by the user")
	} else {
		cc.hook.finish(stErr, "rejected by user")
	}
	s.notifyConfirmExtendedResponse(cc, yes)
	select {
	case cc.answer <- yes:
	default:
	}
	s.activitySyncConfirm()
	s.notifyStreamBusyChange()
	s.invalidate()
}

// ---------- cards ----------

func (s *Shell) showCard(c card.Card) {
	cc := c
	msg := s.addMsg(&message{role: roleCard, card: &cc, done: true})
	// Persist substantive standalone Interactive UI cards into the unified
	// Artifacts library (excluding Undo-only operational receipts & confirm/setup).
	if cc.CanPin() && s.data != nil && s.data.Artifacts != nil {
		var projID string
		if mounts := s.SessionMountedProjects(s.sess.activeID); len(mounts) > 0 {
			projID = mounts[0]
		}
		_, _ = s.data.Artifacts.RecordCard(cc, s.sess.activeID, projID)
	}
	// Every Artifact card (CanPin() == true; excludes Undo-only acks and confirm/setup)
	// pops out onto the desktop in Mode 1/2, leaving a compact Artifact stub in Chat.
	// In Mode 3 Console, NEVER pop floating desktop windows or Mode 1 Lite overlays
	// over the Console — keep the card cleanly inline inside the Console stream.
	var pinned *fragment
	if cc.CanPin() && !s.IsConsoleVisible() && (s.panel != nil || s.autoPopUI) {
		pinned = s.pinCard(&cc)
	}
	// If an interactive decision card arrives while neither Chat, Lite, nor Console is open,
	// surface it proactively in Lite mode + send a linked notification jumping to Chat + card.
	if cc.CanPin() && len(cc.Actions) > 0 && !s.panelShowing() && !s.liteVisible() && !s.IsConsoleVisible() {
		target := ""
		if pinned != nil {
			target = pinned.id
		}
		s.surfaceHITL(hitlNotice{
			ID:         fmt.Sprintf("card-%d", msg.id),
			Title:      cc.Title,
			Body:       s.tr("有待你查看或操作的交互卡片，点击跳到 Chat 模式", "Interactive card ready — click to open in Chat mode"),
			Group:      "hitl-card",
			MsgID:      msg.id,
			TargetCard: target,
			PopLite:    true,
		})
	}
	s.invalidate()
}

func (s *Shell) undoCard(c *card.Card) {
	if c.Undo == nil || c.Faded {
		return
	}
	c.Undo()
	c.Faded = true
	s.bus.Publish(bus.Event{Name: "card:undo", Text: "user undid: " + c.Title})
	s.invalidate()
}

func (s *Shell) cardAction(c *card.Card, a card.Action) {
	if a.Kind == "" {
		a.Kind = a.Type
	}
	switch a.Kind {
	case "open_artifact":
		if ref := a.ArtifactRef; ref != nil {
			s.OpenArtifact(s.activeSessID(), ref.ID, ref.RevisionID, ref.OpenMode)
		} else if id := strings.TrimSpace(a.Target); id != "" {
			s.OpenArtifact(s.activeSessID(), id, "", "")
		}
	case "copy":
		s.copyText(a.Value)
		s.toast("Copied")
		s.bus.Publish(bus.Event{Name: "card:copied", Text: "user copied the result of “" + c.Title + "”"})
	case "open":
		if cp, ok := s.reg.Get(a.Target); ok {
			s.openFragment(cp.Fragment, nil, "card")
		}
	case "ask":
		if c != nil && c.PoppedOut {
			for _, f := range s.frags.open {
				if f.pinnedCard == c {
					s.closeFragment(f, "user")
					break
				}
			}
		}
		s.send(a.Prompt, "card")
	case "fill":
		if c != nil && c.PoppedOut {
			for _, f := range s.frags.open {
				if f.pinnedCard == c {
					s.closeFragment(f, "user")
					break
				}
			}
		}
		s.setChatInput(a.Prompt)
		s.clearSmartSuggestions(false)
		s.focusInput, s.lite.focus = true, true
		if s.panel != nil && !s.panelShowing() && !s.liteVisible() {
			s.showMain("card")
		}
		s.invalidate()
	}
}

// ---------- quick answers ----------

func (s *Shell) updateAnswer() {
	s.chat.answer, s.chat.hasAnswer = quick.Ask(s.chat.input, s.data.Now())
}

func (s *Shell) useAnswer() {
	a := s.chat.answer
	s.copyText(a.Copy)
	s.toast("Copied " + a.Copy)
	s.usage.log("quick_answer", map[string]any{"type": string(a.Kind), "copied": true})
	s.setChatInput("")
	s.chat.hasAnswer = false
	s.invalidate()
}
