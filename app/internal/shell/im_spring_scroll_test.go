package shell

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

func TestIMSpringScrollATierPresetAndConvergence(t *testing.T) {
	cfg := defaultIMSpringScrollConfig()
	if cfg.Lag != 0.09 {
		t.Fatalf("Lag = %v, want 0.09", cfg.Lag)
	}
	if cfg.MaxGap != 20.0 {
		t.Fatalf("MaxGap = %v, want 20.0", cfg.MaxGap)
	}
	if cfg.Stiffness != 210.0 {
		t.Fatalf("Stiffness = %v, want 210.0", cfg.Stiffness)
	}
	if cfg.Damping != 28.0 {
		t.Fatalf("Damping = %v, want 28.0", cfg.Damping)
	}
	if cfg.CompressionFloor != -3.0 {
		t.Fatalf("CompressionFloor = %v, want -3.0", cfg.CompressionFloor)
	}
	if cfg.MaxFrameDelta != 240.0 {
		t.Fatalf("MaxFrameDelta = %v, want 240.0", cfg.MaxFrameDelta)
	}
	if cfg.SubSteps != 2 {
		t.Fatalf("SubSteps = %v, want 2", cfg.SubSteps)
	}

	eng := newIMSpringScrollEngine(cfg)
	eng.Reset(100)

	// Single step downward scroll of 60px across 10 bubbles (visible [2..7]).
	active, peak := eng.Step(1.0/120.0, 160, 10, 2, 7)
	if !active || peak <= 0 || peak > cfg.MaxGap {
		t.Fatalf("expected active positive peak gap <= MaxGap after scroll step, got active=%v peak=%v", active, peak)
	}

	// Verify wave gradient: trailing visible gaps have larger stretch than leading gaps.
	gaps := eng.Gaps()
	if !(gaps[6].s > gaps[2].s) {
		t.Fatalf("expected trailing gap[6] (%v) > leading gap[2] (%v)", gaps[6].s, gaps[2].s)
	}

	// Settle with zero further scroll; must converge to exact 0 within 1.0s.
	settledAt := -1
	for frame := 1; frame <= 180; frame++ {
		act, _ := eng.Step(1.0/120.0, 160, 10, 2, 7)
		if !act {
			settledAt = frame
			break
		}
	}
	if settledAt < 0 {
		t.Fatalf("expected A-tier spring to settle cleanly within 180 frames at 120Hz; residual gaps=%+v", eng.Gaps())
	}
	for i, g := range eng.Gaps() {
		if g.s != 0 || g.v != 0 {
			t.Fatalf("gap[%d] not zeroed after settle: %+v", i, g)
		}
	}
	for i, off := range eng.Offsets() {
		if off != 0 {
			t.Fatalf("offset[%d] not zeroed after settle: %v", i, off)
		}
	}
}

func TestIMSpringScrollZeroExplosionOnBoundaryStop(t *testing.T) {
	// Test BOTH downward scroll hitting bottom AND upward scroll hitting top.
	for _, dir := range []float64{1, -1} {
		name := "down-hit-bottom"
		if dir < 0 {
			name = "up-hit-top"
		}
		t.Run(name, func(t *testing.T) {
			eng := newIMSpringScrollEngine(defaultIMSpringScrollConfig())
			scrollY := 1000.0
			eng.Reset(scrollY)

			const rows = 14
			firstVis, lastVis := 4, 10
			dt := 1.0 / 120.0

			// 1. Rapid continuous scroll for 18 frames (strong inertia buildup).
			var peakDuringScroll float64
			for range 18 {
				scrollY += dir * 48.0
				_, pk := eng.Step(dt, scrollY, rows, firstVis, lastVis)
				if pk > peakDuringScroll {
					peakDuringScroll = pk
				}
			}
			if peakDuringScroll < 6.0 || peakDuringScroll > 20.0 {
				t.Fatalf("expected significant bounded gap during scroll (6..20px), got %v", peakDuringScroll)
			}

			// Snapshot every gap at the instant the scroll hits the boundary.
			prevGaps := make([]float64, len(eng.Gaps()))
			for k, g := range eng.Gaps() {
				prevGaps[k] = g.s
			}

			// 2. Hit boundary: scrollDelta == 0 for 180 frames.
			// ZERO-EXPLOSION INVARIANT: every gap MUST decrease monotonically
			// toward 0 (never expand outward after scroll stops!).
			settled := false
			for frame := 0; frame < 180; frame++ {
				active, _ := eng.Step(dt, scrollY, rows, firstVis, lastVis)
				for k, g := range eng.Gaps() {
					if g.s > prevGaps[k]+1e-9 {
						t.Fatalf("boundary explosion at frame %d gap[%d]: expanded from %v -> %v with scrollDelta==0", frame, k, prevGaps[k], g.s)
					}
					if g.s < eng.cfg.CompressionFloor-1e-9 {
						t.Fatalf("compression floor violated at frame %d gap[%d]: %v", frame, k, g.s)
					}
					prevGaps[k] = g.s
				}
				if !active {
					settled = true
					break
				}
			}
			if !settled {
				t.Fatalf("expected monotonic relaxation to settle cleanly after hitting boundary")
			}
		})
	}
}

func TestIMSpringScrollTeleportGuardAndReset(t *testing.T) {
	eng := newIMSpringScrollEngine(defaultIMSpringScrollConfig())
	eng.Reset(0)

	// Huge downward jump (> 240px) must be ignored completely.
	active, peak := eng.Step(1.0/120.0, 620, 12, 5, 11)
	if active || peak != 0 {
		t.Fatalf("expected +620px teleport jump to be ignored, got active=%v peak=%v", active, peak)
	}
	if eng.LastScrollY() != 620 {
		t.Fatalf("expected LastScrollY synced to 620 after teleport, got %v", eng.LastScrollY())
	}

	// Huge upward jump (> 240px) must also be ignored completely.
	active, peak = eng.Step(1.0/120.0, 50, 12, 0, 5)
	if active || peak != 0 {
		t.Fatalf("expected -570px teleport jump to be ignored, got active=%v peak=%v", active, peak)
	}

	// Normal scroll after teleport injects inertia normally.
	active, peak = eng.Step(1.0/120.0, 110, 12, 1, 6)
	if !active || peak <= 0 {
		t.Fatalf("expected normal +60px scroll after teleport to inject lag, got active=%v peak=%v", active, peak)
	}

	// Reset(scrollY) must immediately zero all gaps, offsets, and active state.
	eng.Reset(400)
	if eng.Active() || eng.LastScrollY() != 400 {
		t.Fatalf("expected inactive engine anchored at 400 after Reset, got active=%v y=%v", eng.Active(), eng.LastScrollY())
	}
	for k, g := range eng.Gaps() {
		if g.s != 0 || g.v != 0 {
			t.Fatalf("expected gap[%d] cleared by Reset, got %+v", k, g)
		}
	}
	for i, off := range eng.Offsets() {
		if off != 0 {
			t.Fatalf("expected offset[%d] cleared by Reset, got %v", i, off)
		}
	}
}

func TestIMSpringScrollBidirectionalAnchorSymmetryAndCompressionFloor(t *testing.T) {
	const rows = 10
	firstVis, lastVis := 2, 7
	dt := 1.0 / 120.0

	// 1. Scroll DOWN: top visible bubble (firstVis) is pinned at 0;
	// trailing bubbles below carry strictly increasing positive offsets (+s),
	// and glide UPWARD (offsets decrease toward 0) once stopped.
	down := newIMSpringScrollEngine(defaultIMSpringScrollConfig())
	down.Reset(200)
	for i := 1; i <= 6; i++ {
		down.Step(dt, 200+float64(i)*35, rows, firstVis, lastVis)
	}
	if down.LastDir() != 1 {
		t.Fatalf("expected LastDir=+1 on downward scroll, got %d", down.LastDir())
	}
	downOff := append([]float64(nil), down.Offsets()...)
	if downOff[firstVis] != 0 {
		t.Fatalf("expected leading top bubble offset[%d]==0 when scrolling down, got %v", firstVis, downOff[firstVis])
	}
	for i := firstVis + 1; i <= lastVis; i++ {
		if !(downOff[i] > downOff[i-1]) {
			t.Fatalf("expected strictly increasing positive trailing offsets when scrolling down: off[%d]=%v <= off[%d]=%v", i, downOff[i], i-1, downOff[i-1])
		}
	}
	// One stop frame: trailing bubbles must move UPWARD (smaller positive Y).
	down.Step(dt, 200+6*35, rows, firstVis, lastVis)
	for i := firstVis + 1; i <= lastVis; i++ {
		if !(down.Offsets()[i] < downOff[i]) {
			t.Fatalf("expected trailing bubble %d to glide upward on stop: before=%v after=%v", i, downOff[i], down.Offsets()[i])
		}
	}

	// 2. Scroll UP: bottom visible bubble (lastVis) is pinned at 0;
	// trailing bubbles above carry strictly negative offsets (-s),
	// and glide DOWNWARD (offsets increase toward 0) once stopped.
	up := newIMSpringScrollEngine(defaultIMSpringScrollConfig())
	up.Reset(500)
	for i := 1; i <= 6; i++ {
		up.Step(dt, 500-float64(i)*35, rows, firstVis, lastVis)
	}
	if up.LastDir() != -1 {
		t.Fatalf("expected LastDir=-1 on upward scroll, got %d", up.LastDir())
	}
	upOff := append([]float64(nil), up.Offsets()...)
	if upOff[lastVis] != 0 {
		t.Fatalf("expected leading bottom bubble offset[%d]==0 when scrolling up, got %v", lastVis, upOff[lastVis])
	}
	for i := lastVis - 1; i >= firstVis; i-- {
		if !(upOff[i] < upOff[i+1]) {
			t.Fatalf("expected strictly decreasing negative trailing offsets when scrolling up: off[%d]=%v >= off[%d]=%v", i, upOff[i], i+1, upOff[i+1])
		}
	}
	// Exact mirror symmetry between downward and upward visible spans.
	span := lastVis - firstVis
	for d := 0; d <= span; d++ {
		if diff := math.Abs(downOff[firstVis+d] + upOff[lastVis-d]); diff > 1e-6 {
			t.Fatalf("expected exact directional symmetry at distance %d: down=%v up=%v (diff=%v)", d, downOff[firstVis+d], upOff[lastVis-d], diff)
		}
	}
	// One stop frame: trailing bubbles above must move DOWNWARD (less negative Y).
	up.Step(dt, 500-6*35, rows, firstVis, lastVis)
	for i := lastVis - 1; i >= firstVis; i-- {
		if !(up.Offsets()[i] > upOff[i]) {
			t.Fatalf("expected trailing bubble %d to glide downward on stop: before=%v after=%v", i, upOff[i], up.Offsets()[i])
		}
	}

	// 3. Compression floor (-3.0px) clamps even extreme synthetic inward velocity.
	floorEng := newIMSpringScrollEngine(defaultIMSpringScrollConfig())
	floorEng.SetRowCount(4)
	floorEng.Reset(100)
	floorEng.gaps[1] = imSpringGap{s: -2.0, v: -800.0}
	floorEng.Step(1.0/60.0, 100, 4, 0, 3)
	if floorEng.gaps[1].s < -3.0-1e-9 {
		t.Fatalf("expected gap >= -3.0 compression floor, got %v", floorEng.gaps[1].s)
	}
	if floorEng.gaps[1].v < 0 {
		t.Fatalf("expected negative velocity clamped to 0 at compression floor, got %v", floorEng.gaps[1].v)
	}
}

func TestIMSpringScrollFrameRateIndependence60Vs120Hz(t *testing.T) {
	runAtHz := func(hz int) (peakDuring, gapAt150ms, settleSec float64) {
		eng := newIMSpringScrollEngine(defaultIMSpringScrollConfig())
		eng.Reset(0)
		dt := 1.0 / float64(hz)
		const scrollDur = 0.25 // 250ms scroll at 1800 px/s
		const speed = 1800.0
		scrollFrames := int(math.Round(scrollDur * float64(hz)))
		scrollY := 0.0
		for range scrollFrames {
			scrollY += speed * dt
			_, pk := eng.Step(dt, scrollY, 12, 2, 8)
			if pk > peakDuring {
				peakDuring = pk
			}
		}
		// Now stop and observe relaxation over 1.2s.
		settleFrames := int(math.Round(1.2 * float64(hz)))
		check150 := int(math.Round(0.15 * float64(hz)))
		for f := 1; f <= settleFrames; f++ {
			active, pk := eng.Step(dt, scrollY, 12, 2, 8)
			if f == check150 {
				gapAt150ms = pk
			}
			if !active && settleSec == 0 {
				settleSec = float64(f) * dt
				break
			}
		}
		return peakDuring, gapAt150ms, settleSec
	}

	peak60, mid60, settle60 := runAtHz(60)
	peak120, mid120, settle120 := runAtHz(120)

	if settle60 <= 0 || settle120 <= 0 {
		t.Fatalf("both 60Hz (%v) and 120Hz (%v) must settle cleanly", settle60, settle120)
	}
	if diff := math.Abs(peak60 - peak120); diff > 1.5 {
		t.Fatalf("60Hz vs 120Hz peak gap diverged too far: 60Hz=%v 120Hz=%v (diff=%v)", peak60, peak120, diff)
	}
	if diff := math.Abs(mid60 - mid120); diff > 0.6 {
		t.Fatalf("60Hz vs 120Hz 150ms relaxation diverged too far: 60Hz=%v 120Hz=%v (diff=%v)", mid60, mid120, diff)
	}
	if diff := math.Abs(settle60 - settle120); diff > 0.06 {
		t.Fatalf("60Hz vs 120Hz settle duration diverged too far: 60Hz=%vs 120Hz=%vs", settle60, settle120)
	}
}

func TestIMSpringScrollLiveControllerIdleStopAndZeroRebuild(t *testing.T) {
	scrollState := ui.NewScrollState()
	ctrl := newIMSpringScrollController()
	buildCount := 0
	var capturedMount *imSpringScrollMount

	view := func() {
		buildCount++
		sv := ui.ScrollView().Key("test-im-sv").TrackScroll(scrollState).Style(
			style.Width(360), style.Height(240),
		)
		mount := ctrl.BeginMount(true)
		capturedMount = mount
		sv.Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(12), style.Padding(8)).Children(func() {
				for i := range 14 {
					i := i
					mount.WrapRow(fmt.Sprintf("spr-row-%d", i), func() {
						ui.Box().Style(style.Width(style.Fill), style.Height(48)).Children(func() {
							ui.Text(fmt.Sprintf("Bubble %d", i))
						})
					})
				}
			})
		})
		mount.Attach(sv, scrollState, func() bool { return false }, true)
	}

	tester := ui.NewTester(view, 360, 240)
	tester.Frame()

	// 1. At rest on initial mount: 0 idle frames!
	if ctrl.Running() {
		t.Fatalf("expected FrameLoop to be stopped (0 idle frames) on idle mount")
	}
	if buildCount != 1 {
		t.Fatalf("expected single view build, got %d", buildCount)
	}

	// 2. Simulate user scrolling downward in smooth increments.
	sawPositivePose := false
	for step := 1; step <= 4; step++ {
		scrollState.ScrollTo(0, float32(step*36))
		tester.Frame()
		tester.Advance(8 * time.Millisecond)
		for _, r := range capturedMount.rows {
			if r.sig.Peek().Y > 0.5 {
				sawPositivePose = true
			}
		}
	}
	if !sawPositivePose {
		t.Fatalf("expected visible trailing bubble wrappers to receive positive LivePose Y offsets while scrolling")
	}
	if !ctrl.Running() {
		t.Fatalf("expected FrameLoop to be running immediately after active scroll")
	}

	// 3. Stop scrolling and advance until settled: all poses return to 0 and
	// FrameLoop automatically stops (0 idle frames), with ZERO view rebuilds!
	for range 120 {
		if !ctrl.Running() {
			break
		}
		tester.Advance(8 * time.Millisecond)
	}
	if ctrl.Running() {
		t.Fatalf("expected FrameLoop to stop automatically once spring settled (0 idle frames)")
	}
	for i, r := range capturedMount.rows {
		if p := r.sig.Peek(); p != (style.Transform{}) {
			t.Fatalf("expected row[%d] LivePose cleared to zero after settle, got %+v", i, p)
		}
	}
	if buildCount != 1 {
		t.Fatalf("spring scroll LivePose updates must NEVER trigger view rebuilds, got buildCount=%d", buildCount)
	}
}

func TestIMSpringScrollHeadlessViewsAndWorkbenchIsolation(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	// 1. Floating Chat (PanelView) — Muse main & side chat:
	// headless 0 panic, 0 revSig rebuild, 0 idle frames.
	e := newEnv(t)
	var msgs []*message
	for i := 1; i <= 12; i++ {
		r := roleUser
		if i%2 == 0 {
			r = roleAgent
		}
		msgs = append(msgs, &message{
			id:   i,
			role: r,
			text: fmt.Sprintf("悬浮聊天气泡 #%d：验证苹果短信 A 档弹性滚动包装与贴纸入场互不冲突。", i),
			done: true,
			turn: (i + 1) / 2,
		})
	}
	e.s.chat.msgs = msgs
	e.s.chat.next = len(msgs)
	e.s.invalidate()

	if !e.s.imSpringScrollEnabled() {
		t.Fatalf("expected Muse main chat to enable IM spring scroll")
	}
	if e.s.imSpringScrollLive() {
		t.Fatalf("headless Shell (s.panel == nil) must NOT report imSpringScrollLive()==true")
	}

	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)
	if e.s.panelScroll().spring.Running() {
		t.Fatalf("headless PanelView must have 0 running FrameLoops")
	}
	revBefore := e.s.revSig().Peek()
	e.s.panelScroll().state.ScrollTo(0, 60)
	pt.Frame()
	if revAfter := e.s.revSig().Peek(); revAfter != revBefore {
		t.Fatalf("scrolling PanelView must NOT increment revSig: %d -> %d", revBefore, revAfter)
	}
	if e.s.panelScroll().spring.Running() {
		t.Fatalf("headless PanelView must keep 0 running FrameLoops even after scroll")
	}

	// Switch to a Muse Side Chat -> Reset() runs cleanly, still enabled.
	e.s.panelScroll().spring.engine.Step(1.0/120.0, 90, 6, 0, 5)
	e.s.startSideChat("弹性滚动旁聊", "")
	if e.s.panelScroll().spring.engine.Active() {
		t.Fatalf("expected startSideChat to reset IM spring scroll state")
	}
	if !e.s.imSpringScrollEnabled() {
		t.Fatalf("expected Muse side chat to enable IM spring scroll")
	}

	// 2. Board IM Chat (ConsoleView) — Muse main, Specialist Bot, and Bot Group Room.
	ce := seedConsoleChatEnv(t)
	ce.s.ShowConsole("test")
	ce.s.chat.msgs = msgs
	ce.s.chat.next = len(msgs)
	ce.s.invalidate()

	ct := ui.NewTester(ce.s.ConsoleView, consoleDefaultW, 600)
	settle(ct)
	if streamExt(ce.s).imSpring.Running() {
		t.Fatalf("headless Board Muse chat must have 0 running FrameLoops")
	}
	cRevBefore := ce.s.revSig().Peek()
	streamExt(ce.s).imScrollState.ScrollTo(0, 80)
	ct.Frame()
	if cRevAfter := ce.s.revSig().Peek(); cRevAfter != cRevBefore {
		t.Fatalf("scrolling Board IM chat must NOT increment revSig: %d -> %d", cRevBefore, cRevAfter)
	}

	// Specialist Bot session (Kind == "bot").
	bot1, botRec, err := ce.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "动效专职Bot",
		Handle: "springbot",
		Role:   "动效测试专员",
	})
	if err != nil {
		t.Fatalf("CreateSpecialistBotSession: %v", err)
	}
	ce.s.switchSession(botRec.ID)
	if !ce.s.imSpringScrollEnabled() {
		t.Fatalf("expected specialist Bot session to enable IM spring scroll")
	}
	ce.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "专职 Bot 滚动测试提问", done: true, turn: 1},
		{id: 2, role: roleAgent, text: "专职 Bot 已接入苹果短信 A 档弹性气泡滚动。", done: true, turn: 1},
	}
	ce.s.invalidate()
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " "), "专职 Bot 已接入苹果短信 A 档弹性气泡滚动") {
		t.Fatalf("expected specialist Bot bubble rendered cleanly in Board")
	}
	if streamExt(ce.s).imSpring.Running() {
		t.Fatalf("headless specialist Bot view must have 0 running FrameLoops")
	}

	// Multi-Bot Group Room (Kind == "bot_group" rendered by console_bots.go).
	bot2, _, err := ce.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "评审专职Bot",
		Handle: "reviewbot",
		Role:   "代码评审专员",
	})
	if err != nil {
		t.Fatalf("CreateSpecialistBotSession(2): %v", err)
	}
	grp, grpRec, err := ce.s.CreateBotGroupSession(botroom.CreateGroupRequest{
		Name:      "弹性动效群聊",
		MemberIDs: []string{bot1.ID, bot2.ID},
		Mode:      botroom.ModeEveryone,
	})
	if err != nil {
		t.Fatalf("CreateBotGroupSession: %v", err)
	}
	if _, err := ce.s.botSvc.Rooms.PostUserInvite(grp.ID, "我", "请 @springbot 汇报进度"); err != nil {
		t.Fatalf("PostUserInvite: %v", err)
	}
	if _, err := ce.s.botSvc.Rooms.PostBotVisible(grp.ID, bot1.ID, "多 Bot 群聊气泡已挂载外层弹性滚动包装。"); err != nil {
		t.Fatalf("PostBotVisible: %v", err)
	}
	ce.s.switchSession(grpRec.ID)
	if !ce.s.imSpringScrollEnabled() {
		t.Fatalf("expected Multi-Bot Group session to enable IM spring scroll")
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " "), "多 Bot 群聊气泡已挂载外层弹性滚动包装") {
		t.Fatalf("expected Bot Group bubble rendered cleanly in Board")
	}

	// 3. Workbench isolation: MUST NOT enable IM spring bubble scroll!
	wb := ce.s.StartWorkbenchSession("工作台平稳滚动隔离验证")
	ce.s.switchSession(wb.ID)
	if !ce.s.isWorkbenchSessionActive() {
		t.Fatalf("expected workbench session active")
	}
	if ce.s.imSpringScrollEnabled() {
		t.Fatalf("Workbench MUST NEVER enable IM spring bubble scroll")
	}
	if ce.s.imSpringScrollLive() {
		t.Fatalf("Workbench MUST NEVER report imSpringScrollLive()==true")
	}
	if m := streamExt(ce.s).imSpring.BeginMount(ce.s.imSpringScrollEnabled()); m != nil {
		t.Fatalf("Workbench BeginMount(false) must return nil (zero wrapper nodes)")
	}
	ce.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "工作台重构命令", done: true, turn: 1},
		{id: 2, role: roleAgent, text: "工作台保持平稳滚动 + 180ms 交错淡入。", done: true, turn: 1},
	}
	ce.s.invalidate()
	settle(ct)
	if streamExt(ce.s).imSpring.Running() {
		t.Fatalf("Workbench must have 0 running spring scroll FrameLoops")
	}
}
