package botroom

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	_ "modernc.org/sqlite"
)

const vaultFTSSchema = `
CREATE TABLE IF NOT EXISTS own_chat_messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	bot_id TEXT NOT NULL,
	part_num INTEGER NOT NULL DEFAULT 1,
	session_id TEXT NOT NULL DEFAULT '',
	call_id TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL,
	content TEXT NOT NULL,
	search_text TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_own_bot_id ON own_chat_messages(bot_id, id);
CREATE INDEX IF NOT EXISTS idx_own_bot_part ON own_chat_messages(bot_id, part_num, id);
CREATE INDEX IF NOT EXISTS idx_own_call ON own_chat_messages(bot_id, call_id);

CREATE VIRTUAL TABLE IF NOT EXISTS own_chat_fts USING fts5(
	search_text,
	content='own_chat_messages',
	content_rowid='id',
	tokenize='unicode61'
);
CREATE TRIGGER IF NOT EXISTS own_ai AFTER INSERT ON own_chat_messages BEGIN
	INSERT INTO own_chat_fts(rowid, search_text) VALUES (new.id, new.search_text);
END;

CREATE TABLE IF NOT EXISTS group_chat_messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	group_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	sender_id TEXT NOT NULL,
	sender_name TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT 'visible',
	call_id TEXT NOT NULL DEFAULT '',
	content TEXT NOT NULL,
	search_text TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	UNIQUE(group_id, seq)
);
CREATE INDEX IF NOT EXISTS idx_grp_seq ON group_chat_messages(group_id, seq);

CREATE VIRTUAL TABLE IF NOT EXISTS group_chat_fts USING fts5(
	search_text,
	content='group_chat_messages',
	content_rowid='id',
	tokenize='unicode61'
);
CREATE TRIGGER IF NOT EXISTS grp_ai AFTER INSERT ON group_chat_messages BEGIN
	INSERT INTO group_chat_fts(rowid, search_text) VALUES (new.id, new.search_text);
END;
`

// OwnChatHit represents one message retrieved via read_own_chat across segments.
type OwnChatHit struct {
	ID        int64  `json:"id"`
	BotID     string `json:"bot_id"`
	PartNum   int    `json:"part_num"`
	SessionID string `json:"session_id,omitempty"`
	CallID    string `json:"call_id,omitempty"`
	Role      string `json:"role"`
	Content   string `json:"content"`
	CreatedAt int64  `json:"created_at"`
}

// OwnChatOverview summarizes a Bot's archived + active private segments.
type OwnChatOverview struct {
	BotID         string         `json:"bot_id"`
	TotalMessages int            `json:"total_messages"`
	PartCounts    map[int]int    `json:"part_counts"`
	Hits          []OwnChatHit   `json:"hits,omitempty"`
}

// ReadOwnChatRequest queries a Bot's own private chat archive across all Segments.
type ReadOwnChatRequest struct {
	CallerBotID string // trusted host-injected Bot ID (never reads other bots!)
	Mode        string // "overview" | "query" | "browse" | "around" | "call_id"
	Query       string
	PartNum     int
	CenterID    int64
	CallID      string
	Limit       int
}

// GroupChatHit represents one message retrieved via read_group_chat.
type GroupChatHit struct {
	GroupID    string `json:"group_id"`
	Seq        int64  `json:"seq"`
	SenderID   string `json:"sender_id"`
	SenderName string `json:"sender_name,omitempty"`
	Kind       string `json:"kind"`
	CallID     string `json:"call_id,omitempty"`
	Content    string `json:"content"`
	CreatedAt  int64  `json:"created_at"`
}

// GroupChatOverview summarizes or returns search hits from a group ledger.
type GroupChatOverview struct {
	GroupID       string         `json:"group_id"`
	TotalMessages int            `json:"total_messages"`
	LatestSeq     int64          `json:"latest_seq"`
	Hits          []GroupChatHit `json:"hits,omitempty"`
}

// ReadGroupChatRequest queries a group's discussion ledger via FTS5.
type ReadGroupChatRequest struct {
	GroupID   string
	Mode      string // "overview" | "query" | "recent" | "around"
	Query     string
	AroundSeq int64
	Limit     int
}

// VaultFTS manages the pure-Go SQLite FTS5 cross-vault retrieval index.
type VaultFTS struct {
	mu sync.Mutex
	db *sql.DB
}

// OpenVaultFTS opens or initializes the SQLite FTS5 index at dbPath.
func OpenVaultFTS(dbPath string) (*VaultFTS, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(3000)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(vaultFTSSchema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &VaultFTS{db: db}, nil
}

// Close closes the FTS5 SQLite database.
func (v *VaultFTS) Close() error {
	if v == nil || v.db == nil {
		return nil
	}
	return v.db.Close()
}

// RecordOwnChat indexes one private-chat turn (including partNum & optional callID)
// so the Bot can pull historical memory across rolled-over Segments via read_own_chat.
func (v *VaultFTS) RecordOwnChat(botID, sessionID string, partNum int, callID, role, content string) (int64, error) {
	if v == nil || v.db == nil {
		return 0, nil
	}
	bid := strings.TrimSpace(botID)
	txt := strings.TrimSpace(content)
	if bid == "" || txt == "" {
		return 0, nil
	}
	if partNum <= 0 {
		partNum = 1
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	res, err := v.db.Exec(`
		INSERT INTO own_chat_messages (bot_id, part_num, session_id, call_id, role, content, search_text, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		bid, partNum, strings.TrimSpace(sessionID), strings.TrimSpace(callID),
		strings.TrimSpace(role), txt, buildCJKSearchText(txt), time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// RecordGroupEntry indexes one non-PASS group ledger entry into FTS5.
func (v *VaultFTS) RecordGroupEntry(e LedgerEntry) error {
	if v == nil || v.db == nil || e.SuppressedPass || strings.TrimSpace(e.Text) == "" {
		return nil
	}
	callID := ""
	if len(e.CallIDs) > 0 {
		callID = e.CallIDs[0]
	}
	ts := e.CreatedAt.UnixMilli()
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	_, err := v.db.Exec(`
		INSERT OR IGNORE INTO group_chat_messages (group_id, seq, sender_id, sender_name, kind, call_id, content, search_text, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.RoomID, e.Seq, e.SenderID, e.SenderName, string(e.Kind), callID,
		e.Text, buildCJKSearchText(e.SenderName+" "+e.Text), ts)
	return err
}

// ReadOwnChat executes cross-segment private chat retrieval strictly scoped to req.CallerBotID.
func (v *VaultFTS) ReadOwnChat(req ReadOwnChatRequest) (OwnChatOverview, error) {
	bid := strings.TrimSpace(req.CallerBotID)
	if bid == "" {
		return OwnChatOverview{}, errors.New("caller_bot_id is required")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 8
	}
	if limit > 50 {
		limit = 50
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if strings.TrimSpace(req.Query) != "" {
			mode = "query"
		} else {
			mode = "overview"
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	out := OwnChatOverview{
		BotID:      bid,
		PartCounts: map[int]int{},
	}
	pRows, err := v.db.Query(`SELECT part_num, COUNT(*) FROM own_chat_messages WHERE bot_id = ? GROUP BY part_num`, bid)
	if err == nil {
		for pRows.Next() {
			var p, c int
			if pRows.Scan(&p, &c) == nil {
				out.PartCounts[p] = c
				out.TotalMessages += c
			}
		}
		pRows.Close()
	}

	var rows *sql.Rows
	switch mode {
	case "overview":
		rows, err = v.db.Query(`
			SELECT id, bot_id, part_num, session_id, call_id, role, content, created_at
			FROM own_chat_messages WHERE bot_id = ? ORDER BY id DESC LIMIT ?`, bid, limit)

	case "browse":
		if req.PartNum > 0 {
			rows, err = v.db.Query(`
				SELECT id, bot_id, part_num, session_id, call_id, role, content, created_at
				FROM own_chat_messages WHERE bot_id = ? AND part_num = ? ORDER BY id ASC LIMIT ?`,
				bid, req.PartNum, limit)
		} else {
			rows, err = v.db.Query(`
				SELECT id, bot_id, part_num, session_id, call_id, role, content, created_at
				FROM own_chat_messages WHERE bot_id = ? ORDER BY id DESC LIMIT ?`, bid, limit)
		}

	case "around":
		half := max(1, limit/2)
		rows, err = v.db.Query(`
			SELECT id, bot_id, part_num, session_id, call_id, role, content, created_at
			FROM own_chat_messages
			WHERE bot_id = ? AND id BETWEEN ? AND ?
			ORDER BY id ASC`, bid, req.CenterID-int64(half), req.CenterID+int64(half))

	case "call_id":
		rows, err = v.db.Query(`
			SELECT id, bot_id, part_num, session_id, call_id, role, content, created_at
			FROM own_chat_messages WHERE bot_id = ? AND call_id = ? ORDER BY id ASC LIMIT ?`,
			bid, strings.TrimSpace(req.CallID), limit)

	case "query":
		ftsQ := buildFTS5Query(req.Query)
		if ftsQ == "" {
			return out, nil
		}
		rows, err = v.db.Query(`
			SELECT m.id, m.bot_id, m.part_num, m.session_id, m.call_id, m.role, m.content, m.created_at
			FROM own_chat_fts f
			JOIN own_chat_messages m ON m.id = f.rowid
			WHERE own_chat_fts MATCH ? AND m.bot_id = ?
			ORDER BY bm25(own_chat_fts) ASC, m.id DESC
			LIMIT ?`, ftsQ, bid, limit)
	default:
		return out, fmt.Errorf("unknown read_own_chat mode %q", req.Mode)
	}
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var h OwnChatHit
		if err := rows.Scan(&h.ID, &h.BotID, &h.PartNum, &h.SessionID, &h.CallID, &h.Role, &h.Content, &h.CreatedAt); err == nil {
			out.Hits = append(out.Hits, h)
		}
	}
	return out, nil
}

// ReadGroupChat executes FTS5 search or window browsing on a group ledger.
func (v *VaultFTS) ReadGroupChat(req ReadGroupChatRequest) (GroupChatOverview, error) {
	gid := strings.TrimSpace(req.GroupID)
	if gid == "" {
		return GroupChatOverview{}, errors.New("group_id is required")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 12
	}
	if limit > 50 {
		limit = 50
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if strings.TrimSpace(req.Query) != "" {
			mode = "query"
		} else {
			mode = "recent"
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	out := GroupChatOverview{GroupID: gid}
	_ = v.db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(seq), 0) FROM group_chat_messages WHERE group_id = ?`, gid).
		Scan(&out.TotalMessages, &out.LatestSeq)

	var (
		rows *sql.Rows
		err  error
	)
	switch mode {
	case "overview", "recent":
		rows, err = v.db.Query(`
			SELECT group_id, seq, sender_id, sender_name, kind, call_id, content, created_at
			FROM group_chat_messages WHERE group_id = ? ORDER BY seq DESC LIMIT ?`, gid, limit)

	case "around":
		half := int64(max(1, limit/2))
		rows, err = v.db.Query(`
			SELECT group_id, seq, sender_id, sender_name, kind, call_id, content, created_at
			FROM group_chat_messages
			WHERE group_id = ? AND seq BETWEEN ? AND ?
			ORDER BY seq ASC`, gid, req.AroundSeq-half, req.AroundSeq+half)

	case "query":
		ftsQ := buildFTS5Query(req.Query)
		if ftsQ == "" {
			return out, nil
		}
		rows, err = v.db.Query(`
			SELECT m.group_id, m.seq, m.sender_id, m.sender_name, m.kind, m.call_id, m.content, m.created_at
			FROM group_chat_fts f
			JOIN group_chat_messages m ON m.id = f.rowid
			WHERE group_chat_fts MATCH ? AND m.group_id = ?
			ORDER BY bm25(group_chat_fts) ASC, m.seq DESC
			LIMIT ?`, ftsQ, gid, limit)
	default:
		return out, fmt.Errorf("unknown read_group_chat mode %q", req.Mode)
	}
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var h GroupChatHit
		if err := rows.Scan(&h.GroupID, &h.Seq, &h.SenderID, &h.SenderName, &h.Kind, &h.CallID, &h.Content, &h.CreatedAt); err == nil {
			out.Hits = append(out.Hits, h)
		}
	}
	return out, nil
}

// buildCJKSearchText spaces individual CJK ideographs alongside ASCII tokens so
// SQLite unicode61 FTS5 matches Chinese phrases accurately without CGO ICU.
func buildCJKSearchText(s string) string {
	var sb strings.Builder
	sb.Grow(len(s) * 2)
	for _, r := range strings.ToLower(s) {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			sb.WriteByte(' ')
			sb.WriteRune(r)
			sb.WriteByte(' ')
		} else if unicode.IsLetter(r) || unicode.IsNumber(r) {
			sb.WriteRune(r)
		} else {
			sb.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(sb.String()), " ")
}

func buildFTS5Query(raw string) string {
	tokens := strings.Fields(buildCJKSearchText(raw))
	if len(tokens) == 0 {
		return ""
	}
	if len(tokens) > 16 {
		tokens = tokens[:16]
	}
	quoted := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		quoted = append(quoted, `"`+strings.ReplaceAll(tok, `"`, "")+`"`)
	}
	return strings.Join(quoted, " AND ")
}
