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
// pluggable Module Harness — zero 3D engine, pure 2D 384x216 nearest-neighbor
// pixel canvas combining:
//   - Multi-part Sprite Stacking voxel Pelican Town buildings, bridges, sakura/
//     pine trees, lampposts, windsock, villagers, remote LAN colleagues, and
//     sprinting A2A Courier Cat sharing one physical depth buffer + 2.15x
//     vertical slice-explosion toggle.
//   - ~67k fixed-root directional grass blades driven by a unified vector wind
//     field (spring traveling waves, Kajiya-Kay golden crests, footstep parting
//     for both you & LAN friends, V = m/(1+0.68m) warm lighting, 4x4 Bayer).
//   - Zero-token LAN Multiplayer Host/Join room (live positions, spatial bubbles,
//     shared Pelican Town Bulletin Board, synced water ripples & sakura bursts,
//     and Pelican River Drift Bottles).
//   - Agent Lite Soul Integrations: real A2A Courier Cat delivery animation &
//     Brookside Focus-Timer Fishing + Drift Bottles.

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
	PlayerX    float32         `json:"player_x"`
	PlayerY    float32         `json:"player_y"`
	Outfit     int             `json:"outfit"`
	TimeMode   string          `json:"time_mode"`
	WindMode   string          `json:"wind_mode"`
	TotalSteps int             `json:"total_steps"`
	Status     string          `json:"status,omitempty"`
	Notes      []psTownNote    `json:"notes,omitempty"`
	Bottles    []psDriftBottle `json:"bottles,omitempty"`
	Catches    []string        `json:"catches,omitempty"`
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

	// Active compact drawer below canvas: "" | "lan" | "board" | "fishing"
	activeDrawer string
	draftBubble  string
	draftJoin    string
	draftNote    string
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
				if len(saved.Catches) > 0 {
					st.eng.fishing.catches = saved.Catches
				}
				st.room.mu.Lock()
				if strings.TrimSpace(saved.Status) != "" {
					st.room.myStatus = strings.TrimSpace(saved.Status)
				}
				if len(saved.Notes) > 0 {
					st.room.notes = saved.Notes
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
	var notes []psTownNote
	var bottles []psDriftBottle
	if st.room.mode != "client" {
		notes = append([]psTownNote(nil), st.room.notes...)
		bottles = append([]psDriftBottle(nil), st.room.bottles...)
	}
	st.room.mu.Unlock()

	payload := pixelStrollPersisted{
		PlayerX:    st.eng.playerX,
		PlayerY:    st.eng.playerY,
		Outfit:     st.eng.playerOutfit,
		TimeMode:   st.eng.timeMode,
		WindMode:   st.eng.windMode,
		TotalSteps: st.eng.totalSteps,
		Status:     status,
		Notes:      notes,
		Bottles:    bottles,
		Catches:    append([]string(nil), st.eng.fishing.catches...),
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
		Version:     "1.2.0",
		Author:      "Agent Lite",
		Description: "复刻星露谷「鹈鹕镇」的 384×216 纯 2D 体素切片与动态草海漫步小镇：支持局域网开房联机逛街、共享公告栏、A2A 橘猫传信动画、溪边番茄钟垂钓与漂流瓶。",
		Enabled:     true,
		SkillName:   "pixel-stroll",
		SkillMarkdown: `# 微风小镇 (pixel-stroll)
通过 ` + "`module_control`" + ` 操控像素漫步小镇（鹈鹕镇）模块（禁止直接读写 ` + "`modules_data/pixel-stroll/`" + `）：
- ` + "`status`" + `：查看角色位置、附近地标、步数、天色、风力、局域网房间状态与钓鱼状态。
- ` + "`walk_to`" + `：参数 ` + "`place`" + `（` + "`plaza`" + `/` + "`pierres`" + `/` + "`clinic`" + `/` + "`saloon`" + `/` + "`farmhouse`" + `/` + "`bridge`" + `/` + "`blacksmith`" + `/` + "`fountain`" + `/` + "`windsock`" + `），漫步前往地标。
- ` + "`set_atmosphere`" + `：参数 ` + "`time`" + `（` + "`morning`" + `/` + "`noon`" + `/` + "`sunset`" + `）、` + "`wind`" + `（` + "`gentle`" + `/` + "`breeze`" + `/` + "`gust`" + `）、` + "`slice_view`" + `（bool，切换 2.15× 切片拆解）。
- ` + "`set_outfit`" + `：参数 ` + "`outfit`" + `（0-3），切换像素穿搭。
- ` + "`say`" + `：参数 ` + "`text`" + `，头顶冒气泡并同步给局域网同镇同事。
- ` + "`lan_room`" + `：参数 ` + "`op`" + `（` + "`host`" + ` 开启小镇主机 / ` + "`join`" + ` 加入主机 / ` + "`leave`" + ` 离开 / ` + "`status`" + `），可选 ` + "`room_name`" + ` 或 ` + "`addr`" + `。
- ` + "`bulletin`" + `：参数 ` + "`op`" + `（` + "`list`" + ` / ` + "`post`" + `），可选 ` + "`text`" + `，查看或在皮埃尔门口全镇共享公告栏贴纸条。
- ` + "`fishing`" + `：参数 ` + "`op`" + `（` + "`start`" + ` / ` + "`reel`" + ` / ` + "`toss_bottle`" + `），可选 ` + "`seconds`" + `（默认 300）或 ` + "`text`" + `（漂流瓶内容）。
- ` + "`dispatch_courier`" + `：参数 ` + "`peer`" + `、` + "`subject`" + `、` + "`incoming`" + `（bool），在小镇派出 A2A 信使橘猫叼金信封跑腿送件。
- 打开看板内页：` + "`module_control(action:\"open_page\", module_id:\"pixel-stroll\", page_id:\"town\")`" + `；或用 ` + "`open_fragment(\"surface:module:pixel-stroll/town\")`" + ` 弹出桌面悬浮小镇卡片。`,
		Actions: []ModuleActionSpec{
			{Name: "status", Description: "查看微风小镇（鹈鹕镇）位置、局域网房间、公告栏与垂钓状态", ReadOnly: true},
			{Name: "walk_to", Description: "让小人漫步前往鹈鹕镇地标", ParamsHint: `{"place":"pierres"}`},
			{Name: "set_atmosphere", Description: "切换天色、风场或 2.15× 切片拆解视图", ParamsHint: `{"time":"sunset","wind":"breeze","slice_view":false}`},
			{Name: "set_outfit", Description: "切换小人像素穿搭（0-3）", ParamsHint: `{"outfit":2}`},
			{Name: "say", Description: "让小人冒头顶气泡并同步给局域网同镇同事", ParamsHint: `{"text":"去星之果实餐吧坐坐！"}`},
			{Name: "lan_room", Description: "局域网小镇开房/加入/离开（op: host|join|leave|status）", ParamsHint: `{"op":"host","room_name":"产品组的鹈鹕镇"}`},
			{Name: "bulletin", Description: "查看或发布皮埃尔门口全镇共享公告栏便签（op: list|post）", ParamsHint: `{"op":"post","text":"三点拼霸王茶姬！"}`},
			{Name: "fishing", Description: "溪边番茄钟挂机垂钓或向鹈鹕河扔漂流瓶（op: start|reel|toss_bottle）", ParamsHint: `{"op":"start","seconds":300}`},
			{Name: "dispatch_courier", Description: "在鹈鹕镇派出 A2A 信使橘猫叼金信封跑腿送件", ParamsHint: `{"peer":"Alice","subject":"方案已更新","incoming":true}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:       pixelStrollPageID,
				Title:    "微风小镇",
				Subtitle: "星露谷鹈鹕镇像素漫步 · 局域网联机 · 垂钓漂流瓶",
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
		tMode, wMode, sliceOn, outfit := e.timeMode, e.windMode, e.sliceTarget > 1.5, e.playerOutfit
		fishingOn, fishRemain := e.fishing.active, int(e.fishing.remainSec)
		remoteCnt := len(e.remotePlayers)
		st.mu.Unlock()

		st.room.mu.Lock()
		rMode, rName, rAddr, noteCnt, btlCnt := st.room.mode, st.room.roomName, st.room.hostAddr, len(st.room.notes), len(st.room.bottles)
		st.room.mu.Unlock()

		data := map[string]any{
			"landmark":     landmark,
			"hint":         hint,
			"x":            px,
			"y":            py,
			"total_steps":  steps,
			"grass_blades": grass,
			"time_mode":    tMode,
			"wind_mode":    wMode,
			"slice_view":   sliceOn,
			"outfit":       outfit,
			"outfit_name":  pixelStrollOutfitNames[outfit%len(pixelStrollOutfitNames)],
			"lan_mode":     rMode,
			"room_name":    rName,
			"room_addr":    rAddr,
			"players":      1 + remoteCnt,
			"notes_count":  noteCnt,
			"bottle_count": btlCnt,
			"fishing":      fishingOn,
			"fish_remain":  fishRemain,
		}
		msg := fmt.Sprintf("当前漫步在「%s」（累计 %d 步 · 联机模式 %s · 同镇 %d 人 · 公告 %d 条 · 漂流瓶 %d 个）",
			landmark, steps, rMode, 1+remoteCnt, noteCnt, btlCnt)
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

	case "bulletin":
		op, _ := payload["op"].(string)
		if strings.EqualFold(strings.TrimSpace(op), "post") {
			text, _ := payload["text"].(string)
			note, ok := st.postBulletinNote(s, text)
			if !ok {
				return ModuleActionResult{}, fmt.Errorf("text is required for bulletin post")
			}
			s.pixelStrollInvalidate()
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("已在皮埃尔门口公告栏贴出便签：「%s」", note.Text),
				Data:    map[string]any{"note": note},
			}, nil
		}
		st.room.mu.Lock()
		notes := append([]psTownNote(nil), st.room.notes...)
		st.room.mu.Unlock()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("鹈鹕镇公告栏目前共有 %d 条共享便签", len(notes)),
			Data:    map[string]any{"notes": notes},
		}, nil

	case "fishing":
		op, _ := payload["op"].(string)
		switch strings.ToLower(strings.TrimSpace(op)) {
		case "start":
			sec := koiAsInt(payload["seconds"], 300)
			st.mu.Lock()
			st.eng.startFishing(sec)
			st.mu.Unlock()
			s.pixelStrollInvalidate()
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("小人已前往鹈鹕河畔支起鱼竿，开启 %d 秒专注垂钓！", sec),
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
			return ModuleActionResult{}, fmt.Errorf("unknown fishing op %q (use start|reel|toss_bottle)", op)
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
	totalSteps := e.totalSteps
	timeMode := e.timeMode
	windMode := e.windMode
	sliceActive := e.sliceTarget > 1.5
	outfitIdx := e.playerOutfit % len(pixelStrollOutfitNames)
	fishingActive := e.fishing.active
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
	notes := append([]psTownNote(nil), st.room.notes...)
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
		// 1. Slim Quiet M3E status & utility bar above the 384x216 viewport
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			s.consolePill("📍 "+nearLandmark, theme.SurfaceContainer, theme.Ink)
			s.consolePill(fmt.Sprintf("👣 %d 步", totalSteps), theme.SurfaceContainer, theme.Ink2)

			lanTag := "🌐 单机小镇"
			switch lanMode {
			case "host":
				lanTag = fmt.Sprintf("🌐 主机 · %d 人在线", 1+remoteCount)
			case "client":
				lanTag = fmt.Sprintf("🌐 联机 · %d 人在线", 1+remoteCount)
			}
			s.consolePill(lanTag, theme.SurfaceLow, theme.Ink2)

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

		// 2. Crisp nearest-neighbor 384x216 Pelican Town viewport
		vpH := float32(396)
		if compact {
			vpH = 276
		}
		ui.Box().Key("ps-viewport").Style(
			style.Width(style.Fill), style.Height(vpH), style.Radius(16),
			style.Background(style.Hex("#1E2C22")),
			style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Cursor(style.CursorPointer),
		).Focusable().Role(ui.RoleButton).
			Label(s.tr("微风小镇像素画布（点击漫步或投石激水，WASD/方向键行走，空格扬花瓣）", "Breeze Town pixel canvas (click to stroll or skip pebbles, WASD/Arrows to walk, Space to wave)")).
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
					if st.pointerDown && time.Since(st.lastDragWalk) >= 85*time.Millisecond {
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

		// 3. Quick stroll destinations across Pelican Town
		ui.Row().Style(style.Align(style.Center), style.Gap(5), style.Wrap(true)).Children(func() {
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
		})

		// 4. Atmosphere + Wind + 3 Feature Drawers (LAN Host/Join, Bulletin Board, Fishing/Bottles)
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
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

			ui.Spacer()

			lanBtnLbl := "🌐 局域网联机"
			if lanMode == "host" {
				lanBtnLbl = "🌐 主机运行中"
			} else if lanMode == "client" {
				lanBtnLbl = "🌐 已联机"
			}
			s.consoleQuietBtn("ps-tab-lan", lanBtnLbl, func() { toggleDrawer("lan") })
			s.consoleQuietBtn("ps-tab-board", fmt.Sprintf("📋 公告栏(%d)", len(notes)), func() { toggleDrawer("board") })

			fishBtnLbl := fmt.Sprintf("🎣 垂钓/漂流瓶(%d)", bottleCount)
			if fishingActive {
				fishBtnLbl = fmt.Sprintf("🎣 垂钓中 %02d:%02d", fishRemain/60, fishRemain%60)
			}
			s.consoleQuietBtn("ps-tab-fish", fishBtnLbl, func() { toggleDrawer("fishing") })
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

		// 6. Toggleable Compact Feature Drawers (only ONE open at a time, pure Quiet M3E!)
		switch drawer {
		case "lan":
			s.renderPixelStrollLANDrawer(st, lanMode, roomName, roomAddr, roomErr, myStatus, discovered, remoteRoster)
		case "board":
			s.renderPixelStrollBulletinDrawer(st, notes)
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

func (s *Shell) renderPixelStrollBulletinDrawer(st *pixelStrollState, notes []psTownNote) {
	noteSig := s.strSig("ps:board:note", &st.draftNote)
	postNote := func() {
		v := strings.TrimSpace(noteSig.Peek())
		if v == "" {
			return
		}
		if _, ok := st.postBulletinNote(s, v); ok {
			s.setStr("ps:board:note", &st.draftNote, "")
			s.pixelStrollInvalidate()
		}
	}

	s.consoleCard("ps-drawer-board", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text("📋 鹈鹕镇共享公告栏（皮埃尔杂货店门口）").Style(style.FontSize(curLook().Type.Meta), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Text("联机时全镇实时同步").Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3))
		})
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
			s.bindInput("ps:board:note", &st.draftNote, nil).
				Placeholder("贴一张全镇便签（拼奶茶、约饭、分享发现…）").
				OnSubmit(postNote).
				Key("ps-note-in").Label("公告栏新便签").
				Style(style.Grow(1), s.consoleInputStyle())
			s.consolePrimaryBtn("ps-note-post", "贴便签", postNote)
		})
		limit := min(5, len(notes))
		s.consoleList("ps-notes-list", limit, func(i int) {
			n := notes[i]
			s.consoleRow("ps-note-"+n.ID, nil, func() {
				s.consolePill(n.Author, theme.SurfaceLow, theme.Ink2)
				ui.Text(n.Text).Style(style.Grow(1), style.FontSize(curLook().Type.Meta), style.TextColor(theme.Ink), style.SingleLine(true))
				ui.Text(n.CreatedAt).Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3), style.NoShrink(true))
				s.consoleGhostBtn("ps-like-"+n.ID, fmt.Sprintf("👍 %d", n.Likes), func() {
					st.likeBulletinNote(s, n.ID)
					s.pixelStrollInvalidate()
				})
			})
		})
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
	var sliceScale float32
	var nearLandmark string
	var fishingActive bool
	var fishRemain int
	var fishFrac float32
	var needReelCatch bool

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
	sliceScale = e.sliceScale
	nearLandmark = e.nearLandmark
	fishingActive = e.fishing.active && !e.fishing.walkingToSpot
	fishRemain = int(e.fishing.remainSec)
	if e.fishing.totalSec > 0 {
		fishFrac = clampF32(1.0-e.fishing.remainSec/e.fishing.totalSec, 0, 1)
	}

	// Speech bubbles (player + NPCs + remote LAN colleagues)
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
	for _, rp := range e.remotePlayers {
		sx := rp.X - e.camX
		sy := rp.Y - e.camY - 20*e.sliceScale
		if sx > -20 && sx < psViewW+20 && sy > -20 && sy < psViewH+20 {
			lbl := rp.Name
			if rp.Fishing {
				lbl += " 🎣"
			} else if rp.Status != "" {
				lbl += " · " + rp.Status
			}
			nameTags = append(nameTags, psNameTagOverlay{name: lbl, sx: sx, sy: rp.Y - e.camY + 6})
			if rp.Bubble != "" && rp.BubbleTTL > 0 {
				bubbles = append(bubbles, psSpeechOverlay{
					text:    rp.Name + "：" + rp.Bubble,
					sx:      sx,
					sy:      sy - 4,
					isSelf:  false,
					ttlFrac: clampF32(rp.BubbleTTL/0.6, 0, 1),
				})
			}
		}
	}
	st.mu.Unlock()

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
		p.AnimationFrameRate(30)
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

		// Live Brookside Focus Fishing timer pill in top-right!
		if fishingActive {
			fTxt := fmt.Sprintf("🎣 专注垂钓 · %02d:%02d", fishRemain/60, fishRemain%60)
			stAttr := style.Of(style.FontSize(10.5), style.FontWeight(600))
			if lay := p.ShapeText(fTxt, stAttr, 180); lay != nil {
				bw := lay.Width + 18
				bh := lay.Height + 11
				rect := ui.Rect{X: imgRect.X + imgRect.W - bw - 10, Y: imgRect.Y + 10, W: bw, H: bh}
				p.Fill(rect, style.Hex("#1C2F3A"), 12)
				p.Border(rect, style.Hex("#7CC6DF"), 1, 12)
				p.Text(lay, rect.X+9, rect.Y+4, style.Hex("#ECF9FF"))
				// Slim focus progress track
				barW := (bw - 18) * fishFrac
				p.Fill(ui.Rect{X: rect.X + 9, Y: rect.Y + bh - 4, W: bw - 18, H: 2}, style.RGBA(255, 255, 255, 0.2), 1)
				if barW > 1 {
					p.Fill(ui.Rect{X: rect.X + 9, Y: rect.Y + bh - 4, W: barW, H: 2}, style.Hex("#8DE0C2"), 1)
				}
			}
		}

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
