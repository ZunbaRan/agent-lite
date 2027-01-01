package project

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// SessionTurn is a member-facing command receipt. Device and claim credentials
// stay on the server and are never part of the shared timeline.
type SessionTurn struct {
	Epoch     int64            `json:"epoch"`
	Number    int64            `json:"number"`
	Target    int64            `json:"target,omitempty"`
	Author    Member           `json:"author"`
	Action    string           `json:"action"`
	Body      string           `json:"body,omitempty"`
	Status    string           `json:"status"`
	Preview   string           `json:"preview,omitempty"`
	CreatedAt int64            `json:"created_at"`
	UpdatedAt int64            `json:"updated_at"`
	Versions  []SessionVersion `json:"versions,omitempty"`
}

// A claim survives a dropped response or a server restart. The authenticated
// device and the claim must match on begin and on every subsequent receipt.
type storedTurn struct {
	SessionTurn
	Runner, Device string
	ClaimID        string `json:"-"`
}

func readTurn(db sessionDB, pid, id string, number int64) (storedTurn, error) {
	var t storedTurn
	var raw []byte
	err := db.QueryRow("SELECT data,coalesce(claim_id,'') FROM project_session_turns WHERE project_id=? AND run_id=? AND number=?", pid, id, number).Scan(&raw, &t.ClaimID)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(raw, &t)
	}
	return t, err
}

func saveTurn(tx *sql.Tx, pid, id string, t storedTurn) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO project_session_turns(project_id,run_id,number,claim_id,data) VALUES (?,?,?,nullif(?,''),?)
		ON CONFLICT(project_id,run_id,number) DO UPDATE SET data=excluded.data, claim_id=excluded.claim_id`, pid, id, t.Number, t.ClaimID, raw)
	return err
}

func (s *Shared) sessionTurns(pid, id string, st sessionState) ([]SessionTurn, error) {
	rows, err := s.db.Query("SELECT data FROM project_session_turns WHERE project_id=? AND run_id=? ORDER BY number DESC LIMIT 120", pid, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := []SessionTurn{}
	cutoff := s.now().Add(-2 * time.Minute).UnixMilli()
	for rows.Next() {
		var raw []byte
		var t SessionTurn
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, err
		}
		// Stale execution is uncertain. Never move it back into the queue.
		if t.Status == "running" && (st.Epoch != t.Epoch || max(t.UpdatedAt, st.ActiveAt) < cutoff) {
			t.Status = "unknown"
		}
		turns = append(turns, t)
	}
	slices.Reverse(turns)
	return turns, rows.Err()
}

func (t storedTurn) issuedTo(a Actor, in SessionAction) bool {
	return t.Epoch == in.Epoch && t.Runner == a.UID && t.Device == a.DeviceID && t.ClaimID != "" && t.ClaimID == in.ClaimID
}

func (s *Shared) queueTurn(a Actor, pid, id string, role Role, st *sessionState, in SessionAction) (*storedTurn, error) {
	if a.UID != st.Controller || st.Controller == "" {
		return nil, ErrForbidden
	}
	if in.Op == "send" {
		var err error
		in.Body, err = sessionText(in.Body)
		if err != nil {
			return nil, err
		}
	} else {
		in.Body = ""
	}
	if in.Number > 0 && in.Number <= st.LastCommand {
		prev, err := readTurn(s.db, pid, id, in.Number)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		// A client that missed the first reply may safely retry its exact request.
		if prev.Epoch == st.Epoch && prev.Author.UID == a.UID && prev.Action == in.Op && prev.Body == in.Body {
			return nil, nil
		}
		return nil, ErrInvalid
	}
	if in.Number != st.LastCommand+1 || (st.Pending != nil && (in.Op != "stop" || st.Pending.Action == "stop")) {
		return nil, fmt.Errorf("%w: command already pending or out of order", ErrInvalid)
	}
	st.LastCommand = in.Number
	now := s.now().UnixMilli()
	t := storedTurn{SessionTurn: SessionTurn{Action: in.Op, Body: in.Body, Author: actorMember(a, role), Epoch: st.Epoch, Number: in.Number, Status: "queued", CreatedAt: now, UpdatedAt: now}}
	if in.Op == "stop" {
		st.cancelPending()
		t.Target = st.Active
		if t.Target == 0 {
			// Nothing has crossed begin. In particular, do not interrupt
			// unrelated local work just because the device is busy.
			t.Status = "done"
			return &t, nil
		}
	}
	st.Pending = &SessionCommand{Action: t.Action, Body: t.Body, Author: t.Author, Epoch: t.Epoch, Number: t.Number, Target: t.Target}
	return &t, nil
}

// Only begin can return Dispatch=true. take is retryable using the same claim,
// and a claim can never pick up a different command.
func (s *Shared) takeTurn(a Actor, pid, id string, st *sessionState, in SessionAction, out *SessionResult) (*storedTurn, error) {
	if !st.executor(a) || st.Controller == "" {
		return nil, ErrForbidden
	}
	if !roomRefRE.MatchString(in.ClaimID) {
		return nil, ErrInvalid
	}
	cmd := st.Pending
	if cmd == nil {
		return nil, nil
	}
	if cmd.ClaimID != "" {
		if cmd.ClaimID == in.ClaimID {
			out.Command = cmd
		}
		return nil, nil
	}
	if cmd.Action == "send" && (!in.Idle || st.Active != 0) {
		return nil, nil
	}
	var prior int64
	err := s.db.QueryRow("SELECT number FROM project_session_turns WHERE project_id=? AND run_id=? AND claim_id=?", pid, id, in.ClaimID).Scan(&prior)
	if err == nil {
		return nil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	t, err := readTurn(s.db, pid, id, cmd.Number)
	if err != nil {
		return nil, err
	}
	if t.Status != "queued" || t.Epoch != st.Epoch {
		return nil, ErrInvalid
	}
	cmd.ClaimID = in.ClaimID
	t.ClaimID, t.Runner, t.Device = in.ClaimID, a.UID, a.DeviceID
	t.Status, t.UpdatedAt = "claimed", s.now().UnixMilli()
	out.Command = cmd
	return &t, nil
}

func (s *Shared) acknowledgeTurn(a Actor, pid, id string, st *sessionState, in SessionAction, out *SessionResult) (*storedTurn, error) {
	if !st.executor(a) {
		return nil, ErrForbidden
	}
	t, err := readTurn(s.db, pid, id, in.Number)
	if err != nil {
		return nil, err
	}
	if !t.issuedTo(a, in) {
		return nil, ErrForbidden
	}
	now := s.now().UnixMilli()
	if in.Op == "begin" {
		if t.Status != "claimed" {
			return nil, nil
		}
		if st.Controller == "" || st.Pending == nil || st.Pending.Number != t.Number || st.Pending.ClaimID != in.ClaimID {
			return nil, ErrForbidden
		}
		if t.Action == "stop" && t.Target != st.Active {
			st.cancelPending()
			t.Status, t.UpdatedAt = "canceled", now
			return &t, nil
		}
		if t.Action == "send" {
			st.Active, st.ActiveAt = t.Number, now
		}
		// Commit uncertainty before dispatch. A lost begin reply must never
		// turn into a second execution after a restart or client retry.
		t.Status, t.UpdatedAt = "unknown", now
		out.Dispatch, out.Command = true, st.Pending
		st.Pending = nil
		return &t, nil
	}
	switch in.Status {
	case "running", "done", "failed", "stopped":
	default:
		return nil, ErrInvalid
	}
	switch t.Status {
	case "unknown", "running":
	case "done", "failed", "stopped":
		return nil, nil // delayed/duplicate receipts cannot undo a terminal state
	default:
		return nil, ErrInvalid
	}
	if in.Status == "running" && t.Epoch != st.Epoch {
		return nil, ErrForbidden
	}
	t.Status, t.UpdatedAt = in.Status, now
	if t.Action == "send" && t.Epoch == st.Epoch && st.SharePreview && in.Body != "" {
		t.Preview = sessionPreview(in.Body)
	}
	if st.Active == t.Number {
		if in.Status == "running" {
			st.ActiveAt = now
		} else {
			st.Active, st.ActiveAt = 0, 0
			if st.Pending != nil && st.Pending.Target == t.Number {
				st.cancelPending()
			}
		}
	}
	return &t, nil
}
