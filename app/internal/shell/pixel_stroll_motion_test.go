package shell

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

func TestPixelStrollTerraceApproaches(t *testing.T) {
	engine := newPixelStrollEngine()
	engine.setVillagerAI(false)
	for _, center := range []int{990, 1372} {
		for row := 211; row <= 355; row++ {
			if !engine.canWalk(float32(center), float32(row)) {
				t.Fatalf("stair blocked at %d,%d", center, row)
			}
		}
		engine.arrive("", psPoint{float32(center), 355})
		engine.approach("", float32(center), 211)
		for range 160 {
			engine.step(1.0/60, 0, 0)
		}
		if engine.playerY > 217 || engine.playerY < 200 {
			t.Fatalf("stopped on stairs at %.1f", engine.playerY)
		}
		engine.render()
	}
	if engine.canWalk(1160, 284) {
		t.Fatal("player walked through cliff")
	}
}

func TestPixelStrollStraightCamera(t *testing.T) {
	eng := newPixelStrollEngine()
	eng.setVillagerAI(false)
	for _, point := range []psPoint{{38, 68}, {2358, 68}, {38, 1205}, {2358, 1205}, {990, 331}, {1372, 228}, {1172, 244}, {2236, 981}, {1631, 530}} {
		eng.arrive("", point)
		eng.render()
		sx, sy := eng.screenAt(point.x, point.y)
		if sx < 0 || sy < 0 || sx >= psViewW || sy >= psViewH {
			t.Fatalf("player offscreen %v: %.1f %.1f", point, sx, sy)
		}
		for row := 0; row < psViewH; row += 19 {
			for col := 0; col < psViewW; col += 23 {
				wx, wy := eng.pickGround(float32(col), float32(row))
				px, py := eng.screenAt(wx, wy)
				if wx != eng.camX+float32(col) || wy != eng.camY+float32(row) || px != float32(col) || py != float32(row) {
					t.Fatalf("projection mismatch at %d %d", col, row)
				}
				if eng.fb.Pix[(row*psViewW+col)*4+3] != 255 {
					t.Fatalf("unpainted area at %d %d", col, row)
				}
			}
		}
	}
	eng.travel("plaza")
	gate, _ := eng.stop("tavern")
	sx, sy := eng.screenAt(gate.x, gate.y)
	eng.clickWorld(sx, sy-74)
	if eng.pendingVisit != "tavern" {
		t.Fatalf("missed inn roof: %s", eng.pendingVisit)
	}
	eng.travel("ridge")
	if eng.camX != 0 || eng.camY != 0 {
		t.Fatal("town projection leaked to a different map")
	}
}

func TestPixelStrollCanopyWind(t *testing.T) {
	eng := newPixelStrollEngine()
	eng.travel("ridge")
	tree := psGetSprite("pine_tall")
	original := bytes.Clone(tree.pix)
	sample := func(seconds float32) []byte {
		clear(eng.fb.Pix)
		clear(eng.depth)
		eng.simTime = seconds
		eng.gust = psGust(eng.weatherMode, 9-seconds)
		wind, _, _ := eng.breezeAt(460, 310)
		eng.renderSprite(0, 0, tree, 460, 310, psSpriteOpts{canopy: true, swayStart: 0.31, swayPx: wind * 2.7, tintR: 1, tintG: 1, tintB: 1})
		return bytes.Clone(eng.fb.Pix)
	}
	eng.weatherMode = "breeze"
	first, second := sample(6), sample(2.4)
	if !bytes.Equal(first, sample(8)) {
		t.Fatal("canopy moved in still air")
	}
	line := (310 - tree.h/5) * psViewW * 4
	if bytes.Equal(first[:line], second[:line]) || !bytes.Equal(first[line:], second[line:]) || !bytes.Equal(original, tree.pix) {
		t.Fatal("wind should move foliage but keep trunk and atlas intact")
	}
}

func TestPixelStrollSharedBreeze(t *testing.T) {
	for _, weather := range []string{"breeze", "wind"} {
		eng := &psEngine{weatherMode: weather, weatherTimer: 36}
		var peak float32
		rest, moving := 0, 0
		var prevWind, prevLean float32
		for frame := range 1200 {
			eng.stepWeather(1.0 / 60)
			peak = max(peak, eng.gust)
			wind, _, _ := eng.breezeAt(1076, 152)
			_, lean, _ := eng.meadowMotion(psGrassBlade{wx: 1670, wy: 395, height: 16, phase: 4, flower: 1})
			if wind < 0 || wind > 1.33 || lean < 0 || lean > 0.36 || (wind-prevWind)*(lean-prevLean) < -1e-8 {
				t.Fatalf("%s frame %d: tree %.4f, grass %.4f", weather, frame, wind, lean)
			}
			if wind == 0 {
				rest++
				if lean != float32(0.09) {
					t.Fatal("grass moved during a lull")
				}
			} else if wind > 0.2 {
				moving++
			}
			prevWind, prevLean = wind, lean
		}
		if weather == "breeze" && peak > 0.67 || weather == "wind" && peak < 1.0 {
			t.Fatalf("unexpected %s peak %.3f", weather, peak)
		}
		if rest < 240 || moving < 120 {
			t.Fatalf("%s: expected both pauses and gusts, got %d and %d frames", weather, rest, moving)
		}
	}
}

func TestPixelStrollWeatherCycle(t *testing.T) {
	e := newPixelStrollEngine()
	var drops int
	for _, want := range []struct{ mode, label string }{
		{"breeze", "微风"}, {"wind", "大风"}, {"rain", "小雨"}, {"heavy_rain", "大雨"}, {"sunny", "晴天"},
	} {
		e.weatherTimer = 0.01
		e.stepWeather(0.02)
		if e.weatherMode != want.mode || !strings.HasSuffix(e.weatherDisplayLabel(), want.label) || e.gust != 0 {
			t.Fatalf("bad transition to %s: %q, gust %.3f", want.mode, e.weatherDisplayLabel(), e.gust)
		}
		if want.mode == "wind" || want.mode == "breeze" {
			continue
		}
		e.farmPlots[0].CropIdx = 0
		e.farmPlots[0].Watered = false
		for range 120 {
			e.stepWeather(0.05)
			if e.gust != 0 {
				t.Fatalf("unexpected gust in %s", want.mode)
			}
		}
		if e.farmPlots[0].Watered != (want.mode != "sunny") {
			t.Fatalf("wrong watering in %s", want.mode)
		}
		clear(e.fb.Pix)
		e.renderRainStreaks()
		drawn := bytes.Count(e.fb.Pix, []byte{255})
		switch want.mode {
		case "rain":
			if drawn == 0 {
				t.Fatal("missing drizzle")
			}
			drops = drawn
		case "heavy_rain":
			if drawn < 2*drops {
				t.Fatalf("rain coverage %d, heavy %d", drops, drawn)
			}
		case "sunny":
			if drawn != 0 {
				t.Fatal("rain did not clear")
			}
		}
	}
}

func TestPixelStrollContactShade(t *testing.T) {
	eng := newPixelStrollEngine()
	for _, p := range eng.props {
		if !p.isBuilding() && p.kind != "truck" {
			continue
		}
		for _, daylight := range []float32{0, 1} {
			for i := range eng.fb.Pix {
				eng.fb.Pix[i] = 200
			}
			eng.renderFoundation(int(p.footX)-200, int(p.footY)-180, p, daylight)
			sp := p.sprite
			for col := 5; col < sp.w-5; col++ {
				for up := 0; up <= sp.h/4; up++ {
					if sp.pix[((sp.h-1-up)*sp.w+col)*4+3] < 128 {
						continue
					}
					index := ((181-up)*psViewW + 200 - sp.w/2 + col) * 4
					if eng.fb.Pix[index] >= 200 || eng.fb.Pix[index+3] != 200 {
						t.Fatalf("missing contact at %s col %d, daylight %.0f", p.kind, col, daylight)
					}
					break
				}
			}
		}
	}
}

func TestPixelStrollMeadowPressure(t *testing.T) {
	engine := newPixelStrollEngine()
	engine.travel("ridge")
	engine.playerX, engine.playerY = 600, 453
	engine.triggerWave()
	engine.simTime = 0.6
	push, _, glint := engine.meadowPressure(683, 453)
	if push < 0.4 || glint < 0.3 {
		t.Fatalf("no wave at moving front: %.2f %.2f", push, glint)
	}
	_, press, _ := engine.meadowPressure(660, 453)
	if press < 0.4 {
		t.Fatal("grass did not fold behind front")
	}
	engine.leaveTrail()
	_, press, _ = engine.meadowPressure(600, 453)
	if press < 0.4 {
		t.Fatal("footprint lost")
	}
	engine.simTime = 2
	if push, press, glint = engine.meadowPressure(600, 453); push != 0 || press != 0 || glint != 0 {
		t.Fatal("grass did not rebound")
	}
	engine.render()
	if len(engine.backdrop.tufts) == 0 {
		t.Fatal("no wind field")
	}
	tall := 0
	for _, band := range engine.backdrop.tufts {
		for _, tuft := range band {
			if !engine.backdrop.meadow[int(tuft.wy)*psViewW+int(tuft.wx)] {
				t.Fatal("grass on scenery")
			}
			if tuft.height >= 11 {
				tall++
			}
		}
	}
	if tall < 800 {
		t.Fatalf("only %d full-height grass clumps", tall)
	}
}

func TestPixelStrollAnimalFootwork(t *testing.T) {
	for _, def := range psAnimalCatalog {
		for _, direction := range []string{"down", "right", "up"} {
			sprite := psGetSprite("animal_" + def.Kind + "_" + direction)
			original := bytes.Clone(sprite.pix)
			poses := psBakeAnimalPoses(sprite, direction == "right", def)
			if !bytes.Equal(original, sprite.pix) {
				t.Fatalf("%s %s mutated shared atlas", def.Kind, direction)
			}
			positions := map[string]bool{}
			for _, frame := range poses.walk {
				start := (frame.h - 3) * frame.w * 4
				feet := frame.pix[start:]
				grounded := false
				for offset := len(frame.pix) - frame.w*4 + 3; offset < len(frame.pix); offset += 4 {
					if frame.pix[offset] != 0 {
						grounded = true
						break
					}
				}
				if !def.InPond && !grounded {
					t.Fatalf("%s %s lifted both feet", def.Kind, direction)
				}
				if def.InPond {
					positions[string(frame.pix)] = true
				} else {
					positions[string(feet)] = true
				}
			}
			if len(positions) < 2 {
				t.Errorf("%s %s has no distinct strides", def.Kind, direction)
			}
		}
	}
}

func TestPixelStrollGaitFollowsDistance(t *testing.T) {
	eng := newPixelStrollEngine()
	animal := eng.animals[0]
	animal.TargetX = animal.WX + 45
	start := animal.WX
	_, stride := psAnimalGait(animal.Kind)
	for range 20 {
		eng.step(1.0/60, 0, 0)
	}
	if animal.WX <= start || math.Abs(float64(animal.WalkPhase*stride-(animal.WX-start))) > 0.01 {
		t.Fatalf("phase %f does not match distance %f", animal.WalkPhase, animal.WX-start)
	}
	phase := animal.WalkPhase
	eng.petAnimal(0)
	eng.step(1.0/60, 0, 0)
	if animal.WalkPhase != phase || animal.pace != 0 {
		t.Fatal("animal kept walking during petting")
	}
}

func TestPixelStrollWakeClipsToShore(t *testing.T) {
	eng := newPixelStrollEngine()
	duck := &psFarmAnimal{WX: 236, WY: 932, Facing: 0, pace: 1, InPond: true}
	for eng.mask[int(duck.WY)*psWorldW+int(duck.WX)] == psMaskWater {
		duck.WX++
	}
	eng.camX, eng.camY = 0, 700
	eng.clampCamera()
	eng.renderDuckWake(0, 700, duck, 0)
	wet := false
	for row := 0; row < psViewH; row++ {
		for col := 0; col < psViewW; col++ {
			if eng.fb.Pix[(row*psViewW+col)*4] != 0 {
				wet = true
				wx, wy := col, row+700
				if wx < 0 || wx >= psWorldW || wy < 0 || wy >= psWorldH || eng.mask[wy*psWorldW+wx] != psMaskWater {
					t.Fatalf("wake on shore at %d,%d", wx, wy)
				}
			}
		}
	}
	if !wet {
		t.Fatal("missing duck wake")
	}
}

func TestPixelStrollBrokenWaterHighlights(t *testing.T) {
	var sparkles, changed int
	for row := 550; row < 630; row++ {
		run := 0
		for col := 1840; col < 1920; col++ {
			_, foam := psWaterLight(float32(col), float32(row), 0, 4)
			_, next := psWaterLight(float32(col), float32(row), 0.3, 4)
			if foam > 0.25 {
				sparkles++
				run++
				if run >= 8 {
					t.Fatalf("continuous water stripe at %d,%d", col, row)
				}
			} else {
				run = 0
			}
			if (foam > 0.25) != (next > 0.25) {
				changed++
			}
		}
	}
	if sparkles == 0 || changed == 0 {
		t.Fatal("water has no moving highlights")
	}
}
