package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/modules"
	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
	"agentlite/pkg/uikit"
)

func installTestV3Module(t *testing.T, s *Shell, modID string, ctrlCount int) {
	t.Helper()
	srcDir := t.TempDir()
	var ctrlsJSON string
	for i := 0; i < ctrlCount; i++ {
		if i > 0 {
			ctrlsJSON += ","
		}
		ctrlsJSON += fmt.Sprintf(`{
			"id": "btn-%d",
			"kind": "button",
			"label": "%s #%d",
			"bind_count_query": "invoices?approved=false",
			"action": "approve_next",
			"detachable": true,
			"compact_size": [200, 64]
		}`, i, modID, i)
	}
	manifest := fmt.Sprintf(`{
  "schema_version": 3,
  "id": %q,
  "name": "Module %s",
  "version": "1.0.0",
  "seed": "moss",
  "icon": "wallet",
  "collections": [
    {
      "name": "invoices",
      "fields": [
        { "name": "title", "type": "text" },
        { "name": "amount", "type": "number" },
        { "name": "approved", "type": "bool" }
      ]
    }
  ],
  "actions": [
    {
      "name": "approve_next",
      "description": "Approve next pending invoice",
      "handler": "storage",
      "risk": "write",
      "expose_to_agent": true
    }
  ],
  "controls": [%s],
  "pages": [
    {
      "id": "workbench",
      "title": "Invoice Workbench",
      "entry": "web/index.html",
      "board": true,
      "surface": { "enabled": true, "width": 640, "height": 540 }
    }
  ]
}`, modID, modID, ctrlsJSON)

	if err := os.WriteFile(filepath.Join(srcDir, "module.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "web"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "web", "index.html"), []byte("<!doctype html><html><body>Heavy WebView</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	modDir := s.modulesDir()
	st := modules.NewStateStore(modDir)
	inst := modules.NewInstaller(modDir, s.modulesDataRoot(), control.AppVersion, s.builtinModuleIDSet(), st)
	if _, err := inst.InstallFromDir(srcDir, modules.InstallOptions{SourceKind: modules.SourceLocalDir}); err != nil {
		t.Fatalf("InstallFromDir(%s): %v", modID, err)
	}
	s.moduleRegistry().ReloadFromDisk(modDir)
}

func TestPinDock16ControlsSingleWindowZeroFragmentQuotaAndMemoryBudget(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.setLanguage(LangEN)
	defer s.CloseModules()

	// 1. Fill all MaxFragments (12) normal desktop floating cards first!
	fragIDs := []string{
		"todo:list", "note:list", "reminder:list", "timer:list",
		"clip:history", "snippet:list", "today:brief", "builtin:catalog",
		"calendar:view", "calendar:gantt", "builtin:inbox", "builtin:ideas",
	}
	for _, id := range fragIDs {
		s.openFragment(id, nil, "user")
	}
	if len(s.frags.open) != MaxFragments {
		t.Fatalf("expected %d open fragments, got %d", MaxFragments, len(s.frags.open))
	}
	if stowed := s.autoStowedCount(); stowed != 0 {
		t.Fatalf("expected 0 auto-stowed fragments at MaxFragments=12, got %d", stowed)
	}

	// 2. Install two .almod v3 WebView modules declaring native detachable controls (10 controls total),
	// plus built-in timers (5 controls) & todos (4 controls) -> 19 available controls.
	installTestV3Module(t, s, "invoice-pilot", 5)
	installTestV3Module(t, s, "contract-guard", 5)

	// Seed an unapproved invoice in invoice-pilot so BindCountQuery ("invoices?approved=false") evaluates live.
	_, err := s.AppContainer().Storage("invoice-pilot").Create(context.Background(), "invoices", map[string]any{
		"title":    "Q4 Server Cluster",
		"amount":   4800,
		"approved": false,
	})
	if err != nil {
		t.Fatalf("seed invoice-pilot record: %v", err)
	}

	allCtrls, err := s.AppContainer().ListControls(context.Background(), "")
	if err != nil || len(allCtrls) < 16 {
		t.Fatalf("expected >= 16 addressable controls, got %d (err=%v)", len(allCtrls), err)
	}

	// Measure physical heap baseline before pinning 16 controls to Pin Dock.
	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	for i := 0; i < 16; i++ {
		snap, perr := s.PinControlToDock(allCtrls[i].URI)
		if perr != nil || !snap.Pinned {
			t.Fatalf("PinControlToDock(%s) failed: %v", allCtrls[i].URI, perr)
		}
	}

	// Render the single-window Pin Dock with all 16 live controls inside ui.NewTester.
	tt := ui.NewTester(s.PinDockView, 680, 480)
	settle(tt)

	runtime.GC()
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	var heapDelta int64
	if memAfter.HeapAlloc > memBefore.HeapAlloc {
		heapDelta = int64(memAfter.HeapAlloc - memBefore.HeapAlloc)
	}
	t.Logf("Pinned 16 controls in single Pin Dock: heapDelta=%d KB, frags=%d, autoStow=%d, pinDockWins=%d",
		heapDelta/1024, len(s.frags.open), s.autoStowedCount(), s.PinDockWindowCount())

	// Acceptance #2 assertions:
	// - Single OS window slot (1), 0 extra WebViews!
	if s.PinDockWindowCount() != 1 {
		t.Fatalf("PinDockWindowCount = %d, want 1", s.PinDockWindowCount())
	}
	if s.modWV != nil {
		t.Fatalf("pinning native .almod v3 micro-controls must spawn 0 WebView hosts")
	}
	// - Does NOT consume or evict any of the 12 MaxFragments desktop floating cards!
	if len(s.frags.open) != MaxFragments || s.autoStowedCount() != 0 {
		t.Fatalf("Pin Dock must not touch MaxFragments=12: open=%d autoStow=%d", len(s.frags.open), s.autoStowedCount())
	}
	// - Heap delta strictly < 5 MB!
	if heapDelta >= 5<<20 {
		t.Fatalf("Pin Dock heap delta %d B exceeded 5 MB budget", heapDelta)
	}

	// Clicking "Focus 25" directly on the Pin Dock triggers ActionBus -> starts a Focus timer!
	if err := tt.Click("Focus 25"); err != nil {
		t.Fatalf("click Focus 25 on Pin Dock: %v", err)
	}
	settle(tt)
	if len(e.data.Timers.Running()) != 1 {
		t.Fatalf("expected 1 running timer after clicking Pin Dock button, got %d", len(e.data.Timers.Running()))
	}

	// Clicking "Undo" directly on the Pin Dock header rolls back the timer!
	if err := tt.Click("Undo"); err != nil {
		t.Fatalf("click Undo on Pin Dock: %v", err)
	}
	settle(tt)
	if len(e.data.Timers.Running()) != 0 {
		t.Fatalf("expected 0 running timers after Pin Dock Undo, got %d", len(e.data.Timers.Running()))
	}

	// Clicking "Dock Focus 25" unpins the control and navigates Board directly to timer:list!
	if err := tt.Click("Dock Focus 25"); err != nil {
		t.Fatalf("click Dock Focus 25: %v", err)
	}
	if s.AppContainer().IsPinned("surface:control:timers:focus-25") {
		t.Fatalf("expected focus-25 unpinned after Dock back to Board")
	}
	if s.console.view != cViewBuiltinApp || s.console.activeBuiltinAppID != "timer:list" {
		t.Fatalf("expected Board navigated to timer:list, got view=%q app=%q", s.console.view, s.console.activeBuiltinAppID)
	}
}

func TestForegroundSessionFXIsolationYieldAndSynchronizedPinDockRipple(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.setLanguage(LangEN)
	defer s.CloseModules()
	defer theme.SetSkin(theme.SkinPaper)

	container := s.AppContainer()
	tracker := s.UIKitTracker()
	container.Bus().SetYieldTiming(15*time.Millisecond, 3*time.Second)

	// Open timer:list card AND pin focus-25 onto the desktop Pin Dock simultaneously.
	tf := s.openFragment("timer:list", nil, "user")
	if _, err := s.PinControlToDock("surface:control:timers:focus-25"); err != nil {
		t.Fatal(err)
	}

	cardTester := ui.NewTester(tf.view, fragW, fragH)
	dockTester := ui.NewTester(s.PinDockView, 420, 220)
	settle(cardTester)
	settle(dockTester)

	// Both HostFloatingCard (card) and HostPinDock (Pin Dock) must register rects for focus-25!
	snap, ok := tracker.Snapshot("surface:control:timers:focus-25")
	if !ok {
		t.Fatalf("focus-25 not tracked")
	}
	if snap.Bounds[uikit.HostFloatingCard].W <= 0 || snap.Bounds[uikit.HostPinDock].W <= 0 {
		t.Fatalf("expected focus-25 tracked on BOTH FloatingCard and PinDock, got %+v", snap.Bounds)
	}

	// 1. BGWorker write attempt is strictly blocked.
	bgWorkerCtx := appkit.WithInvocation(context.Background(), appkit.InvocationMeta{
		SessionID:  s.activeSessID(),
		IsBGWorker: true,
	})
	if _, err := container.Bus().Dispatch(bgWorkerCtx, "action://timers/start_focus", nil); !errors.Is(err, appkit.ErrBGWorkerReadOnly) {
		t.Fatalf("expected BGWorker write blocked, got %v", err)
	}

	// 2. Non-active session calling start_focus while user is hovering:
	//    - Must NOT block on foreground yield;
	//    - Must NOT trigger AgentFX ripple on Pin Dock or Card;
	//    - Must NOT inject an inlineCardRef into the foreground chat stream!
	tracker.SetHovered("surface:control:timers:focus-25", uikit.HostPinDock, true)
	beforeMsgs := len(s.chat.msgs)
	t0 := time.Now()
	otherSessCtx := appkit.WithInvocation(context.Background(), appkit.InvocationMeta{
		SessionID: "sess-non-active-tab",
		Principal: "agent",
	})
	resBgSess, err := container.Bus().Dispatch(otherSessCtx, "action://timers/start_focus", nil)
	if err != nil {
		t.Fatalf("non-active session dispatch failed: %v", err)
	}
	if resBgSess.Yielded || time.Since(t0) > 250*time.Millisecond {
		t.Fatalf("non-active session must not yield on foreground hover: yielded=%v dur=%v", resBgSess.Yielded, time.Since(t0))
	}
	if _, _, _, active := tracker.ActiveFX("surface:control:timers:focus-25", time.Now()); active {
		t.Fatalf("non-active session must NOT trigger foreground AgentFX ripple")
	}
	if len(s.chat.msgs) != beforeMsgs {
		t.Fatalf("non-active session must NOT inject inlineCardRef into foreground chat")
	}
	tracker.SetHovered("surface:control:timers:focus-25", uikit.HostPinDock, false)

	// 3. Active foreground session with user typing < 2s ago (~1.88s ago -> ~120ms remaining in 2s window):
	//    - MUST yield until the 2s typing cooldown expires;
	//    - MUST light up ActiveFX ripple on focus-25 (shared across Card & Pin Dock);
	//    - MUST record an inlineCardRef capsule in the active foreground chat stream!
	tracker.NotifyUserTypingAt("surface:control:timers:focus-25", time.Now().Add(-1880*time.Millisecond))
	fgCtx := appkit.WithInvocation(context.Background(), appkit.InvocationMeta{
		SessionID: s.activeSessID(),
		Principal: "agent",
	})
	resFG, err := container.Bus().Dispatch(fgCtx, "action://timers/start_focus", map[string]any{"label": "Deep Work"})
	if err != nil {
		t.Fatalf("foreground dispatch failed: %v", err)
	}
	if !resFG.Yielded {
		t.Fatalf("expected foreground Agent dispatch to yield during <2s user typing window")
	}
	if _, hl, seq, active := tracker.ActiveFX("surface:control:timers:focus-25", time.Now()); !active || seq == 0 || hl <= 0 {
		t.Fatalf("expected synchronized ActiveFX ripple on focus-25, got active=%v seq=%d hl=%v", active, seq, hl)
	}

	// Pump frames across skins (Paper -> Dark -> Glass) on both card and Pin Dock to verify clean rendering with zero crashes/afterimages.
	for _, sk := range []string{theme.SkinPaper, theme.SkinDark, theme.SkinGlass} {
		theme.SetSkin(sk)
		s.themeSig().Set(theme.Pieces())
		cardTester.Frame()
		dockTester.Frame()
	}

	hasCardRef := false
	for _, m := range s.chat.msgs {
		if m != nil && m.role == roleCard && m.cardRef != nil && m.cardRef.fragID == "timer:list" {
			hasCardRef = true
			break
		}
	}
	if !hasCardRef {
		t.Fatalf("expected active foreground session dispatch to emit timer:list inlineCardRef in chat")
	}

	// Confirm todos are also wired end-to-end with Undo.
	_, _, _ = e.data.Todos.Add(apps.NewTodo{Title: "Ship Issue #2"})
	resTodo, err := container.Bus().InvokeControl(fgCtx, "surface:control:todos:complete-next", nil)
	if err != nil || !resTodo.CanUndo {
		t.Fatalf("InvokeControl(todos:complete-next): res=%+v err=%v", resTodo, err)
	}
	if len(e.data.Todos.List(apps.FilterOpen)) != 0 {
		t.Fatalf("expected todo completed")
	}
	if _, err := container.Bus().Undo(context.Background(), resTodo.LedgerID); err != nil {
		t.Fatalf("Undo todo completion: %v", err)
	}
	if len(e.data.Todos.List(apps.FilterOpen)) != 1 {
		t.Fatalf("expected todo restored to open after Undo")
	}
}
