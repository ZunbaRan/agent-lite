package strictoffice

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/lanhub"
)

// Kind identifies which strict-Office editor handles a document.
type Kind string

const (
	KindDocs   Kind = "docs"
	KindPDF    Kind = "pdf"
	KindSlides Kind = "slides"
	KindSheets Kind = "sheets"
)

// FileRecord describes a managed or in-place mounted strict-Office file in the LAN workspace.
type FileRecord struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Kind             Kind   `json:"kind"`
	Path             string `json:"path"`
	WorkDir          string `json:"work_dir"`
	WorkspaceID      string `json:"workspace_id"`
	WorkspaceName    string `json:"workspace_name"`
	WorkspacePath    string `json:"workspace_path"`
	InPlace          bool   `json:"in_place,omitempty"`
	Size             int64  `json:"size"`
	SHA256           string `json:"sha256"`
	Version          int    `json:"version"`
	CommentSeq       int    `json:"comment_seq"`
	OpenCommentCount int    `json:"open_comment_count"`
	// PendingApproval counts comment threads waiting for the host to approve an Agent run;
	// AgentRunning counts threads the Agent is currently working on.
	PendingApproval  int    `json:"pending_approval,omitempty"`
	AgentRunning     int    `json:"agent_pending_count,omitempty"`
	UpdatedAtMs      int64  `json:"updated_at_ms"`
	UpdatedBy        string `json:"updated_by,omitempty"`
	RoomID           string `json:"room_id"`
	PeerCount        int    `json:"peer_count"`
	DocSessionID     string `json:"doc_session_id,omitempty"`
	ParentSessionID  string `json:"parent_session_id,omitempty"`
	SessionMode      string `json:"session_mode,omitempty"` // "fork" (default)
}

// CommentLocator records format-specific anchor coordinates across Docs/PDF/Slides/Sheets.
type CommentLocator struct {
	Surface   string `json:"surface,omitempty"`    // "docs" | "pdf" | "slides" | "sheets"
	Quote     string `json:"quote,omitempty"`      // selected excerpt or cell summary
	Context   string `json:"context,omitempty"`    // surrounding snippet to locate/highlight
	Page      int    `json:"page,omitempty"`       // 1-based page/slide number
	CellRef   string `json:"cell_ref,omitempty"`   // e.g. "Sheet1!C12"
	ParaIndex int    `json:"para_index,omitempty"` // 1-based docx paragraph index (optional)
}

// CommentReply represents one threaded reply inside a LAN collaborative comment.
type CommentReply struct {
	ID             string `json:"id"`
	Author         string `json:"author"`
	AuthorKind     string `json:"author_kind"` // "human" | "agent"
	Body           string `json:"body"`
	ReplyToID      string `json:"reply_to_id,omitempty"`
	ReplyToAuthor  string `json:"reply_to_author,omitempty"`
	ReplyToExcerpt string `json:"reply_to_excerpt,omitempty"`
	DocUpdated     bool   `json:"doc_updated,omitempty"`
	DocVersion     int    `json:"doc_version,omitempty"`
	ChangeSeq      int    `json:"change_seq"`
	CreatedAtMs    int64  `json:"created_at_ms"`
}

// Comment represents a Feishu-style universal internal LAN comment thread.
// Stored strictly in Agent Lite metadata; never written into .docx/.pdf/.pptx/.xlsx files.
type Comment struct {
	ID          string         `json:"id"`
	Author      string         `json:"author"`
	AuthorKind  string         `json:"author_kind"` // "human" | "agent"
	Anchor      string         `json:"anchor,omitempty"`
	Locator     CommentLocator `json:"locator,omitempty"`
	Body        string         `json:"body"`
	Resolved    bool           `json:"resolved"`
	ResolvedBy  string         `json:"resolved_by,omitempty"`
	AIStatus    string         `json:"ai_status,omitempty"` // "" | "pending_approval" | "running" | "done" | "error" | "rejected"
	AIRunID     string         `json:"ai_run_id,omitempty"`
	AISteps     []string       `json:"ai_steps,omitempty"`
	AIError     string         `json:"ai_error,omitempty"`
	Replies     []CommentReply `json:"replies,omitempty"`
	ChangeSeq   int            `json:"change_seq"`
	CreatedAtMs int64          `json:"created_at_ms"`
	UpdatedAtMs int64          `json:"updated_at_ms"`
}

// ReaderWatermark tracks the last acknowledged file version and comment sequence per external reader session.
type ReaderWatermark struct {
	ReaderID    string `json:"reader_id"`
	FileVersion int    `json:"file_version"`
	CommentSeq  int    `json:"comment_seq"`
	UpdatedAtMs int64  `json:"updated_at_ms"`
}

// MountedLink tracks an external file mounted in-place (e.g. inside a Agent Lite workspace).
type MountedLink struct {
	Path            string `json:"path"`
	WorkDir         string `json:"work_dir"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
}

// SessionBinding stores the Agent Lite session attached to a document.
type SessionBinding struct {
	DocSessionID    string `json:"doc_session_id,omitempty"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	Mode            string `json:"mode,omitempty"` // "fork" (default)
}

// StudioMount persists an in-place Artifacts Studio directory created inside a case workspace.
type StudioMount struct {
	Root          string `json:"root"`
	Type          string `json:"type"`
	Title         string `json:"title"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name"`
	WorkspacePath string `json:"workspace_path"`
}

type metaState struct {
	Versions        map[string]int                        `json:"versions"`
	Hashes          map[string]string                     `json:"hashes"`
	Authors         map[string]string                     `json:"authors"`
	Comments        map[string][]Comment                  `json:"comments"`
	CommentSeqs     map[string]int                        `json:"comment_seqs"`
	Watermarks      map[string]map[string]ReaderWatermark `json:"watermarks"`
	Mounts          map[string]MountedLink                `json:"mounts"`
	Sessions        map[string]SessionBinding             `json:"sessions"`
	WorkspaceTokens map[string]string                     `json:"workspace_tokens"`
	StudioMounts    map[string]StudioMount                `json:"studio_mounts"`
}

// Store manages strict-Office files (.docx/.pdf/.pptx/.xlsx) under a workspace directory
// as well as in-place mounted external files, wiring each document to a live lanhub room.
type Store struct {
	mu         sync.RWMutex
	rootDir    string
	officeDir  string
	metaDir    string
	historyDir string
	hub        *lanhub.Hub
	hostName   string
	files      map[string]*FileRecord
	meta       metaState
}

func NewStore(workspaceDir string, hub *lanhub.Hub, hostName string) (*Store, error) {
	if strings.TrimSpace(workspaceDir) == "" {
		workspaceDir = "./workspace"
	}
	absRoot, err := filepath.Abs(workspaceDir)
	if err != nil {
		return nil, err
	}
	officeDir := filepath.Join(absRoot, "office")
	metaDir := filepath.Join(absRoot, ".agentlite-office")
	historyDir := filepath.Join(metaDir, "history")
	for _, d := range []string{officeDir, metaDir, historyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(hostName) == "" {
		hostName = "Agent Lite"
	}
	s := &Store{
		rootDir:    absRoot,
		officeDir:  officeDir,
		metaDir:    metaDir,
		historyDir: historyDir,
		hub:        hub,
		hostName:   hostName,
		files:      map[string]*FileRecord{},
		meta: metaState{
			Versions:        map[string]int{},
			Hashes:          map[string]string{},
			Authors:         map[string]string{},
			Comments:        map[string][]Comment{},
			CommentSeqs:     map[string]int{},
			Watermarks:      map[string]map[string]ReaderWatermark{},
			Mounts:          map[string]MountedLink{},
			Sessions:        map[string]SessionBinding{},
			WorkspaceTokens: map[string]string{},
			StudioMounts:    map[string]StudioMount{},
		},
	}
	s.loadMetaLocked()
	if err := s.Rescan(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) OfficeDir() string { return s.officeDir }
func (s *Store) Hub() *lanhub.Hub  { return s.hub }

func KindFromExt(name string) (Kind, bool) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".docx":
		return KindDocs, true
	case ".pdf":
		return KindPDF, true
	case ".pptx":
		return KindSlides, true
	case ".xlsx":
		return KindSheets, true
	default:
		return "", false
	}
}

func stableIDForKey(key string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(key))))
	return hex.EncodeToString(sum[:8])
}

func sanitizeFileName(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	base = strings.ReplaceAll(base, "..", "_")
	base = strings.ReplaceAll(base, "/", "_")
	base = strings.ReplaceAll(base, "\\", "_")
	if base == "" || base == "." {
		base = "untitled.docx"
	}
	return base
}

func (s *Store) metaPath() string { return filepath.Join(s.metaDir, "office_meta.json") }

func (s *Store) loadMetaLocked() {
	raw, err := os.ReadFile(s.metaPath())
	if err != nil {
		return
	}
	var m metaState
	if json.Unmarshal(raw, &m) == nil {
		if m.Versions == nil {
			m.Versions = map[string]int{}
		}
		if m.Hashes == nil {
			m.Hashes = map[string]string{}
		}
		if m.Authors == nil {
			m.Authors = map[string]string{}
		}
		if m.Comments == nil {
			m.Comments = map[string][]Comment{}
		}
		if m.CommentSeqs == nil {
			m.CommentSeqs = map[string]int{}
		}
		if m.Watermarks == nil {
			m.Watermarks = map[string]map[string]ReaderWatermark{}
		}
		if m.Mounts == nil {
			m.Mounts = map[string]MountedLink{}
		}
		if m.Sessions == nil {
			m.Sessions = map[string]SessionBinding{}
		}
		if m.WorkspaceTokens == nil {
			m.WorkspaceTokens = map[string]string{}
		}
		if m.StudioMounts == nil {
			m.StudioMounts = map[string]StudioMount{}
		}
		// Migrate legacy comments without ChangeSeq / UpdatedAtMs / Locator.Quote
		for fid, list := range m.Comments {
			seq := m.CommentSeqs[fid]
			for i := range list {
				if list[i].UpdatedAtMs == 0 {
					list[i].UpdatedAtMs = list[i].CreatedAtMs
				}
				if list[i].Locator.Quote == "" && list[i].Anchor != "" {
					list[i].Locator.Quote = list[i].Anchor
				}
				if list[i].Anchor == "" && list[i].Locator.Quote != "" {
					list[i].Anchor = list[i].Locator.Quote
				}
				if list[i].ChangeSeq == 0 {
					seq++
					list[i].ChangeSeq = seq
				} else if list[i].ChangeSeq > seq {
					seq = list[i].ChangeSeq
				}
				for j := range list[i].Replies {
					if list[i].Replies[j].ChangeSeq == 0 {
						seq++
						list[i].Replies[j].ChangeSeq = seq
					} else if list[i].Replies[j].ChangeSeq > seq {
						seq = list[i].Replies[j].ChangeSeq
					}
				}
			}
			m.Comments[fid] = list
			m.CommentSeqs[fid] = seq
		}
		s.meta = m
	}
}

func (s *Store) saveMetaLocked() {
	b, err := json.MarshalIndent(s.meta, "", "  ")
	if err != nil {
		return
	}
	tmp := s.metaPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err == nil {
		_ = os.Rename(tmp, s.metaPath())
	} else {
		_ = os.WriteFile(s.metaPath(), b, 0o644)
	}
}

func (s *Store) ensureRoomLocked(rec *FileRecord) {
	if s.hub == nil || rec == nil {
		return
	}
	if s.hub.GetRoom(rec.RoomID) != nil {
		return
	}
	_, _ = s.hub.CreateRoom(lanhub.RoomSpec{
		RoomID:      rec.RoomID,
		ModuleID:    "strict-office-" + string(rec.Kind),
		Kind:        "collab",
		Name:        rec.Name,
		HostID:      "host",
		HostName:    s.hostName,
		TickHz:      30,
		DefaultRole: "editor",
	}, false)
}

func (s *Store) ensureVersionSnapshotLocked(id string, version int, ext string, raw []byte) {
	if id == "" || version <= 0 || len(raw) == 0 {
		return
	}
	revDir := filepath.Join(s.historyDir, id)
	_ = os.MkdirAll(revDir, 0o755)
	prefix := fmt.Sprintf("v%04d", version)
	if entries, err := os.ReadDir(revDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
				return
			}
		}
	}
	if ext == "" {
		ext = ".bin"
	}
	snapPath := filepath.Join(revDir, fmt.Sprintf("%s%s", prefix, ext))
	_ = os.WriteFile(snapPath, raw, 0o644)
}

// ReadVersionSnapshot loads the archived bytes for a specific version (or the nearest
// available snapshot <= version if an exact archive is missing).
func (s *Store) ReadVersionSnapshot(id string, targetVersion int) ([]byte, int, error) {
	s.mu.RLock()
	rec, ok := s.files[id]
	var curPath string
	var curVer int
	if ok && rec != nil {
		curPath = rec.Path
		curVer = rec.Version
	}
	s.mu.RUnlock()
	if !ok {
		return nil, 0, os.ErrNotExist
	}
	if targetVersion >= curVer {
		b, err := os.ReadFile(curPath)
		return b, curVer, err
	}
	if targetVersion <= 0 {
		targetVersion = 1
	}

	revDir := filepath.Join(s.historyDir, id)
	entries, err := os.ReadDir(revDir)
	if err != nil {
		return nil, 0, err
	}

	type snap struct {
		ver  int
		path string
	}
	var list []snap
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "v") || len(e.Name()) < 5 {
			continue
		}
		v, err := strconv.Atoi(e.Name()[1:5])
		if err != nil {
			continue
		}
		list = append(list, snap{ver: v, path: filepath.Join(revDir, e.Name())})
	}
	if len(list) == 0 {
		return nil, 0, os.ErrNotExist
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ver < list[j].ver })

	// Exact match first, otherwise highest version <= targetVersion, else earliest available
	chosen := list[0]
	for _, item := range list {
		if item.ver == targetVersion {
			chosen = item
			break
		}
		if item.ver <= targetVersion {
			chosen = item
		}
	}
	raw, err := os.ReadFile(chosen.path)
	if err != nil {
		return nil, 0, err
	}
	return raw, chosen.ver, nil
}

// Rescan discovers all managed files in workspace/office plus persisted in-place mounts.
func (s *Store) Rescan() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	seen := map[string]bool{}

	// 1. Managed files under workspace/office/
	if entries, err := os.ReadDir(s.officeDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "~$") {
				continue
			}
			kind, ok := KindFromExt(entry.Name())
			if !ok {
				continue
			}
			fullPath := filepath.Join(s.officeDir, entry.Name())
			id := stableIDForKey(entry.Name())
			rec, err := s.indexFileLocked(id, fullPath, entry.Name(), kind, s.officeDir, false)
			if err != nil {
				continue
			}
			seen[rec.ID] = true
		}
	}

	// 2. Persisted in-place external mounts (e.g. Agent Lite thread workspace files)
	for id, m := range s.meta.Mounts {
		kind, ok := KindFromExt(m.Path)
		if !ok {
			continue
		}
		workDir := m.WorkDir
		if strings.TrimSpace(workDir) == "" {
			workDir = filepath.Dir(m.Path)
		}
		rec, err := s.indexFileLocked(id, m.Path, filepath.Base(m.Path), kind, workDir, true)
		if err != nil {
			continue
		}
		seen[rec.ID] = true
	}

	for id := range s.files {
		if !seen[id] {
			delete(s.files, id)
		}
	}
	return nil
}

func (s *Store) countOpenCommentsLocked(id string) int {
	n := 0
	for _, c := range s.meta.Comments[id] {
		if !c.Resolved {
			n++
		}
	}
	return n
}

// countAgentSignalsLocked counts open threads waiting on host approval and threads
// the Agent is currently running, for the workbench card markers.
func (s *Store) countAgentSignalsLocked(id string) (pendingApproval, running int) {
	for _, c := range s.meta.Comments[id] {
		switch c.AIStatus {
		case "pending_approval":
			pendingApproval++
		case "running":
			running++
		}
	}
	return pendingApproval, running
}

func (s *Store) indexFileLocked(id, fullPath, name string, kind Kind, workDir string, inPlace bool) (*FileRecord, error) {
	info, err := os.Stat(fullPath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	hashHex := hex.EncodeToString(sum[:])
	ver := s.meta.Versions[id]
	if ver <= 0 {
		ver = 1
		s.meta.Versions[id] = ver
	}
	prevHash := s.meta.Hashes[id]
	if prevHash == "" {
		if existing, ok := s.files[id]; ok && existing != nil {
			prevHash = existing.SHA256
		}
	}
	if prevHash != "" && prevHash != hashHex {
		ver++
		s.meta.Versions[id] = ver
		if strings.TrimSpace(s.meta.Authors[id]) == "" {
			s.meta.Authors[id] = "外部编辑 / Agent"
		}
	}
	if s.meta.Hashes[id] != hashHex {
		s.meta.Hashes[id] = hashHex
		s.saveMetaLocked()
	}
	// Guarantee a baseline snapshot exists for every version (including v0001)
	s.ensureVersionSnapshotLocked(id, ver, filepath.Ext(name), raw)

	sb := s.meta.Sessions[id]
	mode := sb.Mode
	if mode == "" {
		mode = "fork"
	}
	parentSid := sb.ParentSessionID
	if parentSid == "" {
		if m, ok := s.meta.Mounts[id]; ok {
			parentSid = m.ParentSessionID
		}
	}
	wsInfo := ResolveWorkspaceInfo(workDir, s.officeDir)
	if s.meta.WorkspaceTokens[wsInfo.ID] == "" {
		s.meta.WorkspaceTokens[wsInfo.ID] = randomHexToken(12)
		s.saveMetaLocked()
	}
	rec := &FileRecord{
		ID:               id,
		Name:             name,
		Kind:             kind,
		Path:             fullPath,
		WorkDir:          workDir,
		WorkspaceID:      wsInfo.ID,
		WorkspaceName:    wsInfo.Name,
		WorkspacePath:    wsInfo.Path,
		InPlace:          inPlace,
		Size:             info.Size(),
		SHA256:           hashHex,
		Version:          ver,
		CommentSeq:       s.meta.CommentSeqs[id],
		OpenCommentCount: s.countOpenCommentsLocked(id),
		UpdatedAtMs:      info.ModTime().UnixMilli(),
		UpdatedBy:        s.meta.Authors[id],
		RoomID:           "office-" + id,
		DocSessionID:     sb.DocSessionID,
		ParentSessionID:  parentSid,
		SessionMode:      mode,
	}
	s.files[id] = rec
	s.ensureRoomLocked(rec)
	return rec, nil
}

// StartWatchLoop periodically detects out-of-band disk edits (e.g. by Agent Lite / Word)
// and broadcasts live update notifications to every connected LAN peer.
func (s *Store) StartWatchLoop(stopCh <-chan struct{}) {
	go func() {
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				s.checkAllDiskChanges()
			}
		}
	}()
}

func (s *Store) checkAllDiskChanges() {
	s.mu.RLock()
	ids := make([]string, 0, len(s.files))
	for id := range s.files {
		ids = append(ids, id)
	}
	s.mu.RUnlock()
	for _, id := range ids {
		s.CheckDiskChange(id, "")
	}
}

// CheckDiskChange inspects whether a file's on-disk content changed outside browser SaveBytes,
// bumps its version, archives a snapshot, and notifies all connected peers over lanhub.
func (s *Store) CheckDiskChange(id string, actorName string) (FileRecord, bool) {
	s.mu.Lock()
	rec, ok := s.files[id]
	if !ok || rec == nil {
		s.mu.Unlock()
		return FileRecord{}, false
	}
	info, err := os.Stat(rec.Path)
	if err != nil {
		s.mu.Unlock()
		return FileRecord{}, false
	}
	if info.ModTime().UnixMilli() == rec.UpdatedAtMs && info.Size() == rec.Size {
		s.mu.Unlock()
		return *rec, false
	}
	raw, err := os.ReadFile(rec.Path)
	if err != nil || len(raw) == 0 {
		s.mu.Unlock()
		return FileRecord{}, false
	}
	sum := sha256.Sum256(raw)
	hashHex := hex.EncodeToString(sum[:])
	if hashHex == rec.SHA256 {
		rec.UpdatedAtMs = info.ModTime().UnixMilli()
		s.mu.Unlock()
		return *rec, false
	}
	if strings.TrimSpace(actorName) == "" {
		actorName = "外部编辑 / Agent"
	}
	s.meta.Versions[id]++
	s.meta.Hashes[id] = hashHex
	s.meta.Authors[id] = actorName
	s.ensureVersionSnapshotLocked(id, s.meta.Versions[id], filepath.Ext(rec.Name), raw)
	s.saveMetaLocked()
	updated, err := s.indexFileLocked(id, rec.Path, rec.Name, rec.Kind, rec.WorkDir, rec.InPlace)
	s.mu.Unlock()
	if err != nil {
		return FileRecord{}, false
	}
	s.broadcastUpdated(updated, actorName)
	return *updated, true
}

func (s *Store) broadcastUpdated(updated *FileRecord, actorName string) {
	if s.hub == nil || updated == nil {
		return
	}
	if rm := s.hub.GetRoom(updated.RoomID); rm != nil {
		if strings.TrimSpace(actorName) == "" {
			actorName = s.hostName
		}
		actorKind := "human"
		if strings.HasPrefix(actorName, "✦") {
			actorKind = "agent"
		}
		rm.EmitRoomEvent(lanhub.Participant{
			ID:   "office-save",
			Name: actorName,
			Kind: actorKind,
		}, lanhub.RoomEvent{
			Kind:      "office_doc_updated",
			ActorName: actorName,
			ActorKind: actorKind,
			TargetID:  updated.ID,
			Text:      updated.Name,
			Count:     updated.Version,
		})
	}
}

func (s *Store) broadcastCommentEvent(rec *FileRecord, eventKind, actorName, actorKind, commentID, text string, seq int) {
	if s.hub == nil || rec == nil {
		return
	}
	if rm := s.hub.GetRoom(rec.RoomID); rm != nil {
		rm.EmitRoomEvent(lanhub.Participant{
			ID:   commentID,
			Name: actorName,
			Kind: actorKind,
		}, lanhub.RoomEvent{
			Kind:      eventKind,
			ActorName: actorName,
			ActorKind: actorKind,
			TargetID:  commentID,
			Text:      text,
			Count:     seq,
		})
	}
}

// SetSessionBinding persists the active Agent Lite session binding for a document.
func (s *Store) SetSessionBinding(id string, sb SessionBinding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sb.Mode == "" {
		sb.Mode = "fork"
	}
	s.meta.Sessions[id] = sb
	s.saveMetaLocked()
	if rec, ok := s.files[id]; ok && rec != nil {
		rec.DocSessionID = sb.DocSessionID
		rec.ParentSessionID = sb.ParentSessionID
		rec.SessionMode = sb.Mode
	}
}

// ResetDocSession clears the cached forked doc session so the next turn re-forks fresh context.
func (s *Store) ResetDocSession(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.meta.Sessions[id]
	sb.DocSessionID = ""
	if sb.Mode == "" {
		sb.Mode = "fork"
	}
	s.meta.Sessions[id] = sb
	s.saveMetaLocked()
	if rec, ok := s.files[id]; ok && rec != nil {
		rec.DocSessionID = ""
	}
}

// List returns all managed & mounted strict-Office files sorted by most recently updated first.
func (s *Store) List() []FileRecord {
	_ = s.Rescan()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]FileRecord, 0, len(s.files))
	for _, rec := range s.files {
		cp := *rec
		cp.CommentSeq = s.meta.CommentSeqs[cp.ID]
		cp.OpenCommentCount = s.countOpenCommentsLocked(cp.ID)
		cp.PendingApproval, cp.AgentRunning = s.countAgentSignalsLocked(cp.ID)
		if s.hub != nil {
			if rm := s.hub.GetRoom(cp.RoomID); rm != nil {
				cp.PeerCount = rm.Summary().PeerCount
			}
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAtMs != out[j].UpdatedAtMs {
			return out[i].UpdatedAtMs > out[j].UpdatedAtMs
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *Store) Get(id string) (FileRecord, bool) {
	s.mu.RLock()
	rec, ok := s.files[id]
	s.mu.RUnlock()
	if !ok {
		_ = s.Rescan()
		s.mu.RLock()
		rec, ok = s.files[id]
		s.mu.RUnlock()
	}
	if !ok || rec == nil {
		return FileRecord{}, false
	}
	s.mu.RLock()
	cp := *rec
	cp.CommentSeq = s.meta.CommentSeqs[cp.ID]
	cp.OpenCommentCount = s.countOpenCommentsLocked(cp.ID)
	s.mu.RUnlock()
	if s.hub != nil {
		if rm := s.hub.GetRoom(cp.RoomID); rm != nil {
			cp.PeerCount = rm.Summary().PeerCount
		}
	}
	return cp, true
}

// ResolveFileRef resolves a file by ID, absolute/relative disk path, or filename.
func (s *Store) ResolveFileRef(ref string) (FileRecord, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return FileRecord{}, false
	}
	if rec, ok := s.Get(ref); ok {
		return rec, true
	}
	absRef, _ := filepath.Abs(ref)
	baseRef := filepath.Base(ref)
	files := s.List()
	for _, f := range files {
		if absRef != "" && f.Path == absRef {
			return f, true
		}
	}
	for _, f := range files {
		if strings.EqualFold(f.Name, ref) || strings.EqualFold(f.Name, baseRef) {
			return f, true
		}
	}
	return FileRecord{}, false
}

func (s *Store) ReadBytes(id string) ([]byte, FileRecord, error) {
	rec, ok := s.Get(id)
	if !ok {
		return nil, FileRecord{}, os.ErrNotExist
	}
	raw, err := os.ReadFile(rec.Path)
	if err != nil {
		return nil, FileRecord{}, err
	}
	return raw, rec, nil
}

// CreateNew creates a fresh valid .docx/.pdf/.pptx/.xlsx file in workspace/office.
func (s *Store) CreateNew(kind Kind, title string, author string) (FileRecord, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = fmt.Sprintf("新建文档-%s", time.Now().Format("150405"))
	}
	extMap := map[Kind]string{
		KindDocs:   ".docx",
		KindPDF:    ".pdf",
		KindSlides: ".pptx",
		KindSheets: ".xlsx",
	}
	ext, ok := extMap[kind]
	if !ok {
		return FileRecord{}, fmt.Errorf("unsupported office kind %q", kind)
	}
	fileName := sanitizeFileName(title)
	if !strings.HasSuffix(strings.ToLower(fileName), ext) {
		fileName += ext
	}
	var (
		data []byte
		err  error
	)
	switch kind {
	case KindDocs:
		data, err = NewBlankDOCX(title)
	case KindPDF:
		data, err = NewBlankPDF(title)
	case KindSlides:
		data, err = NewBlankPPTX(title)
	case KindSheets:
		data, err = NewBlankXLSX(title)
	}
	if err != nil {
		return FileRecord{}, err
	}
	return s.PutFile(fileName, data, author)
}

// PutFile writes or imports a named Office file into workspace/office and indexes it.
func (s *Store) PutFile(fileName string, data []byte, author string) (FileRecord, error) {
	clean := sanitizeFileName(fileName)
	kind, ok := KindFromExt(clean)
	if !ok {
		return FileRecord{}, errors.New("only .docx, .pdf, .pptx, and .xlsx files are supported")
	}
	if len(data) == 0 {
		return FileRecord{}, errors.New("empty file payload")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	fullPath := filepath.Join(s.officeDir, clean)
	tmpPath := fullPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return FileRecord{}, err
	}
	if err := os.Rename(tmpPath, fullPath); err != nil {
		_ = os.Remove(tmpPath)
		return FileRecord{}, err
	}
	id := stableIDForKey(clean)
	if s.meta.Versions[id] <= 0 {
		s.meta.Versions[id] = 1
	} else {
		s.meta.Versions[id]++
	}
	putSum := sha256.Sum256(data)
	s.meta.Hashes[id] = hex.EncodeToString(putSum[:])
	if strings.TrimSpace(author) != "" {
		s.meta.Authors[id] = strings.TrimSpace(author)
	}
	s.ensureVersionSnapshotLocked(id, s.meta.Versions[id], filepath.Ext(clean), data)
	s.saveMetaLocked()
	rec, err := s.indexFileLocked(id, fullPath, clean, kind, s.officeDir, false)
	if err != nil {
		return FileRecord{}, err
	}
	return *rec, nil
}

// SaveBytes atomically updates an existing managed or in-place mounted file,
// archives both previous and new revisions, and broadcasts a real-time LAN sync event.
func (s *Store) SaveBytes(id string, data []byte, author string) (FileRecord, error) {
	if len(data) == 0 {
		return FileRecord{}, errors.New("empty save payload")
	}
	s.mu.Lock()
	rec, ok := s.files[id]
	if !ok {
		s.mu.Unlock()
		return FileRecord{}, os.ErrNotExist
	}
	if prevBytes, err := os.ReadFile(rec.Path); err == nil && len(prevBytes) > 0 {
		s.ensureVersionSnapshotLocked(id, rec.Version, filepath.Ext(rec.Name), prevBytes)
	}

	// Skip no-op byte-identical auto-saves cleanly without bumping version
	newSum := sha256.Sum256(data)
	newHex := hex.EncodeToString(newSum[:])
	if newHex == rec.SHA256 {
		cp := *rec
		s.mu.Unlock()
		return cp, nil
	}

	tmpPath := rec.Path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		s.mu.Unlock()
		return FileRecord{}, err
	}
	if err := os.Rename(tmpPath, rec.Path); err != nil {
		_ = os.Remove(tmpPath)
		s.mu.Unlock()
		return FileRecord{}, err
	}
	s.meta.Versions[id]++
	s.meta.Hashes[id] = newHex
	if strings.TrimSpace(author) != "" {
		s.meta.Authors[id] = strings.TrimSpace(author)
	}
	s.ensureVersionSnapshotLocked(id, s.meta.Versions[id], filepath.Ext(rec.Name), data)
	s.saveMetaLocked()
	updated, err := s.indexFileLocked(id, rec.Path, rec.Name, rec.Kind, rec.WorkDir, rec.InPlace)
	s.mu.Unlock()
	if err != nil {
		return FileRecord{}, err
	}
	s.broadcastUpdated(updated, updated.UpdatedBy)
	return *updated, nil
}

// ImportLocalPath copies any local .docx/.pdf/.pptx/.xlsx file into workspace/office.
func (s *Store) ImportLocalPath(srcPath string, author string) (FileRecord, error) {
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		return FileRecord{}, err
	}
	return s.PutFile(filepath.Base(srcPath), raw, author)
}

// MountLocalPath mounts an existing local file in-place without moving or copying it out
// of its original directory (ideal for Agent Lite workspaces).
func (s *Store) MountLocalPath(srcPath, workDir, parentSessionID, author string) (FileRecord, error) {
	absPath, err := filepath.Abs(strings.TrimSpace(srcPath))
	if err != nil {
		return FileRecord{}, err
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return FileRecord{}, fmt.Errorf("file not accessible: %s", absPath)
	}
	kind, ok := KindFromExt(absPath)
	if !ok {
		return FileRecord{}, errors.New("only .docx, .pdf, .pptx, and .xlsx files are supported")
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = filepath.Dir(absPath)
	} else if absWD, err := filepath.Abs(workDir); err == nil {
		workDir = absWD
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	id := stableIDForKey("inplace:" + absPath)
	s.meta.Mounts[id] = MountedLink{
		Path:            absPath,
		WorkDir:         workDir,
		ParentSessionID: strings.TrimSpace(parentSessionID),
	}
	if strings.TrimSpace(author) != "" {
		s.meta.Authors[id] = strings.TrimSpace(author)
	}
	if strings.TrimSpace(parentSessionID) != "" {
		sb := s.meta.Sessions[id]
		sb.ParentSessionID = strings.TrimSpace(parentSessionID)
		if sb.Mode == "" {
			sb.Mode = "fork"
		}
		s.meta.Sessions[id] = sb
	}
	s.saveMetaLocked()
	rec, err := s.indexFileLocked(id, absPath, filepath.Base(absPath), kind, workDir, true)
	if err != nil {
		return FileRecord{}, err
	}
	return *rec, nil
}

// ListComments returns a deep copy of all internal collaborative comment threads for a file.
func (s *Store) ListComments(id string) []Comment {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.meta.Comments[id]
	out := make([]Comment, len(src))
	for i, c := range src {
		cp := c
		if len(c.Replies) > 0 {
			cp.Replies = append([]CommentReply(nil), c.Replies...)
		}
		if len(c.AISteps) > 0 {
			cp.AISteps = append([]string(nil), c.AISteps...)
		}
		out[i] = cp
	}
	return out
}

func (s *Store) CommentSeq(id string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.meta.CommentSeqs[id]
}

func (s *Store) GetComment(id, commentID string) (Comment, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range s.meta.Comments[id] {
		if c.ID == commentID {
			cp := c
			if len(c.Replies) > 0 {
				cp.Replies = append([]CommentReply(nil), c.Replies...)
			}
			if len(c.AISteps) > 0 {
				cp.AISteps = append([]string(nil), c.AISteps...)
			}
			return cp, true
		}
	}
	return Comment{}, false
}

// AddComment preserves backwards compatibility with simple callers/tests.
func (s *Store) AddComment(id, author, authorKind, anchor, body string) (Comment, error) {
	return s.AddCommentThread(id, author, authorKind, CommentLocator{Quote: strings.TrimSpace(anchor)}, body)
}

// AddCommentThread appends a new Feishu-style internal comment thread and bumps CommentSeq.
func (s *Store) AddCommentThread(id, author, authorKind string, loc CommentLocator, body string) (Comment, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return Comment{}, errors.New("comment body is empty")
	}
	if strings.TrimSpace(author) == "" {
		author = "局域网成员"
	}
	if authorKind != "agent" {
		authorKind = "human"
	}
	loc.Quote = strings.TrimSpace(loc.Quote)
	loc.Context = strings.TrimSpace(loc.Context)
	loc.CellRef = strings.TrimSpace(loc.CellRef)
	now := time.Now().UnixMilli()

	s.mu.Lock()
	s.meta.CommentSeqs[id]++
	seq := s.meta.CommentSeqs[id]
	c := Comment{
		ID:          fmt.Sprintf("c-%d", time.Now().UnixNano()),
		Author:      strings.TrimSpace(author),
		AuthorKind:  authorKind,
		Anchor:      loc.Quote,
		Locator:     loc,
		Body:        body,
		ChangeSeq:   seq,
		CreatedAtMs: now,
		UpdatedAtMs: now,
	}
	s.meta.Comments[id] = append(s.meta.Comments[id], c)
	s.saveMetaLocked()
	rec := s.files[id]
	if rec != nil {
		rec.CommentSeq = seq
		rec.OpenCommentCount = s.countOpenCommentsLocked(id)
	}
	s.mu.Unlock()

	s.broadcastCommentEvent(rec, "office_comment_added", c.Author, c.AuthorKind, c.ID, c.Body, seq)
	return c, nil
}

// ReplyTarget optionally references a specific earlier reply in a nested ("楼中楼") comment discussion.
type ReplyTarget struct {
	ReplyToID      string
	ReplyToAuthor  string
	ReplyToExcerpt string
}

// AddCommentReply appends a threaded reply inside an existing internal comment and bumps CommentSeq.
func (s *Store) AddCommentReply(id, commentID, author, authorKind, body string, docUpdated bool, docVersion int, targets ...ReplyTarget) (CommentReply, Comment, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return CommentReply{}, Comment{}, errors.New("reply body is empty")
	}
	if strings.TrimSpace(author) == "" {
		author = "局域网成员"
	}
	if authorKind != "agent" {
		authorKind = "human"
	}
	var tgt ReplyTarget
	if len(targets) > 0 {
		tgt = targets[0]
	}
	now := time.Now().UnixMilli()

	s.mu.Lock()
	list := s.meta.Comments[id]
	idx := -1
	for i := range list {
		if list[i].ID == commentID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return CommentReply{}, Comment{}, os.ErrNotExist
	}
	// If ReplyToID is provided without author/excerpt, auto-resolve from existing thread replies
	if tgt.ReplyToID != "" && (tgt.ReplyToAuthor == "" || tgt.ReplyToExcerpt == "") {
		for _, prev := range list[idx].Replies {
			if prev.ID == tgt.ReplyToID {
				if tgt.ReplyToAuthor == "" {
					tgt.ReplyToAuthor = prev.Author
				}
				if tgt.ReplyToExcerpt == "" {
					tgt.ReplyToExcerpt = truncateRunes(prev.Body, 80)
				}
				break
			}
		}
	}
	s.meta.CommentSeqs[id]++
	seq := s.meta.CommentSeqs[id]
	rep := CommentReply{
		ID:             fmt.Sprintf("r-%d", time.Now().UnixNano()),
		Author:         strings.TrimSpace(author),
		AuthorKind:     authorKind,
		Body:           body,
		ReplyToID:      strings.TrimSpace(tgt.ReplyToID),
		ReplyToAuthor:  strings.TrimSpace(tgt.ReplyToAuthor),
		ReplyToExcerpt: truncateRunes(strings.TrimSpace(tgt.ReplyToExcerpt), 96),
		DocUpdated:     docUpdated,
		DocVersion:     docVersion,
		ChangeSeq:      seq,
		CreatedAtMs:    now,
	}
	list[idx].Replies = append(list[idx].Replies, rep)
	list[idx].UpdatedAtMs = now
	s.meta.Comments[id] = list
	s.saveMetaLocked()
	updatedThread := list[idx]
	if len(list[idx].Replies) > 0 {
		updatedThread.Replies = append([]CommentReply(nil), list[idx].Replies...)
	}
	rec := s.files[id]
	if rec != nil {
		rec.CommentSeq = seq
	}
	s.mu.Unlock()

	s.broadcastCommentEvent(rec, "office_comment_updated", rep.Author, rep.AuthorKind, commentID, rep.Body, seq)
	return rep, updatedThread, nil
}

// SetCommentResolved marks an internal comment thread resolved or reopened.
func (s *Store) SetCommentResolved(id, commentID string, resolved bool, actor string) (Comment, error) {
	now := time.Now().UnixMilli()
	s.mu.Lock()
	list := s.meta.Comments[id]
	idx := -1
	for i := range list {
		if list[i].ID == commentID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return Comment{}, os.ErrNotExist
	}
	s.meta.CommentSeqs[id]++
	seq := s.meta.CommentSeqs[id]
	list[idx].Resolved = resolved
	if resolved {
		list[idx].ResolvedBy = strings.TrimSpace(actor)
	} else {
		list[idx].ResolvedBy = ""
	}
	list[idx].UpdatedAtMs = now
	s.meta.Comments[id] = list
	s.saveMetaLocked()
	updated := list[idx]
	rec := s.files[id]
	if rec != nil {
		rec.CommentSeq = seq
		rec.OpenCommentCount = s.countOpenCommentsLocked(id)
	}
	s.mu.Unlock()

	s.broadcastCommentEvent(rec, "office_comment_updated", actor, "human", commentID, "resolved", seq)
	return updated, nil
}

// DeleteComment permanently removes an internal comment thread.
func (s *Store) DeleteComment(id, commentID string) error {
	s.mu.Lock()
	list := s.meta.Comments[id]
	idx := -1
	for i := range list {
		if list[i].ID == commentID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return os.ErrNotExist
	}
	s.meta.Comments[id] = append(list[:idx], list[idx+1:]...)
	s.meta.CommentSeqs[id]++
	seq := s.meta.CommentSeqs[id]
	s.saveMetaLocked()
	rec := s.files[id]
	if rec != nil {
		rec.CommentSeq = seq
		rec.OpenCommentCount = s.countOpenCommentsLocked(id)
	}
	s.mu.Unlock()

	s.broadcastCommentEvent(rec, "office_comment_updated", s.hostName, "human", commentID, "deleted", seq)
	return nil
}

// UpdateCommentAIState updates live AI execution progress on a comment thread and broadcasts it.
func (s *Store) UpdateCommentAIState(id, commentID, status, runID string, steps []string, errMsg string) (Comment, bool) {
	s.mu.Lock()
	list := s.meta.Comments[id]
	idx := -1
	for i := range list {
		if list[i].ID == commentID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return Comment{}, false
	}
	list[idx].AIStatus = status
	if runID != "" {
		list[idx].AIRunID = runID
	}
	if steps != nil {
		if len(steps) > 6 {
			steps = steps[len(steps)-6:]
		}
		list[idx].AISteps = append([]string(nil), steps...)
	}
	list[idx].AIError = errMsg
	list[idx].UpdatedAtMs = time.Now().UnixMilli()
	s.meta.Comments[id] = list
	s.saveMetaLocked()
	updated := list[idx]
	seq := s.meta.CommentSeqs[id]
	rec := s.files[id]
	s.mu.Unlock()

	s.broadcastCommentEvent(rec, "office_comment_updated", "✦ AI", "agent", commentID, status, seq)
	return updated, true
}

// GetWatermark returns the last acknowledged file version and comment sequence for a given reader session.
func (s *Store) GetWatermark(id, readerID string) (ReaderWatermark, bool) {
	readerID = strings.TrimSpace(readerID)
	if readerID == "" {
		return ReaderWatermark{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m, ok := s.meta.Watermarks[id]; ok {
		if wm, ok2 := m[readerID]; ok2 {
			return wm, true
		}
	}
	return ReaderWatermark{}, false
}

// SetWatermark persists the latest seen file version and comment sequence for a reader session.
func (s *Store) SetWatermark(id, readerID string, fileVer, commentSeq int) ReaderWatermark {
	readerID = strings.TrimSpace(readerID)
	if readerID == "" {
		readerID = "default"
	}
	wm := ReaderWatermark{
		ReaderID:    readerID,
		FileVersion: fileVer,
		CommentSeq:  commentSeq,
		UpdatedAtMs: time.Now().UnixMilli(),
	}
	s.mu.Lock()
	if s.meta.Watermarks[id] == nil {
		s.meta.Watermarks[id] = map[string]ReaderWatermark{}
	}
	s.meta.Watermarks[id][readerID] = wm
	s.saveMetaLocked()
	s.mu.Unlock()
	return wm
}

// EnsureWorkspaceToken returns (or creates & persists) the LAN share token for a workspace ID.
func (s *Store) EnsureWorkspaceToken(wsID string) string {
	wsID = strings.TrimSpace(wsID)
	if wsID == "" {
		wsID = DefaultWorkspaceID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if tok := s.meta.WorkspaceTokens[wsID]; tok != "" {
		return tok
	}
	tok := randomHexToken(12)
	s.meta.WorkspaceTokens[wsID] = tok
	s.saveMetaLocked()
	return tok
}

// ValidateWorkspaceToken verifies a LAN colleague's workspace share token in constant time.
func (s *Store) ValidateWorkspaceToken(wsID, token string) bool {
	wsID = strings.TrimSpace(wsID)
	token = strings.TrimSpace(token)
	if wsID == "" || token == "" {
		return false
	}
	s.mu.RLock()
	expected := s.meta.WorkspaceTokens[wsID]
	s.mu.RUnlock()
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(token)) == 1
}

// UnmountFile detaches an in-place mounted file from the Hub index without deleting the file on disk.
// For hub-managed copies under workspace/office, it removes the copy cleanly.
func (s *Store) UnmountFile(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.files[id]
	if !ok {
		return os.ErrNotExist
	}
	if rec.InPlace {
		delete(s.meta.Mounts, id)
	} else {
		_ = os.Remove(rec.Path)
	}
	delete(s.files, id)
	s.saveMetaLocked()
	return nil
}

// RegisterStudioMount persists an Artifacts Studio directory created inside a case workspace.
func (s *Store) RegisterStudioMount(m StudioMount) StudioMount {
	if abs, err := filepath.Abs(m.Root); err == nil {
		m.Root = abs
	}
	wsInfo := ResolveWorkspaceInfo(m.WorkspacePath, s.officeDir)
	if m.WorkspacePath == "" {
		wsInfo = ResolveWorkspaceInfo(m.Root, s.officeDir)
	}
	m.WorkspaceID = wsInfo.ID
	m.WorkspaceName = wsInfo.Name
	m.WorkspacePath = wsInfo.Path
	s.mu.Lock()
	if s.meta.WorkspaceTokens[wsInfo.ID] == "" {
		s.meta.WorkspaceTokens[wsInfo.ID] = randomHexToken(12)
	}
	s.meta.StudioMounts[m.Root] = m
	s.saveMetaLocked()
	s.mu.Unlock()
	return m
}

// ListStudioMounts returns all persisted in-place Studio mounts whose directories still exist.
func (s *Store) ListStudioMounts() []StudioMount {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]StudioMount, 0, len(s.meta.StudioMounts))
	for _, m := range s.meta.StudioMounts {
		if info, err := os.Stat(m.Root); err == nil && info.IsDir() {
			out = append(out, m)
		}
	}
	return out
}

// RemoveStudioMount detaches a Studio directory from the Hub registry without deleting disk files.
func (s *Store) RemoveStudioMount(root string) {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	s.mu.Lock()
	delete(s.meta.StudioMounts, root)
	s.saveMetaLocked()
	s.mu.Unlock()
}
