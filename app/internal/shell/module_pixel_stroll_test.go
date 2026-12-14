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
	if mod.Name != "微风小镇" || mod.SkillName != "pixel-stroll" || len(mod.Actions) != 9 {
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
	for _, want := range []string{"微风小镇", "2.15× 切片", "皮埃尔", "餐吧", "农舍", "铁匠铺", "局域网联机", "公告栏", "垂钓/漂流瓶"} {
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

	// 2. Host posts a shared Bulletin Board note & tosses a Drift Bottle into Pelican River
	if res, err := hostEnv.s.CallModuleAction(context.Background(), pixelStrollModuleID, "bulletin", map[string]any{
		"op":   "post",
		"text": "下午三点拼霸王茶姬！",
	}); err != nil || !res.OK {
		t.Fatalf("bulletin post failed: %v %+v", err, res)
	}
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
		hasNote := false
		for _, n := range clientSt.room.notes {
			if strings.Contains(n.Text, "霸王茶姬") {
				hasNote = true
				break
			}
		}
		clientSt.room.mu.Unlock()
		clientSt.mu.Lock()
		remoteCnt := len(clientSt.eng.remotePlayers)
		clientSt.mu.Unlock()
		if hasNote && remoteCnt >= 1 {
			synced = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !synced {
		t.Fatalf("expected client to sync Host player and shared bulletin note over LAN HTTP")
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

	hostSt := hostEnv.s.pixelStroll()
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
