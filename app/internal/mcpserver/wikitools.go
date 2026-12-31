package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/imbridge"
	"agentlite/internal/memory"
	"agentlite/internal/scriptcheck"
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

// SetScheduleTrigger registers the callback invoked when schedule_manage(action="run_now")
// triggers a scheduled task so it actually executes via the host runtime.
func (s *Server) SetScheduleTrigger(fn func(apps.ScheduledTask)) {
	s.onScheduleTrigger = fn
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

	// 3. project_space (top-level mountable Project directories — PRD Chapter 5)
	projectHandler := func(ctx context.Context, in struct {
		Action        string `json:"action" jsonschema:"list, create, mount, unmount, add_source, update_overview, append_note, read_notes, set_rules, read_rules, write_subpage, read_subpage, write_deliverable, read_deliverable, list_deliverables, delete_deliverable, bind_folder, unbind_folder, link_source, archive, or purge"`
		ID            string `json:"id,omitempty" jsonschema:"project slug ID"`
		Title         string `json:"title,omitempty" jsonschema:"human title (for create) or label (for bind_folder/link_source)"`
		Kind          string `json:"kind,omitempty" jsonschema:"matter, deal, research, or general"`
		Description   string `json:"description,omitempty" jsonschema:"short description, markdown content, note text, deliverable body, or rules body"`
		Content       string `json:"content,omitempty" jsonschema:"alias for description when writing markdown content or deliverable files"`
		Filename      string `json:"filename,omitempty" jsonschema:"source filename, subpage name (issues/parties), deliverable path under deliverables/ (e.g. report.md or spec/api.md), or source rel_path"`
		FolderPath    string `json:"folder_path,omitempty" jsonschema:"absolute local Mac folder path (for bind_folder/unbind_folder)"`
		SourceProject string `json:"source_project,omitempty" jsonschema:"source project ID (for link_source cross-project reference)"`
		Query         string `json:"query,omitempty" jsonschema:"optional keyword filter (for read_notes)"`
		Hash          string `json:"hash,omitempty" jsonschema:"optional SHA-256 hash for CAS optimistic lock"`
		Limit         int    `json:"limit,omitempty" jsonschema:"max tail entries to return (for read_notes, default 20)"`
	}) (*Result, any, error) {
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if isBGWorker(ctx) && act != "list" && act != "read_notes" && act != "read_rules" && act != "read_subpage" && act != "read_deliverable" && act != "list_deliverables" {
			return fail("background workers have read-only access to project_space (action=%q blocked)", act)
		}
		bodyText := in.Description
		if strings.TrimSpace(in.Content) != "" && strings.TrimSpace(bodyText) == "" {
			bodyText = in.Content
		}
		return s.handleProjectAction(ctx, projectActionReq{
			Action:        act,
			ID:            in.ID,
			Title:         in.Title,
			Kind:          in.Kind,
			Content:       bodyText,
			Filename:      in.Filename,
			FolderPath:    in.FolderPath,
			SourceProject: in.SourceProject,
			Query:         in.Query,
			Hash:          in.Hash,
			Limit:         in.Limit,
		})
	}
	addOn(s, "project_space", "Manage top-level mountable Project directories (projects/<id>/ with OVERVIEW.md, AGENTS.md, issues/parties subpages, tail-first notes.md, sources/, _links.json, external folder mounts, wiki/, deliverables/) and compliance purge. Create and purge require user confirmation.", projectHandler, s.srv, s.studioSrv, s.workerSrv)

	// 4. schedule_manage (Automations: one-shot watches, 0-token check_script & Prompt monitors, recurring cron/interval, wiki_dream, ideas_scan)
	scheduleHandler := func(ctx context.Context, in struct {
		Action          string   `json:"action" jsonschema:"list, create, update, test_script, pause, resume, run_now, complete_watch, history, or delete"`
		ID              string   `json:"id,omitempty" jsonschema:"schedule ID (for update/test_script/pause/resume/run_now/complete_watch/history/delete)"`
		Title           string   `json:"title,omitempty" jsonschema:"short title (for create/update)"`
		Kind            string   `json:"kind,omitempty" jsonschema:"once, interval, or cron"`
		TaskAction      string   `json:"task_action,omitempty" jsonschema:"notify, prompt, wiki_dream, or ideas_scan"`
		Mode            string   `json:"mode,omitempty" jsonschema:"prompt (default) or check_script (0-token read-only JS pre-check)"`
		CheckScript     string   `json:"check_script,omitempty" jsonschema:"JS check script source (load skill agent-lite-check-script first)"`
		ScriptTimeoutMs int      `json:"script_timeout_ms,omitempty" jsonschema:"check_script timeout ms (default 15000, max 30000)"`
		Category        string   `json:"category,omitempty" jsonschema:"watch (one-shot condition), monitor (web/script monitor), recurring, or system"`
		Condition       string   `json:"condition,omitempty" jsonschema:"completion condition for watch automations (auto-completes once satisfied)"`
		DeliveryMode    string   `json:"delivery_mode,omitempty" jsonschema:"inbox (quiet), notify, or both"`
		RunAt           string   `json:"run_at,omitempty" jsonschema:"for once: ISO time (2026-12-09T09:00) or relative (+30m, +2h)"`
		IntervalSeconds int      `json:"interval_seconds,omitempty" jsonschema:"for interval: repeat interval in seconds (>=10)"`
		CronExpr        string   `json:"cron_expr,omitempty" jsonschema:"for cron: 5-field cron (min hour dom month dow), e.g. '30 8 * * 1-5'"`
		Prompt          string   `json:"prompt,omitempty" jsonschema:"notification body or agent prompt"`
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
				cat := sc.Category
				if cat == "" {
					cat = string(sc.Kind)
				}
				extra := ""
				if sc.EffectiveMode() == apps.ScheduleModeCheckScript {
					extra = fmt.Sprintf(", mode=check_script, checked=%d, woke=%d", sc.CheckCount, sc.WakeCount)
				}
				fmt.Fprintf(&sb, "- [%s] %s (%s/%s/%s%s, %s, next=%s, runs=%d)\n", sc.ID, sc.Title, cat, sc.Kind, sc.Action, extra, status, nextStr, sc.RunCount)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"schedules": list})

		case "create":
			if isBGWorker(ctx) {
				return fail("background workers cannot create schedules directly")
			}
			isScript := strings.EqualFold(strings.TrimSpace(in.Mode), apps.ScheduleModeCheckScript) || strings.TrimSpace(in.CheckScript) != ""
			if isScript {
				if strings.TrimSpace(in.CheckScript) == "" {
					return fail("check_script is required when mode is check_script")
				}
				approved, guardErr := s.guardAndConfirmCheckScript(
					ctx,
					fmt.Sprintf("Create Check Script %q?", strings.TrimSpace(in.Title)),
					"Approve Check Script",
					in.Title,
					in.CheckScript,
					in.ScriptTimeoutMs,
					false,
				)
				if guardErr != "" {
					return fail("%s", guardErr)
				}
				if !approved {
					return textResult("rejected by user", map[string]any{"rejected": true})
				}
			}
			kind := apps.ScheduleKind(strings.ToLower(strings.TrimSpace(in.Kind)))
			ns := apps.NewSchedule{
				Title:           in.Title,
				Kind:            kind,
				Action:          apps.ScheduleAction(strings.ToLower(strings.TrimSpace(in.TaskAction))),
				Mode:            in.Mode,
				CheckScript:     in.CheckScript,
				ScriptTimeoutMs: in.ScriptTimeoutMs,
				Category:        in.Category,
				Condition:       in.Condition,
				DeliveryMode:    in.DeliveryMode,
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
			return textResult(fmt.Sprintf("Created schedule [%s] %q (%s/%s/%s, mode=%s, next=%s).", created.ID, created.Title, created.Category, created.Kind, created.Action, created.EffectiveMode(), nextStr), created)

		case "update":
			if isBGWorker(ctx) {
				return fail("background workers cannot update schedules directly")
			}
			id := strings.TrimSpace(in.ID)
			if id == "" {
				return fail("id is required for update")
			}
			existing, ok := s.Data.Schedules.Get(id)
			if !ok {
				return fail("schedule %q not found", id)
			}
			touchesScript := strings.EqualFold(strings.TrimSpace(in.Mode), apps.ScheduleModeCheckScript) ||
				strings.TrimSpace(in.CheckScript) != "" ||
				(existing.EffectiveMode() == apps.ScheduleModeCheckScript && !strings.EqualFold(strings.TrimSpace(in.Mode), apps.ScheduleModePrompt))
			if touchesScript {
				scriptToConfirm := strings.TrimSpace(in.CheckScript)
				if scriptToConfirm == "" {
					scriptToConfirm = existing.CheckScript
				}
				if scriptToConfirm == "" {
					return fail("check_script is required when mode is check_script")
				}
				titleToConfirm := strings.TrimSpace(in.Title)
				if titleToConfirm == "" {
					titleToConfirm = existing.Title
				}
				timeoutToConfirm := in.ScriptTimeoutMs
				if timeoutToConfirm <= 0 {
					timeoutToConfirm = existing.ScriptTimeoutMs
				}
				approved, guardErr := s.guardAndConfirmCheckScript(
					ctx,
					fmt.Sprintf("Update Check Script %q?", titleToConfirm),
					"Update Check Script",
					titleToConfirm,
					scriptToConfirm,
					timeoutToConfirm,
					false,
				)
				if guardErr != "" {
					return fail("%s", guardErr)
				}
				if !approved {
					return textResult("rejected by user", map[string]any{"rejected": true})
				}
			}
			var patch apps.UpdateSchedule
			if strings.TrimSpace(in.Title) != "" {
				v := in.Title
				patch.Title = &v
			}
			if strings.TrimSpace(in.Kind) != "" {
				k := apps.ScheduleKind(strings.ToLower(strings.TrimSpace(in.Kind)))
				patch.Kind = &k
			}
			if strings.TrimSpace(in.TaskAction) != "" {
				ta := apps.ScheduleAction(strings.ToLower(strings.TrimSpace(in.TaskAction)))
				patch.Action = &ta
			}
			if strings.TrimSpace(in.Mode) != "" {
				m := in.Mode
				patch.Mode = &m
			}
			if strings.TrimSpace(in.CheckScript) != "" {
				cs := in.CheckScript
				patch.CheckScript = &cs
			}
			if in.ScriptTimeoutMs > 0 {
				to := in.ScriptTimeoutMs
				patch.ScriptTimeoutMs = &to
			}
			if strings.TrimSpace(in.Category) != "" {
				c := in.Category
				patch.Category = &c
			}
			if strings.TrimSpace(in.Condition) != "" {
				cond := in.Condition
				patch.Condition = &cond
			}
			if strings.TrimSpace(in.DeliveryMode) != "" {
				dm := in.DeliveryMode
				patch.DeliveryMode = &dm
			}
			if strings.TrimSpace(in.RunAt) != "" {
				at, err := parseScheduleRunAt(in.RunAt, s.Data.Now())
				if err != nil {
					return fail("run_at: %v", err)
				}
				patch.RunAt = &at
			}
			if in.IntervalSeconds > 0 {
				iv := time.Duration(in.IntervalSeconds) * time.Second
				patch.Interval = &iv
			}
			if strings.TrimSpace(in.CronExpr) != "" {
				ce := in.CronExpr
				patch.CronExpr = &ce
			}
			if strings.TrimSpace(in.Prompt) != "" {
				pr := in.Prompt
				patch.Prompt = &pr
			}
			if strings.TrimSpace(in.TargetSession) != "" {
				ts := in.TargetSession
				patch.TargetSession = &ts
			}
			if len(in.MountedProjects) > 0 {
				mp := in.MountedProjects
				patch.MountedProjects = &mp
			}
			if in.MaxRuns > 0 {
				mr := in.MaxRuns
				patch.MaxRuns = &mr
			}
			updated, err := s.Data.Schedules.Update(id, patch)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Updated schedule [%s] %q (mode=%s).", updated.ID, updated.Title, updated.EffectiveMode()), updated)

		case "test_script":
			return s.handleTestScheduleScript(ctx, in.ID, in.Title, in.Kind, in.CheckScript, in.ScriptTimeoutMs, in.MountedProjects)

		case "complete_watch":
			sc, err := s.Data.Schedules.CompleteWatch(in.ID, in.Prompt)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Completed watch automation [%s] %q.", sc.ID, sc.Title), sc)

		case "history":
			for _, sc := range s.Data.Schedules.List(true) {
				if sc.ID == in.ID {
					if len(sc.History) == 0 {
						return textResult(fmt.Sprintf("No execution history yet for [%s] %q.", sc.ID, sc.Title), map[string]any{"history": []any{}})
					}
					var sb strings.Builder
					fmt.Fprintf(&sb, "History for [%s] %s (%d runs):\n", sc.ID, sc.Title, len(sc.History))
					for _, h := range sc.History {
						fmt.Fprintf(&sb, "- %s [%s] %s\n", h.At.Format("01-02 15:04"), h.Status, h.Summary)
					}
					return textResult(strings.TrimSpace(sb.String()), map[string]any{"history": sc.History})
				}
			}
			return fail("schedule %q not found", in.ID)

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
			if s.onScheduleTrigger != nil {
				s.onScheduleTrigger(sc)
			}
			return textResult(fmt.Sprintf("Triggered schedule %s (%s).", sc.ID, sc.Title), sc)

		case "delete":
			if err := s.Data.Schedules.Delete(in.ID); err != nil {
				return fail("%v", err)
			}
			s.deleteScheduleScriptState(in.ID)
			return textResult(fmt.Sprintf("Deleted schedule %s.", in.ID), map[string]any{"deleted": in.ID})

		default:
			return fail("action must be list, create, update, test_script, pause, resume, run_now, complete_watch, history, or delete; got %q", in.Action)
		}
	}
	addOn(s, "schedule_manage", "Create and manage Automations: one-shot watches (PRO-01), 0-token check_script & Prompt monitors (PRO-02), recurring cron/interval tasks, wiki_dream, and ideas_scan.", scheduleHandler, s.srv, s.studioSrv, s.workerSrv)
}

func (s *Server) handleSessionSearch(query, sessionKind, project string, limit int) (*Result, any, error) {
	if s.sessDB == nil {
		return textResult(fmt.Sprintf("No verbatim transcript matches for %q (session archive not initialized).", query), map[string]any{"hits": []any{}})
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
	// A write aimed at the personal wiki from a turn whose memory target is a
	// project lands in that project's wiki instead (spec 10.2).
	routedNote := ""
	if act == "write" || act == "append" {
		if t := strings.TrimSpace(target); t == "" || strings.EqualFold(t, "personal") {
			if route := s.memoryRouteFor(ctx); route.toProject() {
				if s.readOnlyOffline(route) {
					return fail("your role in %s is read-only and no team server is connected, so nothing was saved or proposed", route.label())
				}
				target = "project:" + route.target.Project
				routedNote = fmt.Sprintf(" 已同步写入 %s（更新：wiki/%s）", route.label(), strings.TrimSpace(slug))
			}
		}
	}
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
		write := func(w *memory.WikiStore) (memory.WikiPage, error) {
			return w.WritePage(slug, memory.WikiFrontmatter{
				Name:        slug,
				Domain:      domain,
				Description: desc,
			}, content, hash)
		}
		if res, ok := s.proposeWiki(ctx, pid, slug, write); ok {
			return res, nil, nil
		}
		pg, err := write(w)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("Wrote wiki page [[%s]] (hash=%s).", pg.Slug, pg.Hash[:12])+routedNote, map[string]any{"slug": pg.Slug, "hash": pg.Hash, "path": pg.Path})

	case "append":
		add := func(w *memory.WikiStore) (memory.WikiPage, error) {
			return w.AppendFact(slug, memory.WikiFrontmatter{
				Name:        slug,
				Domain:      domain,
				Description: desc,
			}, content)
		}
		if res, ok := s.proposeWiki(ctx, pid, slug, add); ok {
			return res, nil, nil
		}
		pg, err := add(w)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("Appended fact to [[%s]] (hash=%s).", pg.Slug, pg.Hash[:12])+routedNote, map[string]any{"slug": pg.Slug, "hash": pg.Hash, "path": pg.Path})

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

type projectActionReq struct {
	Action        string
	ID            string
	Title         string
	Kind          string
	Content       string
	Filename      string
	FolderPath    string
	SourceProject string
	Query         string
	Hash          string
	Limit         int
}

func (s *Server) projectTitle(id string) string {
	if s.memStore != nil {
		if meta, err := s.memStore.GetProject(id); err == nil && strings.TrimSpace(meta.Title) != "" {
			return meta.Title
		}
	}
	return memory.SanitizeSlug(id)
}

func (s *Server) handleProjectAction(ctx context.Context, req projectActionReq) (*Result, any, error) {
	if s.memStore == nil {
		return fail("workspace store is not configured")
	}
	act := strings.ToLower(strings.TrimSpace(req.Action))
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
			extra := ""
			if p.ExternalMounts > 0 {
				extra += fmt.Sprintf(" ext_folders:%d", p.ExternalMounts)
			}
			if p.LinkedSources > 0 {
				extra += fmt.Sprintf(" links:%d", p.LinkedSources)
			}
			if p.HasRules {
				extra += " rules:AGENTS.md"
			}
			if p.Origin != nil {
				extra += " team_project role:" + p.Origin.Role
			}
			fmt.Fprintf(&sb, "- [%s] %s (%s) — sources:%d wiki_pages:%d%s dir:%s\n", p.ID, p.Title, p.Kind, p.SourceCount, p.WikiPages, extra, p.Dir)
		}
		return textResult(strings.TrimSpace(sb.String()), map[string]any{"projects": list, "mounted": mounted})

	case "create":
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = strings.TrimSpace(req.ID)
		}
		if title == "" {
			return fail("project title or id is required")
		}
		slug := memory.SanitizeSlug(req.ID)
		if slug == "" {
			slug = memory.SanitizeSlug(title)
		}
		// PRD 5.2: 100% human-confirmed Project creation — never silently create zombie folders.
		kind := strings.TrimSpace(req.Kind)
		if kind == "" {
			kind = "general"
		}
		items := []string{
			fmt.Sprintf("Project: %s (%s, kind=%s)", title, slug, kind),
			fmt.Sprintf("Directory: projects/%s/ (OVERVIEW.md, notes.md, sources/, wiki/, deliverables/)", slug),
			"Will mount onto current session (sessions & projects remain 1:N decoupled)",
		}
		if !s.confirm(ctx, ConfirmRequest{
			Title:  fmt.Sprintf("Create Project %q?", title),
			Items:  items,
			Verb:   "Create Project",
			Detail: "New Projects are always user-confirmed. Declining activates a 7-day anti-nag cooldown.",
		}) {
			s.memStore.RecordProjectSuggestionDismissed(title)
			if slug != "" {
				s.memStore.RecordProjectSuggestionDismissed(slug)
			}
			return textResult("rejected by user (7-day anti-nag cooldown recorded; do not ask again unless user explicitly asks or attaches formal project files)", map[string]any{
				"rejected": true,
				"cooldown": "7d",
			})
		}
		meta, err := s.memStore.CreateProjectSpace(req.ID, title, kind, req.Content)
		if err != nil {
			return fail("%v", err)
		}
		if s.projectMounter != nil {
			_, _ = s.projectMounter("mount", meta.ID)
		}
		return textResult(fmt.Sprintf("已创建并挂载项目 #%s（id:%s, dir:%s）", meta.Title, meta.ID, meta.Dir), meta)

	case "mount":
		if s.projectMounter == nil {
			return fail("project mounting is not wired")
		}
		mounted, err := s.projectMounter("mount", req.ID)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("已挂载项目 #%s 到当前会话。当前挂载：%v", s.projectTitle(req.ID), mounted), map[string]any{"mounted": mounted})

	case "unmount":
		if s.projectMounter == nil {
			return fail("project mounting is not wired")
		}
		mounted, err := s.projectMounter("unmount", req.ID)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("已从当前会话卸载项目 #%s（会话不中断，仅下轮起不再读取该项目目录）。当前挂载：%v", s.projectTitle(req.ID), mounted), map[string]any{"mounted": mounted})

	case "add_source":
		p, err := s.memStore.AddProjectSource(req.ID, req.Filename, []byte(req.Content))
		if err != nil {
			return s.projectWriteFailed(req.ID, err)
		}
		return textResult(fmt.Sprintf("已同步写入 #%s（更新：sources/%s -> %s）", s.projectTitle(req.ID), req.Filename, p), map[string]any{"path": p})

	case "update_overview":
		h, err := s.memStore.UpdateProjectOverview(req.ID, req.Content, req.Hash)
		if err != nil {
			return s.projectWriteFailed(req.ID, err)
		}
		lines := len(strings.Split(strings.TrimSpace(req.Content), "\n"))
		warn := ""
		if lines > memory.MaxOverviewLines {
			warn = fmt.Sprintf(" (note: %d lines exceeds recommended %d-line OVERVIEW budget; consider moving detail to issues.md/parties.md)", lines, memory.MaxOverviewLines)
		}
		return textResult(fmt.Sprintf("已同步写入 #%s（更新：OVERVIEW.md, hash=%s）%s", s.projectTitle(req.ID), h[:12], warn), map[string]any{"hash": h, "lines": lines})

	case "append_note":
		if err := s.memStore.AppendProjectNote(req.ID, "agent", "session", req.Content); err != nil {
			return s.projectWriteFailed(req.ID, err)
		}
		return textResult(fmt.Sprintf("已同步写入 #%s（更新：notes.md）", s.projectTitle(req.ID)), map[string]any{"project": req.ID, "target": "notes.md"})

	case "read_notes":
		txt, err := s.memStore.ReadRecentNotes(req.ID, req.Limit, req.Query)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(txt, map[string]any{"project": req.ID})

	case "set_rules":
		p, err := s.memStore.SetProjectRules(req.ID, req.Content)
		if err != nil {
			return s.projectWriteFailed(req.ID, err)
		}
		if p == "" {
			return textResult(fmt.Sprintf("已清空 #%s 的项目规则（AGENTS.md）", s.projectTitle(req.ID)), map[string]any{"project": req.ID, "cleared": true})
		}
		return textResult(fmt.Sprintf("已同步写入 #%s（更新：AGENTS.md，优先级低于全局安全规则）", s.projectTitle(req.ID)), map[string]any{"path": p})

	case "read_rules":
		rules := s.memStore.ReadProjectRules(req.ID)
		if rules == "" {
			return textResult(fmt.Sprintf("项目 #%s 未配置 AGENTS.md 项目级规则。", s.projectTitle(req.ID)), map[string]any{"rules": ""})
		}
		return textResult(rules, map[string]any{"rules": rules})

	case "write_subpage":
		h, err := s.memStore.WriteProjectSubpage(req.ID, req.Filename, req.Content, req.Hash)
		if err != nil {
			return s.projectWriteFailed(req.ID, err)
		}
		return textResult(fmt.Sprintf("已同步写入 #%s（更新：%s, hash=%s）", s.projectTitle(req.ID), req.Filename, h[:12]), map[string]any{"hash": h, "subpage": req.Filename})

	case "read_subpage":
		fn := strings.TrimSpace(req.Filename)
		if strings.EqualFold(fn, "OVERVIEW") || strings.EqualFold(fn, "OVERVIEW.md") {
			meta, err := s.memStore.GetProject(req.ID)
			if err != nil {
				return fail("%v", err)
			}
			raw, err := os.ReadFile(filepath.Join(meta.Dir, "OVERVIEW.md"))
			if err != nil {
				return fail("read project OVERVIEW.md: %v", err)
			}
			txt := string(raw)
			return textResult(txt, map[string]any{"hash": memory.ContentHash(txt), "subpage": "OVERVIEW.md"})
		}
		txt, h, err := s.memStore.ReadProjectSubpage(req.ID, req.Filename)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(txt, map[string]any{"hash": h, "subpage": req.Filename})

	case "write_deliverable":
		rel, h, err := s.memStore.WriteProjectDeliverable(req.ID, req.Filename, []byte(req.Content), req.Hash)
		if err != nil {
			return s.projectWriteFailed(req.ID, err)
		}
		shortH := h
		if len(shortH) > 12 {
			shortH = shortH[:12]
		}
		return textResult(fmt.Sprintf("已同步写入 #%s 交付物（%s, hash=%s）", s.projectTitle(req.ID), rel, shortH), map[string]any{"hash": h, "path": rel})

	case "read_deliverable":
		rel, txt, h, err := s.memStore.ReadProjectDeliverable(req.ID, req.Filename)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(txt, map[string]any{"hash": h, "path": rel})

	case "list_deliverables":
		files, err := s.memStore.ListProjectDeliverables(req.ID)
		if err != nil {
			return fail("%v", err)
		}
		if len(files) == 0 {
			return textResult(fmt.Sprintf("项目 #%s 的 deliverables/ 目录暂无交付物文件。", s.projectTitle(req.ID)), map[string]any{"deliverables": []string{}})
		}
		return textResult(fmt.Sprintf("项目 #%s 共有 %d 个交付物：\n- %s", s.projectTitle(req.ID), len(files), strings.Join(files, "\n- ")), map[string]any{"deliverables": files})

	case "delete_deliverable":
		rel, err := s.memStore.RemoveProjectDeliverable(req.ID, req.Filename, req.Hash)
		if err != nil {
			return s.projectWriteFailed(req.ID, err)
		}
		return textResult(fmt.Sprintf("已从 #%s 删除交付物：%s", s.projectTitle(req.ID), rel), map[string]any{"deleted": rel})

	case "bind_folder":
		mounts, err := s.memStore.BindExternalFolder(req.ID, req.FolderPath, req.Title)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("已同步写入 #%s（更新：_meta/mounts.json，外部本地目录就地挂载，零文件拷贝；共 %d 个挂载目录）", s.projectTitle(req.ID), len(mounts)), map[string]any{"mounts": mounts})

	case "unbind_folder":
		mounts, err := s.memStore.UnbindExternalFolder(req.ID, req.FolderPath)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("已从 #%s 解除外部目录挂载（剩余 %d 个）", s.projectTitle(req.ID), len(mounts)), map[string]any{"mounts": mounts})

	case "link_source":
		links, err := s.memStore.LinkProjectSource(req.ID, req.SourceProject, req.Filename, req.Title)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(fmt.Sprintf("已同步写入 #%s（更新：sources/_links.json，单份原件引用 projects/%s/%s）", s.projectTitle(req.ID), memory.SanitizeSlug(req.SourceProject), req.Filename), map[string]any{"links": links})

	case "archive":
		title := s.projectTitle(req.ID)
		if err := s.memStore.ArchiveProjectSpace(req.ID); err != nil {
			return fail("%v", err)
		}
		if s.projectMounter != nil {
			_, _ = s.projectMounter("unmount_all", req.ID)
		}
		return textResult(fmt.Sprintf("已归档项目 #%s（移入 projects_archive/，并已从各会话自动卸载且不中断会话）。", title), map[string]any{"archived": req.ID})

	case "purge":
		slug := memory.SanitizeSlug(req.ID)
		if slug == "" {
			return fail("project id is required for purge")
		}
		meta, err := s.memStore.GetProject(slug)
		if err != nil {
			return fail("%v", err)
		}
		// PRD 5.7: Compliance One-Click Purge MUST be confirmed by user.
		if !s.confirm(ctx, ConfirmRequest{
			Title: fmt.Sprintf("彻底遗忘并清除项目 %q？", meta.Title),
			Items: []string{
				fmt.Sprintf("永久删除目录：%s", meta.Dir),
				"清理其他项目中指向该项目的跨项目引用（sources/_links.json）",
				"从 state.db 历史会话检索库中脱敏清除相关记录",
				"从个人 wiki/ 中剥离该项目残留（绝不动 USER.md）",
				"自动从所有会话卸载该项目目录（不会中断当前或旁聊会话）",
			},
			Verb:   "彻底清除",
			Detail: "不可逆操作，将生成合规清除审计回执（purge_audit.jsonl）。",
		}) {
			return textResult("rejected by user", map[string]any{"rejected": true})
		}
		receipt, err := s.memStore.PurgeProject(slug, s.sessDB)
		if err != nil {
			return fail("purge project: %v", err)
		}
		if s.projectMounter != nil {
			_, _ = s.projectMounter("unmount_all", slug)
		}
		return textResult(
			fmt.Sprintf("合规清除完成 #%s（id:%s）：删除目录 %d 个，脱敏 state.db %d 条，清理个人 Wiki %d 页，清理失效跨项目引用 %d 条，已从各会话卸载（会话未中断）。审计日志：%s",
				meta.Title, receipt.ProjectID, len(receipt.RemovedDirs), receipt.RedactedDBRows, receipt.CleanedWikiPages, receipt.CleanedSourceLinks, receipt.AuditLogPath),
			receipt,
		)

	default:
		return fail("project action must be list, create, mount, unmount, add_source, update_overview, append_note, read_notes, set_rules, read_rules, write_subpage, read_subpage, write_deliverable, read_deliverable, list_deliverables, delete_deliverable, bind_folder, unbind_folder, link_source, archive, or purge; got %q", act)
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

func isRemoteIMPrincipal(principal string) bool {
	p := strings.ToLower(strings.TrimSpace(principal))
	switch p {
	case "feishu", "lark", "telegram", "im", "a2a", "remote":
		return true
	}
	for _, pfx := range []string{"im:", "feishu:", "lark:", "telegram:", "a2a:", "remote:"} {
		if strings.HasPrefix(p, pfx) {
			return true
		}
	}
	return false
}

// guardAndConfirmCheckScript enforces both the remote-IM / unattended boundary
// and the mandatory desktop Confirm card (displaying full script source and
// allowed read-only tool whitelist) before creating, editing, or dry-running a check_script.
func (s *Server) guardAndConfirmCheckScript(
	ctx context.Context,
	confirmTitle, verb, schedTitle, script string,
	timeoutMs int,
	isDryRun bool,
) (approved bool, errMsg string) {
	if isBGWorker(ctx) {
		return false, "background workers cannot create, edit, or dry-run check_script schedules"
	}
	if err := imbridge.GuardCheckScriptContext(ctx); err != nil {
		return false, err.Error()
	}
	if rawInv, ok := InvocationFromContext(ctx); ok {
		if strings.TrimSpace(rawInv.RemoteOrigin) != "" {
			return false, fmt.Sprintf("remote channel (%s) cannot create, edit, or dry-run check_script schedules without desktop confirmation", rawInv.RemoteOrigin)
		}
		if isRemoteIMPrincipal(rawInv.Principal) {
			return false, fmt.Sprintf("remote principal (%s) cannot create, edit, or dry-run check_script schedules without desktop confirmation", rawInv.Principal)
		}
	}
	resolvedInv := s.invocation(ctx)
	if strings.TrimSpace(resolvedInv.RemoteOrigin) != "" {
		return false, fmt.Sprintf("remote channel (%s) cannot create, edit, or dry-run check_script schedules without desktop confirmation", resolvedInv.RemoteOrigin)
	}
	if isRemoteIMPrincipal(resolvedInv.Principal) {
		return false, fmt.Sprintf("remote principal (%s) cannot create, edit, or dry-run check_script schedules without desktop confirmation", resolvedInv.Principal)
	}
	if s.UI == nil {
		return false, "desktop confirmation UI is unavailable; check_script cannot bypass user confirmation in headless or remote contexts"
	}

	label := strings.TrimSpace(schedTitle)
	if label == "" {
		label = "Check Script"
	}
	detail := "Zero-token check script runs inside a pure-Go read-only sandbox before waking the model."
	if isDryRun {
		detail = "Dry-run executes the script once to preview wake/state diff without saving cursor state or waking the model."
	}
	items := []string{
		fmt.Sprintf("Schedule: %s (timeout=%dms, max %d tool calls)", label, apps.NormalizeScriptTimeoutMs(timeoutMs), scriptcheck.MaxToolCalls),
		"Allowed read-only tools: " + strings.Join(scriptcheck.WhitelistedTools, ", "),
		"Blocked: writes, bash, eval/Function, show_card, external IM/A2A, ~/.ssh, .env, setting.json",
		"Script:\n" + strings.TrimSpace(script),
	}
	ok := s.confirm(ctx, ConfirmRequest{
		Title:  confirmTitle,
		Items:  items,
		Verb:   verb,
		Detail: detail,
	})
	return ok, ""
}

func (s *Server) scriptCheckStateStore() (*scriptcheck.StateStore, error) {
	s.scriptStateMu.Lock()
	defer s.scriptStateMu.Unlock()
	if s.scriptState != nil {
		return s.scriptState, nil
	}
	dbPath := ":memory:"
	if s.Data != nil && s.Data.Schedules != nil && strings.TrimSpace(s.Data.Schedules.DirPath()) != "" {
		dbPath = filepath.Join(s.Data.Schedules.DirPath(), "scriptcheck_state.db")
	}
	st, err := scriptcheck.OpenStateStore(dbPath)
	if err != nil {
		return nil, err
	}
	s.scriptState = st
	s.ownsScriptState = true
	return st, nil
}

func (s *Server) deleteScheduleScriptState(scheduleID string) {
	if strings.TrimSpace(scheduleID) == "" {
		return
	}
	if st, err := s.scriptCheckStateStore(); err == nil && st != nil {
		_ = st.DeleteScheduleState(scheduleID)
	}
}

func (s *Server) handleTestScheduleScript(
	ctx context.Context,
	scheduleID, title, kind, rawScript string,
	timeoutMs int,
	mountedProjects []string,
) (*Result, any, error) {
	scriptSrc := strings.TrimSpace(rawScript)
	meta := scriptcheck.TaskMeta{
		ID:    strings.TrimSpace(scheduleID),
		Title: strings.TrimSpace(title),
		Kind:  strings.TrimSpace(kind),
	}
	if meta.ID != "" && s.Data != nil && s.Data.Schedules != nil {
		if sc, ok := s.Data.Schedules.Get(meta.ID); ok {
			if scriptSrc == "" {
				scriptSrc = sc.CheckScript
			}
			if meta.Title == "" {
				meta.Title = sc.Title
			}
			if meta.Kind == "" {
				meta.Kind = string(sc.Kind)
			}
			if timeoutMs <= 0 {
				timeoutMs = sc.ScriptTimeoutMs
			}
			if len(mountedProjects) == 0 {
				mountedProjects = sc.MountedProjects
			}
			meta.LastCheckAt = sc.LastCheckAt
			meta.CheckCount = sc.CheckCount
			meta.WakeCount = sc.WakeCount
		}
	}
	if scriptSrc == "" {
		return fail("check_script source (or an existing check_script schedule id) is required for test_script")
	}
	if meta.Title == "" {
		meta.Title = "Dry-Run Check"
	}

	approved, guardErr := s.guardAndConfirmCheckScript(
		ctx,
		fmt.Sprintf("Dry-Run Check Script %q?", meta.Title),
		"Run Dry-Run",
		meta.Title,
		scriptSrc,
		timeoutMs,
		true,
	)
	if guardErr != "" {
		return fail("%s", guardErr)
	}
	if !approved {
		return textResult("rejected by user", map[string]any{"rejected": true})
	}

	st, err := s.scriptCheckStateStore()
	if err != nil {
		return fail("open check script state store: %v", err)
	}
	inv := s.invocation(ctx)
	wsRoot := strings.TrimSpace(inv.WorkDir)
	if wsRoot == "" && s.memStore != nil {
		wsRoot = s.memStore.Root()
	}

	var webSearchFn func(context.Context, string) (any, error)
	var webFetchFn func(context.Context, string) (string, error)
	if apiKey := s.resolveWebAPIKey(); apiKey != "" {
		webSearchFn = func(c context.Context, q string) (any, error) {
			res, _, _ := s.runWebSearch(c, apiKey, webSearchIn{Query: q, Count: 5}, q)
			if res != nil && res.IsError {
				return nil, fmt.Errorf("%s", extractCallToolResultText(res))
			}
			return extractCallToolResultText(res), nil
		}
		if s.webBaseURL != "" {
			webFetchFn = func(c context.Context, u string) (string, error) {
				res, _, _ := s.runWebFetch(c, apiKey, u)
				if res != nil && res.IsError {
					return "", fmt.Errorf("%s", extractCallToolResultText(res))
				}
				return extractCallToolResultText(res), nil
			}
		}
	}

	exec := scriptcheck.NewExecutor(st)
	res, runErr := exec.Run(ctx, scriptcheck.RunRequest{
		ScheduleID: meta.ID,
		Script:     scriptSrc,
		Timeout:    time.Duration(apps.NormalizeScriptTimeoutMs(timeoutMs)) * time.Millisecond,
		DryRun:     true,
		Task:       meta,
		Tools: scriptcheck.BuildHostTools(scriptcheck.HostToolsConfig{
			Data:            s.Data,
			Memory:          s.memStore,
			WorkspaceRoot:   wsRoot,
			MountedProjects: mountedProjects,
			WebFetch:        webFetchFn,
			WebSearch:       webSearchFn,
			HTTPClient:      s.webClient,
		}),
	})
	if runErr != nil {
		return fail("test_script failed: %v", runErr)
	}

	payload := map[string]any{
		"dry_run":        true,
		"wake":           res.Wake,
		"prompt":         res.Prompt,
		"tier":           res.Tier,
		"complete_watch": res.CompleteWatch,
		"tool_calls":     res.ToolCalls,
		"duration_ms":    res.Duration.Milliseconds(),
		"state_updated":  res.StateDiff.Updated,
		"state_deleted":  res.StateDiff.Deleted,
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Dry-run complete (%dms, %d tool calls, state NOT persisted): wake=%v", res.Duration.Milliseconds(), res.ToolCalls, res.Wake)
	if res.Wake {
		fmt.Fprintf(&sb, " (tier=%s, completeWatch=%v)\nPrompt preview:\n%s", res.Tier, res.CompleteWatch, res.Prompt)
	}
	if res.StateDiff.HasChanges() {
		diffBytes, _ := json.Marshal(res.StateDiff)
		fmt.Fprintf(&sb, "\nProposed state diff (uncommitted): %s", string(diffBytes))
	}
	return textResult(sb.String(), payload)
}

func extractCallToolResultText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}
