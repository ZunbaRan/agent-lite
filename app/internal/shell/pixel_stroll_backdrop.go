package shell

import "math"

type psBackdrop struct {
	pix    []byte
	tufts  [][]psGrassBlade
	meadow []bool
}

func psInk(hex int) psRGB { return psRGB{uint8(hex >> 16), uint8(hex >> 8), uint8(hex)} }

func (art *psBackdrop) dot(col, row int, color psRGB) {
	if col < 0 || col >= psViewW || row < 0 || row >= psViewH {
		return
	}
	if art.meadow != nil {
		art.meadow[row*psViewW+col] = false
	}
	offset := (row*psViewW + col) * 4
	art.pix[offset], art.pix[offset+1], art.pix[offset+2], art.pix[offset+3] = color.R, color.G, color.B, 255
}

func (art *psBackdrop) box(left, top, width, height, hex int) {
	for row := top; row < top+height; row++ {
		for col := left; col < left+width; col++ {
			art.dot(col, row, psInk(hex))
		}
	}
}

func (art *psBackdrop) oval(cx, cy, rx, ry, hex int) {
	for row := -ry; row <= ry; row++ {
		span := int(float64(rx) * math.Sqrt(1-float64(row*row)/float64(ry*ry)))
		art.box(cx-span, cy+row, span*2+1, 1, hex)
	}
}

func (art *psBackdrop) sprite(name string, cx, foot int) {
	sprite := psGetSprite(name)
	if sprite == nil {
		return
	}
	for row := 0; row < sprite.h; row++ {
		for col := 0; col < sprite.w; col++ {
			offset := (row*sprite.w + col) * 4
			if sprite.pix[offset+3] != 0 {
				art.dot(cx+col-sprite.w/2, foot+row+1-sprite.h, psRGB{sprite.pix[offset], sprite.pix[offset+1], sprite.pix[offset+2]})
			}
		}
	}
}

func (art *psBackdrop) glow(cx, cy, radius int) {
	for row := max(0, cy-radius); row < min(psViewH, cy+radius); row++ {
		for col := max(0, cx-radius); col < min(psViewW, cx+radius); col++ {
			lit := 1 - float32((row-cy)*(row-cy)+(col-cx)*(col-cx))/float32(radius*radius)
			if lit <= 0 {
				continue
			}
			offset := (row*psViewW + col) * 4
			lit *= lit
			art.pix[offset] = psClampU8(float32(art.pix[offset]) + lit*42)
			art.pix[offset+1] = psClampU8(float32(art.pix[offset+1]) + lit*20)
			art.pix[offset+2] = psClampU8(float32(art.pix[offset+2]) + lit*6)
		}
	}
}

func psRidgeEdge(wx float32) float32 {
	return min(203+12*psFastSin(wx*0.019)+8*psFastSin(wx*0.047), 146+(wx-733)*(wx-733)*0.0013, 180+(wx-467)*(wx-467)*0.002)
}
func psLakeDist(wx, wy float32) float32 {
	dx, dy := (wx-733)/145, (wy-236)/68
	return dx*dx + dy*dy + 0.09*psFastSin(wx*0.075+wy*0.029) + 0.07*psFastCos(wy*0.13)
}

func (art *psBackdrop) mountain() {
	art.meadow = make([]bool, psViewW*psViewH)
	for col := 0; col < psViewW; col++ {
		wx := float32(col)
		edge := psRidgeEdge(wx)
		for row := 0; row < psViewH; row++ {
			wy := float32(row)
			if wy < edge {
				continue
			}
			lake := psLakeDist(wx, wy)
			path := float32(math.Abs(float64(wy - 340 - 35*psFastSin(wx*0.014+0.6) - 13*psFastSin(wx*0.026))))
			if wy > 323 {
				path = min(path, float32(math.Abs(float64(wx-467-48*psFastSin(wy*0.031+1.8)))))
			}
			var color psRGB
			grass := false
			switch {
			case lake <= 1:
				color = kynseedWaterColor(col, row, max(0, lake), uint8(1+int((1-lake)*4)))
			case lake < 1.13:
				color = psMixRGB(kynseedDirtColor(col, row), psInk(0x85918d), 0.45)
			case path < 15+psSmoothNoise(col, row, 14)*13:
				color = kynseedDirtColor(col, row)
			default:
				grass = true
				color = kynseedGrassBaseColor(col, row)
				if wy < edge+5 {
					color = psMixRGB(color, psInk(0xc3e78e), 0.62)
				}
			}
			art.dot(col, row, color)
			art.meadow[row*psViewW+col] = grass
		}
	}
	for index := range 19 {
		col := 578 + index*19 + int(psHash2(index, 57)%16)
		row := int(psRidgeEdge(float32(col))) + 12
		height := 13 + int(psHash2(index, 15)%23)
		art.box(col-1, row-12, 3, 12, 0x473443)
		for level := 0; level < height; level++ {
			span := 1 + level/4 + level%5
			art.box(col-span, row-height+level-5, span*2, 1, 0x255b52)
			art.box(col-span, row-height+level-5, span, 1, 0x528554)
		}
	}
	art.oval(471, 217, 87, 13, 0x487241)
	art.sprite("farmhouse", 467, 224)
	for _, pos := range [][2]int{{161, 329}, {184, 438}, {507, 290}, {645, 283}, {785, 313}, {765, 469}, {337, 405}, {585, 510}} {
		art.sprite("rock", pos[0], pos[1])
		art.sprite("mushrooms", pos[0]+15, pos[1]+3)
	}
	art.sprite("bench", 316, 296)
	art.sprite("signpost", 452, 508)
	art.sprite("log", 365, 367)
	art.sprite("stump", 471, 375)
	art.sprite("lamp", 518, 499)
	art.sprite("lamp", 560, 290)
	art.oval(418, 341, 26, 11, 0x5f453a)
	for index := range 12 {
		angle := float32(index) * math.Pi / 6
		art.oval(418+int(psFastCos(angle)*23), 340+int(psFastSin(angle)*10), 6, 4, 0x58474b)
		art.oval(417+int(psFastCos(angle)*23), 338+int(psFastSin(angle)*10), 5, 3, 0xb6a18d)
	}
	for _, post := range []int{201, 239} {
		art.wood(post, 233, 7, 65)
		art.box(post-2, 292, 11, 7, 0x403442)
	}
	art.wood(192, 228, 63, 10)
	art.tufts, _ = psGrowMeadow(psViewW, psViewH, func(col, row int) bool {
		return col >= 0 && col < psViewW && row >= 0 && row < psViewH && art.meadow[row*psViewW+col]
	})
}

func (art *psBackdrop) wood(left, top, width, height int) {
	art.box(left-2, top-2, width+4, height+4, 0x311e2b)
	art.box(left, top, width, height, 0x754137)
	for row := top; row < top+height-1; row++ {
		for col := left; col < left+width; col++ {
			color := kynseedWoodPlankColor(col, row, false)
			art.dot(col, row, psMixRGB(color, psInk(0x874635), 0.35))
		}
	}
	art.box(left, top, width, 2, 0xe2a765)
	art.box(left, top+height-3, width, 3, 0x623135)
	for col := left + 3; col < left+width; col += 24 {
		art.box(col, top+3, 2, 2, 0x543332)
	}
}

func (art *psBackdrop) shelf(left, top, width int, books bool) {
	art.wood(left, top, width, 83)
	colors := [...]int{0x548c7e, 0xd87340, 0xa1354d, 0x5789a2, 0xca9b5b, 0x795688}
	for level := range 3 {
		bottom := top + 24 + level*26
		art.box(left+4, bottom-19, width-8, 20, 0x402332)
		for col := left + 7; col < left+width-11; col += 9 {
			seed := psHash2(col, bottom)
			tone := colors[seed%6]
			height := 10 + int(seed%8)
			if books {
				art.box(col, bottom-height, 8, height, tone)
				art.box(col+1, bottom-height+3, 6, 1, 0xffd196)
				art.box(col+1, bottom-3, 6, 1, 0xe4af6f)
			} else if seed%5 != 0 {
				art.box(col+2, bottom-height, 3, 7, tone)
				art.box(col, bottom-height+5, 7, height-5, tone)
				art.box(col+1, bottom-5, 5, 3, 0xf7d58a)
				art.box(col+1, bottom-height+6, 1, 2, 0xfef6d3)
			}
		}
	}
}

func (art *psBackdrop) room(library bool) {
	rug, wall := 0x9a3e46, 0x704037
	if library {
		rug, wall = 0x34716d, 0x345261
	}
	art.box(0, 0, 960, 540, 0x151526)
	for row := 0; row < 540; row++ {
		for col := 0; col < 960; col++ {
			if (row+col)%14 == 0 || (row-col)%14 == 0 {
				art.dot(col, row, psInk(0x211e30))
			}
		}
	}
	art.box(158, 46, 644, 440, 0x100f1e)
	art.box(170, 52, 620, 422, 0x3f2331)
	art.box(186, 65, 588, 150, wall)
	for col := 187; col < 774; col += 12 {
		art.box(col, 65, 2, 150, 0x492b35)
	}
	for row := 205; row < 465; row++ {
		for col := 185; col < 775; col++ {
			wood := kynseedWoodPlankColor(col, row, false)
			art.dot(col, row, psMixRGB(wood, psInk(0x702a26), 0.32))
		}
	}
	for _, left := range []int{171, 771} {
		art.wood(left, 58, 18, 408)
		for row := 80; row <= 460; row += 60 {
			art.box(left, row, 18, 5, 0x47263a)
		}
	}
	art.wood(166, 48, 628, 18)
	art.wood(177, 462, 255, 13)
	art.wood(527, 462, 255, 13)
	art.wood(437, 463, 85, 14)
	art.wood(444, 481, 71, 10)
	for _, left := range []int{222, 653} {
		art.wood(left-6, 87, 92, 100)
		art.box(left, 93, 80, 85, 0x38243b)
		for row := 96; row < 174; row++ {
			for col := left + 3; col < left+77; col++ {
				tone := psMixRGB(psInk(0x416483), psInk(0xeaa28a), float32(row-96)/78)
				if row > 148+int(7*psFastSin(float32(col)*0.13)) {
					tone = psInk(0x2c4853)
				}
				if psHash2(row, col)%283 == 0 {
					tone = psInk(0xffea9b)
				}
				art.dot(col, row, tone)
			}
		}
		for col := left + 24; col < left+79; col += 26 {
			art.box(col, 93, 4, 85, 0x543238)
		}
		art.box(left, 130, 80, 5, 0x543238)
		art.box(left-8, 175, 96, 4, 0xeead62)
		for _, side := range []int{left - 4, left + 71} {
			art.box(side, 91, 13, 84, rug)
			art.box(side-1, 134, 15, 5, 0xe5a453)
		}
		art.sprite("flowerpot", left+42, 185)
	}
	art.shelf(325, 100, 138, library)
	art.shelf(495, 100, 138, library)
	for _, col := range []int{306, 479, 651} {
		art.box(col-1, 66, 3, 46, 0x382135)
		art.oval(col, 116, 11, 14, 0x492435)
		art.oval(col, 116, 8, 12, 0xf4a438)
		art.oval(col, 117, 5, 9, 0xffed9b)
		art.box(col-10, 106, 21, 4, 0x753939)
		art.box(col-8, 126, 16, 4, 0x793c36)
		art.glow(col, 118, 84)
	}
	if library {
		for index, color := range []int{0x412a3a, 0xd5934e, 0x163543, 0xdea05c, 0x244e58, 0x346967, 0x215461, 0xe6b46d, 0x264651} {
			inset := []int{0, 4, 7, 12, 14, 20, 43, 47, 49}[index]
			art.oval(480, 354, 112-inset, 89-inset, color)
		}
		for ray := range 8 {
			angle := float64(ray) * math.Pi / 4
			for step := 0; step < 70; step++ {
				if ray%2 == 1 && step > 46 {
					break
				}
				width := min(12, (70-step)/5)
				for across := -width; across <= width; across++ {
					dx := math.Cos(angle)*float64(step) - math.Sin(angle)*float64(across)
					dy := math.Sin(angle)*float64(step) + math.Cos(angle)*float64(across)
					tone := 0xb88550
					if across < 0 {
						tone = 0xf7d389
					}
					art.box(480+int(dx), 354+int(dy*0.8), 2, 2, tone)
				}
			}
			art.oval(480+int(math.Cos(angle)*96), 354+int(math.Sin(angle)*74), 3, 2, 0xf4c37f)
		}
		art.oval(480, 354, 14, 11, 0x433546)
		art.oval(480, 354, 9, 7, 0xffcb7e)
	} else {
		art.box(367, 267, 227, 178, 0x442536)
		art.box(370, 270, 221, 172, rug)
		for border := range 3 {
			inset := 6 + border*5
			for col := inset; col < 221-inset; col++ {
				if border == 1 && col%7 < 4 {
					continue
				}
				art.box(370+col, 270+inset, 1, 2, 0xe5a05a)
				art.box(370+col, 441-inset, 1, 2, 0xe5a05a)
			}
			for row := inset; row < 172-inset; row++ {
				if border == 1 && row%7 < 4 {
					continue
				}
				art.box(370+inset, 270+row, 2, 1, 0xe5a05a)
				art.box(590-inset, 270+row, 2, 1, 0xe5a05a)
			}
		}
		for row := -59; row <= 59; row++ {
			for col := -87; col <= 87; col++ {
				dist := int(math.Abs(float64(row))) + int(math.Abs(float64(col))*0.66)
				if dist < 56 && (dist%21 < 3 || dist == 55 || (col%14 == 0 && row%9 == 0)) {
					art.dot(480+col, 356+row, psInk(0xe8a658))
				}
			}
		}
	}
	for _, col := range []int{195, 740} {
		art.sprite("barrel", col+7, 228)
		art.sprite("flowerpot", col+8, 210)
		art.sprite("bush", col+11, 448)
	}
	if library {
		art.wood(322, 178, 314, 23)
		for _, col := range []int{341, 381, 588} {
			art.openBook(col, 183)
		}
		art.sprite("flowerpot", 456, 192)
		art.sprite("flowerpot", 501, 192)
	} else {
		art.wood(312, 201, 330, 44)
		art.wood(302, 189, 350, 30)
		for col := 324; col < 631; col += 39 {
			if col == 441 || col == 558 {
				art.sprite("flowerpot", col, 202)
			} else {
				art.oval(col, 205, 9, 4, 0x6e3331)
				art.box(col-5, 191, 10, 14, 0xd87622)
				art.box(col-5, 193, 2, 11, 0xffcc60)
				art.box(col-6, 189, 12, 5, 0xffefbe)
			}
		}
	}
	for _, cx := range []int{292, 667} {
		art.oval(cx, 359, 69, 16, 0x703b36)
		for _, dx := range []int{-40, 32} {
			art.wood(cx+dx, 321, 9, 42)
			art.oval(cx+dx+5, 380, 16, 8, 0x552831)
			art.oval(cx+dx+5, 375, 15, 8, rug)
		}
		art.wood(cx-57, 310, 114, 34)
		if library {
			art.openBook(cx-7, 318)
			for index, tone := range []int{0x8b382a, 0x37526c, 0x4f8b67} {
				art.box(cx+28-index*2, 328-index*5, 22, 6, tone)
				art.box(cx+29-index*2, 330-index*5, 19, 2, 0xffcd94)
			}
		} else {
			art.sprite("flowerpot", cx+21, 333)
		}
		art.box(cx-24, 317, 4, 13, 0xffdc91)
		art.oval(cx-22, 314, 2, 4, 0xfff7bc)
		art.glow(cx-22, 310, 84)
	}
	if library {
		art.shelf(203, 177, 84, true)
		art.shelf(675, 177, 85, true)
	} else {
		art.wood(213, 184, 49, 56)
		art.oval(238, 203, 19, 17, 0x422639)
		art.oval(238, 203, 14, 13, 0x785074)
		art.oval(238, 203, 6, 6, 0xffce74)
		art.box(222, 224, 32, 5, 0xf09645)
		art.sprite("barrel", 707, 258)
		art.sprite("barrel", 737, 246)
	}
	if library {
		for _, col := range []int{218, 658} {
			art.wood(col, 410, 84, 29)
			art.box(col+2, 404, 80, 22, 0x402939)
			art.box(col+5, 405, 74, 17, 0x458682)
			art.box(col+6, 407, 71, 3, 0x70b299)
			art.oval(col+17, 411, 12, 9, 0xe9a354)
		}
	}
	for _, col := range []int{425, 535} {
		art.sprite("lamp", col, 451)
		art.glow(col, 393, 75)
	}
	for row := 68; row < 465; row++ {
		for col := 186; col < 774; col++ {
			dx, dy := float32(col-480)/300, float32(row-268)/211
			falloff := min(1, (dx*dx+dy*dy)*0.67)
			offset := (row*psViewW + col) * 4
			for channel, amount := range [3]float32{0.45, 0.52, 0.30} {
				art.pix[offset+channel] = uint8(float32(art.pix[offset+channel]) * (1 - amount*falloff*falloff))
			}
		}
	}
}

func (art *psBackdrop) openBook(col, row int) {
	art.box(col-2, row, 30, 16, 0x632b34)
	for page := range 2 {
		left := col + page*14
		art.box(left, row-2, 13, 15, 0xffe6ad)
		art.box(left+1, row, 11, 2, 0xc28856)
		for line := range 3 {
			art.box(left+2, row+4+line*3, 8-line, 1, 0xac7e60)
		}
	}
}
