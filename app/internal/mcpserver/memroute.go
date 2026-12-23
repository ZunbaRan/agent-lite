package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// Dual-layer memory routing (spec 10.2).
//
// The `memory` and `wiki_manage` tools keep their names, schemas and
// descriptions. What changes is where a call lands when the host says the
// current turn's memory target is a project:
//
//   - memory(write|append, event|daily) goes to the project (OVERVIEW.md, a
//     topic subpage, or notes.md) instead of personal events / daily logs.
//   - memory(write|append, user) is refused when the text carries a project
//     fact, and always refused in a vault (isolated) project.
//   - memory(list|read|search|archive) returns no personal memory in a vault.
//   - wiki_manage(write|append) aimed at the personal wiki goes to the
//     project's wiki.
//
// Without a resolver, or when the target is personal, every call behaves
// exactly as before.

// SetMemoryTargetResolver installs the host callback that says, for a session,
// where the current turn's durable knowledge is written. The Info is the
// target project's view and is only read when the target is a project.
func (s *Server) SetMemoryTargetResolver(fn func(sessionID string) (project.MemoryTarget, project.Info)) {
	s.memoryTarget = fn
}

// memoryRoute is one tool call's resolved memory target.
type memoryRoute struct {
	target project.MemoryTarget
	info   project.Info
}

// toProject reports whether durable knowledge of this turn belongs to a project.
func (r memoryRoute) toProject() bool {
	return r.target.Mode == project.MemoryProject && strings.TrimSpace(r.target.Project) != ""
}

// vault reports whether the target is an isolated project.
func (r memoryRoute) vault() bool {
	return r.toProject() && r.info.EffScope == project.ScopeIsolated
}

// label is the project as shown to the model and the user: "#Title".
func (r memoryRoute) label() string {
	if t := strings.TrimSpace(r.info.Title); t != "" {
		return "#" + t
	}
	return "#" + r.target.Project
}

func (s *Server) memoryRouteFor(ctx context.Context) memoryRoute {
	if s.memoryTarget == nil {
		return memoryRoute{}
	}
	inv := s.invocation(ctx)
	if inv.SessionID == "" {
		return memoryRoute{}
	}
	tgt, inf := s.memoryTarget(inv.SessionID)
	return memoryRoute{target: tgt, info: inf}
}

// memoryScopeKind mirrors memory.Store's scope aliases.
func memoryScopeKind(scope string) string {
	switch sc := strings.ToLower(strings.TrimSpace(scope)); sc {
	case "user":
		return "user"
	case "index", "core", "memory", "global":
		return "index"
	case "event", "events", "project", "projects", "case", "cases":
		return "event"
	case "event_notes", "notes":
		return "event_notes"
	case "daily", "day", "log":
		return "daily"
	case "archive", "archives":
		return "archive"
	default:
		return sc
	}
}

func routedResult(route memoryRoute, updated string) *Result {
	res, _, _ := textResult(
		fmt.Sprintf("已同步写入 %s（更新：%s）", route.label(), updated),
		map[string]any{"routed": "project", "project": route.target.Project, "updated": updated},
	)
	return res
}

// vaultMemoryNotice answers a personal-memory read from a vault thread.
func vaultMemoryNotice(route memoryRoute) *Result {
	res, _, _ := textResult(
		fmt.Sprintf("Personal memory is not available in a vault project thread. Read %s with `project_space` instead.", route.label()),
		map[string]any{"vault": true, "project": route.target.Project},
	)
	return res
}

// filterVaultHits drops every personal hit: USER.md, events, event notes and
// daily logs are not returned to a vault thread.
func filterVaultHits(hits []memory.SearchHit) []memory.SearchHit {
	out := make([]memory.SearchHit, 0, len(hits))
	for _, h := range hits {
		switch memoryScopeKind(h.Scope) {
		case "user", "index", "event", "event_notes", "daily", "archive":
			continue
		}
		out = append(out, h)
	}
	return out
}

// routeMemoryWrite applies project-mode routing to memory(write|append).
// handled == false means the call continues on the personal path unchanged.
func (s *Server) routeMemoryWrite(route memoryRoute, action string, in memoryToolIn) (res *Result, handled bool) {
	if !route.toProject() {
		return nil, false
	}
	scope := in.Scope
	if scope == "" {
		scope = "daily"
	}
	kind := memoryScopeKind(scope)
	switch kind {
	case "user":
		err := project.CheckUserMemoryWrite(in.Content, route.info)
		switch {
		case err == nil:
			return nil, false // a genuine personal preference
		case errors.Is(err, project.ErrVaultMemory):
			res, _, _ = fail("personal memory cannot be written from a vault project thread; keep what belongs to %s in the project with `project_space`", route.label())
		default:
			res, _, _ = fail("%v", err)
		}
		return res, true
	case "event", "event_notes", "daily":
		// routed below
	default:
		return nil, false
	}

	content := strings.TrimSpace(in.Content)
	if content == "" {
		res, _, _ = fail("content is required")
		return res, true
	}
	if s.readOnlyOffline(route) {
		res, _, _ = fail("your role in %s is read-only and no team server is connected, so nothing was saved or proposed", route.label())
		return res, true
	}
	// A member whose role is read-only writes all the same: the project turns
	// it into a proposal, or a private note, and says so in the error.
	pid := route.target.Project
	name := strings.TrimSpace(in.Name)
	isNotes := kind == "event_notes" || strings.HasSuffix(strings.ToLower(name), "/notes")

	// An append is a note; so is anything aimed at a daily log or at notes.
	if action == "append" || kind == "daily" || isNotes {
		if err := s.memStore.AppendProjectNote(pid, "agent", "chat", content); err != nil {
			if pres, ok := proposedResult(route.label(), err); ok {
				return pres, true
			}
			res, _, _ = fail("%v", err)
			return res, true
		}
		return routedResult(route, "notes.md"), true
	}

	// A write replaces a page: the overview, or a topic subpage named by name.
	if isProjectOverviewName(name, route.info) {
		_, hash := project.ReadOverview(route.info.Dir)
		if _, err := s.memStore.UpdateProjectOverview(pid, content, hash); err != nil {
			if pres, ok := proposedResult(route.label(), err); ok {
				return pres, true
			}
			res, _, _ = fail("could not update OVERVIEW.md of %s: %v (read it again with `project_space` and retry)", route.label(), err)
			return res, true
		}
		return routedResult(route, "OVERVIEW.md"), true
	}
	hash := ""
	if _, h, err := s.memStore.ReadProjectSubpage(pid, name); err == nil {
		hash = h
	}
	if _, err := s.memStore.WriteProjectSubpage(pid, name, content, hash); err != nil {
		if pres, ok := proposedResult(route.label(), err); ok {
			return pres, true
		}
		if errors.Is(err, project.ErrForbidden) || errors.Is(err, project.ErrOffline) || errors.Is(err, memory.ErrVersionConflict) || errors.Is(err, memory.ErrEditingLocked) || errors.Is(err, memory.ErrSecretRejected) {
			res, _, _ = fail("could not update %s of %s: %v", name, route.label(), err)
			return res, true
		}
		// The name is not a valid subpage: keep the knowledge as a note.
		if nerr := s.memStore.AppendProjectNote(pid, "agent", "chat", "["+name+"] "+content); nerr != nil {
			if pres, ok := proposedResult(route.label(), nerr); ok {
				return pres, true
			}
			res, _, _ = fail("%v", nerr)
			return res, true
		}
		return routedResult(route, "notes.md"), true
	}
	return routedResult(route, subpageFileName(name)), true
}

// isProjectOverviewName reports whether a memory(write, event) name means the
// project itself rather than one of its topic subpages.
func isProjectOverviewName(name string, inf project.Info) bool {
	n := strings.TrimSpace(name)
	if n == "" {
		return true
	}
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(n)), ".md")
	if base == "overview" {
		return true
	}
	slug := memory.SanitizeSlug(n)
	if slug == "" {
		return true
	}
	return slug == memory.SanitizeSlug(inf.ID) || slug == memory.SanitizeSlug(inf.Title) || strings.EqualFold(n, strings.TrimSpace(inf.Title))
}

// subpageFileName is the file memory.Store.WriteProjectSubpage writes for name.
func subpageFileName(name string) string {
	n := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".md")
	return memory.SanitizeSlug(n) + ".md"
}
