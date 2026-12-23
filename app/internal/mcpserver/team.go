package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"agentlite/internal/artifact"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// Team Projects behind the unchanged tools: what a write reports when the
// member's role turned it into a proposal, and shared deliverables for
// artifact_manage.

// SetTeamProjects installs the workspace's Team Projects. fn may return nil.
// Without it every tool behaves as it does with no team server.
func (s *Server) SetTeamProjects(fn func() *project.Team) { s.teamProjects = fn }

func (s *Server) team() *project.Team {
	if s.teamProjects == nil {
		return nil
	}
	if t := s.teamProjects(); t.Connected() {
		return t
	}
	return nil
}

// readOnlyOffline reports a project the member cannot write while there is no
// server to take a proposal.
func (s *Server) readOnlyOffline(route memoryRoute) bool {
	return route.target.Role != "" && !route.target.Role.CanEdit() && s.team() == nil
}

// proposedResult reports a write that was kept as a proposal or a private
// note. The model must not tell the user that the project changed. handled is
// false for every other error.
func proposedResult(label string, err error) (res *Result, handled bool) {
	var pe *project.ProposedError
	if !errors.As(err, &pe) {
		return nil, false
	}
	if pe.PrivatePath != "" {
		res, _, _ = textResult(
			fmt.Sprintf("saved to your private project notes (%s). %s itself was not changed: your role there is read-only.", pe.PrivatePath, label),
			map[string]any{"routed": "private_notes", "path": pe.PrivatePath})
		return res, true
	}
	res, _, _ = textResult(
		fmt.Sprintf("%s. %s was not changed yet: the change to %s takes effect only when it is applied.", pe.Error(), label, pe.Proposal.Path),
		map[string]any{"routed": "proposal", "project": pe.Proposal.ProjectID, "proposal_id": pe.Proposal.ID, "target": pe.Proposal.Path, "status": pe.Proposal.Status})
	return res, true
}

// projectWriteFailed answers a failed project write: a proposal is reported
// as one, everything else as the error it is.
func (s *Server) projectWriteFailed(projectID string, err error) (*Result, any, error) {
	if res, ok := proposedResult("#"+s.projectTitle(projectID), err); ok {
		return res, nil, nil
	}
	return fail("%v", err)
}

// proposeWiki handles a wiki write in a Team Project the member can only
// read. handled is false when the write can go ahead as usual.
func (s *Server) proposeWiki(ctx context.Context, pid, page string, compose func(w *memory.WikiStore) (memory.WikiPage, error)) (res *Result, handled bool) {
	team := s.team()
	if pid == "" || team == nil {
		return nil, false
	}
	role, ok := team.Role(pid)
	if !ok || role.CanEdit() {
		return nil, false
	}
	err := team.ProposeWiki(ctx, pid, page, compose)
	if err == nil {
		res, _, _ = textResult(fmt.Sprintf("Wiki page [[%s]] already says this; nothing to propose.", page), map[string]any{"slug": page})
		return res, true
	}
	if res, ok := proposedResult("#"+s.projectTitle(pid), err); ok {
		return res, true
	}
	res, _, _ = fail("%v", err)
	return res, true
}

// ---------- Shared deliverables ----------

func sharedArtifactInfo(a project.Artifact) map[string]any {
	return map[string]any{"artifact_id": a.ID, "revision_id": a.HeadRevisionID, "title": a.Title, "kind": a.Kind,
		"project_id": a.ProjectID, "shared": true, "author": a.Author}
}

// sharedProject returns the Team Project a listing should include: the one
// asked for, or the one the turn belongs to.
func (s *Server) sharedProject(ctx context.Context, asked string) string {
	team := s.team()
	if team == nil {
		return ""
	}
	route := s.memoryRouteFor(ctx)
	if route.vault() {
		return ""
	}
	if asked == "" && route.toProject() {
		asked = route.target.Project
	}
	if asked == "" {
		return ""
	}
	if _, ok := team.Role(asked); !ok {
		return ""
	}
	return team.Memory().ResolveProjectAlias(asked)
}

// findShared looks an artifact ID up among the shared deliverables of the
// joined Team Projects, the turn's own project first. A vault thread finds
// none: nothing it does may reach a server.
func (s *Server) findShared(ctx context.Context, askedProject, id string) (project.Artifact, bool) {
	team := s.team()
	if team == nil || s.memoryRouteFor(ctx).vault() {
		return project.Artifact{}, false
	}
	tried := map[string]bool{}
	for _, pid := range append([]string{s.sharedProject(ctx, askedProject)}, team.Replicas()...) {
		if pid == "" || tried[pid] {
			continue
		}
		tried[pid] = true
		if a, err := team.Artifact(ctx, pid, id); err == nil {
			return a, true
		}
	}
	return project.Artifact{}, false
}

// manageShared runs a version action on a shared deliverable, with the same
// inputs and results as for one of the library.
func (s *Server) manageShared(ctx context.Context, action string, in artifactInput, a project.Artifact) (*Result, any, error) {
	team := s.team()
	if team == nil {
		return fail("%v", project.ErrOffline)
	}
	rev := in.RevisionID
	if rev == "" {
		rev = a.HeadRevisionID
	}
	switch action {
	case "read":
		data, err := team.ArtifactContent(ctx, a.ProjectID, a.ID, rev)
		if err != nil {
			return fail("%v", err)
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return fail("artifact is not UTF-8 text")
		}
		return limitedText(data, in.MaxBytes, "content", map[string]any{"artifact_id": a.ID, "revision_id": rev, "project_id": a.ProjectID, "shared": true})
	case "versions":
		items := make([]any, 0, len(a.Revisions))
		for _, v := range a.Revisions {
			items = append(items, map[string]any{"revision_id": v.ID, "parent_id": v.ParentID, "number": v.Number, "size": v.Size, "author": v.Author, "note": v.Note, "created_at": v.CreatedAt})
		}
		return artifactResult(map[string]any{"artifact_id": a.ID, "revision_id": a.HeadRevisionID, "project_id": a.ProjectID, "shared": true, "versions": items})
	case "update":
		if in.Content == nil || in.ExpectedRevisionID == "" {
			return fail("update requires content and expected_revision_id")
		}
		next, err := team.UpdateArtifact(ctx, a.ProjectID, a.ID, project.ArtifactInput{
			ExpectedRevisionID: in.ExpectedRevisionID, Note: in.Note, Content: []byte(*in.Content)})
		switch {
		case errors.Is(err, artifact.ErrRevisionConflict):
			return fail("revision conflict: %v; read the current head before retrying", err)
		case errors.Is(err, project.ErrForbidden):
			return fail("your role in #%s is read-only, so this shared deliverable was not changed", s.projectTitle(a.ProjectID))
		case err != nil:
			return fail("%v", err)
		}
		return artifactResult(sharedArtifactInfo(next))
	}
	return fail("%s is not available for a deliverable shared with a team project (use read, versions or update)", action)
}
