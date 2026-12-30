package shell

import (
	"bytes"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

func mascotPixels(kind string, pose mascotPose) []byte {
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Box().Style(style.Width(64), style.Height(64)).Draw(func(p *ui.Painter, r ui.Rect) {
			paintMascot(p, r, kind, theme.Seed(theme.SeedSlate), pose)
		})
	}, 64, 64)
	return tt.Image().Pix
}

func TestEveryMascotHasItsOwnShapeAndMoves(t *testing.T) {
	defer theme.SetSkin(theme.Skin())
	theme.SetSkin(theme.SkinPaper)
	seen := map[string]string{}
	for _, kind := range botroster.Mascots {
		rest := mascotPixels(kind, mascotPose{})
		if other, dup := seen[string(rest)]; dup {
			t.Errorf("%s looks like %s", kind, other)
		}
		seen[string(rest)] = kind
		for name, pose := range map[string]mascotPose{
			"blink": {lid: 1}, "glance": {lookX: 1}, "float": {bob: 1}, "lean": {lean: 8},
			"smile": {squint: 1}, "hop": {hop: 1}, "sway": {sway: 1}, "orbit": {phase: 0.4, glow: 1},
			"working": mascotHeldPose(mascotWorking), "playful": mascotHeldPose(mascotPlayful),
		} {
			if bytes.Equal(rest, mascotPixels(kind, pose)) {
				t.Errorf("%s: %s changes nothing", kind, name)
			}
		}
	}
}

func TestMascotIdleSleepsBetweenBlinks(t *testing.T) {
	start := time.UnixMilli(1_790_000_000_000)
	const span = 10 * time.Minute
	for _, id := range []string{"bot-1a2b3c4d", "bot-deadbeef", "main"} {
		seed := mascotSeed(id)
		var frames, blinks, glances int
		closed, aside := false, false
		for at := start; at.Before(start.Add(span)); {
			pose, hold := mascotIdlePose(seed, at)
			if hold <= 0 || hold > 12*time.Second {
				t.Fatalf("%s: holds for %v at %v", id, hold, at)
			}
			if hold > mascotFrame {
				// Whatever is held must not change before the next wake-up.
				if later, _ := mascotIdlePose(seed, at.Add(hold/2)); later != pose {
					t.Fatalf("%s: %+v became %+v within %v", id, pose, later, hold)
				}
			}
			if shut := pose.lid > 0.5; shut != closed {
				closed = shut
				if shut {
					blinks++
				}
			}
			if look := pose.lookX != 0; look != aside {
				aside = look
				if look {
					glances++
				}
			}
			frames++
			at = at.Add(hold)
		}
		if blinks < 60 || blinks > 140 {
			t.Errorf("%s blinked %d times in %v", id, blinks, span)
		}
		if glances == 0 || glances >= blinks {
			t.Errorf("%s glanced %d times and blinked %d times", id, glances, blinks)
		}
		if perSecond := float64(frames) / span.Seconds(); perSecond > 6 {
			t.Errorf("%s draws %.1f frames per second at rest", id, perSecond)
		}
	}

	// Two Bots do not blink in step.
	a, b := mascotSeed("bot-1a2b3c4d"), mascotSeed("bot-deadbeef")
	together, either := 0, 0
	for at := start; at.Before(start.Add(span)); at = at.Add(20 * time.Millisecond) {
		pa, _ := mascotIdlePose(a, at)
		pb, _ := mascotIdlePose(b, at)
		if pa.lid > 0 || pb.lid > 0 {
			either++
			if pa.lid > 0 && pb.lid > 0 {
				together++
			}
		}
	}
	if together*4 > either {
		t.Errorf("eyes were closed together in %d of %d samples", together, either)
	}
}

func TestMascotAvatarIsStillWithoutAWindow(t *testing.T) {
	s := newEnv(t).s
	if svc := s.BotService(); svc != nil {
		t.Cleanup(func() { _ = svc.Close() })
	}
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Row().Children(func() {
			for i, m := range []mascotMotion{mascotStill, mascotIdle, mascotWorking, mascotPlayful, mascotBreathing} {
				s.mascotAvatar(botroster.BotProfile{ID: "bot-1"}, 32, m).Key(i)
			}
		})
	}, 200, 40)
	settle(tt)
	if tt.FrameRequested() || tt.Timers() != 0 {
		t.Fatalf("frame requested %v, timers %d", tt.FrameRequested(), tt.Timers())
	}
}

func TestChooseMascotInDialogAndSettings(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	ct := sidebarTester(t, e)

	e.s.openCreateBotModal()
	settle(ct)
	clickSidebar(t, ct, "形象：纸鹤")
	e.s.setStr("bot:new:name", &botUIExt(e.s).newBotName, "折纸师")
	clickSidebar(t, ct, "创建 Bot")
	rec := e.s.activeSession()
	if rec == nil || rec.Kind != "bot" {
		t.Fatalf("no Bot was created: %+v", rec)
	}
	id := rec.BotID
	if b := e.s.botProfileOrStub(id); b.Mascot != "crane" {
		t.Fatalf("created with mascot %q", b.Mascot)
	}

	e.s.OpenBotSettings(id)
	ct = ui.NewTester(e.s.ConsoleView, consoleDefaultW, 3600)
	settle(ct)
	clickSidebar(t, ct, "形象：狐狸")
	if b := e.s.botProfileOrStub(id); b.Mascot != "fox" {
		t.Fatalf("after choosing in settings: %q", b.Mascot)
	}
}

func TestEveryMascotHasANameAndABlurb(t *testing.T) {
	s := newEnv(t).s
	names, blurbs := map[string]bool{}, map[string]bool{}
	for _, kind := range botroster.Mascots {
		names[s.mascotLabel(kind)], blurbs[s.mascotBlurb(kind)] = true, true
		if s.mascotLabel(kind) == kind {
			t.Errorf("%s has no name", kind)
		}
	}
	if n := len(botroster.Mascots); n != 12 || len(names) != n || len(blurbs) != n {
		t.Errorf("%d mascots, %d names, %d blurbs", n, len(names), len(blurbs))
	}
}

// A loop joins up where its phase starts over.
func TestMascotPhaseGoesAround(t *testing.T) {
	for _, kind := range botroster.Mascots {
		a := mascotPixels(kind, mascotPose{phase: 0.0001, glow: 1})
		b := mascotPixels(kind, mascotPose{phase: 0.9999, glow: 1})
		for i := range a {
			if d := int(a[i]) - int(b[i]); d > 40 || d < -40 {
				t.Errorf("%s jumps by %d where the phase starts over", kind, d)
				break
			}
		}
	}
	if got := mixPose(mascotPose{phase: 0.9}, mascotPose{phase: 0.1}, 0.25).phase; got < 0.94 || got > 0.96 {
		t.Errorf("from 0.9 to 0.1 the phase went through %v", got)
	}
}

func mascotPoseGap(a, b mascotPose) float32 {
	gap := func(x, y float32) float32 { return max(x-y, y-x) }
	return max(gap(a.lookX, b.lookX), gap(a.lean, b.lean)/8, gap(a.hop, b.hop), gap(a.squint, b.squint), gap(a.dangle, b.dangle))
}

// The stage moves in every motion, changes from one to the next without a
// jump, and comes back from a burst.
func TestMascotStageMotionsAndBurst(t *testing.T) {
	const frame = 8 * time.Millisecond
	now := time.UnixMilli(1_790_000_000_000)
	st := &mascotStage{mode: mascotWorking}
	last, _ := st.step(7, now)
	held := 0
	run := func(d time.Duration) (hopped, slow bool) {
		for end := now.Add(d); now.Before(end); {
			now = now.Add(frame)
			pose, fast := st.step(7, now)
			if held++; pose != last {
				held = 0
			}
			if held > 1 { // a new motion begins where the last one was
				t.Fatalf("mode %d stands still", st.mode)
			}
			// Opening and closing smiles are quick; nothing else is.
			a, b := last, pose
			a.squint, b.squint = 0, 0
			if g := mascotPoseGap(a, b); g > 0.2 {
				t.Fatalf("mode %d jumps by %v", st.mode, g)
			}
			last, hopped, slow = pose, hopped || pose.hop > 0.5, slow || !fast
		}
		return hopped, slow
	}
	if hopped, slow := run(2 * time.Second); hopped || slow {
		t.Errorf("working: hopped %v, slow %v", hopped, slow)
	}
	st.mode = mascotBreathing
	if hopped, slow := run(3 * time.Second); hopped || !slow {
		t.Errorf("idle: hopped %v, slow %v", hopped, slow)
	}
	st.burst = true
	if hopped, _ := run(mascotBurst); !hopped {
		t.Error("a click made no hop")
	}
	run(mascotMorph)
	if hopped, slow := run(2 * time.Second); hopped || !slow {
		t.Errorf("after the burst: hopped %v, slow %v", hopped, slow)
	}
	st.mode = mascotPlayful
	if hopped, _ := run(2 * time.Second); !hopped {
		t.Error("playful does not hop")
	}
}

func TestMascotHoverEasesInAndOut(t *testing.T) {
	now := time.UnixMilli(1_790_000_000_000)
	var h mascotHover
	last := h.step(false, mascotPose{}, now)
	if last != (mascotPose{}) {
		t.Fatalf("at rest it is %+v", last)
	}
	run := func(over bool, d time.Duration) {
		for end := now.Add(d); now.Before(end); {
			now = now.Add(8 * time.Millisecond)
			pose := h.step(over, mascotPose{}, now)
			if g := mascotPoseGap(last, pose); g > 0.25 {
				t.Fatalf("over %v: jumps by %v", over, g)
			}
			last = pose
		}
	}
	run(true, 400*time.Millisecond)
	if h.level != 1 || last.glow == 0 {
		t.Fatalf("under the pointer: level %v, %+v", h.level, last)
	}
	run(false, 400*time.Millisecond)
	if h.level != 0 || last != (mascotPose{}) {
		t.Fatalf("after the pointer left: level %v, %+v", h.level, last)
	}
}

func TestBotPalettes(t *testing.T) {
	defer theme.SetSkin(theme.Skin())
	for _, skin := range theme.Skins {
		theme.SetSkin(skin)
		seen := map[string]string{}
		for _, w := range botSwatches {
			pal := botAvatarPalette(w.seed)
			if other, dup := seen[pal.Name]; dup {
				t.Errorf("%s: %s has the colors of %s", skin, w.seed, other)
			}
			seen[pal.Name] = w.seed
			if cr := theme.ContrastRatio(pal.OnPrimary, pal.Primary); cr < 4.5 {
				t.Errorf("%s: contrast of %s is %.2f", skin, w.seed, cr)
			}
		}
		if botAvatarPalette("") != theme.Seed(theme.SeedSlate) || botAvatarPalette("slate") != theme.Seed(theme.SeedSlate) {
			t.Errorf("%s: no seed and slate are not slate", skin)
		}
		if got := botAvatarPalette("bot-1a2b3c4d"); got != botAvatarPalette("bot-1a2b3c4d") || got.Primary == (style.Color{}) {
			t.Errorf("%s: a Bot's ID gives %+v", skin, got)
		}
	}
}

func TestBotSettingsPreviewModeAndPalette(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	sidebarTester(t, e)
	bot, _, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{Name: "Archie"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ id, key string }{{bot.ID, "cset-bot-mascot"}, {botroster.MainBotID, "cset-main-mascot"}} {
		e.s.OpenBotSettings(c.id)
		ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 3600)
		settle(ct)
		if got := e.s.mascotStageFor(c.key).mode; got != mascotWorking {
			t.Errorf("%s: the stage starts with motion %d", c.key, got)
		}
		seen := map[string]bool{string(ct.Image().Pix): true}
		for label, want := range map[string]mascotMotion{"待机呼吸": mascotBreathing, "灵动互动": mascotPlayful} {
			clickSidebar(t, ct, "预览动态："+label)
			if got := e.s.mascotStageFor(c.key).mode; got != want {
				t.Errorf("%s: %s gives motion %d", c.key, label, got)
			}
			seen[string(ct.Image().Pix)] = true
		}
		if len(seen) != 3 {
			t.Errorf("%s: 3 motions give %d pictures", c.key, len(seen))
		}
		clickSidebar(t, ct, "和形象打个招呼")
		if err := ct.Hover("形象：星轨"); err != nil {
			t.Fatal(err)
		}
		settle(ct)
		for label, seed := range map[string]string{"玫瑰": "rose", "晴空": "blue"} {
			clickSidebar(t, ct, "配色："+label)
			if b := e.s.botProfileOrStub(c.id); b.AvatarSeed != seed {
				t.Errorf("%s: %s stored %q", c.key, label, b.AvatarSeed)
			}
		}
		if ct.FrameRequested() || ct.Timers() != 0 {
			t.Errorf("%s: frame requested %v, timers %d", c.key, ct.FrameRequested(), ct.Timers())
		}
	}
}

func TestNewBotTakesTheChosenPalette(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	ct := sidebarTester(t, e)
	bu := botUIExt(e.s)

	e.s.openCreateBotModal()
	settle(ct)
	clickSidebar(t, ct, "配色：陶土")
	clickSidebar(t, ct, "配色：陶土")
	if bu.newBotSeed != "" {
		t.Errorf("a second click kept %q", bu.newBotSeed)
	}
	clickSidebar(t, ct, "配色：鸢紫")
	clickSidebar(t, ct, "形象：灵芽")
	clickSidebar(t, ct, "预览动态：灵动互动")
	e.s.setStr("bot:new:name", &bu.newBotName, "园丁")
	clickSidebar(t, ct, "创建 Bot")
	rec := e.s.activeSession()
	if rec == nil || rec.Kind != "bot" {
		t.Fatalf("no Bot was created: %+v", rec)
	}
	if b := e.s.botProfileOrStub(rec.BotID); b.AvatarSeed != "violet" || b.Mascot != "sprout" {
		t.Errorf("created with %q, %q", b.AvatarSeed, b.Mascot)
	}

	// The next Bot starts without a choice; the form in Settings takes one too.
	e.s.openCreateBotModal()
	if bu.newBotSeed != "" || bu.newBotMascot != "" {
		t.Errorf("the dialog opened with %q, %q", bu.newBotSeed, bu.newBotMascot)
	}
	e.s.closeBotCreateModal()
	e.s.OpenBotSettings(botroster.MainBotID)
	ct = ui.NewTester(e.s.ConsoleView, consoleDefaultW, 3600)
	settle(ct)
	clickSidebar(t, ct, "+ 新建专职 Bot")
	clickSidebar(t, ct, "配色：青碧")
	e.s.setStr("bot:new:name", &bu.newBotName, "测试员")
	clickSidebar(t, ct, "创建并配置")
	if b := e.s.botProfileOrStub(bu.settingsBotID); b.Name != "测试员" || b.AvatarSeed != "teal" {
		t.Errorf("created %q with %q", b.Name, b.AvatarSeed)
	}
}
