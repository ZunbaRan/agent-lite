package shell

import (
	"context"
	"strings"
	"time"

	"agentlite/internal/artifact"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/project"
)

// shellBuilderProjectBridge implements appbuilder.ProjectBridge over the Shell's
// unified project.Store, work-item claim board, and artifact stores so Pi Roam-style
// Builder micro-apps (Kanban boards, triage dashboards, review trackers) can read
// and mutate live project state with role enforcement and real-time SSE broadcasts.
type shellBuilderProjectBridge struct {
	s *Shell
}

var _ appbuilder.ProjectBridge = (*shellBuilderProjectBridge)(nil)

func (b *shellBuilderProjectBridge) ProjectInfo(ctx context.Context, projectID string) (string, []string, bool) {
	if b == nil || b.s == nil || strings.TrimSpace(projectID) == "" {
		return "", nil, false
	}
	inf, err := b.s.projectStore().Info(ctx, projectID)
	if err != nil {
		return "", nil, false
	}
	members := make([]string, 0, len(inf.Members))
	for _, m := range inf.Members {
		h := strings.TrimSpace(m.Handle)
		if h == "" {
			continue
		}
		if !strings.HasPrefix(h, "@") {
			h = "@" + h
		}
		members = append(members, h)
	}
	if len(members) == 0 {
		h := strings.TrimSpace(localMember().Handle)
		if h != "" {
			members = append(members, "@"+strings.TrimPrefix(h, "@"))
		}
	}
	return inf.Title, members, true
}

func (b *shellBuilderProjectBridge) ListTodos(ctx context.Context, projectID string) ([]appbuilder.ProjectTodoItem, error) {
	if b == nil || b.s == nil {
		return []appbuilder.ProjectTodoItem{}, nil
	}
	list, err := b.s.projectStore().Todos(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]appbuilder.ProjectTodoItem, 0, len(list))
	for _, td := range list {
		out = append(out, appbuilder.ProjectTodoItem{
			ID:        td.ID,
			Title:     td.Title,
			Done:      td.Done,
			Priority:  td.Priority,
			Assignee:  td.Assignee,
			CreatedBy: td.CreatedBy,
		})
	}
	return out, nil
}

func (b *shellBuilderProjectBridge) MutateTodo(ctx context.Context, projectID, actor, op string, item appbuilder.ProjectTodoItem) ([]appbuilder.ProjectTodoItem, error) {
	if b == nil || b.s == nil {
		return nil, project.ErrOffline
	}
	normOp := strings.ToLower(strings.TrimSpace(op))
	if normOp == "" {
		normOp = project.TodoAdd
	}
	if normOp == "toggle" {
		normOp = project.TodoDone
		if cur, err := b.ListTodos(ctx, projectID); err == nil {
			for _, td := range cur {
				if td.ID == strings.TrimSpace(item.ID) && td.Done {
					normOp = project.TodoReopen
					break
				}
			}
		}
	}
	var todoArg *project.Todo
	if normOp == project.TodoAdd || normOp == project.TodoUpdate {
		todoArg = &project.Todo{
			ID:        strings.TrimSpace(item.ID),
			ProjectID: projectID,
			Title:     strings.TrimSpace(item.Title),
			Done:      item.Done,
			Priority:  strings.TrimSpace(item.Priority),
			Assignee:  strings.TrimSpace(item.Assignee),
			CreatedBy: strings.TrimSpace(actor),
		}
	}
	top := project.NewTodoOp(normOp, strings.TrimSpace(item.ID), todoArg)
	if _, err := b.s.projectStore().ApplyTodoOp(ctx, projectID, top); err != nil {
		return nil, err
	}
	b.s.onMain(func() {
		b.s.invalidate()
	})
	return b.ListTodos(ctx, projectID)
}

func (b *shellBuilderProjectBridge) ListWorkItems(ctx context.Context, projectID string) ([]appbuilder.ProjectWorkItem, error) {
	if b == nil || b.s == nil {
		return []appbuilder.ProjectWorkItem{}, nil
	}
	wl, err := b.s.ListProjectWork(ctx, "", projectID)
	if err != nil {
		return nil, err
	}
	out := make([]appbuilder.ProjectWorkItem, 0, len(wl.Items))
	for _, wi := range wl.Items {
		upd := ""
		if !wi.UpdatedAt.IsZero() {
			upd = wi.UpdatedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, appbuilder.ProjectWorkItem{
			ID:        wi.ID,
			Title:     wi.Title,
			Status:    wi.Status,
			ClaimedBy: wi.ClaimedBy,
			Touches:   append([]string(nil), wi.Touches...),
			UpdatedAt: upd,
		})
	}
	return out, nil
}

func (b *shellBuilderProjectBridge) MutateWorkItem(ctx context.Context, projectID, actor, op string, item appbuilder.ProjectWorkItem) ([]appbuilder.ProjectWorkItem, error) {
	if b == nil || b.s == nil {
		return nil, project.ErrOffline
	}
	normOp := strings.ToLower(strings.TrimSpace(op))
	if normOp == "" || normOp == "claim" || normOp == "add" || normOp == "create" {
		res, err := b.s.ClaimProjectWork(ctx, mcpserver.ProjectWorkRequest{
			ProjectID:    projectID,
			ItemID:       strings.TrimSpace(item.ID),
			Title:        strings.TrimSpace(item.Title),
			Touches:      item.Touches,
			ThreadID:     "builder:" + strings.TrimPrefix(strings.TrimSpace(actor), "@"),
			LeaseMinutes: 30,
		})
		if err != nil {
			return nil, err
		}
		_ = res
	} else {
		nextStatus := project.WorkOpen
		switch normOp {
		case "done", "complete":
			nextStatus = project.WorkDone
		case "in_review", "review":
			nextStatus = project.WorkInReview
		case "release", "open", "reopen":
			nextStatus = project.WorkOpen
		default:
			if st := strings.TrimSpace(item.Status); st != "" {
				nextStatus = st
			}
		}
		if _, err := b.s.ReleaseProjectWork(ctx, mcpserver.ProjectWorkRequest{
			ProjectID:  projectID,
			ItemID:     strings.TrimSpace(item.ID),
			NextStatus: nextStatus,
		}); err != nil {
			return nil, err
		}
	}
	b.s.onMain(func() {
		b.s.invalidate()
	})
	return b.ListWorkItems(ctx, projectID)
}

func (b *shellBuilderProjectBridge) ListArtifacts(ctx context.Context, projectID string) ([]appbuilder.ProjectArtifactItem, error) {
	if b == nil || b.s == nil {
		return []appbuilder.ProjectArtifactItem{}, nil
	}
	seen := map[string]bool{}
	var out []appbuilder.ProjectArtifactItem

	if project.TeamProjectID(projectID) {
		if t := b.s.teamProjects(); t != nil && t.AnyConnected() {
			if arts, err := t.Artifacts(ctx, projectID); err == nil {
				for _, a := range arts {
					if seen[a.ID] {
						continue
					}
					seen[a.ID] = true
					out = append(out, appbuilder.ProjectArtifactItem{
						ID:         a.ID,
						Title:      a.Title,
						Kind:       a.Kind,
						RevisionID: a.HeadRevisionID,
						Author:     a.Author,
						DeepLink:   appbuilder.ThingDeepLink(projectID, a.ID),
					})
				}
			}
		}
	}

	if b.s.artifactSvc != nil {
		if list, err := b.s.artifactSvc.List(artifact.ListFilter{ProjectID: projectID}); err == nil {
			for _, a := range list {
				if seen[a.ID] {
					continue
				}
				seen[a.ID] = true
				out = append(out, appbuilder.ProjectArtifactItem{
					ID:         a.ID,
					Title:      a.Title,
					Kind:       a.Kind,
					RevisionID: a.HeadRevisionID,
					DeepLink:   appbuilder.ThingDeepLink(projectID, a.ID),
				})
			}
		}
	}
	if out == nil {
		out = []appbuilder.ProjectArtifactItem{}
	}
	return out, nil
}
