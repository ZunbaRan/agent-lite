package refs

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Source says how a link came to be. Links of different sources between the
// same objects are separate rows, so editing a text never drops a link the
// user made by hand.
type Source string

// The link sources.
const (
	SourceMessage Source = "message" // a mention in a chat message
	SourceManual  Source = "manual"  // made on purpose
	SourceBody    Source = "body"    // a mention in a note, wiki page or other body
)

func (s Source) valid() bool { return s == SourceMessage || s == SourceManual || s == SourceBody }

// ErrNoAccess means the reader may not see the object.
var ErrNoAccess = errors.New("refs: not accessible to this reader")

// Link is one row of reference_links.
type Link struct {
	ID        int64     `json:"id"`
	From      string    `json:"from_uri"`
	To        string    `json:"to_uri"`
	ToKind    Kind      `json:"to_kind"`
	Label     string    `json:"label,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Source    Source    `json:"source"`
	CreatedAt time.Time `json:"created_at"`
}

// Query limits and scopes a read.
type Query struct {
	// ViewerProjects are the projects the reader has; CanAccess judges by them.
	ViewerProjects []string
	// Unfiltered skips CanAccess, for the app's own bookkeeping. Never set it
	// for a result that reaches an agent or another person.
	Unfiltered bool
	Limit      int // default 100, at most 500
}

const (
	defaultLimit = 100
	maxLimit     = 500
	maxScan      = 5000 // rows read before filtering
	maxDepth     = 4
	maxNodes     = 200
	excerptRunes = 280
)

func (q Query) limit() int {
	if q.Limit <= 0 {
		return defaultLimit
	}
	return min(q.Limit, maxLimit)
}

// Graph reads and writes the links in one database.
//
// The app's state.db allows a single open connection. A query started while
// another one's rows are open would wait for itself forever, so every read goes
// through queryLinks, which drains and closes its rows first; hooks run after
// that and may use the same database.
type Graph struct {
	db   *sql.DB
	owns bool

	// CanAccess decides whether a reader with these projects may see target.
	// nil allows everything. Set the hooks before the graph is shared.
	CanAccess func(viewerProjects []string, target Ref) bool
	// ViewerProjects names the projects of a session, as the reader for tools.
	ViewerProjects func(sessionID string) []string
	// Resolve describes an object for people and agents. ok is false when it
	// does not exist.
	Resolve func(ctx context.Context, target Ref) (title, body string, ok bool, err error)
}

const schema = `
CREATE TABLE IF NOT EXISTS reference_links (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	from_uri TEXT NOT NULL,
	to_uri TEXT NOT NULL,
	to_kind TEXT NOT NULL,
	label TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL CHECK (source IN ('message', 'manual', 'body')),
	created_at INTEGER NOT NULL,
	UNIQUE (from_uri, to_uri, source)
);
CREATE INDEX IF NOT EXISTS idx_reference_links_to ON reference_links(to_uri, created_at);
CREATE INDEX IF NOT EXISTS idx_reference_links_session ON reference_links(session_id);
CREATE TABLE IF NOT EXISTS reference_excerpts (
	from_uri TEXT NOT NULL,
	to_uri TEXT NOT NULL,
	session_id TEXT NOT NULL DEFAULT '',
	card TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (from_uri, to_uri)
);
CREATE INDEX IF NOT EXISTS idx_reference_excerpts_session ON reference_excerpts(session_id);
`

// NewGraph uses an open database, such as state.db, and adds the tables to it. The
// caller keeps ownership of db.
func NewGraph(db *sql.DB) (*Graph, error) {
	if db == nil {
		return nil, errors.New("refs: nil database")
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("refs: schema: %w", err)
	}
	return &Graph{db: db}, nil
}

// Open opens or creates a database file. Close the graph when done.
func Open(path string) (*Graph, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("refs: database path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(3000)", path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	g, err := NewGraph(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	g.owns = true
	return g, nil
}

// Close closes a database made by Open and leaves one given to NewGraph alone.
func (g *Graph) Close() error {
	if g == nil || !g.owns {
		return nil
	}
	return g.db.Close()
}

// ---------- writes ----------

const upsertLink = `
INSERT INTO reference_links (from_uri, to_uri, to_kind, label, session_id, source, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (from_uri, to_uri, source) DO UPDATE SET
	label = CASE WHEN excluded.label <> '' THEN excluded.label ELSE label END,
	session_id = CASE WHEN session_id = '' THEN excluded.session_id ELSE session_id END
`

func linkArgs(from, to Ref, label, sessionID string, source Source) []any {
	return []any{from.String(), to.String(), string(to.Kind), cleanLabel(label), sessionID, string(source), time.Now().UnixMilli()}
}

// Link records from -> to. Linking again keeps the row and its time, and
// updates the label if one is given.
func (g *Graph) Link(ctx context.Context, from, to Ref, label, sessionID string, source Source) (Link, error) {
	if err := errors.Join(from.Validate(), to.Validate()); err != nil {
		return Link{}, err
	}
	if from == to {
		return Link{}, invalid("an object cannot reference itself")
	}
	if !source.valid() {
		return Link{}, fmt.Errorf("refs: unknown source %q", source)
	}
	// QueryRow closes its rows in Scan.
	row := g.db.QueryRowContext(ctx, upsertLink+" RETURNING "+linkColumns, linkArgs(from, to, label, sessionID, source)...)
	l, err := scanLink(row)
	if err != nil {
		return Link{}, fmt.Errorf("refs: link: %w", err)
	}
	return l, nil
}

// Unlink removes from -> to for one source, or for every source when source is
// "". It reports whether there was such a link.
func (g *Graph) Unlink(ctx context.Context, from, to Ref, source Source) (bool, error) {
	if source != "" && !source.valid() {
		return false, fmt.Errorf("refs: unknown source %q", source)
	}
	res, err := g.db.ExecContext(ctx, `DELETE FROM reference_links WHERE from_uri = ? AND to_uri = ? AND (? = '' OR source = ?)`,
		from.String(), to.String(), string(source), string(source))
	if err != nil {
		return false, fmt.Errorf("refs: unlink: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ExtractAndLinkMessage links a message to everything it mentions and returns
// the mentions, one per target. Calling it again for an edited message replaces
// the message's earlier links.
func (g *Graph) ExtractAndLinkMessage(ctx context.Context, sessionID, messageID, text string) ([]Mention, error) {
	from, err := MessageRef(sessionID, messageID)
	if err != nil {
		return nil, err
	}
	return g.syncMentions(ctx, from, sessionID, SourceMessage, text)
}

// ExtractAndLinkBody does the same for a stored text such as a note.
func (g *Graph) ExtractAndLinkBody(ctx context.Context, from Ref, sessionID, text string) ([]Mention, error) {
	if err := from.Validate(); err != nil {
		return nil, err
	}
	return g.syncMentions(ctx, from, sessionID, SourceBody, text)
}

func (g *Graph) syncMentions(ctx context.Context, from Ref, sessionID string, source Source, text string) ([]Mention, error) {
	var mentions []Mention
	want := map[string]bool{}
	for _, m := range ExtractMentions(text) {
		if uri := m.Ref.String(); m.Ref != from && !want[uri] {
			want[uri] = true
			mentions = append(mentions, m)
		}
	}

	// The transaction holds the only connection: everything below uses tx.
	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("refs: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	have, err := queryLinks(ctx, tx, `WHERE from_uri = ? AND source = ?`, from.String(), string(source))
	if err != nil {
		return nil, err
	}
	for _, l := range have {
		if !want[l.To] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM reference_links WHERE id = ?`, l.ID); err != nil {
				return nil, fmt.Errorf("refs: drop old mention: %w", err)
			}
		}
	}
	for _, m := range mentions {
		if _, err := tx.ExecContext(ctx, upsertLink, linkArgs(from, m.Ref, m.Label, sessionID, source)...); err != nil {
			return nil, fmt.Errorf("refs: link mention: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("refs: %w", err)
	}
	return mentions, nil
}

// DeleteBySession removes every link and frozen excerpt made in a session and
// reports how many links went. Links from elsewhere to the session stay: their
// texts still mention it.
func (g *Graph) DeleteBySession(ctx context.Context, sessionID string) (int64, error) {
	if sessionID == "" {
		return 0, errors.New("refs: session ID is required")
	}
	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("refs: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM reference_links WHERE session_id = ?`, sessionID)
	if err != nil {
		return 0, fmt.Errorf("refs: delete session links: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM reference_excerpts WHERE session_id = ?`, sessionID); err != nil {
		return 0, fmt.Errorf("refs: delete session excerpts: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// ---------- reads ----------

const linkColumns = `id, from_uri, to_uri, to_kind, label, session_id, source, created_at`

type scanner interface{ Scan(dest ...any) error }

func scanLink(s scanner) (Link, error) {
	var l Link
	var ms int64
	err := s.Scan(&l.ID, &l.From, &l.To, &l.ToKind, &l.Label, &l.SessionID, &l.Source, &ms)
	l.CreatedAt = time.UnixMilli(ms).UTC()
	return l, err
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// queryLinks reads the matching links, newest first, and closes the rows before
// it returns.
func queryLinks(ctx context.Context, q querier, where string, args ...any) ([]Link, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM reference_links %s ORDER BY created_at DESC, id DESC LIMIT %d`, linkColumns, where, maxScan), args...)
	if err != nil {
		return nil, fmt.Errorf("refs: query: %w", err)
	}
	var out []Link
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("refs: scan: %w", err)
		}
		out = append(out, l)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("refs: query: %w", err)
	}
	return out, nil
}

// Allowed reports whether the reader may see target.
func (g *Graph) Allowed(q Query, target Ref) bool {
	return q.Unfiltered || g.CanAccess == nil || g.CanAccess(q.ViewerProjects, target)
}

// access remembers verdicts within one read. A URI that does not parse is not
// shown.
func (g *Graph) access(q Query) func(uri string) bool {
	seen := map[string]bool{}
	return func(uri string) bool {
		ok, known := seen[uri]
		if !known {
			ref, err := Parse(uri)
			ok = err == nil && g.Allowed(q, ref)
			seen[uri] = ok
		}
		return ok
	}
}

// visible keeps the links whose two ends the reader may see. A link is itself
// information about both.
func visible(links []Link, can func(string) bool, limit int) []Link {
	out := []Link{}
	for _, l := range links {
		if len(out) >= limit {
			break
		}
		if can(l.From) && can(l.To) {
			out = append(out, l)
		}
	}
	return out
}

func (g *Graph) outRows(ctx context.Context, from Ref) ([]Link, error) {
	if from.Kind == KindSession {
		// What a session's messages mention, the session references.
		return queryLinks(ctx, g.db, `WHERE from_uri = ? OR (session_id = ? AND source = 'message')`, from.String(), from.ID)
	}
	return queryLinks(ctx, g.db, `WHERE from_uri = ?`, from.String())
}

func (g *Graph) backRows(ctx context.Context, to Ref) ([]Link, error) {
	return queryLinks(ctx, g.db, `WHERE to_uri = ?`, to.String())
}

func (g *Graph) read(ctx context.Context, r Ref, q Query, rows func(context.Context, Ref) ([]Link, error)) ([]Link, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	if !g.Allowed(q, r) {
		return nil, ErrNoAccess
	}
	links, err := rows(ctx, r)
	if err != nil {
		return nil, err
	}
	return visible(links, g.access(q), q.limit()), nil
}

// Outlinks lists what an object references, newest first. For a session that
// includes the mentions in its messages.
func (g *Graph) Outlinks(ctx context.Context, from Ref, q Query) ([]Link, error) {
	return g.read(ctx, from, q, g.outRows)
}

// Backlinks lists what references an object, newest first.
func (g *Graph) Backlinks(ctx context.Context, to Ref, q Query) ([]Link, error) {
	return g.read(ctx, to, q, g.backRows)
}

// RelatedItem is an object referenced from the same places as another.
type RelatedItem struct {
	URI    string `json:"uri"`
	Kind   Kind   `json:"kind"`
	Label  string `json:"label,omitempty"`
	Shared int    `json:"shared"` // how many places reference both
}

// Related lists the objects co-referenced with target, the most shared first.
func (g *Graph) Related(ctx context.Context, target Ref, q Query) ([]RelatedItem, error) {
	if err := target.Validate(); err != nil {
		return nil, err
	}
	if !g.Allowed(q, target) {
		return nil, ErrNoAccess
	}
	uri := target.String()
	links, err := queryLinks(ctx, g.db, `WHERE to_uri <> ? AND from_uri IN (SELECT from_uri FROM reference_links WHERE to_uri = ?)`, uri, uri)
	if err != nil {
		return nil, err
	}
	items := map[string]*RelatedItem{}
	from := map[[2]string]bool{} // a place counts once, whatever the sources
	for _, l := range visible(links, g.access(q), maxScan) {
		it := items[l.To]
		if it == nil {
			it = &RelatedItem{URI: l.To, Kind: l.ToKind}
			items[l.To] = it
		}
		if it.Label == "" {
			it.Label = l.Label
		}
		if k := [2]string{l.To, l.From}; !from[k] {
			from[k] = true
			it.Shared++
		}
	}
	out := make([]RelatedItem, 0, len(items))
	for _, it := range items {
		out = append(out, *it)
	}
	slices.SortFunc(out, func(a, b RelatedItem) int {
		return cmp.Or(cmp.Compare(b.Shared, a.Shared), cmp.Compare(a.URI, b.URI))
	})
	return out[:min(len(out), q.limit())], nil
}

// Node is an object in a graph view. Depth is its distance from the root.
type Node struct {
	URI   string `json:"uri"`
	Kind  Kind   `json:"kind"`
	Label string `json:"label,omitempty"`
	Depth int    `json:"depth"`
}

// Edge is a reference in a graph view.
type Edge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Source Source `json:"source"`
}

// View is the neighborhood of an object.
type View struct {
	Root      string `json:"root"`
	Nodes     []Node `json:"nodes"`
	Edges     []Edge `json:"edges"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Graph walks the links in both directions from rootURI, up to depth steps
// (default 2, at most 4). Objects the reader may not see are neither shown nor
// walked through.
func (g *Graph) Graph(ctx context.Context, rootURI string, depth int, q Query) (View, error) {
	root, err := Parse(rootURI)
	if err != nil {
		return View{}, err
	}
	if !g.Allowed(q, root) {
		return View{}, ErrNoAccess
	}
	if depth <= 0 {
		depth = 2
	}
	depth = min(depth, maxDepth)

	can := g.access(q)
	v := View{Root: root.String(), Nodes: []Node{{URI: root.String(), Kind: root.Kind}}, Edges: []Edge{}}
	index := map[string]int{root.String(): 0}
	edges := map[Edge]bool{}
	for i := 0; i < len(v.Nodes); i++ { // breadth first: v.Nodes is the queue
		cur := v.Nodes[i]
		if cur.Depth >= depth {
			break
		}
		ref, err := Parse(cur.URI)
		if err != nil {
			return View{}, err
		}
		out, err := g.outRows(ctx, ref)
		if err != nil {
			return View{}, err
		}
		back, err := g.backRows(ctx, ref)
		if err != nil {
			return View{}, err
		}
		links := visible(append(out, back...), can, 2*maxScan)
		for _, l := range links {
			complete := true
			for _, uri := range []string{l.From, l.To} {
				if _, ok := index[uri]; ok {
					continue
				}
				if len(v.Nodes) >= maxNodes {
					v.Truncated, complete = true, false
					continue
				}
				end, _ := Parse(uri) // visible only passes URIs that parse
				index[uri] = len(v.Nodes)
				v.Nodes = append(v.Nodes, Node{URI: uri, Kind: end.Kind, Depth: cur.Depth + 1})
			}
			if !complete {
				continue
			}
			if n := &v.Nodes[index[l.To]]; n.Label == "" {
				n.Label = l.Label
			}
			if e := (Edge{From: l.From, To: l.To, Source: l.Source}); !edges[e] {
				edges[e] = true
				v.Edges = append(v.Edges, e)
			}
		}
	}
	return v, nil
}

// ---------- excerpts ----------

// RenderExcerpt is the short card that stands for an object in a prompt. It is
// a pure function of its arguments.
func RenderExcerpt(target Ref, title, body string) string {
	title = cleanLabel(title)
	if title == "" {
		title = clip(target.ID, 60)
	}
	card := fmt.Sprintf("[ref %s] %s", target, title)
	if body = clip(strings.Join(strings.Fields(body), " "), excerptRunes); body != "" && body != title {
		card += "\n> " + body
	}
	return card
}

// FreezeExcerpt returns the card for target as from saw it when it was sent.
// The first call stores the card; later ones return the same bytes, whatever
// title and body have become. A prompt rebuilt from history therefore matches
// the cached one, and an edit shows up only in messages sent after it.
func (g *Graph) FreezeExcerpt(ctx context.Context, from, target Ref, sessionID, title, body string) (string, error) {
	if err := errors.Join(from.Validate(), target.Validate()); err != nil {
		return "", err
	}
	if _, err := g.db.ExecContext(ctx, `INSERT INTO reference_excerpts (from_uri, to_uri, session_id, card, created_at)
VALUES (?, ?, ?, ?, ?) ON CONFLICT (from_uri, to_uri) DO NOTHING`,
		from.String(), target.String(), sessionID, RenderExcerpt(target, title, body), time.Now().UnixMilli()); err != nil {
		return "", fmt.Errorf("refs: freeze excerpt: %w", err)
	}
	var card string
	err := g.db.QueryRowContext(ctx, `SELECT card FROM reference_excerpts WHERE from_uri = ? AND to_uri = ?`,
		from.String(), target.String()).Scan(&card)
	if err != nil {
		return "", fmt.Errorf("refs: read excerpt: %w", err)
	}
	return card, nil
}
