package shell

import "math"

func (art *psBackdrop) blend(col, row int, tone psRGB, alpha float32) {
	if col < 0 || row < 0 || col >= psViewW || row >= psViewH {
		return
	}
	start := (row*psViewW + col) * 4
	old := psRGB{art.pix[start], art.pix[start+1], art.pix[start+2]}
	art.dot(col, row, psMixRGB(old, tone, alpha))
}

func (e *psEngine) animateTerrace(camX, camY int, night float32) {
	if camY > 410 || camY+psViewH < 52 {
		return
	}
	art := psBackdrop{pix: e.fb.Pix}
	red, green, blue, _, _ := e.atmosphereColors()
	for col := max(752, camX-135); col < min(camX+psViewW+135, 1780); col++ {
		seed := psHash2(col, 17)
		if seed%6 != 0 || psSmoothNoise(col, 9, 24) < 0.46 {
			continue
		}
		top, _ := psTerraceEdge(col)
		across, _ := psFlight(col)
		if across >= -48 && across <= 48 {
			continue
		}
		wind, _, _ := e.breezeAt(float32(col), float32(top))
		length := 7 + int(seed>>9%17) + int(25*psSmoothNoise(col+17, 2, 25))
		for offset := 3; offset < length; offset++ {
			frac := float32(offset) / float32(length)
			px, py := col, top+offset
			left := px - camX + int(2*psFastSin(float32(offset)*0.23+float32(col))+frac*frac*wind*1.55)
			row := py - camY
			art.blend(left+2, row+2, psInk(0x201930), 0.8)
			art.dot(left, row, psSkyTint(psInk(0x437643), red, green, blue, night))
			if (offset+int(seed>>15))%5 != 0 {
				continue
			}
			side := 1
			if (offset/5)%2 == 0 {
				side = -1
			}
			leaf := psSkyTint(psInk([...]int{0x82a743, 0x658d39, 0x3e703f}[min(2, offset/14)]), red, green, blue, night)
			for dx := 1; dx <= 3; dx++ {
				art.blend(left+side*dx, row+2, psInk(0x173332), 0.88)
				art.dot(left+side*dx, row+1, leaf)
				if dx < 3 {
					art.dot(left+side*dx, row, leaf)
				}
			}
			if seed%4 != 0 {
				art.dot(left+side, row, psSkyTint(psInk(0xa0bd52), red, green, blue, night))
			}
		}
	}
	px, py := 1172, 204
	cx, cy := px-camX, py-camY
	if cx < -46 || cx > psViewW+46 {
		return
	}
	water := psSkyTint(psInk(0xd6ffed), red, green, blue, night*0.65)
	for drop := range 44 {
		angle := float32(drop%11) * math.Pi / 5.5
		cycle := e.simTime*1.32 + float32(drop)*0.236
		age := cycle - float32(int(cycle))
		dx := psFastCos(angle) * (6 + age*23)
		dy := psFastSin(angle)*(3+age*10) + age*29 - 41*age*(1-age)
		px, py := cx+int(dx), cy-53+int(dy)
		art.blend(px, py, water, 0.87)
		art.blend(px, py-1, water, 0.53)
		if age > 0.84 {
			art.blend(px+1, py, water, 0.67)
			art.blend(px-2, py, water, 0.67)
		}
	}
}

func (e *psEngine) paperBoat(art *psBackdrop) {
	drift := e.simTime * 0.57
	cx := 731 + int(29*psFastSin(drift))
	cy := 248 + int(4*psFastSin(drift*1.8)+1.2*psFastSin(e.simTime*3.4))
	direction := 1
	if psFastCos(drift) < 0 {
		direction = -1
	}
	for side := -1; side <= 1; side += 2 {
		for step := 0; step < 18; step++ {
			age := float32(step) / 18
			dy := int(float32(side)*(2+age*4) + psFastSin(e.simTime*4-age*8))
			art.blend(cx-direction*(9+step), cy+dy, psInk(0xc2fff6), 0.61*(1-age))
		}
	}
	for row := 0; row < 5; row++ {
		for col := -11 + row; col <= 11-row; col++ {
			art.blend(cx+col, cy+row-2, psInk(0x112f42), 0.78)
		}
	}
	hull := [...]string{
		"           o            ",
		"          owo           ",
		"         owwso          ",
		"        owwwsso         ",
		"o      owwwwssso      oo",
		"owwo  owwwwwsssso  owwso",
		" owwwooowwwwsssoowwwsso ",
		"  owfffwoooosowwwwssso  ",
		"   owfffffowwwffsssso   ",
		"    owwwwwwffffsssso    ",
		"     oooooooooooooo     ",
	}
	for row, line := range hull {
		for col, part := range line {
			var ink int
			switch part {
			case 'o':
				ink = 0x64546a
			case 'w':
				ink = 0xfffbd5
			case 'f':
				ink = 0xe6b779
			case 's':
				ink = 0xbc8664
			default:
				continue
			}
			px := cx + direction*(col-12)
			art.box(px, cy+row-11, 1, 1, ink)
			if row > 5 {
				ripple := int(psFastSin(float32(row)*1.6+e.simTime*4) * 1.7)
				art.blend(px+ripple, cy+11-row, psInk(ink), 0.25)
			}
		}
	}
}

func (e *psEngine) roomAir(art *psBackdrop) {
	for _, cx := range []int{270, 645} {
		phase := e.simTime*6.3 + float32(cx)
		art.glow(cx, 314, 47+int(7*psFastSin(phase)))
		art.oval(cx+int(1.3*psFastSin(phase)), 312, 1, 3+int(1.2*psFastSin(phase*1.33)), 0xffe06e)
		art.box(cx, 313, 1, 3, 0xfffdea)
	}
	for mote := range 42 {
		seed := psHash2(mote, 34)
		phase := e.simTime*0.8 + float32(mote)
		px := int(seed%132) + 204 + int(14*psFastSin(phase))
		if mote%2 == 0 {
			px += 423
		}
		py := 104 + int(float32(seed%222)+e.simTime*6)%222
		art.blend(px, py, psInk(0xffedb8), 0.22+0.18*psFastCos(phase*2))
	}
}
