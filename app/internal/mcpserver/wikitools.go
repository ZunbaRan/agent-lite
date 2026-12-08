package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
)

// SetSessionDB connects the pure-Go SQLite FTS5 verbatim archive (state.db).
func (s *Server) SetSessionDB(db *memory.SessionDB) { s.sessDB = db }

// SetWikiLLM connects the lightweight LLM runner for Knowledge-Wiki compilation.
func (s *Server) SetWikiLLM(fn memory.LLMFunc) { s.wikiLLM = fn }

// SetProjectMounter registers the Shell callback that dynamically mounts or
// unmounts Project directories on the active session.
func (s *Server) SetProjectMounter(fn func(action, projectID string) ([]string, error)) {
	s.projectMounter = fn
}

func (s *Server) addWikiAndScheduleTools() {
	// 1. session_search (SQLite FTS5 verbatim search with side-chat provenance tags)
	sessionSearchHandler := func(ctx context.Context, in struct {
		Query       string `json:"query" jsonschema:"keyword or phrase to search verbatim transcripts (English or Chinese)"`
		SessionKind string `json:"session_kind,omitempty" jsonschema:"optional filter: main or side"`
		Project     string `json:"project,omitempty" jsonschema:"optional filter by bound project slug"`
		Limit       int    `json:"limit,omitempty" jsonschema:"max hits (default 8)"`
	}) (*Result, any, error) {
		return s.handleSessionSearch(in.Query, in.SessionKind, in.Project, in.Limit)
	}
	addOn(s, "session_search", "Fast (~20ms) SQLite FTS5 verbatim search across Main Chat & Side Chats. Results carry session_kind, bound_projects, and unpromoted-side-chat advisories.", sessionSearchHandler, s.srv, s.studioSrv, s.workerSrv)

	// 2. wiki_manage (Knowledge-Wiki read/write/append/search/compile on personal or project:<id>)
	wikiHandler := func(ctx context.Context, in struct {
		Action      string `json:"action" jsonschema:"index, read, search, write, append, or compile"`
		Target      string `json:"target,omitempty" jsonschema:"personal (default) or project:<project_id>"`
		Slug        string `json:"slug,omitempty" jsonschema:"wiki page slug (or _index, SKILL, profile)"`
		Domain      string `json:"domain,omitempty" jsonschema:"domain heading for new/updated page"`
		Description string `json:"description,omitempty" jsonschema:"one-sentence description for frontmatter"`
		Content     string `json:"content,omitempty" jsonschema:"markdown body (write) or provenance fact line (append)"`
		Query       string `json:"query,omitempty" jsonschema:"search query or compile instructions"`
		Hash        string `json:"hash,omitempty" jsonschema:"optional SHA-256 hash for CAS optimistic lock"`
	}) (*Result, any, error) {
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if isBGWorker(ctx) && (act == "write" || act == "append" || act == "compile") {
			return fail("background workers have read-only access to wiki_manage (action=%q blocked)", act)
		}
		return s.handleWikiAction(ctx, act, in.Target, in.Slug, in.Domain, in.Description, in.Content, in.Query, in.Hash)
	}
	addOn(s, "wiki_manage", "Read, search, update (with CAS lock & conflict protocol), or compile (Analyzer->Organizer) personal wiki/ or projects/<id>/wiki/.", wikiHandler, s.srv, s.studioSrv, s.workerSrv)

	// 3. project_space (top-level mountable Project directories)
	projectHandler := func(ctx context.Context, in struct {
		Action      string `json:"action" jsonschema:"list, create, mount, unmount, add_source, or archive"`
		ID          string `json:"id,omitempty" jsonschema:"project slug ID"`
		Title       string `json:"title,omitempty" jsonschema:"human title (for create)"`
		Kind        string `json:"kind,omitempty" jsonschema:"matter, deal, research, or general"`
		Description string `json:"description,omitempty" jsonschema:"short description or source file content"`
		Filename    string `json:"filename,omitempty" jsonschema:"source filename (for add_source)"`
	}) (*Result, any, error) {
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if isBGWorker(ctx) && act != "list" {
			return fail("background workers can only list projects (action=%q blocked)", act)
		}
		return s.handleProjectAction(act, in.ID, in.Title, in.Kind, in.Description, in.Filename)
	}
	addOn(s, "project_space", "Manage top-level mountable Project directories (projects/<id>/ with sources/, wiki/, deliverables/) and dynamically mount/unmount them onto the active session.", projectHandler, s.srv, s.studioSrv, s.workerSrv)

	// 4. schedule_manage (one-shot, interval, and 5-field cron scheduled tasks)
	scheduleHandler := func(ctx context.Context, in struct {
		Action          string   `json:"action" jsonschema:"list, create, pause, resume, run_now, or delete"`
		ID              string   `json:"id,omitempty" jsonschema:"schedule ID (for pause/resume/run_now/delete)"`
		Title           string   `json:"title,omitempty" jsonschema:"short title (for create)"`
		Kind            string   `json:"kind,omitempty" jsonschema:"once, interval, or cron"`
		TaskAction      string   `json:"task_action,omitempty" jsonschema:"notify, prompt, or wiki_dream"`
		RunAt           string   `json:"run_at,omitempty" jsonschema:"for once: ISO time (2026-12-09T09:00) or relative (+30m, +2h)"`
		IntervalSeconds int      `json:"interval_seconds,omitempty" jsonschema:"for interval: repeat interval in seconds (>=10)"`
		CronExpr        string   `json:"cron_expr,omitempty" jsonschema:"for cron: 5-field cron (min hour dom month dow), e.g. '0 23 * * *'"`
		Prompt          string   `json:"prompt,omitempty" jsonschema:"notification body or agent prompt to execute"`
		TargetSession   string   `json:"target_session,omitempty" jsonschema:"target session ID (default main)"`
		MountedProjects []string `json:"mounted_projects,omitempty" jsonschema:"project slugs to mount/compile when firing"`
		MaxRuns         int      `json:"max_runs,omitempty" jsonschema:"optional max executions for recurring task"`
	}) (*Result, any, error) {
		if s.Data == nil || s.Data.Schedules == nil {
			return fail("schedule store is not configured")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "list"
		}
		switch act {
		case "list":
			list := s.Data.Schedules.List(true)
			if len(list) == 0 {
				return textResult("No scheduled tasks.", map[string]any{"schedules": []any{}})
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "%d scheduled tasks:\n", len(list))
			for _, sc := range list {
				status := "active"
				if sc.Completed {
					status = "completed"
				} else if sc.Paused {
					status = "paused"
				}
				nextStr := "-"
				if sc.NextRunAt != nil {
					nextStr = sc.NextRunAt.Format("2006-01-02 15:04")
				}
				fmt.Fprintf(&sb, "- [%s] %s (%s/%s, %s, next=%s, runs=%d)\n", sc.ID, sc.Title, sc.Kind, sc.Action, status, nextStr, sc.RunCount)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"schedules": list})

		case "create":
			if isBGWorker(ctx) {
				return fail("background workers cannot create schedules directly")
			}
			kind := apps.ScheduleKind(strings.ToLower(strings.TrimSpace(in.Kind)))
			ns := apps.NewSchedule{
				Title:           in.Title,
				Kind:            kind,
				Action:          apps.ScheduleAction(strings.ToLower(strings.TrimSpace(in.TaskAction))),
				CronExpr:        in.CronExpr,
				Prompt:          in.Prompt,
				TargetSession:   in.TargetSession,
				MountedProjects: in.MountedProjects,
				MaxRuns:         in.MaxRuns,
			}
			if kind == apps.ScheduleOnce {
				at, err := parseScheduleRunAt(in.RunAt, s.Data.Now())
				if err != nil {
					return fail("run_at: %v", err)
				}
				ns.RunAt = &at
			} else if kind == apps.ScheduleInterval {
				ns.Interval = time.Duration(in.IntervalSeconds) * time.Second
			}
			created, err := s.Data.Schedules.Add(ns)
			if err != nil {
				return fail("%v", err)
			}
			nextStr := "-"
			if created.NextRunAt != nil {
				nextStr = created.NextRunAt.Format("2006-01-02 15:04")
			}
			return textResult(fmt.Sprintf("Created schedule [%s] %q (%s/%s, next=%s).", created.ID, created.Title, created.Kind, created.Action, nextStr), created)

		case "pause":
			sc, err := s.Data.Schedules.SetPaused(in.ID, true)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Paused schedule %s (%s).", sc.ID, sc.Title), sc)

		case "resume":
			sc, err := s.Data.Schedules.SetPaused(in.ID, false)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Resumed schedule %s (%s).", sc.ID, sc.Title), sc)

		case "run_now":
			sc, err := s.Data.Schedules.TriggerNow(in.ID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Triggered schedule %s (%s).", sc.ID, sc.Title), sc)

		case "delete":
			if err := s.Data.Schedules.Delete(in.ID); err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Deleted schedule %s.", in.ID), map[string]any{"deleted": in.ID})

		default:
			return fail("action must be list, create, pause, resume, run_now, or delete; got %q", in.Action)
		}
	}
	addOn(s, "schedule_manage", "Create and manage one-shot (once) and recurring (interval or 5-field cron) scheduled tasks supporting notify, prompt, and wiki_dream actions.", scheduleHandler, s.srv, s.studioSrv, s.workerSrv)
}

func (s *Server) handleSessionSearch(query, sessionKind, project string, limit int) (*Result, any, error) {
	if s.sessDB == nil {
		return fail("session search DB (state.db) is not configured")
	}
	hits, err := s.sessDB.SearchSessions(query, memory.SessionSearchOpts{
		SessionKind: sessionKind,
		Project:     project,
		Limit:       limit,
		Window:      1,
	})
	if err != nil {
		return fail("session_search: %v", err)
	}
	if len(hits) == 0 {
		return textResult(fmt.Sprintf("No verbatim transcript matches for %q.", query), map[string]any{"hits": []any{}})
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Session transcript matches for %q (%d):\n", query, len(hits))
	for i, h := range hits {
		tag := fmt.Sprintf("session=%s kind=%s role=%s time=%s", h.SessionID, h.SessionKind, h.Role, h.CreatedAt.Format("2006-01-02 15:04"))
		if len(h.BoundProjects) > 0 {
			tag += " projects=" + strings.Join(h.BoundProjects, ",")
		}
		if h.Promoted {
			tag += " promoted=true"
		}
		fmt.Fprintf(&sb, "\n[%d] (%s)\n", i+1, tag)
		if h.Advisory != "" {
			fmt.Fprintf(&sb, "    ADVISORY: %s\n", h.Advisory)
		}
		for _, b := range h.Before {
			fmt.Fprintf(&sb, "    before: %s\n", b)
		}
		fmt.Fprintf(&sb, "    match:  %s\n", h.Content)
		for _, a := range h.After {
			fmt.Fprintf(&sb, "    after:  %s\n", a)
		}
	}
	return textResult(strings.TrimSpace(sb.String()), map[string]any{"hits": hits})
}

func (s *Server) resolveWikiTarget(target string) (*memory.WikiStore, string, error) {
	if s.memStore == nil {
		return nil, "", fmt.Errorf("workspace store is not configured")
	}
	t := strings.TrimSpace(target)
	if t == "" || strings.EqualFold(t, "personal") {
		return s.memStore.PersonalWiki(), "", nil
	}
	pid := strings.TrimPrefix(strings.TrimPrefix(t, "project:"), "projects/")
	pw, err := s.memStore.ProjectWiki(pid)
	if err != nil {
		return nil, "", err
	}
	return pw, memory.SanitizeSlug(pid), nil
}

func (s *Server) handleWikiAction(ctx context.Context, act, target, slug, domain, desc, content, query, hash string) (*Result, any, error) {
	w, pid, err := s.resolveWikiTarget(target)
	if err != nil {
		return fail("%v", err)
	}
	switch act {
	case "index", "list", "":
		idx, err := w.ReadPage("_index")
		if err != nil {
			return fail("%v", err)
		}
		sk, _ := w.ReadPage("SKILL")
		return textResult(strings.TrimSpace(sk.Raw)+"\n\n---\n\n"+strings.TrimSpace(idx.Raw), map[string]any{"root": w.Root(), "pages": len(w.ListPages())})

	case "read":
		if slug == "" {
			slug = "_index"
		}
		pg, err := w.ReadPage(slug)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(pg.Raw, map[string]any{"slug": pg.Slug, "hash": pg.Hash, "conflicts": pg.Conflicts, "path": pg.Path})

	case "search":
		hits := w.Search(query, 8)
		if len(hits) == 0 {
			return textResult(fmt.Sprintf("No wiki matches for %q.", query), map[string]any{"hits": []any{}})
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Wiki matches for %q (%d):\n", query, len(hits))
		for i, h := range hits {
			cf := ""
			if h.HasConflict {
				cf = " [CONFLICT]"
			}
			fmt.Fprintf(&sb, "[%d] [[%s]] (%s)%s — %s\n", i+1, h.Slug, h.Domain, cf, h.Snippet)
		}
		return textResult(strings.TrimSpace(sb.String()), map[string]any{"hits": hits})

	case "write":
		pg, err := w.WritePage(slug, memory.WikiFrontmatter{
			Name:        slug,
			Domain:      domain,
			Description: desc,
		}, content, hash)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("Wrote wiki page [[%s]] (hash=%s).", pg.Slug, pg.Hash[:12]), map[string]any{"slug": pg.Slug, "hash": pg.Hash, "path": pg.Path})

	case "append":
		pg, err := w.AppendFact(slug, memory.WikiFrontmatter{
			Name:        slug,
			Domain:      domain,
			Description: desc,
		}, content)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("Appended fact to [[%s]] (hash=%s).", pg.Slug, pg.Hash[:12]), map[string]any{"slug": pg.Slug, "hash": pg.Hash, "path": pg.Path})

	case "compile":
		if s.wikiLLM == nil {
			return fail("wiki compiler LLM is not configured")
		}
		in := memory.CompileInput{Instructions: query}
		if pid == "" {
			in.Kind = memory.CompileKindTranscript
			in.SourceLabel = "personal-dream"
			if s.sessDB != nil {
				if tr, err := s.sessDB.RecentTranscript("main", 60); err == nil && strings.TrimSpace(tr) != "" {
					in.Sources = map[string]string{"main_transcript.txt": tr}
				}
			}
		} else {
			in.Kind = memory.CompileKindCorpus
			in.SourceLabel = "project:" + pid
			srcs, err := s.memStore.LoadProjectSources(pid)
			if err != nil {
				return fail("load project sources: %v", err)
			}
			in.Sources = srcs
		}
		rep, err := memory.CompileWiki(ctx, w, s.wikiLLM, in)
		if err != nil {
			return fail("compile wiki: %v", err)
		}
		b, _ := json.Marshal(rep)
		return textResult(fmt.Sprintf("Compiled wiki (%s): %d pages, %d merges, %d conflicts added. %s", rep.Kind, rep.IndexEntries, rep.MergesApplied, rep.ConflictsAdded, rep.Summary), json.RawMessage(b))

	default:
		return fail("wiki action must be index, read, search, write, append, or compile; got %q", act)
	}
}

func (s *Server) handleProjectAction(act, id, title, kind, desc, filename string) (*Result, any, error) {
	if s.memStore == nil {
		return fail("workspace store is not configured")
	}
	switch act {
	case "list", "":
		list := s.memStore.ListProjects(false)
		var mounted []string
		if s.projectMounter != nil {
			mounted, _ = s.projectMounter("list", "")
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Projects (%d) | Mounted on active session: %v\n", len(list), mounted)
		for _, p := range list {
			fmt.Fprintf(&sb, "- [%s] %s (%s) — sources:%d wiki_pages:%d dir:%s\n", p.ID, p.Title, p.Kind, p.SourceCount, p.WikiPages, p.Dir)
		}
		return textResult(strings.TrimSpace(sb.String()), map[string]any{"projects": list, "mounted": mounted})

	case "create":
		meta, err := s.memStore.CreateProjectSpace(id, title, kind, desc)
		if err != nil {
			return fail("%v", err)
		}
		if s.projectMounter != nil {
			_, _ = s.projectMounter("mount", meta.ID)
		}
		return textResult(fmt.Sprintf("Created and mounted Project [%s] %q at %s.", meta.ID, meta.Title, meta.Dir), meta)

	case "mount":
		if s.projectMounter == nil {
			return fail("project mounting is not wired")
		}
		mounted, err := s.projectMounter("mount", id)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("Mounted project %q. Active mounts: %v", id, mounted), map[string]any{"mounted": mounted})

	case "unmount":
		if s.projectMounter == nil {
			return fail("project mounting is not wired")
		}
		mounted, err := s.projectMounter("unmount", id)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("Unmounted project %q. Active mounts: %v", id, mounted), map[string]any{"mounted": mounted})

	case "add_source":
		p, err := s.memStore.AddProjectSource(id, filename, []byte(desc))
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("Saved immutable source into project %q -> %s", id, p), map[string]any{"path": p})

	case "archive":
		if err := s.memStore.ArchiveProjectSpace(id); err != nil {
			return fail("%v", err)
		}
		if s.projectMounter != nil {
			_, _ = s.projectMounter("unmount", id)
		}
		return textResult(fmt.Sprintf("Archived project %q.", id), map[string]any{"archived": id})

	default:
		return fail("project action must be list, create, mount, unmount, add_source, or archive; got %q", act)
	}
}

func parseScheduleRunAt(raw string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, fmt.Errorf("run_at is required for one-shot schedules")
	}
	if strings.HasPrefix(s, "+") {
		d, err := time.ParseDuration(strings.TrimPrefix(s, "+"))
		if err != nil || d <= 0 {
			return time.Time{}, fmt.Errorf("invalid relative duration %q", raw)
		}
		return now.Add(d), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("could not parse run_at %q (use RFC3339, 2006-01-02T15:04, or +30m)", raw)
}
