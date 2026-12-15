package pixelart

import "image/color"

// Named Kynseed spring role colors used by both ground baking and the master palette.
var (
	// Grass
	GrassDeep   = color.RGBA{0x24, 0x49, 0x3F, 0xFF}
	GrassShadow = color.RGBA{0x3E, 0x6B, 0x3A, 0xFF}
	GrassMid    = color.RGBA{0x6F, 0xA0, 0x3C, 0xFF}
	GrassLight  = color.RGBA{0x9C, 0xC2, 0x4A, 0xFF}
	GrassHi     = color.RGBA{0xC9, 0xDE, 0x6A, 0xFF}

	// Dirt roads & pebbles
	DirtRim     = color.RGBA{0x8C, 0x5E, 0x34, 0xFF}
	DirtMid     = color.RGBA{0xB0, 0x7E, 0x45, 0xFF}
	DirtBase    = color.RGBA{0xC9, 0x9A, 0x5B, 0xFF}
	DirtHi      = color.RGBA{0xE2, 0xBC, 0x7E, 0xFF}
	PebbleDark  = color.RGBA{0x6E, 0x62, 0x5A, 0xFF}
	PebbleMid   = color.RGBA{0xA7, 0x9B, 0x8A, 0xFF}
	PebbleLight = color.RGBA{0xD8, 0xCF, 0xC0, 0xFF}

	// Cobblestone
	Mortar  = color.RGBA{0x5E, 0x52, 0x48, 0xFF}
	Stone1  = color.RGBA{0x8E, 0x84, 0x73, 0xFF}
	Stone2  = color.RGBA{0xA3, 0x98, 0x85, 0xFF}
	Stone3  = color.RGBA{0xB8, 0xAE, 0x9C, 0xFF}
	StoneHi = color.RGBA{0xD6, 0xCD, 0xBB, 0xFF}

	// Wood planks
	PlankSeam = color.RGBA{0x5E, 0x3B, 0x26, 0xFF}
	Plank1    = color.RGBA{0xA0, 0x6F, 0x42, 0xFF}
	Plank2    = color.RGBA{0xB9, 0x85, 0x52, 0xFF}
	PlankHi   = color.RGBA{0xD7, 0xA5, 0x6C, 0xFF}

	// Tilled soil (dry & wet)
	SoilDryFurrow = color.RGBA{0x5A, 0x37, 0x24, 0xFF}
	SoilDryBase   = color.RGBA{0x7A, 0x4E, 0x32, 0xFF}
	SoilDryRidge  = color.RGBA{0x94, 0x61, 0x40, 0xFF}
	SoilWetFurrow = color.RGBA{0x38, 0x23, 0x1A, 0xFF}
	SoilWetBase   = color.RGBA{0x4E, 0x33, 0x26, 0xFF}
	SoilWetRidge  = color.RGBA{0x63, 0x41, 0x2F, 0xFF}

	// Water (mint-teal) & sandy shore
	WaterDeep    = color.RGBA{0x2D, 0x7F, 0x86, 0xFF}
	WaterMid     = color.RGBA{0x3F, 0xA3, 0xA0, 0xFF}
	WaterShallow = color.RGBA{0x6C, 0xC4, 0xB0, 0xFF}
	Foam         = color.RGBA{0xCF, 0xF2, 0xE2, 0xFF}
	Sand         = color.RGBA{0xD9, 0xC0, 0x8A, 0xFF}

	// Cliff rocks
	CliffDark  = color.RGBA{0x45, 0x32, 0x1F, 0xFF}
	CliffMid   = color.RGBA{0x6A, 0x4F, 0x33, 0xFF}
	CliffLight = color.RGBA{0x8A, 0x6C, 0x45, 0xFF}
	CliffHi    = color.RGBA{0xA8, 0x8A, 0x5C, 0xFF}

	// Meadow flowers
	FlowerCream    = color.RGBA{0xF6, 0xF1, 0xE3, 0xFF}
	FlowerLavender = color.RGBA{0xB7, 0x9B, 0xE0, 0xFF}
	FlowerGold     = color.RGBA{0xF4, 0xD3, 0x5E, 0xFF}
	FlowerPink     = color.RGBA{0xF2, 0x9B, 0xB8, 0xFF}

	// Outline & near-white highlight
	Outline   = color.RGBA{0x2E, 0x22, 0x30, 0xFF}
	NearWhite = color.RGBA{0xFF, 0xF8, 0xEC, 0xFF}

	// Emissive window/lamp glow
	GlowLight = color.RGBA{0xFF, 0xE3, 0x8A, 0xFF}
	GlowMid   = color.RGBA{0xFF, 0xC1, 0x4D, 0xFF}
	GlowWarm  = color.RGBA{0xF7, 0x9A, 0x3A, 0xFF}

	// Skin tones
	SkinLight  = color.RGBA{0xF6, 0xCD, 0xA8, 0xFF}
	SkinMid    = color.RGBA{0xE0, 0xA4, 0x7E, 0xFF}
	SkinShadow = color.RGBA{0xB8, 0x77, 0x5A, 0xFF}
)

// FixedRoleColors lists the curated Kynseed spring role colors (without index 0 transparent).
var FixedRoleColors = []color.RGBA{
	GrassDeep, GrassShadow, GrassMid, GrassLight, GrassHi,
	DirtRim, DirtMid, DirtBase, DirtHi, PebbleDark, PebbleMid, PebbleLight,
	Mortar, Stone1, Stone2, Stone3, StoneHi,
	PlankSeam, Plank1, Plank2, PlankHi,
	SoilDryFurrow, SoilDryBase, SoilDryRidge, SoilWetFurrow, SoilWetBase, SoilWetRidge,
	WaterDeep, WaterMid, WaterShallow, Foam, Sand,
	CliffDark, CliffMid, CliffLight, CliffHi,
	FlowerCream, FlowerLavender, FlowerGold, FlowerPink,
	Outline, NearWhite,
	GlowLight, GlowMid, GlowWarm,
	SkinLight, SkinMid, SkinShadow,
}

// MasterPalette holds all palette colors: index 0 is transparent, followed by
// FixedRoleColors and deduplicated k-means colors from palette_gen.go (total <= 96).
var MasterPalette []color.RGBA

// MasterColorPalette is MasterPalette as a color.Palette for image.Paletted.
var MasterColorPalette color.Palette

var masterLabs []Lab

func init() {
	MasterPalette = make([]color.RGBA, 0, 96)
	MasterPalette = append(MasterPalette, color.RGBA{0, 0, 0, 0})
	MasterPalette = append(MasterPalette, FixedRoleColors...)

	masterLabs = make([]Lab, len(MasterPalette))
	for i := 1; i < len(MasterPalette); i++ {
		masterLabs[i] = RGBAToOKLab(MasterPalette[i])
	}

	// Append generated colors, deduplicating any within OKLab distance < 0.02, capping at 96.
	for _, c := range generatedPaletteColors {
		if len(MasterPalette) >= 96 {
			break
		}
		c.A = 0xFF
		lab := RGBAToOKLab(c)
		tooClose := false
		for i := 1; i < len(masterLabs); i++ {
			if Dist(lab, masterLabs[i]) < 0.02 {
				tooClose = true
				break
			}
		}
		if tooClose {
			continue
		}
		MasterPalette = append(MasterPalette, c)
		masterLabs = append(masterLabs, lab)
	}

	MasterColorPalette = make(color.Palette, len(MasterPalette))
	for i, c := range MasterPalette {
		MasterColorPalette[i] = c
	}
}
