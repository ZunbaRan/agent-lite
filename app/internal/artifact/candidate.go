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
		return insertRevision(tx, cand)
	})
	if err != nil {
		return Revision{}, err
	}
	return cand, nil
}

// PromoteCandidate atomically advances an artifact's HeadRevisionID (and its
// WorkingPath file on disk, if bound) to an existing staged candidate revision,
// rejecting with ErrRevisionConflict if the artifact's live head moved past
// expectedHeadID.
func (s *Service) PromoteCandidate(artifactID, candidateRevisionID, expectedHeadID string) (Artifact, error) {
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
		candBytes, e = s.Blobs.Read(cand.BlobHash)
		if e != nil {
			return e
		}
		if a.WorkingPath != "" {
			mode, e = checkWorking(a.WorkingPath, previous)
			if e != nil {
				return e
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
		if e = s.migrate(tx, previous, cand); e != nil {
			return e
		}
		if a.WorkingPath == "" {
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
