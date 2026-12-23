package botcoord

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// defaultOriginSession is where calls belong that do not say which
// conversation they came from, as those written before the column existed.
const defaultOriginSession = "main"

// maxHandoffBytes bounds what ReadHandoff loads for display.
const maxHandoffBytes = 1 << 20

// migrateOriginSession adds calls.origin_session to a database that an older
// version created without it. The routing trigger guards it afterwards too.
func migrateOriginSession(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('calls') WHERE name = 'origin_session'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE calls ADD COLUMN origin_session TEXT NOT NULL DEFAULT 'main'`); err != nil {
			return err
		}
	}
	_, err := db.Exec(`
		CREATE TRIGGER IF NOT EXISTS trg_calls_immutable_origin
		BEFORE UPDATE ON calls
		WHEN OLD.origin_session != NEW.origin_session
		BEGIN
			SELECT RAISE(ABORT, 'immutable call origin cannot be modified');
		END`)
	return err
}

// Revision counts the changes to calls and their messages, so a view can tell
// from one atomic load whether what it cached is still current.
func (c *Coordinator) Revision() uint64 {
	if c == nil {
		return 0
	}
	return c.revision.Load()
}

// SetOnChange registers fn to run after a call is dispatched, revised or
// settled. It runs on the goroutine that made the change, without the lock.
func (c *Coordinator) SetOnChange(fn func()) {
	if fn == nil {
		c.onChange.Store(nil)
		return
	}
	c.onChange.Store(&fn)
}

func (c *Coordinator) changed(did bool) {
	if !did {
		return
	}
	c.revision.Add(1)
	if fn := c.onChange.Load(); fn != nil {
		(*fn)()
	}
}

// ExchangeKind says which side of a call a message is.
type ExchangeKind string

const (
	ExchangeRequest ExchangeKind = "request"
	ExchangeRevise  ExchangeKind = "revise"
	ExchangeReply   ExchangeKind = "reply"
)

// Exchange is one message between two Bots, read back from calls and inbox.
type Exchange struct {
	ID            string
	CallID        string // empty for a revision, which has no call of its own
	Kind          ExchangeKind
	FromBotID     string
	ToBotID       string
	OriginSession string // the caller's conversation, also on replies
	Status        string // of the call: "open" | "done" | "failed" | "stopped"
	Text          string // the preview when ResultRef is set
	ResultRef     string // the file with the full reply, see ReadHandoff
	At            int64  // Unix milliseconds
}

// ListExchanges returns the messages of the latest limit direct calls and
// revisions, oldest first. Calls inside a group stay in that group's ledger.
func (c *Coordinator) ListExchanges(limit int) ([]Exchange, error) {
	if c == nil || c.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 500
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	type callRow struct {
		id, work, caller, callee, origin, status string
		at                                       int64
	}
	var (
		calls []callRow
		out   []Exchange
	)
	rows, err := c.db.Query(`
		SELECT c.call_id, c.child_work_id, c.caller_bot_id, c.callee_bot_id, c.origin_session, c.status,
		       c.result_summary, c.result_ref, c.created_at, c.settled_at,
		       COALESCE(w.goal_text, ''), COALESCE(i.payload_json, '')
		FROM calls c
		LEFT JOIN works w ON w.work_id = c.child_work_id
		LEFT JOIN inbox i ON i.work_id = c.child_work_id AND i.call_id = c.call_id AND i.kind = 'request'
		WHERE COALESCE(w.room_id, '') = ''
		ORDER BY c.created_at DESC, c.rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var (
			r                          callRow
			summary, ref, goal, params string
			settledAt                  int64
		)
		if err := rows.Scan(&r.id, &r.work, &r.caller, &r.callee, &r.origin, &r.status,
			&summary, &ref, &r.at, &settledAt, &goal, &params); err != nil {
			rows.Close()
			return nil, err
		}
		calls = append(calls, r)
		// Newest first here and reversed below, so the reply goes in before its request.
		if r.status != "open" {
			out = append(out, Exchange{
				ID: "res:" + r.id, CallID: r.id, Kind: ExchangeReply,
				FromBotID: r.callee, ToBotID: r.caller, OriginSession: r.origin, Status: r.status,
				Text: handoffPreview(summary, ref), ResultRef: ref, At: settledAt,
			})
		}
		text, _ := requestText(params)
		if text == "" {
			text = goal
		}
		out = append(out, Exchange{
			ID: "req:" + r.id, CallID: r.id, Kind: ExchangeRequest,
			FromBotID: r.caller, ToBotID: r.callee, OriginSession: r.origin, Status: r.status,
			Text: text, At: r.at,
		})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}

	slices.Reverse(out)

	var revisions []Exchange
	rows, err = c.db.Query(`
		SELECT i.dedup_key, i.work_id, i.from_bot_id, w.bot_id, i.payload_json, i.created_at
		FROM inbox i JOIN works w ON w.work_id = i.work_id
		WHERE i.kind = 'revise' AND w.room_id = ''
		ORDER BY i.created_at DESC, i.seq DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key, work, params string
		x := Exchange{Kind: ExchangeRevise, Status: "done"}
		if err := rows.Scan(&key, &work, &x.FromBotID, &x.ToBotID, &params, &x.At); err != nil {
			rows.Close()
			return nil, err
		}
		x.ID = "rev:" + key
		x.Text, x.OriginSession = requestText(params)
		// calls is newest first: the first match is the call it was added to.
		if i := slices.IndexFunc(calls, func(r callRow) bool {
			return r.work == work && r.caller == x.FromBotID && r.at <= x.At
		}); i >= 0 {
			x.Status = calls[i].status
		}
		revisions = append(revisions, x)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}

	slices.Reverse(revisions)
	out = append(out, revisions...)
	slices.SortStableFunc(out, func(a, b Exchange) int {
		switch {
		case a.At < b.At:
			return -1
		case a.At > b.At:
			return 1
		}
		return 0
	})
	return out, nil
}

func requestText(payloadJSON string) (text, origin string) {
	var p struct {
		Goal    string `json:"goal"`
		Context string `json:"context"`
		Origin  string `json:"origin_session"`
	}
	_ = json.Unmarshal([]byte(payloadJSON), &p)
	text = strings.TrimSpace(p.Goal)
	if ctx := strings.TrimSpace(p.Context); ctx != "" {
		text += "\n\n" + ctx
	}
	if p.Origin == "" {
		p.Origin = defaultOriginSession
	}
	return text, p.Origin
}

// handoffPreview drops the pointer that spillResultIfNeeded writes for the
// model after the preview.
func handoffPreview(summary, ref string) string {
	if ref == "" {
		return summary
	}
	if i := strings.LastIndex(summary, spillMarker); i >= 0 {
		return strings.TrimSpace(summary[:i])
	}
	return summary
}

// ReadHandoff loads the full text of a spilled result. Only files that this
// Coordinator wrote to its own hand-off directory can be read.
func (c *Coordinator) ReadHandoff(ref string) (string, error) {
	path := filepath.Join(c.handoffDir, filepath.Base(ref))
	if ref == "" || filepath.Clean(ref) != path || filepath.Ext(path) != ".txt" {
		return "", errors.New("not a hand-off result")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxHandoffBytes))
	return strings.ToValidUTF8(string(raw), ""), err
}

// MarkResultsRead records that the caller already holds the results of
// callIDs, as when its tool call waited for them.
func (c *Coordinator) MarkResultsRead(callIDs []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UnixMilli()
	for _, id := range callIDs {
		if _, err := c.db.Exec(`UPDATE inbox SET read_at = ? WHERE dedup_key = ? AND read_at = 0`, now, resultKey(id)); err != nil {
			return err
		}
	}
	return nil
}

// RequeueUnread wakes the callers of callIDs once more when a result is still
// unread and nothing else holds them up. It reports whether it woke any.
func (c *Coordinator) RequeueUnread(callIDs []string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tx, err := c.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	woke := false
	now := time.Now().UnixMilli()
	for _, id := range callIDs {
		var workID, botID, addr string
		err := tx.QueryRow(`
			SELECT w.work_id, w.bot_id, c.return_address
			FROM inbox i
			JOIN calls c ON c.call_id = i.call_id
			JOIN works w ON w.work_id = i.work_id
			WHERE i.dedup_key = ? AND i.read_at = 0
			  AND w.status NOT IN ('paused','done','failed','stopped')
			  AND NOT EXISTS (
			      SELECT 1 FROM waits x WHERE x.work_id = w.work_id AND x.required = 1 AND x.status = 'open')`,
			resultKey(id)).Scan(&workID, &botID, &addr)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(`UPDATE works SET status = 'queued', updated_at = ? WHERE work_id = ? AND status = 'idle'`, now, workID); err != nil {
			return false, err
		}
		if err := enqueueReadyTx(tx, workID, botID, addr, PriorityCoordReceipt, "barrier_resolved", now); err != nil {
			return false, err
		}
		woke = true
	}
	return woke, tx.Commit()
}

func resultKey(callID string) string { return "res:" + strings.TrimSpace(callID) }
