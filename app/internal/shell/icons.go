package shell

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/plugin"
)

// Custom brand-only / specialized icons not covered by Lucide.
func svgW(width string, body string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="` + width + `" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
}

func svg(body string) *ui.SVG { return svgW("1.7", body) }

// Standard UI chrome icons backed by the open-source Lucide icon library
// (via github.com/oneo-me/onevra/source/icons/lucide — MIT/ISC, lazily parsed).
var (
	// dock
	iconTidy   = lucide.LayoutGrid()
	iconStack  = lucide.Layers()
	iconGroup  = svg(`<rect x="1.5" y="5" width="5.5" height="8" rx="1.2"/><path d="M2.5 3.5h3.5M3 2h2.5"/><rect x="9" y="5" width="5.5" height="8" rx="1.2"/><path d="M10 3.5h3.5M10.5 2h2.5"/>`)
	iconManage = svg(`<rect x="1.5" y="2.5" width="4" height="11" rx="1.2"/><rect x="6.5" y="2.5" width="4" height="11" rx="1.2"/><rect x="11.5" y="2.5" width="3" height="11" rx="1.2"/>`)
	iconStow   = lucide.PanelBottomClose()
	iconExpand = lucide.Maximize2()
	iconShrink = lucide.Minimize2()

	// panel header
	iconSidebar = lucide.PanelLeft()
	iconInbox   = lucide.Inbox()
	iconPulse   = lucide.Activity()
	iconPlus    = lucide.Plus()
	iconGear    = lucide.Settings()
	iconCopy    = lucide.Copy()

	// composer
	iconSend = lucide.ArrowUp()
	iconStop = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="12" height="12" viewBox="0 0 12 12"><rect x="1" y="1" width="10" height="10" rx="2.5" fill="currentColor"/></svg>`))

	// execution phase icons
	iconThink  = lucide.Brain()
	iconSearch = lucide.Search()
	iconTool   = lucide.Wrench()
	iconOutput = lucide.Sparkles()

	// chips & artifacts
	iconWindow = lucide.LayoutGrid()
	iconSpark  = lucide.Sparkles()

	// cards
	iconClose  = lucide.X()
	iconCheck  = lucide.Check()
	iconTick   = lucide.Check()
	iconTrash  = lucide.Trash()
	iconBack   = lucide.ChevronLeft()
	iconNext   = lucide.ChevronRight()
	iconBell   = lucide.Bell()
	iconRule   = lucide.FileText()
	iconPin    = lucide.Pin()
	iconPinOff = lucide.PinOff()
	iconEdit   = lucide.Pencil()
	iconGrow   = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><path d="M11 4L4 11M11 8L8 11"/></svg>`))

	// the agent's own pointer: a lime arrow with an ink outline
	iconAgentArrow = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="22" height="24" viewBox="0 0 22 24"><path d="M3 2l15 9.2-6.6 1.5 3.9 7.4-3 1.6-3.9-7.5L3 18.6z" fill="#B4F03C" stroke="#17151C" stroke-width="2" stroke-linejoin="round"/></svg>`))
	iconAgentWait  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="22" height="24" viewBox="0 0 22 24"><path d="M3 2l15 9.2-6.6 1.5 3.9 7.4-3 1.6-3.9-7.5L3 18.6z" fill="#FFC531" stroke="#17151C" stroke-width="2" stroke-linejoin="round"/></svg>`))
)

// lucideIconByName maps a canonical plugin icon name (plugin.ValidIcons) to its
// crisp Lucide *ui.SVG icon.
func lucideIconByName(name string) *ui.SVG {
	canon, ok := plugin.CanonicalIcon(name)
	if !ok {
		return lucide.Layers()
	}
	switch canon {
	case "sun":
		return lucide.Sun()
	case "circle-check":
		return lucide.CircleCheck()
	case "file-text":
		return lucide.FileText()
	case "bell":
		return lucide.Bell()
	case "timer":
		return lucide.Timer()
	case "clipboard-list":
		return lucide.ClipboardList()
	case "code":
		return lucide.Code()
	case "plug":
		return lucide.Plug()
	case "sparkles":
		return lucide.Sparkles()
	case "settings":
		return lucide.Settings()
	case "activity":
		return lucide.Activity()
	case "cpu":
		return lucide.Cpu()
	case "layout-grid":
		return lucide.LayoutGrid()
	case "layers":
		return lucide.Layers()
	case "wallet":
		return lucide.Wallet()
	case "droplet":
		return lucide.Droplet()
	case "book-open":
		return lucide.BookOpen()
	case "flame":
		return lucide.Flame()
	case "heart":
		return lucide.Heart()
	case "calendar":
		return lucide.Calendar()
	case "users":
		return lucide.Users()
	case "briefcase":
		return lucide.Briefcase()
	case "shopping-cart":
		return lucide.ShoppingCart()
	case "utensils":
		return lucide.Utensils()
	case "dumbbell":
		return lucide.Dumbbell()
	case "plane":
		return lucide.Plane()
	case "music":
		return lucide.Music()
	case "camera":
		return lucide.Camera()
	case "bookmark":
		return lucide.Bookmark()
	case "inbox":
		return lucide.Inbox()
	case "chart-bar":
		return lucide.ChartBar()
	case "target":
		return lucide.Target()
	case "lightbulb":
		return lucide.Lightbulb()
	case "coffee":
		return lucide.Coffee()
	case "folder":
		return lucide.Folder()
	case "star":
		return lucide.Star()
	case "zap":
		return lucide.Zap()
	case "package":
		return lucide.Package()
	case "globe":
		return lucide.Globe()
	case "message-square":
		return lucide.MessageSquare()
	case "clock":
		return lucide.Clock()
	case "tag":
		return lucide.Tag()
	case "hard-drive":
		return lucide.HardDrive()
	case "shield-check":
		return lucide.ShieldCheck()
	default:
		return lucide.Layers()
	}
}

// appIcon resolves the distinct Lucide icon for any plugin ID, fragment ID
// (e.g. "todo:list", "ledger:main", "builtin:settings"), or pinned card.
func (s *Shell) appIcon(idOrView string) *ui.SVG {
	low := strings.ToLower(strings.TrimSpace(idOrView))
	if strings.HasPrefix(low, "splash:") {
		return s.splashIcon(idOrView)
	}
	if low == "today:review" {
		return lucide.Moon()
	}
	if s != nil && s.plugins != nil {
		if p, ok := s.plugins.ByView(idOrView); ok {
			if p.Manifest.Icon != "" {
				return lucideIconByName(p.Manifest.Icon)
			}
			return lucideIconByName(plugin.InferIcon(p.Manifest.ID, p.Manifest.Name, p.Manifest.Description))
		}
		if p, ok := s.plugins.Get(idOrView); ok {
			if p.Manifest.Icon != "" {
				return lucideIconByName(p.Manifest.Icon)
			}
			return lucideIconByName(plugin.InferIcon(p.Manifest.ID, p.Manifest.Name, p.Manifest.Description))
		}
	}
	switch {
	case low == "builtin:catalog":
		return lucide.LayoutGrid()
	case low == "builtin:apps":
		return lucide.Layers()
	case low == "modules-market" || low == "builtin:modules":
		return lucide.Blocks()
	case low == "builtin:settings" || low == "builtin:setting":
		return lucide.Settings()
	case low == "builtin:update":
		return lucide.Sparkles()
	case low == "builtin:permissions" || low == "permissions":
		return lucide.ShieldCheck()
	case low == "builtin:workspace":
		return lucide.PanelLeft()
	case low == "disk:analyzer" || low == "mac-pulse" || strings.HasPrefix(low, "disk"):
		return lucide.HardDrive()
	case low == "builtin:mcp":
		return lucide.Plug()
	case low == "builtin:skills":
		return lucide.Sparkles()
	case low == "builtin:tasks":
		return lucide.Cpu()
	case low == "builtin:ideas":
		return lucide.Lightbulb()
	case low == "builtin:rules":
		return lucide.Shield()
	case low == "builtin:connectors":
		return lucide.Cable()
	case low == "builtin:artifacts":
		return lucide.Layers()
	case low == "builtin:inbox":
		return lucide.Inbox()
	case low == "builtin:a2a":
		return lucide.Globe()
	case strings.HasPrefix(low, "calendar"):
		return lucide.Calendar()
	case low == "builtin:trace" || low == "builtin:tools" || low == "builtin:detail" || low == "builtin:diff":
		return lucide.Activity()
	case strings.HasPrefix(low, "pinned:"):
		return lucide.Sparkles()
	case strings.HasPrefix(low, "today"):
		return lucide.Sun()
	case strings.HasPrefix(low, "todo"):
		return lucide.CircleCheck()
	case strings.HasPrefix(low, "note"):
		return lucide.FileText()
	case strings.HasPrefix(low, "reminder"):
		return lucide.Bell()
	case strings.HasPrefix(low, "timer"):
		return lucide.Timer()
	case strings.HasPrefix(low, "clip"):
		return lucide.ClipboardList()
	case strings.HasPrefix(low, "snippet"):
		return lucide.Code()
	}
	return lucideIconByName(plugin.InferIcon(low, "", ""))
}
