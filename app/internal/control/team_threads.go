package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/exec"
	"agentlite/internal/hybrid/link"
	"agentlite/internal/hybrid/remote"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
)

// Synced threads on a device. Every thread is Local Only unless the user
// chooses otherwise; everything here runs only after such a choice, or to
// show the threads the user already synced.

// ---------- Requests ----------

// PromoteSessionRequest continues a Local Only session as a synced thread.
type PromoteSessionRequest struct {
	SessionID string `json:"session_id,omitempty"`
	// Full uploads the whole transcript. Without it only a brief leaves the
	// device.
	Full     bool   `json:"full,omitempty"`
	SyncMode string `json:"sync_mode,omitempty"` // "server" (default) | "device": this device
	Title    string `json:"title,omitempty"`
	Brief    string `json:"brief,omitempty"` // replaces the generated brief
}

// RebindSessionRequest binds a synced session to a device; "" means this one.
type RebindSessionRequest struct {
	DeviceID string `json:"device_id"`
}

// DeviceBindingInfo is one thread this device agreed to run tools for.
type DeviceBindingInfo struct {
	ThreadID string   `json:"thread_id"`
	Kind     string   `json:"kind,omitempty"`
	Cwd      string   `json:"cwd"`
	Roots    []string `json:"roots,omitempty"`
}

// DeviceExecutorStatusResponse describes this device as an executor.
type DeviceExecutorStatusResponse struct {
	Connected     bool                `json:"connected"`      // a server is configured
	LinkConnected bool                `json:"link_connected"` // and reachable right now
	ServerName    string              `json:"server_name,omitempty"`
	DeviceID      string              `json:"device_id,omitempty"`
	DeviceName    string              `json:"device_name,omitempty"`
	RunningCalls  int                 `json:"running_calls"`
	Bindings      []DeviceBindingInfo `json:"bindings"`
}

// DeviceHooks connects a TeamDevice to the program it runs in. They are
// called from other goroutines at any time after AttachWorkspace.
type DeviceHooks struct {
	// CallMCP runs one of the program's own MCP tools for a bound thread.
	CallMCP func(ctx context.Context, b exec.Binding, tool string, args map[string]any) (content string, isError bool, err error)
	// BeforeToolCall is the program's permission guard.
	BeforeToolCall func(b exec.Binding, tool string, args map[string]any) (block bool, reason string)
	// PersonalAdditions renders the user's own catalog for [member_profile].
	PersonalAdditions func(kind string) string
	// OnThreads gets the user's synced threads whenever they may have changed;
	// nil after the device left its server.
	OnThreads func(list []ThreadInfo)
}

// ---------- TeamDevice wiring ----------

// AttachHooks sets the hooks. Call it before AttachWorkspace.
func (h *TeamDevice) AttachHooks(hooks DeviceHooks) {
	h.mu.Lock()
	h.hooks = hooks
	h.mu.Unlock()
}

func (h *TeamDevice) deviceHooks() DeviceHooks {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hooks
}

// Link returns the device's link, or nil while no server is connected.
func (h *TeamDevice) Link() *link.Link {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lnk
}

// Executor returns this device's executor, creating it on first use. It
// starts nothing: calls only arrive over the link.
func (h *TeamDevice) Executor() *exec.LocalExecutor {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.executor == nil {
		h.executor = exec.NewLocalExecutor(exec.ExecutorOptions{
			DataDir: h.dataDir,
			Send: func(f wire.Frame) error {
				l := h.Link()
				if l == nil {
					return link.ErrOffline
				}
				return l.Send(f)
			},
			CallMCP: func(ctx context.Context, b exec.Binding, tool string, args map[string]any) (string, bool, error) {
				if fn := h.deviceHooks().CallMCP; fn != nil {
					return fn(ctx, b, tool, args)
				}
				return "", true, exec.ErrNoSuchTool
			},
			BeforeToolCall: func(b exec.Binding, tool string, args map[string]any) (bool, string) {
				if fn := h.deviceHooks().BeforeToolCall; fn != nil {
					return fn(b, tool, args)
				}
				return false, ""
			},
		})
	}
	return h.executor
}

// DeviceIdentity returns who this device is on its server.
func (h *TeamDevice) DeviceIdentity() ServerDevice {
	cfg := h.loadServerClient()
	return ServerDevice{DeviceID: cfg.DeviceID, UID: cfg.UID, Handle: cfg.Handle, Name: cfg.DeviceName, Current: true}
}

// syncThreads fetches the user's threads for the OnThreads hook.
func (h *TeamDevice) syncThreads(ctx context.Context) {
	fn := h.deviceHooks().OnThreads
	if fn == nil {
		return
	}
	if list, err := h.ListThreads(ctx); err == nil {
		if list == nil {
			list = []ThreadInfo{}
		}
		fn(list)
	}
}

// ---------- REST ----------

func (h *TeamDevice) call(ctx context.Context, method, path string, in, out any) error {
	cli, err := h.teamClient(h.loadServerClient())
	if err != nil {
		return err
	}
	defer cli.Close()
	_, err = cli.Do(ctx, method, path, in, out)
	return err
}

func threadPath(id string, sub ...string) string {
	p := "/v2/threads/" + url.PathEscape(id)
	for _, s := range sub {
		p += "/" + s
	}
	return p
}

// ListThreads returns the user's synced threads.
func (h *TeamDevice) ListThreads(ctx context.Context) ([]ThreadInfo, error) {
	var res ThreadsResponse
	if err := h.call(ctx, http.MethodGet, "/v2/threads", nil, &res); err != nil {
		return nil, err
	}
	return res.Threads, nil
}

// GetThread returns one of the user's synced threads.
func (h *TeamDevice) GetThread(ctx context.Context, id string) (ThreadInfo, error) {
	var res ThreadInfo
	err := h.call(ctx, http.MethodGet, threadPath(id), nil, &res)
	return res, err
}

// RenameThread changes a synced thread's title.
func (h *TeamDevice) RenameThread(ctx context.Context, id, title string) (ThreadInfo, error) {
	var res ThreadInfo
	err := h.call(ctx, http.MethodPatch, threadPath(id), PatchThreadRequest{Title: &title}, &res)
	return res, err
}

// DeleteThread deletes a synced thread everywhere and withdraws this device's
// consent to run its tools. A thread that is already gone is no error.
func (h *TeamDevice) DeleteThread(ctx context.Context, id string) error {
	err := h.call(ctx, http.MethodDelete, threadPath(id), nil, nil)
	var ae *APIError
	if err != nil && !(errors.As(err, &ae) && ae.Status == http.StatusNotFound) {
		return err
	}
	return h.Executor().Unbind(id)
}

// threadAPI implements remote.API over the stored connection.
type threadAPI struct{ h *TeamDevice }

func (a threadAPI) Events(ctx context.Context, id string, since uint64, limit int) ([]wire.EventEnvelope, uint64, bool, error) {
	var res ThreadEventsResponse
	q := "?since=" + strconv.FormatUint(since, 10) + "&limit=" + strconv.Itoa(limit)
	err := a.h.call(ctx, http.MethodGet, threadPath(id, "events")+q, nil, &res)
	return res.Events, res.LastSeq, res.Running, err
}

func (a threadAPI) Input(ctx context.Context, id string, in wire.ThreadInput) (wire.InputAck, error) {
	var ack wire.InputAck
	err := a.h.call(ctx, http.MethodPost, threadPath(id, "input"), in, &ack)
	return ack, err
}

func (a threadAPI) Abort(ctx context.Context, id string) error {
	return a.h.call(ctx, http.MethodPost, threadPath(id, "abort"), nil, nil)
}

func (a threadAPI) Permanent(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false // the server could not be reached
	}
	return ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusTooManyRequests && ae.Status != http.StatusRequestTimeout
}

// ThreadAPI is the REST side of the user's synced threads.
func (h *TeamDevice) ThreadAPI() remote.API { return threadAPI{h} }

// OpenThread returns a backend for a synced thread. threadID may be empty:
// create then makes the thread when the first message is sent.
// onHistory, when set, gets the transcript of an existing thread first.
func (h *TeamDevice) OpenThread(threadID string, create func(ctx context.Context) (string, error), onHistory func([]agent.SessionMessage)) *remote.Backend {
	return remote.New(remote.Options{
		ThreadID: threadID, Create: create, API: h.ThreadAPI(), Link: h.Link, OnHistory: onHistory,
	})
}

// ---------- Creating, promoting, rebinding ----------

// SyncedThreadSpec is what a device knows about a thread it wants synced.
type SyncedThreadSpec struct {
	Kind     string
	Title    string
	SyncMode string
	Projects []string // the anchor first, then the mounts
	WorkDir  string   // "" gives the thread a folder of its own
	Device   string   // "" or this device
	Model    string
	Thinking string
}

// CheckSyncable refuses a thread that touches a vault.
func (h *TeamDevice) CheckSyncable(projects []string) error {
	team := h.Projects()
	if team == nil {
		return nil
	}
	for _, p := range projects {
		if isVault(team.Local(), team.Memory().ResolveProjectAlias(p)) {
			return ErrInvalidArg("保密项目的会话只能留在本机: " + project.ErrVault.Error())
		}
	}
	return nil
}

// threadRequest turns a spec into the server's create request. cwd is the
// folder this device will run the thread's tools in, "" in server mode.
func (h *TeamDevice) threadRequest(spec SyncedThreadSpec) (req CreateThreadRequest, cwd string, err error) {
	team, err := h.connectedTeam()
	if err != nil {
		return req, "", err
	}
	if err := h.CheckSyncable(spec.Projects); err != nil {
		return req, "", err
	}
	req = CreateThreadRequest{Kind: spec.Kind, Title: spec.Title, SyncMode: spec.SyncMode, Model: spec.Model, Thinking: spec.Thinking}
	// Only a Team Project exists on the server. The first one is the anchor.
	replicas := team.Replicas()
	for _, p := range spec.Projects {
		if slug := team.Memory().ResolveProjectAlias(p); slices.Contains(replicas, slug) {
			req.AnchorProject = slug
			break
		}
	}
	switch strings.ToLower(strings.TrimSpace(spec.SyncMode)) {
	case "", SyncModeServer:
		req.SyncMode = SyncModeServer
		return req, "", nil
	case SyncModeDevice, "mac":
		req.SyncMode = SyncModeDevice
	default:
		return req, "", ErrInvalidArg("sync_mode must be server or device")
	}
	req.BoundDevice = h.loadServerClient().DeviceID
	if d := strings.TrimSpace(spec.Device); d != "" && d != req.BoundDevice {
		return req, "", ErrInvalidArg("a session can only be created for this device; bind it to another one afterwards")
	}
	ws, cwd, err := h.threadWorkspace(team, spec.Kind, req.AnchorProject, spec.WorkDir)
	if err != nil {
		return req, "", err
	}
	req.Workspace = ws
	return req, cwd, nil
}

// threadWorkspace describes the folder of a thread bound to this device.
func (h *TeamDevice) threadWorkspace(team *project.Team, kind, anchor, workDir string) (*ThreadWorkspace, string, error) {
	mem := team.Memory()
	cwd := strings.TrimSpace(workDir)
	if cwd == "" {
		dir, err := mem.SessionDir(apps.NewID("synced"))
		if err != nil {
			return nil, "", ErrInternal(err.Error())
		}
		cwd = dir
	}
	if !filepath.IsAbs(cwd) {
		return nil, "", ErrInvalidArg("the working directory must be an absolute path")
	}
	if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
		return nil, "", ErrInvalidArg("no such folder on this device: " + cwd)
	}
	me := team.Me()
	opts := promptlayer.MemberProfileOpts{
		Layout: promptlayer.LayoutP2, Handle: me.Handle, DisplayName: me.DisplayName,
		WorkDir: cwd, UserProfile: mem.StaticUserPrompt(),
	}
	ws := &ThreadWorkspace{Cwd: cwd, Roots: []string{cwd}}
	if anchor != "" {
		if inf, err := team.All().Info(context.Background(), anchor); err == nil {
			opts.Role, opts.ProjectDir = string(inf.MyRole), inf.Dir
			opts.PrivateNotes = team.PrivateNotesPath(anchor)
			for _, f := range mem.ListExternalFolders(anchor) {
				opts.ExternalFolders = append(opts.ExternalFolders, promptlayer.ExternalFolder{Label: f.Label, Path: f.Path})
				ws.Roots = append(ws.Roots, f.Path)
			}
			if inf.Dir != "" {
				ws.Roots = append(ws.Roots, inf.Dir)
			}
		}
	}
	if fn := h.deviceHooks().PersonalAdditions; fn != nil {
		opts.PersonalAdditions = fn(kind)
	}
	ws.MemberProfile = promptlayer.BuildMemberProfile(opts)
	sum := sha256.Sum256([]byte(ws.MemberProfile))
	ws.MemberProfileSHA256 = hex.EncodeToString(sum[:])
	return ws, cwd, nil
}

// bind records the user's consent to run a thread's tools on this device.
func (h *TeamDevice) bind(info ThreadInfo, cwd string, roots []string) error {
	return h.Executor().Bind(exec.Binding{
		ThreadID: info.ID, ServerID: h.loadServerClient().ServerID, Kind: info.Kind, Cwd: cwd, Roots: roots,
	})
}

func (h *TeamDevice) bindNew(ctx context.Context, info ThreadInfo, req CreateThreadRequest, cwd string) (ThreadInfo, error) {
	if info.SyncMode != SyncModeDevice {
		return info, nil
	}
	if err := h.bind(info, cwd, req.Workspace.Roots); err != nil {
		_ = h.DeleteThread(ctx, info.ID)
		return ThreadInfo{}, ErrInternal("bind this device: " + err.Error())
	}
	return info, nil
}

// StartThread creates a synced thread. In device mode it is bound to this
// device: asking for that mode here is the consent.
func (h *TeamDevice) StartThread(ctx context.Context, spec SyncedThreadSpec) (ThreadInfo, error) {
	req, cwd, err := h.threadRequest(spec)
	if err != nil {
		return ThreadInfo{}, err
	}
	var info ThreadInfo
	if err := h.call(ctx, http.MethodPost, "/v2/threads", req, &info); err != nil {
		return ThreadInfo{}, err
	}
	return h.bindNew(ctx, info, req, cwd)
}

// PromoteSource is the Local Only session a synced thread continues.
type PromoteSource struct {
	SyncedThreadSpec
	SessionID   string
	SessionFile string
	Messages    []agent.SessionMessage
}

// Promote continues a Local Only session as a new synced thread. The local
// session stays as it is.
func (h *TeamDevice) Promote(ctx context.Context, req PromoteSessionRequest, src PromoteSource) (ThreadInfo, error) {
	if len(src.Messages) == 0 {
		return ThreadInfo{}, ErrInvalidArg("this session has no messages yet: choose where it runs instead of promoting it")
	}
	spec := src.SyncedThreadSpec
	spec.SyncMode = req.SyncMode
	if t := strings.TrimSpace(req.Title); t != "" {
		spec.Title = t
	}
	create, cwd, err := h.threadRequest(spec)
	if err != nil {
		return ThreadInfo{}, err
	}
	in := ImportThreadRequest{CreateThreadRequest: create, ForkedFrom: src.SessionID, ForkedFromTitle: src.Title}
	if req.Full {
		if raw, rerr := os.ReadFile(src.SessionFile); src.SessionFile != "" && rerr == nil && len(raw) > 0 {
			in.SessionJSONL = string(raw)
		} else {
			for _, m := range src.Messages {
				text := strings.TrimSpace(project.StripInternalBlocks(m.Text))
				if text != "" && (m.Role == "user" || m.Role == "assistant") {
					in.Messages = append(in.Messages, ThreadMessage{Role: m.Role, Text: text})
				}
			}
		}
	} else if in.HandoffBrief = strings.TrimSpace(req.Brief); in.HandoffBrief == "" {
		in.HandoffBrief = BuildHandoffBrief(src.Title, src.Messages)
	}
	var info ThreadInfo
	if err := h.call(ctx, http.MethodPost, "/v2/threads/import", in, &info); err != nil {
		return ThreadInfo{}, err
	}
	return h.bindNew(ctx, info, create, cwd)
}

const (
	briefGoalRunes   = 600
	briefRecentRunes = 700
	briefRecent      = 6
	briefMaxFiles    = 20
)

// BuildHandoffBrief summarizes a conversation without a model: its goal, the
// files it wrote and its last exchanges.
func BuildHandoffBrief(title string, msgs []agent.SessionMessage) string {
	// What the app put around the user's words, such as recalled memory, stays
	// on the device.
	visible := func(m agent.SessionMessage) string {
		return strings.TrimSpace(project.StripInternalBlocks(m.Text))
	}
	cut := func(s string, n int) string {
		if rs := []rune(s); len(rs) > n {
			return string(rs[:n]) + "…"
		}
		return s
	}
	var sb strings.Builder
	if t := strings.TrimSpace(title); t != "" {
		sb.WriteString("Conversation: " + t + "\n")
	}
	for _, m := range msgs {
		if text := visible(m); m.Role == "user" && text != "" {
			sb.WriteString("\n## Goal\n" + cut(text, briefGoalRunes) + "\n")
			break
		}
	}
	var files []string
	for _, m := range msgs {
		for _, st := range m.Steps {
			if st.Kind != "tool" || (st.Tool != "write" && st.Tool != "edit") {
				continue
			}
			if p := jsonString(st.Args, "path"); p != "" && !slices.Contains(files, p) {
				files = append(files, p)
			}
		}
	}
	if len(files) > briefMaxFiles {
		files = files[len(files)-briefMaxFiles:]
	}
	if len(files) > 0 {
		sb.WriteString("\n## Files written (on the original device)\n")
		for _, f := range files {
			sb.WriteString("- " + f + "\n")
		}
	}
	recent := msgs
	if len(recent) > briefRecent {
		recent = recent[len(recent)-briefRecent:]
	}
	sb.WriteString("\n## Where it stands\n")
	for _, m := range recent {
		if text := visible(m); text != "" {
			fmt.Fprintf(&sb, "%s: %s\n", m.Role, cut(text, briefRecentRunes))
		}
	}
	return strings.TrimSpace(sb.String())
}

// RebindThread binds a synced Main or Side thread to a device; "" means this
// one, and is also how this device agrees to a binding made elsewhere.
func (h *TeamDevice) RebindThread(ctx context.Context, threadID, deviceID string) (ThreadInfo, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return ThreadInfo{}, err
	}
	self := h.loadServerClient().DeviceID
	if deviceID = strings.TrimSpace(deviceID); deviceID == "" {
		deviceID = self
	}
	info, err := h.GetThread(ctx, threadID)
	if err != nil {
		return ThreadInfo{}, err
	}
	if info.SyncMode != SyncModeDevice {
		return ThreadInfo{}, ErrInvalidArg("this session runs on the server only and has no device")
	}
	if info.Kind == "workbench" {
		if info.BoundDevice != deviceID || deviceID != self {
			return ThreadInfo{}, ErrInvalidArg("a workbench stays on its device; promote or hand it off into a new session instead")
		}
		if fi, serr := os.Stat(info.WorkDir); serr != nil || !fi.IsDir() {
			return ThreadInfo{}, ErrInvalidArg("the workbench folder does not exist on this device: " + info.WorkDir)
		}
		return info, h.bind(info, info.WorkDir, nil)
	}
	req := PatchThreadRequest{BoundDevice: &deviceID}
	cwd := ""
	if deviceID == self {
		keep := ""
		if b, ok := h.Executor().Binding(threadID); ok {
			keep = b.Cwd
		}
		if req.Workspace, cwd, err = h.threadWorkspace(team, info.Kind, info.AnchorProject, keep); err != nil {
			return ThreadInfo{}, err
		}
	}
	var out ThreadInfo
	if err := h.call(ctx, http.MethodPatch, threadPath(threadID), req, &out); err != nil {
		return ThreadInfo{}, err
	}
	if deviceID != self {
		return out, h.Executor().Unbind(threadID)
	}
	return out, h.bind(out, cwd, req.Workspace.Roots)
}

// BoundHere reports whether this device agreed to run a thread's tools.
func (h *TeamDevice) BoundHere(threadID string) bool {
	_, ok := h.Executor().Binding(threadID)
	return ok
}

// StubSummary is the session list entry of a synced thread.
func StubSummary(t ThreadInfo) SessionSummary {
	kind := t.Kind
	if kind == "main" {
		// The Main Chat of a device is always its own. A synced main thread is
		// one more conversation beside it.
		kind = "side"
	}
	s := SessionSummary{ID: t.ID, Kind: kind, Model: t.Model, Thinking: t.Thinking, CreatedAt: t.CreatedAt}
	if t.LastSeq > 0 {
		s.MsgCount = 1 // it has begun
	}
	ApplyThreadInfo(&s, t)
	return s
}

// ApplyThreadInfo copies what the server says about a thread onto its entry.
func ApplyThreadInfo(s *SessionSummary, t ThreadInfo) {
	s.Title, s.UpdatedAt = t.Title, t.UpdatedAt
	s.Home, s.SyncMode, s.ServerID, s.BoundDevice = HomeServer, t.SyncMode, t.ID, t.BoundDevice
	s.AnchorProject, s.PromptLayout, s.PrefixRev = t.AnchorProject, t.PromptLayout, t.PrefixRev
	s.ForkedFrom, s.ForkedFromTitle = t.ForkedFrom, t.ForkedFromTitle
	if t.WorkDir != "" {
		s.WorkDir = t.WorkDir
	}
	if t.AnchorProject != "" && !slices.Contains(s.MountedProjects, t.AnchorProject) {
		s.Project = t.AnchorProject
		s.MountedProjects = append(s.MountedProjects, t.AnchorProject)
	}
}

// StubGrace is how long a synced entry the server does not list is kept: the
// list may have been read just before the thread was created.
const StubGrace = time.Minute

// ---------- TeamBackend ----------

// errNeedsSessions answers calls that need a session list, which a bare
// TeamDevice does not have.
func errNeedsSessions() error { return ErrUnsupportedHeadless("this needs a session list") }

// PromoteSession is served by the backends that keep sessions.
func (h *TeamDevice) PromoteSession(context.Context, PromoteSessionRequest) (SessionSummary, error) {
	return SessionSummary{}, errNeedsSessions()
}

// RebindSessionDevice takes a thread ID here; Headless and the desktop app
// also accept the ID of the session that shows the thread.
func (h *TeamDevice) RebindSessionDevice(ctx context.Context, sessionID, deviceID string) (SessionSummary, error) {
	info, err := h.RebindThread(ctx, sessionID, deviceID)
	if err != nil {
		return SessionSummary{}, err
	}
	return StubSummary(info), nil
}

// DeviceExecutorStatus describes this device as an executor.
func (h *TeamDevice) DeviceExecutorStatus(context.Context) (DeviceExecutorStatusResponse, error) {
	cfg := h.loadServerClient()
	res := DeviceExecutorStatusResponse{
		Connected: cfg.Connected(), LinkConnected: h.LinkConnected(), ServerName: cfg.ServerName,
		DeviceID: cfg.DeviceID, DeviceName: cfg.DeviceName, Bindings: []DeviceBindingInfo{},
	}
	e := h.Executor()
	res.RunningCalls = e.Running()
	for _, b := range e.Bindings() {
		if b.ServerID == cfg.ServerID {
			res.Bindings = append(res.Bindings, DeviceBindingInfo{ThreadID: b.ThreadID, Kind: b.Kind, Cwd: b.Cwd, Roots: b.Roots})
		}
	}
	return res, nil
}

func (h *TeamDevice) automationsPath(projectID string) (string, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return "", err
	}
	slug := memory.SanitizeSlug(projectID)
	if r := team.Memory().ResolveProjectAlias(projectID); r != "" {
		slug = r
	}
	if slug == "" {
		return "", ErrInvalidArg("project id is required")
	}
	return "/v2/projects/" + url.PathEscape(slug) + "/automations", nil
}

// ListProjectAutomations lists the automations of a Team Project.
func (h *TeamDevice) ListProjectAutomations(ctx context.Context, projectID string) ([]apps.ScheduledTask, error) {
	p, err := h.automationsPath(projectID)
	if err != nil {
		return nil, err
	}
	var res ProjectAutomationsResponse
	err = h.call(ctx, http.MethodGet, p, nil, &res)
	return res.Automations, err
}

// SaveProjectAutomation creates an automation, or changes the one req.ID names.
func (h *TeamDevice) SaveProjectAutomation(ctx context.Context, projectID string, req ProjectAutomationRequest) (apps.ScheduledTask, error) {
	p, err := h.automationsPath(projectID)
	if err != nil {
		return apps.ScheduledTask{}, err
	}
	method := http.MethodPost
	if id := strings.TrimSpace(req.ID); id != "" {
		method, p = http.MethodPatch, p+"/"+url.PathEscape(id)
	}
	var res apps.ScheduledTask
	err = h.call(ctx, method, p, req, &res)
	return res, err
}

// DeleteProjectAutomation deletes an automation.
func (h *TeamDevice) DeleteProjectAutomation(ctx context.Context, projectID, id string) (DeleteResponse, error) {
	p, err := h.automationsPath(projectID)
	if err != nil {
		return DeleteResponse{}, err
	}
	var res DeleteResponse
	err = h.call(ctx, http.MethodDelete, p+"/"+url.PathEscape(strings.TrimSpace(id)), nil, &res)
	return res, err
}

// ---------- Routes ----------

// dispatchSessionTeam serves /v1/sessions/{id}/{promote,device}.
func dispatchSessionTeam(ctx context.Context, r *http.Request, parts []string, tb TeamBackend) (data any, handled bool, err error) {
	if len(parts) != 2 || (parts[1] != "promote" && parts[1] != "device") {
		return nil, false, nil
	}
	if r.Method != http.MethodPost {
		return nil, true, methodNotAllowed(r.Method)
	}
	var out SessionSummary
	if parts[1] == "promote" {
		var req PromoteSessionRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, true, err
		}
		req.SessionID = parts[0]
		out, err = tb.PromoteSession(ctx, req)
	} else {
		var req RebindSessionRequest
		if err := decodeOptionalJSON(r, &req); err != nil {
			return nil, true, err
		}
		out, err = tb.RebindSessionDevice(ctx, parts[0], req.DeviceID)
	}
	if err != nil {
		return nil, true, err
	}
	return out, true, nil
}

// dispatchAutomations serves /v1/projects/{id}/automations[/{sid}].
func dispatchAutomations(ctx context.Context, r *http.Request, parts []string, tb TeamBackend) (data any, handled bool, err error) {
	if len(parts) < 2 || len(parts) > 3 || parts[1] != "automations" {
		return nil, false, nil
	}
	pid, m := parts[0], r.Method
	switch {
	case len(parts) == 2 && m == http.MethodGet:
		list, err := tb.ListProjectAutomations(ctx, pid)
		if err != nil {
			return nil, true, err
		}
		return ProjectAutomationsResponse{Automations: list}, true, nil
	case (len(parts) == 2 && m == http.MethodPost) || (len(parts) == 3 && m == http.MethodPatch):
		var req ProjectAutomationRequest
		if err := decodeJSON(r, &req); err != nil {
			return nil, true, err
		}
		req.ID = ""
		if len(parts) == 3 {
			req.ID = parts[2]
		}
		t, err := tb.SaveProjectAutomation(ctx, pid, req)
		if err != nil {
			return nil, true, err
		}
		return t, true, nil
	case len(parts) == 3 && m == http.MethodDelete:
		res, err := tb.DeleteProjectAutomation(ctx, pid, parts[2])
		if err != nil {
			return nil, true, err
		}
		return res, true, nil
	}
	return nil, true, methodNotAllowed(m)
}
