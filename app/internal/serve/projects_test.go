package serve

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/hybrid/link"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// teamDevice is one member's device in a test: a workspace, its project.Team
// and the WebSocket link that tells the team when to pull, wired the way
// control.TeamDevice wires them.
type teamDevice struct {
	t      *testing.T
	handle string
	uid    string
	token  string
	mem    *memory.Store
	team   *project.Team
	lnk    *link.Link

	mu      sync.Mutex
	rekeyed [][2]string
	removed []string
	notices []string
	biz     project.BizData // what a publish takes along
	todos   []project.Todo
}

func newTeamDevice(t *testing.T, srv *Server, code, name, handle string) *teamDevice {
	t.Helper()
	res := redeem(t, srv, control.ServerRedeemRequest{Code: code, DisplayName: name, Handle: handle, DeviceName: name + "-Mac", Platform: "darwin"})
	wsDir := t.TempDir()
	d := &teamDevice{t: t, handle: res.Handle, uid: res.UID, token: res.Token, mem: memory.Open(wsDir)}
	d.team = project.NewTeam(d.mem, project.TeamHooks{
		LocalHooks: project.LocalHooks{
			Biz:   func(string) (project.BizData, error) { return d.biz, nil },
			Todos: func(string) ([]project.Todo, error) { return d.todos, nil },
		},
		Rekeyed: func(oldID, newID string) {
			d.mu.Lock()
			d.rekeyed = append(d.rekeyed, [2]string{oldID, newID})
			d.mu.Unlock()
		},
		Removed: func(id string) {
			d.mu.Lock()
			d.removed = append(d.removed, id)
			d.mu.Unlock()
		},
		Notice: func(_, text string) {
			d.mu.Lock()
			d.notices = append(d.notices, text)
			d.mu.Unlock()
		},
	})
	d.team.Connect(project.ServerConn{
		URL: srv.LocalURL(), Token: res.Token, ServerID: res.ServerID, ServerName: res.ServerName,
		UID: res.UID, Handle: res.Handle, DisplayName: res.DisplayName,
	})
	d.startLink(srv.LocalURL())
	t.Cleanup(func() {
		d.stopLink()
		_ = filepath.WalkDir(wsDir, func(p string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	return d
}

func (d *teamDevice) startLink(url string) {
	d.stopLink()
	lnk := link.New(link.Options{
		URL: url, Token: d.token, PingEvery: 200 * time.Millisecond,
		OnConnect: func(wire.Welcome) { _ = d.team.SyncAll(context.Background()) },
		OnChanged: func(c wire.Changed) { d.team.HandleChanged(context.Background(), c.Kind, c.ID, c.Seq) },
	})
	d.mu.Lock()
	d.lnk = lnk
	d.mu.Unlock()
	lnk.Start()
}

func (d *teamDevice) stopLink() {
	d.mu.Lock()
	lnk := d.lnk
	d.lnk = nil
	d.mu.Unlock()
	if lnk != nil {
		lnk.Stop()
	}
}

func (d *teamDevice) linked() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lnk != nil && d.lnk.Connected()
}

func (d *teamDevice) path(id string, rel ...string) string {
	return filepath.Join(append([]string{d.mem.Root(), "projects", id}, rel...)...)
}

func (d *teamDevice) read(id string, rel ...string) string {
	b, _ := os.ReadFile(d.path(id, rel...))
	return string(b)
}

// eventually polls cond for up to five seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func bizOf(t *testing.T, raw string) project.BizProject {
	t.Helper()
	p, err := project.ParseBiz(project.BizData(raw))
	if err != nil {
		t.Fatalf("biz.json: %v", err)
	}
	return p
}

func milestone(p project.BizProject, title string) (project.BizMilestone, bool) {
	for _, m := range p.Milestones {
		if m.Title == title {
			return m, true
		}
	}
	return project.BizMilestone{}, false
}

// TestTeamProjectsMultiClient runs three members' devices against one live
// server: @leo (owner) publishes a local project, @mia (editor) and @bob
// (viewer) join it, and changes travel between their replicas through the
// REST API with the WebSocket telling each device when to pull.
func TestTeamProjectsMultiClient(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	srv := newTestServer(t, dataDir)

	leo := newTeamDevice(t, srv, srv.BootstrapCode(), "Leo", "leo")
	invite := func() string {
		t.Helper()
		inv, err := srv.CreateInvite(InviteRequest{CreatedBy: leo.uid})
		if err != nil {
			t.Fatalf("CreateInvite: %v", err)
		}
		return inv.Code
	}
	mia := newTeamDevice(t, srv, invite(), "Mia", "mia")
	bob := newTeamDevice(t, srv, invite(), "Bob", "bob")
	for _, d := range []*teamDevice{leo, mia, bob} {
		d := d
		eventually(t, "@"+d.handle+" linked over /v2/ws", d.linked)
	}

	// ---- A vault project never leaves the device ----
	if _, err := leo.mem.CreateProjectSpace("secret-deal", "Secret Deal", "client-delivery", ""); err != nil {
		t.Fatalf("create vault project: %v", err)
	}
	if err := leo.mem.SetProjectScope("secret-deal", "isolated"); err != nil {
		t.Fatalf("isolate: %v", err)
	}
	if _, err := leo.team.Publish(ctx, "secret-deal"); !errors.Is(err, project.ErrVault) {
		t.Fatalf("publishing a vault project: want ErrVault, got %v", err)
	}
	if list, err := leo.team.Available(ctx); err != nil || len(list) != 0 {
		t.Fatalf("nothing was published yet: %v %v", list, err)
	}

	// ---- Publish a local project in one step ----
	const oldID = "nova-redesign"
	if _, err := leo.mem.CreateProjectSpace(oldID, "Nova Redesign", "client-delivery", "Relaunch of the Nova site"); err != nil {
		t.Fatalf("create local project: %v", err)
	}
	if err := leo.mem.SetProjectScope(oldID, "shared"); err != nil {
		t.Fatalf("scope: %v", err)
	}
	if _, err := leo.mem.UpdateProjectOverview(oldID, "# Nova Redesign\n\nGoal: relaunch in Q1.\n", ""); err != nil {
		t.Fatalf("overview: %v", err)
	}
	oldDir := filepath.Join(leo.mem.Root(), "projects", oldID)
	if err := os.MkdirAll(filepath.Join(oldDir, "deliverables"), 0o700); err != nil {
		t.Fatal(err)
	}
	pdf := []byte("%PDF-1.7 pretend binary \x00\x01\x02")
	if err := os.WriteFile(filepath.Join(oldDir, "deliverables", "report.pdf"), pdf, 0o600); err != nil {
		t.Fatal(err)
	}
	leo.biz = project.BizData(`{"milestones":[{"id":"ms-kickoff","title":"Kickoff","owner":"Leo","due_date":"01-05","status":"todo"}],"seeded":true}`)
	leo.todos = []project.Todo{{ID: "td-brief", Title: "Write the brief", Created: time.Now()}}

	inf, err := leo.team.Publish(ctx, oldID)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	pid := inf.ID
	if !project.TeamProjectID(pid) || !inf.Published || inf.MyRole != project.RoleOwner || inf.Title != "Nova Redesign" {
		t.Fatalf("published info: %+v", inf)
	}
	// The local directory was re-keyed and the old ID still resolves.
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("the old directory should be gone: %v", err)
	}
	if got := leo.mem.ResolveProjectAlias(oldID); got != pid {
		t.Fatalf("alias %s -> %q, want %s", oldID, got, pid)
	}
	meta, err := leo.mem.GetProject(oldID)
	if err != nil || meta.ID != pid || meta.Origin == nil || meta.Origin.ProjectID != pid || meta.Origin.Role != "owner" {
		t.Fatalf("GetProject(%s) after publish: %+v %v", oldID, meta, err)
	}
	var aliases map[string]string
	if b, err := os.ReadFile(filepath.Join(leo.mem.Root(), "project_aliases.json")); err != nil || json.Unmarshal(b, &aliases) != nil || aliases[oldID] != pid {
		t.Fatalf("project_aliases.json: %v %v", aliases, err)
	}
	if left, _ := filepath.Glob(filepath.Join(leo.mem.Root(), ".rekey-*.json")); len(left) != 0 {
		t.Fatalf("the re-key journal should be removed: %v", left)
	}
	leo.mu.Lock()
	rekeyed := append([][2]string(nil), leo.rekeyed...)
	leo.mu.Unlock()
	if len(rekeyed) != 1 || rekeyed[0] != [2]string{oldID, pid} {
		t.Fatalf("Rekeyed hook: %v", rekeyed)
	}
	if got := leo.read(pid, "OVERVIEW.md"); !strings.Contains(got, "relaunch in Q1") {
		t.Fatalf("leo's replica lost its overview: %q", got)
	}
	// The business data and todos moved to the server with the publish.
	if m, ok := milestone(bizOf(t, leo.read(pid, "biz.json")), "Kickoff"); !ok || m.Status != "todo" {
		t.Fatalf("biz.json after publish: %s", leo.read(pid, "biz.json"))
	}
	if todos, err := leo.team.All().Todos(ctx, pid); err != nil || len(todos) != 1 || todos[0].Title != "Write the brief" || todos[0].ProjectID != pid {
		t.Fatalf("shared todos after publish: %+v %v", todos, err)
	}
	// The server holds the tree and a first prefix revision.
	if _, err := os.Stat(filepath.Join(dataDir, "shared", "projects", pid, "deliverables", "report.pdf")); err != nil {
		t.Fatalf("server copy of the deliverable: %v", err)
	}
	if blk, err := leo.team.All().Prefix(ctx, pid, ""); err != nil || blk.Rev == "" || !strings.Contains(blk.Text, "Nova Redesign") {
		t.Fatalf("prefix revision on the replica: %+v %v", blk, err)
	}
	// Publishing it twice is refused.
	if _, err := leo.team.Publish(ctx, oldID); !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("second publish: want ErrInvalid, got %v", err)
	}

	// ---- Members and roles ----
	if _, err := mia.team.Join(ctx, pid); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("joining a project one is not a member of: want ErrForbidden, got %v", err)
	}
	if _, err := leo.team.SetMember(ctx, pid, "@mia", project.RoleEditor); err != nil {
		t.Fatalf("add @mia: %v", err)
	}
	members, err := leo.team.SetMember(ctx, pid, bob.uid, project.RoleViewer)
	if err != nil || len(members) != 3 {
		t.Fatalf("add @bob: %v %v", members, err)
	}
	if _, err := mia.team.SetMember(ctx, pid, "@bob", project.RoleEditor); err == nil {
		t.Fatalf("an editor must not change roles")
	}

	// ---- @mia joins and gets a replica ----
	avail, err := mia.team.Available(ctx)
	if err != nil || len(avail) != 1 || avail[0].ID != pid || avail[0].MyRole != project.RoleEditor {
		t.Fatalf("mia's joinable projects: %+v %v", avail, err)
	}
	minf, err := mia.team.Join(ctx, pid)
	if err != nil {
		t.Fatalf("mia joins: %v", err)
	}
	if minf.MyRole != project.RoleEditor || !minf.Published || len(minf.Members) != 3 || minf.Me.Handle != "mia" {
		t.Fatalf("mia's info: %+v", minf)
	}
	if got := mia.read(pid, "OVERVIEW.md"); got != leo.read(pid, "OVERVIEW.md") || got == "" {
		t.Fatalf("mia's overview differs from leo's: %q", got)
	}
	if list, _ := mia.team.Available(ctx); len(list) != 0 {
		t.Fatalf("a joined project is no longer joinable: %+v", list)
	}
	// Default hydration: Markdown and structured files, not the binary.
	if _, err := os.Stat(mia.path(pid, "deliverables", "report.pdf")); !os.IsNotExist(err) {
		t.Fatalf("a binary deliverable is fetched on demand only: %v", err)
	}
	entries, seq, err := mia.team.All().Manifest(ctx, pid, 0)
	if err != nil || seq == 0 {
		t.Fatalf("mia's manifest: %v", err)
	}
	inManifest := false
	for _, e := range entries {
		if e.Path == "deliverables/report.pdf" && e.Size == int64(len(pdf)) && e.UpdatedBy == "@leo" {
			inManifest = true
		}
	}
	if !inManifest {
		t.Fatalf("the deliverable should be a manifest row: %+v", entries)
	}
	if data, _, err := mia.team.All().ReadFile(ctx, pid, "deliverables/report.pdf"); err != nil || string(data) != string(pdf) {
		t.Fatalf("reading an unfetched file fetches it: %v", err)
	}
	// "保留离线副本" hydrates everything.
	if pinned, err := mia.team.Pin(ctx, pid, true); err != nil || pinned.Origin == nil || !pinned.Origin.Pinned {
		t.Fatalf("pin: %+v %v", pinned, err)
	}

	// ---- Live: @mia's note and business update reach @leo over the WebSocket ----
	if err := mia.mem.AppendProjectNote(pid, "someone-else", "console", "API contract frozen"); err != nil {
		t.Fatalf("mia appends a note: %v", err)
	}
	eventually(t, "@mia's attributed note in @leo's replica", func() bool {
		notes := leo.read(pid, "notes.md")
		return strings.Contains(notes, "API contract frozen") && strings.Contains(notes, "· @mia · console")
	})
	if strings.Contains(leo.read(pid, "notes.md"), "someone-else") {
		t.Fatalf("the author of a note is stamped by the server, not sent by the client")
	}
	if _, err := mia.team.All().ApplyBizOp(ctx, pid, project.NewBizOp(project.BizMilestoneAdd, "", "", project.BizArgs{Title: "Design review"})); err != nil {
		t.Fatalf("mia adds a milestone: %v", err)
	}
	eventually(t, "@mia's milestone in @leo's replica", func() bool {
		m, ok := milestone(bizOf(t, leo.read(pid, "biz.json")), "Design review")
		return ok && m.Owner == "Mia" && m.Status == "todo"
	})

	// ---- Two editors, one file: the second write is a conflict ----
	mia.stopLink() // mia does not see leo's change before she writes
	if _, err := leo.mem.UpdateProjectOverview(pid, "# Nova Redesign\n\nGoal: relaunch in Q2 (leo).\n", ""); err != nil {
		t.Fatalf("leo updates the overview: %v", err)
	}
	_, err = mia.mem.UpdateProjectOverview(pid, "# Nova Redesign\n\nGoal: relaunch in Q3 (mia).\n", "")
	var ce *project.ConflictError
	if !errors.As(err, &ce) || !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("mia's concurrent overview write: want *project.ConflictError, got %v", err)
	}
	if ce.Path != "OVERVIEW.md" || ce.CurrentBy != "@leo" || len(ce.CurrentHash) != 64 {
		t.Fatalf("conflict detail: %+v", ce)
	}
	// The same over raw HTTP: 409 version_conflict.
	_, err = clientFor(t, srv, mia.token).Do(ctx, http.MethodPut, "/v2/projects/"+pid+"/overview",
		project.ContentRequest{Content: "# x\n", ExpectedHash: strings.Repeat("0", 64)}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusConflict || ae.Code != control.CodeVersionConflict {
		t.Fatalf("raw overview write: %+v", ae)
	}
	// "Use theirs": pull, then write on top of leo's version.
	if err := mia.team.Sync(ctx, pid); err != nil {
		t.Fatalf("mia syncs: %v", err)
	}
	if got := mia.read(pid, "OVERVIEW.md"); !strings.Contains(got, "Q2 (leo)") {
		t.Fatalf("mia should have leo's overview now: %q", got)
	}
	if _, err := mia.mem.UpdateProjectOverview(pid, "# Nova Redesign\n\nGoal: relaunch in Q2, design first.\n", ""); err != nil {
		t.Fatalf("mia's write on the current version: %v", err)
	}
	mia.startLink(srv.LocalURL())
	eventually(t, "@mia linked again", mia.linked)
	eventually(t, "mia's overview in leo's replica", func() bool {
		return strings.Contains(leo.read(pid, "OVERVIEW.md"), "design first")
	})

	// ---- Business operations on different items never conflict ----
	biz := bizOf(t, leo.read(pid, "biz.json"))
	kick, _ := milestone(biz, "Kickoff")
	review, ok := milestone(biz, "Design review")
	if !ok {
		t.Fatalf("leo should see both milestones: %+v", biz.Milestones)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = leo.team.All().ApplyBizOp(ctx, pid, project.NewBizOp(project.BizMilestoneCycle, kick.ID, "todo", project.BizArgs{}))
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = mia.team.All().ApplyBizOp(ctx, pid, project.NewBizOp(project.BizMilestoneCycle, review.ID, "todo", project.BizArgs{}))
	}()
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent operations on distinct items: %v / %v", errs[0], errs[1])
	}
	if err := leo.team.Sync(ctx, pid); err != nil {
		t.Fatalf("leo syncs: %v", err)
	}
	biz = bizOf(t, leo.read(pid, "biz.json"))
	if a, _ := milestone(biz, "Kickoff"); a.Status != "in_progress" {
		t.Fatalf("Kickoff: %+v", a)
	}
	if b, _ := milestone(biz, "Design review"); b.Status != "in_progress" {
		t.Fatalf("Design review: %+v", b)
	}
	// The same item cycled from a stale status is refused.
	if _, err := mia.team.All().ApplyBizOp(ctx, pid, project.NewBizOp(project.BizMilestoneCycle, kick.ID, "todo", project.BizArgs{})); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("a cycle from a stale status: want a conflict, got %v", err)
	}
	// A replayed operation is applied once.
	replay := project.NewBizOp(project.BizDeliverableAdd, "", "", project.BizArgs{Title: "Brand guide"})
	for i := 0; i < 2; i++ {
		if _, err := mia.team.All().ApplyBizOp(ctx, pid, replay); err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
	}
	if n := len(bizOf(t, mia.read(pid, "biz.json")).Deliverables); n != 1 {
		t.Fatalf("a replayed operation must apply once, got %d deliverables", n)
	}

	// ---- Shared todos ----
	added, err := mia.team.All().ApplyTodoOp(ctx, pid, project.NewTodoOp(project.TodoAdd, "", &project.Todo{Title: "Collect assets"}))
	if err != nil || added.CreatedBy != "@mia" || added.ID == "" {
		t.Fatalf("mia adds a todo: %+v %v", added, err)
	}
	if _, err := leo.team.All().ApplyTodoOp(ctx, pid, project.NewTodoOp(project.TodoDone, added.ID, nil)); err != nil {
		t.Fatalf("leo completes mia's todo: %v", err)
	}
	eventually(t, "leo's done mark in mia's replica", func() bool {
		todos, _ := mia.team.All().Todos(ctx, pid)
		for _, td := range todos {
			if td.ID == added.ID {
				return td.Done
			}
		}
		return false
	})

	// ---- A viewer reads everything and writes nothing ----
	if _, err := bob.team.Join(ctx, pid); err != nil {
		t.Fatalf("bob joins: %v", err)
	}
	bobCli := clientFor(t, srv, bob.token)
	_, err = bobCli.Do(ctx, http.MethodPut, "/v2/projects/"+pid+"/rules", project.ContentRequest{Content: "Always answer in French.\n"}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusForbidden || ae.Code != control.CodeForbidden {
		t.Fatalf("a viewer writing RULES over HTTP: %+v", ae)
	}
	_, err = bobCli.Do(ctx, http.MethodPut, "/v2/projects/"+pid+"/files/AGENTS.md", "raw", nil)
	if ae := apiErr(t, err); ae.Status != http.StatusForbidden {
		t.Fatalf("a viewer writing the rules file directly: %+v", ae)
	}
	if _, err := bob.mem.SetProjectRules(pid, "Always answer in French.\n"); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("a viewer setting rules through the store: want ErrForbidden, got %v", err)
	}
	if err := bob.mem.AppendProjectNote(pid, "", "console", "hello"); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("a viewer appending a note: want ErrForbidden, got %v", err)
	}
	// Rules are the owners': an editor is refused too, the owner is not.
	if _, err := mia.mem.SetProjectRules(pid, "Ship on Fridays.\n"); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("an editor setting rules: want ErrForbidden, got %v", err)
	}
	if _, err := leo.mem.SetProjectRules(pid, "Never ship on Fridays.\n"); err != nil {
		t.Fatalf("the owner sets rules: %v", err)
	}
	eventually(t, "the rules in the viewer's replica", func() bool {
		return strings.Contains(bob.read(pid, "AGENTS.md"), "Never ship on Fridays")
	})
	// The viewer's replica is read-only on disk (root ignores file modes).
	if os.Geteuid() != 0 {
		if err := os.WriteFile(bob.path(pid, "OVERVIEW.md"), []byte("stray"), 0o600); err == nil {
			t.Fatalf("a stray write into a viewer's replica should fail at the filesystem")
		}
	}

	// ---- A file written straight into the replica is pushed by the scanner ----
	if err := os.WriteFile(mia.path(pid, "deliverables", "draft.md"), []byte("# Draft\n\nby mia\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mia.team.PushLocal(ctx, pid); err != nil {
		t.Fatalf("mia's scanner: %v", err)
	}
	eventually(t, "mia's deliverable in leo's replica", func() bool {
		return strings.Contains(leo.read(pid, "deliverables", "draft.md"), "by mia")
	})
	// Both edit it; the later push keeps a conflict copy and takes the server's version.
	mia.stopLink()
	if err := os.WriteFile(leo.path(pid, "deliverables", "draft.md"), []byte("# Draft\n\nby mia, edited by leo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := leo.team.PushLocal(ctx, pid); err != nil {
		t.Fatalf("leo's scanner: %v", err)
	}
	if err := os.WriteFile(mia.path(pid, "deliverables", "draft.md"), []byte("# Draft\n\nby mia, second thoughts\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mia.team.Sync(ctx, pid); err != nil {
		t.Fatalf("mia syncs her conflicting edit: %v", err)
	}
	if got := mia.read(pid, "deliverables", "draft.md"); !strings.Contains(got, "edited by leo") {
		t.Fatalf("the server version should be restored in mia's replica: %q", got)
	}
	kept, _ := filepath.Glob(mia.path(pid, "_conflicts", "deliverables", "draft.md.mia.*"))
	if len(kept) != 1 {
		t.Fatalf("mia's version should be kept under _conflicts/: %v", kept)
	}
	if b, _ := os.ReadFile(kept[0]); !strings.Contains(string(b), "second thoughts") {
		t.Fatalf("conflict copy content: %q", b)
	}
	mia.mu.Lock()
	noticed := len(mia.notices)
	mia.mu.Unlock()
	if noticed == 0 {
		t.Fatalf("a conflict copy should be reported to the user")
	}

	// ---- Offline: stale reads, an outbox for notes, replay on reconnect ----
	addr := srv.Addr()
	leo.stopLink()
	bob.stopLink()
	if err := srv.Stop(); err != nil {
		t.Fatalf("stop the server: %v", err)
	}
	if got := mia.mem.ReadProjectRules(pid); !strings.Contains(got, "Never ship on Fridays") {
		t.Fatalf("offline reads come from the replica: %q", got)
	}
	if err := mia.mem.AppendProjectNote(pid, "", "console", "written on the train"); err != nil {
		t.Fatalf("an offline note goes to the outbox: %v", err)
	}
	if n := mia.team.Outbox(pid); n != 1 {
		t.Fatalf("outbox: %d", n)
	}
	if !strings.Contains(mia.read(pid, "notes.md"), "written on the train") {
		t.Fatalf("an offline note reads back from the replica at once")
	}
	if oinf, err := mia.team.All().Info(ctx, pid); err != nil || !oinf.Stale {
		t.Fatalf("offline info should be stale: %+v %v", oinf, err)
	}
	if _, err := mia.mem.UpdateProjectOverview(pid, "# offline edit\n", ""); !errors.Is(err, project.ErrOffline) {
		t.Fatalf("an offline edit: want ErrOffline, got %v", err)
	}
	if err := mia.team.Sync(ctx, pid); !errors.Is(err, project.ErrOffline) {
		t.Fatalf("an offline sync: want ErrOffline, got %v", err)
	}
	if n := mia.team.Outbox(pid); n != 1 {
		t.Fatalf("the outbox survives a failed sync: %d", n)
	}

	// The server comes back on the same address with the same data.
	srv2, err := New(Options{DataDir: dataDir, Listen: addr, Name: "Test Team", FakeAgent: true, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatalf("reopen the server: %v", err)
	}
	t.Cleanup(func() { _ = srv2.Stop() })
	if err := srv2.Start(); err != nil {
		t.Fatalf("restart the server on %s: %v", addr, err)
	}
	if err := mia.team.Sync(ctx, pid); err != nil {
		t.Fatalf("mia reconnects: %v", err)
	}
	if n := mia.team.Outbox(pid); n != 0 {
		t.Fatalf("the outbox should be empty after the replay: %d", n)
	}
	if err := leo.team.Sync(ctx, pid); err != nil {
		t.Fatalf("leo reconnects: %v", err)
	}
	for _, d := range []*teamDevice{leo, mia} {
		notes := d.read(pid, "notes.md")
		if strings.Count(notes, "written on the train") != 1 {
			t.Fatalf("@%s: the offline note should be there exactly once:\n%s", d.handle, notes)
		}
	}
	if !strings.Contains(leo.read(pid, "notes.md"), "· @mia · console\nwritten on the train") {
		t.Fatalf("the replayed note is attributed to @mia:\n%s", leo.read(pid, "notes.md"))
	}
	if oinf, _ := mia.team.All().Info(ctx, pid); oinf.Stale {
		t.Fatalf("info is fresh again after the reconnect")
	}

	// ---- The owner purges: every replica goes ----
	if _, err := mia.team.Purge(ctx, pid); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("an editor purging: want ErrForbidden, got %v", err)
	}
	if _, err := leo.team.Purge(ctx, pid); err != nil {
		t.Fatalf("the owner purges: %v", err)
	}
	if _, err := os.Stat(leo.path(pid)); !os.IsNotExist(err) {
		t.Fatalf("the owner's replica should be gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "shared", "projects", pid)); !os.IsNotExist(err) {
		t.Fatalf("the server's copy should be gone: %v", err)
	}
	for _, d := range []*teamDevice{mia, bob} {
		if err := d.team.Sync(ctx, pid); err != nil {
			t.Fatalf("@%s syncs after the purge: %v", d.handle, err)
		}
		if _, err := os.Stat(d.path(pid)); !os.IsNotExist(err) {
			t.Fatalf("@%s's replica should purge itself: %v", d.handle, err)
		}
		d.mu.Lock()
		removed := append([]string(nil), d.removed...)
		d.mu.Unlock()
		if len(removed) != 1 || removed[0] != pid {
			t.Fatalf("@%s: Removed hook: %v", d.handle, removed)
		}
	}
	_, err = clientFor(t, srv2, mia.token).Do(ctx, http.MethodGet, "/v2/projects/"+pid, nil, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusGone {
		t.Fatalf("a purged project answers 410: %+v", ae)
	}
	if list, err := mia.team.Available(ctx); err != nil || len(list) != 0 {
		t.Fatalf("a purged project is not joinable: %+v %v", list, err)
	}
}

// TestProjectBlobsAndWebSocketAuth covers the content-addressed blob store
// and the authentication of the WebSocket upgrade.
func TestProjectBlobsAndWebSocketAuth(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t, t.TempDir())
	leo := newTeamDevice(t, srv, srv.BootstrapCode(), "Leo", "leo")

	do := func(method, path, token string, body []byte) (int, string) {
		t.Helper()
		var rd *strings.Reader
		if body != nil {
			rd = strings.NewReader(string(body))
		}
		var req *http.Request
		var err error
		if rd != nil {
			req, err = http.NewRequestWithContext(ctx, method, srv.LocalURL()+path, rd)
		} else {
			req, err = http.NewRequestWithContext(ctx, method, srv.LocalURL()+path, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer res.Body.Close()
		buf := new(strings.Builder)
		b := make([]byte, 4096)
		for {
			n, rerr := res.Body.Read(b)
			buf.Write(b[:n])
			if rerr != nil {
				break
			}
		}
		return res.StatusCode, buf.String()
	}

	const sum = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" // sha256("hello")
	if code, _ := do(http.MethodHead, "/v2/blobs/"+sum, "", nil); code != http.StatusUnauthorized {
		t.Fatalf("a blob needs a token: %d", code)
	}
	if code, _ := do(http.MethodHead, "/v2/blobs/"+sum, leo.token, nil); code != http.StatusNotFound {
		t.Fatalf("HEAD of a missing blob: %d", code)
	}
	if code, _ := do(http.MethodPut, "/v2/blobs/"+sum, leo.token, []byte("not hello")); code != http.StatusBadRequest {
		t.Fatalf("a blob whose bytes do not match its address: %d", code)
	}
	if code, body := do(http.MethodPut, "/v2/blobs/"+sum, leo.token, []byte("hello")); code != http.StatusOK || !strings.Contains(body, `"existed":false`) {
		t.Fatalf("PUT blob: %d %s", code, body)
	}
	if code, body := do(http.MethodPut, "/v2/blobs/"+sum, leo.token, []byte("hello")); code != http.StatusOK || !strings.Contains(body, `"existed":true`) {
		t.Fatalf("PUT of an existing blob: %d %s", code, body)
	}
	if code, _ := do(http.MethodHead, "/v2/blobs/"+sum, leo.token, nil); code != http.StatusOK {
		t.Fatalf("HEAD of a stored blob: %d", code)
	}
	if code, body := do(http.MethodGet, "/v2/blobs/"+sum, leo.token, nil); code != http.StatusOK || body != "hello" {
		t.Fatalf("GET blob: %d %q", code, body)
	}
	if code, _ := do(http.MethodGet, "/v2/blobs/not-a-hash", leo.token, nil); code != http.StatusBadRequest {
		t.Fatalf("a malformed blob address: %d", code)
	}

	// /v2/ws: no token, no socket; a plain GET is not an upgrade.
	if code, _ := do(http.MethodGet, "/v2/ws", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("/v2/ws without a token: %d", code)
	}
	if code, _ := do(http.MethodGet, "/v2/ws", leo.token, nil); code != http.StatusBadRequest {
		t.Fatalf("/v2/ws without an upgrade: %d", code)
	}
	bad := link.New(link.Options{URL: srv.LocalURL(), Token: "al_wrong"})
	bad.Start()
	defer bad.Stop()
	eventually(t, "@leo linked", leo.linked)
	if bad.Connected() {
		t.Fatalf("a link with a wrong token must not be welcomed")
	}

	// A project created on the server, and the member directory with presence.
	inf, err := leo.team.CreateShared(ctx, project.CreateInput{Title: "Server First", Kind: "general"})
	if err != nil || !project.TeamProjectID(inf.ID) || inf.MyRole != project.RoleOwner {
		t.Fatalf("CreateShared: %+v %v", inf, err)
	}
	members, err := leo.team.RefreshMembers(ctx, inf.ID)
	if err != nil || len(members) != 1 || members[0].Handle != "leo" || members[0].Role != project.RoleOwner || !members[0].Online {
		t.Fatalf("members: %+v %v", members, err)
	}
	// The last owner cannot be demoted or leave.
	if _, err := leo.team.SetMember(ctx, inf.ID, "@leo", project.RoleEditor); !errors.Is(err, project.ErrInvalid) {
		t.Fatalf("demoting the last owner: want ErrInvalid, got %v", err)
	}
	// Leaving removes the replica; the project can be joined again.
	if err := leo.team.Leave(ctx, inf.ID, false); err != nil {
		t.Fatalf("leave: %v", err)
	}
	if _, err := os.Stat(leo.path(inf.ID)); !os.IsNotExist(err) {
		t.Fatalf("leaving deletes the replica: %v", err)
	}
	if list, err := leo.team.Available(ctx); err != nil || len(list) != 1 || list[0].ID != inf.ID {
		t.Fatalf("a left project is joinable again: %+v %v", list, err)
	}
	// Owner archive: the server keeps the files, the project leaves the lists.
	if _, err := leo.team.Join(ctx, inf.ID); err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	if err := leo.mem.ArchiveProjectSpace(inf.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if list, err := leo.team.Available(ctx); err != nil || len(list) != 0 {
		t.Fatalf("an archived project is not listed: %+v %v", list, err)
	}
}
