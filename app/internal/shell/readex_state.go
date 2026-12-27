package shell

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/readex"
	"agentlite/internal/theme"
	"agentlite/internal/uilab"
)

const (
	readexModuleID      = "readex"
	readexPageID        = "workspace"
	maxLiveReadexCards  = 3
)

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
	iterateBarOpen     bool
	iterateDraft       string
	seededShowcase     bool
	labAskDraft        string
	rightAskDraft      string
	cardDrafts        map[string]string // cardID -> follow-up input text
	highlightedQuote  string

	// Modal dialogs inside Readex workspace.
	newWsOpen     bool
	newWsTitle    string
	newWsDoc      string
	addLabOpen    bool
	newLabTitle   string
	newLabSource  string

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
	return len(s.readexState().reg.DirtyLabsForSession(sid)) > 0
}

// consumeSessionViewStatePrefix snapshots any dirty inline <Lab> controls touched
// by the user in sessID since the last message send, clears their dirty flags,
// and formats a sanitized [view_state]...[/view_state] wire prefix.
func (s *Shell) consumeSessionViewStatePrefix(sessID string) string {
	if s == nil {
		return ""
	}
	sid := normalizeSessID(sessID)
	st := s.readexState()
	snaps := st.reg.DirtyLabsForSession(sid)
	if len(snaps) == 0 {
		return ""
	}
	st.reg.MarkSessionSent(sid)
	st.bumpDirtySignal()
	block := strings.TrimSpace(uilab.FormatViewStateBlock(snaps))
	if block == "" {
		return ""
	}
	return block + "\n\n"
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
		"在左侧拖动参数滑块或三维流形视角，点击任一数学公式、划选段落文字，或点击「追问当前参数」，即可在右侧拉起不打断阅读位置的悬浮 AI 追问卡。",
		"Drag sliders or rotate the 3D view on the left, click any formula or select text on the right, or click Ask With Current Params to spawn a non-disruptive floating AI follow-up card.",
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
