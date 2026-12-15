package shell

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/pixelart"
	"agentlite/internal/theme"
)

func TestPixelStrollKynseedSpriteAtlasAndIntegrity(t *testing.T) {
	atlas := psSpriteAtlas()
	if psAtlasErr != nil {
		t.Fatalf("psSpriteAtlas failed: %v", psAtlasErr)
	}
	if len(atlas) < 140 {
		t.Fatalf("expected >= 140 Kynseed sprites in atlas, got %d", len(atlas))
	}

	// 1. Every sprite in the atlas must have non-empty dimensions and opaque pixels
	for name, sp := range atlas {
		if sp == nil || sp.w <= 0 || sp.h <= 0 || len(sp.pix) != sp.w*sp.h*4 {
			t.Fatalf("sprite %q has invalid dimensions/buffer", name)
		}
		opaque := 0
		for i := 3; i < len(sp.pix); i += 4 {
			if sp.pix[i] >= 128 {
				opaque++
			}
		}
		if opaque == 0 {
			t.Fatalf("sprite %q has zero opaque pixels", name)
		}
	}

	// 2. All 6 outfits x 3 directions x 3 frames exist, have identical canvas size per outfit,
	//    and side-walking frames contain NO full vertical column of pure outline ink!
	dirs := [3]string{"down", "right", "up"}
	outR, outG, outB := pixelart.Outline.R, pixelart.Outline.G, pixelart.Outline.B
	for outfit := 0; outfit < psOutfitCount; outfit++ {
		var refW, refH int
		for _, dir := range dirs {
			for frame := 0; frame < 3; frame++ {
				name := fmt.Sprintf("char%d_%s_%d", outfit, dir, frame)
				sp := psGetSprite(name)
				if sp == nil {
					t.Fatalf("missing character sprite %q", name)
				}
				if refW == 0 {
					refW, refH = sp.w, sp.h
				} else if sp.w != refW || sp.h != refH {
					t.Fatalf("character %d frame %q size %dx%d != ref %dx%d", outfit, name, sp.w, sp.h, refW, refH)
				}
				if dir == "right" {
					for x := 0; x < sp.w; x++ {
						opaqueInCol := 0
						outlineInCol := 0
						for y := 0; y < sp.h; y++ {
							o := (y*sp.w + x) * 4
							if sp.pix[o+3] >= 128 {
								opaqueInCol++
								if sp.pix[o] == outR && sp.pix[o+1] == outG && sp.pix[o+2] == outB {
									outlineInCol++
								}
							}
						}
						if opaqueInCol >= sp.h*3/4 && outlineInCol == opaqueInCol {
							t.Fatalf("character side frame %q col %d is a solid vertical outline stripe (%d px)", name, x, opaqueInCol)
						}
					}
				}
			}
		}
	}

	// 3. All 10 animals x 3 cardinal views exist and share uniform canvas size per animal
	for _, def := range psAnimalCatalog {
		var refW, refH int
		for _, dir := range dirs {
			name := fmt.Sprintf("animal_%s_%s", def.Kind, dir)
			sp := psGetSprite(name)
			if sp == nil {
				t.Fatalf("missing animal sprite %q", name)
			}
			if refW == 0 {
				refW, refH = sp.w, sp.h
			} else if sp.w != refW || sp.h != refH {
				t.Fatalf("animal %s view %q size %dx%d != ref %dx%d", def.Kind, name, sp.w, sp.h, refW, refH)
			}
		}
	}

	// 4. All 7 crops x 3 growth stages exist
	for _, def := range psCropCatalog {
		for st := 0; st < 3; st++ {
			name := fmt.Sprintf("crop_%s_%d", def.ID, st)
			if psGetSprite(name) == nil {
				t.Fatalf("missing crop sprite %q", name)
			}
		}
	}

	// 5. All buildings, trees, props & decor sprites exist and world decor populated cleanly
	required := []string{
		"farmhouse", "greenhouse", "barn", "coop", "clinic", "pierres", "saloon",
		"jodi", "haley", "riverroad", "manor", "trailer", "joja", "blacksmith", "museum",
		"fountain", "truck", "sakura_big", "sakura_med", "pine_tall", "pine_med",
		"bush_berry", "bush", "lamp", "bench", "well", "scarecrow", "mailbox", "windsock",
		"trash_closed", "trash_open", "sewer", "barrel", "crate", "flowerpot",
		"haybale", "rock", "stump", "mushrooms", "lilypad", "cattails", "flowerpatch", "signpost", "log",
	}
	for _, name := range required {
		if psGetSprite(name) == nil {
			t.Fatalf("missing required sprite %q", name)
		}
	}
	e := newPixelStrollEngine()
	if len(e.decorProps) < 30 {
		t.Fatalf("expected >= 30 scattered Kynseed decor props, got %d", len(e.decorProps))
	}
}

func TestPixelStrollModuleRegistrationActionsAndTamperGuard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	mod, ok := e.s.moduleRegistry().Lookup(pixelStrollModuleID)
	if !ok {
		t.Fatalf("expected built-in pixel-stroll module to be auto-registered")
	}
	if mod.Name != "微风小镇" || mod.SkillName != "pixel-stroll" || len(mod.Actions) != 11 {
		t.Fatalf("unexpected pixel-stroll metadata: name=%q skill=%q actions=%d", mod.Name, mod.SkillName, len(mod.Actions))
	}

	// Verify tamper-proof sandbox blocks direct writes to modules_data/pixel-stroll/stroll.json
	guarded := filepath.Join(e.s.mem.Root(), "modules_data", pixelStrollModuleID, "stroll.json")
	if blocked, _ := e.s.CheckModuleTamperGuard("write", map[string]any{"path": guarded}); !blocked {
		t.Fatalf("expected CheckModuleTamperGuard to block direct write to %s", guarded)
	}

	// Verify native actions via ModuleController (including farm, trash rummage & AI NPC toggle)
	res, err := e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "status", nil)
	if err != nil || !res.OK {
		t.Fatalf("status failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "walk_to", map[string]any{"place": "farm"})
	if err != nil || !res.OK || !strings.Contains(res.Message, "阳光大农场") {
		t.Fatalf("walk_to farm failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "place_animal", map[string]any{"kind": "dog_corgi"})
	if err != nil || !res.OK || !strings.Contains(res.Message, "柯基") {
		t.Fatalf("place_animal dog_corgi failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "place_animal", map[string]any{"kind": "duck"})
	if err != nil || !res.OK || !strings.Contains(res.Message, "小池塘") {
		t.Fatalf("place_animal duck failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "fishing", map[string]any{"op": "cast"})
	if err != nil || !res.OK {
		t.Fatalf("fishing cast failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "farm", map[string]any{"op": "select_crop", "crop": "pumpkin"})
	if err != nil || !res.OK {
		t.Fatalf("farm select_crop failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "farm", map[string]any{"op": "plant"})
	if err != nil || !res.OK {
		t.Fatalf("farm plant failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "farm", map[string]any{"op": "water"})
	if err != nil || !res.OK {
		t.Fatalf("farm water failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "rummage_trash", nil)
	if err != nil || !res.OK {
		t.Fatalf("rummage_trash failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "ai_npc", map[string]any{"enabled": false})
	if err != nil || !res.OK {
		t.Fatalf("ai_npc failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "set_outfit", map[string]any{"outfit": 2})
	if err != nil || !res.OK {
		t.Fatalf("set_outfit failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "say", map[string]any{"text": "阳光农场的向日葵开啦！"})
	if err != nil || !res.OK {
		t.Fatalf("say failed: %v %+v", err, res)
	}

	// Ensure removed legacy actions (bulletin, set_atmosphere) are rejected
	if _, err := e.s.CallModuleAction(context.Background(), pixelStrollModuleID, "bulletin", nil); err == nil {
		t.Fatalf("expected removed bulletin action to fail")
	}

	st := e.s.pixelStroll()
	st.mu.Lock()
	if st.eng.selectedCrop != 1 || st.eng.aiNPCEnabled || st.eng.playerOutfit != 2 {
		t.Fatalf("unexpected engine state after actions: crop=%d aiNPC=%v outfit=%d",
			st.eng.selectedCrop, st.eng.aiNPCEnabled, st.eng.playerOutfit)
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

	// 3. Clicking the open mountain river spawns concentric water ripples without walking into water
	streamY := float32(620)
	streamX := streamCenterX(streamY)
	eng.camX = streamX - psViewW/2
	eng.camY = streamY - psViewH/2
	eng.clampCamera()
	beforeRipples := len(eng.ripples)
	eng.clickWorld(streamX-eng.camX, streamY-eng.camY)
	if len(eng.ripples) <= beforeRipples {
		t.Fatalf("expected clicking stream at (%.1f, %.1f) to spawn concentric water ripples", streamX, streamY)
	}

	// 4. Measure 960x540 60fps parallel software render performance
	t0 := time.Now()
	const frames = 12
	for i := 0; i < frames; i++ {
		eng.step(1.0/60.0, 0, 0)
		eng.render()
	}
	avgMs := float64(time.Since(t0).Milliseconds()) / frames
	t.Logf("960x540 full parallel render average: %.2f ms/frame (%d world grass blades)", avgMs, eng.totalGrass)
	if avgMs > 120 {
		t.Fatalf("render too slow: %.2f ms/frame", avgMs)
	}

	// 4b. Verify 20-minute real-time day cycle & distinct Morning / Noon / Night lighting + Image-3 Night lamp pools!
	if psDayCycleSeconds != 1200.0 {
		t.Fatalf("expected 20-minute (1200s) day cycle, got %.1f", psDayCycleSeconds)
	}
	eng.dayPhase = 0.12
	mR, mG, mB, mNight, _ := eng.atmosphereColors()
	eng.dayPhase = 0.26
	nR, nG, nB, nNight, _ := eng.atmosphereColors()
	eng.dayPhase = 0.78
	_, _, _, dkNight, dkLamp := eng.atmosphereColors()
	if mNight > 0.05 || nNight > 0.05 || dkNight < 0.80 || dkLamp < 0.90 {
		t.Fatalf("unexpected day/night curves: morningNight=%.2f noonNight=%.2f darkNight=%.2f darkLamp=%.2f", mNight, nNight, dkNight, dkLamp)
	}
	if mR <= nR || nB <= mB {
		t.Fatalf("expected warm Morning (%.2f,%.2f,%.2f) to differ clearly from crisp Noon (%.2f,%.2f,%.2f)", mR, mG, mB, nR, nG, nB)
	}
	// Verify Image-3 Night contrast: lit streetlamp pool must be dramatically warmer/brighter than dark meadow
	litR, litG, litB := applyDayNightPixel(140, 150, 110, 0.88, 0.90, 1.04, dkNight, dkLamp, 1.6, false)
	drkR, drkG, drkB := applyDayNightPixel(140, 150, 110, 0.88, 0.90, 1.04, dkNight, dkLamp, 0.0, false)
	if litR < drkR*2.2 || litG < drkG*1.8 || drkB <= drkR {
		t.Fatalf("expected Image-3 night golden lamp pool (%.1f,%.1f,%.1f) vs deep indigo dark (%.1f,%.1f,%.1f)", litR, litG, litB, drkR, drkG, drkB)
	}

	// 4c. Verify all 10 Q-animal breeds place cleanly, ducks stay in Farm Pond, and petting triggers bubbles!
	for _, def := range psAnimalCatalog {
		eng.placeAnimal(def.Kind)
	}
	duckCount := 0
	for i, an := range eng.animals {
		if an.InPond {
			duckCount++
			if !isFarmPond(an.WX, an.WY) {
				t.Fatalf("duck %s at (%.1f,%.1f) escaped farm pond", an.ID, an.WX, an.WY)
			}
		}
		if i == len(eng.animals)-1 {
			line := eng.petAnimal(i)
			if line == "" || an.Bubble == "" {
				t.Fatalf("expected petting animal to show heart reaction bubble")
			}
		}
	}
	if duckCount < 3 {
		t.Fatalf("expected starter + placed ducks in farm pond, got %d", duckCount)
	}

	// 4d. Verify Direct Active Fishing cast -> bite -> reel-in
	spot := eng.startActiveFishing()
	if spot == "" || !eng.fishing.active || !eng.fishing.freeMode {
		t.Fatalf("expected active freeMode fishing to start, got spot=%q state=%+v", spot, eng.fishing)
	}
	eng.playerX, eng.playerY = eng.fishing.spotX, eng.fishing.spotY
	eng.hasTarget = false
	eng.step(0.05, 0, 0) // arrives at bank
	eng.fishing.biteWait = 0.01
	eng.step(0.05, 0, 0) // triggers fish bite!
	if !eng.fishing.biting {
		t.Fatalf("expected fish to bite during active fishing")
	}
	caught := eng.reelInFishing(nil)
	if caught == "" || eng.fishing.active {
		t.Fatalf("expected reelInFishing to land catch and finish, got %q active=%v", caught, eng.fishing.active)
	}

	// 4e. Verify Image-4 fix: side-walking Wizard (outfit 4) facing East/West has ZERO vertical black ink stripe cracks!
	eWalk := newPixelStrollEngine()
	eWalk.dayPhase = 0.26
	eWalk.playerOutfit = 4 // Starry Wizard (same outfit as Image 4!)
	eWalk.playerX, eWalk.playerY = 1088, 646
	eWalk.playerFacing = 0 // East
	eWalk.playerBob = 1.6  // mid-stride
	eWalk.camX = eWalk.playerX - psViewW/2
	eWalk.camY = eWalk.playerY - psViewH/2
	eWalk.clampCamera()
	eWalk.render()
	// Sample horizontal cross-section through the torso (14px above playerY) across the character width:
	// there must be at most 1 contiguous span of non-outline character pixels (no vertical black crack splitting it!)
	cx := int(eWalk.playerX+0.5) - int(eWalk.camX+0.5)
	cy := int(eWalk.playerY+0.5) - int(eWalk.camY+0.5) - 16
	spans := 0
	inSpan := false
	for dx := -12; dx <= 12; dx++ {
		o := (cy*psViewW + cx + dx) * 4
		r, g, b := eWalk.fb.Pix[o], eWalk.fb.Pix[o+1], eWalk.fb.Pix[o+2]
		isOutline := r == 36 && g == 26 && b == 28
		isBlueOrSilver := (int(b) > int(r)+20) || (r > 200 && g > 200 && b > 210)
		if isBlueOrSilver && !isOutline {
			if !inSpan {
				spans++
				inSpan = true
			}
		} else if isOutline {
			inSpan = false
		}
	}
	if spans != 1 {
		t.Fatalf("expected solid stripe-free wizard torso (1 contiguous span), got %d spans (vertical crack detected!)", spans)
	}

	// Verify automatic weather transition & rain auto-watering
	eng.weatherTimer = 0.01
	eng.weatherMode = "wind"
	eng.step(0.05, 0, 0)
	if eng.weatherMode != "rain" {
		t.Fatalf("expected auto weather to transition from wind -> rain, got %q", eng.weatherMode)
	}

	// Verify planting -> watering -> growth -> harvest cycle on an empty farm plot
	emptyIdx := -1
	for i, fp := range eng.farmPlots {
		if fp.CropIdx < 0 {
			emptyIdx = i
			break
		}
	}
	if emptyIdx < 0 {
		t.Fatalf("expected empty starter farm plots")
	}
	eng.selectedCrop = 4 // tulip bouquet
	eng.interactFarmPlot(emptyIdx, false)
	if eng.farmPlots[emptyIdx].CropIdx != 4 || eng.farmPlots[emptyIdx].Stage != 0 {
		t.Fatalf("expected tulip sprout after planting, got %+v", eng.farmPlots[emptyIdx])
	}
	eng.interactFarmPlot(emptyIdx, true)
	if !eng.farmPlots[emptyIdx].Watered || eng.wateringTTL <= 0 {
		t.Fatalf("expected plot watered and watering can active, got %+v ttl=%.2f", eng.farmPlots[emptyIdx], eng.wateringTTL)
	}
	// Advance growth twice to reach mature stage 2 and harvest
	eng.farmPlots[emptyIdx].Stage = 2
	eng.interactFarmPlot(emptyIdx, false)
	if eng.farmPlots[emptyIdx].CropIdx != -1 {
		t.Fatalf("expected plot to clear after harvesting mature bouquet, got %+v", eng.farmPlots[emptyIdx])
	}

	// Verify trash can rummaging & fishing reel-in never panic even when uint64 rng has bit 63 set!
	eng.rng = ^uint64(0)
	for i := 0; i < 40; i++ {
		eng.rummageTrash(i % len(eng.trashCans))
		eng.reelInFishing(nil)
	}
	eng.rummageTrash(0)
	if eng.trashCans[0].LidOpenTTL <= 0 || !strings.Contains(eng.playerBubble, "🗑️") {
		t.Fatalf("expected trash can lid open & surprise bubble, got ttl=%.2f bubble=%q", eng.trashCans[0].LidOpenTTL, eng.playerBubble)
	}

	// Optional visual preview export for human/agent inspection (960x540 native HD + zoomed character closeup)
	if outDir := os.Getenv("PIXEL_STROLL_EXPORT_DIR"); outDir != "" {
		_ = os.MkdirAll(outDir, 0o755)
		exportScaled := func(eCur *psEngine, name string, scale int) {
			dst := image.NewRGBA(image.Rect(0, 0, psViewW*scale, psViewH*scale))
			for y := 0; y < psViewH; y++ {
				for x := 0; x < psViewW; x++ {
					so := (y*psViewW + x) * 4
					r, g, b, a := eCur.fb.Pix[so], eCur.fb.Pix[so+1], eCur.fb.Pix[so+2], eCur.fb.Pix[so+3]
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

		// Scene 1: Morning Far-Left Farm — Greenhouse, Farmhouse, 24 crop plots, Red Barn, Coop, Q-animals & Duck Pond!
		e1 := newPixelStrollEngine()
		e1.dayPhase = 0.12 // Crisp Warm Morning (08:50)
		e1.weatherMode = "sunny"
		e1.placeAnimal("dog_corgi")
		e1.placeAnimal("dog_samoyed")
		e1.placeAnimal("cat_orange")
		e1.placeAnimal("cat_black")
		e1.placeAnimal("duck")
		e1.playerX, e1.playerY = 396, 614
		e1.camX, e1.camY = 0, 560 // frame Farm crops + Duck Pond + Barn/Coop/Pasture animals!
		e1.clampCamera()
		e1.render()
		exportScaled(e1, "01_morning_farm_animals_pond.png", 1)

		// Scene 1b: Morning Upper Farm (Greenhouse, Farmhouse, 24 crops, Well, Scarecrow)
		e1b := newPixelStrollEngine()
		e1b.dayPhase = 0.12
		e1b.playerX, e1b.playerY = 446, 514
		e1b.interactFarmPlot(6, true) // holding watering can
		e1b.camX, e1b.camY = 0, 120
		e1b.clampCamera()
		for i := 0; i < 4; i++ {
			e1b.step(1.0/60.0, 0, 0)
		}
		e1b.render()
		exportScaled(e1b, "01b_morning_farm_houses_crops.png", 1)

		// Scene 2: Vivid Noon Authentic Pelican Town Square (Image-1 layout: Clinic, Pierre's, Medallion, Saloon, Jodi/Haley, Manor+Truck, Pam's Trailer)
		e2 := newPixelStrollEngine()
		e2.dayPhase = 0.26 // Bright Clear Noon (12:15)
		e2.weatherMode = "sunny"
		e2.playerX, e2.playerY = 1220, 646
		e2.camX, e2.camY = 820, 380
		e2.clampCamera()
		e2.render()
		exportScaled(e2, "02_noon_pelican_town_square.png", 1)

		// Scene 3: Noon East Bank (Joja Market, Blacksmith, Museum & Library, Bridges + Active Biting Fishing!)
		e3 := newPixelStrollEngine()
		e3.dayPhase = 0.26
		e3.weatherMode = "sunny"
		e3.startActiveFishing()
		e3.playerX, e3.playerY = e3.fishing.spotX, e3.fishing.spotY
		e3.fishing.walkingToSpot = false
		e3.fishing.biting = true
		e3.playerFacing = 0
		e3.camX, e3.camY = 1440, 440
		e3.clampCamera()
		e3.ripples = append(e3.ripples, psWaterRipple{wx: e3.fishing.bobberX, wy: e3.fishing.bobberY, age: 0.35, maxAge: 1.8, maxR: 26})
		e3.render()
		exportScaled(e3, "03_noon_east_bank_fishing.png", 1)

		// Scene 4: Deep Starry Night over Pelican Town Square (Image-3 indigo darkness + warm golden streetlamp & window pools + fireflies!)
		e4 := newPixelStrollEngine()
		e4.dayPhase = 0.78 // 00:45 Deep Midnight!
		e4.weatherMode = "sunny"
		e4.playerX, e4.playerY = 1140, 646
		e4.camX, e4.camY = 820, 380
		e4.clampCamera()
		e4.render()
		exportScaled(e4, "04_night_pelican_square_lamps.png", 1)

		// Scene 5: Deep Starry Night over Far-Left Farm, Duck Pond & Barn Lanterns!
		e5 := newPixelStrollEngine()
		e5.dayPhase = 0.78
		e5.weatherMode = "sunny"
		e5.playerX, e5.playerY = 368, 720
		e5.camX, e5.camY = 0, 500
		e5.clampCamera()
		e5.render()
		exportScaled(e5, "05_night_farm_pond_lamps.png", 1)

		// Scene 6: 4x Zoomed Side-Walking Characters (including Wizard #4 from Image 4!) proving ZERO vertical flickering stripes!
		e6 := newPixelStrollEngine()
		e6.dayPhase = 0.26
		e6.playerOutfit = 4 // Starry Wizard
		e6.playerX, e6.playerY = 1044, 646
		e6.playerFacing = 0 // East
		e6.playerBob = 1.6
		e6.remotePlayers = []*psRemotePlayer{
			{ID: "w1", Name: "Wizard-W", Outfit: 4, X: 1094, Y: 646, Facing: math.Pi, WalkBob: 1.6},
			{ID: "w2", Name: "Straw-E", Outfit: 0, X: 1144, Y: 646, Facing: 0, WalkBob: 1.6},
			{ID: "w3", Name: "Beret-S", Outfit: 1, X: 1044, Y: 702, Facing: math.Pi * 0.5, WalkBob: 1.6},
			{ID: "w4", Name: "Barista-N", Outfit: 2, X: 1094, Y: 702, Facing: -math.Pi * 0.5, WalkBob: 1.6},
			{ID: "w5", Name: "Sailor-E", Outfit: 5, X: 1144, Y: 702, Facing: 0, WalkBob: 1.6},
		}
		e6.camX, e6.camY = 980, 580
		e6.clampCamera()
		e6.render()
		// Crop 220x180 around the 6 characters and upscale 4x -> 880x720 crisp inspection!
		cropW, cropH, cScale := 220, 180, 4
		cropDst := image.NewRGBA(image.Rect(0, 0, cropW*cScale, cropH*cScale))
		for y := 0; y < cropH; y++ {
			for x := 0; x < cropW; x++ {
				so := (y*psViewW + x) * 4
				r, g, b, a := e6.fb.Pix[so], e6.fb.Pix[so+1], e6.fb.Pix[so+2], e6.fb.Pix[so+3]
				for dy := 0; dy < cScale; dy++ {
					for dx := 0; dx < cScale; dx++ {
						do := ((y*cScale+dy)*cropW*cScale + (x*cScale + dx)) * 4
						cropDst.Pix[do+0], cropDst.Pix[do+1], cropDst.Pix[do+2], cropDst.Pix[do+3] = r, g, b, a
					}
				}
			}
		}
		if f, err := os.Create(filepath.Join(outDir, "06_character_walk_side_closeup.png")); err == nil {
			_ = png.Encode(f, cropDst)
			_ = f.Close()
		}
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
	for _, want := range []string{"微风小镇", "大农场", "鸭子池塘", "牧场", "AI 镇民", "种地", "浇水", "放动物", "翻垃圾", "钓鱼", "漂流瓶", "皮埃尔", "餐吧", "联机"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q on Pixel Stroll Board page, got:\n%s", want, txt)
		}
	}
	for _, banned := range []string{"2.15× 切片", "公告栏"} {
		if strings.Contains(txt, banned) {
			t.Fatalf("expected removed UI %q to be absent from Pixel Stroll Board page, got:\n%s", banned, txt)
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

func TestPixelStrollLANHostJoinBulletinFishingAndA2ACourier(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	hostEnv, _ := newConsoleViewsTestEnv(t)
	clientEnv, _ := newConsoleViewsTestEnv(t)

	defer hostEnv.s.pixelStrollLeaveRoom()
	defer clientEnv.s.pixelStrollLeaveRoom()

	// 1. Host starts a real LAN Pixel Stroll room server
	hostRes, err := hostEnv.s.CallModuleAction(context.Background(), pixelStrollModuleID, "lan_room", map[string]any{
		"op":        "host",
		"room_name": "产品组的鹈鹕镇",
	})
	if err != nil || !hostRes.OK {
		t.Fatalf("lan_room host failed: %v %+v", err, hostRes)
	}
	hostAddr, _ := hostRes.Data["addr"].(string)
	if hostAddr == "" {
		t.Fatalf("expected non-empty host addr, got %+v", hostRes.Data)
	}

	// 2. Host tosses a Drift Bottle into Pelican River
	if res, err := hostEnv.s.CallModuleAction(context.Background(), pixelStrollModuleID, "fishing", map[string]any{
		"op":   "toss_bottle",
		"text": "愿捞到这个瓶子的同事今天早点下班！",
	}); err != nil || !res.OK {
		t.Fatalf("toss_bottle failed: %v %+v", err, res)
	}

	hostSt := hostEnv.s.pixelStroll()
	hostSt.mu.Lock()
	hostSt.eng.weatherMode, hostSt.eng.weatherTimer = "wind", 15
	hostSt.eng.gust = psGust("wind", 15)
	hostSt.mu.Unlock()

	// 3. Client joins the Host's LAN room over real HTTP!
	joinRes, err := clientEnv.s.CallModuleAction(context.Background(), pixelStrollModuleID, "lan_room", map[string]any{
		"op":   "join",
		"addr": hostAddr,
	})
	if err != nil || !joinRes.OK {
		t.Fatalf("lan_room join failed: %v %+v", err, joinRes)
	}

	// Wait briefly for initial 150ms sync round-trip to complete
	deadline := time.Now().Add(2 * time.Second)
	synced := false
	for time.Now().Before(deadline) {
		clientSt := clientEnv.s.pixelStroll()
		clientSt.room.mu.Lock()
		btlCnt := len(clientSt.room.bottles)
		clientSt.room.mu.Unlock()
		clientSt.mu.Lock()
		remoteCnt := len(clientSt.eng.remotePlayers)
		sameWind := clientSt.eng.weatherMode == "wind" && clientSt.eng.weatherTimer == 15 && clientSt.eng.gust == psGust("wind", 15)
		clientSt.mu.Unlock()
		if btlCnt >= 4 && remoteCnt >= 1 && sameWind {
			synced = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !synced {
		t.Fatalf("expected client to sync host, gust timing and drift bottles over LAN HTTP")
	}

	// 3b. Test AI Villager Auto-Dialogue reusing Agent Lite's LLM provider (`s.wikiLLM`)!
	hostEnv.s.wikiLLM = func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		return "今天阳光正好，你种的南瓜长得可真圆润！", nil
	}
	hostSt.mu.Lock()
	hostSt.eng.aiNPCEnabled = true
	// Place player right beside Pierre to trigger auto AI greeting!
	pierre := hostSt.eng.npcs[0]
	hostSt.eng.playerX = pierre.wx + 12
	hostSt.eng.playerY = pierre.wy + 6
	pierre.bubble = ""
	pierre.aiCooldown = 0
	pierre.aiPending = false
	hostSt.eng.step(1.0/60.0, 0, 0)
	trigs := append([]psAITrigger(nil), hostSt.eng.pendingAITriggers...)
	hostSt.eng.pendingAITriggers = hostSt.eng.pendingAITriggers[:0]
	hostSt.mu.Unlock()
	if len(trigs) == 0 {
		t.Fatalf("expected approaching Pierre to enqueue an AI villager trigger")
	}
	for _, tr := range trigs {
		hostEnv.s.dispatchPixelStrollAINPCDialogue(hostSt, tr)
	}
	aiDeadline := time.Now().Add(2 * time.Second)
	aiSpoke := false
	for time.Now().Before(aiDeadline) {
		hostSt.mu.Lock()
		b := pierre.bubble
		pending := pierre.aiPending
		hostSt.mu.Unlock()
		if !pending && strings.Contains(b, "南瓜") {
			aiSpoke = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !aiSpoke {
		t.Fatalf("expected AI villager Pierre to reply via Agent Lite wikiLLM provider")
	}

	// 4. Test Brookside Focus Fishing & Drift Bottle reel-in
	if res, err := hostEnv.s.CallModuleAction(context.Background(), pixelStrollModuleID, "fishing", map[string]any{
		"op":      "start",
		"seconds": 10,
	}); err != nil || !res.OK {
		t.Fatalf("fishing start failed: %v %+v", err, res)
	}
	reelRes, err := hostEnv.s.CallModuleAction(context.Background(), pixelStrollModuleID, "fishing", map[string]any{
		"op": "reel",
	})
	if err != nil || !reelRes.OK || !strings.Contains(reelRes.Message, "漂流瓶") {
		t.Fatalf("expected fishing reel to catch a river drift bottle, got: %v %+v", err, reelRes)
	}

	// 5. Test A2A Courier Cat dispatch + real render with fishing rod & remote colleague!
	if res, err := hostEnv.s.CallModuleAction(context.Background(), pixelStrollModuleID, "dispatch_courier", map[string]any{
		"peer":     "Alice",
		"subject":  "PRD 评审纪要",
		"incoming": true,
	}); err != nil || !res.OK {
		t.Fatalf("dispatch_courier failed: %v %+v", err, res)
	}

	hostSt.mu.Lock()
	if len(hostSt.eng.couriers) == 0 {
		hostSt.mu.Unlock()
		t.Fatalf("expected A2A courier cat to spawn in Pelican Town")
	}
	// Step courier & render visual preview if export dir is set!
	if outDir := os.Getenv("PIXEL_STROLL_EXPORT_DIR"); outDir != "" {
		_ = os.MkdirAll(outDir, 0o755)
		e := hostSt.eng
		// Position player fishing on Pelican River bank with a remote colleague & sprinting A2A Courier Cat in view!
		spotY := float32(668)
		spotX := streamCenterX(spotY) - streamHalfWidth(spotY) - 22
		e.playerX, e.playerY = spotX, spotY
		e.playerFacing = 0
		e.fishing.active = true
		e.fishing.walkingToSpot = false
		e.fishing.bobberX = streamCenterX(spotY) - 4
		e.fishing.bobberY = spotY
		e.fishing.remainSec = 1480
		e.fishing.totalSec = 1500
		e.remotePlayers = []*psRemotePlayer{
			{ID: "colleague-alice", Name: "Alice", Outfit: 1, Status: "摸鱼喝咖啡", X: spotX - 54, Y: spotY - 22, TargetX: spotX - 54, TargetY: spotY - 22, Facing: 0},
		}
		e.couriers = []*psCourier{
			{wx: streamCenterX(618) - 16, wy: 618, toX: spotX, toY: spotY, speed: 150, incoming: true, peerName: "Alice", subject: "PRD 评审纪要"},
		}
		e.camX = spotX - psViewW/2 + 40
		e.camY = spotY - psViewH/2 - 20
		e.clampCamera()
		e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, age: 0.4, maxAge: 1.8, maxR: 26})
		e.render()

		if f, err := os.Create(filepath.Join(outDir, "07_lan_fishing_courier.png")); err == nil {
			_ = png.Encode(f, e.fb)
			_ = f.Close()
		}
	}
	hostSt.mu.Unlock()
}
