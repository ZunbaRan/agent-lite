package shell

import (
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"slices"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/theme"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type artifactLightbox struct {
	sid           string
	group         []agent.MessagePart
	pendingData   string // one unsent composer image, never persisted
	index         int
	cancelLoad    context.CancelFunc
	bitmap        *ui.Signal[*ui.Bitmap]
	status        *ui.Signal[string]
	editing, busy *ui.Signal[bool]
	tool          *ui.Signal[string]
	revision      *ui.Signal[int]
	canvas        ui.Element
	preview       image.Image
	pending       *SelectionAnchor
	scale, dx, dy float32 // zero scale means fit
	drag          bool
	last          ui.Point
	stroke        *artifact.ImageAnnotation
	drafts        map[int]*annotationDraft
}
type annotationDraft struct {
	marks   []artifact.ImageAnnotation
	summary *ui.Signal[string]
	loaded  bool
}

func (l *artifactLightbox) draft() *annotationDraft {
	d := l.drafts[l.index]
	if d == nil {
		d = &annotationDraft{summary: ui.NewSignal("")}
		l.drafts[l.index] = d
	}
	return d
}
func (s *Shell) lightboxSignal() *ui.Signal[*artifactLightbox] {
	if s.lightbox == nil {
		s.lightbox = ui.NewSignal[*artifactLightbox](nil)
	}
	return s.lightbox
}
func (s *Shell) openLightbox(group []agent.MessagePart, index int) {
	s.presentLightbox(group, index, "")
}

func (s *Shell) presentLightbox(group []agent.MessagePart, index int, pending string) {
	if index < 0 || index >= len(group) || s.thumbs == nil {
		return
	}
	// The Console owns the modal and its keyboard shortcuts, even when
	// opened from Lite, the panel, or a detached Chat window.
	if !s.IsConsoleVisible() || s.panel != nil && mygo.FocusedWindow() != s.console.win {
		s.ShowConsole("image")
	}
	s.closeLightbox()
	l := &artifactLightbox{
		sid: s.activeSessID(), group: slices.Clone(group), index: index, pendingData: pending,
		bitmap: ui.NewSignal[*ui.Bitmap](nil), status: ui.NewSignal(""),
		editing: ui.NewSignal(false), busy: ui.NewSignal(false),
		tool: ui.NewSignal("rect"), revision: ui.NewSignal(0),
		drafts: make(map[int]*annotationDraft),
	}
	s.lightboxSignal().Set(l)
	s.selectLightbox(l, index)
}
func (s *Shell) closeLightbox() {
	if s.lightbox == nil {
		return
	}
	if l := s.lightbox.Peek(); l != nil {
		s.cancelImageMark(l)
		l.preview = nil
		if l.cancelLoad != nil {
			l.cancelLoad()
		}
		l.bitmap.Set(nil)
		s.lightbox.Set(nil)
	}
}
func (l *artifactLightbox) changed() {
	l.revision.Set(l.revision.Peek() + 1)
	l.canvas.Repaint()
}
func (s *Shell) selectLightbox(l *artifactLightbox, index int) {
	if l.busy.Peek() || s.lightbox.Peek() != l {
		return
	}
	s.cancelImageMark(l)
	l.preview = nil
	l.index = (index + len(l.group)) % len(l.group)
	if l.cancelLoad != nil {
		l.cancelLoad()
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.cancelLoad = cancel
	l.scale, l.dx, l.dy = 0, 0, 0
	l.drag, l.stroke = false, nil
	l.bitmap.Set(nil)
	l.status.Set(s.tr("载入中…", "Loading…"))
	l.changed()
	p, c, sid, pending := l.group[l.index], s.thumbs, l.sid, l.pendingData
	if !c.submit(func() {
		if ctx.Err() != nil {
			return
		}
		var marks []artifact.ImageAnnotation
		var bm *ui.Bitmap
		var preview image.Image
		var raw []byte
		var err error
		if pending != "" {
			raw, err = base64.StdEncoding.DecodeString(pending)
		} else {
			var ref agent.MessagePart
			ref, err = annotationSource(c.svc, sid, p, false)
			if err == nil && ref.ArtifactID != "" {
				marks, err = c.svc.LoadAnnotations(ref.ArtifactID, ref.RevisionID)
			}
			if err == nil {
				raw, err = c.svc.Blobs.Read(ref.AssetID)
			}
		}
		if err == nil && ctx.Err() == nil {
			img, decodeErr := decodeOriginal(raw)
			if decodeErr == nil && ctx.Err() == nil {
				bm = ui.NewBitmap(img)
				if pending == "" {
					preview = annotationPreview(img)
				}
			}
		}
		if ctx.Err() != nil {
			return
		}
		s.onMainNoInv(func() {
			if s.lightbox.Peek() != l || ctx.Err() != nil || s.activeSessID() != sid {
				return
			}
			if bm == nil {
				l.status.Set(s.tr("图片不可用或过大", "Image unavailable or too large"))
				return
			}
			d := l.draft()
			if !d.loaded {
				d.loaded = true
				d.marks = marks
			}
			l.status.Set("")
			l.preview = preview
			l.bitmap.Set(bm)
			l.changed()
		})
	}) {
		l.status.Set(s.tr("图片队列已满", "Image queue full"))
	}
}

func (l *artifactLightbox) imageRect(view ui.Rect) ui.Rect {
	b := l.bitmap.Peek()
	if b == nil {
		return ui.Rect{}
	}
	iw, ih := b.Size()
	w, h := float32(iw), float32(ih)
	z := l.scale
	if z == 0 {
		z = min(view.W/w, view.H/h)
	}
	w, h = w*z, h*z
	// Re-evaluate after zoom and viewport changes as well as during drags.
	l.dx = clampImagePan(l.dx, w, view.W)
	l.dy = clampImagePan(l.dy, h, view.H)
	return ui.Rect{X: view.X + (view.W-w)/2 + l.dx, Y: view.Y + (view.H-h)/2 + l.dy, W: w, H: h}
}
func clampImagePan(offset, imageSize, viewport float32) float32 {
	// Allow small nudges even at fit, retaining at least 75% of the
	// smaller span on screen, including for very thin panoramas.
	limit := (imageSize+viewport)/2 - 0.75*min(imageSize, viewport)
	return max(-limit, min(limit, offset))
}

func (l *artifactLightbox) zoom(factor float32) {
	if factor <= 0 {
		l.scale, l.dx, l.dy = -factor, 0, 0
	} else if b := l.bitmap.Peek(); b != nil {
		w, _ := b.Size()
		z := l.imageRect(l.canvas.Bounds()).W / float32(w)
		if z <= 0 {
			z = 1
		}
		l.scale = min(16, max(.01, z*factor))
		l.dx *= l.scale / z
		l.dy *= l.scale / z
	}
	l.canvas.Repaint()
}

func (s *Shell) imagePointer(l *artifactLightbox, e ui.PointerEvent) {
	if l.bitmap.Peek() == nil || l.busy.Peek() {
		return
	}
	view := l.canvas.Bounds()
	view.X, view.Y = 0, 0
	r := l.imageRect(view)
	pt := normalizedPoint(r, e.X, e.Y)
	switch e.Kind {
	case ui.PointerPress:
		l.last = ui.Point{X: e.X, Y: e.Y}
		l.drag = true
		if l.editing.Peek() && e.Button == 0 && l.tool.Peek() != "pan" && r.Contains(l.last) {
			s.cancelImageMark(l)
			n := len(l.draft().marks) + 1
			l.stroke = &artifact.ImageAnnotation{Kind: l.tool.Peek(), Color: "blue", Number: n, ID: fmt.Sprint(n), Points: []artifact.NormalizedPoint{pt, pt}}
		}
	case ui.PointerMove, ui.PointerRelease:
		if !l.drag {
			return
		}
		if a := l.stroke; a != nil {
			extendMark(a, pt)
			if e.Kind == ui.PointerRelease {
				if markSpan(a.Points, r) > 0 {
					s.pinImageMark(l, *a, ui.Rect{X: e.Window.X, Y: e.Window.Y, W: 1, H: 1})
				}
				l.stroke = nil
				l.changed()
			}
		} else {
			l.dx = clampImagePan(l.dx+e.X-l.last.X, r.W, view.W)
			l.dy = clampImagePan(l.dy+e.Y-l.last.Y, r.H, view.H)
			l.last = ui.Point{X: e.X, Y: e.Y}
		}
		l.drag = e.Kind != ui.PointerRelease
	case ui.PointerCancel:
		l.drag = false
		l.stroke = nil
	}
	l.canvas.Repaint()
}
func (l *artifactLightbox) draw(p *ui.Painter, view ui.Rect) {
	b := l.bitmap.Peek()
	if b == nil {
		return
	}
	r := l.imageRect(view)
	p.Clip(view, 0, func() {
		p.Image(b, r, ui.Contain)
		if l.editing.Peek() {
			for _, a := range l.draft().marks {
				paintAnnotation(p, r, a)
			}
			if l.stroke != nil {
				paintAnnotation(p, r, *l.stroke)
			}
		}
	})
}

func (s *Shell) mountLightbox() {
	sig := s.lightboxSignal()
	ui.Watch(func() uint64 { return s.revSig().Get() }, func(_, _ uint64) {
		if l := sig.Peek(); l != nil && s.activeSessID() != l.sid {
			s.closeLightbox()
		}
	})
	ui.Dynamic(func() {
		l := sig.Get()
		if l == nil {
			return
		}
		ui.Overlay(func() {
			ui.Column().Key("image-lightbox").Modal().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.Surface), style.Padding(16), style.Gap(12)).Children(func() {
				ui.Shortcut(0, ui.KeyEscape, func() {
					if l.pending != nil {
						s.cancelImageMark(l)
						return
					}
					s.closeLightbox()
				})
				ui.Shortcut(0, ui.KeyLeft, func() {
					if !l.editing.Peek() {
						s.selectLightbox(l, l.index-1)
					}
				})
				ui.Shortcut(0, ui.KeyRight, func() {
					if !l.editing.Peek() {
						s.selectLightbox(l, l.index+1)
					}
				})
				ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Width(style.Fill)).Children(func() {
					ui.Text(func() string {
						_ = l.revision.Get()
						return fmt.Sprintf("%d / %d   %s", l.index+1, len(l.group), l.group[l.index].Name)
					}).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.FontSize(13), style.TextColor(theme.Ink))
					mini("zoom-out", "−").OnClick(func() { l.zoom(.8) })
					mini("zoom-in", "+").OnClick(func() { l.zoom(1.25) })
					mini("fit", s.tr("适应", "Fit")).OnClick(func() { l.zoom(0) })
					mini("actual", "100%").OnClick(func() { l.zoom(-1) })
					if l.pendingData == "" {
						button(s.tr("标注与编辑", "Annotate & Edit")).OnClick(func() { l.editing.Set(!l.editing.Peek()); l.canvas.Repaint() })
					}
					mini("close-lightbox", s.tr("关闭", "Close")).OnClick(s.closeLightbox)
				})
				ui.Row().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Gap(12)).Children(func() {
					l.canvas = ui.Box().Key("lightbox-canvas").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(theme.SurfaceHigh), style.Radius(14), style.Overflow(style.Clip)).Draw(l.draw).OnPointer(func(e ui.PointerEvent) { s.imagePointer(l, e) })
					l.canvas.Children(func() { ui.Text(l.status).Style(style.Margin(style.AutoMargin), style.TextColor(theme.Ink2)) })
					ui.Show(l.editing.Get, func() { s.annotationSidebar(l) })
				})
				if len(l.group) > 1 {
					ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Justify(style.Center), style.Width(style.Fill)).Children(func() {
						mini("prev", "‹").OnClick(func() { s.selectLightbox(l, l.index-1) })
						ui.Row().Style(style.Overflow(style.ScrollX), style.MinWidth(0), style.MaxWidth(style.Percent(80)), style.Height(64), style.Gap(6), style.Align(style.Center)).Children(func() {
							tiles := make([]ui.Element, len(l.group))
							for i, p := range l.group {
								tiles[i] = ui.Box().Key(i).Style(style.NoShrink(true), style.Padding(2), style.Radius(12), style.Cursor(style.CursorPointer), style.BorderWidth(2), style.BorderColor(func() style.Color {
									_ = l.revision.Get()
									if i == l.index {
										return theme.Blue
									}
									return style.Transparent
								})).Children(func() {
									s.thumbView(s.thumbnail(p, artifact.ThumbComposer, ""), 56, 48)
								}).OnClick(func() { s.selectLightbox(l, i) })
							}
							ui.Effect(func() {
								_ = l.revision.Get()
								tiles[l.index].ScrollIntoView(ui.ScrollIntoViewOptions{})
							})
						})
						mini("next", "›").OnClick(func() { s.selectLightbox(l, l.index+1) })
					})
				}
			})
		})
	})
}
func (s *Shell) annotationSidebar(l *artifactLightbox) {
	labels := map[string]string{"rect": s.tr("矩形", "Rectangle"), "ellipse": s.tr("椭圆", "Ellipse"), "arrow": s.tr("箭头", "Arrow"), "brush": s.tr("画笔", "Brush"), "pan": s.tr("平移", "Pan")}
	ui.Column().Style(style.Width(264), style.Gap(10), style.Height(style.Fill), style.Padding(8)).Children(func() {
		ui.Row().Style(style.Wrap(true), style.Gap(6)).Children(func() {
			for _, kind := range []string{"rect", "ellipse", "arrow", "brush", "pan"} {
				mini(kind, labels[kind]).Style(style.When(func() bool { return l.tool.Get() == kind }, style.Background(theme.SecContainer))).OnClick(func() { l.tool.Set(kind) })
			}
		})
		ui.Row().Style(style.Gap(6)).Children(func() {
			mini("undo", s.tr("撤销", "Undo")).OnClick(func() {
				d := l.draft()
				if len(d.marks) > 0 {
					d.marks = d.marks[:len(d.marks)-1]
					l.changed()
				}
			})
			mini("clear", s.tr("清空", "Clear")).OnClick(func() { l.draft().marks = nil; l.changed() })
		})
		ui.Dynamic(func() {
			_ = l.revision.Get()
			d := l.draft()
			ui.ScrollView().Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Gap(8), style.Width(style.Fill)).Children(func() {
					for i, a := range d.marks {
						ui.Text(fmt.Sprintf("%d   %s", a.Number, labels[a.Kind])).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						v := ui.NewSignal(a.Comment)
						note := ui.TextArea(v).Lines(2, 4).Placeholder(s.tr("此处如何修改？", "Describe the change")).OnChange(func() {
							if i < len(d.marks) {
								d.marks[i].Comment = v.Peek()
							}
						}).Style(fieldStyle(), style.Width(style.Fill))
						// Clicking into this mark's sidebar note transfers it to
						// the batch editor rather than discarding the drawing.
						note.OnPressInside(func() {
							if i == len(d.marks) {
								d.marks = append(d.marks, a)
								l.canvas.Repaint()
							}
						})
					}
				})
			})
			ui.TextArea(d.summary).Lines(3, 5).Placeholder(s.tr("总体说明", "Overall instructions")).Style(fieldStyle(), style.Width(style.Fill))
		})
		primaryButton(s.tr("发送给 AI 修改", "Send edits to AI")).Disabled(func() bool { return l.busy.Get() || l.bitmap.Get() == nil }).OnClick(func() { s.sendAnnotations(l) })
	})
}
func (s *Shell) sendAnnotations(l *artifactLightbox) {
	if l.busy.Peek() || s.lightbox.Peek() != l || l.sid != s.activeSessID() || l.bitmap.Peek() == nil {
		return
	}
	if s.needsSetup() {
		l.status.Set(s.tr("请先完成设置", "Finish setup first"))
		return
	}
	d := l.draft()
	marks, summary := slices.Clone(d.marks), d.summary.Peek()
	p, sid, c := l.group[l.index], l.sid, s.thumbs
	l.busy.Set(true)
	if !c.submit(func() {
		prompt, att, err := prepareAnnotation(c.svc, sid, p, marks, summary)
		s.onMainNoInv(func() {
			if s.lightbox.Peek() != l || s.activeSessID() != sid {
				return
			}
			l.busy.Set(false)
			if err != nil {
				l.status.Set(s.tr("保存标注失败", "Cannot save annotations"))
				return
			}
			s.closeLightbox()
			s.dispatchUserMessageWithImages(prompt, "image-annotation", false, []agent.ImageAttachment{att})
		})
	}) {
		l.busy.Set(false)
		l.status.Set(s.tr("图片队列已满", "Image queue full"))
	}
}

func (s *Shell) cancelImageMark(l *artifactLightbox) {
	if l.pending != nil && s.commentStore().active.Peek() == l.pending {
		s.dismissSelectionComment(true)
	}
}

func (s *Shell) pinImageMark(l *artifactLightbox, a artifact.ImageAnnotation, drop ui.Rect) {
	s.dismissSelectionComment(true)
	p, d := l.group[l.index], l.draft()
	idx := len(d.marks)
	d.marks = append(d.marks, a)
	sel := SelectionAnchor{SourceKind: "image", SourceTitle: p.Name, ArtifactID: p.ArtifactID, RevisionID: p.RevisionID, Rect: drop,
		Location: s.markLocation("", a), SelectedText: fmt.Sprintf(s.tr("已标注区域 #%d", "Marked area #%d"), a.Number),
		Anchor: artifact.Anchor{Type: "image", Data: map[string]any{"number": a.Number, "kind": a.Kind, "points": a.Points}}}
	sel.Anchor.Data["location"] = sel.Location
	if l.preview != nil {
		if data, err := flattenAnnotations(l.preview, []artifact.ImageAnnotation{a}); err == nil {
			sel.CropImage = &agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(data), MimeType: "image/png", Label: fmt.Sprintf("annotation-%d.png", a.Number)}
		}
	}
	sel.OnCommitted = func(c ComposerComment) {
		l.pending = nil
		if idx < len(d.marks) && d.marks[idx].ID == a.ID {
			d.marks[idx].Comment = c.Comment
			l.changed()
		}
	}
	ctx := ui.Current()
	sel.OnCancelled = func() {
		l.pending = nil
		if idx < len(d.marks) && d.marks[idx].ID == a.ID {
			d.marks = slices.Delete(d.marks, idx, idx+1)
			l.canvas.Repaint()
			// The popover dismisses before the destination gets the press.
			// Keep the sidebar field mounted through that event.
			ctx.Post(func() {
				if len(d.marks) == idx {
					l.changed()
				}
			})
		}
	}
	s.openInlineCommentInput(sel)
	l.pending = s.commentStore().active.Peek()
}
