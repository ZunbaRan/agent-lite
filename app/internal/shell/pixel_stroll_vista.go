package shell

import "math"

func (e *psEngine) renderDestination() {
	if e.backdrop == nil {
		e.backdrop = &psBackdrop{pix: make([]byte, len(e.fb.Pix))}
		if e.scene == "ridge" {
			e.backdrop.mountain()
		} else {
			e.backdrop.room(e.scene == "library")
		}
	}
	copy(e.fb.Pix, e.backdrop.pix)
	clear(e.depth)
	canvas := psBackdrop{pix: e.fb.Pix}
	red, green, blue, night, lamps := e.atmosphereColors()
	if e.scene == "ridge" {
		e.renderRidge(&canvas, red, green, blue, night)
	} else {
		red, green, blue, night, lamps = 1.09, 0.97, 0.95, 0, 0
		e.roomAir(&canvas)
		for _, col := range []int{306, 479, 651} {
			canvas.glow(col, 118, 36+int(psFastSin(e.simTime*3+float32(col))*5))
		}
	}
	drawPerson := func(wx, wy float32, outfit int, facing, phase float32, moving, self bool) {
		e.drawGroundShadow(0, 0, wx+2, wy+2, 12, 6)
		e.renderCharacterSprite(0, 0, wx, wy, outfit, facing, phase, moving, self, red, green, blue, night, lamps)
	}
	for _, resident := range e.npcs {
		if resident.scene == e.scene {
			drawPerson(resident.wx, resident.wy, resident.outfit, resident.facing, 0, false, false)
		}
	}
	for _, peer := range e.remotePlayers {
		drawPerson(peer.X, peer.Y, peer.Outfit, peer.Facing, peer.WalkBob, peer.Moving, false)
		e.renderSouvenir(&canvas, peer.Effect, int(peer.X), int(peer.Y))
	}
	drawPerson(e.playerX, e.playerY, e.playerOutfit, e.playerFacing, e.playerBob, e.playerVX*e.playerVX+e.playerVY*e.playerVY > 10, true)
	if e.effectTTL > 0 {
		e.renderSouvenir(&canvas, e.activeEffect(), int(e.playerX), int(e.playerY))
	}
	if psHoldingDrink(e.activeEffect()) {
		for _, peer := range e.remotePlayers {
			if !psHoldingDrink(peer.Effect) || psDist(e.playerX-peer.X, e.playerY-peer.Y) > 165 {
				continue
			}
			px, py := int((peer.X+e.playerX)*0.5), int((peer.Y+e.playerY)*0.5)-56
			for index := range 5 {
				rise := int(e.simTime*19+float32(index*11)) % 55
				left := px + int(psFastSin(float32(index)*8+e.simTime)*16)
				top := py - rise
				canvas.oval(left-2, top, 3, 3, 0xf85c6d)
				canvas.oval(left+2, top, 3, 3, 0xf85c6d)
				for row := range 5 {
					canvas.box(left-4+row, top+row+1, 9-2*row, 1, 0xf85c6d)
				}
				canvas.box(left-3, top-2, 2, 2, 0xffdbac)
			}
			break
		}
	}
	if e.scene == "ridge" && e.rainIntensity > 0.05 {
		e.renderRainStreaks()
	}
}

func psHoldingDrink(effect string) bool {
	return effect == "ale" || effect == "juice" || effect == "tea"
}

func (e *psEngine) renderSouvenir(art *psBackdrop, effect string, px, py int) {
	if effect == "" {
		return
	}
	px += 20
	py -= 30 + int(psFastSin(e.simTime*5)*2)
	switch effect {
	case "ale", "juice", "tea":
		art.box(px+6, py-6, 8, 11, 0x643341)
		art.box(px+6, py-4, 6, 7, 0xeeb954)
		art.box(px-7, py-9, 16, 18, 0x502637)
		drink := 0xdd7b27
		if effect == "tea" {
			drink = 0x568457
		} else if effect == "juice" {
			drink = 0xc44934
		}
		art.box(px-5, py-8, 12, 15, drink)
		for index := range 3 {
			age := int(e.simTime*14+float32(index*7)) % 21
			art.box(px+index*4-5+int(psFastSin(float32(age)*0.4)*2), py-10-age, 2, 2, 0xffebcf)
		}
		art.box(px-4, py-7, 3, 13, 0xffd253)
		art.box(px-7, py-10, 16, 5, 0xfff6d5)
	case "book", "poem":
		art.openBook(px-13, py-9)
	case "fire":
		for step := 0; step < 25; step++ {
			art.box(px-8+step, py+5-step, 3, 3, 0x6b3d34)
		}
		art.oval(px+11, py-14, 7, 7, 0xd58941)
		art.oval(px+10, py-15, 6, 6, 0xffefbe)
	case "wish":
		if e.scene == "ridge" {
			e.paperBoat(art)
		}
	case "music", "bell":
		for index := range 3 {
			age := int(e.simTime*20+float32(index*13)) % 39
			left := px - 40 + index*16 + int(psFastSin(float32(age)*0.2)*4)
			top := py - 10 - age
			tone := []int{0xffda53, 0x77efdc, 0xff9483}[index]
			art.oval(left, top, 4, 3, tone)
			art.box(left+2, top-11, 2, 12, tone)
			art.box(left+2, top-11, 6, 3, tone)
		}
	case "dice1", "dice2", "dice3", "dice4", "dice5", "dice6":
		art.box(px-9, py-9, 18, 18, 0x572633)
		art.box(px-8, py-8, 16, 16, 0xfde8bf)
		count := int(effect[4] - '0')
		pip := func(dx, dy int) { art.box(px+dx-1, py+dy-1, 3, 3, 0x9b3339) }
		if count%2 != 0 {
			pip(0, 0)
		}
		if count >= 2 {
			pip(-5, -5)
			pip(5, 5)
		}
		if count >= 4 {
			pip(-5, 5)
			pip(5, -5)
		}
		if count == 6 {
			pip(-5, 0)
			pip(5, 0)
		}
	default:
		for index := range 8 {
			angle := float32(index)*0.785 + e.simTime*2
			art.box(px-21+int(psFastCos(angle)*32), py+int(psFastSin(angle)*17), 3, 3, 0xffde73)
		}
	}
}

func (e *psEngine) northSky(camX, camY int, red, green, blue, night float32) {
	canvas := psBackdrop{pix: e.fb.Pix}
	e.landscape(&canvas, camX, camY, red, green, blue, night)
	for index := max(0, camX/18-1); index < (camX+psViewW)/18+2; index++ {
		wx := index * 18
		if wx > 986 && wx < 1048 {
			continue
		}
		seed := psHash2(index, 51)
		height := 19 + int(seed%37)
		px, py := wx+int(seed%12), 31+int(seed%16)
		left, bottom := px-camX, py-camY
		for row := 0; row < height; row++ {
			span := 1 + row/4 + (row%8)/2
			base := bottom - height + row
			if base < 0 {
				continue
			}
			for col := max(0, left-span); col <= min(psViewW-1, left+span); col++ {
				tone := psInk(0x24574c)
				if col < left {
					tone = psInk(0x447653)
				}
				if col == left-span {
					tone = psInk(0x84ac53)
				}
				canvas.dot(col, base, psSkyTint(tone, red, green, blue, night))
			}
		}
	}
}

func psSkyTint(tone psRGB, red, green, blue, night float32) psRGB {
	return psRGB{psClampU8(float32(tone.R) * red * (1 - 0.81*night)), psClampU8(float32(tone.G) * green * (1 - 0.72*night)), psClampU8(float32(tone.B) * blue * (1 - 0.46*night))}
}

func (e *psEngine) landscape(art *psBackdrop, camX, camY int, red, green, blue, night float32) {
	town := e.scene == ""
	lift := 0
	if town {
		lift = camY + 186
	}

	for col := 0; col < psViewW; col++ {
		wx := float32(col)
		drift := e.playerX - 480
		if town {
			drift = float32(camX)
		}
		far := wx + drift*0.034
		mid := wx + drift*0.085
		closeX := wx + drift*0.16
		peak := int(86 + 26*psFastSin(far*0.017) + 14*psFastSin(far*0.043) + 6*psFastCos(far*0.097) + psSmoothNoise(int(far)+80, 1, 5)*6)
		hill := int(134 + 17*psFastSin(mid*0.024) + 22*psFastCos(mid*0.011) + psSmoothNoise(int(mid)+80, 8, 8)*9)
		forest := int(181 + 18*psFastSin(closeX*0.018) + psSmoothNoise(int(closeX)+90, 6, 4)*21)
		edge := int(psRidgeEdge(wx)) + 2
		if town {
			edge = 204 + int(7*psFastSin((wx+drift)*0.026)+5*psFastCos((wx+drift)*0.057))
		}
		for row := lift; row < edge; row++ {
			offset := ((row-lift)*psViewW + col) * 4
			if !town && art.pix[offset+3] != 0 {
				continue
			}
			var tone psRGB
			switch {
			case row >= forest:
				tone = psInk(0x386059)
			case row >= hill:
				tone = psMixRGB(psInk(0x568791), psInk(0x95b5a0), float32((row-90)/9)*0.067)
				if row < hill+4 {
					tone = psInk(0x74998e)
				}
			case row >= peak:
				tone = psMixRGB(psInk(0x7b91ae), psInk(0xced5ce), float32((row-40)/8)*0.077)
				if row < peak+7 && row < 67 {
					tone = psInk(0xffe5cd)
				}
			default:
				tone = psMixRGB(psInk(0x69aed0), psInk(0xffebbf), float32(row)/97)
				if psHash2(col, row)%1601 == 0 {
					tone = psInk(0xfff6da)
				}
			}
			if town {
				tone = psSkyTint(tone, red, green, blue, night)
				e.depth[offset/4] = -500
			}
			art.dot(col, row-lift, tone)
		}
	}
}

func (e *psEngine) renderRidge(art *psBackdrop, red, green, blue, night float32) {
	seconds := e.simTime
	e.landscape(art, 0, 0, red, green, blue, night)
	e.renderMeadow(e.backdrop.tufts, 0, 0, psMeadowLight{red: 1, green: 1, blue: 1})
	for _, root := range []psPoint{{366, 232}, {456, 211}, {535, 234}, {153, 246}} {
		wind, _, _ := e.breezeAt(root.x, root.y)
		e.renderSprite(0, 0, psGetSprite("pine_med"), root.x, root.y, psSpriteOpts{canopy: true, swayStart: 0.31, swayPx: wind * 1.65, tintR: 1, tintG: 1, tintB: 1})
	}
	if house := psGetSprite("farmhouse"); house != nil {
		e.renderFoundation(0, 0, &psProp{sprite: house, footX: 467, footY: 224}, max(0, 1-night/0.75))
		art.sprite("farmhouse", 467, 224)
	}
	for index := range 6 {
		left := int(float32(index*193)+seconds*5-e.playerX*0.07)%1180 - 110
		top := 14 + int(psHash2(index, 5)%41)
		for puff := range 7 {
			radius := 4 + int(psHash2(puff, index)%10)
			art.oval(left+puff*11, top-radius/2, radius*2, radius/2+1, 0xffebd1)
		}
	}
	for index := range 6 {
		px := int(seconds*22+float32(index*25))%1150 - 140
		py := 66 + int(10*psFastSin(seconds*0.53+float32(index)))
		lift := int(2 * psFastSin(seconds*5+float32(index)))
		art.box(px, py, 3, 1, 0x39465f)
		art.box(px-2, py+lift, 2, 1, 0x39465f)
		art.box(px+3, py+lift, 2, 1, 0x39465f)
	}
	for row := 160; row < 312; row++ {
		for col := 570; col < 896; col++ {
			if psLakeDist(float32(col), float32(row)) > 1 {
				continue
			}
			shade, foam := psWaterLight(float32(col-420), float32(row), seconds, 3)
			offset := (row*psViewW + col) * 4
			for channel := range 3 {
				value := float32(art.pix[offset+channel])
				art.pix[offset+channel] = psClampU8(value*(1+shade) + (241-value)*foam)
			}
		}
	}
	e.lakesideAir(art)
	if night > 0.01 || red > 1.04 || blue < 0.98 || e.rainIntensity > 0.01 {
		for offset := 0; offset < len(art.pix); offset += 4 {
			art.pix[offset] = psClampU8(float32(art.pix[offset]) * red * (1 - 0.81*night))
			art.pix[offset+1] = psClampU8(float32(art.pix[offset+1]) * green * (1 - 0.72*night))
			art.pix[offset+2] = psClampU8(float32(art.pix[offset+2]) * blue * (1 - 0.46*night))
		}
	}
	if night > 0.25 {
		for index := range int(73 * (1 - e.rainIntensity)) {
			col := int(psHash2(index, 15) % 960)
			row := int(psHash2(index, 22) % 61)
			brightness := psFastSin(float32(index)*7.7 + seconds*2)
			if row > 40 && brightness < 0.85 {
				continue
			}
			if brightness > 0.91 {
				art.box(col-1, row, 3, 1, 0xb5cfde)
				art.box(col, row-1, 1, 3, 0xb5cfde)
			}
			if brightness > -0.4 {
				art.box(col, row, 1, 1, 0xffebc5)
			}
		}
		moonX := int(775 - e.playerX*0.028)
		for dy := -14; dy <= 14; dy++ {
			for dx := -14; dx <= 14; dx++ {
				if dx*dx+dy*dy <= 196 && (dx-5)*(dx-5)+(dy+4)*(dy+4) > 155 {
					art.box(moonX+dx, 31+dy, 1, 1, 0xffefb4)
				}
			}
		}
		art.glow(moonX, 31, 48)
		for _, center := range []int{424, 527} {
			for _, dx := range []int{-5, 1} {
				for _, dy := range []int{-5, 1} {
					art.box(center+dx, 180+dy, 4, 4, 0xffba53)
					art.box(center+dx, 180+dy, 2, 3, 0xffef98)
				}
			}
			art.glow(center, 180, 55)
		}
		for _, light := range [][2]int{{535, 453}, {577, 244}} {
			art.oval(light[0], light[1], 2, 4, 0xffdf8b)
			art.glow(light[0], light[1], 55)
		}
	}
	for index, pos := range [][2]int{{7, 256}, {85, 232}, {128, 277}, {289, 248}, {575, 211}, {853, 239}, {937, 280}, {871, 356}, {910, 420}, {40, 411}, {100, 489}, {16, 506}, {876, 526}, {940, 540}, {247, 570}, {792, 583}} {
		name := "pine_tall"
		if index%3 == 1 {
			name = "pine_med"
		}
		if index%5 == 2 {
			name = "sakura_big"
		}
		wx := float32(pos[0])
		if pos[1] > 400 {
			wx -= (e.playerX - 480) * 0.065
		}
		wind, _, _ := e.breezeAt(wx, float32(pos[1]))
		tree := psProp{footX: wx, footY: float32(pos[1]), sprite: psGetSprite(name)}
		if tree.sprite != nil {
			e.renderTreeShade(0, 0, &tree, (1-night*0.8)*(1-0.78*e.rainIntensity))
			e.renderSprite(0, 0, tree.sprite, wx, tree.footY, psSpriteOpts{tintR: red, tintG: green, tintB: blue, nightAmt: night, canopy: true, swayStart: 0.25, swayPx: wind * 2.7})
		}
		if name == "sakura_big" {
			for petal := range 6 {
				age := float32(math.Mod(float64(seconds*14+float32(petal*21+index*9)), 105))
				px := int(wx) + int(psFastSin(age*0.084+float32(petal))*3+age*0.27)
				py := pos[1] - 84 + int(age)
				art.dot(px, py, psSkyTint(psInk(0xffc7de), red, green, blue, night))
				art.dot(px+1, py+int(psFastSin(age*0.31)*1.5), psSkyTint(psInk(0xffe1e6), red, green, blue, night))
			}
		}
	}
	for index := range 100 {
		px := int(psHash2(index, 12) % 960)
		py := int(psHash2(index, 93)%260) + 260
		if psLakeDist(float32(px), float32(py)) < 1.04 {
			continue
		}
		shift := int(2 * psFastSin(seconds*2+float32(px)*0.05))
		if index%23 == 0 && night < 0.4 {
			wind, _, _ := e.breezeAt(float32(px), float32(py))
			e.renderSprite(0, 0, psGetSprite("flowerpatch"), float32(px), float32(py), psSpriteOpts{tintR: red, tintG: green, tintB: blue, nightAmt: night, swayPx: wind * 2.3, swayStart: 0.18})
		}
		if night > 0.35 && psFastSin(seconds*2+float32(index)) > 0.3 {
			art.box(px+shift*3, py+int(6*psFastSin(seconds+float32(px))), 2, 2, 0xfdec86)
		}
	}
	e.campfire(art)
	art.glow(418, 330, 76+int(psFastSin(seconds*6)*5))
	if night > 0.15 {
		art.glow(418, 330, 116)
		art.glow(476, 209, 72)
	}
}

func (p *psProp) isBuilding() bool {
	switch p.kind {
	case "greenhouse", "farmhouse", "barn", "coop", "clinic", "pierres", "saloon",
		"jodi", "haley", "riverroad", "manor", "trailer", "joja", "blacksmith", "museum":
		return true
	}
	return false
}

// Follow the lower silhouette, including recessed walls, steps and wheels.
// Contact shade stays put at night. Only the longer cast shadow follows the sun.
func (e *psEngine) renderFoundation(camX, camY int, prop *psProp, daylight float32) {
	sp := prop.sprite
	left := int(prop.footX+0.5) - sp.w/2 - camX
	base := int(prop.footY+0.5) - camY
	recess := sp.h / 4 // ignore overhanging roofs
	span := sp.h / 5
	if prop.kind == "trailer" || prop.kind == "truck" {
		span = 9
	}
	if base+span < 0 || base-recess >= psViewH || left+sp.w+span < 0 || left-span >= psViewW {
		return
	}
	// Feather the sides and bridge tiny gaps in the cutout (e.g. the hitch).
	const blur = 3
	var floor [256]int
	if sp.w > len(floor) {
		return
	}
	for col := 0; col < sp.w; col++ {
		up := 0
		for up <= recess && sp.pix[((sp.h-1-up)*sp.w+col)*4+3] < 128 {
			up++
		}
		floor[col] = -up
	}
	if prop.kind == "truck" {
		e.drawGroundShadow(camX, camY, prop.footX+1, prop.footY-19, float32(sp.w)*0.65, 23)
	}
	tilt := 0.35 + 0.54*psFastCos(e.dayPhase*2*math.Pi)
	for dy := max(-recess, -base); dy < min(span, psViewH-base); dy++ {
		shift := int(float32(max(0, dy)) * tilt)
		var row [256 + 2*blur]float32
		// Keep the tight contact band crisp, then soften the wider cast shadow.
		for col, start := range floor[:sp.w] {
			if start < -recess || dy <= start {
				continue
			}
			dist := float32(dy - start - 1)
			contact := max(0, 1-dist/7)
			cast := max(0, 1-dist/float32(span-start/2))
			row[col+blur] = 0.43*contact*contact + 0.25*daylight*cast
		}
		var sum float32
		for i, value := range row[:sp.w+2*blur] {
			if i >= 2*blur+1 {
				sum -= row[i-2*blur-1]
			}
			sum += value
			x := left + i - 2*blur + shift
			if x < 0 || x >= psViewW || sum <= 0.0001 {
				continue
			}
			amount := 0.72*sum/(2*blur+1) + 0.28*row[max(0, i-blur)]
			offset := ((base+dy)*psViewW + x) * 4
			for channel, tint := range [3]float32{1, 0.9, 0.66} {
				e.fb.Pix[offset+channel] = uint8(float32(e.fb.Pix[offset+channel]) * (1 - amount*tint))
			}
		}
	}
}

func (e *psEngine) projectShade(camX, camY int, prop *psProp, strength float32) {
	sprite := prop.sprite
	px, py := int(prop.footX), int(prop.footY)
	footX, footY := px-camX, py-camY
	span := sprite.h / 3
	if footY >= psViewH || footY+span < 0 || footX+sprite.w+span*2 < 0 || footX-sprite.w-span*2 >= psViewW {
		return
	}
	tilt := 0.66 + 1.16*psFastCos(e.dayPhase*2*math.Pi)
	for dy := max(0, -footY); dy < min(span, psViewH-footY); dy++ {
		row := sprite.h - 1 - dy*3
		amount := strength * (0.25 - 0.08*float32(dy)/float32(span))
		base := footX - sprite.w/2 + int(float32(dy)*tilt)
		for col := max(0, -base); col < min(sprite.w, psViewW-base); col++ {
			if sprite.pix[(row*sprite.w+col)*4+3] < 128 {
				continue
			}
			offset := ((footY+dy)*psViewW + base + col) * 4
			for channel, tint := range [3]float32{1.21, 0.95, 0.45} {
				e.fb.Pix[offset+channel] = uint8(float32(e.fb.Pix[offset+channel]) * (1 - amount*tint))
			}
		}
	}
}

func (e *psEngine) townDepth(camX, camY int, night float32) {
	for row := 0; row < 140; row++ {
		distance := float32(140-row) / 140
		haze := distance * distance * (0.15 - 0.07*night)
		for col := 0; col < psViewW; col++ {
			offset := (row*psViewW + col) * 4
			for channel, target := range [3]float32{160, 204, 228} {
				value := float32(e.fb.Pix[offset+channel])
				e.fb.Pix[offset+channel] = psClampU8(value + (target*(1-night*0.7)-value)*haze)
			}
		}
	}
	red, green, blue, _, lamps := e.atmosphereColors()
	e.renderSprite(camX, camY, psGetSprite("signpost"), 1035, 95, psSpriteOpts{tintR: red, tintG: green, tintB: blue, nightAmt: night, lampAmt: lamps})
}
