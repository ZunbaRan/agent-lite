package shell

import (
	"fmt"
	"math"
	"strings"
)

type psAdventure struct {
	scene        string
	backdrop     *psBackdrop
	selected     string
	revision     uint64
	pendingVisit string
	trip         []psPoint
	effect       string
	effectTTL    float32
	roll         int
	reading      int
}

type psPoint struct{ x, y float32 }

type psStop struct {
	scene, id, label string
	x, y             float32
}

var psStops = []psStop{
	{"", "ridge", "上后山", 1035, 95},
	{"", "tavern", "进风铃酒馆", 1336, 681},
	{"", "library", "进河畔书屋", 2236, 962},
	{"ridge", "exit", "下山", 481, 487},
	{"ridge", "bell", "敲响风铃", 222, 304},
	{"ridge", "wish", "对着湖许愿", 710, 322},
	{"ridge", "fire", "围炉烤棉花糖", 418, 353},
	{"tavern", "exit", "推门出去", 480, 455},
	{"tavern", "ale", "点杯麦酒", 407, 264},
	{"tavern", "juice", "苹果气泡饮", 554, 264},
	{"tavern", "dice", "掷骰子", 691, 351},
	{"tavern", "music", "摇摆唱片机", 240, 250},
	{"library", "exit", "回到河岸", 480, 455},
	{"library", "book", "抽一张旧书签", 311, 263},
	{"library", "poem", "翻开漂流诗集", 610, 337},
	{"library", "tea", "泡一杯山茶", 720, 262},
}

func psSceneName(scene string) string {
	switch scene {
	case "ridge":
		return "云杉后山"
	case "tavern":
		return "风铃酒馆"
	case "library":
		return "河畔书屋"
	}
	return "微风小镇"
}

func psDist(dx, dy float32) float32 { return float32(math.Hypot(float64(dx), float64(dy))) }

func (e *psEngine) stop(id string) (psStop, bool) {
	for _, spot := range psStops {
		if spot.scene == e.scene && spot.id == id {
			return spot, true
		}
	}
	return psStop{}, false
}

func (e *psEngine) canStep(wx, wy float32) bool {
	switch e.scene {
	case "ridge":
		if wx < 96 || wx > 866 || wy < 232 || wy > 495 {
			return false
		}
		return wy > psRidgeEdge(wx)+8 && psLakeDist(wx, wy) > 1
	case "tavern", "library":
		if wx < 197 || wx > 764 || wy < 255 || wy > 455 {
			return false
		}
		if wy > 323 && wy < 365 && ((wx > 232 && wx < 352) || (wx > 607 && wx < 728)) {
			return false
		}
		return true
	default:
		return e.canWalk(wx, wy)
	}
}

func (e *psEngine) townExit() psPoint {
	for _, spot := range psStops {
		if spot.scene == "" && spot.id == e.scene {
			return e.walkableNear(spot.x, spot.y+26)
		}
	}
	return psPoint{1088, 646}
}

func (e *psEngine) walkableNear(wx, wy float32) psPoint {
	for radius := 0; radius <= 100; radius += 5 {
		for _, dir := range [][2]float32{{0, 1}, {1, 0}, {-1, 0}, {0, -1}, {1, 1}, {-1, 1}, {1, -1}, {-1, -1}} {
			px, py := wx+float32(radius)*dir[0], wy+float32(radius)*dir[1]
			if e.canWalk(px, py) {
				return psPoint{px, py}
			}
		}
	}
	return psPoint{1088, 646}
}

func (e *psEngine) arrive(scene string, point psPoint) {
	if e.scene != scene {
		e.remotePlayers = nil
	}
	e.psGrassMotion = psGrassMotion{}
	e.scene = scene
	e.backdrop = nil
	e.selected, e.pendingVisit, e.pendingActionKind, e.effect = "", "", "", ""
	e.trip = nil
	e.hasTarget = false
	e.targetRingAge, e.effectTTL, e.playerBubTTL = 0, 0, 0
	e.playerVX, e.playerVY, e.playerBob = 0, 0, 0
	e.playerX, e.playerY = point.x, point.y
	e.playerFacing = -math.Pi / 2
	e.camX, e.camY = point.x-psViewW/2, point.y-psViewH/2
	e.clampCamera()
	e.updateNearbyLandmark()
	e.revision++
}

func (e *psEngine) travel(id string) bool {
	if e.fishing.active {
		e.notice("先收起鱼竿再出发吧")
		return false
	}
	switch id {
	case "exit":
		if e.scene == "" {
			return false
		}
		e.arrive("", e.townExit())
	case "ridge":
		e.arrive(id, psPoint{480, 420})
	case "tavern", "library":
		e.arrive(id, psPoint{480, 389})
	default:
		for _, place := range e.landmarks {
			if place.id == id {
				e.arrive("", e.walkableNear(place.wx, place.wy))
				return true
			}
		}
		return false
	}
	return true
}

func (e *psEngine) notice(text string) {
	e.playerBubble = text
	e.playerBubTTL = 4
}

func (e *psEngine) useStop(id string) bool {
	if _, ok := e.stop(id); !ok {
		return false
	}
	e.clearRoute()
	var line string
	switch id {
	case "exit", "ridge", "tavern", "library":
		return e.travel(id)
	case "ale":
		line = "🍻 举杯！敬准时下班的我们。"
	case "juice":
		line = "🍎 气泡在鼻尖炸开了，干杯！"
	case "dice":
		e.roll = 1 + int(e.randF()*6)%6
		line = fmt.Sprintf("🎲 掷出了 %d 点！到你了。", e.roll)
	case "music":
		line = "♫ 换首唱片，来跳支舞！"
	case "tea":
		line = "一盏山茶，闻起来像刚下完雨。"
	case "bell":
		line = "叮——山谷里还有第二声。"
	case "fire":
		line = "棉花糖烤得刚好，分你一半。"
	case "wish":
		line = "把愿望折成纸船，放进湖里。"
	case "poem", "book":
		lines := []string{"山顶的风铃，替没说出口的话响了三次。", "借书人留言：我在酒馆留了一首歌。", "一朵小雏菊从书页里掉了出来。"}
		if id == "poem" {
			lines = []string{"今天的云，没有打卡，也走了好远。", "河水把晚霞，慢慢搬回家。", "山风翻过下一页，月亮正好读到你。"}
		}
		line = lines[e.reading%len(lines)]
		e.reading++
	default:
		return false
	}
	e.effect, e.effectTTL = id, 4
	e.notice(line)
	e.lastPlayerAction = line
	e.revision++
	return true
}

func (e *psEngine) activeEffect() string {
	if e.effectTTL <= 0 {
		return ""
	}
	if e.effect == "dice" {
		return fmt.Sprintf("dice%d", e.roll)
	}
	return e.effect
}

func (e *psEngine) nearestNPC() *psNPC {
	var best *psNPC
	radius := float32(100)
	for _, resident := range e.npcs {
		if resident.scene != e.scene {
			continue
		}
		if dist := psDist(e.playerX-resident.wx, e.playerY-resident.wy); dist < radius {
			best, radius = resident, dist
		}
	}
	return best
}

func (e *psEngine) interact() bool {
	if e.fishing.active {
		return false
	}
	var nearest psStop
	radius := float32(61)
	for _, spot := range psStops {
		if spot.scene != e.scene {
			continue
		}
		if dist := psDist(e.playerX-spot.x, e.playerY-spot.y); dist < radius {
			nearest, radius = spot, dist
		}
	}
	if nearest.id != "" {
		return e.useStop(nearest.id)
	}
	if resident := e.nearestNPC(); resident != nil {
		e.selectResident(resident)
		return true
	}
	return false
}

func (e *psEngine) visitAt(wx, wy float32) bool {
	for _, resident := range e.npcs {
		baseX, baseY := e.screenAt(resident.wx, resident.wy)
		clickX, clickY := e.screenAt(wx, wy)
		if resident.scene == e.scene && math.Abs(float64(clickX-baseX)) <= 18 && clickY >= baseY-53 && clickY <= baseY+4 {
			if psDist(e.playerX-resident.wx, e.playerY-resident.wy) < 100 {
				e.selectResident(resident)
			} else {
				resident.pauseTimer = 8
				e.approach(resident.id, resident.wx, resident.wy+20)
			}
			return true
		}
	}
	for _, spot := range psStops {
		if spot.scene != e.scene {
			continue
		}
		clickX, clickY := e.screenAt(wx, wy)
		baseX, baseY := e.screenAt(spot.x, spot.y)
		hit := math.Abs(float64(clickX-baseX)) < 47 && clickY > baseY-43 && clickY < baseY+15
		if e.scene == "" && spot.id != "ridge" {
			hit = math.Abs(float64(clickX-baseX)) < 55 && clickY > baseY-99 && clickY < baseY+15
		}
		if hit {
			if psDist(e.playerX-spot.x, e.playerY-spot.y) < 72 {
				e.useStop(spot.id)
			} else {
				e.approach(spot.id, spot.x, spot.y+17)
			}
			return true
		}
	}
	return false
}

func (e *psEngine) advanceVisit() {
	if e.hasTarget || len(e.trip) == 0 {
		return
	}
	next := e.trip[0]
	e.trip = e.trip[1:]
	e.targetX, e.targetY, e.hasTarget = next.x, next.y, true
}

func (e *psEngine) finishVisit() {
	if e.hasTarget || len(e.trip) > 0 || e.pendingVisit == "" {
		return
	}
	id := e.pendingVisit
	e.pendingVisit = ""
	if strings.HasPrefix(id, "npc-") {
		for _, resident := range e.npcs {
			if resident.id == id && resident.scene == e.scene && psDist(e.playerX-resident.wx, e.playerY-resident.wy) < 100 {
				e.selectResident(resident)
				return
			}
		}
		e.notice("走近一点，点镇民再打招呼吧")
		return
	}
	if spot, ok := e.stop(id); ok && psDist(e.playerX-spot.x, e.playerY-spot.y) < 75 {
		e.useStop(id)
	}
}

func (e *psEngine) clearRoute() {
	e.pendingVisit = ""
	e.trip = nil
	e.pendingActionKind = ""
	e.hasTarget = false
}

func (e *psEngine) openSegment(from, to psPoint) bool {
	count := 1 + int(psDist(to.x-from.x, to.y-from.y)/4)
	for index := 1; index <= count; index++ {
		fraction := float32(index) / float32(count)
		if !e.canStep(from.x+(to.x-from.x)*fraction, from.y+(to.y-from.y)*fraction) {
			return false
		}
	}
	return true
}

func (e *psEngine) approach(id string, wx, wy float32) {
	e.clearRoute()
	start := psPoint{e.playerX, e.playerY}
	goal := psPoint{wx, wy}
	if e.openSegment(start, goal) {
		e.trip = []psPoint{goal}
	} else {
		const grid = 12
		const cols = psWorldW/grid + 1
		const rows = psWorldH/grid + 1
		origin := int(start.y/grid)*cols + int(start.x/grid)
		point := func(key int) psPoint {
			return psPoint{start.x + float32(key%cols-origin%cols)*grid, start.y + float32(key/cols-origin/cols)*grid}
		}
		previous := make([]int, cols*rows)
		previous[origin] = -1
		queue := []int{origin}
		best, bestDist := origin, psDist(wx-start.x, wy-start.y)
		for head := 0; head < len(queue); head++ {
			key := queue[head]
			here := point(key)
			if dist := psDist(here.x-wx, here.y-wy); dist < bestDist {
				best, bestDist = key, dist
				if dist < 10 {
					break
				}
			}
			for _, delta := range [...]int{1, -1, cols, -cols, cols + 1, cols - 1, -cols + 1, -cols - 1} {
				next := key + delta
				if next <= 0 || next >= len(previous) || previous[next] != 0 || !e.openSegment(here, point(next)) {
					continue
				}
				previous[next] = key
				queue = append(queue, next)
			}
		}
		if bestDist > 42 {
			e.notice("这边走不通，换个落脚点吧")
			return
		}
		var reverse []psPoint
		for key := best; key != origin; key = previous[key] {
			reverse = append(reverse, point(key))
		}
		here := start
		for len(reverse) > 0 {
			index := 0
			for index+1 < len(reverse) && !e.openSegment(here, reverse[index]) {
				index++
			}
			here = reverse[index]
			e.trip = append(e.trip, here)
			reverse = reverse[:index]
		}
	}
	e.pendingVisit = id
	e.targetRingAge = 0.65
	e.advanceVisit()
}
