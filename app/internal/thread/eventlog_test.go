package thread

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
)

func fixedNow() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

// writeEvents writes n events through a real log and returns the file's bytes.
func writeEvents(t *testing.T, path string, n int) []byte {
	t.Helper()
	l, err := OpenLog(path, time.Millisecond, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := l.Append(agent.Event{Kind: agent.TurnDone}); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func corruptCopies(t *testing.T, path string) []string {
	t.Helper()
	matches, err := filepath.Glob(path + ".corrupt-*")
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestOpenLogTruncatesTornTrailingLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), EventsFile)
	good := writeEvents(t, path, 3)
	torn := append(append([]byte{}, good...), []byte(`{"seq":4,"at":1,"ev`)...)
	if err := os.WriteFile(path, torn, 0o600); err != nil {
		t.Fatal(err)
	}

	l, err := OpenLog(path, time.Millisecond, fixedNow)
	if err != nil {
		t.Fatalf("a torn last line must not fail the open: %v", err)
	}
	if got := l.LastSeq(); got != 3 {
		t.Fatalf("LastSeq = %d, want 3", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, good) {
		t.Fatalf("the torn tail was not cut back to the last good event:\n%q", raw)
	}

	// Appends after recovery continue the numbering on a clean line.
	if err := l.Append(agent.Event{Kind: agent.TurnDone}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	again, err := OpenLog(path, time.Millisecond, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	events, last, err := again.Replay(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if last != 4 || len(events) != 4 || events[3].Seq != 4 {
		t.Fatalf("after recovery and an append: last=%d events=%d", last, len(events))
	}
	if copies := corruptCopies(t, path); len(copies) != 0 {
		t.Fatalf("a torn tail needs no corrupt copy, got %v", copies)
	}
}

func TestOpenLogTruncatesCorruptFinalCompleteLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), EventsFile)
	good := writeEvents(t, path, 2)
	bad := append(append([]byte{}, good...), []byte("not json\n")...)
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := OpenLog(path, time.Millisecond, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.LastSeq() != 2 {
		t.Fatalf("LastSeq = %d, want 2", l.LastSeq())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, good) {
		t.Fatalf("a bad final line should be dropped, got %q", raw)
	}
}

func TestOpenLogKeepsEventsAfterMidFileCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), EventsFile)
	good := writeEvents(t, path, 4)
	lines := strings.SplitAfter(string(good), "\n")
	// lines: four events and an empty string after the last newline.
	corrupt := lines[0] + `{"seq":2,"at":` + "\n" + lines[2] + lines[3]
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}

	l, err := OpenLog(path, time.Millisecond, fixedNow)
	if err == nil {
		l.Close()
		t.Fatal("a corrupt line followed by valid events must fail the open")
	}
	if !errors.Is(err, ErrCorruptLog) {
		t.Fatalf("err = %v, want ErrCorruptLog", err)
	}
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(raw) != corrupt {
		t.Fatalf("the log was changed; later events would be lost:\n%q", raw)
	}
	copies := corruptCopies(t, path)
	if len(copies) != 1 {
		t.Fatalf("want one corrupt copy, got %v", copies)
	}
	backup, rerr := os.ReadFile(copies[0])
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(backup) != corrupt {
		t.Fatalf("the copy differs from the log:\n%q", backup)
	}
}

func TestOpenLogKeepsEventsAfterOutOfOrderLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), EventsFile)
	good := writeEvents(t, path, 3)
	lines := strings.SplitAfter(string(good), "\n")
	// The second event is repeated: valid JSON, wrong number, data after it.
	odd := lines[0] + lines[1] + lines[1] + lines[2]
	if err := os.WriteFile(path, []byte(odd), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLog(path, time.Millisecond, fixedNow); !errors.Is(err, ErrCorruptLog) {
		t.Fatalf("err = %v, want ErrCorruptLog", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != odd {
		t.Fatal("the log was changed")
	}
}
