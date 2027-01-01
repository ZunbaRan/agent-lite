package appbuilder

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/artifact"
	"agentlite/internal/lanhub"
	"agentlite/internal/modelbroker"
	"agentlite/internal/pbhost"
)

const (
	MaxAppBlobBytes       = 20 << 20 // 20 MiB per uploaded binary asset
	MaxEmbedDepth         = 6        // supports multi-level loop-free DAG nesting up to 6 levels deep
	MaxEmbedFramesPerRoot = 16       // bounds total embedded iframes per root page session
	MaxCachedEmbedGrants  = 512      // FIFO bound on live minted embed grants
	MaxCachedRootSessions = 128      // FIFO bound on tracked root embed sessions
	restrictedShellCSP    = "default-src 'none'; base-uri 'none'; object-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-src 'self'; frame-ancestors 'self'"
	restrictedFrameCSP    = "default-src 'none'; base-uri 'none'; object-src 'none'; script-src 'self' 'unsafe-inline' blob:; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' data: blob:; worker-src 'self' blob:; connect-src 'self'; frame-src 'self'; frame-ancestors 'self'"
)

var agentMentionRe = regexp.MustCompile(`(?i)@(?:agent\s*lite|agent|ai|助手)`)

// AgentRequestEvent is delivered to the host whenever a user clicks "Send to Agent"
// on a runtime error, leaves an @Agent comment, or triggers ui.requestAgent().
type AgentRequestEvent struct {
	ArtifactID string   `json:"artifact_id"`
	RevisionID string   `json:"revision_id"`
	SessionID  string   `json:"session_id,omitempty"`
	ThreadID   string   `json:"thread_id,omitempty"`
	Author     string   `json:"author,omitempty"`
	Prompt     string   `json:"prompt"`
	Deliver    string   `json:"deliver"` // "draft" | "send"
	ImagePaths []string `json:"image_paths,omitempty"`
}

// ScheduleProposal captures a declarative periodic job requested by a micro-app
// (requiring explicit user confirmation in the host rather than rogue daemons).
type ScheduleProposal struct {
	ID         string    `json:"id"`
	ArtifactID string    `json:"artifact_id"`
	Title      string    `json:"title"`
	Cron       string    `json:"cron"`
	Action     string    `json:"action"`
	CreatedAt  time.Time `json:"created_at"`
}

// AppComment is a lightweight review comment stored on a Builder micro-app.
type AppComment struct {
	ID         string `json:"id"`
	ThreadID   string `json:"thread_id,omitempty"`
	Anchor     string `json:"anchor,omitempty"`
	Label      string `json:"label,omitempty"`
	Status     string `json:"status,omitempty"`
	ArtifactID string `json:"artifact_id"`
	RevisionID string `json:"revision_id"`
	Author     string `json:"author"`
	AuthorKind string `json:"author_kind,omitempty"`
	Text       string `json:"text"`
	CreatedAt  string `json:"created_at"`
}

// PromoteFunc allows the host Shell to install an exported .almod v3 module
// directly into Agent Lite's module registry when the user clicks "固化为桌面模块".
type PromoteFunc func(ctx context.Context, artifactID string, bundle SourceBundle) (ExportModuleResult, error)

// CreateOrUpdateInput creates a new versioned Builder micro-app or appends a new source revision.
type CreateOrUpdateInput struct {
	ArtifactID         string
	ExpectedRevisionID string
	SessionID          string
	ProjectID          string
	SourceEntryID      string
	Author             string
	Note               string
	Bundle             SourceBundle
}

// OpenAppResult describes a live mounted micro-application ready for WebView or browser viewing.
type OpenAppResult struct {
	ArtifactID      string              `json:"artifact_id"`
	RevisionID      string              `json:"revision_id"`
	RevisionNumber  int                 `json:"revision_number"`
	SessionID       string              `json:"session_id,omitempty"`
	ProjectID       string              `json:"project_id,omitempty"`
	UpdatedAt       time.Time           `json:"updated_at,omitempty"`
	IsEmbeddedChild bool                `json:"is_embedded_child,omitempty"`
	AppID           string              `json:"app_id"`
	DataSpaceID     string              `json:"data_space_id"`
	Title           string              `json:"title"`
	Entry           string              `json:"entry"`
	Imports         []string            `json:"imports,omitempty"`
	ViewURL         string              `json:"view_url"`
	FrameURL        string              `json:"frame_url"`
	LANURL          string              `json:"lan_url,omitempty"`
	CompileMs       float64             `json:"compile_ms"`
	Warnings        []CompileDiagnostic `json:"warnings,omitempty"`
}

type mountedApp struct {
	artifactID   string
	sessionID    string
	projectID    string
	updatedAt    time.Time
	ownerToken   string
	shareToken   string
	shareEnabled bool
	shareRole    string // "viewer" | "commenter" | "editor"
	readOnly     bool   // true for untrusted child embed tokens
	dataSpaceID  string
	blobDir          string
	trace            *TraceLog
	commentStore     *builderCommentStore
	commentSubMu     sync.Mutex
	nextCommentSubID int
	commentSubs      map[int]func([]CommentThread)
	mu               sync.Mutex
	bundle           SourceBundle
	compiled         CompileResult
	revID            string
	revNum           int
	proposals        []ScheduleProposal
}

type embedGrant struct {
	token       string
	rootSession string
	app         *mountedApp
	artifactID  string
	dataSpaceID string
	ancestors   []string // runtime ancestor path [rootID, ..., thisChildID]
	role        string   // ceiling: minEmbedRole(parentRole, requestedRole)
	revisionID  string
	title       string
	compiledJS  string
	compiledCSS string
}

// Server hosts the pure-Go Artifacts Builder HTTP + SSE runtime, offline ESM
// `/_runtime/*` pack, reactive SQLite API, Viewer Shell, `embed.render()`, and LAN `/s/<token>`.
type Server struct {
	artSvc   *artifact.Service
	pb       *pbhost.Host
	broker   modelbroker.Broker
	distDir  string
	dataDir  string

	httpSrv  *http.Server
	loopAddr string
	lanAddr  string
	lanLn    net.Listener

	mu                sync.Mutex
	appsByID          map[string]*mountedApp
	appsByToken       map[string]*mountedApp
	appsByShare       map[string]*mountedApp
	embedsByToken     map[string]*embedGrant
	embedTokenOrder   []string
	rootSessionCounts map[string]int
	rootSessionOrder  []string
	dataSpaces        map[string]*DataSpaceEngine
	sseNextID         uint64
	sseHubSubs        map[uint64]func(DBChangeEvent)
	reloadNextID      uint64
	reloadSubs        map[uint64]func(AppReloadEvent)
	projBridge        ProjectBridge
	projSubNextID     uint64
	projSubs          map[uint64]func(ProjectChangeEvent)
	darkModeFn        func() bool
	onAgentReq        func(AgentRequestEvent)
	onPromote         PromoteFunc
	closed            bool
}

type ServerConfig struct {
	ArtifactService *artifact.Service
	PBHost          *pbhost.Host
	ModelBroker     modelbroker.Broker
	ProjectBridge   ProjectBridge
	DistDir         string
	DataDir         string
	DarkModeFunc    func() bool
	OnAgentRequest  func(AgentRequestEvent)
	OnPromote       PromoteFunc
}

func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.ArtifactService == nil {
		return nil, errors.New("appbuilder: ArtifactService is required")
	}
	dist := ResolveBuilderDist(cfg.DistDir)
	dataDir := strings.TrimSpace(cfg.DataDir)
	if dataDir == "" {
		dataDir = filepath.Join(os.TempDir(), "agentlite-appbuilder-data")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}

	pb := cfg.PBHost
	if pb == nil {
		pb = pbhost.NewHost(filepath.Join(dataDir, "pb_data"))
		pb.DisableSubprocess()
	}

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	s := &Server{
		artSvc:            cfg.ArtifactService,
		pb:                pb,
		broker:            cfg.ModelBroker,
		distDir:           dist,
		dataDir:           dataDir,
		loopAddr:          ln.Addr().String(),
		appsByID:          map[string]*mountedApp{},
		appsByToken:       map[string]*mountedApp{},
		appsByShare:       map[string]*mountedApp{},
		embedsByToken:     map[string]*embedGrant{},
		rootSessionCounts: map[string]int{},
		dataSpaces:        map[string]*DataSpaceEngine{},
		sseHubSubs:        map[uint64]func(DBChangeEvent){},
		projBridge:        cfg.ProjectBridge,
		projSubs:          map[uint64]func(ProjectChangeEvent){},
		darkModeFn:        cfg.DarkModeFunc,
		onAgentReq:        cfg.OnAgentRequest,
		onPromote:         cfg.OnPromote,
	}
	s.httpSrv = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	go func() { _ = s.httpSrv.Serve(ln) }()
	return s, nil
}

func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	lanLn := s.lanLn
	s.lanLn = nil
	for _, ds := range s.dataSpaces {
		ds.Close()
	}
	clear(s.dataSpaces)
	clear(s.appsByID)
	clear(s.appsByToken)
	clear(s.appsByShare)
	clear(s.embedsByToken)
	s.embedTokenOrder = nil
	clear(s.rootSessionCounts)
	s.rootSessionOrder = nil
	clear(s.sseHubSubs)
	s.mu.Unlock()
	if lanLn != nil {
		_ = lanLn.Close()
	}
	if s.httpSrv != nil {
		return s.httpSrv.Close()
	}
	return nil
}

func (s *Server) Origin() string  { return "http://" + s.loopAddr }
func (s *Server) DistDir() string { return s.distDir }

func (s *Server) isDark() bool {
	if s.darkModeFn != nil {
		return s.darkModeFn()
	}
	return false
}

func randomToken(bytesLen int) string {
	buf := make([]byte, bytesLen)
	_, _ = rand.Read(buf)
	// Pure lowercase hexadecimal (0-9a-f): zero modulo bias and zero '_' or '-'
	// characters so Markdown/IM auto-linkers never truncate trailing underscores.
	return hex.EncodeToString(buf)
}

func (s *Server) dataSpace(dataSpaceID string) *DataSpaceEngine {
	s.mu.Lock()
	if eng, ok := s.dataSpaces[dataSpaceID]; ok {
		s.mu.Unlock()
		return eng
	}
	eng := NewDataSpaceEngine(s.pb, dataSpaceID)
	s.dataSpaces[dataSpaceID] = eng
	s.mu.Unlock()
	eng.Subscribe(func(ev DBChangeEvent) {
		s.broadcastAllSSE(ev)
	})
	return eng
}

func (s *Server) subscribeAllSSE(fn func(DBChangeEvent)) func() {
	s.mu.Lock()
	s.sseNextID++
	id := s.sseNextID
	s.sseHubSubs[id] = fn
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.sseHubSubs, id)
		s.mu.Unlock()
	}
}

func (s *Server) broadcastAllSSE(ev DBChangeEvent) {
	s.mu.Lock()
	subs := make([]func(DBChangeEvent), 0, len(s.sseHubSubs))
	for _, fn := range s.sseHubSubs {
		subs = append(subs, fn)
	}
	s.mu.Unlock()
	for _, fn := range subs {
		fn(ev)
	}
}

func (s *Server) ensureMounted(ctx context.Context, artifactID string) (*mountedApp, error) {
	id := strings.TrimSpace(artifactID)
	s.mu.Lock()
	existing := s.appsByID[id]
	s.mu.Unlock()
	if existing != nil {
		return existing, nil
	}
	if _, err := s.Open(ctx, id, ""); err != nil {
		return nil, err
	}
	s.mu.Lock()
	m := s.appsByID[id]
	s.mu.Unlock()
	if m == nil {
		return nil, artifact.ErrNotFound
	}
	return m, nil
}

// DataSpace returns the isolated reactive SQLite engine for dataSpaceID.
func (s *Server) DataSpace(dataSpaceID string) *DataSpaceEngine {
	return s.dataSpace(dataSpaceID)
}

// CreateOrUpdate compiles the TSX bundle first (rejecting broken syntax/imports
// with structured diagnostics before mutating state), persists an immutable
// Artifact Revision, and mounts or hot-updates the live Viewer Shell while
// keeping the app's SQLite DataSpaceID intact!
func (s *Server) CreateOrUpdate(ctx context.Context, in CreateOrUpdateInput) (OpenAppResult, *CompileResult, error) {
	var existingDataSpace, existingAppID, existingTitle, headRev string
	if strings.TrimSpace(in.ArtifactID) != "" {
		art, err := s.artSvc.Get(in.ArtifactID)
		if err != nil {
			return OpenAppResult{}, nil, err
		}
		headRev = art.HeadRevisionID
		existingTitle = art.Title
		if raw, rerr := s.artSvc.ReadContent(art.ID, art.HeadRevisionID); rerr == nil {
			if prev, perr := ParseSourceBundle(raw, art.Title, art.ID, ""); perr == nil {
				existingDataSpace = prev.DataSpaceID
				existingAppID = prev.AppID
			}
		}
	}

	fallbackScope := firstNonEmpty(in.ProjectID, "local")
	if strings.TrimSpace(in.Bundle.DataSpaceID) == "" {
		if existingDataSpace != "" {
			in.Bundle.DataSpaceID = existingDataSpace
		} else {
			seed := firstNonEmpty(in.Bundle.AppID, in.ArtifactID, in.Bundle.Title, "app")
			in.Bundle.DataSpaceID = DefaultDataSpaceID(fallbackScope, seed)
		}
	}

	norm, err := in.Bundle.Normalized(existingTitle, existingAppID, in.Bundle.DataSpaceID)
	if err != nil {
		return OpenAppResult{}, nil, err
	}

	// Gate 1: Compile TSX in-memory BEFORE persisting revision so compile errors return immediately!
	comp := CompileBundle(norm, s.distDir)
	if !comp.OK {
		return OpenAppResult{}, &comp, fmt.Errorf("TSX compilation failed:\n%s", comp.FormatErrors())
	}

	rawBundle, err := norm.MarshalCanonical()
	if err != nil {
		return OpenAppResult{}, nil, err
	}

	var art artifact.Artifact
	if strings.TrimSpace(in.ArtifactID) == "" {
		art, err = s.artSvc.Create(artifact.CreateInput{
			Kind:          ArtifactKindApp,
			Title:         norm.Title,
			MIME:          BundleMIME,
			Language:      "tsx",
			SessionID:     in.SessionID,
			ProjectID:     in.ProjectID,
			SourceEntryID: in.SourceEntryID,
			Author:        firstNonEmpty(in.Author, "assistant"),
			Note:          firstNonEmpty(in.Note, "Create micro-app"),
			Content:       rawBundle,
		})
	} else {
		exp := firstNonEmpty(in.ExpectedRevisionID, headRev)
		art, err = s.artSvc.Update(artifact.UpdateInput{
			ArtifactID:         in.ArtifactID,
			ExpectedRevisionID: exp,
			Author:             firstNonEmpty(in.Author, "assistant"),
			Note:               firstNonEmpty(in.Note, "Update micro-app"),
			Content:            rawBundle,
		})
	}
	if err != nil {
		return OpenAppResult{}, nil, err
	}

	res, err := s.mountArtifactRevision(ctx, art, art.HeadRevisionID, &norm, &comp)
	return res, &comp, err
}

// Open mounts an existing Artifact (at revisionID or head) and returns its live Viewer URL.
func (s *Server) Open(ctx context.Context, artifactID, revisionID string) (OpenAppResult, error) {
	art, err := s.artSvc.Get(artifactID)
	if err != nil {
		return OpenAppResult{}, err
	}
	targetRev := firstNonEmpty(revisionID, art.HeadRevisionID)
	return s.mountArtifactRevision(ctx, art, targetRev, nil, nil)
}

func (s *Server) mountArtifactRevision(ctx context.Context, art artifact.Artifact, revID string, preNorm *SourceBundle, preComp *CompileResult) (OpenAppResult, error) {
	var norm SourceBundle
	if preNorm != nil {
		norm = *preNorm
	} else {
		raw, err := s.artSvc.ReadContent(art.ID, revID)
		if err != nil {
			return OpenAppResult{}, err
		}
		norm, err = ParseSourceBundle(raw, art.Title, art.ID, DefaultDataSpaceID(firstNonEmpty(art.ProjectID, "local"), art.ID))
		if err != nil {
			return OpenAppResult{}, err
		}
	}

	var comp CompileResult
	if preComp != nil {
		comp = *preComp
	} else {
		comp = CompileBundle(norm, s.distDir)
		if !comp.OK {
			return OpenAppResult{}, fmt.Errorf("TSX compilation failed:\n%s", comp.FormatErrors())
		}
	}

	revNum := 1
	if revs, verr := s.artSvc.Versions(art.ID); verr == nil {
		for _, r := range revs {
			if r.ID == revID {
				revNum = r.Number
				break
			}
		}
	}

	ds := s.dataSpace(norm.DataSpaceID)
	_ = ds.EnsureCollections(ctx, norm.Collections)

	var (
		prevRevID string
		shareOn   bool
		shareTok  string
		ownerTok  string
	)

	s.mu.Lock()
	m, exists := s.appsByID[art.ID]
	if !exists {
		blobDir := filepath.Join(s.dataDir, "blobs", NormalizeSlug(norm.DataSpaceID, art.ID))
		_ = os.MkdirAll(blobDir, 0o700)
		m = &mountedApp{
			artifactID:   art.ID,
			sessionID:    art.SessionID,
			projectID:    art.ProjectID,
			updatedAt:    art.UpdatedAt,
			ownerToken:   randomToken(20),
			shareToken:   randomToken(16),
			shareRole:    "editor",
			dataSpaceID:  norm.DataSpaceID,
			blobDir:      blobDir,
			trace:        NewTraceLog(),
			commentStore: newBuilderCommentStore(s.dataDir, art.ID),
			bundle:       norm,
			compiled:     comp,
			revID:        revID,
			revNum:       revNum,
		}
		s.appsByID[art.ID] = m
		s.appsByToken[m.ownerToken] = m
		s.appsByShare[m.shareToken] = m
		shareTok = m.shareToken
		ownerTok = m.ownerToken
	} else {
		// Enforce strict lock ordering s.mu -> m.mu while mutating mountedApp fields.
		m.mu.Lock()
		m.dataSpaceID = norm.DataSpaceID
		if art.SessionID != "" {
			m.sessionID = art.SessionID
		}
		if art.ProjectID != "" {
			m.projectID = art.ProjectID
		}
		if !art.UpdatedAt.IsZero() {
			m.updatedAt = art.UpdatedAt
		}
		prevRevID = m.revID
		m.bundle = norm
		m.compiled = comp
		m.revID = revID
		m.revNum = revNum
		shareOn = m.shareEnabled
		shareTok = m.shareToken
		ownerTok = m.ownerToken
		m.mu.Unlock()

		// Swap immutable *embedGrant snapshots pointing at this child app under s.mu.Lock().
		if prevRevID != "" && prevRevID != revID {
			for tok, eg := range s.embedsByToken {
				if eg != nil && eg.artifactID == art.ID {
					cp := *eg
					cp.dataSpaceID = norm.DataSpaceID
					cp.revisionID = revID
					cp.title = norm.Title
					cp.compiledJS = comp.JS
					cp.compiledCSS = comp.CSS
					s.embedsByToken[tok] = &cp
				}
			}
		}
	}
	s.mu.Unlock()

	// Broadcast hot-reload to open Viewer Shells outside locks.
	if exists && prevRevID != "" && prevRevID != revID {
		s.broadcastReload(AppReloadEvent{
			ArtifactID:     art.ID,
			RevisionID:     revID,
			RevisionNumber: revNum,
		})
	}

	m.trace.Append(TraceEvent{
		Kind:       "compile",
		Target:     norm.Entry,
		Summary:    fmt.Sprintf("Compiled v%d (%d files, imports: %s)", revNum, len(norm.Files), strings.Join(comp.Imports, ",")),
		DurationMs: comp.DurationMs,
		RevisionID: revID,
		Provenance: norm.Provenance,
	})

	lanURL := ""
	if shareOn {
		lanURL = s.lanShareURL(shareTok)
	}

	return OpenAppResult{
		ArtifactID:     art.ID,
		RevisionID:     revID,
		RevisionNumber: revNum,
		SessionID:      art.SessionID,
		ProjectID:      art.ProjectID,
		UpdatedAt:      art.UpdatedAt,
		AppID:          norm.AppID,
		DataSpaceID:    norm.DataSpaceID,
		Title:          norm.Title,
		Entry:          norm.Entry,
		Imports:        comp.Imports,
		ViewURL:        s.Origin() + "/app/" + ownerTok,
		FrameURL:       s.Origin() + "/app/" + ownerTok + "/frame",
		LANURL:         lanURL,
		CompileMs:      comp.DurationMs,
		Warnings:       comp.Warnings,
	}, nil
}

// EnableLANShare binds a LAN listener on 0.0.0.0:0 on demand and enables `/s/<shareToken>`.
func (s *Server) EnableLANShare(artifactID string, enabled bool, role string, resetToken bool) (string, error) {
	m, err := s.ensureMounted(context.Background(), artifactID)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if enabled && s.lanLn == nil && !s.closed {
		ln, err := net.Listen("tcp4", "0.0.0.0:0")
		if err != nil {
			s.mu.Unlock()
			return "", err
		}
		s.lanLn = ln
		s.lanAddr = ln.Addr().String()
		go func() { _ = s.httpSrv.Serve(ln) }()
	}
	m.mu.Lock()
	if resetToken {
		delete(s.appsByShare, m.shareToken)
		m.shareToken = randomToken(18)
		s.appsByShare[m.shareToken] = m
	}
	m.shareEnabled = enabled
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "viewer", "editor", "commenter":
		m.shareRole = strings.ToLower(strings.TrimSpace(role))
	default:
		if m.shareRole == "" {
			m.shareRole = "editor"
		}
	}
	tok := m.shareToken
	m.mu.Unlock()
	s.mu.Unlock()

	if !enabled {
		return "", nil
	}
	return s.lanShareURL(tok), nil
}

func (s *Server) lanShareURL(shareToken string) string {
	s.mu.Lock()
	addr := s.lanAddr
	s.mu.Unlock()
	if addr == "" {
		return s.Origin() + "/s/" + shareToken
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return s.Origin() + "/s/" + shareToken
	}
	ips := lanhub.DetectLANIPv4s()
	host := "127.0.0.1"
	if len(ips) > 0 {
		host = ips[0]
	}
	return fmt.Sprintf("http://%s:%s/s/%s", host, port, shareToken)
}

// TraceEvents returns recorded operation & data-lineage events for an artifact.
func (s *Server) TraceEvents(artifactID string) ([]TraceEvent, []ProvenanceSource, error) {
	m, err := s.ensureMounted(context.Background(), artifactID)
	if err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	prov := append([]ProvenanceSource(nil), m.bundle.Provenance...)
	m.mu.Unlock()
	return m.trace.Snapshot(0), prov, nil
}

// BundleForArtifact parses the current (or specific revision) SourceBundle of artifactID.
func (s *Server) BundleForArtifact(artifactID, revisionID string) (SourceBundle, artifact.Artifact, error) {
	art, err := s.artSvc.Get(artifactID)
	if err != nil {
		return SourceBundle{}, artifact.Artifact{}, err
	}
	raw, err := s.artSvc.ReadContent(art.ID, firstNonEmpty(revisionID, art.HeadRevisionID))
	if err != nil {
		return SourceBundle{}, artifact.Artifact{}, err
	}
	b, err := ParseSourceBundle(raw, art.Title, art.ID, DefaultDataSpaceID(firstNonEmpty(art.ProjectID, "local"), art.ID))
	return b, art, err
}

// LANShareStatus reports the active LAN sharing state of a Builder micro-app.
type LANShareStatus struct {
	Enabled  bool   `json:"enabled"`
	URL      string `json:"url,omitempty"`
	LocalURL string `json:"local_url,omitempty"`
	Role     string `json:"role"`
}

// GetLANShare returns the current LAN sharing status for artifactID.
func (s *Server) GetLANShare(artifactID string) (LANShareStatus, error) {
	m, err := s.ensureMounted(context.Background(), artifactID)
	if err != nil {
		return LANShareStatus{}, err
	}
	m.mu.Lock()
	on := m.shareEnabled
	tok := m.shareToken
	role := m.shareRole
	m.mu.Unlock()
	st := LANShareStatus{
		Enabled:  on,
		LocalURL: s.Origin() + "/s/" + tok,
		Role:     firstNonEmpty(role, "commenter"),
	}
	if on {
		st.URL = s.lanShareURL(tok)
	}
	return st, nil
}

func (s *Server) snapshotOpenResult(m *mountedApp) OpenAppResult {
	m.mu.Lock()
	shareOn := m.shareEnabled
	shareTok := m.shareToken
	ownerTok := m.ownerToken
	res := OpenAppResult{
		ArtifactID:     m.artifactID,
		RevisionID:     m.revID,
		RevisionNumber: m.revNum,
		SessionID:      m.sessionID,
		ProjectID:      m.projectID,
		UpdatedAt:      m.updatedAt,
		AppID:          m.bundle.AppID,
		DataSpaceID:    m.dataSpaceID,
		Title:          m.bundle.Title,
		Entry:          m.bundle.Entry,
		Imports:        append([]string(nil), m.compiled.Imports...),
		ViewURL:        s.Origin() + "/app/" + ownerTok,
		FrameURL:       s.Origin() + "/app/" + ownerTok + "/frame",
		CompileMs:      m.compiled.DurationMs,
		Warnings:       append([]CompileDiagnostic(nil), m.compiled.Warnings...),
	}
	m.mu.Unlock()
	if shareOn {
		res.LANURL = s.lanShareURL(shareTok)
	}
	return res
}

// GetOpen returns the mounted micro-app summary for artifactID if currently mounted.
func (s *Server) GetOpen(artifactID string) (OpenAppResult, bool) {
	s.mu.Lock()
	m := s.appsByID[strings.TrimSpace(artifactID)]
	s.mu.Unlock()
	if m == nil {
		return OpenAppResult{}, false
	}
	return s.snapshotOpenResult(m), true
}

// ListOpen returns all currently mounted micro-apps with top-level apps first (newest UpdatedAt first),
// marking sub-artifacts referenced via embed.render() by another mounted app with IsEmbeddedChild=true.
func (s *Server) ListOpen() []OpenAppResult {
	s.mu.Lock()
	apps := make([]*mountedApp, 0, len(s.appsByID))
	for _, m := range s.appsByID {
		apps = append(apps, m)
	}
	s.mu.Unlock()

	type appWithSrc struct {
		res OpenAppResult
		src string
	}
	items := make([]appWithSrc, 0, len(apps))
	for _, m := range apps {
		m.mu.Lock()
		var sb strings.Builder
		for _, code := range m.bundle.Files {
			if strings.Contains(code, "embed") {
				sb.WriteString(code)
				sb.WriteByte('\n')
			}
		}
		m.mu.Unlock()
		items = append(items, appWithSrc{res: s.snapshotOpenResult(m), src: sb.String()})
	}
	embeddedSet := map[string]bool{}
	for i := range items {
		id := items[i].res.ArtifactID
		if id == "" {
			continue
		}
		for j := range items {
			if i != j && strings.Contains(items[j].src, id) {
				embeddedSet[id] = true
				break
			}
		}
	}
	out := make([]OpenAppResult, 0, len(items))
	for _, it := range items {
		it.res.IsEmbeddedChild = embeddedSet[it.res.ArtifactID]
		out = append(out, it.res)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsEmbeddedChild != out[j].IsEmbeddedChild {
			return !out[i].IsEmbeddedChild
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		if out[i].Title != out[j].Title {
			return out[i].Title < out[j].Title
		}
		return out[i].ArtifactID < out[j].ArtifactID
	})
	return out
}

// DeleteArtifact unmounts and permanently deletes a Builder micro-app artifact.
func (s *Server) DeleteArtifact(artifactID string) error {
	id := strings.TrimSpace(artifactID)
	if id == "" {
		return artifact.ErrNotFound
	}
	s.mu.Lock()
	if m := s.appsByID[id]; m != nil {
		delete(s.appsByID, id)
		delete(s.appsByToken, m.ownerToken)
		delete(s.appsByShare, m.shareToken)
	}
	for tok, eg := range s.embedsByToken {
		if eg != nil && eg.artifactID == id {
			delete(s.embedsByToken, tok)
		}
	}
	s.mu.Unlock()
	return s.artSvc.Delete(id)
}

// ListArtifacts queries persisted Builder micro-app artifacts (`kind == "app"`).
func (s *Server) ListArtifacts(sessionID, projectID, query string) ([]artifact.Artifact, error) {
	return s.artSvc.List(artifact.ListFilter{
		SessionID: strings.TrimSpace(sessionID),
		ProjectID: strings.TrimSpace(projectID),
		Kind:      ArtifactKindApp,
		Query:     strings.TrimSpace(query),
	})
}

// Versions returns all immutable source revisions for artifactID (newest first).
func (s *Server) Versions(artifactID string) ([]artifact.Revision, error) {
	return s.artSvc.Versions(strings.TrimSpace(artifactID))
}

// RestoreRevision non-destructively creates a new head revision restoring targetRevisionID's
// source code while preserving the active SQLite DataSpaceID.
func (s *Server) RestoreRevision(ctx context.Context, artifactID, targetRevisionID string) (OpenAppResult, error) {
	art, err := s.artSvc.Get(strings.TrimSpace(artifactID))
	if err != nil {
		return OpenAppResult{}, err
	}
	restored, err := s.artSvc.Restore(art.ID, strings.TrimSpace(targetRevisionID), art.HeadRevisionID)
	if err != nil {
		return OpenAppResult{}, err
	}
	return s.mountArtifactRevision(ctx, restored, restored.HeadRevisionID, nil, nil)
}

// PromoteToModule exports artifactID as a standalone zero-CDN `.almod v3` module,
// migrates its SQLite DataSpace rows & KV entries into the promoted module's AppKit
// namespace, and invokes the host OnPromote installer hook when wired.
func (s *Server) PromoteToModule(ctx context.Context, artifactID string) (ExportModuleResult, error) {
	m, err := s.ensureMounted(ctx, artifactID)
	if err != nil {
		return ExportModuleResult{}, err
	}
	m.mu.Lock()
	bundle := m.bundle
	dsID := m.dataSpaceID
	m.mu.Unlock()

	var res ExportModuleResult
	if s.onPromote != nil {
		res, err = s.onPromote(ctx, artifactID, bundle)
	} else {
		outDir := filepath.Join(s.dataDir, "exported_modules", bundle.AppID)
		arcPath := filepath.Join(s.dataDir, "exported_modules", bundle.AppID+"-1.0.0.almod")
		res, err = ExportBundleToModuleDir(bundle, s.distDir, outDir, arcPath)
	}
	if err != nil {
		return ExportModuleResult{}, err
	}
	if ds := s.dataSpace(dsID); ds != nil && res.ModuleID != "" {
		_ = ds.CopyToAppStorage(ctx, res.ModuleID)
	}
	return res, nil
}

// DiffHumanReadable computes a clean file-by-file unified diff across two app revisions.
func (s *Server) DiffHumanReadable(artifactID, fromRevID, toRevID string) (string, error) {
	bFrom, _, err := s.BundleForArtifact(artifactID, fromRevID)
	if err != nil {
		return "", err
	}
	bTo, _, err := s.BundleForArtifact(artifactID, toRevID)
	if err != nil {
		return "", err
	}
	tFrom := bFrom.RenderDiffText()
	tTo := bTo.RenderDiffText()
	if tFrom == tTo {
		return "", nil
	}
	return simpleUnifiedDiff(fromRevID, toRevID, tFrom, tTo), nil
}

// ---------- HTTP Routing ----------

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")

	p := r.URL.Path

	// 1. Offline ESM Runtime Modules (`/_runtime/*.mjs`) & Shared Studio Comment Rail (`/_lan/*`)
	if strings.HasPrefix(p, "/_lan/") {
		if lanhub.ServeSharedAsset(w, r, strings.TrimPrefix(p, "/")) {
			return
		}
		http.NotFound(w, r)
		return
	}
	if p == "/favicon.ico" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if p == "/api/v1/agent/status" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"agent_name": "Agent"})
		return
	}
	if strings.HasPrefix(p, "/_runtime/") {
		name := strings.TrimPrefix(p, "/_runtime/")
		raw, ok := ReadRuntimeAsset(s.distDir, name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		if name == "builder-sdk.mjs" {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=86400")
		}
		_, _ = w.Write(raw)
		return
	}

	// 2. Owner Viewer Shell & Frame (`/app/<ownerToken>` & `/app/<ownerToken>/frame`)
	if strings.HasPrefix(p, "/app/") {
		rest := strings.TrimPrefix(p, "/app/")
		parts := strings.SplitN(rest, "/", 2)
		tok := parts[0]
		m, isGuest, role := s.lookupAccess(tok)
		if m == nil {
			http.Error(w, "app session expired or not found", http.StatusNotFound)
			return
		}
		if len(parts) == 2 && parts[1] == "frame" {
			s.serveAppFrame(w, r, m, tok, 0)
			return
		}
		w.Header().Set("Content-Security-Policy", restrictedShellCSP)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		m.mu.Lock()
		title := m.bundle.Title
		m.mu.Unlock()
		framePath := "/app/" + tok + "/frame"
		if isGuest {
			framePath = "/s/" + tok + "/frame"
		}
		nativeHost := r.URL.Query().Get("host") == "native"
		_, _ = io.WriteString(w, RenderViewerShellHTML(title, tok, "/_api/apps/"+tok, framePath, isGuest, role, s.isDark(), nativeHost))
		return
	}

	// 3. LAN Guest Share (`/s/<shareToken>` & `/s/<shareToken>/frame`)
	if strings.HasPrefix(p, "/s/") {
		rest := strings.TrimPrefix(p, "/s/")
		parts := strings.SplitN(rest, "/", 2)
		shareTok := parts[0]
		s.mu.Lock()
		m := s.appsByShare[shareTok]
		s.mu.Unlock()
		if m == nil {
			http.NotFound(w, r)
			return
		}
		m.mu.Lock()
		on := m.shareEnabled
		role := m.shareRole
		title := m.bundle.Title
		m.mu.Unlock()
		if !on {
			http.Error(w, "LAN sharing is disabled for this micro-app", http.StatusForbidden)
			return
		}
		if len(parts) == 2 && parts[1] == "frame" {
			s.serveAppFrame(w, r, m, shareTok, 0)
			return
		}
		w.Header().Set("Content-Security-Policy", restrictedShellCSP)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, RenderViewerShellHTML(title, shareTok, "/_api/apps/"+shareTok, "/s/"+shareTok+"/frame", true, role, s.isDark()))
		return
	}

	// 4. Server-Minted Multi-Level Loop-Free Sub-Artifact Frames (`/embed/<embedGrantToken>`)
	if strings.HasPrefix(p, "/embed/") {
		tok := strings.TrimPrefix(p, "/embed/")
		s.mu.Lock()
		eg := s.embedsByToken[tok]
		s.mu.Unlock()
		if eg == nil || eg.app == nil {
			http.Error(w, "unauthorized embed: server-minted embed ticket required via embed.render()", http.StatusUnauthorized)
			return
		}
		eg.app.mu.Lock()
		egProjID := eg.app.projectID
		eg.app.mu.Unlock()
		w.Header().Set("Content-Security-Policy", restrictedFrameCSP)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, RenderAppFrameHTMLWithMeta(eg.title, eg.token, "/_api/apps/"+eg.token, eg.compiledJS, eg.compiledCSS, AppFrameBootstrap{
			ArtifactID:     eg.artifactID,
			DataSpaceID:    eg.dataSpaceID,
			ProjectID:      egProjID,
			Role:           eg.role,
			EmbedDepth:     max(1, len(eg.ancestors)-1),
			EmbedAncestors: eg.ancestors,
			IsEmbed:        true,
			RootSession:    eg.rootSession,
		}, s.isDark()))
		return
	}

	// 5. Scoped App APIs (`/_api/apps/<token>/...`)
	if strings.HasPrefix(p, "/_api/apps/") {
		rest := strings.TrimPrefix(p, "/_api/apps/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) < 2 {
			http.NotFound(w, r)
			return
		}
		urlTok := parts[0]
		actionPath := "/" + parts[1]
		s.handleAppAPI(w, r, urlTok, actionPath)
		return
	}

	http.NotFound(w, r)
}

func (s *Server) serveAppFrame(w http.ResponseWriter, _ *http.Request, m *mountedApp, token string, embedDepth int) {
	_, _, role := s.lookupAccess(token)
	if role == "" {
		role = "viewer"
	}
	m.mu.Lock()
	artID := m.artifactID
	dsID := m.dataSpaceID
	projID := m.projectID
	title := m.bundle.Title
	js := m.compiled.JS
	css := m.compiled.CSS
	m.mu.Unlock()

	w.Header().Set("Content-Security-Policy", restrictedFrameCSP)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, RenderAppFrameHTMLWithMeta(title, token, "/_api/apps/"+token, js, css, AppFrameBootstrap{
		ArtifactID:     artID,
		DataSpaceID:    dsID,
		ProjectID:      projID,
		Role:           role,
		EmbedDepth:     embedDepth,
		EmbedAncestors: []string{artID},
		IsEmbed:        embedDepth > 0,
	}, s.isDark()))
}

func (s *Server) lookupAccess(tok string) (m *mountedApp, isGuest bool, role string) {
	if tok == "" {
		return nil, false, ""
	}
	s.mu.Lock()
	byEmbed := s.embedsByToken[tok]
	byOwner := s.appsByToken[tok]
	byShare := s.appsByShare[tok]
	s.mu.Unlock()

	if byEmbed != nil && byEmbed.app != nil {
		return byEmbed.app, true, byEmbed.role
	}
	if byOwner != nil {
		return byOwner, false, "owner"
	}
	if byShare != nil {
		byShare.mu.Lock()
		on := byShare.shareEnabled
		r := byShare.shareRole
		byShare.mu.Unlock()
		if on {
			return byShare, true, r
		}
	}
	return nil, false, ""
}

func (s *Server) handleAppAPI(w http.ResponseWriter, r *http.Request, urlTok, actionPath string) {
	// Require matching token in header (or query param for GET EventSource / <img src> blob reads)
	hdrTok := r.Header.Get("X-Builder-Token")
	if hdrTok == "" && r.Method == http.MethodGet {
		hdrTok = r.URL.Query().Get("token")
	}
	if subtle.ConstantTimeCompare([]byte(hdrTok), []byte(urlTok)) != 1 {
		writeJSONErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing or mismatched X-Builder-Token")
		return
	}

	m, isGuest, role := s.lookupAccess(urlTok)
	if m == nil {
		writeJSONErr(w, http.StatusNotFound, "NOT_FOUND", "micro-app grant not found")
		return
	}
	canWriteData := role == "owner" || role == "editor"
	isOwner := !isGuest && role == "owner"

	m.mu.Lock()
	dsID := m.dataSpaceID
	sessID := m.sessionID
	revID := m.revID
	revNum := m.revNum
	bundle := m.bundle
	imports := append([]string(nil), m.compiled.Imports...)
	shareOn := m.shareEnabled
	shareTok := m.shareToken
	m.mu.Unlock()

	ds := s.dataSpace(dsID)

	switch {
	case strings.HasPrefix(actionPath, "/project/"):
		s.handleProjectBridgeAPI(w, r, m, role, canWriteData, actionPath)

	case actionPath == "/meta" && r.Method == http.MethodGet:
		lanURL := ""
		if shareOn {
			lanURL = s.lanShareURL(shareTok)
		}
		filesOut := bundle.Files
		if isGuest && role == "viewer" {
			filesOut = nil
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"artifact_id":     m.artifactID,
			"app_id":          bundle.AppID,
			"data_space_id":   dsID,
			"title":           bundle.Title,
			"entry":           bundle.Entry,
			"files":           filesOut,
			"revision_id":     revID,
			"revision_number": revNum,
			"imports":         imports,
			"role":            role,
			"lan_url":         lanURL,
		})

	case actionPath == "/versions" && r.Method == http.MethodGet:
		revs, err := s.artSvc.Versions(m.artifactID)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, "VERSIONS_ERR", err.Error())
			return
		}
		list := make([]map[string]any, 0, len(revs))
		for _, rv := range revs {
			list = append(list, map[string]any{
				"id":         rv.ID,
				"number":     rv.Number,
				"author":     rv.Author,
				"note":       rv.Note,
				"created_at": rv.CreatedAt.Format(time.RFC3339),
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"revisions": list})

	case actionPath == "/diff" && r.Method == http.MethodGet:
		if isGuest && role == "viewer" {
			writeJSONErr(w, http.StatusForbidden, "FORBIDDEN", "viewer cannot inspect source diffs")
			return
		}
		from := r.URL.Query().Get("from")
		to := r.URL.Query().Get("to")
		diff, err := s.DiffHumanReadable(m.artifactID, from, to)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "DIFF_ERR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"diff": diff})

	case actionPath == "/embed" && r.Method == http.MethodPost:
		s.handleMintEmbedTicket(w, r, urlTok, m, role)

	case actionPath == "/embed/release" && r.Method == http.MethodPost:
		s.handleReleaseEmbedTicket(w, r)

	case actionPath == "/restore" && r.Method == http.MethodPost:
		if !isOwner {
			writeJSONErr(w, http.StatusForbidden, "FORBIDDEN", "only owner can restore source revisions")
			return
		}
		var req struct {
			RevisionID string `json:"revision_id"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		res, err := s.RestoreRevision(r.Context(), m.artifactID, req.RevisionID)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "RESTORE_ERR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)

	case actionPath == "/db/inspect" && r.Method == http.MethodGet:
		cols, kv, err := ds.InspectCollections(r.Context())
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, "DB_ERR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"data_space_id": dsID,
			"collections":   cols,
			"kv":            kv,
		})

	case actionPath == "/db/get" && r.Method == http.MethodGet:
		col := r.URL.Query().Get("collection")
		id := r.URL.Query().Get("id")
		t0 := time.Now()
		rec, etag, found, err := ds.Get(r.Context(), col, id)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "DB_GET_ERR", err.Error())
			return
		}
		m.trace.Append(TraceEvent{
			Kind:       "db_query",
			Target:     col + "/" + id,
			Summary:    fmt.Sprintf("get found=%v", found),
			DurationMs: float64(time.Since(t0).Microseconds()) / 1000.0,
			Rows:       boolToInt(found),
			RevisionID: revID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"found": found, "record": rec, "etag": etag})

	case actionPath == "/db/query" && r.Method == http.MethodPost:
		var qreq QueryRequest
		if err := decodeJSONBody(r, &qreq); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		t0 := time.Now()
		rows, err := ds.Query(r.Context(), qreq)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "DB_QUERY_ERR", err.Error())
			return
		}
		m.trace.Append(TraceEvent{
			Kind:       "db_query",
			Target:     qreq.Collection,
			Summary:    fmt.Sprintf("query %s -> %d rows", qreq.Collection, len(rows)),
			DurationMs: float64(time.Since(t0).Microseconds()) / 1000.0,
			Rows:       len(rows),
			RevisionID: revID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"records": rows})

	case actionPath == "/db/write" && r.Method == http.MethodPost:
		if !canWriteData {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "当前分享链接为「仅批注/只读」模式，无法修改数据库记录（主办端可切换为协同试用）")
			return
		}
		var wreq struct {
			Ops []WriteOp `json:"ops"`
		}
		if err := decodeJSONBody(r, &wreq); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		t0 := time.Now()
		res, err := ds.ExecuteBatch(r.Context(), wreq.Ops)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "DB_WRITE_ERR", err.Error())
			return
		}
		m.trace.Append(TraceEvent{
			Kind:       "db_write",
			Target:     dsID,
			Summary:    fmt.Sprintf("writeBatch (%d ops)", len(wreq.Ops)),
			DurationMs: float64(time.Since(t0).Microseconds()) / 1000.0,
			Rows:       len(res),
			RevisionID: revID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"results": res})

	case actionPath == "/db/tx" && r.Method == http.MethodPost:
		if !canWriteData {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "当前分享链接为「仅批注/只读」模式，无法执行数据库写入事务")
			return
		}
		var txReq struct {
			ReadSet []TxReadAssertion `json:"read_set"`
			Ops     []WriteOp         `json:"ops"`
		}
		if err := decodeJSONBody(r, &txReq); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		t0 := time.Now()
		res, err := ds.ExecuteTransaction(r.Context(), txReq.ReadSet, txReq.Ops)
		if err != nil {
			if errors.Is(err, ErrTxConflict) {
				m.trace.Append(TraceEvent{
					Kind:       "db_tx",
					Target:     dsID,
					Summary:    "optimistic transaction conflict (409)",
					DurationMs: float64(time.Since(t0).Microseconds()) / 1000.0,
					RevisionID: revID,
					Error:      err.Error(),
				})
				writeJSONErr(w, http.StatusConflict, "TX_CONFLICT", err.Error())
				return
			}
			writeJSONErr(w, http.StatusBadRequest, "DB_TX_ERR", err.Error())
			return
		}
		m.trace.Append(TraceEvent{
			Kind:       "db_tx",
			Target:     dsID,
			Summary:    fmt.Sprintf("runTransaction committed (%d reads, %d writes)", len(txReq.ReadSet), len(txReq.Ops)),
			DurationMs: float64(time.Since(t0).Microseconds()) / 1000.0,
			Rows:       len(res),
			RevisionID: revID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"results": res})

	case actionPath == "/db/stream" && r.Method == http.MethodGet:
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeJSONErr(w, http.StatusInternalServerError, "NO_SSE", "streaming unsupported")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		_, _ = io.WriteString(w, ": connected\n\n")
		flusher.Flush()

		ch := make(chan DBChangeEvent, 32)
		unsub := s.subscribeAllSSE(func(ev DBChangeEvent) {
			select {
			case ch <- ev:
			default:
			}
		})
		defer unsub()

		keepAlive := time.NewTicker(20 * time.Second)
		defer keepAlive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepAlive.C:
				_, _ = io.WriteString(w, ": ping\n\n")
				flusher.Flush()
			case ev := <-ch:
				raw, _ := json.Marshal(ev)
				_, _ = fmt.Fprintf(w, "event: change\ndata: %s\n\n", raw)
				flusher.Flush()
			}
		}

	case actionPath == "/kv/get" && r.Method == http.MethodGet:
		key := r.URL.Query().Get("key")
		raw, etag, found, err := ds.KVGet(r.Context(), key)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "KV_ERR", err.Error())
			return
		}
		var val any
		if found {
			_ = json.Unmarshal(raw, &val)
		}
		writeJSON(w, http.StatusOK, map[string]any{"found": found, "value": val, "etag": etag})

	case actionPath == "/kv/set" && r.Method == http.MethodPost:
		if !canWriteData {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "read-only role")
			return
		}
		var req struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		if err := ds.KVSet(r.Context(), req.Key, req.Value); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "KV_ERR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case actionPath == "/kv/delete" && r.Method == http.MethodPost:
		if !canWriteData {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "read-only role")
			return
		}
		var req struct {
			Key string `json:"key"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		if err := ds.KVDelete(r.Context(), req.Key); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "KV_ERR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case actionPath == "/kv/list" && r.Method == http.MethodGet:
		keys, err := ds.KVList(r.Context(), r.URL.Query().Get("prefix"))
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "KV_ERR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys})

	case actionPath == "/blobs" && r.Method == http.MethodPost:
		if !canWriteData {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "read-only role")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxAppBlobBytes+4096)
		if err := r.ParseMultipartForm(MaxAppBlobBytes); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "MULTIPART_ERR", err.Error())
			return
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "NO_FILE", err.Error())
			return
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, MaxAppBlobBytes+1))
		if err != nil || len(data) > MaxAppBlobBytes {
			writeJSONErr(w, http.StatusRequestEntityTooLarge, "TOO_LARGE", "blob exceeds 20 MiB limit")
			return
		}
		idBytes := make([]byte, 12)
		_, _ = rand.Read(idBytes)
		ext := filepath.Ext(filepath.Base(hdr.Filename))
		if len(ext) > 10 {
			ext = ""
		}
		blobID := hex.EncodeToString(idBytes) + ext
		if err := os.WriteFile(filepath.Join(m.blobDir, blobID), data, 0o600); err != nil {
			writeJSONErr(w, http.StatusInternalServerError, "IO_ERR", err.Error())
			return
		}
		ct := mime.TypeByExtension(ext)
		if ct == "" {
			ct = http.DetectContentType(data)
		}
		m.trace.Append(TraceEvent{
			Kind:       "blob",
			Target:     blobID,
			Summary:    fmt.Sprintf("uploaded %s (%d bytes)", hdr.Filename, len(data)),
			RevisionID: revID,
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"id":           blobID,
			"name":         hdr.Filename,
			"size":         len(data),
			"size_bytes":   len(data),
			"mime":         ct,
			"content_type": ct,
			"url":          fmt.Sprintf("/_api/apps/%s/blobs/%s?token=%s", urlTok, blobID, urlTok),
		})

	case actionPath == "/blobs" && r.Method == http.MethodGet:
		entries, _ := os.ReadDir(m.blobDir)
		list := make([]map[string]any, 0, len(entries))
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			info, _ := ent.Info()
			sz := int64(0)
			if info != nil {
				sz = info.Size()
			}
			list = append(list, map[string]any{
				"id":         ent.Name(),
				"size_bytes": sz,
				"url":        fmt.Sprintf("/_api/apps/%s/blobs/%s?token=%s", urlTok, ent.Name(), urlTok),
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"blobs": list})

	case strings.HasPrefix(actionPath, "/blobs/") && r.Method == http.MethodGet:
		blobID := filepath.Base(strings.TrimPrefix(actionPath, "/blobs/"))
		raw, err := os.ReadFile(filepath.Join(m.blobDir, blobID))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		ct := mime.TypeByExtension(filepath.Ext(blobID))
		if ct == "" {
			ct = http.DetectContentType(raw)
		}
		w.Header().Set("Content-Type", ct)
		_, _ = w.Write(raw)

	case actionPath == "/trace" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"provenance": bundle.Provenance,
			"events":     m.trace.Snapshot(0),
		})

	case actionPath == "/trace/error" && r.Method == http.MethodPost:
		var errPayload map[string]any
		_ = decodeJSONBody(r, &errPayload)
		msg := fmt.Sprint(errPayload["message"])
		m.trace.Append(TraceEvent{
			Kind:       "runtime_error",
			Target:     bundle.Entry,
			Summary:    msg,
			Error:      fmt.Sprint(errPayload["stack"]),
			RevisionID: revID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case (actionPath == "/comments" || actionPath == "/_api/comments") && r.Method == http.MethodGet:
		threads := m.commentStore.list(true)
		writeJSON(w, http.StatusOK, map[string]any{
			"threads":  threads,
			"comments": flattenThreadsToLegacyComments(m.artifactID, threads),
		})

	case actionPath == "/comments/stream" && r.Method == http.MethodGet:
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeJSONErr(w, http.StatusInternalServerError, "NO_SSE", "streaming unsupported")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		_, _ = io.WriteString(w, ": connected\n\n")
		flusher.Flush()

		ch := make(chan []CommentThread, 16)
		unsub := m.subscribeComments(func(threads []CommentThread) {
			select {
			case ch <- threads:
			default:
			}
		})
		defer unsub()

		reloadCh := make(chan AppReloadEvent, 8)
		unsubReload := s.subscribeReload(func(ev AppReloadEvent) {
			select {
			case reloadCh <- ev:
			default:
			}
		})
		defer unsubReload()

		keepAlive := time.NewTicker(20 * time.Second)
		defer keepAlive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepAlive.C:
				_, _ = io.WriteString(w, ": ping\n\n")
				flusher.Flush()
			case threads := <-ch:
				raw, _ := json.Marshal(map[string]any{"threads": threads})
				_, _ = fmt.Fprintf(w, "event: comments\ndata: %s\n\n", raw)
				flusher.Flush()
			case revEv := <-reloadCh:
				raw, _ := json.Marshal(revEv)
				_, _ = fmt.Fprintf(w, "event: reload\ndata: %s\n\n", raw)
				flusher.Flush()
			}
		}

	case (actionPath == "/comments" || actionPath == "/comments/create" || actionPath == "/_api/comments/create") && r.Method == http.MethodPost:
		if role == "viewer" {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "viewer role cannot post comments")
			return
		}
		var req struct {
			Author     string              `json:"author"`
			Text       string              `json:"text"`
			Anchor     string              `json:"anchor"`
			Label      string              `json:"label"`
			Detail     string              `json:"detail"`
			Location   map[string]any      `json:"location"`
			Annotation map[string]any      `json:"annotation"`
			Input      *CommentCreateInput `json:"input"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_COMMENT", "invalid comment payload")
			return
		}
		in := CommentCreateInput{
			Anchor:     req.Anchor,
			Label:      req.Label,
			Detail:     req.Detail,
			Location:   req.Location,
			Text:       req.Text,
			Annotation: req.Annotation,
		}
		if req.Input != nil {
			in = *req.Input
		}
		if strings.TrimSpace(in.Text) == "" {
			writeJSONErr(w, http.StatusBadRequest, "BAD_COMMENT", "comment text is required")
			return
		}
		defaultAuthor := "本机主办"
		if isGuest {
			defaultAuthor = "局域网成员"
		}
		authorName := firstNonEmpty(req.Author, defaultAuthor)
		mentions := agentMentionRe.MatchString(in.Text)
		thread, imgPath, err := m.commentStore.create(revID, in, CommentAuthor{Kind: "person", Name: authorName}, mentions)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_COMMENT", err.Error())
			return
		}
		m.broadcastComments()

		m.mu.Lock()
		sessID := m.sessionID
		m.mu.Unlock()

		// Wake bound Agent session when @Agent is mentioned (aligned with Artifacts Studio:
		// human @Agent comments from both owner and LAN /s/<token> collaborators wake the session directly)
		if mentions && s.onAgentReq != nil {
			var imgs []string
			if imgPath != "" {
				imgs = []string{imgPath}
			}
			ev := AgentRequestEvent{
				ArtifactID: m.artifactID,
				RevisionID: revID,
				SessionID:  sessID,
				ThreadID:   thread.ID,
				Author:     authorName,
				Prompt:     formatBuilderWakePrompt(m, bundle, revID, dsID, thread, authorName, imgPath != ""),
				Deliver:    "send",
				ImagePaths: imgs,
			}
			go s.onAgentReq(ev)
		}
		legacy := flattenThreadsToLegacyComments(m.artifactID, []CommentThread{thread})
		var firstComment AppComment
		if len(legacy) > 0 {
			firstComment = legacy[0]
		}
		writeJSON(w, http.StatusOK, map[string]any{"thread": thread, "comment": firstComment})

	case (actionPath == "/comments/reply" || actionPath == "/_api/comments/reply") && r.Method == http.MethodPost:
		if role == "viewer" {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "viewer role cannot reply to comments")
			return
		}
		var req struct {
			ThreadID string           `json:"threadId"`
			Author   string           `json:"author"`
			Text     string           `json:"text"`
			ReplyTo  *CommentReplyRef `json:"replyTo"`
		}
		if err := decodeJSONBody(r, &req); err != nil || strings.TrimSpace(req.Text) == "" {
			writeJSONErr(w, http.StatusBadRequest, "BAD_COMMENT", "reply text is required")
			return
		}
		defaultAuthor := "本机主办"
		if isGuest {
			defaultAuthor = "局域网成员"
		}
		authorName := firstNonEmpty(req.Author, defaultAuthor)
		mentions := agentMentionRe.MatchString(req.Text)
		thread, imgPath, err := m.commentStore.reply(req.ThreadID, req.Text, CommentAuthor{Kind: "person", Name: authorName}, req.ReplyTo, nil, mentions)
		if err != nil {
			writeJSONErr(w, http.StatusNotFound, "NOT_FOUND", err.Error())
			return
		}
		m.broadcastComments()

		m.mu.Lock()
		sessID := m.sessionID
		m.mu.Unlock()

		if mentions && s.onAgentReq != nil {
			var imgs []string
			if imgPath != "" {
				imgs = []string{imgPath}
			}
			ev := AgentRequestEvent{
				ArtifactID: m.artifactID,
				RevisionID: revID,
				SessionID:  sessID,
				ThreadID:   thread.ID,
				Author:     authorName,
				Prompt:     formatBuilderWakePrompt(m, bundle, revID, dsID, thread, authorName, imgPath != ""),
				Deliver:    "send",
				ImagePaths: imgs,
			}
			go s.onAgentReq(ev)
		}
		writeJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case (actionPath == "/comments/resolve" || actionPath == "/_api/comments/resolve") && r.Method == http.MethodPost:
		if role == "viewer" {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "viewer role cannot resolve comments")
			return
		}
		var req struct {
			ThreadID string `json:"threadId"`
			Resolved bool   `json:"resolved"`
			Author   string `json:"author"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		defaultAuthor := "本机主办"
		if isGuest {
			defaultAuthor = "局域网成员"
		}
		thread, err := m.commentStore.setResolved(req.ThreadID, req.Resolved, CommentAuthor{
			Kind: "person",
			Name: firstNonEmpty(req.Author, defaultAuthor),
		})
		if err != nil {
			writeJSONErr(w, http.StatusNotFound, "NOT_FOUND", err.Error())
			return
		}
		m.broadcastComments()
		writeJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case (actionPath == "/comments/remove" || actionPath == "/_api/comments/remove") && r.Method == http.MethodPost:
		if role == "viewer" {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "viewer role cannot remove comments")
			return
		}
		var req struct {
			ThreadID  string `json:"threadId"`
			MessageID string `json:"messageId"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		threads, err := m.commentStore.remove(req.ThreadID, req.MessageID)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, "REMOVE_ERR", err.Error())
			return
		}
		m.broadcastComments()
		writeJSON(w, http.StatusOK, map[string]any{"threads": threads})

	case (actionPath == "/comments/asset" || actionPath == "/_api/comments/asset") && r.Method == http.MethodGet:
		q := r.URL.Query()
		raw, mt, err := m.commentStore.readAsset(q.Get("thread"), q.Get("message"), q.Get("file"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mt)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(raw)

	case actionPath == "/agent/request" && r.Method == http.MethodPost:
		if isGuest && role == "viewer" {
			writeJSONErr(w, http.StatusForbidden, "READ_ONLY", "viewer role cannot submit agent requests")
			return
		}
		var req struct {
			Prompt  string `json:"prompt"`
			Deliver string `json:"deliver"`
		}
		if err := decodeJSONBody(r, &req); err != nil || strings.TrimSpace(req.Prompt) == "" {
			writeJSONErr(w, http.StatusBadRequest, "BAD_PROMPT", "prompt is required")
			return
		}
		// Security rule: guest / embedded apps can ONLY suggest a draft, never silently send!
		deliver := "draft"
		if isOwner && req.Deliver == "send" {
			deliver = "send"
		}
		if s.onAgentReq != nil {
			s.onAgentReq(AgentRequestEvent{
				ArtifactID: m.artifactID,
				RevisionID: revID,
				SessionID:  sessID,
				Prompt:     strings.TrimSpace(req.Prompt),
				Deliver:    deliver,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deliver": deliver})

	case actionPath == "/schedules/propose" && r.Method == http.MethodPost:
		if !isOwner {
			writeJSONErr(w, http.StatusForbidden, "FORBIDDEN", "only owner can propose scheduled tasks")
			return
		}
		var req struct {
			Title  string `json:"title"`
			Cron   string `json:"cron"`
			Action string `json:"action"`
		}
		if err := decodeJSONBody(r, &req); err != nil || strings.TrimSpace(req.Title) == "" {
			writeJSONErr(w, http.StatusBadRequest, "BAD_SCHEDULE", "schedule title is required")
			return
		}
		p := ScheduleProposal{
			ID:         randomToken(8),
			ArtifactID: m.artifactID,
			Title:      strings.TrimSpace(req.Title),
			Cron:       strings.TrimSpace(req.Cron),
			Action:     strings.TrimSpace(req.Action),
			CreatedAt:  time.Now().UTC(),
		}
		m.mu.Lock()
		m.proposals = append(m.proposals, p)
		m.mu.Unlock()
		m.trace.Append(TraceEvent{
			Kind:       "schedule",
			Target:     p.Cron,
			Summary:    "proposed host schedule (pending user approval): " + p.Title,
			RevisionID: revID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"proposal": p, "status": "pending_user_approval"})

	case actionPath == "/llm/complete" && r.Method == http.MethodPost:
		if !bundle.Permissions.AllowLLM {
			writeJSONErr(w, http.StatusForbidden, "LLM_DISABLED", "LLM access is not enabled in this micro-app's permissions")
			return
		}
		if s.broker == nil {
			writeJSONErr(w, http.StatusServiceUnavailable, "NO_BROKER", "host model broker is not configured")
			return
		}
		var req struct {
			System string `json:"system"`
			Prompt string `json:"prompt"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
			return
		}
		t0 := time.Now()
		resp, err := s.broker.Complete(r.Context(), modelbroker.Caller{
			ModuleID:        "appbuilder:" + bundle.AppID,
			CallerKind:      "webview",
			AllowedTiers:    []modelbroker.Tier{modelbroker.TierFast, modelbroker.TierDefault},
			MaxOutputTokens: 1024,
			DailyTokenLimit: 40000,
		}, modelbroker.ChatRequest{
			Tier:            modelbroker.TierFast,
			System:          req.System,
			Messages:        []modelbroker.Message{{Role: "user", Content: req.Prompt}},
			MaxOutputTokens: 1024,
		})
		if err != nil {
			writeJSONErr(w, http.StatusBadGateway, "LLM_ERR", err.Error())
			return
		}
		m.trace.Append(TraceEvent{
			Kind:       "llm",
			Target:     string(resp.Tier),
			Summary:    fmt.Sprintf("LLM complete (%d chars)", len(resp.Text)),
			DurationMs: float64(time.Since(t0).Microseconds()) / 1000.0,
			RevisionID: revID,
		})
		writeJSON(w, http.StatusOK, map[string]any{"text": resp.Text})

	case actionPath == "/share" && r.Method == http.MethodPost:
		if !isOwner {
			writeJSONErr(w, http.StatusForbidden, "FORBIDDEN", "only owner can toggle LAN sharing")
			return
		}
		var req struct {
			Enabled bool   `json:"enabled"`
			Role    string `json:"role"`
		}
		_ = decodeJSONBody(r, &req)
		lanURL, err := s.EnableLANShare(m.artifactID, req.Enabled, req.Role, false)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, "SHARE_ERR", err.Error())
			return
		}
		m.mu.Lock()
		curShareTok := m.shareToken
		m.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":   req.Enabled,
			"lan_url":   lanURL,
			"local_url": s.Origin() + "/s/" + curShareTok,
		})

	case actionPath == "/promote" && r.Method == http.MethodPost:
		if !isOwner {
			writeJSONErr(w, http.StatusForbidden, "FORBIDDEN", "only owner can promote micro-app to desktop module")
			return
		}
		res, err := s.PromoteToModule(r.Context(), m.artifactID)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, "PROMOTE_ERR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)

	default:
		http.NotFound(w, r)
	}
}

func decodeJSONBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

func writeJSONErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": msg})
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// simpleUnifiedDiff produces a readable unified diff between two multi-file RenderDiffText strings.
func simpleUnifiedDiff(fromRev, toRev, a, b string) string {
	aLines := strings.Split(a, "\n")
	bLines := strings.Split(b, "\n")
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- a/%s\n+++ b/%s\n", fromRev, toRev)
	i, j := 0, 0
	for i < len(aLines) || j < len(bLines) {
		if i < len(aLines) && j < len(bLines) && aLines[i] == bLines[j] {
			sb.WriteString(" " + aLines[i] + "\n")
			i++
			j++
			continue
		}
		// Look ahead briefly to align simple insertions/deletions cleanly
		matchedA := -1
		for k := j + 1; k < len(bLines) && k <= j+12; k++ {
			if i < len(aLines) && aLines[i] == bLines[k] {
				matchedA = k
				break
			}
		}
		if matchedA >= 0 {
			for j < matchedA {
				sb.WriteString("+" + bLines[j] + "\n")
				j++
			}
			continue
		}
		matchedB := -1
		for k := i + 1; k < len(aLines) && k <= i+12; k++ {
			if j < len(bLines) && aLines[k] == bLines[j] {
				matchedB = k
				break
			}
		}
		if matchedB >= 0 {
			for i < matchedB {
				sb.WriteString("-" + aLines[i] + "\n")
				i++
			}
			continue
		}
		if i < len(aLines) {
			sb.WriteString("-" + aLines[i] + "\n")
			i++
		}
		if j < len(bLines) {
			sb.WriteString("+" + bLines[j] + "\n")
			j++
		}
	}
	return sb.String()
}

func embedRoleRank(role string) int {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "owner":
		return 3
	case "editor":
		return 2
	case "commenter":
		return 1
	default:
		return 0 // "viewer"
	}
}

func minEmbedRole(parentRole string, editable bool) string {
	want := "editor"
	if !editable {
		want = "viewer"
	}
	// Never grant owner admin powers (restore/promote/share) to an embedded frame,
	// and never allow a viewer/commenter parent to escalate into editor on a child!
	pRank := embedRoleRank(parentRole)
	if pRank >= 2 && want == "editor" {
		return "editor"
	}
	return "viewer"
}

func (s *Server) handleMintEmbedTicket(w http.ResponseWriter, r *http.Request, parentTok string, parentApp *mountedApp, parentRole string) {
	var req struct {
		ArtifactID  string `json:"artifact_id"`
		RevisionID  string `json:"revision_id,omitempty"`
		Editable    *bool  `json:"editable,omitempty"`
		RootSession string `json:"root_session,omitempty"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
		return
	}
	targetID := strings.TrimSpace(req.ArtifactID)
	if targetID == "" {
		writeJSONErr(w, http.StatusBadRequest, "MISSING_ARTIFACT_ID", "artifact_id is required")
		return
	}

	s.mu.Lock()
	parentEmbed := s.embedsByToken[parentTok]
	s.mu.Unlock()

	var ancestors []string
	rootSess := strings.TrimSpace(req.RootSession)
	if parentEmbed != nil {
		ancestors = slices.Clone(parentEmbed.ancestors)
		if parentEmbed.rootSession != "" {
			rootSess = parentEmbed.rootSession
		}
	} else {
		ancestors = []string{parentApp.artifactID}
		if rootSess == "" {
			rootSess = parentTok
		}
	}
	if rootSess == "" {
		rootSess = parentTok
	}

	// 1. Authoritative Runtime Ancestor-Path Cycle Detection (allows diamond DAGs, blocks any A -> ... -> A loop).
	if slices.Contains(ancestors, targetID) {
		chain := strings.Join(append(slices.Clone(ancestors), targetID), " -> ")
		writeJSONErr(w, http.StatusConflict, "EMBED_CYCLE", "circular artifact embed detected: "+chain)
		return
	}

	// 2. Multi-level depth ceiling (len(ancestors) is the new child's 1-based depth).
	depth := len(ancestors)
	if depth > MaxEmbedDepth {
		writeJSONErr(w, http.StatusBadRequest, "EMBED_MAX_DEPTH", fmt.Sprintf("max embed nesting depth (%d) exceeded", MaxEmbedDepth))
		return
	}

	// 3. Per-root-session live frame budget (scoped across the entire root embed tree, not per parent app).
	budgetKey := rootSess
	s.mu.Lock()
	if s.rootSessionCounts[budgetKey] >= MaxEmbedFramesPerRoot {
		s.mu.Unlock()
		writeJSONErr(w, http.StatusTooManyRequests, "EMBED_BUDGET_EXCEEDED", fmt.Sprintf("max embedded frames per page (%d) exceeded", MaxEmbedFramesPerRoot))
		return
	}
	s.mu.Unlock()

	// 4. Mount or inspect target child artifact without clobbering its head revision when pinning a past revision.
	childApp, err := s.ensureMounted(r.Context(), targetID)
	if err != nil {
		writeJSONErr(w, http.StatusNotFound, "CHILD_NOT_FOUND", err.Error())
		return
	}

	childApp.mu.Lock()
	curRev := childApp.revID
	title := childApp.bundle.Title
	dsID := childApp.dataSpaceID
	js := childApp.compiled.JS
	css := childApp.compiled.CSS
	childApp.mu.Unlock()

	wantRev := strings.TrimSpace(req.RevisionID)
	if wantRev != "" && wantRev != curRev {
		bPin, _, berr := s.BundleForArtifact(targetID, wantRev)
		if berr != nil {
			writeJSONErr(w, http.StatusNotFound, "REVISION_NOT_FOUND", berr.Error())
			return
		}
		compPin := CompileBundle(bPin, s.distDir)
		if !compPin.OK {
			writeJSONErr(w, http.StatusBadRequest, "COMPILE_ERR", compPin.FormatErrors())
			return
		}
		title = bPin.Title
		dsID = bPin.DataSpaceID
		js = compPin.JS
		css = compPin.CSS
		curRev = wantRev
	}

	editable := true
	if req.Editable != nil {
		editable = *req.Editable
	}
	childRole := minEmbedRole(parentRole, editable)
	childAncestors := append(slices.Clone(ancestors), targetID)
	grantTok := "emb_" + randomToken(18)

	grant := &embedGrant{
		token:       grantTok,
		rootSession: rootSess,
		app:         childApp,
		artifactID:  targetID,
		dataSpaceID: dsID,
		ancestors:   childAncestors,
		role:        childRole,
		revisionID:  curRev,
		title:       title,
		compiledJS:  js,
		compiledCSS: css,
	}

	s.mu.Lock()
	if s.rootSessionCounts[budgetKey] >= MaxEmbedFramesPerRoot {
		s.mu.Unlock()
		writeJSONErr(w, http.StatusTooManyRequests, "EMBED_BUDGET_EXCEEDED", fmt.Sprintf("max embedded frames per page (%d) exceeded", MaxEmbedFramesPerRoot))
		return
	}
	for len(s.embedsByToken) >= MaxCachedEmbedGrants && len(s.embedTokenOrder) > 0 {
		oldestTok := s.embedTokenOrder[0]
		s.embedTokenOrder[0] = ""
		s.embedTokenOrder = s.embedTokenOrder[1:]
		if evicted, ok := s.embedsByToken[oldestTok]; ok {
			delete(s.embedsByToken, oldestTok)
			if evicted != nil && evicted.rootSession != "" && evicted.rootSession != budgetKey {
				if cnt := s.rootSessionCounts[evicted.rootSession]; cnt <= 1 {
					delete(s.rootSessionCounts, evicted.rootSession)
				} else {
					s.rootSessionCounts[evicted.rootSession] = cnt - 1
				}
			}
		}
	}
	if cap(s.embedTokenOrder) > 2*MaxCachedEmbedGrants {
		s.embedTokenOrder = slices.Clone(s.embedTokenOrder)
	}
	if _, seen := s.rootSessionCounts[budgetKey]; !seen {
		for len(s.rootSessionCounts) >= MaxCachedRootSessions && len(s.rootSessionOrder) > 0 {
			oldestSess := s.rootSessionOrder[0]
			s.rootSessionOrder[0] = ""
			s.rootSessionOrder = s.rootSessionOrder[1:]
			delete(s.rootSessionCounts, oldestSess)
		}
		if cap(s.rootSessionOrder) > 2*MaxCachedRootSessions {
			s.rootSessionOrder = slices.Clone(s.rootSessionOrder)
		}
		s.rootSessionOrder = append(s.rootSessionOrder, budgetKey)
	}
	s.embedsByToken[grantTok] = grant
	s.embedTokenOrder = append(s.embedTokenOrder, grantTok)
	s.rootSessionCounts[budgetKey]++
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"embed_token": grantTok,
		"frame_url":   "/embed/" + grantTok,
		"depth":       depth,
		"ancestors":   childAncestors,
		"role":        childRole,
	})
}

func (s *Server) handleReleaseEmbedTicket(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EmbedToken string `json:"embed_token"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSONErr(w, http.StatusBadRequest, "BAD_JSON", err.Error())
		return
	}
	tok := strings.TrimSpace(req.EmbedToken)
	if tok == "" {
		writeJSON(w, http.StatusOK, map[string]any{"released": false})
		return
	}
	s.mu.Lock()
	grant, ok := s.embedsByToken[tok]
	if ok {
		delete(s.embedsByToken, tok)
		if grant != nil && grant.rootSession != "" {
			if cnt := s.rootSessionCounts[grant.rootSession]; cnt <= 1 {
				delete(s.rootSessionCounts, grant.rootSession)
			} else {
				s.rootSessionCounts[grant.rootSession] = cnt - 1
			}
		}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"released": ok})
}
