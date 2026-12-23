package botcoord

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tick keeps two steps of a test out of the same millisecond.
func tick() { time.Sleep(3 * time.Millisecond) }

func TestOriginSessionMigrationIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bots_coord.sqlite")
	old := strings.Replace(coordSchemaDDL, ",\n\torigin_session TEXT NOT NULL DEFAULT 'main'", "", 1)
	if old == coordSchemaDDL {
		t.Fatal("the schema no longer has the column this test removes")
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO calls (call_id, parent_work_id, child_work_id, caller_bot_id, callee_bot_id, return_address, status, created_at)
		VALUES ('call-old', 'wk-p', 'wk-c', 'main', 'bot-a', 'main', 'open', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		c, err := Open(Config{DBPath: path})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		list, err := c.ListExchanges(0)
		if err != nil || len(list) != 1 || list[0].OriginSession != "main" || list[0].CallID != "call-old" {
			t.Fatalf("old call reads as %+v, err %v", list, err)
		}
		if _, err := c.DB().Exec(`UPDATE calls SET origin_session = 'elsewhere'`); err == nil {
			t.Fatal("the origin of a call could be changed")
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExchangesReadBackBothSidesOfACall(t *testing.T) {
	c := openTestCoord(t, nil) // spills above 256 bytes
	var notified int
	c.SetOnChange(func() {
		notified++
		_ = c.Revision() // must not need the lock the change was made under
		_, _ = c.ListExchanges(0)
	})

	req := DispatchRequest{
		CallerBotID: "main", CalleeBotID: "bot-a", Goal: "Audit the parser", Context: "Only lexer.go",
		SpawnTask: true, OriginSession: "side-7",
	}
	first, err := c.DispatchCall(req)
	if err != nil {
		t.Fatal(err)
	}
	tick()
	req.Context, req.OriginSession = "Also token.go", "side-8"
	if again, err := c.DispatchCall(req); err != nil || !again.Coalesced {
		t.Fatalf("second dispatch: %+v, err %v", again, err)
	}
	open, err := c.ListExchanges(0)
	if err != nil || len(open) != 2 || open[0].Status != "open" || open[1].Status != "open" {
		t.Fatalf("before settling: %+v, err %v", open, err)
	}

	tick()
	full := strings.Repeat("很长的结论。", 200)
	settled, err := c.SettleCall(SettleRequest{CallID: first.CallID, ResultText: full})
	if err != nil || settled.ResultRef == "" {
		t.Fatalf("settle: %+v, err %v", settled, err)
	}
	// Work inside a group is shown there, not between two Bots.
	if _, err := c.DispatchCall(DispatchRequest{CallerBotID: "main", CalleeBotID: "bot-a", RoomID: "grp-1", Goal: "In the room"}); err != nil {
		t.Fatal(err)
	}

	if notified != 4 || c.Revision() != 4 {
		t.Fatalf("notified %d times, revision %d, want 4", notified, c.Revision())
	}
	list, err := c.ListExchanges(0)
	if err != nil || len(list) != 3 {
		t.Fatalf("exchanges: %+v, err %v", list, err)
	}
	ask, more, reply := list[0], list[1], list[2]
	if ask.Kind != ExchangeRequest || ask.FromBotID != "main" || ask.ToBotID != "bot-a" ||
		ask.OriginSession != "side-7" || ask.Status != "done" || ask.Text != "Audit the parser\n\nOnly lexer.go" {
		t.Errorf("request: %+v", ask)
	}
	if more.Kind != ExchangeRevise || more.FromBotID != "main" || more.OriginSession != "side-8" ||
		more.Status != "done" || !strings.Contains(more.Text, "Also token.go") {
		t.Errorf("revision: %+v", more)
	}
	if reply.Kind != ExchangeReply || reply.FromBotID != "bot-a" || reply.ToBotID != "main" ||
		reply.OriginSession != "side-7" || strings.Contains(reply.Text, "spilled") || !strings.HasPrefix(full, reply.Text) {
		t.Errorf("reply: %+v", reply)
	}
	if got, err := c.ReadHandoff(reply.ResultRef); err != nil || got != full {
		t.Errorf("the full reply has %d bytes, want %d, err %v", len(got), len(full), err)
	}
}

func TestReadHandoffStaysInItsDirectory(t *testing.T) {
	c := openTestCoord(t, nil)
	outside := filepath.Join(filepath.Dir(c.HandoffDir()), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"", outside, filepath.Join(c.HandoffDir(), "..", "secret.txt"), c.HandoffDir()} {
		if txt, err := c.ReadHandoff(ref); err == nil {
			t.Errorf("ReadHandoff(%q) = %q", ref, txt)
		}
	}
}

func TestTakeInboxLeavesWhatIsNotWanted(t *testing.T) {
	c := openTestCoord(t, nil)
	d, err := c.DispatchCall(DispatchRequest{
		CallerBotID: "main", CalleeBotID: "bot-a", Goal: "Look", SpawnTask: true, BlockingWait: true, OriginSession: "side-7",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendNote("bot-a", "main", "main", "by the way", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SettleCall(SettleRequest{CallID: d.CallID, ResultText: "Found it"}); err != nil {
		t.Fatal(err)
	}

	notes, err := c.TakeInbox(d.ParentWorkID, func(it InboxItem) bool { return it.Kind == "note" })
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes: %+v, err %v", notes, err)
	}
	rest, err := c.DrainPreStepInbox(d.ParentWorkID)
	if err != nil || len(rest) != 1 || rest[0].Kind != "result" || rest[0].OriginSession != "side-7" || rest[0].ReturnAddress != "main" {
		t.Fatalf("the result was not left for later: %+v, err %v", rest, err)
	}
}

func TestUnreadResultsWakeTheCallerAgain(t *testing.T) {
	c := openTestCoord(t, nil)
	d, err := c.DispatchCall(DispatchRequest{
		CallerBotID: "main", CalleeBotID: "bot-a", Goal: "Look", SpawnTask: true, BlockingWait: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{d.CallID}
	if woke, err := c.RequeueUnread(ids); err != nil || woke {
		t.Fatalf("woke %v for an open call, err %v", woke, err)
	}
	if _, err := c.SettleCall(SettleRequest{CallID: d.CallID, ResultText: "Found it"}); err != nil {
		t.Fatal(err)
	}
	// The worker sees the wake-up while a tool call still holds the result.
	if it, ok, err := c.PopNextReady(); err != nil || !ok || it.WorkID != d.ParentWorkID {
		t.Fatalf("popped %+v %v, err %v", it, ok, err)
	}
	if err := c.CompleteReadyTurn(d.ParentWorkID); err != nil {
		t.Fatal(err)
	}

	if woke, err := c.RequeueUnread(ids); err != nil || !woke {
		t.Fatalf("woke %v for an unread result, err %v", woke, err)
	}
	if it, ok, err := c.PopNextReady(); err != nil || !ok || it.Reason != "barrier_resolved" {
		t.Fatalf("popped %+v %v, err %v", it, ok, err)
	}
	if err := c.MarkResultsRead(ids); err != nil {
		t.Fatal(err)
	}
	if woke, err := c.RequeueUnread(ids); err != nil || woke {
		t.Fatalf("woke %v for a result already read, err %v", woke, err)
	}
}
