package shell

import "math"

// ==================== Q-VERSION CHIBI FARM ANIMALS CATALOG ====================
//
// 10 adorable Q-version (chibi) Kynseed-style farm animals rendered via 3-view
// embedded pixel sprites (down / right / up, with west mirrored from right):
//   - Dogs (3 breeds): 柴犬 Shiba Inu, 柯基 Corgi, 萨摩耶 Samoyed
//   - Cats (3 breeds): 橘猫 Orange Tabby, 三花猫 Calico, 黑猫 Black Cat
//   - Livestock (3):   小猪 Pig, 小羊 Sheep, 小鸡 Chick
//   - Pond Bird (1):   小鸭子 Duck (swims strictly inside the Farm Duck Pond!)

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

func psAnimalGait(kind string) (speed, stride float32) {
	switch kind {
	case "chick":
		return 42, 11
	case "duck":
		return 24, 23
	case "pig", "sheep":
		return 28, 21
	case "cat_orange", "cat_black", "cat_calico":
		return 32, 18
	default:
		return 36, 16
	}
}

type psAnimalPoses struct {
	rest, breathe *psSprite
	walk          [8]*psSprite
}

func psBakeAnimalPoses(src *psSprite, side bool, def psAnimalDef) psAnimalPoses {
	chick := def.Kind == "chick"
	poses := psAnimalPoses{rest: src}
	if src == nil {
		return poses
	}
	legHeight := max(3, src.h/5)
	var touchesGround [2]bool
	for col := 0; col < src.w; col++ {
		if src.pix[((src.h-1)*src.w+col)*4+3] != 0 {
			half := 0
			if col >= src.w/2 {
				half = 1
			}
			touchesGround[half] = true
		}
	}
	pose := func(swing, lift, nod float32) *psSprite {
		frame := &psSprite{w: src.w + 4, h: src.h + 1}
		frame.pix = make([]byte, frame.w*frame.h*4)
		for row := 0; row < frame.h; row++ {
			height := src.h - row
			headWeight := max(0, float32(height)/float32(src.h)-0.35) * 1.7
			legWeight := max(0, 1-float32(height)/float32(legHeight))
			for col := 0; col < frame.w; col++ {
				srcCol, srcRow := col-2, row-1
				half, sign := 1, float32(1)
				if srcCol < src.w/2 {
					half, sign = 0, -1
				}
				srcRow += int(math.Round(float64(nod * headWeight)))
				if def.InPond {
					srcCol -= int(math.Round(float64(swing * headWeight)))
				} else if chick && side && height < 2 {
					if height == 0 {
						toe := src.w/2 + int(math.Round(float64(swing)))
						if srcCol < toe-1 || srcCol > toe {
							continue
						}
						srcCol = src.w / 2
					}
				} else if height < legHeight {
					if side {
						srcCol -= int(math.Round(float64(sign * swing * legWeight * 1.8)))
					}
					srcRow += int(math.Round(float64(max(0, sign*lift) * legWeight * 1.8)))
					if height == 0 && sign*lift < 0 && !touchesGround[half] {
						srcRow--
					}
				} else if !side {
					srcCol -= int(math.Round(float64(swing * headWeight)))
				}
				if srcCol < 0 || srcCol >= src.w || srcRow < 0 || srcRow >= src.h {
					continue
				}
				dst := (row*frame.w + col) * 4
				offset := (srcRow*src.w + srcCol) * 4
				copy(frame.pix[dst:dst+4], src.pix[offset:offset+4])
			}
		}
		return frame
	}
	poses.breathe = pose(0, 0, 1)
	for index := range poses.walk {
		angle := float32(index) * (math.Pi / 4)
		nod := -0.85 * psFastCos(angle*2)
		if def.InPond {
			nod = psFastSin(angle)
		}
		poses.walk[index] = pose(psFastSin(angle), psFastCos(angle), nod)
	}
	return poses
}

func (e *psEngine) renderDuckWake(camX, camY int, duck *psFarmAnimal, night float32) {
	forwardX, forwardY := psFastCos(duck.Facing), psFastSin(duck.Facing)
	for _, side := range []float32{-1, 1} {
		for trail := 0; trail < 24; trail++ {
			dist := float32(trail)
			width := side * (6 + dist*0.38 + psFastSin(dist*0.5-e.simTime*5))
			worldX := int(duck.WX - forwardX*dist - forwardY*width + 0.5)
			worldY := int(duck.WY - 3 - forwardY*dist + forwardX*width*0.7 + 0.5)
			if worldX < camX || worldY < camY || worldX >= camX+psViewW || worldY >= camY+psViewH || worldX < 0 || worldX >= psWorldW || worldY < 0 || worldY >= psWorldH || e.mask[worldY*psWorldW+worldX] != psMaskWater {
				continue
			}
			foam := max(0, 0.45+0.4*psFastSin(dist*0.7-e.simTime*6)) * (1 - dist/24) * duck.pace * (1 - night*0.7)
			offset := ((worldY-camY)*psViewW + worldX - camX) * 4
			for channel, target := range [3]float32{212, 250, 239} {
				base := float32(e.fb.Pix[offset+channel])
				e.fb.Pix[offset+channel] = uint8(base + (target-base)*foam)
			}
		}
	}
}

func psAnimalDefByKind(kind string) psAnimalDef {
	for _, d := range psAnimalCatalog {
		if d.Kind == kind {
			return d
		}
	}
	return psAnimalCatalog[0]
}
