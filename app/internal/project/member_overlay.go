package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"time"
	"weak"

	"agentlite/internal/memory"
)

// MemberOverlay shows one member's store on the team server the Team Projects
// they belong to. The store sees the shared directories themselves, so reads
// need no copy; every write goes through Shared as that member, which checks
// the role and records the change. Membership is looked up on every call:
// somebody who was removed loses the project at once.
type MemberOverlay struct {
	// Reads of memory.ProjectBackend are the member's own store, which finds
	// the directory through Dir.
	*memory.Store
	shared   *Shared
	uid      string
	serverID string
	actor    func() (Actor, error)
}

var (
	_ memory.ProjectOriginOverlay = (*MemberOverlay)(nil)
	_ memory.ProjectBackend       = (*MemberOverlay)(nil)
	_ memory.WikiFiles            = (*MemberOverlay)(nil)
	_ memory.DeliverableFiles     = (*MemberOverlay)(nil)
	_ WorkLog                     = (*MemberOverlay)(nil)
)

// NewMemberOverlay returns the overlay of member uid for their store mem.
// actor returns the member as they are now, or an error once the account may
// not act any more.
func NewMemberOverlay(shared *Shared, mem *memory.Store, uid, serverID string, actor func() (Actor, error)) *MemberOverlay {
	o := &MemberOverlay{Store: mem, shared: shared, uid: uid, serverID: serverID, actor: actor}
	if mem != nil {
		key := weak.Make(mem)
		memberOverlays.Store(key, weak.Make(o))
		goruntime.AddCleanup(mem, func(key weak.Pointer[memory.Store]) { memberOverlays.Delete(key) }, key)
	}
	return o
}

// memberOverlays finds the overlay of a member's store. A memory.Store does
// not show its overlay, and the claim board and memory log are not part of
// the store's own interface. Both sides are weak, so an unloaded tenant is
// collected as before.
var memberOverlays sync.Map // weak.Pointer[memory.Store] → weak.Pointer[MemberOverlay]

// MemberOverlayOf returns the overlay made for mem, or nil: on every device,
// and for every store outside the team server.
func MemberOverlayOf(mem *memory.Store) *MemberOverlay {
	if mem == nil {
		return nil
	}
	if v, ok := memberOverlays.Load(weak.Make(mem)); ok {
		return v.(weak.Pointer[MemberOverlay]).Value()
	}
	return nil
}

// ---------- memory.ProjectOverlay ----------
//
// These run while the member's store is locked. Shared has a store of its
// own, so asking it is safe.

func (o *MemberOverlay) look(slug string) (projectRow, Role, string, bool) {
	if !TeamProjectID(slug) {
		return projectRow{}, "", "", false
	}
	o.shared.lock()
	defer o.shared.unlock()
	r, role, err := o.shared.access(Actor{UID: o.uid}, slug, needView)
	if err != nil {
		return projectRow{}, "", "", false
	}
	return r, role, o.shared.dir(r), true
}

func (o *MemberOverlay) Dir(slug string) (dir string, archived bool, ok bool) {
	r, _, dir, ok := o.look(slug)
	return dir, r.archived, ok
}

func (o *MemberOverlay) Origin(slug string) *memory.ProjectOrigin {
	r, role, _, ok := o.look(slug)
	if !ok {
		return nil
	}
	return &memory.ProjectOrigin{
		ServerID: o.serverID, ProjectID: r.id, Role: string(role), Seq: r.seq,
		SyncedAt: time.Unix(r.updatedAt, 0).UTC(),
	}
}

func (o *MemberOverlay) List(includeArchived bool) []string {
	ids, err := o.shared.memberProjects(o.uid, includeArchived)
	if err != nil {
		return nil
	}
	return ids
}

// Mutator claims every Team Project ID, member or not, so that a write to a
// project the member cannot see is refused instead of landing in their store.
func (o *MemberOverlay) Mutator(slug string) (memory.ProjectBackend, bool) {
	if !TeamProjectID(slug) {
		return nil, false
	}
	return o, true
}

// memberProjects returns the projects of a member without their details.
func (s *Shared) memberProjects(uid string, includeArchived bool) ([]string, error) {
	s.lock()
	defer s.unlock()
	rows, err := s.db.Query(`SELECT p.id FROM projects p JOIN project_members m ON m.project_id = p.id
		WHERE m.uid = ? AND (? OR p.archived_at IS NULL) ORDER BY p.created_at, p.id`, uid, includeArchived)
	if err != nil {
		return nil, err
	}
	var all []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		all = append(all, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, id := range all {
		if !s.purged(id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// ---------- Writes ----------

func (o *MemberOverlay) file(slug, rel string) ([]byte, error) {
	_, _, dir, ok := o.look(slug)
	if !ok {
		return nil, fmt.Errorf("%w: team project %s", ErrNotFound, slug)
	}
	return os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
}

// sha returns the hash of a project file, or "" when it is absent.
func (o *MemberOverlay) sha(slug, rel string) string {
	b, err := o.file(slug, rel)
	if err != nil {
		return ""
	}
	return hashBytes(b)
}

// base checks the hash a caller holds of the file it edited, short or full,
// and returns the full hash of the file as it is.
func (o *MemberOverlay) base(slug, rel, expected string) (string, error) {
	cur, err := o.file(slug, rel)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if expected = strings.TrimSpace(expected); expected != "" && !hashMatches(hashBytes(cur), expected) {
		return "", &ConflictError{Path: rel, CurrentHash: memory.ContentHash(string(cur))}
	}
	if err != nil {
		return "", nil
	}
	return hashBytes(cur), nil
}

// propose keeps a write that the member's role does not allow as a proposal,
// as it happens on their own devices.
func (o *MemberOverlay) propose(a Actor, slug string, p Proposal, err error) error {
	if !errors.Is(err, ErrForbidden) {
		return err
	}
	saved, perr := o.shared.Propose(a, slug, p)
	if perr != nil {
		return err
	}
	return &ProposedError{Proposal: saved}
}

// SetProjectScope: a Team Project is shared and stays so.
func (o *MemberOverlay) SetProjectScope(slug, scope string) error {
	if strings.EqualFold(strings.TrimSpace(scope), string(ScopeShared)) {
		return nil
	}
	return fmt.Errorf("%w: %s is a Team Project; its scope cannot change", ErrInvalid, slug)
}

func (o *MemberOverlay) ArchiveProjectSpace(slug string) error {
	a, err := o.actor()
	if err != nil {
		return err
	}
	return o.shared.Archive(a, slug)
}

func (o *MemberOverlay) AddProjectSource(slug, filename string, data []byte) (string, error) {
	a, err := o.actor()
	if err != nil {
		return "", err
	}
	base := filepath.Base(strings.TrimSpace(filename))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "", errors.New("invalid source filename")
	}
	rel := "sources/" + base
	if _, ferr := o.file(slug, rel); ferr == nil {
		// As locally: an existing source is never silently overwritten.
		ext := filepath.Ext(base)
		rel = fmt.Sprintf("sources/%s_%d%s", strings.TrimSuffix(base, ext), time.Now().Unix(), ext)
	}
	if _, err := o.shared.PutFile(a, slug, rel, data, ""); err != nil {
		return "", o.propose(a, slug, sourceProposal(rel, data), err)
	}
	dir, _, err := o.shared.ProjectDir(a, slug)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.FromSlash(rel)), nil
}

func (o *MemberOverlay) UpdateProjectOverview(slug, content, expectedHash string) (string, error) {
	a, err := o.actor()
	if err != nil {
		return "", err
	}
	base, err := o.base(slug, "OVERVIEW.md", expectedHash)
	if err != nil {
		return "", err
	}
	if _, err := o.shared.PutOverview(a, slug, content, base); err != nil {
		return "", o.propose(a, slug, Proposal{Op: OpUpdateOverview, Path: "OVERVIEW.md", Content: content, BaseHash: base}, err)
	}
	cur, err := o.file(slug, "OVERVIEW.md")
	return memory.ContentHash(string(cur)), err
}

// AppendProjectNote appends a note. Shared stamps the author.
func (o *MemberOverlay) AppendProjectNote(slug, _, source, note string) error {
	a, err := o.actor()
	if err != nil {
		return err
	}
	if _, err := o.shared.AppendNote(a, slug, NoteRequest{Text: note, Source: source}); err != nil {
		return o.propose(a, slug, Proposal{Op: OpAppendNote, Path: "notes.md", Content: note}, err)
	}
	return nil
}

func (o *MemberOverlay) SetProjectRules(slug, content string) (string, error) {
	a, err := o.actor()
	if err != nil {
		return "", err
	}
	base := o.sha(slug, "AGENTS.md")
	res, err := o.shared.PutRules(a, slug, content, base)
	if err != nil {
		return "", o.propose(a, slug, Proposal{Op: OpSetRules, Path: "AGENTS.md", Content: content, BaseHash: base}, err)
	}
	return res.SHA256, nil
}

func (o *MemberOverlay) WriteProjectSubpage(slug, name, content, expectedHash string) (string, error) {
	a, err := o.actor()
	if err != nil {
		return "", err
	}
	fname, err := SubpageFile(name)
	if err != nil {
		return "", err
	}
	base, err := o.base(slug, fname, expectedHash)
	if err != nil {
		return "", err
	}
	if _, err := o.shared.PutSubpage(a, slug, name, content, base); err != nil {
		return "", o.propose(a, slug, Proposal{Op: OpWriteSubpage, Path: fname, Content: content, BaseHash: base}, err)
	}
	cur, err := o.file(slug, fname)
	return memory.ContentHash(string(cur)), err
}

// External folders are folders of a device; the server has none to offer.
func (o *MemberOverlay) BindExternalFolder(slug, _, _ string) ([]memory.ExternalMount, error) {
	return nil, fmt.Errorf("%w: a folder can be bound to %s only on your own device, not on the team server", ErrInvalid, slug)
}

func (o *MemberOverlay) UnbindExternalFolder(slug, _ string) ([]memory.ExternalMount, error) {
	return nil, fmt.Errorf("%w: %s has no bound folders on the team server", ErrInvalid, slug)
}

func (o *MemberOverlay) LinkProjectSource(slug, srcProjectID, relPath, label string) ([]memory.SourceLink, error) {
	a, err := o.actor()
	if err != nil {
		return nil, err
	}
	src := memory.SanitizeSlug(srcProjectID)
	if !TeamProjectID(src) {
		return nil, fmt.Errorf("%w: a Team Project links only to Team Projects of the same server", ErrInvalid)
	}
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return nil, err
	}
	links := o.Store.ListSourceLinks(slug)
	for _, ln := range links {
		if ln.FromProject == src && ln.RelPath == rel {
			return links, nil
		}
	}
	links = append(links, memory.SourceLink{FromProject: src, RelPath: rel, Label: strings.TrimSpace(label), AddedAt: time.Now()})
	if _, err := o.shared.PutLinks(a, slug, links, o.sha(slug, "sources/_links.json")); err != nil {
		return nil, err
	}
	return o.Store.ListSourceLinks(slug), nil
}

// PurgeProject is refused: purging erases the project for every member and
// needs an owner's confirmation, which nobody can give to an agent here.
func (o *MemberOverlay) PurgeProject(slug string, _ *memory.SessionDB) (memory.PurgeReceipt, error) {
	return memory.PurgeReceipt{}, fmt.Errorf("%w: %s is a Team Project; an owner purges it from their own Agent Lite", ErrForbidden, slug)
}

// ---------- memory.WikiFiles ----------

func (o *MemberOverlay) WriteWikiFile(slug, rel string, data []byte) error {
	a, err := o.actor()
	if err != nil {
		return err
	}
	rel = "wiki/" + rel
	base := o.sha(slug, rel)
	if _, err := o.shared.PutFile(a, slug, rel, data, base); err != nil {
		return o.propose(a, slug, Proposal{Op: OpWikiWrite, Path: rel, Content: string(data), BaseHash: base}, err)
	}
	return nil
}

func (o *MemberOverlay) RemoveWikiFile(slug, rel string) error {
	a, err := o.actor()
	if err != nil {
		return err
	}
	rel = "wiki/" + rel
	_, err = o.shared.DeleteFile(a, slug, rel, o.sha(slug, rel))
	return err
}

// ---------- memory.DeliverableFiles ----------

func (o *MemberOverlay) WriteProjectDeliverable(slug, rel string, data []byte, expectedHash string) (string, error) {
	a, err := o.actor()
	if err != nil {
		return "", err
	}
	norm, err := memory.NormalizeDeliverablePath(rel)
	if err != nil {
		return "", err
	}
	base, err := o.base(slug, norm, expectedHash)
	if err != nil {
		return "", err
	}
	res, err := o.shared.PutFile(a, slug, norm, data, base)
	if err != nil {
		propOp := OpWriteFile
		return "", o.propose(a, slug, Proposal{Op: propOp, Path: norm, Content: string(data), BaseHash: base}, err)
	}
	return res.SHA256, nil
}

func (o *MemberOverlay) RemoveProjectDeliverable(slug, rel, expectedHash string) error {
	a, err := o.actor()
	if err != nil {
		return err
	}
	norm, err := memory.NormalizeDeliverablePath(rel)
	if err != nil {
		return err
	}
	base, err := o.base(slug, norm, expectedHash)
	if err != nil {
		return err
	}
	_, err = o.shared.DeleteFile(a, slug, norm, base)
	return err
}

// ---------- WorkLog ----------

func (o *MemberOverlay) WorkItems(_ context.Context, id string) ([]WorkItem, error) {
	a, err := o.actor()
	if err != nil {
		return nil, err
	}
	return o.shared.ListWorkItems(a, id)
}

func (o *MemberOverlay) UpsertWorkItem(_ context.Context, id string, in WorkItemInput) (WorkItem, error) {
	a, err := o.actor()
	if err != nil {
		return WorkItem{}, err
	}
	return o.shared.UpsertWorkItem(a, id, in)
}

func (o *MemberOverlay) ClaimWorkItem(_ context.Context, id string, req WorkClaimRequest) (ClaimResult, error) {
	a, err := o.actor()
	if err != nil {
		return ClaimResult{}, err
	}
	return o.shared.ClaimOrCreateWorkItem(a, id, req.WorkItemInput, req.ThreadID, req.Lease())
}

func (o *MemberOverlay) ReleaseWorkItem(_ context.Context, id, itemID string, req WorkReleaseRequest) (WorkItem, error) {
	a, err := o.actor()
	if err != nil {
		return WorkItem{}, err
	}
	return o.shared.ReleaseWorkItem(a, id, itemID, req.ThreadID, req.NextStatus)
}

func (o *MemberOverlay) MemoryLog(_ context.Context, id string, afterSeq uint64) (MemoryLogResponse, error) {
	a, err := o.actor()
	if err != nil {
		return MemoryLogResponse{}, err
	}
	entries, c, err := o.shared.ListMemoryEntries(a, id, afterSeq)
	return MemoryLogResponse{Entries: entries, Compaction: c}, err
}

func (o *MemberOverlay) AppendMemory(_ context.Context, id string, in MemoryEntryInput) (MemoryEntry, error) {
	a, err := o.actor()
	if err != nil {
		return MemoryEntry{}, err
	}
	return o.shared.AppendMemoryEntry(a, id, in)
}

func (o *MemberOverlay) CompactMemory(_ context.Context, id string, req MemoryCompactRequest) error {
	a, err := o.actor()
	if err != nil {
		return err
	}
	return o.shared.CompactMemoryThrough(a, id, req.ThroughSeq, req.Summary)
}
