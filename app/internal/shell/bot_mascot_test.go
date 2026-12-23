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
			for i, m := range []mascotMotion{mascotStill, mascotIdle, mascotWorking} {
				s.mascotAvatar(botroster.BotProfile{ID: "bot-1"}, 32, m).Key(i)
			}
		})
	}, 120, 40)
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
