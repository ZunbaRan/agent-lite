package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
)

// ComposerComment is a staged inline annotation created from chat text selection,
// artifact text/cell/outline selection, or a drawn region on an image/PDF/slide.
// Staged comments appear in the Codex-style composer pill ("N 条注释") and are
// automatically attached to the next outgoing prompt.
type ComposerComment struct {
	ID           string
	SourceKind   string // "chat" | "markdown" | "code" | "docx" | "pptx" | "pdf" | "sheet" | "image"
	SourceTitle  string // human-readable origin title (e.g. filename or "AI 回复")
	Location     string // e.g. "Page 2", "Slide 3", "Sheet1!B6", "Lines 12-18", "区域 (12%, 24%)"
	SelectedText string // quoted text or element description
	Comment      string // user's written annotation
	ArtifactID   string
	RevisionID   string
	Anchor       artifact.Anchor
	CropImage    *agent.ImageAttachment // optional cropped/annotated PNG for drawn regions
	CreatedAt    time.Time
}

// SelectionAnchor describes a live text selection or drawn region awaiting action
// in the floating selection bar ("[ 添加批注 | 引用 | 侧边提问 ]") or inline comment box.
type SelectionAnchor struct {
	SourceKind   string
	SourceTitle  string
	Location     string
	SelectedText string
	ArtifactID   string
	RevisionID   string
	Anchor       artifact.Anchor
	CropImage    *agent.ImageAttachment
	// Window-relative anchor rectangle for placing the floating pill beside the selection/mark.
	Rect ui.Rect
	// ImmediateInput skips the 3-button action bar and opens the inline comment text box directly
	// (e.g. right after releasing a drawn stroke/box on an image/PDF/slide or clicking a cell Comment).
	ImmediateInput bool
	// AllowSideQuestion enables the "侧边提问" action (true for chat/workbench transcript selections).
	AllowSideQuestion bool
	// SideQuestionLabel optionally overrides the default "侧边提问" label (e.g. "悬浮追问" in Readex).
	SideQuestionLabel string
	// OnSideQuestion optionally overrides the default BTW drawer spawn (e.g. spawning a Readex floating card).
	OnSideQuestion func(a SelectionAnchor)
	// SourceEntryID is the optional Pi session entry ID for Side Question forking.
	SourceEntryID string
	// OnCommitted is an optional callback invoked when the user confirms the comment (e.g. to persist
	// a numbered pin on the originating image/overlay or artifact thread).
	OnCommitted func(c ComposerComment)
	// OnCancelled is an optional callback invoked if the user cancels/dismisses before confirming.
	OnCancelled func()
}

type composerCommentStore struct {
	nextID  int
	items   *ui.Signal[[]ComposerComment]
	popover *ui.Signal[bool]   // whether the composer "N 条注释" preview card is expanded
	editing *ui.Signal[string] // comment ID currently being edited inside the popover card
	active  *ui.Signal[*SelectionAnchor]
	input   *ui.Signal[bool] // false = action pill ("添加批注 | 引用 | 侧边提问"), true = inline comment input
	draft   *ui.Signal[string]
}

func (s *Shell) commentStore() *composerCommentStore {
	if s.commentUI == nil {
		s.commentUI = &composerCommentStore{
			items:   ui.NewSignalFunc([]ComposerComment(nil), func(_, _ []ComposerComment) bool { return false }),
			popover: ui.NewSignal(false),
			editing: ui.NewSignal(""),
			active:  ui.NewSignal[*SelectionAnchor](nil),
			input:   ui.NewSignal(false),
			draft:   ui.NewSignal(""),
		}
	}
	return s.commentUI
}

func (s *Shell) composerComments() []ComposerComment {
	if s.commentUI == nil {
		return nil
	}
	return s.commentUI.items.Peek()
}

func (s *Shell) hasComposerComments() bool {
	return len(s.composerComments()) > 0
}

func (s *Shell) addComposerComment(c ComposerComment) ComposerComment {
	st := s.commentStore()
	if strings.TrimSpace(c.ID) == "" {
		st.nextID++
		c.ID = fmt.Sprintf("cmt-%d", st.nextID)
	}
	if c.CreatedAt.IsZero() {
		if s.data != nil {
			c.CreatedAt = s.data.Now()
		} else {
			c.CreatedAt = time.Now()
		}
	}
	c.Comment = strings.TrimSpace(c.Comment)
	c.SelectedText = strings.TrimSpace(c.SelectedText)
	cur := slices.Clone(st.items.Peek())
	cur = append(cur, c)
	st.items.Set(cur)
	s.invalidate()
	return c
}

func (s *Shell) removeComposerComment(id string) {
	st := s.commentStore()
	cur := slices.Clone(st.items.Peek())
	idx := slices.IndexFunc(cur, func(c ComposerComment) bool { return c.ID == id })
	if idx < 0 {
		return
	}
	cur = slices.Delete(cur, idx, idx+1)
	st.items.Set(cur)
	if len(cur) == 0 {
		st.popover.Set(false)
		st.editing.Set("")
	}
	s.invalidate()
}

func (s *Shell) updateComposerComment(id, text string) {
	st := s.commentStore()
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	cur := slices.Clone(st.items.Peek())
	for i := range cur {
		if cur[i].ID == id {
			cur[i].Comment = text
			st.items.Set(cur)
			st.editing.Set("")
			s.invalidate()
			return
		}
	}
}

func (s *Shell) clearComposerComments() {
	st := s.commentStore()
	if len(st.items.Peek()) == 0 {
		return
	}
	st.items.Set(nil)
	st.popover.Set(false)
	st.editing.Set("")
	s.invalidate()
}

func (s *Shell) setComposerComments(items []ComposerComment) {
	st := s.commentStore()
	st.items.Set(slices.Clone(items))
	st.popover.Set(false)
	st.editing.Set("")
}

func (s *Shell) openSelectionComment(a SelectionAnchor) {
	st := s.commentStore()
	cp := a
	st.active.Set(&cp)
	st.input.Set(a.ImmediateInput)
	st.draft.Set("")
}

func (s *Shell) openInlineCommentInput(a SelectionAnchor) {
	a.ImmediateInput = true
	s.openSelectionComment(a)
}

func (s *Shell) dismissSelectionComment(cancelled bool) {
	st := s.commentStore()
	prev := st.active.Peek()
	st.active.Set(nil)
	st.input.Set(false)
	st.draft.Set("")
	if cancelled && prev != nil && prev.OnCancelled != nil {
		prev.OnCancelled()
	}
}
