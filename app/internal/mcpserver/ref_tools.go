package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"agentlite/internal/refs"
)

type refLinkInput struct {
	To     string `json:"to" jsonschema:"target URI, lite://<kind>/<id>; kinds: session, message, project, file, wiki, todo, note, bot"`
	From   string `json:"from,omitempty" jsonschema:"source URI; default is the current session"`
	Label  string `json:"label,omitempty" jsonschema:"short human-readable name of the target"`
	Remove bool   `json:"remove,omitempty" jsonschema:"remove this link instead (only links made with ref_link)"`
}

type refQueryInput struct {
	URI   string `json:"uri" jsonschema:"lite://<kind>/<id>"`
	Op    string `json:"op,omitempty" jsonschema:"backlinks (default), outlinks, related (referenced from the same places) or graph"`
	Depth int    `json:"depth,omitempty" jsonschema:"graph: steps from uri, 1 to 4 (default 2)"`
	Limit int    `json:"limit,omitempty" jsonschema:"max results (default 50)"`
}

type refResolveInput struct {
	URI string `json:"uri" jsonschema:"lite://<kind>/<id>, or a mention @[Label](lite://kind/id)"`
}

// RegisterRefTools adds the reference graph tools. Call it once, before any
// session server is made, with g's hooks already set. They are foreground
// tools: background workers don't get them.
func (s *Server) RegisterRefTools(g *refs.Graph) {
	if g == nil {
		return
	}
	addStudioUI(s, "ref_link", "Link two objects (session, message, project, file, wiki, todo, note, bot) by lite:// URI, so each shows up in the other's references. In replies, write a reference as @[Label](lite://kind/id).",
		func(ctx context.Context, in refLinkInput) (*Result, any, error) { return s.refLink(ctx, g, in) })
	addStudioUI(s, "ref_query", "Read the reference graph around an object: what references it, what it references, what is mentioned alongside it, or its neighborhood.",
		func(ctx context.Context, in refQueryInput) (*Result, any, error) { return s.refQuery(ctx, g, in) })
	addStudioUI(s, "ref_resolve", "Look up what a lite:// URI stands for: whether it exists, its title, a short excerpt and how often it is referenced.",
		func(ctx context.Context, in refResolveInput) (*Result, any, error) { return s.refResolve(ctx, g, in) })
}

// refReader scopes a read to the calling session's projects. Without an access
// hook nothing could tell a remote reader's objects apart, so those callers are
// refused then.
func (s *Server) refReader(ctx context.Context, g *refs.Graph) (q refs.Query, sessionID, refusal string) {
	inv, refusal := s.localCaller(ctx, "the reference tools")
	if refusal != "" {
		if g.CanAccess == nil || isBGWorker(ctx) {
			return refs.Query{}, "", refusal
		}
		if inv = s.invocation(ctx); inv.SessionID == "" {
			inv, _ = InvocationFromContext(ctx)
		}
	}
	sessionID = strings.TrimSpace(inv.SessionID)
	if g.ViewerProjects != nil && sessionID != "" {
		q.ViewerProjects = g.ViewerProjects(sessionID)
	}
	return q, sessionID, ""
}

// refError hides whether an object the reader may not see exists.
func refError(err error) (*Result, any, error) {
	if errors.Is(err, refs.ErrNoAccess) {
		return fail("not found, or not accessible from this session")
	}
	return fail("%v", err)
}

func (s *Server) refLink(ctx context.Context, g *refs.Graph, in refLinkInput) (*Result, any, error) {
	if _, refusal := s.localCaller(ctx, "ref_link"); refusal != "" {
		return fail("%s", refusal)
	}
	q, sessionID, refusal := s.refReader(ctx, g)
	if refusal != "" {
		return fail("%s", refusal)
	}
	to, err := refs.Parse(in.To)
	if err != nil {
		return fail("to: %v", err)
	}
	var from refs.Ref
	if strings.TrimSpace(in.From) != "" {
		if from, err = refs.Parse(in.From); err != nil {
			return fail("from: %v", err)
		}
	} else if from, err = refs.New(refs.KindSession, sessionID); err != nil {
		return fail("from is required: there is no current session to link from")
	}
	if !g.Allowed(q, from) || !g.Allowed(q, to) {
		return refError(refs.ErrNoAccess)
	}

	if in.Remove {
		removed, err := g.Unlink(ctx, from, to, refs.SourceManual)
		if err != nil {
			return refError(err)
		}
		if !removed {
			return fail("no manual link from %s to %s; mentions go away when their text is edited", from, to)
		}
		return jsonResult(map[string]any{"removed": true, "from_uri": from.String(), "to_uri": to.String()})
	}

	label := in.Label
	for _, r := range []refs.Ref{from, to} {
		title, _, known, exists, err := s.describeRef(ctx, g, r)
		if err != nil {
			return refError(err)
		}
		if known && !exists {
			return fail("%s does not exist", r)
		}
		if r == to && strings.TrimSpace(label) == "" {
			label = title
		}
	}
	link, err := g.Link(ctx, from, to, label, sessionID, refs.SourceManual)
	if err != nil {
		return refError(err)
	}
	return jsonResult(link)
}

func (s *Server) refQuery(ctx context.Context, g *refs.Graph, in refQueryInput) (*Result, any, error) {
	q, _, refusal := s.refReader(ctx, g)
	if refusal != "" {
		return fail("%s", refusal)
	}
	ref, err := refs.Parse(in.URI)
	if err != nil {
		return fail("%v", err)
	}
	if q.Limit = in.Limit; q.Limit <= 0 {
		q.Limit = 50
	}
	op := strings.ToLower(strings.TrimSpace(in.Op))
	if op == "" {
		op = "backlinks"
	}
	var result any
	switch op {
	case "backlinks":
		result, err = g.Backlinks(ctx, ref, q)
	case "outlinks":
		result, err = g.Outlinks(ctx, ref, q)
	case "related":
		result, err = g.Related(ctx, ref, q)
	case "graph":
		result, err = g.Graph(ctx, ref.String(), in.Depth, q)
	default:
		return fail("unknown op %q (use backlinks, outlinks, related or graph)", in.Op)
	}
	if err != nil {
		return refError(err)
	}
	return jsonResult(map[string]any{"uri": ref.String(), "op": op, "result": result})
}

func (s *Server) refResolve(ctx context.Context, g *refs.Graph, in refResolveInput) (*Result, any, error) {
	q, _, refusal := s.refReader(ctx, g)
	if refusal != "" {
		return fail("%s", refusal)
	}
	ref, err := refs.Parse(in.URI)
	if err != nil {
		mentions := refs.ExtractMentions(in.URI)
		if len(mentions) == 0 {
			return fail("%v", err)
		}
		ref = mentions[0].Ref
	}
	if !g.Allowed(q, ref) {
		return refError(refs.ErrNoAccess)
	}
	title, body, known, exists, err := s.describeRef(ctx, g, ref)
	if err != nil {
		return refError(err)
	}
	back, err := g.Backlinks(ctx, ref, q)
	if err != nil {
		return refError(err)
	}
	out, err := g.Outlinks(ctx, ref, q)
	if err != nil {
		return refError(err)
	}
	res := map[string]any{
		"uri": ref.String(), "kind": string(ref.Kind), "id": ref.ID,
		"backlinks": len(back), "outlinks": len(out),
	}
	if known {
		res["exists"] = exists
	}
	// Whoever linked to it may have named it, even when it is gone.
	for i := 0; title == "" && i < len(back); i++ {
		title = back[i].Label
	}
	if title != "" {
		res["title"] = title
		res["mention"] = refs.FormatMention(title, ref)
	}
	if exists {
		res["card"] = refs.RenderExcerpt(ref, title, body)
	}
	return jsonResult(res)
}

// describeRef looks an object up: through the graph's hook when there is one,
// and otherwise in the personal apps, which this server holds itself. known is
// false when nothing here can tell whether the object exists.
func (s *Server) describeRef(ctx context.Context, g *refs.Graph, r refs.Ref) (title, body string, known, exists bool, err error) {
	if g.Resolve != nil {
		title, body, exists, err = g.Resolve(ctx, r)
		if err != nil {
			return "", "", false, false, fmt.Errorf("look up %s: %w", r, err)
		}
		return title, body, true, exists, nil
	}
	if s.Data == nil {
		return "", "", false, false, nil
	}
	switch r.Kind {
	case refs.KindTodo:
		t, ok := s.Data.Todos.Get(r.ID)
		if !ok {
			return "", "", true, false, nil
		}
		body = "open"
		if t.Done {
			body = "done"
		}
		if t.Due != nil {
			body += ", due " + t.Due.Format("2006-01-02")
		}
		return t.Title, body, true, true, nil
	case refs.KindNote:
		n, ok := s.Data.Notes.Get(r.ID)
		if !ok {
			return "", "", true, false, nil
		}
		return n.Title(), n.Text, true, true, nil
	}
	return "", "", false, false, nil
}
