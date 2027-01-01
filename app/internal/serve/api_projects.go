package serve

import (
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"agentlite/internal/control"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// The /v2/projects/* routes: Team Projects for the signed-in member. The
// handlers translate HTTP to project.Shared, which owns the role matrix, the
// hash checks and the change feed; nothing is decided here.

const (
	maxProjectFileBytes   = 64 << 20  // one file of a project
	maxProjectImportBytes = 512 << 20 // one published project
	// A migration bundle is JSON: the files of a project in base64, which
	// takes a third more than the files.
	maxMigrationBytes = maxProjectImportBytes/3*4 + 64<<20
)

// ConflictDetail is the "data" of a 409 version_conflict answer.
type ConflictDetail struct {
	Path        string `json:"path"`
	CurrentHash string `json:"current_hash"`
	CurrentBy   string `json:"current_by,omitempty"`
	CurrentAt   int64  `json:"current_at,omitempty"`
}

func actorOf(id identity) project.Actor {
	return project.Actor{DeviceID: id.DeviceID, UID: id.UID, Handle: id.Handle, DisplayName: id.DisplayName}
}

// writeProjectError maps the errors of package project to the wire.
func writeProjectError(w http.ResponseWriter, err error) {
	var ce *project.ConflictError
	if errors.As(err, &ce) && ce != nil {
		detail := ConflictDetail{Path: ce.Path, CurrentHash: ce.CurrentHash, CurrentBy: ce.CurrentBy}
		if !ce.CurrentAt.IsZero() {
			detail.CurrentAt = ce.CurrentAt.Unix()
		}
		raw, _ := json.Marshal(detail)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(control.Envelope{
			OK: false, Transport: control.TransportServer, Data: raw,
			Error: &control.APIError{Status: http.StatusConflict, Code: control.CodeVersionConflict, Message: ce.Error()},
		})
		return
	}
	var moved *project.MovedError
	if errors.As(err, &moved) && moved != nil {
		writeMoved(w, moved)
		return
	}
	writeError(w, projectAPIError(err))
}

// writeMoved answers 410 for a project that moved to another server. Where
// it went is in the envelope's data and in the error's details, both as
// {"moved_to": redirect}.
func writeMoved(w http.ResponseWriter, moved *project.MovedError) {
	detail := project.MovedDetail{MovedTo: moved.Redirect}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusGone)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":        false,
		"transport": control.TransportServer,
		"data":      detail,
		"error": map[string]any{
			"code":    control.CodeGone,
			"message": moved.Error(),
			"details": detail,
		},
	})
}

func projectAPIError(err error) error {
	var ae *control.APIError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae):
		return err
	case errors.Is(err, project.ErrGone):
		return control.ErrGone(err.Error())
	case errors.Is(err, project.ErrForbidden):
		return control.ErrForbidden(err.Error())
	case errors.Is(err, project.ErrNotFound):
		return control.ErrNotFound(err.Error())
	case errors.Is(err, project.ErrVault):
		return control.ErrForbidden(err.Error())
	case errors.Is(err, project.ErrInvalid):
		return control.ErrInvalidArg(err.Error())
	case errors.Is(err, memory.ErrVersionConflict):
		return &control.APIError{Status: http.StatusConflict, Code: control.CodeVersionConflict, Message: err.Error()}
	}
	return control.ErrInternal(err.Error())
}

// expectedHash reads the hash a write is conditional on: If-Match, or the
// "expected" query parameter. `If-None-Match: *` and an absent value both
// mean "the file must not exist yet".
func expectedHash(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("If-Match")); v != "" {
		return strings.Trim(strings.TrimPrefix(v, "W/"), `"`)
	}
	return strings.TrimSpace(r.URL.Query().Get("expected"))
}

func readLimited(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, control.ErrInvalidArg("read body: " + err.Error())
	}
	if int64(len(b)) > limit {
		return nil, &control.APIError{Status: http.StatusRequestEntityTooLarge, Code: control.CodeInvalidArg, Message: "the file is too large"}
	}
	return b, nil
}

// mayPublish reports whether id may create or import a project. On a server
// limited to some projects only an admin may: what an admin publishes joins
// the list, and anything else would be a project nobody could open.
func (s *Server) mayPublish(id identity) bool {
	return id.admin() || !s.projectsLimited()
}

func errPublishLimited() *control.APIError {
	return control.ErrForbidden("this host shares only the projects its owner chose; ask them to publish yours")
}

// handleWorkLog serves the claim board and the memory log of a Team Project
// to its members, straight from project.Shared:
//
//	GET  /v2/projects/{id}/claims                  the board
//	PUT  /v2/projects/{id}/claims                  create or change an item
//	POST /v2/projects/{id}/claims                  claim an item (a held one answers 200 with conflict set)
//	POST /v2/projects/{id}/claims/{item}/release   end a claim
//	GET  /v2/projects/{id}/memory?after=<seq>      the entries and the compaction
//	POST /v2/projects/{id}/memory                  append an entry
//	POST /v2/projects/{id}/memory/compact          replace entries with a summary
//
// The bodies and answers are those of the same routes under /v1/projects,
// which go through a personal workspace on the server; these need none, so a
// LAN host has them too.
func (s *Server) handleWorkLog(w http.ResponseWriter, r *http.Request, a project.Actor, pid, sub string, tail []string) {
	reply := func(data any, err error) {
		if err != nil {
			writeProjectError(w, err)
			return
		}
		writeOK(w, data)
	}
	m := r.Method
	route := sub
	switch {
	case len(tail) == 0:
	case sub == "claims" && len(tail) == 2 && tail[1] == "release":
		route = "release"
	case sub == "memory" && len(tail) == 1 && tail[0] == "compact":
		route = "compact"
	default:
		writeError(w, control.ErrNotFound("no such route: "+r.URL.Path))
		return
	}
	switch {
	case route == "claims" && m == http.MethodGet:
		items, err := s.shared.ListWorkItems(a, pid)
		if items == nil {
			items = []project.WorkItem{}
		}
		reply(project.WorkItemsResponse{Items: items}, err)
	case route == "claims" && m == http.MethodPut:
		var req project.WorkItemInput
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		reply(s.shared.UpsertWorkItem(a, pid, req))
	case route == "claims" && m == http.MethodPost:
		var req project.WorkClaimRequest
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		reply(s.shared.ClaimOrCreateWorkItem(a, pid, req.WorkItemInput, req.ThreadID, req.Lease()))
	case route == "release" && m == http.MethodPost:
		var req project.WorkReleaseRequest
		if err := decodeBody(r, &req, true); err != nil {
			writeError(w, err)
			return
		}
		reply(s.shared.ReleaseWorkItem(a, pid, tail[0], req.ThreadID, req.NextStatus))
	case route == "memory" && m == http.MethodGet:
		var after uint64
		if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
			n, err := strconv.ParseUint(raw, 10, 63)
			if err != nil {
				writeError(w, control.ErrInvalidArg("after must be a sequence number"))
				return
			}
			after = n
		}
		entries, compaction, err := s.shared.ListMemoryEntries(a, pid, after)
		if entries == nil {
			entries = []project.MemoryEntry{}
		}
		reply(project.MemoryLogResponse{Entries: entries, Compaction: compaction}, err)
	case route == "memory" && m == http.MethodPost:
		var req project.MemoryEntryInput
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		reply(s.shared.AppendMemoryEntry(a, pid, req))
	case route == "compact" && m == http.MethodPost:
		var req project.MemoryCompactRequest
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		reply(map[string]bool{"compacted": true}, s.shared.CompactMemoryThrough(a, pid, req.ThroughSeq, req.Summary))
	default:
		writeError(w, methodNotAllowed(m))
	}
}

// handleProjects serves /v2/projects and everything below it. It writes its
// own answers because file reads are raw bytes, not envelopes.
func (s *Server) handleProjects(w http.ResponseWriter, r *http.Request) {
	id, err := s.authenticate(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if s.shared == nil {
		writeError(w, control.ErrInternal("team projects are not available on this server"))
		return
	}
	a := actorOf(id)
	// EscapedPath keeps an encoded slash inside a file name apart from the
	// separators of the route.
	rest := strings.Trim(strings.TrimPrefix(r.URL.EscapedPath(), "/v2/projects"), "/")
	var segs []string
	if rest != "" {
		for _, p := range strings.Split(rest, "/") {
			u, uerr := url.PathUnescape(p)
			if uerr != nil {
				writeError(w, control.ErrInvalidArg("invalid path"))
				return
			}
			segs = append(segs, u)
		}
	}
	reply := func(data any, err error) {
		if err != nil {
			writeProjectError(w, err)
			return
		}
		writeOK(w, data)
	}
	bad := func() { writeError(w, methodNotAllowed(r.Method)) }

	switch {
	case len(segs) == 0:
		switch r.Method {
		case http.MethodGet:
			list, err := s.shared.List(a, r.URL.Query().Get("archived") == "1")
			if err == nil && s.projectsLimited() {
				kept := list[:0:0]
				for _, info := range list {
					if s.projectAllowed(info.ID) {
						kept = append(kept, info)
					}
				}
				list = kept
			}
			reply(map[string]any{"projects": list}, err)
		case http.MethodPost:
			if !s.mayPublish(id) {
				writeError(w, errPublishLimited())
				return
			}
			var in project.CreateInput
			if err := decodeBody(r, &in, false); err != nil {
				writeError(w, err)
				return
			}
			info, err := s.shared.Create(a, in)
			if err == nil {
				s.allowCreatedProject(info.ID)
			}
			reply(info, err)
		default:
			bad()
		}
		return
	case len(segs) == 1 && segs[0] == "import":
		if r.Method != http.MethodPost {
			bad()
			return
		}
		if !s.mayPublish(id) {
			writeError(w, errPublishLimited())
			return
		}
		info, err := s.importProject(a, r)
		if err == nil {
			s.allowCreatedProject(info.ID)
		}
		reply(info, err)
		return
	case len(segs) == 1 && segs[0] == "import-migration":
		// A project moving here from another server, under the ID it has.
		if r.Method != http.MethodPost {
			bad()
			return
		}
		if !s.mayPublish(id) {
			writeError(w, errPublishLimited())
			return
		}
		raw, err := readLimited(r, maxMigrationBytes)
		if err != nil {
			writeError(w, err)
			return
		}
		var bundle project.MigrationBundle
		if err := json.Unmarshal(raw, &bundle); err != nil {
			writeError(w, control.ErrInvalidArg("migration bundle: "+err.Error()))
			return
		}
		if bundle.FromServerID != "" && bundle.FromServerID == s.meta.ServerID {
			writeError(w, control.ErrInvalidArg("this bundle was exported from this very server"))
			return
		}
		info, err := s.shared.ImportMigrationBundle(a, bundle)
		if err == nil {
			s.allowCreatedProject(info.ID)
		}
		reply(info, err)
		return
	}

	pid := segs[0]
	if !s.projectAllowed(pid) {
		// As for a project that does not exist: a limited host does not say
		// what else it holds.
		writeError(w, control.ErrNotFound("project not found: "+pid))
		return
	}
	sub := ""
	if len(segs) > 1 {
		sub = segs[1]
	}
	tail := segs[min(len(segs), 2):]
	q := r.URL.Query()
	ended := func(how string, err error) {
		if err == nil {
			s.rooms.closeProject(memory.SanitizeSlug(pid))
		}
		reply(map[string]any{how: true}, err)
	}

	switch sub {
	case "":
		switch r.Method {
		case http.MethodGet:
			reply(s.shared.Info(a, pid))
		case http.MethodPatch:
			var req project.PatchRequest
			if err := decodeBody(r, &req, false); err != nil {
				writeError(w, err)
				return
			}
			reply(s.shared.Patch(a, pid, req))
		case http.MethodDelete:
			if q.Get("purge") == "1" {
				ended("purged", s.shared.Purge(a, pid))
			} else {
				ended("archived", s.shared.Archive(a, pid))
			}
		default:
			bad()
		}

	case "archive", "purge":
		if r.Method != http.MethodPost || len(tail) != 0 {
			bad()
			return
		}
		if sub == "purge" {
			ended("purged", s.shared.Purge(a, pid))
		} else {
			ended("archived", s.shared.Archive(a, pid))
		}

	case "members":
		switch {
		case len(tail) == 0 && r.Method == http.MethodGet:
			list, err := s.shared.Members(a, pid)
			reply(map[string]any{"members": list}, err)
		case len(tail) == 1 && r.Method == http.MethodPut:
			var req project.MemberRequest
			if err := decodeBody(r, &req, false); err != nil {
				writeError(w, err)
				return
			}
			list, err := s.shared.SetMember(a, pid, tail[0], project.Role(req.Role))
			reply(map[string]any{"members": list}, err)
		case len(tail) == 1 && r.Method == http.MethodDelete:
			list, err := s.shared.RemoveMember(a, pid, tail[0])
			reply(map[string]any{"members": list}, err)
		default:
			bad()
		}

	case "manifest":
		if r.Method != http.MethodGet {
			bad()
			return
		}
		since, _ := strconv.ParseUint(q.Get("since"), 10, 64)
		reply(s.shared.Manifest(a, pid, since))

	case "files":
		s.handleProjectFile(w, r, a, pid, strings.Join(tail, "/"))

	case "overview", "rules":
		if r.Method != http.MethodPut || len(tail) != 0 {
			bad()
			return
		}
		var req project.ContentRequest
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		if sub == "rules" {
			reply(s.shared.PutRules(a, pid, req.Content, req.ExpectedHash))
		} else {
			reply(s.shared.PutOverview(a, pid, req.Content, req.ExpectedHash))
		}

	case "subpages":
		if r.Method != http.MethodPut || len(tail) != 1 {
			bad()
			return
		}
		var req project.ContentRequest
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		reply(s.shared.PutSubpage(a, pid, tail[0], req.Content, req.ExpectedHash))

	case "notes":
		if r.Method != http.MethodPost || len(tail) != 0 {
			bad()
			return
		}
		var req project.NoteRequest
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		reply(s.shared.AppendNote(a, pid, req))

	case "links":
		if r.Method != http.MethodPut || len(tail) != 0 {
			bad()
			return
		}
		var req project.LinksRequest
		if err := decodeBody(r, &req, false); err != nil {
			writeError(w, err)
			return
		}
		var links []memory.SourceLink
		if len(req.Links) > 0 {
			if err := json.Unmarshal(req.Links, &links); err != nil {
				writeError(w, control.ErrInvalidArg("links: "+err.Error()))
				return
			}
		}
		reply(s.shared.PutLinks(a, pid, links, req.ExpectedHash))

	case "todos":
		switch {
		case len(tail) == 0 && r.Method == http.MethodGet:
			list, err := s.shared.Todos(a, pid)
			reply(map[string]any{"todos": list}, err)
		case len(tail) == 1 && tail[0] == "ops" && r.Method == http.MethodPost:
			var op project.TodoOp
			if err := decodeBody(r, &op, false); err != nil {
				writeError(w, err)
				return
			}
			reply(s.shared.ApplyTodoOp(a, pid, op))
		default:
			bad()
		}

	case "biz":
		switch {
		case len(tail) == 0 && r.Method == http.MethodGet:
			reply(s.shared.Biz(a, pid))
		case len(tail) == 1 && tail[0] == "ops" && r.Method == http.MethodPost:
			var op project.BizOp
			if err := decodeBody(r, &op, false); err != nil {
				writeError(w, err)
				return
			}
			reply(s.shared.ApplyBizOp(a, pid, op))
		default:
			bad()
		}

	case "modules":
		if len(tail) != 1 {
			bad()
			return
		}
		switch r.Method {
		case http.MethodGet:
			reply(s.shared.ModuleData(a, pid, tail[0]))
		case http.MethodPut:
			var req project.ModuleDataRequest
			if err := decodeBody(r, &req, false); err != nil {
				writeError(w, err)
				return
			}
			reply(s.shared.PutModuleData(a, pid, tail[0], req.Data, req.ExpectedHash))
		default:
			bad()
		}

	case "automations":
		if s.opts.LANOnly {
			writeError(w, errLANOnly("project automations"))
			return
		}
		s.handleAutomations(w, r, a, pid, tail)

	case "claims", "memory":
		s.handleWorkLog(w, r, a, pid, sub, tail)

	case "chat":
		// The project's co-creation room.
		restricted := len(tail) == 1 && tail[0] == "restricted" && r.Method == http.MethodPost
		switch {
		case len(tail) != 0 && !restricted:
			writeError(w, control.ErrNotFound("no such route: "+r.URL.Path))
		case r.Method == http.MethodGet:
			after, limit, err := roomPage(q)
			if err != nil {
				writeError(w, err)
				return
			}
			list, err := s.shared.RoomMessages(a, pid, q.Get("room"), after, limit)
			if list == nil {
				list = []project.RoomMessage{}
			}
			reply(project.RoomMessagesResponse{Messages: list}, err)
		case r.Method == http.MethodPost:
			var in project.RoomMessageInput
			if err := decodeBody(r, &in, false); err != nil {
				writeError(w, err)
				return
			}
			if in.RestrictSession != restricted {
				writeProjectError(w, project.ErrInvalid)
				return
			}
			reply(s.shared.PostRoomMessage(a, pid, in))
		default:
			bad()
		}

	case "task-runs":
		switch {
		case len(tail) == 3 && tail[1] == "session" && (tail[2] == "control" || tail[2] == "control-v2") && r.Method == http.MethodPost:
			var in project.SessionAction
			if err := decodeBody(r, &in, false); err != nil {
				writeError(w, err)
				return
			}
			reply(s.shared.ActOnTaskSession(a, pid, tail[0], in))
		case len(tail) == 2 && tail[1] == "session":
			switch r.Method {
			case http.MethodGet:
				reply(s.shared.TaskSession(a, pid, tail[0]))
			case http.MethodPost:
				var in project.TaskSessionInput
				if err := decodeBody(r, &in, false); err != nil {
					writeError(w, err)
					return
				}
				reply(s.shared.PostTaskSessionMessage(a, pid, tail[0], in))
			default:
				bad()
			}
		case len(tail) == 0 && r.Method == http.MethodGet:
			list, err := s.shared.TaskRuns(a, pid)
			if list == nil {
				list = []project.TaskRun{}
			}
			reply(project.TaskRunsResponse{TaskRuns: list}, err)
		case len(tail) == 1 && (r.Method == http.MethodPatch || r.Method == http.MethodPost):
			var in project.TaskRunUpdate
			if err := decodeBody(r, &in, false); err != nil {
				writeError(w, err)
				return
			}
			reply(s.shared.UpdateTaskRun(a, pid, tail[0], in))
		case len(tail) > 1:
			writeError(w, control.ErrNotFound("no such route: "+r.URL.Path))
		default:
			bad()
		}

	case "export-migration":
		if r.Method != http.MethodPost || len(tail) != 0 {
			bad()
			return
		}
		bundle, err := s.shared.ExportMigrationBundle(a, pid)
		if err != nil {
			writeProjectError(w, err)
			return
		}
		bundle.FromServerID, bundle.FromServerName = s.meta.ServerID, s.meta.Name
		raw, err := json.Marshal(bundle)
		if err != nil {
			writeError(w, control.ErrInternal(err.Error()))
			return
		}
		// The bundle itself, not an envelope: it is what import-migration
		// takes as its body.
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)

	case "mark-moved":
		if r.Method != http.MethodPost || len(tail) != 0 {
			bad()
			return
		}
		var redir project.ProjectMovedRedirect
		if err := decodeBody(r, &redir, false); err != nil {
			writeError(w, err)
			return
		}
		redir.FromServerID = s.meta.ServerID // this server knows who it is
		var err error
		if rawSeq, rawRoom := q.Get("expect_seq"), q.Get("expect_room_seq"); rawSeq != "" || rawRoom != "" {
			var at project.MigrationPoint
			var e1, e2 error
			at.ChangeSeq, e1 = strconv.ParseUint(rawSeq, 10, 64)
			at.RoomSeq, e2 = strconv.ParseInt(rawRoom, 10, 64)
			if e1 != nil || e2 != nil {
				writeError(w, control.ErrInvalidArg("expect_seq and expect_room_seq are sequence numbers and go together"))
				return
			}
			err = s.shared.MarkProjectMovedAt(a, pid, redir, at)
		} else {
			err = s.shared.MarkProjectMoved(a, pid, redir)
		}
		if err == nil {
			// Nothing of the project is served from here any more.
			slug := memory.SanitizeSlug(pid)
			s.rooms.closeProject(slug)
			s.dropWebShare(slug)
		}
		reply(map[string]any{"moved": true}, err)

	case "web-share":
		if len(tail) != 0 {
			writeError(w, control.ErrNotFound("no such route: "+r.URL.Path))
			return
		}
		switch r.Method {
		case http.MethodGet:
			reply(s.webShareStatus(a, pid))
		case http.MethodPost:
			var req project.WebShareRequest
			if err := decodeBody(r, &req, true); err != nil {
				writeError(w, err)
				return
			}
			reply(s.createWebShare(a, pid, req, r))
		case http.MethodDelete:
			reply(map[string]any{"revoked": true}, s.revokeWebShare(a, pid))
		default:
			bad()
		}

	case "prefix":
		if r.Method != http.MethodGet {
			bad()
			return
		}
		reply(s.shared.Prefix(a, pid, q.Get("rev")))

	default:
		if !s.handleCollab(w, r, a, pid, sub, tail) {
			writeError(w, control.ErrNotFound("no such route: "+r.URL.Path))
		}
	}
}

// handleProjectFile serves one file of the shared tree as raw bytes. The
// ETag is the file's SHA-256; a GET with a matching If-None-Match answers 304
// and a write is conditional on If-Match.
func (s *Server) handleProjectFile(w http.ResponseWriter, r *http.Request, a project.Actor, pid, rel string) {
	if rel == "" {
		writeError(w, control.ErrInvalidArg("a file path is required"))
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		data, sum, err := s.shared.ReadFile(a, pid, rel)
		if err != nil {
			writeProjectError(w, err)
			return
		}
		w.Header().Set("ETag", `"`+sum+`"`)
		w.Header().Set("Cache-Control", "no-store")
		if inm := strings.Trim(strings.TrimSpace(r.Header.Get("If-None-Match")), `"`); inm != "" && strings.EqualFold(inm, sum) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	case http.MethodPut:
		data, err := readLimited(r, maxProjectFileBytes)
		if err != nil {
			writeError(w, err)
			return
		}
		res, err := s.shared.PutFile(a, pid, rel, data, expectedHash(r))
		if err != nil {
			writeProjectError(w, err)
			return
		}
		writeOK(w, res)
	case http.MethodDelete:
		res, err := s.shared.DeleteFile(a, pid, rel, expectedHash(r))
		if err != nil {
			writeProjectError(w, err)
			return
		}
		writeOK(w, res)
	default:
		writeError(w, methodNotAllowed(r.Method))
	}
}

// importProject reads the multipart body of POST /v2/projects/import: a
// "meta" part (project.ImportMeta as JSON) followed by "file" parts whose
// filename is the project-relative path.
func (s *Server) importProject(a project.Actor, r *http.Request) (project.Info, error) {
	r.Body = http.MaxBytesReader(nil, r.Body, maxProjectImportBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		return project.Info{}, control.ErrInvalidArg("import needs a multipart body: " + err.Error())
	}
	var meta project.ImportMeta
	var files []project.ImportFile
	gotMeta := false
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return project.Info{}, control.ErrInvalidArg("read import: " + err.Error())
		}
		data, rerr := io.ReadAll(io.LimitReader(part, maxProjectFileBytes+1))
		name, path := part.FormName(), importPartPath(part)
		_ = part.Close()
		if rerr != nil {
			return project.Info{}, control.ErrInvalidArg("read import: " + rerr.Error())
		}
		if len(data) > maxProjectFileBytes {
			return project.Info{}, &control.APIError{Status: http.StatusRequestEntityTooLarge, Code: control.CodeInvalidArg, Message: path + " is too large"}
		}
		switch name {
		case "meta":
			if err := json.Unmarshal(data, &meta); err != nil {
				return project.Info{}, control.ErrInvalidArg("import meta: " + err.Error())
			}
			gotMeta = true
		case "file":
			if path == "" {
				return project.Info{}, control.ErrInvalidArg("an import file needs its path as filename")
			}
			files = append(files, project.ImportFile{Path: path, Data: data})
		}
	}
	if !gotMeta {
		return project.Info{}, control.ErrInvalidArg("import needs a meta part")
	}
	return s.shared.Import(a, meta, files)
}

// importPartPath returns the project path of a file part. The path travels
// URL-escaped in a header of its own, because multipart's filename parsing
// keeps only the last path element.
func importPartPath(part *multipart.Part) string {
	if p := strings.TrimSpace(part.Header.Get("X-Project-Path")); p != "" {
		if u, err := url.PathUnescape(p); err == nil {
			return u
		}
	}
	return part.FileName()
}

// roomPage reads the paging of GET .../chat: after (a message sequence) and
// limit.
func roomPage(q url.Values) (after int64, limit int, err error) {
	if raw := strings.TrimSpace(q.Get("after")); raw != "" {
		if after, err = strconv.ParseInt(raw, 10, 64); err != nil || after < 0 {
			return 0, 0, control.ErrInvalidArg("after must be a message sequence number")
		}
	}
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 0 {
			return 0, 0, control.ErrInvalidArg("limit must be a number")
		}
	}
	return after, limit, nil
}
