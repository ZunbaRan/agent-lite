package shell

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// ==================== BOT IM MOTION & FLOATING CHAT ISOLATION ====================
//
// Centralizes three cohesive capabilities without touching console_stream.go:
//   1. Floating Chat (ModePanel / ModeChat) strict isolation from workbench
//      threads: remembers the last Bot session, switches safely away from any
//      workbench on entry to Floating Chat, and routes workbench clicks straight
//      to Board (ModeBoard).
//   2. Unified pure-2D "Sticker Slap-In -> Single Specular Flash -> Jelly Rebound"
//      choreography shared by BOTH outgoing user bubbles and incoming Bot IM
//      agent replies (non-streaming whole-bubble pop-in).
//   3. Clean IM-style "正在输入…" / "Typing…" indicator bubble with gentle 3-dot
//      breathing, replacing technical thinking/tool step indicators in Bot IM.

const (
	botIMFlashStart  = 70 * time.Millisecond
	botIMJellyStart  = 120 * time.Millisecond
	botIMFlashEnd    = 420 * time.Millisecond
	botIMMotionTotal = 460 * time.Millisecond
)

type botIMState struct {
	lastBotSessionID string

	// One-shot Pop-In + Elastic Rebound + Specular Flash tracking per message ID.
	// Once a message finishes (stickerDone[id] == true), it can NEVER be re-armed
	// by duplicate shimmer/jelly/TurnDone hooks or rebuilds.
	stickerPending map[int]bool
	stickerStarted map[int]time.Time
	stickerDone    map[int]bool

	// Per-session tracking of completed agent bubbles so historical messages
	// never replay the arrival motion, while every newly finished Bot IM agent
	// bubble (mid-loop or final TurnDone) pops in once.
	knownDoneAgent map[string]map[int]bool
	sessPrimed     map[string]bool
}

var (
	botIMMu     sync.Mutex
	botIMStates = map[*Shell]*botIMState{}
)

func botIMExt(s *Shell) *botIMState {
	botIMMu.Lock()
	st, ok := botIMStates[s]
	botIMMu.Unlock()
	if ok {
		return st
	}
	botIMMu.Lock()
	defer botIMMu.Unlock()
	if st, ok = botIMStates[s]; ok {
		return st
	}
	st = &botIMState{
		stickerPending: map[int]bool{},
		stickerStarted: map[int]time.Time{},
		stickerDone:    map[int]bool{},
		knownDoneAgent: map[string]map[int]bool{},
		sessPrimed:     map[string]bool{},
	}
	botIMStates[s] = st
	return st
}

func (st *botIMState) armSticker(msgID int) {
	if msgID <= 0 {
		return
	}
	// Never re-arm a bubble that already completed or is already playing its arrival!
	if st.stickerDone[msgID] || st.stickerPending[msgID] {
		return
	}
	if len(st.stickerPending) > 96 {
		cutoff := msgID - 48
		for id := range st.stickerPending {
			if id < cutoff {
				delete(st.stickerPending, id)
				delete(st.stickerStarted, id)
			}
		}
	}
	if len(st.stickerDone) > 256 {
		cutoff := msgID - 128
		for id := range st.stickerDone {
			if id < cutoff {
				delete(st.stickerDone, id)
			}
		}
	}
	st.stickerPending[msgID] = true
	delete(st.stickerStarted, msgID)
}

// markBotIMEnterSeen records msgID in s.seen for both Board Chat ("c:msg:<id>")
// and Floating Chat ("p:msg:<id>") so the fallback s.enter() spring entrance can
// NEVER fire a second time after the Bot IM bubble arrival finishes.
func (s *Shell) markBotIMEnterSeen(msgID int) {
	if msgID <= 0 {
		return
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	s.seen[fmt.Sprintf("c:msg:%d", msgID)] = true
	s.seen[fmt.Sprintf("p:msg:%d", msgID)] = true
}

// ==================== 1. FLOATING CHAT BOT-ONLY ISOLATION ====================

func isWorkbenchRecord(rec *SessionRecord) bool {
	return rec != nil && rec.Kind == "workbench"
}

func isBoardExclusiveBotRecord(rec *SessionRecord) bool {
	return rec != nil && rec.ID != mainSessionID && (rec.Kind == "bot" || rec.Kind == "bot_group")
}

func isBotSessionRecord(rec *SessionRecord) bool {
	return rec != nil && rec.Kind != "workbench" && !isBoardExclusiveBotRecord(rec) && rec.RelationKind != "side_task"
}

// rememberBotSession records the most recently active non-workbench Bot session
// so switching from a Board Workbench into Floating Chat returns cleanly to it.
func (s *Shell) rememberBotSession(rec *SessionRecord) {
	if !isBotSessionRecord(rec) {
		return
	}
	id := strings.TrimSpace(rec.ID)
	if id == "" {
		id = mainSessionID
	}
	botIMExt(s).lastBotSessionID = id
}

// preferredBotSessionID returns the most recent valid Bot session ID, falling
// back to mainSessionID if none was recorded or if it was deleted.
func (s *Shell) preferredBotSessionID() string {
	last := strings.TrimSpace(botIMExt(s).lastBotSessionID)
	if last != "" && last != mainSessionID {
		if rec := s.sessionByID(last); isBotSessionRecord(rec) {
			return rec.ID
		}
	}
	return mainSessionID
}

// botSideSessions returns non-main, non-workbench Bot side chats sorted by
// most recently updated first (used by Floating Chat's workspace drawer).
func (s *Shell) botSideSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.ID != mainSessionID && r.Kind != "workbench" && r.Kind != "bot" && r.Kind != "bot_group" && r.RelationKind != "side_task" {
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

// EnsureChatSafeSession enforces that Floating Chat (ModePanel / ModeChat) NEVER
// loads a workbench thread. If the currently active session is a workbench, its
// draft is preserved and the shell switches back to the most recent Bot session
// (or Main Chat).
func (s *Shell) EnsureChatSafeSession() (switched bool, prevSessionID string) {
	rec := s.activeSession()
	if isBoardExclusiveBotRecord(rec) {
		prevSessionID = rec.ID
		s.flushActiveDraft()
		s.switchSession(mainSessionID)
		s.applySessionDraftToLive(mainSessionID)
		return true, prevSessionID
	}
	if !isWorkbenchRecord(rec) {
		s.rememberBotSession(rec)
		return false, ""
	}
	prevSessionID = rec.ID
	s.flushActiveDraft()
	targetID := s.preferredBotSessionID()
	s.switchSession(targetID)
	s.applySessionDraftToLive(targetID)
	return true, prevSessionID
}

// openWorkbenchInBoard opens wbID inside the full desktop Board (ModeBoard)
// rather than loading it into Floating Chat.
func (s *Shell) openWorkbenchInBoard(wbID string) {
	rec := s.sessionByID(wbID)
	if rec == nil {
		return
	}
	if f := s.frags.byID("builtin:workspace"); f != nil {
		s.closeFragment(f, "user")
	}
	_ = s.SwitchMode(ModeBoard, "floating-chat-workbench")
	s.switchSession(rec.ID)
	s.consoleSwitchView(cViewChat)
	s.wbInvalidateGitCache()
	s.refreshWorkbenchDiff()
}

// ==================== 2. BOT IM MESSAGE VISIBILITY & COMPLETION TRACKING ====================

// botIMMessageVisible reports whether m should be rendered in Bot IM views
// (Floating Chat panel.go and Board IM Chat console.go).
//   - roleStep (thinking / tool logs) is never shown in Bot IM.
//   - roleAgent is ONLY shown once completed (m.done == true, including mid-loop
//     completed text segments and final replies) — never half-streamed fragments.
//   - roleUser, roleCard (approvals, artifact cards, setup), and roleNotice
//     (errors/notices) always render normally.
func (s *Shell) botIMMessageVisible(m *message) bool {
	if m == nil || m.role == roleStep {
		return false
	}
	if m.role == roleAgent {
		return m.done && (strings.TrimSpace(m.text) != "" || len(m.parts)>0)
	}
	return true
}

func (s *Shell) hasVisibleBotIMMsgs() bool {
	for _, m := range s.chat.msgs {
		if s.botIMMessageVisible(m) {
			return true
		}
	}
	return false
}

// botIMShouldShowTyping reports whether Bot IM should display the IM-style
// "正在输入…" / "Typing…" indicator bubble at the bottom of the stream.
func (s *Shell) botIMShouldShowTyping() bool {
	return s.chat.running && !s.pendingConfirm() && !s.isWorkbenchSessionActive()
}

// botIMTypingLabel returns the localized IM typing indicator copy.
func (s *Shell) botIMTypingLabel() string {
	if rec := s.activeSession(); rec != nil && (rec.Kind == "bot" || rec.Kind == "bot_group") {
		if name := strings.TrimSpace(s.activeBotTypingSpeakerName(rec)); name != "" {
			return fmt.Sprintf(s.tr("%s 正在输入…", "%s is typing…"), name)
		}
	}
	return s.tr("正在输入…", "Typing…")
}

// markBotIMBubbleSticker explicitly arms the one-shot Bot IM bubble arrival
// animation for msgID (no-op if already playing or completed).
func (s *Shell) markBotIMBubbleSticker(msgID int) {
	bm := botIMExt(s)
	bm.armSticker(msgID)
	if bm.stickerPending[msgID] || bm.stickerDone[msgID] {
		s.markBotIMEnterSeen(msgID)
	}
}

// isBotIMBubbleStickerArmed reports whether msgID is currently armed to play
// (or playing) the one-shot Bot IM arrival motion. Returns false once completed.
func (s *Shell) isBotIMBubbleStickerArmed(msgID int) bool {
	if msgID <= 0 {
		return false
	}
	bm := botIMExt(s)
	if bm.stickerDone[msgID] {
		return false
	}
	if bm.stickerPending[msgID] {
		return true
	}
	st := streamExt(s)
	return st.shimmerPending[msgID] || st.jellyPending[msgID]
}

// syncBotIMMotionState primes historical messages on the first render of a
// session (so history never animates) and arms the one-shot Bot IM arrival
// motion for any newly sent user bubble or newly completed agent bubble.
func (s *Shell) syncBotIMMotionState() {
	bm := botIMExt(s)
	st := streamExt(s)
	sessID := s.activeSessID()

	known, ok := bm.knownDoneAgent[sessID]
	if !ok {
		known = map[int]bool{}
		bm.knownDoneAgent[sessID] = known
	}
	primed := bm.sessPrimed[sessID]

	for _, m := range s.chat.msgs {
		if m == nil || m.id <= 0 {
			continue
		}
		if bm.stickerDone[m.id] {
			// Already played once: purge any late shimmer/jelly flags so it NEVER replays.
			delete(st.shimmerPending, m.id)
			delete(st.shimmerStarted, m.id)
			delete(st.jellyPending, m.id)
			delete(st.jellyStarted, m.id)
			s.markBotIMEnterSeen(m.id)
			continue
		}
		switch m.role {
		case roleUser:
			if st.shimmerPending[m.id] {
				bm.armSticker(m.id)
				s.markBotIMEnterSeen(m.id)
			}
		case roleAgent:
			if !m.done || strings.TrimSpace(m.text) == "" {
				continue
			}
			if !primed {
				known[m.id] = true
				if st.jellyPending[m.id] {
					bm.armSticker(m.id)
					s.markBotIMEnterSeen(m.id)
				}
				continue
			}
			if !known[m.id] || st.jellyPending[m.id] {
				known[m.id] = true
				bm.armSticker(m.id)
				s.markBotIMEnterSeen(m.id)
			}
		}
	}
	if !primed {
		bm.sessPrimed[sessID] = true
	}
}

// ==================== 3. STICKER -> SINGLE FLASH -> JELLY REBOUND PHYSICS ====================

func botIMSanitizeKeyframes(frames []ui.Keyframe) ([]ui.Keyframe, float32, bool) {
	if len(frames) == 0 {
		return nil, 0, false
	}
	finalVal := frames[len(frames)-1].Value
	out := make([]ui.Keyframe, 0, len(frames))
	for _, f := range frames {
		if f.At < 0 {
			f.At = 0
		}
		if len(out) == 0 {
			f.At = 0
			out = append(out, f)
			continue
		}
		prev := out[len(out)-1]
		if f.At <= prev.At {
			if prev.At == 0 && f.At == 0 {
				out[len(out)-1] = f
			}
			continue
		}
		out = append(out, f)
	}
	if len(out) < 2 {
		return nil, finalVal, false
	}
	return out, finalVal, true
}

func botIMSafeKeyframes(frames []ui.Keyframe, opts ...ui.KeyframeOptions) ui.Reader[float32] {
	clean, finalVal, ok := botIMSanitizeKeyframes(frames)
	if !ok {
		return ui.NewSignal(finalVal)
	}
	return ui.Keyframes(clean, opts...)
}

func botIMSliceTimeline(base []ui.Keyframe, elapsed time.Duration) []ui.Keyframe {
	if len(base) < 2 {
		return nil
	}
	total := base[len(base)-1].At
	if elapsed <= 0 {
		out := make([]ui.Keyframe, len(base))
		copy(out, base)
		out[0].At = 0
		return out
	}
	if elapsed >= total {
		return nil
	}
	startVal := base[0].Value
	for i := 1; i < len(base); i++ {
		prev, cur := base[i-1], base[i]
		if elapsed <= cur.At {
			span := cur.At - prev.At
			if span <= 0 {
				startVal = cur.Value
			} else {
				t := float32(elapsed-prev.At) / float32(span)
				startVal = prev.Value + (cur.Value-prev.Value)*t
			}
			break
		}
	}
	out := make([]ui.Keyframe, 0, len(base))
	out = append(out, ui.Keyframe{At: 0, Value: startVal})
	for _, f := range base {
		if f.At > elapsed {
			f.At -= elapsed
			out = append(out, f)
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// buildBotIMStickerPoseFrames builds strictly-increasing pure-2D affine
// keyframes (ScaleX, ScaleY, Y, Opacity) for ONE single continuous, crisp
// arrival + elastic rebound motion (~460ms total, ZERO mid-motion freeze and
// ZERO second bounce):
//   - 0..120ms  : Swift rise & cushioned landing squash (0.92/0.90 -> 1.030/0.966)
//   - 120..230ms: Playful elastic rebound stretch (0.984/1.022, Y: +1.0)
//   - 230..340ms: Gentle micro-settle (1.006/0.995, Y: -0.3)
//   - 340..460ms: Exact crisp rest (1.000, 1.000, 0.0)
//
// Returns active=false once elapsed >= botIMMotionTotal.
func buildBotIMStickerPoseFrames(elapsed time.Duration) (sxFrames, syFrames, yFrames, opFrames []ui.Keyframe, active bool) {
	if elapsed >= botIMMotionTotal {
		return nil, nil, nil, nil, false
	}
	baseSX := []ui.Keyframe{
		{At: 0, Value: 0.920},
		{At: botIMJellyStart, Value: 1.030, Ease: ui.EaseOut},
		{At: 230 * time.Millisecond, Value: 0.984, Ease: ui.EaseInOut},
		{At: 340 * time.Millisecond, Value: 1.006, Ease: ui.EaseInOut},
		{At: botIMMotionTotal, Value: 1.000, Ease: ui.EaseOut},
	}
	baseSY := []ui.Keyframe{
		{At: 0, Value: 0.900},
		{At: botIMJellyStart, Value: 0.966, Ease: ui.EaseOut},
		{At: 230 * time.Millisecond, Value: 1.022, Ease: ui.EaseInOut},
		{At: 340 * time.Millisecond, Value: 0.995, Ease: ui.EaseInOut},
		{At: botIMMotionTotal, Value: 1.000, Ease: ui.EaseOut},
	}
	baseY := []ui.Keyframe{
		{At: 0, Value: 12.0},
		{At: botIMJellyStart, Value: -1.5, Ease: ui.EaseOut},
		{At: 230 * time.Millisecond, Value: 1.0, Ease: ui.EaseInOut},
		{At: 340 * time.Millisecond, Value: -0.3, Ease: ui.EaseInOut},
		{At: botIMMotionTotal, Value: 0.0, Ease: ui.EaseOut},
	}
	baseOp := []ui.Keyframe{
		{At: 0, Value: 0.0},
		{At: 85 * time.Millisecond, Value: 1.0, Ease: ui.EaseOut},
		{At: botIMMotionTotal, Value: 1.0},
	}
	sxFrames = botIMSliceTimeline(baseSX, elapsed)
	syFrames = botIMSliceTimeline(baseSY, elapsed)
	yFrames = botIMSliceTimeline(baseY, elapsed)
	opFrames = botIMSliceTimeline(baseOp, elapsed)
	if len(sxFrames) < 2 || len(syFrames) < 2 || len(yFrames) < 2 || len(opFrames) < 2 {
		return nil, nil, nil, nil, false
	}
	return sxFrames, syFrames, yFrames, opFrames, true
}

// buildBotIMStickerFlashFrames builds strictly-increasing keyframes for the
// SINGLE clean diagonal specular highlight sweep (70..420ms) gliding seamlessly
// across the bubble during its single arrival. Returns active=false once
// elapsed >= botIMFlashEnd.
func buildBotIMStickerFlashFrames(elapsed time.Duration) (xFrames, opFrames []ui.Keyframe, active bool) {
	if elapsed >= botIMFlashEnd {
		return nil, nil, false
	}
	sweepEase := ui.CubicBezier(0.22, 0.08, 0.25, 1)
	baseX := []ui.Keyframe{
		{At: 0, Value: -125},
		{At: botIMFlashStart, Value: -125},
		{At: botIMFlashEnd, Value: 275, Ease: sweepEase},
	}
	baseOp := []ui.Keyframe{
		{At: 0, Value: 0},
		{At: botIMFlashStart, Value: 0},
		{At: 150 * time.Millisecond, Value: 1.0, Ease: ui.EaseOut},
		{At: 330 * time.Millisecond, Value: 1.0},
		{At: botIMFlashEnd, Value: 0, Ease: ui.EaseIn},
	}
	xFrames = botIMSliceTimeline(baseX, elapsed)
	opFrames = botIMSliceTimeline(baseOp, elapsed)
	if len(xFrames) < 2 || len(opFrames) < 2 {
		return nil, nil, false
	}
	return xFrames, opFrames, true
}

// botIMStickerElapsed returns the monotonic elapsed duration of an armed
// bubble's arrival motion on live windows (s.panel != nil).
// Headless runs (s.panel == nil) always return active=false with zero frames
// and preserve armed flags for deterministic unit testing.
func (s *Shell) botIMStickerElapsed(msgID int) (time.Duration, bool) {
	if s.panel == nil || msgID <= 0 {
		return 0, false
	}
	bm := botIMExt(s)
	st := streamExt(s)
	if bm.stickerDone[msgID] {
		delete(bm.stickerPending, msgID)
		delete(bm.stickerStarted, msgID)
		delete(st.shimmerPending, msgID)
		delete(st.shimmerStarted, msgID)
		delete(st.jellyPending, msgID)
		delete(st.jellyStarted, msgID)
		return 0, false
	}
	armed := bm.stickerPending[msgID] || st.shimmerPending[msgID] || st.jellyPending[msgID]
	if !armed {
		return 0, false
	}
	bm.stickerPending[msgID] = true
	s.markBotIMEnterSeen(msgID)
	now := time.Now()
	started, hasStarted := bm.stickerStarted[msgID]
	var elapsed time.Duration
	if !hasStarted {
		bm.stickerStarted[msgID] = now
	} else {
		elapsed = now.Sub(started)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed >= botIMMotionTotal {
			bm.stickerDone[msgID] = true
			delete(bm.stickerPending, msgID)
			delete(bm.stickerStarted, msgID)
			delete(st.shimmerPending, msgID)
			delete(st.shimmerStarted, msgID)
			delete(st.jellyPending, msgID)
			delete(st.jellyStarted, msgID)
			return 0, false
		}
	}
	return elapsed, true
}

// applyBotIMStickerPose attaches the one-shot pure-2D sticker slap-in + jelly
// rebound pose to el on live windows. Returns true if attached.
func (s *Shell) applyBotIMStickerPose(el ui.Element, msgID int, originX, originY float32) bool {
	if ui.Current().Preferences().ReduceMotion {
		return false
	}
	elapsed, active := s.botIMStickerElapsed(msgID)
	if !active {
		return false
	}
	sxFrames, syFrames, yFrames, opFrames, ok := buildBotIMStickerPoseFrames(elapsed)
	if !ok {
		return false
	}
	sx := botIMSafeKeyframes(sxFrames)
	sy := botIMSafeKeyframes(syFrames)
	ty := botIMSafeKeyframes(yFrames)
	op := botIMSafeKeyframes(opFrames, ui.KeyframeOptions{NonMotion: true})
	el.Style(
		style.Origin(originX, originY),
		ui.LivePose(func() style.Transform {
			return style.Transform{
				ScaleX: sx.Get(),
				ScaleY: sy.Get(),
				Y:      ty.Get(),
			}
		}),
		ui.LiveOpacity(func() float32 { return op.Get() }),
	)
	return true
}

// renderBotIMStickerFlash renders the SINGLE clean diagonal specular highlight
// clipped inside a Bot IM bubble (both outgoing user bubbles and incoming agent
// replies). Zero double-band halos, zero loops, zero headless frames.
func (s *Shell) renderBotIMStickerFlash(msgID int, tl, tr, br, bl float32, isUser bool) {
	if ui.Current().Preferences().ReduceMotion {
		return
	}
	elapsed, active := s.botIMStickerElapsed(msgID)
	if !active {
		return
	}
	xFrames, opFrames, flashActive := buildBotIMStickerFlashFrames(elapsed)
	if !flashActive {
		return
	}

	var peak, mid float32
	if theme.IsDark() {
		if isUser {
			peak, mid = 0.24, 0.07
		} else {
			peak, mid = 0.18, 0.05
		}
	} else {
		if isUser {
			peak, mid = 0.72, 0.24
		} else {
			peak, mid = 0.56, 0.18
		}
	}
	stops := []ui.GradientStop{
		{At: 0.00, Color: theme.PureWhite.Alpha(0)},
		{At: 0.30, Color: theme.PureWhite.Alpha(mid)},
		{At: 0.50, Color: theme.PureWhite.Alpha(peak)},
		{At: 0.70, Color: theme.PureWhite.Alpha(mid)},
		{At: 1.00, Color: theme.PureWhite.Alpha(0)},
	}

	xPct := botIMSafeKeyframes(xFrames)
	op := botIMSafeKeyframes(opFrames, ui.KeyframeOptions{NonMotion: true})
	ui.Box().Key(fmt.Sprintf("bot-im-flash-%d", msgID)).Style(
		style.Position(style.Absolute),
		style.Top(0), style.Right(0), style.Bottom(0), style.Left(0),
		style.Radius(tl, tr, br, bl), style.Overflow(style.Clip),
	).PassThrough(true).Children(func() {
		ui.Box().Style(
			style.Position(style.Absolute),
			style.Top(-20), style.Bottom(-20), style.Left(0),
			style.Width(style.Percent(42)),
			ui.GradientFill(ui.LinearGradient{Angle: 90, Stops: stops}),
			ui.LivePose(func() style.Transform {
				return style.Transform{XPercent: xPct.Get(), SkewX: -20}
			}),
			ui.LiveOpacity(func() float32 { return op.Get() }),
		).PassThrough(true)
	})
}

// ==================== 4. BOT IM "正在输入…" TYPING INDICATOR ====================

// botIMTypingDotState computes the pure-2D breathing opacity and gentle vertical
// float for dot idx (0..2) at normalized loop phase in [0, 1).
func botIMTypingDotState(phase float32, idx int) (opacity, offsetY float32) {
	shifted := math.Mod(float64(phase)-float64(idx)*0.22+1.0, 1.0)
	// Smooth raised-cosine pulse occupying the first 60% of the cycle, resting calmly after.
	var pulse float64
	if shifted < 0.60 {
		pulse = 0.5 * (1.0 - math.Cos(2.0*math.Pi*(shifted/0.60)))
	}
	opacity = float32(0.32 + 0.68*pulse)
	offsetY = float32(-2.2 * pulse)
	return opacity, offsetY
}

// renderBotIMTypingIndicator renders the restrained IM-style "正在输入…" / "Typing…"
// bubble with soft 3-dot breathing at the bottom of the Bot IM conversation stream.
// Subscribes reactively to s.streamBusySig() + s.revSig() and emits 0 idle frames
// in headless ui.Tester runs (s.panel == nil).
func (s *Shell) renderBotIMTypingIndicator(withAvatar bool, keyPrefix string) {
	busySig := s.streamBusySig()
	ui.Show(func() bool {
		_ = s.revSig().Get()
		_ = busySig.Get()
		return s.botIMShouldShowTyping()
	}, func() {
		lk := curLook()
		accent := s.consoleAccent()

		started := streamExt(s).turnGlowStart
		if started.IsZero() {
			started = ui.Current().Now()
		}

		renderBubble := func() {
			bg := theme.SurfaceLow
			var bdW float32
			bdCol := style.Transparent
			fontSize := float32(12)
			padV, padH := float32(8), float32(12)
			if withAvatar {
				bg = lk.Tile
				bdW = lk.TileBorderW
				bdCol = lk.TileBorder
				fontSize = 12.5
				padV, padH = 10, 14
			}
			ui.Row().Key(keyPrefix+"-typing-bub").Style(
				style.AlignSelf(style.Start),
				style.Padding(padV, padH), style.Gap(8), style.Align(style.Center),
				style.Radius(6, 18, 18, 18),
				style.Background(bg), style.BorderWidth(bdW), style.BorderColor(bdCol),
				style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 6, Scale: 0.96})),
				style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: 4, Scale: 0.96})),
				ui.Animate(&ui.Transition{
					Pose:         true,
					Opacity:      true,
					Animation:    curve(curveOut, 180),
					ExitDuration: 140 * time.Millisecond,
					ExitEase:     curveOut,
				}),
			).Children(func() {
				ui.Box().Key(keyPrefix+"-typing-dots").Style(
					style.Width(24.5), style.Height(5.5), style.NoShrink(true),
				).Draw(func(p *ui.Painter, r ui.Rect) {
					moving := s.canAnimateShader(p)
					var phase float32
					if moving {
						const period = 1200 * time.Millisecond
						phase = float32(p.Now().Sub(started)%period) / float32(period)
						p.AnimationFrame()
					}
					for i := range 3 {
						op, dy := 0.55+float32(i)*0.15, float32(0)
						if moving {
							op, dy = botIMTypingDotState(phase, i)
						}
						p.Fill(ui.Rect{X: r.X + 9.5*float32(i), Y: r.Y + dy, W: 5.5, H: 5.5}, theme.Ink2.Alpha(op), 2.75)
					}
				})
				s.streamStatusLabel(s.botIMTypingLabel, style.Of(
					style.FontSize(fontSize), style.FontWeight(500), style.SingleLine(true),
				), theme.Ink2).Key(keyPrefix + "-typing-lbl")
			})
		}

		if withAvatar {
			ui.Row().Key(keyPrefix+"-typing-row").Style(
				style.Width(style.Fill), style.Gap(12), style.Align(style.Center),
			).Children(func() {
				ui.Box().Style(
					style.Width(30), style.Height(30), style.Radius(15),
					style.Background(accent.Primary), style.NoShrink(true),
				).Children(func() {
					ui.Icon(iconSpark).Style(style.FontSize(13.5), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
				})
				renderBubble()
			})
			return
		}
		renderBubble()
	})
}
