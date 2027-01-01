package project

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Project co-creation rooms. A room is the project's own chat: members (and
// the guests of a web share) write to it, and a message that mentions @agent
// asks for a piece of work. That request is a task run, a card with a state
// machine that a member's device picks up, works on and lands. Any number of
// runs go on at once; a run that names what it changes holds a lease on the
// claim board, so two runs that meet in the same files know about each other
// before either lands.
//
// Messages and runs are rows in the server's database, like the claim board
// and the memory log: nothing here is a file, so nothing here is pulled.

// DefaultRoomID is the room every project has.
const DefaultRoomID = "main"

// AllRooms as the room of RoomMessages lists the messages of every room.
const AllRooms = "*"

// Task run statuses.
const (
	TaskRunQueued        = "queued"
	TaskRunRunning       = "running"
	TaskRunReady         = "ready"
	TaskRunLanding       = "landing"
	TaskRunLanded        = "landed"
	TaskRunNeedsRebase   = "needs_rebase"
	TaskRunNeedsDecision = "needs_decision"
	TaskRunFailed        = "failed"
)

// Kinds of ChangeEvent for the room and its runs.
const (
	ChangeKindChat     = "chat"
	ChangeKindTaskRuns = "task_runs"
)

// Who wrote a room message.
const (
	AuthorMember = "member"
	AuthorAgent  = "agent"
	AuthorGuest  = "guest"
	AuthorSystem = "system"
)

// Kinds of RoomMention.
const (
	MentionMember = "member"
	MentionAgent  = "agent"
	MentionThing  = "thing"
)

// TaskRunLease is how long a task run holds its work item without a sign of
// life. Every update of the run renews it.
const TaskRunLease = 30 * time.Minute

const (
	roomBodyMax      = 16 << 10
	roomSummaryMax   = 4000
	roomTitleMax     = 120
	roomListDefault  = 100
	roomListMax      = 500
	taskRunListMax   = 500
	roomMentionsMax  = 32
	taskRunThreadTag = "taskrun:"
)

// chatRoomsSchema is applied by OpenShared.
const chatRoomsSchema = `
CREATE TABLE IF NOT EXISTS project_room_messages (
	project_id    TEXT NOT NULL,
	seq           INTEGER NOT NULL,
	id            TEXT NOT NULL,
	room_id       TEXT NOT NULL DEFAULT 'main',
	author        TEXT NOT NULL,
	display_name  TEXT NOT NULL DEFAULT '',
	author_kind   TEXT NOT NULL DEFAULT 'member',
	body          TEXT NOT NULL,
	mentions_json TEXT NOT NULL DEFAULT '[]',
	reply_to      TEXT NOT NULL DEFAULT '',
	task_run_id   TEXT NOT NULL DEFAULT '',
	created_at    INTEGER NOT NULL,
	PRIMARY KEY (project_id, seq)
);
CREATE UNIQUE INDEX IF NOT EXISTS project_room_messages_id ON project_room_messages (project_id, id);
CREATE TABLE IF NOT EXISTS project_task_runs (
	project_id     TEXT NOT NULL,
	id             TEXT NOT NULL,
	room_id        TEXT NOT NULL DEFAULT 'main',
	source_msg_id  TEXT NOT NULL DEFAULT '',
	source_msg_seq INTEGER NOT NULL DEFAULT 0,
	title          TEXT NOT NULL,
	prompt         TEXT NOT NULL DEFAULT '',
	requested_by   TEXT NOT NULL DEFAULT '',
	runner_node    TEXT NOT NULL DEFAULT '',
	status         TEXT NOT NULL,
	work_item_id   TEXT NOT NULL DEFAULT '',
	claim_epoch    INTEGER NOT NULL DEFAULT 0,
	touches_json   TEXT NOT NULL DEFAULT '[]',
	overlap_json   TEXT NOT NULL DEFAULT '[]',
	summary        TEXT NOT NULL DEFAULT '',
	proposal_id    TEXT NOT NULL DEFAULT '',
	artifact_id    TEXT NOT NULL DEFAULT '',
	created_at     INTEGER NOT NULL,
	updated_at     INTEGER NOT NULL,
	PRIMARY KEY (project_id, id)
);`

// RoomMention is one @-mention in a message. Kind is "member" (Target is the
// handle, lower case), "agent" (Target is "agent") or "thing" (Target is the
// ID after "@thing:"). Raw is the text as written.
type RoomMention struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Raw    string `json:"raw"`
}

// RoomMessage is one message of a project room. Seq grows by one with every
// message of the project, whatever the room.
type RoomMessage struct {
	CommandNumber int64         `json:"command_number,omitempty"`
	ID            string        `json:"id"`
	ProjectID     string        `json:"project_id"`
	RoomID        string        `json:"room_id"`
	Seq           int64         `json:"seq"`
	Author        string        `json:"author"` // @handle, set by the server
	DisplayName   string        `json:"display_name,omitempty"`
	AuthorKind    string        `json:"author_kind"` // "member" | "agent" | "guest" | "system"
	Body          string        `json:"body"`
	Mentions      []RoomMention `json:"mentions,omitempty"`
	ReplyTo       string        `json:"reply_to,omitempty"`
	TaskRunID     string        `json:"task_run_id,omitempty"` // the run this message asked for
	CreatedAt     time.Time     `json:"created_at"`
}

// RoomMessageInput posts a message. AuthorKind "agent" marks what a member's
// agent wrote; an agent's own @agent starts nothing. SpawnTaskRun asks for a
// task run without a mention. TaskTitle and Touches describe the run.
type RoomMessageInput struct {
	RestrictSession bool     `json:"restrict_session,omitempty"`
	SessionMembers  []string `json:"session_members,omitempty"`
	RoomID          string   `json:"room_id,omitempty"`
	Body            string   `json:"body"`
	ReplyTo         string   `json:"reply_to,omitempty"`
	AuthorKind      string   `json:"author_kind,omitempty"`
	SpawnTaskRun    bool     `json:"spawn_task_run,omitempty"`
	TaskTitle       string   `json:"task_title,omitempty"`
	Touches         []string `json:"touches,omitempty"`
}

// TaskRun is one piece of work a room message asked for.
type TaskRun struct {
	// User-specific projection. Never stored with the public task or migrated.
	Assignee        string    `json:"assignee,omitempty"`
	AssignedToMe    bool      `json:"assigned_to_me,omitempty"`
	AssigneeHandle  string    `json:"assignee_handle,omitempty"`
	ID              string    `json:"id"`
	ProjectID       string    `json:"project_id"`
	RoomID          string    `json:"room_id"`
	SourceMsgID     string    `json:"source_msg_id,omitempty"`
	SourceMsgSeq    int64     `json:"source_msg_seq,omitempty"`
	Title           string    `json:"title"`
	Prompt          string    `json:"prompt,omitempty"`
	RequestedBy     string    `json:"requested_by,omitempty"` // @handle
	RunnerNode      string    `json:"runner_node,omitempty"`  // the device working on it
	Status          string    `json:"status"`
	WorkItemID      string    `json:"work_item_id,omitempty"` // its lease on the claim board
	ClaimEpoch      int64     `json:"claim_epoch,omitempty"`
	Touches         []string  `json:"touches,omitempty"`
	OverlapWarnings []string  `json:"overlap_warnings,omitempty"`
	Summary         string    `json:"summary,omitempty"`
	ProposalID      string    `json:"proposal_id,omitempty"`
	ArtifactID      string    `json:"artifact_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// Active reports whether the run is still going somewhere: it is neither
// landed nor failed.
func (r TaskRun) Active() bool { return r.Status != TaskRunLanded && r.Status != TaskRunFailed }

// TaskRunUpdate changes a run. Empty fields are kept. A ClaimEpoch that is
// set is the epoch the runner believes it holds.
type TaskRunUpdate struct {
	StartIfQueued bool     `json:"start_if_queued,omitempty"` // atomically elect one desktop for a new task
	Status        string   `json:"status,omitempty"`
	RunnerNode    string   `json:"runner_node,omitempty"`
	ClaimEpoch    int64    `json:"claim_epoch,omitempty"`
	Touches       []string `json:"touches,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	ProposalID    string   `json:"proposal_id,omitempty"`
	ArtifactID    string   `json:"artifact_id,omitempty"`
}

// RoomPostResult is the answer to a posted message: the message, and the
// task run it started, if any.
type RoomPostResult struct {
	Message RoomMessage `json:"message"`
	TaskRun *TaskRun    `json:"task_run,omitempty"`
}

// RoomMessagesResponse is the body of GET /v2/projects/{id}/chat.
type RoomMessagesResponse struct {
	Messages []RoomMessage `json:"messages"`
}

// TaskRunsResponse is the body of GET /v2/projects/{id}/task-runs.
type TaskRunsResponse struct {
	TaskRuns []TaskRun `json:"task_runs"`
}

// ---------- Mentions ----------

func mentionNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.'
}

// mentionBoundary reports whether an "@" after c starts a mention: not in
// the middle of an ASCII word, which is what an e-mail address looks like.
// Text without spaces between words (Chinese, Japanese) mentions right after
// a character, so anything outside ASCII is a boundary.
func mentionBoundary(c byte) bool {
	return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-' || c == '@')
}

// ParseRoomMentions finds the mentions of a message, in the order they first
// appear and each one once: "@agent" (any case), "@thing:<id>" and
// "@<handle>". A handle is letters, digits, "_", "-" and "." and is returned
// in lower case; an "@" inside a word, as in an e-mail address, is no
// mention. The same text always gives the same list.
func ParseRoomMentions(body string) []RoomMention {
	var out []RoomMention
	seen := map[string]bool{}
	for i := 0; i < len(body) && len(out) < roomMentionsMax; i++ {
		if body[i] != '@' || (i > 0 && !mentionBoundary(body[i-1])) {
			continue
		}
		j := i + 1
		for j < len(body) && mentionNameByte(body[j]) {
			j++
		}
		// A sentence's full stop or a dash after the name is not part of it.
		for j > i+1 && (body[j-1] == '.' || body[j-1] == '-') {
			j--
		}
		name := body[i+1 : j]
		if name == "" {
			continue
		}
		m := RoomMention{Kind: MentionMember, Target: strings.ToLower(name), Raw: body[i:j]}
		switch {
		case m.Target == "thing" && j < len(body) && body[j] == ':':
			k := j + 1
			for k < len(body) && mentionNameByte(body[k]) {
				k++
			}
			for k > j+1 && (body[k-1] == '.' || body[k-1] == '-') {
				k--
			}
			if k == j+1 {
				i = j
				continue // "@thing:" names nothing
			}
			m = RoomMention{Kind: MentionThing, Target: body[j+1 : k], Raw: body[i:k]}
			j = k
		case m.Target == "agent":
			m.Kind = MentionAgent
		}
		if key := m.Kind + "\x00" + m.Target; !seen[key] {
			seen[key] = true
			out = append(out, m)
		}
		i = j - 1
	}
	return out
}

func mentionsAgent(list []RoomMention) bool {
	for _, m := range list {
		if m.Kind == MentionAgent {
			return true
		}
	}
	return false
}

// ---------- The rules ----------

var (
	roomIDRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,47}$`)
	roomRefRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

func cleanRoomID(id string) (string, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return DefaultRoomID, nil
	}
	if !roomIDRE.MatchString(id) {
		return "", fmt.Errorf("%w: invalid room id %q", ErrInvalid, id)
	}
	return id, nil
}

// taskRunStatus reports whether s is one of the eight statuses.
func taskRunStatus(s string) bool {
	switch s {
	case TaskRunQueued, TaskRunRunning, TaskRunReady, TaskRunLanding, TaskRunLanded,
		TaskRunNeedsRebase, TaskRunNeedsDecision, TaskRunFailed:
		return true
	}
	return false
}

// taskRunCanMove is the state machine. A landed run is final. A run goes
// back to the queue only from where it stopped without a result: failed,
// needs_rebase or needs_decision. Everything else is the runner reporting
// where it is, and a runner may skip steps.
func taskRunCanMove(from, to string) bool {
	if from == to {
		return true
	}
	if from == TaskRunLanded || !taskRunStatus(to) {
		return false
	}
	if to == TaskRunQueued {
		return from == TaskRunFailed || from == TaskRunNeedsRebase || from == TaskRunNeedsDecision
	}
	if from == TaskRunFailed {
		return to == TaskRunRunning // a retry that a device took at once
	}
	return true
}

// taskRunTitle is the title a run gets when the request gave none: the
// first line of the message without its mentions.
func taskRunTitle(body string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	var words []string
	for _, w := range strings.Fields(line) {
		if strings.HasPrefix(w, "@") {
			continue
		}
		words = append(words, w)
	}
	title := clipText(strings.Join(words, " "), roomTitleMax)
	if title == "" {
		title = "Task"
	}
	return title
}

// ---------- The server's side ----------

const roomMessageColumns = `id, project_id, room_id, seq, author, display_name, author_kind, body, mentions_json, reply_to, task_run_id, created_at`

func scanRoomMessage(scan func(dest ...any) error) (RoomMessage, error) {
	var m RoomMessage
	var mentions string
	var at int64
	if err := scan(&m.ID, &m.ProjectID, &m.RoomID, &m.Seq, &m.Author, &m.DisplayName, &m.AuthorKind, &m.Body, &mentions, &m.ReplyTo, &m.TaskRunID, &at); err != nil {
		return RoomMessage{}, err
	}
	_ = json.Unmarshal([]byte(mentions), &m.Mentions)
	m.CreatedAt = time.UnixMilli(at).UTC()
	return m, nil
}

func scanRoomMessages(rows *sql.Rows) ([]RoomMessage, error) {
	defer rows.Close()
	out := []RoomMessage{}
	for rows.Next() {
		m, err := scanRoomMessage(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func saveRoomMessageTx(tx *sql.Tx, m RoomMessage) error {
	mentions, err := json.Marshal(append([]RoomMention{}, m.Mentions...))
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO project_room_messages (`+roomMessageColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ProjectID, m.RoomID, m.Seq, m.Author, m.DisplayName, m.AuthorKind, m.Body, string(mentions), m.ReplyTo, m.TaskRunID, m.CreatedAt.UnixMilli())
	return err
}

const taskRunColumns = `id, project_id, room_id, source_msg_id, source_msg_seq, title, prompt, requested_by, runner_node, status,
	work_item_id, claim_epoch, touches_json, overlap_json, summary, proposal_id, artifact_id, created_at, updated_at`

func scanTaskRun(scan func(dest ...any) error) (TaskRun, error) {
	var r TaskRun
	var touches, overlap string
	var created, updated int64
	if err := scan(&r.ID, &r.ProjectID, &r.RoomID, &r.SourceMsgID, &r.SourceMsgSeq, &r.Title, &r.Prompt, &r.RequestedBy, &r.RunnerNode, &r.Status,
		&r.WorkItemID, &r.ClaimEpoch, &touches, &overlap, &r.Summary, &r.ProposalID, &r.ArtifactID, &created, &updated); err != nil {
		return TaskRun{}, err
	}
	_ = json.Unmarshal([]byte(touches), &r.Touches)
	_ = json.Unmarshal([]byte(overlap), &r.OverlapWarnings)
	r.CreatedAt = time.UnixMilli(created).UTC()
	r.UpdatedAt = time.UnixMilli(updated).UTC()
	return r, nil
}

func scanTaskRuns(rows *sql.Rows) ([]TaskRun, error) {
	defer rows.Close()
	out := []TaskRun{}
	for rows.Next() {
		r, err := scanTaskRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func saveTaskRunTx(tx *sql.Tx, r TaskRun) error {
	touches, err := json.Marshal(append([]string{}, r.Touches...))
	if err != nil {
		return err
	}
	overlap, err := json.Marshal(append([]string{}, r.OverlapWarnings...))
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO project_task_runs (`+taskRunColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id, id) DO UPDATE SET room_id = excluded.room_id, source_msg_id = excluded.source_msg_id,
			source_msg_seq = excluded.source_msg_seq, title = excluded.title, prompt = excluded.prompt,
			requested_by = excluded.requested_by, runner_node = excluded.runner_node, status = excluded.status,
			work_item_id = excluded.work_item_id, claim_epoch = excluded.claim_epoch, touches_json = excluded.touches_json,
			overlap_json = excluded.overlap_json, summary = excluded.summary, proposal_id = excluded.proposal_id,
			artifact_id = excluded.artifact_id, updated_at = excluded.updated_at`,
		r.ID, r.ProjectID, r.RoomID, r.SourceMsgID, r.SourceMsgSeq, r.Title, r.Prompt, r.RequestedBy, r.RunnerNode, r.Status,
		r.WorkItemID, r.ClaimEpoch, string(touches), string(overlap), r.Summary, r.ProposalID, r.ArtifactID,
		r.CreatedAt.UnixMilli(), r.UpdatedAt.UnixMilli())
	return err
}

// heldBoardTx returns the claimed items of the project, for overlap
// warnings.
func heldBoardTx(tx *sql.Tx, pid string) ([]WorkItem, error) {
	rows, err := tx.Query(`SELECT `+workColumns+` FROM project_work_items WHERE project_id = ? AND status = 'claimed'`, pid)
	if err != nil {
		return nil, err
	}
	return scanWorkRows(rows)
}

// millis truncates a time to what the room tables keep.
func millis(t time.Time) time.Time { return time.UnixMilli(t.UnixMilli()).UTC() }

// RoomMessages returns messages of a room in the order they were written:
// those after afterSeq, or with afterSeq 0 the latest ones. roomID "" is the
// main room and AllRooms every room. limit is at most 500 (default 100).
func (s *Shared) RoomMessages(a Actor, pid, roomID string, afterSeq int64, limit int) ([]RoomMessage, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	normalized := strings.ToLower(strings.TrimSpace(roomID))
	if (a.guest != "" && normalized == AllRooms) || strings.HasPrefix(normalized, taskRoomPrefix) {
		return nil, ErrForbidden
	}
	if limit <= 0 {
		limit = roomListDefault
	}
	limit = min(limit, roomListMax)
	where, args := `project_id = ? AND room_id NOT LIKE 'task.%'`, []any{r.id}
	if strings.TrimSpace(roomID) != AllRooms {
		room, err := cleanRoomID(roomID)
		if err != nil {
			return nil, err
		}
		where += ` AND room_id = ?`
		args = append(args, room)
	}
	latest := afterSeq <= 0
	order := `ASC`
	if latest {
		order = `DESC`
	} else {
		where += ` AND seq > ?`
		args = append(args, afterSeq)
	}
	rows, err := s.db.Query(`SELECT `+roomMessageColumns+` FROM project_room_messages WHERE `+where+` ORDER BY seq `+order+` LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	out, err := scanRoomMessages(rows)
	if err != nil {
		return nil, err
	}
	if latest {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out, nil
}

// PostRoomMessage writes a message to a room. A viewer cannot. When the
// message mentions @agent and was not written by an agent, or SpawnTaskRun is
// set, a task run is queued in the same transaction; with a title or touched
// paths given the run also takes a work item on the claim board for
// TaskRunLease. Runs never wait for each other: what the new run's paths
// share with the items other people hold comes back as OverlapWarnings.
func (s *Shared) PostRoomMessage(a Actor, pid string, in RoomMessageInput) (RoomPostResult, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return RoomPostResult{}, err
	}
	room, err := cleanRoomID(in.RoomID)
	if err != nil {
		return RoomPostResult{}, err
	}
	body := strings.TrimSpace(strings.ReplaceAll(in.Body, "\x00", ""))
	if body == "" {
		return RoomPostResult{}, fmt.Errorf("%w: a message needs text", ErrInvalid)
	}
	if len(body) > roomBodyMax {
		return RoomPostResult{}, fmt.Errorf("%w: a message is at most %d bytes", ErrInvalid, roomBodyMax)
	}
	reply := strings.TrimSpace(in.ReplyTo)
	if reply != "" && !roomRefRE.MatchString(reply) {
		return RoomPostResult{}, fmt.Errorf("%w: invalid reply_to %q", ErrInvalid, reply)
	}
	kind := AuthorMember
	switch {
	case a.system:
		kind = AuthorSystem
	case a.guest != "":
		kind = AuthorGuest // a guest is never anything else
	case strings.EqualFold(strings.TrimSpace(in.AuthorKind), AuthorAgent):
		kind = AuthorAgent
	}
	now := s.now()
	msg := RoomMessage{
		ID: newItemID("msg", now), ProjectID: r.id, RoomID: room, Author: a.At(), DisplayName: a.Name(),
		AuthorKind: kind, Body: body, Mentions: ParseRoomMentions(body), ReplyTo: reply, CreatedAt: millis(now),
	}
	var run *TaskRun
	if strings.HasPrefix(room, taskRoomPrefix) {
		if a.guest != "" || a.system {
			return RoomPostResult{}, ErrForbidden
		}
		return RoomPostResult{}, ErrInvalid
	} else if in.SpawnTaskRun || (kind != AuthorAgent && mentionsAgent(msg.Mentions)) {
		title, err := cleanWorkTitle(in.TaskTitle)
		if err != nil {
			return RoomPostResult{}, err
		}
		touches, err := cleanTouches(in.Touches)
		if err != nil {
			return RoomPostResult{}, err
		}
		run = &TaskRun{
			ID: newItemID("run", now), ProjectID: r.id, RoomID: room, SourceMsgID: msg.ID, Title: title, Prompt: body,
			RequestedBy: a.At(), Status: TaskRunQueued, Touches: touches, CreatedAt: msg.CreatedAt, UpdatedAt: msg.CreatedAt,
		}
		if run.Title == "" {
			run.Title = taskRunTitle(body)
		}
		msg.TaskRunID = run.ID
	}
	if in.RestrictSession && (a.Guest() || a.system) {
		return RoomPostResult{}, ErrForbidden
	}
	if (in.RestrictSession && run == nil) || (!in.RestrictSession && len(in.SessionMembers) != 0) {
		return RoomPostResult{}, ErrInvalid
	}
	initial := sessionState{Creator: a.UID, Assignee: a.UID, Epoch: 1, Restricted: in.RestrictSession, Access: map[string]Role{}}
	for _, uid := range in.SessionMembers {
		if uid == a.UID {
			continue
		}
		role := s.activeMemberRole(r.id, uid)
		if role == "" {
			return RoomPostResult{}, ErrInvalid
		}
		initial.Access[uid] = RoleViewer
		if role.CanEdit() {
			initial.Access[uid] = RoleEditor
		}
	}
	claimed := false
	err = s.inTx(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) + 1 FROM project_room_messages WHERE project_id = ?`, r.id).Scan(&msg.Seq); err != nil {
			return err
		}
		if run != nil {
			run.SourceMsgSeq = msg.Seq
			if !a.Guest() && !a.system {
				if err := s.saveSession(tx, r.id, run.ID, initial); err != nil {
					return err
				}
			}
			if len(run.Touches) > 0 || strings.TrimSpace(in.TaskTitle) != "" {
				board, err := heldBoardTx(tx, r.id)
				if err != nil {
					return err
				}
				item := WorkItem{ID: newItemID("wi", now), ProjectID: r.id, Title: run.Title}
				res, err := claimWork(item, false, a.At(), taskRunThreadTag+run.ID, run.Touches, TaskRunLease, board, now)
				if err != nil {
					return err
				}
				if err := saveWorkTx(tx, res.Item); err != nil {
					return err
				}
				run.WorkItemID, run.ClaimEpoch, run.OverlapWarnings = res.Item.ID, res.Item.ClaimEpoch, res.OverlapWarnings
				claimed = true
			}
			if err := saveTaskRunTx(tx, *run); err != nil {
				return err
			}
		}
		return saveRoomMessageTx(tx, msg)
	})
	if err != nil {
		return RoomPostResult{}, err
	}
	s.notify(r, ChangeKindChat, uint64(msg.Seq))
	if run != nil {
		s.notify(r, ChangeKindTaskRuns, uint64(msg.Seq))
	}
	if claimed {
		s.notify(r, "claims", r.seq)
	}
	return RoomPostResult{Message: msg, TaskRun: run}, nil
}

// TaskRuns returns the project's task runs, oldest first (the latest 500).
func (s *Shared) TaskRuns(a Actor, pid string) ([]TaskRun, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT `+taskRunColumns+` FROM project_task_runs WHERE project_id = ? ORDER BY created_at DESC, source_msg_seq DESC, id DESC LIMIT ?`, r.id, taskRunListMax)
	if err != nil {
		return nil, err
	}
	out, err := scanTaskRuns(rows)
	if err != nil {
		return nil, err
	}
	if !a.Guest() && !a.system && len(out) > 0 {
		if err := s.projectAssignees(r.id, a.UID, role, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// UpdateTaskRun moves a run through its states and records what the runner
// reports. A viewer cannot.
//
// A run with a work item keeps its lease alive with every update. Landing is
// where the lease counts: a run moves to "landed" only while its item is
// still claimed under the epoch the run took and the lease has not run out;
// the item is then released as done. When somebody else took the item, or
// the lease ran out, the run becomes "needs_rebase" instead, and that is
// what the answer says: no error, a different status. A failed run gives its
// item back to the board.
func (s *Shared) UpdateTaskRun(a Actor, pid, runID string, in TaskRunUpdate) (TaskRun, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needEdit)
	if err != nil {
		return TaskRun{}, err
	}
	runID = strings.TrimSpace(runID)
	if !roomRefRE.MatchString(runID) {
		return TaskRun{}, fmt.Errorf("%w: task run %q", ErrNotFound, runID)
	}
	to := strings.ToLower(strings.TrimSpace(in.Status))
	if to != "" && !taskRunStatus(to) {
		return TaskRun{}, fmt.Errorf("%w: unknown task run status %q", ErrInvalid, in.Status)
	}
	var touches []string
	if in.Touches != nil {
		if touches, err = cleanTouches(in.Touches); err != nil {
			return TaskRun{}, err
		}
	}
	now := s.now()
	var out TaskRun
	boardChanged := false
	err = s.inTx(func(tx *sql.Tx) error {
		cur, err := scanTaskRun(tx.QueryRow(`SELECT `+taskRunColumns+` FROM project_task_runs WHERE project_id = ? AND id = ?`, r.id, runID).Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: task run %s", ErrNotFound, runID)
		}
		if err != nil {
			return err
		}
		from := cur.Status
		if in.StartIfQueued && (from != TaskRunQueued || to != TaskRunRunning) {
			return fmt.Errorf("%w: task is no longer queued", ErrInvalid)
		}
		st, err := loadSession(tx, r.id, cur.ID)
		if err != nil {
			return err
		}
		if !st.effective(a.UID, role).CanEdit() || (st.Runner != "" && !st.executor(a)) {
			return ErrForbidden
		}
		if in.StartIfQueued || st.Runner != "" {
			if a.Guest() || a.system {
				return ErrForbidden
			}
			in.RunnerNode = a.At()
		}
		if to == "" {
			to = from
		}
		if !taskRunCanMove(from, to) {
			return fmt.Errorf("%w: a %s task run cannot become %s", ErrInvalid, from, to)
		}
		if v := strings.TrimSpace(in.RunnerNode); v != "" {
			cur.RunnerNode = clipText(oneLine(v), 120)
		}
		if v := strings.TrimSpace(in.Summary); v != "" {
			cur.Summary = clipText(v, roomSummaryMax)
		}
		if v := strings.TrimSpace(in.ProposalID); v != "" {
			cur.ProposalID = clipText(oneLine(v), 120)
		}
		if v := strings.TrimSpace(in.ArtifactID); v != "" {
			cur.ArtifactID = clipText(oneLine(v), 120)
		}
		if in.Touches != nil {
			cur.Touches = touches
		}

		if cur.WorkItemID != "" && from != TaskRunLanded {
			item, exists, err := workTx(tx, r.id, cur.WorkItemID)
			if err != nil {
				return err
			}
			thread := taskRunThreadTag + cur.ID
			// The run's claim stands while the item is claimed for this run
			// under the epoch the run took, and the runner agrees.
			mine := exists && item.Status == WorkClaimed && item.ThreadID == thread && item.ClaimEpoch == cur.ClaimEpoch &&
				(in.ClaimEpoch == 0 || in.ClaimEpoch == cur.ClaimEpoch)
			switch {
			case to == TaskRunLanded:
				if !mine || !item.Held(now) {
					to = TaskRunNeedsRebase
					break
				}
				setWorkStatus(&item, WorkDone)
				stampWork(&item, true, now)
				if err := saveWorkTx(tx, item); err != nil {
					return err
				}
				boardChanged = true
			case to == TaskRunFailed:
				if mine {
					setWorkStatus(&item, WorkOpen)
					stampWork(&item, true, now)
					if err := saveWorkTx(tx, item); err != nil {
						return err
					}
					boardChanged = true
				}
			case to == TaskRunNeedsRebase:
				// The runner found out by itself; the board is not touched.
			case mine:
				// A sign of life: the lease starts over.
				if in.Touches != nil {
					item.Touches = touches
				}
				item.LeaseUntil = now.Add(TaskRunLease).UTC().Truncate(time.Second)
				stampWork(&item, true, now)
				if err := saveWorkTx(tx, item); err != nil {
					return err
				}
				boardChanged = true
			case (to == TaskRunQueued || to == TaskRunRunning) &&
				(from == TaskRunNeedsRebase || from == TaskRunFailed || from == TaskRunNeedsDecision):
				// Starting over: take the item again, unless it is somebody
				// else's now.
				if !exists {
					item.Title = cur.Title
				}
				board, err := heldBoardTx(tx, r.id)
				if err != nil {
					return err
				}
				by := cur.RequestedBy
				if by == "" {
					by = a.At()
				}
				if item.Held(now) && item.ThreadID != thread {
					return fmt.Errorf("%w: work item %s of this task run is now held by %s", ErrInvalid, item.ID, item.ClaimedBy)
				}
				if item.Held(now) {
					// Held under another member's name for this same run
					// cannot happen; under the same name it is a renewal.
					by = item.ClaimedBy
				}
				res, err := claimWork(item, exists, by, thread, cur.Touches, TaskRunLease, board, now)
				if err != nil {
					return err
				}
				if res.Conflict {
					return fmt.Errorf("%w: work item %s of this task run is now held by %s", ErrInvalid, item.ID, res.Holder)
				}
				if err := saveWorkTx(tx, res.Item); err != nil {
					return err
				}
				cur.ClaimEpoch, cur.OverlapWarnings = res.Item.ClaimEpoch, res.OverlapWarnings
				boardChanged = true
			default:
				// The claim is gone while the run was still at work.
				to = TaskRunNeedsRebase
			}
		}
		if in.StartIfQueued && to == TaskRunRunning {
			st.Runner = a.UID
			st.Device = a.DeviceID
			st.revoke()
			if err = s.saveSession(tx, r.id, cur.ID, st); err != nil {
				return err
			}
		}
		cur.Status = to
		cur.UpdatedAt = millis(now)
		out = cur
		return saveTaskRunTx(tx, cur)
	})
	if err != nil {
		return TaskRun{}, err
	}
	s.notify(r, ChangeKindTaskRuns, r.seq)
	if boardChanged {
		s.notify(r, "claims", r.seq)
	}
	return out, nil
}

// ---------- The device's side ----------

func roomQuery(roomID string, afterSeq int64, limit int) string {
	q := url.Values{}
	if roomID = strings.TrimSpace(roomID); roomID != "" {
		q.Set("room", roomID)
	}
	if afterSeq > 0 {
		q.Set("after", strconv.FormatInt(afterSeq, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

// RoomMessages returns the messages of a project room after afterSeq, or the
// latest ones with afterSeq 0.
func (c *Client) RoomMessages(ctx context.Context, projectID, roomID string, afterSeq int64, limit int) ([]RoomMessage, error) {
	var res RoomMessagesResponse
	err := c.call(ctx, http.MethodGet, projectPath(projectID, "chat")+roomQuery(roomID, afterSeq, limit), nil, &res)
	return res.Messages, err
}

// PostRoomMessage writes a message to a project room.
func (c *Client) PostRoomMessage(ctx context.Context, projectID string, in RoomMessageInput) (RoomPostResult, error) {
	var out RoomPostResult
	// Older servers ignore unknown JSON keys. Use a distinct route so a
	// restricted session can never be silently created as project-wide.
	path := projectPath(projectID, "chat")
	if in.RestrictSession || len(in.SessionMembers) != 0 {
		path += "/restricted"
	}
	err := c.call(ctx, http.MethodPost, path, in, &out)
	return out, err
}

// TaskRuns returns the task runs of a project.
func (c *Client) TaskRuns(ctx context.Context, projectID string) ([]TaskRun, error) {
	var res TaskRunsResponse
	err := c.call(ctx, http.MethodGet, projectPath(projectID, "task-runs"), nil, &res)
	return res.TaskRuns, err
}

// UpdateTaskRun moves a task run through its states.
func (c *Client) UpdateTaskRun(ctx context.Context, projectID, runID string, in TaskRunUpdate) (TaskRun, error) {
	var out TaskRun
	err := c.call(ctx, http.MethodPatch, projectPath(projectID, "task-runs", url.PathEscape(strings.TrimSpace(runID))), in, &out)
	return out, err
}

// roomClient returns the client of the server a Team Project lives on.
func (t *Team) roomClient(projectID string) (string, *Client, error) {
	slug := t.mem.ResolveProjectAlias(projectID)
	if !TeamProjectID(slug) {
		return "", nil, fmt.Errorf("%w: %s", ErrLocalOnly, projectID)
	}
	c, err := t.clientOf(slug)
	return slug, c, err
}

// RoomMessages returns the messages of a Team Project's room, from the
// server the project lives on.
func (t *Team) RoomMessages(ctx context.Context, projectID, roomID string, afterSeq int64, limit int) ([]RoomMessage, error) {
	slug, c, err := t.roomClient(projectID)
	if err != nil {
		return nil, err
	}
	out, err := c.RoomMessages(ctx, slug, roomID, afterSeq, limit)
	return out, t.noteFor(slug, err)
}

// PostRoomMessage writes a message to a Team Project's room.
func (t *Team) PostRoomMessage(ctx context.Context, projectID string, in RoomMessageInput) (RoomPostResult, error) {
	slug, c, err := t.roomClient(projectID)
	if err != nil {
		return RoomPostResult{}, err
	}
	out, err := c.PostRoomMessage(ctx, slug, in)
	return out, t.noteFor(slug, err)
}

// TaskRuns returns the task runs of a Team Project.
func (t *Team) TaskRuns(ctx context.Context, projectID string) ([]TaskRun, error) {
	slug, c, err := t.roomClient(projectID)
	if err != nil {
		return nil, err
	}
	out, err := c.TaskRuns(ctx, slug)
	return out, t.noteFor(slug, err)
}

// UpdateTaskRun moves a task run of a Team Project through its states.
func (t *Team) UpdateTaskRun(ctx context.Context, projectID, runID string, in TaskRunUpdate) (TaskRun, error) {
	slug, c, err := t.roomClient(projectID)
	if err != nil {
		return TaskRun{}, err
	}
	out, err := c.UpdateTaskRun(ctx, slug, runID, in)
	return out, t.noteFor(slug, err)
}
