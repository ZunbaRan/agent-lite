package project

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/artifact"
	"agentlite/internal/memory"
	"agentlite/internal/store"
)

// Shared is the server side of Team Projects: the single writer of
// <data>/shared (a memory.Store, so a Team Project has the directory layout
// of a local one) with identity, roles, the file manifest and the change feed
// in server.db.
//
// Every method takes the Actor the server authenticated. A mutation runs as:
// take the lock, check the role, check the expected hash, write the file
// atomically, then in one transaction record what changed on disk
// (project_files, project_changes, projects.change_seq). The recording step
// compares the directory with the manifest, so a method that changes several
// files (a note that rolls the archive over) needs no bookkeeping of its own,
// and a crash between the file write and the transaction is repaired by the
// same step at the next start.
type Shared struct {
	root string
	mem  *memory.Store
	db   *sql.DB
	opts SharedOptions

	mu      sync.Mutex
	stats   map[string]map[string]fileStat // project → path → last hashed state
	pending []ChangeEvent                  // emitted when the lock is released

	artifacts map[string]*artifact.Service // open deliverable stores by project
}

// SharedOptions configures a Shared. Every field is optional.
type SharedOptions struct {
	Now      func() time.Time
	OnChange func(ChangeEvent)      // called after a change is committed, with no lock held
	Online   func() map[string]bool // user ID → online
}

type fileStat struct {
	size  int64
	mtime int64
	sha   string
}

type projectRow struct {
	id        string
	title     string
	kind      string
	createdBy string
	createdAt int64
	updatedAt int64
	archived  bool
	seq       uint64
	prefixRev string
}

type feedChange struct {
	op   string
	path string
	sha  string
}

const (
	needView   = "view"
	needEdit   = "edit"
	needManage = "manage"
)

// OpenShared opens the shared store at root (creating it) on db, which must
// already have the server schema, and repairs the manifest of every project.
func OpenShared(root string, db *sql.DB, opts SharedOptions) (*Shared, error) {
	if strings.TrimSpace(root) == "" || db == nil {
		return nil, errors.New("project: the shared store needs a directory and a database")
	}
	if err := os.MkdirAll(filepath.Join(root, "projects"), 0o700); err != nil {
		return nil, err
	}
	s := &Shared{root: root, mem: memory.Open(root), db: db, opts: opts, stats: map[string]map[string]fileStat{}}
	if opts.Now != nil {
		s.mem.SetClock(opts.Now)
	}
	for _, schema := range []string{workItemsSchema, memoryLogSchema, chatRoomsSchema, sessionSchema, migrationSchema} {
		if _, err := db.Exec(schema); err != nil {
			return nil, fmt.Errorf("project: create the shared tables: %w", err)
		}
	}
	s.repair()
	return s, nil
}

// Root returns the shared store's directory.
func (s *Shared) Root() string { return s.root }

func (s *Shared) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now()
	}
	return time.Now()
}

func (s *Shared) lock() { s.mu.Lock() }

func (s *Shared) unlock() {
	evs := s.pending
	s.pending = nil
	s.mu.Unlock()
	if s.opts.OnChange == nil {
		return
	}
	for _, ev := range evs {
		s.opts.OnChange(ev)
	}
}

func (s *Shared) inTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ---------- Lookups ----------

func (s *Shared) row(pid string) (projectRow, error) {
	var r projectRow
	var archived sql.NullInt64
	err := s.db.QueryRow(`SELECT id, title, kind, created_by, created_at, updated_at, archived_at, change_seq, prefix_rev FROM projects WHERE id = ?`, pid).
		Scan(&r.id, &r.title, &r.kind, &r.createdBy, &r.createdAt, &r.updatedAt, &archived, &r.seq, &r.prefixRev)
	if errors.Is(err, sql.ErrNoRows) {
		return projectRow{}, fmt.Errorf("%w: team project %s", ErrNotFound, pid)
	}
	if err != nil {
		return projectRow{}, err
	}
	r.archived = archived.Valid
	return r, nil
}

func (s *Shared) roleOf(pid, uid string) (Role, bool) {
	var raw string
	if err := s.db.QueryRow(`SELECT role FROM project_members WHERE project_id = ? AND uid = ?`, pid, uid).Scan(&raw); err != nil {
		return "", false
	}
	return ParseRole(raw)
}

func (s *Shared) purged(pid string) bool {
	var one int
	return s.db.QueryRow(`SELECT 1 FROM project_changes WHERE project_id = ? AND op = 'purge' LIMIT 1`, pid).Scan(&one) == nil
}

func (s *Shared) memberUIDs(pid string) []string {
	rows, err := s.db.Query(`SELECT uid FROM project_members WHERE project_id = ? ORDER BY uid`, pid)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var uid string
		if rows.Scan(&uid) == nil {
			out = append(out, uid)
		}
	}
	return out
}

func (s *Shared) dir(r projectRow) string {
	if r.archived {
		return filepath.Join(s.root, "projects_archive", r.id)
	}
	return filepath.Join(s.root, "projects", r.id)
}

// access resolves a project for a caller and checks the role matrix of the
// spec's section 5.5 at the level asked: view (any member), edit (owner or
// editor) or manage (owner). Writing also needs a project that is not archived.
func (s *Shared) access(a Actor, pid, need string) (projectRow, Role, error) {
	pid = memory.SanitizeSlug(pid)
	r, err := s.row(pid)
	if err != nil {
		return projectRow{}, "", err
	}
	role, ok := s.roleOf(pid, a.UID)
	if a.system {
		role, ok = RoleEditor, true
	}
	if a.guest != "" {
		// A guest has the role of its link, in the project of its link.
		role, ok = a.guest, a.guestProject == pid
	}
	if !ok {
		return projectRow{}, "", fmt.Errorf("%w: you are not a member of %s", ErrForbidden, pid)
	}
	if s.purged(pid) {
		return projectRow{}, "", ErrGone
	}
	if redir, moved := s.movedTo(pid); moved {
		return projectRow{}, "", &MovedError{Redirect: redir}
	}
	switch need {
	case needEdit:
		if !role.CanEdit() {
			return projectRow{}, "", fmt.Errorf("%w: a %s cannot change the shared content of %s", ErrForbidden, role, pid)
		}
	case needManage:
		if !role.CanManage() {
			return projectRow{}, "", fmt.Errorf("%w: only an owner of %s can do this", ErrForbidden, pid)
		}
	}
	if need != needView && r.archived {
		return projectRow{}, "", fmt.Errorf("%w: %s is archived", ErrInvalid, pid)
	}
	return r, role, nil
}

func (s *Shared) members(pid string) ([]Member, error) {
	rows, err := s.db.Query(`SELECT m.uid, u.handle, u.display_name, m.role, m.added_at
		FROM project_members m JOIN users u ON u.uid = m.uid
		WHERE m.project_id = ? ORDER BY m.added_at, m.uid`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		var role string
		var added int64
		if err := rows.Scan(&m.UID, &m.Handle, &m.DisplayName, &role, &added); err != nil {
			return nil, err
		}
		m.Role = Role(role)
		m.AddedAt = time.Unix(added, 0).UTC()
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if s.opts.Online != nil {
		online := s.opts.Online()
		for i := range out {
			out[i].Online = online[out[i].UID]
		}
	}
	return out, nil
}

func (s *Shared) info(a Actor, r projectRow, role Role) (Info, error) {
	meta, err := s.mem.GetProject(r.id)
	if err != nil {
		meta = memory.ProjectMeta{ID: r.id, Title: r.title, Kind: r.kind}
	}
	meta.Dir = "" // a path on the server is of no use to a member
	meta.Scope = string(ScopeShared)
	meta.Archived = r.archived
	meta.Origin = nil
	members, err := s.members(r.id)
	if err != nil {
		return Info{}, err
	}
	return Info{
		ProjectMeta: meta,
		EffScope:    ScopeShared,
		Published:   true,
		MyRole:      role,
		Me:          Member{UID: a.UID, Handle: a.Handle, DisplayName: a.DisplayName, Role: role},
		Members:     members,
		ChangeSeq:   r.seq,
		PrefixRev:   r.prefixRev,
	}, nil
}

// ProjectDir returns the directory of a project the caller can read and the
// caller's role. The path is for code on this server only.
func (s *Shared) ProjectDir(a Actor, pid string) (string, Role, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needView)
	if err != nil {
		return "", "", err
	}
	return s.dir(r), role, nil
}

// ActiveIDs returns the IDs of all projects that are not archived, for the
// server's own housekeeping.
func (s *Shared) ActiveIDs() ([]string, error) {
	s.lock()
	defer s.unlock()
	rows, err := s.db.Query(`SELECT id FROM projects WHERE archived_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// CanEdit reports, as an error, why the caller cannot change a project.
func (s *Shared) CanEdit(a Actor, pid string) error {
	s.lock()
	defer s.unlock()
	_, _, err := s.access(a, pid, needEdit)
	return err
}

// ---------- The manifest and the change feed ----------

// AutomationsFile holds a project's automations. It is server state: it is
// not part of the tree members replicate and has its own endpoint.
const AutomationsFile = "automations.json"

// SharedPath reports whether a project-relative path is part of the tree
// members share. Device-local and app-managed files are not: of _meta/ only
// project.json travels.
func SharedPath(rel string) bool {
	if rel == "" {
		return false
	}
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if p == "" || strings.HasPrefix(p, ".") {
			return false
		}
	}
	if isTransientName(parts[len(parts)-1]) {
		return false
	}
	switch parts[0] {
	case "_conflicts", AutomationsFile:
		return false
	case "_meta":
		return rel == "_meta/project.json"
	}
	return true
}

// TypedOnlyPath reports whether a path is changed only through its typed
// endpoint, never by a plain file write.
func TypedOnlyPath(rel string) bool {
	switch rel {
	case "notes.md", "todos.json", "biz.json":
		return true
	}
	first, _, _ := strings.Cut(rel, "/")
	return first == "_meta" || first == "snapshots" || first == "proposals"
}

// scan hashes the shared tree of a project, reusing the hash of every file
// whose size and modification time did not change since the last scan.
func (s *Shared) scan(pid, dir string) (map[string]fileStat, error) {
	prev := s.stats[pid]
	out := map[string]fileStat{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if p == dir {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || rel == "_conflicts" || rel == "_meta/prefix" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !SharedPath(rel) {
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		st, ok := prev[rel]
		if !ok || st.size != fi.Size() || st.mtime != fi.ModTime().UnixNano() {
			sum, herr := hashFile(p)
			if herr != nil {
				return nil
			}
			st = fileStat{size: fi.Size(), mtime: fi.ModTime().UnixNano(), sha: sum}
		}
		out[rel] = st
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.stats[pid] = out
	return out, nil
}

// record brings the manifest in line with the directory and appends extra to
// the change feed, all in one transaction. It returns the project's change
// sequence afterwards. by is what is written as the author of each change.
func (s *Shared) record(r projectRow, uid, by string, extra ...feedChange) (uint64, error) {
	dir := s.dir(r)
	var cur map[string]fileStat
	if _, err := os.Stat(dir); err == nil {
		var serr error
		if cur, serr = s.scan(r.id, dir); serr != nil {
			return 0, serr
		}
	}

	type known struct {
		sha     string
		deleted bool
	}
	have := map[string]known{}
	rows, err := s.db.Query(`SELECT path, sha256, deleted FROM project_files WHERE project_id = ?`, r.id)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var p string
		var k known
		var del int
		if err := rows.Scan(&p, &k.sha, &del); err != nil {
			rows.Close()
			return 0, err
		}
		k.deleted = del != 0
		have[p] = k
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var puts, dels []string
	for p, st := range cur {
		if k, ok := have[p]; !ok || k.deleted || k.sha != st.sha {
			puts = append(puts, p)
		}
	}
	for p, k := range have {
		if _, ok := cur[p]; !ok && !k.deleted {
			dels = append(dels, p)
		}
	}
	if len(puts) == 0 && len(dels) == 0 && len(extra) == 0 {
		return r.seq, nil
	}
	sort.Strings(puts)
	sort.Strings(dels)

	// The L2 block follows the content: cut the revision the rules of
	// EnsurePrefixRevision call for and name it on the project row.
	rev := ""
	if cur != nil && !r.archived {
		if meta, merr := s.mem.GetProject(r.id); merr == nil {
			meta.Scope = string(ScopeShared)
			if block, perr := EnsurePrefixRevision(dir, meta, false); perr == nil {
				rev = block.Rev
			}
		}
	}

	now := s.now().Unix()
	var seq uint64
	err = s.inTx(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT change_seq FROM projects WHERE id = ?`, r.id).Scan(&seq); err != nil {
			return err
		}
		feed := func(op, path, sha string) error {
			_, err := tx.Exec(`INSERT INTO project_changes (project_id, seq, at, uid, op, path, sha256) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				r.id, seq, now, uid, op, path, sha)
			return err
		}
		for _, p := range puts {
			st := cur[p]
			seq++
			name := filepath.Base(p)
			summary := ""
			if strings.HasPrefix(p, "sources/") || strings.HasPrefix(p, "deliverables/") {
				summary = summarizeFile(filepath.Join(dir, filepath.FromSlash(p)), name, st.size)
			}
			if _, err := tx.Exec(`INSERT INTO project_files (project_id, path, sha256, size, type, summary, updated_by, updated_at, change_seq, deleted)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
				ON CONFLICT(project_id, path) DO UPDATE SET sha256 = excluded.sha256, size = excluded.size, type = excluded.type,
					summary = excluded.summary, updated_by = excluded.updated_by, updated_at = excluded.updated_at,
					change_seq = excluded.change_seq, deleted = 0`,
				r.id, p, st.sha, st.size, fileType(name), summary, by, now, seq); err != nil {
				return err
			}
			if err := feed("put", p, st.sha); err != nil {
				return err
			}
		}
		for _, p := range dels {
			seq++
			if _, err := tx.Exec(`UPDATE project_files SET deleted = 1, updated_by = ?, updated_at = ?, change_seq = ? WHERE project_id = ? AND path = ?`,
				by, now, seq, r.id, p); err != nil {
				return err
			}
			if err := feed("delete", p, ""); err != nil {
				return err
			}
		}
		for _, c := range extra {
			seq++
			if err := feed(c.op, c.path, c.sha); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE projects SET change_seq = ?, updated_at = ?, prefix_rev = CASE WHEN ? <> '' THEN ? ELSE prefix_rev END WHERE id = ?`,
			seq, now, rev, rev, r.id)
		return err
	})
	if err != nil {
		return 0, err
	}
	s.pending = append(s.pending, ChangeEvent{Kind: "project", ProjectID: r.id, Seq: seq, Notify: s.memberUIDs(r.id)})
	return seq, nil
}

// repair records what changed on disk while the server was not looking: a
// crash between a file write and its transaction, or a restore from backup.
func (s *Shared) repair() {
	rows, err := s.db.Query(`SELECT id FROM projects WHERE archived_at IS NULL`)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	s.lock()
	defer s.unlock()
	for _, id := range ids {
		r, err := s.row(id)
		if err != nil || s.purged(id) {
			continue
		}
		if _, err := os.Stat(s.dir(r)); err != nil {
			continue
		}
		_, _ = s.record(r, "server", "@server")
	}
	s.pending = nil // nobody is connected yet
}

// conflict fills a ConflictError with who last changed the file.
func (s *Shared) conflict(pid string, err error) error {
	var ce *ConflictError
	if !errors.As(err, &ce) || ce == nil {
		return err
	}
	var by string
	var at int64
	if s.db.QueryRow(`SELECT updated_by, updated_at FROM project_files WHERE project_id = ? AND path = ? AND deleted = 0`, pid, ce.Path).Scan(&by, &at) == nil {
		ce.CurrentBy = by
		if at > 0 {
			ce.CurrentAt = time.Unix(at, 0).UTC()
		}
	}
	return ce
}

func invalid(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrInvalid, err)
}

func (s *Shared) seen(uid, key string) ([]byte, bool) {
	if strings.TrimSpace(key) == "" {
		return nil, false
	}
	var body []byte
	if err := s.db.QueryRow(`SELECT body FROM idempotency WHERE uid = ? AND key = ?`, uid, key).Scan(&body); err != nil {
		return nil, false
	}
	return body, true
}

func (s *Shared) remember(uid, key string, body []byte) {
	if strings.TrimSpace(key) == "" {
		return
	}
	_, _ = s.db.Exec(`INSERT OR REPLACE INTO idempotency (uid, key, status, body, at) VALUES (?, ?, 200, ?, ?)`, uid, key, body, s.now().Unix())
}

// ---------- Projects ----------

// List returns the Team Projects the caller belongs to.
func (s *Shared) List(a Actor, includeArchived bool) ([]Info, error) {
	s.lock()
	defer s.unlock()
	rows, err := s.db.Query(`SELECT p.id FROM projects p JOIN project_members m ON m.project_id = p.id WHERE m.uid = ? ORDER BY p.created_at, p.id`, a.UID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := []Info{}
	for _, id := range ids {
		r, role, err := s.access(a, id, needView)
		if err != nil || (r.archived && !includeArchived) {
			continue
		}
		inf, err := s.info(a, r, role)
		if err != nil {
			return nil, err
		}
		out = append(out, inf)
	}
	return out, nil
}

// Info returns one project with its members.
func (s *Shared) Info(a Actor, pid string) (Info, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needView)
	if err != nil {
		return Info{}, err
	}
	return s.info(a, r, role)
}

// writeMeta rewrites _meta/project.json without the server's directory in it.
func (s *Shared) writeMeta(dir string, change func(m *memory.ProjectMeta)) error {
	p := filepath.Join(dir, "_meta", "project.json")
	var meta memory.ProjectMeta
	b, err := readStateFile(p)
	if err != nil {
		return err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &meta); err != nil {
			return corruptStateError(p, s.now(), fmt.Errorf("%w: _meta/project.json is not valid JSON: %v", ErrInvalid, err))
		}
	}
	meta.Dir = ""
	meta.Origin = nil
	meta.Scope = string(ScopeShared)
	if change != nil {
		change(&meta)
	}
	meta.UpdatedAt = s.now()
	out, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, out)
}

// create makes the directory and the rows of a new project owned by a.
func (s *Shared) create(a Actor, title, kind, description string) (projectRow, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return projectRow{}, fmt.Errorf("%w: a project needs a title", ErrInvalid)
	}
	if strings.TrimSpace(a.UID) == "" {
		return projectRow{}, ErrForbidden
	}
	pid := newTeamProjectID()
	for i := 0; i < 8; i++ {
		if _, err := s.row(pid); err != nil {
			break
		}
		pid = newTeamProjectID()
	}
	meta, err := s.mem.CreateProjectSpace(pid, title, strings.TrimSpace(kind), description)
	if err != nil {
		return projectRow{}, invalid(err)
	}
	dir := filepath.Join(s.root, "projects", pid)
	if err := s.writeMeta(dir, nil); err != nil {
		return projectRow{}, err
	}
	now := s.now().Unix()
	err = s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects (id, title, kind, created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			pid, meta.Title, meta.Kind, a.UID, now, now); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO project_members (project_id, uid, role, added_by, added_at) VALUES (?, ?, 'owner', ?, ?)`,
			pid, a.UID, a.UID, now)
		return err
	})
	if err != nil {
		_ = os.RemoveAll(dir)
		return projectRow{}, err
	}
	return s.row(pid)
}

// Create makes an empty Team Project. The caller becomes its owner.
func (s *Shared) Create(a Actor, in CreateInput) (Info, error) {
	s.lock()
	defer s.unlock()
	r, err := s.create(a, in.Title, in.Kind, in.Description)
	if err != nil {
		return Info{}, err
	}
	if _, err := s.record(r, a.UID, a.At()); err != nil {
		return Info{}, err
	}
	if r, err = s.row(r.id); err != nil {
		return Info{}, err
	}
	return s.info(a, r, RoleOwner)
}

// Import publishes a local project: it creates a Team Project owned by the
// caller and fills it with the uploaded tree, business data and todos.
func (s *Shared) Import(a Actor, meta ImportMeta, files []ImportFile) (Info, error) {
	s.lock()
	defer s.unlock()
	if len(meta.Biz) > 0 {
		if _, err := ParseBiz(meta.Biz); err != nil {
			return Info{}, err
		}
	}
	r, err := s.create(a, meta.Title, meta.Kind, meta.Description)
	if err != nil {
		return Info{}, err
	}
	dir := s.dir(r)
	fail := func(err error) (Info, error) {
		_ = os.RemoveAll(dir)
		_, _ = s.db.Exec(`DELETE FROM projects WHERE id = ?`, r.id)
		delete(s.stats, r.id)
		return Info{}, err
	}
	for _, f := range files {
		rel, err := cleanRelPath(f.Path)
		if err != nil {
			return fail(invalid(err))
		}
		first, _, _ := strings.Cut(rel, "/")
		if !SharedPath(rel) || first == "_meta" || first == "snapshots" || first == "proposals" {
			continue // device-local or app-managed: never part of an upload
		}
		abs, err := safeJoin(dir, rel)
		if err != nil {
			return fail(invalid(err))
		}
		if err := writeFileAtomic(abs, f.Data); err != nil {
			return fail(err)
		}
	}
	if len(strings.TrimSpace(string(meta.Biz))) > 0 {
		if err := writeFileAtomic(filepath.Join(dir, "biz.json"), meta.Biz); err != nil {
			return fail(err)
		}
	}
	if len(meta.Todos) > 0 {
		todos := make([]Todo, 0, len(meta.Todos))
		for _, t := range meta.Todos {
			if strings.TrimSpace(t.Title) == "" {
				continue
			}
			if !todoIDRE.MatchString(strings.TrimSpace(t.ID)) {
				t.ID = newItemID("td", s.now())
			}
			t.ProjectID = r.id
			t.SessionID, t.CalendarEventID, t.ReminderID = "", "", ""
			if t.CreatedBy == "" {
				t.CreatedBy = a.At()
			}
			todos = append(todos, t)
		}
		b, err := json.MarshalIndent(todos, "", "  ")
		if err != nil {
			return fail(err)
		}
		if err := writeFileAtomic(filepath.Join(dir, "todos.json"), b); err != nil {
			return fail(err)
		}
	}
	if _, err := s.record(r, a.UID, a.At()); err != nil {
		return fail(err)
	}
	if r, err = s.row(r.id); err != nil {
		return Info{}, err
	}
	return s.info(a, r, RoleOwner)
}

// Patch changes the title, description or kind. Owner only.
func (s *Shared) Patch(a Actor, pid string, req PatchRequest) (Info, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needManage)
	if err != nil {
		return Info{}, err
	}
	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		return Info{}, fmt.Errorf("%w: the title cannot be empty", ErrInvalid)
	}
	var title, kind string
	if err := s.writeMeta(s.dir(r), func(m *memory.ProjectMeta) {
		if req.Title != nil {
			m.Title = strings.TrimSpace(*req.Title)
		}
		if req.Description != nil {
			m.Description = strings.TrimSpace(*req.Description)
		}
		if req.Kind != nil && strings.TrimSpace(*req.Kind) != "" {
			m.Kind = strings.TrimSpace(*req.Kind)
		}
		title, kind = m.Title, m.Kind
	}); err != nil {
		return Info{}, err
	}
	if _, err := s.db.Exec(`UPDATE projects SET title = ?, kind = ? WHERE id = ?`, title, kind, r.id); err != nil {
		return Info{}, err
	}
	if _, err := s.record(r, a.UID, a.At(), feedChange{op: "meta", path: "_meta/project.json"}); err != nil {
		return Info{}, err
	}
	if r, err = s.row(r.id); err != nil {
		return Info{}, err
	}
	return s.info(a, r, role)
}

// Archive moves the project to the archive. Owner only.
func (s *Shared) Archive(a Actor, pid string) error {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needManage)
	if err != nil {
		return err
	}
	s.closeArtifacts(r.id)
	if err := s.mem.ArchiveProjectSpace(r.id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`UPDATE projects SET archived_at = ? WHERE id = ?`, s.now().Unix(), r.id); err != nil {
		return err
	}
	delete(s.stats, r.id)
	r.archived = true
	_, err = s.record(r, a.UID, a.At(), feedChange{op: "meta", path: "archived"})
	return err
}

// Purge removes the project's content for good and leaves a tombstone in the
// change feed, so that every member's replica purges itself too. Owner only.
func (s *Shared) Purge(a Actor, pid string) error {
	s.lock()
	defer s.unlock()
	// An archived project can still be purged, so this is not access().
	r, err := s.row(memory.SanitizeSlug(pid))
	if err != nil {
		return err
	}
	if role, ok := s.roleOf(r.id, a.UID); !ok || !role.CanManage() {
		return fmt.Errorf("%w: only an owner of %s can purge it", ErrForbidden, r.id)
	}
	if s.purged(r.id) {
		return ErrGone
	}
	s.closeArtifacts(r.id)
	for _, d := range []string{filepath.Join(s.root, "projects", r.id), filepath.Join(s.root, "projects_archive", r.id)} {
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	delete(s.stats, r.id)
	s.dropBlobs(r.id)
	now := s.now().Unix()
	var seq uint64
	err = s.inTx(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT change_seq FROM projects WHERE id = ?`, r.id).Scan(&seq); err != nil {
			return err
		}
		seq++
		for _, q := range []string{
			`DELETE FROM project_files WHERE project_id = ?`,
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
		} {
			if _, err := tx.Exec(q, r.id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO project_changes (project_id, seq, at, uid, op, path, sha256) VALUES (?, ?, ?, ?, 'purge', '', '')`,
			r.id, seq, now, a.UID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE projects SET change_seq = ?, updated_at = ?, archived_at = COALESCE(archived_at, ?) WHERE id = ?`, seq, now, now, r.id); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO audit (at, uid, action, target, detail) VALUES (?, ?, 'project.purge', ?, ?)`, now, a.UID, r.id, r.title)
		return err
	})
	if err != nil {
		return err
	}
	s.pending = append(s.pending, ChangeEvent{Kind: "project", ProjectID: r.id, Seq: seq, Notify: s.memberUIDs(r.id)})
	return nil
}

// ---------- Members ----------

// Members lists the project's members.
func (s *Shared) Members(a Actor, pid string) ([]Member, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	return s.members(r.id)
}

func (s *Shared) owners(pid string) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM project_members WHERE project_id = ? AND role = 'owner'`, pid).Scan(&n)
	return n
}

// resolveUser finds an active user by ID or by handle, with or without "@".
func (s *Shared) resolveUser(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	handle := strings.ToLower(strings.TrimPrefix(ref, "@"))
	var uid string
	err := s.db.QueryRow(`SELECT uid FROM users WHERE (uid = ? OR handle = ?) AND status = 'active'`, ref, handle).Scan(&uid)
	if err != nil {
		return "", fmt.Errorf("%w: user %s", ErrNotFound, ref)
	}
	return uid, nil
}

func (s *Shared) memberChange(r projectRow, a Actor, target string, also ...string) error {
	notify := append(s.memberUIDs(r.id), also...)
	seq, err := s.record(r, a.UID, a.At(), feedChange{op: "member", path: target})
	if err != nil {
		return err
	}
	s.pending = append(s.pending, ChangeEvent{Kind: "members", ProjectID: r.id, Seq: seq, Notify: notify})
	return nil
}

// SetMember adds a member or changes a role. Owner only; the project always
// keeps one owner.
func (s *Shared) SetMember(a Actor, pid, userRef string, role Role) ([]Member, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needManage)
	if err != nil {
		return nil, err
	}
	role, ok := ParseRole(string(role))
	if !ok {
		return nil, fmt.Errorf("%w: role must be owner, editor or viewer", ErrInvalid)
	}
	uid, err := s.resolveUser(userRef)
	if err != nil {
		return nil, err
	}
	if cur, ok := s.roleOf(r.id, uid); ok && cur == RoleOwner && role != RoleOwner && s.owners(r.id) <= 1 {
		return nil, fmt.Errorf("%w: a project always keeps at least one owner", ErrInvalid)
	}
	if !role.CanEdit() {
		if err := s.forgetSessionMember(r.id, uid, false); err != nil {
			return nil, err
		}
	}
	if _, err := s.db.Exec(`INSERT INTO project_members (project_id, uid, role, added_by, added_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(project_id, uid) DO UPDATE SET role = excluded.role`, r.id, uid, string(role), a.UID, s.now().Unix()); err != nil {
		return nil, err
	}
	if err := s.memberChange(r, a, uid); err != nil {
		return nil, err
	}
	return s.members(r.id)
}

// AdminJoin adds a server-level Super Admin to an existing project with the
// given role (defaulting to RoleOwner) and emits a membership change event.
func (s *Shared) AdminJoin(a Actor, pid string, role Role) ([]Member, error) {
	s.lock()
	defer s.unlock()
	if strings.TrimSpace(a.UID) == "" {
		return nil, fmt.Errorf("%w: actor uid is required", ErrInvalid)
	}
	r, err := s.row(pid)
	if err != nil {
		return nil, err
	}
	if role == "" {
		role = RoleOwner
	}
	parsed, ok := ParseRole(string(role))
	if !ok {
		return nil, fmt.Errorf("%w: role must be owner, editor or viewer", ErrInvalid)
	}
	if cur, exists := s.roleOf(r.id, a.UID); exists && cur == RoleOwner {
		return s.members(r.id)
	}
	if _, err := s.db.Exec(`INSERT INTO project_members (project_id, uid, role, added_by, added_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(project_id, uid) DO UPDATE SET role = excluded.role`, r.id, a.UID, string(parsed), a.UID, s.now().Unix()); err != nil {
		return nil, err
	}
	if err := s.memberChange(r, a, a.UID, a.UID); err != nil {
		return nil, err
	}
	return s.members(r.id)
}

// RemoveMember removes a member. An owner removes anyone; a member may remove
// themselves. The last owner stays.
func (s *Shared) RemoveMember(a Actor, pid, userRef string) ([]Member, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	uid, err := s.resolveUser(userRef)
	if err != nil {
		return nil, err
	}
	if uid != a.UID && !role.CanManage() {
		return nil, fmt.Errorf("%w: only an owner can remove another member", ErrForbidden)
	}
	cur, ok := s.roleOf(r.id, uid)
	if !ok {
		return nil, fmt.Errorf("%w: %s is not a member", ErrNotFound, userRef)
	}
	if cur == RoleOwner && s.owners(r.id) <= 1 {
		return nil, fmt.Errorf("%w: a project always keeps at least one owner", ErrInvalid)
	}
	if err := s.forgetSessionMember(r.id, uid, true); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`DELETE FROM project_members WHERE project_id = ? AND uid = ?`, r.id, uid); err != nil {
		return nil, err
	}
	if err := s.memberChange(r, a, uid, uid); err != nil {
		return nil, err
	}
	if uid == a.UID {
		return []Member{}, nil
	}
	return s.members(r.id)
}

// CoMembers returns the users who share at least one project with uid.
func (s *Shared) CoMembers(uid string) []string {
	rows, err := s.db.Query(`SELECT DISTINCT o.uid FROM project_members me JOIN project_members o ON o.project_id = me.project_id WHERE me.uid = ? AND o.uid <> ?`, uid, uid)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if rows.Scan(&v) == nil {
			out = append(out, v)
		}
	}
	return out
}

// CoMembersIn is CoMembers counting only the given projects.
func (s *Shared) CoMembersIn(uid string, projectIDs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, pid := range projectIDs {
		pid = memory.SanitizeSlug(pid)
		if _, ok := s.roleOf(pid, uid); !ok {
			continue
		}
		for _, v := range s.memberUIDs(pid) {
			if v != uid && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

// ---------- Files ----------

// Manifest returns the manifest rows changed after since, with the project's
// current sequence and the caller's role. A purged project answers with
// Purged set, which is how a replica learns to purge itself.
func (s *Shared) Manifest(a Actor, pid string, since uint64) (ManifestResponse, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needView)
	var moved *MovedError
	if errors.Is(err, ErrGone) && !errors.As(err, &moved) {
		// Purged for good. A project that moved is not: its error tells the
		// replica where to go instead.
		return ManifestResponse{Purged: true, Entries: []FileEntry{}}, nil
	}
	if err != nil {
		return ManifestResponse{}, err
	}
	res := ManifestResponse{Entries: []FileEntry{}, Seq: r.seq, MyRole: role, PrefixRev: r.prefixRev, Archived: r.archived}
	rows, err := s.db.Query(`SELECT path, sha256, size, type, summary, updated_by, updated_at, change_seq, deleted
		FROM project_files WHERE project_id = ? AND change_seq > ? ORDER BY change_seq`, r.id, since)
	if err != nil {
		return ManifestResponse{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var e FileEntry
		var at int64
		var del int
		if err := rows.Scan(&e.Path, &e.SHA256, &e.Size, &e.Type, &e.Summary, &e.UpdatedBy, &at, &e.Seq, &del); err != nil {
			return ManifestResponse{}, err
		}
		e.UpdatedAt = time.Unix(at, 0).UTC()
		e.Deleted = del != 0
		res.Entries = append(res.Entries, e)
	}
	return res, rows.Err()
}

func (s *Shared) target(r projectRow, relPath string) (rel, abs string, err error) {
	if rel, err = cleanRelPath(relPath); err != nil {
		return "", "", invalid(err)
	}
	if !SharedPath(rel) {
		return "", "", fmt.Errorf("%w: %s is not part of the shared project", ErrInvalid, rel)
	}
	if abs, err = safeJoin(s.dir(r), rel); err != nil {
		return "", "", invalid(err)
	}
	return rel, abs, nil
}

// ReadFile returns a file of the shared tree and its SHA-256.
func (s *Shared) ReadFile(a Actor, pid, relPath string) ([]byte, string, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, "", err
	}
	rel, abs, err := s.target(r, relPath)
	if err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", fmt.Errorf("%w: %s", ErrNotFound, rel)
		}
		return nil, "", err
	}
	return b, hashBytes(b), nil
}

// finish records a write and returns its result for path rel.
func (s *Shared) finish(r projectRow, a Actor, rel string) (WriteResult, error) {
	seq, err := s.record(r, a.UID, a.At())
	if err != nil {
		return WriteResult{}, err
	}
	res := WriteResult{Path: rel, Seq: seq}
	if b, err := os.ReadFile(filepath.Join(s.dir(r), filepath.FromSlash(rel))); err == nil {
		res.SHA256 = hashBytes(b)
	}
	return res, nil
}

// PutFile writes a file. expected is the hash the caller last saw; "" means
// the file must not exist yet. Files with a typed endpoint are refused, and
// the rules file is the owners'. A Markdown file that changed since is merged,
// see mergeWrite.
func (s *Shared) PutFile(a Actor, pid, relPath string, data []byte, expected string) (WriteResult, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needEdit)
	if err != nil {
		return WriteResult{}, err
	}
	rel, abs, err := s.target(r, relPath)
	if err != nil {
		return WriteResult{}, err
	}
	if TypedOnlyPath(rel) {
		return WriteResult{}, fmt.Errorf("%w: %s has its own endpoint and cannot be written as a file", ErrInvalid, rel)
	}
	if rel == "AGENTS.md" && !role.CanManage() {
		return WriteResult{}, fmt.Errorf("%w: only an owner can change the project rules", ErrForbidden)
	}
	return s.mergeWrite(r, a, role, rel, abs, data, expected, func(content []byte) error {
		return writeFileAtomic(abs, content)
	})
}

// DeleteFile removes a file whose current hash is expected.
func (s *Shared) DeleteFile(a Actor, pid, relPath, expected string) (WriteResult, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needEdit)
	if err != nil {
		return WriteResult{}, err
	}
	rel, abs, err := s.target(r, relPath)
	if err != nil {
		return WriteResult{}, err
	}
	if TypedOnlyPath(rel) || rel == "OVERVIEW.md" {
		return WriteResult{}, fmt.Errorf("%w: %s cannot be deleted", ErrInvalid, rel)
	}
	if rel == "AGENTS.md" && !role.CanManage() {
		return WriteResult{}, fmt.Errorf("%w: only an owner can change the project rules", ErrForbidden)
	}
	if fi, err := os.Lstat(abs); err != nil || fi.IsDir() {
		return WriteResult{}, fmt.Errorf("%w: %s", ErrNotFound, rel)
	}
	if strings.TrimSpace(expected) == "" {
		return WriteResult{}, fmt.Errorf("%w: deleting %s needs its current hash", ErrInvalid, rel)
	}
	if err := checkExpected(abs, rel, strings.TrimSpace(expected)); err != nil {
		return WriteResult{}, s.conflict(r.id, err)
	}
	if isMarkdown(rel) {
		s.keepBlobOf(abs)
	}
	if err := os.Remove(abs); err != nil {
		return WriteResult{}, err
	}
	return s.finish(r, a, rel)
}

// PutOverview replaces OVERVIEW.md. The store's own rules (line discipline,
// no secrets) apply as they do locally. A page that changed since the caller
// read it is merged, see mergeWrite.
func (s *Shared) PutOverview(a Actor, pid, content, expected string) (WriteResult, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needEdit)
	if err != nil {
		return WriteResult{}, err
	}
	abs := filepath.Join(s.dir(r), "OVERVIEW.md")
	return s.mergeWrite(r, a, role, "OVERVIEW.md", abs, pageBytes(content), expected, func(b []byte) error {
		_, err := s.mem.UpdateProjectOverview(r.id, string(b), "")
		return invalid(err)
	})
}

// PutRules replaces AGENTS.md (the UI's RULES.md). Owner only: these are
// instructions every member's agent follows. Empty content removes the rules.
func (s *Shared) PutRules(a Actor, pid, content, expected string) (WriteResult, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needManage)
	if err != nil {
		return WriteResult{}, err
	}
	abs := filepath.Join(s.dir(r), "AGENTS.md")
	if err := checkExpected(abs, "AGENTS.md", strings.TrimSpace(expected)); err != nil {
		return WriteResult{}, s.conflict(r.id, err)
	}
	if _, err := s.mem.SetProjectRules(r.id, content); err != nil {
		return WriteResult{}, invalid(err)
	}
	return s.finish(r, a, "AGENTS.md")
}

// SubpageFile returns the file name of a topic subpage, under the store's
// naming rules.
func SubpageFile(name string) (string, error) {
	slug := memory.SanitizeSlug(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".md"))
	if slug == "" || slug == "overview" || slug == "notes" || slug == "agents" {
		return "", fmt.Errorf("%w: invalid subpage name %q", ErrInvalid, name)
	}
	return slug + ".md", nil
}

// PutSubpage creates or replaces a topic subpage. A page that changed since
// the caller read it is merged, see mergeWrite.
func (s *Shared) PutSubpage(a Actor, pid, name, content, expected string) (WriteResult, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needEdit)
	if err != nil {
		return WriteResult{}, err
	}
	fname, err := SubpageFile(name)
	if err != nil {
		return WriteResult{}, err
	}
	return s.mergeWrite(r, a, role, fname, filepath.Join(s.dir(r), fname), pageBytes(content), expected, func(b []byte) error {
		_, err := s.mem.WriteProjectSubpage(r.id, name, string(b), "")
		return invalid(err)
	})
}

// AppendNote appends a note to notes.md. The author is the caller's @handle,
// whatever the client sent; a repeated key appends nothing.
func (s *Shared) AppendNote(a Actor, pid string, req NoteRequest) (WriteResult, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return WriteResult{}, err
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return WriteResult{}, fmt.Errorf("%w: a note needs text", ErrInvalid)
	}
	if _, dup := s.seen(a.UID, req.Key); dup {
		return s.finish(r, a, "notes.md")
	}
	source := strings.Join(strings.Fields(strings.ReplaceAll(req.Source, "·", " ")), " ")
	if source == "" {
		source = "console"
	}
	if err := s.mem.AppendProjectNote(r.id, a.At(), source, text); err != nil {
		return WriteResult{}, invalid(err)
	}
	s.remember(a.UID, req.Key, nil)
	return s.finish(r, a, "notes.md")
}

// PutLinks replaces sources/_links.json as a whole. A Team Project links only
// to Team Projects of this server that the caller can read.
func (s *Shared) PutLinks(a Actor, pid string, links []memory.SourceLink, expected string) (WriteResult, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return WriteResult{}, err
	}
	clean := make([]memory.SourceLink, 0, len(links))
	for _, ln := range links {
		from := memory.SanitizeSlug(ln.FromProject)
		rel, rerr := cleanRelPath(ln.RelPath)
		if from == "" || rerr != nil || from == r.id {
			return WriteResult{}, fmt.Errorf("%w: invalid source link %q -> %q", ErrInvalid, ln.FromProject, ln.RelPath)
		}
		if _, ok := s.roleOf(from, a.UID); !ok {
			return WriteResult{}, fmt.Errorf("%w: you cannot read %s, so you cannot link to it", ErrForbidden, from)
		}
		ln.FromProject, ln.RelPath = from, rel
		if ln.Label = strings.TrimSpace(ln.Label); ln.Label == "" {
			ln.Label = filepath.Base(rel)
		}
		clean = append(clean, ln)
	}
	const rel = "sources/_links.json"
	abs := filepath.Join(s.dir(r), "sources", "_links.json")
	if err := checkExpected(abs, rel, strings.TrimSpace(expected)); err != nil {
		return WriteResult{}, s.conflict(r.id, err)
	}
	if len(clean) == 0 {
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			return WriteResult{}, err
		}
	} else {
		b, err := json.MarshalIndent(clean, "", "  ")
		if err != nil {
			return WriteResult{}, err
		}
		if err := writeFileAtomic(abs, b); err != nil {
			return WriteResult{}, err
		}
	}
	return s.finish(r, a, rel)
}

// ---------- Shared structured data ----------

// Todos returns the project's shared todos.
func (s *Shared) Todos(a Actor, pid string) ([]Todo, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	b, err := readStateFile(filepath.Join(s.dir(r), "todos.json"))
	if err != nil {
		return nil, err
	}
	return ParseTodos(b)
}

// ApplyTodoOp applies one item-level change to todos.json.
func (s *Shared) ApplyTodoOp(a Actor, pid string, op TodoOp) (TodoResponse, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return TodoResponse{}, err
	}
	if body, dup := s.seen(a.UID, op.Key); dup {
		var t Todo
		_ = json.Unmarshal(body, &t)
		return TodoResponse{Todo: t, Seq: r.seq}, nil
	}
	p := filepath.Join(s.dir(r), "todos.json")
	todos, err := loadTodosFile(p, s.now())
	if err != nil {
		return TodoResponse{}, err
	}
	todos, touched, err := ApplyTodoOpTo(todos, op, r.id, a.At(), s.now())
	if err != nil {
		return TodoResponse{}, err
	}
	out, err := json.MarshalIndent(todos, "", "  ")
	if err != nil {
		return TodoResponse{}, err
	}
	if err := writeFileAtomic(p, out); err != nil {
		return TodoResponse{}, err
	}
	if body, err := json.Marshal(touched); err == nil {
		s.remember(a.UID, op.Key, body)
	}
	seq, err := s.record(r, a.UID, a.At())
	if err != nil {
		return TodoResponse{}, err
	}
	return TodoResponse{Todo: touched, Seq: seq}, nil
}

// Biz returns the project's business slot data.
func (s *Shared) Biz(a Actor, pid string) (BizResponse, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return BizResponse{}, err
	}
	b, err := readStateFile(filepath.Join(s.dir(r), "biz.json"))
	if err != nil {
		return BizResponse{}, err
	}
	res := BizResponse{Seq: r.seq}
	if len(b) > 0 {
		res.Data, res.SHA256 = b, hashBytes(b)
	}
	return res, nil
}

// ApplyBizOp applies one typed operation to biz.json. Two members changing
// different items never conflict; the second of two cycling the same item
// gets a ConflictError because its expected status no longer holds.
func (s *Shared) ApplyBizOp(a Actor, pid string, op BizOp) (BizResponse, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return BizResponse{}, err
	}
	p := filepath.Join(s.dir(r), "biz.json")
	cur, err := readStateFile(p)
	if err != nil {
		return BizResponse{}, err
	}
	if len(cur) == 0 {
		cur = nil
	}
	if _, dup := s.seen(a.UID, op.Key); dup {
		res := BizResponse{Data: cur, Seq: r.seq}
		if cur != nil {
			res.SHA256 = hashBytes(cur)
		}
		return res, nil
	}
	data, err := ParseBiz(cur)
	if err != nil {
		return BizResponse{}, corruptStateError(p, s.now(), err)
	}
	if _, err := ApplyBizOpTo(&data, op, a.Name(), s.now()); err != nil {
		return BizResponse{}, err
	}
	data.Seeded = true
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return BizResponse{}, err
	}
	if err := writeFileAtomic(p, out); err != nil {
		return BizResponse{}, err
	}
	s.remember(a.UID, op.Key, nil)
	seq, err := s.record(r, a.UID, a.At())
	if err != nil {
		return BizResponse{}, err
	}
	return BizResponse{Data: out, SHA256: hashBytes(out), Seq: seq}, nil
}

// readStateFile reads a structured state file (todos.json, biz.json,
// _meta/project.json) before it is changed. Only a missing file reads as
// empty: any other error is returned, so a file that could not be read is
// never replaced by a fresh, empty one.
func readStateFile(p string) ([]byte, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("project: read %s (left untouched): %w", filepath.Base(p), err)
	}
	return b, nil
}

// corruptStateError keeps a copy of the state file at p, which failed to
// parse with perr, at <p>.corrupt-<time> and returns an error that stops the
// caller from writing over it. The original is not changed.
func corruptStateError(p string, at time.Time, perr error) error {
	backup, err := preserveCorrupt(p, at)
	if err != nil {
		return fmt.Errorf("%w (left untouched; backup failed: %v)", perr, err)
	}
	return fmt.Errorf("%w (left untouched; a copy was kept at %s)", perr, backup)
}

// preserveCorrupt copies the file at path aside via store.PreserveCorrupt (one copy
// per distinct corrupt content, never one per failed load).
func preserveCorrupt(path string, at time.Time) (string, error) {
	return store.PreserveCorrupt(path, at)
}

// loadTodosFile reads todos.json at p for a change. A missing file is an
// empty list; an unreadable or malformed one is an error, and a malformed one
// is copied aside first.
func loadTodosFile(p string, at time.Time) ([]Todo, error) {
	b, err := readStateFile(p)
	if err != nil {
		return nil, err
	}
	todos, err := ParseTodos(b)
	if err != nil {
		return nil, corruptStateError(p, at, err)
	}
	return todos, nil
}

func sharedModulePath(moduleID string) (string, error) {
	slug := memory.SanitizeSlug(moduleID)
	if slug == "" {
		return "", fmt.Errorf("%w: invalid module id %q", ErrInvalid, moduleID)
	}
	return "modules_data/" + slug + ".json", nil
}

// ModuleData returns a module's project-wide JSON blob; empty when the module
// stored nothing.
func (s *Shared) ModuleData(a Actor, pid, moduleID string) (ModuleDataResponse, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return ModuleDataResponse{}, err
	}
	rel, err := sharedModulePath(moduleID)
	if err != nil {
		return ModuleDataResponse{}, err
	}
	b, err := os.ReadFile(filepath.Join(s.dir(r), filepath.FromSlash(rel)))
	if err != nil || len(b) == 0 {
		return ModuleDataResponse{}, nil
	}
	return ModuleDataResponse{Data: b, SHA256: hashBytes(b)}, nil
}

// PutModuleData replaces a module's project-wide JSON blob.
func (s *Shared) PutModuleData(a Actor, pid, moduleID string, data []byte, expected string) (WriteResult, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return WriteResult{}, err
	}
	rel, err := sharedModulePath(moduleID)
	if err != nil {
		return WriteResult{}, err
	}
	if !json.Valid(data) {
		return WriteResult{}, fmt.Errorf("%w: module data must be valid JSON", ErrInvalid)
	}
	abs := filepath.Join(s.dir(r), filepath.FromSlash(rel))
	if err := checkExpected(abs, rel, strings.TrimSpace(expected)); err != nil {
		return WriteResult{}, s.conflict(r.id, err)
	}
	if err := writeFileAtomic(abs, data); err != nil {
		return WriteResult{}, err
	}
	return s.finish(r, a, rel)
}

// Prefix returns the frozen L2 block of a revision; rev == "" means the
// current one.
func (s *Shared) Prefix(a Actor, pid, rev string) (PrefixBlock, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return PrefixBlock{}, err
	}
	dir := s.dir(r)
	if strings.TrimSpace(rev) != "" {
		return LoadPrefixRevision(dir, r.id, rev)
	}
	meta, err := s.mem.GetProject(r.id)
	if err != nil {
		return PrefixBlock{}, err
	}
	meta.Scope = string(ScopeShared)
	return EnsurePrefixRevision(dir, meta, false)
}
