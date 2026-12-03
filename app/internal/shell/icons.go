package shell

import "github.com/egoist/mygo/ui"

// The prototype's icons, as drawn there (16×16 stroke icons).
func svgW(width string, body string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="` + width + `" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
}

func svg(body string) *ui.SVG { return svgW("1.7", body) }

var (
	// dock
	iconTidy   = svg(`<rect x="2" y="2" width="5" height="5" rx="1.2"/><rect x="9" y="2" width="5" height="5" rx="1.2"/><rect x="2" y="9" width="5" height="5" rx="1.2"/><rect x="9" y="9" width="5" height="5" rx="1.2"/>`)
	iconStack  = svg(`<path d="M3 5.5l5-2.5 5 2.5-5 2.5z"/><path d="M3 8.5l5 2.5 5-2.5"/><path d="M3 11.5l5 2.5 5-2.5"/>`)
	iconGroup  = svg(`<rect x="1.5" y="5" width="5.5" height="8" rx="1.2"/><path d="M2.5 3.5h3.5M3 2h2.5"/><rect x="9" y="5" width="5.5" height="8" rx="1.2"/><path d="M10 3.5h3.5M10.5 2h2.5"/>`)
	iconManage = svg(`<rect x="1.5" y="2.5" width="4" height="11" rx="1.2"/><rect x="6.5" y="2.5" width="4" height="11" rx="1.2"/><rect x="11.5" y="2.5" width="3" height="11" rx="1.2"/>`)
	iconStow   = svg(`<path d="M2 10.5v2a1.5 1.5 0 0 0 1.5 1.5h9a1.5 1.5 0 0 0 1.5-1.5v-2"/><path d="M8 2v8M5 7l3 3 3-3"/>`)
	iconExpand = svgW("1.8", `<path d="M9.5 2.5h4v4M13.5 2.5L9 7M6.5 13.5h-4v-4M2.5 13.5L7 9"/>`)

	// panel header
	iconPulse = svgW("1.7", `<path d="M1.5 8h3l2-5 3 10 2-5h3"/>`)
	iconPlus  = svgW("1.8", `<path d="M8 3v10M3 8h10"/>`)
	iconGear  = svgW("1.5", `<circle cx="8" cy="8" r="2.1"/><path d="M6.7 2.2h2.6l.4 1.6c.4.15.8.35 1.15.6l1.5-.6 1.3 2.2-1.2 1.1c.05.3.05.6 0 .9l1.2 1.1-1.3 2.2-1.5-.6c-.35.25-.75.45-1.15.6l-.4 1.6H6.7l-.4-1.6a4.5 4.5 0 0 1-1.15-.6l-1.5.6-1.3-2.2 1.2-1.1a3.6 3.6 0 0 1 0-.9l-1.2-1.1 1.3-2.2 1.5.6c.35-.25.75-.45 1.15-.6l.4-1.6z"/>`)

	// composer
	iconSend = svgW("2", `<path d="M8 13V3M3.5 7.5L8 3l4.5 4.5"/>`)
	iconStop = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="12" height="12" viewBox="0 0 12 12"><rect x="1" y="1" width="10" height="10" rx="2.5" fill="currentColor"/></svg>`))

	// lite execution phase icons: thinking, search, tool call, output
	iconThink  = svgW("1.7", `<path d="M8 2.2v1.6M8 12.2v1.6M2.2 8h1.6M12.2 8h1.6M3.9 3.9l1.1 1.1M11 11l1.1 1.1M12.1 3.9L11 5M5 11l-1.1 1.1"/><circle cx="8" cy="8" r="2.2"/>`)
	iconSearch = svgW("1.8", `<circle cx="7.2" cy="7.2" r="4.2"/><path d="M10.4 10.4L13.8 13.8"/>`)
	iconTool   = svgW("1.7", `<path d="M10.5 2.5a3 3 0 0 0-3.4 4.4L3 11a1.4 1.4 0 1 0 2 2l4.1-4.1a3 3 0 0 0 4.4-3.4l-1.8 1.8-2-2 1.8-1.8z"/>`)
	iconOutput = svgW("1.7", `<path d="M3 13l1.2-3.6L11 2.6a1.5 1.5 0 0 1 2.1 2.1L6.3 11.5 3 13z"/><path d="M9.5 4.1l2.1 2.1"/>`)

	// chips: open a window, or ask (a spark)
	iconWindow = svgW("1.8", `<rect x="2" y="3" width="12" height="10" rx="2.5"/><path d="M2 6.5h12"/>`)
	iconSpark  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16" fill="currentColor"><path d="M8 1l1.6 4.4L14 7l-4.4 1.6L8 13l-1.6-4.4L2 7l4.4-1.6z"/></svg>`))

	// cards
	iconClose = svgW("2", `<path d="M4 4l8 8M12 4l-8 8"/>`)
	iconCheck = svgW("2.6", `<path d="M3 8.5l3 3 7-7"/>`)
	iconTick  = svgW("3", `<path d="M3 8.5l3 3 7-7"/>`)
	iconTrash = svgW("1.6", `<path d="M3 4.5h10M6.5 4.5V3h3v1.5M4.5 4.5l.6 8.5h5.8l.6-8.5"/>`)
	iconBack  = svgW("2.2", `<path d="M10 3L5 8l5 5"/>`)
	iconNext  = svgW("2.2", `<path d="M6 3l5 5-5 5"/>`)
	iconBell  = svgW("1.7", `<path d="M4 11V7a4 4 0 0 1 8 0v4l1 1.5H3L4 11zM6.5 14h3"/>`)
	iconRule  = svgW("1.7", `<path d="M3 2h8l2 2v10H3z M6 6h5M6 9h5"/>`)
	iconGrow  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><path d="M11 4L4 11M11 8L8 11"/></svg>`))

	// the agent's own pointer: a lime arrow with an ink outline
	iconAgentArrow = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="22" height="24" viewBox="0 0 22 24"><path d="M3 2l15 9.2-6.6 1.5 3.9 7.4-3 1.6-3.9-7.5L3 18.6z" fill="#B4F03C" stroke="#17151C" stroke-width="2" stroke-linejoin="round"/></svg>`))
	iconAgentWait  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="22" height="24" viewBox="0 0 22 24"><path d="M3 2l15 9.2-6.6 1.5 3.9 7.4-3 1.6-3.9-7.5L3 18.6z" fill="#FFC531" stroke="#17151C" stroke-width="2" stroke-linejoin="round"/></svg>`))
)
