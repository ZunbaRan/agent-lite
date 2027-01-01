package oabridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/lanhub"
		"agentlite/internal/modules/oabridge/designcore"
	"agentlite/internal/modules/oabridge/docscore"
	"agentlite/internal/modules/oabridge/sheetscore"
	"agentlite/internal/modules/oabridge/slidescore"
	"agentlite/internal/modules/oabridge/canvascore"
	"agentlite/internal/modules/oabridge/wbcore"
	"github.com/google/uuid"
)

const (
	RoleOwner     = "owner"
	RoleEditor    = "editor"
	RoleCommenter = "commenter"
	RoleViewer    = "viewer"

	secureContextShim = `<script>if(window.crypto&&!crypto.randomUUID)crypto.randomUUID=function(){var b=crypto.getRandomValues(new Uint8Array(16)),h='',i;b[6]=b[6]&15|64;b[8]=b[8]&63|128;for(i=0;i<16;i++){h+=(b[i]+256).toString(16).slice(1);if(i==3||i==5||i==7||i==9)h+='-'}return h};</script>`
)

// Viewer describes who is accessing an artifact page.
type Viewer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"` // "owner" | "editor" | "commenter" | "viewer"
}

// WakeEvent is emitted when a user or LAN reviewer clicks "Send to Agent"
// on a comment thread, red-pen region annotation, canvas prompt, or Verify verdict.
type WakeEvent struct {
	ArtifactID    string   `json:"artifact_id"`
	ArtifactType  string   `json:"artifact_type"`
	ArtifactTitle string   `json:"artifact_title"`
	Root          string   `json:"root"`
	SessionID     string   `json:"session_id,omitempty"`
	ThreadID      string   `json:"thread_id,omitempty"`
	Anchor        string   `json:"anchor,omitempty"`
	SenderName    string   `json:"sender_name"`
	SenderRole    string   `json:"sender_role"`
	Title         string   `json:"title"`
	Prompt        string   `json:"prompt"`
	Deliver       string   `json:"deliver"` // "send" | "draft"
	ImagePaths    []string `json:"image_paths,omitempty"`
}

// LANShareInfo describes the current intranet sharing state of an artifact.
type LANShareInfo struct {
	Enabled   bool     `json:"enabled"`
	Role      string   `json:"role"` // "commenter" (default) | "editor" | "viewer"
	URL       string   `json:"url,omitempty"`
	AllURLs   []string `json:"all_urls,omitempty"`
	Port      int      `json:"port,omitempty"`
	Token     string   `json:"token,omitempty"`
	Guests    int      `json:"guests"`
	AllowEdit bool     `json:"allow_edit"`
}

type lanGuestRecord struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
	Name   string `json:"name"`
	Joined string `json:"joined"`
}

type lanDiskState struct {
	Enabled bool             `json:"enabled"`
	Role    string           `json:"role"`
	Token   string           `json:"token"`
	Guests  []lanGuestRecord `json:"guests"`
}

type eventClient struct {
	id     string
	viewer Viewer
	sendFn func(event string, payload any)
	close  func()
}

type peerState struct {
	ID    string         `json:"id"`
	Kind  string         `json:"kind"`
	Name  string         `json:"name"`
	State map[string]any `json:"state"`
}

// OpenArtifact represents one active studio artifact hosted by Server.
type OpenArtifact struct {
	ID        string
	Token     string
	Type      string
	Root      string
	Title     string
	SessionID string

	Proj     *ProjectStore
	DB       *DbStore
	Comments *CommentStore
	History  *HistoryStore
	Sheet    *sheetscore.Host
	Doc      *docscore.Host
	Collab   *lanhub.Room

	mu             sync.Mutex
	clients        map[string]*eventClient
	peers          map[string]*peerState
	lastFiles      map[string]FileHashEntry
	lastDB         map[string]string
	lastComments   string
	lan            lanDiskState
	agentBusy      bool
	lastWebWriteAt time.Time
	lastAgentTouch time.Time
	trajSeq        uint64
}

// MarkAgentDiskTouch records that an explicit oabridge Agent method just emitted
// its own trajectory for a disk mutation, preventing duplicate rescan trajectories.
func (a *OpenArtifact) MarkAgentDiskTouch() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.lastAgentTouch = time.Now()
	a.mu.Unlock()
}

// OpenRequest configures opening or creating a studio artifact folder.
type OpenRequest struct {
	Root      string
	Type      string
	Title     string
	SessionID string
	Create    bool
}

// OpenResult is returned when an artifact is opened or created.
type OpenResult struct {
	ID        string       `json:"id"`
	Type      string       `json:"type"`
	Title     string       `json:"title"`
	Root      string       `json:"root"`
	SessionID string       `json:"session_id,omitempty"`
	Token     string       `json:"token"`
	ViewURL   string       `json:"view_url"`
	LAN       LANShareInfo `json:"lan"`
}

// Server hosts all 6 studio editors over loopback (`127.0.0.1:0`) and an
// optional intranet review listener (`0.0.0.0:0`).
type Server struct {
	mu          sync.RWMutex
	broker       Broker
	webSearch    WebSearchFunc
	hubReturnURL string
	downloads   string
	hostSkin    string
	agentName   string
	mentionRe           *regexp.Regexp
	onWake              func(WakeEvent)
	onSuggestionDecided func(root string, sug docscore.Suggestion)
	loopbackSrv         *http.Server
	loopbackLn  net.Listener
	lanSrv      *http.Server
	lanLn       net.Listener
	lanHub      *lanhub.Hub

	byID         map[string]*OpenArtifact
	byToken      map[string]*OpenArtifact
	byRoot       map[string]*OpenArtifact
	byShareToken map[string]*OpenArtifact

	defaultLANEnabled bool
	defaultLANRole    string
	externalLANPort   int

	watermarksPath string
	watermarks     map[string]map[string]StudioWatermark

	stopWatch chan struct{}
	watchOnce sync.Once
}

// SetSuggestionDecisionHook registers an optional host callback invoked whenever
// a Studio Docs Track-Changes suggestion is accepted or rejected (either from the
// web editor UI or via AgentDocDecideSuggestion).
func (s *Server) SetSuggestionDecisionHook(fn func(root string, sug docscore.Suggestion)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onSuggestionDecided = fn
	s.mu.Unlock()
}

func compileAgentMentionRe(name string) *regexp.Regexp {
	if strings.TrimSpace(name) == "" {
		name = "Agent"
	}
	escaped := regexp.QuoteMeta(strings.TrimSpace(name))
	return regexp.MustCompile(fmt.Sprintf(`(?i)@(?:%s|agent\s*lite|agent|ai|助手)(?:\b|[\s，,。：:！？!\?\p{Han}]|$)`, escaped))
}

func NewServer(broker Broker, downloadsDir string, onWake func(WakeEvent)) *Server {
	if strings.TrimSpace(downloadsDir) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			downloadsDir = filepath.Join(home, "Downloads")
		}
	}
	return &Server{
		broker:       broker,
		downloads:    downloadsDir,
		agentName:    "Agent",
		mentionRe:    compileAgentMentionRe("Agent"),
		onWake:       onWake,
		lanHub:       lanhub.NewHub(),
		byID:         map[string]*OpenArtifact{},
		byToken:      map[string]*OpenArtifact{},
		byRoot:       map[string]*OpenArtifact{},
		byShareToken: map[string]*OpenArtifact{},
		watermarks:   map[string]map[string]StudioWatermark{},
		stopWatch:    make(chan struct{}),
	}
}

// LANHub returns the Studio server's embedded realtime collaboration hub.
func (s *Server) LANHub() *lanhub.Hub {
	return s.lanHub
}

func (s *Server) SetBroker(b Broker) {
	s.mu.Lock()
	s.broker = b
	s.mu.Unlock()
}

func (s *Server) SetWakeHandler(fn func(WakeEvent)) {
	s.mu.Lock()
	s.onWake = fn
	s.mu.Unlock()
}

// SetAgentName configures the primary AI assistant name matched by @mentions inside Studio comments.
func (s *Server) SetAgentName(name string) {
	s.mu.Lock()
	if strings.TrimSpace(name) == "" {
		name = "Agent"
	}
	s.agentName = strings.TrimSpace(name)
	s.mentionRe = compileAgentMentionRe(s.agentName)
	s.mu.Unlock()
}

func (s *Server) mentionsAgent(text string) bool {
	s.mu.RLock()
	re := s.mentionRe
	s.mu.RUnlock()
	if re == nil {
		return false
	}
	return re.MatchString(text)
}

func (s *Server) GetByID(id string) (*OpenArtifact, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if art, ok := s.byID[id]; ok {
		return art, true
	}
	if art, ok := s.byToken[id]; ok {
		return art, true
	}
	return nil, false
}

// ResolveRef locates an open Studio artifact by ID, token, folder basename, title, or absolute path.
func (s *Server) ResolveRef(ref string) (*OpenArtifact, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, false
	}
	if art, ok := s.GetByID(ref); ok {
		return art, true
	}
	absRef, _ := filepath.Abs(ref)
	baseRef := filepath.Base(ref)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if absRef != "" {
		if art, ok := s.byRoot[absRef]; ok {
			return art, true
		}
	}
	for _, art := range s.byID {
		if strings.EqualFold(filepath.Base(art.Root), ref) ||
			strings.EqualFold(filepath.Base(art.Root), baseRef) ||
			strings.EqualFold(art.Title, ref) ||
			strings.EqualFold(ReadIndexTitle(art.Root, art.Type), ref) {
			return art, true
		}
	}
	return nil, false
}

// EmitAgentStep broadcasts a live AI Agent cursor/activity badge into a Studio artifact's LAN room.
func (s *Server) EmitAgentStep(artifactID, agentName, phase, summary string) {
	art, ok := s.GetByID(artifactID)
	if !ok || art == nil {
		return
	}
	if strings.TrimSpace(agentName) == "" {
		agentName = "Agent Lite"
	}
	art.EmitAgentTrajectoryAs("agent:host", "✦ "+agentName, "", "edit_file", art.Type+":"+art.Title, art.Title, summary, phase, 0.52, 0.38)
}

// ReplyFromAgent writes an AI Agent reply directly into a Studio comment thread and broadcasts it live.
func (s *Server) ReplyFromAgent(artifactID, threadID, agentName, replyText string, resolve bool) error {
	art, ok := s.GetByID(artifactID)
	if !ok || art == nil {
		return fmt.Errorf("studio artifact not found: %s", artifactID)
	}
	if strings.TrimSpace(agentName) == "" {
		agentName = "Agent Lite"
	}
	replyText = strings.TrimSpace(replyText)
	if replyText == "" {
		return errors.New("empty reply")
	}
	thread, err := art.Comments.Reply(threadID, replyText, CommentAuthor{Kind: "agent", Name: agentName}, nil, nil, nil, resolve)
	if err != nil {
		return err
	}
	s.syncCommentsCacheAndBroadcast(art)
	art.EmitAgentTrajectoryAs("agent:host", "✦ "+agentName, "", "comment_reply", "comment:"+strconv.Itoa(thread.N), fmt.Sprintf("#%d", thread.N), fmt.Sprintf("已在评论 #%d 回复", thread.N), "done", 0.52, 0.38)
	return nil
}

// SetHostSkin updates the active Agent Lite Theme 2.0 skin (`paper`, `softdark`, `dark`, `glass`)
// used to render embedded and local browser Studio editors in visual harmony with the desktop app.
func (s *Server) SetHostSkin(skin string) {
	s.mu.Lock()
	s.hostSkin = NormalizeHostSkin(skin)
	s.mu.Unlock()
}

// HostSkin returns the currently configured Agent Lite host skin (or "" if unset).
func (s *Server) HostSkin() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hostSkin
}

// SetDefaultLANShare configures whether opened Studio artifacts automatically enable
// zero-login LAN collaborative access when no `.sharing.json` exists yet on disk.
func (s *Server) SetDefaultLANShare(enabled bool, role string) {
	s.mu.Lock()
	s.defaultLANEnabled = enabled
	if strings.TrimSpace(role) == "" {
		role = RoleEditor
	}
	s.defaultLANRole = role
	s.mu.Unlock()
}

// SetExternalLANPort informs Server that LAN HTTP/WS requests are already served on
// an external listener port (such as LanOffice's 0.0.0.0:7890), avoiding an extra random listener.
func (s *Server) SetExternalLANPort(port int) {
	s.mu.Lock()
	s.externalLANPort = port
	s.mu.Unlock()
}

func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loopbackLn != nil {
		return nil
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           s.makeHandler(false, port),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	s.loopbackLn = ln
	s.loopbackSrv = srv
	go srv.Serve(ln)
	s.watchOnce.Do(func() {
		go s.watchLoop()
	})
	return nil
}

// LoopbackHandler returns an in-memory HTTP handler for unit tests without TCP binding.
func (s *Server) LoopbackHandler(port int) http.Handler {
	return s.makeHandler(false, port)
}

// LANHandler returns an in-memory LAN guest HTTP handler for unit tests.
func (s *Server) LANHandler(port int) http.Handler {
	return s.makeHandler(true, port)
}

func (s *Server) BaseURL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.loopbackLn == nil {
		return ""
	}
	return "http://" + s.loopbackLn.Addr().String()
}

func (s *Server) ensureLANListenerLocked() (int, error) {
	if s.externalLANPort > 0 {
		return s.externalLANPort, nil
	}
	if s.lanLn != nil {
		return s.lanLn.Addr().(*net.TCPAddr).Port, nil
	}
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           s.makeHandler(true, port),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	s.lanLn = ln
	s.lanSrv = srv
	go srv.Serve(ln)
	return port, nil
}

// CloseArtifact unregisters one open artifact from the live Studio server without deleting disk files.
func (s *Server) CloseArtifact(root string) error {
	absRoot, err := filepath.Abs(strings.TrimSpace(root))
	if err != nil {
		absRoot = root
	}
	s.mu.Lock()
	art, ok := s.byRoot[absRoot]
	if !ok {
		s.mu.Unlock()
		return os.ErrNotExist
	}
	delete(s.byRoot, absRoot)
	delete(s.byID, art.ID)
	delete(s.byToken, art.Token)
	if art.lan.Token != "" {
		delete(s.byShareToken, art.lan.Token)
	}
	s.mu.Unlock()
	if art.Collab != nil {
		art.Collab.Close()
	}
	return nil
}

func (s *Server) Close() error {
	s.mu.Lock()
	select {
	case <-s.stopWatch:
	default:
		close(s.stopWatch)
	}
	for _, art := range s.byID {
		if art.Sheet != nil {
			art.Sheet.Close()
		}
		if art.Collab != nil {
			art.Collab.Close()
		}
		art.mu.Lock()
		for _, cl := range art.clients {
			cl.close()
		}
		art.clients = map[string]*eventClient{}
		art.mu.Unlock()
	}
	lbSrv := s.loopbackSrv
	lanSrv := s.lanSrv
	s.loopbackSrv = nil
	s.loopbackLn = nil
	s.lanSrv = nil
	s.lanLn = nil
	s.mu.Unlock()

	if lbSrv != nil {
		_ = lbSrv.Close()
	}
	if lanSrv != nil {
		_ = lanSrv.Close()
	}
	if s.lanHub != nil {
		_ = s.lanHub.Close()
	}
	return nil
}

func folderIDOf(absRoot string) string {
	return "art_" + sha256Hex([]byte(absRoot))[:16]
}

func readPersistedArtifactToken(absRoot string) string {
	raw, err := os.ReadFile(filepath.Join(absRoot, ".artifact.json"))
	if err != nil {
		return ""
	}
	var meta struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return ""
	}
	tok := strings.TrimSpace(meta.Token)
	if len(tok) < 16 || len(tok) > 64 {
		return ""
	}
	for _, r := range tok {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-' || r == '_') {
			return ""
		}
	}
	return tok
}

// Open opens an existing artifact folder or scaffolds a new one if `req.Create` (or marker missing with `req.Type` set).
func (s *Server) Open(req OpenRequest) (OpenResult, error) {
	if strings.TrimSpace(req.Root) == "" {
		return OpenResult{}, errors.New("artifact root path is required")
	}
	if err := s.Start(); err != nil {
		// Allow headless in-memory test usage even if TCP listen fails in sandboxed CI
		_ = err
	}
	absRoot, err := filepath.Abs(req.Root)
	if err != nil {
		return OpenResult{}, err
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return OpenResult{}, err
	}

	detected := DetectType(absRoot)
	artType := strings.TrimSpace(req.Type)
	if detected != "" {
		if artType != "" && artType != detected {
			return OpenResult{}, fmt.Errorf("folder %s is already a %q artifact (cannot open as %q)", absRoot, detected, artType)
		}
		artType = detected
	}
	if !IsStudioType(artType) {
		return OpenResult{}, fmt.Errorf("unknown or missing studio artifact type %q (expected docs, design, design-system, slides, sheets, whiteboard, canvas, or verify)", artType)
	}

	title := strings.TrimSpace(req.Title)
	if detected == "" {
		if title == "" {
			title = filepath.Base(absRoot)
		}
		if serr := ScaffoldArtifact(absRoot, artType, title); serr != nil {
			return OpenResult{}, serr
		}
	}
	if title == "" {
		title = ReadIndexTitle(absRoot, artType)
	}

	s.mu.Lock()
	if existing, ok := s.byRoot[absRoot]; ok && existing.Type == artType {
		if strings.TrimSpace(req.SessionID) != "" {
			existing.SessionID = strings.TrimSpace(req.SessionID)
		}
		existing.Title = ReadIndexTitle(absRoot, artType)
		res := s.openResultLocked(existing)
		s.mu.Unlock()
		return res, nil
	}
	s.mu.Unlock()

	proj := NewProjectStore(absRoot)
	artToken := readPersistedArtifactToken(absRoot)
	if artToken == "" {
		artToken = randomHex(16)
	}
	art := &OpenArtifact{
		ID:        folderIDOf(absRoot),
		Token:     artToken,
		Type:      artType,
		Root:      absRoot,
		Title:     title,
		SessionID: strings.TrimSpace(req.SessionID),
		Proj:      proj,
		Comments:  NewCommentStore(proj),
		clients:   map[string]*eventClient{},
		peers:     map[string]*peerState{},
	}
	switch artType {
	case TypeDocs:
		dh, derr := docscore.NewHost(absRoot, func(ev string, payload any) {
			if ev == "suggestion_decided" {
				s.mu.RLock()
				hook := s.onSuggestionDecided
				s.mu.RUnlock()
				if hook != nil {
					if sug, ok := payload.(docscore.Suggestion); ok {
						hook(absRoot, sug)
					}
				}
				return
			}
			s.emit(art, ev, payload, "")
		})
		if derr != nil {
			return OpenResult{}, derr
		}
		art.Doc = dh
		art.History = NewHistoryStore(proj)
	case TypeWhiteboard:
		art.DB = NewDbStore(proj)
		art.History = NewHistoryStore(proj)
	case TypeCanvas:
		art.DB = NewCanvasDbStore(proj)
		art.History = NewHistoryStore(proj)
	case TypeSheets:
		sh, serr := sheetscore.NewHost(absRoot)
		if serr != nil {
			return OpenResult{}, serr
		}
		sh.SetAICellEvaluator(s.makeSheetAIEvaluator(art.ID))
		sh.SetFrameCallback(func(frame map[string]any) {
			s.emit(art, "sheet", frame, "")
		})
		art.Sheet = sh
	default:
		art.History = NewHistoryStore(proj)
	}

	art.lastFiles, _ = art.Proj.List()
	if art.DB != nil {
		art.lastDB = art.DB.ReadAllText()
	}
	art.lastComments = readRawIfExists(filepath.Join(absRoot, "comments.json"))
	hasDiskLAN := art.loadLANState()
	s.mu.RLock()
	defLANEnabled := s.defaultLANEnabled
	defLANRole := s.defaultLANRole
	s.mu.RUnlock()
	if !hasDiskLAN && defLANEnabled {
		if defLANRole == "" {
			defLANRole = RoleEditor
		}
		art.lan.Enabled = true
		art.lan.Role = defLANRole
		if art.lan.Token == "" {
			art.lan.Token = randomHex(18)
		}
		art.saveLANStateLocked()
	}
	if s.lanHub != nil {
		collabRoom, _ := s.lanHub.CreateRoom(lanhub.RoomSpec{
			RoomID:      art.ID,
			ModuleID:    BuiltinModuleID,
			Kind:        "collab",
			Name:        title,
			DefaultRole: RoleCommenter,
			HostID:      "owner",
			HostName:    "创建者",
		}, false)
		art.Collab = collabRoom
	}

	metaBytes, _ := json.MarshalIndent(map[string]any{
		"id":    art.ID,
		"token": art.Token,
		"type":  art.Type,
		"title": art.Title,
	}, "", "  ")
	_ = writeFileAtomic(filepath.Join(absRoot, ".artifact.json"), append(metaBytes, '\n'), 0o644)

	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.byID[art.ID]; ok {
		delete(s.byToken, prev.Token)
		if prev.lan.Token != "" {
			delete(s.byShareToken, prev.lan.Token)
		}
		if prev.Sheet != nil {
			prev.Sheet.Close()
		}
		if prev.Collab != nil {
			prev.Collab.Close()
		}
	}
	s.byID[art.ID] = art
	s.byToken[art.Token] = art
	s.byRoot[absRoot] = art
	if art.lan.Token != "" {
		s.byShareToken[art.lan.Token] = art
	}
	if art.lan.Enabled {
		_, _ = s.ensureLANListenerLocked()
	}
	return s.openResultLocked(art), nil
}

func (s *Server) openResultLocked(art *OpenArtifact) OpenResult {
	base := "http://127.0.0.1"
	if s.loopbackLn != nil {
		base = "http://" + s.loopbackLn.Addr().String()
	}
	viewURL := fmt.Sprintf("%s/%s/%s/?lang=zh-Hans", base, art.Type, art.Token)
	if s.hostSkin != "" {
		viewURL += "&al_skin=" + url.QueryEscape(s.hostSkin)
	}
	return OpenResult{
		ID:        art.ID,
		Type:      art.Type,
		Title:     art.Title,
		Root:      art.Root,
		SessionID: art.SessionID,
		Token:     art.Token,
		ViewURL:   viewURL,
		LAN:       s.lanInfoLocked(art),
	}
}

func (s *Server) ListOpen() []OpenResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]OpenResult, 0, len(s.byID))
	for _, art := range s.byID {
		out = append(out, s.openResultLocked(art))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root < out[j].Root })
	return out
}

// HubSignals reports the lightweight collaboration signals a workbench card shows
// for an open artifact: open comment threads, threads still waiting on the Agent,
// and the most recent modification time of the artifact folder's top-level files.
func (s *Server) HubSignals(id string) (openComments, awaitingAgent int, updatedAtMs int64) {
	art, ok := s.GetByID(id)
	if !ok || art == nil {
		return 0, 0, 0
	}
	if art.Comments != nil {
		for _, t := range art.Comments.List(false) {
			if t.Status == "resolved" {
				continue
			}
			openComments++
			if t.Agent != nil && t.Agent.Status == "delivered" && len(t.Messages) > 0 &&
				t.Messages[len(t.Messages)-1].Author.Kind != "agent" {
				awaitingAgent++
			}
		}
	}
	if entries, err := os.ReadDir(art.Root); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil && !info.IsDir() {
				if ms := info.ModTime().UnixMilli(); ms > updatedAtMs {
					updatedAtMs = ms
				}
			}
		}
	}
	return openComments, awaitingAgent, updatedAtMs
}

func (s *Server) GetByRoot(root string) (*OpenArtifact, bool) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	art, ok := s.byRoot[abs]
	return art, ok
}

// SetLANShare toggles intranet LAN review sharing and role (`commenter` by default,
// or `editor` when Co-Editing is toggled on, or `viewer`).
func (s *Server) SetLANShare(rootOrID string, enabled bool, role string, resetToken bool) (LANShareInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	art := s.findArtifactLocked(rootOrID)
	if art == nil {
		return LANShareInfo{}, errors.New("artifact is not open; open or create it first")
	}
	switch role {
	case RoleEditor, RoleCommenter, RoleViewer:
	case "":
		if art.lan.Role != "" {
			role = art.lan.Role
		} else {
			role = RoleCommenter
		}
	default:
		return LANShareInfo{}, fmt.Errorf("invalid LAN review role %q (expected commenter, editor, or viewer)", role)
	}

	art.mu.Lock()
	if art.lan.Token != "" && (resetToken || art.lan.Token == "") {
		delete(s.byShareToken, art.lan.Token)
		art.lan.Token = ""
		art.lan.Guests = nil
	}
	if art.lan.Token == "" {
		art.lan.Token = randomHex(18)
	}
	art.lan.Enabled = enabled
	art.lan.Role = role
	s.byShareToken[art.lan.Token] = art
	art.saveLANStateLocked()
	// Disconnect existing guest streams if access was disabled or downgraded so their UI reloads with new role.
	for id, cl := range art.clients {
		if cl.viewer.Role != RoleOwner {
			cl.close()
			delete(art.clients, id)
		}
	}
	art.mu.Unlock()

	if enabled {
		if _, err := s.ensureLANListenerLocked(); err != nil {
			return LANShareInfo{}, err
		}
	}
	return s.lanInfoLocked(art), nil
}

func (s *Server) GetLANShare(rootOrID string) (LANShareInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	art := s.findArtifactLocked(rootOrID)
	if art == nil {
		return LANShareInfo{}, errors.New("artifact is not open")
	}
	return s.lanInfoLocked(art), nil
}

func (s *Server) findArtifactLocked(rootOrID string) *OpenArtifact {
	if art, ok := s.byID[rootOrID]; ok {
		return art
	}
	if abs, err := filepath.Abs(rootOrID); err == nil {
		if art, ok := s.byRoot[abs]; ok {
			return art
		}
	}
	return nil
}

func (s *Server) lanInfoLocked(art *OpenArtifact) LANShareInfo {
	art.mu.Lock()
	st := art.lan
	art.mu.Unlock()
	role := st.Role
	if role == "" {
		role = RoleCommenter
	}
	info := LANShareInfo{
		Enabled:   st.Enabled,
		Role:      role,
		Token:     st.Token,
		Guests:    len(st.Guests),
		AllowEdit: role == RoleEditor,
	}
	port := s.externalLANPort
	if port <= 0 && s.lanLn != nil {
		port = s.lanLn.Addr().(*net.TCPAddr).Port
	}
	if !st.Enabled || port <= 0 || st.Token == "" {
		return info
	}
	info.Port = port
	ips := detectLANIPv4s()
	for _, ip := range ips {
		u := fmt.Sprintf("http://%s:%d/s/%s", ip, port, st.Token)
		info.AllURLs = append(info.AllURLs, u)
	}
	if len(info.AllURLs) > 0 {
		info.URL = info.AllURLs[0]
	} else {
		info.URL = fmt.Sprintf("http://127.0.0.1:%d/s/%s", port, st.Token)
	}
	return info
}

func detectLANIPv4s() []string {
	return lanhub.DetectLANIPv4s()
}

func (a *OpenArtifact) loadLANState() bool {
	raw, err := os.ReadFile(filepath.Join(a.Root, ".sharing.json"))
	if err != nil {
		a.lan = lanDiskState{Role: RoleCommenter}
		return false
	}
	var st lanDiskState
	if json.Unmarshal(raw, &st) == nil {
		if st.Role == "" {
			st.Role = RoleCommenter
		}
		a.lan = st
		return true
	}
	a.lan = lanDiskState{Role: RoleCommenter}
	return false
}

func (a *OpenArtifact) saveLANStateLocked() {
	raw, err := json.MarshalIndent(a.lan, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(filepath.Join(a.Root, ".sharing.json"), append(raw, '\n'), 0o600)
}

const (
	guestDisplayNameCookie = "agentlite_display_name"
	viewerIDHeader         = "X-AgentLite-Viewer-ID"
	viewerNameHeader       = "X-AgentLite-Viewer-Name"
)

func sanitizeViewerID(raw string) string {
	s := strings.TrimSpace(raw)
	var b strings.Builder
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '-' || r == '_' {
			b.WriteRune(r)
			if b.Len() >= 24 {
				break
			}
		}
	}
	if b.Len() < 4 {
		return ""
	}
	return b.String()
}

func readClientViewerID(r *http.Request) string {
	if r == nil {
		return ""
	}
	if id := sanitizeViewerID(r.Header.Get(viewerIDHeader)); id != "" {
		return id
	}
	if id := sanitizeViewerID(r.URL.Query().Get("al_vid")); id != "" {
		return id
	}
	return ""
}

func decodeHeaderOrQueryName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if unesc, err := url.QueryUnescape(raw); err == nil {
		if n := sanitizeViewerName(unesc); n != "" {
			return n
		}
	}
	return sanitizeViewerName(raw)
}

func readExplicitViewerName(r *http.Request) string {
	if r == nil {
		return ""
	}
	if n := decodeHeaderOrQueryName(r.Header.Get(viewerNameHeader)); n != "" {
		return n
	}
	if n := sanitizeViewerName(r.URL.Query().Get("al_name")); n != "" {
		return n
	}
	if n := sanitizeViewerName(r.URL.Query().Get("name")); n != "" {
		return n
	}
	return ""
}

func clientFingerprintID(r *http.Request) string {
	if r == nil {
		return "anon0000"
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return sha256Hex([]byte(host + "|" + r.UserAgent()))[:8]
}

func sanitizeViewerName(raw string) string {
	name := strings.TrimSpace(raw)
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == '<' || r == '>' || r == '"' || r == '\'' {
			return -1
		}
		return r
	}, name)
	if runes := []rune(name); len(runes) > 40 {
		name = string(runes[:40])
	}
	return strings.TrimSpace(name)
}

func readPreferredDisplayName(r *http.Request) string {
	if r == nil {
		return ""
	}
	if n := readExplicitViewerName(r); n != "" {
		return n
	}
	if ck, err := r.Cookie(guestDisplayNameCookie); err == nil && ck.Value != "" {
		if n := decodeHeaderOrQueryName(ck.Value); n != "" {
			return n
		}
	}
	return ""
}

func guestCookieName(root string) string {
	return "oa_guest_" + sha256Hex([]byte(root))[:12]
}

// ---------- Filesystem Rescan & Live Broadcast ----------

func (s *Server) NotifyExternalChange(root string) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return
	}
	s.mu.RLock()
	art := s.byRoot[abs]
	s.mu.RUnlock()
	if art != nil {
		s.rescanArtifact(art)
	}
}

func (s *Server) watchLoop() {
	ticker := time.NewTicker(650 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopWatch:
			return
		case <-ticker.C:
			s.mu.RLock()
			var active []*OpenArtifact
			for _, art := range s.byID {
				art.mu.Lock()
				hasClients := len(art.clients) > 0
				art.mu.Unlock()
				if !hasClients && art.Collab != nil && len(art.Collab.Peers()) > 0 {
					hasClients = true
				}
				if hasClients {
					active = append(active, art)
				}
			}
			s.mu.RUnlock()
			for _, art := range active {
				s.rescanArtifact(art)
			}
		}
	}
}

func readRawIfExists(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

func (s *Server) rescanArtifact(art *OpenArtifact) {
	// 1. Comments check
	nowComments := readRawIfExists(filepath.Join(art.Root, "comments.json"))
	art.mu.Lock()
	commentsDiff := nowComments != art.lastComments
	if commentsDiff {
		art.lastComments = nowComments
	}
	art.mu.Unlock()
	if commentsDiff {
		s.emit(art, "comments", art.Comments.List(true), "")
	}

	// 2. DB documents check (whiteboard)
	if art.DB != nil {
		nowDB := art.DB.ReadAllText()
		art.mu.Lock()
		dbChanges := map[string]any{}
		for k, text := range nowDB {
			if art.lastDB[k] != text {
				var obj map[string]any
				if json.Unmarshal([]byte(text), &obj) == nil {
					dbChanges[k] = obj
				}
			}
		}
		for k := range art.lastDB {
			if _, ok := nowDB[k]; !ok {
				dbChanges[k] = nil
			}
		}
		art.lastDB = nowDB
		recentAgentTouch := time.Since(art.lastAgentTouch) < 850*time.Millisecond
		recentWebWrite := time.Since(art.lastWebWriteAt) < 850*time.Millisecond
		art.mu.Unlock()
		if len(dbChanges) > 0 {
			epoch, seq := art.DB.Order()
			s.emit(art, "db", map[string]any{
				"changes": dbChanges,
				"author":  "agent",
				"epoch":   epoch,
				"seq":     seq + 1,
			}, "")
			if !recentAgentTouch && !recentWebWrite {
				art.EmitAgentTrajectory("db_rescan", "", art.Title, fmt.Sprintf("同步更新了 %d 处白板图元", len(dbChanges)), "done")
			}
		}
		return
	}

	// 3. Project files check (`design`, `design-system`, `slides`, `verify`)
	if art.Sheet != nil {
		return
	}
	nextListing, err := art.Proj.List()
	if err != nil {
		return
	}
	art.mu.Lock()
	changes := map[string]*string{}
	var changedPaths []string
	for p, entry := range nextListing {
		if prev, ok := art.lastFiles[p]; !ok || prev.SHA256 != entry.SHA256 {
			h := entry.SHA256
			changes[p] = &h
			changedPaths = append(changedPaths, p)
		}
	}
	for p := range art.lastFiles {
		if _, ok := nextListing[p]; !ok {
			changes[p] = nil
			changedPaths = append(changedPaths, p)
		}
	}
	art.lastFiles = nextListing
	recentAgentTouch := time.Since(art.lastAgentTouch) < 850*time.Millisecond
	recentWebWrite := time.Since(art.lastWebWriteAt) < 850*time.Millisecond
	art.mu.Unlock()

	if len(changes) > 0 {
		art.Title = ReadIndexTitle(art.Root, art.Type)
		if art.History != nil {
			art.History.RecordProjectFiles(changedPaths, HistoryAuthor{Kind: "agent", ID: "agent", Name: "Agent"}, 0)
		}
		s.emit(art, "files", map[string]any{
			"changes": changes,
			"author":  "agent",
		}, "")
		if art.Doc != nil {
			if docState, derr := art.Doc.ReadState(); derr == nil {
				s.emit(art, "doc", docState, "")
			}
			if !recentAgentTouch && !recentWebWrite {
				sort.Strings(changedPaths)
				emittedDoc := false
				for _, rel := range changedPaths {
					if strings.HasPrefix(rel, "project/pages/") && strings.HasSuffix(strings.ToLower(rel), ".md") {
						tKey, tLabel := targetForStudioPath(art.Type, rel)
						art.EmitAgentTrajectory("doc_rescan", tKey, tLabel, "同步更新了文档页签 "+tLabel, "done")
						emittedDoc = true
						break
					}
				}
				if !emittedDoc {
					art.EmitAgentTrajectory("doc_rescan", "", art.Title, "同步更新了云文档内容", "done")
				}
			}
			return
		}
		if !recentAgentTouch && !recentWebWrite {
			sort.Strings(changedPaths)
			for _, rel := range changedPaths {
				if (strings.HasSuffix(rel, "/canvas.json") || strings.HasSuffix(rel, "/deck.json")) && len(changedPaths) > 1 {
					continue
				}
				tKey, tLabel := targetForStudioPath(art.Type, rel)
				art.EmitAgentTrajectory("file_edit", tKey, tLabel, "修改了 "+tLabel, "done")
				break
			}
		}
	}
}

func (s *Server) emit(art *OpenArtifact, eventName string, payload any, exceptClient string) {
	art.mu.Lock()
	targets := make([]*eventClient, 0, len(art.clients))
	for id, cl := range art.clients {
		if exceptClient != "" && id == exceptClient {
			continue
		}
		targets = append(targets, cl)
	}
	art.mu.Unlock()
	for _, cl := range targets {
		cl.sendFn(eventName, payload)
	}
}

// ---------- HTTP / WS / SSE Router ----------

func isLoopbackHostHeader(host string, port int) bool {
	if host == "" {
		return false
	}
	h := strings.ToLower(host)
	if colon := strings.LastIndexByte(h, ':'); colon >= 0 && !strings.HasSuffix(h, "]") {
		if pStr := h[colon+1:]; pStr != strconv.Itoa(port) && port > 0 {
			return false
		}
		h = h[:colon]
	}
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	return h == "127.0.0.1" || h == "localhost" || h == "::1" || strings.HasSuffix(h, ".localhost")
}

func (s *Server) makeHandler(isLANListener bool, port int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				sendJSONError(w, newHTTPError(500, "unavailable", fmt.Sprintf("internal error: %v", rec), nil))
			}
		}()
		if err := s.dispatchHTTP(w, r, isLANListener, port); err != nil {
			var he *HTTPError
			if errors.As(err, &he) {
				sendJSONError(w, he)
				return
			}
			sendJSONError(w, newHTTPError(500, "unavailable", err.Error(), nil))
		}
	})
}

func setBaseHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
}

func sendJSON(w http.ResponseWriter, status int, val any) error {
	setBaseHeaders(w)
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
	return nil
}

func sendJSONError(w http.ResponseWriter, he *HTTPError) {
	if he == nil {
		he = newHTTPError(500, "unavailable", "Unknown error", nil)
	}
	body := map[string]any{
		"code":    he.Code,
		"message": he.Message,
	}
	for k, v := range he.Extra {
		body[k] = v
	}
	_ = sendJSON(w, he.Status, body)
}

func readJSONBody(r *http.Request, limit int64, dst any) error {
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return newHTTPError(400, "invalid", "Failed reading request body.", nil)
	}
	if int64(len(raw)) > limit {
		return newHTTPError(413, "invalid", "Request body too large.", nil)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return newHTTPError(400, "invalid", "Body is not valid JSON.", nil)
	}
	return nil
}

func assertSameOriginWrite(r *http.Request) error {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return newHTTPError(403, "not_writer", "Cross-site write refused.", nil)
	}
	origin := r.Header.Get("Origin")
	if origin != "" && origin != "null" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return newHTTPError(403, "not_writer", "Cross-origin write refused.", nil)
		}
	}
	return nil
}

func roleAllowsWrite(role, route string) bool {
	if role == RoleOwner {
		return true
	}
	switch route {
	case "_api/presence", "_api/room/emit", "_api/viewer/rename", "_api/sheet/read", "_api/sheet/state",
		"_api/sheet/export", "_api/doc/export", "_api/slides/export", "_api/wb/export.svg",
		"_api/share":
		// Note: _api/share enforces RoleOwner inside handler when mutating sharing state.
		return true
	case "_api/sheet/widget":
		// Read/projection checked inside handler for non-editors
		return true
	case "_api/comments/create", "_api/comments/reply", "_api/comments/edit",
		"_api/comments/react", "_api/comments/resolve", "_api/comments/move",
		"_api/comments/remove", "_api/comments/send", "_api/collab/agent-act",
		"_api/doc/suggest", "_api/agent/send":
		return role == RoleCommenter || role == RoleEditor
	case "_api/publish", "_api/assets", "_api/upload", "_api/db/write", "_api/db/focus",
		"_api/sheet/send", "_api/sheet/update", "_api/sheet/import",
		"_api/history/restore", "_api/history/note", "_api/history/dismiss",
		"_api/design/system-copy", "_api/ds/generate":
		return role == RoleEditor
	default:
		if strings.HasPrefix(route, "_api/doc/") {
			return role == RoleEditor
		}
		return false
	}
}

func isAgentActorRequest(r *http.Request) bool {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-AgentLite-Actor-Kind")), "agent") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("kind")), "agent")
}

func agentIdentityForViewer(r *http.Request, viewer Viewer) (actorID, actorName, ownerName string) {
	ownerName = viewer.Name
	if viewer.Role == RoleOwner && ownerName == "Owner" {
		ownerName = "创建者"
	}
	actorName = strings.TrimSpace(r.Header.Get("X-AgentLite-Actor-Name"))
	if actorName == "" {
		if viewer.Role == RoleOwner {
			actorName = "✦ Agent Lite"
		} else {
			actorName = "✦ " + ownerName + " 的 Agent"
		}
	} else if !strings.HasPrefix(actorName, "✦") {
		actorName = "✦ " + actorName
	}
	actorID = "agent:" + viewer.ID
	return actorID, actorName, ownerName
}

func isHostMachineRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	ipStr := ip.String()
	for _, localIP := range lanhub.DetectLANIPv4s() {
		if localIP == ipStr {
			return true
		}
	}
	return false
}

func (s *Server) SetHubReturnURL(u string) {
	s.mu.Lock()
	s.hubReturnURL = strings.TrimSpace(u)
	s.mu.Unlock()
}

func (s *Server) hubReturnURLFor(r *http.Request) string {
	s.mu.RLock()
	u := s.hubReturnURL
	s.mu.RUnlock()
	if u == "" || !isHostMachineRequest(r) {
		return ""
	}
	return u
}

func hubReturnURLForRequest(r *http.Request) string {
	if !isHostMachineRequest(r) {
		return ""
	}
	host := r.Host
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		h = host
		port = ""
	}
	if h == "127.0.0.1" || strings.EqualFold(h, "localhost") || h == "::1" {
		return "/"
	}
	if port != "" {
		return "http://127.0.0.1:" + port + "/"
	}
	return "http://127.0.0.1/"
}

func (s *Server) viewerForRequest(art *OpenArtifact, r *http.Request, isLANListener bool) (Viewer, error) {
	if !isLANListener {
		name := "Owner"
		if pref := readPreferredDisplayName(r); pref != "" {
			name = pref
		}
		return Viewer{ID: "owner", Name: name, Role: RoleOwner}, nil
	}
	art.mu.Lock()
	defer art.mu.Unlock()
	if !art.lan.Enabled {
		return Viewer{}, newHTTPError(403, "not_granted", "此产物尚未开启局域网共享评审。", nil)
	}
	role := art.lan.Role
	if role == "" {
		role = RoleCommenter
	}
	// 1. Support headless LAN peer Agents via X-AgentLite-Share-Token or ?share_token=<token>.
	shareTok := strings.TrimSpace(r.Header.Get("X-AgentLite-Share-Token"))
	if shareTok == "" {
		shareTok = strings.TrimSpace(r.URL.Query().Get("share_token"))
	}
	if shareTok != "" && art.lan.Token != "" && subtle.ConstantTimeCompare([]byte(shareTok), []byte(art.lan.Token)) == 1 {
		actorName := strings.TrimSpace(r.Header.Get("X-AgentLite-Actor-Name"))
		if actorName == "" {
			actorName = strings.TrimSpace(r.URL.Query().Get("name"))
		}
		if actorName == "" {
			actorName = "局域网协作成员"
		}
		if runes := []rune(actorName); len(runes) > 36 {
			actorName = string(runes[:36])
		}
		idSuffix := sha256Hex([]byte(actorName))[:8]
		return Viewer{
			ID:   "peer-" + idSuffix,
			Name: actorName,
			Role: role,
		}, nil
	}

	explicitName := readExplicitViewerName(r)

	// 2. Existing guest cookie record (when browser accepts cookies).
	if ck, err := r.Cookie(guestCookieName(art.Root)); err == nil && ck.Value != "" {
		if idx := slices.IndexFunc(art.lan.Guests, func(g lanGuestRecord) bool { return g.Secret == ck.Value }); idx >= 0 {
			g := art.lan.Guests[idx]
			name := g.Name
			if explicitName != "" {
				name = explicitName
			}
			return Viewer{
				ID:   "guest-" + g.ID,
				Name: name,
				Role: role,
			}, nil
		}
	}

	// 3. Zero-login / cookie-free direct LAN access (supports cookie-blocking WebViews,
	//    direct /<type>/<token>/ links shared between colleagues, and daemon restarts).
	vid := readClientViewerID(r)
	if vid != "" {
		if idx := slices.IndexFunc(art.lan.Guests, func(g lanGuestRecord) bool { return g.Secret == "cid:"+vid }); idx >= 0 {
			g := art.lan.Guests[idx]
			name := g.Name
			if explicitName != "" {
				name = explicitName
			}
			return Viewer{
				ID:   "guest-" + g.ID,
				Name: name,
				Role: role,
			}, nil
		}
	}
	if vid == "" {
		if ck, err := r.Cookie(guestCookieName(art.Root)); err == nil && ck.Value != "" {
			vid = sha256Hex([]byte(ck.Value))[:8]
		} else {
			vid = clientFingerprintID(r)
		}
	}
	name := explicitName
	if name == "" {
		name = readPreferredDisplayName(r)
	}
	if name == "" {
		suffix := strings.ToUpper(vid)
		if len(suffix) > 3 {
			suffix = suffix[:3]
		}
		name = "局域网成员-" + suffix
	}
	return Viewer{
		ID:   "guest-" + vid,
		Name: name,
		Role: role,
	}, nil
}

func (s *Server) dispatchHTTP(w http.ResponseWriter, r *http.Request, isLANListener bool, port int) error {
	if !isLANListener && !isLoopbackHostHeader(r.Host, port) {
		return newHTTPError(403, "not_granted", "Unknown loopback Host.", nil)
	}
	rawPath := strings.TrimPrefix(r.URL.Path, "/")
	if rawPath == "" || rawPath == "favicon.ico" || strings.HasSuffix(rawPath, "/favicon.ico") {
		setBaseHeaders(w)
		if rawPath != "" {
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "Agent Lite Design & Office Studio (oabridge pure-Go)\n")
		return nil
	}

	segments := strings.Split(rawPath, "/")
	for i := range segments {
		dec, err := url.PathUnescape(segments[i])
		if err == nil {
			segments[i] = dec
		}
	}

	// 0. Shared `/_lan/*` front-end assets: multiplayer cursor & AI Agent trajectory
	// overlay SDK (`collab-overlay.js`) and the unified comment rail (`lo-comments.js|css`).
	if lanhub.ServeSharedAsset(w, r, rawPath) {
		return nil
	}
	if rawPath == "favicon.ico" {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	if rawPath == "api/v1/agent/status" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return sendJSON(w, http.StatusOK, map[string]any{"ok": true, "agent_name": "Agent Lite"})
	}

	// 1. LAN share invite link: `/s/<shareToken>`
	if len(segments) == 2 && segments[0] == "s" {
		return s.handleShareInvite(w, r, segments[1])
	}

	// 3. Content-addressed uploads: `/_blob/<32-hex>`
	if strings.HasPrefix(r.URL.Path, BlobPrefix) && len(segments) >= 2 {
		return s.handleBlobServe(w, r, segments[1], isLANListener)
	}

	// 4. Artifact routes: `/<type>/<token>/...`
	if len(segments) < 2 {
		return newHTTPError(404, "not_found", "Not found.", nil)
	}
	artType, token := segments[0], segments[1]
	rest := segments[2:]

	s.mu.RLock()
	art := s.byToken[token]
	s.mu.RUnlock()
	if !IsStudioType(artType) || art == nil || art.Type != artType {
		return newHTTPError(404, "not_found", "This artifact is not open here.", nil)
	}

	viewer, err := s.viewerForRequest(art, r, isLANListener)
	if err != nil {
		if strings.Contains(r.Header.Get("Accept"), "text/html") && (len(rest) == 0 || rest[0] == "" || rest[0] == "index.html") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, renderSimpleLANPage("无访问权限", err.Error()))
			return nil
		}
		return err
	}

	// Redirect `/<type>/<token>` -> `/<type>/<token>/` so relative `_api/...` URLs resolve cleanly.
	if !strings.HasSuffix(r.URL.Path, "/") && len(rest) == 0 {
		loc := r.URL.Path + "/"
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusPermanentRedirect)
		return nil
	}

	rel := strings.Join(rest, "/")
	if strings.HasPrefix(rel, "_api/") || strings.HasPrefix(rel, "api/ai-column/") {
		return s.handlePageAPI(art, rel, w, r, viewer)
	}

	if len(rest) > 0 && rest[len(rest)-1] == "support.js" {
		data := designcore.SupportJS()
		setBaseHeaders(w)
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return nil
	}

	serveProjectRel := func(projRel string) (bool, error) {
		raw, hash, rerr := art.Proj.Read(projRel)
		if rerr != nil {
			return false, rerr
		}
		mt := mimeOfPath(projRel)
		setBaseHeaders(w)
		w.Header().Set(SHAHeader, hash)
		w.Header().Set("Content-Type", mt)
		if strings.HasPrefix(mt, "text/html") || strings.HasPrefix(mt, "image/svg") {
			w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-popups allow-forms")
		}
		if strings.HasSuffix(strings.ToLower(projRel), ".woff2") || strings.HasSuffix(strings.ToLower(projRel), ".woff") || strings.HasSuffix(strings.ToLower(projRel), ".ttf") || strings.HasSuffix(strings.ToLower(projRel), ".otf") {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(raw)
		}
		return true, nil
	}

	if len(rest) > 0 && rest[0] == "project" {
		_, rerr := serveProjectRel(rel)
		return rerr
	}

	file := rel
	if file == "" || file == "index.html" {
		page, ok := EditorHTMLForType(art.Type)
		if !ok || page == "" {
			return newHTTPError(503, "unavailable", fmt.Sprintf("Editor %q unavailable.", art.Type), nil)
		}
		skin := NormalizeHostSkin(r.URL.Query().Get("al_skin"))
		if skin == "" && !isLANListener {
			skin = s.HostSkin()
		}
		page = InjectEditorHTML(page, skin, isLANListener || viewer.Role != RoleOwner)
		setBaseHeaders(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "object-src 'none'")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, page)
		}
		return nil
	}

	// Relative links from srcdoc artboards (e.g. `./ds/<ns>/tokens.css` or `./assets/...`)
	// resolve under `/<type>/<token>/<rel>`; serve matching files from `project/<rel>`.
	if ok, _ := serveProjectRel("project/" + rel); ok {
		return nil
	}

	return newHTTPError(404, "not_found", "Not found.", nil)
}

func (s *Server) handleBlobServe(w http.ResponseWriter, r *http.Request, id string, isLANListener bool) error {
	s.mu.RLock()
	var arts []*OpenArtifact
	if ref := r.Header.Get("Referer"); ref != "" {
		if u, err := url.Parse(ref); err == nil {
			parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
			if len(parts) >= 2 {
				if preferred := s.byToken[parts[1]]; preferred != nil {
					arts = append(arts, preferred)
				}
			}
		}
	}
	for _, a := range s.byID {
		if !slices.Contains(arts, a) {
			arts = append(arts, a)
		}
	}
	s.mu.RUnlock()

	for _, art := range arts {
		if isLANListener {
			if _, err := s.viewerForRequest(art, r, true); err != nil {
				continue
			}
		}
		blob, ok := art.Proj.FindBlob(id)
		if !ok {
			continue
		}
		f, err := os.Open(blob.File)
		if err != nil {
			continue
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			continue
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		if !strings.EqualFold(blob.ContentType, "application/pdf") {
			w.Header().Set("Content-Security-Policy", "sandbox")
		}
		http.ServeContent(w, r, filepath.Base(blob.File), info.ModTime(), f)
		return nil
	}
	return newHTTPError(404, "not_found", "No such upload.", nil)
}

func (s *Server) handleShareInvite(w http.ResponseWriter, r *http.Request, shareToken string) error {
	s.mu.RLock()
	art := s.byShareToken[shareToken]
	s.mu.RUnlock()

	if art == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, renderSimpleLANPage("链接已失效", "该内网评审链接已关闭或已重置，请联系创建者获取最新链接。"))
		return nil
	}
	art.mu.Lock()
	enabled := art.lan.Enabled
	role := art.lan.Role
	artToken := art.Token
	artType := art.Type
	artTitle := art.Title
	artRoot := art.Root
	art.mu.Unlock()

	if !enabled {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, renderSimpleLANPage("分享已关闭", "创建者已暂停此产物的局域网评审共享。"))
		return nil
	}

	mintAndRedirect := func(requestedName string) {
		gid := randomHex(4)
		name := sanitizeViewerName(requestedName)
		if name == "" {
			name = readPreferredDisplayName(r)
		}
		if name == "" {
			suffix := strings.ToUpper(gid)
			if len(suffix) > 3 {
				suffix = suffix[:3]
			}
			name = "局域网成员-" + suffix
		}
		guest := lanGuestRecord{
			ID:     gid,
			Secret: randomHex(20),
			Name:   name,
			Joined: time.Now().UTC().Format(time.RFC3339),
		}
		art.mu.Lock()
		art.lan.Guests = append(art.lan.Guests, guest)
		if len(art.lan.Guests) > 200 {
			art.lan.Guests = art.lan.Guests[len(art.lan.Guests)-200:]
		}
		art.saveLANStateLocked()
		art.mu.Unlock()

		http.SetCookie(w, &http.Cookie{
			Name:     guestCookieName(artRoot),
			Value:    guest.Secret,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   365 * 24 * 3600,
		})
		w.Header().Set("Location", fmt.Sprintf("/%s/%s/?lang=zh-Hans", artType, artToken))
		w.WriteHeader(http.StatusSeeOther)
	}

	if r.Method == http.MethodPost {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		vals, _ := url.ParseQuery(string(raw))
		name := sanitizeViewerName(vals.Get("name"))
		if name == "" {
			name = "内网评审员"
		}
		mintAndRedirect(name)
		return nil
	}

	// If already holds a valid guest cookie, jump straight into the editor!
	if ck, err := r.Cookie(guestCookieName(artRoot)); err == nil && ck.Value != "" {
		art.mu.Lock()
		valid := slices.ContainsFunc(art.lan.Guests, func(g lanGuestRecord) bool { return g.Secret == ck.Value })
		art.mu.Unlock()
		if valid {
			w.Header().Set("Location", fmt.Sprintf("/%s/%s/?lang=zh-Hans", artType, artToken))
			w.WriteHeader(http.StatusSeeOther)
			return nil
		}
	}

	// Zero-friction LAN entry: auto-issue a guest session and enter immediately; users can rename inside the editor.
	_ = role
	_ = artTitle
	mintAndRedirect(r.URL.Query().Get("name"))
	return nil
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return r.Replace(s)
}

func renderSimpleLANPage(title, msg string) string {
	return wrapLANCardHTML(title, fmt.Sprintf("<h1>%s</h1><p>%s</p>", htmlEscape(title), htmlEscape(msg)))
}

func wrapLANCardHTML(title, mainInner string) string {
	return `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` +
		htmlEscape(title) + `</title><style>` +
		`:root{color-scheme:light dark;--bg:#F3F4F9;--card:#FFFFFF;--fg:#1A1C21;--muted:#44474F;--line:#E2E4EA;--accent:#335CBD;--accent-fg:#FFFFFF}` +
		`@media(prefers-color-scheme:dark){:root{--bg:#1E1E22;--card:#242429;--fg:#E2E2E7;--muted:#B9B9C1;--line:#333339;--accent:#96B5EE;--accent-fg:#15161B}}` +
		`*{box-sizing:border-box}body{margin:0;min-height:100vh;display:grid;place-items:center;background:var(--bg);color:var(--fg);font:14px/1.55 "Inter",-apple-system,BlinkMacSystemFont,"PingFang SC",system-ui,sans-serif;padding:16px}` +
		`main{width:min(420px,100%);background:var(--card);border:1px solid var(--line);border-radius:14px;padding:26px}` +
		`h1{font-size:19px;margin:0 0 8px}p{margin:0 0 16px;color:var(--muted)}label{display:block;font-size:12px;margin:0 0 6px;color:var(--muted)}` +
		`input{width:100%;font:inherit;padding:9px 11px;border:1px solid var(--line);border-radius:8px;background:transparent;color:inherit;margin:0 0 14px}` +
		`button{width:100%;font:inherit;font-weight:600;padding:10px;border:0;border-radius:8px;background:var(--accent);color:var(--accent-fg);cursor:pointer}` +
		`</style></head><body><main>` + mainInner + `</main></body></html>`
}

// ---------- `_api/*` Page API Handlers ----------

func isSheetAIColumnModelRoute(route string) bool {
	switch strings.TrimPrefix(strings.TrimSpace(route), "/") {
	case "_api/sheet/ai-column/preview", "_api/sheet/ai-column/fill", "_api/sheet/ai-column/retry",
		"api/ai-column/preview", "api/ai-column/fill", "api/ai-column/retry":
		return true
	default:
		return false
	}
}

func isMutatingPageRoute(route string) bool {
	switch route {
	case "_api/comments/create", "_api/comments/reply", "_api/comments/edit",
		"_api/comments/react", "_api/comments/resolve", "_api/comments/move",
		"_api/comments/remove", "_api/comments/send", "_api/agent/send",
		"_api/history/restore", "_api/history/note", "_api/history/dismiss",
		"_api/publish", "_api/upload", "_api/db/write", "_api/db/focus",
		"_api/sheet/send", "_api/sheet/update", "_api/sheet/import",
		"_api/sheet/ai-column/preview", "_api/sheet/ai-column/fill", "_api/sheet/ai-column/retry",
		"api/ai-column/preview", "api/ai-column/fill", "api/ai-column/retry",
		"_api/doc/suggest", "_api/collab/agent-act", "_api/room/emit",
		"_api/viewer/rename", "_api/design/system-copy", "_api/ds/generate":
		return true
	default:
		return false
	}
}

func (s *Server) handlePageAPI(art *OpenArtifact, route string, w http.ResponseWriter, r *http.Request, viewer Viewer) error {
	if isSheetAIColumnModelRoute(route) && viewer.Role != RoleOwner {
		return newHTTPError(403, "not_granted", "仅文档创建者可使用 AI 调研列（避免消耗创建者的模型与联网搜索配额）。", nil)
	}
	if isMutatingPageRoute(route) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return newHTTPError(405, "method_not_allowed", "Mutating endpoint requires POST.", nil)
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		if err := assertSameOriginWrite(r); err != nil {
			return err
		}
		if !roleAllowsWrite(viewer.Role, route) {
			return newHTTPError(403, "not_writer", "当前评审链接为「仅批注与试玩」模式，禁止直接覆盖源文件（如需协同改稿请由创建者切换权限）。", nil)
		}
	}

	authorTag := "owner"
	if viewer.Role != RoleOwner {
		authorTag = "guest:" + viewer.Name
	}

	switch route {
	case "_api/session":
		s.mu.RLock()
		hasBroker := s.broker != nil
		s.mu.RUnlock()
		uploadMax := int64(25 << 20)
		if art.Type == TypeDesign {
			uploadMax = 200 << 20
		} else if art.Type == TypeSlides || art.Type == TypeWhiteboard || art.Type == TypeCanvas {
			uploadMax = 32 << 20
		}
		stores := map[string]any{
			"comments": true,
		}
		if art.Type == TypeDesign || art.Type == TypeSlides {
			stores["systemCopy"] = true
		}
		if art.DB != nil {
			stores["db"] = true
		}
		if art.History != nil {
			stores["history"] = true
		}
		if art.Sheet != nil {
			stores["sheet"] = true
		}
		if art.Doc != nil {
			stores["doc"] = true
		}
		if viewer.Role == RoleOwner && hasBroker {
			stores["sample"] = true
		}
		return sendJSON(w, http.StatusOK, map[string]any{
			"artifact": map[string]any{
				"id":    art.ID,
				"title": ReadIndexTitle(art.Root, art.Type),
				"type":  art.Type,
			},
			"viewer":         viewer,
			"agent":          s.agentStatusOf(art),
			"hub_url":        s.hubReturnURLFor(r),
			"uploadMaxBytes": uploadMax,
			"stores":         stores,
		})

	case "_api/viewer/rename":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		var body struct {
			Name string `json:"name"`
		}
		if err := readJSONBody(r, 4096, &body); err != nil {
			return err
		}
		newName := sanitizeViewerName(body.Name)
		if newName == "" {
			return newHTTPError(400, "invalid", "署名不能为空。", nil)
		}
		matchedCookie := false
		if ck, err := r.Cookie(guestCookieName(art.Root)); err == nil && ck.Value != "" {
			art.mu.Lock()
			for i := range art.lan.Guests {
				if art.lan.Guests[i].Secret == ck.Value {
					art.lan.Guests[i].Name = newName
					art.saveLANStateLocked()
					matchedCookie = true
					break
				}
			}
			art.mu.Unlock()
		}
		if !matchedCookie && viewer.Role != RoleOwner {
			vid := readClientViewerID(r)
			if vid == "" {
				vid = sanitizeViewerID(strings.TrimPrefix(viewer.ID, "guest-"))
			}
			if vid != "" {
				secret := "cid:" + vid
				art.mu.Lock()
				updatedRec := false
				for i := range art.lan.Guests {
					if art.lan.Guests[i].Secret == secret {
						art.lan.Guests[i].Name = newName
						updatedRec = true
						break
					}
				}
				if !updatedRec {
					art.lan.Guests = append(art.lan.Guests, lanGuestRecord{
						ID:     vid,
						Secret: secret,
						Name:   newName,
						Joined: time.Now().UTC().Format(time.RFC3339),
					})
					if len(art.lan.Guests) > 200 {
						art.lan.Guests = art.lan.Guests[len(art.lan.Guests)-200:]
					}
				}
				art.saveLANStateLocked()
				art.mu.Unlock()
				http.SetCookie(w, &http.Cookie{
					Name:     guestCookieName(art.Root),
					Value:    secret,
					Path:     "/",
					HttpOnly: true,
					SameSite: http.SameSiteLaxMode,
					MaxAge:   365 * 24 * 3600,
				})
			}
		}
		http.SetCookie(w, &http.Cookie{
			Name:     guestDisplayNameCookie,
			Value:    url.QueryEscape(newName),
			Path:     "/",
			HttpOnly: false,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   365 * 24 * 3600,
		})
		updated := Viewer{ID: viewer.ID, Name: newName, Role: viewer.Role}
		return sendJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"name":   newName,
			"viewer": updated,
		})

	case "_api/files":
		files, err := art.Proj.List()
		if err != nil {
			return err
		}
		return sendJSON(w, http.StatusOK, map[string]any{"files": files})

	case "_api/file":
		relPath := r.URL.Query().Get("path")
		raw, hash, err := art.Proj.Read(relPath)
		if err != nil {
			return err
		}
		mt := mimeOfPath(relPath)
		setBaseHeaders(w)
		w.Header().Set(SHAHeader, hash)
		w.Header().Set("Content-Type", mt)
		if !strings.HasPrefix(strings.ToLower(mt), "application/pdf") {
			w.Header().Set("Content-Security-Policy", "sandbox")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return nil

	case "_api/publish":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		var body struct {
			Files  map[string]json.RawMessage `json:"files"`
			Client string                     `json:"client"`
		}
		if err := readJSONBody(r, 64<<20, &body); err != nil {
			return err
		}
		hashes, err := art.Proj.Publish(body.Files)
		if err != nil {
			return err
		}
		if len(hashes) > 0 {
			art.mu.Lock()
			art.lastWebWriteAt = time.Now()
			if art.lastFiles == nil {
				art.lastFiles = map[string]FileHashEntry{}
			}
			var touched []string
			for p, h := range hashes {
				touched = append(touched, p)
				if h == nil {
					delete(art.lastFiles, p)
				} else {
					var sz int64
					if abs, rerr := art.Proj.ResolveJailed(p); rerr == nil {
						if st, serr := os.Stat(abs); serr == nil {
							sz = st.Size()
						}
					}
					art.lastFiles[p] = FileHashEntry{SHA256: *h, Size: sz}
				}
			}
			art.Title = ReadIndexTitle(art.Root, art.Type)
			art.mu.Unlock()
			authorKind := "person"
			if isAgentActorRequest(r) {
				authorKind = "agent"
				aID, aName, oName := agentIdentityForViewer(r, viewer)
				sort.Strings(touched)
				for _, rel := range touched {
					if (strings.HasSuffix(rel, "/canvas.json") || strings.HasSuffix(rel, "/deck.json")) && len(touched) > 1 {
						continue
					}
					tKey, tLabel := targetForStudioPath(art.Type, rel)
					art.EmitAgentTrajectoryAs(aID, aName, oName, "publish", tKey, tLabel, "更新了 "+tLabel, "done", 0, 0)
					break
				}
			}
			if art.History != nil {
				art.History.RecordProjectFiles(touched, HistoryAuthor{Kind: authorKind, ID: viewer.ID, Name: viewer.Name}, 0)
			}
			s.emit(art, "files", map[string]any{
				"changes": hashes,
				"author":  authorTag,
			}, body.Client)
		}
		return sendJSON(w, http.StatusOK, map[string]any{"hashes": hashes})

	case "_api/assets", "_api/upload":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		defer r.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(r.Body, (200<<20)+1))
		if err != nil || len(raw) == 0 {
			return newHTTPError(400, "invalid", "Empty upload.", nil)
		}
		if len(raw) > (200 << 20) {
			return newHTTPError(413, "invalid", "Upload exceeds 200 MB.", nil)
		}
		ct := r.Header.Get("Content-Type")
		if ct == "" || ct == "application/octet-stream" {
			ct = mimeOfPath(r.URL.Query().Get("name"))
		}
		blob, err := art.Proj.PutBlob(raw, ct)
		if err != nil {
			return err
		}
		return sendJSON(w, http.StatusOK, map[string]any{
			"id":          blob.ID,
			"url":         BlobPrefix + blob.ID,
			"sizeBytes":   blob.Size,
			"contentType": blob.ContentType,
		})

	case "_api/events":
		return s.handleEventsStream(art, w, r, viewer)

	case "_api/collab/ws":
		if art.Collab == nil {
			return newHTTPError(503, "unavailable", "Collab room is not initialized.", nil)
		}
		q := r.URL.Query()
		tab := strings.TrimSpace(q.Get("tab"))
		peerID := viewer.ID
		if tab != "" {
			if len(tab) > 12 {
				tab = tab[:12]
			}
			peerID = peerID + "-" + tab
		}
		dispName := viewer.Name
		if viewer.Role == RoleOwner && dispName == "Owner" {
			dispName = "创建者"
		}
		if qName := sanitizeViewerName(q.Get("name")); qName != "" {
			dispName = qName
		}
		kind := "human"
		ownerName := dispName
		if isAgentActorRequest(r) {
			kind = "agent"
			_, dispName, ownerName = agentIdentityForViewer(r, viewer)
		}
		r2 := r.Clone(r.Context())
		q2 := r2.URL.Query()
		q2.Set("peer_id", peerID)
		q2.Set("name", dispName)
		q2.Set("kind", kind)
		q2.Set("owner", ownerName)
		r2.URL.RawQuery = q2.Encode()
		art.Collab.ServeWS(w, r2, viewer.Role)
		return nil

	case "_api/collab/agent-act":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		if art.Collab == nil {
			return newHTTPError(503, "unavailable", "Collab room is not initialized.", nil)
		}
		var act lanhub.AgentTrajectoryEvent
		if err := readJSONBody(r, 128<<10, &act); err != nil {
			return err
		}
		aID, aName, oName := agentIdentityForViewer(r, viewer)
		if strings.TrimSpace(act.ActorID) == "" {
			act.ActorID = aID
		}
		if strings.TrimSpace(act.ActorName) == "" {
			act.ActorName = aName
		}
		if strings.TrimSpace(act.OwnerName) == "" {
			act.OwnerName = oName
		}
		art.EmitAgentTrajectoryAs(act.ActorID, act.ActorName, act.OwnerName, act.ActionKind, act.TargetKey, act.TargetLabel, act.Summary, act.Phase, act.NormX, act.NormY)
		return sendJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "_api/presence":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		var body struct {
			Client string         `json:"client"`
			Patch  map[string]any `json:"patch"`
		}
		if err := readJSONBody(r, 256<<10, &body); err != nil {
			return err
		}
		if body.Client == "" {
			return newHTTPError(400, "invalid", "client is required.", nil)
		}
		art.mu.Lock()
		ps := art.peers[body.Client]
		if ps == nil {
			ps = &peerState{ID: body.Client, Kind: "person", Name: viewer.Name, State: map[string]any{}}
			art.peers[body.Client] = ps
		}
		ps.Name = viewer.Name
		for k, v := range body.Patch {
			if v == nil {
				delete(ps.State, k)
			} else {
				ps.State[k] = v
			}
		}
		if vc, hasVC := body.Patch["viewContext"]; hasVC && viewer.Role == RoleOwner {
			ctxBytes, _ := json.MarshalIndent(map[string]any{
				"at":      time.Now().UTC().Format(time.RFC3339),
				"client":  body.Client,
				"context": vc,
			}, "", "  ")
			_ = writeFileAtomic(filepath.Join(art.Root, "_agent", "view-context.json"), append(ctxBytes, '\n'), 0o644)
		}
		peers := art.peerListLocked()
		art.mu.Unlock()
		s.emit(art, "peers", peers, "")
		return sendJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "_api/peers":
		art.mu.Lock()
		peers := art.peerListLocked()
		art.mu.Unlock()
		return sendJSON(w, http.StatusOK, map[string]any{"peers": peers})

	case "_api/participants":
		art.mu.Lock()
		parts := []map[string]any{{"id": "owner", "name": "Owner", "owner": true}}
		for _, g := range art.lan.Guests {
			parts = append(parts, map[string]any{"id": "guest-" + g.ID, "name": g.Name})
		}
		art.mu.Unlock()
		return sendJSON(w, http.StatusOK, map[string]any{"participants": parts})

	case "_api/room/emit":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		var body struct {
			Client string `json:"client"`
			Topic  string `json:"topic"`
			Data   any    `json:"data"`
		}
		if err := readJSONBody(r, 256<<10, &body); err != nil {
			return err
		}
		s.emit(art, "room", map[string]any{
			"from":  body.Client,
			"topic": body.Topic,
			"data":  body.Data,
		}, body.Client)
		return sendJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "_api/downloads":
		if viewer.Role != RoleOwner {
			return newHTTPError(403, "not_granted", "Only the owner can save directly to Downloads.", nil)
		}
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		defer r.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(r.Body, 100<<20))
		if err != nil {
			return err
		}
		name := filepath.Base(strings.TrimSpace(r.URL.Query().Get("name")))
		if name == "" || name == "." || name == "/" {
			name = "export.bin"
		}
		if err := os.MkdirAll(s.downloads, 0o755); err != nil {
			return err
		}
		target := uniqueDownloadPath(s.downloads, name)
		if err := writeFileAtomic(target, raw, 0o644); err != nil {
			return err
		}
		return sendJSON(w, http.StatusOK, map[string]any{"savedTo": target})

	// ---------- Whiteboard DB Routes ----------
	case "_api/db/get":
		if art.DB == nil {
			return newHTTPError(404, "not_found", "This artifact has no db store.", nil)
		}
		doc, err := art.DB.Get(r.URL.Query().Get("path"))
		if err != nil {
			return err
		}
		return sendJSON(w, http.StatusOK, map[string]any{"data": doc})

	case "_api/db/list":
		if art.DB == nil {
			return newHTTPError(404, "not_found", "This artifact has no db store.", nil)
		}
		epoch, seq, docs, err := art.DB.List(r.URL.Query().Get("collection"))
		if err != nil {
			return err
		}
		return sendJSON(w, http.StatusOK, map[string]any{
			"epoch":     epoch,
			"seq":       seq,
			"documents": docs,
		})

	case "_api/db/oplog":
		if art.DB == nil {
			return newHTTPError(404, "not_found", "This artifact has no db store.", nil)
		}
		sinceSeq, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("since")), 10, 64)
		sinceEpoch := strings.TrimSpace(r.URL.Query().Get("epoch"))
		epoch, headSeq, entries, needFull := art.DB.ChangesSince(sinceEpoch, sinceSeq)
		return sendJSON(w, http.StatusOK, map[string]any{
			"epoch":          epoch,
			"seq":            headSeq,
			"entries":        entries,
			"need_full_sync": needFull,
		})

	case "_api/db/focus":
		if art.DB == nil {
			return newHTTPError(404, "not_found", "This artifact has no db store.", nil)
		}
		if r.Method == http.MethodGet {
			return sendJSON(w, http.StatusOK, map[string]any{"locks": art.DB.ListFocus()})
		}
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "GET or POST only.", nil)
		}
		var body struct {
			Action    string `json:"action"` // "acquire" | "release"
			ElementID string `json:"element_id"`
			Client    string `json:"client"`
			Name      string `json:"name"`
			Color     string `json:"color"`
		}
		if err := readJSONBody(r, 32<<10, &body); err != nil {
			return err
		}
		holderID := strings.TrimSpace(body.Client)
		if holderID == "" {
			holderID = viewer.ID
		}
		holderName := strings.TrimSpace(body.Name)
		if holderName == "" {
			holderName = viewer.Name
		}
		if strings.EqualFold(strings.TrimSpace(body.Action), "release") {
			locks := art.DB.ReleaseFocus(body.ElementID, holderID)
			s.emit(art, "focus", map[string]any{"locks": locks}, holderID)
			return sendJSON(w, http.StatusOK, map[string]any{"ok": true, "locks": locks})
		}
		lk, holder, ok := art.DB.AcquireFocus(body.ElementID, holderID, holderName, body.Color, defaultFocusTTL)
		if !ok {
			return sendJSON(w, http.StatusConflict, map[string]any{
				"ok":     false,
				"locked": true,
				"holder": holder,
			})
		}
		locks := art.DB.ListFocus()
		s.emit(art, "focus", map[string]any{"locks": locks}, holderID)
		return sendJSON(w, http.StatusOK, map[string]any{"ok": true, "lock": lk, "locks": locks})

	case "_api/db/write":
		if art.DB == nil {
			return newHTTPError(404, "not_found", "This artifact has no db store.", nil)
		}
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		var body struct {
			OpID   string      `json:"op_id"`
			Writes []DbWriteOp `json:"writes"`
			Client string      `json:"client"`
			Force  bool        `json:"force"`
		}
		if err := readJSONBody(r, 64<<20, &body); err != nil {
			return err
		}
		actorID := strings.TrimSpace(body.Client)
		if actorID == "" {
			actorID = viewer.ID
		}
		actorKind := "human"
		if isAgentActorRequest(r) {
			actorKind = "agent"
		}
		epoch, seq, changes, docs, err := art.DB.WriteWithMeta(body.OpID, actorID, actorKind, body.Force, body.Writes)
		if err != nil {
			return err
		}
		art.mu.Lock()
		art.lastWebWriteAt = time.Now()
		art.lastDB = art.DB.ReadAllText()
		art.Title = ReadIndexTitle(art.Root, art.Type)
		art.mu.Unlock()
		if len(changes) > 0 {
			s.emit(art, "db", map[string]any{
				"changes": changes,
				"author":  body.Client,
				"epoch":   epoch,
				"seq":     seq,
			}, body.Client)
			if isAgentActorRequest(r) {
				aID, aName, oName := agentIdentityForViewer(r, viewer)
				art.EmitAgentTrajectoryAs(aID, aName, oName, "db_write", "", art.Title, fmt.Sprintf("更新了 %d 处白板图元", len(changes)), "done", 0, 0)
			}
		}
		return sendJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"epoch":     epoch,
			"seq":       seq,
			"documents": docs,
		})

	// ---------- Comments & Red-Pen Annotation Routes ----------
	case "_api/comments":
		return sendJSON(w, http.StatusOK, map[string]any{"threads": art.Comments.List(true)})

	case "_api/comments/create":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		var body struct {
			Input CommentCreateInput `json:"input"`
		}
		if err := readJSONBody(r, 20<<20, &body); err != nil {
			return err
		}
		author := CommentAuthor{Kind: "person", Name: viewer.Name}
		isAgent := isAgentActorRequest(r)
		if isAgent {
			_, aName, _ := agentIdentityForViewer(r, viewer)
			author = CommentAuthor{Kind: "agent", Name: strings.TrimSpace(strings.TrimPrefix(aName, "✦"))}
		}
		thread, err := art.Comments.Create(body.Input, author)
		if err != nil {
			return err
		}
		s.syncCommentsCacheAndBroadcast(art)
		if isAgent {
			aID, aName, oName := agentIdentityForViewer(r, viewer)
			lbl := strings.TrimSpace(thread.Label)
			summary := fmt.Sprintf("添加了批注 #%d", thread.N)
			if lbl != "" {
				summary = fmt.Sprintf("在「%s」添加了批注 #%d", lbl, thread.N)
			}
			art.EmitAgentTrajectoryAs(aID, aName, oName, "comment_create", "comment:"+strconv.Itoa(thread.N), fmt.Sprintf("#%d %s", thread.N, lbl), summary, "done", 0, 0)
		} else if art.Collab != nil {
			disp := viewer.Name
			if viewer.Role == RoleOwner && disp == "Owner" {
				disp = "创建者"
			}
			art.Collab.EmitRoomEvent(lanhub.Participant{ID: viewer.ID, Name: disp, Role: viewer.Role}, lanhub.RoomEvent{
				Kind:    "comment_create",
				Payload: map[string]any{"n": thread.N, "label": thread.Label},
			})
		}
		if !isAgent && s.mentionsAgent(body.Input.Text) {
			if updated, err := art.Comments.MarkDelivered(thread.ID, "delivered"); err == nil {
				thread = updated
			}
			s.syncCommentsCacheAndBroadcast(art)
			s.deliverCommentWake(art, thread, viewer, body.Input.Text, nil)
		}
		return sendJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case "_api/comments/reply":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		var body struct {
			ThreadID   string           `json:"threadId"`
			Text       string           `json:"text"`
			To         []string         `json:"to"`
			Assignee   *string          `json:"assignee"`
			Annotation map[string]any   `json:"annotation"`
			ReplyTo    *CommentReplyRef `json:"replyTo"`
		}
		if err := readJSONBody(r, 20<<20, &body); err != nil {
			return err
		}
		author := CommentAuthor{Kind: "person", Name: viewer.Name}
		isAgent := isAgentActorRequest(r)
		if isAgent {
			_, aName, _ := agentIdentityForViewer(r, viewer)
			author = CommentAuthor{Kind: "agent", Name: strings.TrimSpace(strings.TrimPrefix(aName, "✦"))}
		}
		thread, err := art.Comments.ReplyTo(body.ThreadID, body.Text, author, body.To, body.Assignee, body.Annotation, false, body.ReplyTo)
		if err != nil {
			return err
		}
		s.syncCommentsCacheAndBroadcast(art)
		if isAgent {
			aID, aName, oName := agentIdentityForViewer(r, viewer)
			art.EmitAgentTrajectoryAs(aID, aName, oName, "comment_reply", "comment:"+strconv.Itoa(thread.N), fmt.Sprintf("#%d", thread.N), fmt.Sprintf("回复了批注 #%d", thread.N), "done", 0, 0)
		} else if s.mentionsAgent(body.Text) {
			_, _ = art.Comments.MarkDelivered(thread.ID, "delivered")
			s.syncCommentsCacheAndBroadcast(art)
			s.deliverCommentWake(art, thread, viewer, body.Text, nil)
		}
		return sendJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case "_api/comments/asset":
		q := r.URL.Query()
		raw, mt, err := art.Comments.ReadPicture(q.Get("thread"), q.Get("message"), q.Get("file"))
		if err != nil {
			return err
		}
		setBaseHeaders(w)
		w.Header().Set("Content-Type", mt)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return nil

	case "_api/comments/edit":
		var body struct {
			ThreadID  string   `json:"threadId"`
			MessageID string   `json:"messageId"`
			Text      string   `json:"text"`
			To        []string `json:"to"`
		}
		if err := readJSONBody(r, 256<<10, &body); err != nil {
			return err
		}
		thread, err := art.Comments.Edit(body.ThreadID, body.MessageID, body.Text, body.To)
		if err != nil {
			return err
		}
		s.syncCommentsCacheAndBroadcast(art)
		return sendJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case "_api/comments/react":
		var body struct {
			ThreadID  string `json:"threadId"`
			MessageID string `json:"messageId"`
			Emoji     string `json:"emoji"`
			On        bool   `json:"on"`
		}
		if err := readJSONBody(r, 256<<10, &body); err != nil {
			return err
		}
		thread, err := art.Comments.React(body.ThreadID, body.MessageID, body.Emoji, CommentAuthor{Kind: "person", Name: viewer.Name}, body.On)
		if err != nil {
			return err
		}
		s.syncCommentsCacheAndBroadcast(art)
		return sendJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case "_api/comments/resolve":
		var body struct {
			ThreadID string `json:"threadId"`
			Resolved bool   `json:"resolved"`
		}
		if err := readJSONBody(r, 256<<10, &body); err != nil {
			return err
		}
		author := CommentAuthor{Kind: "person", Name: viewer.Name}
		isAgent := isAgentActorRequest(r)
		if isAgent {
			_, aName, _ := agentIdentityForViewer(r, viewer)
			author = CommentAuthor{Kind: "agent", Name: strings.TrimSpace(strings.TrimPrefix(aName, "✦"))}
		}
		thread, err := art.Comments.SetResolved(body.ThreadID, body.Resolved, author)
		if err != nil {
			return err
		}
		s.syncCommentsCacheAndBroadcast(art)
		if isAgent {
			aID, aName, oName := agentIdentityForViewer(r, viewer)
			verb := "标记解决批注 #" + strconv.Itoa(thread.N)
			if !body.Resolved {
				verb = "重新打开批注 #" + strconv.Itoa(thread.N)
			}
			art.EmitAgentTrajectoryAs(aID, aName, oName, "comment_resolve", "comment:"+strconv.Itoa(thread.N), fmt.Sprintf("#%d", thread.N), verb, "done", 0, 0)
		}
		return sendJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case "_api/comments/move":
		var body struct {
			ThreadID string         `json:"threadId"`
			Anchor   string         `json:"anchor"`
			Location map[string]any `json:"location"`
			From     string         `json:"from"`
		}
		if err := readJSONBody(r, 256<<10, &body); err != nil {
			return err
		}
		thread, err := art.Comments.Move(body.ThreadID, body.Anchor, body.Location, body.From)
		if err != nil {
			return err
		}
		s.syncCommentsCacheAndBroadcast(art)
		return sendJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case "_api/comments/remove":
		var body struct {
			ThreadID  string `json:"threadId"`
			MessageID string `json:"messageId"`
		}
		if err := readJSONBody(r, 256<<10, &body); err != nil {
			return err
		}
		threads, err := art.Comments.Remove(body.ThreadID, body.MessageID)
		if err != nil {
			return err
		}
		s.syncCommentsCacheAndBroadcast(art)
		return sendJSON(w, http.StatusOK, map[string]any{"threads": threads})

	case "_api/comments/send":
		var body struct {
			ThreadID          string `json:"threadId"`
			Unasked           bool   `json:"unasked"`
			UserText          string `json:"userText"`
			SelectionSnapshot any    `json:"selectionSnapshot"`
		}
		if err := readJSONBody(r, 512<<10, &body); err != nil {
			return err
		}
		thread, err := art.Comments.MarkDelivered(body.ThreadID, "delivered")
		if err != nil {
			return err
		}
		s.syncCommentsCacheAndBroadcast(art)
		s.deliverCommentWake(art, thread, viewer, body.UserText, body.SelectionSnapshot)
		return sendJSON(w, http.StatusOK, map[string]any{"thread": thread})

	case "_api/agent/send":
		var body struct {
			Deliver string `json:"deliver"`
			Request struct {
				Kind    string `json:"kind"`
				Title   string `json:"title"`
				Prompt  string `json:"prompt"`
				Context any    `json:"context"`
			} `json:"request"`
		}
		if err := readJSONBody(r, 512<<10, &body); err != nil {
			return err
		}
		reqID := "req_" + randomHex(6)
		deliver := body.Deliver
		if deliver == "" {
			deliver = "send"
		}
		prompt := strings.TrimSpace(body.Request.Prompt)
		if prompt == "" {
			prompt = strings.TrimSpace(body.Request.Title)
		}
		s.fireWake(WakeEvent{
			ArtifactID:    art.ID,
			ArtifactType:  art.Type,
			ArtifactTitle: ReadIndexTitle(art.Root, art.Type),
			Root:          art.Root,
			SessionID:     art.SessionID,
			SenderName:    viewer.Name,
			SenderRole:    viewer.Role,
			Title:         body.Request.Title,
			Prompt:        fmt.Sprintf("[Studio %s · %s (%s)]\n%s", StudioTypeTitle(art.Type), ReadIndexTitle(art.Root, art.Type), art.Root, prompt),
			Deliver:       deliver,
		})
		return sendJSON(w, http.StatusOK, map[string]any{
			"id":     reqID,
			"status": "delivered",
		})

	// ---------- Version History Routes ----------
	case "_api/history":
		if art.History == nil {
			return sendJSON(w, http.StatusOK, map[string]any{"versions": []any{}, "notices": []any{}})
		}
		return sendJSON(w, http.StatusOK, art.History.List())

	case "_api/history/files":
		if art.History == nil {
			return sendJSON(w, http.StatusOK, map[string]any{"files": map[string]any{}})
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		return sendJSON(w, http.StatusOK, map[string]any{"files": art.History.FilesAt(n)})

	case "_api/history/file":
		if art.History == nil {
			return newHTTPError(404, "not_found", "No history.", nil)
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		p := r.URL.Query().Get("path")
		raw, sha, err := art.History.FileAt(n, p)
		if err != nil {
			return err
		}
		setBaseHeaders(w)
		w.Header().Set(SHAHeader, sha)
		w.Header().Set("Content-Type", mimeOfPath(p))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return nil

	case "_api/history/diff":
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		p := r.URL.Query().Get("path")
		var beforeText, afterText string
		if art.History != nil {
			if raw, _, err := art.History.FileAt(n-1, p); err == nil {
				beforeText = string(raw)
			}
			if raw, _, err := art.History.FileAt(n, p); err == nil {
				afterText = string(raw)
			}
		}
		return sendJSON(w, http.StatusOK, map[string]any{
			"path":   p,
			"before": beforeText,
			"after":  afterText,
		})

	case "_api/history/restore":
		if art.History == nil {
			return newHTTPError(404, "not_found", "No history.", nil)
		}
		var body struct {
			N      int      `json:"n"`
			Paths  []string `json:"paths"`
			Client string   `json:"client"`
		}
		if err := readJSONBody(r, 256<<10, &body); err != nil {
			return err
		}
		newN, changes, err := art.History.Restore(body.N, body.Paths, HistoryAuthor{Kind: "person", ID: viewer.ID, Name: viewer.Name})
		if err != nil {
			return err
		}
		art.mu.Lock()
		art.lastFiles, _ = art.Proj.List()
		art.mu.Unlock()
		if len(changes) > 0 {
			s.emit(art, "files", map[string]any{"changes": changes, "author": authorTag}, "")
		}
		return sendJSON(w, http.StatusOK, map[string]any{"n": newN, "changes": changes})

	case "_api/history/note":
		if art.History == nil {
			return sendJSON(w, http.StatusOK, map[string]any{"ok": true})
		}
		var body struct {
			N    int    `json:"n"`
			Note string `json:"note"`
		}
		if err := readJSONBody(r, 32<<10, &body); err != nil {
			return err
		}
		if err := art.History.SetNote(body.N, body.Note); err != nil {
			return err
		}
		return sendJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "_api/history/dismiss":
		return sendJSON(w, http.StatusOK, map[string]any{"ok": true})

	// ---------- LAN Share Info / Toggle Route ----------
	case "_api/share":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			info, err := s.GetLANShare(art.ID)
			if err != nil {
				return err
			}
			return sendJSON(w, http.StatusOK, info)
		}
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "GET or POST only.", nil)
		}
		var body struct {
			Enabled    *bool  `json:"enabled"`
			Role       string `json:"role"`
			ResetToken bool   `json:"reset_token"`
			ResetAlt   bool   `json:"resetToken"`
		}
		if err := readJSONBody(r, 16<<10, &body); err != nil {
			return err
		}
		if body.Enabled == nil && strings.TrimSpace(body.Role) == "" && !body.ResetToken && !body.ResetAlt {
			info, err := s.GetLANShare(art.ID)
			if err != nil {
				return err
			}
			return sendJSON(w, http.StatusOK, info)
		}
		if viewer.Role != RoleOwner {
			return newHTTPError(403, "not_granted", "仅创建者可更改局域网共享权限。", nil)
		}
		enabled := true
		if body.Enabled != nil {
			enabled = *body.Enabled
		}
		info, err := s.SetLANShare(art.ID, enabled, strings.ToLower(strings.TrimSpace(body.Role)), body.ResetToken || body.ResetAlt)
		if err != nil {
			return err
		}
		return sendJSON(w, http.StatusOK, info)

	// ---------- Slides PowerPoint (.pptx) Export Route ----------
	case "_api/slides/export":
		if art.Type != TypeSlides {
			return newHTTPError(404, "not_found", "This artifact is not a Slides deck.", nil)
		}
		fileName, data, err := slidescore.ExportPPTX(art.Root)
		if err != nil {
			return err
		}
		setBaseHeaders(w)
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.presentationml.presentation")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q; filename*=UTF-8''%s`, "presentation.pptx", url.PathEscape(fileName)))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return nil

	// ---------- Design System Compile Route ----------
	case "_api/ds/generate":
		if r.Method != http.MethodPost {
			return newHTTPError(405, "invalid", "POST only.", nil)
		}
		if art.Type != TypeDesignSystem {
			return newHTTPError(404, "not_found", "This artifact is not a Design System.", nil)
		}
		written, err := s.GenerateDesignSystem(art.Root)
		if err != nil {
			return err
		}
		return sendJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"files":     written,
			"generated": written,
		})

	// ---------- Whiteboard / Velvet Canvas Standalone SVG Export Routes ----------
	case "_api/wb/export.svg", "_api/canvas/export.svg":
		if art.DB == nil {
			return newHTTPError(404, "not_found", "This artifact has no canvas/whiteboard store.", nil)
		}
		var svgBytes []byte
		var err error
		fileName := "whiteboard.svg"
		if art.Type == TypeCanvas {
			svgBytes, err = canvascore.ExportSVG(art.DB.ReadAllText())
			fileName = "velvet-canvas.svg"
		} else {
			svgBytes, err = wbcore.ExportSVG(art.DB.ReadAllText())
		}
		if err != nil {
			return err
		}
		setBaseHeaders(w)
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, fileName))
		w.Header().Set("Content-Length", strconv.Itoa(len(svgBytes)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(svgBytes)
		}
		return nil

	// ---------- Design System Copy Route ----------
	case "_api/design/system-copy":
		var body struct {
			Namespace string `json:"namespace"`
			Action    string `json:"action"`
		}
		if err := readJSONBody(r, 4096, &body); err != nil {
			return err
		}
		return s.handleDesignSystemCopy(art, body.Namespace, body.Action, viewer, w)

	// ---------- HostBroker Model Sampling Routes (`_api/sample*`) ----------
	case "_api/sample/state":
		if viewer.Role != RoleOwner {
			return newHTTPError(403, "not_granted", "Only the owner can ask a model.", nil)
		}
		return sendJSON(w, http.StatusOK, map[string]any{"state": "granted"})

	case "_api/sample/limits":
		if viewer.Role != RoleOwner {
			return newHTTPError(403, "not_granted", "Only the owner can ask a model.", nil)
		}
		return sendJSON(w, http.StatusOK, map[string]any{
			"maxPromptBytes": 256 * 1024,
			"modelTiers":     []string{"default", "quick", "complex", "inherit"},
		})

	case "_api/sample/tool":
		return sendJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "_api/sample":
		if viewer.Role != RoleOwner {
			return newHTTPError(403, "not_granted", "Only the owner can ask a model.", nil)
		}
		return s.handleSampleStream(art, w, r)

	case "_api/mcp/tools":
		if viewer.Role != RoleOwner {
			return newHTTPError(403, "not_granted", "Only the owner can use connectors.", nil)
		}
		return sendJSON(w, http.StatusOK, map[string]any{"servers": []any{}})
	}

	if strings.HasPrefix(route, "_api/sheet/") || strings.HasPrefix(route, "api/ai-column/") {
		if isSheetAIColumnModelRoute(route) && viewer.Role != RoleOwner {
			return newHTTPError(403, "not_granted", "仅文档创建者可使用 AI 调研列（避免消耗创建者的模型与联网搜索配额）。", nil)
		}
		if art.Sheet == nil {
			return newHTTPError(404, "not_found", "This artifact is not a Sheet.", nil)
		}
		sv := SheetViewer{
			ID:      viewer.ID,
			Name:    viewer.Name,
			CanEdit: viewer.Role == RoleOwner || viewer.Role == RoleEditor,
			IsOwner: viewer.Role == RoleOwner,
		}
		handled, summary, err := art.Sheet.ServeAPI(route, w, r, sv)
		if err != nil {
			return err
		}
		if handled {
			if summary != "" && isAgentActorRequest(r) {
				aID, aName, oName := agentIdentityForViewer(r, viewer)
				art.EmitAgentTrajectoryAs(aID, aName, oName, "sheet_api", "", art.Sheet.Title(), summary, "done", 0, 0)
			}
			return nil
		}
	}

	if strings.HasPrefix(route, "_api/doc/") {
		if art.Doc == nil {
			return newHTTPError(404, "not_found", "This artifact is not a Docs project.", nil)
		}
		canEdit := viewer.Role == RoleOwner || viewer.Role == RoleEditor || (route == "_api/doc/suggest" && viewer.Role == RoleCommenter)
		handled, summary, err := art.Doc.ServeAPI(route, w, r, viewer.ID, viewer.Name, canEdit)
		if err != nil {
			return err
		}
		if handled {
			if r.Method == http.MethodPost && route != "_api/doc/export" && summary != "" {
				nextListing, _ := art.Proj.List()
				art.mu.Lock()
				art.lastWebWriteAt = time.Now()
				art.lastFiles = nextListing
				art.Title = ReadIndexTitle(art.Root, art.Type)
				art.mu.Unlock()
			}
			if summary != "" && isAgentActorRequest(r) {
				aID, aName, oName := agentIdentityForViewer(r, viewer)
				art.EmitAgentTrajectoryAs(aID, aName, oName, "doc_api", "", art.Title, summary, "done", 0, 0)
			}
			return nil
		}
	}

	return newHTTPError(404, "not_found", fmt.Sprintf("Unknown route %s.", route), nil)
}

func (a *OpenArtifact) peerListLocked() []peerState {
	out := make([]peerState, 0, len(a.peers))
	for _, p := range a.peers {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Server) agentStatusOf(art *OpenArtifact) map[string]any {
	art.mu.Lock()
	busy := art.agentBusy
	art.mu.Unlock()
	return map[string]any{
		"available": true,
		"busy":      busy,
		"name":      "Agent Lite",
		"wakesIdle": true,
	}
}

func (s *Server) syncCommentsCacheAndBroadcast(art *OpenArtifact) {
	raw := readRawIfExists(filepath.Join(art.Root, "comments.json"))
	art.mu.Lock()
	art.lastComments = raw
	art.mu.Unlock()
	s.emit(art, "comments", art.Comments.List(true), "")
}

func (s *Server) deliverCommentWake(art *OpenArtifact, thread CommentThread, viewer Viewer, userText string, selSnapshot any) {
	if len(thread.Messages) == 0 {
		return
	}
	last := thread.Messages[len(thread.Messages)-1]
	words := strings.TrimSpace(userText)
	if words == "" {
		words = strings.TrimSpace(last.Text)
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("[Studio %s 评论协同请求 · %s]", StudioTypeTitle(art.Type), ReadIndexTitle(art.Root, art.Type)))
	lines = append(lines, fmt.Sprintf("- 产物类型: `%s`", art.Type))
	lines = append(lines, fmt.Sprintf("- 产物目录（绝对路径）: `%s`", art.Root))
	lines = append(lines, fmt.Sprintf("- 评论线程 ID: `%s` (编号 #%d, 锚点: `%s`, 位置标签: `%s`)", thread.ID, thread.N, thread.Anchor, thread.Label))
	lines = append(lines, fmt.Sprintf("- 发起人: %s (%s)", viewer.Name, viewer.Role))
	if len(thread.Messages) > 1 {
		lines = append(lines, "- 该锚点下的完整多人讨论记录（按时间顺序）:")
		for i, m := range thread.Messages {
			tag := m.Author.Name
			if m.Author.Kind == "agent" {
				tag = "✦ " + tag + " (AI)"
			}
			lines = append(lines, fmt.Sprintf("  %d. [%s] %s", i+1, tag, strings.TrimSpace(m.Text)))
		}
	}
	lines = append(lines, fmt.Sprintf("- 最新指令: %s", words))

	var images []string
	picPath := ""
	if last.Annotation != nil && last.Annotation.PicturePath != "" {
		picPath = last.Annotation.PicturePath
	}
	if picPath == "" {
		picPath = art.Comments.PictureAbsPath(thread.ID, last.ID)
	}
	if picPath == "" {
		for i := len(thread.Messages) - 1; i >= 0; i-- {
			if p := art.Comments.PictureAbsPath(thread.ID, thread.Messages[i].ID); p != "" {
				picPath = p
				break
			}
		}
	}
	if picPath != "" {
		images = append(images, picPath)
		lines = append(lines, fmt.Sprintf("- 圈点红批截图: `%s`", picPath))
	}
	if selSnapshot != nil {
		if sb, err := json.Marshal(selSnapshot); err == nil && len(sb) > 2 && len(sb) < 2000 {
			lines = append(lines, fmt.Sprintf("- 选中元素快照: `%s`", string(sb)))
		}
	}
	if art.Type == TypeCanvas {
		lines = append(lines, "- Velvet 画布结构提示: 图层顺序位于 `db/canvas/meta.json` (`{\"v\":1,\"title\":\"...\",\"order\":[...]}`)，每个图元独立存储在 `db/elements/<id>.json`（支持 `type`: `geo` / `arrow` / `note` / `text` / `frame` / `image` / `draw`；多图元拼合的卡片/横幅必须共用同一个 `groupId`；大底板设置 `\"lockedBackground\":true`；箭头通过 `startBinding`/`endBinding`: `{\"shapeId\":\"<cardId>\",\"anchor\":[0.5,0.5],\"side\":\"top|right|bottom|left\",\"offset\":0.5}` 吸附到卡片四边端口，支持 `routing`: `curved` | `elbow` | `straight`）。优先调用 `artifact_studio` 的 `canvas_summary` / `canvas_layout` / `canvas_briefing` / `canvas_timeline`，手写或改完图元后调用 `canvas_lint`（设 `auto_fix: true`）自动完成编组与端口吸附自检。")
	}
	lines = append(lines, "说明：若用户仅提问或咨询，请勿修改产物文件，直接调用 `artifact_studio` 的 `comments_reply`（设 `resolve: false`）在当前评论线程内回复解答；若用户要求修改画布/文档/表格/幻灯片/设计稿，请精准编辑上方产物目录内的对应文件（或对 docs 使用 `doc_suggest` 提交修订建议），随后调用 `artifact_studio` 的 `comments_reply` 回复处理结果。")

	s.fireWake(WakeEvent{
		ArtifactID:    art.ID,
		ArtifactType:  art.Type,
		ArtifactTitle: ReadIndexTitle(art.Root, art.Type),
		Root:          art.Root,
		SessionID:     art.SessionID,
		ThreadID:      thread.ID,
		Anchor:        thread.Anchor,
		SenderName:    viewer.Name,
		SenderRole:    viewer.Role,
		Title:         fmt.Sprintf("批注: %s", thread.Label),
		Prompt:        strings.Join(lines, "\n"),
		Deliver:       "send",
		ImagePaths:    images,
	})
}

func (s *Server) fireWake(ev WakeEvent) {
	s.mu.RLock()
	fn := s.onWake
	s.mu.RUnlock()
	if fn != nil {
		go fn(ev)
	}
}

func uniqueDownloadPath(dir, name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		cand := name
		if i > 0 {
			cand = fmt.Sprintf("%s-%d%s", stem, i+1, ext)
		}
		full := filepath.Join(dir, cand)
		if _, err := os.Stat(full); errors.Is(err, os.ErrNotExist) {
			return full
		}
	}
	return filepath.Join(dir, uuid.NewString()+ext)
}

func (s *Server) handleDesignSystemCopy(art *OpenArtifact, namespace, action string, viewer Viewer, w http.ResponseWriter) error {
	if namespace == "" {
		return newHTTPError(400, "invalid", "Invalid namespace.", nil)
	}
	if action == "status" {
		dsDir, err := art.Proj.ResolveJailed(path.Join("project", "ds", namespace))
		if err != nil {
			return sendJSON(w, http.StatusOK, map[string]any{"state": "unavailable", "changed": 0, "removed": 0})
		}
		if st, serr := os.Stat(dsDir); serr == nil && st.IsDir() {
			return sendJSON(w, http.StatusOK, map[string]any{"state": "current", "changed": 0, "removed": 0})
		}
		return sendJSON(w, http.StatusOK, map[string]any{"state": "missing", "changed": 0, "removed": 0})
	}
	// Find matching open design-system by namespace or title
	s.mu.RLock()
	var dsSource *OpenArtifact
	for _, cand := range s.byID {
		if cand.Type == TypeDesignSystem {
			dsSource = cand
			break
		}
	}
	s.mu.RUnlock()
	if dsSource == nil {
		return sendJSON(w, http.StatusOK, map[string]any{"state": "unavailable", "changed": 0, "removed": 0})
	}
	if err := InstallDesignSystemInto(art.Root, dsSource.Root, namespace); err != nil {
		return err
	}
	s.NotifyExternalChange(art.Root)
	return sendJSON(w, http.StatusOK, map[string]any{"state": "current", "changed": 0, "removed": 0})
}

// InstallDesignSystemInto copies a `design-system` artifact's compiled tokens,
// components, fonts, and assets into `<targetRoot>/project/ds/<namespace>/` and
// registers it in `canvas.json` or `deck.json`.
func InstallDesignSystemInto(targetRoot, sourceRoot, namespace string) error {
	srcProj := NewProjectStore(sourceRoot)
	dstProj := NewProjectStore(targetRoot)
	if strings.TrimSpace(namespace) == "" {
		if raw, _, err := srcProj.Read("project/design-system.json"); err == nil {
			var idx struct {
				Namespace string `json:"namespace"`
				Title     string `json:"title"`
			}
			_ = json.Unmarshal(raw, &idx)
			namespace = strings.TrimSpace(idx.Namespace)
			if namespace == "" {
				namespace = strings.Map(func(r rune) rune {
					if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
						return r
					}
					return '-'
				}, strings.TrimSpace(idx.Title))
			}
		}
		if namespace == "" {
			namespace = "ds"
		}
	}
	listing, err := srcProj.List()
	if err != nil {
		return err
	}
	for rel := range listing {
		inner := strings.TrimPrefix(rel, "project/")
		if strings.HasPrefix(inner, "archived/") {
			continue
		}
		raw, _, rerr := srcProj.Read(rel)
		if rerr != nil {
			continue
		}
		dstAbs, derr := dstProj.ResolveJailed(path.Join("project", "ds", namespace, inner))
		if derr != nil {
			continue
		}
		if werr := writeFileAtomic(dstAbs, raw, 0o644); werr != nil {
			return werr
		}
	}

	// Update designSystems array in canvas.json or deck.json if present
	for _, marker := range []string{"project/canvas.json", "project/deck.json"} {
		raw, _, rerr := dstProj.Read(marker)
		if rerr != nil {
			continue
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		var list []any
		if existing, ok := doc["designSystems"].([]any); ok {
			list = existing
		}
		found := false
		entry := map[string]any{
			"title":     ReadIndexTitle(sourceRoot, TypeDesignSystem),
			"namespace": namespace,
			"artifact":  "open-artifacts://artifact/" + folderIDOf(sourceRoot),
			"copiedAt":  time.Now().UTC().Format(time.RFC3339),
		}
		for i, item := range list {
			if m, ok := item.(map[string]any); ok && (m["namespace"] == namespace || m["folder"] == namespace) {
				list[i] = entry
				found = true
				break
			}
		}
		if !found {
			list = append(list, entry)
		}
		doc["designSystems"] = list
		outBytes, _ := json.MarshalIndent(doc, "", "  ")
		if abs, derr := dstProj.ResolveJailed(marker); derr == nil {
			_ = writeFileAtomic(abs, append(outBytes, '\n'), 0o644)
		}
	}
	return nil
}

// ---------- HostBroker `_api/sample` NDJSON Stream ----------

func (s *Server) handleSampleStream(art *OpenArtifact, w http.ResponseWriter, r *http.Request) error {
	if r.Method != http.MethodPost {
		return newHTTPError(405, "invalid", "POST only.", nil)
	}
	var body struct {
		Client    string         `json:"client"`
		Input     any            `json:"input"`
		ModelTier string         `json:"modelTier"`
		Options   map[string]any `json:"options"`
	}
	if err := readJSONBody(r, 4<<20, &body); err != nil {
		return err
	}

	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	writeLine := func(ev map[string]any) {
		b, _ := json.Marshal(ev)
		_, _ = w.Write(append(b, '\n'))
		if flusher != nil {
			flusher.Flush()
		}
	}

	s.mu.RLock()
	broker := s.broker
	s.mu.RUnlock()
	if broker == nil {
		writeLine(map[string]any{"t": "error", "code": "sampling_disabled", "message": "Model broker is not configured."})
		return nil
	}

	systemPrompt, msgs := parseSampleInputToMessages(body.Input)
	if len(msgs) == 0 {
		writeLine(map[string]any{"t": "error", "code": "invalid_request", "message": "Sample input has no user prompt."})
		return nil
	}

	tier := TierDefault
	appliedTier := "default"
	switch body.ModelTier {
	case "quick":
		tier = TierFast
		appliedTier = "quick"
	case "complex":
		tier = TierQuality
		appliedTier = "complex"
	}

	var respFmt *ResponseFormat
	if body.Options != nil {
		if fmtOpt, _ := body.Options["format"].(string); fmtOpt == "json" {
			respFmt = &ResponseFormat{Type: "json_object"}
		}
	}

	callID := "smp_" + randomHex(8)
	writeLine(map[string]any{"t": "start", "sample": callID})
	art.EmitAgentTrajectory("sample", "", art.Title, "正在执行画布 AI 生成…", "start")

	caller := Caller{
		ModuleID:        BuiltinModuleID,
		InstanceID:      art.ID,
		CallerKind:      "webview",
		AllowedTiers:    []Tier{TierFast, TierDefault, TierQuality, TierVision},
		MaxOutputTokens: 8192,
	}
	var full strings.Builder
	err := broker.Stream(r.Context(), caller, ChatRequest{
		Tier:           tier,
		System:         systemPrompt,
		Messages:       msgs,
		ResponseFormat: respFmt,
		Stream:         true,
	}, func(ev ChatEvent) error {
		switch ev.Type {
		case "delta":
			if ev.Text != "" {
				full.WriteString(ev.Text)
				writeLine(map[string]any{"t": "delta", "text": ev.Text})
			}
		case "error":
			if ev.Error != "" {
				return errors.New(ev.Error)
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		errObj := map[string]any{
			"t":       "error",
			"code":    "upstream_error",
			"message": err.Error(),
		}
		if full.Len() > 0 {
			errObj["text"] = full.String()
		}
		writeLine(errObj)
		return nil
	}
	text := full.String()
	if strings.TrimSpace(text) == "" {
		writeLine(map[string]any{"t": "error", "code": "empty_completion", "message": "The model wrote no text."})
		return nil
	}
	writeLine(map[string]any{
		"t":                "done",
		"text":             text,
		"truncated":        false,
		"modelTierApplied": appliedTier,
	})
	art.EmitAgentTrajectory("sample", "", art.Title, "完成画布 AI 生成", "done")
	return nil
}

func parseSampleInputToMessages(input any) (string, []Message) {
	switch v := input.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return "", nil
		}
		return "", []Message{{Role: "user", Content: v}}
	case []any:
		var sys []string
		var msgs []Message
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := m["role"].(string)
			content, _ := m["content"].(string)
			if content == "" {
				continue
			}
			if role == "system" {
				sys = append(sys, content)
			} else if role == "assistant" {
				msgs = append(msgs, Message{Role: "assistant", Content: content})
			} else {
				msgs = append(msgs, Message{Role: "user", Content: content})
			}
		}
		return strings.Join(sys, "\n\n"), msgs
	case map[string]any:
		sys, _ := v["system"].(string)
		if p, ok := v["prompt"].(string); ok && strings.TrimSpace(p) != "" {
			return sys, []Message{{Role: "user", Content: p}}
		}
		if mList, ok := v["messages"].([]any); ok {
			moreSys, msgs := parseSampleInputToMessages(mList)
			if sys != "" && moreSys != "" {
				sys = sys + "\n\n" + moreSys
			} else if moreSys != "" {
				sys = moreSys
			}
			return sys, msgs
		}
	}
	return "", nil
}

// ---------- `_api/events` Dual WebSocket (RFC 6455) & SSE Stream ----------

func (s *Server) handleEventsStream(art *OpenArtifact, w http.ResponseWriter, r *http.Request, viewer Viewer) error {
	clientID := strings.TrimSpace(r.URL.Query().Get("client"))
	if clientID == "" {
		clientID = randomHex(8)
	}
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return s.serveWebSocketEvents(art, w, r, clientID, viewer)
	}
	return s.serveSSEEvents(art, w, r, clientID, viewer)
}

func (s *Server) attachEventClient(art *OpenArtifact, clientID string, viewer Viewer, sendFn func(string, any), closeFn func()) func() {
	cl := &eventClient{
		id:     clientID,
		viewer: viewer,
		sendFn: sendFn,
		close:  closeFn,
	}
	art.mu.Lock()
	if prev, ok := art.clients[clientID]; ok {
		prev.close()
	}
	art.clients[clientID] = cl
	peers := art.peerListLocked()
	art.mu.Unlock()

	sendFn("agent", s.agentStatusOf(art))
	sendFn("peers", peers)
	if art.Sheet != nil {
		sv := SheetViewer{
			ID:      viewer.ID,
			Name:    viewer.Name,
			CanEdit: viewer.Role == RoleOwner || viewer.Role == RoleEditor,
			IsOwner: viewer.Role == RoleOwner,
		}
		for _, frame := range art.Sheet.SnapshotFrames(sv) {
			sendFn("sheet", frame)
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			art.mu.Lock()
			if art.clients[clientID] == cl {
				delete(art.clients, clientID)
			}
			delete(art.peers, clientID)
			remPeers := art.peerListLocked()
			art.mu.Unlock()
			s.emit(art, "peers", remPeers, "")
		})
	}
}

func (s *Server) serveSSEEvents(art *OpenArtifact, w http.ResponseWriter, r *http.Request, clientID string, viewer Viewer) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return newHTTPError(500, "unavailable", "Streaming unsupported.", nil)
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "retry: 2000\n\n")
	flusher.Flush()

	var writeMu sync.Mutex
	doneCh := make(chan struct{})
	var closeOnce sync.Once
	closeDone := func() { closeOnce.Do(func() { close(doneCh) }) }

	sendSSE := func(event string, payload any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		select {
		case <-doneCh:
			return
		default:
		}
		_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(raw))
		if err != nil {
			closeDone()
			return
		}
		flusher.Flush()
	}

	detach := s.attachEventClient(art, clientID, viewer, sendSSE, closeDone)
	defer detach()

	keepAlive := time.NewTicker(25 * time.Second)
	defer keepAlive.Stop()
	for {
		select {
		case <-r.Context().Done():
			closeDone()
			return nil
		case <-doneCh:
			return nil
		case <-keepAlive.C:
			writeMu.Lock()
			_, err := io.WriteString(w, ": keep-alive\n\n")
			if err == nil {
				flusher.Flush()
			}
			writeMu.Unlock()
			if err != nil {
				closeDone()
				return nil
			}
		}
	}
}

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func (s *Server) serveWebSocketEvents(art *OpenArtifact, w http.ResponseWriter, r *http.Request, clientID string, viewer Viewer) error {
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		return newHTTPError(400, "invalid", "Missing Sec-WebSocket-Key.", nil)
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return s.serveSSEEvents(art, w, r, clientID, viewer)
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return err
	}

	sum := sha1.Sum([]byte(wsKey + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil
	}

	var writeMu sync.Mutex
	var closeOnce sync.Once
	doneCh := make(chan struct{})
	closeConn := func() {
		closeOnce.Do(func() {
			close(doneCh)
			_ = conn.Close()
		})
	}

	writeFrame := func(opcode byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		var hdr [10]byte
		hdr[0] = 0x80 | opcode
		hdrLen := 2
		n := len(payload)
		switch {
		case n < 126:
			hdr[1] = byte(n)
		case n <= 65535:
			hdr[1] = 126
			binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
			hdrLen = 4
		default:
			hdr[1] = 127
			binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
			hdrLen = 10
		}
		if _, err := conn.Write(hdr[:hdrLen]); err != nil {
			return err
		}
		if n > 0 {
			if _, err := conn.Write(payload); err != nil {
				return err
			}
		}
		return nil
	}

	sendWS := func(event string, payload any) {
		select {
		case <-doneCh:
			return
		default:
		}
		msg, err := json.Marshal(map[string]any{"event": event, "data": payload})
		if err != nil {
			return
		}
		if err := writeFrame(0x1, msg); err != nil {
			closeConn()
		}
	}

	detach := s.attachEventClient(art, clientID, viewer, sendWS, closeConn)
	defer detach()
	defer closeConn()

	// Drain client ping/close frames until disconnect.
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-ticker.C:
				if err := writeFrame(0x9, nil); err != nil {
					closeConn()
					return
				}
			}
		}
	}()

	return drainWSClientFrames(rw.Reader, writeFrame, closeConn)
}

func drainWSClientFrames(br *bufio.Reader, writeFrame func(byte, []byte) error, closeConn func()) error {
	for {
		b0, err := br.ReadByte()
		if err != nil {
			closeConn()
			return nil
		}
		b1, err := br.ReadByte()
		if err != nil {
			closeConn()
			return nil
		}
		opcode := b0 & 0x0f
		masked := (b1 & 0x80) != 0
		length := int64(b1 & 0x7f)
		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(br, ext[:]); err != nil {
				closeConn()
				return nil
			}
			length = int64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(br, ext[:]); err != nil {
				closeConn()
				return nil
			}
			length = int64(binary.BigEndian.Uint64(ext[:]))
		}
		if length > (16 << 20) {
			closeConn()
			return nil
		}
		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(br, maskKey[:]); err != nil {
				closeConn()
				return nil
			}
		}
		payload := make([]byte, length)
		if length > 0 {
			if _, err := io.ReadFull(br, payload); err != nil {
				closeConn()
				return nil
			}
			if masked {
				for i := range payload {
					payload[i] ^= maskKey[i%4]
				}
			}
		}
		switch opcode {
		case 0x8: // close
			_ = writeFrame(0x8, nil)
			closeConn()
			return nil
		case 0x9: // ping -> pong
			_ = writeFrame(0xA, payload)
		}
	}
}
