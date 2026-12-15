package shell

import "math"

// ==================== Q-VERSION CHIBI FARM ANIMALS & NEW STARDEW BUILDINGS ====================
//
// 10 adorable Q-version (chibi) pixel-voxel animals with plump rounded silhouettes,
// expressive eyes, rosy cheeks, and crisp silhouettes when outlined by
// renderOutlinedVoxelModel():
//   - Cats:   cat_orange (橘猫), cat_calico (三花猫), cat_black (黑猫)
//   - Dogs:   dog_shiba (柴犬), dog_corgi (柯基), dog_samoyed (萨摩耶)
//   - Farm:   pig (小猪), sheep (小羊), chick (小鸡)
//   - Pond:   duck (小鸭子 — swims strictly inside the Farm Duck Pond!)
//
// Plus authentic Pelican Town & Farm buildings modeled after the user's Stardew
// reference screenshots:
//   - Glass Greenhouse, Red Barn, Wooden Coop (Far-Left Sunshine Farm)
//   - Pam & Penny's Silver Trailer, Museum & Library, Blue Market (Joja),
//     Mayor Lewis's Pickup Truck, and Sewer Grate.

type psAnimalDef struct {
	Kind     string
	Name     string
	Icon     string
	InPond   bool
	PetLines []string
}

var psAnimalCatalog = []psAnimalDef{
	{Kind: "dog_shiba", Name: "柴犬", Icon: "🐕", PetLines: []string{"汪汪！开心得把卷尾巴摇成小风扇～", "蹭蹭你的裤脚，眯起豆豆眼笑了！"}},
	{Kind: "dog_corgi", Name: "柯基", Icon: "🐶", PetLines: []string{"短腿哒哒哒原地转了两圈！", "大耳朵一抖一抖，歪头看着你～"}},
	{Kind: "dog_samoyed", Name: "萨摩耶", Icon: "🐩", PetLines: []string{"微笑天使扑过来蹭了一身软毛～", "像一团会跑的白云，吐着小舌头！"}},
	{Kind: "cat_orange", Name: "橘猫", Icon: "🐱", PetLines: []string{"喵呜～翻出白肚皮求摸摸！", "呼噜呼噜，圆滚滚地靠在你脚边～"}},
	{Kind: "cat_calico", Name: "三花猫", Icon: "🐱", PetLines: []string{"咪～优雅地舔了舔小爪子！", "尾巴尖轻轻勾了勾你的鞋带～"}},
	{Kind: "cat_black", Name: "黑猫", Icon: "🐈‍⬛", PetLines: []string{"金色大眼睛一眨一眨，发出了软软的喵！", "贴着你转了一圈，像小煤球一样可爱～"}},
	{Kind: "pig", Name: "小猪", Icon: "🐷", PetLines: []string{"哼哼～拱了拱草地，开心得直扭圆屁股！", "粉嫩嫩的小鼻子蹭了蹭你的手心～"}},
	{Kind: "sheep", Name: "小羊", Icon: "🐑", PetLines: []string{"咩咩～摸上去像刚晒过太阳的棉花糖！", "软绵绵地甩了甩毛茸茸的小耳朵～"}},
	{Kind: "chick", Name: "小鸡", Icon: "🐥", PetLines: []string{"叽叽喳喳！扑棱着圆圆的小黄翅膀～", "哒哒哒啄了一粒草籽，抬头冲你叫！"}},
	{Kind: "duck", Name: "小鸭子", Icon: "🦆", InPond: true, PetLines: []string{"嘎嘎～在水里扑腾出一圈清凉水花！", "小黄扁嘴点点水面，悠哉游哉滑过去～"}},
}

func psAnimalDefByKind(kind string) psAnimalDef {
	for _, d := range psAnimalCatalog {
		if d.Kind == kind {
			return d
		}
	}
	return psAnimalCatalog[0]
}

// buildQAnimalModel creates a plump, super-cute Q-version (chibi) voxel animal
// (~8-11px wide x 9-12px tall, big round head, tiny stubby paws, bright eyes).
func buildQAnimalModel(kind string) *psVoxelModel {
	b := newPSModelBuilder()
	eye := psRGB{28, 22, 24}
	glint := psRGB{255, 255, 255}
	blush := psRGB{248, 152, 166}

	switch kind {
	case "cat_orange", "cat_calico", "cat_black":
		var bodyCol, bellyCol, patchA, patchB, earIn, eyeCol psRGB
		switch kind {
		case "cat_orange":
			bodyCol = psRGB{246, 162, 74}
			bellyCol = psRGB{255, 236, 206}
			patchA = psRGB{212, 114, 42}
			patchB = bodyCol
			earIn = psRGB{248, 174, 178}
			eyeCol = eye
		case "cat_calico":
			bodyCol = psRGB{252, 248, 242}
			bellyCol = psRGB{255, 252, 248}
			patchA = psRGB{238, 134, 58}
			patchB = psRGB{62, 50, 48}
			earIn = psRGB{248, 174, 178}
			eyeCol = eye
		default: // cat_black
			bodyCol = psRGB{48, 46, 56}
			bellyCol = psRGB{64, 62, 76}
			patchA = psRGB{36, 34, 42}
			patchB = psRGB{56, 54, 66}
			earIn = psRGB{118, 86, 102}
			eyeCol = psRGB{252, 214, 72} // bright golden cat eyes!
		}
		// Stubby little paws (z=0..1)
		for _, p := range [][2]int{{-2, 2}, {2, 2}, {-2, -2}, {2, -2}} {
			b.set(p[0], p[1], 0, bellyCol, 0)
			b.set(p[0], p[1], 1, bodyCol, 0)
		}
		// Plump round Q-body (z=1..5)
		for z := 1; z <= 5; z++ {
			for y := -3; y <= 2; y++ {
				for x := -3; x <= 3; x++ {
					if x*x+y*y > 10 {
						continue
					}
					c := bodyCol
					if y >= 1 && x >= -1 && x <= 1 && z <= 4 {
						c = bellyCol
					} else if x <= -1 && z >= 3 {
						c = patchA
					} else if x >= 2 && y <= 0 && z >= 3 {
						c = patchB
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		// Oversized cute chibi round cat head (z=4..9, forward y=0..4)
		for z := 4; z <= 9; z++ {
			for y := 0; y <= 4; y++ {
				for x := -3; x <= 3; x++ {
					if (x == -3 || x == 3) && (z == 4 || z == 9 || y == 4) {
						continue
					}
					c := bodyCol
					if x <= -2 && z >= 7 {
						c = patchA
					} else if x >= 2 && z >= 7 {
						c = patchB
					} else if y == 4 && z <= 5 && x >= -1 && x <= 1 {
						c = bellyCol
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		// Expressive face (y=4)
		b.set(-2, 4, 7, eyeCol, 0)
		b.set(2, 4, 7, eyeCol, 0)
		if kind != "cat_black" {
			b.set(-2, 4, 8, glint, 0)
			b.set(2, 4, 8, glint, 0)
		}
		b.set(0, 4, 6, psRGB{244, 134, 146}, 0) // pink nose
		b.set(-3, 3, 6, blush, 0)
		b.set(3, 3, 6, blush, 0)
		// Pointy cat ears (z=9..11)
		for _, sx := range []int{-2, 2} {
			b.set(sx, 2, 10, bodyCol, 0)
			b.set(sx, 3, 10, earIn, 0)
			b.set(sx, 2, 11, patchA, 0)
		}
		// Happy upright curved tail (y=-4)
		b.set(0, -4, 3, bodyCol, 0)
		b.set(0, -4, 4, bodyCol, 0)
		b.set(0, -4, 5, patchA, 0)
		b.set(0, -3, 6, bellyCol, 0)

	case "dog_shiba", "dog_corgi", "dog_samoyed":
		var fur, cream, accent, nose psRGB
		nose = psRGB{40, 32, 32}
		switch kind {
		case "dog_shiba":
			fur = psRGB{226, 152, 74}
			cream = psRGB{255, 244, 224}
			accent = psRGB{188, 114, 48}
		case "dog_corgi":
			fur = psRGB{218, 134, 56}
			cream = psRGB{254, 250, 242}
			accent = psRGB{92, 62, 48}
		default: // dog_samoyed
			fur = psRGB{252, 252, 255}
			cream = psRGB{240, 244, 252}
			accent = psRGB{226, 232, 244}
		}
		// Cute stubby paws (corgi even shorter & chunkier!)
		for _, p := range [][2]int{{-2, 2}, {2, 2}, {-2, -2}, {2, -2}} {
			b.set(p[0], p[1], 0, cream, 0)
			b.set(p[0], p[1], 1, cream, 0)
		}
		// Plump fluffy body (z=1..6)
		bodyLen := 3
		if kind == "dog_corgi" {
			bodyLen = 4 // iconic long loaf corgi body!
		}
		for z := 1; z <= 6; z++ {
			for y := -bodyLen; y <= 2; y++ {
				for x := -3; x <= 3; x++ {
					if (x == -3 || x == 3) && (y == -bodyLen || y == 2 || z == 1 || z == 6) {
						continue
					}
					c := fur
					if y >= 1 && x >= -2 && x <= 2 && z <= 4 {
						c = cream // fluffy white chest bib!
					} else if z == 6 && y <= -1 && kind == "dog_corgi" {
						c = accent // saddle patch
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		// Big adorable round puppy head (z=5..10, y=0..4)
		for z := 5; z <= 10; z++ {
			for y := 0; y <= 4; y++ {
				for x := -3; x <= 3; x++ {
					if (x == -3 || x == 3) && (z == 5 || z == 10 || y == 4) {
						continue
					}
					c := fur
					if y >= 3 && z <= 7 {
						c = cream // adorable shiba/corgi cream cheeks & muzzle!
					} else if kind == "dog_corgi" && x == 0 && y == 4 && z <= 9 {
						c = cream // corgi forehead blaze
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		// Snout + shiny black button nose + pink smile tongue
		b.fillBox(-1, 1, 5, 5, 6, 7, cream, 0)
		b.set(0, 5, 7, nose, 0)
		b.set(0, 5, 6, psRGB{246, 134, 148}, 0) // happy tiny pink tongue!
		// Sparkling puppy eyes + rosy cheeks
		b.set(-2, 4, 8, eye, 0)
		b.set(2, 4, 8, eye, 0)
		b.set(-2, 4, 9, glint, 0)
		b.set(2, 4, 9, glint, 0)
		b.set(-3, 3, 7, blush, 0)
		b.set(3, 3, 7, blush, 0)
		// Big expressive ears (corgi has extra-big cute ears!)
		earTop := 11
		if kind == "dog_corgi" {
			earTop = 12
		}
		for z := 10; z <= earTop; z++ {
			b.set(-3, 2, z, fur, 0)
			b.set(-2, 2, z, cream, 0)
			b.set(3, 2, z, fur, 0)
			b.set(2, 2, z, cream, 0)
		}
		// Curled fluffy tail (shiba/samoyed) or cute puff bun (corgi!)
		if kind == "dog_corgi" {
			b.fillBox(-1, 1, -bodyLen-1, -bodyLen-1, 3, 4, cream, 0)
		} else {
			b.set(0, -bodyLen-1, 4, fur, 0)
			b.set(0, -bodyLen-1, 5, fur, 0)
			b.set(0, -bodyLen, 6, cream, 0)
			b.set(0, -bodyLen+1, 7, cream, 0)
		}

	case "pig":
		// Super-round rosy pink Q-version piggy!
		pinkHi := psRGB{255, 198, 210}
		pinkMid := psRGB{248, 162, 182}
		pinkDark := psRGB{214, 122, 144}
		hoof := psRGB{122, 74, 86}
		for _, p := range [][2]int{{-2, 2}, {2, 2}, {-2, -2}, {2, -2}} {
			b.set(p[0], p[1], 0, hoof, 0)
			b.set(p[0], p[1], 1, pinkMid, 0)
		}
		// Chubby round barrel body + head fused seamlessly (z=1..8)
		for z := 1; z <= 8; z++ {
			for y := -3; y <= 3; y++ {
				for x := -4; x <= 4; x++ {
					d := float32(x*x)/16.0 + float32(y*y)/12.0 + float32((z-4)*(z-4))/16.0
					if d > 1.05 {
						continue
					}
					c := pinkMid
					if z >= 6 {
						c = pinkHi
					} else if z <= 2 || y <= -2 {
						c = pinkDark
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		// Flat cute oval piggy snout protruding at y=4
		for z := 4; z <= 5; z++ {
			for x := -1; x <= 1; x++ {
				b.set(x, 4, z, pinkHi, 0)
			}
		}
		b.set(-1, 4, 5, pinkDark, 0)
		b.set(1, 4, 5, pinkDark, 0)
		// Sparkling eyes & floppy pink ears
		b.set(-2, 3, 6, eye, 0)
		b.set(2, 3, 6, eye, 0)
		b.set(-3, 2, 8, pinkDark, 0)
		b.set(-3, 3, 8, pinkHi, 0)
		b.set(3, 2, 8, pinkDark, 0)
		b.set(3, 3, 8, pinkHi, 0)
		// Tiny curly spring tail!
		b.set(0, -4, 4, pinkDark, 0)
		b.set(1, -4, 5, pinkMid, 0)

	case "sheep":
		// Ultra-fluffy cream cloud Q-sheep with adorable dark face & tiny legs!
		woolHi := psRGB{255, 252, 244}
		woolMid := psRGB{238, 232, 218}
		woolSh := psRGB{208, 200, 186}
		face := psRGB{74, 64, 62}
		for _, p := range [][2]int{{-2, 2}, {2, 2}, {-2, -2}, {2, -2}} {
			b.set(p[0], p[1], 0, face, 0)
			b.set(p[0], p[1], 1, face, 0)
		}
		// Puffy scalloped cloud wool body (z=2..9)
		for z := 2; z <= 9; z++ {
			for y := -3; y <= 3; y++ {
				for x := -4; x <= 4; x++ {
					d := float32(x*x)/17.0 + float32(y*y)/13.0 + float32((z-5)*(z-5))/16.0
					if d > 1.08 {
						continue
					}
					c := woolMid
					if z >= 7 || (x+y+z)%3 == 0 {
						c = woolHi
					} else if z <= 3 {
						c = woolSh
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		// Cute dark face peeking out of the wool puff (y=3..4, z=4..7)
		b.fillBox(-2, 2, 3, 4, 4, 7, face, 0)
		b.set(-1, 4, 6, glint, 0)
		b.set(1, 4, 6, glint, 0)
		b.set(-1, 4, 5, eye, 0)
		b.set(1, 4, 5, eye, 0)
		b.set(-2, 4, 5, blush, 0)
		b.set(2, 4, 5, blush, 0)
		// Fluffy wool topknot bangs + droopy ears
		b.fillBox(-2, 2, 3, 4, 8, 9, woolHi, 0)
		b.set(-3, 3, 6, face, 0)
		b.set(3, 3, 6, face, 0)

	case "chick":
		// Tiny round sunny-yellow Q-chick!
		yelHi := psRGB{255, 236, 108}
		yelMid := psRGB{252, 208, 62}
		yelSh := psRGB{226, 168, 38}
		beak := psRGB{242, 126, 42}
		comb := psRGB{234, 74, 72}
		b.set(-1, 0, 0, beak, 0)
		b.set(1, 0, 0, beak, 0)
		for z := 1; z <= 7; z++ {
			for y := -2; y <= 2; y++ {
				for x := -3; x <= 3; x++ {
					if x*x+y*y+(z-4)*(z-4) > 10 {
						continue
					}
					c := yelMid
					if z >= 5 {
						c = yelHi
					} else if z <= 2 {
						c = yelSh
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		b.set(-1, 3, 5, eye, 0)
		b.set(1, 3, 5, eye, 0)
		b.set(0, 3, 4, beak, 0)
		b.set(-2, 2, 4, blush, 0)
		b.set(2, 2, 4, blush, 0)
		// Tiny red tuft + flapping side wings
		b.set(0, 0, 8, comb, 0)
		b.set(-3, 0, 3, yelHi, 0)
		b.set(3, 0, 3, yelHi, 0)

	default: // "duck" — plump swimming white Q-duck with sunny orange bill!
		wHi := psRGB{255, 255, 252}
		wMid := psRGB{240, 242, 246}
		wSh := psRGB{198, 212, 224}
		bill := psRGB{248, 152, 42}
		billHi := psRGB{255, 188, 68}
		// Floating boat-shaped plump duck body (z=1..4)
		for z := 1; z <= 4; z++ {
			for y := -3; y <= 2; y++ {
				for x := -3; x <= 3; x++ {
					if x*x+y*y > 10 {
						continue
					}
					c := wHi
					if z == 1 {
						c = wSh // water-line shadow
					} else if x == -3 || x == 3 {
						c = wMid // folded wings
					}
					b.set(x, y, z, c, 0)
				}
			}
		}
		// Upturned duck tail (y=-4)
		b.set(0, -4, 3, wHi, 0)
		b.set(0, -4, 4, wHi, 0)
		// Round cute duck head (z=4..8, y=1..3)
		for z := 4; z <= 8; z++ {
			for y := 0; y <= 3; y++ {
				for x := -2; x <= 2; x++ {
					if (x == -2 || x == 2) && (z == 8 || y == 3) {
						continue
					}
					b.set(x, y, z, wHi, 0)
				}
			}
		}
		// Cute broad flat orange duck bill + sparkling eyes + rosy cheeks!
		b.set(-1, 4, 5, bill, 0)
		b.set(0, 4, 5, billHi, 0)
		b.set(1, 4, 5, bill, 0)
		b.set(0, 5, 5, bill, 0)
		b.set(-2, 2, 6, eye, 0)
		b.set(2, 2, 6, eye, 0)
		b.set(-2, 2, 5, blush, 0)
		b.set(2, 2, 5, blush, 0)
	}

	return b.build()
}

// ==================== NEW STARDEW FARM & PELICAN TOWN BUILDINGS ====================

// buildGreenhouseModel builds the iconic Stardew glass Greenhouse (Image 2 top-left!).
func buildGreenhouseModel() *psVoxelModel {
	b := newPSModelBuilder()
	wood := psRGB{156, 102, 58}
	woodDark := psRGB{94, 58, 36}
	stone := psRGB{148, 146, 142}
	glassA := psRGB{164, 222, 240}
	glassHi := psRGB{218, 248, 255}
	glassGlow := psRGB{222, 244, 210}
	plant := psRGB{74, 168, 86}

	hw, hd, wallH := 20, 12, 13
	roofH := func(x int) int {
		d := x
		if d < 0 {
			d = -d
		}
		return wallH + 10 - (d*10)/21
	}
	b.fillSolidGableBody(-hw, hw, -hd, hd, 0, wallH+10, roofH, func(x, y, z, rh int) (psRGB, uint8, bool) {
		if z <= 2 {
			c := stone
			if (x+z)%2 == 0 {
				c = psRGB{118, 118, 114}
			}
			return c, 0, true
		}
		if x == -hw || x == hw || z == wallH || x%6 == 0 {
			return wood, 4, true
		}
		if z <= 6 && (x+y)%3 == 0 {
			return plant, 3, true // lush greenery visible through glass!
		}
		if (x+z)%4 == 0 {
			return glassHi, 2, true
		}
		if z == 7 {
			return glassGlow, 2, true
		}
		return glassA, 1, true
	}, woodDark)

	// Arched glass greenhouse double doors
	for z := 1; z <= 10; z++ {
		for x := -4; x <= 4; x++ {
			if x == -4 || x == 4 || x == 0 || z == 10 {
				b.set(x, hd, z, woodDark, 4)
			} else {
				b.set(x, hd, z, glassHi, 2)
			}
		}
	}
	b.paintSolidGableRoof(-hw-1, hw+1, -hd-1, hd+1, roofH, func(x, y, rz int) psRGB {
		if x == -hw-1 || x == hw+1 || x%6 == 0 || y == -hd-1 || y == hd+1 {
			return wood
		}
		if (x+y)%4 == 0 {
			return glassHi
		}
		return glassA
	}, woodDark)
	return b.build()
}

// buildBarnModel builds a classic red Stardew Livestock Barn with gambrel roof & white X-door (Image 2!).
func buildBarnModel() *psVoxelModel {
	b := newPSModelBuilder()
	redA := psRGB{188, 56, 44}
	redB := psRGB{154, 42, 34}
	trim := psRGB{246, 238, 224}
	roofA := psRGB{108, 92, 82}
	roofB := psRGB{82, 68, 62}
	roofEdge := psRGB{52, 42, 38}
	dark := psRGB{58, 38, 32}

	hw, hd, wallH := 24, 12, 14
	roofH := func(x int) int {
		d := x
		if d < 0 {
			d = -d
		}
		// Classic barn gambrel silhouette (steep sides, flatter crest)
		if d > 14 {
			return wallH + (hw-d)*8/10
		}
		return wallH + 8 + (14-d)*4/14
	}
	b.fillSolidGableBody(-hw, hw, -hd, hd, 0, wallH+13, roofH, func(x, y, z, _ int) (psRGB, uint8, bool) {
		if z <= 1 {
			return psRGB{118, 114, 108}, 0, true
		}
		if x == -hw || x == hw || z == wallH {
			return trim, 4, true
		}
		c := redA
		if x%3 == 0 {
			c = redB
		}
		return c, 4, true
	}, dark)

	// Wide sliding barn door with white trim & warm glowing hayloft window!
	for z := 1; z <= 10; z++ {
		for x := -8; x <= 6; x++ {
			if x == -8 || x == 6 || z == 10 || x == -1 {
				b.set(x, hd, z, trim, 4)
			} else if z <= 8 && x >= -6 && x <= 4 && (x+z == 2 || x-z == -6) {
				b.set(x, hd, z, trim, 4) // iconic white X cross-brace!
			} else {
				b.set(x, hd, z, dark, 0)
			}
		}
	}
	// Warm lantern beside barn door
	b.set(12, hd+1, 8, psRGB{255, 228, 132}, 2)
	b.set(12, hd+1, 9, psRGB{255, 240, 174}, 2)
	// Hayloft window
	b.paintWindow(0, hd, wallH+3, 3, 2, trim, psRGB{}, false, true)

	b.paintSolidGableRoof(-hw-2, hw+2, -hd-2, hd+2, roofH, func(x, y, _ int) psRGB {
		if y == hd+2 || x == -hw-2 || x == hw+2 {
			return roofEdge
		}
		if (x+y)%3 == 0 {
			return roofB
		}
		return roofA
	}, roofEdge)
	return b.build()
}

// buildCoopModel builds a cozy wooden Stardew Chicken Coop with red shingle roof (Image 2!).
func buildCoopModel() *psVoxelModel {
	b := newPSModelBuilder()
	woodA := psRGB{194, 126, 68}
	woodB := psRGB{158, 96, 48}
	trim := psRGB{108, 64, 38}
	roofA := psRGB{208, 76, 52}
	roofB := psRGB{168, 54, 38}
	roofEdge := psRGB{94, 34, 28}

	hw, hd, wallH := 16, 10, 12
	roofH := func(x int) int {
		d := x
		if d < 0 {
			d = -d
		}
		return wallH + 9 - (d*9)/17
	}
	b.fillSolidGableBody(-hw, hw, -hd, hd, 0, wallH+9, roofH, func(x, y, z, _ int) (psRGB, uint8, bool) {
		if z <= 1 {
			return psRGB{122, 116, 106}, 0, true
		}
		if x == -hw || x == hw {
			return trim, 4, true
		}
		c := woodA
		if z%2 == 0 {
			c = woodB
		}
		return c, 4, true
	}, trim)
	// Little chicken hatch + warm door
	b.fillBox(-11, -5, hd, hd, 1, 6, psRGB{56, 38, 30}, 0)
	b.fillBox(-12, -4, hd+1, hd+2, 0, 1, psRGB{232, 198, 104}, 4) // little straw ramp!
	b.fillBox(2, 8, hd, hd, 1, 9, psRGB{126, 68, 40}, 4)
	b.paintWindow(0, hd, wallH+2, 2, 2, trim, psRGB{}, false, true)
	b.paintSolidGableRoof(-hw-2, hw+2, -hd-2, hd+2, roofH, func(x, y, _ int) psRGB {
		if y == hd+2 || x == -hw-2 || x == hw+2 {
			return roofEdge
		}
		if (x+y)%3 == 0 {
			return roofB
		}
		return roofA
	}, roofEdge)
	return b.build()
}

// buildTrailerModel builds Pam & Penny's iconic silver rounded trailer beside Pelican River (Image 1!).
func buildTrailerModel() *psVoxelModel {
	b := newPSModelBuilder()
	bodyHi := psRGB{226, 232, 238}
	bodyMid := psRGB{188, 196, 206}
	stripe := psRGB{92, 142, 168}
	trim := psRGB{78, 86, 98}
	winGlow := psRGB{255, 228, 134}

	hw, hd := 20, 8
	for z := 0; z <= 14; z++ {
		for y := -hd; y <= hd; y++ {
			for x := -hw; x <= hw; x++ {
				// Rounded top roof corners
				if z >= 12 && (x <= -hw+1 || x >= hw-1) {
					continue
				}
				if z == 0 && (x > -14 && x < 14) {
					continue // wheels underneath
				}
				isShell := z == 14 || z == 1 || x == -hw || x == hw || y == -hd || y == hd || (z >= 12 && (x == -hw+2 || x == hw-2))
				if !isShell {
					continue
				}
				c := bodyMid
				mat := uint8(1)
				if z >= 11 {
					c = bodyHi
				} else if z == 5 || z == 6 {
					c = stripe
				} else if z <= 1 {
					c = trim
				}
				if y == hd {
					if x >= -3 && x <= 3 && z >= 2 && z <= 10 {
						c = psRGB{142, 152, 164}
						if x == -3 || x == 3 || z == 10 {
							c = trim
						} else if z >= 6 && z <= 8 && x >= -1 && x <= 1 {
							c = winGlow
							mat = 2
						}
					} else if ((x >= -15 && x <= -8) || (x >= 8 && x <= 15)) && z >= 6 && z <= 10 {
						if x == -15 || x == -8 || x == 8 || x == 15 || z == 6 || z == 10 {
							c = trim
						} else {
							c = winGlow
							mat = 2
						}
					}
				}
				b.set(x, y, z, c, mat)
			}
		}
	}
	// Little front entry step
	b.fillBox(-4, 4, hd+1, hd+2, 0, 1, trim, 1)
	return b.build()
}

// buildMuseumModel builds Pelican Town's Museum & Library on the East Bank (Image 1 bottom-right!).
func buildMuseumModel() *psVoxelModel {
	b := newPSModelBuilder()
	wallA := psRGB{92, 134, 88}
	wallB := psRGB{74, 112, 74}
	trim := psRGB{72, 54, 62}
	roofA := psRGB{126, 74, 108}
	roofB := psRGB{96, 54, 84}
	roofEdge := psRGB{56, 34, 52}
	awningA := psRGB{186, 66, 62}
	awningB := psRGB{246, 238, 220}

	hw, hd, wallH := 26, 11, 14
	roofH := func(x int) int {
		d := x
		if d < 0 {
			d = -d
		}
		return wallH + 10 - (d*10)/27
	}
	b.fillSolidGableBody(-hw, hw, -hd, hd, 0, wallH+10, roofH, func(x, y, z, _ int) (psRGB, uint8, bool) {
		if z <= 2 {
			return psRGB{132, 128, 122}, 0, true
		}
		if x == -hw || x == hw || z == wallH {
			return trim, 4, true
		}
		c := wallA
		if z%2 == 0 {
			c = wallB
		}
		return c, 0, true
	}, trim)
	// Library arched wooden doorway + glowing reading-room windows + striped awning
	b.fillBox(-5, 5, hd, hd, 1, 10, psRGB{108, 66, 48}, 4)
	b.paintWindow(-16, hd, 5, 4, 3, trim, psRGB{}, false, true)
	b.paintWindow(16, hd, 5, 4, 3, trim, psRGB{}, false, true)
	for x := -20; x <= 20; x++ {
		c := awningA
		if ((x + 40) / 3 % 2) == 0 {
			c = awningB
		}
		b.set(x, hd+1, 11, c, 1)
		b.set(x, hd+2, 10, c, 1)
	}
	b.paintSolidGableRoof(-hw-2, hw+2, -hd-2, hd+3, roofH, func(x, y, _ int) psRGB {
		if y == hd+3 || x == -hw-2 || x == hw+2 {
			return roofEdge
		}
		if (x+y)%3 == 0 {
			return roofB
		}
		return roofA
	}, roofEdge)
	return b.build()
}

// buildJojaMarketModel builds the crisp Blue-and-White East-North Market Store (Image 1 top-right!).
func buildJojaMarketModel() *psVoxelModel {
	b := newPSModelBuilder()
	blueA := psRGB{68, 122, 188}
	blueB := psRGB{52, 96, 158}
	white := psRGB{240, 246, 252}
	roof := psRGB{186, 206, 224}
	roofEdge := psRGB{74, 106, 148}
	glass := psRGB{164, 218, 248}
	glow := psRGB{232, 246, 255}

	hw, hd, h := 30, 13, 19
	b.fillSolidGableBody(-hw, hw, -hd, hd, 0, h, func(_ int) int { return h }, func(x, y, z, _ int) (psRGB, uint8, bool) {
		if z == h {
			if x == -hw || x == hw || y == -hd || y == hd {
				return roofEdge, 1, true
			}
			return roof, 1, true
		}
		if z >= 15 && z <= 17 {
			return white, 1, true
		}
		if y == hd {
			if x >= -7 && x <= 7 && z >= 1 && z <= 11 {
				if x == -7 || x == 7 || x == 0 || z == 11 {
					return white, 1, true
				}
				return glow, 2, true
			}
			if ((x >= -25 && x <= -11) || (x >= 11 && x <= 25)) && z >= 4 && z <= 11 {
				if x == -25 || x == -11 || x == 11 || x == 25 || z == 4 || z == 11 {
					return white, 1, true
				}
				return glass, 2, true
			}
		}
		c := blueA
		if x%4 == 0 {
			c = blueB
		}
		return c, 1, true
	}, blueB)
	return b.build()
}

// buildPickupTruckModel builds Mayor Lewis's classic parked silver pickup truck beside the Manor (Image 1!).
func buildPickupTruckModel() *psVoxelModel {
	b := newPSModelBuilder()
	body := psRGB{162, 174, 178}
	bodyHi := psRGB{202, 212, 214}
	dark := psRGB{74, 82, 88}
	glass := psRGB{152, 208, 232}
	wheel := psRGB{36, 38, 42}
	headlight := psRGB{255, 236, 152}

	// Tires
	for _, wp := range [][2]int{{-6, -6}, {6, -6}, {-6, 6}, {6, 6}} {
		b.fillBox(wp[0]-1, wp[0]+1, wp[1]-2, wp[1]+2, 0, 3, wheel, 0)
	}
	// Flatbed + hood
	b.fillBox(-6, 6, -10, 10, 2, 7, body, 1)
	b.fillBox(-5, 5, -9, -1, 6, 7, dark, 0) // truck bed interior
	// Cab
	b.fillBox(-6, 6, -1, 6, 7, 12, bodyHi, 1)
	b.fillBox(-5, 5, 6, 6, 8, 11, glass, 2) // front windshield
	b.set(-4, 10, 4, headlight, 2)
	b.set(4, 10, 4, headlight, 2)
	return b.build()
}

// buildSewerGrateModel builds the iconic stone Sewer Entrance south of Willow Lane (Image 1!).
func buildSewerGrateModel() *psVoxelModel {
	b := newPSModelBuilder()
	stone := psRGB{134, 138, 132}
	stoneDark := psRGB{84, 88, 86}
	iron := psRGB{46, 52, 54}
	moss := psRGB{68, 124, 62}
	b.fillBox(-8, 8, -4, 4, 0, 9, stone, 0)
	for z := 1; z <= 7; z++ {
		for x := -5; x <= 5; x++ {
			c := psRGB{26, 32, 34}
			if x%2 == 0 {
				c = iron // vertical iron sewer bars!
			}
			b.set(x, 4, z, c, 1)
		}
	}
	for x := -8; x <= 8; x++ {
		if x%3 == 0 {
			b.set(x, 4, 9, moss, 3)
		} else {
			b.set(x, 4, 9, stoneDark, 0)
		}
	}
	return b.build()
}

var _ = math.Abs

// ==================== 2X HIGH-RESOLUTION SUB-VOXEL DETAIL UPSCALER ====================
//
// Expands each handcrafted voxel into a surface-culled 2x2x2 micro-voxel cluster
// with micro-bevel highlights, shingle/wood/foliage grain, and crisp pixel detail
// tailored for our 960x540 (2x) retina-crisp Pelican Town & Sunshine Farm canvas.

func upscaleVoxelModel2x(src *psVoxelModel) *psVoxelModel {
	if src == nil || len(src.voxels) == 0 {
		return src
	}
	// 1. Index source voxels for O(1) neighbor & surface-visibility checks
	occ := make(map[[3]int16]psVoxel, len(src.voxels))
	for _, v := range src.voxels {
		occ[[3]int16{v.dx, v.dy, v.dz}] = v
	}
	hasSrc := func(x, y, z int16) bool {
		_, ok := occ[[3]int16{x, y, z}]
		return ok
	}

	out := make([]psVoxel, 0, len(src.voxels)*5)
	for _, v := range src.voxels {
		// Check 6-neighborhood of source voxel; skip completely buried interior voxels
		expXM := !hasSrc(v.dx-1, v.dy, v.dz)
		expXP := !hasSrc(v.dx+1, v.dy, v.dz)
		expYM := !hasSrc(v.dx, v.dy-1, v.dz)
		expYP := !hasSrc(v.dx, v.dy+1, v.dz)
		expZP := !hasSrc(v.dx, v.dy, v.dz+1)
		if !expXM && !expXP && !expYM && !expYP && !expZP {
			continue
		}
		for oz := int16(0); oz <= 1; oz++ {
			for oy := int16(0); oy <= 1; oy++ {
				for ox := int16(0); ox <= 1; ox++ {
					// Keep only sub-voxels on an exposed outer face!
					vis := (ox == 0 && expXM) ||
						(ox == 1 && expXP) ||
						(oy == 0 && expYM) ||
						(oy == 1 && expYP) ||
						(oz == 1 && expZP)
					if !vis {
						continue
					}
					nx := v.dx*2 + ox
					ny := v.dy*2 + oy
					nz := v.dz*2 + oz
					col := v.col
					// Apply crisp micro-bevel & organic material texture so 2x resolution adds genuine detail!
					if v.mat != 2 {
						var mul float32 = 1.0
						h := psHash2F(int(nx)*3+int(nz), int(ny)*5+int(nx))
						switch v.mat {
						case 3: // foliage / blossom / flower bouquet micro-clusters
							if oz == 1 && ox == 0 {
								mul += 0.08
							} else if oz == 0 && oy == 1 {
								mul -= 0.09
							}
							mul += (h - 0.5) * 0.12
						case 1: // roof shingle / satin / metal bevel
							if oz == 1 && oy == 0 {
								mul += 0.07
							} else if oz == 0 && oy == 1 {
								mul -= 0.08
							}
							if (int(nx)+int(ny))%3 == 0 {
								mul -= 0.04
							}
						case 4: // warm timber wood grain
							if oz == 1 {
								mul += 0.05
							} else {
								mul -= 0.05
							}
							mul += (h - 0.5) * 0.06
						default: // matte plaster / brick / stone / animal fur
							if oz == 1 && ox == 0 {
								mul += 0.05
							} else if oz == 0 && ox == 1 {
								mul -= 0.06
							}
							mul += (h - 0.5) * 0.05
						}
						col = psRGB{
							R: psClampU8(float32(col.R) * mul),
							G: psClampU8(float32(col.G) * mul),
							B: psClampU8(float32(col.B) * mul),
						}
					}
					out = append(out, psVoxel{dx: nx, dy: ny, dz: nz, col: col, mat: v.mat})
				}
			}
		}
	}
	return finalizeModel(out)
}

func upscaleCharModel2x(src *psCharModel) *psCharModel {
	if src == nil || len(src.voxels) == 0 {
		return src
	}
	occ := make(map[[3]int16]bool, len(src.voxels))
	for _, v := range src.voxels {
		occ[[3]int16{v.dx, v.dy, v.dz}] = true
	}
	out := make([]psCharVoxel, 0, len(src.voxels)*5)
	var maxZ int16
	for _, v := range src.voxels {
		expXM := !occ[[3]int16{v.dx - 1, v.dy, v.dz}]
		expXP := !occ[[3]int16{v.dx + 1, v.dy, v.dz}]
		expYM := !occ[[3]int16{v.dx, v.dy - 1, v.dz}]
		expYP := !occ[[3]int16{v.dx, v.dy + 1, v.dz}]
		expZP := !occ[[3]int16{v.dx, v.dy, v.dz + 1}]
		if !expXM && !expXP && !expYM && !expYP && !expZP {
			continue
		}
		for oz := int16(0); oz <= 1; oz++ {
			for oy := int16(0); oy <= 1; oy++ {
				for ox := int16(0); ox <= 1; ox++ {
					vis := (ox == 0 && expXM) ||
						(ox == 1 && expXP) ||
						(oy == 0 && expYM) ||
						(oy == 1 && expYP) ||
						(oz == 1 && expZP)
					if !vis {
						continue
					}
					nx := v.dx*2 + ox
					ny := v.dy*2 + oy
					nz := v.dz*2 + oz
					if nz > maxZ {
						maxZ = nz
					}
					col := v.col
					var mul float32 = 1.0
					if oz == 1 && ox == 0 {
						mul = 1.05
					} else if oz == 0 && ox == 1 {
						mul = 0.94
					}
					col = psRGB{
						R: psClampU8(float32(col.R) * mul),
						G: psClampU8(float32(col.G) * mul),
						B: psClampU8(float32(col.B) * mul),
					}
					out = append(out, psCharVoxel{dx: nx, dy: ny, dz: nz, col: col, part: v.part})
				}
			}
		}
	}
	return &psCharModel{voxels: out, maxZ: maxZ}
}
