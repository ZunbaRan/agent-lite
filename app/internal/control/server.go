package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/applog"
	"agentlite/internal/project"
)

// Server exposes a control.Backend over a user-only Unix domain socket (0600).
type Server struct {
	sockPath string
	ln       net.Listener
	httpSrv  *http.Server

	mu     sync.Mutex
	closed bool
}

// StartServer probes for an existing live listener, cleans up stale socket files,
// binds sockPath with 0600 permissions, and begins serving in a background goroutine.
func StartServer(sockPath string, backend Backend) (*Server, error) {
	sockPath = strings.TrimSpace(sockPath)
	if sockPath == "" {
		return nil, errors.New("control socket path is required")
	}
	if backend == nil {
		return nil, errors.New("control backend is required")
	}
	parent := filepath.Dir(sockPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("create socket dir %s: %w", parent, err)
	}

	// Probe existing socket path: never unlink a live server's socket.
	if _, err := os.Stat(sockPath); err == nil {
		conn, dialErr := net.DialTimeout("unix", sockPath, 150*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("another live control server is already listening on %s", sockPath)
		}
		if rmErr := os.Remove(sockPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return nil, fmt.Errorf("remove stale socket %s: %w", sockPath, rmErr)
		}
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", sockPath, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(sockPath, 0o600); err != nil {
			_ = ln.Close()
			_ = os.Remove(sockPath)
			return nil, fmt.Errorf("chmod 0600 %s: %w", sockPath, err)
		}
	}

	srv := &Server{
		sockPath: sockPath,
		ln:       ln,
		httpSrv: &http.Server{
			Handler:           withIPCLogging(NewMux(backend, TransportLive)),
			ReadHeaderTimeout: 15 * time.Second,
		},
	}
	go func() {
		if err := srv.httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			applog.Warn("ipc", "serve_stopped", "socket", sockPath, "err", err)
		}
	}()
	return srv, nil
}

// SocketPath returns the bound Unix socket path.
func (s *Server) SocketPath() string {
	if s == nil {
		return ""
	}
	return s.sockPath
}

// Close gracefully shuts down the HTTP server, closes the listener, and unlinks sockPath.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := s.httpSrv.Shutdown(ctx)
	if s.ln != nil {
		_ = s.ln.Close()
	}
	if s.sockPath != "" {
		_ = os.Remove(s.sockPath)
	}
	return err
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if fl, ok := r.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func withIPCLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if pv := recover(); pv != nil {
				applog.LogPanic("ipc", pv)
				writeError(rec, TransportLive, &APIError{Code: CodeInternal, Message: fmt.Sprintf("internal panic: %v", pv)})
			}
			dur := time.Since(start)
			if rec.status >= 400 {
				applog.Warn("ipc", "req", "method", r.Method, "path", r.URL.Path, "status", rec.status, "dur", dur)
			} else {
				applog.Debug("ipc", "req", "method", r.Method, "path", r.URL.Path, "status", rec.status, "dur", dur)
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// NewMux constructs the canonical /v1/* HTTP router shared by both Live Unix IPC
// and in-process Headless mode.
func NewMux(b Backend, transport string) http.Handler {
	if transport == "" {
		transport = TransportLive
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		path := strings.TrimSuffix(r.URL.Path, "/")
		if path == "" {
			path = "/"
		}

		// Handle streaming chat before standard JSON envelope.
		if path == "/v1/chat/send" && r.Method == http.MethodPost {
			handleChatSend(w, r, b, transport)
			return
		}

		data, err := dispatch(ctx, r, path, b)
		if err != nil {
			writeError(w, transport, err)
			return
		}
		writeOK(w, transport, data)
	})
}

func handleChatSend(w http.ResponseWriter, r *http.Request, b Backend, transport string) {
	var req ChatSendRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, transport, err)
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeError(w, transport, ErrInvalidArg("text is required"))
		return
	}
	wantStream := req.Stream ||
		strings.Contains(r.Header.Get("Accept"), "application/x-ndjson") ||
		strings.Contains(r.Header.Get("Accept"), "text/event-stream")

	if !wantStream {
		res, err := b.ChatSend(r.Context(), req, nil)
		if err != nil {
			writeError(w, transport, err)
			return
		}
		writeOK(w, transport, res)
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Agent-Lite-Transport", transport)
	flusher, _ := w.(http.Flusher)

	var encMu sync.Mutex
	emit := func(ev StreamEvent) error {
		encMu.Lock()
		defer encMu.Unlock()
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err := w.Write(append(raw, '\n')); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	res, err := b.ChatSend(r.Context(), req, emit)
	if err != nil {
		_ = emit(StreamEvent{Type: "error", Text: err.Error(), IsError: true})
		return
	}
	_ = emit(StreamEvent{Type: "done", Data: &res})
}

func dispatch(ctx context.Context, r *http.Request, path string, b Backend) (any, error) {
	q := r.URL.Query()
	m := r.Method

	// Client-to-Client LAN invite link route (`POST /v1/server/join-link`).
	if path == "/v1/server/join-link" {
		lb, ok := b.(LANProjectBackend)
		if !ok {
			return nil, ErrNotFound("unknown endpoint: " + m + " " + path)
		}
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ServerJoinLinkRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return lb.JoinInviteLink(ctx, req)
	}

	// Team routes exist only on a Backend that implements TeamBackend.
	if path == "/v1/server" || strings.HasPrefix(path, "/v1/server/") {
		tb, ok := b.(TeamBackend)
		if !ok {
			return nil, ErrNotFound("unknown endpoint: " + m + " " + path)
		}
		return dispatchTeam(ctx, r, path, tb)
	}

	if path == "/v1/device" || path == "/v1/device/status" {
		tb, ok := b.(TeamBackend)
		if !ok {
			return nil, ErrNotFound("unknown endpoint: " + m + " " + path)
		}
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return tb.DeviceExecutorStatus(ctx)
	}

	switch path {
	case "/v1/status":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.Status(ctx)

	case "/v1/mode":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ModeRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.SetMode(ctx, req)

	case "/v1/surfaces":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.ListSurfaces(ctx)

	case "/v1/controls":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.ListControls(ctx, q.Get("app"))

	case "/v1/controls/inspect":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.InspectControl(ctx, q.Get("uri"))

	case "/v1/controls/invoke":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ControlInvokeRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.InvokeControl(ctx, req)

	case "/v1/controls/pin":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ControlPinRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.PinControl(ctx, req.ControlURI)

	case "/v1/controls/unpin":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ControlPinRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.UnpinControl(ctx, req.ControlURI)

	case "/v1/controls/undo":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ControlUndoRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, err
		}
		return b.UndoControl(ctx, req)

	case "/v1/surface/tear-out":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req SurfaceActionRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.TearOutSurface(ctx, req.ID)

	case "/v1/surface/dock":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req SurfaceActionRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.DockSurface(ctx, req.ID)

	case "/v1/compact":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req CompactRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, err
		}
		return b.Compact(ctx, req)

	case "/v1/sessions":
		switch m {
		case http.MethodGet:
			return b.ListSessions(ctx)
		case http.MethodPost:
			var req NewSessionRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, err
			}
			return b.NewSession(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/sessions/new":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req NewSessionRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, err
		}
		return b.NewSession(ctx, req)

	case "/v1/sessions/switch":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req SwitchSessionRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.SwitchSession(ctx, req.ID)

	case "/v1/settings":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.ListSettings(ctx)

	case "/v1/projects":
		switch m {
		case http.MethodGet:
			return b.ListProjects(ctx, queryBool(q, "all") || queryBool(q, "archived"))
		case http.MethodPost:
			var req CreateProjectRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateProject(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/todos":
		switch m {
		case http.MethodGet:
			return b.ListTodos(ctx, q.Get("filter"))
		case http.MethodPost:
			var req CreateTodoRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateTodo(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/notes":
		switch m {
		case http.MethodGet:
			return b.ListNotes(ctx, q.Get("q"), queryInt(q, "limit", 50))
		case http.MethodPost:
			var req CreateNoteRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateNote(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/reminders":
		switch m {
		case http.MethodGet:
			return b.ListReminders(ctx, queryBool(q, "all"))
		case http.MethodPost:
			var req CreateReminderRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateReminder(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/timers":
		switch m {
		case http.MethodGet:
			return b.ListTimers(ctx)
		case http.MethodPost:
			var req CreateTimerRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateTimer(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/schedules":
		switch m {
		case http.MethodGet:
			return b.ListSchedules(ctx, queryBool(q, "all"))
		case http.MethodPost:
			var req CreateScheduleRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateSchedule(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/schedules/test":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req TestScheduleScriptRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.TestScheduleScript(ctx, req)

	case "/v1/apps/inbox":
		switch m {
		case http.MethodGet:
			return b.ListInbox(ctx, q.Get("kind"), q.Get("status"))
		case http.MethodPost:
			var req CreateInboxRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateInbox(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/ideas":
		switch m {
		case http.MethodGet:
			return b.ListIdeas(ctx, q.Get("status"))
		case http.MethodPost:
			var req IdeasActionRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, err
			}
			return b.ActionIdeas(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/artifacts":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.ListArtifacts(ctx, q.Get("kind"), q.Get("project"), q.Get("q"))

	case "/v1/apps/clips":
		switch m {
		case http.MethodGet:
			return b.ListClips(ctx, q.Get("q"), queryInt(q, "limit", 30))
		case http.MethodPost:
			var req CreateClipRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateClip(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/apps/quick":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req QuickRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.QuickEval(ctx, req.Query)

	case "/v1/skills":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.ListSkills(ctx)

	case "/v1/mcp":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.ListMCP(ctx)

	case "/v1/memory/search":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.MemorySearch(ctx, q.Get("q"), queryInt(q, "limit", 10))

	case "/v1/memory/profile":
		switch m {
		case http.MethodGet:
			return b.MemoryProfile(ctx)
		case http.MethodPost:
			var req UpdateProfileRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.UpdateMemoryProfile(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/memory/wiki":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.MemoryWiki(ctx, q.Get("project"), q.Get("slug"))

	case "/v1/memory/events":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.MemoryEvents(ctx)

	case "/v1/memory/conflicts":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.MemoryConflicts(ctx, q.Get("project"))

	case "/v1/memory/resolve-conflict":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ResolveConflictRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.ResolveMemoryConflict(ctx, req)

	case "/v1/memory/dream":
		if m != http.MethodPost && m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		var req DreamRequest
		if m == http.MethodGet {
			req.Action = "list"
		} else if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, err
		}
		return b.MemoryDream(ctx, req)

	case "/v1/memory/rules":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.MemoryRules(ctx)

	case "/v1/cards":
		switch m {
		case http.MethodGet:
			return b.ListCards(ctx)
		case http.MethodPost:
			var req CardActionRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			switch strings.ToLower(strings.TrimSpace(req.Action)) {
			case "", "list":
				return b.ListCards(ctx)
			case "open":
				return b.OpenCard(ctx, OpenCardRequest{ID: req.ID, Params: req.Params})
			case "close":
				return b.CloseCard(ctx, CloseCardRequest{ID: req.ID, All: req.All})
			case "show":
				return b.ShowCard(ctx, ShowCardRequest{Card: req.Card, Title: req.Title, Body: req.Body, Tone: req.Tone})
			case "arrange":
				return b.ArrangeCards(ctx, req.Mode)
			default:
				return nil, ErrInvalidArg("unknown card action: " + req.Action)
			}
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/cards/open":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req OpenCardRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.OpenCard(ctx, req)

	case "/v1/cards/close":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req CloseCardRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, err
		}
		return b.CloseCard(ctx, req)

	case "/v1/cards/show":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ShowCardRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.ShowCard(ctx, req)

	case "/v1/cards/arrange":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ArrangeCardsRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.ArrangeCards(ctx, req.Mode)

	case "/v1/identity":
		switch m {
		case http.MethodGet:
			return b.GetIdentity(ctx)
		case http.MethodPost, http.MethodPut:
			var req SetIdentityRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.SetIdentity(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/bots":
		switch m {
		case http.MethodGet:
			incPriv := true
			if raw := strings.TrimSpace(q.Get("include_private")); raw != "" {
				incPriv = queryBool(q, "include_private")
			}
			return b.ListBots(ctx, incPriv)
		case http.MethodPost:
			var req BotCreateRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateBot(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/bots/update":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req BotUpdateRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.UpdateBot(ctx, req)

	case "/v1/bots/stop":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req BotActionRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.StopBot(ctx, req.ID)

	case "/v1/bots/delete":
		if m != http.MethodPost && m != http.MethodDelete {
			return nil, methodNotAllowed(m)
		}
		var req BotActionRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.DeleteBot(ctx, req.ID)

	case "/v1/groups":
		switch m {
		case http.MethodGet:
			return b.ListGroups(ctx)
		case http.MethodPost:
			var req GroupCreateRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.CreateGroup(ctx, req)
		default:
			return nil, methodNotAllowed(m)
		}

	case "/v1/groups/invite":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req GroupMemberRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.InviteGroupMember(ctx, req)

	case "/v1/groups/remove":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req GroupMemberRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.RemoveGroupMember(ctx, req)

	case "/v1/groups/post":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req GroupPostRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.PostGroupMessage(ctx, req)

	case "/v1/coord/status":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.CoordStatus(ctx)

	case "/v1/coord/waits":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return b.CoordWaits(ctx, strings.TrimSpace(q.Get("bot_id")))

	case "/v1/coord/resume":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req CoordWorkActionRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.CoordResume(ctx, req.WorkID)

	case "/v1/coord/stop":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req CoordWorkActionRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return b.CoordStop(ctx, req)
	}

	// Parameterized paths
	switch {
	case strings.HasPrefix(path, "/v1/sessions/"):
		rest := strings.TrimPrefix(path, "/v1/sessions/")
		parts := splitPath(rest)
		if len(parts) == 1 && m == http.MethodDelete {
			return b.DeleteSession(ctx, parts[0])
		}
		if tb, ok := b.(TeamBackend); ok {
			if data, handled, err := dispatchSessionTeam(ctx, r, parts, tb); handled {
				return data, err
			}
		}
		if len(parts) == 2 && parts[1] == "messages" && m == http.MethodGet {
			return b.SessionMessages(ctx, parts[0], queryInt(q, "limit", 50))
		}
		if len(parts) == 2 && parts[1] == "stats" && m == http.MethodGet {
			return b.SessionStats(ctx, parts[0])
		}

	case strings.HasPrefix(path, "/v1/settings/"):
		id := unescapePath(strings.TrimPrefix(path, "/v1/settings/"))
		switch m {
		case http.MethodGet:
			return b.GetSetting(ctx, id)
		case http.MethodPost:
			var req SetSettingRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return b.SetSetting(ctx, id, req.Value)
		default:
			return nil, methodNotAllowed(m)
		}

	case strings.HasPrefix(path, "/v1/projects/"):
		parts := splitPath(strings.TrimPrefix(path, "/v1/projects/"))
		if lb, ok := b.(LANProjectBackend); ok && len(parts) == 2 && m == http.MethodPost {
			switch parts[1] {
			case "lan-share":
				var req ProjectLANShareRequest
				if err := decodeOptionalJSON(r, &req); err != nil {
					return nil, err
				}
				return lb.ShareProjectLAN(ctx, parts[0], req.Role)
			case "lan-unshare":
				return lb.UnshareProjectLAN(ctx, parts[0])
			}
		}
		if tb, ok := b.(TeamBackend); ok && len(parts) >= 2 {
			if data, handled, err := dispatchTeamProject(ctx, r, parts, tb); handled {
				return data, err
			}
			if data, handled, err := dispatchTeamCollab(ctx, r, parts, tb); handled {
				return data, err
			}
			if data, handled, err := dispatchAutomations(ctx, r, parts, tb); handled {
				return data, err
			}
		}
		if wb, ok := b.(ProjectWorkLogBackend); ok && len(parts) >= 2 {
			if data, handled, err := dispatchProjectWorkLog(ctx, r, parts, wb); handled {
				return data, err
			}
		}
		if len(parts) == 1 && m == http.MethodDelete {
			return b.DeleteProject(ctx, parts[0])
		}
		if len(parts) == 2 && m == http.MethodPost {
			switch parts[1] {
			case "scope":
				var req ProjectScopeRequest
				if err := decodeJSON(r, &req); err != nil {
					return nil, err
				}
				return b.SetProjectScope(ctx, parts[0], req.Scope)
			case "mount":
				var req ProjectMountRequest
				if err := decodeOptionalJSON(r, &req); err != nil {
					return nil, err
				}
				return b.MountProject(ctx, parts[0], req.SessionID)
			case "unmount":
				var req ProjectMountRequest
				if err := decodeOptionalJSON(r, &req); err != nil {
					return nil, err
				}
				return b.UnmountProject(ctx, parts[0], req.SessionID)
			}
		}

	case strings.HasPrefix(path, "/v1/apps/todos/"):
		parts := splitPath(strings.TrimPrefix(path, "/v1/apps/todos/"))
		if len(parts) == 1 && m == http.MethodDelete {
			return b.DeleteTodo(ctx, parts[0])
		}
		if len(parts) == 2 && parts[1] == "toggle" && m == http.MethodPost {
			var req ToggleTodoRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, err
			}
			return b.ToggleTodo(ctx, parts[0], req.Done)
		}

	case strings.HasPrefix(path, "/v1/apps/notes/"):
		id := unescapePath(strings.TrimPrefix(path, "/v1/apps/notes/"))
		if m == http.MethodDelete {
			return b.DeleteNote(ctx, id)
		}

	case strings.HasPrefix(path, "/v1/apps/reminders/"):
		id := unescapePath(strings.TrimPrefix(path, "/v1/apps/reminders/"))
		if m == http.MethodDelete {
			return b.DeleteReminder(ctx, id)
		}

	case strings.HasPrefix(path, "/v1/apps/timers/"):
		id := unescapePath(strings.TrimPrefix(path, "/v1/apps/timers/"))
		if m == http.MethodDelete {
			return b.DeleteTimer(ctx, id)
		}

	case strings.HasPrefix(path, "/v1/apps/schedules/"):
		parts := splitPath(strings.TrimPrefix(path, "/v1/apps/schedules/"))
		if len(parts) == 1 && m == http.MethodDelete {
			return b.DeleteSchedule(ctx, parts[0])
		}
		if len(parts) == 2 && parts[1] == "test" && m == http.MethodPost {
			var req TestScheduleScriptRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, err
			}
			if strings.TrimSpace(req.ScheduleID) == "" {
				req.ScheduleID = parts[0]
			}
			return b.TestScheduleScript(ctx, req)
		}

	case strings.HasPrefix(path, "/v1/apps/inbox/"):
		parts := splitPath(strings.TrimPrefix(path, "/v1/apps/inbox/"))
		if len(parts) == 1 && m == http.MethodDelete {
			return b.DeleteInbox(ctx, parts[0])
		}
		if len(parts) == 2 && parts[1] == "resolve" && m == http.MethodPost {
			var req ResolveInboxRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, err
			}
			return b.ResolveInbox(ctx, parts[0], req)
		}

	case strings.HasPrefix(path, "/v1/apps/ideas/"):
		parts := splitPath(strings.TrimPrefix(path, "/v1/apps/ideas/"))
		if len(parts) == 2 && parts[1] == "dismiss" && m == http.MethodPost {
			return b.DismissIdea(ctx, parts[0])
		}

	case strings.HasPrefix(path, "/v1/apps/artifacts/"):
		id := unescapePath(strings.TrimPrefix(path, "/v1/apps/artifacts/"))
		if m == http.MethodDelete {
			return b.DeleteArtifact(ctx, id)
		}

	case strings.HasPrefix(path, "/v1/apps/clips/"):
		id := unescapePath(strings.TrimPrefix(path, "/v1/apps/clips/"))
		if m == http.MethodDelete {
			return b.DeleteClip(ctx, id)
		}

	case strings.HasPrefix(path, "/v1/skills/"):
		parts := splitPath(strings.TrimPrefix(path, "/v1/skills/"))
		if len(parts) == 2 && parts[1] == "toggle" && m == http.MethodPost {
			var req ToggleRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, err
			}
			return b.ToggleSkill(ctx, parts[0], req.Enabled)
		}

	case strings.HasPrefix(path, "/v1/mcp/"):
		parts := splitPath(strings.TrimPrefix(path, "/v1/mcp/"))
		if len(parts) == 2 && parts[1] == "toggle" && m == http.MethodPost {
			var req ToggleRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, err
			}
			return b.ToggleMCP(ctx, parts[0], req.Enabled)
		}

	case path == "/v1/im" || strings.HasPrefix(path, "/v1/im/"):
		data, _, err := dispatchIM(ctx, r, path, b)
		return data, err

	case strings.HasPrefix(path, "/v1/memory/rules/"):
		parts := splitPath(strings.TrimPrefix(path, "/v1/memory/rules/"))
		if len(parts) == 2 && parts[1] == "toggle" && m == http.MethodPost {
			var req ToggleRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, err
			}
			return b.ToggleMemoryRule(ctx, parts[0], req.Enabled)
		}
	}

	return nil, ErrNotFound("unknown endpoint: " + m + " " + path)
}

// dispatchTeamProject serves /v1/projects/{id}/{info,publish,join,leave,pin,
// members}. handled is false for every other project route.
func dispatchTeamProject(ctx context.Context, r *http.Request, parts []string, tb TeamBackend) (data any, handled bool, err error) {
	m := r.Method
	id := parts[0]
	post := func() error {
		if m != http.MethodPost {
			return methodNotAllowed(m)
		}
		return nil
	}
	switch {
	case len(parts) == 2 && parts[1] == "info":
		if m != http.MethodGet {
			return nil, true, methodNotAllowed(m)
		}
		data, err = tb.ProjectInfo(ctx, id)
	case len(parts) == 2 && parts[1] == "publish":
		if err = post(); err == nil {
			data, err = tb.PublishProject(ctx, id)
		}
	case len(parts) == 2 && (parts[1] == "join" || parts[1] == "sync"):
		if err = post(); err == nil {
			data, err = tb.JoinTeamProject(ctx, id)
		}
	case len(parts) == 2 && parts[1] == "leave":
		if err = post(); err == nil {
			var req ProjectLeaveRequest
			if err = decodeOptionalJSON(r, &req); err == nil {
				data, err = tb.LeaveTeamProject(ctx, id, req.Quit)
			}
		}
	case len(parts) == 2 && parts[1] == "pin":
		if err = post(); err == nil {
			var req ProjectPinRequest
			if err = decodeJSON(r, &req); err == nil {
				data, err = tb.PinProject(ctx, id, req.Pinned)
			}
		}
	case len(parts) == 2 && parts[1] == "members":
		var members []project.Member
		switch m {
		case http.MethodGet:
			members, err = tb.ListProjectMembers(ctx, id)
		case http.MethodPost, http.MethodPut:
			var req ProjectMemberRequest
			if err = decodeJSON(r, &req); err == nil {
				members, err = tb.SetProjectMember(ctx, id, req)
			}
		default:
			return nil, true, methodNotAllowed(m)
		}
		data = ProjectMembersResponse{Members: members}
	case len(parts) == 3 && parts[1] == "members":
		if m != http.MethodDelete {
			return nil, true, methodNotAllowed(m)
		}
		var members []project.Member
		members, err = tb.RemoveProjectMember(ctx, id, parts[2])
		data = ProjectMembersResponse{Members: members}
	default:
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	return data, true, nil
}

// dispatchProjectWorkLog serves the claim board and the memory log of a Team
// Project:
//
//	GET  /v1/projects/{id}/claims                  the board
//	PUT  /v1/projects/{id}/claims                  create or change an item
//	POST /v1/projects/{id}/claims                  claim an item (a held one answers 200 with conflict set)
//	POST /v1/projects/{id}/claims/{item}/release   end a claim
//	GET  /v1/projects/{id}/memory?after=<seq>      the entries and the compaction
//	POST /v1/projects/{id}/memory                  append an entry
//	POST /v1/projects/{id}/memory/compact          replace entries with a summary
//
// handled is false for every other project route.
func dispatchProjectWorkLog(ctx context.Context, r *http.Request, parts []string, wb ProjectWorkLogBackend) (data any, handled bool, err error) {
	if parts[1] != "claims" && parts[1] != "memory" {
		return nil, false, nil
	}
	log, err := wb.ProjectWorkLog()
	if err != nil {
		return nil, true, err
	}
	m, id := r.Method, parts[0]
	route := parts[1]
	switch {
	case len(parts) == 4 && route == "claims" && parts[3] == "release":
		route = "release"
	case len(parts) == 3 && route == "memory" && parts[2] == "compact":
		route = "compact"
	case len(parts) != 2:
		return nil, false, nil
	}
	switch {
	case route == "claims" && m == http.MethodGet:
		var items []project.WorkItem
		items, err = log.WorkItems(ctx, id)
		data = project.WorkItemsResponse{Items: items}
	case route == "claims" && m == http.MethodPut:
		var req project.WorkItemInput
		if err = decodeJSON(r, &req); err == nil {
			data, err = log.UpsertWorkItem(ctx, id, req)
		}
	case route == "claims" && m == http.MethodPost:
		var req project.WorkClaimRequest
		if err = decodeJSON(r, &req); err == nil {
			data, err = log.ClaimWorkItem(ctx, id, req)
		}
	case route == "release" && m == http.MethodPost:
		var req project.WorkReleaseRequest
		if err = decodeOptionalJSON(r, &req); err == nil {
			data, err = log.ReleaseWorkItem(ctx, id, parts[2], req)
		}
	case route == "memory" && m == http.MethodGet:
		var after uint64
		if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
			if after, err = strconv.ParseUint(raw, 10, 63); err != nil {
				return nil, true, ErrInvalidArg("after must be a sequence number")
			}
		}
		data, err = log.MemoryLog(ctx, id, after)
	case route == "memory" && m == http.MethodPost:
		var req project.MemoryEntryInput
		if err = decodeJSON(r, &req); err == nil {
			data, err = log.AppendMemory(ctx, id, req)
		}
	case route == "compact" && m == http.MethodPost:
		var req project.MemoryCompactRequest
		if err = decodeJSON(r, &req); err == nil {
			err = log.CompactMemory(ctx, id, req)
			data = map[string]bool{"compacted": true}
		}
	default:
		return nil, true, methodNotAllowed(m)
	}
	if err != nil {
		return nil, true, ProjectAPIError(err)
	}
	return data, true, nil
}

// dispatchTeam serves /v1/server/*: this device's connection to a team
// server, admin actions on that server, and the server this app hosts.
func dispatchTeam(ctx context.Context, r *http.Request, path string, tb TeamBackend) (any, error) {
	m := r.Method
	switch path {
	case "/v1/server", "/v1/server/status":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return tb.ServerStatus(ctx)

	case "/v1/server/join":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ServerJoinRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return tb.ServerJoin(ctx, req)

	case "/v1/server/leave":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ServerLeaveRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, err
		}
		return tb.ServerLeave(ctx, req.DeleteReplicas)

	case "/v1/server/invites":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ServerInviteRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, err
		}
		return tb.ServerCreateInvite(ctx, req)

	case "/v1/server/users":
		switch m {
		case http.MethodGet:
			return tb.ServerListUsers(ctx)
		case http.MethodPost:
			var req ServerUserCreateRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, err
			}
			return tb.ServerCreateUser(ctx, req)
		}
		return nil, methodNotAllowed(m)

	case "/v1/server/password":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req ServerPasswordRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, err
		}
		return tb.ServerSetPassword(ctx, req)

	case "/v1/server/devices":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return tb.ServerListDevices(ctx)

	case "/v1/server/host", "/v1/server/host/status":
		if m != http.MethodGet {
			return nil, methodNotAllowed(m)
		}
		return tb.HostServerStatus(ctx)

	case "/v1/server/host/start":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req HostServerStartRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, err
		}
		return tb.HostServerStart(ctx, req)

	case "/v1/server/host/stop":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		return tb.HostServerStop(ctx)
	}

	if strings.HasPrefix(path, "/v1/server/devices/") {
		parts := splitPath(strings.TrimPrefix(path, "/v1/server/devices/"))
		if len(parts) == 1 {
			if m != http.MethodDelete {
				return nil, methodNotAllowed(m)
			}
			return tb.ServerRevokeDevice(ctx, parts[0])
		}
	}
	if strings.HasPrefix(path, "/v1/server/users/") {
		parts := splitPath(strings.TrimPrefix(path, "/v1/server/users/"))
		if len(parts) == 1 {
			if m != http.MethodPatch {
				return nil, methodNotAllowed(m)
			}
			var patch ServerUserPatch
			if err := decodeJSON(r, &patch); err != nil {
				return nil, err
			}
			return tb.ServerUpdateUser(ctx, parts[0], patch)
		}
	}
	return nil, ErrNotFound("unknown endpoint: " + m + " " + path)
}

func writeOK(w http.ResponseWriter, transport string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		writeError(w, transport, ErrInternal(err.Error()))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(Envelope{
		OK:        true,
		Transport: transport,
		Data:      raw,
	})
}

func writeError(w http.ResponseWriter, transport string, err error) {
	var ae *APIError
	if !errors.As(err, &ae) || ae == nil {
		ae = ErrInternal(err.Error())
	}
	status := ae.Status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Envelope{
		OK:        false,
		Transport: transport,
		Error:     ae,
	})
}

func methodNotAllowed(m string) *APIError {
	return &APIError{Status: http.StatusMethodNotAllowed, Code: CodeInvalidArg, Message: "method not allowed: " + m}
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return ErrInvalidArg("request body is required")
	}
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	if err := dec.Decode(dst); err != nil {
		return ErrInvalidArg("invalid JSON body: " + err.Error())
	}
	return nil
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return ErrInvalidArg("read body: " + err.Error())
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return ErrInvalidArg("invalid JSON body: " + err.Error())
	}
	return nil
}

func splitPath(rest string) []string {
	raw := strings.Split(strings.Trim(rest, "/"), "/")
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			out = append(out, unescapePath(p))
		}
	}
	return out
}

func unescapePath(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

func queryBool(q url.Values, key string) bool {
	v := strings.ToLower(strings.TrimSpace(q.Get(key)))
	return v == "1" || v == "true" || v == "yes"
}

func queryInt(q url.Values, key string, def int) int {
	v := strings.TrimSpace(q.Get(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}
