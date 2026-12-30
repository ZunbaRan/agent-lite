package serve

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/control"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
	"agentlite/internal/store"
	"agentlite/internal/thread"
)

// /v2/threads: the caller's own synced threads. A thread belongs to one user;
// to everybody else, admins and co-owners of its project included, it does
// not exist.

const (
	maxImportBody    = 48 << 20
	maxMemberProfile = 256 << 10
	maxHandoffBrief  = 256 << 10
	maxThreadTitle   = 120
)

// handleThreads serves /v2/threads and everything below it.
func (s *Server) handleThreads(w http.ResponseWriter, r *http.Request) {
	id, err := s.authenticate(r)
	if err != nil {
		writeError(w, err)
		return
	}
	data, err := s.dispatchThreads(r, id)
	if err != nil {
		writeError(w, threadAPIError(err))
		return
	}
	writeOK(w, data)
}

func (s *Server) dispatchThreads(r *http.Request, id identity) (any, error) {
	m := r.Method
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v2/threads"), "/")
	switch rest {
	case "":
		switch m {
		case http.MethodGet:
			return s.listThreads(id)
		case http.MethodPost:
			var req control.CreateThreadRequest
			if err := decodeBody(r, &req, true); err != nil {
				return nil, err
			}
			return s.createThread(id, req, thread.Content{}, "", "")
		}
		return nil, methodNotAllowed(m)
	case "import":
		if m != http.MethodPost {
			return nil, methodNotAllowed(m)
		}
		var req control.ImportThreadRequest
		if err := decodeLarge(r, &req, maxImportBody); err != nil {
			return nil, err
		}
		return s.importThread(id, req)
	}

	tid, sub, _ := strings.Cut(rest, "/")
	a, err := s.threads.Actor(id.UID, tid)
	if err != nil {
		return nil, err
	}
	switch {
	case sub == "" && m == http.MethodGet:
		return s.threadInfo(a.Info()), nil
	case sub == "" && m == http.MethodPatch:
		var req control.PatchThreadRequest
		if err := decodeBody(r, &req, false); err != nil {
			return nil, err
		}
		return s.patchThread(id, a, req)
	case sub == "" && m == http.MethodDelete:
		return s.deleteThread(id, tid)
	case sub == "events" && m == http.MethodGet:
		q := r.URL.Query()
		since, _ := strconv.ParseUint(q.Get("since"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		events, last, err := a.Events(since, limit)
		if err != nil {
			return nil, control.ErrInternal(err.Error())
		}
		if events == nil {
			events = []wire.EventEnvelope{}
		}
		return control.ThreadEventsResponse{Events: events, LastSeq: last, Running: a.Info().Running}, nil
	case sub == "input" && m == http.MethodPost:
		var in wire.ThreadInput
		if err := decodeBody(r, &in, false); err != nil {
			return nil, err
		}
		return a.Submit(r.Context(), in)
	case sub == "abort" && m == http.MethodPost:
		if err := a.Abort(); err != nil {
			return nil, control.ErrInternal(err.Error())
		}
		return map[string]any{"aborted": true}, nil
	case sub == "" || sub == "events" || sub == "input" || sub == "abort":
		return nil, methodNotAllowed(m)
	}
	return nil, control.ErrNotFound("no such route: " + r.URL.Path)
}

func (s *Server) threadInfo(t thread.Thread) control.ThreadInfo {
	out := control.ThreadInfo{
		ID: t.ID, Kind: t.Kind, Title: t.Title, AnchorProject: t.AnchorProject,
		SyncMode: t.SyncMode, BoundDevice: t.BoundDevice,
		PromptLayout: t.PromptLayout, PrefixRev: t.PrefixRev,
		LastSeq: t.LastSeq, Running: t.Running, WorkDir: t.WorkDir,
		Model: t.Model, Thinking: t.Thinking,
		ForkedFrom: t.ForkedFrom, ForkedFromTitle: t.ForkedFromTitle,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
	if t.BoundDevice != "" {
		out.DeviceName, _ = s.deviceName(t.UID, t.BoundDevice)
		out.DeviceOnline = s.hub.deviceOnline(t.UID, t.BoundDevice)
	}
	return out
}

func (s *Server) listThreads(id identity) (control.ThreadsResponse, error) {
	list, err := s.threads.List(id.UID)
	if err != nil {
		return control.ThreadsResponse{}, control.ErrInternal(err.Error())
	}
	out := control.ThreadsResponse{Threads: make([]control.ThreadInfo, 0, len(list))}
	for _, t := range list {
		out.Threads = append(out.Threads, s.threadInfo(t))
	}
	return out, nil
}

// anchorThread checks the projects a new thread wants and freezes its prefix.
func (s *Server) anchorThread(id identity, req control.CreateThreadRequest) (pid, rev string, err error) {
	vault := func(p string) error {
		return fmt.Errorf("%w: %s stays on its device, a thread of it cannot be synced", project.ErrVault, p)
	}
	anchor := strings.TrimSpace(req.AnchorProject)
	if strings.EqualFold(strings.TrimSpace(req.AnchorScope), string(project.ScopeIsolated)) {
		return "", "", vault(anchor)
	}
	all := append([]string{}, req.MountedProjects...)
	if anchor != "" {
		all = append(all, anchor)
	}
	if len(all) == 0 {
		return "", "", nil
	}
	ten, release, err := s.tenants.acquire(id.UID)
	if err != nil {
		return "", "", err
	}
	defer release()
	for _, p := range all {
		// Also a vault of this account's own workspace on the server.
		if ten.h.IsVaultProject(p) {
			return "", "", vault(p)
		}
		if _, err := s.shared.Info(actorOf(id), p); err != nil {
			return "", "", err
		}
	}
	if anchor == "" {
		return "", "", nil
	}
	block, err := s.shared.Prefix(actorOf(id), anchor, strings.TrimSpace(req.PrefixRev))
	if err != nil {
		return "", "", err
	}
	return block.ProjectID, block.Rev, nil
}

// checkWorkspace validates what a device said about a thread's folder. The
// path is on the device: the server only shows it to the model.
func checkWorkspace(ws *control.ThreadWorkspace) error {
	if ws == nil {
		return nil
	}
	if len(ws.MemberProfile) > maxMemberProfile {
		return control.ErrInvalidArg("member_profile is too large")
	}
	if ws.MemberProfile != "" && !promptlayer.ContainsMemberProfile(ws.MemberProfile) {
		return control.ErrInvalidArg("member_profile is not a [member_profile] block")
	}
	if want := strings.TrimSpace(ws.MemberProfileSHA256); want != "" {
		sum := sha256.Sum256([]byte(ws.MemberProfile))
		if !strings.EqualFold(want, hex.EncodeToString(sum[:])) {
			return control.ErrInvalidArg("member_profile does not match member_profile_sha256")
		}
	}
	return nil
}

func (s *Server) createThread(id identity, req control.CreateThreadRequest, c thread.Content, from, fromTitle string) (control.ThreadInfo, error) {
	none := control.ThreadInfo{}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	switch kind {
	case "":
		kind = "side"
	case "main", "side", "workbench", "bot":
	default:
		return none, control.ErrInvalidArg("kind must be main, side, workbench or bot")
	}
	mode := strings.ToLower(strings.TrimSpace(req.SyncMode))
	device := strings.TrimSpace(req.BoundDevice)
	switch mode {
	case "", control.SyncModeServer:
		mode = control.SyncModeServer
		if device != "" {
			return none, control.ErrInvalidArg("a server-only thread has no bound device")
		}
	case control.SyncModeDevice:
		if _, ok := s.deviceName(id.UID, device); !ok {
			return none, control.ErrInvalidArg("bound_device must be one of your signed-in devices")
		}
	default:
		return none, control.ErrInvalidArg("sync_mode must be server or device")
	}
	if err := checkWorkspace(req.Workspace); err != nil {
		return none, err
	}
	pid, rev, err := s.anchorThread(id, req)
	if err != nil {
		return none, err
	}
	title := clip(strings.Join(strings.Fields(req.Title), " "), maxThreadTitle)
	if title == "" {
		title = "New " + kind
	}
	t := thread.Thread{
		ID: "T-" + control.NewULID(s.now()), UID: id.UID, Kind: kind, Title: title,
		AnchorProject: pid, PrefixRev: rev, SyncMode: mode, BoundDevice: device,
		PromptLayout: promptlayer.LayoutP2,
		Extra: thread.Extra{
			ForkedFrom: clip(from, 200), ForkedFromTitle: clip(fromTitle, maxThreadTitle),
			Model: strings.TrimSpace(req.Model), Thinking: strings.TrimSpace(req.Thinking),
		},
	}
	if req.Workspace != nil && mode == control.SyncModeDevice {
		t.WorkDir, t.Roots = strings.TrimSpace(req.Workspace.Cwd), req.Workspace.Roots
		c.MemberProfile = req.Workspace.MemberProfile
	}
	if t, err = s.threads.Create(t, c); err != nil {
		return none, control.ErrInternal(err.Error())
	}
	s.notifyUser(id.UID, wire.KindThreads, t.ID, t.LastSeq)
	return s.threadInfo(t), nil
}

func (s *Server) patchThread(id identity, a *thread.Actor, req control.PatchThreadRequest) (control.ThreadInfo, error) {
	none := control.ThreadInfo{}
	cur := a.Info()
	title, device := cur.Title, cur.BoundDevice
	if req.Title != nil {
		if title = clip(strings.Join(strings.Fields(*req.Title), " "), maxThreadTitle); title == "" {
			return none, control.ErrInvalidArg("title cannot be empty")
		}
	}
	rebind := req.BoundDevice != nil && strings.TrimSpace(*req.BoundDevice) != cur.BoundDevice
	if !rebind && req.Workspace != nil {
		// The bound device, and only it, may say which folder it uses.
		if id.DeviceID != cur.BoundDevice {
			return none, control.ErrInvalidArg("only the bound device can set the thread's folder")
		}
		rebind = true
	}
	if rebind {
		if req.BoundDevice != nil {
			device = strings.TrimSpace(*req.BoundDevice)
		}
		switch {
		case cur.Kind == "workbench":
			return none, control.ErrInvalidArg("a workbench stays on its device; hand it off into a new thread instead")
		case cur.SyncMode != control.SyncModeDevice:
			return none, control.ErrInvalidArg("a server-only thread has no bound device")
		case cur.Running:
			return none, control.ErrBusy("the thread is running; stop it before you bind it to another device")
		}
		if _, ok := s.deviceName(id.UID, device); !ok {
			return none, control.ErrInvalidArg("bound_device must be one of your signed-in devices")
		}
		if err := checkWorkspace(req.Workspace); err != nil {
			return none, err
		}
		profile := filepath.Join(s.threads.Dir(cur), thread.MemberProfileFile)
		if req.Workspace != nil && req.Workspace.MemberProfile != "" {
			if err := store.WriteAtomic(profile, []byte(req.Workspace.MemberProfile)); err != nil {
				return none, control.ErrInternal(err.Error())
			}
		} else if err := os.Remove(profile); err != nil && !os.IsNotExist(err) {
			// The old profile names folders of the old device.
			return none, control.ErrInternal(err.Error())
		}
	}
	t, err := s.threads.Update(id.UID, cur.ID, func(t *thread.Thread) {
		t.Title = title
		if rebind {
			t.BoundDevice, t.WorkDir, t.Roots = device, "", nil
			if req.Workspace != nil {
				t.WorkDir, t.Roots = strings.TrimSpace(req.Workspace.Cwd), req.Workspace.Roots
			}
		}
	})
	if err != nil {
		return none, err
	}
	s.notifyUser(id.UID, wire.KindThreads, t.ID, t.LastSeq)
	return s.threadInfo(t), nil
}

func (s *Server) deleteThread(id identity, tid string) (control.DeleteResponse, error) {
	if err := s.threads.Delete(id.UID, tid); err != nil {
		return control.DeleteResponse{}, err
	}
	s.router.Forget(tid)
	if ten, release, err := s.tenants.acquire(id.UID); err == nil {
		if dir, derr := ten.h.SyncedWorkDir(tid); derr == nil {
			_ = os.RemoveAll(dir)
		}
		release()
	}
	s.notifyUser(id.UID, wire.KindThreads, tid, 0)
	return control.DeleteResponse{Deleted: true, ID: tid}, nil
}

// ---------- Import (Promote) ----------

// importThread creates a thread that goes on from a conversation of a device:
// from a brief of it, from its messages, or from its whole session file.
func (s *Server) importThread(id identity, req control.ImportThreadRequest) (control.ThreadInfo, error) {
	brief := strings.TrimSpace(req.HandoffBrief)
	given := 0
	for _, has := range []bool{brief != "", strings.TrimSpace(req.SessionJSONL) != "", len(req.Messages) > 0} {
		if has {
			given++
		}
	}
	if given != 1 {
		return control.ThreadInfo{}, control.ErrInvalidArg("give exactly one of handoff_brief, session_jsonl and messages")
	}
	var c thread.Content
	switch {
	case brief != "":
		if len(brief) > maxHandoffBrief {
			return control.ThreadInfo{}, control.ErrInvalidArg("handoff_brief is too large")
		}
		c.Seed = seedBlock("handoff_brief", "This conversation continues an earlier one. A brief of it:", brief)
		c.Events = []agent.Event{{Kind: agent.TextDelta, Text: "**交接摘要 / Handoff brief**\n\n" + brief}, {Kind: agent.TurnDone}}
	case len(req.Messages) > 0:
		var sb strings.Builder
		for _, m := range req.Messages {
			text := strings.TrimSpace(m.Text)
			if text == "" {
				continue
			}
			switch m.Role {
			case "user":
				c.Events = append(c.Events, agent.Event{Kind: agent.UserInput, Text: text})
			case "assistant":
				c.Events = append(c.Events, agent.Event{Kind: agent.TextDelta, Text: text}, agent.Event{Kind: agent.TurnDone})
			default:
				return control.ThreadInfo{}, control.ErrInvalidArg("role must be user or assistant")
			}
			fmt.Fprintf(&sb, "%s: %s\n\n", m.Role, text)
		}
		if sb.Len() == 0 {
			return control.ThreadInfo{}, control.ErrInvalidArg("the conversation is empty")
		}
		c.Seed = seedBlock("handoff_transcript", "This conversation continues an earlier one. Its messages:", strings.TrimSpace(sb.String()))
	default:
		events, err := s.sessionEvents([]byte(req.SessionJSONL))
		if err != nil {
			return control.ThreadInfo{}, err
		}
		c.Session, c.Events = []byte(req.SessionJSONL), events
	}
	if n := len(c.Events); n > 0 && c.Events[n-1].Kind != agent.TurnDone {
		c.Events = append(c.Events, agent.Event{Kind: agent.TurnDone})
	}
	return s.createThread(id, req.CreateThreadRequest, c, req.ForkedFrom, req.ForkedFromTitle)
}

func seedBlock(tag, intro, body string) string {
	body = strings.ReplaceAll(body, "[/"+tag+"]", "[ /"+tag+"]")
	return "[" + tag + "]\n" + intro + "\n\n" + body + "\n[/" + tag + "]"
}

// sessionEvents turns a pi session file into the events a reader sees.
func (s *Server) sessionEvents(jsonl []byte) ([]agent.Event, error) {
	dir, err := os.MkdirTemp(s.dataDir, "import-")
	if err != nil {
		return nil, control.ErrInternal(err.Error())
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(file, jsonl, 0o600); err != nil {
		return nil, control.ErrInternal(err.Error())
	}
	msgs := pigo.ReadSessionFileMessages(file)
	if len(msgs) == 0 {
		return nil, control.ErrInvalidArg("session_jsonl holds no conversation")
	}
	var out []agent.Event
	for i, m := range msgs {
		if m.Role == "user" {
			// Readers see the user's words, not the context the app added.
			if text := strings.TrimSpace(project.StripInternalBlocks(m.Text)); text != "" {
				out = append(out, agent.Event{Kind: agent.UserInput, Text: text})
			}
			continue
		}
		for n, st := range m.Steps {
			if st.Kind == "think" {
				out = append(out, agent.Event{Kind: agent.ThinkDelta, Text: st.Text})
				continue
			}
			toolID := st.ToolID
			if toolID == "" {
				toolID = fmt.Sprintf("imported-%d-%d", i, n)
			}
			out = append(out,
				agent.Event{Kind: agent.ToolStart, Tool: st.Tool, ToolID: toolID, Args: st.Args},
				agent.Event{Kind: agent.ToolEnd, Tool: st.Tool, ToolID: toolID, Result: st.Result, IsError: st.IsError})
		}
		if m.Text != "" {
			out = append(out, agent.Event{Kind: agent.TextDelta, Text: m.Text})
		}
		out = append(out, agent.Event{Kind: agent.TurnDone})
	}
	return out, nil
}
