package appkit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/pbhost"
)

func newTestHost(t *testing.T) *pbhost.Host {
	t.Helper()
	h := pbhost.NewHost(t.TempDir())
	h.DisableSubprocess()
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestSemanticURIParsingAndConstruction(t *testing.T) {
	if u := AppURI("invoice-pilot"); u != "app://invoice-pilot" {
		t.Fatalf("AppURI = %q", u)
	}
	if id, ok := ParseAppURI("app://invoice-pilot"); !ok || id != "invoice-pilot" {
		t.Fatalf("ParseAppURI = %q, %v", id, ok)
	}

	su := SurfaceURI("invoice-pilot", "workbench", map[string]string{"tab": "pending", "page": "1"})
	if su != "surface:invoice-pilot:workbench?page=1&tab=pending" {
		t.Fatalf("SurfaceURI = %q", su)
	}
	appID, viewID, params, ok := ParseSurfaceURI(su)
	if !ok || appID != "invoice-pilot" || viewID != "workbench" || params["tab"] != "pending" || params["page"] != "1" {
		t.Fatalf("ParseSurfaceURI = %q %q %+v %v", appID, viewID, params, ok)
	}

	cu := ControlRecordURI("invoice-pilot", "quick-approve-btn", "rec_42")
	if cu != "surface:control:invoice-pilot:quick-approve-btn?record=rec_42" {
		t.Fatalf("ControlRecordURI = %q", cu)
	}
	cApp, cID, cParams, cok := ParseControlURI(cu)
	if !cok || cApp != "invoice-pilot" || cID != "quick-approve-btn" || cParams["record"] != "rec_42" {
		t.Fatalf("ParseControlURI = %q %q %+v %v", cApp, cID, cParams, cok)
	}
	// Control URIs must not collide with ParseSurfaceURI.
	if _, _, _, bad := ParseSurfaceURI(cu); bad {
		t.Fatalf("ParseSurfaceURI should reject surface:control:* URI")
	}

	au := ActionURI("invoice-pilot", "approve_next")
	if au != "action://invoice-pilot/approve_next" {
		t.Fatalf("ActionURI = %q", au)
	}
	if aApp, aAct, aok := ParseActionURI(au); !aok || aApp != "invoice-pilot" || aAct != "approve_next" {
		t.Fatalf("ParseActionURI = %q %q %v", aApp, aAct, aok)
	}
}

func TestStateBagIsolation(t *testing.T) {
	reg := NewStateBagRegistry()
	b1 := reg.ForInstance("frag-1")
	b2 := reg.ForInstance("frag-2")

	b1.SetString("draft", "hello from card 1")
	b1.SetInt("filter", 2)
	b2.SetString("draft", "hello from card 2")

	if got := b1.GetString("draft"); got != "hello from card 1" {
		t.Fatalf("b1 draft = %q", got)
	}
	if got := b2.GetString("draft"); got != "hello from card 2" {
		t.Fatalf("b2 draft = %q", got)
	}
	if b2.GetInt("filter") != 0 {
		t.Fatalf("expected b2 filter isolated at 0")
	}
	reg.Release("frag-1")
	if reg.Count() != 1 {
		t.Fatalf("expected 1 remaining bag after Release, got %d", reg.Count())
	}
}

func TestNamespacedStorageKVTransactionsAndSubscriptions(t *testing.T) {
	ctx := context.Background()
	pb := newTestHost(t)
	c := NewContainer(pb)
	defer c.Close()

	err := c.RegisterApp(AppDescriptor{
		ID:   "invoice-pilot",
		Name: "票据管家",
		Seed: "moss",
		Collections: []pbhost.CollectionSpec{{
			Name: "invoices",
			Fields: []pbhost.FieldSpec{
				{Name: "title", Type: "text", Required: true},
				{Name: "amount", Type: "number", Required: true},
				{Name: "approved", Type: "bool", Default: false},
			},
		}},
		Controls: []ControlSpec{{
			ID:             "quick-approve-btn",
			Kind:           "button",
			Label:          "一键批下一张",
			BindCountQuery: "invoices?approved=false",
			Detachable:     true,
		}},
	})
	if err != nil {
		t.Fatalf("RegisterApp: %v", err)
	}

	st := c.Storage("invoice-pilot")
	if got := st.CollectionName("invoices"); got != "invoice_pilot__invoices" {
		t.Fatalf("CollectionName = %q, want invoice_pilot__invoices", got)
	}
	if got := st.KVTableName(); got != "invoice_pilot__kv" {
		t.Fatalf("KVTableName = %q, want invoice_pilot__kv", got)
	}

	var mu sync.Mutex
	var events []string
	unsub := st.OnStateChanged(func(localTarget string) {
		mu.Lock()
		events = append(events, localTarget)
		mu.Unlock()
	})
	defer unsub()

	// 1. Atomic transaction commit writes both collection records and KV entries.
	err = st.WithTx(ctx, func(tx *AppTx) error {
		if _, err := tx.Create(ctx, "invoices", map[string]any{"title": "Cloud GPU", "amount": 1200, "approved": false}); err != nil {
			return err
		}
		if _, err := tx.Create(ctx, "invoices", map[string]any{"title": "Domain", "amount": 80, "approved": true}); err != nil {
			return err
		}
		return tx.KVSetValue(ctx, "last_batch", "2026-12")
	})
	if err != nil {
		t.Fatalf("WithTx commit: %v", err)
	}

	// 2. Failing transaction rolls back both record and KV mutations and fires zero events.
	mu.Lock()
	beforeEvents := len(events)
	mu.Unlock()
	boom := errors.New("simulated failure")
	err = st.WithTx(ctx, func(tx *AppTx) error {
		_, _ = tx.Create(ctx, "invoices", map[string]any{"title": "RolledBack", "amount": 9999, "approved": false})
		_ = tx.KVSetValue(ctx, "last_batch", "corrupted")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected rollback error, got %v", err)
	}
	if cnt, _ := st.Count(ctx, "invoices"); cnt != 2 {
		t.Fatalf("expected 2 invoices after rollback, got %d", cnt)
	}
	var batch string
	if ok, err := st.KVGetValue(ctx, "last_batch", &batch); err != nil || !ok || batch != "2026-12" {
		t.Fatalf("KV value after rollback = %q (ok=%v err=%v), want 2026-12", batch, ok, err)
	}
	mu.Lock()
	afterEvents := len(events)
	mu.Unlock()
	if afterEvents != beforeEvents {
		t.Fatalf("expected 0 notifications on rolled-back tx, got %d -> %d", beforeEvents, afterEvents)
	}

	// 3. ControlSnapshot evaluates BindCountQuery ("invoices?approved=false") -> 1.
	snap, err := c.InspectControl(ctx, "surface:control:invoice-pilot:quick-approve-btn")
	if err != nil {
		t.Fatalf("InspectControl: %v", err)
	}
	if snap.Value != 1 {
		t.Fatalf("expected BindCountQuery value=1, got %#v", snap.Value)
	}

	// 4. Legacy kv.json migration imports cleanly once.
	legacyKV := filepath.Join(t.TempDir(), "kv.json")
	_ = os.WriteFile(legacyKV, []byte(`{"reviewer":"alice","quota":50}`), 0o600)
	n, err := st.MigrateLegacyKVFile(ctx, legacyKV)
	if err != nil || n != 2 {
		t.Fatalf("MigrateLegacyKVFile = %d, %v", n, err)
	}
	var reviewer string
	if ok, _ := st.KVGetValue(ctx, "reviewer", &reviewer); !ok || reviewer != "alice" {
		t.Fatalf("migrated reviewer = %q", reviewer)
	}
}

func TestActionBusFiveStagePipelineIsolationYieldAndUndo(t *testing.T) {
	ctx := context.Background()
	pb := newTestHost(t)
	c := NewContainer(pb)
	defer c.Close()

	activeSession := "sess-main"
	c.SetActiveSessionFunc(func() string { return activeSession })
	c.Bus().SetYieldTiming(15*time.Millisecond, 2*time.Second)

	var confirmAllow atomic.Bool
	confirmAllow.Store(false)
	c.SetConfirmFunc(func(_ context.Context, p ConfirmPrompt) (bool, error) {
		return confirmAllow.Load(), nil
	})

	var userActiveUntil atomic.Int64
	c.SetActivityChecker(UserActivityCheckFunc(func(appID, controlURI, actionURI string, now time.Time) bool {
		until := userActiveUntil.Load()
		return until > 0 && now.UnixNano() < until
	}))

	var mu sync.Mutex
	var fxEvents []AgentFXEvent
	var cardRefEvents []InlineCardRefEvent
	c.OnAgentFX(func(ev AgentFXEvent) {
		mu.Lock()
		fxEvents = append(fxEvents, ev)
		mu.Unlock()
	})
	c.OnInlineCardRef(func(ev InlineCardRefEvent) {
		mu.Lock()
		cardRefEvents = append(cardRefEvents, ev)
		mu.Unlock()
	})

	err := c.RegisterApp(AppDescriptor{
		ID:   "demo",
		Name: "Demo App",
		Seed: "teal",
		Actions: []ActionSpec{
			{
				Name:        "status",
				Description: "Read current counter",
				Risk:        RiskReadOnly,
				ExposeAgent: true,
				Handler: func(actx ActionContext, _ map[string]any) (ActionResult, error) {
					var cnt int
					_, _ = actx.Storage.KVGetValue(actx, "counter", &cnt)
					return ActionResult{OK: true, Data: map[string]any{"counter": cnt}}, nil
				},
			},
			{
				Name:        "increment",
				Description: "Increment counter with Undo",
				Risk:        RiskWrite,
				ExposeAgent: true,
				Handler: func(actx ActionContext, _ map[string]any) (ActionResult, error) {
					var prev int
					_, _ = actx.Storage.KVGetValue(actx, "counter", &prev)
					next := prev + 1
					if err := actx.Storage.KVSetValue(actx, "counter", next); err != nil {
						return ActionResult{}, err
					}
					st := actx.Storage
					return ActionResult{
						OK:      true,
						Summary: "incremented",
						Data:    map[string]any{"counter": next},
						Undo: func(uctx context.Context) error {
							return st.KVSetValue(uctx, "counter", prev)
						},
					}, nil
				},
			},
			{
				Name:        "purge",
				Description: "Reset counter (requires HITL confirm)",
				Risk:        RiskConfirm,
				ExposeAgent: true,
				Handler: func(actx ActionContext, _ map[string]any) (ActionResult, error) {
					if err := actx.Storage.KVSetValue(actx, "counter", 0); err != nil {
						return ActionResult{}, err
					}
					return ActionResult{OK: true, Summary: "purged"}, nil
				},
			},
		},
		Controls: []ControlSpec{{
			ID:         "inc-btn",
			Kind:       "button",
			Label:      "+1",
			Action:     "increment",
			BindKVKey:  "counter",
			Detachable: true,
		}},
	})
	if err != nil {
		t.Fatalf("RegisterApp: %v", err)
	}

	// Gate 1: BGWorker can read, but is strictly blocked from RiskWrite and RiskConfirm.
	bgCtx := WithInvocation(ctx, InvocationMeta{SessionID: "sess-main", IsBGWorker: true})
	if _, err := c.Bus().Dispatch(bgCtx, "action://demo/status", nil); err != nil {
		t.Fatalf("BGWorker read-only action should succeed: %v", err)
	}
	if _, err := c.Bus().Dispatch(bgCtx, "action://demo/increment", nil); !errors.Is(err, ErrBGWorkerReadOnly) {
		t.Fatalf("BGWorker write must fail with ErrBGWorkerReadOnly, got %v", err)
	}
	if _, err := c.Bus().Dispatch(bgCtx, "action://demo/purge", nil); !errors.Is(err, ErrBGWorkerReadOnly) {
		t.Fatalf("BGWorker confirm must fail with ErrBGWorkerReadOnly, got %v", err)
	}

	// Gate 3 & 5 (Non-active session): does NOT block on foreground yield and emits ZERO foreground FX!
	userActiveUntil.Store(time.Now().Add(5 * time.Second).UnixNano())
	bgSessCtx := WithInvocation(ctx, InvocationMeta{SessionID: "sess-side-2", Principal: "agent"})
	t0 := time.Now()
	resSide, err := c.Bus().Dispatch(bgSessCtx, "action://demo/increment", nil)
	if err != nil {
		t.Fatalf("side session increment: %v", err)
	}
	if resSide.Yielded || time.Since(t0) > 250*time.Millisecond {
		t.Fatalf("non-active session must NOT yield on foreground UI; yielded=%v elapsed=%v", resSide.Yielded, time.Since(t0))
	}
	mu.Lock()
	if len(fxEvents) != 0 || len(cardRefEvents) != 0 {
		t.Fatalf("non-active session must emit 0 AgentFX/CardRef events, got fx=%d ref=%d", len(fxEvents), len(cardRefEvents))
	}
	mu.Unlock()

	// Gate 3 & 5 (Active foreground session): yields while user is hovering/typing, then emits FX + CardRef!
	userActiveUntil.Store(time.Now().Add(90 * time.Millisecond).UnixNano())
	fgCtx := WithInvocation(ctx, InvocationMeta{SessionID: "sess-main", Principal: "agent"})
	resFG, err := c.Bus().Dispatch(fgCtx, "action://demo/increment", nil)
	if err != nil {
		t.Fatalf("foreground increment: %v", err)
	}
	if !resFG.Yielded || resFG.YieldDurationMs < 40 {
		t.Fatalf("expected foreground call to yield to user activity, got yielded=%v dur=%dms", resFG.Yielded, resFG.YieldDurationMs)
	}
	mu.Lock()
	if len(fxEvents) != 1 || fxEvents[0].ControlURI != "surface:control:demo:inc-btn" {
		t.Fatalf("expected 1 AgentFXEvent targeting inc-btn, got %+v", fxEvents)
	}
	if len(cardRefEvents) != 1 || cardRefEvents[0].SessionID != "sess-main" {
		t.Fatalf("expected 1 InlineCardRefEvent for sess-main, got %+v", cardRefEvents)
	}
	mu.Unlock()
	userActiveUntil.Store(0)

	// Gate 2: HITL Confirm gate rejects when denied, succeeds when approved.
	if _, err := c.Bus().Dispatch(fgCtx, "action://demo/purge", nil); !errors.Is(err, ErrConfirmRejected) {
		t.Fatalf("expected ErrConfirmRejected when denied, got %v", err)
	}
	// Counter should still be 2 (1 from side + 1 from fg).
	snap, _ := c.InspectControl(ctx, "surface:control:demo:inc-btn")
	if b, _ := json.Marshal(snap.Value); string(b) != "2" {
		t.Fatalf("counter before Undo = %s, want 2", string(b))
	}

	// Gate 5: Undo rolls back the most recent reversible operation (2 -> 1), then next Undo (1 -> 0).
	undone1, err := c.Bus().Undo(ctx, resFG.LedgerID)
	if err != nil || !undone1.Undone {
		t.Fatalf("Undo(resFG): %+v, %v", undone1, err)
	}
	snap, _ = c.InspectControl(ctx, "surface:control:demo:inc-btn")
	if b, _ := json.Marshal(snap.Value); string(b) != "1" {
		t.Fatalf("counter after first Undo = %s, want 1", string(b))
	}
	if _, err := c.Bus().Undo(ctx, ""); err != nil {
		t.Fatalf("Undo(latest): %v", err)
	}
	snap, _ = c.InspectControl(ctx, "surface:control:demo:inc-btn")
	if b, _ := json.Marshal(snap.Value); string(b) != "0" {
		t.Fatalf("counter after second Undo = %s, want 0", string(b))
	}

	// Confirm gate approval works cleanly.
	confirmAllow.Store(true)
	if _, err := c.Bus().Dispatch(fgCtx, "action://demo/purge", nil); err != nil {
		t.Fatalf("approved RiskConfirm should succeed: %v", err)
	}

	// Pinning persists across Container instances sharing the same pbhost.Host.
	pinnedSnap, err := c.PinControl(ctx, "surface:control:demo:inc-btn")
	if err != nil || !pinnedSnap.Pinned {
		t.Fatalf("PinControl: %+v, %v", pinnedSnap, err)
	}
	c2 := NewContainer(pb)
	defer c2.Close()
	if !c2.IsPinned("surface:control:demo:inc-btn") {
		t.Fatalf("expected pinned control persisted in SQLite across Container restart")
	}
	if err := c2.UnpinControl(ctx, "surface:control:demo:inc-btn"); err != nil || c2.IsPinned("surface:control:demo:inc-btn") {
		t.Fatalf("UnpinControl failed: %v", err)
	}
}
