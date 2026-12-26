package refs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func mustRef(t *testing.T, kind Kind, id string) Ref {
	t.Helper()
	r, err := New(kind, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func openGraph(t *testing.T) *Graph {
	t.Helper()
	g, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	return g
}

// within fails instead of hanging when a query waits for the only connection.
func within(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestParseRoundTrip(t *testing.T) {
	for _, r := range []Ref{
		{KindSession, "main"}, {KindMessage, "main/m-42"}, {KindProject, "acme"}, {KindTodo, "t1"}, {KindNote, "n 1"},
		{KindBot, "chief"}, {KindWiki, "竞品/定价 (草稿)"}, {KindFile, "/Users/me/a b/报告 #1?.md"}, {KindFile, "src/100%.go"},
	} {
		got, err := Parse(r.String())
		if err != nil || got != r {
			t.Errorf("%v -> %s -> %v %v", r, r, got, err)
		}
		if strings.ContainsAny(r.String(), " ()?#") {
			t.Errorf("%s would break inside a mention", r)
		}
	}
	a, _ := Parse("LITE://Todo/t1")
	b, _ := Parse("lite://wiki/a%2Fb")
	if a.String() != "lite://todo/t1" || b.String() != "lite://wiki/a/b" {
		t.Errorf("not canonical: %s %s", a, b)
	}
}

func TestParseRejects(t *testing.T) {
	for _, uri := range []string{"", "todo/t1", "http://todo/t1", "agentlite://todo/t1", "lite://todo", "lite://todo/", "lite://todo/%20",
		"lite://secret/x", "lite://file/../etc/passwd", "lite://file/a/%2E%2E/b", "lite://wiki/a//b", "lite://todo//t1",
		"lite://todo/t1?x=1", "lite://todo/t1#x", "lite://todo/%zz", "lite://todo/a%0Ab", "lite://todo/%FF",
		"lite://todo/" + strings.Repeat("a", maxIDBytes+1)} {
		if r, err := Parse(uri); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("%q parsed as %+v, %v", uri, r, err)
		}
	}
}

func TestExtractMentions(t *testing.T) {
	odd := mustRef(t, KindFile, "/tmp/a (1).md")
	text := "看 @[发票](lite://todo/t1)，and " + FormatMention(`a [b] \ c`, odd) +
		" but not @[x](https://example.com) or @[y](lite://nope/1) or [z](lite://todo/t2) or @[broken\n](lite://todo/t3)."
	got := ExtractMentions(text)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if got[0].Label != "发票" || got[0].Ref.String() != "lite://todo/t1" || text[got[0].Start:got[0].End] != "@[发票](lite://todo/t1)" {
		t.Errorf("first %+v", got[0])
	}
	if got[1].Label != `a [b] \ c` || got[1].Ref != odd {
		t.Errorf("second %+v", got[1])
	}
}

func toURIs(links []Link) string {
	var out []string
	for _, l := range links {
		out = append(out, strings.TrimPrefix(l.To, scheme))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestLinkIsIdempotentPerSource(t *testing.T) {
	g, ctx := openGraph(t), within(t)
	note, todo := mustRef(t, KindNote, "n1"), mustRef(t, KindTodo, "t1")
	first, err := g.Link(ctx, note, todo, "Invoice", "s1", SourceManual)
	if err != nil || first.ToKind != KindTodo || first.CreatedAt.IsZero() {
		t.Fatalf("%+v %v", first, err)
	}
	again, err := g.Link(ctx, note, todo, "", "s2", SourceManual)
	if err != nil || again.ID != first.ID || again.Label != "Invoice" || again.SessionID != "s1" {
		t.Errorf("linking again: %+v %v", again, err)
	}
	if _, err := g.Link(ctx, note, todo, "", "", SourceBody); err != nil {
		t.Fatal(err)
	}
	if links, _ := g.Backlinks(ctx, todo, Query{}); len(links) != 2 {
		t.Errorf("%d backlinks, want one per source", len(links))
	}
	if ok, err := g.Unlink(ctx, note, todo, SourceManual); !ok || err != nil {
		t.Errorf("unlink %v %v", ok, err)
	}
	if ok, _ := g.Unlink(ctx, note, todo, SourceManual); ok {
		t.Error("unlinked twice")
	}
	if links, _ := g.Outlinks(ctx, note, Query{}); len(links) != 1 || links[0].Source != SourceBody {
		t.Errorf("the body link must stay: %+v", links)
	}
	if _, err := g.Link(ctx, todo, todo, "", "", SourceManual); err == nil {
		t.Error("self link accepted")
	}
	if _, err := g.Link(ctx, note, todo, "", "", "guess"); err == nil {
		t.Error("unknown source accepted")
	}
}

func TestEditedMessageReplacesItsMentions(t *testing.T) {
	g, ctx := openGraph(t), within(t)
	if _, err := g.ExtractAndLinkMessage(ctx, "s1", "m1", "@[A](lite://todo/a) @[B](lite://todo/b) @[A again](lite://todo/a)"); err != nil {
		t.Fatal(err)
	}
	msg, _ := MessageRef("s1", "m1")
	if _, err := g.Link(ctx, msg, mustRef(t, KindTodo, "kept"), "", "s1", SourceManual); err != nil {
		t.Fatal(err)
	}
	got, err := g.ExtractAndLinkMessage(ctx, "s1", "m1", "now @[B](lite://todo/b) and @[C](lite://note/c)")
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	links, err := g.Outlinks(ctx, msg, Query{})
	if err != nil || toURIs(links) != "note/c todo/b todo/kept" {
		t.Errorf("%s %v", toURIs(links), err)
	}
	if other, _ := MessageRef("s2", "m1"); other == msg {
		t.Error("the same message ID in two sessions is the same object")
	}
	// A session references what its messages mention.
	if links, _ := g.Outlinks(ctx, mustRef(t, KindSession, "s1"), Query{}); toURIs(links) != "note/c todo/b" {
		t.Errorf("session outlinks %s", toURIs(links))
	}
}

func TestDeleteBySession(t *testing.T) {
	g, ctx := openGraph(t), within(t)
	todo := mustRef(t, KindTodo, "a")
	for _, s := range []string{"s1", "s2"} {
		if _, err := g.ExtractAndLinkMessage(ctx, s, "m1", "@[A](lite://todo/a) @[S](lite://session/s1)"); err != nil {
			t.Fatal(err)
		}
	}
	n, err := g.DeleteBySession(ctx, "s1")
	if err != nil || n != 2 {
		t.Fatalf("deleted %d %v", n, err)
	}
	links, _ := g.Backlinks(ctx, todo, Query{})
	if len(links) != 1 || links[0].SessionID != "s2" {
		t.Errorf("%+v", links)
	}
	if links, _ := g.Backlinks(ctx, mustRef(t, KindSession, "s1"), Query{}); len(links) != 1 {
		t.Error("another session's mention of s1 must stay")
	}
	if _, err := g.DeleteBySession(ctx, ""); err == nil {
		t.Error("an empty session ID would delete links that belong to none")
	}
}

func TestRelatedCountsSharedPlaces(t *testing.T) {
	g, ctx := openGraph(t), within(t)
	for i, text := range []string{
		"@[T](lite://todo/t) @[N](lite://note/n) @[P](lite://project/p)",
		"@[T](lite://todo/t) @[N](lite://note/n)",
		"@[N](lite://note/n) @[Far](lite://bot/far)", // never next to t
	} {
		if _, err := g.ExtractAndLinkMessage(ctx, "s", fmt.Sprint("m", i), text); err != nil {
			t.Fatal(err)
		}
	}
	got, err := g.Related(ctx, mustRef(t, KindTodo, "t"), Query{})
	want := []RelatedItem{{"lite://note/n", KindNote, "N", 2}, {"lite://project/p", KindProject, "P", 1}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%+v %v", got, err)
	}
}

func chain(t *testing.T, g *Graph, ctx context.Context, ids ...string) {
	t.Helper()
	for i := 1; i < len(ids); i++ {
		if _, err := g.Link(ctx, mustRef(t, KindNote, ids[i-1]), mustRef(t, KindNote, ids[i]), ids[i], "", SourceManual); err != nil {
			t.Fatal(err)
		}
	}
}

func nodeIDs(v View) string {
	var out []string
	for _, n := range v.Nodes {
		out = append(out, fmt.Sprintf("%s:%d", strings.TrimPrefix(n.URI, "lite://note/"), n.Depth))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestGraphWalksBothWaysToItsDepth(t *testing.T) {
	g, ctx := openGraph(t), within(t)
	chain(t, g, ctx, "a", "b", "c", "d", "e")
	chain(t, g, ctx, "c", "a") // a cycle
	v, err := g.Graph(ctx, "lite://note/b", 1, Query{})
	if err != nil || nodeIDs(v) != "a:1 b:0 c:1" || len(v.Edges) != 2 {
		t.Errorf("depth 1: %s, edges %v, %v", nodeIDs(v), v.Edges, err)
	}
	v, err = g.Graph(ctx, "lite://note/b", 2, Query{})
	if err != nil || nodeIDs(v) != "a:1 b:0 c:1 d:2" || len(v.Edges) != 4 || v.Truncated {
		t.Errorf("depth 2: %s, edges %v, %v", nodeIDs(v), v.Edges, err)
	}
}

func TestGraphStopsAtItsNodeLimit(t *testing.T) {
	g, ctx := openGraph(t), within(t)
	for i := range maxNodes + 20 {
		chain(t, g, ctx, "hub", fmt.Sprint("n", i))
	}
	v, err := g.Graph(ctx, "lite://note/hub", 2, Query{})
	if err != nil || len(v.Nodes) != maxNodes || !v.Truncated || len(v.Edges) != maxNodes-1 {
		t.Errorf("%d nodes, %d edges, truncated %v, %v", len(v.Nodes), len(v.Edges), v.Truncated, err)
	}
}

func TestReadersSeeOnlyWhatTheyMay(t *testing.T) {
	g, ctx := openGraph(t), within(t)
	// The hook uses the same one-connection database, as a real one would.
	g.CanAccess = func(projects []string, target Ref) bool {
		var one int
		if err := g.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
			t.Errorf("a hook could not query: %v", err)
		}
		return !strings.HasPrefix(target.ID, "secret") || slices.Contains(projects, "acme")
	}
	chain(t, g, ctx, "a", "secret-1", "c")
	chain(t, g, ctx, "a", "b")
	a := mustRef(t, KindNote, "a")
	member, guest := Query{ViewerProjects: []string{"acme"}}, Query{}

	for _, c := range []struct {
		q    Query
		want int
	}{{member, 2}, {guest, 1}, {Query{Unfiltered: true}, 2}} {
		if links, err := g.Outlinks(ctx, a, c.q); err != nil || len(links) != c.want {
			t.Errorf("%+v sees %d links, want %d, %v", c.q, len(links), c.want, err)
		}
	}
	if v, _ := g.Graph(ctx, a.String(), 3, guest); nodeIDs(v) != "a:0 b:1" {
		t.Errorf("guest walked through a hidden node: %s", nodeIDs(v))
	}
	if links, _ := g.Backlinks(ctx, mustRef(t, KindNote, "c"), guest); len(links) != 0 {
		t.Error("a backlink names a hidden object")
	}
	if rel, _ := g.Related(ctx, mustRef(t, KindNote, "b"), guest); len(rel) != 0 {
		t.Errorf("related names a hidden object: %+v", rel)
	}
	secret := mustRef(t, KindNote, "secret-1")
	_, err1 := g.Backlinks(ctx, secret, guest)
	_, err2 := g.Related(ctx, secret, guest)
	_, err3 := g.Graph(ctx, secret.String(), 1, guest)
	for _, err := range []error{err1, err2, err3} {
		if !errors.Is(err, ErrNoAccess) {
			t.Errorf("reading a hidden object: %v", err)
		}
	}
}

func TestFrozenExcerptOutlivesEdits(t *testing.T) {
	g, ctx := openGraph(t), within(t)
	msg, _ := MessageRef("s1", "m1")
	next, _ := MessageRef("s1", "m2")
	note := mustRef(t, KindNote, "n1")
	sent, err := g.FreezeExcerpt(ctx, msg, note, "s1", "Pricing", "Costs 10.")
	if err != nil || !strings.Contains(sent, "Costs 10.") || !strings.Contains(sent, note.String()) {
		t.Fatalf("%q %v", sent, err)
	}
	if again, err := g.FreezeExcerpt(ctx, msg, note, "s1", "Pricing v2", "Costs 99."); err != nil || again != sent {
		t.Errorf("the sent card changed: %q %v", again, err)
	}
	if later, _ := g.FreezeExcerpt(ctx, next, note, "s1", "Pricing v2", "Costs 99."); !strings.Contains(later, "Costs 99.") {
		t.Errorf("a new message must see the edit: %q", later)
	}
	if card := RenderExcerpt(note, "T", strings.Repeat("long ", 500)); len([]rune(card)) > 400 {
		t.Errorf("card of %d runes", len([]rune(card)))
	}
}

func TestNewSharesAOneConnectionDatabase(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for range 2 { // the schema is applied at every start
		g, err := NewGraph(db)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Ping(); err != nil {
		t.Errorf("Close closed a database it does not own: %v", err)
	}
}
