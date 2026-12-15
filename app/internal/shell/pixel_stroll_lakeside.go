package shell

import "math"

func (e *psEngine) lakesideAir(art *psBackdrop) {
	seconds := e.simTime
	for index, root := range [][2]int{{617, 258}, {810, 265}, {715, 287}, {765, 253}, {670, 264}} {
		phase := seconds*2.2 + float32(index)*1.74
		px, py := root[0]+int(2*psFastSin(phase*0.47)), root[1]+int(1.4*psFastSin(phase))
		art.sprite("lilypad", px, py)
		for mark := -6; mark <= 6; mark++ {
			art.blend(px+mark, py+1+int(psFastSin(phase+float32(mark)*0.4)), psInk(0xadf8e7), 0.21+0.17*psFastSin(phase))
		}
	}
	for index := range 8 {
		phase := float32(math.Mod(float64(seconds*0.55+float32(index)*0.383), 1))
		cx, cy := 635+int(psHash2(index, 42)%167), 212+int(psHash2(index, 57)%51)
		for dot := range 40 {
			angle := float32(dot) * 0.157
			left := cx + int(psFastCos(angle)*(1+phase*14))
			top := cy + int(psFastSin(angle)*(1+phase*6))
			if psLakeDist(float32(left), float32(top)) < 0.9 {
				art.blend(left, top, psInk(0xbbeef2), 0.51*(1-phase))
			}
		}
	}
	for index := range 86 {
		col := 587 + int(psHash2(index, 3)%295)
		row := 162 + int(psHash2(index, 14)%153)
		if dist := psLakeDist(float32(col), float32(row)); dist < 0.95 || dist > 1.22 {
			continue
		}
		wind, _, _ := e.breezeAt(float32(col), float32(row))
		for stem := -2; stem <= 2; stem++ {
			height := 5 + int(psHash2(stem, index)%15)
			for level := range height {
				shift := int((wind*1.9 + float32(stem)*2) * float32(level*level) / float32(height*height))
				tone := 0x296754
				if level > height/2 {
					tone = 0x86ad47
				}
				art.box(col+stem+shift, row-level, 2, 1, tone)
				if level == height-1 && stem == 1 {
					art.box(col+stem+shift, row-level-3, 2, 5, 0x924e33)
				}
			}
		}
	}
	wind, _, _ := e.breezeAt(220, 252)
	swing := wind * 1.04
	if e.effect == "bell" && e.effectTTL > 0 {
		swing += psFastSin(e.effectTTL*8) * e.effectTTL * 1.75
	}
	for level := range 13 {
		art.box(219+int(swing*float32(level)/13), 236+level, 3, 1, 0x5b3534)
	}
	cx := 220 + int(swing)
	art.oval(cx, 251, 8, 8, 0x774333)
	art.oval(cx-1, 250, 6, 6, 0xedb857)
	art.box(cx-10, 255, 21, 3, 0xeead42)
	for level := range 13 {
		art.box(cx+int(float32(level)*swing*0.2), 258+level, 3, 1, 0xb64933)
	}
	for tuft := range 8 {
		age := float32(math.Mod(float64(seconds*13+float32(tuft)*8), 64))
		wind, _, _ := e.breezeAt(414, 94-age)
		px := 414 + int(age*(0.34+wind*0.15)+3*psFastSin(age*0.26))
		py := 94 - int(age)
		radius := int(age*0.12) + 3
		for dy := -radius; dy <= radius; dy++ {
			for dx := -radius; dx <= radius; dx++ {
				dist := float32(dx*dx+dy*dy) / float32(radius*radius)
				if dist < 1 {
					art.blend(px+dx, py+dy, psInk(0xfff5da), 0.49*(1-age/64)*(1-dist))
				}
			}
		}
	}
}

func (e *psEngine) campfire(art *psBackdrop) {
	wind, _, _ := e.breezeAt(418, 339)
	for log := -1; log <= 1; log += 2 {
		for offset := -15; offset <= 15; offset++ {
			art.box(418+offset, 339+log*offset/4, 2, 5, 0x472638)
			art.box(418+offset, 339+log*offset/4, 2, 2, 0x9f5133)
		}
	}
	for index := range 7 {
		phase := e.simTime*6.3 + float32(index)*2.5
		height := 13 + int(5*psFastSin(phase)+4*psFastCos(phase*1.41))
		if index == 3 {
			height += 9
		}
		for level := range height {
			frac := float32(level) / float32(height)
			lean := int(frac * (3*psFastSin(phase+frac*4) + wind*3))
			width := int(4.6 * (1 - frac))
			left := 406 + index*4 + lean
			art.box(left-width, 338-level, width*2+1, 1, 0xe65529)
			if width >= 1 {
				art.box(left-width+1, 338-level, width*2-1, 1, 0xffad24)
			}
			if frac < 0.46 {
				art.box(left-1, 338-level, 3, 1, 0xffef7c)
			}
		}
		age := float32(math.Mod(float64(e.simTime*23+float32(index*9)), 64))
		art.box(412+index*2+int(psFastSin(age*0.2)*4+wind*age*0.13), 326-int(age), 2, 2, 0xffd165)
	}
}
