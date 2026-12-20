package shell

import (
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ==================== APPLE MESSAGES A-TIER SPRING BUBBLE SCROLL ====================
//
// 1:1 native Go/MyGo implementation of the validated v3 iMessage direct
// scroll-delta inertia physics (Preset A: Apple Messages Native):
//
//   - Direct instantaneous inertia: ONLY injects lag on frames where scrollY
//     actually moved (0.1 < |scrollDelta| <= 240). When hitting top/bottom or
//     stopping (scrollDelta == 0), ZERO new lag is injected and all gaps relax
//     monotonically toward 0 — guaranteed zero boundary burst / explosion.
//   - Leading-edge anchor:
//       * Scrolling DOWN (lastDir > 0): top visible bubble stays pinned (0),
//         trailing bubbles below carry positive offset (+s) and glide UPWARD
//         into crisp alignment on stop/boundary.
//       * Scrolling UP (lastDir < 0): bottom visible bubble stays pinned (0),
//         trailing bubbles above carry negative offset (-s) and glide DOWNWARD
//         into crisp alignment on stop/boundary.
//   - Frame-rate independence: 2 sub-steps per frame keep 60Hz and 120Hz
//     ProMotion trajectories numerically identical.
//   - Zero rebuilds, zero idle CPU: binds pure paint-time ui.LivePose on outer
//     message row wrappers (layered cleanly outside inner Bot IM sticker/jelly
//     poses, ΔrevSig == 0), wakes ui.OnFrame only on genuine user scroll deltas,
//     and stops automatically the frame all gaps settle (0 idle frames; 0 frames
//     / 0 timers in headless tests where s.panel == nil).
//   - Strictly scoped to Bot & Muse conversations (Floating Chat + Board IM Chat
//     + Multi-Bot Group Rooms) and NEVER enabled in Workbench.

type imSpringScrollConfig struct {
	Lag              float64 // per-pair inertia lag factor (A-tier: 0.09)
	MaxGap           float64 // max extra gap per adjacent pair in DIPs (A-tier: 20.0)
	Stiffness        float64 // spring stiffness pulling gap back to 0 (A-tier: 210.0)
	Damping          float64 // near-critical damping for crisp settle (A-tier: 28.0)
	CompressionFloor float64 // lower clamp preventing bubble overlap (A-tier: -3.0)
	MaxFrameDelta    float64 // single-frame teleport guard in DIPs (A-tier: 240.0)
	SubSteps         int     // integration sub-steps per frame (2)
	SettleEpsPos     float64 // position settle threshold in DIPs (0.05)
	SettleEpsVel     float64 // velocity settle threshold in DIPs/s (0.5)
}

// defaultIMSpringScrollConfig returns the user-approved Preset A
// ("苹果短信原生" / Apple Messages Native) physical parameters.
func defaultIMSpringScrollConfig() imSpringScrollConfig {
	return imSpringScrollConfig{
		Lag:              0.09,
		MaxGap:           20.0,
		Stiffness:        210.0,
		Damping:          28.0,
		CompressionFloor: -3.0,
		MaxFrameDelta:    240.0,
		SubSteps:         2,
		SettleEpsPos:     0.05,
		SettleEpsVel:     0.5,
	}
}

type imSpringGap struct {
	s float64 // extra spacing between row[k] and row[k+1]
	v float64 // velocity of gap s (DIPs/s)
}

// imSpringScrollEngine is the pure, deterministic spring-bubble physics core.
type imSpringScrollEngine struct {
	cfg           imSpringScrollConfig
	gaps          []imSpringGap
	offsets       []float64
	lastScrollY   float64
	hasLastScroll bool
	lastDir       int // +1 scrolling down, -1 scrolling up
	active        bool
}

func newIMSpringScrollEngine(cfg imSpringScrollConfig) *imSpringScrollEngine {
	if cfg.SubSteps < 1 {
		cfg.SubSteps = 2
	}
	if cfg.SettleEpsPos <= 0 {
		cfg.SettleEpsPos = 0.05
	}
	if cfg.SettleEpsVel <= 0 {
		cfg.SettleEpsVel = 0.5
	}
	return &imSpringScrollEngine{
		cfg:     cfg,
		lastDir: 1,
	}
}

// Reset zeroes all gap displacements, velocities, and offsets and anchors
// lastScrollY to scrollY so session switches, message clears, and programmatic
// jumps never inject fake displacement deltas.
func (e *imSpringScrollEngine) Reset(scrollY float64) {
	for i := range e.gaps {
		e.gaps[i] = imSpringGap{}
	}
	for i := range e.offsets {
		e.offsets[i] = 0
	}
	e.lastScrollY = scrollY
	e.hasLastScroll = true
	e.active = false
}

// SyncScrollY updates the reference scroll position without resetting any
// already-relaxing springs and without injecting new lag.
func (e *imSpringScrollEngine) SyncScrollY(scrollY float64) {
	e.lastScrollY = scrollY
	e.hasLastScroll = true
}

// SetRowCount resizes internal gap and offset buffers to match rowCount.
func (e *imSpringScrollEngine) SetRowCount(rowCount int) {
	if rowCount <= 1 {
		e.gaps = e.gaps[:0]
		if rowCount == 1 {
			if cap(e.offsets) >= 1 {
				e.offsets = e.offsets[:1]
				e.offsets[0] = 0
			} else {
				e.offsets = []float64{0}
			}
		} else {
			e.offsets = e.offsets[:0]
		}
		e.active = false
		return
	}
	wantGaps := rowCount - 1
	if len(e.gaps) < wantGaps {
		oldLen := len(e.gaps)
		if cap(e.gaps) >= wantGaps {
			e.gaps = e.gaps[:wantGaps]
			for i := oldLen; i < wantGaps; i++ {
				e.gaps[i] = imSpringGap{}
			}
		} else {
			next := make([]imSpringGap, wantGaps)
			copy(next, e.gaps)
			e.gaps = next
		}
	} else if len(e.gaps) > wantGaps {
		e.gaps = e.gaps[:wantGaps]
	}
	if len(e.offsets) != rowCount {
		if cap(e.offsets) >= rowCount {
			e.offsets = e.offsets[:rowCount]
		} else {
			e.offsets = make([]float64, rowCount)
		}
	}
}

func imClamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// Step advances the spring bubble simulation by dt seconds for curScrollY with
// visible bubble index range [firstVis .. lastVis], injecting inertia on
// genuine scroll deltas. Returns whether the spring is still active and the
// peak positive gap across all pairs.
func (e *imSpringScrollEngine) Step(dt float64, curScrollY float64, rowCount int, firstVis, lastVis int) (active bool, peakGap float64) {
	return e.StepWithOptions(dt, curScrollY, rowCount, firstVis, lastVis, true)
}

// StepWithOptions is identical to Step except allowInject can suppress new lag
// injection (e.g., during programmatic ScrollTo glides) while letting any
// existing spring displacement continue relaxing monotonically to 0.
func (e *imSpringScrollEngine) StepWithOptions(dt float64, curScrollY float64, rowCount int, firstVis, lastVis int, allowInject bool) (active bool, peakGap float64) {
	e.SetRowCount(rowCount)
	if rowCount <= 1 {
		e.lastScrollY = curScrollY
		e.hasLastScroll = true
		e.active = false
		return false, 0
	}

	dt = math.Min(0.05, math.Max(0.001, dt))

	var scrollDelta float64
	if !e.hasLastScroll {
		e.lastScrollY = curScrollY
		e.hasLastScroll = true
	} else {
		scrollDelta = curScrollY - e.lastScrollY
		e.lastScrollY = curScrollY
	}

	// Single-frame teleport guard: ignore sudden huge jumps (> 240px).
	if !allowInject || math.Abs(scrollDelta) > e.cfg.MaxFrameDelta {
		scrollDelta = 0
	}

	// Track leading-edge direction while actively moving.
	if math.Abs(scrollDelta) > 0.2 {
		if scrollDelta > 0 {
			e.lastDir = 1
		} else {
			e.lastDir = -1
		}
	}
	if e.lastDir == 0 {
		e.lastDir = 1
	}

	if firstVis < 0 {
		firstVis = 0
	}
	if firstVis >= rowCount {
		firstVis = rowCount - 1
	}
	if lastVis < firstVis {
		lastVis = firstVis
	}
	if lastVis >= rowCount {
		lastVis = rowCount - 1
	}

	// Inject instantaneous inertia ONLY while scrollY actually moved this frame.
	// Once at top/bottom boundary or stopped (scrollDelta == 0), ZERO new lag
	// is injected — existing stretch immediately relaxes monotonically to 0.
	absDelta := math.Abs(scrollDelta)
	if e.cfg.Lag > 0 && e.cfg.MaxGap > 0 && absDelta > 0.1 {
		visSpan := float64(max(1, lastVis-firstVis))
		for k := range e.gaps {
			var progress float64
			if e.lastDir > 0 {
				progress = imClamp01(float64(k-firstVis+1) / visSpan)
			} else {
				progress = imClamp01(float64(lastVis-k) / visSpan)
			}
			inject := absDelta * e.cfg.Lag * (0.55 + 0.75*progress)
			headroom := math.Max(0, 1.0-e.gaps[k].s/e.cfg.MaxGap)
			e.gaps[k].s = math.Min(e.cfg.MaxGap, e.gaps[k].s+inject*headroom)
		}
	}

	// Pure spring relaxation toward 0 with 2 sub-steps per frame.
	subSteps := e.cfg.SubSteps
	if subSteps < 1 {
		subSteps = 2
	}
	subDt := dt / float64(subSteps)
	anyActive := false
	for k := range e.gaps {
		g := &e.gaps[k]
		if e.cfg.MaxGap <= 0 {
			g.s = 0
			g.v = 0
			continue
		}
		for range subSteps {
			acc := -e.cfg.Stiffness*g.s - e.cfg.Damping*g.v
			g.v += acc * subDt
			g.s += g.v * subDt
		}
		if g.s < e.cfg.CompressionFloor {
			g.s = e.cfg.CompressionFloor
			if g.v < 0 {
				g.v = 0
			}
		}
		if math.Abs(g.s) < e.cfg.SettleEpsPos && math.Abs(g.v) < e.cfg.SettleEpsVel {
			g.s = 0
			g.v = 0
		} else {
			anyActive = true
		}
		if g.s > peakGap {
			peakGap = g.s
		}
	}

	// Compute directional cumulative offsets anchored at the LEADING edge of
	// the visible viewport:
	//   - Scrolling DOWN (lastDir > 0): top visible bubble stays pinned (0);
	//     trailing bubbles below carry positive offset (+s) and glide UPWARD.
	//   - Scrolling UP (lastDir < 0): bottom visible bubble stays pinned (0);
	//     trailing bubbles above carry negative offset (-s) and glide DOWNWARD.
	for i := range e.offsets {
		e.offsets[i] = 0
	}
	if e.lastDir > 0 {
		anchor := firstVis
		for i := anchor + 1; i < rowCount; i++ {
			e.offsets[i] = e.offsets[i-1] + e.gaps[i-1].s
		}
		for i := anchor - 1; i >= 0; i-- {
			e.offsets[i] = e.offsets[i+1] - e.gaps[i].s
		}
	} else {
		anchor := lastVis
		for i := anchor - 1; i >= 0; i-- {
			e.offsets[i] = e.offsets[i+1] - e.gaps[i].s
		}
		for i := anchor + 1; i < rowCount; i++ {
			e.offsets[i] = e.offsets[i-1] + e.gaps[i-1].s
		}
	}

	e.active = anyActive
	return anyActive, peakGap
}

func (e *imSpringScrollEngine) Offsets() []float64 { return e.offsets }
func (e *imSpringScrollEngine) Gaps() []imSpringGap { return e.gaps }
func (e *imSpringScrollEngine) Active() bool       { return e.active }
func (e *imSpringScrollEngine) LastDir() int       { return e.lastDir }
func (e *imSpringScrollEngine) LastScrollY() float64 {
	return e.lastScrollY
}

// ==================== MYGO LIVE-POSE BINDING CONTROLLER ====================

type imSpringRow struct {
	el  ui.Element
	sig *ui.Signal[style.Transform]
	y   float32
}

// imSpringScrollController persists across ui.Dynamic rebuilds for a single
// Bot / Muse conversation ScrollView (Floating Chat or Board IM Chat).
type imSpringScrollController struct {
	engine      *imSpringScrollEngine
	activeMount *imSpringScrollMount
}

func newIMSpringScrollController() *imSpringScrollController {
	return &imSpringScrollController{
		engine: newIMSpringScrollEngine(defaultIMSpringScrollConfig()),
	}
}

// Reset zeroes all spring gaps and immediately flattens any mounted row poses
// while stopping any active FrameLoop. Safe to call from session switches,
// message clears, user sends, or programmatic scroll jumps.
func (c *imSpringScrollController) Reset(scrollY float64) {
	if c == nil {
		return
	}
	c.engine.Reset(scrollY)
	if m := c.activeMount; m != nil {
		m.zeroAllRows()
		if m.loop != nil && m.loop.Running() {
			m.loop.Stop()
		}
	}
}

// SyncScrollY updates the engine's reference scrollY without injecting lag or
// cancelling an already-relaxing settle.
func (c *imSpringScrollController) SyncScrollY(scrollY float64) {
	if c == nil {
		return
	}
	c.engine.SyncScrollY(scrollY)
}

// Running reports whether the currently mounted FrameLoop is actively ticking.
func (c *imSpringScrollController) Running() bool {
	if c == nil || c.activeMount == nil || c.activeMount.loop == nil {
		return false
	}
	return c.activeMount.loop.Running()
}

// BeginMount creates a per-render mount collector for message row wrappers.
// When enabled is false (e.g., Workbench or nil controller), returns nil and
// WrapRow becomes a transparent pass-through with zero wrapper elements.
func (c *imSpringScrollController) BeginMount(enabled bool) *imSpringScrollMount {
	if c == nil || !enabled {
		return nil
	}
	return &imSpringScrollMount{
		ctrl: c,
	}
}

// imSpringScrollMount collects the outer row wrappers rendered inside a single
// ScrollView build and drives their paint-time ui.LivePose Translate(0, y) on
// live windows without ever triggering layout, restyle, or revSig rebuilds.
type imSpringScrollMount struct {
	ctrl *imSpringScrollController
	rows []imSpringRow
	loop *ui.FrameLoop
}

// WrapRow wraps one message row in a full-width outer Column carrying a
// dedicated paint-time ui.LivePose signal, layered cleanly outside inner bubble
// sticker/jelly arrival transforms so the two motions compose without conflict.
func (m *imSpringScrollMount) WrapRow(key string, render func()) {
	if m == nil {
		render()
		return
	}
	sig := ui.NewSignal(style.Transform{})
	wrap := ui.Column().Key(key).Style(
		style.Width(style.Fill),
		ui.LivePose(sig),
	)
	wrap.Children(render)
	m.rows = append(m.rows, imSpringRow{
		el:  wrap,
		sig: sig,
	})
}

func (m *imSpringScrollMount) zeroAllRows() {
	if m == nil {
		return
	}
	for i := range m.rows {
		if m.rows[i].y != 0 {
			m.rows[i].y = 0
			if m.rows[i].el.Valid() {
				m.rows[i].sig.Set(style.Transform{})
			}
		}
	}
}

func (m *imSpringScrollMount) visibleRange(sv ui.Element) (firstVis, lastVis int) {
	n := len(m.rows)
	if n == 0 {
		return 0, 0
	}
	firstVis = 0
	lastVis = n - 1
	if !sv.Valid() {
		return firstVis, lastVis
	}
	vp := sv.LayoutBounds()
	if vp.H <= 0 {
		return firstVis, lastVis
	}
	vpTop := vp.Y
	vpBottom := vp.Y + vp.H
	for i := 0; i < n; i++ {
		if !m.rows[i].el.Valid() {
			continue
		}
		r := m.rows[i].el.LayoutBounds()
		if r.H <= 0 && r.Y == 0 {
			continue
		}
		if r.Y+r.H >= vpTop-40 {
			firstVis = i
			break
		}
	}
	for i := n - 1; i >= 0; i-- {
		if !m.rows[i].el.Valid() {
			continue
		}
		r := m.rows[i].el.LayoutBounds()
		if r.H <= 0 && r.Y == 0 {
			continue
		}
		if r.Y <= vpBottom+40 {
			lastVis = i
			break
		}
	}
	if firstVis > lastVis {
		firstVis = lastVis
	}
	return firstVis, lastVis
}

func (m *imSpringScrollMount) applyOffsets(active bool, firstVis, lastVis int) {
	offsets := m.ctrl.engine.Offsets()
	n := min(len(m.rows), len(offsets))
	const rowMargin = 6
	winLo := max(0, firstVis-rowMargin)
	winHi := min(n-1, lastVis+rowMargin)

	for i := 0; i < n; i++ {
		var targetY float32
		if active && i >= winLo && i <= winHi {
			v := offsets[i]
			if math.Abs(v) >= 0.01 {
				targetY = float32(math.Round(v*100) / 100)
			}
		}
		if targetY != m.rows[i].y {
			m.rows[i].y = targetY
			if m.rows[i].el.Valid() {
				m.rows[i].sig.Set(style.Transform{Y: targetY})
			}
		}
	}
}

func peekScrollY(st *ui.ScrollState) float64 {
	if st == nil {
		return 0
	}
	return float64(ui.Untrack(st.Y))
}

func peekScrolling(st *ui.ScrollState) bool {
	if st == nil {
		return false
	}
	return ui.Untrack(st.Scrolling)
}

// Attach connects this mounted row list to sv and scrollState.
// When live is false (headless tests with s.panel == nil, or Reduce Motion),
// zero FrameLoops and zero timers are registered.
func (m *imSpringScrollMount) Attach(sv ui.Element, scrollState *ui.ScrollState, isRestoring func() bool, live bool) {
	if m == nil || m.ctrl == nil || scrollState == nil {
		return
	}
	ctrl := m.ctrl
	ctrl.activeMount = m
	ui.OnCleanup(func() {
		if ctrl.activeMount == m {
			ctrl.activeMount = nil
		}
	})

	ctrl.engine.SetRowCount(len(m.rows))
	curY0 := peekScrollY(scrollState)
	if !live || len(m.rows) <= 1 {
		ctrl.engine.SyncScrollY(curY0)
		return
	}
	if (isRestoring != nil && isRestoring()) || !ctrl.engine.hasLastScroll {
		ctrl.engine.SyncScrollY(curY0)
	}

	loop := ui.OnFrame(func(f ui.Frame) bool {
		if !sv.Valid() || len(m.rows) <= 1 {
			m.zeroAllRows()
			return false
		}
		curY := peekScrollY(scrollState)
		restoring := isRestoring != nil && isRestoring()
		allowInject := !restoring && !peekScrolling(scrollState)
		firstVis, lastVis := m.visibleRange(sv)
		active, _ := ctrl.engine.StepWithOptions(f.Delta.Seconds(), curY, len(m.rows), firstVis, lastVis, allowInject)
		m.applyOffsets(active, firstVis, lastVis)
		return active
	})
	m.loop = loop

	// Stay completely idle (0 frames / 0 CPU) on mount unless a spring was
	// already relaxing across a rebuild.
	if !ctrl.engine.Active() {
		loop.Stop()
	}

	// Wake the frame loop strictly when user scroll changes scrollState.Y()
	// within the non-teleport delta band; never wake during restores or
	// programmatic ScrollTo glides.
	ui.Watch(func() float32 {
		return scrollState.Y()
	}, func(y, _ float32) {
		restoring := isRestoring != nil && isRestoring()
		if restoring || peekScrolling(scrollState) {
			ctrl.engine.SyncScrollY(float64(y))
			return
		}
		if !ctrl.engine.hasLastScroll {
			ctrl.engine.SyncScrollY(float64(y))
			return
		}
		delta := math.Abs(float64(y) - ctrl.engine.lastScrollY)
		if delta > ctrl.engine.cfg.MaxFrameDelta {
			ctrl.engine.SyncScrollY(float64(y))
			return
		}
		if delta > 0.1 {
			loop.Start()
		}
	})
}

// ==================== SHELL INTEGRATION HELPERS ====================

// imSpringScrollEnabled reports whether the active session should use Apple
// Messages A-tier spring bubble scrolling. Enabled for all Muse (main + side)
// and specialist Bot / Bot Group conversations; strictly disabled for Workbench.
func (s *Shell) imSpringScrollEnabled() bool {
	return !s.isWorkbenchSessionActive()
}

// imSpringScrollLive reports whether the live frame loop should be attached
// (desktop window present, Reduce Motion off, and non-Workbench session).
func (s *Shell) imSpringScrollLive() bool {
	return s.panel != nil && !s.reduceMotion() && s.imSpringScrollEnabled()
}

// ensurePanelSpringScroll returns the persistent spring scroll controller for
// Floating Chat (panel.go).
func (s *Shell) ensurePanelSpringScroll() *imSpringScrollController {
	ps := s.panelScroll()
	if ps.spring == nil {
		ps.spring = newIMSpringScrollController()
	}
	return ps.spring
}

// ensureConsoleSpringScroll returns the persistent spring scroll controller for
// Board IM Chat (console.go + console_bots.go).
func (s *Shell) ensureConsoleSpringScroll() *imSpringScrollController {
	st := streamExt(s)
	if st.imSpring == nil {
		st.imSpring = newIMSpringScrollController()
	}
	return st.imSpring
}

// resetIMSpringScrolls resets spring scroll state for both Floating Chat and
// Board IM Chat (e.g., on session switch or message clear).
func (s *Shell) resetIMSpringScrolls() {
	if s.ps.scroll != nil && s.ps.scroll.spring != nil {
		s.ps.scroll.spring.Reset(peekScrollY(s.ps.scroll.state))
	}
	if st := streamExt(s); st != nil && st.imSpring != nil {
		st.imSpring.Reset(peekScrollY(st.imScrollState))
	}
}
