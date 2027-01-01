package shell

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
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
	mu              sync.Mutex
	prevApp         PrevAppInfo
	frontAppHook    func() macos.FrontAppRecord
	activateAppHook func(bundleID string, pid int) bool
	readClipHook    func() (string, bool)
	pasteOnlyHook   func() error
	pasteBackHook   func(app PrevAppInfo, text string) error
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

// isForbiddenPasteApp reports whether name or bundleID belongs to a password
// manager, credential store, or system security pane that must never be
// captured or auto-pasted into.
func isForbiddenPasteApp(name, bundleID string) bool {
	return macos.IsForbiddenPasteTarget(name, bundleID)
}

// frontAppMatchesTarget verifies that the currently frontmost OS app still
// matches the captured target (by PID when available, otherwise by bundle ID
// or app name) and is neither Agent Lite nor a forbidden security app.
func frontAppMatchesTarget(cur macos.FrontAppRecord, target PrevAppInfo) bool {
	if isSelfFrontApp(cur) || isForbiddenPasteApp(cur.Name, cur.BundleID) {
		return false
	}
	if target.PID > 0 {
		return cur.PID == target.PID
	}
	if bid := strings.TrimSpace(target.BundleID); bid != "" {
		return strings.EqualFold(strings.TrimSpace(cur.BundleID), bid)
	}
	if name := strings.TrimSpace(target.Name); name != "" {
		return strings.EqualFold(strings.TrimSpace(cur.Name), name)
	}
	return false
}

// CapturePrevFrontApp records the currently active external desktop application
// before Lite opens, strictly ignoring Agent Lite itself and refusing password
// managers / system security panes.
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
	if isForbiddenPasteApp(info.Name, info.BundleID) {
		// Never retain a stale previous app when the user actually switched
		// into a password manager or security pane before opening Lite.
		st.mu.Lock()
		st.prevApp = PrevAppInfo{}
		st.mu.Unlock()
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

func (s *Shell) setActivateAppHook(fn func(bundleID string, pid int) bool) {
	st := quickPasteExt(s)
	st.mu.Lock()
	st.activateAppHook = fn
	st.mu.Unlock()
}

func (s *Shell) setReadClipboardHook(fn func() (string, bool)) {
	st := quickPasteExt(s)
	st.mu.Lock()
	st.readClipHook = fn
	st.mu.Unlock()
}

func (s *Shell) setPasteOnlyHook(fn func() error) {
	st := quickPasteExt(s)
	st.mu.Lock()
	st.pasteOnlyHook = fn
	st.mu.Unlock()
}

func normalizeClipboardCompare(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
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
	forbiddenMsg := s.tr(
		"安全保护：已复制到剪贴板，不支持自动贴回密码管理器或系统安全面板",
		"Security guard: copied to clipboard — auto-paste into password managers is disabled",
	)
	if isForbiddenPasteApp(app.Name, app.BundleID) {
		s.consoleToast(forbiddenMsg)
		s.toast(forbiddenMsg)
		return fmt.Errorf("paste-back refused for %s: %w", appLabel, macos.ErrForbiddenTarget)
	}

	fallbackMsg := fmt.Sprintf(
		s.tr("已复制回复，请切回 %s 按 %s 粘贴", "Copied reply — press %s in %s to paste"),
		appLabel, pasteShortcutDisplay(),
	)
	if !s.uiChinese {
		fallbackMsg = fmt.Sprintf("Copied reply — press %s in %s to paste", pasteShortcutDisplay(), appLabel)
	}
	focusMismatchMsg := fmt.Sprintf(
		s.tr("目标窗口焦点已切换，已仅复制到剪贴板，请切回 %s 手动粘贴", "Target window focus changed — copied to clipboard only; paste into %s manually"),
		appLabel,
	)
	clipMismatchMsg := s.tr(
		"剪贴板内容已变化，已取消自动粘贴以防误贴",
		"Clipboard contents changed — canceled auto-paste to avoid pasting the wrong text",
	)
	okMsg := fmt.Sprintf(s.tr("已贴回 %s", "Pasted back into %s"), appLabel)

	s.hideLite()

	st := quickPasteExt(s)
	st.mu.Lock()
	hook := st.pasteBackHook
	frontHook := st.frontAppHook
	activateHook := st.activateAppHook
	readClipHook := st.readClipHook
	pasteOnlyHook := st.pasteOnlyHook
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

	hasLowLevelHooks := activateHook != nil || pasteOnlyHook != nil
	if s.panel == nil && !hasLowLevelHooks {
		// Headless without hook: clipboard copy already succeeded.
		s.consoleToast(fallbackMsg)
		s.toast(fallbackMsg)
		return errors.ErrUnsupported
	}

	activateFn := activateHook
	if activateFn == nil {
		activateFn = macos.ActivateAppByBundleOrPID
	}
	frontFn := frontHook
	if frontFn == nil {
		frontFn = macos.FrontApp
	}
	readClipFn := readClipHook
	if readClipFn == nil {
		if s.panel == nil {
			readClipFn = func() (string, bool) { return s.testClipboard, true }
		} else {
			readClipFn = func() (string, bool) { return mygo.Clipboard.ReadText(), true }
		}
	}
	pasteFn := pasteOnlyHook
	if pasteFn == nil {
		pasteFn = macos.PasteIntoFrontApp
	}

	runVerified := func(skipSleeps bool) (toastMsg string, err error) {
		if !skipSleeps {
			time.Sleep(90 * time.Millisecond)
		}
		if !activateFn(app.BundleID, app.PID) {
			return fallbackMsg, errors.New("failed to activate target app")
		}
		if !skipSleeps {
			time.Sleep(80 * time.Millisecond)
		}
		cur := frontFn()
		if isForbiddenPasteApp(cur.Name, cur.BundleID) {
			return forbiddenMsg, fmt.Errorf("foreground app switched to forbidden target %q: %w", cur.Name, macos.ErrForbiddenTarget)
		}
		if !frontAppMatchesTarget(cur, app) {
			return focusMismatchMsg, fmt.Errorf("foreground app mismatch before paste: got %q (pid=%d, bundle=%q), want %q (pid=%d, bundle=%q)",
				cur.Name, cur.PID, cur.BundleID, app.Name, app.PID, app.BundleID)
		}
		if clipText, ok := readClipFn(); ok {
			if normalizeClipboardCompare(clipText) != normalizeClipboardCompare(text) {
				return clipMismatchMsg, errors.New("clipboard contents changed before paste")
			}
		}
		if err := pasteFn(); err != nil {
			if errors.Is(err, macos.ErrForbiddenTarget) {
				return forbiddenMsg, err
			}
			return fallbackMsg, err
		}
		return okMsg, nil
	}

	// Headless tests using low-level verification hooks execute synchronously.
	if s.panel == nil && hasLowLevelHooks {
		msg, err := runVerified(true)
		s.consoleToast(msg)
		s.toast(msg)
		return err
	}

	quitting := shellQuittingFlag(s)
	go func() {
		if quitting.Load() {
			return
		}
		msg, _ := runVerified(false)
		if quitting.Load() {
			return
		}
		s.onMain(func() {
			if quitting.Load() || s.quitting {
				return
			}
			s.consoleToast(msg)
			s.toast(msg)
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
