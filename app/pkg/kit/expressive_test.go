package kit

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

func TestExpressivePrimitivesAndSeedDerivation(t *testing.T) {
	// Verify all 7 curated Seeds resolve cleanly in both Paper and Dark skins.
	for _, skin := range theme.Skins {
		theme.SetSkin(skin)
		for _, id := range theme.SeedNames {
			s := Seed(id)
			if s.Name != id {
				t.Fatalf("skin=%s Seed(%q).Name = %q", skin, id, s.Name)
			}
		}
	}
	theme.SetSkin(theme.SkinPaper)

	// Verify legacy app/tone mappings resolve to expected canonical V6 Seeds.
	if got := theme.CanonicalSeed("ledger:main"); got != theme.SeedMoss {
		t.Errorf("ledger:main seed = %q, want moss", got)
	}
	if got := theme.CanonicalSeed("builtin:apps"); got != theme.SeedTeal {
		t.Errorf("builtin:apps seed = %q, want teal", got)
	}
	if got := theme.CanonicalSeed("todo:list"); got != theme.SeedTerracotta {
		t.Errorf("todo:list seed = %q, want terracotta", got)
	}
	if got := theme.CanonicalSeed("note:list"); got != theme.SeedOchre {
		t.Errorf("note:list seed = %q, want ochre", got)
	}

	// Render all M3 Expressive vector primitives inside ui.NewTester (idle = zero hangs).
	active := ui.NewSignal("25m")
	cookieClicks := 0
	tt := ui.NewTester(func() {
		c := ui.Current()
		c.SetTheme(Theme())
		seed := Seed("terracotta")
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16), style.Gap(10), style.Background(theme.Paper)).Children(func() {
			OrganicWashOverlay("wash", seed)
			ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
				CloverGlyph("cl", seed, "✓", 32)
				CookieHero("ck", seed, 60, "Start Focus", false, time.Now(), func() {
					ui.Text("▶").Style(style.TextColor(seed.OnPrimary))
				}).OnClick(func() {
					cookieClicks++
				})
			})
			WavyProgress("wp", seed, 0.55, false, time.Now())
			ui.Dynamic(func() {
				ConnectedGroup("cg", seed, []ConnectedOption{
					{ID: "15m", Label: "15m"},
					{ID: "25m", Label: "25m"},
					{ID: "45m", Label: "45m"},
				}, active.Get(), func(id string) { active.Set(id) })
			})
			ui.Row().Style(style.Gap(8)).Children(func() {
				SparklineKPI("k1", Seed("teal"), "Focus", "2.4", "h", "+28%", []float32{1, 1.8, 1.4, 2.2, 2.4})
				SparklineKPI("k2", Seed("moss"), "Spent", "¥181", "", "3 entries", []float32{36, 136, 181})
			})
		})
	}, 380, 320)
	tt.Frame()
	if err := tt.Click("45m"); err != nil {
		t.Fatalf("click ConnectedGroup 45m: %v", err)
	}
	tt.Frame()
	if active.Peek() != "45m" {
		t.Fatalf("ConnectedGroup active = %q, want 45m", active.Peek())
	}
	if err := tt.Click("Start Focus"); err != nil {
		t.Fatalf("click CookieHero: %v", err)
	}
	tt.Frame()
	if cookieClicks != 1 {
		t.Fatalf("CookieHero clicks = %d, want 1", cookieClicks)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}
