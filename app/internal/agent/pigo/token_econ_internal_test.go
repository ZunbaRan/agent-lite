package pigo

import (
	"strings"
	"testing"
	"unicode/utf8"

	"pi-go/pkg/session"
)

func TestPatchCompactionSummary_ArchiveLineEvenWhenAnchorsMatched(t *testing.T) {
	summary := "## Goal\nFix app/internal/payments/settlement.go for [project:aurora-ledger].\n"
	anchors := compactionAnchors{
		FilePaths: []string{"app/internal/payments/settlement.go"},
	}
	archive := "/tmp/sess/compaction_archive/compact-1.md"

	patched, footer := patchCompactionSummary(summary, anchors, archive)
	if footer == "" {
		t.Fatalf("expected a footer carrying the archive path, got none")
	}
	if !strings.Contains(patched, compactionArchiveLinePrefix+archive) {
		t.Fatalf("patched summary lacks archive line:\n%s", patched)
	}
	if strings.Contains(patched, "- Files: ") {
		t.Fatalf("anchor already in summary must not be repeated:\n%s", patched)
	}
	if !strings.HasPrefix(patched, "## Goal\nFix app/internal/payments/settlement.go") {
		t.Fatalf("original summary body was not kept:\n%s", patched)
	}
}

func TestPatchCompactionSummary_NothingToAddLeavesSummary(t *testing.T) {
	summary := "## Goal\nAll good."
	patched, footer := patchCompactionSummary(summary, compactionAnchors{}, "")
	if footer != "" || patched != summary {
		t.Fatalf("expected unchanged summary, got footer=%q patched=%q", footer, patched)
	}
}

func TestPatchCompactionSummary_RepatchKeepsSingleFooterWithLatestArchive(t *testing.T) {
	anchors := compactionAnchors{
		FilePaths: []string{"app/internal/payments/settlement.go"},
		OpenItems: []string{"- [ ] Enforce idempotency key uniqueness"},
	}
	first, _ := patchCompactionSummary("## Goal\nRefactor payment module.", anchors, "/a/compact-1.md")

	// The next compaction's summary carries the earlier footer forward plus
	// new content after it.
	second := first + "\n\n## Progress\n- Wrote the migration."
	patched, footer := patchCompactionSummary(second, anchors, "/a/compact-2.md")
	if footer == "" {
		t.Fatalf("expected a footer on re-patch")
	}
	if n := strings.Count(patched, compactionFooterHeader); n != 1 {
		t.Fatalf("want exactly one footer, got %d:\n%s", n, patched)
	}
	if strings.Contains(patched, "/a/compact-1.md") {
		t.Fatalf("stale archive path survived re-patch:\n%s", patched)
	}
	if !strings.Contains(patched, compactionArchiveLinePrefix+"/a/compact-2.md") {
		t.Fatalf("latest archive path missing:\n%s", patched)
	}
	// Anchors that only lived in the stale footer are re-added.
	if !strings.Contains(patched, "- Files: app/internal/payments/settlement.go") {
		t.Fatalf("anchor from stale footer was dropped:\n%s", patched)
	}
	if !strings.Contains(patched, "## Progress\n- Wrote the migration.") {
		t.Fatalf("summary content after the stale footer was lost:\n%s", patched)
	}
	if !strings.HasSuffix(patched, footer) {
		t.Fatalf("fresh footer must close the summary:\n%s", patched)
	}

	// A third pass stays stable.
	third, _ := patchCompactionSummary(patched, anchors, "/a/compact-3.md")
	if n := strings.Count(third, compactionFooterHeader); n != 1 {
		t.Fatalf("third pass: want exactly one footer, got %d:\n%s", n, third)
	}
	if strings.Count(third, compactionArchiveLinePrefix) != 1 || !strings.Contains(third, "/a/compact-3.md") {
		t.Fatalf("third pass: want one archive line for compact-3:\n%s", third)
	}
}

func TestStripCompactionGapFooter_KeepsUnrelatedBullets(t *testing.T) {
	in := "Body\n\n[Key Context Preserved]\n- Files: a/b.go\n- Lossless archive: /x.md\n- Next: ship it"
	got := stripCompactionGapFooter(in)
	want := "Body\n\n- Next: ship it"
	if got != want {
		t.Fatalf("stripCompactionGapFooter = %q, want %q", got, want)
	}
}

func TestTruncateRunes_CJKStaysValidUTF8(t *testing.T) {
	item := strings.Repeat("修复支付模块", 40) // 240 runes, 720 bytes
	got := truncateRunes(item, compactionOpenItemMaxRunes)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated item is not valid UTF-8: %q", got)
	}
	if n := utf8.RuneCountInString(got); n != compactionOpenItemMaxRunes+1 {
		t.Fatalf("rune count = %d, want %d (limit + ellipsis)", n, compactionOpenItemMaxRunes+1)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("truncated item lacks ellipsis: %q", got)
	}
	if short := truncateRunes("短任务", compactionOpenItemMaxRunes); short != "短任务" {
		t.Fatalf("short item changed: %q", short)
	}
	if exact := truncateRunes("一二三", 3); exact != "一二三" {
		t.Fatalf("item at the limit changed: %q", exact)
	}
}

func TestExtractCompactionAnchors_CJKOpenItemRuneSafe(t *testing.T) {
	long := "TODO: " + strings.Repeat("确认幂等键唯一性", 30) // > 140 runes
	branch := []session.Entry{{
		ID:      "c1",
		Type:    session.EntryTypeCompaction,
		Summary: "## Open\n" + long + "\n",
	}}
	anchors := extractCompactionAnchors(branch)
	if len(anchors.OpenItems) != 1 {
		t.Fatalf("want 1 open item, got %v", anchors.OpenItems)
	}
	item := anchors.OpenItems[0]
	if !utf8.ValidString(item) {
		t.Fatalf("open item is not valid UTF-8: %q", item)
	}
	if n := utf8.RuneCountInString(item); n != compactionOpenItemMaxRunes+1 {
		t.Fatalf("open item rune count = %d, want %d", n, compactionOpenItemMaxRunes+1)
	}
}
