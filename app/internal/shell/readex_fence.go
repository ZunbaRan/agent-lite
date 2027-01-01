package shell

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
	"agentlite/internal/uilab"
)

func hasReadexFenceHint(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "```readex") ||
		strings.Contains(low, "```uilab") ||
		strings.Contains(low, "```dil")
}

// markdownOptsForMessage returns base directly when a completed message has no
// Readex/UILab/DIL fence (0 allocations), or a per-message shallow clone with
// opts.Code["readex"|"uilab"|"dil"] bound to (sessionID, msgKey) so streaming
// updates and post-TurnDone Stream->View swaps bind to the exact same external
// uilab.LabInstance without losing user slider positions or 3D orbit angles.
func (s *Shell) markdownOptsForMessage(sessID string, m *message, base *markdown.Options) *markdown.Options {
	return s.markdownOptsForSurface(sessID, m, base, s.defaultWidgetSurfaceForActiveChat())
}

// markdownOptsForSurface attaches independent per-message code-fence renderers
// for Readex (`readex`|`uilab`|`dil`) and Inline HTML Widgets (`al-widget`),
// keeping the two feature switches completely decoupled.
func (s *Shell) markdownOptsForSurface(sessID string, m *message, base *markdown.Options, surface widgetSurfaceMode) *markdown.Options {
	if s == nil || base == nil {
		return base
	}
	readexOn := s.isReadexEnabled()
	wantReadex := readexOn && (m == nil || !m.done || hasReadexFenceHint(m.text))
	wantWidget := m == nil || m.role != roleUser && (!m.done || hasInlineWidgetFenceHint(m.text))
	if !wantReadex && !wantWidget {
		return base
	}
	sid := normalizeSessID(sessID)
	opts := cloneMarkdownOptions(base)
	if opts.Code == nil {
		opts.Code = map[string]func(*markdown.CodeBlockView){}
	}
	if wantReadex {
		msgKey := readexMsgKey(m)
		hook := func(b *markdown.CodeBlockView) {
			slot := fmt.Sprintf("line-%d", b.SourceLine())
			s.renderReadexFenceBlock(sid, msgKey, slot, b)
		}
		opts.Code["readex"] = hook
		opts.Code["uilab"] = hook
		opts.Code["dil"] = hook
	}
	if wantWidget {
		opts.Code["al-widget"] = func(b *markdown.CodeBlockView) {
			s.renderInlineWidgetFenceBlock(sid, m, surface, b)
		}
	}
	return opts
}

func (s *Shell) renderReadexFenceBlock(sessID, msgKey, labSlot string, b *markdown.CodeBlockView) {
	showSource := ui.NewSignal(false)
	s.renderReadexLabSurface(readexLabMountSpec{
		SessionID:   sessID,
		MsgKey:      msgKey,
		LabSlot:     labSlot,
		RawFn:       b.Code,
		StreamingFn: b.Open,
		ShowSource:  showSource,
		FallbackBody: func() {
			b.Body()
		},
	})
}

type readexLabMountSpec struct {
	SessionID       string
	MsgKey          string
	LabSlot         string
	WorkspaceID     string
	WorkspaceLabID  string
	InitialValues   map[string]any
	RawFn           func() string
	StreamingFn     func() bool
	ShowSource      *ui.Signal[bool]
	FallbackBody    func()
	InWorkspace     bool
	OnAskWithParams func(inst *uilab.LabInstance, snap uilab.LabStateSnapshot, rawSrc string)
}

func (s *Shell) renderReadexLabSurface(spec readexLabMountSpec) {
	st := s.readexState()
	showSrc := spec.ShowSource
	if showSrc == nil {
		showSrc = ui.NewSignal(false)
	}

	// Pre-seed instance once if opening a saved workspace LabTab with persisted values.
	seeded := false

	ui.Dynamic(func() {
		raw := ""
		if spec.RawFn != nil {
			raw = spec.RawFn()
		}
		streaming := false
		if spec.StreamingFn != nil {
			streaming = spec.StreamingFn()
		}
		showingSrc := showSrc.Get()

		compiled := uilab.Compile(raw, streaming)
		inst := st.reg.Sync(spec.SessionID, spec.MsgKey, spec.LabSlot, compiled)
		if !seeded && len(spec.InitialValues) > 0 && inst != nil {
			seeded = true
			if !inst.IsDirty() {
				applyValuesMapToInstance(inst, spec.InitialValues)
			}
		}
		labKey := inst.Key
		revSig := st.labSignal(labKey)

		lk := curLook()
		accent := s.consoleAccent()

		cardBg := theme.SurfaceLow
		if spec.InWorkspace {
			cardBg = theme.SurfaceLowest
		}

		ui.Column().Key("rxlab-"+labKey.LabIndexOrID).Style(
			style.Width(style.Fill), style.Radius(lk.ROuter), style.Overflow(style.Clip),
			style.Background(cardBg), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
		).Children(func() {
			// 1. Quiet-M3E Lab Header Bar
			title := strings.TrimSpace(compiled.Title)
			if title == "" {
				title = s.tr("交互参数实验台", "Interactive Parameter Lab")
			}
			ui.Row().Key("rxlab-hd").Style(
				style.Width(style.Fill), style.MinHeight(38), style.Padding(6, 14), style.Gap(8),
				style.Align(style.Center), style.BorderWidth(0, 0, 1, 0), style.BorderColor(lk.Divider),
			).Children(func() {
				ui.Box().Style(
					style.Width(22), style.Height(22), style.Radius(7),
					style.Background(accent.Container), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
				).Children(func() {
					ui.Icon(lucide.SlidersHorizontal()).Style(style.FontSize(12), style.TextColor(accent.OnContainer))
				})
				ui.Text(title).Style(
					style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
					style.Grow(1), style.MinWidth(0), style.SingleLine(true),
				).TooltipTruncated()

				if streaming {
					s.consolePill(s.tr("实时生成中…", "Streaming…"), accent.Container, accent.OnContainer)
				}

				srcLbl := s.tr("源码", "Source")
				if showingSrc {
					srcLbl = s.tr("交互视图", "Interactive")
				}
				s.consoleGhostBtn("rxlab-src-tog", srcLbl, func() {
					showSrc.Set(!showSrc.Peek())
				})
			})

			if showingSrc {
				ui.Column().Key("rxlab-raw").Style(style.Width(style.Fill), style.Padding(12, 14), style.Gap(6)).Children(func() {
					if spec.FallbackBody != nil {
						spec.FallbackBody()
					} else {
						ui.Text(raw).Selectable().Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
					}
				})
				return
			}

			// 2. Body: Each node renders with per-node error isolation and reactive updates via revSig.
			onValueChanged := func(markDirty bool) {
				st.bumpLabSignal(labKey, markDirty && !spec.InWorkspace)
				if spec.WorkspaceLabID != "" {
					s.scheduleSaveWorkspaceLabValues(spec.WorkspaceLabID, inst)
					s.broadcastReadexLabValues(spec.WorkspaceID, spec.WorkspaceLabID, inst)
				}
			}

			ui.Column().Key("rxlab-body").Style(
				style.Width(style.Fill), style.Padding(14, 16), style.Gap(12),
			).Children(func() {
				evSnap := inst.Evaluate()
				if len(evSnap.Children) == 0 && streaming {
					ui.Text(s.tr("正在准备交互控件与图形画布…", "Preparing interactive controls & visual canvas…")).
						Style(style.FontSize(12), style.TextColor(theme.Ink3))
				} else {
					s.renderReadexNodeList("root", evSnap.Children, inst, revSig, onValueChanged)
				}

				// Non-fatal diagnostics (only shown after fence closes so streaming never flashes partial warnings)
				if !streaming && len(evSnap.Diagnostics) > 0 {
					var errMsg string
					for _, dg := range evSnap.Diagnostics {
						if dg.Severity == uilab.SeverityError || strings.Contains(dg.Message, "truncated") || len(evSnap.Children) == 0 {
							errMsg = dg.Message
							break
						}
					}
					if errMsg != "" {
						ui.Column().Style(
							style.Width(style.Fill), style.Padding(8, 12), style.Radius(10), style.Gap(4),
							style.Background(theme.ErrBg),
						).Children(func() {
							ui.Text(s.tr("交互块解析提示：", "Lab diagnostic: ")+errMsg).
								Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
						})
					}
				}

				// 3. Action Footer Bar ("💬 追问当前参数" | "📖 在 Readex 精读展开" | "🧩 固化为微应用")
				ui.Row().Key("rxlab-ft").Style(
					style.Width(style.Fill), style.Padding(4, 0, 0, 0), style.Gap(8),
					style.Align(style.Center), style.Wrap(true),
				).Children(func() {
					s.consoleTintedBtn("rxlab-ask-params", s.tr("💬 追问当前参数", "💬 Ask With Params"), func() {
						readexSafeCall(func() {
							snap := inst.Snapshot()
							if spec.OnAskWithParams != nil {
								spec.OnAskWithParams(inst, snap, raw)
								return
							}
							// Mark dirty in session registry and focus chat composer with a helpful prompt if empty.
							if len(snap.Controls) > 0 {
								c0 := snap.Controls[0]
								inst.SetValue(c0.Name, c0.Value)
								st.bumpDirtySignal()
							}
							cur := strings.TrimSpace(s.DraftText(s.DraftSessionID()))
							if cur == "" {
								s.setConsoleDraft(s.tr("请结合我当前调整的实验参数，解释此时的变化趋势与原因。", "Explain the behavior at my current parameter values."))
							}
							s.consoleToast(s.tr("已附带当前参数快照：", "Attached parameter snapshot: ") + formatSnapshotSummary(snap))
							s.invalidate()
						})
					})

					if !spec.InWorkspace {
						s.consoleQuietBtn("rxlab-open-ws", s.tr("📖 在 Intelligent UI 展开", "📖 Open in Intelligent UI"), func() {
							readexSafeCall(func() {
								s.openInlineLabInReadex(spec.SessionID, spec.MsgKey, inst, raw)
							})
						})
					}

					ui.Spacer()
					s.consoleGhostBtn("rxlab-to-builder", s.tr("🧩 固化为微应用", "🧩 Turn into App"), func() {
						readexSafeCall(func() {
							s.promoteReadexLabToBuilder(inst, raw)
						})
					})
				})
			})
		})
	})
}

func readexSafeCall(fn func()) {
	defer func() { _ = recover() }()
	if fn != nil {
		fn()
	}
}

func (s *Shell) renderReadexNodeList(
	keyPrefix string,
	nodes []uilab.EvalNode,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
	onChanged func(markDirty bool),
) {
	// Coalesce consecutive <Preset> siblings into one horizontal wrap row for clean layout.
	i := 0
	for i < len(nodes) {
		if nodes[i].Kind == uilab.NodePreset && nodes[i].Preset != nil {
			start := i
			var presets []uilab.PresetSpec
			for i < len(nodes) && nodes[i].Kind == uilab.NodePreset && nodes[i].Preset != nil {
				presets = append(presets, *nodes[i].Preset)
				i++
			}
			s.renderReadexPresetStrip(fmt.Sprintf("%s-presets-%d", keyPrefix, start), presets, inst, onChanged)
			continue
		}
		n := nodes[i]
		nodeKey := fmt.Sprintf("%s-%d-%d", keyPrefix, i, n.Kind)
		if n.Control != nil && n.Control.Spec.Name != "" {
			nodeKey = keyPrefix + "-ctrl-" + n.Control.Spec.Name
		}
		ui.Errored(func(err error, _ func()) {
			ui.Row().Key(nodeKey+"-err").Style(
				style.Width(style.Fill), style.Padding(6, 10), style.Radius(8), style.Background(theme.ErrBg),
			).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("控件渲染已隔离异常：%v", "Widget isolated error: %v"), err)).
					Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
			})
		}, func() {
			s.renderReadexSingleNode(nodeKey, n, inst, revSig, onChanged)
		})
		i++
	}
}

func (s *Shell) renderReadexSingleNode(
	nodeKey string,
	n uilab.EvalNode,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
	onChanged func(markDirty bool),
) {
	switch n.Kind {
	case uilab.NodeRow:
		if n.Row == nil || len(n.Row.Children) == 0 {
			return
		}
		// Check if all children in this <Row> are presets or readouts or visual plots.
		allPresets := true
		for _, ch := range n.Row.Children {
			if ch.Kind != uilab.NodePreset || ch.Preset == nil {
				allPresets = false
				break
			}
		}
		if allPresets {
			var presets []uilab.PresetSpec
			for _, ch := range n.Row.Children {
				presets = append(presets, *ch.Preset)
			}
			s.renderReadexPresetStrip(nodeKey+"-p", presets, inst, onChanged)
			return
		}
		gap := float32(10)
		if n.Row.Gap > 0 {
			gap = float32(n.Row.Gap)
		}
		ui.Row().Key(nodeKey).Style(
			style.Width(style.Fill), style.Gap(gap), style.Align(style.Stretch), style.Wrap(true),
		).Children(func() {
			for idx, ch := range n.Row.Children {
				ch := ch
				chKey := fmt.Sprintf("%s-c%d", nodeKey, idx)
				minW := float32(200)
				if ch.Kind == uilab.NodeValue {
					minW = 140
				}
				ui.Column().Key(chKey).Style(style.Grow(1), style.MinWidth(minW)).Children(func() {
					s.renderReadexSingleNode(chKey, ch, inst, revSig, onChanged)
				})
			}
		})

	case uilab.NodeTabs:
		if n.Tabs == nil || len(n.Tabs.Tabs) == 0 {
			return
		}
		tabsSpec := n.Tabs
		ui.Dynamic(func() {
			_ = revSig.Get()
			ev := inst.Evaluate()
			curTabs := findEvalTabsByName(ev.Children, tabsSpec.Name)
			if curTabs == nil {
				curTabs = tabsSpec
			}
			var sgTabs []sgTab
			activeID := curTabs.ActiveID
			var activeChildren []uilab.EvalNode
			for _, tb := range curTabs.Tabs {
				sgTabs = append(sgTabs, sgTab{ID: tb.ID, Label: tb.Title})
				if tb.ID == activeID || activeChildren == nil {
					if tb.ID == activeID {
						activeChildren = tb.Children
					}
				}
			}
			if len(activeChildren) == 0 && len(curTabs.Tabs) > 0 {
				activeID = curTabs.Tabs[0].ID
				activeChildren = curTabs.Tabs[0].Children
			}
			ui.Column().Key(nodeKey).Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
				sgTabStrip(nodeKey+"-strip", sgTabs, activeID, false, func(id string) {
					readexSafeCall(func() {
						inst.SetValue(curTabs.Name, uilab.StringValue(id))
						onChanged(true)
					})
				})
				s.renderReadexNodeList(nodeKey+"-pane-"+activeID, activeChildren, inst, revSig, onChanged)
			})
		})

	case uilab.NodeControl:
		if n.Control != nil {
			s.renderReadexControl(nodeKey, *n.Control, inst, revSig, onChanged)
		}

	case uilab.NodePreset:
		if n.Preset != nil {
			s.renderReadexPresetStrip(nodeKey, []uilab.PresetSpec{*n.Preset}, inst, onChanged)
		}

	case uilab.NodeValue:
		if n.Value != nil {
			s.renderReadexValueCard(nodeKey, *n.Value, inst, revSig)
		}

	case uilab.NodeText:
		if n.Text != nil {
			s.renderReadexTextBlock(nodeKey, *n.Text, inst, revSig)
		}

	case uilab.NodeCallout:
		if n.Callout != nil {
			s.renderReadexCallout(nodeKey, *n.Callout, inst, revSig)
		}

	case uilab.NodePlot:
		if n.Plot != nil {
			s.renderReadexPlot2D(nodeKey, *n.Plot, inst, revSig)
		}

	case uilab.NodeDiagram:
		if n.Diagram != nil {
			s.renderReadexDiagram2D(nodeKey, *n.Diagram, inst, revSig)
		}

	case uilab.NodeScene3D:
		if n.Scene3D != nil {
			s.renderReadexScene3D(nodeKey, *n.Scene3D, inst, revSig, onChanged)
		}
	}
}

func findEvalTabsByName(nodes []uilab.EvalNode, name string) *uilab.EvalTabs {
	for i := range nodes {
		if nodes[i].Kind == uilab.NodeTabs && nodes[i].Tabs != nil && nodes[i].Tabs.Name == name {
			return nodes[i].Tabs
		}
		if nodes[i].Kind == uilab.NodeRow && nodes[i].Row != nil {
			if found := findEvalTabsByName(nodes[i].Row.Children, name); found != nil {
				return found
			}
		}
	}
	return nil
}

func (s *Shell) renderReadexControl(
	nodeKey string,
	ctrl uilab.EvalControl,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
	onChanged func(markDirty bool),
) {
	spec := ctrl.Spec
	lbl := strings.TrimSpace(spec.Label)
	if lbl == "" {
		lbl = spec.Name
	}

	switch ctrl.Kind {
	case uilab.ControlSlider:
		initVal := ctrl.Value.AsFloat()
		if v, ok := inst.GetValue(spec.Name); ok {
			initVal = v.AsFloat()
		}
		valSig := ui.NewSignal(initVal)
		syncingFromInst := false

		// Keep slider signal in sync when a <Preset> or Restore Snapshot mutates inst externally.
		ui.Watch(func() uint64 { return revSig.Get() }, func(_, _ uint64) {
			if v, ok := inst.GetValue(spec.Name); ok {
				fv := v.AsFloat()
				if math.Abs(valSig.Peek()-fv) > 1e-9 {
					syncingFromInst = true
					valSig.Set(fv)
					syncingFromInst = false
				}
			}
		})
		// Propagate user slider drags at 120Hz directly into LabInstance without full-window rebuilds.
		firstWatchRun := true
		ui.Watch(valSig.Get, func(next, prev float64) {
			if firstWatchRun {
				firstWatchRun = false
				return
			}
			if syncingFromInst || math.Abs(next-prev) <= 1e-12 {
				return
			}
			readexSafeCall(func() {
				if spec.Step > 0 {
					steps := math.Round((next - spec.Min) / spec.Step)
					next = math.Max(spec.Min, math.Min(spec.Max, spec.Min+steps*spec.Step))
					if cleaned, err := strconv.ParseFloat(strconv.FormatFloat(next, 'g', 12, 64), 64); err == nil {
						next = cleaned
					}
				}
				inst.SetValue(spec.Name, uilab.NumberValue(next))
				onChanged(true)
			})
		})

		ui.Row().Key(nodeKey).Style(
			style.Width(style.Fill), style.MinHeight(30), style.Gap(12), style.Align(style.Center),
		).Children(func() {
			ui.Text(lbl).Style(
				style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2),
				style.Width(104), style.NoShrink(true), style.SingleLine(true),
			).TooltipTruncated()

			sliderEl := ui.Slider(valSig, spec.Min, spec.Max)
			sliderEl.Key(nodeKey+"-sl").Label(lbl).Style(style.Grow(1), style.MinWidth(90))

			ui.Dynamic(func() {
				_ = revSig.Get()
				cur := valSig.Get()
				if v, ok := inst.GetValue(spec.Name); ok {
					cur = v.AsFloat()
				}
				disp := formatControlReadout(cur, spec.Step, spec.Unit)
				ui.Text(disp).Style(
					style.Font(mono), style.FontSize(12.5), style.FontWeight(600),
					style.FontFeatures("tnum"), style.TextColor(theme.Ink),
					style.Width(72), style.TextAlign(style.End), style.NoShrink(true), style.SingleLine(true),
				)
			})
		})

	case uilab.ControlNumber:
		step := spec.Step
		if step <= 0 {
			step = 1
		}
		ui.Dynamic(func() {
			_ = revSig.Get()
			cur := 0.0
			if v, ok := inst.GetValue(spec.Name); ok {
				cur = v.AsFloat()
			}
			ui.Row().Key(nodeKey).Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
				s.consoleQuietBtn(nodeKey+"-dec", "−", func() {
					readexSafeCall(func() {
						inst.SetValue(spec.Name, uilab.NumberValue(cur-step))
						onChanged(true)
					})
				})
				ui.Text(formatControlReadout(cur, step, spec.Unit)).Style(
					style.Font(mono), style.FontSize(12.5), style.FontWeight(600), style.FontFeatures("tnum"),
					style.TextColor(theme.Ink), style.MinWidth(64), style.TextAlign(style.Center),
				)
				s.consoleQuietBtn(nodeKey+"-inc", "+", func() {
					readexSafeCall(func() {
						inst.SetValue(spec.Name, uilab.NumberValue(cur+step))
						onChanged(true)
					})
				})
			})
		})

	case uilab.ControlChoice:
		if len(spec.Options) == 0 {
			return
		}
		ui.Dynamic(func() {
			_ = revSig.Get()
			cur := ctrl.Value.AsString()
			if v, ok := inst.GetValue(spec.Name); ok {
				cur = v.AsString()
			}
			ui.Row().Key(nodeKey).Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2))
				ui.Spacer()
				var tabs []sgTab
				for _, opt := range spec.Options {
					tabs = append(tabs, sgTab{ID: opt, Label: opt})
				}
				sgTabStrip(nodeKey+"-seg", tabs, cur, false, func(picked string) {
					readexSafeCall(func() {
						inst.SetValue(spec.Name, uilab.StringValue(picked))
						onChanged(true)
					})
				})
			})
		})

	case uilab.ControlToggle:
		ui.Dynamic(func() {
			_ = revSig.Get()
			on := ctrl.Value.AsBool()
			if v, ok := inst.GetValue(spec.Name); ok {
				on = v.AsBool()
			}
			ui.Row().Key(nodeKey).Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center)).Children(func() {
				ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
				s.consoleToggleSwitch(nodeKey+"-sw", lbl, on, func() {
					readexSafeCall(func() {
						inst.SetValue(spec.Name, uilab.BoolValue(!on))
						onChanged(true)
					})
				})
			})
		})
	}
}

func formatControlReadout(val, step float64, unit string) string {
	digits := 2
	if step > 0 {
		// Derive exact decimal places required by step (e.g. 1 -> 0, 2.5 -> 1, 0.25 -> 2, 0.005 -> 3).
		s := strconv.FormatFloat(step, 'f', 6, 64)
		s = strings.TrimRight(s, "0")
		if dot := strings.IndexByte(s, '.'); dot >= 0 {
			digits = min(4, len(s)-dot-1)
		} else {
			digits = 0
		}
	} else if math.Abs(val-math.Round(val)) < 1e-6 {
		digits = 0
	}
	numStr := strconv.FormatFloat(val, 'f', digits, 64)
	u := strings.TrimSpace(unit)
	if u == "" {
		return numStr
	}
	// Separate alphabetic/CJK units (e.g. "3.5 rad/s", "100 Hz") while keeping "%", "°", "″" flush.
	first := u[0]
	if (first >= 'A' && first <= 'Z') || (first >= 'a' && first <= 'z') || first >= 0x80 && !strings.HasPrefix(u, "°") && !strings.HasPrefix(u, "‰") {
		return numStr + " " + u
	}
	return numStr + u
}

func (s *Shell) renderReadexPresetStrip(
	nodeKey string,
	presets []uilab.PresetSpec,
	inst *uilab.LabInstance,
	onChanged func(markDirty bool),
) {
	if len(presets) == 0 {
		return
	}
	lk := curLook()
	ui.Row().Key(nodeKey).Style(
		style.Width(style.Fill), style.Gap(6), style.Align(style.Center), style.Wrap(true),
	).Children(func() {
		for idx, pr := range presets {
			pr := pr
			lbl := strings.TrimSpace(pr.Label)
			if lbl == "" {
				if pr.Reset {
					lbl = s.tr("复位", "Reset")
				} else {
					lbl = fmt.Sprintf("Preset %d", idx+1)
				}
			}
			ui.Row().Key(fmt.Sprintf("%s-%d", nodeKey, idx)).Style(
				style.Height(28), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(lbl).Children(func() {
				ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(func() {
				readexSafeCall(func() {
					inst.ApplyPreset(pr)
					onChanged(!pr.Reset || len(pr.Set) > 0)
				})
			})
		}
	})
}

func (s *Shell) renderReadexValueCard(
	nodeKey string,
	initial uilab.EvalValue,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
) {
	lk := curLook()
	ui.Dynamic(func() {
		_ = revSig.Get()
		cur := initial
		if ev := inst.Evaluate(); ev != nil {
			matched := false
			for _, ro := range ev.Readouts {
				if ro.Offset == initial.Offset {
					cur = ro
					matched = true
					break
				}
			}
			if !matched {
				for _, ro := range ev.Readouts {
					if ro.Label == initial.Label {
						cur = ro
						break
					}
				}
			}
		}
		fg := readexToneColor(s, cur.Tone)
		valStr := cur.Formatted
		if !cur.Valid {
			valStr = "—"
		}
		ui.Column().Key(nodeKey).Style(
			style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(3),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
		).Children(func() {
			if cur.Label != "" {
				ui.Text(cur.Label).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true)).TooltipTruncated()
			}
			ui.Text(valStr).Selectable().Style(
				style.Font(mono), style.FontSize(14.5), style.FontWeight(700),
				style.FontFeatures("tnum"), style.TextColor(fg), style.SingleLine(true),
			)
		})
	})
}

func (s *Shell) renderReadexTextBlock(
	nodeKey string,
	initial uilab.EvalText,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
) {
	idxLabel := nodeKey
	ui.Dynamic(func() {
		_ = revSig.Get()
		txt := initial.Text
		if ev := inst.Evaluate(); ev != nil {
			for _, cand := range ev.Texts {
				if cand.Offset == initial.Offset {
					txt = cand.Text
					break
				}
			}
		}
		if strings.TrimSpace(txt) == "" {
			return
		}
		ui.Column().Key(idxLabel).Style(style.Width(style.Fill)).Children(func() {
			markdown.View(normalizeDigitLeadingInlineMath(txt), s.imMarkdownOpts())
		})
	})
}

func (s *Shell) renderReadexCallout(
	nodeKey string,
	initial uilab.EvalCallout,
	inst *uilab.LabInstance,
	revSig *ui.Signal[uint64],
) {
	ui.Dynamic(func() {
		_ = revSig.Get()
		if ev := inst.Evaluate(); ev != nil {
			for _, c := range ev.Callouts {
				if c.Offset == initial.Offset {
					ui.Column().Key(nodeKey).Style(style.Width(style.Fill)).Children(func() {
						uilab.RenderCallout(inst, c)
					})
					return
				}
			}
		}
	})
}

func readexToneColor(s *Shell, tone string) style.Color {
	accent := s.consoleAccent()
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case "ok", "success", "green":
		return theme.OkFg
	case "warn", "warning", "orange", "amber":
		return theme.WaitFg
	case "danger", "err", "error", "red":
		return theme.ErrFg
	case "muted", "neutral":
		return theme.Ink3
	default:
		return accent.Primary
	}
}
