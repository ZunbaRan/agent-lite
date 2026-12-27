package shell

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// Alma micro-UX gems (Wave 3B), ported from Alma's desktop-native ux*.go:
// small behaviours that make the chat forgiving. Each is a few lines of
// state and a pure rule, so the rule is tested without a window.
//
//   - reader-owned scroll: the first upward wheel releases the follow, and
//     only the very end re-engages it; what arrived below is counted;
//   - Esc stops the turn, and the Send that takes Stop's place ignores
//     clicks for a moment (ux1);
//   - one paste attaches once (cmp_paste_once);
//   - typing or pasting with the focus in the chat goes to the composer
//     (ux13);
//   - a deleted session leaves at once and comes back with Undo (ux7);
//   - toasts stack at the top centre and swipe away (m1_toast_swipe);
//   - the elapsed clock does not jitter (ux9);
//   - the sidebar's foot tells what is left of the plan quotas at a glance.

type uxGemsState struct {
	// Stop → Send morph guard.
	stopAt        time.Time // a manual Stop still in flight
	guardUntil    time.Time // Send ignores pointer clicks until then
	guardHeadless bool      // a test arms the guard without windows

	// Duplicate paste guard.
	paste pasteMark

	// The composer takes the focus with the caret at its end on the next build.
	caretEnd bool

	// Undoable session deletes.
	deletes []*undoGroup

	// Top-centre toast stack.
	toasts   []*calmToast
	toastSeq int
	toastRev *ui.Signal[int]

	// What arrived below while the reader was away from the end, per chat view.
	imUnseen, wbUnseen unseenTracker

	// A clicked worklog header held in place while its steps fold.
	wlPin     worklogPin
	wlPinLoop *ui.FrameLoop

	// Off-screen stream coalescing.
	quietDue  bool
	quietMsgs map[int]*message
}

var (
	uxGemsMu  sync.Mutex
	uxGemsExt = map[*Shell]*uxGemsState{}
)

func uxGems(s *Shell) *uxGemsState {
	uxGemsMu.Lock()
	defer uxGemsMu.Unlock()
	st := uxGemsExt[s]
	if st == nil {
		st = &uxGemsState{toastRev: ui.NewSignal(0), quietMsgs: map[int]*message{}}
		uxGemsExt[s] = st
	}
	return st
}

// gemNow is the gems' clock (a test sets it).
var gemNow = time.Now

// ==================== 1. READER-OWNED SCROLL ====================

const (
	readerWheelUp   = -0.5 // a wheel delta further up than this releases the follow
	readerEndWithin = 0.5  // the follow re-engages only this close to the end
)

// readerWheelReleases reports whether a wheel delta takes the scroll from
// the stream: any upward move at all. The reader owns the scroll from the
// first notch, not after 56px of fighting the follow.
func readerWheelReleases(dy float32) bool { return dy < readerWheelUp }

// readerAtEnd reports whether the scroll rests at the end, where the
// follow re-engages once the wheel is released: within half a pixel, so
// stopping near the bottom to read the last lines does not re-arm it.
func readerAtEnd(y, maxY float32) bool { return maxY-y <= readerEndWithin }

// unseenTracker counts the agent messages that arrived below the fold
// since the reader left the end of a chat.
type unseenTracker struct {
	away    bool
	afterID int // the last message when the reader left
}

// sync notes whether the chat follows its end. Leaving it remembers the
// last message there; coming back forgets it.
func (u *unseenTracker) sync(following bool, msgs []*message) {
	if following {
		u.away = false
		return
	}
	if u.away {
		return
	}
	u.away, u.afterID = true, 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil {
			u.afterID = msgs[i].id
			break
		}
	}
}

// count is how many agent messages came after the reader left.
func (u *unseenTracker) count(msgs []*message) int {
	if !u.away {
		return 0
	}
	n := 0
	for _, m := range msgs {
		if m != nil && m.id > u.afterID && m.role == roleAgent && strings.TrimSpace(m.text) != "" {
			n++
		}
	}
	return n
}

// ==================== 2. STOP, CLICK-SAFE ====================

const (
	stopGuardManual  = 500 * time.Millisecond // after a Stop pressed: a double-click on Stop can't send the draft
	stopGuardNatural = 350 * time.Millisecond // after a turn ended by itself: a click already on its way to Stop
	stopPatience     = 10 * time.Second       // how long a pressed Stop counts as the reason a turn ended
)

// gemNoteManualStop records a Stop pressed (the button or Esc).
func (s *Shell) gemNoteManualStop() {
	st := uxGems(s)
	now := gemNow()
	st.stopAt = now
	st.guardUntil = now.Add(stopGuardManual)
}

// gemNoteTurnEnded records a turn's end: the Send button that takes
// Stop's place ignores pointer clicks for a moment after it, longer when
// the reader stopped it. Enter in the composer is never guarded.
func (s *Shell) gemNoteTurnEnded() {
	st := uxGems(s)
	now := gemNow()
	d := stopGuardNatural
	if !st.stopAt.IsZero() && now.Sub(st.stopAt) < stopPatience {
		d = stopGuardManual
	}
	st.stopAt = time.Time{}
	if until := now.Add(d); until.After(st.guardUntil) {
		st.guardUntil = until
	}
}

// gemSendGuarded reports whether a pointer click on Send falls inside the
// Stop → Send morph's guard and must be ignored.
func (s *Shell) gemSendGuarded() bool {
	st := uxGems(s)
	// Without windows nothing morphs under a pointer, and a test's click
	// follows a turn's end in the same instant: only a test of the guard
	// itself arms it (guardHeadless).
	if st.guardUntil.IsZero() || (s.panel == nil && !st.guardHeadless) {
		return false
	}
	if gemNow().Before(st.guardUntil) {
		return true
	}
	st.guardUntil = time.Time{}
	return false
}

// gemEscStop is the Escape chain's last link: with nothing else to close,
// Esc stops the open chat's turn. It reports whether it did.
func (s *Shell) gemEscStop() bool {
	if !s.chat.running {
		return false
	}
	s.stopActiveTurn()
	return true
}

// ==================== 3. ONE PASTE ATTACHES ONCE ====================

// pasteWindow is shorter than two deliberate presses of ⌘V. On macOS one
// ⌘V can reach a composer twice: the Edit menu's Paste, sent to the
// focused field, and the redirect of a paste with no field focused.
const pasteWindow = 400 * time.Millisecond

type pasteMark struct {
	key string
	sum [sha256.Size]byte
	at  time.Time
}

// gemPasteAgain reports whether pasting data into the composer of key
// repeats the paste just taken, and otherwise records this one.
func (s *Shell) gemPasteAgain(key string, data []byte) bool {
	st := uxGems(s)
	// Without windows there is no Edit menu to paste twice, and a test
	// pastes the same bytes again at once on purpose.
	if s.panel == nil && !st.guardHeadless {
		return false
	}
	now, sum := gemNow(), sha256.Sum256(data)
	last := st.paste
	if !last.at.IsZero() && last.key == key && last.sum == sum && now.Sub(last.at) >= 0 && now.Sub(last.at) < pasteWindow {
		return true
	}
	st.paste = pasteMark{key: key, sum: sum, at: now}
	return false
}

// ==================== 4. TYPE ANYWHERE, PASTE ANYWHERE ====================

// gemComposerOpen reports whether the Console shows a chat whose composer
// can take redirected typing: the chat view, with nothing modal over it.
func (s *Shell) gemComposerOpen() bool {
	if s.console.view != cViewChat {
		return false
	}
	if s.anyCreationModalOpen() { // typing belongs to the open dialog
		return false
	}
	wbE := wbExt(s)
	return !(s.console.hubMenuOpen || s.console.addMenuOpen || s.console.wbDetailsOpen ||
		s.console.feedOpen || s.console.newWBOpen || s.botCreateOpen() || s.botInspectorOpen() ||
		s.console.attachMenuOpen || s.console.reviewConfirmID != 0 || s.console.renamingSessID != "" ||
		iaExt(s).modelPopOpen || wbE.modelPopOpen || wbE.ctxPickerOpen || wbE.slashPopOpen ||
		wbE.rewindModalOpen || wbE.scriptModalOpen || s.explore.open)
}

// gemFocusComposer gives the open chat's composer the focus, the caret
// after its text, on the next build.
func (s *Shell) gemFocusComposer() {
	uxGems(s).caretEnd = true
	if s.isWorkbenchSessionActive() {
		s.console.wbCompFocused = true
		if s.console.wbFocusSig != nil {
			s.console.wbFocusSig.Set(true)
		}
	} else {
		s.console.imCompFocused = true
		if s.console.imFocusSig != nil {
			s.console.imFocusSig.Set(true)
		}
	}
}

// gemTakeCaretEnd reports, once, that the composer being built takes the
// caret at its end.
func (s *Shell) gemTakeCaretEnd() bool {
	st := uxGems(s)
	was := st.caretEnd
	st.caretEnd = false
	return was
}

// gemRedirectTyping sends text typed with the focus in the chat (a click
// into the messages took it from the composer) to the composer, which
// takes the focus with the caret after it. It reports whether it did.
func (s *Shell) gemRedirectTyping(text string) bool {
	if text == "" || !s.gemComposerOpen() {
		return false
	}
	sig := s.strSig("console:input", &s.console.inputDraft)
	next := sig.Peek() + text
	sig.Set(next)
	s.console.inputDraft = next
	s.stashConsoleDraft(s.consoleDraftSessionID(), next)
	s.gemFocusComposer()
	s.invalidate()
	return true
}

// gemRedirectPaste is ⌘V with no field focused: files and images attach
// as they do in the field, text goes to the composer, and either way the
// composer takes the focus.
func (s *Shell) gemRedirectPaste() bool {
	if !s.gemComposerOpen() {
		return false
	}
	if s.TryPasteComposerAttachment() {
		s.gemFocusComposer()
		s.invalidate()
		return true
	}
	return s.gemRedirectTyping(clipboardReadText())
}

// keyTyped is the character a key types on its own or with Shift, for the
// type-anywhere redirect: letters, digits, space and the plain
// punctuation. Anything with ⌘, ⌃ or ⌥ is a shortcut, not typing.
func keyTyped(ev ui.KeyEvent) string {
	if ev.Mods&^ui.Shift != 0 {
		return ""
	}
	shift := ev.Mods&ui.Shift != 0
	switch {
	case ev.Key >= ui.KeyA && ev.Key <= ui.KeyZ:
		r := rune('a' + (ev.Key - ui.KeyA))
		if shift {
			r -= 'a' - 'A'
		}
		return string(r)
	case ev.Key >= ui.Key0 && ev.Key <= ui.Key9 && !shift:
		return string(rune('0' + (ev.Key - ui.Key0)))
	}
	if shift {
		return ""
	}
	switch ev.Key {
	case ui.KeySpace:
		return " "
	case ui.KeyMinus:
		return "-"
	case ui.KeyEqual:
		return "="
	case ui.KeyComma:
		return ","
	case ui.KeyPeriod:
		return "."
	case ui.KeySlash:
		return "/"
	case ui.KeySemicolon:
		return ";"
	case ui.KeyQuote:
		return "'"
	}
	return ""
}

// gemStrayKey takes a key no field took: typing goes to the composer, ⌘V
// pastes into it. It reports whether the key was taken.
func (s *Shell) gemStrayKey(ev ui.KeyEvent) bool {
	if ev.Mods == ui.Cmd && ev.Key == ui.KeyV {
		return s.gemRedirectPaste()
	}
	if t := keyTyped(ev); t != "" && !ev.Repeat {
		// A leading space scrolls the chat, as it always did.
		if t == " " && strings.TrimSpace(s.console.inputDraft) == "" {
			return false
		}
		return s.gemRedirectTyping(t)
	}
	return false
}

// runeLen is the caret position after text.
func runeLen(text string) int { return utf8.RuneCountInString(text) }

// ==================== 5. THE ELAPSED CLOCK ====================

// fmtElapsed reads a span the way a clock does: 45s, 3m 05s, 1h 02m. The
// seconds are padded, and the label is set in tabular figures, so it does
// not jitter while it ticks.
func fmtElapsed(d time.Duration) string {
	sec := max(0, int64(d/time.Second))
	switch m := sec / 60; {
	case m == 0:
		return fmt.Sprintf("%ds", sec)
	case m < 60:
		return fmt.Sprintf("%dm %02ds", m, sec%60)
	default:
		return fmt.Sprintf("%dh %02dm", m/60, m%60)
	}
}

// ==================== 6. DELETE NOW, UNDO AFTER ====================

const (
	undoBurst    = 600 * time.Millisecond  // deletes this close share one toast and one Undo
	undoLifetime = 5600 * time.Millisecond // a little longer than a toast's, to reach Undo
	toastLife    = 2600 * time.Millisecond
	toastMax     = 3 // toasts shown at once; older ones wait behind
)

// undoGroup is one burst of deleted sessions behind one toast.
type undoGroup struct {
	ids     []string
	current string // the open session among them, reopened on Undo
	at      time.Time
	toast   *calmToast
	done    bool
}

// gemSessionGone reports whether a session is deleted and waiting for its
// Undo to pass: it is out of every list, but nothing of it is torn down yet.
func (s *Shell) gemSessionGone(id string) bool {
	for _, g := range uxGems(s).deletes {
		if !g.done && slices.Contains(g.ids, id) {
			return true
		}
	}
	return false
}

// softDeleteSession takes a session out of the sidebar at once and tears
// it down only when its toast has gone: until then Undo brings it back,
// as Gmail's does. No confirm dialog asks first: a slip is taken back,
// not prevented. commit does the real delete.
func (s *Shell) softDeleteSession(id, title string, commit func(id string)) {
	if id == "" || id == mainSessionID || s.gemSessionGone(id) {
		return
	}
	st := uxGems(s)
	now := gemNow()
	wasCurrent := s.sess.activeID == id
	var g *undoGroup
	if n := len(st.deletes); n > 0 {
		if last := st.deletes[n-1]; !last.done && now.Sub(last.at) < undoBurst && last.toast != nil && !last.toast.gone {
			g = last
		}
	}
	if g == nil {
		g = &undoGroup{}
		st.deletes = append(st.deletes, g)
		grp := g
		g.toast = s.pushCalmToast("", s.tr("撤销", "Undo"), func() { s.undoDelete(grp) }, func() { s.commitDelete(grp, commit) }, undoLifetime)
	}
	g.at = now
	g.ids = append(g.ids, id)
	if wasCurrent {
		g.current = id
	}
	g.toast.msg = undoToastLabel(s.isZH(), len(g.ids), title)
	g.toast.until = now.Add(undoLifetime)
	s.armCalmToast(g.toast, undoLifetime)
	if wasCurrent {
		s.switchSession(mainSessionID)
	}
	s.bumpCalmToasts()
	s.invalidate()
}

// undoToastLabel is the Undo toast's text: the one session by name, or
// how many a burst deleted.
func undoToastLabel(zh bool, n int, title string) string {
	title = strings.TrimSpace(title)
	switch {
	case n > 1 && zh:
		return fmt.Sprintf("已删除 %d 个会话", n)
	case n > 1:
		return fmt.Sprintf("%d sessions deleted", n)
	case title != "" && zh:
		return fmt.Sprintf("已删除「%s」", truncateRunes(title, 18, "…"))
	case title != "":
		return fmt.Sprintf("Deleted %q", truncateRunes(title, 24, "…"))
	case zh:
		return "已删除会话"
	}
	return "Session deleted"
}

// undoDelete brings a burst's sessions back, and the open one into view.
func (s *Shell) undoDelete(g *undoGroup) {
	if g == nil || g.done {
		return
	}
	g.done = true
	s.dropDelete(g)
	if g.current != "" && s.sessionByID(g.current) != nil {
		s.switchSession(g.current)
	}
	s.invalidate()
}

// commitDelete tears a burst's sessions down for good.
func (s *Shell) commitDelete(g *undoGroup, commit func(id string)) {
	if g == nil || g.done {
		return
	}
	g.done = true
	s.dropDelete(g)
	for _, id := range g.ids {
		commit(id)
	}
	s.invalidate()
}

func (s *Shell) dropDelete(g *undoGroup) {
	st := uxGems(s)
	if i := slices.Index(st.deletes, g); i >= 0 {
		st.deletes = slices.Delete(st.deletes, i, i+1)
	}
}

// ==================== 7. TOASTS: TOP CENTRE, STACKED, SWIPED AWAY ====================

// calmToast is one toast of the Console's stack.
type calmToast struct {
	id       int
	msg      string
	action   string // "Undo"; empty for a plain notice
	onAction func()
	onGone   func() // runs once when it leaves without its action
	until    time.Time
	gen      int
	gone     bool
	offY     *ui.Signal[float32] // the swipe's travel
	drag     toastSwipe
}

// Sonner's swipe at top-center: up follows the pointer, down is damped.
const (
	swipeThreshold = 45   // px of upward travel that dismisses
	swipeVelocity  = 0.11 // px per ms that dismisses, however short
)

type toastSwipe struct {
	down   bool
	at     time.Time
	startY float32
}

// swipeDamp is sonner's getDampening: a pull the wrong way gives less and
// less.
func swipeDamp(d float32) float32 {
	if d < 0 {
		return d / (1.5 - d/20)
	}
	return d / (1.5 + d/20)
}

// swipeAmount is a toast's travel for the pointer's dy: up as is, down
// damped.
func swipeAmount(dy float32) float32 {
	if dy < 0 {
		return dy
	}
	return swipeDamp(dy)
}

// swipeDismisses reports whether a released swipe of amount px (negative:
// up) held for d dismisses the toast: 45px up, or faster than .11px/ms.
func swipeDismisses(amount float32, d time.Duration) bool {
	if amount >= 0 {
		return false
	}
	if -amount >= swipeThreshold {
		return true
	}
	ms := float32(d) / float32(time.Millisecond)
	return ms > 0 && -amount/ms > swipeVelocity
}

func (s *Shell) bumpCalmToasts() {
	st := uxGems(s)
	st.toastRev.Set(st.toastRev.Peek() + 1)
}

// pushCalmToast adds a toast to the stack. It leaves after life, on a
// swipe or a click; onGone then runs once, unless its action did.
func (s *Shell) pushCalmToast(msg, action string, onAction, onGone func(), life time.Duration) *calmToast {
	st := uxGems(s)
	st.toastSeq++
	t := &calmToast{
		id: st.toastSeq, msg: msg, action: action, onAction: onAction, onGone: onGone,
		until: gemNow().Add(life), offY: ui.NewSignal[float32](0),
	}
	st.toasts = append(st.toasts, t)
	s.armCalmToast(t, life)
	s.bumpCalmToasts()
	return t
}

// noteCalmToast puts a plain notice on the stack. The same notice twice
// in a row is one toast, shown longer; the stack keeps a few at most.
func (s *Shell) noteCalmToast(msg string) {
	st := uxGems(s)
	if n := len(st.toasts); n > 0 {
		if last := st.toasts[n-1]; last.action == "" && last.msg == msg {
			last.until = gemNow().Add(toastLife)
			s.armCalmToast(last, toastLife)
			s.bumpCalmToasts()
			return
		}
	}
	s.pushCalmToast(msg, "", nil, nil, toastLife)
	// Older plain notices make room; one with an action (Undo) stays its time.
	for plain := 0; ; {
		drop := -1
		plain = 0
		for i, t := range st.toasts {
			if t.action == "" {
				if drop < 0 {
					drop = i
				}
				plain++
			}
		}
		if plain <= toastMax || drop < 0 {
			break
		}
		s.dismissCalmToast(st.toasts[drop], false)
	}
}

// armCalmToast (re)starts a toast's lifetime. Headless there is no timer:
// a test ends it by hand (dismissCalmToast).
func (s *Shell) armCalmToast(t *calmToast, life time.Duration) {
	t.gen++
	gen := t.gen
	if s.panel == nil {
		return
	}
	time.AfterFunc(life+50*time.Millisecond, func() {
		if s.quitting {
			return
		}
		s.onMainNoInv(func() {
			if t.gen == gen && !t.gone {
				s.dismissCalmToast(t, false)
			}
		})
	})
}

// dismissCalmToast takes a toast off the stack; acted says its action ran,
// so its onGone does not.
func (s *Shell) dismissCalmToast(t *calmToast, acted bool) {
	if t == nil || t.gone {
		return
	}
	t.gone = true
	st := uxGems(s)
	if i := slices.Index(st.toasts, t); i >= 0 {
		st.toasts = slices.Delete(st.toasts, i, i+1)
	}
	if s.panel != nil && s.console.toastMsg == t.msg {
		s.console.toastMsg = ""
		if s.console.toastSig != nil {
			s.console.toastSig.Set("")
		}
	}
	if !acted && t.onGone != nil {
		t.onGone()
	}
	s.bumpCalmToasts()
}

// calmToastStack draws the Console's toasts: top centre, newest on top,
// each a compact pill edged by its border (flat in light mode), swiped up
// to dismiss.
func (s *Shell) calmToastStack() {
	st := uxGems(s)
	ui.Dynamic(func() {
		_ = st.toastRev.Get()
		_ = s.themeSig().Get()
		if len(st.toasts) == 0 {
			return
		}
		shown := st.toasts
		if len(shown) > toastMax {
			shown = shown[len(shown)-toastMax:]
		}
		ui.Column().Key("c-toast-wrap").Style(
			style.Position(style.Absolute), style.Top(14), style.Left(0), style.Right(0),
			style.Align(style.Center), style.Gap(6), style.ZIndex(70),
		).PassThrough(true).Children(func() {
			for i := len(shown) - 1; i >= 0; i-- {
				s.calmToastPill(shown[i])
			}
		})
	})
}

func (s *Shell) calmToastPill(t *calmToast) {
	pill := ui.Row().Key(fmt.Sprintf("c-toast-%d", t.id)).Style(
		style.Padding(8, 14), style.Radius(999), style.Gap(10), style.Align(style.Center),
		style.MaxWidth(520),
		style.Background(theme.InvBg),
		style.BorderWidth(1), style.BorderColor(theme.InvFg.Alpha(0.10)),
		style.Shadow(theme.TipShadow),
		style.Cursor(style.CursorPointer),
		style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: -10, Scale: 0.97})),
		style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: -14})),
		style.Dynamic(func() style.Attr {
			y := t.offY.Get()
			op := float32(1)
			if y < 0 {
				op = max(0.25, 1+y/90)
			}
			return style.Of(style.Pose(style.Transform{Y: y}), style.Opacity(op))
		}),
		ui.Animate(&ui.Transition{
			Opacity: true, Pose: true,
			Animation:    ui.Animation{Duration: menuEnterDur, Ease: curveCalm},
			ExitDuration: 200 * time.Millisecond,
		}),
	)
	pill.Children(func() {
		ui.Text(t.msg).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.InvFg), style.SingleLine(true), style.MinWidth(0)).TooltipTruncated()
		if t.action != "" {
			ui.Box().Key("act").Style(
				style.Padding(2, 9), style.Radius(999), style.NoShrink(true),
				style.Background(theme.InvFg.Alpha(0.14)), style.Hover(style.Background(theme.InvFg.Alpha(0.22))),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(t.action).Children(func() {
				ui.Text(t.action).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.InvFg), style.SingleLine(true))
			}).OnClick(func() {
				s.dismissCalmToast(t, true)
				if t.onAction != nil {
					t.onAction()
				}
			})
		}
	})
	pill.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				t.drag = toastSwipe{down: true, at: gemNow(), startY: ev.Window.Y}
			}
		case ui.PointerMove:
			if t.drag.down {
				t.offY.Set(swipeAmount(ev.Window.Y - t.drag.startY))
			}
		case ui.PointerRelease, ui.PointerCancel:
			if !t.drag.down {
				return
			}
			amount, held := t.offY.Peek(), gemNow().Sub(t.drag.at)
			t.drag.down = false
			if ev.Kind == ui.PointerRelease && swipeDismisses(amount, held) {
				s.dismissCalmToast(t, false)
				return
			}
			t.offY.Set(0)
		}
	})
	if t.action == "" {
		pill.OnClick(func() { s.dismissCalmToast(t, false) })
		// Without windows no timer takes a notice away: it must not sit over
		// the controls under it for the rest of a test.
		if s.panel == nil {
			pill.IgnoreInput(true)
		}
	}
}

// ==================== 8. THE SIDEBAR FOOT'S QUOTA GLANCE ====================

// quotaGlanceItem is one plan window as the glance shows it.
type quotaGlanceItem struct {
	Provider  string // "Claude", "Antigravity · Work"
	Window    string // "5h", "Weekly"
	Remaining int    // percent left, 0-100
}

// quotaGlance reads what is left of the signed-in plans' quota windows:
// the Claude subscription's and each connected Antigravity account's. It
// is what the settings pages already fetched; it asks nothing itself.
func quotaGlance(st Settings) []quotaGlanceItem {
	var out []quotaGlanceItem
	add := func(provider string, buckets []ProviderQuotaBucket) {
		for _, b := range buckets {
			label := strings.TrimSpace(b.Label)
			if label == "" {
				continue
			}
			out = append(out, quotaGlanceItem{Provider: provider, Window: label, Remaining: max(0, min(100, b.RemainingPct))})
		}
	}
	if cs := st.ClaudeSubscription; cs.State == "connected" || len(cs.Quota) > 0 {
		add("Claude", cs.Quota)
	}
	for _, acc := range st.AntigravityACP.Accounts {
		if acc.State != "" && acc.State != "connected" {
			continue
		}
		name := "Antigravity"
		if l := strings.TrimSpace(acc.Label); l != "" && !acc.IsGlobal {
			name += " · " + l
		}
		switch {
		case len(acc.Quota) > 0:
			add(name, acc.Quota)
		case acc.QuotaPct > 0:
			out = append(out, quotaGlanceItem{Provider: name, Window: "", Remaining: min(100, acc.QuotaPct)})
		}
	}
	return out
}

// renderQuotaGlance draws the compact remaining-quota strip at the
// sidebar's foot: one quiet line a window, its name, a hairline meter and
// what is left in tabular figures. Monochrome until a window runs low
// (15% or less), the only place it takes a hue. Nothing shows when no
// plan reports a quota.
func (s *Shell) renderQuotaGlance() {
	items := quotaGlance(s.settings.get())
	if len(items) == 0 {
		return
	}
	if len(items) > 4 {
		items = items[:4]
	}
	ui.Column().Key("c-sr-quota").Style(
		style.Padding(6, 10, 4, 10), style.Gap(4), style.NoShrink(true),
	).Label(s.tr("剩余额度", "Remaining quota")).Children(func() {
		for i, it := range items {
			name := it.Provider
			if it.Window != "" {
				name += " " + it.Window
			}
			fill := theme.Ink3
			if it.Remaining <= 15 {
				fill = theme.TomatoD
			}
			ui.Row().Key(i).Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(name).Style(
					style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true),
					style.Grow(1), style.MinWidth(0),
				).TooltipTruncated()
				ui.Box().Style(
					style.Width(44), style.Height(3), style.Radius(2), style.NoShrink(true),
					style.Background(theme.RowHover()),
				).Children(func() {
					ui.Box().Style(
						style.Width(44*float32(it.Remaining)/100), style.Height(3), style.Radius(2),
						style.Background(fill),
					)
				})
				ui.Text(fmt.Sprintf("%d%%", it.Remaining)).Style(
					style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(theme.Ink2),
					style.Width(30), style.TextAlign(style.End), style.SingleLine(true), style.NoShrink(true),
				)
			})
		}
	})
}

// ==================== 9. OFF-SCREEN STREAMS DRAW NOTHING ====================

// streamOnScreen reports whether the active chat's reply is in a window
// that is showing. A delta for a chat no window shows is kept and reaches
// its views at most every sfQuietEvery: each one set a signal a mounted
// markdown.Stream re-parsed for, in a window nobody sees. Headless there
// is no window to be hidden: every delta applies.
func (s *Shell) streamOnScreen() bool {
	if s.panel == nil {
		return true
	}
	if s.console.win != nil && s.console.win.IsVisible() && !s.console.win.IsMinimized() {
		return true
	}
	if s.panel.IsVisible() {
		return true
	}
	if s.lite.win != nil && s.lite.win.IsVisible() {
		return true
	}
	return false
}

// gemQuietDelta keeps a delta for a chat out of sight and flushes what is
// kept, once, after sfQuietEvery.
func (s *Shell) gemQuietDelta(m *message) {
	st := uxGems(s)
	st.quietMsgs[m.id] = m
	if st.quietDue {
		return
	}
	st.quietDue = true
	time.AfterFunc(sfQuietEvery, func() {
		if s.quitting {
			return
		}
		s.onMainNoInv(s.gemFlushQuiet)
	})
}

// gemFlushQuiet brings the kept deltas' messages up to date.
func (s *Shell) gemFlushQuiet() {
	st := uxGems(s)
	st.quietDue = false
	for id, m := range st.quietMsgs {
		delete(st.quietMsgs, id)
		s.syncStreamMsgState(m)
	}
	ext := streamExt(s)
	ext.busySig.Set(ext.busySig.Peek() + 1)
}

// ==================== 10. THE WORKLOG HEADER STAYS UNDER THE POINTER ====================

// worklogPinDur is how long a clicked worklog header keeps its place on
// screen while its steps fold or unfold under it.
const worklogPinDur = 600 * time.Millisecond

// worklogPin holds a worklog header where it was clicked: the steps
// opening above the fold would otherwise push it away from the pointer,
// and folding them would pull the reply up under it.
type worklogPin struct {
	el     ui.Element
	target float32 // the header's Y in the window when it was clicked
	until  time.Time
	active bool
}

// worklogPinCorrection is how far the scroll must move to bring a header
// at curY back to target: nothing within a pixel, so a settled layout
// asks for no scroll.
func worklogPinCorrection(curY, target float32) float32 {
	if d := curY - target; d > 1 || d < -1 {
		return d
	}
	return 0
}

// start pins el where it is now.
func (p *worklogPin) start(el ui.Element, now time.Time) {
	*p = worklogPin{el: el, target: el.Bounds().Y, until: now.Add(worklogPinDur), active: true}
}

// cancel ends the pin: the reader's wheel owns the scroll.
func (p *worklogPin) cancel() { p.active = false }

// step holds the header for one frame: it returns the scroll position
// that keeps it in place, and whether the pin goes on.
func (p *worklogPin) step(now time.Time, y, maxY float32) (nextY float32, apply, keepGoing bool) {
	if !p.active || !now.Before(p.until) || !p.el.Valid() {
		p.active = false
		return y, false, false
	}
	d := worklogPinCorrection(p.el.Bounds().Y, p.target)
	if d == 0 {
		return y, false, true
	}
	return max(0, min(maxY, y+d)), true, true
}

// gemMountWorklogPin starts the frame loop that holds a pinned worklog
// header, for the workbench chat scrolling with st. It runs only while a
// pin is active (600ms after a click), and only with windows.
func (s *Shell) gemMountWorklogPin(st *ui.ScrollState) {
	g := uxGems(s)
	if s.panel == nil || st == nil {
		g.wlPinLoop = nil
		return
	}
	g.wlPinLoop = ui.OnFrame(func(ui.Frame) bool {
		y, maxY := st.Y(), st.MaxY()
		nextY, apply, keepGoing := g.wlPin.step(gemNow(), y, maxY)
		if apply {
			st.ScrollTo(0, nextY)
		}
		return keepGoing
	})
	if !g.wlPin.active {
		g.wlPinLoop.Stop()
	}
}

// gemPinWorklog pins a worklog header where it is for worklogPinDur, as
// it is clicked.
func (s *Shell) gemPinWorklog(header ui.Element) {
	g := uxGems(s)
	if s.panel == nil || g.wlPinLoop == nil {
		return
	}
	g.wlPin.start(header, gemNow())
	g.wlPinLoop.Start()
}

// ==================== 11. AN ERROR IS ONE CALM LINE, ITS RAW TEXT A CLICK AWAY ====================

// uxErrorHeadlineCap is the longest an error's headline runs.
const uxErrorHeadlineCap = 120

// uxSplitError turns a raw tool, provider or transport error into a calm
// one-line headline and the raw text for Details. When raw is already one
// short line, detail is "": there is nothing more to disclose, and no
// toggle is drawn. Ported from Alma (MIT), ux_principles.go.
func uxSplitError(raw string) (headline, detail string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	// A provider's error message inside embedded JSON.
	if idx := strings.IndexByte(s, '{'); idx >= 0 {
		if parsed := uxExtractJSONError(s[idx:]); parsed != "" {
			prefix := strings.TrimSpace(strings.TrimRight(s[:idx], ":- "))
			h := parsed
			if known := uxKnownErrorHeadline(prefix + " " + parsed); known != "" {
				h = known
			}
			if h != s {
				return uxTruncateHeadline(h), s
			}
		}
	}
	// Well-known transport and HTTP failures.
	if friendly := uxKnownErrorHeadline(s); friendly != "" && friendly != s {
		return friendly, s
	}
	// Several lines, or one long one: the first clean line is the headline.
	if nl := strings.IndexAny(s, "\r\n"); nl >= 0 {
		first := strings.TrimSpace(s[:nl])
		if first == "" {
			for _, line := range strings.Split(s, "\n") {
				if t := strings.TrimSpace(line); t != "" {
					first = t
					break
				}
			}
		}
		return uxTruncateHeadline(first), s
	}
	if utf8.RuneCountInString(s) > uxErrorHeadlineCap {
		return uxTruncateHeadline(s), s
	}
	return s, ""
}

func uxExtractJSONError(chunk string) string {
	var top map[string]any
	if json.Unmarshal([]byte(chunk), &top) != nil {
		return ""
	}
	str := func(v any) string {
		t, _ := v.(string)
		return strings.TrimSpace(t)
	}
	if errObj, ok := top["error"].(map[string]any); ok {
		if msg := str(errObj["message"]); msg != "" {
			return msg
		}
		if typ := str(errObj["type"]); typ != "" {
			return typ
		}
	}
	if msg := str(top["message"]); msg != "" {
		return msg
	}
	return str(top["error"])
}

func uxKnownErrorHeadline(s string) string {
	lo := strings.ToLower(s)
	has := func(subs ...string) bool {
		for _, sub := range subs {
			if strings.Contains(lo, sub) {
				return true
			}
		}
		return false
	}
	switch {
	case has("rate_limit", "rate limit", "status 429", "http 429"):
		return "Rate limit reached — try again in a moment."
	case has("overloaded", "status 529", "http 529"):
		return "The model provider is temporarily overloaded."
	case has("invalid_api_key", "invalid x-api-key", "unauthorized", "status 401", "http 401"):
		return "Authentication failed — check your API key."
	case has("context_length_exceeded", "maximum context length", "prompt is too long"):
		return "Conversation exceeded the model's context limit."
	case has("context deadline exceeded", "timed out", "timeout"):
		return "The request timed out before the server answered."
	case has("connection refused", "econnrefused"):
		return "Could not reach the server (connection refused)."
	case has("502 bad gateway", "503 service unavailable", "504 gateway"):
		return "The upstream provider is temporarily unavailable."
	}
	return ""
}

func uxTruncateHeadline(s string) string {
	s = strings.TrimSpace(s)
	if nl := strings.IndexAny(s, "\r\n"); nl >= 0 {
		s = strings.TrimSpace(s[:nl])
	}
	r := []rune(s)
	if len(r) <= uxErrorHeadlineCap {
		return s
	}
	return strings.TrimSpace(string(r[:uxErrorHeadlineCap-1])) + "…"
}
