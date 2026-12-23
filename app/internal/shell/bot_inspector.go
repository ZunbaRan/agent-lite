package shell

import (
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/applog"
	"agentlite/internal/botcoord"
	"agentlite/internal/theme"
)

// ==================== EXCHANGE BETWEEN TWO BOTS ====================

const (
	botInspectorCards   = 60  // the latest messages shown
	botInspectorPreview = 420 // characters of a long message before 显示全部
	botInspectorFold    = 600 // longer messages are folded
)

type botInspectorState struct {
	open     bool
	a, b     string // the Bot of the chat it was opened from, and its peer
	expanded map[string]bool
	full     map[string]string // Exchange.ID -> text read from its result file
	scroll   *ui.ScrollState
}

func (s *Shell) botInspectorOpen() bool { return botUIExt(s).inspector.open }

func (s *Shell) closeBotInspector() { botUIExt(s).inspector = botInspectorState{} }

// openBotInspector shows what a and b wrote to each other, latest at the end.
func (s *Shell) openBotInspector(a, b string) {
	s.closeConsoleOverlays()
	st := botInspectorState{
		open: true, a: a, b: b,
		expanded: map[string]bool{}, full: map[string]string{}, scroll: ui.NewScrollState(),
	}
	st.scroll.ScrollTo(0, math.MaxFloat32)
	botUIExt(s).inspector = st
	s.invalidate()
}

// exchangesBetween keeps the latest limit messages of one pair.
func exchangesBetween(all []botcoord.Exchange, a, b string, limit int) []botcoord.Exchange {
	var out []botcoord.Exchange
	for _, x := range all {
		if (x.FromBotID == a && x.ToBotID == b) || (x.FromBotID == b && x.ToBotID == a) {
			out = append(out, x)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// botExchangeFullText returns the whole message. A spilled result is read from
// its file once per opening of the inspector.
func (s *Shell) botExchangeFullText(x botcoord.Exchange) string {
	if x.ResultRef == "" {
		return x.Text
	}
	st := &botUIExt(s).inspector
	if txt, ok := st.full[x.ID]; ok {
		return txt
	}
	txt, err := s.botSvc.Coord.ReadHandoff(x.ResultRef)
	if err != nil {
		applog.Error("bots", "read_handoff", "call", x.CallID, "err", err)
		txt = x.Text // the preview is still in the database
	}
	if st.full != nil {
		st.full[x.ID] = txt
	}
	return txt
}

func (s *Shell) consoleBotInspector() {
	st := &botUIExt(s).inspector
	if s.botSvc == nil || !st.open {
		return
	}
	a, b := s.botProfileOrStub(st.a), s.botProfileOrStub(st.b)
	list := exchangesBetween(s.botExchanges(), a.ID, b.ID, botInspectorCards)
	closeModal := func() {
		s.closeBotInspector()
		s.invalidate()
	}
	ui.Box().Key("c-botpair-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(18, 20, 26, 0.40)), style.ZIndex(52),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(closeModal).Children(func() {
		ui.Column().Key("c-botpair-card").Style(
			style.Width(600), style.MaxHeight(620), style.Radius(28), style.Overflow(style.Clip),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.Elev3),
		).OnClick(func() {}).Children(func() {
			ui.Row().Key("c-botpair-head").Style(
				style.Padding(16, 18, 12, 18), style.Gap(10), style.Align(style.Center), style.NoShrink(true),
			).Children(func() {
				ui.Box().Style(style.Width(28), style.NoShrink(true)) // balances the close button
				ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Justify(style.Center)).Children(func() {
					ui.Row().Key("c-botpair-pill").Style(
						style.Padding(5, 14, 5, 6), style.Radius(999), style.Gap(8), style.Align(style.Center),
						style.MinWidth(0), style.Background(theme.SurfaceLow),
					).Children(func() {
						nameSt := style.Of(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0))
						s.mascotAvatar(a, 26, s.botMotion(a))
						ui.Text(a.Name).Style(nameSt)
						ui.Text("⇄").Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
						s.mascotAvatar(b, 26, s.botMotion(b))
						ui.Text(b.Name).Style(nameSt)
					})
				})
				iconBtn("c-botpair-close", s.tr("关闭弹窗", "Close modal"), iconClose, iconStyle{
					size: 28, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14,
				}).OnClick(closeModal)
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			ui.ScrollView().Key("c-botpair-scroll").TrackScroll(st.scroll).Style(
				style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.MaxHeight(540),
			).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(16, 20, 22, 20), style.Gap(14)).Children(func() {
					if len(list) == 0 {
						ui.Text(s.tr("这两个 Bot 之间还没有消息。", "These two Bots have not exchanged messages yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					}
					for i, x := range list {
						s.renderBotExchangeCard(x, i == len(list)-1)
					}
				})
			})
		})
	})
}

// renderBotExchangeCard is one message. Only the latest one is animated at
// rest, so that a long history does not keep waking the window.
func (s *Shell) renderBotExchangeCard(x botcoord.Exchange, latest bool) {
	st := &botUIExt(s).inspector
	from := s.botProfileOrStub(x.FromBotID)
	motion := mascotStill
	if latest {
		motion = mascotIdle
	}
	if x.Status == "open" {
		motion = mascotWorking
	}

	body := s.botExchangeFullText(x)
	n := utf8.RuneCountInString(body)
	folds := x.ResultRef != "" || n > botInspectorFold
	open := st.expanded[x.ID]
	shown := body
	if folds && !open && n > botInspectorPreview {
		shown = string([]rune(body)[:botInspectorPreview]) + "…"
	}

	ui.Row().Key("c-botpair-x-"+x.ID).Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Start)).Children(func() {
		s.mascotAvatar(from, 32, motion)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(5)).Children(func() {
			ui.Row().Style(style.Gap(7), style.Align(style.Center), style.MinWidth(0)).Children(func() {
				ui.Text(from.Name).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0))
				s.renderBotExchangeStatus(x.Status)
				if x.Kind == botcoord.ExchangeRevise {
					s.consolePill(s.tr("补充", "Follow-up"), theme.SurfaceLow, theme.Ink3)
				}
				ui.Text(s.botExchangeTime(time.UnixMilli(x.At))).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true), style.NoShrink(true))
			})
			ui.Column().Style(
				style.Width(style.Fill), style.Padding(10, 14), style.Radius(6, 16, 16, 16), style.Gap(8),
				style.Background(theme.SurfaceLow),
			).Children(func() {
				ui.Text(shown).Style(style.FontSize(13), style.LineHeight(1.6), style.TextColor(theme.Ink))
				if !folds {
					return
				}
				lbl := fmt.Sprintf(s.tr("显示全部 · %d 字", "Show all · %d characters"), n)
				if open {
					lbl = s.tr("收起", "Show less")
				}
				ui.Box().Key("fold").Style(
					style.AlignSelf(style.Start), style.Cursor(style.CursorPointer), style.Padding(2, 0),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(s.consoleAccent().Primary), style.SingleLine(true))
				}).OnClick(func() {
					st.expanded[x.ID] = !open
					s.invalidate()
				})
			})
		})
	})
}

func (s *Shell) renderBotExchangeStatus(status string) {
	accent := s.consoleAccent()
	switch status {
	case "open":
		s.consolePill(s.tr("进行中", "In progress"), accent.Container, accent.OnContainer)
	case "done":
		s.consolePill(s.tr("已完成", "Done"), theme.SurfaceContainer, theme.Ink2)
	default: // failed, or stopped before it finished
		s.consolePill(s.tr("失败", "Failed"), theme.TomatoD.Alpha(0.12), theme.TomatoD)
	}
}

func (s *Shell) botExchangeTime(at time.Time) string {
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	if at.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return at.Format("15:04")
	}
	return at.Format("01-02 15:04")
}
