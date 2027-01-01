package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/memory"
)

// Team is the device side of Team Projects: the registry of a workspace that
// may be connected to a team server. Joined Team Projects are replicas,
// ordinary project directories at <workspace>/projects/<t-id>/ marked by
// _meta/replica.json, so everything that reads projects works on them
// unchanged. Team keeps them equal to the server (pull), sends local changes
// up (typed writes through Remote, the outbound scanner for files an agent
// wrote directly) and keeps a small outbox for what may be created offline.
//
// With no server connected a Team is inert: no overlay is installed on the
// memory.Store, no goroutine runs, and every project is served by Local.
type Team struct {
	mem   *memory.Store
	local *Local
	hooks TeamHooks

	mu        sync.Mutex
	primary   *hostSlot            // the Dedicated Server; nil when none is connected
	hosts     map[string]*hostSlot // every connected server by ServerID, the primary included
	bypass    map[string]int       // slug → depth of local-only sections
	syncLocks map[string]*sync.Mutex
	// On Windows even a short-lived reader can prevent replacement of
	// replica.json. Keep route reads and publication mutually exclusive.
	// Do not hold this lock while taking mu or doing network I/O.
	originMu sync.RWMutex
}

// ChangeKindSession carries no contents or identifiers of private threads.
// Streaming updates must not trigger replica, room, or proposal sync.
const (
	ChangeKindSession           = "task_session"
	ChangeKindSessionAssignment = "task_session_assignment"
)

// TeamHooks connects a Team to device state it does not own. Every hook is
// optional.
type TeamHooks struct {
	LocalHooks
	// Mounted reports whether a local thread mounts the project, which makes
	// the replica hydrate every file.
	Mounted func(projectID string) bool
	// Rekeyed runs after a published project moved from oldID to newID, so
	// the owner of sessions, schedules and business data can follow.
	Rekeyed func(oldID, newID string)
	// Removed runs after a replica was deleted (left, removed, purged).
	Removed func(projectID string)
	// SessionChanged only refreshes a mounted task session.
	SessionChanged func(projectID string)
	// Changed runs after a replica's content changed.
	Changed func(projectID string)
	// Notice reports something the user should read, such as a conflict copy.
	Notice func(projectID, text string)
}

var (
	_ Registry              = (*Team)(nil)
	_ memory.ProjectOverlay = (*Team)(nil)
)

// NewTeam builds the registry of the workspace mem. It starts disconnected.
func NewTeam(mem *memory.Store, hooks TeamHooks) *Team {
	return &Team{mem: mem, local: NewLocal(mem, hooks.LocalHooks), hooks: hooks, bypass: map[string]int{},
		hosts: map[string]*hostSlot{}, syncLocks: map[string]*sync.Mutex{}}
}

// Local returns the store of local projects.
func (t *Team) Local() *Local { return t.local }

// Memory returns the workspace's store.
func (t *Team) Memory() *memory.Store { return t.mem }

// Connect attaches the workspace to its primary server (the Dedicated
// Server): it installs the replica overlay and finishes a publish that a
// crash interrupted. It does not touch the network; call SyncAll for that.
// The LAN hosts next to it are attached with ConnectPeers.
func (t *Team) Connect(conn ServerConn) {
	if t == nil || t.mem == nil {
		return
	}
	slot := newHostSlot(conn, true)
	t.mu.Lock()
	if t.primary != nil {
		delete(t.hosts, t.primary.conn.ServerID)
	}
	t.primary = slot
	t.hosts[slot.conn.ServerID] = slot // a peer under the same ID gives way
	t.mu.Unlock()
	t.mem.SetProjectOverlay(t)
	t.resumeRekeys()
}

// Disconnect detaches the workspace from its primary server. Replicas stay
// on disk as read-only caches unless deleteReplicas is set. The peers of
// ConnectPeers stay connected, and so do their replicas.
func (t *Team) Disconnect(deleteReplicas bool) {
	if t == nil || t.mem == nil {
		return
	}
	ids := t.Replicas()
	var conn ServerConn
	t.mu.Lock()
	if t.primary != nil {
		conn = t.primary.conn
		if t.hosts[conn.ServerID] == t.primary {
			delete(t.hosts, conn.ServerID)
		}
		t.primary = nil
	}
	left := len(t.hosts)
	t.mu.Unlock()
	if left == 0 {
		t.mem.SetProjectOverlay(nil)
	}
	if deleteReplicas {
		for _, id := range ids {
			o := t.origin(id)
			if otherServer(o, conn) || t.peerSlot(o.ServerID) != nil {
				continue // leaving one server does not delete another's projects
			}
			_, _ = t.dropReplica(id, nil, false)
		}
	}
}

// Connected reports whether the primary server is configured.
func (t *Team) Connected() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.primary != nil
}

// Conn returns the connection to the primary server (zero when
// disconnected).
func (t *Team) Conn() ServerConn {
	if t == nil {
		return ServerConn{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.primary == nil {
		return ServerConn{}
	}
	return t.primary.conn
}

// Online reports whether the last request reached the primary server.
func (t *Team) Online() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	h := t.primary
	t.mu.Unlock()
	return h != nil && h.online()
}

// primarySlot returns the primary server's slot, or nil.
func (t *Team) primarySlot() *hostSlot {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.primary
}

func (t *Team) setOnline(on bool) {
	if h := t.primarySlot(); h != nil {
		h.setOnline(on)
	}
}

// noteErr records whether err means the primary server is unreachable.
func (t *Team) noteErr(err error) error {
	return t.primarySlot().note(err)
}

// client returns the client of the primary server.
func (t *Team) client() (*Client, error) {
	h := t.primarySlot()
	if h == nil {
		return nil, fmt.Errorf("%w: no team server connected", ErrOffline)
	}
	return h.cli, nil
}

// ---------- Registry ----------

// For returns the store for a project: Remote while connected, else Local.
func (t *Team) For(id string) Store { return t.All() }

// All returns the store over every project of the workspace.
func (t *Team) All() Store {
	if !t.AnyConnected() {
		return t.local
	}
	return &Remote{Local: t.local, t: t}
}

// Me returns the signed-in identity while connected, else the local one.
func (t *Team) Me() Member {
	c := t.Conn()
	if c.Handle == "" {
		return t.local.me()
	}
	return Member{UID: c.UID, Handle: c.Handle, DisplayName: c.DisplayName, Role: RoleOwner}
}

// ---------- memory.ProjectOverlay ----------

// Dir: replicas live in the ordinary projects directory.
func (t *Team) Dir(string) (string, bool, bool) { return "", false, false }

// List: replicas are listed by the store itself.
func (t *Team) List(bool) []string { return nil }

// Mutator routes the writes of a replica to the server. Local projects, and a
// replica inside a local-only section, keep the store's own code path.
func (t *Team) Mutator(slug string) (memory.ProjectBackend, bool) {
	if !TeamProjectID(slug) {
		return nil, false
	}
	t.mu.Lock()
	skip := len(t.hosts) == 0 || t.bypass[slug] > 0
	t.mu.Unlock()
	if skip || !t.isReplica(slug) {
		return nil, false
	}
	return &Remote{Local: t.local, t: t}, true
}

// localOnly runs fn with the overlay stepping aside for slug, for the changes
// that belong to this device alone.
func (t *Team) localOnly(slug string, fn func()) {
	t.mu.Lock()
	t.bypass[slug]++
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		if t.bypass[slug]--; t.bypass[slug] <= 0 {
			delete(t.bypass, slug)
		}
		t.mu.Unlock()
	}()
	fn()
}

// ---------- Replica files ----------

const (
	replicaOriginFile  = "replica.json"
	replicaStateFile   = "replica_files.json"
	replicaMembersFile = "members.json"
	replicaOutboxFile  = "outbox.json"
)

// replicaFile is one manifest row as the replica knows it.
type replicaFile struct {
	SHA       string    `json:"sha256"` // the server's version
	Seq       uint64    `json:"seq"`
	Size      int64     `json:"size"`
	Type      string    `json:"type,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	// Local is the hash the local copy had when the syncer last wrote or
	// checked it; "" means the file has not been fetched.
	Local string `json:"local,omitempty"`
}

type replicaState struct {
	Files     map[string]replicaFile `json:"files"`
	PrefixRev string                 `json:"prefix_rev,omitempty"`
}

type outboxItem struct {
	Kind string       `json:"kind"` // "note" | "todo"
	Note *NoteRequest `json:"note,omitempty"`
	Todo *TodoOp      `json:"todo,omitempty"`
}

func (t *Team) dir(slug string) string {
	return filepath.Join(t.mem.Root(), "projects", slug)
}

func (t *Team) metaPath(slug, name string) string {
	return filepath.Join(t.dir(slug), "_meta", name)
}

func (t *Team) isReplica(slug string) bool {
	if !TeamProjectID(slug) {
		return false
	}
	t.originMu.RLock()
	defer t.originMu.RUnlock()
	_, err := os.Stat(t.metaPath(slug, replicaOriginFile))
	return err == nil
}

// Replicas returns the IDs of the Team Projects joined on this device.
func (t *Team) Replicas() []string {
	entries, err := os.ReadDir(filepath.Join(t.mem.Root(), "projects"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && t.isReplica(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

func readJSON(p string, v any) bool {
	b, err := os.ReadFile(p)
	return err == nil && json.Unmarshal(b, v) == nil
}

func writeJSON(p string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, b)
}

// otherServer reports whether a replica with origin o belongs to a team
// server other than conn's. A replica made before origins recorded the
// server, and a connection that does not know its server's ID, match
// anything: only two different IDs are a mismatch.
func otherServer(o memory.ProjectOrigin, conn ServerConn) bool {
	return o.ServerID != "" && conn.ServerID != "" && o.ServerID != conn.ServerID
}

// ForeignReplica reports whether the Team Project id is a replica of a team
// server this Team is not connected to: neither the primary nor one of the
// peers. Syncing leaves such a replica alone: a connected server answering
// "not found" for it says nothing about the server it came from.
func (t *Team) ForeignReplica(id string) bool {
	slug := t.mem.ResolveProjectAlias(id)
	return t.isReplica(slug) && t.AnyConnected() && t.hostFor(slug) == nil
}

func (t *Team) origin(slug string) memory.ProjectOrigin {
	o, _ := t.readOrigin(slug)
	return o
}

func (t *Team) readOrigin(slug string) (memory.ProjectOrigin, error) {
	t.originMu.RLock()
	defer t.originMu.RUnlock()
	var o memory.ProjectOrigin
	data, err := os.ReadFile(t.metaPath(slug, replicaOriginFile))
	if err != nil {
		return o, err
	}
	if err = json.Unmarshal(data, &o); err != nil {
		return memory.ProjectOrigin{}, err
	}
	return o, nil
}

func (t *Team) saveOrigin(slug string, o memory.ProjectOrigin) error {
	t.originMu.Lock()
	defer t.originMu.Unlock()
	o.ProjectID = slug
	return writeJSON(t.metaPath(slug, replicaOriginFile), o)
}

func (t *Team) role(slug string) Role {
	if r, ok := ParseRole(t.origin(slug).Role); ok {
		return r
	}
	return RoleViewer
}

func (t *Team) loadState(slug string) replicaState {
	var st replicaState
	readJSON(t.metaPath(slug, replicaStateFile), &st)
	if st.Files == nil {
		st.Files = map[string]replicaFile{}
	}
	return st
}

func (t *Team) saveState(slug string, st replicaState) error {
	return writeJSON(t.metaPath(slug, replicaStateFile), st)
}

func (t *Team) manifestSHA(slug, rel string) (string, bool) {
	f, ok := t.loadState(slug).Files[rel]
	return f.SHA, ok
}

func sortEntries(list []FileEntry) {
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
}

// decorate adds what only the server knows to a replica's Info: who the
// caller is on the project's own server, and whether that server answers.
func (t *Team) decorate(inf Info) Info {
	h := t.hostFor(inf.ID)
	c := t.Conn()
	if h != nil {
		c = h.conn
	}
	inf.Published = true
	inf.EffScope = ScopeShared
	inf.Stale = h == nil || !h.online()
	inf.Me = Member{UID: c.UID, Handle: c.Handle, DisplayName: c.DisplayName, Role: inf.MyRole}
	var members []Member
	if readJSON(t.metaPath(inf.ID, replicaMembersFile), &members) && len(members) > 0 {
		inf.Members = members
	} else {
		inf.Members = []Member{inf.Me}
	}
	return inf
}

// alwaysHydrated reports whether a file is fetched on every replica: what the
// prompt, the views and search read. Everything else is fetched for a pinned
// or mounted project, or on first use.
func alwaysHydrated(rel string) bool {
	if strings.HasPrefix(rel, "wiki/") || strings.HasPrefix(rel, "modules_data/") {
		return true
	}
	switch rel {
	case "_meta/project.json", "todos.json", "biz.json", "sources/_links.json":
		return true
	}
	return strings.HasSuffix(strings.ToLower(rel), ".md")
}

func (t *Team) hydrateAll(slug string, o memory.ProjectOrigin) bool {
	return o.Pinned || (t.hooks.Mounted != nil && t.hooks.Mounted(slug))
}

// setWritable makes a replica's shared files writable, or read-only (0o400) for
// a viewer so that an overwrite of any synced file fails at the filesystem.
// Directories stay 0o700 so atomic renames, conflict quarantine, and workspace
// or TempDir cleanup never hit directory unlink EACCES; _meta and _conflicts
// stay writable for device-local bookkeeping.
func setWritable(dir string, writable bool) {
	fileMode := fs.FileMode(0o600)
	if !writable {
		fileMode = 0o400
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && (d.Name() == "_meta" || d.Name() == "_conflicts") {
				return filepath.SkipDir
			}
			_ = os.Chmod(p, 0o700)
			return nil
		}
		if d.Type().IsRegular() {
			_ = os.Chmod(p, fileMode)
		}
		return nil
	})
}

// storePrefix keeps a prefix revision the server cut, where
// EnsurePrefixRevision looks for a replica's.
func storePrefix(dir string, block PrefixBlock) error {
	if !validRev(block.Rev) || revOf(block.Text) != block.Rev {
		return fmt.Errorf("project: the server sent an invalid prefix revision %q", block.Rev)
	}
	prefixMu.Lock()
	defer prefixMu.Unlock()
	if err := writeFileAtomic(filepath.Join(prefixDir(dir), block.Rev+".txt"), []byte(block.Text)); err != nil {
		return err
	}
	return writeJSON(filepath.Join(prefixDir(dir), "current.json"), prefixCurrent{
		ProjectID:       block.ProjectID,
		Rev:             block.Rev,
		CreatedAt:       prefixNow().UTC(),
		InContextTokens: block.InContextTokens,
		InContextFiles:  block.InContextFiles,
		ManifestCount:   block.ManifestCount,
	})
}

// ---------- Pull ----------

// SyncAll flushes the outbox of, pushes local changes of, and pulls every
// replica of every connected server. Each server's replicas are synced on
// their own, at the same time, so one that does not answer delays nothing of
// another. It returns the first error of the primary server (an unreachable
// one is ErrOffline); what went wrong with a peer is kept on that peer
// (HostState) and returned only when there is no primary.
func (t *Team) SyncAll(ctx context.Context) error {
	if !t.AnyConnected() {
		return nil
	}
	groups := map[*hostSlot][]string{}
	for _, id := range t.Replicas() {
		if h := t.hostFor(id); h != nil {
			groups[h] = append(groups[h], id)
		}
	}
	var (
		wg         sync.WaitGroup
		mu         sync.Mutex
		first      error
		firstPeer  error
		hasPrimary = t.Connected()
	)
	for h, ids := range groups {
		wg.Add(1)
		go func(h *hostSlot, ids []string) {
			defer wg.Done()
			err := t.syncList(ctx, ids)
			mu.Lock()
			defer mu.Unlock()
			if h.primary {
				first = err
			} else if firstPeer == nil {
				firstPeer = err
			}
		}(h, ids)
	}
	wg.Wait()
	if first == nil && !hasPrimary {
		return firstPeer
	}
	return first
}

// syncList syncs the given replicas, all of one server, and returns the
// first error. It stops at the first sign that the server is unreachable.
func (t *Team) syncList(ctx context.Context, ids []string) error {
	var first error
	for _, id := range ids {
		if err := t.Sync(ctx, id); err != nil && first == nil {
			first = err
		}
		if errors.Is(first, ErrOffline) {
			break
		}
	}
	return first
}

// Sync brings one replica up to date in both directions, with the server it
// came from.
func (t *Team) Sync(ctx context.Context, id string) error {
	slug := t.mem.ResolveProjectAlias(id)
	if !t.isReplica(slug) {
		return fmt.Errorf("%w: %s is not a joined Team Project", ErrNotFound, id)
	}
	mu := t.syncLock(slug)
	mu.Lock()
	defer mu.Unlock()
	err := t.syncLocked(ctx, slug)
	if t.movedSwitch(ctx, slug, err) {
		// The project moved and the replica followed: what was waiting to
		// go up goes to the new server.
		err = t.syncLocked(ctx, slug)
	}
	var moved *MovedError
	if errors.As(err, &moved) {
		return nil // it waits for the server it moved to (MovedTo)
	}
	return err
}

// syncLocked is one round of Sync: outbox, local changes, pull.
func (t *Team) syncLocked(ctx context.Context, slug string) error {
	if err := t.flushOutbox(ctx, slug); err != nil {
		return err
	}
	if err := t.pushLocked(ctx, slug); err != nil {
		return err
	}
	return t.pullFrom(ctx, slug, false)
}

// HandleChanged is the primary server's WebSocket "changed" frame: pull the
// project it names. A "members" frame for a project with no replica needs
// nothing here; the project shows up among those that can be joined.
func (t *Team) HandleChanged(ctx context.Context, kind, id string, seq uint64) {
	t.HandleChangedForHost(ctx, t.Conn().ServerID, kind, id, seq)
}

// HandleChangedForHost is HandleChanged for the frame of the server
// serverID, the primary or a peer. A frame about a replica that belongs to
// another server is dropped: after a project moved, its old host still
// announces changes, and two servers may use the same project ID.
func (t *Team) HandleChangedForHost(ctx context.Context, serverID, kind, id string, seq uint64) {
	slug := memory.SanitizeSlug(id)
	changed := func() {
		if t.hooks.Changed != nil {
			t.hooks.Changed(slug)
		}
	}
	replica := t.isReplica(slug)
	if replica {
		if o := t.origin(slug); serverID != "" && o.ServerID != "" && o.ServerID != serverID {
			return
		}
	}
	if kind == ChangeKindSession {
		// Live task progress arrives every 350ms. It refreshes the mounted
		// task session only, also on the host of a project, where a full
		// change would reload the room, work and loops each time.
		if t.hooks.SessionChanged != nil {
			t.hooks.SessionChanged(slug)
		}
		return
	}
	if !replica {
		changed()
		return
	}
	switch kind {
	case "artifacts", ChangeKindChat, ChangeKindTaskRuns, ChangeKindSessionAssignment:
		// Deliverables, the room and its task runs live on the server only:
		// there is nothing to pull.
		changed()
		return
	}
	mu := t.syncLock(slug)
	mu.Lock()
	// Run full syncLocked (flushOutbox -> pushLocked -> pullFrom) instead of
	// pullLocked alone so any unpushed non-overlapping local edits on disk are
	// sent with their known base hash (f.Local) to the server's 3-way merge
	// (merge3) before pulling, rather than preemptively shunting them to _conflicts/.
	err := t.syncLocked(ctx, slug)
	mu.Unlock()
	if err != nil && !errors.Is(err, ErrOffline) && t.hooks.Notice != nil && !errors.Is(err, ErrGone) {
		t.hooks.Notice(slug, "同步团队项目失败："+err.Error())
	}
}

func (t *Team) pullAfterWrite(ctx context.Context, slug string) error {
	t.syncLock(slug).Lock()
	defer t.syncLock(slug).Unlock()
	if err := t.pullLocked(ctx, slug); err != nil && !errors.Is(err, ErrOffline) {
		return err
	}
	return nil // the write is on the server; a failed pull is retried at the next sync
}

// conflictCopy moves a local file aside into _conflicts/.
func (t *Team) conflictCopy(slug, rel string) string {
	dir := t.dir(slug)
	handle := t.handleFor(slug)
	dst := filepath.Join("_conflicts", filepath.FromSlash(rel)+"."+handle+"."+time.Now().Format("20060102-150405"))
	abs := filepath.Join(dir, dst)
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return ""
	}
	if err := os.Rename(filepath.Join(dir, filepath.FromSlash(rel)), abs); err != nil {
		return ""
	}
	return filepath.ToSlash(dst)
}

func (t *Team) notice(slug, text string) {
	if t.hooks.Notice != nil {
		t.hooks.Notice(slug, text)
	}
}

// fetchInto downloads rel into the replica and records it in st.
func (t *Team) fetchInto(ctx context.Context, c *Client, slug, rel string, st *replicaState, writable bool) error {
	abs, err := safeJoin(t.dir(slug), rel)
	if err != nil {
		return err
	}
	have, _ := hashFile(abs)
	data, sum, same, err := c.GetFile(ctx, slug, rel, have)
	if err != nil {
		return err
	}
	if !same {
		mode := fs.FileMode(0o600)
		if !writable {
			mode = 0o400
		}
		if runtime.GOOS == "windows" {
			// Windows requires write access on the one file being replaced.
			_ = os.Chmod(abs, 0o600)
		}
		if err := writeFileAtomicMode(abs, data, mode); err != nil {
			if !writable {
				_ = os.Chmod(abs, 0o400)
			}
			return err
		}
	} else if !writable {
		_ = os.Chmod(abs, 0o400)
	}
	f := st.Files[rel]
	f.Local = sum
	if f.SHA == "" {
		f.SHA = sum
	}
	st.Files[rel] = f
	return nil
}

// hydrateOne fetches a single file that was only a manifest row so far.
func (t *Team) hydrateOne(ctx context.Context, slug, rel string) error {
	c, err := t.clientOf(slug)
	if err != nil {
		return err
	}
	t.syncLock(slug).Lock()
	defer t.syncLock(slug).Unlock()
	st := t.loadState(slug)
	writable := t.role(slug).CanEdit()
	if err := t.fetchInto(ctx, c, slug, rel, &st, writable); err != nil {
		return t.noteFor(slug, err)
	}
	return t.saveState(slug, st)
}

// pullLocked applies what changed on the server since the replica's sequence.
// Every step is idempotent by hash, so a pull that was cut short is simply
// run again.
func (t *Team) pullLocked(ctx context.Context, slug string) error {
	return t.pullFrom(ctx, slug, true)
}

// pullFrom is pullLocked; follow says whether a "moved to another server"
// answer may be followed, which it is once.
func (t *Team) pullFrom(ctx context.Context, slug string, follow bool) error {
	h, ok, err := t.syncHost(slug)
	if err != nil {
		return err
	}
	if !ok {
		// A project of a server that is not connected. A connected one would
		// answer 404 or 403, which below means "no longer a member" and
		// deletes the replica; and a pull that got through would rewrite
		// the origin. Neither may happen: leave it as it is.
		return nil
	}
	c := h.cli
	o := t.origin(slug)
	st := t.loadState(slug)
	since := o.Seq
	if len(st.Files) == 0 {
		since = 0 // first pull, or the bookkeeping was lost
	}
	res, err := c.Manifest(ctx, slug, since)
	var moved *MovedError
	switch {
	case errors.As(err, &moved):
		// The project lives on another server now. This is not a purge: the
		// replica follows it there, or waits until that server is connected.
		h.setOnline(true)
		if !follow {
			return err
		}
		if t.followMove(ctx, slug, moved.Redirect) {
			return t.pullFrom(ctx, slug, false)
		}
		return nil
	case errors.Is(err, ErrGone):
		_, _ = t.dropReplica(slug, nil, true)
		return nil
	case errors.Is(err, ErrForbidden), errors.Is(err, ErrNotFound):
		// No longer a member: the replica goes, private threads stay.
		h.setOnline(true)
		_, _ = t.dropReplica(slug, nil, false)
		return nil
	case err != nil:
		return h.note(err)
	}
	h.setOnline(true)
	if res.Purged {
		_, _ = t.dropReplica(slug, nil, true)
		return nil
	}

	dir := t.dir(slug)
	writable := res.MyRole.CanEdit()
	all := t.hydrateAll(slug, o)
	changed := false
	for _, e := range res.Entries {
		rel, perr := cleanRelPath(e.Path)
		if perr != nil || !SharedPath(rel) {
			continue
		}
		abs, perr := safeJoin(dir, rel)
		if perr != nil {
			continue
		}
		prev, had := st.Files[rel]
		localSum, lerr := hashFile(abs)
		exists := lerr == nil
		// A local copy the syncer did not write and the scanner has not
		// pushed yet is the user's work: never overwrite it silently.
		dirty := exists && !TypedOnlyPath(rel) && localSum != prev.Local && localSum != e.SHA256

		if e.Deleted {
			if exists {
				if dirty {
					if kept := t.conflictCopy(slug, rel); kept != "" {
						t.notice(slug, fmt.Sprintf("%s 已被 %s 在服务器上删除；你的本地修改保存在 %s", rel, e.UpdatedBy, kept))
					}
				} else {
					if runtime.GOOS == "windows" {
						_ = os.Chmod(abs, 0o600)
					}
					_ = os.Remove(abs)
				}
				changed = true
			}
			delete(st.Files, rel)
			continue
		}

		f := replicaFile{SHA: e.SHA256, Seq: e.Seq, Size: e.Size, Type: e.Type, Summary: e.Summary,
			UpdatedBy: e.UpdatedBy, UpdatedAt: e.UpdatedAt, Local: prev.Local}
		st.Files[rel] = f
		wanted := all || alwaysHydrated(rel) || (had && prev.Local != "") || exists
		if !wanted || (exists && localSum == e.SHA256) {
			if exists && localSum == e.SHA256 {
				f.Local = e.SHA256
				st.Files[rel] = f
			}
			continue
		}
		if dirty {
			if kept := t.conflictCopy(slug, rel); kept != "" {
				t.notice(slug, fmt.Sprintf("%s 同时被 %s 修改；服务器版本已恢复，你的版本保存在 %s", rel, e.UpdatedBy, kept))
			}
		}
		if err := t.fetchInto(ctx, c, slug, rel, &st, writable); err != nil {
			if errors.Is(err, ErrNotFound) {
				continue // deleted again meanwhile; the next manifest says so
			}
			_ = t.saveState(slug, st)
			return h.note(err)
		}
		changed = true
	}

	// A project that became pinned or mounted: fetch what was left as rows.
	if all {
		for rel, f := range st.Files {
			if f.Local != "" {
				continue
			}
			if err := t.fetchInto(ctx, c, slug, rel, &st, writable); err != nil && !errors.Is(err, ErrNotFound) {
				_ = t.saveState(slug, st)
				return h.note(err)
			}
			changed = true
		}
	}

	if res.PrefixRev != "" && (res.PrefixRev != st.PrefixRev || CurrentPrefixRev(dir) != res.PrefixRev) {
		var block PrefixBlock
		if err := c.call(ctx, http.MethodGet, projectPath(slug, "prefix")+"?rev="+res.PrefixRev, nil, &block); err == nil {
			if storePrefix(dir, block) == nil {
				st.PrefixRev = res.PrefixRev
			}
		}
	}

	seqMoved := res.Seq != o.Seq || string(res.MyRole) != o.Role
	if _, err := os.Stat(t.metaPath(slug, replicaMembersFile)); seqMoved || err != nil {
		if inf, err := c.Info(ctx, slug); err == nil {
			_ = writeJSON(t.metaPath(slug, replicaMembersFile), inf.Members)
		}
	}

	if err := t.saveState(slug, st); err != nil {
		return err
	}
	o.ServerID, o.ServerURL = h.conn.ServerID, h.conn.URL
	o.Seq, o.Role, o.SyncedAt = res.Seq, string(res.MyRole), time.Now()
	if err := t.saveOrigin(slug, o); err != nil {
		return err
	}
	if res.Archived {
		return t.archiveLocal(slug) // archived for everyone: follow
	}
	setWritable(dir, writable)
	if (changed || seqMoved) && t.hooks.Changed != nil {
		t.hooks.Changed(slug)
	}
	return nil
}

// ---------- Push: the outbound scanner ----------

// PushLocal sends the files of a replica that were changed directly on disk
// (an agent writing into deliverables/, say) to the server.
func (t *Team) PushLocal(ctx context.Context, id string) error {
	slug := t.mem.ResolveProjectAlias(id)
	if !t.isReplica(slug) {
		return nil
	}
	t.syncLock(slug).Lock()
	defer t.syncLock(slug).Unlock()
	return t.pushLocked(ctx, slug)
}

func (t *Team) pushLocked(ctx context.Context, slug string) error {
	h, ok, err := t.syncHost(slug)
	if err != nil {
		return err
	}
	if !ok {
		return nil // never push one server's files to another
	}
	c := h.cli
	dir := t.dir(slug)
	st := t.loadState(slug)
	if len(st.Files) == 0 {
		return nil // never pulled: nothing to compare with
	}
	role := t.role(slug)
	if !role.CanEdit() {
		// Only a repaired file needs replacement. Never unlock the entire
		// viewer replica during the scan, even for a short time.
		defer setWritable(dir, false)
	}

	type local struct{ sum string }
	found := map[string]local{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || rel == "_conflicts" || rel == "_meta" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !SharedPath(rel) || TypedOnlyPath(rel) {
			return nil
		}
		if sum, herr := hashFile(p); herr == nil {
			found[rel] = local{sum: sum}
		}
		return nil
	})

	dirtyState := false
	// restore puts the server's version back after a refused push.
	restore := func(rel, why string) error {
		kept := t.conflictCopy(slug, rel)
		f, known := st.Files[rel]
		if known {
			f.Local = ""
			st.Files[rel] = f
			if err := t.fetchInto(ctx, c, slug, rel, &st, role.CanEdit()); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		dirtyState = true
		if kept != "" {
			t.notice(slug, fmt.Sprintf("%s %s；你的版本保存在 %s", rel, why, kept))
		}
		return nil
	}
	refused := func(rel string, err error) (bool, error) {
		var ce *ConflictError
		switch {
		case errors.As(err, &ce):
			who := ce.CurrentBy
			if who == "" {
				who = "其他成员"
			}
			why := "已被 " + who + " 修改，服务器版本已恢复"
			if ce.ProposalID != "" {
				why += "，你的版本已提交为待审提议 " + ce.ProposalID
			}
			return true, restore(rel, why)
		case errors.Is(err, ErrForbidden), errors.Is(err, ErrInvalid):
			return true, restore(rel, "不能由你修改，已恢复为服务器版本")
		}
		return false, err
	}

	var pushErr error
	for rel, lf := range found {
		f, known := st.Files[rel]
		if known && (lf.sum == f.Local || lf.sum == f.SHA) {
			if f.Local != lf.sum {
				f.Local = lf.sum
				st.Files[rel], dirtyState = f, true
			}
			continue
		}
		if !role.CanEdit() {
			if pushErr = restore(rel, "是只读副本中的本地修改，已恢复为服务器版本"); pushErr != nil {
				break
			}
			continue
		}
		if known && f.Local == "" {
			// Created locally where the server has a file this device never
			// fetched: that is a conflict, not an overwrite.
			if pushErr = restore(rel, "与服务器上的同名文件冲突，服务器版本已恢复"); pushErr != nil {
				break
			}
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if rerr != nil {
			continue
		}
		res, werr := c.PutFile(ctx, slug, rel, data, f.SHA)
		if werr != nil {
			if handled, herr := refused(rel, werr); handled && herr == nil {
				continue
			} else if herr != nil {
				werr = herr
			}
			pushErr = werr
			break
		}
		f.SHA, f.Local, f.Size, f.Seq = res.SHA256, res.SHA256, int64(len(data)), res.Seq
		f.UpdatedBy, f.UpdatedAt = "@"+h.conn.Handle, time.Now()
		if f.Type == "" {
			f.Type = fileType(filepath.Base(rel))
		}
		if res.Merged {
			// The server combined this version with somebody else's: take the
			// result, unless the file changed again meanwhile. Local stays
			// empty until it is here, so an edit of the unmerged text is never
			// pushed as if it were based on the merged one.
			f.Local = ""
			st.Files[rel] = f
			if sum, herr := hashFile(filepath.Join(dir, filepath.FromSlash(rel))); herr == nil && sum == lf.sum {
				_ = t.fetchInto(ctx, c, slug, rel, &st, true)
			}
			f = st.Files[rel]
		}
		st.Files[rel], dirtyState = f, true
	}

	// A fetched file that is gone locally was deleted by the user.
	if pushErr == nil && role.CanEdit() {
		for rel, f := range st.Files {
			if f.Local == "" || TypedOnlyPath(rel) || rel == "OVERVIEW.md" {
				continue
			}
			if _, ok := found[rel]; ok {
				continue
			}
			if _, serr := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel))); serr == nil || !os.IsNotExist(serr) {
				continue
			}
			if _, derr := c.DeleteFile(ctx, slug, rel, f.SHA); derr != nil {
				var moved *MovedError
				if errors.Is(derr, ErrOffline) || errors.As(derr, &moved) {
					pushErr = derr
					break
				}
				// Refused or changed meanwhile: the next pull brings it back.
				f.Local = ""
				st.Files[rel], dirtyState = f, true
				continue
			}
			delete(st.Files, rel)
			dirtyState = true
		}
	}

	if dirtyState {
		if err := t.saveState(slug, st); err != nil {
			return err
		}
	}
	return h.note(pushErr)
}

// ---------- Typed writes with an offline outbox ----------

// writer returns the client for a typed write after the checks that need no
// server: the caller's role as of the last sync.
func (t *Team) writer(slug, need string) (*Client, error) {
	c, err := t.clientOf(slug)
	if err != nil {
		return nil, err
	}
	role := t.role(slug)
	if need == needManage && !role.CanManage() {
		return nil, fmt.Errorf("%w: only an owner of %s can do this", ErrForbidden, slug)
	}
	if need == needEdit && !role.CanEdit() {
		return nil, fmt.Errorf("%w: a %s cannot change the shared content of %s", ErrForbidden, role, slug)
	}
	return c, nil
}

func (t *Team) queue(slug string, item outboxItem) error {
	var box []outboxItem
	readJSON(t.metaPath(slug, replicaOutboxFile), &box)
	return writeJSON(t.metaPath(slug, replicaOutboxFile), append(box, item))
}

// Outbox returns how many offline creations of a project wait for the server.
func (t *Team) Outbox(id string) int {
	var box []outboxItem
	readJSON(t.metaPath(t.mem.ResolveProjectAlias(id), replicaOutboxFile), &box)
	return len(box)
}

// flushOutbox replays what was created offline. The keys make a replay that
// already reached the server a no-op there.
func (t *Team) flushOutbox(ctx context.Context, slug string) error {
	p := t.metaPath(slug, replicaOutboxFile)
	var box []outboxItem
	if !readJSON(p, &box) || len(box) == 0 {
		return nil
	}
	h, ok, err := t.syncHost(slug)
	if err != nil {
		return err
	}
	if !ok {
		return nil // the outbox waits for its own server
	}
	c := h.cli
	for len(box) > 0 {
		item := box[0]
		var err error
		switch {
		case item.Kind == "note" && item.Note != nil:
			err = c.call(ctx, http.MethodPost, projectPath(slug, "notes"), item.Note, nil)
			// The role may have changed while the device was offline.
			err = t.routeDenied(ctx, slug, Proposal{Op: OpAppendNote, Path: "notes.md", Content: item.Note.Text}, err)
		case item.Kind == "todo" && item.Todo != nil:
			err = c.call(ctx, http.MethodPost, projectPath(slug, "todos", "ops"), item.Todo, nil)
		}
		var moved *MovedError
		if errors.Is(err, ErrOffline) || errors.As(err, &moved) {
			// Nothing was taken: the item waits, for the server to come
			// back or for the replica to follow the project.
			_ = writeJSON(p, box)
			return h.note(err)
		}
		var routed *ProposedError
		switch {
		case errors.As(err, &routed):
			t.notice(slug, "你现在不能直接写入该项目，离线时创建的笔记已转存："+routed.Error())
		case err != nil:
			t.notice(slug, "离线时创建的内容未能提交到服务器："+err.Error())
		}
		box = box[1:]
	}
	h.setOnline(true)
	return os.Remove(p)
}

// AppendNote appends a note to a Team Project. Offline, the note goes to the
// outbox and into the replica's notes.md so that it reads back at once.
func (t *Team) AppendNote(ctx context.Context, id, source, text string) error {
	slug := t.mem.ResolveProjectAlias(id)
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("%w: a note needs text", ErrInvalid)
	}
	note := Proposal{Op: OpAppendNote, Path: "notes.md", Content: text}
	c, err := t.writer(slug, needEdit)
	// A replica whose server is not connected right now (the laptop that
	// hosts it is away) takes the note like one whose server does not answer.
	if err != nil && !(errors.Is(err, ErrOffline) && t.isReplica(slug) && t.AnyConnected()) {
		return t.routeDenied(ctx, slug, note, err)
	}
	req := NoteRequest{Text: text, Source: source, Key: newItemID("note", time.Now())}
	if err == nil {
		err = t.noteFor(slug, c.call(ctx, http.MethodPost, projectPath(slug, "notes"), req, nil))
	}
	var moved *MovedError
	if errors.Is(err, ErrOffline) || errors.As(err, &moved) {
		// The server is away, or the project moved and the replica has not
		// followed yet: the note waits in the outbox for the server the
		// replica syncs with next.
		if qerr := t.queue(slug, outboxItem{Kind: "note", Note: &req}); qerr != nil {
			return qerr
		}
		var lerr error
		t.localOnly(slug, func() {
			lerr = t.mem.AppendProjectNote(slug, "@"+t.handleFor(slug), strings.TrimSpace(source), text)
		})
		return lerr
	}
	if err != nil {
		return t.routeDenied(ctx, slug, note, err)
	}
	return t.pullAfterWrite(ctx, slug)
}

// ApplyTodoOp applies one change to the shared todos. Offline, adding a todo
// goes to the outbox; every other change needs the server.
func (t *Team) ApplyTodoOp(ctx context.Context, id string, op TodoOp) (Todo, error) {
	slug := t.mem.ResolveProjectAlias(id)
	c, err := t.writer(slug, needEdit)
	if err != nil {
		return Todo{}, err
	}
	if op.Op == TodoAdd && (op.Todo == nil || strings.TrimSpace(op.Todo.ID) == "") {
		key := op.Key
		op = NewTodoOp(TodoAdd, "", op.Todo)
		if strings.TrimSpace(key) != "" {
			op.Key = key
		}
	}
	if strings.TrimSpace(op.Key) == "" {
		op.Key = newItemID("todo-op", time.Now())
	}
	var res TodoResponse
	err = t.noteFor(slug, c.call(ctx, http.MethodPost, projectPath(slug, "todos", "ops"), op, &res))
	var moved *MovedError
	if (errors.Is(err, ErrOffline) || errors.As(err, &moved)) && op.Op == TodoAdd {
		p := filepath.Join(t.dir(slug), "todos.json")
		b, _ := os.ReadFile(p)
		todos, perr := ParseTodos(b)
		if perr != nil {
			return Todo{}, perr
		}
		todos, added, aerr := ApplyTodoOpTo(todos, op, slug, "@"+t.handleFor(slug), time.Now())
		if aerr != nil {
			return Todo{}, aerr
		}
		if qerr := t.queue(slug, outboxItem{Kind: "todo", Todo: &op}); qerr != nil {
			return Todo{}, qerr
		}
		return added, writeJSON(p, todos)
	}
	if err != nil {
		return Todo{}, err
	}
	return res.Todo, t.pullAfterWrite(ctx, slug)
}

// ---------- Members ----------

// SetMember adds a member (by user ID or @handle) or changes a role.
func (t *Team) SetMember(ctx context.Context, id, user string, role Role) ([]Member, error) {
	slug := t.mem.ResolveProjectAlias(id)
	c, err := t.writer(slug, needManage)
	if err != nil {
		return nil, err
	}
	var out struct {
		Members []Member `json:"members"`
	}
	if err := c.call(ctx, http.MethodPut, projectPath(slug, "members", pathUser(user)), MemberRequest{Role: string(role)}, &out); err != nil {
		return nil, t.noteFor(slug, err)
	}
	_ = writeJSON(t.metaPath(slug, replicaMembersFile), out.Members)
	return out.Members, t.pullAfterWrite(ctx, slug)
}

// RemoveMember removes a member (by user ID or @handle).
func (t *Team) RemoveMember(ctx context.Context, id, user string) ([]Member, error) {
	slug := t.mem.ResolveProjectAlias(id)
	c, err := t.writer(slug, needView)
	if err != nil {
		return nil, err
	}
	var out struct {
		Members []Member `json:"members"`
	}
	if err := c.call(ctx, http.MethodDelete, projectPath(slug, "members", pathUser(user)), nil, &out); err != nil {
		return nil, t.noteFor(slug, err)
	}
	return out.Members, t.pullAfterWrite(ctx, slug)
}

func pathUser(user string) string {
	return strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(user), "@"), "/", "")
}

// RefreshMembers fetches the members of a replica now.
func (t *Team) RefreshMembers(ctx context.Context, id string) ([]Member, error) {
	slug := t.mem.ResolveProjectAlias(id)
	c, err := t.clientOf(slug)
	if err != nil {
		return nil, err
	}
	inf, err := c.Info(ctx, slug)
	if err != nil {
		return nil, t.noteFor(slug, err)
	}
	if t.isReplica(slug) {
		_ = writeJSON(t.metaPath(slug, replicaMembersFile), inf.Members)
	}
	return inf.Members, nil
}

// dropReplica deletes a replica from this device. scrub also removes what
// personal memory recorded about the project (a compliance purge).
func (t *Team) dropReplica(slug string, sdb *memory.SessionDB, scrub bool) (memory.PurgeReceipt, error) {
	var receipt memory.PurgeReceipt
	var err error
	if !t.isReplica(slug) {
		return receipt, fmt.Errorf("%w: %s is not a joined Team Project", ErrNotFound, slug)
	}
	setWritable(t.dir(slug), true)
	if scrub {
		t.localOnly(slug, func() { receipt, err = t.mem.PurgeProject(slug, sdb) })
	}
	if rerr := os.RemoveAll(t.dir(slug)); rerr != nil && err == nil {
		err = rerr
	}
	_ = os.RemoveAll(filepath.Join(t.mem.Root(), "projects_archive", slug))
	if receipt.ProjectID == "" {
		receipt.ProjectID = slug
	}
	if t.hooks.Removed != nil {
		t.hooks.Removed(slug)
	}
	if t.hooks.Changed != nil {
		t.hooks.Changed(slug)
	}
	return receipt, err
}
