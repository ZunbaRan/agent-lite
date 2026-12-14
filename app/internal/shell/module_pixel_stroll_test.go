package shell

import (
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/theme"
)

func TestPixelStrollModuleRegistrationActionsAndTamperGuard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	mod, ok := e.s.moduleRegistry().Lookup(pixelStrollModuleID)
	if !ok {
		t.Fatalf("expected built-in pixel-stroll module to be auto-registered")
	}
	if mod.Name != "微风小镇" || mod.SkillName != "pixel-stroll" || len(mod.Actions) != 5 {
		t.Fatalf("unexpected pixel-stroll metadata: name=%q skill=%q actions=%d", mod.Name, mod.SkillName, len(mod.Actions))
	}

	// Verify tamper-proof sandbox blocks direct writes to modules_data/pixel-stroll/stroll.json
	guarded := filepath.Join(e.s.mem.Root(), "modules_data", pixelStrollModuleID, "stroll.json")
	if blocked, _ := e.s.CheckModuleTamperGuard("write", map[string]any{"path": guarded}); !blocked {
		t.Fatalf("expected CheckModuleTamperGuard to block direct write to %s", guarded)
	}

	// Verify all 5 native actions via ModuleController
	res, err := e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "status", nil)
	if err != nil || !res.OK {
		t.Fatalf("status failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "walk_to", map[string]any{"place": "pierres"})
	if err != nil || !res.OK || !strings.Contains(res.Message, "皮埃尔") {
		t.Fatalf("walk_to pierres failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "set_atmosphere", map[string]any{
		"time":       "sunset",
		"wind":       "gusty",
		"slice_view": true,
	})
	if err != nil || !res.OK {
		t.Fatalf("set_atmosphere failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "set_outfit", map[string]any{"outfit": 2})
	if err != nil || !res.OK {
		t.Fatalf("set_outfit failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "say", map[string]any{"text": "夕阳下的麦田草海真好看！"})
	if err != nil || !res.OK {
		t.Fatalf("say failed: %v %+v", err, res)
	}

	st := e.s.pixelStroll()
	st.mu.Lock()
	if st.eng.timeMode != "sunset" || st.eng.windMode != "gust" || st.eng.sliceTarget < 2.0 || st.eng.playerOutfit != 2 {
		t.Fatalf("unexpected engine state after actions: time=%q wind=%q slice=%.2f outfit=%d",
			st.eng.timeMode, st.eng.windMode, st.eng.sliceTarget, st.eng.playerOutfit)
	}
	st.mu.Unlock()
}

func TestPixelStrollEngineWaterMaskStrictSeparationAndMovement(t *testing.T) {
	eng := newPixelStrollEngine()

	// 1. Strict water mask: ZERO grass blades rooted inside water or solid footprints!
	if eng.totalGrass < 15000 {
		t.Fatalf("expected dense grass field (>=15000 blades), got %d", eng.totalGrass)
	}
	for bIdx, band := range eng.grassBands {
		for _, bl := range band {
			idx := int(bl.wy)*psWorldW + int(bl.wx)
			if eng.mask[idx] != psMaskGrass {
				t.Fatalf("grass blade in band %d at (%d,%d) violates strict mask: got %d", bIdx, bl.wx, bl.wy, eng.mask[idx])
			}
			if eng.waterD[idx] != 0 {
				t.Fatalf("grass blade at (%d,%d) rooted in water (depth=%d)", bl.wx, bl.wy, eng.waterD[idx])
			}
		}
	}

	// 2. WASD strolling moves player and counts steps
	x0, y0 := eng.playerX, eng.playerY
	for i := 0; i < 40; i++ {
		eng.step(1.0/30.0, 1, 0)
	}
	if eng.playerX <= x0+8 || eng.totalSteps == 0 {
		t.Fatalf("expected player to walk east with WASD input: x0=%.1f x1=%.1f steps=%d", x0, eng.playerX, eng.totalSteps)
	}
	_ = y0

	// 3. Clicking the open mountain river (north of mid bridge) spawns concentric water ripples without walking into water
	streamY := float32(252)
	streamX := streamCenterX(streamY)
	eng.camX = streamX - psViewW/2
	eng.camY = streamY - psViewH/2
	eng.clampCamera()
	beforeRipples := len(eng.ripples)
	eng.clickWorld(streamX-eng.camX, streamY-eng.camY)
	if len(eng.ripples) <= beforeRipples {
		t.Fatalf("expected clicking stream at (%.1f, %.1f) to spawn concentric water ripples", streamX, streamY)
	}

	// 4. Measure single-frame render performance (target fast pure-Go software rasterization)
	t0 := time.Now()
	const frames = 10
	for i := 0; i < frames; i++ {
		eng.step(1.0/30.0, 0, 0)
		eng.render()
	}
	avgMs := float64(time.Since(t0).Milliseconds()) / frames
	t.Logf("384x216 full render average: %.2f ms/frame (%d world grass blades)", avgMs, eng.totalGrass)
	if avgMs > 120 {
		t.Fatalf("render too slow: %.2f ms/frame", avgMs)
	}

	// Optional visual preview export for human/agent inspection (4x nearest-neighbor PNGs)
	if outDir := os.Getenv("PIXEL_STROLL_EXPORT_DIR"); outDir != "" {
		_ = os.MkdirAll(outDir, 0o755)
		exportScaled := func(name string) {
			const scale = 3
			dst := image.NewRGBA(image.Rect(0, 0, psViewW*scale, psViewH*scale))
			for y := 0; y < psViewH; y++ {
				for x := 0; x < psViewW; x++ {
					so := (y*psViewW + x) * 4
					r, g, b, a := eng.fb.Pix[so], eng.fb.Pix[so+1], eng.fb.Pix[so+2], eng.fb.Pix[so+3]
					for dy := 0; dy < scale; dy++ {
						for dx := 0; dx < scale; dx++ {
							do := ((y*scale+dy)*psViewW*scale + (x*scale + dx)) * 4
							dst.Pix[do+0] = r
							dst.Pix[do+1] = g
							dst.Pix[do+2] = b
							dst.Pix[do+3] = a
						}
					}
				}
			}
			f, err := os.Create(filepath.Join(outDir, name))
			if err != nil {
				t.Fatalf("create preview %s: %v", name, err)
			}
			defer f.Close()
			if err := png.Encode(f, dst); err != nil {
				t.Fatalf("encode preview %s: %v", name, err)
			}
		}

		// Scene 1: Pelican Town Heart — Harvey's Clinic, Pierre's Store, Town Square Medallion & Stardrop Saloon!
		eng1 := newPixelStrollEngine()
		eng1.playerX, eng1.playerY = 316, 326
		eng1.camX, eng1.camY = 176, 186
		eng1.clampCamera()
		for i := 0; i < 16; i++ {
			eng1.step(1.0/30.0, 0, 0)
		}
		eng1.render()
		eng = eng1
		exportScaled("01_pelican_square_pierres_saloon.png")

		// Scene 2: Golden Sunset — Stardrop Saloon, 1 River Road, Pelican River Bridge & Windsock Meadow!
		eng1.timeMode = "sunset"
		eng1.windMode = "gust"
		eng1.playerX, eng1.playerY = 532, 318
		eng1.camX, eng1.camY = 398, 198
		eng1.clampCamera()
		eng1.ripples = append(eng1.ripples, psWaterRipple{wx: streamCenterX(264), wy: 264, age: 0.45, maxAge: 1.9, maxR: 18})
		for i := 0; i < 16; i++ {
			eng1.step(1.0/30.0, 0, 0)
		}
		eng1.render()
		exportScaled("02_sunset_saloon_riverroad_bridge.png")

		// Scene 3: Willow Lane Farmhouse Cabin (with Firewood Shed & Porch) + Purple Cottage + Clint's Blacksmith!
		eng1.timeMode = "noon"
		eng1.windMode = "breeze"
		eng1.playerX, eng1.playerY = 212, 496
		eng1.camX, eng1.camY = 76, 356
		eng1.clampCamera()
		eng1.render()
		exportScaled("03_willow_lane_farmhouse.png")

		// Scene 4: East Riverbank — Clint's Blacksmith + Windsock Sakura Meadow!
		eng1.playerX, eng1.playerY = 776, 466
		eng1.camX, eng1.camY = 560, 290
		eng1.clampCamera()
		eng1.render()
		exportScaled("04_east_bank_blacksmith_river.png")

		// Scene 5: 2.15x Vertical Slice Explosion over Pierre's Store & Stardrop Saloon!
		eng1.playerX, eng1.playerY = 342, 326
		eng1.camX, eng1.camY = 188, 174
		eng1.clampCamera()
		eng1.sliceTarget = 2.15
		eng1.sliceScale = 2.15
		eng1.render()
		exportScaled("05_slice_explosion_215x.png")
	}
}

func TestPixelStrollBoardPageAndFloatingCardTearOut(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	if err := e.s.OpenModulePage(pixelStrollModuleID, pixelStrollPageID); err != nil {
		t.Fatalf("OpenModulePage: %v", err)
	}
	settle(ct)
	txt := collectText(ct)
	for _, want := range []string{"微风小镇", "2.15× 切片", "皮埃尔", "餐吧", "农舍", "铁匠铺", "晴午", "春风"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q on Pixel Stroll Board page, got:\n%s", want, txt)
		}
	}

	spec, ok := e.s.LookupSurface(pixelStrollSurfaceID)
	if !ok || spec.Title != "微风小镇" {
		t.Fatalf("expected %q in SurfaceCatalog, got ok=%v spec=%+v", pixelStrollSurfaceID, ok, spec)
	}
	if _, err := e.s.TearOutSurface(pixelStrollSurfaceID); err != nil {
		t.Fatalf("TearOutSurface(%q): %v", pixelStrollSurfaceID, err)
	}
	if !e.s.IsSurfaceTornOut(pixelStrollSurfaceID) {
		t.Fatalf("expected pixel-stroll surface to be torn out as a floating desktop card")
	}
	if err := e.s.DockSurfaceToBoard(pixelStrollSurfaceID); err != nil {
		t.Fatalf("DockSurfaceToBoard(%q): %v", pixelStrollSurfaceID, err)
	}
	if e.s.console.view != cViewModulePage || e.s.console.activeModuleID != pixelStrollModuleID {
		t.Fatalf("expected docking back to open pixel-stroll Board page, got view=%q mod=%q", e.s.console.view, e.s.console.activeModuleID)
	}
}
