package bgmgr

import (
	"strings"
	"testing"
	"time"
)

func TestStore_Watchdog_RestartCheckpoint_Resume(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.Local)

	s, err := Open(dir, WatchdogConfig{StallTimeout: 2 * time.Minute, MaxConsecutiveErrs: 3})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	s.SetClock(func() time.Time { return now })

	err = s.Register(Checkpoint{
		TaskID:          "bg-1",
		Title:           "Review 60-page SPA",
		OriginSessionID: "side-42",
		MountedProjects: []string{"xinghai-ma"},
		Prompt:          "Review all indemnity clauses in SPA v2",
		ArtifactPath:    "/tmp/side-42/bg_artifacts/bg-1/result.md",
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Simulate 3 consecutive tool errors -> watchdog suspends task.
	s.RecordProgress("bg-1", "read", 1, true)
	s.RecordProgress("bg-1", "read", 2, true)
	s.RecordProgress("bg-1", "read", 3, true)
	alerts := s.CheckWatchdog()
	if len(alerts) != 1 || alerts[0].Reason != "tool_errors" || alerts[0].OriginSessionID != "side-42" {
		t.Fatalf("expected tool_errors alert for side-42, got %+v", alerts)
	}

	// Simulate another task running while app restarts.
	_ = s.Register(Checkpoint{
		TaskID:          "bg-2",
		Title:           "Compile project wiki",
		OriginSessionID: "main",
		Prompt:          "Compile all sources",
	})

	// Simulate process restart: reload from disk.
	s2, err := Open(dir, WatchdogConfig{StallTimeout: 2 * time.Minute, MaxConsecutiveErrs: 3})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	s2.SetClock(func() time.Time { return now })
	susp := s2.Suspended()
	if len(susp) != 2 {
		t.Fatalf("expected 2 suspended checkpoints after restart, got %d", len(susp))
	}

	// Resume bg-1 with user guidance and verify resume prompt carries draft & decision.
	resumed, prompt, err := s2.Resume("bg-1", "Use Hong Kong law and skip appendix B")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.Status != StatusRunning || !strings.Contains(prompt, "Hong Kong law") || !strings.Contains(prompt, "/tmp/side-42/bg_artifacts/bg-1/result.md") {
		t.Fatalf("unexpected resumed state/prompt: status=%s prompt=%s", resumed.Status, prompt)
	}

	// Simulate stall timeout (>2m with no progress).
	now = now.Add(3 * time.Minute)
	s2.SetClock(func() time.Time { return now })
	alerts = s2.CheckWatchdog()
	if len(alerts) != 1 || alerts[0].Reason != "stall" {
		t.Fatalf("expected stall alert, got %+v", alerts)
	}

	// Complete with 4-field handoff packet.
	h := &HandoffPacket{
		TaskID:          "bg-1",
		TaskTitle:       "Review 60-page SPA",
		OriginSessionID: "side-42",
		WakeupTier:      "PUSH",
		Conclusion:      "Found 3 high-risk indemnity gaps.",
		EvidenceSources: []string{"spa_v2.md §8.2", "cfo_email.md"},
		ArtifactPath:    resumed.ArtifactPath,
		ProposedUpdates: []string{"Update OVERVIEW.md cap to HK$5M"},
	}
	if err := s2.Complete("bg-1", StatusCompleted, h); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	formatted := FormatHandoff(*h)
	if !strings.Contains(formatted, "origin:side-42") || !strings.Contains(formatted, "1. Conclusion:") || !strings.Contains(formatted, "4. Proposed updates:") {
		t.Fatalf("unexpected handoff format:\n%s", formatted)
	}
}
