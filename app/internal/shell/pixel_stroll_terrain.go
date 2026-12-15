package shell

import (
	"image/color"
	"math"

	"agentlite/internal/pixelart"
)

func psCol(c color.RGBA) psRGB {
	return psRGB{R: c.R, G: c.G, B: c.B}
}

// psSmoothNoise computes deterministic bilinear value noise in [0, 1] on a cell-px grid.
func psSmoothNoise(x, y, cell int) float32 {
	cx := x / cell
	cy := y / cell
	fx := float32(x-cx*cell) / float32(cell)
	fy := float32(y-cy*cell) / float32(cell)
	// Smoothstep for soft organic transitions
	fx = fx * fx * (3 - 2*fx)
	fy = fy * fy * (3 - 2*fy)

	v00 := psHash2F(cx, cy)
	v10 := psHash2F(cx+1, cy)
	v01 := psHash2F(cx, cy+1)
	v11 := psHash2F(cx+1, cy+1)

	top := v00*(1-fx) + v10*fx
	bot := v01*(1-fx) + v11*fx
	return top*(1-fy) + bot*fy
}

func kynseedGrassBaseColor(x, y int) psRGB {
	tone := psSmoothNoise(x, y, 52)*0.60 + psSmoothNoise(x+317, y+191, 19)*0.30 + psSmoothNoise(x, y, 5)*0.10
	mid := psRGB{91, 157, 67}
	if tone < 0.5 {
		return psMixRGB(psRGB{37, 105, 72}, mid, tone*2)
	}
	return psMixRGB(mid, psCol(pixelart.GrassLight), (tone-0.5)*2.1)
}

func kynseedWaterColor(x, y int, rel float32, wd uint8) psRGB {
	bed := psSmoothNoise(x+13, y+53, 13)*0.65 + psSmoothNoise(x, y, 5)*0.35
	depth := float32(int((rel+(bed-0.5)*0.52)*9)) * 0.111
	deep := psRGB{27, 95, 121}
	mid := psMixRGB(psCol(pixelart.WaterDeep), psCol(pixelart.WaterMid), 0.35)
	shallow := psCol(pixelart.WaterShallow)
	base := psMixRGB(deep, mid, min(1, max(0, depth*1.6)))
	if depth > 0.54 {
		base = psMixRGB(base, shallow, min(1, (depth-0.54)*2.3))
	}
	if wd <= 2 {
		stone := psSmoothNoise(x+97, y+23, 4)
		if stone > 0.65 {
			base = psMixRGB(base, psCol(pixelart.GrassDeep), 0.46)
			if psSmoothNoise(x+98, y+24, 4) > 0.73 {
				base = psMixRGB(base, psCol(pixelart.Sand), 0.48)
			}
		}
		if rel > 0.965+(bed-0.5)*0.16 {
			base = psMixRGB(base, psCol(pixelart.Foam), 0.52)
		}
	}
	return base
}

func psWaterLight(wx, wy, seconds float32, depth uint8) (shade, foam float32) {
	across, along := wx, wy-seconds*12
	if wx < 740 {
		along = wy - seconds*2
		across += seconds * 2
	} else if wy > 1090 && wx < 1860 {
		across, along = wy, wx+seconds*12
	}
	swell := psFastSin(across*0.13 + along*0.16 + psFastSin(across*0.21+seconds))
	eddy := psFastCos(across*0.29 - along*0.25 + 1.6*swell - seconds*1.2)
	shade = float32(int(1.55*swell+0.92*eddy)) * 0.064
	crest := psFastSin(wx*0.24 + wy*1.25 + eddy*1.35 - seconds*3.7)
	glint := crest + 0.65*psFastCos(wx*0.46-wy*0.33+seconds*2.2) + 0.8*swell
	foam = min(0.96, max(0, (glint-2.06)*3.4))
	if depth == 1 {
		foam = max(foam, max(0, (crest+eddy-1.1)*0.7))
	}
	return shade, foam
}

func kynseedShoreSandColor(x, y int) psRGB {
	n := psSmoothNoise(x, y, 10)
	bayer := float32(psBayer4x4[y&3][x&3]) / 16.0
	col := psCol(pixelart.Sand)
	if n < 0.35 && (0.35-n)*3.0 > bayer {
		col = psCol(pixelart.DirtBase)
	} else if n > 0.78 && (n-0.78)*4.5 > bayer {
		col = psCol(pixelart.PebbleLight)
	}
	// Tiny rounded shore pebbles
	gx, gy := x/8, y/8
	h := psHash2(gx+911, gy+331)
	if h%5 == 0 {
		px := gx*8 + 2 + int((h>>4)%4)
		py := gy*8 + 2 + int((h>>8)%4)
		dx, dy := x-px, y-py
		if dx == 0 && dy == 0 {
			return psCol(pixelart.PebbleLight)
		}
		if (dx == 1 && dy == 0) || (dx == 0 && dy == 1) {
			return psCol(pixelart.PebbleMid)
		}
		if dx == 1 && dy == 1 {
			return psCol(pixelart.PebbleDark)
		}
	}
	return col
}

func kynseedWoodPlankColor(x, y int, vertical bool) psRGB {
	var along, across int
	if vertical {
		along, across = y, x
	} else {
		along, across = x, y
	}
	plankIdx := across / 8
	acrossIn := across % 8
	if acrossIn == 0 {
		return psCol(pixelart.PlankSeam)
	}
	stagger := int(psHash2(plankIdx, 73) % 24)
	jointPos := (along + stagger) % 32
	if jointPos == 0 {
		return psCol(pixelart.PlankSeam)
	}
	// Nail dots near plank ends
	if (jointPos == 2 || jointPos == 30) && (acrossIn == 2 || acrossIn == 6) {
		return psCol(pixelart.Outline)
	}
	plankSeg := (along + stagger) / 32
	h := psHash2(plankSeg*17+plankIdx, plankIdx*31+5)
	base := psCol(pixelart.Plank2)
	if h%3 == 0 {
		base = psCol(pixelart.Plank1)
	}
	// Upper edge bevel highlight & wood grain streaks
	if acrossIn == 1 {
		return psCol(pixelart.PlankHi)
	}
	if acrossIn == 7 {
		return psCol(pixelart.Plank1)
	}
	grain := psHash2(along/5+plankSeg*7, across+plankIdx*11)
	if grain%9 == 0 {
		return psCol(pixelart.Plank1)
	}
	if grain%17 == 0 {
		return psCol(pixelart.PlankHi)
	}
	return base
}

func kynseedDirtColor(x, y int) psRGB {
	n := psSmoothNoise(x, y, 18)
	bayer := float32(psBayer4x4[y&3][x&3]) / 16.0

	var col psRGB
	if n < 0.42 {
		if (0.42-n)*3.2 > bayer {
			col = psCol(pixelart.DirtMid)
		} else {
			col = psCol(pixelart.DirtBase)
		}
	} else if n > 0.72 && (n-0.72)*3.5 > bayer {
		col = psCol(pixelart.DirtHi)
	} else {
		col = psCol(pixelart.DirtBase)
	}

	// Scattered 2-3px Kynseed pebbles with light & dark facets
	gx, gy := x/13, y/13
	h := psHash2(gx+101, gy+503)
	if h%3 == 0 {
		px := gx*13 + 3 + int((h>>4)%7)
		py := gy*13 + 3 + int((h>>8)%7)
		dx, dy := x-px, y-py
		if dx >= 0 && dx <= 2 && dy >= 0 && dy <= 1 {
			if dx == 0 && dy == 0 {
				return psCol(pixelart.PebbleLight)
			}
			if (dx == 1 && dy == 0) || (dx == 0 && dy == 1) {
				return psCol(pixelart.PebbleMid)
			}
			if dx == 1 && dy == 1 {
				return psCol(pixelart.PebbleDark)
			}
			if dx == 2 && dy == 1 && (h>>12)%2 == 0 {
				return psCol(pixelart.PebbleDark)
			}
		}
	}
	return col
}

// kynseedCobbleColor renders jittered 12x9 Voronoi irregular Kynseed flagstones
// with mortar seams and upper-left stone bevel highlights.
func kynseedCobbleColor(x, y int) psRGB {
	const cw, ch = 12, 9
	cx := x / cw
	cy := y / ch

	bestD := float32(1e9)
	secondD := float32(1e9)
	bestCX, bestCY := cx, cy
	bestSX, bestSY := float32(x), float32(y)

	fx, fy := float32(x), float32(y)
	for ny := cy - 1; ny <= cy+1; ny++ {
		for nx := cx - 1; nx <= cx+1; nx++ {
			h := psHash2(nx*37+17, ny*53+29)
			sx := float32(nx*cw+2) + float32(h%8)
			sy := float32(ny*ch+2) + float32((h>>5)%5)
			dx := fx - sx
			dy := (fy - sy) * 1.15
			d := float32(math.Sqrt(float64(dx*dx + dy*dy)))
			if d < bestD {
				secondD = bestD
				bestD = d
				bestCX, bestCY = nx, ny
				bestSX, bestSY = sx, sy
			} else if d < secondD {
				secondD = d
			}
		}
	}

	if secondD-bestD < 1.18 {
		return psCol(pixelart.Mortar)
	}
	sh := psHash2(bestCX*19+7, bestCY*23+13)
	// Crisp top-left stone bevel highlight right inside the upper-left rim
	if (fx-bestSX)+(fy-bestSY) < -2.3 && secondD-bestD < 2.65 {
		return psCol(pixelart.StoneHi)
	}
	switch sh % 3 {
	case 0:
		return psCol(pixelart.Stone1)
	case 1:
		return psCol(pixelart.Stone2)
	default:
		return psCol(pixelart.Stone3)
	}
}

func kynseedMedallionBrickColor(x, y int, distM float32) psRGB {
	// Warm Kynseed terracotta brick tones snapped into our master palette!
	brickDark := psCol(pixelart.MasterPalette[pixelart.Nearest(color.RGBA{112, 54, 48, 255})])
	brickMid := psCol(pixelart.MasterPalette[pixelart.Nearest(color.RGBA{162, 78, 62, 255})])
	brickHi := psCol(pixelart.MasterPalette[pixelart.Nearest(color.RGBA{196, 108, 86, 255})])

	if distM > 39.5 || (distM > 21.0 && distM < 24.5) || distM < 7.0 {
		return brickDark
	}
	// Radial stone seams on medallion
	ang := math.Atan2(float64(y-646), float64(x-1088))
	seg := int(math.Floor((ang + math.Pi) * 16.0 / (2.0 * math.Pi)))
	ring := int(distM) / 8
	if (int(distM)%8) == 0 || math.Abs(math.Mod(ang+math.Pi, math.Pi/8.0)) < 0.045 {
		return brickDark
	}
	if psHash2(seg+ring*13, ring)%3 == 0 {
		return brickHi
	}
	return brickMid
}

func kynseedCliffColor(x, y int, relY float32) psRGB {
	// Overhanging mossy Kynseed grass lip along the top 4-6px of the terrace cliff
	lip := float32(4.5) + 1.8*psFastSin(float32(x)*0.22)
	if relY < lip {
		if relY < 2.0 {
			return psCol(pixelart.GrassHi)
		}
		if relY < lip-1.0 {
			return psCol(pixelart.GrassLight)
		}
		return psCol(pixelart.GrassShadow)
	}
	if relY > 35.0 {
		return psCol(pixelart.CliffDark)
	}
	// Stacked rounded boulders via 14x10 Voronoi blocks in 4 cliff shades
	const cw, ch = 14, 10
	cx, cy := x/cw, y/ch
	bestD, secondD := float32(1e9), float32(1e9)
	bestCX, bestCY := cx, cy
	bestSY := float32(y)
	fx, fy := float32(x), float32(y)
	for ny := cy - 1; ny <= cy+1; ny++ {
		for nx := cx - 1; nx <= cx+1; nx++ {
			h := psHash2(nx*41+3, ny*59+11)
			sx := float32(nx*cw+2) + float32(h%9)
			sy := float32(ny*ch+2) + float32((h>>5)%6)
			dx := fx - sx
			dy := (fy - sy) * 1.25
			d := float32(math.Sqrt(float64(dx*dx + dy*dy)))
			if d < bestD {
				secondD = bestD
				bestD = d
				bestCX, bestCY = nx, ny
				bestSY = sy
			} else if d < secondD {
				secondD = d
			}
		}
	}
	if secondD-bestD < 1.25 {
		return psCol(pixelart.CliffDark)
	}
	if fy < bestSY-1.6 {
		return psCol(pixelart.CliffHi)
	}
	if fy > bestSY+2.0 {
		return psCol(pixelart.CliffMid)
	}
	if psHash2(bestCX, bestCY)%2 == 0 {
		return psCol(pixelart.CliffLight)
	}
	return psCol(pixelart.CliffMid)
}

func (e *psEngine) setTerrainRGB(x, y int, c psRGB) {
	if x < 0 || x >= psWorldW || y < 0 || y >= psWorldH {
		return
	}
	o := (y*psWorldW + x) * 4
	e.terrain[o+0] = c.R
	e.terrain[o+1] = c.G
	e.terrain[o+2] = c.B
	e.terrain[o+3] = 255
}

// bakeTerrainBorders runs the second-pass visual edge feathering across all
// non-plank path/grass boundaries without ever modifying e.mask!
func (e *psEngine) bakeTerrainBorders(isPlank []bool) {
	dirtRim := psCol(pixelart.DirtRim)
	gMid := psCol(pixelart.GrassMid)
	gLight := psCol(pixelart.GrassLight)
	gSh := psCol(pixelart.GrassShadow)

	// Snapshot terrain masks so reads are pure
	for y := 3; y < psWorldH-3; y++ {
		row := y * psWorldW
		for x := 3; x < psWorldW-3; x++ {
			idx := row + x
			m := e.mask[idx]
			if m == psMaskPath && !isPlank[idx] {
				// Check if any grass pixel lies within 3px
				nearGrass := false
				for dy := -3; dy <= 3 && !nearGrass; dy++ {
					r2 := (y + dy) * psWorldW
					for dx := -3; dx <= 3; dx++ {
						if e.mask[r2+x+dx] == psMaskGrass {
							nearGrass = true
							break
						}
					}
				}
				if nearGrass {
					n := psSmoothNoise(x+71, y+139, 8)
					if n > 0.50 {
						gc := gMid
						if n > 0.72 {
							gc = gLight
						} else if n < 0.57 {
							gc = gSh
						}
						e.setTerrainRGB(x, y, gc)
					}
				}
			} else if m == psMaskGrass {
				// Check if any non-plank path pixel lies within 2px
				nearPath := false
				for dy := -2; dy <= 2 && !nearPath; dy++ {
					r2 := (y + dy) * psWorldW
					for dx := -2; dx <= 2; dx++ {
						nIdx := r2 + x + dx
						if e.mask[nIdx] == psMaskPath && !isPlank[nIdx] {
							nearPath = true
							break
						}
					}
				}
				if nearPath {
					n := psSmoothNoise(x+211, y+83, 8)
					if n > 0.70 {
						e.setTerrainRGB(x, y, dirtRim)
					}
				}
			}
		}
	}
}

// bakeSakuraPetalsOnGrass paints delicate fallen pink/cream petals on grass
// within a 40px radius of every sakura tree.
func (e *psEngine) bakeSakuraPetalsOnGrass() {
	pink := psCol(pixelart.FlowerPink)
	cream := psCol(pixelart.FlowerCream)
	for _, pr := range e.props {
		if pr.kind != "sakura" {
			continue
		}
		cx, cy := int(pr.wx), int(pr.wy)
		for dy := -40; dy <= 40; dy += 2 {
			wy := cy + dy
			if wy < 2 || wy >= psWorldH-2 {
				continue
			}
			for dx := -40; dx <= 40; dx += 2 {
				if dx*dx+dy*dy > 40*40 {
					continue
				}
				wx := cx + dx
				if wx < 2 || wx >= psWorldW-2 {
					continue
				}
				if e.mask[wy*psWorldW+wx] != psMaskGrass {
					continue
				}
				h := psHash2(wx*37+5, wy*61+19)
				if h%100 < 5 {
					if (h>>8)&1 == 0 {
						e.setTerrainRGB(wx, wy, pink)
					} else {
						e.setTerrainRGB(wx, wy, cream)
					}
				}
			}
		}
	}
}

// scatterDecor populates e.decorProps with non-colliding Kynseed world details:
// open meadow props, building-front barrels/crates/flowerpots, shoreline cattails,
// and gently bobbing water lilypads. ZERO collision masks are modified.
func (e *psEngine) scatterDecor() {
	e.decorProps = nil

	haybale := psGetSprite("haybale")
	rock := psGetSprite("rock")
	stump := psGetSprite("stump")
	logSp := psGetSprite("log")
	flowerpatch := psGetSprite("flowerpatch")
	mushrooms := psGetSprite("mushrooms")
	signpost := psGetSprite("signpost")
	barrel := psGetSprite("barrel")
	crate := psGetSprite("crate")
	flowerpot := psGetSprite("flowerpot")
	cattails := psGetSprite("cattails")
	lilypad := psGetSprite("lilypad")

	// 1. Open grass 64x64 grid: 35% chance when 20px neighborhood is pure grass
	//    and >= 40px away from all props and landmarks.
	farmPool := []*psSprite{haybale, rock, stump, logSp}
	townPool := []*psSprite{flowerpatch, rock, mushrooms, flowerpatch, signpost}

	for gy := 1; gy < psWorldH/64-1; gy++ {
		for gx := 1; gx < psWorldW/64-1; gx++ {
			h := psHash2(gx*97+19, gy*131+41)
			if h%100 >= 35 {
				continue
			}
			cx := gx*64 + 20 + int((h>>4)%24)
			cy := gy*64 + 20 + int((h>>9)%24)
			if cx < 24 || cx >= psWorldW-24 || cy < 24 || cy >= psWorldH-24 {
				continue
			}
			// Check 20px neighborhood is strictly grass
			allGrass := true
			for dy := -20; dy <= 20 && allGrass; dy += 4 {
				r := (cy + dy) * psWorldW
				for dx := -20; dx <= 20; dx += 4 {
					if e.mask[r+cx+dx] != psMaskGrass {
						allGrass = false
						break
					}
				}
			}
			if !allGrass {
				continue
			}
			// Check >= 40px from any prop or landmark
			fx, fy := float32(cx), float32(cy)
			tooClose := false
			for _, pr := range e.props {
				ddx, ddy := fx-pr.wx, fy-pr.wy
				if ddx*ddx+ddy*ddy < 40*40 {
					tooClose = true
					break
				}
			}
			if tooClose {
				continue
			}
			for _, lm := range e.landmarks {
				ddx, ddy := fx-lm.wx, fy-lm.wy
				if ddx*ddx+ddy*ddy < 40*40 {
					tooClose = true
					break
				}
			}
			if tooClose {
				continue
			}

			var sp *psSprite
			if cx < 760 {
				sp = farmPool[(h>>14)%uint32(len(farmPool))]
			} else {
				sp = townPool[(h>>14)%uint32(len(townPool))]
			}
			if sp == nil {
				continue
			}
			prop := &psProp{kind: "decor", wx: fx, wy: fy, footX: fx, footY: fy, sprite: sp}
			if sp == flowerpatch {
				prop.decal, prop.swayAmp, prop.swayStart = true, 0.62, 0.18
			}
			e.decorProps = append(e.decorProps, prop)
		}
	}

	// 2. Building-front corner barrels / crates / flowerpots (skipping path/water/solid)
	frontPool := []*psSprite{barrel, crate, flowerpot}
	for i, pr := range e.props {
		if !pr.isBuilding() || pr.solidRX < 18 {
			continue
		}
		corners := [2]float32{pr.wx - float32(pr.solidRX-10), pr.wx + float32(pr.solidRX-10)}
		fy := pr.wy + float32(pr.solidRY) + 8
		for ci, fx := range corners {
			ix, iy := int(fx), int(fy)
			if ix < 8 || ix >= psWorldW-8 || iy < 8 || iy >= psWorldH-8 {
				continue
			}
			if e.mask[iy*psWorldW+ix] != psMaskGrass {
				continue
			}
			sp := frontPool[(i*2+ci)%len(frontPool)]
			if sp == nil {
				continue
			}
			e.decorProps = append(e.decorProps, &psProp{
				kind: "decor", wx: fx, wy: fy, footX: fx, footY: fy, sprite: sp,
			})
		}
	}

	// 3. Shoreline cattails (~every 40px along water banks, skipping bridges/decks/cobble)
	if cattails != nil {
		for y := 24; y < psWorldH-24; y += 36 {
			for x := 24; x < psWorldW-24; x += 36 {
				h := psHash2(x*19+7, y*29+13)
				wx := x + int(h%16) - 8
				wy := y + int((h>>4)%16) - 8
				if wx < 10 || wx >= psWorldW-10 || wy < 10 || wy >= psWorldH-10 {
					continue
				}
				if e.mask[wy*psWorldW+wx] == psMaskWater || e.mask[wy*psWorldW+wx] == psMaskSolid {
					continue
				}
				if isBridgeFootprint(float32(wx), float32(wy)) {
					continue
				}
				// Keep the wooden Farm Pond fishing jetty deck free of cattails
				if wx >= 198 && wx <= 276 && wy >= 794 && wy <= 858 {
					continue
				}
				nearWater := false
				for dy := -6; dy <= 6 && !nearWater; dy += 2 {
					for dx := -6; dx <= 6; dx += 2 {
						if e.mask[(wy+dy)*psWorldW+(wx+dx)] == psMaskWater {
							nearWater = true
							break
						}
					}
				}
				if !nearWater {
					continue
				}
				if (h>>9)%100 < 58 {
					e.decorProps = append(e.decorProps, &psProp{
						kind: "cattails", wx: float32(wx), wy: float32(wy),
						footX: float32(wx), footY: float32(wy), sprite: cattails,
						swayAmp: 0.4, swayStart: 0.25,
					})
				}
			}
		}
	}

	// 4. Gently bobbing water lilypads on shallow-to-mid water (waterD 1..3)
	if lilypad != nil {
		for y := 32; y < psWorldH-32; y += 34 {
			for x := 32; x < psWorldW-32; x += 34 {
				h := psHash2(x*43+3, y*67+17)
				if h%100 >= 28 {
					continue
				}
				wx := x + int((h>>5)%18) - 9
				wy := y + int((h>>10)%18) - 9
				if wx < 12 || wx >= psWorldW-12 || wy < 12 || wy >= psWorldH-12 {
					continue
				}
				idx := wy*psWorldW + wx
				if e.mask[idx] != psMaskWater || e.waterD[idx] < 1 || e.waterD[idx] > 3 {
					continue
				}
				if isBridgeFootprint(float32(wx), float32(wy)) {
					continue
				}
				// Keep the wooden Farm Pond fishing jetty deck free of cattails
				if wx >= 198 && wx <= 276 && wy >= 794 && wy <= 858 {
					continue
				}
				e.decorProps = append(e.decorProps, &psProp{
					kind: "lilypad", wx: float32(wx), wy: float32(wy),
					footX: float32(wx), footY: float32(wy), sprite: lilypad,
					decal: true, bobAmp: 0.75, bobPhase: float32(h%628) * 0.01,
				})
			}
		}
	}
}
