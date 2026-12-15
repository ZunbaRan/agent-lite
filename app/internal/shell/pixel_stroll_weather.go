package shell

// Keep "rain" for light rain so existing rooms still recognize the old mode.
var psWeather = map[string]struct {
	label, next string
	rain        float32
}{
	"sunny":      {"晴天", "breeze", 0},
	"breeze":     {"微风", "wind", 0},
	"wind":       {"大风", "rain", 0},
	"rain":       {"小雨", "heavy_rain", 0.38},
	"heavy_rain": {"大雨", "sunny", 1},
}

func (e *psEngine) nextWeather() {
	e.weatherMode = psWeather[e.weatherMode].next
	switch e.weatherMode {
	case "breeze":
		e.weatherTimer = 9 * float32(5+int(e.randF()*3))
	case "wind":
		e.weatherTimer = 6 * float32(4+int(e.randF()*3))
	case "rain":
		e.weatherTimer = 34 + 18*e.randF()
	case "heavy_rain":
		e.weatherTimer = 16 + 12*e.randF()
	default:
		e.weatherMode = "sunny"
		e.weatherTimer = 56 + 24*e.randF()
	}
}

// Windy spells contain whole gust cycles, each starting and ending in still
// air. Use the shared weather countdown, not each player's local animation time.
func psGust(mode string, remaining float32) float32 {
	var period, peak float32
	switch mode {
	case "breeze":
		period, peak = 9, 0.66
	case "wind":
		period, peak = 6, 1.32
	default:
		return 0
	}
	cycle := int(remaining / period)
	elapsed := period - (remaining - float32(cycle)*period)
	start := 0.5 + 0.8*psHash2F(cycle, 1)
	duration := 3.1 + 1.1*psHash2F(cycle, 2)
	t := (elapsed - start) / duration
	if t <= 0 || t >= 1 {
		return 0
	}
	// A short build-up followed by a slower release, with no reverse swing.
	bend := min(t/0.4, (1-t)/0.6)
	return peak * (0.8 + 0.2*psHash2F(cycle, 3)) * bend * bend * (3 - 2*bend)
}

func (e *psEngine) stepWeather(dt float32) {
	e.weatherTimer -= dt
	if e.weatherTimer <= 0 {
		e.nextWeather()
	}
	e.gust = psGust(e.weatherMode, e.weatherTimer)
	target := psWeather[e.weatherMode].rain
	e.rainIntensity += (target - e.rainIntensity) * min(1, dt*1.15)
	if e.rainIntensity < 0.04 {
		return
	}

	// Wrap horizontally so slanted showers don't leave a dry strip on the left.
	for i := range e.rainDrops {
		rd := &e.rainDrops[i]
		fall := rd.speed * (0.59 + 0.67*e.rainIntensity) * dt
		rd.sx += fall * e.rainSlant()
		rd.sy += fall
		if rd.sx > psViewW {
			rd.sx -= psViewW
		}
		if rd.sy > psViewH {
			rd.sx = e.randF() * psViewW
			rd.sy = -16 - e.randF()*24
		}
	}
	if target > 0 {
		e.rainWaterCD -= dt
		if e.rainWaterCD <= 0 {
			e.rainWaterCD = 3.0
			for i := range e.farmPlots {
				fp := &e.farmPlots[i]
				if fp.CropIdx >= 0 && !fp.Watered {
					fp.Watered = true
					if fp.Stage < 2 && fp.GrowTimer <= 0 {
						fp.GrowTimer = 3.8 + e.randF()*2.5
					}
				}
			}
		}
	}
	if e.scene == "" && len(e.ripples) < 32 && e.randF() < dt*24*e.rainIntensity {
		ry := e.camY + e.randF()*psViewH
		rx := e.camX + e.randF()*psViewW
		if ry >= 16 && ry < psWorldH-16 && rx >= 16 && rx < psWorldW-16 && e.mask[int(ry)*psWorldW+int(rx)] == psMaskWater {
			e.ripples = append(e.ripples, psWaterRipple{wx: rx, wy: ry, maxAge: 0.65 + e.randF()*0.45, maxR: 6 + e.randF()*9})
		}
	}
}

func (e *psEngine) rainSlant() float32 {
	return 0.04 + 0.18*e.rainIntensity
}

// Anchor short splashes to world cells so they stay on the path as the
// camera moves. Draw before props and characters so they occlude the drops.
func (e *psEngine) renderRainSplashes(camX, camY int) {
	art := psBackdrop{pix: e.fb.Pix}
	const cell = 48
	for y := max(0, camY/cell); y*cell < camY+psViewH; y++ {
		for x := max(0, camX/cell); x*cell < camX+psViewW; x++ {
			phase := e.simTime*1.9 + psHash2F(x, y)
			tick := int(phase)
			age := (phase - float32(tick)) * 3
			if age >= 1 || psHash2F(x+tick, y+71) > e.rainIntensity {
				continue
			}
			wx := x*cell + int(psHash2(x+tick, y)%cell)
			wy := y*cell + int(psHash2(x, y+tick+9)%cell)
			if wx >= psWorldW || wy >= psWorldH || e.mask[wy*psWorldW+wx] != psMaskPath {
				continue
			}
			dx := 1 + int(3*age)
			dy := int(9 * age * (1 - age))
			alpha := (1 - age) * 0.56
			art.blend(wx-camX, wy-camY, psRGB{184, 211, 229}, alpha)
			for _, side := range []int{-1, 1} {
				art.blend(wx-camX+side*dx, wy-camY-dy, psRGB{225, 242, 255}, alpha)
			}
		}
	}
}

func (e *psEngine) renderRainStreaks() {
	art := psBackdrop{pix: e.fb.Pix}
	intensity := clampF32(e.rainIntensity, 0, 1)
	count := int(float32(len(e.rainDrops)) * intensity)
	slant := e.rainSlant()
	for _, rd := range e.rainDrops[:count] {
		steps := int(rd.length * (0.5 + 0.80*intensity))
		alpha := (0.32 + 0.29*intensity) * (rd.speed / 460)
		for i := 0; i < steps; i++ {
			x := int(rd.sx + float32(i)*slant)
			y := int(rd.sy) + i
			fade := 0.32 + 0.68*float32(i+1)/float32(steps)
			art.blend(x, y, psRGB{204, 228, 246}, alpha*fade)
		}
	}
}
