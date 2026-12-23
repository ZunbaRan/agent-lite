package botpool

import (
	"context"
	"testing"
	"time"

	"agentlite/internal/botcoord"
	"agentlite/internal/botroster"
)

func TestWaitCallsSettledHandsOverLateResults(t *testing.T) {
	svc, err := OpenService(ServiceOptions{StateDir: t.TempDir(), PrivateBotsRoot: t.TempDir(), MainName: "Chief"})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	bot, err := svc.Roster.Create(botroster.CreateBotRequest{Name: "Archie", Handle: "arch"})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	dispatch := func(goal string) botcoord.DispatchResult {
		t.Helper()
		d, err := svc.MessageBot(WithOriginSession(ctx, "side-3"), "main", "main", bot.ID, goal, "", true, true)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	settle := func(d botcoord.DispatchResult) {
		t.Helper()
		if _, err := svc.Coord.SettleCall(botcoord.SettleRequest{CallID: d.CallID, ResultText: "answer to " + d.CallID}); err != nil {
			t.Fatal(err)
		}
	}
	unread := func(d botcoord.DispatchResult) int {
		t.Helper()
		n := 0
		if err := svc.Coord.DB().QueryRow(`SELECT COUNT(*) FROM inbox WHERE call_id = ? AND kind = 'result' AND read_at = 0`, d.CallID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	inTime := dispatch("first")
	settle(inTime)
	views, err := svc.WaitCallsSettled(ctx, []string{inTime.CallID})
	if err != nil || len(views) != 1 || views[0].Status != "done" {
		t.Fatalf("settled call: %+v, err %v", views, err)
	}
	if unread(inTime) != 0 {
		t.Fatal("a result that the tool call returned is still unread")
	}

	late := dispatch("second")
	if _, err := svc.waitCallsSettled(ctx, []string{late.CallID}, 20*time.Millisecond); err == nil {
		t.Fatal("the wait did not time out")
	}
	if svc.SyncWaiting(late.CallID) || !svc.DeliversLate(late.CallID) {
		t.Fatal("nobody waits any more, so the result has to be delivered")
	}
	settle(late)
	if unread(late) != 1 {
		t.Fatal("the late result is not kept for the caller")
	}

	stopped := dispatch("third")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.WaitCallsSettled(cancelled, []string{stopped.CallID}); err == nil {
		t.Fatal("a cancelled wait reported success")
	}
	settle(stopped)
	if svc.DeliversLate(stopped.CallID) || unread(stopped) != 1 {
		t.Fatal("a stopped turn must not be restarted, but its result must be kept")
	}

	list, err := svc.Coord.ListExchanges(0)
	if err != nil || len(list) != 6 {
		t.Fatalf("exchanges: %+v, err %v", list, err)
	}
	for _, x := range list {
		if x.OriginSession != "side-3" {
			t.Fatalf("origin lost: %+v", x)
		}
	}
}
