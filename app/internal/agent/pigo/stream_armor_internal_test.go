package pigo

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBalanceSingleMissingClose_RefusesUnclosedString(t *testing.T) {
	for _, raw := range []string{
		`{"path": "a.txt", "content": "first line\nsecond li`,
		`{"content": "ends on an escape \`,
		`{"content": "escaped quote \" still open`,
		`{"items": ["one", "tw`,
	} {
		got, ok := balanceSingleMissingClose(raw)
		if ok {
			t.Fatalf("balanceSingleMissingClose(%q) = %q, ok; want refusal inside string", raw, got)
		}
		if got != raw {
			t.Fatalf("refused input must come back unchanged: got %q want %q", got, raw)
		}
	}
}

func TestBalanceSingleMissingClose_ClosesAfterClosedString(t *testing.T) {
	cases := []struct{ raw, want string }{
		{`{"command": "echo ok", "note": "keep ,} inside \" string"`, `{"command": "echo ok", "note": "keep ,} inside \" string"}`},
		{`{"tags": ["a", "b"`, `{"tags": ["a", "b"]}`},
		{`{"path": "a.txt", "escaped": "x\\",`, `{"path": "a.txt", "escaped": "x\\"}`},
	}
	for _, tc := range cases {
		got, ok := balanceSingleMissingClose(tc.raw)
		if !ok || got != tc.want {
			t.Fatalf("balanceSingleMissingClose(%q) = %q, %v; want %q, true", tc.raw, got, ok, tc.want)
		}
	}
}

func TestRepairLooseToolJSON_TruncatedStringIsNotRepaired(t *testing.T) {
	raw := `{"path": "notes.md", "content": "# Plan\n\n1. Write the migra`
	if fixed, parsed, err := RepairLooseToolJSON(raw); err == nil {
		t.Fatalf("truncated string value must not be repaired, got %q (%v)", fixed, parsed)
	}
	// A complete value with only the brace missing still repairs.
	if _, parsed, err := RepairLooseToolJSON(`{"path": "notes.md", "content": "done"`); err != nil || parsed["content"] != "done" {
		t.Fatalf("missing brace after closed string should repair: parsed=%v err=%v", parsed, err)
	}
}

// legitToolArgs builds n bytes of JSON-ish tool arguments with no repeating
// unit: every line carries distinct numbers and words.
func legitToolArgs(n int) string {
	words := []string{"ledger", "settlement", "idempotency", "migration", "schema", "invariant", "checksum", "storage", "bound", "retry", "我们", "支付", "模块"}
	var sb strings.Builder
	sb.WriteString(`{"path": "docs/design.md", "content": "`)
	for i := 0; sb.Len() < n; i++ {
		fmt.Fprintf(&sb, "Section %d: the %s handles %s for %d records (%s, ratio %d/%d).\\n",
			i, words[i%len(words)], words[(i*7+3)%len(words)], i*i+17, words[(i*5+1)%len(words)], i%13, i%11+1)
	}
	sb.WriteString(`"}`)
	return sb.String()
}

func TestToolArgsRunawayDetector_TripsOnRepeatingGarbage(t *testing.T) {
	var d toolArgsRunawayDetector
	prefix := `{"path": "out.txt", "content": "`
	if d.AppendAndCheck(prefix) {
		t.Fatalf("tripped on a short prefix")
	}
	unit := "重复的垃圾 garbage chunk, "
	tripped := false
	streamed := len(prefix)
	for i := 0; i < 4000 && !tripped; i++ {
		tripped = d.AppendAndCheck(unit)
		streamed += len(unit)
	}
	if !tripped {
		t.Fatalf("repeating tool arguments never tripped the detector")
	}
	if streamed < ToolArgsRunawayMinBytes {
		t.Fatalf("tripped at %d bytes, before the %d-byte floor", streamed, ToolArgsRunawayMinBytes)
	}
	if streamed > ToolArgsRunawayMinBytes+ToolArgsRunawayCheckEveryBytes+len(unit) {
		t.Fatalf("tripped late at %d bytes", streamed)
	}
	if len(d.tail) > 2*ToolArgsRunawayTailBytes {
		t.Fatalf("detector tail grew unbounded: %d bytes", len(d.tail))
	}

	// One huge single-rune run trips too.
	if !DetectToolArgsRunaway(strings.Repeat(" ", 20*1024), 0) {
		t.Fatalf("whitespace runaway not detected")
	}
	// A unit longer than the cap (with no shorter inner period) is not reported.
	var long strings.Builder
	for i := 0; utf8.RuneCountInString(long.String()) <= 300; i++ {
		fmt.Fprintf(&long, "%d,", i)
	}
	if DetectToolArgsRunaway(strings.Repeat(long.String(), 80), 256) {
		t.Fatalf("unit above maxUnitRunes must not trip")
	}
}

func TestToolArgsRunawayDetector_LegitLargeArgsDoNotTrip(t *testing.T) {
	args := legitToolArgs(20 * 1024)
	if len(args) < 20*1024 {
		t.Fatalf("legit args too short: %d", len(args))
	}
	if DetectToolArgsRunaway(args, 0) {
		t.Fatalf("legit 20 KB arguments flagged as runaway")
	}
	var d toolArgsRunawayDetector
	// Stream in small, uneven chunks like a provider would.
	for i := 0; i < len(args); {
		j := min(len(args), i+37+i%23)
		if d.AppendAndCheck(args[i:j]) {
			t.Fatalf("legit arguments tripped the detector at byte %d", j)
		}
		i = j
	}

	// Reset gives the next tool call a fresh budget.
	d.Reset()
	if d.total != 0 || len(d.tail) != 0 {
		t.Fatalf("Reset left state: total=%d tail=%d", d.total, len(d.tail))
	}
}
