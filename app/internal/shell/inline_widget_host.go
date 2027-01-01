package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/applog"
	"agentlite/internal/artifact"
	"agentlite/internal/artifact/preview"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/theme"
)

const (
	maxInlineWidgetPool       = 3
	inlineWidgetDefaultHeight = float32(256)
	inlineWidgetMinHeight     = float32(96)
	inlineWidgetMaxHeight     = float32(640)
	inlineWidgetSettleDelay   = 120 * time.Millisecond
	inlineWidgetOffscreenTTL  = 3500 * time.Millisecond
	inlineSnapshotMaxBytes    = 16 << 20 // 16 MiB PNG snapshot LRU budget
)

type widgetSurfaceMode int

const (
	widgetSurfaceSummary widgetSurfaceMode = iota
	widgetSurfaceBoardIM
	widgetSurfaceWorkbench
)

type inlineWidgetLogicalKey struct {
	SessionID  string
	DeliveryID string
	RevisionID string
}

type inlineWidgetHeightKey struct {
	SessionID   string
	DeliveryID  string
	RevisionID  string
	WidthBucket int
}

type inlineWidgetSnapshotEntry struct {
	key      inlineWidgetLogicalKey
	pngBytes []byte
	bitmap   *ui.Bitmap
}

type inlineWidgetInstance struct {
	key               inlineWidgetLogicalKey
	win               *mygo.Window
	title             string
	caption           string
	artifactID        string
	epoch              uint64
	lastSavedSeq       uint64
	modelJSON          []byte
	privJSON           []byte
	persistedModelJSON []byte
	persistedPrivJSON  []byte
	dirtySave          bool
	saveTimerCancel   func()
	offscreenCancel   func()
	server            *preview.PreviewServer
	view              *mygo.WebView
	baseURL           string
	dark              bool
	loadCount         int
	mountGen          uint64
	pullActive        bool
	creating          bool
	userActivated     bool
	inViewport        bool
	pointerDown       bool
	focused           bool
	expandedInPreview bool
	lastTouchedAt     time.Time
	offscreenSince    time.Time

	placeholderEl    ui.Element
	heightSig        *ui.Signal[float32]
	readySig         *ui.Signal[bool]
	evictedSig       *ui.Signal[bool]
	failedSig        *ui.Signal[bool]
	overflowSig      *ui.Signal[bool]
	ratchetLockedSig *ui.Signal[bool]
	stateRevSig      *ui.Signal[uint64]
	mountSig         *ui.Signal[uint64]
	winCloseOff      func()
}

type inlineWidgetViewportBinding struct {
	seq         uint64
	sv          ui.Element
	scrollState *ui.ScrollState
}

type inlineWidgetManager struct {
	mu               sync.Mutex
	instances        map[inlineWidgetLogicalKey]*inlineWidgetInstance
	heights          map[inlineWidgetHeightKey]float32
	snapshots        []inlineWidgetSnapshotEntry
	snapshotBytes    int
	prewarmedWindows map[*mygo.Window]bool
	activeViewport   inlineWidgetViewportBinding
	bindSeq          uint64
	lastScrollMoveAt time.Time
	settleCancel     func()
	followUpPending  bool
	creatingNow      bool
	probeSessionID   string
}

var (
	inlineWidgetMgrMu  sync.Mutex
	inlineWidgetMgrMap = map[*Shell]*inlineWidgetManager{}
)

func (s *Shell) inlineWidgets() *inlineWidgetManager {
	if s == nil {
		return nil
	}
	inlineWidgetMgrMu.Lock()
	defer inlineWidgetMgrMu.Unlock()
	m := inlineWidgetMgrMap[s]
	if m == nil {
		m = &inlineWidgetManager{
			instances:        map[inlineWidgetLogicalKey]*inlineWidgetInstance{},
			heights:          map[inlineWidgetHeightKey]float32{},
			prewarmedWindows: map[*mygo.Window]bool{},
		}
		inlineWidgetMgrMap[s] = m
	}
	return m
}

func (s *Shell) closeInlineWidgets() {
	if s == nil {
		return
	}
	s.evictAllInlineWidgets()
	inlineWidgetMgrMu.Lock()
	delete(inlineWidgetMgrMap, s)
	inlineWidgetMgrMu.Unlock()
}

// IsInlineHTMLWidgetsEnabled reports whether inline HTML widgets are enabled in Settings.
func (s *Shell) IsInlineHTMLWidgetsEnabled() bool {
	if s == nil {
		return false
	}
	ptr := s.settings.get().InlineHTMLWidgets
	return ptr == nil || *ptr
}

// IsInlineHTMLWidgetsCapableForSession reports to MCP send_widget whether the
// host can mount inline HTML widgets (GUI window available + feature switch enabled).
func (s *Shell) IsInlineHTMLWidgetsCapableForSession(_ string) bool {
	if s == nil || s.panel == nil || !mygo.WebViewAvailable() {
		return false
	}
	return s.IsInlineHTMLWidgetsEnabled()
}

// SetInlineHTMLWidgetsEnabled toggles inline HTML widgets live; disabling
// immediately destroys all active inline WebViews, revokes loopback servers,
// and falls back rendered chats cleanly to native summary cards.
func (s *Shell) SetInlineHTMLWidgetsEnabled(on bool) {
	if s == nil {
		return
	}
	val := on
	s.settings.update(func(x *Settings) {
		x.InlineHTMLWidgets = &val
	})
	if !on {
		s.evictAllInlineWidgets()
	}
	s.invalidate()
}

func (s *Shell) defaultWidgetSurfaceForActiveChat() widgetSurfaceMode {
	if s == nil || s.panel == nil || s.console.win == nil {
		return widgetSurfaceSummary
	}
	if s.isWorkbenchSessionActive() {
		return widgetSurfaceWorkbench
	}
	return widgetSurfaceBoardIM
}

func (s *Shell) countNonInlineOpenWebViews() int {
	if s == nil {
		return 0
	}
	count := 0
	if s.artifactUI != nil {
		for _, doc := range s.artifactUI.docs {
			if doc != nil && doc.host != nil && doc.host.web != nil && doc.host.web.view != nil && !doc.host.web.view.IsDestroyed() {
				count++
			}
		}
	}
	if bst := s.builderState(); bst != nil {
		bst.mu.Lock()
		for _, wv := range bst.webviews {
			if wv != nil && !wv.IsDestroyed() {
				count++
			}
		}
		bst.mu.Unlock()
	}
	if sst := s.studioState(); sst != nil {
		sst.mu.Lock()
		for _, wv := range sst.webviews {
			if wv != nil && !wv.IsDestroyed() {
				count++
			}
		}
		sst.mu.Unlock()
	}
	if ost := s.strictOfficeState(); ost != nil {
		ost.mu.Lock()
		for _, wv := range ost.webviews {
			if wv != nil && !wv.IsDestroyed() {
				count++
			}
		}
		ost.mu.Unlock()
	}
	return count
}

func (s *Shell) inlineWidgetPoolCap() int {
	other := s.countNonInlineOpenWebViews()
	avail := 4 - other
	if avail < 1 {
		avail = 1
	}
	if avail > maxInlineWidgetPool {
		avail = maxInlineWidgetPool
	}
	return avail
}

// prewarmInlineWidgetWindowIfNeeded pre-initializes Windows DirectComposition's
// webLayer (`SurfaceRenew`) while idle when an inline widget delivery arrives,
// preventing mid-scroll swapchain renewal flashes on Windows 11 (D4-4).
func (s *Shell) prewarmInlineWidgetWindowIfNeeded() {
	if runtime.GOOS != "windows" || s == nil || s.panel == nil || s.console.win == nil || !mygo.WebViewAvailable() || !s.IsInlineHTMLWidgetsEnabled() {
		return
	}
	mgr := s.inlineWidgets()
	if mgr == nil {
		return
	}
	win := s.console.win
	mgr.mu.Lock()
	if mgr.prewarmedWindows[win] {
		mgr.mu.Unlock()
		return
	}
	scrollingRecently := !mgr.lastScrollMoveAt.IsZero() && time.Since(mgr.lastScrollMoveAt) < 250*time.Millisecond
	if scrollingRecently {
		mgr.mu.Unlock()
		return
	}
	mgr.prewarmedWindows[win] = true
	mgr.mu.Unlock()

	wv, err := win.NewWebView(mygo.WebViewOptions{
		URL:               "about:blank",
		ScrollToContainer: true,
		Page:              mygo.PageOptions{Untrusted: true, Session: mygo.NewEphemeralSession()},
	})
	if err != nil || wv == nil {
		return
	}
	go func() {
		time.Sleep(180 * time.Millisecond)
		s.onMainNoInv(func() {
			if !wv.IsDestroyed() {
				wv.Destroy()
			}
		})
	}()
}

// bindInlineWidgetScrollViewport hooks zero-polling reactive viewport checks to
// the active Workbench or Board Chat ScrollView (`ScrollState.Y/MaxY` + `Size`).
func (s *Shell) bindInlineWidgetScrollViewport(sv ui.Element, st *ui.ScrollState) {
	if s == nil || st == nil || !sv.Valid() {
		return
	}
	mgr := s.inlineWidgets()
	if mgr == nil {
		return
	}
	mgr.mu.Lock()
	mgr.bindSeq++
	mySeq := mgr.bindSeq
	mgr.activeViewport = inlineWidgetViewportBinding{seq: mySeq, sv: sv, scrollState: st}
	mgr.mu.Unlock()

	svSize := sv.Size()
	c := ui.Current()
	type vpTick struct {
		y, maxY, h float32
	}
	scheduleEval := func(immediate bool) {
		mgr.mu.Lock()
		if mgr.activeViewport.seq != mySeq {
			mgr.mu.Unlock()
			return
		}
		if mgr.settleCancel != nil {
			mgr.settleCancel()
			mgr.settleCancel = nil
		}
		if !immediate {
			mgr.lastScrollMoveAt = time.Now()
		}
		delay := inlineWidgetSettleDelay
		if immediate || s.panel == nil {
			delay = 16 * time.Millisecond
			if s.panel == nil {
				delay = 1 * time.Millisecond
			}
		}
		mgr.settleCancel = c.After(delay, func() {
			mgr.mu.Lock()
			if mgr.activeViewport.seq == mySeq {
				mgr.settleCancel = nil
			}
			mgr.mu.Unlock()
			s.evaluateInlineWidgetViewport()
		})
		mgr.mu.Unlock()
	}

	first := true
	ui.Watch(func() vpTick {
		return vpTick{
			y:    st.Y(),
			maxY: st.MaxY(),
			h:    svSize.Get().Height,
		}
	}, func(_, _ vpTick) {
		if first {
			first = false
			scheduleEval(true)
			return
		}
		scheduleEval(false)
	})
	scheduleEval(true)
	ui.OnCleanup(func() {
		mgr.mu.Lock()
		if mgr.activeViewport.seq == mySeq {
			if mgr.settleCancel != nil {
				mgr.settleCancel()
				mgr.settleCancel = nil
			}
			mgr.activeViewport = inlineWidgetViewportBinding{}
		}
		mgr.mu.Unlock()
	})
}

func (s *Shell) scheduleNextInlineWidgetMountTick() {
	if s == nil || s.panel == nil {
		return
	}
	mgr := s.inlineWidgets()
	if mgr == nil {
		return
	}
	mgr.mu.Lock()
	if mgr.followUpPending {
		mgr.mu.Unlock()
		return
	}
	mgr.followUpPending = true
	mgr.mu.Unlock()
	time.AfterFunc(24*time.Millisecond, func() {
		mgr.mu.Lock()
		mgr.followUpPending = false
		mgr.mu.Unlock()
		s.onMainNoInv(func() {
			s.evaluateInlineWidgetViewport()
		})
	})
}

func (s *Shell) evaluateInlineWidgetViewport() {
	if s == nil {
		return
	}
	mgr := s.inlineWidgets()
	if mgr == nil {
		return
	}
	activeSess := normalizeSessID(s.activeSessID())
	mgr.mu.Lock()
	vp := mgr.activeViewport
	list := make([]*inlineWidgetInstance, 0, len(mgr.instances))
	for _, inst := range mgr.instances {
		if normalizeSessID(inst.key.SessionID) == activeSess {
			list = append(list, inst)
		}
	}
	mgr.mu.Unlock()

	if !vp.sv.Valid() {
		return
	}
	svRect := vp.sv.Bounds()
	if svRect.H <= 0 {
		return
	}
	overscan := svRect.H * 0.5
	bandTop := svRect.Y - overscan
	bandBot := svRect.Y + svRect.H + overscan

	var candidates []*inlineWidgetInstance
	for _, inst := range list {
		if !inst.placeholderEl.Valid() {
			continue
		}
		b := inst.placeholderEl.Bounds()
		if b.H <= 0 || b.W <= 0 {
			continue
		}
		intersects := (b.Y+b.H) >= bandTop && b.Y <= bandBot
		if intersects {
			inst.inViewport = true
			inst.offscreenSince = time.Time{}
			if inst.offscreenCancel != nil {
				inst.offscreenCancel()
				inst.offscreenCancel = nil
			}
			if inst.view != nil && !inst.view.IsDestroyed() {
				go func(p *mygo.Page) { _, _ = p.Eval(`window.__alSetVisibility && window.__alSetVisibility(true)`) }(inst.view.Page())
			} else if !inst.expandedInPreview && !inst.failedSig.Peek() && !inst.evictedSig.Peek() {
				candidates = append(candidates, inst)
			}
		} else {
			if inst.inViewport {
				inst.inViewport = false
				inst.offscreenSince = time.Now()
				if inst.view != nil && !inst.view.IsDestroyed() {
					go func(p *mygo.Page) { _, _ = p.Eval(`window.__alSetVisibility && window.__alSetVisibility(false)`) }(inst.view.Page())
					s.armInlineWidgetOffscreenTimer(inst)
				}
			}
		}
	}

	// Mount at most ONE cold candidate per settle tick to preserve 120Hz frame budget,
	// and automatically schedule a next-frame follow-up tick if more cold candidates remain.
	mountedIdx := -1
	for i, cand := range candidates {
		if s.mountInlineWidgetWebView(cand, false) {
			mountedIdx = i
			break
		}
	}
	if len(candidates) > 0 && (mountedIdx < 0 || mountedIdx+1 < len(candidates)) {
		// Only schedule another tick if we still have free pool capacity for an onscreen slot.
		mgr.mu.Lock()
		creatingNow := mgr.creatingNow
		activeCount := 0
		for _, inst := range mgr.instances {
			if (inst.view != nil && !inst.view.IsDestroyed()) || inst.creating {
				activeCount++
			}
		}
		mgr.mu.Unlock()
		if creatingNow || activeCount < s.inlineWidgetPoolCap() {
			s.scheduleNextInlineWidgetMountTick()
		}
	}
}

func (s *Shell) armInlineWidgetOffscreenTimer(inst *inlineWidgetInstance) {
	if s == nil || inst == nil || s.panel == nil {
		return
	}
	if inst.offscreenCancel != nil {
		inst.offscreenCancel()
		inst.offscreenCancel = nil
	}
	tm := time.AfterFunc(inlineWidgetOffscreenTTL, func() {
		s.onMain(func() {
			inst.offscreenCancel = nil
			if !inst.inViewport && !inst.focused && !inst.pointerDown && inst.view != nil && !inst.view.IsDestroyed() {
				s.evictInlineWidgetInstance(inst, true)
			}
		})
	})
	inst.offscreenCancel = func() {
		tm.Stop()
	}
}

// onConsoleHiddenInlineWidgets marks every mounted inline widget offscreen and
// starts its grace-period hard Destroy timer whenever the Console window is
// hidden, preventing hidden windows from retaining idle WebView processes.
func (s *Shell) onConsoleHiddenInlineWidgets() {
	if s == nil {
		return
	}
	mgr := s.inlineWidgets()
	if mgr == nil {
		return
	}
	mgr.mu.Lock()
	list := make([]*inlineWidgetInstance, 0, len(mgr.instances))
	for _, inst := range mgr.instances {
		list = append(list, inst)
	}
	mgr.mu.Unlock()
	now := time.Now()
	for _, inst := range list {
		inst.inViewport = false
		inst.focused = false
		inst.pointerDown = false
		if inst.offscreenSince.IsZero() {
			inst.offscreenSince = now
		}
		if inst.view != nil && !inst.view.IsDestroyed() {
			go func(p *mygo.Page) { _, _ = p.Eval(`window.__alSetVisibility && window.__alSetVisibility(false)`) }(inst.view.Page())
			s.armInlineWidgetOffscreenTimer(inst)
		}
	}
}

func widthBucketOf(w float32) int {
	if w <= 0 {
		return 640
	}
	return int(math.Round(float64(w)/64.0)) * 64
}

func (mgr *inlineWidgetManager) cachedHeight(key inlineWidgetLogicalKey, width float32) float32 {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	hk := inlineWidgetHeightKey{
		SessionID:   key.SessionID,
		DeliveryID:  key.DeliveryID,
		RevisionID:  key.RevisionID,
		WidthBucket: widthBucketOf(width),
	}
	if h, ok := mgr.heights[hk]; ok && h >= inlineWidgetMinHeight {
		return min(h, inlineWidgetMaxHeight)
	}
	return inlineWidgetDefaultHeight
}

func (mgr *inlineWidgetManager) recordHeight(key inlineWidgetLogicalKey, width, height float32) {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	mgr.heights[inlineWidgetHeightKey{
		SessionID:   key.SessionID,
		DeliveryID:  key.DeliveryID,
		RevisionID:  key.RevisionID,
		WidthBucket: widthBucketOf(width),
	}] = height
}

func (mgr *inlineWidgetManager) putSnapshot(key inlineWidgetLogicalKey, pngBytes []byte) {
	if len(pngBytes) == 0 || len(pngBytes) > 4<<20 {
		return
	}
	bm, err := ui.DecodeBitmap(pngBytes)
	if err != nil || bm == nil {
		return
	}
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	for i := range mgr.snapshots {
		if mgr.snapshots[i].key == key {
			mgr.snapshotBytes -= len(mgr.snapshots[i].pngBytes)
			mgr.snapshots = slices.Delete(mgr.snapshots, i, i+1)
			break
		}
	}
	mgr.snapshots = append(mgr.snapshots, inlineWidgetSnapshotEntry{key: key, pngBytes: pngBytes, bitmap: bm})
	mgr.snapshotBytes += len(pngBytes)
	for mgr.snapshotBytes > inlineSnapshotMaxBytes && len(mgr.snapshots) > 1 {
		mgr.snapshotBytes -= len(mgr.snapshots[0].pngBytes)
		mgr.snapshots = mgr.snapshots[1:]
	}
}

func (mgr *inlineWidgetManager) getSnapshot(key inlineWidgetLogicalKey) *ui.Bitmap {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	for i := len(mgr.snapshots) - 1; i >= 0; i-- {
		if mgr.snapshots[i].key == key {
			return mgr.snapshots[i].bitmap
		}
	}
	return nil
}

func (s *Shell) ensureInlineWidgetInstance(sessID string, p agent.MessagePart) *inlineWidgetInstance {
	mgr := s.inlineWidgets()
	if mgr == nil {
		return nil
	}
	did := p.DeliveryID
	if did == "" {
		did = p.ID
	}
	key := inlineWidgetLogicalKey{
		SessionID:  normalizeSessID(sessID),
		DeliveryID: did,
		RevisionID: p.RevisionID,
	}
	mgr.mu.Lock()
	inst := mgr.instances[key]
	if inst == nil {
		initH := inlineWidgetDefaultHeight
		if h, ok := mgr.heights[inlineWidgetHeightKey{SessionID: key.SessionID, DeliveryID: key.DeliveryID, RevisionID: key.RevisionID, WidthBucket: 640}]; ok && h >= inlineWidgetMinHeight {
			initH = min(h, inlineWidgetMaxHeight)
		}
		inst = &inlineWidgetInstance{
			key:              key,
			title:            p.Name,
			caption:          p.Caption,
			artifactID:       p.ArtifactID,
			epoch:            1,
			heightSig:        ui.NewSignal(initH),
			readySig:         ui.NewSignal(false),
			evictedSig:       ui.NewSignal(false),
			failedSig:        ui.NewSignal(false),
			overflowSig:      ui.NewSignal(false),
			ratchetLockedSig: ui.NewSignal(false),
			stateRevSig:      ui.NewSignal[uint64](0),
			mountSig:         ui.NewSignal[uint64](0),
			lastTouchedAt:    time.Now(),
		}
		// Hydrate initial persisted state from SQLite if present.
		if s.artifactSvc != nil && key.DeliveryID != "" && key.RevisionID != "" {
			if rec, err := s.artifactSvc.GetWidgetState(key.SessionID, key.DeliveryID, key.RevisionID); err == nil {
				inst.epoch = rec.Epoch + 1
				inst.modelJSON = rec.ModelContent
				inst.privJSON = rec.PrivateContent
				inst.persistedModelJSON = slices.Clone(rec.ModelContent)
				inst.persistedPrivJSON = slices.Clone(rec.PrivateContent)
			}
		}
		mgr.instances[key] = inst
	} else {
		if p.Name != "" {
			inst.title = p.Name
		}
		if p.Caption != "" {
			inst.caption = p.Caption
		}
		if p.ArtifactID != "" {
			inst.artifactID = p.ArtifactID
		}
	}
	mgr.mu.Unlock()
	return inst
}

func (s *Shell) flushInlineWidgetStateSync(inst *inlineWidgetInstance) {
	if s == nil || inst == nil || s.artifactSvc == nil {
		return
	}
	if inst.saveTimerCancel != nil {
		inst.saveTimerCancel()
		inst.saveTimerCancel = nil
	}
	if !inst.dirtySave || inst.lastSavedSeq == 0 {
		return
	}
	saved, err := s.artifactSvc.SaveWidgetState(artifact.WidgetStateRecord{
		SessionID:      inst.key.SessionID,
		DeliveryID:     inst.key.DeliveryID,
		RevisionID:     inst.key.RevisionID,
		Version:        1,
		Epoch:          inst.epoch,
		Seq:            inst.lastSavedSeq,
		ModelContent:   inst.modelJSON,
		PrivateContent: inst.privJSON,
	})
	if err != nil {
		applog.Warn("widget", "save_state_failed", "session", inst.key.SessionID, "delivery", inst.key.DeliveryID, "err", err)
		if errors.Is(err, artifact.ErrInvalid) || errors.Is(err, artifact.ErrTooLarge) {
			// Invalid/oversized payload will never succeed; revert in-memory snapshot to last confirmed persisted state.
			inst.dirtySave = false
			inst.modelJSON = slices.Clone(inst.persistedModelJSON)
			inst.privJSON = slices.Clone(inst.persistedPrivJSON)
		}
		return
	}
	inst.dirtySave = false
	if saved {
		inst.persistedModelJSON = slices.Clone(inst.modelJSON)
		inst.persistedPrivJSON = slices.Clone(inst.privJSON)
	}
}

func (s *Shell) scheduleInlineWidgetStateSave(inst *inlineWidgetInstance) {
	if s == nil || inst == nil || s.artifactSvc == nil {
		return
	}
	inst.dirtySave = true
	if s.panel == nil {
		s.flushInlineWidgetStateSync(inst)
		return
	}
	if inst.saveTimerCancel != nil {
		return
	}
	c := safeCurrentUIContext()
	if c == nil {
		s.flushInlineWidgetStateSync(inst)
		return
	}
	inst.saveTimerCancel = c.After(200*time.Millisecond, func() {
		inst.saveTimerCancel = nil
		s.flushInlineWidgetStateSync(inst)
	})
}

func (s *Shell) evictInlineWidgetInstance(inst *inlineWidgetInstance, markEvicted bool) {
	if s == nil || inst == nil {
		return
	}
	if inst.offscreenCancel != nil {
		inst.offscreenCancel()
		inst.offscreenCancel = nil
	}
	s.flushInlineWidgetStateSync(inst)
	if inst.winCloseOff != nil {
		inst.winCloseOff()
		inst.winCloseOff = nil
	}
	wv := inst.view
	srv := inst.server
	inst.view = nil
	inst.server = nil
	inst.baseURL = ""
	inst.pullActive = false
	inst.creating = false
	inst.mountGen++
	inst.readySig.Set(false)
	inst.mountSig.Set(inst.mountSig.Peek() + 1)
	if markEvicted {
		inst.evictedSig.Set(true)
	}
	mgr := s.inlineWidgets()
	if wv != nil && !wv.IsDestroyed() {
		if markEvicted && mgr != nil {
			// Best-effort async capture before Destroy; never blocks teardown on failure.
			key := inst.key
			go func(v *mygo.WebView) {
				pngBytes, err := v.CapturePage()
				s.onMainNoInv(func() {
					if err == nil && len(pngBytes) > 0 && mgr != nil {
						mgr.putSnapshot(key, pngBytes)
						inst.mountSig.Set(inst.mountSig.Peek() + 1)
					}
					if !v.IsDestroyed() {
						v.Destroy()
					}
				})
			}(wv)
		} else {
			wv.Destroy()
		}
	}
	if srv != nil {
		_ = srv.Close()
	}
}

func (s *Shell) evictAllInlineWidgets() {
	mgr := s.inlineWidgets()
	if mgr == nil {
		return
	}
	mgr.mu.Lock()
	all := make([]*inlineWidgetInstance, 0, len(mgr.instances))
	for _, inst := range mgr.instances {
		all = append(all, inst)
	}
	mgr.mu.Unlock()
	for _, inst := range all {
		s.evictInlineWidgetInstance(inst, false)
	}
}

// evictInlineWidgetsForDeliveries immediately destroys active instances and
// clears snapshots for rewound or hidden deliveries (RFC §3.2.6).
func (s *Shell) evictInlineWidgetsForSession(sessID string) {
	mgr := s.inlineWidgets()
	if mgr == nil {
		return
	}
	sid := normalizeSessID(sessID)
	mgr.mu.Lock()
	var targets []*inlineWidgetInstance
	for k, inst := range mgr.instances {
		if normalizeSessID(k.SessionID) == sid {
			targets = append(targets, inst)
			delete(mgr.instances, k)
		}
	}
	mgr.snapshots = slices.DeleteFunc(mgr.snapshots, func(e inlineWidgetSnapshotEntry) bool {
		if normalizeSessID(e.key.SessionID) == sid {
			mgr.snapshotBytes -= len(e.pngBytes)
			return true
		}
		return false
	})
	mgr.mu.Unlock()
	for _, inst := range targets {
		s.evictInlineWidgetInstance(inst, false)
	}
}

func (s *Shell) enforceInlineWidgetPoolBudget(exclude *inlineWidgetInstance, userClick bool) bool {
	mgr := s.inlineWidgets()
	if mgr == nil {
		return false
	}
	capLimit := s.inlineWidgetPoolCap()
	mgr.mu.Lock()
	var active []*inlineWidgetInstance
	for _, inst := range mgr.instances {
		if inst != exclude && (inst.view != nil && !inst.view.IsDestroyed() || inst.creating) {
			active = append(active, inst)
		}
	}
	mgr.mu.Unlock()

	for len(active) >= capLimit {
		// Pick best eviction victim: never evict focused or pointerDown instances.
		victimIdx := -1
		for i, cand := range active {
			if cand.focused || cand.pointerDown {
				continue
			}
			if victimIdx < 0 {
				victimIdx = i
				continue
			}
			best := active[victimIdx]
			// Prefer offscreen over onscreen.
			if !cand.inViewport && best.inViewport {
				victimIdx = i
				continue
			}
			if cand.inViewport == best.inViewport && cand.lastTouchedAt.Before(best.lastTouchedAt) {
				victimIdx = i
			}
		}
		if victimIdx < 0 {
			return false
		}
		victim := active[victimIdx]
		// If auto-mounting while scrolling and all slots are onscreen, let extra widgets stay click-to-activate!
		if !userClick && victim.inViewport {
			return false
		}
		s.evictInlineWidgetInstance(victim, true)
		active = slices.Delete(active, victimIdx, victimIdx+1)
	}
	return true
}

// loadVerifiedInlineWidgetHTML enforces §3.2.5: both DeliveryID and RevisionID
// must be present, verified via VisibleDelivery in the owning session, and
// pinned to the delivered RevisionID (never floating to head).
func (s *Shell) loadVerifiedInlineWidgetHTML(key inlineWidgetLogicalKey) ([]byte, artifact.DeliveryRecord, error) {
	if s == nil || s.artifactSvc == nil || key.SessionID == "" || key.DeliveryID == "" || key.RevisionID == "" {
		return nil, artifact.DeliveryRecord{}, artifact.ErrNotFound
	}
	rec, err := s.artifactSvc.VisibleDelivery(key.SessionID, key.DeliveryID, "")
	if err != nil {
		return nil, artifact.DeliveryRecord{}, err
	}
	if rec.Role == "user" || rec.Hidden || rec.ArtifactID == "" || rec.RevisionID == "" || rec.RevisionID != key.RevisionID {
		return nil, artifact.DeliveryRecord{}, artifact.ErrNotFound
	}
	if rec.Widget == nil || !strings.EqualFold(rec.Widget.Display, "inline") {
		return nil, artifact.DeliveryRecord{}, artifact.ErrNotFound
	}
	raw, err := s.artifactSvc.ReadContent(rec.ArtifactID, rec.RevisionID)
	if err != nil {
		return nil, artifact.DeliveryRecord{}, err
	}
	return raw, rec, nil
}

func (s *Shell) mountInlineWidgetWebView(inst *inlineWidgetInstance, userClick bool) bool {
	if s == nil || inst == nil || s.panel == nil || s.console.win == nil || !mygo.WebViewAvailable() || !s.IsInlineHTMLWidgetsEnabled() {
		return false
	}
	win := s.console.win
	if inst.view != nil && !inst.view.IsDestroyed() && inst.win == win {
		dark := theme.IsDark()
		if inst.dark != dark {
			inst.dark = dark
			bg := oabridge.StudioBackgroundForSkin(theme.Skin())
			inst.view.SetBackgroundColor(bg)
			go func(p *mygo.Page, d bool) {
				_, _ = p.Eval(fmt.Sprintf(`window.__alSetTheme && window.__alSetTheme(%t)`, d))
			}(inst.view.Page(), dark)
		}
		return true
	}
	if inst.creating {
		return false
	}
	mgr := s.inlineWidgets()
	if mgr == nil {
		return false
	}
	mgr.mu.Lock()
	if mgr.creatingNow && !userClick {
		mgr.mu.Unlock()
		return false
	}
	mgr.creatingNow = true
	mgr.mu.Unlock()
	releaseCreating := func() {
		mgr.mu.Lock()
		mgr.creatingNow = false
		mgr.mu.Unlock()
	}

	if !s.enforceInlineWidgetPoolBudget(inst, userClick) {
		releaseCreating()
		inst.evictedSig.Set(true)
		return false
	}

	inst.creating = true
	inst.evictedSig.Set(false)
	inst.failedSig.Set(false)
	inst.readySig.Set(false)
	inst.lastTouchedAt = time.Now()
	inst.mountGen++
	myGen := inst.mountGen

	// Refresh latest state from SQLite in case right-pane Expand updated it.
	if s.artifactSvc != nil {
		if stRec, err := s.artifactSvc.GetWidgetState(inst.key.SessionID, inst.key.DeliveryID, inst.key.RevisionID); err == nil {
			if stRec.Epoch >= inst.epoch {
				inst.epoch = stRec.Epoch + 1
				inst.lastSavedSeq = 0
			}
			inst.modelJSON = stRec.ModelContent
			inst.privJSON = stRec.PrivateContent
		}
	}

	go func() {
		rawHTML, _, err := s.loadVerifiedInlineWidgetHTML(inst.key)
		if err != nil {
			s.onMain(func() {
				releaseCreating()
				if inst.mountGen != myGen {
					return
				}
				inst.creating = false
				inst.failedSig.Set(true)
			})
			return
		}
		srv, err := preview.Start()
		if err != nil {
			s.onMain(func() {
				releaseCreating()
				if inst.mountGen != myGen {
					return
				}
				inst.creating = false
				inst.failedSig.Set(true)
			})
			return
		}
		dark := theme.IsDark()
		grantURL, err := srv.GrantInlineWidget(preview.InlineWidgetGrantOptions{
			Source:           string(rawHTML),
			Title:            inst.title,
			Dark:             dark,
			InitialModelJSON: inst.modelJSON,
			InitialPrivJSON:  inst.privJSON,
			Epoch:            inst.epoch,
		})
		if err != nil {
			_ = srv.Close()
			s.onMain(func() {
				releaseCreating()
				if inst.mountGen != myGen {
					return
				}
				inst.creating = false
				inst.failedSig.Set(true)
			})
			return
		}

		s.onMain(func() {
			defer releaseCreating()
			if inst.mountGen != myGen || s.panel == nil || s.console.win != win || !s.IsInlineHTMLWidgetsEnabled() {
				_ = srv.Close()
				inst.creating = false
				return
			}
			bg := oabridge.StudioBackgroundForSkin(theme.Skin())
			wv, werr := win.NewWebView(mygo.WebViewOptions{
				URL:               grantURL,
				BackgroundColor:   bg,
				ScrollToContainer: true,
				Page:              mygo.PageOptions{Untrusted: true, Session: mygo.NewEphemeralSession()},
			})
			if werr != nil || wv == nil {
				_ = srv.Close()
				inst.creating = false
				inst.failedSig.Set(true)
				return
			}
			wv.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
				if e.URL != grantURL && !strings.HasPrefix(e.URL, grantURL+"#") {
					e.PreventDefault()
				}
			})
			onFail := func() {
				s.onMainNoInv(func() {
					if inst.mountGen != myGen || inst.view != wv {
						return
					}
					s.evictInlineWidgetInstance(inst, false)
					inst.failedSig.Set(true)
				})
			}
			wv.Page().OnDidFailLoad(func(lerr *mygo.LoadError) {
				if lerr.URL == grantURL || lerr.URL == "" {
					onFail()
				}
			})
			wv.Page().OnRenderProcessGone(func(string) { onFail() })

			inst.win = win
			inst.server = srv
			inst.view = wv
			inst.baseURL = grantURL
			inst.dark = dark
			inst.creating = false
			inst.loadCount++
			inst.mountSig.Set(inst.mountSig.Peek() + 1)
			inst.winCloseOff = win.OnClosed(func() {
				if inst.view == wv {
					s.evictInlineWidgetInstance(inst, false)
				}
			})
			wv.Page().OnDidFinishLoad(func() {
				s.onMainNoInv(func() {
					if inst.mountGen != myGen || inst.view != wv {
						return
					}
					inst.pullActive = false
					s.watchInlineWidgetEvents(inst, myGen)
				})
			})
			if cur := wv.Page().URL(); !wv.Page().IsLoading() && (cur == grantURL || strings.HasPrefix(cur, grantURL+"#")) {
				s.watchInlineWidgetEvents(inst, myGen)
			}
			s.invalidate()
			s.scheduleNextInlineWidgetMountTick()
		})
	}()
	return true
}

type inlineWidgetHostEvent struct {
	Kind      string          `json:"kind"`
	Epoch     uint64          `json:"epoch"`
	Seq       uint64          `json:"seq"`
	Height    float32         `json:"height"`
	Prompt    string          `json:"prompt"`
	Message   string          `json:"message"`
	ModelJSON json.RawMessage `json:"modelContent"`
	PrivJSON  json.RawMessage `json:"privateContent"`
}

func (s *Shell) watchInlineWidgetEvents(inst *inlineWidgetInstance, gen uint64) {
	if s == nil || inst == nil || inst.mountGen != gen || inst.view == nil || inst.view.IsDestroyed() || inst.pullActive {
		return
	}
	inst.pullActive = true
	wv := inst.view
	go func() {
		events, err := mygo.EvalAs[[]inlineWidgetHostEvent](wv.Page(), `window.__alAwaitHostEvents()`)
		s.onMainNoInv(func() {
			if inst.mountGen != gen || inst.view != wv || wv.IsDestroyed() {
				return
			}
			inst.pullActive = false
			if err != nil {
				return
			}
			for _, ev := range events {
				if ev.Epoch != 0 && ev.Epoch != inst.epoch {
					continue
				}
				switch ev.Kind {
				case "ready":
					if ev.Height >= 24 {
						s.applyInlineWidgetHeight(inst, ev.Height, false)
					}
					inst.readySig.Set(true)
				case "resize":
					if ev.Height >= 24 {
						changed := s.applyInlineWidgetHeight(inst, ev.Height, true)
						if changed {
							go func(p *mygo.Page) {
								_, _ = p.Eval(`window.__alNotifyHostResize && window.__alNotifyHostResize()`)
							}(wv.Page())
						}
					}
				case "ratchet_lock":
					if ev.Height >= 24 {
						s.applyInlineWidgetHeight(inst, ev.Height, true)
					}
					inst.ratchetLockedSig.Set(true)
					inst.overflowSig.Set(true)
				case "state":
					if ev.Seq > inst.lastSavedSeq {
						inst.lastSavedSeq = ev.Seq
						inst.modelJSON = trimNullJSON(ev.ModelJSON)
						inst.privJSON = trimNullJSON(ev.PrivJSON)
						inst.stateRevSig.Set(inst.stateRevSig.Peek() + 1)
						s.scheduleInlineWidgetStateSave(inst)
					}
				case "prompt":
					if strings.TrimSpace(ev.Prompt) != "" {
						inst.lastTouchedAt = time.Now()
						s.handleInteractiveWidgetPrompt(inst.key.SessionID, inst.title, ev.Prompt, string(ev.ModelJSON))
					}
				}
			}
			s.watchInlineWidgetEvents(inst, gen)
		})
	}()
}

func trimNullJSON(raw json.RawMessage) []byte {
	t := strings.TrimSpace(string(raw))
	if t == "" || t == "null" {
		return nil
	}
	return []byte(t)
}

func (s *Shell) applyInlineWidgetHeight(inst *inlineWidgetInstance, rawH float32, compensateScroll bool) bool {
	if s == nil || inst == nil {
		return false
	}
	overflow := rawH > inlineWidgetMaxHeight
	clamped := max(inlineWidgetMinHeight, min(inlineWidgetMaxHeight, rawH))
	oldH := inst.heightSig.Peek()
	inst.overflowSig.Set(overflow || inst.ratchetLockedSig.Peek())
	if math.Abs(float64(clamped-oldH)) < 2.0 {
		return false
	}
	delta := clamped - oldH
	inst.heightSig.Set(clamped)

	width := float32(640)
	if inst.placeholderEl.Valid() {
		if b := inst.placeholderEl.Bounds(); b.W > 0 {
			width = b.W
		}
	}
	if mgr := s.inlineWidgets(); mgr != nil {
		mgr.recordHeight(inst.key, width, clamped)
		// Preserve reading anchor when a widget wholly above the viewport resizes (D4-8).
		if compensateScroll && !inst.pointerDown && inst.placeholderEl.Valid() && mgr.activeViewport.sv.Valid() && mgr.activeViewport.scrollState != nil {
			box := inst.placeholderEl.Bounds()
			svBox := mgr.activeViewport.sv.Bounds()
			st := mgr.activeViewport.scrollState
			distFromTail := st.MaxY() - st.Y()
			if (box.Y+oldH) <= (svBox.Y+4) && distFromTail > 24 {
				st.ScrollTo(st.X(), max(0, st.Y()+delta))
			}
		}
	}
	return true
}

// expandInlineWidget performs the single-writer (epoch, seq) handoff from the
// inline widget to the right-hand Preview pane (`ScrollToContainer: false`).
func (s *Shell) expandInlineWidget(sessID string, p agent.MessagePart, inst *inlineWidgetInstance) {
	if s == nil {
		return
	}
	done := func() {
		in := OpenArtifactIntent{
			SessionID:  sessID,
			DeliveryID: p.DeliveryID,
			ArtifactID: p.ArtifactID,
			RevisionID: p.RevisionID,
			Mode:       "preview",
			Origin:     "inline-widget",
		}
		if in.DeliveryID != "" {
			in.ArtifactID, in.RevisionID = "", ""
		}
		if err := s.artifacts().Open(in); err != nil {
			applog.Warn("widget", "expand_open_failed", "session", sessID, "delivery", p.DeliveryID, "err", err)
			if inst != nil {
				inst.expandedInPreview = false
				inst.evictedSig.Set(false)
				inst.epoch++
				inst.lastSavedSeq = 0
				s.evictInlineWidgetInstance(inst, false)
				s.mountInlineWidgetWebView(inst, true)
				s.invalidate()
			}
			return
		}
		if inst != nil {
			inst.expandedInPreview = true
			s.evictInlineWidgetInstance(inst, true)
		}
	}

	if inst == nil || inst.view == nil || inst.view.IsDestroyed() || s.panel == nil {
		if inst != nil {
			s.flushInlineWidgetStateSync(inst)
		}
		done()
		return
	}

	wv := inst.view
	var once sync.Once
	finish := func() {
		once.Do(func() {
			s.onMainNoInv(done)
		})
	}
	// 300ms timeout guard so a hung page never blocks native Expand!
	go func() {
		time.Sleep(300 * time.Millisecond)
		finish()
	}()
	go func() {
		snap, err := mygo.EvalAs[struct {
			Epoch     uint64          `json:"epoch"`
			Seq       uint64          `json:"seq"`
			ModelJSON json.RawMessage `json:"modelContent"`
			PrivJSON  json.RawMessage `json:"privateContent"`
		}](wv.Page(), `window.__alExportStateSnapshot ? window.__alExportStateSnapshot(true) : null`)
		s.onMainNoInv(func() {
			if err == nil && snap.Epoch == inst.epoch && snap.Seq > inst.lastSavedSeq {
				inst.lastSavedSeq = snap.Seq
				inst.modelJSON = trimNullJSON(snap.ModelJSON)
				inst.privJSON = trimNullJSON(snap.PrivJSON)
				inst.dirtySave = true
			}
			s.flushInlineWidgetStateSync(inst)
		})
		finish()
	}()
}

// notifyExpandedWidgetPreviewClosed hands write ownership back from the
// expanded right-pane Preview to the inline chat mount at epoch + 1.
func (s *Shell) notifyExpandedWidgetPreviewClosed(sessID, artifactID, revisionID string) {
	mgr := s.inlineWidgets()
	if mgr == nil {
		return
	}
	sid := normalizeSessID(sessID)
	changed := false
	mgr.mu.Lock()
	for _, inst := range mgr.instances {
		if inst.expandedInPreview && normalizeSessID(inst.key.SessionID) == sid &&
			(artifactID == "" || inst.artifactID == artifactID) &&
			(revisionID == "" || inst.key.RevisionID == revisionID) {
			inst.expandedInPreview = false
			inst.evictedSig.Set(false)
			inst.epoch++
			inst.lastSavedSeq = 0
			changed = true
		}
	}
	mgr.mu.Unlock()
	if changed {
		s.evaluateInlineWidgetViewport()
		s.invalidate()
	}
}

// resolveExpandedInlineWidgetGrant checks whether an artifactDocState opened in
// the right-hand Preview pane corresponds to a session inline widget delivery,
// returning its deliveryID, next single-writer epoch, and saved state JSON.
func (s *Shell) resolveExpandedInlineWidgetGrant(d *artifactDocState, x *artifactSnapshot) (deliveryID string, epoch uint64, modelJSON, privJSON []byte) {
	if s == nil || s.artifactSvc == nil || d == nil || x == nil || d.kind != "html" || d.session == "" || d.meta.ID == "" {
		return "", 0, nil, nil
	}
	list, err := s.artifactSvc.ListDeliveries(d.session)
	if err != nil {
		return "", 0, nil, nil
	}
	for i := len(list) - 1; i >= 0; i-- {
		rec := list[i]
		if rec.Role != "user" && !rec.Hidden && rec.ArtifactID == d.meta.ID &&
			(rec.RevisionID == x.rev.ID || x.rev.ID == "") &&
			rec.Widget != nil && strings.EqualFold(rec.Widget.Display, "inline") {
			deliveryID = rec.ID
			break
		}
	}
	if deliveryID == "" {
		return "", 0, nil, nil
	}
	epoch = 2
	if stRec, serr := s.artifactSvc.GetWidgetState(normalizeSessID(d.session), deliveryID, x.rev.ID); serr == nil {
		epoch = stRec.Epoch + 1
		modelJSON = stRec.ModelContent
		privJSON = stRec.PrivateContent
	}
	return deliveryID, epoch, modelJSON, privJSON
}

// watchExpandedInlineWidgetEvents pulls state & follow-up prompt events from an
// expanded inline widget inside the right-hand Preview pane (`ScrollToContainer: false`),
// persisting state under its assigned single-writer `w.inlineEpoch`.
func (s *Shell) watchExpandedInlineWidgetEvents(h *artifactHost, w *artifactWebView, targetSessID, widgetTitle string) {
	if s == nil || h == nil || w == nil || h.web != w || w.view == nil || w.view.IsDestroyed() || w.promptWatchActive || w.inlineDeliveryID == "" {
		return
	}
	w.promptWatchActive = true
	gen := w.loadGen
	sourceSnap := h.doc.current()
	wv := w.view
	go func() {
		events, err := mygo.EvalAs[[]inlineWidgetHostEvent](wv.Page(), `(typeof window.__alAwaitHostEvents === "function") ? window.__alAwaitHostEvents() : new Promise(function(){})`)
		s.onMainNoInv(func() {
			if h.web != w || w.loadGen != gen || h.doc == nil || h.doc.host != h || h.doc.current() != sourceSnap || w.view == nil || w.view.IsDestroyed() {
				return
			}
			w.promptWatchActive = false
			if err != nil {
				return
			}
			for _, ev := range events {
				if ev.Epoch != 0 && ev.Epoch != w.inlineEpoch {
					continue
				}
				switch ev.Kind {
				case "state":
					if ev.Seq > w.inlineLastSeq && s.artifactSvc != nil {
						w.inlineLastSeq = ev.Seq
						if _, serr := s.artifactSvc.SaveWidgetState(artifact.WidgetStateRecord{
							SessionID:      normalizeSessID(targetSessID),
							DeliveryID:     w.inlineDeliveryID,
							RevisionID:     w.inlineRevisionID,
							Version:        1,
							Epoch:          w.inlineEpoch,
							Seq:            ev.Seq,
							ModelContent:   trimNullJSON(ev.ModelJSON),
							PrivateContent: trimNullJSON(ev.PrivJSON),
						}); serr != nil {
							applog.Warn("widget", "expanded_save_state_failed", "session", targetSessID, "delivery", w.inlineDeliveryID, "err", serr)
						}
					}
				case "prompt":
					if strings.TrimSpace(ev.Prompt) != "" {
						s.handleInteractiveWidgetPrompt(targetSessID, widgetTitle, ev.Prompt, string(ev.ModelJSON))
					}
				}
			}
			s.watchExpandedInlineWidgetEvents(h, w, targetSessID, widgetTitle)
		})
	}()
}

// ==================== NATIVE RENDERING SURFACES ====================

func (s *Shell) renderInlineWidgetFenceBlock(sessID string, m *message, surface widgetSurfaceMode, b *markdown.CodeBlockView) {
	ui.Dynamic(func() {
		rawCode := b.Code()
		isOpen := b.Open()
		if m != nil {
			_ = m.partsSignal().Get()
		}
		plan := resolveTurnInlineWidgets(s.messagesForSession(sessID), m)
		res := resolveWidgetFenceAtSourceLine(plan, m, b.SourceLine(), rawCode, isOpen)

		switch res.Kind {
		case widgetFencePending:
			s.renderInlineWidgetSkeletonCard(res.Alias, s.tr("正在准备交互图表…", "Preparing interactive chart…"))
		case widgetFenceInvalid:
			s.renderInlineWidgetUnavailableCard(res.Alias)
		case widgetFenceDuplicate:
			s.renderInlineWidgetSummaryCard(sessID, res.Part, true)
		case widgetFencePrimary:
			streaming := !plan.TurnDone || (m != nil && !m.done)
			s.renderInlineWidgetPlacement(sessID, res.Part, surface, streaming)
		}
	})
}

func (s *Shell) renderInlineWidgetPlacement(sessID string, p agent.MessagePart, surface widgetSurfaceMode, streaming bool) {
	liveAllowed := (surface == widgetSurfaceWorkbench || surface == widgetSurfaceBoardIM) &&
		s.panel != nil && s.console.win != nil && mygo.WebViewAvailable() && s.IsInlineHTMLWidgetsEnabled()
	if !liveAllowed {
		s.renderInlineWidgetSummaryCard(sessID, p, false)
		return
	}
	if streaming {
		sub := strings.TrimSpace(p.Caption)
		if sub == "" {
			sub = s.tr("等待本轮回复定稿后激活交互…", "Interactive view mounts once reply settles…")
		}
		s.renderInlineWidgetSkeletonCard(p.Name, sub)
		return
	}
	s.renderLiveInlineWidgetBox(sessID, p)
}

func (s *Shell) renderInlineWidgetSkeletonCard(title, subtitle string) {
	lk := curLook()
	lbl := strings.TrimSpace(title)
	if lbl == "" {
		lbl = s.tr("交互图表", "Interactive Chart")
	}
	ui.Column().Style(
		style.Width(style.Fill), style.Height(184), style.Padding(14, 16), style.Gap(10),
		style.Radius(lk.ROuter), style.Background(theme.SurfaceLow),
		style.BorderWidth(1), style.BorderColor(lk.TileBorder),
		style.Justify(style.SpaceBetween),
	).Role(ui.RoleGroup).Label(lbl).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Icon(lucide.LayoutTemplate()).Style(style.FontSize(14), style.TextColor(theme.Ink3))
			ui.Text(lbl).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.Grow(1))
		})
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			ui.Box().Style(style.Width(style.Percent(72)), style.Height(10), style.Radius(5), style.Background(theme.SurfaceContainer))
			ui.Box().Style(style.Width(style.Percent(92)), style.Height(56), style.Radius(8), style.Background(theme.SurfaceContainer))
		})
		ui.Text(subtitle).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
	})
}

func (s *Shell) renderInlineWidgetUnavailableCard(alias string) {
	lk := curLook()
	msg := s.tr("该图表引用不可用或已被撤销", "Chart reference unavailable or revoked")
	if alias != "" {
		msg += " (" + alias + ")"
	}
	ui.Row().Style(
		style.Width(style.Fill), style.Padding(9, 12), style.Gap(8), style.Align(style.Center),
		style.Radius(lk.RInner), style.Background(theme.SurfaceLow),
		style.BorderWidth(1), style.BorderColor(lk.TileBorder),
	).Children(func() {
		ui.Icon(lucide.CircleAlert()).Style(style.FontSize(14), style.TextColor(theme.Ink3), style.NoShrink(true))
		ui.Text(msg).Style(style.FontSize(12), style.TextColor(theme.Ink3))
	})
}

// renderInlineWidgetSummaryCard is the single shared native fallback card used
// across Panel Floating Chat (~316 DIP), Lite, Project Lead Chat, Torn-out
// Session Cards, Side Tasks, duplicate references, and feature-off mode (D1-2).
func (s *Shell) renderInlineWidgetSummaryCard(sessID string, p agent.MessagePart, isDuplicateRef bool) {
	vis := s.classifyMessagePartVisual(p)
	title := strings.TrimSpace(p.Name)
	if title == "" {
		title = s.tr("交互图表", "Interactive Chart")
	}
	var subParts []string
	if isDuplicateRef {
		subParts = append(subParts, s.tr("已在上方展开 · 点击在预览查看", "Shown above · Click to open in Preview"))
	} else {
		subParts = append(subParts, s.tr("交互图表", "Interactive Chart"))
		if capTxt := strings.TrimSpace(p.Caption); capTxt != "" {
			subParts = append(subParts, capTxt)
		}
	}
	if s.artifactSvc != nil && p.DeliveryID != "" && p.RevisionID != "" {
		if stRec, err := s.artifactSvc.GetWidgetState(normalizeSessID(sessID), p.DeliveryID, p.RevisionID); err == nil && (len(stRec.ModelContent) > 0 || len(stRec.PrivateContent) > 0) {
			subParts = append(subParts, s.tr("已保存筛选", "Saved filters"))
		}
	}
	subtitle := strings.Join(subParts, " · ")

	ui.Row().Role(ui.RoleButton).Label(title).Focusable().Style(
		style.Width(style.Fill), style.MaxWidth(420), style.Padding(10, 13), style.Gap(11),
		style.Align(style.Center), style.Radius(14),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(vis.border),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).Children(func() {
		ui.Box().Style(
			style.Width(34), style.Height(34), style.Radius(9),
			style.Background(vis.bg), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		).Children(func() {
			ui.Icon(vis.icon).Style(style.FontSize(16), style.TextColor(vis.fg))
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true)).TooltipTruncated()
			ui.Text(subtitle).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true)).TooltipTruncated()
		})
		ui.Row().Style(
			style.Padding(4, 10), style.Radius(999), style.Gap(4), style.Align(style.Center),
			style.Background(theme.SecContainer), style.NoShrink(true),
		).Children(func() {
			ui.Text(s.tr("打开", "Open")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.OnSecContainer))
			ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(12), style.TextColor(theme.OnSecContainer))
		})
	}).OnClick(func() {
		s.expandInlineWidget(sessID, p, nil)
	})
}

func (s *Shell) renderLiveInlineWidgetBox(sessID string, p agent.MessagePart) {
	inst := s.ensureInlineWidgetInstance(sessID, p)
	if inst == nil {
		s.renderInlineWidgetSummaryCard(sessID, p, false)
		return
	}
	lk := curLook()
	title := strings.TrimSpace(inst.title)
	if title == "" {
		title = s.tr("交互图表", "Interactive Chart")
	}

	outer := ui.Column().Key("alw-card-"+inst.key.DeliveryID).Style(
		style.Width(style.Fill), style.Radius(lk.ROuter), style.Overflow(style.Clip),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
	).Role(ui.RoleGroup).Label(title)
	inst.placeholderEl = outer

	// Trigger initial viewport check once mounted so already-visible charts mount promptly without waiting for a scroll gesture.
	c := ui.Current()
	cancelBoot := c.After(16*time.Millisecond, func() {
		s.evaluateInlineWidgetViewport()
	})
	ui.OnCleanup(func() {
		if cancelBoot != nil {
			cancelBoot()
		}
	})

	outer.OnPointer(func(e ui.PointerEvent) {
		switch e.Kind {
		case ui.PointerPress:
			inst.pointerDown = true
			inst.lastTouchedAt = time.Now()
		case ui.PointerRelease, ui.PointerCancel:
			inst.pointerDown = false
		}
	})

	outer.Children(func() {
		// Minimal quiet header: title + single native "展开" (Expand) button (D1: zero extra chrome).
		ui.Row().Key("alw-hd").Style(
			style.Width(style.Fill), style.MinHeight(34), style.Padding(4, 10, 4, 13), style.Gap(8),
			style.Align(style.Center), style.Background(theme.SurfaceLow),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(lk.Divider),
		).Children(func() {
			ui.Icon(lucide.LayoutTemplate()).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
			ui.Text(title).Style(
				style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			).TooltipTruncated()

			ui.Dynamic(func() {
				_ = inst.stateRevSig.Get()
				if len(inst.modelJSON) == 0 && len(inst.privJSON) == 0 {
					return
				}
				s.consoleGhostBtn("alw-reset", s.tr("重置", "Reset"), func() {
					inst.epoch++
					inst.lastSavedSeq = 1
					inst.modelJSON = nil
					inst.privJSON = nil
					inst.dirtySave = true
					s.flushInlineWidgetStateSync(inst)
					inst.stateRevSig.Set(inst.stateRevSig.Peek() + 1)
					s.evictInlineWidgetInstance(inst, false)
					s.mountInlineWidgetWebView(inst, true)
					s.invalidate()
				})
			})

			s.consoleQuietBtn("alw-expand", s.tr("展开 ↗", "Expand ↗"), func() {
				s.expandInlineWidget(sessID, p, inst)
			})
		})

		// Body stage: WebView hole + native opaque cover until first-frame `ready`, or evicted snapshot / failure fallback.
		ui.Dynamic(func() {
			_ = inst.mountSig.Get()
			h := inst.heightSig.Get()
			ready := inst.readySig.Get()
			evicted := inst.evictedSig.Get()
			failed := inst.failedSig.Get()

			if failed {
				ui.Column().Style(
					style.Width(style.Fill), style.Padding(18, 16), style.Gap(8),
					style.Align(style.Start), style.Background(theme.SurfaceLowest),
				).Children(func() {
					ui.Text(s.tr("内联图表加载失败，可重试或在右侧预览中打开。", "Inline chart failed to load. Retry or open in Preview.")).
						Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
					if capTxt := strings.TrimSpace(inst.caption); capTxt != "" {
						ui.Text(capTxt).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					}
					ui.Row().Style(style.Gap(8)).Children(func() {
						s.consoleTintedBtn("alw-retry", s.tr("重试", "Retry"), func() {
							inst.failedSig.Set(false)
							s.mountInlineWidgetWebView(inst, true)
							s.invalidate()
						})
						s.consoleQuietBtn("alw-open-fb", s.tr("在预览中打开", "Open in Preview"), func() {
							s.expandInlineWidget(sessID, p, nil)
						})
					})
				})
				return
			}

			if evicted || inst.expandedInPreview {
				bm := s.inlineWidgets().getSnapshot(inst.key)
				lbl := s.tr("点击激活交互", "Click to activate interaction")
				if inst.expandedInPreview {
					lbl = s.tr("已在右侧展开 · 点击切回此处", "Expanded in right pane · Click to resume inline")
				}
				ui.Box().Key("alw-snap").Role(ui.RoleButton).Label(title + " — " + lbl).Focusable().Style(
					style.Width(style.Fill), style.Height(h), style.Position(style.Relative),
					style.Cursor(style.CursorPointer), style.Background(theme.SurfaceLowest),
				).Children(func() {
					if bm != nil {
						ui.Image(bm).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill), style.Opacity(0.88))
					}
					ui.Row().Style(
						style.Position(style.Absolute), style.Bottom(12), style.Right(12),
						style.Padding(6, 12), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Background(theme.SurfaceHigh), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
						style.Shadow(theme.Elev1),
					).Children(func() {
						ui.Icon(lucide.Play()).Style(style.FontSize(12), style.TextColor(theme.Ink))
						ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					})
				}).OnClick(func() {
					inst.expandedInPreview = false
					inst.evictedSig.Set(false)
					s.mountInlineWidgetWebView(inst, true)
					s.invalidate()
				})
				return
			}

			// Ensure theme stays synchronized reactively on live dark/light switch without reloading the WebView.
			if inst.view != nil && !inst.view.IsDestroyed() {
				dark := theme.IsDark()
				if inst.dark != dark {
					inst.dark = dark
					inst.view.SetBackgroundColor(oabridge.StudioBackgroundForSkin(theme.Skin()))
					go func(pg *mygo.Page, d bool) {
						_, _ = pg.Eval(fmt.Sprintf(`window.__alSetTheme && window.__alSetTheme(%t)`, d))
					}(inst.view.Page(), dark)
				}
			}

			ui.Box().Key("alw-stage").Style(
				style.Width(style.Fill), style.Height(h), style.Position(style.Relative),
				style.Background(theme.SurfaceLowest),
			).Children(func() {
				if inst.view != nil && !inst.view.IsDestroyed() {
					wvEl := ui.WebView(inst.view).Key("alw-wv-" + inst.key.DeliveryID).Style(
						style.Width(style.Fill), style.Height(style.Fill),
					)
					wvEl.OnFocus(func(bool) {
						inst.focused = true
						inst.lastTouchedAt = time.Now()
					}).OnFocusLeave(func() {
						inst.focused = false
					})
				}
				// Opaque native cover painted ABOVE the WebView hole until first-frame `ready` arrives (prevents Windows WebView2 async blank holes).
				if !ready {
					ui.Column().Key("alw-cover").Style(
						style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
						style.Padding(16), style.Gap(10), style.Justify(style.Center),
						style.Background(theme.SurfaceLowest),
					).Children(func() {
						ui.Box().Style(style.Width(style.Percent(45)), style.Height(11), style.Radius(5), style.Background(theme.SurfaceContainer))
						ui.Box().Style(style.Width(style.Percent(88)), style.Height(max(40, h-88)), style.Radius(10), style.Background(theme.SurfaceLow))
					})
				}
			})
		})

		// Overflow / height-lock hint footer when content exceeds 640 DIP or triggered 3-step 100vh ratchet protection.
		ui.Show(inst.overflowSig, func() {
			ui.Row().Key("alw-ovf").Style(
				style.Width(style.Fill), style.Padding(5, 12), style.Gap(6), style.Align(style.Center),
				style.Background(theme.SurfaceLow), style.BorderWidth(1, 0, 0, 0), style.BorderColor(lk.Divider),
			).Children(func() {
				ui.Text(func() string {
					if inst.ratchetLockedSig.Get() {
						return s.tr("已自动锁定自适应高度", "Auto-locked dynamic height")
					}
					return s.tr("已限制内联高度 (640 DIP)", "Inline height capped (640 DIP)")
				}).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1))
				s.consoleGhostBtn("alw-ovf-exp", s.tr("展开完整视图 ↗", "Open full view ↗"), func() {
					s.expandInlineWidget(sessID, p, inst)
				})
			})
		})
	})
}
