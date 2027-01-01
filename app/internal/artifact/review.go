package artifact

import (
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type CommentInput struct {
	ArtifactID, RevisionID, Path, Author, Body string
	Anchor                                     Anchor
	Place                                      Place
	Images                                     []string
}

func threadByID(q querier, id string) (Thread, error) {
	return scanJSON[Thread](q.QueryRow("SELECT body FROM threads WHERE id=?", id))
}

func saveThread(tx *sql.Tx, t Thread) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO threads(id,artifact,revision,body) VALUES(?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET revision=excluded.revision,body=excluded.body`, t.ID, t.ArtifactID, t.RevisionID, data)
	return err
}

func addComment(tx *sql.Tx, in CommentInput, replyTo, reviewID string) (Comment, error) {
	if len(in.Images) > 4 || strings.TrimSpace(in.Body) == "" && len(in.Images) == 0 {
		return Comment{}, ErrInvalid
	}
	var t Thread
	if replyTo != "" {
		var tid string
		if err := tx.QueryRow("SELECT thread FROM comments WHERE id=?", replyTo).Scan(&tid); err != nil {
			return Comment{}, found(err)
		}
		var err error
		t, err = threadByID(tx, tid)
		if err != nil {
			return Comment{}, err
		}
		if in.ArtifactID != "" && in.ArtifactID != t.ArtifactID || in.RevisionID != "" && in.RevisionID != t.RevisionID {
			return Comment{}, ErrRevisionConflict
		}
	} else {
		a, err := get(tx, in.ArtifactID)
		if err != nil {
			return Comment{}, err
		}
		if in.RevisionID == "" {
			in.RevisionID = a.HeadRevisionID
		}
		if _, err = revision(tx, a.ID, in.RevisionID); err != nil {
			return Comment{}, err
		}
		if in.Anchor.State == "" {
			in.Anchor.State = Attached
		}
		if in.Anchor.State != Attached && in.Anchor.State != Outdated && in.Anchor.State != Orphaned {
			return Comment{}, ErrInvalid
		}
		t = Thread{ID: uuid.NewString(), ArtifactID: a.ID, RevisionID: in.RevisionID, Path: in.Path, Anchor: in.Anchor, Place: in.Place, Status: ThreadOpen, CreatedAt: now()}
		if err = saveThread(tx, t); err != nil {
			return Comment{}, err
		}
	}
	c := Comment{ID: uuid.NewString(), ThreadID: t.ID, ArtifactID: t.ArtifactID, RevisionID: t.RevisionID,
		Author: in.Author, Body: in.Body, ReplyTo: replyTo, Images: in.Images, CreatedAt: now()}
	data, err := json.Marshal(c)
	if err != nil {
		return Comment{}, err
	}
	res, err := tx.Exec(`INSERT INTO comments(id,thread,artifact,revision,review,reply,body)
 VALUES(?,?,?,?,NULLIF(?,''),NULLIF(?,''),?)`, c.ID, t.ID, t.ArtifactID, t.RevisionID, reviewID, replyTo, data)
	if err != nil {
		return Comment{}, err
	}
	c.Seq, err = res.LastInsertId()
	c.Thread, c.ReviewID = t, reviewID
	return c, err
}

func (s *Service) AddComment(in CommentInput) (Comment, error) { return s.comment(in, "") }
func (s *Service) ReplyComment(replyTo string, in CommentInput) (Comment, error) {
	if replyTo == "" {
		return Comment{}, ErrInvalid
	}
	return s.comment(in, replyTo)
}
func (s *Service) comment(in CommentInput, replyTo string) (Comment, error) {
	var c Comment
	err := s.store.write(func(tx *sql.Tx) error {
		var e error
		c, e = addComment(tx, in, replyTo, "")
		return e
	})
	if err != nil {
		return Comment{}, err
	}
	return c, nil
}

// SubmitReview atomically binds existing draft CommentIDs and/or creates
// new comments. A retry returns the first committed result, even after edits.
func (s *Service) SubmitReview(in Review, comments []CommentInput) (Review, error) {
	n := len(in.CommentIDs) + len(comments)
	if n < 1 || n > 50 || in.SessionID == "" || strings.TrimSpace(in.IdempotencyKey) == "" {
		return Review{}, ErrInvalid
	}
	var out Review
	err := s.store.write(func(tx *sql.Tx) error {
		existing, err := scanJSON[Review](tx.QueryRow("SELECT body FROM reviews WHERE session=? AND artifact=? AND idem=?", in.SessionID, in.ArtifactID, in.IdempotencyKey))
		if err == nil {
			out = existing
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		a, err := get(tx, in.ArtifactID)
		if err != nil {
			return err
		}
		if in.RevisionID == "" {
			in.RevisionID = a.HeadRevisionID
		}
		if _, err = revision(tx, a.ID, in.RevisionID); err != nil {
			return err
		}
		out = in
		out.ID, out.Status, out.CreatedAt = uuid.NewString(), ReviewSubmitted, now()
		out.CommentIDs = append([]string(nil), in.CommentIDs...)
		_, err = tx.Exec("INSERT INTO reviews(id,session,artifact,revision,idem,body) VALUES(?,?,?,?,?,?)", out.ID, in.SessionID, a.ID, in.RevisionID, in.IdempotencyKey, []byte("{}"))
		if err != nil {
			return err
		}
		for _, id := range in.CommentIDs {
			err = affected(tx.Exec("UPDATE comments SET review=? WHERE id=? AND artifact=? AND revision=? AND review IS NULL", out.ID, id, a.ID, in.RevisionID))
			if err != nil {
				return err
			}
		}
		for _, c := range comments {
			if c.ArtifactID != "" && c.ArtifactID != a.ID || c.RevisionID != "" && c.RevisionID != in.RevisionID {
				return ErrRevisionConflict
			}
			c.ArtifactID, c.RevisionID = a.ID, in.RevisionID
			saved, err := addComment(tx, c, "", out.ID)
			if err != nil {
				return err
			}
			out.CommentIDs = append(out.CommentIDs, saved.ID)
		}
		data, err := json.Marshal(out)
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE reviews SET body=? WHERE id=?", data, out.ID)
		return err
	})
	if err != nil {
		return Review{}, err
	}
	return out, nil
}

func scanComment(row scanner) (Comment, error) {
	var c Comment
	var data, thread []byte
	var seq int64
	var rid string
	if err := row.Scan(&data, &seq, &rid, &thread); err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, err
	}
	c.Seq, c.ReviewID = seq, rid
	err := json.Unmarshal(thread, &c.Thread)
	return c, err
}

// ListComments never acknowledges delivery. Resolution is orthogonal to unread state.
func (s *Service) ListComments(artifactID, sessionID, consumerID string, all bool) ([]Comment, error) {
	query := `SELECT c.body,c.seq,COALESCE(c.review,''),t.body FROM comments c
 JOIN threads t ON t.id=c.thread WHERE c.artifact=?`
	args := []any{artifactID}
	if !all {
		if sessionID == "" || consumerID == "" {
			return nil, ErrInvalid
		}
		query += ` AND c.seq>COALESCE((SELECT seq FROM cursors WHERE session=? AND consumer=? AND artifact=?),0)`
		args = append(args, sessionID, consumerID, artifactID)
	}
	return collect(s.store.db, scanComment, query+" ORDER BY c.seq", args...)
}

func (s *Service) Acknowledge(artifactID, sessionID, consumerID string, seq int64) error {
	if seq < 0 || sessionID == "" || consumerID == "" {
		return ErrInvalid
	}
	// Clamp to the latest committed comment, so a bogus/future ack cannot
	// suppress comments that have not been delivered yet.
	_, err := s.store.db.Exec(`INSERT INTO cursors(session,consumer,artifact,seq)
 VALUES(?,?,?,min(?,coalesce((SELECT max(seq) FROM comments WHERE artifact=?),0)))
 ON CONFLICT(session,consumer,artifact) DO UPDATE SET seq=max(seq,excluded.seq)`, sessionID, consumerID, artifactID, seq, artifactID)
	return err
}

func (s *Service) ResolveThread(threadID, by string) error { return s.resolve(threadID, by, true) }
func (s *Service) ReopenThread(threadID string) error      { return s.resolve(threadID, "", false) }
func (s *Service) resolve(id, by string, resolved bool) error {
	return s.store.write(func(tx *sql.Tx) error {
		t, err := threadByID(tx, id)
		if err != nil {
			return err
		}
		if resolved {
			t.Status, t.ResolvedBy, t.ResolvedAt = ThreadResolved, by, now()
		} else {
			t.Status, t.ResolvedBy, t.ResolvedAt = ThreadOpen, "", time.Time{}
		}
		return saveThread(tx, t)
	})
}

func (s *Service) SaveAnnotations(artifactID, revisionID string, annotations []ImageAnnotation) error {
	for _, a := range annotations {
		switch a.Kind {
		case "rect", "ellipse", "arrow", "brush":
			if len(a.Points) < 2 {
				return ErrInvalid
			}
		case "pin":
			if len(a.Points) < 1 {
				return ErrInvalid
			}
		default:
			return ErrInvalid
		}
		for _, p := range a.Points {
			if math.IsNaN(p.X) || math.IsNaN(p.Y) || p.X < 0 || p.Y < 0 || p.X > 1 || p.Y > 1 {
				return ErrInvalid
			}
		}
	}
	data, err := json.Marshal(annotations)
	if err != nil {
		return err
	}
	_, err = s.store.db.Exec(`INSERT INTO annotations(artifact,revision,body) VALUES(?,?,?)
 ON CONFLICT(artifact,revision) DO UPDATE SET body=excluded.body`, artifactID, revisionID, data)
	return err
}

func (s *Service) LoadAnnotations(artifactID, revisionID string) ([]ImageAnnotation, error) {
	v, err := scanJSON[[]ImageAnnotation](s.store.db.QueryRow("SELECT body FROM annotations WHERE artifact=? AND revision=?", artifactID, revisionID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return v, err
}

func clipped(v string, limit int) string {
	if len(v) <= limit {
		return v
	}
	for limit > 0 && !utf8.RuneStart(v[limit]) {
		limit--
	}
	return v[:limit] + "…"
}

// FormatReviewPrompt includes only the submitted IDs and never embeds image
// payloads. XML escaping applies to both attribute and character data.
func FormatReviewPrompt(review Review, comments []Comment, artifact Artifact) string {
	type item struct {
		ID       string `xml:"id,attr"`
		Author   string `xml:"author,attr"`
		Path     string `xml:"path,omitempty"`
		Location string `xml:"location,omitempty"`
		Quote    string `xml:"quote,omitempty"`
		Body     string `xml:"body"`
	}
	type prompt struct {
		XMLName  xml.Name `xml:"artifact_review"`
		ID       string   `xml:"id,attr"`
		Artifact string   `xml:"artifact_id,attr"`
		Revision string   `xml:"revision_id,attr"`
		Title    string   `xml:"title"`
		Summary  string   `xml:"summary"`
		Comments []item   `xml:"comment"`
	}
	p := prompt{ID: clipped(review.ID, 128), Artifact: clipped(review.ArtifactID, 128), Revision: clipped(review.RevisionID, 128), Title: clipped(artifact.Title, 256), Summary: clipped(review.Summary, 2048)}
	budget := 4096
	for _, id := range review.CommentIDs {
		if len(p.Comments) >= 50 {
			break
		}
		for _, c := range comments {
			if c.ID != id || c.ArtifactID != review.ArtifactID || c.ReviewID != "" && c.ReviewID != review.ID {
				continue
			}
			a := c.Thread.Anchor
			q := clipped(a.Quote, min(budget, 512))
			if budget == 0 {
				q = ""
			}
			budget = max(0, budget-len(q))
			// Bound scalar fields before encoding so the location is always valid JSON.
			data := map[string]any{}
			for _, key := range []string{"sheet", "cellRange", "page", "slide", "paragraph", "table", "row", "column", "start", "end", "startLine", "endLine", "side", "shape", "id", "x", "y"} {
				switch v := a.Data[key].(type) {
				case string:
					data[key] = clipped(v, 96)
				case int, int64, bool:
					data[key] = v
				case float64:
					if !math.IsInf(v, 0) && !math.IsNaN(v) {
						data[key] = v
					}
				}
			}
			place := c.Thread.Place
			place.Sheet, place.Hash = clipped(place.Sheet, 96), clipped(place.Hash, 96)
			loc, _ := json.Marshal(struct {
				Type, State string
				Data        map[string]any
				Place       Place
			}{clipped(a.Type, 32), clipped(a.State, 32), data, place})
			p.Comments = append(p.Comments, item{clipped(id, 128), clipped(c.Author, 64), clipped(c.Thread.Path, 512), string(loc), q, clipped(c.Body, 2048)})
			break
		}
	}
	data, _ := xml.Marshal(p)
	return string(data)
}
