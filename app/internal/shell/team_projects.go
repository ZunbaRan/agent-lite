package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// Team Projects in the desktop app.
//
// The Shell's control.TeamDevice owns the workspace's project.Team (see
// teamCore). This file connects it to the app's own state (sessions, the
// business slot store, personal todos, the Inbox) and renders what the
// Projects views add for a connected team server. With no server connected
// every function here answers "local" and the views render as before.

// teamProjState is the per-Shell Team Project state. The first block is
// guarded by mu (the syncer's goroutines touch it); the rest belongs to the
// UI thread.
type teamProjState struct {
	mu        sync.Mutex
	available []project.Info // joinable Team Projects without a replica here
	availAt   time.Time
	availBusy bool
	biz       map[string]teamBizEntry
	mounted   map[string]bool // projects a local session mounts (snapshot)

	collab map[string]*collabData // shared items per project (guarded by mu)
	cu     collabUI

	membersOpen string // project whose member manager is open
	pickRole    string // role given to the next member added
	users       []control.ServerUser
	usersAt     time.Time
	usersBusy   bool
}

type teamBizEntry struct {
	mtime int64
	size  int64
	data  *bizProjectData
}

var (
	teamAttachMu  sync.Mutex // serializes the first AttachWorkspace of a Shell
	teamProjExtMu sync.Mutex
	teamProjExt   = map[*Shell]*teamProjState{}
)

func teamProj(s *Shell) *teamProjState {
	teamProjExtMu.Lock()
	defer teamProjExtMu.Unlock()
	st, ok := teamProjExt[s]
	if !ok {
		st = &teamProjState{biz: map[string]teamBizEntry{}, mounted: map[string]bool{}, collab: map[string]*collabData{}, pickRole: string(project.RoleEditor)}
		teamProjExt[s] = st
	}
	return st
}

// teamProjects returns the workspace's Team Project registry, or nil when the
// Shell has no memory workspace.
func (s *Shell) teamProjects() *project.Team {
	if s == nil || s.mem == nil {
		return nil
	}
	// A Shell with no data directory of its own (some tests) must not fall
	// back on the user's real one and attach to whatever server that names.
	s.team.mu.Lock()
	explicit := strings.TrimSpace(s.team.dataDir) != ""
	s.team.mu.Unlock()
	if !explicit && (s.dir == nil || s.dir.Path() == "") {
		return nil
	}
	// The UI thread and a control-socket goroutine may both come here first.
	teamAttachMu.Lock()
	defer teamAttachMu.Unlock()
	dev, _ := s.teamCore()
	if t := dev.Projects(); t != nil && t.Memory() == s.mem {
		return t
	}
	// First use (or a new workspace): attach it. A device that is already
	// connected to a server starts its link here.
	dev.AttachHooks(s.deviceHooks())
	return dev.AttachWorkspace(s.mem, s.teamProjectHooks())
}

// teamConnected reports whether a team server is connected.
func (s *Shell) teamConnected() bool {
	t := s.teamProjects()
	return t != nil && t.Connected()
}

// teamServerName is the connected server's display name.
func (s *Shell) teamServerName() string {
	t := s.teamProjects()
	if t == nil {
		return ""
	}
	c := t.Conn()
	if name := strings.TrimSpace(c.ServerName); name != "" {
		return name
	}
	return c.URL
}

// projectStore returns the store new code talks to: Remote while a server is
// connected, the local store otherwise.
func (s *Shell) projectStore() project.Store {
	if t := s.teamProjects(); t != nil {
		return t.All()
	}
	return s.ProjectRegistry().Local()
}

// isTeamProject reports whether id names a Team Project replica.
func (s *Shell) isTeamProject(id string) bool {
	if s == nil || s.mem == nil || !project.TeamProjectID(id) {
		return false
	}
	_, err := os.Stat(filepath.Join(s.mem.Root(), "projects", id, "_meta", "replica.json"))
	return err == nil
}

func teamCtx(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// teamErrText turns an error of a team action into one line for the user.
func (s *Shell) teamErrText(err error) string {
	var ce *project.ConflictError
	if note, ok := s.proposedNotice(err); ok {
		return note
	}
	switch {
	case err == nil:
		return ""
	case errors.As(err, &ce):
		who := ce.CurrentBy
		if who == "" {
			who = s.tr("其他成员", "another member")
		}
		return fmt.Sprintf(s.tr("%s 已被 %s 修改，请刷新后重试", "%s was changed by %s; refresh and retry"), ce.Path, who)
	case errors.Is(err, project.ErrVault):
		return s.tr("保密项目的内容不能发布或分享到团队服务器", "Content of a vault project cannot be published or shared")
	case errors.Is(err, project.ErrOffline), errors.Is(err, project.ErrLocalOnly):
		return s.tr("团队服务器不可达，此操作需要联网", "The team server is unreachable; this needs a connection")
	case errors.Is(err, project.ErrForbidden):
		return s.tr("你的角色无权执行此操作", "Your role does not allow this")
	}
	return err.Error()
}

// ---------- Hooks: the syncer talking back to the app ----------

func todoToProject(td apps.Todo) project.Todo {
	return project.Todo{
		ID: td.ID, Title: td.Title, StartAt: td.StartAt, Due: td.Due, DueTime: td.DueTime,
		Done: td.Done, DoneAt: td.DoneAt, Progress: td.Progress, Priority: td.Priority,
		ProjectID: td.ProjectID, Created: td.Created,
	}
}

func todoFromProject(td project.Todo) apps.Todo {
	return apps.Todo{
		ID: td.ID, Title: td.Title, StartAt: td.StartAt, Due: td.Due, DueTime: td.DueTime,
		Done: td.Done, DoneAt: td.DoneAt, Progress: td.Progress, Priority: td.Priority,
		ProjectID: td.ProjectID, Created: td.Created,
	}
}

// shellLocalProjectHooks wires local project structured stores (Todos, Biz, Me)
// uniformly for both ProjectRegistry() and teamProjectHooks().
func (s *Shell) shellLocalProjectHooks() project.LocalHooks {
	localTodosPath := func(projectID string) string {
		if s == nil || s.mem == nil {
			return ""
		}
		slug := memory.SanitizeSlug(projectID)
		if slug == "" {
			return ""
		}
		return filepath.Join(s.mem.Root(), "projects", slug, "_meta", "todos.json")
	}
	return project.LocalHooks{
		Me: s.shellLocalMember,
		BizScope: func(projectID string) string {
			if s == nil || s.dir == nil {
				return ""
			}
			_, scopes, _, _ := s.bizLoadMetaMaps()
			return scopes[projectID]
		},
		Biz: func(projectID string) (project.BizData, error) {
			st := bizExt(s)
			st.mu.Lock()
			defer st.mu.Unlock()
			s.bizLoadLocked(st)
			data := st.disk.Projects[bizNormalizeSlug(projectID)]
			if data == nil {
				return nil, nil
			}
			return json.Marshal(data)
		},
		Todos: func(projectID string) ([]project.Todo, error) {
			if s != nil && s.data != nil && s.data.Todos != nil {
				var out []project.Todo
				for _, td := range s.data.Todos.List(apps.FilterAll) {
					if td.ProjectID == projectID {
						out = append(out, todoToProject(td))
					}
				}
				return out, nil
			}
			p := localTodosPath(projectID)
			if p == "" {
				return []project.Todo{}, nil
			}
			raw, err := os.ReadFile(p)
			if errors.Is(err, os.ErrNotExist) {
				return []project.Todo{}, nil
			}
			if err != nil {
				return nil, err
			}
			return project.ParseTodos(raw)
		},
		ApplyTodoOp: func(projectID string, op project.TodoOp) (project.Todo, error) {
			if s != nil && s.data != nil && s.data.Todos != nil {
				switch op.Op {
				case project.TodoAdd:
					if op.Todo == nil || strings.TrimSpace(op.Todo.Title) == "" {
						return project.Todo{}, project.ErrInvalid
					}
					added, _, err := s.data.Todos.Add(apps.NewTodo{Title: strings.TrimSpace(op.Todo.Title)})
					if err != nil || len(added) == 0 {
						return project.Todo{}, err
					}
					td := added[0]
					prog := op.Todo.Progress
					td, _ = s.data.Todos.SetScheduleMeta(td.ID, op.Todo.StartAt, op.Todo.Due, projectID, op.Todo.Priority, &prog)
					if op.Todo.Done {
						doneList, _, _ := s.data.Todos.SetDone([]string{td.ID}, true)
						if len(doneList) > 0 {
							td = doneList[0]
						}
					}
					return todoToProject(td), nil
				case project.TodoDone, project.TodoReopen:
					updated, _, err := s.data.Todos.SetDone([]string{op.ID}, op.Op == project.TodoDone)
					if err != nil {
						return project.Todo{}, err
					}
					if len(updated) == 0 {
						return project.Todo{}, project.ErrNotFound
					}
					return todoToProject(updated[0]), nil
				case project.TodoUpdate:
					if op.Todo == nil {
						return project.Todo{}, project.ErrInvalid
					}
					if title := strings.TrimSpace(op.Todo.Title); title != "" {
						_, _, _ = s.data.Todos.Update([]string{op.ID}, apps.Update{Title: &title})
					}
					prog := op.Todo.Progress
					td, err := s.data.Todos.SetScheduleMeta(op.ID, op.Todo.StartAt, op.Todo.Due, projectID, op.Todo.Priority, &prog)
					if err != nil {
						return project.Todo{}, err
					}
					return todoToProject(td), nil
				case project.TodoDelete:
					_, _, err := s.data.Todos.Delete([]string{op.ID})
					return project.Todo{ID: op.ID}, err
				}
			}
			p := localTodosPath(projectID)
			if p == "" {
				return project.Todo{}, project.ErrLocalOnly
			}
			raw, err := os.ReadFile(p)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return project.Todo{}, err
			}
			cur, err := project.ParseTodos(raw)
			if err != nil {
				return project.Todo{}, err
			}
			by := "@" + strings.TrimPrefix(s.shellLocalMember().Handle, "@")
			next, touched, err := project.ApplyTodoOpTo(cur, op, projectID, by, time.Now())
			if err != nil {
				return project.Todo{}, err
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return project.Todo{}, err
			}
			enc, err := json.MarshalIndent(next, "", "  ")
			if err != nil {
				return project.Todo{}, err
			}
			if err := os.WriteFile(p, enc, 0o600); err != nil {
				return project.Todo{}, err
			}
			return touched, nil
		},
	}
}

// teamProjectHooks is what the Shell gives its project.Team. The hooks run on
// the syncer's goroutines, some while it holds its lock: none of them may
// wait for the UI thread. UI state is changed through onMain, which queues.
func (s *Shell) teamProjectHooks() project.TeamHooks {
	return project.TeamHooks{
		LocalHooks: s.shellLocalProjectHooks(),
		Mounted: func(projectID string) bool {
			st := teamProj(s)
			st.mu.Lock()
			defer st.mu.Unlock()
			return st.mounted[projectID]
		},
		Rekeyed: func(oldID, newID string) {
			s.teamRekeyStores(oldID, newID)
			s.onMain(func() { s.teamRekeyUI(oldID, newID) })
		},
		Removed: func(projectID string) {
			s.onMain(func() {
				rt := lanCollab(s)
				s.dropTaskRelays(projectID)
				if v := rt.sessionPanel; v != nil && v.pid == projectID {
					rt.sessionPanel = nil
				}
				rt.mu.Lock()
				delete(rt.roomCaches, projectID)
				rt.mu.Unlock()
				s.UnmountProjectFromAllSessions(projectID)
				if s.console.activeProjectID == projectID {
					s.console.activeProjectID = ""
				}
			})
		},
		SessionChanged: func(id string) {
			s.onMainNoInv(func() {
				if v := lanCollab(s).sessionPanel; v != nil && v.pid == id && !s.quitting {
					v.dirty = true
					if !v.fetching && !v.busy {
						v.refreshView()
					}
				}
			})
		},
		Changed: func(id string) {
			s.markProjectRoomStale(id)
			s.collabStale(id)
			s.workStale(id)
			s.KickLoopProposalSync(id)
			st := teamProj(s)
			st.mu.Lock()
			st.availAt = time.Time{}
			st.mu.Unlock()
			// No full rebuild while a turn streams; the turn's end redraws.
			s.onMainNoInv(func() {
				v := lanCollab(s).sessionPanel
				if v != nil && v.pid == id {
					v.dirty = true
					if s.chat.running {
						v.refreshView()
					}
				}
				if !s.chat.running {
					s.invalidate()
				}
			})
		},
		Notice: func(projectID, text string) {
			if s.data != nil && s.data.Inbox != nil {
				_, _ = s.data.Inbox.Add(apps.NewInboxItem{
					Kind: "team-project", Title: s.tr("团队项目同步提示", "Team project sync"), Body: text,
					Source: "team-server", ProjectID: projectID,
				})
			}
			s.onMain(func() { s.toast(text) })
		},
	}
}

// teamRekeyStores moves what the app keeps on disk per project from the ID a
// local project had to the ID the server gave it. The business slot data and
// the project's todos were uploaded with the publish and live on the server
// now, so they are dropped here rather than moved. Safe to repeat.
func (s *Shell) teamRekeyStores(oldID, newID string) {
	st := bizExt(s)
	st.mu.Lock()
	s.bizLoadLocked(st)
	changed := false
	if _, ok := st.disk.Projects[oldID]; ok {
		delete(st.disk.Projects, oldID)
		changed = true
	}
	if _, ok := st.disk.ProjectScopes[oldID]; ok {
		delete(st.disk.ProjectScopes, oldID)
		changed = true
	}
	if _, ok := st.disk.ProjectMembers[oldID]; ok {
		delete(st.disk.ProjectMembers, oldID)
		changed = true
	}
	if v, ok := st.disk.ProjectDomainOverride[oldID]; ok {
		delete(st.disk.ProjectDomainOverride, oldID)
		st.disk.ProjectDomainOverride[newID] = v
		changed = true
	}
	if changed {
		_ = s.bizSaveLocked(st)
	}
	st.mu.Unlock()

	if s.data != nil && s.data.Todos != nil {
		var ids []string
		for _, td := range s.data.Todos.List(apps.FilterAll) {
			if td.ProjectID == oldID {
				ids = append(ids, td.ID)
			}
		}
		if len(ids) > 0 {
			_, _, _ = s.data.Todos.Delete(ids)
		}
	}
	s.rekeyLoopsProject(oldID, newID)
}

// teamRekeyUI moves the UI thread's references to a published project:
// sessions, the open project view, the per-view maps. Safe to repeat.
func (s *Shell) teamRekeyUI(oldID, newID string) {
	changed := false
	for i := range s.sess.records {
		rec := &s.sess.records[i]
		if rec.Project == oldID {
			rec.Project, changed = newID, true
		}
		if rec.AnchorProject == oldID {
			rec.AnchorProject, changed = newID, true
		}
		for j, p := range rec.MountedProjects {
			if p == oldID {
				rec.MountedProjects[j], changed = newID, true
			}
		}
	}
	if changed {
		s.saveSessions()
	}
	ve := viewsExt(s)
	delete(ve.projectScopes, oldID)
	delete(ve.projectMembers, oldID)
	if v, ok := ve.projectDomainOverride[oldID]; ok {
		delete(ve.projectDomainOverride, oldID)
		ve.projectDomainOverride[newID] = v
	}
	if s.console.activeProjectID == oldID {
		s.console.activeProjectID = newID
	}
	s.MigrateClaudeProjectOnPublish(oldID, newID)
	s.teamSnapshotMounts()
}

// teamSnapshotMounts records which projects local sessions mount, for the
// syncer (which must not read session records from its own goroutine). Call
// it on the UI thread.
func (s *Shell) teamSnapshotMounts() {
	snap := map[string]bool{}
	for i := range s.sess.records {
		rec := &s.sess.records[i]
		if rec.Project != "" {
			snap[rec.Project] = true
		}
		if rec.AnchorProject != "" {
			snap[rec.AnchorProject] = true
		}
		for _, p := range rec.MountedProjects {
			snap[p] = true
		}
	}
	st := teamProj(s)
	st.mu.Lock()
	st.mounted = snap
	st.mu.Unlock()
}

// teamProjectMounted tells the syncer that a session just mounted a project:
// a Team Project is then hydrated in full, in the background.
func (s *Shell) teamProjectMounted(projectID string) {
	s.teamSnapshotMounts()
	if !s.isTeamProject(projectID) {
		return
	}
	t := s.teamProjects()
	if t == nil || !t.AnyConnected() {
		return
	}
	go func() {
		ctx, cancel := teamCtx(5 * time.Minute)
		defer cancel()
		_ = t.Sync(ctx, projectID)
	}()
}

// SyncTeamProjects pushes what local threads wrote into Team Project
// replicas and pulls what changed on the server. It is called at the end of
// a turn; with no server connected it does nothing.
func (s *Shell) SyncTeamProjects() {
	s.team.mu.Lock()
	dev := s.team.dev
	s.team.mu.Unlock()
	if dev == nil {
		return // the team side was never used: nothing to sync
	}
	t := dev.Projects()
	if t == nil || !t.AnyConnected() {
		return
	}
	go func() {
		ctx, cancel := teamCtx(5 * time.Minute)
		defer cancel()
		_ = t.SyncAll(ctx)
	}()
}

// ---------- Business slot data and todos of a Team Project ----------

// bizTeamData returns the business slot data of a Team Project, read from the
// replica's biz.json. nil means slug is not a Team Project.
func (s *Shell) bizTeamData(slug string) *bizProjectData {
	if !s.isTeamProject(slug) {
		return nil
	}
	p := filepath.Join(s.mem.Root(), "projects", slug, "biz.json")
	st := teamProj(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	var mtime, size int64
	if fi, err := os.Stat(p); err == nil {
		mtime, size = fi.ModTime().UnixNano(), fi.Size()
	}
	if e, ok := st.biz[slug]; ok && e.data != nil && e.mtime == mtime && e.size == size {
		return e.data
	}
	data := &bizProjectData{}
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, data)
	}
	// The indicators start as the app's defaults; the server stores one once
	// somebody enters a value, and the rest keep their default row.
	defaults := s.bizDefaultGrowthKPIs()
	for _, d := range defaults {
		if !slices.ContainsFunc(data.GrowthKPIs, func(k bizKPIItem) bool { return k.ID == d.ID }) {
			data.GrowthKPIs = append(data.GrowthKPIs, d)
		}
	}
	slices.SortStableFunc(data.GrowthKPIs, func(a, b bizKPIItem) int {
		ia := slices.IndexFunc(defaults, func(d bizKPIItem) bool { return d.ID == a.ID })
		ib := slices.IndexFunc(defaults, func(d bizKPIItem) bool { return d.ID == b.ID })
		if ia < 0 {
			ia = len(defaults)
		}
		if ib < 0 {
			ib = len(defaults)
		}
		return ia - ib
	})
	data.Seeded = true
	st.biz[slug] = teamBizEntry{mtime: mtime, size: size, data: data}
	return data
}

// bizTeamOp sends one business operation of a Team Project to the server.
// handled is false for a local project, whose caller then changes
// console_biz.json as before. ok reports whether the server applied it.
func (s *Shell) bizTeamOp(slug, op, id, ifStatus string, args project.BizArgs) (handled, ok bool) {
	if !s.isTeamProject(slug) {
		return false, false
	}
	ctx, cancel := teamCtx(15 * time.Second)
	defer cancel()
	_, err := s.projectStore().ApplyBizOp(ctx, slug, project.NewBizOp(op, id, ifStatus, args))
	if err != nil {
		s.viewsSetNotice(s.teamErrText(err))
		return true, false
	}
	s.invalidate()
	return true, true
}

// bizTeamStatus returns the status the device currently shows for an item of
// a Team Project. A cycle is sent with it, so that two members cycling the
// same item do not both advance it.
func (s *Shell) bizTeamStatus(slug, kind, id string) string {
	data := s.bizTeamData(slug)
	if data == nil {
		return ""
	}
	switch kind {
	case "pr":
		for _, it := range data.DevPRs {
			if it.ID == id {
				return it.Status
			}
		}
	case "ms":
		for _, it := range data.Milestones {
			if it.ID == id {
				return it.Status
			}
		}
	case "dl":
		for _, it := range data.Deliverables {
			if it.ID == id {
				return it.Status
			}
		}
	case "cnt":
		for _, it := range data.ContentRows {
			if it.ID == id {
				return it.Status
			}
		}
	}
	return ""
}

// projectTodos returns the todos shown in a project's panels: the shared
// todos.json of a Team Project, or the personal todos tagged with a local one.
func (s *Shell) projectTodos(p memory.ProjectMeta) []apps.Todo {
	var out []apps.Todo
	if s.isTeamProject(p.ID) {
		list, err := s.projectStore().Todos(context.Background(), p.ID)
		if err != nil {
			return nil
		}
		for _, td := range list {
			out = append(out, todoFromProject(td))
		}
		return out
	}
	if s.data != nil && s.data.Todos != nil {
		for _, td := range s.data.Todos.List(apps.FilterAll) {
			if td.ProjectID == p.ID {
				out = append(out, td)
			}
		}
	}
	return out
}

func (s *Shell) teamTodoOp(projectID string, op project.TodoOp) bool {
	ctx, cancel := teamCtx(15 * time.Second)
	defer cancel()
	if _, err := s.projectStore().ApplyTodoOp(ctx, projectID, op); err != nil {
		s.viewsSetNotice(s.teamErrText(err))
		return false
	}
	return true
}

// projectTodoAdd adds a todo to a project.
func (s *Shell) projectTodoAdd(p memory.ProjectMeta, title string) {
	title = strings.TrimSpace(title)
	if title == "" {
		return
	}
	if s.isTeamProject(p.ID) {
		s.teamTodoOp(p.ID, project.NewTodoOp(project.TodoAdd, "", &project.Todo{Title: title}))
		return
	}
	if s.data == nil || s.data.Todos == nil {
		return
	}
	added, _, err := s.data.Todos.Add(apps.NewTodo{Title: title})
	if err == nil && len(added) > 0 {
		zero := 0
		_, _ = s.data.Todos.SetScheduleMeta(added[0].ID, nil, nil, p.ID, "", &zero)
	}
}

// projectTodoSet sets a project todo's progress and done state.
func (s *Shell) projectTodoSet(p memory.ProjectMeta, td apps.Todo, progress int, done bool) {
	if s.isTeamProject(p.ID) {
		if progress != td.Progress {
			next := todoToProject(td)
			next.Progress = progress
			if !s.teamTodoOp(p.ID, project.NewTodoOp(project.TodoUpdate, td.ID, &next)) {
				return
			}
		}
		if done != td.Done {
			op := project.TodoReopen
			if done {
				op = project.TodoDone
			}
			s.teamTodoOp(p.ID, project.NewTodoOp(op, td.ID, nil))
		}
		s.invalidate()
		return
	}
	if s.data == nil || s.data.Todos == nil {
		return
	}
	if progress != td.Progress {
		_, _ = s.data.Todos.SetScheduleMeta(td.ID, nil, nil, p.ID, "", &progress)
	}
	if done != td.Done {
		_, _, _ = s.data.Todos.SetDone([]string{td.ID}, done)
	}
	s.invalidate()
}

// ---------- Members ----------

func (s *Shell) roleLabel(r project.Role) string {
	switch r {
	case project.RoleOwner:
		return s.tr("所有者", "Owner")
	case project.RoleEditor:
		return s.tr("编辑者", "Editor")
	}
	return s.tr("查看者", "Viewer")
}

// teamProjectInfo returns a Team Project's Info from the replica (no network).
func (s *Shell) teamProjectInfo(id string) (project.Info, bool) {
	if !s.isTeamProject(id) {
		return project.Info{}, false
	}
	inf, err := s.projectStore().Info(context.Background(), id)
	if err != nil {
		return project.Info{}, false
	}
	if inf.MyRole == "" && inf.Origin != nil {
		inf.MyRole, _ = project.ParseRole(inf.Origin.Role)
	}
	return inf, true
}

func memberName(m project.Member) string {
	if n := strings.TrimSpace(m.DisplayName); n != "" {
		return n
	}
	return m.Handle
}

// projectMembersFor returns the names shown in a project's avatar stack: the
// real members of a Team Project, or what the local project kept so far.
func (s *Shell) projectMembersFor(p memory.ProjectMeta) []string {
	if inf, ok := s.teamProjectInfo(p.ID); ok && len(inf.Members) > 0 {
		out := make([]string, 0, len(inf.Members))
		for _, m := range inf.Members {
			out = append(out, memberName(m))
		}
		return out
	}
	return viewsExt(s).membersFor(p)
}

// ---------- Projects list: joinable Team Projects ----------

// teamAvailable returns the Team Projects that can be joined, from a cache
// that is refreshed in the background.
func (s *Shell) teamAvailable() []project.Info {
	t := s.teamProjects()
	if t == nil || !t.Connected() {
		return nil
	}
	st := teamProj(s)
	st.mu.Lock()
	list := slices.Clone(st.available)
	stale := !st.availBusy && time.Since(st.availAt) > 30*time.Second
	if stale {
		st.availBusy = true
	}
	st.mu.Unlock()
	if stale {
		load := func() {
			ctx, cancel := teamCtx(10 * time.Second)
			defer cancel()
			got, err := t.Available(ctx)
			st.mu.Lock()
			st.availBusy, st.availAt = false, time.Now()
			if err == nil {
				st.available = got
			}
			st.mu.Unlock()
			if err == nil {
				s.onMain(func() {})
			}
		}
		if s.team.inline {
			load()
			st.mu.Lock()
			list = slices.Clone(st.available)
			st.mu.Unlock()
		} else {
			go load()
		}
	}
	// A project joined a moment ago leaves the list at once.
	return slices.DeleteFunc(list, func(inf project.Info) bool { return s.isTeamProject(inf.ID) })
}

// teamJoinableSection renders "可加入的团队项目" in the Projects view.
func (s *Shell) teamJoinableSection() {
	list := s.teamAvailable()
	if len(list) == 0 {
		return
	}
	s.consoleCard("c-proj-joinable", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(s.tr("可加入的团队项目", "Team Projects You Can Join")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(fmt.Sprint(len(list))).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			ui.Spacer()
			ui.Text(s.teamServerName()).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
		})
		for _, inf := range list {
			inf := inf
			ui.Row().Key("pj-row-"+inf.ID).Style(
				style.Padding(8, 12), style.Radius(10), style.Gap(10), style.Align(style.Center),
				style.Background(theme.Paper2),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(inf.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					ui.Text(fmt.Sprintf(s.tr("%d 位成员 · 你是%s", "%d members · you are %s"), len(inf.Members), s.roleLabel(inf.MyRole))).
						Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				s.consolePrimaryBtn("pj-join-"+inf.ID, s.tr("加入", "Join"), func() { s.teamJoinProject(inf.ID) }).
					Label(s.tr("加入 ", "Join ") + inf.Title)
			})
		}
	})
}

// teamJoinProject creates the replica of a Team Project and opens it.
func (s *Shell) teamJoinProject(id string) {
	t := s.teamProjects()
	if t == nil {
		return
	}
	ctx, cancel := teamCtx(2 * time.Minute)
	defer cancel()
	inf, err := t.Join(ctx, id)
	if err != nil {
		s.viewsSetNotice(s.tr("加入失败：", "Join failed: ") + s.teamErrText(err))
		return
	}
	s.console.activeProjectID = inf.ID
	s.console.projectDetailTab = ""
	s.consoleSwitchView(cViewProjectDetail)
	s.viewsSetNotice(s.tr("已加入团队项目：", "Joined team project: ") + inf.Title)
}

// teamCreateShared creates a Team Project on the server when the creation
// form asks for it. created is false when the form should create a local
// project as before.
func (s *Shell) teamCreateShared(scope, title, kind, desc string) (meta memory.ProjectMeta, created bool, err error) {
	t := s.teamProjects()
	if (scope != "team" && scope != "shared") || t == nil {
		return memory.ProjectMeta{}, false, nil
	}
	if !t.Connected() {
		if scope == "team" { // the connection went away while the form was open
			return memory.ProjectMeta{}, true, project.ErrOffline
		}
		return memory.ProjectMeta{}, false, nil
	}
	ctx, cancel := teamCtx(time.Minute)
	defer cancel()
	inf, err := t.CreateShared(ctx, project.CreateInput{Title: title, Kind: kind, Description: desc})
	if err != nil {
		return memory.ProjectMeta{}, true, err
	}
	return inf.ProjectMeta, true, nil
}

// ---------- Project detail: the meta strip ----------

// teamPublishProject publishes a local project and follows it to its new ID.
func (s *Shell) teamPublishProject(p memory.ProjectMeta) {
	t := s.teamProjects()
	if t == nil {
		return
	}
	ctx, cancel := teamCtx(5 * time.Minute)
	defer cancel()
	inf, err := t.Publish(ctx, p.ID)
	if err != nil {
		s.viewsSetNotice(s.tr("发布失败：", "Publish failed: ") + s.teamErrText(err))
		return
	}
	s.teamRekeyUI(p.ID, inf.ID)
	s.console.activeProjectID = inf.ID
	s.viewsSetNotice(fmt.Sprintf(s.tr("已发布到 %s：%s", "Published to %s: %s"), s.teamServerName(), inf.Title))
}

// teamMetaControls renders what the meta strip adds while a server is
// connected: the publish button of a local project, or the role, sync state,
// offline switch and member manager button of a Team Project.
func (s *Shell) teamMetaControls(p memory.ProjectMeta, scope string) {
	st := teamProj(s)
	if inf, ok := s.teamProjectInfo(p.ID); ok {
		s.consolePill(s.tr("你是", "You: ")+s.roleLabel(inf.MyRole), theme.SurfaceContainer, theme.Ink2)
		if o := inf.Origin; o != nil {
			line := s.tr("同步于 ", "Synced ") + o.SyncedAt.Local().Format("01-02 15:04")
			if o.SyncedAt.IsZero() {
				line = s.tr("尚未同步", "Not synced yet")
			}
			if o.Pinned {
				line = s.tr("离线可读 · ", "Available offline · ") + line
			}
			if inf.Stale {
				line += s.tr(" · 服务器不可达", " · server unreachable")
			}
			ui.Text(line).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			pinLabel := s.tr("保留离线副本", "Keep for Offline")
			if o.Pinned {
				pinLabel = s.tr("已保留离线副本 ✓", "Kept for Offline ✓")
			}
			pinned := o.Pinned
			s.consoleQuietBtn("pd-pin-btn", pinLabel, func() {
				t := s.teamProjects()
				if t == nil {
					return
				}
				ctx, cancel := teamCtx(5 * time.Minute)
				defer cancel()
				if _, err := t.Pin(ctx, p.ID, !pinned); err != nil {
					s.viewsSetNotice(s.teamErrText(err))
					return
				}
				s.invalidate()
			})
		}
		if inf.MyRole.CanManage() && s.teamConnected() {
			s.consoleQuietBtn("pd-members-btn", s.tr("成员与角色…", "Members & Roles…"), func() {
				if st.membersOpen == p.ID {
					st.membersOpen = ""
				} else {
					st.membersOpen = p.ID
					st.mu.Lock()
					st.usersAt = time.Time{} // the loader goroutine writes it too
					st.mu.Unlock()
				}
				s.invalidate()
			})
		}
		return
	}
	// Local projects are permanently fixed on the Local Runner and never convert to Cloud.
}

// teamUsers returns the server's user directory for the member picker, from a
// cache refreshed in the background.
func (s *Shell) teamUsers() []control.ServerUser {
	st := teamProj(s)
	st.mu.Lock()
	list := slices.Clone(st.users)
	stale := !st.usersBusy && time.Since(st.usersAt) > 30*time.Second
	if stale {
		st.usersBusy = true
	}
	st.mu.Unlock()
	if stale {
		dev, _ := s.teamCore()
		load := func() {
			ctx, cancel := teamCtx(10 * time.Second)
			defer cancel()
			got, err := dev.ServerListUsers(ctx)
			st.mu.Lock()
			st.usersBusy, st.usersAt = false, time.Now()
			if err == nil {
				st.users = got
			}
			st.mu.Unlock()
			if err == nil {
				s.onMain(func() {})
			}
		}
		if s.team.inline {
			load()
			st.mu.Lock()
			list = slices.Clone(st.users)
			st.mu.Unlock()
		} else {
			go load()
		}
	}
	return list
}

func (s *Shell) teamSetMember(projectID, user string, role project.Role) {
	t := s.teamProjects()
	if t == nil {
		return
	}
	ctx, cancel := teamCtx(15 * time.Second)
	defer cancel()
	if _, err := t.SetMember(ctx, projectID, user, role); err != nil {
		s.viewsSetNotice(s.teamErrText(err))
		return
	}
	s.invalidate()
}

// teamMemberManager renders the owner's member and role manager of a Team
// Project: every member with a role selector, then the server's users who
// are not members yet.
func (s *Shell) teamMemberManager(p memory.ProjectMeta) {
	st := teamProj(s)
	inf, ok := s.teamProjectInfo(p.ID)
	if !ok || st.membersOpen != p.ID || !inf.MyRole.CanManage() {
		return
	}
	lk := curLook()
	roles := []project.Role{project.RoleOwner, project.RoleEditor, project.RoleViewer}
	roleChip := func(key string, r project.Role, active bool, onClick func()) {
		bg, fg := theme.Paper2, theme.Ink2
		if active {
			bg, fg = lk.Accent.Container, lk.Accent.OnContainer
		}
		ui.Box().Key(key).Style(
			style.Padding(3, 9), style.Radius(8), style.Background(bg), style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.roleLabel(r)).Children(func() {
			ui.Text(s.roleLabel(r)).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg))
		}).OnClick(onClick)
	}

	ui.Column().Key("pd-members-panel").Style(style.Gap(8), style.Padding(8, 0, 0, 0)).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("成员与角色（%d）", "Members & Roles (%d)"), len(inf.Members))).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		isMember := map[string]bool{}
		for _, m := range inf.Members {
			m := m
			isMember[m.UID] = true
			ui.Row().Key("pm-row-"+m.UID).Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(memberName(m)).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					sub := "@" + m.Handle
					if m.Online {
						sub += s.tr(" · 在线", " · online")
					}
					ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				for _, r := range roles {
					r := r
					roleChip("pm-role-"+m.UID+"-"+string(r), r, m.Role == r, func() {
						if m.Role != r {
							s.teamSetMember(p.ID, m.UID, r)
						}
					})
				}
				s.consoleQuietBtn("pm-rm-"+m.UID, s.tr("移除", "Remove"), func() {
					t := s.teamProjects()
					if t == nil {
						return
					}
					ctx, cancel := teamCtx(15 * time.Second)
					defer cancel()
					if _, err := t.RemoveMember(ctx, p.ID, m.UID); err != nil {
						s.viewsSetNotice(s.teamErrText(err))
						return
					}
					s.invalidate()
				}).Label(s.tr("移除 ", "Remove ") + memberName(m))
			})
		}

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(lk.Divider))
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("添加成员，角色：", "Add a member as:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
			for _, r := range roles {
				r := r
				roleChip("pm-pick-"+string(r), r, st.pickRole == string(r), func() {
					st.pickRole = string(r)
					s.invalidate()
				})
			}
		})
		candidates := 0
		for _, u := range s.teamUsers() {
			u := u
			if isMember[u.UID] || u.Status == "disabled" {
				continue
			}
			candidates++
			name := strings.TrimSpace(u.DisplayName)
			if name == "" {
				name = u.Handle
			}
			ui.Row().Key("pm-user-"+u.UID).Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(name+"  @"+u.Handle).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				s.consoleQuietBtn("pm-add-"+u.UID, s.tr("添加", "Add"), func() {
					role, _ := project.ParseRole(st.pickRole)
					if role == "" {
						role = project.RoleEditor
					}
					s.teamSetMember(p.ID, u.UID, role)
				}).Label(s.tr("添加 ", "Add ") + name)
			})
		}
		if candidates == 0 {
			ui.Text(s.tr("服务器上的所有用户都已是成员。可在「设置 → 团队」生成邀请码邀请新同事。", "Every user of the server is a member already. Create an invite in Settings → Team.")).
				Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		}
	})
}
