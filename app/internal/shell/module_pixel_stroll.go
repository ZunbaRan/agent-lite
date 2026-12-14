package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// ==================== BUILT-IN MODULE: 微风小镇 (PIXEL STROLL) ====================
//
// A cozy, Stardew-Valley-inspired pixel strolling village built on Agent Lite's
// pluggable Module Harness — zero 3D engine, pure 2D 384x216 nearest-neighbor
// pixel canvas combining:
//   - Multi-part Sprite Stacking voxel houses, sakura/pine trees, wooden bridge,
//     streetlamps, windsock, villagers, and orange cat sharing one physical
//     depth buffer (depth = y*cosE + z*sinE) + live 2.15x vertical slice-explosion.
//   - ~40k fixed-root directional grass blades driven by a unified vector wind
//     field (spring traveling waves, Kajiya-Kay golden crests, footstep parting,
//     V = m/(1+0.68m) warm lamp lighting, world-locked 4x4 Bayer dithering).
//   - 5-layer cobblestone mountain stream with strict water mask (zero grass in
//     water, zero ripples on land) & drifting stepped cloud shadows.
//   - Dedicated Board page (`pixel-stroll` / `town`) + 1-click Tear-Out floating
//     desktop card (`surface:module:pixel-stroll/town`), WASD/Arrows + click-to-walk,
//     and tamper-proof isolated persistence under `<workspace>/modules_data/pixel-stroll/stroll.json`.

const (
	pixelStrollModuleID  = "pixel-stroll"
	pixelStrollPageID    = "town"
	pixelStrollSurfaceID = "module:pixel-stroll/town"
)

func init() {
	registerBuiltinModuleInstaller(func(s *Shell) {
		s.RegisterModule(s.pixelStrollModuleWithShell())
	})
}

type pixelStrollPersisted struct {
	PlayerX    float32 `json:"player_x"`
	PlayerY    float32 `json:"player_y"`
	Outfit     int     `json:"outfit"`
	TimeMode   string  `json:"time_mode"`
	WindMode   string  `json:"wind_mode"`
	TotalSteps int     `json:"total_steps"`
}

type pixelStrollState struct {
	mu           sync.Mutex
	initialized  bool
	eng          *psEngine
	bmp          *ui.Bitmap
	lastFrameAt  time.Time
	lastSaveAt   time.Time
	savedSteps   int
	pointerDown  bool
	lastDragWalk time.Time

	// Fitted 16:9 image rect inside canvas element for exact click -> 384x216 mapping.
	imgRelX float32
	imgRelY float32
	imgRelW float32
	imgRelH float32

	// Held movement keys for smooth WASD / Arrow strolling.
	keyUp    bool
	keyDown  bool
	keyLeft  bool
	keyRight bool
}

var (
	pixelStrollMu  sync.Mutex
	pixelStrollMap = map[*Shell]*pixelStrollState{}
)

func (s *Shell) pixelStroll() *pixelStrollState {
	pixelStrollMu.Lock()
	defer pixelStrollMu.Unlock()
	st, ok := pixelStrollMap[s]
	if !ok {
		st = &pixelStrollState{}
		pixelStrollMap[s] = st
	}
	st.ensureInitialized(s)
	return st
}

func pixelStrollStorePath(s *Shell) string {
	dir := s.moduleDataDir(pixelStrollModuleID)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "stroll.json")
}

func (st *pixelStrollState) ensureInitialized(s *Shell) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.initialized {
		return
	}
	st.initialized = true
	st.eng = newPixelStrollEngine()
	st.lastFrameAt = time.Now()
	st.lastSaveAt = time.Now()

	if p := pixelStrollStorePath(s); p != "" {
		if raw, err := os.ReadFile(p); err == nil {
			var saved pixelStrollPersisted
			if json.Unmarshal(raw, &saved) == nil {
				if saved.PlayerX >= 30 && saved.PlayerX < psWorldW-30 &&
					saved.PlayerY >= 40 && saved.PlayerY < psWorldH-30 &&
					st.eng.canWalk(saved.PlayerX, saved.PlayerY) {
					st.eng.playerX = saved.PlayerX
					st.eng.playerY = saved.PlayerY
					st.eng.camX = saved.PlayerX - psViewW/2
					st.eng.camY = saved.PlayerY - psViewH/2
					st.eng.clampCamera()
				}
				if saved.Outfit >= 0 && saved.Outfit < len(st.eng.charModels) {
					st.eng.playerOutfit = saved.Outfit
				}
				switch saved.TimeMode {
				case "morning", "noon", "sunset":
					st.eng.timeMode = saved.TimeMode
				}
				switch saved.WindMode {
				case "gentle", "breeze", "gust":
					st.eng.windMode = saved.WindMode
				}
				if saved.TotalSteps > 0 {
					st.eng.totalSteps = saved.TotalSteps
					st.savedSteps = saved.TotalSteps
				}
				st.eng.updateNearbyLandmark()
			}
		}
	}
	// Render first frame eagerly so Bitmap has valid pixels immediately.
	st.eng.render()
}

func (st *pixelStrollState) persistLocked(s *Shell) {
	p := pixelStrollStorePath(s)
	if p == "" || st.eng == nil {
		return
	}
	payload := pixelStrollPersisted{
		PlayerX:    st.eng.playerX,
		PlayerY:    st.eng.playerY,
		Outfit:     st.eng.playerOutfit,
		TimeMode:   st.eng.timeMode,
		WindMode:   st.eng.windMode,
		TotalSteps: st.eng.totalSteps,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, data, 0o600)
	st.lastSaveAt = time.Now()
	st.savedSteps = st.eng.totalSteps
}

func (st *pixelStrollState) setKey(ev ui.KeyEvent, down bool) bool {
	k := ev.Physical
	if k == ui.KeyUnknown {
		k = ev.Key
	}
	switch k {
	case ui.KeyW, ui.KeyUp:
		st.keyUp = down
		return true
	case ui.KeyS, ui.KeyDown:
		st.keyDown = down
		return true
	case ui.KeyA, ui.KeyLeft:
		st.keyLeft = down
		return true
	case ui.KeyD, ui.KeyRight:
		st.keyRight = down
		return true
	case ui.KeySpace, ui.KeyE:
		if down && !ev.Repeat && st.eng != nil {
			st.eng.triggerWave()
		}
		return true
	case ui.KeyX:
		if down && !ev.Repeat && st.eng != nil {
			st.toggleSliceLocked()
		}
		return true
	}
	return false
}

func (st *pixelStrollState) toggleSliceLocked() {
	if st.eng.sliceTarget > 1.5 {
		st.eng.sliceTarget = 1.0
		st.eng.playerBubble = "合回正常视角"
	} else {
		st.eng.sliceTarget = 2.15
		st.eng.playerBubble = "2.15× 切片拆解！纯 2D 体素层"
	}
	st.eng.playerBubTTL = 3.2
}

func (st *pixelStrollState) clearKeysLocked() {
	st.keyUp = false
	st.keyDown = false
	st.keyLeft = false
	st.keyRight = false
}

func (s *Shell) pixelStrollInvalidate() {
	if s.panel != nil {
		s.panel.Update(func() {
			s.invalidate()
			if s.console.win != nil && s.console.win.IsVisible() {
				s.console.win.Update(func() {})
			}
		})
		return
	}
	s.invalidate()
}

// ==================== MODULE REGISTRATION & NATIVE ACTIONS ====================

func pixelStrollModuleDefinition() AgentLiteModule {
	return AgentLiteModule{
		ID:          pixelStrollModuleID,
		Name:        "微风小镇",
		Version:     "1.0.0",
		Author:      "Agent Lite",
		Description: "复刻星露谷物语「鹈鹕镇」地图的 384×216 纯 2D 体素切片与动态草海漫步小镇：逛皮埃尔杂货店、星之果实餐吧、柳树巷农舍、克林特铁匠铺与喷泉公园，支持 WASD/点击散步与 2.15× 切片拆解。",
		Enabled:     true,
		SkillName:   "pixel-stroll",
		SkillMarkdown: `# 微风小镇 (pixel-stroll)
通过 ` + "`module_control`" + ` 操控像素漫步小镇（鹈鹕镇）模块（禁止直接读写 ` + "`modules_data/pixel-stroll/`" + `）：
- ` + "`status`" + `：查看角色当前所在位置、附近地标、步数、天色、风力与装扮。
- ` + "`walk_to`" + `：参数 ` + "`place`" + `（` + "`plaza`" + ` 镇广场 / ` + "`pierres`" + ` 皮埃尔杂货店 / ` + "`clinic`" + ` 哈维诊所 / ` + "`saloon`" + ` 星之果实餐吧 / ` + "`farmhouse`" + ` 柳树巷农舍 / ` + "`bridge`" + ` 木桥 / ` + "`blacksmith`" + ` 铁匠铺 / ` + "`fountain`" + ` 喷泉公园 / ` + "`windsock`" + ` 樱花风向草坡），让小人漫步前往该地标。
- ` + "`set_atmosphere`" + `：参数 ` + "`time`" + `（` + "`morning`" + ` / ` + "`noon`" + ` / ` + "`sunset`" + `）、` + "`wind`" + `（` + "`gentle`" + ` / ` + "`breeze`" + ` / ` + "`gust`" + `）、` + "`slice_view`" + `（bool，切换 2.15× 垂直体素切片拆解）。
- ` + "`set_outfit`" + `：参数 ` + "`outfit`" + `（0=草帽旅人 / 1=樱粉开衫 / 2=暖棕围裙 / 3=森林斗篷），切换角色穿搭。
- ` + "`say`" + `：参数 ` + "`text`" + `，让小人在小镇里冒出一句气泡感叹并扬起花瓣。
- 打开看板内页：` + "`module_control(action:\"open_page\", module_id:\"pixel-stroll\", page_id:\"town\")`" + `；或用 ` + "`open_fragment(\"surface:module:pixel-stroll/town\")`" + ` 弹出桌面悬浮小镇卡片。`,
		Actions: []ModuleActionSpec{
			{Name: "status", Description: "查看微风小镇（鹈鹕镇）当前所在位置、附近地标、漫步步数与天气氛围", ReadOnly: true},
			{Name: "walk_to", Description: "让小人漫步前往鹈鹕镇地标（plaza/pierres/clinic/saloon/farmhouse/bridge/blacksmith/fountain/windsock）", ParamsHint: `{"place":"pierres"}`},
			{Name: "set_atmosphere", Description: "切换小镇天色（morning/noon/sunset）、风场（gentle/breeze/gust）或 2.15× 切片拆解视图", ParamsHint: `{"time":"sunset","wind":"breeze","slice_view":false}`},
			{Name: "set_outfit", Description: "切换小人像素穿搭（0-3）", ParamsHint: `{"outfit":2}`},
			{Name: "say", Description: "让小人在小镇头顶冒出气泡并扬起樱花瓣", ParamsHint: `{"text":"去星之果实餐吧逛逛！"}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:       pixelStrollPageID,
				Title:    "微风小镇",
				Subtitle: "384×216 纯 2D 像素体素切片与动态草海漫步小镇",
				RenderPage: func(s *Shell) {
					s.renderPixelStrollPage()
				},
			},
		},
		HandleAction: func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return ModuleActionResult{}, fmt.Errorf("pixel-stroll action %q invoked without bound shell", action)
		},
	}
}

func (s *Shell) pixelStrollModuleWithShell() AgentLiteModule {
	m := pixelStrollModuleDefinition()
	m.HandleAction = func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
		return s.handlePixelStrollAction(action, payload)
	}
	return m
}

var pixelStrollOutfitNames = []string{"草帽旅人", "蓝围裙", "樱粉开衫", "暖阳毛衣"}

func (s *Shell) handlePixelStrollAction(action string, payload map[string]any) (ModuleActionResult, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	st := s.pixelStroll()
	switch strings.TrimSpace(action) {
	case "status":
		st.mu.Lock()
		e := st.eng
		data := map[string]any{
			"landmark":     e.nearLandmark,
			"hint":         e.nearHint,
			"x":            int(e.playerX),
			"y":            int(e.playerY),
			"total_steps":  e.totalSteps,
			"grass_blades": e.totalGrass,
			"time_mode":    e.timeMode,
			"wind_mode":    e.windMode,
			"slice_view":   e.sliceTarget > 1.5,
			"outfit":       e.playerOutfit,
			"outfit_name":  pixelStrollOutfitNames[e.playerOutfit%len(pixelStrollOutfitNames)],
		}
		msg := fmt.Sprintf("当前正漫步在「%s」（累计 %d 步 · %d 根动态草丝 · 天色 %s · 风力 %s）",
			e.nearLandmark, e.totalSteps, e.totalGrass, e.timeMode, e.windMode)
		st.mu.Unlock()
		return ModuleActionResult{OK: true, Message: msg, Data: data}, nil

	case "walk_to":
		place, _ := payload["place"].(string)
		if strings.TrimSpace(place) == "" {
			return ModuleActionResult{}, fmt.Errorf("place is required for walk_to")
		}
		st.mu.Lock()
		name, ok := st.eng.walkToLandmark(place)
		if ok {
			st.eng.playerBubble = "去「" + name + "」逛逛～"
			st.eng.playerBubTTL = 3.2
		}
		st.mu.Unlock()
		if !ok {
			return ModuleActionResult{}, fmt.Errorf("unknown landmark %q (available: plaza, pierres, clinic, saloon, farmhouse, bridge, blacksmith, fountain, windsock)", place)
		}
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("小人已经迈步前往「%s」啦！", name),
			Data:    map[string]any{"landmark": name},
		}, nil

	case "set_atmosphere":
		st.mu.Lock()
		if tMode, ok := payload["time"].(string); ok {
			switch strings.ToLower(strings.TrimSpace(tMode)) {
			case "morning", "春晨":
				st.eng.timeMode = "morning"
			case "noon", "晴午":
				st.eng.timeMode = "noon"
			case "sunset", "金暮", "dusk":
				st.eng.timeMode = "sunset"
			}
		}
		if wMode, ok := payload["wind"].(string); ok {
			switch strings.ToLower(strings.TrimSpace(wMode)) {
			case "gentle", "calm", "微风":
				st.eng.windMode = "gentle"
			case "breeze", "春风":
				st.eng.windMode = "breeze"
			case "gust", "gusty", "阵风":
				st.eng.windMode = "gust"
			}
		}
		if sv, ok := payload["slice_view"].(bool); ok {
			if sv {
				st.eng.sliceTarget = 2.15
			} else {
				st.eng.sliceTarget = 1.0
			}
		}
		st.persistLocked(s)
		tMode, wMode, sv := st.eng.timeMode, st.eng.windMode, st.eng.sliceTarget > 1.5
		st.mu.Unlock()
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已切换小镇氛围：天色=%s · 风场=%s · 切片拆解=%v", tMode, wMode, sv),
			Data:    map[string]any{"time": tMode, "wind": wMode, "slice_view": sv},
		}, nil

	case "set_outfit":
		idx := koiAsInt(payload["outfit"], -1)
		st.mu.Lock()
		if idx < 0 {
			idx = (st.eng.playerOutfit + 1) % len(st.eng.charModels)
		}
		idx = idx % len(st.eng.charModels)
		st.eng.playerOutfit = idx
		name := pixelStrollOutfitNames[idx%len(pixelStrollOutfitNames)]
		st.eng.playerBubble = "换上「" + name + "」啦！"
		st.eng.playerBubTTL = 2.8
		st.persistLocked(s)
		st.mu.Unlock()
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: "已换上穿搭「" + name + "」",
			Data:    map[string]any{"outfit": idx, "outfit_name": name},
		}, nil

	case "say":
		text, _ := payload["text"].(string)
		text = strings.TrimSpace(text)
		if text == "" {
			return ModuleActionResult{}, fmt.Errorf("text is required for say")
		}
		if rs := []rune(text); len(rs) > 36 {
			text = string(rs[:36]) + "…"
		}
		st.mu.Lock()
		st.eng.triggerWave()
		st.eng.playerBubble = text
		st.eng.playerBubTTL = 4.2
		st.mu.Unlock()
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("小人在微风小镇说出了「%s」", text),
			Data:    map[string]any{"text": text},
		}, nil

	default:
		return ModuleActionResult{}, fmt.Errorf("unknown pixel-stroll action %q", action)
	}
}

// ==================== UI RENDERER (BOARD PAGE + FLOATING CARD) ====================

func (s *Shell) renderPixelStrollPage() {
	st := s.pixelStroll()
	host := s.currentSurfaceHost()
	compact := host == HostFloatingCard

	st.mu.Lock()
	e := st.eng
	nearLandmark := e.nearLandmark
	nearHint := e.nearHint
	totalSteps := e.totalSteps
	totalGrass := e.totalGrass
	timeMode := e.timeMode
	windMode := e.windMode
	sliceActive := e.sliceTarget > 1.5
	outfitIdx := e.playerOutfit % len(pixelStrollOutfitNames)
	st.mu.Unlock()

	renderBody := func() {
		// 1. Slim Quiet M3E status & utility bar above the 384x216 viewport
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			s.consolePill("📍 "+nearLandmark, theme.SurfaceContainer, theme.Ink)
			s.consolePill(fmt.Sprintf("👣 %d 步", totalSteps), theme.SurfaceContainer, theme.Ink2)
			if !compact {
				s.consolePill(fmt.Sprintf("🌿 %d 根动态草丝 · 384×216", totalGrass), theme.SurfaceLow, theme.Ink3)
			}

			ui.Spacer()

			sliceLbl := "2.15× 切片"
			if sliceActive {
				sliceLbl = "✓ 2.15× 切片中"
			}
			s.consoleQuietBtn("ps-slice-btn", sliceLbl, func() {
				st.mu.Lock()
				st.toggleSliceLocked()
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})

			s.consoleQuietBtn("ps-outfit-btn", "🎒 "+pixelStrollOutfitNames[outfitIdx], func() {
				st.mu.Lock()
				st.eng.playerOutfit = (st.eng.playerOutfit + 1) % len(st.eng.charModels)
				st.eng.playerBubble = "换上「" + pixelStrollOutfitNames[st.eng.playerOutfit] + "」啦！"
				st.eng.playerBubTTL = 2.6
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})

			if !compact {
				s.renderTearOutBtn(pixelStrollSurfaceID, "ps-pop-card")
			}
		})

		// 2. Crisp nearest-neighbor 384x216 pixel viewport (WASD / Arrows + Click-to-walk)
		vpH := float32(396)
		if compact {
			vpH = 286
		}
		ui.Box().Key("ps-viewport").Style(
			style.Width(style.Fill), style.Height(vpH), style.Radius(16),
			style.Background(style.Hex("#1E2C22")),
			style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Cursor(style.CursorPointer),
		).Focusable().Role(ui.RoleButton).
			Label(s.tr("微风小镇像素画布（点击漫步或投石激水，WASD/方向键行走，空格扬花瓣）", "Breeze Town pixel canvas (click to stroll or skip pebbles, WASD/Arrows to walk, Space to wave)")).
			OnPointer(func(ev ui.PointerEvent) {
				st.mu.Lock()
				defer st.mu.Unlock()
				switch ev.Kind {
				case ui.PointerPress:
					if ev.Button == 0 {
						st.pointerDown = true
						st.lastDragWalk = time.Now()
						if sx, sy, ok := st.mapPointerToViewLocked(ev.X, ev.Y); ok {
							st.eng.clickWorld(sx, sy)
						}
					}
				case ui.PointerMove:
					if st.pointerDown && time.Since(st.lastDragWalk) >= 85*time.Millisecond {
						st.lastDragWalk = time.Now()
						if sx, sy, ok := st.mapPointerToViewLocked(ev.X, ev.Y); ok {
							st.eng.clickWorld(sx, sy)
						}
					}
				case ui.PointerRelease, ui.PointerCancel:
					st.pointerDown = false
				}
			}).
			OnKey(func(ev ui.KeyEvent) bool {
				st.mu.Lock()
				took := st.setKey(ev, true)
				st.mu.Unlock()
				return took
			}).
			OnKeyUp(func(ev ui.KeyEvent) bool {
				st.mu.Lock()
				took := st.setKey(ev, false)
				st.mu.Unlock()
				return took
			}).
			Draw(func(p *ui.Painter, r ui.Rect) {
				s.paintPixelStrollViewport(p, r, st)
			})

		// 3. Quick stroll destinations (click to casually stroll down the street!)
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("去逛逛：", "Stroll:")).Style(style.FontSize(curLook().Type.Meta), style.TextColor(theme.Ink3))
			dests := []struct {
				id    string
				label string
			}{
				{"plaza", "🏛️ 镇广场"},
				{"pierres", "🏪 皮埃尔"},
				{"saloon", "🍺 餐吧"},
				{"farmhouse", "🏡 农舍"},
				{"bridge", "🌉 木桥"},
				{"blacksmith", "⚒️ 铁匠铺"},
				{"fountain", "⛲ 喷泉"},
			}
			for _, d := range dests {
				d := d
				s.consoleGhostBtn("ps-go-"+d.id, d.label, func() {
					st.mu.Lock()
					if name, ok := st.eng.walkToLandmark(d.id); ok {
						st.eng.playerBubble = "去「" + name + "」逛逛～"
						st.eng.playerBubTTL = 2.8
					}
					st.mu.Unlock()
					s.pixelStrollInvalidate()
				})
			}
			if !compact {
				ui.Spacer()
				s.consoleGhostBtn("ps-wave-btn", "🌸 扬花瓣 (Space)", func() {
					st.mu.Lock()
					st.eng.triggerWave()
					st.mu.Unlock()
				})
			}
		})

		// 4. Atmosphere (Morning / Noon / Sunset) + Wind Field controls
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			timeLabels := []string{"春晨", "晴午", "金暮"}
			timeKeys := []string{"morning", "noon", "sunset"}
			tIdx := 1
			for i, k := range timeKeys {
				if k == timeMode {
					tIdx = i
					break
				}
			}
			s.consoleFilterChips("ps-time-chips", timeLabels, tIdx, func(i int) {
				st.mu.Lock()
				st.eng.timeMode = timeKeys[i]
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})

			windLabels := []string{"微风", "春风", "阵风"}
			windKeys := []string{"gentle", "breeze", "gust"}
			wIdx := 1
			for i, k := range windKeys {
				if k == windMode {
					wIdx = i
					break
				}
			}
			s.consoleFilterChips("ps-wind-chips", windLabels, wIdx, func(i int) {
				st.mu.Lock()
				st.eng.windMode = windKeys[i]
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})

			if !compact {
				ui.Spacer()
				ui.Text(nearHint).Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
		})
	}

	if compact {
		ui.Column().Key("pixel-stroll-card").Style(style.Width(style.Fill), style.Gap(8), style.Padding(2, 0)).Children(renderBody)
		return
	}
	s.consoleCard("pixel-stroll-main-card", renderBody)
}

func (st *pixelStrollState) mapPointerToViewLocked(ex, ey float32) (sx, sy float32, ok bool) {
	if st.imgRelW <= 1 || st.imgRelH <= 1 {
		return 0, 0, false
	}
	u := (ex - st.imgRelX) / st.imgRelW
	v := (ey - st.imgRelY) / st.imgRelH
	if u < 0 || u > 1 || v < 0 || v > 1 {
		return 0, 0, false
	}
	return u * psViewW, v * psViewH, true
}

type psSpeechOverlay struct {
	text    string
	sx, sy  float32
	isSelf  bool
	ttlFrac float32
}

func (s *Shell) paintPixelStrollViewport(p *ui.Painter, r ui.Rect, st *pixelStrollState) {
	if r.W <= 8 || r.H <= 8 {
		return
	}
	now := p.Now()
	if now.IsZero() {
		now = time.Now()
	}

	// Compute crisp 16:9 letterboxed/fitted rect inside r
	const aspect = float32(psViewW) / float32(psViewH)
	imgW := r.W
	imgH := imgW / aspect
	if imgH > r.H {
		imgH = r.H
		imgW = imgH * aspect
	}
	imgRelX := (r.W - imgW) * 0.5
	imgRelY := (r.H - imgH) * 0.5
	imgRect := ui.Rect{X: r.X + imgRelX, Y: r.Y + imgRelY, W: imgW, H: imgH}

	var bubbles []psSpeechOverlay
	var sliceScale float32
	var nearLandmark string

	st.mu.Lock()
	st.imgRelX = imgRelX
	st.imgRelY = imgRelY
	st.imgRelW = imgW
	st.imgRelH = imgH

	dt := float32(now.Sub(st.lastFrameAt).Seconds())
	st.lastFrameAt = now
	if dt < 0 {
		dt = 0
	}
	if dt > 0.08 {
		dt = 0.08
	}

	var kx, ky float32
	if st.keyLeft {
		kx -= 1
	}
	if st.keyRight {
		kx += 1
	}
	if st.keyUp {
		ky -= 1
	}
	if st.keyDown {
		ky += 1
	}

	e := st.eng
	e.step(dt, kx, ky)
	e.render()

	// Periodically persist stroll position/steps without thrashing disk
	if e.totalSteps != st.savedSteps && time.Since(st.lastSaveAt) >= 4*time.Second {
		st.persistLocked(s)
	}

	if st.bmp == nil {
		st.bmp = ui.NewBitmap(e.fb).Pixelated()
	} else {
		st.bmp.Update(e.fb)
	}
	bmp := st.bmp
	sliceScale = e.sliceScale
	nearLandmark = e.nearLandmark

	// Collect active speech bubbles in logical 384x216 coordinates
	if e.playerBubble != "" && e.playerBubTTL > 0 {
		bubbles = append(bubbles, psSpeechOverlay{
			text:    e.playerBubble,
			sx:      e.playerX - e.camX,
			sy:      e.playerY - e.camY - 22*e.sliceScale,
			isSelf:  true,
			ttlFrac: clampF32(e.playerBubTTL/0.6, 0, 1),
		})
	}
	for _, n := range e.npcs {
		if n.bubble != "" && n.bubbleTTL > 0 {
			sx := n.wx - e.camX
			sy := n.wy - e.camY - 22*e.sliceScale
			if n.role == "cat" {
				sy = n.wy - e.camY - 12*e.sliceScale
			}
			if sx > -20 && sx < psViewW+20 && sy > -20 && sy < psViewH+20 {
				bubbles = append(bubbles, psSpeechOverlay{
					text:    n.name + "：" + n.bubble,
					sx:      sx,
					sy:      sy,
					isSelf:  false,
					ttlFrac: clampF32(n.bubbleTTL/0.6, 0, 1),
				})
			}
		}
	}
	st.mu.Unlock()

	if !p.ReduceMotion() {
		p.AnimationFrameRate(30)
	}

	p.Clip(r, 16, func() {
		// Nearest-neighbor pixel-art blit!
		p.Image(bmp, imgRect, ui.Contain)

		// Crisp high-DPI floating speech bubbles above pixel characters
		scaleX := imgRect.W / psViewW
		scaleY := imgRect.H / psViewH
		for _, b := range bubbles {
			cx := imgRect.X + b.sx*scaleX
			cy := imgRect.Y + b.sy*scaleY
			paintStrollSpeechBubble(p, imgRect, cx, cy, b.text, b.isSelf, b.ttlFrac)
		}

		// Subtle solid M3E badge in top-left when 2.15x vertical slice-explosion is active
		if sliceScale > 1.08 {
			badgeTxt := fmt.Sprintf("2D 切片展开 %.2f× · 零 3D 网格", sliceScale)
			stAttr := style.Of(style.FontSize(10.5), style.FontWeight(600))
			if lay := p.ShapeText(badgeTxt, stAttr, 220); lay != nil {
				rect := ui.Rect{X: imgRect.X + 10, Y: imgRect.Y + 10, W: lay.Width + 16, H: lay.Height + 8}
				p.Fill(rect, style.Hex("#1E2822"), 999)
				p.Border(rect, style.Hex("#F2C96B"), 1, 999)
				p.Text(lay, rect.X+8, rect.Y+4, style.Hex("#FFF6DA"))
			}
		}

		// Subtle bottom-left compass/landmark tag inside viewport
		if nearLandmark != "" {
			tagTxt := "✦ " + nearLandmark + " · 点击地面散步 / 点溪水打水漂"
			stAttr := style.Of(style.FontSize(10), style.FontWeight(500))
			if lay := p.ShapeText(tagTxt, stAttr, imgRect.W-24); lay != nil {
				rect := ui.Rect{X: imgRect.X + 10, Y: imgRect.Y + imgRect.H - lay.Height - 16, W: lay.Width + 14, H: lay.Height + 6}
				p.Fill(rect, style.RGBA(24, 34, 27, 0.84), 999)
				p.Text(lay, rect.X+7, rect.Y+3, style.Hex("#F4F1E4"))
			}
		}
	})
}

func paintStrollSpeechBubble(p *ui.Painter, bounds ui.Rect, cx, cy float32, text string, isSelf bool, alpha float32) {
	if alpha <= 0.02 || text == "" {
		return
	}
	stAttr := style.Of(style.FontSize(11), style.FontWeight(500))
	lay := p.ShapeText(text, stAttr, 184)
	if lay == nil {
		return
	}
	padX, padY := float32(9), float32(5)
	bw := lay.Width + padX*2
	bh := lay.Height + padY*2
	bx := clampF32(cx-bw/2, bounds.X+6, bounds.X+bounds.W-bw-6)
	by := clampF32(cy-bh-6, bounds.Y+6, bounds.Y+bounds.H-bh-6)
	rect := ui.Rect{X: bx, Y: by, W: bw, H: bh}

	bg := style.RGBA(255, 252, 245, 0.96*alpha)
	fg := style.RGBA(34, 42, 34, alpha)
	border := style.RGBA(196, 178, 148, 0.90*alpha)
	if isSelf {
		bg = style.RGBA(255, 247, 224, 0.97*alpha)
		border = style.RGBA(224, 174, 88, 0.95*alpha)
	}
	p.Fill(rect, bg, 10)
	p.Border(rect, border, 1, 10)
	tailX := clampF32(cx, bx+10, bx+bw-10)
	p.Fill(ui.Rect{X: tailX - 2.5, Y: by + bh, W: 5, H: 4}, bg, 2)
	p.Text(lay, bx+padX, by+padY, fg)
}
