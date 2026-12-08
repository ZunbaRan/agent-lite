package shell

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/bgmgr"
	"agentlite/internal/memory"
)

func TestRoadmapV2_NewCards_Receipts_And_MON03OriginWakeup(t *testing.T) {
	e := newEnv(t)
	s := e.s
	mem := memory.Open(filepath.Join(t.TempDir(), "workspace"))
	s.mem = mem

	// 1. All 6 new built-in views open cleanly (including independent builtin:connectors & builtin:artifacts).
	for _, id := range []string{"calendar:view", "calendar:gantt", "builtin:ideas", "builtin:rules", "builtin:connectors", "builtin:artifacts"} {
		f := s.openFragment(id, nil, "test")
		if f == nil || f.id != id {
			t.Fatalf("failed to open fragment %s", id)
		}
	}
	if s.connStore != nil {
		if _, err := s.connStore.Connect("feishu", nil); err != nil {
			t.Fatalf("connect feishu: %v", err)
		}
	}

	// 2. chatScopePrefix injects 3-tier [active_rules] + [connected_connectors] and autoRecallPrefix records CTX-05 receipt.
	s.sess.scopeSent = false
	scope := s.chatScopePrefix()
	if !strings.Contains(scope, "[active_rules]") || !strings.Contains(scope, "tier1_mandatory_rules") || !strings.Contains(scope, "[connected_connectors]") {
		t.Fatalf("expected 3-tier rules & connected_connectors in chatScopePrefix, got:\n%s", scope)
	}
	_ = s.autoRecallPrefix("帮我检查这份合同的违约条款")
	recs := mem.RecentContextReceipts(5)
	if len(recs) == 0 || !strings.Contains(recs[0].PromptPreview, "违约条款") {
		t.Fatalf("expected CTX-05 receipt recorded on autoRecallPrefix, got %+v", recs)
	}

	// 3. MON-03: Unified progress+watchdog loop pushes anomaly wakeup directly to origin backend.
	bgDir := filepath.Join(t.TempDir(), "bg")
	bgSt, err := bgmgr.Open(bgDir, bgmgr.WatchdogConfig{StallTimeout: time.Second, MaxConsecutiveErrs: 2, MaxRepeatedSteps: 2})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	bgSt.SetClock(func() time.Time { return now })
	s.bgStore = bgSt

	_ = bgSt.Register(bgmgr.Checkpoint{
		TaskID:          "bg-spin",
		Title:           "Deep SPA Audit",
		OriginSessionID: mainSessionID,
		Prompt:          "Audit SPA",
	})
	bgSt.RecordProgressWithSig("bg-spin", "read", "read#1", 1, false)
	bgSt.RecordProgressWithSig("bg-spin", "read", "read#1", 2, false)

	// Run unified watchdog check -> must suspend task AND prompt origin backend!
	s.checkBGWatchdog()
	time.Sleep(40 * time.Millisecond)

	prompts := e.fake.PromptsCopy()
	foundWakeup := false
	for _, p := range prompts {
		if strings.Contains(p, "[Background Task bg-spin ANOMALY") && strings.Contains(p, "spin_loop") {
			foundWakeup = true
			break
		}
	}
	if !foundWakeup {
		t.Fatalf("expected MON-03 anomaly wakeup pushed to origin backend, got prompts=%v", prompts)
	}
	_ = agent.Ready
}
