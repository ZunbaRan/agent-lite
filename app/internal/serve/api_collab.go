package serve

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"agentlite/internal/artifact"
	"agentlite/internal/control"
	"agentlite/internal/lanhub"
	"agentlite/internal/project"
)

// Snapshots, proposals, shared deliverables and their collaboration rooms,
// below /v2/projects/{id}/. As in api_projects.go, project.Shared decides who
// may do what; there is no route here, or anywhere on the server, that
// reaches a member's own threads.

const (
	maxSnapshotBody = 9 << 20
	maxProposalBody = 24 << 20
	maxArtifactBody = project.MaxArtifactBytes/3*4 + 1<<20 // base64 in JSON
)

func decodeLarge(r *http.Request, dst any, limit int64) error {
	b, err := readLimited(r, limit)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return control.ErrInvalidArg("invalid JSON body: " + err.Error())
	}
	return nil
}

// artifactConflict answers a stale expected_revision_id. It carries no path,
// so a client tells it from a file conflict.
func artifactConflict(err error) error {
	if errors.Is(err, artifact.ErrRevisionConflict) {
		return &control.APIError{Status: http.StatusConflict, Code: control.CodeVersionConflict, Message: err.Error()}
	}
	return err
}

// handleCollab serves the routes of this file. handled is false for every
// other project route.
func (s *Server) handleCollab(w http.ResponseWriter, r *http.Request, a project.Actor, pid, sub string, tail []string) (handled bool) {
	reply := func(data any, err error) {
		if err != nil {
			writeProjectError(w, artifactConflict(err))
			return
		}
		writeOK(w, data)
	}
	m := r.Method
	switch sub {
	case "snapshots":
		switch {
		case len(tail) == 0 && m == http.MethodGet:
			list, err := s.shared.Snapshots(a, pid)
			reply(project.SnapshotsResponse{Snapshots: list}, err)
		case len(tail) == 0 && m == http.MethodPost:
			var in project.Snapshot
			if err := decodeLarge(r, &in, maxSnapshotBody); err != nil {
				writeError(w, err)
				return true
			}
			reply(s.shared.ShareSnapshot(a, pid, in))
		case len(tail) == 1 && m == http.MethodGet:
			reply(s.shared.Snapshot(a, pid, tail[0]))
		case len(tail) == 1 && m == http.MethodDelete:
			reply(map[string]any{"deleted": true, "id": tail[0]}, s.shared.DeleteSnapshot(a, pid, tail[0]))
		default:
			writeError(w, methodNotAllowed(m))
		}

	case "proposals":
		switch {
		case len(tail) == 0 && m == http.MethodGet:
			list, err := s.shared.Proposals(a, pid, r.URL.Query().Get("status"))
			reply(project.ProposalsResponse{Proposals: list}, err)
		case len(tail) == 0 && m == http.MethodPost:
			var in project.Proposal
			if err := decodeLarge(r, &in, maxProposalBody); err != nil {
				writeError(w, err)
				return true
			}
			reply(s.shared.Propose(a, pid, in))
		case len(tail) == 2 && m == http.MethodPost:
			decision := tail[1]
			switch decision {
			case project.DecisionApply:
				var req project.ProposalApplyRequest
				if err := decodeBody(r, &req, true); err != nil {
					writeError(w, err)
					return true
				}
				if req.Force {
					decision = project.DecisionApplyForced
				}
			case project.DecisionReject, project.DecisionWithdraw:
			default:
				writeError(w, control.ErrNotFound("no such route: "+r.URL.Path))
				return true
			}
			reply(s.shared.DecideProposal(a, pid, tail[0], decision))
		default:
			writeError(w, methodNotAllowed(m))
		}

	case "artifacts":
		s.handleArtifacts(w, r, a, pid, tail, reply)

	case "rooms":
		if len(tail) != 2 || tail[1] != "ws" {
			writeError(w, control.ErrNotFound("no such route: "+r.URL.Path))
			return true
		}
		s.serveRoom(w, r, a, pid, tail[0])

	default:
		return false
	}
	return true
}

func (s *Server) handleArtifacts(w http.ResponseWriter, r *http.Request, a project.Actor, pid string, tail []string, reply func(any, error)) {
	m := r.Method
	switch {
	case len(tail) == 0 && m == http.MethodGet:
		list, err := s.shared.Artifacts(a, pid)
		reply(project.ArtifactsResponse{Artifacts: list}, err)
	case len(tail) == 0 && m == http.MethodPost, len(tail) == 1 && m == http.MethodPut:
		var in project.ArtifactInput
		if err := decodeLarge(r, &in, maxArtifactBody); err != nil {
			writeError(w, err)
			return
		}
		if len(tail) == 0 {
			reply(s.shared.CreateArtifact(a, pid, in))
		} else {
			reply(s.shared.UpdateArtifact(a, pid, tail[0], in))
		}
	case len(tail) == 1 && m == http.MethodGet:
		reply(s.shared.Artifact(a, pid, tail[0]))
	case len(tail) == 2 && tail[1] == "content" && m == http.MethodGet:
		data, rev, err := s.shared.ArtifactContent(a, pid, tail[0], r.URL.Query().Get("rev"))
		if err != nil {
			reply(nil, err)
			return
		}
		h := w.Header()
		// Members' files are never rendered on the server's own origin.
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", "attachment")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("ETag", `"`+rev.SHA256+`"`)
		h.Set("X-Revision-ID", rev.ID)
		h.Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case len(tail) == 2 && tail[1] == "comments" && m == http.MethodGet:
		list, err := s.shared.ArtifactComments(a, pid, tail[0])
		reply(project.ArtifactCommentsResponse{Comments: list}, err)
	case len(tail) == 2 && tail[1] == "comments" && m == http.MethodPost:
		var in project.ArtifactCommentInput
		if err := decodeBody(r, &in, false); err != nil {
			writeError(w, err)
			return
		}
		reply(s.shared.CommentArtifact(a, pid, tail[0], in))
	default:
		writeError(w, methodNotAllowed(m))
	}
}

// ---------- Collaboration rooms ----------

// roomSet holds the live rooms of shared deliverables, one per deliverable
// that someone has open. A room relays cursors, comments and edits between
// members and orders them; revisions are written through the artifact routes
// with their expected-revision check.
type roomSet struct {
	hub *lanhub.Hub

	mu     sync.Mutex
	open   map[string]int // room ID → connections
	closed bool
	wg     sync.WaitGroup
}

func newRoomSet() *roomSet {
	return &roomSet{hub: lanhub.NewHub(), open: map[string]int{}}
}

func roomID(pid, aid string) string { return pid + ":" + aid }

// join returns the room, creating it with spec for its first connection.
func (rs *roomSet) join(spec lanhub.RoomSpec) (*lanhub.Room, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.closed {
		return nil, control.ErrInternal("the server is stopping")
	}
	rm := rs.hub.GetRoom(spec.RoomID)
	if rm == nil {
		var err error
		if rm, err = rs.hub.CreateRoom(spec, false); err != nil {
			return nil, control.ErrInternal(err.Error())
		}
		rs.open[spec.RoomID] = 0
	}
	rs.open[spec.RoomID]++
	rs.wg.Add(1) // under mu, so never concurrent with closeAll's Wait
	return rm, nil
}

func (rs *roomSet) leave(rm *lanhub.Room) {
	defer rs.wg.Done()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	id := rm.ID()
	if rs.hub.GetRoom(id) != rm {
		return // closed meanwhile, perhaps reopened by others
	}
	if rs.open[id]--; rs.open[id] <= 0 {
		delete(rs.open, id)
		rs.hub.CloseRoom(id)
	}
}

// closeProject disconnects everyone from a project's rooms. Those who may
// still be there reconnect, with the role they have now.
func (rs *roomSet) closeProject(pid string) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for id := range rs.open {
		if strings.HasPrefix(id, pid+":") {
			delete(rs.open, id)
			rs.hub.CloseRoom(id)
		}
	}
}

func (rs *roomSet) closeAll() {
	rs.mu.Lock()
	rs.closed = true
	rs.mu.Unlock()
	_ = rs.hub.Close()
	rs.wg.Wait()
}

// roomRoleOf maps a project role to a room role: viewers read and comment,
// editors and owners edit.
func roomRoleOf(role project.Role) string {
	if role.CanEdit() {
		return "editor"
	}
	return "commenter"
}

// serveRoom joins the caller to the room of a shared deliverable. The bearer
// token is the only way in; room share tokens do not exist here.
func (s *Server) serveRoom(w http.ResponseWriter, r *http.Request, a project.Actor, pid, aid string) {
	_, art, err := s.shared.ArtifactRole(a, pid, aid)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		writeError(w, control.ErrInvalidArg("a room is a WebSocket endpoint"))
		return
	}
	pid = art.ProjectID
	rm, err := s.rooms.join(lanhub.RoomSpec{
		RoomID: roomID(pid, aid), ModuleID: "artifact-studio", Kind: "collab", Name: art.Title, DefaultRole: "viewer",
		Authenticate: func(req *http.Request) (lanhub.Participant, bool) {
			id, err := s.authenticate(req)
			if err != nil {
				return lanhub.Participant{}, false
			}
			role, _, err := s.shared.ArtifactRole(actorOf(id), pid, aid)
			if err != nil {
				return lanhub.Participant{}, false
			}
			return lanhub.Participant{Name: "@" + id.Handle, Role: roomRoleOf(role)}, true
		},
	})
	if err != nil {
		writeError(w, err)
		return
	}
	defer s.rooms.leave(rm)
	rm.ServeWS(w, r, "")
}
