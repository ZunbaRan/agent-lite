package shell

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentlite/internal/theme"
)

// ==================== ALMA 120FPS NATIVE STREAMING & MOTION ENGINE ====================
//
// Delivers Alma-grade 120Hz liquid smoothness using MyGo's native GPU animation
// and streaming Markdown primitives (zero 22ms goroutine ticker, zero ui.Row
// wrap-jump hacks, zero full-window invalidations during text streaming, and
// zero idle frames/timers when settled):
//   1. Native markdown.Stream(textSig, doneSig, opts) with per-message reactive
//      signals: incremental block parser + single-paragraph RichText shaper +
//      16-level per-word/CJK-ideograph ease-out GPU alpha fade (CatchUp 180ms,
//      Fade 260ms on live desktop windows; AtOnce / Fade -1 in headless tests).
//   2. Velocity-preserving critically-damped spring auto-scroll with automatic
//      yield when the user scrolls upward and re-arm near bottom.
//   3. Staggered Thinking -> Answer handoff: Thinking cue rises in 120ms after
//      the user bubble with GPU breathing shimmer, then collapses height/opacity
//      smoothly (220ms ease-out) as the first reply token arrives.
//   4. 120Hz GPU orbiting ConicGradient perimeter sheen around the composer
//      while active (unmounts cleanly when idle -> 0 idle frames).
//   5. Instant non-blocking stopActiveTurn() that unblocks pending confirm gates
//      in 0ms and aborts the backend asynchronously.

type msgStreamSigs struct {
	text *ui.Signal[string]
	done *ui.Signal[bool]
}

type streamAnimState struct {
	msgSigs map[int]*msgStreamSigs

	busySig   *ui.Signal[int] // 1s elapsed-timer & tool-label signal (zero 22ms ticker)
	busyStop  chan struct{}
	busyOn    bool
	turnStart time.Time
	turnSeq   uint64

	// Shared *markdown.Options cached per theme + live/headless mode.
	streamMdOpts *markdown.Options
	streamMdKey  string

	// Persisted ScrollState so ScrollView NEVER resets to y=0 on rebuild.
	imScrollState   *ui.ScrollState
	imScrollSessID  string
	lastInnerH      float32
	lastMsgCount    int
	lastScrollMaxY  float32
	savedScrollY    float32
	lastObservedY   float32
	restoringScroll bool
	stickToBottom   bool
	forceScroll     bool
}

var (
	streamAnimMu sync.Mutex
	streamAnims  = map[*Shell]*streamAnimState{}
)

func streamExt(s *Shell) *streamAnimState {
	streamAnimMu.Lock()
	st, ok := streamAnims[s]
	streamAnimMu.Unlock()
	if ok {
		return st
	}
	streamAnimMu.Lock()
	defer streamAnimMu.Unlock()
	if st, ok = streamAnims[s]; ok {
		return st
	}
	st = &streamAnimState{
		msgSigs:       map[int]*msgStreamSigs{},
		busySig:       ui.NewSignal(0),
		imScrollState: ui.NewScrollState(),
		stickToBottom: true,
	}
	streamAnims[s] = st
	return st
}

// ensureMsgSigs returns the persistent per-message reactive text/done signals
// for m, creating them if needed and pruning stale entries on long sessions.
func (st *streamAnimState) ensureMsgSigs(m *message) *msgStreamSigs {
	if sigs, ok := st.msgSigs[m.id]; ok && sigs != nil {
		return sigs
	}
	if len(st.msgSigs) > 256 {
		cutoff := m.id - 128
		for id, sig := range st.msgSigs {
			if id < cutoff && (sig == nil || sig.done.Peek()) {
				delete(st.msgSigs, id)
			}
		}
	}
	sigs := &msgStreamSigs{
		text: ui.NewSignal(m.text),
		done: ui.NewSignal(m.done),
	}
	st.msgSigs[m.id] = sigs
	return sigs
}

// imStreamMarkdownOpts returns a shared *markdown.Options configured for Alma's
// liquid per-word/CJK-ideograph fade on live desktop windows, and synchronous
// AtOnce reveal (0 timers / 0 idle frames) in headless ui.Tester runs.
func (s *Shell) imStreamMarkdownOpts() *markdown.Options {
	st := streamExt(s)
	live := s.panel != nil
	key := fmt.Sprintf("%s:%v", theme.Skin(), live)
	if st.streamMdOpts != nil && st.streamMdKey == key {
		return st.streamMdOpts
	}
	opts := s.imMarkdownOpts()
	if live {
		opts.Reveal = &markdown.Reveal{
			Unit:    markdown.ByWord,
			CatchUp: 120 * time.Millisecond,
			Fade:    220 * time.Millisecond,
		}
	} else {
		opts.Reveal = &markdown.Reveal{
			Unit: markdown.AtOnce,
			Fade: -1,
		}
	}
	st.streamMdOpts = opts
	st.streamMdKey = key
	return opts
}

// markStreamUserSend re-arms sticky auto-scroll and forces a smooth glide to
// bottom whenever the user launches a new message.
func (s *Shell) markStreamUserSend() {
	st := streamExt(s)
	st.stickToBottom = true
	st.forceScroll = true
}

// beginStreamTurn initializes turn motion state when a new prompt or autonomous
// turn starts, starting the lightweight 1s elapsed-time ticker on live windows.
func (s *Shell) beginStreamTurn() {
	st := streamExt(s)
	st.turnSeq++
	if s.turnStart.IsZero() {
		st.turnStart = time.Now()
	} else {
		st.turnStart = s.turnStart
	}
	st.stickToBottom = true
	st.forceScroll = true
	st.busySig.Set(st.busySig.Peek() + 1)
	s.ensureBusyTicker()
}

// notifyStreamTextDelta updates ONLY the target message's reactive Signal[string]
// on the main thread so mounted markdown.Stream instances advance natively at
// display refresh rate without triggering any full-window s.invalidate().
func (s *Shell) notifyStreamTextDelta(m *message) {
	if m == nil {
		return
	}
	st := streamExt(s)
	sigs := st.ensureMsgSigs(m)
	wasEmpty := sigs.text.Peek() == ""
	if sigs.text.Peek() != m.text {
		sigs.text.Set(m.text)
	}
	if sigs.done.Peek() != m.done {
		sigs.done.Set(m.done)
	}
	// On the very first text token, collapse the staggered Thinking cue cleanly.
	if wasEmpty && strings.TrimSpace(m.text) != "" {
		st.busySig.Set(st.busySig.Peek() + 1)
	}
	if s.chat.running {
		s.ensureBusyTicker()
	}
}

// syncStreamMsgState synchronizes a message's reactive signals whenever its
// text or done flag transitions (e.g. ToolStart closing a pre-tool bubble).
func (s *Shell) syncStreamMsgState(m *message) {
	if m == nil {
		return
	}
	st := streamExt(s)
	sigs, ok := st.msgSigs[m.id]
	if !ok || sigs == nil {
		return
	}
	if sigs.text.Peek() != m.text {
		sigs.text.Set(m.text)
	}
	if sigs.done.Peek() != m.done {
		sigs.done.Set(m.done)
	}
}

// notifyStreamBusyChange refreshes the busy/tool strip reactively without a
// full-window rebuild when tool activity changes mid-turn.
func (s *Shell) notifyStreamBusyChange() {
	st := streamExt(s)
	st.busySig.Set(st.busySig.Peek() + 1)
	if s.chat.running {
		s.ensureBusyTicker()
	}
}

// notifyStreamTurnDone flushes all active message signals to their final state,
// cancels the 1s busy ticker immediately, and guarantees zero idle animations.
func (s *Shell) notifyStreamTurnDone() {
	st := streamExt(s)
	for _, m := range s.chat.msgs {
		if m.role == roleAgent {
			s.syncStreamMsgState(m)
		}
	}
	st.turnStart = time.Time{}
	s.stopBusyTicker()
	st.busySig.Set(st.busySig.Peek() + 1)
}

// ensureBusyTicker runs a lightweight 1-second timer ONLY while s.chat.running
// on a live desktop window (s.panel != nil) to advance the calm elapsed counter
// ("正在思考… 2s"). Headless tests never spawn any background goroutine.
func (s *Shell) ensureBusyTicker() {
	if s.panel == nil || !s.chat.running {
		return
	}
	st := streamExt(s)
	if st.busyOn {
		return
	}
	stopCh := make(chan struct{})
	st.busyStop = stopCh
	st.busyOn = true
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				if s.quitting {
					return
				}
				keepGoing := make(chan bool, 1)
				s.onMainNoInv(func() {
					cur := streamExt(s)
					if !s.chat.running || cur.busyStop != stopCh {
						if cur.busyStop == stopCh {
							cur.busyOn = false
							cur.busyStop = nil
						}
						keepGoing <- false
						return
					}
					cur.busySig.Set(cur.busySig.Peek() + 1)
					keepGoing <- true
				})
				if !<-keepGoing {
					return
				}
			}
		}
	}()
}

func (s *Shell) stopBusyTicker() {
	st := streamExt(s)
	if st.busyStop != nil {
		close(st.busyStop)
		st.busyStop = nil
	}
	st.busyOn = false
}

// consoleMessageVisible reports whether m should appear in the Console IM chat
// stream. Unlike Mode 1's floating panel (which hides unfinished bubbles behind
// the Lite capsule until TurnDone), Console streams live !m.done agent bubbles
// in real time via markdown.Stream.
func (s *Shell) consoleMessageVisible(m *message) bool {
	if m == nil || m.role == roleStep {
		return false
	}
	if m.role == roleAgent {
		if m.provisional || strings.TrimSpace(m.text) == "" {
			return false
		}
		return true
	}
	return true
}

func (s *Shell) hasVisibleConsoleChatMsgs() bool {
	for _, m := range s.chat.msgs {
		if s.consoleMessageVisible(m) {
			return true
		}
	}
	return false
}

// hasActiveStreamingText reports whether the current turn already has a live
// (unfinished) agent message actively streaming non-empty text.
func (s *Shell) hasActiveStreamingText() bool {
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m.role == roleUser {
			break
		}
		if m.role == roleAgent && !m.done && strings.TrimSpace(m.text) != "" {
			return true
		}
	}
	return false
}

// shouldShowBusyRow reports whether the staggered Thinking/Tool activity strip
// should currently be visible. Once the agent starts streaming answer text with
// no active tool call, the strip smoothly collapses out of the way.
func (s *Shell) shouldShowBusyRow() bool {
	if !s.chat.running {
		return false
	}
	if strings.TrimSpace(s.chat.tool) != "" {
		return true
	}
	return !s.hasActiveStreamingText()
}

// consoleRenderAgentBubbleBody renders completed agent messages with static
// markdown.View and actively streaming messages with MyGo's native
// markdown.Stream bound directly to per-message reactive signals (no ui.Dynamic
// teardown, no ui.Row wrap-jumps, no blinking cursor blob).
// Returns (sigs, revealed) for streaming bubbles so callers can hold hover
// actions until both done && revealed; returns (nil, nil) for completed bubbles.
func (s *Shell) consoleRenderAgentBubbleBody(m *message) (*msgStreamSigs, ui.Reader[bool]) {
	opts := s.imStreamMarkdownOpts()
	if m.done {
		markdown.View(m.text, opts)
		return nil, nil
	}
	st := streamExt(s)
	sigs := st.ensureMsgSigs(m)
	if sigs.text.Peek() != m.text || sigs.done.Peek() != m.done {
		// Pure replacement if a caller mutated m directly without notifyStreamTextDelta.
		sigs = &msgStreamSigs{
			text: ui.NewSignal(m.text),
			done: ui.NewSignal(m.done),
		}
		st.msgSigs[m.id] = sigs
	}
	md := markdown.Stream(sigs.text, sigs.done, opts)
	return sigs, md.Revealed()
}

// friendlyBusyLabel turns technical tool phrases into calm, human-friendly status text.
func (s *Shell) friendlyBusyLabel(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return s.tr("正在思考…", "Thinking…")
	}
	low := strings.ToLower(t)
	switch {
	case strings.Contains(low, "本机命令") || strings.Contains(low, "bash") || strings.Contains(low, "shell"):
		return s.tr("正在查看本地工作区…", "Inspecting local workspace…")
	case strings.Contains(low, "read") || strings.Contains(low, "读取"):
		return s.tr("正在查阅资料…", "Reading context…")
	case strings.Contains(low, "search") || strings.Contains(low, "检索"):
		return s.tr("正在检索相关信息…", "Searching context…")
	default:
		return t
	}
}

// consoleChatBusyRow renders Alma's staggered Thinking/Activity cue with
// subtle GPU breathing shimmer and smooth height+opacity collapse on handoff
// to the streaming answer. Subscribes ONLY to st.busySig (0 full rebuilds).
func (s *Shell) consoleChatBusyRow() {
	st := streamExt(s)
	ui.Show(func() bool {
		_ = st.busySig.Get()
		return s.shouldShowBusyRow()
	}, func() {
		rowEl := ui.Row().Key(fmt.Sprintf("c-chat-busy-%d", st.turnSeq)).Style(
			style.Gap(8), style.Align(style.Center), style.Padding(4, 2), style.Overflow(style.Clip),
			style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 6})),
			style.Exit(style.Opacity(0), style.Height(0)),
			ui.Animate(&ui.Transition{
				Pose:         true,
				Opacity:      true,
				Height:       true,
				Animation:    delayed(curve(curveOut, 220), 120*time.Millisecond),
				ExitDuration: 220 * time.Millisecond,
				ExitEase:     curveOut,
				ExitDelay:    -1,
			}),
		)
		rowEl.Children(func() {
			theme.Mark(4.5, s.panel != nil, ui.Current().Now())
			lblEl := ui.Text(func() string {
				_ = st.busySig.Get()
				if !s.chat.running {
					return ""
				}
				elapsed := 0
				if !st.turnStart.IsZero() {
					elapsed = int(time.Since(st.turnStart).Seconds())
				}
				lbl := s.friendlyBusyLabel(s.chat.tool)
				if elapsed >= 1 {
					lbl = fmt.Sprintf("%s  %ds", lbl, elapsed)
				}
				return lbl
			}).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3))
			if s.panel != nil {
				shimmer := ui.Loop(1600*time.Millisecond, ui.Bounce(ui.EaseInOut))
				lblEl.Style(ui.LiveOpacity(func() float32 {
					return 0.55 + 0.45*shimmer.Get()
				}))
			}
		})
	})
}

// consoleComposerSheen renders Alma's 1.25px GPU-composited orbiting specular
// light beam around the composer's rounded 28px perimeter while a turn is
// running. Unmounts completely when idle (0 idle frames, 0 goroutines).
func (s *Shell) consoleComposerSheen() {
	if !s.chat.running {
		return
	}
	accent := s.consoleAccent()
	isDark := theme.Skin() == theme.SkinDark
	borderW := float32(1.6)
	tailStart, peakAt, fallAt := float32(0.72), float32(0.86), float32(0.94)
	peakAlpha, fallAlpha := float32(0.78), float32(0.28)
	if isDark {
		borderW = 1.25
		tailStart, peakAt, fallAt = 0.76, 0.88, 0.95
		peakAlpha, fallAlpha = 0.55, 0.18
	}
	ring := ui.Box().Key("c-comp-sheen-ring").Style(
		style.Position(style.Absolute),
		style.Top(0), style.Right(0), style.Bottom(0), style.Left(0),
		style.Radius(28), style.BorderWidth(borderW), style.BorderColor(style.Transparent),
		style.Enter(style.Opacity(0)),
		style.Opacity(1),
		ui.Animate(&ui.Transition{Opacity: true, Animation: curve(curveOut, 220)}),
	).PassThrough(true)

	if s.panel != nil {
		angle := ui.Loop(2600*time.Millisecond, ui.Linear)
		ring.Style(style.Dynamic(func() style.Attr {
			a := angle.Get() * 360
			return ui.BorderGradient(ui.ConicGradient{
				Angle: a,
				Stops: []ui.GradientStop{
					{At: 0.00, Color: style.Transparent},
					{At: tailStart, Color: style.Transparent},
					{At: peakAt, Color: accent.Primary.Alpha(peakAlpha)},
					{At: fallAt, Color: accent.Primary.Alpha(fallAlpha)},
					{At: 1.00, Color: style.Transparent},
				},
			})
		}))
	} else {
		// Headless tests: static subtle border highlight (zero ui.Loop frames).
		ring.Style(style.BorderColor(accent.Primary.Alpha(0.35)))
	}
}

// stopActiveTurn unblocks any pending confirmation gates immediately (0ms),
// stops active streaming cleanly, clears running state, and aborts the backend
// asynchronously so clicking the Stop button NEVER freezes the UI.
func (s *Shell) stopActiveTurn() {
	for _, m := range s.chat.msgs {
		if m.confirm != nil && m.confirm.state == confirmPending {
			s.answerConfirm(m.confirm, false)
		}
		if m.role == roleAgent && !m.done {
			m.done = true
		}
	}
	s.console.reviewConfirmID = 0
	s.chat.running = false
	s.chat.tool = ""
	s.notifyStreamTurnDone()
	if b := s.backendForSession(s.sess.activeID); b != nil {
		go func(be interface{ Abort() error }) {
			_ = be.Abort()
		}(b)
	}
	s.consoleToast(s.tr("已停止当前执行", "Stopped current turn"))
	s.invalidate()
}
