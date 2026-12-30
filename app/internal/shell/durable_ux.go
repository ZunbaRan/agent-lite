package shell

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
)

// preCompactionStartBudget returns the background pre-compaction trigger point
// (~70% of effectiveCompactionBudget) so context summaries are pre-computed
// asynchronously while the user reads or types, before hitting the blocking
// compaction ceiling.
func preCompactionStartBudget(contextWindow int) int {
	return (effectiveCompactionBudget(contextWindow) * 70) / 100
}

func (s *Shell) ensureInterruptedMap() {
	if s.sess.interruptedBySess == nil {
		s.sess.interruptedBySess = map[string]agent.InterruptedTurn{}
	}
}

func (s *Shell) setSessionInterrupted(sessionID string, info agent.InterruptedTurn) {
	if s == nil {
		return
	}
	sid := normalizeSessID(sessionID)
	s.ensureInterruptedMap()
	if !info.Interrupted() {
		delete(s.sess.interruptedBySess, sid)
		return
	}
	s.sess.interruptedBySess[sid] = info
}

func (s *Shell) clearSessionInterrupted(sessionID string) {
	if s == nil || s.sess.interruptedBySess == nil {
		return
	}
	delete(s.sess.interruptedBySess, normalizeSessID(sessionID))
}

func (s *Shell) activeInterruptedTurn() (agent.InterruptedTurn, bool) {
	if s == nil || s.sess.interruptedBySess == nil {
		return agent.InterruptedTurn{}, false
	}
	info, ok := s.sess.interruptedBySess[s.activeSessID()]
	if !ok || !info.Interrupted() {
		return agent.InterruptedTurn{}, false
	}
	return info, true
}

func (s *Shell) captureBackendInterruptedTurn(sessionID string, b agent.Backend) {
	if s == nil || b == nil {
		return
	}
	ic, ok := b.(agent.InterruptedTurnController)
	if !ok || ic == nil {
		return
	}
	info, has := ic.ConsumeInterruptedTurn()
	if !has || !info.Interrupted() {
		return
	}
	sid := normalizeSessID(sessionID)
	s.onMain(func() {
		s.setSessionInterrupted(sid, info)
		s.invalidate()
	})
}

func (s *Shell) resumeInterruptedActiveSession() {
	if s == nil || s.chat.running {
		return
	}
	sid := s.activeSessID()
	info, ok := s.activeInterruptedTurn()
	if !ok {
		return
	}
	s.clearSessionInterrupted(sid)
	b := s.backendForSession(sid)
	if b == nil {
		return
	}
	s.chat.running = true
	s.chat.tool = ""
	s.activityBegin(sid)
	s.notifyStreamBusyChange()
	s.invalidate()

	go func() {
		s.waitSessionReady(sid)
		mu := s.sessionLock(sid)
		mu.Lock()
		var err error
		if ic, ok := b.(agent.InterruptedTurnController); ok && ic != nil {
			err = ic.ContinueInterruptedTurn()
		} else {
			prompt := "Please continue the interrupted task."
			if s.uiChinese {
				prompt = "请继续完成刚才中断的执行。"
			}
			_ = info
			err = b.Prompt(prompt)
		}
		mu.Unlock()
		if err != nil {
			s.onMain(func() {
				if s.activeSessID() == sid {
					s.chat.running = false
					s.activitySyncRun(sid)
					s.notice(err.Error(), true)
					s.notifyStreamBusyChange()
					s.invalidate()
				}
			})
		}
	}()
}

// renderInterruptedTurnBar renders a non-intrusive recovery banner above the
// desktop composer when a restored session's last turn was cut off mid-flight.
// Desktop sessions never auto-resume silently on startup so tools and paid
// tokens only run when the user explicitly clicks "继续执行".
func (s *Shell) renderInterruptedTurnBar() {
	info, ok := s.activeInterruptedTurn()
	if !ok || s.chat.running {
		return
	}
	accent := s.consoleAccent()
	var copyTxt string
	if len(info.RepairedToolCalls) > 0 {
		copyTxt = s.tr(
			"上次执行意外中断，已自动补齐工具回执",
			"Previous run was interrupted — tool receipts were repaired automatically",
		)
	} else {
		copyTxt = s.tr(
			"上次提问意外中断，尚未完成回复",
			"Previous message was interrupted before the reply completed",
		)
	}

	ui.Row().Key("c-interrupted-bar").Style(
		style.Width(style.Fill), style.Padding(7, 10, 7, 12), style.Radius(12),
		style.Gap(8), style.Align(style.Center),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Icon(lucide.RotateCcw()).Style(style.FontSize(13), style.TextColor(accent.Primary), style.NoShrink(true))
		ui.Text(copyTxt).Style(
			style.FontSize(12), style.TextColor(theme.Ink2),
			style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		).TooltipTruncated()

		ui.Box().Key("c-interrupted-continue").Style(
			style.Padding(4, 10), style.Radius(999),
			style.Background(accent.Primary), style.Hover(style.Opacity(0.9)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("继续执行", "Continue")).Children(func() {
			ui.Text(s.tr("继续执行", "Continue")).Style(
				style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.OnPrimary),
			)
		}).OnClick(func() {
			s.resumeInterruptedActiveSession()
		})

		ui.Box().Key("c-interrupted-dismiss").Style(
			style.Padding(4, 8), style.Radius(999),
			style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("忽略", "Dismiss")).Children(func() {
			ui.Text(s.tr("忽略", "Dismiss")).Style(
				style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3),
			)
		}).OnClick(func() {
			s.clearSessionInterrupted(s.activeSessID())
			s.invalidate()
		})
	})
}

// extractStepSubjectFiles extracts deduplicated file paths from structured
// tool execution Details (such as codemode CallRecord.Subject{"path": ...}).
func extractStepSubjectFiles(details any) []string {
	if details == nil {
		return nil
	}
	var dm map[string]any
	if m, ok := details.(map[string]any); ok {
		dm = m
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return nil
	}
	if dm == nil || dm["calls"] != nil {
		var decoded map[string]any
		if json.Unmarshal(raw, &decoded) == nil {
			dm = decoded
		}
	}
	if dm == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	addPath := func(v any) {
		p, _ := v.(string)
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	scanSubject := func(sub map[string]any) {
		for _, k := range []string{"path", "file_path", "file"} {
			if v, exists := sub[k]; exists {
				addPath(v)
			}
		}
	}
	if calls, ok := dm["calls"].([]any); ok {
		for _, c := range calls {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if sub, ok := cm["subject"].(map[string]any); ok {
				scanSubject(sub)
			}
		}
	}
	if sub, ok := dm["subject"].(map[string]any); ok {
		scanSubject(sub)
	}
	return out
}

// renderStepFilePills renders compact file badges on Workbench tool step rows
// (e.g. files written or edited inside a codemode script).
func (s *Shell) renderStepFilePills(stepKey string, files []string) {
	if len(files) == 0 {
		return
	}
	const maxVisible = 3
	shown := files
	overflow := 0
	if len(shown) > maxVisible {
		overflow = len(shown) - maxVisible
		shown = shown[:maxVisible]
	}
	ui.Row().Key("wbst-files-" + stepKey).Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		for idx, fp := range shown {
			base := filepath.Base(filepath.ToSlash(strings.TrimSpace(fp)))
			if base == "" || base == "." || base == "/" {
				base = fp
			}
			ui.Box().Key(fmt.Sprintf("wbst-fp-%s-%d", stepKey, idx)).Style(
				style.Padding(1, 6), style.Radius(6), style.Background(theme.SurfaceLow),
			).Tooltip(fp).Children(func() {
				ui.Text(base).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink2), style.SingleLine(true))
			})
		}
		if overflow > 0 {
			ui.Box().Key("wbst-fp-more-" + stepKey).Style(
				style.Padding(1, 5), style.Radius(6), style.Background(theme.SurfaceLow),
			).Tooltip(strings.Join(files[maxVisible:], "\n")).Children(func() {
				ui.Text(fmt.Sprintf("+%d", overflow)).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
			})
		}
	})
}
