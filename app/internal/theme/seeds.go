package theme

import (
	"strings"

	s "github.com/egoist/mygo/style"
)

// SeedPalette is a Material 3 Expressive per-app HCT derived color family.
// Rule (V6): every App/Plugin locks 100% of its card surfaces, active controls,
// sidecar, and blueprint board accents to ONE SeedPalette; different Apps pick
// different Seeds so the desktop stays lively, distinct, and calm.
type SeedPalette struct {
	Name        string
	Primary     s.Color // active pill, Cookie hero, sparkline stroke, wavy bar
	OnPrimary   s.Color // high-contrast text/icon on Primary (>= 4.5:1)
	Container   s.Color // Clover icon fill, hover/selected soft container
	OnContainer s.Color // text/icon on Container
	Wash        s.Color // optional Hero-only top-right organic wash (~8-10% alpha)
	Spark       s.Color // sparkline area fill (~22-28% alpha)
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
			Primary:     s.Hex("#335CBD"),
			OnPrimary:   PureWhite,
			Container:   s.Hex("#DAE2FF"),
			OnContainer: s.Hex("#1E3F8E"),
			Wash:        s.RGBA(51, 92, 189, 0.085),
			Spark:       s.RGBA(51, 92, 189, 0.22),
		}
	case SeedMoss:
		return SeedPalette{
			Name:        SeedMoss,
			Primary:     s.Hex("#55612E"),
			OnPrimary:   PureWhite,
			Container:   s.Hex("#E7EDD6"),
			OnContainer: s.Hex("#333C19"),
			Wash:        s.RGBA(85, 97, 46, 0.09),
			Spark:       s.RGBA(85, 97, 46, 0.22),
		}
	case SeedTerracotta:
		return SeedPalette{
			Name:        SeedTerracotta,
			Primary:     s.Hex("#B8563A"),
			OnPrimary:   PureWhite,
			Container:   s.Hex("#F9E6DF"),
			OnContainer: s.Hex("#6E2B19"),
			Wash:        s.RGBA(184, 86, 58, 0.085),
			Spark:       s.RGBA(184, 86, 58, 0.22),
		}
	case SeedOchre:
		return SeedPalette{
			Name:        SeedOchre,
			Primary:     s.Hex("#916B23"), // WCAG AA >= 4.5:1 on PureWhite
			OnPrimary:   PureWhite,
			Container:   s.Hex("#F6ECD6"),
			OnContainer: s.Hex("#5E4311"),
			Wash:        s.RGBA(145, 107, 35, 0.09),
			Spark:       s.RGBA(145, 107, 35, 0.22),
		}
	case SeedTeal:
		return SeedPalette{
			Name:        SeedTeal,
			Primary:     s.Hex("#2D7278"),
			OnPrimary:   PureWhite,
			Container:   s.Hex("#DFEFEF"),
			OnContainer: s.Hex("#17464A"),
			Wash:        s.RGBA(45, 114, 120, 0.085),
			Spark:       s.RGBA(45, 114, 120, 0.22),
		}
	case SeedRose:
		return SeedPalette{
			Name:        SeedRose,
			Primary:     s.Hex("#9E5263"),
			OnPrimary:   PureWhite,
			Container:   s.Hex("#F6E5E9"),
			OnContainer: s.Hex("#602835"),
			Wash:        s.RGBA(158, 82, 99, 0.085),
			Spark:       s.RGBA(158, 82, 99, 0.22),
		}
	default: // SeedIris
		return SeedPalette{
			Name:        SeedIris,
			Primary:     s.Hex("#6D5A9E"),
			OnPrimary:   PureWhite,
			Container:   s.Hex("#ECE7F8"),
			OnContainer: s.Hex("#3F3166"),
			Wash:        s.RGBA(109, 90, 158, 0.085),
			Spark:       s.RGBA(109, 90, 158, 0.22),
		}
	}
}

func darkSeed(id string) SeedPalette {
	switch id {
	case SeedSlate:
		return SeedPalette{
			Name:        SeedSlate,
			Primary:     s.Hex("#8FAEE6"),
			OnPrimary:   s.Hex("#14223D"),
			Container:   s.RGBA(143, 174, 230, 0.16),
			OnContainer: s.Hex("#C6D8FA"),
			Wash:        s.RGBA(143, 174, 230, 0.10),
			Spark:       s.RGBA(143, 174, 230, 0.28),
		}
	case SeedMoss:
		return SeedPalette{
			Name:        SeedMoss,
			Primary:     s.Hex("#B4C87B"),
			OnPrimary:   s.Hex("#212A0D"),
			Container:   s.RGBA(180, 200, 123, 0.16),
			OnContainer: s.Hex("#D8E6AF"),
			Wash:        s.RGBA(180, 200, 123, 0.10),
			Spark:       s.RGBA(180, 200, 123, 0.28),
		}
	case SeedTerracotta:
		return SeedPalette{
			Name:        SeedTerracotta,
			Primary:     s.Hex("#F09C82"),
			OnPrimary:   s.Hex("#3D160B"),
			Container:   s.RGBA(240, 156, 130, 0.16),
			OnContainer: s.Hex("#FAD0C3"),
			Wash:        s.RGBA(240, 156, 130, 0.10),
			Spark:       s.RGBA(240, 156, 130, 0.28),
		}
	case SeedOchre:
		return SeedPalette{
			Name:        SeedOchre,
			Primary:     s.Hex("#E4BD73"),
			OnPrimary:   s.Hex("#362506"),
			Container:   s.RGBA(228, 189, 115, 0.16),
			OnContainer: s.Hex("#F5DFB0"),
			Wash:        s.RGBA(228, 189, 115, 0.10),
			Spark:       s.RGBA(228, 189, 115, 0.28),
		}
	case SeedTeal:
		return SeedPalette{
			Name:        SeedTeal,
			Primary:     s.Hex("#79C7CE"),
			OnPrimary:   s.Hex("#0D2E31"),
			Container:   s.RGBA(121, 199, 206, 0.16),
			OnContainer: s.Hex("#BCE7EB"),
			Wash:        s.RGBA(121, 199, 206, 0.10),
			Spark:       s.RGBA(121, 199, 206, 0.28),
		}
	case SeedRose:
		return SeedPalette{
			Name:        SeedRose,
			Primary:     s.Hex("#E89CAD"),
			OnPrimary:   s.Hex("#3A141E"),
			Container:   s.RGBA(232, 156, 173, 0.16),
			OnContainer: s.Hex("#F8CBD5"),
			Wash:        s.RGBA(232, 156, 173, 0.10),
			Spark:       s.RGBA(232, 156, 173, 0.28),
		}
	default: // SeedIris
		return SeedPalette{
			Name:        SeedIris,
			Primary:     s.Hex("#C4B3F2"),
			OnPrimary:   s.Hex("#241942"),
			Container:   s.RGBA(196, 179, 242, 0.16),
			OnContainer: s.Hex("#E0D5FA"),
			Wash:        s.RGBA(196, 179, 242, 0.10),
			Spark:       s.RGBA(196, 179, 242, 0.28),
		}
	}
}
