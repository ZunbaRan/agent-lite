package project

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/memory"
)

// ---------- A team server small enough to read ----------

type fakeFile struct {
	data    []byte
	seq     uint64
	by      string
	deleted bool
}

// fakeTeamServer serves one Team Project over the part of /v2/projects/* the
// replica syncer uses. The real server is tested in package serve, which this
// package cannot import.
type fakeTeamServer struct {
	mu     sync.Mutex
	id     string
	role   Role
	seq    uint64
	files  map[string]*fakeFile
	keys   map[string]bool
	purged bool
}

func newFakeTeamServer(id string, role Role) *fakeTeamServer {
	return &fakeTeamServer{id: id, role: role, files: map[string]*fakeFile{}, keys: map[string]bool{}}
}

func (f *fakeTeamServer) putLocked(rel, data, by string) {
	f.seq++
	f.files[rel] = &fakeFile{data: []byte(data), seq: f.seq, by: by}
}

// put changes a file the way another member would.
func (f *fakeTeamServer) put(rel, data, by string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putLocked(rel, data, by)
}

func (f *fakeTeamServer) del(rel, by string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	f.files[rel] = &fakeFile{seq: f.seq, by: by, deleted: true}
}

func (f *fakeTeamServer) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// content returns a live file's text; ok is false when it is absent or deleted.
func (f *fakeTeamServer) content(rel string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.files[rel]
	if !ok || cur.deleted {
		return "", false
	}
	return string(cur.data), true
}

func (f *fakeTeamServer) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p, cur := range f.files {
		if !cur.deleted {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func fakeOK(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": v})
}

func fakeFail(w http.ResponseWriter, status int, msg string, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "data": data, "error": map[string]string{"code": "test", "message": msg}})
}

func (f *fakeTeamServer) info() Info {
	return Info{
		ProjectMeta: memory.ProjectMeta{ID: f.id, Title: "Fake Project", Kind: "general"},
		EffScope:    ScopeShared, Published: true, MyRole: f.role, ChangeSeq: f.seq,
		Members: []Member{
			{UID: "u-leo", Handle: "leo", DisplayName: "Leo", Role: RoleOwner},
			{UID: "u-mia", Handle: "mia", DisplayName: "Mia", Role: f.role},
		},
	}
}

func (f *fakeTeamServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok" {
		fakeFail(w, http.StatusUnauthorized, "no token", nil)
		return
	}
	if r.URL.Path == "/v2/projects/import" && r.Method == http.MethodPost {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			fakeFail(w, http.StatusBadRequest, err.Error(), nil)
			return
		}
		var meta ImportMeta
		_ = json.Unmarshal([]byte(r.FormValue("meta")), &meta)
		for _, fh := range r.MultipartForm.File["file"] {
			rel, _ := url.PathUnescape(fh.Header.Get("X-Project-Path"))
			part, err := fh.Open()
			if err != nil {
				fakeFail(w, http.StatusBadRequest, err.Error(), nil)
				return
			}
			data, _ := io.ReadAll(part)
			part.Close()
			f.putLocked(rel, string(data), "@mia")
		}
		if len(meta.Biz) > 0 {
			f.putLocked("biz.json", string(meta.Biz), "@mia")
		}
		inf := f.info()
		inf.Title = meta.Title
		fakeOK(w, inf)
		return
	}
	prefix := "/v2/projects/" + f.id
	if r.URL.Path != prefix && !strings.HasPrefix(r.URL.Path, prefix+"/") {
		fakeFail(w, http.StatusNotFound, "no such project", nil)
		return
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, prefix), "/")
	if f.purged && rest != "manifest" {
		fakeFail(w, http.StatusGone, "purged", nil)
		return
	}
	switch {
	case rest == "" && r.Method == http.MethodGet:
		fakeOK(w, f.info())
	case rest == "manifest" && r.Method == http.MethodGet:
		since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
		res := ManifestResponse{Entries: []FileEntry{}, Seq: f.seq, MyRole: f.role, Purged: f.purged}
		for p, cur := range f.files {
			if cur.seq > since {
				res.Entries = append(res.Entries, FileEntry{Path: p, SHA256: hashBytes(cur.data), Size: int64(len(cur.data)),
					Type: fileType(filepath.Base(p)), UpdatedBy: cur.by, Seq: cur.seq, Deleted: cur.deleted})
			}
		}
		sort.Slice(res.Entries, func(i, j int) bool { return res.Entries[i].Seq < res.Entries[j].Seq })
		fakeOK(w, res)
	case rest == "notes" && r.Method == http.MethodPost:
		var req NoteRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !f.role.CanEdit() {
			fakeFail(w, http.StatusForbidden, "viewer", nil)
			return
		}
		if !f.keys[req.Key] {
			f.keys[req.Key] = true
			prev := ""
			if cur, ok := f.files["notes.md"]; ok {
				prev = string(cur.data)
			}
			f.putLocked("notes.md", prev+"\n## 2026-01-01 10:00 · @mia · "+req.Source+"\n"+strings.TrimSpace(req.Text)+"\n", "@mia")
		}
		fakeOK(w, WriteResult{Path: "notes.md", Seq: f.seq})
	case rest == "overview" && r.Method == http.MethodPut:
		var req ContentRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !f.role.CanEdit() {
			fakeFail(w, http.StatusForbidden, "viewer", nil)
			return
		}
		if cur, ok := f.files["OVERVIEW.md"]; ok && !cur.deleted && req.ExpectedHash != hashBytes(cur.data) {
			fakeFail(w, http.StatusConflict, "changed", wireConflict{Path: "OVERVIEW.md", CurrentHash: hashBytes(cur.data), CurrentBy: cur.by})
			return
		}
		f.putLocked("OVERVIEW.md", strings.TrimRight(req.Content, "\n")+"\n", "@mia")
		fakeOK(w, WriteResult{Path: "OVERVIEW.md", Seq: f.seq})
	case strings.HasPrefix(rest, "files/"):
		rel := strings.TrimPrefix(rest, "files/")
		cur, ok := f.files[rel]
		live := ok && !cur.deleted
		expected := strings.Trim(r.Header.Get("If-Match"), `"`)
		conflict := func() {
			d := wireConflict{Path: rel}
			if live {
				d.CurrentHash, d.CurrentBy = hashBytes(cur.data), cur.by
			}
			fakeFail(w, http.StatusConflict, "changed", d)
		}
		switch r.Method {
		case http.MethodGet:
			if !live {
				fakeFail(w, http.StatusNotFound, "no such file", nil)
				return
			}
			etag := `"` + hashBytes(cur.data) + `"`
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
			_, _ = w.Write(cur.data)
		case http.MethodPut, http.MethodDelete:
			if !f.role.CanEdit() {
				fakeFail(w, http.StatusForbidden, "viewer", nil)
				return
			}
			if (live && expected != hashBytes(cur.data)) || (!live && expected != "") {
				conflict()
				return
			}
			if r.Method == http.MethodDelete {
				f.seq++
				f.files[rel] = &fakeFile{seq: f.seq, by: "@mia", deleted: true}
				fakeOK(w, WriteResult{Path: rel, Seq: f.seq})
				return
			}
			data, _ := io.ReadAll(r.Body)
			f.putLocked(rel, string(data), "@mia")
			fakeOK(w, WriteResult{Path: rel, SHA256: hashBytes(data), Seq: f.seq})
		default:
			fakeFail(w, http.StatusMethodNotAllowed, "method", nil)
		}
	default:
		fakeFail(w, http.StatusNotFound, "no such route", nil)
	}
}

// deadURL returns the address of a server that no longer listens.
func deadURL() string {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL
	srv.Close()
	return u
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func absent(path string) bool {
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}

// ---------- Pure rules ----------

func TestSharedPathRules(t *testing.T) {
	for rel, want := range map[string]bool{
		"OVERVIEW.md":            true,
		"deliverables/report.md": true,
		"_meta/project.json":     true,
		"_meta/replica.json":     false,
		"_meta/outbox.json":      false,
		"_conflicts/a.md.mia.1":  false,
		".git/config":            false,
		"sources/.DS_Store":      false,
		"":                       false,
	} {
		if got := SharedPath(rel); got != want {
			t.Errorf("SharedPath(%q) = %v, want %v", rel, got, want)
		}
	}
	for rel, want := range map[string]bool{
		"notes.md": true, "todos.json": true, "biz.json": true, "_meta/project.json": true,
		"OVERVIEW.md": false, "AGENTS.md": false, "sources/_links.json": false, "deliverables/notes.md": false,
	} {
		if got := TypedOnlyPath(rel); got != want {
			t.Errorf("TypedOnlyPath(%q) = %v, want %v", rel, got, want)
		}
	}
	for rel, want := range map[string]bool{
		"OVERVIEW.md": true, "AGENTS.md": true, "notes.md": true, "todos.json": true, "biz.json": true,
		"sources/_links.json": true, "wiki/pages/a.txt": true, "deliverables/plan.MD": true,
		"sources/spec.pdf": false, "deliverables/app.zip": false,
	} {
		if got := alwaysHydrated(rel); got != want {
			t.Errorf("alwaysHydrated(%q) = %v, want %v", rel, got, want)
		}
	}
	for i := 0; i < 20; i++ {
		if id := newTeamProjectID(); !TeamProjectID(id) {
			t.Fatalf("newTeamProjectID() = %q is not a Team Project id", id)
		}
	}
	for _, id := range []string{"nova-redesign", "t-", "t-ABCDEFGH23", "t-abcdefgh2", "t-abcdefgh189", "x-abcdefgh23"} {
		if TeamProjectID(id) {
			t.Errorf("TeamProjectID(%q) should be false", id)
		}
	}
}

func TestBizOps(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	var p BizProject
	apply := func(op BizOp, actor string) (string, error) {
		t.Helper()
		return ApplyBizOpTo(&p, op, actor, now)
	}
	a, err := apply(NewBizOp(BizMilestoneAdd, "", "", BizArgs{Title: "Kickoff"}), "Leo")
	if err != nil || a == "" {
		t.Fatalf("milestone.add: %q %v", a, err)
	}
	b, err := apply(NewBizOp(BizMilestoneAdd, "", "", BizArgs{Title: "Review", Owner: "Mia", DueDate: "04-01"}), "Leo")
	if err != nil || b == a {
		t.Fatalf("second milestone: %q %v", b, err)
	}
	byID := func(id string) BizMilestone {
		for _, m := range p.Milestones {
			if m.ID == id {
				return m
			}
		}
		t.Fatalf("milestone %s is missing", id)
		return BizMilestone{}
	}
	if m := byID(a); m.Owner != "Leo" || m.Status != "todo" || m.DueDate != "03-08" {
		t.Fatalf("defaults of an added milestone: %+v", m)
	}
	if m := byID(b); m.Owner != "Mia" || m.DueDate != "04-01" {
		t.Fatalf("explicit fields of an added milestone: %+v", m)
	}

	// Two members cycle different items: both apply.
	if _, err := apply(NewBizOp(BizMilestoneCycle, a, "todo", BizArgs{}), "Leo"); err != nil {
		t.Fatalf("cycle a: %v", err)
	}
	if _, err := apply(NewBizOp(BizMilestoneCycle, b, "todo", BizArgs{}), "Mia"); err != nil {
		t.Fatalf("cycle b: %v", err)
	}
	if byID(a).Status != "in_progress" || byID(b).Status != "in_progress" {
		t.Fatalf("after cycling: %+v", p.Milestones)
	}
	// The second of two cycling the same item from the same status loses.
	_, err = apply(NewBizOp(BizMilestoneCycle, a, "todo", BizArgs{}), "Mia")
	var ce *ConflictError
	if !errors.As(err, &ce) || !errors.Is(err, memory.ErrVersionConflict) || ce.CurrentHash != "in_progress" {
		t.Fatalf("a cycle from a stale status: %v", err)
	}
	if byID(a).Status != "in_progress" {
		t.Fatalf("a refused cycle must change nothing")
	}
	// With no expectation the cycle applies to whatever is current.
	if _, err := apply(NewBizOp(BizMilestoneCycle, a, "", BizArgs{}), "Mia"); err != nil || byID(a).Status != "done" {
		t.Fatalf("unconditional cycle: %v %+v", err, byID(a))
	}

	if _, err := apply(NewBizOp(BizMilestoneAdd, "", "", BizArgs{}), "Leo"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an add without a title: want ErrInvalid, got %v", err)
	}
	if _, err := apply(NewBizOp(BizMilestoneDelete, "ms-nope", "", BizArgs{}), "Leo"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting a missing item: want ErrNotFound, got %v", err)
	}
	if _, err := apply(NewBizOp(BizMilestoneDelete, b, "", BizArgs{}), "Leo"); err != nil || len(p.Milestones) != 1 {
		t.Fatalf("delete: %v %+v", err, p.Milestones)
	}
	if _, err := apply(BizOp{Op: "milestone.explode"}, "Leo"); err == nil {
		t.Fatalf("an unknown operation must be refused")
	}

	// The other panels.
	for _, op := range []BizOp{
		NewBizOp(BizPRAdd, "", "", BizArgs{Title: "Fix login", Branch: "fix/login"}),
		NewBizOp(BizDeliverableAdd, "", "", BizArgs{Title: "Brand guide"}),
		NewBizOp(BizContentAdd, "", "", BizArgs{Title: "Launch post", Channel: "blog"}),
		NewBizOp(BizKPIUpdate, "signups", "", BizArgs{Label: "Signups", Value: "120", Delta: "+12%"}),
	} {
		if _, err := apply(op, "Leo"); err != nil {
			t.Fatalf("%s: %v", op.Op, err)
		}
	}
	if len(p.DevPRs) != 1 || p.DevPRs[0].Author != "Leo" || p.DevPRs[0].Status != "open" || len(p.Deliverables) != 1 {
		t.Fatalf("after adding to every panel: %+v", p)
	}
	// What the server stores parses back to the same data.
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseBiz(raw)
	if err != nil || len(back.Milestones) != 1 || len(back.DevPRs) != 1 {
		t.Fatalf("round trip: %+v %v", back, err)
	}
	if _, err := ParseBiz(BizData("{not json")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("broken business data: want ErrInvalid, got %v", err)
	}
	if empty, err := ParseBiz(nil); err != nil || len(empty.Milestones) != 0 {
		t.Fatalf("empty business data is an empty project: %+v %v", empty, err)
	}
}

func TestTodoOps(t *testing.T) {
	now := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	const pid = "t-abcdefgh23"
	todos, err := ParseTodos(nil)
	if err != nil || len(todos) != 0 {
		t.Fatalf("empty todos.json: %v %v", todos, err)
	}
	add := NewTodoOp(TodoAdd, "", &Todo{Title: "Collect assets", SessionID: "device-thread", ReminderID: "r1"})
	if add.ID == "" || add.Key == "" || add.Todo == nil || add.Todo.ID != add.ID {
		t.Fatalf("an add carries the id the device chose: %+v", add)
	}
	todos, added, err := ApplyTodoOpTo(todos, add, pid, "@mia", now)
	if err != nil || len(todos) != 1 {
		t.Fatalf("add: %v %v", todos, err)
	}
	if added.ID != add.ID || added.CreatedBy != "@mia" || added.ProjectID != pid || !added.Created.Equal(now) {
		t.Fatalf("added todo: %+v", added)
	}
	if added.SessionID != "" || added.ReminderID != "" {
		t.Fatalf("device-local links must not travel: %+v", added)
	}
	// The same add replayed from an outbox creates nothing new.
	again, _, err := ApplyTodoOpTo(todos, add, pid, "@mia", now.Add(time.Hour))
	if err != nil || len(again) != 1 {
		t.Fatalf("a replayed add must not duplicate: %v %v", again, err)
	}
	todos = again

	todos, done, err := ApplyTodoOpTo(todos, NewTodoOp(TodoDone, add.ID, nil), pid, "@leo", now.Add(2*time.Hour))
	if err != nil || !done.Done || done.DoneAt == nil || done.CreatedBy != "@mia" {
		t.Fatalf("done by another member: %+v %v", done, err)
	}
	todos, reopened, err := ApplyTodoOpTo(todos, NewTodoOp(TodoReopen, add.ID, nil), pid, "@leo", now)
	if err != nil || reopened.Done || reopened.DoneAt != nil {
		t.Fatalf("reopen: %+v %v", reopened, err)
	}
	todos, updated, err := ApplyTodoOpTo(todos, NewTodoOp(TodoUpdate, add.ID, &Todo{Title: "Collect all assets", Progress: 50}), pid, "@leo", now)
	if err != nil || updated.Title != "Collect all assets" || updated.Progress != 50 || updated.CreatedBy != "@mia" {
		t.Fatalf("update: %+v %v", updated, err)
	}
	if _, _, err := ApplyTodoOpTo(todos, NewTodoOp(TodoDone, "td-nope", nil), pid, "@leo", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing todo: want ErrNotFound, got %v", err)
	}
	if _, _, err := ApplyTodoOpTo(todos, NewTodoOp(TodoAdd, "", &Todo{Title: "  "}), pid, "@leo", now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an add without a title: want ErrInvalid, got %v", err)
	}
	todos, _, err = ApplyTodoOpTo(todos, NewTodoOp(TodoDelete, add.ID, nil), pid, "@leo", now)
	if err != nil || len(todos) != 0 {
		t.Fatalf("delete: %v %v", todos, err)
	}
}

func TestServerErrorsBecomeProjectErrors(t *testing.T) {
	body := func(data string) []byte {
		return []byte(`{"ok":false,"data":` + data + `,"error":{"code":"x","message":"because"}}`)
	}
	err := serverError(http.StatusConflict, body(`{"path":"OVERVIEW.md","current_hash":"abc","current_by":"@leo","current_at":1767261600}`))
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.Path != "OVERVIEW.md" || ce.CurrentHash != "abc" || ce.CurrentBy != "@leo" || ce.CurrentAt.Unix() != 1767261600 {
		t.Fatalf("409 with detail: %v", err)
	}
	if err := serverError(http.StatusConflict, body("null")); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("409 without detail: %v", err)
	}
	for status, want := range map[int]error{
		http.StatusUnauthorized: ErrUnauthorized,
		http.StatusForbidden:    ErrForbidden,
		http.StatusNotFound:     ErrNotFound,
		http.StatusGone:         ErrGone,
		http.StatusBadRequest:   ErrInvalid,
	} {
		if err := serverError(status, body("null")); !errors.Is(err, want) || !strings.Contains(err.Error(), "because") {
			t.Errorf("status %d: got %v, want %v", status, err, want)
		}
	}
	if err := serverError(http.StatusBadGateway, []byte("<html>")); err == nil || errors.Is(err, ErrOffline) {
		t.Fatalf("an unreadable 502: %v", err)
	}
}

// ---------- The registry with no server ----------

func TestTeamIsInertWithoutServer(t *testing.T) {
	ctx := context.Background()
	mem := memory.Open(t.TempDir())
	team := NewTeam(mem, TeamHooks{})
	if team.Connected() || team.Online() || team.Conn().URL != "" {
		t.Fatalf("a new Team starts disconnected")
	}
	if _, ok := team.All().(*Local); !ok {
		t.Fatalf("with no server every project is served by Local, got %T", team.All())
	}
	if me := team.Me(); me.Handle != "me" {
		t.Fatalf("local identity: %+v", me)
	}
	if err := team.SyncAll(ctx); err != nil {
		t.Fatalf("SyncAll with no server is a no-op: %v", err)
	}
	if _, err := mem.CreateProjectSpace("solo", "Solo", "research", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.UpdateProjectOverview("solo", "# Solo\n\nlocal edit\n", ""); err != nil {
		t.Fatalf("a local write with no server: %v", err)
	}
	for name, err := range map[string]error{
		"Publish": func() error { _, e := team.Publish(ctx, "solo"); return e }(),
		"Join":    func() error { _, e := team.Join(ctx, "t-abcdefgh23"); return e }(),
		"Create":  func() error { _, e := team.CreateShared(ctx, CreateInput{Title: "X"}); return e }(),
	} {
		if !errors.Is(err, ErrOffline) {
			t.Errorf("%s with no server: want ErrOffline, got %v", name, err)
		}
	}
	if _, err := team.Available(ctx); !errors.Is(err, ErrOffline) {
		t.Fatalf("Available with no server: %v", err)
	}
	if len(team.Replicas()) != 0 || len(team.Aliases()) != 0 {
		t.Fatalf("nothing was joined or re-keyed")
	}

	// A replica left on disk by an earlier connection stays readable, and
	// with no server nothing routes its writes anywhere.
	const pid = "t-abcdefgh23"
	dir := filepath.Join(mem.Root(), "projects", pid)
	mustWrite(t, filepath.Join(dir, "_meta", "project.json"), `{"id":"t-abcdefgh23","title":"Cached"}`)
	mustWrite(t, filepath.Join(dir, "_meta", "replica.json"), `{"server_id":"srv","project_id":"t-abcdefgh23","role":"editor","seq":4}`)
	mustWrite(t, filepath.Join(dir, "OVERVIEW.md"), "# Cached\n")
	inf, err := team.All().Info(ctx, pid)
	if err != nil || !inf.Published || inf.MyRole != RoleEditor || inf.EffScope != ScopeShared {
		t.Fatalf("a cached replica: %+v %v", inf, err)
	}
	if _, ok := team.Mutator(pid); ok {
		t.Fatalf("with no server the overlay must step aside")
	}
	team.Disconnect(true)
	if !absent(dir) {
		t.Fatalf("Disconnect(true) removes the replicas")
	}
	if absent(filepath.Join(mem.Root(), "projects", "solo")) {
		t.Fatalf("Disconnect must never touch a local project")
	}
}

// ---------- Publish ----------

func TestPublishRekeysAndAliases(t *testing.T) {
	ctx := context.Background()
	const pid = "t-abcdefgh23"
	fake := newFakeTeamServer(pid, RoleOwner)
	ts := httptest.NewServer(fake)
	defer ts.Close()

	mem := memory.Open(t.TempDir())
	var rekeyed [][2]string
	team := NewTeam(mem, TeamHooks{
		LocalHooks: LocalHooks{Biz: func(string) (BizData, error) {
			return BizData(`{"milestones":[{"id":"ms-1","title":"Kickoff","status":"todo"}]}`), nil
		}},
		Rekeyed: func(oldID, newID string) { rekeyed = append(rekeyed, [2]string{oldID, newID}) },
	})
	team.Connect(ServerConn{URL: ts.URL, Token: "tok", ServerID: "srv-1", ServerName: "Fake", UID: "u-mia", Handle: "mia", DisplayName: "Mia"})

	if _, err := mem.CreateProjectSpace("vault", "Vault", "matter", ""); err != nil {
		t.Fatal(err)
	}
	if err := mem.SetProjectScope("vault", "isolated"); err != nil {
		t.Fatal(err)
	}
	if _, err := team.Publish(ctx, "vault"); !errors.Is(err, ErrVault) {
		t.Fatalf("a vault project: want ErrVault, got %v", err)
	}
	if len(fake.paths()) != 0 {
		t.Fatalf("a refused publish uploads nothing: %v", fake.paths())
	}
	if _, err := team.Publish(ctx, "no-such-project"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing project: want ErrNotFound, got %v", err)
	}

	if _, err := mem.CreateProjectSpace("nova", "Nova", "client-delivery", ""); err != nil {
		t.Fatal(err)
	}
	if err := mem.SetProjectScope("nova", "shared"); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.UpdateProjectOverview("nova", "# Nova\n\nplan\n", ""); err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(mem.Root(), "projects", "nova")
	mustWrite(t, filepath.Join(oldDir, "deliverables", "a b.txt"), "spaces in a name")
	mustWrite(t, filepath.Join(oldDir, "_meta", "mounts.json"), `[]`)
	mustWrite(t, filepath.Join(oldDir, ".scratch", "tmp.txt"), "device only")

	plan, err := team.PlanPublish(ctx, "nova")
	if err != nil || plan.ProjectID != "nova" || plan.ServerName != "Fake" || plan.Files == 0 || plan.Bytes == 0 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	inf, err := team.Publish(ctx, "nova")
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if inf.ID != pid || !inf.Published || inf.MyRole != RoleOwner || inf.Me.Handle != "mia" {
		t.Fatalf("published info: %+v", inf)
	}
	if got, ok := fake.content("OVERVIEW.md"); !ok || !strings.Contains(got, "plan") {
		t.Fatalf("the overview was not uploaded: %q", got)
	}
	if got, _ := fake.content("deliverables/a b.txt"); got != "spaces in a name" {
		t.Fatalf("a path with a space must survive the upload: %q (have %v)", got, fake.paths())
	}
	if got, ok := fake.content("biz.json"); !ok || !strings.Contains(got, "Kickoff") {
		t.Fatalf("the business data travels with the publish: %q", got)
	}
	for _, p := range fake.paths() {
		if strings.HasPrefix(p, "_meta/") || strings.HasPrefix(p, ".scratch/") {
			t.Fatalf("device-local file uploaded: %s", p)
		}
	}

	newDir := filepath.Join(mem.Root(), "projects", pid)
	if !absent(oldDir) || absent(filepath.Join(newDir, "OVERVIEW.md")) {
		t.Fatalf("the directory should have moved to %s", newDir)
	}
	if got := mem.ResolveProjectAlias("nova"); got != pid {
		t.Fatalf("alias: %q", got)
	}
	if team.Aliases()["nova"] != pid {
		t.Fatalf("Aliases(): %v", team.Aliases())
	}
	meta, err := mem.GetProject("nova")
	if err != nil || meta.ID != pid || meta.Origin == nil || meta.Origin.ServerID != "srv-1" || meta.Origin.Role != "owner" {
		t.Fatalf("the old id resolves to the replica: %+v %v", meta, err)
	}
	if len(rekeyed) != 1 || rekeyed[0] != [2]string{"nova", pid} {
		t.Fatalf("Rekeyed hook: %v", rekeyed)
	}
	if left, _ := filepath.Glob(filepath.Join(mem.Root(), ".rekey-*.json")); len(left) != 0 {
		t.Fatalf("journal left behind: %v", left)
	}
	// The business data came back from the server into the replica.
	if got := readText(t, filepath.Join(newDir, "biz.json")); !strings.Contains(got, "Kickoff") {
		t.Fatalf("biz.json in the replica: %q", got)
	}
	// A write under the old id reaches the server.
	if _, err := mem.UpdateProjectOverview("nova", "# Nova\n\nplan v2\n", ""); err != nil {
		t.Fatalf("a write through the alias: %v", err)
	}
	if got, _ := fake.content("OVERVIEW.md"); !strings.Contains(got, "plan v2") {
		t.Fatalf("the server did not get the write: %q", got)
	}
	if _, err := team.Publish(ctx, "nova"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("publishing twice: want ErrInvalid, got %v", err)
	}

	// A crash between the upload and the rename is finished at the next start.
	if _, err := mem.CreateProjectSpace("orbit", "Orbit", "research", ""); err != nil {
		t.Fatal(err)
	}
	const pid2 = "t-zzzzzzzz77"
	j := rekeyJournal{Old: "orbit", New: pid2, ServerID: "srv-1", ServerURL: ts.URL, Role: "owner", At: time.Now()}
	if err := writeJSON(team.journalPath("orbit"), j); err != nil {
		t.Fatal(err)
	}
	team2 := NewTeam(mem, TeamHooks{Rekeyed: func(oldID, newID string) { rekeyed = append(rekeyed, [2]string{oldID, newID}) }})
	team2.Connect(team.Conn())
	if absent(filepath.Join(mem.Root(), "projects", pid2, "OVERVIEW.md")) || !absent(filepath.Join(mem.Root(), "projects", "orbit")) {
		t.Fatalf("the interrupted re-key was not finished")
	}
	if got := mem.ResolveProjectAlias("orbit"); got != pid2 {
		t.Fatalf("alias after the resumed re-key: %q", got)
	}
	if mem.ResolveProjectAlias("nova") != pid {
		t.Fatalf("the earlier alias must survive")
	}
	if len(rekeyed) != 2 || rekeyed[1] != [2]string{"orbit", pid2} {
		t.Fatalf("Rekeyed hook after the resume: %v", rekeyed)
	}
	if !absent(team.journalPath("orbit")) {
		t.Fatalf("the journal should be gone")
	}
	if !team2.isReplica(pid2) || team2.origin(pid2).Role != "owner" {
		t.Fatalf("the resumed project is a replica: %+v", team2.origin(pid2))
	}
}

// ---------- The syncer ----------

func TestReplicaSync(t *testing.T) {
	ctx := context.Background()
	const pid = "t-abcdefgh23"
	fake := newFakeTeamServer(pid, RoleEditor)
	fake.put("_meta/project.json", `{"id":"t-abcdefgh23","title":"Fake Project","kind":"general"}`, "@leo")
	fake.put("OVERVIEW.md", "# Fake\n", "@leo")
	fake.put("wiki/index.md", "# Wiki\n", "@leo")
	fake.put("sources/spec.pdf", "%PDF spec", "@leo")
	fake.put("deliverables/plan.txt", "plan v1\n", "@leo")
	ts := httptest.NewServer(fake)
	defer ts.Close()

	mem := memory.Open(t.TempDir())
	var notices, removed []string
	mounted := false
	team := NewTeam(mem, TeamHooks{
		Mounted: func(string) bool { return mounted },
		Removed: func(id string) { removed = append(removed, id) },
		Notice:  func(_, text string) { notices = append(notices, text) },
	})
	live := ServerConn{URL: ts.URL, Token: "tok", ServerID: "srv-1", ServerName: "Fake", UID: "u-mia", Handle: "mia", DisplayName: "Mia"}
	team.Connect(live)
	dir := filepath.Join(mem.Root(), "projects", pid)
	at := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }
	syncNow := func() {
		t.Helper()
		if err := team.Sync(ctx, pid); err != nil {
			t.Fatalf("Sync: %v", err)
		}
	}

	// ---- Join: default hydration ----
	avail, err := team.Available(ctx)
	if err == nil {
		t.Fatalf("the fake has no list route; Available should fail, got %v", avail)
	}
	inf, err := team.Join(ctx, pid)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if inf.ID != pid || inf.Title != "Fake Project" || !inf.Published || inf.MyRole != RoleEditor || len(inf.Members) != 2 || inf.Stale {
		t.Fatalf("joined info: %+v", inf)
	}
	if readText(t, at("OVERVIEW.md")) != "# Fake\n" || readText(t, at("wiki/index.md")) != "# Wiki\n" {
		t.Fatalf("Markdown and the wiki are always hydrated")
	}
	if !absent(at("sources/spec.pdf")) || !absent(at("deliverables/plan.txt")) {
		t.Fatalf("other files stay manifest rows until they are needed")
	}
	entries, seq, err := team.All().Manifest(ctx, pid, 0)
	if err != nil || seq != 5 || len(entries) != 5 {
		t.Fatalf("the replica's manifest: seq=%d %+v %v", seq, entries, err)
	}
	if got := team.Replicas(); len(got) != 1 || got[0] != pid {
		t.Fatalf("Replicas(): %v", got)
	}
	// A file that is only a row is fetched when it is read.
	data, sum, err := team.All().ReadFile(ctx, pid, "sources/spec.pdf")
	if err != nil || string(data) != "%PDF spec" || sum != hashBytes(data) || absent(at("sources/spec.pdf")) {
		t.Fatalf("read of an unfetched file: %q %v", data, err)
	}
	if _, _, err := team.All().ReadFile(ctx, pid, "sources/nope.pdf"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a file the manifest does not have: want ErrNotFound, got %v", err)
	}
	// A project a local thread mounts holds every file.
	mounted = true
	syncNow()
	if readText(t, at("deliverables/plan.txt")) != "plan v1\n" {
		t.Fatalf("a mounted project is hydrated in full")
	}
	mounted = false

	// ---- Pull ----
	fake.put("OVERVIEW.md", "# Fake v2\n", "@leo")
	team.HandleChanged(ctx, "project", pid, 6)
	if readText(t, at("OVERVIEW.md")) != "# Fake v2\n" {
		t.Fatalf("a changed frame pulls the project")
	}
	if len(notices) != 0 {
		t.Fatalf("a clean pull reports nothing: %v", notices)
	}

	// ---- Push: files written straight into the replica ----
	mustWrite(t, at("deliverables/plan.txt"), "plan v2 (mia)\n")
	mustWrite(t, at("deliverables/new.md"), "# New\n")
	mustWrite(t, at(".cache/tmp"), "device only")
	if err := team.PushLocal(ctx, pid); err != nil {
		t.Fatalf("PushLocal: %v", err)
	}
	if got, _ := fake.content("deliverables/plan.txt"); got != "plan v2 (mia)\n" {
		t.Fatalf("a changed file is pushed: %q", got)
	}
	if got, ok := fake.content("deliverables/new.md"); !ok || got != "# New\n" {
		t.Fatalf("a new file is pushed: %q", got)
	}
	if _, ok := fake.content(".cache/tmp"); ok {
		t.Fatalf("a dot directory is never pushed")
	}
	before := len(fake.paths())
	syncNow()
	syncNow()
	if len(fake.paths()) != before || len(notices) != 0 {
		t.Fatalf("a sync with nothing to do changes nothing: %v %v", fake.paths(), notices)
	}

	// ---- Both sides changed a file: the server wins, the local version is kept ----
	fake.put("deliverables/plan.txt", "plan v3 (leo)\n", "@leo")
	mustWrite(t, at("deliverables/plan.txt"), "plan v3 (mia)\n")
	syncNow()
	if got := readText(t, at("deliverables/plan.txt")); got != "plan v3 (leo)\n" {
		t.Fatalf("the server version should be restored: %q", got)
	}
	kept, _ := filepath.Glob(at("_conflicts/deliverables/plan.txt.mia.*"))
	if len(kept) != 1 || readText(t, kept[0]) != "plan v3 (mia)\n" {
		t.Fatalf("the local version should be under _conflicts/: %v", kept)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "@leo") || !strings.Contains(notices[0], "_conflicts/") {
		t.Fatalf("the conflict is reported with who and where: %v", notices)
	}
	if got, _ := fake.content("deliverables/plan.txt"); got != "plan v3 (leo)\n" {
		t.Fatalf("the server keeps its version: %q", got)
	}
	syncNow()
	for _, p := range fake.paths() {
		if strings.HasPrefix(p, "_conflicts/") {
			t.Fatalf("a conflict copy must never be pushed: %s", p)
		}
	}

	// The same when the change arrives by a pull before the scanner ran.
	fake.put("wiki/index.md", "# Wiki v2\n", "@leo")
	mustWrite(t, at("wiki/index.md"), "local scribble\n")
	team.HandleChanged(ctx, "project", pid, 0)
	if got := readText(t, at("wiki/index.md")); got != "# Wiki v2\n" {
		t.Fatalf("a pull over a dirty file takes the server version: %q", got)
	}
	if kept, _ := filepath.Glob(at("_conflicts/wiki/index.md.mia.*")); len(kept) != 1 {
		t.Fatalf("the dirty file should be kept: %v", kept)
	}
	if len(notices) != 2 {
		t.Fatalf("notices: %v", notices)
	}

	// ---- Deletions travel both ways ----
	if err := os.Remove(at("deliverables/new.md")); err != nil {
		t.Fatal(err)
	}
	syncNow()
	if _, ok := fake.content("deliverables/new.md"); ok {
		t.Fatalf("a local deletion is pushed")
	}
	fake.del("sources/spec.pdf", "@leo")
	syncNow()
	if !absent(at("sources/spec.pdf")) {
		t.Fatalf("a deletion on the server is pulled")
	}

	// ---- Typed writes go to the server first ----
	if _, err := mem.UpdateProjectOverview(pid, "# Fake v3 (mia)\n", ""); err != nil {
		t.Fatalf("overview through the overlay: %v", err)
	}
	if got, _ := fake.content("OVERVIEW.md"); got != "# Fake v3 (mia)\n" {
		t.Fatalf("the server did not get the overview: %q", got)
	}
	// An edit based on a stale replica is a conflict, and changes nothing.
	fake.put("OVERVIEW.md", "# Fake v4 (leo)\n", "@leo")
	_, err = mem.UpdateProjectOverview(pid, "# Fake v4 (mia)\n", "")
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.Path != "OVERVIEW.md" || ce.CurrentBy != "@leo" || ce.CurrentHash != hashBytes([]byte("# Fake v4 (leo)\n")) {
		t.Fatalf("a write on a stale replica: %v", err)
	}
	if got := readText(t, at("OVERVIEW.md")); got != "# Fake v3 (mia)\n" {
		t.Fatalf("a refused write must leave the replica alone: %q", got)
	}
	// The short hash older callers pass is checked against the replica.
	if _, err := mem.UpdateProjectOverview(pid, "x", "0000000000000000"); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("a wrong caller hash: want a conflict, got %v", err)
	}
	syncNow()
	if err := mem.SetProjectScope(pid, "isolated"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a Team Project cannot become a vault: %v", err)
	}

	// ---- Offline: stale reads and an outbox ----
	offline := live
	offline.URL = deadURL()
	team.Connect(offline)
	if err := mem.AppendProjectNote(pid, "ignored", "console", "offline thought"); err != nil {
		t.Fatalf("an offline note is queued: %v", err)
	}
	if team.Outbox(pid) != 1 || team.Online() {
		t.Fatalf("outbox=%d online=%v", team.Outbox(pid), team.Online())
	}
	if got := readText(t, at("notes.md")); !strings.Contains(got, "· @mia · console\noffline thought") {
		t.Fatalf("an offline note reads back from the replica: %q", got)
	}
	if oinf, err := team.All().Info(ctx, pid); err != nil || !oinf.Stale {
		t.Fatalf("offline info is stale: %+v %v", oinf, err)
	}
	if _, err := mem.UpdateProjectOverview(pid, "# offline\n", ""); !errors.Is(err, ErrOffline) {
		t.Fatalf("an offline edit: want ErrOffline, got %v", err)
	}
	if err := team.Sync(ctx, pid); !errors.Is(err, ErrOffline) || team.Outbox(pid) != 1 {
		t.Fatalf("an offline sync keeps the outbox: %v (%d)", err, team.Outbox(pid))
	}
	if err := team.SyncAll(ctx); !errors.Is(err, ErrOffline) {
		t.Fatalf("SyncAll offline: %v", err)
	}
	team.Connect(live)
	syncNow()
	if team.Outbox(pid) != 0 || !team.Online() {
		t.Fatalf("after the reconnect: outbox=%d online=%v", team.Outbox(pid), team.Online())
	}
	serverNotes, _ := fake.content("notes.md")
	if strings.Count(serverNotes, "offline thought") != 1 {
		t.Fatalf("the note should be on the server once: %q", serverNotes)
	}
	if got := readText(t, at("notes.md")); got != serverNotes {
		t.Fatalf("the replica's notes equal the server's after the replay:\n%q\n%q", got, serverNotes)
	}

	// ---- A viewer's replica is read-only ----
	fake.set(func() { fake.role = RoleViewer })
	syncNow()
	if team.origin(pid).Role != "viewer" {
		t.Fatalf("the replica follows a role change: %+v", team.origin(pid))
	}
	if _, err := mem.UpdateProjectOverview(pid, "# viewer edit\n", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a viewer's edit: want ErrForbidden, got %v", err)
	}
	if err := mem.AppendProjectNote(pid, "", "console", "viewer note"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a viewer's note: want ErrForbidden, got %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(at("OVERVIEW.md")); err != nil || fi.Mode().Perm()&0o222 != 0 {
			t.Fatalf("a viewer's files are read-only on disk: %v %v", fi.Mode(), err)
		}
	}
	// Check while pushLocked is still scanning. Checking after syncNow
	// misses a temporary project-wide chmod during viewer conflict repair.
	notice := team.hooks.Notice
	team.hooks.Notice = func(id, text string) {
		if runtime.GOOS != "windows" {
			if fi, err := os.Stat(at("OVERVIEW.md")); err != nil || fi.Mode().Perm()&0o222 != 0 {
				t.Fatalf("viewer overview writable during sync: %v %v", fi, err)
			}
		}
		notice(id, text)
	}
	// A stray file is moved aside and never uploaded.
	mustWrite(t, at("stray.md"), "should not be here\n")
	n := len(notices)
	syncNow()
	if !absent(at("stray.md")) || len(notices) != n+1 {
		t.Fatalf("a stray write into a viewer's replica is moved aside: %v", notices)
	}
	if _, ok := fake.content("stray.md"); ok {
		t.Fatalf("a viewer's stray file must not reach the server")
	}
	if got := readText(t, at("OVERVIEW.md")); got != "# Fake v4 (leo)\n" {
		t.Fatalf("the viewer still reads the current overview: %q", got)
	}

	// ---- Purged on the server: the replica goes ----
	if len(removed) != 0 {
		t.Fatalf("nothing was removed so far: %v", removed)
	}
	fake.set(func() { fake.purged = true })
	syncNow()
	if !absent(dir) || len(removed) != 1 || removed[0] != pid {
		t.Fatalf("a purge removes the replica: %v", removed)
	}
	if err := team.Sync(ctx, pid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("syncing a project that is gone: want ErrNotFound, got %v", err)
	}
	if err := team.Leave(ctx, pid, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("leaving a project that is gone: want ErrNotFound, got %v", err)
	}
}

// Live task progress is announced about every 350ms. On a device that hosts
// the project (no replica of it) such a frame refreshes the mounted task
// session only, never the room, work and loops of the whole project.
func TestSessionFrameOnHostRefreshesSessionOnly(t *testing.T) {
	const pid = "t-abcdefgh23"
	var sessions, changes []string
	team := NewTeam(memory.Open(t.TempDir()), TeamHooks{
		SessionChanged: func(id string) { sessions = append(sessions, id) },
		Changed:        func(id string) { changes = append(changes, id) },
	})
	if team.isReplica(pid) {
		t.Fatal("the project must not be a replica here")
	}
	ctx := context.Background()
	for seq := range uint64(3) {
		team.HandleChangedForHost(ctx, "srv-host", ChangeKindSession, pid, seq)
	}
	if len(sessions) != 3 || sessions[0] != pid || len(changes) != 0 {
		t.Fatalf("session frames: SessionChanged=%v Changed=%v", sessions, changes)
	}
	// Every other kind still invalidates the project as before.
	for _, kind := range []string{ChangeKindChat, ChangeKindTaskRuns, ChangeKindSessionAssignment, "project"} {
		team.HandleChangedForHost(ctx, "srv-host", kind, pid, 9)
	}
	if len(sessions) != 3 || len(changes) != 4 {
		t.Fatalf("other frames: SessionChanged=%v Changed=%v", sessions, changes)
	}
	// Hooks are optional.
	NewTeam(memory.Open(t.TempDir()), TeamHooks{}).HandleChangedForHost(ctx, "srv-host", ChangeKindSession, pid, 1)
}
