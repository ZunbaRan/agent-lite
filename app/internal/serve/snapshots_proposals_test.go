package serve

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/control"
	"agentlite/internal/lanhub"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// collabTeam is a published project with an owner, an editor who works
// through control.TeamDevice, as the app does, and a viewer.
type collabTeam struct {
	srv *Server
	pid string

	leo *teamDevice // owner, and the server's admin

	mei      *control.TeamDevice // editor
	meiMem   *memory.Store
	meiToken string

	vic *teamDevice // viewer
}

func collabInvite(t *testing.T, srv *Server, uid string) string {
	t.Helper()
	inv, err := srv.CreateInvite(InviteRequest{CreatedBy: uid})
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	return inv.Code
}

func newCollabTeam(t *testing.T) *collabTeam {
	t.Helper()
	ctx := context.Background()
	c := &collabTeam{srv: newTestServer(t, t.TempDir())}
	c.leo = newTeamDevice(t, c.srv, c.srv.BootstrapCode(), "Leo", "leo")
	c.vic = newTeamDevice(t, c.srv, collabInvite(t, c.srv, c.leo.uid), "Vic", "vic")

	meiDir := t.TempDir()
	c.meiMem = memory.Open(t.TempDir())
	c.mei = control.NewTeamDevice(meiDir, nil)
	t.Cleanup(c.mei.Close)
	c.mei.AttachWorkspace(c.meiMem, project.TeamHooks{})
	if _, err := c.mei.ServerJoin(ctx, control.ServerJoinRequest{
		URL: c.srv.LocalURL(), Code: collabInvite(t, c.srv, c.leo.uid), DisplayName: "Mei", Handle: "mei", DeviceName: "Mei-Mac",
	}); err != nil {
		t.Fatalf("mei joins the server: %v", err)
	}
	c.meiToken = control.LoadServerClient(meiDir).Token

	if _, err := c.leo.mem.CreateProjectSpace("nova", "Nova", "product-dev", "API redesign"); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if err := c.leo.mem.SetProjectScope("nova", "shared"); err != nil {
		t.Fatalf("scope: %v", err)
	}
	if _, err := c.leo.mem.UpdateProjectOverview("nova", "# Nova\n\nGoal: one API.\n", ""); err != nil {
		t.Fatalf("overview: %v", err)
	}
	inf, err := c.leo.team.Publish(ctx, "nova")
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	c.pid = inf.ID
	if _, err := c.leo.team.SetMember(ctx, c.pid, "@mei", project.RoleEditor); err != nil {
		t.Fatalf("add mei: %v", err)
	}
	if _, err := c.leo.team.SetMember(ctx, c.pid, "@vic", project.RoleViewer); err != nil {
		t.Fatalf("add vic: %v", err)
	}
	if _, err := c.mei.JoinTeamProject(ctx, c.pid); err != nil {
		t.Fatalf("mei joins: %v", err)
	}
	if _, err := c.vic.team.Join(ctx, c.pid); err != nil {
		t.Fatalf("vic joins: %v", err)
	}
	return c
}

func (c *collabTeam) meiThread(projects ...string) control.ThreadSource {
	local := filepath.Join(c.meiMem.Root(), "projects", c.pid, "sources", "api.md")
	return control.ThreadSource{Kind: "side", Projects: projects, Messages: []agent.SessionMessage{
		{Role: "user", Timestamp: time.Now().UnixMilli(), Text: "[context]\nnow: PRIVATE-CONTEXT\n[/context]\n" +
			"[session_context]\nsession_dir: PRIVATE-DIR\n[/session_context]\n" +
			"[auto_recall]\nPRIVATE-RECALL\n[/auto_recall]\n接口应该怎么拆？"},
		{Role: "assistant", Model: "deepseek-v4-flash", Text: "Split it by resource. See " + local + " and /Users/mei/secret/plan.md", Steps: []agent.SessionStep{
			{Kind: "think", Text: "PRIVATE-THOUGHT"},
			{Kind: "tool", Tool: "read", Args: `{"path":"/Users/mei/secret/plan.md"}`, Result: "PRIVATE-RESULT"},
			{Kind: "tool", Tool: "edit", Args: `{"path":"src/api.go","old_string":"a","new_string":"b\nc"}`, Result: "PRIVATE-RESULT"},
		}},
		{Role: "user", Text: "[member_profile]\nPRIVATE-PROFILE\n[/member_profile]\n[project_update]\nPRIVATE-UPDATE\n[/project_update]\nThird message"},
		{Role: "assistant", Text: "[devices]\nPRIVATE-DEVICES\n[/devices]\n[background_tasks]\nPRIVATE-TASKS\n[/background_tasks]\nFourth message"},
	}}
}

func TestSnapshotShareAndFork(t *testing.T) {
	ctx := context.Background()
	c := newCollabTeam(t)
	const threadID = "side-777000"

	// ---- A vault project anywhere in the thread refuses the snapshot ----
	if _, err := c.meiMem.CreateProjectSpace("secret-deal", "Secret Deal", "client-delivery", ""); err != nil {
		t.Fatal(err)
	}
	if err := c.meiMem.SetProjectScope("secret-deal", "isolated"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.mei.ShareThread(ctx, control.ShareSnapshotRequest{ProjectID: c.pid, SessionID: threadID}, c.meiThread(c.pid, "secret-deal")); err == nil || !strings.Contains(err.Error(), project.ErrVault.Error()) {
		t.Fatalf("a thread that mounts a vault project: want the vault refusal, got %v", err)
	}
	_, err := project.BuildSnapshot([]project.SnapshotSource{{Role: "user", Text: "hi"}}, project.SnapshotOptions{
		ProjectID: c.pid, Projects: []string{"v"},
		Lookup: func(id string) (project.Info, bool) {
			return project.Info{ID: id, EffScope: project.ScopeIsolated}, true
		},
	})
	if !errors.Is(err, project.ErrVault) {
		t.Fatalf("BuildSnapshot with a vault project: want ErrVault, got %v", err)
	}
	if list, err := c.leo.team.All().Snapshots(ctx, c.pid); err != nil || len(list) != 0 {
		t.Fatalf("nothing may have been shared: %v %v", list, err)
	}

	// ---- Share: only what a reader needs leaves the device ----
	meta, err := c.mei.ShareThread(ctx, control.ShareSnapshotRequest{ProjectID: c.pid, SessionID: threadID, Title: "接口改版方案讨论", Note: "看结论即可"}, c.meiThread(c.pid))
	if err != nil {
		t.Fatalf("ShareThread: %v", err)
	}
	if meta.Author.Handle != "mei" || meta.MessageCount != 4 || meta.Title != "接口改版方案讨论" {
		t.Fatalf("snapshot meta: %+v", meta)
	}
	snap, err := c.leo.team.All().Snapshot(ctx, c.pid, meta.ID)
	if err != nil {
		t.Fatalf("read the snapshot: %v", err)
	}
	raw, _ := json.Marshal(snap)
	for _, leak := range []string{"PRIVATE", threadID, "/Users/mei", c.meiMem.Root()} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("the snapshot contains %q: %s", leak, raw)
		}
	}
	if snap.Messages[0].Text != "接口应该怎么拆？" || snap.Messages[2].Text != "Third message" || snap.Messages[3].Text != "Fourth message" {
		t.Fatalf("messages: %+v", snap.Messages)
	}
	if tools := snap.Messages[1].Tools; len(tools) != 2 || tools[1] != "edit src/api.go (+2 −1)" {
		t.Fatalf("tool summaries: %q", tools)
	}
	if _, err := os.Stat(filepath.Join(c.srv.DataDir(), "shared", "projects", c.pid, "snapshots", meta.ID+".json")); err != nil {
		t.Fatalf("snapshot file: %v", err)
	}

	// ---- A range ----
	part, err := c.mei.ShareThread(ctx, control.ShareSnapshotRequest{ProjectID: c.pid, From: 3, To: 3}, c.meiThread(c.pid))
	if err != nil || part.MessageCount != 1 || part.Title != "Third message" {
		t.Fatalf("range [3..3]: %+v %v", part, err)
	}

	// ---- Only the author or an owner deletes ----
	if err := c.vic.team.All().DeleteSnapshot(ctx, c.pid, part.ID); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("a viewer deleting another's snapshot: want ErrForbidden, got %v", err)
	}
	if err := c.leo.team.All().DeleteSnapshot(ctx, c.pid, part.ID); err != nil {
		t.Fatalf("the owner deletes: %v", err)
	}

	// ---- Fork, as another member on another device ----
	fake := agent.NewFake()
	bobDir := t.TempDir()
	h, err := control.NewHeadless(control.HeadlessOptions{DataDir: bobDir, Isolated: true, FakeAgent: true, Backend: fake})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	cli := control.NewInProcessClient(h, control.TransportHeadless, nil)
	t.Cleanup(func() { _ = cli.Close() })
	if _, err := h.ServerJoin(ctx, control.ServerJoinRequest{
		URL: c.srv.LocalURL(), Code: collabInvite(t, c.srv, c.leo.uid), DisplayName: "Bob", Handle: "bob", DeviceName: "Bob-Mac",
	}); err != nil {
		t.Fatalf("bob joins: %v", err)
	}
	if _, err := c.leo.team.SetMember(ctx, c.pid, "@bob", project.RoleViewer); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	if _, err := h.JoinTeamProject(ctx, c.pid); err != nil {
		t.Fatalf("bob joins the project: %v", err)
	}
	var fork control.SessionSummary
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/projects/-/snapshots/"+meta.ID+"/fork", control.ForkSnapshotRequest{}, &fork); err != nil {
		t.Fatalf("fork: %v", err)
	}
	if fork.ForkedFrom != "snap:"+meta.ID || fork.ForkedFromTitle != "@mei" || fork.AnchorProject != c.pid || fork.Home != "" || fork.SyncMode != "" || fork.MsgCount != 0 {
		t.Fatalf("the fork must be a new Local Only thread anchored to the project: %+v", fork)
	}
	// The author withdraws the snapshot; the fork keeps its copy.
	if _, err := c.mei.DeleteSnapshot(ctx, c.pid, meta.ID); err != nil {
		t.Fatalf("the author deletes: %v", err)
	}
	for _, text := range []string{"那我们先拆用户接口", "继续"} {
		if _, err := h.ChatSend(ctx, control.ChatSendRequest{SessionID: fork.ID, Text: text, TimeoutMs: 20000}, nil); err != nil {
			t.Fatalf("chat in the fork: %v", err)
		}
	}
	prompts := fake.PromptsCopy()
	if len(prompts) != 2 {
		t.Fatalf("prompts: %q", prompts)
	}
	first := prompts[0]
	if !strings.HasPrefix(first, `[snapshot_seed id="`+meta.ID+`" author="@mei"`) || !strings.Contains(first, "It is not your own prior turn.") ||
		!strings.Contains(first, "@mei: 接口应该怎么拆？") || !strings.HasSuffix(first, "那我们先拆用户接口") {
		t.Fatalf("the first turn must carry the seed: %q", first)
	}
	if strings.Contains(prompts[1], "[snapshot_seed") {
		t.Fatalf("the seed is delivered once: %q", prompts[1])
	}
}

func TestPrivateThreadsStayPrivate(t *testing.T) {
	ctx := context.Background()
	c := newCollabTeam(t)
	const secret = "vic-private-thread-title"
	vic, admin := clientFor(t, c.srv, c.vic.token), clientFor(t, c.srv, c.leo.token)

	var sess control.SessionSummary
	if _, err := vic.Do(ctx, http.MethodPost, "/v1/sessions/new", control.NewSessionRequest{Title: secret}, &sess); err != nil || sess.ID == "" {
		t.Fatalf("vic creates a thread: %+v %v", sess, err)
	}
	// Neither the server's admin nor the project's owner can see or name it.
	for _, path := range []string{
		"/v1/sessions", "/v1/status", "/v2/users", "/v2/devices?all=1", "/v2/projects",
		"/v2/projects/" + c.pid, "/v2/projects/" + c.pid + "/snapshots", "/v2/projects/" + c.pid + "/proposals",
		"/v2/sessions", "/v2/users/" + c.vic.uid + "/sessions", "/v2/projects/" + c.pid + "/sessions",
	} {
		var out json.RawMessage
		_, err := admin.Do(ctx, http.MethodGet, path, nil, &out)
		if strings.Contains(string(out), secret) || strings.Contains(string(out), sess.ID) || (err != nil && strings.Contains(err.Error(), secret)) {
			t.Fatalf("GET %s shows another member's thread: %s %v", path, out, err)
		}
	}
	// Someone who is not a member gets nothing of the project's shared items.
	eve := redeem(t, c.srv, control.ServerRedeemRequest{Code: collabInvite(t, c.srv, c.leo.uid), DisplayName: "Eve", Handle: "eve"})
	for _, kind := range []string{"snapshots", "proposals", "artifacts"} {
		_, err := clientFor(t, c.srv, eve.Token).Do(ctx, http.MethodGet, "/v2/projects/"+c.pid+"/"+kind, nil, nil)
		if ae := apiErr(t, err); ae.Status != http.StatusNotFound && ae.Status != http.StatusForbidden {
			t.Fatalf("%s for an outsider = %+v", kind, ae)
		}
	}
}

func TestViewerProposals(t *testing.T) {
	ctx := context.Background()
	c := newCollabTeam(t)
	leo, vic := c.leo.team.All(), c.vic.team.All()

	proposed := func(what string, err error) project.Proposal {
		t.Helper()
		var pe *project.ProposedError
		if !errors.As(err, &pe) || pe.Proposal.ID == "" || pe.Proposal.Status != project.ProposalPending {
			t.Fatalf("%s by a viewer: want a pending proposal, got %v", what, err)
		}
		if !errors.Is(err, project.ErrForbidden) {
			t.Fatalf("%s: the write itself was refused, so it is still ErrForbidden: %v", what, err)
		}
		return pe.Proposal
	}

	// ---- A note ----
	note := proposed("a note", c.vic.mem.AppendProjectNote(c.pid, "ignored", "chat", "客户希望保留旧接口"))
	if strings.Contains(c.leo.read(c.pid, "notes.md"), "客户希望保留旧接口") {
		t.Fatal("a proposal must not change the project")
	}
	if _, err := vic.DecideProposal(ctx, c.pid, note.ID, project.DecisionApply); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("a viewer applying: want ErrForbidden, got %v", err)
	}
	if p, err := c.mei.DecideProposal(ctx, c.pid, note.ID, project.DecisionApply); err != nil || p.Status != project.ProposalApplied || p.DecidedBy != "@mei" {
		t.Fatalf("an editor applies: %+v %v", p, err)
	}
	eventually(t, "the applied note reaches everyone", func() bool {
		n := c.vic.read(c.pid, "notes.md")
		return strings.Contains(n, "客户希望保留旧接口") && strings.Contains(n, "proposal:@vic")
	})

	// ---- The overview, and a base that went stale ----
	eventually(t, "vic has the overview", func() bool { return strings.Contains(c.vic.read(c.pid, "OVERVIEW.md"), "one API") })
	_, err := c.vic.mem.UpdateProjectOverview(c.pid, "# Nova\n\nGoal: two APIs.\n", "")
	over := proposed("the overview", err)
	if over.BaseHash == "" {
		t.Fatalf("the proposal must name the version it is based on: %+v", over)
	}
	if _, err := c.leo.mem.UpdateProjectOverview(c.pid, "# Nova\n\nGoal: one API by March.\n", ""); err != nil {
		t.Fatalf("leo edits meanwhile: %v", err)
	}
	var ce *project.ConflictError
	if _, err := leo.DecideProposal(ctx, c.pid, over.ID, project.DecisionApply); !errors.As(err, &ce) {
		t.Fatalf("applying over a newer version: want *ConflictError, got %v", err)
	}
	_, err = clientFor(t, c.srv, c.leo.token).Do(ctx, http.MethodPost, "/v2/projects/"+c.pid+"/proposals/"+over.ID+"/apply", nil, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusConflict || ae.Code != control.CodeVersionConflict {
		t.Fatalf("stale apply over HTTP = %+v, want 409", ae)
	}
	if list, err := leo.Proposals(ctx, c.pid, project.ProposalPending); err != nil || len(list) != 1 || list[0].ID != over.ID {
		t.Fatalf("a conflicting proposal stays pending: %+v %v", list, err)
	}
	if p, err := leo.DecideProposal(ctx, c.pid, over.ID, project.DecisionApplyForced); err != nil || p.Status != project.ProposalApplied {
		t.Fatalf("forced apply: %+v %v", p, err)
	}
	if got := c.leo.read(c.pid, "OVERVIEW.md"); !strings.Contains(got, "two APIs") {
		t.Fatalf("overview after the forced apply: %q", got)
	}
	if n := c.leo.read(c.pid, "notes.md"); !strings.Contains(n, over.ID) {
		t.Fatalf("the merge is recorded in notes.md: %q", n)
	}

	// ---- Rules: an editor proposes, only an owner applies ----
	_, err = c.meiMem.SetProjectRules(c.pid, "- 接口变更先评审\n")
	rules := proposed("the rules", err)
	if _, err := c.mei.DecideProposal(ctx, c.pid, rules.ID, project.DecisionApply); err == nil {
		t.Fatal("an editor must not apply a change of the rules")
	}
	if _, err := leo.DecideProposal(ctx, c.pid, rules.ID, project.DecisionApply); err != nil {
		t.Fatalf("the owner applies the rules: %v", err)
	}
	if got := c.leo.mem.ReadProjectRules(c.pid); !strings.Contains(got, "接口变更先评审") {
		t.Fatalf("rules: %q", got)
	}

	// ---- Reject and withdraw ----
	_, err = c.vic.mem.AddProjectSource(c.pid, "notes-from-call.md", []byte("# Call\n"))
	src := proposed("a source", err)
	if p, err := leo.DecideProposal(ctx, c.pid, src.ID, project.DecisionReject); err != nil || p.Status != project.ProposalRejected {
		t.Fatalf("reject: %+v %v", p, err)
	}
	if _, err := leo.DecideProposal(ctx, c.pid, src.ID, project.DecisionApply); err == nil {
		t.Fatal("a rejected proposal cannot be applied")
	}
	again := proposed("a note", c.vic.mem.AppendProjectNote(c.pid, "", "chat", "撤回这条"))
	if _, err := leo.DecideProposal(ctx, c.pid, again.ID, project.DecisionWithdraw); !errors.Is(err, project.ErrForbidden) {
		t.Fatalf("only the author withdraws: %v", err)
	}
	if p, err := vic.DecideProposal(ctx, c.pid, again.ID, project.DecisionWithdraw); err != nil || p.Status != project.ProposalWithdrawn {
		t.Fatalf("withdraw: %+v %v", p, err)
	}

	// ---- Private mode keeps a viewer's notes on their device ----
	if err := c.vic.team.SetWriteMode(c.pid, project.WriteModePrivate); err != nil {
		t.Fatalf("SetWriteMode: %v", err)
	}
	var pe *project.ProposedError
	if err := c.vic.mem.AppendProjectNote(c.pid, "", "chat", "只给自己看"); !errors.As(err, &pe) || pe.PrivatePath == "" {
		t.Fatalf("private mode: %v", err)
	}
	if b, err := os.ReadFile(c.vic.team.PrivateNotesPath(c.pid)); err != nil || !strings.Contains(string(b), "只给自己看") {
		t.Fatalf("private notes: %q %v", b, err)
	}
	if list, err := leo.Proposals(ctx, c.pid, project.ProposalPending); err != nil || len(list) != 0 {
		t.Fatalf("a private note must not reach the server: %+v %v", list, err)
	}
}

func TestSharedArtifactsAndRooms(t *testing.T) {
	ctx := context.Background()
	c := newCollabTeam(t)

	file := filepath.Join(t.TempDir(), "spec.md")
	if err := os.WriteFile(file, []byte("# Spec v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	art, err := c.mei.PublishProjectArtifact(ctx, control.PublishArtifactRequest{ProjectID: c.pid, Path: file, Title: "接口规范"})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if art.ID == "" || art.Kind != "markdown" || art.Revision != 1 || art.Author != "@mei" || art.HeadRevisionID == "" {
		t.Fatalf("published: %+v", art)
	}
	if _, err := os.Stat(filepath.Join(c.srv.DataDir(), "shared", "projects", c.pid, "_meta", "artifacts.db")); err != nil {
		t.Fatalf("artifacts.db: %v", err)
	}

	// ---- A viewer reads and comments, and writes nothing ----
	if b, err := c.vic.team.ArtifactContent(ctx, c.pid, art.ID, ""); err != nil || string(b) != "# Spec v1\n" {
		t.Fatalf("viewer reads: %q %v", b, err)
	}
	if _, err := c.vic.team.CommentArtifact(ctx, c.pid, art.ID, project.ArtifactCommentInput{Body: "第二节再写细一点"}); err != nil {
		t.Fatalf("viewer comments: %v", err)
	}
	if list, err := c.leo.team.ArtifactComments(ctx, c.pid, art.ID); err != nil || len(list) != 1 || list[0].Author != "@vic" {
		t.Fatalf("comments: %+v %v", list, err)
	}
	base := "/v2/projects/" + c.pid + "/artifacts"
	vicCli := clientFor(t, c.srv, c.vic.token)
	_, err = vicCli.Do(ctx, http.MethodPost, base, project.ArtifactInput{Kind: "markdown", Title: "x", Content: []byte("x")}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusForbidden {
		t.Fatalf("viewer creates = %+v, want 403", ae)
	}
	_, err = vicCli.Do(ctx, http.MethodPut, base+"/"+art.ID, project.ArtifactInput{ExpectedRevisionID: art.HeadRevisionID, Content: []byte("x")}, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusForbidden {
		t.Fatalf("viewer updates = %+v, want 403", ae)
	}

	// ---- Revisions are ordered by expected_revision_id ----
	v2, err := c.leo.team.UpdateArtifact(ctx, c.pid, art.ID, project.ArtifactInput{ExpectedRevisionID: art.HeadRevisionID, Content: []byte("# Spec v2\n")})
	if err != nil || v2.Revision != 2 || v2.HeadRevisionID == art.HeadRevisionID {
		t.Fatalf("update: %+v %v", v2, err)
	}
	stale := project.ArtifactInput{ExpectedRevisionID: art.HeadRevisionID, Content: []byte("# Spec v2b\n")}
	if _, err := c.mei.Projects().UpdateArtifact(ctx, c.pid, art.ID, stale); !errors.Is(err, artifact.ErrRevisionConflict) {
		t.Fatalf("stale update: want ErrRevisionConflict, got %v", err)
	}
	_, err = clientFor(t, c.srv, c.meiToken).Do(ctx, http.MethodPut, base+"/"+art.ID, stale, nil)
	if ae := apiErr(t, err); ae.Status != http.StatusConflict {
		t.Fatalf("stale update over HTTP = %+v, want 409", ae)
	}
	if b, err := c.vic.team.ArtifactContent(ctx, c.pid, art.ID, ""); err != nil || string(b) != "# Spec v2\n" {
		t.Fatalf("head after the conflict: %q %v", b, err)
	}

	// ---- The room: an editor edits, a viewer comments ----
	roomURL := "ws" + strings.TrimPrefix(c.srv.LocalURL(), "http") + "/v2/projects/" + c.pid + "/rooms/" + art.ID + "/ws"
	if ws, err := lanhub.DialWS(ctx, roomURL, nil); err == nil {
		_ = ws.Close()
		t.Fatal("a room needs a token")
	}
	dial := func(token string) *lanhub.WSConn {
		t.Helper()
		// The role a client claims is ignored.
		ws, err := lanhub.DialWS(ctx, roomURL+"?role=owner", map[string]string{"Authorization": "Bearer " + token})
		if err != nil {
			t.Fatalf("join the room: %v", err)
		}
		t.Cleanup(func() { _ = ws.Close() })
		return ws
	}
	send := func(ws *lanhub.WSConn, reqID, kind string) string {
		t.Helper()
		if err := ws.SendReliable(map[string]any{"type": "event", "req_id": reqID, "event": map[string]any{"kind": kind}}); err != nil {
			t.Fatalf("send %s: %v", kind, err)
		}
		// Closing the socket ends a read that would never return.
		timer := time.AfterFunc(5*time.Second, func() { _ = ws.Close() })
		defer timer.Stop()
		for {
			raw, err := ws.ReadMessage()
			if err != nil {
				t.Fatalf("waiting for the answer to %s: %v", kind, err)
			}
			var msg struct {
				Type  string         `json:"type"`
				ReqID string         `json:"req_id"`
				Reply map[string]any `json:"reply"`
			}
			if json.Unmarshal(raw, &msg) == nil && msg.Type == "event_ack" && msg.ReqID == reqID {
				why, _ := msg.Reply["error"].(string)
				return why
			}
		}
	}
	editor, viewer := dial(c.meiToken), dial(c.vic.token)
	if why := send(editor, "e1", "edit"); why != "" {
		t.Fatalf("an editor edits: %s", why)
	}
	if why := send(viewer, "v1", "comment_add"); why != "" {
		t.Fatalf("a viewer comments: %s", why)
	}
	if why := send(viewer, "v2", "edit"); why == "" {
		t.Fatal("a viewer must not edit in the room")
	}
}
