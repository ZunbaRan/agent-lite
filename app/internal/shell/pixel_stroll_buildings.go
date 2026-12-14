package shell

import "math"

// ==================== STARDEW-INSPIRED SPRITE-STACKED ARCHITECTURE ====================
//
// Handcrafted 2.5D Sprite-Stacked voxel buildings modeled directly after Stardew
// Valley's Pelican Town architecture (ConcernedApe's 3/4 orthographic style):
//   - Front-facing pitched A-frame gables & terraced mansard roofs with 1px dark
//     architectural outlines, ridge caps, staggered roof shingles, and deep
//     diagonal cast shadows under overhanging eaves.
//   - Rich material pixel texturing: horizontal clapboard siding, vertical wood
//     planks, staggered warm brick/stone masonry, corner timber pillars, recessed
//     multi-pane windows with sky-blue glints (or warm amber glow), climbing ivy,
//     wooden porches, balconies, chimneys, mailboxes, and hanging signboards.
//   - Every voxel carries (dx, dy, dz, col, mat) and renders into the shared
//     physical depth buffer, so toggling 2.15x vertical slice-explosion cleanly
//     separates every 2D voxel layer with zero 3D meshes!

// psModelBuilder helps assemble crisp, richly textured voxel buildings cleanly.
type psModelBuilder struct {
	grid map[[3]int8]psVoxel
}

func newPSModelBuilder() *psModelBuilder {
	return &psModelBuilder{grid: make(map[[3]int8]psVoxel, 2048)}
}

func (b *psModelBuilder) set(x, y, z int, c psRGB, mat uint8) {
	if x < -120 || x > 120 || y < -120 || y > 120 || z < -20 || z > 120 {
		return
	}
	k := [3]int8{int8(x), int8(y), int8(z)}
	b.grid[k] = psVoxel{dx: int8(x), dy: int8(y), dz: int8(z), col: c, mat: mat}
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

func (b *psModelBuilder) fillShell(x0, x1, y0, y1, z0, z1 int, fn func(x, y, z int) (psRGB, uint8, bool)) {
	for z := z0; z <= z1; z++ {
		for y := y0; y <= y1; y++ {
			for x := x0; x <= x1; x++ {
				if x != x0 && x != x1 && y != y0 && y != y1 && z != z0 && z != z1 {
					continue
				}
				if c, mat, ok := fn(x, y, z); ok {
					b.set(x, y, z, c, mat)
				}
			}
		}
	}
}

// paintWindow draws a recessed Stardew multi-pane window with frame, mullions,
// glass sky glint (or warm interior glow), and optional shutters onto a front wall.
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
		matGlass = 2 // emissive!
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
				b.set(x, y, z, darkFrame, 4) // cross mullions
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
	// Recessed windowsill protruding +1 in Y
	for x := cx - halfW; x <= cx+halfW; x++ {
		b.set(x, y+1, cz-halfH, frameCol, 4)
	}
	// Optional slatted green/painted wooden shutters flanking the window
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

// paintChimney adds a staggered stone/brick chimney with dark flue opening.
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
	// Rim collar just below top
	for y := cy - 3; y <= cy+3; y++ {
		for x := cx - 3; x <= cx+3; x++ {
			if x == cx-3 || x == cx+3 || y == cy-3 || y == cy+3 {
				if (x == cx-3 || x == cx+3) && (y == cy-3 || y == cy+3) {
					continue
				}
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
// Modeled after Pierres_shop.png: warm horizontal cream clapboard siding, dark
// timber pillars, tall terracotta tiled mansard/hipped roof with lower right wing,
// brick chimney, 2nd-floor balcony with green door & flower pot, blue double
// storefront glass doors, hanging "Pierre's" wood sign, bulletin board & calendar!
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

	const rx, ry = 30, 14

	// 1. Two-story main clapboard walls (z = 0..27) + brick foundation (z = 0..2)
	// Front gable-beveled upper wall follows roof outline cleanly.
	b.fillShell(-rx, rx, -ry, ry, 0, 27, func(x, y, z int) (psRGB, uint8, bool) {
		// Upper right wing steps down at z > 18
		if x > 14 && z > 18 {
			return psRGB{}, 0, false
		}
		// Upper left bevel under roof slope
		if x < -14 && z > 27-(-14-x) {
			return psRGB{}, 0, false
		}
		if x > 6 && x <= 14 && z > 27-(x-6) {
			return psRGB{}, 0, false
		}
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
		// Vertical structural timber pillars (iconic Pierre's 3-bay facade)
		if x == -rx || x == rx || x == -14 || x == 14 {
			c := timber
			if x == -rx || x == rx {
				c = timberDark
			}
			return c, 4, true
		}
		// Horizontal floor-divider timber beam at z = 14
		if z == 14 {
			return timber, 4, true
		}
		// Horizontal clapboard siding with crisp eave cast shadow
		c := clapA
		if z%2 == 0 {
			c = clapB
		}
		if z == 26 || z == 27 || z == 13 || (x > 14 && z >= 17) {
			c = clapShadow // baked under-eave AO shadow!
		}
		// Diagonal eave shadow on left/right upper corners
		if y == ry && x < -14 && z >= 23-(-14-x) {
			c = clapShadow
		}
		return c, 0, true
	})

	// 2. Storefront blue-glass double doors (right-center bay: x = 0..12, z = 1..11)
	for z := 1; z <= 11; z++ {
		for x := 0; x <= 12; x++ {
			if x == 0 || x == 12 || z == 11 {
				b.set(x, ry, z, timberDark, 4)
			} else if x == 6 {
				b.set(x, ry, z, timber, 4) // center door frame
			} else if z == 5 {
				b.set(x, ry, z, psRGB{196, 168, 128}, 4) // brass push bar
			} else {
				c := psRGB{134, 198, 228}
				if z < 5 {
					c = psRGB{104, 174, 210}
				}
				if (x == 3 && z == 8) || (x == 9 && z == 8) || (x == 4 && z == 9) || (x == 10 && z == 9) {
					c = psRGB{234, 248, 255} // crisp diagonal glass glint
				}
				b.set(x, ry, z, c, 1)
			}
		}
	}
	// White "OPEN" sign hanging inside left door + silver handles
	b.fillBox(2, 4, ry+1, ry+1, 7, 9, psRGB{232, 238, 236}, 0)
	b.set(5, ry+1, 4, psRGB{226, 232, 236}, 1)
	b.set(7, ry+1, 4, psRGB{226, 232, 236}, 1)

	// 3. Hanging wooden "Pierre's" signboard + bulletin board & calendar (x = -12..-2)
	b.fillBox(-12, -2, ry+1, ry+1, 9, 12, psRGB{164, 98, 56}, 4)
	for x := -12; x <= -2; x++ {
		b.set(x, ry+1, 12, timberDark, 4)
		b.set(x, ry+1, 9, timberDark, 4)
	}
	// Warm golden lettering strokes on signboard
	for _, lx := range []int{-10, -8, -6, -4} {
		b.set(lx, ry+1, 10, psRGB{248, 206, 118}, 2)
		b.set(lx, ry+1, 11, psRGB{248, 206, 118}, 2)
	}
	// Bulletin board & calendar papers below sign (z = 4..8)
	b.fillBox(-12, -2, ry, ry, 4, 8, psRGB{118, 72, 44}, 4)
	b.fillBox(-11, -9, ry+1, ry+1, 4, 6, psRGB{246, 240, 222}, 0) // calendar!
	b.fillBox(-7, -5, ry+1, ry+1, 5, 7, psRGB{248, 244, 212}, 0)  // help-wanted note!
	b.fillBox(-4, -3, ry+1, ry+1, 4, 6, psRGB{236, 244, 224}, 0)  // quest flyer!

	// 4. Left parlor window with tiny curtains (x = -22, z = 7) & right hanging purple flower basket
	b.paintWindow(-22, ry, 7, 3, 3, timber, psRGB{}, false, false)
	// Hanging flower basket on right wing (x = 22, z = 8..10)
	b.set(22, ry+1, 12, timberDark, 4)
	b.fillBox(21, 23, ry+1, ry+2, 8, 9, psRGB{118, 56, 104}, 0) // purple pot
	b.fillBox(21, 23, ry+1, ry+2, 10, 10, psRGB{92, 186, 72}, 3)
	b.set(22, ry+2, 10, psRGB{236, 124, 198}, 3) // blossom
	b.fillBox(17, 19, ry+1, ry+1, 5, 7, psRGB{232, 236, 240}, 0) // right flyer

	// 5. Second-floor green balcony door + sky-blue railing + potted plant!
	for z := 16; z <= 24; z++ {
		for x := -3; x <= 3; x++ {
			c := psRGB{54, 114, 58} // deep forest green balcony door
			if x == -3 || x == 3 || z == 24 {
				c = timberDark
			} else if z >= 21 && z <= 22 && x >= -1 && x <= 1 {
				c = psRGB{164, 218, 236} // door window pane
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.paintWindow(-9, ry, 21, 2, 2, timber, psRGB{}, false, true)
	// Protruding 2nd-floor wooden/iron balcony (y = ry+1..ry+4, z = 15..19)
	for x := -8; x <= 7; x++ {
		for y := ry + 1; y <= ry+4; y++ {
			b.set(x, y, 15, psRGB{62, 134, 156}, 4) // teal balcony floor
		}
		if x == -8 || x == 7 || x%3 == 0 {
			for z := 16; z <= 19; z++ {
				b.set(x, ry+4, z, psRGB{58, 54, 52}, 4)
			}
		} else {
			b.set(x, ry+4, 16, psRGB{178, 224, 238}, 1)
			b.set(x, ry+4, 17, psRGB{178, 224, 238}, 1)
		}
		b.set(x, ry+4, 19, psRGB{74, 62, 54}, 4) // top handrail
	}
	// Balcony flower pot on right corner
	b.fillBox(3, 5, ry+2, ry+3, 16, 17, psRGB{148, 56, 44}, 0)
	b.fillBox(3, 5, ry+2, ry+3, 18, 19, psRGB{62, 166, 68}, 3)
	b.set(4, ry+3, 19, psRGB{238, 76, 68}, 3)

	// 6. Iconic Pierre's terracotta tiled mansard/hipped roof + lower right wing roof!
	for z := 26; z <= 38; z++ {
		step := z - 26
		xL := -rx - 2 + step
		xR := 14 + 2 - step
		if xL > -14 {
			xL = -14
		}
		if xR < 6 {
			xR = 6
		}
		curRY := ry + 2 - step
		if curRY < 1 {
			curRY = 1
		}
		for y := -curRY; y <= curRY; y++ {
			for x := xL; x <= xR; x++ {
				if y != -curRY && y != curRY && x != xL && x != xR && z != 38 {
					continue
				}
				c := roofA
				if x < -14 {
					c = roofDark // left shaded roof facet (just like Pierres_shop.png!)
				} else if x > 6 {
					c = roofB // right angled facet
				}
				// Large rustic terracotta slab seams
				if step%4 == 0 {
					c = roofEdge
				} else if step%4 == 3 && x >= -14 && x <= 6 {
					c = roofHi
				} else if (x+step*2)%9 == 0 {
					c = roofDark
				}
				if z == 38 || y == curRY && step == 0 {
					c = roofEdge
				}
				b.set(x, y, z, c, 1)
			}
		}
	}
	// Lower right wing terracotta roof (x = 13..rx+2, z = 18..28)
	for z := 18; z <= 28; z++ {
		step := z - 18
		curRY := ry + 2 - step
		if curRY < 2 {
			curRY = 2
		}
		for y := -curRY; y <= curRY; y++ {
			for x := 13; x <= rx+2; x++ {
				if y != -curRY && y != curRY && x != rx+2 && z != 28 {
					continue
				}
				c := roofA
				if step%4 == 0 || z == 28 {
					c = roofEdge
				} else if x%8 == 0 {
					c = roofB
				}
				b.set(x, y, z, c, 1)
			}
		}
	}

	// 7. Brick chimney nestled on the roof junction (x = 14, y = 4, z = 24..36)
	b.paintChimney(14, 3, 24, 36, psRGB{132, 126, 114}, psRGB{94, 88, 78})

	return b.build()
}

// ==================== 2. THE STARDROP SALOON (星之果实餐吧) ====================
// Modeled after Saloon.png: steep dark-shingle A-frame front gable, warm golden
// staggered brick walls, dark wood attic window, large warm-amber hanging wooden
// tavern signboard + sub-sign, bright green climbing ivy on left wall, wooden steps!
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

	const rx, ry = 23, 15
	const eaveZ = 19

	// Roof height function for dramatic front-facing A-frame gable (/\)
	roofHeightAt := func(x int) int {
		ax := x
		if ax < 0 {
			ax = -ax
		}
		if ax <= 3 {
			return eaveZ + 22 // flat ridge cap beam
		}
		return eaveZ + 22 - (ax - 3)
	}

	// 1. Staggered warm brick walls extending cleanly up into the front gable triangle!
	b.fillShell(-rx, rx, -ry, ry, 0, eaveZ+20, func(x, y, z int) (psRGB, uint8, bool) {
		rh := roofHeightAt(x)
		if z > rh-2 {
			return psRGB{}, 0, false
		}
		// Corner wooden posts
		if (x == -rx || x == rx) && z <= eaveZ {
			return woodDark, 4, true
		}
		// Horizontal gable tie-beam at z = eaveZ
		if y == ry && z == eaveZ {
			return woodMid, 4, true
		}
		// Staggered Stardew golden-amber brickwork
		if z%2 == 0 {
			return mortar, 0, true
		}
		bx := (x + (z/2%2)*2 + 40) / 4
		if (x+(z/2%2)*2+40)%4 == 0 {
			return mortar, 0, true
		}
		h := psHash2(bx, z)
		c := brickMid
		if h%3 == 0 {
			c = brickHi
		} else if h%5 == 0 {
			c = brickDark
		}
		// Baked diagonal shadow right beneath the overhanging A-frame roof!
		if z >= rh-5 {
			c = psMixRGB(c, mortar, 0.55)
		}
		return c, 0, true
	})

	// 2. Attic cross-window nestled under the steep gable peak (x = 0, z = 25)
	b.paintWindow(0, ry, 25, 3, 3, woodDark, psRGB{}, false, true)
	// Left parlor window (x = -14, z = 10)
	b.paintWindow(-14, ry, 10, 4, 3, woodDark, psRGB{}, false, true)

	// 3. Planked saloon door (x = 9..17, z = 4..15) + 3 wooden porch steps (z = 0..3)
	for z := 4; z <= 15; z++ {
		for x := 9; x <= 17; x++ {
			c := woodDark
			if x > 9 && x < 17 && z < 15 {
				if x%2 == 0 {
					c = psRGB{112, 46, 36}
				} else {
					c = psRGB{76, 30, 26}
				}
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.set(16, ry+1, 9, psRGB{246, 206, 98}, 2) // brass doorknob
	for step := 0; step < 3; step++ {
		for x := 9; x <= 17; x++ {
			c := psRGB{196, 134, 72}
			if step%2 == 1 {
				c = psRGB{156, 98, 50}
			}
			b.set(x, ry+1+step, 3-step, c, 4)
			b.set(x, ry+1+step, 2-step, woodDark, 4)
		}
	}

	// 4. Iconic glowing warm wooden "THE STARDROP SALOON" signboard + "FOOD/SPIRITS" sub-sign!
	signBg := psRGB{246, 186, 98}
	signRim := psRGB{138, 68, 42}
	signTxt := psRGB{122, 42, 34}
	// Main board (x = -7..7, z = 10..19)
	for z := 10; z <= 19; z++ {
		for x := -7; x <= 7; x++ {
			if (x == -7 || x == 7) && (z == 10 || z == 19) {
				continue
			}
			c := signBg
			mat := uint8(2) // warmly lit by overhead sconce!
			if x == -7 || x == 7 || z == 10 || z == 19 {
				c = signRim
				mat = 4
			} else if (z == 16 || z == 14 || z == 12) && x >= -5 && x <= 5 && (x+z)%2 == 0 {
				c = signTxt
				mat = 0
			}
			b.set(x, ry+1, z, c, mat)
		}
	}
	// Bright little overhead lantern above the signboard!
	b.fillBox(-1, 1, ry+2, ry+2, 20, 20, psRGB{255, 244, 174}, 2)
	// Sub-sign (x = -5..5, z = 3..8)
	for z := 3; z <= 8; z++ {
		for x := -5; x <= 5; x++ {
			c := psRGB{238, 174, 88}
			mat := uint8(2)
			if x == -5 || x == 5 || z == 3 || z == 8 {
				c = signRim
				mat = 4
			} else if (z == 6 || z == 4) && x >= -3 && x <= 3 && x%2 == 0 {
				c = psRGB{178, 44, 34}
				mat = 0
			}
			b.set(x, ry+1, z, c, mat)
		}
	}

	// 5. Lush climbing green ivy creeping up the left brick wall & ground base!
	ivyA := psRGB{92, 184, 46}
	ivyB := psRGB{48, 126, 36}
	ivyHi := psRGB{156, 224, 72}
	for _, pt := range [][2]int{
		{-21, 1}, {-20, 2}, {-21, 3}, {-19, 4}, {-20, 5}, {-22, 6}, {-21, 7},
		{-20, 8}, {-19, 9}, {-21, 10}, {-20, 11}, {-21, 12}, {-22, 13}, {-21, 15},
		{-16, 1}, {-12, 1}, {-8, 1}, {-4, 1}, {1, 1}, {5, 1}, {19, 1},
	} {
		c := ivyA
		if (pt[0]+pt[1])%3 == 0 {
			c = ivyHi
		} else if (pt[0]+pt[1])%2 == 0 {
			c = ivyB
		}
		b.set(pt[0], ry+1, pt[1], c, 3)
	}

	// 6. Steep dark-brown shingled A-frame roof overhanging all 4 sides!
	for x := -rx - 3; x <= rx+3; x++ {
		rz := roofHeightAt(x)
		if rz < eaveZ-3 {
			continue
		}
		for y := -ry - 2; y <= ry+3; y++ {
			for dz := 0; dz <= 2; dz++ {
				z := rz + dz
				// Hollow interior except top roof skin and overhanging front/back eaves
				if dz == 0 && y > -ry && y < ry+1 && x > -rx && x < rx {
					continue
				}
				c := roofMid
				if x < -3 {
					// Left slope sits in deep plum-brown shadow (exact Saloon.png contrast!)
					c = roofDark
					if (y+x)%4 == 0 {
						c = roofEdge
					}
				} else if x > 3 {
					// Right slope catches cool grey-brown shingle highlights!
					if (y+x)%3 == 0 {
						c = roofHi
					} else if (y-x)%4 == 0 {
						c = roofDark
					}
				} else {
					// Center flat stone-shingle ridge cap
					if y%3 == 0 {
						c = roofEdge
					} else {
						c = psRGB{108, 86, 86}
					}
				}
				if y == ry+3 || x == -rx-3 || x == rx+3 {
					c = roofEdge // crisp 1px dark roof outline
				}
				b.set(x, y, z, c, 1)
			}
		}
	}

	return b.build()
}

// ==================== 3. STARDEW FARMHOUSE CABIN (农舍与柴房木屋) ====================
// Modeled after House_(tier_1).png: steep red-terracotta shingled A-frame main
// cottage with vertical golden cedar planks, round attic window, green shuttered
// window, warm wooden door & red welcome mat, raised wooden front deck + steps,
// stone chimney, AND attached left firewood shed filled with cut log ends!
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

	const mainX0, mainX1 = -8, 24
	const shedX0 = -28
	const ry = 13
	const deckZ = 6
	const eaveZ = 20

	roofHeightAt := func(x int) int {
		cx := 8 // center of main cabin
		d := x - cx
		if d < 0 {
			d = -d
		}
		return eaveZ + 17 - d
	}

	// 1. Raised wooden porch deck (z = 0..deckZ, extending out to y = ry+6) + front stairs!
	for z := 0; z <= deckZ; z++ {
		for y := -ry; y <= ry+6; y++ {
			for x := shedX0; x <= mainX1; x++ {
				if z < deckZ && y < ry+6 && x > shedX0 && x < mainX1 && y > -ry {
					continue
				}
				c := plankB
				if z == deckZ {
					// Horizontal deck boards
					if y%2 == 0 {
						c = plankA
					}
					if y == ry+6 {
						c = plankDark
					}
				} else {
					// Vertical porch skirting planks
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
	// Front porch stairs (x = 2..15, y = ry+7..ry+9)
	for step := 0; step < 3; step++ {
		for x := 2; x <= 15; x++ {
			b.set(x, ry+7+step, deckZ-1-step*2, plankA, 4)
			b.set(x, ry+7+step, deckZ-2-step*2, plankDark, 4)
		}
	}

	// 2. Main cabin vertical cedar plank walls rising up into the A-frame gable peak!
	b.fillShell(mainX0, mainX1, -ry, ry, deckZ, eaveZ+16, func(x, y, z int) (psRGB, uint8, bool) {
		rh := roofHeightAt(x)
		if z > rh-2 {
			return psRGB{}, 0, false
		}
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
		if z >= rh-4 {
			c = psMixRGB(c, outline, 0.45) // eave shadow
		}
		return c, 4, true
	})

	// 3. Front cabin door (x = 6..12, z = deckZ..deckZ+10) + red welcome mat!
	for z := deckZ; z <= deckZ+10; z++ {
		for x := 6; x <= 12; x++ {
			c := psRGB{168, 102, 46}
			if x == 6 || x == 12 || z == deckZ+10 {
				c = outline
			} else if z >= deckZ+7 && z <= deckZ+8 && x >= 8 && x <= 10 {
				c = psRGB{168, 214, 242} // upper door window pane
			} else if x == 11 && z == deckZ+4 {
				c = psRGB{248, 216, 118} // brass knob
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.fillBox(6, 12, ry+1, ry+3, deckZ, deckZ, psRGB{168, 42, 36}, 0) // crimson doormat!

	// 4. Shuttered green window (x = -1, z = deckZ+6) + round attic window (x = 8, z = eaveZ+6)
	b.paintWindow(-1, ry, deckZ+6, 3, 3, plankDark, psRGB{118, 174, 104}, true, false)
	// Cute circular attic window under the peak
	for dz := -2; dz <= 2; dz++ {
		for dx := -2; dx <= 2; dx++ {
			if dx*dx+dz*dz > 5 {
				continue
			}
			c := psRGB{144, 198, 236}
			if dx == 0 || dz == 0 {
				c = plankDark
			}
			b.set(8+dx, ry, eaveZ+6+dz, c, 1)
		}
	}

	// 5. Attached left firewood shed (x = shedX0..mainX0-1) packed with cut log rounds!
	b.fillShell(shedX0, mainX0-1, -ry, ry, deckZ, eaveZ-1, func(x, y, z int) (psRGB, uint8, bool) {
		if y == ry {
			if x == shedX0 {
				return outline, 4, true
			}
			if z <= deckZ+9 {
				// Stacked firewood log ends!
				if (x+z)%3 == 0 {
					return psRGB{222, 168, 98}, 4, true
				}
				if (x*2+z)%3 == 0 {
					return psRGB{142, 82, 42}, 4, true
				}
				return psRGB{92, 48, 28}, 4, true
			}
			return psRGB{112, 58, 32}, 4, true // shaded inner shed back
		}
		return plankDark, 4, true
	})
	// Flat slanted terracotta shed roof (z = eaveZ..eaveZ+6)
	for z := eaveZ; z <= eaveZ+6; z++ {
		step := z - eaveZ
		yFront := ry + 1 - step*2
		if yFront < -ry {
			break
		}
		for y := yFront - 1; y <= yFront; y++ {
			for x := shedX0 - 1; x <= mainX0-1; x++ {
				c := roofB
				if (x+step)%6 == 0 || step == 0 {
					c = roofDark
				}
				b.set(x, y, z, c, 1)
			}
		}
	}

	// 6. Steep red-shingle main A-frame roof + bright ridge beam!
	for x := mainX0 - 2; x <= mainX1+2; x++ {
		rz := roofHeightAt(x)
		if rz < eaveZ-2 {
			continue
		}
		for y := -ry - 2; y <= ry+3; y++ {
			for dz := 0; dz <= 2; dz++ {
				z := rz + dz
				if dz == 0 && y > -ry && y < ry+1 && x > mainX0 && x < mainX1 {
					continue
				}
				c := roofA
				if x >= 7 && x <= 9 {
					c = roofHi // crisp bright red-orange ridge cap!
					if y%3 == 0 {
						c = roofA
					}
				} else if (x+y)%3 == 0 {
					c = roofB
				}
				if x == mainX0-2 || x == mainX1+2 || y == ry+3 {
					c = roofDark
				}
				b.set(x, y, z, c, 1)
			}
		}
	}

	// 7. Grey stone chimney on right roof slope (x = 17, y = 2, z = 28..40)
	b.paintChimney(17, 2, 28, 40, psRGB{158, 166, 174}, psRGB{106, 114, 122})

	return b.build()
}

// ==================== 4. 1 RIVER ROAD (河滨路1号 · 蓝灰尖顶木屋) ====================
// Modeled after 1_River_Road.png: dramatic asymmetric charcoal-slate A-frame
// roof sweeping lower on the right wing, powder-blue vertical plank siding,
// slate-navy vertical/diagonal timber cross-braces, green door, hanging flower pot!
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

	const rx, ry = 25, 13
	const eaveZ = 16

	// Asymmetric Stardew roof profile (peak shifted slightly left at x = -5, sweeping gently over right wing!)
	roofHeightAt := func(x int) int {
		peakX := -5
		if x <= peakX {
			return eaveZ + 24 - (peakX - x)
		}
		dx := x - peakX
		if dx <= 18 {
			return eaveZ + 24 - dx
		}
		// Right wing eave flare!
		return eaveZ + 6 - (dx-18)/2
	}

	// 1. Powder-blue vertical plank walls + slate timber framing
	b.fillShell(-rx, rx, -ry, ry, 0, eaveZ+22, func(x, y, z int) (psRGB, uint8, bool) {
		rh := roofHeightAt(x)
		if z > rh-2 {
			return psRGB{}, 0, false
		}
		// Vertical framing columns & horizontal floor beam
		if x == -rx || x == rx || x == -12 || x == 2 || z == 13 || z == 0 {
			return trim, 4, true
		}
		// Diagonal timber braces under eaves (signature detail from 1_River_Road.png!)
		if y == ry && z > 13 && z < 21 {
			if (x < -12 && z-13 == x+22) || (x > 2 && z-13 == 14-x) {
				return trim, 4, true
			}
		}
		c := wallA
		if x%2 == 0 {
			c = wallB
		}
		if z >= rh-5 {
			c = psMixRGB(c, trimDark, 0.42)
		}
		return c, 4, true
	})

	// 2. Forest green front door (x = -8..-2, z = 1..11) + windows
	for z := 1; z <= 11; z++ {
		for x := -8; x <= -2; x++ {
			c := psRGB{52, 114, 60}
			if x == -8 || x == -2 || z == 11 {
				c = trimDark
			} else if x == -3 && z == 5 {
				c = psRGB{246, 206, 94}
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.paintWindow(-18, ry, 7, 3, 3, trim, psRGB{}, false, false) // left window
	b.paintWindow(14, ry, 7, 4, 3, trim, psRGB{}, false, true)   // cozy lit right window
	b.paintWindow(-5, ry, 19, 3, 3, trim, psRGB{}, false, false) // upper gable window

	// 3. Hanging terracotta basket right of door (x = 6, z = 7..10)
	b.set(6, ry+1, 12, trimDark, 4)
	b.fillBox(5, 7, ry+1, ry+2, 7, 9, psRGB{148, 66, 62}, 0)

	// 4. Steep charcoal-slate shingled roof
	for x := -rx - 2; x <= rx+2; x++ {
		rz := roofHeightAt(x)
		if rz < eaveZ-4 {
			continue
		}
		for y := -ry - 2; y <= ry+3; y++ {
			for dz := 0; dz <= 2; dz++ {
				z := rz + dz
				if dz == 0 && y > -ry && y < ry+1 && x > -rx && x < rx {
					continue
				}
				c := roofA
				if x >= -6 && x <= -4 {
					c = roofHi // pale slate ridge beam
				} else if x < -6 {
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
				b.set(x, y, z, c, 1)
			}
		}
	}

	// 5. Slate stone chimney on left roof
	b.paintChimney(-21, 0, 22, 34, psRGB{118, 124, 130}, psRGB{74, 80, 88})

	return b.build()
}

// ==================== 5. CLINT'S BLACKSMITH (克林特铁匠铺) ====================
// Modeled after Blacksmith.png: rugged grey-brown stone masonry cottage, rich
// chestnut scalloped shingle gable roof, barred forge window, furnace alcove
// with wooden barrels, side metal exhaust duct & outdoor furnace boiler!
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

	const x0, x1 = -24, 6
	const ry = 13
	const eaveZ = 18

	roofHeightAt := func(x int) int {
		cx := -9
		d := x - cx
		if d < 0 {
			d = -d
		}
		return eaveZ + 17 - d
	}

	// 1. Rugged stone masonry walls
	b.fillShell(x0, x1, -ry, ry, 0, eaveZ+16, func(x, y, z int) (psRGB, uint8, bool) {
		rh := roofHeightAt(x)
		if z > rh-2 {
			return psRGB{}, 0, false
		}
		if z%2 == 0 || (x+(z/2%2)*2+40)%4 == 0 {
			return stoneDark, 0, true
		}
		h := psHash2(x/3, z)
		c := stoneA
		if h%2 == 0 {
			c = stoneB
		}
		if z >= rh-4 {
			c = psMixRGB(c, stoneDark, 0.5)
		}
		return c, 0, true
	})

	// 2. Barred forge window (x = -9, z = 15) + forge alcove (x = -21..-11, z = 1..9) + oak door (x = -5..2)
	for z := 12; z <= 18; z++ {
		for x := -13; x <= -5; x++ {
			c := psRGB{36, 36, 42}
			if x == -13 || x == -5 || z == 12 || z == 18 {
				c = ironDark
			} else if (x+13)%2 == 0 {
				c = psRGB{178, 184, 192} // iron window bars
			}
			b.set(x, ry, z, c, 1)
		}
	}
	// Recessed warm forge alcove with glowing embers
	for z := 1; z <= 9; z++ {
		for x := -21; x <= -11; x++ {
			if x == -21 || x == -11 || z == 9 {
				b.set(x, ry, z, ironDark, 1)
			} else if z <= 4 && x >= -18 && x <= -14 {
				b.set(x, ry, z, psRGB{246, 124, 46}, 2) // glowing forge coals!
			} else {
				b.set(x, ry, z, psRGB{44, 34, 32}, 0)
			}
		}
	}
	// Heavy oak blacksmith door (x = -4..3, z = 1..10)
	for z := 1; z <= 10; z++ {
		for x := -4; x <= 3; x++ {
			c := psRGB{122, 66, 36}
			if x == -4 || x == 3 || z == 10 {
				c = stoneDark
			} else if x%2 == 0 {
				c = psRGB{94, 48, 28}
			}
			b.set(x, ry, z, c, 4)
		}
	}
	b.set(2, ry+1, 5, psRGB{246, 206, 98}, 2)

	// 3. Rich chestnut scalloped shingle gable roof
	for x := x0 - 2; x <= x1+2; x++ {
		rz := roofHeightAt(x)
		if rz < eaveZ-2 {
			continue
		}
		for y := -ry - 2; y <= ry+3; y++ {
			for dz := 0; dz <= 2; dz++ {
				z := rz + dz
				if dz == 0 && y > -ry && y < ry+1 && x > x0 && x < x1 {
					continue
				}
				c := roofA
				if x >= -10 && x <= -8 {
					c = roofHi
				} else if (x+y)%3 == 0 {
					c = roofB
				}
				if y == ry+3 || x == x0-2 || x == x1+2 {
					c = roofEdge
				}
				b.set(x, y, z, c, 1)
			}
		}
	}
	b.paintChimney(0, 1, 24, 36, psRGB{148, 154, 162}, psRGB{94, 100, 108})

	// 4. Outdoor corrugated exhaust pipe + stone boiler & wooden barrel (signature Blacksmith.png detail!)
	for x := x1 + 1; x <= 22; x++ {
		for dz := -2; dz <= 2; dz++ {
			c := iron
			if x%2 == 0 || dz == -2 || dz == 2 {
				c = ironDark
			}
			b.set(x, 2, 14+dz, c, 1)
			b.set(x, 3, 14+dz, c, 1)
		}
	}
	// Outdoor furnace boiler tank (x = 22..32, y = -2..8, z = 0..16)
	b.fillShell(22, 32, -2, 8, 0, 16, func(x, y, z int) (psRGB, uint8, bool) {
		c := psRGB{142, 126, 98}
		if z == 0 || z == 16 || x == 22 || x == 32 {
			c = ironDark
		} else if y == 8 && x >= 25 && x <= 29 && z >= 6 && z <= 10 {
			if z%2 == 0 {
				return psRGB{248, 134, 48}, 2, true // furnace grate glow!
			}
			return ironDark, 1, true
		}
		return c, 0, true
	})
	// Wooden water barrel beside the door (x = 10..14, y = 6..10, z = 0..8)
	b.fillBox(10, 14, 6, 10, 0, 8, psRGB{164, 94, 44}, 4)
	for x := 10; x <= 14; x++ {
		b.set(x, 10, 2, ironDark, 1)
		b.set(x, 10, 6, ironDark, 1)
	}

	return b.build()
}

// ==================== 6. COZY GABLE COTTAGE (诊所 / 柳树巷木屋 / 镇长庄园) ====================
// Customizable Stardew gable cottage with crisp A-frame shingled roof, vertical/
// horizontal siding, timber beams, recessed windows, wooden steps & chimney!
func buildStardewCottageModel(roofA, roofB, wallA, wallB, trimCol, doorCol psRGB, halfW, halfD, wallH int, withClinicCross, withChimney bool) *psVoxelModel {
	b := newPSModelBuilder()
	trimDark := psMixRGB(trimCol, psRGB{24, 20, 26}, 0.45)
	roofHi := psMixRGB(roofA, psRGB{255, 246, 224}, 0.25)
	roofEdge := psMixRGB(roofB, psRGB{22, 16, 24}, 0.55)

	roofHeightAt := func(x int) int {
		d := x
		if d < 0 {
			d = -d
		}
		return wallH + halfW*4/5 - d*4/5
	}

	b.fillShell(-halfW, halfW, -halfD, halfD, 0, wallH+halfW, func(x, y, z int) (psRGB, uint8, bool) {
		rh := roofHeightAt(x)
		if z > rh-2 {
			return psRGB{}, 0, false
		}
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
		if z >= rh-4 {
			c = psMixRGB(c, trimDark, 0.42) // crisp diagonal eave shadow
		}
		return c, 0, true
	})

	// Door + stone threshold + windows
	for z := 1; z <= 10; z++ {
		for x := -3; x <= 3; x++ {
			c := doorCol
			if x == -3 || x == 3 || z == 10 {
				c = trimDark
			} else if z >= 7 && z <= 8 && x >= -1 && x <= 1 {
				c = psRGB{164, 214, 238}
			}
			b.set(x, halfD, z, c, 4)
		}
	}
	b.fillBox(-4, 4, halfD+1, halfD+2, 0, 1, psRGB{168, 164, 152}, 0)

	// Side windows with flowerboxes
	wxOff := halfW/2 + 1
	if wxOff < 8 {
		wxOff = 8
	}
	b.paintWindow(-wxOff, halfD, 7, 3, 3, trimCol, psRGB{}, false, true)
	b.paintWindow(wxOff, halfD, 7, 3, 3, trimCol, psRGB{}, false, false)

	if withClinicCross {
		// Red cross emblem on Harvey's Clinic gable!
		cross := psRGB{218, 56, 56}
		b.fillBox(-1, 1, halfD+1, halfD+1, wallH+2, wallH+8, cross, 0)
		b.fillBox(-3, 3, halfD+1, halfD+1, wallH+4, wallH+6, cross, 0)
	} else {
		// Upper attic window
		b.paintWindow(0, halfD, wallH+5, 2, 2, trimCol, psRGB{}, false, true)
	}

	// Steep shingled A-frame roof
	for x := -halfW - 2; x <= halfW+2; x++ {
		rz := roofHeightAt(x)
		if rz < wallH-2 {
			continue
		}
		for y := -halfD - 2; y <= halfD+3; y++ {
			for dz := 0; dz <= 2; dz++ {
				z := rz + dz
				if dz == 0 && y > -halfD && y < halfD+1 && x > -halfW && x < halfW {
					continue
				}
				c := roofA
				if x >= -1 && x <= 1 {
					c = roofHi
				} else if (x+y)%3 == 0 {
					c = roofB
				}
				if y == halfD+3 || x == -halfW-2 || x == halfW+2 {
					c = roofEdge
				}
				b.set(x, y, z, c, 1)
			}
		}
	}

	if withChimney {
		b.paintChimney(halfW-5, 0, wallH+4, wallH+halfW*4/5+4, psRGB{152, 146, 138}, psRGB{104, 98, 92})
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

	// Circular stone basin (r = 14, z = 0..6)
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
	// Center tiered water pedestal (z = 4..16)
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
			} else {
				b.set(0, i, z, c, 4)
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

// Keep reference to math so imports stay clean if needed later.
var _ = math.Pi
