package bgmgr

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestSpendLedgerCapReachedAndDayRollover(t *testing.T) {
	sh := time.FixedZone("UTC+8", 8*3600)
	clk := &fakeClock{t: time.Date(2026, 12, 8, 23, 30, 0, 0, sh)}
	l := OpenSpendLedger(filepath.Join(t.TempDir(), "spend.json"), clk.now)
	if err := l.LoadError(); err != nil {
		t.Fatalf("fresh ledger LoadError: %v", err)
	}
	if err := l.Check(5); err != nil {
		t.Fatalf("empty ledger should allow a run: %v", err)
	}
	if err := l.Record(3.25); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := l.Check(5); err != nil {
		t.Fatalf("$3.25 of $5 should still allow a run: %v", err)
	}
	if err := l.Record(1.75); err != nil {
		t.Fatalf("Record: %v", err)
	}
	err := l.Check(5)
	var capErr *SpendCapError
	if !errors.As(err, &capErr) {
		t.Fatalf("expected *SpendCapError at $5.00 of $5.00, got %v", err)
	}
	if want := "daily unattended spend cap reached: $5.00 of $5.00"; err.Error() != want {
		t.Fatalf("message = %q, want %q", err.Error(), want)
	}
	if st := l.Status(); st.Runs != 2 || st.Day != "2026-12-08" {
		t.Fatalf("status = %+v", st)
	}
	// A larger cap lets runs through again; no cap never blocks.
	if err := l.Check(10); err != nil {
		t.Fatalf("$5 of $10 should allow a run: %v", err)
	}
	if err := l.Check(0); err != nil {
		t.Fatalf("cap 0 means no cap: %v", err)
	}

	// Local midnight starts a new day.
	clk.t = time.Date(2026, 12, 9, 0, 0, 1, 0, sh)
	if err := l.Check(5); err != nil {
		t.Fatalf("new local day should reset the budget: %v", err)
	}
	if st := l.Status(); st.SpentUSD != 0 || st.Runs != 0 || st.Day != "2026-12-09" {
		t.Fatalf("status after rollover = %+v", st)
	}
}

func TestSpendLedgerPersistsAcrossReopen(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)}
	path := filepath.Join(t.TempDir(), "nested", "spend.json")
	l := OpenSpendLedger(path, clk.now)
	if err := l.Record(4.5); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := l.Record(0.75); err != nil {
		t.Fatalf("Record: %v", err)
	}

	again := OpenSpendLedger(path, clk.now)
	if err := again.LoadError(); err != nil {
		t.Fatalf("reopen LoadError: %v", err)
	}
	st := again.Status()
	if st.Runs != 2 || st.SpentUSD < 5.249 || st.SpentUSD > 5.251 {
		t.Fatalf("reopened status = %+v, want 2 runs / $5.25", st)
	}
	if err := again.Check(5); err == nil {
		t.Fatalf("reopened ledger must still enforce the cap")
	}
	matches, err := filepath.Glob(path + ".tmp-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("atomic write left temp files behind: %v", matches)
	}

	// Yesterday's file does not count against today.
	clk.t = clk.t.Add(24 * time.Hour)
	tomorrow := OpenSpendLedger(path, clk.now)
	if err := tomorrow.Check(5); err != nil {
		t.Fatalf("yesterday's spend must not block today: %v", err)
	}
}

func TestSpendLedgerCorruptFileFailsSafe(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)}
	dir := t.TempDir()
	path := filepath.Join(dir, "spend.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := OpenSpendLedger(path, clk.now)
	if l.LoadError() == nil {
		t.Fatalf("corrupt ledger must report a LoadError")
	}
	err := l.Check(5)
	var capErr *SpendCapError
	if !errors.As(err, &capErr) || !capErr.Locked {
		t.Fatalf("corrupt ledger must block unattended runs (fail-safe), got %v", err)
	}
	if !strings.Contains(err.Error(), "daily unattended spend cap reached") {
		t.Fatalf("unexpected message %q", err.Error())
	}
	backups, globErr := filepath.Glob(path + ".corrupt-*")
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(backups) != 1 {
		t.Fatalf("expected corrupt ledger moved aside, got %v", backups)
	}
	if b, err := os.ReadFile(backups[0]); err != nil || string(b) != "{not json" {
		t.Fatalf("backup content = %q err=%v", b, err)
	}

	// A restart on the same day must not reset the count to zero.
	reopened := OpenSpendLedger(path, clk.now)
	if err := reopened.Check(5); err == nil {
		t.Fatalf("restart on the same day must keep unattended runs paused")
	}

	// The next local day starts clean.
	clk.t = clk.t.Add(24 * time.Hour)
	if err := reopened.Check(5); err != nil {
		t.Fatalf("lock must lift on the next local day: %v", err)
	}
}

func TestSpendLedgerRejectsInvalidValues(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)}
	path := filepath.Join(t.TempDir(), "spend.json")
	if err := os.WriteFile(path, []byte(`{"day":"2026-12-08","spent_usd":-3,"runs":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l := OpenSpendLedger(path, clk.now)
	if l.LoadError() == nil || l.Check(5) == nil {
		t.Fatalf("negative persisted spend must be treated as corrupt and block runs")
	}

	mem := OpenSpendLedger("", clk.now)
	if err := mem.Record(-1); err == nil {
		t.Fatalf("negative cost must be rejected")
	}
	if st := mem.Status(); st.Runs != 0 || st.SpentUSD != 0 {
		t.Fatalf("rejected cost must not change the ledger: %+v", st)
	}
}
