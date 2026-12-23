package serve

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"pi-go/pkg/ai"

	"agentlite/internal/agent"
	"agentlite/internal/control"
	"agentlite/internal/project"
)

// The agent of a synced thread knows where it runs and works with its owner's
// Team Projects under the owner's role.
func TestSyncedThreadKnowsServerAndTeamProjects(t *testing.T) {
	ctx := context.Background()
	c := newCollabTeam(t)
	model := &scriptedModel{}
	c.srv.opts.ThreadStreamFn = model.stream // before any thread is open
	shared := filepath.Join(c.srv.DataDir(), "shared", "projects", c.pid)
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(shared, filepath.FromSlash(rel)))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(b)
	}

	mei := clientFor(t, c.srv, c.meiToken)
	free, err := c.mei.StartThread(ctx, control.SyncedThreadSpec{Kind: "side", Title: "Free", SyncMode: control.SyncModeServer})
	if err != nil {
		t.Fatalf("StartThread: %v", err)
	}
	calls := 0
	call := func(cli *control.Client, thread, tool string, args map[string]any) agent.Event {
		t.Helper()
		calls++
		model.play(ai.ToolCallBlock("tc-"+strconv.Itoa(calls), tool, args), ai.TextBlock("done"))
		res := toolResults(say(t, cli, thread, "go"))
		if len(res) != 1 {
			t.Fatalf("%s: results %+v", tool, res)
		}
		return res[0]
	}

	// ---- It knows the server and sees the project, without a mount ----
	got := call(mei, free.ID, "mcp__studio__project_space", map[string]any{"action": "list"})
	if got.IsError || !strings.Contains(got.Result, c.pid) || !strings.Contains(got.Result, "role:editor") {
		t.Fatalf("project_space list: %+v", got)
	}
	if req := model.lastRequest(); !strings.Contains(req, "team server: Test Team | you run here for @mei") || !strings.Contains(req, "you run on the team server Test Team") {
		t.Fatalf("the model is not told where it runs:\n%s", req)
	}
	if got := call(mei, free.ID, "read", map[string]any{"path": filepath.Join(shared, "OVERVIEW.md")}); got.IsError || !strings.Contains(got.Result, "Goal: one API.") {
		t.Fatalf("read a shared file: %+v", got)
	}
	if got := call(mei, free.ID, "read", map[string]any{"path": filepath.Join(shared, "_meta", "project.json")}); !got.IsError {
		t.Fatalf("the server's own files are readable: %+v", got)
	}

	// ---- An editor's writes are recorded as the member's ----
	if got := call(mei, free.ID, "mcp__studio__project_space", map[string]any{"action": "append_note", "id": c.pid, "description": "Ship on Friday."}); got.IsError {
		t.Fatalf("append_note: %+v", got)
	}
	if notes := read("notes.md"); !strings.Contains(notes, "Ship on Friday.") || !strings.Contains(notes, "@mei") {
		t.Fatalf("notes.md: %s", notes)
	}
	if got := call(mei, free.ID, "mcp__studio__wiki_manage", map[string]any{"action": "write", "target": "project:" + c.pid, "slug": "auth", "description": "Auth", "content": "Tokens last a day."}); got.IsError {
		t.Fatalf("wiki write: %+v", got)
	}
	man, err := c.srv.shared.Manifest(project.Actor{UID: c.leo.uid}, c.pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	by := ""
	for _, e := range man.Entries {
		if e.Path == "wiki/auth.md" {
			by = e.UpdatedBy
		}
	}
	if by != "@mei" {
		t.Fatalf("wiki/auth.md in the manifest is by %q", by)
	}

	// ---- Durable knowledge of an anchored thread goes to the project ----
	anchored, err := c.mei.StartThread(ctx, control.SyncedThreadSpec{Kind: "side", Title: "Nova", SyncMode: control.SyncModeServer, Projects: []string{c.pid}})
	if err != nil {
		t.Fatalf("StartThread: %v", err)
	}
	if got := call(mei, anchored.ID, "mcp__lite__memory", map[string]any{"action": "append", "scope": "daily", "content": "Rate limit is 100 per minute."}); got.IsError {
		t.Fatalf("memory append: %+v", got)
	}
	if !strings.Contains(read("notes.md"), "Rate limit is 100 per minute.") {
		t.Fatal("the note of an anchored thread did not reach the project")
	}

	// ---- A viewer proposes instead of writing ----
	vic := clientFor(t, c.srv, c.vic.token)
	var vt control.ThreadInfo
	if _, err := vic.Do(ctx, "POST", "/v2/threads", control.CreateThreadRequest{Kind: "side", Title: "V", SyncMode: control.SyncModeServer}, &vt); err != nil {
		t.Fatal(err)
	}
	before := read("OVERVIEW.md")
	call(vic, vt.ID, "mcp__studio__project_space", map[string]any{"action": "update_overview", "id": c.pid, "description": "# Mine now\n"})
	call(vic, vt.ID, "mcp__studio__wiki_manage", map[string]any{"action": "write", "target": "project:" + c.pid, "slug": "auth", "description": "Auth", "content": "Never expire."})
	if read("OVERVIEW.md") != before || strings.Contains(read("wiki/auth.md"), "Never expire.") {
		t.Fatal("a viewer changed the project")
	}
	list, err := c.srv.shared.Proposals(project.Actor{UID: c.leo.uid}, c.pid, "pending")
	if err != nil || len(list) != 2 {
		t.Fatalf("proposals: %+v, %v", list, err)
	}

	// ---- Somebody who is removed loses the project at once ----
	if _, err := c.leo.team.RemoveMember(ctx, c.pid, "@mei"); err != nil {
		t.Fatalf("remove mei: %v", err)
	}
	if got := call(mei, free.ID, "mcp__studio__project_space", map[string]any{"action": "list"}); strings.Contains(got.Result, c.pid) {
		t.Fatalf("a former member still sees the project: %+v", got)
	}
	if got := call(mei, free.ID, "read", map[string]any{"path": filepath.Join(shared, "OVERVIEW.md")}); !got.IsError {
		t.Fatal("a former member still reads the project")
	}
	call(mei, free.ID, "mcp__studio__project_space", map[string]any{"action": "append_note", "id": c.pid, "description": "Still here."})
	if strings.Contains(read("notes.md"), "Still here.") {
		t.Fatal("a former member still writes to the project")
	}
}
