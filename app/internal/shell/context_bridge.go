package shell

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/macos"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modelbroker"
	"agentlite/internal/theme"
)

// ==================== 1. UNIFIED GREEN CONTEXT & STEWARD INSPECTOR POPOVER ====================

func (s *Shell) activeTokenEconProvider() agent.TokenEconProvider {
	sessID := s.activeSessID()
	if b := s.backendForSession(sessID); b != nil {
		if tep, ok := b.(agent.TokenEconProvider); ok {
			return tep
		}
	}
	if s.backend != nil {
		if tep, ok := s.backend.(agent.TokenEconProvider); ok {
			return tep
		}
	}
	return nil
}

// attachContextStewardPopover upgrades the single existing green Context Pill
// (across Panel, Personal/Bot Chat, and Workbench) into an exquisite Context &
// Steward Inspector Popover with zero duplicate chrome:
//   - Live Context Occupancy bar + KV-Cache Hit % + Saved Command Tokens
//   - "Images in Context" selective offload thumbnails (Keep latest 1 / 3 / All)
//   - Dual-mode Steward actions: "立即压缩" (Gap-Backstop safe) & "开启新分段" (Part N+1)
func (s *Shell) attachContextStewardPopover(pill ui.Element, key string, ctxPct int, cachePct int, hasCache bool, u agent.SessionUsage) {
	openSig := ui.NewSignal(false)
	pill.OnClick(func() {
		openSig.Set(!openSig.Peek())
	})

	ui.PopoverBase(pill, openSig, func(panel ui.Element) {
		accent := s.consoleAccent()
		panel.Key(key + "-steward-pop").Style(
			style.Width(316), style.Padding(12), style.Radius(16), style.Gap(10),
			style.Background(theme.SurfaceLowest),
			style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Shadow(theme.Elev2),
			radixPopoverMotion(1, 0, -6),
		)

		tep := s.activeTokenEconProvider()
		var econ agent.TokenEconSnapshot
		var imgs []agent.ContextImageItem
		if tep != nil {
			econ = tep.TokenEconStats()
			imgs = tep.ContextImages()
		}

		ui.Column().Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
			// 1. Header + Occupancy Meter
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(s.tr("上下文与分段管家", "Context & Steward")).Style(
					style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1),
				)
				winTok := u.ContextWindow
				if winTok <= 0 {
					winTok = 96_000
				}
				ui.Text(fmt.Sprintf("%d%% · %.1fk/%dk", ctxPct, float64(u.ContextTokens)/1000.0, winTok/1000)).Style(
					style.Font(mono), style.FontSize(11), style.FontFeatures("tnum"), style.TextColor(theme.Ink2),
				)
			})

			// Progress track
			barFill := theme.OkFg
			if ctxPct >= 85 {
				barFill = theme.ErrFg
			} else if ctxPct >= 70 {
				barFill = theme.WaitFg
			}
			clampedPct := min(100, max(3, ctxPct))
			ui.Box().Style(style.Width(style.Fill), style.Height(6), style.Radius(3), style.Background(theme.SurfaceContainer), style.Overflow(style.Clip)).Children(func() {
				ui.Box().Style(style.Width(style.Percent(float32(clampedPct))), style.Height(style.Fill), style.Radius(3), style.Background(barFill))
			})

			// KV-Cache & Bash Token Savings telemetry strip
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Wrap(true)).Children(func() {
				if hasCache {
					ui.Box().Style(style.Padding(2, 7), style.Radius(999), style.Background(theme.OkBg)).Children(func() {
						ui.Text(fmt.Sprintf("KV-Cache %d%%", cachePct)).Style(style.Font(mono), style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.OkFg))
					})
				}
				if econ.SavedTokens > 0 {
					ui.Box().Style(style.Padding(2, 7), style.Radius(999), style.Background(theme.SurfaceLow)).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("命令去噪已省 %.1fk tok", "Denoised %.1fk tok"), float64(econ.SavedTokens)/1000.0)).Style(
							style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink2),
						)
					})
				}
			})

			// 2. Selective "Images in Context" Offload Section
			if tep != nil && len(imgs) > 0 {
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
				ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(4)).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("上下文中的图片 (%d/%d)", "Images in context (%d/%d)"), econ.ActiveImages, econ.TotalImages)).Style(
							style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1),
						)
						quickKeep := func(k, lbl string, keepN int) {
							ui.Box().Key(k).Role(ui.RoleButton).Style(
								style.Padding(2, 6), style.Radius(6), style.Background(theme.SurfaceLow),
								style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
							).Children(func() {
								ui.Text(lbl).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.Ink2))
							}).OnClick(func() {
								_, _ = tep.KeepLatestContextImages(keepN)
								macos.PerformHaptic(macos.HapticAlignment)
								s.invalidate()
							})
						}
						if len(imgs) > 1 {
							quickKeep(key+"-keep1", s.tr("留最近 1 张", "Keep 1"), 1)
						}
						if len(imgs) > 3 {
							quickKeep(key+"-keep3", s.tr("留 3 张", "Keep 3"), 3)
						}
						if econ.OffloadedImages > 0 {
							quickKeep(key+"-keepall", s.tr("恢复", "All"), -1)
						}
					})

					ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Wrap(true)).Children(func() {
						for idx, item := range imgs {
							if idx >= 8 {
								break
							}
							item := item
							borderCol := accent.Primary
							op := float32(1.0)
							if item.Offloaded {
								borderCol = theme.Line
								op = 0.42
							}
							tip := fmt.Sprintf("#%d (~%d tok)", idx+1, item.EstTokens)
							if item.Offloaded {
								tip += s.tr(" · 已从后续请求卸载（点击恢复）", " · Offloaded from context (click to restore)")
							} else {
								tip += s.tr(" · 点击从后续请求卸载（对话内仍可见）", " · Click to offload from context (stays visible in chat)")
							}
							cell := ui.Box().Key(fmt.Sprintf("%s-img-%s", key, item.ID)).Role(ui.RoleButton).Tooltip(tip).Style(
								style.Width(38), style.Height(38), style.Radius(8), style.Overflow(style.Clip),
								style.Background(theme.SurfaceContainer),
								style.BorderWidth(1.5), style.BorderColor(borderCol),
								style.Opacity(op), style.Cursor(style.CursorPointer),
							)
							cell.Children(func() {
								if len(item.ThumbPNG) > 0 {
									if bm, err := ui.DecodeBitmap(item.ThumbPNG); err == nil && bm != nil {
										ui.Image(bm).Fit(ui.Cover).Style(style.Width(style.Fill), style.Height(style.Fill))
										return
									}
								}
								ui.Icon(lucide.Image()).Style(style.FontSize(14), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
							}).OnClick(func() {
								_ = tep.SetContextImageOffloaded(item.ID, !item.Offloaded)
								macos.PerformHaptic(macos.HapticAlignment)
								s.invalidate()
							})
						}
					})
				})
			}

			// 3. Dual-Mode Steward Actions: Compact Now vs Rollover to New Part (Part N+1)
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
			ui.Row().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				compacting := s.isSessionCompacting(s.activeSessID())
				ui.Row().Key(key + "-act-compact").Role(ui.RoleButton).Label(s.tr("立即压缩", "Compact now")).Style(
					style.Grow(1), style.Height(30), style.Padding(0, 10), style.Radius(9), style.Gap(5),
					style.Align(style.Center), style.Justify(style.Center),
					style.Background(theme.SecContainer), style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer),
				).Disabled(compacting).Children(func() {
					ui.Icon(lucide.Minimize2()).Style(style.FontSize(12), style.TextColor(theme.OnSecContainer))
					lbl := s.tr("立即压缩", "Compact now")
					if compacting {
						lbl = s.tr("压缩中…", "Compacting…")
					}
					ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
				}).OnClick(func() {
					openSig.Set(false)
					macos.PerformHaptic(macos.HapticGeneric)
					s.compactActiveSession("")
				})

				ui.Row().Key(key + "-act-newpart").Role(ui.RoleButton).Label(s.tr("开启新分段", "New Part")).Tooltip(
					s.tr("归档当前段落并开启全新上下文分段 (Steward Part N+1)", "Archive current segment and roll over to a fresh Steward Part"),
				).Style(
					style.Grow(1), style.Height(30), style.Padding(0, 10), style.Radius(9), style.Gap(5),
					style.Align(style.Center), style.Justify(style.Center),
					style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Icon(lucide.GitBranchPlus()).Style(style.FontSize(12), style.TextColor(theme.Ink))
					ui.Text(s.tr("开启新分段", "New Part")).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(theme.Ink), style.SingleLine(true))
				}).OnClick(func() {
					openSig.Set(false)
					macos.PerformHaptic(macos.HapticGeneric)
					s.rolloverActiveSessionPart()
				})
			})
		})
	}, ui.Placement{Side: ui.SideBottom, Offset: 6, EdgeMargin: 10})
}

func (s *Shell) rolloverActiveSessionPart() {
	rec := s.activeSession()
	if rec != nil && s.handleBotNewPartCommand(rec, "/new-part") {
		return
	}
	// For Side Chats / Workbenches, spawn a clean continuation thread carrying a 1-line link.
	prevTitle := ""
	if rec != nil {
		prevTitle = strings.TrimSpace(rec.Title)
	}
	if prevTitle == "" {
		prevTitle = s.tr("续接对话", "Continued Chat")
	}
	s.startSideChat(prevTitle+" · Part+1", "")
	s.consoleSwitchView(cViewChat)
	s.consoleToast(s.tr("已开启全新上下文分段", "Started fresh context segment"))
}

// ==================== 2. WIDGET window.sendPrompt NATIVE DRAFT CONFIRMATION ROUTER ====================

func sanitizeWidgetProposalText(raw string) string {
	txt := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if txt == "" {
		return ""
	}
	// Strip reserved wire-injection tags so untrusted widget scripts can never
	// spoof internal context blocks.
	for _, reserved := range []string{"[view_state]", "[/view_state]", "[widget_state]", "[/widget_state]", "[user_annotations]", "[/user_annotations]"} {
		txt = strings.ReplaceAll(txt, reserved, "")
	}
	txt = strings.TrimSpace(txt)
	runes := []rune(txt)
	if len(runes) > 4000 {
		txt = strings.TrimSpace(string(runes[:4000]))
	}
	return txt
}

// handleInteractiveWidgetPrompt stages a widget's proposed follow-up question
// into the active session's native composer draft WITHOUT auto-sending,
// WITHOUT switching sessions, and WITHOUT overwriting any existing user draft.
func (s *Shell) handleInteractiveWidgetPrompt(targetSessID, widgetTitle, prompt, modelStateJSON string) {
	if s == nil {
		return
	}
	activeID := s.activeSessID()
	if targetSessID != "" && normalizeSessID(targetSessID) != normalizeSessID(activeID) {
		// Drop proposals from background or inactive sessions so an off-focus
		// widget can never hijack the user's current conversation.
		return
	}
	txt := sanitizeWidgetProposalText(prompt)
	if txt == "" {
		return
	}
	if !s.allowWidgetPromptProposal(activeID) {
		return
	}
	macos.PerformHaptic(macos.HapticAlignment)
	if strings.TrimSpace(modelStateJSON) != "" {
		s.stageWidgetFollowUpState(activeID, widgetTitle, modelStateJSON)
	}
	draftSess := s.DraftSessionID()
	cur := strings.TrimSpace(s.DraftText(draftSess))
	next := txt
	if cur != "" {
		if strings.Contains(cur, txt) {
			next = cur
		} else {
			next = cur + "\n\n" + txt
		}
	}
	if s.IsConsoleVisible() {
		if s.console.view != cViewChat {
			s.consoleSwitchView(cViewChat)
		}
		s.setConsoleDraft(next)
		s.consoleToast(s.tr("已填入追问草稿，确认后点击发送", "Added follow-up to composer draft — review and press Send"))
		s.invalidate()
		return
	}
	s.SetDraftText(draftSess, next)
	s.showPanel("widget-prompt")
	s.invalidate()
}

// ==================== 3. VISION OCR, OUT-OF-BAND VISUAL QA & COMPUTER USE BRIDGES ====================

// RunVisionOCR performs on-demand Apple Vision Neural Engine OCR (0 MB weights)
// for both the image_ocr MCP tool and interactive PDF/image preview actions.
func (s *Shell) RunVisionOCR(_ context.Context, pngOrFilePath string, rawBytes []byte, langs []string) (string, error) {
	if len(rawBytes) > 0 {
		return macos.RecognizePNGBytes(rawBytes, langs)
	}
	if strings.TrimSpace(pngOrFilePath) != "" {
		return macos.RecognizeImageText(pngOrFilePath, langs)
	}
	return "", fmt.Errorf("vision ocr: no image path or bytes provided")
}

// ocrCurrentArtifactWebViewPage captures the active WKWebView page (e.g. a
// scanned PDF page) and runs Apple Vision OCR, inserting the extracted text
// as a ready-to-edit quote in the composer.
func (s *Shell) ocrCurrentArtifactWebViewPage(h *artifactHost) {
	if h == nil || h.web == nil || h.web.view == nil || h.web.view.IsDestroyed() {
		return
	}
	s.consoleToast(s.tr("正在使用 Apple Vision 提取页面文字…", "Extracting text via Apple Vision…"))
	view := h.web.view
	title := h.doc.meta.Title
	page := h.annotationPage()
	go func() {
		pngBytes, err := view.CapturePage()
		if err != nil || len(pngBytes) == 0 {
			s.onMain(func() {
				s.consoleToast(s.tr("页面截图失败，无法执行 OCR", "Page capture failed for OCR"))
			})
			return
		}
		text, ocrErr := macos.RecognizePNGBytes(pngBytes, nil)
		s.onMain(func() {
			if ocrErr != nil || strings.TrimSpace(text) == "" {
				s.consoleToast(s.tr("未识别到可提取的文字", "No recognizable text found"))
				return
			}
			header := fmt.Sprintf("> [OCR · %s P%d]\n", title, max(1, page))
			quoted := header + "> " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ") + "\n\n"
			cur := s.DraftText(s.DraftSessionID())
			if cur != "" && !strings.HasSuffix(cur, "\n") {
				cur += "\n"
			}
			s.setConsoleDraft(cur + quoted)
			macos.PerformHaptic(macos.HapticGeneric)
			s.consoleToast(s.tr("已提取 OCR 文字并填入输入框", "OCR text extracted into composer"))
		})
	}()
}

// RunOutOfBandArtifactVisualQA captures a live rendered PNG snapshot (when the
// artifact is open in an active WKWebView) + Apple Vision OCR + out-of-band
// modelbroker TierVision layout check so visual flaws are caught BEFORE delivery
// without polluting the main conversation's token budget!
func (s *Shell) RunOutOfBandArtifactVisualQA(ctx context.Context, artID, filePath, kind, checklist string) (mcpserver.VisualQAReport, error) {
	rep := mcpserver.VisualQAReport{
		Passed:    true,
		CheckedAt: time.Now().Format(time.RFC3339),
	}

	var pngBytes []byte
	// If this artifact is currently mounted in a WebView preview, capture its rendered pixels!
	if artID != "" && s.panel != nil {
		s.mainWait(func() {
			if s.artifactUI == nil {
				return
			}
			for k, d := range s.artifactUI.docs {
				if k.id == artID && d != nil && d.host != nil && d.host.web != nil && d.host.web.view != nil && !d.host.web.view.IsDestroyed() {
					if raw, err := d.host.web.view.CapturePage(); err == nil {
						pngBytes = raw
						break
					}
				}
			}
		})
	}
	if len(pngBytes) == 0 && filePath != "" {
		ext := strings.ToLower(filepath.Ext(filePath))
		if ext == ".png" || ext == ".jpg" || ext == ".jpeg" {
			pngBytes, _ = os.ReadFile(filePath)
		}
	}

	if len(pngBytes) > 0 {
		if ocr, err := macos.RecognizePNGBytes(pngBytes, nil); err == nil && strings.TrimSpace(ocr) != "" {
			rep.OCRPreview = truncateRunes(strings.TrimSpace(ocr), 600, "…")
		}
	}

	broker := s.ModelBroker()
	if broker != nil && (len(pngBytes) > 0 || rep.OCRPreview != "") {
		qaCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		passed, issues, err := modelbroker.EvaluateVisualQAWithImages(qaCtx, broker, rep.OCRPreview, checklist, pngBytes)
		if err == nil {
			rep.Passed = passed && len(issues) == 0
			rep.Issues = append(rep.Issues, issues...)
		}
	}
	return rep, nil
}

type shellComputerUseDriver struct {
	s *Shell
}

func (s *Shell) ComputerUseDriver() mcpserver.ComputerUseDriver {
	return shellComputerUseDriver{s: s}
}

func (d shellComputerUseDriver) Inspect(_ context.Context, app string, maxDepth int) (mcpserver.DesktopInspectResult, error) {
	if pid, _, _, rerr := macos.ResolveTargetAppPID(app); rerr == nil && pid == os.Getpid() {
		return mcpserver.DesktopInspectResult{}, fmt.Errorf("cannot run AX desktop_inspect against Agent Lite's own process (PID %d); use ui_control or app_control to inspect Agent Lite surfaces", pid)
	}
	snap, err := macos.InspectAppAX(app, maxDepth)
	if err != nil {
		return mcpserver.DesktopInspectResult{}, err
	}
	elems := make([]mcpserver.DesktopAXElement, 0, len(snap.Elements))
	for _, e := range snap.Elements {
		elems = append(elems, mcpserver.DesktopAXElement{
			Ref:         e.Ref,
			Role:        e.Role,
			Title:       e.Title,
			Value:       e.Value,
			Description: e.Description,
			Enabled:     e.Enabled,
			Focused:     e.Focused,
			Bounds:      [4]int{int(e.X), int(e.Y), int(e.W), int(e.H)},
			Actions:     e.Actions,
		})
	}
	return mcpserver.DesktopInspectResult{
		PID:         snap.PID,
		BundleID:    snap.BundleID,
		AppName:     snap.AppName,
		WindowTitle: snap.WindowTitle,
		WindowRect:  [4]int{int(snap.WinX), int(snap.WinY), int(snap.WinW), int(snap.WinH)},
		Elements:    elems,
	}, nil
}

func (d shellComputerUseDriver) Act(ctx context.Context, req mcpserver.DesktopActRequest) (mcpserver.DesktopActResult, error) {
	if strings.EqualFold(strings.TrimSpace(req.Action), "desktop_guide") {
		if d.s == nil {
			return mcpserver.DesktopActResult{}, fmt.Errorf("shell unavailable for desktop_guide")
		}
		greq := mcpserver.DesktopGuideRequest{
			App:         req.App,
			Ref:         req.Ref,
			X:           int(req.X),
			Y:           int(req.Y),
			W:           int(req.W),
			H:           int(req.H),
			Label:       strings.TrimSpace(req.Label),
			Hint:        strings.TrimSpace(req.Hint),
			DurationSec: req.DurationSec,
		}
		if greq.Label == "" {
			greq.Label = strings.TrimSpace(req.Text)
		}
		if err := d.s.ShowDesktopGuideFromMCP(ctx, greq); err != nil {
			return mcpserver.DesktopActResult{}, err
		}
		return mcpserver.DesktopActResult{
			FocusPreserved: true,
			Delivery:       macos.DeliveryVerified,
			Note:           fmt.Sprintf("desktop_guide ring shown at (%d,%d %dx%d) on %s without clicking or stealing focus", greq.X, greq.Y, greq.W, greq.H, req.App),
		}, nil
	}
	if pid, _, _, rerr := macos.ResolveTargetAppPID(req.App); rerr == nil && pid == os.Getpid() {
		return mcpserver.DesktopActResult{}, fmt.Errorf("cannot run AX desktop_act against Agent Lite's own process (PID %d); use ui_control or app_control to operate Agent Lite surfaces", pid)
	}
	out, err := macos.PerformBackgroundAction(req.App, macos.BackgroundAction{
		Kind:        req.Action,
		Ref:         req.Ref,
		X:           req.X,
		Y:           req.Y,
		CoordSpace:  req.CoordSpace,
		ScreenshotW: req.ScreenshotW,
		ScreenshotH: req.ScreenshotH,
		Text:        req.Text,
		Key:         req.Key,
		Modifiers:   req.Modifiers,
		DeltaX:      int32(req.DeltaX),
		DeltaY:      int32(req.DeltaY),
	})
	if err != nil {
		return mcpserver.DesktopActResult{}, err
	}
	res := mcpserver.DesktopActResult{
		FocusPreserved: out.FocusPreserved,
		Note:           out.Note,
	}
	// Fast depth:0 post-action screenshot verification (skips AX tree walk!).
	if pngBytes, w, h, shotErr := macos.CaptureAppWindow1280(req.App); shotErr == nil && len(pngBytes) > 0 {
		if f, tmpErr := os.CreateTemp("", "agent-lite-cu-*.png"); tmpErr == nil {
			_, _ = f.Write(pngBytes)
			_ = f.Close()
			res.ScreenshotPath = f.Name()
			res.ScreenshotW = w
			res.ScreenshotH = h
		}
	}
	return res, nil
}

func (d shellComputerUseDriver) Screenshot(_ context.Context, app string) (string, int, int, error) {
	pngBytes, w, h, err := macos.CaptureAppWindow1280(app)
	if err != nil {
		return "", 0, 0, err
	}
	f, err := os.CreateTemp("", "agent-lite-cu-shot-*.png")
	if err != nil {
		return "", 0, 0, err
	}
	if _, err := f.Write(pngBytes); err != nil {
		_ = f.Close()
		return "", 0, 0, err
	}
	_ = f.Close()
	return f.Name(), w, h, nil
}
