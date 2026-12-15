package shell

import (
	"math"

	"agentlite/internal/pixelart"
)

type psCrownLobe struct {
	centerX, centerY int
	radiusX, radiusY int
}

func (e *psEngine) renderTreeShade(camX, camY int, tree *psProp, daylight float32) {
	wind, _, _ := e.breezeAt(tree.footX, tree.footY)
	px, py := int(tree.footX+wind*1.5+0.5), int(tree.footY)
	centerX, centerY := px+9-camX, py-camY
	radius := tree.sprite.w / 2
	for row := max(0, centerY-radius/2); row <= min(psViewH-1, centerY+radius/2); row++ {
		dy := (row - centerY) * 2
		for col := max(0, centerX-radius); col <= min(psViewW-1, centerX+radius); col++ {
			dx := col - centerX
			power := 1 - float32(dx*dx+dy*dy)/float32(radius*radius)
			if power <= 0 {
				continue
			}
			patch := psHash2F((camX+col)/4, (camY+row)/3)
			strength := daylight * min(1, power*2) * (0.18 + 0.23*patch)
			offset := (row*psViewW + col) * 4
			pix := e.fb.Pix[offset : offset+3]
			pix[0] = uint8(float32(pix[0]) * (1 - strength))
			pix[1] = uint8(float32(pix[1]) * (1 - strength*0.78))
			pix[2] = uint8(float32(pix[2]) * (1 - strength*0.24))
		}
	}
}

func psBroadleaf(kind string, seed int) *psSprite {
	trunk := psGetSprite("sakura_big")
	tree := &psSprite{w: 108, h: 110, pix: make([]byte, 108*110*4)}
	put := func(col, row int, color psRGB) {
		if col < 0 || col >= tree.w || row < 0 || row >= tree.h {
			return
		}
		offset := (row*tree.w + col) * 4
		tree.pix[offset], tree.pix[offset+1], tree.pix[offset+2], tree.pix[offset+3] = color.R, color.G, color.B, 255
	}
	for row := 63; row < trunk.h; row++ {
		for col := 30; col < trunk.w-30; col++ {
			offset := (row*trunk.w + col) * 4
			if trunk.pix[offset+3] != 0 {
				put(col+(tree.w-trunk.w)/2, row+tree.h-trunk.h, psRGB{trunk.pix[offset], trunk.pix[offset+1], trunk.pix[offset+2]})
			}
		}
	}
	colors := [...]psRGB{
		psCol(pixelart.Outline), {43, 54, 61}, {37, 81, 65}, {47, 111, 68},
		{76, 144, 65}, {125, 173, 63}, {170, 199, 76}, psCol(pixelart.GrassHi),
	}
	lobes := []psCrownLobe{
		{54, 57, 34, 23}, {26, 56, 22, 17}, {81, 53, 22, 21},
		{32, 36, 23, 20}, {70, 32, 23, 20}, {55, 48, 25, 20}, {49, 24, 22, 18},
	}
	switch kind {
	case "maple":
		colors = [8]psRGB{
			psCol(pixelart.Outline), {74, 44, 65}, {126, 60, 59}, {170, 81, 50},
			{210, 112, 49}, {236, 150, 53}, {255, 191, 72}, {255, 224, 129},
		}
		lobes = []psCrownLobe{
			{54, 60, 27, 18}, {29, 59, 19, 13}, {78, 57, 18, 14}, {67, 44, 20, 14},
			{39, 43, 21, 16}, {55, 54, 17, 15}, {54, 30, 19, 16}, {51, 17, 12, 13},
		}
	case "willow":
		colors = [8]psRGB{
			psCol(pixelart.Outline), {38, 57, 62}, {36, 85, 64}, {55, 123, 76},
			{81, 149, 72}, {132, 177, 82}, {172, 202, 93}, {214, 226, 119},
		}
		lobes = []psCrownLobe{
			{54, 56, 28, 22}, {28, 56, 17, 25}, {80, 54, 17, 24},
			{38, 41, 18, 23}, {67, 40, 18, 24}, {54, 30, 17, 19},
		}
	}
	for index, lobe := range lobes {
		salt := index*127 + seed*53
		lobe.centerX += int(psHash2(salt, 13)%7) - 3
		lobe.centerY += int(psHash2(salt, 41)%5) - 2
		for row := -lobe.radiusY - 4; row <= lobe.radiusY+4; row++ {
			for col := -lobe.radiusX - 4; col <= lobe.radiusX+4; col++ {
				localX, localY := col+70+salt, row+50
				dx, dy := float32(col)/float32(lobe.radiusX), float32(row)/float32(lobe.radiusY)
				cluster := psSmoothNoise(localX, localY, 5) - 0.5
				leaf := psSmoothNoise(localX, localY, 2) - 0.5
				dist := dx*dx + dy*dy + 0.55*cluster + 0.21*leaf
				if dist > 1.09 {
					continue
				}
				tone := 4.6 - dx*1.05 - dy*2.3 - dist*1.5 + cluster*3.1 + leaf*3.4
				shade := max(1, min(7, int(tone)))
				if dist > 0.97 {
					shade = 0
				}
				put(lobe.centerX+col, lobe.centerY+row, colors[shade])
			}
		}
	}
	if kind == "willow" {
		for col := 14; col < 95; col += 3 {
			start := 28 + int(psHash2(col, seed)%19)
			length := 21 + int(psHash2(seed, col)%24)
			if col >= 39 && col < 69 {
				length -= 12
			}
			for step := 0; step < length; step++ {
				leafX := col + int(math.Round(float64(psFastSin(float32(step)*0.21+float32(col))*1.4)))
				shade := 3 + int(psHash2(col, step/4)%4)
				put(leafX, start+step, colors[shade-2])
				if step%4 != 0 {
					put(leafX-1, start+step, colors[shade])
				}
			}
		}
	}
	return tree
}
