package shell

import (
	"fmt"
	"image"
	"math"
	"strings"
)

// ==================== PIXEL STROLL ENGINE (480x270 PURE-GO 60FPS) ====================
//
// Zero-3D-engine 2D pixel renderer built for crisp 60fps strolling in Pelican Town:
//   1. Multi-part Sprite Stacking voxel buildings, sakura/pine trees, wooden
//      bridges, windsock, lanterns, farm crops/bouquets, metal trash cans, and
//      articulated outlined characters sharing one physical depth buffer
//      (depth = wy*cosE + wz*sinE, zero positive depth bias on dust/petals/water).
//   2. ~45,000+ fixed-root directional grass blades driven by a unified vector
//      wind field with prebaked O(1) warm lightmap (V = m/(1+0.68m)), Kajiya-Kay
//      golden crests, 4x4 Bayer cloud shadows, and automatic smooth day/weather
//      cycles (Spring Morning -> Bright Noon -> Golden Sunset -> Starry Dusk +
//      Sunny / Breeze / Sakura Rain).
//   3. Zero-stat cozy Pelican Town activities: dedicated Sunshine Farm (7 voxel
//      crops & flower bouquets to plant, water & harvest), 4 interactive metal
//      trash cans, brookside focus fishing & drift bottles, and AI villager chat.

const (
	psViewW  = 480
	psViewH  = 270
	psWorldW = 960
	psWorldH = 640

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
	kind           uint8 // 0=sakura petal, 1=footstep/confetti speck, 2=chimney smoke, 3=water droplet
	wx, wy, wz     float32
	vx, vy, vz     float32
	age, maxAge    float32
	phase          float32
	col            psRGB
}

type psRainDrop struct {
	sx, sy float32
	speed  float32
	length float32
}

type psCropDef struct {
	ID       string
	Name     string
	Icon     string
	IsFlower bool
}

var psCropCatalog = []psCropDef{
	{ID: "parsnip", Name: "防风草", Icon: "🌱", IsFlower: false},
	{ID: "pumpkin", Name: "南瓜", Icon: "🎃", IsFlower: false},
	{ID: "potato", Name: "土豆", Icon: "🥔", IsFlower: false},
	{ID: "cauliflower", Name: "花椰菜", Icon: "🥦", IsFlower: false},
	{ID: "tulip", Name: "郁金香花束", Icon: "🌷", IsFlower: true},
	{ID: "sunflower", Name: "向日葵花束", Icon: "🌻", IsFlower: true},
	{ID: "lavender", Name: "薰衣草花束", Icon: "💐", IsFlower: true},
}

type psFarmPlot struct {
	WX        float32 `json:"wx"`
	WY        float32 `json:"wy"`
	CropIdx   int     `json:"crop_idx"` // -1 = empty tilled bed, 0..6 = psCropCatalog index
	Stage     int     `json:"stage"`    // 0=sprout, 1=growing, 2=mature/blooming
	Watered   bool    `json:"watered"`
	GrowTimer float32 `json:"-"`
}

type psTrashCan struct {
	ID         string
	Name       string
	WX, WY     float32
	LidOpenTTL float32
	Cooldown   float32
}

type psAITrigger struct {
	NPCID        string
	Name         string
	Role         string
	Persona      string
	Weather      string
	Landmark     string
	PlayerAction string
}

type psWaterRipple struct {
	wx, wy      float32
	age, maxAge float32
	maxR        float32
}

type psNPC struct {
	id           string
	name         string
	role         string // "shopkeeper" | "saloon" | "villager" | "mayor" | "blacksmith" | "cat"
	wx, wy       float32
	homeX        float32
	homeY        float32
	targetX      float32
	targetY      float32
	facing       float32
	walkPhase    float32
	speed        float32
	pauseTimer   float32
	outfit       int
	persona      string
	greeting     string
	localLines   []string
	localLineIdx int
	aiCooldown   float32
	aiPending    bool
	bubble       string
	bubbleTTL    float32
}

type psLandmark struct {
	id     string
	name   string
	wx, wy float32
	radius float32
	hint   string
}

type psCourier struct {
	wx, wy   float32
	toX, toY float32
	speed    float32
	incoming bool
	peerName string
	subject  string
	phase    float32
	done     bool
}

type psFishingState struct {
	active        bool
	walkingToSpot bool
	totalSec      float32
	remainSec     float32
	spotX         float32
	spotY         float32
	bobberX       float32
	bobberY       float32
	rippleTimer   float32
	completedOnce bool
	lastCatch     string
	catches       []string
}

type psEngine struct {
	fb       *image.RGBA
	depth    []float32 // psViewW * psViewH shared depth buffer
	terrain  []uint8   // psWorldW * psWorldH ground RGBA (4 bytes/px) prebaked
	mask     []uint8   // psWorldW * psWorldH psMask*
	waterD   []uint8   // psWorldW * psWorldH 0..5 water depth layer
	lightMap []uint8   // psWorldW * psWorldH prebaked warm light intensity (m*100, clamped 255) for O(1) 60fps lookup

	// Spatial buckets of grass blades indexed by row band (16px tall bands) for fast frustum culling.
	grassBands [][]psGrassBlade
	totalGrass int

	props         []*psProp
	lights        []psLightSource
	landmarks     []psLandmark
	npcs          []*psNPC
	remotePlayers []*psRemotePlayer
	couriers      []*psCourier
	fishing       psFishingState
	particles     []psParticle
	ripples       []psWaterRipple

	// Zero-stat cozy farm & trash-can interactions
	farmPlots         []psFarmPlot
	trashCans         []*psTrashCan
	selectedCrop      int
	wateringTTL       float32
	wateringX         float32
	wateringY         float32
	pendingActionKind string // "" | "farm_plot" | "water_plot" | "trash"
	pendingActionIdx  int

	// AI Villager auto-dialogue hooks
	aiNPCEnabled      bool
	lastPlayerAction  string
	pendingAITriggers []psAITrigger

	// Models reused across entities
	charModels       [6]*psCharModel
	catModel         *psVoxelModel
	cropModels       [7][3]*psVoxelModel
	trashClosedModel *psVoxelModel
	trashOpenModel   *psVoxelModel
	charMask         []uint16 // reusable per-frame stamp buffer for crisp 1px character ink outlines
	charStamp        uint16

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

	// Automatic smooth day-cycle & weather simulation
	dayPhase      float32 // 0..1 continuous loop (0.0=morning, 0.3=noon, 0.65=sunset, 0.88=twilight)
	weatherMode   string  // "sunny" | "breeze" | "rain"
	weatherTimer  float32
	rainIntensity float32 // 0..1 smooth fade
	rainWaterCD   float32
	rainDrops     []psRainDrop
	timeMode      string // derived label ("morning"|"noon"|"sunset"|"twilight") for telemetry/LAN
	windMode      string // derived label ("gentle"|"breeze"|"gust")
	simTime       float32
	rng           uint64
}

func newPixelStrollEngine() *psEngine {
	e := &psEngine{
		fb:           image.NewRGBA(image.Rect(0, 0, psViewW, psViewH)),
		depth:        make([]float32, psViewW*psViewH),
		charMask:     make([]uint16, psViewW*psViewH),
		terrain:      make([]uint8, psWorldW*psWorldH*4),
		mask:         make([]uint8, psWorldW*psWorldH),
		waterD:       make([]uint8, psWorldW*psWorldH),
		lightMap:     make([]uint8, psWorldW*psWorldH),
		grassBands:   make([][]psGrassBlade, (psWorldH+15)/16),
		playerX:      316,
		playerY:      322,
		playerFacing: math.Pi * 0.5,
		aiNPCEnabled: true,
		dayPhase:     0.28, // crisp sunny late-morning start
		weatherMode:  "sunny",
		weatherTimer: 36.0,
		timeMode:     "noon",
		windMode:     "breeze",
		rng:          0x51a7c0ffee123456,
	}
	e.buildModels()
	e.buildWorld()
	e.bakeLightMap()
	e.populateGrass()
	e.populateNPCs()
	e.seedInitialPetals()
	e.seedRainDrops()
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

func psMod(i, n int) int {
	if n <= 0 {
		return 0
	}
	r := i % n
	if r < 0 {
		r += n
	}
	return r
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

// streamCenterX returns the meandering X coordinate of Pelican River
// (flowing south from the north waterfall through eastern Pelican Town).
func streamCenterX(wy float32) float32 {
	base := float32(678.0) - wy*0.09
	return base + 24.0*float32(math.Sin(float64(wy)*0.015+0.6)) + 11.0*float32(math.Sin(float64(wy)*0.036))
}

func streamHalfWidth(wy float32) float32 {
	return 24.0 + 4.5*float32(math.Sin(float64(wy)*0.022+1.2))
}

// isBridgeFootprint returns true on either of Pelican Town's two bridges
// crossing the eastern river (mid bridge at y=318, south bridge at y=486).
func isBridgeFootprint(wx, wy float32) bool {
	cx1 := streamCenterX(318)
	if wy >= 304 && wy <= 332 && wx >= cx1-34 && wx <= cx1+34 {
		return true
	}
	cx2 := streamCenterX(486)
	if wy >= 472 && wy <= 500 && wx >= cx2-34 && wx <= cx2+34 {
		return true
	}
	return false
}

// isSouthRiver returns distance from the southern river bend curving across y~585.
func southRiverDist(wx, wy float32) (float32, bool) {
	if wx > streamCenterX(wy)+20 {
		return 999, false
	}
	ry := float32(588.0) + 14.0*float32(math.Sin(float64(wx)*0.016))
	d := float32(math.Abs(float64(wy - ry)))
	return d, d < 22
}

func (e *psEngine) buildWorld() {
	// 1. Paint Pelican Town terrain: upper terrace park & stone cliff, cobblestone
	//    Town Square with iconic red-brick medallion, warm Stardew golden-ochre
	//    footpaths, 5-layer Pelican River + waterfall, and lush meadow soil.
	for y := 0; y < psWorldH; y++ {
		fy := float32(y)
		scx := streamCenterX(fy)
		shw := streamHalfWidth(fy)
		for x := 0; x < psWorldW; x++ {
			fx := float32(x)
			idx := y*psWorldW + x

			distEast := float32(math.Abs(float64(fx - scx)))
			distSouth, inSouth := southRiverDist(fx, fy)
			distStream := distEast
			if inSouth && distSouth < distStream {
				distStream = distSouth
			}
			inWater := distEast < shw || inSouth
			inBridge := isBridgeFootprint(fx, fy)

			// Organic edge wobble for paths & meadows
			edgeWobX := 2.4*float32(math.Sin(float64(fy)*0.11+0.5)) + 1.3*float32(math.Cos(float64(fy)*0.23))
			edgeWobY := 2.2*float32(math.Sin(float64(fx)*0.09+1.2)) + 1.3*float32(math.Cos(float64(fx)*0.21))

			// North cliff terrace wall separating upper Fountain Park from Town Square
			cliffY := float32(174.0) + 3.0*float32(math.Sin(float64(fx)*0.025))
			onStairLeft := fx >= 216 && fx <= 242 && fy >= cliffY-14 && fy <= cliffY+24
			onStairRight := fx >= 402 && fx <= 428 && fy >= cliffY-14 && fy <= cliffY+24
			onCliffWall := fx < scx-shw-18 && fy >= cliffY-6 && fy <= cliffY+14 && !onStairLeft && !onStairRight

			// Iconic Pelican Town Square (warm cobblestone plaza with red-brick circular medallion!)
			inTownSquare := fx >= 218 && fx <= 366 && fy >= 264 && fy <= 410
			inWestAve := fx >= 56 && fx <= 224 && fy >= 278 && fy <= 306
			inSouthSqLane := fx >= 274 && fx <= 316 && fy >= 404 && fy <= 516
			inWillowLane := fx >= 120 && fx <= 316 && fy >= 492 && fy <= 518
			inManorLane := fx >= 312 && fx <= 496 && fy >= 420 && fy <= 446
			inStoreForecourt := fx >= 230 && fx <= 414 && fy >= 246 && fy <= 274
			inCobble := inTownSquare || inWestAve || inSouthSqLane || inWillowLane || inManorLane || inStoreForecourt || onStairLeft || onStairRight

			// Stardew golden-ochre sandy footpaths (just like pelican_town.png!)
			midBridgeY := float32(318.0) + 6.0*float32(math.Sin(float64(fx)*0.018))
			onSaloonBridgePath := fx >= 362 && fx <= 822 && float32(math.Abs(float64(fy-midBridgeY))) < 14.5+edgeWobY*0.4
			onSaloonForecourt := fx >= 362 && fx <= 454 && fy >= 346 && fy <= 386+edgeWobY*0.5
			onRiverRoadForecourt := fx >= 478 && fx <= 550 && fy >= 274 && fy <= 318
			onRiverRoadLoop := fx >= 474 && fx <= 536 && fy >= 306 && fy <= 436
			onSouthBridgePath := fx >= 486 && fx <= 828 && float32(math.Abs(float64(fy-486))) < 13.5+edgeWobY*0.4
			onWillowForecourt := fx >= 126 && fx <= 276 && fy >= 466 && fy <= 498
			// Sunshine Farm yard & garden lane connecting West Ave, Town Square, and Willow Farmhouse!
			inFarmYard := fx >= 64 && fx <= 182 && fy >= 322 && fy <= 416
			onFarmEastLane := fx >= 176 && fx <= 224 && fy >= 352 && fy <= 384
			onFarmNorthLane := fx >= 108 && fx <= 140 && fy >= 300 && fy <= 328
			onFarmSouthLane := fx >= 156 && fx <= 188 && fy >= 412 && fy <= 442
			// Organic curving eastern riverbank lane + Blacksmith yard patio
			eastLaneX := float32(768.0) + 12.0*float32(math.Sin(float64(fy)*0.024))
			onEastBankLane := fy >= 294 && fy <= 494 && float32(math.Abs(float64(fx-eastLaneX))) < 16.0+edgeWobX*0.4
			dxBs, dyBs := fx-808, fy-458
			onBlacksmithYard := dxBs*dxBs*0.65+dyBs*dyBs < (48+edgeWobX)*(48+edgeWobX)
			onUpperParkPath := (fy >= 96 && fy <= 122 && fx >= 174 && fx <= 432) ||
				(fx >= 216 && fx <= 242 && fy >= 104 && fy <= 176) ||
				(fx >= 402 && fx <= 428 && fy >= 104 && fy <= 176)
			dxFnt, dyFnt := fx-296, fy-106
			inFountainPlaza := dxFnt*dxFnt+dyFnt*dyFnt < (34+edgeWobX)*(34+edgeWobX)

			onDirtPath := !inCobble && (onSaloonBridgePath || onSaloonForecourt || onRiverRoadForecourt || onRiverRoadLoop || onSouthBridgePath || onWillowForecourt || inFarmYard || onFarmEastLane || onFarmNorthLane || onFarmSouthLane || onEastBankLane || onBlacksmithYard || onUpperParkPath || inFountainPlaza)

			clump := psHash2F(x/5, y/5)
			micro := psHash2F(x, y)
			var col psRGB

			if inWater {
				e.mask[idx] = psMaskWater
				rel := distStream / shw
				if rel > 1 {
					rel = 1
				}
				switch {
				case rel < 0.28:
					e.waterD[idx] = 5
					col = psRGB{24, 86, 134}
				case rel < 0.52:
					e.waterD[idx] = 4
					col = psRGB{36, 114, 166}
				case rel < 0.74:
					e.waterD[idx] = 3
					col = psRGB{52, 146, 194}
				case rel < 0.90:
					e.waterD[idx] = 2
					col = psRGB{86, 182, 206}
				default:
					e.waterD[idx] = 1
					col = psRGB{142, 194, 186}
				}
				pebH := psHash2F(x/2, y/2)
				if pebH > 0.78 && e.waterD[idx] <= 3 {
					col = psMixRGB(col, psRGB{174, 204, 200}, 0.30)
				} else if pebH < 0.14 && e.waterD[idx] <= 4 {
					col = psMixRGB(col, psRGB{18, 60, 94}, 0.28)
				}
				if inBridge {
					e.mask[idx] = psMaskPath
				}
			} else if onCliffWall {
				// Textured warm-ochre Stardew terraced rock cliff wall!
				e.mask[idx] = psMaskSolid
				relY := fy - (cliffY - 6)
				rockH := psHash2F(x/6, y/4)
				if relY < 3 {
					col = psRGB{72, 126, 48} // overhanging mossy grass rim
				} else if relY > 17 {
					col = psRGB{74, 52, 34} // cliff base shadow
				} else {
					col = psMixRGB(psRGB{148, 102, 54}, psRGB{108, 70, 38}, rockH)
					if (x%7 == 0) || (int(relY)%5 == 0) {
						col = psMixRGB(col, psRGB{68, 44, 28}, 0.45)
					}
				}
			} else if distStream < shw+5.5 && !inBridge {
				// Pebble & golden sand riverbank (strictly zero grass in water!)
				e.mask[idx] = psMaskPath
				pebH := psHash2F(x/2, y/2)
				if pebH > 0.64 {
					col = psRGB{212, 174, 108} // sunlit riverbank sand
				} else if pebH > 0.32 {
					col = psRGB{178, 146, 98}
				} else {
					col = psRGB{132, 128, 102} // river pebble
				}
			} else if inCobble {
				e.mask[idx] = psMaskPath
				// Iconic Pelican Town Square Red-Brick Circular Medallion at (295, 344)!
				dxM, dyM := fx-295, fy-344
				distM := float32(math.Hypot(float64(dxM), float64(dyM)))
				if distM < 22 {
					if distM > 19.5 || (distM > 10.5 && distM < 12.2) || distM < 3.5 {
						col = psRGB{122, 62, 54} // dark brick ring mortar
					} else {
						col = psMixRGB(psRGB{186, 102, 84}, psRGB{158, 82, 68}, micro)
					}
				} else if onStairLeft || onStairRight {
					// Stone terrace steps
					if y%4 == 0 {
						col = psRGB{118, 104, 88}
					} else {
						col = psMixRGB(psRGB{196, 180, 156}, psRGB{174, 158, 136}, micro)
					}
				} else {
					// Pelican Town warm grey-taupe flagstones
					bx := x / 7
					by := y / 5
					ox := (x + (by&1)*3) % 7
					oy := y % 5
					stoneH := psHash2F(bx+(by&1)*13, by)
					if ox == 0 || oy == 0 {
						col = psRGB{134, 118, 102}
					} else {
						col = psMixRGB(psRGB{186, 168, 144}, psRGB{164, 148, 128}, stoneH)
						if micro > 0.78 {
							col = psMixRGB(col, psRGB{208, 192, 168}, 0.35)
						}
					}
				}
			} else if onDirtPath {
				// Iconic Stardew warm golden-ochre sunlit dirt footpath!
				e.mask[idx] = psMaskPath
				col = psMixRGB(psRGB{232, 182, 92}, psRGB{208, 156, 74}, clump*0.65+micro*0.35)
				if micro > 0.88 {
					col = psMixRGB(col, psRGB{246, 206, 124}, 0.45) // sunlit sand grain
				} else if micro < 0.08 {
					col = psMixRGB(col, psRGB{168, 116, 56}, 0.40) // tiny path pebble
				}
			} else {
				// Lush meadow soil under our 50,000+ blade living grass sea!
				e.mask[idx] = psMaskGrass
				col = psMixRGB(psRGB{38, 104, 52}, psRGB{68, 148, 58}, clump*0.75+micro*0.25)
			}

			off := idx * 4
			e.terrain[off+0] = col.R
			e.terrain[off+1] = col.G
			e.terrain[off+2] = col.B
			e.terrain[off+3] = 255
		}
	}

	// 2. Build Authentic Stardew Valley Sprite-Stacked Architecture & Town Props!
	pierresModel := buildPierresStoreModel()
	clinicModel := buildStardewCottageModel(
		psRGB{216, 98, 62}, psRGB{176, 68, 44},
		psRGB{246, 244, 236}, psRGB{226, 224, 214},
		psRGB{94, 72, 58}, psRGB{64, 142, 148},
		22, 10, 15, true, false,
	)
	saloonModel := buildSaloonModel()
	riverRoadModel := buildRiverRoadHouseModel()
	farmhouseModel := buildFarmhouseModel()
	purpleCottage := buildStardewCottageModel(
		psRGB{134, 78, 148}, psRGB{98, 52, 114},
		psRGB{142, 172, 212}, psRGB{122, 150, 192},
		psRGB{72, 64, 96}, psRGB{118, 72, 52},
		22, 10, 14, false, true,
	)
	manorModel := buildStardewCottageModel(
		psRGB{82, 62, 68}, psRGB{56, 42, 48},
		psRGB{238, 228, 206}, psRGB{216, 204, 180},
		psRGB{94, 68, 52}, psRGB{84, 62, 48},
		28, 10, 16, false, true,
	)
	blacksmithModel := buildBlacksmithModel()
	fountainModel := buildFountainModel()
	bridgeModel := buildBridgeModel()
	lampModel := buildLampModel()
	benchModel := buildBenchModel()
	windsockModel := buildWindsockModel()
	mailboxModel := buildMailboxModel()
	scarecrowModel := buildScarecrowModel()
	farmWellModel := buildFarmWellModel()
	fenceH := buildFenceSegmentModel(46, true)
	fenceShort := buildFenceSegmentModel(26, true)
	bushBig := buildBushModel(9, true)
	bushSmall := buildBushModel(7, false)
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
				wx: p.wx, wy: p.wy + 16, wz: p.lightZ, radius: p.lightR, strength: p.lightStr,
			})
		}
	}

	// ---- ICONIC PELICAN TOWN BUILDINGS ----
	// North of Square: Harvey's Clinic + Pierre's General Store (side-by-side!)
	addProp(&psProp{
		kind: "clinic", name: "哈维诊所", wx: 274, wy: 238, model: clinicModel,
		lightR: 56, lightStr: 1.0, lightZ: 12,
	}, 23, 11)
	addProp(&psProp{
		kind: "pierres", name: "皮埃尔杂货店", wx: 356, wy: 238, model: pierresModel,
		lightR: 72, lightStr: 1.35, lightZ: 14,
	}, 35, 12)

	// East of Town Square: The Stardrop Saloon (stout dark gable + golden brick + ivy!)
	addProp(&psProp{
		kind: "saloon", name: "星之果实餐吧", wx: 416, wy: 344, model: saloonModel,
		lightR: 82, lightStr: 1.65, lightZ: 14,
	}, 29, 12)

	// North-East of Saloon: 1 River Road (blue-grey asymmetric slate gable!)
	addProp(&psProp{
		kind: "riverroad", name: "河滨路1号", wx: 522, wy: 266, model: riverRoadModel,
		lightR: 58, lightStr: 1.05, lightZ: 12,
	}, 29, 11)

	// South-West Willow Lane: Stardew Farmhouse Cabin + Purple Cottage
	addProp(&psProp{
		kind: "farmhouse", name: "柳树巷农舍", wx: 152, wy: 454, model: farmhouseModel,
		lightR: 66, lightStr: 1.25, lightZ: 14,
	}, 33, 14)
	addProp(&psProp{
		kind: "cottage", name: "柳树巷2号", wx: 244, wy: 458, model: purpleCottage,
		lightR: 52, lightStr: 1.0, lightZ: 12,
	}, 23, 11)

	// South-East of Square: Mayor's Manor
	addProp(&psProp{
		kind: "manor", name: "镇长庄园", wx: 492, wy: 434, model: manorModel,
		lightR: 62, lightStr: 1.2, lightZ: 14,
	}, 29, 12)

	// East Bank across the River: Clint's Blacksmith (stone masonry + outdoor furnace!)
	addProp(&psProp{
		kind: "blacksmith", name: "克林特铁匠铺", wx: 814, wy: 432, model: blacksmithModel,
		lightR: 76, lightStr: 1.5, lightZ: 12,
	}, 29, 12)

	// Upper Terrace Park: Pelican Stone Fountain
	addProp(&psProp{
		kind: "fountain", name: "喷泉公园", wx: 296, wy: 106, model: fountainModel,
	}, 15, 14)

	// Two Wooden Plank Bridges across Pelican River!
	bridgeMidX := streamCenterX(318)
	bridgeSouthX := streamCenterX(486)
	addProp(&psProp{kind: "bridge", name: "溪畔木桥", wx: bridgeMidX, wy: 318, model: bridgeModel}, 0, 0)
	addProp(&psProp{kind: "bridge", name: "南岸木桥", wx: bridgeSouthX, wy: 486, model: bridgeModel}, 0, 0)

	// Town Square & Meadow Props: Red-White Windsock, Benches, Mailboxes, Picket Fences & Sunshine Farm
	addProp(&psProp{
		kind: "windsock", name: "风向袋", wx: 774, wy: 274, model: windsockModel,
		swayAmp: 1.0, swayPhase: 0.2,
	}, 3, 3)
	addProp(&psProp{kind: "bench", name: "广场长椅", wx: 246, wy: 376, model: benchModel}, 11, 4)
	addProp(&psProp{kind: "bench", name: "餐吧外椅", wx: 356, wy: 392, model: benchModel}, 11, 4)
	addProp(&psProp{kind: "bench", name: "喷泉长椅", wx: 256, wy: 112, model: benchModel}, 11, 4)
	addProp(&psProp{kind: "bench", name: "溪边长椅", wx: 746, wy: 342, model: benchModel}, 11, 4)
	// Sunshine Farm rustic stone well & smiling scarecrow
	addProp(&psProp{kind: "well", name: "农场石井", wx: 168, wy: 342, model: farmWellModel}, 7, 6)
	addProp(&psProp{kind: "scarecrow", name: "稻草人", wx: 166, wy: 394, model: scarecrowModel}, 4, 3)

	// Mailboxes outside residences
	for _, mb := range [][2]float32{
		{482, 286}, {194, 480}, {270, 480}, {460, 456},
	} {
		addProp(&psProp{kind: "mailbox", name: "信箱", wx: mb[0], wy: mb[1], model: mailboxModel}, 3, 2)
	}

	// Wooden Picket Fences framing Pelican Town lanes & Sunshine Farm
	for _, fc := range []struct {
		x, y  float32
		short bool
	}{
		{86, 320, true}, {166, 320, true},
		{102, 418, false}, {244, 418, true},
		{492, 466, false}, {776, 366, false}, {836, 366, true},
	} {
		m := fenceH
		rx := 23
		if fc.short {
			m = fenceShort
			rx = 13
		}
		addProp(&psProp{kind: "fence", name: "木栅栏", wx: fc.x, wy: fc.y, model: m}, rx, 2)
	}

	// 4 Interactive Galvanized-Metal Trash Cans beside iconic Pelican Town buildings!
	e.trashCans = []*psTrashCan{
		{ID: "trash-pierres", Name: "皮埃尔杂货店垃圾桶", WX: 396, WY: 258},
		{ID: "trash-saloon", Name: "星之果实餐吧垃圾桶", WX: 452, WY: 362},
		{ID: "trash-riverroad", Name: "河滨路1号垃圾桶", WX: 556, WY: 280},
		{ID: "trash-blacksmith", Name: "克林特铁匠铺垃圾桶", WX: 778, WY: 444},
	}
	for _, tc := range e.trashCans {
		cx, cy := int(tc.WX), int(tc.WY)
		for yy := cy - 4; yy <= cy+4; yy++ {
			for xx := cx - 4; xx <= cx+4; xx++ {
				if xx >= 0 && xx < psWorldW && yy >= 0 && yy < psWorldH && e.mask[yy*psWorldW+xx] != psMaskWater {
					e.mask[yy*psWorldW+xx] = psMaskSolid
				}
			}
		}
	}

	// 4x4 = 16 Tilled Soil Plots in Sunshine Farm (pre-seeded with scenic starter crops & bouquets!)
	e.farmPlots = nil
	starter := map[int][2]int{
		0:  {1, 2}, // mature Pumpkin
		1:  {0, 1}, // growing Parsnip
		2:  {4, 2}, // blooming Tulip Bouquet
		4:  {3, 2}, // lush Cauliflower
		5:  {2, 0}, // sprouting Potato
		6:  {5, 2}, // radiant Sunflower Bouquet
		10: {6, 2}, // swaying Lavender Bouquet
	}
	idxPlot := 0
	for row := 0; row < 4; row++ {
		for col := 0; col < 4; col++ {
			px := float32(82 + col*20)
			py := float32(340 + row*20)
			fp := psFarmPlot{WX: px, WY: py, CropIdx: -1, Stage: 0, Watered: false}
			if st, ok := starter[idxPlot]; ok {
				fp.CropIdx = st[0]
				fp.Stage = st[1]
				fp.Watered = st[1] > 0
			}
			e.farmPlots = append(e.farmPlots, fp)
			idxPlot++
		}
	}

	// Warm Streetlamps casting honey-gold V = m/(1+0.68m) light onto cobbles & grass!
	for _, lp := range [][2]float32{
		{232, 314}, {358, 314}, {264, 410}, {332, 410}, {188, 344},
		{462, 336}, {566, 310}, {738, 308}, {756, 468}, {296, 144},
	} {
		addProp(&psProp{
			kind: "lamp", name: "路灯", wx: lp[0], wy: lp[1], model: lampModel,
			lightR: 54, lightStr: 1.45, lightZ: 20,
		}, 3, 3)
	}

	// Cozy Stardew berry bushes dotting yards & corners (kept clear of Sunshine Farm)
	for i, bp := range [][2]float32{
		{204, 232}, {446, 244}, {458, 392}, {382, 452}, {554, 458},
		{196, 326}, {354, 140}, {212, 134}, {742, 246}, {876, 338},
	} {
		m := bushBig
		if i%2 == 1 {
			m = bushSmall
		}
		addProp(&psProp{kind: "bush", name: "浆果灌木", wx: bp[0], wy: bp[1], model: m}, 7, 5)
	}

	// Lush Volumetric Sakura Trees (pink blossom contrast + drifting petal emitters!)
	sakuraSpots := []struct {
		x, y float32
		big  bool
	}{
		{154, 126, true}, {378, 128, true}, {516, 136, false},
		{132, 236, true}, {204, 414, true}, {348, 496, false},
		{572, 224, true}, {582, 386, false}, {774, 214, true},
		{846, 266, true}, {876, 312, false}, {760, 540, true},
		{856, 530, true}, {88, 444, false},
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

	// Deep Pine / Cypress Trees framing Pelican Town's borders & ridges
	pineSpots := []struct {
		x, y float32
		tall bool
	}{
		{64, 96, true}, {108, 84, false}, {232, 68, true}, {468, 82, true}, {574, 94, true},
		{754, 108, true}, {828, 126, true}, {896, 152, true},
		{52, 226, true}, {44, 366, true}, {68, 520, true},
		{902, 248, true}, {908, 396, true}, {904, 514, true},
		{386, 536, false}, {564, 528, true},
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

	// Pelican Town Landmarks for HUD location readout & `walk_to` actions
	e.landmarks = []psLandmark{
		{id: "farm", name: "阳光农场", wx: 132, wy: 372, radius: 68, hint: "点空土块种防风草、南瓜、土豆、花椰菜或花束，浇水就能开花结果"},
		{id: "plaza", name: "鹈鹕镇广场", wx: 295, wy: 344, radius: 72, hint: "红砖圆环广场是鹈鹕镇最热闹的散步中心"},
		{id: "pierres", name: "皮埃尔杂货店", wx: 354, wy: 274, radius: 56, hint: "门口摆着新鲜菜篮，拐角还有个能翻一翻的铁皮垃圾桶"},
		{id: "clinic", name: "哈维诊所", wx: 282, wy: 272, radius: 46, hint: "白墙红瓦的镇上小诊所，窗台晒着温暖阳光"},
		{id: "saloon", name: "星之果实餐吧", wx: 416, wy: 374, radius: 58, hint: "爬满常春藤的砖墙餐吧，暖黄灯光飘出烤面包与热汤香"},
		{id: "farmhouse", name: "柳树巷农舍", wx: 176, wy: 492, radius: 66, hint: "红瓦斜顶木屋连着堆满柴火的小棚和温暖木廊"},
		{id: "bridge", name: "鹈鹕河木桥", wx: bridgeMidX, wy: 318, radius: 54, hint: "五层鹅卵石溪流从北面瀑布奔流而下，点水面可打水漂或垂钓"},
		{id: "blacksmith", name: "克林特铁匠铺", wx: 804, wy: 472, radius: 64, hint: "石砌铁匠铺的户外熔炉正冒着淡淡暖烟"},
		{id: "fountain", name: "喷泉公园", wx: 296, wy: 140, radius: 64, hint: "登上石阶就是安静的喷泉草坪与樱花坡"},
		{id: "windsock", name: "樱花风向草坡", wx: 774, wy: 298, radius: 66, hint: "红白风向袋迎风飘扬，连片高草翻出金色穗浪"},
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
			id: "npc-pierre", name: "皮埃尔", role: "shopkeeper",
			wx: 352, wy: 274, homeX: 352, homeY: 274, targetX: 352, targetY: 274,
			facing: math.Pi * 0.5, speed: 17, outfit: 2,
			persona:  "热情健谈的杂货店老板，最骄傲自家的新鲜防风草、南瓜与花束种子，偶尔嘀咕大家别乱翻店门口垃圾桶",
			greeting: "今天刚晒好防风草和花椰菜种子，去西边农场试试手感吧！",
			localLines: []string{
				"今天刚晒好防风草和花椰菜种子，去西边农场试试手感吧！",
				"西边阳光农场的郁金香开得真亮堂，路过心情都变好了。",
				"顺便说一句，我店门口的垃圾桶里真没藏打折券哦…",
			},
		},
		{
			id: "npc-gus", name: "格斯", role: "saloon",
			wx: 410, wy: 374, homeX: 410, homeY: 374, targetX: 410, targetY: 374,
			facing: math.Pi, speed: 16, outfit: 2,
			persona:  "温柔慷慨的星之果实餐吧老板兼大厨，总惦记用新鲜南瓜和土豆炖汤，喜欢关心路过镇民累不累",
			greeting: "刚烤好蜂蜜面包，你要是种出大南瓜，我请你喝南瓜浓汤！",
			localLines: []string{
				"刚烤好蜂蜜面包，你要是种出大南瓜，我请你喝南瓜浓汤！",
				"工作累了就来餐吧门口吹吹风，听听锅里咕嘟咕嘟的声音。",
				"要是下雨了也不用急着浇地，老天爷正帮你照顾菜园呢。",
			},
		},
		{
			id: "npc-abigail", name: "阿比盖尔", role: "villager",
			wx: 288, wy: 356, homeX: 294, homeY: 344, targetX: 288, targetY: 356,
			facing: 0, speed: 20, outfit: 4,
			persona:  "俏皮爱冒险的紫发女孩，喜欢收集亮晶晶的小石头、在下雨天散步、看云影掠过樱花树",
			greeting: "你注意到没？樱花瓣飘进云影里时，会瞬间沉成冷紫粉呢！",
			localLines: []string{
				"你注意到没？樱花瓣飘进云影里时，会瞬间沉成冷紫粉呢！",
				"刚才我偷偷在河边打水漂，水波一圈圈散开好解压。",
				"农场里那捧薰衣草花束香气都飘到广场来啦！",
			},
		},
		{
			id: "npc-lewis", name: "刘易斯", role: "mayor",
			wx: 478, wy: 454, homeX: 484, homeY: 456, targetX: 478, targetY: 454,
			facing: math.Pi * 0.5, speed: 15, outfit: 3,
			persona:  "和蔼体面的鹈鹕镇老镇长，爱巡视广场和农场，对小镇一草一木如数家珍",
			greeting: "鹈鹕镇今天风和日丽，不赶时间，慢慢晃悠就很好。",
			localLines: []string{
				"鹈鹕镇今天风和日丽，不赶时间，慢慢晃悠就很好。",
				"西边的阳光农场打理得真精致，稻草人都笑眯眯的。",
				"傍晚路灯亮起来的时候，红砖广场最好看。",
			},
		},
		{
			id: "npc-clint", name: "克林特", role: "blacksmith",
			wx: 794, wy: 472, homeX: 798, homeY: 474, targetX: 794, targetY: 472,
			facing: math.Pi * 0.5, speed: 15, outfit: 5,
			persona:  "憨厚有点害羞的铁匠，守着炉火，擅长打造浇水壶和农具，说话朴实温暖",
			greeting: "天蓝色的浇水壶我刚敲圆润了，浇土豆和花椰菜可顺手啦。",
			localLines: []string{
				"天蓝色的浇水壶我刚敲圆润了，浇土豆和花椰菜可顺手啦。",
				"炉火暖烘烘的，跨过木桥过来吹风正好歇歇脚。",
				"刚才听见铁皮垃圾桶咣当响，不会是你在寻宝吧？",
			},
		},
		{
			id: "npc-evelyn", name: "艾芙琳", role: "villager",
			wx: 186, wy: 372, homeX: 196, homeY: 368, targetX: 186, targetY: 372,
			facing: math.Pi, speed: 13, outfit: 1,
			persona:  "慈祥爱花的老奶奶，最喜欢郁金香、向日葵和薰衣草花束，总用温柔的语气夸奖你的园艺",
			greeting: "哎呀，你在阳光农场种的郁金香和向日葵真精神，闻着都开心！",
			localLines: []string{
				"哎呀，你在阳光农场种的郁金香和向日葵真精神，闻着都开心！",
				"给花束浇点清水，花瓣上挂着水珠可讨喜了。",
				"累了就摘一捧薰衣草放窗台，晚上睡得特别香。",
			},
		},
		{
			id: "npc-cat", name: "橘团", role: "cat",
			wx: 266, wy: 332, homeX: 274, homeY: 336, targetX: 266, targetY: 332,
			facing: 0, speed: 25, outfit: 0,
			persona:  "鹈鹕镇最爱晒太阳、追花瓣和蹲在农场边打呼噜的圆滚滚橘猫，说话带可爱的喵字和括号动作",
			greeting: "喵～（在暖洋洋的石板上翻了个肚皮）",
			localLines: []string{
				"喵～（在暖洋洋的石板上翻了个肚皮）",
				"喵呜！（扑向一片飘过的樱花瓣，扑了个空）",
				"呼噜噜～（盯着你手里刚摘的向日葵歪了歪头）",
			},
		},
	}
}

func (e *psEngine) bakeLightMap() {
	for y := 0; y < psWorldH; y++ {
		fy := float32(y)
		row := y * psWorldW
		for x := 0; x < psWorldW; x++ {
			m := e.warmLightAt(float32(x), fy)
			v := int(m*100.0 + 0.5)
			if v > 255 {
				v = 255
			}
			e.lightMap[row+x] = uint8(v)
		}
	}
}

func (e *psEngine) seedRainDrops() {
	e.rainDrops = make([]psRainDrop, 72)
	for i := range e.rainDrops {
		e.rainDrops[i] = psRainDrop{
			sx:     e.randF() * psViewW,
			sy:     e.randF() * psViewH,
			speed:  155 + e.randF()*75,
			length: 4 + e.randF()*4,
		}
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
	for i := 0; i < len(e.charModels); i++ {
		e.charModels[i] = buildStardewCharacter(i)
	}
	e.catModel = buildPlumpCatModel()
	for i, def := range psCropCatalog {
		for st := 0; st < 3; st++ {
			e.cropModels[i][st] = buildCropStageModel(def.ID, st)
		}
	}
	e.trashClosedModel = buildTrashCanModel(false)
	e.trashOpenModel = buildTrashCanModel(true)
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

// ==================== UNIFIED WIND, AUTO WEATHER, CLOUD SHADOW & SIMULATION ====================

func (e *psEngine) windStrength() float32 {
	breathe := 0.14 * float32(math.Sin(float64(e.simTime)*0.22))
	switch e.weatherMode {
	case "breeze":
		return 1.32 + breathe
	case "rain":
		return 1.18 + breathe
	default:
		return 0.88 + breathe
	}
}

func (e *psEngine) weatherDisplayLabel() string {
	var periodIcon, periodName string
	switch {
	case e.dayPhase < 0.22:
		periodIcon, periodName = "🌤️", "春晨"
	case e.dayPhase < 0.58:
		periodIcon, periodName = "☀️", "晴午"
	case e.dayPhase < 0.82:
		periodIcon, periodName = "🌅", "金暮"
	default:
		periodIcon, periodName = "🌙", "星夜"
	}
	switch e.weatherMode {
	case "rain":
		return "🌧️ " + periodName + " · 樱花细雨"
	case "breeze":
		return periodIcon + " " + periodName + " · 春风拂草"
	default:
		return periodIcon + " " + periodName + " · 和煦微风"
	}
}

func (e *psEngine) atmosphereColors() (tintR, tintG, tintB, lampBoost float32) {
	// Smooth continuous color cycle across dayPhase [0..1):
	// 0.00 = Spring Morning, 0.35 = Bright Noon, 0.70 = Golden Sunset, 0.90 = Cozy Starry Twilight
	type keyframe struct {
		p          float32
		r, g, b, l float32
	}
	keys := []keyframe{
		{0.00, 0.96, 1.01, 1.05, 0.58}, // Spring morning
		{0.34, 1.00, 1.00, 1.00, 0.50}, // Crisp bright noon
		{0.68, 1.12, 0.91, 0.78, 1.48}, // Warm golden sunset
		{0.88, 0.74, 0.80, 0.98, 1.95}, // Cozy starry twilight
		{1.00, 0.96, 1.01, 1.05, 0.58}, // Wrap back to spring morning
	}
	ph := e.dayPhase
	for ph < 0 {
		ph += 1.0
	}
	for ph >= 1.0 {
		ph -= 1.0
	}
	tintR, tintG, tintB, lampBoost = 1, 1, 1, 0.6
	for i := 0; i < len(keys)-1; i++ {
		a, b := keys[i], keys[i+1]
		if ph >= a.p && ph <= b.p {
			t := (ph - a.p) / (b.p - a.p)
			// Smoothstep for buttery-smooth transitions
			t = t * t * (3 - 2*t)
			tintR = a.r + (b.r-a.r)*t
			tintG = a.g + (b.g-a.g)*t
			tintB = a.b + (b.b-a.b)*t
			lampBoost = a.l + (b.l-a.l)*t
			break
		}
	}
	// Subtle cool misty tint during Sakura Rain
	if e.rainIntensity > 0.01 {
		ri := e.rainIntensity
		tintR *= 1.0 - 0.10*ri
		tintG *= 1.0 - 0.05*ri
		tintB *= 1.0 + 0.05*ri
		lampBoost += 0.32 * ri
	}
	return tintR, tintG, tintB, lampBoost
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

	// Local player + remote LAN colleagues footstep parting field: walking pushes tall grass radially aside!
	partAt := func(px, py float32) {
		dx := wx - px
		dy := wy - py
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
	}
	partAt(e.playerX, e.playerY)
	for _, rp := range e.remotePlayers {
		partAt(rp.X, rp.Y)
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

// step advances physics, auto weather, farm growth, trash cans, player walking, NPCs, wind springs, petals, smoke & ripples.
func (e *psEngine) step(dt float32, keyX, keyY float32) {
	if dt <= 0 {
		return
	}
	if dt > 0.05 {
		dt = 0.05
	}
	e.simTime += dt

	// 0. Automatic smooth day-cycle (~150s full serene loop) & weather transitions (Sunny -> Breeze -> Sakura Rain)
	e.dayPhase += dt / 150.0
	if e.dayPhase >= 1.0 {
		e.dayPhase -= 1.0
	}
	switch {
	case e.dayPhase < 0.22:
		e.timeMode = "morning"
	case e.dayPhase < 0.58:
		e.timeMode = "noon"
	case e.dayPhase < 0.82:
		e.timeMode = "sunset"
	default:
		e.timeMode = "twilight"
	}
	e.weatherTimer -= dt
	if e.weatherTimer <= 0 {
		switch e.weatherMode {
		case "sunny":
			e.weatherMode = "breeze"
			e.windMode = "breeze"
			e.weatherTimer = 34.0 + e.randF()*14.0
		case "breeze":
			e.weatherMode = "rain"
			e.windMode = "breeze"
			e.weatherTimer = 26.0 + e.randF()*12.0
		default:
			e.weatherMode = "sunny"
			e.windMode = "gentle"
			e.weatherTimer = 38.0 + e.randF()*16.0
		}
	}
	wantRain := float32(0)
	if e.weatherMode == "rain" {
		wantRain = 1.0
	}
	e.rainIntensity += (wantRain - e.rainIntensity) * min(1, dt*0.85)
	if e.rainIntensity > 0.04 {
		for i := range e.rainDrops {
			rd := &e.rainDrops[i]
			rd.sx += rd.speed * 0.24 * dt
			rd.sy += rd.speed * dt
			if rd.sy > psViewH+6 || rd.sx > psViewW+6 {
				rd.sx = e.randF() * (psViewW + 40) - 30
				rd.sy = -4 - e.randF()*24
			}
		}
		// Rain gently waters all planted Sunshine Farm crops automatically!
		e.rainWaterCD -= dt
		if e.rainWaterCD <= 0 {
			e.rainWaterCD = 3.0
			for i := range e.farmPlots {
				fp := &e.farmPlots[i]
				if fp.CropIdx >= 0 && !fp.Watered {
					fp.Watered = true
					if fp.Stage < 2 && fp.GrowTimer <= 0 {
						fp.GrowTimer = 3.8 + e.randF()*2.5
					}
				}
			}
		}
		// Occasional raindrop river ripples
		if e.randF() < dt*7.0*e.rainIntensity && len(e.ripples) < 22 {
			ry := e.camY + e.randF()*psViewH
			if ry >= 10 && ry < psWorldH-10 {
				rx := streamCenterX(ry) + (e.randF()-0.5)*streamHalfWidth(ry)*1.4
				if rx >= 8 && rx < psWorldW-8 && e.mask[int(ry)*psWorldW+int(rx)] == psMaskWater {
					e.ripples = append(e.ripples, psWaterRipple{wx: rx, wy: ry, maxAge: 1.0 + e.randF()*0.5, maxR: 6 + e.randF()*4})
				}
			}
		}
	}

	// 1. Player movement (keyboard overrides click-to-walk target; brisker 60fps feel!)
	const walkSpeed float32 = 78.0
	var moveX, moveY float32
	if keyX != 0 || keyY != 0 {
		e.hasTarget = false
		e.pendingActionKind = ""
		mag := float32(math.Hypot(float64(keyX), float64(keyY)))
		if mag > 0 {
			moveX = (keyX / mag) * walkSpeed
			moveY = (keyY / mag) * walkSpeed
		}
	} else if e.hasTarget {
		dx := e.targetX - e.playerX
		dy := e.targetY - e.playerY
		dist := float32(math.Hypot(float64(dx), float64(dy)))
		if dist < 4.0 {
			e.hasTarget = false
		} else {
			spd := walkSpeed
			if dist < 16 {
				spd = walkSpeed * (0.42 + 0.58*(dist/16))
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
	e.playerVX += (moveX - e.playerVX) * min(1, dt*18)
	e.playerVY += (moveY - e.playerVY) * min(1, dt*18)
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
		e.playerBob += dt * 13.5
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

	// Execute pending arrived interaction (farm plot plant/water/harvest or trash can rummage!)
	if e.pendingActionKind != "" {
		switch e.pendingActionKind {
		case "farm_plot":
			if e.pendingActionIdx >= 0 && e.pendingActionIdx < len(e.farmPlots) {
				fp := e.farmPlots[e.pendingActionIdx]
				if float32(math.Hypot(float64(e.playerX-fp.WX), float64(e.playerY-fp.WY))) < 26 || !e.hasTarget {
					idx := e.pendingActionIdx
					e.pendingActionKind = ""
					e.interactFarmPlot(idx, false)
				}
			} else {
				e.pendingActionKind = ""
			}
		case "water_plot":
			if e.pendingActionIdx >= 0 && e.pendingActionIdx < len(e.farmPlots) {
				fp := e.farmPlots[e.pendingActionIdx]
				if float32(math.Hypot(float64(e.playerX-fp.WX), float64(e.playerY-fp.WY))) < 26 || !e.hasTarget {
					idx := e.pendingActionIdx
					e.pendingActionKind = ""
					e.interactFarmPlot(idx, true)
				}
			} else {
				e.pendingActionKind = ""
			}
		case "trash":
			if e.pendingActionIdx >= 0 && e.pendingActionIdx < len(e.trashCans) {
				tc := e.trashCans[e.pendingActionIdx]
				if float32(math.Hypot(float64(e.playerX-tc.WX), float64(e.playerY-tc.WY))) < 26 || !e.hasTarget {
					idx := e.pendingActionIdx
					e.pendingActionKind = ""
					e.rummageTrash(idx)
				}
			} else {
				e.pendingActionKind = ""
			}
		}
	}

	// Advance watering can animation & water droplets
	if e.wateringTTL > 0 {
		e.wateringTTL -= dt
		if e.wateringTTL < 0 {
			e.wateringTTL = 0
		} else if e.randF() < dt*34 {
			e.particles = append(e.particles, psParticle{
				kind:   3,
				wx:     e.wateringX + (e.randF()-0.5)*7,
				wy:     e.wateringY + (e.randF()-0.5)*5,
				wz:     9 + e.randF()*3,
				vx:     (e.randF() - 0.5) * 9,
				vy:     (e.randF() - 0.5) * 5,
				vz:     -14 - e.randF()*8,
				maxAge: 0.45 + e.randF()*0.2,
				col:    psRGB{126, 224, 255},
			})
		}
	}

	// Advance watered farm plots growth smoothly!
	for i := range e.farmPlots {
		fp := &e.farmPlots[i]
		if fp.CropIdx >= 0 && fp.Watered && fp.Stage < 2 {
			if fp.GrowTimer <= 0 {
				fp.GrowTimer = 4.0
			}
			fp.GrowTimer -= dt
			if fp.GrowTimer <= 0 {
				fp.Stage++
				if fp.Stage < 2 {
					fp.Watered = false // ready for another cozy watering splash!
				}
				// Joyful little sparkle when a crop grows or blooms!
				for k := 0; k < 6; k++ {
					ang := e.randF() * 6.28
					e.particles = append(e.particles, psParticle{
						kind:   1,
						wx:     fp.WX + (e.randF()-0.5)*5,
						wy:     fp.WY + (e.randF()-0.5)*4,
						wz:     4 + e.randF()*4,
						vx:     float32(math.Cos(float64(ang))) * 10,
						vy:     float32(math.Sin(float64(ang))) * 6,
						vz:     14 + e.randF()*6,
						maxAge: 0.55,
						col:    psRGB{255, 232, 118},
					})
				}
			}
		}
	}

	// Advance trash can lid bounce & cooldowns
	for _, tc := range e.trashCans {
		if tc.LidOpenTTL > 0 {
			tc.LidOpenTTL -= dt
			if tc.LidOpenTTL < 0 {
				tc.LidOpenTTL = 0
			}
		}
		if tc.Cooldown > 0 {
			tc.Cooldown -= dt
			if tc.Cooldown < 0 {
				tc.Cooldown = 0
			}
		}
	}

	if e.playerBubTTL > 0 {
		e.playerBubTTL -= dt
		if e.playerBubTTL <= 0 {
			e.playerBubble = ""
		}
	}

	// 2. Smooth 60fps spring camera following player
	wantCamX := e.playerX - float32(psViewW)/2
	wantCamY := e.playerY - float32(psViewH)/2
	e.camX += (wantCamX - e.camX) * min(1, dt*8.5)
	e.camY += (wantCamY - e.camY) * min(1, dt*8.5)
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
		if (p.kind == "pierres" || p.kind == "farmhouse" || p.kind == "blacksmith") && e.randF() < dt*3.8 {
			ox, oy, oz := float32(14), float32(2), float32(38)
			if p.kind == "farmhouse" {
				ox, oy, oz = 17, 2, 41
			} else if p.kind == "blacksmith" {
				ox, oy, oz = 0, 1, 37
			}
			e.particles = append(e.particles, psParticle{
				kind:   2,
				wx:     p.wx + ox + (e.randF()-0.5)*2,
				wy:     p.wy + oy,
				wz:     oz,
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

	// 5. Update NPCs strolling peacefully & auto-speaking when player walks near (AI or handcrafted lines!)
	for _, n := range e.npcs {
		if n.bubbleTTL > 0 {
			n.bubbleTTL -= dt
			if n.bubbleTTL <= 0 {
				n.bubble = ""
			}
		}
		if n.aiCooldown > 0 {
			n.aiCooldown -= dt
			if n.aiCooldown < 0 {
				n.aiCooldown = 0
			}
		}
		pd := float32(math.Hypot(float64(e.playerX-n.wx), float64(e.playerY-n.wy)))
		if pd < 46 && n.bubble == "" && n.aiCooldown <= 0 && !n.aiPending {
			// Turn warmly toward the player when greeting!
			n.facing = float32(math.Atan2(float64(e.playerY-n.wy), float64(e.playerX-n.wx)))
			n.pauseTimer = max(n.pauseTimer, 2.2)
			if e.aiNPCEnabled {
				n.aiPending = true
				n.aiCooldown = 22.0
				n.bubble = "…"
				n.bubbleTTL = 3.0
				e.pendingAITriggers = append(e.pendingAITriggers, psAITrigger{
					NPCID:        n.id,
					Name:         n.name,
					Role:         n.role,
					Persona:      n.persona,
					Weather:      e.weatherDisplayLabel(),
					Landmark:     e.nearLandmark,
					PlayerAction: e.lastPlayerAction,
				})
			} else {
				n.aiCooldown = 14.0
				n.bubble = e.nextLocalNPCLine(n)
				n.bubbleTTL = 4.6
			}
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

	// 5b. Smoothly interpolate remote LAN colleagues
	for _, rp := range e.remotePlayers {
		dx := rp.TargetX - rp.X
		dy := rp.TargetY - rp.Y
		rp.X += dx * min(1, dt*10.0)
		rp.Y += dy * min(1, dt*10.0)
		if rp.Moving || (dx*dx+dy*dy) > 1.5 {
			rp.WalkBob += dt * 11.0
		} else {
			rp.WalkBob = 0
		}
		if rp.BubbleTTL > 0 {
			rp.BubbleTTL -= dt
			if rp.BubbleTTL <= 0 {
				rp.Bubble = ""
			}
		}
	}

	// 5c. Advance A2A Courier Runner Cats carrying glowing envelopes across Pelican Town!
	keptC := e.couriers[:0]
	for _, c := range e.couriers {
		if c.incoming {
			// Home in dynamically on the player's current position
			c.toX, c.toY = e.playerX+14, e.playerY+4
		}
		dx := c.toX - c.wx
		dy := c.toY - c.wy
		dist := float32(math.Hypot(float64(dx), float64(dy)))
		c.phase += dt * 15.0
		if dist < 10 {
			// Delivery arrival burst!
			for i := 0; i < 8; i++ {
				ang := e.randF() * 6.28
				e.particles = append(e.particles, psParticle{
					kind:   0,
					wx:     c.wx,
					wy:     c.wy,
					wz:     10 + e.randF()*6,
					vx:     float32(math.Cos(float64(ang))) * 16,
					vy:     float32(math.Sin(float64(ang))) * 10,
					vz:     -2.5,
					maxAge: 2.8,
					phase:  e.randF() * 6.28,
				})
			}
			if c.incoming {
				msg := "📨 收到 " + c.peerName + " 的来信"
				if c.subject != "" {
					msg += "：" + c.subject
				}
				e.playerBubble = msg
				e.playerBubTTL = 5.0
			} else {
				e.playerBubble = "📨 橘团信使已跨桥送往 " + c.peerName + "！"
				e.playerBubTTL = 3.8
			}
			continue
		}
		stepDist := min(dist, c.speed*dt)
		c.wx += (dx / dist) * stepDist
		c.wy += (dy / dist) * stepDist
		if e.randF() < dt*14 {
			e.particles = append(e.particles, psParticle{
				kind:   1,
				wx:     c.wx,
				wy:     c.wy,
				wz:     4,
				vx:     (e.randF() - 0.5) * 6,
				vy:     (e.randF() - 0.5) * 4,
				vz:     10,
				maxAge: 0.45,
				col:    psRGB{255, 224, 118},
			})
		}
		keptC = append(keptC, c)
	}
	e.couriers = keptC

	// 5d. Advance Brookside Focus Fishing timer & bobber ripples
	if e.fishing.active {
		if keyX != 0 || keyY != 0 {
			// Manual WASD cancels fishing gently
			e.fishing.active = false
			e.fishing.walkingToSpot = false
		} else if e.fishing.walkingToSpot {
			d := float32(math.Hypot(float64(e.playerX-e.fishing.spotX), float64(e.playerY-e.fishing.spotY)))
			if d < 10 || !e.hasTarget {
				e.fishing.walkingToSpot = false
				e.hasTarget = false
				e.playerFacing = 0 // face east over Pelican River!
				e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, maxAge: 1.8, maxR: 14})
				e.playerBubble = "🎣 下竿啦，听着溪水声专注一会～"
				e.playerBubTTL = 3.2
			}
		} else {
			e.fishing.remainSec -= dt
			e.fishing.rippleTimer -= dt
			if e.fishing.rippleTimer <= 0 {
				e.fishing.rippleTimer = 1.6 + e.randF()*1.4
				e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, maxAge: 1.5, maxR: 11})
			}
			if e.fishing.remainSec <= 0 {
				e.fishing.remainSec = 0
				e.fishing.active = false
				e.fishing.completedOnce = true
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
		case 2: // chimney smoke
			pt.wx += pt.vx * dt
			pt.wy += pt.vy * dt
			pt.wz += pt.vz * dt
		case 3: // sparkling watering-can droplet
			pt.wx += pt.vx * dt
			pt.wy += pt.vy * dt
			pt.wz += pt.vz * dt
			pt.vz -= 22 * dt
			if pt.wz < 0 {
				pt.wz = 0
				pt.vz = 0
			}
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
	// Cap particle/ripple pools so rapid clicking never degrades 60fps or spikes memory.
	if len(e.particles) > 260 {
		e.particles = e.particles[len(e.particles)-260:]
	}
	if len(e.ripples) > 32 {
		e.ripples = e.ripples[len(e.ripples)-32:]
	}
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
	if math.IsNaN(float64(e.camX)) || math.IsInf(float64(e.camX), 0) || e.camX < 0 {
		e.camX = 0
	}
	if math.IsNaN(float64(e.camY)) || math.IsInf(float64(e.camY), 0) || e.camY < 0 {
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

func (e *psEngine) nextLocalNPCLine(n *psNPC) string {
	if len(n.localLines) == 0 {
		return n.greeting
	}
	line := n.localLines[psMod(n.localLineIdx, len(n.localLines))]
	n.localLineIdx++
	return line
}

var psTrashSurprises = []string{
	"居然翻出半块还温热的蜂蜜烤面包！",
	"翻到一颗亮晶晶的河畔玻璃弹珠～",
	"盖子咣当弹开了——里面只有一只发呆的小蜗牛",
	"翻到皮埃尔藏起来的防风草种子纸袋！",
	"翻到一枚复古黄铜纽扣，擦擦还能反光呢",
	"翻到格斯写坏的今日特供南瓜汤菜单草稿～",
	"翻到一片夹在旧报纸里的干枯樱花书签！",
}

func (e *psEngine) rummageTrash(idx int) string {
	if idx < 0 || idx >= len(e.trashCans) {
		return ""
	}
	tc := e.trashCans[idx]
	tc.LidOpenTTL = 3.2
	tc.Cooldown = 2.0
	e.playerFacing = float32(math.Atan2(float64(tc.WY-e.playerY), float64(tc.WX-e.playerX)))

	// Playful pop confetti & shiny glint particles!
	for i := 0; i < 10; i++ {
		ang := e.randF() * 6.28
		col := psRGB{248, 214, 108}
		if i%3 == 1 {
			col = psRGB{216, 224, 232}
		} else if i%3 == 2 {
			col = psRGB{246, 168, 186}
		}
		e.particles = append(e.particles, psParticle{
			kind:   1,
			wx:     tc.WX + (e.randF()-0.5)*4,
			wy:     tc.WY + (e.randF()-0.5)*3,
			wz:     12 + e.randF()*3,
			vx:     float32(math.Cos(float64(ang))) * (10 + e.randF()*10),
			vy:     float32(math.Sin(float64(ang))) * (6 + e.randF()*6),
			vz:     16 + e.randF()*10,
			maxAge: 0.65 + e.randF()*0.25,
			col:    col,
		})
	}
	find := psTrashSurprises[int(e.rng%uint64(len(psTrashSurprises)))]
	e.randF()
	e.playerBubble = "🗑️ " + find
	e.playerBubTTL = 4.2
	e.lastPlayerAction = "刚刚在" + tc.Name + "翻垃圾桶，" + find

	// Nearby villagers notice you rummaging the trash and tease you!
	for _, n := range e.npcs {
		d := float32(math.Hypot(float64(n.wx-tc.WX), float64(n.wy-tc.WY)))
		if d < 92 && !n.aiPending {
			n.facing = float32(math.Atan2(float64(e.playerY-n.wy), float64(e.playerX-n.wx)))
			n.pauseTimer = max(n.pauseTimer, 2.6)
			if e.aiNPCEnabled {
				n.aiPending = true
				n.aiCooldown = 18.0
				n.bubble = "…"
				n.bubbleTTL = 3.0
				e.pendingAITriggers = append(e.pendingAITriggers, psAITrigger{
					NPCID:        n.id,
					Name:         n.name,
					Role:         n.role,
					Persona:      n.persona,
					Weather:      e.weatherDisplayLabel(),
					Landmark:     e.nearLandmark,
					PlayerAction: "我当着你的面正在翻" + tc.Name + "，还翻出了：" + find,
				})
			} else {
				n.bubble = "哎呀，你怎么在翻垃圾桶呀？哈哈哈～"
				n.bubbleTTL = 4.4
			}
			break
		}
	}
	return find
}

func (e *psEngine) rummageNearestTrash() (string, bool) {
	if len(e.trashCans) == 0 {
		return "", false
	}
	bestIdx := 0
	bestDist := float32(1e9)
	for i, tc := range e.trashCans {
		d := float32(math.Hypot(float64(e.playerX-tc.WX), float64(e.playerY-tc.WY)))
		if d < bestDist {
			bestDist = d
			bestIdx = i
		}
	}
	tc := e.trashCans[bestIdx]
	if bestDist < 28 {
		find := e.rummageTrash(bestIdx)
		return tc.Name + "：" + find, true
	}
	// Walk neatly to the front of the trash can and rummage on arrival!
	e.targetX = tc.WX
	e.targetY = tc.WY + 12
	if !e.canWalk(e.targetX, e.targetY) {
		e.targetX = tc.WX - 12
		e.targetY = tc.WY
	}
	e.hasTarget = true
	e.targetRingAge = 0.9
	e.pendingActionKind = "trash"
	e.pendingActionIdx = bestIdx
	e.playerBubble = "去翻翻" + tc.Name + "～"
	e.playerBubTTL = 2.6
	return tc.Name, true
}

func (e *psEngine) interactFarmPlot(idx int, forceWater bool) string {
	if idx < 0 || idx >= len(e.farmPlots) {
		return ""
	}
	fp := &e.farmPlots[idx]
	e.playerFacing = float32(math.Atan2(float64(fp.WY-e.playerY), float64(fp.WX-e.playerX)))

	// Case 1: Empty tilled soil -> plant selected crop or flower bouquet!
	if fp.CropIdx < 0 {
		if forceWater {
			// Even watering an empty bed splashes water nicely!
			fp.Watered = true
			e.wateringTTL = 1.05
			e.wateringX, e.wateringY = fp.WX, fp.WY
			e.playerBubble = "💧 把土浇得湿润润的，随时可以种菜啦～"
			e.playerBubTTL = 3.0
			e.lastPlayerAction = "在阳光农场给土地浇水"
			return "湿润空地"
		}
		cropIdx := psMod(e.selectedCrop, len(psCropCatalog))
		def := psCropCatalog[cropIdx]
		fp.CropIdx = cropIdx
		fp.Stage = 0
		fp.Watered = e.rainIntensity > 0.35
		fp.GrowTimer = 3.5
		for k := 0; k < 6; k++ {
			ang := e.randF() * 6.28
			e.particles = append(e.particles, psParticle{
				kind:   1,
				wx:     fp.WX + (e.randF()-0.5)*5,
				wy:     fp.WY + (e.randF()-0.5)*4,
				wz:     2,
				vx:     float32(math.Cos(float64(ang))) * 9,
				vy:     float32(math.Sin(float64(ang))) * 6,
				vz:     11 + e.randF()*5,
				maxAge: 0.45,
				col:    psRGB{156, 108, 68},
			})
		}
		e.playerBubble = def.Icon + " 种下了一株「" + def.Name + "」！"
		e.playerBubTTL = 3.4
		e.lastPlayerAction = "在阳光农场种下了" + def.Name
		return "种下" + def.Name
	}

	def := psCropCatalog[psMod(fp.CropIdx, len(psCropCatalog))]

	// Case 2: Growing crop (stage 0 or 1) -> splash with sky-blue watering can & nurture!
	if fp.Stage < 2 || forceWater {
		e.wateringTTL = 1.15
		e.wateringX, e.wateringY = fp.WX, fp.WY
		alreadyWatered := fp.Watered
		fp.Watered = true
		if fp.Stage < 2 {
			if alreadyWatered {
				// Gentle extra splash blooms it right away for satisfying instant feedback!
				fp.GrowTimer = 0.35
			} else {
				fp.GrowTimer = 2.6
			}
		}
		for k := 0; k < 10; k++ {
			ang := e.randF() * 6.28
			e.particles = append(e.particles, psParticle{
				kind:   3,
				wx:     fp.WX + (e.randF()-0.5)*7,
				wy:     fp.WY + (e.randF()-0.5)*5,
				wz:     8 + e.randF()*4,
				vx:     float32(math.Cos(float64(ang))) * 7,
				vy:     float32(math.Sin(float64(ang))) * 5,
				vz:     -12 - e.randF()*6,
				maxAge: 0.48,
				col:    psRGB{122, 222, 255},
			})
		}
		e.playerBubble = "💧 给「" + def.Name + "」浇了清凉的井水～"
		e.playerBubTTL = 3.2
		e.lastPlayerAction = "在阳光农场给" + def.Name + "浇水"
		return "浇水" + def.Name
	}

	// Case 3: Mature vegetable or blooming bouquet (stage 2) -> cozy zero-stat harvest!
	fp.CropIdx = -1
	fp.Stage = 0
	fp.Watered = false
	fp.GrowTimer = 0
	for k := 0; k < 12; k++ {
		ang := e.randF() * 6.28
		kind := uint8(1)
		col := psRGB{255, 224, 96}
		if def.IsFlower {
			kind = 0 // fluttering petals for flower bouquets!
		} else if k%2 == 1 {
			col = psRGB{144, 218, 108}
		}
		e.particles = append(e.particles, psParticle{
			kind:   kind,
			wx:     fp.WX + (e.randF()-0.5)*6,
			wy:     fp.WY + (e.randF()-0.5)*4,
			wz:     6 + e.randF()*6,
			vx:     float32(math.Cos(float64(ang))) * 14,
			vy:     float32(math.Sin(float64(ang))) * 9,
			vz:     12 + e.randF()*6,
			maxAge: 0.75 + e.randF()*0.4,
			phase:  e.randF() * 6.28,
			col:    col,
		})
	}
	if def.IsFlower {
		e.playerBubble = def.Icon + " 摘了一捧清香的「" + def.Name + "」！"
	} else {
		e.playerBubble = def.Icon + " 收获了水灵灵的「" + def.Name + "」！"
	}
	e.playerBubTTL = 4.0
	e.lastPlayerAction = "在阳光农场收获了" + def.Name
	return "收获" + def.Name
}

func (e *psEngine) plantNearestPlot() (string, bool) {
	bestIdx := -1
	bestDist := float32(1e9)
	// Prefer empty plots first; if all full, pick a mature plot to harvest!
	for i, fp := range e.farmPlots {
		if fp.CropIdx < 0 {
			d := float32(math.Hypot(float64(e.playerX-fp.WX), float64(e.playerY-fp.WY)))
			if d < bestDist {
				bestDist = d
				bestIdx = i
			}
		}
	}
	if bestIdx < 0 {
		for i, fp := range e.farmPlots {
			if fp.Stage == 2 {
				d := float32(math.Hypot(float64(e.playerX-fp.WX), float64(e.playerY-fp.WY)))
				if d < bestDist {
					bestDist = d
					bestIdx = i
				}
			}
		}
	}
	if bestIdx < 0 && len(e.farmPlots) > 0 {
		bestIdx = 0
		bestDist = float32(math.Hypot(float64(e.playerX-e.farmPlots[0].WX), float64(e.playerY-e.farmPlots[0].WY)))
	}
	if bestIdx < 0 {
		return "", false
	}
	fp := e.farmPlots[bestIdx]
	if bestDist < 28 {
		return e.interactFarmPlot(bestIdx, false), true
	}
	e.targetX = fp.WX
	e.targetY = fp.WY + 10
	e.hasTarget = true
	e.targetRingAge = 0.9
	e.pendingActionKind = "farm_plot"
	e.pendingActionIdx = bestIdx
	def := psCropCatalog[psMod(e.selectedCrop, len(psCropCatalog))]
	e.playerBubble = "去阳光农场种「" + def.Name + "」～"
	e.playerBubTTL = 2.6
	return def.Name, true
}

func (e *psEngine) waterNearestPlot() (string, bool) {
	bestIdx := -1
	bestDist := float32(1e9)
	// Prefer unwatered growing crops first, then any growing crop, then any planted crop!
	for pass := 0; pass < 3 && bestIdx < 0; pass++ {
		for i, fp := range e.farmPlots {
			match := false
			switch pass {
			case 0:
				match = fp.CropIdx >= 0 && fp.Stage < 2 && !fp.Watered
			case 1:
				match = fp.CropIdx >= 0 && fp.Stage < 2
			case 2:
				match = fp.CropIdx >= 0
			}
			if !match {
				continue
			}
			d := float32(math.Hypot(float64(e.playerX-fp.WX), float64(e.playerY-fp.WY)))
			if d < bestDist {
				bestDist = d
				bestIdx = i
			}
		}
	}
	if bestIdx < 0 && len(e.farmPlots) > 0 {
		bestIdx = 0
		bestDist = float32(math.Hypot(float64(e.playerX-e.farmPlots[0].WX), float64(e.playerY-e.farmPlots[0].WY)))
	}
	if bestIdx < 0 {
		return "", false
	}
	fp := e.farmPlots[bestIdx]
	if bestDist < 28 {
		return e.interactFarmPlot(bestIdx, true), true
	}
	e.targetX = fp.WX
	e.targetY = fp.WY + 10
	e.hasTarget = true
	e.targetRingAge = 0.9
	e.pendingActionKind = "water_plot"
	e.pendingActionIdx = bestIdx
	e.playerBubble = "提着小蓝水壶去浇地～"
	e.playerBubTTL = 2.6
	return "前往浇水", true
}

// clickWorld handles a user click at logical pixel (sx, sy) on the 480x270 view.
// Clicking a trash can rummages it; clicking a farm plot plants/waters/harvests;
// clicking the stream skips a pebble; clicking land walks there!
func (e *psEngine) clickWorld(sx, sy float32) {
	wx := e.camX + sx
	wy := e.camY + sy
	if wx < 12 || wx >= psWorldW-12 || wy < 12 || wy >= psWorldH-12 {
		return
	}
	// 1. Check click on any interactive metal Trash Can!
	for i, tc := range e.trashCans {
		if math.Abs(float64(wx-tc.WX)) <= 10 && wy >= tc.WY-16 && wy <= tc.WY+8 {
			if float32(math.Hypot(float64(e.playerX-tc.WX), float64(e.playerY-tc.WY))) < 32 {
				e.rummageTrash(i)
				return
			}
			e.targetX = tc.WX
			e.targetY = tc.WY + 12
			if !e.canWalk(e.targetX, e.targetY) {
				e.targetX = tc.WX - 12
				e.targetY = tc.WY
			}
			e.hasTarget = true
			e.targetRingAge = 0.85
			e.pendingActionKind = "trash"
			e.pendingActionIdx = i
			return
		}
	}
	// 2. Check click on any Sunshine Farm tilled soil plot!
	for i, fp := range e.farmPlots {
		if math.Abs(float64(wx-fp.WX)) <= 9 && math.Abs(float64(wy-fp.WY)) <= 9 {
			if float32(math.Hypot(float64(e.playerX-fp.WX), float64(e.playerY-fp.WY))) < 34 {
				e.interactFarmPlot(i, false)
				return
			}
			e.targetX = fp.WX
			e.targetY = fp.WY + 10
			e.hasTarget = true
			e.targetRingAge = 0.85
			e.pendingActionKind = "farm_plot"
			e.pendingActionIdx = i
			return
		}
	}
	// 3. Check click on Pelican River -> skip pebble!
	ix, iy := int(wx), int(wy)
	if e.mask[iy*psWorldW+ix] == psMaskWater {
		e.ripples = append(e.ripples, psWaterRipple{wx: wx, wy: wy, maxAge: 1.9, maxR: 18})
		e.ripples = append(e.ripples, psWaterRipple{wx: wx + 3, wy: wy - 2, age: -0.22, maxAge: 1.7, maxR: 13})
		e.playerBubble = "噗通～水波好清澈！"
		e.playerBubTTL = 3.2
		e.lastPlayerAction = "在鹈鹕河边打水漂"
		return
	}
	e.pendingActionKind = ""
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

// ==================== PURE-GO 480x270 60FPS PIXEL RENDERER ====================

// render draws a full 480x270 frame into e.fb using the shared depth buffer and O(1) lightmap.
func (e *psEngine) render() {
	e.clampCamera()
	camX := max(0, min(psWorldW-psViewW, int(e.camX+0.5)))
	camY := max(0, min(psWorldH-psViewH, int(e.camY+0.5)))
	pix := e.fb.Pix
	depth := e.depth
	lightMap := e.lightMap

	// Smooth continuous automatic atmosphere tint & warm lamp glow intensity
	tintR, tintG, tintB, lampBoost := e.atmosphereColors()

	// 1. Blit prebaked terrain + animated 5-layer stream flow + stepped cloud shadows + O(1) warm lights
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
			if e.mask[wIdx] == psMaskWater {
				wd := e.waterD[wIdx]
				flowY := wy - int(e.simTime*12.0)
				if wd >= 2 && (flowY%7 == 0) {
					seg := (wx + (flowY/7)*11) / 5
					if psHash2(seg, flowY/7)%100 < 24 {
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

			// Warm streetlamp / shop window glow using O(1) prebaked lightmap + V = m / (1 + 0.68m)
			if lm := lightMap[wIdx]; lm > 4 {
				m := float32(lm) * 0.01 * lampBoost
				if m > 0.04 {
					v := m / (1.0 + 0.68*m)
					bayer := float32(psBayer4x4[wy&3][wx&3]) / 16.0
					if v*1.15 > bayer*0.45 {
						r += v * 112
						g += v * 78
						b += v * 22
					}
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

	// 1b. Paint Sunshine Farm's 16 rich furrowed tilled soil plots directly on the ground plane!
	e.renderFarmSoilPlots(camX, camY, tintR, tintG, tintB)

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
			warmM := float32(lightMap[wy*psWorldW+wx]) * 0.01 * lampBoost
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

	// 6. Render Sprite-Stacked Voxel Props (Buildings, Bridge, Sakura, Pines, Lamps, Windsock, Farm Well, Scarecrow)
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

	// 6b. Render Exquisite Voxel Crops & Flower Bouquets on Sunshine Farm + 4 Interactive Metal Trash Cans!
	for _, fp := range e.farmPlots {
		if fp.CropIdx < 0 || fp.CropIdx >= len(e.cropModels) {
			continue
		}
		st := fp.Stage
		if st < 0 {
			st = 0
		} else if st > 2 {
			st = 2
		}
		m := e.cropModels[fp.CropIdx][st]
		if m == nil {
			continue
		}
		if int(fp.WX)+14 < camX || int(fp.WX)-14 > camX+psViewW || int(fp.WY)+14 < camY || int(fp.WY)-24 > camY+psViewH {
			continue
		}
		wvx, _, _ := e.windAt(fp.WX, fp.WY)
		sway := wvx * 0.28
		if psCropCatalog[fp.CropIdx].IsFlower {
			sway *= 1.45 // flower bouquets sway gracefully in the breeze!
		}
		e.renderVoxelModel(camX, camY, fp.WX, fp.WY, 0, m, 0, sway, 0, tintR, tintG, tintB)
	}
	for _, tc := range e.trashCans {
		if int(tc.WX)+12 < camX || int(tc.WX)-12 > camX+psViewW || int(tc.WY)+12 < camY || int(tc.WY)-24 > camY+psViewH {
			continue
		}
		e.drawGroundShadow(camX, camY, tc.WX+1, tc.WY+1, 5.2, 3.2)
		m := e.trashClosedModel
		if tc.LidOpenTTL > 0 {
			m = e.trashOpenModel
		}
		e.renderVoxelModel(camX, camY, tc.WX, tc.WY, 0, m, 0, 0, 0, tintR, tintG, tintB)
	}

	// 7. Render Articulated Stardew-Grade Outlined NPCs, Remote Colleagues & A2A Courier Cat
	for _, n := range e.npcs {
		if n.role == "cat" {
			bob := float32(math.Abs(math.Sin(float64(n.walkPhase)))) * 1.4
			e.renderOutlinedVoxelModel(camX, camY, n.wx, n.wy, bob, e.catModel, n.facing-math.Pi*0.5, tintR, tintG, tintB)
			continue
		}
		e.renderCharacter(camX, camY, n.wx, n.wy, e.charModels[psMod(n.outfit, len(e.charModels))], n.facing, n.walkPhase, n.pauseTimer <= 0, false, tintR, tintG, tintB)
	}
	for _, rp := range e.remotePlayers {
		e.drawGroundShadow(camX, camY, rp.X+1, rp.Y+1, 6.2, 3.6)
		e.renderCharacter(camX, camY, rp.X, rp.Y, e.charModels[psMod(rp.Outfit, len(e.charModels))], rp.Facing, rp.WalkBob, rp.Moving, false, tintR, tintG, tintB)
		if rp.Fishing {
			e.renderFishingRodAndBobber(camX, camY, rp.X, rp.Y, streamCenterX(rp.Y)-2, rp.Y)
		}
	}
	for _, c := range e.couriers {
		e.drawGroundShadow(camX, camY, c.wx+1, c.wy+1, 5.2, 3.0)
		bob := float32(math.Abs(math.Sin(float64(c.phase)))) * 2.4
		ang := float32(math.Atan2(float64(c.toY-c.wy), float64(c.toX-c.wx)))
		e.renderOutlinedVoxelModel(camX, camY, c.wx, c.wy, bob, e.catModel, ang-math.Pi*0.5, tintR, tintG, tintB)
		e.renderFloatingEnvelope(camX, camY, c.wx, c.wy, 13+bob)
	}

	// 8. Render Playable Strolling Character (YOU!) + Subtle Protagonist Marker + Fishing Rod / Watering Can
	playerMoving := (e.playerVX*e.playerVX + e.playerVY*e.playerVY) > 4
	e.renderCharacter(camX, camY, e.playerX, e.playerY, e.charModels[psMod(e.playerOutfit, len(e.charModels))], e.playerFacing, e.playerBob, playerMoving, true, tintR, tintG, tintB)
	if e.fishing.active && !e.fishing.walkingToSpot {
		e.renderFishingRodAndBobber(camX, camY, e.playerX, e.playerY, e.fishing.bobberX, e.fishing.bobberY)
	}
	if e.wateringTTL > 0 {
		e.renderWateringCan(camX, camY, e.playerX, e.playerY, e.wateringX, e.wateringY)
	}

	// 9. Render Depth-Sorted Particles (Sakura Petals with Cloud-Shadow Shift, Footstep/Confetti Specks, Chimney Smoke, Water Droplets)
	// Strictly written at physical depth = wy*cosE + wz*sinE with ZERO positive depth bias!
	for _, pt := range e.particles {
		sx := int(pt.wx) - camX
		sy := int(pt.wy-pt.wz) - camY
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
		case 1, 3: // Footstep dust / confetti / sparkling water droplet
			col = pt.col
		case 2: // Chimney smoke puff
			fade := 1.0 - pt.age/pt.maxAge
			o := pIdx * 4
			col = psMixRGB(psRGB{pix[o], pix[o+1], pix[o+2]}, pt.col, fade*0.65)
		}
		o := pIdx * 4
		pix[o+0] = psClampU8(float32(col.R) * tintR)
		pix[o+1] = psClampU8(float32(col.G) * tintG)
		pix[o+2] = psClampU8(float32(col.B) * tintB)
		pix[o+3] = 255
		if pt.kind == 0 || pt.kind == 2 {
			o2 := o + 4
			pix[o2+0] = pix[o+0]
			pix[o2+1] = pix[o+1]
			pix[o2+2] = pix[o+2]
			pix[o2+3] = 255
		}
	}

	// 10. Delicate diagonal pixel raindrops during automatic Sakura Rain!
	if e.rainIntensity > 0.05 {
		e.renderRainStreaks()
	}
}

func (e *psEngine) renderFarmSoilPlots(camX, camY int, tintR, tintG, tintB float32) {
	pix := e.fb.Pix
	for _, fp := range e.farmPlots {
		cx := int(fp.WX+0.5) - camX
		cy := int(fp.WY+0.5) - camY
		if cx < -10 || cx > psViewW+10 || cy < -10 || cy > psViewH+10 {
			continue
		}
		// Rich furrowed tilled soil (dry warm loam vs glossy watered dark espresso!)
		soilA, soilB, rim := psRGB{164, 108, 62}, psRGB{134, 84, 48}, psRGB{94, 58, 36}
		if fp.Watered {
			soilA, soilB, rim = psRGB{96, 62, 42}, psRGB{72, 46, 32}, psRGB{52, 34, 24}
		}
		for dy := -6; dy <= 6; dy++ {
			sy := cy + dy
			if sy < 0 || sy >= psViewH {
				continue
			}
			for dx := -7; dx <= 7; dx++ {
				sx := cx + dx
				if sx < 0 || sx >= psViewW {
					continue
				}
				// Rounded organic garden bed corners
				if (dx == -7 || dx == 7) && (dy == -6 || dy == 6) {
					continue
				}
				c := soilA
				if dx == -7 || dx == 7 || dy == -6 || dy == 6 {
					c = rim
				} else if dy%3 == 0 {
					c = soilB // neat horizontal hand-hoed soil furrows
				} else if fp.Watered && (dx+dy)%5 == 0 {
					c = psRGB{122, 92, 74} // subtle damp glint
				}
				o := (sy*psViewW + sx) * 4
				pix[o+0] = psClampU8(float32(c.R) * tintR)
				pix[o+1] = psClampU8(float32(c.G) * tintG)
				pix[o+2] = psClampU8(float32(c.B) * tintB)
				pix[o+3] = 255
			}
		}
	}
}

func (e *psEngine) renderWateringCan(camX, camY int, px, py, tx, ty float32) {
	pix := e.fb.Pix
	depth := e.depth
	dirX := float32(1)
	if tx < px {
		dirX = -1
	}
	cx := int(px+dirX*6.5+0.5) - camX
	cy := int(py-8.0+0.5) - camY
	d := (py+2)*psCosE + 10*psSinE
	put := func(dx, dy int, r, g, b uint8) {
		sx, sy := cx+dx, cy+dy
		if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
			return
		}
		pIdx := sy*psViewW + sx
		if d < depth[pIdx] {
			return
		}
		depth[pIdx] = d
		o := pIdx * 4
		pix[o+0], pix[o+1], pix[o+2], pix[o+3] = r, g, b, 255
	}
	// Cute sky-blue enameled watering can with brass spout!
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			if dy == -2 || dy == 2 || dx == -2 || dx == 2 {
				put(dx, dy, 40, 74, 108)
			} else if dy == -1 {
				put(dx, dy, 132, 206, 248)
			} else {
				put(dx, dy, 74, 158, 218)
			}
		}
	}
	sDir := int(dirX)
	put(sDir*3, 0, 74, 158, 218)
	put(sDir*4, 1, 226, 196, 102) // brass rose nozzle
	put(sDir*4, 2, 144, 228, 255) // water stream glint
	put(-sDir*3, -1, 40, 74, 108) // curved handle
}

func (e *psEngine) renderRainStreaks() {
	pix := e.fb.Pix
	alpha := e.rainIntensity * 0.48
	for _, rd := range e.rainDrops {
		steps := int(rd.length)
		for i := 0; i < steps; i++ {
			sx := int(rd.sx + float32(i)*0.24)
			sy := int(rd.sy + float32(i))
			if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
				continue
			}
			o := (sy*psViewW + sx) * 4
			pix[o+0] = psClampU8(float32(pix[o+0])*(1-alpha) + 204*alpha)
			pix[o+1] = psClampU8(float32(pix[o+1])*(1-alpha) + 228*alpha)
			pix[o+2] = psClampU8(float32(pix[o+2])*(1-alpha) + 246*alpha)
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
		sy := int(pwY-vz+0.5) - camY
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

		// Directional shading: keep handcrafted Stardew building pixel art crisp while giving foliage full volumetric depth
		r, g, b := float32(v.col.R), float32(v.col.G), float32(v.col.B)
		if v.mat != 2 { // mat=2 is emissive warm shop window / tavern sign / forge coals
			shade := float32(1.0)
			if v.mat == 3 {
				if v.dx < 0 || v.dy < 0 {
					shade += 0.08
				} else if v.dx > 0 && v.dy > 0 {
					shade -= 0.11
				}
				if v.dz > 12 {
					shade += 0.04
				}
			} else {
				if v.dx < 0 || v.dy < 0 {
					shade += 0.03
				} else if v.dx > 0 && v.dy > 0 {
					shade -= 0.04
				}
			}
			if inCloud {
				shade *= 0.82
				b *= 1.07
			}
			r *= shade * tintR
			g *= shade * tintG
			b *= shade * tintB
		} else {
			if e.timeMode == "sunset" || e.timeMode == "twilight" {
				r = min(255, r*1.10)
				g = min(255, g*1.05)
			}
		}

		o := pIdx * 4
		pix[o+0] = psClampU8(r)
		pix[o+1] = psClampU8(g)
		pix[o+2] = psClampU8(b)
		pix[o+3] = 255

		// Fill 1px sub-pixel vertical seam ONLY against deeper background (d - 0.85 < d(z-1))
		// so vertical building walls stay 100% razor-sharp pixel art with zero downward smear!
		if sy+1 < psViewH {
			pIdx2 := (sy+1)*psViewW + sx
			if d-0.85 > depth[pIdx2] {
				depth[pIdx2] = d - 0.85
				o2 := pIdx2 * 4
				pix[o2+0] = uint8(float32(pix[o+0]) * 0.92)
				pix[o2+1] = uint8(float32(pix[o+1]) * 0.92)
				pix[o2+2] = uint8(float32(pix[o+2]) * 0.94)
				pix[o2+3] = 255
			}
		}
	}
}

// ==================== MULTIPLAYER, A2A COURIER & FOCUS FISHING ====================

func (e *psEngine) syncRemotePlayers(wires []psPlayerWire, selfID string) {
	existing := make(map[string]*psRemotePlayer, len(e.remotePlayers))
	for _, rp := range e.remotePlayers {
		existing[rp.ID] = rp
	}
	next := make([]*psRemotePlayer, 0, len(wires))
	for _, w := range wires {
		if w.ID == "" || w.ID == selfID {
			continue
		}
		rp, ok := existing[w.ID]
		if !ok {
			rp = &psRemotePlayer{
				ID: w.ID,
				X:  w.X,
				Y:  w.Y,
			}
		}
		rp.Name = w.Name
		rp.Outfit = w.Outfit
		rp.Status = w.Status
		rp.TargetX = w.X
		rp.TargetY = w.Y
		rp.Facing = w.Facing
		rp.Moving = w.Moving
		rp.Fishing = w.Fishing
		if w.Bubble != "" && (w.BubbleSeq != rp.BubbleSeq || w.Bubble != rp.Bubble) {
			rp.Bubble = w.Bubble
			rp.BubbleSeq = w.BubbleSeq
			rp.BubbleTTL = 4.5
		}
		next = append(next, rp)
	}
	e.remotePlayers = next
}

func (e *psEngine) applyRemoteEvent(ev psNetEvent) {
	switch ev.Kind {
	case "ripple":
		e.ripples = append(e.ripples, psWaterRipple{wx: ev.X, wy: ev.Y, maxAge: 1.9, maxR: 18})
		e.ripples = append(e.ripples, psWaterRipple{wx: ev.X + 3, wy: ev.Y - 2, age: -0.2, maxAge: 1.6, maxR: 13})
	case "wave":
		for i := 0; i < 8; i++ {
			ang := e.randF() * 6.28
			e.particles = append(e.particles, psParticle{
				kind:   0,
				wx:     ev.X + float32(math.Cos(float64(ang)))*6,
				wy:     ev.Y + float32(math.Sin(float64(ang)))*4,
				wz:     12 + e.randF()*8,
				vx:     float32(math.Cos(float64(ang)))*14 + 8*e.windStrength(),
				vy:     float32(math.Sin(float64(ang))) * 8,
				vz:     -2.8 - e.randF()*2,
				maxAge: 3.6 + e.randF()*2,
				phase:  e.randF() * 6.28,
			})
		}
	}
}

// spawnA2ACourier dispatches a sprinting Orange Courier Cat carrying a glowing
// golden pixel envelope across Pelican Town whenever a real A2A message flows!
func (e *psEngine) spawnA2ACourier(peerName, subject string, incoming bool) {
	if strings.TrimSpace(peerName) == "" {
		peerName = "局域网伙伴"
	}
	if rs := []rune(subject); len(rs) > 18 {
		subject = string(rs[:18]) + "…"
	}
	var startX, startY, toX, toY float32
	if incoming {
		// Sprint in from the eastern river wooden bridge toward the player!
		startX = streamCenterX(318) + 28
		startY = 318
		toX = e.playerX + 14
		toY = e.playerY + 4
	} else {
		// Sprint out from player toward the eastern river wooden bridge!
		startX = e.playerX + 8
		startY = e.playerY + 2
		toX = streamCenterX(318) + 34
		toY = 318
	}
	e.couriers = append(e.couriers, &psCourier{
		wx:       startX,
		wy:       startY,
		toX:      toX,
		toY:      toY,
		speed:    96.0,
		incoming: incoming,
		peerName: peerName,
		subject:  subject,
	})
	if len(e.couriers) > 4 {
		e.couriers = e.couriers[len(e.couriers)-4:]
	}
}

// startFishing walks the player to Pelican River's sunny fishing bank and starts
// a cozy focus-timer fishing session.
func (e *psEngine) startFishing(durationSec int) {
	if durationSec < 5 {
		durationSec = 10
	}
	spotY := float32(348)
	spotX := streamCenterX(spotY) - streamHalfWidth(spotY) - 10
	bobX := streamCenterX(spotY) - 2
	e.fishing.active = true
	e.fishing.walkingToSpot = true
	e.fishing.totalSec = float32(durationSec)
	e.fishing.remainSec = float32(durationSec)
	e.fishing.spotX = spotX
	e.fishing.spotY = spotY
	e.fishing.bobberX = bobX
	e.fishing.bobberY = spotY
	e.fishing.rippleTimer = 0.8
	e.fishing.completedOnce = false
	e.targetX = spotX
	e.targetY = spotY
	e.hasTarget = true
	e.targetRingAge = 0.9
	e.playerBubble = "去鹈鹕河边支起鱼竿发会呆～"
	e.playerBubTTL = 3.0
}

var psQuirkyCatches = []string{
	"🐟 阳光金鳟鱼",
	"🐠 鹈鹕锦鲤",
	"🐚 彩虹溪贝壳",
	"🦀 害羞小溪蟹",
	"⭐ 河底星露石",
	"🕰️ 复古黄铜怀表",
	"🍀 玻璃瓶四叶草",
}

func (e *psEngine) reelInFishing(bottle *psDriftBottle) string {
	e.fishing.active = false
	e.fishing.walkingToSpot = false
	e.fishing.completedOnce = false
	e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, maxAge: 2.0, maxR: 22})
	if bottle != nil {
		return e.receiveFishedBottle(*bottle)
	}
	catch := psQuirkyCatches[int(e.rng%uint64(len(psQuirkyCatches)))]
	e.randF()
	e.fishing.lastCatch = catch
	e.fishing.catches = append([]string{catch}, e.fishing.catches...)
	if len(e.fishing.catches) > 12 {
		e.fishing.catches = e.fishing.catches[:12]
	}
	e.playerBubble = "🎣 钓到了「" + catch + "」！"
	e.playerBubTTL = 4.6
	return catch
}

func (e *psEngine) receiveFishedBottle(b psDriftBottle) string {
	entry := fmt.Sprintf("🍾 %s的漂流瓶：%s", b.Author, b.Text)
	e.fishing.lastCatch = entry
	e.fishing.catches = append([]string{entry}, e.fishing.catches...)
	if len(e.fishing.catches) > 12 {
		e.fishing.catches = e.fishing.catches[:12]
	}
	e.playerBubble = entry
	e.playerBubTTL = 5.5
	return entry
}

// renderFloatingEnvelope paints a crisp 7x5 glowing golden pixel letter with a
// crimson wax seal above a sprinting A2A Courier Cat into the shared depth buffer.
func (e *psEngine) renderFloatingEnvelope(camX, camY int, wx, wy, wz float32) {
	pix := e.fb.Pix
	depth := e.depth
	cx := int(wx+0.5) - camX
	cy := int(wy-wz+0.5) - camY
	d := wy*psCosE + wz*psSinE
	for dz := -2; dz <= 2; dz++ {
		sy := cy - dz
		if sy < 0 || sy >= psViewH {
			continue
		}
		for dx := -3; dx <= 3; dx++ {
			sx := cx + dx
			if sx < 0 || sx >= psViewW {
				continue
			}
			pIdx := sy*psViewW + sx
			if d < depth[pIdx] {
				continue
			}
			depth[pIdx] = d
			var r, g, b uint8 = 255, 244, 206 // warm cream parchment
			if dx == -3 || dx == 3 || dz == -2 || dz == 2 {
				r, g, b = 186, 126, 54 // golden border
			} else if dx == 0 && dz == 0 {
				r, g, b = 228, 62, 54 // crimson wax seal!
			} else if (dz == 1 && (dx == -2 || dx == 2)) || (dz == 0 && (dx == -1 || dx == 1)) {
				r, g, b = 224, 174, 96 // envelope flap crease
			}
			o := pIdx * 4
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = r, g, b, 255
		}
	}
}

// renderFishingRodAndBobber paints a pixel bamboo fishing rod, taut curved line,
// and bobbing red-and-white float on Pelican River into the shared depth buffer.
func (e *psEngine) renderFishingRodAndBobber(camX, camY int, px, py, bx, by float32) {
	pix := e.fb.Pix
	depth := e.depth
	put := func(wx, wy, wz float32, r, g, b uint8) {
		sx := int(wx+0.5) - camX
		sy := int(wy-wz+0.5) - camY
		if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
			return
		}
		d := wy*psCosE + wz*psSinE
		pIdx := sy*psViewW + sx
		if d < depth[pIdx] {
			return
		}
		depth[pIdx] = d
		o := pIdx * 4
		pix[o+0], pix[o+1], pix[o+2], pix[o+3] = r, g, b, 255
	}
	// Bamboo fishing rod arching out toward river (12px long, z = 8 -> 16)
	tipX := px + 14
	tipY := py
	tipZ := float32(16) + float32(math.Sin(float64(e.simTime)*2.4))*0.5
	for i := 0; i <= 14; i++ {
		t := float32(i) / 14.0
		rx := px + 2 + (tipX-px-2)*t
		rz := 8 + (tipZ-8)*t - t*t*1.2
		put(rx, py, rz, 168, 114, 58)
	}
	// Bobbing red-and-white float in Pelican River!
	bobZ := float32(1.0) + float32(math.Sin(float64(e.simTime)*4.2))*0.7
	// Delicate silver fishing line from rod tip down to bobber
	for i := 1; i < 16; i++ {
		t := float32(i) / 16.0
		lx := tipX + (bx-tipX)*t
		ly := tipY + (by-tipY)*t
		lz := tipZ*(1-t) + bobZ*t - float32(math.Sin(float64(t)*math.Pi))*2.2
		put(lx, ly, lz, 236, 244, 248)
	}
	put(bx, by, bobZ+1.2, 232, 62, 54)   // crimson bobber top
	put(bx+1, by, bobZ+1.2, 232, 62, 54) // 2px wide crisp float
	put(bx, by, bobZ, 252, 250, 244)     // ivory float base
	put(bx+1, by, bobZ, 252, 250, 244)
}

// ==================== OUTLINED ARTICULATED CHARACTER RENDERER ====================

func (e *psEngine) nextCharStamp() uint16 {
	e.charStamp++
	if e.charStamp == 0 {
		clear(e.charMask)
		e.charStamp = 1
	}
	return e.charStamp
}

// snapCardinalDir snaps a radian facing angle into 4 razor-sharp pixel-art
// directions (0=South/Front, 1=East/Right, 2=North/Back, 3=West/Left) so side-
// walking characters never turn into thin diagonal slivers!
func snapCardinalDir(facing float32) int {
	a := math.Mod(float64(facing)+math.Pi*4, math.Pi*2)
	switch {
	case a >= math.Pi*0.25 && a < math.Pi*0.75:
		return 0 // South (facing camera)
	case a >= math.Pi*0.75 && a < math.Pi*1.25:
		return 3 // West (facing left)
	case a >= math.Pi*1.25 && a < math.Pi*1.75:
		return 2 // North (facing away)
	default:
		return 1 // East (facing right)
	}
}

func (e *psEngine) renderCharacter(camX, camY int, wx, wy float32, m *psCharModel, facing, walkPhase float32, moving, isProtagonist bool, tintR, tintG, tintB float32) {
	if m == nil {
		return
	}
	// Frustum quick-cull
	baseSX := int(wx) - camX
	baseSY := int(wy) - camY
	if baseSX < -20 || baseSX > psViewW+20 || baseSY < -10 || baseSY > psViewH+45 {
		return
	}

	pix := e.fb.Pix
	depth := e.depth
	mask := e.charMask
	dir := snapCardinalDir(facing)
	inCloud := e.cloudShadow(wx, wy) > 0.45

	var bob, stride float32
	if moving {
		bob = float32(math.Abs(math.Sin(float64(walkPhase)))) * 1.6
		stride = float32(math.Sin(float64(walkPhase))) * 1.6
	}

	stamp := e.nextCharStamp()
	minX, minY := psViewW, psViewH
	maxX, maxY := -1, -1
	baseDepth := wy*psCosE + 2.0*psSinE

	for _, v := range m.voxels {
		vx := float32(v.dx)
		vy := float32(v.dy)
		vz := float32(v.dz) + bob

		// Articulated leg/arm swing while strolling!
		switch v.part {
		case psPartLegL:
			vy += stride
			if stride > 0 {
				vz += stride * 0.4
			}
		case psPartLegR:
			vy -= stride
			if stride < 0 {
				vz += (-stride) * 0.4
			}
		case psPartArmL:
			vy -= stride * 0.9
		case psPartArmR:
			vy += stride * 0.9
		}

		// Crisp 4-way cardinal transform (no blurry diagonal holes!)
		switch dir {
		case 1: // East (+X): +Y front -> +X right, slightly wider profile
			vx, vy = vy*1.15, -vx*0.85
		case 2: // North (back): flip X & Y
			vx, vy = -vx, -vy
		case 3: // West (-X): +Y front -> -X left
			vx, vy = -vy*1.15, vx*0.85
		}

		pwX := wx + vx
		pwY := wy + vy
		sx := int(pwX+0.5) - camX
		sy := int(pwY-vz+0.5) - camY
		if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
			continue
		}
		d := pwY*psCosE + vz*psSinE
		pIdx := sy*psViewW + sx
		if d < depth[pIdx] {
			continue
		}
		depth[pIdx] = d
		mask[pIdx] = stamp
		if sx < minX {
			minX = sx
		}
		if sx > maxX {
			maxX = sx
		}
		if sy < minY {
			minY = sy
		}
		if sy > maxY {
			maxY = sy
		}

		r, g, b := float32(v.col.R), float32(v.col.G), float32(v.col.B)
		shade := float32(1.0)
		if v.dx < 0 {
			shade += 0.04
		} else if v.dx > 0 {
			shade -= 0.04
		}
		if inCloud {
			shade *= 0.85
			b *= 1.06
		}
		o := pIdx * 4
		pix[o+0] = psClampU8(r * shade * tintR)
		pix[o+1] = psClampU8(g * shade * tintG)
		pix[o+2] = psClampU8(b * shade * tintB)
		pix[o+3] = 255
	}

	// Crisp 1px warm dark-espresso ink silhouette outline — makes every character POP!
	if maxX >= minX {
		e.applyCharInkOutline(minX, minY, maxX, maxY, stamp, baseDepth)
	}

	// Subtle protagonist floating golden chevron right above your hat so YOU are unmistakable!
	if isProtagonist {
		e.renderProtagonistChevron(camX, camY, wx, wy, float32(m.maxZ)+5.5+float32(math.Sin(float64(e.simTime)*4.5))*1.2)
	}
}

func (e *psEngine) renderOutlinedVoxelModel(camX, camY int, wx, wy, wz float32, m *psVoxelModel, rotRad, tintR, tintG, tintB float32) {
	if m == nil {
		return
	}
	pix := e.fb.Pix
	depth := e.depth
	mask := e.charMask
	cosR := float32(math.Cos(float64(rotRad)))
	sinR := float32(math.Sin(float64(rotRad)))
	inCloud := e.cloudShadow(wx, wy) > 0.45

	stamp := e.nextCharStamp()
	minX, minY := psViewW, psViewH
	maxX, maxY := -1, -1
	baseDepth := wy*psCosE + (wz+2)*psSinE

	for _, v := range m.voxels {
		vx := float32(v.dx)*cosR - float32(v.dy)*sinR
		vy := float32(v.dx)*sinR + float32(v.dy)*cosR
		vz := wz + float32(v.dz)
		pwX := wx + vx
		pwY := wy + vy
		sx := int(pwX+0.5) - camX
		sy := int(pwY-vz+0.5) - camY
		if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
			continue
		}
		d := pwY*psCosE + vz*psSinE
		pIdx := sy*psViewW + sx
		if d < depth[pIdx] {
			continue
		}
		depth[pIdx] = d
		mask[pIdx] = stamp
		if sx < minX {
			minX = sx
		}
		if sx > maxX {
			maxX = sx
		}
		if sy < minY {
			minY = sy
		}
		if sy > maxY {
			maxY = sy
		}
		r, g, b := float32(v.col.R), float32(v.col.G), float32(v.col.B)
		if inCloud {
			r *= 0.85
			g *= 0.85
			b *= 0.92
		}
		o := pIdx * 4
		pix[o+0] = psClampU8(r * tintR)
		pix[o+1] = psClampU8(g * tintG)
		pix[o+2] = psClampU8(b * tintB)
		pix[o+3] = 255
	}
	if maxX >= minX {
		e.applyCharInkOutline(minX, minY, maxX, maxY, stamp, baseDepth)
	}
}

func (e *psEngine) applyCharInkOutline(minX, minY, maxX, maxY int, stamp uint16, baseDepth float32) {
	pix := e.fb.Pix
	depth := e.depth
	mask := e.charMask
	x0 := max(0, minX-1)
	x1 := min(psViewW-1, maxX+1)
	y0 := max(0, minY-1)
	y1 := min(psViewH-1, maxY+1)
	for sy := y0; sy <= y1; sy++ {
		row := sy * psViewW
		for sx := x0; sx <= x1; sx++ {
			pIdx := row + sx
			if mask[pIdx] == stamp {
				continue
			}
			touch := (sx > 0 && mask[pIdx-1] == stamp) ||
				(sx+1 < psViewW && mask[pIdx+1] == stamp) ||
				(sy > 0 && mask[pIdx-psViewW] == stamp) ||
				(sy+1 < psViewH && mask[pIdx+psViewW] == stamp)
			if !touch {
				continue
			}
			// Only outline over background/ground deeper than the character's plane (never over foreground roofs!)
			if baseDepth+6.0 < depth[pIdx] {
				continue
			}
			o := pIdx * 4
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = 42, 30, 30, 255 // crisp warm espresso-ink outline
		}
	}
}

func (e *psEngine) renderProtagonistChevron(camX, camY int, wx, wy, wz float32) {
	pix := e.fb.Pix
	cx := int(wx+0.5) - camX
	cy := int(wy-wz+0.5) - camY
	// Tiny crisp 5x3 golden downward pointer with dark outline
	pts := [][3]int{
		// dark rim
		{-3, -2, 0}, {-2, -2, 0}, {-1, -2, 0}, {0, -2, 0}, {1, -2, 0}, {2, -2, 0}, {3, -2, 0},
		{-3, -1, 0}, {3, -1, 0},
		{-2, 0, 0}, {2, 0, 0},
		{-1, 1, 0}, {1, 1, 0},
		{0, 2, 0},
		// bright golden fill
		{-2, -1, 1}, {-1, -1, 1}, {0, -1, 1}, {1, -1, 1}, {2, -1, 1},
		{-1, 0, 1}, {0, 0, 1}, {1, 0, 1},
		{0, 1, 1},
	}
	for _, pt := range pts {
		sx, sy := cx+pt[0], cy+pt[1]
		if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
			continue
		}
		o := (sy*psViewW + sx) * 4
		if pt[2] == 0 {
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = 44, 30, 24, 255
		} else {
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = 255, 224, 96, 255
		}
	}
}
