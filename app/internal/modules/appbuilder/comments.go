package appbuilder

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CommentAuthor identifies a human collaborator or the AI Agent in a comment thread.
type CommentAuthor struct {
	Kind string `json:"kind"` // "person" | "agent"
	Name string `json:"name"`
}

// CommentReplyRef records the specific message inside a thread being replied to.
type CommentReplyRef struct {
	ID      string `json:"id,omitempty"`
	Author  string `json:"author"`
	Excerpt string `json:"excerpt,omitempty"`
}

// CommentAgentState tracks whether an @Agent mention is awaiting a reply.
type CommentAgentState struct {
	Status string `json:"status,omitempty"` // "delivered" | "replied"
}

// CommentMessage is a single root or reply message inside an anchored CommentThread.
// Its JSON shape matches Artifacts Studio so `LoComments.fromStudio` renders it directly.
type CommentMessage struct {
	ID         string           `json:"id"`
	Author     CommentAuthor    `json:"author"`
	Text       string           `json:"text"`
	At         string           `json:"at"`
	ReplyTo    *CommentReplyRef `json:"replyTo,omitempty"`
	Annotation map[string]any   `json:"annotation,omitempty"`
}

// CommentThread is an anchored review thread pinned to a DOM component, nested sub-app
// element, red-pen crop region, or the overall micro-application.
type CommentThread struct {
	ID         string             `json:"id"`
	N          int                `json:"n"`
	RevisionID string             `json:"revision_id,omitempty"`
	Anchor     string             `json:"anchor"`
	Label      string             `json:"label"`
	Detail     string             `json:"detail,omitempty"`
	Location   map[string]any     `json:"location,omitempty"`
	Status     string             `json:"status"` // "open" | "resolved"
	Agent      *CommentAgentState `json:"agent,omitempty"`
	ResolvedBy *CommentAuthor     `json:"resolvedBy,omitempty"`
	Messages   []CommentMessage   `json:"messages"`
}

// CommentCreateInput is the payload accepted when creating a new anchored comment thread.
type CommentCreateInput struct {
	Anchor     string         `json:"anchor"`
	Label      string         `json:"label"`
	Detail     string         `json:"detail,omitempty"`
	Location   map[string]any `json:"location,omitempty"`
	Text       string         `json:"text"`
	Annotation map[string]any `json:"annotation,omitempty"`
}

type builderCommentsDisk struct {
	NextN   int             `json:"nextN"`
	Threads []CommentThread `json:"threads"`
}

type builderCommentStore struct {
	mu       sync.Mutex
	filePath string
	assetDir string
}

func newBuilderCommentStore(dataDir, artifactID string) *builderCommentStore {
	safeID := NormalizeSlug(artifactID, "app")
	baseDir := filepath.Join(dataDir, "comments")
	assetDir := filepath.Join(baseDir, safeID+"_assets")
	_ = os.MkdirAll(assetDir, 0o700)
	return &builderCommentStore{
		filePath: filepath.Join(baseDir, safeID+".json"),
		assetDir: assetDir,
	}
}

func normalizeBuilderAuthor(a CommentAuthor) CommentAuthor {
	name := strings.TrimSpace(a.Name)
	if a.Kind == "agent" {
		if name == "" {
			name = "Agent"
		}
		return CommentAuthor{Kind: "agent", Name: name}
	}
	if name == "" {
		name = "本机主办"
	}
	return CommentAuthor{Kind: "person", Name: name}
}

func (cs *builderCommentStore) loadUnlocked() builderCommentsDisk {
	raw, err := os.ReadFile(cs.filePath)
	if err != nil {
		return builderCommentsDisk{NextN: 1, Threads: []CommentThread{}}
	}
	var disk builderCommentsDisk
	if json.Unmarshal(raw, &disk) == nil && disk.Threads != nil {
		if disk.NextN <= 0 {
			disk.NextN = len(disk.Threads) + 1
		}
		return disk
	}
	return builderCommentsDisk{NextN: 1, Threads: []CommentThread{}}
}

func (cs *builderCommentStore) saveUnlocked(disk builderCommentsDisk) error {
	if err := os.MkdirAll(filepath.Dir(cs.filePath), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	tmp := cs.filePath + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cs.filePath)
}

func (cs *builderCommentStore) assetFilePath(threadID, msgID, fileName string) (string, error) {
	cleanFile := filepath.Base(strings.TrimSpace(fileName))
	if cleanFile == "" || cleanFile == "." || cleanFile == "/" {
		return "", errors.New("invalid asset filename")
	}
	safePrefix := NormalizeSlug(threadID, "t") + "_" + NormalizeSlug(msgID, "m") + "_"
	return filepath.Join(cs.assetDir, safePrefix+cleanFile), nil
}

// extractAndSaveAnnotationPNG strips inline base64 data URLs out of `annotation.picture.png`,
// writes the decoded PNG to disk, and returns the saved file path (for @Agent vision input).
func (cs *builderCommentStore) extractAndSaveAnnotationPNG(threadID, msgID string, ann map[string]any) (map[string]any, string) {
	if len(ann) == 0 {
		return nil, ""
	}
	cloned := make(map[string]any, len(ann))
	for k, v := range ann {
		cloned[k] = v
	}
	picRaw, ok := cloned["picture"].(map[string]any)
	if !ok {
		return cloned, ""
	}
	pic := make(map[string]any, len(picRaw))
	for k, v := range picRaw {
		pic[k] = v
	}
	dataURL, _ := pic["png"].(string)
	dataURL = strings.TrimSpace(dataURL)
	if dataURL == "" {
		cloned["picture"] = pic
		return cloned, ""
	}
	const prefix = "data:image/png;base64,"
	b64 := dataURL
	if idx := strings.Index(dataURL, ";base64,"); idx >= 0 {
		b64 = dataURL[idx+len(";base64,"):]
	} else {
		b64 = strings.TrimPrefix(dataURL, prefix)
	}
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(decoded) == 0 || len(decoded) > MaxAppBlobBytes {
		delete(pic, "png")
		cloned["picture"] = pic
		return cloned, ""
	}
	dstPath, err := cs.assetFilePath(threadID, msgID, "marked.png")
	if err != nil {
		return cloned, ""
	}
	if err := os.WriteFile(dstPath, decoded, 0o600); err != nil {
		return cloned, ""
	}
	delete(pic, "png")
	pic["file"] = "marked.png"
	pic["thumb"] = "marked.png"
	cloned["picture"] = pic
	return cloned, dstPath
}

func (cs *builderCommentStore) latestThreadImagePathUnlocked(t CommentThread) string {
	for i := len(t.Messages) - 1; i >= 0; i-- {
		m := t.Messages[i]
		pic, ok := m.Annotation["picture"].(map[string]any)
		if !ok {
			continue
		}
		fn, _ := pic["file"].(string)
		if fn == "" {
			continue
		}
		if p, err := cs.assetFilePath(t.ID, m.ID, fn); err == nil {
			if st, serr := os.Stat(p); serr == nil && st.Size() > 0 {
				return p
			}
		}
	}
	return ""
}

func (cs *builderCommentStore) list(includeResolved bool) []CommentThread {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	disk := cs.loadUnlocked()
	out := make([]CommentThread, 0, len(disk.Threads))
	for _, t := range disk.Threads {
		if t.Status != "resolved" {
			t.Status = "open"
		}
		if !includeResolved && t.Status == "resolved" {
			continue
		}
		if t.Location == nil {
			t.Location = map[string]any{}
		}
		out = append(out, t)
	}
	return out
}

func (cs *builderCommentStore) create(revID string, in CommentCreateInput, author CommentAuthor, markAgentDelivered bool) (CommentThread, string, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return CommentThread{}, "", errors.New("comment text is required")
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()

	disk := cs.loadUnlocked()
	if disk.NextN <= 0 {
		disk.NextN = len(disk.Threads) + 1
	}
	tid := "th_" + randomToken(8)
	mid := "msg_" + randomToken(8)
	normAuthor := normalizeBuilderAuthor(author)
	ann, savedPNG := cs.extractAndSaveAnnotationPNG(tid, mid, in.Annotation)

	anchor := strings.TrimSpace(in.Anchor)
	label := strings.TrimSpace(in.Label)
	if anchor == "" {
		anchor = "app:global"
	}
	if label == "" {
		if anchor == "app:global" {
			label = "微应用全局"
		} else {
			label = anchor
		}
	}
	loc := in.Location
	if loc == nil {
		loc = map[string]any{}
	}
	var agentState *CommentAgentState
	if markAgentDelivered {
		agentState = &CommentAgentState{Status: "delivered"}
	}

	thread := CommentThread{
		ID:         tid,
		N:          disk.NextN,
		RevisionID: revID,
		Anchor:     anchor,
		Label:      label,
		Detail:     strings.TrimSpace(in.Detail),
		Location:   loc,
		Status:     "open",
		Agent:      agentState,
		Messages: []CommentMessage{{
			ID:         mid,
			Author:     normAuthor,
			Text:       text,
			At:         time.Now().UTC().Format(time.RFC3339),
			Annotation: ann,
		}},
	}
	disk.NextN++
	disk.Threads = append(disk.Threads, thread)
	if err := cs.saveUnlocked(disk); err != nil {
		return CommentThread{}, "", err
	}
	return thread, savedPNG, nil
}

func (cs *builderCommentStore) reply(threadID, text string, author CommentAuthor, replyTo *CommentReplyRef, resolve *bool, markAgentDelivered bool) (CommentThread, string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return CommentThread{}, "", errors.New("reply text is required")
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()

	disk := cs.loadUnlocked()
	idx := -1
	tid := strings.TrimSpace(threadID)
	if tid != "" {
		for i := range disk.Threads {
			if disk.Threads[i].ID == tid {
				idx = i
				break
			}
		}
	} else {
		// Legacy fallback when thread_id is omitted: target latest open thread, or latest thread
		for i := len(disk.Threads) - 1; i >= 0; i-- {
			if disk.Threads[i].Status != "resolved" {
				idx = i
				break
			}
		}
		if idx < 0 && len(disk.Threads) > 0 {
			idx = len(disk.Threads) - 1
		}
	}
	if idx < 0 {
		return CommentThread{}, "", errors.New("comment thread not found")
	}

	normAuthor := normalizeBuilderAuthor(author)
	msg := CommentMessage{
		ID:      "msg_" + randomToken(8),
		Author:  normAuthor,
		Text:    text,
		At:      time.Now().UTC().Format(time.RFC3339),
		ReplyTo: replyTo,
	}
	t := &disk.Threads[idx]
	t.Messages = append(t.Messages, msg)
	if normAuthor.Kind == "agent" {
		t.Agent = &CommentAgentState{Status: "replied"}
	} else if markAgentDelivered {
		t.Agent = &CommentAgentState{Status: "delivered"}
		if t.Status == "resolved" {
			t.Status = "open"
			t.ResolvedBy = nil
		}
	}
	if resolve != nil {
		if *resolve {
			t.Status = "resolved"
			t.ResolvedBy = &normAuthor
		} else {
			t.Status = "open"
			t.ResolvedBy = nil
		}
	}
	imgPath := cs.latestThreadImagePathUnlocked(*t)
	out := *t
	if err := cs.saveUnlocked(disk); err != nil {
		return CommentThread{}, "", err
	}
	return out, imgPath, nil
}

func (cs *builderCommentStore) setResolved(threadID string, resolved bool, author CommentAuthor) (CommentThread, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	disk := cs.loadUnlocked()
	for i := range disk.Threads {
		if disk.Threads[i].ID == strings.TrimSpace(threadID) {
			normAuthor := normalizeBuilderAuthor(author)
			if resolved {
				disk.Threads[i].Status = "resolved"
				disk.Threads[i].ResolvedBy = &normAuthor
			} else {
				disk.Threads[i].Status = "open"
				disk.Threads[i].ResolvedBy = nil
			}
			out := disk.Threads[i]
			if err := cs.saveUnlocked(disk); err != nil {
				return CommentThread{}, err
			}
			return out, nil
		}
	}
	return CommentThread{}, errors.New("comment thread not found")
}

func (cs *builderCommentStore) remove(threadID, messageID string) ([]CommentThread, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	disk := cs.loadUnlocked()
	tid := strings.TrimSpace(threadID)
	mid := strings.TrimSpace(messageID)
	next := make([]CommentThread, 0, len(disk.Threads))
	for _, t := range disk.Threads {
		if t.ID != tid {
			next = append(next, t)
			continue
		}
		if mid == "" || (len(t.Messages) > 0 && t.Messages[0].ID == mid) {
			continue
		}
		keptMsgs := make([]CommentMessage, 0, len(t.Messages))
		for _, m := range t.Messages {
			if m.ID != mid {
				keptMsgs = append(keptMsgs, m)
			}
		}
		if len(keptMsgs) > 0 {
			t.Messages = keptMsgs
			next = append(next, t)
		}
	}
	disk.Threads = next
	if err := cs.saveUnlocked(disk); err != nil {
		return nil, err
	}
	return next, nil
}

func (cs *builderCommentStore) readAsset(threadID, messageID, fileName string) ([]byte, string, error) {
	p, err := cs.assetFilePath(threadID, messageID, fileName)
	if err != nil {
		return nil, "", err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, "", err
	}
	return raw, "image/png", nil
}

func flattenThreadsToLegacyComments(artifactID string, threads []CommentThread) []AppComment {
	out := make([]AppComment, 0, len(threads))
	for _, t := range threads {
		for _, m := range t.Messages {
			created := m.At
			if ts, err := time.Parse(time.RFC3339, m.At); err == nil {
				created = ts.Local().Format("01-02 15:04:05")
			}
			txt := m.Text
			if t.Label != "" && t.Anchor != "" && t.Anchor != "app:global" && len(t.Messages) > 0 && t.Messages[0].ID == m.ID {
				txt = fmt.Sprintf("[%s] %s", t.Label, m.Text)
			}
			out = append(out, AppComment{
				ID:         m.ID,
				ThreadID:   t.ID,
				Anchor:     t.Anchor,
				Label:      t.Label,
				Status:     t.Status,
				ArtifactID: artifactID,
				RevisionID: t.RevisionID,
				Author:     m.Author.Name,
				AuthorKind: m.Author.Kind,
				Text:       txt,
				CreatedAt:  created,
			})
		}
	}
	return out
}

func (m *mountedApp) subscribeComments(fn func([]CommentThread)) func() {
	m.commentSubMu.Lock()
	if m.commentSubs == nil {
		m.commentSubs = map[int]func([]CommentThread){}
	}
	m.nextCommentSubID++
	id := m.nextCommentSubID
	m.commentSubs[id] = fn
	m.commentSubMu.Unlock()
	return func() {
		m.commentSubMu.Lock()
		delete(m.commentSubs, id)
		m.commentSubMu.Unlock()
	}
}

func (m *mountedApp) broadcastComments() {
	if m == nil || m.commentStore == nil {
		return
	}
	threads := m.commentStore.list(true)
	m.commentSubMu.Lock()
	subs := make([]func([]CommentThread), 0, len(m.commentSubs))
	for _, fn := range m.commentSubs {
		subs = append(subs, fn)
	}
	m.commentSubMu.Unlock()
	for _, fn := range subs {
		fn(threads)
	}
}

func formatBuilderWakePrompt(m *mountedApp, bundle SourceBundle, revID, dsID string, thread CommentThread, actorName string, hasImage bool) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[Artifacts Builder 锚定批注 #%d @%s · %s (artifact_id=%s, revision_id=%s, data_space_id=%s, thread_id=%s)]\n",
		thread.N, actorName, bundle.Title, m.artifactID, revID, dsID, thread.ID)
	if thread.Label != "" || (thread.Anchor != "" && thread.Anchor != "app:global") {
		fmt.Fprintf(&sb, "- 锚定目标: %s", firstNonEmpty(thread.Label, thread.Anchor))
		if thread.Anchor != "" && thread.Anchor != thread.Label && thread.Anchor != "app:global" {
			fmt.Fprintf(&sb, " (`%s`)", thread.Anchor)
		}
		sb.WriteByte('\n')
	}
	embTargetID := ""
	if len(thread.Location) > 0 {
		if embID, _ := thread.Location["embedArtifactId"].(string); strings.TrimSpace(embID) != "" {
			embTargetID = strings.TrimSpace(embID)
			embTitle, _ := thread.Location["embedTitle"].(string)
			if embTitle != "" {
				fmt.Fprintf(&sb, "- 所属嵌套子应用: %s (`artifact_id=%s`)\n", embTitle, embTargetID)
			} else {
				fmt.Fprintf(&sb, "- 所属嵌套子应用: `artifact_id=%s`\n", embTargetID)
			}
		}
		if sel, _ := thread.Location["selector"].(string); strings.TrimSpace(sel) != "" {
			fmt.Fprintf(&sb, "- DOM 选择器: `%s`\n", strings.TrimSpace(sel))
		}
		if snip, _ := thread.Location["htmlSnippet"].(string); strings.TrimSpace(snip) != "" {
			cleanSnip := strings.Join(strings.Fields(snip), " ")
			if len(cleanSnip) > 260 {
				cleanSnip = cleanSnip[:260] + "..."
			}
			fmt.Fprintf(&sb, "- 组件 DOM 片段: `%s`\n", cleanSnip)
		}
	}
	if strings.TrimSpace(thread.Detail) != "" {
		fmt.Fprintf(&sb, "- 选中文本/上下文: %q\n", strings.TrimSpace(thread.Detail))
	}
	if hasImage {
		sb.WriteString("- 附带红笔圈画标注截图（已作为图片附件传入）。\n")
	}
	sb.WriteString("\n批注对话记录:\n")
	for _, msg := range thread.Messages {
		roleTag := msg.Author.Name
		if msg.Author.Kind == "agent" {
			roleTag = "✦ " + firstNonEmpty(msg.Author.Name, "Agent")
		}
		fmt.Fprintf(&sb, "  [%s]: %s\n", roleTag, msg.Text)
	}
	if embTargetID != "" && embTargetID != m.artifactID {
		fmt.Fprintf(&sb, "\n处理指引: 该批注锚定在嵌套子应用 (`artifact_id=%q`) 的组件上。若需修改该子应用界面或配色/逻辑，请对子应用调用 `artifact_builder` (`action: \"update\"`, `artifact_id: %q`) 更新源码（若需改父应用则更新 `%s`）；完成后请对父应用调用 `artifact_builder` (`action: \"comments_reply\"`, `artifact_id: %q`, `thread_id: %q`, `text: \"...\"`, `resolve: true`) 在原批注线程内回复处理结果。",
			embTargetID, embTargetID, m.artifactID, m.artifactID, thread.ID)
	} else {
		fmt.Fprintf(&sb, "\n处理指引: 若需修改微应用界面或逻辑，请调用 `artifact_builder` (`action: \"update\"`, `artifact_id: %q`) 更新源码（现有 SQLite DataSpace 数据会自动保留）；完成后请调用 `artifact_builder` (`action: \"comments_reply\"`, `artifact_id: %q`, `thread_id: %q`, `text: \"...\"`, `resolve: true`) 在该批注线程内回复处理结果。",
			m.artifactID, m.artifactID, thread.ID)
	}
	return sb.String()
}

// AppReloadEvent notifies connected Viewer Shells over SSE whenever an app (or nested child app) compiles a new revision.
type AppReloadEvent struct {
	ArtifactID     string `json:"artifact_id"`
	RevisionID     string `json:"revision_id"`
	RevisionNumber int    `json:"revision_number"`
}

func (s *Server) subscribeReload(fn func(AppReloadEvent)) func() {
	s.mu.Lock()
	if s.reloadSubs == nil {
		s.reloadSubs = map[uint64]func(AppReloadEvent){}
	}
	s.reloadNextID++
	id := s.reloadNextID
	s.reloadSubs[id] = fn
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.reloadSubs, id)
		s.mu.Unlock()
	}
}

func (s *Server) broadcastReload(ev AppReloadEvent) {
	s.mu.Lock()
	subs := make([]func(AppReloadEvent), 0, len(s.reloadSubs))
	for _, fn := range s.reloadSubs {
		subs = append(subs, fn)
	}
	s.mu.Unlock()
	for _, fn := range subs {
		fn(ev)
	}
}

func (s *Server) resolveMountedAppForThread(primary *mountedApp, threadID string) *mountedApp {
	tid := strings.TrimSpace(threadID)
	if tid == "" || primary == nil {
		return primary
	}
	for _, t := range primary.commentStore.list(true) {
		if t.ID == tid {
			return primary
		}
	}
	s.mu.Lock()
	candidates := make([]*mountedApp, 0, len(s.appsByID))
	for _, app := range s.appsByID {
		if app != primary && app != nil && app.commentStore != nil {
			candidates = append(candidates, app)
		}
	}
	s.mu.Unlock()
	for _, app := range candidates {
		for _, t := range app.commentStore.list(true) {
			if t.ID == tid {
				return app
			}
		}
	}
	return primary
}

// CommentThreads returns anchored review threads for artifactID.
func (s *Server) CommentThreads(artifactID string, includeResolved bool) ([]CommentThread, error) {
	m, err := s.ensureMounted(context.Background(), artifactID)
	if err != nil {
		return nil, err
	}
	return m.commentStore.list(includeResolved), nil
}

// Comments returns flat review comments derived from anchored threads for backward compatibility.
func (s *Server) Comments(artifactID string) ([]AppComment, error) {
	m, err := s.ensureMounted(context.Background(), artifactID)
	if err != nil {
		return nil, err
	}
	threads := m.commentStore.list(true)
	return flattenThreadsToLegacyComments(m.artifactID, threads), nil
}

// ReplyCommentThread appends an Agent or host reply to a specific anchored thread (or latest open thread if threadID is empty),
// optionally marks the thread resolved/reopened, and broadcasts a live SSE update to connected viewers.
func (s *Server) ReplyCommentThread(artifactID, threadID, author, text string, resolve *bool) (CommentThread, error) {
	m, err := s.ensureMounted(context.Background(), artifactID)
	if err != nil {
		return CommentThread{}, err
	}
	m = s.resolveMountedAppForThread(m, threadID)
	a := CommentAuthor{Kind: "agent", Name: firstNonEmpty(author, "Agent")}
	if strings.TrimSpace(threadID) == "" && len(m.commentStore.list(true)) == 0 {
		m.mu.Lock()
		revID := m.revID
		m.mu.Unlock()
		th, _, cerr := m.commentStore.create(revID, CommentCreateInput{
			Anchor: "app:global",
			Label:  "Agent 说明",
			Text:   text,
		}, a, false)
		if cerr != nil {
			return CommentThread{}, cerr
		}
		if resolve != nil && *resolve {
			th, _ = m.commentStore.setResolved(th.ID, true, a)
		}
		m.broadcastComments()
		return th, nil
	}
	th, _, err := m.commentStore.reply(threadID, text, a, nil, resolve, false)
	if err != nil {
		return CommentThread{}, err
	}
	m.broadcastComments()
	return th, nil
}

// SetCommentThreadResolved resolves or reopens threadID and broadcasts live SSE update.
func (s *Server) SetCommentThreadResolved(artifactID, threadID string, resolved bool, author string) (CommentThread, error) {
	m, err := s.ensureMounted(context.Background(), artifactID)
	if err != nil {
		return CommentThread{}, err
	}
	m = s.resolveMountedAppForThread(m, threadID)
	th, err := m.commentStore.setResolved(threadID, resolved, CommentAuthor{
		Kind: "agent",
		Name: firstNonEmpty(author, "Agent"),
	})
	if err != nil {
		return CommentThread{}, err
	}
	m.broadcastComments()
	return th, nil
}

// ReplyComment preserves the legacy single-comment return signature while writing into the unified thread store.
func (s *Server) ReplyComment(artifactID, author, text string) (AppComment, error) {
	th, err := s.ReplyCommentThread(artifactID, "", author, text, nil)
	if err != nil {
		return AppComment{}, err
	}
	last := th.Messages[len(th.Messages)-1]
	return AppComment{
		ID:         last.ID,
		ThreadID:   th.ID,
		Anchor:     th.Anchor,
		Label:      th.Label,
		Status:     th.Status,
		ArtifactID: artifactID,
		RevisionID: th.RevisionID,
		Author:     last.Author.Name,
		AuthorKind: last.Author.Kind,
		Text:       last.Text,
		CreatedAt:  strconv.FormatInt(time.Now().Unix(), 10),
	}, nil
}
