package strictoffice

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlite/internal/lanhub"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/originguard"
)

const (
	ModuleID      = "strict-office"
	ModuleVersion = "1.0.0"
)

var cspMetaRe = regexp.MustCompile(`(?is)<meta[^>]+http-equiv\s*=\s*["']Content-Security-Policy["'][^>]*>`)

// ResolveOfficeDist finds a valid GenOffice static SPA bundle directory (`docs/index.html`)
// across explicit module directories, AGENTLITE_OFFICE_DIST, and developer fallbacks.
func ResolveOfficeDist(candidates ...string) string {
	var check []string
	for _, c := range candidates {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		check = append(check, c, filepath.Join(c, "web", "office-dist"))
	}
	if env := strings.TrimSpace(os.Getenv("AGENTLITE_OFFICE_DIST")); env != "" {
		check = append(check, env)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		check = append(check, filepath.Join(home, ".lanoffice", "office-dist"))
	}
	for _, dir := range check {
		if st, err := os.Stat(filepath.Join(dir, "docs", "index.html")); err == nil && !st.IsDir() {
			return dir
		}
	}
	for _, c := range candidates {
		if strings.TrimSpace(c) != "" {
			return strings.TrimSpace(c)
		}
	}
	return ""
}

// KindTitle returns a concise bilingual display badge for a strict-Office Kind.
func KindTitle(k Kind) string {
	switch k {
	case KindDocs:
		return "Word (.docx)"
	case KindSheets:
		return "Excel (.xlsx)"
	case KindSlides:
		return "PPT (.pptx)"
	case KindPDF:
		return "PDF"
	default:
		return "Office"
	}
}

// AgentConfig configures how StrictOffice bridges @Agent comment mentions to Agent Lite sessions.
type AgentConfig struct {
	Adapter   string // "agentlite" | "none"
	AgentName string // display name in UI & comment rail (default "Agent")
	AllowLAN  bool   // if false, LAN guest @Agent mentions wait for host approval; true dispatches directly
	HubURL    string // optional back-link URL for standalone hub tabs ("" inside embedded Workbench WebView)
}

type targetQueueLock struct {
	mu      sync.Mutex
	pending int32
}

type pendingApprovalRun struct {
	ID        string
	FileID    string
	CommentID string
	ReplyToID string
	Body      string
	Author    string
}

// AgentBridge routes @Agent comment mentions and Ribbon batch review actions
// directly into Agent Lite's session wakeup channel (`oabridge.WakeEvent`).
type AgentBridge struct {
	cfg           AgentConfig
	store         *Store
	onWake        func(oabridge.WakeEvent)
	sessionForDoc func(fileID string) string
	mentionRe     *regexp.Regexp
	stripRe       *regexp.Regexp

	mu            sync.Mutex
	runSeq        uint64
	pendingRuns   map[string]pendingApprovalRun
	targetLocksMu sync.Mutex
	targetLocks   map[string]*targetQueueLock
}

func NewAgentBridge(cfg AgentConfig, store *Store) *AgentBridge {
	if strings.TrimSpace(cfg.AgentName) == "" {
		cfg.AgentName = "Agent"
	}
	if strings.TrimSpace(cfg.Adapter) == "" {
		cfg.Adapter = "agentlite"
	}
	escaped := regexp.QuoteMeta(cfg.AgentName)
	pat := fmt.Sprintf(`(?i)@(?:%s|agent\s*lite|agent|ai|助手)(?:\b|[\s，,。：:！？!\?\p{Han}]|$)`, escaped)
	stripPat := fmt.Sprintf(`(?i)@(?:%s|agent\s*lite|agent|ai|助手)\s*`, escaped)
	return &AgentBridge{
		cfg:         cfg,
		store:       store,
		mentionRe:   regexp.MustCompile(pat),
		stripRe:     regexp.MustCompile(stripPat),
		pendingRuns: map[string]pendingApprovalRun{},
		targetLocks: map[string]*targetQueueLock{},
	}
}

func (b *AgentBridge) SetWakeHandler(onWake func(oabridge.WakeEvent), sessionLookup func(fileID string) string) {
	b.mu.Lock()
	b.onWake = onWake
	b.sessionForDoc = sessionLookup
	b.mu.Unlock()
}

func (b *AgentBridge) acquireTargetLock(targetKey string, onWait func(ahead int)) func() {
	b.targetLocksMu.Lock()
	if b.targetLocks == nil {
		b.targetLocks = map[string]*targetQueueLock{}
	}
	entry, ok := b.targetLocks[targetKey]
	if !ok {
		entry = &targetQueueLock{}
		b.targetLocks[targetKey] = entry
	}
	b.targetLocksMu.Unlock()

	ahead := int(atomic.AddInt32(&entry.pending, 1) - 1)
	if ahead > 0 && onWait != nil {
		onWait(ahead)
	}
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		atomic.AddInt32(&entry.pending, -1)
	}
}

func (b *AgentBridge) Enabled() bool {
	return b != nil && b.cfg.Adapter != "none"
}

func (b *AgentBridge) MentionsAgent(text string) bool {
	if b == nil || b.mentionRe == nil {
		return false
	}
	return b.mentionRe.MatchString(text)
}

func (b *AgentBridge) StripAgentMention(text string) string {
	if b == nil || b.stripRe == nil {
		return strings.TrimSpace(text)
	}
	cleaned := strings.TrimSpace(b.stripRe.ReplaceAllString(text, ""))
	if cleaned == "" {
		return strings.TrimSpace(text)
	}
	return cleaned
}

func (b *AgentBridge) nextRunID() string {
	b.mu.Lock()
	b.runSeq++
	seq := b.runSeq
	b.mu.Unlock()
	return fmt.Sprintf("sorun_%d_%d", time.Now().UnixMilli(), seq)
}

func (b *AgentBridge) resolveSessionID(rec FileRecord) string {
	b.mu.Lock()
	lookup := b.sessionForDoc
	b.mu.Unlock()
	if lookup != nil {
		if sid := strings.TrimSpace(lookup(rec.ID)); sid != "" {
			return sid
		}
	}
	if strings.TrimSpace(rec.ParentSessionID) != "" {
		return strings.TrimSpace(rec.ParentSessionID)
	}
	return strings.TrimSpace(rec.DocSessionID)
}

func (b *AgentBridge) DispatchFromComment(rec FileRecord, thread Comment, rawTriggerBody string, author string, isHost bool, replyToID ...string) (string, error) {
	if !b.Enabled() {
		return "", errors.New("agent bridge is disabled")
	}
	runID := b.nextRunID()
	targetReplyID := ""
	if len(replyToID) > 0 {
		targetReplyID = strings.TrimSpace(replyToID[0])
	}
	if !isHost && !b.cfg.AllowLAN {
		b.mu.Lock()
		b.pendingRuns[runID] = pendingApprovalRun{
			ID:        runID,
			FileID:    rec.ID,
			CommentID: thread.ID,
			ReplyToID: targetReplyID,
			Body:      rawTriggerBody,
			Author:    author,
		}
		b.mu.Unlock()
		_, _ = b.store.UpdateCommentAIState(rec.ID, thread.ID, "pending_approval", runID, []string{"等待本机主持人批准局域网 @Agent 请求"}, "")
		if b.store.Hub() != nil && rec.RoomID != "" {
			if rm := b.store.Hub().GetRoom(rec.RoomID); rm != nil {
				rm.EmitRoomEvent(lanhub.Participant{
					ID:   "agent-approval",
					Name: author,
					Kind: "human",
				}, lanhub.RoomEvent{
					Kind:      "agent_approval_needed",
					ActorName: author,
					Text:      fmt.Sprintf("%s 在评论中请求 @%s 协助，等待主持人批准", author, b.cfg.AgentName),
				})
			}
		}
		return runID, nil
	}
	return runID, b.fireWakeForComment(runID, rec, thread, rawTriggerBody, author, targetReplyID)
}

func (b *AgentBridge) fireWakeForComment(runID string, rec FileRecord, thread Comment, rawTriggerBody string, author string, replyToID string) error {
	b.mu.Lock()
	wakeFn := b.onWake
	b.mu.Unlock()
	if wakeFn == nil {
		return errors.New("Agent Lite session wakeup handler is not attached")
	}
	rel := b.acquireTargetLock("office:"+rec.ID, nil)
	defer rel()

	_, _ = b.store.UpdateCommentAIState(rec.ID, thread.ID, "running", runID, []string{"已唤醒 Agent Lite 会话，正在读取文档上下文…"}, "")

	var sb strings.Builder
	fmt.Fprintf(&sb, "[严谨 Office 协作评论唤醒 · %s]\n", KindTitle(rec.Kind))
	fmt.Fprintf(&sb, "- 文件名称：%s\n- 文件 ID：`%s`\n- 原位路径：`%s`\n- 评论线程 ID：`%s`\n", rec.Name, rec.ID, rec.Path, thread.ID)
	if replyToID != "" {
		fmt.Fprintf(&sb, "- 触发回复 ID：`%s`\n", replyToID)
	}
	if q := strings.TrimSpace(thread.Locator.Quote); q != "" {
		fmt.Fprintf(&sb, "- 划词引用原文：%q\n", q)
	} else if a := strings.TrimSpace(thread.Anchor); a != "" {
		fmt.Fprintf(&sb, "- 引用锚点：%q\n", a)
	}
	if ctxSnippet := strings.TrimSpace(thread.Locator.Context); ctxSnippet != "" {
		fmt.Fprintf(&sb, "- 所在段落上下文：%q\n", ctxSnippet)
	}
	if thread.Locator.Page > 0 {
		fmt.Fprintf(&sb, "- 页码：第 %d 页\n", thread.Locator.Page)
	}
	if thread.Locator.CellRef != "" {
		fmt.Fprintf(&sb, "- 单元格：`%s`\n", thread.Locator.CellRef)
	}
	sb.WriteString("\n评论串完整上下文：\n")
	fmt.Fprintf(&sb, "1. [%s] %s\n", thread.Author, strings.TrimSpace(thread.Body))
	for i, r := range thread.Replies {
		prefix := ""
		if r.ReplyToAuthor != "" {
			prefix = fmt.Sprintf("（回复 @%s）", r.ReplyToAuthor)
		}
		fmt.Fprintf(&sb, "%d. [%s]%s %s\n", i+2, r.Author, prefix, strings.TrimSpace(r.Body))
	}
	fmt.Fprintf(&sb, "\n最新触发指令（来自 %s）：%s\n\n", author, b.StripAgentMention(rawTriggerBody))
	fmt.Fprintf(&sb, "处理要求：\n"+
		"1. 优先调用 `strict_office` 工具（或 `module_control` 的 `strict-office` 模块动作）：先用 `action:\"delta\"` 或 `action:\"inspect\"` 按需渐进读取 `%s` 的变更段落/关键词，不要盲目整篇倾倒；\n"+
		"2. 若用户要求在 Word 文档中添加专业审阅批注气泡，请调用 `strict_office(action:\"annotate_docx\", file_id:%q, annotations:[...])`；若需直接修订原文件，保存后编辑器会自动热刷新；\n"+
		"3. 完成后务必调用 `strict_office(action:\"comments_reply\", file_id:%q, comment_id:%q, reply_to_id:%q, body:\"...\")` 在该评论串内闭环回复说明处理结果。",
		rec.ID, rec.ID, rec.ID, thread.ID, replyToID,
	)

	wakeFn(oabridge.WakeEvent{
		ArtifactID:    rec.ID,
		ArtifactType:  "strict-office:" + string(rec.Kind),
		ArtifactTitle: rec.Name,
		Root:          rec.Path,
		SessionID:     b.resolveSessionID(rec),
		ThreadID:      thread.ID,
		Anchor:        thread.Locator.Quote,
		SenderName:    author,
		SenderRole:    "editor",
		Title:         rec.Name,
		Deliver:       "send",
		Prompt:        sb.String(),
	})
	return nil
}

func (b *AgentBridge) DispatchBatchDocxComments(rec FileRecord, action string, author string, isHost bool) (Comment, string, error) {
	if !b.Enabled() {
		return Comment{}, "", errors.New("agent bridge is disabled")
	}
	if strings.TrimSpace(author) == "" {
		author = "本机成员"
	}
	label := "AI 逐条处理文档内的 Word 批注"
	if action == "summarize_revisions" {
		label = "AI 通读并总结文档内的修订与批注"
	}
	thread, err := b.store.AddCommentThread(rec.ID, author, "human", CommentLocator{
		Surface: string(rec.Kind),
		Quote:   "文档级任务 · " + label,
	}, "@"+b.cfg.AgentName+" 请执行："+label)
	if err != nil {
		return Comment{}, "", err
	}
	runID, err := b.DispatchFromComment(rec, thread, thread.Body, author, isHost)
	if fresh, ok := b.store.GetComment(rec.ID, thread.ID); ok {
		thread = fresh
	}
	return thread, runID, err
}

func (b *AgentBridge) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/agent/status", b.handleStatus)
	mux.HandleFunc("/api/v1/agent/reset", b.handleReset)
	mux.HandleFunc("/api/v1/agent/approve", b.handleApprove)
}

func (b *AgentBridge) handleStatus(w http.ResponseWriter, r *http.Request) {
	fileID := r.URL.Query().Get("file_id")
	var fileInfo any
	if fileID != "" && b.store != nil {
		if rec, ok := b.store.Get(fileID); ok {
			fileInfo = map[string]any{
				"file_id":        rec.ID,
				"work_dir":       rec.WorkDir,
				"in_place":       rec.InPlace,
				"doc_session_id": rec.DocSessionID,
				"session_mode":   "fork",
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":    b.Enabled(),
		"reachable":  b.Enabled(),
		"adapter":    b.cfg.Adapter,
		"agent_name": b.cfg.AgentName,
		"allow_lan":  b.cfg.AllowLAN,
		"is_host":    isLoopbackReq(r),
		"hub_url":    b.cfg.HubURL,
		"file":       fileInfo,
	})
}

func (b *AgentBridge) handleReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		FileID string `json:"file_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.FileID != "" && b.store != nil {
		b.store.ResetDocSession(req.FileID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (b *AgentBridge) handleApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if !isLoopbackReq(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only host can approve LAN agent runs"})
		return
	}
	var req struct {
		RunID   string `json:"run_id"`
		Approve bool   `json:"approve"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	b.mu.Lock()
	pending, ok := b.pendingRuns[req.RunID]
	delete(b.pendingRuns, req.RunID)
	b.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "pending run not found"})
		return
	}
	if !req.Approve {
		_, _ = b.store.UpdateCommentAIState(pending.FileID, pending.CommentID, "rejected", pending.ID, nil, "主持人已拒绝该请求")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "rejected"})
		return
	}
	rec, ok := b.store.Get(pending.FileID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
		return
	}
	thread, ok := b.store.GetComment(pending.FileID, pending.CommentID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "comment not found"})
		return
	}
	if err := b.fireWakeForComment(pending.ID, rec, thread, pending.Body, pending.Author, pending.ReplyToID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "running"})
}

func isLoopbackReq(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// Service serves both the Strict-Office REST API (/api/office/...) and the
// GenOffice web renderers (/office/{docs,pdf,slides,sheets}/...) with
// browser bridges and LAN collaboration overlay injected dynamically.
type Service struct {
	Store       *Store
	AgentBridge *AgentBridge

	distMu      sync.RWMutex
	OfficeDist  string
	RPCUpstream string
	rpcProxy    *httputil.ReverseProxy
}

func NewService(store *Store, officeDist string, rpcUpstream string) *Service {
	svc := &Service{
		Store:       store,
		OfficeDist:  officeDist,
		RPCUpstream: strings.TrimRight(strings.TrimSpace(rpcUpstream), "/"),
	}
	if svc.RPCUpstream != "" {
		if u, err := url.Parse(svc.RPCUpstream); err == nil {
			svc.rpcProxy = httputil.NewSingleHostReverseProxy(u)
		}
	}
	return svc
}

func (svc *Service) SetOfficeDist(dir string) {
	svc.distMu.Lock()
	svc.OfficeDist = strings.TrimSpace(dir)
	svc.distMu.Unlock()
}

func (svc *Service) officeDistDir() string {
	svc.distMu.RLock()
	defer svc.distMu.RUnlock()
	return svc.OfficeDist
}

func (svc *Service) AppAvailability() map[string]bool {
	dist := svc.officeDistDir()
	out := map[string]bool{}
	for _, app := range []string{"docs", "pdf", "slides", "sheets"} {
		if dist == "" {
			out[app] = false
			continue
		}
		idx := filepath.Join(dist, app, "index.html")
		_, err := os.Stat(idx)
		out[app] = err == nil
	}
	return out
}

func (svc *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/office/files", svc.handleFilesRoot)
	mux.HandleFunc("/api/office/files/upload", svc.handleUpload)
	mux.HandleFunc("/api/office/files/create", svc.handleCreate)
	mux.HandleFunc("/api/office/files/import", svc.handleImport)
	mux.HandleFunc("/api/office/resolve", svc.handleResolve)
	mux.HandleFunc("/api/office/files/", svc.handleFileSubroute)
	mux.HandleFunc("/api/office/rpc/", svc.handleRPCProxy)
	mux.HandleFunc("/office/bridge/", svc.handleBridgeJS)
	mux.HandleFunc("/office/", svc.handleOfficeSPA)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func parseIntQuery(r *http.Request, key string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}

func parseBoolQuery(r *http.Request, key string) bool {
	raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	return raw == "1" || raw == "true" || raw == "yes"
}

func AuthorizeHubScope(r *http.Request, store *Store) (isHost bool, allowedWS string, authorized bool) {
	if isLoopbackReq(r) {
		return true, strings.TrimSpace(r.URL.Query().Get("ws")), true
	}
	ws := strings.TrimSpace(r.URL.Query().Get("ws"))
	tok := strings.TrimSpace(r.URL.Query().Get("t"))
	if ws != "" && tok != "" && store.ValidateWorkspaceToken(ws, tok) {
		return false, ws, true
	}
	return false, "", false
}

func (svc *Service) handleResolve(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("ref")
	rec, ok := svc.Store.ResolveFileRef(ref)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (svc *Service) handleFilesRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	isHost, allowedWS, ok := AuthorizeHubScope(r, svc.Store)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"files":          []FileRecord{},
			"availability":   svc.AppAvailability(),
			"rpc_bridge":     svc.RPCUpstream != "",
			"is_host":        false,
			"lan_restricted": true,
		})
		return
	}
	all := svc.Store.List()
	out := make([]FileRecord, 0, len(all))
	for _, f := range all {
		if allowedWS != "" && f.WorkspaceID != allowedWS {
			continue
		}
		out = append(out, f)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"files":          out,
		"availability":   svc.AppAvailability(),
		"rpc_bridge":     svc.RPCUpstream != "",
		"is_host":        isHost,
		"lan_restricted": false,
		"workspace_id":   allowedWS,
	})
}

func (svc *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if _, _, ok := AuthorizeHubScope(r, svc.Store); !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "workspace share token required on LAN"})
		return
	}
	var req struct {
		Kind    string `json:"kind"`
		Title   string `json:"title"`
		Author  string `json:"author"`
		WorkDir string `json:"work_dir"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if wd := strings.TrimSpace(req.WorkDir); wd != "" && wd != svc.Store.OfficeDir() {
		if absWD, err := filepath.Abs(wd); err == nil {
			kind := Kind(strings.ToLower(strings.TrimSpace(req.Kind)))
			extMap := map[Kind]string{KindDocs: ".docx", KindPDF: ".pdf", KindSlides: ".pptx", KindSheets: ".xlsx"}
			if ext, ok := extMap[kind]; ok {
				title := strings.TrimSpace(req.Title)
				if title == "" {
					title = "新建文档"
				}
				fname := sanitizeFileName(title)
				if !strings.HasSuffix(strings.ToLower(fname), ext) {
					fname += ext
				}
				var data []byte
				var bErr error
				switch kind {
				case KindDocs:
					data, bErr = NewBlankDOCX(title)
				case KindPDF:
					data, bErr = NewBlankPDF(title)
				case KindSlides:
					data, bErr = NewBlankPPTX(title)
				case KindSheets:
					data, bErr = NewBlankXLSX(title)
				}
				if bErr == nil {
					_ = os.MkdirAll(absWD, 0o755)
					targetPath := filepath.Join(absWD, fname)
					if err := os.WriteFile(targetPath, data, 0o644); err == nil {
						rec, err := svc.Store.MountLocalPath(targetPath, absWD, "", req.Author)
						if err == nil {
							writeJSON(w, http.StatusCreated, rec)
							return
						}
					}
				}
			}
		}
	}
	rec, err := svc.Store.CreateNew(Kind(strings.ToLower(strings.TrimSpace(req.Kind))), req.Title, req.Author)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (svc *Service) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if _, _, ok := AuthorizeHubScope(r, svc.Store); !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "workspace share token required on LAN"})
		return
	}
	if err := r.ParseMultipartForm(128 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing file field"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 128<<20))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	author := r.FormValue("author")
	workDir := strings.TrimSpace(r.FormValue("work_dir"))
	if workDir != "" && workDir != svc.Store.OfficeDir() {
		if absWD, err := filepath.Abs(workDir); err == nil {
			if _, ok := KindFromExt(header.Filename); ok {
				_ = os.MkdirAll(absWD, 0o755)
				targetPath := filepath.Join(absWD, sanitizeFileName(header.Filename))
				if err := os.WriteFile(targetPath, data, 0o644); err == nil {
					if rec, err := svc.Store.MountLocalPath(targetPath, absWD, "", author); err == nil {
						writeJSON(w, http.StatusCreated, rec)
						return
					}
				}
			}
		}
	}
	rec, err := svc.Store.PutFile(header.Filename, data, author)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (svc *Service) handleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if !isLoopbackReq(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "local path import is host-only"})
		return
	}
	var req struct {
		Path            string `json:"path"`
		Author          string `json:"author"`
		InPlace         bool   `json:"in_place"`
		WorkDir         string `json:"work_dir"`
		ParentSessionID string `json:"parent_session_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	var (
		rec FileRecord
		err error
	)
	if req.InPlace {
		rec, err = svc.Store.MountLocalPath(req.Path, req.WorkDir, req.ParentSessionID, req.Author)
	} else {
		rec, err = svc.Store.ImportLocalPath(req.Path, req.Author)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (svc *Service) handleFileSubroute(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/office/files/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "missing file id"})
		return
	}
	id := parts[0]
	sub := ""
	if len(parts) >= 2 {
		sub = parts[1]
	}

	switch sub {
	case "":
		rec, ok := svc.Store.Get(id)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
			return
		}
		writeJSON(w, http.StatusOK, rec)

	case "raw":
		switch r.Method {
		case http.MethodGet:
			data, rec, err := svc.Store.ReadBytes(id)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			ct := mime.TypeByExtension(filepath.Ext(rec.Name))
			if ct == "" {
				ct = "application/octet-stream"
			}
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-LanOffice-Version", fmt.Sprintf("%d", rec.Version))
			disp := "inline"
			if r.URL.Query().Get("download") == "1" {
				disp = "attachment"
			}
			w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=%q; filename*=UTF-8''%s", disp, rec.Name, url.PathEscape(rec.Name)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodPut:
			data, err := io.ReadAll(io.LimitReader(r.Body, 128<<20))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			author, _ := url.QueryUnescape(r.Header.Get("X-LanOffice-Author"))
			rec, err := svc.Store.SaveBytes(id, data, author)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, rec)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}

	case "unmount":
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		if !isLoopbackReq(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "unmount is host-only"})
			return
		}
		if err := svc.Store.UnmountFile(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "comments":
		svc.handleCommentsSubroute(w, r, id, parts[2:])

	case "process-docx-comments":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		if svc.AgentBridge == nil || !svc.AgentBridge.Enabled() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "Agent Lite session bridge is not active"})
			return
		}
		rec, ok := svc.Store.Get(id)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
			return
		}
		var req struct {
			Action string `json:"action"`
			Author string `json:"author"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
		thread, runID, err := svc.AgentBridge.DispatchBatchDocxComments(rec, req.Action, req.Author, isLoopbackReq(r))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"comment": thread, "run_id": runID})

	case "check":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		sinceVer := parseIntQuery(r, "since", -1)
		sinceCSeq := parseIntQuery(r, "comment_since", -1)
		readerID := r.URL.Query().Get("reader")
		res, err := CheckFileChanges(svc.Store, id, sinceVer, sinceCSeq, readerID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)

	case "delta":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		sinceVer := parseIntQuery(r, "since", -1)
		sinceCSeq := parseIntQuery(r, "comment_since", -1)
		readerID := r.URL.Query().Get("reader")
		scope := r.URL.Query().Get("scope")
		markRead := parseBoolQuery(r, "mark_read")
		res, err := BuildFileDelta(svc.Store, id, sinceVer, sinceCSeq, readerID, scope, markRead)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)

	case "inspect":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		query := r.URL.Query().Get("query")
		paraStart, paraEnd := parseParaRange(r.URL.Query().Get("para"))
		incDocx := parseBoolQuery(r, "docx_comments")
		incCmt := parseBoolQuery(r, "comments")
		res, err := InspectFile(svc.Store, id, query, paraStart, paraEnd, incDocx, incCmt)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown subroute"})
	}
}

func parseParaRange(raw string) (int, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, 0
	}
	if strings.Contains(raw, "-") {
		ps := strings.SplitN(raw, "-", 2)
		a, _ := strconv.Atoi(strings.TrimSpace(ps[0]))
		b, _ := strconv.Atoi(strings.TrimSpace(ps[1]))
		if a > 0 && b < a {
			b = a
		}
		return a, b
	}
	v, _ := strconv.Atoi(raw)
	return v, v
}

func (svc *Service) handleCommentsSubroute(w http.ResponseWriter, r *http.Request, fileID string, tail []string) {
	if len(tail) == 0 {
		switch r.Method {
		case http.MethodGet:
			rec, _ := svc.Store.Get(fileID)
			comments := svc.Store.ListComments(fileID)
			openCnt := 0
			for _, c := range comments {
				if !c.Resolved {
					openCnt++
				}
			}
			var peers []string
			if svc.Store.Hub() != nil && rec.RoomID != "" {
				if rm := svc.Store.Hub().GetRoom(rec.RoomID); rm != nil {
					for _, p := range rm.Peers() {
						if strings.TrimSpace(p.Name) != "" {
							peers = append(peers, p.Name)
						}
					}
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"comments":     comments,
				"comment_seq":  svc.Store.CommentSeq(fileID),
				"file_version": rec.Version,
				"open_count":   openCnt,
				"peers":        peers,
				"is_host":      isLoopbackReq(r),
			})
		case http.MethodPost:
			var req struct {
				Author       string         `json:"author"`
				AuthorKind   string         `json:"author_kind"`
				Anchor       string         `json:"anchor"`
				Locator      CommentLocator `json:"locator"`
				Body         string         `json:"body"`
				TriggerAgent bool           `json:"trigger_agent"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			if req.Locator.Quote == "" && strings.TrimSpace(req.Anchor) != "" {
				req.Locator.Quote = strings.TrimSpace(req.Anchor)
			}
			c, err := svc.Store.AddCommentThread(fileID, req.Author, req.AuthorKind, req.Locator, req.Body)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			if svc.AgentBridge != nil && req.AuthorKind != "agent" && (req.TriggerAgent || svc.AgentBridge.MentionsAgent(req.Body)) {
				if rec, ok := svc.Store.Get(fileID); ok {
					if _, err := svc.AgentBridge.DispatchFromComment(rec, c, req.Body, c.Author, isLoopbackReq(r)); err == nil {
						if fresh, ok := svc.Store.GetComment(fileID, c.ID); ok {
							c = fresh
						}
					} else if fresh, ok := svc.Store.UpdateCommentAIState(fileID, c.ID, "error", "", nil, err.Error()); ok {
						c = fresh
					}
				}
			}
			writeJSON(w, http.StatusCreated, c)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
		return
	}

	commentID := tail[0]
	if len(tail) == 1 {
		switch r.Method {
		case http.MethodPatch:
			var req struct {
				Resolved bool   `json:"resolved"`
				Actor    string `json:"actor"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			updated, err := svc.Store.SetCommentResolved(fileID, commentID, req.Resolved, req.Actor)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, updated)
		case http.MethodDelete:
			if err := svc.Store.DeleteComment(fileID, commentID); err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
		return
	}

	if len(tail) == 2 && tail[1] == "replies" {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		var req struct {
			Author         string `json:"author"`
			AuthorKind     string `json:"author_kind"`
			Body           string `json:"body"`
			ReplyToID      string `json:"reply_to_id"`
			ReplyToAuthor  string `json:"reply_to_author"`
			ReplyToExcerpt string `json:"reply_to_excerpt"`
			TriggerAgent   bool   `json:"trigger_agent"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		rep, updatedThread, err := svc.Store.AddCommentReply(fileID, commentID, req.Author, req.AuthorKind, req.Body, false, 0, ReplyTarget{
			ReplyToID:      req.ReplyToID,
			ReplyToAuthor:  req.ReplyToAuthor,
			ReplyToExcerpt: req.ReplyToExcerpt,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if svc.AgentBridge != nil && req.AuthorKind != "agent" && (req.TriggerAgent || svc.AgentBridge.MentionsAgent(req.Body)) {
			if rec, ok := svc.Store.Get(fileID); ok {
				if _, err := svc.AgentBridge.DispatchFromComment(rec, updatedThread, req.Body, rep.Author, isLoopbackReq(r), rep.ID); err == nil {
					if fresh, ok := svc.Store.GetComment(fileID, commentID); ok {
						updatedThread = fresh
					}
				} else if fresh, ok := svc.Store.UpdateCommentAIState(fileID, commentID, "error", "", nil, err.Error()); ok {
					updatedThread = fresh
				}
			}
		}
		writeJSON(w, http.StatusCreated, updatedThread)
		return
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown comments subroute"})
}

func (svc *Service) handleRPCProxy(w http.ResponseWriter, r *http.Request) {
	if svc.rpcProxy == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error":   "office-bridge sidecar is not running",
			"hint":    "Start optional office-bridge for stateful Slides/Sheets RPC, or use built-in pure-Go Artifact Studio Slides/Sheets.",
			"offline": true,
		})
		return
	}
	svc.rpcProxy.ServeHTTP(w, r)
}

func (svc *Service) handleBridgeJS(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(strings.TrimPrefix(r.URL.Path, "/office/bridge/"))
	raw, err := embeddedBridgesFS.ReadFile("bridges/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (svc *Service) handleOfficeSPA(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/office/")
	parts := strings.SplitN(rest, "/", 2)
	app := parts[0]
	if app != "docs" && app != "pdf" && app != "slides" && app != "sheets" {
		http.NotFound(w, r)
		return
	}
	subPath := ""
	if len(parts) == 2 {
		subPath = parts[1]
	}
	dist := svc.officeDistDir()
	appDir := filepath.Join(dist, app)
	if dist == "" {
		appDir = ""
	}
	if appDir == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>严谨 Office · %s</title></head>
<body style="font-family:-apple-system,sans-serif;max-width:600px;margin:64px auto;line-height:1.65;color:#1A1C21;">
<h2>尚未找到 GenOffice (%s) 静态渲染包</h2>
<p>请在 Agent Lite「模块 Modules」页安装或启用 <code>strict-office</code> 模块包（<code>strict-office-1.0.0.almod</code>）。</p>
</body></html>`, app, app)
		return
	}
	if _, err := os.Stat(filepath.Join(appDir, "index.html")); err != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>严谨 Office · %s</title></head>
<body style="font-family:-apple-system,sans-serif;max-width:600px;margin:64px auto;line-height:1.65;color:#1A1C21;">
<h2>GenOffice %s 前端资源未就绪</h2>
<p>当前未在 <code>%s</code> 找到静态文件，请重新安装 <code>strict-office</code> 模块包。</p>
</body></html>`, app, app, appDir)
		return
	}

	if subPath == "" || subPath == "index.html" {
		raw, err := os.ReadFile(filepath.Join(appDir, "index.html"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		html := cspMetaRe.ReplaceAllString(string(raw), "")
		bridgeScript := "docs-bridge.js"
		switch app {
		case "pdf":
			bridgeScript = "pdf-bridge.js"
		case "slides", "sheets":
			bridgeScript = "rpc-bridge.js"
		}
		inject := fmt.Sprintf(
			`<script src="/office/bridge/lan-polyfills.js"></script><script>window.__LANOFFICE_APP__=%q;</script><script src="/_lan/collab-overlay.js"></script><link rel="stylesheet" href="/_lan/lo-comments.css"><script src="/_lan/lo-comments.js"></script><script src="/office/bridge/%s"></script><script src="/office/bridge/lan-collab.js"></script>`,
			app, bridgeScript,
		)
		if idx := strings.Index(html, `<head>`); idx >= 0 {
			pos := idx + len(`<head>`)
			html = html[:pos] + "\n    " + inject + html[pos:]
		} else if idx := strings.Index(html, `<div id="root"></div>`); idx >= 0 {
			pos := idx + len(`<div id="root"></div>`)
			html = html[:pos] + "\n    " + inject + html[pos:]
		} else {
			html = inject + html
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(html))
		return
	}

	cleanSub := filepath.Clean("/" + subPath)
	fullPath := filepath.Join(appDir, strings.TrimPrefix(cleanSub, "/"))
	if !strings.HasPrefix(fullPath, appDir) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	http.ServeFile(w, r, fullPath)
}

// ==================== IN-PROCESS STRICT-OFFICE SERVER ====================

type OpenFileRequest struct {
	Path      string `json:"path,omitempty"`
	FileID    string `json:"file_id,omitempty"`
	Kind      Kind   `json:"kind,omitempty"`
	Title     string `json:"title,omitempty"`
	WorkDir   string `json:"work_dir,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Author    string `json:"author,omitempty"`
	Create    bool   `json:"create,omitempty"`
}

type OpenFileResult struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       Kind   `json:"kind"`
	Path       string `json:"path"`
	WorkDir    string `json:"work_dir"`
	Version    int    `json:"version"`
	ViewURL    string `json:"view_url"`
	LANURL     string `json:"lan_url,omitempty"`
	LANEnabled bool   `json:"lan_enabled"`
}

type LANShareInfo struct {
	FileID  string `json:"file_id"`
	Enabled bool   `json:"enabled"`
	URL     string `json:"url,omitempty"`
	LANIP   string `json:"lan_ip,omitempty"`
	Port    int    `json:"port,omitempty"`
}

// Server hosts the pure-Go Strict-Office runtime (Store + lanhub.Hub + loopback/LAN listeners)
// inside Agent Lite when the optional `strict-office` module is installed and enabled.
type Server struct {
	mu           sync.Mutex
	hub          *lanhub.Hub
	store        *Store
	bridge       *AgentBridge
	svc          *Service
	mux          *http.ServeMux
	handler      http.Handler // mux behind the local API shield (originguard)
	loopLn       net.Listener
	loopSrv      *http.Server
	loopPort     int
	lanLn        net.Listener
	lanSrv       *http.Server
	lanPort      int
	watchStop    chan struct{}
	docSessions  map[string]string // fileID -> Agent Lite sessionID
	lanSharedIDs map[string]bool   // fileID -> shared on LAN
}

func NewServer(workspaceDir string, officeDist string, onWake func(oabridge.WakeEvent)) (*Server, error) {
	hub := lanhub.NewHub()
	store, err := NewStore(workspaceDir, hub, "Agent Lite")
	if err != nil {
		hub.Close()
		return nil, err
	}
	bridge := NewAgentBridge(AgentConfig{
		Adapter:   "agentlite",
		AgentName: "Agent",
		AllowLAN:  true,
		HubURL:    "",
	}, store)
	svc := NewService(store, ResolveOfficeDist(officeDist), os.Getenv("AGENTLITE_OFFICE_RPC_URL"))
	svc.AgentBridge = bridge

	s := &Server{
		hub:          hub,
		store:        store,
		bridge:       bridge,
		svc:          svc,
		mux:          http.NewServeMux(),
		watchStop:    make(chan struct{}),
		docSessions:  map[string]string{},
		lanSharedIDs: map[string]bool{},
	}
	bridge.SetWakeHandler(onWake, s.sessionForFile)
	s.registerMuxRoutes()
	s.handler = guardHandler(s.mux)
	store.StartWatchLoop(s.watchStop)
	return s, nil
}

// guardHandler puts the loopback and LAN listeners behind originguard: the
// Host must be local (no DNS rebinding) and browser requests must come from
// the listener's own origin (no drive-by CSRF or foreign WebSockets into
// /rooms/<id>/ws). The office SPA, LAN viewers' browsers (same origin) and
// non-browser agent adapters (no Origin) keep working.
func guardHandler(next http.Handler) http.Handler {
	return originguard.Middleware(originguard.Config{}, next)
}

func (s *Server) registerMuxRoutes() {
	s.mux.HandleFunc("/_lan/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if !lanhub.ServeSharedAsset(w, r, name) {
			http.NotFound(w, r)
		}
	})
	s.mux.HandleFunc("/rooms/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/rooms/"), "/")
		parts := strings.Split(rest, "/")
		if len(parts) == 2 && parts[1] == "ws" && parts[0] != "" {
			if rm := s.hub.GetRoom(parts[0]); rm != nil {
				rm.ServeWS(w, r, "editor")
				return
			}
		}
		http.NotFound(w, r)
	})
	s.mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		lanBase, _, _ := s.ensureLANListener()
		loopBase, _ := s.ensureLoopbackListener()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"module_id":    ModuleID,
			"version":      ModuleVersion,
			"loopback_url": loopBase,
			"lan_url":      lanBase,
			"availability": s.svc.AppAvailability(),
		})
	})
	s.bridge.RegisterRoutes(s.mux)
	s.svc.RegisterRoutes(s.mux)
}

func (s *Server) sessionForFile(fileID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.docSessions[fileID]
}

func (s *Server) Store() *Store {
	return s.store
}

func (s *Server) SetOfficeDist(candidates ...string) string {
	resolved := ResolveOfficeDist(candidates...)
	s.svc.SetOfficeDist(resolved)
	return resolved
}

func (s *Server) OfficeDist() string {
	return s.svc.officeDistDir()
}

func (s *Server) Availability() map[string]bool {
	return s.svc.AppAvailability()
}

func (s *Server) ensureLoopbackListener() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loopLn != nil {
		return fmt.Sprintf("http://127.0.0.1:%d", s.loopPort), nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	s.loopLn = ln
	s.loopPort = ln.Addr().(*net.TCPAddr).Port
	s.loopSrv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func(srv *http.Server, l net.Listener) {
		_ = srv.Serve(l)
	}(s.loopSrv, ln)
	return fmt.Sprintf("http://127.0.0.1:%d", s.loopPort), nil
}

func (s *Server) ensureLANListener() (string, string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ip := lanhub.PrimaryLANIPv4()
	if s.lanLn != nil {
		return fmt.Sprintf("http://%s:%d", ip, s.lanPort), ip, s.lanPort
	}
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return "", ip, 0
	}
	s.lanLn = ln
	s.lanPort = ln.Addr().(*net.TCPAddr).Port
	s.lanSrv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func(srv *http.Server, l net.Listener) {
		_ = srv.Serve(l)
	}(s.lanSrv, ln)
	return fmt.Sprintf("http://%s:%d", ip, s.lanPort), ip, s.lanPort
}

func (s *Server) viewPathForRecord(rec FileRecord, includeWSToken bool) string {
	q := url.Values{}
	q.Set("doc", rec.ID)
	if includeWSToken && rec.WorkspaceID != "" {
		if tok := s.store.EnsureWorkspaceToken(rec.WorkspaceID); tok != "" {
			q.Set("ws", rec.WorkspaceID)
			q.Set("t", tok)
		}
	}
	return fmt.Sprintf("/office/%s/?%s", string(rec.Kind), q.Encode())
}

func (s *Server) toOpenResult(rec FileRecord, loopBase string) OpenFileResult {
	s.mu.Lock()
	lanOn := s.lanSharedIDs[rec.ID]
	lanPort := s.lanPort
	s.mu.Unlock()

	res := OpenFileResult{
		ID:         rec.ID,
		Name:       rec.Name,
		Kind:       rec.Kind,
		Path:       rec.Path,
		WorkDir:    rec.WorkDir,
		Version:    rec.Version,
		ViewURL:    loopBase + s.viewPathForRecord(rec, false),
		LANEnabled: lanOn,
	}
	if lanOn && lanPort > 0 {
		ip := lanhub.PrimaryLANIPv4()
		res.LANURL = fmt.Sprintf("http://%s:%d%s", ip, lanPort, s.viewPathForRecord(rec, true))
	}
	return res
}

func (s *Server) OpenFile(req OpenFileRequest) (OpenFileResult, error) {
	loopBase, err := s.ensureLoopbackListener()
	if err != nil {
		return OpenFileResult{}, err
	}
	author := strings.TrimSpace(req.Author)
	if author == "" {
		author = "Agent Lite"
	}

	var (
		rec FileRecord
		ok  bool
	)
	if fid := strings.TrimSpace(req.FileID); fid != "" {
		rec, ok = s.store.ResolveFileRef(fid)
		if !ok {
			return OpenFileResult{}, fmt.Errorf("strict-office file %q not found", fid)
		}
	} else if req.Create {
		kind := Kind(strings.ToLower(strings.TrimSpace(string(req.Kind))))
		if kind == "" && strings.TrimSpace(req.Path) != "" {
			if k, kOK := KindFromExt(req.Path); kOK {
				kind = k
			}
		}
		if kind == "" {
			kind = KindDocs
		}
		extMap := map[Kind]string{KindDocs: ".docx", KindPDF: ".pdf", KindSlides: ".pptx", KindSheets: ".xlsx"}
		ext, valid := extMap[kind]
		if !valid {
			return OpenFileResult{}, fmt.Errorf("unsupported strict-office kind %q (use docs|sheets|slides|pdf)", kind)
		}
		title := strings.TrimSpace(req.Title)
		if title == "" && strings.TrimSpace(req.Path) != "" {
			title = strings.TrimSuffix(filepath.Base(req.Path), filepath.Ext(req.Path))
		}
		if title == "" {
			title = "新建文档"
		}
		targetPath := strings.TrimSpace(req.Path)
		workDir := strings.TrimSpace(req.WorkDir)
		if targetPath == "" && workDir != "" {
			fname := sanitizeFileName(title)
			if !strings.HasSuffix(strings.ToLower(fname), ext) {
				fname += ext
			}
			targetPath = filepath.Join(workDir, fname)
		}
		if targetPath != "" {
			absPath, aErr := filepath.Abs(targetPath)
			if aErr != nil {
				return OpenFileResult{}, aErr
			}
			if !strings.HasSuffix(strings.ToLower(absPath), ext) {
				absPath += ext
			}
			if workDir == "" {
				workDir = filepath.Dir(absPath)
			}
			var data []byte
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
				return OpenFileResult{}, err
			}
			if mkErr := os.MkdirAll(filepath.Dir(absPath), 0o755); mkErr != nil {
				return OpenFileResult{}, mkErr
			}
			if wErr := os.WriteFile(absPath, data, 0o644); wErr != nil {
				return OpenFileResult{}, wErr
			}
			rec, err = s.store.MountLocalPath(absPath, workDir, req.SessionID, author)
			if err != nil {
				return OpenFileResult{}, err
			}
		} else {
			rec, err = s.store.CreateNew(kind, title, author)
			if err != nil {
				return OpenFileResult{}, err
			}
		}
	} else {
		p := strings.TrimSpace(req.Path)
		if p == "" {
			return OpenFileResult{}, errors.New("path or file_id is required")
		}
		if existing, found := s.store.ResolveFileRef(p); found {
			rec = existing
			s.store.CheckDiskChange(rec.ID, author)
			if fresh, fOK := s.store.Get(rec.ID); fOK {
				rec = fresh
			}
		} else {
			absPath, aErr := filepath.Abs(p)
			if aErr != nil {
				return OpenFileResult{}, aErr
			}
			wd := strings.TrimSpace(req.WorkDir)
			if wd == "" {
				wd = filepath.Dir(absPath)
			}
			rec, err = s.store.MountLocalPath(absPath, wd, req.SessionID, author)
			if err != nil {
				return OpenFileResult{}, err
			}
		}
	}

	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		s.mu.Lock()
		s.docSessions[rec.ID] = sid
		s.mu.Unlock()
	}
	return s.toOpenResult(rec, loopBase), nil
}

func (s *Server) ListFiles() []OpenFileResult {
	loopBase, err := s.ensureLoopbackListener()
	if err != nil {
		return nil
	}
	records := s.store.List()
	out := make([]OpenFileResult, 0, len(records))
	for _, r := range records {
		out = append(out, s.toOpenResult(r, loopBase))
	}
	return out
}

func (s *Server) GetFile(ref string) (OpenFileResult, bool) {
	rec, ok := s.store.ResolveFileRef(ref)
	if !ok {
		return OpenFileResult{}, false
	}
	loopBase, err := s.ensureLoopbackListener()
	if err != nil {
		return OpenFileResult{}, false
	}
	return s.toOpenResult(rec, loopBase), true
}

func (s *Server) SetLANShare(ref string, enabled bool) (LANShareInfo, error) {
	rec, ok := s.store.ResolveFileRef(ref)
	if !ok {
		return LANShareInfo{}, fmt.Errorf("strict-office file %q not found", ref)
	}
	if !enabled {
		s.mu.Lock()
		delete(s.lanSharedIDs, rec.ID)
		s.mu.Unlock()
		return LANShareInfo{FileID: rec.ID, Enabled: false}, nil
	}
	lanBase, ip, port := s.ensureLANListener()
	if lanBase == "" {
		return LANShareInfo{}, errors.New("failed to start LAN listener")
	}
	s.mu.Lock()
	s.lanSharedIDs[rec.ID] = true
	s.mu.Unlock()
	return LANShareInfo{
		FileID:  rec.ID,
		Enabled: true,
		URL:     lanBase + s.viewPathForRecord(rec, true),
		LANIP:   ip,
		Port:    port,
	}, nil
}

func (s *Server) GetLANShare(ref string) (LANShareInfo, bool) {
	rec, ok := s.store.ResolveFileRef(ref)
	if !ok {
		return LANShareInfo{}, false
	}
	s.mu.Lock()
	on := s.lanSharedIDs[rec.ID]
	port := s.lanPort
	s.mu.Unlock()
	if !on || port <= 0 {
		return LANShareInfo{FileID: rec.ID, Enabled: false}, true
	}
	ip := lanhub.PrimaryLANIPv4()
	return LANShareInfo{
		FileID:  rec.ID,
		Enabled: true,
		URL:     fmt.Sprintf("http://%s:%d%s", ip, port, s.viewPathForRecord(rec, true)),
		LANIP:   ip,
		Port:    port,
	}, true
}

// AgentAnnotateDocx appends native Word contextual paper balloon comments (`word/comments.xml`)
// into a .docx document without altering untouched OOXML bytes, saves a new version, and
// notifies all connected WebViews & LAN collaborators.
func (s *Server) AgentAnnotateDocx(ref string, annotations []DocxAnnotationInput) (FileRecord, []string, error) {
	rec, ok := s.store.ResolveFileRef(ref)
	if !ok {
		return FileRecord{}, nil, fmt.Errorf("strict-office file %q not found", ref)
	}
	if rec.Kind != KindDocs {
		return FileRecord{}, nil, fmt.Errorf("annotate_docx only applies to .docx files (got %s)", rec.Kind)
	}
	raw, _, err := s.store.ReadBytes(rec.ID)
	if err != nil {
		return FileRecord{}, nil, err
	}
	for i := range annotations {
		if strings.TrimSpace(annotations[i].Author) == "" {
			annotations[i].Author = "Agent Lite"
		}
	}
	updatedBytes, addedIDs, err := AppendDocxNativeComments(raw, annotations)
	if err != nil {
		return FileRecord{}, nil, err
	}
	updatedRec, err := s.store.SaveBytes(rec.ID, updatedBytes, "✦ Agent")
	if err != nil {
		return FileRecord{}, nil, err
	}
	return updatedRec, addedIDs, nil
}

// AgentReplyComment posts an agent closed-loop reply into a LAN comment thread,
// automatically marking `doc_updated` if the document version changed and clearing `ai_status="running"`.
func (s *Server) AgentReplyComment(ref string, commentID string, body string, replyToID string, resolve bool) (Comment, error) {
	rec, ok := s.store.ResolveFileRef(ref)
	if !ok {
		return Comment{}, fmt.Errorf("strict-office file %q not found", ref)
	}
	if updatedRec, changed := s.store.CheckDiskChange(rec.ID, "✦ Agent"); changed {
		rec = updatedRec
	}
	docUpdated := strings.Contains(rec.UpdatedBy, "Agent")
	_, thread, err := s.store.AddCommentReply(rec.ID, commentID, "Agent", "agent", body, docUpdated, rec.Version, ReplyTarget{
		ReplyToID: strings.TrimSpace(replyToID),
	})
	if err != nil {
		return Comment{}, err
	}
	if updated, ok := s.store.UpdateCommentAIState(rec.ID, commentID, "done", "", nil, ""); ok {
		thread = updated
	}
	if resolve {
		if resolvedThread, rErr := s.store.SetCommentResolved(rec.ID, commentID, true, "Agent"); rErr == nil {
			thread = resolvedThread
		}
	}
	return thread, nil
}

func (s *Server) Close() error {
	s.mu.Lock()
	watchStop := s.watchStop
	s.watchStop = nil
	loopSrv := s.loopSrv
	s.loopSrv = nil
	s.loopLn = nil
	lanSrv := s.lanSrv
	s.lanSrv = nil
	s.lanLn = nil
	hub := s.hub
	s.mu.Unlock()

	if watchStop != nil {
		close(watchStop)
	}
	if loopSrv != nil {
		_ = loopSrv.Close()
	}
	if lanSrv != nil {
		_ = lanSrv.Close()
	}
	if hub != nil {
		hub.Close()
	}
	return nil
}
