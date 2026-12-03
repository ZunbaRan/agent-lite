package theme

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

// SeedPalette is a Material 3 Expressive per-app HCT derived color family.
// Rule (V6): every App/Plugin locks 100% of its card surfaces, active controls,
// sidecar, and blueprint board accents to ONE SeedPalette; different Apps pick
// different Seeds so the desktop stays lively, distinct, and calm.
type SeedPalette struct {
	Name        string
	Primary     ui.Color // active pill, Cookie hero, sparkline stroke, wavy bar
	OnPrimary   ui.Color // high-contrast text/icon on Primary (>= 4.5:1)
	Container   ui.Color // Clover icon fill, hover/selected soft container
	OnContainer ui.Color // text/icon on Container
	Wash        ui.Color // optional Hero-only top-right organic wash (~8-10% alpha)
	Spark       ui.Color // sparkline area fill (~22-28% alpha)
}

// Curated V6 HCT Seed IDs.
const (
	SeedSlate      = "slate"      // Mist Blue (System Console, MCP, Settings)
	SeedMoss       = "moss"       // Olive Moss (Quick Ledger, Finance, Habits)
	SeedIris       = "iris"       // Dusty Lavender (Agent Panel, Reminders, Skills)
	SeedTerracotta = "terracotta" // Warm Clay (Todos, Focus Timer)
	SeedOchre      = "ochre"      // Vintage Paper Ochre (Notes)
	SeedTeal       = "teal"       // Calm Mineral Teal (Today Dashboard, Apps)
	SeedRose       = "rose"       // Dusty Rose (Clipboard, Snippets, CRM)
)

// SeedNames lists the 7 curated Seed IDs in UI display order.
var SeedNames = []string{
	SeedSlate, SeedMoss, SeedIris, SeedTerracotta, SeedOchre, SeedTeal, SeedRose,
}

// CanonicalSeed maps an app ID, fragment prefix, or legacy tone name to one of
// the 7 curated V6 HCT Seed IDs.
func CanonicalSeed(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if i := strings.IndexByte(n, ':'); i >= 0 {
		// Check full fragment ID first for builtins like "builtin:apps".
		switch n {
		case "builtin:apps":
			return SeedTeal
		case "builtin:skills", "builtin:tasks":
			return SeedIris
		case "builtin:mcp", "builtin:settings":
			return SeedSlate
		}
		n = n[:i]
	}
	switch n {
	case SeedSlate, "blue", "settings", "mcp", "builtin", "system-console", "pinned":
		return SeedSlate
	case SeedMoss, "mint", "lime", "ledger", "habits":
		return SeedMoss
	case SeedIris, "lilac", "agent", "reminder", "reminders", "skills":
		return SeedIris
	case SeedTerracotta, "tomato", "todo", "todos", "timer", "timers":
		return SeedTerracotta
	case SeedOchre, "sun", "note", "notes":
		return SeedOchre
	case SeedTeal, "today", "apps":
		return SeedTeal
	case SeedRose, "pink", "clip", "clips", "snippet", "snippets", "crm":
		return SeedRose
	default:
		return SeedIris
	}
}

// Seed returns the active skin's Material 3 Expressive SeedPalette for name
// (accepting a Seed ID, app ID, fragment ID, or legacy tone name).
func Seed(name string) SeedPalette {
	id := CanonicalSeed(name)
	if Skin() == SkinDark {
		return darkSeed(id)
	}
	return lightSeed(id)
}

func lightSeed(id string) SeedPalette {
	switch id {
	case SeedSlate:
		return SeedPalette{
			Name:        SeedSlate,
			Primary:     ui.Hex("#435B8C"),
			OnPrimary:   PureWhite,
			Container:   ui.Hex("#E6ECF7"),
			OnContainer: ui.Hex("#27395E"),
			Wash:        ui.RGBA(67, 91, 140, 0.085),
			Spark:       ui.RGBA(67, 91, 140, 0.22),
		}
	case SeedMoss:
		return SeedPalette{
			Name:        SeedMoss,
			Primary:     ui.Hex("#55612E"),
			OnPrimary:   PureWhite,
			Container:   ui.Hex("#E7EDD6"),
			OnContainer: ui.Hex("#333C19"),
			Wash:        ui.RGBA(85, 97, 46, 0.09),
			Spark:       ui.RGBA(85, 97, 46, 0.22),
		}
	case SeedTerracotta:
		return SeedPalette{
			Name:        SeedTerracotta,
			Primary:     ui.Hex("#B8563A"),
			OnPrimary:   PureWhite,
			Container:   ui.Hex("#F9E6DF"),
			OnContainer: ui.Hex("#6E2B19"),
			Wash:        ui.RGBA(184, 86, 58, 0.085),
			Spark:       ui.RGBA(184, 86, 58, 0.22),
		}
	case SeedOchre:
		return SeedPalette{
			Name:        SeedOchre,
			Primary:     ui.Hex("#9A7228"),
			OnPrimary:   PureWhite,
			Container:   ui.Hex("#F6ECD6"),
			OnContainer: ui.Hex("#5E4311"),
			Wash:        ui.RGBA(154, 114, 40, 0.09),
			Spark:       ui.RGBA(154, 114, 40, 0.22),
		}
	case SeedTeal:
		return SeedPalette{
			Name:        SeedTeal,
			Primary:     ui.Hex("#2D7278"),
			OnPrimary:   PureWhite,
			Container:   ui.Hex("#DFEFEF"),
			OnContainer: ui.Hex("#17464A"),
			Wash:        ui.RGBA(45, 114, 120, 0.085),
			Spark:       ui.RGBA(45, 114, 120, 0.22),
		}
	case SeedRose:
		return SeedPalette{
			Name:        SeedRose,
			Primary:     ui.Hex("#9E5263"),
			OnPrimary:   PureWhite,
			Container:   ui.Hex("#F6E5E9"),
			OnContainer: ui.Hex("#602835"),
			Wash:        ui.RGBA(158, 82, 99, 0.085),
			Spark:       ui.RGBA(158, 82, 99, 0.22),
		}
	default: // SeedIris
		return SeedPalette{
			Name:        SeedIris,
			Primary:     ui.Hex("#6D5A9E"),
			OnPrimary:   PureWhite,
			Container:   ui.Hex("#ECE7F8"),
			OnContainer: ui.Hex("#3F3166"),
			Wash:        ui.RGBA(109, 90, 158, 0.085),
			Spark:       ui.RGBA(109, 90, 158, 0.22),
		}
	}
}

func darkSeed(id string) SeedPalette {
	switch id {
	case SeedSlate:
		return SeedPalette{
			Name:        SeedSlate,
			Primary:     ui.Hex("#8FAEE6"),
			OnPrimary:   ui.Hex("#14223D"),
			Container:   ui.RGBA(143, 174, 230, 0.16),
			OnContainer: ui.Hex("#C6D8FA"),
			Wash:        ui.RGBA(143, 174, 230, 0.10),
			Spark:       ui.RGBA(143, 174, 230, 0.28),
		}
	case SeedMoss:
		return SeedPalette{
			Name:        SeedMoss,
			Primary:     ui.Hex("#B4C87B"),
			OnPrimary:   ui.Hex("#212A0D"),
			Container:   ui.RGBA(180, 200, 123, 0.16),
			OnContainer: ui.Hex("#D8E6AF"),
			Wash:        ui.RGBA(180, 200, 123, 0.10),
			Spark:       ui.RGBA(180, 200, 123, 0.28),
		}
	case SeedTerracotta:
		return SeedPalette{
			Name:        SeedTerracotta,
			Primary:     ui.Hex("#F09C82"),
			OnPrimary:   ui.Hex("#3D160B"),
			Container:   ui.RGBA(240, 156, 130, 0.16),
			OnContainer: ui.Hex("#FAD0C3"),
			Wash:        ui.RGBA(240, 156, 130, 0.10),
			Spark:       ui.RGBA(240, 156, 130, 0.28),
		}
	case SeedOchre:
		return SeedPalette{
			Name:        SeedOchre,
			Primary:     ui.Hex("#E4BD73"),
			OnPrimary:   ui.Hex("#362506"),
			Container:   ui.RGBA(228, 189, 115, 0.16),
			OnContainer: ui.Hex("#F5DFB0"),
			Wash:        ui.RGBA(228, 189, 115, 0.10),
			Spark:       ui.RGBA(228, 189, 115, 0.28),
		}
	case SeedTeal:
		return SeedPalette{
			Name:        SeedTeal,
			Primary:     ui.Hex("#79C7CE"),
			OnPrimary:   ui.Hex("#0D2E31"),
			Container:   ui.RGBA(121, 199, 206, 0.16),
			OnContainer: ui.Hex("#BCE7EB"),
			Wash:        ui.RGBA(121, 199, 206, 0.10),
			Spark:       ui.RGBA(121, 199, 206, 0.28),
		}
	case SeedRose:
		return SeedPalette{
			Name:        SeedRose,
			Primary:     ui.Hex("#E89CAD"),
			OnPrimary:   ui.Hex("#3A141E"),
			Container:   ui.RGBA(232, 156, 173, 0.16),
			OnContainer: ui.Hex("#F8CBD5"),
			Wash:        ui.RGBA(232, 156, 173, 0.10),
			Spark:       ui.RGBA(232, 156, 173, 0.28),
		}
	default: // SeedIris
		return SeedPalette{
			Name:        SeedIris,
			Primary:     ui.Hex("#C4B3F2"),
			OnPrimary:   ui.Hex("#241942"),
			Container:   ui.RGBA(196, 179, 242, 0.16),
			OnContainer: ui.Hex("#E0D5FA"),
			Wash:        ui.RGBA(196, 179, 242, 0.10),
			Spark:       ui.RGBA(196, 179, 242, 0.28),
		}
	}
}
