package shell

import (
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
)

// ==================== PIXEL STROLL ENGINE (960x540 2X-HD PURE-GO 60FPS) ====================
//
// High-resolution 2D pure-Go pixel renderer replicating Stardew Valley's
// Pelican Town + Far-Left Sunshine Farm at 960x540 (2x resolution, 4x pixel
// density) and 60fps:
//   1. 2x-upscaled surface-culled Sprite Stacking voxel architecture (Farmhouse,
//      Greenhouse, Red Barn, Chicken Coop, Harvey's Clinic, Pierre's Store,
//      Stardrop Saloon, Jodi/Haley Willow Lane cottages, Sewer Grate, 1 River
//      Road, Mayor's Manor + Pickup Truck, Pam's Silver Trailer, Blue Market,
//      Clint's Blacksmith, Museum & Library, 3 Bridges, Fountain, Lamps, Trash
//      Cans, 7 Crops & Flower Bouquets, 10 Q-Version Farm Animals, and
//      stripe-free 1:1 cardinal-rotated outlined characters).
//   2. 20-minute realistic day-night cycle (1200s): distinct Morning (dew-peach),
//      Noon (vivid midday), Sunset (amber-apricot), and Deep Starry Night (deep
//      indigo moonlight + glowing cobalt river + warm golden circular streetlamp
//      & cottage window light pools + drifting fireflies), plus smooth automatic
//      weather transitions (Sunny / Spring Breeze / Sakura Rain).
//   3. Zero-stat cozy gameplay: 24 crop plots on the Far-Left Farm, Q-version
//      cats/dogs/pigs/sheep/chicks + swimming ducks in the Farm Duck Pond,
//      4 interactive metal trash cans, active Fishing (bite -> reel!) at both
//      Farm Duck Pond and Pelican River, AI Villager dialogue, and LAN rooms.

const (
	psViewW  = 960
	psViewH  = 540
	psWorldW = 2400
	psWorldH = 1240

	psCosE = 0.61566 // cos(52 deg)
	psSinE = 0.78801 // sin(52 deg)

	psDayCycleSeconds = 1200.0 // 20 real minutes = 1 full day in Breeze Town
)

// Fast 1024-entry sine lookup table for zero-overhead 60fps wave/cloud/wind math.
const psSinLUTSize = 1024

var psSinLUT [psSinLUTSize]float32

func init() {
	for i := 0; i < psSinLUTSize; i++ {
		psSinLUT[i] = float32(math.Sin(float64(i) * (2.0 * math.Pi / psSinLUTSize)))
	}
}

func psFastSin(rad float32) float32 {
	idx := int(rad*(psSinLUTSize/(2.0*math.Pi))) & (psSinLUTSize - 1)
	return psSinLUT[idx]
}

func psFastCos(rad float32) float32 {
	idx := (int(rad*(psSinLUTSize/(2.0*math.Pi))) + psSinLUTSize/4) & (psSinLUTSize - 1)
	return psSinLUT[idx]
}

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
	height     uint8 // 8..13 px crisp 2x blades
	clumpShade int8  // -18..+18 grouped in 8x8 world cells
	phase      uint8 // 0..255
	flower     uint8 // 0=none, 1=cream, 2=sky, 3=buttercup
}

type psVoxel struct {
	dx, dy, dz int16
	col        psRGB
	mat        uint8 // 0=matte, 1=roof/satin, 2=glass/glow, 3=foliage, 4=wood
}

type psVoxelModel struct {
	voxels []psVoxel
	minZ   int16
	maxZ   int16
	radX   int
	radY   int
}

type psProp struct {
	kind      string
	name      string
	wx, wy    float32
	model     *psVoxelModel
	swayAmp   float32
	swayPhase float32
	swayX     float32
	swayY     float32
	swayVX    float32
	swayVY    float32
	lightR    float32
	lightStr  float32
	lightZ    float32
}

type psLightSource struct {
	wx, wy, wz float32
	radius     float32
	strength   float32
}

type psParticle struct {
	kind        uint8 // 0=sakura petal, 1=dust/confetti/heart speck, 2=chimney smoke, 3=water droplet
	wx, wy, wz  float32
	vx, vy, vz  float32
	age, maxAge float32
	phase       float32
	col         psRGB
}

type psRainDrop struct {
	sx, sy float32
	speed  float32
	length float32
}

type psFirefly struct {
	wx, wy float32
	wz     float32
	phase  float32
	speed  float32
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

type psFarmAnimal struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"` // cat_orange | cat_calico | cat_black | dog_shiba | dog_corgi | dog_samoyed | pig | sheep | chick | duck
	Name        string  `json:"name"`
	WX          float32 `json:"wx"`
	WY          float32 `json:"wy"`
	HomeX       float32 `json:"home_x"`
	HomeY       float32 `json:"home_y"`
	TargetX     float32 `json:"-"`
	TargetY     float32 `json:"-"`
	Facing      float32 `json:"-"`
	WalkPhase   float32 `json:"-"`
	PauseTimer  float32 `json:"-"`
	RippleTimer float32 `json:"-"`
	InPond      bool    `json:"in_pond"`
	Bubble      string  `json:"-"`
	BubbleTTL   float32 `json:"-"`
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
	role         string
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
	freeMode      bool    // true = active interactive bite fishing; false = focus-timer fishing
	biting        bool    // true = fish is nibbling right now!
	biteWait      float32 // seconds until next bite
	biteTTL       float32 // remaining seconds before bite slips away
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
	lightMap []uint8   // psWorldW * psWorldH prebaked warm light pool (0..255 = m*100) for O(1) 60fps lookup

	// Spatial buckets of grass blades indexed by row band (24px tall bands) for fast frustum culling.
	grassBands [][]psGrassBlade
	totalGrass int

	props         []*psProp
	lights        []psLightSource
	landmarks     []psLandmark
	npcs          []*psNPC
	animals       []*psFarmAnimal
	remotePlayers []*psRemotePlayer
	couriers      []*psCourier
	fishing       psFishingState
	particles     []psParticle
	ripples       []psWaterRipple
	fireflies     []psFirefly

	// Zero-stat cozy farm, animals & trash-can interactions
	farmPlots         []psFarmPlot
	trashCans         []*psTrashCan
	selectedCrop      int
	selectedAnimal    int
	wateringTTL       float32
	wateringX         float32
	wateringY         float32
	pendingActionKind string // "" | "farm_plot" | "water_plot" | "trash" | "pet_animal"
	pendingActionIdx  int

	// AI Villager auto-dialogue hooks
	aiNPCEnabled      bool
	lastPlayerAction  string
	pendingAITriggers []psAITrigger

	// High-res 2x voxel models reused across entities
	charModels       [6]*psCharModel
	catModel         *psVoxelModel
	animalModels     map[string]*psVoxelModel
	cropModels       [7][3]*psVoxelModel
	trashClosedModel *psVoxelModel
	trashOpenModel   *psVoxelModel
	charMask         []uint16 // reusable per-frame stamp buffer for crisp 1px ink outlines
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

	// Automatic 20-minute day-night cycle & weather simulation
	dayPhase      float32 // 0..1 continuous loop (0.0=06:00 Morning, 0.25=12:00 Noon, 0.50=18:00 Sunset, 0.75=00:00 Night)
	weatherMode   string  // "sunny" | "breeze" | "rain"
	weatherTimer  float32
	rainIntensity float32 // 0..1 smooth fade
	rainWaterCD   float32
	rainDrops     []psRainDrop
	timeMode      string // derived label ("morning"|"noon"|"sunset"|"night")
	windMode      string // derived label ("gentle"|"breeze")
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
		grassBands:   make([][]psGrassBlade, (psWorldH+23)/24),
		animalModels: map[string]*psVoxelModel{},
		playerX:      1088, // Pelican Town Square Red-Brick Medallion!
		playerY:      620,
		playerFacing: math.Pi * 0.5,
		aiNPCEnabled: true,
		dayPhase:     0.12, // ~08:50 Crisp Morning light on startup -> Noon -> Sunset -> Starry Night (20min/day)
		weatherMode:  "sunny",
		weatherTimer: 48.0,
		timeMode:     "morning",
		windMode:     "gentle",
		rng:          0x51a7c0ffee123456,
	}
	e.buildModels()
	e.buildWorld()
	e.bakeLightMap()
	e.populateGrass()
	e.populateNPCs()
	e.populateStarterAnimals()
	e.seedInitialPetals()
	e.seedRainDrops()
	e.seedFireflies()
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

// ==================== PELICAN RIVER, FARM DUCK POND & BRIDGES (2X WORLD) ====================

// streamCenterX returns the meandering X coordinate of Pelican River (Image 1 right side!).
func streamCenterX(wy float32) float32 {
	base := float32(1908.0) - wy*0.03
	return base + 44.0*float32(math.Sin(float64(wy)*0.0085+0.4)) + 22.0*float32(math.Sin(float64(wy)*0.019))
}

func streamHalfWidth(wy float32) float32 {
	return 52.0 + 10.0*float32(math.Sin(float64(wy)*0.012+1.1))
}

// southRiverDist returns distance from Pelican Town's southern river (Image 1 bottom!).
func southRiverDist(wx, wy float32) (float32, bool) {
	if wx < 740 || wx > streamCenterX(wy)+42 {
		return 999, false
	}
	ry := float32(1146.0) + 22.0*float32(math.Sin(float64(wx)*0.009+0.4))
	d := float32(math.Abs(float64(wy - ry)))
	return d, d < 46
}

// farmPondRel returns normalized distance [0..1+] from the Far-Left Farm Duck Pond center (Image 2!).
func farmPondRel(wx, wy float32) float32 {
	dx := (wx - 236.0) / 118.0
	dy := (wy - 932.0) / 82.0
	ang := math.Atan2(float64(dy), float64(dx))
	wob := 1.0 + 0.08*float32(math.Sin(ang*3.0+0.6)) + 0.05*float32(math.Cos(ang*5.0))
	return float32(math.Hypot(float64(dx), float64(dy))) / wob
}

func isFarmPond(wx, wy float32) bool {
	return farmPondRel(wx, wy) < 1.0
}

// isBridgeFootprint returns true on Pelican Town's 3 bridges (North, East-South, and South).
func isBridgeFootprint(wx, wy float32) bool {
	cx1 := streamCenterX(468)
	if wy >= 440 && wy <= 496 && wx >= cx1-68 && wx <= cx1+68 {
		return true
	}
	cx2 := streamCenterX(956)
	if wy >= 928 && wy <= 984 && wx >= cx2-68 && wx <= cx2+68 {
		return true
	}
	// Southern stone bridge leading south from Mayor's Manor (Image 1 bottom center)
	if wx >= 1460 && wx <= 1524 && wy >= 1090 && wy <= 1205 {
		return true
	}
	return false
}

func (e *psEngine) buildWorld() {
	// 1. Paint 2400x1240 High-Res World:
	//    - Far Left (x = 0..760): Sunshine Farm (wooden plank walkways, crop yard,
	//      Duck Pond, Barn & Coop livestock meadow!) — Ref Image 2
	//    - Center & East (x = 760..2400): Authentic Pelican Town (north cliff terrace,
	//      Town Square + Red-Brick Medallion, Willow Lane, Sewer Grate, 1 River Road,
	//      Mayor's Manor, Pam's Trailer, Pelican River + 3 Bridges, Joja Market,
	//      Clint's Blacksmith & Museum/Library!) — Ref Image 1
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
			pondRel := farmPondRel(fx, fy)
			inPond := pondRel < 1.0
			inWater := distEast < shw || inSouth || inPond
			inBridge := isBridgeFootprint(fx, fy)

			edgeWobX := 4.4*psFastSin(fy*0.055+0.5) + 2.2*psFastCos(fy*0.115)
			edgeWobY := 4.2*psFastSin(fx*0.045+1.2) + 2.2*psFastCos(fx*0.105)

			// North cliff terrace wall separating upper Park/Fountain from Pelican Town Square
			cliffY := float32(288.0) + 5.0*psFastSin(fx*0.014)
			onStairLeft := fx >= 962 && fx <= 1018 && fy >= cliffY-24 && fy <= cliffY+44
			onStairRight := fx >= 1344 && fx <= 1400 && fy >= cliffY-24 && fy <= cliffY+44
			onCliffWall := fx >= 752 && fx < scx-shw-36 && fy >= cliffY-12 && fy <= cliffY+28 && !onStairLeft && !onStairRight

			// Farm wooden plank walkways (Image 2 warm slatted cedar paths!)
			onFarmNorthDeck := fx >= 96 && fx <= 640 && fy >= 306 && fy <= 368
			onFarmWestWalk := fx >= 96 && fx <= 136 && fy >= 312 && fy <= 824
			onFarmMidWalk := fx >= 416 && fx <= 474 && fy >= 312 && fy <= 686
			onFarmPondDeck := fx >= 202 && fx <= 272 && fy >= 798 && fy <= 854
			onFarmPlanks := onFarmNorthDeck || onFarmWestWalk || onFarmMidWalk || onFarmPondDeck

			// Farm dirt yards (crop field apron, animal pasture apron, east exit avenue to town!)
			inFarmCropYard := fx >= 112 && fx <= 424 && fy >= 390 && fy <= 632
			inFarmPastureDirt := fx >= 456 && fx <= 724 && fy >= 780 && fy <= 896
			onFarmToTownRoad := fx >= 460 && fx <= 956 && fy >= 532 && fy <= 596

			// Authentic Pelican Town Cobblestone Plaza & Lanes (Image 1!)
			inTownSquare := fx >= 942 && fx <= 1244 && fy >= 492 && fy <= 796
			inStoreForecourt := fx >= 1068 && fx <= 1432 && fy >= 456 && fy <= 516
			inWillowCobble := (fx >= 840 && fx <= 1128 && fy >= 936 && fy <= 988) ||
				(fx >= 1044 && fx <= 1104 && fy >= 790 && fy <= 986)
			inSquareToManorCobble := fx >= 1094 && fx <= 1474 && fy >= 764 && fy <= 812
			inSouthBridgeCobble := fx >= 1464 && fx <= 1520 && fy >= 1090 && fy <= 1205
			inCobble := inTownSquare || inStoreForecourt || inWillowCobble || inSquareToManorCobble || inSouthBridgeCobble || onStairLeft || onStairRight

			// Stardew golden-ochre sandy footpaths (Image 1 exact street topology!)
			onSaloonYard := fx >= 1242 && fx <= 1438 && fy >= 664 && fy <= 768
			onRiverRoadNorth := fx >= 1434 && fx <= 1980 && fy >= 456 && fy <= 516+edgeWobY*0.4
			onRiverRoadEast := fx >= 1456 && fx <= 1554 && fy >= 500 && fy <= 1106
			onTrailerPath := fx >= 1542 && fx <= 1838 && fy >= 624 && fy <= 696+edgeWobY*0.5
			onManorYard := fx >= 1480 && fx <= 1744 && fy >= 826 && fy <= 966
			onSewerLane := fx >= 1136 && fx <= 1226 && fy >= 962 && fy <= 1066
			onSouthEastBridgePath := fx >= 1520 && fx <= 2254 && float32(math.Abs(float64(fy-956))) < 26+edgeWobY*0.5
			// East bank paths: Joja Market forecourt, Blacksmith yard, Museum forecourt
			eastLaneX := float32(2042.0) + 18.0*psFastSin(fy*0.012)
			onEastRiverRoad := fy >= 332 && fy <= 976 && float32(math.Abs(float64(fx-eastLaneX))) < 28+edgeWobX*0.4
			onJojaYard := fx >= 2016 && fx <= 2288 && fy >= 332 && fy <= 416
			onBlacksmithYard := fx >= 2036 && fx <= 2236 && fy >= 776 && fy <= 852
			onMuseumYard := fx >= 2144 && fx <= 2324 && fy >= 956 && fy <= 1020
			onUpperParkPath := (fy >= 152 && fy <= 204 && fx >= 940 && fx <= 1416) ||
				(fx >= 962 && fx <= 1018 && fy >= 176 && fy <= 290) ||
				(fx >= 1344 && fx <= 1400 && fy >= 176 && fy <= 290)

			onDirtPath := !inCobble && !onFarmPlanks && (inFarmCropYard || inFarmPastureDirt || onFarmToTownRoad ||
				onSaloonYard || onRiverRoadNorth || onRiverRoadEast || onTrailerPath || onManorYard || onSewerLane ||
				onSouthEastBridgePath || onEastRiverRoad || onJojaYard || onBlacksmithYard || onMuseumYard || onUpperParkPath)

			clump := psHash2F(x/9, y/9)
			micro := psHash2F(x/2, y/2)
			fine := psHash2F(x, y)
			var col psRGB

			if inWater {
				e.mask[idx] = psMaskWater
				var rel float32
				if inPond {
					rel = pondRel
				} else {
					rel = distStream / shw
				}
				if rel > 1 {
					rel = 1
				}
				switch {
				case rel < 0.30:
					e.waterD[idx] = 5
					col = psRGB{24, 88, 138}
				case rel < 0.54:
					e.waterD[idx] = 4
					col = psRGB{36, 118, 170}
				case rel < 0.75:
					e.waterD[idx] = 3
					col = psRGB{54, 150, 198}
				case rel < 0.90:
					e.waterD[idx] = 2
					col = psRGB{88, 184, 208}
				default:
					e.waterD[idx] = 1
					col = psRGB{144, 196, 188}
				}
				pebH := psHash2F(x/3, y/3)
				if pebH > 0.80 && e.waterD[idx] <= 3 {
					col = psMixRGB(col, psRGB{178, 208, 204}, 0.28)
				} else if pebH < 0.14 && e.waterD[idx] <= 4 {
					col = psMixRGB(col, psRGB{16, 58, 94}, 0.26)
				}
				if inBridge || onFarmPondDeck {
					e.mask[idx] = psMaskPath
					if onFarmPondDeck && !inBridge {
						// Crisp cedar fishing jetty deck over north edge of Farm Duck Pond!
						col = psRGB{184, 132, 78}
						if y%7 == 0 || x == 202 || x == 272 || y == 854 {
							col = psRGB{118, 78, 44}
						} else if (x+y)%5 == 0 {
							col = psRGB{166, 114, 66}
						}
					}
				}
			} else if onCliffWall {
				// Crisp 2x terraced Stardew ochre rock cliff wall
				e.mask[idx] = psMaskSolid
				relY := fy - (cliffY - 12)
				rockH := psHash2F(x/10, y/7)
				if relY < 6 {
					col = psRGB{74, 130, 50}
				} else if relY > 34 {
					col = psRGB{72, 50, 32}
				} else {
					col = psMixRGB(psRGB{152, 106, 56}, psRGB{108, 70, 38}, rockH)
					if (x%13 == 0) || (int(relY)%9 == 0) {
						col = psMixRGB(col, psRGB{66, 42, 26}, 0.45)
					}
				}
			} else if (distStream < shw+10.0 || (pondRel >= 1.0 && pondRel < 1.09)) && !inBridge && !onFarmPondDeck {
				// Pebble & sunlit golden sand shoreline (strict zero grass in water!)
				e.mask[idx] = psMaskPath
				pebH := psHash2F(x/4, y/4)
				if pebH > 0.64 {
					col = psRGB{214, 176, 110}
				} else if pebH > 0.32 {
					col = psRGB{180, 148, 100}
				} else {
					col = psRGB{134, 130, 104}
				}
			} else if onFarmPlanks {
				// Image 2 warm Stardew cedar plank farm walkways!
				e.mask[idx] = psMaskPath
				col = psMixRGB(psRGB{196, 142, 82}, psRGB{174, 122, 68}, micro)
				if y%8 == 0 || (x+(y/8)*13)%24 == 0 {
					col = psRGB{122, 80, 44} // plank seam
				} else if fine > 0.84 {
					col = psMixRGB(col, psRGB{218, 168, 104}, 0.35)
				}
			} else if inCobble {
				e.mask[idx] = psMaskPath
				// Iconic Pelican Town Square Red-Brick Circular Medallion at (1088, 646)
				dxM, dyM := fx-1088, fy-646
				distM := float32(math.Hypot(float64(dxM), float64(dyM)))
				if distM < 44 {
					if distM > 39.5 || (distM > 21.0 && distM < 24.5) || distM < 7.0 {
						col = psRGB{120, 60, 52}
					} else {
						col = psMixRGB(psRGB{188, 102, 84}, psRGB{156, 80, 66}, micro)
					}
				} else if onStairLeft || onStairRight {
					if y%8 == 0 {
						col = psRGB{116, 102, 86}
					} else {
						col = psMixRGB(psRGB{198, 182, 158}, psRGB{174, 158, 136}, micro)
					}
				} else {
					// High-res 2x Pelican Town warm grey-taupe flagstones
					bx := x / 14
					by := y / 10
					ox := (x + (by&1)*7) % 14
					oy := y % 10
					stoneH := psHash2F(bx+(by&1)*13, by)
					if ox == 0 || oy == 0 {
						col = psRGB{130, 114, 98}
					} else if ox == 1 || oy == 1 {
						col = psMixRGB(psRGB{206, 190, 166}, psRGB{186, 170, 148}, stoneH) // crisp 2x stone top-left bevel!
					} else {
						col = psMixRGB(psRGB{184, 166, 142}, psRGB{162, 146, 126}, stoneH)
					}
				}
			} else if onDirtPath {
				// Iconic Stardew warm golden-ochre sunlit footpaths
				e.mask[idx] = psMaskPath
				col = psMixRGB(psRGB{232, 182, 92}, psRGB{208, 156, 74}, clump*0.65+micro*0.35)
				if fine > 0.90 {
					col = psMixRGB(col, psRGB{248, 210, 130}, 0.45)
				} else if fine < 0.07 {
					col = psMixRGB(col, psRGB{164, 114, 54}, 0.40)
				}
			} else {
				// Lush emerald meadow soil under our 85,000+ blade living grass sea!
				e.mask[idx] = psMaskGrass
				col = psMixRGB(psRGB{38, 106, 52}, psRGB{68, 150, 58}, clump*0.75+micro*0.25)
			}

			off := idx * 4
			e.terrain[off+0] = col.R
			e.terrain[off+1] = col.G
			e.terrain[off+2] = col.B
			e.terrain[off+3] = 255
		}
	}

	// 2. Build 2x-HD Surface-Culled Voxel Architecture & Props!
	up := upscaleVoxelModel2x
	pierresModel := up(buildPierresStoreModel())
	clinicModel := up(buildStardewCottageModel(
		psRGB{216, 98, 62}, psRGB{176, 68, 44},
		psRGB{246, 244, 236}, psRGB{226, 224, 214},
		psRGB{94, 72, 58}, psRGB{64, 142, 148},
		22, 10, 15, true, false,
	))
	saloonModel := up(buildSaloonModel())
	riverRoadModel := up(buildRiverRoadHouseModel())
	farmhouseModel := up(buildFarmhouseModel())
	greenhouseModel := up(buildGreenhouseModel())
	barnModel := up(buildBarnModel())
	coopModel := up(buildCoopModel())
	jodiHouse := up(buildStardewCottageModel(
		psRGB{88, 106, 138}, psRGB{64, 80, 108},
		psRGB{122, 162, 198}, psRGB{102, 142, 178},
		psRGB{72, 64, 86}, psRGB{122, 74, 52},
		24, 10, 14, false, true,
	))
	haleyHouse := up(buildStardewCottageModel(
		psRGB{214, 104, 118}, psRGB{178, 74, 92},
		psRGB{246, 236, 222}, psRGB{228, 216, 198},
		psRGB{118, 76, 72}, psRGB{178, 84, 96},
		24, 10, 14, false, true,
	))
	manorModel := up(buildStardewCottageModel(
		psRGB{82, 62, 68}, psRGB{56, 42, 48},
		psRGB{238, 228, 206}, psRGB{216, 204, 180},
		psRGB{94, 68, 52}, psRGB{84, 62, 48},
		30, 11, 16, false, true,
	))
	trailerModel := up(buildTrailerModel())
	jojaModel := up(buildJojaMarketModel())
	blacksmithModel := up(buildBlacksmithModel())
	museumModel := up(buildMuseumModel())
	truckModel := up(buildPickupTruckModel())
	sewerModel := up(buildSewerGrateModel())
	fountainModel := up(buildFountainModel())
	bridgeModel := up(buildBridgeModel())
	lampModel := up(buildLampModel())
	benchModel := up(buildBenchModel())
	windsockModel := up(buildWindsockModel())
	mailboxModel := up(buildMailboxModel())
	scarecrowModel := up(buildScarecrowModel())
	farmWellModel := up(buildFarmWellModel())
	fenceH := up(buildFenceSegmentModel(48, true))
	fenceShort := up(buildFenceSegmentModel(26, true))
	fenceV := up(buildFenceSegmentModel(42, false))
	bushBig := up(buildBushModel(9, true))
	bushSmall := up(buildBushModel(7, false))
	sakuraBig := up(buildSakuraTreeModel(21, 1))
	sakuraMed := up(buildSakuraTreeModel(16, 2))
	pineTall := up(buildPineTreeModel(23, 1))
	pineMed := up(buildPineTreeModel(17, 2))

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
				wx: p.wx, wy: p.wy + 26, wz: p.lightZ, radius: p.lightR, strength: p.lightStr,
			})
		}
	}

	// ---- A. FAR-LEFT SUNSHINE FARM (Ref: Image 2!) ----
	addProp(&psProp{
		kind: "greenhouse", name: "玻璃温室", wx: 224, wy: 248, model: greenhouseModel,
		lightR: 155, lightStr: 1.35, lightZ: 24,
	}, 42, 24)
	addProp(&psProp{
		kind: "farmhouse", name: "农场木屋", wx: 528, wy: 246, model: farmhouseModel,
		lightR: 175, lightStr: 1.55, lightZ: 28,
	}, 64, 28)
	addProp(&psProp{
		kind: "barn", name: "红顶畜棚", wx: 514, wy: 748, model: barnModel,
		lightR: 160, lightStr: 1.45, lightZ: 26,
	}, 48, 24)
	addProp(&psProp{
		kind: "coop", name: "木质鸡舍", wx: 656, wy: 762, model: coopModel,
		lightR: 130, lightStr: 1.25, lightZ: 22,
	}, 34, 20)
	addProp(&psProp{kind: "well", name: "农场石井", wx: 446, wy: 452, model: farmWellModel}, 14, 12)
	addProp(&psProp{kind: "scarecrow", name: "微笑稻草人", wx: 446, wy: 556, model: scarecrowModel}, 8, 6)

	// 6x4 = 24 Generous Tilled Crop Plots in Sunshine Farm (pre-seeded with all 7 exquisite crops & bouquets!)
	e.farmPlots = nil
	starter := map[int][2]int{
		0:  {0, 2}, // 防风草 mature
		1:  {1, 2}, // 南瓜 mature
		2:  {2, 2}, // 土豆 mature
		3:  {3, 2}, // 花椰菜 mature
		6:  {4, 2}, // 郁金香花束 blooming
		7:  {5, 2}, // 向日葵花束 blooming
		8:  {6, 2}, // 薰衣草花束 blooming
		9:  {1, 1}, // 南瓜 growing
		12: {0, 0}, // 防风草 sprout
		13: {4, 1}, // 郁金香 growing
	}
	idxPlot := 0
	for row := 0; row < 4; row++ {
		for col := 0; col < 6; col++ {
			px := float32(152 + col*46)
			py := float32(432 + row*46)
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

	// ---- B. AUTHENTIC PELICAN TOWN BUILDINGS (Ref: Image 1!) ----
	// North of Town Square: Harvey's Clinic + Pierre's General Store
	addProp(&psProp{
		kind: "clinic", name: "哈维诊所", wx: 1152, wy: 416, model: clinicModel,
		lightR: 118, lightStr: 1.25, lightZ: 24,
	}, 44, 22)
	addProp(&psProp{
		kind: "pierres", name: "皮埃尔杂货店", wx: 1320, wy: 416, model: pierresModel,
		lightR: 142, lightStr: 1.45, lightZ: 28,
	}, 68, 24)
	// East of Town Square: Stardrop Saloon (Gus)
	addProp(&psProp{
		kind: "saloon", name: "星之果实餐吧", wx: 1336, wy: 642, model: saloonModel,
		lightR: 150, lightStr: 1.65, lightZ: 28,
	}, 58, 24)
	// South-West Willow Lane: Jodi's Blue House + Haley & Emily's House + Sewer Grate
	addProp(&psProp{
		kind: "jodi", name: "柳树巷1号", wx: 874, wy: 874, model: jodiHouse,
		lightR: 120, lightStr: 1.25, lightZ: 24,
	}, 48, 22)
	addProp(&psProp{
		kind: "haley", name: "柳树巷2号", wx: 1018, wy: 886, model: haleyHouse,
		lightR: 122, lightStr: 1.30, lightZ: 24,
	}, 48, 22)
	addProp(&psProp{kind: "sewer", name: "下水道入口", wx: 1178, wy: 1034, model: sewerModel}, 18, 10)
	// Center-East: 1 River Road (Evelyn/George/Alex) + Mayor Lewis's Manor + Pickup Truck + Pam's Trailer
	addProp(&psProp{
		kind: "riverroad", name: "河滨路1号", wx: 1564, wy: 492, model: riverRoadModel,
		lightR: 124, lightStr: 1.30, lightZ: 24,
	}, 58, 22)
	addProp(&psProp{
		kind: "manor", name: "镇长庄园", wx: 1596, wy: 816, model: manorModel,
		lightR: 138, lightStr: 1.45, lightZ: 28,
	}, 60, 24)
	addProp(&psProp{kind: "truck", name: "镇长皮卡", wx: 1696, wy: 842, model: truckModel}, 16, 22)
	addProp(&psProp{
		kind: "trailer", name: "潘姆的房车", wx: 1762, wy: 604, model: trailerModel,
		lightR: 116, lightStr: 1.30, lightZ: 22,
	}, 42, 18)
	// East Bank across Pelican River: Joja Market + Clint's Blacksmith + Museum & Library
	addProp(&psProp{
		kind: "joja", name: "北东超市", wx: 2166, wy: 292, model: jojaModel,
		lightR: 148, lightStr: 1.50, lightZ: 30,
	}, 62, 26)
	addProp(&psProp{
		kind: "blacksmith", name: "克林特铁匠铺", wx: 2138, wy: 742, model: blacksmithModel,
		lightR: 146, lightStr: 1.65, lightZ: 24,
	}, 58, 24)
	addProp(&psProp{
		kind: "museum", name: "博物馆与图书馆", wx: 2236, wy: 920, model: museumModel,
		lightR: 138, lightStr: 1.45, lightZ: 26,
	}, 54, 24)

	// Upper Terrace Park Fountain
	addProp(&psProp{kind: "fountain", name: "喷泉公园", wx: 1172, wy: 176, model: fountainModel}, 30, 28)

	// Two Wooden Plank Bridges across Eastern Pelican River
	bridgeNorthX := streamCenterX(468)
	bridgeSouthX := streamCenterX(956)
	addProp(&psProp{kind: "bridge", name: "北河木桥", wx: bridgeNorthX, wy: 468, model: bridgeModel}, 0, 0)
	addProp(&psProp{kind: "bridge", name: "南河木桥", wx: bridgeSouthX, wy: 956, model: bridgeModel}, 0, 0)

	// Windsock & Benches & Mailboxes
	addProp(&psProp{kind: "windsock", name: "风向袋", wx: 2074, wy: 530, model: windsockModel, swayAmp: 1.0, swayPhase: 0.2}, 6, 6)
	for _, bPos := range [][2]float32{
		{988, 728}, {1220, 744}, {1088, 194}, {1800, 916}, {326, 808},
	} {
		addProp(&psProp{kind: "bench", name: "木长椅", wx: bPos[0], wy: bPos[1], model: benchModel}, 22, 8)
	}
	for _, mb := range [][2]float32{
		{610, 282}, {1486, 526}, {942, 912}, {1086, 922}, {1520, 868},
	} {
		addProp(&psProp{kind: "mailbox", name: "信箱", wx: mb[0], wy: mb[1], model: mailboxModel}, 6, 4)
	}

	// Wooden Picket Fences framing Sunshine Farm Pasture, Crop Yard & Pelican Town Lanes
	for _, fc := range []struct {
		x, y float32
		kind int // 0=longH, 1=shortH, 2=vert
	}{
		// Farm Pasture perimeter fences (leaving west gate open!)
		{498, 1110, 0}, {594, 1110, 0}, {688, 1110, 0},
		{740, 840, 2}, {740, 932, 2}, {740, 1024, 2},
		{432, 976, 2}, {432, 1066, 2},
		// Farm north crop border
		{186, 386, 0}, {282, 386, 0}, {378, 386, 1},
		// Town Manor & Sewer picket fences
		{1596, 902, 0}, {1140, 1054, 1}, {1218, 1054, 1},
		{2086, 646, 0}, {2182, 646, 0},
	} {
		m := fenceH
		rx, ry := 46, 4
		if fc.kind == 1 {
			m = fenceShort
			rx, ry = 26, 4
		} else if fc.kind == 2 {
			m = fenceV
			rx, ry = 4, 42
		}
		addProp(&psProp{kind: "fence", name: "木栅栏", wx: fc.x, wy: fc.y, model: m}, rx, ry)
	}

	// 4 Interactive Galvanized-Metal Trash Cans beside iconic Pelican Town buildings!
	e.trashCans = []*psTrashCan{
		{ID: "trash-pierres", Name: "皮埃尔杂货店垃圾桶", WX: 1410, WY: 458},
		{ID: "trash-saloon", Name: "星之果实餐吧垃圾桶", WX: 1418, WY: 684},
		{ID: "trash-riverroad", Name: "河滨路1号垃圾桶", WX: 1638, WY: 528},
		{ID: "trash-blacksmith", Name: "克林特铁匠铺垃圾桶", WX: 2060, WY: 770},
	}
	for _, tc := range e.trashCans {
		cx, cy := int(tc.WX), int(tc.WY)
		for yy := cy - 8; yy <= cy+8; yy++ {
			for xx := cx - 8; xx <= cx+8; xx++ {
				if xx >= 0 && xx < psWorldW && yy >= 0 && yy < psWorldH && e.mask[yy*psWorldW+xx] != psMaskWater {
					e.mask[yy*psWorldW+xx] = psMaskSolid
				}
			}
		}
	}

	// Generous Warm Streetlamps & Farm Lanterns casting crisp Image-3 golden pools at Night!
	for _, lp := range [][2]float32{
		// Sunshine Farm lanterns (around crop yard, farmhouse, pond deck & animal pasture!)
		{122, 344}, {434, 344}, {642, 344}, {116, 624}, {434, 624},
		{272, 810}, {468, 868}, {704, 868},
		// Pelican Town Square & Lanes
		{970, 560}, {1216, 560}, {970, 746}, {1216, 746},
		{1100, 944}, {1460, 588}, {1468, 796}, {1696, 672},
		{1784, 488}, {2008, 488}, {1784, 946}, {2028, 946},
		{2056, 376}, {2148, 822}, {1172, 236},
	} {
		addProp(&psProp{
			kind: "lamp", name: "暖光路灯", wx: lp[0], wy: lp[1], model: lampModel,
			lightR: 124, lightStr: 1.60, lightZ: 40,
		}, 6, 6)
	}

	// Cozy Berry Bushes
	for i, bp := range [][2]float32{
		{790, 446}, {910, 448}, {1448, 424}, {1446, 744}, {1294, 864},
		{1712, 520}, {1752, 896}, {356, 720}, {706, 650}, {2082, 412}, {2310, 766},
	} {
		m := bushBig
		if i%2 == 1 {
			m = bushSmall
		}
		addProp(&psProp{kind: "bush", name: "浆果灌木", wx: bp[0], wy: bp[1], model: m}, 14, 10)
	}

	// Lush Volumetric Sakura Trees (matching Image 1 & Image 2 borders & parks!)
	sakuraSpots := []struct {
		x, y float32
		big  bool
	}{
		// Farm decorative sakura trees (around pond & borders)
		{76, 174, true}, {366, 168, true}, {692, 182, true},
		{92, 744, true}, {364, 1068, true}, {112, 1138, true},
		// Pelican Town sakura trees (Image 1!)
		{862, 166, true}, {1076, 152, true}, {1276, 164, true}, {1466, 206, false},
		{822, 386, true}, {808, 686, false}, {974, 1064, true},
		{1696, 356, true}, {1744, 738, false},
		// East Bank sakura grove (Image 1 right side!)
		{2032, 240, true}, {2044, 594, true}, {2148, 608, true}, {2254, 616, true},
		{2322, 468, true}, {2334, 680, false}, {2156, 1094, true}, {2302, 1084, true},
	}
	for i, sp := range sakuraSpots {
		m := sakuraMed
		if sp.big {
			m = sakuraBig
		}
		addProp(&psProp{
			kind: "sakura", name: "樱花树", wx: sp.x, wy: sp.y, model: m,
			swayAmp: 0.9, swayPhase: float32(i) * 1.13,
		}, 14, 10)
	}

	// Deep Pine / Cypress Trees framing farm & town ridges
	pineSpots := []struct {
		x, y float32
		tall bool
	}{
		{46, 326, true}, {48, 520, true}, {52, 920, true}, {64, 1180, true},
		{248, 1170, true}, {474, 1180, false}, {680, 1180, true},
		{776, 164, true}, {1546, 148, true}, {1674, 176, true}, {1786, 224, true},
		{2016, 128, true}, {2334, 178, true}, {2344, 340, true},
		{2346, 846, true}, {2016, 1110, true}, {1324, 1034, false}, {806, 1044, true},
	}
	for i, sp := range pineSpots {
		m := pineMed
		if sp.tall {
			m = pineTall
		}
		addProp(&psProp{
			kind: "pine", name: "青松", wx: sp.x, wy: sp.y, model: m,
			swayAmp: 0.45, swayPhase: float32(i) * 0.91,
		}, 12, 8)
	}

	// Landmarks for HUD readout & quick stroll destinations
	e.landmarks = []psLandmark{
		{id: "farm", name: "阳光大农场", wx: 368, wy: 524, radius: 190, hint: "最左侧的大农场：点土块种菜浇水、去南边草坪撸小动物"},
		{id: "pond", name: "农场鸭子池塘", wx: 236, wy: 822, radius: 130, hint: "小鸭子在水里游泳，站在木栈桥上随时可以点「钓鱼」"},
		{id: "pasture", name: "动物牧场", wx: 584, wy: 912, radius: 150, hint: "红顶畜棚与鸡舍前的草地，可以放小猫小狗小猪小羊小鸡"},
		{id: "plaza", name: "鹈鹕镇广场", wx: 1088, wy: 646, radius: 155, hint: "红砖圆环广场是鹈鹕镇最热闹的中心，夜晚路灯超温暖"},
		{id: "pierres", name: "皮埃尔杂货店", wx: 1320, wy: 492, radius: 120, hint: "门口摆着新鲜菜篮，右边角落还有个能翻一翻的铁皮垃圾桶"},
		{id: "clinic", name: "哈维诊所", wx: 1152, wy: 486, radius: 96, hint: "白墙红瓦的镇上小诊所"},
		{id: "saloon", name: "星之果实餐吧", wx: 1336, wy: 716, radius: 125, hint: "爬满常春藤的暖光餐吧，晚上窗口透出温暖黄光"},
		{id: "willow", name: "柳树巷", wx: 956, wy: 956, radius: 140, hint: "乔迪家与海莉艾米丽家并排而立，南边是下水道入口"},
		{id: "manor", name: "镇长庄园", wx: 1596, wy: 906, radius: 135, hint: "镇长刘易斯的庄园与停在院边的银色皮卡"},
		{id: "trailer", name: "潘姆的房车", wx: 1762, wy: 668, radius: 115, hint: "靠在鹈鹕河边的复古银色房车，吹河风超舒服"},
		{id: "bridge", name: "鹈鹕河木桥", wx: bridgeNorthX, wy: 468, radius: 120, hint: "跨过清澈的五层鹅卵石河，点水面可打水漂或钓鱼"},
		{id: "blacksmith", name: "克林特铁匠铺", wx: 2138, wy: 816, radius: 130, hint: "石砌铁匠铺的户外熔炉冒着温暖炉火"},
		{id: "museum", name: "博物馆与图书馆", wx: 2236, wy: 988, radius: 125, hint: "东岸安静的绿墙紫顶博物馆与图书馆"},
		{id: "fountain", name: "喷泉公园", wx: 1172, wy: 244, radius: 130, hint: "登上石阶就是安静的喷泉草坪与樱花坡"},
	}
}

// bakeLightMap precomputes the O(1) warm light pool field by iterating ONLY each
// light's local bounding box (< 4ms startup even on 2400x1240!).
func (e *psEngine) bakeLightMap() {
	accum := make([]float32, psWorldW*psWorldH)
	for _, l := range e.lights {
		r := l.radius
		r2 := r * r
		x0 := max(0, int(l.wx-r))
		x1 := min(psWorldW-1, int(l.wx+r))
		y0 := max(0, int(l.wy-r))
		y1 := min(psWorldH-1, int(l.wy+r))
		for y := y0; y <= y1; y++ {
			dy := float32(y) - l.wy
			dy2 := dy * dy
			row := y * psWorldW
			for x := x0; x <= x1; x++ {
				dx := float32(x) - l.wx
				d2 := dx*dx + dy2
				if d2 >= r2 {
					continue
				}
				f := 1.0 - float32(math.Sqrt(float64(d2)))/r
				// Smooth Stardew warm lantern pool falloff (crisp bright center, soft feather!)
				accum[row+x] += f * f * (1.35 - 0.35*f) * l.strength
			}
		}
	}
	for i, m := range accum {
		v := int(m*100.0 + 0.5)
		if v > 255 {
			v = 255
		}
		e.lightMap[i] = uint8(v)
	}
}

// populateGrass fills every grass-masked cell with crisp 2x directional blades (~85,000 world blades).
func (e *psEngine) populateGrass() {
	for y := 10; y < psWorldH-10; y += 6 {
		band := y / 24
		for x := 10; x < psWorldW-10; x += 4 {
			h := psHash2(x, y)
			jx := x + int(h%4)
			jy := y + int((h>>4)%6)
			if jx >= psWorldW-4 || jy >= psWorldH-4 {
				continue
			}
			if e.mask[jy*psWorldW+jx] != psMaskGrass {
				continue
			}
			// Keep clean borders along water and directly underneath straight boardwalks/plazas
			// so tall blades never poke jaggedly across straight path edges!
			if e.mask[jy*psWorldW+max(0, jx-4)] == psMaskWater || e.mask[jy*psWorldW+min(psWorldW-1, jx+4)] == psMaskWater {
				continue
			}
			if e.mask[max(0, jy-5)*psWorldW+jx] == psMaskPath {
				continue
			}
			clumpH := psHash2(jx/10, jy/10)
			clumpShade := int8(int(clumpH%33) - 16)
			height := uint8(7 + (h>>8)%5) // 7..11 px neat velvety blades at 960x540!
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
			wx: 1320, wy: 492, homeX: 1320, homeY: 492, targetX: 1320, targetY: 492,
			facing: math.Pi * 0.5, speed: 30, outfit: 2,
			persona:  "热情健谈的杂货店老板，最骄傲自家新鲜防风草、南瓜与花束种子，偶尔嘀咕大家别乱翻店门口垃圾桶",
			greeting: "今天刚晒好防风草和花椰菜种子，去最西边的大农场试试手感吧！",
			localLines: []string{
				"今天刚晒好防风草和花椰菜种子，去最西边的大农场试试手感吧！",
				"西边农场新修的玻璃温室真气派，晚上亮灯超好看。",
				"顺便说一句，我店门口的垃圾桶里真没藏打折券哦…",
			},
		},
		{
			id: "npc-gus", name: "格斯", role: "saloon",
			wx: 1332, wy: 716, homeX: 1332, homeY: 716, targetX: 1332, targetY: 716,
			facing: math.Pi, speed: 28, outfit: 2,
			persona:  "温柔慷慨的星之果实餐吧老板兼大厨，总惦记用新鲜南瓜和土豆炖汤，喜欢关心路过镇民累不累",
			greeting: "刚烤好蜂蜜面包，天黑亮灯的时候一定要来餐吧坐坐！",
			localLines: []string{
				"刚烤好蜂蜜面包，天黑亮灯的时候一定要来餐吧坐坐！",
				"晚上路灯一亮，餐吧门口暖烘烘的，最适合聊聊天。",
				"你家农场的小猪和小羊养得可真精神！",
			},
		},
		{
			id: "npc-abigail", name: "阿比盖尔", role: "villager",
			wx: 1060, wy: 672, homeX: 1088, homeY: 646, targetX: 1060, targetY: 672,
			facing: 0, speed: 34, outfit: 4,
			persona:  "俏皮爱冒险的紫发女孩，喜欢收集亮晶晶的小石头、在下雨天和夜晚看萤火虫",
			greeting: "晚上广场路灯亮起来的时候，草地边还会飞出金色萤火虫呢！",
			localLines: []string{
				"晚上广场路灯亮起来的时候，草地边还会飞出金色萤火虫呢！",
				"刚才我去农场池塘边看了小鸭子游泳，嘎嘎叫太治愈了。",
				"站在河边点「钓鱼」，看到咬钩立刻提杆超有手感！",
			},
		},
		{
			id: "npc-lewis", name: "刘易斯", role: "mayor",
			wx: 1584, wy: 904, homeX: 1596, homeY: 908, targetX: 1584, targetY: 904,
			facing: math.Pi * 0.5, speed: 26, outfit: 3,
			persona:  "和蔼体面的鹈鹕镇老镇长，爱巡视广场、庄园与大农场",
			greeting: "鹈鹕镇今天风和日丽，不赶时间，慢慢晃悠就很好。",
			localLines: []string{
				"鹈鹕镇今天风和日丽，不赶时间，慢慢晃悠就很好。",
				"我刚擦完庄园门口那辆银色皮卡，亮堂吧？",
				"最西边的农场现在既能种花又能养小猫小狗，真热闹！",
			},
		},
		{
			id: "npc-clint", name: "克林特", role: "blacksmith",
			wx: 2132, wy: 816, homeX: 2138, homeY: 818, targetX: 2132, targetY: 816,
			facing: math.Pi * 0.5, speed: 26, outfit: 5,
			persona:  "憨厚有点害羞的铁匠，守着炉火，擅长打造浇水壶和农具",
			greeting: "天蓝色的浇水壶我刚敲圆润了，浇土豆和花椰菜可顺手啦。",
			localLines: []string{
				"天蓝色的浇水壶我刚敲圆润了，浇土豆和花椰菜可顺手啦。",
				"晚上炉火把铁匠铺院子照得暖烘烘的，欢迎随时来烤火。",
				"东岸博物馆和图书馆就在我南边，风景很安静。",
			},
		},
		{
			id: "npc-evelyn", name: "艾芙琳", role: "villager",
			wx: 1546, wy: 564, homeX: 1554, homeY: 564, targetX: 1546, targetY: 564,
			facing: math.Pi * 0.5, speed: 22, outfit: 1,
			persona:  "慈祥爱花的老奶奶，最喜欢郁金香、向日葵和薰衣草花束",
			greeting: "河滨路的微风真舒服，顺便看看你农场里的花束吧！",
			localLines: []string{
				"河滨路的微风真舒服，顺便看看你农场里的花束吧！",
				"清晨的阳光最柔和，最适合给郁金香和薰衣草浇水。",
				"累了就去鸭子池塘边坐坐，发呆也很幸福呀。",
			},
		},
		{
			id: "npc-haley", name: "海莉", role: "villager",
			wx: 1018, wy: 952, homeX: 1018, homeY: 952, targetX: 1018, targetY: 952,
			facing: math.Pi * 0.5, speed: 28, outfit: 1,
			persona:  "爱拍照、喜欢向日葵与晴朗午后阳光的时尚女孩",
			greeting: "正午的光线最适合拍照了！你农场里的向日葵开得超上镜～",
			localLines: []string{
				"正午的光线最适合拍照了！你农场里的向日葵开得超上镜～",
				"柳树巷这边种着樱花，傍晚金色光线照过来绝美！",
				"我超级喜欢萨摩耶和柯基，快在农场多放几只呀！",
			},
		},
	}
}

func (e *psEngine) populateStarterAnimals() {
	e.animals = []*psFarmAnimal{
		{ID: "ani-shiba", Kind: "dog_shiba", Name: "小柴", WX: 540, WY: 890, HomeX: 560, HomeY: 920, TargetX: 540, TargetY: 890, Facing: 1.57},
		{ID: "ani-calico", Kind: "cat_calico", Name: "花团", WX: 492, WY: 320, HomeX: 500, HomeY: 340, TargetX: 492, TargetY: 320, Facing: 1.57},
		{ID: "ani-pig", Kind: "pig", Name: "粉嘟嘟", WX: 590, WY: 960, HomeX: 580, HomeY: 960, TargetX: 590, TargetY: 960, Facing: 0},
		{ID: "ani-sheep", Kind: "sheep", Name: "棉球", WX: 656, WY: 924, HomeX: 640, HomeY: 940, TargetX: 656, TargetY: 924, Facing: 3.14},
		{ID: "ani-chick", Kind: "chick", Name: "小黄", WX: 646, WY: 842, HomeX: 644, HomeY: 860, TargetX: 646, TargetY: 842, Facing: 1.57},
		{ID: "ani-duck-1", Kind: "duck", Name: "白白鸭", WX: 214, WY: 924, HomeX: 236, HomeY: 932, TargetX: 214, TargetY: 924, Facing: 0, InPond: true},
		{ID: "ani-duck-2", Kind: "duck", Name: "嘎嘎鸭", WX: 272, WY: 956, HomeX: 236, HomeY: 932, TargetX: 272, TargetY: 956, Facing: 3.14, InPond: true},
	}
}

func (e *psEngine) seedRainDrops() {
	e.rainDrops = make([]psRainDrop, 128)
	for i := range e.rainDrops {
		e.rainDrops[i] = psRainDrop{
			sx:     e.randF() * psViewW,
			sy:     e.randF() * psViewH,
			speed:  320 + e.randF()*140,
			length: 8 + e.randF()*7,
		}
	}
}

func (e *psEngine) seedInitialPetals() {
	for i := 0; i < 64; i++ {
		e.particles = append(e.particles, psParticle{
			kind:   0,
			wx:     60 + e.randF()*float32(psWorldW-120),
			wy:     60 + e.randF()*float32(psWorldH-120),
			wz:     12 + e.randF()*64,
			vx:     18 + e.randF()*20,
			vy:     8 + e.randF()*10,
			vz:     -6.5 - e.randF()*4.0,
			age:    e.randF() * 6,
			maxAge: 7 + e.randF()*5,
			phase:  e.randF() * 6.28,
		})
	}
}

func (e *psEngine) seedFireflies() {
	e.fireflies = make([]psFirefly, 44)
	for i := range e.fireflies {
		e.fireflies[i] = psFirefly{
			wx:    80 + e.randF()*float32(psWorldW-160),
			wy:    100 + e.randF()*float32(psWorldH-180),
			wz:    14 + e.randF()*24,
			phase: e.randF() * 6.28,
			speed: 0.7 + e.randF()*0.9,
		}
	}
}

// ==================== MODEL BUILDERS & 2X UPSCALING ====================

func finalizeModel(voxels []psVoxel) *psVoxelModel {
	m := &psVoxelModel{voxels: voxels, minZ: 32767, maxZ: -32768}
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
		e.charModels[i] = upscaleCharModel2x(buildStardewCharacter(i))
	}
	e.catModel = upscaleVoxelModel2x(buildQAnimalModel("cat_orange"))
	for _, def := range psAnimalCatalog {
		e.animalModels[def.Kind] = upscaleVoxelModel2x(buildQAnimalModel(def.Kind))
	}
	for i, def := range psCropCatalog {
		for st := 0; st < 3; st++ {
			e.cropModels[i][st] = upscaleVoxelModel2x(buildCropStageModel(def.ID, st))
		}
	}
	e.trashClosedModel = upscaleVoxelModel2x(buildTrashCanModel(false))
	e.trashOpenModel = upscaleVoxelModel2x(buildTrashCanModel(true))
}

func buildBridgeModel() *psVoxelModel {
	var vs []psVoxel
	plankA := psRGB{178, 128, 78}
	plankB := psRGB{154, 108, 66}
	post := psRGB{118, 78, 46}
	for x := int16(-34); x <= 34; x++ {
		arch := int16(4.0 * (1.0 - (float64(x)*float64(x))/(35.0*35.0)))
		if arch < 0 {
			arch = 0
		}
		for y := int16(-14); y <= 14; y++ {
			c := plankA
			if (int(x+40)/3)%2 == 0 {
				c = plankB
			}
			vs = append(vs, psVoxel{x, y, arch, c, 4})
		}
		if x%10 == 0 || x == -34 || x == 34 {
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
	for z := int16(0); z <= 19; z++ {
		vs = append(vs, psVoxel{0, 0, z, iron, 1})
		if z <= 2 {
			vs = append(vs, psVoxel{-1, 0, z, iron, 1}, psVoxel{1, 0, z, iron, 1}, psVoxel{0, -1, z, iron, 1}, psVoxel{0, 1, z, iron, 1})
		}
	}
	for z := int16(20); z <= 23; z++ {
		for y := int16(-1); y <= 1; y++ {
			for x := int16(-1); x <= 1; x++ {
				vs = append(vs, psVoxel{x, y, z, glow, 2})
			}
		}
	}
	for y := int16(-2); y <= 2; y++ {
		for x := int16(-2); x <= 2; x++ {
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
	for x := int16(-10); x <= 10; x++ {
		if x == -8 || x == 8 {
			for z := int16(0); z <= 4; z++ {
				vs = append(vs, psVoxel{x, -2, z, leg, 1}, psVoxel{x, 2, z, leg, 1})
			}
		}
		for y := int16(-2); y <= 2; y++ {
			vs = append(vs, psVoxel{x, y, 4, wood, 4})
		}
		for z := int16(5); z <= 9; z++ {
			vs = append(vs, psVoxel{x, -2, z, wood, 4})
		}
	}
	return finalizeModel(vs)
}

func buildWindsockModel() *psVoxelModel {
	var vs []psVoxel
	pole := psRGB{222, 226, 232}
	for z := int16(0); z <= 26; z++ {
		vs = append(vs, psVoxel{0, 0, z, pole, 1})
	}
	for x := int16(1); x <= 14; x++ {
		rad := int16(2)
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
	for z := int16(0); z <= 16; z++ {
		r := int16(2)
		if z <= 3 {
			r = 3
		}
		offX := int16(0)
		if z >= 10 {
			offX = (z - 9) / 3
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
	lobes := [][5]int{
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
	seen := map[[3]int16]bool{}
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
					if d2 > 1.0 || d2 < 0.62 {
						continue
					}
					vx, vy, vz := int16(cx+dx), int16(cy+dy), int16(cz+dz)
					if vz < 13 {
						continue
					}
					clump := psHash2F(int(vx)/2+variant*13, int(vy)/2+int(vz)*3)
					if d2 > 0.88 && clump < 0.22 {
						continue
					}
					k := [3]int16{vx, vy, vz}
					if seen[k] {
						continue
					}
					seen[k] = true
					lit := (fz+1.0)*0.36 + (-fx-fy+1.4)*0.18 + clump*0.18
					var col psRGB
					switch {
					case lit > 0.88:
						col = psRGB{255, 234, 242}
					case lit > 0.68:
						col = psRGB{250, 188, 210}
					case lit > 0.48:
						col = psRGB{226, 138, 174}
					default:
						col = psRGB{164, 92, 134}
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
	for z := int16(0); z <= 7; z++ {
		for y := int16(-1); y <= 1; y++ {
			for x := int16(-1); x <= 1; x++ {
				vs = append(vs, psVoxel{x, y, z, bark, 4})
			}
		}
	}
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
					col = psRGB{76, 144, 110}
				case lit > 0.45:
					col = psRGB{42, 102, 86}
				default:
					col = psRGB{22, 62, 64}
				}
				vs = append(vs, psVoxel{int16(dx), int16(dy), int16(z), col, 3})
			}
		}
	}
	return finalizeModel(vs)
}

// ==================== 20-MINUTE DAY-NIGHT CYCLE, WIND & SIMULATION ====================

func (e *psEngine) windStrength() float32 {
	breathe := 0.08 * psFastSin(e.simTime*0.16)
	switch e.weatherMode {
	case "breeze":
		return 0.62 + breathe
	case "rain":
		return 0.50 + breathe
	default:
		return 0.38 + breathe
	}
}

// clockDisplayLabel maps dayPhase [0..1) -> 24h virtual town clock starting at 06:00.
func (e *psEngine) clockDisplayLabel() string {
	totalMin := int(math.Mod(float64(e.dayPhase)*1440.0+360.0, 1440.0))
	if totalMin < 0 {
		totalMin += 1440
	}
	return fmt.Sprintf("%02d:%02d", totalMin/60, totalMin%60)
}

func (e *psEngine) weatherDisplayLabel() string {
	clk := e.clockDisplayLabel()
	var periodIcon, periodName string
	switch {
	case e.dayPhase < 0.20:
		periodIcon, periodName = "🌤️", "清晨"
	case e.dayPhase < 0.46:
		periodIcon, periodName = "☀️", "中午"
	case e.dayPhase < 0.58:
		periodIcon, periodName = "🌅", "傍晚"
	case e.dayPhase < 0.92:
		periodIcon, periodName = "🌙", "黑夜"
	default:
		periodIcon, periodName = "🌄", "黎明"
	}
	switch e.weatherMode {
	case "rain":
		return fmt.Sprintf("🌧️ %s %s·细雨", clk, periodName)
	case "breeze":
		return fmt.Sprintf("%s %s %s·春风", periodIcon, clk, periodName)
	default:
		return fmt.Sprintf("%s %s %s·微风", periodIcon, clk, periodName)
	}
}

// atmosphereColors computes continuous day/night color grading & Image-3 night lamp pool strength.
//   - Morning (0.00..0.20): warm dew-peach morning light, faint soft morning tint
//   - Noon    (0.20..0.46): vivid crisp bright daylight, lamps OFF
//   - Sunset  (0.46..0.58): warm golden-apricot sunset, lamps turning ON
//   - Night   (0.58..0.92): deep royal-indigo starry night + bright warm golden streetlamp pools!
func (e *psEngine) atmosphereColors() (tintR, tintG, tintB, nightAmt, lampAmt float32) {
	type kf struct {
		p                     float32
		r, g, b, night, lamps float32
	}
	keys := []kf{
		{0.00, 1.07, 0.96, 0.88, 0.08, 0.25}, // 06:00 Rosy Dawn / Morning dew
		{0.12, 1.04, 1.00, 0.93, 0.00, 0.06}, // 08:50 Crisp Morning (warm-peach freshness)
		{0.26, 0.99, 1.03, 1.03, 0.00, 0.00}, // 12:15 Bright Vivid Noon (cool-clear midday!)
		{0.44, 1.02, 1.01, 0.97, 0.00, 0.00}, // 16:30 Late Afternoon
		{0.53, 1.15, 0.85, 0.68, 0.20, 0.72}, // 18:45 Golden Amber Sunset
		{0.62, 0.90, 0.88, 1.02, 0.82, 1.00}, // 20:50 Deep Starry Night onset
		{0.78, 0.88, 0.90, 1.04, 0.90, 1.05}, // 00:45 Deepest Midnight (Image 3!)
		{0.91, 0.92, 0.90, 1.00, 0.72, 0.95}, // 03:50 Pre-Dawn Night
		{1.00, 1.07, 0.96, 0.88, 0.08, 0.25}, // 06:00 Wrap cleanly back to Dawn
	}
	ph := e.dayPhase
	for ph < 0 {
		ph += 1.0
	}
	for ph >= 1.0 {
		ph -= 1.0
	}
	tintR, tintG, tintB = 1, 1, 1
	for i := 0; i < len(keys)-1; i++ {
		a, b := keys[i], keys[i+1]
		if ph >= a.p && ph <= b.p {
			t := (ph - a.p) / (b.p - a.p)
			t = t * t * (3 - 2*t)
			tintR = a.r + (b.r-a.r)*t
			tintG = a.g + (b.g-a.g)*t
			tintB = a.b + (b.b-a.b)*t
			nightAmt = a.night + (b.night-a.night)*t
			lampAmt = a.lamps + (b.lamps-a.lamps)*t
			break
		}
	}
	if e.rainIntensity > 0.01 {
		ri := e.rainIntensity
		tintR *= 1.0 - 0.09*ri
		tintG *= 1.0 - 0.04*ri
		tintB *= 1.0 + 0.05*ri
		lampAmt = min(1.15, lampAmt+0.25*ri)
	}
	return tintR, tintG, tintB, nightAmt, lampAmt
}

// applyDayNightPixel shades a base RGB pixel with daytime color grading, deep
// Image-3 indigo night darkness, and warm golden circular streetlamp light pools!
func applyDayNightPixel(r, g, b, tintR, tintG, tintB, nightAmt, lampAmt, lightM float32, isWater bool) (float32, float32, float32) {
	// Daytime base color
	dr := r * tintR
	dg := g * tintG
	db := b * tintB

	if nightAmt <= 0.005 {
		// Subtle warm window/lantern accent at dawn/sunset
		if m := lightM * lampAmt; m > 0.04 {
			v := m / (1.0 + 0.68*m)
			dr += v * 82
			dg += v * 56
			db += v * 14
		}
		return dr, dg, db
	}

	// Nighttime unlit color (Image 3 deep cobalt-indigo moonlight!)
	var nr, ng, nb float32
	if isWater {
		nr = r * 0.14
		ng = g * 0.34
		nb = b * 0.92 // deep glowing cobalt-sapphire water at night (just like Image 3!)
	} else {
		nr = r * 0.15
		ng = g * 0.21
		nb = b * 0.46
	}
	// Blend between day color and deep night ambient
	br := dr*(1-nightAmt) + nr*nightAmt
	bg := dg*(1-nightAmt) + ng*nightAmt
	bb := db*(1-nightAmt) + nb*nightAmt

	// Carve out crisp warm golden light pools around streetlamps & lit windows!
	if m := lightM * lampAmt; m > 0.02 {
		pool := m / (0.62 + 0.72*m)
		if pool > 1.0 {
			pool = 1.0
		}
		warmR := r*1.12 + 34.0*pool
		warmG := g*1.01 + 22.0*pool
		warmB := b*0.80 + 4.0*pool
		br = br*(1-pool) + warmR*pool
		bg = bg*(1-pool) + warmG*pool
		bb = bb*(1-pool) + warmB*pool
	}
	return br, bg, bb
}

func (e *psEngine) windAt(wx, wy float32) (vx, vy, crest float32) {
	str := e.windStrength()
	t := e.simTime
	// Gentle, peaceful rolling spring breeze (upright blades with soft swaying waves)
	waveA := psFastSin(wx*0.011 + wy*0.006 - t*1.15)
	waveB := psFastSin(wx*0.019 - wy*0.011 - t*1.85)
	gust := 0.32 + 0.48*waveA + 0.20*waveB
	vx = (0.65 + 2.45*gust) * str
	vy = (0.14 + 0.42*gust) * str
	crest = max(0, waveA*0.72+waveB*0.28) * min(1.0, str*1.45)

	partAt := func(px, py float32) {
		dx := wx - px
		dy := wy - py
		d2 := dx*dx + dy*dy
		if d2 < 46*46 && d2 > 1.0 {
			d := float32(math.Sqrt(float64(d2)))
			push := 1.0 - d/46.0
			push *= push * 6.5
			vx += (dx / d) * push
			vy += (dy / d) * push
			if d > 16 && d < 38 {
				crest += 0.40 * (1.0 - float32(math.Abs(float64(d-26)))/14.0)
			}
		}
	}
	partAt(e.playerX, e.playerY)
	for _, rp := range e.remotePlayers {
		partAt(rp.X, rp.Y)
	}
	return vx, vy, crest
}

func (e *psEngine) cloudShadow(wx, wy float32) float32 {
	sx := wx - e.simTime*10.0
	sy := wy - e.simTime*3.5
	v := 0.5 + 0.34*psFastSin(sx*0.0055+sy*0.004) + 0.22*psFastCos(sx*0.003-sy*0.007+1.3)
	if v < 0.62 {
		return 0
	}
	if v > 0.84 {
		return 1
	}
	return (v - 0.62) / 0.22
}

// step advances physics, 20-min day-night cycle, weather, farm growth, Q-animals,
// trash cans, active fishing bites, NPCs, couriers, particles & ripples.
func (e *psEngine) step(dt float32, keyX, keyY float32) {
	if dt <= 0 {
		return
	}
	if dt > 0.05 {
		dt = 0.05
	}
	e.simTime += dt

	// 0. Realistic 20-minute day-night loop (1200s = 1 full day) + automatic weather!
	e.dayPhase += dt / psDayCycleSeconds
	if e.dayPhase >= 1.0 {
		e.dayPhase -= 1.0
	}
	switch {
	case e.dayPhase < 0.20:
		e.timeMode = "morning"
	case e.dayPhase < 0.46:
		e.timeMode = "noon"
	case e.dayPhase < 0.58:
		e.timeMode = "sunset"
	default:
		e.timeMode = "night"
	}
	e.weatherTimer -= dt
	if e.weatherTimer <= 0 {
		switch e.weatherMode {
		case "sunny":
			e.weatherMode = "breeze"
			e.windMode = "breeze"
			e.weatherTimer = 46.0 + e.randF()*24.0
		case "breeze":
			e.weatherMode = "rain"
			e.windMode = "breeze"
			e.weatherTimer = 34.0 + e.randF()*18.0
		default:
			e.weatherMode = "sunny"
			e.windMode = "gentle"
			e.weatherTimer = 56.0 + e.randF()*24.0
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
			rd.sx += rd.speed * 0.22 * dt
			rd.sy += rd.speed * dt
			if rd.sy > psViewH+12 || rd.sx > psViewW+12 {
				rd.sx = e.randF()*(psViewW+80) - 60
				rd.sy = -8 - e.randF()*44
			}
		}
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
		if e.randF() < dt*8.0*e.rainIntensity && len(e.ripples) < 26 {
			ry := e.camY + e.randF()*psViewH
			rx := e.camX + e.randF()*psViewW
			if ry >= 16 && ry < psWorldH-16 && rx >= 16 && rx < psWorldW-16 && e.mask[int(ry)*psWorldW+int(rx)] == psMaskWater {
				e.ripples = append(e.ripples, psWaterRipple{wx: rx, wy: ry, maxAge: 1.1 + e.randF()*0.5, maxR: 12 + e.randF()*8})
			}
		}
	}

	// 1. Player movement (2x world scale -> walkSpeed = 156 px/s for crisp 60fps stroll!)
	const walkSpeed float32 = 156.0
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
		if dist < 6.0 {
			e.hasTarget = false
		} else {
			spd := walkSpeed
			if dist < 30 {
				spd = walkSpeed * (0.42 + 0.58*(dist/30))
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

	e.playerVX += (moveX - e.playerVX) * min(1, dt*18)
	e.playerVY += (moveY - e.playerVY) * min(1, dt*18)
	spd := float32(math.Hypot(float64(e.playerVX), float64(e.playerVY)))
	if spd > 2.5 {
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
		e.playerBob += dt * 7.2 // crisp 4-frame Stardew walk cadence (~7.2 steps/sec)
		e.stepAccum += spd * dt
		if e.stepAccum >= 28 {
			e.stepAccum -= 28
			e.totalSteps++
			ix, iy := int(e.playerX), int(e.playerY)
			if ix >= 0 && ix < psWorldW && iy >= 0 && iy < psWorldH {
				col := psRGB{218, 202, 168}
				if e.mask[iy*psWorldW+ix] == psMaskGrass {
					col = psRGB{152, 206, 84}
				}
				e.particles = append(e.particles, psParticle{
					kind:   1,
					wx:     e.playerX + (e.randF()-0.5)*8,
					wy:     e.playerY + 2,
					wz:     2.0,
					vx:     -e.playerVX*0.16 + (e.randF()-0.5)*14,
					vy:     -e.playerVY*0.16 + (e.randF()-0.5)*10,
					vz:     18 + e.randF()*12,
					maxAge: 0.42 + e.randF()*0.24,
					col:    col,
				})
			}
		}
	} else {
		e.playerBob = 0
	}

	// Execute pending arrived interactions (farm plot, trash can, petting animal)
	if e.pendingActionKind != "" {
		switch e.pendingActionKind {
		case "farm_plot", "water_plot":
			if e.pendingActionIdx >= 0 && e.pendingActionIdx < len(e.farmPlots) {
				fp := e.farmPlots[e.pendingActionIdx]
				if float32(math.Hypot(float64(e.playerX-fp.WX), float64(e.playerY-fp.WY))) < 52 || !e.hasTarget {
					idx := e.pendingActionIdx
					fw := e.pendingActionKind == "water_plot"
					e.pendingActionKind = ""
					e.interactFarmPlot(idx, fw)
				}
			} else {
				e.pendingActionKind = ""
			}
		case "trash":
			if e.pendingActionIdx >= 0 && e.pendingActionIdx < len(e.trashCans) {
				tc := e.trashCans[e.pendingActionIdx]
				if float32(math.Hypot(float64(e.playerX-tc.WX), float64(e.playerY-tc.WY))) < 54 || !e.hasTarget {
					idx := e.pendingActionIdx
					e.pendingActionKind = ""
					e.rummageTrash(idx)
				}
			} else {
				e.pendingActionKind = ""
			}
		case "pet_animal":
			if e.pendingActionIdx >= 0 && e.pendingActionIdx < len(e.animals) {
				an := e.animals[e.pendingActionIdx]
				if float32(math.Hypot(float64(e.playerX-an.WX), float64(e.playerY-an.WY))) < 68 || !e.hasTarget {
					idx := e.pendingActionIdx
					e.pendingActionKind = ""
					e.petAnimal(idx)
				}
			} else {
				e.pendingActionKind = ""
			}
		}
	}

	// Watering can droplets
	if e.wateringTTL > 0 {
		e.wateringTTL -= dt
		if e.wateringTTL < 0 {
			e.wateringTTL = 0
		} else if e.randF() < dt*36 {
			e.particles = append(e.particles, psParticle{
				kind:   3,
				wx:     e.wateringX + (e.randF()-0.5)*14,
				wy:     e.wateringY + (e.randF()-0.5)*10,
				wz:     18 + e.randF()*6,
				vx:     (e.randF() - 0.5) * 16,
				vy:     (e.randF() - 0.5) * 10,
				vz:     -28 - e.randF()*14,
				maxAge: 0.45 + e.randF()*0.2,
				col:    psRGB{126, 224, 255},
			})
		}
	}

	// Farm plot growth
	for i := range e.farmPlots {
		fp := &e.farmPlots[i]
		if fp.CropIdx >= 0 && fp.Watered && fp.Stage < 2 {
			if fp.GrowTimer <= 0 {
				fp.GrowTimer = 2.6
			}
			fp.GrowTimer -= dt
			if fp.GrowTimer <= 0 {
				fp.Stage++
				if fp.Stage < 2 {
					fp.Watered = false
				}
				for k := 0; k < 6; k++ {
					ang := e.randF() * 6.28
					e.particles = append(e.particles, psParticle{
						kind:   1,
						wx:     fp.WX + (e.randF()-0.5)*10,
						wy:     fp.WY + (e.randF()-0.5)*8,
						wz:     8 + e.randF()*8,
						vx:     psFastCos(ang) * 20,
						vy:     psFastSin(ang) * 12,
						vz:     26 + e.randF()*12,
						maxAge: 0.55,
						col:    psRGB{255, 232, 118},
					})
				}
			}
		}
	}

	for _, tc := range e.trashCans {
		if tc.LidOpenTTL > 0 {
			tc.LidOpenTTL = max(0, tc.LidOpenTTL-dt)
		}
		if tc.Cooldown > 0 {
			tc.Cooldown = max(0, tc.Cooldown-dt)
		}
	}

	if e.playerBubTTL > 0 {
		e.playerBubTTL -= dt
		if e.playerBubTTL <= 0 {
			e.playerBubble = ""
		}
	}

	// 2. Smooth 60fps spring camera
	wantCamX := e.playerX - float32(psViewW)/2
	wantCamY := e.playerY - float32(psViewH)/2
	e.camX += (wantCamX - e.camX) * min(1, dt*8.5)
	e.camY += (wantCamY - e.camY) * min(1, dt*8.5)
	e.clampCamera()
	e.updateNearbyLandmark()

	// 3. Secondary-spring sway for sakura trees, pines & windsock + chimney smoke + petals
	for _, p := range e.props {
		if p.swayAmp > 0 {
			wvx, wvy, _ := e.windAt(p.wx, p.wy)
			tx := wvx * 0.45 * p.swayAmp
			ty := wvy * 0.25 * p.swayAmp
			ax := (tx-p.swayX)*26.0 - p.swayVX*4.8
			ay := (ty-p.swayY)*26.0 - p.swayVY*4.8
			p.swayVX += ax * dt
			p.swayVY += ay * dt
			p.swayX += p.swayVX * dt
			p.swayY += p.swayVY * dt
		}
		if (p.kind == "pierres" || p.kind == "farmhouse" || p.kind == "blacksmith") && e.randF() < dt*3.6 {
			ox, oy, oz := float32(28), float32(4), float32(74)
			if p.kind == "farmhouse" {
				ox, oy, oz = 34, 4, 80
			} else if p.kind == "blacksmith" {
				ox, oy, oz = 0, 2, 72
			}
			e.particles = append(e.particles, psParticle{
				kind:   2,
				wx:     p.wx + ox + (e.randF()-0.5)*4,
				wy:     p.wy + oy,
				wz:     oz,
				vx:     12*e.windStrength() + (e.randF()-0.5)*6,
				vy:     (e.randF() - 0.5) * 4,
				vz:     22 + e.randF()*8,
				maxAge: 2.2 + e.randF()*1.0,
				col:    psRGB{238, 234, 228},
			})
		}
		if p.kind == "sakura" && e.randF() < dt*1.1*max(0.5, e.windStrength()*1.4) && len(e.particles) < 140 {
			e.particles = append(e.particles, psParticle{
				kind:   0,
				wx:     p.wx + (e.randF()-0.5)*52,
				wy:     p.wy + (e.randF()-0.5)*32,
				wz:     36 + e.randF()*28,
				vx:     10*e.windStrength() + e.randF()*8,
				vy:     4 + e.randF()*6,
				vz:     -5.5 - e.randF()*3.0,
				maxAge: 6.0 + e.randF()*3.5,
				phase:  e.randF() * 6.28,
			})
		}
	}

	// 4. Periodic wind ripples in Pelican River & Farm Duck Pond
	if e.randF() < dt*3.6*e.windStrength() && len(e.ripples) < 22 {
		if e.randF() < 0.35 {
			ang := e.randF() * 6.28
			rr := e.randF() * 0.72
			rx := 236.0 + psFastCos(ang)*110.0*rr
			ry := 932.0 + psFastSin(ang)*74.0*rr
			e.ripples = append(e.ripples, psWaterRipple{wx: rx, wy: ry, maxAge: 1.6 + e.randF()*0.8, maxR: 16 + e.randF()*10})
		} else {
			ry := 60 + e.randF()*float32(psWorldH-120)
			rx := streamCenterX(ry) + (e.randF()-0.5)*streamHalfWidth(ry)*1.1
			if !isBridgeFootprint(rx, ry) {
				e.ripples = append(e.ripples, psWaterRipple{wx: rx, wy: ry, maxAge: 1.6 + e.randF()*0.9, maxR: 16 + e.randF()*14})
			}
		}
	}

	// 5. Update NPCs strolling peacefully & auto-speaking when player walks near
	for _, n := range e.npcs {
		if n.bubbleTTL > 0 {
			n.bubbleTTL -= dt
			if n.bubbleTTL <= 0 {
				n.bubble = ""
			}
		}
		if n.aiCooldown > 0 {
			n.aiCooldown = max(0, n.aiCooldown-dt)
		}
		pd := float32(math.Hypot(float64(e.playerX-n.wx), float64(e.playerY-n.wy)))
		if pd < 92 && n.bubble == "" && n.aiCooldown <= 0 && !n.aiPending {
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
		if d < 6 {
			n.pauseTimer = 2.0 + e.randF()*3.5
			for tries := 0; tries < 8; tries++ {
				tx := n.homeX + (e.randF()-0.5)*140
				ty := n.homeY + (e.randF()-0.5)*110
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
				n.walkPhase += dt * 4.8
			} else {
				n.pauseTimer = 1.0
				n.targetX, n.targetY = n.homeX, n.homeY
			}
		}
	}

	// 5a. Update Q-Version Farm Animals (pasture wandering + Duck Pond swimming ripples!)
	for _, an := range e.animals {
		if an.BubbleTTL > 0 {
			an.BubbleTTL -= dt
			if an.BubbleTTL <= 0 {
				an.Bubble = ""
			}
		}
		if an.InPond {
			an.RippleTimer -= dt
			if an.RippleTimer <= 0 {
				an.RippleTimer = 1.1 + e.randF()*0.9
				e.ripples = append(e.ripples, psWaterRipple{wx: an.WX, wy: an.WY + 2, maxAge: 1.4, maxR: 16})
			}
		}
		if an.PauseTimer > 0 {
			an.PauseTimer -= dt
			continue
		}
		dx := an.TargetX - an.WX
		dy := an.TargetY - an.WY
		d := float32(math.Hypot(float64(dx), float64(dy)))
		if d < 6 {
			an.PauseTimer = 1.4 + e.randF()*3.0
			if an.InPond {
				for tries := 0; tries < 8; tries++ {
					ang := e.randF() * 6.28
					rr := 0.15 + e.randF()*0.68
					tx := 236.0 + psFastCos(ang)*104.0*rr
					ty := 932.0 + psFastSin(ang)*68.0*rr
					if farmPondRel(tx, ty) < 0.85 {
						an.TargetX, an.TargetY = tx, ty
						break
					}
				}
			} else {
				for tries := 0; tries < 8; tries++ {
					tx := an.HomeX + (e.randF()-0.5)*180
					ty := an.HomeY + (e.randF()-0.5)*150
					if tx > 80 && tx < 720 && e.canWalk(tx, ty) {
						an.TargetX, an.TargetY = tx, ty
						break
					}
				}
			}
		} else {
			spd := float32(34.0)
			if an.InPond {
				spd = 24.0
			} else if an.Kind == "chick" {
				spd = 42.0
			}
			nx := an.WX + (dx/d)*spd*dt
			ny := an.WY + (dy/d)*spd*dt
			valid := false
			if an.InPond {
				valid = farmPondRel(nx, ny) < 0.88
			} else {
				valid = e.canWalk(nx, ny)
			}
			if valid {
				an.WX, an.WY = nx, ny
				an.Facing = float32(math.Atan2(float64(dy), float64(dx)))
				an.WalkPhase += dt * 7.5
			} else {
				an.PauseTimer = 1.0
				an.TargetX, an.TargetY = an.HomeX, an.HomeY
			}
		}
	}

	// 5b. Smoothly interpolate remote LAN colleagues
	for _, rp := range e.remotePlayers {
		dx := rp.TargetX - rp.X
		dy := rp.TargetY - rp.Y
		rp.X += dx * min(1, dt*10.0)
		rp.Y += dy * min(1, dt*10.0)
		if rp.Moving || (dx*dx+dy*dy) > 4.0 {
			rp.WalkBob += dt * 7.2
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

	// 5c. Advance A2A Courier Cats
	keptC := e.couriers[:0]
	for _, c := range e.couriers {
		if c.incoming {
			c.toX, c.toY = e.playerX+26, e.playerY+8
		}
		dx := c.toX - c.wx
		dy := c.toY - c.wy
		dist := float32(math.Hypot(float64(dx), float64(dy)))
		c.phase += dt * 15.0
		if dist < 18 {
			for i := 0; i < 8; i++ {
				ang := e.randF() * 6.28
				e.particles = append(e.particles, psParticle{
					kind:   0,
					wx:     c.wx,
					wy:     c.wy,
					wz:     20 + e.randF()*12,
					vx:     psFastCos(ang) * 32,
					vy:     psFastSin(ang) * 20,
					vz:     -5.0,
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
				wz:     8,
				vx:     (e.randF() - 0.5) * 12,
				vy:     (e.randF() - 0.5) * 8,
				vz:     20,
				maxAge: 0.45,
				col:    psRGB{255, 224, 118},
			})
		}
		keptC = append(keptC, c)
	}
	e.couriers = keptC

	// 5d. Advance Active Interactive Fishing (bite rhythm!) AND Focus-Timer Fishing
	if e.fishing.active {
		if keyX != 0 || keyY != 0 {
			e.fishing.active = false
			e.fishing.walkingToSpot = false
			e.fishing.biting = false
		} else if e.fishing.walkingToSpot {
			d := float32(math.Hypot(float64(e.playerX-e.fishing.spotX), float64(e.playerY-e.fishing.spotY)))
			if d < 18 || !e.hasTarget {
				e.fishing.walkingToSpot = false
				e.hasTarget = false
				e.playerFacing = float32(math.Atan2(float64(e.fishing.bobberY-e.playerY), float64(e.fishing.bobberX-e.playerX)))
				e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, maxAge: 1.8, maxR: 26})
				if e.fishing.freeMode {
					e.playerBubble = "🎣 抛竿啦！等浮标抖动就点「提杆」～"
					e.fishing.biteWait = 3.2 + e.randF()*3.5
				} else {
					e.playerBubble = "🎣 下竿啦，听着水声专注一会～"
				}
				e.playerBubTTL = 3.2
			}
		} else if e.fishing.freeMode {
			// Active Stardew-style bite-and-reel fishing!
			if e.fishing.biting {
				e.fishing.biteTTL -= dt
				e.fishing.rippleTimer -= dt
				if e.fishing.rippleTimer <= 0 {
					e.fishing.rippleTimer = 0.28
					e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, maxAge: 0.9, maxR: 22})
				}
				if e.fishing.biteTTL <= 0 {
					e.fishing.biting = false
					e.fishing.biteWait = 3.5 + e.randF()*3.5
					e.playerBubble = "哎呀游走啦，继续等下一条～"
					e.playerBubTTL = 2.2
				}
			} else {
				e.fishing.biteWait -= dt
				e.fishing.rippleTimer -= dt
				if e.fishing.rippleTimer <= 0 {
					e.fishing.rippleTimer = 1.8 + e.randF()*1.2
					e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, maxAge: 1.5, maxR: 18})
				}
				if e.fishing.biteWait <= 0 {
					e.fishing.biting = true
					e.fishing.biteTTL = 5.0
					e.fishing.rippleTimer = 0
					e.playerBubble = "❗ 咬钩了！快点「提杆」或按空格！"
					e.playerBubTTL = 4.8
				}
			}
		} else {
			e.fishing.remainSec -= dt
			e.fishing.rippleTimer -= dt
			if e.fishing.rippleTimer <= 0 {
				e.fishing.rippleTimer = 1.6 + e.randF()*1.4
				e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, maxAge: 1.5, maxR: 20})
			}
			if e.fishing.remainSec <= 0 {
				e.fishing.remainSec = 0
				e.fishing.active = false
				e.fishing.completedOnce = true
			}
		}
	}

	// 6. Update particles
	keptP := e.particles[:0]
	for _, pt := range e.particles {
		pt.age += dt
		if pt.age >= pt.maxAge {
			continue
		}
		switch pt.kind {
		case 0:
			wvx, wvy, _ := e.windAt(pt.wx, pt.wy)
			pt.wx += (wvx*2.2 + psFastSin(e.simTime*1.8+pt.phase)*7.0) * dt
			pt.wy += (wvy*1.6 + pt.vy) * dt
			pt.wz += pt.vz * dt
			if pt.wz < 0 {
				pt.wz = 0
				pt.vz = 0
			}
		case 1:
			pt.wx += pt.vx * dt
			pt.wy += pt.vy * dt
			pt.wz += pt.vz * dt
			pt.vz -= 54 * dt
			if pt.wz < 0 {
				pt.wz = 0
				pt.vz = 0
			}
		case 2:
			pt.wx += pt.vx * dt
			pt.wy += pt.vy * dt
			pt.wz += pt.vz * dt
		case 3:
			pt.wx += pt.vx * dt
			pt.wy += pt.vy * dt
			pt.wz += pt.vz * dt
			pt.vz -= 42 * dt
			if pt.wz < 0 {
				pt.wz = 0
				pt.vz = 0
			}
		}
		if pt.wx >= 8 && pt.wx < psWorldW-8 && pt.wy >= 8 && pt.wy < psWorldH-8 {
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

	if len(e.particles) > 280 {
		e.particles = e.particles[len(e.particles)-280:]
	}
	if len(e.ripples) > 36 {
		e.ripples = e.ripples[len(e.ripples)-36:]
	}
}

func (e *psEngine) canWalk(wx, wy float32) bool {
	if wx < 36 || wx >= psWorldW-36 || wy < 64 || wy >= psWorldH-32 {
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
	bestHint := "按 WASD / 方向键，或点击草地、菜地、小动物、垃圾桶与水面互动"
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

// ==================== COZY INTERACTIONS: ANIMALS, FARMING, TRASH & ACTIVE FISHING ====================

func (e *psEngine) placeAnimal(kind string) (string, bool) {
	def := psAnimalDefByKind(kind)
	if len(e.animals) >= 22 {
		// Replace oldest extra animal so pasture stays lively and crisp!
		e.animals = e.animals[1:]
	}
	var wx, wy, hx, hy float32
	if def.InPond {
		ang := e.randF() * 6.28
		rr := 0.2 + e.randF()*0.55
		wx = 236.0 + psFastCos(ang)*100.0*rr
		wy = 932.0 + psFastSin(ang)*64.0*rr
		hx, hy = 236, 932
	} else {
		// Place in the Sunshine Farm pasture (or near farmhouse for cats/dogs!)
		hx, hy = 584, 936
		if strings.HasPrefix(def.Kind, "cat_") || strings.HasPrefix(def.Kind, "dog_") {
			if e.randF() < 0.45 {
				hx, hy = 500, 344 // cozy farmhouse porch yard!
			}
		}
		wx, wy = hx, hy
		for tries := 0; tries < 12; tries++ {
			tx := hx + (e.randF()-0.5)*160
			ty := hy + (e.randF()-0.5)*130
			if e.canWalk(tx, ty) {
				wx, wy = tx, ty
				break
			}
		}
	}
	an := &psFarmAnimal{
		ID:      fmt.Sprintf("ani-%s-%d", def.Kind, len(e.animals)+int(e.rng%1000)),
		Kind:    def.Kind,
		Name:    def.Name,
		WX:      wx,
		WY:      wy,
		HomeX:   hx,
		HomeY:   hy,
		TargetX: wx,
		TargetY: wy,
		Facing:  1.57,
		InPond:  def.InPond,
	}
	e.animals = append(e.animals, an)
	// Celebratory arrival sparkle + walk camera gently toward farm if far? Keep player bubble cheerful!
	for k := 0; k < 8; k++ {
		ang := e.randF() * 6.28
		e.particles = append(e.particles, psParticle{
			kind:   1,
			wx:     wx,
			wy:     wy,
			wz:     12 + e.randF()*8,
			vx:     psFastCos(ang) * 20,
			vy:     psFastSin(ang) * 12,
			vz:     22 + e.randF()*10,
			maxAge: 0.6,
			col:    psRGB{255, 168, 192},
		})
	}
	if def.InPond {
		e.ripples = append(e.ripples, psWaterRipple{wx: wx, wy: wy, maxAge: 1.6, maxR: 26})
		e.playerBubble = def.Icon + " 放了一只「" + def.Name + "」进农场小池塘！"
		e.lastPlayerAction = "往农场小池塘放了一只小鸭子"
	} else {
		e.playerBubble = def.Icon + " 在农场新添了一只「" + def.Name + "」！"
		e.lastPlayerAction = "在农场放了一只可爱的" + def.Name
	}
	e.playerBubTTL = 3.6
	return def.Name, true
}

func (e *psEngine) petAnimal(idx int) string {
	if idx < 0 || idx >= len(e.animals) {
		return ""
	}
	an := e.animals[idx]
	def := psAnimalDefByKind(an.Kind)
	an.PauseTimer = 2.5
	an.Facing = float32(math.Atan2(float64(e.playerY-an.WY), float64(e.playerX-an.WX)))
	line := "开心得原地转圈！"
	if len(def.PetLines) > 0 {
		line = def.PetLines[int(e.rng%uint64(len(def.PetLines)))]
		e.randF()
	}
	an.Bubble = line
	an.BubbleTTL = 4.2
	e.playerBubble = def.Icon + " 摸了摸「" + an.Name + "」～"
	e.playerBubTTL = 2.6
	e.lastPlayerAction = "在农场撸了可爱的" + an.Name
	for k := 0; k < 8; k++ {
		ang := e.randF() * 6.28
		e.particles = append(e.particles, psParticle{
			kind:   1,
			wx:     an.WX + (e.randF()-0.5)*10,
			wy:     an.WY,
			wz:     18 + e.randF()*10,
			vx:     psFastCos(ang) * 16,
			vy:     psFastSin(ang) * 10,
			vz:     26 + e.randF()*10,
			maxAge: 0.7,
			col:    psRGB{255, 134, 162}, // rosy heart-pink sparkles!
		})
	}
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

	for i := 0; i < 12; i++ {
		ang := e.randF() * 6.28
		col := psRGB{248, 214, 108}
		if i%3 == 1 {
			col = psRGB{216, 224, 232}
		} else if i%3 == 2 {
			col = psRGB{246, 168, 186}
		}
		e.particles = append(e.particles, psParticle{
			kind:   1,
			wx:     tc.WX + (e.randF()-0.5)*8,
			wy:     tc.WY + (e.randF()-0.5)*6,
			wz:     24 + e.randF()*6,
			vx:     psFastCos(ang) * (20 + e.randF()*18),
			vy:     psFastSin(ang) * (12 + e.randF()*12),
			vz:     32 + e.randF()*18,
			maxAge: 0.65 + e.randF()*0.25,
			col:    col,
		})
	}
	find := psTrashSurprises[int(e.rng%uint64(len(psTrashSurprises)))]
	e.randF()
	e.playerBubble = "🗑️ " + find
	e.playerBubTTL = 4.2
	e.lastPlayerAction = "刚刚在" + tc.Name + "翻垃圾桶，" + find

	for _, n := range e.npcs {
		d := float32(math.Hypot(float64(n.wx-tc.WX), float64(n.wy-tc.WY)))
		if d < 180 && !n.aiPending {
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
	if bestDist < 56 {
		find := e.rummageTrash(bestIdx)
		return tc.Name + "：" + find, true
	}
	e.targetX = tc.WX
	e.targetY = tc.WY + 24
	if !e.canWalk(e.targetX, e.targetY) {
		e.targetX = tc.WX - 24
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

	if fp.CropIdx < 0 {
		if forceWater {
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
		fp.GrowTimer = 2.6
		for k := 0; k < 6; k++ {
			ang := e.randF() * 6.28
			e.particles = append(e.particles, psParticle{
				kind:   1,
				wx:     fp.WX + (e.randF()-0.5)*10,
				wy:     fp.WY + (e.randF()-0.5)*8,
				wz:     4,
				vx:     psFastCos(ang) * 18,
				vy:     psFastSin(ang) * 12,
				vz:     22 + e.randF()*10,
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
	if fp.Stage < 2 || forceWater {
		e.wateringTTL = 1.15
		e.wateringX, e.wateringY = fp.WX, fp.WY
		alreadyWatered := fp.Watered
		fp.Watered = true
		if fp.Stage < 2 {
			if alreadyWatered {
				fp.GrowTimer = 0.35
			} else {
				fp.GrowTimer = 2.6
			}
		}
		for k := 0; k < 10; k++ {
			ang := e.randF() * 6.28
			e.particles = append(e.particles, psParticle{
				kind:   3,
				wx:     fp.WX + (e.randF()-0.5)*14,
				wy:     fp.WY + (e.randF()-0.5)*10,
				wz:     16 + e.randF()*8,
				vx:     psFastCos(ang) * 14,
				vy:     psFastSin(ang) * 10,
				vz:     -24 - e.randF()*12,
				maxAge: 0.48,
				col:    psRGB{122, 222, 255},
			})
		}
		e.playerBubble = "💧 给「" + def.Name + "」浇了清凉的井水～"
		e.playerBubTTL = 3.2
		e.lastPlayerAction = "在阳光农场给" + def.Name + "浇水"
		return "浇水" + def.Name
	}

	fp.CropIdx = -1
	fp.Stage = 0
	fp.Watered = false
	fp.GrowTimer = 0
	for k := 0; k < 12; k++ {
		ang := e.randF() * 6.28
		kind := uint8(1)
		col := psRGB{255, 224, 96}
		if def.IsFlower {
			kind = 0
		} else if k%2 == 1 {
			col = psRGB{144, 218, 108}
		}
		e.particles = append(e.particles, psParticle{
			kind:   kind,
			wx:     fp.WX + (e.randF()-0.5)*12,
			wy:     fp.WY + (e.randF()-0.5)*8,
			wz:     12 + e.randF()*12,
			vx:     psFastCos(ang) * 28,
			vy:     psFastSin(ang) * 18,
			vz:     24 + e.randF()*12,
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
	if bestDist < 54 {
		return e.interactFarmPlot(bestIdx, false), true
	}
	e.targetX = fp.WX
	e.targetY = fp.WY + 20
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
	if bestDist < 54 {
		return e.interactFarmPlot(bestIdx, true), true
	}
	e.targetX = fp.WX
	e.targetY = fp.WY + 20
	e.hasTarget = true
	e.targetRingAge = 0.9
	e.pendingActionKind = "water_plot"
	e.pendingActionIdx = bestIdx
	e.playerBubble = "提着小蓝水壶去浇地～"
	e.playerBubTTL = 2.6
	return "前往浇水", true
}

// clickWorld handles a user click at logical pixel (sx, sy) on the 960x540 view.
func (e *psEngine) clickWorld(sx, sy float32) {
	wx := e.camX + sx
	wy := e.camY + sy
	if wx < 24 || wx >= psWorldW-24 || wy < 24 || wy >= psWorldH-24 {
		return
	}
	// 1. Click a Q-version farm animal -> pet it!
	for i, an := range e.animals {
		if math.Abs(float64(wx-an.WX)) <= 18 && wy >= an.WY-28 && wy <= an.WY+14 {
			if an.InPond || float32(math.Hypot(float64(e.playerX-an.WX), float64(e.playerY-an.WY))) < 78 {
				e.petAnimal(i)
				return
			}
			e.targetX = an.WX
			e.targetY = an.WY + 20
			e.hasTarget = true
			e.targetRingAge = 0.85
			e.pendingActionKind = "pet_animal"
			e.pendingActionIdx = i
			return
		}
	}
	// 2. Click a galvanized Trash Can -> rummage!
	for i, tc := range e.trashCans {
		if math.Abs(float64(wx-tc.WX)) <= 20 && wy >= tc.WY-34 && wy <= tc.WY+16 {
			if float32(math.Hypot(float64(e.playerX-tc.WX), float64(e.playerY-tc.WY))) < 64 {
				e.rummageTrash(i)
				return
			}
			e.targetX = tc.WX
			e.targetY = tc.WY + 24
			if !e.canWalk(e.targetX, e.targetY) {
				e.targetX = tc.WX - 24
				e.targetY = tc.WY
			}
			e.hasTarget = true
			e.targetRingAge = 0.85
			e.pendingActionKind = "trash"
			e.pendingActionIdx = i
			return
		}
	}
	// 3. Click a Sunshine Farm tilled soil plot -> plant/water/harvest!
	for i, fp := range e.farmPlots {
		if math.Abs(float64(wx-fp.WX)) <= 18 && math.Abs(float64(wy-fp.WY)) <= 18 {
			if float32(math.Hypot(float64(e.playerX-fp.WX), float64(e.playerY-fp.WY))) < 68 {
				e.interactFarmPlot(i, false)
				return
			}
			e.targetX = fp.WX
			e.targetY = fp.WY + 20
			e.hasTarget = true
			e.targetRingAge = 0.85
			e.pendingActionKind = "farm_plot"
			e.pendingActionIdx = i
			return
		}
	}
	// 4. Click water -> if actively fishing & biting, reel in! Otherwise skip a pebble!
	ix, iy := int(wx), int(wy)
	if e.mask[iy*psWorldW+ix] == psMaskWater {
		if e.fishing.active && !e.fishing.walkingToSpot && e.fishing.freeMode {
			e.reelInFishing(nil)
			return
		}
		e.ripples = append(e.ripples, psWaterRipple{wx: wx, wy: wy, maxAge: 1.9, maxR: 34})
		e.ripples = append(e.ripples, psWaterRipple{wx: wx + 6, wy: wy - 4, age: -0.22, maxAge: 1.7, maxR: 24})
		e.playerBubble = "噗通～水波好清澈！"
		e.playerBubTTL = 3.2
		e.lastPlayerAction = "在水边打水漂"
		return
	}
	e.pendingActionKind = ""
	e.targetX = wx
	e.targetY = wy
	e.hasTarget = true
	e.targetRingAge = 0.85
}

func (e *psEngine) triggerWave() {
	// If actively fishing, pressing Space/E reels in immediately!
	if e.fishing.active && !e.fishing.walkingToSpot && e.fishing.freeMode {
		e.reelInFishing(nil)
		return
	}
	e.playerBubble = "今天的微风真舒服～"
	e.playerBubTTL = 3.2
	for i := 0; i < 12; i++ {
		ang := e.randF() * 6.28
		e.particles = append(e.particles, psParticle{
			kind:   0,
			wx:     e.playerX + psFastCos(ang)*12,
			wy:     e.playerY + psFastSin(ang)*8,
			wz:     24 + e.randF()*16,
			vx:     psFastCos(ang)*28 + 16*e.windStrength(),
			vy:     psFastSin(ang) * 16,
			vz:     -5.5 - e.randF()*4,
			maxAge: 3.8 + e.randF()*2,
			phase:  e.randF() * 6.28,
		})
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
			e.pendingActionKind = ""
			return lm.name, true
		}
	}
	return "", false
}

// ==================== PURE-GO 960x540 60FPS PARALLEL PIXEL RENDERER ====================

func (e *psEngine) render() {
	e.clampCamera()
	camX := max(0, min(psWorldW-psViewW, int(e.camX+0.5)))
	camY := max(0, min(psWorldH-psViewH, int(e.camY+0.5)))
	pix := e.fb.Pix
	depth := e.depth
	lightMap := e.lightMap

	tintR, tintG, tintB, nightAmt, lampAmt := e.atmosphereColors()
	simT := e.simTime
	flowOff := int(simT * 24.0)

	// 1. 4-worker parallel blit of 960x540 ground, 5-layer river/pond, Bayer cloud shadows & Image-3 Night Light Pools!
	const workers = 4
	rowsPerWorker := psViewH / workers
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		sy0 := w * rowsPerWorker
		sy1 := sy0 + rowsPerWorker
		if w == workers-1 {
			sy1 = psViewH
		}
		go func(yStart, yEnd int) {
			defer wg.Done()
			for sy := yStart; sy < yEnd; sy++ {
				wy := camY + sy
				fwy := float32(wy)
				rowBase := sy * psViewW
				wRowBase := wy * psWorldW
				groundD := fwy * psCosE
				for sx := 0; sx < psViewW; sx++ {
					wx := camX + sx
					pIdx := rowBase + sx
					wIdx := wRowBase + wx
					depth[pIdx] = groundD

					tOff := wIdx * 4
					r := float32(e.terrain[tOff+0])
					g := float32(e.terrain[tOff+1])
					b := float32(e.terrain[tOff+2])

					isWater := e.mask[wIdx] == psMaskWater
					if isWater {
						wd := e.waterD[wIdx]
						flowY := wy - flowOff
						if wd >= 2 && (flowY%12 == 0) {
							seg := (wx + (flowY/12)*19) / 10
							if psHash2(seg, flowY/12)%100 < 24 {
								r += 78
								g += 102
								b += 102
							}
						} else if wd == 1 {
							foam := psFastSin(fwy*0.22 - simT*4.2 + float32(wx)*0.10)
							if foam > 0.62 {
								r += 58
								g += 72
								b += 72
							}
						}
					}

					// Stepped cloud shadows during daytime (fades out cleanly at night)
					if nightAmt < 0.6 {
						sh := e.cloudShadow(float32(wx), fwy) * (1.0 - nightAmt)
						if sh > 0 {
							bayer := float32(psBayer4x4[wy&3][wx&3]) / 16.0
							if sh > bayer {
								r *= 0.75
								g *= 0.80
								b *= 0.89
							}
						}
					}

					lm := float32(lightMap[wIdx]) * 0.01
					r, g, b = applyDayNightPixel(r, g, b, tintR, tintG, tintB, nightAmt, lampAmt, lm, isWater)

					o := pIdx * 4
					pix[o+0] = psClampU8(r)
					pix[o+1] = psClampU8(g)
					pix[o+2] = psClampU8(b)
					pix[o+3] = 255
				}
			}
		}(sy0, sy1)
	}
	wg.Wait()

	// 1b. Paint Sunshine Farm's 24 high-res furrowed tilled soil plots!
	e.renderFarmSoilPlots(camX, camY, tintR, tintG, tintB, nightAmt, lampAmt)

	// 2. Render concentric white-cyan water ripples STRICTLY inside water mask ("零水上岸")!
	for _, rp := range e.ripples {
		if rp.age < 0 {
			continue
		}
		p := rp.age / rp.maxAge
		rad := 4.0 + rp.maxR*p
		fade := 1.0 - p
		for a := 0; a < 36; a++ {
			ang := float32(a) * (2 * math.Pi / 36.0)
			wx := int(rp.wx + psFastCos(ang)*rad)
			wy := int(rp.wy + psFastSin(ang)*rad*0.72)
			if wx < camX || wx >= camX+psViewW || wy < camY || wy >= camY+psViewH {
				continue
			}
			if e.mask[wy*psWorldW+wx] != psMaskWater {
				continue
			}
			sx, sy := wx-camX, wy-camY
			o := (sy*psViewW + sx) * 4
			mix := fade * 0.82
			pix[o+0] = psClampU8(float32(pix[o+0])*(1-mix) + 224*mix)
			pix[o+1] = psClampU8(float32(pix[o+1])*(1-mix) + 248*mix)
			pix[o+2] = psClampU8(float32(pix[o+2])*(1-mix) + 255*mix)
		}
	}

	// 3. Soft Bayer-dithered ground shadows (subtle during day, dimmed at night)
	if nightAmt < 0.75 {
		for _, pr := range e.props {
			if pr.kind == "bridge" || pr.model == nil {
				continue
			}
			e.drawGroundShadow(camX, camY, pr.wx+6, pr.wy+4, float32(pr.model.radX)*0.85, float32(pr.model.radY)*0.75)
		}
		e.drawGroundShadow(camX, camY, e.playerX+2, e.playerY+2, 11, 7)
		for _, n := range e.npcs {
			e.drawGroundShadow(camX, camY, n.wx+2, n.wy+2, 9, 6)
		}
		for _, an := range e.animals {
			if !an.InPond {
				e.drawGroundShadow(camX, camY, an.WX+2, an.WY+2, 8, 5)
			}
		}
	}

	// 4. Destination click-to-walk subtle golden pixel ring
	if e.hasTarget || e.targetRingAge > 0 {
		rad := 8.0 + (1.0-min(1, e.targetRingAge))*6.0
		for a := 0; a < 20; a++ {
			ang := float32(a) * (2 * math.Pi / 20.0)
			sx := int(e.targetX+psFastCos(ang)*rad) - camX
			sy := int(e.targetY+psFastSin(ang)*rad*0.7) - camY
			if sx >= 0 && sx < psViewW && sy >= 0 && sy < psViewH {
				o := (sy*psViewW + sx) * 4
				pix[o+0], pix[o+1], pix[o+2] = 250, 224, 118
			}
		}
	}

	// 5. Render visible high-res directional grass blades into shared depth buffer!
	minBand := max(0, (camY-20)/24)
	maxBand := min(len(e.grassBands)-1, (camY+psViewH+20)/24)
	for b := minBand; b <= maxBand; b++ {
		for _, g := range e.grassBands[b] {
			wx := int(g.wx)
			wy := int(g.wy)
			if wx < camX-14 || wx >= camX+psViewW+14 || wy < camY-10 || wy >= camY+psViewH+20 {
				continue
			}
			fwx, fwy := float32(wx), float32(wy)
			wvx, wvy, crest := e.windAt(fwx, fwy)
			natTilt := float32(int(g.phase%7)-3) * 0.28
			fl := psFastSin(simT*1.9+float32(g.phase)*0.12) * 0.45
			bendX := natTilt + wvx*0.78 + fl
			bendY := wvy * 0.35

			inShadow := nightAmt < 0.6 && (e.cloudShadow(fwx, fwy)*(1.0-nightAmt) > float32(psBayer4x4[wy&3][wx&3])/16.0)
			lm := float32(lightMap[wy*psWorldW+wx]) * 0.01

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
				d := fwy*psCosE + float32(step)*psSinE
				pIdx := sy*psViewW + sx
				if d < depth[pIdx] {
					continue
				}
				depth[pIdx] = d

				var cr, cg, cb float32
				if frac < 0.42 {
					cr = 26 + clump*0.6
					cg = 88 + clump*1.1
					cb = 56 + clump*0.4
				} else {
					t := (frac - 0.42) / 0.58
					cr = 58 + t*64 + clump*0.9
					cg = 148 + t*48 + clump*1.2
					cb = 62 + t*14 + clump*0.3
					if crest > 0.18 && !inShadow && nightAmt < 0.5 {
						k := crest * t * 0.85 * (1.0 - nightAmt)
						cr += k * 102
						cg += k * 70
						cb += k * 16
					}
				}
				if step == h && g.flower > 0 {
					switch g.flower {
					case 1:
						cr, cg, cb = 250, 246, 232
					case 2:
						cr, cg, cb = 164, 206, 248
					case 3:
						cr, cg, cb = 248, 214, 96
					}
				}
				if inShadow {
					cr *= 0.70
					cg *= 0.78
					cb *= 0.89
				}
				cr, cg, cb = applyDayNightPixel(cr, cg, cb, tintR, tintG, tintB, nightAmt, lampAmt, lm, false)

				o := pIdx * 4
				pix[o+0] = psClampU8(cr)
				pix[o+1] = psClampU8(cg)
				pix[o+2] = psClampU8(cb)
				pix[o+3] = 255
			}
		}
	}

	// 6. Render 2x-HD Voxel Props (Buildings, Bridges, Sakura, Pines, Lamps, Windsock, Barn, Greenhouse, Museum...)
	for _, pr := range e.props {
		if pr.model == nil {
			continue
		}
		if int(pr.wx)+pr.model.radX+36 < camX || int(pr.wx)-pr.model.radX-36 > camX+psViewW ||
			int(pr.wy)+pr.model.radY+40 < camY || int(pr.wy)-pr.model.radY-120 > camY+psViewH {
			continue
		}
		e.renderVoxelModel(camX, camY, pr.wx, pr.wy, 0, pr.model, 0, pr.swayX, pr.swayY, tintR, tintG, tintB, nightAmt, lampAmt)
	}

	// 6b. Render 2x-HD Crops & Flower Bouquets + 4 Interactive Metal Trash Cans
	for _, fp := range e.farmPlots {
		if fp.CropIdx < 0 || fp.CropIdx >= len(e.cropModels) {
			continue
		}
		st := max(0, min(2, fp.Stage))
		m := e.cropModels[fp.CropIdx][st]
		if m == nil {
			continue
		}
		if int(fp.WX)+28 < camX || int(fp.WX)-28 > camX+psViewW || int(fp.WY)+28 < camY || int(fp.WY)-48 > camY+psViewH {
			continue
		}
		wvx, _, _ := e.windAt(fp.WX, fp.WY)
		sway := wvx * 0.22
		if psCropCatalog[fp.CropIdx].IsFlower {
			sway *= 1.45
		}
		e.renderVoxelModel(camX, camY, fp.WX, fp.WY, 0, m, 0, sway, 0, tintR, tintG, tintB, nightAmt, lampAmt)
	}
	for _, tc := range e.trashCans {
		if int(tc.WX)+24 < camX || int(tc.WX)-24 > camX+psViewW || int(tc.WY)+24 < camY || int(tc.WY)-48 > camY+psViewH {
			continue
		}
		if nightAmt < 0.75 {
			e.drawGroundShadow(camX, camY, tc.WX+2, tc.WY+2, 10, 6)
		}
		m := e.trashClosedModel
		if tc.LidOpenTTL > 0 {
			m = e.trashOpenModel
		}
		e.renderVoxelModel(camX, camY, tc.WX, tc.WY, 0, m, 0, 0, 0, tintR, tintG, tintB, nightAmt, lampAmt)
	}

	// 6c. Render Q-Version Outlined Farm Animals (Cats, Dogs, Pigs, Sheep, Chicks & Swimming Ducks!)
	for _, an := range e.animals {
		m := e.animalModels[an.Kind]
		if m == nil {
			continue
		}
		if int(an.WX)+28 < camX || int(an.WX)-28 > camX+psViewW || int(an.WY)+28 < camY || int(an.WY)-48 > camY+psViewH {
			continue
		}
		bob := float32(0)
		if an.PauseTimer <= 0 {
			if an.InPond {
				bob = psFastSin(simT*4.0+an.WX*0.1) * 1.2
			} else if int(an.WalkPhase)&1 == 1 {
				bob = 2.0
			}
		}
		e.renderOutlinedVoxelModel(camX, camY, an.WX, an.WY, bob, m, an.Facing, tintR, tintG, tintB, nightAmt, lampAmt)
	}

	// 7. Render Stripe-Free Articulated Outlined NPCs, Remote Colleagues & A2A Courier Cat
	for _, n := range e.npcs {
		e.renderCharacter(camX, camY, n.wx, n.wy, e.charModels[psMod(n.outfit, len(e.charModels))], n.facing, n.walkPhase, n.pauseTimer <= 0, false, tintR, tintG, tintB, nightAmt, lampAmt)
	}
	for _, rp := range e.remotePlayers {
		if nightAmt < 0.75 {
			e.drawGroundShadow(camX, camY, rp.X+2, rp.Y+2, 12, 7)
		}
		e.renderCharacter(camX, camY, rp.X, rp.Y, e.charModels[psMod(rp.Outfit, len(e.charModels))], rp.Facing, rp.WalkBob, rp.Moving, false, tintR, tintG, tintB, nightAmt, lampAmt)
		if rp.Fishing {
			e.renderFishingRodAndBobber(camX, camY, rp.X, rp.Y, streamCenterX(rp.Y)-4, rp.Y, false)
		}
	}
	for _, c := range e.couriers {
		bob := float32(math.Abs(math.Sin(float64(c.phase)))) * 4.0
		ang := float32(math.Atan2(float64(c.toY-c.wy), float64(c.toX-c.wx)))
		e.renderOutlinedVoxelModel(camX, camY, c.wx, c.wy, bob, e.catModel, ang, tintR, tintG, tintB, nightAmt, lampAmt)
		e.renderFloatingEnvelope(camX, camY, c.wx, c.wy, 26+bob)
	}

	// 8. Render Playable Character (YOU!) + Fishing Rod / Watering Can
	playerMoving := (e.playerVX*e.playerVX + e.playerVY*e.playerVY) > 10
	e.renderCharacter(camX, camY, e.playerX, e.playerY, e.charModels[psMod(e.playerOutfit, len(e.charModels))], e.playerFacing, e.playerBob, playerMoving, true, tintR, tintG, tintB, nightAmt, lampAmt)
	if e.fishing.active && !e.fishing.walkingToSpot {
		e.renderFishingRodAndBobber(camX, camY, e.playerX, e.playerY, e.fishing.bobberX, e.fishing.bobberY, e.fishing.biting)
	}
	if e.wateringTTL > 0 {
		e.renderWateringCan(camX, camY, e.playerX, e.playerY, e.wateringX, e.wateringY)
	}

	// 9. Render Depth-Sorted Particles (Sakura Petals, Confetti, Heart Sparkles, Smoke, Water Droplets)
	for _, pt := range e.particles {
		sx := int(pt.wx) - camX
		sy := int(pt.wy-pt.wz) - camY
		if sx < 2 || sx >= psViewW-2 || sy < 2 || sy >= psViewH-2 {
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
		case 0:
			if nightAmt > 0.5 {
				col = psRGB{196, 152, 206}
			} else if e.cloudShadow(pt.wx, pt.wy) > 0.35 {
				col = psRGB{164, 126, 178}
			} else if psFastSin(simT*6+pt.phase) > 0 {
				col = psRGB{255, 242, 248}
			} else {
				col = psRGB{250, 188, 210}
			}
		case 1, 3:
			col = pt.col
		case 2:
			fade := 1.0 - pt.age/pt.maxAge
			o := pIdx * 4
			col = psMixRGB(psRGB{pix[o], pix[o+1], pix[o+2]}, pt.col, fade*0.62)
		}
		pr, pg, pb := float32(col.R)*tintR, float32(col.G)*tintG, float32(col.B)*tintB
		if nightAmt > 0.3 && pt.kind != 1 {
			pr *= 1.0 - nightAmt*0.45
			pg *= 1.0 - nightAmt*0.40
			pb *= 1.0 - nightAmt*0.20
		}
		r8, g8, b8 := psClampU8(pr), psClampU8(pg), psClampU8(pb)
		// Crisp 2x2 particle dot for 960x540 readability
		for dy := 0; dy <= 1; dy++ {
			for dx := 0; dx <= 1; dx++ {
				if pt.kind == 3 && dy == 1 && dx == 1 {
					continue
				}
				o := ((sy+dy)*psViewW + (sx + dx)) * 4
				pix[o+0], pix[o+1], pix[o+2], pix[o+3] = r8, g8, b8, 255
			}
		}
	}

	// 10. Drifting warm-gold Fireflies at Night (Image 3 atmosphere!)
	if nightAmt > 0.38 {
		e.renderFireflies(camX, camY, nightAmt)
	}

	// 11. Diagonal pixel raindrops during Sakura Rain
	if e.rainIntensity > 0.05 {
		e.renderRainStreaks()
	}
}

func (e *psEngine) renderFireflies(camX, camY int, nightAmt float32) {
	pix := e.fb.Pix
	t := e.simTime
	for _, ff := range e.fireflies {
		wx := ff.wx + psFastSin(t*ff.speed+ff.phase)*28.0
		wy := ff.wy + psFastCos(t*ff.speed*0.8+ff.phase)*18.0
		wz := ff.wz + psFastSin(t*2.1+ff.phase)*6.0
		sx := int(wx) - camX
		sy := int(wy-wz) - camY
		if sx < 3 || sx >= psViewW-3 || sy < 3 || sy >= psViewH-3 {
			continue
		}
		glow := (0.45 + 0.55*psFastSin(t*3.6+ff.phase*2.0)) * nightAmt
		if glow < 0.15 {
			continue
		}
		// Soft 5x5 warm firefly halo + bright 2x2 golden core
		for dy := -2; dy <= 2; dy++ {
			for dx := -2; dx <= 2; dx++ {
				d2 := dx*dx + dy*dy
				if d2 > 5 {
					continue
				}
				a := glow * 0.35
				if d2 <= 1 {
					a = glow * 0.92
				}
				o := ((sy+dy)*psViewW + (sx + dx)) * 4
				pix[o+0] = psClampU8(float32(pix[o+0])*(1-a) + 255*a)
				pix[o+1] = psClampU8(float32(pix[o+1])*(1-a) + 236*a)
				pix[o+2] = psClampU8(float32(pix[o+2])*(1-a) + 122*a)
			}
		}
	}
}

func (e *psEngine) renderFarmSoilPlots(camX, camY int, tintR, tintG, tintB, nightAmt, lampAmt float32) {
	pix := e.fb.Pix
	lightMap := e.lightMap
	for _, fp := range e.farmPlots {
		cx := int(fp.WX+0.5) - camX
		cy := int(fp.WY+0.5) - camY
		if cx < -18 || cx > psViewW+18 || cy < -18 || cy > psViewH+18 {
			continue
		}
		soilA, soilB, rim := psRGB{164, 108, 62}, psRGB{134, 84, 48}, psRGB{94, 58, 36}
		if fp.Watered {
			soilA, soilB, rim = psRGB{94, 60, 40}, psRGB{70, 44, 30}, psRGB{50, 32, 22}
		}
		wcx := max(0, min(psWorldW-1, int(fp.WX)))
		wcy := max(0, min(psWorldH-1, int(fp.WY)))
		lm := float32(lightMap[wcy*psWorldW+wcx]) * 0.01

		for dy := -13; dy <= 13; dy++ {
			sy := cy + dy
			if sy < 0 || sy >= psViewH {
				continue
			}
			for dx := -15; dx <= 15; dx++ {
				sx := cx + dx
				if sx < 0 || sx >= psViewW {
					continue
				}
				if (dx <= -14 || dx >= 14) && (dy <= -12 || dy >= 12) {
					continue
				}
				c := soilA
				if dx <= -14 || dx >= 14 || dy <= -12 || dy >= 12 {
					c = rim
				} else if dy%5 == 0 {
					c = soilB
				} else if fp.Watered && (dx+dy)%9 == 0 {
					c = psRGB{126, 94, 76}
				}
				rr, gg, bb := applyDayNightPixel(float32(c.R), float32(c.G), float32(c.B), tintR, tintG, tintB, nightAmt, lampAmt, lm, false)
				o := (sy*psViewW + sx) * 4
				pix[o+0] = psClampU8(rr)
				pix[o+1] = psClampU8(gg)
				pix[o+2] = psClampU8(bb)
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
	cx := int(px+dirX*13+0.5) - camX
	cy := int(py-16+0.5) - camY
	d := (py+4)*psCosE + 20*psSinE
	put2 := func(dx, dy int, r, g, b uint8) {
		for oy := 0; oy <= 1; oy++ {
			for ox := 0; ox <= 1; ox++ {
				sx, sy := cx+dx*2+ox, cy+dy*2+oy
				if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
					continue
				}
				pIdx := sy*psViewW + sx
				if d < depth[pIdx] {
					continue
				}
				depth[pIdx] = d
				o := pIdx * 4
				pix[o+0], pix[o+1], pix[o+2], pix[o+3] = r, g, b, 255
			}
		}
	}
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			if dy == -2 || dy == 2 || dx == -2 || dx == 2 {
				put2(dx, dy, 40, 74, 108)
			} else if dy == -1 {
				put2(dx, dy, 132, 206, 248)
			} else {
				put2(dx, dy, 74, 158, 218)
			}
		}
	}
	sDir := int(dirX)
	put2(sDir*3, 0, 74, 158, 218)
	put2(sDir*4, 1, 226, 196, 102)
	put2(sDir*4, 2, 144, 228, 255)
	put2(-sDir*3, -1, 40, 74, 108)
}

func (e *psEngine) renderRainStreaks() {
	pix := e.fb.Pix
	alpha := e.rainIntensity * 0.45
	for _, rd := range e.rainDrops {
		steps := int(rd.length)
		for i := 0; i < steps; i++ {
			sx := int(rd.sx + float32(i)*0.22)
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
			strength := (1.0 - d) * 0.60
			if strength <= float32(psBayer4x4[wy&3][wx&3])/16.0 {
				continue
			}
			o := (sy*psViewW + sx) * 4
			pix[o+0] = uint8(float32(pix[o+0]) * 0.70)
			pix[o+1] = uint8(float32(pix[o+1]) * 0.74)
			pix[o+2] = uint8(float32(pix[o+2]) * 0.82)
		}
	}
}

func (e *psEngine) renderVoxelModel(camX, camY int, wx, wy, wz float32, m *psVoxelModel, rotRad, swayX, swayY, tintR, tintG, tintB, nightAmt, lampAmt float32) {
	pix := e.fb.Pix
	depth := e.depth
	cosR := float32(1)
	sinR := float32(0)
	rotated := rotRad != 0
	if rotated {
		cosR = psFastCos(rotRad)
		sinR = psFastSin(rotRad)
	}
	inCloud := nightAmt < 0.5 && e.cloudShadow(wx, wy) > 0.45
	wcx := max(0, min(psWorldW-1, int(wx)))
	wcy := max(0, min(psWorldH-1, int(wy)))
	lm := float32(e.lightMap[wcy*psWorldW+wcx]) * 0.01

	for _, v := range m.voxels {
		vx := float32(v.dx)
		vy := float32(v.dy)
		if rotated {
			rx := vx*cosR - vy*sinR
			ry := vx*sinR + vy*cosR
			vx, vy = rx, ry
		}
		vz := wz + float32(v.dz)
		if swayX != 0 || swayY != 0 {
			hf := max(0, float32(v.dz)-8) / 52.0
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
		d := pwY*psCosE + vz*psSinE
		pIdx := sy*psViewW + sx
		if d < depth[pIdx] {
			continue
		}
		depth[pIdx] = d

		r, g, b := float32(v.col.R), float32(v.col.G), float32(v.col.B)
		if v.mat != 2 {
			shade := float32(1.0)
			if v.mat == 3 {
				if v.dx < 0 || v.dy < 0 {
					shade += 0.07
				} else if v.dx > 0 && v.dy > 0 {
					shade -= 0.10
				}
			} else {
				if v.dx < 0 || v.dy < 0 {
					shade += 0.03
				} else if v.dx > 0 && v.dy > 0 {
					shade -= 0.04
				}
			}
			if inCloud {
				shade *= 0.84
				b *= 1.06
			}
			r, g, b = applyDayNightPixel(r*shade, g*shade, b*shade, tintR, tintG, tintB, nightAmt, lampAmt, lm, false)
		} else {
			// Emissive warm cottage windows & streetlamp bulbs GLOW brightly at sunset & night!
			if nightAmt > 0.15 || lampAmt > 0.35 {
				boost := 1.0 + 0.18*max(nightAmt, lampAmt)
				r = min(255, r*boost)
				g = min(255, g*boost*0.97)
			}
		}

		o := pIdx * 4
		pix[o+0] = psClampU8(r)
		pix[o+1] = psClampU8(g)
		pix[o+2] = psClampU8(b)
		pix[o+3] = 255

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

// ==================== MULTIPLAYER, A2A COURIER & ACTIVE FISHING ====================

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
			rp = &psRemotePlayer{ID: w.ID, X: w.X, Y: w.Y}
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
		e.ripples = append(e.ripples, psWaterRipple{wx: ev.X, wy: ev.Y, maxAge: 1.9, maxR: 32})
		e.ripples = append(e.ripples, psWaterRipple{wx: ev.X + 6, wy: ev.Y - 4, age: -0.2, maxAge: 1.6, maxR: 22})
	case "wave":
		for i := 0; i < 10; i++ {
			ang := e.randF() * 6.28
			e.particles = append(e.particles, psParticle{
				kind:   0,
				wx:     ev.X + psFastCos(ang)*12,
				wy:     ev.Y + psFastSin(ang)*8,
				wz:     24 + e.randF()*16,
				vx:     psFastCos(ang)*26 + 16*e.windStrength(),
				vy:     psFastSin(ang) * 16,
				vz:     -5.5 - e.randF()*4,
				maxAge: 3.6 + e.randF()*2,
				phase:  e.randF() * 6.28,
			})
		}
	}
}

func (e *psEngine) spawnA2ACourier(peerName, subject string, incoming bool) {
	if strings.TrimSpace(peerName) == "" {
		peerName = "局域网伙伴"
	}
	if rs := []rune(subject); len(rs) > 18 {
		subject = string(rs[:18]) + "…"
	}
	var startX, startY, toX, toY float32
	if incoming {
		startX = streamCenterX(468) + 56
		startY = 468
		toX = e.playerX + 26
		toY = e.playerY + 8
	} else {
		startX = e.playerX + 16
		startY = e.playerY + 4
		toX = streamCenterX(468) + 64
		toY = 468
	}
	e.couriers = append(e.couriers, &psCourier{
		wx:       startX,
		wy:       startY,
		toX:      toX,
		toY:      toY,
		speed:    192.0,
		incoming: incoming,
		peerName: peerName,
		subject:  subject,
	})
	if len(e.couriers) > 4 {
		e.couriers = e.couriers[len(e.couriers)-4:]
	}
}

// pickNearestFishingBank picks either the Farm Duck Pond wooden jetty (when on
// the farm) or Pelican River's sunny bank (when in Pelican Town).
func (e *psEngine) pickNearestFishingBank() (spotX, spotY, bobX, bobY float32, spotName string) {
	pondSpotX, pondSpotY := float32(236), float32(832)
	riverSpotY := float32(668)
	riverSpotX := streamCenterX(riverSpotY) - streamHalfWidth(riverSpotY) - 22
	dPond := float32(math.Hypot(float64(e.playerX-pondSpotX), float64(e.playerY-pondSpotY)))
	dRiver := float32(math.Hypot(float64(e.playerX-riverSpotX), float64(e.playerY-riverSpotY)))
	if dPond < dRiver {
		return pondSpotX, pondSpotY, 236, 892, "农场池塘"
	}
	return riverSpotX, riverSpotY, streamCenterX(riverSpotY) - 4, riverSpotY, "鹈鹕河畔"
}

// startActiveFishing lets the player immediately walk to the nearest water bank
// (Farm Pond or Pelican River) and cast their fishing rod for interactive bite fishing!
func (e *psEngine) startActiveFishing() string {
	sx, sy, bx, by, name := e.pickNearestFishingBank()
	e.fishing.active = true
	e.fishing.walkingToSpot = true
	e.fishing.freeMode = true
	e.fishing.biting = false
	e.fishing.biteWait = 3.5
	e.fishing.biteTTL = 0
	e.fishing.totalSec = 0
	e.fishing.remainSec = 0
	e.fishing.spotX, e.fishing.spotY = sx, sy
	e.fishing.bobberX, e.fishing.bobberY = bx, by
	e.fishing.rippleTimer = 0.8
	e.fishing.completedOnce = false
	e.targetX, e.targetY = sx, sy
	e.hasTarget = true
	e.targetRingAge = 0.9
	e.pendingActionKind = ""
	e.playerBubble = "去" + name + "甩杆钓鱼啦～"
	e.playerBubTTL = 3.0
	e.lastPlayerAction = "去" + name + "钓鱼"
	return name
}

// startFishing walks the player to the nearest bank for a timed focus-fishing session.
func (e *psEngine) startFishing(durationSec int) {
	if durationSec < 5 {
		durationSec = 10
	}
	sx, sy, bx, by, name := e.pickNearestFishingBank()
	e.fishing.active = true
	e.fishing.walkingToSpot = true
	e.fishing.freeMode = false
	e.fishing.biting = false
	e.fishing.totalSec = float32(durationSec)
	e.fishing.remainSec = float32(durationSec)
	e.fishing.spotX, e.fishing.spotY = sx, sy
	e.fishing.bobberX, e.fishing.bobberY = bx, by
	e.fishing.rippleTimer = 0.8
	e.fishing.completedOnce = false
	e.targetX, e.targetY = sx, sy
	e.hasTarget = true
	e.targetRingAge = 0.9
	e.pendingActionKind = ""
	e.playerBubble = "去" + name + "支起鱼竿专注一会～"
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
	"🐡 圆滚滚河豚",
}

func (e *psEngine) reelInFishing(bottle *psDriftBottle) string {
	e.fishing.active = false
	e.fishing.walkingToSpot = false
	e.fishing.biting = false
	e.fishing.completedOnce = false
	e.ripples = append(e.ripples, psWaterRipple{wx: e.fishing.bobberX, wy: e.fishing.bobberY, maxAge: 2.0, maxR: 38})
	// Celebratory water splash droplets!
	for k := 0; k < 10; k++ {
		ang := e.randF() * 6.28
		e.particles = append(e.particles, psParticle{
			kind:   3,
			wx:     e.fishing.bobberX,
			wy:     e.fishing.bobberY,
			wz:     6,
			vx:     psFastCos(ang) * 24,
			vy:     psFastSin(ang) * 14,
			vz:     32 + e.randF()*14,
			maxAge: 0.55,
			col:    psRGB{178, 238, 255},
		})
	}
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
	e.lastPlayerAction = "刚刚在水边钓到了" + catch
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

func (e *psEngine) renderFloatingEnvelope(camX, camY int, wx, wy, wz float32) {
	pix := e.fb.Pix
	depth := e.depth
	cx := int(wx+0.5) - camX
	cy := int(wy-wz+0.5) - camY
	d := wy*psCosE + wz*psSinE
	for dz := -4; dz <= 4; dz++ {
		sy := cy - dz
		if sy < 0 || sy >= psViewH {
			continue
		}
		for dx := -6; dx <= 6; dx++ {
			sx := cx + dx
			if sx < 0 || sx >= psViewW {
				continue
			}
			pIdx := sy*psViewW + sx
			if d < depth[pIdx] {
				continue
			}
			depth[pIdx] = d
			var r, g, b uint8 = 255, 244, 206
			if dx <= -5 || dx >= 5 || dz <= -3 || dz >= 3 {
				r, g, b = 186, 126, 54
			} else if dx >= -1 && dx <= 1 && dz >= -1 && dz <= 1 {
				r, g, b = 228, 62, 54
			}
			o := pIdx * 4
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = r, g, b, 255
		}
	}
}

func (e *psEngine) renderFishingRodAndBobber(camX, camY int, px, py, bx, by float32, biting bool) {
	pix := e.fb.Pix
	depth := e.depth
	put := func(wx, wy, wz float32, r, g, b uint8) {
		for oy := 0; oy <= 1; oy++ {
			for ox := 0; ox <= 1; ox++ {
				sx := int(wx+0.5) - camX + ox
				sy := int(wy-wz+0.5) - camY + oy
				if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
					continue
				}
				d := wy*psCosE + wz*psSinE
				pIdx := sy*psViewW + sx
				if d < depth[pIdx] {
					continue
				}
				depth[pIdx] = d
				o := pIdx * 4
				pix[o+0], pix[o+1], pix[o+2], pix[o+3] = r, g, b, 255
			}
		}
	}
	dirX := bx - px
	dirY := by - py
	dist := float32(math.Hypot(float64(dirX), float64(dirY)))
	if dist < 1 {
		dist = 1
	}
	ux, uy := dirX/dist, dirY/dist
	tipX := px + ux*28
	tipY := py + uy*28
	tipZ := float32(32) + psFastSin(e.simTime*2.4)*1.0
	if biting {
		tipZ -= 4.0 + psFastSin(e.simTime*28.0)*2.5
	}
	for i := 0; i <= 22; i++ {
		t := float32(i) / 22.0
		rx := px + ux*4 + (tipX-px-ux*4)*t
		ry := py + uy*4 + (tipY-py-uy*4)*t
		rz := 16 + (tipZ-16)*t - t*t*2.4
		put(rx, ry, rz, 168, 114, 58)
	}
	bobZ := float32(2.0) + psFastSin(e.simTime*4.2)*1.4
	if biting {
		bobZ = psFastSin(e.simTime*26.0) * 3.0 // bobber plunges rapidly when fish bites!
	}
	for i := 1; i < 24; i++ {
		t := float32(i) / 24.0
		lx := tipX + (bx-tipX)*t
		ly := tipY + (by-tipY)*t
		lz := tipZ*(1-t) + bobZ*t - psFastSin(t*math.Pi)*4.4
		sx := int(lx+0.5) - camX
		sy := int(ly-lz+0.5) - camY
		if sx >= 0 && sx < psViewW && sy >= 0 && sy < psViewH {
			o := (sy*psViewW + sx) * 4
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = 236, 244, 248, 255
		}
	}
	put(bx-1, by, bobZ+2.5, 236, 58, 52)
	put(bx+1, by, bobZ+2.5, 236, 58, 52)
	put(bx-1, by, bobZ, 252, 250, 244)
	put(bx+1, by, bobZ, 252, 250, 244)
	// Bright golden "!" mark right above bobber when biting!
	if biting {
		put(bx, by, bobZ+16, 255, 224, 72)
		put(bx, by, bobZ+18, 255, 224, 72)
		put(bx, by, bobZ+20, 255, 224, 72)
		put(bx, by, bobZ+12, 255, 224, 72)
	}
}

// ==================== STRIPE-FREE OUTLINED CHARACTER & ANIMAL RENDERER ====================

func (e *psEngine) nextCharStamp() uint16 {
	e.charStamp++
	if e.charStamp == 0 {
		clear(e.charMask)
		e.charStamp = 1
	}
	return e.charStamp
}

// snapCardinalDir snaps a radian facing angle into 4 razor-sharp pixel-art
// directions (0=South, 1=East, 2=North, 3=West).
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

// renderCharacter uses STRICT 1:1 integer cardinal rotation, integer-snapped
// anchor position, and discrete 4-frame Stardew walk stride (ZERO fractional
// scaling, ZERO sub-pixel gaps, ZERO flickering vertical black ink stripes!).
func (e *psEngine) renderCharacter(camX, camY int, wx, wy float32, m *psCharModel, facing, walkPhase float32, moving, isProtagonist bool, tintR, tintG, tintB, nightAmt, lampAmt float32) {
	if m == nil {
		return
	}
	// Integer-snap base position so adjacent voxels NEVER split apart across frames!
	baseX := int(wx + 0.5)
	baseY := int(wy + 0.5)
	baseSX := baseX - camX
	baseSY := baseY - camY
	if baseSX < -36 || baseSX > psViewW+36 || baseSY < -24 || baseSY > psViewH+84 {
		return
	}

	pix := e.fb.Pix
	depth := e.depth
	mask := e.charMask
	dir := snapCardinalDir(facing)
	inCloud := nightAmt < 0.5 && e.cloudShadow(wx, wy) > 0.45
	wcx := max(0, min(psWorldW-1, baseX))
	wcy := max(0, min(psWorldH-1, baseY))
	lm := float32(e.lightMap[wcy*psWorldW+wcx]) * 0.01

	// Crisp discrete 4-frame Stardew pixel walk cycle (integer offsets only!)
	var bob, stride int
	if moving {
		switch int(walkPhase) & 3 {
		case 1:
			bob = 2
			stride = 2
		case 3:
			bob = 2
			stride = -2
		}
	}

	stamp := e.nextCharStamp()
	minX, minY := psViewW, psViewH
	maxX, maxY := -1, -1
	baseDepth := float32(baseY)*psCosE + 4.0*psSinE

	for _, v := range m.voxels {
		vx := int(v.dx)
		vy := int(v.dy)
		vz := int(v.dz) + bob

		switch v.part {
		case psPartLegL:
			vy += stride
			if stride > 0 {
				vz++
			}
		case psPartLegR:
			vy -= stride
			if stride < 0 {
				vz++
			}
		case psPartArmL:
			vy -= stride
		case psPartArmR:
			vy += stride
		}

		// Exact 1:1 integer cardinal rotation — ZERO 1.15/0.85 gaps, ZERO flickering stripes!
		switch dir {
		case 1: // East (+X): +Y front -> +X right
			vx, vy = vy, -vx
		case 2: // North (back): flip X & Y
			vx, vy = -vx, -vy
		case 3: // West (-X): +Y front -> -X left
			vx, vy = -vy, vx
		}

		pwX := baseX + vx
		pwY := baseY + vy
		sx := pwX - camX
		sy := (pwY - vz) - camY
		if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
			continue
		}
		d := float32(pwY)*psCosE + float32(vz)*psSinE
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
		r, g, b = applyDayNightPixel(r, g, b, tintR, tintG, tintB, nightAmt, lampAmt, lm, false)
		o := pIdx * 4
		pix[o+0] = psClampU8(r)
		pix[o+1] = psClampU8(g)
		pix[o+2] = psClampU8(b)
		pix[o+3] = 255
	}

	if maxX >= minX {
		e.applyCharInkOutline(minX, minY, maxX, maxY, stamp, baseDepth)
	}
	if isProtagonist {
		e.renderProtagonistChevron(camX, camY, float32(baseX), float32(baseY), float32(m.maxZ)+10.0+psFastSin(e.simTime*4.5)*2.0)
	}
}

// renderOutlinedVoxelModel renders Q-version farm animals & courier cat using
// crisp 1:1 cardinal integer rotation + 1px dark espresso outline (ZERO stripes!).
func (e *psEngine) renderOutlinedVoxelModel(camX, camY int, wx, wy, wz float32, m *psVoxelModel, facing, tintR, tintG, tintB, nightAmt, lampAmt float32) {
	if m == nil {
		return
	}
	baseX := int(wx + 0.5)
	baseY := int(wy + 0.5)
	baseZ := int(wz + 0.5)
	pix := e.fb.Pix
	depth := e.depth
	mask := e.charMask
	dir := snapCardinalDir(facing)
	inCloud := nightAmt < 0.5 && e.cloudShadow(wx, wy) > 0.45
	wcx := max(0, min(psWorldW-1, baseX))
	wcy := max(0, min(psWorldH-1, baseY))
	lm := float32(e.lightMap[wcy*psWorldW+wcx]) * 0.01

	stamp := e.nextCharStamp()
	minX, minY := psViewW, psViewH
	maxX, maxY := -1, -1
	baseDepth := float32(baseY)*psCosE + float32(baseZ+4)*psSinE

	for _, v := range m.voxels {
		vx, vy := int(v.dx), int(v.dy)
		vz := baseZ + int(v.dz)
		switch dir {
		case 1:
			vx, vy = vy, -vx
		case 2:
			vx, vy = -vx, -vy
		case 3:
			vx, vy = -vy, vx
		}
		pwX := baseX + vx
		pwY := baseY + vy
		sx := pwX - camX
		sy := (pwY - vz) - camY
		if sx < 0 || sx >= psViewW || sy < 0 || sy >= psViewH {
			continue
		}
		d := float32(pwY)*psCosE + float32(vz)*psSinE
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
		r, g, b = applyDayNightPixel(r, g, b, tintR, tintG, tintB, nightAmt, lampAmt, lm, false)
		o := pIdx * 4
		pix[o+0] = psClampU8(r)
		pix[o+1] = psClampU8(g)
		pix[o+2] = psClampU8(b)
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
			if baseDepth+12.0 < depth[pIdx] {
				continue
			}
			o := pIdx * 4
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = 36, 26, 28, 255
		}
	}
}

func (e *psEngine) renderProtagonistChevron(camX, camY int, wx, wy, wz float32) {
	pix := e.fb.Pix
	cx := int(wx+0.5) - camX
	cy := int(wy-wz+0.5) - camY
	pts := [][3]int{
		{-4, -3, 0}, {-3, -3, 0}, {-2, -3, 0}, {-1, -3, 0}, {0, -3, 0}, {1, -3, 0}, {2, -3, 0}, {3, -3, 0}, {4, -3, 0},
		{-4, -2, 0}, {4, -2, 0},
		{-3, -1, 0}, {3, -1, 0},
		{-2, 0, 0}, {2, 0, 0},
		{-1, 1, 0}, {1, 1, 0},
		{0, 2, 0},
		{-3, -2, 1}, {-2, -2, 1}, {-1, -2, 1}, {0, -2, 1}, {1, -2, 1}, {2, -2, 1}, {3, -2, 1},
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
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = 40, 28, 22, 255
		} else {
			pix[o+0], pix[o+1], pix[o+2], pix[o+3] = 255, 224, 96, 255
		}
	}
}
