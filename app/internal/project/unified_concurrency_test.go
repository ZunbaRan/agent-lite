package project

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"agentlite/internal/memory"
)

// The tables of the team server that Shared uses; OpenShared adds its own.
const sharedTestSchema = `
CREATE TABLE users (uid TEXT PRIMARY KEY, handle TEXT NOT NULL UNIQUE, display_name TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active');
CREATE TABLE projects (id TEXT PRIMARY KEY, title TEXT NOT NULL, kind TEXT NOT NULL, created_by TEXT NOT NULL, created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL, archived_at INTEGER, change_seq INTEGER NOT NULL DEFAULT 0, prefix_rev TEXT NOT NULL DEFAULT '');
CREATE TABLE project_members (project_id TEXT NOT NULL, uid TEXT NOT NULL, role TEXT NOT NULL, added_by TEXT NOT NULL, added_at INTEGER NOT NULL,
	PRIMARY KEY (project_id, uid));
CREATE TABLE project_files (project_id TEXT NOT NULL, path TEXT NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL, type TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '', updated_by TEXT NOT NULL, updated_at INTEGER NOT NULL, change_seq INTEGER NOT NULL, deleted INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (project_id, path));
CREATE TABLE project_changes (project_id TEXT NOT NULL, seq INTEGER NOT NULL, at INTEGER NOT NULL, uid TEXT NOT NULL, op TEXT NOT NULL,
	path TEXT NOT NULL DEFAULT '', sha256 TEXT NOT NULL DEFAULT '');
CREATE TABLE proposals (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, author_uid TEXT NOT NULL, kind TEXT NOT NULL, target TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL, created_at INTEGER NOT NULL, decided_by TEXT, decided_at INTEGER);
CREATE TABLE snapshots (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, author_uid TEXT NOT NULL, title TEXT NOT NULL, msg_count INTEGER NOT NULL DEFAULT 0,
	sha256 TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, deleted_at INTEGER);
CREATE TABLE idempotency (uid TEXT NOT NULL, key TEXT NOT NULL, status INTEGER NOT NULL, body BLOB, at INTEGER NOT NULL, PRIMARY KEY (uid, key));
CREATE TABLE audit (at INTEGER NOT NULL, uid TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL, detail TEXT NOT NULL);
INSERT INTO users (uid, handle, display_name) VALUES ('u-ada', 'ada', 'Ada'), ('u-bob', 'bob', 'Bob'), ('u-vic', 'vic', 'Vic');`

var (
	ada = Actor{UID: "u-ada", Handle: "ada", DisplayName: "Ada"} // owner
	bob = Actor{UID: "u-bob", Handle: "bob", DisplayName: "Bob"} // editor
	vic = Actor{UID: "u-vic", Handle: "vic", DisplayName: "Vic"} // viewer
)

// testClock is a clock that tests move by hand.
type testClock struct{ unix atomic.Int64 }

func (c *testClock) now() time.Time          { return time.Unix(c.unix.Load(), 0) }
func (c *testClock) advance(d time.Duration) { c.unix.Add(int64(d / time.Second)) }

func newSharedForTest(t *testing.T) (*Shared, string, *testClock) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(sharedTestSchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	clock := &testClock{}
	clock.unix.Store(time.Date(2026, 11, 10, 6, 0, 0, 0, time.UTC).Unix())
	s, err := OpenShared(filepath.Join(t.TempDir(), "shared"), db, SharedOptions{Now: clock.now})
	if err != nil {
		t.Fatalf("OpenShared: %v", err)
	}
	inf, err := s.Create(ada, CreateInput{Title: "Launch", Kind: "product-dev", Description: "Ship it"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	for _, m := range []struct {
		uid  string
		role Role
	}{{bob.UID, RoleEditor}, {vic.UID, RoleViewer}} {
		if _, err := s.SetMember(ada, inf.ID, m.uid, m.role); err != nil {
			t.Fatalf("SetMember(%s): %v", m.uid, err)
		}
	}
	return s, inf.ID, clock
}

func readShared(t *testing.T, s *Shared, pid, rel string) (string, string) {
	t.Helper()
	b, sum, err := s.ReadFile(ada, pid, rel)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", rel, err)
	}
	return string(b), sum
}

func TestConcurrentMemoryAppendAndCompaction(t *testing.T) {
	const writers = 50
	s, pid, _ := newSharedForTest(t)

	var (
		wg       sync.WaitGroup
		appended atomic.Int64
		half     = make(chan struct{})
		errs     = make(chan error, writers+1)
		through  atomic.Uint64
	)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := ada
			if i%2 == 1 {
				a = bob
			}
			_, err := s.AppendMemoryEntry(a, pid, MemoryEntryInput{Text: fmt.Sprintf("lesson-%02d.", i), ThreadID: fmt.Sprintf("th-%d", i)})
			if err != nil {
				errs <- fmt.Errorf("append %d: %w", i, err)
			}
			if appended.Add(1) == writers/2 {
				close(half)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-half
		entries, _, err := s.ListMemoryEntries(ada, pid, 0)
		if err != nil || len(entries) == 0 {
			errs <- fmt.Errorf("list midway: %d entries, %w", len(entries), err)
			return
		}
		through.Store(entries[len(entries)-1].Seq)
		if err := s.CompactMemoryThrough(ada, pid, through.Load(), "SUMMARY of the first half"); err != nil {
			errs <- fmt.Errorf("compact: %w", err)
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err) // a version conflict would show up here
	}
	if t.Failed() {
		return
	}

	entries, c, err := s.ListMemoryEntries(vic, pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != writers || c.ThroughSeq != through.Load() {
		t.Fatalf("%d entries, compacted through %d; want %d and %d", len(entries), c.ThroughSeq, writers, through.Load())
	}
	// One more after the compaction, so there always is an uncompacted one.
	last, err := s.AppendMemoryEntry(bob, pid, MemoryEntryInput{Text: "lesson-last."})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := readShared(t, s, pid, MemoryFile)
	if strings.Count(body, "SUMMARY of the first half") != 1 {
		t.Fatalf("MEMORY.md does not have the summary once:\n%s", body)
	}
	for _, e := range append(entries, last) {
		if got, want := strings.Contains(body, e.Text), e.Seq > c.ThroughSeq; got != want {
			t.Errorf("entry %d (%s) in MEMORY.md: %v, want %v", e.Seq, e.Text, got, want)
		}
	}
	if strings.Index(body, "lesson-last.") > strings.Index(body, "SUMMARY") {
		t.Errorf("the newest entry comes after the summary:\n%s", body)
	}

	// A repeated key is the same entry; a viewer cannot write.
	first, err := s.AppendMemoryEntry(ada, pid, MemoryEntryInput{Text: "once", Key: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.AppendMemoryEntry(ada, pid, MemoryEntryInput{Text: "once", Key: "k1"})
	if err != nil || again.Seq != first.Seq {
		t.Fatalf("repeated key: entry %d, %v; want %d", again.Seq, err, first.Seq)
	}
	if _, err := s.AppendMemoryEntry(vic, pid, MemoryEntryInput{Text: "no"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer append: %v", err)
	}
}

func TestMemoryLogKeepsHandEditedFile(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	if _, err := s.PutFile(ada, pid, MemoryFile, []byte("# Old notes\n\n- deploy on Tuesdays\n"), ""); err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	if _, err := s.AppendMemoryEntry(bob, pid, MemoryEntryInput{Text: "never push to main", Pinned: true}); err != nil {
		t.Fatal(err)
	}
	body, _ := readShared(t, s, pid, MemoryFile)
	for _, want := range []string{"deploy on Tuesdays", "[PIN]", "@bob: never push to main"} {
		if strings.Count(body, want) != 1 {
			t.Errorf("MEMORY.md should have %q once:\n%s", want, body)
		}
	}
}

func TestTransactionalWorkItemClaimsAndOverlap(t *testing.T) {
	s, pid, clock := newSharedForTest(t)

	// ---- Two members at once: one winner ----
	type claim struct {
		who    Actor
		thread string
		res    ClaimResult
		err    error
	}
	claims := []*claim{{who: ada, thread: "th-ada"}, {who: bob, thread: "th-bob"}}
	var wg sync.WaitGroup
	for _, c := range claims {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.res, c.err = s.ClaimWorkItem(c.who, pid, "WI-1", c.thread, []string{"app/internal/shell"}, time.Hour)
		}()
	}
	wg.Wait()
	won, lost := claims[0], claims[1]
	if won.res.Conflict {
		won, lost = lost, won
	}
	if won.err != nil || lost.err != nil {
		t.Fatalf("claims: %v, %v", won.err, lost.err)
	}
	if won.res.Conflict || !lost.res.Conflict {
		t.Fatalf("want one winner: %+v / %+v", won.res, lost.res)
	}
	if lost.res.Holder != won.who.At() || lost.res.HolderThreadID != won.thread {
		t.Fatalf("the conflict names %q in %q, want %q in %q", lost.res.Holder, lost.res.HolderThreadID, won.who.At(), won.thread)
	}
	if won.res.Item.ClaimedBy != won.who.At() || won.res.Item.Status != WorkClaimed {
		t.Fatalf("winner's item: %+v", won.res.Item)
	}

	// The same member's other thread conflicts too; the same thread renews.
	if res, err := s.ClaimWorkItem(won.who, pid, "WI-1", "th-other", nil, time.Hour); err != nil || !res.Conflict {
		t.Fatalf("another thread of the holder: %+v, %v", res, err)
	}
	if res, err := s.ClaimWorkItem(won.who, pid, "WI-1", won.thread, nil, time.Hour); err != nil || res.Conflict || res.Item.ClaimEpoch != won.res.Item.ClaimEpoch {
		t.Fatalf("renewal: %+v, %v", res, err)
	}

	// ---- Overlapping paths warn, others do not ----
	res, err := s.ClaimOrCreateWorkItem(lost.who, pid, WorkItemInput{Title: "Rework the list", Touches: []string{"app/internal/shell/*.go"}}, lost.thread, time.Hour)
	if err != nil || res.Conflict {
		t.Fatalf("claim by title: %+v, %v", res, err)
	}
	if len(res.OverlapWarnings) != 1 || !strings.Contains(res.OverlapWarnings[0], "WI-1") || !strings.Contains(res.OverlapWarnings[0], won.who.At()) {
		t.Fatalf("overlap warnings: %q", res.OverlapWarnings)
	}
	res, err = s.ClaimWorkItem(lost.who, pid, "WI-3", lost.thread, []string{"docs/guide.md"}, time.Hour)
	if err != nil || len(res.OverlapWarnings) != 0 {
		t.Fatalf("unrelated claim: %+v, %v", res, err)
	}

	// ---- An expired lease can be taken over ----
	clock.advance(2 * time.Hour)
	res, err = s.ClaimWorkItem(lost.who, pid, "WI-1", lost.thread, nil, time.Hour)
	if err != nil || res.Conflict || res.Item.ClaimedBy != lost.who.At() || res.Item.ClaimEpoch != won.res.Item.ClaimEpoch+1 {
		t.Fatalf("reclaim after expiry: %+v, %v", res, err)
	}

	// ---- Release ----
	if _, err := s.ReleaseWorkItem(won.who, pid, "WI-1", won.thread, WorkDone); !errors.Is(err, ErrForbidden) {
		t.Fatalf("release by the previous holder: %v", err)
	}
	item, err := s.ReleaseWorkItem(lost.who, pid, "WI-1", lost.thread, WorkInReview)
	if err != nil || item.Status != WorkInReview {
		t.Fatalf("release: %+v, %v", item, err)
	}
	if _, err := s.ClaimWorkItem(vic, pid, "WI-9", "", nil, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer claim: %v", err)
	}
	items, err := s.ListWorkItems(vic, pid)
	if err != nil || len(items) != 3 {
		t.Fatalf("board: %d items, %v", len(items), err)
	}
}

func TestThreeWayMergeOverviewAndConflictProposal(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	const base = "# Launch\n\n## Goals\n\nShip in May.\n\n## Risks\n\nNone yet.\n"
	_, sum := readShared(t, s, pid, "OVERVIEW.md")
	first, err := s.PutOverview(ada, pid, base, sum)
	if err != nil {
		t.Fatalf("PutOverview: %v", err)
	}

	// ---- Different sections: both edits are kept ----
	top := strings.Replace(base, "Ship in May.", "Ship in June.", 1)
	bottom := strings.Replace(base, "None yet.", "The vendor is late.", 1)
	if res, err := s.PutOverview(ada, pid, top, first.SHA256); err != nil || res.Merged {
		t.Fatalf("first edit: %+v, %v", res, err)
	}
	res, err := s.PutOverview(bob, pid, bottom, first.SHA256)
	if err != nil || !res.Merged {
		t.Fatalf("second edit: %+v, %v", res, err)
	}
	want := strings.Replace(top, "None yet.", "The vendor is late.", 1)
	body, sum := readShared(t, s, pid, "OVERVIEW.md")
	if body != want || res.MergedContent != want || res.SHA256 != sum {
		t.Fatalf("merged page:\n%s\nwant:\n%s", body, want)
	}

	// ---- The same line: a conflict, and a proposal everybody sees ----
	july := strings.Replace(want, "Ship in June.", "Ship in July.", 1)
	august := strings.Replace(want, "Ship in June.", "Ship in August.", 1)
	if _, err := s.PutOverview(ada, pid, july, sum); err != nil {
		t.Fatal(err)
	}
	_, err = s.PutOverview(bob, pid, august, sum)
	var ce *ConflictError
	if !errors.Is(err, memory.ErrVersionConflict) || !errors.As(err, &ce) || ce.ProposalID == "" {
		t.Fatalf("colliding edit: %v", err)
	}
	if body, _ := readShared(t, s, pid, "OVERVIEW.md"); body != july {
		t.Fatalf("a colliding edit changed the page:\n%s", body)
	}
	props, err := s.Proposals(vic, pid, ProposalPending)
	if err != nil || len(props) != 1 {
		t.Fatalf("proposals: %+v, %v", props, err)
	}
	p := props[0]
	if p.ID != ce.ProposalID || p.Author.Handle != "bob" || p.Content != august || p.BaseHash != sum || !strings.Contains(p.Note, "needs_merge") {
		t.Fatalf("conflict proposal: %+v", p)
	}
	// Sending it again does not pile up proposals.
	if _, err := s.PutOverview(bob, pid, august, sum); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatal(err)
	}
	if props, _ = s.Proposals(ada, pid, ProposalPending); len(props) != 1 {
		t.Fatalf("%d proposals after a retry", len(props))
	}

	if _, err := os.Stat(filepath.Join(s.Root(), "_blobs", sum)); err != nil {
		t.Fatalf("the base version is not kept: %v", err)
	}
}

func TestMerge3Text(t *testing.T) {
	for _, c := range []struct {
		name, base, ours, theirs, want string
		clean                          bool
	}{
		{"unchanged", "a\nb\n", "a\nb\n", "a\nb\n", "a\nb\n", true},
		{"one side", "a\nb\n", "a\nb\n", "a\nc\n", "a\nc\n", true},
		{"both the same", "a\nb\n", "a\nx\n", "a\nx\n", "a\nx\n", true},
		{"apart", "1\n2\n3\n4\n5\n", "one\n2\n3\n4\n5\n", "1\n2\n3\n4\nfive\n", "one\n2\n3\n4\nfive\n", true},
		{"insert and delete", "1\n2\n3\n4\n5\n", "0\n1\n2\n3\n4\n5\n", "1\n2\n3\n5\n", "0\n1\n2\n3\n5\n", true},
		{"collision", "a\nb\nc\n", "a\nx\nc\n", "a\ny\nc\n", "", false},
		{"no common base", "", "x\n", "y\n", "", false},
	} {
		got, clean := Merge3Text(c.base, c.ours, c.theirs)
		if clean != c.clean || (clean && got != c.want) {
			t.Errorf("%s: %q, %v; want %q, %v", c.name, got, clean, c.want, c.clean)
		}
		if !clean && !(strings.Contains(got, mergeMarkOurs) && strings.Contains(got, mergeMarkTheirs)) {
			t.Errorf("%s: no conflict markers in %q", c.name, got)
		}
	}
}
