package shell

import (
	"fmt"
	"slices"
	"strings"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/artifact/preview"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

func (d *artifactDocState) modes() []string {
	modes := []string{"preview"}
	if d.current().buffer != nil {
		if d.kind == "code" {
			modes = nil
		}
		modes = append(modes, "code")
		if d.history == nil && d.meta.ID != "" {
			modes = append(modes, "edit")
		}
	}
	if d.kind == "markdown" && d.current().buffer != nil || d.kind == "docx" || d.kind == "pptx" {
		modes = append(modes, "outline")
	}
	if d.meta.ID != "" {
		modes = append(modes, "comments")
	}
	return modes
}

func artifactFill() style.Attr {
	return style.Of(style.Grow(1), style.MinHeight(0), style.MinWidth(0), style.Width(style.Fill))
}
func artifactBar(fn func()) {
	ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(4), style.NoShrink(true)).Children(fn)
}

func artifactDocReviewKey(d *artifactDocState) string {
	if d == nil {
		return ""
	}
	if d.meta.ID != "" {
		return "artifact:" + d.meta.ID
	}
	return "artifact:" + d.meta.Title
}

func isArtifactHistoryReadOnly(d *artifactDocState, x *artifactSnapshot) bool {
	if d == nil || x == nil {
		return true
	}
	if d.history != nil || d.busy {
		return true
	}
	if d.meta.HeadRevisionID != "" && x.rev.ID != "" && x.rev.ID != d.meta.HeadRevisionID {
		return true
	}
	return false
}

func (s *Shell) renderArtifactViewer(h *artifactHost) {
	d := h.doc
	x := d.current()
	if h.where != HostFloatingCard {
		s.clearStaleKeyBlockLoupe(artifactDocReviewKey(d))
	} else {
		// Floating cards still clear loupes belonging to a different session.
		st := evidenceExt(s)
		st.mu.Lock()
		wrongSess := st.loupeSessionID != "" && st.loupeSessionID != s.activeSessID()
		st.mu.Unlock()
		if wrongSess {
			s.clearStaleKeyBlockLoupe(artifactDocReviewKey(d))
		}
	}
	modes := d.modes()
	if !slices.Contains(modes, h.mode) && !(h.mode == "diff" && h.old != nil && h.next != nil) {
		h.mode = modes[0]
	}
	if x.buffer != nil && (h.mode == "edit" || h.mode == "code" || h.mode == "preview" && (d.kind == "html" || d.kind == "svg" || d.kind == "mermaid")) {
		h.prepareEditor()
	}
	if h.scroll == nil {
		h.scroll = ui.NewScrollState()
	}
	docked := h.where == HostBoard && s.isWorkbenchSessionActive()
	review := ui.NewSignal(false)
	if h.where == HostFloatingCard {
		// The card has its own window and window-relative selection bounds.
		st := s.commentStore()
		ui.Show(func() bool {
			a := st.active.Get()
			return a != nil && a.ArtifactID == d.meta.ID && a.SourceKind != "image"
		}, func() { ui.Overlay(s.renderSelectionCommentOverlay) })
	}
	ui.Column().Key("artifact-view-"+d.meta.ID).Style(artifactFill(), style.When(!docked, style.Padding(6), style.Gap(4)), style.Overflow(style.Clip)).Children(func() {
		if !docked {
			s.artifactTitle(h)
		}
		s.artifactUtilityStrip(h, modes, review)
		s.renderArtifactViewerCandidateBanners(h)
		s.renderArtifactVersionTimeline(h)
		if !docked {
			s.artifactPreviewIssues(h, false)
		}
		if d.message != "" {
			ui.Text(d.message).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
		}
		if d.conflict != nil {
			artifactBar(func() {
				if d.conflict.rev.ID != "" && d.conflict.rev.ID != d.live.rev.ID && d.conflict.buffer != nil && d.dirty() {
					mini("av-rebase", s.tr("用本地草稿覆盖新版", "Overwrite latest with local draft")).OnClick(func() {
						latest := d.conflict
						if d.dirty() && latest.buffer != nil {
							latest.buffer.Set(d.live.buffer.String())
						}
						d.live, d.conflict, d.history, d.message = latest, nil, nil, ""
						d.meta.HeadRevisionID = latest.rev.ID
						d.message = s.tr("保存将用本地草稿全文覆盖新版。", "Saving will replace the entire latest version with your draft.")
						h.mode, h.old, h.next, h.diff = "edit", nil, nil, nil
						s.invalidateArtifactHost(h)
					})
				}
				mini("av-reload", s.tr("放弃本地草稿并加载新版", "Discard local draft and load latest")).OnClick(func() {
					in := OpenArtifactIntent{ArtifactID: d.meta.ID, Host: h.where, Origin: "reload"}
					if d.conflict.rev.ID == "" && d.meta.WorkingPath != "" {
						in.Path = d.meta.WorkingPath
						in.ArtifactID = ""
					}
					_ = s.artifacts().Open(in)
				})
			})
		}
		if h.versions {
			s.artifactHistory(h)
			return
		}
		if d.history != nil {
			artifactBar(func() {
				mini("av-back", s.tr("返回工作版本", "Back to working version")).OnClick(func() { d.history = nil; h.mode = ""; s.invalidateArtifactHost(h) })
				mini("av-restore", s.tr("恢复此版本", "Restore version")).Disabled(d.busy || d.dirty() || d.conflict != nil).OnClick(func() { _ = s.artifacts().commit(d, x.rev.ID) })
				if d.dirty() {
					fine(s.tr("请先保存编辑", "Save edits first"))
				}
			})
		}
		ui.Column().Key("av-body-"+h.mode).Style(artifactFill(), style.Background(theme.SurfaceLowest), style.Radius(12), style.Overflow(style.Clip)).Children(func() {
			if s.renderArtifactWave4Body(h) {
				return
			}
			switch h.mode {
			case "comments":
				s.renderArtifactReview(h)
			case "code", "edit":
				s.renderArtifactEditor(h)
			case "diff":
				s.renderArtifactDiff(h)
			case "outline":
				if d.kind == "markdown" {
					s.artifactOutline(h)
				} else if d.kind == "pptx" {
					s.artifactSlides(h)
				} else {
					s.artifactParagraphs(h)
				}
			default:
				s.artifactPreview(h)
			}
			s.artifactReviewDrawer(h, review)
		})
	})
}

func (s *Shell) citeArtifact(d *artifactDocState) {
	x := d.current()
	ref := "artifact://" + d.meta.ID + "/" + x.rev.ID
	if !s.isWorkbenchSessionActive() {
		s.setConsoleDraft(strings.TrimSpace(s.DraftText(d.session) + "\n@" + d.meta.Title + " " + ref))
	} else if d.relative != "" && d.history == nil {
		s.wbAddChip(wbContextChip{kind: "file", id: "file:" + d.relative, label: "@" + d.relative, value: d.relative})
	} else {
		s.wbAddChip(wbContextChip{kind: "artifact", id: ref, label: "@" + d.meta.Title, value: ref})
	}
	s.ShowConsole("artifact-cite")
	s.consoleSwitchView(cViewChat)
}

func (s *Shell) artifactHistory(h *artifactHost) {
	d := h.doc
	ui.ScrollView().Style(artifactFill()).Children(func() {
		for _, r := range d.versions {
			ui.Row().Style(style.Padding(6), style.Gap(4), style.Align(style.Center)).Children(func() {
				fine(fmt.Sprintf("v%d · %s", r.Number, r.CreatedAt.Local().Format("01-02 15:04")))
				ui.Spacer()
				mini("av-version-"+r.ID, s.tr("查看", "View")).OnClick(func() {
					h.versions = false
					_ = s.artifacts().Open(OpenArtifactIntent{ArtifactID: d.meta.ID, RevisionID: r.ID, Host: h.where})
				})
				if d.current().buffer != nil && (r.ID != d.current().rev.ID || d.dirty()) {
					mini("av-compare-"+r.ID, "Diff").OnClick(func() {
						raw, err := s.artifactSvc.Blobs.Read(r.BlobHash)
						if err != nil {
							d.message = err.Error()
						} else if old := snapshotOf(d.meta, r, raw); old.buffer != nil {
							h.compare(old, d.current())
						}
						s.invalidateArtifactHost(h)
					})
				}
			})
		}
	})
}

func (s *Shell) artifactPreview(h *artifactHost) {
	d := h.doc
	x := d.current()
	switch d.kind {
	case "docx", "html", "svg", "mermaid", "pdf":
		if len(x.raw) > preview.MaxResourceBytes || x.buffer != nil && x.buffer.Len() > preview.MaxResourceBytes {
			s.artifactWebTooLarge(h)
			return
		}
	}
	if d.kind == "pdf" {
		if err := checkArtifactPDF(x.raw); err != nil {
			fine(err.Error())
			return
		}
	}
	if x.office.err != nil && d.kind != "csv" {
		fine(x.office.err.Error())
		return
	}
	switch d.kind {
	case "csv", "xlsx":
		s.artifactTable(h)
		return
	case "pptx":
		s.artifactSlides(h)
		return
	case "docx", "pdf":
		s.artifactPage(h, func() {
			if d.kind == "docx" {
				s.artifactParagraphs(h)
			} else {
				fine(s.tr("无法内嵌预览此文件", "Embedded preview unavailable"))
				mini("av-export", s.tr("在系统中打开", "Open in system")).OnClick(func() { s.openArtifactExternal(d) })
			}
		})
		return
	case "mermaid":
		s.artifactPage(h, func() {
			if x.buffer != nil {
				if g, ok := safeParseMermaidGraph(x.buffer.String()); ok {
					w, mh := g.bounds()
					accent := s.consoleAccent()
					ui.Box().Style(artifactFill(), style.Overflow(style.ScrollBoth), style.Padding(12)).Children(func() {
						ui.Box().Style(style.Width(w), style.Height(mh), style.NoShrink(true)).DrawOver(func(p *ui.Painter, r ui.Rect) {
							defer func() { _ = recover() }()
							g.draw(p, r.X, r.Y, mh, accent.Primary)
						})
					})
					return
				}
				s.renderArtifactEditor(h)
			}
		})
		return
	case "html", "svg":
		if s.panel != nil && h.win != nil {
			s.artifactPage(h, func() {
				if x.buffer != nil {
					s.renderArtifactEditor(h)
				}
			})
			return
		}
	case "image":
		if d.meta.ID == "" {
			fine(s.tr("无法预览图片", "Image unavailable"))
			return
		}
		thumb := s.thumbnail(agent.MessagePart{AssetID: x.rev.BlobHash}, artifact.ThumbMessage, "")
		ui.Box().Style(artifactFill()).Children(func() {
			ui.Show(func() bool { return thumb.Get().bitmap != nil }, func() {
				ui.Image(thumb.Peek().bitmap).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill))
			})
		})
		mini("av-image", s.tr("打开图片", "Open image")).OnClick(func() { s.showArtifactImage(d, "") })
		return
	case "markdown":
		if x.buffer != nil {
			docKey := artifactDocReviewKey(d)
			rawDoc := x.buffer.String()
			s.TrackDocDependencies(docKey, rawDoc)
			getLiveDoc := func() (string, uint64) {
				if x.buffer == nil {
					return "", 0
				}
				return x.buffer.String(), x.buffer.Version()
			}
			var onApplyDoc func(string)
			if !isArtifactHistoryReadOnly(d, x) {
				onApplyDoc = func(updated string) {
					if x.buffer != nil && !isArtifactHistoryReadOnly(d, x) {
						x.buffer.Set(updated)
						s.invalidateArtifactHost(h)
					}
				}
			}
			ui.Column().Style(artifactFill(), style.Overflow(style.Clip)).Children(func() {
				s.renderAILensStrip(docKey, d.meta.Title, rawDoc, d.meta.ID, x.rev.ID, func() {
					mini("av-loupe-btn-"+d.meta.ID, s.tr("⚖️ 对比关键块", "⚖️ Compare Key Blocks")).OnClick(func() {
						if s.isKeyBlockLoupeActiveFor(docKey) {
							s.CloseKeyBlockLoupe()
							return
						}
						docs := s.collectComparableDocsForArtifact(d)
						s.OpenKeyBlockLoupe(docKey, docs)
					})
				})
				s.renderKeyBlockLoupe("av-"+d.meta.ID, docKey)
				s.renderDocDependencyBannerLive(docKey, getLiveDoc, onApplyDoc)
				ui.ScrollView().TrackScroll(h.scroll).Style(artifactFill(), style.Padding(14)).Children(func() {
					lensSt := aiLensExt(s)
					evSt := evidenceExt(s)
					ui.DynamicOn(func() string {
						armed := lensSt.armedLensID.Get() != ""
						depRev := evSt.depRev.Get()
						_, hasLights := s.activeDocDependencies(docKey)
						return fmt.Sprintf("%t:%t:%d", armed, hasLights, depRev)
					}, func(_ string) {
						opts := s.wbMarkdownOpts()
						opts.ShareSelection = true
						opts = s.configureMarkdownReviewBlocksLive(opts, docKey, d.meta.Title, getLiveDoc, d.meta.ID, x.rev.ID, onApplyDoc)
						el := ui.Column().Selectable().Style(style.Width(style.Fill)).Children(func() {
							markdown.View(normalizeDigitLeadingInlineMath(x.buffer.String()), opts)
						})
						s.watchArtifactMarkdown(h, x, el)
					})
				})
			})
			return
		}
	}
	if x.buffer != nil {
		s.renderArtifactEditor(h)
		return
	}
	fine(s.tr("无法内嵌预览此文件", "Embedded preview unavailable"))
	if d.meta.ID != "" {
		mini("av-export", s.tr("在系统中打开", "Open in system")).OnClick(func() { s.openArtifactExternal(d) })
	}
}

func (s *Shell) artifactVersionButton(h *artifactHost) ui.Element {
	d, x := h.doc, h.doc.current()
	lbl := fmt.Sprintf("v%d", x.rev.Number)
	return ui.Row().Key("av-history").Role(ui.RoleButton).Label(lbl).Tooltip(string(x.rev.State)).Focusable().Style(
		style.Align(style.Center), style.Gap(2), style.MinHeight(23), style.Height(23), style.Padding(0, 6),
		style.Radius(7), style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Children(func() {
		ui.Text(lbl).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(550), style.TextColor(theme.Ink2), style.SingleLine(true))
		ui.Icon(lucide.ChevronDown()).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
	}).OnClick(func() {
		if !h.versions && s.artifactSvc != nil {
			d.versions, _ = s.artifactSvc.Versions(d.meta.ID)
		}
		h.versions = !h.versions
		s.invalidateArtifactHost(h)
	})
}

func (s *Shell) popArtifact(d *artifactDocState) {
	if _, err := s.TearOutSurface("artifact:" + d.meta.ID); err != nil {
		s.consoleToast(err.Error())
	}
}

func artifactPathStyle() style.Attr {
	return style.Of(style.Font(mono), style.FontSize(12), style.TextColor(theme.Ink2),
		style.SingleLine(true), style.Grow(1), style.MinWidth(0))
}

func monoRuneCols(r rune) int {
	if r >= 0x1100 {
		return 2
	}
	return 1
}

func monoStringCols(s string) int {
	n := 0
	for _, r := range s {
		n += monoRuneCols(r)
	}
	return n
}

// compactArtifactFilename preserves the tail (date/suffix + file extension)
// when the right panel is narrow so filenames like "daily/2026-12-13.md" remain
// recognizable instead of truncating to "daily/2026-12...".
func compactArtifactFilename(fullPath string, narrow bool) string {
	if !narrow {
		return fullPath
	}
	return compactArtifactFilenameForWidth(fullPath, 152)
}

// compactArtifactFilenameForWidth middle-truncates fullPath to fit availPx of
// 12px monospace space so MyGo's SingleLine ellipsis never clips the file
// extension even when the right panel is dragged down to 240pt.
func compactArtifactFilenameForWidth(fullPath string, availPx float32) string {
	if availPx <= 0 {
		return fullPath
	}
	// Conservative 7.7px per ASCII mono column leaves breathing room so SingleLine
	// never overrides our middle truncation with a trailing "…".
	maxCols := int(availPx / 7.7)
	if maxCols < 8 {
		maxCols = 8
	}
	if monoStringCols(fullPath) <= maxCols {
		return fullPath
	}
	name := fullPath
	if idx := strings.LastIndexAny(fullPath, `/\`); idx >= 0 && idx+1 < len(fullPath) {
		name = fullPath[idx+1:]
	}
	if monoStringCols(name) <= maxCols {
		return name
	}
	rs := []rune(name)
	// Reserve extension (up to 8 runes, e.g. ".docx") plus up to 2 stem chars before it.
	tailRunes := 0
	if dot := strings.LastIndexByte(name, '.'); dot > 0 && len(name)-dot <= 8 {
		extRunes := len([]rune(name[dot:]))
		tailRunes = extRunes
		extCols := monoStringCols(name[dot:])
		// Add up to 2 tail stem runes if budget allows at least 3 head cols + 1 ellipsis col.
		for extra := 1; extra <= 2 && extRunes+extra < len(rs); extra++ {
			cand := monoStringCols(string(rs[len(rs)-extRunes-extra:]))
			if cand+4 <= maxCols {
				tailRunes = extRunes + extra
			}
		}
		if extCols+2 > maxCols {
			tailRunes = extRunes
		}
	} else {
		// No short extension: keep ~40% on the tail.
		tailBudget := max(3, (maxCols-1)*2/5)
		cols := 0
		for i := len(rs) - 1; i >= 0 && tailRunes < len(rs)-2; i-- {
			w := monoRuneCols(rs[i])
			if cols+w > tailBudget {
				break
			}
			cols += w
			tailRunes++
		}
	}
	tail := string(rs[len(rs)-tailRunes:])
	tailCols := monoStringCols(tail)
	headBudget := maxCols - 1 - tailCols
	if headBudget < 2 {
		if tailCols <= maxCols-1 {
			return "…" + tail
		}
		return tail
	}
	headCols := 0
	headEnd := 0
	for headEnd < len(rs)-tailRunes {
		w := monoRuneCols(rs[headEnd])
		if headCols+w > headBudget {
			break
		}
		headCols += w
		headEnd++
	}
	if headEnd == 0 {
		return "…" + tail
	}
	return string(rs[:headEnd]) + "…" + tail
}

func (s *Shell) renderWorkbenchArtifact(h *artifactHost) {
	d, x := h.doc, h.doc.current()
	path := d.relative
	if path == "" {
		path = d.meta.Title
	}
	bar := ui.Row().Key("wbr-path").Role(ui.RoleGroup).Label(s.tr("文件路径", "File path")).Style(
		style.Width(style.Fill), style.Height(34), style.NoShrink(true), style.Align(style.Center), style.Padding(0, 6), style.Gap(3),
		style.Background(theme.SurfaceLowest), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
	)
	barSize := bar.Size()
	chromeW := float32(72) // padding (12) + gaps + tree toggle (24) + cite (24)
	if d.meta.ID != "" {
		chromeW += 76 // version button (~44) + pop out (24) + gaps
	}
	pathLabel := ui.NewMemo(func() string {
		w := barSize.Get().Width
		if w <= 0 {
			return path
		}
		return compactArtifactFilenameForWidth(path, w-chromeW)
	})
	// Mount the utility strip and body before binding Save to the editor
	// prepared for this mode. The path bar keeps its place above both.
	s.renderArtifactViewer(h)
	bar.Children(func() {
		btn := iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14}
		iconBtn("wbr-tree-toggle", s.tr("文件列表", "File list"), lucide.PanelLeft(), btn).Style(style.NoShrink(true)).
			Tooltip(s.tr("展开 / 收起文件树", "Toggle explorer")).OnClick(s.wbToggleExplorerPane)
		ui.Text(pathLabel.Get).Key("wbr-file-path").Label(path).Tooltip(path).Style(artifactPathStyle())
		if d.meta.ID != "" {
			s.artifactVersionButton(h)
			iconBtn("av-pop", s.tr("弹出", "Pop out"), lucide.ArrowUpRight(), btn).Style(style.NoShrink(true)).OnClick(func() { s.popArtifact(d) })
		}
		iconBtn("wb-prev-cite", s.tr("@ 引用到工作台", "@ Cite in Workbench"), lucide.AtSign(), btn).Style(style.NoShrink(true)).OnClick(func() { s.citeArtifact(d) })
		if d.meta.ID != "" && d.history == nil && x.buffer != nil {
			ui.Show(func() bool {
				if h.editor != nil && h.editor.Buffer == x.buffer {
					_ = h.editor.Version()
				}
				return d.dirty()
			}, func() {
				ui.Row().Key("av-save").Role(ui.RoleButton).Label(s.tr("保存", "Save")).Focusable().Style(
					style.Align(style.Center), style.Gap(4), style.MinHeight(23), style.Height(23), style.Padding(0, 7),
					style.Radius(7), style.Background(theme.SecContainer), style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Disabled(d.busy || d.conflict != nil).Children(func() {
					ui.Icon(lucide.Save()).Style(style.FontSize(12), style.TextColor(theme.OnSecContainer), style.NoShrink(true))
					ui.Text(s.tr("保存", "Save")).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
				}).OnClick(func() { _ = s.artifacts().commit(d, "") })
			})
		}
	})
}

func (s *Shell) artifactTitle(h *artifactHost) {
	d, x := h.doc, h.doc.current()
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Text(func() string {
			if h.editor != nil && h.editor.Buffer == d.live.buffer {
				_ = h.editor.Version()
			}
			if d.dirty() {
				return "● " + d.meta.Title
			}
			return d.meta.Title
		}).Style(style.FontSize(14), style.FontWeight(600), style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.TextColor(theme.Ink)).Tooltip(d.meta.WorkingPath)
		if d.meta.ID != "" {
			s.artifactVersionButton(h)
			tb := iconStyle{size: 26, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14}
			if h.where == HostBoard {
				iconBtn("av-pop", s.tr("弹出", "Pop out"), lucide.ArrowUpRight(), tb).OnClick(func() { s.popArtifact(d) })
			} else {
				iconBtn("av-dock", s.tr("收回", "Dock"), lucide.ArrowDownLeft(), tb).OnClick(func() {
					if err := s.DockSurfaceToBoard("artifact:" + d.meta.ID); err != nil {
						s.consoleToast(err.Error())
					}
				})
			}
		}
		cite := s.tr("@ 引用到工作台", "@ Cite in Workbench")
		if d.meta.ID == "" {
			if d.kind == "markdown" {
				fine("Markdown Viewer")
			}
			mini("wb-prev-cite", cite).OnClick(func() { s.citeArtifact(d) })
		} else {
			mini("wb-prev-cite", "@").Style(style.Padding(2, 6)).Label(cite).Tooltip(cite).OnClick(func() { s.citeArtifact(d) })
		}
		if d.meta.ID != "" && x.buffer != nil && d.history == nil {
			mini("av-save", s.tr("保存", "Save")).Style(style.Padding(2, 6)).Disabled(func() bool {
				if h.editor != nil && h.editor.Buffer == x.buffer {
					_ = h.editor.Version()
				}
				return d.busy || !d.dirty() || d.conflict != nil
			}).OnClick(func() { _ = s.artifacts().commit(d, "") })
		}
	})
}

type artifactAction struct {
	key      string
	label    string
	text     string
	tooltip  string
	icon     *ui.SVG
	active   func() bool
	disabled func() bool
	onClick  func(anchor ui.Rect)
}

func artifactTool(key, text string) ui.Element {
	return mini(key, text).Style(style.MinHeight(23), style.Height(23), style.Padding(1, 5), style.BorderWidth(0), style.Background(style.Transparent))
}

func artifactIconTool(key, label, text, tip string, ico *ui.SVG, showText bool, active bool) ui.Element {
	if tip == "" {
		tip = text
		if tip == "" {
			tip = label
		}
	}
	bg, fg := style.Transparent, theme.Ink2
	if active {
		bg, fg = theme.SecContainer, theme.OnSecContainer
	}
	padH := float32(6)
	if !showText || text == "" {
		padH = 5
	}
	el := ui.Row().Key(key).Role(ui.RoleButton).Label(label).Tooltip(tip).Focusable().Style(
		style.Align(style.Center), style.Justify(style.Center), style.Height(24), style.MinHeight(24), style.MinWidth(24),
		style.Padding(0, padH), style.Gap(4), style.Radius(7), style.NoShrink(true),
		style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	)
	el.Children(func() {
		if ico != nil {
			ui.Icon(ico).Style(style.FontSize(13), style.TextColor(fg), style.NoShrink(true))
		}
		if showText && text != "" {
			ui.Text(text).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true), style.NoShrink(true))
		}
	})
	return el
}

func artifactModeIcon(mode string) *ui.SVG {
	switch mode {
	case "code":
		return lucide.Code()
	case "edit":
		return lucide.Pencil()
	case "outline":
		return lucide.List()
	default:
		return lucide.Eye()
	}
}

func (s *Shell) artifactActionOverflow(key string, actions []artifactAction) {
	if len(actions) == 0 {
		return
	}
	open := ui.NewSignal(false)
	btn := iconBtn(key, s.tr("更多操作", "More actions"), lucide.Ellipsis(), iconStyle{
		size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14,
	}).OnClick(func() { open.Set(!open.Peek()) })
	ui.PopoverBase(btn, open, func(panel ui.Element) {
		panel.Key(key + "-pop").Style(
			style.Width(164), style.Padding(5), style.Radius(12), style.Gap(2),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.Elev2),
		)
		ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			for _, act := range actions {
				act := act
				text := act.text
				if text == "" {
					text = act.label
				}
				isAct := act.active != nil && act.active()
				bg, fg := style.Transparent, theme.Ink
				if isAct {
					bg, fg = theme.SecContainer, theme.OnSecContainer
				}
				var row ui.Element
				row = ui.Row().Key(key+"-"+act.key).Role(ui.RoleButton).Label(act.label).Style(
					style.Width(style.Fill), style.Height(30), style.Padding(0, 9), style.Gap(8),
					style.Radius(8), style.Align(style.Center), style.Background(bg),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				)
				if act.disabled != nil {
					row.Disabled(act.disabled)
				}
				row.Children(func() {
					if act.icon != nil {
						ui.Icon(act.icon).Style(style.FontSize(13.5), style.TextColor(fg), style.NoShrink(true))
					}
					ui.Text(text).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
				}).OnClick(func() {
					open.Set(false)
					if act.onClick != nil {
						act.onClick(btn.Bounds())
					}
				})
			}
		})
	}, ui.Placement{Side: ui.SideBottom, Offset: 4, EdgeMargin: 8})
}

func isStudioPromotableArtifactKind(kind string) bool {
	switch kind {
	case "markdown", "docx", "xlsx", "csv":
		return true
	default:
		return false
	}
}

func (s *Shell) artifactUtilityStrip(h *artifactHost, modes []string, review *ui.Signal[bool]) {
	d := h.doc
	bar := ui.Row().Key("av-tools").Style(
		style.Width(style.Fill), style.Height(34), style.NoShrink(true),
		style.Align(style.Center), style.Gap(4), style.Padding(0, 6),
		style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
	)
	size := bar.Size()
	// 3-tier responsive strip (zero horizontal scrollbar):
	// 0=wide (>=460px): icon+label, 1=medium (300..459px): icon only, 2=narrow (<300px): compact icons + vertical "..." menu
	tier := ui.NewMemo(func() int {
		w := size.Get().Width
		if w <= 0 || w >= 460 {
			return 0
		}
		if w >= 300 {
			return 1
		}
		return 2
	})
	bar.Children(func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Height(32), style.Align(style.Center), style.Gap(3)).Children(func() {
			// Mode buttons stay mounted across all widths; labels toggle cleanly via ui.Show.
			ui.Row().Style(style.Background(theme.SurfaceLow), style.Padding(2), style.Radius(10), style.Gap(1), style.NoShrink(true)).Children(func() {
				for _, mode := range modes {
					if mode == "comments" || h.mode == "comments" && mode == "edit" {
						continue
					}
					mode := mode
					name := strings.ToUpper(mode[:1]) + mode[1:]
					title := map[string]string{"preview": "阅读", "code": "源码", "edit": "编辑", "outline": "大纲"}[mode]
					lbl := s.tr(title, name)
					active := mode == h.mode
					bg, fg := style.Transparent, theme.Ink2
					if active {
						bg, fg = theme.SecContainer, theme.OnSecContainer
					}
					ui.Row().Key("av-"+mode).Role(ui.RoleButton).Label(name).Tooltip(lbl).Focusable().Style(
						style.Align(style.Center), style.Justify(style.Center), style.Height(24), style.MinHeight(24), style.MinWidth(24),
						style.Padding(0, 6), style.Gap(4), style.Radius(7), style.NoShrink(true),
						style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Children(func() {
						ui.Icon(artifactModeIcon(mode)).Style(style.FontSize(13), style.TextColor(fg), style.NoShrink(true))
						ui.Show(func() bool { return tier.Get() == 0 }, func() {
							ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true), style.NoShrink(true))
						})
					}).OnClick(func() {
						h.mode, h.versions = mode, false
						s.invalidateArtifactHost(h)
					})
				}
			})
			if h.old != nil {
				ui.Row().Key("av-diff").Role(ui.RoleButton).Label("Diff").Tooltip("Diff").Focusable().Style(
					style.Align(style.Center), style.Justify(style.Center), style.Height(24), style.MinHeight(24), style.MinWidth(24),
					style.Padding(0, 6), style.Gap(4), style.Radius(7), style.NoShrink(true),
					style.When(h.mode == "diff", style.Background(theme.SecContainer)),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Icon(lucide.FileDiff()).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.NoShrink(true))
					ui.Show(func() bool { return tier.Get() == 0 }, func() {
						ui.Text("Diff").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true), style.NoShrink(true))
					})
				}).OnClick(func() { h.mode = "diff"; s.invalidateArtifactHost(h) })
			}
			if h.versions {
				return
			}
			ui.DynamicOn(tier.Get, func(t int) {
				if h.mode == "code" || h.mode == "edit" {
					s.artifactEditorTools(h, t)
				}
				if d.kind == "pptx" && (h.mode == "preview" || h.mode == "outline") {
					s.artifactSlideTools(h, t)
				}
				if h.mode == "preview" {
					switch d.kind {
					case "pdf", "pptx", "docx", "html", "svg", "mermaid":
						s.artifactWebToolbar(h, t)
					}
				}
			})
		})
		if h.where == HostBoard && s.isWorkbenchSessionActive() && !h.versions {
			s.artifactPreviewIssues(h, true)
		}
		if s.isStrictOfficeEnabled() && d.history == nil && !h.versions && isStrictOfficeArtifactKind(d.kind) {
			soLbl := s.tr("严谨 Office", "Strict Office")
			mini("av-open-in-strict-office", soLbl).Style(
				style.MinHeight(23), style.Height(23), style.Padding(0, 7),
			).OnClick(func() {
				if err := s.openDocInStrictOffice(d); err != nil {
					s.consoleToast(err.Error())
				}
			})
		}
		if s.isArtifactStudioEnabled() && d.history == nil && !h.versions && isStudioPromotableArtifactKind(d.kind) {
			studioLbl := s.tr("转入工坊共创", "Open in Studio")
			ui.DynamicOn(tier.Get, func(t int) {
				if t == 2 || (t == 1 && d.kind == "docx" && h.mode == "preview") {
					artifactIconTool("av-open-in-studio", studioLbl, "", studioLbl, lucide.Blocks(), false, false).OnClick(func() {
						if err := s.promoteSingleArtifactToStudio(d); err != nil {
							s.consoleToast(err.Error())
						}
					})
					return
				}
				mini("av-open-in-studio", studioLbl).Style(
					style.MinHeight(23), style.Height(23), style.Padding(0, 7),
				).OnClick(func() {
					if err := s.promoteSingleArtifactToStudio(d); err != nil {
						s.consoleToast(err.Error())
					}
				})
			})
		}
		if d.meta.ID != "" && !h.versions {
			s.renderArtifactBestTakeToggle(h, tier)
			s.artifactReviewButton(h, review)
		}
	})
}

func (s *Shell) watchArtifactMarkdown(h *artifactHost, x *artifactSnapshot, el ui.Element) {
	d := h.doc
	st := s.commentStore()
	var shown *SelectionAnchor
	ui.Effect(func() {
		parts := el.SelectedTexts()
		if el.Selecting() || len(parts) == 0 {
			if shown != nil && st.active.Peek() == shown && !st.input.Peek() {
				s.dismissSelectionComment(true)
			}
			return
		}
		var text []string
		for _, p := range parts {
			text = append(text, string([]rune(p.Text)[p.Start:p.End]))
		}
		quote := strings.Join(text, "\n")
		if strings.TrimSpace(quote) == "" || d.current() != x || d.session != s.activeSessID() {
			return
		}
		a := artifact.Anchor{Type: "text", Quote: quote}
		// Rendered Markdown may span formatting syntax or repeat verbatim.
		// Only claim byte offsets when there is one exact source match.
		src := x.buffer.String()
		if start := strings.Index(src, quote); start >= 0 && start == strings.LastIndex(src, quote) {
			a = artifactTextAnchor(x, start, start+len(quote))
		}
		s.dismissSelectionComment(true)
		s.openSelectionComment(artifactSelection(d, x, a, "markdown", "", quote, parts[0].Element.Bounds()))
		shown = st.active.Peek()
	})
}

func (s *Shell) artifactPreviewIssues(h *artifactHost, docked bool) {
	x := h.doc.current()
	if len(x.office.issues) > 0 && (h.mode == "preview" || h.mode == "outline") {
		var items []string
		counts := map[string]int{}
		for _, issue := range x.office.issues {
			if counts[issue.Feature] == 0 {
				items = append(items, issue.Feature)
			}
			counts[issue.Feature] += issue.Count
		}
		for i, name := range items {
			items[i] = fmt.Sprintf("%d %s", counts[name], name)
		}
		label := s.tr("部分预览 · ", "Partial preview · ") + strings.Join(items, ", ")
		if docked {
			artifactTool("av-issues", "⚠").Label(label).Tooltip(label).OnClick(func() { s.consoleToast(label) })
		} else {
			ui.Text(label).Tooltip(label).Style(style.TextColor(theme.Ink2), style.Background(theme.SurfaceHigh), style.FontSize(11), style.Padding(3, 6), style.Radius(5), style.Width(style.Fill), style.SingleLine(true))
		}
	}
}
