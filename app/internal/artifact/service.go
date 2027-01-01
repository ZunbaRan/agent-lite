package artifact

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

type Service struct {
	store *Store
	Blobs *BlobStore
}

func Open(root string) (*Service, error) {
	if root == "" {
		return nil, ErrInvalid
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	store, err := OpenStore(filepath.Join(abs, "index.sqlite"))
	if err != nil {
		return nil, err
	}
	return NewService(store, NewBlobStore(abs)), nil
}

func NewService(store *Store, blobs *BlobStore) *Service { return &Service{store, blobs} }
func (s *Service) Close() error                          { return s.store.Close() }

type CreateInput struct {
	Kind, Title, MIME, Language, SessionID, ProjectID, SourceEntryID string
	// Trusted caller-supplied absolute path. If already present, its content
	// must match Content. For untrusted tool paths use ImportWorkspaceFile.
	WorkingPath, Author, Note, State string
	Content                          []byte
}

type UpdateInput struct {
	ArtifactID, ExpectedRevisionID, Author, Note string
	Content                                      []byte
}

type ListFilter struct{ ProjectID, SessionID, Kind, Query string }

const artifactCols = "id,kind,title,mime,language,session,project,entry,head,working_path,state,created,updated"
const revisionCols = "id,artifact,coalesce(parent,''),number,hash,size,author,note,state,created"

func scanArtifact(row scanner) (Artifact, error) {
	var a Artifact
	var created, updated int64
	err := row.Scan(&a.ID, &a.Kind, &a.Title, &a.MIME, &a.Language, &a.SessionID, &a.ProjectID, &a.SourceEntryID, &a.HeadRevisionID, &a.WorkingPath, &a.State, &created, &updated)
	if err != nil {
		return Artifact{}, found(err)
	}
	a.CreatedAt = instant(created)
	a.UpdatedAt = instant(updated)
	return a, nil
}

func scanRevision(row scanner) (Revision, error) {
	var r Revision
	var created int64
	err := row.Scan(&r.ID, &r.ArtifactID, &r.ParentID, &r.Number, &r.BlobHash, &r.Size, &r.Author, &r.Note, &r.State, &created)
	if err != nil {
		return Revision{}, found(err)
	}
	r.CreatedAt = instant(created)
	return r, nil
}

func get(q querier, id string) (Artifact, error) {
	return scanArtifact(q.QueryRow("SELECT "+artifactCols+" FROM artifacts WHERE id=?", id))
}

func revision(q querier, id, rev string) (Revision, error) {
	return scanRevision(q.QueryRow("SELECT "+revisionCols+" FROM revisions WHERE artifact=? AND id=?", id, rev))
}

func (s *Service) Get(id string) (Artifact, error) { return get(s.store.db, id) }

func (s *Service) List(filter ListFilter) ([]Artifact, error) {
	query := "SELECT " + artifactCols + " FROM artifacts WHERE 1"
	var args []any
	for _, f := range []struct{ col, val string }{{"project", filter.ProjectID}, {"session", filter.SessionID}, {"kind", filter.Kind}} {
		if f.val != "" {
			query += " AND " + f.col + "=?"
			args = append(args, f.val)
		}
	}
	list, err := collect(s.store.db, scanArtifact, query+" ORDER BY updated DESC,id", args...)
	if err != nil || filter.Query == "" {
		return list, err
	}
	// SQLite lower() is ASCII-only. Keep non-ASCII title search consistent.
	result := list[:0]
	needle := strings.ToLower(filter.Query)
	for _, a := range list {
		if strings.Contains(strings.ToLower(a.Title+"\n"+a.WorkingPath+"\n"+a.Language), needle) {
			result = append(result, a)
		}
	}
	return result, nil
}

// ReadContent reads the head if revisionID is omitted or empty.
func (s *Service) ReadContent(id string, revisionID ...string) ([]byte, error) {
	if len(revisionID) > 1 {
		return nil, ErrInvalid
	}
	rev := ""
	if len(revisionID) == 1 {
		rev = revisionID[0]
	}
	if rev == "" {
		a, err := s.Get(id)
		if err != nil {
			return nil, err
		}
		rev = a.HeadRevisionID
	}
	r, err := revision(s.store.db, id, rev)
	if err != nil {
		return nil, err
	}
	return s.Blobs.Read(r.BlobHash)
}

func (s *Service) Versions(id string) ([]Revision, error) {
	return collect(s.store.db, scanRevision,
		"SELECT "+revisionCols+" FROM revisions WHERE artifact=? AND id NOT IN (SELECT revision FROM candidates WHERE artifact=? AND status!='promoted') ORDER BY number DESC",
		id, id)
}

func insertRevision(tx *sql.Tx, r Revision) error {
	_, err := tx.Exec(`INSERT INTO revisions(id,artifact,parent,number,hash,size,author,note,state,created)
 VALUES(?,?,NULLIF(?,''),?,?,?,?,?,?,?)`, r.ID, r.ArtifactID, r.ParentID, r.Number, r.BlobHash, r.Size, r.Author, r.Note, r.State, r.CreatedAt.UnixNano())
	return err
}

func insertArtifact(tx *sql.Tx, a Artifact, r Revision) error {
	_, err := tx.Exec("INSERT INTO artifacts("+artifactCols+") VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)", a.ID, a.Kind, a.Title, a.MIME, a.Language, a.SessionID, a.ProjectID, a.SourceEntryID, a.HeadRevisionID, a.WorkingPath, a.State, a.CreatedAt.UnixNano(), a.UpdatedAt.UnixNano())
	if err != nil {
		return err
	}
	return insertRevision(tx, r)
}

func (s *Service) Create(in CreateInput) (Artifact, error) {
	if in.State == "" {
		in.State = Working
	}
	if in.State != Working && in.State != Settled || in.WorkingPath != "" && !filepath.IsAbs(in.WorkingPath) {
		return Artifact{}, ErrInvalid
	}
	h, err := s.Blobs.Put(in.Content)
	if err != nil {
		return Artifact{}, err
	}
	t := now()
	a := Artifact{ID: uuid.NewString(), Kind: in.Kind, Title: in.Title, MIME: in.MIME, Language: in.Language, SessionID: in.SessionID,
		ProjectID: in.ProjectID, SourceEntryID: in.SourceEntryID, HeadRevisionID: uuid.NewString(), WorkingPath: in.WorkingPath, State: in.State, CreatedAt: t, UpdatedAt: t}
	r := Revision{ID: a.HeadRevisionID, ArtifactID: a.ID, Number: 1, BlobHash: h, Size: int64(len(in.Content)), Author: in.Author, Note: in.Note, State: a.State, CreatedAt: t}
	created := false
	err = s.store.write(func(tx *sql.Tx) error {
		if err := insertArtifact(tx, a, r); err != nil || a.WorkingPath == "" {
			return err
		}
		tmp, err := stage(a.WorkingPath, in.Content, 0600)
		if err != nil {
			return err
		}
		defer os.Remove(tmp)
		// A hard link publishes a complete file without clobbering a concurrent creator.
		if err = os.Link(tmp, a.WorkingPath); err == nil {
			created = true
			return nil
		}
		if !os.IsExist(err) {
			return err
		}
		_, err = checkWorking(a.WorkingPath, r)
		return err
	})
	if err != nil {
		if created {
			if _, e := checkWorking(a.WorkingPath, r); e == nil {
				err = errors.Join(err, os.Remove(a.WorkingPath))
			}
		}
		return Artifact{}, err
	}
	return a, nil
}

func checkWorking(path string, r Revision) (os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != r.Size {
		return 0, ErrRevisionConflict
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	digest := sha256.New()
	if _, err = io.Copy(digest, io.LimitReader(f, r.Size+1)); err != nil {
		return 0, err
	}
	if fmt.Sprintf("%x", digest.Sum(nil)) != r.BlobHash {
		return 0, ErrRevisionConflict
	}
	return info.Mode(), nil
}

func (s *Service) Update(in UpdateInput) (Artifact, error) {
	return s.update(in, false)
}

// ImportWorkingRevision records a snapshot read from the workspace after
// another editor changed the file. It never writes the working file and
// rejects both a stale head and a stale snapshot.
func (s *Service) ImportWorkingRevision(id, expected string, data []byte) (Artifact, error) {
	return s.update(UpdateInput{ArtifactID: id, ExpectedRevisionID: expected, Content: data, Author: "workspace"}, true)
}

func (s *Service) update(in UpdateInput, importing bool) (Artifact, error) {
	if in.ExpectedRevisionID == "" {
		return Artifact{}, ErrRevisionConflict
	}
	var a Artifact
	var previous, next Revision
	var mode os.FileMode
	installed := false
	err := s.store.write(func(tx *sql.Tx) error {
		var e error
		a, e = get(tx, in.ArtifactID)
		if e != nil {
			return e
		}
		if a.HeadRevisionID != in.ExpectedRevisionID {
			return ErrRevisionConflict
		}
		previous, e = revision(tx, a.ID, a.HeadRevisionID)
		if e != nil {
			return e
		}
		// Reject stale writes before persisting their potentially large blobs.
		if importing {
			if a.WorkingPath == "" {
				return ErrInvalid
			}
			if _, e = checkWorking(a.WorkingPath, Revision{BlobHash: Hash(in.Content), Size: int64(len(in.Content))}); e != nil {
				return e
			}
		} else if a.WorkingPath != "" {
			mode, e = checkWorking(a.WorkingPath, previous)
			if e != nil {
				return e
			}
		}
		h, e := s.Blobs.Put(in.Content)
		if e != nil {
			return e
		}
		var maxNum int
		if e = tx.QueryRow("SELECT COALESCE(MAX(number), 0) FROM revisions WHERE artifact=?", a.ID).Scan(&maxNum); e != nil {
			return e
		}
		a.HeadRevisionID = uuid.NewString()
		a.State = Working
		a.UpdatedAt = now()
		next = Revision{ID: a.HeadRevisionID, ArtifactID: a.ID, ParentID: previous.ID, Number: maxNum + 1, BlobHash: h,
			Size: int64(len(in.Content)), Author: in.Author, Note: in.Note, CreatedAt: a.UpdatedAt, State: a.State}
		if e = insertRevision(tx, next); e != nil {
			return e
		}
		res, e := tx.Exec("UPDATE artifacts SET head=?,state=?,updated=? WHERE id=? AND head=?", next.ID, a.State, a.UpdatedAt.UnixNano(), a.ID, previous.ID)
		if e != nil {
			return e
		}
		if n, e := res.RowsAffected(); e != nil {
			return e
		} else if n != 1 {
			return ErrRevisionConflict
		}
		_, _ = tx.Exec("UPDATE candidates SET status='stale', updated=? WHERE artifact=? AND status='pending' AND base!=?", a.UpdatedAt.UnixNano(), a.ID, next.ID)
		if e = s.migrate(tx, previous, next); e != nil {
			return e
		}
		if importing {
			_, e = checkWorking(a.WorkingPath, next)
			return e
		}
		if a.WorkingPath == "" {
			return nil
		}
		tmp, e := stage(a.WorkingPath, in.Content, mode)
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
		// Filesystem renames cannot participate in a SQLite transaction. Compensate
		// for commit failure only if our bytes are still the ones on disk.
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
				if _, e = checkWorking(a.WorkingPath, next); e != nil {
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

func (s *Service) Restore(id, revisionID, expectedRevisionID string) (Artifact, error) {
	if revisionID == "" {
		return Artifact{}, ErrInvalid
	}
	data, err := s.ReadContent(id, revisionID)
	if err != nil {
		return Artifact{}, err
	}
	return s.Update(UpdateInput{ArtifactID: id, ExpectedRevisionID: expectedRevisionID, Content: data, Author: "user", Note: "Restore " + revisionID})
}

// State changes affect the artifact only. Revision records are immutable.
func (s *Service) setState(id, state string) error {
	res, err := s.store.db.Exec("UPDATE artifacts SET state=?,updated=? WHERE id=?", state, now().UnixNano(), id)
	return affected(res, err)
}
func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
func (s *Service) Settle(id string) error   { return s.setState(id, Settled) }
func (s *Service) Unsettle(id string) error { return s.setState(id, Working) }
func (s *Service) Delete(id string) error {
	return affected(s.store.db.Exec("DELETE FROM artifacts WHERE id=?", id))
}
