package oabridge

import (
	"path/filepath"
	"testing"
	"time"

	"agentlite/internal/modules/oabridge/canvascore"
)

func TestDurableCanvasCoEditingOpLogIdempotencyAndSoftFocusLock(t *testing.T) {
	root := filepath.Join(t.TempDir(), "arch-canvas")
	if err := canvascore.Scaffold(root, "Multiplayer Velvet Canvas"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}

	proj := NewProjectStore(root)
	db1 := NewCanvasDbStore(proj)

	// 1. Alice moves n_input while Bob simultaneously recolors n_input (property-group merge patch!)
	epoch1, seq1, _, _, err := db1.WriteWithMeta("op-alice-1", "alice", "human", false, []DbWriteOp{
		{Op: "update", Path: "elements/n_input", Patch: map[string]any{"x": float64(180), "y": float64(240)}},
	})
	if err != nil || seq1 != 1 {
		t.Fatalf("alice move: seq=%d err=%v", seq1, err)
	}
	_, seq2, _, _, err := db1.WriteWithMeta("op-bob-1", "bob", "human", false, []DbWriteOp{
		{Op: "update", Path: "elements/n_input", Patch: map[string]any{"color": "orange"}},
	})
	if err != nil || seq2 != 2 {
		t.Fatalf("bob recolor: seq=%d err=%v", seq2, err)
	}

	// Both edits survive cleanly on the same element!
	doc, err := db1.Get("elements/n_input")
	if err != nil || doc["x"] != float64(180) || doc["color"] != "orange" {
		t.Fatalf("expected merged geometry + color on n_input, got %+v (err=%v)", doc, err)
	}

	// 2. Retrying op-alice-1 with the same op_id is idempotent (no duplicate seq bump!)
	_, dupSeq, dupChanges, _, err := db1.WriteWithMeta("op-alice-1", "alice", "human", false, []DbWriteOp{
		{Op: "update", Path: "elements/n_input", Patch: map[string]any{"x": float64(999)}},
	})
	if err != nil || dupSeq != 1 || len(dupChanges) != 0 {
		t.Fatalf("expected idempotent op replay seq=1, got seq=%d changes=%+v err=%v", dupSeq, dupChanges, err)
	}
	if doc, _ = db1.Get("elements/n_input"); doc["x"] != float64(180) {
		t.Fatalf("idempotent duplicate op must not re-apply payload: x=%v", doc["x"])
	}

	// 3. Soft focus lock: Alice double-clicks n_core to edit label -> Bob/Agent moving n_core is ALLOWED,
	//    but overwriting n_core's label is blocked with 409 focus_locked until Alice releases!
	if _, holder, ok := db1.AcquireFocus("elements/n_core", "alice", "小林", "#3E63DD", 10*time.Second); !ok || holder != nil {
		t.Fatalf("Alice AcquireFocus failed: ok=%v holder=%+v", ok, holder)
	}
	if _, holder, ok := db1.AcquireFocus("elements/n_core", "bob", "老王", "#E5484D", 10*time.Second); ok || holder == nil || holder.HolderName != "小林" {
		t.Fatalf("Bob AcquireFocus must report 小林 holding lock, got ok=%v holder=%+v", ok, holder)
	}
	// Bob CAN move n_core's position (geometry group != text group!) while Alice edits its label!
	if _, _, _, _, err := db1.WriteWithMeta("op-bob-move-core", "bob", "human", false, []DbWriteOp{
		{Op: "update", Path: "elements/n_core", Patch: map[string]any{"x": float64(500)}},
	}); err != nil {
		t.Fatalf("geometry move during text focus lock should succeed, got %v", err)
	}
	// Agent or Bob trying to overwrite n_core's label is rejected with 409 focus_locked!
	if _, _, _, _, err := db1.WriteWithMeta("op-agent-label", "agent-1", "agent", false, []DbWriteOp{
		{Op: "update", Path: "elements/n_core", Patch: map[string]any{"label": "Clobbered!"}},
	}); err == nil {
		t.Fatal("expected focus_locked 409 when overwriting text locked by 小林")
	}
	// Alice herself CAN save her text edit and release focus!
	if _, _, _, _, err := db1.WriteWithMeta("op-alice-label", "alice", "human", false, []DbWriteOp{
		{Op: "update", Path: "elements/n_core", Patch: map[string]any{"label": "小林定稿的核心编排"}},
	}); err != nil {
		t.Fatalf("holder Alice should save label cleanly: %v", err)
	}
	db1.ReleaseFocus("elements/n_core", "alice")
	if locks := db1.ListFocus(); len(locks) != 0 {
		t.Fatalf("expected 0 focus locks after release, got %+v", locks)
	}

	// 4. Simulate host restart: opening a fresh DbStore reloads epoch, seq=4, op_id history, and ChangesSince(1)!
	db2 := NewCanvasDbStore(proj)
	epoch2, headSeq := db2.Order()
	if epoch2 != epoch1 || headSeq != 4 {
		t.Fatalf("expected durable epoch=%s seq=4 after reopen, got epoch=%s seq=%d", epoch1, epoch2, headSeq)
	}
	_, _, delta, needFull := db2.ChangesSince(epoch2, 1)
	if needFull || len(delta) != 3 || delta[0].Seq != 2 || delta[2].Seq != 4 {
		t.Fatalf("expected 3 catch-up ops (seq 2..4), got needFull=%v delta=%+v", needFull, delta)
	}
}
