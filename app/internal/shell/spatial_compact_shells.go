package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/readex"
	"agentlite/internal/theme"
	"agentlite/internal/uilab"
)

// ==================== COMPACT 400x640 SHELLS & SUB-BLOCK TEAR-OUTS ====================
//
// This file holds what the compact (phone-app) card shells share, the
// Workbench's compact shell, and the Tier-2 dynamic surfaces (one micro-app,
// one Studio project, one artboard, one Lab, one Q&A thread).
//
// These helpers live in surface_host_state.go and are only called here:
// currentSurfaceFragment, currentSurfaceLiveWidth, isCompactCardViewport,
// cardLocalField, setCardLocalField, activeSurfaceWindow and
// activeSurfaceInstanceKey.

// spatialCompactMaxW is the live card width below which a card uses its phone shell.
const spatialCompactMaxW = 768

// ---------- render scope of a card ----------

// spatialScope remembers which card a view is being built for. The surface
// host is only set while a renderer runs: click handlers and nested ui.Dynamic
// re-runs happen after it was reset. They use the scope captured at render time.
type spatialScope struct {
	s       *Shell
	f       *fragment // nil on the Board
	compact bool
	alone   bool // the card is one block, without its owner's page
	seed    string
}

const spatialFieldPrefix = "spatial:"

func (s *Shell) captureSpatialScope() spatialScope {
	sc := spatialScope{s: s, seed: curLook().Identity.Name}
	if s.currentSurfaceHost() == HostFloatingCard {
		sc.f = s.currentSurfaceFragment()
		sc.compact = s.isCompactCardViewport()
	}
	return sc
}

// run rebuilds a nested reactive scope under the card's host, fragment and look.
func (sc spatialScope) run(fn func()) {
	if sc.f == nil {
		fn()
		return
	}
	sc.s.renderWithSurfaceFragment(HostFloatingCard, sc.seed, sc.f, fn)
}

// local returns the card's own value of key, if the card has set one.
func (sc spatialScope) local(key string) (string, bool) {
	if sc.f == nil || sc.f.fields == nil {
		return "", false
	}
	v, ok := sc.f.fields[spatialFieldPrefix+key]
	return v, ok
}

// get returns the card's value of key, or boardVal until the card sets one.
// An empty value counts as set (the user went back to the list).
func (sc spatialScope) get(key, boardVal string) string {
	if v, ok := sc.local(key); ok {
		return v
	}
	if sc.f != nil {
		return boardVal
	}
	return sc.s.cardLocalField(key, boardVal)
}

// set stores key on the captured card. It is safe in click handlers.
func (sc spatialScope) set(key, val string) {
	if sc.f == nil {
		sc.s.setCardLocalField(key, val, func(string) {})
		sc.s.invalidate()
		return
	}
	if sc.f.fields == nil {
		sc.f.fields = map[string]string{}
	}
	sc.f.fields[spatialFieldPrefix+key] = val
	sc.s.invalidate()
}

// scrollKey keeps a card's scroll offset apart from the Board's.
func (sc spatialScope) scrollKey(base string) string {
	if sc.f == nil {
		return base
	}
	return base + "@" + sc.f.inst
}

// ---------- shared compact chrome ----------

// peelOutSpatial tears surfaceID out as its own card and brings it forward.
func (s *Shell) peelOutSpatial(surfaceID string) {
	s.rememberSpatialID(surfaceID)
	f, err := s.TearOutSurface(surfaceID)
	if err != nil {
		s.toast(s.tr("无法弹出卡片：", "Could not pop out: ") + err.Error())
		return
	}
	if f != nil && f.win != nil {
		f.win.Show()
		f.win.Focus()
	}
}

// spatialPeelBtn is the ↗ button of a block. Unlike renderTearOutBtn it also
// shows inside a floating card, because the block is not the card itself.
func (s *Shell) spatialPeelBtn(key, surfaceID string) {
	iconBtn(key, s.tr("弹出为独立卡片", "Pop out as a card"), lucide.ArrowUpRight(), iconStyle{
		size: 26, iconPx: 13, fg: theme.Ink2, hover: theme.SurfaceHigh,
	}).Style(style.NoShrink(true)).OnClick(func() { s.peelOutSpatial(surfaceID) })
}

// compactItemHeader is the one-line header of a drilled-down item:
// "← back", the title, extra actions and the ↗ button.
func (s *Shell) compactItemHeader(key, backLabel, title string, onBack func(), extra func(), peelID string) {
	ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Height(38), style.Padding(0, 6), style.Gap(6),
		style.Align(style.Center), style.NoShrink(true), style.Background(theme.SurfaceLowest),
		style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
	).Children(func() {
		if onBack != nil {
			s.consoleGhostBtn(key+"-back", backLabel, onBack)
		}
		ui.Text(title).Style(
			style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
			style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		).TooltipTruncated()
		if extra != nil {
			extra()
		}
		if peelID != "" {
			s.spatialPeelBtn(key+"-peel", peelID)
		}
	})
}

// compactGalleryRow is one tappable item of a compact list.
func (s *Shell) compactGalleryRow(key string, icon *ui.SVG, title, meta, peelID string, onOpen func()) {
	accent := s.consoleAccent()
	ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Padding(10, 10), style.Radius(12), style.Gap(10),
		style.Align(style.Center), style.Background(theme.SurfaceLowest),
		style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(title).Children(func() {
		ui.Box().Style(
			style.Width(32), style.Height(32), style.Radius(9), style.NoShrink(true),
			style.Background(accent.Container), style.Align(style.Center), style.Justify(style.Center),
		).Children(func() {
			ui.Icon(icon).Style(style.FontSize(15), style.TextColor(accent.OnContainer))
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			if meta != "" {
				ui.Text(meta).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
		})
		if peelID != "" {
			s.spatialPeelBtn(key+"-peel", peelID)
		}
	}).OnClick(onOpen)
}

// ==================== TIER-2 DYNAMIC SURFACES ====================

const (
	spatialMicroApp    = "microapp"
	spatialStudio      = "studio"
	spatialArtboard    = "studio-artboard"
	spatialLab         = "readex-lab"
	spatialQA          = "readex-qa"
	spatialLoopInsight = "loop-insight"
)

// spatialTarget is what a dynamic surface ID points at.
type spatialTarget struct {
	kind  string
	owner string // artifact ID | Studio root | Readex workspace ID
	sub   string // artboard file | lab ID | Q&A card ID
	title string
	w, h  int
}

// Fragment IDs are lowercase, but artifact IDs, folders and artboard files
// are not. rawIDs keeps the spelling an ID was first opened with.
type spatialIDStore struct {
	rawIDs map[string]string
	missed map[string]time.Time // Studio refs a full scan did not find
}

var (
	spatialIDMu     sync.Mutex
	spatialIDStores = map[*Shell]*spatialIDStore{}
)

func (s *Shell) spatialIDs() *spatialIDStore { // spatialIDMu is held
	st := spatialIDStores[s]
	if st == nil {
		st = &spatialIDStore{rawIDs: map[string]string{}, missed: map[string]time.Time{}}
		spatialIDStores[s] = st
	}
	return st
}

func trimSurfacePrefix(id string) string {
	id = strings.TrimSpace(id)
	const p = "surface:"
	for len(id) >= len(p) && strings.EqualFold(id[:len(p)], p) {
		id = strings.TrimSpace(id[len(p):])
	}
	return id
}

func (s *Shell) rememberSpatialID(id string) {
	id = trimSurfacePrefix(id)
	norm := strings.ToLower(id)
	if id == norm {
		return
	}
	spatialIDMu.Lock()
	s.spatialIDs().rawIDs[norm] = id
	spatialIDMu.Unlock()
}

func (s *Shell) recallSpatialID(id string) string {
	id = trimSurfacePrefix(id)
	norm := strings.ToLower(id)
	if id != norm {
		return id
	}
	spatialIDMu.Lock()
	defer spatialIDMu.Unlock()
	if raw := s.spatialIDs().rawIDs[norm]; raw != "" {
		return raw
	}
	return id
}

// splitSpatialID splits "<kind>:<ref>" when kind is a dynamic surface.
func splitSpatialID(id string) (kind, ref string, ok bool) {
	kind, ref, ok = strings.Cut(id, ":")
	kind, ref = strings.ToLower(strings.TrimSpace(kind)), strings.TrimSpace(ref)
	if !ok || ref == "" {
		return "", "", false
	}
	switch kind {
	case spatialMicroApp, spatialStudio, spatialArtboard, spatialLab, spatialQA, spatialLoopInsight:
		return kind, ref, true
	}
	return "", "", false
}

// lookupSpatialDynamicSurface resolves microapp:, studio:, studio-artboard:,
// readex-lab: and readex-qa: IDs. LookupSurface calls it.
func (s *Shell) lookupSpatialDynamicSurface(normID, rawID string) (SurfaceSpec, bool) {
	if _, _, ok := splitSpatialID(normID); !ok {
		return SurfaceSpec{}, false
	}
	if strings.EqualFold(trimSurfacePrefix(rawID), normID) {
		s.rememberSpatialID(rawID)
	}
	t, ok := s.resolveSpatialTarget(normID)
	if !ok {
		return SurfaceSpec{}, false
	}
	// The spec names the owning module page, so ↙ docks there.
	spec := SurfaceSpec{
		ID: normID, Kind: SurfaceKindModule, Title: t.title, BoardView: cViewModulePage,
		DefaultW: t.w, DefaultH: t.h, Tone: "agent",
	}
	modID := artifactStudioModuleID
	spec.TargetParam = artifactStudioModuleID + "/" + artifactStudioPageID
	spec.Subtitle = "Artifacts Studio"
	switch t.kind {
	case spatialMicroApp:
		modID = artifactBuilderModuleID
		spec.TargetParam = artifactBuilderModuleID + "/" + artifactBuilderPageID
		spec.Subtitle = "Artifacts Builder"
	case spatialLab, spatialQA:
		modID = readexModuleID
		spec.TargetParam = readexModuleID + "/" + readexPageID
		spec.Subtitle = "Intelligent UI"
	case spatialLoopInsight:
		modID = loopsModuleID
		spec.TargetParam = loopsModuleID + "/" + loopsPageID
		spec.Subtitle = "Loops"
	}
	spec.Seed = theme.SeedIris
	if mod, found := s.moduleRegistry().Lookup(modID); found {
		spec.Seed = s.moduleSeed(mod)
	}
	return spec, true
}

func (s *Shell) resolveSpatialTarget(id string) (spatialTarget, bool) {
	kind, ref, ok := splitSpatialID(s.recallSpatialID(id))
	if !ok {
		return spatialTarget{}, false
	}
	t := spatialTarget{kind: kind}
	switch kind {
	case spatialMicroApp:
		srv := s.ArtifactBuilderServer()
		if srv == nil {
			return t, false
		}
		t.w, t.h = 480, 640
		for _, a := range srv.ListOpen() {
			if strings.EqualFold(a.ArtifactID, ref) {
				t.owner, t.title = a.ArtifactID, a.Title
				return t, true
			}
		}
		list, err := srv.ListArtifacts("", "", "")
		if err != nil {
			return t, false
		}
		for _, a := range list {
			if strings.EqualFold(a.ID, ref) {
				t.owner, t.title = a.ID, a.Title
				return t, true
			}
		}
		return t, false

	case spatialStudio:
		root, _, title, found := s.resolveStudioRef(ref)
		t.owner, t.title, t.w, t.h = root, title, 400, 640
		return t, found

	case spatialLoopInsight:
		if !s.isLoopsEnabled() {
			return t, false
		}
		if ins, ok := s.cachedLoopInsight(ref); ok {
			t.owner, t.title, t.w, t.h = ins.ID, ins.Title, 440, 620
			return t, true
		}
		svc := s.LoopsService()
		if svc == nil {
			return t, false
		}
		ins, err := svc.Store().GetInsight(ref)
		if err != nil {
			return t, false
		}
		t.owner, t.title, t.w, t.h = ins.ID, ins.Title, 440, 620
		return t, true

	case spatialArtboard:
		// A folder may contain "#"; the artboard file is after the last one.
		i := strings.LastIndex(ref, "#")
		if i <= 0 || i == len(ref)-1 {
			return t, false
		}
		root, typ, title, found := s.resolveStudioRef(ref[:i])
		if !found || typ != oabridge.TypeDesign {
			return t, false
		}
		board, found := findStudioArtboard(root, ref[i+1:])
		if !found {
			return t, false
		}
		t.owner, t.sub = root, board.file
		t.title = board.title
		if t.title == "" {
			t.title = title + " · " + board.file
		}
		t.w, t.h = artboardCardSize(board.w, board.h)
		return t, true

	default: // spatialLab, spatialQA
		wsRef, subRef, found := strings.Cut(ref, "#")
		svc := s.ReadexService()
		if !found || subRef == "" || svc == nil || !s.isReadexEnabled() {
			return t, false
		}
		list, err := svc.ListWorkspaces()
		if err != nil {
			return t, false
		}
		for _, ws := range list {
			if !strings.EqualFold(ws.ID, wsRef) {
				continue
			}
			t.owner = ws.ID
			if kind == spatialLab {
				tabs, _ := svc.ListLabTabs(ws.ID)
				for _, tb := range tabs {
					if strings.EqualFold(tb.ID, subRef) {
						t.sub, t.title, t.w, t.h = tb.ID, tb.Title, 480, 560
						return t, true
					}
				}
				return t, false
			}
			cards, _ := svc.ListCards(ws.ID)
			for _, c := range cards {
				if strings.EqualFold(c.ID, subRef) {
					t.sub, t.title, t.w, t.h = c.ID, c.Title, 400, 520
					return t, true
				}
			}
			return t, false
		}
		return t, false
	}
}

// resolveStudioRef finds a Studio project by its "art_…" ID or "<type>:<root>".
// It never creates a folder: a deleted project simply does not resolve.
func (s *Shell) resolveStudioRef(ref string) (root, typ, title string, ok bool) {
	if !s.isArtifactStudioEnabled() {
		return "", "", "", false
	}
	srv := s.ArtifactStudioServer()
	for _, o := range srv.ListOpen() {
		if strings.EqualFold(o.ID, ref) || strings.EqualFold(o.Type+":"+o.Root, ref) {
			if oabridge.DetectType(o.Root) == "" {
				return "", "", "", false
			}
			return o.Root, o.Type, o.Title, true
		}
	}
	refType, refRoot, hasRoot := strings.Cut(ref, ":")
	refType = strings.ToLower(refType)
	hasRoot = hasRoot && oabridge.IsStudioType(refType) && filepath.IsAbs(refRoot)
	direct := func() bool {
		if !hasRoot || oabridge.DetectType(refRoot) != refType {
			return false
		}
		root, typ = filepath.Clean(refRoot), refType
		title = oabridge.ReadIndexTitle(root, typ)
		return true
	}
	norm := strings.ToLower(ref)
	if ref != norm && direct() {
		return root, typ, title, true
	}

	// An all-lowercase path may have lost its spelling, so prefer a known
	// project. The scan reads folders: do not repeat a miss on every frame.
	spatialIDMu.Lock()
	missedAt := s.spatialIDs().missed[norm]
	spatialIDMu.Unlock()
	if time.Since(missedAt) > 3*time.Second {
		for _, g := range s.allStudioGalleryItems(srv) {
			if (hasRoot && strings.EqualFold(g.Type+":"+g.Root, ref)) || (!hasRoot && strings.EqualFold(persistedStudioID(g.Root), ref)) {
				return g.Root, g.Type, g.Title, true
			}
		}
	}
	if direct() {
		return root, typ, title, true
	}
	spatialIDMu.Lock()
	s.spatialIDs().missed[norm] = time.Now()
	spatialIDMu.Unlock()
	return "", "", "", false
}

// persistedStudioID reads the ID the Studio server stored in a project folder.
func persistedStudioID(root string) string {
	raw, err := os.ReadFile(filepath.Join(root, ".artifact.json"))
	if err != nil {
		return ""
	}
	var meta struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return ""
	}
	return meta.ID
}

type studioArtboard struct {
	file, title string
	w, h        float64
}

// findStudioArtboard finds file in project/canvas.json, whose boards are an
// object keyed by file, or a list.
func findStudioArtboard(root, file string) (studioArtboard, bool) {
	raw, err := os.ReadFile(filepath.Join(root, "project", "canvas.json"))
	if err != nil {
		return studioArtboard{}, false
	}
	var doc struct {
		Boards any `json:"boards"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return studioArtboard{}, false
	}
	clean := func(p string) string {
		return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(p), "./"), "project/")
	}
	want := clean(file)
	match := func(key string, v any) (studioArtboard, bool) {
		b := studioArtboard{file: clean(key)}
		if m, ok := v.(map[string]any); ok {
			for _, k := range []string{"file", "path", "src"} {
				if p, _ := m[k].(string); clean(p) != "" {
					b.file = clean(p)
					break
				}
			}
			b.title, _ = m["title"].(string)
			b.w, _ = m["w"].(float64)
			b.h, _ = m["h"].(float64)
		}
		return b, b.file != "" && (strings.EqualFold(b.file, want) || strings.EqualFold(clean(key), want))
	}
	switch boards := doc.Boards.(type) {
	case map[string]any:
		for k, v := range boards {
			if b, ok := match(k, v); ok {
				return b, true
			}
		}
	case []any:
		for _, v := range boards {
			key, _ := v.(string)
			if m, ok := v.(map[string]any); ok {
				key, _ = m["id"].(string)
			}
			if b, ok := match(key, v); ok {
				return b, true
			}
		}
	}
	return studioArtboard{}, false
}

// artboardCardSize fits a card to an artboard: a 360-wide phone, or a 760-wide desktop.
func artboardCardSize(w, h float64) (int, int) {
	const chrome = 64 // the card's own header and padding
	if w <= 0 || h <= 0 {
		return 760, 540
	}
	if h > w {
		return 360, min(700, max(480, int(360*h/w)+chrome))
	}
	return 760, min(640, max(380, int(760*h/w)+chrome))
}

// renderSpatialDynamicSurface draws a dynamic surface and reports whether spec
// is one. renderSurfaceBody calls it.
func (s *Shell) renderSpatialDynamicSurface(spec SurfaceSpec, host SurfaceHost, f *fragment) bool {
	kind, _, ok := splitSpatialID(spec.ID)
	if !ok {
		return false
	}
	// Rebuild when the width crosses the breakpoint, not on every resize step.
	compactMemo := ui.NewMemo(func() bool {
		return host == HostFloatingCard && s.trackSurfaceCardResize(f) < spatialCompactMaxW
	})
	lookDynamic(func() {
		_ = s.revSig().Get()
		_ = s.themeSig().Get()
		if kind == spatialLab || kind == spatialQA {
			_ = s.readexState().wsRevSig.Get()
		}
		if kind == spatialLoopInsight {
			_ = s.loopsState().revSig.Get()
		}
		compact := compactMemo.Get()
		s.renderWithSurfaceFragment(host, spec.Seed, f, func() {
			ui.Column().Key("spatial-"+spec.ID).Style(
				style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
			).Children(func() {
				t, found := s.resolveSpatialTarget(spec.ID)
				if !found {
					fine(s.tr("该内容已删除或暂不可用。", "This item was deleted or is unavailable."))
					return
				}
				rc := s.moduleSurfaceContext(host, f)
				slot := "spatial:" + rc.InstanceID
				switch t.kind {
				case spatialMicroApp:
					s.renderSpatialMicroApp(rc.Window, slot, t)
				case spatialStudio:
					s.renderSpatialStudio(rc.Window, slot, t, compact, "")
				case spatialArtboard:
					s.renderSpatialStudio(rc.Window, slot+":"+t.sub, t, compact, t.sub)
				case spatialLab:
					s.renderSpatialReadexLab(t)
				case spatialQA:
					s.renderSpatialReadexQA(t, f)
				case spatialLoopInsight:
					s.renderSpatialLoopInsightCard(t.owner)
				}
			})
		})
	})
	return true
}

func (s *Shell) renderSpatialMicroApp(win *mygo.Window, slot string, t spatialTarget) {
	srv := s.ArtifactBuilderServer()
	if srv == nil {
		return
	}
	res, ok := srv.GetOpen(t.owner)
	if !ok {
		opened, err := srv.Open(context.Background(), t.owner, "")
		if err != nil {
			fine(err.Error())
			return
		}
		res = opened
	}
	lanInfo, _ := srv.GetLANShare(res.ArtifactID)
	s.renderBuilderLiveView(win, slot, res, lanInfo)
}

func (s *Shell) renderSpatialStudio(win *mygo.Window, slot string, t spatialTarget, compact bool, artboard string) {
	res, err := s.ArtifactStudioServer().Open(oabridge.OpenRequest{Root: t.owner})
	if err != nil {
		fine(err.Error())
		return
	}
	s.renderStudioLiveView(win, slot, res, compact, artboard)
}

// renderSpatialReadexLab mounts the same LabInstance as the workspace, so
// sliders move in both windows.
func (s *Shell) renderSpatialReadexLab(t spatialTarget) {
	svc := s.ReadexService()
	ws, err := svc.GetWorkspace(t.owner)
	if err != nil {
		fine(err.Error())
		return
	}
	tabs, _ := svc.ListLabTabs(ws.ID)
	for _, tb := range tabs {
		if tb.ID != t.sub {
			continue
		}
		scrollKey := "spatial-lab:" + tb.ID
		ui.ScrollView().Key(scrollKey).TrackScroll(s.consoleScrollState(scrollKey)).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			s.renderReadexLabSurface(s.readexLabMount(ws, tb, func(snap uilab.LabStateSnapshot) {
				q := fmt.Sprintf(s.tr("按当前参数（%s）帮我推导并解释此时的物理与数学特征", "Explain the behavior at these parameters (%s)"), formatSnapshotSummary(snap))
				if id := s.spawnReadexParamCard(ws, tb, snap, q); id != "" {
					s.peelOutSpatial(spatialQA + ":" + ws.ID + "#" + id)
				}
			}))
		})
		return
	}
}

func (s *Shell) renderSpatialReadexQA(t spatialTarget, f *fragment) {
	svc := s.ReadexService()
	ws, err := svc.GetWorkspace(t.owner)
	if err != nil {
		fine(err.Error())
		return
	}
	tabs, _ := svc.ListLabTabs(ws.ID)
	cards, _ := svc.ListCards(ws.ID)
	for _, c := range cards {
		if c.ID == t.sub {
			s.renderReadexQAThread(ws, tabs, c, spatialScope{s: s, f: f, alone: true}, nil)
			return
		}
	}
}

// microAppSurfaceID and the others spell the dynamic surface IDs.
func microAppSurfaceID(res appbuilder.OpenAppResult) string {
	return spatialMicroApp + ":" + res.ArtifactID
}
func studioSurfaceID(res oabridge.OpenResult) string { return spatialStudio + ":" + res.ID }
func readexLabSurfaceID(ws readex.Workspace, tab readex.LabTab) string {
	return spatialLab + ":" + ws.ID + "#" + tab.ID
}
func readexQASurfaceID(ws readex.Workspace, card readex.FollowUpCard) string {
	return spatialQA + ":" + ws.ID + "#" + card.ID
}

// ==================== WORKBENCH: 4-TAB PHONE SHELL ====================

const (
	wbCompactChat    = "chat"
	wbCompactDiff    = "diff"
	wbCompactTerm    = "term"
	wbCompactPreview = "preview"
)

// renderCompactWorkbenchShell is the Workbench in a card narrower than 768px:
// a status bar, four tabs, and one full-width pane.
func (s *Shell) renderCompactWorkbenchShell(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	s.ensureConsoleState()
	sc := s.captureSpatialScope()
	tab := sc.get("wb.tab", wbCompactChat)
	picking := sc.get("wb.sessions", "") == "1"
	if picking || tab != wbCompactChat {
		// Diff, files and artifacts refresh with invalidateRight.
		_ = s.rightRevSig().Get()
	}
	cmds := 0
	for _, m := range s.chat.msgs {
		for _, st := range m.steps {
			if isCmdStep(st) {
				cmds++
			}
		}
	}
	count := func(label string, n int) string {
		if n == 0 {
			return label
		}
		return fmt.Sprintf("%s %d", label, n)
	}

	ui.Column().Key("wbc-root").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Gap(6), style.Background(theme.SurfaceLowest),
	).Children(func() {
		s.compactWorkbenchStatus(sc, tab, picking)
		sgTabStrip("wbc-tabs", []sgTab{
			{ID: wbCompactChat, Label: s.tr("对话", "Chat")},
			{ID: wbCompactDiff, Label: count(s.tr("改动", "Diff"), len(s.console.wbDiffCache))},
			{ID: wbCompactTerm, Label: count(s.tr("终端", "Shell"), cmds)},
			{ID: wbCompactPreview, Label: s.tr("预览", "Preview")},
		}, tab, true, func(id string) {
			if id == wbCompactDiff {
				s.refreshWorkbenchDiff()
			}
			sc.set("wb.sessions", "")
			sc.set("wb.tab", id)
		}).Style(style.NoShrink(true))

		pane := tab
		if picking {
			pane = "sessions"
		}
		ui.Column().Key("wbc-pane-"+pane).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip),
		).Children(func() {
			switch pane {
			case "sessions":
				s.compactWorkbenchSessions(sc)
			case wbCompactDiff:
				s.compactWorkbenchDiff(sc)
			case wbCompactTerm:
				s.compactWorkbenchTerminal(sc)
			case wbCompactPreview:
				s.compactWorkbenchPreview(sc)
			default:
				s.consoleWorkbenchCenter(inSig, focusSig)
			}
		})
	})
}

func (s *Shell) compactWorkbenchStatus(sc spatialScope, tab string, picking bool) {
	title := s.tr("工作台会话", "Workbench")
	if rec := s.activeSession(); rec != nil && strings.TrimSpace(rec.Title) != "" {
		title = rec.Title
	}
	ui.Row().Key("wbc-status").Style(
		style.Width(style.Fill), style.Height(34), style.Gap(8), style.Align(style.Center), style.NoShrink(true),
	).Children(func() {
		ui.Row().Key("wbc-session").Style(
			style.Grow(1), style.MinWidth(0), style.Height(30), style.Padding(0, 10), style.Gap(6),
			style.Radius(999), style.Align(style.Center), style.Background(theme.SurfaceLow),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("切换工作台会话", "Switch workbench session")).Children(func() {
			ui.Text(title).Style(
				style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			).TooltipTruncated()
			ui.Icon(lucide.ChevronDown()).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
		}).OnClick(func() {
			next := "1"
			if picking {
				next = ""
			}
			sc.set("wb.sessions", next)
		})
		busySig := s.streamBusySig()
		ui.Show(func() bool {
			_ = busySig.Get()
			return s.chat.running
		}, func() {
			ui.Row().Key("wbc-stop").Style(
				style.Height(28), style.Padding(0, 11), style.Gap(6), style.Radius(999),
				style.Align(style.Center), style.NoShrink(true), style.Background(theme.RunBg),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("停止", "Stop")).Children(func() {
				ui.Icon(iconStop).Style(style.FontSize(10), style.TextColor(theme.RunFg), style.NoShrink(true))
				ui.Text(s.tr("运行中 · 停止", "Running · Stop")).Style(
					style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.RunFg), style.SingleLine(true),
				)
			}).OnClick(func() { s.stopActiveTurn() })
		})
	})
	if s.pendingConfirm() {
		ui.Row().Key("wbc-approval").Style(
			style.Width(style.Fill), style.Padding(5, 6, 5, 12), style.Gap(8), style.Radius(10),
			style.Align(style.Center), style.NoShrink(true), style.Background(theme.WaitBg),
		).Children(func() {
			ui.Text(s.tr("有操作等待你确认", "An action needs your approval")).Style(
				style.FontSize(12), style.FontWeight(600), style.TextColor(theme.WaitFg),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			s.consoleGhostBtn("wbc-approval-go", s.tr("查看", "Review"), func() {
				ext := wbExt(s)
				ext.stickToBottom, ext.forceScroll = true, true
				sc.set("wb.sessions", "")
				sc.set("wb.tab", wbCompactChat)
			})
		})
	}
}

func (s *Shell) compactWorkbenchSessions(sc spatialScope) {
	active := s.activeSessID()
	scrollKey := sc.scrollKey("wbc-sessions")
	ui.ScrollView().Key("wbc-sessions").TrackScroll(s.consoleScrollState(scrollKey)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
			for _, rec := range s.workbenchSessions() {
				rec := rec
				title := strings.TrimSpace(rec.Title)
				if title == "" {
					title = s.tr("未命名会话", "Untitled session")
				}
				bg, fg := style.Transparent, theme.Ink
				if rec.ID == active {
					bg, fg = theme.SecContainer, theme.OnSecContainer
				}
				ui.Row().Key("wbc-sess-"+rec.ID).Style(
					style.Width(style.Fill), style.Padding(9, 12), style.Gap(8), style.Radius(10),
					style.Align(style.Center), style.Background(bg),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(title).Children(func() {
					ui.Text(title).Style(
						style.FontSize(13), style.FontWeight(500), style.TextColor(fg),
						style.Grow(1), style.MinWidth(0), style.SingleLine(true),
					)
					if ts := formatArtifactShortTime(rec.UpdatedAt); ts != "" {
						ui.Text(ts).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
					}
				}).OnClick(func() {
					sc.set("wb.sessions", "")
					sc.set("wb.diff", "")
					if rec.ID != active {
						s.switchSession(rec.ID)
					}
					s.invalidate()
				})
			}
		})
	})
}

// compactWorkbenchDiff lists the changed files; a tap opens one file's diff.
func (s *Shell) compactWorkbenchDiff(sc spatialScope) {
	path := sc.get("wb.diff", "")
	idx := -1
	for i := range s.console.wbDiffCache {
		if path != "" && s.console.wbDiffCache[i].path == path {
			idx = i
		}
	}
	if idx >= 0 {
		s.compactItemHeader("wbc-diff-hd", s.tr("← 文件列表", "← Files"), filepath.Base(path), func() {
			sc.set("wb.diff", "")
		}, nil, "")
		scrollKey := sc.scrollKey("wbc-diff:" + path)
		ui.ScrollView().Key("wbc-diff-file").TrackScroll(s.consoleScrollState(scrollKey)).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			s.consoleWbDiffFileBlock(idx)
		})
		return
	}

	add, del := s.workbenchDiffTotals()
	ui.Row().Key("wbc-diff-totals").Style(
		style.Width(style.Fill), style.Height(34), style.Gap(8), style.Align(style.Center), style.NoShrink(true),
	).Children(func() {
		ui.Text(s.tr("相对 HEAD 的变更", "Changes vs HEAD")).Style(
			style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		)
		compactDiffCounts(add, del)
		s.consoleGhostBtn("wbc-diff-refresh", s.tr("刷新", "Refresh"), func() {
			s.refreshWorkbenchDiff()
			s.invalidate()
		})
	})
	if len(s.console.wbDiffCache) == 0 {
		emptyState(s.tr("当前工作区暂无未提交的 Git 变更。", "No uncommitted Git changes in this workspace."))
		return
	}
	ui.ScrollView().Key("wbc-diff-list").TrackScroll(s.consoleScrollState(sc.scrollKey("wbc-diff-list"))).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	).Children(func() {
		s.consoleList("wbc-diff-rows", len(s.console.wbDiffCache), func(i int) {
			df := s.console.wbDiffCache[i]
			s.consoleRow(fmt.Sprintf("wbc-df-%d", i), func() {
				if i < len(s.console.wbDiffCache) {
					s.console.wbDiffCache[i].open = true
				}
				sc.set("wb.diff", df.path)
			}, func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(filepath.Base(df.path)).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					ui.Text(filepath.Dir(df.path)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				compactDiffCounts(df.add, df.del)
				ui.Icon(iconNext).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
			}).Role(ui.RoleButton).Label(df.path)
		})
	})
}

func compactDiffCounts(add, del int) {
	ui.Row().Style(style.Gap(5), style.NoShrink(true)).Children(func() {
		ui.Text(fmt.Sprintf("+%d", add)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.OkFg))
		ui.Text(fmt.Sprintf("-%d", del)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.TomatoD))
	})
}

func (s *Shell) compactWorkbenchTerminal(sc spatialScope) {
	// The terminal drawer takes a fixed height: the card minus its header and
	// padding, the status bar and the tabs.
	h := 640
	if sc.f != nil {
		_, h = sc.f.LiveSize()
	}
	h -= 176
	if s.pendingConfirm() {
		h -= 44
	}
	s.consolePTYTerminalDrawer(float32(max(220, h)), s.consoleWbTraceLogsView)
}

// compactPreviewKey names what the preview pane shows, "" for nothing. The
// order is the one consoleWbPreviewSurface uses.
func (s *Shell) compactPreviewKey() string {
	if res, _, ok := s.activeBuilderAppForWorkbench(); ok {
		return "app:" + res.ArtifactID
	}
	if res, _, ok := s.activeStrictOfficeForWorkbench(); ok {
		return "office:" + res.ViewURL
	}
	if res, _, ok := s.activeStudioArtifactForWorkbench(); ok {
		return "studio:" + res.Root
	}
	if h := s.artifacts().board; h != nil && h.doc != nil && h.doc.session == s.activeSessID() {
		return "doc:" + h.doc.meta.ID
	}
	return ""
}

// compactWorkbenchPreview shows the live artifact, or the session's outputs.
// The list stays open only for the artifact it was opened over, so choosing
// another one returns to the preview.
func (s *Shell) compactWorkbenchPreview(sc spatialScope) {
	key := s.compactPreviewKey()
	list := key == "" || sc.get("wb.outputs", "") == key
	if key != "" {
		ui.Row().Key("wbc-pv-bar").Style(style.Width(style.Fill), style.Padding(0, 0, 6, 0), style.NoShrink(true)).Children(func() {
			label, next := s.tr("全部成果", "All outputs"), key
			if list {
				label, next = s.tr("← 返回预览", "← Preview"), ""
			}
			s.consoleGhostBtn("wbc-pv-toggle", label, func() { sc.set("wb.outputs", next) })
		})
	}
	if !list {
		ui.Column().Key("wbc-pv-live").Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() { s.consoleWbPreviewSurface() })
		return
	}
	ui.ScrollView().Key("wbc-pv-list").TrackScroll(s.consoleScrollState(sc.scrollKey("wbc-pv-list"))).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	).Children(func() { s.consoleWbOutputsSurface() })
}
