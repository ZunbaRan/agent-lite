package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/store"
)

// memRouteEnv is an MCP server whose calls are attributed to a switchable
// session, with a memory-target resolver mapping sessions to projects.
type memRouteEnv struct {
	t   *testing.T
	cs  *mcp.ClientSession
	mem *memory.Store

	mu      sync.Mutex
	session string
}

func (e *memRouteEnv) as(session string) *memRouteEnv {
	e.mu.Lock()
	e.session = session
	e.mu.Unlock()
	return e
}

func (e *memRouteEnv) memory(args map[string]any) (string, bool) {
	e.t.Helper()
	return call(e.t, e.cs, "memory", args)
}

func newMemRouteEnv(t *testing.T) (*memRouteEnv, memory.ProjectMeta, memory.ProjectMeta) {
	t.Helper()
	tmp := t.TempDir()
	dir, err := store.Open(filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	data, err := apps.Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	if err := mem.EnsureInitialized(); err != nil {
		t.Fatal(err)
	}
	nova, err := mem.CreateProjectSpace("nova-launch", "Nova Launch", "research", "Launch plan")
	if err != nil {
		t.Fatalf("CreateProjectSpace nova: %v", err)
	}
	if err := mem.SetProjectScope(nova.ID, "shared"); err != nil {
		t.Fatal(err)
	}
	vault, err := mem.CreateProjectSpace("vault-deal", "Vault Deal", "matter", "Confidential")
	if err != nil {
		t.Fatalf("CreateProjectSpace vault: %v", err)
	}
	if err := mem.SetProjectScope(vault.ID, "isolated"); err != nil {
		t.Fatal(err)
	}

	e := &memRouteEnv{t: t, mem: mem, session: "personal"}
	srv := New(data, capability.New(), &fakeUI{})
	srv.SetMemoryStore(mem)
	srv.SetInvocationResolver(func(context.Context) Invocation {
		e.mu.Lock()
		defer e.mu.Unlock()
		return Invocation{SessionID: e.session}
	})
	reg := project.NewLocalRegistry(mem, project.LocalHooks{})
	srv.SetMemoryTargetResolver(func(sessionID string) (project.MemoryTarget, project.Info) {
		personal := project.MemoryTarget{Mode: project.MemoryPersonal}
		var pid string
		role := project.RoleOwner
		switch sessionID {
		case "proj":
			pid = nova.ID
		case "viewer":
			pid, role = nova.ID, project.RoleViewer
		case "vault":
			pid = vault.ID
		default:
			return personal, project.Info{}
		}
		inf, err := reg.Local().Info(context.Background(), pid)
		if err != nil {
			t.Errorf("Info(%s): %v", pid, err)
			return personal, project.Info{}
		}
		return project.MemoryTarget{Mode: project.MemoryProject, Project: pid, Role: role}, inf
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.MCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	e.cs = cs
	return e, nova, vault
}

func readFile(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("read %s: %v", filepath.Join(parts...), err)
	}
	return string(b)
}

func TestMemoryToolRoutesToProjectInProjectMode(t *testing.T) {
	e, nova, _ := newMemRouteEnv(t)
	root := e.mem.Root()

	// A personal session is untouched: the note lands in the daily log.
	out, isErr := e.as("personal").memory(map[string]any{"action": "append", "content": "PERSONAL_DAILY_NOTE remember the dentist"})
	if isErr || !strings.HasPrefix(out, "appended daily -> ") {
		t.Fatalf("personal append changed behaviour: %q (err=%v)", out, isErr)
	}
	daily, _, _ := e.mem.Read("daily", "today")
	if !strings.Contains(daily, "PERSONAL_DAILY_NOTE") {
		t.Fatalf("personal note missing from the daily log:\n%s", daily)
	}
	if strings.Contains(readFile(t, nova.Dir, "notes.md"), "PERSONAL_DAILY_NOTE") {
		t.Fatalf("a personal note leaked into the project")
	}

	// Project mode: an event append becomes a project note, not a new event.
	out, isErr = e.as("proj").memory(map[string]any{"action": "append", "scope": "event", "name": "some-event", "content": "NOVA_DECISION budget is 120k"})
	if isErr || out != "已同步写入 #Nova Launch（更新：notes.md）" {
		t.Fatalf("event append not routed: %q (err=%v)", out, isErr)
	}
	if notes := readFile(t, nova.Dir, "notes.md"); !strings.Contains(notes, "NOVA_DECISION") || !strings.Contains(notes, "· agent · chat") {
		t.Fatalf("project note missing:\n%s", notes)
	}
	if _, err := os.Stat(filepath.Join(root, "events", "some-event")); err == nil {
		t.Fatalf("a personal event was created in project mode")
	}

	// A default-scope (daily) append is a project note too.
	out, isErr = e.memory(map[string]any{"action": "append", "content": "NOVA_DAILY standup moved to 10am"})
	if isErr || !strings.Contains(out, "已同步写入 #Nova Launch") {
		t.Fatalf("daily append not routed: %q (err=%v)", out, isErr)
	}
	if daily, _, _ = e.mem.Read("daily", "today"); strings.Contains(daily, "NOVA_DAILY") {
		t.Fatalf("a project note leaked into the personal daily log:\n%s", daily)
	}
	if !strings.Contains(readFile(t, nova.Dir, "notes.md"), "NOVA_DAILY") {
		t.Fatalf("daily append missing from project notes")
	}

	// An event write naming the project updates its overview.
	out, isErr = e.memory(map[string]any{"action": "write", "scope": "event", "name": "nova-launch", "content": "# Nova Launch\nGoal: OVERVIEW_ROUTED"})
	if isErr || out != "已同步写入 #Nova Launch（更新：OVERVIEW.md）" {
		t.Fatalf("overview write not routed: %q (err=%v)", out, isErr)
	}
	if ov := readFile(t, nova.Dir, "OVERVIEW.md"); !strings.Contains(ov, "OVERVIEW_ROUTED") {
		t.Fatalf("project overview not updated:\n%s", ov)
	}
	if _, err := os.Stat(filepath.Join(root, "events", "nova-launch")); err == nil {
		t.Fatalf("a personal event shadowing the project was created")
	}

	// Any other name is a topic subpage of the project.
	out, isErr = e.memory(map[string]any{"action": "write", "scope": "event", "name": "issues", "content": "ISSUE_LIST: naming of v2 fields"})
	if isErr || out != "已同步写入 #Nova Launch（更新：issues.md）" {
		t.Fatalf("subpage write not routed: %q (err=%v)", out, isErr)
	}
	if sub := readFile(t, nova.Dir, "issues.md"); !strings.Contains(sub, "ISSUE_LIST") {
		t.Fatalf("project subpage not written:\n%s", sub)
	}

	// USER.md: a project fact is refused, a personal preference passes.
	out, isErr = e.memory(map[string]any{"action": "append", "scope": "user", "content": "Nova Launch (nova-launch) ships on Friday"})
	if !isErr || !strings.Contains(out, "project facts belong in the project; use `project_space`") {
		t.Fatalf("project fact not refused at USER.md: %q (err=%v)", out, isErr)
	}
	out, isErr = e.memory(map[string]any{"action": "append", "scope": "user", "content": "Prefers bullet summaries"})
	if isErr {
		t.Fatalf("a personal preference must still reach USER.md: %q", out)
	}
	user := readFile(t, root, "USER.md")
	if !strings.Contains(user, "Prefers bullet summaries") || strings.Contains(user, "ships on Friday") {
		t.Fatalf("unexpected USER.md:\n%s", user)
	}

	// Personal memory stays readable in a non-vault project thread.
	if out, isErr = e.memory(map[string]any{"action": "read", "scope": "user"}); isErr || !strings.Contains(out, "Prefers bullet summaries") {
		t.Fatalf("USER.md must stay readable in a shared project thread: %q", out)
	}

	// A personal-wiki write lands in the project wiki.
	out, isErr = e.memory(map[string]any{"action": "wiki_write", "name": "pricing", "content": "## Facts\n- WIKI_ROUTED tier is 15 USD\n"})
	if isErr || !strings.Contains(out, "已同步写入 #Nova Launch（更新：wiki/pricing）") {
		t.Fatalf("wiki write not routed: %q (err=%v)", out, isErr)
	}
	pw, err := e.mem.ProjectWiki(nova.ID)
	if err != nil {
		t.Fatalf("ProjectWiki: %v", err)
	}
	if pg, err := pw.ReadPage("pricing"); err != nil || !strings.Contains(pg.Raw, "WIKI_ROUTED") {
		t.Fatalf("project wiki page missing: %v", err)
	}
	if pg, err := e.mem.PersonalWiki().ReadPage("pricing"); err == nil && strings.Contains(pg.Raw, "WIKI_ROUTED") {
		t.Fatalf("the wiki write leaked into the personal wiki")
	}

	// A read-only member cannot write the project through the memory tool.
	before := readFile(t, nova.Dir, "notes.md")
	out, isErr = e.as("viewer").memory(map[string]any{"action": "append", "scope": "event", "name": "x", "content": "VIEWER_NOTE"})
	if !isErr || !strings.Contains(out, "read-only") {
		t.Fatalf("viewer write not refused: %q (err=%v)", out, isErr)
	}
	if readFile(t, nova.Dir, "notes.md") != before {
		t.Fatalf("a viewer changed the project notes")
	}
}

func TestMemoryToolHidesPersonalMemoryInVault(t *testing.T) {
	e, _, vault := newMemRouteEnv(t)
	root := e.mem.Root()

	// Seed personal memory from a personal session.
	if out, isErr := e.as("personal").memory(map[string]any{"action": "append", "scope": "user", "content": "Prefers KYOTO_PRIVATE_PREF window seats"}); isErr {
		t.Fatalf("seed USER.md: %q", out)
	}
	if out, isErr := e.memory(map[string]any{"action": "write", "scope": "event", "name": "trip-plan", "content": "# Trip\nKYOTO_ITINERARY in April"}); isErr {
		t.Fatalf("seed event: %q", out)
	}
	if out, _ := e.memory(map[string]any{"action": "search", "query": "KYOTO_ITINERARY"}); strings.HasPrefix(out, "No memory matches") {
		t.Fatalf("sanity: a personal session must find its own event: %q", out)
	}

	e.as("vault")
	for _, args := range []map[string]any{
		{"action": "list"},
		{"action": "read", "scope": "user"},
		{"action": "read", "scope": "event", "name": "trip-plan"},
		{"action": "read", "scope": "daily"},
		{"action": "search", "query": "KYOTO_ITINERARY"},
		{"action": "search", "query": "KYOTO_PRIVATE_PREF"},
	} {
		out, isErr := e.memory(args)
		if isErr {
			t.Fatalf("vault %v must answer, not fail: %q", args, out)
		}
		if strings.Contains(out, "KYOTO_ITINERARY in April") || strings.Contains(out, "window seats") || strings.Contains(out, "USER.md (") {
			t.Fatalf("vault %v returned personal memory:\n%s", args, out)
		}
	}
	if out, _ := e.memory(map[string]any{"action": "read", "scope": "user"}); !strings.Contains(out, "not available in a vault project thread") {
		t.Fatalf("vault read must say why it is empty: %q", out)
	}
	if out, _ := e.memory(map[string]any{"action": "search", "query": "KYOTO_ITINERARY"}); !strings.HasPrefix(out, "No memory matches") {
		t.Fatalf("vault search must return no personal hits: %q", out)
	}

	// USER.md is never written from a vault thread, project fact or not.
	userBefore := readFile(t, root, "USER.md")
	out, isErr := e.memory(map[string]any{"action": "append", "scope": "user", "content": "Prefers tea"})
	if !isErr || !strings.Contains(out, "vault project thread") {
		t.Fatalf("vault USER.md write not refused: %q (err=%v)", out, isErr)
	}
	if readFile(t, root, "USER.md") != userBefore {
		t.Fatalf("USER.md changed from a vault thread")
	}
	if out, isErr = e.memory(map[string]any{"action": "archive", "name": "trip-plan"}); !isErr {
		t.Fatalf("a vault thread must not archive personal events: %q", out)
	}

	// Durable knowledge of the vault goes to the vault.
	out, isErr = e.memory(map[string]any{"action": "append", "scope": "event", "name": "deal", "content": "VAULT_TERM cap is 5M"})
	if isErr || out != "已同步写入 #Vault Deal（更新：notes.md）" {
		t.Fatalf("vault append not routed: %q (err=%v)", out, isErr)
	}
	if !strings.Contains(readFile(t, vault.Dir, "notes.md"), "VAULT_TERM") {
		t.Fatalf("vault note missing")
	}
	daily, _, _ := e.mem.Read("daily", "today")
	if strings.Contains(daily, "VAULT_TERM") {
		t.Fatalf("vault knowledge leaked into the personal daily log")
	}
	if _, err := os.Stat(filepath.Join(root, "events", "deal")); err == nil {
		t.Fatalf("vault knowledge created a personal event")
	}
}
