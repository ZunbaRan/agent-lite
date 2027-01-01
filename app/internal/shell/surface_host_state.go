package shell

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

// ==================== PER-CARD SURFACE STATE ====================
//
// The same view renders in the Board and in any number of floating cards.
// While a card's body is built, the shell remembers which *fragment it is
// for, so selection, drill-down and tab state can live on that card
// (fragment.fields) and never move the Board.

// activeSurfaceShell is the shell whose surface is being built. It lets the
// free-function settings kit (sgSplitLayout) find the card around it. Views
// build on the main thread only, as lookStack does.
var activeSurfaceShell *Shell

// renderWithSurfaceFragment runs fn as host's content, with f as the card
// around it (nil on the Board). Calls nest: the enclosing values come back.
func (s *Shell) renderWithSurfaceFragment(host SurfaceHost, seed string, f *fragment, fn func()) {
	st := surfaceExt(s)
	if host == "" {
		host = HostBoard
	}
	if host != HostFloatingCard {
		f = nil
	}
	prevHost, prevFrag, prevShell := st.renderHost, st.fragment, activeSurfaceShell
	st.renderHost, st.fragment, activeSurfaceShell = host, f, s
	st.depth++
	defer func() {
		st.renderHost, st.fragment, activeSurfaceShell = prevHost, prevFrag, prevShell
		st.depth--
	}()
	withLookCtx(s.resolveLookCtx(host, seed), 0, fn)
}

// trackCardPane remembers which card window a UI context belongs to, so
// event handlers (which run after the build) still find their card.
func (s *Shell) trackCardPane(c *ui.Context, p *cardPane) {
	if c == nil || p == nil {
		return
	}
	st := surfaceExt(s)
	if st.panes == nil {
		st.panes = map[*ui.Context]*cardPane{}
	}
	for old, pane := range st.panes {
		if pane.current == nil || s.frags.byInst(pane.current.inst) != pane.current {
			delete(st.panes, old)
		}
	}
	st.panes[c] = p
}

// safeCurrentUIContext is ui.Current() that answers nil outside a window.
func safeCurrentUIContext() (c *ui.Context) {
	defer func() {
		if recover() != nil {
			c = nil
		}
	}()
	return ui.Current()
}

// currentSurfaceFragment is the floating card being built, or, in an event
// handler, the surface card whose window the event came from. It is nil on
// the Board.
func (s *Shell) currentSurfaceFragment() *fragment {
	if s == nil {
		return nil
	}
	st := surfaceExt(s)
	if st.depth > 0 {
		return st.fragment
	}
	if len(st.panes) == 0 {
		return nil
	}
	c := safeCurrentUIContext()
	if c == nil {
		return nil
	}
	if p := st.panes[c]; p != nil && p.current != nil && strings.HasPrefix(p.current.id, "surface:") {
		return p.current
	}
	return nil
}

// currentSurfaceLiveWidth is the current card's logical width; on the Board
// it is fallback, and at least 960.
func (s *Shell) currentSurfaceLiveWidth(fallback int) int {
	if s.currentSurfaceHost() == HostBoard {
		return max(fallback, 960)
	}
	if ov := bentoExt(s).overrideWidth; ov > 0 {
		return int(ov)
	}
	if c := safeCurrentUIContext(); c != nil {
		if w := int(c.Size().Peek().Width); w > 0 {
			if s.panel != nil {
				return max(260, w-2*cardPad)
			}
			return w
		}
	}
	if f := s.currentSurfaceFragment(); f != nil {
		if f.curW > 0 {
			return f.curW
		}
		if f.userSize != nil && f.userSize[0] > 0 {
			return f.userSize[0]
		}
		if w, _ := cardSize(f.id); w > 0 {
			return w
		}
		return fallback
	}
	return fallback
}

// trackSurfaceCardResize subscribes a reactive scope (ui.Dynamic / ui.NewMemo)
// to both the fragment's liveSizeSig and the UI window's Size signal without
// performing any signal writes.
func (s *Shell) trackSurfaceCardResize(f *fragment) int {
	w := 0
	if f != nil {
		w = f.liveSizeSig().Get()[0]
	}
	if c := safeCurrentUIContext(); c != nil {
		if cw := int(c.Size().Get().Width); cw > 0 {
			if s.panel != nil {
				w = max(260, cw-2*cardPad)
			} else {
				w = cw
			}
		}
	}
	return w
}

// isCompactCardViewport reports a floating card too narrow for two columns.
func (s *Shell) isCompactCardViewport() bool {
	return s.currentSurfaceHost() == HostFloatingCard && s.currentSurfaceLiveWidth(400) < 768
}

// cardLocalField reads a view-state value: the card's own in a card,
// boardVal on the Board.
func (s *Shell) cardLocalField(key, boardVal string) string {
	if f := s.currentSurfaceFragment(); f != nil {
		return f.fields[key]
	}
	return boardVal
}

// setCardLocalField writes what cardLocalField reads.
func (s *Shell) setCardLocalField(key, val string, setBoard func(string)) {
	if f := s.currentSurfaceFragment(); f != nil {
		f.setField(key, val)
		s.invalidate()
		return
	}
	if setBoard != nil {
		setBoard(val)
	}
}

// cardFieldSetter is setCardLocalField bound to the card being built now, for
// use in handlers and in scopes that build again on their own.
func (s *Shell) cardFieldSetter(key string, setBoard func(string)) func(string) {
	f := s.currentSurfaceFragment()
	return func(val string) {
		if f != nil {
			f.setField(key, val)
		} else if setBoard != nil {
			setBoard(val)
		}
		s.invalidate()
	}
}

// activeSurfaceWindow is the window the current surface shows in.
func (s *Shell) activeSurfaceWindow() *mygo.Window {
	if f := s.currentSurfaceFragment(); f != nil && f.win != nil {
		return f.win
	}
	return s.console.win
}

// activeSurfaceInstanceKey is prefix made unique to the current surface.
func (s *Shell) activeSurfaceInstanceKey(prefix string) string {
	if f := s.currentSurfaceFragment(); f != nil && f.inst != "" {
		return prefix + ".card." + f.inst
	}
	return prefix + ".board"
}

func (f *fragment) setField(key, val string) {
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	f.fields[key] = val
}

// ==================== LIST → DETAIL DRILL-DOWN ====================
//
// A split view named key keeps two values on its card: "drill:"+key is
// "detail" while the narrow layout shows the detail screen, and "sel:"+key
// is the item the card has selected.

func (f *fragment) setDrill(key, screen string) {
	f.setField("drill:"+key, screen)
	f.pageScroll().ScrollTo(0, 0)
}

// splitDetailOpen reports whether the narrow layout of split key is on its
// detail screen.
func (s *Shell) splitDetailOpen(key string) bool {
	f := s.currentSurfaceFragment()
	return f != nil && f.fields["drill:"+key] == "detail" && s.isCompactCardViewport()
}

// splitListUnpicked reports a card whose list has no item picked yet, so no
// row should read as selected.
func (s *Shell) splitListUnpicked(key string) bool {
	f := s.currentSurfaceFragment()
	return f != nil && f.fields["sel:"+key] == "" && s.isCompactCardViewport()
}

// splitPicker is the handler that selects an item of split key: on the card
// being built it selects and drills in there; on the Board it calls setBoard.
func (s *Shell) splitPicker(key string, setBoard func(string)) func(string) {
	f := s.currentSurfaceFragment()
	return func(id string) {
		if f != nil {
			f.setField("sel:"+key, id)
			f.setDrill(key, "detail")
		} else if setBoard != nil {
			setBoard(id)
		}
		s.invalidate()
	}
}

// splitBack is the handler that returns the card to split key's list. It does
// nothing on the Board.
func (s *Shell) splitBack(key string) func() {
	f := s.currentSurfaceFragment()
	return func() {
		if f != nil {
			f.setDrill(key, "")
			s.invalidate()
		}
	}
}

// splitResetter is the handler for a removed item: the card goes back to its
// list with nothing selected; the Board calls setBoard.
func (s *Shell) splitResetter(key string, setBoard func()) func() {
	f := s.currentSurfaceFragment()
	return func() {
		if f != nil {
			f.setField("sel:"+key, "")
			f.setDrill(key, "")
		} else if setBoard != nil {
			setBoard()
		}
		s.invalidate()
	}
}

// splitItemGone is called while building, when the item the card had open is
// no longer listed: the narrow layout shows the list again.
func (s *Shell) splitItemGone(key string) {
	f := s.currentSurfaceFragment()
	if f == nil || !s.isCompactCardViewport() {
		return
	}
	f.setField("sel:"+key, "")
	if f.fields["drill:"+key] != "" {
		f.setField("drill:"+key, "")
		// This build already left out the list's toolbar: build again after it.
		go s.onMain(func() {})
	}
}

// ==================== PER-SKILL DRAFTS ====================

func skillDraftKey(id string) string { return "console:sk:edit:" + id }

// ensureSkillDraft loads a skill's text into its own draft. An edited draft
// stays; an unedited one follows the file.
func (s *Shell) ensureSkillDraft(id, content string) {
	st := surfaceExt(s)
	if st.skillBase == nil {
		st.skillBase = map[string]string{}
	}
	base, seen := st.skillBase[id]
	if seen && base == content {
		return
	}
	if seen && s.strSig(skillDraftKey(id), nil).Peek() != base {
		return
	}
	st.skillBase[id] = content
	s.initStrInRender(skillDraftKey(id), nil, content)
}

func (s *Shell) savedSkillDraft(id, content string) {
	st := surfaceExt(s)
	if st.skillBase == nil {
		st.skillBase = map[string]string{}
	}
	st.skillBase[id] = content
	s.setStr(skillDraftKey(id), nil, content)
}

func (s *Shell) dropSkillDraft(id string) {
	delete(surfaceExt(s).skillBase, id)
	delete(s.strSigs, skillDraftKey(id))
}

// ==================== ARTIFACT CARDS ACROSS SESSIONS ====================

// surfaceArtifactDoc finds the open document of artifact id for a card. The
// artifact's own session owns it, whichever session is active.
func (s *Shell) surfaceArtifactDoc(id string) *artifactDocState {
	c := s.artifacts()
	if s.artifactSvc != nil {
		if a, err := s.artifactSvc.Get(id); err == nil && a.SessionID != "" {
			return c.docs[artifactDocKey{a.SessionID, id}]
		}
	}
	for k, d := range c.docs {
		if k.id == id && d.host != nil && d.host.where == HostFloatingCard {
			return d
		}
	}
	return c.document(id)
}

// mountSurfaceArtifact loads artifact id if needed and mounts it in a card.
func (s *Shell) mountSurfaceArtifact(id string) (*artifactDocState, error) {
	c := s.artifacts()
	d := s.surfaceArtifactDoc(id)
	if d == nil {
		if s.artifactSvc == nil {
			return nil, fmt.Errorf("artifact store unavailable")
		}
		a, err := s.artifactSvc.Get(id)
		if err != nil {
			return nil, err
		}
		sid, roots := s.activeSessID(), s.artifactRoots()
		if a.SessionID != "" && a.SessionID != sid {
			sid, roots = a.SessionID, nil
			if rec := s.sessionByID(sid); rec != nil {
				roots = append(roots, s.wbEffectiveWorkDir(rec))
			}
			if s.mem != nil {
				roots = append(roots, s.mem.Root())
			}
		}
		fresh, err := loadArtifact(s.artifactSvc, OpenArtifactIntent{ArtifactID: id, SessionID: sid}, roots)
		if err != nil {
			return nil, err
		}
		d = c.adopt(fresh)
	}
	if d.host == nil || d.host.where != HostFloatingCard || s.frags.byID(SurfaceFragmentID("artifact:"+id)) == nil {
		c.mount(d, HostFloatingCard)
	}
	return d, nil
}

// ==================== NOTE CARD ("note:<id>") ====================

// renderNoteCardBody is one sticky note, edited in place.
func (s *Shell) renderNoteCardBody(noteID string, f *fragment) {
	if s.data == nil {
		return
	}
	n, ok := s.data.Notes.Get(noteID)
	if !ok {
		emptyState(s.tr("这条笔记已删除。", "This note was deleted."))
		return
	}
	pal := theme.Seed(theme.SeedOchre)
	key := s.activeSurfaceInstanceKey("note:" + noteID)
	draft := s.strSig(key, nil)
	if f != nil && f.fields["note:base"] != n.Text {
		// The first build, or the note changed elsewhere: take its text
		// unless this card has unsaved edits.
		if base, seen := f.fields["note:base"]; !seen || draft.Peek() == base {
			s.initStrInRender(key, nil, n.Text)
			draft = s.strSig(key, nil)
			f.setField("note:base", n.Text)
		}
	}
	dirty := func(v string) bool {
		v = strings.TrimSpace(v)
		return v != "" && v != strings.TrimSpace(n.Text)
	}
	save := func() {
		if !dirty(draft.Peek()) {
			return
		}
		updated, err := s.data.Notes.Update(n.ID, draft.Peek())
		if err != nil {
			s.toast(err.Error())
			return
		}
		s.setStr(key, nil, updated.Text)
		if f != nil {
			f.setField("note:base", updated.Text)
			f.editT = ""
			f.cachedSurfOK = false // the title is the note's first line
			s.action(f, "note:item:updated", fmt.Sprintf("user updated note %q", updated.Title()))
		}
		s.invalidate()
	}
	ui.Column().Key("note-card-"+noteID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0), style.Gap(10),
		style.Padding(12, 14), style.Radius(16), style.Background(pal.Container),
	).Children(func() {
		s.bindArea(key, nil, func(v string) {
			if f == nil {
				return
			}
			// editT is what the close button checks for unsaved input.
			f.editT = ""
			if dirty(v) {
				f.editT = v
			}
		}).Placeholder(s.tr("写点什么…", "Write something…")).
			Key("note-card-text").Label(s.tr("笔记内容", "Note text")).Style(
			style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Padding(0),
			style.FontSize(13.5), style.LineHeight(1.6), style.TextColor(pal.OnContainer),
			style.Background(style.Transparent), style.BorderWidth(0),
		)
		ui.Row().Key("note-card-actions").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
			ui.Text(s.localizeDayLabel(apps.DayLabel(n.Created, true, s.data.Now()))).Style(
				style.FontSize(11), style.TextColor(pal.OnContainer), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			mgBtn("note-card-copy", s.tr("复制", "Copy"), mgGhost, true, func() { s.copyText(draft.Peek()) })
			mgBtn("note-card-del", s.tr("删除", "Delete"), mgDanger, true, func() {
				_, undo, err := s.data.Notes.Delete([]string{n.ID})
				if err != nil {
					s.toast(err.Error())
					return
				}
				if f != nil {
					f.editT = ""
					s.action(f, "note:item:deleted", fmt.Sprintf("user deleted note %q", n.Title()))
					f.cardToast(s.tr("已删除笔记", "Note deleted"), undo)
				}
				s.invalidate()
			})
			mgBtn("note-card-save", s.tr("保存", "Save"), mgPrimary, true, save)
		})
	})
}

// saveNoteCard keeps a note card's unsaved edit when the card docks: the
// Board's note list shows the note, not the draft.
func (s *Shell) saveNoteCard(f *fragment) {
	if f == nil || s.data == nil || strings.TrimSpace(f.editT) == "" {
		return
	}
	sid, ok := ParseSurfaceFragmentID(f.id)
	if !ok {
		return
	}
	if id, isNote := strings.CutPrefix(sid, "note:"); isNote {
		if _, err := s.data.Notes.Update(id, f.editT); err != nil {
			s.toast(err.Error())
			return
		}
		f.editT = ""
	}
}

// ==================== SESSION CARD ("session:<id>") ====================

func sessionCardDraftKey(sessID string) string { return "card:sess:in:" + sessID }

// sessionInitPending reports a session file still being loaded.
func (s *Shell) sessionInitPending(sessID string) bool {
	s.sessRT.mu.Lock()
	defer s.sessRT.mu.Unlock()
	return s.sessRT.pendingInit[sessID] != nil
}

// prepareSessionCard binds a background session's own runtime to its saved
// file and reads its history, without making it the active session. With
// create, a session that has no file yet gets one. It never touches the
// active session, or a runtime shared with the main chat.
func (s *Shell) prepareSessionCard(sessID string, create bool) {
	sessID = normalizeSessID(sessID)
	rec := s.sessionByID(sessID)
	if rec == nil || sessID == mainSessionID || sessID == s.activeSessID() || s.backendFactory == nil ||
		s.isSessionRunning(sessID) || s.sessionInitPending(sessID) {
		return
	}
	file, title := strings.TrimSpace(rec.SessionFile), rec.Title
	if file != "" {
		if fi, err := os.Stat(file); err != nil || fi.IsDir() {
			file = ""
		}
	}
	_, bound := s.sessionBackendBound(sessID)
	if file == "" && !bound && !create {
		return
	}
	b := s.backendForSession(sessID)
	sc, ok := b.(agent.SessionController)
	if !ok {
		return
	}
	show := func(msgs []agent.SessionMessage) {
		if len(msgs) == 0 || sessID == s.activeSessID() {
			return
		}
		if s.sess.cache == nil {
			s.sess.cache = map[string]*cachedChatState{}
		}
		st := s.sess.cache[sessID]
		if st == nil {
			st = &cachedChatState{scopeSent: true, sessionLang: s.preferredLanguage()}
			st.mountedSig, st.worktreeSig = s.sessionSigs(s.sessionByID(sessID))
			s.sess.cache[sessID] = st
		}
		if len(st.msgs) > 0 {
			return
		}
		st.msgs = s.sessionMessagesToMsgs(msgs)
		s.restoreDeliveryHistory(sessID, &st.msgs, msgs)
		for _, m := range st.msgs {
			if m.id == 0 {
				m.id = s.nextMsgID()
			}
		}
		s.invalidate()
	}
	// SwitchSession and NewSessionFile abort a live run: never call them on a
	// runtime that already holds this session.
	cur := strings.TrimSpace(sc.CurrentSessionFile())
	if bound || cur != "" && file != "" && filepath.Clean(cur) == filepath.Clean(file) {
		show(sc.SessionMessages())
		return
	}
	model, thinking := s.EffectiveSessionModelThinking(sessID)
	done := s.beginSessionInit(sessID)
	go func() {
		mu := s.sessionLock(sessID)
		mu.Lock()
		defer mu.Unlock()
		defer done()
		if file != "" {
			msgs, err := sc.SwitchSession(file)
			if err != nil {
				s.onMain(func() { s.toast(s.tr("历史消息载入失败：", "Could not load history: ") + err.Error()) })
				return
			}
			s.markSessionBackendBound(sessID, file)
			s.onMain(func() { show(msgs) })
		} else if nf, err := sc.NewSessionFile(title); err == nil && nf != "" {
			s.markSessionBackendBound(sessID, nf)
			s.onMain(func() {
				if r := s.sessionByID(sessID); r != nil {
					r.SessionFile = nf
					s.saveSessions()
				}
			})
		}
		if model != "" || thinking != "" {
			_ = s.applyBackendModelIfChanged(b, model, thinking)
		}
	}()
}

// sendFromSessionCard sends text to sessID and reports whether it was taken
// (a refused message stays in the composer). The Board's composer, with its
// text, images and comments, is left alone.
func (s *Shell) sendFromSessionCard(sessID, text string) bool {
	text = strings.TrimSpace(text)
	rec := s.sessionByID(sessID)
	if text == "" || rec == nil {
		return false
	}
	if ok, msg := s.checkCloudSendAllowed(s.isCloudSession(rec)); !ok {
		s.toast(msg)
		return false
	}
	if rec.Kind == "bot_group" {
		s.sendBotGroupUserMessage(rec, text)
		return true
	}
	if sessID == s.activeSessID() {
		if !s.handleBotNewPartCommand(rec, text) {
			s.dispatchAttachments(text, "card", false, nil, nil, false)
		}
		return true
	}
	if s.isSessionCompacting(sessID) {
		s.enqueueCompactionPrompt(sessID, text, "card")
		return true
	}
	// Sending waits for the UI thread, so it never runs on it.
	deliver := func() {
		_, err := s.SendMessageToChatSession(context.Background(), mcpserver.SendChatSessionMessageRequest{SessionID: sessID, Prompt: text})
		if err != nil {
			s.onMain(func() { s.toast(err.Error()) })
		}
	}
	s.prepareSessionCard(sessID, true)
	go func() {
		s.waitSessionReady(sessID)
		deliver()
	}()
	return true
}

// renderSessionCardBody is one conversation with its own composer. It stays
// on sessID whatever session the Board shows.
func (s *Shell) renderSessionCardBody(sessID string, f *fragment) {
	rec := s.sessionByID(sessID)
	if rec == nil {
		emptyState(s.tr("该会话已删除。", "This session was deleted."))
		return
	}
	accent := s.consoleAccent()
	msgs := s.sessionMsgsLocked(sessID)
	running := s.isSessionRunning(sessID)
	draftKey := sessionCardDraftKey(sessID)
	draft := s.strSig(draftKey, nil)
	submit := func() {
		if s.sendFromSessionCard(sessID, draft.Peek()) {
			s.setStr(draftKey, nil, "")
		}
		s.invalidate()
	}

	ui.Column().Key("sess-card-"+sessID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0), style.Gap(8),
	).Children(func() {
		sv := ui.ScrollView().Key("sess-card-scroll")
		if f != nil {
			sv = sv.TrackScroll(f.pageScroll())
			if seen := fmt.Sprint(len(msgs)); f.fields["sess:seen"] != seen {
				f.setField("sess:seen", seen)
				f.pageScroll().ScrollTo(0, math.MaxFloat32)
			}
		}
		sv.Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(2, 0, 10, 0), style.Gap(10)).Children(func() {
				if len(msgs) == 0 {
					s.sessionCardEmpty(rec)
				}
				for i, m := range msgs {
					if m != nil {
						s.sessionCardMessage(sessID, fmt.Sprintf("sess-card-m-%d", i), m, accent)
					}
				}
				if running {
					ui.Row().Key("sess-card-busy").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						s.renderAgentActivityOrb("sess-card-busy-orb", sessID, 18)
						ui.Text(s.tr("运行中…", "Working…")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				}
			})
		})

		ui.Row().Key("sess-card-composer").Style(
			style.Width(style.Fill), style.Padding(6, 8, 6, 12), style.Radius(20), style.Gap(6), style.Align(style.End), style.NoShrink(true),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
		).Children(func() {
			s.bindArea(draftKey, nil, nil).Lines(1, 4).
				Placeholder(s.tr("发送到这个会话… Enter 发送", "Message this session… Enter to send")).
				OnTextKey(func(k ui.TextKey) bool {
					if k.Key != ui.KeyEnter || k.Mods != 0 {
						return false
					}
					if s.sendFromSessionCard(sessID, k.Text()) {
						k.SetText("")
						s.setStr(draftKey, nil, "")
					}
					return true
				}).Key("sess-card-in").Label(s.tr("会话输入", "Session message")).Style(
				style.Grow(1), style.MinWidth(0), style.MinHeight(0), style.FontSize(12.5), style.LineHeight(1.4),
				style.Background(style.Transparent), style.BorderWidth(0), style.Padding(4, 0),
			)
			ui.Box().Key("sess-card-send").Style(
				style.Width(28), style.Height(28), style.Radius(14), style.NoShrink(true),
				style.Background(accent.Primary), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("发送", "Send")).Children(func() {
				ui.Icon(lucide.ArrowUp()).Style(style.FontSize(15), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
			}).OnClick(submit)
		})
	})
}

func (s *Shell) sessionCardEmpty(rec *SessionRecord) {
	switch {
	case s.sessionInitPending(rec.ID):
		fine(s.tr("正在载入历史消息…", "Loading history…"))
	case rec.MsgCount > 0:
		id := rec.ID
		if id == mainSessionID || s.backendFactory == nil {
			// These share the main chat's runtime, which holds one session.
			fine(s.tr("在看板中打开该会话后，历史消息会显示在这里。", "History shows here once this session is opened on the Board."))
			return
		}
		fine(s.tr("历史消息尚未载入。", "History is not loaded yet."))
		mgBtn("sess-card-load", s.tr("载入历史", "Load history"), mgOutline, true, func() {
			s.prepareSessionCard(id, false)
			s.invalidate()
		})
	default:
		fine(s.tr("还没有消息，直接在下方提问。", "No messages yet. Ask below."))
	}
}

func (s *Shell) sessionCardMessage(sessID, key string, m *message, accent theme.SeedPalette) {
	if m.confirm != nil && m.confirm.state == confirmPending {
		ui.Box().Key(key).Style(style.Width(style.Fill), style.Padding(8, 12), style.Radius(12), style.Background(theme.WaitBg)).Children(func() {
			ui.Text(s.tr("有一项操作等待确认，请放回看板处理。", "An action needs your approval. Dock this card to review it.")).Style(style.FontSize(12), style.TextColor(theme.WaitFg))
		})
		return
	}
	switch m.role {
	case roleUser:
		ui.Row().Key(key).Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
			ui.Box().Style(style.MaxWidth(300), style.Padding(8, 12), style.Radius(14, 4, 14, 14), style.Background(accent.Container)).Children(func() {
				ui.Text(m.text).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(accent.OnContainer)).Selectable()
			})
		})
	case roleAgent:
		if strings.TrimSpace(m.text) == "" && len(m.parts) == 0 {
			return
		}
		ui.Column().Key(key).Style(style.Width(style.Fill), style.Padding(10, 12), style.Radius(14), style.Gap(8), style.Background(theme.SurfaceLow)).Children(func() {
			if strings.TrimSpace(m.text) != "" {
				markdown.View(m.text, s.markdownOptsForSurface(sessID, m, s.imMarkdownOpts(), widgetSurfaceSummary))
			}
			s.renderMessagePartsForSessionSized(sessID, m, true, widgetSurfaceSummary)
		})
	case roleStep:
		if sum, _, _ := stepGroupSummary(m.steps); sum != "" {
			ui.Text(sum).Key(key).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
		}
	case roleNotice:
		fg := theme.Ink2
		if m.isErr {
			fg = theme.TomatoD
		}
		ui.Text(m.text).Key(key).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(fg))
	case roleCard:
		title := ""
		if m.card != nil {
			title = m.card.Title
		} else if m.cardRef != nil {
			title = m.cardRef.title
		}
		if title != "" {
			ui.Text("◈ "+title).Key(key).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
		}
	}
}
