package shell

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"agentlite/internal/artifact"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

// MyGo normalizes CRLF to LF internally. Anchors address the immutable bytes
// stored in the service, including the extra bytes in mixed line endings.
func artifactTextAnchor(x *artifactSnapshot, start, end int) artifact.Anchor {
	b := x.buffer
	first, last := b.Pos(start).Line+1, b.Pos(max(start, end-1)).Line+1
	raw := string(x.raw)
	if b.Modified() {
		raw = b.String()
	} else if strings.Contains(raw, "\r") {
		from, to := 0, 0
		for i := 0; i < end && to < len(raw); i++ {
			if raw[to] == '\r' && to+1 < len(raw) && raw[to+1] == '\n' {
				to++
			}
			to++
			if i+1 == start {
				from = to
			}
		}
		start, end = from, to
	}
	lo, hi := max(0, start-64), min(len(raw), end+64)
	for lo < start && !utf8.RuneStart(raw[lo]) {
		lo++
	}
	for hi < len(raw) && !utf8.RuneStart(raw[hi]) {
		hi++
	}
	return artifact.Anchor{Type: "text", Quote: raw[start:end], Prefix: raw[lo:start], Suffix: raw[end:hi], Data: map[string]any{"start": start, "end": end, "startLine": first, "endLine": last}}
}

func artifactLineAnchor(x *artifactSnapshot, first, last int) artifact.Anchor {
	b := x.buffer
	start := b.Offset(editor.Pos{Line: first})
	end := b.Offset(editor.Pos{Line: last}) + len(b.Line(last))
	return artifactTextAnchor(x, start, end)
}

// Dynamic may construct the replacement before disposing the previous
// element. A State's cleanup clears its native context and buffer watcher,
// so each mount needs its own State even within the same window.
func (h *artifactHost) prepareEditor() {
	b := h.doc.current().buffer
	prev := h.editor
	st := &editor.State{Buffer: b, Label: "Artifact editor", SoftWrap: h.doc.kind == "markdown", GutterDigits: 2, ReadOnly: h.mode != "edit" || h.doc.history != nil || h.doc.busy}
	if prev != nil && prev.Buffer == b {
		st.SetSelections(ui.Untrack(prev.Selections)...)
		st.SetScrollY(prev.ScrollY())
		st.SetScrollX(prev.ScrollX())
	}
	h.editor = st
}

func (h *artifactHost) editorAnchor() artifact.Anchor {
	sel := h.editor.Selection()
	if sel.Empty() {
		line := h.editor.CursorPos().Line
		return artifactLineAnchor(h.doc.current(), line, line)
	}
	return artifactTextAnchor(h.doc.current(), sel.Start(), sel.End())
}

func editorComment(h *artifactHost, a artifact.Anchor, r ui.Rect) SelectionAnchor {
	loc := fmt.Sprintf("Lines %v-%v", a.Data["startLine"], a.Data["endLine"])
	return artifactSelection(h.doc, h.doc.current(), a, "code", loc, a.Quote, r)
}

func (s *Shell) artifactEditorTools(h *artifactHost, tier int) {
	d := h.doc
	quoteAct := artifactAction{
		key:   "av-quote",
		label: "Quote in Chat",
		text:  s.tr("引用", "Quote"),
		icon:  lucide.Quote(),
		onClick: func(ui.Rect) {
			a := h.editorAnchor()
			text := fmt.Sprintf("%s · %s\n~~~\n%s\n~~~\n", d.meta.Title, artifactAnchorLabel(a), a.Quote)
			s.setConsoleDraft(strings.TrimSpace(s.DraftText(d.session)+"\n"+text) + "\n")
			s.ShowConsole("quote")
			s.consoleSwitchView(cViewChat)
		},
	}
	commentFrom := func(r ui.Rect) {
		s.inlineArtifactComment(h, editorComment(h, h.editorAnchor(), r))
	}
	commentAct := artifactAction{
		key:     "av-comment",
		label:   "Add Comment",
		text:    s.tr("添加批注", "Add Comment"),
		tooltip: s.tr("添加批注 · ⌘⌥M", "Add Comment · ⌘⌥M"),
		icon:    lucide.MessageSquarePlus(),
		onClick: commentFrom,
	}
	copyAct := artifactAction{
		key:   "av-copy",
		label: "Copy",
		text:  s.tr("复制", "Copy"),
		icon:  lucide.Copy(),
		onClick: func(ui.Rect) {
			s.copyText(h.editorAnchor().Quote)
		},
	}
	actions := []artifactAction{quoteAct, commentAct, copyAct}
	if tier == 2 {
		ui.Shortcut(ui.Cmd|ui.Alt, ui.KeyM, func() { commentFrom(ui.Rect{}) })
		s.artifactActionOverflow("av-ed-more", actions)
		return
	}
	showText := tier == 0
	for _, act := range actions {
		act := act
		btn := artifactIconTool(act.key, act.label, act.text, act.tooltip, act.icon, showText, false)
		btn.OnClick(func() { act.onClick(btn.Bounds()) })
		if act.key == "av-comment" {
			ui.Shortcut(ui.Cmd|ui.Alt, ui.KeyM, func() { act.onClick(btn.Bounds()) })
		}
	}
}

func (s *Shell) renderArtifactEditor(h *artifactHost) {
	d, x := h.doc, h.doc.current()
	st := h.editor
	if d.kind == "markdown" && x.buffer != nil {
		docKey := artifactDocReviewKey(d)
		getLiveDoc := func() (string, uint64) {
			if x.buffer == nil {
				return "", 0
			}
			return x.buffer.String(), x.buffer.Version()
		}
		ui.Watch(func() uint64 { return st.Version() }, func(_, _ uint64) {
			s.TrackDocDependencies(docKey, x.buffer.String())
			evidenceExt(s).depRev.Set(evidenceExt(s).depRev.Peek() + 1)
		})
		s.TrackDocDependencies(docKey, x.buffer.String())
		var onApplyDoc func(string)
		if !isArtifactHistoryReadOnly(d, x) {
			onApplyDoc = func(updated string) {
				if x.buffer != nil && !isArtifactHistoryReadOnly(d, x) {
					x.buffer.Set(updated)
					s.invalidateArtifactHost(h)
				}
			}
		}
		s.renderDocDependencyBannerLive(docKey, getLiveDoc, onApplyDoc)
	}
	var el ui.Element
	st.OnGutterClick = func(line int) {
		a := artifactLineAnchor(x, line, line)
		r, _ := st.Rect(x.buffer.Offset(editor.Pos{Line: line}))
		b := el.Bounds()
		r.X, r.Y = b.X, b.Y+r.Y
		s.inlineArtifactComment(h, editorComment(h, a, r))
	}
	el = editor.View(st).Key("av-source").Style(artifactFill())
	el.OnPointer(func(e ui.PointerEvent) {
		if e.Kind != ui.PointerRelease || e.Button != 0 || st.Selection().Empty() || d.current() != x || e.X < st.TextX() {
			return
		}
		s.dismissSelectionComment(true)
		s.openSelectionComment(editorComment(h, h.editorAnchor(), ui.Rect{X: e.Window.X, Y: e.Window.Y, W: 1, H: 1}))
	})
	if h.jumpLine > 0 {
		targetLine := h.jumpLine - 1
		h.jumpLine = 0
		st.GoTo(editor.Pos{Line: targetLine})
		st.ScrollTo(targetLine)
		if c := safeCurrentUIContext(); c != nil {
			c.After(0, func() {
				st.ScrollTo(targetLine)
			})
		}
	}
}

func (s *Shell) artifactOutline(h *artifactHost) {
	b := h.doc.current().buffer
	md := parser.Parse(b.String())
	ui.ScrollView().Style(artifactFill(), style.Padding(8)).Children(func() {
		count := 0
		for i := range md.Len() {
			block := md.Block(i)
			if block.Kind != parser.Heading {
				continue
			}
			count++
			label := parser.PlainText(md.Inlines(i))
			line := b.Pos(block.Start).Line
			ui.Row().Role(ui.RoleButton).Label(label).Style(style.Padding(8, float32(block.Level)*9), style.Gap(8), style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.SurfaceHigh))).Children(func() {
				fine(fmt.Sprintf("L%d", line+1))
				ui.Text(label).Style(style.TextColor(theme.Ink), style.FontWeight(600), style.Grow(1))
			}).OnClick(func() {
				h.mode = "code"
				h.jumpLine = line + 1
				s.invalidate()
			})
		}
		if count == 0 {
			emptyState(s.tr("没有标题", "No headings"))
		}
	})
}

func (s *Shell) renderArtifactDiff(h *artifactHost) {
	ds := &editor.DiffState{Old: h.old.buffer, New: h.next.buffer, Layout: editor.DiffUnified, Indicators: editor.DiffClassic, Wrap: true, LineSelection: true}
	if h.diff != nil {
		ds.SetScrollY(h.diff.ScrollY())
		ds.SetSelectedLines(h.diff.SelectedLines())
	}
	h.diff = ds
	comment := func(r editor.DiffLineRange) {
		x := h.next
		if r.Side == editor.DiffOld {
			x = h.old
		}
		if r.Start < 0 || r.End < r.Start || r.End >= x.buffer.LineCount() {
			return
		}
		s.beginArtifactComment(h, x, artifactLineAnchor(x, r.Start, r.End))
	}
	ds.OnGutterButton = comment
	// Mount existing threads and staged notes on the side whose immutable
	// revision owns them. A dirty buffer has no stable line coordinates.
	labels := map[any]string{}
	annotate := func(key, revision string, a artifact.Anchor, body string) {
		if a.State == artifact.Outdated || a.State == artifact.Orphaned {
			return
		}
		line, err := strconv.Atoi(fmt.Sprint(a.Data["endLine"]))
		if err != nil || line <= 0 {
			return
		}
		side, x := editor.DiffNew, h.next
		if revision != x.rev.ID || x.buffer.Modified() {
			side, x = editor.DiffOld, h.old
		}
		if revision != x.rev.ID || x.buffer.Modified() || line > x.buffer.LineCount() {
			return
		}
		labels[key] = artifactAnchorLabel(a) + " · " + body
		ds.Annotations = append(ds.Annotations, editor.DiffAnnotation{Side: side, Line: line - 1, Key: key, Height: 30})
	}
	for _, c := range h.doc.comments {
		if c.ReplyTo == "" && c.Thread.Status == artifact.ThreadOpen {
			annotate(c.ThreadID, c.Thread.RevisionID, c.Thread.Anchor, c.Body)
		}
	}
	for i, in := range s.artifacts().basket().items {
		if in.ArtifactID == h.doc.meta.ID {
			annotate(fmt.Sprintf("draft-%d", i), in.RevisionID, in.Anchor, "Draft · "+in.Body)
		}
	}
	ds.RenderAnnotation = func(a editor.DiffAnnotation) {
		ui.Text(labels[a.Key]).Style(style.FontSize(12), style.Background(theme.SecContainer), style.TextColor(theme.OnSecContainer), style.Padding(6, 8), style.SingleLine(true), style.Cursor(style.CursorPointer)).OnClick(func() {
			h.mode, h.anchorID = "comments", fmt.Sprint(a.Key)
			s.invalidate()
		})
	}
	artifactBar(func() {
		fine(fmt.Sprintf("v%d → v%d", h.old.rev.Number, h.next.rev.Number))
		mini("av-diff-comment", "Add Comment").OnClick(func() {
			if sel, ok := ds.SelectedLines(); ok {
				comment(sel)
			} else {
				line := ds.CursorPos().Line
				comment(editor.DiffLineRange{Side: ds.ActiveSide(), Start: line, End: line})
			}
		})
	})
	editor.DiffView(ds).Style(artifactFill())
}
