package appbuilder

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ProjectTodoItem is a governed view of a project Todo exposed to Builder micro-apps
// via the Pi Roam-inspired Project Bridge SDK (`project.*` / `window.agentLiteProject`).
type ProjectTodoItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Done      bool   `json:"done"`
	Priority  string `json:"priority,omitempty"`
	Assignee  string `json:"assignee,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
}

// ProjectWorkItem is a governed view of a collaborative project WorkItem / claim lease.
type ProjectWorkItem struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Status          string   `json:"status"`
	ClaimedBy       string   `json:"claimed_by,omitempty"`
	Touches         []string `json:"touches,omitempty"`
	OverlapWarnings []string `json:"overlap_warnings,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
}

// ProjectArtifactItem is an addressable project deliverable ("Thing") with a stable deep link.
type ProjectArtifactItem struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Kind       string `json:"kind"`
	RevisionID string `json:"revision_id,omitempty"`
	Author     string `json:"author,omitempty"`
	DeepLink   string `json:"deep_link"`
}

// ProjectContextInfo describes the project a micro-app is attached to and the caller's role.
type ProjectContextInfo struct {
	Available bool     `json:"available"`
	ProjectID string   `json:"project_id,omitempty"`
	Title     string   `json:"title,omitempty"`
	Role      string   `json:"role"`
	CanWrite  bool     `json:"can_write"`
	Members   []string `json:"members,omitempty"`
}

// ProjectChangeEvent is pushed over SSE whenever project items mutate.
type ProjectChangeEvent struct {
	ProjectID   string `json:"project_id"`
	Kind        string `json:"kind"` // "todos" | "work_items" | "artifacts" | "project"
	Actor       string `json:"actor,omitempty"`
	TimestampMs int64  `json:"ts"`
}

// ProjectBridge mediates governed micro-app access to the owning Project's Todos,
// WorkItems, and Artifacts (Pi Roam Chord-style workspace self-orchestration).
type ProjectBridge interface {
	ProjectInfo(ctx context.Context, projectID string) (title string, members []string, ok bool)
	ListTodos(ctx context.Context, projectID string) ([]ProjectTodoItem, error)
	MutateTodo(ctx context.Context, projectID, actor, op string, item ProjectTodoItem) ([]ProjectTodoItem, error)
	ListWorkItems(ctx context.Context, projectID string) ([]ProjectWorkItem, error)
	MutateWorkItem(ctx context.Context, projectID, actor, op string, item ProjectWorkItem) ([]ProjectWorkItem, error)
	ListArtifacts(ctx context.Context, projectID string) ([]ProjectArtifactItem, error)
}

// SetProjectBridge attaches or updates the governed ProjectBridge on a running Builder Server.
func (s *Server) SetProjectBridge(pb ProjectBridge) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.projBridge = pb
	s.mu.Unlock()
}

// NotifyProjectChanged broadcasts a live SSE notification to all micro-app viewers
// attached to projectID so Kanban/dashboard micro-apps stay synchronized in real time.
func (s *Server) NotifyProjectChanged(projectID, kind, actor string) {
	projectID = strings.TrimSpace(projectID)
	if s == nil || projectID == "" {
		return
	}
	if kind == "" {
		kind = "project"
	}
	ev := ProjectChangeEvent{
		ProjectID:   projectID,
		Kind:        kind,
		Actor:       actor,
		TimestampMs: time.Now().UnixMilli(),
	}
	s.mu.Lock()
	subs := make([]func(ProjectChangeEvent), 0, len(s.projSubs))
	for _, fn := range s.projSubs {
		subs = append(subs, fn)
	}
	s.mu.Unlock()
	for _, fn := range subs {
		fn(ev)
	}
}

func ThingDeepLink(projectID, thingID string) string {
	projectID = strings.TrimSpace(projectID)
	thingID = strings.TrimSpace(thingID)
	if projectID == "" {
		return "agentlite://thing/" + thingID
	}
	return "agentlite://project/" + projectID + "/thing/" + thingID
}

func (s *Server) handleProjectBridgeAPI(w http.ResponseWriter, r *http.Request, m *mountedApp, role string, canWriteData bool, actionPath string) {
	m.mu.Lock()
	projectID := strings.TrimSpace(m.projectID)
	m.mu.Unlock()

	s.mu.Lock()
	pb := s.projBridge
	s.mu.Unlock()

	actor := strings.TrimSpace(r.Header.Get("X-Builder-Actor"))
	if actor == "" {
		actor = role
	}

	switch {
	case actionPath == "/project/context" && r.Method == http.MethodGet:
		if pb == nil || projectID == "" {
			writeJSON(w, http.StatusOK, ProjectContextInfo{
				Available: false,
				ProjectID: projectID,
				Role:      role,
				CanWrite:  false,
			})
			return
		}
		title, members, ok := pb.ProjectInfo(r.Context(), projectID)
		writeJSON(w, http.StatusOK, ProjectContextInfo{
			Available: ok,
			ProjectID: projectID,
			Title:     title,
			Role:      role,
			CanWrite:  ok && canWriteData,
			Members:   members,
		})

	case actionPath == "/project/todos" && r.Method == http.MethodGet:
		if pb == nil || projectID == "" {
			writeJSON(w, http.StatusOK, map[string]any{"todos": []ProjectTodoItem{}})
			return
		}
		items, err := pb.ListTodos(r.Context(), projectID)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "PROJECT_TODOS_ERR", err.Error())
			return
		}
		if items == nil {
			items = []ProjectTodoItem{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"todos": items})

	case actionPath == "/project/todos" && r.Method == http.MethodPost:
		if !canWriteData {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "current role cannot modify project todos")
			return
		}
		if pb == nil || projectID == "" {
			writeJSONErr(w, http.StatusServiceUnavailable, "NO_PROJECT", "micro-app is not attached to an active project")
			return
		}
		var req struct {
			Op   string          `json:"op"` // "add" | "toggle" | "update" | "delete"
			Item ProjectTodoItem `json:"item"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		op := strings.ToLower(strings.TrimSpace(req.Op))
		switch op {
		case "add", "toggle", "update", "delete":
		default:
			writeJSONErr(w, http.StatusBadRequest, "BAD_OP", "op must be add, toggle, update, or delete")
			return
		}
		items, err := pb.MutateTodo(r.Context(), projectID, actor, op, req.Item)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "PROJECT_TODOS_ERR", err.Error())
			return
		}
		if items == nil {
			items = []ProjectTodoItem{}
		}
		s.NotifyProjectChanged(projectID, "todos", actor)
		writeJSON(w, http.StatusOK, map[string]any{"todos": items})

	case actionPath == "/project/work-items" && r.Method == http.MethodGet:
		if pb == nil || projectID == "" {
			writeJSON(w, http.StatusOK, map[string]any{"work_items": []ProjectWorkItem{}})
			return
		}
		items, err := pb.ListWorkItems(r.Context(), projectID)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "PROJECT_WORK_ERR", err.Error())
			return
		}
		if items == nil {
			items = []ProjectWorkItem{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"work_items": items})

	case actionPath == "/project/work-items" && r.Method == http.MethodPost:
		if !canWriteData {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "current role cannot modify project work items")
			return
		}
		if pb == nil || projectID == "" {
			writeJSONErr(w, http.StatusServiceUnavailable, "NO_PROJECT", "micro-app is not attached to an active project")
			return
		}
		var req struct {
			Op   string          `json:"op"` // "create" | "claim" | "release" | "status"
			Item ProjectWorkItem `json:"item"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		op := strings.ToLower(strings.TrimSpace(req.Op))
		switch op {
		case "create", "claim", "release", "status":
		default:
			writeJSONErr(w, http.StatusBadRequest, "BAD_OP", "op must be create, claim, release, or status")
			return
		}
		items, err := pb.MutateWorkItem(r.Context(), projectID, actor, op, req.Item)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "PROJECT_WORK_ERR", err.Error())
			return
		}
		if items == nil {
			items = []ProjectWorkItem{}
		}
		s.NotifyProjectChanged(projectID, "work_items", actor)
		writeJSON(w, http.StatusOK, map[string]any{"work_items": items})

	case actionPath == "/project/artifacts" && r.Method == http.MethodGet:
		if pb == nil || projectID == "" {
			writeJSON(w, http.StatusOK, map[string]any{"artifacts": []ProjectArtifactItem{}})
			return
		}
		items, err := pb.ListArtifacts(r.Context(), projectID)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "PROJECT_ARTIFACTS_ERR", err.Error())
			return
		}
		for i := range items {
			if strings.TrimSpace(items[i].DeepLink) == "" {
				items[i].DeepLink = ThingDeepLink(projectID, items[i].ID)
			}
		}
		if items == nil {
			items = []ProjectArtifactItem{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"artifacts": items})

	case actionPath == "/project/stream" && r.Method == http.MethodGet:
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeJSONErr(w, http.StatusInternalServerError, "NO_SSE", "streaming unsupported")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		ch := make(chan ProjectChangeEvent, 16)
		s.mu.Lock()
		if s.projSubs == nil {
			s.projSubs = map[uint64]func(ProjectChangeEvent){}
		}
		s.projSubNextID++
		subID := s.projSubNextID
		s.projSubs[subID] = func(ev ProjectChangeEvent) {
			if projectID != "" && ev.ProjectID == projectID {
				select {
				case ch <- ev:
				default:
				}
			}
		}
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			delete(s.projSubs, subID)
			s.mu.Unlock()
		}()
		_, _ = fmt.Fprintf(w, ": ready\n\n")
		flusher.Flush()
		keepAlive := time.NewTicker(25 * time.Second)
		defer keepAlive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepAlive.C:
				_, _ = fmt.Fprintf(w, ": ping\n\n")
				flusher.Flush()
			case ev := <-ch:
				raw, _ := json.Marshal(ev)
				_, _ = fmt.Fprintf(w, "event: project_change\ndata: %s\n\n", string(raw))
				flusher.Flush()
			}
		}

	default:
		http.NotFound(w, r)
	}
}
