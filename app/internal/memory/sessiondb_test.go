package memory

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func openTestSessionDB(t *testing.T) *SessionDB {
	t.Helper()
	sdb, err := OpenSessionDB(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	t.Cleanup(func() {
		if err := sdb.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return sdb
}

func searchIDs(t *testing.T, sdb *SessionDB, q string) []int64 {
	t.Helper()
	hits, err := sdb.SearchSessions(q, SessionSearchOpts{Limit: 10})
	if err != nil {
		t.Fatalf("SearchSessions(%q): %v", q, err)
	}
	var ids []int64
	for _, h := range hits {
		ids = append(ids, h.MessageID)
	}
	return ids
}

func hasID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func TestSessionSearchMixedCJKAndLatin(t *testing.T) {
	sdb := openTestSessionDB(t)
	mixed, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: "我用Go写代码"})
	if err != nil || mixed == 0 {
		t.Fatalf("RecordMessage mixed: id=%d err=%v", mixed, err)
	}
	ascii, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: "deploy the rust service tonight"})
	if err != nil || ascii == 0 {
		t.Fatalf("RecordMessage ascii: id=%d err=%v", ascii, err)
	}
	cjk, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: "星海资本仲裁条款"})
	if err != nil || cjk == 0 {
		t.Fatalf("RecordMessage cjk: id=%d err=%v", cjk, err)
	}

	for _, q := range []string{"Go", "go", "GO", "用Go写", "Go代码"} {
		if ids := searchIDs(t, sdb, q); !hasID(ids, mixed) {
			t.Errorf("query %q missed %q (hits %v)", q, "我用Go写代码", ids)
		}
	}
	if ids := searchIDs(t, sdb, "代码"); !hasID(ids, mixed) {
		t.Errorf("pure CJK query missed the mixed message (hits %v)", ids)
	}
	if ids := searchIDs(t, sdb, "rust"); !hasID(ids, ascii) || hasID(ids, mixed) {
		t.Errorf("pure ASCII query: hits %v, want %d only", ids, ascii)
	}
	if ids := searchIDs(t, sdb, "仲裁"); !hasID(ids, cjk) || hasID(ids, mixed) {
		t.Errorf("pure CJK query: hits %v, want %d only", ids, cjk)
	}
	if ids := searchIDs(t, sdb, "Python"); len(ids) != 0 {
		t.Errorf("unrelated query matched %v", ids)
	}
}

func TestBuildFTSTextSeparatesGluedLatinWords(t *testing.T) {
	got := buildFTSText("我用Go写gpt-4o代码")
	for _, want := range []string{" Go", " gpt-4o"} {
		if !strings.Contains(got, want) {
			t.Errorf("buildFTSText = %q, want separate %q", got, want)
		}
	}
	// Words not glued to Han text are not repeated.
	if got := buildFTSText("plain ascii words"); got != "plain ascii words" {
		t.Errorf("buildFTSText(ascii) = %q", got)
	}
	if q := buildFTSQuery("用Go写", false); !strings.Contains(q, `"go"`) {
		t.Errorf("buildFTSQuery = %q, want a separate \"go\" token", q)
	}
}

func TestRecordMessageRedactsSecretsAndKeepsTurn(t *testing.T) {
	sdb := openTestSessionDB(t)
	const key = "sk-proj-abcdefghijklmnop1234567890"
	id, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: "部署时用这个 key " + key + " 然后重启 nginx"})
	if err != nil || id == 0 {
		t.Fatalf("RecordMessage: id=%d err=%v", id, err)
	}
	var content, search string
	if err := sdb.db.QueryRow(`SELECT content, search_text FROM session_messages WHERE id = ?`, id).Scan(&content, &search); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(content, key) || strings.Contains(search, key) {
		t.Fatalf("secret stored: %q", content)
	}
	if !strings.Contains(content, RedactedSecret) || !strings.Contains(content, "重启 nginx") {
		t.Fatalf("content = %q, want the turn with the key redacted", content)
	}
	if ids := searchIDs(t, sdb, "nginx"); !hasID(ids, id) {
		t.Fatalf("redacted turn is not searchable (hits %v)", ids)
	}

	// A whole PEM block goes, not just its BEGIN line.
	pem := "here:\n-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----\nthanks"
	id2, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: pem})
	if err != nil || id2 == 0 {
		t.Fatalf("RecordMessage pem: id=%d err=%v", id2, err)
	}
	if err := sdb.db.QueryRow(`SELECT content FROM session_messages WHERE id = ?`, id2).Scan(&content); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(content, "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC") || !strings.Contains(content, "thanks") {
		t.Fatalf("pem content = %q", content)
	}
}

func TestRecordMessageStoresTZAndEntryID(t *testing.T) {
	sdb := openTestSessionDB(t)
	id, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "assistant", Content: "hello there", EntryID: "entry-42"})
	if err != nil {
		t.Fatal(err)
	}
	var tz, entry string
	if err := sdb.db.QueryRow(`SELECT tz, entry_id FROM session_messages WHERE id = ?`, id).Scan(&tz, &entry); err != nil {
		t.Fatal(err)
	}
	if tz == "" || tz == "Local" {
		t.Errorf("tz = %q, want a zone name", tz)
	}
	if entry != "entry-42" {
		t.Errorf("entry_id = %q", entry)
	}

	shanghai := time.FixedZone("Asia/Shanghai", 8*3600)
	id2, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: "zoned", CreatedAt: time.Date(2026, 1, 1, 9, 0, 0, 0, shanghai)})
	if err != nil {
		t.Fatal(err)
	}
	if err := sdb.db.QueryRow(`SELECT tz, entry_id FROM session_messages WHERE id = ?`, id2).Scan(&tz, &entry); err != nil {
		t.Fatal(err)
	}
	if tz != "Asia/Shanghai" || entry != "" {
		t.Errorf("tz=%q entry_id=%q", tz, entry)
	}
}

// The schema of state.db before tz and entry_id, with rows indexed the old
// way (no separate token for "Go").
const legacySessionSchema = `
CREATE TABLE session_messages (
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
CREATE VIRTUAL TABLE session_messages_fts USING fts5(
	search_text,
	content='session_messages',
	content_rowid='id',
	tokenize='unicode61'
);
CREATE TRIGGER sm_ai AFTER INSERT ON session_messages BEGIN
	INSERT INTO session_messages_fts(rowid, search_text) VALUES (new.id, new.search_text);
END;
CREATE TRIGGER sm_ad AFTER DELETE ON session_messages BEGIN
	INSERT INTO session_messages_fts(session_messages_fts, rowid, search_text) VALUES('delete', old.id, old.search_text);
END;
CREATE TRIGGER sm_au AFTER UPDATE ON session_messages BEGIN
	INSERT INTO session_messages_fts(session_messages_fts, rowid, search_text) VALUES('delete', old.id, old.search_text);
	INSERT INTO session_messages_fts(rowid, search_text) VALUES (new.id, new.search_text);
END;
`

func TestOpenSessionDBMigratesLegacySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(legacySessionSchema); err != nil {
		t.Fatal(err)
	}
	const content = "我用Go写代码"
	oldSearch := content + " 我 用 我用 写 代 码 写代 代码"
	if _, err := raw.Exec(`INSERT INTO session_messages (session_id, session_kind, role, content, search_text, created_at) VALUES ('main', 'main', 'user', ?, ?, ?)`,
		content, oldSearch, time.Now().Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	sdb, err := OpenSessionDB(path)
	if err != nil {
		t.Fatalf("OpenSessionDB on a legacy db: %v", err)
	}
	cols, err := sdb.tableColumns("session_messages")
	if err != nil {
		t.Fatal(err)
	}
	if !cols["tz"] || !cols["entry_id"] {
		t.Fatalf("columns after migration: %v", cols)
	}
	if ids := searchIDs(t, sdb, "Go"); len(ids) != 1 {
		t.Fatalf("legacy row not re-indexed for \"Go\": hits %v", ids)
	}
	id, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: "after migration", EntryID: "e1"})
	if err != nil || id == 0 {
		t.Fatalf("RecordMessage after migration: id=%d err=%v", id, err)
	}
	if err := sdb.Close(); err != nil {
		t.Fatal(err)
	}
	// Opening again is a no-op.
	again, err := OpenSessionDB(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer again.Close()
	if ids := searchIDs(t, again, "go"); len(ids) != 1 {
		t.Fatalf("after reopen: hits %v", ids)
	}
}

func TestUncompiledMainBatchesSplitOnMessageBoundaries(t *testing.T) {
	sdb := openTestSessionDB(t)
	base := time.Now().Add(-time.Hour)
	var ids []int64
	for i := 0; i < 6; i++ {
		id, err := sdb.RecordMessage(SessionLogEntry{
			SessionID: "main", Role: "user",
			Content:   fmt.Sprintf("message %d %s", i, strings.Repeat("字", 3000)), // ~9 KB each
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	huge, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "assistant", Content: strings.Repeat("长", 20000), CreatedAt: base.Add(10 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	tail, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: "kept hot", CreatedAt: base.Add(11 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}

	batches, msgs, _, err := sdb.UncompiledMainBatches(0, 1, maxCompileBatchBytes)
	if err != nil {
		t.Fatal(err)
	}
	if msgs != 7 {
		t.Fatalf("msgCount = %d, want 7 (tail kept)", msgs)
	}
	seen := 0
	var last int64
	for i, b := range batches {
		if len(b.Text) > maxCompileBatchBytes {
			t.Fatalf("batch %d is %d bytes", i, len(b.Text))
		}
		if !utf8.ValidString(b.Text) {
			t.Fatalf("batch %d is not valid UTF-8", i)
		}
		if b.FirstID <= last {
			t.Fatalf("batch %d starts at %d, after %d", i, b.FirstID, last)
		}
		if got := strings.Count(b.Text, "\n"); got != b.Messages {
			t.Fatalf("batch %d: %d lines for %d messages (split mid-message?)", i, got, b.Messages)
		}
		last = b.MaxID
		seen += b.Messages
		if b.MaxID == tail {
			t.Fatal("the protected tail message was batched")
		}
	}
	if seen != 7 {
		t.Fatalf("batched %d messages, want 7", seen)
	}
	lastBatch := batches[len(batches)-1]
	if lastBatch.FirstID != huge || lastBatch.MaxID != huge || !lastBatch.Truncated || !strings.Contains(lastBatch.Text, "[truncated") {
		t.Fatalf("oversized message not alone and truncated: %+v", lastBatch)
	}
	if batches[0].FirstID != ids[0] || batches[0].Messages != 2 {
		t.Fatalf("first batch = %+v, want two ~9 KB messages", batches[0])
	}
}
