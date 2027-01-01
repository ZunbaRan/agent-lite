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
	"time"
)

// These rows must never appear in /chat?room=*, web shares, replica files,
// generic project exports or the public task summary.
const sessionSchema = `
CREATE TABLE IF NOT EXISTS project_task_sessions(
 project_id TEXT NOT NULL,run_id TEXT NOT NULL,data BLOB NOT NULL,
 PRIMARY KEY(project_id,run_id));
CREATE TABLE IF NOT EXISTS project_session_posts(
 seq INTEGER PRIMARY KEY AUTOINCREMENT,project_id TEXT NOT NULL,run_id TEXT NOT NULL,data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS project_session_posts_run ON project_session_posts(project_id,run_id,seq);
CREATE TABLE IF NOT EXISTS project_session_turns(
 project_id TEXT NOT NULL, run_id TEXT NOT NULL, number INTEGER NOT NULL, claim_id TEXT, data BLOB NOT NULL,
 PRIMARY KEY(project_id,run_id,number), UNIQUE(project_id,run_id,claim_id));`

// A grant predating the claim/begin handshake cannot safely resume.
const sessionLeaseProtocol = 2

type sessionState struct {
	LeaseProtocol           int
	Creator, Runner, Device string
	Assignee                string
	SharePreview            bool
	Active                  int64
	ActiveAt                int64
	cancelNumber            int64 // transitions in the current SQLite transaction only
	Restricted              bool
	Access                  map[string]Role
	Epoch                   int64
	Controller              string
	Until                   int64
	LastCommand             int64
	Pending                 *SessionCommand
	Activity                []SessionActivity
}

type SessionActivity struct {
	Number     int64  `json:"number,omitempty"`
	Phase      string `json:"phase"`
	Tool       string `json:"tool,omitempty"`
	Characters int    `json:"characters,omitempty"`
	Preview    string `json:"preview,omitempty"`
	At         int64  `json:"at"`
}

type SessionCommand struct {
	ClaimID string `json:"claim_id,omitempty"`
	Target  int64  `json:"target,omitempty"`
	Action  string `json:"action"`
	Body    string `json:"body,omitempty"`
	Author  Member `json:"author"`
	Epoch   int64  `json:"epoch"`
	Number  int64  `json:"number"`
}

type SessionAction struct {
	ClaimID      string            `json:"claim_id,omitempty"`
	Status       string            `json:"status,omitempty"`
	SharePreview bool              `json:"share_preview,omitempty"`
	ArtifactID   string            `json:"artifact_id,omitempty"`
	RevisionID   string            `json:"revision_id,omitempty"`
	Op           string            `json:"op"`
	Epoch        int64             `json:"epoch,omitempty"`
	UID          string            `json:"uid,omitempty"`
	Role         Role              `json:"role,omitempty"`
	Body         string            `json:"body,omitempty"`
	Number       int64             `json:"number,omitempty"`
	Idle         bool              `json:"idle,omitempty"`
	Activity     []SessionActivity `json:"activity,omitempty"`
}
type SessionResult struct {
	Dispatch     bool            `json:"dispatch,omitempty"`
	SharePreview bool            `json:"share_preview,omitempty"`
	Epoch        int64           `json:"epoch"`
	Granted      bool            `json:"granted"`
	Command      *SessionCommand `json:"command,omitempty"`
	// Until is when the grant ends and ServerNow the server clock at the
	// reply, both in Unix seconds, so a client can time the lease without
	// trusting its own clock.
	Until     int64 `json:"until,omitempty"`
	ServerNow int64 `json:"server_now,omitempty"`
}
type sessionDB interface {
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}

func loadSession(db sessionDB, pid, id string) (sessionState, error) {
	var raw []byte
	state := sessionState{Access: map[string]Role{}, Epoch: 1}
	err := db.QueryRow("SELECT data FROM project_task_sessions WHERE project_id=? AND run_id=?", pid, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &state)
	}
	return state, err
}
func (s *Shared) saveSession(db *sql.Tx, pid, id string, state sessionState) error {
	if state.cancelNumber != 0 {
		turn, err := readTurn(db, pid, id, state.cancelNumber)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if turn.Status == "queued" || turn.Status == "claimed" {
			turn.Status, turn.UpdatedAt = "canceled", s.now().UnixMilli()
			if err := saveTurn(db, pid, id, turn); err != nil {
				return err
			}
		}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = db.Exec("INSERT INTO project_task_sessions(project_id,run_id,data) VALUES (?,?,?) ON CONFLICT(project_id,run_id) DO UPDATE SET data=excluded.data", pid, id, raw)
	return err
}

func (st sessionState) effective(uid string, role Role) Role {
	if role == "" {
		return ""
	}
	if uid == st.Runner || uid == st.Creator {
		return role
	}
	access, ok := st.Access[uid]
	if !ok && !st.Restricted {
		return role
	}
	switch access {
	case RoleViewer:
		return RoleViewer
	case RoleEditor:
		if role.CanEdit() {
			return RoleEditor
		}
		return RoleViewer
	}
	return ""
}
func (st sessionState) executor(a Actor) bool {
	return st.Runner != "" && st.Runner == a.UID && st.Device != "" && st.Device == a.DeviceID
}
func (st *sessionState) cancelPending() {
	if st.Pending != nil {
		st.cancelNumber = st.Pending.Number
		st.Pending = nil
	}
}
func (st *sessionState) revoke() {
	st.Controller = ""
	st.Until = 0
	st.cancelPending()
	st.Active, st.ActiveAt = 0, 0
	st.SharePreview = false
	st.Epoch++
}

func (s *Shared) sessionFor(a Actor, pid, id string) (projectRow, TaskRun, sessionState, Role, error) {
	var run TaskRun
	var st sessionState
	r, role, err := s.access(a, pid, needView)
	if err != nil {
		return r, run, st, "", err
	}
	if a.guest != "" || a.system || s.activeMemberRole(r.id, a.UID) == "" {
		return r, run, st, "", ErrForbidden
	}
	run, err = s.taskSessionRun(r.id, id)
	if err != nil {
		return r, run, st, "", err
	}
	st, err = loadSession(s.db, r.id, id)
	if err != nil {
		return r, run, st, "", err
	}
	role = st.effective(a.UID, role)
	if role == "" {
		return r, run, st, "", ErrForbidden
	}
	dirty := false
	if st.Assignee != "" && !st.effective(st.Assignee, s.activeMemberRole(r.id, st.Assignee)).CanEdit() {
		st.Assignee = ""
		dirty = true
	}
	if st.Controller != "" && (st.LeaseProtocol != sessionLeaseProtocol || st.Until <= s.now().Unix() || !st.effective(st.Controller, s.activeMemberRole(r.id, st.Controller)).CanEdit() || !s.activeMemberRole(r.id, st.Runner).CanEdit()) {
		st.revoke()
		dirty = true
	}
	if dirty {
		if err = s.inTx(func(tx *sql.Tx) error { return s.saveSession(tx, r.id, id, st) }); err != nil {
			return r, run, st, "", err
		}
		st.cancelNumber = 0
		s.notifySession(r, st, ChangeKindSession)
	}
	return r, run, st, role, nil
}

// Do not broadcast the timing of restricted messages or AI activity to
// excluded members. Access changes themselves must invalidate old readers.
func (s *Shared) notifySession(r projectRow, st sessionState, kind string) {
	rows, err := s.db.Query("SELECT m.uid,m.role FROM project_members m JOIN users u ON u.uid=m.uid WHERE m.project_id=? AND u.status='active'", r.id)
	if err != nil {
		return
	}
	defer rows.Close()
	var readers []string
	for rows.Next() {
		var uid string
		var role Role
		if rows.Scan(&uid, &role) == nil && st.effective(uid, role) != "" {
			readers = append(readers, uid)
		}
	}
	if len(readers) > 0 {
		s.pending = append(s.pending, ChangeEvent{Kind: kind, ProjectID: r.id, Seq: uint64(s.now().UnixMilli()), Notify: readers})
	}
}

func (s *Shared) activeMemberRole(pid, uid string) Role {
	var r Role
	if s.db.QueryRow("SELECT m.role FROM project_members m JOIN users u ON u.uid=m.uid WHERE m.project_id=? AND m.uid=? AND u.status='active'", pid, uid).Scan(&r) != nil {
		return ""
	}
	return r
}

// DROP pending work when project membership is withdrawn. Rejoining the
// same project must never resurrect an earlier grant.
func (s *Shared) forgetSessionMember(pid, uid string, removed bool) error {
	return s.inTx(func(tx *sql.Tx) error {
		rows, err := tx.Query("SELECT run_id,data FROM project_task_sessions WHERE project_id=?", pid)
		if err != nil {
			return err
		}
		defer rows.Close()
		changes := map[string]sessionState{}
		for rows.Next() {
			var id string
			var raw []byte
			var st sessionState
			if err := rows.Scan(&id, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &st); err != nil {
				return err
			}
			_, has := st.Access[uid]
			if !has && uid != st.Controller && uid != st.Runner && uid != st.Creator && uid != st.Assignee {
				continue
			}
			if uid == st.Controller || uid == st.Runner {
				st.revoke()
			}
			if uid == st.Assignee {
				st.Assignee = ""
			}
			if removed {
				// Do not restore editing on rejoin by forgetting a denial or
				// a read-only override on an otherwise open session.
				if st.Access[uid] == RoleEditor || st.Restricted {
					delete(st.Access, uid)
				}
				if uid == st.Creator {
					st.Creator = ""
				}
				if uid == st.Runner {
					st.Runner = ""
					st.Device = ""
				}
			}
			changes[id] = st
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for id, st := range changes {
			if err := s.saveSession(tx, pid, id, st); err != nil {
				return err
			}
		}
		return nil
	})
}

func sessionPost(db sessionDB, pid string, run TaskRun, a Actor, body string, number int64, now time.Time) (RoomMessage, error) {
	m := RoomMessage{CommandNumber: number, ID: newItemID("msg", now), ProjectID: pid, RoomID: taskRoomPrefix + run.ID, Author: a.At(), DisplayName: a.Name(), AuthorKind: AuthorMember, ReplyTo: run.SourceMsgID, Body: body, CreatedAt: millis(now)}
	raw, err := json.Marshal(m)
	if err != nil {
		return m, err
	}
	result, err := db.Exec("INSERT INTO project_session_posts(project_id,run_id,data) VALUES (?,?,?)", pid, run.ID, raw)
	if err == nil {
		m.Seq, err = result.LastInsertId()
	}
	return m, err
}
func (s *Shared) sessionPosts(pid, id string) ([]RoomMessage, error) {
	rows, err := s.db.Query("SELECT seq,data FROM project_session_posts WHERE project_id=? AND run_id=? ORDER BY seq DESC LIMIT 120", pid, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RoomMessage{}
	for rows.Next() {
		var raw []byte
		var m RoomMessage
		if err := rows.Scan(&m.Seq, &raw); err != nil {
			return nil, err
		}
		seq := m.Seq
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		m.Seq = seq
		out = append(out, m)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

func sessionText(body string) (string, error) {
	text := strings.TrimSpace(strings.ReplaceAll(body, "\x00", ""))
	if text == "" || len(text) > roomBodyMax {
		return "", fmt.Errorf("%w: expected 1–%d bytes", ErrInvalid, roomBodyMax)
	}
	return text, nil
}

// A device-bound, time-limited lease. Only the original runner can grant
// it. A controller can enqueue one instruction, never read a personal thread.
// begin, not take, commits dispatch. Revocation cancels everything before it.
func (s *Shared) ActOnTaskSession(a Actor, pid, id string, in SessionAction) (SessionResult, error) {
	s.lock()
	defer s.unlock()
	r, run, st, role, err := s.sessionFor(a, pid, id)
	if err != nil {
		return SessionResult{}, err
	}
	if !role.CanEdit() || r.archived {
		return SessionResult{}, ErrForbidden
	}
	now := s.now()
	manager := a.UID == st.Creator || a.UID == st.Runner
	if in.Op != "progress" && in.Op != "receipt" && in.Epoch != st.Epoch {
		return SessionResult{}, fmt.Errorf("%w: stale control grant; refresh session", ErrForbidden)
	}
	out := SessionResult{Epoch: st.Epoch, Granted: st.Controller != "", SharePreview: st.SharePreview, Until: st.Until, ServerNow: now.Unix()}
	var turn *storedTurn
	switch in.Op {
	case "restrict", "open", "member":
		if !manager {
			return SessionResult{}, ErrForbidden
		}
		if in.Op == "member" {
			target := s.activeMemberRole(r.id, in.UID)
			if target == "" || in.UID == st.Runner || in.UID == st.Creator || (in.Role != RoleViewer && in.Role != RoleEditor && in.Role != "") || (in.Role == RoleEditor && !target.CanEdit()) {
				return SessionResult{}, ErrInvalid
			}
			st.Access[in.UID] = in.Role
		} else {
			st.Restricted = in.Op == "restrict"
			st.Access = map[string]Role{}
		}
		if st.Assignee != "" && !st.effective(st.Assignee, s.activeMemberRole(r.id, st.Assignee)).CanEdit() {
			st.Assignee = ""
		}
		st.revoke()
	case "assign":
		if !manager || (in.UID != "" && !st.effective(in.UID, s.activeMemberRole(r.id, in.UID)).CanEdit()) {
			return SessionResult{}, ErrForbidden
		}
		st.Assignee = in.UID
	case "attach":
		if !manager && st.Assignee != a.UID {
			return SessionResult{}, ErrForbidden
		}
		t, err := readTurn(s.db, r.id, id, in.Number)
		if err != nil {
			return SessionResult{}, err
		}
		if t.Action != "send" {
			return SessionResult{}, ErrInvalid
		}
		for _, v := range t.Versions {
			if v.ArtifactID == in.ArtifactID && v.RevisionID == in.RevisionID {
				return out, nil
			}
		}
		v, err := s.sessionVersion(r, in.ArtifactID, in.RevisionID)
		if err != nil {
			return SessionResult{}, err
		}
		t.Versions = append(t.Versions, v)
		turn = &t
	case "grant":
		if !st.executor(a) || in.UID == a.UID || !st.effective(in.UID, s.activeMemberRole(r.id, in.UID)).CanEdit() {
			return SessionResult{}, ErrForbidden
		}
		st.revoke()
		st.Controller = in.UID
		st.LeaseProtocol = sessionLeaseProtocol
		st.SharePreview = in.SharePreview
		st.Until = now.Add(30 * time.Minute).Unix()
	case "reclaim":
		if !st.executor(a) && a.UID != st.Controller {
			return SessionResult{}, ErrForbidden
		}
		st.revoke()
	case "send", "stop", "take", "begin", "receipt":
		switch in.Op {
		case "send", "stop":
			turn, err = s.queueTurn(a, r.id, id, role, &st, in)
		case "take":
			turn, err = s.takeTurn(a, r.id, id, &st, in, &out)
		case "begin", "receipt":
			turn, err = s.acknowledgeTurn(a, r.id, id, &st, in, &out)
		}
		if err != nil {
			return SessionResult{}, err
		}
		if turn == nil {
			return out, nil
		}
	case "progress":
		if !st.executor(a) {
			return SessionResult{}, ErrForbidden
		}
		if err := s.recordSessionActivity(r.id, id, &st, in); err != nil {
			return SessionResult{}, err
		}
	default:
		return SessionResult{}, ErrInvalid
	}
	err = s.inTx(func(tx *sql.Tx) error {
		if turn != nil {
			if err := saveTurn(tx, r.id, id, *turn); err != nil {
				return err
			}
		}
		if in.Op == "send" || in.Op == "stop" {
			message := "▶ " + turn.Body
			if in.Op == "stop" {
				message = "■ 停止 AI"
			}
			if _, err := sessionPost(tx, r.id, run, a, message, turn.Number, now); err != nil {
				return err
			}
		}
		return s.saveSession(tx, r.id, id, st)
	})
	if err != nil {
		return SessionResult{}, err
	}
	switch in.Op {
	case "member", "restrict", "open":
		s.notify(r, ChangeKindSessionAssignment, uint64(now.UnixMilli()))
	case "assign":
		s.notifySession(r, st, ChangeKindSessionAssignment)
	default:
		s.notifySession(r, st, ChangeKindSession)
	}
	out.Epoch = st.Epoch
	out.Granted = st.Controller != ""
	out.SharePreview = st.SharePreview
	out.Until = st.Until
	return out, nil
}

func sessionPreview(text string) string {
	return clipText(redactSnapshotText(StripInternalBlocks(text), nil), 1600)
}

func (s *Shared) recordSessionActivity(pid, id string, st *sessionState, in SessionAction) error {
	if len(in.Activity) == 0 || len(in.Activity) > 32 {
		return ErrInvalid
	}
	number := in.Activity[0].Number
	if number < 0 || (in.Number != 0 && in.Number != number) {
		return ErrInvalid
	}
	now := s.now().UnixMilli()
	// An unnumbered event belongs to local work. Never let it bypass
	// the current grant's preview choice or expose unrelated local text.
	preview := in.Epoch == st.Epoch && st.Controller == ""
	if number != 0 {
		if in.Epoch != st.Epoch || st.Controller == "" {
			return ErrForbidden
		}
		// Last progress may arrive after the terminal receipt. Validate
		// against the original, already dispatched turn in this lease.
		if number != st.Active {
			t, err := readTurn(s.db, pid, id, number)
			if err != nil {
				return err
			}
			if t.Epoch != st.Epoch || t.Action != "send" || (t.Status != "done" && t.Status != "failed" && t.Status != "stopped") {
				return ErrForbidden
			}
		} else {
			st.ActiveAt = now
		}
		preview = st.SharePreview
	}
	for _, e := range in.Activity {
		if e.Number != number {
			return ErrInvalid
		}
		switch e.Phase {
		case "approval":
			if number == 0 {
				return ErrInvalid
			}
			e.Tool, e.Characters = "", 0
		case "running", "thinking", "writing", "tool", "success", "error", "done", "stopped", "failed":
		default:
			return ErrInvalid
		}
		e.At = now
		switch e.Tool {
		case "", "read", "write", "edit", "find", "grep", "ls", "bash", "web_search", "web_fetch", "apply_patch":
		default:
			e.Tool = "tool"
		}
		if preview && (e.Phase == "writing" || e.Phase == "done" || e.Phase == "stopped") {
			e.Preview = sessionPreview(e.Preview)
		} else {
			e.Preview = ""
		}
		n := len(st.Activity)
		if n > 0 && (e.Phase == "writing" || e.Phase == "thinking" || e.Phase == "running") && st.Activity[n-1].Phase == e.Phase && st.Activity[n-1].Number == number {
			st.Activity[n-1] = e
		} else {
			st.Activity = append(st.Activity, e)
		}
	}
	st.Activity = st.Activity[max(0, len(st.Activity)-40):]
	return nil
}

func (t *Team) ActOnTaskSession(ctx context.Context, pid, id string, in SessionAction) (SessionResult, error) {
	slug, c, err := t.roomClient(pid)
	if err != nil {
		return SessionResult{}, err
	}
	var out SessionResult
	err = c.call(ctx, http.MethodPost, projectPath(slug, "task-runs", url.PathEscape(id), "session", "control-v2"), in, &out)
	return out, t.noteFor(slug, err)
}
