package shell

import (
	"crypto/rand"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"agentlite/internal/artifact"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

type artifactReviewDraft struct {
	key       string
	summary   *ui.Signal[string]
	items     []artifact.CommentInput
	submitted map[artifact.ArtifactRef]artifact.Review
	prompts   map[artifact.ArtifactRef]string
	edit      *ui.Signal[string]
	editIndex int
}

func reviewRef(in artifact.CommentInput) artifact.ArtifactRef {
	return artifact.ArtifactRef{ArtifactID: in.ArtifactID, RevisionID: in.RevisionID}
}

func (b *artifactReviewDraft) locked(in artifact.CommentInput) bool {
	_, ok := b.submitted[reviewRef(in)]
	return ok
}

func (c *ArtifactController) basket() *artifactReviewDraft {
	sid := c.s.activeSessID()
	if c.reviews[sid] == nil {
		c.reviews[sid] = &artifactReviewDraft{summary: ui.NewSignal(""), key: rand.Text()}
	}
	return c.reviews[sid]
}

func artifactAnchorLabel(a artifact.Anchor) string {
	if text, ok := a.Data["location"].(string); ok && text != "" {
		return text
	}
	switch a.Type {
	case "spreadsheet":
		return fmt.Sprintf("%v!%v", a.Data["sheet"], a.Data["cellRange"])
	case "docx":
		if a.Data["paragraph"] == nil {
			return "DOCX"
		}
		return fmt.Sprintf("Para #%v", a.Data["paragraph"])
	case "pptx":
		return fmt.Sprintf("Slide %v", a.Data["slide"])
	case "pdf":
		if a.Data["page"] == nil {
			return "PDF"
		}
		return fmt.Sprintf("Page %v", a.Data["page"])
	}
	if n := a.Data["startLine"]; n != nil {
		label := fmt.Sprintf("L%v", n)
		if end := a.Data["endLine"]; end != nil && fmt.Sprint(n) != fmt.Sprint(end) {
			label += fmt.Sprintf("-L%v", end)
		}
		if a.Data["side"] == "old" {
			label += " · −"
		}
		return label
	}
	return "File"
}

func (s *Shell) refreshArtifactComments(d *artifactDocState) {
	if list, err := s.artifactSvc.ListComments(d.meta.ID, "", "", true); err == nil {
		d.comments = list
	} else {
		d.message = err.Error()
	}
}

func (s *Shell) beginArtifactComment(h *artifactHost, x *artifactSnapshot, a artifact.Anchor) {
	d := h.doc
	if d.meta.ID == "" || d.session != s.activeSessID() {
		return
	}
	if x.rev.ID == "" || x.buffer != nil && x.buffer.Modified() {
		d.message = s.tr("请先保存编辑，再为该版本添加批注。", "Save before anchoring a comment to this version.")
		s.invalidate()
		return
	}
	if d.pending.RevisionID != "" && d.draft.Peek() != "" {
		d.message = s.tr("请先暂存或取消原批注。", "Stage or cancel the previous comment first.")
	} else {
		d.pending = d.commentInput(x, a)
		if d.conflict == nil {
			d.message = ""
		}
	}
	h.mode, h.anchorID = "comments", ""
	s.refreshArtifactComments(d)
	s.invalidate()
}

func (d *artifactDocState) commentInput(x *artifactSnapshot, a artifact.Anchor) artifact.CommentInput {
	path := d.relative
	if path == "" {
		path = d.meta.Title
	}
	in := artifact.CommentInput{ArtifactID: d.meta.ID, RevisionID: x.rev.ID, Author: "user", Path: path, Anchor: a}
	in.Place.Sheet, _ = a.Data["sheet"].(string)
	in.Place.Slide, _ = a.Data["slide"].(int)
	in.Place.Page, _ = a.Data["page"].(int)
	return in
}

func (s *Shell) saveArtifactComment(d *artifactDocState, stage bool) {
	in := d.pending
	in.Body = strings.TrimSpace(d.draft.Peek())
	if in.Body == "" || in.RevisionID == "" || d.session != s.activeSessID() {
		return
	}
	if stage {
		b := s.artifacts().basket()
		if b.locked(in) {
			d.message = s.tr("该版本已提交，请先完成本次评审。", "This version was submitted. Finish this review first.")
			s.invalidate()
			return
		}
		if len(b.items) >= 50 {
			d.message = "Review unavailable · 50 comments maximum"
			s.invalidate()
			return
		}
		b.items = append(b.items, in)
	} else {
		if head, err := s.artifactSvc.Get(in.ArtifactID); err == nil && head.HeadRevisionID != in.RevisionID {
			in.Anchor.State = artifact.Outdated
		}
		if _, err := s.artifactSvc.AddComment(in); err != nil {
			d.message = err.Error()
			s.invalidate()
			return
		}
		s.refreshArtifactComments(d)
	}
	d.pending = artifact.CommentInput{}
	d.draft.Set("")
	if d.conflict == nil {
		d.message = ""
	}
	s.invalidate()
}

// Each revision commits independently. Freeze only committed groups and
// dispatch once, after the remaining groups have succeeded or been removed.
func (c *ArtifactController) submitReview(b *artifactReviewDraft) error {
	s := c.s
	sid, svc := s.activeSessID(), s.artifactSvc
	if c.reviews[sid] != b || len(b.items) == 0 {
		return nil
	}
	if b.edit != nil {
		return fmt.Errorf("finish editing the comment first")
	}
	if b.submitted == nil {
		b.submitted = make(map[artifact.ArtifactRef]artifact.Review)
		b.prompts = make(map[artifact.ArtifactRef]string)
	}
	if s.needsSetup() {
		return fmt.Errorf("agent setup required")
	}
	groups := map[artifact.ArtifactRef][]artifact.CommentInput{}
	var order []artifact.ArtifactRef
	for _, in := range b.items {
		ref := reviewRef(in)
		if len(groups[ref]) == 0 {
			order = append(order, ref)
		}
		groups[ref] = append(groups[ref], in)
	}
	var prompts []string
	for _, ref := range order {
		if prompt, ok := b.prompts[ref]; ok {
			prompts = append(prompts, prompt)
			continue
		}
		a, err := svc.Get(ref.ArtifactID)
		if err != nil {
			return err
		}
		if a.SessionID != "" && a.SessionID != sid {
			return artifact.ErrNotFound
		}
		saved, committed := b.submitted[ref]
		if !committed {
			review := artifact.Review{SessionID: sid, ArtifactID: a.ID, RevisionID: ref.RevisionID, IdempotencyKey: b.key + "/" + ref.RevisionID, Summary: b.summary.Peek()}
			for i := range groups[ref] {
				if ref.RevisionID != a.HeadRevisionID {
					groups[ref][i].Anchor.State = artifact.Outdated
				}
			}
			saved, err = svc.SubmitReview(review, groups[ref])
			if err != nil {
				return err
			}
			b.submitted[ref] = saved
		}
		list, err := svc.ListComments(a.ID, "", "", true)
		if err != nil {
			return err
		}
		if d := c.document(a.ID); d != nil {
			d.comments = list
		}
		b.prompts[ref] = artifact.FormatReviewPrompt(saved, list, a)
		prompts = append(prompts, b.prompts[ref])
	}
	delete(c.reviews, sid)
	prompt := s.tr("请根据以下评审批注修订成果，保留无关修改。", "Revise the artifacts using these review comments. Preserve unrelated edits.") + "\n" + strings.Join(prompts, "\n")
	s.dispatchAttachments(prompt, "artifact-review", false, nil, nil, false)
	s.invalidate()
	return nil
}

func (s *Shell) artifactBasket(d *artifactDocState) {
	c := s.artifacts()
	b := c.basket()
	if len(b.items) == 0 {
		return
	}
	lab(fmt.Sprintf("Draft Review · %d", len(b.items)))
	for i, in := range b.items {
		ui.Row().Style(style.Align(style.Center), style.Gap(5)).Children(func() {
			if b.edit != nil && b.editIndex == i {
				edit := b.edit
				ui.TextInput(edit).Key("av-edit-body").Label("Review comment").Style(fieldStyle(), style.MinWidth(0), style.Grow(1))
				mini("av-edit-save", s.tr("完成", "Done")).Disabled(func() bool { return strings.TrimSpace(edit.Get()) == "" }).OnClick(func() {
					b.items[i].Body = strings.TrimSpace(edit.Peek())
					b.edit = nil
					s.invalidate()
				})
				mini("av-edit-cancel", s.tr("取消", "Cancel")).OnClick(func() { b.edit = nil; s.invalidate() })
				return
			}
			ui.Text(in.Path+" · "+artifactAnchorLabel(in.Anchor)+"  "+in.Body).Style(style.Grow(1), style.MinWidth(0), style.FontSize(12), style.TextColor(theme.Ink))
			if b.locked(in) {
				fine(s.tr("已提交", "Submitted"))
				return
			}
			mini(fmt.Sprintf("av-edit-%d", i), s.tr("编辑", "Edit")).Disabled(b.edit != nil).OnClick(func() {
				b.edit, b.editIndex = ui.NewSignal(in.Body), i
				s.invalidate()
			})
			mini(fmt.Sprintf("av-remove-%d", i), "×").Label(s.tr("移除批注 ", "Remove comment ") + in.Body).Disabled(b.edit != nil).OnClick(func() { b.items = slices.Delete(b.items, i, i+1); s.invalidate() })
		})
	}
	if len(b.submitted) > 0 {
		fine(s.tr("总评的更改仅应用于尚未提交的版本。", "Summary changes apply only to unsubmitted versions."))
	}
	ui.TextInput(b.summary).Placeholder(s.tr("总评", "Review summary")).Key("av-summary").Label("Review summary").Style(fieldStyle()).Disabled(!slices.ContainsFunc(b.items, func(in artifact.CommentInput) bool { return !b.locked(in) }))
	mini("av-submit", "Submit Review").Disabled(b.edit != nil).OnClick(func() {
		if err := c.submitReview(b); err != nil {
			d.message = err.Error()
		} else if d.conflict == nil {
			d.message = ""
		}
		s.invalidate()
	})
}

func (s *Shell) renderArtifactReview(h *artifactHost) {
	d := h.doc
	if d.kind == "docx" && d.pending.RevisionID == "" {
		mini("av-pick-paragraph", s.tr("选择段落或表格", "Choose paragraph or table")).OnClick(func() { h.mode = "outline"; s.invalidate() })
	}
	ui.ScrollView().Style(artifactFill(), style.Padding(9)).Children(func() {
		ui.Column().Style(style.Gap(8), style.Width(style.Fill)).Children(func() {
			if d.pending.RevisionID == "" {
				mini("av-file-comment", "Add Comment").OnClick(func() { s.beginArtifactComment(h, d.current(), artifact.Anchor{Type: "file"}) })
			} else {
				lab(artifactAnchorLabel(d.pending.Anchor))
				if a := d.pending.Anchor; a.Type == "docx" && a.Data["table"] != 0 {
					fine(fmt.Sprintf("Table %v · R%v C%v", a.Data["table"], a.Data["row"], a.Data["column"]))
				}
				if q := d.pending.Anchor.Quote; q != "" {
					fine(truncateRunes(q, 160, "…"))
				}
				ui.TextInput(d.draft).Placeholder(s.tr("添加批注", "Write a comment")).Key("av-draft").Label("Comment").Style(fieldStyle())
				artifactBar(func() {
					mini("av-stage", "Add to Review").OnClick(func() { s.saveArtifactComment(d, true) })
					mini("av-post", "Comment").OnClick(func() { s.saveArtifactComment(d, false) })
					mini("av-cancel", s.tr("取消", "Cancel")).OnClick(func() { d.pending = artifact.CommentInput{}; d.draft.Set(""); s.invalidate() })
				})
			}
			s.artifactBasket(d)
			replies := map[string][]artifact.Comment{}
			var threads []string
			for _, v := range d.comments {
				if len(replies[v.ThreadID]) == 0 {
					threads = append(threads, v.ThreadID)
				}
				replies[v.ThreadID] = append(replies[v.ThreadID], v)
				if v.ID == h.anchorID || v.ThreadID == h.anchorID {
					i := slices.Index(threads, v.ThreadID)
					threads[0], threads[i] = threads[i], threads[0]
				}
			}
			for _, id := range threads {
				s.artifactThread(d, replies[id])
			}
		})
	})
}

func (s *Shell) artifactThread(d *artifactDocState, list []artifact.Comment) {
	root := list[0]
	t := root.Thread
	if d.replies[t.ID] == nil {
		d.replies[t.ID] = ui.NewSignal("")
	}
	reply := d.replies[t.ID]
	ui.Column().Key("thread-"+t.ID).Style(style.Padding(9), style.Gap(6), style.Background(theme.SurfaceLow), style.Radius(10)).Children(func() {
		resolved := t.Status == artifact.ThreadResolved
		artifactBar(func() {
			statusPill(artifactAnchorLabel(t.Anchor), theme.SecContainer, theme.OnSecContainer)
			action := "Resolve"
			if resolved {
				fine("Resolved")
				action = "Reopen"
			} else {
				fine("Open")
			}
			if t.Anchor.State != artifact.Attached {
				statusPill("Outdated", theme.ErrBg, theme.ErrFg)
			}
			mini("toggle-"+t.ID, action).OnClick(func() {
				var err error
				if resolved {
					err = s.artifactSvc.ReopenThread(t.ID)
				} else {
					err = s.artifactSvc.ResolveThread(t.ID, "user")
				}
				if err != nil {
					d.message = err.Error()
				}
				s.refreshArtifactComments(d)
				s.invalidate()
			})
		})
		if t.Anchor.Quote != "" {
			fine(truncateRunes(t.Anchor.Quote, 150, "…"))
		}
		for _, v := range list {
			ui.Text(v.Author+" · "+v.Body).Selectable().Style(style.FontSize(13), style.TextColor(theme.Ink))
		}
		ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
			ui.TextInput(reply).Placeholder(s.tr("回复…", "Reply…")).Key("av-reply-"+t.ID).Label("Reply text").Style(fieldStyle(), style.Grow(1), style.MinWidth(0))
			mini("reply-"+t.ID, "Reply").OnClick(func() {
				_, err := s.artifactSvc.ReplyComment(root.ID, artifact.CommentInput{ArtifactID: d.meta.ID, Author: "user", Body: reply.Peek()})
				if err != nil {
					d.message = err.Error()
				} else {
					reply.Set("")
					s.refreshArtifactComments(d)
				}
				s.invalidate()
			})
		})
	})
}

func (s *Shell) artifactDiffComment(path string, l wbDiffLine, first int) {
	if !filepath.IsLocal(path) {
		return
	}
	root := s.wbActiveGitDir()
	if root == "" {
		root = s.wbEffectiveWorkDir(s.activeSession())
	}
	if root == "" {
		return
	}
	in := OpenArtifactIntent{SessionID: s.activeSessID(), Path: filepath.Join(root, path), Origin: "diff", Mode: "comments"}
	_ = s.artifacts().open(in, &l, func(h *artifactHost) {
		d := h.doc
		x := d.live
		a := artifact.Anchor{Type: "file"}
		if l.kind == "del" {
			a = artifact.Anchor{Type: "diff", Quote: l.text, Data: map[string]any{"side": "old", "startLine": l.ln, "endLine": l.ln}}
		} else if l.ln > 0 {
			if x.buffer == nil || l.ln > x.buffer.LineCount() || x.buffer.Line(l.ln-1) != strings.TrimSuffix(l.text, "\r") {
				d.message = s.tr("文件已变化，请刷新 Diff。", "File changed. Refresh the diff.")
				s.invalidate()
				return
			}
			if first < 1 || first > x.buffer.LineCount() {
				first = l.ln
			}
			a = artifactLineAnchor(x, min(first, l.ln)-1, max(first, l.ln)-1)
		}
		s.beginArtifactComment(d.host, x, a)
		if d.pending.RevisionID != "" && d.draft.Peek() == "" {
			d.pending.Path = path
		}
	})
}

func (s *Shell) artifactDiffReview(path string) {
	mini("review-"+path, s.tr("+ 添加行内评审批注", "+ Add inline review note")).OnClick(func() { s.artifactDiffComment(path, wbDiffLine{}, 0) })
	for idx, in := range s.artifacts().basket().items {
		if in.Path == path {
			mini(fmt.Sprintf("diff-draft-%d", idx), "Draft · "+artifactAnchorLabel(in.Anchor)+" "+truncateRunes(in.Body, 25, "…")).OnClick(func() {
				_ = s.artifacts().Open(OpenArtifactIntent{ArtifactID: in.ArtifactID, Mode: "comments"})
			})
		}
	}
}

// A composer annotation can quote a local edit. Only offer the additional
// versioned review action when its offsets describe immutable content.
func artifactSelection(d *artifactDocState, x *artifactSnapshot, a artifact.Anchor, kind, location, quote string, rect ui.Rect) SelectionAnchor {
	sel := SelectionAnchor{SourceKind: kind, SourceTitle: d.meta.Title, Location: location, SelectedText: quote,
		ArtifactID: d.meta.ID, RevisionID: x.rev.ID, Anchor: a, Rect: rect, AllowSideQuestion: true}
	if x.buffer != nil && x.buffer.Modified() {
		sel.RevisionID = ""
	}
	return sel
}

func (s *Shell) inlineArtifactComment(h *artifactHost, sel SelectionAnchor) {
	d := h.doc
	if d.session != s.activeSessID() {
		return
	}
	s.dismissSelectionComment(true)
	if sel.ArtifactID != "" && sel.RevisionID != "" && d.pending.RevisionID == "" && d.draft.Peek() == "" {
		d.pending = d.commentInput(d.current(), sel.Anchor)
		clear := func() {
			if d.pending.RevisionID == sel.RevisionID && d.draft.Peek() == "" {
				d.pending = artifact.CommentInput{}
			}
		}
		sel.OnCancelled = clear
		sel.OnCommitted = func(ComposerComment) { clear() }
	}
	s.openInlineCommentInput(sel)
}

// Keep batch review available alongside the composer, without switching
// modes or taking over an existing thread draft.
func (s *Shell) artifactReviewButton(h *artifactHost, open *ui.Signal[bool]) {
	d := h.doc
	st := s.commentStore()
	ui.Show(func() bool {
		a := st.active.Get()
		return a != nil && a.ArtifactID == d.meta.ID && a.RevisionID != "" && a.RevisionID == d.pending.RevisionID &&
			a.Anchor.Type == d.pending.Anchor.Type && (a.SourceKind == "code" || a.SourceKind == "docx" || a.SourceKind == "pptx")
	}, func() {
		artifactIconTool("av-inline-stage", "Add to Review", "", s.tr("加入评审", "Add to Review"), lucide.Plus(), false, false).OnClick(func() {
			if draft := st.draft.Peek(); draft != "" {
				d.draft.Set(draft)
			}
			if d.draft.Peek() == "" {
				return
			}
			s.saveArtifactComment(d, true)
			if d.pending.RevisionID == "" {
				s.dismissSelectionComment(false)
			}
		})
	})
	ui.Dynamic(func() {
		_ = open.Get()
		count := len(d.comments)
		// Persistence runs asynchronously. Include newly staged annotations
		// until the corresponding thread arrives on the next refresh.
		for _, c := range st.items.Get() {
			if c.ArtifactID == d.meta.ID && c.RevisionID != "" && !slices.ContainsFunc(d.comments, func(v artifact.Comment) bool {
				return v.Thread.RevisionID == c.RevisionID && v.Body == c.Comment && v.Thread.Anchor.Quote == c.Anchor.Quote
			}) {
				count++
			}
		}
		artifactIconTool("av-comments", "Comments", fmt.Sprint(count), s.tr("版本批注与评审", "Comments and reviews"), lucide.MessageSquare(), true, open.Get()).OnClick(func() {
			if h.mode == "comments" {
				h.mode = d.modes()[0]
				s.invalidate()
				return
			}
			if !open.Peek() {
				s.refreshArtifactComments(d)
			}
			open.Set(!open.Peek())
		})
	})
}

func (s *Shell) artifactReviewDrawer(h *artifactHost, open *ui.Signal[bool]) {
	ui.Show(open, func() {
		ui.Column().Key("av-review-drawer").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(0),
			style.Width(340), style.MaxWidth(style.Percent(100)), style.ZIndex(30), style.Background(theme.Surface),
			style.BorderWidth(1), style.BorderColor(theme.Line), style.Radius(10), style.Padding(6)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Width(style.Fill)).Children(func() {
				lab(s.tr("版本批注与评审", "Comments and reviews"))
				ui.Spacer()
				iconBtn("av-close-review", s.tr("关闭评审", "Close review"), lucide.X(), iconStyle{size: 22, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13}).OnClick(func() { open.Set(false) })
			})
			s.renderArtifactReview(h)
		})
	})
}
