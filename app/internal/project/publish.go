package project

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agentlite/internal/memory"
)

// Publishing, joining and leaving: how a Team Project comes to and goes from
// this device.

const aliasFile = "project_aliases.json"

// rekeyJournal is <workspace>/.rekey-<old>.json: written before a published
// project's directory is renamed to its server ID and removed when every step
// is done, so that a crash in between is finished at the next start.
type rekeyJournal struct {
	Old       string    `json:"old"`
	New       string    `json:"new"`
	ServerID  string    `json:"server_id"`
	ServerURL string    `json:"server_url"`
	Role      string    `json:"role"`
	At        time.Time `json:"at"`
}

func (t *Team) journalPath(old string) string {
	return filepath.Join(t.mem.Root(), ".rekey-"+old+".json")
}

// PublishPlan says what publishing a local project would upload.
type PublishPlan struct {
	ProjectID     string   `json:"project_id"`
	Title         string   `json:"title"`
	ServerName    string   `json:"server_name"`
	Files         int      `json:"files"`
	Bytes         int64    `json:"bytes"`
	StaysOnDevice []string `json:"stays_on_device,omitempty"` // external folder mounts
	uploads       []ImportFile
	meta          memory.ProjectMeta
}

// PlanPublish checks that a project can be published and gathers its files.
func (t *Team) PlanPublish(ctx context.Context, id string) (PublishPlan, error) {
	h := t.primarySlot()
	if h == nil {
		return PublishPlan{}, fmt.Errorf("%w: no team server connected", ErrOffline)
	}
	return t.planPublish(id, h)
}

// planPublish is PlanPublish for the server of h.
func (t *Team) planPublish(id string, h *hostSlot) (PublishPlan, error) {
	meta, err := t.mem.GetProject(id)
	if err != nil {
		return PublishPlan{}, fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	if meta.Origin != nil {
		return PublishPlan{}, fmt.Errorf("%w: %s is already a Team Project", ErrInvalid, meta.ID)
	}
	if meta.Archived {
		return PublishPlan{}, fmt.Errorf("%w: %s is archived", ErrInvalid, meta.ID)
	}
	if EnforcedScope(meta, t.local.bizScope(meta.ID)) == ScopeIsolated {
		return PublishPlan{}, ErrVault
	}
	plan := PublishPlan{ProjectID: meta.ID, Title: meta.Title, ServerName: h.conn.ServerName, meta: meta}
	for _, m := range t.mem.ListExternalFolders(meta.ID) {
		plan.StaysOnDevice = append(plan.StaysOnDevice, m.Path)
	}
	err = filepath.WalkDir(meta.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == meta.Dir {
			return nil
		}
		rel, rerr := filepath.Rel(meta.Dir, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || rel == "_meta" || rel == "_conflicts" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !SharedPath(rel) || rel == "todos.json" || rel == "biz.json" {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		plan.uploads = append(plan.uploads, ImportFile{Path: rel, Data: data})
		plan.Bytes += int64(len(data))
		return nil
	})
	if err != nil {
		return PublishPlan{}, err
	}
	sort.Slice(plan.uploads, func(i, j int) bool { return plan.uploads[i].Path < plan.uploads[j].Path })
	plan.Files = len(plan.uploads)
	return plan, nil
}

// Publish turns a local project into a Team Project owned by the caller: it
// uploads the tree with its business data and todos, then re-keys the local
// directory to the server's ID and leaves an alias, so the old ID keeps
// resolving. A vault project is refused with ErrVault.
func (t *Team) Publish(ctx context.Context, id string) (Info, error) {
	h := t.primarySlot()
	if h == nil {
		return Info{}, fmt.Errorf("%w: no team server connected", ErrOffline)
	}
	return t.publishOn(ctx, h, id)
}

// publishOn is Publish to the server of h, the primary or a peer.
func (t *Team) publishOn(ctx context.Context, h *hostSlot, id string) (Info, error) {
	plan, err := t.planPublish(id, h)
	if err != nil {
		return Info{}, err
	}
	c := h.cli
	old := plan.meta.ID
	im := ImportMeta{Title: plan.meta.Title, Kind: plan.meta.Kind, Description: plan.meta.Description}
	if t.hooks.Biz != nil {
		if data, berr := t.hooks.Biz(old); berr == nil && len(data) > 0 {
			im.Biz = data
		}
	}
	if t.hooks.Todos != nil {
		if todos, terr := t.hooks.Todos(old); terr == nil {
			im.Todos = todos
		}
	}
	inf, err := c.Import(ctx, im, plan.uploads)
	if err != nil {
		return Info{}, h.note(err)
	}
	h.setOnline(true)
	conn := h.conn
	j := rekeyJournal{Old: old, New: inf.ID, ServerID: conn.ServerID, ServerURL: conn.URL, Role: string(RoleOwner), At: time.Now()}
	if !TeamProjectID(j.New) {
		return Info{}, fmt.Errorf("project: the server answered with an invalid project id %q", inf.ID)
	}
	if err := writeJSON(t.journalPath(old), j); err != nil {
		return Info{}, err
	}
	if err := t.rekey(j); err != nil {
		return Info{}, err
	}
	// The first pull records the manifest; every file already has the
	// server's hash, so nothing is downloaded.
	_ = t.Sync(ctx, j.New)
	return t.All().Info(ctx, j.New)
}

// rekey performs the steps of a journal. Each step is safe to repeat.
func (t *Team) rekey(j rekeyJournal) error {
	root := t.mem.Root()
	oldDir := filepath.Join(root, "projects", j.Old)
	newDir := filepath.Join(root, "projects", j.New)
	if _, err := os.Stat(newDir); err != nil {
		if _, oerr := os.Stat(oldDir); oerr != nil {
			// Neither exists: nothing left to move. Drop the journal.
			return os.Remove(t.journalPath(j.Old))
		}
		if err := os.Rename(oldDir, newDir); err != nil {
			return err
		}
	}
	// The header takes the new ID; device-only leftovers do not travel.
	metaPath := filepath.Join(newDir, "_meta", "project.json")
	var meta map[string]any
	if readJSON(metaPath, &meta) {
		meta["id"] = j.New
		meta["scope"] = string(ScopeShared)
		delete(meta, "dir")
		_ = writeJSON(metaPath, meta)
	}
	_ = os.RemoveAll(filepath.Join(newDir, "_meta", "prefix")) // revisions now come from the server
	if _, err := os.Stat(filepath.Join(newDir, "_meta", replicaOriginFile)); err != nil {
		o := memory.ProjectOrigin{ServerID: j.ServerID, ServerURL: j.ServerURL, ProjectID: j.New, Role: j.Role, Pinned: true}
		if err := writeJSON(filepath.Join(newDir, "_meta", replicaOriginFile), o); err != nil {
			return err
		}
	}
	if err := t.addAlias(j.Old, j.New); err != nil {
		return err
	}
	if t.hooks.Rekeyed != nil {
		t.hooks.Rekeyed(j.Old, j.New)
	}
	if err := os.Remove(t.journalPath(j.Old)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if t.hooks.Changed != nil {
		t.hooks.Changed(j.New)
	}
	return nil
}

// resumeRekeys finishes the publishes a crash interrupted.
func (t *Team) resumeRekeys() {
	matches, _ := filepath.Glob(filepath.Join(t.mem.Root(), ".rekey-*.json"))
	for _, p := range matches {
		var j rekeyJournal
		if !readJSON(p, &j) || j.Old == "" || !TeamProjectID(j.New) {
			_ = os.Remove(p)
			continue
		}
		_ = t.rekey(j)
	}
}

// Aliases returns the retired-ID → current-ID table of the workspace.
func (t *Team) Aliases() map[string]string {
	out := map[string]string{}
	readJSON(filepath.Join(t.mem.Root(), aliasFile), &out)
	return out
}

func (t *Team) addAlias(old, cur string) error {
	table := t.Aliases()
	// An ID that pointed at old now points at its successor too.
	for k, v := range table {
		if v == old {
			table[k] = cur
		}
	}
	table[old] = cur
	return writeJSON(filepath.Join(t.mem.Root(), aliasFile), table)
}

// Available returns the Team Projects the caller belongs to that have no
// replica on this device yet.
func (t *Team) Available(ctx context.Context) ([]Info, error) {
	c, err := t.client()
	if err != nil {
		return nil, err
	}
	list, err := c.List(ctx, false)
	if err != nil {
		return nil, t.noteErr(err)
	}
	t.setOnline(true)
	out := make([]Info, 0, len(list))
	for _, inf := range list {
		if !t.isReplica(inf.ID) {
			out = append(out, inf)
		}
	}
	return out, nil
}

// Join creates the replica of a Team Project the caller is a member of and
// pulls it with default hydration. If id is already joined on a secondary peer
// host, it refreshes that peer replica directly instead of failing.
func (t *Team) Join(ctx context.Context, id string) (Info, error) {
	slug := memory.SanitizeSlug(id)
	if t.isReplica(slug) {
		if slot := t.hostFor(slug); slot != nil {
			return t.joinOn(ctx, slot, slug)
		}
	}
	h := t.primarySlot()
	if h == nil {
		return Info{}, fmt.Errorf("%w: no team server connected", ErrOffline)
	}
	return t.joinOn(ctx, h, id)
}

// joinOn is Join on the server of h, the primary or a peer.
func (t *Team) joinOn(ctx context.Context, h *hostSlot, id string) (Info, error) {
	slug := memory.SanitizeSlug(id)
	if !TeamProjectID(slug) {
		return Info{}, fmt.Errorf("%w: %q is not a Team Project id", ErrInvalid, id)
	}
	if t.isReplica(slug) {
		if o := t.origin(slug); otherServer(o, h.conn) {
			return Info{}, fmt.Errorf("%w: %s is already joined from another server (%s)", ErrInvalid, slug, o.ServerID)
		}
		if err := t.Sync(ctx, slug); err != nil {
			return Info{}, err
		}
		return t.All().Info(ctx, slug)
	}
	inf, err := h.cli.Info(ctx, slug)
	if err != nil {
		return Info{}, h.note(err)
	}
	h.setOnline(true)
	if inf.Archived {
		return Info{}, fmt.Errorf("%w: %s is archived", ErrInvalid, slug)
	}
	return t.materialize(ctx, h, inf)
}

// materialize makes the replica directory of inf and pulls it.
func (t *Team) materialize(ctx context.Context, h *hostSlot, inf Info) (Info, error) {
	slug := inf.ID
	dir := t.dir(slug)
	if err := os.MkdirAll(filepath.Join(dir, "_meta"), 0o700); err != nil {
		return Info{}, err
	}
	conn := h.conn
	if err := t.saveOrigin(slug, memory.ProjectOrigin{ServerID: conn.ServerID, ServerURL: conn.URL, Role: string(inf.MyRole)}); err != nil {
		return Info{}, err
	}
	_ = writeJSON(t.metaPath(slug, replicaMembersFile), inf.Members)
	mu := t.syncLock(slug)
	mu.Lock()
	err := t.pullLocked(ctx, slug)
	mu.Unlock()
	if err != nil {
		_ = os.RemoveAll(dir) // half a replica is worse than none
		return Info{}, err
	}
	return t.All().Info(ctx, slug)
}

// CreateShared creates an empty Team Project on the server and joins it.
func (t *Team) CreateShared(ctx context.Context, in CreateInput) (Info, error) {
	h := t.primarySlot()
	if h == nil {
		return Info{}, fmt.Errorf("%w: no team server connected", ErrOffline)
	}
	in.ID, in.Scope = "", ScopeShared
	inf, err := h.cli.Create(ctx, in)
	if err != nil {
		return Info{}, h.note(err)
	}
	h.setOnline(true)
	return t.materialize(ctx, h, inf)
}

// Pin sets or clears "keep for offline": a pinned replica holds every file.
func (t *Team) Pin(ctx context.Context, id string, pinned bool) (Info, error) {
	slug := t.mem.ResolveProjectAlias(id)
	if !t.isReplica(slug) {
		return Info{}, fmt.Errorf("%w: %s is not a joined Team Project", ErrNotFound, id)
	}
	t.syncLock(slug).Lock()
	o := t.origin(slug)
	o.Pinned = pinned
	err := t.saveOrigin(slug, o)
	if err == nil && pinned {
		if perr := t.pullLocked(ctx, slug); perr != nil && !errors.Is(perr, ErrOffline) {
			err = perr
		}
	}
	t.syncLock(slug).Unlock()
	if err != nil {
		return Info{}, err
	}
	if t.hooks.Changed != nil {
		t.hooks.Changed(slug)
	}
	return t.All().Info(ctx, slug)
}

// Leave deletes the replica from this device. With quit it also gives up the
// membership on the server; otherwise the project can be joined again.
func (t *Team) Leave(ctx context.Context, id string, quit bool) error {
	slug := t.mem.ResolveProjectAlias(id)
	if !t.isReplica(slug) {
		return fmt.Errorf("%w: %s is not a joined Team Project", ErrNotFound, id)
	}
	if quit {
		c, err := t.clientOf(slug)
		if err != nil {
			return err
		}
		err = c.call(ctx, http.MethodDelete, projectPath(slug, "members", t.connOf(slug).UID), nil, nil)
		if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrGone) && !errors.Is(err, ErrForbidden) {
			return t.noteFor(slug, err)
		}
	}
	_, err := t.dropIfPresent(slug, nil, false)
	return err
}

// Archive archives a Team Project for every member. Owner only.
func (t *Team) Archive(ctx context.Context, id string) error {
	slug := t.mem.ResolveProjectAlias(id)
	c, err := t.writer(slug, needManage)
	if err != nil {
		return err
	}
	if err := c.call(ctx, http.MethodPost, projectPath(slug, "archive"), nil, nil); err != nil {
		return t.noteFor(slug, err)
	}
	// The server's "changed" frame may have archived the replica already.
	t.syncLock(slug).Lock()
	defer t.syncLock(slug).Unlock()
	if !t.isReplica(slug) {
		return nil
	}
	return t.archiveLocal(slug)
}

func (t *Team) archiveLocal(slug string) error {
	var err error
	setWritable(t.dir(slug), true)
	t.localOnly(slug, func() { err = t.mem.ArchiveProjectSpace(slug) })
	if t.hooks.Changed != nil {
		t.hooks.Changed(slug)
	}
	return err
}

// Purge removes a Team Project for good, for every member. Owner only. The
// members' replicas purge themselves at their next sync.
func (t *Team) Purge(ctx context.Context, id string) (memory.PurgeReceipt, error) {
	slug := t.mem.ResolveProjectAlias(id)
	c, err := t.writer(slug, needManage)
	if err != nil {
		return memory.PurgeReceipt{}, err
	}
	if err := c.call(ctx, http.MethodPost, projectPath(slug, "purge"), nil, nil); err != nil && !errors.Is(err, ErrGone) {
		return memory.PurgeReceipt{}, t.noteFor(slug, err)
	}
	return t.dropIfPresent(slug, nil, true)
}

// dropIfPresent deletes a replica unless a pull that ran meanwhile (the
// server's "changed" frame for this very change) has removed it already.
func (t *Team) dropIfPresent(slug string, sdb *memory.SessionDB, scrub bool) (memory.PurgeReceipt, error) {
	t.syncLock(slug).Lock()
	defer t.syncLock(slug).Unlock()
	if !t.isReplica(slug) {
		return memory.PurgeReceipt{ProjectID: slug}, nil
	}
	return t.dropReplica(slug, sdb, scrub)
}
