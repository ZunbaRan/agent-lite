package artifact

import (
	"database/sql"
	"errors"
	"os"

	"github.com/google/uuid"
)

// CandidateInput describes a non-destructive candidate revision staged against
// an existing artifact without moving its live HeadRevisionID or working file.
type CandidateInput struct {
	ArtifactID     string
	BaseRevisionID string
	Author         string
	Note           string
	Content        []byte
}

// StageCandidate stores Content in the blob store and records an immutable
// candidate Revision parented at BaseRevisionID (or the current HeadRevisionID
// when BaseRevisionID is empty) without changing the artifact's active head or
// touching WorkingPath on disk.
func (s *Service) StageCandidate(in CandidateInput) (Revision, error) {
	if in.ArtifactID == "" {
		return Revision{}, ErrInvalid
	}
	h, err := s.Blobs.Put(in.Content)
	if err != nil {
		return Revision{}, err
	}
	var cand Revision
	err = s.store.write(func(tx *sql.Tx) error {
		a, e := get(tx, in.ArtifactID)
		if e != nil {
			return e
		}
		baseID := in.BaseRevisionID
		if baseID == "" {
			baseID = a.HeadRevisionID
		}
		if _, e = revision(tx, a.ID, baseID); e != nil {
			return e
		}
		var maxNum int
		if e = tx.QueryRow("SELECT COALESCE(MAX(number), 0) FROM revisions WHERE artifact=?", a.ID).Scan(&maxNum); e != nil {
			return e
		}
		t := now()
		author := in.Author
		if author == "" {
			author = "loops"
		}
		cand = Revision{
			ID:         uuid.NewString(),
			ArtifactID: a.ID,
			ParentID:   baseID,
			Number:     maxNum + 1,
			BlobHash:   h,
			Size:       int64(len(in.Content)),
			Author:     author,
			Note:       in.Note,
			State:      Working,
			CreatedAt:  t,
		}
		if e = insertRevision(tx, cand); e != nil {
			return e
		}
		candStatus := CandidatePending
		if baseID != a.HeadRevisionID {
			candStatus = CandidateStale
		}
		ts := t.UnixNano()
		_, e = tx.Exec(
			"INSERT INTO candidates(revision,artifact,base,status,created,updated) VALUES(?,?,?,?,?,?)",
			cand.ID, a.ID, baseID, candStatus, ts, ts,
		)
		return e
	})
	if err != nil {
		return Revision{}, err
	}
	return cand, nil
}

// ListCandidates returns staged candidates for artifactID (optionally filtered by status).
func (s *Service) ListCandidates(artifactID, status string) ([]CandidateRecord, error) {
	if artifactID == "" {
		return nil, ErrInvalid
	}
	q := `SELECT c.revision,c.artifact,c.base,c.status,c.created,c.updated,
		r.id,r.artifact,coalesce(r.parent,''),r.number,r.hash,r.size,r.author,r.note,r.state,r.created
		FROM candidates c JOIN revisions r ON r.artifact=c.artifact AND r.id=c.revision
		WHERE c.artifact=?`
	args := []any{artifactID}
	if status != "" {
		q += " AND c.status=?"
		args = append(args, status)
	}
	q += " ORDER BY r.number DESC"
	return collect(s.store.db, func(row scanner) (CandidateRecord, error) {
		var rec CandidateRecord
		var cCreated, cUpdated, rCreated int64
		err := row.Scan(
			&rec.RevisionID, &rec.ArtifactID, &rec.BaseRevisionID, &rec.Status, &cCreated, &cUpdated,
			&rec.Revision.ID, &rec.Revision.ArtifactID, &rec.Revision.ParentID, &rec.Revision.Number,
			&rec.Revision.BlobHash, &rec.Revision.Size, &rec.Revision.Author, &rec.Revision.Note, &rec.Revision.State, &rCreated,
		)
		if err != nil {
			return CandidateRecord{}, found(err)
		}
		rec.CreatedAt = instant(cCreated)
		rec.UpdatedAt = instant(cUpdated)
		rec.Revision.CreatedAt = instant(rCreated)
		return rec, nil
	}, q, args...)
}

// RejectCandidate marks an unpromoted candidate revision as rejected without touching head or disk.
func (s *Service) RejectCandidate(artifactID, candidateRevisionID string) error {
	if artifactID == "" || candidateRevisionID == "" {
		return ErrInvalid
	}
	return s.store.write(func(tx *sql.Tx) error {
		var curStatus string
		err := tx.QueryRow("SELECT status FROM candidates WHERE artifact=? AND revision=?", artifactID, candidateRevisionID).Scan(&curStatus)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if curStatus == CandidatePromoted {
			return ErrInvalid
		}
		_, err = tx.Exec("UPDATE candidates SET status=?, updated=? WHERE artifact=? AND revision=?",
			CandidateRejected, now().UnixNano(), artifactID, candidateRevisionID)
		return err
	})
}

// PromoteCandidate atomically advances an artifact's HeadRevisionID (and its
// WorkingPath file on disk, if bound) to an existing staged candidate revision,
// rejecting with ErrRevisionConflict if the artifact's live head moved past
// expectedHeadID, or ErrCandidateStale if the candidate's ParentID does not
// match expectedHeadID.
func (s *Service) PromoteCandidate(artifactID, candidateRevisionID, expectedHeadID string) (Artifact, error) {
	return s.promoteOrAdoptCandidate(artifactID, candidateRevisionID, expectedHeadID, false)
}

// AdoptCandidate advances HeadRevisionID to candidateRevisionID when an external
// governed writer (such as project.Store.PutFile for Team replicas) has already
// written the candidate's exact bytes to WorkingPath.
func (s *Service) AdoptCandidate(artifactID, candidateRevisionID, expectedHeadID string) (Artifact, error) {
	return s.promoteOrAdoptCandidate(artifactID, candidateRevisionID, expectedHeadID, true)
}

func (s *Service) promoteOrAdoptCandidate(artifactID, candidateRevisionID, expectedHeadID string, alreadyOnDisk bool) (Artifact, error) {
	if artifactID == "" || candidateRevisionID == "" || expectedHeadID == "" {
		return Artifact{}, ErrInvalid
	}
	var a Artifact
	var previous, cand Revision
	var mode os.FileMode
	var candBytes []byte
	installed := false

	err := s.store.write(func(tx *sql.Tx) error {
		var e error
		a, e = get(tx, artifactID)
		if e != nil {
			return e
		}
		if a.HeadRevisionID != expectedHeadID {
			return ErrRevisionConflict
		}
		previous, e = revision(tx, a.ID, a.HeadRevisionID)
		if e != nil {
			return e
		}
		cand, e = revision(tx, a.ID, candidateRevisionID)
		if e != nil {
			return e
		}
		if cand.ParentID != "" && cand.ParentID != expectedHeadID {
			return ErrCandidateStale
		}
		var candStatus string
		if scErr := tx.QueryRow("SELECT status FROM candidates WHERE artifact=? AND revision=?", a.ID, cand.ID).Scan(&candStatus); scErr == nil {
			if candStatus == CandidateRejected {
				return ErrInvalid
			}
		}
		candBytes, e = s.Blobs.Read(cand.BlobHash)
		if e != nil {
			return e
		}
		if a.WorkingPath != "" {
			if alreadyOnDisk {
				if mode, e = checkWorking(a.WorkingPath, cand); e != nil {
					return e
				}
			} else {
				if mode, e = checkWorking(a.WorkingPath, previous); e != nil {
					return e
				}
			}
		}
		a.HeadRevisionID = cand.ID
		a.State = Working
		a.UpdatedAt = now()
		res, e := tx.Exec(
			"UPDATE artifacts SET head=?,state=?,updated=? WHERE id=? AND head=?",
			cand.ID, a.State, a.UpdatedAt.UnixNano(), a.ID, previous.ID,
		)
		if e != nil {
			return e
		}
		if n, e := res.RowsAffected(); e != nil {
			return e
		} else if n != 1 {
			return ErrRevisionConflict
		}
		ts := a.UpdatedAt.UnixNano()
		_, _ = tx.Exec("UPDATE candidates SET status=?, updated=? WHERE artifact=? AND revision=?",
			CandidatePromoted, ts, a.ID, cand.ID)
		_, _ = tx.Exec("UPDATE candidates SET status=?, updated=? WHERE artifact=? AND status=? AND base!=?",
			CandidateStale, ts, a.ID, CandidatePending, cand.ID)
		if e = s.migrate(tx, previous, cand); e != nil {
			return e
		}
		if a.WorkingPath == "" || alreadyOnDisk {
			return nil
		}
		tmp, e := stage(a.WorkingPath, candBytes, mode)
		if e != nil {
			return e
		}
		defer os.Remove(tmp)
		if _, e = checkWorking(a.WorkingPath, previous); e != nil {
			return e
		}
		if e = os.Rename(tmp, a.WorkingPath); e != nil {
			return e
		}
		installed = true
		return nil
	})
	if err != nil {
		if installed {
			restore := func() error {
				data, e := s.Blobs.Read(previous.BlobHash)
				if e != nil {
					return e
				}
				tmp, e := stage(a.WorkingPath, data, mode)
				if e != nil {
					return e
				}
				defer os.Remove(tmp)
				if _, e = checkWorking(a.WorkingPath, cand); e != nil {
					return e
				}
				return os.Rename(tmp, a.WorkingPath)
			}
			err = errors.Join(err, restore())
		}
		return Artifact{}, err
	}
	return a, nil
}
