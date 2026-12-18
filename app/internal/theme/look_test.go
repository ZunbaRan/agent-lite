package theme

import (
	"testing"

	"github.com/egoist/mygo/style"
)

func TestResolveExpressivenessMonotonic(t *testing.T) {
	hosts := []Host{HostBoard, HostBoardSlot, HostChat, HostCard, HostLite}
	prev := float32(-1)
	for _, h := range hosts {
		lk := Resolve(LookCtx{Host: h, Width: 800, Seed: SeedIris, Skin: SkinPaper})
		if lk.E <= prev {
			t.Fatalf("expressiveness not strictly increasing: host=%d got E=%v <= prev=%v", h, lk.E, prev)
		}
		prev = lk.E
	}
	// Narrow non-Board surfaces receive +0.15 boost clamped to 1.0.
	chatNarrow := Resolve(LookCtx{Host: HostChat, Width: 380, Seed: SeedIris, Skin: SkinPaper})
	chatWide := Resolve(LookCtx{Host: HostChat, Width: 600, Seed: SeedIris, Skin: SkinPaper})
	if chatNarrow.E <= chatWide.E {
		t.Fatalf("expected narrow chat E (%v) > wide chat E (%v)", chatNarrow.E, chatWide.E)
	}
	liteNarrow := Resolve(LookCtx{Host: HostLite, Width: 360, Seed: SeedIris, Skin: SkinPaper})
	if liteNarrow.E != 1.0 {
		t.Fatalf("expected narrow lite E clamped to 1.0, got %v", liteNarrow.E)
	}
	// Board stays calm (0.0) even when narrow.
	boardNarrow := Resolve(LookCtx{Host: HostBoard, Width: 380, Seed: SeedIris, Skin: SkinPaper})
	if boardNarrow.E != 0.0 {
		t.Fatalf("expected HostBoard E=0.0 even when narrow, got %v", boardNarrow.E)
	}
}

func TestResolveAccentSwitchesAtHalf(t *testing.T) {
	calm := Resolve(LookCtx{Host: HostBoard, Width: 1100, Seed: SeedTeal, Skin: SkinPaper})
	if calm.Accent.Name != SeedSlate {
		t.Fatalf("calm Board should use Slate accent, got %q", calm.Accent.Name)
	}
	if calm.Identity.Name != SeedTeal {
		t.Fatalf("calm Board should preserve Teal identity, got %q", calm.Identity.Name)
	}
	if calm.Wash {
		t.Fatalf("calm Board should not enable Wash")
	}

	slot := Resolve(LookCtx{Host: HostBoardSlot, Width: 400, Seed: SeedTeal, Skin: SkinPaper})
	if slot.E >= 0.5 || slot.Accent.Name != SeedSlate {
		t.Fatalf("HostBoardSlot should stay calm Slate, got E=%v accent=%q", slot.E, slot.Accent.Name)
	}

	expr := Resolve(LookCtx{Host: HostChat, Width: 440, Seed: SeedTeal, Skin: SkinPaper})
	if expr.E < 0.5 {
		t.Fatalf("HostChat should have E >= 0.5, got %v", expr.E)
	}
	if expr.Accent.Name != SeedTeal {
		t.Fatalf("expressive Chat should step Accent to Teal, got %q", expr.Accent.Name)
	}
	if !expr.Wash {
		t.Fatalf("expressive Look should enable Wash")
	}

	card := Resolve(LookCtx{Host: HostCard, Width: 460, Seed: SeedRose, Skin: SkinPaper})
	if card.Accent.Name != SeedRose || card.Identity.Name != SeedRose {
		t.Fatalf("HostCard should use Rose for both Accent and Identity, got %q/%q", card.Accent.Name, card.Identity.Name)
	}
}

func TestResolveRadii(t *testing.T) {
	calm := Resolve(LookCtx{Host: HostBoard, Width: 1200, Seed: SeedSlate, Skin: SkinPaper})
	if calm.ROuter != 16 || calm.RInner != 10 || calm.RField != 10 {
		t.Fatalf("E=0 radii expected 16/10/10, got %v/%v/%v", calm.ROuter, calm.RInner, calm.RField)
	}
	lite := Resolve(LookCtx{Host: HostLite, Width: 460, Seed: SeedTerracotta, Skin: SkinPaper})
	if lite.ROuter != 22 || lite.RInner != 14 || lite.RField != 12 {
		t.Fatalf("E=1 radii expected 22/14/12, got %v/%v/%v", lite.ROuter, lite.RInner, lite.RField)
	}
}

func TestResolveMetricMode(t *testing.T) {
	boardWide := Resolve(LookCtx{Host: HostBoard, Width: 1100, Seed: SeedIris, Skin: SkinPaper})
	if boardWide.Metric != MetricStrip {
		t.Fatalf("wide board expected MetricStrip, got %v", boardWide.Metric)
	}
	boardCompact := Resolve(LookCtx{Host: HostBoard, Width: 440, Seed: SeedIris, Skin: SkinPaper})
	if boardCompact.Metric != MetricPills {
		t.Fatalf("compact board expected MetricPills, got %v", boardCompact.Metric)
	}
	cardMed := Resolve(LookCtx{Host: HostCard, Width: 520, Seed: SeedIris, Skin: SkinPaper})
	if cardMed.Metric != MetricPills {
		t.Fatalf("floating card expected MetricPills, got %v", cardMed.Metric)
	}
	liteMed := Resolve(LookCtx{Host: HostLite, Width: 520, Seed: SeedIris, Skin: SkinPaper})
	if liteMed.Metric != MetricPills {
		t.Fatalf("lite card expected MetricPills, got %v", liteMed.Metric)
	}
	ultraNarrow := Resolve(LookCtx{Host: HostCard, Width: 300, Seed: SeedIris, Skin: SkinPaper})
	if ultraNarrow.Metric != MetricHidden {
		t.Fatalf("<340px card expected MetricHidden, got %v", ultraNarrow.Metric)
	}
}

func TestResolveContrastAllSeedsAllSkins(t *testing.T) {
	for _, skin := range Skins {
		for _, seed := range SeedNames {
			for _, host := range []Host{HostBoard, HostCard, HostLite} {
				lk := Resolve(LookCtx{Host: host, Width: 500, Seed: seed, Skin: skin})
				selCR := ContrastRatio(lk.SelFg, lk.SelBg)
				if selCR < 4.5 {
					t.Errorf("skin=%s seed=%s host=%d SelFg/SelBg contrast %.2f < 4.5 (fg=%+v bg=%+v)",
						skin, seed, host, selCR, lk.SelFg, lk.SelBg)
				}
				priCR := ContrastRatio(lk.Accent.OnPrimary, lk.Accent.Primary)
				if priCR < 4.5 {
					t.Errorf("skin=%s seed=%s host=%d OnPrimary/Primary contrast %.2f < 4.5 (fg=%+v bg=%+v)",
						skin, seed, host, priCR, lk.Accent.OnPrimary, lk.Accent.Primary)
				}
			}
		}
	}
	// Verify Paper Ink3 meets >= 4.5 on white.
	SetSkin(SkinPaper)
	if cr := ContrastRatio(Ink3, PureWhite); cr < 4.5 {
		t.Errorf("Paper Ink3 contrast on white %.2f < 4.5", cr)
	}
	// Verify OnColor helper picks high contrast.
	if got := OnColor(style.Hex("#1A1C21")); got != PureWhite {
		t.Errorf("OnColor(dark) expected PureWhite, got %+v", got)
	}
	if got := OnColor(PureWhite); got != style.Hex("#1A1C21") {
		t.Errorf("OnColor(white) expected dark ink, got %+v", got)
	}
}

func TestSoftDarkAndCodeBlockTokens(t *testing.T) {
	defer SetSkin(SkinPaper)
	SetSkin(SkinSoftDark)
	if !IsDark() || !IsDarkSkin(SkinSoftDark) {
		t.Fatalf("expected IsDark() == true for SkinSoftDark")
	}
	softCR := ContrastRatio(Ink, Surface)
	if softCR < 10.5 || softCR > 14.2 {
		t.Errorf("SoftDark Ink/Surface contrast %.2f outside target low-glare AAA window [10.5, 14.2]", softCR)
	}
	if relativeLuminance(CodeBlockBg) <= relativeLuminance(Surface) || relativeLuminance(CodeBlockBg) >= relativeLuminance(SurfaceContainer) {
		t.Errorf("SoftDark CodeBlockBg luminance should sit strictly between Surface and SurfaceContainer")
	}
	SetSkin(SkinDark)
	if relativeLuminance(CodeBlockBg) <= relativeLuminance(Surface) || relativeLuminance(CodeBlockBg) >= relativeLuminance(SurfaceContainer) {
		t.Errorf("Dark CodeBlockBg luminance should sit strictly between Surface and SurfaceContainer")
	}
}
