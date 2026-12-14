package shell

import (
	"image"
	"math"
	"strings"
)

// ==================== PIXEL STROLL ENGINE (384x216 PURE-GO) ====================
//
// Zero-3D-engine 2D pixel renderer matching the reference video's two core pillars:
//   1. Multi-part Sprite Stacking voxel structures, sakura/pine trees, bridge,
//      windsock, lanterns, and articulated strolling characters — all rasterized
//      into a single shared physical depth buffer (depth = wy*cosE + wz*sinE,
//      strictly zero positive depth bias on dust/petals/smoke) with a live
//      2.15x vertical slice-explosion toggle to inspect every 2D voxel layer.
//   2. ~40,000 fixed-root directional grass blades (10k-14k visible per frame)
//      driven by a unified vector wind field:
//        - Traveling spring wind waves with Kajiya-Kay golden-yellow rim crests
//          and 3-6px clump brightness grouping + world-locked 4x4 Bayer dithering.
//        - Footstep parting vortices when strolling through tall grass.
//        - 5-layer cobblestone mountain stream with strict water mask (zero grass
//          in water, zero water ripples on land) & concentric ripple rings.
//        - Warm streetlamp & shop-window glow compressed with V = m / (1 + 0.68m)
//          so lit grass tips turn warm honey-gold while roots stay deep green.
//        - Drifting stepped cloud shadows that shift sakura petals from pearl-white
//          in sunlight to cool lavender-plum in shadow.

const (
	psViewW  = 384
	psViewH  = 216
	psWorldW = 768
	psWorldH = 512

	psCosE = 0.61566 // cos(52 deg)
	psSinE = 0.78801 // sin(52 deg)
)

// World-locked 4x4 Bayer ordered dithering threshold matrix (0..15).
var psBayer4x4 = [4][4]uint8{
	{0, 8, 2, 10},
	{12, 4, 14, 6},
	{3, 11, 1, 9},
	{15, 7, 13, 5},
}

// Surface/terrain masks for strict grass-water separation.
const (
	psMaskGrass uint8 = 0
	psMaskPath  uint8 = 1
	psMaskWater uint8 = 2
	psMaskSolid uint8 = 3 // building footprints & solid trunks
)

type psRGB struct {
	R, G, B uint8
}

type psGrassBlade struct {
	wx, wy     uint16
	height     uint8 // 4..8 px
	clumpShade int8  // -18..+18 grouped in 4x4 world cells
	phase      uint8 // 0..255
	flower     uint8 // 0=none, 1=cream, 2=sky, 3=buttercup
}

type psVoxel struct {
	dx, dy, dz int8
	col        psRGB
	mat        uint8 // 0=matte, 1=roof/satin, 2=glass/glow, 3=foliage, 4=wood
}

type psVoxelModel struct {
	voxels []psVoxel
	minZ   int8
	maxZ   int8
	radX   int
	radY   int
}

type psProp struct {
	kind      string // "bakery" | "cafe" | "florist" | "sakura" | "pine" | "lamp" | "bench" | "notice" | "windsock" | "bridge"
	name      string
	wx, wy    float32
	model     *psVoxelModel
	swayAmp   float32 // secondary spring sway for sakura/pine/windsock
	swayPhase float32
	swayX     float32
	swayY     float32
	swayVX    float32
	swayVY    float32
	lightR    float32 // warm lantern / shop window glow radius (world px)
	lightStr  float32 // glow strength m
	lightZ    float32 // height of warm light source
}

type psLightSource struct {
	wx, wy, wz float32
	radius     float32
	strength   float32
}

type psParticle struct {
	kind           uint8 // 0=sakura petal, 1=footstep dust/grass speck, 2=chimney smoke
	wx, wy, wz     float32
	vx, vy, vz     float32
	age, maxAge    float32
	phase          float32
	col            psRGB
}

type psWaterRipple struct {
	wx, wy      float32
	age, maxAge float32
	maxR        float32
}

type psNPC struct {
	id         string
	name       string
	role       string // "baker" | "barista" | "florist" | "cat"
	wx, wy     float32
	homeX      float32
	homeY      float32
	targetX    float32
	targetY    float32
	facing     float32
	walkPhase  float32
	speed      float32
	pauseTimer float32
	outfit     int
	greeting   string
	bubble     string
	bubbleTTL  float32
}

type psLandmark struct {
	id     string
	name   string
	wx, wy float32
	radius float32
	hint   string
}

type psEngine struct {
	fb      *image.RGBA
	depth   []float32 // psViewW * psViewH shared depth buffer
	terrain []uint8   // psWorldW * psWorldH ground RGBA (4 bytes/px) prebaked
	mask    []uint8   // psWorldW * psWorldH psMask*
	waterD  []uint8   // psWorldW * psWorldH 0..5 water depth layer

	// Spatial buckets of grass blades indexed by row band (16px tall bands) for fast frustum culling.
	grassBands [][]psGrassBlade
	totalGrass int

	props     []*psProp
	lights    []psLightSource
	landmarks []psLandmark
	npcs      []*psNPC
	particles []psParticle
	ripples   []psWaterRipple

	// Models reused across entities
	charModels [4]*psVoxelModel
	catModel   *psVoxelModel

	// Playable character state
	playerX       float32
	playerY       float32
	playerVX      float32
	playerVY      float32
	playerFacing  float32 // radians
	playerBob     float32
	playerOutfit  int
	hasTarget     bool
	targetX       float32
	targetY       float32
	targetRingAge float32
	stepAccum     float32
	totalSteps    int
	playerBubble  string
	playerBubTTL  float32
	nearLandmark  string
	nearHint      string

	// Camera (smooth follow, integer-snapped at render time)
	camX float32
	camY float32

	// Atmosphere & wind & slice-view
	timeMode    string  // "morning" | "noon" | "sunset"
	windMode    string  // "gentle" | "breeze" | "gust"
	sliceTarget float32 // 1.0 normal, 2.15 vertical slice explosion
	sliceScale  float32
	simTime     float32
	rng         uint64
}

func newPixelStrollEngine() *psEngine {
	e := &psEngine{
		fb:          image.NewRGBA(image.Rect(0, 0, psViewW, psViewH)),
		depth:       make([]float32, psViewW*psViewH),
		terrain:     make([]uint8, psWorldW*psWorldH*4),
		mask:        make([]uint8, psWorldW*psWorldH),
		waterD:      make([]uint8, psWorldW*psWorldH),
		grassBands:  make([][]psGrassBlade, (psWorldH+15)/16),
		playerX:     346,
		playerY:     268,
		playerFacing: math.Pi * 0.5,
		timeMode:    "noon",
		windMode:    "breeze",
		sliceTarget: 1.0,
		sliceScale:  1.0,
		rng:         0x51a7c0ffee123456,
	}
	e.buildModels()
	e.buildWorld()
	e.populateGrass()
	e.populateNPCs()
	e.seedInitialPetals()
	e.camX = e.playerX - float32(psViewW)/2
	e.camY = e.playerY - float32(psViewH)/2
	e.clampCamera()
	e.updateNearbyLandmark()
	return e
}

func (e *psEngine) randF() float32 {
	e.rng ^= e.rng << 13
	e.rng ^= e.rng >> 7
	e.rng ^= e.rng << 17
	return float32(e.rng&0xFFFFFF) / float32(0x1000000)
}

func psHash2(x, y int) uint32 {
	h := uint32(x*374761393 + y*668265263)
	h = (h ^ (h >> 13)) * 1274126177
	return h ^ (h >> 16)
}

func psHash2F(x, y int) float32 {
	return float32(psHash2(x, y)&0xFFFF) / 65535.0
}

func psClampU8(v float32) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func psMixRGB(a, b psRGB, t float32) psRGB {
	if t <= 0 {
		return a
	}
	if t >= 1 {
		return b
	}
	return psRGB{
		R: psClampU8(float32(a.R)*(1-t) + float32(b.R)*t),
		G: psClampU8(float32(a.G)*(1-t) + float32(b.G)*t),
		B: psClampU8(float32(a.B)*(1-t) + float32(b.B)*t),
	}
}

// streamCenterX returns the gently meandering X coordinate of the 5-layer
// cobblestone mountain stream at world Y.
func streamCenterX(wy float32) float32 {
	// Diagonal sweep from upper-right (~545) to lower-left (~385), gently winding
	base := 555.0 - wy*0.30
	return base + 26.0*float32(math.Sin(float64(wy)*0.015+0.4)) + 10.0*float32(math.Sin(float64(wy)*0.038))
}

func streamHalfWidth(wy float32) float32 {
	return 22.0 + 4.5*float32(math.Sin(float64(wy)*0.022+1.2))
}

// isBridgeFootprint returns true on the wooden footbridge crossing the stream
// around wy=266 (connecting the village main street seamlessly across water).
func isBridgeFootprint(wx, wy float32) bool {
	cx := streamCenterX(266)
	return wy >= 250 && wy <= 284 && wx >= cx-34 && wx <= cx+34
}

func (e *psEngine) buildWorld() {
	// 1. Paint ground, 5-layer pebble stream, warm village cobblestone promenade, and plaza.
	for y := 0; y < psWorldH; y++ {
		fy := float32(y)
		scx := streamCenterX(fy)
		shw := streamHalfWidth(fy)
		for x := 0; x < psWorldW; x++ {
			fx := float32(x)
			idx := y*psWorldW + x

			// Distance from stream centerline
			distStream := float32(math.Abs(float64(fx - scx)))
			inBridge := isBridgeFootprint(fx, fy)

			// Organic edge wobble so cobblestone streets blend softly into tall grass
			edgeWobX := 2.4*float32(math.Sin(float64(fy)*0.11+0.5)) + 1.4*float32(math.Cos(float64(fy)*0.23))
			edgeWobY := 2.2*float32(math.Sin(float64(fx)*0.09+1.2)) + 1.3*float32(math.Cos(float64(fx)*0.21))

			// Main cobblestone village street & cozy plaza
			mainRoadY := 268.0 + 7.0*float32(math.Sin(float64(fx)*0.014))
			onMainRoad := float32(math.Abs(float64(fy-mainRoadY))) < 16.5+edgeWobY*0.45 && fx >= 48 && fx <= psWorldW-44
			// North side-lane up to Bakery (now right beside village square!) & Florist
			onBakeryLane := fx >= 232+edgeWobX*0.4 && fx <= 284+edgeWobX*0.4 && fy >= 216 && fy <= mainRoadY+6
			onFloristLane := fx >= 554+edgeWobX*0.4 && fx <= 604+edgeWobX*0.4 && fy >= 200 && fy <= mainRoadY+6
			// South cozy square & brookside cafe patio (organic rounded curves!)
			dxSq, dySq := fx-324, fy-296
			inSquare := dxSq*dxSq*0.62+dySq*dySq < (44+edgeWobX)*(44+edgeWobX)
			dxCf, dyCf := fx-548, fy-324
			onCafePatio := dxCf*dxCf*0.72+dyCf*dyCf < (48+edgeWobY)*(48+edgeWobY)

			onPath := onMainRoad || onBakeryLane || onFloristLane || inSquare || onCafePatio
			nearPath := !onPath && (float32(math.Abs(float64(fy-mainRoadY))) < 19.5+edgeWobY*0.45 && fx >= 46 && fx <= psWorldW-42 ||
				dxSq*dxSq*0.62+dySq*dySq < (47+edgeWobX)*(47+edgeWobX) ||
				dxCf*dxCf*0.72+dyCf*dyCf < (51+edgeWobY)*(51+edgeWobY))

			// Base meadow soil/under-grass color with 4x4 clump variation
			clump := psHash2F(x/5, y/5)
			micro := psHash2F(x, y)
			var col psRGB
			if distStream < shw {
				// 5-layer mountain stream (strict water mask!)
				e.mask[idx] = psMaskWater
				rel := distStream / shw // 0 = deepest center, 1 = bank edge
				switch {
				case rel < 0.28:
					e.waterD[idx] = 5
					col = psRGB{20, 74, 118} // deep indigo-cobalt
				case rel < 0.52:
					e.waterD[idx] = 4
					col = psRGB{32, 104, 152} // rich cobalt
				case rel < 0.74:
					e.waterD[idx] = 3
					col = psRGB{48, 138, 184} // bright cerulean
				case rel < 0.90:
					e.waterD[idx] = 2
					col = psRGB{84, 178, 198} // shallow turquoise
				default:
					e.waterD[idx] = 1
					col = psRGB{134, 186, 176} // wet pebble edge
				}
				// Subtle submerged 2-3px river pebbles in shallow layers
				pebH := psHash2F(x/2, y/2)
				if pebH > 0.78 && e.waterD[idx] <= 3 {
					col = psMixRGB(col, psRGB{166, 196, 192}, 0.32)
				} else if pebH < 0.14 && e.waterD[idx] <= 4 {
					col = psMixRGB(col, psRGB{18, 56, 86}, 0.28)
				}
				if inBridge {
					// Wooden bridge spans over water (walkable!)
					e.mask[idx] = psMaskPath
				}
			} else if distStream < shw+5.5 && !inBridge {
				// Pebble & damp moss bank right alongside stream (zero grass in water!)
				e.mask[idx] = psMaskPath
				pebH := psHash2F(x/2, y/2)
				if pebH > 0.62 {
					col = psRGB{148, 152, 138} // wet river pebble
				} else if pebH > 0.34 {
					col = psRGB{114, 124, 104} // damp bank stone
				} else {
					col = psRGB{84, 108, 78} // mossy stream edge
				}
			} else if onPath {
				e.mask[idx] = psMaskPath
				// Cozy Stardew cobblestone & warm ochre-cream flagstones
				bx := x / 7
				by := y / 5
				ox := (x + (by&1)*3) % 7
				oy := y % 5
				stoneH := psHash2F(bx+(by&1)*13, by)
				if ox == 0 || oy == 0 {
					// Soft warm soil seam between flagstones
					col = psRGB{164, 140, 106}
				} else {
					warm := psMixRGB(psRGB{216, 194, 154}, psRGB{194, 174, 138}, stoneH)
					if micro > 0.72 {
						warm = psMixRGB(warm, psRGB{234, 218, 184}, 0.32)
					}
					col = warm
				}
			} else if nearPath {
				// Soft warm dirt-and-clover shoulder between cobblestones and tall grass
				e.mask[idx] = psMaskGrass
				col = psMixRGB(psRGB{132, 124, 86}, psRGB{74, 122, 64}, micro)
			} else {
				// Lush meadow ground under tall grass
				e.mask[idx] = psMaskGrass
				col = psMixRGB(psRGB{34, 92, 54}, psRGB{62, 138, 60}, clump*0.75+micro*0.25)
			}

			off := idx * 4
			e.terrain[off+0] = col.R
			e.terrain[off+1] = col.G
			e.terrain[off+2] = col.B
			e.terrain[off+3] = 255
		}
	}

	// 2. Place Sprite-Stacked Buildings, Bridge, Streetlamps, Benches, Windsock & Trees!
	bakeryModel := buildCottageModel(psRGB{208, 98, 66}, psRGB{244, 232, 206}, psRGB{122, 82, 56}, true)
	cafeModel := buildCafeModel()
	floristModel := buildCottageModel(psRGB{66, 146, 138}, psRGB{246, 236, 218}, psRGB{118, 86, 62}, false)
	bridgeModel := buildBridgeModel()
	lampModel := buildLampModel()
	benchModel := buildBenchModel()
	noticeModel := buildNoticeboardModel()
	windsockModel := buildWindsockModel()
	sakuraBig := buildSakuraTreeModel(22, 1)
	sakuraMed := buildSakuraTreeModel(17, 2)
	pineTall := buildPineTreeModel(24, 1)
	pineMed := buildPineTreeModel(18, 2)

	addProp := func(p *psProp, solidRX, solidRY int) {
		e.props = append(e.props, p)
		if solidRX > 0 && solidRY > 0 {
			cx, cy := int(p.wx), int(p.wy)
			for yy := cy - solidRY; yy <= cy+solidRY; yy++ {
				if yy < 0 || yy >= psWorldH {
					continue
				}
				for xx := cx - solidRX; xx <= cx+solidRX; xx++ {
					if xx < 0 || xx >= psWorldW {
						continue
					}
					if e.mask[yy*psWorldW+xx] != psMaskWater {
						e.mask[yy*psWorldW+xx] = psMaskSolid
					}
				}
			}
		}
		if p.lightR > 0 && p.lightStr > 0 {
			e.lights = append(e.lights, psLightSource{
				wx: p.wx, wy: p.wy + 12, wz: p.lightZ, radius: p.lightR, strength: p.lightStr,
			})
		}
	}

	// Cozy village shops framed right along the strolling promenade
	addProp(&psProp{
		kind: "bakery", name: "麦香面包屋", wx: 256, wy: 204, model: bakeryModel,
		lightR: 68, lightStr: 1.35, lightZ: 12,
	}, 24, 15)
	addProp(&psProp{
		kind: "florist", name: "樱风花铺", wx: 578, wy: 194, model: floristModel,
		lightR: 58, lightStr: 1.15, lightZ: 12,
	}, 24, 15)
	addProp(&psProp{
		kind: "cafe", name: "溪畔咖啡馆", wx: 548, wy: 320, model: cafeModel,
		lightR: 72, lightStr: 1.45, lightZ: 12,
	}, 26, 16)

	// Arched wooden footbridge spanning the 5-layer stream
	bridgeX := streamCenterX(266)
	addProp(&psProp{
		kind: "bridge", name: "溪畔木桥", wx: bridgeX, wy: 266, model: bridgeModel,
	}, 0, 0)

	// Village square props: red-white windsock (reference video signature!), noticeboard, benches, warm streetlamps
	addProp(&psProp{
		kind: "windsock", name: "风向袋", wx: 374, wy: 230, model: windsockModel,
		swayAmp: 1.0, swayPhase: 0.2,
	}, 3, 3)
	addProp(&psProp{
		kind: "notice", name: "村口公告栏", wx: 326, wy: 234, model: noticeModel,
	}, 10, 5)
	addProp(&psProp{
		kind: "bench", name: "樱花长椅", wx: 322, wy: 314, model: benchModel,
	}, 12, 5)
	addProp(&psProp{
		kind: "bench", name: "溪边长椅", wx: 506, wy: 344, model: benchModel,
	}, 12, 5)

	// Warm streetlamps casting honey-gold V = m/(1+0.68m) light onto grass & cobbles
	for _, lp := range [][2]float32{
		{296, 242}, {354, 288}, {438, 244}, {516, 248}, {618, 286},
	} {
		addProp(&psProp{
			kind: "lamp", name: "路灯", wx: lp[0], wy: lp[1], model: lampModel,
			lightR: 52, lightStr: 1.4, lightZ: 20,
		}, 3, 3)
	}

	// Lush Volumetric Sakura Trees (pink blossom contrast + petal emitters!)
	sakuraSpots := []struct {
		x, y float32
		big  bool
	}{
		{154, 198, true}, {350, 152, true}, {426, 156, false}, {664, 168, true},
		{178, 332, true}, {268, 356, false}, {382, 376, true}, {642, 344, true},
		{692, 246, false}, {98, 250, false},
	}
	for i, sp := range sakuraSpots {
		m := sakuraMed
		if sp.big {
			m = sakuraBig
		}
		addProp(&psProp{
			kind: "sakura", name: "樱花树", wx: sp.x, wy: sp.y, model: m,
			swayAmp: 0.85, swayPhase: float32(i) * 1.13,
		}, 7, 5)
	}

	// Deep Pine / Cypress Trees (framing the village just like the reference video!)
	pineSpots := []struct {
		x, y float32
		tall bool
	}{
		{62, 134, true}, {144, 128, false}, {322, 130, true}, {366, 136, false},
		{462, 132, true}, {634, 134, true}, {724, 142, true},
		{58, 304, true}, {72, 386, true}, {188, 418, false}, {314, 424, true},
		{476, 412, true}, {624, 422, false}, {716, 392, true}, {728, 310, false},
	}
	for i, sp := range pineSpots {
		m := pineMed
		if sp.tall {
			m = pineTall
		}
		addProp(&psProp{
			kind: "pine", name: "青松", wx: sp.x, wy: sp.y, model: m,
			swayAmp: 0.45, swayPhase: float32(i) * 0.91,
		}, 6, 4)
	}

	// Landmarks for cozy HUD location readout & `walk_to` actions
	e.landmarks = []psLandmark{
		{id: "bakery", name: "麦香面包屋", wx: 256, wy: 242, radius: 58, hint: "刚出炉的黄油可颂飘着香气"},
		{id: "plaza", name: "村口小广场", wx: 324, wy: 278, radius: 62, hint: "微风吹得红白风向袋沙沙作响"},
		{id: "windsock", name: "风向袋草坡", wx: 374, wy: 248, radius: 44, hint: "看着风向袋就能感受到此刻的春风方向"},
		{id: "bridge", name: "溪畔木桥", wx: bridgeX, wy: 266, radius: 54, hint: "五层鹅卵石山溪在脚下潺潺流过，点水面可打水漂"},
		{id: "florist", name: "樱风花铺", wx: 578, wy: 234, radius: 56, hint: "门口摆满了刚剪下的风铃草与洋桔梗"},
		{id: "cafe", name: "溪畔咖啡馆", wx: 548, wy: 358, radius: 58, hint: "听着溪水声晒太阳，喝一杯冰拿铁再走吧"},
		{id: "sakura", name: "樱花草海", wx: 186, wy: 348, radius: 74, hint: "高草随风翻出金色波浪，花瓣穿过云影变色"},
	}
}

// populateGrass fills every grass-masked cell with fixed-root directional blades
// (~40,000 blades across the 768x512 world; strictly ZERO blades in water!).
func (e *psEngine) populateGrass() {
	for y := 6; y < psWorldH-6; y += 3 {
		band := y / 16
		for x := 6; x < psWorldW-6; x += 2 {
			// Deterministic sub-cell jitter for natural meadow density
			h := psHash2(x, y)
			jx := x + int(h%2)
			jy := y + int((h>>4)%3)
			if jx >= psWorldW-2 || jy >= psWorldH-2 {
				continue
			}
			// Strict water & path & solid exclusion ("零草入水")
			if e.mask[jy*psWorldW+jx] != psMaskGrass {
				continue
			}
			// Also keep 2px clean border from water so tilted blades never poke into water
			if e.mask[jy*psWorldW+max(0, jx-2)] == psMaskWater || e.mask[jy*psWorldW+min(psWorldW-1, jx+2)] == psMaskWater {
				continue
			}
			// 3-6px cluster brightness grouping (prevents flat green mud!)
			clumpH := psHash2(jx/5, jy/5)
			clumpShade := int8(int(clumpH%33) - 16)
			height := uint8(5 + (h>>8)%4) // 5..8 px blades
			var flower uint8
			if (h>>16)%100 < 3 {
				flower = uint8(1 + ((h >> 24) % 3))
			}
			e.grassBands[band] = append(e.grassBands[band], psGrassBlade{
				wx:         uint16(jx),
				wy:         uint16(jy),
				height:     height,
				clumpShade: clumpShade,
				phase:      uint8(h >> 12),
				flower:     flower,
			})
			e.totalGrass++
		}
	}
}

func (e *psEngine) populateNPCs() {
	e.npcs = []*psNPC{
		{
			id: "npc-baker", name: "阿麦", role: "baker",
			wx: 264, wy: 240, homeX: 264, homeY: 240, targetX: 264, targetY: 240,
			facing: math.Pi * 0.5, speed: 18, outfit: 2,
			greeting: "刚出炉的蜂蜜可颂，趁热香着呢！",
		},
		{
			id: "npc-barista", name: "小溪", role: "barista",
			wx: 518, wy: 320, homeX: 522, homeY: 320, targetX: 518, targetY: 320,
			facing: math.Pi, speed: 16, outfit: 1,
			greeting: "今天风好软，要不要坐溪边发会呆？",
		},
		{
			id: "npc-florist", name: "阿樱", role: "florist",
			wx: 566, wy: 238, homeX: 566, homeY: 238, targetX: 566, targetY: 238,
			facing: math.Pi * 0.5, speed: 17, outfit: 3,
			greeting: "云影飘过来的时候，樱花瓣会变成紫粉色哦。",
		},
		{
			id: "npc-cat", name: "橘团", role: "cat",
			wx: 342, wy: 294, homeX: 332, homeY: 292, targetX: 342, targetY: 294,
			facing: 0, speed: 24, outfit: 0,
			greeting: "喵～（蹭了蹭你的裤脚）",
		},
	}
}

func (e *psEngine) seedInitialPetals() {
	for i := 0; i < 42; i++ {
		e.particles = append(e.particles, psParticle{
			kind:   0,
			wx:     40 + e.randF()*float32(psWorldW-80),
			wy:     40 + e.randF()*float32(psWorldH-80),
			wz:     6 + e.randF()*34,
			vx:     10 + e.randF()*12,
			vy:     4 + e.randF()*6,
			vz:     -3.5 - e.randF()*2.5,
			age:    e.randF() * 6,
			maxAge: 7 + e.randF()*5,
			phase:  e.randF() * 6.28,
		})
	}
}

// ==================== VOXEL SPRITE-STACKING MODEL BUILDERS ====================

func finalizeModel(voxels []psVoxel) *psVoxelModel {
	m := &psVoxelModel{voxels: voxels, minZ: 127, maxZ: -128}
	for _, v := range voxels {
		if v.dz < m.minZ {
			m.minZ = v.dz
		}
		if v.dz > m.maxZ {
			m.maxZ = v.dz
		}
		if ax := int(math.Abs(float64(v.dx))); ax > m.radX {
			m.radX = ax
		}
		if ay := int(math.Abs(float64(v.dy))); ay > m.radY {
			m.radY = ay
		}
	}
	return m
}

func (e *psEngine) buildModels() {
	outfits := []struct {
		hat, hair, shirt, pants, scarf psRGB
	}{
		// 0: Stardew straw hat + meadow denim overalls
		{psRGB{232, 198, 118}, psRGB{92, 62, 42}, psRGB{96, 156, 212}, psRGB{64, 98, 148}, psRGB{226, 98, 72}},
		// 1: Sakura knit cardigan
		{psRGB{246, 216, 224}, psRGB{74, 52, 48}, psRGB{236, 142, 166}, psRGB{84, 78, 96}, psRGB{250, 236, 210}},
		// 2: Warm baker apron & beret
		{psRGB{218, 128, 74}, psRGB{82, 54, 36}, psRGB{246, 238, 222}, psRGB{118, 92, 72}, psRGB{196, 84, 62}},
		// 3: Forest sage cloak
		{psRGB{76, 134, 108}, psRGB{62, 48, 44}, psRGB{96, 162, 130}, psRGB{68, 76, 84}, psRGB{238, 196, 104}},
	}
	for i, o := range outfits {
		e.charModels[i] = buildCharacterModel(o.hat, o.hair, o.shirt, o.pants, o.scarf)
	}
	e.catModel = buildCatModel()
}

func buildCharacterModel(hat, hair, shirt, pants, scarf psRGB) *psVoxelModel {
	var vs []psVoxel
	skin := psRGB{248, 214, 186}
	boot := psRGB{78, 56, 44}
	// Boots & legs (z = 0..3)
	for z := int8(0); z <= 3; z++ {
		c := pants
		if z <= 1 {
			c = boot
		}
		vs = append(vs,
			psVoxel{-2, 0, z, c, 0}, psVoxel{-1, 0, z, c, 0},
			psVoxel{1, 0, z, c, 0}, psVoxel{2, 0, z, c, 0},
		)
	}
	// Torso + arms (z = 4..9)
	for z := int8(4); z <= 9; z++ {
		for y := int8(-1); y <= 1; y++ {
			for x := int8(-2); x <= 2; x++ {
				col := shirt
				if z == 9 {
					col = scarf
				}
				vs = append(vs, psVoxel{x, y, z, col, 0})
			}
		}
		if z >= 5 && z <= 8 {
			vs = append(vs, psVoxel{-3, 0, z, shirt, 0}, psVoxel{3, 0, z, shirt, 0})
		}
	}
	// Head & cute Stardew face (z = 10..13) with crisp dark eyes on south face
	eye := psRGB{36, 30, 32}
	cheek := psRGB{240, 166, 154}
	for z := int8(10); z <= 13; z++ {
		for y := int8(-2); y <= 2; y++ {
			for x := int8(-3); x <= 3; x++ {
				if (x == -3 || x == 3) && (y == -2 || y == 2) {
					continue
				}
				col := skin
				if y <= -1 || z == 13 || ((x == -3 || x == 3) && y <= 0) {
					col = hair
				} else if y == 2 && z == 11 && (x == -1 || x == 1) {
					col = eye
				} else if y == 2 && z == 10 && (x == -2 || x == 2) {
					col = cheek
				}
				vs = append(vs, psVoxel{x, y, z, col, 0})
			}
		}
	}
	// Cozy straw hat brim & crown (z = 14..16)
	for y := int8(-3); y <= 3; y++ {
		for x := int8(-3); x <= 3; x++ {
			if x*x+y*y <= 11 {
				vs = append(vs, psVoxel{x, y, 14, hat, 1})
			}
		}
	}
	for z := int8(15); z <= 16; z++ {
		for y := int8(-2); y <= 2; y++ {
			for x := int8(-2); x <= 2; x++ {
				if x*x+y*y <= 5 {
					c := hat
					if z == 15 && (x == -2 || x == 2 || y == 2) {
						c = scarf // hat ribbon
					}
					vs = append(vs, psVoxel{x, y, z, c, 1})
				}
			}
		}
	}
	return finalizeModel(vs)
}

func buildCatModel() *psVoxelModel {
	var vs []psVoxel
	fur := psRGB{240, 152, 68}
	cream := psRGB{252, 228, 192}
	stripe := psRGB{186, 94, 42}
	eye := psRGB{36, 30, 28}
	for z := int8(0); z <= 4; z++ {
		for y := int8(-2); y <= 2; y++ {
			for x := int8(-2); x <= 2; x++ {
				if (x == -2 || x == 2) && (y == -2 || y == 2) {
					continue
				}
				c := fur
				if z == 0 || (y == 2 && x >= -1 && x <= 1 && z <= 2) {
					c = cream
				} else if (y == 0 || y == -2) && z == 4 {
					c = stripe
				}
				vs = append(vs, psVoxel{x, y, z, c, 0})
			}
		}
	}
	// Plump tabby head + crisp dark eyes + pointy ears
	for z := int8(4); z <= 6; z++ {
		for y := int8(2); y <= 3; y++ {
			for x := int8(-2); x <= 2; x++ {
				c := fur
				if y == 3 && z == 5 && (x == -1 || x == 1) {
					c = eye
				} else if y == 3 && z == 4 && x == 0 {
					c = psRGB{238, 138, 134} // tiny pink nose
				}
				vs = append(vs, psVoxel{x, y, z, c, 0})
			}
		}
	}
	vs = append(vs, psVoxel{-2, 3, 7, stripe, 0}, psVoxel{2, 3, 7, stripe, 0})
	// Curled upright tail
	vs = append(vs, psVoxel{0, -3, 3, fur, 0}, psVoxel{0, -3, 4, fur, 0}, psVoxel{0, -3, 5, fur, 0}, psVoxel{0, -3, 6, cream, 0})
	return finalizeModel(vs)
}

func buildCottageModel(roofCol, wallCol, trimCol psRGB, withChimney bool) *psVoxelModel {
	var vs []psVoxel
	stoneBase := psRGB{142, 138, 128}
	windowGlow := psRGB{255, 224, 132}
	doorCol := psRGB{134, 84, 54}
	rx, ry := int8(22), int8(13)
	// Foundation + plaster walls (z = 0..17)
	for z := int8(0); z <= 17; z++ {
		for y := -ry; y <= ry; y++ {
			for x := -rx; x <= rx; x++ {
				isEdge := x == -rx || x == rx || y == -ry || y == ry
				if !isEdge {
					continue
				}
				col := wallCol
				mat := uint8(0)
				if z <= 2 {
					col = stoneBase
				} else if (x == -rx || x == rx) && (y == -ry || y == ry) {
					col = trimCol // corner timber beams
					mat = 4
				} else if y == ry {
					// Front facade: warm door + glowing shop display windows!
					if x >= -4 && x <= 4 && z >= 1 && z <= 11 {
						col = doorCol
						mat = 4
						if z >= 7 && z <= 9 && x >= -2 && x <= 2 {
							col = windowGlow
							mat = 2
						}
					} else if ((x >= -17 && x <= -9) || (x >= 9 && x <= 17)) && z >= 6 && z <= 13 {
						if x == -17 || x == -9 || x == 9 || x == 17 || z == 6 || z == 13 {
							col = trimCol
							mat = 4
						} else {
							col = windowGlow
							mat = 2
						}
					}
				}
				vs = append(vs, psVoxel{x, y, z, col, mat})
			}
		}
	}
	// Pitched terracotta/teal tiled gable roof (z = 17..30)
	for z := int8(17); z <= 30; z++ {
		step := z - 17
		curRY := ry + 2 - step
		if curRY < 0 {
			break
		}
		for y := -curRY; y <= curRY; y++ {
			for x := -(rx + 2); x <= rx+2; x++ {
				if y != -curRY && y != curRY && x != -(rx+2) && x != rx+2 && z != 30 {
					continue
				}
				c := roofCol
				if (int(x+y)+int(step))%4 == 0 {
					c = psMixRGB(roofCol, psRGB{46, 36, 40}, 0.22) // roof tile ridges
				}
				if step == 0 || curRY == 0 {
					c = psMixRGB(roofCol, psRGB{255, 240, 210}, 0.16)
				}
				vs = append(vs, psVoxel{x, y, z, c, 1})
			}
		}
	}
	// Brick chimney on bakery
	if withChimney {
		chim := psRGB{152, 86, 68}
		for z := int8(24); z <= 36; z++ {
			for y := int8(-5); y <= -1; y++ {
				for x := int8(10); x <= 14; x++ {
					if z == 36 || x == 10 || x == 14 || y == -5 || y == -1 {
						vs = append(vs, psVoxel{x, y, z, chim, 0})
					}
				}
			}
		}
	}
	// Cozy wooden flower boxes under the front display windows
	for _, bx := range []int8{-13, 13} {
		for x := bx - 4; x <= bx+4; x++ {
			vs = append(vs, psVoxel{x, ry + 1, 5, trimCol, 4}, psVoxel{x, ry + 2, 5, trimCol, 4})
			fc := psRGB{84, 152, 74}
			if (x-bx)%2 == 0 {
				fc = psRGB{246, 152, 174}
				if withChimney {
					fc = psRGB{248, 206, 94} // sunny marigolds on bakery!
				}
			}
			vs = append(vs, psVoxel{x, ry + 1, 6, fc, 3}, psVoxel{x, ry + 2, 6, fc, 3})
		}
	}
	return finalizeModel(vs)
}

func buildCafeModel() *psVoxelModel {
	m := buildCottageModel(psRGB{94, 132, 92}, psRGB{248, 238, 214}, psRGB{106, 78, 56}, false)
	// Striped cream-and-sage café awning projecting on the south facade
	for z := int8(12); z <= 15; z++ {
		dy := int8(14 + (15 - z)*2)
		for x := int8(-19); x <= 19; x++ {
			c := psRGB{248, 242, 224}
			if ((int(x) + 40) / 4 % 2) == 0 {
				c = psRGB{84, 148, 118}
			}
			m.voxels = append(m.voxels, psVoxel{x, dy, z, c, 1}, psVoxel{x, dy + 1, z, c, 1})
		}
	}
	// Two tiny outdoor bistro tables with coffee cups in front of the café!
	wood := psRGB{156, 108, 68}
	cup := psRGB{250, 246, 236}
	for _, tx := range []int8{-14, 14} {
		for z := int8(0); z <= 4; z++ {
			m.voxels = append(m.voxels, psVoxel{tx, 20, z, wood, 4})
		}
		for dy := int8(-2); dy <= 2; dy++ {
			for dx := int8(-2); dx <= 2; dx++ {
				if dx*dx+dy*dy <= 5 {
					m.voxels = append(m.voxels, psVoxel{tx + dx, 20 + dy, 5, wood, 4})
				}
			}
		}
		m.voxels = append(m.voxels, psVoxel{tx - 1, 20, 6, cup, 1}, psVoxel{tx + 1, 19, 6, cup, 1})
	}
	return finalizeModel(m.voxels)
}

func buildBridgeModel() *psVoxelModel {
	var vs []psVoxel
	plankA := psRGB{178, 128, 78}
	plankB := psRGB{154, 108, 66}
	post := psRGB{118, 78, 46}
	for x := int8(-32); x <= 32; x++ {
		// Gentle arch height 0..4
		arch := int8(4.0 * (1.0 - (float64(x)*float64(x))/(33.0*33.0)))
		if arch < 0 {
			arch = 0
		}
		for y := int8(-14); y <= 14; y++ {
			c := plankA
			if (int(x+40)/3)%2 == 0 {
				c = plankB
			}
			vs = append(vs, psVoxel{x, y, arch, c, 4})
		}
		// Side handrails & posts
		if x%10 == 0 || x == -32 || x == 32 {
			for z := arch + 1; z <= arch+9; z++ {
				vs = append(vs,
					psVoxel{x, -14, z, post, 4},
					psVoxel{x, 14, z, post, 4},
				)
			}
		}
		vs = append(vs,
			psVoxel{x, -14, arch + 7, plankA, 4},
			psVoxel{x, 14, arch + 7, plankA, 4},
		)
	}
	return finalizeModel(vs)
}

func buildLampModel() *psVoxelModel {
	var vs []psVoxel
	iron := psRGB{56, 64, 72}
	glow := psRGB{255, 232, 152}
	for z := int8(0); z <= 19; z++ {
		vs = append(vs, psVoxel{0, 0, z, iron, 1})
		if z <= 2 {
			vs = append(vs, psVoxel{-1, 0, z, iron, 1}, psVoxel{1, 0, z, iron, 1}, psVoxel{0, -1, z, iron, 1}, psVoxel{0, 1, z, iron, 1})
		}
	}
	// Warm glowing lantern housing (z = 20..24)
	for z := int8(20); z <= 23; z++ {
		for y := int8(-1); y <= 1; y++ {
			for x := int8(-1); x <= 1; x++ {
				vs = append(vs, psVoxel{x, y, z, glow, 2})
			}
		}
	}
	for y := int8(-2); y <= 2; y++ {
		for x := int8(-2); x <= 2; x++ {
			if x*x+y*y <= 4 {
				vs = append(vs, psVoxel{x, y, 24, iron, 1})
			}
		}
	}
	return finalizeModel(vs)
}

func buildBenchModel() *psVoxelModel {
	var vs []psVoxel
	wood := psRGB{168, 118, 72}
	leg := psRGB{74, 68, 66}
	for x := int8(-10); x <= 10; x++ {
		if x == -8 || x == 8 {
			for z := int8(0); z <= 4; z++ {
				vs = append(vs, psVoxel{x, -2, z, leg, 1}, psVoxel{x, 2, z, leg, 1})
			}
		}
		for y := int8(-2); y <= 2; y++ {
			vs = append(vs, psVoxel{x, y, 4, wood, 4})
		}
		for z := int8(5); z <= 9; z++ {
			vs = append(vs, psVoxel{x, -2, z, wood, 4})
		}
	}
	return finalizeModel(vs)
}

func buildNoticeboardModel() *psVoxelModel {
	var vs []psVoxel
	wood := psRGB{142, 96, 58}
	paper := psRGB{246, 238, 214}
	pin := psRGB{218, 86, 64}
	for z := int8(0); z <= 14; z++ {
		vs = append(vs, psVoxel{-7, 0, z, wood, 4}, psVoxel{7, 0, z, wood, 4})
	}
	for z := int8(7); z <= 15; z++ {
		for x := int8(-6); x <= 6; x++ {
			c := wood
			if z >= 8 && z <= 13 && x >= -5 && x <= 5 {
				c = paper
				if (x == -2 || x == 3) && z == 12 {
					c = pin
				}
			}
			vs = append(vs, psVoxel{x, 0, z, c, 0})
		}
	}
	for x := int8(-8); x <= 8; x++ {
		vs = append(vs, psVoxel{x, -1, 16, wood, 4}, psVoxel{x, 0, 16, wood, 4}, psVoxel{x, 1, 16, wood, 4})
	}
	return finalizeModel(vs)
}

func buildWindsockModel() *psVoxelModel {
	var vs []psVoxel
	pole := psRGB{222, 226, 232}
	for z := int8(0); z <= 26; z++ {
		vs = append(vs, psVoxel{0, 0, z, pole, 1})
	}
	// Red-and-white striped windsock streaming +X along default wind direction
	for x := int8(1); x <= 14; x++ {
		rad := int8(2)
		if x > 9 {
			rad = 1
		}
		c := psRGB{232, 74, 58}
		if ((x - 1) / 3 % 2) == 1 {
			c = psRGB{250, 246, 240}
		}
		for dz := -rad; dz <= rad; dz++ {
			for dy := -rad; dy <= rad; dy++ {
				if dy*dy+dz*dz <= rad*rad {
					vs = append(vs, psVoxel{x, dy, 24 + dz, c, 1})
				}
			}
		}
	}
	return finalizeModel(vs)
}

func buildSakuraTreeModel(radius int, variant int) *psVoxelModel {
	var vs []psVoxel
	bark := psRGB{92, 64, 52}
	barkDark := psRGB{66, 46, 38}
	barkHi := psRGB{122, 90, 72}
	// Sturdy visible gnarled trunk (z = 0..17) + mossy flare roots & forked boughs
	for z := int8(0); z <= 16; z++ {
		r := int8(2)
		if z <= 3 {
			r = 3
		}
		offX := int8(0)
		if z >= 10 {
			offX = int8((z - 9) / 3)
			if variant == 2 {
				offX = -offX
			}
		}
		for y := -r; y <= r; y++ {
			for x := -r; x <= r; x++ {
				if x*x+y*y <= r*r+1 {
					c := bark
					if x < 0 && y <= 0 {
						c = barkHi
					} else if x > 0 && y > 0 {
						c = barkDark
					}
					vs = append(vs, psVoxel{x + offX, y, z, c, 4})
				}
			}
		}
	}
	// Broad, billowing Ghibli/Stardew cherry-blossom cloud canopy (dense 1px shell, trunk visible below!)
	lobes := [][5]int{
		// cx, cy, cz, rx, rz (wider horizontally than tall!)
		{0, -2, 25, radius, radius * 2 / 3},
		{-radius * 3 / 5, -1, 21, radius * 7 / 10, radius / 2},
		{radius * 3 / 5, 0, 22, radius * 7 / 10, radius / 2},
		{-radius / 4, 2, 20, radius * 3 / 5, radius / 2},
		{radius / 3, -4, 27, radius * 3 / 5, radius / 2},
		{-radius / 5, -3, 29, radius / 2, radius * 2 / 5},
	}
	if variant == 2 {
		lobes[1][0] = -radius / 2
		lobes[2][0] = radius * 2 / 3
		lobes[4][0] = -radius / 3
	}
	seen := map[[3]int8]bool{}
	for _, lb := range lobes {
		cx, cy, cz, rx, rz := lb[0], lb[1], lb[2], lb[3], lb[4]
		ry := rx * 3 / 4
		for dz := -rz; dz <= rz; dz++ {
			fz := float32(dz) / float32(rz+1)
			for dy := -ry; dy <= ry; dy++ {
				fy := float32(dy) / float32(ry+1)
				for dx := -rx; dx <= rx; dx++ {
					fx := float32(dx) / float32(rx+1)
					d2 := fx*fx + fy*fy + fz*fz
					// Keep dense 1-voxel outer cloud shell so zero holes appear while staying super fast!
					if d2 > 1.0 || d2 < 0.62 {
						continue
					}
					vx, vy, vz := int8(cx+dx), int8(cy+dy), int8(cz+dz)
					if vz < 13 {
						continue
					}
					// Slightly organic scalloped blossom clusters
					clump := psHash2F(int(vx)/2+variant*13, int(vy)/2+int(vz)*3)
					if d2 > 0.88 && clump < 0.22 {
						continue
					}
					k := [3]int8{vx, vy, vz}
					if seen[k] {
						continue
					}
					seen[k] = true
					// Directional top-left sunlight + soft cluster modulation (rich sakura pink with pearl crests)
					lit := (fz+1.0)*0.36 + (-fx-fy+1.4)*0.18 + clump*0.18
					var col psRGB
					switch {
					case lit > 0.88:
						col = psRGB{255, 234, 242} // pearl-cream blossom crest
					case lit > 0.68:
						col = psRGB{250, 188, 210} // luminous sakura pink
					case lit > 0.48:
						col = psRGB{226, 138, 174} // rich rose petal mid-tone
					default:
						col = psRGB{164, 92, 134} // cool shaded plum-rose underside
					}
					vs = append(vs, psVoxel{vx, vy, vz, col, 3})
				}
			}
		}
	}
	return finalizeModel(vs)
}

func buildPineTreeModel(height int, variant int) *psVoxelModel {
	var vs []psVoxel
	bark := psRGB{76, 54, 44}
	for z := int8(0); z <= 7; z++ {
		for y := int8(-1); y <= 1; y++ {
			for x := int8(-1); x <= 1; x++ {
				vs = append(vs, psVoxel{x, y, z, bark, 4})
			}
		}
	}
	// Layered dense conical evergreen tiers matching the reference video's dark cypresses
	for z := 6; z <= height+12; z++ {
		t := float32(z-6) / float32(height+6)
		tier := float32((z-6)%5) / 5.0
		rad := int((1.0 - t*0.86) * float32(height/2+2) * (1.0 - tier*0.24))
		if rad < 1 {
			rad = 1
		}
		for dy := -rad; dy <= rad; dy++ {
			for dx := -rad; dx <= rad; dx++ {
				d2 := dx*dx + dy*dy
				if d2 > rad*rad+1 {
					continue
				}
				if d2 < (rad-2)*(rad-2) && z < height+9 {
					continue
				}
				h := psHash2F(dx/2+variant*11, dy/2+z*3)
				lit := t*0.42 + float32(-dx-dy+rad)/float32(2*rad+1)*0.40 + h*0.18
				var col psRGB
				switch {
				case lit > 0.72:
					col = psRGB{76, 144, 110} // sunlit pine needle tip
				case lit > 0.45:
					col = psRGB{42, 102, 86} // deep emerald-teal
				default:
					col = psRGB{22, 62, 64} // cool cypress shadow
				}
				vs = append(vs, psVoxel{int8(dx), int8(dy), int8(z), col, 3})
			}
		}
	}
	return finalizeModel(vs)
}

// ==================== UNIFIED WIND, CLOUD SHADOW & SIMULATION ====================

func (e *psEngine) windStrength() float32 {
	switch e.windMode {
	case "gentle":
		return 0.55
	case "gust":
		return 1.65
	default:
		return 1.0
	}
}

// windAt evaluates the unified vector wind field (spring traveling wave + gust +
// local footstep parting push around the strolling player).
func (e *psEngine) windAt(wx, wy float32) (vx, vy, crest float32) {
	str := e.windStrength()
	t := e.simTime
	// Diagonal spring wind traveling wave
	waveA := float32(math.Sin(float64(wx)*0.028 + float64(wy)*0.017 - float64(t)*2.6))
	waveB := float32(math.Sin(float64(wx)*0.052 - float64(wy)*0.031 - float64(t)*4.1))
	gust := 0.55 + 0.45*waveA + 0.20*waveB
	vx = (1.8 + 2.4*gust) * str
	vy = (0.5 + 0.7*gust) * str
	crest = max(0, waveA*0.72+waveB*0.28) * str

	// Local player footstep parting field: walking pushes tall grass radially aside!
	dx := wx - e.playerX
	dy := wy - e.playerY
	d2 := dx*dx + dy*dy
	if d2 < 24*24 && d2 > 0.5 {
		d := float32(math.Sqrt(float64(d2)))
		push := (1.0 - d/24.0)
		push *= push * 4.2
		vx += (dx / d) * push
		vy += (dy / d) * push
		if d > 8 && d < 20 {
			crest += 0.45 * (1.0 - float32(math.Abs(float64(d-13)))/8.0)
		}
	}
	return vx, vy, crest
}

// cloudShadow returns 0.0 (bright sun) .. 1.0 (cool stepped cloud shadow).
func (e *psEngine) cloudShadow(wx, wy float32) float32 {
	sx := wx - e.simTime*11.5
	sy := wy - e.simTime*4.2
	v := 0.5 + 0.34*float32(math.Sin(float64(sx)*0.011+float64(sy)*0.008)) +
		0.22*float32(math.Cos(float64(sx)*0.006-float64(sy)*0.014+1.3))
	if v < 0.62 {
		return 0
	}
	if v > 0.84 {
		return 1
	}
	return (v - 0.62) / 0.22
}

// step advances physics, player walking, NPCs, wind springs, petals, smoke & ripples.
func (e *psEngine) step(dt float32, keyX, keyY float32) {
	if dt <= 0 {
		return
	}
	if dt > 0.05 {
		dt = 0.05
	}
	e.simTime += dt

	// Smoothly interpolate vertical slice-explosion factor (1.0 <-> 2.15)
	e.sliceScale += (e.sliceTarget - e.sliceScale) * min(1, dt*7.5)

	// 1. Player movement (keyboard overrides click-to-walk target)
	const walkSpeed float32 = 62.0
	var moveX, moveY float32
	if keyX != 0 || keyY != 0 {
		e.hasTarget = false
		mag := float32(math.Hypot(float64(keyX), float64(keyY)))
		if mag > 0 {
			moveX = (keyX / mag) * walkSpeed
			moveY = (keyY / mag) * walkSpeed
		}
	} else if e.hasTarget {
		dx := e.targetX - e.playerX
		dy := e.targetY - e.playerY
		dist := float32(math.Hypot(float64(dx), float64(dy)))
		if dist < 3.0 {
			e.hasTarget = false
		} else {
			spd := walkSpeed
			if dist < 14 {
				spd = walkSpeed * (0.4 + 0.6*(dist/14))
			}
			moveX = (dx / dist) * spd
			moveY = (dy / dist) * spd
		}
	}
	if e.targetRingAge > 0 {
		e.targetRingAge -= dt
		if e.targetRingAge < 0 {
			e.targetRingAge = 0
		}
	}

	// Smooth velocity & collision against water/solid buildings
	e.playerVX += (moveX - e.playerVX) * min(1, dt*14)
	e.playerVY += (moveY - e.playerVY) * min(1, dt*14)
	spd := float32(math.Hypot(float64(e.playerVX), float64(e.playerVY)))
	if spd > 1.5 {
		nx := e.playerX + e.playerVX*dt
		ny := e.playerY + e.playerVY*dt
		if e.canWalk(nx, e.playerY) {
			e.playerX = nx
		} else {
			e.playerVX = 0
		}
		if e.canWalk(e.playerX, ny) {
			e.playerY = ny
		} else {
			e.playerVY = 0
		}
		e.playerFacing = float32(math.Atan2(float64(e.playerVY), float64(e.playerVX)))
		e.playerBob += dt * 11.5
		e.stepAccum += spd * dt
		if e.stepAccum >= 14 {
			e.stepAccum -= 14
			e.totalSteps++
			// Emit tiny depth-sorted footstep speck (strictly zero depth bias!)
			ix, iy := int(e.playerX), int(e.playerY)
			if ix >= 0 && ix < psWorldW && iy >= 0 && iy < psWorldH {
				col := psRGB{218, 202, 168}
				if e.mask[iy*psWorldW+ix] == psMaskGrass {
					col = psRGB{152, 206, 84}
				}
				e.particles = append(e.particles, psParticle{
					kind:   1,
					wx:     e.playerX + (e.randF()-0.5)*4,
					wy:     e.playerY + 1,
					wz:     1.0,
					vx:     -e.playerVX*0.18 + (e.randF()-0.5)*8,
					vy:     -e.playerVY*0.18 + (e.randF()-0.5)*5,
					vz:     9 + e.randF()*6,
					maxAge: 0.42 + e.randF()*0.25,
					col:    col,
				})
			}
		}
	} else {
		e.playerBob = 0
	}

	if e.playerBubTTL > 0 {
		e.playerBubTTL -= dt
		if e.playerBubTTL <= 0 {
			e.playerBubble = ""
		}
	}

	// 2. Smooth spring camera following player
	wantCamX := e.playerX - float32(psViewW)/2
	wantCamY := e.playerY - float32(psViewH)/2
	e.camX += (wantCamX - e.camX) * min(1, dt*6.5)
	e.camY += (wantCamY - e.camY) * min(1, dt*6.5)
	e.clampCamera()
	e.updateNearbyLandmark()

	// 3. Secondary-spring sway for sakura trees, pines & windsock + chimney smoke + sakura petals
	for _, p := range e.props {
		if p.swayAmp > 0 {
			wvx, wvy, _ := e.windAt(p.wx, p.wy)
			tx := wvx * 0.72 * p.swayAmp
			ty := wvy * 0.35 * p.swayAmp
			ax := (tx-p.swayX)*26.0 - p.swayVX*4.8
			ay := (ty-p.swayY)*26.0 - p.swayVY*4.8
			p.swayVX += ax * dt
			p.swayVY += ay * dt
			p.swayX += p.swayVX * dt
			p.swayY += p.swayVY * dt
		}
		if p.kind == "bakery" && e.randF() < dt*4.5 {
			e.particles = append(e.particles, psParticle{
				kind:   2,
				wx:     p.wx + 12 + (e.randF()-0.5)*2,
				wy:     p.wy - 3,
				wz:     37,
				vx:     6*e.windStrength() + (e.randF()-0.5)*3,
				vy:     (e.randF() - 0.5) * 2,
				vz:     11 + e.randF()*4,
				maxAge: 2.2 + e.randF()*1.0,
				col:    psRGB{238, 234, 228},
			})
		}
		if p.kind == "sakura" && e.randF() < dt*1.35*e.windStrength() && len(e.particles) < 110 {
			e.particles = append(e.particles, psParticle{
				kind:   0,
				wx:     p.wx + (e.randF()-0.5)*26,
				wy:     p.wy + (e.randF()-0.5)*16,
				wz:     18 + e.randF()*14,
				vx:     11*e.windStrength() + e.randF()*8,
				vy:     3 + e.randF()*5,
				vz:     -3.8 - e.randF()*2.2,
				maxAge: 5.5 + e.randF()*3.5,
				phase:  e.randF() * 6.28,
			})
		}
	}

	// 4. Periodic wind-driven ripples strictly inside the 5-layer stream
	if e.randF() < dt*3.2*e.windStrength() && len(e.ripples) < 18 {
		ry := 30 + e.randF()*float32(psWorldH-60)
		rx := streamCenterX(ry) + (e.randF()-0.5)*streamHalfWidth(ry)*1.1
		if !isBridgeFootprint(rx, ry) {
			e.ripples = append(e.ripples, psWaterRipple{
				wx: rx, wy: ry, maxAge: 1.6 + e.randF()*0.9, maxR: 8 + e.randF()*7,
			})
		}
	}

	// 5. Update NPCs strolling peacefully & greeting when player walks near
	for _, n := range e.npcs {
		if n.bubbleTTL > 0 {
			n.bubbleTTL -= dt
			if n.bubbleTTL <= 0 {
				n.bubble = ""
			}
		}
		pd := float32(math.Hypot(float64(e.playerX-n.wx), float64(e.playerY-n.wy)))
		if pd < 34 && n.bubble == "" {
			n.bubble = n.greeting
			n.bubbleTTL = 4.5
		}
		if n.pauseTimer > 0 {
			n.pauseTimer -= dt
			continue
		}
		dx := n.targetX - n.wx
		dy := n.targetY - n.wy
		d := float32(math.Hypot(float64(dx), float64(dy)))
		if d < 3 {
			n.pauseTimer = 2.0 + e.randF()*3.5
			for tries := 0; tries < 8; tries++ {
				tx := n.homeX + (e.randF()-0.5)*72
				ty := n.homeY + (e.randF()-0.5)*56
				if e.canWalk(tx, ty) {
					n.targetX, n.targetY = tx, ty
					break
				}
			}
		} else {
			nx := n.wx + (dx/d)*n.speed*dt
			ny := n.wy + (dy/d)*n.speed*dt
			if e.canWalk(nx, ny) {
				n.wx, n.wy = nx, ny
				n.facing = float32(math.Atan2(float64(dy), float64(dx)))
				n.walkPhase += dt * 7.5
			} else {
				n.pauseTimer = 1.0
				n.targetX, n.targetY = n.homeX, n.homeY
			}
		}
	}

	// 6. Update particles (petals, footstep specks, chimney smoke)
	keptP := e.particles[:0]
	for _, pt := range e.particles {
		pt.age += dt
		if pt.age >= pt.maxAge {
			continue
		}
		switch pt.kind {
		case 0: // sakura petal fluttering on wind
			wvx, wvy, _ := e.windAt(pt.wx, pt.wy)
			pt.wx += (wvx*4.2 + float32(math.Sin(float64(e.simTime*3.2+pt.phase)))*6.0) * dt
			pt.wy += (wvy*2.6 + pt.vy) * dt
			pt.wz += pt.vz * dt
			if pt.wz < 0 {
				pt.wz = 0
				pt.vz = 0
				pt.vx *= 0.8
				pt.vy *= 0.8
			}
		case 1: // footstep dust/grass speck
			pt.wx += pt.vx * dt
			pt.wy += pt.vy * dt
			pt.wz += pt.vz * dt
			pt.vz -= 28 * dt
			if pt.wz < 0 {
				pt.wz = 0
				pt.vz = 0
			}
		case 2: // bakery chimney smoke
			pt.wx += pt.vx * dt
			pt.wy += pt.vy * dt
			pt.wz += pt.vz * dt
		}
		if pt.wx >= 4 && pt.wx < psWorldW-4 && pt.wy >= 4 && pt.wy < psWorldH-4 {
			keptP = append(keptP, pt)
		}
	}
	e.particles = keptP

	// 7. Update water ripples
	keptR := e.ripples[:0]
	for _, rp := range e.ripples {
		rp.age += dt
		if rp.age < rp.maxAge {
			keptR = append(keptR, rp)
		}
	}
	e.ripples = keptR
}

func (e *psEngine) canWalk(wx, wy float32) bool {
	if wx < 22 || wx >= psWorldW-22 || wy < 36 || wy >= psWorldH-20 {
		return false
	}
	ix, iy := int(wx), int(wy)
	m := e.mask[iy*psWorldW+ix]
	return m == psMaskGrass || m == psMaskPath
}

func (e *psEngine) clampCamera() {
	if e.camX < 0 {
		e.camX = 0
	}
	if e.camY < 0 {
		e.camY = 0
	}
	if maxX := float32(psWorldW - psViewW); e.camX > maxX {
		e.camX = maxX
	}
	if maxY := float32(psWorldH - psViewH); e.camY > maxY {
		e.camY = maxY
	}
}

func (e *psEngine) updateNearbyLandmark() {
	bestDist := float32(1e9)
	bestName := "微风草坡"
	bestHint := "按 WASD / 方向键，或直接点击草地与石板路漫步"
	for _, lm := range e.landmarks {
		d := float32(math.Hypot(float64(e.playerX-lm.wx), float64(e.playerY-lm.wy)))
		if d <= lm.radius && d < bestDist {
			bestDist = d
			bestName = lm.name
			bestHint = lm.hint
		}
	}
	e.nearLandmark = bestName
	e.nearHint = bestHint
}

// clickWorld handles a user click at logical pixel (sx, sy) on the 384x216 view.
// Clicking the stream skips a pebble (concentric water ripples); clicking land walks there!
func (e *psEngine) clickWorld(sx, sy float32) {
	wx := e.camX + sx
	wy := e.camY + sy
	if wx < 12 || wx >= psWorldW-12 || wy < 12 || wy >= psWorldH-12 {
		return
	}
	ix, iy := int(wx), int(wy)
	if e.mask[iy*psWorldW+ix] == psMaskWater && !isBridgeFootprint(wx, wy) {
		// Toss a pebble into the 5-layer mountain stream!
		e.ripples = append(e.ripples, psWaterRipple{wx: wx, wy: wy, maxAge: 1.9, maxR: 18})
		e.ripples = append(e.ripples, psWaterRipple{wx: wx + 3, wy: wy - 2, age: -0.22, maxAge: 1.7, maxR: 13})
		e.playerBubble = "噗通～水波好清澈！"
		e.playerBubTTL = 3.2
		return
	}
	e.targetX = wx
	e.targetY = wy
	e.hasTarget = true
	e.targetRingAge = 0.85
}

// triggerWave emits celebratory cherry-blossom petals around the player (Space / E).
func (e *psEngine) triggerWave() {
	e.playerBubble = "今天的微风真舒服～"
	e.playerBubTTL = 3.2
	for i := 0; i < 10; i++ {
		ang := e.randF() * 6.28
		e.particles = append(e.particles, psParticle{
			kind:   0,
			wx:     e.playerX + float32(math.Cos(float64(ang)))*6,
			wy:     e.playerY + float32(math.Sin(float64(ang)))*4,
			wz:     12 + e.randF()*8,
			vx:     float32(math.Cos(float64(ang)))*14 + 8*e.windStrength(),
			vy:     float32(math.Sin(float64(ang))) * 8,
			vz:     -2.8 - e.randF()*2,
			maxAge: 3.8 + e.randF()*2,
			phase:  e.randF() * 6.28,
		})
	}
	// If near the stream, also skip a pebble!
	scx := streamCenterX(e.playerY)
	if math.Abs(float64(e.playerX-scx)) < 54 {
		e.ripples = append(e.ripples, psWaterRipple{wx: scx, wy: e.playerY, maxAge: 1.8, maxR: 16})
	}
}

func (e *psEngine) walkToLandmark(place string) (string, bool) {
	q := strings.ToLower(strings.TrimSpace(place))
	for _, lm := range e.landmarks {
		if q == lm.id || strings.Contains(strings.ToLower(lm.name), q) {
			e.targetX = lm.wx
			e.targetY = lm.wy
			e.hasTarget = true
			e.targetRingAge = 1.0
			return lm.name, true
		}
	}
	return "", false
}

// ==================== PURE-GO 384x216 PIXEL RENDERER ====================

// render draws a full 384x216 frame into e.fb using the shared depth buffer.
func (e *psEngine) render() {
	camX := int(e.camX + 0.5)
	camY := int(e.camY + 0.5)
	pix := e.fb.Pix
	depth := e.depth

	// Atmosphere tint factors (Morning / Noon / Golden Sunset)
	var tintR, tintG, tintB float32 = 1.0, 1.0, 1.0
	var lampBoost float32 = 0.70
	switch e.timeMode {
	case "morning":
		tintR, tintG, tintB = 0.96, 1.02, 1.06
		lampBoost = 0.55
	case "sunset":
		tintR, tintG, tintB = 1.12, 0.92, 0.80
		lampBoost = 1.55
	}

	// 1. Blit prebaked terrain + animated 5-layer stream flow + stepped cloud shadows + warm lights
	for sy := 0; sy < psViewH; sy++ {
		wy := camY + sy
		rowBase := sy * psViewW
		wRowBase := wy * psWorldW
		for sx := 0; sx < psViewW; sx++ {
			wx := camX + sx
			pIdx := rowBase + sx
			wIdx := wRowBase + wx
			depth[pIdx] = float32(wy) * psCosE // ground plane depth z=0

			tOff := wIdx * 4
			r := float32(e.terrain[tOff+0])
			g := float32(e.terrain[tOff+1])
			b := float32(e.terrain[tOff+2])

			// Animated 5-layer mountain stream flow: delicate 1px horizontal wavelets & lacy shore foam (strict water mask!)
			if wd := e.waterD[wIdx]; wd > 0 && !isBridgeFootprint(float32(wx), float32(wy)) {
				flowY := wy - int(e.simTime*12.0)
				if wd >= 2 && (flowY%7 == 0) {
					seg := (wx + (flowY/7)*11) / 5
					if psHash2(seg, flowY/7)%100 < 24 {
						// Crisp delicate white-cyan 1px river glint
						r += 86
						g += 108
						b += 104
					}
				} else if wd == 1 {
					foam := float32(math.Sin(float64(wy)*0.42 - float64(e.simTime)*4.4 + float64(wx)*0.18))
					if foam > 0.62 {
						r += 62
						g += 74
						b += 72
					}
				}
			}

			// Stepped cloud shadow with world-locked 4x4 Bayer dithering
			sh := e.cloudShadow(float32(wx), float32(wy))
			if sh > 0 {
				bayer := float32(psBayer4x4[wy&3][wx&3]) / 16.0
				if sh > bayer {
					r *= 0.72
					g *= 0.78
					b *= 0.88 // cool shadow shift
				}
			}

			// Warm streetlamp / shop window glow using V = m / (1 + 0.68m) soft tone curve!
			if m := e.warmLightAt(float32(wx), float32(wy)) * lampBoost; m > 0.04 {
				v := m / (1.0 + 0.68*m)
				bayer := float32(psBayer4x4[wy&3][wx&3]) / 16.0
				if v*1.15 > bayer*0.45 {
					r += v * 112
					g += v * 78
					b += v * 22
				}
			}

			r *= tintR
			g *= tintG
			b *= tintB

			o := pIdx * 4
			pix[o+0] = psClampU8(r)
			pix[o+1] = psClampU8(g)
			pix[o+2] = psClampU8(b)
			pix[o+3] = 255
		}
	}

	// 2. Render concentric white-cyan water ripples STRICTLY inside water mask ("零水上岸")!
	for _, rp := range e.ripples {
		if rp.age < 0 {
			continue
		}
		p := rp.age / rp.maxAge
		rad := 2.0 + rp.maxR*p
		fade := 1.0 - p
		for a := 0; a < 28; a++ {
			ang := float64(a) * (2 * math.Pi / 28.0)
			wx := int(rp.wx + float32(math.Cos(ang))*rad)
			wy := int(rp.wy + float32(math.Sin(ang))*rad*0.72)
			if wx < camX || wx >= camX+psViewW || wy < camY || wy >= camY+psViewH {
				continue
			}
			if e.mask[wy*psWorldW+wx] != psMaskWater || isBridgeFootprint(float32(wx), float32(wy)) {
				continue // strict zero-bleed onto land!
			}
			sx, sy := wx-camX, wy-camY
			o := (sy*psViewW + sx) * 4
			mix := fade * 0.85
			pix[o+0] = psClampU8(float32(pix[o+0])*(1-mix) + 236*mix)
			pix[o+1] = psClampU8(float32(pix[o+1])*(1-mix) + 252*mix)
			pix[o+2] = psClampU8(float32(pix[o+2])*(1-mix) + 255*mix)
		}
	}

	// 3. Soft Bayer-dithered ground shadows beneath buildings, trees & characters
	for _, pr := range e.props {
		if pr.kind == "bridge" || pr.model == nil {
			continue
		}
		e.drawGroundShadow(camX, camY, pr.wx+3, pr.wy+2, float32(pr.model.radX)*0.85, float32(pr.model.radY)*0.75)
	}
	e.drawGroundShadow(camX, camY, e.playerX+1, e.playerY+1, 5.5, 3.5)
	for _, n := range e.npcs {
		e.drawGroundShadow(camX, camY, n.wx+1, n.wy+1, 4.5, 3.0)
	}

	// 4. Destination click-to-walk subtle golden pixel ring on ground
	if e.hasTarget || e.targetRingAge > 0 {
		rad := 4.0 + (1.0-min(1, e.targetRingAge))*3.0
		for a := 0; a < 16; a++ {
			ang := float64(a) * (2 * math.Pi / 16.0)
			sx := int(e.targetX+float32(math.Cos(ang))*rad) - camX
			sy := int(e.targetY+float32(math.Sin(ang))*rad*0.7) - camY
			if sx >= 0 && sx < psViewW && sy >= 0 && sy < psViewH {
				o := (sy*psViewW + sx) * 4
				pix[o+0], pix[o+1], pix[o+2] = 250, 224, 118
			}
		}
	}

	// 5. Render ~12,000 visible fixed-root directional grass blades into shared depth buffer!
	minBand := max(0, (camY-12)/16)
	maxBand := min(len(e.grassBands)-1, (camY+psViewH+12)/16)
	for b := minBand; b <= maxBand; b++ {
		for _, g := range e.grassBands[b] {
			wx := int(g.wx)
			wy := int(g.wy)
			if wx < camX-8 || wx >= camX+psViewW+8 || wy < camY-6 || wy >= camY+psViewH+12 {
				continue
			}
			fwx, fwy := float32(wx), float32(wy)
			wvx, wvy, crest := e.windAt(fwx, fwy)
			// Per-blade flutter
			fl := float32(math.Sin(float64(e.simTime)*4.6 + float64(g.phase)*0.12))
			bendX := wvx*0.85 + fl*0.65
			bendY := wvy * 0.45

			sh := e.cloudShadow(fwx, fwy)
			inShadow := sh > float32(psBayer4x4[wy&3][wx&3])/16.0
			warmM := e.warmLightAt(fwx, fwy) * lampBoost
			// Author's exact soft tone-compression V = m / (1 + 0.68m) for warm honey-gold tips!
			warmV := float32(0)
			if warmM > 0.03 {
				warmV = warmM / (1.0 + 0.68*warmM)
			}

			h := int(g.height)
			clump := float32(g.clumpShade)
			for step := 1; step <= h; step++ {
				frac := float32(step) / float32(h)
				frac2 := frac * frac
				px := wx + int(bendX*frac2+0.5)
				py := wy - step + int(bendY*frac2+0.5)
				sx := px - camX
				sy := py - camY
				if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
					continue
				}
				// Shared physical depth: y*cosE + z*sinE
				d := fwy*psCosE + float32(step)*psSinE
				pIdx := sy*psViewW + sx
				if d < depth[pIdx] {
					continue
				}
				depth[pIdx] = d

				// Root -> mid -> tip emerald-to-spring-green gradient
				var cr, cg, cb float32
				if frac < 0.42 {
					// Deep teal-emerald grass root (stays deep green even under warm lamp light!)
					cr = 26 + clump*0.6
					cg = 88 + clump*1.1
					cb = 56 + clump*0.4
				} else {
					t := (frac - 0.42) / 0.58
					cr = 58 + t*64 + clump*0.9
					cg = 148 + t*48 + clump*1.2
					cb = 62 + t*14 + clump*0.3
					// Kajiya-Kay golden-yellow rim highlight on bent wind wave crests!
					if crest > 0.18 && !inShadow {
						k := crest * t * 0.95
						cr += k * 108
						cg += k * 74
						cb += k * 16
					}
					// Warm lantern/window honey-gold tip lighting (preserving deep-green roots!)
					if warmV > 0.04 {
						k := warmV * t
						cr += k * 145
						cg += k * 96
						cb += k * 18
					}
				}
				// Wildflower speck right on blade tip
				if step == h && g.flower > 0 {
					switch g.flower {
					case 1:
						cr, cg, cb = 250, 246, 232 // ivory daisy
					case 2:
						cr, cg, cb = 164, 206, 248 // pale sky periwinkle
					case 3:
						cr, cg, cb = 248, 214, 96 // warm buttercup
					}
				}
				if inShadow {
					cr *= 0.68
					cg *= 0.76
					cb *= 0.88
				}
				cr *= tintR
				cg *= tintG
				cb *= tintB

				o := pIdx * 4
				pix[o+0] = psClampU8(cr)
				pix[o+1] = psClampU8(cg)
				pix[o+2] = psClampU8(cb)
				pix[o+3] = 255
			}
		}
	}

	// 6. Render Sprite-Stacked Voxel Props (Buildings, Bridge, Sakura, Pines, Lamps, Windsock)
	for _, pr := range e.props {
		if pr.model == nil {
			continue
		}
		// Frustum cull
		if int(pr.wx)+pr.model.radX+20 < camX || int(pr.wx)-pr.model.radX-20 > camX+psViewW ||
			int(pr.wy)+pr.model.radY+24 < camY || int(pr.wy)-pr.model.radY-60 > camY+psViewH {
			continue
		}
		e.renderVoxelModel(camX, camY, pr.wx, pr.wy, 0, pr.model, 0, pr.swayX, pr.swayY, tintR, tintG, tintB)
	}

	// 7. Render Articulated Sprite-Stacked NPCs & Village Cat
	for _, n := range e.npcs {
		bob := float32(math.Abs(math.Sin(float64(n.walkPhase)))) * 1.4
		model := e.charModels[n.outfit%len(e.charModels)]
		if n.role == "cat" {
			model = e.catModel
		}
		e.renderVoxelModel(camX, camY, n.wx, n.wy, bob, model, n.facing-math.Pi*0.5, 0, 0, tintR, tintG, tintB)
	}

	// 8. Render Playable Strolling Character (YOU!)
	playerBob := float32(math.Abs(math.Sin(float64(e.playerBob)))) * 1.8
	e.renderVoxelModel(camX, camY, e.playerX, e.playerY, playerBob, e.charModels[e.playerOutfit%len(e.charModels)], e.playerFacing-math.Pi*0.5, 0, 0, tintR, tintG, tintB)

	// 9. Render Depth-Sorted Particles (Sakura Petals with Cloud-Shadow Shift, Footstep Specks, Chimney Smoke)
	// Strictly written at physical depth = wy*cosE + wz*sinE with ZERO positive depth bias!
	for _, pt := range e.particles {
		sx := int(pt.wx) - camX
		sy := int(pt.wy-pt.wz*e.sliceScale) - camY
		if sx < 1 || sx >= psViewW-1 || sy < 1 || sy >= psViewH-1 {
			continue
		}
		d := pt.wy*psCosE + pt.wz*psSinE
		pIdx := sy*psViewW + sx
		if d < depth[pIdx] {
			continue
		}
		depth[pIdx] = d

		var col psRGB
		switch pt.kind {
		case 0: // Sakura petal: pearl-white/pink in sun -> cool lavender-plum in cloud shadow!
			sh := e.cloudShadow(pt.wx, pt.wy)
			if sh > 0.35 {
				col = psRGB{164, 126, 178} // cool lavender-plum in shadow
			} else if math.Sin(float64(e.simTime*6+pt.phase)) > 0 {
				col = psRGB{255, 242, 248} // pearl-white flash in sunlight
			} else {
				col = psRGB{250, 188, 210} // soft sakura blush
			}
		case 1: // Footstep dust/grass speck
			col = pt.col
		case 2: // Bakery chimney smoke puff
			fade := 1.0 - pt.age/pt.maxAge
			o := pIdx * 4
			col = psMixRGB(psRGB{pix[o], pix[o+1], pix[o+2]}, pt.col, fade*0.65)
		}
		o := pIdx * 4
		pix[o+0] = psClampU8(float32(col.R) * tintR)
		pix[o+1] = psClampU8(float32(col.G) * tintG)
		pix[o+2] = psClampU8(float32(col.B) * tintB)
		pix[o+3] = 255
		// 2px wide petal/smoke silhouette for crisp 5x readability
		if pt.kind == 0 || pt.kind == 2 {
			o2 := o + 4
			pix[o2+0] = pix[o+0]
			pix[o2+1] = pix[o+1]
			pix[o2+2] = pix[o+2]
			pix[o2+3] = 255
		}
	}
}

func (e *psEngine) warmLightAt(wx, wy float32) float32 {
	var total float32
	for _, l := range e.lights {
		dx := wx - l.wx
		dy := wy - l.wy
		r2 := l.radius * l.radius
		d2 := dx*dx + dy*dy
		if d2 >= r2 {
			continue
		}
		f := 1.0 - float32(math.Sqrt(float64(d2)))/l.radius
		total += f * f * l.strength
	}
	return total
}

func (e *psEngine) drawGroundShadow(camX, camY int, cx, cy, rx, ry float32) {
	x0 := max(0, int(cx-rx)-camX)
	x1 := min(psViewW-1, int(cx+rx)-camX)
	y0 := max(0, int(cy-ry)-camY)
	y1 := min(psViewH-1, int(cy+ry)-camY)
	if x0 > x1 || y0 > y1 {
		return
	}
	pix := e.fb.Pix
	invRX2 := 1.0 / (rx*rx + 0.01)
	invRY2 := 1.0 / (ry*ry + 0.01)
	for sy := y0; sy <= y1; sy++ {
		wy := camY + sy
		dy := float32(wy) - cy
		dy2 := dy * dy * invRY2
		for sx := x0; sx <= x1; sx++ {
			wx := camX + sx
			dx := float32(wx) - cx
			d := dx*dx*invRX2 + dy2
			if d > 1.0 {
				continue
			}
			// World-locked 4x4 Bayer dithered shadow fringe
			strength := (1.0 - d) * 0.65
			if strength <= float32(psBayer4x4[wy&3][wx&3])/16.0 {
				continue
			}
			o := (sy*psViewW + sx) * 4
			pix[o+0] = uint8(float32(pix[o+0]) * 0.68)
			pix[o+1] = uint8(float32(pix[o+1]) * 0.72)
			pix[o+2] = uint8(float32(pix[o+2]) * 0.80)
		}
	}
}

func (e *psEngine) renderVoxelModel(camX, camY int, wx, wy, wz float32, m *psVoxelModel, rotRad, swayX, swayY, tintR, tintG, tintB float32) {
	pix := e.fb.Pix
	depth := e.depth
	sliceScale := e.sliceScale
	cosR := float32(1)
	sinR := float32(0)
	rotated := rotRad != 0
	if rotated {
		cosR = float32(math.Cos(float64(rotRad)))
		sinR = float32(math.Sin(float64(rotRad)))
	}
	inCloud := e.cloudShadow(wx, wy) > 0.45

	for _, v := range m.voxels {
		vx := float32(v.dx)
		vy := float32(v.dy)
		if rotated {
			rx := vx*cosR - vy*sinR
			ry := vx*sinR + vy*cosR
			vx, vy = rx, ry
		}
		vz := wz + float32(v.dz)
		// Secondary wind spring bends upper voxel layers gracefully
		if swayX != 0 || swayY != 0 {
			hf := max(0, float32(v.dz)-4) / 26.0
			vx += swayX * hf * hf * 2.2
			vy += swayY * hf * hf * 1.4
		}
		pwX := wx + vx
		pwY := wy + vy
		sx := int(pwX+0.5) - camX
		sy := int(pwY-vz*sliceScale+0.5) - camY
		if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
			continue
		}
		// Shared physical depth buffer: depth = y*cosE + z*sinE
		d := pwY*psCosE + vz*psSinE
		pIdx := sy*psViewW + sx
		if d < depth[pIdx] {
			continue
		}
		depth[pIdx] = d

		// Directional sun-from-top-left normal shading + per-material response
		r, g, b := float32(v.col.R), float32(v.col.G), float32(v.col.B)
		if v.mat != 2 { // mat=2 is emissive warm shop window / lantern glass
			shade := float32(1.0)
			if v.dx < 0 || v.dy < 0 {
				shade += 0.08
			} else if v.dx > 0 && v.dy > 0 {
				shade -= 0.12
			}
			if v.dz > 12 {
				shade += 0.05
			}
			if inCloud {
				shade *= 0.80
				b *= 1.07
			}
			r *= shade * tintR
			g *= shade * tintG
			b *= shade * tintB
		} else {
			// Emissive warm window glow stays bright even in cloud shadow & glows warmer at sunset!
			if e.timeMode == "sunset" {
				r = min(255, r*1.08)
				g = min(255, g*1.04)
			}
		}

		o := pIdx * 4
		pix[o+0] = psClampU8(r)
		pix[o+1] = psClampU8(g)
		pix[o+2] = psClampU8(b)
		pix[o+3] = 255

		// When slice-exploded (2.15x) or rotated, fill 1px vertical thickness only when normal (sliceScale ~1.0)
		// so slice-explosion reveals crisp separated 2D voxel layers with zero 3D mesh!
		if sliceScale < 1.25 && sy+1 < psViewH {
			pIdx2 := (sy+1)*psViewW + sx
			if d-0.35 > depth[pIdx2] {
				depth[pIdx2] = d - 0.35
				o2 := pIdx2 * 4
				pix[o2+0] = uint8(float32(pix[o+0]) * 0.90)
				pix[o2+1] = uint8(float32(pix[o+1]) * 0.90)
				pix[o2+2] = uint8(float32(pix[o+2]) * 0.92)
				pix[o2+3] = 255
			}
		}
	}
}
