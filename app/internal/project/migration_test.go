package project

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"agentlite/internal/memory"
)

// openSharedForTest opens an empty shared store on a database of its own:
// another server.
func openSharedForTest(t *testing.T) *Shared {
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
	clock.unix.Store(time.Date(2026, 11, 10, 6, 0, 0, 0, time.UTC).Unix()) // the clock of newSharedForTest: leases stay comparable
	s, err := OpenShared(filepath.Join(t.TempDir(), "shared"), db, SharedOptions{Now: clock.now})
	if err != nil {
		t.Fatalf("OpenShared: %v", err)
	}
	return s
}

// sameJSON compares two values as they go over the wire, which is what a
// move has to preserve.
func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

type manifestRow struct {
	Path    string
	SHA     string
	Size    int64
	Seq     uint64
	Deleted bool
	By      string
}

func manifestOf(t *testing.T, s *Shared, a Actor, pid string) (uint64, []manifestRow) {
	t.Helper()
	res, err := s.Manifest(a, pid, 0)
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if res.Purged {
		t.Fatalf("the project reads as purged")
	}
	var rows []manifestRow
	for _, e := range res.Entries {
		rows = append(rows, manifestRow{e.Path, e.SHA256, e.Size, e.Seq, e.Deleted, e.UpdatedBy})
	}
	return res.Seq, rows
}

func TestMigrationBundleMovesAProjectAsItIs(t *testing.T) {
	lan, pid, _ := newSharedForTest(t)
	main := openSharedForTest(t)

	// A project with something of everything.
	if _, err := lan.PutFile(ada, pid, "deliverables/plan.md", []byte("plan v1\n"), ""); err != nil {
		t.Fatal(err)
	}
	gone, err := lan.PutFile(bob, pid, "deliverables/old.md", []byte("old\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lan.DeleteFile(bob, pid, "deliverables/old.md", gone.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := lan.ApplyTodoOp(bob, pid, NewTodoOp(TodoAdd, "", &Todo{Title: "Book the venue"})); err != nil {
		t.Fatal(err)
	}
	if _, err := lan.AppendMemoryEntry(bob, pid, MemoryEntryInput{Text: "The venue needs two weeks' notice."}); err != nil {
		t.Fatal(err)
	}
	if _, err := lan.UpsertWorkItem(ada, pid, WorkItemInput{ID: "wi-budget", Title: "Budget", Touches: []string{"deliverables/budget.md"}}); err != nil {
		t.Fatal(err)
	}
	mustPost(t, lan, bob, pid, RoomMessageInput{Body: "morning @ada"})
	asked := mustPost(t, lan, ada, pid, RoomMessageInput{Body: "@agent draft the plan", Touches: []string{"deliverables/plan.md"}})
	mustMove(t, lan, bob, pid, asked.TaskRun.ID, TaskRunRunning)

	if _, err := lan.ExportMigrationBundle(bob, pid); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an editor exported the project: %v", err)
	}
	first, err := lan.ExportMigrationBundle(ada, pid)
	if err != nil {
		t.Fatalf("ExportMigrationBundle: %v", err)
	}
	if first.ProjectID != pid || first.Version != MigrationBundleVersion || first.RoomSeq != 2 || first.ExportedBy != "@ada" {
		t.Fatalf("bundle header: %+v", first.Point())
	}
	lanSeq, lanRows := manifestOf(t, lan, ada, pid)
	if first.ChangeSeq != lanSeq {
		t.Fatalf("bundle change_seq %d, project %d", first.ChangeSeq, lanSeq)
	}
	// The bundle travels as JSON.
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var arrived MigrationBundle
	if err := json.Unmarshal(raw, &arrived); err != nil {
		t.Fatal(err)
	}

	// A bundle that was tampered with is refused, and leaves nothing behind.
	bad := arrived
	bad.Files = append([]MigrationFile{}, arrived.Files...)
	for i := range bad.Files {
		if bad.Files[i].Path == "deliverables/plan.md" {
			bad.Files[i].Data = []byte("plan v1, edited on the way\n")
		}
	}
	if _, err := main.ImportMigrationBundle(ada, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a bundle whose bytes do not match their hash: %v", err)
	}
	escape := arrived
	escape.Files = append([]MigrationFile{{Path: "../outside.md", SHA256: hashBytes(nil)}}, arrived.Files...)
	if _, err := main.ImportMigrationBundle(ada, escape); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a bundle with a path outside the project: %v", err)
	}
	if _, err := main.Info(ada, pid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused bundle left a project behind: %v", err)
	}

	// The project changes after the export: marking it as moved at the
	// export's point is refused, and nothing is marked.
	if _, err := lan.PutFile(bob, pid, "deliverables/late.md", []byte("written during the move\n"), ""); err != nil {
		t.Fatal(err)
	}
	redirect := ProjectMovedRedirect{MovedToServerID: "srv-main", MovedToURL: "https://main.example"}
	if err := lan.MarkProjectMovedAt(ada, pid, redirect, first.Point()); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("marking a project that changed since its export: %v", err)
	}
	if _, err := lan.Info(bob, pid); err != nil {
		t.Fatalf("a refused mark must leave the project in place: %v", err)
	}
	if _, err := main.ImportMigrationBundle(ada, arrived); err != nil {
		t.Fatalf("the first import: %v", err)
	}
	mustPost(t, lan, bob, pid, RoomMessageInput{Body: "one more thing"})
	second, err := lan.ExportMigrationBundle(ada, pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := lan.MarkProjectMovedAt(ada, pid, redirect, MigrationPoint{ChangeSeq: second.ChangeSeq, RoomSeq: first.RoomSeq}); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("marking a project whose room changed since its export: %v", err)
	}
	lanSeq, lanRows = manifestOf(t, lan, ada, pid)
	lanTodos, _ := lan.Todos(ada, pid)
	lanWork, _ := lan.ListWorkItems(ada, pid)
	lanMemory, lanCompaction, _ := lan.ListMemoryEntries(ada, pid, 0)
	lanRoom, _ := lan.RoomMessages(ada, pid, AllRooms, 0, 0)
	lanRuns, _ := lan.TaskRuns(ada, pid)

	// The newer export replaces the first import; somebody else's project
	// under that ID would not be replaced.
	if _, err := main.ImportMigrationBundle(bob, second); !errors.Is(err, ErrForbidden) {
		t.Fatalf("importing over a project one does not own: %v", err)
	}
	info, err := main.ImportMigrationBundle(ada, second)
	if err != nil {
		t.Fatalf("the second import: %v", err)
	}
	if info.ID != pid || info.MyRole != RoleOwner || info.Title != "Launch" || info.ChangeSeq != lanSeq {
		t.Fatalf("the imported project: %+v", info)
	}
	if _, err := main.ImportMigrationBundle(ada, arrived); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("an older bundle replaced a newer project: %v", err)
	}

	// Everything is as it was: same ID, same rows, same sequence numbers.
	mainSeq, mainRows := manifestOf(t, main, ada, pid)
	if mainSeq != lanSeq || !reflect.DeepEqual(mainRows, lanRows) {
		t.Fatalf("manifest after the move (seq %d, was %d):\n got %+v\nwant %+v", mainSeq, lanSeq, mainRows, lanRows)
	}
	for _, rel := range []string{"_meta/project.json", "deliverables/plan.md", "deliverables/late.md", "todos.json", MemoryFile} {
		want, wantSum := readShared(t, lan, pid, rel)
		data, sum, err := main.ReadFile(ada, pid, rel)
		if err != nil || string(data) != want || sum != wantSum {
			t.Fatalf("%s after the move: %v", rel, err)
		}
	}
	if _, _, err := main.ReadFile(ada, pid, "deliverables/old.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted file came back: %v", err)
	}
	if got, _ := main.Todos(ada, pid); !sameJSON(got, lanTodos) || len(got) != 1 {
		t.Fatalf("todos after the move: %+v", got)
	}
	if got, _ := main.ListWorkItems(ada, pid); !sameJSON(got, lanWork) || len(got) != 2 {
		t.Fatalf("work items after the move:\n got %+v\nwant %+v", got, lanWork)
	}
	gotMemory, gotCompaction, err := main.ListMemoryEntries(ada, pid, 0)
	if err != nil || len(gotMemory) != len(lanMemory) || len(gotMemory) != 1 || gotMemory[0].Text != lanMemory[0].Text ||
		gotMemory[0].Author != "@bob" || gotMemory[0].ID != lanMemory[0].ID || gotCompaction.Summary != lanCompaction.Summary {
		t.Fatalf("memory after the move: %+v, %v", gotMemory, err)
	}
	if got, _ := main.RoomMessages(ada, pid, AllRooms, 0, 0); !sameJSON(got, lanRoom) || len(got) != 3 {
		t.Fatalf("room after the move:\n got %+v\nwant %+v", got, lanRoom)
	}
	// Assignment is scoped to the source server's member IDs. It is not
	// part of the exported public task, even when handles happen to match.
	if len(lanRuns) != 1 || lanRuns[0].Assignee != ada.UID || !lanRuns[0].AssignedToMe || lanRuns[0].AssigneeHandle != ada.Handle {
		t.Fatalf("source assignment: %+v", lanRuns)
	}
	lanRuns[0].Assignee, lanRuns[0].AssigneeHandle, lanRuns[0].AssignedToMe = "", "", false
	if got, _ := main.TaskRuns(ada, pid); !sameJSON(got, lanRuns) || len(got) != 1 || got[0].Status != TaskRunRunning {
		t.Fatalf("task runs after the move:\n got %+v\nwant %+v", got, lanRuns)
	}
	// Nobody is let in by a handle: the other members need an invite.
	if _, err := main.Info(bob, pid); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a member was matched by handle on the new server: %v", err)
	}

	// Marked at the export's point, the old server sends everybody on.
	if err := lan.MarkProjectMovedAt(bob, pid, redirect, second.Point()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an editor marked the project as moved: %v", err)
	}
	if err := lan.MarkProjectMoved(ada, pid, ProjectMovedRedirect{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a move to nowhere: %v", err)
	}
	if err := lan.MarkProjectMovedAt(ada, pid, redirect, second.Point()); err != nil {
		t.Fatalf("MarkProjectMovedAt: %v", err)
	}
	var moved *MovedError
	_, err = lan.Info(bob, pid)
	if !errors.As(err, &moved) || !errors.Is(err, ErrGone) || moved.Redirect.MovedToServerID != "srv-main" ||
		moved.Redirect.ProjectID != pid || moved.Redirect.MovedToURL != "https://main.example" || moved.Redirect.MovedAt.IsZero() {
		t.Fatalf("Info of a moved project: %v", err)
	}
	if res, err := lan.Manifest(bob, pid, 0); !errors.As(err, &moved) || res.Purged {
		t.Fatalf("the manifest of a moved project must say moved, not purged: %+v, %v", res, err)
	}
	if _, err := lan.PutFile(bob, pid, "deliverables/too-late.md", []byte("x"), ""); !errors.As(err, &moved) {
		t.Fatalf("a write to a moved project: %v", err)
	}
	if _, err := lan.PostRoomMessage(bob, pid, RoomMessageInput{Body: "anyone?"}); !errors.As(err, &moved) {
		t.Fatalf("a message to a moved project: %v", err)
	}
	if list, _ := lan.List(ada, true); len(list) != 0 {
		t.Fatalf("a moved project is still listed: %d", len(list))
	}
	if to, ok := lan.MovedTo(pid); !ok || to.MovedToServerID != "srv-main" {
		t.Fatalf("MovedTo = %+v, %v", to, ok)
	}
	// Its owner can still export it, and mark it again.
	if _, err := lan.ExportMigrationBundle(ada, pid); err != nil {
		t.Fatalf("exporting a moved project: %v", err)
	}
	if err := lan.MarkProjectMoved(ada, pid, ProjectMovedRedirect{MovedToServerID: "srv-other"}); err != nil {
		t.Fatalf("marking again: %v", err)
	}
	if to, _ := lan.MovedTo(pid); to.MovedToServerID != "srv-other" {
		t.Fatalf("the redirect was not replaced: %+v", to)
	}

	// On the new server the project goes on where it was.
	res, err := main.PutFile(ada, pid, "deliverables/plan.md", []byte("plan v2\n"), hashBytes([]byte("plan v1\n")))
	if err != nil || res.Seq != lanSeq+1 {
		t.Fatalf("the first write after the move: %+v, %v", res, err)
	}
	next := mustPost(t, main, ada, pid, RoomMessageInput{Body: "we are on the main server now"})
	if next.Message.Seq != 4 {
		t.Fatalf("the room's sequence after the move: %d", next.Message.Seq)
	}
	if got := mustMove(t, main, ada, pid, asked.TaskRun.ID, TaskRunLanded); got.Status != TaskRunLanded {
		t.Fatalf("a run that moved with its lease lands on the new server: %+v", got)
	}
}
