package project

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/memory"
)

// Moving a Team Project from one server to another: from the LAN host on a
// member's laptop, where it started, to the Dedicated Server.
//
// The owner exports the project from the old server as a bundle, imports the
// bundle into the new one, and marks the project as moved on the old one.
// The bundle carries the project as it is: the same ID, the same files with
// the same hashes and sequence numbers, the same change sequence, and the
// rows that live in the database (claim board, memory log, room messages,
// task runs, snapshot and proposal records). A replica therefore needs no
// new download: it changes the server it talks to and goes on from the
// sequence it had.
//
// From then on the old server answers every request for the project with 410
// and a ProjectMovedRedirect. Marking is conditional on the project being as
// it was exported, so a write that arrived in between is not lost: the mark
// is refused and the move is done again from a fresh export.

// ProjectMovedRedirect says where a Team Project went. It is a hint, not a
// credential: a device follows it only to a server it is already connected
// to, with the address and the token it already has for that server.
type ProjectMovedRedirect struct {
	ProjectID       string    `json:"project_id"`
	FromServerID    string    `json:"from_server_id,omitempty"`
	MovedToServerID string    `json:"moved_to_server_id"`
	MovedToURL      string    `json:"moved_to_url,omitempty"`
	TLSFingerprint  string    `json:"tls_fingerprint,omitempty"`
	MovedAt         time.Time `json:"moved_at"`
}

// MovedError is the error for a Team Project that moved to another server.
// It is an ErrGone that knows where the project went.
type MovedError struct {
	Redirect ProjectMovedRedirect
}

func (e *MovedError) Error() string {
	if e == nil {
		return ""
	}
	where := e.Redirect.MovedToURL
	if where == "" {
		where = e.Redirect.MovedToServerID
	}
	return fmt.Sprintf("project: team project %s moved to another server (%s)", e.Redirect.ProjectID, where)
}

// Unwrap makes errors.Is(err, ErrGone) true: for anyone who does not look
// closer, a project that moved is gone from this server.
func (e *MovedError) Unwrap() error { return ErrGone }

// MovedDetail is the "data" (and the error's "details") of a 410 answer for
// a project that moved.
type MovedDetail struct {
	MovedTo ProjectMovedRedirect `json:"moved_to"`
}

// MigrationBundleVersion is the bundle format this build writes and reads.
const MigrationBundleVersion = 1

// MigrationFile is one manifest row of a bundle, with the file's bytes
// unless the row is a deletion.
type MigrationFile struct {
	Path      string    `json:"path"`
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	Type      string    `json:"type,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	Seq       uint64    `json:"seq"`
	Deleted   bool      `json:"deleted,omitempty"`
	Data      []byte    `json:"data,omitempty"`
}

// MigrationMember is a member of the exported project. PersonID is the
// passport identity, the only thing a member is recognised by on another
// server; a handle is not, since two servers give out handles on their own.
type MigrationMember struct {
	Handle      string `json:"handle"`
	DisplayName string `json:"display_name,omitempty"`
	PersonID    string `json:"person_id,omitempty"`
	Role        Role   `json:"role"`
}

// MigrationRecord is a row of the snapshot or proposal index. The content of
// a snapshot or a proposal is a file of the project and travels as one.
type MigrationRecord struct {
	ID        string `json:"id"`
	Author    string `json:"author,omitempty"` // handle
	Title     string `json:"title,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Target    string `json:"target,omitempty"`
	Status    string `json:"status,omitempty"`
	MsgCount  int    `json:"msg_count,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	CreatedAt int64  `json:"created_at"`
	DecidedBy string `json:"decided_by,omitempty"` // handle
	DecidedAt int64  `json:"decided_at,omitempty"`
	DeletedAt int64  `json:"deleted_at,omitempty"`
}

// MigrationBundle is a Team Project in transit between two servers.
type MigrationBundle struct {
	Version        int       `json:"version"`
	ProjectID      string    `json:"project_id"`
	FromServerID   string    `json:"from_server_id,omitempty"`
	FromServerName string    `json:"from_server_name,omitempty"`
	ExportedBy     string    `json:"exported_by,omitempty"` // @handle
	ExportedAt     time.Time `json:"exported_at"`

	Title     string `json:"title"`
	Kind      string `json:"kind"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	ChangeSeq uint64 `json:"change_seq"`
	RoomSeq   int64  `json:"room_seq"` // the last room message's sequence

	Files       []MigrationFile   `json:"files"`
	Automations []byte            `json:"automations,omitempty"` // automations.json, which is not part of the shared tree
	Members     []MigrationMember `json:"members,omitempty"`

	WorkItems        []WorkItem        `json:"work_items,omitempty"`
	Memory           []MemoryEntry     `json:"memory,omitempty"`
	MemoryCompaction MemoryCompaction  `json:"memory_compaction"`
	RoomMessages     []RoomMessage     `json:"room_messages,omitempty"`
	TaskRuns         []TaskRun         `json:"task_runs,omitempty"`
	Snapshots        []MigrationRecord `json:"snapshots,omitempty"`
	Proposals        []MigrationRecord `json:"proposals,omitempty"`
}

// MigrationPoint is the state of a project an export was taken at. Marking
// the project as moved can be made conditional on it.
type MigrationPoint struct {
	ChangeSeq uint64
	RoomSeq   int64
}

// Point returns the state the bundle was exported at.
func (b MigrationBundle) Point() MigrationPoint {
	return MigrationPoint{ChangeSeq: b.ChangeSeq, RoomSeq: b.RoomSeq}
}

// migrationSchema is applied by OpenShared.
const migrationSchema = `
CREATE TABLE IF NOT EXISTS project_moves (
	project_id    TEXT PRIMARY KEY,
	redirect_json TEXT NOT NULL,
	moved_at      INTEGER NOT NULL
);`

// ---------- The server's side ----------

// movedTo returns where the project went, if it was marked as moved.
func (s *Shared) movedTo(pid string) (ProjectMovedRedirect, bool) {
	var raw string
	if err := s.db.QueryRow(`SELECT redirect_json FROM project_moves WHERE project_id = ?`, pid).Scan(&raw); err != nil {
		return ProjectMovedRedirect{}, false
	}
	var redir ProjectMovedRedirect
	if json.Unmarshal([]byte(raw), &redir) != nil || redir.MovedToServerID == "" {
		return ProjectMovedRedirect{}, false
	}
	return redir, true
}

// MovedTo returns where a project went, for the server's own use.
func (s *Shared) MovedTo(pid string) (ProjectMovedRedirect, bool) {
	s.lock()
	defer s.unlock()
	return s.movedTo(memory.SanitizeSlug(pid))
}

// ownedRow resolves a project for one of its owners without the checks of
// access: a project that was marked as moved can still be exported and
// marked again by its owner.
func (s *Shared) ownedRow(a Actor, pid, what string) (projectRow, error) {
	r, err := s.row(memory.SanitizeSlug(pid))
	if err != nil {
		return projectRow{}, err
	}
	if role, ok := s.roleOf(r.id, a.UID); !ok || !role.CanManage() || a.guest != "" {
		return projectRow{}, fmt.Errorf("%w: only an owner of %s can %s it", ErrForbidden, r.id, what)
	}
	if s.purged(r.id) {
		return projectRow{}, ErrGone
	}
	return r, nil
}

func (s *Shared) roomSeq(pid string) (int64, error) {
	var seq int64
	err := s.db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM project_room_messages WHERE project_id = ?`, pid).Scan(&seq)
	return seq, err
}

// handleOf returns a user's handle, or "" for a user this server does not
// know.
func (s *Shared) handleOf(uid string) string {
	var h string
	_ = s.db.QueryRow(`SELECT handle FROM users WHERE uid = ?`, uid).Scan(&h)
	return h
}

// personIDs returns the passport identity of each given user. A database
// whose users have none (an older server) gives an empty map.
func (s *Shared) personIDs(uids []string) map[string]string {
	out := map[string]string{}
	for _, uid := range uids {
		var pid sql.NullString
		if err := s.db.QueryRow(`SELECT person_id FROM users WHERE uid = ?`, uid).Scan(&pid); err != nil {
			continue // no such column, or no such user
		}
		if v := strings.TrimSpace(pid.String); v != "" {
			out[uid] = v
		}
	}
	return out
}

// ExportMigrationBundle returns a Team Project as a bundle another server
// can import. Owner only. It changes nothing: the project stays as it is
// until MarkProjectMoved.
func (s *Shared) ExportMigrationBundle(a Actor, pid string) (MigrationBundle, error) {
	s.lock()
	defer s.unlock()
	r, err := s.ownedRow(a, pid, "move")
	if err != nil {
		return MigrationBundle{}, err
	}
	if r.archived {
		return MigrationBundle{}, fmt.Errorf("%w: %s is archived; restore it before moving it", ErrInvalid, r.id)
	}
	// What changed on disk without a write through this store is part of
	// the project too.
	if _, err := s.record(r, a.UID, a.At()); err != nil {
		return MigrationBundle{}, err
	}
	if r, err = s.row(r.id); err != nil {
		return MigrationBundle{}, err
	}
	dir := s.dir(r)
	b := MigrationBundle{
		Version: MigrationBundleVersion, ProjectID: r.id, ExportedBy: a.At(), ExportedAt: s.now().UTC(),
		Title: r.title, Kind: r.kind, CreatedAt: r.createdAt, UpdatedAt: r.updatedAt, ChangeSeq: r.seq,
		Files: []MigrationFile{},
	}

	rows, err := s.db.Query(`SELECT path, sha256, size, type, summary, updated_by, updated_at, change_seq, deleted
		FROM project_files WHERE project_id = ? ORDER BY change_seq, path`, r.id)
	if err != nil {
		return MigrationBundle{}, err
	}
	for rows.Next() {
		var f MigrationFile
		var at int64
		var del int
		if err := rows.Scan(&f.Path, &f.SHA256, &f.Size, &f.Type, &f.Summary, &f.UpdatedBy, &at, &f.Seq, &del); err != nil {
			rows.Close()
			return MigrationBundle{}, err
		}
		f.UpdatedAt, f.Deleted = time.Unix(at, 0).UTC(), del != 0
		b.Files = append(b.Files, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return MigrationBundle{}, err
	}
	for i := range b.Files {
		f := &b.Files[i]
		if f.Deleted {
			continue
		}
		abs, err := safeJoin(dir, f.Path)
		if err != nil {
			return MigrationBundle{}, err
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return MigrationBundle{}, fmt.Errorf("project: export %s: %w", f.Path, err)
		}
		if hashBytes(data) != f.SHA256 {
			return MigrationBundle{}, fmt.Errorf("%w: %s changed while the project was exported; try again", memory.ErrVersionConflict, f.Path)
		}
		f.Data = data
	}
	if data, err := os.ReadFile(filepath.Join(dir, AutomationsFile)); err == nil {
		b.Automations = data
	}

	members, err := s.members(r.id)
	if err != nil {
		return MigrationBundle{}, err
	}
	uids := make([]string, 0, len(members))
	for _, m := range members {
		uids = append(uids, m.UID)
	}
	persons := s.personIDs(uids)
	for _, m := range members {
		b.Members = append(b.Members, MigrationMember{Handle: m.Handle, DisplayName: m.DisplayName, PersonID: persons[m.UID], Role: m.Role})
	}

	wrows, err := s.db.Query(`SELECT `+workColumns+` FROM project_work_items WHERE project_id = ? ORDER BY id`, r.id)
	if err != nil {
		return MigrationBundle{}, err
	}
	if b.WorkItems, err = scanWorkRows(wrows); err != nil {
		return MigrationBundle{}, err
	}
	if b.Memory, err = s.memoryEntries(`project_id = ?`, r.id); err != nil {
		return MigrationBundle{}, err
	}
	if b.MemoryCompaction, err = s.memoryCompaction(r.id); err != nil {
		return MigrationBundle{}, err
	}
	mrows, err := s.db.Query(`SELECT `+roomMessageColumns+` FROM project_room_messages WHERE project_id = ? ORDER BY seq`, r.id)
	if err != nil {
		return MigrationBundle{}, err
	}
	if b.RoomMessages, err = scanRoomMessages(mrows); err != nil {
		return MigrationBundle{}, err
	}
	if n := len(b.RoomMessages); n > 0 {
		b.RoomSeq = b.RoomMessages[n-1].Seq
	}
	trows, err := s.db.Query(`SELECT `+taskRunColumns+` FROM project_task_runs WHERE project_id = ? ORDER BY created_at, source_msg_seq, id`, r.id)
	if err != nil {
		return MigrationBundle{}, err
	}
	if b.TaskRuns, err = scanTaskRuns(trows); err != nil {
		return MigrationBundle{}, err
	}
	if b.Snapshots, b.Proposals, err = s.exportRecords(r.id); err != nil {
		return MigrationBundle{}, err
	}
	return b, nil
}

// exportRecords reads the snapshot and proposal index of a project. The
// authors are written as handles: a user ID means nothing elsewhere.
func (s *Shared) exportRecords(pid string) (snaps, props []MigrationRecord, err error) {
	type raw struct {
		rec              MigrationRecord
		author, decider  string
		decided, deleted sql.NullInt64
	}
	var list []raw
	rows, err := s.db.Query(`SELECT id, author_uid, title, msg_count, sha256, created_at, deleted_at FROM snapshots WHERE project_id = ? ORDER BY created_at, id`, pid)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var x raw
		if err := rows.Scan(&x.rec.ID, &x.author, &x.rec.Title, &x.rec.MsgCount, &x.rec.SHA256, &x.rec.CreatedAt, &x.deleted); err != nil {
			rows.Close()
			return nil, nil, err
		}
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for _, x := range list {
		x.rec.Author, x.rec.DeletedAt = s.handleOf(x.author), x.deleted.Int64
		snaps = append(snaps, x.rec)
	}

	list = nil
	rows, err = s.db.Query(`SELECT id, author_uid, kind, target, status, created_at, decided_by, decided_at FROM proposals WHERE project_id = ? ORDER BY created_at, id`, pid)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var x raw
		var decider sql.NullString
		if err := rows.Scan(&x.rec.ID, &x.author, &x.rec.Kind, &x.rec.Target, &x.rec.Status, &x.rec.CreatedAt, &decider, &x.decided); err != nil {
			rows.Close()
			return nil, nil, err
		}
		x.decider = decider.String
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for _, x := range list {
		x.rec.Author, x.rec.DecidedAt = s.handleOf(x.author), x.decided.Int64
		if x.decider != "" {
			x.rec.DecidedBy = s.handleOf(x.decider)
		}
		props = append(props, x.rec)
	}
	return snaps, props, nil
}

// uidOfHandle returns the user with this handle on this server, or fallback.
func (s *Shared) uidOfHandle(handle, fallback string) string {
	var uid string
	if handle == "" || s.db.QueryRow(`SELECT uid FROM users WHERE handle = ?`, handle).Scan(&uid) != nil || uid == "" {
		return fallback
	}
	return uid
}

// ImportMigrationBundle creates the bundle's project on this server, under
// the ID it had, owned by the caller. Files keep their hashes and sequence
// numbers and the project its change sequence, so the replicas of the old
// server carry on from where they were.
//
// Of the old server's members, those this server knows by their passport
// identity become members here with the role they had; the others need an
// invite. Nobody is matched by handle.
//
// A project with this ID that is already here is replaced only when it is an
// earlier import of the same project by the same owner and nothing was
// written to it since: that is the second attempt of a move, taken from a
// newer export.
func (s *Shared) ImportMigrationBundle(a Actor, b MigrationBundle) (Info, error) {
	s.lock()
	defer s.unlock()
	if b.Version != MigrationBundleVersion {
		return Info{}, fmt.Errorf("%w: unknown migration bundle version %d", ErrInvalid, b.Version)
	}
	pid := memory.SanitizeSlug(b.ProjectID)
	if pid != b.ProjectID || !TeamProjectID(pid) {
		return Info{}, fmt.Errorf("%w: %q is not a Team Project id", ErrInvalid, b.ProjectID)
	}
	if strings.TrimSpace(a.UID) == "" || a.guest != "" || a.system {
		return Info{}, ErrForbidden
	}
	if strings.TrimSpace(b.Title) == "" {
		return Info{}, fmt.Errorf("%w: a project needs a title", ErrInvalid)
	}
	// Check every file before anything is written.
	type put struct {
		rel  string
		data []byte
	}
	var puts []put
	dir := filepath.Join(s.root, "projects", pid)
	seen := map[string]bool{}
	for _, f := range b.Files {
		rel, err := cleanRelPath(f.Path)
		if err != nil || rel != f.Path || !SharedPath(rel) {
			return Info{}, fmt.Errorf("%w: the bundle holds a path that is not part of a project: %q", ErrInvalid, f.Path)
		}
		if seen[rel] {
			return Info{}, fmt.Errorf("%w: the bundle lists %s twice", ErrInvalid, rel)
		}
		seen[rel] = true
		if f.Seq > b.ChangeSeq {
			return Info{}, fmt.Errorf("%w: %s is newer than the bundle's change sequence", ErrInvalid, rel)
		}
		if f.Deleted {
			continue
		}
		if hashBytes(f.Data) != f.SHA256 || int64(len(f.Data)) != f.Size {
			return Info{}, fmt.Errorf("%w: the bytes of %s do not match its hash", ErrInvalid, rel)
		}
		puts = append(puts, put{rel: rel, data: f.Data})
	}

	if old, err := s.row(pid); err == nil {
		role, member := s.roleOf(pid, a.UID)
		switch {
		case s.purged(pid):
			return Info{}, fmt.Errorf("%w: %s was purged on this server and cannot come back under the same id", ErrInvalid, pid)
		case !member || !role.CanManage():
			return Info{}, fmt.Errorf("%w: this server already has a project %s, and you do not own it", ErrForbidden, pid)
		case old.seq > b.ChangeSeq:
			return Info{}, fmt.Errorf("%w: %s on this server is newer than the bundle", memory.ErrVersionConflict, pid)
		}
		if seq, err := s.roomSeq(pid); err != nil {
			return Info{}, err
		} else if seq > b.RoomSeq {
			return Info{}, fmt.Errorf("%w: the room of %s on this server is newer than the bundle", memory.ErrVersionConflict, pid)
		}
		if err := s.dropImported(pid); err != nil {
			return Info{}, err
		}
	} else if !errors.Is(err, ErrNotFound) {
		return Info{}, err
	}

	fail := func(err error) (Info, error) {
		_ = os.RemoveAll(dir)
		delete(s.stats, pid)
		return Info{}, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "_meta"), 0o700); err != nil {
		return fail(err)
	}
	for _, p := range puts {
		abs, err := safeJoin(dir, p.rel)
		if err != nil {
			return fail(invalid(err))
		}
		if err := writeFileAtomic(abs, p.data); err != nil {
			return fail(err)
		}
	}
	if len(b.Automations) > 0 {
		if err := writeFileAtomic(filepath.Join(dir, AutomationsFile), b.Automations); err != nil {
			return fail(err)
		}
	}
	if !seen["_meta/project.json"] {
		// A bundle without the header: write one, as for a new project.
		if err := s.writeMeta(dir, func(m *memory.ProjectMeta) {
			m.ID, m.Title, m.Kind = pid, b.Title, b.Kind
		}); err != nil {
			return fail(err)
		}
	}

	// Members this server knows by passport identity.
	type member struct {
		uid  string
		role Role
	}
	joined := []member{{a.UID, RoleOwner}}
	for _, m := range b.Members {
		if m.PersonID == "" {
			continue
		}
		role, ok := ParseRole(string(m.Role))
		if !ok {
			continue
		}
		var uid string
		if err := s.db.QueryRow(`SELECT uid FROM users WHERE person_id = ?`, m.PersonID).Scan(&uid); err != nil || uid == "" || uid == a.UID {
			continue
		}
		joined = append(joined, member{uid, role})
	}
	author := func(handle string) string { return s.uidOfHandle(handle, a.UID) }
	type recordRow struct {
		rec             MigrationRecord
		author, decider string
	}
	var snaps, props []recordRow
	for _, rec := range b.Snapshots {
		snaps = append(snaps, recordRow{rec: rec, author: author(rec.Author)})
	}
	for _, rec := range b.Proposals {
		row := recordRow{rec: rec, author: author(rec.Author)}
		if rec.DecidedBy != "" {
			row.decider = author(rec.DecidedBy)
		}
		props = append(props, row)
	}
	memorySHA := b.MemoryCompaction.renderedSHA
	for _, f := range b.Files {
		if f.Path == MemoryFile && !f.Deleted {
			memorySHA = f.SHA256 // the file is the log's own rendering
		}
	}

	now := s.now().Unix()
	created, updated := b.CreatedAt, b.UpdatedAt
	if created <= 0 {
		created = now
	}
	if updated <= 0 {
		updated = now
	}
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects (id, title, kind, created_by, created_at, updated_at, change_seq) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			pid, strings.TrimSpace(b.Title), strings.TrimSpace(b.Kind), a.UID, created, updated, b.ChangeSeq); err != nil {
			return err
		}
		for _, m := range joined {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO project_members (project_id, uid, role, added_by, added_at) VALUES (?, ?, ?, ?, ?)`,
				pid, m.uid, string(m.role), a.UID, now); err != nil {
				return err
			}
		}
		for _, f := range b.Files {
			del := 0
			if f.Deleted {
				del = 1
			}
			if _, err := tx.Exec(`INSERT INTO project_files (project_id, path, sha256, size, type, summary, updated_by, updated_at, change_seq, deleted)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				pid, f.Path, f.SHA256, f.Size, f.Type, f.Summary, f.UpdatedBy, f.UpdatedAt.Unix(), f.Seq, del); err != nil {
				return err
			}
		}
		// The feed of the old server stays there. One row says where this
		// one starts.
		if _, err := tx.Exec(`INSERT INTO project_changes (project_id, seq, at, uid, op, path, sha256) VALUES (?, ?, ?, ?, 'meta', 'migrated', '')`,
			pid, b.ChangeSeq, now, a.UID); err != nil {
			return err
		}
		for _, w := range b.WorkItems {
			if _, err := cleanWorkID(w.ID); err != nil {
				continue
			}
			w.ProjectID = pid
			if err := saveWorkTx(tx, w); err != nil {
				return err
			}
		}
		// The memory log numbers its entries across all projects, so they
		// get new numbers here, in the order they had.
		var through uint64
		for _, e := range b.Memory {
			pinned := 0
			if e.Pinned {
				pinned = 1
			}
			res, err := tx.Exec(`INSERT INTO project_memory_entries (id, project_id, author, thread_id, kind, text, pinned, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				e.ID, pid, e.Author, e.ThreadID, e.Kind, e.Text, pinned, e.CreatedAt.Unix())
			if err != nil {
				return err
			}
			if e.Seq <= b.MemoryCompaction.ThroughSeq {
				if id, ierr := res.LastInsertId(); ierr == nil && id > 0 {
					through = uint64(id)
				}
			}
		}
		if len(b.Memory) > 0 || b.MemoryCompaction.Summary != "" || memorySHA != "" {
			if err := s.saveCompactionTx(tx, pid, through, b.MemoryCompaction.Summary, memorySHA); err != nil {
				return err
			}
		}
		var last int64
		for _, m := range b.RoomMessages {
			if m.Seq <= last {
				return fmt.Errorf("%w: the bundle's room messages are out of order", ErrInvalid)
			}
			last = m.Seq
			m.ProjectID = pid
			if err := saveRoomMessageTx(tx, m); err != nil {
				return err
			}
		}
		for _, r := range b.TaskRuns {
			if !taskRunStatus(r.Status) || !roomRefRE.MatchString(r.ID) {
				continue
			}
			r.ProjectID = pid
			if err := saveTaskRunTx(tx, r); err != nil {
				return err
			}
		}
		for _, x := range snaps {
			var deleted any
			if x.rec.DeletedAt > 0 {
				deleted = x.rec.DeletedAt
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO snapshots (id, project_id, author_uid, title, msg_count, sha256, created_at, deleted_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				x.rec.ID, pid, x.author, x.rec.Title, x.rec.MsgCount, x.rec.SHA256, x.rec.CreatedAt, deleted); err != nil {
				return err
			}
		}
		for _, x := range props {
			var decider, decided any
			if x.decider != "" {
				decider = x.decider
			}
			if x.rec.DecidedAt > 0 {
				decided = x.rec.DecidedAt
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO proposals (id, project_id, author_uid, kind, target, status, created_at, decided_by, decided_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				x.rec.ID, pid, x.author, x.rec.Kind, x.rec.Target, x.rec.Status, x.rec.CreatedAt, decider, decided); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO audit (at, uid, action, target, detail) VALUES (?, ?, 'project.import_migration', ?, ?)`,
			now, a.UID, pid, "from "+b.FromServerID)
		return err
	})
	if err != nil {
		return fail(err)
	}
	delete(s.stats, pid)
	r, err := s.row(pid)
	if err != nil {
		return Info{}, err
	}
	// The L2 block is cut from the content, so it is the one the old server
	// had; name it on the row.
	if meta, merr := s.mem.GetProject(pid); merr == nil {
		meta.Scope = string(ScopeShared)
		if block, perr := EnsurePrefixRevision(dir, meta, false); perr == nil && block.Rev != "" {
			if _, err := s.db.Exec(`UPDATE projects SET prefix_rev = ? WHERE id = ?`, block.Rev, pid); err == nil {
				r.prefixRev = block.Rev
			}
		}
	}
	s.notify(r, "project", r.seq)
	return s.info(a, r, RoleOwner)
}

// dropImported removes an earlier import of a project, rows and files, so
// that a newer bundle can take its place.
func (s *Shared) dropImported(pid string) error {
	s.closeArtifacts(pid)
	if err := os.RemoveAll(filepath.Join(s.root, "projects", pid)); err != nil {
		return err
	}
	delete(s.stats, pid)
	return s.inTx(func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM project_files WHERE project_id = ?`,
			`DELETE FROM project_changes WHERE project_id = ?`,
			`DELETE FROM project_members WHERE project_id = ?`,
			`DELETE FROM snapshots WHERE project_id = ?`,
			`DELETE FROM proposals WHERE project_id = ?`,
			`DELETE FROM project_work_items WHERE project_id = ?`,
			`DELETE FROM project_memory_entries WHERE project_id = ?`,
			`DELETE FROM project_memory_compactions WHERE project_id = ?`,
			`DELETE FROM project_room_messages WHERE project_id = ?`,
			`DELETE FROM project_task_runs WHERE project_id = ?`,
			`DELETE FROM project_task_sessions WHERE project_id = ?`,
			`DELETE FROM project_session_posts WHERE project_id = ?`,
			`DELETE FROM project_session_turns WHERE project_id = ?`,
			`DELETE FROM project_moves WHERE project_id = ?`,
			`DELETE FROM projects WHERE id = ?`,
		} {
			if _, err := tx.Exec(q, pid); err != nil {
				return err
			}
		}
		return nil
	})
}

// MarkProjectMoved records that a Team Project now lives on another server.
// Owner only. From here on this server answers every request for the project
// with a MovedError (410 on the wire) that carries redirect; the project's
// content stays on disk, untouched. Marking a project again replaces the
// redirect.
func (s *Shared) MarkProjectMoved(a Actor, pid string, redirect ProjectMovedRedirect) error {
	return s.markProjectMoved(a, pid, redirect, nil)
}

// MarkProjectMovedAt is MarkProjectMoved on condition that the project is
// still as it was exported: when a file or a room message was written since
// at, nothing is marked and the error is a version conflict. That is what
// makes a move lose nothing: export, import, then mark at the export's point,
// and start over when the mark is refused.
func (s *Shared) MarkProjectMovedAt(a Actor, pid string, redirect ProjectMovedRedirect, at MigrationPoint) error {
	return s.markProjectMoved(a, pid, redirect, &at)
}

func (s *Shared) markProjectMoved(a Actor, pid string, redirect ProjectMovedRedirect, at *MigrationPoint) error {
	s.lock()
	defer s.unlock()
	r, err := s.ownedRow(a, pid, "move")
	if err != nil {
		return err
	}
	redirect.MovedToServerID = strings.TrimSpace(redirect.MovedToServerID)
	if redirect.MovedToServerID == "" {
		return fmt.Errorf("%w: a move names the server the project went to", ErrInvalid)
	}
	if redirect.ProjectID != "" && memory.SanitizeSlug(redirect.ProjectID) != r.id {
		return fmt.Errorf("%w: the redirect is for another project (%s)", ErrInvalid, redirect.ProjectID)
	}
	if redirect.FromServerID != "" && redirect.FromServerID == redirect.MovedToServerID {
		return fmt.Errorf("%w: a project cannot move to the server it is on", ErrInvalid)
	}
	redirect.ProjectID = r.id
	now := s.now()
	if redirect.MovedAt.IsZero() {
		redirect.MovedAt = now.UTC().Truncate(time.Second)
	}
	if at != nil {
		if _, already := s.movedTo(r.id); !already {
			if !r.archived {
				if _, err := s.record(r, a.UID, a.At()); err != nil {
					return err
				}
				if r, err = s.row(r.id); err != nil {
					return err
				}
			}
			room, err := s.roomSeq(r.id)
			if err != nil {
				return err
			}
			if r.seq != at.ChangeSeq || room != at.RoomSeq {
				return fmt.Errorf("%w: %s changed since it was exported; export it again", memory.ErrVersionConflict, r.id)
			}
		}
	}
	raw, err := json.Marshal(redirect)
	if err != nil {
		return err
	}
	err = s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO project_moves (project_id, redirect_json, moved_at) VALUES (?, ?, ?)
			ON CONFLICT(project_id) DO UPDATE SET redirect_json = excluded.redirect_json, moved_at = excluded.moved_at`,
			r.id, string(raw), redirect.MovedAt.Unix()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO audit (at, uid, action, target, detail) VALUES (?, ?, 'project.moved', ?, ?)`,
			now.Unix(), a.UID, r.id, redirect.MovedToServerID)
		return err
	})
	if err != nil {
		return err
	}
	s.closeArtifacts(r.id)
	// The members' devices pull, are told where the project went, and follow.
	s.notify(r, "project", r.seq)
	return nil
}

// ---------- The device's side ----------

// movedFrom reads the redirect out of a 410 answer: the envelope's data, or
// the error's details.
func movedFrom(body []byte) (ProjectMovedRedirect, bool) {
	var env struct {
		Data  *MovedDetail `json:"data"`
		Error *struct {
			Details *MovedDetail `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil {
		return ProjectMovedRedirect{}, false
	}
	if env.Data != nil && env.Data.MovedTo.MovedToServerID != "" {
		return env.Data.MovedTo, true
	}
	if env.Error != nil && env.Error.Details != nil && env.Error.Details.MovedTo.MovedToServerID != "" {
		return env.Error.Details.MovedTo, true
	}
	return ProjectMovedRedirect{}, false
}

// ExportMigration downloads a Team Project as a migration bundle (the JSON
// of a MigrationBundle). Owner only.
func (c *Client) ExportMigration(ctx context.Context, projectID string) ([]byte, error) {
	status, _, body, err := c.send(ctx, http.MethodPost, projectPath(projectID, "export-migration"), nil, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, serverError(status, body)
	}
	return body, nil
}

// ImportMigration uploads a migration bundle. The caller becomes the owner
// of the project on this server.
func (c *Client) ImportMigration(ctx context.Context, raw []byte) (Info, error) {
	status, _, body, err := c.send(ctx, http.MethodPost, "/v2/projects/import-migration",
		map[string]string{"Content-Type": "application/json"}, strings.NewReader(string(raw)))
	if err != nil {
		return Info{}, err
	}
	if status < 200 || status > 299 {
		return Info{}, serverError(status, body)
	}
	var env wireEnvelope
	var out Info
	if err := json.Unmarshal(body, &env); err != nil {
		return Info{}, fmt.Errorf("project: unreadable answer from the team server: %v", err)
	}
	err = json.Unmarshal(env.Data, &out)
	return out, err
}

// MarkProjectMoved tells the server that the project now lives where redir
// says. Owner only.
func (c *Client) MarkProjectMoved(ctx context.Context, projectID string, redir ProjectMovedRedirect) error {
	return c.call(ctx, http.MethodPost, projectPath(projectID, "mark-moved"), redir, nil)
}

// MarkProjectMovedAt is MarkProjectMoved on condition that the project is
// still as it was exported; otherwise the error is a version conflict.
func (c *Client) MarkProjectMovedAt(ctx context.Context, projectID string, redir ProjectMovedRedirect, at MigrationPoint) error {
	q := url.Values{}
	q.Set("expect_seq", strconv.FormatUint(at.ChangeSeq, 10))
	q.Set("expect_room_seq", strconv.FormatInt(at.RoomSeq, 10))
	return c.call(ctx, http.MethodPost, projectPath(projectID, "mark-moved")+"?"+q.Encode(), redir, nil)
}

// promoteAttempts is how often a move starts over because the project
// changed between its export and its mark.
const promoteAttempts = 4

// PromoteProjectToPrimary moves a joined Team Project from the peer it lives
// on (a LAN host) to the primary server. The caller must own the project on
// the peer and be signed in on the primary, where they become its owner.
//
// It sends what this device still holds to the old server, exports the
// project there, imports it into the primary, and marks it as moved on the
// old server, on condition that nothing was written in between; when
// something was, it starts over from a new export. Then this replica is
// pointed at the primary. The other members' replicas follow at their next
// sync, when the old server tells them where the project went.
//
// A move that fails half way can be run again: an import is replaced by a
// newer one, and until the old server is marked, it stays the project's home.
func (t *Team) PromoteProjectToPrimary(ctx context.Context, projectID string) (Info, error) {
	slug := t.mem.ResolveProjectAlias(projectID)
	if !t.isReplica(slug) {
		return Info{}, fmt.Errorf("%w: %s is not a joined Team Project", ErrNotFound, projectID)
	}
	primary := t.primarySlot()
	if primary == nil {
		return Info{}, fmt.Errorf("%w: no team server connected to move the project to", ErrOffline)
	}
	from := t.hostFor(slug)
	if from == nil {
		return Info{}, fmt.Errorf("%w: the server of %s is not connected", ErrOffline, slug)
	}
	if from == primary {
		return t.All().Info(ctx, slug) // it is there already
	}
	if primary.conn.ServerID == "" {
		return Info{}, fmt.Errorf("%w: the primary server did not say who it is; sign in to it again", ErrInvalid)
	}
	if !t.role(slug).CanManage() {
		return Info{}, fmt.Errorf("%w: only an owner of %s can move it", ErrForbidden, slug)
	}
	var err error
	for attempt := 0; attempt < promoteAttempts; attempt++ {
		// What this device has not sent yet belongs to the export.
		if err = t.Sync(ctx, slug); err != nil {
			return Info{}, err
		}
		if now := t.hostFor(slug); now != from {
			// Somebody moved it meanwhile, and the replica followed.
			if now != primary {
				return Info{}, fmt.Errorf("%w: %s was moved to another server meanwhile", ErrInvalid, slug)
			}
			return t.All().Info(ctx, slug)
		}
		var raw []byte
		if raw, err = from.cli.ExportMigration(ctx, slug); err != nil {
			return Info{}, from.note(err)
		}
		from.setOnline(true)
		var head struct {
			ChangeSeq uint64 `json:"change_seq"`
			RoomSeq   int64  `json:"room_seq"`
		}
		if err = json.Unmarshal(raw, &head); err != nil {
			return Info{}, fmt.Errorf("project: unreadable migration bundle from %s: %v", from.conn.ServerID, err)
		}
		if _, err = primary.cli.ImportMigration(ctx, raw); err != nil {
			return Info{}, primary.note(err)
		}
		primary.setOnline(true)
		redir := ProjectMovedRedirect{
			ProjectID: slug, FromServerID: from.conn.ServerID, MovedToServerID: primary.conn.ServerID,
			MovedToURL: primary.conn.URL, TLSFingerprint: primary.conn.TLSFingerprint, MovedAt: time.Now().UTC().Truncate(time.Second),
		}
		err = from.cli.MarkProjectMovedAt(ctx, slug, redir, MigrationPoint{ChangeSeq: head.ChangeSeq, RoomSeq: head.RoomSeq})
		if err == nil {
			break
		}
		if !errors.Is(err, memory.ErrVersionConflict) {
			return Info{}, from.note(err)
		}
	}
	if err != nil {
		return Info{}, fmt.Errorf("project: %s kept changing while it was moved; try again when it is quiet: %w", slug, err)
	}

	mu := t.syncLock(slug)
	mu.Lock()
	if t.hostFor(slug) != primary {
		if err = t.originOn(slug, primary, RoleOwner); err == nil {
			_ = os.Remove(t.metaPath(slug, replicaMovedFile))
		}
	}
	if err == nil {
		if perr := t.pullFrom(ctx, slug, false); perr != nil && !errors.Is(perr, ErrOffline) {
			err = perr
		}
	}
	mu.Unlock()
	if err != nil {
		return Info{}, err
	}
	if t.hooks.Changed != nil {
		t.hooks.Changed(slug)
	}
	return t.All().Info(ctx, slug)
}
