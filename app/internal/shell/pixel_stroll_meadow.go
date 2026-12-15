package shell

import "math"

type psWindTrace struct {
	x, y, expires float32
}

type psGrassMotion struct {
	footsteps [10]psWindTrace
	latest    int
	wave      psWindTrace
}

func (e *psEngine) leaveTrail() {
	last := e.footsteps[e.latest]
	dx, dy := e.playerX-last.x, e.playerY-last.y
	if dx*dx+dy*dy < 100 && last.expires > e.simTime {
		return
	}
	e.latest = (e.latest + 1) % len(e.footsteps)
	e.footsteps[e.latest] = psWindTrace{e.playerX, e.playerY, e.simTime + 0.73}
}

func (e *psEngine) meadowPressure(wx, wy float32) (push, press, glint float32) {
	if life := e.wave.expires - e.simTime; life > 0 {
		dx, dy := wx-e.wave.x, (wy-e.wave.y)*1.44
		radius := psDist(dx, dy)
		front := 14 + 115*(1.65-life)
		phase := (front - radius) / 23
		if phase >= -1 && phase < 3 {
			weight := min(1, life*1.8)
			bright := max(0, 1-phase*phase)
			flatten := max(0, 1-(phase-0.8)*(phase-0.8)*0.39)
			push = weight * (bright - 0.58*flatten) * (dx - 0.6*dy) / max(1, radius)
			press = weight * flatten * 0.71
			glint = weight * (1.55*bright - 1.32*flatten)
		}
	}
	if wx > e.playerX-145 && wx < e.playerX+145 && wy > e.playerY-145 && wy < e.playerY+145 {
		strongest := float32(0)
		for _, trace := range e.footsteps {
			left := trace.expires - e.simTime
			if left <= 0 {
				continue
			}
			dx, dy := wx-trace.x, (wy-trace.y)*1.28
			strength := min(1, left*1.65) * (1 - (dx*dx+dy*dy)/(21*21))
			if strength > strongest {
				strongest = strength
			}
		}
		press = max(press, strongest*0.52)
		glint -= strongest * 0.66
	}
	return
}

type psMeadowLight struct {
	red, green, blue, night, lamps float32
}

func psGrowMeadow(width, height int, grass func(int, int) bool) ([][]psGrassBlade, int) {
	bands := make([][]psGrassBlade, (height+23)/24)
	count := 0
	for row := 8; row < height; row += 5 {
		for col := 6; col < width-8; col += 6 {
			seed := psHash2(col+31, row+73)
			wx, wy := col+int(seed%6), row+int(seed>>4%5)
			if wy >= height || !grass(wx, wy) {
				continue
			}
			lush := psSmoothNoise(wx+41, wy+89, 63)*0.6 + psSmoothNoise(wx+319, wy+31, 24)*0.4
			if lush < 0.29 && seed%4 != 0 {
				continue
			}
			size := 6 + int(seed>>9%4) + int(max(0, lush-0.27)*20)
			if width == psViewW {
				size = int(float32(size) * (0.58 + float32(wy)*0.0013))
			}
			size = min(size, wy-1)
			for _, distance := range []int{4, 9, 15, 20} {
				if distance > size {
					break
				}
				margin := distance/2 + 1
				if !grass(wx, wy-distance) || !grass(wx-margin, wy-distance) || !grass(wx+margin, wy-distance) {
					size = distance - 1
					break
				}
			}
			if size < 4 {
				continue
			}
			shade := int8(56*(psSmoothNoise(wx, wy, 44)-0.5) + 24*(lush-0.5))
			flower := uint8(0)
			if seed>>16%100 < 34 && psSmoothNoise(wx+9, wy+11, 16) > 0.71 {
				flower = uint8(1 + psHash2(wx/28, wy/28)%3)
			}
			band := wy / 24
			bands[band] = append(bands[band], psGrassBlade{wx: uint16(wx), wy: uint16(wy), height: uint8(size), clumpShade: shade, phase: uint8(seed >> 12), flower: flower})
			count += 3
		}
	}
	return bands, count
}

func (e *psEngine) populateGrass() {
	e.grassBands, e.totalGrass = psGrowMeadow(psWorldW, psWorldH, func(col, row int) bool {
		return col >= 0 && col < psWorldW && row >= 0 && row < psWorldH && e.mask[row*psWorldW+col] == psMaskGrass
	})
}

func (e *psEngine) meadowMotion(root psGrassBlade) (height int, lean, crest float32) {
	wx, wy := float32(root.wx), float32(root.wy)
	wind, _, crest := e.windAt(wx, wy)
	push, press, glint := e.meadowPressure(wx, wy)
	crest += glint
	lean = push + 0.09 + 0.20*wind + float32(int(root.phase%9)-4)*0.015
	height = int(float32(root.height)*(1-press) + 0.5)
	dx, dy := wx-e.playerX, wy-e.playerY
	if dist := dx*dx + dy*dy; dist < 26*26 {
		height = max(3, int(float32(height)*(0.25+0.75*dist/(26*26))))
	}
	if e.scene == "" && wx < 800 {
		for _, animal := range e.animals {
			dx, dy = wx-animal.WX, wy-animal.WY
			if dist := dx*dx + dy*dy; !animal.InPond && dist < 24*24 {
				press := 1 - dist/(24*24)
				height = max(3, int(float32(height)*(1-press*0.82)))
				lean += dx * press * 0.07
			}
		}
	}
	lean = clampF32(lean, -0.82, 0.92)
	return max(3, int(float32(height)*(1-lean*lean*0.22)+0.5)), lean, crest
}

func (e *psEngine) renderMeadow(bands [][]psGrassBlade, camX, camY int, light psMeadowLight) {
	pix, depth := e.fb.Pix, e.depth
	start := max(0, camY/24)
	end := min(len(bands)-1, (camY+psViewH+24)/24)
	ridge := e.scene == "ridge"
	for band := start; band <= end; band++ {
		for _, root := range bands[band] {
			wx, wy := int(root.wx), int(root.wy)
			sx, sy := wx-camX, wy-camY
			if sx < -28 || sx >= psViewW+28 || sy < 0 || sy >= psViewH+24 {
				continue
			}
			height, lean, crest := e.meadowMotion(root)
			shade := float32(root.clumpShade) - 12
			dapple := psFastSin(float32(wx)*0.012+float32(wy)*0.029) + 0.6*psFastCos(float32(wx)*0.024-float32(wy)*0.017)
			shade += dapple * 12
			if !ridge && wx >= 752 && wx < 1780 && wy > 304 && wy < 365 {
				_, bottom := psTerraceEdge(wx)
				if wy >= bottom {
					shade -= 45 * max(0, 1-float32(wy-bottom)/36)
				}
			}
			var pool float32
			if !ridge {
				pool = float32(e.lightMap[wy*psWorldW+wx]) * 0.01
				shade -= 26 * e.cloudShadow(float32(wx), float32(wy)) * (1 - light.night)
			}
			shade += crest * 19
			var tones [7]psRGB
			for index, tone := range [...]psRGB{{36, 99, 76}, {41, 116, 76}, {56, 134, 72}, {75, 151, 69}, {101, 166, 69}, {123, 181, 72}, {144, 192, 82}} {
				sun := float32(index) * crest
				red, green, blue := float32(tone.R)+shade+sun*3, float32(tone.G)+shade*0.79+sun*2, float32(tone.B)-shade*0.18+sun*2
				red, green, blue = applyDayNightPixel(red, green, blue, light.red, light.green, light.blue, light.night, light.lamps, pool, false)
				tones[index] = psRGB{psClampU8(red), psClampU8(green), psClampU8(blue)}
			}
			for leaf := -1; leaf <= 1; leaf++ {
				length := height
				if leaf != 0 {
					length = max(3, height*(6+int(root.phase>>uint(leaf+1)%4))/10)
				}
				slope := lean*float32(length) + float32(leaf)*min(4, float32(length)*0.35)
				last := sx + leaf
				for step := 0; step <= length; step++ {
					frac := float32(step) / float32(length)
					center := sx + leaf + int(math.Round(float64(slope*frac*(0.26+0.74*frac))))
					left, right := min(last, center), max(last, center)
					last = center
					row := sy - step
					if row < 0 {
						break
					}
					if row >= psViewH {
						continue
					}
					if step*5 < length*4 && (height >= 6 || step*2 < length) {
						right++
					}
					if step*2 < length && leaf == 0 {
						left--
					}
					tier := step * 6 / length
					if leaf == 0 && tier < 6 {
						tier++
					}
					color := tones[tier]
					if leaf == 0 && root.flower != 0 && step >= length-1 {
						color = psSkyTint([...]psRGB{{}, {255, 236, 174}, {207, 164, 246}, {254, 192, 68}}[root.flower], light.red, light.green, light.blue, light.night)
						left--
						right++
					}
					distance := float32(wy)*psCosE + float32(step)*psSinE
					for col := max(left, 0); col <= min(right, psViewW-1); col++ {
						index := row*psViewW + col
						if distance < depth[index] {
							continue
						}
						if ridge && !e.backdrop.meadow[index] {
							continue
						}
						if !ridge && e.depth[index] == psWaterDepth {
							continue
						}
						depth[index] = distance
						offset := index * 4
						pix[offset], pix[offset+1], pix[offset+2] = color.R, color.G, color.B
					}
				}
			}
		}
	}
}
