package shell

import (
	"context"
	"testing"

	"agentlite/internal/apps"
)

func TestStarterPacks_IdempotentProvisioningAndZeroTokenCheckScripts(t *testing.T) {
	e := newEnv(t)
	packs := e.s.StarterPacks()
	if len(packs) < 5 {
		t.Fatalf("expected at least 5 starter packs, got %d", len(packs))
	}

	for _, pk := range packs {
		if e.s.IsStarterPackInstalled(pk.ID) {
			t.Fatalf("pack %s should not be installed initially", pk.ID)
		}

		res1, err := e.s.ApplyStarterPack(pk.ID)
		if err != nil {
			t.Fatalf("ApplyStarterPack(%s) first run: %v", pk.ID, err)
		}
		if len(res1.CreatedBots) != len(pk.Bots) {
			t.Fatalf("pack %s created %d bots, want %d", pk.ID, len(res1.CreatedBots), len(pk.Bots))
		}
		if !res1.FeedCreated || res1.FeedSourceID == "" {
			t.Fatalf("pack %s did not create feed source: %+v", pk.ID, res1)
		}
		if !e.s.IsStarterPackInstalled(pk.ID) {
			t.Fatalf("pack %s should report installed after ApplyStarterPack", pk.ID)
		}

		// Verify second run is 100% idempotent.
		res2, err := e.s.ApplyStarterPack(pk.ID)
		if err != nil {
			t.Fatalf("ApplyStarterPack(%s) second run: %v", pk.ID, err)
		}
		if len(res2.CreatedBots) != 0 || len(res2.ReusedBots) != len(pk.Bots) || res2.FeedCreated {
			t.Fatalf("pack %s second run not idempotent: %+v", pk.ID, res2)
		}

		// Verify underlying schedule uses ScheduleModeCheckScript and executes 0-token noop cleanly when empty.
		var linkedSched *apps.ScheduledTask
		for _, src := range e.data.Feeds.ListSources() {
			if src.ID == res1.FeedSourceID {
				sc, ok := e.data.Schedules.Get(src.ScheduleID)
				if !ok {
					t.Fatalf("pack %s missing linked schedule %s", pk.ID, src.ScheduleID)
				}
				linkedSched = &sc
				break
			}
		}
		if linkedSched == nil {
			t.Fatalf("pack %s feed source %s not found", pk.ID, res1.FeedSourceID)
		}
		if linkedSched.EffectiveMode() != apps.ScheduleModeCheckScript {
			t.Fatalf("pack %s schedule mode = %q, want %q", pk.ID, linkedSched.EffectiveMode(), apps.ScheduleModeCheckScript)
		}

		chkRes, err := e.s.RunScheduleCheckSync(context.Background(), *linkedSched)
		if err != nil {
			t.Fatalf("pack %s check_script runtime error: %v", pk.ID, err)
		}
		if chkRes.Wake {
			t.Fatalf("pack %s expected 0-token Wake=false on empty workspace/data, got Wake=true (%q)", pk.ID, chkRes.Prompt)
		}
	}

	// Verify Explore search surfaces starter packs by keyword.
	hits := e.s.collectExploreResults("场景包 晨报", 0)
	foundPack := false
	for _, h := range hits {
		if h.key == "pack:pack-morning-agenda" {
			foundPack = true
			break
		}
	}
	if !foundPack {
		t.Fatalf("collectExploreResults('场景包 晨报') did not surface pack-morning-agenda")
	}

	// Verify morning-agenda check_script wakes once when a todo is added, then returns 0-token noop on unchanged tick.
	if _, _, err := e.data.Todos.Add(apps.NewTodo{Title: "内网版本联调验收"}); err != nil {
		t.Fatalf("Todos.Add: %v", err)
	}
	var morningSched apps.ScheduledTask
	for _, src := range e.data.Feeds.ListSources() {
		if src.Name == "今日日程与待办变更早报" && src.ScheduleID != "" {
			if sc, ok := e.data.Schedules.Get(src.ScheduleID); ok {
				morningSched = sc
				break
			}
		}
	}
	if morningSched.ID == "" {
		t.Fatalf("morning agenda schedule not found")
	}
	wakeRes, err := e.s.RunScheduleCheckSync(context.Background(), morningSched)
	if err != nil {
		t.Fatalf("morning agenda wake run: %v", err)
	}
	if !wakeRes.Wake {
		t.Fatalf("expected morning agenda Wake=true after adding todo")
	}
	noopRes, err := e.s.RunScheduleCheckSync(context.Background(), morningSched)
	if err != nil {
		t.Fatalf("morning agenda second run: %v", err)
	}
	if noopRes.Wake {
		t.Fatalf("expected morning agenda Wake=false on unchanged second tick")
	}
}
