package project

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agentlite/internal/memory"
	"agentlite/internal/passport"
)

// recorder counts the requests a server got, by "METHOD path".
type recorder struct {
	mu   sync.Mutex
	hits []string
	next http.Handler
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.hits = append(r.hits, req.Method+" "+req.URL.Path)
	r.mu.Unlock()
	r.next.ServeHTTP(w, req)
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.hits
	r.hits = nil
	return out
}

func TestReplicaOfAnotherServerIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	const pid = "t-abcdefgh23"
	homeFake := newFakeTeamServer(pid, RoleEditor)
	homeFake.put("_meta/project.json", `{"id":"t-abcdefgh23","title":"Fake Project","kind":"general"}`, "@leo")
	homeFake.put("OVERVIEW.md", "# Home\n", "@leo")
	homeFake.put("deliverables/plan.md", "plan v1\n", "@leo")
	home := httptest.NewServer(homeFake)
	defer home.Close()
	// Another server: it has never heard of the project and answers 404, as
	// a server does to somebody who is not a member.
	otherRec := &recorder{next: newFakeTeamServer("t-zzzzzzzz77", RoleEditor)}
	other := httptest.NewServer(otherRec)
	defer other.Close()

	mem := memory.Open(t.TempDir())
	var removed []string
	team := NewTeam(mem, TeamHooks{Removed: func(id string) { removed = append(removed, id) }})
	homeConn := ServerConn{URL: home.URL, Token: "tok", ServerID: "srv-home", UID: "u-mia", Handle: "mia", DisplayName: "Mia"}
	otherConn := ServerConn{URL: other.URL, Token: "tok", ServerID: "srv-other", UID: "u-mia", Handle: "mia", DisplayName: "Mia"}
	dir := filepath.Join(mem.Root(), "projects", pid)
	at := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }

	team.Connect(homeConn)
	if _, err := team.Join(ctx, pid); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if err := team.Sync(ctx, pid); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if got := team.origin(pid).ServerID; got != "srv-home" {
		t.Fatalf("the origin records the server: %q", got)
	}
	if team.ForeignReplica(pid) {
		t.Fatalf("a replica of the connected server is not foreign")
	}

	// Work done while the home server is away: a queued note and a file
	// changed on disk.
	away := homeConn
	away.URL = deadURL()
	team.Connect(away)
	if err := mem.AppendProjectNote(pid, "ignored", "console", "written offline"); err != nil {
		t.Fatalf("an offline note is queued: %v", err)
	}
	mustWrite(t, at("deliverables/plan.md"), "plan v2 (mia, offline)\n")
	if team.Outbox(pid) != 1 {
		t.Fatalf("outbox = %d", team.Outbox(pid))
	}

	// The device now talks to the other server.
	team.Connect(otherConn)
	if !team.ForeignReplica(pid) {
		t.Fatalf("the replica belongs to another server than the connected one")
	}
	if err := team.Sync(ctx, pid); err != nil {
		t.Fatalf("Sync of a foreign replica must do nothing, got %v", err)
	}
	if err := team.SyncAll(ctx); err != nil {
		t.Fatalf("SyncAll with a foreign replica: %v", err)
	}
	if err := team.PushLocal(ctx, pid); err != nil {
		t.Fatalf("PushLocal of a foreign replica: %v", err)
	}
	for _, hit := range otherRec.take() {
		if strings.Contains(hit, pid) {
			t.Fatalf("the other server was asked about a project of the home server: %s", hit)
		}
	}
	if len(removed) != 0 || absent(at("OVERVIEW.md")) || len(team.Replicas()) != 1 {
		t.Fatalf("a 404 of the wrong server must not delete the replica (removed=%v)", removed)
	}
	if got := team.origin(pid); got.ServerID != "srv-home" || got.ServerURL == other.URL {
		t.Fatalf("the origin must keep its server: %+v", got)
	}
	if team.Outbox(pid) != 1 || readText(t, at("deliverables/plan.md")) != "plan v2 (mia, offline)\n" {
		t.Fatalf("the offline work must wait for its own server")
	}
	// Leaving the other server, replicas and all, leaves this one.
	team.Disconnect(true)
	if absent(at("OVERVIEW.md")) || len(removed) != 0 {
		t.Fatalf("leaving one server deleted another server's project")
	}

	// Back on the home server everything arrives.
	team.Connect(homeConn)
	if team.ForeignReplica(pid) {
		t.Fatalf("back home the replica is not foreign")
	}
	if err := team.Sync(ctx, pid); err != nil {
		t.Fatalf("Sync at home: %v", err)
	}
	if team.Outbox(pid) != 0 {
		t.Fatalf("the outbox was not flushed at home")
	}
	if notes, _ := homeFake.content("notes.md"); strings.Count(notes, "written offline") != 1 {
		t.Fatalf("the offline note did not reach the home server: %q", notes)
	}
	if plan, _ := homeFake.content("deliverables/plan.md"); plan != "plan v2 (mia, offline)\n" {
		t.Fatalf("the offline edit did not reach the home server: %q", plan)
	}

	// A replica from before origins recorded their server matches any
	// server, as it always did: there the 404 still means "not a member".
	o := team.origin(pid)
	o.ServerID = ""
	if err := team.saveOrigin(pid, o); err != nil {
		t.Fatal(err)
	}
	team.Connect(otherConn)
	if team.ForeignReplica(pid) {
		t.Fatalf("an origin without a server ID matches every server")
	}
	if err := team.Sync(ctx, pid); err != nil {
		t.Fatalf("Sync of a legacy replica: %v", err)
	}
	if len(team.Replicas()) != 0 {
		t.Fatalf("a legacy replica the server does not know is dropped, as before")
	}
}

func TestOtherServerRule(t *testing.T) {
	for _, tc := range []struct {
		origin, conn string
		want         bool
	}{
		{"srv-a", "srv-a", false},
		{"srv-a", "srv-b", true},
		{"", "srv-b", false},
		{"srv-a", "", false},
		{"", "", false},
	} {
		if got := otherServer(memory.ProjectOrigin{ServerID: tc.origin}, ServerConn{ServerID: tc.conn}); got != tc.want {
			t.Errorf("otherServer(origin %q, conn %q) = %v, want %v", tc.origin, tc.conn, got, tc.want)
		}
	}
}

// workLogServer answers the claim board under /v2 (when v2 is set) and /v1.
type workLogServer struct {
	v2 bool
}

func (s *workLogServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const pid = "t-abcdefgh23"
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/v2/projects/t-missing2222/"):
		// A project this member cannot see: 404, yet not a missing route.
		fakeFail(w, http.StatusNotFound, "project not found: t-missing2222", nil)
	case strings.HasPrefix(path, "/v2/projects/"+pid+"/") && !s.v2:
		fakeFail(w, http.StatusNotFound, "no such route: "+path, nil)
	case strings.HasSuffix(path, "/"+pid+"/claims") && r.Method == http.MethodGet:
		fakeOK(w, WorkItemsResponse{Items: []WorkItem{{ID: "wi-1", ProjectID: pid, Title: "from " + path[:3]}}})
	case strings.HasSuffix(path, "/"+pid+"/claims") && r.Method == http.MethodPost:
		var req WorkClaimRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		fakeOK(w, ClaimResult{Item: WorkItem{ID: "wi-2", Title: req.Title, ThreadID: req.ThreadID, Status: WorkClaimed}})
	case strings.HasSuffix(path, "/"+pid+"/claims/wi-2/release") && r.Method == http.MethodPost:
		var req WorkReleaseRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		fakeOK(w, WorkItem{ID: "wi-2", Status: req.NextStatus})
	case strings.HasSuffix(path, "/"+pid+"/memory") && r.Method == http.MethodGet:
		fakeOK(w, MemoryLogResponse{Entries: []MemoryEntry{{Seq: 7, Text: "after=" + r.URL.Query().Get("after")}}})
	case strings.HasSuffix(path, "/"+pid+"/memory") && r.Method == http.MethodPost:
		var in MemoryEntryInput
		_ = json.NewDecoder(r.Body).Decode(&in)
		fakeOK(w, MemoryEntry{Seq: 8, Text: in.Text})
	case strings.HasPrefix(path, "/v1/"):
		fakeFail(w, http.StatusNotFound, "unknown endpoint: "+r.Method+" "+path, nil)
	default:
		fakeFail(w, http.StatusNotFound, "no such route: "+path, nil)
	}
}

func TestWorkLogUsesV2AndFallsBackToV1(t *testing.T) {
	ctx := context.Background()
	const pid = "t-abcdefgh23"

	// A server with the /v2 routes: /v1 is never asked.
	rec := &recorder{next: &workLogServer{v2: true}}
	ts := httptest.NewServer(rec)
	defer ts.Close()
	c := NewClient(ServerConn{URL: ts.URL, Token: "tok"})
	items, err := c.WorkItems(ctx, pid)
	if err != nil || len(items) != 1 || items[0].Title != "from /v2" {
		t.Fatalf("WorkItems: %v %+v", err, items)
	}
	claim, err := c.ClaimWorkItem(ctx, pid, WorkClaimRequest{WorkItemInput: WorkItemInput{Title: "Intro"}, ThreadID: "th-1"})
	if err != nil || claim.Item.Title != "Intro" || claim.Item.ThreadID != "th-1" {
		t.Fatalf("ClaimWorkItem: %v %+v", err, claim)
	}
	done, err := c.ReleaseWorkItem(ctx, pid, "wi-2", WorkReleaseRequest{NextStatus: "done"})
	if err != nil || done.Status != "done" {
		t.Fatalf("ReleaseWorkItem: %v %+v", err, done)
	}
	log, err := c.MemoryLog(ctx, pid, 5)
	if err != nil || len(log.Entries) != 1 || log.Entries[0].Text != "after=5" {
		t.Fatalf("MemoryLog: %v %+v", err, log)
	}
	entry, err := c.AppendMemory(ctx, pid, MemoryEntryInput{Text: "short sentences"})
	if err != nil || entry.Text != "short sentences" {
		t.Fatalf("AppendMemory: %v %+v", err, entry)
	}
	hits := rec.take()
	if len(hits) != 5 {
		t.Fatalf("five calls, five requests: %v", hits)
	}
	for _, h := range hits {
		if !strings.Contains(h, " /v2/projects/"+pid+"/") {
			t.Fatalf("a server with the /v2 routes must not be asked elsewhere: %v", hits)
		}
	}
	// A project that is not there is not a missing route: no second try.
	if _, err := c.WorkItems(ctx, "t-missing2222"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing project: want ErrNotFound, got %v", err)
	}
	if hits := rec.take(); len(hits) != 1 || !strings.HasPrefix(hits[0], "GET /v2/") {
		t.Fatalf("a missing project must not fall back to /v1: %v", hits)
	}

	// An older server: /v2 says "no such route" once, then /v1 is used.
	old := &recorder{next: &workLogServer{}}
	ots := httptest.NewServer(old)
	defer ots.Close()
	mem := memory.Open(t.TempDir())
	team := NewTeam(mem, TeamHooks{})
	team.Connect(ServerConn{URL: ots.URL, Token: "tok", ServerID: "srv-old"})
	items, err = team.WorkItems(ctx, pid)
	if err != nil || len(items) != 1 || items[0].Title != "from /v1" {
		t.Fatalf("WorkItems on an older server: %v %+v", err, items)
	}
	if hits := old.take(); len(hits) != 2 || !strings.HasPrefix(hits[0], "GET /v2/") || !strings.HasPrefix(hits[1], "GET /v1/") {
		t.Fatalf("first /v2, then /v1: %v", hits)
	}
	if _, err := team.ClaimWorkItem(ctx, pid, WorkClaimRequest{WorkItemInput: WorkItemInput{Title: "Intro"}}); err != nil {
		t.Fatalf("ClaimWorkItem on an older server: %v", err)
	}
	if hits := old.take(); len(hits) != 1 || hits[0] != "POST /v1/projects/"+pid+"/claims" {
		t.Fatalf("the client remembers a server without /v2 work routes: %v", hits)
	}
	// Compaction exists nowhere on this server: the old explanation stays.
	err = team.CompactMemory(ctx, pid, MemoryCompactRequest{ThroughSeq: 1, Summary: "s"})
	if err == nil || !strings.Contains(err.Error(), "newer agent-lite") {
		t.Fatalf("a server without the route at all: %v", err)
	}
	// A local project has no board on any server.
	if _, err := team.WorkItems(ctx, "local-notes"); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("a local project: want ErrLocalOnly, got %v", err)
	}
}

func TestClientPinsTheServerCertificate(t *testing.T) {
	ctx := context.Background()
	const pid = "t-abcdefgh23"
	dir := t.TempDir()
	cert, fp, err := passport.LoadOrCreateTLSCert(filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem"), "test")
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}
	ts := httptest.NewUnstartedServer(newFakeTeamServer(pid, RoleEditor))
	ts.Listener = passport.WrapTLSListener(ts.Listener, cert) // http and https on one port
	ts.Start()
	defer ts.Close()
	addr := ts.Listener.Addr().String()

	pinned := NewClient(ServerConn{URL: "https://" + addr, Token: "tok", TLSFingerprint: fp})
	if inf, err := pinned.Info(ctx, pid); err != nil || inf.ID != pid {
		t.Fatalf("a pinned https client: %v %+v", err, inf)
	}
	// The pin as a person would paste it.
	pasted := NewClient(ServerConn{URL: "https://" + addr, Token: "tok", TLSFingerprint: strings.ToUpper(fp)})
	if _, err := pasted.Info(ctx, pid); err != nil {
		t.Fatalf("a pin in upper case: %v", err)
	}
	for name, conn := range map[string]ServerConn{
		"wrong pin":     {URL: "https://" + addr, Token: "tok", TLSFingerprint: "sha256:" + strings.Repeat("0", 64)},
		"unreadable":    {URL: "https://" + addr, Token: "tok", TLSFingerprint: "not-a-fingerprint"},
		"no pin at all": {URL: "https://" + addr, Token: "tok"},
	} {
		if _, err := NewClient(conn).Info(ctx, pid); !errors.Is(err, ErrOffline) {
			t.Fatalf("%s: the certificate must be refused, got %v", name, err)
		}
	}
	// Plain HTTP on the same port still works, with or without a pin.
	plain := NewClient(ServerConn{URL: "http://" + addr, Token: "tok", TLSFingerprint: fp})
	if inf, err := plain.Info(ctx, pid); err != nil || inf.ID != pid {
		t.Fatalf("plain http: %v %+v", err, inf)
	}
}
