package shell

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// ==================== WORKBENCH 120HZ STREAMING & ANTI-JITTER ====================
//
// Scoped strictly to Workbench mode (leaving Muse & Bot IM bubble choreography
// untouched). Ports Agent Lite's 5 native streaming & scroll-stability mechanisms:
//   1. Adaptive inter-burst pacing (wbAdaptivePacer): tracks exponential moving
//      average of network chunk gaps (<= 1s) and locks a constant byte/s pace per
//      burst with whole-word / CJK-ideograph carry accounting, eliminating
//      "fast-spurt -> pause -> fast-spurt" cadence.
//   2. Zero-cut-off TurnDone tail settle: keeps markdown.Stream alive after
//      TurnDone until paced backlog + 300ms GPU word fade reach md.Revealed(),
//      preventing last-frame bright flashes without replaying animations.
//   3. Structural block calm appear (wbCalmBlocksAppear): 500ms curveCalm
//      4px rise + opacity fade on streamed Code, Math, and HTML blocks.
//   4. Live height floor anti-jitter (wbHeightFloor): locks turn MinHeight to
//      its high-water mark (<= 40% viewport slack) during streaming & thinking
//      handoffs, easing down over 240ms once settled.
//   5. Pairs with wbSmoothScroller's 500ms analytical critically-damped spring.

const (
	wbPaceMinCatchUp    = 220 * time.Millisecond // fast-stream catch-up horizon
	wbPaceDoneCatchUp   = 150 * time.Millisecond // post-TurnDone tail drain horizon (never holds up footers/tools)
	wbPaceMaxGap        = time.Second            // ignore pauses >1s (tool execution / deep thinking)
	wbPaceMinRate       = 260.0                  // minimum bytes/s so trickles never crawl
	wbPaceStreamCatchUp = 32 * time.Millisecond  // handoff horizon to markdown.Stream once paced
	wbPaceWordFade      = 280 * time.Millisecond // 16-level cubic ease-out per-word GPU fade
	wbPaceStepInterval  = 16 * time.Millisecond  // timer step interval outside e.frame (monotonic clock)

	wbFloorSlackRatio = 0.40                   // max slack as fraction of viewport height
	wbFloorReleaseDur = 240 * time.Millisecond // post-settle floor release duration
)

type wbAdaptivePacer struct {
	raw         string
	rawDone     bool
	shown       int
	carry       float64
	arrived     time.Time
	gap         time.Duration
	rate        float64
	lastStep    time.Time
	startedAt   time.Time
	doneAt      time.Time
	tailSettled bool
	clockFn     func() time.Time

	pacedText  *ui.Signal[string]
	pacedDone  *ui.Signal[bool]
	wakeSig    *ui.Signal[int]
	settledSig *ui.Signal[bool]
}

func newWbAdaptivePacer(initial string, done bool, now time.Time) *wbAdaptivePacer {
	if now.IsZero() {
		now = time.Now()
	}
	shown := 0
	if done {
		shown = len(initial)
	}
	p := &wbAdaptivePacer{
		raw:         initial,
		rawDone:     done,
		shown:       shown,
		startedAt:   now,
		tailSettled: done,
		pacedText:   ui.NewSignal(initial[:shown]),
		pacedDone:   ui.NewSignal(done),
		wakeSig:     ui.NewSignal(0),
		settledSig:  ui.NewSignal(done),
	}
	if !done && len(initial) > 0 {
		p.arrived = now
		p.rate = max(float64(len(initial))/wbPaceMinCatchUp.Seconds(), wbPaceMinRate)
	}
	if done {
		p.doneAt = now
	}
	return p
}

func (st *streamAnimState) ensureWbPacer(m *message, now time.Time) *wbAdaptivePacer {
	if st.wbPacers == nil {
		st.wbPacers = map[int]*wbAdaptivePacer{}
	}
	if p, ok := st.wbPacers[m.id]; ok && p != nil {
		return p
	}
	if len(st.wbPacers) > 128 {
		cutoff := m.id - 64
		for id, old := range st.wbPacers {
			if id < cutoff && (old == nil || old.tailSettled) {
				delete(st.wbPacers, id)
			}
		}
	}
	p := newWbAdaptivePacer(m.text, m.done, now)
	st.wbPacers[m.id] = p
	return p
}

// Ingest records newly arrived source text or completion state and locks a
// constant reveal rate across the expected inter-burst interval.
func (p *wbAdaptivePacer) Ingest(src string, done bool, now time.Time) {
	if p == nil {
		return
	}
	if p.clockFn != nil {
		if cn := p.clockFn(); !cn.IsZero() {
			now = cn
		}
	}
	if now.IsZero() {
		now = time.Now()
	}
	if p.shown < 0 {
		p.shown = 0
	}
	// If source was rewritten non-monotonically (e.g. post-chips dedupe), snap cleanly.
	if p.shown > len(src) || !strings.HasPrefix(src, p.raw[:p.shown]) {
		p.raw = src
		p.rawDone = done
		p.shown = len(src)
		p.carry = 0
		p.rate = 0
		if p.pacedText.Peek() != src {
			p.pacedText.Set(src)
		}
		if done {
			if p.doneAt.IsZero() {
				p.doneAt = now
			}
			if !p.pacedDone.Peek() {
				p.pacedDone.Set(true)
			}
		}
		return
	}

	grew := len(src) > len(p.raw)
	burst := !done && grew
	p.raw = src
	p.rawDone = done

	if burst {
		if !p.arrived.IsZero() {
			if g := now.Sub(p.arrived); g > 0 && g <= wbPaceMaxGap {
				if p.gap == 0 {
					p.gap = g
				} else {
					p.gap = (p.gap*2 + g) / 3
				}
			}
		}
		p.arrived = now
		over := wbPaceMinCatchUp
		if p.gap > over {
			over = min(p.gap, wbPaceMaxGap)
		}
		backlog := len(src) - p.shown
		p.rate = float64(backlog) / over.Seconds()
		if over == wbPaceMinCatchUp {
			p.rate = max(p.rate, wbPaceMinRate)
		}
	} else if grew && p.rate <= 0 {
		p.rate = max(float64(len(src)-p.shown)/wbPaceMinCatchUp.Seconds(), wbPaceMinRate)
	}

	if done {
		if p.doneAt.IsZero() {
			p.doneAt = now
		}
		if p.shown >= len(src) {
			if !p.pacedDone.Peek() {
				p.pacedDone.Set(true)
			}
		} else {
			tailRate := max(float64(len(src)-p.shown)/wbPaceDoneCatchUp.Seconds(), 320.0)
			if tailRate > p.rate {
				p.rate = tailRate
			}
		}
	}

	if (grew || done) && p.shown < len(src) {
		p.wakeSig.Set(p.wakeSig.Peek() + 1)
	}
}

// Step advances the pacer by one display frame at timestamp now, snapping to
// word / CJK-ideograph boundaries and debiting the full snapped byte width.
func (p *wbAdaptivePacer) Step(now time.Time) (advanced bool, more bool) {
	if p == nil {
		return false, false
	}
	target := len(p.raw)
	if p.shown >= target {
		p.lastStep = now
		if p.rawDone && !p.pacedDone.Peek() {
			p.pacedDone.Set(true)
		}
		return false, false
	}
	dt := now.Sub(p.lastStep)
	if p.lastStep.IsZero() || dt <= 0 || dt > 100*time.Millisecond {
		dt = 16 * time.Millisecond
	}
	if p.lastStep.IsZero() || now.After(p.lastStep) {
		p.lastStep = now
	}

	rate := p.rate
	if rate <= 0 {
		over := wbPaceMinCatchUp
		if p.rawDone {
			over = wbPaceDoneCatchUp
		} else if p.gap > over {
			over = min(p.gap, wbPaceMaxGap)
		}
		rate = max(float64(target-p.shown)/over.Seconds(), wbPaceMinRate)
		p.rate = rate
	}

	p.carry += rate * dt.Seconds()
	n := int(p.carry)
	if n <= 0 {
		return false, true
	}
	next := min(p.shown+n, target)
	next = wbSnapWordEnd(p.raw, next, target)
	// Charge the full word emitted so short multi-byte words never outrun rate.
	p.carry -= float64(max(next-p.shown, n))
	if next > p.shown {
		p.shown = next
		p.pacedText.Set(p.raw[:p.shown])
		advanced = true
	}
	if p.shown >= target {
		p.carry = min(p.carry, 0)
		if p.rawDone && !p.pacedDone.Peek() {
			p.pacedDone.Set(true)
		}
	}
	return advanced, p.shown < target
}

func wbRuneStandsAlone(r rune) bool {
	if r < 0x2E80 {
		return false
	}
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) ||
		(r >= 0x3000 && r <= 0x303F) ||
		(r >= 0xFF00 && r <= 0xFFEF)
}

// wbSnapWordEnd moves byte offset i forward to the end of the word (including
// trailing spaces/newline) or single CJK ideograph/kana it lands inside.
func wbSnapWordEnd(src string, i, target int) int {
	if i < 0 {
		i = 0
	}
	if i >= target {
		return target
	}
	at := i
	for i > 0 && i < len(src) && !utf8.RuneStart(src[i]) {
		i--
	}
	for i < target && src[i] != ' ' && src[i] != '\n' {
		r, sz := utf8.DecodeRuneInString(src[i:])
		if sz <= 0 {
			break
		}
		if wbRuneStandsAlone(r) {
			if i <= at {
				i += sz
			}
			break
		}
		i += sz
	}
	i = min(i, target)
	for i < target && (src[i] == ' ' || src[i] == '\n') {
		i++
	}
	for i < target && !utf8.RuneStart(src[i]) {
		i++
	}
	return i
}

// wbCalmBlocksAppear wraps Workbench's live streamed structural blocks
// (CodeBlock, display Math, HTML) in Agent Lite's 500ms curveCalm 4px rise + fade.
// Paragraphs, blockquotes, lists, and headings avoid vertical shifts so reading
// lines stay anchored.
func wbCalmBlocksAppear(opts *markdown.Options) {
	if opts == nil {
		return
	}
	wrap := func(key string, inner func()) {
		ui.Column().Key(key).Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 4})),
			ui.Animate(&ui.Transition{
				Pose:      true,
				Opacity:   true,
				Animation: ui.Animation{Duration: blockAppearDur, Ease: curveCalm},
			}),
		).Children(inner)
	}
	prevCode := opts.CodeBlock
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		wrap("wbc-blk-code", func() {
			if prevCode != nil {
				prevCode(b)
			} else {
				markdown.DefaultCodeBlock(b)
			}
		})
	}
	if prevMath := opts.Math; prevMath != nil {
		opts.Math = func(tex string) {
			wrap("wbc-blk-math", func() { prevMath(tex) })
		}
	}
	if prevHTML := opts.HTML; prevHTML != nil {
		opts.HTML = func(raw string) {
			wrap("wbc-blk-html", func() { prevHTML(raw) })
		}
	}
}

func wbPacedStreamReveal() *markdown.Reveal {
	return &markdown.Reveal{
		Unit:    markdown.ByWord,
		CatchUp: wbPaceStreamCatchUp,
		Fade:    wbPaceWordFade,
	}
}

// wbRenderLivePacedAgentBody renders a live Workbench assistant message using
// wbAdaptivePacer + markdown.Stream, keeping the Stream tree mounted across
// TurnDone until the final word completes its 300ms fade (zero tail cut-off).
func (s *Shell) wbRenderLivePacedAgentBody(m *message) (*msgStreamSigs, ui.Reader[bool]) {
	st := streamExt(s)
	p := st.wbPacers[m.id]

	// Historical messages (or previously settled turns after a later view rebuild)
	// render directly via static markdown.View for instant height restore.
	if m.done && (p == nil || p.tailSettled) {
		staticOpts := s.markdownOptsForMessage(s.activeSessID(), m, s.wbMarkdownOpts())
		marked := s.highlightedAgentText(m)
		markdown.View(marked, s.highlightedMarkdownOpts(m, marked, staticOpts))
		return nil, nil
	}

	c := ui.Current()
	clockNow := time.Now
	if s.panel == nil {
		clockNow = c.Now
	}
	now := clockNow()
	if now.IsZero() {
		now = time.Now()
	}
	needDeferredSync := false
	if p == nil {
		p = st.ensureWbPacer(m, now)
		p.clockFn = clockNow
	} else {
		p.clockFn = clockNow
		// Never write signals inside a component body: notifyStreamTextDelta and
		// syncStreamMsgState already ingest ahead of render; only defer-sync on
		// a timer if a caller mutated m directly without the stream hooks.
		if p.raw != m.text || p.rawDone != m.done {
			needDeferredSync = true
		}
	}
	sigs := st.ensureMsgSigs(m)

	opts := s.markdownOptsForMessage(s.activeSessID(), m, s.wbMarkdownOpts())
	opts.Reveal = wbPacedStreamReveal()
	wbCalmBlocksAppear(opts)

	// Drive p.Step via c.After (engine timers execute outside e.frame with a
	// strictly monotonic clock) instead of ui.OnFrame. On macOS, waitDisplay
	// replays deferred CVDisplayLink frames using the older request timestamp;
	// mutating markdown.Stream signals inside e.frame exposes negative dt to
	// mygo's revealState.step and panics with negative slice index in snap.
	var (
		cancelStep func()
		stepping   bool
		disposed   bool
	)
	stopStep := func() {
		disposed = true
		if cancelStep != nil {
			cancelStep()
			cancelStep = nil
		}
		stepping = false
	}
	var armStep func(delay time.Duration)
	armStep = func(delay time.Duration) {
		if disposed || stepping {
			return
		}
		stepping = true
		cancelStep = c.After(delay, func() {
			stepping = false
			cancelStep = nil
			if disposed {
				return
			}
			fn := clockNow()
			if fn.IsZero() {
				fn = time.Now()
			}
			if needDeferredSync {
				needDeferredSync = false
				p.Ingest(m.text, m.done, fn)
			}
			_, more := p.Step(fn)
			if more || p.shown < len(p.raw) || (p.rawDone && !p.pacedDone.Peek()) {
				armStep(wbPaceStepInterval)
			}
		})
	}
	ui.OnCleanup(stopStep)
	if needDeferredSync {
		armStep(0)
	} else if p.shown < len(p.raw) || (p.rawDone && !p.pacedDone.Peek()) {
		armStep(wbPaceStepInterval)
	}
	ui.Watch(p.wakeSig.Get, func(_, _ int) {
		if p.shown < len(p.raw) || (p.rawDone && !p.pacedDone.Peek()) {
			armStep(wbPaceStepInterval)
		}
	})

	md := markdown.Stream(p.pacedText, p.pacedDone, opts)
	revealed := md.Revealed()
	checkSettled := func() {
		if !p.tailSettled && p.pacedDone.Peek() && revealed.Get() {
			p.tailSettled = true
			if !p.settledSig.Peek() {
				p.settledSig.Set(true)
			}
		}
	}
	ui.Watch(func() [2]bool {
		return [2]bool{p.pacedDone.Get(), revealed.Get()}
	}, func(pair, _ [2]bool) {
		if !p.tailSettled && pair[0] && pair[1] {
			p.tailSettled = true
			if !p.settledSig.Peek() {
				p.settledSig.Set(true)
			}
		}
	})
	_ = checkSettled
	return sigs, p.settledSig
}

// wbTurnTailSettledSig returns a reactive boolean reader that is true once m's
// backend turn AND any live Workbench tail fade have completely settled.
func (s *Shell) wbTurnTailSettledSig(m *message) func() bool {
	if m == nil {
		return func() bool { return true }
	}
	if s.panel == nil || s.reduceMotion() {
		done := m.done
		return func() bool { return done }
	}
	st := streamExt(s)
	if p := st.wbPacers[m.id]; p != nil {
		return p.settledSig.Get
	}
	done := m.done
	return func() bool { return done }
}

// wbHasActiveTailReveal reports whether any recent Workbench message is still
// draining its post-TurnDone paced words or 300ms tail fade.
func (s *Shell) wbHasActiveTailReveal() bool {
	if s == nil || s.panel == nil {
		return false
	}
	st := streamExt(s)
	now := time.Now()
	for _, p := range st.wbPacers {
		if p == nil || p.tailSettled {
			continue
		}
		if !p.doneAt.IsZero() && now.Sub(p.doneAt) < 1500*time.Millisecond {
			return true
		}
		if !p.rawDone && now.Sub(p.startedAt) < 10*time.Minute {
			return true
		}
	}
	return false
}

// ==================== WORKBENCH LIVE HEIGHT FLOOR (w5Floor) ====================

type wbHeightFloor struct {
	highWater float32
	lastSeen  float32
	live      bool
	relStart  time.Time
	relFrom   float32
	minHSig   *ui.Signal[float32]
}

func (st *streamAnimState) ensureWbFloor(msgID int) *wbHeightFloor {
	if st.wbFloors == nil {
		st.wbFloors = map[int]*wbHeightFloor{}
	}
	if fl, ok := st.wbFloors[msgID]; ok && fl != nil {
		return fl
	}
	if len(st.wbFloors) > 64 {
		cutoff := msgID - 32
		for id, old := range st.wbFloors {
			if id < cutoff && (old == nil || (!old.live && old.relStart.IsZero())) {
				delete(st.wbFloors, id)
			}
		}
	}
	fl := &wbHeightFloor{minHSig: ui.NewSignal(float32(0))}
	st.wbFloors[msgID] = fl
	return fl
}

// wbAttachLiveHeightFloor holds outer's MinHeight at content's high-water mark
// (capped at 40% viewport slack) while the Workbench turn streams or tail-fades,
// then releases smoothly over 240ms ease-out once settled (0 idle frames).
func (s *Shell) wbAttachLiveHeightFloor(msgID int, activeFn func() bool, outer, content ui.Element, svSz ui.Reader[ui.Size]) {
	if s == nil || s.panel == nil || s.reduceMotion() || msgID <= 0 {
		return
	}
	st := streamExt(s)
	fl := st.wbFloors[msgID]
	if fl == nil && !activeFn() {
		return
	}
	fl = st.ensureWbFloor(msgID)

	outer.Style(style.Dynamic(func() style.Attr {
		if h := fl.minHSig.Get(); h > 0.5 {
			return style.MinHeight(h)
		}
		return style.Of()
	}))

	relLoop := ui.OnFrame(func(f ui.Frame) bool {
		if fl.relStart.IsZero() {
			return false
		}
		el := time.Since(fl.relStart)
		if el >= wbFloorReleaseDur {
			fl.relStart = time.Time{}
			fl.highWater = 0
			if fl.minHSig.Peek() != 0 {
				fl.minHSig.Set(0)
			}
			return false
		}
		t := float32(el) / float32(wbFloorReleaseDur)
		next := fl.relFrom * (1 - wbEaseOutCubic(t))
		if next < 0.5 {
			fl.relStart = time.Time{}
			fl.highWater = 0
			fl.minHSig.Set(0)
			return false
		}
		fl.minHSig.Set(next)
		return true
	})
	if fl.relStart.IsZero() {
		relLoop.Stop()
	}

	cSz := content.Size()
	type floorSample struct {
		h      float32
		vpH    float32
		active bool
	}
	ui.Watch(func() floorSample {
		vp := float32(0)
		if svSz != nil {
			vp = svSz.Get().Height
		} else if c := safeCurrentUIContext(); c != nil {
			vp = c.Size().Get().Height
		}
		return floorSample{
			h:      cSz.Get().Height,
			vpH:    vp,
			active: activeFn(),
		}
	}, func(smp, _ floorSample) {
		if smp.active {
			fl.live = true
			fl.relStart = time.Time{}
			relLoop.Stop()
			if smp.h > 0 {
				fl.lastSeen = smp.h
				if smp.h > fl.highWater {
					fl.highWater = smp.h
				} else if smp.vpH > 0 {
					if slack := float32(wbFloorSlackRatio) * smp.vpH; fl.highWater-smp.h > slack {
						fl.highWater = smp.h + slack
					}
				}
				if fl.minHSig.Peek() != fl.highWater {
					fl.minHSig.Set(fl.highWater)
				}
			}
			return
		}
		if fl.live {
			fl.live = false
			// Immediate drop if content shrank on the settle frame (e.g. folded steps).
			if fl.highWater <= 0.5 || smp.h < fl.lastSeen-0.5 {
				fl.highWater = 0
				fl.relStart = time.Time{}
				if fl.minHSig.Peek() != 0 {
					fl.minHSig.Set(0)
				}
				return
			}
			fl.lastSeen = smp.h
			fl.relFrom = fl.highWater
			fl.relStart = time.Now()
			relLoop.Start()
		} else if !fl.relStart.IsZero() && smp.h < fl.lastSeen-0.5 {
			fl.highWater = 0
			fl.relStart = time.Time{}
			relLoop.Stop()
			if fl.minHSig.Peek() != 0 {
				fl.minHSig.Set(0)
			}
		}
	})
}
