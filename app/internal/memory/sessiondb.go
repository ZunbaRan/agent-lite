package memory

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	_ "modernc.org/sqlite"
)

// SessionLogEntry is one persisted user or assistant turn recorded in state.db
// for instant ~20ms FTS5 session_search across Main Chat and Side Chats.
type SessionLogEntry struct {
	ID            int64     `json:"id,omitempty"`
	SessionID     string    `json:"session_id"`
	SessionKind   string    `json:"session_kind"` // "main" | "side"
	SessionTitle  string    `json:"session_title,omitempty"`
	BoundProjects []string  `json:"bound_projects,omitempty"`
	Promoted      bool      `json:"promoted,omitempty"`
	Role          string    `json:"role"` // "user" | "assistant"
	Content       string    `json:"content"`
	CreatedAt     time.Time `json:"created_at"`
}

// SessionSearchOpts filters FTS5 session_search queries.
type SessionSearchOpts struct {
	SessionKind     string   // optional: "" (all) | "main" | "side"
	SessionID       string   // optional: filter to one session
	Project         string   // optional: filter to sessions mounted to this project
	ExcludeProjects []string // optional: exclude messages/sessions bound to any of these projects (e.g. isolated projects)
	Limit           int      // default 8
	Window          int      // surrounding messages before/after hit (0 = none)
}

// SessionSearchHit is one FTS5 search hit with provenance tags so the Agent
// explicitly distinguishes Main Chat facts from unpromoted Side Chat drafts.
type SessionSearchHit struct {
	MessageID     int64     `json:"message_id"`
	SessionID     string    `json:"session_id"`
	SessionKind   string    `json:"session_kind"` // "main" | "side"
	SessionTitle  string    `json:"session_title,omitempty"`
	BoundProjects []string  `json:"bound_projects,omitempty"`
	Promoted      bool      `json:"promoted"`
	Role          string    `json:"role"`
	Content       string    `json:"content"`
	Before        []string  `json:"before,omitempty"`
	After         []string  `json:"after,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	Advisory      string    `json:"advisory,omitempty"`
}

// SessionDB manages the pure-Go SQLite FTS5 verbatim archive (<workspace>/state.db).
type SessionDB struct {
	path string
	db   *sql.DB
	mu   sync.Mutex
}

// OpenSessionDB opens or creates the SQLite FTS5 archive at path.
func OpenSessionDB(path string) (*SessionDB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(3000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // serialized SQLite writes, zero SQLITE_BUSY flakiness
	s := &SessionDB{path: path, db: db}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite database.
func (s *SessionDB) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path returns the filesystem path of state.db.
func (s *SessionDB) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

func (s *SessionDB) initSchema() error {
	const ddl = `
CREATE TABLE IF NOT EXISTS session_messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL,
	session_kind TEXT NOT NULL DEFAULT 'main',
	session_title TEXT NOT NULL DEFAULT '',
	bound_projects TEXT NOT NULL DEFAULT '',
	promoted INTEGER NOT NULL DEFAULT 0,
	role TEXT NOT NULL,
	content TEXT NOT NULL,
	search_text TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sm_session_id ON session_messages(session_id, id);
CREATE INDEX IF NOT EXISTS idx_sm_kind ON session_messages(session_kind);
CREATE VIRTUAL TABLE IF NOT EXISTS session_messages_fts USING fts5(
	search_text,
	content='session_messages',
	content_rowid='id',
	tokenize='unicode61'
);
CREATE TRIGGER IF NOT EXISTS sm_ai AFTER INSERT ON session_messages BEGIN
	INSERT INTO session_messages_fts(rowid, search_text) VALUES (new.id, new.search_text);
END;
CREATE TRIGGER IF NOT EXISTS sm_ad AFTER DELETE ON session_messages BEGIN
	INSERT INTO session_messages_fts(session_messages_fts, rowid, search_text) VALUES('delete', old.id, old.search_text);
END;
CREATE TRIGGER IF NOT EXISTS sm_au AFTER UPDATE ON session_messages BEGIN
	INSERT INTO session_messages_fts(session_messages_fts, rowid, search_text) VALUES('delete', old.id, old.search_text);
	INSERT INTO session_messages_fts(rowid, search_text) VALUES (new.id, new.search_text);
END;
`
	_, err := s.db.Exec(ddl)
	return err
}

// RecordMessage inserts one verbatim turn into SQLite FTS5.
func (s *SessionDB) RecordMessage(e SessionLogEntry) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	content := strings.TrimSpace(e.Content)
	if content == "" || secretPattern.MatchString(content) {
		return 0, nil
	}
	if e.SessionID == "" {
		e.SessionID = "main"
	}
	if e.SessionKind == "" {
		if e.SessionID == "main" {
			e.SessionKind = "main"
		} else {
			e.SessionKind = "side"
		}
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	promoted := 0
	if e.Promoted {
		promoted = 1
	}
	bound := joinProjects(e.BoundProjects)
	searchText := buildFTSText(content)

	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`INSERT INTO session_messages (session_id, session_kind, session_title, bound_projects, promoted, role, content, search_text, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.SessionID, e.SessionKind, strings.TrimSpace(e.SessionTitle), bound, promoted, e.Role, content, searchText, e.CreatedAt.Unix(),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// MarkSessionPromoted marks all messages in a side chat as promoted (e.g. after
// the user precipitates insights into a mounted Project).
func (s *SessionDB) MarkSessionPromoted(sessionID string, boundProjects []string) error {
	if s == nil || s.db == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(boundProjects) > 0 {
		_, err := s.db.Exec(`UPDATE session_messages SET promoted = 1, bound_projects = ? WHERE session_id = ?`,
			joinProjects(boundProjects), sessionID)
		return err
	}
	_, err := s.db.Exec(`UPDATE session_messages SET promoted = 1 WHERE session_id = ?`, sessionID)
	return err
}

// SearchSessions executes a fast FTS5 query across verbatim transcripts (both
// English words and Chinese bigrams) and returns hits labeled with session_kind,
// bound_projects, promoted status, and surrounding turn context.
func (s *SessionDB) SearchSessions(query string, opts SessionSearchOpts) ([]SessionSearchHit, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	ftsQuery := buildFTSQuery(query, false)
	if ftsQuery == "" {
		return nil, nil
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 8
	}
	window := opts.Window
	if window < 0 {
		window = 0
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	hits, err := s.runFTSSearchLocked(ftsQuery, opts, limit)
	if err != nil {
		return nil, err
	}
	// If strict AND found nothing on a natural-language sentence, fall back to
	// BM25-ranked OR so multi-clause human questions still recall the best turns.
	if len(hits) == 0 {
		if orQuery := buildFTSQuery(query, true); orQuery != "" && orQuery != ftsQuery {
			hits, err = s.runFTSSearchLocked(orQuery, opts, limit)
			if err != nil {
				return nil, err
			}
		}
	}

	// Hydrate surrounding context window per hit.
	for i := range hits {
		if window <= 0 {
			continue
		}
		hits[i].Before = s.fetchNeighborLocked(hits[i].SessionID, hits[i].MessageID, true, window)
		hits[i].After = s.fetchNeighborLocked(hits[i].SessionID, hits[i].MessageID, false, window)
	}
	return hits, nil
}

func (s *SessionDB) runFTSSearchLocked(ftsQuery string, opts SessionSearchOpts, limit int) ([]SessionSearchHit, error) {
	var where []string
	var args []any
	where = append(where, "session_messages_fts MATCH ?")
	args = append(args, ftsQuery)
	if k := strings.TrimSpace(opts.SessionKind); k != "" {
		where = append(where, "m.session_kind = ?")
		args = append(args, k)
	}
	if sid := strings.TrimSpace(opts.SessionID); sid != "" {
		where = append(where, "m.session_id = ?")
		args = append(args, sid)
	}
	if prj := SanitizeSlug(opts.Project); prj != "" {
		where = append(where, "(',' || m.bound_projects || ',') LIKE ?")
		args = append(args, "%,"+prj+",%")
	}
	if len(opts.ExcludeProjects) > 0 {
		seenEx := map[string]bool{}
		for _, rawEx := range opts.ExcludeProjects {
			ex := SanitizeSlug(rawEx)
			if ex == "" || seenEx[ex] {
				continue
			}
			seenEx[ex] = true
			pat := "%," + ex + ",%"
			where = append(where, "NOT ((',' || m.bound_projects || ',') LIKE ?)")
			args = append(args, pat)
			where = append(where, "m.session_id NOT IN (SELECT DISTINCT session_id FROM session_messages WHERE (',' || bound_projects || ',') LIKE ?)")
			args = append(args, pat)
		}
	}
	args = append(args, limit)

	q := fmt.Sprintf(`
SELECT m.id, m.session_id, m.session_kind, m.session_title, m.bound_projects, m.promoted, m.role, m.content, m.created_at
FROM session_messages_fts f
JOIN session_messages m ON m.id = f.rowid
WHERE %s
ORDER BY bm25(session_messages_fts), m.created_at DESC
LIMIT ?`, strings.Join(where, " AND "))

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []SessionSearchHit
	for rows.Next() {
		var h SessionSearchHit
		var boundStr string
		var prom int
		var ts int64
		if err := rows.Scan(&h.MessageID, &h.SessionID, &h.SessionKind, &h.SessionTitle, &boundStr, &prom, &h.Role, &h.Content, &ts); err != nil {
			return nil, err
		}
		h.BoundProjects = splitProjects(boundStr)
		h.Promoted = prom != 0
		h.CreatedAt = time.Unix(ts, 0)
		if h.SessionKind == "side" && !h.Promoted {
			if len(h.BoundProjects) == 0 {
				h.Advisory = "UNPROMOTED UNBOUND SIDE CHAT — exploratory draft only; verify before treating as committed fact."
			} else {
				h.Advisory = "UNPROMOTED SIDE CHAT (bound to " + strings.Join(h.BoundProjects, ",") + ") — verify against project wiki/sources before relying."
			}
		}
		hits = append(hits, h)
	}
	return hits, nil
}

func (s *SessionDB) fetchNeighborLocked(sessionID string, msgID int64, before bool, n int) []string {
	var q string
	if before {
		q = `SELECT role, content FROM session_messages WHERE session_id = ? AND id < ? ORDER BY id DESC LIMIT ?`
	} else {
		q = `SELECT role, content FROM session_messages WHERE session_id = ? AND id > ? ORDER BY id ASC LIMIT ?`
	}
	rows, err := s.db.Query(q, sessionID, msgID, n)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var role, content string
		if rows.Scan(&role, &content) == nil {
			if rs := []rune(content); len(rs) > 180 {
				content = string(rs[:180]) + "…"
			}
			out = append(out, role+": "+content)
		}
	}
	if before && len(out) > 1 {
		for l, r := 0, len(out)-1; l < r; l, r = l+1, r-1 {
			out[l], out[r] = out[r], out[l]
		}
	}
	return out
}

// RedactByKeyword surgically redacts rows matching a client/matter keyword
// (supporting MEM-10 right-to-be-forgotten without disturbing other records).
func (s *SessionDB) RedactByKeyword(keyword string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	ftsQuery := buildFTSQuery(keyword, false)
	if ftsQuery == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(
		`DELETE FROM session_messages WHERE id IN (SELECT rowid FROM session_messages_fts WHERE session_messages_fts MATCH ?)`,
		ftsQuery,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteSession deletes all recorded transcript rows for a deleted side chat
// or temporary session so orphaned rows never accumulate in state.db.
func (s *SessionDB) DeleteSession(sessionID string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM session_messages WHERE session_id = ?`, sid)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RecentTranscript returns the last N messages of a session formatted as a
// transcript suitable for Knowledge-Wiki Dreaming compilation.
func (s *SessionDB) RecentTranscript(sessionID string, limit int) (string, error) {
	if s == nil || s.db == nil {
		return "", nil
	}
	if limit <= 0 {
		limit = 40
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT role, content, created_at FROM session_messages WHERE session_id = ? ORDER BY id DESC LIMIT ?`,
		sessionID, limit,
	)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	type line struct {
		role, content string
		ts            int64
	}
	var list []line
	for rows.Next() {
		var l line
		if rows.Scan(&l.role, &l.content, &l.ts) == nil {
			list = append(list, l)
		}
	}
	for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
		list[i], list[j] = list[j], list[i]
	}
	var sb strings.Builder
	for _, l := range list {
		fmt.Fprintf(&sb, "[%s] %s: %s\n", time.Unix(l.ts, 0).Format("2006-01-02 15:04"), l.role, l.content)
	}
	return sb.String(), nil
}

// UncompiledMainMessages returns settled main-session messages with id > afterID,
// leaving the newest keepTail messages untouched (OpenViking-style tail protection)
// so ongoing topics are never sliced mid-conversation.
func (s *SessionDB) UncompiledMainMessages(afterID int64, keepTail int) (transcript string, maxID int64, msgCount int, charCount int, err error) {
	if s == nil || s.db == nil {
		return "", afterID, 0, 0, nil
	}
	if keepTail < 0 {
		keepTail = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, qerr := s.db.Query(
		`SELECT id, role, content, created_at FROM session_messages WHERE session_id = 'main' AND id > ? ORDER BY id ASC`,
		afterID,
	)
	if qerr != nil {
		return "", afterID, 0, 0, qerr
	}
	defer rows.Close()
	type row struct {
		id      int64
		role    string
		content string
		ts      int64
	}
	var all []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.id, &r.role, &r.content, &r.ts) == nil {
			all = append(all, r)
		}
	}
	if len(all) <= keepTail {
		return "", afterID, 0, 0, nil
	}
	settled := all[:len(all)-keepTail]
	var sb strings.Builder
	for _, r := range settled {
		fmt.Fprintf(&sb, "[%s] %s: %s\n", time.Unix(r.ts, 0).Format("2006-01-02 15:04"), r.role, r.content)
		maxID = r.id
		msgCount++
		charCount += len(r.content)
	}
	return sb.String(), maxID, msgCount, charCount, nil
}

// buildFTSText emits original words plus space-delimited CJK bigrams so
// SQLite's unicode61 tokenizer matches both English words and Chinese phrases.
func buildFTSText(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	b.WriteString(s)
	var cjk []rune
	flush := func() {
		for _, r := range cjk {
			b.WriteByte(' ')
			b.WriteRune(r)
		}
		if len(cjk) >= 2 {
			for i := 0; i < len(cjk)-1; i++ {
				b.WriteByte(' ')
				b.WriteRune(cjk[i])
				b.WriteRune(cjk[i+1])
			}
		}
		cjk = cjk[:0]
	}
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			cjk = append(cjk, r)
		} else {
			flush()
		}
	}
	flush()
	return b.String()
}

func isCJKStopRune(r rune) bool {
	switch r {
	case '的', '了', '吗', '呢', '啊', '吧', '是', '在', '有', '和', '与', '这', '那',
		'什', '么', '怎', '样', '请', '帮', '我', '你', '他', '她', '它', '们', '个', '一':
		return true
	}
	return false
}

func buildFTSQuery(q string, useOR bool) string {
	var tokens []string
	seen := map[string]bool{}
	addTok := func(t string) {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		tokens = append(tokens, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
	}
	var word []rune
	var cjk []rune
	flushWord := func() {
		if len(word) > 0 {
			addTok(string(word))
			word = word[:0]
		}
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			addTok(string(cjk))
		} else if len(cjk) >= 2 {
			for i := 0; i < len(cjk)-1; i++ {
				addTok(string(cjk[i : i+2]))
			}
		}
		cjk = cjk[:0]
	}
	for _, r := range q {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			if isCJKStopRune(r) {
				flushCJK()
			} else {
				cjk = append(cjk, r)
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			flushCJK()
			word = append(word, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	if len(tokens) == 0 {
		return ""
	}
	if len(tokens) > 10 {
		tokens = tokens[:10]
	}
	if useOR {
		return strings.Join(tokens, " OR ")
	}
	return strings.Join(tokens, " AND ")
}

func joinProjects(list []string) string {
	var clean []string
	seen := map[string]bool{}
	for _, p := range list {
		sl := SanitizeSlug(p)
		if sl != "" && !seen[sl] {
			seen[sl] = true
			clean = append(clean, sl)
		}
	}
	return strings.Join(clean, ",")
}

func splitProjects(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
