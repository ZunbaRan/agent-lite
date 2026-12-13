package bgmgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestP1_13_BGMgrPersistenceStickyErrorsAndSpinLoop(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

	st, err := Open(dir, WatchdogConfig{
		StallTimeout:       2 * time.Minute,
		MaxConsecutiveErrs: 3,
		MaxRepeatedSteps:   3,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st.SetClock(func() time.Time { return base })

	if err := st.Register(Checkpoint{TaskID: "t-restart", Title: "Restart Task", Status: StatusRunning}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Re-open simulates process restart -> must persist suspended_waiting_human on disk!
	st2, err := Open(dir, WatchdogConfig{StallTimeout: 2 * time.Minute, MaxConsecutiveErrs: 3, MaxRepeatedSteps: 3})
	if err != nil {
		t.Fatalf("Re-Open: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "checkpoints.json"))
	if err != nil {
		t.Fatalf("read checkpoints.json: %v", err)
	}
	var disk diskState
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(disk.Checkpoints) != 1 || disk.Checkpoints[0].Status != StatusSuspendedWaitingHuman {
		t.Fatalf("expected Open to persist suspended_waiting_human on disk, got %+v", disk.Checkpoints)
	}

	// Sticky ConsecutiveErrors clears on non-error even if toolCalls unchanged.
	st2.SetClock(func() time.Time { return base })
	_ = st2.Register(Checkpoint{TaskID: "t-err", Title: "Err Task", Status: StatusRunning})
	st2.RecordProgressWithSig("t-err", "bash", "bash", 1, true)
	st2.RecordProgressWithSig("t-err", "bash", "bash", 1, true)
	st2.RecordProgressWithSig("t-err", "bash", "bash", 1, false)
	cp, _ := st2.Get("t-err")
	if cp.ConsecutiveErrors != 0 {
		t.Fatalf("expected ConsecutiveErrors cleared when isError=false, got %d", cp.ConsecutiveErrors)
	}

	// Cross-turn spin detection with constant tool signature trips watchdog.
	_ = st2.Register(Checkpoint{TaskID: "t-spin", Title: "Spin Task", Status: StatusRunning})
	st2.RecordProgressWithSig("t-spin", "web_search", "web_search", 1, false)
	st2.RecordProgressWithSig("t-spin", "web_search", "web_search", 2, false)
	st2.RecordProgressWithSig("t-spin", "web_search", "web_search", 3, false)
	alerts := st2.CheckWatchdog()
	foundSpin := false
	for _, a := range alerts {
		if a.TaskID == "t-spin" && a.Reason == "spin_loop" {
			foundSpin = true
		}
	}
	if !foundSpin {
		t.Fatalf("expected spin_loop alert for t-spin, got %+v", alerts)
	}

	// Resume clears RepeatedSteps so task does not immediately re-trip.
	resumed, _, err := st2.Resume("t-spin", "try a different query")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.RepeatedSteps != 0 || resumed.LastStepSig != "" {
		t.Fatalf("expected Resume to reset RepeatedSteps/LastStepSig, got %+v", resumed)
	}
}
