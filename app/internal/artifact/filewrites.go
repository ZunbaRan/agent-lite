package artifact

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

func scanJSON[T any](row scanner) (T, error) {
	var data []byte
	var v T
	if err := row.Scan(&data); err != nil {
		return v, found(err)
	}
	err := json.Unmarshal(data, &v)
	return v, err
}

func (s *Service) RecordFileWrite(w FileWriteRecord) error {
	if w.SessionID == "" || w.Path == "" {
		return ErrInvalid
	}
	if w.CreatedAt.IsZero() {
		w.CreatedAt = now()
	}
	data, err := json.Marshal(w)
	if err != nil {
		return err
	}
	_, err = s.store.db.Exec("INSERT INTO writes(session,record) VALUES(?,?)", w.SessionID, data)
	return err
}

func (s *Service) ListFileWrites(sessionID string) ([]FileWriteRecord, error) {
	return collect(s.store.db, scanJSON[FileWriteRecord], "SELECT record FROM writes WHERE session=? ORDER BY rowid", sessionID)
}

// ReadWorkspaceFile rejects traversal before cleaning and confines symlink
// resolution to the same root used by MCP imports.
func (s *Service) ReadWorkspaceFile(workspaceRoot, relOrAbsPath string) ([]byte, error) {
	if workspaceRoot == "" || relOrAbsPath == "" {
		return nil, ErrInvalid
	}
	for _, part := range strings.FieldsFunc(relOrAbsPath, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return nil, ErrInvalid
		}
	}
	rootPath, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return nil, err
	}
	name := relOrAbsPath
	if filepath.IsAbs(name) {
		name, err = filepath.Rel(rootPath, name)
		if err != nil {
			return nil, err
		}
	}
	if !filepath.IsLocal(name) || strings.Contains(name, ":") {
		return nil, ErrInvalid
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	st, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, ErrInvalid
	}
	if st.Size() > s.Blobs.limit {
		return nil, ErrTooLarge
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, ErrInvalid
	}
	data, err := readLimited(f, s.Blobs.limit)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// ImportWorkspaceFile takes only routing metadata and a caption from meta.
// Neither file paths nor caller-provided asset IDs are persisted.
func (s *Service) ImportWorkspaceFile(workspaceRoot, relOrAbsPath string, meta DeliveryRecord) (DeliveryRecord, error) {
	if workspaceRoot == "" || relOrAbsPath == "" || meta.SessionID == "" {
		return DeliveryRecord{}, ErrInvalid
	}
	data, err := s.ReadWorkspaceFile(workspaceRoot, relOrAbsPath)
	if err != nil {
		return DeliveryRecord{}, err
	}
	name := relOrAbsPath
	d := DeliveryRecord{SessionID: meta.SessionID, Role: meta.Role, EntryID: meta.EntryID, ToolCallID: meta.ToolCallID, Caption: meta.Caption,
		Name: filepath.Base(name), MIME: DetectMIME(name, data), Kind: DeliveryFile}
	if cfg, _, e := image.DecodeConfig(bytes.NewReader(data)); e == nil {
		d.Width, d.Height = cfg.Width, cfg.Height
		d.Kind = DeliveryImage
	}
	d.AssetID, err = s.Blobs.Put(data)
	if err != nil {
		return DeliveryRecord{}, err
	}
	return s.RecordDelivery(d)
}

func insertDelivery(tx *sql.Tx, d DeliveryRecord) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO deliveries(id,session,entry,hidden,record) VALUES(?,?,?,?,?)", d.ID, d.SessionID, d.EntryID, d.Hidden, data)
	return err
}

// IsExternalArtifactRef reports whether artifactID addresses an external module
// workspace or live file ("studio:...", "readex:...", "office:...") rather than
// a single-blob row in the artifacts table.
func IsExternalArtifactRef(artifactID string) bool {
	return strings.HasPrefix(artifactID, "studio:") ||
		strings.HasPrefix(artifactID, "readex:") ||
		strings.HasPrefix(artifactID, "office:")
}

// RecordDelivery pins an immutable blob, including for artifact references.
// Deliveries in other sessions thus survive deletion of the source artifact.
func (s *Service) RecordDelivery(d DeliveryRecord) (DeliveryRecord, error) {
	if d.SessionID == "" {
		return DeliveryRecord{}, ErrInvalid
	}
	d.ID = uuid.NewString()
	d.CreatedAt = now()
	err := s.store.write(func(tx *sql.Tx) error {
		switch d.Kind {
		case DeliveryArtifact:
			if IsExternalArtifactRef(d.ArtifactID) {
				var existingID string
				var existingRaw []byte
				_ = tx.QueryRow("SELECT id, record FROM deliveries WHERE session=? AND hidden=0 ORDER BY rowid DESC LIMIT 1", d.SessionID).Scan(&existingID, &existingRaw)
				if existingID != "" && len(existingRaw) > 0 {
					var prev DeliveryRecord
					if json.Unmarshal(existingRaw, &prev) == nil &&
						prev.Role != "user" &&
						prev.ArtifactID == d.ArtifactID {
						sameTurn := (d.EntryID != "" && prev.EntryID == d.EntryID) ||
							(d.EntryID == "" && prev.EntryID == "" && d.CreatedAt.Sub(prev.CreatedAt) < 45*time.Second)
						if sameTurn {
							d.ID = existingID
							d.CreatedAt = prev.CreatedAt
							if d.EntryID == "" {
								d.EntryID = prev.EntryID
							}
							raw, merr := json.Marshal(d)
							if merr != nil {
								return merr
							}
							_, uerr := tx.Exec("UPDATE deliveries SET entry=?, record=? WHERE id=?", d.EntryID, raw, existingID)
							return uerr
						}
					}
				}
				break
			}
			a, e := get(tx, d.ArtifactID)
			if e != nil {
				return e
			}
			if d.RevisionID == "" {
				d.RevisionID = a.HeadRevisionID
			}
			r, e := revision(tx, a.ID, d.RevisionID)
			if e != nil {
				return e
			}
			d.AssetID, d.Size = r.BlobHash, r.Size
			d.Width, d.Height, _ = s.Blobs.ImageSize(d.AssetID)
			if d.Name == "" {
				d.Name = a.Title
			}
			if d.MIME == "" {
				d.MIME = a.MIME
			}
		case DeliveryImage, DeliveryFile:
			if d.ArtifactID != "" || d.RevisionID != "" {
				return ErrInvalid
			}
			f, e := s.Blobs.open(d.AssetID)
			if e != nil {
				return e
			}
			defer f.Close()
			st, e := f.Stat()
			if e != nil {
				return e
			}
			d.Size = st.Size()
			if d.Kind == DeliveryImage {
				d.Width, d.Height, e = s.Blobs.ImageSize(d.AssetID)
				if e != nil {
					return e
				}
			}
		default:
			return ErrInvalid
		}
		return insertDelivery(tx, d)
	})
	if err != nil {
		return DeliveryRecord{}, err
	}
	return d, nil
}

func deliveries(q querier, session string) ([]DeliveryRecord, error) {
	return collect(q, scanJSON[DeliveryRecord], "SELECT record FROM deliveries WHERE session=? AND hidden=0 ORDER BY rowid", session)
}

func (s *Service) ListDeliveries(sessionID string) ([]DeliveryRecord, error) {
	return deliveries(s.store.db, sessionID)
}

// VisibleDelivery never treats a blob digest alone as a read capability.
func (s *Service) VisibleDelivery(session, id, asset string) (DeliveryRecord, error) {
	return visibleDelivery(s.store.db, session, id, asset)
}

func visibleDelivery(q querier, session, id, asset string) (DeliveryRecord, error) {
	if session == "" || id == "" && asset == "" {
		return DeliveryRecord{}, ErrNotFound
	}
	if id != "" {
		d, err := scanJSON[DeliveryRecord](q.QueryRow("SELECT record FROM deliveries WHERE session=? AND id=? AND hidden=0", session, id))
		if err != nil {
			return DeliveryRecord{}, err
		}
		if asset == "" || asset == d.AssetID {
			return d, nil
		}
	} else {
		list, err := deliveries(q, session)
		if err != nil {
			return DeliveryRecord{}, err
		}
		for _, d := range list {
			if d.AssetID == asset {
				return d, nil
			}
		}
	}
	return DeliveryRecord{}, ErrNotFound
}

// DeliveryRef gives comments a persistent revision without copying the blob
// or linking a mutable workspace file. Always reopen the delivered version.
func (s *Service) DeliveryRef(session, id, asset string) (ArtifactRef, error) {
	var ref ArtifactRef
	err := s.store.write(func(tx *sql.Tx) error {
		d, err := visibleDelivery(tx, session, id, asset)
		if err != nil {
			return err
		}
		if d.ArtifactID != "" {
			ref = ArtifactRef{ArtifactID: d.ArtifactID, RevisionID: d.RevisionID}
			return nil
		}
		key := "delivery:" + d.ID
		err = tx.QueryRow("SELECT a.id,r.id FROM artifacts a JOIN revisions r ON r.artifact=a.id WHERE a.session=? AND a.entry=? AND r.hash=? AND r.number=1", session, key, d.AssetID).Scan(&ref.ArtifactID, &ref.RevisionID)
		if err != sql.ErrNoRows {
			return err
		}
		t := now()
		ref = ArtifactRef{ArtifactID: uuid.NewString(), RevisionID: uuid.NewString()}
		a := Artifact{
			ID: ref.ArtifactID, Kind: d.Kind, Title: d.Name, MIME: d.MIME, SessionID: session,
			SourceEntryID: key, HeadRevisionID: ref.RevisionID, State: Settled, CreatedAt: t, UpdatedAt: t,
		}
		r := Revision{ID: ref.RevisionID, ArtifactID: a.ID, Number: 1, BlobHash: d.AssetID, Size: d.Size, Author: d.Role, State: a.State, CreatedAt: t}
		return insertArtifact(tx, a, r)
	})
	return ref, err
}

// DeliveryBranch describes a retained Pi branch. DeliveryIDs also cover
// legacy records without an entry. Remap receives committed child IDs.
type DeliveryBranch struct {
	Entries     map[string]bool
	DeliveryIDs map[string]bool
	Remap       map[string]string
}

func (b DeliveryBranch) keeps(d DeliveryRecord) bool {
	if d.EntryID != "" {
		return b.Entries[d.EntryID]
	}
	return b.DeliveryIDs[d.ID]
}

// ForkDeliveries selects the retained branch even if its leaf has no delivery.
// Legacy callers without a branch use the last matching row as a boundary.
// For these callers an empty boundary copies all rows and unknown IDs fail closed.
func (s *Service) ForkDeliveries(srcSessionID, dstSessionID, upToEntryID string, branch ...DeliveryBranch) error {
	if srcSessionID == "" || dstSessionID == "" || srcSessionID == dstSessionID {
		return ErrInvalid
	}
	remap := map[string]string{}
	err := s.store.write(func(tx *sql.Tx) error {
		list, err := deliveries(tx, srcSessionID)
		if err != nil {
			return err
		}
		if len(branch) == 0 && upToEntryID != "" {
			end := 0
			for i, d := range list {
				if d.EntryID == upToEntryID {
					end = i + 1
				}
			}
			if end == 0 {
				return ErrNotFound
			}
			list = list[:end]
		}
		for _, d := range list {
			if len(branch) > 0 && !branch[0].keeps(d) {
				continue
			}
			old := d.ID
			d.ID = uuid.NewString()
			remap[old] = d.ID
			d.SessionID = dstSessionID
			if err = insertDelivery(tx, d); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && len(branch) > 0 && branch[0].Remap != nil {
		for src, dst := range remap {
			branch[0].Remap[src] = dst
		}
	}
	return err
}

func (s *Service) HideDeliveriesAfter(sessionID string, keepEntryIDs []string, keepDeliveryIDs ...string) error {
	keep := make(map[string]bool, len(keepEntryIDs))
	for _, id := range keepEntryIDs {
		keep[id] = true
	}
	branch := DeliveryBranch{Entries: keep, DeliveryIDs: map[string]bool{}}
	for _, id := range keepDeliveryIDs {
		branch.DeliveryIDs[id] = true
	}
	return s.store.write(func(tx *sql.Tx) error {
		list, err := deliveries(tx, sessionID)
		if err != nil {
			return err
		}
		for _, d := range list {
			if !branch.keeps(d) {
				if _, err = tx.Exec("UPDATE deliveries SET hidden=1 WHERE id=?", d.ID); err != nil {
					return err
				}
				if _, err = tx.Exec("DELETE FROM widget_states WHERE session=? AND delivery=?", sessionID, d.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// BindUserDelivery reconciles an optimistic attachment once Pi assigns the
// real session entry. The JSON projection and the indexed column stay in sync.
func (s *Service) BindUserDelivery(session, id, entry string) error {
	return s.bindDelivery(session, id, entry, "user", "")
}

// BindAssistantDelivery resolves a trusted send_media/send_file receipt after
// Pi has persisted the final leaf of the (possibly multi-step) assistant turn.
func (s *Service) BindAssistantDelivery(session, id, entry, tool string) error {
	return s.bindDelivery(session, id, entry, "assistant", tool)
}

func (s *Service) bindDelivery(session, id, entry, role, tool string) error {
	if entry == "" {
		return ErrInvalid
	}
	return s.store.write(func(tx *sql.Tx) error {
		d, err := scanJSON[DeliveryRecord](tx.QueryRow("SELECT record FROM deliveries WHERE session=? AND id=?", session, id))
		if err != nil {
			return err
		}
		storedRole := d.Role
		if storedRole == "" {
			storedRole = "assistant"
		}
		if storedRole != role || (d.EntryID != "" && d.EntryID != entry) || (tool != "" && d.ToolCallID != "" && d.ToolCallID != tool) {
			return ErrInvalid
		}
		if d.EntryID == entry && d.Role == role && (tool == "" || d.ToolCallID == tool) {
			return nil
		}
		d.Role = role
		if tool != "" {
			d.ToolCallID = tool
		}
		d.EntryID = entry
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE deliveries SET entry=?,record=? WHERE session=? AND id=?", entry, raw, session, id)
		return err
	})
}
