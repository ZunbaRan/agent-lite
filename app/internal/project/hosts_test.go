package project

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agentlite/internal/memory"
)

// teamNotes collects what a Team told its hooks.
type teamNotes struct {
	mu      sync.Mutex
	removed []string
	notices []string
}

func (n *teamNotes) hooks() TeamHooks {
	return TeamHooks{
		Removed: func(id string) { n.mu.Lock(); n.removed = append(n.removed, id); n.mu.Unlock() },
		Notice:  func(_, text string) { n.mu.Lock(); n.notices = append(n.notices, text); n.mu.Unlock() },
	}
}

func (n *teamNotes) gone() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.removed)
}

func (n *teamNotes) said(part string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, text := range n.notices {
		if strings.Contains(text, part) {
			return true
		}
	}
	return false
}

func fakeProject(id, overview string) *fakeTeamServer {
	f := newFakeTeamServer(id, RoleEditor)
	f.put("_meta/project.json", `{"id":"`+id+`","title":"Fake Project","kind":"general"}`, "@leo")
	f.put("OVERVIEW.md", overview, "@leo")
	f.put("deliverables/plan.md", "plan v1\n", "@leo")
	return f
}

func asked(hits []string, part string) bool {
	for _, hit := range hits {
		if strings.Contains(hit, part) {
			return true
		}
	}
	return false
}

func TestPeerReplicasSyncWithTheirOwnHost(t *testing.T) {
	ctx := context.Background()
	const pidMain, pidLAN = "t-aaaaaaaa22", "t-bbbbbbbb33"
	mainFake, lanFake := fakeProject(pidMain, "# Main\n"), fakeProject(pidLAN, "# LAN\n")
	mainRec, lanRec := &recorder{next: mainFake}, &recorder{next: lanFake}
	mainSrv, lanSrv := httptest.NewServer(mainRec), httptest.NewServer(lanRec)
	defer mainSrv.Close()
	defer lanSrv.Close()

	mem := memory.Open(t.TempDir())
	notes := &teamNotes{}
	team := NewTeam(mem, notes.hooks())
	mainConn := ServerConn{URL: mainSrv.URL, Token: "tok", ServerID: "srv-main", ServerName: "Main", UID: "u-mia", Handle: "mia", DisplayName: "Mia"}
	lanConn := ServerConn{URL: lanSrv.URL, Token: "tok", ServerID: "srv-lan", ServerName: "Leo's laptop", UID: "u-guest", Handle: "mia2", DisplayName: "Mia"}
	at := func(pid, rel string) string {
		return filepath.Join(mem.Root(), "projects", pid, filepath.FromSlash(rel))
	}

	if team.AnyConnected() || team.Connected() {
		t.Fatalf("a new team is connected to nothing")
	}
	team.Connect(mainConn)
	team.ConnectPeers([]ServerConn{lanConn, {URL: lanSrv.URL, Token: "tok"}, {URL: lanSrv.URL, ServerID: "srv-main"}})
	if peers := team.Peers(); len(peers) != 1 || peers[0].ServerID != "srv-lan" {
		t.Fatalf("peers = %+v: one without an ID and one with the primary's ID are not peers", peers)
	}
	if got := team.Conn(); got.ServerID != "srv-main" || got.URL != mainSrv.URL {
		t.Fatalf("the primary kept its connection: %+v", got)
	}

	if _, err := team.Join(ctx, pidMain); err != nil {
		t.Fatalf("Join on the primary: %v", err)
	}
	if _, err := team.JoinOnHost(ctx, "srv-lan", pidLAN); err != nil {
		t.Fatalf("JoinOnHost: %v", err)
	}
	if _, err := team.JoinOnHost(ctx, "srv-nowhere", pidLAN); !errors.Is(err, ErrOffline) {
		t.Fatalf("JoinOnHost on a server that is not connected = %v, want ErrOffline", err)
	}
	if _, err := team.JoinOnHost(ctx, "srv-main", pidLAN); !errors.Is(err, ErrInvalid) {
		t.Fatalf("joining a peer's replica again from the primary = %v, want ErrInvalid", err)
	}
	if got := team.origin(pidLAN); got.ServerID != "srv-lan" || got.ServerURL != lanSrv.URL {
		t.Fatalf("origin of the peer's replica = %+v", got)
	}
	if conn, ok := team.HostConnFor(pidLAN); !ok || conn.ServerID != "srv-lan" || conn.Handle != "mia2" {
		t.Fatalf("HostConnFor(peer replica) = %+v, %v", conn, ok)
	}
	if conn, ok := team.HostConnFor(pidMain); !ok || conn.ServerID != "srv-main" {
		t.Fatalf("HostConnFor(primary replica) = %+v, %v", conn, ok)
	}
	if _, ok := team.HostConnFor("no-such"); ok {
		t.Fatalf("HostConnFor of something that is no replica")
	}
	if team.ForeignReplica(pidLAN) || team.ForeignReplica(pidMain) {
		t.Fatalf("a replica of a connected peer is not foreign")
	}
	// Who the caller is depends on the server the project lives on.
	if inf, err := team.All().Info(ctx, pidLAN); err != nil || inf.Me.Handle != "mia2" || inf.Stale {
		t.Fatalf("Info of the peer's replica: %+v, %v", inf.Me, err)
	}
	mainRec.take()
	lanRec.take()

	// A change on the peer arrives from the peer, and the primary is never
	// asked about it.
	lanFake.put("deliverables/plan.md", "plan v2 (leo)\n", "@leo")
	if err := team.Sync(ctx, pidLAN); err != nil {
		t.Fatalf("Sync of the peer's replica: %v", err)
	}
	if got := readFile(t, at(pidLAN, "deliverables/plan.md")); got != "plan v2 (leo)\n" {
		t.Fatalf("the peer's change did not arrive: %q", got)
	}
	// A typed write goes to the project's own server as well.
	if err := team.AppendNote(ctx, pidLAN, "console", "from mia"); err != nil {
		t.Fatalf("AppendNote on the peer's replica: %v", err)
	}
	if notes, ok := lanFake.content("notes.md"); !ok || !strings.Contains(notes, "from mia") {
		t.Fatalf("the note did not reach the peer: %q", notes)
	}
	if asked(mainRec.take(), pidLAN) {
		t.Fatalf("the primary was asked about a project of the peer")
	}
	// A frame of the primary about the peer's project ID is not the peer's.
	lanRec.take()
	team.HandleChangedForHost(ctx, "srv-main", "project", pidLAN, 99)
	if len(lanRec.take()) != 0 || asked(mainRec.take(), pidLAN) {
		t.Fatalf("a frame of another server caused a pull")
	}
	lanFake.put("deliverables/extra.md", "extra\n", "@leo")
	team.HandleChangedForHost(ctx, "srv-lan", "project", pidLAN, 100)
	if absent(at(pidLAN, "deliverables/extra.md")) {
		t.Fatalf("the peer's own frame did not pull")
	}
	lanRec.take()
	team.HandleChangedForHost(ctx, "srv-lan", ChangeKindChat, pidLAN, 101)
	team.HandleChangedForHost(ctx, "srv-lan", ChangeKindTaskRuns, pidLAN, 102)
	if len(lanRec.take()) != 0 {
		t.Fatalf("room and task-run frames pull nothing")
	}

	// The laptop leaves the network. Its projects go stale; the primary's
	// do not, and syncing everything reports no error of the primary.
	gone := lanConn
	gone.URL = deadURL()
	team.ConnectPeers([]ServerConn{gone})
	mainFake.put("OVERVIEW.md", "# Main v2\n", "@leo")
	if err := team.SyncAll(ctx); err != nil {
		t.Fatalf("SyncAll with an unreachable peer: %v", err)
	}
	if got := readFile(t, at(pidMain, "OVERVIEW.md")); got != "# Main v2\n" {
		t.Fatalf("the primary's replica was held up by the peer: %q", got)
	}
	if !team.Online() {
		t.Fatalf("an unreachable peer marked the primary offline")
	}
	if online, lastErr, ok := team.HostState("srv-lan"); !ok || online || lastErr == "" {
		t.Fatalf("HostState(peer) = %v, %q, %v", online, lastErr, ok)
	}
	if online, lastErr, ok := team.HostState(""); !ok || !online || lastErr != "" {
		t.Fatalf("HostState(primary) = %v, %q, %v", online, lastErr, ok)
	}
	if _, _, ok := team.HostState("srv-nowhere"); ok {
		t.Fatalf("HostState of a server that is not connected")
	}
	if err := team.SyncHost(ctx, "srv-lan"); !errors.Is(err, ErrOffline) {
		t.Fatalf("SyncHost(unreachable peer) = %v, want ErrOffline", err)
	}
	if err := team.SyncHost(ctx, "srv-main"); err != nil {
		t.Fatalf("SyncHost(primary): %v", err)
	}
	if inf, _ := team.All().Info(ctx, pidLAN); !inf.Stale {
		t.Fatalf("the replica of an unreachable peer is stale")
	}
	if inf, _ := team.All().Info(ctx, pidMain); inf.Stale {
		t.Fatalf("the primary's replica is not stale")
	}
	// Offline work for the peer waits in its outbox.
	if err := mem.AppendProjectNote(pidLAN, "ignored", "console", "written while the laptop was away"); err != nil {
		t.Fatalf("an offline note for the peer is queued: %v", err)
	}
	if team.Outbox(pidLAN) != 1 {
		t.Fatalf("outbox of the peer's replica = %d", team.Outbox(pidLAN))
	}

	// Back again: the outbox goes to the peer.
	team.ConnectPeers([]ServerConn{lanConn})
	if err := team.SyncAll(ctx); err != nil {
		t.Fatalf("SyncAll after the peer came back: %v", err)
	}
	if notes, _ := lanFake.content("notes.md"); !strings.Contains(notes, "written while the laptop was away") || team.Outbox(pidLAN) != 0 {
		t.Fatalf("the outbox did not reach the peer: %q", notes)
	}
	if online, _, _ := team.HostState("srv-lan"); !online {
		t.Fatalf("the peer answers again")
	}

	// Leaving the primary keeps the peer and its replica.
	team.Disconnect(true)
	if team.Connected() || !team.AnyConnected() {
		t.Fatalf("after Disconnect: Connected=%v AnyConnected=%v", team.Connected(), team.AnyConnected())
	}
	if !absent(at(pidMain, "OVERVIEW.md")) || absent(at(pidLAN, "OVERVIEW.md")) {
		t.Fatalf("Disconnect(true) deletes the primary's replicas and only those")
	}
	if err := team.Sync(ctx, pidLAN); err != nil {
		t.Fatalf("Sync with only a peer connected: %v", err)
	}
	if err := team.AppendNote(ctx, pidLAN, "console", "peer only"); err != nil {
		t.Fatalf("a typed write with only a peer connected: %v", err)
	}

	// Without its server a replica is foreign and left alone.
	team.Connect(mainConn)
	team.DisconnectPeer("srv-main", true) // the primary is no peer
	if !team.Connected() {
		t.Fatalf("DisconnectPeer detached the primary")
	}
	team.DisconnectPeer("srv-lan", false)
	if len(team.Peers()) != 0 || !team.ForeignReplica(pidLAN) || absent(at(pidLAN, "OVERVIEW.md")) {
		t.Fatalf("DisconnectPeer(false) keeps the replica as a foreign one")
	}
	mainRec.take()
	if err := team.Sync(ctx, pidLAN); err != nil {
		t.Fatalf("Sync of a foreign replica: %v", err)
	}
	if err := team.AppendNote(ctx, pidLAN, "console", "nowhere to go"); err != nil {
		t.Fatalf("a note for a server that is not connected is queued: %v", err)
	}
	if asked(mainRec.take(), pidLAN) || team.Outbox(pidLAN) != 1 {
		t.Fatalf("a write for a server that is not connected went to the primary (outbox %d)", team.Outbox(pidLAN))
	}
	if notes.gone() != 1 { // the primary's replica, at Disconnect(true)
		t.Fatalf("replicas removed = %d", notes.gone())
	}
	team.ConnectPeers([]ServerConn{lanConn})
	team.DisconnectPeer("srv-lan", true)
	if !absent(at(pidLAN, "OVERVIEW.md")) {
		t.Fatalf("DisconnectPeer(true) deletes the peer's replicas")
	}
}

func TestPublishToAPeer(t *testing.T) {
	ctx := context.Background()
	lanFake := newFakeTeamServer("t-cccccccc44", RoleOwner)
	lanSrv := httptest.NewServer(lanFake)
	defer lanSrv.Close()

	mem := memory.Open(t.TempDir())
	team := NewTeam(mem, TeamHooks{})
	if _, err := mem.CreateProjectSpace("nova", "Nova", "client-delivery", ""); err != nil {
		t.Fatal(err)
	}
	if err := mem.SetProjectScope("nova", "shared"); err != nil {
		t.Fatal(err)
	}
	if _, err := team.PublishToHost(ctx, "srv-lan", "nova"); !errors.Is(err, ErrOffline) {
		t.Fatalf("PublishToHost without the host = %v, want ErrOffline", err)
	}
	team.ConnectPeers([]ServerConn{{URL: lanSrv.URL, Token: "tok", ServerID: "srv-lan", UID: "u-mia", Handle: "mia"}})
	if _, err := team.Publish(ctx, "nova"); !errors.Is(err, ErrOffline) {
		t.Fatalf("Publish without a primary = %v, want ErrOffline", err)
	}
	inf, err := team.PublishToHost(ctx, "srv-lan", "nova")
	if err != nil {
		t.Fatalf("PublishToHost: %v", err)
	}
	if inf.ID != "t-cccccccc44" || team.origin(inf.ID).ServerID != "srv-lan" {
		t.Fatalf("published as %s with origin %+v", inf.ID, team.origin(inf.ID))
	}
	if conn, ok := team.HostConnFor("nova"); !ok || conn.ServerID != "srv-lan" {
		t.Fatalf("the old ID resolves to the peer's replica: %+v, %v", conn, ok)
	}
	if _, err := team.AvailableOnHost(ctx, "srv-nowhere"); !errors.Is(err, ErrOffline) {
		t.Fatalf("AvailableOnHost on a server that is not connected = %v, want ErrOffline", err)
	}
}

// movedGate answers 410 "moved" for a project once redirect is set.
type movedGate struct {
	next http.Handler
	pid  string

	mu       sync.Mutex
	redirect *ProjectMovedRedirect
}

func (g *movedGate) move(to ProjectMovedRedirect) {
	g.mu.Lock()
	g.redirect = &to
	g.mu.Unlock()
}

func (g *movedGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	redirect := g.redirect
	g.mu.Unlock()
	if redirect != nil && strings.HasPrefix(r.URL.Path, "/v2/projects/"+g.pid) {
		fakeFail(w, http.StatusGone, "moved", MovedDetail{MovedTo: *redirect})
		return
	}
	g.next.ServeHTTP(w, r)
}

func TestReplicaFollowsAMovedProject(t *testing.T) {
	ctx := context.Background()
	const pid = "t-dddddddd55"
	oldFake, newFake := fakeProject(pid, "# Project\n"), fakeProject(pid, "# Project\n")
	gate := &movedGate{next: oldFake, pid: pid}
	oldSrv, newSrv := httptest.NewServer(gate), httptest.NewServer(newFake)
	defer oldSrv.Close()
	defer newSrv.Close()
	oldConn := ServerConn{URL: oldSrv.URL, Token: "tok", ServerID: "srv-lan", UID: "u-mia", Handle: "mia"}
	newConn := ServerConn{URL: newSrv.URL, Token: "tok", ServerID: "srv-main", ServerName: "Main", UID: "u-mia9", Handle: "mia"}
	redirect := ProjectMovedRedirect{ProjectID: pid, FromServerID: "srv-lan", MovedToServerID: "srv-main", MovedToURL: "http://somewhere.invalid:1"}

	mem := memory.Open(t.TempDir())
	notes := &teamNotes{}
	team := NewTeam(mem, notes.hooks())
	at := func(rel string) string { return filepath.Join(mem.Root(), "projects", pid, filepath.FromSlash(rel)) }
	team.ConnectPeers([]ServerConn{oldConn})
	if _, err := team.JoinOnHost(ctx, "srv-lan", pid); err != nil {
		t.Fatalf("JoinOnHost: %v", err)
	}
	// Work that has not gone up yet: a file changed on disk and a note.
	mustWrite(t, at("deliverables/plan.md"), "plan v2 (mia)\n")

	// The project moves to a server this device is not connected to. The
	// replica is not a purged one: it stays, and so does the work.
	gate.move(redirect)
	if err := team.Sync(ctx, pid); err != nil {
		t.Fatalf("Sync of a moved project whose new server is not connected: %v", err)
	}
	team.HandleChangedForHost(ctx, "srv-lan", "project", pid, 50)
	if notes.gone() != 0 || absent(at("OVERVIEW.md")) || readFile(t, at("deliverables/plan.md")) != "plan v2 (mia)\n" {
		t.Fatalf("a moved project's replica must stay as it is")
	}
	if got := team.origin(pid).ServerID; got != "srv-lan" {
		t.Fatalf("the replica switched to a server that is not connected: %q", got)
	}
	if to, ok := team.MovedTo(pid); !ok || to.MovedToServerID != "srv-main" {
		t.Fatalf("MovedTo = %+v, %v", to, ok)
	}
	if !notes.said("已迁移") {
		t.Fatalf("the user was not told that the project moved")
	}
	if err := team.AppendNote(ctx, pid, "console", "kept for the new server"); err != nil {
		t.Fatalf("a note for a moved project is queued: %v", err)
	}
	if team.Outbox(pid) != 1 {
		t.Fatalf("outbox = %d", team.Outbox(pid))
	}

	// Connected to the new server, the replica follows: by the server's ID,
	// to the address this device has for it, not to the one in the redirect.
	team.Connect(newConn)
	if err := team.Sync(ctx, pid); err != nil {
		t.Fatalf("Sync after the new server was connected: %v", err)
	}
	if o := team.origin(pid); o.ServerID != "srv-main" || o.ServerURL != newSrv.URL {
		t.Fatalf("origin after following the move = %+v", o)
	}
	if _, ok := team.MovedTo(pid); ok {
		t.Fatalf("MovedTo is over once the replica followed")
	}
	if got, _ := newFake.content("deliverables/plan.md"); got != "plan v2 (mia)\n" {
		t.Fatalf("the local change did not go to the new server: %q", got)
	}
	if got, _ := newFake.content("notes.md"); !strings.Contains(got, "kept for the new server") || team.Outbox(pid) != 0 {
		t.Fatalf("the queued note did not go to the new server: %q", got)
	}
	if got, _ := oldFake.content("deliverables/plan.md"); got != "plan v1\n" {
		t.Fatalf("the old server was written to after the move: %q", got)
	}
	if notes.gone() != 0 {
		t.Fatalf("following a move removed the replica")
	}
	if conn, ok := team.HostConnFor(pid); !ok || conn.ServerID != "srv-main" || conn.UID != "u-mia9" {
		t.Fatalf("HostConnFor after the move = %+v, %v", conn, ok)
	}
	// The old server still announces changes; they are not this replica's.
	team.HandleChangedForHost(ctx, "srv-lan", "project", pid, 51)
	if team.origin(pid).ServerID != "srv-main" || absent(at("OVERVIEW.md")) {
		t.Fatalf("a frame of the old server touched the replica")
	}
}

func TestMovedProjectWaitsForMembership(t *testing.T) {
	ctx := context.Background()
	const pid = "t-eeeeeeee66"
	oldFake := fakeProject(pid, "# Project\n")
	gate := &movedGate{next: oldFake, pid: pid}
	oldSrv := httptest.NewServer(gate)
	defer oldSrv.Close()
	// The new server does not know this member (yet): it answers 404.
	newSrv := httptest.NewServer(newFakeTeamServer("t-zzzzzzzz77", RoleEditor))
	defer newSrv.Close()

	mem := memory.Open(t.TempDir())
	notes := &teamNotes{}
	team := NewTeam(mem, notes.hooks())
	team.Connect(ServerConn{URL: newSrv.URL, Token: "tok", ServerID: "srv-main", UID: "u-mia", Handle: "mia"})
	team.ConnectPeers([]ServerConn{{URL: oldSrv.URL, Token: "tok", ServerID: "srv-lan", UID: "u-mia", Handle: "mia"}})
	if _, err := team.JoinOnHost(ctx, "srv-lan", pid); err != nil {
		t.Fatalf("JoinOnHost: %v", err)
	}
	gate.move(ProjectMovedRedirect{ProjectID: pid, MovedToServerID: "srv-main"})
	if err := team.SyncAll(ctx); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	// A 404 of the new server must not be taken for "no longer a member"
	// of a replica that still points at the old one.
	if notes.gone() != 0 || len(team.Replicas()) != 1 || team.origin(pid).ServerID != "srv-lan" {
		t.Fatalf("the replica must wait until its member is let in on the new server (removed=%d)", notes.gone())
	}
	if _, ok := team.MovedTo(pid); !ok || !notes.said("邀请") {
		t.Fatalf("the user was not told to ask for an invite")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// A progress update can sync the replica just as the device reports a
// terminal receipt. Neither a missing route nor a primary fallback is safe.
func TestSessionRouteDuringReplicaSync(t *testing.T) {
	team := NewTeam(memory.Open(t.TempDir()), TeamHooks{})
	const slug = "t-cccccccc44"
	team.Connect(ServerConn{ServerID: "primary", URL: "https://primary.invalid"})
	team.ConnectPeers([]ServerConn{{ServerID: "peer", URL: "https://peer.invalid"}})
	origin := memory.ProjectOrigin{ServerID: "peer", Role: "editor"}
	if err := team.saveOrigin(slug, origin); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(done)
	for range 3 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				host, ok := team.HostConnFor(slug)
				if !ok || host.ServerID != "peer" {
					t.Errorf("wrong project host during replica update: %q", host.ServerID)
					return
				}
			}
		})
	}
	for range 100 {
		origin.Seq++
		if err := team.saveOrigin(slug, origin); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionRouteWithDamagedOrigin(t *testing.T) {
	team := NewTeam(memory.Open(t.TempDir()), TeamHooks{})
	const slug = "t-cccccccc44"
	team.Connect(ServerConn{ServerID: "primary", URL: "https://primary.invalid"})
	if err := team.saveOrigin(slug, memory.ProjectOrigin{Role: "editor"}); err != nil {
		t.Fatal(err)
	}
	if h, ok := team.HostConnFor(slug); !ok || h.ServerID != "primary" {
		t.Fatal("legacy origin did not resolve to primary")
	}
	if err := os.WriteFile(team.metaPath(slug, replicaOriginFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := team.HostConnFor(slug); ok {
		t.Fatal("damaged origin fell back to primary")
	}
	if _, _, err := team.roomClient(slug); !errors.Is(err, ErrOffline) {
		t.Fatalf("unexpected session route: %v", err)
	}
}
