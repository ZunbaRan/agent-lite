package project

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"agentlite/internal/artifact"
	"agentlite/internal/memory"
)

// Shared deliverables (spec 7.6). Each Team Project has its own
// artifact.Service on the server: the index is _meta/artifacts.db, which is
// not part of the shared tree, and the content is in the server's shared
// blob store. Members reach it only through the methods here.

// MaxArtifactBytes bounds one revision of a shared deliverable.
const MaxArtifactBytes = 32 << 20

// Artifact is a shared deliverable as members see it.
type Artifact struct {
	ID             string    `json:"id"`
	ProjectID      string    `json:"project_id"`
	Kind           string    `json:"kind"`
	Title          string    `json:"title"`
	MIME           string    `json:"mime,omitempty"`
	Language       string    `json:"language,omitempty"`
	HeadRevisionID string    `json:"head_revision_id"`
	Revision       int       `json:"revision"`
	Size           int64     `json:"size"`
	SHA256         string    `json:"sha256,omitempty"`
	Author         string    `json:"author,omitempty"` // @handle of the current revision
	Note           string    `json:"note,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// Revisions is filled when one artifact is read, newest first.
	Revisions []ArtifactRevision `json:"revisions,omitempty"`
}

// ArtifactRevision is one immutable version of a shared deliverable.
type ArtifactRevision struct {
	ID        string    `json:"id"`
	ParentID  string    `json:"parent_id,omitempty"`
	Number    int       `json:"number"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	Author    string    `json:"author,omitempty"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ArtifactInput creates a deliverable, or with ExpectedRevisionID updates
// one. Content travels as base64.
type ArtifactInput struct {
	Kind               string `json:"kind,omitempty"`
	Title              string `json:"title,omitempty"`
	MIME               string `json:"mime,omitempty"`
	Language           string `json:"language,omitempty"`
	Note               string `json:"note,omitempty"`
	ExpectedRevisionID string `json:"expected_revision_id,omitempty"`
	Content            []byte `json:"content"`
}

// ArtifactsResponse is the body of GET /v2/projects/{id}/artifacts.
type ArtifactsResponse struct {
	Artifacts []Artifact `json:"artifacts"`
}

// ArtifactComment is one comment on a shared deliverable.
type ArtifactComment struct {
	ID         string    `json:"id"`
	ThreadID   string    `json:"thread_id"`
	RevisionID string    `json:"revision_id"`
	Author     string    `json:"author"`
	Body       string    `json:"body"`
	ReplyTo    string    `json:"reply_to,omitempty"`
	Quote      string    `json:"quote,omitempty"`
	Resolved   bool      `json:"resolved,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// ArtifactCommentInput adds a comment, or answers one with ReplyTo.
type ArtifactCommentInput struct {
	RevisionID string `json:"revision_id,omitempty"`
	Body       string `json:"body"`
	ReplyTo    string `json:"reply_to,omitempty"`
	Quote      string `json:"quote,omitempty"`
}

// ArtifactCommentsResponse is the body of GET …/artifacts/{aid}/comments.
type ArtifactCommentsResponse struct {
	Comments []ArtifactComment `json:"comments"`
}

// ---------- The server's side ----------

// artifactService opens a project's deliverables on first use. It needs the
// lock.
func (s *Shared) artifactService(r projectRow) (*artifact.Service, error) {
	if svc := s.artifacts[r.id]; svc != nil {
		return svc, nil
	}
	store, err := artifact.OpenStore(filepath.Join(s.dir(r), "_meta", "artifacts.db"))
	if err != nil {
		return nil, err
	}
	svc := artifact.NewService(store, artifact.NewBlobStore(s.root, MaxArtifactBytes))
	if s.artifacts == nil {
		s.artifacts = map[string]*artifact.Service{}
	}
	s.artifacts[r.id] = svc
	return svc, nil
}

// closeArtifacts releases a project's database file before its directory
// moves or goes away. It needs the lock.
func (s *Shared) closeArtifacts(pid string) {
	if svc := s.artifacts[pid]; svc != nil {
		_ = svc.Close()
		delete(s.artifacts, pid)
	}
}

// Close releases what the store holds open. The server database is the
// caller's.
func (s *Shared) Close() error {
	if s == nil {
		return nil
	}
	s.lock()
	defer s.unlock()
	var err error
	for pid, svc := range s.artifacts {
		err = errors.Join(err, svc.Close())
		delete(s.artifacts, pid)
	}
	return err
}

func artifactError(err error) error {
	switch {
	case errors.Is(err, artifact.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	case errors.Is(err, artifact.ErrInvalid), errors.Is(err, artifact.ErrTooLarge):
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return err
}

func wireRevision(r artifact.Revision) ArtifactRevision {
	return ArtifactRevision{ID: r.ID, ParentID: r.ParentID, Number: r.Number, Size: r.Size, SHA256: r.BlobHash,
		Author: r.Author, Note: r.Note, CreatedAt: r.CreatedAt}
}

func wireArtifact(svc *artifact.Service, a artifact.Artifact, withRevisions bool) (Artifact, error) {
	out := Artifact{ID: a.ID, ProjectID: a.ProjectID, Kind: a.Kind, Title: a.Title, MIME: a.MIME, Language: a.Language,
		HeadRevisionID: a.HeadRevisionID, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt}
	revs, err := svc.Versions(a.ID)
	if err != nil {
		return Artifact{}, artifactError(err)
	}
	for _, r := range revs {
		if r.ID == a.HeadRevisionID {
			out.Revision, out.Size, out.SHA256, out.Author, out.Note = r.Number, r.Size, r.BlobHash, r.Author, r.Note
		}
		if withRevisions {
			out.Revisions = append(out.Revisions, wireRevision(r))
		}
	}
	return out, nil
}

// Artifacts lists a project's deliverables, most recently changed first.
func (s *Shared) Artifacts(a Actor, pid string) ([]Artifact, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return nil, err
	}
	list, err := svc.List(artifact.ListFilter{ProjectID: r.id})
	if err != nil {
		return nil, err
	}
	out := make([]Artifact, 0, len(list))
	for _, it := range list {
		w, err := wireArtifact(svc, it, false)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}

// Artifact returns one deliverable with its revisions.
func (s *Shared) Artifact(a Actor, pid, aid string) (Artifact, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return Artifact{}, err
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return Artifact{}, err
	}
	it, err := svc.Get(aid)
	if err != nil {
		return Artifact{}, artifactError(err)
	}
	return wireArtifact(svc, it, true)
}

// ArtifactContent returns the bytes of a revision ("" is the current one)
// and which revision they are.
func (s *Shared) ArtifactContent(a Actor, pid, aid, rev string) ([]byte, ArtifactRevision, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, ArtifactRevision{}, err
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return nil, ArtifactRevision{}, err
	}
	it, err := svc.Get(aid)
	if err != nil {
		return nil, ArtifactRevision{}, artifactError(err)
	}
	if rev = strings.TrimSpace(rev); rev == "" {
		rev = it.HeadRevisionID
	}
	revs, err := svc.Versions(it.ID)
	if err != nil {
		return nil, ArtifactRevision{}, artifactError(err)
	}
	for _, v := range revs {
		if v.ID == rev {
			data, err := svc.ReadContent(it.ID, v.ID)
			return data, wireRevision(v), artifactError(err)
		}
	}
	return nil, ArtifactRevision{}, fmt.Errorf("%w: revision %s", ErrNotFound, rev)
}

// CreateArtifact publishes a deliverable. Editors and owners.
func (s *Shared) CreateArtifact(a Actor, pid string, in ArtifactInput) (Artifact, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return Artifact{}, err
	}
	kind, title := strings.TrimSpace(in.Kind), clipText(oneLine(in.Title), 200)
	if kind == "" || title == "" {
		return Artifact{}, fmt.Errorf("%w: a deliverable needs a kind and a title", ErrInvalid)
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return Artifact{}, err
	}
	it, err := svc.Create(artifact.CreateInput{Kind: kind, Title: title, MIME: in.MIME, Language: in.Language, ProjectID: r.id,
		Author: a.At(), Note: clipText(oneLine(in.Note), 500), Content: in.Content})
	if err != nil {
		return Artifact{}, artifactError(err)
	}
	s.notify(r, "artifacts", r.seq)
	return wireArtifact(svc, it, true)
}

// UpdateArtifact adds a revision on top of in.ExpectedRevisionID. Editors and
// owners. A stale one is artifact.ErrRevisionConflict and changes nothing.
func (s *Shared) UpdateArtifact(a Actor, pid, aid string, in ArtifactInput) (Artifact, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return Artifact{}, err
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return Artifact{}, err
	}
	it, err := svc.Update(artifact.UpdateInput{ArtifactID: aid, ExpectedRevisionID: strings.TrimSpace(in.ExpectedRevisionID),
		Author: a.At(), Note: clipText(oneLine(in.Note), 500), Content: in.Content})
	if err != nil {
		return Artifact{}, artifactError(err)
	}
	s.notify(r, "artifacts", r.seq)
	return wireArtifact(svc, it, true)
}

// ArtifactComments lists the comments on a deliverable, oldest first.
func (s *Shared) ArtifactComments(a Actor, pid, aid string) ([]ArtifactComment, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return nil, err
	}
	if _, err := svc.Get(aid); err != nil {
		return nil, artifactError(err)
	}
	list, err := svc.ListComments(aid, "", "", true)
	if err != nil {
		return nil, artifactError(err)
	}
	out := make([]ArtifactComment, 0, len(list))
	for _, c := range list {
		out = append(out, wireComment(c))
	}
	return out, nil
}

func wireComment(c artifact.Comment) ArtifactComment {
	return ArtifactComment{ID: c.ID, ThreadID: c.ThreadID, RevisionID: c.RevisionID, Author: c.Author, Body: c.Body, ReplyTo: c.ReplyTo,
		Quote: c.Thread.Anchor.Quote, Resolved: c.Thread.Status == artifact.ThreadResolved, CreatedAt: c.CreatedAt}
}

// CommentArtifact adds a comment. Every member may, viewers included.
func (s *Shared) CommentArtifact(a Actor, pid, aid string, in ArtifactCommentInput) (ArtifactComment, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.contribute(a, pid)
	if err != nil {
		return ArtifactComment{}, err
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return ArtifactComment{}, err
	}
	body := artifact.CommentInput{ArtifactID: aid, RevisionID: strings.TrimSpace(in.RevisionID), Author: a.At(), Body: strings.TrimSpace(in.Body),
		Anchor: artifact.Anchor{Quote: in.Quote}}
	var c artifact.Comment
	if in.ReplyTo != "" {
		c, err = svc.ReplyComment(in.ReplyTo, body)
	} else {
		c, err = svc.AddComment(body)
	}
	if err != nil {
		return ArtifactComment{}, artifactError(err)
	}
	s.notify(r, "artifacts", r.seq)
	return wireComment(c), nil
}

// ArtifactRole returns a caller's role for the collaboration room of a
// deliverable, after checking that both exist.
func (s *Shared) ArtifactRole(a Actor, pid, aid string) (Role, Artifact, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.contribute(a, pid)
	if err != nil {
		return "", Artifact{}, err
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return "", Artifact{}, err
	}
	it, err := svc.Get(aid)
	if err != nil {
		return "", Artifact{}, artifactError(err)
	}
	art, err := wireArtifact(svc, it, false)
	return role, art, err
}

// ---------- The device's side ----------

// artifactCall is call with a revision mismatch turned back into the error
// package artifact uses for it.
func (t *Team) artifactCall(ctx context.Context, slug, method, path string, in, out any) error {
	c, err := t.clientOf(slug)
	if err != nil {
		return err
	}
	err = t.noteFor(slug, c.call(ctx, method, path, in, out))
	if errors.Is(err, memory.ErrVersionConflict) {
		return fmt.Errorf("%w: %w", artifact.ErrRevisionConflict, err)
	}
	return err
}

func (t *Team) sharedProject(id string) (string, error) {
	slug := t.mem.ResolveProjectAlias(id)
	if !t.isReplica(slug) {
		return "", fmt.Errorf("%w: %s", ErrLocalOnly, id)
	}
	return slug, nil
}

// Artifacts lists the deliverables of a Team Project.
func (t *Team) Artifacts(ctx context.Context, id string) ([]Artifact, error) {
	slug, err := t.sharedProject(id)
	if err != nil {
		return nil, err
	}
	var res ArtifactsResponse
	err = t.artifactCall(ctx, slug, http.MethodGet, projectPath(slug, "artifacts"), nil, &res)
	return res.Artifacts, err
}

// Artifact returns one deliverable with its revisions.
func (t *Team) Artifact(ctx context.Context, id, aid string) (Artifact, error) {
	slug, err := t.sharedProject(id)
	if err != nil {
		return Artifact{}, err
	}
	var out Artifact
	err = t.artifactCall(ctx, slug, http.MethodGet, projectPath(slug, "artifacts", url.PathEscape(aid)), nil, &out)
	return out, err
}

// ArtifactContent downloads a revision; "" is the current one.
func (t *Team) ArtifactContent(ctx context.Context, id, aid, rev string) ([]byte, error) {
	slug, err := t.sharedProject(id)
	if err != nil {
		return nil, err
	}
	c, err := t.clientOf(slug)
	if err != nil {
		return nil, err
	}
	p := projectPath(slug, "artifacts", url.PathEscape(aid), "content")
	if rev != "" {
		p += "?rev=" + url.QueryEscape(rev)
	}
	status, _, body, err := c.send(ctx, http.MethodGet, p, nil, nil)
	if err != nil {
		return nil, t.noteFor(slug, err)
	}
	if status != http.StatusOK {
		return nil, serverError(status, body)
	}
	return body, nil
}

// PublishArtifact copies content into a Team Project as a new deliverable.
func (t *Team) PublishArtifact(ctx context.Context, id string, in ArtifactInput) (Artifact, error) {
	slug, err := t.sharedProject(id)
	if err != nil {
		return Artifact{}, err
	}
	if _, err := t.writer(slug, needEdit); err != nil {
		return Artifact{}, err
	}
	var out Artifact
	err = t.artifactCall(ctx, slug, http.MethodPost, projectPath(slug, "artifacts"), in, &out)
	return out, err
}

// UpdateArtifact adds a revision to a deliverable. A mismatch of
// in.ExpectedRevisionID is artifact.ErrRevisionConflict.
func (t *Team) UpdateArtifact(ctx context.Context, id, aid string, in ArtifactInput) (Artifact, error) {
	slug, err := t.sharedProject(id)
	if err != nil {
		return Artifact{}, err
	}
	if _, err := t.writer(slug, needEdit); err != nil {
		return Artifact{}, err
	}
	var out Artifact
	err = t.artifactCall(ctx, slug, http.MethodPut, projectPath(slug, "artifacts", url.PathEscape(aid)), in, &out)
	return out, err
}

// ArtifactComments lists the comments on a deliverable.
func (t *Team) ArtifactComments(ctx context.Context, id, aid string) ([]ArtifactComment, error) {
	slug, err := t.sharedProject(id)
	if err != nil {
		return nil, err
	}
	var res ArtifactCommentsResponse
	err = t.artifactCall(ctx, slug, http.MethodGet, projectPath(slug, "artifacts", url.PathEscape(aid), "comments"), nil, &res)
	return res.Comments, err
}

// CommentArtifact comments on a deliverable.
func (t *Team) CommentArtifact(ctx context.Context, id, aid string, in ArtifactCommentInput) (ArtifactComment, error) {
	slug, err := t.sharedProject(id)
	if err != nil {
		return ArtifactComment{}, err
	}
	var out ArtifactComment
	err = t.artifactCall(ctx, slug, http.MethodPost, projectPath(slug, "artifacts", url.PathEscape(aid), "comments"), in, &out)
	return out, err
}
