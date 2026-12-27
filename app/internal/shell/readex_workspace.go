package shell

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/bus"
	"agentlite/internal/readex"
	"agentlite/internal/theme"
	"agentlite/internal/uilab"
)

func (s *Shell) ensureActiveReadexWorkspace() (readex.Workspace, []readex.LabTab, bool) {
	svc := s.ReadexService()
	if svc == nil {
		return readex.Workspace{}, nil, false
	}
	st := s.readexState()
	list, _ := svc.ListWorkspaces()
	if len(list) == 0 && !st.seededShowcase {
		st.seededShowcase = true
		if ws, err := s.seedShowcaseReadexWorkspace(svc); err == nil {
			st.activeWorkspaceID = ws.ID
			list = []readex.Workspace{ws}
		}
	}
	if len(list) == 0 {
		return readex.Workspace{}, nil, false
	}

	var active readex.Workspace
	found := false
	if st.activeWorkspaceID != "" {
		for _, w := range list {
			if w.ID == st.activeWorkspaceID {
				active = w
				found = true
				break
			}
		}
	}
	if !found {
		active = list[0]
		st.activeWorkspaceID = active.ID
	}
	tabs, _ := svc.ListLabTabs(active.ID)
	if active.ActiveLabID == "" && len(tabs) > 0 {
		active, _ = svc.SetWorkspaceLayout(active.ID, active.LayoutMode, tabs[0].ID)
	}
	return active, tabs, true
}

func (s *Shell) renderReadexBoardPage() {
	st := s.readexState()
	lk := curLook()

	s.consoleModalRoot("rx-root", ui.Column().Key("rx-root").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.SurfaceLowest), modalHostStyle(),
	), func() {
		ui.Dynamic(func() {
			_ = st.wsRevSig.Get()
			ws, tabs, ok := s.ensureActiveReadexWorkspace()
			allWorkspaces, _ := s.ReadexService().ListWorkspaces()

			// Top Readex Workspace Chrome Bar
			s.renderReadexTopToolbar(ws, allWorkspaces, ok)
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(lk.Divider), style.NoShrink(true))

			if !ok {
				ui.Column().Style(style.Padding(40), style.Gap(10)).Children(func() {
					ui.Text(s.tr("暂无精读空间", "No Readex workspace yet")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("点击右上角「+ 新建精读」，或在对话中的任意交互图解卡片上点击「在 Intelligent UI 展开」。",
						"Click + New Space above, or open any inline interactive lab in Intelligent UI.")).
						Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
				})
				return
			}

			mode := ws.LayoutMode
			if !readex.ValidLayoutMode(mode) {
				mode = readex.LayoutSplit
			}

			// Main Dual-Pane / Single-Pane Body
			ui.Row().Key("rx-panes-"+ws.ID+"-"+mode).Style(
				style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
			).Children(func() {
				switch mode {
				case readex.LayoutLab:
					ui.Column().Key("rx-left-full").Style(
						style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
					).Children(func() {
						s.renderReadexLeftLabPane(ws, tabs)
					})
				case readex.LayoutReading:
					ui.Column().Key("rx-right-full").Style(
						style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
					).Children(func() {
						s.renderReadexRightReadingPane(ws, tabs)
					})
				default:
					// Dual-pane collaborative split (Pi Readex / ReadOS layout)
					ui.Column().Key("rx-left-split").Style(
						style.Width(style.Percent(47)), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0),
						style.Overflow(style.Clip), style.BorderWidth(0, 1, 0, 0), style.BorderColor(lk.Divider),
					).Children(func() {
						s.renderReadexLeftLabPane(ws, tabs)
					})
					ui.Column().Key("rx-right-split").Style(
						style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0),
						style.Overflow(style.Clip),
					).Children(func() {
						s.renderReadexRightReadingPane(ws, tabs)
					})
				}
			})

			// Modals (New Workspace / Add Lab Tab)
			s.renderReadexModals(ws)
		})
	})
}

func (s *Shell) renderReadexTopToolbar(ws readex.Workspace, all []readex.Workspace, hasWS bool) {
	st := s.readexState()
	svc := s.ReadexService()
	accent := s.consoleAccent()

	ui.Row().Key("rx-topbar").Style(
		style.Width(style.Fill), style.MinHeight(46), style.Padding(6, 16), style.Gap(8),
		style.Align(style.Center), style.Wrap(true), style.Background(theme.SurfaceLowest), style.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			style.Width(26), style.Height(26), style.Radius(8),
			style.Background(accent.Container), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		).Children(func() {
			ui.Icon(lucide.BookOpen()).Style(style.FontSize(13.5), style.TextColor(accent.OnContainer))
		})
		ui.Text("Intelligent UI").Style(style.Font(theme.Display), style.FontSize(14.5), style.FontWeight(700), style.TextColor(theme.Ink), style.NoShrink(true))

		// Workspace switcher pills when multiple Readex spaces exist
		if len(all) > 0 {
			ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Grow(1), style.MinWidth(160), style.Wrap(true)).Children(func() {
				limit := min(4, len(all))
				for i := 0; i < limit; i++ {
					item := all[i]
					on := hasWS && item.ID == ws.ID
					bg, fg, fw := theme.SurfaceLow, theme.Ink2, style.Weight(500)
					if on {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					ui.Row().Key("rx-ws-pill-"+item.ID).Style(
						style.Height(28), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						style.NoShrink(true),
					).Role(ui.RoleButton).Label(item.Title).Children(func() {
						ui.Text(truncateRunes(item.Title, 22, "…")).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						st.activeWorkspaceID = item.ID
						st.bumpWorkspaceRev()
					})
				}
			})
		} else {
			ui.Spacer()
		}

		if hasWS && svc != nil {
			cards, _ := svc.ListCards(ws.ID)
			if len(cards) > 0 {
				s.consolePill(fmt.Sprintf(s.tr("%d 张追问卡", "%d cards"), len(cards)), theme.SurfaceContainer, theme.Ink2)
			}

			s.consoleQuietBtn("rx-new-float-card", s.tr("+ 新建悬浮卡", "+ Floating Card"), func() {
				q := strings.TrimSpace(s.strSig("rx:right:ask", &st.rightAskDraft).Peek())
				if q == "" {
					q = s.tr("请帮我梳理本章推导的核心脉络与直觉几何图像", "Walk me through the core intuition and geometric picture of this derivation")
				} else {
					s.setStr("rx:right:ask", &st.rightAskDraft, "")
				}
				s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
					Question:   q,
					SourceKind: readex.SourceGeneral,
				})
			})

			// Split / Lab-only / Full-reading segmented pill
			sgTabStrip("rx-layout-seg", []sgTab{
				{ID: readex.LayoutSplit, Label: s.tr("双栏", "Split")},
				{ID: readex.LayoutLab, Label: s.tr("单栏实验", "Lab")},
				{ID: readex.LayoutReading, Label: s.tr("全宽精读", "Full Read")},
			}, ws.LayoutMode, false, func(nextMode string) {
				_, _ = svc.SetWorkspaceLayout(ws.ID, nextMode, ws.ActiveLabID)
				st.bumpWorkspaceRev()
			})
		}

		s.consolePrimaryBtn("rx-new-ws-btn", s.tr("+ 新建精读", "+ New Readex"), func() {
			st.newWsOpen = true
			st.bumpWorkspaceRev()
		})
	})
}

// ==================== LEFT PANE: INTERACTIVE PARAMETER LABS ====================

func (s *Shell) renderReadexLeftLabPane(ws readex.Workspace, tabs []readex.LabTab) {
	st := s.readexState()
	svc := s.ReadexService()
	lk := curLook()

	var activeTab *readex.LabTab
	for i := range tabs {
		if tabs[i].ID == ws.ActiveLabID {
			activeTab = &tabs[i]
			break
		}
	}
	if activeTab == nil && len(tabs) > 0 {
		activeTab = &tabs[0]
	}

	// 1. Multi-tab Lab Header Strip
	ui.Row().Key("rx-lab-tabs").Style(
		style.Width(style.Fill), style.MinHeight(40), style.Padding(6, 12), style.Gap(6),
		style.Align(style.Center), style.Background(theme.SurfaceLow),
		style.BorderWidth(0, 0, 1, 0), style.BorderColor(lk.Divider), style.NoShrink(true), style.Wrap(true),
	).Children(func() {
		for _, tb := range tabs {
			tb := tb
			on := activeTab != nil && tb.ID == activeTab.ID
			bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
			if on {
				bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
			}
			ui.Row().Key("rx-ltab-"+tb.ID).Style(
				style.Height(28), style.Padding(0, 10), style.Radius(999), style.Gap(5), style.Align(style.Center),
				style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(tb.Title).Children(func() {
				ui.Text(truncateRunes(tb.Title, 22, "…")).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
				if len(tabs) > 1 {
					ui.Box().Key("rx-ltab-del-"+tb.ID).Style(style.Padding(0, 3), style.Radius(999)).
						Role(ui.RoleButton).Label(s.tr("关闭实验标签", "Close lab tab")).Children(func() {
						ui.Text("×").Style(style.FontSize(12), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						if svc != nil {
							_ = svc.DeleteLabTab(tb.ID)
							st.bumpWorkspaceRev()
						}
					})
				}
			}).OnClick(func() {
				if svc != nil {
					_, _ = svc.SetWorkspaceLayout(ws.ID, ws.LayoutMode, tb.ID)
					st.bumpWorkspaceRev()
				}
			})
		}
		s.consoleGhostBtn("rx-add-lab-btn", s.tr("+ 实验", "+ Lab"), func() {
			st.addLabOpen = true
			st.bumpWorkspaceRev()
		})
	})

	// 2. Scrollable Active Lab Body
	scrollKey := "rx-lab-scroll:" + ws.ID
	if activeTab != nil {
		scrollKey += ":" + activeTab.ID
	}
	ui.ScrollView().Key(scrollKey).TrackScroll(s.consoleScrollState(scrollKey)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Background(theme.SurfaceLow),
	).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 14, 24, 14), style.Gap(12)).Children(func() {
			if activeTab == nil {
				ui.Column().Style(
					style.Width(style.Fill), style.Padding(28, 18), style.Radius(lk.ROuter), style.Gap(8),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
				).Children(func() {
					ui.Text(s.tr("当前精读空间尚无交互实验台", "No interactive lab tab yet")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("点击上方「+ 实验」添加自定义 <Lab> 仿真，或在下方输入框向 AI 描述你想观察的参数模型。",
						"Click + Lab above or ask in the prompt bar below.")).
						Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
				})
				return
			}

			initVals, _ := activeTab.LiveValues()
			tabCopy := *activeTab
			s.renderReadexLabSurface(readexLabMountSpec{
				SessionID:      "readex-ws-" + ws.ID,
				MsgKey:         "labtab-" + tabCopy.ID,
				LabSlot:        tabCopy.ID,
				WorkspaceID:    ws.ID,
				WorkspaceLabID: tabCopy.ID,
				InitialValues:  initVals,
				RawFn:          func() string { return tabCopy.Source },
				StreamingFn:    func() bool { return false },
				InWorkspace:    true,
				OnAskWithParams: func(_ *uilab.LabInstance, snap uilab.LabStateSnapshot, _ string) {
					q := strings.TrimSpace(s.strSig("rx:lab:ask", &st.labAskDraft).Peek())
					if q != "" {
						s.setStr("rx:lab:ask", &st.labAskDraft, "")
					} else {
						q = fmt.Sprintf(s.tr("按当前参数（%s）帮我推导并解释此时的物理与数学特征", "Explain the behavior at these parameters (%s)"), formatSnapshotSummary(snap))
					}
					s.spawnReadexParamCard(ws, tabCopy, snap, q)
				},
			})
		})
	})

	// 3. Bottom Lab Prompt Bar ("+ 向 Readex 实验台提问（回车在右侧新建带当前参数的悬浮 AI 卡）")
	submitLabAsk := func() {
		q := strings.TrimSpace(s.strSig("rx:lab:ask", &st.labAskDraft).Peek())
		if q == "" {
			return
		}
		s.setStr("rx:lab:ask", &st.labAskDraft, "")
		if activeTab != nil {
			inst := st.reg.Get("readex-ws-"+ws.ID, "labtab-"+activeTab.ID, activeTab.ID)
			if inst == nil {
				inst = st.reg.Sync("readex-ws-"+ws.ID, "labtab-"+activeTab.ID, activeTab.ID, uilab.Compile(activeTab.Source, false))
			}
			s.spawnReadexParamCard(ws, *activeTab, inst.Snapshot(), q)
			return
		}
		s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
			Question:   q,
			SourceKind: readex.SourceGeneral,
		})
	}
	ui.Row().Key("rx-lab-composer").Style(
		style.Width(style.Fill), style.Padding(8, 12), style.Gap(8), style.Align(style.Center),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1, 0, 0, 0), style.BorderColor(lk.Divider), style.NoShrink(true),
	).Children(func() {
		s.bindInput("rx:lab:ask", &st.labAskDraft, nil).
			Placeholder(s.tr("+ 向实验台提问（回车在右侧新建带当前参数的悬浮 AI 卡）…", "+ Ask with current lab params (spawns floating AI card on the right)…")).
			OnSubmit(submitLabAsk).
			Key("rx-lab-ask-in").Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
		s.consoleTintedBtn("rx-lab-ask-send", s.tr("✨ 悬浮卡", "✨ Ask Card"), submitLabAsk)
	})
}

// ==================== RIGHT PANE: READING + ABSOLUTE FLOATING CARD STACK ====================

func (s *Shell) renderReadexRightReadingPane(ws readex.Workspace, tabs []readex.LabTab) {
	st := s.readexState()
	svc := s.ReadexService()
	lk := curLook()

	var cards []readex.FollowUpCard
	if svc != nil {
		cards, _ = svc.ListCards(ws.ID)
	}

	// 1. Reading Header Bar
	docTitle := strings.TrimSpace(ws.DocTitle)
	if docTitle == "" {
		docTitle = ws.Title
	}
	ui.Row().Key("rx-read-hd").Style(
		style.Width(style.Fill), style.MinHeight(40), style.Padding(6, 16), style.Gap(10),
		style.Align(style.Center), style.Background(theme.SurfaceLowest),
		style.BorderWidth(0, 0, 1, 0), style.BorderColor(lk.Divider), style.NoShrink(true),
	).Children(func() {
		ui.Text(docTitle).Style(
			style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
			style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		).TooltipTruncated()

		ui.Text(s.tr("划选任意句子或点击公式即可悬浮追问", "Select text or click any formula to ask")).
			Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
	})

	// 2. Relative Stage: Document ScrollView underneath + Absolute Floating AI Card Stack above!
	// Opening, streaming, collapsing, or closing cards NEVER moves the document ScrollView.
	ui.Column().Key("rx-read-stage-"+ws.ID).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Position(style.Relative), style.Overflow(style.Clip),
		style.Background(theme.SurfaceLowest),
	).Children(func() {
		// Layer A: Main Derivation / Document Reader (persistent ScrollState!)
		docScrollKey := "rx-doc:" + ws.ID
		ui.ScrollView().Key("rx-doc-sv-"+ws.ID).TrackScroll(s.consoleScrollState(docScrollKey)).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			// Leave right margin room when floating cards exist on wide viewports, or generous bottom padding.
			docCol := ui.Column().Key("rx-doc-col-"+ws.ID).Style(
				style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
				style.Padding(24, 28, 120, 28), style.Gap(12),
			)
			s.attachTextSelectionComment(docCol, SelectionAnchor{
				SourceKind:        "readex",
				SourceTitle:       docTitle,
				SourceEntryID:     ws.BaseEntryID,
				AllowSideQuestion: true,
				SideQuestionLabel: s.tr("悬浮追问", "Floating Ask"),
				OnSideQuestion: func(a SelectionAnchor) {
					q := fmt.Sprintf(s.tr("请针对这段原文做深入解释与推导：\n> %s", "Explain and derive this passage in detail:\n> %s"), strings.TrimSpace(a.SelectedText))
					st.highlightedQuote = strings.TrimSpace(a.SelectedText)
					s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
						Question:   q,
						Title:      truncateRunes(strings.TrimSpace(a.SelectedText), 28, "…"),
						SourceKind: readex.SourceSelection,
						QuoteText:  strings.TrimSpace(a.SelectedText),
					})
				},
			})

			docCol.Children(func() {
				docOpts := s.configureReadexFormulaClick(s.wbMarkdownOpts(), func(tex string) {
					cleanTeX := strings.TrimSpace(tex)
					if cleanTeX == "" {
						return
					}
					q := fmt.Sprintf(s.tr("请逐步拆解并解释这条公式的物理/几何意义与每一项的含义：\n$$%s$$",
						"Explain step-by-step the meaning and derivation of each term in this formula:\n$$%s$$"), cleanTeX)
					s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
						Question:   q,
						Title:      s.tr("公式精解：", "Formula: ") + truncateRunes(cleanTeX, 24, "…"),
						SourceKind: readex.SourceFormula,
						QuoteText:  cleanTeX,
					})
				})

				docText := ws.DocMarkdown
				if strings.TrimSpace(docText) == "" {
					docText = "# " + docTitle
				}
				markdown.View(normalizeDigitLeadingInlineMath(docText), docOpts)
			})
		})

		// Layer B: Stackable, Collapsible Floating AI Follow-Up Card Stack (悬浮追问卡栈)
		if len(cards) > 0 {
			s.renderReadexFloatingCardStack(ws, tabs, cards)
		}
	})

	// 3. Bottom Reading Floating-Stack Prompt Bar
	submitRightAsk := func() {
		q := strings.TrimSpace(s.strSig("rx:right:ask", &st.rightAskDraft).Peek())
		if q == "" {
			return
		}
		s.setStr("rx:right:ask", &st.rightAskDraft, "")
		s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
			Question:   q,
			SourceKind: readex.SourceGeneral,
		})
	}
	ui.Row().Key("rx-read-composer").Style(
		style.Width(style.Fill), style.Padding(8, 14), style.Gap(8), style.Align(style.Center),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1, 0, 0, 0), style.BorderColor(lk.Divider), style.NoShrink(true),
	).Children(func() {
		s.bindInput("rx:right:ask", &st.rightAskDraft, nil).
			Placeholder(s.tr("+ 向右侧悬浮栈追加新 AI 追问卡片（支持多窗口折叠堆叠 · 主阅读位置零打断）…", "+ Append a new floating AI follow-up card to the stack…")).
			OnSubmit(submitRightAsk).
			Key("rx-right-ask-in").Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
		s.consolePrimaryBtn("rx-right-ask-send", s.tr("💬 堆叠追问", "💬 Stack Card"), submitRightAsk)
	})
}

// ==================== FLOATING FOLLOW-UP CARD STACK & FORKED CHILD SESSIONS ====================

type readexCardSpawnSpec struct {
	Title          string
	Question       string
	SourceKind     string
	QuoteText      string
	SectionHeading string
	SnapshotID     string
	WirePrefix     string
}

func (s *Shell) spawnReadexParamCard(ws readex.Workspace, tab readex.LabTab, snap uilab.LabStateSnapshot, question string) {
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	rawVals := map[string]any{}
	for _, c := range snap.Controls {
		switch c.Value.Kind {
		case uilab.KindNumber:
			rawVals[c.Name] = c.Value.Num
		case uilab.KindBool:
			rawVals[c.Name] = c.Value.Bool
		default:
			rawVals[c.Name] = c.Value.Str
		}
	}
	valBytes, _ := json.Marshal(rawVals)
	summary := formatSnapshotSummary(snap)
	savedSnap, _ := svc.CreateSnapshot(readex.Snapshot{
		WorkspaceID: ws.ID,
		LabID:       tab.ID,
		LabTitle:    tab.Title,
		ValuesJSON:  string(valBytes),
		Summary:     summary,
	})
	wireBlock := uilab.FormatViewStateBlock([]uilab.LabStateSnapshot{snap})
	s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
		Title:      truncateRunes(question, 30, "…"),
		Question:   question,
		SourceKind: readex.SourceParams,
		QuoteText:  summary,
		SnapshotID: savedSnap.ID,
		WirePrefix: wireBlock + "\n\n",
	})
}

func (s *Shell) spawnReadexFollowUpCard(ws readex.Workspace, spec readexCardSpawnSpec) {
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	st := s.readexState()
	title := strings.TrimSpace(spec.Title)
	if title == "" {
		title = truncateRunes(strings.TrimSpace(spec.Question), 32, "…")
	}
	if title == "" {
		title = s.tr("精读支线追问", "Readex Follow-Up")
	}

	parentID := strings.TrimSpace(ws.BaseSessionID)
	if parentID == "" || s.sessionByID(parentID) == nil {
		parentID = s.activeSessID()
	}
	childRec, err := s.forkChildSession(childForkSpec{
		ParentID:          parentID,
		FromEntryID:       ws.BaseEntryID,
		Title:             title,
		Surface:           "readex",
		ReadexWorkspaceID: ws.ID,
	})
	var childSessID string
	if err == nil && childRec != nil {
		childSessID = childRec.ID
		s.registerLiveReadexCardRuntime(childSessID)
	}

	card, err := svc.CreateCard(readex.FollowUpCard{
		WorkspaceID:    ws.ID,
		SessionID:      childSessID,
		Title:          title,
		SourceKind:     spec.SourceKind,
		QuoteText:      spec.QuoteText,
		SectionHeading: spec.SectionHeading,
		SnapshotID:     spec.SnapshotID,
		State:          readex.CardOpen,
	})
	if err != nil {
		s.consoleToast(err.Error())
		return
	}
	// Tidy stack: collapse older unpinned open cards so the newly spawned card takes center focus.
	_, _ = svc.FocusCard(ws.ID, card.ID, true)
	st.bumpWorkspaceRev()

	if childSessID != "" && strings.TrimSpace(spec.Question) != "" {
		// Attach compact document context on the first turn if the parent session did not originate this document.
		docCtx := ""
		if strings.TrimSpace(ws.DocMarkdown) != "" {
			excerpt := truncateRunes(ws.DocMarkdown, 2400, "\n…")
			docCtx = fmt.Sprintf("[context]\nReadex Document: %s\n%s\n[/context]\n\n", ws.Title, excerpt)
		}
		s.sendReadexCardTurn(childSessID, spec.Question, docCtx+spec.WirePrefix)
	}
}

func (s *Shell) sendReadexCardTurn(sideID, displayQuestion, wireExtraPrefix string) {
	displayQuestion = strings.TrimSpace(displayQuestion)
	if displayQuestion == "" || sideID == "" {
		return
	}
	rec := s.sessionByID(sideID)
	if rec == nil {
		return
	}
	s.registerLiveReadexCardRuntime(sideID)
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	cst := s.sess.cache[sideID]
	if cst == nil {
		cst = &cachedChatState{}
		s.sess.cache[sideID] = cst
	}
	now := s.data.Now()
	cst.msgs = append(cst.msgs, &message{
		id:        s.nextMsgID(),
		role:      roleUser,
		text:      displayQuestion,
		done:      true,
		createdAt: now,
	})
	firstTurn := !cst.scopeSent
	ctxPrefix := bus.FormatNow(now) + s.lockSessionLangPrefixFor(sideID) + s.chatScopePrefixFor(sideID)
	wire := ctxPrefix + wireExtraPrefix + displayQuestion
	if firstTurn {
		wire += fmt.Sprintf(
			"\n\n[side_task_scope: id=%s | parent=%s | title=%s — Readex floating follow-up card; answer concisely with clear mathematical formulas ($...$ / $$...$$) or a compact ```readex interactive block when helpful.]",
			sideID, rec.ParentID, rec.Title,
		)
		cst.scopeSent = true
	}
	cst.running = true
	s.notifyReadexCardSessionEvent(sideID)

	b := s.backendForSession(sideID)
	if b == nil {
		cst.running = false
		s.notifyReadexCardSessionEvent(sideID)
		return
	}
	// Rebind SessionFile if this card's idle runtime was previously evicted by the max-3 LRU!
	if rec.SessionFile != "" {
		boundFile, boundOK := s.sessionBackendBound(sideID)
		if sc, ok := b.(agent.SessionController); ok && sc != nil && (!boundOK || boundFile != filepath.Clean(rec.SessionFile)) {
			_, _ = sc.SwitchSession(rec.SessionFile)
			s.markSessionBackendBound(sideID, rec.SessionFile)
		}
	}
	go func() {
		if err := b.Prompt(wire); err != nil {
			s.onMainNoInv(func() {
				cst.running = false
				cst.msgs = append(cst.msgs, &message{
					id:     s.nextMsgID(),
					role:   roleNotice,
					text:   err.Error(),
					isErr:  true,
					done:   true,
				})
				s.notifyReadexCardSessionEvent(sideID)
			})
		}
	}()
}

func (s *Shell) renderReadexFloatingCardStack(ws readex.Workspace, tabs []readex.LabTab, cards []readex.FollowUpCard) {
	st := s.readexState()
	svc := s.ReadexService()
	lk := curLook()
	accent := s.consoleAccent()

	ui.Column().Key("rx-card-stack-"+ws.ID).Style(
		style.Position(style.Absolute), style.Top(14), style.Right(18),
		style.Width(392), style.MaxWidth(style.Percent(92)), style.ZIndex(25),
		style.Gap(8),
	).OnClick(func() {}).Children(func() {
		for _, card := range cards {
			card := card
			if card.State != readex.CardOpen {
				// Collapsed 1-line Quiet-M3E Floating Capsule Card
				ui.Row().Key("rx-fcard-col-"+card.ID).Style(
					style.Width(style.Fill), style.MinHeight(36), style.Padding(6, 12), style.Radius(14), style.Gap(8),
					style.Align(style.Center), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(lk.TileBorder), style.Shadow(theme.Elev2),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(card.Title).Children(func() {
					ui.Icon(lucide.MessageCircle()).Style(style.FontSize(13), style.TextColor(accent.Primary), style.NoShrink(true))
					ui.Text(card.Title).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
						style.Grow(1), style.MinWidth(0), style.SingleLine(true),
					).TooltipTruncated()
					ui.Icon(lucide.ChevronDown()).Style(style.FontSize(13.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					iconBtn("rx-fc-close-"+card.ID, s.tr("归档追问卡", "Archive card"), iconClose, iconStyle{
						size: 22, iconPx: 12, fg: theme.Ink3, hover: theme.SurfaceContainer,
					}).OnClick(func() {
						if svc != nil {
							_, _ = svc.SetCardState(card.ID, readex.CardArchived)
							st.bumpWorkspaceRev()
						}
					})
				}).OnClick(func() {
					if svc != nil {
						_, _ = svc.FocusCard(ws.ID, card.ID, true)
						st.bumpWorkspaceRev()
					}
				})
				continue
			}

			// Expanded Floating AI Follow-Up Card
			ui.Column().Key("rx-fcard-open-"+card.ID).Style(
				style.Width(style.Fill), style.Radius(16), style.Overflow(style.Clip),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.32)),
				style.Shadow(theme.Elev3),
			).Children(func() {
				// Card Header
				ui.Row().Style(
					style.Width(style.Fill), style.Padding(9, 12), style.Gap(6),
					style.Align(style.Center), style.Background(theme.SurfaceLow),
					style.BorderWidth(0, 0, 1, 0), style.BorderColor(lk.Divider),
				).Children(func() {
					ui.Icon(lucide.MessageCircle()).Style(style.FontSize(13), style.TextColor(accent.Primary), style.NoShrink(true))
					ui.Text(card.Title).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
						style.Grow(1), style.MinWidth(0), style.SingleLine(true),
					).TooltipTruncated()

					pinFg := theme.Ink3
					if card.Pinned {
						pinFg = accent.Primary
					}
					iconBtn("rx-fc-pin-"+card.ID, s.tr("固定展开", "Pin open"), lucide.Pin(), iconStyle{
						size: 24, iconPx: 12, fg: pinFg, hover: theme.SurfaceHigh,
					}).OnClick(func() {
						if svc != nil {
							_, _ = svc.SetCardPinned(card.ID, !card.Pinned)
							st.bumpWorkspaceRev()
						}
					})
					if card.SessionID != "" {
						iconBtn("rx-fc-quote-"+card.ID, s.tr("引用回主对话", "Quote to main chat"), lucide.CornerUpLeft(), iconStyle{
							size: 24, iconPx: 12, fg: theme.Ink3, hover: theme.SurfaceHigh,
						}).OnClick(func() {
							s.QuoteSideTaskToParent(card.SessionID, "")
							s.consoleToast(s.tr("已将该追问卡结论引用至主对话输入框", "Quoted card insight to main chat composer"))
						})
					}
					iconBtn("rx-fc-min-"+card.ID, s.tr("折叠为胶囊", "Collapse card"), lucide.Minus(), iconStyle{
						size: 24, iconPx: 12, fg: theme.Ink3, hover: theme.SurfaceHigh,
					}).OnClick(func() {
						if svc != nil {
							_, _ = svc.SetCardState(card.ID, readex.CardCollapsed)
							st.bumpWorkspaceRev()
						}
					})
					iconBtn("rx-fc-arch-"+card.ID, s.tr("关闭卡片", "Archive card"), iconClose, iconStyle{
						size: 24, iconPx: 12, fg: theme.Ink3, hover: theme.SurfaceHigh,
					}).OnClick(func() {
						if svc != nil {
							_, _ = svc.SetCardState(card.ID, readex.CardArchived)
							st.bumpWorkspaceRev()
						}
					})
				})

				// Snapshot / Formula / Quote Anchor Strip (with 1-click "还原当时参数"!)
				if card.SnapshotID != "" && svc != nil {
					if snap, err := svc.GetSnapshot(card.SnapshotID); err == nil {
						ui.Row().Style(
							style.Width(style.Fill), style.Padding(6, 12), style.Gap(6), style.Align(style.Center),
							style.Background(accent.Container.Alpha(0.45)),
						).Children(func() {
							ui.Text("🎛 " + snap.Summary).Style(
								style.Font(mono), style.FontSize(11), style.TextColor(accent.OnContainer),
								style.Grow(1), style.MinWidth(0), style.SingleLine(true),
							).TooltipTruncated()
							s.consoleGhostBtn("rx-fc-restore-"+card.ID, s.tr("还原参数", "Restore"), func() {
								s.restoreReadexSnapshotValues(ws, tabs, snap)
							})
						})
					}
				} else if strings.TrimSpace(card.QuoteText) != "" {
					prefix := "❝ "
					if card.SourceKind == readex.SourceFormula {
						prefix = "∑ "
					}
					ui.Row().Style(
						style.Width(style.Fill), style.Padding(6, 12), style.Background(theme.SurfaceLow),
					).Children(func() {
						ui.Text(prefix + truncateRunes(strings.ReplaceAll(card.QuoteText, "\n", " "), 64, "…")).Style(
							style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true),
						).TooltipTruncated()
					})
				}

				// Isolated Card ScrollView + Zero-Invalidation 120Hz Stream Body
				ui.ScrollView().Key("rx-fc-sv-"+card.ID).TrackScroll(s.consoleScrollState("rx-card:"+card.ID)).Style(
					style.Width(style.Fill), style.MaxHeight(285), style.MinHeight(64),
				).Children(func() {
					sig := st.cardSignal(card.SessionID)
					ui.Dynamic(func() {
						_ = sig.Get()
						s.renderReadexCardMessages(card)
					})
				})

				// In-Card Follow-Up Composer
				draft := st.cardDrafts[card.ID]
				inKey := "rx:card:in:" + card.ID
				sendFollowUp := func() {
					txt := strings.TrimSpace(s.strSig(inKey, &draft).Peek())
					if txt == "" || card.SessionID == "" {
						return
					}
					st.cardDrafts[card.ID] = ""
					s.setStr(inKey, &draft, "")
					s.sendReadexCardTurn(card.SessionID, txt, "")
				}
				ui.Row().Style(
					style.Width(style.Fill), style.Padding(7, 10), style.Gap(6), style.Align(style.Center),
					style.BorderWidth(1, 0, 0, 0), style.BorderColor(lk.Divider),
				).Children(func() {
					s.bindInput(inKey, &draft, func(v string) { st.cardDrafts[card.ID] = v }).
						Placeholder(s.tr("在此悬浮卡内继续追问…", "Follow up in this card…")).
						OnSubmit(sendFollowUp).
						Key("rx-fc-in-" + card.ID).Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
					s.consoleQuietBtn("rx-fc-send-"+card.ID, "↑", sendFollowUp)
				})
			})
		}
	})
}

func (s *Shell) ensureReadexCardHydrated(card readex.FollowUpCard) *cachedChatState {
	if s == nil || card.SessionID == "" {
		return nil
	}
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	if cst := s.sess.cache[card.SessionID]; cst != nil {
		return cst
	}
	cst := &cachedChatState{}
	s.sess.cache[card.SessionID] = cst

	rec := s.sessionByID(card.SessionID)
	if rec == nil || strings.TrimSpace(rec.SessionFile) == "" {
		return cst
	}
	sessID := card.SessionID
	sessFile := rec.SessionFile
	forkCutoffMs := rec.CreatedAt.UnixMilli() - 250

	go func() {
		b := s.backendForSession(sessID)
		sc, ok := b.(agent.SessionController)
		if !ok || sc == nil {
			return
		}
		sm, err := sc.SwitchSession(sessFile)
		if err != nil {
			return
		}
		s.markSessionBackendBound(sessID, sessFile)
		s.registerLiveReadexCardRuntime(sessID)

		// Extract only the turns belonging to this Readex follow-up card (after forkCutoffMs),
		// falling back to the final user..assistant exchange if timestamps are absent.
		startIdx := -1
		if forkCutoffMs > 0 {
			for i, item := range sm {
				if item.Role == "user" && item.Timestamp >= forkCutoffMs {
					startIdx = i
					break
				}
			}
		}
		if startIdx < 0 {
			for i := len(sm) - 1; i >= 0; i-- {
				if sm[i].Role == "user" {
					startIdx = i
					break
				}
			}
		}
		var tail []agent.SessionMessage
		if startIdx >= 0 {
			tail = sm[startIdx:]
		}
		s.onMainNoInv(func() {
			cur := s.sess.cache[sessID]
			if cur == nil || len(cur.msgs) > 0 {
				return
			}
			for _, m := range s.sessionMessagesToMsgs(tail) {
				m.id = s.nextMsgID()
				m.done = true
				cur.msgs = append(cur.msgs, m)
			}
			cur.scopeSent = len(cur.msgs) > 0
			s.notifyReadexCardSessionEvent(sessID)
		})
	}()
	return cst
}

func (s *Shell) renderReadexCardMessages(card readex.FollowUpCard) {
	cst := s.ensureReadexCardHydrated(card)
	ui.Column().Style(style.Width(style.Fill), style.Padding(10, 12), style.Gap(10)).Children(func() {
		if cst == nil || len(cst.msgs) == 0 {
			if cst != nil && cst.running {
				ui.Text(s.tr("正在准备上下文并推演回答…", "Preparing context & deriving answer…")).
					Style(style.FontSize(12), style.TextColor(theme.Ink3))
			} else {
				ui.Text(s.tr("暂无追问记录，可在下方输入框继续提问。", "No messages yet; ask a follow-up below.")).
					Style(style.FontSize(12), style.TextColor(theme.Ink3))
			}
			return
		}
		baseOpts := s.imStreamMarkdownOpts()
		agentCount := 0
		for idx, m := range cst.msgs {
			if m == nil || m.role == roleStep || (m.role == roleAgent && m.provisional && m.done) {
				continue
			}
			if m.role == roleUser {
				// Skip repeating the first user question if it matches the card header; show subsequent follow-ups cleanly.
				if idx == 0 {
					continue
				}
				ui.Row().Key(fmt.Sprintf("rxc-u-%d", m.id)).Style(
					style.Padding(6, 10), style.Radius(10), style.Background(theme.SecContainer),
				).Children(func() {
					ui.Text(m.text).Selectable().Style(style.FontSize(12), style.TextColor(theme.OnSecContainer))
				})
				continue
			}
			if m.role == roleNotice {
				fg := theme.Ink3
				if m.isErr {
					fg = theme.ErrFg
				}
				ui.Text(m.text).Style(style.FontSize(11.5), style.TextColor(fg))
				continue
			}
			agentCount++
			mOpts := s.markdownOptsForMessage(card.SessionID, m, baseOpts)
			ui.Column().Key(fmt.Sprintf("rxc-a-%d", m.id)).Style(style.Width(style.Fill)).Children(func() {
				if m.done {
					markdown.View(normalizeDigitLeadingInlineMath(m.text), mOpts)
				} else {
					sigs := streamExt(s).ensureMsgSigs(m)
					markdown.Stream(sigs.text, sigs.done, mOpts)
				}
			})
		}
		if cst.running && agentCount == 0 {
			ui.Text(s.tr("正在思考与推导…", "Deriving…")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
	})
}

func (s *Shell) restoreReadexSnapshotValues(ws readex.Workspace, tabs []readex.LabTab, snap readex.Snapshot) {
	vals, err := snap.Values()
	if err != nil || len(vals) == 0 {
		return
	}
	st := s.readexState()
	svc := s.ReadexService()
	targetLabID := snap.LabID
	if targetLabID == "" {
		targetLabID = ws.ActiveLabID
	}
	if targetLabID == "" && len(tabs) > 0 {
		targetLabID = tabs[0].ID
	}
	var src string
	for _, tb := range tabs {
		if tb.ID == targetLabID {
			src = tb.Source
			break
		}
	}
	inst := st.reg.Sync("readex-ws-"+ws.ID, "labtab-"+targetLabID, targetLabID, uilab.Compile(src, false))
	applyValuesMapToInstance(inst, vals)
	st.bumpLabSignal(inst.Key, false)
	if svc != nil && targetLabID != "" {
		_, _ = svc.UpdateLabValues(targetLabID, snap.ValuesJSON)
		if ws.ActiveLabID != targetLabID {
			_, _ = svc.SetWorkspaceLayout(ws.ID, ws.LayoutMode, targetLabID)
			st.bumpWorkspaceRev()
		}
	}
	s.consoleToast(s.tr("已还原当时实验参数：", "Restored parameter snapshot: ") + snap.Summary)
}

func (s *Shell) renderReadexModals(ws readex.Workspace) {
	st := s.readexState()
	svc := s.ReadexService()
	if svc == nil {
		return
	}

	if st.newWsOpen {
		closeNewWs := func() {
			st.newWsOpen = false
			st.bumpWorkspaceRev()
		}
		s.consoleModalDialog("rx-new-ws-modal", s.tr("新建 Intelligent UI 精读空间", "New Intelligent UI Workspace"),
			s.tr("粘贴论文章节、公式推导或技术笔记 Markdown，进入双栏仿真与悬浮追问。", "Paste a Markdown chapter, mathematical proof, or technical note for split-pane simulation & floating follow-ups."),
			540, closeNewWs, func() {
				modalFieldLabel(s.tr("精读主题", "Title"))
				s.bindInput("rx:newws:title", &st.newWsTitle, nil).
					Placeholder(s.tr("例如：拉格朗日力学与双摆流形推导", "e.g., Lagrangian Mechanics & Torus Manifold")).
					Key("rx-newws-title").Style(style.Width(style.Fill), s.consoleInputStyle())
				modalFieldLabel(s.tr("精读正文（支持 $...$ 与 $$...$$ 数学公式）", "Markdown Content (supports $...$ and $$...$$ TeX formulas)"))
				s.bindArea("rx:newws:doc", &st.newWsDoc, nil).Lines(5, 10).
					Placeholder(s.tr("# 第一节 ...\n\n输入或粘贴要精读的文稿内容…", "# Section 1 ...\n\nPaste Markdown content to study...")).
					Key("rx-newws-doc").Style(modalAreaStyle())
				modalFooter(func() {
					s.consoleQuietBtn("rx-newws-cancel", s.tr("取消", "Cancel"), closeNewWs)
					s.consolePrimaryBtn("rx-newws-create", s.tr("创建并打开", "Create & Open"), func() {
						ti := strings.TrimSpace(s.strSig("rx:newws:title", &st.newWsTitle).Peek())
						doc := strings.TrimSpace(s.strSig("rx:newws:doc", &st.newWsDoc).Peek())
						if ti == "" {
							ti = s.tr("未命名精读笔记", "Untitled Readex Note")
						}
						if doc == "" {
							doc = "# " + ti + "\n\n" + s.tr("划选任意句子、点击数学公式，或在左侧添加 `<Lab>` 参数仿真实验台即可开始交互精读。", "Select text, click formulas, or add an interactive <Lab> on the left.")
						}
						created, err := svc.CreateWorkspace(readex.Workspace{
							Title:         ti,
							DocTitle:      ti,
							DocMarkdown:   doc,
							BaseSessionID: s.activeSessID(),
							LayoutMode:    readex.LayoutSplit,
						})
						if err != nil {
							s.consoleToast(err.Error())
							return
						}
						s.setStr("rx:newws:title", &st.newWsTitle, "")
						s.setStr("rx:newws:doc", &st.newWsDoc, "")
						st.newWsOpen = false
						st.activeWorkspaceID = created.ID
						st.bumpWorkspaceRev()
					})
				})
			})
	}

	if st.addLabOpen {
		closeAddLab := func() {
			st.addLabOpen = false
			st.bumpWorkspaceRev()
		}
		s.consoleModalDialog("rx-add-lab-modal", s.tr("添加交互参数实验台", "Add Interactive Lab Tab"),
			s.tr("输入 <Lab> 标签描述（支持 <Slider>、<Preset>、<Plot>、<Diagram>、<Scene3D>）。", "Enter <Lab> markup (<Slider>, <Preset>, <Plot>, <Diagram>, <Scene3D>)."),
			560, closeAddLab, func() {
				modalFieldLabel(s.tr("实验台标题", "Lab Title"))
				s.bindInput("rx:newlab:title", &st.newLabTitle, nil).
					Placeholder(s.tr("例如：阻尼谐振子相空间", "e.g., Damped Harmonic Oscillator")).
					Key("rx-newlab-title").Style(style.Width(style.Fill), s.consoleInputStyle())
				modalFieldLabel(s.tr("<Lab> 源码", "<Lab> Markup"))
				s.bindArea("rx:newlab:src", &st.newLabSource, nil).Lines(6, 12).
					Placeholder(`<Lab title="阻尼谐振子">
  <Slider name="g" label="阻尼系数 γ" min="0" max="1.5" step="0.05" value="0.25" />
  <Slider name="w" label="角频率 ω" min="1" max="10" step="0.2" value="4.0" />
  <Plot title="位移响应 x(t)" x="t" from="0" to="10">
    <Curve y="exp(-g*t)*cos(w*t)" label="x(t)" />
    <Curve y="exp(-g*t)" label="包络线" dashed tone="muted" />
  </Plot>
</Lab>`).
					Key("rx-newlab-src").Style(modalAreaStyle())
				modalFooter(func() {
					s.consoleQuietBtn("rx-newlab-cancel", s.tr("取消", "Cancel"), closeAddLab)
					s.consolePrimaryBtn("rx-newlab-save", s.tr("添加实验标签", "Add Lab Tab"), func() {
						ti := strings.TrimSpace(s.strSig("rx:newlab:title", &st.newLabTitle).Peek())
						src := strings.TrimSpace(s.strSig("rx:newlab:src", &st.newLabSource).Peek())
						if src == "" {
							src = defaultOscillatorLabSource
						}
						if ti == "" {
							if c := uilab.Compile(src, false); c != nil && c.Title != "" {
								ti = c.Title
							} else {
								ti = s.tr("新实验台", "New Lab")
							}
						}
						tab, err := svc.UpsertLabTab(readex.LabTab{
							WorkspaceID: ws.ID,
							Title:       ti,
							Source:      src,
						})
						if err != nil {
							s.consoleToast(err.Error())
							return
						}
						_, _ = svc.SetWorkspaceLayout(ws.ID, ws.LayoutMode, tab.ID)
						s.setStr("rx:newlab:title", &st.newLabTitle, "")
						s.setStr("rx:newlab:src", &st.newLabSource, "")
						st.addLabOpen = false
						st.bumpWorkspaceRev()
					})
				})
			})
	}
}
