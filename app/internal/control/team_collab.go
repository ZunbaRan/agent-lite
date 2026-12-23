package control

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/artifact"
	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// Snapshots, forks, proposals and shared deliverables of Team Projects.
//
// A thread never leaves its owner's device: ShareSnapshot builds the snapshot
// here, from the thread's transcript, and sends only the result. Forking goes
// the other way: the snapshot is fetched, a new Local Only thread is made for
// the caller, and the snapshot becomes a quoted block in front of its first
// message.

// ShareSnapshotRequest shares part of one of the caller's own threads.
type ShareSnapshotRequest struct {
	ProjectID string `json:"project_id,omitempty"` // "" is the Team Project the thread belongs to
	SessionID string `json:"session_id,omitempty"` // "" is the active thread
	From      int    `json:"from,omitempty"`       // first message, counted from 1; 0 is the beginning
	To        int    `json:"to,omitempty"`         // last message, inclusive; 0 is the end
	Title     string `json:"title,omitempty"`
	Note      string `json:"note,omitempty"`
	// Artifacts are IDs of deliverables already in the project to refer to.
	Artifacts []string `json:"artifacts,omitempty"`
}

// ForkSnapshotRequest continues a shared snapshot in a new private thread.
type ForkSnapshotRequest struct {
	ProjectID  string `json:"project_id,omitempty"` // "" or "-" looks in every joined project
	SnapshotID string `json:"snapshot_id,omitempty"`
	Title      string `json:"title,omitempty"`
}

// PublishArtifactRequest copies a deliverable into a Team Project: either an
// artifact of the caller's own library or a file.
type PublishArtifactRequest struct {
	ProjectID  string `json:"project_id,omitempty"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Path       string `json:"path,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Title      string `json:"title,omitempty"`
	Note       string `json:"note,omitempty"`
}

// ProjectWriteMode is what becomes of the caller's writes while they are a
// viewer of the project: "propose" (default) or "private".
type ProjectWriteMode struct {
	ProjectID string `json:"project_id,omitempty"`
	Mode      string `json:"mode"`
}

// ThreadSource is one of the caller's threads as ShareThread needs it.
type ThreadSource struct {
	Kind      string // "side" | "workbench" | "main"
	Messages  []agent.SessionMessage
	PrefixRev string
	Projects  []string // everything the thread is anchored to or mounts
}

// SnapshotForkRef is the ForkedFrom value of a thread forked from a snapshot.
func SnapshotForkRef(snapshotID string) string { return snapshotForkPrefix + snapshotID }

const (
	snapshotForkPrefix = "snap:"
	snapshotSeedFile   = "snapshot_seed.txt"
	snapshotSentFile   = "snapshot_seed.sent.txt"
)

// IsSnapshotFork reports whether forkedFrom names a snapshot.
func IsSnapshotFork(forkedFrom string) bool {
	return strings.HasPrefix(strings.TrimSpace(forkedFrom), snapshotForkPrefix)
}

// SaveSnapshotSeed keeps a fork's seed with its thread until the first
// message is sent, so the fork does not depend on the snapshot any more.
func SaveSnapshotSeed(mem *memory.Store, sessionID string, snap project.Snapshot) error {
	dir, err := mem.SessionDir(sessionID)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, snapshotSeedFile), []byte(project.FormatSnapshotSeed(snap)), 0o600)
}

// PendingSnapshotSeed returns the [snapshot_seed] block that goes in front of
// the first message of a forked thread, and "" for every other message. It is
// part of the transcript; the frozen system prefix is not touched.
func PendingSnapshotSeed(mem *memory.Store, sessionID, forkedFrom string, msgCount int) string {
	if mem == nil || msgCount > 0 || !IsSnapshotFork(forkedFrom) {
		return ""
	}
	dir, err := mem.SessionDir(sessionID)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, snapshotSeedFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// TakeSnapshotSeed returns a fork's seed the first time it is asked for, and
// "" from then on. ReturnSnapshotSeed undoes it when the message that carried
// the seed was not sent.
func TakeSnapshotSeed(mem *memory.Store, sessionID, forkedFrom string) string {
	seed := PendingSnapshotSeed(mem, sessionID, forkedFrom, 0)
	if seed == "" {
		return ""
	}
	dir, err := mem.SessionDir(sessionID)
	if err != nil {
		return ""
	}
	if err := os.Rename(filepath.Join(dir, snapshotSeedFile), filepath.Join(dir, snapshotSentFile)); err != nil {
		return "" // it could not be marked as sent, and must not be sent twice
	}
	return seed
}

// ReturnSnapshotSeed makes the next message carry the seed again.
func ReturnSnapshotSeed(mem *memory.Store, sessionID string) {
	if dir, err := mem.SessionDir(sessionID); err == nil {
		_ = os.Rename(filepath.Join(dir, snapshotSentFile), filepath.Join(dir, snapshotSeedFile))
	}
}

// SnapshotForkTitle names a new fork.
func SnapshotForkTitle(snap project.Snapshot) string {
	if t := strings.TrimSpace(snap.Title); t != "" {
		return "↳ " + t
	}
	return "↳ 快照"
}

// ---------- TeamDevice ----------

// vaultLookup resolves a project for the vault check. A project that is
// isolated by its enforced scope or only by its label counts: when in doubt
// nothing is shared.
func vaultLookup(local *project.Local) func(id string) (project.Info, bool) {
	return func(id string) (project.Info, bool) {
		ctx := context.Background()
		inf, err := local.EnforcedInfo(ctx, id)
		if err != nil {
			return project.Info{}, false
		}
		if shown, serr := local.Info(ctx, id); serr == nil && shown.EffScope == project.ScopeIsolated {
			inf.EffScope = project.ScopeIsolated
		}
		return inf, true
	}
}

// BuildThreadSnapshot builds what ShareThread would share, for a preview. The
// second result is the Team Project it goes to.
func (h *TeamDevice) BuildThreadSnapshot(ctx context.Context, req ShareSnapshotRequest, th ThreadSource) (project.Snapshot, string, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return project.Snapshot{}, "", err
	}
	mem := team.Memory()
	var linked []string
	for _, id := range th.Projects {
		if slug := mem.ResolveProjectAlias(id); slug != "" && !slices.Contains(linked, slug) {
			linked = append(linked, slug)
		}
	}
	lookup := vaultLookup(team.Local())
	// The vault rule comes first, whatever project was asked for.
	for _, id := range linked {
		if inf, ok := lookup(id); ok && inf.EffScope == project.ScopeIsolated {
			return project.Snapshot{}, "", ProjectAPIError(project.ErrVault)
		}
	}
	replicas := team.Replicas()
	target := ""
	if id := strings.TrimSpace(req.ProjectID); id != "" && id != "-" {
		if target = mem.ResolveProjectAlias(id); !slices.Contains(linked, target) {
			return project.Snapshot{}, "", ErrInvalidArg("this thread is not linked to project " + id + "; mount the project first")
		}
	} else {
		for _, id := range linked {
			if slices.Contains(replicas, id) {
				target = id
				break
			}
		}
	}
	if target == "" || !slices.Contains(replicas, target) {
		return project.Snapshot{}, "", ErrInvalidArg("this thread is not linked to a joined team project")
	}
	msgs := make([]project.SnapshotSource, 0, len(th.Messages))
	for _, m := range th.Messages {
		src := project.SnapshotSource{Role: m.Role, Text: m.Text, Model: m.Model}
		if m.Timestamp > 0 {
			src.CreatedAt = time.UnixMilli(m.Timestamp)
		}
		for _, st := range m.Steps {
			if st.Kind == "tool" {
				src.Tools = append(src.Tools, project.SnapshotTool{Name: st.Tool, Args: st.Args, IsError: st.IsError})
			}
		}
		msgs = append(msgs, src)
	}
	arts := make([]project.SnapshotArt, 0, len(req.Artifacts))
	for _, id := range req.Artifacts {
		if id = strings.TrimSpace(id); id != "" {
			arts = append(arts, project.SnapshotArt{ID: id})
		}
	}
	kind := strings.ToLower(strings.TrimSpace(th.Kind))
	if kind != "main" && kind != "workbench" {
		kind = "side"
	}
	snap, err := project.BuildSnapshot(msgs, project.SnapshotOptions{
		ProjectID: target, Title: req.Title, Note: req.Note,
		Source: project.SnapshotSrc{Home: "local", Kind: kind}, PrefixRev: th.PrefixRev,
		From: req.From, To: req.To, Projects: linked, Lookup: lookup, Artifacts: arts,
		ProjectDirs: []string{filepath.Join(mem.Root(), "projects", target)},
	})
	return snap, target, ProjectAPIError(err)
}

// ShareThread builds a snapshot of one of the caller's threads and shares it.
func (h *TeamDevice) ShareThread(ctx context.Context, req ShareSnapshotRequest, th ThreadSource) (project.SnapshotMeta, error) {
	snap, target, err := h.BuildThreadSnapshot(ctx, req, th)
	if err != nil {
		return project.SnapshotMeta{}, err
	}
	return h.shareBuilt(ctx, target, snap)
}

func (h *TeamDevice) shareBuilt(ctx context.Context, target string, snap project.Snapshot) (project.SnapshotMeta, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return project.SnapshotMeta{}, err
	}
	meta, err := team.All().ShareSnapshot(ctx, target, snap)
	return meta, ProjectAPIError(err)
}

// ListSnapshots lists the snapshots shared with a Team Project.
func (h *TeamDevice) ListSnapshots(ctx context.Context, projectID string) ([]project.SnapshotMeta, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return nil, err
	}
	list, err := team.All().Snapshots(ctx, projectID)
	return list, ProjectAPIError(err)
}

// GetSnapshot returns one snapshot with its messages.
func (h *TeamDevice) GetSnapshot(ctx context.Context, projectID, snapshotID string) (project.Snapshot, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return project.Snapshot{}, err
	}
	snap, err := team.All().Snapshot(ctx, projectID, snapshotID)
	return snap, ProjectAPIError(err)
}

// FindSnapshot is GetSnapshot that looks in every joined project when no
// project is named.
func (h *TeamDevice) FindSnapshot(ctx context.Context, projectID, snapshotID string) (project.Snapshot, error) {
	if strings.TrimSpace(snapshotID) == "" {
		return project.Snapshot{}, ErrInvalidArg("snapshot id is required")
	}
	if projectID = strings.TrimSpace(projectID); projectID != "" && projectID != "-" {
		return h.GetSnapshot(ctx, projectID, snapshotID)
	}
	team, err := h.connectedTeam()
	if err != nil {
		return project.Snapshot{}, err
	}
	for _, id := range team.Replicas() {
		snap, err := team.All().Snapshot(ctx, id, snapshotID)
		if err == nil {
			return snap, nil
		}
		if errors.Is(err, project.ErrOffline) || errors.Is(err, project.ErrUnauthorized) {
			return project.Snapshot{}, ProjectAPIError(err)
		}
	}
	return project.Snapshot{}, ErrNotFound("snapshot not found in any joined team project: " + snapshotID)
}

// DeleteSnapshot deletes a snapshot (its author or an owner).
func (h *TeamDevice) DeleteSnapshot(ctx context.Context, projectID, snapshotID string) (DeleteResponse, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return DeleteResponse{}, err
	}
	if err := team.All().DeleteSnapshot(ctx, projectID, snapshotID); err != nil {
		return DeleteResponse{}, ProjectAPIError(err)
	}
	return DeleteResponse{Deleted: true, ID: snapshotID}, nil
}

// ShareSnapshot needs a backend that has threads; a TeamDevice has none.
func (h *TeamDevice) ShareSnapshot(context.Context, ShareSnapshotRequest) (project.SnapshotMeta, error) {
	return project.SnapshotMeta{}, ErrUnsupportedHeadless("sharing a snapshot needs the app's threads")
}

// ForkSnapshot needs a backend that has threads; a TeamDevice has none.
func (h *TeamDevice) ForkSnapshot(context.Context, ForkSnapshotRequest) (SessionSummary, error) {
	return SessionSummary{}, ErrUnsupportedHeadless("forking a snapshot needs the app's threads")
}

// ListProposals lists a project's proposals; status "" lists all.
func (h *TeamDevice) ListProposals(ctx context.Context, projectID, status string) ([]project.Proposal, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return nil, err
	}
	list, err := team.All().Proposals(ctx, projectID, status)
	return list, ProjectAPIError(err)
}

// CreateProposal submits a change for review. An empty base hash is filled
// from this device's copy of the file.
func (h *TeamDevice) CreateProposal(ctx context.Context, projectID string, p project.Proposal) (project.Proposal, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return project.Proposal{}, err
	}
	st := team.All()
	if p.BaseHash == "" && p.Op != project.OpAppendNote && p.Op != project.OpAddSource {
		rel := p.Path
		switch p.Op {
		case project.OpUpdateOverview:
			rel = "OVERVIEW.md"
		case project.OpSetRules:
			rel = "AGENTS.md"
		case project.OpWriteSubpage:
			if f, ferr := project.SubpageFile(p.Path); ferr == nil {
				rel = f
			}
		}
		if _, sum, rerr := st.ReadFile(ctx, projectID, rel); rerr == nil {
			p.BaseHash = sum
		}
	}
	out, err := st.Propose(ctx, projectID, p)
	return out, ProjectAPIError(err)
}

// DecideProposal applies ("apply", or "apply_force" over a newer version),
// rejects ("reject") or withdraws ("withdraw") a proposal.
func (h *TeamDevice) DecideProposal(ctx context.Context, projectID, proposalID, decision string) (project.Proposal, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return project.Proposal{}, err
	}
	p, err := team.All().DecideProposal(ctx, projectID, proposalID, decision)
	return p, ProjectAPIError(err)
}

// ListProjectArtifacts lists the shared deliverables of a Team Project.
func (h *TeamDevice) ListProjectArtifacts(ctx context.Context, projectID string) ([]project.Artifact, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return nil, err
	}
	list, err := team.Artifacts(ctx, projectID)
	return list, ProjectAPIError(err)
}

// ReadProjectArtifact downloads a shared deliverable; revision "" is the
// current one.
func (h *TeamDevice) ReadProjectArtifact(ctx context.Context, projectID, artifactID, revision string) ([]byte, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return nil, err
	}
	b, err := team.ArtifactContent(ctx, projectID, artifactID, revision)
	return b, ProjectAPIError(err)
}

// PublishProjectArtifact publishes a file. An artifact of the library needs a
// backend that has one.
func (h *TeamDevice) PublishProjectArtifact(ctx context.Context, req PublishArtifactRequest) (project.Artifact, error) {
	if strings.TrimSpace(req.Path) == "" {
		return project.Artifact{}, ErrUnsupportedHeadless("publishing from the artifact library needs the app")
	}
	return h.PublishFrom(ctx, nil, req)
}

// PublishFrom copies an artifact of lib, or a file, into a Team Project as a
// new shared deliverable. The original stays where it is.
func (h *TeamDevice) PublishFrom(ctx context.Context, lib *artifact.Service, req PublishArtifactRequest) (project.Artifact, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return project.Artifact{}, err
	}
	in := project.ArtifactInput{Kind: strings.TrimSpace(req.Kind), Title: strings.TrimSpace(req.Title), Note: req.Note}
	switch id, path := strings.TrimSpace(req.ArtifactID), strings.TrimSpace(req.Path); {
	case id != "":
		if lib == nil {
			return project.Artifact{}, ErrUnsupportedHeadless("the artifact library is not available")
		}
		a, err := lib.Get(id)
		if err != nil {
			return project.Artifact{}, ErrNotFound("artifact not found: " + id)
		}
		if a.ProjectID != "" {
			if inf, ok := vaultLookup(team.Local())(a.ProjectID); ok && inf.EffScope == project.ScopeIsolated {
				return project.Artifact{}, ProjectAPIError(project.ErrVault)
			}
		}
		if in.Content, err = lib.ReadContent(id); err != nil {
			return project.Artifact{}, ErrInternal(err.Error())
		}
		in.Kind, in.MIME, in.Language = a.Kind, a.MIME, a.Language
		if in.Title == "" {
			in.Title = a.Title
		}
	case path != "":
		data, err := readPublishFile(path)
		if err != nil {
			return project.Artifact{}, err
		}
		in.Content = data
		in.MIME = artifact.DetectMIME(path, data)
		if in.Kind == "" {
			in.Kind = publishKind(path, in.MIME)
		}
		if in.Title == "" {
			in.Title = filepath.Base(path)
		}
	default:
		return project.Artifact{}, ErrInvalidArg("artifact_id or path is required")
	}
	if len(in.Content) > project.MaxArtifactBytes {
		return project.Artifact{}, ErrInvalidArg("the deliverable is too large to share")
	}
	if in.Title == "" {
		in.Title = "未命名交付物"
	}
	out, err := team.PublishArtifact(ctx, req.ProjectID, in)
	return out, ProjectAPIError(err)
}

func readPublishFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrInvalidArg(err.Error())
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, ErrInvalidArg("not a regular file: " + path)
	}
	data, err := io.ReadAll(io.LimitReader(f, project.MaxArtifactBytes+1))
	if err != nil {
		return nil, ErrInvalidArg(err.Error())
	}
	return data, nil
}

func publishKind(path, mime string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown":
		return "markdown"
	case ".html", ".htm":
		return "html"
	case ".svg":
		return "svg"
	case ".mmd", ".mermaid":
		return "mermaid"
	}
	switch {
	case strings.HasPrefix(mime, "image/"):
		return "image"
	case strings.HasPrefix(mime, "text/"):
		return "text"
	}
	return "file"
}

// GetProjectWriteMode returns what becomes of the caller's writes while they
// are a viewer of the project.
func (h *TeamDevice) GetProjectWriteMode(_ context.Context, projectID string) (ProjectWriteMode, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return ProjectWriteMode{}, err
	}
	return ProjectWriteMode{ProjectID: team.Memory().ResolveProjectAlias(projectID), Mode: team.WriteMode(projectID)}, nil
}

// SetProjectWriteMode changes it.
func (h *TeamDevice) SetProjectWriteMode(ctx context.Context, projectID, mode string) (ProjectWriteMode, error) {
	team, err := h.connectedTeam()
	if err != nil {
		return ProjectWriteMode{}, err
	}
	if err := team.SetWriteMode(projectID, strings.ToLower(strings.TrimSpace(mode))); err != nil {
		return ProjectWriteMode{}, ProjectAPIError(err)
	}
	return h.GetProjectWriteMode(ctx, projectID)
}

// ---------- Headless ----------

func (h *Headless) ListSnapshots(ctx context.Context, projectID string) ([]project.SnapshotMeta, error) {
	return h.team.ListSnapshots(ctx, projectID)
}

func (h *Headless) GetSnapshot(ctx context.Context, projectID, snapshotID string) (project.Snapshot, error) {
	return h.team.FindSnapshot(ctx, projectID, snapshotID)
}

func (h *Headless) DeleteSnapshot(ctx context.Context, projectID, snapshotID string) (DeleteResponse, error) {
	return h.team.DeleteSnapshot(ctx, projectID, snapshotID)
}

// ShareSnapshot shares part of one of this workspace's threads.
func (h *Headless) ShareSnapshot(ctx context.Context, req ShareSnapshotRequest) (project.SnapshotMeta, error) {
	h.sessMu.Lock()
	disk := h.loadSessionsLocked()
	h.sessMu.Unlock()
	id := strings.TrimSpace(req.SessionID)
	if id == "" {
		id = disk.ActiveID
	}
	idx := slices.IndexFunc(disk.Sessions, func(r SessionSummary) bool { return r.ID == id })
	if idx < 0 {
		return project.SnapshotMeta{}, ErrNotFound("session not found: " + id)
	}
	rec := disk.Sessions[idx]
	return h.team.ShareThread(ctx, req, ThreadSource{
		Kind: rec.Kind, PrefixRev: rec.PrefixRev, Messages: h.threadMessages(rec), Projects: SessionProjects(rec),
	})
}

// SessionProjects lists every project a thread is anchored to or mounts.
func SessionProjects(rec SessionSummary) []string {
	var out []string
	for _, id := range append([]string{rec.AnchorProject, rec.Project}, rec.MountedProjects...) {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// threadMessages reads a thread's transcript with its tool steps.
func (h *Headless) threadMessages(rec SessionSummary) []agent.SessionMessage {
	if strings.TrimSpace(rec.SessionFile) != "" {
		if msgs := pigo.ReadSessionFileMessages(rec.SessionFile); len(msgs) > 0 {
			return msgs
		}
	}
	h.mu.Lock()
	b := h.sessBackends[rec.ID]
	h.mu.Unlock()
	if sc, ok := b.(agent.SessionController); ok && sc != nil {
		return sc.SessionMessages()
	}
	return nil
}

// ForkSnapshot creates a Local Only thread for the caller, linked to the
// project, that starts from a shared snapshot.
func (h *Headless) ForkSnapshot(ctx context.Context, req ForkSnapshotRequest) (SessionSummary, error) {
	snap, err := h.team.FindSnapshot(ctx, req.ProjectID, strings.TrimSpace(req.SnapshotID))
	if err != nil {
		return SessionSummary{}, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = SnapshotForkTitle(snap)
	}
	rec, err := h.NewSession(ctx, NewSessionRequest{Kind: "side", Title: title, AnchorProject: snap.ProjectID, ForkedFrom: SnapshotForkRef(snap.ID)})
	if err != nil {
		return SessionSummary{}, err
	}
	if err := SaveSnapshotSeed(h.mem, rec.ID, snap); err != nil {
		_, _ = h.DeleteSession(ctx, rec.ID)
		return SessionSummary{}, ErrInternal("keep the snapshot: " + err.Error())
	}
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	disk := h.loadSessionsLocked()
	for i := range disk.Sessions {
		if disk.Sessions[i].ID == rec.ID {
			// The thread belongs to the project; headless still mounts it
			// under the v1 layout, so PromptLayout stays empty.
			disk.Sessions[i].AnchorProject = snap.ProjectID
			disk.Sessions[i].ForkedFromTitle = "@" + strings.TrimPrefix(snap.Author.Handle, "@")
			rec = disk.Sessions[i]
		}
	}
	if err := h.saveSessionsLocked(disk); err != nil {
		return SessionSummary{}, ErrInternal(err.Error())
	}
	return rec, nil
}

func (h *Headless) ListProposals(ctx context.Context, projectID, status string) ([]project.Proposal, error) {
	return h.team.ListProposals(ctx, projectID, status)
}

func (h *Headless) CreateProposal(ctx context.Context, projectID string, p project.Proposal) (project.Proposal, error) {
	return h.team.CreateProposal(ctx, projectID, p)
}

func (h *Headless) DecideProposal(ctx context.Context, projectID, proposalID, decision string) (project.Proposal, error) {
	return h.team.DecideProposal(ctx, projectID, proposalID, decision)
}

func (h *Headless) ListProjectArtifacts(ctx context.Context, projectID string) ([]project.Artifact, error) {
	return h.team.ListProjectArtifacts(ctx, projectID)
}

func (h *Headless) PublishProjectArtifact(ctx context.Context, req PublishArtifactRequest) (project.Artifact, error) {
	if err := h.confinePath("path", req.Path); err != nil {
		return project.Artifact{}, err
	}
	return h.team.PublishFrom(ctx, h.artifacts, req)
}

func (h *Headless) GetProjectWriteMode(ctx context.Context, projectID string) (ProjectWriteMode, error) {
	return h.team.GetProjectWriteMode(ctx, projectID)
}

func (h *Headless) SetProjectWriteMode(ctx context.Context, projectID, mode string) (ProjectWriteMode, error) {
	return h.team.SetProjectWriteMode(ctx, projectID, mode)
}

// ---------- Routes ----------

// dispatchTeamCollab serves /v1/projects/{id}/{snapshots,proposals,artifacts,
// write-mode}. handled is false for every other project route.
func dispatchTeamCollab(ctx context.Context, r *http.Request, parts []string, tb TeamBackend) (data any, handled bool, err error) {
	if len(parts) < 2 {
		return nil, false, nil
	}
	m, id := r.Method, parts[0]
	bad := func() (any, bool, error) { return nil, true, methodNotAllowed(m) }
	done := func(v any, err error) (any, bool, error) {
		if err != nil {
			return nil, true, err
		}
		return v, true, nil
	}
	tail := parts[2:]
	switch parts[1] {
	case "snapshots":
		switch {
		case len(tail) == 0 && m == http.MethodGet:
			list, err := tb.ListSnapshots(ctx, id)
			return done(project.SnapshotsResponse{Snapshots: list}, err)
		case len(tail) == 0 && m == http.MethodPost:
			var req ShareSnapshotRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, true, err
			}
			req.ProjectID = id
			meta, err := tb.ShareSnapshot(ctx, req)
			return done(meta, err)
		case len(tail) == 1 && m == http.MethodGet:
			snap, err := tb.GetSnapshot(ctx, id, tail[0])
			return done(snap, err)
		case len(tail) == 1 && m == http.MethodDelete:
			res, err := tb.DeleteSnapshot(ctx, id, tail[0])
			return done(res, err)
		case len(tail) == 2 && tail[1] == "fork" && m == http.MethodPost:
			var req ForkSnapshotRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, true, err
			}
			req.ProjectID, req.SnapshotID = id, tail[0]
			rec, err := tb.ForkSnapshot(ctx, req)
			return done(rec, err)
		}
		return bad()

	case "proposals":
		switch {
		case len(tail) == 0 && m == http.MethodGet:
			list, err := tb.ListProposals(ctx, id, r.URL.Query().Get("status"))
			return done(project.ProposalsResponse{Proposals: list}, err)
		case len(tail) == 0 && m == http.MethodPost:
			var p project.Proposal
			if err := decodeJSON(r, &p); err != nil {
				return nil, true, err
			}
			out, err := tb.CreateProposal(ctx, id, p)
			return done(out, err)
		case len(tail) == 2 && m == http.MethodPost:
			var req project.ProposalApplyRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, true, err
			}
			decision := tail[1]
			if decision == project.DecisionApply && req.Force {
				decision = project.DecisionApplyForced
			}
			out, err := tb.DecideProposal(ctx, id, tail[0], decision)
			return done(out, err)
		}
		return bad()

	case "artifacts":
		switch {
		case len(tail) == 0 && m == http.MethodGet:
			list, err := tb.ListProjectArtifacts(ctx, id)
			return done(project.ArtifactsResponse{Artifacts: list}, err)
		case len(tail) == 0 && m == http.MethodPost:
			var req PublishArtifactRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			req.ProjectID = id
			out, err := tb.PublishProjectArtifact(ctx, req)
			return done(out, err)
		}
		return bad()

	case "write-mode":
		if len(tail) != 0 {
			return nil, false, nil
		}
		switch m {
		case http.MethodGet:
			out, err := tb.GetProjectWriteMode(ctx, id)
			return done(out, err)
		case http.MethodPost, http.MethodPut:
			var req ProjectWriteMode
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			out, err := tb.SetProjectWriteMode(ctx, id, req.Mode)
			return done(out, err)
		}
		return bad()
	}
	return nil, false, nil
}
