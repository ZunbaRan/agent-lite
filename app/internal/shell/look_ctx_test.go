package shell

import (
	"testing"

	"github.com/egoist/mygo/style"

	"agentlite/internal/theme"
)

func TestTileChromeOneContainerRule(t *testing.T) {
	calm := theme.Resolve(theme.LookCtx{Host: theme.HostBoard, Width: 1100, Seed: theme.SeedIris, Skin: theme.SkinPaper})
	bg, bw, bc, rad, pv, ph, flat := tileChrome(calm, 0)
	if flat {
		t.Fatalf("depth 0 should not be flat")
	}
	if bg != calm.Tile || bw != calm.TileBorderW || bc != calm.TileBorder || rad != calm.ROuter || pv != calm.PadTileV || ph != calm.PadTileH {
		t.Fatalf("depth 0 chrome mismatch: got (%+v, %v, %+v, %v, %v, %v)", bg, bw, bc, rad, pv, ph)
	}

	bg1, bw1, bc1, rad1, pv1, ph1, flat1 := tileChrome(calm, 1)
	if !flat1 {
		t.Fatalf("depth 1 must flatten per One-Container Rule")
	}
	if bg1 != style.Transparent || bw1 != 0 || bc1 != style.Transparent || rad1 != 0 || pv1 != 12 || ph1 != 0 {
		t.Fatalf("depth 1 flat chrome mismatch: got (%+v, %v, %+v, %v, %v, %v)", bg1, bw1, bc1, rad1, pv1, ph1)
	}

	expr := theme.Resolve(theme.LookCtx{Host: theme.HostCard, Width: 460, Seed: theme.SeedTeal, Skin: theme.SkinPaper})
	ebg, ebw, _, erad, _, _, eflat := tileChrome(expr, 0)
	if eflat || ebw != 0 || ebg != expr.Tile || erad != expr.ROuter {
		t.Fatalf("expressive depth 0 chrome mismatch: flat=%v bw=%v rad=%v", eflat, ebw, erad)
	}
	_, _, _, _, _, _, eflat2 := tileChrome(expr, 2)
	if !eflat2 {
		t.Fatalf("expressive depth 2 must flatten")
	}
}

func TestResolveLookBoardVsFloating(t *testing.T) {
	s := newEnv(t).s
	theme.SetSkin(theme.SkinPaper)

	var boardLk, slotLk, cardLk theme.Look
	s.withSurfaceWidth(1080, func() {
		boardLk = s.resolveLook(HostBoard, theme.SeedIris)
	})
	if boardLk.Host != theme.HostBoard || boardLk.E >= 0.5 {
		t.Fatalf("expected calm HostBoard, got host=%d E=%v", boardLk.Host, boardLk.E)
	}
	if boardLk.Accent.Name != theme.SeedSlate || boardLk.Identity.Name != theme.SeedIris {
		t.Fatalf("board should have Slate accent + Iris identity, got %q/%q", boardLk.Accent.Name, boardLk.Identity.Name)
	}

	s.withSurfaceWidth(420, func() {
		slotLk = s.resolveLook(HostBoard, theme.SeedIris)
	})
	if slotLk.Host != theme.HostBoardSlot || slotLk.E >= 0.5 {
		t.Fatalf("narrow board slot expected calm HostBoardSlot, got host=%d E=%v", slotLk.Host, slotLk.E)
	}

	s.withSurfaceWidth(460, func() {
		cardLk = s.resolveLook(HostFloatingCard, theme.SeedIris)
	})
	if cardLk.Host != theme.HostCard || cardLk.E < 0.5 {
		t.Fatalf("floating card expected expressive HostCard, got host=%d E=%v", cardLk.Host, cardLk.E)
	}
	if cardLk.Accent.Name != theme.SeedIris || cardLk.Identity.Name != theme.SeedIris {
		t.Fatalf("floating card should step Accent to Iris, got %q/%q", cardLk.Accent.Name, cardLk.Identity.Name)
	}
}

func TestConsoleViewSeedAndSurfaceCatalogParity(t *testing.T) {
	want := map[string]string{
		cViewChat:        theme.SeedSlate,
		cViewProjects:    theme.SeedSlate,
		cViewAutomations: theme.SeedIris,
		cViewTasks:       theme.SeedIris,
		cViewFeed:        theme.SeedIris,
		cViewCalendar:    theme.SeedTeal,
		cViewIdeas:       theme.SeedOchre,
		cViewResources:   theme.SeedRose,
		cViewFiles:       theme.SeedRose,
		cViewInbox:       theme.SeedTerracotta,
		cViewAttention:   theme.SeedTerracotta,
		cViewExtensions:  theme.SeedMoss,
		cViewHooks:       theme.SeedMoss,
		cViewSkills:      theme.SeedMoss,
		cViewSettings:    theme.SeedSlate,
		cViewOverview:    theme.SeedTeal,
	}
	for view, exp := range want {
		if got := consoleViewSeed(view); got != exp {
			t.Errorf("consoleViewSeed(%q) = %q, want %q", view, got, exp)
		}
	}

	s := newEnv(t).s
	checked := 0
	for _, spec := range s.SurfaceCatalog() {
		if spec.Kind != SurfaceKindModule || spec.BoardView == cViewModulePage {
			continue
		}
		checked++
		if exp := consoleViewSeed(spec.BoardView); spec.Seed != exp {
			t.Errorf("SurfaceCatalog module %q (boardView=%q) has Seed=%q, want consoleViewSeed=%q",
				spec.ID, spec.BoardView, spec.Seed, exp)
		}
	}
	if checked == 0 {
		t.Fatalf("expected non-zero module specs in SurfaceCatalog")
	}
}

func TestLookStackPushPopAndNesting(t *testing.T) {
	if len(lookStack) != 0 {
		t.Fatalf("expected empty lookStack before test, got len=%d", len(lookStack))
	}
	outer := theme.Resolve(theme.LookCtx{Host: theme.HostBoard, Width: 1100, Seed: theme.SeedSlate, Skin: theme.SkinPaper})
	inner := theme.Resolve(theme.LookCtx{Host: theme.HostCard, Width: 440, Seed: theme.SeedTeal, Skin: theme.SkinPaper})

	withLook(outer, func() {
		if curLook().Host != theme.HostBoard || curContainerDepth() != 0 {
			t.Fatalf("outer look/depth mismatch: host=%d depth=%d", curLook().Host, curContainerDepth())
		}
		withContainerDepth(1, func() {
			if curContainerDepth() != 1 {
				t.Fatalf("expected depth 1, got %d", curContainerDepth())
			}
			withLookDepth(inner, 0, func() {
				if curLook().Host != theme.HostCard || curLook().Accent.Name != theme.SeedTeal || curContainerDepth() != 0 {
					t.Fatalf("inner look/depth mismatch: host=%d accent=%q depth=%d", curLook().Host, curLook().Accent.Name, curContainerDepth())
				}
				withContainerDepth(1, func() {
					if curContainerDepth() != 1 {
						t.Fatalf("expected inner depth 1, got %d", curContainerDepth())
					}
				})
				if curContainerDepth() != 0 {
					t.Fatalf("expected inner depth restored to 0, got %d", curContainerDepth())
				}
			})
			if curLook().Host != theme.HostBoard || curContainerDepth() != 1 {
				t.Fatalf("outer depth 1 not restored: host=%d depth=%d", curLook().Host, curContainerDepth())
			}
		})
		if curContainerDepth() != 0 {
			t.Fatalf("outer depth 0 not restored: depth=%d", curContainerDepth())
		}
	})

	if len(lookStack) != 0 {
		t.Fatalf("expected empty lookStack after nested withLook returns, got len=%d", len(lookStack))
	}
}
