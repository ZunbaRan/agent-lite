package mcpserver

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/refs"
	"agentlite/internal/store"
)

func refServer(t *testing.T) (*Server, *refs.Graph, *apps.Data) {
	t.Helper()
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, err := refs.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	s := New(data, capability.New(), &fakeUI{})
	return s, g, data
}

func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%q: %v", text, err)
	}
	return out
}

func TestRefToolsLinkQueryAndResolve(t *testing.T) {
	s, g, data := refServer(t)
	s.RegisterRefTools(g)
	todos, _, err := data.Todos.Add(apps.NewTodo{Title: "Send invoice"})
	if err != nil {
		t.Fatal(err)
	}
	todo := "lite://todo/" + todos[0].ID
	_, studio, worker := s.SessionServersForKind("s1", "main")
	cs := connectMCPServer(t, studio)

	if tools := listServerToolNames(t, worker); tools["ref_link"] || tools["ref_query"] {
		t.Error("background workers got the reference tools")
	}
	if text, isErr := call(t, cs, "ref_link", map[string]any{"to": "lite://todo/missing"}); !isErr {
		t.Errorf("linked to a todo that does not exist: %s", text)
	}
	text, isErr := call(t, cs, "ref_link", map[string]any{"to": todo})
	if link := decode(t, text); isErr || link["from_uri"] != "lite://session/s1" || link["label"] != "Send invoice" || link["session_id"] != "s1" {
		t.Fatalf("ref_link: %s", text)
	}

	text, isErr = call(t, cs, "ref_query", map[string]any{"uri": todo})
	if back, _ := decode(t, text)["result"].([]any); isErr || len(back) != 1 {
		t.Errorf("backlinks: %s", text)
	}
	text, isErr = call(t, cs, "ref_query", map[string]any{"uri": "lite://session/s1", "op": "graph"})
	if isErr || !strings.Contains(text, todo) {
		t.Errorf("graph: %s", text)
	}
	if text, isErr = call(t, cs, "ref_query", map[string]any{"uri": todo, "op": "everything"}); !isErr {
		t.Errorf("unknown op: %s", text)
	}

	text, isErr = call(t, cs, "ref_resolve", map[string]any{"uri": "see @[x](" + todo + ")"})
	if res := decode(t, text); isErr || res["exists"] != true || res["title"] != "Send invoice" || res["backlinks"] != 1.0 {
		t.Errorf("ref_resolve: %s", text)
	}

	if text, isErr = call(t, cs, "ref_link", map[string]any{"to": todo, "remove": true}); isErr {
		t.Errorf("remove: %s", text)
	}
	if _, isErr = call(t, cs, "ref_link", map[string]any{"to": todo, "remove": true}); !isErr {
		t.Error("removed a link twice")
	}
}

func TestRefToolsAreScopedToTheReader(t *testing.T) {
	s, g, _ := refServer(t)
	s.RegisterRefTools(g)
	remote := Invocation{SessionID: "s1", Principal: "feishu", RemoteOrigin: "feishu"}
	query := map[string]any{"uri": "lite://session/s1", "op": "outlinks"}

	if _, isErr := call(t, scopedClient(t, s.StudioMCP(), remote), "ref_query", query); !isErr {
		t.Error("a remote caller read the graph while no access hook was set")
	}

	g.ViewerProjects = func(sessionID string) []string { return map[string][]string{"s1": {"acme"}}[sessionID] }
	g.CanAccess = func(projects []string, target refs.Ref) bool {
		return target.Kind != refs.KindProject || slices.Contains(projects, target.ID)
	}
	member := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "s1"})
	guest := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "s2"})
	if text, isErr := call(t, member, "ref_link", map[string]any{"to": "lite://project/acme", "label": "Acme"}); isErr {
		t.Fatal(text)
	}
	if text, isErr := call(t, member, "ref_query", query); isErr || !strings.Contains(text, "acme") {
		t.Errorf("member: %s", text)
	}
	if text, isErr := call(t, guest, "ref_query", query); isErr || strings.Contains(text, "acme") {
		t.Errorf("guest sees a project it does not have: %s", text)
	}
	for _, tool := range []string{"ref_query", "ref_resolve"} {
		if text, isErr := call(t, guest, tool, map[string]any{"uri": "lite://project/acme"}); !isErr {
			t.Errorf("guest %s: %s", tool, text)
		}
	}
	if _, isErr := call(t, guest, "ref_link", map[string]any{"to": "lite://project/acme"}); !isErr {
		t.Error("guest linked to a project it does not have")
	}
	if _, isErr := call(t, scopedClient(t, s.StudioMCP(), remote), "ref_link", map[string]any{"to": "lite://note/n1"}); !isErr {
		t.Error("a remote caller wrote a link")
	}
}
