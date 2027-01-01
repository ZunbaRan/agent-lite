package shell

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/macos"
	"agentlite/internal/theme"
)

// PrevAppInfo identifies the external frontmost desktop app recorded right
// before Lite opened so replies can be pasted straight back to its cursor.
type PrevAppInfo struct {
	Name     string
	BundleID string
	PID      int
}

// DisplayName returns a concise human-readable app name for the Paste-Back pill.
func (p PrevAppInfo) DisplayName() string {
	if s := strings.TrimSpace(p.Name); s != "" {
		return s
	}
	if b := strings.TrimSpace(p.BundleID); b != "" {
		if idx := strings.LastIndex(b, "."); idx >= 0 && idx+1 < len(b) {
			return b[idx+1:]
		}
		return b
	}
	if p.PID > 0 {
		return fmt.Sprintf("PID %d", p.PID)
	}
	return ""
}

func (p PrevAppInfo) valid() bool {
	return strings.TrimSpace(p.Name) != "" || strings.TrimSpace(p.BundleID) != "" || p.PID > 0
}

type quickPasteBackState struct {
	mu            sync.Mutex
	prevApp       PrevAppInfo
	frontAppHook  func() macos.FrontAppRecord
	pasteBackHook func(app PrevAppInfo, text string) error
}

var (
	quickPasteMu     sync.Mutex
	quickPasteStates = map[*Shell]*quickPasteBackState{}
)

func quickPasteExt(s *Shell) *quickPasteBackState {
	quickPasteMu.Lock()
	st, ok := quickPasteStates[s]
	if !ok {
		st = &quickPasteBackState{}
		quickPasteStates[s] = st
	}
	quickPasteMu.Unlock()
	return st
}

// isSelfFrontApp reports whether rec refers to Agent Lite itself.
func isSelfFrontApp(rec macos.FrontAppRecord) bool {
	if rec.PID > 0 && rec.PID == os.Getpid() {
		return true
	}
	bid := strings.TrimSpace(rec.BundleID)
	if bid != "" {
		if selfBid := strings.TrimSpace(macos.SelfBundleID()); selfBid != "" && strings.EqualFold(bid, selfBid) {
			return true
		}
		if strings.EqualFold(bid, "dev.agentlite.app") {
			return true
		}
	}
	lowName := strings.ToLower(strings.TrimSpace(rec.Name))
	return lowName == "agent lite" || lowName == "agent-lite" || lowName == "agentlite"
}

// CapturePrevFrontApp records the currently active external desktop application
// before Lite opens, strictly ignoring Agent Lite itself.
func (s *Shell) CapturePrevFrontApp() bool {
	if s == nil {
		return false
	}
	st := quickPasteExt(s)
	st.mu.Lock()
	hook := st.frontAppHook
	st.mu.Unlock()

	var rec macos.FrontAppRecord
	if hook != nil {
		rec = hook()
	} else if s.panel != nil {
		rec = macos.FrontApp()
	}
	info := PrevAppInfo{
		Name:     strings.TrimSpace(rec.Name),
		BundleID: strings.TrimSpace(rec.BundleID),
		PID:      rec.PID,
	}
	if !info.valid() || isSelfFrontApp(rec) {
		return false
	}
	st.mu.Lock()
	st.prevApp = info
	st.mu.Unlock()
	return true
}

// PrevFrontApp returns the last captured external desktop application.
func (s *Shell) PrevFrontApp() (PrevAppInfo, bool) {
	if s == nil {
		return PrevAppInfo{}, false
	}
	st := quickPasteExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.prevApp, st.prevApp.valid()
}

// ClearPrevFrontApp resets any recorded previous application target.
func (s *Shell) ClearPrevFrontApp() {
	if s == nil {
		return
	}
	st := quickPasteExt(s)
	st.mu.Lock()
	st.prevApp = PrevAppInfo{}
	st.mu.Unlock()
}

func (s *Shell) setFrontAppHook(fn func() macos.FrontAppRecord) {
	st := quickPasteExt(s)
	st.mu.Lock()
	st.frontAppHook = fn
	st.mu.Unlock()
}

func (s *Shell) setPasteBackHook(fn func(app PrevAppInfo, text string) error) {
	st := quickPasteExt(s)
	st.mu.Lock()
	st.pasteBackHook = fn
	st.mu.Unlock()
}

func pasteShortcutDisplay() string {
	if runtime.GOOS == "darwin" {
		return "⌘V"
	}
	return "Ctrl+V"
}

func pasteBackShortcutDisplay() string {
	if runtime.GOOS == "darwin" {
		return "⌘↵"
	}
	return "Ctrl+↵"
}

// liteTurnCompletedReplyText extracts the clean copyable assistant reply text
// for a completed Lite turn, or "" while still streaming / empty.
func (s *Shell) liteTurnCompletedReplyText(t liteTurn) string {
	for i := len(t.msgs) - 1; i >= 0; i-- {
		m := t.msgs[i]
		if m == nil || m.role != roleAgent || !m.done || m.provisional {
			continue
		}
		clean := strings.TrimSpace(s.sanitizeMessageTextForCopy(s.activeSessID(), m))
		if clean == "" {
			clean = strings.TrimSpace(m.text)
		}
		if clean != "" {
			return clean
		}
	}
	return ""
}

// liteLatestCompletedReplyText returns the most recent completed assistant
// reply currently visible in Lite.
func (s *Shell) liteLatestCompletedReplyText() string {
	turns := s.liteTurns()
	for i := len(turns) - 1; i >= 0; i-- {
		if txt := s.liteTurnCompletedReplyText(turns[i]); txt != "" {
			return txt
		}
	}
	return ""
}

// PasteBackToPrevApp copies replyText to the clipboard, hides Lite, reactivates
// the previously active external app, and synthesizes Cmd+V / Ctrl+V (with a
// clean clipboard-preserved fallback toast if OS paste is unavailable).
func (s *Shell) PasteBackToPrevApp(replyText string) error {
	if s == nil {
		return errors.New("shell unavailable")
	}
	text := strings.TrimSpace(replyText)
	if text == "" {
		text = s.liteLatestCompletedReplyText()
	}
	if text == "" {
		return errors.New("no completed reply to paste back")
	}

	// Always copy to clipboard first so even fallback leaves the answer ready.
	s.copyText(text)

	app, ok := s.PrevFrontApp()
	if !ok {
		msg := s.tr("已复制到剪贴板", "Copied to clipboard")
		s.consoleToast(msg)
		s.toast(msg)
		return errors.New("no previous external app captured")
	}

	appLabel := app.DisplayName()
	fallbackMsg := fmt.Sprintf(
		s.tr("已复制回复，请切回 %s 按 %s 粘贴", "Copied reply — press %s in %s to paste"),
		appLabel, pasteShortcutDisplay(),
	)
	if !s.uiChinese {
		fallbackMsg = fmt.Sprintf("Copied reply — press %s in %s to paste", pasteShortcutDisplay(), appLabel)
	}
	okMsg := fmt.Sprintf(s.tr("已贴回 %s", "Pasted back into %s"), appLabel)

	s.hideLite()

	st := quickPasteExt(s)
	st.mu.Lock()
	hook := st.pasteBackHook
	st.mu.Unlock()

	if hook != nil {
		err := hook(app, text)
		if err != nil {
			s.consoleToast(fallbackMsg)
			s.toast(fallbackMsg)
			return err
		}
		s.consoleToast(okMsg)
		s.toast(okMsg)
		return nil
	}

	if s.panel == nil {
		// Headless without hook: clipboard copy already succeeded.
		s.consoleToast(fallbackMsg)
		s.toast(fallbackMsg)
		return errors.ErrUnsupported
	}

	go func() {
		time.Sleep(90 * time.Millisecond)
		if !macos.ActivateAppByBundleOrPID(app.BundleID, app.PID) {
			s.onMain(func() {
				s.consoleToast(fallbackMsg)
				s.toast(fallbackMsg)
			})
			return
		}
		time.Sleep(80 * time.Millisecond)
		if err := macos.PasteIntoFrontApp(); err != nil {
			s.onMain(func() {
				s.consoleToast(fallbackMsg)
				s.toast(fallbackMsg)
			})
			return
		}
		s.onMain(func() {
			s.consoleToast(okMsg)
			s.toast(okMsg)
		})
	}()
	return nil
}

// liteReplyActionBar renders the bottom action strip on a completed Lite reply
// card: primary "↵ 贴回 <AppName>" (⌘↵) when an external PrevApp was captured,
// plus Copy and "贴纸穿透" (Pin Reference Sticker).
func (s *Shell) liteReplyActionBar(t liteTurn) {
	if s.chat.running {
		return
	}
	replyText := s.liteTurnCompletedReplyText(t)
	if replyText == "" {
		return
	}
	accent := s.consoleAccent()
	prevApp, hasPrev := s.PrevFrontApp()
	stickerTitle := oneLine(t.prompt, 28)
	if stickerTitle == "" {
		stickerTitle = oneLine(replyText, 24)
	}

	ui.Row().Key("lite-reply-actions").Style(
		style.Width(style.Fill), style.Wrap(true), style.Gap(6), style.Align(style.Center),
		style.Padding(6, 0, 0, 0),
		style.BorderWidth(1, 0, 0, 0), style.BorderColor(theme.Line),
	).Children(func() {
		if hasPrev {
			appName := oneLine(prevApp.DisplayName(), 16)
			btnLabel := fmt.Sprintf(s.tr("↵ 贴回 %s", "↵ Paste to %s"), appName)
			ui.Row().Key("lite-paste-back").Style(
				style.Padding(4, 10), style.Radius(999), style.Gap(5), style.Align(style.Center),
				style.Background(accent.Primary),
				style.Hover(style.Background(accent.Primary.Alpha(0.90))),
				style.Pressed(style.Scale(0.96)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(btnLabel).Tooltip(fmt.Sprintf("%s (%s)", btnLabel, pasteBackShortcutDisplay())).Children(func() {
				ui.Text(btnLabel).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.OnPrimary), style.SingleLine(true))
				ui.Text(pasteBackShortcutDisplay()).Style(style.Font(mono), style.FontSize(10), style.TextColor(accent.OnPrimary.Alpha(0.8)), style.SingleLine(true))
			}).OnClick(func() {
				_ = s.PasteBackToPrevApp(replyText)
			})
		}

		// Copy reply
		ui.Row().Key("lite-reply-copy").Style(
			style.Padding(4, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
			style.Background(theme.SurfaceContainer), style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("复制", "Copy")).Children(func() {
			ui.Icon(iconCopy).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
			ui.Text(s.tr("复制", "Copy")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
		}).OnClick(func() {
			s.copyText(replyText)
			s.toast(s.tr("已复制到剪贴板", "Copied to clipboard"))
		})

		// Pin Reference Sticker ("贴纸穿透")
		ui.Row().Key("lite-reply-sticker").Style(
			style.Padding(4, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
			style.Background(theme.SecContainer), style.Hover(style.Background(accent.Container)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("贴纸穿透", "Pin Sticker")).Tooltip(s.tr("置顶为可调透明度、可鼠标穿透的悬浮参考贴纸", "Pin as floating translucent click-through sticker")).Children(func() {
			ui.Icon(lucide.Pin()).Style(style.FontSize(11.5), style.TextColor(accent.Primary))
			ui.Text(s.tr("贴纸穿透", "Pin Sticker")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
		}).OnClick(func() {
			s.PinReferenceSticker(stickerTitle, replyText)
		})
	})
}
