package shell

import (
	"agentlite/internal/card"
	"agentlite/internal/theme"
)

// Proactive Guided Demo & Interactive Welcome Showcase:
// Instead of staring at an empty screen or passive capability list, new users
// can trigger a live 10-second tour that puts floating desktop cards, an
// interactive chart + simulator card, and L2 self-built apps right in front of them.

func (s *Shell) markTourSeen() {
	if !s.settings.get().TourSeen {
		s.settings.update(func(x *Settings) { x.TourSeen = true })
	}
}

// startGuidedDemo runs the flagship 10-second interactive showcase: opens the
// persistent Chat panel with a live Interactive UI v2 showcase card (chart +
// simulator + interactive checklist) and opens Today + Todos beside it on the
// desktop so the user immediately feels Agent Lite's desktop-native workflow.
func (s *Shell) startGuidedDemo() {
	s.markTourSeen()
	s.demoInteractiveCard()
	s.openFragment("today:brief", nil, "user")
	s.openFragment("todo:list", nil, "user")
	s.showHint("✨ 互动演示已展开：试试点卡片上的「Pin to desktop」、拖一下底部滑块，或点右下角 Dock 一键收起")
}

// demoWorkspace opens a curated 3-card floating workspace (Today + Todos + Focus Timer).
func (s *Shell) demoWorkspace() {
	s.markTourSeen()
	s.openFragment("today:brief", nil, "user")
	s.openFragment("todo:list", nil, "user")
	s.openFragment("timer:list", nil, "user")
	s.showHint("✨ 桌面工作台已就绪：点任意卡片可横向展开详情，点右下角 Dock 可一键收起/恢复")
}

// demoInteractiveCard opens Chat and injects an instant, zero-latency Interactive
// UI v2 showcase card (KPIs + bar chart + live simulator + checkable checklist)
// that users can play with immediately or Pin onto the desktop.
func (s *Shell) demoInteractiveCard() {
	s.markTourSeen()
	if s.liteVisible() {
		s.lite.closing = false
		s.lite.gen++
		s.lite.win.Hide()
	}
	s.showPanel("demo")
	s.showCard(card.Card{
		Title: "Agent Lite 交互能力演示",
		Tone:  theme.SeedIris,
		Blocks: []card.Block{
			{
				Type: "kpi_grid",
				KPIs: []card.KPI{
					{Label: "桌面卡片", Value: "7 个", Delta: "随呼随收", Tone: "iris"},
					{Label: "自建 L2 App", Value: "一句话", Delta: "秒级生成", Tone: "ok"},
					{Label: "交互组件", Value: "8 种", Delta: "可 Pin 桌面", Tone: "iris"},
				},
			},
			{
				Type: "chart",
				Chart: &card.ChartSpec{
					Kind:   "bar",
					Labels: []string{"周一", "周二", "周三", "周四", "周五"},
					Series: []card.ChartSeries{{Name: "专注分钟", Tone: "iris", Values: []float64{50, 75, 60, 90, 80}}},
					Unit:   "m",
					Height: 136,
				},
			},
			{
				Type: "simulator",
				Sim: &card.SimSpec{
					Label:       "每日专注番茄",
					Unit:        " 个",
					Min:         1,
					Max:         8,
					Step:        1,
					Default:     4,
					OutputLabel: "预计专注",
					OutputUnit:  " 分钟",
					Formula:     "linear",
					Factor:      25,
				},
			},
			{
				Type: "checklist",
				Checks: []card.CheckItem{
					{Label: "点下方「Pin to desktop」把这张卡片撕到桌面上", Meta: "桌面常驻"},
					{Label: "按住右下角悬浮球拖动，松手 2 秒自动半透明", Meta: "悬浮交互"},
					{Label: "试试说「帮我建一个读书清单小应用」", Meta: "一句话造 App"},
				},
			},
		},
	})
}

// demoBuildL2App triggers a live end-to-end DeepSeek demonstration that builds
// a custom L2 "读书清单" mini-app and pops it onto the desktop.
func (s *Shell) demoBuildL2App() {
	s.markTourSeen()
	prompt := "帮我新建一个 L2 小应用「读书清单」(id: reading-list)，配色用 moss，记录书名、状态（想读/在读/已读）和评分（1-5），加两条示例书目并直接打开。"
	if s.needsSetup() {
		s.showPanel("demo")
		return
	}
	if !s.liteVisible() && !s.panelShowing() {
		s.showMain("demo")
	}
	s.send(prompt, "demo")
}
