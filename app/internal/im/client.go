package im

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/passport"

	_ "modernc.org/sqlite"
)

const (
	routeServer  = "server"
	routeLAN     = "lan"
	routeOffline = "offline"

	deliveryQueued = "queued"

	syncPage         = 500
	listDefault      = 200
	discoveredOnline = 2 * time.Minute
)

// ErrHostOffline is returned when a conversation's home host cannot be reached.
var ErrHostOffline = errors.New("im: the host is not reachable")

// HostError is a host's refusal of a request.
type HostError struct {
	Status  int
	Code    string
	Message string
}

func (e *HostError) Error() string {
	return fmt.Sprintf("im: the host answered %d: %s", e.Status, e.Message)
}

// The replica. Times are Unix milliseconds. Documents that are only ever read
// whole are kept as JSON.
const clientSchema = `
CREATE TABLE IF NOT EXISTS local_directory (
  server_id TEXT PRIMARY KEY, json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS local_conversations (
  conv_id      TEXT PRIMARY KEY,
  server_id    TEXT NOT NULL,
  json         TEXT NOT NULL,
  updated_at   INTEGER NOT NULL,
  synced_seq   INTEGER NOT NULL DEFAULT 0,  -- every message up to here is in local_messages
  pending_read INTEGER NOT NULL DEFAULT 0   -- read here, not yet told to the host
);
CREATE TABLE IF NOT EXISTS local_messages (
  conv_id     TEXT NOT NULL,
  msg_id      TEXT NOT NULL,
  seq         INTEGER NOT NULL,
  lane        TEXT NOT NULL,
  exchange_id TEXT NOT NULL DEFAULT '',
  json        TEXT NOT NULL,
  PRIMARY KEY (conv_id, msg_id)
);
CREATE INDEX IF NOT EXISTS idx_local_messages_seq ON local_messages(conv_id, seq);
CREATE TABLE IF NOT EXISTS local_outbox (
  n          INTEGER PRIMARY KEY AUTOINCREMENT,
  conv_id    TEXT NOT NULL,
  msg_id     TEXT NOT NULL,
  server_id  TEXT NOT NULL,
  request    TEXT NOT NULL,
  state      TEXT NOT NULL,                 -- "queued" | "failed" (refused by the host)
  created_at INTEGER NOT NULL,
  UNIQUE (conv_id, msg_id)
);
CREATE TABLE IF NOT EXISTS local_contacts (  -- people seen on the LAN, and the user's trust decisions
  key           TEXT PRIMARY KEY,
  person_id     TEXT NOT NULL DEFAULT '',
  handle        TEXT NOT NULL DEFAULT '',
  display_name  TEXT NOT NULL DEFAULT '',
  lan_addr      TEXT NOT NULL DEFAULT '',
  lan_server_id TEXT NOT NULL DEFAULT '',
  tls_fp        TEXT NOT NULL DEFAULT '',
  trust         TEXT NOT NULL,
  knock_id      TEXT NOT NULL DEFAULT '',
  seen_at       INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS outbound_knocks (
  id          TEXT NOT NULL,
  server_id   TEXT NOT NULL,
  server_name TEXT NOT NULL,
  base_url    TEXT NOT NULL,
  tls_fp      TEXT NOT NULL,
  contact_key TEXT NOT NULL,
  x25519_priv TEXT NOT NULL,
  created_at  INTEGER NOT NULL,
  PRIMARY KEY (server_id, id)
);`

// Service is this device's IM client: a local replica of the conversations
// on every connected host, an outbox for what could not be sent yet, and the
// local-only Whisper Secretary (secretary.go). It is safe for concurrent use.
//
// Callbacks run on the goroutine that caused them, with no lock held.
type Service struct {
	db *sql.DB // one connection: never query while rows are open

	mu         sync.Mutex
	self       DirectoryPerson // the local passport
	primary    *HostConn
	peers      []HostConn
	http       map[string]*http.Client // by TLS pin
	offline    map[string]bool         // hosts whose last request did not get through
	bots       []ExposedBotCard
	botsRev    int            // 0 until SetExposedBots
	published  map[string]int // "<server>/<uid>" → botsRev
	syncing    map[string]*sync.Mutex
	focused    string
	onChange   func()
	onIncoming func(Conversation, []Message)
	draft      TriageDraftFunc

	triageMu sync.Mutex // one triage at a time
}

// NewService opens (creating on first use) <dataDir>/im/im_client.db.
func NewService(dataDir string) (*Service, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("im: a data directory is required")
	}
	path, err := filepath.Abs(filepath.Join(dataDir, "im", "im_client.db"))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(clientSchema + secretarySchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("im: open %s: %w", path, err)
	}
	return &Service{
		db:        db,
		http:      map[string]*http.Client{},
		offline:   map[string]bool{},
		published: map[string]int{},
		syncing:   map[string]*sync.Mutex{},
	}, nil
}

// Close closes the local database.
func (s *Service) Close() error {
	s.mu.Lock()
	for _, c := range s.http {
		c.CloseIdleConnections()
	}
	s.mu.Unlock()
	return s.db.Close()
}

// ---------- Configuration ----------

// SetLocalPassport tells the service who the local user is.
func (s *Service) SetLocalPassport(personID, handle, displayName, avatarColor string) {
	s.mu.Lock()
	s.self = DirectoryPerson{PersonID: strings.TrimSpace(personID), Handle: normHandle(handle), DisplayName: displayName, AvatarColor: avatarColor}
	s.mu.Unlock()
}

// SetHosts replaces the connected hosts: the primary team server (nil for
// none) and the paired LAN hosts, this machine's own among them.
func (s *Service) SetHosts(primary *HostConn, peers []HostConn) {
	s.mu.Lock()
	s.primary = nil
	if primary != nil {
		p := *primary
		p.Primary = true
		s.primary = &p
	}
	s.peers = append([]HostConn(nil), peers...)
	s.offline = map[string]bool{} // addresses may have changed: try again
	s.mu.Unlock()
	s.changed()
}

// Hosts returns copies of the connected hosts.
func (s *Service) Hosts() (primary *HostConn, peers []HostConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.primary != nil {
		p := *s.primary
		primary = &p
	}
	return primary, append([]HostConn(nil), s.peers...)
}

func (s *Service) allHosts() []HostConn {
	primary, peers := s.Hosts()
	if primary != nil {
		return append([]HostConn{*primary}, peers...)
	}
	return peers
}

func (s *Service) host(serverID string) (HostConn, bool) {
	for _, h := range s.allHosts() {
		if h.ServerID == serverID {
			return h, true
		}
	}
	return HostConn{}, false
}

func (s *Service) reachable(serverID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.offline[serverID]
}

// SetExposedBots sets the Bots others may see and address. The next sync
// publishes them to every host.
func (s *Service) SetExposedBots(bots []ExposedBotCard) {
	s.mu.Lock()
	s.bots = append([]ExposedBotCard{}, bots...)
	s.botsRev++
	s.mu.Unlock()
}

// SetFocusedConversation names the conversation the user is looking at ("" for none).
func (s *Service) SetFocusedConversation(convID string) {
	s.mu.Lock()
	s.focused = convID
	s.mu.Unlock()
}

// SetOnChange sets the callback for any change of the local state.
func (s *Service) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

// SetOnIncomingMessages sets the callback for messages that a sync brought
// in. The user's own messages are left out, except one that was queued and,
// now that it is sent, wakes a Bot of the user.
func (s *Service) SetOnIncomingMessages(fn func(conv Conversation, msgs []Message)) {
	s.mu.Lock()
	s.onIncoming = fn
	s.mu.Unlock()
}

func (s *Service) changed() {
	s.mu.Lock()
	fn := s.onChange
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// ---------- HTTP ----------

func (s *Service) client(tlsFP string) *http.Client {
	fp := strings.TrimSpace(tlsFP)
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.http[fp]; c != nil {
		return c
	}
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 8 * time.Second,
		MaxIdleConns:        4,
		IdleConnTimeout:     60 * time.Second,
	}
	if fp != "" {
		// A pin that cannot be read refuses every certificate.
		tr.TLSClientConfig = passport.PinnedTLSConfig(fp)
	}
	c := &http.Client{Transport: tr, Timeout: 20 * time.Second}
	s.http[fp] = c
	return c
}

// call performs one JSON request. A transport failure is ErrHostOffline, a
// refusal a *HostError.
func (s *Service) call(ctx context.Context, h HostConn, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(strings.TrimSpace(h.BaseURL), "/")+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.Token != "" {
		req.Header.Set("Authorization", "Bearer "+h.Token)
	}
	res, err := s.client(h.TLSFingerprint).Do(req)
	var raw []byte
	status := 0
	if err == nil {
		raw, err = io.ReadAll(io.LimitReader(res.Body, 32<<20))
		_ = res.Body.Close()
		status = res.StatusCode
	}
	down := err != nil || status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
	if h.ServerID != "" && !errors.Is(ctx.Err(), context.Canceled) { // a caller that gave up says nothing about the host
		s.mu.Lock()
		s.offline[h.ServerID] = down
		s.mu.Unlock()
	}
	if down {
		if err == nil {
			err = errors.New(http.StatusText(status))
		}
		return fmt.Errorf("%w (%v)", ErrHostOffline, err)
	}
	var env struct {
		Data  json.RawMessage `json:"data"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	derr := json.Unmarshal(raw, &env)
	if status < 200 || status > 299 {
		he := &HostError{Status: status, Message: http.StatusText(status)}
		if env.Error != nil {
			he.Code, he.Message = env.Error.Code, env.Error.Message
		}
		return he
	}
	if derr != nil {
		return fmt.Errorf("im: unreadable answer from the host: %w", derr)
	}
	if out != nil && len(env.Data) > 0 {
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

func convPath(convID, tail string) string {
	return "/v2/im/conversations/" + url.PathEscape(convID) + "/" + tail
}

// ---------- Small helpers ----------

func normHandle(h string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@"))
}

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func newMsgID() (string, error) {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("m-%012x%s", time.Now().UnixMilli(), hex.EncodeToString(b[:])), nil
}

func fromMilli(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// collect reads every row and closes the result set.
func collect[T any](db *sql.DB, scan func(*sql.Rows) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// scanJSON reads rows of one JSON column.
func scanJSON[T any](r *sql.Rows) (v T, err error) {
	var raw string
	if err = r.Scan(&raw); err == nil {
		err = json.Unmarshal([]byte(raw), &v)
	}
	return v, err
}

func (s *Service) inTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ---------- Sync ----------

// incoming is what one conversation got in a sync.
type incoming struct {
	conv Conversation
	msgs []Message
}

func (s *Service) deliver(in []incoming) {
	s.mu.Lock()
	fn := s.onIncoming
	s.mu.Unlock()
	if fn == nil {
		return
	}
	for _, i := range in {
		if len(i.msgs) > 0 {
			fn(i.conv, i.msgs)
		}
	}
}

// SyncAll syncs every host at once. A host that is offline does not hold up
// the others; its error is part of the result.
func (s *Service) SyncAll(ctx context.Context) error {
	hosts := s.allHosts()
	errs := make([]error, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.sync(ctx, h, "")
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// SyncHost syncs one host. hintConvID is the ID of a "changed" frame: a
// conversation, "directory", or "" for everything.
func (s *Service) SyncHost(ctx context.Context, serverID string, hintConvID string) error {
	h, ok := s.host(serverID)
	if !ok {
		return fmt.Errorf("im: not connected to host %s", serverID)
	}
	return s.sync(ctx, h, hintConvID)
}

func (s *Service) sync(ctx context.Context, h HostConn, hint string) error {
	s.mu.Lock()
	lock := s.syncing[h.ServerID]
	if lock == nil {
		lock = &sync.Mutex{}
		s.syncing[h.ServerID] = lock
	}
	s.mu.Unlock()

	lock.Lock()
	in, changed, err := s.syncLocked(ctx, h, hint)
	lock.Unlock()
	// The callbacks may sync again, so the lock is free by now.
	s.deliver(in)
	if changed {
		s.changed()
	}
	if err != nil {
		return fmt.Errorf("sync %s: %w", h.ServerID, err)
	}
	return nil
}

func (s *Service) syncLocked(ctx context.Context, h HostConn, hint string) (in []incoming, changed bool, err error) {
	wasReachable := s.reachable(h.ServerID)
	defer func() { changed = changed || wasReachable != s.reachable(h.ServerID) }()

	in, flushed, err := s.flushOutbox(ctx, h)
	changed = flushed
	if err != nil {
		return in, changed, err
	}
	if err := s.publishBots(ctx, h); err != nil {
		return in, changed, err
	}
	if hint == "" || hint == "directory" {
		var dir DirectoryResponse
		if err := s.call(ctx, h, http.MethodGet, "/v2/im/directory", nil, &dir); err != nil {
			return in, changed, err
		}
		raw, err := json.Marshal(dir)
		if err != nil {
			return in, changed, err
		}
		res, err := s.db.Exec(`INSERT INTO local_directory (server_id, json) VALUES (?, ?)
			ON CONFLICT (server_id) DO UPDATE SET json = excluded.json WHERE json <> excluded.json`, h.ServerID, string(raw))
		if err != nil {
			return in, changed, err
		}
		n, _ := res.RowsAffected()
		changed = changed || n > 0
		if hint == "directory" {
			return in, changed, nil
		}
	}
	got, moved, err := s.pullConversations(ctx, h)
	return append(in, got...), changed || moved, err
}

func (s *Service) publishBots(ctx context.Context, h HostConn) error {
	key := h.ServerID + "/" + h.UID
	s.mu.Lock()
	rev, bots, done := s.botsRev, s.bots, s.published[key] == s.botsRev
	s.mu.Unlock()
	if done {
		return nil
	}
	if err := s.call(ctx, h, http.MethodPut, "/v2/im/directory/bots", PublishBotsRequest{Bots: bots}, nil); err != nil {
		return err
	}
	s.mu.Lock()
	s.published[key] = rev
	s.mu.Unlock()
	return nil
}

// convCursor is the sync state of one conversation.
type convCursor struct {
	id                  string
	synced, pendingRead int64
}

func (s *Service) pullConversations(ctx context.Context, h HostConn) (in []incoming, changed bool, err error) {
	// Taken before the request: a conversation opened meanwhile is missing
	// from the answer but must not be dropped.
	known, err := collect(s.db, func(r *sql.Rows) (c convCursor, err error) {
		err = r.Scan(&c.id, &c.synced, &c.pendingRead)
		return c, err
	}, `SELECT conv_id, synced_seq, pending_read FROM local_conversations WHERE server_id = ?`, h.ServerID)
	if err != nil {
		return nil, false, err
	}
	var list ConversationsResponse
	if err := s.call(ctx, h, http.MethodGet, "/v2/im/conversations", nil, &list); err != nil {
		return nil, false, err
	}
	cursors := map[string]convCursor{}
	for _, c := range known {
		cursors[c.id] = c
	}
	for _, conv := range list.Conversations {
		cur := cursors[conv.ID]
		delete(cursors, conv.ID)
		if cur.pendingRead > conv.ReadSeq {
			if err := s.call(ctx, h, http.MethodPost, convPath(conv.ID, "read"), ReadReceiptRequest{ReadSeq: cur.pendingRead}, nil); err != nil {
				return in, changed, err
			}
			conv.ReadSeq = cur.pendingRead
			if conv.ReadSeq >= conv.LastSeq {
				conv.UnreadCount = 0
			}
		}
		mine, moved, err := s.saveConversation(h, conv)
		if err != nil {
			return in, changed, err
		}
		changed = changed || moved
		if !mine || conv.LastSeq <= cur.synced {
			continue
		}
		fresh, err := s.pullMessages(ctx, h, conv.ID, cur.synced)
		// What was read before this device joined is history, not news.
		news := fresh[:0]
		for _, m := range fresh {
			if m.SenderUID != h.UID && (cur.synced > 0 || m.Seq > conv.ReadSeq) {
				news = append(news, m)
			}
		}
		if len(news) > 0 {
			local, ok, gerr := s.GetConversation(conv.ID) // with what is only known here
			if gerr != nil || !ok {
				local = s.decorate(h, conv)
			}
			in = append(in, incoming{conv: local, msgs: news})
		}
		changed = true
		if err != nil {
			return in, changed, err
		}
	}
	// What is left over: the user is no longer a member.
	for id := range cursors {
		if err := s.dropConversation(id); err != nil {
			return in, changed, err
		}
		changed = true
	}
	return in, changed, nil
}

// decorate stamps a host's conversation with the host it really came from.
func (s *Service) decorate(h HostConn, c Conversation) Conversation {
	c.HomeServerID, c.HomeRoute = h.ServerID, routeServer
	if h.LANOnly {
		c.HomeRoute = routeLAN
	}
	c.HasDraft, c.Muted = false, false // local matters
	return c
}

// saveConversation stores a conversation as h describes it. mine is false
// when another host already has a conversation of that ID: a host cannot take
// over one that is not its own.
func (s *Service) saveConversation(h HostConn, c Conversation) (mine, changed bool, err error) {
	raw, err := json.Marshal(s.decorate(h, c))
	if err != nil {
		return false, false, err
	}
	res, err := s.db.Exec(`INSERT INTO local_conversations (conv_id, server_id, json, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (conv_id) DO UPDATE SET json = excluded.json, updated_at = excluded.updated_at
		WHERE server_id = excluded.server_id AND json <> excluded.json`, c.ID, h.ServerID, string(raw), c.UpdatedAt.UnixMilli())
	if err != nil {
		return false, false, err
	}
	n, _ := res.RowsAffected()
	var owner string
	if err := s.db.QueryRow(`SELECT server_id FROM local_conversations WHERE conv_id = ?`, c.ID).Scan(&owner); err != nil {
		return false, false, err
	}
	return owner == h.ServerID, n > 0, nil
}

// dropConversation forgets a conversation. Unsent messages stay in the outbox.
func (s *Service) dropConversation(convID string) error {
	return s.inTx(func(tx *sql.Tx) error {
		for _, table := range []string{"local_conversations", "local_messages", "whisper_drafts", "triage_state"} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE conv_id = ?`, convID); err != nil {
				return err
			}
		}
		return nil
	})
}

// pullMessages stores the messages after since and returns those that are
// new here, even when a later page fails.
func (s *Service) pullMessages(ctx context.Context, h HostConn, convID string, since int64) ([]Message, error) {
	var fresh []Message
	for {
		var page MessagesResponse
		q := "messages?since=" + strconv.FormatInt(since, 10) + "&limit=" + strconv.Itoa(syncPage)
		if err := s.call(ctx, h, http.MethodGet, convPath(convID, q), nil, &page); err != nil {
			return fresh, err
		}
		last := since
		for _, m := range page.Messages {
			last = max(last, m.Seq)
		}
		more := len(page.Messages) >= syncPage && last > since
		if !more {
			last = max(last, page.LastSeq)
		}
		added, err := s.storeMessages(convID, page.Messages, last)
		if err != nil {
			return fresh, err
		}
		fresh = append(fresh, added...)
		if !more {
			return fresh, nil
		}
		since = last
	}
}

// storeMessages adds messages and returns those that were not there yet.
// synced, when not 0, is the new sync cursor.
func (s *Service) storeMessages(convID string, msgs []Message, synced int64) ([]Message, error) {
	var added []Message
	err := s.inTx(func(tx *sql.Tx) error {
		for _, m := range msgs {
			m.ConvID, m.DeliveryState = convID, ""
			raw, err := json.Marshal(m)
			if err != nil {
				return err
			}
			res, err := tx.Exec(`INSERT INTO local_messages (conv_id, msg_id, seq, lane, exchange_id, json) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (conv_id, msg_id) DO NOTHING`, convID, m.MsgID, m.Seq, m.Lane, m.ExchangeID, string(raw))
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				added = append(added, m)
			}
			// It arrived, however that was learned.
			if _, err := tx.Exec(`DELETE FROM local_outbox WHERE conv_id = ? AND msg_id = ?`, convID, m.MsgID); err != nil {
				return err
			}
		}
		if synced > 0 {
			if _, err := tx.Exec(`UPDATE local_conversations SET synced_seq = MAX(synced_seq, ?) WHERE conv_id = ?`, synced, convID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return added, nil
}

// ---------- Outbox ----------

type outboxRow struct {
	convID, msgID, state string
	req                  SendMessageRequest
	created              time.Time
}

func scanOutbox(r *sql.Rows) (o outboxRow, err error) {
	var raw string
	var created int64
	if err = r.Scan(&o.convID, &o.msgID, &o.state, &raw, &created); err == nil {
		o.created = fromMilli(created)
		err = json.Unmarshal([]byte(raw), &o.req)
	}
	return o, err
}

// flushOutbox sends what is queued for h, in order. It stops at the first
// message that does not get through; one the host refuses is marked failed.
func (s *Service) flushOutbox(ctx context.Context, h HostConn) (in []incoming, changed bool, err error) {
	queue, err := collect(s.db, scanOutbox, `SELECT conv_id, msg_id, state, request, created_at FROM local_outbox
		WHERE server_id = ? AND state = 'queued' ORDER BY n`, h.ServerID)
	if err != nil {
		return nil, false, err
	}
	for _, o := range queue {
		msg, err := s.post(ctx, h, o.convID, o.req)
		var he *HostError
		switch {
		case err == nil:
			changed = true
			if wakesOwnBot(msg, h.UID) {
				if c, ok, err := s.GetConversation(o.convID); err == nil && ok {
					in = append(in, incoming{conv: c, msgs: []Message{msg}})
				}
			}
		case errors.As(err, &he) && he.Status != http.StatusUnauthorized && he.Status != http.StatusTooManyRequests && he.Status < 500:
			changed = true
			if _, err := s.db.Exec(`UPDATE local_outbox SET state = 'failed' WHERE conv_id = ? AND msg_id = ?`, o.convID, o.msgID); err != nil {
				return in, changed, err
			}
		default:
			return in, changed, err
		}
	}
	return in, changed, nil
}

func wakesOwnBot(m Message, uid string) bool {
	for _, w := range m.WakeTargets {
		if strings.HasPrefix(w, "b:"+uid+":") {
			return true
		}
	}
	return false
}

// post sends one message and stores the host's copy of it.
func (s *Service) post(ctx context.Context, h HostConn, convID string, req SendMessageRequest) (Message, error) {
	var msg Message
	if err := s.call(ctx, h, http.MethodPost, convPath(convID, "messages"), req, &msg); err != nil {
		return Message{}, err
	}
	msg.ConvID = convID
	if _, err := s.storeMessages(convID, []Message{msg}, 0); err != nil {
		return Message{}, err
	}
	return msg, s.editConversation(convID, func(c *Conversation) {
		c.LastSeq = max(c.LastSeq, msg.Seq)
		if msg.Lane == LaneChat {
			c.LastSender = msg.SenderName
			if body := strings.Join(strings.Fields(msg.Body), " "); body != "" {
				c.LastPreview = clipRunes(body, 120)
			}
			if msg.CreatedAt.After(c.UpdatedAt) {
				c.UpdatedAt = msg.CreatedAt
			}
		}
		if msg.SenderKind == SenderPerson {
			c.ReadSeq, c.UnreadCount = max(c.ReadSeq, msg.Seq), 0
		}
	})
}

func (s *Service) editConversation(convID string, edit func(*Conversation)) error {
	return s.inTx(func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRow(`SELECT json FROM local_conversations WHERE conv_id = ?`, convID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var c Conversation
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return err
		}
		edit(&c)
		out, err := json.Marshal(c)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE local_conversations SET json = ?, updated_at = ? WHERE conv_id = ?`, string(out), c.UpdatedAt.UnixMilli(), convID)
		return err
	})
}

// SendMessage sends to the conversation's home host. When that host cannot
// be reached, what a person wrote is queued and sent by a later sync; what a
// Bot or an assistant says is not, since it would be out of date by then.
func (s *Service) SendMessage(ctx context.Context, convID string, req SendMessageRequest) (Message, error) {
	conv, ok, err := s.GetConversation(convID)
	if err != nil {
		return Message{}, err
	}
	if !ok {
		return Message{}, fmt.Errorf("im: no such conversation: %s", convID)
	}
	if req.MsgID == "" {
		if req.MsgID, err = newMsgID(); err != nil {
			return Message{}, err
		}
	}
	person := req.SenderKind == "" || req.SenderKind == SenderPerson
	h, connected := s.host(conv.HomeServerID)
	if !connected {
		h.ServerID = conv.HomeServerID
		err = ErrHostOffline
	} else if person {
		// Earlier messages first, so that the order is kept.
		var in []incoming
		in, _, err = s.flushOutbox(ctx, h)
		defer s.deliver(in)
		if !errors.Is(err, ErrHostOffline) {
			err = nil // trouble with an earlier message does not hold up this one
		}
	}
	var msg Message
	if err == nil {
		msg, err = s.post(ctx, h, convID, req)
	}
	if err != nil {
		if !person || !errors.Is(err, ErrHostOffline) {
			return Message{}, err
		}
		if msg, err = s.enqueue(h, convID, req); err != nil {
			return Message{}, err
		}
	}
	s.changed()
	return msg, nil
}

func (s *Service) enqueue(h HostConn, convID string, req SendMessageRequest) (Message, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return Message{}, err
	}
	now := time.Now()
	if _, err := s.db.Exec(`INSERT INTO local_outbox (conv_id, msg_id, server_id, request, state, created_at) VALUES (?, ?, ?, ?, 'queued', ?)
		ON CONFLICT (conv_id, msg_id) DO UPDATE SET request = excluded.request, state = 'queued'`,
		convID, req.MsgID, h.ServerID, string(raw), now.UnixMilli()); err != nil {
		return Message{}, err
	}
	return s.provisional(h, outboxRow{convID: convID, msgID: req.MsgID, state: deliveryQueued, req: req, created: fromMilli(now.UnixMilli())}), nil
}

// provisional shows an outbox row as a message. It has no Seq yet.
func (s *Service) provisional(h HostConn, o outboxRow) Message {
	s.mu.Lock()
	self := s.self
	s.mu.Unlock()
	m := Message{
		ConvID: o.convID, MsgID: o.msgID, Lane: o.req.Lane, Kind: o.req.Kind,
		SenderKind: SenderPerson, SenderUID: h.UID, SenderPersonID: self.PersonID, SenderHandle: h.Handle, SenderName: h.DisplayName,
		Body: o.req.Body, Mentions: o.req.Mentions, ReplyTo: o.req.ReplyTo, ExchangeID: o.req.ExchangeID,
		Collab: o.req.Collab, Exchange: o.req.Exchange, Attachments: o.req.Attachments,
		DeliveryState: o.state, CreatedAt: o.created,
	}
	if m.Lane == "" {
		m.Lane = LaneChat
	}
	if m.Kind == "" {
		m.Kind = MsgText
	}
	if m.SenderHandle == "" {
		m.SenderHandle = self.Handle
	}
	if m.SenderName == "" {
		m.SenderName = self.DisplayName
	}
	return m
}

// ---------- Contacts ----------

// UpsertDiscoveredLANPeer records a person seen on the LAN. Discovery is not
// authenticated: it never changes how far a contact is trusted.
func (s *Service) UpsertDiscoveredLANPeer(personID, handle, displayName, addr, serverID, tlsFP string) {
	personID, serverID, addr = strings.TrimSpace(personID), strings.TrimSpace(serverID), strings.TrimSpace(addr)
	key := personID
	if key == "" {
		key = lanKey(serverID, addr)
	}
	s.mu.Lock()
	self := personID != "" && personID == s.self.PersonID
	s.mu.Unlock()
	if self || key == "" {
		return
	}
	if _, err := s.db.Exec(`INSERT INTO local_contacts (key, person_id, handle, display_name, lan_addr, lan_server_id, tls_fp, trust, seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'discovered', ?)
		ON CONFLICT (key) DO UPDATE SET person_id = excluded.person_id, handle = excluded.handle, display_name = excluded.display_name, lan_addr = excluded.lan_addr,
			lan_server_id = excluded.lan_server_id, tls_fp = excluded.tls_fp, seen_at = excluded.seen_at`,
		key, personID, normHandle(handle), clipRunes(displayName, 80), addr, serverID, strings.TrimSpace(tlsFP), time.Now().UnixMilli()); err == nil {
		s.changed()
	}
}

// lanKey is the contact key of a LAN host whose owner is not known.
func lanKey(serverID, addr string) string {
	if serverID == "" {
		serverID = addr
	}
	if serverID == "" {
		return ""
	}
	return "lan:" + serverID
}

type contactRow struct {
	key, personID, handle, name, addr, serverID, trust, knockID string
	seen                                                        time.Time
}

func (s *Service) contactRows() ([]contactRow, error) {
	return collect(s.db, func(r *sql.Rows) (c contactRow, err error) {
		var seen int64
		err = r.Scan(&c.key, &c.personID, &c.handle, &c.name, &c.addr, &c.serverID, &c.trust, &c.knockID, &seen)
		c.seen = fromMilli(seen)
		return c, err
	}, `SELECT key, person_id, handle, display_name, lan_addr, lan_server_id, trust, knock_id, seen_at FROM local_contacts ORDER BY key`)
}

func (s *Service) directories() (map[string]DirectoryResponse, error) {
	type entry struct {
		id  string
		dir DirectoryResponse
	}
	list, err := collect(s.db, func(r *sql.Rows) (e entry, err error) {
		var raw string
		if err = r.Scan(&e.id, &raw); err == nil {
			err = json.Unmarshal([]byte(raw), &e.dir)
		}
		return e, err
	}, `SELECT server_id, json FROM local_directory`)
	out := map[string]DirectoryResponse{}
	for _, e := range list {
		out[e.id] = e.dir
	}
	return out, err
}

func contactKey(serverID string, p DirectoryPerson) string {
	if p.PersonID != "" {
		return p.PersonID
	}
	return "srv:" + serverID + ":" + p.UID
}

func selfIn(dir DirectoryResponse, uid string) DirectoryPerson {
	for _, p := range dir.People {
		if p.IsSelf || (uid != "" && p.UID == uid) {
			return p
		}
	}
	return DirectoryPerson{}
}

// ListContacts merges the people of the team server, of the paired LAN hosts
// and of LAN discovery. A person known in several ways is listed once.
func (s *Service) ListContacts() ([]Contact, error) {
	dirs, err := s.directories()
	if err != nil {
		return nil, err
	}
	rows, err := s.contactRows()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	selfID := s.self.PersonID
	s.mu.Unlock()
	primary, _ := s.Hosts()

	byKey := map[string]*Contact{}
	now := time.Now().UTC()
	for _, h := range s.allHosts() { // the primary comes first
		dir := dirs[h.ServerID]
		isPrimary := primary != nil && h.ServerID == primary.ServerID
		// The contact on somebody else's LAN host is the person who runs it;
		// its other guests are not this user's contacts. On the user's own
		// host every guest is one the user let in.
		ownHost := selfIn(dir, h.UID).Role == "admin"
		for _, p := range dir.People {
			if p.IsSelf || p.UID == h.UID || (p.PersonID != "" && p.PersonID == selfID) || (!isPrimary && !ownHost && p.Role != "admin") {
				continue
			}
			key := contactKey(h.ServerID, p)
			c := byKey[key]
			if c == nil {
				c = &Contact{
					Key: key, PersonID: p.PersonID, Handle: p.Handle, DisplayName: p.DisplayName, AvatarColor: p.AvatarColor,
					Trust: TrustAccepted, Route: routeOffline, ServerID: h.ServerID, ServerUID: p.UID, ExposedBots: p.ExposedBots, UpdatedAt: now,
				}
				byKey[key] = c
			}
			up := s.reachable(h.ServerID)
			if isPrimary {
				if up {
					c.Route = routeServer
				}
			} else {
				if c.LANServerID == "" || (up && c.Route != routeLAN) {
					c.LANServerID = h.ServerID
				}
				if up && c.Route == routeOffline {
					c.Route = routeLAN
				}
				if len(c.ExposedBots) == 0 {
					c.ExposedBots = p.ExposedBots
				}
			}
			c.Online = c.Online || (up && p.Online)
		}
	}

	byLAN := map[string]*Contact{}
	for _, c := range byKey {
		if c.LANServerID != "" {
			if h, ok := s.host(c.LANServerID); ok && selfIn(dirs[h.ServerID], h.UID).Role != "admin" {
				byLAN[c.LANServerID] = c
			}
		}
	}
	for _, r := range rows {
		if r.personID != "" && r.personID == selfID {
			continue
		}
		c := byKey[r.key]
		if c == nil && r.personID == "" {
			c = byLAN[r.serverID] // paired before its owner was known
		}
		if c != nil {
			if r.addr != "" {
				c.LANAddr = r.addr
			}
			if c.LANServerID == "" {
				c.LANServerID = r.serverID
			}
			if r.trust == TrustBlocked {
				c.Trust = TrustBlocked
			}
			continue
		}
		if r.name == "" && r.personID == "" && r.serverID == "" {
			continue // only a trust decision about somebody who is gone
		}
		c = &Contact{
			Key: r.key, PersonID: r.personID, Handle: r.handle, DisplayName: r.name, Trust: r.trust, KnockID: r.knockID,
			LANAddr: r.addr, LANServerID: r.serverID, Route: routeOffline, UpdatedAt: r.seen,
		}
		if now.Sub(r.seen) < discoveredOnline {
			c.Online, c.Route = true, routeLAN
		}
		if c.DisplayName == "" {
			c.DisplayName = c.Key
		}
		byKey[r.key] = c
	}

	out := make([]Contact, 0, len(byKey))
	for _, c := range byKey {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Trust == TrustAccepted) != (b.Trust == TrustAccepted) {
			return a.Trust == TrustAccepted
		}
		if a.DisplayName != b.DisplayName {
			return a.DisplayName < b.DisplayName
		}
		return a.Key < b.Key
	})
	return out, nil
}

// ResolveContact finds a contact by key, PersonID, @handle, server UID or
// exact display name. Accepted contacts win over ones merely seen on the
// LAN. A name that two accepted contacts share is an error.
func (s *Service) ResolveContact(query string) (Contact, bool, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return Contact{}, false, nil
	}
	list, err := s.ListContacts()
	if err != nil {
		return Contact{}, false, err
	}
	h := normHandle(q)
	for _, match := range []func(Contact) bool{
		func(c Contact) bool { return c.Key == q || c.PersonID == q || c.ServerUID == q },
		func(c Contact) bool { return c.Handle != "" && normHandle(c.Handle) == h },
		func(c Contact) bool { return c.DisplayName == q },
	} {
		var found []Contact
		for _, c := range list {
			if match(c) {
				found = append(found, c)
			}
		}
		if len(found) > 1 && found[1].Trust == TrustAccepted {
			return Contact{}, false, fmt.Errorf("im: %q matches several contacts; use the full key", q)
		}
		if len(found) > 0 {
			return found[0], true, nil
		}
	}
	return Contact{}, false, nil
}

// SetContactTrust records the user's decision about a contact.
func (s *Service) SetContactTrust(key, trust string) error {
	key = strings.TrimSpace(key)
	switch trust {
	case TrustDiscovered, TrustPendingOut, TrustPendingIn, TrustAccepted, TrustBlocked:
	default:
		return fmt.Errorf("im: unknown trust state %q", trust)
	}
	if key == "" {
		return errors.New("im: a contact key is required")
	}
	personID := ""
	if passport.ValidPersonID(key) {
		personID = key
	}
	if _, err := s.db.Exec(`INSERT INTO local_contacts (key, person_id, trust) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET trust = excluded.trust`, key, personID, trust); err != nil {
		return err
	}
	s.changed()
	return nil
}

// ---------- LAN knocks ----------

// KnockLANContact asks the LAN host at targetURL to pair, signed with pp.
// Call PollOutboundKnocks until its owner has decided.
func (s *Service) KnockLANContact(ctx context.Context, targetURL, tlsFP string, pp *passport.Passport, note, callbackURL, callbackTLSFP string) (ContactKnockRecord, error) {
	var none ContactKnockRecord
	base := strings.TrimRight(strings.TrimSpace(targetURL), "/")
	if base == "" {
		return none, errors.New("im: the address of the LAN host is required")
	}
	if !strings.Contains(base, "://") {
		scheme := "http://"
		if strings.TrimSpace(tlsFP) != "" {
			scheme = "https://"
		}
		base = scheme + base
	}
	pinFP := strings.TrimSpace(tlsFP)
	if pinFP == "" && strings.HasPrefix(strings.ToLower(base), "https://") {
		// Trust-on-first-knock for self-signed LAN hosts when no out-of-band fingerprint
		// was pasted: capture and pin the leaf certificate's SHA-256 fingerprint so every
		// subsequent poll and authenticated request verifies that exact certificate.
		if probed, perr := probeLANCertFingerprint(ctx, base); perr == nil && probed != "" {
			pinFP = probed
		}
	}
	h := HostConn{BaseURL: base, TLSFingerprint: pinFP}
	// Whom are we knocking at? The signature names it, so the knock cannot be
	// passed on to another host.
	var info struct {
		ServerID string `json:"server_id"`
		Name     string `json:"name"`
	}
	if err := s.call(ctx, h, http.MethodGet, "/v2/info", nil, &info); err != nil {
		return none, err
	}
	req, key, err := NewKnockRequest(pp, info.ServerID, time.Now())
	if err != nil {
		return none, err
	}
	req.Note, req.CallbackURL, req.CallbackTLSFP = note, callbackURL, callbackTLSFP
	var rec ContactKnockRecord
	if err := s.call(ctx, h, http.MethodPost, "/v2/im/knock", req, &rec); err != nil {
		return none, err
	}
	if rec.ID == "" {
		return none, errors.New("im: unreadable answer to the knock")
	}

	err = s.inTx(func(tx *sql.Tx) error {
		var contact string
		err := tx.QueryRow(`SELECT key FROM local_contacts WHERE lan_server_id = ? ORDER BY person_id = '', seen_at DESC LIMIT 1`, info.ServerID).Scan(&contact)
		if errors.Is(err, sql.ErrNoRows) {
			contact = lanKey(info.ServerID, base)
			name := info.Name
			if name == "" {
				name = base
			}
			addr := base
			if u, perr := url.Parse(base); perr == nil {
				addr = u.Host
			}
			_, err = tx.Exec(`INSERT INTO local_contacts (key, display_name, lan_addr, lan_server_id, tls_fp, trust, seen_at) VALUES (?, ?, ?, ?, ?, 'pending_out', ?)`,
				contact, name, addr, info.ServerID, h.TLSFingerprint, time.Now().UnixMilli())
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE local_contacts SET trust = 'pending_out', knock_id = ? WHERE key = ?`, rec.ID, contact); err != nil {
			return err
		}
		// Knocking again replaces the earlier knock at this host.
		if _, err := tx.Exec(`DELETE FROM outbound_knocks WHERE server_id = ?`, info.ServerID); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO outbound_knocks (id, server_id, server_name, base_url, tls_fp, contact_key, x25519_priv, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.ID, info.ServerID, info.Name, base, h.TLSFingerprint, contact, b64url.EncodeToString(key.Bytes()), time.Now().UnixMilli())
		return err
	})
	if err != nil {
		return none, err
	}
	s.changed()
	return rec, nil
}

type outboundKnock struct {
	id, serverID, serverName, baseURL, tlsFP, contact, priv string
}

// PollOutboundKnocks asks after every knock that waits for an answer and
// returns the hosts that said yes, each once. They are connected at once; the
// caller keeps their tokens (this package stores none) and passes them to
// SetHosts from then on.
func (s *Service) PollOutboundKnocks(ctx context.Context) ([]ApprovedLANPeer, error) {
	knocks, err := collect(s.db, func(r *sql.Rows) (k outboundKnock, err error) {
		err = r.Scan(&k.id, &k.serverID, &k.serverName, &k.baseURL, &k.tlsFP, &k.contact, &k.priv)
		return k, err
	}, `SELECT id, server_id, server_name, base_url, tls_fp, contact_key, x25519_priv FROM outbound_knocks ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	var approved []ApprovedLANPeer
	var errs []error
	for _, k := range knocks {
		peer, ok, err := s.pollKnock(ctx, k)
		if err != nil {
			errs = append(errs, fmt.Errorf("knock at %s: %w", k.baseURL, err))
		}
		if ok {
			approved = append(approved, peer)
		}
	}
	return approved, errors.Join(errs...)
}

func (s *Service) pollKnock(ctx context.Context, k outboundKnock) (peer ApprovedLANPeer, ok bool, err error) {
	h := HostConn{ServerID: k.serverID, BaseURL: k.baseURL, TLSFingerprint: k.tlsFP}
	var rec ContactKnockRecord
	err = s.call(ctx, h, http.MethodGet, "/v2/im/knock/"+url.PathEscape(k.id), nil, &rec)
	var he *HostError
	if errors.As(err, &he) && he.Status == http.StatusNotFound {
		rec.Status, err = KnockDenied, nil // it expired there
	}
	if err != nil {
		return peer, false, err
	}
	switch rec.Status {
	case KnockPending:
		return peer, false, nil
	case KnockDenied:
		return peer, false, s.settleKnock(k, TrustDiscovered)
	case KnockApproved:
	default:
		return peer, false, fmt.Errorf("unknown status %q", rec.Status)
	}
	raw, err := b64url.DecodeString(k.priv)
	if err != nil {
		return peer, false, err
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return peer, false, err
	}
	rec.ID = k.id
	token, err := OpenKnockToken(key, rec)
	if err != nil {
		return peer, false, err
	}
	peer = ApprovedLANPeer{
		KnockID: k.id, ServerID: k.serverID, ServerName: k.serverName, BaseURL: k.baseURL, TLSFingerprint: k.tlsFP,
		Token: token, UID: rec.IssuedUID, Handle: rec.IssuedHandle,
	}
	err = s.db.QueryRow(`SELECT person_id, display_name FROM local_contacts WHERE key = ?`, k.contact).Scan(&peer.PersonID, &peer.DisplayName)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return peer, false, err
	}
	if err := s.settleKnock(k, TrustAccepted); err != nil {
		return peer, false, err
	}
	s.mu.Lock()
	conn := HostConn{
		ServerID: peer.ServerID, ServerName: peer.ServerName, BaseURL: peer.BaseURL, Token: peer.Token, UID: peer.UID, Handle: peer.Handle,
		DisplayName: s.self.DisplayName, PersonID: s.self.PersonID, TLSFingerprint: peer.TLSFingerprint, LANOnly: true,
	}
	peers := []HostConn{conn}
	for _, p := range s.peers {
		if p.ServerID != conn.ServerID {
			peers = append(peers, p)
		}
	}
	s.peers = peers
	s.mu.Unlock()
	s.changed()
	return peer, true, nil
}

// settleKnock ends a knock. A contact the user blocked meanwhile stays blocked.
func (s *Service) settleKnock(k outboundKnock, trust string) error {
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE local_contacts SET trust = ?, knock_id = '' WHERE key = ? AND trust <> 'blocked'`, trust, k.contact); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM outbound_knocks WHERE server_id = ? AND id = ?`, k.serverID, k.id)
		return err
	})
	if err == nil && trust != TrustAccepted {
		s.changed()
	}
	return err
}

// ListHostKnocks fetches all contact knock requests recorded on a connected
// host where the caller is an admin (such as this device's own LANOnly host).
func (s *Service) ListHostKnocks(ctx context.Context, serverID string) ([]ContactKnockRecord, error) {
	h, ok := s.host(strings.TrimSpace(serverID))
	if !ok {
		return nil, ErrHostOffline
	}
	var list []ContactKnockRecord
	if err := s.call(ctx, h, http.MethodGet, "/v2/im/knocks", nil, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// DecideHostKnock approves or denies an inbound contact knock on serverID.
func (s *Service) DecideHostKnock(ctx context.Context, serverID, knockID string, approve bool) (ContactKnockRecord, error) {
	h, ok := s.host(strings.TrimSpace(serverID))
	if !ok {
		return ContactKnockRecord{}, ErrHostOffline
	}
	var rec ContactKnockRecord
	err := s.call(ctx, h, http.MethodPost, "/v2/im/knocks/"+url.PathEscape(strings.TrimSpace(knockID))+"/decide", ContactKnockDecision{Approve: approve}, &rec)
	if err != nil {
		return ContactKnockRecord{}, err
	}
	s.changed()
	return rec, nil
}

func probeLANCertFingerprint(ctx context.Context, baseURL string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 3 * time.Second},
		Config:    &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // TOFU leaf fingerprint capture only
	}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return "", errors.New("not a TLS connection")
	}
	certs := tc.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("peer presented no TLS certificate")
	}
	return passport.CertFingerprint(certs[0].Raw), nil
}

// ---------- Conversations ----------

// ListConversations returns the conversations of every host, the latest
// first. filter is "" or "all", "people" or "dm", "bots", or "groups".
func (s *Service) ListConversations(filter string) ([]Conversation, error) {
	switch filter {
	case "", "all", "people", "dm", "bots", "groups":
	default:
		return nil, fmt.Errorf("im: unknown conversation filter %q", filter)
	}
	list, err := s.conversations(`ORDER BY updated_at DESC, conv_id`)
	if err != nil {
		return nil, err
	}
	out := make([]Conversation, 0, len(list))
	for _, c := range list {
		group, bot := c.Kind == ConvGroup, hasBot(c)
		switch filter {
		case "people", "dm":
			if group || bot {
				continue
			}
		case "bots":
			if group || !bot {
				continue
			}
		case "groups":
			if !group {
				continue
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// GetConversation returns one conversation of the replica.
func (s *Service) GetConversation(convID string) (Conversation, bool, error) {
	list, err := s.conversations(`WHERE conv_id = ?`, convID)
	if err != nil || len(list) == 0 {
		return Conversation{}, false, err
	}
	return list[0], true, nil
}

func hasBot(c Conversation) bool {
	for _, m := range c.Members {
		if m.Kind == "bot" {
			return true
		}
	}
	return false
}

// conversations reads the replica and adds what is only known locally:
// whether a whispered draft waits, and whether the other side is blocked.
func (s *Service) conversations(where string, args ...any) ([]Conversation, error) {
	list, err := collect(s.db, scanJSON[Conversation], `SELECT json FROM local_conversations `+where, args...)
	if err != nil {
		return nil, err
	}
	str := func(r *sql.Rows) (v string, err error) { err = r.Scan(&v); return v, err }
	drafts, err := collect(s.db, str, `SELECT conv_id FROM whisper_drafts WHERE dismissed = 0`)
	if err != nil {
		return nil, err
	}
	blocked, err := collect(s.db, str, `SELECT key FROM local_contacts WHERE trust = 'blocked'`)
	if err != nil {
		return nil, err
	}
	has := map[string]bool{}
	for _, id := range drafts {
		has["draft "+id] = true
	}
	for _, key := range blocked {
		has["blocked "+key] = true
	}
	for i := range list {
		c := &list[i]
		c.HasDraft = has["draft "+c.ID]
		if c.Kind != ConvDM {
			continue
		}
		for _, m := range c.Members {
			if has["blocked "+contactKey(c.HomeServerID, DirectoryPerson{UID: m.UID, PersonID: m.PersonID})] {
				c.Muted = true
			}
		}
	}
	return list, nil
}

// uidOn returns the contact's account on a host, or "".
func uidOn(dirs map[string]DirectoryResponse, serverID string, c Contact) string {
	if c.ServerID == serverID && c.ServerUID != "" {
		return c.ServerUID
	}
	if c.PersonID == "" {
		return ""
	}
	for _, p := range dirs[serverID].People {
		if p.PersonID == c.PersonID {
			return p.UID
		}
	}
	return ""
}

// OpenOrCreateDM opens the conversation with a contact, or with one of the
// contact's Bots. It lives on the primary team server when the contact has an
// account there, else on the LAN host the two share. A host that is offline
// is passed over for the next one; if none answers, a conversation that is
// already in the replica is returned.
func (s *Service) OpenOrCreateDM(ctx context.Context, contactKey string, peerBotID string) (Conversation, error) {
	c, ok, err := s.ResolveContact(contactKey)
	if err != nil {
		return Conversation{}, err
	}
	if !ok {
		return Conversation{}, fmt.Errorf("im: no such contact: %s", contactKey)
	}
	if c.Trust == TrustBlocked {
		return Conversation{}, errors.New("im: this contact is blocked")
	}
	dirs, err := s.directories()
	if err != nil {
		return Conversation{}, err
	}

	type target struct {
		h   HostConn
		uid string
	}
	primary, peers := s.Hosts()
	var targets []target
	for _, p := range peers {
		if uid := uidOn(dirs, p.ServerID, c); uid != "" || (p.ServerID == c.LANServerID && c.PersonID != "") {
			targets = append(targets, target{p, uid})
		}
	}
	// When each has paired with the other there are two hosts to choose from.
	// Both devices choose the same one, so they end up in one conversation.
	sort.Slice(targets, func(i, j int) bool { return targets[i].h.ServerID < targets[j].h.ServerID })
	if primary != nil {
		if uid := uidOn(dirs, primary.ServerID, c); uid != "" {
			targets = append([]target{{*primary, uid}}, targets...)
		}
	}
	if len(targets) == 0 {
		return Conversation{}, fmt.Errorf("im: %s cannot be reached through any connected host; pair with them first", c.DisplayName)
	}

	var firstErr error
	for _, t := range targets {
		req := CreateConversationRequest{Kind: ConvDM, PeerUID: t.uid, PeerBotID: peerBotID}
		if t.uid == "" {
			req.PeerPersonID = c.PersonID
		}
		conv, err := s.create(ctx, t.h, req)
		if err == nil {
			return conv, nil
		}
		if !errors.Is(err, ErrHostOffline) {
			return Conversation{}, err
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	list, err := s.ListConversations("all")
	if err != nil {
		return Conversation{}, err
	}
	for _, t := range targets {
		for _, conv := range list {
			if conv.HomeServerID == t.h.ServerID && isDMWith(conv, t.uid, peerBotID) {
				return conv, nil
			}
		}
	}
	return Conversation{}, firstErr
}

// isDMWith reports whether c is the DM with uid, or with uid's Bot botID.
func isDMWith(c Conversation, uid, botID string) bool {
	if c.Kind != ConvDM || uid == "" {
		return false
	}
	person := false
	for _, m := range c.Members {
		if m.Kind == "bot" {
			return botID != "" && m.UID == uid && m.BotID == botID
		}
		person = person || m.UID == uid
	}
	return person && botID == ""
}

func (s *Service) create(ctx context.Context, h HostConn, req CreateConversationRequest) (Conversation, error) {
	var c Conversation
	if err := s.call(ctx, h, http.MethodPost, "/v2/im/conversations", req, &c); err != nil {
		return Conversation{}, err
	}
	return s.keep(h, c)
}

// keep stores a conversation a host just answered with and returns it as the
// replica has it.
func (s *Service) keep(h HostConn, c Conversation) (Conversation, error) {
	mine, _, err := s.saveConversation(h, c)
	if err != nil {
		return Conversation{}, err
	}
	if !mine {
		return Conversation{}, fmt.Errorf("im: conversation %s belongs to another host", c.ID)
	}
	s.changed()
	out, _, err := s.GetConversation(c.ID)
	return out, err
}

// CreateGroup creates a group on the host homeServerID. When that is empty it
// is the primary team server, or else this machine's own LAN host. memberKeys
// are contacts (anything ResolveContact takes) or user IDs of that host.
func (s *Service) CreateGroup(ctx context.Context, title string, homeServerID string, memberKeys []string, bots []Member) (Conversation, error) {
	dirs, err := s.directories()
	if err != nil {
		return Conversation{}, err
	}
	primary, peers := s.Hosts()
	if homeServerID == "" && primary != nil {
		homeServerID = primary.ServerID
	}
	if homeServerID == "" {
		for _, p := range peers {
			if selfIn(dirs[p.ServerID], p.UID).Role == "admin" {
				homeServerID = p.ServerID
				break
			}
		}
	}
	h, ok := s.host(homeServerID)
	if !ok {
		return Conversation{}, errors.New("im: no connected host to create the group on")
	}
	uids, err := s.uidsOn(dirs, h, memberKeys)
	if err != nil {
		return Conversation{}, err
	}
	return s.create(ctx, h, CreateConversationRequest{
		Kind: ConvGroup, Title: title, MemberUIDs: uids, BotSeats: seatsOn(dirs, h, bots),
	})
}

// uidsOn turns contacts into user IDs of a host. What is not a contact is
// passed on for the host to resolve.
func (s *Service) uidsOn(dirs map[string]DirectoryResponse, h HostConn, keys []string) ([]string, error) {
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		c, ok, err := s.ResolveContact(key)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, key)
			continue
		}
		uid := uidOn(dirs, h.ServerID, c)
		if uid == "" {
			return nil, fmt.Errorf("im: %s has no account on %s", c.DisplayName, h.ServerID)
		}
		out = append(out, uid)
	}
	return out, nil
}

// seatsOn fills in the owner of each Bot seat: the user when none is given,
// else the account the owner's passport has on the host.
func seatsOn(dirs map[string]DirectoryResponse, h HostConn, bots []Member) []Member {
	out := append([]Member(nil), bots...)
	for i := range out {
		b := &out[i]
		if b.PersonID != "" {
			if uid := uidOn(dirs, h.ServerID, Contact{PersonID: b.PersonID}); uid != "" {
				b.UID = uid
			}
		}
		if b.UID == "" && b.OwnerHandle != "" {
			b.UID = "@" + normHandle(b.OwnerHandle)
		}
		if b.UID == "" {
			b.UID = h.UID
		}
	}
	return out
}

// UpdateGroupMembers adds and removes members of a group. AddUIDs may be
// contacts, as for CreateGroup.
func (s *Service) UpdateGroupMembers(ctx context.Context, convID string, req UpdateMembersRequest) (Conversation, error) {
	conv, ok, err := s.GetConversation(convID)
	if err != nil {
		return Conversation{}, err
	}
	if !ok {
		return Conversation{}, fmt.Errorf("im: no such conversation: %s", convID)
	}
	h, ok := s.host(conv.HomeServerID)
	if !ok {
		return Conversation{}, ErrHostOffline
	}
	dirs, err := s.directories()
	if err != nil {
		return Conversation{}, err
	}
	if req.AddUIDs, err = s.uidsOn(dirs, h, req.AddUIDs); err != nil {
		return Conversation{}, err
	}
	req.AddBots = seatsOn(dirs, h, req.AddBots)
	var out Conversation
	if err := s.call(ctx, h, http.MethodPatch, convPath(convID, "members"), req, &out); err != nil {
		return Conversation{}, err
	}
	return s.keep(h, out)
}

// ---------- Messages ----------

// ListMessages returns the latest messages of a conversation, oldest first,
// then what is still in the outbox. lane is "" or "all", "chat" or
// "exchange"; exchangeID, when set, keeps one exchange.
func (s *Service) ListMessages(convID string, lane string, exchangeID string, limit int) ([]Message, error) {
	if lane == "all" {
		lane = ""
	}
	if limit <= 0 {
		limit = listDefault
	}
	msgs, err := collect(s.db, scanJSON[Message], `SELECT json FROM local_messages
		WHERE conv_id = ? AND (? = '' OR lane = ?) AND (? = '' OR exchange_id = ?) ORDER BY seq DESC LIMIT ?`,
		convID, lane, lane, exchangeID, exchangeID, limit)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	msgs = collapseExchanges(msgs)

	type pending struct {
		outboxRow
		serverID string
	}
	queue, err := collect(s.db, func(r *sql.Rows) (p pending, err error) {
		var raw string
		var created int64
		if err = r.Scan(&p.convID, &p.msgID, &p.state, &raw, &created, &p.serverID); err == nil {
			p.created = fromMilli(created)
			err = json.Unmarshal([]byte(raw), &p.req)
		}
		return p, err
	}, `SELECT conv_id, msg_id, state, request, created_at, server_id FROM local_outbox WHERE conv_id = ? ORDER BY n`, convID)
	if err != nil {
		return nil, err
	}
	for _, p := range queue {
		h, _ := s.host(p.serverID)
		m := s.provisional(h, p.outboxRow)
		if (lane == "" || m.Lane == lane) && (exchangeID == "" || m.ExchangeID == exchangeID) {
			msgs = append(msgs, m)
		}
	}
	return msgs, nil
}

// collapseExchanges keeps one summary per exchange: where the first one
// stands, with what the last one says.
func collapseExchanges(msgs []Message) []Message {
	first := map[string]int{}
	out := msgs[:0]
	for _, m := range msgs {
		if m.Kind == MsgExchangeSummary && m.ExchangeID != "" {
			if i, ok := first[m.ExchangeID]; ok {
				out[i].Body, out[i].Exchange = m.Body, m.Exchange
				continue
			}
			first[m.ExchangeID] = len(out)
		}
		out = append(out, m)
	}
	return out
}

// MarkRead moves the read cursor of a conversation. It shows at once; when
// the host is offline, the next sync tells it.
func (s *Service) MarkRead(ctx context.Context, convID string, readSeq int64) error {
	conv, ok, err := s.GetConversation(convID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("im: no such conversation: %s", convID)
	}
	readSeq = min(readSeq, conv.LastSeq)
	if readSeq <= conv.ReadSeq {
		return nil
	}
	h, connected := s.host(conv.HomeServerID)
	var unread int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM local_messages WHERE conv_id = ? AND lane = 'chat' AND seq > ?
		AND json_extract(json, '$.sender_uid') <> ?`, convID, readSeq, h.UID).Scan(&unread); err != nil {
		return err
	}
	if err := s.editConversation(convID, func(c *Conversation) {
		if readSeq > c.ReadSeq {
			c.ReadSeq, c.UnreadCount = readSeq, unread
		}
	}); err != nil {
		return err
	}
	if _, err := s.db.Exec(`UPDATE local_conversations SET pending_read = MAX(pending_read, ?) WHERE conv_id = ?`, readSeq, convID); err != nil {
		return err
	}
	s.changed()
	if !connected {
		return nil
	}
	err = s.call(ctx, h, http.MethodPost, convPath(convID, "read"), ReadReceiptRequest{ReadSeq: readSeq}, nil)
	if errors.Is(err, ErrHostOffline) {
		return nil
	}
	return err
}
