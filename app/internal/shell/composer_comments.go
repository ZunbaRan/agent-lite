package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/theme"
)

func (s *Shell) messageSelection(m *message) SelectionAnchor {
	title := s.tr("AI 回复", "AI reply")
	if m.role == roleUser {
		title = s.tr("我的消息", "My message")
	}
	return SelectionAnchor{SourceKind: "chat", SourceTitle: title, SourceEntryID: m.entryID, AllowSideQuestion: true}
}

// Observe the selection scope, not individual runs. Markdown inside the
// scope uses ShareSelection so a drag can span multiple paragraphs.
func (s *Shell) attachTextSelectionComment(el ui.Element, meta SelectionAnchor) {
	el.Selectable()
	ui.Effect(func() {
		parts := el.SelectedTexts()
		if el.Selecting() || len(parts) == 0 {
			return
		}
		var text strings.Builder
		for _, p := range parts {
			r := []rune(p.Text)
			if p.Start < 0 || p.Start >= p.End || p.End > len(r) {
				continue
			}
			if text.Len() > 0 {
				text.WriteByte('\n')
			}
			text.WriteString(string(r[p.Start:p.End]))
		}
		a := meta
		a.SelectedText = strings.TrimSpace(text.String())
		if a.SelectedText == "" {
			return
		}
		a.Rect = parts[0].Element.Bounds()
		if a.Rect.W <= 0 || a.Rect.H <= 0 {
			a.Rect = el.Bounds()
		}
		if a.Anchor.Quote == "" {
			a.Anchor.Quote = a.SelectedText
		}
		s.dismissSelectionComment(true)
		s.openSelectionComment(a)
	})
}

func commentSource(title, location string) string {
	if title == "" {
		return location
	}
	if location == "" {
		return title
	}
	return title + " · " + location
}

func (s *Shell) renderSelectionCommentOverlay() {
	st := s.commentStore()
	size := ui.Current().Size()
	ui.DynamicOn(st.active.Get, func(a *SelectionAnchor) {
		if a == nil {
			return
		}
		// A point rather than the full text block keeps room for the panel
		// even when a paragraph is taller than the viewport. MyGo flips the
		// popover below the point and clamps both edges on resize.
		point := ui.Box().Key("selection-anchor").Style(
			style.Position(style.Absolute), style.ZIndex(60), style.Width(1), style.Height(1),
			style.Dynamic(func() style.Attr {
				win := size.Get()
				x, y := a.Rect.X+a.Rect.W/2, a.Rect.Y
				if y < 110 && a.Rect.Y+a.Rect.H+110 < win.Height {
					y += a.Rect.H
				}
				return style.Of(style.Left(max(1, min(x, win.Width-2))), style.Top(max(1, min(y, win.Height-2))))
			}),
		)
		open := ui.NewSignal(true)
		ui.Watch(open.Get, func(now, _ bool) {
			if !now && st.active.Peek() == a {
				s.dismissSelectionComment(true)
			}
		})
		ui.PopoverBase(point, open, func(panel ui.Element) {
			panel.Style(style.ZIndex(60))
			ui.DynamicOn(st.input.Get, func(input bool) {
				if input {
					s.selectionCommentInput(a)
				} else {
					s.selectionCommentActions(a)
				}
			})
		}, ui.Placement{Side: ui.SideTop, Align: style.Center, Offset: 7, EdgeMargin: 8})
	})
}

func (s *Shell) selectionCommentActions(a *SelectionAnchor) {
	ui.Row().Key("selection-actions").Style(
		style.Padding(4), style.Gap(2), style.Radius(12), style.Background(theme.InvBg),
		style.Shadow(theme.Elev2), style.BorderWidth(1), style.BorderColor(theme.InvFg.Alpha(0.15)),
	).Children(func() {
		action := func(key, name string, icon *ui.SVG, fn func()) {
			ui.Row().Key(key).Role(ui.RoleButton).Label(name).Focusable().Style(
				style.Height(28), style.Padding(0, 8), style.Gap(5), style.Align(style.Center), style.Radius(8),
				style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.InvFg.Alpha(0.14))),
			).Children(func() {
				ui.Icon(icon).Style(style.FontSize(14), style.TextColor(theme.InvFg), style.NoShrink(true))
				ui.Text(name).Style(style.FontSize(12), style.FontWeight(550), style.TextColor(theme.InvFg), style.SingleLine(true))
			}).OnClick(fn)
		}
		action("selection-add", s.tr("添加批注", "Add Comment"), lucide.MessageSquarePlus(), func() {
			s.commentStore().input.Set(true)
		})
		quoteBody := a.SelectedText
		if a.SourceKind == "sheet" {
			if loc := commentSource(a.SourceTitle, a.Location); loc != "" {
				if strings.TrimSpace(quoteBody) != "" {
					quoteBody = loc + "\n" + quoteBody
				} else {
					quoteBody = loc
				}
			}
		}
		quote := "> " + strings.ReplaceAll(quoteBody, "\n", "\n> ") + "\n\n"
		action("selection-quote", s.tr("引用", "Quote"), lucide.Quote(), func() {
			cur := s.DraftText(s.DraftSessionID())
			if cur != "" && !strings.HasSuffix(cur, "\n") {
				cur += "\n"
			}
			s.setConsoleDraft(cur + quote)
			s.dismissSelectionComment(true)
		})
		if a.AllowSideQuestion {
			sideLbl := a.SideQuestionLabel
			if sideLbl == "" {
				sideLbl = s.tr("侧边提问", "Side Question")
			}
			action("selection-side", sideLbl, lucide.PanelRightOpen(), func() {
				anchorCopy := *a
				s.dismissSelectionComment(true)
				if anchorCopy.OnSideQuestion != nil {
					anchorCopy.OnSideQuestion(anchorCopy)
					return
				}
				if _, err := s.StartSideTaskFromEntry(s.activeSessID(), truncateRunes(anchorCopy.SelectedText, 32, "…"), anchorCopy.SourceEntryID); err != nil {
					s.consoleToast(err.Error())
					return
				}
				s.setStr("console:sidetask-input", &s.console.sideTaskDraft, quote)
			})
		}
	})
}

func commentConfirm(label string, draft *ui.Signal[string], submit func()) {
	iconBtn("comment-confirm", label, lucide.ArrowUp(), iconStyle{
		size: 26, iconPx: 15, isOn: true, on: theme.InvBg, onFg: theme.InvFg,
	}).Disabled(func() bool { return strings.TrimSpace(draft.Get()) == "" }).OnClick(submit)
}

func (s *Shell) selectionCommentInput(a *SelectionAnchor) {
	st := s.commentStore()
	source := commentSource(a.SourceTitle, a.Location)
	if a.SelectedText != "" {
		source = commentSource(source, "“"+truncateRunes(strings.Join(strings.Fields(a.SelectedText), " "), 72, "…")+"”")
	}
	submit := func() {
		if st.active.Peek() != a || strings.TrimSpace(st.draft.Peek()) == "" {
			return
		}
		c := s.addComposerComment(ComposerComment{
			SourceKind: a.SourceKind, SourceTitle: a.SourceTitle, Location: a.Location,
			SelectedText: a.SelectedText, Comment: st.draft.Peek(), CropImage: a.CropImage,
			ArtifactID: a.ArtifactID, RevisionID: a.RevisionID, Anchor: a.Anchor,
		})
		s.persistComposerComment(c)
		if a.OnCommitted != nil {
			a.OnCommitted(c)
		}
		s.dismissSelectionComment(false)
	}
	size := ui.Current().Size()
	ui.Column().Key("selection-input-card").Style(
		style.Width(func() float32 { return min(320, size.Get().Width-16) }), style.Padding(10, 12), style.Gap(6),
		style.Radius(16), style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line), style.Shadow(theme.Elev3),
	).Children(func() {
		ui.Text(source).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.TextInput(st.draft).Placeholder(s.tr("输入批注内容，回车添加…", "Add a comment, press Enter…")).OnSubmit(submit).
				Key("selection-input").Label(s.tr("批注内容", "Comment")).AutoFocus().Style(
				style.Grow(1), style.MinWidth(0), style.Height(30), style.Padding(0, 2), style.Radius(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(0), style.Focused(style.BorderWidth(0)),
				style.FontSize(13), style.TextColor(theme.Ink), style.PlaceholderColor(theme.Ink3))
			commentConfirm(s.tr("确认批注", "Confirm comment"), st.draft, submit)
		})
	})
}

// AddComment creates a standalone thread without submitting a review. Use
// the artifact write queue so service shutdown drains outstanding writes.
func (s *Shell) persistComposerComment(c ComposerComment) {
	svc := s.artifactSvc
	if svc == nil || c.ArtifactID == "" || c.RevisionID == "" {
		return
	}
	in := artifact.CommentInput{ArtifactID: c.ArtifactID, RevisionID: c.RevisionID, Author: "user", Path: c.SourceTitle, Body: c.Comment, Anchor: c.Anchor}
	if in.Anchor.Quote == "" {
		in.Anchor.Quote = c.SelectedText
	}
	in.Place.Page, _ = c.Anchor.Data["page"].(int)
	in.Place.Slide, _ = c.Anchor.Data["slide"].(int)
	in.Place.Sheet, _ = c.Anchor.Data["sheet"].(string)
	write := func() { _, _ = svc.AddComment(in) }
	if s.thumbs != nil {
		s.thumbs.persist(write)
	} else {
		go write()
	}
}

func (s *Shell) commentCount(n int) string {
	if n == 1 {
		return s.tr("1 条注释", "1 comment")
	}
	return fmt.Sprintf(s.tr("%d 条注释", "%d comments"), n)
}

func (s *Shell) renderComposerCommentPill() {
	s.renderReadexViewStateComposerPill()
	st := s.commentStore()
	ui.Show(func() bool { return len(st.items.Get()) > 0 }, func() {
		var cancel func()
		stopHover := func() {
			if cancel != nil {
				cancel()
				cancel = nil
			}
		}
		ui.OnCleanup(stopHover)
		ui.Row().Key("composer-comments").Style(style.Align(style.Center)).Children(func() {
			pill := ui.Row().Style(style.Align(style.Center), style.Padding(2, 4, 2, 8), style.Gap(2), style.Radius(16),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line), style.Hover(style.Shadow(theme.Elev1)))
			pill.Children(func() {
				label := func() string { return s.commentCount(len(st.items.Get())) }
				ui.Row().Key("comments-count").Role(ui.RoleButton).Label(label).Focusable().Style(
					style.Gap(5), style.Height(24), style.Align(style.Center), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Icon(lucide.MessageSquare()).Style(style.FontSize(13), style.TextColor(theme.Ink2))
					ui.Text(label).Style(style.FontSize(12), style.FontWeight(550), style.TextColor(theme.Ink))
				}).OnHover(func(in bool) {
					stopHover()
					if in && !st.popover.Peek() {
						cancel = ui.Current().After(350*time.Millisecond, func() { st.popover.Set(true) })
					}
				}).OnClick(func() {
					stopHover()
					st.popover.Set(!st.popover.Peek())
				})
				iconBtn("comments-clear", s.tr("清空注释", "Clear comments"), iconClose, iconStyle{size: 20, iconPx: 12, fg: theme.Ink3, hover: theme.SurfaceHigh}).OnClick(s.clearComposerComments)
			})
			ui.Watch(st.popover.Get, func(open, _ bool) {
				if !open {
					st.editing.Set("")
				}
			})
			ui.PopoverBase(pill, st.popover, func(panel ui.Element) {
				size := ui.Current().Size()
				panel.Key("comments-inspector").Style(style.Width(func() float32 { return min(370, size.Get().Width-20) }),
					style.MaxHeight(360), style.Padding(6), style.Radius(16), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Line), style.Shadow(theme.Elev3), style.Overflow(style.Scroll))
				ui.Dynamic(func() {
					for i, c := range st.items.Get() {
						if i > 0 {
							ui.Box().Style(style.Height(1), style.Background(theme.Line), style.NoShrink(true))
						}
						s.renderCommentRow(i+1, c)
					}
				})
			}, ui.Placement{Side: ui.SideTop, Offset: 6, EdgeMargin: 10})
		})
	})
}

func (s *Shell) renderCommentRow(n int, c ComposerComment) {
	st := s.commentStore()
	ui.Column().Key(c.ID).Style(style.Padding(8, 10), style.Gap(6), style.NoShrink(true)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
			ui.Text(fmt.Sprintf("%d.", n)).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			ui.Box().Style(style.Radius(6), style.Padding(3, 6), style.Background(theme.SurfaceLow), style.MinWidth(0)).Children(func() {
				ui.Text(commentSource(c.SourceTitle, c.Location)).Style(style.FontSize(11), style.SingleLine(true), style.TextColor(theme.Ink2))
			})
			ui.Spacer()
			btn := iconStyle{size: 24, iconPx: 13, fg: theme.Ink2, hover: theme.SurfaceHigh}
			iconBtn("edit-"+c.ID, s.tr("编辑注释", "Edit comment"), lucide.Pencil(), btn).OnClick(func() { st.editing.Set(c.ID) })
			btn.fg = theme.TomatoD
			iconBtn("delete-"+c.ID, s.tr("删除注释", "Delete comment"), iconTrash, btn).OnClick(func() {
				if st.editing.Peek() == c.ID {
					st.editing.Set("")
				}
				s.removeComposerComment(c.ID)
			})
		})
		label := s.tr("所选文本：", "Selected text")
		if c.CropImage != nil || c.SelectedText == "" {
			label = s.tr("批注区域：", "Region")
		}
		ui.Text(label).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			if c.CropImage != nil {
				s.thumbView(s.thumbnail(agent.MessagePart{}, artifact.ThumbComposer, c.CropImage.Data), 48, 36)
			}
			if c.SelectedText != "" {
				ui.Text("“"+c.SelectedText+"”").Style(style.Grow(1), style.MinWidth(0), style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
			}
		})
		ui.Text(s.tr("用户评论：", "Your comment")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		ui.DynamicOn(func() bool { return st.editing.Get() == c.ID }, func(editing bool) {
			if !editing {
				ui.Text(c.Comment).Style(style.FontSize(13), style.TextColor(theme.Ink))
				return
			}
			draft := ui.NewSignal(c.Comment)
			submit := func() { s.updateComposerComment(c.ID, draft.Peek()) }
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.TextInput(draft).OnSubmit(submit).Label(s.tr("修改批注内容", "Edit comment text")).AutoFocus().Style(fieldStyle(), style.Grow(1), style.MinWidth(0))
				commentConfirm(s.tr("保存注释", "Save comment"), draft, submit)
			})
		})
	})
}
