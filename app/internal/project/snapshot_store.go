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
	"regexp"
	"strings"
	"time"
)

// Where snapshots are kept: Shared stores them for the server, Remote reads
// and shares them from a device.

var collabIDRE = regexp.MustCompile(`^(snap|prop)-[a-z0-9][a-z0-9-]{0,63}$`)

// contribute is access for what every member may do, viewers included:
// share a snapshot, propose a change, comment. The project must be active.
func (s *Shared) contribute(a Actor, pid string) (projectRow, Role, error) {
	r, role, err := s.access(a, pid, needView)
	if err != nil {
		return projectRow{}, "", err
	}
	if r.archived {
		return projectRow{}, "", fmt.Errorf("%w: %s is archived", ErrInvalid, r.id)
	}
	return r, role, nil
}

func (s *Shared) notify(r projectRow, kind string, seq uint64) {
	s.pending = append(s.pending, ChangeEvent{Kind: kind, ProjectID: r.id, Seq: seq, Notify: s.memberUIDs(r.id)})
}

func actorMember(a Actor, role Role) Member {
	return Member{UID: a.UID, Handle: a.Handle, DisplayName: a.DisplayName, Role: role}
}

func (s *Shared) snapshotPath(r projectRow, id string) (string, error) {
	if !collabIDRE.MatchString(id) || !strings.HasPrefix(id, "snap-") {
		return "", fmt.Errorf("%w: snapshot %q", ErrNotFound, id)
	}
	return filepath.Join(s.dir(r), "snapshots", id+".json"), nil
}

func (s *Shared) loadSnapshot(r projectRow, id string) (Snapshot, error) {
	p, err := s.snapshotPath(r, id)
	if err != nil {
		return Snapshot{}, err
	}
	var one int
	err = s.db.QueryRow(`SELECT 1 FROM snapshots WHERE id = ? AND project_id = ? AND deleted_at IS NULL`, id, r.id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, fmt.Errorf("%w: snapshot %s", ErrNotFound, id)
	}
	if err != nil {
		return Snapshot{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return Snapshot{}, fmt.Errorf("%w: snapshot %s", ErrNotFound, id)
		}
		return Snapshot{}, err
	}
	var snap Snapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot %s: %w", id, err)
	}
	return snap, nil
}

// Snapshots lists the snapshots shared with a project, newest first.
func (s *Shared) Snapshots(a Actor, pid string) ([]SnapshotMeta, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT id FROM snapshots WHERE project_id = ? AND deleted_at IS NULL ORDER BY created_at DESC, id DESC`, r.id)
	if err != nil {
		return nil, err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return nil, err
	}
	out := []SnapshotMeta{}
	for _, id := range ids {
		if snap, err := s.loadSnapshot(r, id); err == nil {
			out = append(out, snap.Meta())
		}
	}
	return out, nil
}

// scanIDs drains and closes rows of one text column. The server database has
// a single connection, so nothing else can be queried before it returns.
func scanIDs(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Snapshot returns one snapshot with its messages.
func (s *Shared) Snapshot(a Actor, pid, id string) (Snapshot, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return Snapshot{}, err
	}
	return s.loadSnapshot(r, id)
}

// ShareSnapshot stores a snapshot a member built on their device. Any member
// may share. The server sets the ID, the author and the time, keeps only
// user and assistant messages, and strips internal blocks once more, so a
// client that did not cannot leak them to the project.
func (s *Shared) ShareSnapshot(a Actor, pid string, in Snapshot) (SnapshotMeta, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.contribute(a, pid)
	if err != nil {
		return SnapshotMeta{}, err
	}
	if len(in.Messages) > snapshotMaxMessages {
		return SnapshotMeta{}, fmt.Errorf("%w: a snapshot holds at most %d messages", ErrInvalid, snapshotMaxMessages)
	}
	now := s.now()
	snap := Snapshot{
		ID:        newItemID("snap", now),
		ProjectID: r.id,
		Title:     clipText(oneLine(StripInternalBlocks(in.Title)), 120),
		Note:      clipText(oneLine(StripInternalBlocks(in.Note)), 500),
		Author:    actorMember(a, role),
		CreatedAt: now.UTC().Truncate(time.Second),
		Source:    SnapshotSrc{Home: "local", Kind: "side"},
		Model:     clipText(oneLine(in.Model), 80),
		PrefixRev: clipText(oneLine(in.PrefixRev), 80),
	}
	if in.Source.Home == "server" {
		snap.Source.Home = "server"
	}
	if in.Source.Kind == "workbench" || in.Source.Kind == "main" {
		snap.Source.Kind = in.Source.Kind
	}
	for _, m := range in.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			return SnapshotMeta{}, fmt.Errorf("%w: a snapshot message has the role user or assistant, not %q", ErrInvalid, m.Role)
		}
		out := SnapshotMsg{Role: m.Role, Text: StripInternalBlocks(m.Text), CreatedAt: m.CreatedAt}
		for _, tl := range m.Tools {
			if tl = clipText(oneLine(tl), 240); tl != "" {
				out.Tools = append(out.Tools, tl)
			}
		}
		if out.Text == "" && len(out.Tools) == 0 {
			continue
		}
		snap.Messages = append(snap.Messages, out)
	}
	if len(snap.Messages) == 0 {
		return SnapshotMeta{}, fmt.Errorf("%w: the snapshot has no messages", ErrInvalid)
	}
	if snap.Title == "" {
		snap.Title = "对话快照"
	}
	// Only deliverables that really are in the project can be referenced.
	if len(in.Artifacts) > 0 {
		svc, err := s.artifactService(r)
		if err != nil {
			return SnapshotMeta{}, err
		}
		for _, ref := range in.Artifacts {
			art, err := svc.Get(ref.ID)
			if err != nil {
				return SnapshotMeta{}, fmt.Errorf("%w: %s is not a deliverable of this project", ErrInvalid, ref.ID)
			}
			rev := ref.RevisionID
			if rev == "" {
				rev = art.HeadRevisionID
			}
			snap.Artifacts = append(snap.Artifacts, SnapshotArt{ID: art.ID, Title: art.Title, Kind: art.Kind, RevisionID: rev})
		}
	}
	snap.SHA256 = SnapshotHash(snap)
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return SnapshotMeta{}, err
	}
	if len(raw) > snapshotMaxBytes {
		return SnapshotMeta{}, fmt.Errorf("%w: the snapshot is larger than %d MB; share a shorter range", ErrInvalid, snapshotMaxBytes>>20)
	}
	p, err := s.snapshotPath(r, snap.ID)
	if err != nil {
		return SnapshotMeta{}, err
	}
	if err := writeFileAtomic(p, raw); err != nil {
		return SnapshotMeta{}, err
	}
	if _, err := s.db.Exec(`INSERT INTO snapshots (id, project_id, author_uid, title, msg_count, sha256, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		snap.ID, r.id, a.UID, snap.Title, len(snap.Messages), snap.SHA256, snap.CreatedAt.Unix()); err != nil {
		_ = os.Remove(p)
		return SnapshotMeta{}, err
	}
	seq, err := s.record(r, a.UID, a.At())
	if err != nil {
		return SnapshotMeta{}, err
	}
	s.notify(r, "snapshots", seq)
	return snap.Meta(), nil
}

// DeleteSnapshot removes a snapshot. Its author or an owner may; forks that
// were already made keep their copy.
func (s *Shared) DeleteSnapshot(a Actor, pid, id string) error {
	s.lock()
	defer s.unlock()
	r, role, err := s.contribute(a, pid)
	if err != nil {
		return err
	}
	snap, err := s.loadSnapshot(r, id)
	if err != nil {
		return err
	}
	if snap.Author.UID != a.UID && !role.CanManage() {
		return fmt.Errorf("%w: only the author or an owner can delete a snapshot", ErrForbidden)
	}
	p, err := s.snapshotPath(r, id)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := s.db.Exec(`UPDATE snapshots SET deleted_at = ? WHERE id = ?`, s.now().Unix(), id); err != nil {
		return err
	}
	seq, err := s.record(r, a.UID, a.At())
	if err != nil {
		return err
	}
	s.notify(r, "snapshots", seq)
	return nil
}

// ---------- The device's side ----------

// collab returns the client for what any member of a joined Team Project may
// do; the server decides the rest.
func (r *Remote) collab(id string) (string, *Client, bool, error) {
	slug, ok := r.replica(id)
	if !ok {
		return slug, nil, false, nil
	}
	c, err := r.t.clientOf(slug)
	return slug, c, true, err
}

// Snapshots lists the snapshots shared with a Team Project.
func (r *Remote) Snapshots(ctx context.Context, id string) ([]SnapshotMeta, error) {
	slug, c, ok, err := r.collab(id)
	if !ok {
		return r.Local.Snapshots(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	var res SnapshotsResponse
	if err := c.call(ctx, http.MethodGet, projectPath(slug, "snapshots"), nil, &res); err != nil {
		return nil, r.t.noteFor(slug, err)
	}
	return res.Snapshots, nil
}

// Snapshot fetches one snapshot with its messages.
func (r *Remote) Snapshot(ctx context.Context, id, snapID string) (Snapshot, error) {
	slug, c, ok, err := r.collab(id)
	if !ok {
		return r.Local.Snapshot(ctx, id, snapID)
	}
	if err != nil {
		return Snapshot{}, err
	}
	var snap Snapshot
	err = r.t.noteFor(slug, c.call(ctx, http.MethodGet, projectPath(slug, "snapshots", url.PathEscape(snapID)), nil, &snap))
	return snap, err
}

// ShareSnapshot shares a snapshot built by BuildSnapshot.
func (r *Remote) ShareSnapshot(ctx context.Context, id string, snap Snapshot) (SnapshotMeta, error) {
	slug, c, ok, err := r.collab(id)
	if !ok {
		return r.Local.ShareSnapshot(ctx, id, snap)
	}
	if err != nil {
		return SnapshotMeta{}, err
	}
	var meta SnapshotMeta
	err = r.t.noteFor(slug, c.call(ctx, http.MethodPost, projectPath(slug, "snapshots"), snap, &meta))
	return meta, err
}

// DeleteSnapshot deletes a snapshot from the server.
func (r *Remote) DeleteSnapshot(ctx context.Context, id, snapID string) error {
	slug, c, ok, err := r.collab(id)
	if !ok {
		return r.Local.DeleteSnapshot(ctx, id, snapID)
	}
	if err != nil {
		return err
	}
	return r.t.noteFor(slug, c.call(ctx, http.MethodDelete, projectPath(slug, "snapshots", url.PathEscape(snapID)), nil, nil))
}
