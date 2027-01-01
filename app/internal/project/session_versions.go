package project

import "strings"

// SessionVersion pins a previously published project deliverable. Only its
// identity and display metadata travel in the task log, never a blob or path.
type SessionVersion struct {
	ArtifactID string `json:"artifact_id"`
	RevisionID string `json:"revision_id"`
	ParentID   string `json:"parent_id,omitempty"`
	Title      string `json:"title"`
	Number     int    `json:"number"`
}

// sessionVersion runs under the shared lock after task authorization. Unlike
// ArtifactContent, an empty revision must never resolve to a moving head.
func (s *Shared) sessionVersion(r projectRow, aid, rev string) (SessionVersion, error) {
	if strings.TrimSpace(aid) == "" || strings.TrimSpace(rev) == "" {
		return SessionVersion{}, ErrInvalid
	}
	svc, err := s.artifactService(r)
	if err != nil {
		return SessionVersion{}, err
	}
	it, err := svc.Get(aid)
	if err != nil {
		return SessionVersion{}, artifactError(err)
	}
	if it.ProjectID != r.id || it.ID != aid {
		return SessionVersion{}, ErrNotFound
	}
	revs, err := svc.Versions(aid)
	if err != nil {
		return SessionVersion{}, artifactError(err)
	}
	for _, v := range revs {
		if v.ID == rev && v.ArtifactID == aid {
			return SessionVersion{ArtifactID: aid, RevisionID: rev, ParentID: v.ParentID, Title: it.Title, Number: v.Number}, nil
		}
	}
	return SessionVersion{}, ErrNotFound
}
