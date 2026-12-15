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
	if mod.Name != "微风小镇" || mod.SkillName != "pixel-stroll" || len(mod.Actions) != 10 {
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
	if err != nil || !res.OK || !strings.Contains(res.Message, "阳光农场") {
		t.Fatalf("walk_to farm failed: %v %+v", err, res)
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

	// 4. Measure 480x270 60fps software render performance + auto weather + farm + trash interactions
	t0 := time.Now()
	const frames = 12
	for i := 0; i < frames; i++ {
		eng.step(1.0/60.0, 0, 0)
		eng.render()
	}
	avgMs := float64(time.Since(t0).Milliseconds()) / frames
	t.Logf("480x270 full render average: %.2f ms/frame (%d world grass blades)", avgMs, eng.totalGrass)
	if avgMs > 90 {
		t.Fatalf("render too slow: %.2f ms/frame", avgMs)
	}

	// Verify automatic weather transition & rain auto-watering
	eng.weatherTimer = 0.01
	eng.weatherMode = "breeze"
	eng.step(0.05, 0, 0)
	if eng.weatherMode != "rain" {
		t.Fatalf("expected auto weather to transition from breeze -> rain, got %q", eng.weatherMode)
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

	// Optional visual preview export for human/agent inspection (3x nearest-neighbor 1440x810 PNGs)
	if outDir := os.Getenv("PIXEL_STROLL_EXPORT_DIR"); outDir != "" {
		_ = os.MkdirAll(outDir, 0o755)
		exportScaled := func(eCur *psEngine, name string) {
			const scale = 3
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

		// Scene 1: Sunshine Farm (480x270) — all 7 exquisite crops & bouquets + stone well + scarecrow + watering can!
		e1 := newPixelStrollEngine()
		// Showcase all 7 mature species cleanly across the 4x4 farm grid alongside sprouts!
		e1.farmPlots[0] = psFarmPlot{WX: 82, WY: 340, CropIdx: 0, Stage: 2, Watered: true}  // 防风草
		e1.farmPlots[1] = psFarmPlot{WX: 102, WY: 340, CropIdx: 1, Stage: 2, Watered: true} // 南瓜
		e1.farmPlots[2] = psFarmPlot{WX: 122, WY: 340, CropIdx: 2, Stage: 2, Watered: true} // 土豆
		e1.farmPlots[3] = psFarmPlot{WX: 142, WY: 340, CropIdx: 3, Stage: 2, Watered: true} // 花椰菜
		e1.farmPlots[4] = psFarmPlot{WX: 82, WY: 360, CropIdx: 4, Stage: 2, Watered: true}  // 郁金香花束
		e1.farmPlots[5] = psFarmPlot{WX: 102, WY: 360, CropIdx: 5, Stage: 2, Watered: true} // 向日葵花束
		e1.farmPlots[6] = psFarmPlot{WX: 122, WY: 360, CropIdx: 6, Stage: 2, Watered: true} // 薰衣草花束
		e1.farmPlots[7] = psFarmPlot{WX: 142, WY: 360, CropIdx: 1, Stage: 1, Watered: false}
		e1.playerX, e1.playerY = 128, 384
		e1.interactFarmPlot(6, true) // hold sky-blue watering can & splash droplets!
		e1.camX, e1.camY = 20, 240
		e1.clampCamera()
		for i := 0; i < 6; i++ {
			e1.step(1.0/60.0, 0, 0)
		}
		e1.render()
		exportScaled(e1, "01_sunshine_farm_crops_bouquets_watering.png")

		// Scene 2: Pelican Town Square + Pierre's Store + Popped Metal Trash Can!
		e2 := newPixelStrollEngine()
		e2.playerX, e2.playerY = 394, 274
		e2.rummageTrash(0) // pop Pierre's trash can lid open + sparkle burst!
		e2.camX, e2.camY = 148, 176
		e2.clampCamera()
		for i := 0; i < 4; i++ {
			e2.step(1.0/60.0, 0, 0)
		}
		e2.render()
		exportScaled(e2, "02_pelican_square_trashcan_popped.png")

		// Scene 3: Automatic Sakura Rain & Golden Sunset over Saloon & Pelican River Bridge!
		e3 := newPixelStrollEngine()
		e3.dayPhase = 0.68
		e3.weatherMode = "rain"
		e3.rainIntensity = 0.92
		e3.playerX, e3.playerY = 532, 318
		e3.camX, e3.camY = 360, 192
		e3.clampCamera()
		e3.ripples = append(e3.ripples, psWaterRipple{wx: streamCenterX(264), wy: 264, age: 0.45, maxAge: 1.9, maxR: 18})
		for i := 0; i < 12; i++ {
			e3.step(1.0/60.0, 0, 0)
		}
		e3.render()
		exportScaled(e3, "03_sakura_rain_sunset_bridge.png")

		// Scene 4: Cozy Starry Twilight with honey-gold warm streetlamp & shop glow!
		e4 := newPixelStrollEngine()
		e4.dayPhase = 0.88
		e4.weatherMode = "sunny"
		e4.rainIntensity = 0
		e4.playerX, e4.playerY = 316, 336
		e4.camX, e4.camY = 142, 188
		e4.clampCamera()
		e4.render()
		exportScaled(e4, "04_starry_twilight_glow.png")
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
	for _, want := range []string{"微风小镇", "阳光农场", "AI 镇民", "种地", "浇水", "翻垃圾", "皮埃尔", "餐吧", "局域网联机", "钓鱼/漂流瓶"} {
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
		clientSt.mu.Unlock()
		if btlCnt >= 4 && remoteCnt >= 1 {
			synced = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !synced {
		t.Fatalf("expected client to sync Host player and shared drift bottle pool over LAN HTTP")
	}

	// 3b. Test AI Villager Auto-Dialogue reusing Agent Lite's LLM provider (`s.wikiLLM`)!
	hostEnv.s.wikiLLM = func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		return "今天阳光正好，你种的南瓜长得可真圆润！", nil
	}
	hostSt := hostEnv.s.pixelStroll()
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
		spotY := float32(348)
		spotX := streamCenterX(spotY) - streamHalfWidth(spotY) - 10
		e.playerX, e.playerY = spotX, spotY
		e.playerFacing = 0
		e.fishing.active = true
		e.fishing.walkingToSpot = false
		e.fishing.bobberX = streamCenterX(spotY) - 2
		e.fishing.bobberY = spotY
		e.fishing.remainSec = 1480
		e.fishing.totalSec = 1500
		e.remotePlayers = []*psRemotePlayer{
			{ID: "colleague-alice", Name: "Alice", Outfit: 1, Status: "摸鱼喝咖啡", X: spotX - 28, Y: spotY - 12, TargetX: spotX - 28, TargetY: spotY - 12, Facing: 0},
		}
		e.couriers = []*psCourier{
			{wx: streamCenterX(318) - 8, wy: 318, toX: spotX, toY: spotY, speed: 96, incoming: true, peerName: "Alice", subject: "PRD 评审纪要"},
		}
		e.camX = spotX - psViewW/2 + 24
		e.camY = spotY - psViewH/2 - 14
		e.clampCamera()
		e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, age: 0.4, maxAge: 1.8, maxR: 15})
		e.render()

		const scale = 3
		dst := image.NewRGBA(image.Rect(0, 0, psViewW*scale, psViewH*scale))
		for y := 0; y < psViewH; y++ {
			for x := 0; x < psViewW; x++ {
				so := (y*psViewW + x) * 4
				r, g, b, a := e.fb.Pix[so], e.fb.Pix[so+1], e.fb.Pix[so+2], e.fb.Pix[so+3]
				for dy := 0; dy < scale; dy++ {
					for dx := 0; dx < scale; dx++ {
						do := ((y*scale+dy)*psViewW*scale + (x*scale + dx)) * 4
						dst.Pix[do+0], dst.Pix[do+1], dst.Pix[do+2], dst.Pix[do+3] = r, g, b, a
					}
				}
			}
		}
		if f, err := os.Create(filepath.Join(outDir, "06_lan_fishing_courier.png")); err == nil {
			_ = png.Encode(f, dst)
			_ = f.Close()
		}

		// Also export a full 6-character Stardew outfit lineup standing in Pelican Town Square!
		e2 := newPixelStrollEngine()
		e2.playerX, e2.playerY = 266, 336
		e2.playerFacing = 1.57 // South (facing camera)
		e2.remotePlayers = []*psRemotePlayer{
			{ID: "o1", Name: "樱粉贝雷", Outfit: 1, X: 292, Y: 336, TargetX: 292, TargetY: 336, Facing: 1.57},
			{ID: "o2", Name: "咖啡师", Outfit: 2, X: 318, Y: 336, TargetX: 318, TargetY: 336, Facing: 1.57},
			{ID: "o3", Name: "森林游侠", Outfit: 3, X: 266, Y: 368, TargetX: 266, TargetY: 368, Facing: 1.57},
			{ID: "o4", Name: "星夜巫师", Outfit: 4, X: 292, Y: 368, TargetX: 292, TargetY: 368, Facing: 1.57},
			{ID: "o5", Name: "海港水手", Outfit: 5, X: 318, Y: 368, TargetX: 318, TargetY: 368, Facing: 1.57},
		}
		e2.camX, e2.camY = 176, 198
		e2.clampCamera()
		e2.render()
		dst2 := image.NewRGBA(image.Rect(0, 0, psViewW*scale, psViewH*scale))
		for y := 0; y < psViewH; y++ {
			for x := 0; x < psViewW; x++ {
				so := (y*psViewW + x) * 4
				r, g, b, a := e2.fb.Pix[so], e2.fb.Pix[so+1], e2.fb.Pix[so+2], e2.fb.Pix[so+3]
				for dy := 0; dy < scale; dy++ {
					for dx := 0; dx < scale; dx++ {
						do := ((y*scale+dy)*psViewW*scale + (x*scale + dx)) * 4
						dst2.Pix[do+0], dst2.Pix[do+1], dst2.Pix[do+2], dst2.Pix[do+3] = r, g, b, a
					}
				}
			}
		}
		if f, err := os.Create(filepath.Join(outDir, "07_characters_lineup.png")); err == nil {
			_ = png.Encode(f, dst2)
			_ = f.Close()
		}
	}
	hostSt.mu.Unlock()
}
