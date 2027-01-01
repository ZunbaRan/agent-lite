package project

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Task sessions are project conversations, never handles to a personal
// execution thread. Only the authenticated API serves them.
const taskRoomPrefix = "task."

type TaskSession struct {
	Assignee     string            `json:"assignee,omitempty"`
	SharePreview bool              `json:"share_preview,omitempty"`
	Turns        []SessionTurn     `json:"turns"`
	Me           string            `json:"me"`
	Creator      string            `json:"creator"`
	Runner       string            `json:"runner"`
	Executor     bool              `json:"executor"`
	Manager      bool              `json:"manager"`
	Restricted   bool              `json:"restricted"`
	Members      []Member          `json:"members"`
	Rights       map[string]Role   `json:"rights"`
	Epoch        int64             `json:"epoch"`
	Controller   string            `json:"controller"`
	Until        int64             `json:"until"`
	LastCommand  int64             `json:"last_command"`
	Pending      bool              `json:"pending"`
	Activity     []SessionActivity `json:"activity"`
	Run          TaskRun           `json:"run"`
	Role         Role              `json:"role"`
	Messages     []RoomMessage     `json:"messages"`

	// ServerNow is the server clock, in Unix seconds, when this was read.
	// Until and the turn times are measured against it, never a client clock.
	ServerNow int64 `json:"server_now,omitempty"`
}

type TaskSessionInput struct {
	Body string `json:"body"`
}

// taskSessionRun is called with the Shared lock held, after checking membership.
func (s *Shared) taskSessionRun(pid, id string) (TaskRun, error) {
	if !roomRefRE.MatchString(id) || !roomIDRE.MatchString(taskRoomPrefix+id) {
		return TaskRun{}, fmt.Errorf("%w: invalid task id", ErrInvalid)
	}
	run, err := scanTaskRun(s.db.QueryRow("SELECT "+taskRunColumns+" FROM project_task_runs WHERE project_id = ? AND id = ?", pid, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskRun{}, fmt.Errorf("%w: no such task", ErrNotFound)
	}
	return run, err
}

// TaskSession reads the task and conversation at the same point in time.
func (s *Shared) TaskSession(a Actor, pid, runID string) (TaskSession, error) {
	s.lock()
	defer s.unlock()
	r, run, st, role, err := s.sessionFor(a, pid, runID)
	if err != nil {
		return TaskSession{}, err
	}
	msgs, err := s.sessionPosts(r.id, runID)
	if err != nil {
		return TaskSession{}, err
	}
	turns, err := s.sessionTurns(r.id, runID, st)
	if err != nil {
		return TaskSession{}, err
	}
	members, err := s.members(r.id)
	if err != nil {
		return TaskSession{}, err
	}
	rights := map[string]Role{}
	for _, m := range members {
		rights[m.UID] = st.effective(m.UID, m.Role)
	}
	return TaskSession{
		Assignee: st.Assignee, SharePreview: st.SharePreview, Turns: turns,
		Me: a.UID, Creator: st.Creator, Runner: st.Runner,
		Executor:   st.executor(a) && role.CanEdit(),
		Manager:    role.CanEdit() && (a.UID == st.Creator || a.UID == st.Runner),
		Restricted: st.Restricted, Members: members, Rights: rights,
		Epoch: st.Epoch, Controller: st.Controller, Until: st.Until,
		LastCommand: st.LastCommand, Pending: st.Pending != nil,
		Activity: st.Activity, Run: run, Role: role, Messages: msgs,
		ServerNow: s.now().Unix(),
	}, nil
}

// A suggestion never enters a private runtime, even when it mentions @agent.
func (s *Shared) PostTaskSessionMessage(a Actor, pid, runID string, in TaskSessionInput) (RoomMessage, error) {
	s.lock()
	defer s.unlock()
	r, run, st, role, err := s.sessionFor(a, pid, runID)
	if err != nil {
		return RoomMessage{}, err
	}
	if !role.CanEdit() || r.archived {
		return RoomMessage{}, ErrForbidden
	}
	body, err := sessionText(in.Body)
	if err != nil {
		return RoomMessage{}, err
	}
	msg, err := sessionPost(s.db, r.id, run, a, body, 0, s.now())
	if err == nil {
		s.notifySession(r, st, ChangeKindSession)
	}
	return msg, err
}

// Use a distinct endpoint: falling back to /chat on older servers could
// interpret an @agent follow-up as a new executable task.
func (t *Team) TaskSession(ctx context.Context, projectID, runID string) (TaskSession, error) {
	slug, c, err := t.roomClient(projectID)
	if err != nil {
		return TaskSession{}, err
	}
	var out TaskSession
	err = c.call(ctx, http.MethodGet, projectPath(slug, "task-runs", url.PathEscape(runID), "session"), nil, &out)
	return out, t.noteFor(slug, err)
}

func (t *Team) PostTaskSessionMessage(ctx context.Context, projectID, runID, body string) (RoomMessage, error) {
	slug, c, err := t.roomClient(projectID)
	if err != nil {
		return RoomMessage{}, err
	}
	var out RoomMessage
	err = c.call(ctx, http.MethodPost, projectPath(slug, "task-runs", url.PathEscape(runID), "session"), TaskSessionInput{Body: body}, &out)
	return out, t.noteFor(slug, err)
}

// Keep this projection out of the public task rows. Excluding the activity
// window here avoids pulling recent AI text for up to 500 tasks on every poll.
func (s *Shared) projectAssignees(pid, uid string, role Role, runs []TaskRun) error {
	if s.activeMemberRole(pid, uid) == "" {
		return nil
	}
	byID := make(map[string]*TaskRun, len(runs))
	args := []any{pid}
	for i := range runs {
		byID[runs[i].ID] = &runs[i]
		args = append(args, runs[i].ID)
	}
	q := `SELECT s.run_id,json_remove(CAST(s.data AS TEXT),'$.Activity','$.Pending'),u.handle,m.role
		FROM project_task_sessions s
		JOIN project_members m ON m.project_id=s.project_id AND m.uid=json_extract(CAST(s.data AS TEXT),'$.Assignee')
		JOIN users u ON u.uid=m.uid AND u.status='active'
		WHERE s.project_id=? AND s.run_id IN (?` + strings.Repeat(",?", len(runs)-1) + ")"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var id, handle string
		var target Role
		var st sessionState
		if err := rows.Scan(&id, &raw, &handle, &target); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return err
		}
		if st.effective(uid, role) != "" && st.effective(st.Assignee, target).CanEdit() {
			r := byID[id]
			r.Assignee, r.AssignedToMe, r.AssigneeHandle = st.Assignee, st.Assignee == uid, handle
		}
	}
	return rows.Err()
}
