package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// ==================== BUILT-IN MODULE: 微风小镇 (PIXEL STROLL) ====================
//
// Stardew-Valley-inspired Pelican Town strolling village built on Agent Lite's
// pluggable Module Harness — zero 3D engine, pure 2D 960x540 60fps nearest-
// neighbor pixel canvas combining:
//   - High-detail 2x surface-culled Sprite Stacking voxel Pelican Town + Far-Left
//     Farm buildings, Greenhouse, Barn, Coop, Duck Pond, bridges, sakura/pine
//     trees, lampposts, windsock, 7 crops & flower bouquets, 10 Q-version farm
//     animals, trash cans, villagers, remote LAN colleagues, and sprinting A2A
//     Courier Cat sharing one physical depth buffer.
//   - ~85k fixed-root directional grass blades driven by a unified vector wind
//     field + 20-minute real-time day-night cycle (Morning / Noon / Sunset /
//     Deep Starry Night with warm golden streetlamp & window light pools +
//     fireflies) and automatic weather.
//   - Zero-stat cozy gameplay (Farming, Watering, Farm Animals & Duck Pond,
//     Trash Rummaging, Direct Active Bite Fishing & Drift Bottles), AI Villager
//     Auto-Dialogue reusing Agent Lite's provider, and zero-token LAN Multiplayer.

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
	PlayerX        float32         `json:"player_x"`
	PlayerY        float32         `json:"player_y"`
	Outfit         int             `json:"outfit"`
	TotalSteps     int             `json:"total_steps"`
	Status         string          `json:"status,omitempty"`
	AINPCEnabled   *bool           `json:"ai_npc_enabled,omitempty"`
	SelectedCrop   int             `json:"selected_crop,omitempty"`
	SelectedAnimal int             `json:"selected_animal,omitempty"`
	FarmPlots      []psFarmPlot    `json:"farm_plots,omitempty"`
	Animals        []psFarmAnimal  `json:"animals,omitempty"`
	Bottles        []psDriftBottle `json:"bottles,omitempty"`
	Catches        []string        `json:"catches,omitempty"`
}

type pixelStrollState struct {
	mu           sync.Mutex
	initialized  bool
	eng          *psEngine
	room         *psLANRoom
	bmp          *ui.Bitmap
	lastFrameAt  time.Time
	lastSaveAt   time.Time
	savedSteps   int
	pointerDown  bool
	lastDragWalk time.Time

	// Fitted 16:9 image rect inside canvas element for exact click -> 480x270 mapping.
	imgRelX float32
	imgRelY float32
	imgRelW float32
	imgRelH float32

	// Held movement keys for smooth 60fps WASD / Arrow strolling.
	keyUp    bool
	keyDown  bool
	keyLeft  bool
	keyRight bool

	// Active compact drawer below canvas: "" | "lan" | "fishing"
	activeDrawer string
	draftBubble  string
	draftJoin    string
	draftBottle  string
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
	st.room = newPSLANRoom()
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
				if saved.AINPCEnabled != nil {
					st.eng.aiNPCEnabled = *saved.AINPCEnabled
				}
				if saved.SelectedCrop >= 0 && saved.SelectedCrop < len(psCropCatalog) {
					st.eng.selectedCrop = saved.SelectedCrop
				}
				if saved.SelectedAnimal >= 0 && saved.SelectedAnimal < len(psAnimalCatalog) {
					st.eng.selectedAnimal = saved.SelectedAnimal
				}
				if len(saved.FarmPlots) == len(st.eng.farmPlots) {
					for i := range saved.FarmPlots {
						ci := saved.FarmPlots[i].CropIdx
						if ci < -1 || ci >= len(psCropCatalog) {
							ci = -1
						}
						sg := saved.FarmPlots[i].Stage
						if sg < 0 {
							sg = 0
						} else if sg > 2 {
							sg = 2
						}
						st.eng.farmPlots[i].CropIdx = ci
						st.eng.farmPlots[i].Stage = sg
						st.eng.farmPlots[i].Watered = saved.FarmPlots[i].Watered
					}
				}
				if len(saved.Animals) > 0 {
					loaded := make([]*psFarmAnimal, 0, min(len(saved.Animals), 22))
					for i := range saved.Animals {
						an := saved.Animals[i]
						def := psAnimalDefByKind(an.Kind)
						if an.WX < 24 || an.WX >= psWorldW-24 || an.WY < 40 || an.WY >= psWorldH-24 {
							continue
						}
						if def.InPond && !isFarmPond(an.WX, an.WY) {
							an.WX, an.WY = 236, 932
							an.HomeX, an.HomeY = 236, 932
						}
						an.Kind = def.Kind
						if strings.TrimSpace(an.Name) == "" {
							an.Name = def.Name
						}
						if an.HomeX <= 0 || an.HomeY <= 0 {
							an.HomeX, an.HomeY = an.WX, an.WY
						}
						an.InPond = def.InPond
						an.TargetX, an.TargetY = an.WX, an.WY
						an.Facing = 1.57
						copyAn := an
						loaded = append(loaded, &copyAn)
						if len(loaded) >= 22 {
							break
						}
					}
					if len(loaded) > 0 {
						st.eng.animals = loaded
					}
				}
				if saved.TotalSteps > 0 {
					st.eng.totalSteps = saved.TotalSteps
					st.savedSteps = saved.TotalSteps
				}
				if len(saved.Catches) > 0 {
					st.eng.fishing.catches = saved.Catches
				}
				st.room.mu.Lock()
				if strings.TrimSpace(saved.Status) != "" {
					st.room.myStatus = strings.TrimSpace(saved.Status)
				}
				if len(saved.Bottles) > 0 {
					st.room.bottles = saved.Bottles
				}
				st.room.mu.Unlock()
				st.eng.updateNearbyLandmark()
			}
		}
	}
	st.eng.render()
}

func (st *pixelStrollState) persistLocked(s *Shell) {
	p := pixelStrollStorePath(s)
	if p == "" || st.eng == nil || st.room == nil {
		return
	}
	st.room.mu.Lock()
	status := st.room.myStatus
	var bottles []psDriftBottle
	if st.room.mode != "client" {
		bottles = append([]psDriftBottle(nil), st.room.bottles...)
	}
	st.room.mu.Unlock()

	aiOn := st.eng.aiNPCEnabled
	animalsCopy := make([]psFarmAnimal, 0, len(st.eng.animals))
	for _, an := range st.eng.animals {
		if an != nil {
			animalsCopy = append(animalsCopy, *an)
		}
	}
	payload := pixelStrollPersisted{
		PlayerX:        st.eng.playerX,
		PlayerY:        st.eng.playerY,
		Outfit:         st.eng.playerOutfit,
		TotalSteps:     st.eng.totalSteps,
		Status:         status,
		AINPCEnabled:   &aiOn,
		SelectedCrop:   st.eng.selectedCrop,
		SelectedAnimal: st.eng.selectedAnimal,
		FarmPlots:      append([]psFarmPlot(nil), st.eng.farmPlots...),
		Animals:        animalsCopy,
		Bottles:        bottles,
		Catches:        append([]string(nil), st.eng.fishing.catches...),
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

func (st *pixelStrollState) setKey(s *Shell, ev ui.KeyEvent, down bool) bool {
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
			wx, wy := st.eng.playerX, st.eng.playerY
			go st.emitRoomEvent(s, "wave", wx, wy, "")
		}
		return true
	}
	return false
}

func (st *pixelStrollState) sayBubble(s *Shell, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if rs := []rune(text); len(rs) > 40 {
		text = string(rs[:40]) + "…"
	}
	st.room.mu.Lock()
	st.room.myBubbleSeq++
	st.room.mu.Unlock()

	st.mu.Lock()
	st.eng.triggerWave()
	st.eng.playerBubble = text
	st.eng.playerBubTTL = 4.8
	wx, wy := st.eng.playerX, st.eng.playerY
	st.mu.Unlock()
	st.emitRoomEvent(s, "wave", wx, wy, text)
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
		Version:     "3.0.0",
		Author:      "Agent Lite",
		Description: "复刻星露谷「鹈鹕镇 + 左侧大农场」的 960×540 60fps 高精细纯 2D 体素与动态草海小镇：每 20 分钟一昼夜（清晨/中午/傍晚/真实黑夜与路灯暖光光晕、萤火虫）、农场种地浇水、Q 版小猫小狗小猪小羊小鸡与池塘小鸭子、主动抛竿钓鱼、翻垃圾桶、AI 镇民与局域网联机。",
		Enabled:     true,
		SkillName:   "pixel-stroll",
		SkillMarkdown: `# 微风小镇 (pixel-stroll)
通过 ` + "`module_control`" + ` 操控像素漫步小镇（鹈鹕镇 + 左侧大农场）模块（禁止直接读写 ` + "`modules_data/pixel-stroll/`" + `）：
- ` + "`status`" + `：查看角色位置、附近地标、20 分钟昼夜时钟与天色、农场作物、农场小动物数量、AI 镇民开关、局域网房间与钓鱼状态。
- ` + "`walk_to`" + `：参数 ` + "`place`" + `（` + "`farm`" + `/` + "`pond`" + `/` + "`pasture`" + `/` + "`plaza`" + `/` + "`pierres`" + `/` + "`clinic`" + `/` + "`saloon`" + `/` + "`willow`" + `/` + "`manor`" + `/` + "`trailer`" + `/` + "`bridge`" + `/` + "`blacksmith`" + `/` + "`museum`" + `/` + "`fountain`" + `），漫步前往地标。
- ` + "`farm`" + `：参数 ` + "`op`" + `（` + "`plant`" + ` 种地 / ` + "`water`" + ` 浇水 / ` + "`select_crop`" + ` 选种子），可选 ` + "`crop`" + `（` + "`parsnip`" + `/` + "`pumpkin`" + `/` + "`potato`" + `/` + "`cauliflower`" + `/` + "`tulip`" + `/` + "`sunflower`" + `/` + "`lavender`" + `）。
- ` + "`place_animal`" + `：参数 ` + "`kind`" + `（` + "`dog_shiba`" + `/` + "`dog_corgi`" + `/` + "`dog_samoyed`" + `/` + "`cat_orange`" + `/` + "`cat_calico`" + `/` + "`cat_black`" + `/` + "`pig`" + `/` + "`sheep`" + `/` + "`chick`" + `/` + "`duck`" + `），在农场牧场或农场小池塘放一只 Q 版小动物。
- ` + "`rummage_trash`" + `：去翻找最近的铁皮垃圾桶，看看能翻出什么有趣小彩蛋。
- ` + "`ai_npc`" + `：参数 ` + "`enabled`" + `（bool），开启或关闭 NPC 靠近自动发言（沿用 Agent Lite 当前 Provider）。
- ` + "`set_outfit`" + `：参数 ` + "`outfit`" + `（0-5），切换像素穿搭。
- ` + "`say`" + `：参数 ` + "`text`" + `，头顶冒气泡并同步给局域网同镇同事。
- ` + "`lan_room`" + `：参数 ` + "`op`" + `（` + "`host`" + ` 开启小镇主机 / ` + "`join`" + ` 加入主机 / ` + "`leave`" + ` 离开 / ` + "`status`" + `），可选 ` + "`room_name`" + ` 或 ` + "`addr`" + `。
- ` + "`fishing`" + `：参数 ` + "`op`" + `（` + "`cast`" + ` 立即去最近水岸抛竿钓鱼 / ` + "`start`" + ` 专注定时垂钓 / ` + "`reel`" + ` 提杆收鱼 / ` + "`toss_bottle`" + ` 扔漂流瓶），可选 ` + "`seconds`" + ` 或 ` + "`text`" + `。
- ` + "`dispatch_courier`" + `：参数 ` + "`peer`" + `、` + "`subject`" + `、` + "`incoming`" + `（bool），在小镇派出 A2A 信使橘猫叼金信封跑腿送件。
- 打开看板内页：` + "`module_control(action:\"open_page\", module_id:\"pixel-stroll\", page_id:\"town\")`" + `；或用 ` + "`open_fragment(\"surface:module:pixel-stroll/town\")`" + ` 弹出桌面悬浮小镇卡片。`,
		Actions: []ModuleActionSpec{
			{Name: "status", Description: "查看微风小镇位置、昼夜时钟天气、大农场作物与小动物、AI 镇民与联机状态", ReadOnly: true},
			{Name: "walk_to", Description: "让小人漫步前往鹈鹕镇或左侧大农场地标（farm/pond/pasture/plaza/saloon/museum 等）", ParamsHint: `{"place":"farm"}`},
			{Name: "farm", Description: "阳光大农场零数值种地/浇水/选种（op: plant|water|select_crop）", ParamsHint: `{"op":"plant","crop":"pumpkin"}`},
			{Name: "place_animal", Description: "在农场牧场或农场池塘放置 Q 版小动物（猫/狗多品种、小猪、小羊、小鸡、小鸭子）", ParamsHint: `{"kind":"dog_corgi"}`},
			{Name: "rummage_trash", Description: "翻找最近的鹈鹕镇铁皮垃圾桶", ParamsHint: `{}`},
			{Name: "ai_npc", Description: "开关 AI 镇民靠近自动发言（复用 Agent Lite Provider）", ParamsHint: `{"enabled":true}`},
			{Name: "set_outfit", Description: "切换小人像素穿搭（0-5）", ParamsHint: `{"outfit":2}`},
			{Name: "say", Description: "让小人冒头顶气泡并同步给局域网同镇同事", ParamsHint: `{"text":"农场池塘的小鸭子好可爱！"}`},
			{Name: "lan_room", Description: "局域网小镇开房/加入/离开（op: host|join|leave|status）", ParamsHint: `{"op":"host","room_name":"产品组的鹈鹕镇"}`},
			{Name: "fishing", Description: "主动抛竿钓鱼、专注挂机垂钓或扔漂流瓶（op: cast|start|reel|toss_bottle）", ParamsHint: `{"op":"cast"}`},
			{Name: "dispatch_courier", Description: "在鹈鹕镇派出 A2A 信使橘猫叼金信封跑腿送件", ParamsHint: `{"peer":"Alice","subject":"方案已更新","incoming":true}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:       pixelStrollPageID,
				Title:    "微风小镇",
				Subtitle: "960×540 60fps 鹈鹕镇与大农场 · 20分钟昼夜 · Q版小动物 · 主动钓鱼",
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

var pixelStrollOutfitNames = []string{"草帽旅人", "樱粉贝雷", "暖阳咖啡师", "森林游侠", "星夜巫师", "海港水手"}

func (s *Shell) handlePixelStrollAction(action string, payload map[string]any) (ModuleActionResult, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	st := s.pixelStroll()
	switch strings.TrimSpace(action) {
	case "status":
		st.mu.Lock()
		e := st.eng
		landmark, hint := e.nearLandmark, e.nearHint
		px, py, steps, grass := int(e.playerX), int(e.playerY), e.totalSteps, e.totalGrass
		weatherLbl, clockStr, aiOn, outfit := e.weatherDisplayLabel(), e.clockDisplayLabel(), e.aiNPCEnabled, e.playerOutfit
		cropDef := psCropCatalog[psMod(e.selectedCrop, len(psCropCatalog))]
		planted := 0
		for _, fp := range e.farmPlots {
			if fp.CropIdx >= 0 {
				planted++
			}
		}
		totalPlots := len(e.farmPlots)
		animalsCnt := len(e.animals)
		fishingOn, fishBiting, fishRemain := e.fishing.active, e.fishing.biting, int(e.fishing.remainSec)
		remoteCnt := len(e.remotePlayers)
		st.mu.Unlock()

		st.room.mu.Lock()
		rMode, rName, rAddr, btlCnt := st.room.mode, st.room.roomName, st.room.hostAddr, len(st.room.bottles)
		st.room.mu.Unlock()

		data := map[string]any{
			"landmark":       landmark,
			"hint":           hint,
			"x":              px,
			"y":              py,
			"total_steps":    steps,
			"grass_blades":   grass,
			"clock":          clockStr,
			"weather":        weatherLbl,
			"ai_npc_enabled": aiOn,
			"selected_crop":  cropDef.ID,
			"planted_plots":  planted,
			"total_plots":    totalPlots,
			"animals_count":  animalsCnt,
			"outfit":         outfit,
			"outfit_name":    pixelStrollOutfitNames[psMod(outfit, len(pixelStrollOutfitNames))],
			"lan_mode":       rMode,
			"room_name":      rName,
			"room_addr":      rAddr,
			"players":        1 + remoteCnt,
			"bottle_count":   btlCnt,
			"fishing":        fishingOn,
			"biting":         fishBiting,
			"fish_remain":    fishRemain,
		}
		msg := fmt.Sprintf("当前漫步在「%s」（%s · 农场已种 %d/%d 块 · 小动物 %d 只 · AI 镇民=%v · 联机 %s · 同镇 %d 人）",
			landmark, weatherLbl, planted, totalPlots, animalsCnt, aiOn, rMode, 1+remoteCnt)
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
			return ModuleActionResult{}, fmt.Errorf("unknown landmark %q (available: farm, pond, pasture, plaza, pierres, clinic, saloon, willow, manor, trailer, bridge, blacksmith, museum, fountain)", place)
		}
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("小人已经迈步前往「%s」啦！", name),
			Data:    map[string]any{"landmark": name},
		}, nil

	case "farm":
		op, _ := payload["op"].(string)
		cropArg, _ := payload["crop"].(string)
		st.mu.Lock()
		if strings.TrimSpace(cropArg) != "" {
			q := strings.ToLower(strings.TrimSpace(cropArg))
			for i, def := range psCropCatalog {
				if q == def.ID || strings.Contains(def.Name, strings.TrimSpace(cropArg)) {
					st.eng.selectedCrop = i
					break
				}
			}
		}
		var detail string
		switch strings.ToLower(strings.TrimSpace(op)) {
		case "water":
			detail, _ = st.eng.waterNearestPlot()
		case "select_crop":
			def := psCropCatalog[st.eng.selectedCrop%len(psCropCatalog)]
			detail = "已切换种子为「" + def.Name + "」"
			st.eng.playerBubble = def.Icon + " 换上「" + def.Name + "」种子啦！"
			st.eng.playerBubTTL = 2.6
		default:
			detail, _ = st.eng.plantNearestPlot()
		}
		st.persistLocked(s)
		selDef := psCropCatalog[st.eng.selectedCrop%len(psCropCatalog)]
		st.mu.Unlock()
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: "阳光农场操作完成：" + detail,
			Data:    map[string]any{"op": op, "crop": selDef.ID, "detail": detail},
		}, nil

	case "place_animal":
		kindArg, _ := payload["kind"].(string)
		st.mu.Lock()
		q := strings.ToLower(strings.TrimSpace(kindArg))
		if q != "" {
			for i, def := range psAnimalCatalog {
				if q == def.Kind || strings.Contains(def.Name, strings.TrimSpace(kindArg)) {
					st.eng.selectedAnimal = i
					break
				}
			}
		}
		def := psAnimalCatalog[psMod(st.eng.selectedAnimal, len(psAnimalCatalog))]
		name, _ := st.eng.placeAnimal(def.Kind)
		if st.eng.playerX > 760 {
			if def.InPond {
				st.eng.walkToLandmark("pond")
			} else {
				st.eng.walkToLandmark("pasture")
			}
		}
		totalAni := len(st.eng.animals)
		st.persistLocked(s)
		st.mu.Unlock()
		s.pixelStrollInvalidate()
		where := "农场牧场"
		if def.InPond {
			where = "农场小池塘"
		}
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已在%s放置一只可爱的 Q 版「%s」（当前共 %d 只小动物）！", where, name, totalAni),
			Data:    map[string]any{"kind": def.Kind, "name": name, "in_pond": def.InPond, "animals_count": totalAni},
		}, nil

	case "rummage_trash":
		st.mu.Lock()
		detail, ok := st.eng.rummageNearestTrash()
		st.mu.Unlock()
		if !ok {
			return ModuleActionResult{}, fmt.Errorf("no trash can available")
		}
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: "翻垃圾桶：" + detail,
			Data:    map[string]any{"detail": detail},
		}, nil

	case "ai_npc":
		st.mu.Lock()
		if v, ok := payload["enabled"].(bool); ok {
			st.eng.aiNPCEnabled = v
		} else {
			st.eng.aiNPCEnabled = !st.eng.aiNPCEnabled
		}
		aiOn := st.eng.aiNPCEnabled
		st.persistLocked(s)
		st.mu.Unlock()
		s.pixelStrollInvalidate()
		stateText := "已关闭"
		if aiOn {
			stateText = "已开启（靠近镇民将沿用 Agent Lite 当前 Provider 自动搭话）"
		}
		return ModuleActionResult{
			OK:      true,
			Message: "AI 镇民自动对话" + stateText,
			Data:    map[string]any{"enabled": aiOn},
		}, nil

	case "set_outfit":
		idx := koiAsInt(payload["outfit"], -1)
		st.mu.Lock()
		if idx < 0 {
			idx = (st.eng.playerOutfit + 1) % len(st.eng.charModels)
		}
		idx = psMod(idx, len(st.eng.charModels))
		st.eng.playerOutfit = idx
		name := pixelStrollOutfitNames[psMod(idx, len(pixelStrollOutfitNames))]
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
		st.sayBubble(s, text)
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("小人在微风小镇说出了「%s」", text),
			Data:    map[string]any{"text": text},
		}, nil

	case "lan_room":
		op, _ := payload["op"].(string)
		switch strings.ToLower(strings.TrimSpace(op)) {
		case "host":
			roomName, _ := payload["room_name"].(string)
			addr, err := s.pixelStrollStartHost(roomName)
			if err != nil {
				return ModuleActionResult{}, err
			}
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("局域网小镇主机已开启！同事可加入地址：%s", addr),
				Data:    map[string]any{"mode": "host", "addr": addr},
			}, nil
		case "join":
			addr, _ := payload["addr"].(string)
			info, err := s.pixelStrollJoinHost(addr)
			if err != nil {
				return ModuleActionResult{}, err
			}
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("已加入局域网小镇「%s」（房主：%s）", info.RoomName, info.HostName),
				Data:    map[string]any{"mode": "client", "room_name": info.RoomName, "host_name": info.HostName, "addr": addr},
			}, nil
		case "leave", "stop":
			s.pixelStrollLeaveRoom()
			return ModuleActionResult{OK: true, Message: "已离开局域网房间，回到单机鹈鹕镇", Data: map[string]any{"mode": "solo"}}, nil
		default:
			st.room.mu.Lock()
			mode, rName, addr := st.room.mode, st.room.roomName, st.room.hostAddr
			st.room.mu.Unlock()
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("当前联机状态：%s（房间：%s · 地址：%s）", mode, rName, addr),
				Data:    map[string]any{"mode": mode, "room_name": rName, "addr": addr},
			}, nil
		}

	case "fishing":
		op, _ := payload["op"].(string)
		switch strings.ToLower(strings.TrimSpace(op)) {
		case "cast", "":
			st.mu.Lock()
			spot := st.eng.startActiveFishing()
			st.mu.Unlock()
			s.pixelStrollInvalidate()
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("小人正前往%s甩杆钓鱼，看到「咬钩」立刻点提杆即可！", spot),
				Data:    map[string]any{"mode": "active", "spot": spot},
			}, nil
		case "start":
			sec := koiAsInt(payload["seconds"], 300)
			st.mu.Lock()
			st.eng.startFishing(sec)
			st.mu.Unlock()
			s.pixelStrollInvalidate()
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("小人已前往水岸支起鱼竿，开启 %d 秒专注垂钓！", sec),
				Data:    map[string]any{"seconds": sec},
			}, nil
		case "reel":
			var bPtr *psDriftBottle
			if b, ok := st.requestBottleOnCatch(s); ok {
				bPtr = &b
			}
			st.mu.Lock()
			catch := st.eng.reelInFishing(bPtr)
			st.persistLocked(s)
			st.mu.Unlock()
			s.pixelStrollInvalidate()
			return ModuleActionResult{
				OK:      true,
				Message: "收杆成功！收获：" + catch,
				Data:    map[string]any{"catch": catch},
			}, nil
		case "toss_bottle":
			text, _ := payload["text"].(string)
			b, ok := st.tossDriftBottle(s, text)
			if !ok {
				return ModuleActionResult{}, fmt.Errorf("text is required for toss_bottle")
			}
			s.pixelStrollInvalidate()
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("已将漂流瓶投入鹈鹕河：「%s」", b.Text),
				Data:    map[string]any{"bottle": b},
			}, nil
		default:
			return ModuleActionResult{}, fmt.Errorf("unknown fishing op %q (use cast|start|reel|toss_bottle)", op)
		}

	case "dispatch_courier":
		peer, _ := payload["peer"].(string)
		subj, _ := payload["subject"].(string)
		incoming := true
		if v, ok := payload["incoming"].(bool); ok {
			incoming = v
		}
		st.mu.Lock()
		st.eng.spawnA2ACourier(peer, subj, incoming)
		st.mu.Unlock()
		s.pixelStrollInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已派出信使橘团叼着金信封奔跑送信（对象：%s）！", peer),
			Data:    map[string]any{"peer": peer, "subject": subj, "incoming": incoming},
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
	weatherLbl := e.weatherDisplayLabel()
	aiNPCOn := e.aiNPCEnabled
	selectedCrop := psMod(e.selectedCrop, len(psCropCatalog))
	selectedAnimal := psMod(e.selectedAnimal, len(psAnimalCatalog))
	animalsCount := len(e.animals)
	outfitIdx := psMod(e.playerOutfit, len(pixelStrollOutfitNames))
	fishingActive := e.fishing.active
	fishFreeMode := e.fishing.freeMode
	fishBiting := e.fishing.biting
	fishRemain := int(e.fishing.remainSec)
	catches := append([]string(nil), e.fishing.catches...)
	remoteCount := len(e.remotePlayers)
	remoteRoster := make([]struct {
		id, name, status string
		fishing          bool
	}, 0, len(e.remotePlayers))
	for _, rp := range e.remotePlayers {
		remoteRoster = append(remoteRoster, struct {
			id, name, status string
			fishing          bool
		}{rp.ID, rp.Name, rp.Status, rp.Fishing})
	}
	drawer := st.activeDrawer
	st.mu.Unlock()

	st.room.mu.Lock()
	lanMode := st.room.mode
	roomName := st.room.roomName
	roomAddr := st.room.hostAddr
	roomErr := st.room.lastErr
	myStatus := st.room.myStatus
	bottleCount := len(st.room.bottles)
	discovered := make([]psDiscoveredHost, 0, len(st.room.discovered))
	for _, d := range st.room.discovered {
		if time.Since(d.LastSeen) < 60*time.Second {
			discovered = append(discovered, d)
		}
	}
	st.room.mu.Unlock()
	sort.Slice(discovered, func(i, j int) bool { return discovered[i].Addr < discovered[j].Addr })

	toggleDrawer := func(which string) {
		st.mu.Lock()
		if st.activeDrawer == which {
			st.activeDrawer = ""
		} else {
			st.activeDrawer = which
		}
		st.mu.Unlock()
		if which == "lan" {
			s.pixelStrollScanLANHosts()
		}
		s.pixelStrollInvalidate()
	}

	bubbleSig := s.strSig("ps:bubble:msg", &st.draftBubble)
	sendBubble := func() {
		v := strings.TrimSpace(bubbleSig.Peek())
		if v == "" {
			return
		}
		st.sayBubble(s, v)
		s.setStr("ps:bubble:msg", &st.draftBubble, "")
		s.pixelStrollInvalidate()
	}

	renderBody := func() {
		// 1. Clean Quiet M3E top status bar: location, auto-weather pill, LAN status, AI Villager toggle & outfit
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			s.consolePill("📍 "+nearLandmark, theme.SurfaceContainer, theme.Ink)
			s.consolePill(weatherLbl, theme.SurfaceLow, theme.Ink2)

			lanTag := "🌐 单机小镇"
			switch lanMode {
			case "host":
				lanTag = fmt.Sprintf("🌐 主机 · %d 人在线", 1+remoteCount)
			case "client":
				lanTag = fmt.Sprintf("🌐 联机 · %d 人在线", 1+remoteCount)
			}
			s.consolePill(lanTag, theme.SurfaceLow, theme.Ink2)

			ui.Spacer()

			aiLbl := "🤖 AI 镇民：关"
			if aiNPCOn {
				aiLbl = "🤖 AI 镇民：开"
			}
			s.consoleQuietBtn("ps-ai-npc-btn", aiLbl, func() {
				st.mu.Lock()
				st.eng.aiNPCEnabled = !st.eng.aiNPCEnabled
				if st.eng.aiNPCEnabled {
					st.eng.playerBubble = "🤖 AI 镇民对话已开启，靠近聊聊吧～"
				} else {
					st.eng.playerBubble = "已切回本地镇民语录"
				}
				st.eng.playerBubTTL = 2.8
				st.persistLocked(s)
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

		// 2. Crisp nearest-neighbor 960x540 60fps Pelican Town & Far-Left Farm viewport
		vpH := float32(432)
		if compact {
			vpH = 290
		}
		ui.Box().Key("ps-viewport").Style(
			style.Width(style.Fill), style.Height(vpH), style.Radius(16),
			style.Background(style.Hex("#16212C")),
			style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Cursor(style.CursorPointer),
		).Focusable().Role(ui.RoleButton).
			Label(s.tr("微风小镇 960×540 高清像素画布（点地漫步、点小动物撸一撸、点菜地种花浇水、点垃圾桶翻找、点水面打水漂/提杆，WASD/方向键行走）", "Breeze Town 960x540 HD pixel canvas (click to stroll, pet animals, farm, rummage trash cans, or fish)")).
			OnPointer(func(ev ui.PointerEvent) {
				var rippleEmit bool
				var rwx, rwy float32
				st.mu.Lock()
				switch ev.Kind {
				case ui.PointerPress:
					if ev.Button == 0 {
						st.pointerDown = true
						st.lastDragWalk = time.Now()
						if sx, sy, ok := st.mapPointerToViewLocked(ev.X, ev.Y); ok {
							beforeR := len(st.eng.ripples)
							st.eng.clickWorld(sx, sy)
							if len(st.eng.ripples) > beforeR {
								rippleEmit = true
								rwx, rwy = st.eng.camX+sx, st.eng.camY+sy
							}
						}
					}
				case ui.PointerMove:
					if st.pointerDown && time.Since(st.lastDragWalk) >= 32*time.Millisecond {
						st.lastDragWalk = time.Now()
						if sx, sy, ok := st.mapPointerToViewLocked(ev.X, ev.Y); ok {
							st.eng.clickWorld(sx, sy)
						}
					}
				case ui.PointerRelease, ui.PointerCancel:
					st.pointerDown = false
				}
				st.mu.Unlock()
				if rippleEmit {
					go st.emitRoomEvent(s, "ripple", rwx, rwy, "")
				}
			}).
			OnKey(func(ev ui.KeyEvent) bool {
				st.mu.Lock()
				took := st.setKey(s, ev, true)
				st.mu.Unlock()
				return took
			}).
			OnKeyUp(func(ev ui.KeyEvent) bool {
				st.mu.Lock()
				took := st.setKey(s, ev, false)
				st.mu.Unlock()
				return took
			}).
			Draw(func(p *ui.Painter, r ui.Rect) {
				s.paintPixelStrollViewport(p, r, st)
			})

		// 3. Quick stroll destinations across Far-Left Farm & Authentic Pelican Town
		ui.Row().Style(style.Align(style.Center), style.Gap(5), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("去逛逛：", "Stroll:")).Style(style.FontSize(curLook().Type.Meta), style.TextColor(theme.Ink3))
			dests := []struct {
				id    string
				label string
			}{
				{"farm", "🌾 大农场"},
				{"pond", "🦆 鸭子池塘"},
				{"pasture", "🐾 牧场"},
				{"plaza", "🏛️ 镇广场"},
				{"pierres", "🏪 皮埃尔"},
				{"saloon", "🍺 餐吧"},
				{"trailer", "🚐 房车"},
				{"blacksmith", "⚒️ 铁匠铺"},
				{"museum", "🏛️ 博物馆"},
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
		})

		// 4. Zero-Stat Cozy Activity Bar: Farming, Q-Animals, Trash, Direct Active Fishing & LAN!
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			curCrop := psCropCatalog[selectedCrop]
			s.consoleQuietBtn("ps-crop-pick", curCrop.Icon+" "+curCrop.Name, func() {
				st.mu.Lock()
				st.eng.selectedCrop = (st.eng.selectedCrop + 1) % len(psCropCatalog)
				nextCrop := psCropCatalog[st.eng.selectedCrop]
				st.eng.playerBubble = nextCrop.Icon + " 换上「" + nextCrop.Name + "」种子！"
				st.eng.playerBubTTL = 2.4
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})
			s.consoleQuietBtn("ps-farm-plant", "🌱 种地", func() {
				st.mu.Lock()
				st.eng.plantNearestPlot()
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})
			s.consoleQuietBtn("ps-farm-water", "💧 浇水", func() {
				st.mu.Lock()
				st.eng.waterNearestPlot()
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})

			curAni := psAnimalCatalog[selectedAnimal]
			s.consoleQuietBtn("ps-ani-pick", curAni.Icon+" "+curAni.Name, func() {
				st.mu.Lock()
				st.eng.selectedAnimal = (st.eng.selectedAnimal + 1) % len(psAnimalCatalog)
				nextAni := psAnimalCatalog[st.eng.selectedAnimal]
				st.eng.playerBubble = nextAni.Icon + " 选好了 Q 版「" + nextAni.Name + "」！"
				st.eng.playerBubTTL = 2.4
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})
			s.consoleQuietBtn("ps-ani-place", fmt.Sprintf("🐾 放动物(%d)", animalsCount), func() {
				st.mu.Lock()
				def := psAnimalCatalog[psMod(st.eng.selectedAnimal, len(psAnimalCatalog))]
				st.eng.placeAnimal(def.Kind)
				if st.eng.playerX > 760 {
					if def.InPond {
						st.eng.walkToLandmark("pond")
					} else {
						st.eng.walkToLandmark("pasture")
					}
				}
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})

			s.consoleQuietBtn("ps-trash-btn", "🗑️ 翻垃圾", func() {
				st.mu.Lock()
				st.eng.rummageNearestTrash()
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})

			ui.Spacer()

			// Direct Active Fishing button (one click casts rod at Farm Pond or Pelican River!)
			if fishingActive && fishBiting {
				s.consolePrimaryBtn("ps-fish-now", "❗ 咬钩！提杆", func() {
					var bPtr *psDriftBottle
					if b, ok := st.requestBottleOnCatch(s); ok {
						bPtr = &b
					}
					st.mu.Lock()
					st.eng.reelInFishing(bPtr)
					st.persistLocked(s)
					st.mu.Unlock()
					s.pixelStrollInvalidate()
				})
			} else if fishingActive && fishFreeMode {
				s.consoleQuietBtn("ps-fish-now", "🎣 提杆", func() {
					var bPtr *psDriftBottle
					if b, ok := st.requestBottleOnCatch(s); ok {
						bPtr = &b
					}
					st.mu.Lock()
					st.eng.reelInFishing(bPtr)
					st.persistLocked(s)
					st.mu.Unlock()
					s.pixelStrollInvalidate()
				})
			} else if fishingActive {
				s.consoleQuietBtn("ps-fish-now", fmt.Sprintf("🎣 专注 %02d:%02d", fishRemain/60, fishRemain%60), func() {
					toggleDrawer("fishing")
				})
			} else {
				s.consoleQuietBtn("ps-fish-now", "🎣 钓鱼", func() {
					st.mu.Lock()
					st.eng.startActiveFishing()
					st.mu.Unlock()
					s.pixelStrollInvalidate()
				})
			}

			s.consoleQuietBtn("ps-tab-fish", fmt.Sprintf("🍾 漂流瓶(%d)", bottleCount), func() { toggleDrawer("fishing") })

			lanBtnLbl := "🌐 联机"
			if lanMode == "host" {
				lanBtnLbl = "🌐 主机中"
			} else if lanMode == "client" {
				lanBtnLbl = "🌐 已联机"
			}
			s.consoleQuietBtn("ps-tab-lan", lanBtnLbl, func() { toggleDrawer("lan") })
		})

		// 5. Compact Spatial Bubble Composer (always handy for LAN chatting & waving!)
		ui.Row().Key("ps-bubble-bar").Style(style.Gap(6), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
			s.bindInput("ps:bubble:msg", &st.draftBubble, nil).
				Placeholder(s.tr("说句话冒气泡（联机实时同步给同事，回车发送）…", "Say something in town (Enter)…")).
				OnSubmit(sendBubble).
				Key("ps-bubble-in").Label(s.tr("小镇气泡发言", "Town speech bubble")).
				Style(style.Grow(1), s.consoleInputStyle())
			s.consolePrimaryBtn("ps-bubble-send", s.tr("发言", "Say"), sendBubble)
			if !compact {
				s.consoleGhostBtn("ps-wave-btn", "🌸 扬花瓣", func() {
					st.mu.Lock()
					st.eng.triggerWave()
					wx, wy := st.eng.playerX, st.eng.playerY
					st.mu.Unlock()
					go st.emitRoomEvent(s, "wave", wx, wy, "")
				})
				s.consoleGhostBtn("ps-courier-btn", "📨 信使橘团", func() {
					st.mu.Lock()
					st.eng.spawnA2ACourier("局域网同事", "下午茶文档已同步", true)
					st.mu.Unlock()
				})
			}
		})

		// 6. Toggleable Compact Feature Drawers (LAN Host/Join or Fishing/Drift Bottles)
		switch drawer {
		case "lan":
			s.renderPixelStrollLANDrawer(st, lanMode, roomName, roomAddr, roomErr, myStatus, discovered, remoteRoster)
		case "fishing":
			s.renderPixelStrollFishingDrawer(st, fishingActive, fishRemain, bottleCount, catches)
		}
	}

	if compact {
		ui.Column().Key("pixel-stroll-card").Style(style.Width(style.Fill), style.Gap(8), style.Padding(2, 0)).Children(renderBody)
		return
	}
	s.consoleCard("pixel-stroll-main-card", renderBody)
}

func (s *Shell) renderPixelStrollLANDrawer(
	st *pixelStrollState,
	lanMode, roomName, roomAddr, roomErr, myStatus string,
	discovered []psDiscoveredHost,
	remoteRoster []struct {
		id, name, status string
		fishing          bool
	},
) {
	joinSig := s.strSig("ps:lan:join", &st.draftJoin)
	doJoin := func(addr string) {
		info, err := s.pixelStrollJoinHost(addr)
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		s.consoleToast("已加入局域网小镇「" + info.RoomName + "」")
	}

	s.consoleCard("ps-drawer-lan", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text("🌐 局域网开房联机").Style(style.FontSize(curLook().Type.Meta), style.FontWeight(600), style.TextColor(theme.Ink))
			if lanMode == "host" {
				s.consolePill("主机地址："+roomAddr, theme.SurfaceContainer, theme.Ink)
				s.consoleQuietBtn("ps-stop-host", "停止主机", func() {
					s.pixelStrollLeaveRoom()
					s.consoleToast("已关闭局域网小镇主机")
				})
			} else if lanMode == "client" {
				s.consolePill("已加入："+roomName+" ("+roomAddr+")", theme.SurfaceContainer, theme.Ink)
				s.consoleQuietBtn("ps-leave-room", "离开小镇", func() {
					s.pixelStrollLeaveRoom()
					s.consoleToast("已回到单机鹈鹕镇")
				})
			} else {
				s.consolePrimaryBtn("ps-start-host", "开启小镇主机", func() {
					addr, err := s.pixelStrollStartHost("")
					if err != nil {
						s.consoleToast(err.Error())
						return
					}
					s.consoleToast("小镇主机已开启：" + addr)
				})
			}
			ui.Spacer()
			s.consoleGhostBtn("ps-scan-lan", "刷新局域网房间", func() {
				s.pixelStrollScanLANHosts()
			})
		})

		if roomErr != "" {
			ui.Text(roomErr).Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3))
		}

		// Status tag chips shown above your pixel head for colleagues!
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			ui.Text("我的状态：").Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3))
			statuses := []string{"逛街溜达中", "摸鱼喝咖啡", "写方案中", "开会中"}
			sIdx := 0
			for i, sv := range statuses {
				if sv == myStatus {
					sIdx = i
					break
				}
			}
			s.consoleFilterChips("ps-status-chips", statuses, sIdx, func(i int) {
				st.room.mu.Lock()
				st.room.myStatus = statuses[i]
				st.room.mu.Unlock()
				st.mu.Lock()
				st.persistLocked(s)
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})
		})

		// Discovered LAN hosts list + manual IP:port join
		if lanMode == "solo" {
			if len(discovered) > 0 {
				ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
					ui.Text("发现的局域网小镇：").Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3))
					for _, h := range discovered {
						h := h
						s.consoleQuietBtn("ps-join-"+h.Addr, fmt.Sprintf("加入 %s (%d人)", h.RoomName, h.PlayerCount), func() {
							doJoin(h.Addr)
						})
					}
				})
			}
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
				s.bindInput("ps:lan:join", &st.draftJoin, nil).
					Placeholder("输入同事主机地址加入（例如 192.168.1.20:19826）…").
					OnSubmit(func() { doJoin(joinSig.Peek()) }).
					Key("ps-join-in").Label("局域网房主地址").
					Style(style.Grow(1), s.consoleInputStyle())
				s.consoleQuietBtn("ps-join-go", "加入小镇", func() { doJoin(joinSig.Peek()) })
			})
		}

		if len(remoteRoster) > 0 {
			ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
				ui.Text("同镇在线同事：").Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3))
				for _, rm := range remoteRoster {
					tag := rm.name
					if rm.fishing {
						tag += " · 🎣垂钓中"
					} else if rm.status != "" {
						tag += " · " + rm.status
					}
					s.consolePill(tag, theme.SurfaceLow, theme.Ink2)
				}
			})
		}
	})
}

func (s *Shell) renderPixelStrollFishingDrawer(st *pixelStrollState, active bool, remainSec, bottleCount int, catches []string) {
	btlSig := s.strSig("ps:fish:bottle", &st.draftBottle)
	tossBottle := func() {
		v := strings.TrimSpace(btlSig.Peek())
		if v == "" {
			return
		}
		if _, ok := st.tossDriftBottle(s, v); ok {
			s.setStr("ps:fish:bottle", &st.draftBottle, "")
			s.consoleToast("漂流瓶已投入鹈鹕河，等待有缘同事钓起！")
			s.pixelStrollInvalidate()
		}
	}

	s.consoleCard("ps-drawer-fish", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			ui.Text("🎣 鹈鹕河畔专注垂钓 & 漂流瓶").Style(style.FontSize(curLook().Type.Meta), style.FontWeight(600), style.TextColor(theme.Ink))
			s.consolePill(fmt.Sprintf("河里漂着 %d 个漂流瓶", bottleCount), theme.SurfaceLow, theme.Ink2)
			ui.Spacer()
			if active {
				s.consolePrimaryBtn("ps-fish-reel", fmt.Sprintf("立即拉杆 (%02d:%02d)", remainSec/60, remainSec%60), func() {
					var bPtr *psDriftBottle
					if b, ok := st.requestBottleOnCatch(s); ok {
						bPtr = &b
					}
					st.mu.Lock()
					st.eng.reelInFishing(bPtr)
					st.persistLocked(s)
					st.mu.Unlock()
					s.pixelStrollInvalidate()
				})
			} else {
				for _, opt := range []struct {
					label string
					sec   int
				}{
					{"10秒体验", 10},
					{"5分专注", 300},
					{"15分专注", 900},
					{"25分番茄", 1500},
				} {
					opt := opt
					s.consoleQuietBtn("ps-fish-"+opt.label, opt.label, func() {
						st.mu.Lock()
						st.eng.startFishing(opt.sec)
						st.mu.Unlock()
						s.pixelStrollInvalidate()
					})
				}
			}
		})

		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
			s.bindInput("ps:fish:bottle", &st.draftBottle, nil).
				Placeholder("写一句匿名祝福或摸鱼段子，扔进鹈鹕河当漂流瓶…").
				OnSubmit(tossBottle).
				Key("ps-bottle-in").Label("漂流瓶内容").
				Style(style.Grow(1), s.consoleInputStyle())
			s.consoleQuietBtn("ps-bottle-toss", "🍾 扔漂流瓶", tossBottle)
		})

		if len(catches) > 0 {
			ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
				ui.Text("最近渔获：").Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3))
				for i := 0; i < min(4, len(catches)); i++ {
					s.consolePill(catches[i], theme.SurfaceLow, theme.Ink2)
				}
			})
		}
	})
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

type psNameTagOverlay struct {
	name   string
	sx, sy float32
}

func (s *Shell) paintPixelStrollViewport(p *ui.Painter, r ui.Rect, st *pixelStrollState) {
	if r.W <= 8 || r.H <= 8 {
		return
	}
	now := p.Now()
	if now.IsZero() {
		now = time.Now()
	}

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
	var nameTags []psNameTagOverlay
	var nearLandmark string
	var weatherLbl string
	var fishingActive bool
	var fishFreeMode bool
	var fishBiting bool
	var fishRemain int
	var fishFrac float32
	var needReelCatch bool
	var aiTriggers []psAITrigger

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
	if dt > 0.06 {
		dt = 0.06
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
	if len(e.pendingAITriggers) > 0 {
		aiTriggers = append(aiTriggers, e.pendingAITriggers...)
		e.pendingAITriggers = e.pendingAITriggers[:0]
	}
	if e.fishing.completedOnce {
		needReelCatch = true
		e.fishing.completedOnce = false
	}
	e.render()

	if e.totalSteps != st.savedSteps && time.Since(st.lastSaveAt) >= 4*time.Second {
		st.persistLocked(s)
	}

	if st.bmp == nil {
		st.bmp = ui.NewBitmap(e.fb).Pixelated()
	} else {
		st.bmp.Update(e.fb)
	}
	bmp := st.bmp
	nearLandmark = e.nearLandmark
	weatherLbl = e.weatherDisplayLabel()
	fishingActive = e.fishing.active && !e.fishing.walkingToSpot
	fishFreeMode = e.fishing.freeMode
	fishBiting = e.fishing.biting
	fishRemain = int(e.fishing.remainSec)
	if e.fishing.totalSec > 0 {
		fishFrac = clampF32(1.0-e.fishing.remainSec/e.fishing.totalSec, 0, 1)
	}

	// Speech bubbles (player + NPCs + petted Q-version farm animals + remote LAN colleagues)
	if e.playerBubble != "" && e.playerBubTTL > 0 {
		bubbles = append(bubbles, psSpeechOverlay{
			text:    e.playerBubble,
			sx:      e.playerX - e.camX,
			sy:      e.playerY - e.camY - 46,
			isSelf:  true,
			ttlFrac: clampF32(e.playerBubTTL/0.6, 0, 1),
		})
	}
	for _, n := range e.npcs {
		if n.bubble != "" && n.bubbleTTL > 0 {
			sx := n.wx - e.camX
			sy := n.wy - e.camY - 46
			if n.role == "cat" {
				sy = n.wy - e.camY - 26
			}
			if sx > -30 && sx < psViewW+30 && sy > -30 && sy < psViewH+30 {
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
	for _, an := range e.animals {
		if an != nil && an.Bubble != "" && an.BubbleTTL > 0 {
			sx := an.WX - e.camX
			sy := an.WY - e.camY - 28
			if sx > -30 && sx < psViewW+30 && sy > -30 && sy < psViewH+30 {
				bubbles = append(bubbles, psSpeechOverlay{
					text:    an.Name + "：" + an.Bubble,
					sx:      sx,
					sy:      sy,
					isSelf:  false,
					ttlFrac: clampF32(an.BubbleTTL/0.6, 0, 1),
				})
			}
		}
	}
	for _, rp := range e.remotePlayers {
		sx := rp.X - e.camX
		sy := rp.Y - e.camY - 42
		if sx > -30 && sx < psViewW+30 && sy > -30 && sy < psViewH+30 {
			lbl := rp.Name
			if rp.Fishing {
				lbl += " 🎣"
			} else if rp.Status != "" {
				lbl += " · " + rp.Status
			}
			nameTags = append(nameTags, psNameTagOverlay{name: lbl, sx: sx, sy: rp.Y - e.camY + 12})
			if rp.Bubble != "" && rp.BubbleTTL > 0 {
				bubbles = append(bubbles, psSpeechOverlay{
					text:    rp.Name + "：" + rp.Bubble,
					sx:      sx,
					sy:      sy - 6,
					isSelf:  false,
					ttlFrac: clampF32(rp.BubbleTTL/0.6, 0, 1),
				})
			}
		}
	}
	st.mu.Unlock()

	// Dispatch async AI Villager dialogues using Agent Lite's configured LLM provider!
	for _, trig := range aiTriggers {
		s.dispatchPixelStrollAINPCDialogue(st, trig)
	}

	// Complete focus fishing cleanly outside st.mu so we can check shared Drift Bottles safely!
	if needReelCatch {
		var bPtr *psDriftBottle
		if b, ok := st.requestBottleOnCatch(s); ok {
			bPtr = &b
		}
		st.mu.Lock()
		st.eng.reelInFishing(bPtr)
		st.persistLocked(s)
		st.mu.Unlock()
	}

	if !p.ReduceMotion() {
		p.AnimationFrameRate(60)
	}

	p.Clip(r, 16, func() {
		p.Image(bmp, imgRect, ui.Contain)

		scaleX := imgRect.W / psViewW
		scaleY := imgRect.H / psViewH

		// Remote LAN colleagues' crisp name & status tags
		for _, nt := range nameTags {
			cx := imgRect.X + nt.sx*scaleX
			cy := imgRect.Y + nt.sy*scaleY
			stAttr := style.Of(style.FontSize(9.5), style.FontWeight(600))
			if lay := p.ShapeText(nt.name, stAttr, 160); lay != nil {
				bw := lay.Width + 10
				bh := lay.Height + 4
				bx := clampF32(cx-bw/2, imgRect.X+4, imgRect.X+imgRect.W-bw-4)
				by := clampF32(cy, imgRect.Y+4, imgRect.Y+imgRect.H-bh-4)
				p.Fill(ui.Rect{X: bx, Y: by, W: bw, H: bh}, style.RGBA(26, 36, 30, 0.84), 999)
				p.Text(lay, bx+5, by+2, style.Hex("#F7F5E8"))
			}
		}

		// Floating speech bubbles above speaking characters
		for _, b := range bubbles {
			cx := imgRect.X + b.sx*scaleX
			cy := imgRect.Y + b.sy*scaleY
			paintStrollSpeechBubble(p, imgRect, cx, cy, b.text, b.isSelf, b.ttlFrac)
		}

		// Live Active Fishing / Focus Fishing pill in top-right!
		if fishingActive {
			var fTxt string
			bgCol := style.Hex("#1C2F3A")
			bdCol := style.Hex("#7CC6DF")
			fgCol := style.Hex("#ECF9FF")
			if fishFreeMode && fishBiting {
				fTxt = "❗ 咬钩了！点「提杆」或按空格"
				bgCol = style.Hex("#5E3A0E")
				bdCol = style.Hex("#FFD25A")
				fgCol = style.Hex("#FFF7DC")
			} else if fishFreeMode {
				fTxt = "🎣 垂钓中 · 等待咬钩（点水面或按空格提杆）"
			} else {
				fTxt = fmt.Sprintf("🎣 专注钓鱼 · %02d:%02d", fishRemain/60, fishRemain%60)
			}
			stAttr := style.Of(style.FontSize(10.5), style.FontWeight(600))
			if lay := p.ShapeText(fTxt, stAttr, 260); lay != nil {
				bw := lay.Width + 18
				bh := lay.Height + 11
				rect := ui.Rect{X: imgRect.X + imgRect.W - bw - 10, Y: imgRect.Y + 10, W: bw, H: bh}
				p.Fill(rect, bgCol, 12)
				p.Border(rect, bdCol, 1, 12)
				p.Text(lay, rect.X+9, rect.Y+4, fgCol)
				if !fishFreeMode {
					barW := (bw - 18) * fishFrac
					p.Fill(ui.Rect{X: rect.X + 9, Y: rect.Y + bh - 4, W: bw - 18, H: 2}, style.RGBA(255, 255, 255, 0.2), 1)
					if barW > 1 {
						p.Fill(ui.Rect{X: rect.X + 9, Y: rect.Y + bh - 4, W: barW, H: 2}, style.Hex("#8DE0C2"), 1)
					}
				}
			}
		}

		if nearLandmark != "" {
			tagTxt := "✦ " + nearLandmark + " · " + weatherLbl
			stAttr := style.Of(style.FontSize(10), style.FontWeight(500))
			if lay := p.ShapeText(tagTxt, stAttr, imgRect.W-24); lay != nil {
				rect := ui.Rect{X: imgRect.X + 10, Y: imgRect.Y + imgRect.H - lay.Height - 16, W: lay.Width + 14, H: lay.Height + 6}
				p.Fill(rect, style.RGBA(24, 34, 27, 0.84), 999)
				p.Text(lay, rect.X+7, rect.Y+3, style.Hex("#F4F1E4"))
			}
		}
	})
}

// dispatchPixelStrollAINPCDialogue reuses Agent Lite's configured LLM provider (`s.wikiLLM`)
// to generate a warm, short, in-character Pelican Town greeting when the player approaches an NPC.
func (s *Shell) dispatchPixelStrollAINPCDialogue(st *pixelStrollState, trig psAITrigger) {
	llm := s.wikiLLM
	if llm == nil {
		// Graceful instant offline fallback when no LLM provider is configured
		st.mu.Lock()
		for _, n := range st.eng.npcs {
			if n.id == trig.NPCID {
				n.aiPending = false
				n.bubble = st.eng.nextLocalNPCLine(n)
				n.bubbleTTL = 4.8
				break
			}
		}
		st.mu.Unlock()
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sysPrompt := fmt.Sprintf(
			"你是微风小镇（星露谷鹈鹕镇）的居民「%s」（人设：%s）。玩家刚走到你身边，请用自然、温暖、有生活感的一句中文跟他打招呼或闲聊，严格控制在 12 到 26 个汉字以内，不要加引号、不要加名字前缀、不要解释。",
			trig.Name, trig.Persona,
		)
		userPrompt := fmt.Sprintf("当前地点：%s；当前天色天气：%s。", trig.Landmark, trig.Weather)
		if strings.TrimSpace(trig.PlayerAction) != "" {
			userPrompt += " 玩家刚刚：" + trig.PlayerAction + "。"
		}
		reply, err := llm(ctx, sysPrompt, userPrompt, 64)
		reply = strings.TrimSpace(reply)
		reply = strings.Trim(reply, `"'「」『』“”`)
		if idx := strings.IndexAny(reply, "\r\n"); idx >= 0 {
			reply = strings.TrimSpace(reply[:idx])
		}
		if rs := []rune(reply); len(rs) > 34 {
			reply = string(rs[:34]) + "…"
		}

		st.mu.Lock()
		for _, n := range st.eng.npcs {
			if n.id == trig.NPCID {
				n.aiPending = false
				if err == nil && reply != "" {
					n.bubble = reply
				} else {
					n.bubble = st.eng.nextLocalNPCLine(n)
				}
				n.bubbleTTL = 5.4
				break
			}
		}
		st.mu.Unlock()
	}()
}

func paintStrollSpeechBubble(p *ui.Painter, bounds ui.Rect, cx, cy float32, text string, isSelf bool, alpha float32) {
	if alpha <= 0.02 || text == "" {
		return
	}
	stAttr := style.Of(style.FontSize(11), style.FontWeight(500))
	lay := p.ShapeText(text, stAttr, 196)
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
