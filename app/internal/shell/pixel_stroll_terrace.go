package shell

import "math"

var psStairRows = [...]int{239, 245, 251, 258, 265, 273, 281, 290, 299, 309, 319, 330, 342}

const psStairHalf = 29

func psFlight(col int) (across, width int) {
	center := 990
	if col > 1180 {
		center = 1372
	}
	return col - center, psStairHalf
}

func psOnStairs(wx, wy float32) bool {
	if wy < 239 || wy >= 342 {
		return false
	}
	offset, width := psFlight(int(wx))
	return offset >= -width && offset <= width
}

func psTerraceEdge(col int) (top, bottom int) {
	wx := float32(col)
	top = 244 + int(9*psFastSin(wx*0.021+2.35)+6*psFastSin(wx*0.061)+3*psFastSin(wx*0.147))
	bottom = 316 + int(7*psFastSin(wx*0.035)+4*psFastCos(wx*0.083))
	if col >= 1120 && col <= 1224 {
		top = max(top, 262-(col-1172)*(col-1172)/75)
	}
	return top, bottom
}

func psTerraceRock(col, row, top, bottom int) psRGB {
	height := row - top
	fringe := int(psSmoothNoise(col, 13, 6)*5 + psSmoothNoise(col, 53, 22)*8)
	if height < fringe+4 {
		leafy := int(psHash2(col/2, row/2) % 3)
		switch {
		case height < 2:
			return psInk(0xb3cd60)
		case height < fringe:
			return psInk([...]int{0x75a53c, 0x63903c, 0x8ab347}[leafy])
		case height < fringe+2:
			return psInk(0x3d6738)
		default:
			return psInk(0x23423c)
		}
	}
	lateral := int(psSmoothNoise(col, row, 24) * 12)
	vertical := int(psSmoothNoise(col, row, 17) * 6)
	base := kynseedCliffColor(col+lateral, row+vertical, float32(9+height%24))
	shade := psSmoothNoise(col+184, row, 26)
	layer := float32(height) / float32(bottom-top)
	shade = clampF32(0.14+layer*0.46+shade*0.33, 0, 0.84)
	if height < fringe+10 {
		shade = 0.84
	}
	color := psMixRGB(base, psInk(0x30243e), shade)
	if row >= bottom-2 {
		return psInk(0x292637)
	}
	if psSmoothNoise(col+72, row, 15)+psSmoothNoise(col, row, 4)*0.34 > 0.93 {
		color = psMixRGB(color, psInk(0x356048), 0.62)
	}
	return color
}

func psStairStone(across, row, width int) psRGB {
	level := 0
	for row >= psStairRows[level+1] {
		level++
	}
	rise := psStairRows[level+1] - psStairRows[level]
	step := row - psStairRows[level]
	edge := width - int(math.Abs(float64(across)))
	seam := (across + 80 + (level%2)*9 + level*5) % (17)
	var tone int
	switch {
	case step == rise-1:
		tone = 0x39303b
	case step > rise/2:
		tone = 0x715048
	case step == rise/2:
		tone = 0xf5d297
	case step == 0:
		tone = 0xa18571
	default:
		tone = 0xcfb48b
	}
	color := psInk(tone)
	if seam == 0 && step != rise/2 {
		color = psMixRGB(color, psInk(0x433340), 0.47)
	}
	if seam == 1 && step < rise/2 {
		color = psMixRGB(color, psInk(0xffe8b7), 0.4)
	}
	if edge < 3 || across < -width+6+level/3 {
		color = psMixRGB(color, psInk(0x3b3446), 0.50)
	}
	if psHash2(across, row)%32 == 0 {
		color = psMixRGB(color, psInk(0x674c46), 0.4)
	}
	return color
}

func (e *psEngine) bakeTerrace() {
	paint := func(col, row, tone int) { e.setTerrainRGB(col, row, psInk(tone)) }
	shadow := func(col, row int, weight float32) {
		idx := (row*psWorldW + col) * 4
		color := psRGB{e.terrain[idx], e.terrain[idx+1], e.terrain[idx+2]}
		e.setTerrainRGB(col, row, psMixRGB(color, psInk(0x182e3d), weight))
	}
	for col := 752; col < 1780; col++ {
		_, bottom := psTerraceEdge(col)
		across, _ := psFlight(col)
		if across >= -51 && across <= 51 {
			continue
		}
		for row := bottom + 1; row <= bottom+22; row++ {
			shadow(col, row, 0.73*float32(bottom+23-row)/22)
		}

	}
	for _, center := range []int{990, 1372} {
		for row := 228; row < 342; row++ {
			width := psStairHalf
			for _, side := range []int{-1, 1} {
				for dx := 0; dx < 14; dx++ {
					col := center + side*(width+dx)
					tone := 0x382c38
					switch {
					case dx == 0 || dx == 13 || row%14 == 0:
						tone = 0x342837
					case dx == 1 || dx == 10:
						tone = 0x715849
					case dx == 2 || row%14 == 1:
						tone = 0xedcc95
					case dx < 10:
						tone = 0xb59972
					default:
						tone = 0x594249
					}
					paint(col, row, tone)
					e.mask[row*psWorldW+col] = psMaskSolid
				}
			}
		}
		for _, side := range []int{-1, 1} {
			for _, end := range [][2]int{{36, 244}, {36, 344}} {
				baseX, baseY := center+side*end[0], end[1]
				pillar := &psSprite{w: 21, h: 29, pix: make([]byte, 21*29*4)}
				for row := -28; row <= 0; row++ {
					width := 7
					if row <= -22 || row >= -5 {
						width = 10
					}
					for dx := -width; dx <= width; dx++ {
						tone := 0x9b7558
						switch {
						case dx == width || dx == -width || row == 0 || row == -21 || row == -28:
							tone = 0x3b2e3b
						case row < -24:
							tone = 0xdcca9f
						case row == -24 || row == -5 || dx == -width+1:
							tone = 0xffdc99
						case dx > 3:
							tone = 0x5d4848
						case row == -20 || row == -1:
							tone = 0x664a48
						case dx < -3:
							tone = 0xbc955d
						}
						ink := psInk(tone)
						offset := ((row+28)*21 + dx + 10) * 4
						pillar.pix[offset], pillar.pix[offset+1], pillar.pix[offset+2], pillar.pix[offset+3] = ink.R, ink.G, ink.B, 255
						if row >= -5 {
							e.mask[(baseY+row)*psWorldW+baseX+dx] = psMaskSolid
						}
					}
				}
				e.props = append(e.props, &psProp{kind: "pillar", wx: float32(baseX), wy: float32(baseY), footX: float32(baseX), footY: float32(baseY), sprite: pillar})
			}
		}
	}
}
