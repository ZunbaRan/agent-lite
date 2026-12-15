package shell

import "math"

// ==================== STARDEW-INSPIRED SPRITE-STACKED ARCHITECTURE ====================
//
// Authentic Stardew Valley 3/4 orthographic architectural proportions (W/H ≈ 1.0–1.35):
//   - Wide, grounded silhouettes (rx = 24..36, compact depth ry = 9..10, cozy gable
//     pitch slope ~0.50–0.62, maxZ = 27..33) so buildings never look tall/skinny.
//   - 100% SOLID roof backing & solid attic/floor timber slabs (zero hollow roof
//     gaps, zero grass ever poking through in either 1.0x normal view or 2.15x
//     vertical slice-explosion!).
//   - Handcrafted pixel-art facades: horizontal clapboards, vertical planks,
//     staggered golden brickwork, stone masonry, deep diagonal eave shadows,
//     multi-pane windows, green shutters, balconies, climbing ivy, firewood shed,
//     and outdoor blacksmith furnace.

type psModelBuilder struct {
	grid map[[3]int16]psVoxel
}

func newPSModelBuilder() *psModelBuilder {
	return &psModelBuilder{grid: make(map[[3]int16]psVoxel, 4096)}
}

func (b *psModelBuilder) set(x, y, z int, c psRGB, mat uint8) {
	if x < -400 || x > 400 || y < -400 || y > 400 || z < -40 || z > 400 {
		return
	}
	k := [3]int16{int16(x), int16(y), int16(z)}
	b.grid[k] = psVoxel{dx: int16(x), dy: int16(y), dz: int16(z), col: c, mat: mat}
}

func (b *psModelBuilder) fillBox(x0, x1, y0, y1, z0, z1 int, c psRGB, mat uint8) {
	for z := z0; z <= z1; z++ {
		for y := y0; y <= y1; y++ {
			for x := x0; x <= x1; x++ {
				b.set(x, y, z, c, mat)
			}
		}
	}
}

// fillSolidGableBody builds a watertight building core: exterior textured walls
// PLUS solid interior wood floor/ceiling/attic slabs so ZERO background grass can
// ever leak through the walls or gable triangle (even when slice-exploded 2.15x!).
func (b *psModelBuilder) fillSolidGableBody(x0, x1, y0, y1, z0, zMax int, roofAt func(x int) int, wallFn func(x, y, z, rh int) (psRGB, uint8, bool), interiorWood psRGB) {
	interiorDark := psMixRGB(interiorWood, psRGB{22, 16, 14}, 0.45)
	for z := z0; z <= zMax; z++ {
		for x := x0; x <= x1; x++ {
			rh := roofAt(x)
			if z > rh {
				continue
			}
			for y := y0; y <= y1; y++ {
				isExt := x == x0 || x == x1 || y == y0 || y == y1 || z == z0
				if isExt {
					if c, mat, ok := wallFn(x, y, z, rh); ok {
						b.set(x, y, z, c, mat)
					}
				} else if z == rh || z == rh-1 || (z-z0)%3 == 0 {
					// Solid attic backing directly under roof + solid interior timber floor slabs
					// every 3 z-layers: keeps voxel count fast while making roof & body 100% opaque!
					c := interiorWood
					if (x+y)%4 == 0 {
						c = interiorDark
					}
					b.set(x, y, z, c, 4)
				}
			}
		}
	}
}

// paintSolidGableRoof paints a thick, completely watertight A-frame pitched roof
// with 2-layer shingle skin + dark wood soffit backing so zero grass ever shows through!
func (b *psModelBuilder) paintSolidGableRoof(x0, x1, y0, y1 int, roofAt func(x int) int, shingleFn func(x, y, rz int) psRGB, soffitCol psRGB) {
	for x := x0; x <= x1; x++ {
		rz := roofAt(x)
		// Compute neighbor heights so steep transitions never leave a 1px diagonal seam!
		rzL := roofAt(x - 1)
		rzR := roofAt(x + 1)
		minZ := min(rz, min(rzL, rzR))
		if minZ < rz-2 {
			minZ = rz - 2
		}
		for y := y0; y <= y1; y++ {
			c := shingleFn(x, y, rz)
			for z := minZ; z <= rz+1; z++ {
				vc := c
				if z < rz {
					vc = soffitCol
				}
				b.set(x, y, z, vc, 1)
			}
		}
	}
}

// paintWindow draws a recessed Stardew multi-pane window with frame, mullions,
// glass sky glint (or warm interior glow), and optional slatted wooden shutters.
func (b *psModelBuilder) paintWindow(cx, y, cz, halfW, halfH int, frameCol, shutterCol psRGB, withShutters, warmGlow bool) {
	darkFrame := psMixRGB(frameCol, psRGB{24, 18, 22}, 0.45)
	glassTop := psRGB{152, 206, 236}
	glassBot := psRGB{106, 168, 208}
	glint := psRGB{236, 248, 255}
	matGlass := uint8(1)
	if warmGlow {
		glassTop = psRGB{255, 224, 134}
		glassBot = psRGB{236, 174, 82}
		glint = psRGB{255, 248, 212}
		matGlass = 2
	}
	for z := cz - halfH; z <= cz+halfH; z++ {
		for x := cx - halfW; x <= cx+halfW; x++ {
			isBorder := x == cx-halfW || x == cx+halfW || z == cz-halfH || z == cz+halfH
			if isBorder {
				c := frameCol
				if z == cz-halfH || x == cx+halfW {
					c = darkFrame
				}
				b.set(x, y, z, c, 4)
			} else if x == cx || z == cz {
				b.set(x, y, z, darkFrame, 4)
			} else {
				c := glassTop
				if z < cz {
					c = glassBot
				}
				if !warmGlow && (x-cx == -1 && z-cz == 1 || x-cx == 1 && z-cz == -1) {
					c = glint
				}
				b.set(x, y, z, c, matGlass)
			}
		}
	}
	for x := cx - halfW; x <= cx+halfW; x++ {
		b.set(x, y+1, cz-halfH, frameCol, 4)
	}
	if withShutters {
		shDark := psMixRGB(shutterCol, psRGB{20, 32, 24}, 0.35)
		shHi := psMixRGB(shutterCol, psRGB{240, 248, 232}, 0.28)
		for _, sx0 := range []int{cx - halfW - 3, cx + halfW + 1} {
			for z := cz - halfH; z <= cz+halfH; z++ {
				for dx := 0; dx <= 2; dx++ {
					c := shutterCol
					if dx == 0 || dx == 2 || z == cz-halfH || z == cz+halfH {
						c = shDark
					} else if z%2 == 0 {
						c = shHi
					}
					b.set(sx0+dx, y+1, z, c, 4)
				}
			}
		}
	}
}

func (b *psModelBuilder) paintChimney(cx, cy, z0, z1 int, stoneA, stoneB psRGB) {
	dark := psMixRGB(stoneB, psRGB{18, 18, 22}, 0.55)
	flue := psRGB{36, 36, 40}
	for z := z0; z <= z1; z++ {
		for y := cy - 2; y <= cy+2; y++ {
			for x := cx - 2; x <= cx+2; x++ {
				if z == z1 {
					if x >= cx-1 && x <= cx+1 && y >= cy-1 && y <= cy+1 {
						b.set(x, y, z, flue, 0)
					} else {
						b.set(x, y, z, stoneA, 0)
					}
					continue
				}
				if x != cx-2 && x != cx+2 && y != cy-2 && y != cy+2 {
					continue
				}
				var c psRGB
				if z%2 == 0 {
					c = dark
				} else if ((x + z) / 2 % 2) == 0 {
					c = stoneA
				} else {
					c = stoneB
				}
				if x == cx-2 || x == cx+2 {
					c = psMixRGB(c, dark, 0.35)
				}
				b.set(x, y, z, c, 0)
			}
		}
	}
	for y := cy - 3; y <= cy+3; y++ {
		for x := cx - 3; x <= cx+3; x++ {
			if (x == cx-3 || x == cx+3) && (y == cy-3 || y == cy+3) {
				continue
			}
			if x == cx-3 || x == cx+3 || y == cy-3 || y == cy+3 {
				b.set(x, y, z1-1, stoneA, 0)
			}
		}
	}
}

func (b *psModelBuilder) build() *psVoxelModel {
	vs := make([]psVoxel, 0, len(b.grid))
	for _, v := range b.grid {
		vs = append(vs, v)
	}
	return finalizeModel(vs)
}

// ==================== 1. PIERRE'S GENERAL STORE (皮埃尔杂货店) ====================
// Authentic wide Stardew 2-story storefront (width 72px, depth 20px, maxZ 34px -> W/H ≈ 1.33).
func buildPierresStoreModel() *psVoxelModel {
	b := newPSModelBuilder()
	clapA := psRGB{246, 228, 194}
	clapB := psRGB{226, 200, 160}
	clapShadow := psRGB{168, 134, 98}
	timber := psRGB{128, 72, 46}
	timberDark := psRGB{84, 44, 28}
	brickA := psRGB{184, 134, 72}
	brickB := psRGB{144, 96, 48}
	roofA := psRGB{224, 118, 66}
	roofB := psRGB{192, 86, 46}
	roofDark := psRGB{126, 48, 30}
	roofEdge := psRGB{72, 28, 22}
	roofHi := psRGB{246, 158, 102}

	const rx, ry = 34, 10

	roofProfile := func(x int) int {
		if x > 17 {
			return 17
		}
		if x < -17 {
			return 24 - (-17-x)/2
		}
		if x > 9 {
			return 24 - (x-9)/2
		}
		return 24
	}

	b.fillSolidGableBody(-rx, rx, -ry, ry, 0, 24, roofProfile, func(x, y, z, rh int) (psRGB, uint8, bool) {
		if z <= 2 {
			c := brickA
			if (x/3+z)%2 == 0 {
				c = brickB
			}
			if z == 0 || x == -rx || x == rx {
				c = timberDark
			}
			return c, 0, true
		}
		if x == -rx || x == rx || x == -16 || x == 16 {
			c := timber
			if x == -rx || x == rx {
				c = timberDark
			}
			return c, 4, true
		}
		if z == 13 {
			return timber, 4, true
		}
		c := clapA
		if z%2 == 0 {
			c = clapB
		}
		if z >= rh-2 || z == 12 {
			c = clapShadow
		}
		return c, 0, true
	}, psRGB{132, 88, 56})

	// Storefront blue-glass double doors (x = 1..13, z = 1..10)
	for z := 1; z <= 10; z++ {
		for x := 1; x <= 13; x++ {
			if x == 1 || x == 13 || z == 10 {
				b.set(x, ry, z, timberDark, 4)
			} else if x == 7 {
				b.set(x, ry, z, timber, 4)
			} else if z == 5 {
				b.set(x, ry, z, psRGB{196, 168, 128}, 4)
			} else {
				c := psRGB{134, 198, 228}
				if z < 5 {
					c = psRGB{104, 174, 210}
				}
				if (x == 4 && z == 7) || (x == 10 && z == 7) || (x == 5 && z == 8) || (x == 11 && z == 8) {
					c = psRGB{234, 248, 255}
				}
				b.set(x, ry, z, c, 1)
			}
		}
	}
	b.fillBox(3, 5, ry+1, ry+1, 6, 8, psRGB{232, 238, 236}, 0)
	b.set(6, ry+1, 4, psRGB{226, 232, 236}, 1)
	b.set(8, ry+1, 4, psRGB{226, 232, 236}, 1)

	// Hanging wooden "Pierre's" signboard + bulletin board & calendar (x = -14..-2)
	b.fillBox(-14, -2, ry+1, ry+1, 8, 11, psRGB{164, 98, 56}, 4)
	for x := -14; x <= -2; x++ {
		b.set(x, ry+1, 11, timberDark, 4)
		b.set(x, ry+1, 8, timberDark, 4)
	}
	for _, lx := range []int{-12, -10, -8, -6, -4} {
		b.set(lx, ry+1, 9, psRGB{248, 206, 118}, 2)
		b.set(lx, ry+1, 10, psRGB{248, 206, 118}, 2)
	}
	b.fillBox(-14, -2, ry, ry, 3, 7, psRGB{118, 72, 44}, 4)
	b.fillBox(-13, -10, ry+1, ry+1, 3, 5, psRGB{246, 240, 222}, 0)
	b.fillBox(-8, -6, ry+1, ry+1, 4, 6, psRGB{248, 244, 212}, 0)
	b.fillBox(-5, -3, ry+1, ry+1, 3, 5, psRGB{236, 244, 224}, 0)

	// Left parlor window & right hanging purple flower basket
	b.paintWindow(-25, ry, 7, 3, 3, timber, psRGB{}, false, false)
	b.set(25, ry+1, 11, timberDark, 4)
	b.fillBox(24, 26, ry+1, ry+2, 7, 8, psRGB{118, 56, 104}, 0)
	b.fillBox(24, 26, ry+1, ry+2, 9, 9, psRGB{92, 186, 72}, 3)
	b.set(25, ry+2, 9, psRGB{236, 124, 198}, 3)
	b.fillBox(19, 21, ry+1, ry+1, 5, 7, psRGB{232, 236, 240}, 0)

	// 2nd-floor balcony door + teal railing + flower pot
	for z := 15; z <= 22; z++ {
		for x := -3; x <= 3; x++ {
			c := psRGB{54, 114, 58}
			if x == -3 || x == 3 || z == 22 {
				c = timberDark
			} else if z >= 19 && z <= 20 && x >= -1 && x <= 1 {
				c = psRGB{164, 218, 236}
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.paintWindow(-10, ry, 19, 2, 2, timber, psRGB{}, false, true)
	for x := -8; x <= 8; x++ {
		for y := ry + 1; y <= ry+4; y++ {
			b.set(x, y, 14, psRGB{62, 134, 156}, 4)
		}
		if x == -8 || x == 8 || x%4 == 0 {
			for z := 15; z <= 18; z++ {
				b.set(x, ry+4, z, psRGB{58, 54, 52}, 4)
			}
		} else {
			b.set(x, ry+4, 15, psRGB{178, 224, 238}, 1)
			b.set(x, ry+4, 16, psRGB{178, 224, 238}, 1)
		}
		b.set(x, ry+4, 18, psRGB{74, 62, 54}, 4)
	}
	b.fillBox(4, 6, ry+2, ry+3, 15, 16, psRGB{148, 56, 44}, 0)
	b.fillBox(4, 6, ry+2, ry+3, 17, 18, psRGB{62, 166, 68}, 3)
	b.set(5, ry+3, 18, psRGB{238, 76, 68}, 3)

	// Watertight solid terraced mansard terracotta roof (fills EVERY interior tile — ZERO scanline gaps!)
	for z := 23; z <= 33; z++ {
		step := z - 23
		xL := -rx - 2 + step
		xR := 17 + 2 - step
		if xL > -17 {
			xL = -17
		}
		if xR < 9 {
			xR = 9
		}
		curRY := ry + 2 - step
		if curRY < 1 {
			curRY = 1
		}
		for y := -curRY; y <= curRY; y++ {
			for x := xL; x <= xR; x++ {
				// Fill full top layer + 2-voxel-thick perimeter band so zero scanline gaps ever appear!
				onRim := y >= curRY-1 || y <= -curRY+1 || x <= xL+1 || x >= xR-1 || z == 33 || z == 23
				if !onRim {
					continue
				}
				c := roofA
				if x < -17 {
					c = roofDark
				} else if x > 9 {
					c = roofB
				}
				if step%3 == 0 {
					c = roofEdge
				} else if step%3 == 2 && x >= -17 && x <= 9 {
					c = roofHi
				} else if (x+step*2)%9 == 0 {
					c = roofDark
				}
				if z == 33 || (y == curRY && step == 0) {
					c = roofEdge
				}
				b.set(x, y, z, c, 1)
			}
		}
	}
	// Watertight lower right wing terracotta roof (x = 15..rx+2, z = 16..24)
	for z := 16; z <= 24; z++ {
		step := z - 16
		curRY := ry + 2 - step
		if curRY < 2 {
			curRY = 2
		}
		for y := -curRY; y <= curRY; y++ {
			for x := 15; x <= rx+2; x++ {
				if y < curRY-1 && y > -curRY+1 && x < rx+1 && z != 24 && z != 16 {
					continue
				}
				c := roofA
				if step%3 == 0 || z == 24 {
					c = roofEdge
				} else if x%8 == 0 {
					c = roofB
				}
				b.set(x, y, z, c, 1)
			}
		}
	}

	b.paintChimney(16, 2, 22, 34, psRGB{132, 126, 114}, psRGB{94, 88, 78})
	return b.build()
}

// ==================== 2. THE STARDROP SALOON (星之果实餐吧) ====================
// Stout, cozy Stardew tavern proportions (width 62px, depth 20px, maxZ 31px -> W/H ≈ 1.15!)
// with 100% solid roof backing, golden staggered brickwork, glowing wooden signs & ivy.
func buildSaloonModel() *psVoxelModel {
	b := newPSModelBuilder()
	brickHi := psRGB{234, 174, 102}
	brickMid := psRGB{196, 126, 68}
	brickDark := psRGB{142, 82, 46}
	mortar := psRGB{74, 42, 32}
	roofDark := psRGB{58, 36, 44}
	roofMid := psRGB{94, 72, 74}
	roofHi := psRGB{146, 128, 122}
	roofEdge := psRGB{34, 20, 26}
	woodDark := psRGB{74, 34, 28}
	woodMid := psRGB{122, 66, 42}

	const rx, ry = 28, 10
	const eaveZ = 16

	// Cozy realistic ~32-degree Stardew gable pitch (slope 0.55 instead of 1.0 -> zero "church spire" distortion!)
	roofHeightAt := func(x int) int {
		ax := x
		if ax < 0 {
			ax = -ax
		}
		if ax <= 4 {
			return eaveZ + 14 // sturdy flat shingle ridge beam
		}
		return eaveZ + 14 - ((ax-4)*11)/20
	}

	// 1. Watertight solid brick walls + interior attic wood slabs (ZERO grass bleed!)
	b.fillSolidGableBody(-rx, rx, -ry, ry, 0, eaveZ+14, roofHeightAt, func(x, y, z, rh int) (psRGB, uint8, bool) {
		if (x == -rx || x == rx) && z <= eaveZ {
			return woodDark, 4, true
		}
		if y == ry && z == eaveZ {
			return woodMid, 4, true
		}
		if z%2 == 0 || (x+(z/2%2)*2+60)%4 == 0 {
			return mortar, 0, true
		}
		bx := (x + (z/2%2)*2 + 60) / 4
		h := psHash2(bx, z)
		c := brickMid
		if h%3 == 0 {
			c = brickHi
		} else if h%5 == 0 {
			c = brickDark
		}
		if z >= rh-3 {
			c = psMixRGB(c, mortar, 0.55)
		}
		return c, 0, true
	}, psRGB{108, 62, 42})

	// 2. Attic cross-window under gable peak (x = 0, z = 21) & left warm parlor window (x = -17, z = 9)
	b.paintWindow(0, ry, 21, 3, 2, woodDark, psRGB{}, false, true)
	b.paintWindow(-17, ry, 9, 4, 3, woodDark, psRGB{}, false, true)

	// 3. Planked saloon door (x = 12..21, z = 3..14) + 3 wooden porch steps
	for z := 3; z <= 14; z++ {
		for x := 12; x <= 21; x++ {
			c := woodDark
			if x > 12 && x < 21 && z < 14 {
				if x%2 == 0 {
					c = psRGB{112, 46, 36}
				} else {
					c = psRGB{76, 30, 26}
				}
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.set(20, ry+1, 8, psRGB{246, 206, 98}, 2)
	for step := 0; step < 3; step++ {
		for x := 12; x <= 21; x++ {
			c := psRGB{196, 134, 72}
			if step%2 == 1 {
				c = psRGB{156, 98, 50}
			}
			b.set(x, ry+1+step, 2-step, c, 4)
			if 1-step >= 0 {
				b.set(x, ry+1+step, 1-step, woodDark, 4)
			}
		}
	}

	// 4. Iconic glowing warm wooden "THE STARDROP SALOON" signboard + "FOOD / SPIRITS" sub-sign
	signBg := psRGB{246, 186, 98}
	signRim := psRGB{138, 68, 42}
	signTxt := psRGB{122, 42, 34}
	for z := 8; z <= 16; z++ {
		for x := -8; x <= 8; x++ {
			if (x == -8 || x == 8) && (z == 8 || z == 16) {
				continue
			}
			c := signBg
			mat := uint8(2)
			if x == -8 || x == 8 || z == 8 || z == 16 {
				c = signRim
				mat = 4
			} else if (z == 14 || z == 12 || z == 10) && x >= -6 && x <= 6 && (x+z)%2 == 0 {
				c = signTxt
				mat = 0
			}
			b.set(x, ry+1, z, c, mat)
		}
	}
	b.fillBox(-1, 1, ry+2, ry+2, 17, 17, psRGB{255, 244, 174}, 2)
	for z := 2; z <= 6; z++ {
		for x := -6; x <= 6; x++ {
			c := psRGB{238, 174, 88}
			mat := uint8(2)
			if x == -6 || x == 6 || z == 2 || z == 6 {
				c = signRim
				mat = 4
			} else if z == 4 && x >= -4 && x <= 4 && x%2 == 0 {
				c = psRGB{178, 44, 34}
				mat = 0
			}
			b.set(x, ry+1, z, c, mat)
		}
	}

	// 5. Lush climbing green ivy creeping up the left brick wall & foundation
	ivyA := psRGB{92, 184, 46}
	ivyB := psRGB{48, 126, 36}
	ivyHi := psRGB{156, 224, 72}
	for _, pt := range [][2]int{
		{-26, 1}, {-25, 2}, {-26, 3}, {-24, 4}, {-25, 5}, {-27, 6}, {-26, 7},
		{-25, 8}, {-24, 9}, {-26, 10}, {-25, 11}, {-26, 12}, {-27, 13},
		{-20, 1}, {-15, 1}, {-10, 1}, {-4, 1}, {2, 1}, {7, 1}, {23, 1},
	} {
		c := ivyA
		if (pt[0]+pt[1])%3 == 0 {
			c = ivyHi
		} else if (pt[0]+pt[1])%2 == 0 {
			c = ivyB
		}
		b.set(pt[0], ry+1, pt[1], c, 3)
	}

	// 6. Watertight solid dark-shingled A-frame roof overhanging all 4 sides!
	b.paintSolidGableRoof(-rx-3, rx+3, -ry-2, ry+3, roofHeightAt, func(x, y, rz int) psRGB {
		c := roofMid
		if x < -4 {
			c = roofDark
			if (y+x)%4 == 0 {
				c = roofEdge
			}
		} else if x > 4 {
			if (y+x)%3 == 0 {
				c = roofHi
			} else if (y-x)%4 == 0 {
				c = roofDark
			}
		} else {
			if y%3 == 0 {
				c = roofEdge
			} else {
				c = psRGB{108, 86, 86}
			}
		}
		if y == ry+3 || x == -rx-3 || x == rx+3 {
			c = roofEdge
		}
		return c
	}, roofEdge)

	return b.build()
}

// ==================== 3. STARDEW FARMHOUSE CABIN (农舍与柴火棚木屋) ====================
// Authentic wide Stardew Farmhouse (width 64px, depth 24px, maxZ 31px -> W/H ≈ 1.18).
func buildFarmhouseModel() *psVoxelModel {
	b := newPSModelBuilder()
	plankA := psRGB{226, 166, 94}
	plankB := psRGB{198, 134, 68}
	plankDark := psRGB{134, 78, 38}
	outline := psRGB{68, 34, 22}
	roofA := psRGB{214, 72, 46}
	roofB := psRGB{174, 46, 30}
	roofHi := psRGB{244, 128, 82}
	roofDark := psRGB{108, 28, 22}

	const mainX0, mainX1 = -8, 28
	const shedX0 = -32
	const ry = 10
	const deckZ = 5
	const eaveZ = 17

	roofHeightAt := func(x int) int {
		cx := 10
		d := x - cx
		if d < 0 {
			d = -d
		}
		return eaveZ + 12 - (d*11)/18
	}

	// 1. Solid raised wooden porch deck (z = 0..deckZ, extending to y = ry+5) + stairs
	for z := 0; z <= deckZ; z++ {
		for y := -ry; y <= ry+5; y++ {
			for x := shedX0; x <= mainX1; x++ {
				if z > 0 && z < deckZ && y < ry+5 && x > shedX0 && x < mainX1 && y > -ry {
					continue
				}
				c := plankB
				if z == deckZ {
					if y%2 == 0 {
						c = plankA
					}
					if y == ry+5 {
						c = plankDark
					}
				} else {
					if x%2 == 0 {
						c = plankA
					}
					if z == 0 || z == deckZ-1 {
						c = plankDark
					}
				}
				b.set(x, y, z, c, 4)
			}
		}
	}
	for step := 0; step < 3; step++ {
		for x := 3; x <= 17; x++ {
			b.set(x, ry+6+step, max(0, deckZ-1-step*2), plankA, 4)
			if deckZ-2-step*2 >= 0 {
				b.set(x, ry+6+step, deckZ-2-step*2, plankDark, 4)
			}
		}
	}

	// 2. Solid vertical cedar plank main cabin body
	b.fillSolidGableBody(mainX0, mainX1, -ry, ry, deckZ, eaveZ+12, roofHeightAt, func(x, y, z, rh int) (psRGB, uint8, bool) {
		c := plankA
		if x%2 == 0 {
			c = plankB
		}
		if x%4 == 0 {
			c = psMixRGB(plankB, plankDark, 0.4)
		}
		if x == mainX0 || x == mainX1 || z == deckZ {
			c = plankDark
		}
		if z >= rh-3 {
			c = psMixRGB(c, outline, 0.45)
		}
		return c, 4, true
	}, psRGB{156, 102, 54})

	// 3. Front door + crimson doormat + green shuttered window + circular attic window
	for z := deckZ; z <= deckZ+9; z++ {
		for x := 7; x <= 13; x++ {
			c := psRGB{168, 102, 46}
			if x == 7 || x == 13 || z == deckZ+9 {
				c = outline
			} else if z >= deckZ+6 && z <= deckZ+7 && x >= 9 && x <= 11 {
				c = psRGB{168, 214, 242}
			} else if x == 12 && z == deckZ+4 {
				c = psRGB{248, 216, 118}
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.fillBox(7, 13, ry+1, ry+3, deckZ, deckZ, psRGB{168, 42, 36}, 0)
	b.paintWindow(-1, ry, deckZ+5, 3, 3, plankDark, psRGB{118, 174, 104}, true, false)
	for dz := -2; dz <= 2; dz++ {
		for dx := -2; dx <= 2; dx++ {
			if dx*dx+dz*dz > 5 {
				continue
			}
			c := psRGB{144, 198, 236}
			if dx == 0 || dz == 0 {
				c = plankDark
			}
			b.set(10+dx, ry, eaveZ+4+dz, c, 1)
		}
	}

	// 4. Solid attached left firewood shed filled with stacked cut log ends
	b.fillSolidGableBody(shedX0, mainX0-1, -ry, ry, deckZ, eaveZ-1, func(_ int) int { return eaveZ - 1 }, func(x, y, z, _ int) (psRGB, uint8, bool) {
		if y == ry {
			if x == shedX0 {
				return outline, 4, true
			}
			if z <= deckZ+8 {
				if (x+z)%3 == 0 {
					return psRGB{222, 168, 98}, 4, true
				}
				if (x*2+z)%3 == 0 {
					return psRGB{142, 82, 42}, 4, true
				}
				return psRGB{92, 48, 28}, 4, true
			}
			return psRGB{112, 58, 32}, 4, true
		}
		return plankDark, 4, true
	}, psRGB{92, 52, 30})
	// Solid slanted terracotta shed roof (ZERO gaps!)
	for y := -ry - 1; y <= ry+2; y++ {
		zRoof := eaveZ + (ry+2-y)/3
		for x := shedX0 - 1; x <= mainX0-1; x++ {
			c := roofB
			if (x+y)%6 == 0 || y == ry+2 || x == shedX0-1 {
				c = roofDark
			}
			b.set(x, y, zRoof, c, 1)
			b.set(x, y, zRoof-1, roofDark, 1)
		}
	}

	// 5. Watertight red-shingle main A-frame roof + bright ridge cap!
	b.paintSolidGableRoof(mainX0-2, mainX1+2, -ry-2, ry+3, roofHeightAt, func(x, y, rz int) psRGB {
		c := roofA
		if x >= 9 && x <= 11 {
			c = roofHi
			if y%3 == 0 {
				c = roofA
			}
		} else if (x+y)%3 == 0 {
			c = roofB
		}
		if x == mainX0-2 || x == mainX1+2 || y == ry+3 {
			c = roofDark
		}
		return c
	}, roofDark)

	b.paintChimney(20, 1, 22, 33, psRGB{158, 166, 174}, psRGB{106, 114, 122})
	return b.build()
}

// ==================== 4. 1 RIVER ROAD (河滨路1号 · 蓝灰不对称木屋) ====================
// Cozy wide proportions (width 62px, depth 20px, maxZ 31px -> W/H ≈ 1.15).
func buildRiverRoadHouseModel() *psVoxelModel {
	b := newPSModelBuilder()
	wallA := psRGB{178, 212, 228}
	wallB := psRGB{144, 182, 204}
	trim := psRGB{66, 86, 114}
	trimDark := psRGB{42, 54, 76}
	roofA := psRGB{92, 98, 102}
	roofB := psRGB{64, 68, 76}
	roofHi := psRGB{134, 138, 134}
	roofEdge := psRGB{34, 38, 46}

	const rx, ry = 28, 10
	const eaveZ = 15

	roofHeightAt := func(x int) int {
		peakX := -6
		if x <= peakX {
			return eaveZ + 15 - ((peakX-x)*12)/20
		}
		dx := x - peakX
		if dx <= 22 {
			return eaveZ + 15 - (dx*12)/20
		}
		return eaveZ + 2 - (dx-22)/3
	}

	b.fillSolidGableBody(-rx, rx, -ry, ry, 0, eaveZ+15, roofHeightAt, func(x, y, z, rh int) (psRGB, uint8, bool) {
		if x == -rx || x == rx || x == -14 || x == 2 || z == 12 || z == 0 {
			return trim, 4, true
		}
		if y == ry && z > 12 && z < 19 {
			if (x < -14 && z-12 == (x+24)/2) || (x > 2 && z-12 == (14-x)/2) {
				return trim, 4, true
			}
		}
		c := wallA
		if x%2 == 0 {
			c = wallB
		}
		if z >= rh-3 {
			c = psMixRGB(c, trimDark, 0.42)
		}
		return c, 4, true
	}, psRGB{74, 92, 112})

	for z := 1; z <= 10; z++ {
		for x := -9; x <= -3; x++ {
			c := psRGB{52, 114, 60}
			if x == -9 || x == -3 || z == 10 {
				c = trimDark
			} else if x == -4 && z == 5 {
				c = psRGB{246, 206, 94}
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.paintWindow(-21, ry, 6, 3, 3, trim, psRGB{}, false, false)
	b.paintWindow(15, ry, 6, 4, 3, trim, psRGB{}, false, true)
	b.paintWindow(-6, ry, 17, 3, 2, trim, psRGB{}, false, false)

	b.set(7, ry+1, 11, trimDark, 4)
	b.fillBox(6, 8, ry+1, ry+2, 6, 8, psRGB{148, 66, 62}, 0)

	b.paintSolidGableRoof(-rx-2, rx+2, -ry-2, ry+3, roofHeightAt, func(x, y, rz int) psRGB {
		c := roofA
		if x >= -7 && x <= -5 {
			c = roofHi
		} else if x < -7 {
			c = roofB
			if (x+y)%4 == 0 {
				c = roofEdge
			}
		} else if (x+y)%4 == 0 {
			c = roofHi
		} else if (x-y)%3 == 0 {
			c = roofB
		}
		if y == ry+3 || x == -rx-2 || x == rx+2 {
			c = roofEdge
		}
		return c
	}, roofEdge)

	b.paintChimney(-22, 0, 18, 29, psRGB{118, 124, 130}, psRGB{74, 80, 88})
	return b.build()
}

// ==================== 5. CLINT'S BLACKSMITH (克林特铁匠铺) ====================
// Authentic wide stone blacksmith + outdoor exhaust duct & furnace boiler (W/H ≈ 1.38).
func buildBlacksmithModel() *psVoxelModel {
	b := newPSModelBuilder()
	stoneA := psRGB{134, 126, 108}
	stoneB := psRGB{96, 92, 82}
	stoneDark := psRGB{52, 50, 48}
	roofA := psRGB{134, 62, 30}
	roofB := psRGB{96, 40, 20}
	roofHi := psRGB{168, 86, 44}
	roofEdge := psRGB{54, 22, 14}
	iron := psRGB{114, 120, 128}
	ironDark := psRGB{68, 72, 80}

	const x0, x1 = -28, 6
	const ry = 10
	const eaveZ = 16

	roofHeightAt := func(x int) int {
		cx := -11
		d := x - cx
		if d < 0 {
			d = -d
		}
		return eaveZ + 12 - (d*11)/18
	}

	b.fillSolidGableBody(x0, x1, -ry, ry, 0, eaveZ+12, roofHeightAt, func(x, y, z, rh int) (psRGB, uint8, bool) {
		if z%2 == 0 || (x+(z/2%2)*2+60)%4 == 0 {
			return stoneDark, 0, true
		}
		h := psHash2(x/3, z)
		c := stoneA
		if h%2 == 0 {
			c = stoneB
		}
		if z >= rh-3 {
			c = psMixRGB(c, stoneDark, 0.5)
		}
		return c, 0, true
	}, psRGB{68, 62, 56})

	// Barred forge window + glowing coal forge alcove + oak door
	for z := 11; z <= 16; z++ {
		for x := -15; x <= -7; x++ {
			c := psRGB{36, 36, 42}
			if x == -15 || x == -7 || z == 11 || z == 16 {
				c = ironDark
			} else if (x+15)%2 == 0 {
				c = psRGB{178, 184, 192}
			}
			b.set(x, ry, z, c, 1)
		}
	}
	for z := 1; z <= 8; z++ {
		for x := -24; x <= -13; x++ {
			if x == -24 || x == -13 || z == 8 {
				b.set(x, ry, z, ironDark, 1)
			} else if z <= 4 && x >= -21 && x <= -16 {
				b.set(x, ry, z, psRGB{246, 124, 46}, 2)
			} else {
				b.set(x, ry, z, psRGB{44, 34, 32}, 0)
			}
		}
	}
	for z := 1; z <= 9; z++ {
		for x := -5; x <= 2; x++ {
			c := psRGB{122, 66, 36}
			if x == -5 || x == 2 || z == 9 {
				c = stoneDark
			} else if x%2 == 0 {
				c = psRGB{94, 48, 28}
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.set(1, ry+1, 5, psRGB{246, 206, 98}, 2)

	b.paintSolidGableRoof(x0-2, x1+2, -ry-2, ry+3, roofHeightAt, func(x, y, rz int) psRGB {
		c := roofA
		if x >= -12 && x <= -10 {
			c = roofHi
		} else if (x+y)%3 == 0 {
			c = roofB
		}
		if y == ry+3 || x == x0-2 || x == x1+2 {
			c = roofEdge
		}
		return c
	}, roofEdge)

	b.paintChimney(-1, 1, 20, 31, psRGB{148, 154, 162}, psRGB{94, 100, 108})

	// Outdoor corrugated exhaust pipe + solid furnace boiler + wooden water barrel
	for x := x1 + 1; x <= 22; x++ {
		for dz := -2; dz <= 2; dz++ {
			c := iron
			if x%2 == 0 || dz == -2 || dz == 2 {
				c = ironDark
			}
			b.set(x, 1, 12+dz, c, 1)
			b.set(x, 2, 12+dz, c, 1)
		}
	}
	b.fillSolidGableBody(22, 33, -3, 7, 0, 15, func(_ int) int { return 15 }, func(x, y, z, _ int) (psRGB, uint8, bool) {
		c := psRGB{142, 126, 98}
		if z == 0 || z == 15 || x == 22 || x == 33 {
			c = ironDark
		} else if y == 7 && x >= 25 && x <= 30 && z >= 5 && z <= 9 {
			if z%2 == 0 {
				return psRGB{248, 134, 48}, 2, true
			}
			return ironDark, 1, true
		}
		return c, 0, true
	}, psRGB{74, 68, 62})
	b.fillBox(10, 14, 5, 9, 0, 7, psRGB{164, 94, 44}, 4)
	for x := 10; x <= 14; x++ {
		b.set(x, 9, 2, ironDark, 1)
		b.set(x, 9, 5, ironDark, 1)
	}

	return b.build()
}

// ==================== 6. COZY GABLE COTTAGE (诊所 / 柳树巷木屋 / 镇长庄园) ====================
func buildStardewCottageModel(roofA, roofB, wallA, wallB, trimCol, doorCol psRGB, halfW, halfD, wallH int, withClinicCross, withChimney bool) *psVoxelModel {
	b := newPSModelBuilder()
	trimDark := psMixRGB(trimCol, psRGB{24, 20, 26}, 0.45)
	roofHi := psMixRGB(roofA, psRGB{255, 246, 224}, 0.25)
	roofEdge := psMixRGB(roofB, psRGB{22, 16, 24}, 0.55)

	peakAdd := halfW * 5 / 9
	roofHeightAt := func(x int) int {
		d := x
		if d < 0 {
			d = -d
		}
		return wallH + peakAdd - (d*5)/9
	}

	b.fillSolidGableBody(-halfW, halfW, -halfD, halfD, 0, wallH+peakAdd, roofHeightAt, func(x, y, z, rh int) (psRGB, uint8, bool) {
		if z <= 1 {
			c := psRGB{134, 128, 118}
			if (x+z)%2 == 0 {
				c = psRGB{98, 94, 88}
			}
			return c, 0, true
		}
		if x == -halfW || x == halfW || (y == halfD && z == wallH-1) {
			return trimCol, 4, true
		}
		c := wallA
		if z%2 == 0 {
			c = wallB
		}
		if z >= rh-3 {
			c = psMixRGB(c, trimDark, 0.42)
		}
		return c, 0, true
	}, psRGB{112, 84, 62})

	for z := 1; z <= 9; z++ {
		for x := -3; x <= 3; x++ {
			c := doorCol
			if x == -3 || x == 3 || z == 9 {
				c = trimDark
			} else if z >= 6 && z <= 7 && x >= -1 && x <= 1 {
				c = psRGB{164, 214, 238}
			}
			b.set(x, halfD, z, c, 4)
		}
	}
	b.fillBox(-4, 4, halfD+1, halfD+2, 0, 1, psRGB{168, 164, 152}, 0)

	wxOff := halfW/2 + 2
	if wxOff < 9 {
		wxOff = 9
	}
	b.paintWindow(-wxOff, halfD, 6, 3, 3, trimCol, psRGB{}, false, true)
	b.paintWindow(wxOff, halfD, 6, 3, 3, trimCol, psRGB{}, false, false)

	if withClinicCross {
		cross := psRGB{218, 56, 56}
		b.fillBox(-1, 1, halfD+1, halfD+1, wallH+1, wallH+7, cross, 0)
		b.fillBox(-3, 3, halfD+1, halfD+1, wallH+3, wallH+5, cross, 0)
	} else {
		b.paintWindow(0, halfD, wallH+4, 2, 2, trimCol, psRGB{}, false, true)
	}

	b.paintSolidGableRoof(-halfW-2, halfW+2, -halfD-2, halfD+3, roofHeightAt, func(x, y, rz int) psRGB {
		c := roofA
		if x >= -1 && x <= 1 {
			c = roofHi
		} else if (x+y)%3 == 0 {
			c = roofB
		}
		if y == halfD+3 || x == -halfW-2 || x == halfW+2 {
			c = roofEdge
		}
		return c
	}, roofEdge)

	if withChimney {
		b.paintChimney(halfW-6, 0, wallH+2, wallH+peakAdd+3, psRGB{152, 146, 138}, psRGB{104, 98, 92})
	}
	return b.build()
}

// ==================== 7. PELICAN TOWN FOUNTAIN, FENCES & PROPS ====================

func buildFountainModel() *psVoxelModel {
	b := newPSModelBuilder()
	stoneHi := psRGB{196, 198, 202}
	stoneMid := psRGB{152, 156, 164}
	stoneDark := psRGB{98, 104, 114}
	water := psRGB{68, 166, 224}
	foam := psRGB{212, 242, 255}

	for z := 0; z <= 6; z++ {
		for y := -14; y <= 14; y++ {
			for x := -14; x <= 14; x++ {
				d2 := x*x + y*y
				if d2 > 196 {
					continue
				}
				if d2 >= 130 {
					c := stoneMid
					if z == 6 {
						c = stoneHi
					} else if y > 4 || z == 0 {
						c = stoneDark
					}
					b.set(x, y, z, c, 0)
				} else if z == 4 {
					c := water
					if d2 < 24 || (x+y)%5 == 0 {
						c = foam
					}
					b.set(x, y, z, c, 1)
				}
			}
		}
	}
	for z := 4; z <= 16; z++ {
		r := 3
		if z == 10 || z == 15 {
			r = 5
		}
		for y := -r; y <= r; y++ {
			for x := -r; x <= r; x++ {
				if x*x+y*y <= r*r {
					c := stoneHi
					if z == 16 || (z == 11 && x*x+y*y > 4) {
						c = foam
					} else if x > 0 && y > 0 {
						c = stoneDark
					}
					b.set(x, y, z, c, 1)
				}
			}
		}
	}
	return b.build()
}

func buildFenceSegmentModel(length int, horizontal bool) *psVoxelModel {
	b := newPSModelBuilder()
	woodHi := psRGB{212, 162, 102}
	woodMid := psRGB{174, 122, 68}
	woodDark := psRGB{112, 74, 42}
	half := length / 2
	for i := -half; i <= half; i++ {
		isPost := i == -half || i == half || (i+half)%7 == 0
		for z := 0; z <= 7; z++ {
			if !isPost && z != 3 && z != 6 {
				continue
			}
			c := woodMid
			if z == 7 || z == 6 {
				c = woodHi
			} else if z == 0 {
				c = woodDark
			}
			if horizontal {
				b.set(i, 0, z, c, 4)
				if isPost {
					b.set(i, 1, z, woodDark, 4)
				}
			} else {
				if isPost {
					b.set(-1, i, z, woodDark, 4)
					b.set(0, i, z, c, 4)
					b.set(1, i, z, woodHi, 4)
				} else {
					b.set(-1, i, z, woodDark, 4)
					b.set(0, i, z, c, 4)
				}
			}
		}
	}
	return b.build()
}

func buildBushModel(radius int, withBerries bool) *psVoxelModel {
	b := newPSModelBuilder()
	for z := 0; z <= radius+2; z++ {
		for y := -radius; y <= radius; y++ {
			for x := -radius; x <= radius; x++ {
				fz := float32(z-radius/2) / float32(radius)
				d2 := float32(x*x+y*y)/float32(radius*radius) + fz*fz*1.2
				if d2 > 1.0 || d2 < 0.45 && z > 1 {
					continue
				}
				h := psHash2F(x+z*3, y)
				lit := float32(z)/float32(radius+2)*0.6 + float32(-x-y+radius)/float32(3*radius)*0.3 + h*0.2
				var c psRGB
				switch {
				case withBerries && h > 0.90 && z >= 3:
					c = psRGB{236, 98, 122}
				case lit > 0.72:
					c = psRGB{98, 178, 72}
				case lit > 0.46:
					c = psRGB{56, 132, 58}
				default:
					c = psRGB{28, 82, 48}
				}
				b.set(x, y, z, c, 3)
			}
		}
	}
	return b.build()
}

func buildMailboxModel() *psVoxelModel {
	b := newPSModelBuilder()
	post := psRGB{132, 86, 52}
	box := psRGB{224, 228, 234}
	boxDark := psRGB{152, 160, 172}
	flag := psRGB{222, 62, 54}
	for z := 0; z <= 8; z++ {
		b.set(0, 0, z, post, 4)
	}
	b.fillBox(-2, 2, -1, 2, 8, 11, box, 1)
	b.fillBox(-2, 2, 2, 2, 8, 10, boxDark, 1)
	b.set(3, 0, 10, flag, 1)
	b.set(3, 0, 11, flag, 1)
	return b.build()
}

var _ = math.Pi

// ==================== 8. STARDEW-GRADE CHARACTERS & CAT (6 DISTINCT SILHOUETTES) ====================
//
// Each character is ~11px wide x 20-23px tall with distinct headwear, hairstyles,
// layered outfits, backpacks/capes, crisp dark eyes with white highlight glint,
// rosy cheeks, and animated leg/arm stride offsets. Combined with the 1px dark
// ink silhouette outline in renderCharacter(), every villager & player pops
// vividly against grass, sand, cobblestones, and shadows!

type psCharPart uint8

const (
	psPartBody psCharPart = 0
	psPartLegL psCharPart = 1
	psPartLegR psCharPart = 2
	psPartArmL psCharPart = 3
	psPartArmR psCharPart = 4
)

type psCharVoxel struct {
	dx, dy, dz int16
	col        psRGB
	part       psCharPart
}

type psCharModel struct {
	voxels []psCharVoxel
	maxZ   int16
}

type psCharBuilder struct {
	grid map[[3]int16]psCharVoxel
}

func newPSCharBuilder() *psCharBuilder {
	return &psCharBuilder{grid: make(map[[3]int16]psCharVoxel, 600)}
}

func (b *psCharBuilder) set(x, y, z int, c psRGB, part psCharPart) {
	k := [3]int16{int16(x), int16(y), int16(z)}
	b.grid[k] = psCharVoxel{dx: int16(x), dy: int16(y), dz: int16(z), col: c, part: part}
}

func (b *psCharBuilder) build() *psCharModel {
	m := &psCharModel{voxels: make([]psCharVoxel, 0, len(b.grid))}
	for _, v := range b.grid {
		if v.dz > m.maxZ {
			m.maxZ = v.dz
		}
		m.voxels = append(m.voxels, v)
	}
	return m
}

func buildStardewCharacter(styleIdx int) *psCharModel {
	b := newPSCharBuilder()
	skin := psRGB{252, 218, 188}
	skinShadow := psRGB{232, 186, 154}
	eye := psRGB{30, 24, 28}
	eyeGlint := psRGB{252, 250, 248}
	cheek := psRGB{246, 152, 146}
	boot := psRGB{72, 48, 36}
	bootHi := psRGB{108, 74, 52}

	type palette struct {
		hair, hairHi             psRGB
		shirt, shirtHi, accent   psRGB
		pants, pantsHi           psRGB
		hat, hatBand             psRGB
		longHair, skirt, cape    bool
		hatKind                  string // "straw" | "beret" | "cap" | "hood" | "wizard" | "sailor"
		backpack                 bool
	}

	pals := []palette{
		// 0: 草帽旅人 (Stardew Farmer: golden straw hat + red ribbon, blue overalls + white tee + backpack)
		{
			hair: psRGB{102, 64, 38}, hairHi: psRGB{142, 94, 56},
			shirt: psRGB{74, 144, 214}, shirtHi: psRGB{118, 184, 242}, accent: psRGB{228, 74, 62},
			pants: psRGB{56, 94, 154}, pantsHi: psRGB{82, 126, 188},
			hat: psRGB{244, 206, 108}, hatBand: psRGB{218, 62, 54},
			hatKind: "straw", backpack: true,
		},
		// 1: 樱粉贝雷 (Cozy Artist: rose beret, long plum hair, coral cardigan + pleated dark skirt)
		{
			hair: psRGB{68, 42, 68}, hairHi: psRGB{114, 72, 112},
			shirt: psRGB{240, 126, 156}, shirtHi: psRGB{252, 174, 196}, accent: psRGB{252, 244, 224},
			pants: psRGB{66, 62, 84}, pantsHi: psRGB{94, 88, 114},
			hat: psRGB{226, 96, 128}, hatBand: psRGB{252, 222, 148},
			longHair: true, skirt: true, hatKind: "beret",
		},
		// 2: 暖阳咖啡师 (Baker/Barista: terracotta cap, auburn hair, cream apron over warm espresso shirt)
		{
			hair: psRGB{126, 64, 36}, hairHi: psRGB{174, 98, 56},
			shirt: psRGB{248, 242, 224}, shirtHi: psRGB{255, 252, 242}, accent: psRGB{76, 144, 96},
			pants: psRGB{104, 74, 54}, pantsHi: psRGB{138, 102, 76},
			hat: psRGB{214, 108, 62}, hatBand: psRGB{118, 52, 34},
			hatKind: "cap",
		},
		// 3: 森林游侠 (Forest Ranger: emerald hooded cloak + golden clasp + tan tunic)
		{
			hair: psRGB{74, 54, 42}, hairHi: psRGB{112, 84, 64},
			shirt: psRGB{56, 148, 102}, shirtHi: psRGB{92, 186, 134}, accent: psRGB{246, 202, 88},
			pants: psRGB{72, 68, 58}, pantsHi: psRGB{104, 98, 84},
			hat: psRGB{46, 128, 86}, hatBand: psRGB{244, 204, 92},
			cape: true, hatKind: "hood", backpack: true,
		},
		// 4: 星夜巫师 (Stardew Wizard: tall pointed violet hat + gold star band + silver-lavender hair)
		{
			hair: psRGB{182, 168, 224}, hairHi: psRGB{224, 214, 250},
			shirt: psRGB{74, 62, 146}, shirtHi: psRGB{112, 96, 192}, accent: psRGB{250, 212, 92},
			pants: psRGB{48, 42, 96}, pantsHi: psRGB{74, 66, 134},
			hat: psRGB{92, 64, 168}, hatBand: psRGB{250, 212, 92},
			longHair: true, cape: true, hatKind: "wizard",
		},
		// 5: 海港水手 (Pelican Sailor: crisp white cap + blonde hair + navy collar + yellow neckerchief)
		{
			hair: psRGB{236, 194, 88}, hairHi: psRGB{252, 228, 142},
			shirt: psRGB{244, 246, 250}, shirtHi: psRGB{255, 255, 255}, accent: psRGB{248, 198, 56},
			pants: psRGB{44, 78, 138}, pantsHi: psRGB{68, 108, 174},
			hat: psRGB{248, 250, 254}, hatBand: psRGB{42, 74, 136},
			hatKind: "sailor",
		},
	}
	p := pals[psMod(styleIdx, len(pals))]

	// 1. Sturdy boots & separated legs (z = 0..4) tagged Left/Right for crisp walking stride!
	for z := 0; z <= 4; z++ {
		for y := -1; y <= 1; y++ {
			cL, cR := p.pants, p.pants
			if z <= 1 {
				cL, cR = boot, boot
				if y == 1 && z == 1 {
					cL, cR = bootHi, bootHi
				}
			} else if y == 1 {
				cL, cR = p.pantsHi, p.pantsHi
			}
			b.set(-2, y, z, cL, psPartLegL)
			b.set(-1, y, z, cL, psPartLegL)
			b.set(1, y, z, cR, psPartLegR)
			b.set(2, y, z, cR, psPartLegR)
		}
	}

	// 2. Torso (z = 5..11, width 7px: x = -3..3, y = -2..2)
	for z := 5; z <= 11; z++ {
		for y := -2; y <= 2; y++ {
			for x := -3; x <= 3; x++ {
				if (x == -3 || x == 3) && (y == -2 || y == 2) {
					continue
				}
				c := p.shirt
				if y == 2 {
					c = p.shirtHi
				}
				if p.skirt && z <= 6 {
					c = p.pants
					if y == 2 {
						c = p.pantsHi
					}
				} else if z == 11 {
					// Collar / scarf / bandana
					c = p.accent
				} else if z == 10 && x >= -1 && x <= 1 && y == 2 {
					c = p.accent // front scarf knot / tie / clasp
				} else if styleIdx == 0 && y == 2 && z >= 8 && z <= 10 && (x == -2 || x == 2) {
					c = psRGB{248, 246, 238} // white tee under denim overall straps
				} else if styleIdx == 2 && (x == -3 || x == 3 || y <= -1) && z >= 6 {
					c = psRGB{94, 62, 46} // warm espresso barista sleeves/back under cream apron
				} else if styleIdx == 5 && z >= 9 && (y <= 0 || x == -2 || x == 2) {
					c = p.hatBand // navy sailor collar
				}
				b.set(x, y, z, c, psPartBody)
			}
		}
	}

	// Optional flowing adventurer cloak/cape on back (y = -3) or cozy brown backpack!
	if p.cape {
		for z := 3; z <= 10; z++ {
			for x := -3; x <= 3; x++ {
				c := p.hat
				if z == 3 {
					c = p.accent
				}
				b.set(x, -3, z, c, psPartBody)
			}
		}
	}
	if p.backpack {
		for z := 6; z <= 10; z++ {
			for x := -2; x <= 2; x++ {
				c := psRGB{154, 96, 52}
				if z == 10 || x == -2 || x == 2 {
					c = psRGB{112, 66, 36}
				} else if z == 8 && x == 0 {
					c = psRGB{242, 206, 108} // brass buckle!
				}
				b.set(x, -3, z, c, psPartBody)
			}
		}
	}

	// 3. Articulated swinging arms (z = 5..10, x = -4 and +4)
	for z := 5; z <= 10; z++ {
		c := p.shirt
		if z <= 6 {
			c = skin // cute pixel hands!
		}
		if styleIdx == 2 && z >= 7 {
			c = psRGB{94, 62, 46}
		}
		b.set(-4, 0, z, c, psPartArmL)
		b.set(-4, 1, z, c, psPartArmL)
		b.set(4, 0, z, c, psPartArmR)
		b.set(4, 1, z, c, psPartArmR)
	}

	// 4. Expressive Stardew head (z = 12..17, x = -3..3, y = -2..3)
	for z := 12; z <= 17; z++ {
		for y := -2; y <= 3; y++ {
			for x := -3; x <= 3; x++ {
				if (x == -3 || x == 3) && (y == -2 || y == 3) {
					continue
				}
				c := skin
				if z == 12 && y == 3 {
					c = skinShadow
				}
				// Hair back, sides, and bangs
				if y <= -1 || z == 17 || ((x == -3 || x == 3) && y <= 1) || (z == 16 && y == 3 && (x <= -2 || x >= 2 || x == 0)) {
					c = p.hair
					if z >= 16 || x < 0 {
						c = p.hairHi
					}
				}
				// Crisp 2-pixel tall eyes with bright eye-glint pixel!
				if y == 3 && (x == -2 || x == 2) {
					if z == 14 {
						c = eye
					} else if z == 15 {
						c = eye
					}
				}
				if y == 3 && z == 15 && (x == -2 || x == 2) {
					// Tiny white sparkle in upper corner for anime/Stardew charm
					if x == -2 {
						c = eyeGlint
					}
				}
				// Rosy cheeks!
				if y == 3 && z == 13 && (x == -3 || x == 3) {
					c = cheek
				}
				b.set(x, y, z, c, psPartBody)
			}
		}
	}
	// Extra flowing long hair locks cascading down shoulders
	if p.longHair {
		for z := 8; z <= 14; z++ {
			for x := -3; x <= 3; x++ {
				c := p.hair
				if z >= 12 {
					c = p.hairHi
				}
				b.set(x, -3, z, c, psPartBody)
			}
			b.set(-4, 0, z, p.hair, psPartBody)
			b.set(4, 0, z, p.hair, psPartBody)
		}
	}

	// 5. Iconic distinct headwear per outfit (immediately readable from across Town Square!)
	hatHi := psMixRGB(p.hat, psRGB{255, 250, 236}, 0.25)
	hatDark := psMixRGB(p.hat, psRGB{32, 24, 28}, 0.30)
	switch p.hatKind {
	case "straw":
		// Wide sunny golden straw hat brim (z = 17..18) + banded crown (z = 19..21)
		for y := -4; y <= 4; y++ {
			for x := -5; x <= 5; x++ {
				if x*x*10+y*y*14 <= 260 {
					c := p.hat
					if y >= 2 || x < 0 {
						c = hatHi
					}
					if x*x+y*y > 16 && (x+y)%2 == 0 {
						c = hatDark
					}
					b.set(x, y, 18, c, psPartBody)
				}
			}
		}
		for z := 19; z <= 21; z++ {
			r := 3
			if z == 21 {
				r = 2
			}
			for y := -r; y <= r; y++ {
				for x := -r; x <= r; x++ {
					if x*x+y*y <= r*r+1 {
						c := p.hat
						if z == 19 {
							c = p.hatBand // bright red straw hat ribbon!
						} else if z == 21 {
							c = hatHi
						}
						b.set(x, y, z, c, psPartBody)
					}
				}
			}
		}

	case "beret":
		// Stylish tilted pastel-rose artist beret + tiny top stem!
		for z := 17; z <= 20; z++ {
			offX := z - 18
			for y := -3; y <= 3; y++ {
				for x := -4; x <= 4; x++ {
					if (x-offX)*(x-offX)+y*y*2 <= 16 {
						c := p.hat
						if z >= 19 {
							c = hatHi
						} else if z == 17 {
							c = hatDark
						}
						b.set(x, y, z, c, psPartBody)
					}
				}
			}
		}
		b.set(1, 0, 21, p.hatBand, psPartBody)

	case "cap":
		// Snug cozy newsboy/barista cap with forward visor!
		for z := 17; z <= 19; z++ {
			ryCap := 2
			rxCap := 3
			if z == 19 {
				rxCap = 2
			}
			for y := -ryCap; y <= ryCap; y++ {
				for x := -rxCap; x <= rxCap; x++ {
					if x*x+y*y <= rxCap*rxCap+1 {
						c := p.hat
						if z == 19 {
							c = hatHi
						}
						b.set(x, y, z, c, psPartBody)
					}
				}
			}
		}
		// Forward cap visor (y = 3..4, z = 17)
		for y := 3; y <= 4; y++ {
			for x := -3; x <= 3; x++ {
				b.set(x, y, 17, p.hatBand, psPartBody)
			}
		}

	case "hood":
		// Adventurer forest hood framing face + golden rim!
		for z := 13; z <= 19; z++ {
			for y := -2; y <= 3; y++ {
				for x := -4; x <= 4; x++ {
					if y == 3 && z < 17 && x >= -3 && x <= 3 {
						continue
					}
					if z >= 17 || y <= -2 || x == -4 || x == 4 {
						if x*x+y*y <= 17 {
							c := p.hat
							if z == 17 && y == 3 {
								c = p.hatBand
							} else if z >= 19 {
								c = hatHi
							}
							b.set(x, y, z, c, psPartBody)
						}
					}
				}
			}
		}

	case "wizard":
		// Iconic tall pointed Stardew Wizard hat with golden star band!
		for y := -4; y <= 4; y++ {
			for x := -5; x <= 5; x++ {
				if x*x+y*y <= 24 {
					c := p.hat
					if x*x+y*y > 16 {
						c = hatDark
					}
					b.set(x, y, 18, c, psPartBody)
				}
			}
		}
		for z := 19; z <= 25; z++ {
			step := z - 19
			r := max(1, 3-step/2)
			tipX := step / 3 // charming slight wizard hat bend!
			for y := -r; y <= r; y++ {
				for x := -r; x <= r; x++ {
					if x*x+y*y <= r*r+1 {
						c := p.hat
						if z == 19 {
							c = p.hatBand // bright golden band
						} else if z == 22 && y == r && x == 0 {
							c = p.hatBand // glowing star emblem!
						} else if z >= 23 {
							c = hatHi
						}
						b.set(x+tipX, y, z, c, psPartBody)
					}
				}
			}
		}

	case "sailor":
		// Crisp white harbor sailor cap with navy ribbon & gold anchor dot!
		for z := 18; z <= 20; z++ {
			r := 4
			if z == 18 {
				r = 3
			}
			for y := -3; y <= 3; y++ {
				for x := -r; x <= r; x++ {
					if x*x+y*y <= r*r {
						c := p.hat
						if z == 18 {
							c = p.hatBand
						}
						b.set(x, y, z, c, psPartBody)
					}
				}
			}
		}
		b.set(0, 3, 18, p.accent, psPartBody)
	}

	return b.build()
}

// buildPlumpCatModel makes 橘团 brighter, chubbier, and unmistakably readable!
func buildPlumpCatModel() *psVoxelModel {
	b := newPSModelBuilder()
	fur := psRGB{248, 158, 62}
	furHi := psRGB{255, 196, 108}
	cream := psRGB{255, 238, 206}
	stripe := psRGB{186, 86, 34}
	eye := psRGB{30, 24, 24}
	earPink := psRGB{246, 162, 166}

	// Plump tabby body (x = -2..2, y = -3..2, z = 0..5)
	for z := 0; z <= 5; z++ {
		for y := -3; y <= 2; y++ {
			for x := -2; x <= 2; x++ {
				if (x == -2 || x == 2) && (y == -3 || y == 2) {
					continue
				}
				c := fur
				if z == 0 || (y == 2 && x >= -1 && x <= 1 && z <= 3) {
					c = cream
				} else if z == 5 && (y == -2 || y == 0) {
					c = stripe
				} else if z >= 4 {
					c = furHi
				}
				b.set(x, y, z, c, 0)
			}
		}
	}
	// Cute round head (y = 2..4, z = 4..8) + bright eyes + pink nose + perked ears!
	for z := 4; z <= 8; z++ {
		for y := 2; y <= 4; y++ {
			for x := -2; x <= 2; x++ {
				if (x == -2 || x == 2) && z == 8 && y == 4 {
					continue
				}
				c := fur
				if z >= 7 {
					c = furHi
				}
				if y == 4 && z == 6 && (x == -1 || x == 1) {
					c = eye
				} else if y == 4 && z == 5 && x == 0 {
					c = earPink
				} else if y == 4 && z == 4 && x >= -1 && x <= 1 {
					c = cream
				}
				b.set(x, y, z, c, 0)
			}
		}
	}
	// Perked tabby ears with pink inside
	b.set(-2, 3, 9, stripe, 0)
	b.set(-1, 3, 9, earPink, 0)
	b.set(2, 3, 9, stripe, 0)
	b.set(1, 3, 9, earPink, 0)
	// Upright curled striped tail
	for z := 3; z <= 8; z++ {
		c := fur
		if z == 5 || z == 7 {
			c = stripe
		} else if z == 8 {
			c = cream
		}
		b.set(0, -4, z, c, 0)
	}
	return b.build()
}

// ==================== 9. EXQUISITE FARM CROPS, FLOWER BOUQUETS, TRASH CANS & WELL ====================

// buildCropStageModel builds a handcrafted voxel model for 7 crops/bouquets
// across 3 visual stages (stage 0=sprout, 1=growing, 2=lush mature/blooming).
// Species: "parsnip" | "pumpkin" | "potato" | "cauliflower" | "tulip" | "sunflower" | "lavender"
func buildCropStageModel(species string, stage int) *psVoxelModel {
	b := newPSModelBuilder()
	leafDark := psRGB{44, 118, 48}
	leafMid := psRGB{84, 168, 62}
	leafHi := psRGB{142, 212, 86}
	stemCol := psRGB{58, 134, 52}

	if stage <= 0 {
		// Stage 0: Tender spring sprout with 2 tiny curled cotyledons!
		b.set(0, 0, 1, stemCol, 3)
		b.set(0, 0, 2, stemCol, 3)
		b.set(-1, 0, 3, leafMid, 3)
		b.set(-2, 0, 3, leafHi, 3)
		b.set(1, 0, 3, leafMid, 3)
		b.set(2, 0, 3, leafHi, 3)
		b.set(0, 1, 2, leafDark, 3)
		return b.build()
	}

	if stage == 1 {
		// Stage 1: Healthy leafy tuft preparing to bloom/fruit
		for z := 1; z <= 5; z++ {
			b.set(0, 0, z, stemCol, 3)
		}
		for _, pt := range [][3]int{
			{-2, 0, 3}, {-3, 0, 4}, {-1, 1, 4}, {-2, -1, 4},
			{2, 0, 3}, {3, 0, 4}, {1, 1, 4}, {2, -1, 4},
			{0, 2, 3}, {0, -2, 3}, {-1, 0, 5}, {1, 0, 5},
		} {
			c := leafMid
			if pt[2] >= 4 && pt[0] <= 0 {
				c = leafHi
			} else if pt[1] > 0 {
				c = leafDark
			}
			b.set(pt[0], pt[1], pt[2], c, 3)
		}
		// Subtle bud hint for flower bouquets
		switch species {
		case "tulip":
			b.set(0, 0, 6, psRGB{242, 108, 132}, 3)
		case "sunflower":
			b.set(0, 0, 6, psRGB{246, 206, 72}, 3)
		case "lavender":
			b.set(0, 0, 6, psRGB{174, 132, 232}, 3)
		}
		return b.build()
	}

	// Stage 2: Exquisite mature vegetables & vibrant flower bouquets!
	switch species {
	case "parsnip":
		// Creamy ivory parsnip root peeking out of rich soil + lush feathery green crown!
		ivory := psRGB{248, 238, 206}
		ivorySh := psRGB{218, 202, 162}
		for z := 1; z <= 4; z++ {
			r := 2
			if z == 1 {
				r = 1
			}
			for y := -r; y <= r; y++ {
				for x := -r; x <= r; x++ {
					if x*x+y*y <= r*r {
						c := ivory
						if x > 0 || y > 0 {
							c = ivorySh
						}
						b.set(x, y, z, c, 0)
					}
				}
			}
		}
		for z := 5; z <= 9; z++ {
			spread := z - 4
			for _, dx := range []int{-spread, -spread / 2, 0, spread / 2, spread} {
				if dx < -4 || dx > 4 {
					continue
				}
				c := leafMid
				if z >= 8 {
					c = leafHi
				} else if dx > 1 {
					c = leafDark
				}
				b.set(dx, 0, z, c, 3)
				if z <= 7 {
					b.set(dx/2, 1, z, leafDark, 3)
					b.set(dx/2, -1, z, leafHi, 3)
				}
			}
		}

	case "pumpkin":
		// Plump ribbed golden-orange pumpkin nestled on curling emerald vines!
		pumpHi := psRGB{252, 168, 52}
		pumpMid := psRGB{236, 122, 34}
		pumpRib := psRGB{184, 78, 22}
		for _, v := range [][2]int{{-5, 1}, {-4, 2}, {4, -2}, {5, -1}, {-3, -3}, {3, 3}} {
			b.set(v[0], v[1], 1, leafDark, 3)
			b.set(v[0], v[1], 2, leafMid, 3)
		}
		for z := 1; z <= 7; z++ {
			rad := 4
			if z == 1 || z == 7 {
				rad = 2
			} else if z == 2 || z == 6 {
				rad = 3
			}
			for y := -rad; y <= rad; y++ {
				for x := -rad; x <= rad; x++ {
					if x*x+y*y > rad*rad+1 {
						continue
					}
					c := pumpMid
					if x == -2 || x == 2 {
						c = pumpRib // classic sculpted pumpkin ribs!
					} else if x <= 0 && z >= 5 {
						c = pumpHi
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		// Curled green pumpkin stem on top
		b.set(0, 0, 8, stemCol, 3)
		b.set(0, 0, 9, leafHi, 3)
		b.set(1, 0, 9, leafMid, 3)

	case "potato":
		// Lush bushy leaves + white potato flowers + round russet potatoes around the base!
		spudHi := psRGB{218, 174, 114}
		spudMid := psRGB{178, 132, 78}
		spudDark := psRGB{126, 88, 48}
		for _, off := range [][2]int{{-3, 2}, {2, 2}, {0, 3}} {
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					c := spudMid
					if dx < 0 {
						c = spudHi
					} else if dy > 0 {
						c = spudDark
					}
					b.set(off[0]+dx, off[1]+dy, 1, c, 0)
					b.set(off[0]+dx, off[1]+dy, 2, c, 0)
				}
			}
		}
		for z := 2; z <= 7; z++ {
			for y := -2; y <= 2; y++ {
				for x := -3; x <= 3; x++ {
					if x*x+y*y*2 <= 10 && ((x+y+z)%2 == 0 || z >= 5) {
						c := leafMid
						if z >= 6 {
							c = leafHi
						} else if y > 0 {
							c = leafDark
						}
						b.set(x, y, z, c, 3)
					}
				}
			}
		}
		// Tiny starry white potato blossoms!
		b.set(-2, 1, 8, psRGB{252, 248, 236}, 3)
		b.set(2, 0, 8, psRGB{252, 248, 236}, 3)
		b.set(0, -1, 8, psRGB{250, 224, 108}, 3)

	case "cauliflower":
		// Broad sculptural blue-green outer leaves cradling a snowy-white bumpy curd dome!
		tealLeaf := psRGB{56, 138, 102}
		tealHi := psRGB{94, 178, 134}
		curdHi := psRGB{254, 252, 244}
		curdMid := psRGB{234, 230, 214}
		for y := -4; y <= 4; y++ {
			for x := -4; x <= 4; x++ {
				d2 := x*x + y*y
				if d2 >= 9 && d2 <= 20 {
					c := tealLeaf
					if x < 0 || y < 0 {
						c = tealHi
					}
					b.set(x, y, 2, c, 3)
					b.set(x, y, 3, c, 3)
				}
			}
		}
		for z := 2; z <= 7; z++ {
			r := 3
			if z >= 6 {
				r = 2
			}
			for y := -r; y <= r; y++ {
				for x := -r; x <= r; x++ {
					if x*x+y*y <= r*r {
						c := curdHi
						if (x+y+z)%3 == 0 {
							c = curdMid
						}
						b.set(x, y, z, c, 0)
					}
				}
			}
		}

	case "tulip":
		// Exquisite multi-stem tulip bouquet (crimson, coral-pink & warm butter-gold goblets!)
		blooms := []struct {
			ox, oy, h int
			cA, cB    psRGB
		}{
			{-3, 1, 9, psRGB{238, 72, 102}, psRGB{255, 146, 166}},
			{0, -1, 11, psRGB{248, 114, 146}, psRGB{255, 194, 208}},
			{3, 1, 9, psRGB{248, 164, 72}, psRGB{255, 222, 138}},
			{-1, 2, 8, psRGB{232, 66, 98}, psRGB{252, 138, 160}},
		}
		for _, fl := range blooms {
			for z := 1; z <= fl.h-2; z++ {
				b.set(fl.ox, fl.oy, z, stemCol, 3)
			}
			b.set(fl.ox-1, fl.oy, 3, leafHi, 3)
			b.set(fl.ox+1, fl.oy, 4, leafMid, 3)
			// Goblet tulip blossom
			for dx := -1; dx <= 1; dx++ {
				b.set(fl.ox+dx, fl.oy, fl.h-1, fl.cA, 3)
				b.set(fl.ox+dx, fl.oy, fl.h, fl.cB, 3)
			}
			b.set(fl.ox, fl.oy-1, fl.h-1, fl.cA, 3)
			b.set(fl.ox, fl.oy+1, fl.h-1, fl.cB, 3)
		}

	case "sunflower":
		// Radiant tall sunflower bouquet facing the sun!
		petalHi := psRGB{255, 224, 68}
		petalMid := psRGB{244, 178, 36}
		seedCol := psRGB{94, 54, 34}
		for _, off := range [][3]int{{-2, 1, 10}, {2, -1, 12}} {
			ox, oy, topZ := off[0], off[1], off[2]
			for z := 1; z <= topZ-2; z++ {
				b.set(ox, oy, z, stemCol, 3)
			}
			b.set(ox-1, oy, 4, leafHi, 3)
			b.set(ox+1, oy, 5, leafMid, 3)
			for dz := -2; dz <= 2; dz++ {
				for dx := -2; dx <= 2; dx++ {
					if dx*dx+dz*dz > 5 {
						continue
					}
					c := petalHi
					if dx*dx+dz*dz <= 1 {
						c = seedCol
					} else if (dx+dz)%2 == 0 {
						c = petalMid
					}
					b.set(ox+dx, oy, topZ+dz, c, 3)
					b.set(ox+dx, oy+1, topZ+dz, c, 3)
				}
			}
		}

	case "lavender":
		// Romantic swaying violet-lavender flower bouquet!
		lavDark := psRGB{126, 86, 194}
		lavMid := psRGB{168, 124, 236}
		lavHi := psRGB{216, 186, 255}
		for _, off := range [][3]int{{-3, 1, 9}, {-1, -1, 11}, {1, 2, 10}, {3, 0, 9}, {0, 0, 12}} {
			ox, oy, h := off[0], off[1], off[2]
			for z := 1; z <= 5; z++ {
				b.set(ox, oy, z, leafMid, 3)
			}
			for z := 5; z <= h; z++ {
				c := lavMid
				if z >= h-1 {
					c = lavHi
				} else if z%2 == 0 {
					c = lavDark
				}
				b.set(ox, oy, z, c, 3)
				if z >= 6 && z <= h-1 {
					b.set(ox-1, oy, z, lavHi, 3)
					b.set(ox+1, oy, z, lavDark, 3)
				}
			}
		}
	}

	return b.build()
}

// buildTrashCanModel builds a classic Stardew ribbed galvanized-metal trash bin
// (lidOpen=false for closed lid, lidOpen=true for dramatically popped lid!).
func buildTrashCanModel(lidOpen bool) *psVoxelModel {
	b := newPSModelBuilder()
	steelHi := psRGB{188, 198, 208}
	steelMid := psRGB{138, 148, 160}
	steelDark := psRGB{82, 90, 102}
	outline := psRGB{44, 48, 56}

	// Cylindrical ribbed metal body (r = 4, z = 0..11)
	for z := 0; z <= 11; z++ {
		for y := -4; y <= 4; y++ {
			for x := -4; x <= 4; x++ {
				d2 := x*x + y*y
				if d2 > 18 || (z > 0 && d2 < 10) {
					continue
				}
				c := steelMid
				if x < -1 {
					c = steelHi
				} else if x > 2 || y > 2 {
					c = steelDark
				}
				if x%2 == 0 && z > 1 && z < 10 {
					c = psMixRGB(c, steelDark, 0.25) // vertical metal ribs
				}
				if z == 0 || z == 11 {
					c = outline
				}
				b.set(x, y, z, c, 1)
			}
		}
	}
	// Dark interior rim when lid is popped open
	if lidOpen {
		for y := -3; y <= 3; y++ {
			for x := -3; x <= 3; x++ {
				if x*x+y*y <= 9 {
					b.set(x, y, 10, psRGB{36, 38, 44}, 0)
				}
			}
		}
	}
	// Lid (closed flat on z=12..13, or popped & tilted up to z=15..17!)
	lidZ := 12
	lidOffX := 0
	if lidOpen {
		lidZ = 15
		lidOffX = 3
	}
	for y := -4; y <= 4; y++ {
		for x := -4; x <= 4; x++ {
			d2 := x*x + y*y
			if d2 > 20 {
				continue
			}
			c := steelHi
			if d2 > 14 {
				c = outline
			} else if x > 1 {
				c = steelMid
			}
			dz := 0
			if lidOpen && x > 0 {
				dz = 1
			}
			b.set(x+lidOffX, y, lidZ+dz, c, 1)
		}
	}
	// Lid handle loop
	for x := -1; x <= 1; x++ {
		b.set(x+lidOffX, 0, lidZ+2, outline, 1)
	}
	return b.build()
}

// buildScarecrowModel builds a charming Stardew-inspired farm scarecrow with straw hat!
func buildScarecrowModel() *psVoxelModel {
	b := newPSModelBuilder()
	post := psRGB{126, 82, 48}
	shirt := psRGB{196, 86, 62}
	straw := psRGB{242, 206, 104}
	head := psRGB{236, 198, 128}
	eye := psRGB{36, 28, 28}
	for z := 0; z <= 14; z++ {
		b.set(0, 0, z, post, 4)
	}
	// Outstretched wooden crossbar arms + straw cuffs
	for x := -7; x <= 7; x++ {
		c := post
		if x >= -4 && x <= 4 {
			c = shirt
		} else if x == -7 || x == 7 {
			c = straw
		}
		b.set(x, 0, 10, c, 4)
		b.set(x, 0, 11, c, 4)
	}
	// Tunic torso
	b.fillBox(-3, 3, -1, 1, 6, 11, shirt, 0)
	// Smiling burlap pumpkin/straw head
	b.fillBox(-2, 2, -2, 2, 12, 16, head, 0)
	b.set(-1, 2, 14, eye, 0)
	b.set(1, 2, 14, eye, 0)
	// Pointy straw hat
	for y := -4; y <= 4; y++ {
		for x := -4; x <= 4; x++ {
			if x*x+y*y <= 18 {
				b.set(x, y, 17, straw, 1)
			}
		}
	}
	b.fillBox(-2, 2, -2, 2, 18, 20, psRGB{218, 168, 72}, 1)
	return b.build()
}

// buildFarmWellModel builds a rustic stone & wooden roofed watering well beside the farm.
func buildFarmWellModel() *psVoxelModel {
	b := newPSModelBuilder()
	stoneA := psRGB{156, 154, 146}
	stoneB := psRGB{112, 114, 110}
	water := psRGB{56, 148, 204}
	wood := psRGB{132, 84, 48}
	roof := psRGB{186, 84, 54}
	for z := 0; z <= 7; z++ {
		for y := -6; y <= 6; y++ {
			for x := -6; x <= 6; x++ {
				d2 := x*x + y*y
				if d2 > 38 {
					continue
				}
				if d2 >= 20 {
					c := stoneA
					if (x+y+z)%2 == 0 {
						c = stoneB
					}
					b.set(x, y, z, c, 0)
				} else if z == 5 {
					b.set(x, y, z, water, 1)
				}
			}
		}
	}
	for z := 7; z <= 16; z++ {
		b.set(-5, 0, z, wood, 4)
		b.set(5, 0, z, wood, 4)
	}
	for x := -7; x <= 7; x++ {
		for y := -5; y <= 5; y++ {
			dz := 5 - int(math.Abs(float64(y)))
			b.set(x, y, 15+dz/2, roof, 1)
		}
	}
	return b.build()
}
