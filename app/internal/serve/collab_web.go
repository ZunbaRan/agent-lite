package serve

import (
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agentlite/internal/control"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// The web guest portal: /collab/<project id>?token=<link token>.
//
// Somebody without the app and without an account opens a link in a browser
// and is in one Team Project: its overview and files, its todos and claim
// board, and its co-creation room with the task runs. Nothing is installed
// and nothing but this server is contacted.
//
// The link's token is a credential of its own. The project's owner makes it
// (POST /v2/projects/{id}/web-share), it is good for that one project, as a
// viewer or an editor, until it expires or is replaced; the server keeps only
// its hash. It opens the routes below and nothing else: it is not a bearer
// token, /v2 does not accept it, and no member's token ever reaches the
// browser.
//
//	GET  /collab/{id}                 the portal (static: it holds no data)
//	GET  /collab/assets/collab.{css,js}
//	GET  /collab/{id}/api/state       project, role, overview, files, todos, board, runs
//	GET  /collab/{id}/api/chat        room messages (?after, ?wait for a long poll)
//	POST /collab/{id}/api/chat        write to the room (editor)
//	GET  /collab/{id}/api/todos       todos
//	POST /collab/{id}/api/todos       add a todo, tick one off, reopen one (editor)
//	GET  /collab/{id}/api/file?path=  one file of the shared tree
//
// The portal is served over plain HTTP on the LAN, on the port native
// clients use with pinned TLS: a browser cannot pin a self-signed
// certificate, and a warning page teaches nothing good. What travels in the
// clear is therefore limited to what the link itself grants.

//go:embed web/collab.html web/collab.css web/collab.js
var collabFS embed.FS

var collabAssets = map[string]struct{ file, contentType string }{
	"collab.css": {"web/collab.css", "text/css; charset=utf-8"},
	"collab.js":  {"web/collab.js", "text/javascript; charset=utf-8"},
}

const (
	webShareTokenPrefix = "ws_"
	collabTokenHeader   = "X-Collab-Token"

	collabBadTokensPerMinute = 20  // per address, before it is told to wait
	collabWritesPerMinute    = 40  // per address
	collabMaxWaiters         = 128 // long polls held at once
	collabMaxWait            = 25 * time.Second
	collabTextMax            = 1 << 20   // a file shown in the page
	collabOverviewMax        = 256 << 10 // the overview in the state answer
)

// ---------- Limits and long polls ----------

// guestGate holds what the portal needs between requests: who guessed tokens
// or wrote too fast, and who waits for a project to change. Its zero value
// is ready.
type guestGate struct {
	mu      sync.Mutex
	hits    map[string][]time.Time // "kind|address" → recent events
	bells   map[string]chan struct{}
	waiting int
}

// count records one event for key and reports whether the key stayed within
// limit events a minute.
func (g *guestGate) count(key string, limit int, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.hits == nil || len(g.hits) > 8192 {
		g.hits = map[string][]time.Time{}
	}
	recent := g.hits[key][:0]
	for _, at := range g.hits[key] {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	if len(recent) >= limit {
		g.hits[key] = recent
		return false
	}
	g.hits[key] = append(recent, now)
	return true
}

// over reports whether key already used up limit events a minute, without
// recording one.
func (g *guestGate) over(key string, limit int, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, at := range g.hits[key] {
		if now.Sub(at) < time.Minute {
			n++
		}
	}
	return n >= limit
}

// bell returns a channel that is closed at the project's next change.
func (g *guestGate) bell(pid string) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bells == nil {
		g.bells = map[string]chan struct{}{}
	}
	ch := g.bells[pid]
	if ch == nil {
		ch = make(chan struct{})
		g.bells[pid] = ch
	}
	return ch
}

// ring wakes everybody who waits for the project.
func (g *guestGate) ring(pid string) {
	g.mu.Lock()
	ch := g.bells[pid]
	delete(g.bells, pid)
	g.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// enter takes one of the long-poll places; leave gives it back.
func (g *guestGate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waiting >= collabMaxWaiters {
		return false
	}
	g.waiting++
	return true
}

func (g *guestGate) leave() {
	g.mu.Lock()
	g.waiting--
	g.mu.Unlock()
}

// ---------- The share ----------

type webShare struct {
	projectID string
	hash      []byte
	role      project.Role
	createdAt time.Time
	expiresAt time.Time
}

func (s *Server) loadWebShare(pid string) (webShare, bool) {
	sh := webShare{projectID: pid}
	var role string
	var created, expires int64
	err := s.db.QueryRow(`SELECT token_hash, role, created_at, expires_at FROM project_web_shares WHERE project_id = ?`, pid).
		Scan(&sh.hash, &role, &created, &expires)
	if err != nil {
		return webShare{}, false
	}
	sh.role = project.RoleViewer
	if role == string(project.RoleEditor) {
		sh.role = project.RoleEditor
	}
	sh.createdAt, sh.expiresAt = time.Unix(created, 0).UTC(), time.Unix(expires, 0).UTC()
	return sh, true
}

// ownedProject checks that a owns the project and returns its ID.
func (s *Server) ownedProject(a project.Actor, pid string) (string, project.Info, error) {
	slug := memory.SanitizeSlug(pid)
	info, err := s.shared.Info(a, slug)
	if err != nil {
		return "", project.Info{}, err
	}
	if !info.MyRole.CanManage() {
		return "", project.Info{}, fmt.Errorf("%w: only an owner of %s can share it on the web", project.ErrForbidden, slug)
	}
	return slug, info, nil
}

// guestBase returns the address a guest's browser reaches this server at,
// as seen from the request that asks for a link: the address the owner used,
// unless that is this very machine, in which case it is the first LAN
// address. It is http:// unless a proxy in front said otherwise: the server's
// own certificate is one a browser does not know.
func (s *Server) guestBase(r *http.Request) string {
	if r != nil {
		host := strings.TrimSpace(r.Host)
		name := host
		if h, _, err := splitHostPort(host); err == nil {
			name = h
		}
		if host != "" && !loopbackHost(name) && !strings.EqualFold(name, "localhost") {
			scheme := "http"
			if strings.EqualFold(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]), "https") {
				scheme = "https"
			}
			return scheme + "://" + host
		}
	}
	if lan := s.LANURLs(); len(lan) > 0 {
		return lan[0]
	}
	return s.LocalURL()
}

// splitHostPort is net.SplitHostPort for a Host header, which may have no
// port.
func splitHostPort(hostport string) (host, port string, err error) {
	if i := strings.LastIndex(hostport, ":"); i >= 0 && !strings.HasSuffix(hostport, "]") {
		return strings.Trim(hostport[:i], "[]"), hostport[i+1:], nil
	}
	return strings.Trim(hostport, "[]"), "", nil
}

// createWebShare makes the project's guest link, replacing the one it had.
func (s *Server) createWebShare(a project.Actor, pid string, req project.WebShareRequest, r *http.Request) (project.WebShareInfo, error) {
	slug, info, err := s.ownedProject(a, pid)
	if err != nil {
		return project.WebShareInfo{}, err
	}
	if info.Archived {
		return project.WebShareInfo{}, control.ErrInvalidArg(slug + " is archived")
	}
	role := project.RoleViewer
	switch strings.ToLower(strings.TrimSpace(req.Role)) {
	case "", string(project.RoleViewer):
	case string(project.RoleEditor):
		role = project.RoleEditor
	default:
		return project.WebShareInfo{}, control.ErrInvalidArg("a web share is for a viewer or an editor")
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	switch {
	case req.TTLSeconds < 0:
		return project.WebShareInfo{}, control.ErrInvalidArg("ttl_seconds cannot be negative")
	case req.TTLSeconds == 0:
		ttl = project.WebShareDefaultTTL
	case req.TTLSeconds > int64(project.WebShareMaxTTL/time.Second):
		ttl = project.WebShareMaxTTL
	case ttl < time.Minute:
		ttl = time.Minute
	}
	secret, err := newToken()
	if err != nil {
		return project.WebShareInfo{}, control.ErrInternal(err.Error())
	}
	token := webShareTokenPrefix + secret
	now := s.now()
	expires := now.Add(ttl).UTC().Truncate(time.Second)
	if _, err := s.db.Exec(`INSERT INTO project_web_shares (project_id, token_hash, role, created_by, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET token_hash = excluded.token_hash, role = excluded.role, created_by = excluded.created_by,
			created_at = excluded.created_at, expires_at = excluded.expires_at`,
		slug, hashSecret(token), string(role), a.UID, now.Unix(), expires.Unix()); err != nil {
		return project.WebShareInfo{}, control.ErrInternal(err.Error())
	}
	_, _ = s.db.Exec(`INSERT INTO audit (at, uid, action, target, detail) VALUES (?, ?, 'project.web_share', ?, ?)`,
		now.Unix(), a.UID, slug, string(role)+" until "+expires.Format(time.RFC3339))
	s.guests.ring(slug) // whoever waits on the old link asks again, and is refused

	out := project.WebShareInfo{
		Enabled: true, ProjectID: slug, Role: string(role), Token: token,
		Path: "/collab/" + slug + "?token=" + url.QueryEscape(token), ExpiresAt: expires,
	}
	for _, base := range s.LANURLs() {
		out.LANURLs = append(out.LANURLs, base+out.Path)
	}
	if base := s.guestBase(r); base != "" {
		out.URL = base + out.Path
	}
	return out, nil
}

// webShareStatus describes the project's guest link without its token.
func (s *Server) webShareStatus(a project.Actor, pid string) (project.WebShareInfo, error) {
	slug, _, err := s.ownedProject(a, pid)
	if err != nil {
		return project.WebShareInfo{}, err
	}
	out := project.WebShareInfo{ProjectID: slug}
	if sh, ok := s.loadWebShare(slug); ok && s.now().Before(sh.expiresAt) {
		out.Enabled, out.Role, out.ExpiresAt = true, string(sh.role), sh.expiresAt
	}
	return out, nil
}

// revokeWebShare ends the project's guest link.
func (s *Server) revokeWebShare(a project.Actor, pid string) error {
	slug, _, err := s.ownedProject(a, pid)
	if err != nil {
		// A project that moved or was purged has no link any more; its
		// owner asking to end it gets what they asked for.
		if errors.Is(err, project.ErrGone) {
			s.dropWebShare(memory.SanitizeSlug(pid))
			return nil
		}
		return err
	}
	s.dropWebShare(slug)
	_, _ = s.db.Exec(`INSERT INTO audit (at, uid, action, target, detail) VALUES (?, ?, 'project.web_share_revoke', ?, '')`,
		s.now().Unix(), a.UID, slug)
	return nil
}

// dropWebShare deletes the project's guest link, whoever asks.
func (s *Server) dropWebShare(slug string) {
	_, _ = s.db.Exec(`DELETE FROM project_web_shares WHERE project_id = ?`, slug)
	s.guests.ring(slug)
}

// errGuestLink is the one answer to every link that does not open the
// project: wrong, expired, replaced, or for a project that is not here. It
// does not say which.
func errGuestLink() *control.APIError {
	return control.ErrForbidden("this link is not valid any more; ask the project's owner for a new one")
}

func tooManyRequests(msg string) *control.APIError {
	return &control.APIError{Status: http.StatusTooManyRequests, Code: control.CodeInvalidArg, Message: msg}
}

// webGuest authenticates a portal request by the link's token and returns
// who the guest is in the project.
func (s *Server) webGuest(r *http.Request, slug, name string) (project.Actor, webShare, error) {
	now := s.now()
	failKey := "bad|" + clientKey(r)
	if s.guests.over(failKey, collabBadTokensPerMinute, now) {
		return project.Actor{}, webShare{}, tooManyRequests("too many attempts; wait a minute")
	}
	token := strings.TrimSpace(r.Header.Get(collabTokenHeader))
	if token == "" {
		token = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	sh, ok := s.loadWebShare(slug)
	// Compare even when there is no share, so that the answer takes as long.
	want := sh.hash
	if !ok {
		want = hashSecret("")
	}
	match := subtle.ConstantTimeCompare(hashSecret(token), want) == 1
	if !ok || !match || token == "" || !now.Before(sh.expiresAt) || !s.projectAllowed(slug) {
		s.guests.count(failKey, collabBadTokensPerMinute, now)
		return project.Actor{}, webShare{}, errGuestLink()
	}
	return project.WebGuestActor(slug, name, sh.role), sh, nil
}

// ---------- HTTP ----------

func collabHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer") // the link's token is in the address
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
}

// handleCollabWeb serves /collab and everything below it.
func (s *Server) handleCollabWeb(w http.ResponseWriter, r *http.Request) {
	collabHeaders(w)
	notFound := func() { writeError(w, control.ErrNotFound("unknown endpoint: "+r.Method+" "+r.URL.Path)) }
	if s.shared == nil {
		notFound()
		return
	}
	segs := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/collab"), "/"), "/")
	if segs[0] == "assets" {
		entry, ok := collabAssets[strings.Join(segs[1:], "/")]
		if !ok {
			notFound()
			return
		}
		s.serveCollabFile(w, r, entry.file, entry.contentType, "no-cache")
		return
	}
	slug := memory.SanitizeSlug(segs[0])
	if slug != segs[0] || !project.TeamProjectID(slug) {
		notFound()
		return
	}
	switch {
	case len(segs) == 1:
		// The page is the same for every project and every link. It learns
		// what it may show from the API, with the token of its address.
		s.serveCollabFile(w, r, "web/collab.html", "text/html; charset=utf-8", "no-store")
	case len(segs) == 3 && segs[1] == "api":
		s.handleCollabAPI(w, r, slug, segs[2])
	default:
		notFound()
	}
}

func (s *Server) serveCollabFile(w http.ResponseWriter, r *http.Request, file, contentType, cache string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, methodNotAllowed(r.Method))
		return
	}
	body, err := collabFS.ReadFile(file)
	if err != nil {
		writeError(w, control.ErrInternal(err.Error()))
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cache)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}

// collabFile is a file of the project as the portal lists it.
type collabFile struct {
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	Type      string    `json:"type,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// collabMember is a member as a guest sees one: no user ID.
type collabMember struct {
	Handle      string `json:"handle"`
	DisplayName string `json:"display_name,omitempty"`
	Role        string `json:"role"`
	Online      bool   `json:"online,omitempty"`
}

// collabState is the body of GET /collab/{id}/api/state.
type collabState struct {
	ProjectID   string             `json:"project_id"`
	Title       string             `json:"title"`
	Kind        string             `json:"kind,omitempty"`
	Description string             `json:"description,omitempty"`
	ServerName  string             `json:"server_name,omitempty"`
	Role        string             `json:"role"`
	CanEdit     bool               `json:"can_edit"`
	ExpiresAt   time.Time          `json:"expires_at"`
	Overview    string             `json:"overview,omitempty"`
	Files       []collabFile       `json:"files"`
	Todos       []project.Todo     `json:"todos"`
	WorkItems   []project.WorkItem `json:"work_items"`
	TaskRuns    []project.TaskRun  `json:"task_runs"`
	Members     []collabMember     `json:"members"`
	RunsAt      int64              `json:"runs_at"` // the newest task run change, for the chat poll
}

// collabChat is the body of GET /collab/{id}/api/chat. TaskRuns is present
// only when a run changed after the "runs" the page sent.
type collabChat struct {
	Messages []project.RoomMessage `json:"messages"`
	TaskRuns []project.TaskRun     `json:"task_runs,omitempty"`
	RunsAt   int64                 `json:"runs_at"`
}

// collabVisible reports whether a guest may see a file of the shared tree.
// What is kept back is the project's bookkeeping and what members said to
// their own agents: shared conversation snapshots, pending proposals, module
// data and the business slots.
func collabVisible(rel string) bool {
	if !project.SharedPath(rel) {
		return false
	}
	first, _, _ := strings.Cut(rel, "/")
	switch first {
	case "_meta", "snapshots", "proposals", "modules_data", "biz.json", "todos.json":
		return false
	}
	return true
}

func runsAt(runs []project.TaskRun) int64 {
	var at int64
	for _, run := range runs {
		at = max(at, run.UpdatedAt.UnixMilli())
	}
	return at
}

func (s *Server) handleCollabAPI(w http.ResponseWriter, r *http.Request, slug, what string) {
	w.Header().Set("Cache-Control", "no-store")
	guest, share, err := s.webGuest(r, slug, "")
	if err != nil {
		writeError(w, err)
		return
	}
	canEdit := share.role.CanEdit()
	// write gates the mutations: a viewer's link, and a guest that writes
	// too fast, are refused before anything is read.
	write := func() bool {
		if !canEdit {
			writeError(w, control.ErrForbidden("this link is read-only"))
			return false
		}
		if !s.guests.count("post|"+clientKey(r), collabWritesPerMinute, s.now()) {
			writeError(w, tooManyRequests("slow down a little"))
			return false
		}
		return true
	}
	reply := func(data any, err error) {
		if err != nil {
			writeProjectError(w, err)
			return
		}
		writeOK(w, data)
	}
	q := r.URL.Query()

	switch {
	case what == "state" && r.Method == http.MethodGet:
		reply(s.collabState(guest, share))

	case what == "chat" && r.Method == http.MethodGet:
		after, limit, err := roomPage(q)
		if err != nil {
			writeError(w, err)
			return
		}
		seen, _ := strconv.ParseInt(q.Get("runs"), 10, 64)
		wait, _ := strconv.Atoi(q.Get("wait"))
		reply(s.collabChat(r, guest, slug, after, limit, seen, min(time.Duration(max(wait, 0))*time.Second, collabMaxWait)))

	case what == "chat" && r.Method == http.MethodPost:
		var req struct {
			Body    string `json:"body"`
			Name    string `json:"name"`
			ReplyTo string `json:"reply_to"`
		}
		if !write() { // before the body is looked at: a viewer's link is 403 whatever it sends
			return
		}
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		// A guest chooses a name and nothing else: not the room's other
		// fields, not who it writes as.
		named := project.WebGuestActor(slug, req.Name, share.role)
		reply(s.shared.PostRoomMessage(named, slug, project.RoomMessageInput{RoomID: project.DefaultRoomID, Body: req.Body, ReplyTo: req.ReplyTo}))

	case what == "todos" && r.Method == http.MethodGet:
		list, err := s.shared.Todos(guest, slug)
		if list == nil {
			list = []project.Todo{}
		}
		reply(map[string]any{"todos": list}, err)

	case what == "todos" && r.Method == http.MethodPost:
		var req struct {
			Op    string `json:"op"` // "add" | "done" | "reopen"
			ID    string `json:"id"`
			Title string `json:"title"`
			Key   string `json:"key"`
			Name  string `json:"name"`
		}
		if !write() { // before the body is looked at: a viewer's link is 403 whatever it sends
			return
		}
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		var op project.TodoOp
		switch strings.ToLower(strings.TrimSpace(req.Op)) {
		case project.TodoAdd:
			title := strings.TrimSpace(req.Title)
			if title == "" || len(title) > 300 {
				writeError(w, control.ErrInvalidArg("a todo needs a title of at most 300 bytes"))
				return
			}
			op = project.NewTodoOp(project.TodoAdd, "", &project.Todo{Title: title})
		case project.TodoDone:
			op = project.NewTodoOp(project.TodoDone, strings.TrimSpace(req.ID), nil)
		case project.TodoReopen:
			op = project.NewTodoOp(project.TodoReopen, strings.TrimSpace(req.ID), nil)
		default:
			writeError(w, control.ErrInvalidArg("a guest can add a todo, tick one off or reopen one"))
			return
		}
		if key := strings.TrimSpace(req.Key); key != "" && len(key) <= 80 {
			op.Key = "web-" + key
		}
		reply(s.shared.ApplyTodoOp(project.WebGuestActor(slug, req.Name, share.role), slug, op))

	case what == "file" && r.Method == http.MethodGet:
		s.collabFile(w, r, guest, slug, q.Get("path"), q.Get("download") == "1")

	case what == "state" || what == "chat" || what == "todos" || what == "file":
		writeError(w, methodNotAllowed(r.Method))
	default:
		writeError(w, control.ErrNotFound("unknown endpoint: "+r.Method+" "+r.URL.Path))
	}
}

// collabState gathers what the portal shows when it opens.
func (s *Server) collabState(guest project.Actor, share webShare) (collabState, error) {
	slug := share.projectID
	info, err := s.shared.Info(guest, slug)
	if err != nil {
		return collabState{}, err
	}
	st := collabState{
		ProjectID: slug, Title: info.Title, Kind: info.Kind, Description: info.Description, ServerName: s.meta.Name,
		Role: string(share.role), CanEdit: share.role.CanEdit(), ExpiresAt: share.expiresAt,
		Files: []collabFile{}, Todos: []project.Todo{}, WorkItems: []project.WorkItem{}, TaskRuns: []project.TaskRun{}, Members: []collabMember{},
	}
	for _, m := range info.Members {
		st.Members = append(st.Members, collabMember{Handle: m.Handle, DisplayName: m.DisplayName, Role: string(m.Role), Online: m.Online})
	}
	man, err := s.shared.Manifest(guest, slug, 0)
	if err != nil {
		return collabState{}, err
	}
	hasOverview := false
	for _, e := range man.Entries {
		if e.Deleted || !collabVisible(e.Path) {
			continue
		}
		hasOverview = hasOverview || e.Path == "OVERVIEW.md"
		st.Files = append(st.Files, collabFile{Path: e.Path, Size: e.Size, Type: e.Type, Summary: e.Summary, UpdatedBy: e.UpdatedBy, UpdatedAt: e.UpdatedAt})
	}
	sort.Slice(st.Files, func(i, j int) bool { return st.Files[i].Path < st.Files[j].Path })
	if hasOverview {
		if data, _, err := s.shared.ReadFile(guest, slug, "OVERVIEW.md"); err == nil {
			st.Overview = clipUTF8(data, collabOverviewMax)
		}
	}
	if todos, err := s.shared.Todos(guest, slug); err == nil && todos != nil {
		st.Todos = todos
	}
	if items, err := s.shared.ListWorkItems(guest, slug); err == nil && items != nil {
		st.WorkItems = items
	}
	if runs, err := s.shared.TaskRuns(guest, slug); err == nil && runs != nil {
		st.TaskRuns = runs
		st.RunsAt = runsAt(runs)
	}
	return st, nil
}

// collabChat answers the room poll: the messages after `after` and, when a
// task run changed since seenRuns, the runs. With wait set and nothing new
// it holds the request until the project changes or the wait is over.
func (s *Server) collabChat(r *http.Request, guest project.Actor, slug string, after int64, limit int, seenRuns int64, wait time.Duration) (collabChat, error) {
	read := func() (collabChat, bool, error) {
		msgs, err := s.shared.RoomMessages(guest, slug, project.DefaultRoomID, after, limit)
		if err != nil {
			return collabChat{}, false, err
		}
		runs, err := s.shared.TaskRuns(guest, slug)
		if err != nil {
			return collabChat{}, false, err
		}
		if msgs == nil {
			msgs = []project.RoomMessage{}
		}
		out := collabChat{Messages: msgs, RunsAt: runsAt(runs)}
		// A page that has nothing yet (after 0) always gets an answer.
		fresh := len(msgs) > 0 || after == 0
		if out.RunsAt > seenRuns {
			out.TaskRuns, fresh = runs, true
		}
		return out, fresh, nil
	}
	bell := s.guests.bell(slug) // before reading: a change in between still rings
	out, fresh, err := read()
	if err != nil || fresh || wait <= 0 || !s.guests.enter() {
		return out, err
	}
	timer := time.NewTimer(wait)
	select {
	case <-bell:
	case <-timer.C:
	case <-r.Context().Done():
	case <-s.stopCh:
	}
	timer.Stop()
	s.guests.leave()
	out, _, err = read()
	return out, err
}

// clipUTF8 returns at most limit bytes of data as text, cut at a character.
func clipUTF8(data []byte, limit int) string {
	if len(data) > limit {
		data = data[:limit]
		for len(data) > 0 && !utf8.Valid(data) && len(data) > limit-utf8.UTFMax {
			data = data[:len(data)-1]
		}
	}
	return strings.ToValidUTF8(string(data), "\uFFFD")
}

// collabFile serves one file of the shared tree: as text inside an envelope
// for the page's viewer, or as a download. A download is never shown by the
// browser as a page of this origin.
func (s *Server) collabFile(w http.ResponseWriter, r *http.Request, guest project.Actor, slug, rel string, download bool) {
	// The path is checked in the form it is read in: "a/../snapshots/x"
	// names a file a guest does not get.
	rel = strings.TrimPrefix(strings.TrimSpace(rel), "/")
	if rel == "" || strings.Contains(rel, "\\") || path.Clean("/"+rel) != "/"+rel || !collabVisible(rel) {
		writeError(w, control.ErrNotFound("no such file"))
		return
	}
	data, sum, err := s.shared.ReadFile(guest, slug, rel)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	if download {
		name := rel[strings.LastIndex(rel, "/")+1:]
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("ETag", `"`+sum+`"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	out := map[string]any{"path": rel, "size": len(data), "sha256": sum}
	probe := data
	if len(probe) > collabTextMax {
		probe = probe[:collabTextMax]
	}
	if isText(probe) {
		out["text"] = clipUTF8(data, collabTextMax)
		out["truncated"] = len(data) > collabTextMax
	} else {
		out["binary"] = true
	}
	writeOK(w, out)
}

// isText reports whether data reads as text: valid UTF-8 (a cut at the end
// aside) with no NUL in it.
func isText(data []byte) bool {
	for _, b := range data {
		if b == 0 {
			return false
		}
	}
	for cut := 0; cut < utf8.UTFMax && cut <= len(data); cut++ {
		if utf8.Valid(data[:len(data)-cut]) {
			return true
		}
	}
	return false
}
