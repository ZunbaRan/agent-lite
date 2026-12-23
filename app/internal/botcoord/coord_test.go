package botcoord

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func openTestCoord(t *testing.T, resolver AddressResolver) *Coordinator {
	t.Helper()
	dir := t.TempDir()
	c, err := Open(Config{
		DBPath:               filepath.Join(dir, "bots_coord.sqlite"),
		HandoffDir:           filepath.Join(dir, "handoff-results"),
		MaxInlineResultBytes: 256,
		StagnationThreshold:  3,
		AddressResolver:      resolver,
	})
	if err != nil {
		t.Fatalf("Open coordinator: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestTriggersImmutableRoutingAndSingleSettlement(t *testing.T) {
	c := openTestCoord(t, nil)

	res, err := c.DispatchCall(DispatchRequest{
		CallerBotID:  "main",
		CalleeBotID:  "bot-a",
		Goal:         "Audit auth handler",
		SpawnTask:    true,
		BlockingWait: true,
	})
	if err != nil {
		t.Fatalf("DispatchCall: %v", err)
	}

	// 1. trg_calls_immutable_routing MUST reject mutating return_address or callee_bot_id.
	if _, err := c.DB().Exec(`UPDATE calls SET return_address = 'foreground:hijack' WHERE call_id = ?`, res.CallID); err == nil {
		t.Fatal("expected trg_calls_immutable_routing to ABORT return_address mutation")
	}
	if _, err := c.DB().Exec(`UPDATE calls SET callee_bot_id = 'bot-evil' WHERE call_id = ?`, res.CallID); err == nil {
		t.Fatal("expected trg_calls_immutable_routing to ABORT callee_bot_id mutation")
	}

	// 2. First settlement succeeds; second settlement MUST trigger trg_calls_single_settlement RAISE(ABORT)!
	if _, err := c.SettleCall(SettleRequest{CallID: res.CallID, Status: "done", ResultText: "Auth OK"}); err != nil {
		t.Fatalf("first SettleCall failed: %v", err)
	}
	if _, err := c.SettleCall(SettleRequest{CallID: res.CallID, Status: "done", ResultText: "Duplicate settlement"}); err == nil {
		t.Fatal("expected trg_calls_single_settlement to ABORT second settlement")
	}
}

func TestBFSCycleDetection100PercentInterception(t *testing.T) {
	c := openTestCoord(t, nil)

	// Case 1: 2-hop mutual cycle A -> B -> A (even when B runs in isolated task:W_B!)
	ab, err := c.DispatchCall(DispatchRequest{
		CallerBotID:  "bot-a",
		CalleeBotID:  "bot-b",
		Goal:         "Step 1 on B",
		SpawnTask:    true,
		BlockingWait: true,
	})
	if err != nil {
		t.Fatalf("A -> B failed: %v", err)
	}
	var cycErr *CycleError
	_, err = c.DispatchCall(DispatchRequest{
		ParentWorkID: ab.ChildWorkID,
		CallerBotID:  "bot-b",
		CalleeBotID:  "bot-a",
		Goal:         "Callback to A while A waits on B",
		SpawnTask:    true,
		BlockingWait: true,
	})
	if !errors.As(err, &cycErr) || len(cycErr.Cycle) < 3 {
		t.Fatalf("expected 100%% cycle interception for A->B->A, got err=%v", err)
	}

	// Case 2: 3-hop cycle A -> B -> C -> A
	bc, err := c.DispatchCall(DispatchRequest{
		ParentWorkID: ab.ChildWorkID,
		CallerBotID:  "bot-b",
		CalleeBotID:  "bot-c",
		Goal:         "Step 2 on C",
		SpawnTask:    true,
		BlockingWait: true,
	})
	if err != nil {
		t.Fatalf("B -> C failed: %v", err)
	}
	_, err = c.DispatchCall(DispatchRequest{
		ParentWorkID: bc.ChildWorkID,
		CallerBotID:  "bot-c",
		CalleeBotID:  "bot-a",
		Goal:         "Cycle back to A",
		SpawnTask:    true,
		BlockingWait: true,
	})
	if !errors.As(err, &cycErr) || len(cycErr.Cycle) != 4 {
		t.Fatalf("expected 4-node cycle path [W_C, W_A, W_B, W_C] for A->B->C->A, got err=%v", err)
	}
}

func TestFanOutSingleWakeBarrierAndPriorityOrdering(t *testing.T) {
	c := openTestCoord(t, nil)

	dispatched, err := c.DispatchFanOut([]DispatchRequest{
		{CallerBotID: "main", CalleeBotID: "bot-fe", Goal: "Review UI", SpawnTask: true},
		{CallerBotID: "main", CalleeBotID: "bot-sec", Goal: "Review Seatbelt", SpawnTask: true},
		{CallerBotID: "main", CalleeBotID: "bot-qa", Goal: "Run race suite", SpawnTask: true},
	})
	if err != nil || len(dispatched) != 3 {
		t.Fatalf("DispatchFanOut: len=%d err=%v", len(dispatched), err)
	}
	parentWorkID := dispatched[0].ParentWorkID

	// Drain the 3 child works from ready queue so ready starts empty before settlement.
	for i := 0; i < 3; i++ {
		item, ok, err := c.PopNextReady()
		if err != nil || !ok || item.WorkID == parentWorkID {
			t.Fatalf("unexpected ready pop %d: item=%+v ok=%v err=%v", i, item, ok, err)
		}
	}

	// Child 1 finishes -> open_required_waits=2 -> MUST NOT wake parent!
	s1, err := c.SettleCall(SettleRequest{CallID: dispatched[0].CallID, Status: "done", ResultText: "UI LGTM"})
	if err != nil || s1.WokeParent || s1.OpenRequiredWaits != 2 {
		t.Fatalf("child 1 settlement broke barrier: %+v err=%v", s1, err)
	}
	if _, ok, _ := c.PopNextReady(); ok {
		t.Fatal("parent woke prematurely after 1/3 fan-out calls!")
	}

	// Child 2 finishes -> open_required_waits=1 -> MUST NOT wake parent!
	s2, err := c.SettleCall(SettleRequest{CallID: dispatched[1].CallID, Status: "done", ResultText: "Seatbelt LGTM"})
	if err != nil || s2.WokeParent || s2.OpenRequiredWaits != 1 {
		t.Fatalf("child 2 settlement broke barrier: %+v err=%v", s2, err)
	}
	if _, ok, _ := c.PopNextReady(); ok {
		t.Fatal("parent woke prematurely after 2/3 fan-out calls!")
	}

	// Child 3 finishes with oversized output -> spills to handoff-results/<callId>.txt AND wakes parent ONCE!
	hugeReport := strings.Repeat("PASS: race detector clean across package.\n", 20)
	s3, err := c.SettleCall(SettleRequest{CallID: dispatched[2].CallID, Status: "done", ResultText: hugeReport})
	if err != nil || !s3.WokeParent || s3.OpenRequiredWaits != 0 {
		t.Fatalf("child 3 settlement failed to wake parent once: %+v err=%v", s3, err)
	}
	if s3.ResultRef == "" {
		t.Fatalf("expected oversized result to spill to handoff-results/<callId>.txt")
	}
	spilledBytes, err := os.ReadFile(s3.ResultRef)
	if err != nil || string(spilledBytes) != strings.TrimSpace(hugeReport) {
		t.Fatalf("spilled result_ref unreadable or mismatched: err=%v", err)
	}

	// Also test priority ordering: user interaction (0) > coord receipt (1) > background notice (2).
	bgWk, _ := c.EnsureForegroundWork("bot-bg", "foreground:bot-bg", PriorityBackgroundNotice)
	usrWk, _ := c.EnsureForegroundWork("bot-usr", "foreground:bot-usr", PriorityUserInteraction)

	p0, ok, _ := c.PopNextReady()
	p1, ok1, _ := c.PopNextReady()
	p2, ok2, _ := c.PopNextReady()
	if !ok || !ok1 || !ok2 || p0.WorkID != usrWk.WorkID || p1.WorkID != parentWorkID || p2.WorkID != bgWk.WorkID {
		t.Fatalf("priority ordering violated: got [%s(rank=%d), %s(rank=%d), %s(rank=%d)]",
			p0.WorkID, p0.PriorityRank, p1.WorkID, p1.PriorityRank, p2.WorkID, p2.PriorityRank)
	}

	// Parent drains all 3 results at once!
	inboxItems, err := c.DrainPreStepInbox(parentWorkID)
	if err != nil || len(inboxItems) != 3 {
		t.Fatalf("expected parent inbox to hold all 3 results, got %d (err=%v)", len(inboxItems), err)
	}
}

func TestNoteBotZeroWakeClaimExtractionReviseAndStaleDrop(t *testing.T) {
	aliveAddrs := map[string]bool{
		"task:W-ephemeral": true,
		"foreground:bot-x": true,
	}
	c := openTestCoord(t, func(addr string) (string, bool) {
		if aliveAddrs[addr] {
			return "sess-" + addr, true
		}
		return "", false
	})

	// 1. ExtractClaimKeys scrubs #fff, #1a2b3c, color: #000, and foo.go#L12 while keeping #123 and GH-45.
	claims := ExtractClaimKeys("Fix #123 and GH-45; button color: #000, bg #fff, border #1a2b3c, see app/foo.go#L12 and UTF-8.")
	wantClaims := []string{"#123", "GH-45"}
	if !reflect.DeepEqual(claims, wantClaims) {
		t.Fatalf("ExtractClaimKeys = %+v, want %+v", claims, wantClaims)
	}

	// 2. note_bot writes kind='note', wake=0 with ZERO ready queue entries!
	noteItem, err := c.SendNote("main", "bot-x", "foreground:bot-x", "Remember API v2 deprecates XML.", "")
	if err != nil || noteItem.Kind != "note" || noteItem.Wake {
		t.Fatalf("SendNote unexpected: item=%+v err=%v", noteItem, err)
	}
	if _, ok, _ := c.PopNextReady(); ok {
		t.Fatal("SendNote MUST NOT wake target bot or push into ready queue!")
	}

	// 3. Duplicate goal / overlapping claim (#123) coalesces into kind='revise' instead of spawning duplicate work.
	d1, err := c.DispatchCall(DispatchRequest{
		CallerBotID:      "main",
		CallerReturnAddr: "task:W-ephemeral",
		CalleeBotID:      "bot-x",
		Goal:             "@bot-x Please fix issue #123 login race",
		SpawnTask:        true,
	})
	if err != nil || d1.Coalesced {
		t.Fatalf("d1 unexpected: %+v err=%v", d1, err)
	}
	d2, err := c.DispatchCall(DispatchRequest{
		CallerBotID:      "main",
		CallerReturnAddr: "task:W-ephemeral",
		CalleeBotID:      "bot-x",
		Goal:             "Supplement for #123: also check token refresh mutex",
		SpawnTask:        true,
	})
	if err != nil || !d2.Coalesced || d2.ChildWorkID != d1.ChildWorkID || d2.Revision != 2 {
		t.Fatalf("expected d2 to coalesce as revision 2 on %s, got %+v err=%v", d1.ChildWorkID, d2, err)
	}

	// 4. Destroy return context task:W-ephemeral before d1 settles -> late receipt MUST drop stale (0 foreground pollution!).
	delete(aliveAddrs, "task:W-ephemeral")
	mainFG, _ := c.EnsureForegroundWork("main", "main", -1)

	settleRes, err := c.SettleCall(SettleRequest{
		CallID:     d1.CallID,
		Status:     "done",
		ResultText: "Late result after caller task already terminated",
	})
	if err != nil || settleRes.DeliveryStatus != "dropped_stale" || settleRes.WokeParent {
		t.Fatalf("expected dropped_stale with 0 wakeups, got %+v err=%v", settleRes, err)
	}
	mainInbox, _ := c.DrainPreStepInbox(mainFG.WorkID)
	if len(mainInbox) != 0 {
		t.Fatalf("CRITICAL: stale task receipt polluted main foreground inbox: %+v", mainInbox)
	}
}

func TestStagnationBreakerPausesAfter3IdenticalSignatures(t *testing.T) {
	c := openTestCoord(t, nil)

	var lastParentID string
	for step := 1; step <= 3; step++ {
		d, err := c.DispatchCall(DispatchRequest{
			ParentWorkID: lastParentID,
			CallerBotID:  "main",
			CalleeBotID:  "bot-loop",
			Goal:         "Try build step",
			SpawnTask:    true,
			BlockingWait: true,
		})
		if err != nil {
			t.Fatalf("step %d DispatchCall: %v", step, err)
		}
		lastParentID = d.ParentWorkID
		// Drain ready child
		_, _, _ = c.PopNextReady()

		sr, err := c.SettleCall(SettleRequest{
			CallID:              d.CallID,
			Status:              "done",
			ResultText:          "Still failing with exact same output",
			WorkspaceDiffDigest: "diff-unchanged",
			ErrorSignature:      "exit_status_1",
		})
		if err != nil {
			t.Fatalf("step %d SettleCall: %v", step, err)
		}
		if step < 3 {
			if sr.PausedNoProgress {
				t.Fatalf("tripped prematurely on step %d", step)
			}
			// Pop parent so next iteration runs cleanly
			_, _, _ = c.PopNextReady()
		} else {
			if !sr.PausedNoProgress || sr.StagnationCount != 3 {
				t.Fatalf("expected PausedNoProgress=true at count=3, got %+v", sr)
			}
		}
	}

	pw, err := c.GetWork(lastParentID)
	if err != nil || pw.Status != "paused" || pw.PauseReason != "no_progress" {
		t.Fatalf("expected parent work paused with reason='no_progress', got %+v err=%v", pw, err)
	}
	if _, ok, _ := c.PopNextReady(); ok {
		t.Fatal("paused work MUST NOT remain in ready queue")
	}

	// ResumeWork resets stagnation_count and re-queues with PriorityUserInteraction (0).
	resumed, err := c.ResumeWork(lastParentID)
	if err != nil || resumed.Status != "queued" || resumed.PauseReason != "" || resumed.StagnationCount != 0 {
		t.Fatalf("ResumeWork failed: %+v err=%v", resumed, err)
	}
}

func TestCompleteReadyTurnAndReconcileOrphans(t *testing.T) {
	dir := t.TempDir()
	dbPath := dir + "/bots_coord.sqlite"
	c, err := Open(Config{DBPath: dbPath})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// 1. Dispatch a blocking call from main foreground -> specialist task.
	d, err := c.DispatchCall(DispatchRequest{
		CallerBotID:  "main",
		CalleeBotID:  "bot-arch",
		Goal:         "Audit schema",
		SpawnTask:    true,
		BlockingWait: true,
	})
	if err != nil {
		t.Fatalf("DispatchCall: %v", err)
	}
	childItem, ok, err := c.PopNextReady()
	if err != nil || !ok || childItem.WorkID != d.ChildWorkID {
		t.Fatalf("PopNextReady child: item=%+v ok=%v err=%v", childItem, ok, err)
	}
	if _, err := c.SettleCall(SettleRequest{CallID: d.CallID, Status: "done", ResultText: "LGTM"}); err != nil {
		t.Fatalf("SettleCall: %v", err)
	}

	// SettleCall wakes parent ("barrier_resolved") into ready; PopNextReady marks parent 'running'.
	parentItem, ok, err := c.PopNextReady()
	if err != nil || !ok || parentItem.WorkID != d.ParentWorkID {
		t.Fatalf("PopNextReady parent: item=%+v ok=%v err=%v", parentItem, ok, err)
	}
	// CompleteReadyTurn must return the foreground parent back to 'idle' (zero residual running work!).
	if err := c.CompleteReadyTurn(parentItem.WorkID); err != nil {
		t.Fatalf("CompleteReadyTurn: %v", err)
	}
	snap, err := c.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if snap.ActiveWorks != 0 || snap.InFlightTasks != 0 || snap.OpenCalls != 0 || snap.OpenWaits != 0 {
		t.Fatalf("expected 0 residual active works/tasks after CompleteReadyTurn, got %+v", snap)
	}

	// 2. Simulate an app crash leaving both an unqueued 'running' foreground row and an unqueued 'running' child call.
	d2, err := c.DispatchCall(DispatchRequest{
		CallerBotID:  "main",
		CalleeBotID:  "bot-qa",
		Goal:         "Crash mid-flight",
		SpawnTask:    true,
		BlockingWait: true,
	})
	if err != nil {
		t.Fatalf("DispatchCall 2: %v", err)
	}
	_, _, _ = c.PopNextReady() // pops child into 'running' and removes from ready
	_ = c.Close()

	c2, err := Open(Config{DBPath: dbPath})
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer c2.Close()

	repaired, err := c2.ReconcileOrphans()
	if err != nil || repaired == 0 {
		t.Fatalf("ReconcileOrphans: repaired=%d err=%v", repaired, err)
	}
	snap2, err := c2.Status()
	if err != nil {
		t.Fatalf("Status after ReconcileOrphans: %v", err)
	}
	if snap2.ActiveWorks != 0 || snap2.InFlightTasks != 0 || snap2.OpenCalls != 0 || snap2.OpenWaits != 0 {
		t.Fatalf("expected 0 zombie works/calls/waits after ReconcileOrphans, got %+v", snap2)
	}
	pw, err := c2.GetWork(d2.ParentWorkID)
	if err != nil || pw.Status != "idle" {
		t.Fatalf("expected main foreground work reset to 'idle', got %+v err=%v", pw, err)
	}
}
