package shell

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/readex"
	"agentlite/internal/theme"
	"agentlite/internal/uilab"
)

const (
	readexModuleID     = "readex"
	readexPageID       = "workspace"
	maxLiveReadexCards = 3

	// readexSplitDefault is the lab's share of the workspace. Letting go of the
	// divider outside [readexSplitSnapLo, readexSplitSnapHi] folds a pane away.
	readexSplitDefault = float32(0.42)
	readexSplitSnapLo  = float32(0.14)
	readexSplitSnapHi  = float32(0.86)

	// readexHandoffWait is how long a rewrite sent to a background session is
	// shown as under way before that session reports that it is running.
	readexHandoffWait = 20 * time.Second
)

// Whether the composer sends the lab's values. Unset, it does once the user
// has moved a control.
const (
	readexLabAttachOn  = "on"
	readexLabAttachOff = "off"
)

// readexPopover is the question box opened by a selection or a formula. The
// offsets are in the document's content, so they stay with the passage.
type readexPopover struct {
	Scope   string // pane it belongs to (readexPane.key)
	Kind    string // readex.SourceSelection | readex.SourceFormula
	Quote   string
	AnchorY float32 // top of the passage
	BelowY  float32 // bottom of the passage
}

// readexCardDrag is the card under the pointer. It is written on every move,
// so only bindings read it: rebuilding the pressed element would end the drag.
type readexCardDrag struct {
	Gen    uint64 // pane build the drag began in; a later build ignores it
	CardID string
	X, Y   float32
	DX, DY float32
}

// readexCardGeom holds live reactive position and custom dimensions for an open
// or floating FollowUpCard so drag and resize run at 120Hz with 0 workspace rebuilds.
type readexCardGeom struct {
	X, Y float32
	W, H float32 // 0 = auto/default
}

// readexLinkUndo is what a lab:// link in the text replaced.
type readexLinkUndo struct {
	LabID string
	Prev  map[string]uilab.Value
}

type readexShellState struct {
	mu      sync.Mutex
	reg     *uilab.Registry
	svc     *readex.Service
	dataDir string

	// Fine-grained reactive signals (0 full-window invalidations on slider drag or card token stream).
	labSigs       map[uilab.LabKey]*ui.Signal[uint64]
	dirtySig      *ui.Signal[uint64]
	cardStreamSig map[string]*ui.Signal[uint64] // childSessionID -> rev
	wsRevSig      *ui.Signal[uint64]

	// Active Readex workspace UI state (main thread).
	activeWorkspaceID  string
	boardDetailOpen    bool
	boardGalleryForced bool
	galleryQuery       string
	galleryFilter      string // "all" | "session" | "sample"
	seededShowcase     bool
	cardDrafts         map[string]string // cardID -> follow-up input text

	// Reading panes. Keys are readexPane.key (workspace + card) unless noted.
	composerSig     *ui.Signal[uint64] // composer mode, restore bar
	attachSig       *ui.Signal[uint64] // labAttach
	popoverSig      *ui.Signal[*readexPopover]
	dragSig         *ui.Signal[readexCardDrag]
	cardGeoms       map[string]*ui.Signal[readexCardGeom]
	paneSizes       map[string]ui.Size
	splitSigs       map[string]*ui.Signal[float32]
	composerRewrite map[string]bool
	composerFocus   string                    // pane whose composer takes the focus as it is built
	labAttach       map[string]string         // lab tab ID -> readexLabAttachOn/Off, for the current draft
	linkUndo        map[string]readexLinkUndo // workspace ID ->
	docViews        map[string]*markdown.ViewElement
	pendingAnchor   map[string]string // heading to show once the document is built
	trayExpanded    map[string]bool
	paneGen         uint64

	// Rewrites handed to a session that has not started on them yet.
	handoffs   map[string]bool // workspace ID ->
	handoffSig *ui.Signal[uint64]

	// Modal dialogs inside Readex workspace.
	newWsOpen    bool
	newWsTitle   string
	newWsDoc     string
	addLabOpen   bool
	newLabTitle  string
	newLabSource string

	// Debounced persistence timers for workspace lab slider drags.
	saveTimers map[string]*time.Timer

	// LRU list of live forked child session IDs for floating follow-up cards (max 3 open runtimes).
	liveCardSessions []string
}

var (
	readexStatesMu sync.Mutex
	readexStates   = map[*Shell]*readexShellState{}
)

func (s *Shell) readexState() *readexShellState {
	readexStatesMu.Lock()
	defer readexStatesMu.Unlock()
	st := readexStates[s]
	if st == nil {
		st = &readexShellState{
			reg:           uilab.NewRegistry(),
			labSigs:       map[uilab.LabKey]*ui.Signal[uint64]{},
			dirtySig:      ui.NewSignal(uint64(0)),
			cardStreamSig: map[string]*ui.Signal[uint64]{},
			wsRevSig:      ui.NewSignal(uint64(0)),
			cardDrafts:    map[string]string{},
			saveTimers:    map[string]*time.Timer{},

			composerSig:     ui.NewSignal(uint64(0)),
			attachSig:       ui.NewSignal(uint64(0)),
			popoverSig:      ui.NewSignal[*readexPopover](nil),
			dragSig:         ui.NewSignal(readexCardDrag{}),
			cardGeoms:       map[string]*ui.Signal[readexCardGeom]{},
			paneSizes:       map[string]ui.Size{},
			splitSigs:       map[string]*ui.Signal[float32]{},
			composerRewrite: map[string]bool{},
			labAttach:       map[string]string{},
			linkUndo:        map[string]readexLinkUndo{},
			docViews:        map[string]*markdown.ViewElement{},
			pendingAnchor:   map[string]string{},
			trayExpanded:    map[string]bool{},

			handoffs:   map[string]bool{},
			handoffSig: ui.NewSignal(uint64(0)),
		}
		readexStates[s] = st
	}
	return st
}

func (s *Shell) isReadexEnabled() bool {
	if s == nil {
		return false
	}
	mod, ok := s.moduleRegistry().Lookup(readexModuleID)
	if !ok {
		return true
	}
	return mod.Enabled
}

// ReadexService lazily opens `<modulesDataRoot>/readex/readex.db` (or a per-shell
// temp folder in headless tests) for persisting workspaces, labs, snapshots, and cards.
func (s *Shell) ReadexService() *readex.Service {
	if s == nil {
		return nil
	}
	st := s.readexState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.svc != nil {
		return st.svc
	}
	root := strings.TrimSpace(s.modulesDataRoot())
	var dir string
	if root != "" {
		dir = filepath.Join(root, readexModuleID)
	} else {
		tmp, err := os.MkdirTemp("", "agent-lite-readex-*")
		if err != nil {
			dir = filepath.Join(os.TempDir(), "agent-lite-readex")
		} else {
			dir = tmp
		}
	}
	_ = os.MkdirAll(dir, 0o755)
	svc, err := readex.Open(filepath.Join(dir, "readex.db"))
	if err != nil {
		return nil
	}
	st.dataDir = dir
	st.svc = svc
	return svc
}

func (s *Shell) closeReadex() {
	readexStatesMu.Lock()
	st := readexStates[s]
	delete(readexStates, s)
	readexStatesMu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	for k, tm := range st.saveTimers {
		if tm != nil {
			tm.Stop()
		}
		delete(st.saveTimers, k)
	}
	svc := st.svc
	st.svc = nil
	st.mu.Unlock()
	if svc != nil {
		_ = svc.Close()
	}
}

func (st *readexShellState) labSignal(key uilab.LabKey) *ui.Signal[uint64] {
	st.mu.Lock()
	defer st.mu.Unlock()
	sig := st.labSigs[key]
	if sig == nil {
		sig = ui.NewSignal(uint64(0))
		st.labSigs[key] = sig
	}
	return sig
}

func (st *readexShellState) bumpLabSignal(key uilab.LabKey, markDirty bool) {
	sig := st.labSignal(key)
	sig.Set(sig.Peek() + 1)
	if markDirty {
		st.dirtySig.Set(st.dirtySig.Peek() + 1)
	}
}

func (st *readexShellState) bumpDirtySignal() {
	st.dirtySig.Set(st.dirtySig.Peek() + 1)
}

func (st *readexShellState) bumpWorkspaceRev() {
	st.wsRevSig.Set(st.wsRevSig.Peek() + 1)
}

func (st *readexShellState) ensureCardGeomSig(card readex.FollowUpCard) *ui.Signal[readexCardGeom] {
	if st.cardGeoms == nil {
		st.cardGeoms = map[string]*ui.Signal[readexCardGeom]{}
	}
	sig := st.cardGeoms[card.ID]
	if sig == nil {
		sig = ui.NewSignal(readexCardGeom{
			X: float32(card.FloatX),
			Y: float32(card.FloatY),
			W: float32(card.FloatW),
			H: float32(card.FloatH),
		})
		st.cardGeoms[card.ID] = sig
	}
	return sig
}

func (st *readexShellState) setCardGeom(cardID string, g readexCardGeom) {
	if st.cardGeoms == nil {
		st.cardGeoms = map[string]*ui.Signal[readexCardGeom]{}
	}
	if sig := st.cardGeoms[cardID]; sig != nil {
		if sig.Peek() != g {
			sig.Set(g)
		}
		return
	}
	st.cardGeoms[cardID] = ui.NewSignal(g)
}

func (st *readexShellState) setCardGeomXY(cardID string, x, y float32) {
	var cur readexCardGeom
	if sig := st.cardGeoms[cardID]; sig != nil {
		cur = sig.Peek()
	}
	cur.X, cur.Y = x, y
	st.setCardGeom(cardID, cur)
}

func (st *readexShellState) setCardGeomSize(cardID string, w, h float32) {
	var cur readexCardGeom
	if sig := st.cardGeoms[cardID]; sig != nil {
		cur = sig.Peek()
	}
	cur.W, cur.H = w, h
	st.setCardGeom(cardID, cur)
}

func (st *readexShellState) bumpComposer() {
	st.composerSig.Set(st.composerSig.Peek() + 1)
}

// isWorkspaceIterating reports whether a rewrite of the workspace was sent to a
// session that has not started running yet. From then on the session itself
// tells (Shell.isSessionActivelyRunning).
func (st *readexShellState) isWorkspaceIterating(wsID string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.handoffs[wsID]
}

// endWorkspaceHandoff forgets a sent rewrite and reports whether there was one.
// It sets no signal, so that a binding may call it.
func (st *readexShellState) endWorkspaceHandoff(wsID string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	had := st.handoffs[wsID]
	delete(st.handoffs, wsID)
	if tm := st.saveTimers["handoff:"+wsID]; tm != nil {
		tm.Stop()
		delete(st.saveTimers, "handoff:"+wsID)
	}
	return had
}

// beginReadexHandoff marks a rewrite as sent. The mark goes when the session
// starts running, or after readexHandoffWait if it never does.
func (s *Shell) beginReadexHandoff(wsID string) {
	st := s.readexState()
	st.endWorkspaceHandoff(wsID)
	st.mu.Lock()
	st.handoffs[wsID] = true
	st.saveTimers["handoff:"+wsID] = time.AfterFunc(readexHandoffWait, func() {
		s.onMainNoInv(func() {
			if st.endWorkspaceHandoff(wsID) {
				st.handoffSig.Set(st.handoffSig.Peek() + 1)
			}
		})
	})
	st.mu.Unlock()
	st.handoffSig.Set(st.handoffSig.Peek() + 1)
}

// setLabAttach overrides whether the current draft carries the lab's values;
// "" goes back to following the user's edits.
func (st *readexShellState) setLabAttach(labID, state string) {
	if state == "" {
		delete(st.labAttach, labID)
	} else {
		st.labAttach[labID] = state
	}
	st.attachSig.Set(st.attachSig.Peek() + 1)
}

func (st *readexShellState) labAttached(labID string, inst *uilab.LabInstance) bool {
	switch st.labAttach[labID] {
	case readexLabAttachOn:
		return true
	case readexLabAttachOff:
		return false
	}
	return inst.IsDirty()
}

// splitSignal is the lab's share of the pane's width.
func (st *readexShellState) splitSignal(key string) *ui.Signal[float32] {
	sig := st.splitSigs[key]
	if sig == nil {
		sig = ui.NewSignal(readexSplitDefault)
		st.splitSigs[key] = sig
	}
	return sig
}

func (st *readexShellState) cardSignal(sessionID string) *ui.Signal[uint64] {
	st.mu.Lock()
	defer st.mu.Unlock()
	sig := st.cardStreamSig[sessionID]
	if sig == nil {
		sig = ui.NewSignal(uint64(0))
		st.cardStreamSig[sessionID] = sig
	}
	return sig
}

func (s *Shell) notifyReadexCardSessionEvent(sessionID string) {
	if s == nil || sessionID == "" {
		return
	}
	st := s.readexState()
	sig := st.cardSignal(sessionID)
	sig.Set(sig.Peek() + 1)
}

func (s *Shell) syncReadexCardStreamMsg(m *message) {
	if s == nil || m == nil {
		return
	}
	sigs := streamExt(s).ensureMsgSigs(m)
	if sigs.text.Peek() != m.text {
		sigs.text.Set(m.text)
	}
	if sigs.done.Peek() != m.done {
		sigs.done.Set(m.done)
	}
}

func (s *Shell) isReadexCardSession(sessionID string) bool {
	if s == nil || sessionID == "" {
		return false
	}
	rec := s.sessionByID(sessionID)
	return rec != nil && rec.RelationKind == "side_task" && rec.SideSurface == "readex"
}

// registerLiveReadexCardRuntime enforces at most maxLiveReadexCards (3) concurrent
// live backends across floating follow-up cards; older idle runtimes are closed
// while keeping their JSONL SessionFile intact for transparent rebind on next ask.
func (s *Shell) registerLiveReadexCardRuntime(sessionID string) {
	if s == nil || sessionID == "" {
		return
	}
	st := s.readexState()
	st.mu.Lock()
	st.liveCardSessions = slices.DeleteFunc(st.liveCardSessions, func(id string) bool { return id == sessionID })
	st.liveCardSessions = append(st.liveCardSessions, sessionID)
	var evict []string
	for len(st.liveCardSessions) > maxLiveReadexCards {
		cand := st.liveCardSessions[0]
		st.liveCardSessions = st.liveCardSessions[1:]
		evict = append(evict, cand)
	}
	st.mu.Unlock()

	for _, oldID := range evict {
		if cst := s.sess.cache[oldID]; cst != nil && cst.running {
			// Still streaming: put it back at the front instead of interrupting mid-turn.
			st.mu.Lock()
			st.liveCardSessions = append([]string{oldID}, st.liveCardSessions...)
			st.mu.Unlock()
			continue
		}
		s.closeSessionRuntime(oldID)
	}
}

func readexMsgKey(m *message) string {
	if m == nil {
		return "msg-0"
	}
	if id := strings.TrimSpace(m.entryID); id != "" {
		return id
	}
	return fmt.Sprintf("msg-%d", m.id)
}

// rekeyReadexMessageLabs migrates any LabInstance created under transient "msg-<id>"
// while streaming to the persistent entryID assigned at TurnDone, and moves its
// reactive signal seamlessly so post-turn Stream->View swaps keep user slider states.
func (s *Shell) rekeyReadexMessageLabs(sessionID string, msgID int, entryID string) {
	if s == nil || strings.TrimSpace(entryID) == "" || msgID <= 0 {
		return
	}
	sessID := normalizeSessID(sessionID)
	oldMsgKey := fmt.Sprintf("msg-%d", msgID)
	if oldMsgKey == entryID {
		return
	}
	st := s.readexState()
	st.reg.ReKeyMessage(sessID, oldMsgKey, entryID)
	st.mu.Lock()
	for k, sig := range st.labSigs {
		if k.SessionID == sessID && k.MsgKey == oldMsgKey {
			newK := uilab.LabKey{SessionID: sessID, MsgKey: entryID, LabIndexOrID: k.LabIndexOrID}
			if _, exists := st.labSigs[newK]; !exists {
				st.labSigs[newK] = sig
			}
			delete(st.labSigs, k)
		}
	}
	st.mu.Unlock()
}

func (s *Shell) hasDirtySessionViewState(sessID string) bool {
	if s == nil {
		return false
	}
	sid := normalizeSessID(sessID)
	return len(s.readexState().reg.DirtyLabsForSession(sid)) > 0 || s.hasStagedWidgetState(sid)
}

// consumeSessionViewStatePrefix snapshots any dirty inline <Lab> controls or
// staged HTML widget modelContent touched by the user in sessID since the last
// message send, clears their dirty flags, and formats a sanitized wire prefix.
func (s *Shell) consumeSessionViewStatePrefix(sessID string) string {
	if s == nil {
		return ""
	}
	sid := normalizeSessID(sessID)
	var out strings.Builder
	st := s.readexState()
	snaps := st.reg.DirtyLabsForSession(sid)
	if len(snaps) > 0 {
		st.reg.MarkSessionSent(sid)
		st.bumpDirtySignal()
		if block := strings.TrimSpace(uilab.FormatViewStateBlock(snaps)); block != "" {
			out.WriteString(block)
			out.WriteString("\n\n")
		}
	}
	if wblk := s.consumeSessionWidgetStatePrefix(sid); wblk != "" {
		out.WriteString(wblk)
	}
	return out.String()
}

// renderReadexViewStateComposerPill renders a calm Quiet-M3E removable pill
// beside composer comments whenever the user has modified an inline <Lab>'s
// parameters since the previous prompt, making [view_state] loopback visible
// and controllable.
func (s *Shell) renderReadexViewStateComposerPill() {
	if s == nil {
		return
	}
	st := s.readexState()
	ui.Dynamic(func() {
		_ = st.dirtySig.Get()
		sid := s.activeSessID()
		snaps := st.reg.DirtyLabsForSession(sid)
		if len(snaps) == 0 {
			return
		}
		summary := readexSnapshotsChipLabel(s, snaps)
		accent := s.consoleAccent()
		ui.Row().Key("rx-viewstate-pill").Style(
			style.Align(style.Center), style.Padding(2, 4, 2, 9), style.Gap(5), style.Radius(999),
			style.Background(accent.Container), style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.22)),
		).Children(func() {
			ui.Icon(lucide.SlidersHorizontal()).Style(style.FontSize(12), style.TextColor(accent.OnContainer))
			ui.Text(summary).Style(
				style.FontSize(11.5), style.FontWeight(550), style.TextColor(accent.OnContainer),
				style.MaxWidth(280), style.SingleLine(true),
			).TooltipTruncated()
			iconBtn("rx-viewstate-clear", s.tr("不附带当前参数", "Clear parameter state"), iconClose, iconStyle{
				size: 18, iconPx: 11, fg: accent.OnContainer, hover: theme.SurfaceHigh,
			}).OnClick(func() {
				st.reg.MarkSessionSent(sid)
				st.bumpDirtySignal()
			})
		})
	})
}

func formatReadexScalarValue(v uilab.Value) string {
	if v.Kind == uilab.KindNumber {
		return uilab.FormatScalar(v.Num)
	}
	return v.AsString()
}

func readexSnapshotsChipLabel(s *Shell, snaps []uilab.LabStateSnapshot) string {
	if len(snaps) == 0 {
		return ""
	}
	first := snaps[0]
	var parts []string
	for _, c := range first.Controls {
		if c.Touched || len(parts) < 2 {
			valTxt := formatReadexScalarValue(c.Value) + c.Unit
			name := c.Name
			if c.Label != "" && len([]rune(c.Label)) <= 8 {
				name = c.Label
			}
			parts = append(parts, name+"="+valTxt)
			if len(parts) >= 3 {
				break
			}
		}
	}
	title := strings.TrimSpace(first.Title)
	if title == "" {
		title = s.tr("实验参数", "Lab state")
	}
	if len(snaps) > 1 {
		title += fmt.Sprintf(" +%d", len(snaps)-1)
	}
	if len(parts) == 0 {
		return title
	}
	return title + " · " + strings.Join(parts, ", ")
}

func formatSnapshotSummary(snap uilab.LabStateSnapshot) string {
	var inParts []string
	for _, c := range snap.Controls {
		inParts = append(inParts, fmt.Sprintf("%s=%s%s", c.Name, formatReadexScalarValue(c.Value), c.Unit))
		if len(inParts) >= 4 {
			break
		}
	}
	var outParts []string
	for _, o := range snap.Outputs {
		if !o.Valid {
			continue
		}
		lbl := strings.TrimSpace(o.Label)
		if len([]rune(lbl)) > 10 {
			lbl = string([]rune(lbl)[:10])
		}
		outParts = append(outParts, fmt.Sprintf("%s=%s", lbl, o.Formatted))
		if len(outParts) >= 2 {
			break
		}
	}
	res := strings.Join(inParts, ", ")
	if len(outParts) > 0 {
		if res != "" {
			res += " → "
		}
		res += strings.Join(outParts, " · ")
	}
	return res
}

func encodeLabValuesJSON(vals map[string]uilab.Value) string {
	if len(vals) == 0 {
		return "{}"
	}
	raw := make(map[string]any, len(vals))
	for k, v := range vals {
		switch v.Kind {
		case uilab.KindNumber:
			raw[k] = v.Num
		case uilab.KindBool:
			raw[k] = v.Bool
		default:
			raw[k] = v.Str
		}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func applyValuesMapToInstance(inst *uilab.LabInstance, m map[string]any) {
	if inst == nil || len(m) == 0 {
		return
	}
	for k, raw := range m {
		switch v := raw.(type) {
		case float64:
			inst.SetValue(k, uilab.NumberValue(v))
		case bool:
			inst.SetValue(k, uilab.BoolValue(v))
		case string:
			inst.SetValue(k, uilab.StringValue(v))
		}
	}
}

// scheduleSaveWorkspaceLabValues debounces live slider writes to SQLite (500ms)
// so 120Hz dragging never hits disk per frame.
func (s *Shell) scheduleSaveWorkspaceLabValues(wsLabID string, inst *uilab.LabInstance) {
	if s == nil || wsLabID == "" || inst == nil {
		return
	}
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	jsonStr := encodeLabValuesJSON(inst.ValuesCopy())
	st := s.readexState()
	st.mu.Lock()
	if prev := st.saveTimers[wsLabID]; prev != nil {
		prev.Stop()
	}
	st.saveTimers[wsLabID] = time.AfterFunc(450*time.Millisecond, func() {
		_, _ = svc.UpdateLabValues(wsLabID, jsonStr)
	})
	st.mu.Unlock()
}

// readexLabInstance returns the live instance of a workspace lab, reconciled
// with its source. One that no pane has shown yet starts at the saved values.
func (s *Shell) readexLabInstance(wsID string, tab readex.LabTab) *uilab.LabInstance {
	st := s.readexState()
	sess, msg := "readex-ws-"+wsID, "labtab-"+tab.ID
	fresh := st.reg.Get(sess, msg, tab.ID) == nil
	inst := st.reg.Sync(sess, msg, tab.ID, uilab.Compile(tab.Source, false))
	if fresh {
		if vals, err := tab.LiveValues(); err == nil {
			applyValuesMapToInstance(inst, vals)
		}
	}
	return inst
}

// stopReadexLabSave drops a pending slider write and reports whether there was one.
func (st *readexShellState) stopReadexLabSave(labID string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	tm := st.saveTimers[labID]
	delete(st.saveTimers, labID)
	return tm != nil && tm.Stop()
}

// flushReadexLiveLabValues commits any in-memory or debounced slider positions
// for tabs into SQLite before snapshotting or switching versions.
func (s *Shell) flushReadexLiveLabValues(wsID string, tabs []readex.LabTab) {
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	st := s.readexState()
	for _, tb := range tabs {
		pending := st.stopReadexLabSave(tb.ID)
		if inst := st.reg.Get("readex-ws-"+wsID, "labtab-"+tb.ID, tb.ID); inst != nil {
			encoded := encodeLabValuesJSON(inst.ValuesCopy())
			if pending || encoded != tb.LiveValuesJSON {
				_, _ = svc.UpdateLabValues(tb.ID, encoded)
			}
		}
	}
}

// saveReadexRevision records the workspace as it is now, slider positions
// still waiting to be saved included, before rewriting or modifying it.
func (s *Shell) saveReadexRevision(ws readex.Workspace, tabs []readex.LabTab, note string) error {
	svc := s.ReadexService()
	if svc == nil {
		return readex.ErrNotFound
	}
	s.flushReadexLiveLabValues(ws.ID, tabs)
	_, err := svc.SaveRevisionSnapshot(ws.ID, note)
	return err
}

// switchReadexWorkspaceVersion switches ws to targetVersion non-destructively,
// saving the outgoing version's live lab values and rehydrating the target
// version's live lab instances.
func (s *Shell) switchReadexWorkspaceVersion(ws readex.Workspace, tabs []readex.LabTab, targetVersion int) {
	svc := s.ReadexService()
	if svc == nil || targetVersion == max(ws.Version, 1) {
		return
	}
	s.flushReadexLiveLabValues(ws.ID, tabs)
	switched, labs, err := svc.SwitchWorkspaceVersion(ws.ID, targetVersion)
	if err != nil {
		s.consoleToast(s.tr("切换版本失败：", "Could not switch version: ") + err.Error())
		return
	}
	st := s.readexState()
	for _, tb := range labs {
		inst := s.readexLabInstance(ws.ID, tb)
		inst.ApplyPreset(uilab.PresetSpec{Reset: true})
		if vals, verr := tb.LiveValues(); verr == nil {
			applyValuesMapToInstance(inst, vals)
		}
		st.bumpLabSignal(inst.Key, false)
		if tb.ID == switched.ActiveLabID {
			s.broadcastReadexLabValues(ws.ID, tb.ID, inst)
		}
	}
	delete(st.linkUndo, ws.ID)
	st.popoverSig.Set(nil)
	st.bumpComposer()
	st.bumpWorkspaceRev()
	s.consoleToast(fmt.Sprintf(s.tr("已切换到 v%d", "Switched to v%d"), max(switched.Version, 1)))
}

// readexSnapshotPreset spells saved lab values as a <Preset>. It returns ""
// when no value can be written in the set="k=v, …" form.
func readexSnapshotPreset(label string, vals map[string]any) string {
	names := make([]string, 0, len(vals))
	for k := range vals {
		names = append(names, k)
	}
	slices.Sort(names)
	var set []string
	for _, k := range names {
		var v string
		switch x := vals[k].(type) {
		case float64:
			v = strconv.FormatFloat(x, 'f', -1, 64)
		case bool:
			v = strconv.FormatBool(x)
		case string:
			v = x
		}
		if v == "" || strings.ContainsAny(k+v, ",;=\"'<>{}\n") {
			continue
		}
		set = append(set, k+"="+v)
	}
	if len(set) == 0 {
		return ""
	}
	label = strings.TrimSpace(strings.Map(func(c rune) rune {
		if strings.ContainsRune("\"'<>{}\n\r", c) {
			return ' '
		}
		return c
	}, label))
	return fmt.Sprintf(`<Preset label="%s" set="%s" />`, label, strings.Join(set, ", "))
}

// insertReadexPreset puts preset at the end of a lab's source, inside </Lab>.
func insertReadexPreset(src, preset string) string {
	at := -1
	for i := len(src) - len("</Lab>"); i >= 0; i-- {
		if strings.EqualFold(src[i:i+len("</Lab>")], "</Lab>") {
			at = i
			break
		}
	}
	if at < 0 {
		return strings.TrimRight(src, " \n") + "\n" + preset + "\n"
	}
	return strings.TrimRight(src[:at], " \n") + "\n  " + preset + "\n" + src[at:]
}

// readexDocBody drops a leading "# H1" that only repeats the title the top bar
// already shows.
func readexDocBody(ws readex.Workspace) string {
	doc := strings.TrimLeft(ws.DocMarkdown, " \t\r\n")
	line, rest, _ := strings.Cut(doc, "\n")
	h1, ok := strings.CutPrefix(line, "# ")
	if !ok {
		return ws.DocMarkdown
	}
	h := readexHeadingKey(h1)
	for _, title := range []string{ws.Title, ws.DocTitle} {
		if h != "" && h == readexHeadingKey(title) {
			return strings.TrimLeft(rest, "\r\n")
		}
	}
	return ws.DocMarkdown
}

// readexHeadingKey keeps the letters and digits of a heading, in lower case.
func readexHeadingKey(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			return unicode.ToLower(c)
		}
		return -1
	}, s)
}

// matchReadexHeading finds the heading an anchor names: by slug, else by its
// letters, else the first that contains the anchor or is contained in it.
func matchReadexHeading(headings []string, anchor string) int {
	anchor = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(anchor), "#"))
	key := readexHeadingKey(anchor)
	if key == "" {
		return -1
	}
	slug := markdown.Slug(anchor)
	for i, h := range headings {
		if markdown.Slug(h) == slug || readexHeadingKey(h) == key {
			return i
		}
	}
	for i, h := range headings {
		if strings.Contains(readexHeadingKey(h), key) {
			return i
		}
	}
	for i, h := range headings {
		if hk := readexHeadingKey(h); len([]rune(hk)) >= 2 && strings.Contains(key, hk) {
			return i
		}
	}
	return -1
}

// readexHeadingFraction is how far down the text a heading is, from 0 to 1.
func readexHeadingFraction(doc, anchor string) (float32, bool) {
	var headings []string
	var offs []int
	fenced := false
	for off := 0; off < len(doc); {
		line, _, _ := strings.Cut(doc[off:], "\n")
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			fenced = !fenced
		} else if !fenced && strings.HasPrefix(trim, "#") {
			headings = append(headings, strings.TrimSpace(strings.TrimLeft(trim, "#")))
			offs = append(offs, off)
		}
		off += len(line) + 1
	}
	i := matchReadexHeading(headings, anchor)
	if i < 0 {
		return 0, false
	}
	return float32(offs[i]) / float32(len(doc)), true
}

// readexCapsuleTops pushes capsules down so that no two are closer than gap.
// tops is in ascending order.
func readexCapsuleTops(tops []float32, gap float32) []float32 {
	out := slices.Clone(tops)
	for i := 1; i < len(out); i++ {
		out[i] = max(out[i], out[i-1]+gap)
	}
	return out
}

// promoteReadexLabToBuilder escalates an interactive Readex <Lab> and its current
// parameter values into an Artifacts Builder full-stack React 18 + SQLite request.
func (s *Shell) promoteReadexLabToBuilder(inst *uilab.LabInstance, rawSrc string) {
	if s == nil {
		return
	}
	var snapBlock string
	title := s.tr("交互实验台", "Interactive Lab")
	if inst != nil {
		snap := inst.Snapshot()
		if strings.TrimSpace(snap.Title) != "" {
			title = snap.Title
		}
		snapBlock = uilab.FormatViewStateBlock([]uilab.LabStateSnapshot{snap})
	}
	prompt := fmt.Sprintf(
		s.tr("请使用 artifact_builder 将以下 Readex 交互实验台「%s」升级并构建为一个完整的 React 18 + SQLite 持久化微应用（保留当前参数预设与可视化，并增加实验记录保存、对比表与导出能力）：\n\n%s\n\n```readex\n%s\n```",
			"Use artifact_builder to upgrade this Readex interactive lab %q into a persistent React 18 + SQLite micro-app (preserving current parameters/visuals and adding saved experiment records & comparison table):\n\n%s\n\n```readex\n%s\n```"),
		title, strings.TrimSpace(snapBlock), strings.TrimSpace(rawSrc),
	)
	s.consoleSwitchView(cViewChat)
	s.setConsoleDraft(prompt)
	s.consoleToast(s.tr("已生成「升级为微应用」指令，按回车即可交由 Artifacts Builder 构建", "Prepared Artifacts Builder upgrade prompt in composer"))
	s.invalidate()
}

// openInlineLabInReadex copies an inline chat/workbench <Lab> (along with its
// surrounding assistant explanation Markdown and current user-adjusted slider
// values) into a dedicated dual-pane Readex workspace and navigates to it.
func (s *Shell) openInlineLabInReadex(sessID, msgKey string, inst *uilab.LabInstance, rawLabSrc string) {
	if s == nil {
		return
	}
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	title := s.tr("交互精读实验", "Interactive Readex")
	if inst != nil {
		snap := inst.Snapshot()
		if strings.TrimSpace(snap.Title) != "" {
			title = snap.Title
		}
	} else if compiled := uilab.Compile(rawLabSrc, false); compiled != nil && strings.TrimSpace(compiled.Title) != "" {
		title = compiled.Title
	}

	// Extract surrounding prose from the originating message (stripping ```readex fences so the right pane holds clean derivation prose).
	docMd := s.findMessageProseForReadex(sessID, msgKey, title)
	baseEntry := ""
	if !strings.HasPrefix(msgKey, "msg-") {
		baseEntry = msgKey
	}

	ws, err := svc.CreateWorkspace(readex.Workspace{
		Title:         title,
		DocTitle:      title,
		DocMarkdown:   docMd,
		BaseSessionID: normalizeSessID(sessID),
		BaseEntryID:   baseEntry,
		LayoutMode:    readex.LayoutSplit,
	})
	if err != nil {
		s.consoleToast(err.Error())
		return
	}

	valsJSON := "{}"
	if inst != nil {
		valsJSON = encodeLabValuesJSON(inst.ValuesCopy())
	}
	tab, err := svc.UpsertLabTab(readex.LabTab{
		WorkspaceID:    ws.ID,
		Title:          title,
		Source:         rawLabSrc,
		OriginEntryID:  baseEntry,
		LiveValuesJSON: valsJSON,
	})
	if err == nil {
		ws, _ = svc.SetWorkspaceLayout(ws.ID, readex.LayoutSplit, tab.ID)
	}

	st := s.readexState()
	st.activeWorkspaceID = ws.ID
	st.boardDetailOpen = true
	st.boardGalleryForced = false
	st.bumpWorkspaceRev()
	s.openModuleBoardPage(readexModuleID, readexPageID)
}

func (s *Shell) findMessageProseForReadex(sessID, msgKey, fallbackTitle string) string {
	var msgs []*message
	if normalizeSessID(sessID) == s.activeSessID() {
		msgs = s.chat.msgs
	} else if cst := s.sess.cache[sessID]; cst != nil {
		msgs = cst.msgs
	}
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if readexMsgKey(m) == msgKey || fmt.Sprintf("msg-%d", m.id) == msgKey {
			cleaned := stripReadexFencesFromMarkdown(m.text)
			if strings.TrimSpace(cleaned) != "" {
				return cleaned
			}
		}
	}
	return "# " + fallbackTitle + "\n\n" + s.tr(
		"在左侧拖动参数滑块或三维流形视角，点击任一数学公式、划选段落文字，或在底部输入框直接提问，即可拉起不打断阅读位置的 AI 追问卡。",
		"Drag sliders or rotate the 3D view on the left, click any formula or select text on the right, or ask in the composer below to open a follow-up card that never moves your reading position.",
	)
}

func stripReadexFencesFromMarkdown(md string) string {
	lines := strings.Split(md, "\n")
	var out []string
	inFence := false
	for _, ln := range lines {
		trim := strings.TrimSpace(ln)
		if !inFence {
			low := strings.ToLower(trim)
			if strings.HasPrefix(low, "```readex") || strings.HasPrefix(low, "```uilab") || strings.HasPrefix(low, "```dil") {
				inFence = true
				continue
			}
			out = append(out, ln)
		} else if strings.HasPrefix(trim, "```") {
			inFence = false
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
