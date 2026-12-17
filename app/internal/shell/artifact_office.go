package shell

import (
	"fmt"
	"strconv"
	"strings"

	"agentlite/internal/artifact"
	"agentlite/internal/artifact/formats"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

type artifactOffice struct {
	sheets      []formats.TableData
	styles      []formats.CellStyle
	activeSheet int
	document    formats.DocumentData
	headings    []int
	slides      []formats.Slide
	issues      []formats.PreviewIssue
	err         error
}

func parseArtifactOffice(kind string, raw []byte) (o artifactOffice) {
	switch kind {
	case "csv":
		var sheet formats.TableData
		sheet, o.err = formats.ParseCSV(raw)
		sheet.Name = "Sheet1"
		o.sheets = []formats.TableData{sheet}
	case "xlsx":
		var wb formats.WorkbookData
		wb, o.err = formats.ParseXLSX(raw)
		o.sheets, o.styles, o.activeSheet, o.issues = wb.Sheets, wb.Styles, wb.ActiveSheet, wb.Issues
	case "docx":
		o.document, o.err = formats.ParseDOCX(raw)
		o.issues = o.document.Issues
		for i, p := range o.document.Paragraphs {
			if p.Level > 0 {
				o.headings = append(o.headings, i)
			}
		}
	case "pptx":
		var deck formats.PresentationData
		deck, o.err = formats.ParsePPTX(raw)
		o.slides, o.issues = deck.Slides, deck.Issues
	}
	return
}

func artifactColumn(n int) string {
	name := ""
	for n++; n > 0; n = (n - 1) / 26 {
		name = string(rune('A'+(n-1)%26)) + name
	}
	return name
}

func artifactIndexes(n int) []int {
	ids := make([]int, n)
	for i := range ids {
		ids[i] = i
	}
	return ids
}

type sheetSelection struct {
	coord string
	cell  formats.Cell
	merge string
}

func (sel sheetSelection) anchor(sheet string) artifact.Anchor {
	return artifact.Anchor{Type: "spreadsheet", Quote: truncateRunes(sel.cell.Display, 512, "…"), Data: map[string]any{"sheet": sheet, "cellRange": sel.coord}}
}

func (sel sheetSelection) quoteText() string {
	quote := sel.cell.Display
	if sel.cell.Formula != "" {
		formula := "=" + strings.TrimPrefix(sel.cell.Formula, "=")
		if quote != formula {
			quote = strings.TrimSpace(quote + "\n" + formula)
		}
	}
	return quote
}

func sheetCellSelection(d *artifactDocState, x *artifactSnapshot, sheet string, sel sheetSelection, rect ui.Rect) SelectionAnchor {
	a := sel.anchor(sheet)
	return artifactSelection(d, x, a, "sheet", artifactAnchorLabel(a), sel.quoteText(), rect)
}

func (s *Shell) sheetInspector(h *artifactHost, t formats.TableData, dirty bool) {
	d, x := h.doc, h.doc.current()
	ui.Dynamic(func() {
		sel := h.selection.Get()
		if sel.coord == "" {
			fine(s.tr("选择单元格查看完整值", "Select a cell to inspect its value"))
			return
		}
		// A quick review pins its revision and coordinate before accepting
		// input. A later selection cannot steal an existing draft.
		pinned := d.pending.RevisionID == x.rev.ID && d.pending.Anchor.Type == "spreadsheet" && d.pending.Place.Sheet == t.Name && d.pending.Anchor.Data["cellRange"] == sel.coord
		quick := ui.NewSignal(pinned && !dirty)
		stage := func() {
			if d.current() != x || d.session != s.activeSessID() || dirty {
				return
			}
			if d.pending.RevisionID == "" {
				d.pending = d.commentInput(x, sel.anchor(t.Name))
			}
			if d.pending.RevisionID != x.rev.ID || d.pending.Place.Sheet != t.Name || d.pending.Anchor.Data["cellRange"] != sel.coord {
				return
			}
			if strings.TrimSpace(d.draft.Peek()) == "" {
				quick.Set(!quick.Peek())
				if !quick.Peek() {
					d.pending = artifact.CommentInput{}
				}
				return
			}
			s.saveArtifactComment(d, true)
		}
		ui.Column().Style(style.Width(style.Fill), style.Gap(3), style.Background(theme.SurfaceLow), style.Padding(5)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(4)).Children(func() {
				name := t.Name + "!" + sel.coord
				if sel.merge != "" {
					name += " · " + sel.merge
				}
				ui.Text(name).Tooltip(name).Style(style.Grow(1), style.MinWidth(0), style.FontSize(12), style.FontWeight(600), style.SingleLine(true), style.TextColor(theme.Ink))
				mini("sheet-copy", s.tr("复制", "Copy")).Style(style.Padding(1, 6)).OnClick(func() { s.copyText(sel.cell.Display) })
				comment := artifactTool("sheet-comment", s.tr("批注", "Comment"))
				comment.OnClick(func() {
					s.inlineArtifactComment(h, sheetCellSelection(d, x, t.Name, sel, comment.Bounds()))
				})
				if d.meta.ID != "" && !dirty && (d.pending.RevisionID == "" || pinned) {
					artifactIconTool("sheet-stage", "Add to Review", "", s.tr("加入评审", "Add to Review"), lucide.Plus(), false, false).OnClick(stage)
				}
			})
			ui.Show(quick, func() {
				ui.TextInput(d.draft).Placeholder(s.tr("输入评审意见，回车暂存", "Type a review and press Return")).OnSubmit(stage).Label("Cell review").Style(fieldStyle())
			})
			ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(88)).Children(func() {
				ui.Column().Selectable().Style(style.Width(style.Fill)).Children(func() {
					ui.Text(sel.cell.Display).Style(style.Width(style.Fill), style.FontSize(13), style.FontFeatures("tnum"), style.TextColor(theme.Ink))
					if sel.cell.Formula != "" && sel.cell.HasCached {
						fine("=" + sel.cell.Formula)
					}
				})
			})
		})
	})
}

// Only edited CSV snapshots need reparsing. Reject stale completions on
// revision change, subsequent edits, or host migration.
func (s *Shell) editedCSV(h *artifactHost, x *artifactSnapshot) *artifactOffice {
	version := x.buffer.Version()
	if h.csvVersion != version || h.csvPreview == nil && !h.csvLoading {
		h.csvVersion, h.csvLoading = version, true
		h.selection = ui.NewSignal(sheetSelection{})
		source := x.buffer.String()
		if s.panel == nil || s.thumbs == nil {
			parsed := parseArtifactOffice("csv", []byte(source))
			h.csvPreview, h.csvLoading = &parsed, false
		} else if !s.thumbs.submit(func() {
			parsed := parseArtifactOffice("csv", []byte(source))
			s.onMainNoInv(func() {
				if h.doc.host != h || h.doc.current() != x || x.buffer.Version() != version {
					return
				}
				h.csvLoading = false
				h.csvPreview = &parsed
				s.invalidateArtifactHost(h)
			})
		}) {
			h.csvPreview = &artifactOffice{err: fmt.Errorf("CSV preview queue unavailable")}
			h.csvLoading = false
		}
	}
	if h.csvLoading {
		fine(s.tr("正在更新表格…", "Updating table…"))
		return nil
	}
	fine(s.tr("未保存 · 保存后可加入评审", "Unsaved · Save before adding to review"))
	return h.csvPreview
}

func (s *Shell) artifactTable(h *artifactHost) {
	d, x := h.doc, h.doc.current()
	if h.officeSource != x {
		h.officeSource, h.sheet, h.column = x, x.office.activeSheet, 0
		h.selection = ui.NewSignal(sheetSelection{})
		h.csvPreview, h.csvLoading, h.csvVersion = nil, false, 0
	}
	o := &x.office
	dirty := d.kind == "csv" && x.buffer != nil && x.buffer.Modified()
	if !dirty && h.csvPreview != nil {
		h.csvPreview = nil
		h.selection = ui.NewSignal(sheetSelection{})
	}
	if dirty {
		o = s.editedCSV(h, x)
		if o == nil {
			return
		}
	}
	if o.err != nil {
		fine(o.err.Error())
		return
	}
	if len(o.sheets) == 0 {
		emptyState(s.tr("无工作表", "No sheets"))
		return
	}
	if h.sheet >= len(o.sheets) {
		h.sheet = o.activeSheet
	}
	if len(o.sheets) > 1 {
		ui.Row().Style(style.Height(30), style.Width(style.Fill), style.Gap(4), style.Overflow(style.ScrollX)).Children(func() {
			for i, t := range o.sheets {
				label := t.Name
				if t.Hidden {
					label += " · Hidden"
				}
				b := mini(fmt.Sprintf("sheet-%d", i), truncateRunes(label, 36, "…")).Tooltip(label)
				if i == h.sheet {
					b.Style(style.Background(theme.SecContainer))
				}
				b.OnClick(func() {
					s.dismissSelectionComment(true)
					h.sheet, h.column = i, 0
					h.selection = ui.NewSignal(sheetSelection{})
					s.invalidateArtifactHost(h)
				})
			}
		})
	}
	t := o.sheets[h.sheet]
	width := len(t.ColWidths)
	if width == 0 {
		emptyState(s.tr("空表格", "Empty sheet"))
		return
	}
	s.sheetInspector(h, t, dirty)
	const band = 32
	if h.column >= width {
		h.column = 0
	}
	from, to := h.column, min(width, h.column+band)
	if width > band {
		artifactBar(func() {
			mini("sheet-prev", "‹").Disabled(from == 0).OnClick(func() { s.dismissSelectionComment(true); h.column -= band; s.invalidateArtifactHost(h) })
			fine(artifactColumn(from) + " – " + artifactColumn(to-1))
			mini("sheet-next", "›").Disabled(to == width).OnClick(func() { s.dismissSelectionComment(true); h.column += band; s.invalidateArtifactHost(h) })
		})
	}
	merged := map[[2]int]string{}
	for _, m := range t.Merges {
		merged[[2]int{m.StartRow - 1, m.StartCol - 1}] = fmt.Sprintf("%s%d:%s%d", artifactColumn(m.StartCol-1), m.StartRow, artifactColumn(m.EndCol-1), m.EndRow)
	}
	const gutter = 42
	total := float32(gutter)
	for _, w := range t.ColWidths[from:to] {
		total += w
	}
	selection := h.selection
	ui.Shortcut(ui.Cmd|ui.Alt, ui.KeyM, func() {
		sel := selection.Peek()
		if sel.coord == "" || d.current() != x || d.session != s.activeSessID() {
			return
		}
		s.dismissSelectionComment(true)
		s.openInlineCommentInput(sheetCellSelection(d, x, t.Name, sel, ui.Rect{}))
	})
	cell := func(c formats.Cell, coord string, width float32, row int, merge string) {
		var st formats.CellStyle
		if coord != "" && c.StyleID >= 0 && c.StyleID < len(o.styles) {
			st = o.styles[c.StyleID]
		}
		fg, bg := theme.Ink, theme.SurfaceLowest
		if coord == "" {
			fg, bg = theme.Ink2, theme.SurfaceHigh
		} else if row == 0 {
			bg = theme.SurfaceLow
		}
		if st.FillHex != "" {
			bg = bg.Mix(style.Hex("#"+st.FillHex), .26)
		}
		if c.Kind == formats.KindError || c.Kind == formats.KindFormulaMissing {
			fg = theme.ErrFg
		}
		align := style.Start
		if st.Align == "right" || st.Align == "" && (c.Kind == formats.KindNumber || c.Kind == formats.KindFormula || c.Kind == formats.KindDate) {
			align = style.End
		} else if st.Align == "center" {
			align = style.Center
		}
		text := truncateRunes(c.Display, 180, "…")
		if merge != "" {
			text = "↔ " + text
		}
		el := ui.Box().Style(style.Width(width), style.Height(29), style.Padding(5, 6), style.NoShrink(true), style.Overflow(style.Clip), style.Background(bg), style.BorderWidth(.5), style.BorderColor(theme.Line), style.Hover(style.Background(theme.SecContainer))).Children(func() {
			label := ui.Text(text).Style(style.Width(style.Fill), style.TextAlign(align), style.FontSize(12), style.FontFeatures("tnum"), style.TextColor(fg), style.SingleLine(true))
			if st.Bold || row == 0 {
				label.Style(style.FontWeight(600))
			}
		})
		if coord == "" {
			return
		}
		name := t.Name + "!" + coord
		el.Role(ui.RoleButton).Focusable().Label(name).Tooltip(name+"  "+truncateRunes(c.Display, 512, "…")).Style(style.Cursor(style.CursorPointer), style.When(func() bool { return selection.Get().coord == coord }, style.Background(theme.SecContainer), style.BorderColor(theme.Ink2), style.BorderWidth(1))).OnClick(func() {
			sel := sheetSelection{coord, c, merge}
			selection.Set(sel)
			// Keep an uncommitted anchor for the selected cell. A revision is
			// assigned only when Comment is pressed, leaving the grid mounted.
			if !dirty && d.pending.RevisionID == "" {
				d.pending.Anchor = sel.anchor(t.Name)
			}
			s.dismissSelectionComment(true)
			s.openSelectionComment(sheetCellSelection(d, x, t.Name, sel, el.Bounds()))
		})
	}
	uiHead := ui.Row().Style(style.Height(29), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
		cell(formats.Cell{Display: "#"}, "", gutter, -1, "")
		for col := from; col < to; col++ {
			cell(formats.Cell{Display: artifactColumn(col)}, "", t.ColWidths[col], -1, "")
		}
	})
	ui.List(artifactIndexes(len(t.Rows)), func(i int) int { return i }, func(i int, _ ui.ListRow) {
		num := strconv.Itoa(i + 1)
		ui.Row().Children(func() {
			cell(formats.Cell{Display: num}, "", gutter, -1, "")
			for col := from; col < to; col++ {
				var value formats.Cell
				if col < len(t.Cells[i]) {
					value = t.Cells[i][col]
				}
				cell(value, artifactColumn(col)+num, t.ColWidths[col], i, merged[[2]int{i, col}])
			}
		})
	}).RowHeight(29).RowWidth(total).ScrollWith(uiHead).Style(artifactFill())
}

func (s *Shell) artifactParagraphs(h *artifactHost) {
	x := h.doc.current()
	ps := x.office.document.Paragraphs
	if len(ps) == 0 {
		emptyState(s.tr("无段落", "No paragraphs"))
		return
	}
	var picker *ui.ListElement[int, int]
	selected := ui.NewSignal(-1)
	if len(x.office.headings) > 0 {
		lab(s.tr("标题导航", "Headings"))
		ui.List(x.office.headings, func(i int) int { return i }, func(i int, _ ui.ListRow) {
			p := ps[i]
			ui.Row().Role(ui.RoleButton).Focusable().Label(p.Text).Style(style.Width(style.Fill), style.Padding(3, 6, 3, 6+float32(p.Level-1)*8), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer)).Children(func() {
				ui.Text(truncateRunes(p.Text, 160, "…")).Style(style.SingleLine(true), style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
			}).OnClick(func() { selected.Set(i); picker.ScrollTo(i, style.Start) })
		}).RowHeight(26).Style(style.Width(style.Fill), style.Height(float32(min(5, len(x.office.headings))*26)))
	}
	lab(s.tr("选择段落或单元格批注", "Comment on a paragraph or cell"))
	picker = ui.List(artifactIndexes(len(ps)), func(i int) int { return i }, func(i int, _ ui.ListRow) {
		p := ps[i]
		label := fmt.Sprintf("Para #%d", i+1)
		coord := "¶ " + strconv.Itoa(i+1)
		if p.Table > 0 {
			coord = fmt.Sprintf("T%d · %s%d", p.Table, artifactColumn(p.Column-1), p.Row)
		}
		row := ui.Row().Role(ui.RoleButton).Focusable().Label(label).Tooltip(coord+" · "+label).Style(style.Width(style.Fill), style.Gap(8), style.Padding(7), style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.SurfaceHigh)), style.When(func() bool { return selected.Get() == i }, style.Background(theme.SecContainer)))
		row.Children(func() {
			fine(coord)
			text := p.Text
			if p.List {
				text = strings.Repeat("  ", p.ListLevel) + "• " + text
			}
			el := ui.Text(truncateRunes(text, 1024, "…")).Style(style.Grow(1), style.MinWidth(0), style.FontSize(13), style.LineHeight(1.45), style.TextColor(theme.Ink))
			if p.Level > 0 {
				el.Style(style.FontWeight(600), style.FontSize(15))
			}
		}).OnClick(func() {
			a := artifact.Anchor{Type: "docx", Quote: truncateRunes(p.Text, 512, "…"), Data: map[string]any{"paragraph": i + 1, "table": p.Table, "row": p.Row, "column": p.Column}}
			selected.Set(i)
			s.inlineArtifactComment(h, artifactSelection(h.doc, x, a, "docx", artifactAnchorLabel(a), p.Text, row.Bounds()))
		})
	}).Style(artifactFill())
}

func slideMiniature(slide formats.Slide) func(*ui.Painter, ui.Rect) {
	shapes := slide.Shapes[:min(len(slide.Shapes), 48)]
	images := map[int]*ui.Bitmap{}
	for i, s := range shapes {
		if s.Image != nil && s.Image.Thumbnail != nil {
			images[i] = ui.NewBitmap(s.Image.Thumbnail)
		}
	}
	return func(p *ui.Painter, r ui.Rect) {
		bg, ink := theme.SurfaceLowest, theme.Ink2
		if slide.Background != "" {
			bg = style.Hex("#" + slide.Background)
		}
		p.Fill(r, bg, 3)
		for i, s := range shapes {
			box := ui.Rect{X: r.X + r.W*float32(s.X), Y: r.Y + r.H*float32(s.Y), W: r.W * float32(s.W), H: r.H * float32(s.H)}
			if box.W <= 0 || box.H <= 0 {
				box = ui.Rect{X: r.X + 4, Y: r.Y + 4 + float32(i)*6, W: r.W - 8, H: 5}
			}
			if box.X < r.X || box.Y < r.Y || box.X+box.W > r.X+r.W+1 || box.Y+box.H > r.Y+r.H+1 {
				continue
			}
			if s.FillHex != "" {
				p.Fill(box, style.Hex("#"+s.FillHex), 0)
			}
			if image := images[i]; image != nil {
				p.Image(image, box, ui.Contain)
				continue
			}
			for j, b := range s.Blocks {
				if b.Table != nil {
					p.Border(box, ink, .5, 0)
					for k := 1; k < min(6, len(b.Table.Rows)); k++ {
						p.Fill(ui.Rect{X: box.X, Y: box.Y + float32(k)*box.H/float32(len(b.Table.Rows)), W: box.W, H: .6}, ink, 0)
					}
					continue
				}
				if b.Paragraph == nil || float32(j)*3+2 > box.H {
					break
				}
				fg := ink
				if runs := b.Paragraph.Runs; len(runs) > 0 && runs[0].Color != "" {
					fg = style.Hex("#" + runs[0].Color)
				}
				p.Fill(ui.Rect{X: box.X, Y: box.Y + float32(j)*3, W: min(box.W, float32(len(b.Paragraph.Text))*1.4), H: 1.4}, fg, .5)
			}
		}
	}
}

func (s *Shell) commentSlide(h *artifactHost, i int, quote string, r ui.Rect) {
	x := h.doc.current()
	a := artifact.Anchor{Type: "pptx", Quote: truncateRunes(quote, 512, "…"), Data: map[string]any{"slide": i + 1}}
	s.inlineArtifactComment(h, artifactSelection(h.doc, x, a, "pptx", artifactAnchorLabel(a), quote, r))
}

func (s *Shell) goToSlide(h *artifactHost, i int) {
	if i >= 0 && i < len(h.doc.current().office.slides) && i != h.slide {
		s.dismissSelectionComment(true)
		h.slide = i
		s.invalidateArtifactHost(h)
	}
}

func (s *Shell) artifactSlideTools(h *artifactHost, tier int) {
	slides := h.doc.current().office.slides
	if len(slides) == 0 {
		return
	}
	if h.slide >= len(slides) {
		h.slide = 0
	}
	slide := slides[h.slide]
	prev, next := func() { s.goToSlide(h, h.slide-1) }, func() { s.goToSlide(h, h.slide+1) }
	ui.Shortcut(0, ui.KeyLeft, func() {
		if !s.commentStore().input.Peek() {
			prev()
		}
	})
	ui.Shortcut(0, ui.KeyRight, func() {
		if !s.commentStore().input.Peek() {
			next()
		}
	})
	artifactIconTool("av-slide-prev", "‹", "", s.tr("上一页", "Previous slide"), lucide.ChevronLeft(), false, false).Disabled(h.slide == 0).OnClick(prev)
	counter := artifactTool("av-slide-comment", fmt.Sprintf("%d/%d", h.slide+1, len(slides))).Label("Add Comment").Tooltip(s.tr("批注此页", "Comment on slide"))
	counter.OnClick(func() { s.commentSlide(h, h.slide, slide.Title, counter.Bounds()) })
	artifactIconTool("av-slide-next", "›", "", s.tr("下一页", "Next slide"), lucide.ChevronRight(), false, false).Disabled(h.slide == len(slides)-1).OnClick(next)
	if slide.Notes != "" {
		artifactIconTool("av-notes", s.tr("演讲者备注", "Speaker notes"), s.tr("备注", "Notes"), s.tr("演讲者备注", "Speaker notes"), lucide.FileText(), tier == 0, h.notes).OnClick(func() { h.notes = !h.notes; s.invalidateArtifactHost(h) })
	}
}

func (s *Shell) artifactSlides(h *artifactHost) {
	slides := h.doc.current().office.slides
	if len(slides) == 0 {
		emptyState(s.tr("无幻灯片", "No slides"))
		return
	}
	slide := slides[h.slide]
	// Bound each strip to nearby slides, even for very large decks.
	first := max(0, min(h.slide-16, len(slides)-33))
	strip := ui.NewScrollState()
	strip.ScrollTo(float32(max(0, h.slide-first-1))*80, 0)
	ui.Row().TrackScroll(strip).Style(style.Width(style.Fill), style.Height(54), style.Gap(4), style.Overflow(style.ScrollX)).Children(func() {
		for i := first; i < min(first+33, len(slides)); i++ {
			item := slides[i]
			bd := theme.Line
			if i == h.slide {
				bd = theme.Ink2
			}
			tile := ui.Box().Key(i).Focusable().Label(fmt.Sprintf("Slide %d", i+1)).Tooltip(item.Title).Role(ui.RoleButton).Style(style.Width(76), style.NoShrink(true), style.Height(50), style.Padding(2), style.BorderWidth(1.5), style.BorderColor(bd), style.Radius(6), style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.SecContainer))).Children(func() {
				ui.Box().Style(style.Width(style.Fill), style.Height(32)).Draw(slideMiniature(item))
				ui.Text(fmt.Sprintf("%d %s", i+1, truncateRunes(item.Title, 14, "…"))).Style(style.TextColor(theme.Ink2), style.FontSize(9), style.SingleLine(true))
			})
			tile.OnClick(func() {
				s.goToSlide(h, i)
				if h.mode == "outline" {
					s.commentSlide(h, i, item.Title, tile.Bounds())
				}
			})
		}
	})
	outline := func() {
		ui.ScrollView().Style(artifactFill(), style.Padding(12)).Children(func() {
			ui.Column().Selectable().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				for _, shape := range slide.Shapes {
					if shape.Image != nil {
						fine("▧ " + shape.Image.Alt)
					}
					for _, b := range shape.Blocks {
						if b.Table != nil {
							for _, row := range b.Table.Rows {
								var fields []string
								for _, cell := range row.Cells {
									for _, block := range cell.Blocks {
										fields = append(fields, block.Paragraph.Text)
									}
								}
								fine(strings.Join(fields, "  ·  "))
							}
							continue
						}
						p := b.Paragraph
						if p == nil {
							continue
						}
						text := p.Text
						if p.List {
							text = strings.Repeat("  ", p.ListLevel) + "• " + text
						}
						el := ui.Text(text).Style(style.Width(style.Fill), style.FontSize(14), style.LineHeight(1.45), style.TextColor(theme.Ink))
						el.Style(style.Cursor(style.CursorPointer)).OnClick(func() { s.commentSlide(h, h.slide, p.Text, el.Bounds()) })
						if shape.Title {
							el.Style(style.FontSize(18), style.FontWeight(600))
						}
					}
				}
			})
		})
	}
	if h.mode == "outline" {
		outline()
	} else {
		s.artifactPage(h, outline)
	}
	if slide.Notes != "" && h.notes {
		ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(130), style.Padding(6)).Children(func() { fine(slide.Notes) })
	}
}
