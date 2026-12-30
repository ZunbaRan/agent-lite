package shell

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/sandbox"
	"agentlite/internal/theme"
	"agentlite/internal/worktree"
)

func (s *Shell) wbMarkdownOpts() *markdown.Options {
	opts := s.markdownOptsWithCodeBg(theme.CodeBlockBg)
	opts.ShareSelection = true
	return opts
}

func (s *Shell) imMarkdownOpts() *markdown.Options {
	return s.markdownOptsWithCodeBg(theme.CodeBlockBg)
}

func (s *Shell) markdownOptsWithCodeBg(codeBlockBg style.Color) *markdown.Options {
	opts := &markdown.Options{
		Theme: &markdown.Theme{
			FontSize:            13,  // Alma 3-tier type: 13 body
			CodeFont:            mono,
			LineHeight:          1.6, // prose line-height
			Text:                theme.Ink,
			Muted:               theme.Ink3,
			Link:                theme.Blue,
			LinkWeight:          500,
			StrongWeight:        600,
			Code:                theme.Ink,
			CodeBackground:      theme.InlineCodeBg,
			CodeBlockBackground: codeBlockBg,
			CodeBlockBorder:     theme.CodeBlockEdge,
			CodeBlockRadius:     10,
			InlineCodeSize:      0.89,
			BlockSpacing:        0.72,
			ItemSpacing:         0.35,
			Rule:                theme.Line,
			TableBorder:         theme.CodeBlockEdge,
			TableHeader:         theme.SurfaceLow,
			Mark:                highlighterMarkColor(),
		},
	}
	s.configureMarkdownMedia(opts)
	s.configureMarkdownMath(opts)
	s.configureMarkdownMermaid(opts)
	return opts
}

type wbDiffLine struct {
	ln   int
	kind string // "ctx" | "add" | "del" | "gap"
	text string
}

type wbDiffFile struct {
	path      string
	add       int
	del       int
	open      bool
	lines     []wbDiffLine
	selection int // first selected new-side line, zero when unset
}

// ---------------------------------------------------------------------------
// File-local per-*Shell workbench UI extension state (merge-safe: never edits
// consoleState in console.go).
// ---------------------------------------------------------------------------

type wbContextChip struct {
	kind  string // "file" | "project" | "skill"
	id    string
	label string // "@README.md", "@Nova", "$weekly-report"
	value string
}

type wbReviewNote struct {
	id        int
	file      string
	text      string
	createdAt time.Time
}

type wbLogEntry struct {
	at   time.Time
	kind string // "info" | "turn" | "diff" | "sync" | "rewind" | "fork" | "script" | "review"
	text string
}

// truncateRunes safely truncates s to at most maxRunes UTF-8 runes without
// ever splitting a multi-byte character (such as Chinese CJK text).
func truncateRunes(s string, maxRunes int, suffix string) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i] + suffix
		}
		n++
	}
	return s
}

type wbExtState struct {
	// 1. Turn Minimap & focus / real scroll tracking (with zero-frame rebuild immunity)
	focusedTurnIdx    int // 1-based user turn index; 0 means latest
	focusedTurnSig    *ui.Signal[int]
	activeTurnSig     *ui.Signal[int]
	minimapHoverSig   *ui.Signal[bool]
	minimapHoverTimer *time.Timer
	minimapHoverGen   uint64
	turnEls           map[int]ui.Element
	pendingScrollTurn int // >0 requests ScrollView.ScrollTo for that turn
	scrollSessID      string
	scrollState       *ui.ScrollState
	scroller          *wbSmoothScroller
	lastMsgCount      int
	lastScrollMaxY    float32
	savedScrollY      float32
	lastObservedY     float32
	lastMainW         float32
	lastRightW        float32
	restoringScroll   bool
	stickToBottom     bool
	forceScroll       bool
	wbWantFocus       bool
	wbTA              *ui.TextAreaElement
	wbTASess          string
	wbTAGen           uint64

	// 1b. Alma-style reactive worklog & step collapse/expand signals
	wlOpenSigs        map[int]*ui.Signal[bool]
	wlOpenMsgPtrs     map[int]*message
	wlUserToggled     map[int]bool
	wlMountedOpen     map[int]bool
	wlReboundY        map[int]*ui.Signal[float32]
	stepOpenSigs      map[string]*ui.Signal[bool]
	stepMountedOpen   map[string]bool
	enteredUserMsgs   map[int]bool
	enteredFooterMsgs map[int]bool
	lastTurnDoneAt    time.Time

	// 2. 2-Column Model / Mode / Thinking / Speed popover
	modelPopOpen bool
	modelQuery   string
	mode         string // "accept-edits" | "plan" | "supervised"
	speed        string // "standard" | "fast"

	// 3. Context @ chips, picker & / slash popover
	chips           []wbContextChip
	ctxPickerOpen   bool
	ctxPickerTab    string // "all" | "files" | "projects" | "skills"
	ctxAutoOpened   bool
	ctxQuery        string
	slashPopOpen    bool
	slashAutoOpened bool

	// 3b. Last known non-zero context token count per session (prevents mid-turn Stop plunge)
	lastKnownCtxTokens map[string]int

	// 4. Checkpoint / Rewind & Settled state & subtle toast
	settledSet      map[int]bool
	settledVal      map[int]bool
	rewindModalOpen bool
	rewindMsgID     int
	rewindTurnNum   int
	rewindPrompt    string
	noticeText      string
	noticeAt        time.Time

	// 5. Thread Details cached git probe & script modal (zero per-frame exec.Command!)
	gitMu           sync.Mutex
	gitCacheKey     string
	gitRoot         string
	gitBranch       string
	gitCheckedAt    time.Time
	gitProbing      bool
	scriptModalOpen bool
	scriptDraft     string

	// 6. Right panel navigation, Alma Explorer, diff filter & inline review annotations
	rightTabScroll     *ui.ScrollState
	headerMoreOpen     *ui.Signal[bool]
	explorerOpen       bool
	explorerSearchOpen bool
	explorerQuery      string
	explorerShowHidden bool
	explorerCollapsed  map[string]bool
	explorerScanRev    int
	explorerSideBySide bool
	diffSelectedFile   string
	reviewNotes        map[string][]wbReviewNote
	reviewInputFile    string
	reviewDraft        string
	nextNoteID         int

	// 8. Terminal live log buffer
	logs          []wbLogEntry
	logsClearedAt time.Time
}

var (
	wbExtMu  sync.Mutex
	wbExtMap = map[*Shell]*wbExtState{}
)

func wbExt(s *Shell) *wbExtState {
	wbExtMu.Lock()
	defer wbExtMu.Unlock()
	if st, ok := wbExtMap[s]; ok {
		return st
	}
	st := &wbExtState{
		mode:           "accept-edits",
		speed:          "standard",
		ctxPickerTab:   "all",
		scrollState:       ui.NewScrollState(),
		rightTabScroll:    ui.NewScrollState(),
		headerMoreOpen:    ui.NewSignal(false),
		explorerOpen:      true,
		explorerCollapsed: map[string]bool{},
		scroller:          newWbSmoothScroller(),
		stickToBottom:  true,
		wlOpenSigs:        map[int]*ui.Signal[bool]{},
		wlOpenMsgPtrs:     map[int]*message{},
		wlUserToggled:     map[int]bool{},
		wlMountedOpen:     map[int]bool{},
		wlReboundY:        map[int]*ui.Signal[float32]{},
		stepOpenSigs:      map[string]*ui.Signal[bool]{},
		stepMountedOpen:   map[string]bool{},
		enteredUserMsgs:   map[int]bool{},
		enteredFooterMsgs: map[int]bool{},
		turnEls:           map[int]ui.Element{},
		settledSet:     map[int]bool{},
		settledVal:     map[int]bool{},
		reviewNotes:    map[string][]wbReviewNote{},
		logs: []wbLogEntry{
			{at: time.Now(), kind: "ready", text: "pi-go in-process MCP runtime active · workspace synced"},
		},
	}
	wbExtMap[s] = st
	return st
}

func (s *Shell) wbAppendLog(kind, text string) {
	ext := wbExt(s)
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	ext.logs = append(ext.logs, wbLogEntry{at: now, kind: kind, text: text})
	if len(ext.logs) > 200 {
		ext.logs = ext.logs[len(ext.logs)-200:]
	}
}

func (s *Shell) wbNotify(msg string) {
	ext := wbExt(s)
	ext.noticeText = msg
	ext.noticeAt = time.Now()
	s.consoleToast(msg)
}

func (s *Shell) wbNow() time.Time {
	if s.data != nil {
		return s.data.Now()
	}
	return time.Now()
}

// wbEffectiveWorkDir resolves the active working directory for a session:
// 1. Isolated Git Worktree path (rec.WorktreePath)
// 2. Explicit local workspace directory (rec.WorkDir / console_biz.json)
// 3. The session's isolated directory (<workspace>/sessions/<id>/)
// 4. Default memory workspace root (s.mem.Root()) fallback
func (s *Shell) wbEffectiveWorkDir(rec *SessionRecord) string {
	return s.ActiveWorkDir(rec)
}

func (s *Shell) wbGitCandidates(rec *SessionRecord) (cacheKey string, candidates []string) {
	seen := map[string]bool{}
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		candidates = append(candidates, d)
	}
	if rec != nil {
		addDir(s.wbEffectiveWorkDir(rec))
		if s.mem != nil {
			for _, pid := range normalizedMounts(rec) {
				addDir(filepath.Join(s.mem.Root(), "projects", pid))
			}
		}
	}
	if s.mem != nil {
		addDir(s.mem.Root())
	}
	sessID := ""
	if rec != nil {
		sessID = rec.ID
	}
	return sessID + "|" + strings.Join(candidates, ";"), candidates
}

func probeGitRepo(candidates []string) (root, branch string) {
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
		if err != nil {
			continue
		}
		top := strings.TrimSpace(string(out))
		if top == "" {
			continue
		}
		b := ""
		if raw, err := exec.Command("git", "-C", top, "rev-parse", "--abbrev-ref", "HEAD").Output(); err == nil {
			b = strings.TrimSpace(string(raw))
		}
		if b == "" {
			if raw, err := exec.Command("git", "-C", top, "symbolic-ref", "--short", "HEAD").Output(); err == nil {
				b = strings.TrimSpace(string(raw))
			}
		}
		return top, b
	}
	return "", ""
}

func (s *Shell) wbInvalidateGitCache() {
	ext := wbExt(s)
	ext.gitMu.Lock()
	ext.gitCacheKey = ""
	ext.gitCheckedAt = time.Time{}
	ext.gitMu.Unlock()
}

// wbGitInfo returns cached (root, branch) for the active workspace without
// running synchronous exec.Command("git") on the UI main thread.
// For non-git directories both root and branch are empty strings (NEVER fake "main").
func (s *Shell) wbGitInfo(force bool) (root, branch string) {
	ext := wbExt(s)
	rec := s.activeSession()
	key, candidates := s.wbGitCandidates(rec)

	ext.gitMu.Lock()
	fresh := !force && ext.gitCacheKey == key && !ext.gitCheckedAt.IsZero() && time.Since(ext.gitCheckedAt) < 8*time.Second
	if fresh {
		r, b := ext.gitRoot, ext.gitBranch
		ext.gitMu.Unlock()
		return r, b
	}
	// If running with a real UI window and not explicitly forced, probe asynchronously
	// so every UI render frame stays 100% non-blocking.
	if !force && s.panel != nil {
		r, b := "", ""
		if ext.gitCacheKey == key {
			r, b = ext.gitRoot, ext.gitBranch
		}
		if !ext.gitProbing {
			ext.gitProbing = true
			prevRoot, prevBranch := r, b
			cands := append([]string(nil), candidates...)
			go func(probeKey string) {
				pr, pb := probeGitRepo(cands)
				ext.gitMu.Lock()
				ext.gitCacheKey = probeKey
				ext.gitRoot = pr
				ext.gitBranch = pb
				ext.gitCheckedAt = time.Now()
				ext.gitProbing = false
				ext.gitMu.Unlock()
				if pr != prevRoot || pb != prevBranch {
					s.onMain(s.invalidate)
				}
			}(key)
		}
		ext.gitMu.Unlock()
		return r, b
	}
	ext.gitMu.Unlock()

	r, b := probeGitRepo(candidates)
	ext.gitMu.Lock()
	ext.gitCacheKey = key
	ext.gitRoot = r
	ext.gitBranch = b
	ext.gitCheckedAt = time.Now()
	ext.gitMu.Unlock()
	return r, b
}

func (s *Shell) wbGitBranch(force bool) string {
	_, branch := s.wbGitInfo(force)
	return branch
}

// refreshWorkbenchDiff inspects the active workspace's git changes against
// HEAD (the empty tree while HEAD is unborn), plus untracked files rendered as
// added entries, or falls back cleanly to an empty slice when not in a git repo.
func (s *Shell) refreshWorkbenchDiff() {
	s.ensureConsoleState()
	dir := s.wbEffectiveWorkDir(s.activeSession())
	var out []wbDiffFile
	if dir != "" {
		files, omitted, err := wbCollectWorkbenchDiff(dir)
		out = files
		if err != nil {
			s.wbAppendLog("diff", "git diff failed: "+err.Error())
		}
		if omitted > 0 {
			s.wbAppendLog("diff", fmt.Sprintf("%d more untracked files not shown (limit %d)", omitted, wbUntrackedMaxFiles))
		}
	}
	s.console.wbDiffCache = out
	s.console.wbDiffLoadedAt = time.Now()
	ext := wbExt(s)
	if ext.diffSelectedFile != "" {
		found := false
		for _, df := range out {
			if df.path == ext.diffSelectedFile {
				found = true
				break
			}
		}
		if !found {
			ext.diffSelectedFile = ""
		}
	}
	add, del := s.workbenchDiffTotals()
	s.wbAppendLog("diff", fmt.Sprintf("refreshed git diff · %d files (+%d -%d)", len(out), add, del))
}

// parseHunkNewStart extracts the new-file starting line number from a unified
// diff hunk header such as "@@ -10,4 +25,7 @@ func foo()".
func parseHunkNewStart(line string) (int, bool) {
	plusIdx := strings.Index(line, "+")
	if plusIdx < 0 {
		return 0, false
	}
	rest := line[plusIdx+1:]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(rest[:end])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func parseUnifiedDiff(raw string) []wbDiffFile {
	var files []wbDiffFile
	var cur *wbDiffFile
	lineNo, oldLine := 1, 1
	prevEndLine := 1
	seenHunk := false

	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			if cur != nil {
				files = append(files, *cur)
			}
			parts := strings.Fields(line)
			p := "changed-file"
			if len(parts) >= 4 {
				p = strings.TrimPrefix(parts[3], "b/")
			}
			cur = &wbDiffFile{path: p, open: true}
			lineNo = 1
			prevEndLine = 1
			seenHunk = false
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "index ") || strings.HasPrefix(line, "new file") || strings.HasPrefix(line, "deleted file") {
			continue
		}
		if strings.HasPrefix(line, "@@") {
			oldRange, _, _ := strings.Cut(strings.TrimPrefix(line, "@@ -"), " ")
			start, _, _ := strings.Cut(oldRange, ",")
			oldLine, _ = strconv.Atoi(start)
			if newStart, ok := parseHunkNewStart(line); ok || strings.Contains(line, " +0,0 @@") {
				if seenHunk {
					if gap := newStart - prevEndLine; gap > 0 {
						cur.lines = append(cur.lines, wbDiffLine{
							ln:   0,
							kind: "gap",
							text: fmt.Sprintf("↕ %d unmodified lines", gap),
						})
					}
				} else if newStart > 1 {
					cur.lines = append(cur.lines, wbDiffLine{
						ln:   0,
						kind: "gap",
						text: fmt.Sprintf("↕ %d unmodified lines", newStart-1),
					})
				}
				lineNo = newStart
				prevEndLine = newStart
				seenHunk = true
			}
			continue
		}
		if !seenHunk {
			continue
		}
		if len(cur.lines) > 120 {
			continue
		}
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "+"):
			cur.add++
			cur.lines = append(cur.lines, wbDiffLine{ln: lineNo, kind: "add", text: strings.TrimPrefix(line, "+")})
			lineNo++
			prevEndLine = lineNo
		case strings.HasPrefix(line, "-"):
			cur.del++
			cur.lines = append(cur.lines, wbDiffLine{ln: oldLine, kind: "del", text: strings.TrimPrefix(line, "-")})
			oldLine++
		case strings.HasPrefix(line, `\ No newline`):
			continue
		default:
			cur.lines = append(cur.lines, wbDiffLine{ln: lineNo, kind: "ctx", text: strings.TrimPrefix(line, " ")})
			oldLine++
			lineNo++
			prevEndLine = lineNo
		}
	}
	if cur != nil {
		files = append(files, *cur)
	}
	return files
}

func (s *Shell) workbenchDiffTotals() (add, del int) {
	for _, f := range s.console.wbDiffCache {
		add += f.add
		del += f.del
	}
	return add, del
}

// ---------------------------------------------------------------------------
// Context chips & send helper
// ---------------------------------------------------------------------------

func (s *Shell) wbAddChip(ch wbContextChip) {
	ext := wbExt(s)
	for _, existing := range ext.chips {
		if existing.id == ch.id {
			return
		}
	}
	ext.chips = append(ext.chips, ch)
	s.wbAppendLog("info", fmt.Sprintf("attached context %s", ch.label))
}

func (s *Shell) wbRemoveChip(id string) {
	ext := wbExt(s)
	out := ext.chips[:0]
	for _, ch := range ext.chips {
		if ch.id != id {
			out = append(out, ch)
		}
	}
	ext.chips = out
}

func (s *Shell) wbHasChip(id string) bool {
	ext := wbExt(s)
	for _, ch := range ext.chips {
		if ch.id == id {
			return true
		}
	}
	return false
}

func (s *Shell) wbSendWithChips(raw string) {
	s.wbSendWithChipsMode(raw, false)
}

func (s *Shell) wbSendWithChipsMode(raw string, steer bool) {
	txt := s.consumeDraftQuoteMarkdown(strings.TrimSpace(raw))
	ext := wbExt(s)
	if s.chat.attached != "" {
		if txt == "" {
			txt = "Help me with this text"
		}
		txt += ":\n\n" + s.chat.attached
		s.SetDraftAttached(s.DraftSessionID(), "")
	}
	if txt == "" && !s.hasPendingAttachments() && len(ext.chips) == 0 {
		return
	}
	var wbPrefix string
	if len(ext.chips) > 0 {
		var hdr strings.Builder
		hdr.WriteString("[workbench_context]\n")
		for _, ch := range ext.chips {
			hdr.WriteString(fmt.Sprintf("- (%s) %s: %s\n", ch.kind, ch.label, ch.value))
		}
		hdr.WriteString("[/workbench_context]\n")
		wbPrefix = hdr.String()
		ext.chips = nil
	}
	ext.modelPopOpen = false
	ext.ctxPickerOpen = false
	ext.slashPopOpen = false
	s.markWbUserSend()
	s.setConsoleDraft("")
	summary := truncateRunes(txt, 64, "…")
	perm := s.wbPermissionMode(s.activeSession())
	if steer {
		s.wbAppendLog("turn", fmt.Sprintf("steer (%s) · %s", perm, summary))
		s.dispatchUserMessageWithWorkbenchContext(txt, "console-workbench", true, wbPrefix)
		return
	}
	s.wbAppendLog("turn", fmt.Sprintf("dispatch (%s) · %s", perm, summary))
	s.dispatchUserMessageWithWorkbenchContext(txt, "console-workbench", false, wbPrefix)
}

// wbSupportedThinkingLevels returns the exact thinking depth options supported
// by model across DeepSeek, OpenAI OAuth / Codex, Antigravity ACP (including
// live `session/new` probed `thought_level` options), Claude, Gemini, Copilot,
// and Custom API providers so UI pills and session JSONL stay 100% in sync.
func wbSupportedThinkingLevels(model string) []string {
	return catalogSupportedThinkingLevels(model)
}

// wbClampThinkingForModel normalizes a requested thinking level to one actually
// supported by model in pi-go (preserving "medium" and "xhigh" on OpenAI Codex
// and Antigravity ACP models while keeping DeepSeek Flash/Pro clamping exact).
func wbClampThinkingForModel(model, thinking string) string {
	return catalogClampThinking(model, thinking)
}

func (s *Shell) wbEffectiveModelThinking(rec *SessionRecord) (model, thinking string) {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	model = st.Model
	thinking = st.Thinking
	if rec != nil {
		if strings.TrimSpace(rec.Model) != "" {
			model = rec.Model
		}
		if strings.TrimSpace(rec.Thinking) != "" {
			thinking = rec.Thinking
		}
	}
	if s.settings != nil && !hasDeepSeekAuth(st) && isUnqualifiedOrDeepSeekModel(model) && HasConfiguredModelAuth(st, s.agentDir) {
		if resolved := ResolveAuthenticatedDefaultModel(st, s.agentDir); resolved != "" {
			model = resolved
		}
	}
	if model == "" {
		model = "deepseek-v4-flash"
	}
	thinking = wbClampThinkingForModel(model, thinking)
	return model, thinking
}

func (s *Shell) wbPermissionMode(rec *SessionRecord) string {
	if rec != nil && strings.TrimSpace(rec.PermissionMode) != "" {
		return string(sandbox.ParseMode(rec.PermissionMode))
	}
	return string(sandbox.ModeAutoSafe)
}

func (s *Shell) wbActiveGitDir() string {
	root, _ := s.wbGitInfo(false)
	return root
}

func (s *Shell) wbWorktreeManager() *worktree.Manager {
	base := ""
	if strings.TrimSpace(s.agentDir) != "" {
		base = filepath.Join(s.agentDir, "worktrees")
	}
	return worktree.NewManager(base, worktree.DefaultMaxWorktrees)
}

func (s *Shell) wbToggleWorktree() {
	rec := s.activeSession()
	if rec == nil {
		return
	}
	if strings.TrimSpace(rec.WorktreePath) != "" {
		s.wbRemoveWorktreeWithBackup()
		return
	}
	repoDir, _ := s.wbGitInfo(true)
	if repoDir == "" {
		s.wbNotify(s.tr("当前工作区不是 Git 仓库", "Active workspace is not a Git repository"))
		s.invalidate()
		return
	}
	mgr := s.wbWorktreeManager()
	info, err := mgr.Create(repoDir, rec.ID, "", false)
	if err != nil {
		s.wbNotify(s.tr("创建 Worktree 失败：", "Worktree failed: ") + err.Error())
		s.invalidate()
		return
	}
	rec.WorktreePath = info.Path
	rec.WorktreeBranch = info.Branch
	s.saveSessions()
	s.RestartSessionBackend(rec.ID)
	s.wbInvalidateGitCache()
	s.refreshWorkbenchDiff()
	s.wbAppendLog("sync", fmt.Sprintf("created git worktree %s (%s)", info.Branch, info.Path))
	s.wbNotify(fmt.Sprintf(s.tr("已开启 Git Worktree 隔离：%s", "Git Worktree active: %s"), info.Branch))
	s.invalidate()
}

func (s *Shell) wbMainRepoDirForWorktree(rec *SessionRecord) string {
	if rec != nil && strings.TrimSpace(rec.WorktreePath) != "" {
		if raw, err := exec.Command("git", "-C", rec.WorktreePath, "rev-parse", "--git-common-dir").Output(); err == nil {
			common := strings.TrimSpace(string(raw))
			if common != "" {
				if !filepath.IsAbs(common) {
					common = filepath.Join(rec.WorktreePath, common)
				}
				common = filepath.Clean(common)
				if filepath.Base(common) == ".git" {
					return filepath.Dir(common)
				}
			}
		}
		var cands []string
		if custom := strings.TrimSpace(s.bizWorkbenchDir(rec.ID)); custom != "" && custom != rec.WorktreePath {
			cands = append(cands, custom)
		}
		if s.mem != nil {
			for _, pid := range normalizedMounts(rec) {
				cands = append(cands, filepath.Join(s.mem.Root(), "projects", pid))
			}
			if root := strings.TrimSpace(s.mem.Root()); root != "" && root != rec.WorktreePath {
				cands = append(cands, root)
			}
		}
		if r, _ := probeGitRepo(cands); r != "" {
			return r
		}
		return rec.WorktreePath
	}
	r, _ := s.wbGitInfo(true)
	return r
}

func (s *Shell) wbRemoveWorktreeWithBackup() {
	rec := s.activeSession()
	if rec == nil || strings.TrimSpace(rec.WorktreePath) == "" {
		return
	}
	repoDir := s.wbMainRepoDirForWorktree(rec)
	if repoDir == "" {
		repoDir = rec.WorktreePath
	}
	mgr := s.wbWorktreeManager()
	backup, err := mgr.RemoveWithBackupResult(repoDir, rec.WorktreePath)
	if err != nil {
		s.wbNotify(s.tr("移除 Worktree 失败：", "Remove worktree failed: ") + err.Error())
		s.invalidate()
		return
	}
	rec.WorktreePath = ""
	rec.WorktreeBranch = ""
	s.saveSessions()
	s.RestartSessionBackend(rec.ID)
	s.wbInvalidateGitCache()
	s.refreshWorkbenchDiff()
	if backup.Ref != "" {
		s.wbAppendLog("sync", "removed worktree; backup ref "+backup.Ref+" (commit "+backup.Commit+"), patch "+backup.PatchPath)
		s.wbNotify(fmt.Sprintf(s.tr("已移除 Worktree（未提交改动已备份到 %s）", "Worktree removed (uncommitted changes backed up to %s)"), backup.Ref))
	} else {
		s.wbAppendLog("sync", "removed clean git worktree")
		s.wbNotify(s.tr("已移除 Worktree 隔离", "Worktree isolation removed"))
	}
	s.invalidate()
}

// ---------------------------------------------------------------------------
// Fork & Rewind helpers (strict error handling, monotonic IDs & metadata sync)
// ---------------------------------------------------------------------------

func (s *Shell) syncSessionRecordMeta(rec *SessionRecord, msgs []*message) {
	if rec == nil {
		return
	}
	count := 0
	preview := ""
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if m.role == roleUser || (m.role == roleAgent && !m.provisional) {
			txt := strings.TrimSpace(m.text)
			if txt != "" {
				count++
				preview = txt
			}
		}
	}
	rec.MsgCount = count
	rec.Preview = truncateRunes(strings.Join(strings.Fields(preview), " "), 80, "…")
	rec.UpdatedAt = s.wbNow()
}

// Prefer the actual Pi branch over the paginated UI. Older backends expose
// only the projected messages. Visible part IDs cover pre-EntryID deliveries.
func retainedMedia(b agent.Backend, leaf string, entries []agent.SessionMessage, msgs []*message) artifact.DeliveryBranch {
	branch := artifact.DeliveryBranch{Entries: map[string]bool{}, DeliveryIDs: map[string]bool{}, Remap: map[string]string{}}
	if tree, ok := b.(interface{ BranchEntryIDs(string) []string }); ok {
		for _, id := range tree.BranchEntryIDs(leaf) {
			branch.Entries[id] = true
		}
	} else {
		if leaf != "" {
			if sc, ok := b.(agent.SessionController); ok {
				full := sc.SessionMessages()
				if i := slices.IndexFunc(full, func(e agent.SessionMessage) bool { return e.EntryID == leaf }); i >= 0 {
					entries = full[:i+1]
				}
			}
		}
		for _, e := range entries {
			if e.EntryID != "" {
				branch.Entries[e.EntryID] = true
			}
		}
	}
	useVisibleEntries := len(branch.Entries) == 0
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if useVisibleEntries && m.entryID != "" {
			branch.Entries[m.entryID] = true
		}
		for _, p := range m.parts {
			if p.DeliveryID != "" {
				branch.DeliveryIDs[p.DeliveryID] = true
			}
		}
	}
	return branch
}

func (s *Shell) wbForkAtMessage(targetMsgID int) {
	if s.deferMediaBranch(func() { s.wbForkAtMessage(targetMsgID) }) {
		return
	}
	s.ensureConsoleState()
	parentRec := s.activeSession()
	parentID := s.sess.activeID
	if parentID == "" {
		parentID = mainSessionID
	}
	baseTitle := s.tr("工作台会话", "Workbench")
	if parentRec != nil && strings.TrimSpace(parentRec.Title) != "" {
		baseTitle = parentRec.Title
	}
	var copied []*message
	targetEntryID := ""
	for _, m := range s.chat.msgs {
		if m == nil {
			continue
		}
		if m.entryID != "" {
			targetEntryID = m.entryID
		}
		cp := *m
		cp.parts = slices.Clone(m.parts)
		cp.msgPartsSig = nil
		if len(m.steps) > 0 {
			cp.steps = append([]stepItem(nil), m.steps...)
		}
		if len(m.ctx) > 0 {
			cp.ctx = append([]string(nil), m.ctx...)
		}
		if len(m.hooks) > 0 {
			cp.hooks = append([]agent.HookExecution(nil), m.hooks...)
		}
		copied = append(copied, &cp)
		if m.id == targetMsgID {
			break
		}
	}

	if len(copied) == 0 || copied[len(copied)-1].id != targetMsgID {
		return
	}
	newTitle := baseTitle + " · Fork"
	var newPath string
	parentBackend := s.backendForSession(parentID)
	if tree, ok := parentBackend.(agent.SessionTreeController); ok && tree != nil && len(copied) > 0 {
		p, err := tree.ForkSessionAt(targetEntryID, newTitle)
		if err != nil {
			errMsg := s.tr("分叉工作台失败：", "Fork workbench failed: ") + err.Error()
			s.wbNotify(errMsg)
			s.consoleToast(errMsg)
			s.invalidate()
			return
		}
		newPath = strings.TrimSpace(p)
		if newPath == "" {
			errMsg := s.tr("分叉工作台失败：后端未返回分叉会话文件", "Fork workbench failed: empty fork session path")
			s.wbNotify(errMsg)
			s.consoleToast(errMsg)
			s.invalidate()
			return
		}
	}

	if s.backendFactory == nil {
		s.abortActiveTurnForSwitch()
	}
	if curSig, ok := s.strSigs["console:input"]; ok && curSig != nil {
		s.stashConsoleDraft(parentID, curSig.Peek())
	} else {
		s.stashConsoleDraft(parentID, s.console.inputDraft)
	}
	s.stashCurrentSession()

	now := s.wbNow()
	wbID := fmt.Sprintf("wb-%d", now.UnixNano())
	for n := 1; s.sessionByID(wbID) != nil; n++ {
		wbID = fmt.Sprintf("wb-%d-fork-%d", now.UnixNano(), n)
	}

	var parentModel, parentThinking, parentPerm, parentProj string
	var parentMounts []string
	if parentRec != nil {
		parentModel = parentRec.Model
		parentThinking = parentRec.Thinking
		parentPerm = parentRec.PermissionMode
		parentProj = parentRec.Project
		parentMounts = slices.Clone(normalizedMounts(parentRec))
	}

	recNew := SessionRecord{
		ID:                wbID,
		Kind:              "workbench",
		Title:             newTitle,
		Project:           parentProj,
		MountedProjects:   parentMounts,
		SessionFile:       newPath,
		ParentID:          parentID,
		RelationKind:      "fork",
		ForkedFromEntryID: targetEntryID,
		ForkedFromTitle:   baseTitle,
		Model:             parentModel,
		Thinking:          parentThinking,
		PermissionMode:    parentPerm,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if parentRec != nil {
		// A fork continues its parent's transcript, so it keeps the parent's
		// frozen prompt layout: same system prompt, same vault guarantees.
		recNew.AnchorProject = parentRec.AnchorProject
		recNew.PromptLayout = parentRec.PromptLayout
		recNew.PrefixRev = parentRec.PrefixRev
	}
	s.syncSessionRecordMeta(&recNew, copied)

	// Allocate strictly monotonic message IDs — NEVER reset or shrink s.chat.next!
	for _, m := range copied {
		s.chat.next++
		m.id = s.chat.next
	}

	s.sess.records = append(s.sess.records, recNew)
	s.sess.activeID = recNew.ID
	s.sess.scopeSent = newPath != ""
	s.sess.mountedSig = ""
	s.chat.msgs = copied
	s.chat.chips = nil
	s.chat.running = false
	s.chat.tool = ""
	s.chat.pendingImages = nil
	s.chat.pendingFiles = nil
	s.chat.queuedCount = 0
	s.chat.sideTaskAnnotations = nil
	s.setComposerComments(nil)
	s.console.view = cViewChat
	s.closeConsoleOverlays()
	if s.mem != nil {
		_, _ = s.mem.SessionDir(recNew.ID)
	}
	parentRec = s.sessionByID(parentID)
	if parentDir := s.explicitBoundWorkDir(parentRec); parentDir != "" {
		if parentRec != nil && parentDir != strings.TrimSpace(parentRec.WorktreePath) {
			recNew.WorkDir = parentDir
			for i := range s.sess.records {
				if s.sess.records[i].ID == recNew.ID {
					s.sess.records[i].WorkDir = parentDir
					break
				}
			}
			_ = s.bizSetWorkbenchDir(recNew.ID, parentDir)
		}
	}

	rollback := func(err error) {
		// Roll back cleanly so we never leave a broken empty-context fork.
		if idx := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == recNew.ID }); idx >= 0 {
			s.sess.records = slices.Delete(s.sess.records, idx, idx+1)
		}
		_ = s.bizDeleteWorkbenchDir(recNew.ID)
		s.closeSessionRuntime(recNew.ID)
		s.sess.activeID = parentID
		if cached := s.sess.cache[parentID]; cached != nil {
			s.chat.msgs = cached.msgs
			s.chat.chips = cached.chips
			s.chat.running = cached.running
			s.chat.tool = cached.tool
			s.chat.pendingImages = cached.pendingImages
			s.chat.pendingFiles = cached.pendingFiles
			s.chat.queuedCount = cached.queuedCount
			s.chat.sideTaskAnnotations = cached.sideTaskAnnotations
			s.setComposerComments(cached.composerComments)
			s.sess.scopeSent = cached.scopeSent
			s.sess.mountedSig = cached.mountedSig
		}
		errMsg := s.tr("加载分叉会话失败：", "Failed to switch to forked session: ") + err.Error()
		s.wbNotify(errMsg)
		s.consoleToast(errMsg)
		s.invalidate()
	}
	targetBackend := s.backendForSession(recNew.ID)
	if newPath != "" {
		if sc, ok := targetBackend.(agent.SessionController); ok && sc != nil {
			if _, err := sc.SwitchSession(newPath); err != nil {
				rollback(err)
				return
			}
			s.markSessionBackendBound(recNew.ID, newPath)
		}
	} else if sc, ok := targetBackend.(agent.SessionController); ok && sc != nil {
		id := recNew.ID
		sessTitle := recNew.Title
		go func() {
			if f, err := sc.NewSessionFile(sessTitle); err == nil && f != "" {
				s.markSessionBackendBound(id, f)
				s.onMain(func() {
					if r := s.sessionByID(id); r != nil {
						r.SessionFile = f
						s.saveSessions()
					}
				})
			}
		}()
	} else if s.backendFactory == nil && targetBackend != nil {
		go targetBackend.NewSession()
	}
	if s.artifactSvc != nil {
		branch := retainedMedia(parentBackend, targetEntryID, nil, copied)
		if err := s.artifactSvc.ForkDeliveries(parentID, recNew.ID, targetEntryID, branch); err != nil {
			rollback(err)
			return
		}
		for _, m := range copied {
			for i, p := range m.parts {
				if id := branch.Remap[p.DeliveryID]; id != "" {
					m.parts[i].ID, m.parts[i].DeliveryID = id, id
				}
			}
		}
	}
	if targetBackend != nil && (parentModel != "" || parentThinking != "") {
		_ = targetBackend.SetModel(parentModel, parentThinking)
	}

	s.setConsoleDraftFor(recNew.ID, "")
	s.saveSessions()
	s.wbInvalidateGitCache()
	s.refreshWorkbenchDiff()
	s.wbAppendLog("fork", fmt.Sprintf("forked %d messages into %q (entry=%s)", len(copied), newTitle, targetEntryID))
	s.wbNotify(s.tr("已分叉新建工作台会话", "Forked new workbench session"))
	s.invalidate()
}

func (s *Shell) wbConfirmRewind() {
	ext := wbExt(s)
	targetID := ext.rewindMsgID
	if s.deferMediaBranch(func() {
		if ext.rewindModalOpen && ext.rewindMsgID == targetID {
			s.wbConfirmRewind()
		}
	}) {
		return
	}
	prompt := ext.rewindPrompt
	turnNum := ext.rewindTurnNum

	if s.chat.running {
		s.stopActiveTurn()
	}

	cut := len(s.chat.msgs)
	targetEntryID := ""
	userOrdinal := 0
	for i, m := range s.chat.msgs {
		if m == nil {
			continue
		}
		if m.role == roleUser {
			userOrdinal++
		}
		if m.id == targetID {
			cut = i
			targetEntryID = m.entryID
			break
		}
	}
	if userOrdinal <= 0 {
		userOrdinal = turnNum
	}

	targetBackend := s.backendForSession(s.sess.activeID)
	if targetEntryID == "" && userOrdinal > 0 {
		if sc, ok := targetBackend.(agent.SessionController); ok && sc != nil {
			sm := sc.SessionMessages()
			// Match strictly by 1-based user turn ordinal instead of reverse substring search!
			seenUsers := 0
			for i := 0; i < len(sm); i++ {
				if sm[i].Role == "user" {
					seenUsers++
					if seenUsers == userOrdinal && sm[i].EntryID != "" {
						targetEntryID = sm[i].EntryID
						break
					}
				}
			}
			// Fallback: exact trimmed text match only if ordinal lookup missed.
			if targetEntryID == "" && strings.TrimSpace(prompt) != "" {
				want := strings.TrimSpace(prompt)
				for i := 0; i < len(sm); i++ {
					if sm[i].Role == "user" && sm[i].EntryID != "" && strings.TrimSpace(sm[i].Text) == want {
						targetEntryID = sm[i].EntryID
						break
					}
				}
			}
		}
	}
	if cut == len(s.chat.msgs) {
		ext.rewindModalOpen = false
		return
	}
	var retained []agent.SessionMessage
	if tree, ok := targetBackend.(agent.SessionTreeController); ok && tree != nil {
		if targetEntryID == "" {
			ext.rewindModalOpen = false
			warnMsg := s.tr("无法定位该轮次的后端检查点，已取消回退以避免界面与上下文不同步", "Could not locate backend checkpoint for this turn; rewind cancelled to keep context in sync")
			s.wbAppendLog("rewind", "aborted rewind: missing backend entryID for turn #"+strconv.Itoa(turnNum))
			s.wbNotify(warnMsg)
			s.consoleToast(warnMsg)
			s.invalidate()
			return
		}
		var err error
		retained, err = tree.RewindSessionTo(targetEntryID)
		if err != nil {
			ext.rewindModalOpen = false
			errMsg := s.tr("回退失败：", "Rewind failed: ") + err.Error()
			s.wbNotify(errMsg)
			s.consoleToast(errMsg)
			s.invalidate()
			return
		}
	}

	s.chat.msgs = append([]*message(nil), s.chat.msgs[:cut]...)
	if s.artifactSvc != nil {
		branch := retainedMedia(targetBackend, "", retained, s.chat.msgs)
		var ids, deliveries []string
		for id := range branch.Entries {
			ids = append(ids, id)
		}
		for id := range branch.DeliveryIDs {
			deliveries = append(deliveries, id)
		}
		if err := s.artifactSvc.HideDeliveriesAfter(s.activeSessID(), ids, deliveries...); err != nil {
			s.consoleToast(s.tr("回退后隐藏附件失败：", "Failed to hide rewound attachments: ") + err.Error())
		}
	}
	ext.rewindModalOpen = false
	ext.rewindMsgID = 0
	s.wbSetFocusedTurn(0)

	s.syncSessionRecordMeta(s.activeSession(), s.chat.msgs)
	s.setConsoleDraft(prompt)
	s.saveSessions()
	s.wbAppendLog("rewind", fmt.Sprintf("rewound before turn #%d (entry=%s) · restored prompt to composer", turnNum, targetEntryID))
	s.wbNotify(fmt.Sprintf(s.tr("已回退至轮次 #%d 之前并恢复输入", "Rewound before turn #%d and restored prompt"), turnNum))
	s.invalidate()
}

// workbenchContextUsage returns real session usage from the active session's
// backend, falling back to an estimated token count from messages when live
// stats have not been reported yet.
func (s *Shell) workbenchContextUsage() (ctxTokens int, cachePct int, hasCache bool, u agent.SessionUsage) {
	ext := wbExt(s)
	sessID := s.sess.activeID
	if b := s.backendForSession(sessID); b != nil {
		if sp, ok := b.(interface{ SessionStats() agent.SessionUsage }); ok {
			u = sp.SessionStats()
			ctxTokens = u.ContextTokens
			cachePct, hasCache = u.LastCacheHitRate()
		}
	}
	if ext.lastKnownCtxTokens == nil {
		ext.lastKnownCtxTokens = map[string]int{}
	}
	if len(s.chat.msgs) == 0 && ctxTokens == 0 {
		delete(ext.lastKnownCtxTokens, sessID)
		return 0, cachePct, hasCache, u
	}
	if ctxTokens > 0 {
		ext.lastKnownCtxTokens[sessID] = ctxTokens
		return ctxTokens, cachePct, hasCache, u
	}
	if len(s.chat.msgs) > 0 {
		if prev := ext.lastKnownCtxTokens[sessID]; prev > 0 {
			return prev, cachePct, hasCache, u
		}
		totalRunes := 0
		for _, m := range s.chat.msgs {
			if m == nil {
				continue
			}
			totalRunes += utf8.RuneCountInString(m.text)
			for _, st := range m.steps {
				totalRunes += utf8.RuneCountInString(st.text) + utf8.RuneCountInString(st.result)
			}
		}
		if totalRunes > 0 {
			// Include realistic base system + tools prompt overhead (~10k tokens)
			// so pre-usage or post-Stop fallback never plunges to a tiny ~600 count.
			const baseSystemAndToolsTokens = 10_000
			ctxTokens = baseSystemAndToolsTokens + max(1, totalRunes/2)
		}
	}
	return ctxTokens, cachePct, hasCache, u
}

// markWbUserSend re-arms sticky auto-scroll and forces a smooth glide to bottom
// whenever the user dispatches a message in Workbench mode.
func (s *Shell) markWbUserSend() {
	ext := wbExt(s)
	ext.stickToBottom = true
	ext.forceScroll = true
	s.wbSetFocusedTurn(0)
	if ext.scroller == nil {
		ext.scroller = newWbSmoothScroller()
	}
	ext.scroller.ReEngage(ext.savedScrollY, ext.lastScrollMaxY)
}

func (s *Shell) wbEnsureActiveTurnSig(initial int) *ui.Signal[int] {
	ext := wbExt(s)
	if initial < 0 {
		initial = 0
	}
	if ext.activeTurnSig == nil {
		ext.activeTurnSig = ui.NewSignal(initial)
	}
	return ext.activeTurnSig
}

func (s *Shell) wbEnsureFocusedTurnSig(initial int) *ui.Signal[int] {
	ext := wbExt(s)
	if ext.focusedTurnSig == nil {
		ext.focusedTurnSig = ui.NewSignal(initial)
	}
	return ext.focusedTurnSig
}

func (s *Shell) wbSetFocusedTurn(turnIdx int) {
	ext := wbExt(s)
	ext.focusedTurnIdx = turnIdx
	if ext.focusedTurnSig != nil && ext.focusedTurnSig.Peek() != turnIdx {
		ext.focusedTurnSig.Set(turnIdx)
	}
}

func (s *Shell) wbEnsureMinimapHoverSig() *ui.Signal[bool] {
	ext := wbExt(s)
	if ext.minimapHoverSig == nil {
		ext.minimapHoverSig = ui.NewSignal(false)
	}
	return ext.minimapHoverSig
}

func (s *Shell) wbSetMinimapHover(in bool) {
	ext := wbExt(s)
	sig := s.wbEnsureMinimapHoverSig()
	ext.minimapHoverGen++
	gen := ext.minimapHoverGen
	if ext.minimapHoverTimer != nil {
		ext.minimapHoverTimer.Stop()
		ext.minimapHoverTimer = nil
	}
	if in {
		if !sig.Peek() {
			sig.Set(true)
		}
		return
	}
	if s.panel == nil {
		if sig.Peek() {
			sig.Set(false)
		}
		return
	}
	ext.minimapHoverTimer = time.AfterFunc(140*time.Millisecond, func() {
		if s.quitting {
			return
		}
		s.onMainNoInv(func() {
			if ext.minimapHoverGen == gen && sig.Peek() {
				sig.Set(false)
			}
		})
	})
}

func (s *Shell) wbEnsureWorklogOpenSig(wlID int, anchor *message, defaultOpen bool) *ui.Signal[bool] {
	ext := wbExt(s)
	if ext.wlOpenSigs == nil {
		ext.wlOpenSigs = map[int]*ui.Signal[bool]{}
		ext.wlOpenMsgPtrs = map[int]*message{}
		ext.wlUserToggled = map[int]bool{}
	}
	if sig, ok := ext.wlOpenSigs[wlID]; ok && sig != nil {
		if anchor == nil || ext.wlOpenMsgPtrs[wlID] == nil || ext.wlOpenMsgPtrs[wlID] == anchor {
			if anchor != nil && ext.wlOpenMsgPtrs[wlID] == nil {
				ext.wlOpenMsgPtrs[wlID] = anchor
			}
			return sig
		}
	}
	sig := ui.NewSignal(defaultOpen)
	ext.wlOpenSigs[wlID] = sig
	ext.wlOpenMsgPtrs[wlID] = anchor
	delete(ext.wlUserToggled, wlID)
	return sig
}

func (s *Shell) wbEnsureStepOpenSig(stepKey string, defaultOpen bool) *ui.Signal[bool] {
	ext := wbExt(s)
	if ext.stepOpenSigs == nil {
		ext.stepOpenSigs = map[string]*ui.Signal[bool]{}
	}
	if sig, ok := ext.stepOpenSigs[stepKey]; ok && sig != nil && sig.Peek() == defaultOpen {
		return sig
	}
	sig := ui.NewSignal(defaultOpen)
	ext.stepOpenSigs[stepKey] = sig
	return sig
}

// wbOnLiveStep ensures the active turn's worklog stays expanded while thinking
// and tool steps stream in (unless the user explicitly folded it mid-turn).
func (s *Shell) wbOnLiveStep(stepMsgID int) {
	if stepMsgID <= 0 {
		return
	}
	s.ensureConsoleState()
	anchorID := stepMsgID
	var anchorMsg *message
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m == nil {
			continue
		}
		if m.id == stepMsgID {
			anchorMsg = m
			for j := i - 1; j >= 0 && s.chat.msgs[j] != nil && s.chat.msgs[j].role == roleStep; j-- {
				anchorID = s.chat.msgs[j].id
				anchorMsg = s.chat.msgs[j]
			}
			break
		}
	}
	ext := wbExt(s)
	if ext.wlUserToggled[anchorID] {
		return
	}
	s.console.wbWorklogFolded[anchorID] = false
	sig := s.wbEnsureWorklogOpenSig(anchorID, anchorMsg, true)
	if !sig.Peek() {
		sig.Set(true)
	}
}

// wbEnsureWorklogReboundSig returns the per-worklog TranslateY spring settle
// signal used to deliver a subtle cushioned 3px landing rebound on collapse.
func (s *Shell) wbEnsureWorklogReboundSig(wlID int) *ui.Signal[float32] {
	ext := wbExt(s)
	if ext.wlReboundY == nil {
		ext.wlReboundY = map[int]*ui.Signal[float32]{}
	}
	if sig, ok := ext.wlReboundY[wlID]; ok && sig != nil {
		return sig
	}
	sig := ui.NewSignal[float32](0)
	ext.wlReboundY[wlID] = sig
	return sig
}

// wbTriggerWorklogRebound is retired: a folded worklog lands on its
// zero-bounce fold alone, with no rebound after it (Alma calm motion). It
// is kept, doing nothing, for its callers; the signal stays at rest.
func (s *Shell) wbTriggerWorklogRebound(wlID int) {}

// wbOnTurnDone triggers Alma's post-TurnDone smooth auto-collapse on the
// completed turn's worklog. On headless tests (s.panel == nil) it collapses
// synchronously with zero timers; on live desktop windows it holds a calm
// 380ms breathing beat and then flips openSig via onMainNoInv so MyGo runs the
// full cushioned spring collapse + 240ms inner fade + 3px landing rebound.
func (s *Shell) wbOnTurnDone(turnID int) {
	s.ensureConsoleState()
	ext := wbExt(s)
	ext.lastTurnDoneAt = time.Now()
	startIdx := 0
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		if m := s.chat.msgs[i]; m != nil && m.role == roleUser {
			startIdx = i + 1
			break
		}
	}
	type wlTarget struct {
		id     int
		anchor *message
	}
	var targets []wlTarget
	pendingID := 0
	var pendingAnchor *message
	for i := startIdx; i < len(s.chat.msgs); i++ {
		m := s.chat.msgs[i]
		if m == nil {
			continue
		}
		if m.role == roleStep {
			if pendingID == 0 {
				pendingID = m.id
				pendingAnchor = m
			}
			continue
		}
		if m.role == roleAgent && !m.provisional && strings.TrimSpace(m.text) != "" {
			if pendingID > 0 {
				targets = append(targets, wlTarget{id: pendingID, anchor: pendingAnchor})
				pendingID = 0
				pendingAnchor = nil
			} else if m.turn > 0 && len(s.wbStepsFromTrace(m.turn)) > 0 {
				targets = append(targets, wlTarget{id: m.id, anchor: m})
			}
		}
	}
	if pendingID > 0 {
		targets = append(targets, wlTarget{id: pendingID, anchor: pendingAnchor})
	}
	for _, tgt := range targets {
		if ext.wlUserToggled[tgt.id] {
			continue
		}
		s.console.wbWorklogFolded[tgt.id] = true
		if s.panel == nil {
			sig := s.wbEnsureWorklogOpenSig(tgt.id, tgt.anchor, false)
			if sig.Peek() {
				sig.Set(false)
			}
			continue
		}
		sig := s.wbEnsureWorklogOpenSig(tgt.id, tgt.anchor, true)
		wlID := tgt.id
		// Calm 380ms breathing pause after TurnDone so the last streamed words finish
		// fading in and the user's eye registers completion before folding.
		// If the user manually scrolled up to read (!stickToBottom), keep the worklog
		// open so collapsing it does not yank the reading position upward.
		time.AfterFunc(380*time.Millisecond, func() {
			if s.quitting {
				return
			}
			s.onMainNoInv(func() {
				curExt := wbExt(s)
				if !curExt.stickToBottom {
					return
				}
				if !curExt.wlUserToggled[wlID] && sig.Peek() {
					if curExt.wlMountedOpen != nil {
						delete(curExt.wlMountedOpen, wlID)
					}
					sig.Set(false)
					s.wbTriggerWorklogRebound(wlID)
				}
			})
		})
	}
}

// ensureWbLiveTicker delegates to the shared 1s reactive busy ticker in
// console_stream.go (onMainNoInv + busySig) — ZERO full-window s.invalidate()
// calls while streaming or running tools!
func (s *Shell) ensureWbLiveTicker() {
	if s.panel == nil || !s.chat.running || !s.IsConsoleVisible() || !s.isWorkbenchSessionActive() {
		return
	}
	s.ensureBusyTicker()
}

func (s *Shell) wbApplyModelThinking(newModel, newThink string) {
	newThink = wbClampThinkingForModel(newModel, newThink)
	rec := s.activeSession()
	if rec != nil {
		rec.Model = newModel
		rec.Thinking = newThink
		s.saveSessions()
	}
	sessID := s.sess.activeID
	if rec != nil {
		sessID = rec.ID
	}
	if b := s.backendForSession(sessID); b != nil {
		_ = b.SetModel(newModel, newThink)
	}
}

func (s *Shell) wbShortcutSelectModel(idx int) {
	if s.console.view != cViewChat || !s.isWorkbenchSessionActive() {
		return
	}
	if idx < 0 || idx >= len(wbModelCatalog) {
		return
	}
	rec := s.activeSession()
	_, curThink := s.wbEffectiveModelThinking(rec)
	nextModel := wbModelCatalog[idx]
	s.wbApplyModelThinking(nextModel, curThink)
	wbExt(s).modelPopOpen = false
	s.wbAppendLog("info", "shortcut switched model to "+nextModel)
	s.wbNotify(s.tr("已切换模型：", "Switched model: ") + nextModel)
	s.invalidate()
}

// ---------------------------------------------------------------------------
// Main Workbench View (Mode 3)
// ---------------------------------------------------------------------------

// consoleWorkbenchView renders Mode 3: T3-Code-inspired borderless execution
// stream + minimal WorkspaceBreadcrumb + Turn Minimap + floating Thread Details
// + 2-column Model/Mode/Thinking/Permission popover + Context @ chips +
// collapsible bottom Terminal drawer + tabbed Right Surface split panel.
func (s *Shell) consoleWorkbenchView(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	if s.isCompactCardViewport() {
		s.renderCompactWorkbenchShell(inSig, focusSig)
		return
	}
	s.detachedConversation(true, func() { s.consoleWorkbenchCenter(inSig, focusSig) })
}

func (s *Shell) consoleWorkbenchCenter(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	s.ensureConsoleState()
	s.ensureWbLiveTicker()
	ext := wbExt(s)
	accent := s.consoleAccent()
	rec := s.activeSession()
	sessTitle := s.tr("工作台会话", "Workbench")
	if rec != nil && strings.TrimSpace(rec.Title) != "" {
		sessTitle = rec.Title
	}

	ui.Row().Key("c-wb-root").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
		// Left/Main Workbench Column (inherits SurfaceLowest content pane)
		main := ui.Column().Key("c-wb-main").Style(
			style.Grow(1), style.MinWidth(0), style.Height(style.Fill),
			style.Position(style.Relative), style.Background(theme.SurfaceLowest),
		)
		mainSize := main.Size()
		narrow := ui.NewMemo(func() bool {
			w := mainSize.Get().Width
			if w > 0 {
				ext.lastMainW = w
			} else {
				w = ext.lastMainW
			}
			return w > 0 && w < 500
		})
		main.Children(func() {
			// The compact card shell has its own status bar above the tabs.
			if !s.isCompactCardViewport() {
				// 1. Minimal T3 WorkspaceBreadcrumb Header + Context Usage + Unified Window Toggles
				ui.Row().Key("c-wb-top").Style(
					style.Height(40), style.Padding(0, 14, 0, 18), style.Align(style.Center),
					style.NoShrink(true),
				).Children(func() {
					monoGlyph := "WB"
					rootLbl := s.tr("工作台", "workbench")
					if rec != nil {
						if mounts := normalizedMounts(rec); len(mounts) > 0 && s.mem != nil {
							if p, err := s.mem.GetProject(mounts[0]); err == nil && strings.TrimSpace(p.Title) != "" {
								rootLbl = p.Title
								rs := []rune(strings.TrimSpace(p.Title))
								if len(rs) > 0 {
									monoGlyph = strings.ToUpper(string(rs[0]))
								}
							}
						} else if customDir := s.bizWorkbenchDir(rec.ID); customDir != "" {
							base := filepath.Base(customDir)
							if base != "" {
								rootLbl = base
							}
						}
					}
					ui.Row().Style(style.Gap(7), style.Align(style.Center), style.Grow(1), style.MinWidth(0), style.Overflow(style.Clip)).Children(func() {
						ui.Box().Style(style.Width(18), style.Height(18), style.Radius(6), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
							ui.Text(monoGlyph).Style(style.FontSize(9), style.FontWeight(600), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
						})
						ui.Text(rootLbl).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true), style.NoShrink(true))
						ui.Text("/").Style(style.FontSize(12.5), style.TextColor(theme.Ink3.Alpha(0.45)), style.NoShrink(true))
						ui.Text(sessTitle).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
					})
					ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
						s.snapshotLineageChip("wb-lineage", s.activeSession())
						s.shareSnapshotAction("wb-share-snap", s.activeSession())

						// Unified Context Occupancy / KV Cache Pill (consistent with Panel)
						if ctxToks, cachePct, hasCache, u := s.workbenchContextUsage(); ctxToks > 0 || len(s.chat.msgs) > 0 {
							ctxLbl, ctxTip, ctxPct, ctxWarn := s.formatContextMeter(ctxToks, cachePct, hasCache, u, true)
							ctxBg, ctxFg := theme.SurfaceLow, theme.Ink3
							if ctxWarn {
								ctxBg, ctxFg = theme.WaitBg, theme.WaitFg
							} else if hasCache && cachePct >= 50 {
								ctxBg, ctxFg = theme.OkBg, theme.OkFg
							}
							wbCtxPill := ui.Box().Key("wb-ctx-usage").Style(
								style.Height(24), style.Padding(0, 8), style.Radius(999),
								style.Background(ctxBg), style.Hover(style.Background(theme.SurfaceHigh)),
								style.Align(style.Center), style.Justify(style.Center),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(ctxLbl).Tooltip(ctxTip).Children(func() {
								ui.Text(ctxLbl).Style(style.Font(mono), style.FontSize(10), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(ctxFg), style.SingleLine(true))
							})
							s.attachContextStewardPopover(wbCtxPill, "wb-ctx-usage", ctxPct, cachePct, hasCache, u)
						}

						iconBtn("wb-rp-btn", s.tr("打开 / 收起右侧面板", "Toggle Right Surface"), lucide.PanelRight(), iconStyle{
							size: 28, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14,
							on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: s.console.wbRightOpen,
						}).OnClick(func() {
							if s.console.wbRightOpen {
								s.console.wbRightOpen = false
							} else {
								s.console.wbRightOpen = true
								s.console.sideTaskPaneOpen = false
								s.console.wbDetailsOpen = false
								ext.modelPopOpen = false
								ext.ctxPickerOpen = false
								ext.slashPopOpen = false
								switch s.console.wbRightTab {
								case "files", "diff", "outputs", "subagents", "preview":
								default:
									s.console.wbRightTab = "files"
								}
								s.refreshWorkbenchDiff()
							}
							s.invalidate()
						})
					})
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			}

			// 2. Floating Thread Details Popover (top-right inside workbench column)
			if s.console.wbDetailsOpen {
				ui.Box().Key("wb-det-scrim").Style(
					style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					style.Background(style.Transparent), style.ZIndex(34),
				).OnClick(func() {
					s.console.wbDetailsOpen = false
					s.invalidate()
				})
				s.consoleWbDetailsCard()
			}

			// 3. T3 Borderless Conversation Stream + Left-Edge Turn Minimap (with zero-frame
			// rebuild immunity, continuous rAF exponential-damping auto-follow & edge fade mask)
			ui.Box().Key("c-wb-stream-wrap").Style(
				style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Position(style.Relative),
			).Children(func() {
				if ext.scrollState == nil {
					ext.scrollState = ui.NewScrollState()
				}
				if ext.scroller == nil {
					ext.scroller = newWbSmoothScroller()
				}
				sessSwitched := false
				if ext.scrollSessID != s.sess.activeID {
					ext.scrollSessID = s.sess.activeID
					// The new session owns fresh signals. No writes to the previous
					// minimap while its view is being replaced.
					ext.focusedTurnIdx = 0
					ext.focusedTurnSig = nil
					ext.activeTurnSig = nil
					ext.minimapHoverSig = nil
					ext.pendingScrollTurn = 0
					ext.turnEls = map[int]ui.Element{}
					ext.minimapHoverGen++
					if ext.minimapHoverTimer != nil {
						ext.minimapHoverTimer.Stop()
						ext.minimapHoverTimer = nil
					}
					ext.lastMsgCount = 0
					ext.lastScrollMaxY = 0
					ext.savedScrollY = 0
					ext.lastObservedY = 0
					ext.stickToBottom = true
					ext.forceScroll = false
					ext.scroller.Reset(true, 0)
					ext.diffSelectedFile = ""
					ext.slashAutoOpened = false
					ext.ctxAutoOpened = false
					ext.ctxQuery = ""
					s.console.wbPreviewFile = ""
					ext.wlOpenSigs = map[int]*ui.Signal[bool]{}
					ext.wlOpenMsgPtrs = map[int]*message{}
					ext.wlUserToggled = map[int]bool{}
					ext.wlMountedOpen = map[int]bool{}
					ext.wlReboundY = map[int]*ui.Signal[float32]{}
					ext.stepOpenSigs = map[string]*ui.Signal[bool]{}
					ext.stepMountedOpen = map[string]bool{}
					ext.enteredUserMsgs = map[int]bool{}
					ext.enteredFooterMsgs = map[int]bool{}
					sessSwitched = true
				}
				ext.scroller.following = ext.stickToBottom
				ext.restoringScroll = true
				justFinishedTurn := (!ext.lastTurnDoneAt.IsZero() && time.Since(ext.lastTurnDoneAt) < 520*time.Millisecond) || s.wbHasActiveTailReveal()
				if ext.pendingScrollTurn == 0 {
					if sessSwitched || ext.lastScrollMaxY == 0 || (ext.stickToBottom && ((!s.chat.running && !justFinishedTurn) || s.panel == nil)) || (s.panel == nil && ext.forceScroll) {
						if sessSwitched || ext.stickToBottom || ext.forceScroll {
							ext.scrollState.ScrollTo(0, math.MaxFloat32)
						} else {
							ext.scrollState.ScrollTo(0, ext.savedScrollY)
						}
					} else {
						ext.scrollState.ScrollTo(0, ext.savedScrollY)
					}
				}
				maskSolid := style.RGB(0, 0, 0)
				sv := ui.ScrollView().Key("c-wb-scroll").TrackScroll(ext.scrollState).Style(style.Width(style.Fill), style.Height(style.Fill)).Mask(ui.Mask{
					Image: ui.LinearGradient{
						Angle: 180,
						Stops: []ui.GradientStop{
							{At: 0.00, Color: style.Transparent},
							{At: 0.025, Color: maskSolid},
							{At: 0.96, Color: maskSolid},
							{At: 1.00, Color: style.Transparent},
						},
					},
				})
				var scrollLoop *ui.FrameLoop
				if s.panel != nil {
					scrollLoop = ui.OnFrame(func(f ui.Frame) bool {
						if ext.scroller == nil || !ext.stickToBottom || ext.restoringScroll || ext.pendingScrollTurn > 0 {
							return false
						}
						curY := ext.scrollState.Y()
						maxY := ext.scrollState.MaxY()
						nextY, apply, keepGoing := ext.scroller.Step(curY, maxY, f.Delta)
						if !ext.scroller.following {
							ext.stickToBottom = false
							return false
						}
						if apply {
							ext.scrollState.ScrollTo(0, nextY)
							ext.savedScrollY = nextY
							ext.lastObservedY = nextY
						}
						return keepGoing
					})
					if !ext.scroller.active {
						scrollLoop.Stop()
					}
				}
				s.gemMountWorklogPin(ext.scrollState)
				// Immediate user-upward-scroll yield anywhere across the full ScrollView width
				// (returns false so the ScrollView still processes the gesture natively).
				sv.OnScroll(func(ev ui.ScrollEvent) bool {
					// The reader's wheel owns the scroll: a pinned worklog header lets go.
					uxGems(s).wlPin.cancel()
					if ext.scroller != nil && ext.scroller.OnUserWheel(ev.DY) {
						ext.stickToBottom = false
						ext.forceScroll = false
						uxGems(s).wbUnseen.sync(false, s.chat.msgs)
						if scrollLoop != nil {
							scrollLoop.Stop()
						}
					}
					return false
				})
				var inner ui.Element
				var turnCount int
				sv.Children(func() {
					inner = ui.Column().Style(
						style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
						style.Padding(20, 44, 44, 44), style.When(narrow.Get, style.Padding(16, 16, 28, 16)), style.Gap(24),
					)
					inner.Children(func() {
						if len(s.chat.msgs) == 0 && len(s.sessionBotPills(s.activeSession())) == 0 {
							ext.turnEls = map[int]ui.Element{}
							s.consoleWbEmptyState()
						} else {
							_, turnCount = s.consoleWbTimeline()
						}
						s.renderMediaTail()
						// Reactive live execution strip (subscribes ONLY to streamBusySig — 0 full rebuilds)
						busySig := s.streamBusySig()
						ui.Show(func() bool {
							_ = busySig.Get()
							if !s.chat.running {
								return false
							}
							return !s.hasActiveStreamingText() || strings.TrimSpace(s.chat.tool) != ""
						}, func() {
							rowEl := ui.Row().Key("wb-live").Style(
								style.Gap(8), style.Align(style.Center), style.Padding(2, 0), style.Overflow(style.Clip),
								style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 6})),
								style.Exit(style.Opacity(0), style.Height(0)),
								ui.Animate(&ui.Transition{
									Pose:         true,
									Opacity:      true,
									Height:       true,
									Animation:    curve(curveOut, 200),
									ExitDuration: 200 * time.Millisecond,
									ExitEase:     curveOut,
								}),
							)
							rowEl.Children(func() {
								theme.Mark(4.5, false, ui.Current().Now())
								s.streamStatusLabel(func() string {
									_ = busySig.Get()
									if !s.chat.running {
										return ""
									}
									lbl := s.tr("执行中…", "Working…")
									if strings.TrimSpace(s.chat.tool) != "" {
										lbl = s.chat.tool
									}
									ts := s.streamTurnStart()
									if ts.IsZero() {
										ts = s.turnStart
									}
									if !ts.IsZero() {
										lbl += " · " + fmtWbDuration(time.Since(ts))
									}
									return lbl
								}, style.Of(style.Font(mono), style.FontSize(12.5)), theme.Ink3)
							})
						})
					})
				})

				svSz := sv.Size()
				inSz := inner.Size()
				wbMsgCount := len(s.chat.msgs)
				totalTurns := turnCount
				if sig := ext.activeTurnSig; sig != nil && (sig.Peek() <= 0 || sig.Peek() > totalTurns) {
					ext.activeTurnSig = nil
				}
				syncActiveTurn := func(y, maxY float32) {
					if totalTurns <= 0 {
						return
					}
					sig := s.wbEnsureActiveTurnSig(totalTurns)
					next := totalTurns
					if maxY <= 0 {
						if ext.focusedTurnIdx > 0 && ext.focusedTurnIdx <= totalTurns {
							next = ext.focusedTurnIdx
						} else {
							next = totalTurns
						}
					} else if y <= 2 {
						next = 1
					} else if y >= maxY-12 || (ext.stickToBottom && ext.scroller != nil && ext.scroller.active) {
						next = totalTurns
					} else {
						svRect := sv.Bounds()
						if svRect.H > 0 && len(ext.turnEls) > 0 {
							baseline := svRect.Y + svRect.H*0.28
							found := 1
							measured := false
							for t := 1; t <= totalTurns; t++ {
								el, ok := ext.turnEls[t]
								if !ok || !el.Valid() {
									continue
								}
								eb := el.Bounds()
								if eb.W == 0 && eb.H == 0 {
									continue
								}
								measured = true
								if eb.Y <= baseline {
									found = t
								} else {
									break
								}
							}
							if measured {
								next = found
							} else {
								ratio := y / maxY
								next = 1 + int(math.Round(float64(ratio)*float64(totalTurns-1)))
							}
						} else {
							ratio := y / maxY
							next = 1 + int(math.Round(float64(ratio)*float64(totalTurns-1)))
						}
					}
					if next < 1 {
						next = 1
					}
					if next > totalTurns {
						next = totalTurns
					}
					if sig.Peek() != next {
						sig.Set(next)
					}
				}

				// Yield auto-scroll immediately on genuine user upward scroll (wheel,
				// scrollbar drag, PageUp, or programmatic upward jump) — never while
				// restoring a freshly mounted ScrollView or on a transient y=0 frame.
				type scrollPosition struct{ y, maxY float32 }
				ui.Watch(func() scrollPosition {
					return scrollPosition{ext.scrollState.Y(), ext.scrollState.MaxY()}
				}, func(pos, _ scrollPosition) {
					y, maxY := pos.y, pos.maxY
					ext.lastScrollMaxY = maxY
					if maxY <= 0 {
						ext.stickToBottom = true
						ext.savedScrollY = 0
						ext.lastObservedY = 0
						ext.scroller.Reset(true, 0)
						if scrollLoop != nil {
							scrollLoop.Stop()
						}
						syncActiveTurn(0, 0)
						return
					}
					if ext.restoringScroll {
						return
					}
					if y == 0 && ext.lastObservedY > 80 && ext.stickToBottom {
						ext.scrollState.ScrollTo(0, maxY)
						ext.scroller.currentY = maxY
						ext.scroller.lastWrittenY = maxY
						syncActiveTurn(maxY, maxY)
						return
					}
					ext.scroller.following = ext.stickToBottom
					if !ext.forceScroll {
						if paused := ext.scroller.ObservePosition(y, maxY, ext.lastObservedY); paused {
							ext.stickToBottom = false
							ext.forceScroll = false
							if scrollLoop != nil {
								scrollLoop.Stop()
							}
						} else {
							ext.stickToBottom = ext.scroller.following
						}
					} else {
						ext.scroller.currentY = y
					}
					uxGems(s).wbUnseen.sync(ext.stickToBottom, s.chat.msgs)
					ext.savedScrollY = y
					ext.lastObservedY = y
					syncActiveTurn(y, maxY)
				})

				// Drive continuous rAF exponential-damping auto-follow, splitter-resize
				// scroll anchoring, and Turn Minimap jumps via persistent ScrollState.
				type scrollMetrics struct{ viewportW, viewportH, contentH float32 }
				var followTarget scrollFollowTarget
				var prevViewportW, prevMaxY float32
				ui.Watch(func() scrollMetrics {
					svs := svSz.Get()
					return scrollMetrics{svs.Width, svs.Height, inSz.Get().Height}
				}, func(m, _ scrollMetrics) {
					sw, sh, ih := m.viewportW, m.viewportH, m.contentH
					if sh <= 0 {
						// Wait for layout pass — NEVER clear ext.pendingScrollTurn before layout!
						return
					}
					maxY, targetChanged := followTarget.update(ih, sh)
					widthChanged := prevViewportW > 0 && sw > 0 && math.Abs(float64(sw-prevViewportW)) > 1.0
					oldMaxY := prevMaxY
					prevViewportW = sw
					prevMaxY = maxY
					if ext.pendingScrollTurn > 0 {
						pt := ext.pendingScrollTurn
						ext.pendingScrollTurn = 0
						ext.stickToBottom = pt >= totalTurns
						ext.lastMsgCount = wbMsgCount
						ext.lastScrollMaxY = maxY
						ext.restoringScroll = false
						ext.forceScroll = false
						if scrollLoop != nil {
							scrollLoop.Stop()
						}
						if totalTurns > 0 {
							s.wbEnsureActiveTurnSig(totalTurns).Set(min(max(pt, 1), totalTurns))
						}
						if el, ok := ext.turnEls[pt]; ok && el.Valid() && !el.Bounds().Empty() && pt > 1 {
							ext.scroller.Reset(ext.stickToBottom, ext.scrollState.Y())
							anim := ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut}
							el.ScrollIntoView(ui.ScrollIntoViewOptions{
								Align:     style.Start,
								Animation: &anim,
							})
							return
						}
						targetY := float32(0)
						if totalTurns <= 1 || pt <= 1 {
							targetY = 0
						} else if pt >= totalTurns {
							targetY = maxY
						} else {
							targetY = float32(pt-1) / float32(totalTurns-1) * maxY
						}
						ext.savedScrollY = targetY
						ext.lastObservedY = targetY
						ext.scroller.Reset(ext.stickToBottom, targetY)
						if s.panel == nil {
							ext.scrollState.ScrollTo(0, targetY)
						} else {
							ext.scrollState.ScrollTo(0, targetY, ui.Animation{
								Duration: 220 * time.Millisecond,
								Ease:     ui.EaseOut,
							})
						}
						return
					}
					if ih <= sh {
						ext.lastMsgCount = wbMsgCount
						ext.forceScroll = false
						ext.restoringScroll = false
						ext.savedScrollY = 0
						ext.lastObservedY = 0
						ext.scroller.Reset(true, 0)
						if scrollLoop != nil {
							scrollLoop.Stop()
						}
						syncActiveTurn(0, 0)
						return
					}
					targetBottom := maxY
					if ext.restoringScroll {
						restoreY := targetBottom
						if !ext.stickToBottom && !ext.forceScroll {
							restoreY = min(ext.savedScrollY, targetBottom)
						} else if s.panel != nil && !sessSwitched && (s.chat.running || justFinishedTurn) && ext.savedScrollY > 0 && ext.savedScrollY < targetBottom {
							// Preserve current scroll offset across mid-stream & TurnDone rebuilds and glide smoothly via rAF.
							restoreY = ext.savedScrollY
						}
						ext.scrollState.ScrollTo(0, restoreY)
						ext.lastMsgCount = wbMsgCount
						ext.savedScrollY = restoreY
						ext.lastObservedY = restoreY
						ext.lastScrollMaxY = targetBottom
						ext.restoringScroll = false
						forced := ext.forceScroll
						ext.forceScroll = false
						ext.scroller.Reset(ext.stickToBottom || forced, restoreY)
						syncActiveTurn(restoreY, targetBottom)
						if s.panel != nil && (s.chat.running || justFinishedTurn || forced) && (ext.stickToBottom || forced) && targetBottom > restoreY+wbScrollSnapEpsilon {
							if ext.scroller.SetTarget(targetBottom) && scrollLoop != nil {
								scrollLoop.Start()
							}
						}
						return
					}
					// When dragging the left/right splitter changes center width while scrolled up,
					// preserve relative reading position across line re-wrapping so the current
					// turn stays inside the viewport instead of drifting off-screen.
					if widthChanged && oldMaxY > 0 && targetBottom > 0 {
						if ext.stickToBottom {
							ext.scrollState.ScrollTo(0, targetBottom)
							ext.savedScrollY = targetBottom
							ext.lastObservedY = targetBottom
							ext.scroller.Reset(true, targetBottom)
							syncActiveTurn(targetBottom, targetBottom)
							return
						}
						curY := ext.scrollState.Y()
						ratio := max(float32(0), min(float32(1), curY/oldMaxY))
						anchoredY := min(targetBottom, ratio*targetBottom)
						ext.scrollState.ScrollTo(0, anchoredY)
						ext.savedScrollY = anchoredY
						ext.lastObservedY = anchoredY
						ext.scroller.Reset(false, anchoredY)
						syncActiveTurn(anchoredY, targetBottom)
						return
					}
					newMsg := wbMsgCount > ext.lastMsgCount
					forced := ext.forceScroll
					if targetChanged || newMsg || forced {
						ext.lastMsgCount = wbMsgCount
						ext.forceScroll = false
						if !ext.stickToBottom && !forced {
							syncActiveTurn(ext.scrollState.Y(), targetBottom)
							return
						}
						if forced {
							ext.stickToBottom = true
							ext.scroller.ReEngage(ext.scrollState.Y(), targetBottom)
						} else {
							ext.scroller.following = true
						}
						if s.panel == nil {
							ext.scrollState.ScrollTo(0, targetBottom)
							ext.savedScrollY = targetBottom
							ext.scroller.Reset(true, targetBottom)
							syncActiveTurn(targetBottom, targetBottom)
							return
						}
						if ext.scroller.SetTarget(targetBottom) && scrollLoop != nil {
							scrollLoop.Start()
						}
					}
				})

				// Right-edge vertically-centered quiet Turn Minimap rail + solid hover catalog
				if totalTurns > 1 {
					s.consoleWbTurnMinimap(sv, svSz, scrollLoop)
				}
				// Emergent 3-state floating Scroll-to-Bottom pill
				s.renderFloatingScrollPill("c-wb-scroll-pill", ext.scrollState, func() int {
					return uxGems(s).wbUnseen.count(s.chat.msgs)
				}, func() {
					ext.stickToBottom = true
					ext.forceScroll = true
					maxY := max(0, ext.scrollState.MaxY())
					if ext.scroller != nil {
						ext.scroller.ReEngage(ext.scrollState.Y(), maxY)
					}
					ext.scrollState.ScrollTo(0, maxY, ui.Animation{
						Spring: ui.SpringOptions{Duration: 260 * time.Millisecond, Bounce: 0},
					})
				})
			})

			// 4. Floating T3 Translucent Composer
			composer := s.consoleWbComposer(inSig, focusSig, narrow)

			// 4b. Absolute-positioned Floating Model, Context & Slash Popovers (NEVER squash ScrollView or collide with Terminal Drawer!)
			if ext.ctxPickerOpen || ext.modelPopOpen || ext.slashPopOpen {
				mLbl, tLbl := s.wbEffectiveModelThinking(rec)
				pop := wbPopoverLayout{stage: mainSize, composer: composer.Size(), terminal: s.console.wbTermOpen, chips: len(ext.chips) > 0}
				ui.Box().Key("c-wb-pop-scrim").Style(
					style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(pop.bottom),
					style.Background(style.Transparent), style.ZIndex(39),
				).OnClick(func() {
					ext.modelPopOpen = false
					ext.ctxPickerOpen = false
					ext.ctxAutoOpened = false
					ext.slashPopOpen = false
					ext.slashAutoOpened = false
					s.invalidate()
				})
				if ext.ctxPickerOpen {
					s.consoleWbContextPicker(pop)
				}
				if ext.slashPopOpen {
					s.consoleWbSlashPopover(inSig, pop)
				}
				if ext.modelPopOpen {
					s.consoleWbModelPopover(mLbl, tLbl, pop)
				}
			}

			// 5. Rewind Confirmation Modal overlay
			if ext.rewindModalOpen {
				s.consoleWbRewindModal()
			}

			// 7. Add Workbench Script Modal overlay
			if ext.scriptModalOpen {
				s.consoleWbScriptModal()
			}
		})

	})
}

// ---------------------------------------------------------------------------
// 1. Turn Minimap (Quiet Vertically-Centered Right Rail + Solid Hover Catalog)
// ---------------------------------------------------------------------------

type wbMinimapTick struct {
	turnIdx       int
	isUser        bool
	label         string
	promptPreview string
	timestamp     string
}

func (s *Shell) wbCollectMinimapTicks() (ticks []wbMinimapTick, totalTurns int) {
	turnSeq := 0
	for _, m := range s.chat.msgs {
		if m == nil || m.role != roleUser {
			continue
		}
		turnSeq++
		cleaned := strings.Join(strings.Fields(m.text), " ")
		if cleaned == "" {
			cleaned = fmt.Sprintf(s.tr("第 %d 轮", "Turn #%d"), turnSeq)
		}
		ticks = append(ticks, wbMinimapTick{
			turnIdx:       turnSeq,
			isUser:        true,
			label:         fmt.Sprintf("Turn #%d", turnSeq),
			promptPreview: truncateRunes(cleaned, 32, "…"),
			timestamp:     s.wbMsgTimestamp(m),
		})
	}
	return ticks, turnSeq
}

func wbSampleMinimapTicks(ticks []wbMinimapTick) []wbMinimapTick {
	const maxDirect = 24
	const maxSampled = 20
	if len(ticks) <= maxDirect {
		return ticks
	}
	out := make([]wbMinimapTick, 0, maxSampled)
	lastIdx := -1
	for i := 0; i < maxSampled; i++ {
		idx := int(math.Round(float64(i) * float64(len(ticks)-1) / float64(maxSampled-1)))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(ticks) {
			idx = len(ticks) - 1
		}
		if idx != lastIdx {
			out = append(out, ticks[idx])
			lastIdx = idx
		}
	}
	return out
}

func wbNearestVisibleTurn(visible []wbMinimapTick, activeTurn int) int {
	if len(visible) == 0 {
		return 0
	}
	best := visible[0].turnIdx
	bestDist := activeTurn - best
	if bestDist < 0 {
		bestDist = -bestDist
	}
	for _, tk := range visible[1:] {
		d := activeTurn - tk.turnIdx
		if d < 0 {
			d = -d
		}
		if d < bestDist {
			bestDist = d
			best = tk.turnIdx
		}
	}
	return best
}

func (s *Shell) consoleWbTurnMinimap(sv ui.Element, svSz ui.Reader[ui.Size], scrollLoop *ui.FrameLoop) {
	ext := wbExt(s)
	accent := s.consoleAccent()
	ticks, totalTurns := s.wbCollectMinimapTicks()
	if totalTurns <= 1 {
		return
	}
	activeSig := s.wbEnsureActiveTurnSig(totalTurns)
	hoverSig := s.wbEnsureMinimapHoverSig()
	visible := wbSampleMinimapTicks(ticks)

	jumpToTurn := func(turnIdx int) {
		if turnIdx < 1 {
			turnIdx = 1
		}
		if turnIdx > totalTurns {
			turnIdx = totalTurns
		}
		s.fireMinimapRatchetHaptic(turnIdx, totalTurns)
		s.wbSetFocusedTurn(turnIdx)
		ext.stickToBottom = turnIdx >= totalTurns
		ext.forceScroll = false
		ext.restoringScroll = false
		if scrollLoop != nil {
			scrollLoop.Stop()
		}
		if ext.scroller != nil {
			ext.scroller.following = ext.stickToBottom
		}
		activeSig.Set(turnIdx)

		anim := ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut}
		if el, ok := ext.turnEls[turnIdx]; ok && el.Valid() && !el.Bounds().Empty() {
			ext.pendingScrollTurn = 0
			if turnIdx == 1 {
				svRect := sv.Bounds()
				elContentY := el.Bounds().Y - svRect.Y + ext.scrollState.Y()
				if svRect.H > 0 && elContentY <= 36 {
					ext.savedScrollY = 0
					ext.lastObservedY = 0
					if ext.scroller != nil {
						ext.scroller.Reset(false, 0)
					}
					ext.scrollState.ScrollTo(0, 0, anim)
					return
				}
			}
			el.ScrollIntoView(ui.ScrollIntoViewOptions{
				Align:     style.Start,
				Animation: &anim,
			})
			return
		}
		ext.pendingScrollTurn = turnIdx
		s.invalidate()
	}

	jumpToTop := func() {
		s.wbSetFocusedTurn(1)
		ext.stickToBottom = false
		ext.forceScroll = false
		ext.restoringScroll = false
		ext.pendingScrollTurn = 0
		if scrollLoop != nil {
			scrollLoop.Stop()
		}
		ext.savedScrollY = 0
		ext.lastObservedY = 0
		if ext.scroller != nil {
			ext.scroller.Reset(false, 0)
		}
		activeSig.Set(1)
		ext.scrollState.ScrollTo(0, 0, ui.Animation{
			Duration: 220 * time.Millisecond,
			Ease:     ui.EaseOut,
		})
	}

	jumpToLatest := func() {
		s.wbSetFocusedTurn(0)
		ext.stickToBottom = true
		ext.forceScroll = false
		ext.restoringScroll = false
		ext.pendingScrollTurn = 0
		if scrollLoop != nil {
			scrollLoop.Stop()
		}
		curY := ext.scrollState.Y()
		maxY := ext.scrollState.MaxY()
		if maxY < 0 {
			maxY = 0
		}
		ext.lastObservedY = curY
		ext.savedScrollY = maxY
		if ext.scroller != nil {
			ext.scroller.Reset(true, curY)
		}
		activeSig.Set(totalTurns)
		ext.scrollState.ScrollTo(0, maxY, ui.Animation{
			Duration: 220 * time.Millisecond,
			Ease:     ui.EaseOut,
		})
	}

	ui.Show(func() bool {
		if svSz == nil {
			return s.panel == nil
		}
		w := svSz.Get().Width
		if s.panel != nil {
			return w >= 820
		}
		return w == 0 || w >= 820
	}, func() {
		ui.Column().Key("c-wb-minimap-wrap").PassThrough(true).Style(
			style.Position(style.Absolute),
			style.Top(0), style.Bottom(0), style.Right(16),
			style.Justify(style.Center), style.Align(style.End),
			style.ZIndex(18),
		).Children(func() {
			ui.Row().Key("c-wb-minimap").Style(
				style.Align(style.Center),
				style.Background(style.Transparent),
			).OnHover(func(in bool) {
				s.wbSetMinimapHover(in)
			}).Children(func() {
				// Expanded solid catalog card + 6px transparent hover bridge
				ui.Show(hoverSig, func() {
					ui.Row().Key("c-wb-minimap-pop").Style(
						style.Align(style.Stretch), style.NoShrink(true),
					).Children(func() {
						ui.Column().Key("c-wb-minimap-card").Style(
							style.Width(256), style.MaxHeight(340),
							style.Padding(6), style.Radius(14),
							style.Background(theme.SurfaceContainer),
							style.BorderWidth(1), style.BorderColor(theme.Outline),
							style.Shadow(theme.PopShadow),
							style.Gap(4), style.Overflow(style.Clip),
							style.NoShrink(true),
						).Children(func() {
							// Fixed top bar: reactive "轮次 X / Y" + "顶部" / "最新" quick buttons
							ui.Row().Key("c-wb-minimap-head").Style(
								style.Width(style.Fill), style.Align(style.Center),
								style.Padding(4, 6), style.Gap(4), style.NoShrink(true),
							).Children(func() {
								ui.Text(func() string {
									cur := activeSig.Get()
									if cur <= 0 || cur > totalTurns {
										cur = totalTurns
									}
									return fmt.Sprintf(s.tr("轮次 %d / %d", "Turn %d / %d"), cur, totalTurns)
								}).Style(
									style.Font(mono), style.FontSize(11), style.FontWeight(500),
									style.FontFeatures("tnum"), style.TextColor(theme.Ink2),
									style.SingleLine(true),
								)
								ui.Spacer()
								quickBtn := func(key, lbl string, fn func()) {
									ui.Box().Key(key).Style(
										style.Padding(3, 7), style.Radius(7),
										style.Background(style.Transparent),
										style.Hover(style.Background(theme.SurfaceHigh)),
										style.Cursor(style.CursorPointer), style.NoShrink(true),
									).Role(ui.RoleButton).Label(lbl).Children(func() {
										ui.Text(lbl).Style(
											style.FontSize(11), style.FontWeight(500),
											style.TextColor(theme.Ink2), style.SingleLine(true),
										)
									}).OnClick(fn)
								}
								quickBtn("wb-mm-top", s.tr("顶部", "Top"), jumpToTop)
								quickBtn("wb-mm-latest", s.tr("最新", "Latest"), jumpToLatest)
							})

							ui.Box().Style(
								style.Width(style.Fill), style.Height(1),
								style.Background(theme.Line.Alpha(0.75)), style.NoShrink(true),
							)

							// Complete list of all turns inside scrollable body
							ui.ScrollView().Key("c-wb-minimap-list").Style(
								style.Width(style.Fill), style.MaxHeight(284), style.Shrink(1),
							).Children(func() {
								ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
									for _, tk := range ticks {
										tk := tk
										ui.Row().Key(fmt.Sprintf("wb-mmc-%d", tk.turnIdx)).Style(
											style.Width(style.Fill), style.Padding(6, 8), style.Radius(8),
											style.Gap(8), style.Align(style.Center),
											style.Hover(style.Background(theme.SurfaceHigh)),
											style.Cursor(style.CursorPointer),
											style.Dynamic(func() style.Attr {
												if activeSig.Get() == tk.turnIdx {
													return style.Background(theme.SurfaceHigh)
												}
												return style.Background(style.Transparent)
											}),
										).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("跳转到轮次 #%d：%s", "Jump to turn #%d: %s"), tk.turnIdx, tk.promptPreview)).Children(func() {
											ui.Text(fmt.Sprintf("%02d", tk.turnIdx)).Style(
												style.Font(mono), style.FontSize(11), style.FontWeight(500),
												style.FontFeatures("tnum"), style.NoShrink(true),
												style.Dynamic(func() style.Attr {
													if activeSig.Get() == tk.turnIdx {
														return style.TextColor(accent.Primary)
													}
													return style.TextColor(theme.Ink3)
												}),
											)
											ui.Text(tk.promptPreview).Style(
												style.FontSize(12.5), style.Grow(1), style.MinWidth(0),
												style.SingleLine(true),
												style.Dynamic(func() style.Attr {
													if activeSig.Get() == tk.turnIdx {
														return style.Of(style.FontWeight(500), style.TextColor(theme.Ink))
													}
													return style.Of(style.FontWeight(400), style.TextColor(theme.Ink2))
												}),
											)
										}).OnClick(func() {
											jumpToTurn(tk.turnIdx)
										})
									}
								})
							})
						})

						// 6px transparent bridge to prevent hover drop between rail and card
						ui.Box().Key("c-wb-minimap-bridge").Style(
							style.Width(6), style.Background(style.Transparent), style.NoShrink(true),
						)
					})
				})

				// Quiet rail: Width(28) transparent hit zone with compact centered dash array
				ui.Column().Key("c-wb-minimap-rail").Style(
					style.Width(28), style.Padding(8, 0),
					style.Align(style.End), style.Justify(style.Center),
					style.Gap(2), style.Background(style.Transparent),
					style.NoShrink(true),
				).Children(func() {
					for _, tk := range visible {
						tk := tk
						ui.Row().Key(fmt.Sprintf("wb-mm-%d", tk.turnIdx)).Style(
							style.Width(style.Fill), style.Justify(style.End), style.Align(style.Center),
							style.Padding(3, 4), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(fmt.Sprintf("Turn #%d", tk.turnIdx)).Tooltip(fmt.Sprintf("#%d · %s", tk.turnIdx, tk.promptPreview)).Children(func() {
							ui.Box().Style(
								style.Radius(999),
								style.Dynamic(func() style.Attr {
									if wbNearestVisibleTurn(visible, activeSig.Get()) == tk.turnIdx {
										return style.Of(
											style.Width(16), style.Height(2.5),
											style.Background(accent.Primary),
										)
									}
									return style.Of(
										style.Width(8), style.Height(2),
										style.Background(theme.Ink3.Alpha(0.24)),
									)
								}),
							)
						}).OnClick(func() {
							jumpToTurn(tk.turnIdx)
						})
					}
				})
			})
		})
	})
}

// ---------------------------------------------------------------------------
// Empty State (fixes wbe-2 bug: opens Right Surface instead of s.send(""))
// ---------------------------------------------------------------------------

func (s *Shell) consoleWbEmptyState() {
	ui.Column().Key("wb-empty").Style(style.Padding(44, 16, 16, 16), style.Align(style.Center), style.Gap(10)).Children(func() {
		ui.Text(s.tr("极简工作台 · T3 无框执行流", "Workbench · Borderless Execution Flow")).Style(
			style.Font(theme.Display), style.FontSize(18), style.FontWeight(600), style.TextColor(theme.Ink),
		)
		ui.Text(s.tr("直连本地 pi-go 引擎：无框工具调用展开、实时文件浏览、Git Diff 审阅与终端执行轨迹。", "Powered by live pi-go: borderless inline tool logs, workspace files, Git Diff & execution trace.")).Style(
			style.FontSize(12.5), style.TextColor(theme.Ink2),
		)
		ui.Row().Style(style.Gap(8), style.Margin(8, 0, 0, 0)).Children(func() {
			ui.Box().Key("wbe-1").Style(
				style.Padding(7, 13), style.Radius(10),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("扫描当前工作区项目与文件", "Inspect workspace projects")).Children(func() {
				ui.Text(s.tr("扫描当前工作区项目与文件", "Inspect workspace projects")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				s.wbSendWithChips(s.tr("帮我列出当前工作区的所有项目和近期待办，给出下一步执行建议。", "List my workspace projects and open todos, then suggest next steps."))
			})

			ui.Box().Key("wbe-2").Style(
				style.Padding(7, 13), style.Radius(10),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("打开右侧 Diff / 文件面板", "Open Right Surface")).Children(func() {
				ui.Text(s.tr("打开右侧 Diff / 文件面板", "Open Right Surface")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				s.console.wbRightOpen = true
				s.console.wbDetailsOpen = false
				s.console.sideTaskPaneOpen = false
				s.console.wbRightTab = "diff"
				s.refreshWorkbenchDiff()
				s.invalidate()
			})
		})
	})
}

// ---------------------------------------------------------------------------
// 4 & 5. Borderless Timeline: Worklog + Per-Turn Actions + Settled Bar
// ---------------------------------------------------------------------------

func fmtWbDuration(d time.Duration) string {
	if d <= 0 {
		return "<1s"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	// From a minute on the seconds are padded, so the clock keeps its
	// width as it counts ("3m 05s", never "3m 5s" then "3m 10s").
	return fmtElapsed(d)
}

// worklogPhase is the live worklog's phase word, from the step still
// running: thinking, exploring (reading, searching), making (writing,
// editing) or running (a command, any other tool, or between steps).
func worklogPhase(zh bool, steps []stepItem) string {
	pick := func(cn, en string) string {
		if zh {
			return cn
		}
		return en
	}
	for i := len(steps) - 1; i >= 0; i-- {
		st := steps[i]
		if st.done {
			continue
		}
		switch {
		case isThinkStep(st):
			return pick("思考中", "Thinking")
		case isCmdStep(st):
			return pick("执行中", "Running")
		case isReadLikeStep(st):
			return pick("探索中", "Exploring")
		case isMakeStep(st):
			return pick("制作中", "Making")
		}
		break
	}
	return pick("执行中", "Running")
}

// isMakeStep reports a step that writes: an edit, a file written, a card
// or an item made.
func isMakeStep(st stepItem) bool {
	t := normalizedToolName(st.tool)
	return t == "edit" || t == "write" || t == "show_card" || strings.HasSuffix(t, "_add") ||
		strings.HasSuffix(t, "_create") || strings.HasSuffix(t, "_update") || strings.HasPrefix(t, "write_")
}

// worklogToolCount is how many of a worklog's steps used a tool (the
// thinking between them is not one).
func worklogToolCount(steps []stepItem) int {
	n := 0
	for _, st := range steps {
		if !isThinkStep(st) {
			n++
		}
	}
	return n
}

// worklogHeaderLabel is the worklog header's one quiet line. Live it is
// the phase and the elapsed clock; folded at the turn's end it sums up
// ("3 tools used · Worked for 3m 05s"); open it is only the time, since
// the steps are right below.
func worklogHeaderLabel(zh, live, open bool, steps []stepItem, elapsed string) string {
	if live {
		phase := worklogPhase(zh, steps)
		switch {
		case len(steps) == 0:
			return phase + " " + elapsed
		case zh:
			return fmt.Sprintf("%s %s · %d 步", phase, elapsed, len(steps))
		}
		return fmt.Sprintf("%s %s · %s", phase, elapsed, enCount(len(steps), "step", "steps"))
	}
	if open {
		if zh {
			return "执行用时 " + elapsed
		}
		return "Worked for " + elapsed
	}
	if zh {
		return fmt.Sprintf("执行用时 %s · %d 步", elapsed, len(steps))
	}
	if n := worklogToolCount(steps); n > 0 {
		return fmt.Sprintf("%s used · Worked for %s", enCount(n, "tool", "tools"), elapsed)
	}
	return "Worked for " + elapsed
}

func enCount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func isThinkStep(st stepItem) bool {
	return st.kind == "think" || st.phase == "thinking" || st.tool == "reasoning"
}

func isCmdStep(st stepItem) bool {
	if st.kind == "cmd" {
		return true
	}
	low := strings.ToLower(st.tool)
	if idx := strings.LastIndex(low, "__"); idx >= 0 {
		low = low[idx+2:]
	}
	switch low {
	case "bash", "run_cmd", "shell", "exec", "terminal":
		return true
	}
	return false
}

func isReadLikeStep(st stepItem) bool {
	if isThinkStep(st) || isCmdStep(st) {
		return false
	}
	base := strings.ToLower(strings.TrimSpace(normalizedToolName(st.tool)))
	// Exclude domain/app/memory/calculation tools that contain words like "list" or "read"
	// so todo_list, memory_read, quick_calc, etc. are NEVER misclassified as file reads.
	for _, nonFilePrefix := range []string{
		"todo", "memory", "quick_calc", "calc", "calendar", "inbox", "ideas",
		"schedule", "bg_task", "plugin", "a2a", "show_card", "show_chips",
		"web_search", "web_fetch", "mail", "feishu",
	} {
		if base == nonFilePrefix || strings.HasPrefix(base, nonFilePrefix+"_") || strings.HasPrefix(base, nonFilePrefix+"-") {
			return false
		}
	}
	switch base {
	case "read", "read_file", "view_file", "cat", "ls", "list_dir", "list_files",
		"find_files", "find", "grep", "ripgrep", "glob", "search_files", "workspace_files":
		return true
	}
	if base != "" {
		return false
	}
	return st.kind == "read"
}

func (s *Shell) wbFindTraceTurn(turnID int) *traceTurn {
	if turnID > 0 {
		if t := s.turnByID(turnID); t != nil {
			return t
		}
	}
	return nil
}

func (s *Shell) wbStepsFromTrace(turnID int) []stepItem {
	t := s.wbFindTraceTurn(turnID)
	if t == nil {
		return nil
	}
	var out []stepItem
	for _, ev := range t.events {
		switch ev.kind {
		case evThink:
			txt := strings.TrimSpace(ev.text)
			if txt == "" {
				continue
			}
			ex := thinkingOneLineSummary(txt)
			out = append(out, stepItem{
				kind:      "think",
				tool:      "reasoning",
				phase:     "thinking",
				label:     ex,
				doneL:     ex,
				text:      txt,
				startedAt: ev.start,
				dur:       ev.dur,
				done:      ev.status != stRun,
			})
		case evTool:
			if normalizedToolName(ev.name) == "show_chips" {
				continue
			}
			phase, lbl := s.classifyToolPhase(ev.name)
			st := buildRichToolStep(ev.name, ev.toolID, ev.args, phase, lbl, ev.start)
			st.result = ev.result
			st.dur = ev.dur
			st.done = ev.status != stRun
			st.isErr = ev.status == stErr
			out = append(out, st)
		}
	}
	return out
}

func (s *Shell) wbTurnDurationStr(turnID int, msgElapsed time.Duration, steps []stepItem) string {
	if msgElapsed > 0 {
		return fmtWbDuration(msgElapsed)
	}
	if t := s.wbFindTraceTurn(turnID); t != nil {
		if t.total > 0 {
			return fmtWbDuration(t.total)
		}
		if !t.done && !t.start.IsZero() {
			return fmtWbDuration(time.Since(t.start))
		}
		var sum time.Duration
		for _, ev := range t.events {
			sum += ev.dur
		}
		if sum > 0 {
			return fmtWbDuration(sum)
		}
	}
	if s.chat.running && !s.turnStart.IsZero() {
		return fmtWbDuration(time.Since(s.turnStart))
	}
	var sum time.Duration
	for _, st := range steps {
		sum += st.dur
		if !st.done {
			if !st.startedAt.IsZero() {
				return fmtWbDuration(time.Since(st.startedAt))
			}
			return s.tr("进行中", "running")
		}
	}
	if sum > 0 {
		return fmtWbDuration(sum)
	}
	return "<1s"
}

func (s *Shell) wbMatchTraceEvent(turnID int, st stepItem, stepIdx int) *traceEvent {
	t := s.wbFindTraceTurn(turnID)
	if t == nil {
		return nil
	}
	var toolEvs []*traceEvent
	for _, ev := range t.events {
		if ev.kind == evTool || ev.kind == evThink {
			toolEvs = append(toolEvs, ev)
		}
	}
	if st.toolID != "" {
		for _, ev := range toolEvs {
			if ev.toolID == st.toolID {
				return ev
			}
		}
	}
	stBase := normalizedToolName(st.tool)
	if stepIdx >= 0 && stepIdx < len(toolEvs) && (toolEvs[stepIdx].name == st.tool || (stBase != "" && normalizedToolName(toolEvs[stepIdx].name) == stBase) || st.tool == "") {
		return toolEvs[stepIdx]
	}
	for _, ev := range toolEvs {
		if st.tool != "" && (ev.name == st.tool || (stBase != "" && normalizedToolName(ev.name) == stBase)) {
			return ev
		}
	}
	if stepIdx >= 0 && stepIdx < len(toolEvs) {
		return toolEvs[stepIdx]
	}
	return nil
}

func (s *Shell) wbMsgTimestamp(m *message) string {
	now := s.wbNow()
	var ts time.Time
	if m != nil {
		if t := s.wbFindTraceTurn(m.turn); t != nil && !t.start.IsZero() {
			ts = t.start
		} else if !m.createdAt.IsZero() {
			ts = m.createdAt
		}
	}
	if ts.IsZero() {
		ts = now
	}
	if ts.Year() == now.Year() && ts.YearDay() == now.YearDay() {
		return s.tr("今天 ", "Today ") + ts.Format("15:04")
	}
	return ts.Format("01/02 15:04")
}

func compactThinkBody(raw string) string {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	var out []string
	blank := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			if !blank && len(out) > 0 {
				blank = true
			}
			continue
		}
		if blank {
			out = append(out, "")
			blank = false
		}
		out = append(out, t)
	}
	res := strings.Join(out, "\n")
	return truncateRunes(res, 2200, "\n…")
}

func (s *Shell) wbWorklogSummary(steps []stepItem) (summary string, ico *ui.SVG) {
	thinkCount, cmdCount, readCount, otherCount := 0, 0, 0, 0
	for _, st := range steps {
		switch {
		case isThinkStep(st):
			thinkCount++
		case isReadLikeStep(st):
			readCount++
		case isCmdStep(st):
			cmdCount++
		default:
			otherCount++
		}
	}
	if cmdCount == 0 && readCount == 0 && otherCount == 0 && thinkCount > 0 {
		return fmt.Sprintf(s.tr("深度思考 · %d 段推理过程", "Thought through %d reasoning blocks"), thinkCount), iconThink
	}
	if cmdCount > 0 || readCount > 0 {
		var base string
		switch {
		case cmdCount > 0 && readCount > 0:
			base = fmt.Sprintf(s.tr("执行了 %d 条命令，读取了 %d 个文件", "Ran %d commands, read %d files"), cmdCount, readCount)
		case cmdCount > 0:
			base = fmt.Sprintf(s.tr("执行了 %d 条命令", "Ran %d commands"), cmdCount)
		default:
			base = fmt.Sprintf(s.tr("读取了 %d 个文件", "Read %d files"), readCount)
		}
		var extras []string
		if otherCount > 0 {
			extras = append(extras, fmt.Sprintf(s.tr("%d 项工具", "%d tools"), otherCount))
		}
		if thinkCount > 0 {
			extras = append(extras, fmt.Sprintf(s.tr("%d 段思考", "%d thoughts"), thinkCount))
		}
		if len(extras) > 0 {
			base += " · " + strings.Join(extras, " · ")
		}
		return base, iconTool
	}
	if otherCount > 0 {
		base := fmt.Sprintf(s.tr("调用了 %d 项工具", "Called %d tools"), otherCount)
		if thinkCount > 0 {
			base += fmt.Sprintf(s.tr(" · %d 段思考", " · %d thoughts"), thinkCount)
		}
		return base, iconTool
	}
	return fmt.Sprintf(s.tr("执行了 %d 个步骤", "Completed %d steps"), len(steps)), iconTool
}

// consoleWbTimeline renders messages using T3 Code's signature borderless layout:
// right-aligned tonal user pill + footer -> borderless "执行用时 ⌄" + summary +
// hairline + flat clickable thinking/command/read/tool rows with inline output ->
// crisp editorial Markdown directly on canvas + per-turn actions & Settled bar.
func (s *Shell) consoleWbTimeline() (hasStreamingAgent bool, totalTurns int) {
	ext := wbExt(s)
	accent := s.consoleAccent()
	ext.turnEls = make(map[int]ui.Element)
	focusSig := s.wbEnsureFocusedTurnSig(ext.focusedTurnIdx)

	// Fork provenance divider when this workbench session was forked from a parent
	if rec := s.activeSession(); rec != nil && rec.RelationKind == "fork" && strings.TrimSpace(rec.ForkedFromTitle) != "" {
		ui.Row().Key("wb-fork-divider").Style(
			style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Padding(2, 0),
		).Children(func() {
			ui.Box().Style(style.Grow(1), style.Height(1), style.Background(theme.Line))
			ui.Box().Style(
				style.Padding(3, 10), style.Radius(999), style.Background(theme.SurfaceLow), style.NoShrink(true),
			).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("↳ 分叉自「%s」", "↳ Forked from \"%s\""), rec.ForkedFromTitle)).Style(
					style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true),
				)
			})
			ui.Box().Style(style.Grow(1), style.Height(1), style.Background(theme.Line))
		})
	}

	// Pre-scan to locate the last completed AI message of the LATEST turn for
	// the Settled bar. Restricting to messages after the latest user message
	// ensures an earlier turn never loses its footer mid-turn at TurnDone
	// (which would otherwise shift content upward when the user scrolled up).
	lastUserIdx := -1
	for i, m := range s.chat.msgs {
		if m != nil && m.role == roleUser {
			lastUserIdx = i
		}
	}
	lastAgentMsgID := 0
	for i, m := range s.chat.msgs {
		if i > lastUserIdx && m != nil && m.role == roleAgent && m.done && !m.provisional && strings.TrimSpace(m.text) != "" {
			lastAgentMsgID = m.id
		}
	}

	var pendingStepMsgs []*message
	flushedTurns := make(map[int]bool)
	var pendingStepID int
	var pendingTurnID int
	turnSeq := 0
	lastUserMsgID := 0
	lastUserPrompt := ""

	flushSteps := func(fallbackID int, fallbackAnchor *message, turnID int, msgElapsed time.Duration, live bool) int {
		tID := turnID
		if tID == 0 {
			tID = pendingTurnID
		}
		stepMsgs := append([]*message(nil), pendingStepMsgs...)
		wlID := pendingStepID
		var anchor *message
		if len(stepMsgs) > 0 {
			anchor = stepMsgs[0]
		}
		if wlID == 0 {
			wlID = fallbackID
			anchor = fallbackAnchor
		}
		pendingStepMsgs = nil
		pendingStepID = 0
		pendingTurnID = 0

		// The trace is only a fallback. A card may already have flushed
		// this turn's actual step rows before the final assistant bubble.
		useTrace := tID > 0 && !flushedTurns[tID]
		readSteps := func() []stepItem {
			var out []stepItem
			for _, sm := range stepMsgs {
				if sm != nil && len(sm.steps) > 0 {
					out = append(out, sm.steps...)
				}
			}
			if len(out) == 0 && useTrace {
				out = s.wbStepsFromTrace(tID)
			}
			return out
		}
		initialSteps := readSteps()
		if len(initialSteps) == 0 {
			return 0
		}
		flushedTurns[tID] = true
		defaultOpen := !s.console.wbWorklogFolded[wlID]
		if live && !ext.wlUserToggled[wlID] && !s.console.wbWorklogFolded[wlID] {
			defaultOpen = true
		}
		openSig := s.wbEnsureWorklogOpenSig(wlID, anchor, defaultOpen)
		busySig := s.streamBusySig()
		stepsSig := s.wbStepsSig()

		ui.Column().Key(fmt.Sprintf("wb-wl-%d", wlID)).Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			// Quiet clickable worklog header: one ink, the live phase and a
			// steady elapsed clock, a chevron that turns without bounce. It
			// keeps its place under the pointer for 600ms while the steps fold
			// or unfold (worklogPin). ZERO full-window s.invalidate()!
			trigRow := ui.Row().Key(fmt.Sprintf("wb-wlt-%d", wlID)).Style(
				style.Gap(5), style.Align(style.Center), style.Padding(2, 2),
				style.Cursor(style.CursorPointer),
			)
			trigRow.Role(ui.RoleButton).Label(s.tr("折叠或展开执行步骤", "Toggle work log")).Children(func() {
				if live {
					s.renderAgentActivityOrb(fmt.Sprintf("wb-wl-orb-%d", wlID), s.activeSessID(), 18)
				}
				ui.Text(func() string {
					open := openSig.Get()
					if live {
						_ = busySig.Get()
						_ = stepsSig.Get()
					}
					curSteps := readSteps()
					elapsed := s.wbTurnDurationStr(tID, msgElapsed, curSteps)
					return worklogHeaderLabel(s.isZH(), live && s.chat.running, open, curSteps, elapsed)
				}).Style(
					style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3),
					style.FontFeatures("tnum"),
					style.Hover(style.TextColor(theme.Ink)),
				)
				ui.Icon(iconNext).Style(
					style.FontSize(11), style.TextColor(theme.Ink3.Alpha(0.7)), style.NoShrink(true),
					style.Dynamic(func() style.Attr {
						if openSig.Get() {
							return style.Rotate(90)
						}
						return style.Rotate(0)
					}),
					ui.Animate(&ui.Transition{Pose: true, Animation: thumbCalm}),
				)
			}).OnClick(func() {
				next := !openSig.Peek()
				ext.wlUserToggled[wlID] = true
				s.console.wbWorklogFolded[wlID] = !next
				if !next && ext.wlMountedOpen != nil {
					delete(ext.wlMountedOpen, wlID)
				}
				// The header stays where it was clicked while its steps move.
				s.gemPinWorklog(trigRow)
				openSig.Set(next)
			})

			renderStepsBody := func() {
				steps := readSteps()
				if len(steps) == 0 {
					return
				}
				summaryText, summaryIcon := s.wbWorklogSummary(steps)

				// Full-width subtle 1px hairline — ZERO box wrapper!
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line.Alpha(0.75)), style.Margin(4, 0, 5, 0))

				// Omit redundant summary row when there's only a single thinking step!
				showSummary := len(steps) > 1 || (len(steps) == 1 && !isThinkStep(steps[0]))
				if showSummary {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Padding(3, 2)).Children(func() {
						ui.Box().Style(style.Width(14), style.Height(14), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
							ui.Icon(summaryIcon).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
						})
						ui.Text(summaryText).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3))
					})
				}

				for si, st := range steps {
					st := st
					si := si
					stepKey := fmt.Sprintf("%d:%d", wlID, si)
					stepOpenSig := s.wbEnsureStepOpenSig(stepKey, s.console.wbStepOpen[stepKey])
					isThink := isThinkStep(st)
					isCmd := isCmdStep(st)
					isRead := isReadLikeStep(st)

					ico := iconTool
					switch {
					case isThink:
						ico = lucide.Brain()
					case isCmd:
						ico = lucide.Terminal()
					case isRead:
						ico = lucide.Eye()
					}

					rowLbl := st.doneL
					if rowLbl == "" {
						rowLbl = st.label
					}
					if rowLbl == "" {
						rowLbl = st.tool
					}
					if isThink && strings.TrimSpace(st.text) != "" {
						rowLbl = thinkingOneLineSummary(st.text)
					}

					ev := s.wbMatchTraceEvent(tID, st, si)
					stepDone := st.done || !live || (ev != nil && ev.status != stRun) || st.dur > 0 || strings.TrimSpace(st.result) != ""
					stepErr := st.isErr || (ev != nil && ev.status == stErr)

					stepMeta := ""
					if st.dur > 0 {
						stepMeta = fmtWbDuration(st.dur)
					} else if ev != nil && ev.dur > 0 {
						stepMeta = fmtWbDuration(ev.dur)
					} else if ev != nil && !ev.start.IsZero() {
						stepMeta = ev.start.Format("15:04:05")
					}

					rowFont := mono
					rowColor := theme.Ink2
					if isThink {
						rowFont = ""
						rowColor = theme.Ink3
					}
					if stepErr {
						rowColor = theme.TomatoD
					}

					ui.Column().Key("wbst-" + stepKey).Style(style.Width(style.Fill)).Children(func() {
						ui.Row().Style(
							style.Padding(3, 4), style.Radius(8), style.Gap(8), style.Align(style.Center),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(rowLbl).Children(func() {
							icoCol := theme.Ink3
							if stepErr {
								icoCol = theme.TomatoD
							} else if !stepDone {
								icoCol = theme.Ink
							}
							ui.Box().Style(style.Width(14), style.Height(14), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
								ui.Icon(ico).Style(style.FontSize(12.5), style.TextColor(icoCol))
							})
							rowTxtSt := style.Of(style.FontSize(12.5), style.TextColor(rowColor), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
							if rowFont != "" {
								rowTxtSt = style.Of(rowTxtSt, style.Font(rowFont))
							}
							ui.Text(func() string {
								if isThink && stepOpenSig.Get() {
									return s.tr("思考过程", "Reasoning")
								}
								return rowLbl
							}).Style(rowTxtSt)
							if len(st.files) > 0 {
								s.renderStepFilePills(stepKey, st.files)
							}
							if !stepDone {
								ui.Text(s.tr("执行中", "running")).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.NoShrink(true))
							} else if stepErr {
								ui.Text(s.tr("出错", "error")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.TomatoD), style.NoShrink(true))
							}
							// Only show duration/timestamp when expanded so collapsed rows stay paper-clean!
							if stepMeta != "" {
								ui.Show(stepOpenSig, func() {
									ui.Text(stepMeta).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3.Alpha(0.7)), style.NoShrink(true))
								})
							}
							ui.Icon(iconNext).Style(
								style.FontSize(11), style.NoShrink(true),
								style.Dynamic(func() style.Attr {
									if stepOpenSig.Get() {
										return style.Of(style.TextColor(theme.Ink3.Alpha(0.75)), style.Rotate(90))
									}
									return style.Of(style.TextColor(theme.Ink3.Alpha(0.35)), style.Rotate(0))
								}),
								ui.Animate(&ui.Transition{Pose: true, Colors: true, Animation: curve(curveOut, 180)}),
							)
						}).OnClick(func() {
							next := !stepOpenSig.Peek()
							s.console.wbStepOpen[stepKey] = next
							if !next && ext.stepMountedOpen != nil {
								delete(ext.stepMountedOpen, stepKey)
							}
							stepOpenSig.Set(next)
						})

						// A failed step says what went wrong in one calm line (120 chars at
						// most); the raw output stays under the row, one click away.
						if stepErr {
							raw := strings.TrimSpace(st.result)
							if raw == "" && ev != nil {
								raw = strings.TrimSpace(ev.result)
							}
							if headline, detail := uxSplitError(raw); headline != "" {
								errLine := ui.Row().Key("err").Style(style.Padding(0, 4, 3, 26), style.Gap(6), style.Align(style.Center)).Children(func() {
									ui.Text(headline).Style(
										style.FontSize(11), style.TextColor(theme.TomatoD), style.SingleLine(true),
										style.Shrink(1), style.MinWidth(0),
									).TooltipTruncated()
									if detail != "" {
										ui.Show(func() bool { return !stepOpenSig.Get() }, func() {
											ui.Text(s.tr("详情", "Details")).Style(
												style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true),
												style.Hover(style.TextColor(theme.Ink)),
											)
										})
									}
								})
								if detail != "" {
									errLine.Style(style.Cursor(style.CursorPointer)).OnClick(func() {
										next := !stepOpenSig.Peek()
										s.console.wbStepOpen[stepKey] = next
										if !next && ext.stepMountedOpen != nil {
											delete(ext.stepMountedOpen, stepKey)
										}
										stepOpenSig.Set(next)
									})
								}
							}
						}

						// Smooth collapsible inline step detail (200ms style.Collapse, 0 full rebuilds).
						// Only play Enter(Collapse) when newly opened, never replay on full rebuilds.
						ui.Show(stepOpenSig, func() {
							alreadyOpen := ext.stepMountedOpen != nil && ext.stepMountedOpen[stepKey]
							if ext.stepMountedOpen != nil {
								ext.stepMountedOpen[stepKey] = true
							}
							stepBody := ui.Column().Key("wbst-body-"+stepKey).Style(
								style.Width(style.Fill), style.NoShrink(true),
								ui.Animate(&ui.Transition{
									Animation:    curve(curveOut, 200),
									ExitDuration: 180 * time.Millisecond,
									ExitEase:     curveOut,
								}),
								style.Exit(style.Collapse(true)),
							)
							if !alreadyOpen {
								stepBody.Style(style.Enter(style.Collapse(true)))
							}
							stepBody.Children(func() {
								if isThink {
									rawBody := strings.TrimSpace(st.text)
									if rawBody == "" && ev != nil {
										rawBody = strings.TrimSpace(ev.text)
									}
									if rawBody == "" {
										rawBody = rowLbl
									}
									body := compactThinkBody(rawBody)
									ui.Row().Style(style.Margin(2, 0, 6, 6), style.Padding(8, 10), style.Radius(10), style.Background(theme.SurfaceLow), style.Gap(10), style.Align(style.Stretch)).Children(func() {
										ui.Box().Style(style.Width(1.5), style.Radius(1), style.Background(theme.Line), style.NoShrink(true))
										ui.ScrollView().Style(style.Grow(1), style.MinWidth(0), style.MaxHeight(220)).Children(func() {
											ui.Text(body).Style(style.FontSize(11), style.LineHeight(1.5), style.TextColor(theme.Ink3))
										})
									})
								} else {
									argsStr := strings.TrimSpace(st.args)
									if argsStr == "" && ev != nil {
										argsStr = strings.TrimSpace(ev.args)
									}
									resStr := strings.TrimSpace(st.result)
									if resStr == "" && ev != nil {
										resStr = strings.TrimSpace(ev.result)
									}
									headerLine := "$ " + st.tool
									if isCmd && rowLbl != "" && rowLbl != st.tool {
										headerLine = "$ " + rowLbl
									}
									var out strings.Builder
									if argsStr != "" && !isCmd {
										out.WriteString(truncateRunes(argsStr, 600, "…"))
									}
									if resStr != "" {
										if out.Len() > 0 {
											out.WriteString("\n\n")
										}
										out.WriteString(truncateRunes(resStr, 1400, "\n…"))
									}
									if out.Len() == 0 {
										if stepErr {
											out.WriteString("error")
										} else if stepDone {
											out.WriteString("completed")
										} else {
											out.WriteString("running…")
										}
									}
									ui.Row().Style(style.Margin(2, 0, 6, 6), style.Padding(8, 10), style.Radius(10), style.Background(theme.SurfaceLow), style.Gap(10), style.Align(style.Stretch)).Children(func() {
										ui.Box().Style(style.Width(1.5), style.Radius(1), style.Background(theme.Line), style.NoShrink(true))
										ui.ScrollView().Style(style.Grow(1), style.MinWidth(0), style.MaxHeight(220)).Children(func() {
											ui.Column().Style(style.Gap(3)).Children(func() {
												ui.Text(headerLine).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
												ui.Text(out.String()).Style(style.Font(mono), style.FontSize(11), style.LineHeight(1.5), style.TextColor(theme.Ink3))
											})
										})
									})
								}
							})
						})
					})
				}
			}

			// Dissolve the rows while the container folds smoothly with zero height-bounce oscillation.
			// Never replay Enter(Collapse/Opacity) on already-open worklogs during rebuilds.
			ui.Show(openSig, func() {
				alreadyOpen := ext.wlMountedOpen != nil && ext.wlMountedOpen[wlID]
				if ext.wlMountedOpen != nil {
					ext.wlMountedOpen[wlID] = true
				}
				outer := ui.Column().Key(fmt.Sprintf("wb-wl-outer-%d", wlID)).Style(
					style.Width(style.Fill),
					style.NoShrink(true),
					ui.Animate(&ui.Transition{
						Animation: ui.Animation{
							Duration: 240 * time.Millisecond,
							Ease:     curveOut,
						},
					}),
					style.Exit(style.Collapse(true)),
				)
				if !alreadyOpen {
					outer.Style(style.Enter(style.Collapse(true)))
				}
				outer.Children(func() {
					inner := ui.Column().Key(fmt.Sprintf("wb-wl-inner-%d", wlID)).Style(
						style.Width(style.Fill),
						style.NoShrink(true),
						ui.Animate(&ui.Transition{
							Opacity:      true,
							Pose:         true,
							Animation:    ui.Animation{Duration: 240 * time.Millisecond, Ease: curveOut},
							ExitDuration: 240 * time.Millisecond,
							ExitEase:     ui.EaseInOut,
						}),
						style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: -6})),
					)
					if !alreadyOpen {
						inner.Style(style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: -6})))
					}
					inner.Children(func() {
						if live {
							ui.Dynamic(func() {
								_ = stepsSig.Get()
								renderStepsBody()
							})
						} else {
							renderStepsBody()
						}
					})
				})
			})
		})
		return wlID
	}

	quietIcon := func(key, ariaLbl string, ico *ui.SVG, fn func()) {
		ui.Box().Key(key).Style(
			style.Width(24), style.Height(24), style.Radius(999),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(ariaLbl).Tooltip(ariaLbl).Children(func() {
			ui.Icon(ico).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.Hover(style.TextColor(theme.Ink)), style.Margin(style.AutoMargin))
		}).OnClick(fn)
	}

	// Steps are drawn with the reply they lead to, so a notice from the middle
	// of a turn goes right above that turn's work log.
	timeline := mergeBotPills(s.chat.msgs, s.sessionBotPills(s.activeSession()), false, func(m *message) bool { return m.role != roleStep })
	for _, item := range timeline {
		if item.pill != nil {
			s.renderBotPill(item.pill)
			continue
		}
		m := item.msg
		if m.role == roleStep {
			if pendingStepID == 0 {
				pendingStepID = m.id
			}
			pendingStepMsgs = append(pendingStepMsgs, m)
			if m.turn > 0 {
				pendingTurnID = m.turn
			}
			continue
		}
		if (m.role == roleUser || m.role == roleCard || m.role == roleNotice) && len(pendingStepMsgs) > 0 {
			flushSteps(pendingStepID, pendingStepMsgs[0], pendingTurnID, 0, false)
		}
		if m.role == roleUser {
			turnSeq++
			curTurn := turnSeq
			uMsg := m
			lastUserMsgID = m.id
			lastUserPrompt = m.text

			turnEl := ui.Column().Key(fmt.Sprintf("wbu-%d", m.id)).Style(
				style.Width(style.Fill), style.Align(style.End), style.Gap(4),
			)
			if s.panel != nil && ext.enteredUserMsgs != nil && !ext.enteredUserMsgs[m.id] {
				ext.enteredUserMsgs[m.id] = true
				turnEl.Style(
					style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 14, Scale: 0.97})),
					ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: curve(curveOut, 180)}),
				)
			}
			ext.turnEls[curTurn] = turnEl
			turnEl.Children(func() {
				ui.Show(func() bool {
					return focusSig.Get() == curTurn
				}, func() {
					ui.Text(fmt.Sprintf(s.tr("当前聚焦 · 轮次 #%d", "Focused · Turn #%d"), curTurn)).Style(
						style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary), style.Padding(0, 4),
					)
				})
				userBubble := ui.Box().Style(
					style.MaxWidth(540), style.Padding(9, 15), style.Radius(20, 6, 20, 20),
					style.Background(theme.Paper2), style.Position(style.Relative),
					style.Dynamic(func() style.Attr {
						if focusSig.Get() == curTurn {
							return style.Of(style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.45)))
						}
						return style.Of(style.BorderWidth(0))
					}),
				)
				s.attachTextSelectionComment(userBubble, s.messageSelection(uMsg))
				userBubble.Children(func() {
					ui.Text(uMsg.text).Style(style.FontSize(13), style.LineHeight(1.55), style.TextColor(theme.Ink))
					s.renderMessageParts(uMsg)
					s.consoleRenderUserBubbleShimmer(uMsg.id, 20, 6, 20, 20)
				})
				// User turn footer: quiet natural time + pure Copy & RotateCcw icons (zero text clutter!)
				ui.Row().Key(fmt.Sprintf("wbu-foot-%d", uMsg.id)).Style(style.Gap(4), style.Align(style.Center), style.Padding(0, 2)).Children(func() {
					ui.Text(s.wbMsgTimestamp(uMsg)).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					quietIcon(fmt.Sprintf("wbu-copy-%d", uMsg.id), fmt.Sprintf(s.tr("复制轮次 #%d 输入", "Copy turn #%d prompt"), curTurn), iconCopy, func() {
						s.copyText(uMsg.text)
						s.wbNotify(s.tr("已复制用户输入", "Copied prompt"))
						s.invalidate()
					})
					quietIcon(fmt.Sprintf("wbu-rewind-%d", uMsg.id), fmt.Sprintf(s.tr("回退轮次 #%d", "Rewind turn #%d"), curTurn), lucide.RotateCcw(), func() {
						ext.rewindModalOpen = true
						ext.rewindMsgID = uMsg.id
						ext.rewindTurnNum = curTurn
						ext.rewindPrompt = uMsg.text
						s.invalidate()
					})
				})
			})
			continue
		}
		if m.role == roleAgent && (strings.TrimSpace(m.text) != "" || len(m.parts) > 0) {
			aMsg := m
			curTurn := max(1, turnSeq)
			uIDForTurn := lastUserMsgID
			uPromptForTurn := lastUserPrompt
			streaming := !aMsg.done

			if streaming {
				hasStreamingAgent = true
			}

			// Mid-loop commentary emitted before/between tool calls (Alma-style):
			// flush any preceding Thought/Tool worklog above it and render the
			// natural Markdown message inline without a heavy post-turn footer.
			if aMsg.provisional {
				ui.Column().Key(fmt.Sprintf("wba-mid-%d", aMsg.id)).Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					_ = flushSteps(aMsg.id, aMsg, aMsg.turn, aMsg.elapsed, false)
					prose := ui.Column().Style(style.Width(style.Fill))
					s.attachTextSelectionComment(prose, s.messageSelection(aMsg))
					prose.Children(func() { s.wbRenderAgentBody(aMsg) })
					s.renderMessageParts(aMsg)
				})
				continue
			}

			// Group Worklog + Alma Adaptive Paced Fade-in Streaming Markdown + LiveHeightFloor + Calm Post-Settled Footer
			turnOuter := ui.Column().Key(fmt.Sprintf("wba-%d", aMsg.id)).Style(style.Width(style.Fill))
			var turnContent ui.Element
			turnSettled := s.wbTurnTailSettledSig(aMsg)
			turnOuter.Children(func() {
				turnContent = ui.Column().Key(fmt.Sprintf("wba-in-%d", aMsg.id)).Style(style.Width(style.Fill), style.Gap(10))
				turnContent.Children(func() {
					_ = flushSteps(aMsg.id, aMsg, aMsg.turn, aMsg.elapsed, streaming)

					bodyWrap := ui.Column().Key(fmt.Sprintf("wba-body-%d", aMsg.id)).Style(style.Width(style.Fill), style.Gap(10))
					s.attachTextSelectionComment(bodyWrap, s.messageSelection(aMsg))
					bodyWrap.Children(func() {
						s.wbRenderAgentBody(aMsg)
						s.renderMessageParts(aMsg)

						if streaming {
							busySig := s.streamBusySig()
							ui.Row().Key(fmt.Sprintf("wba-stream-%d", aMsg.id)).Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								theme.Mark(4, false, ui.Current().Now())
								s.streamStatusLabel(func() string {
									_ = busySig.Get()
									liveElapsed := s.wbTurnDurationStr(aMsg.turn, aMsg.elapsed, nil)
									return fmt.Sprintf(s.tr("正在流式生成 · %s", "Streaming · %s"), liveElapsed)
								}, style.Of(style.Font(mono), style.FontSize(11)), theme.Ink3)
							})
							return
						}

						// Hold completion action bar until the final streamed words finish fading in
						// (immediate on historical messages and in headless ui.Tester runs).
						ui.Show(turnSettled, func() {
							completeOuter := ui.Column().Key(fmt.Sprintf("wba-complete-%d", aMsg.id)).Style(
								style.Width(style.Fill), style.NoShrink(true),
							)
							completeOuter.Children(func() {
								completeInner := ui.Column().Key(fmt.Sprintf("wba-complete-in-%d", aMsg.id)).Style(
									style.Width(style.Fill), style.Gap(10), style.NoShrink(true),
								)
						if s.panel != nil && ext.enteredFooterMsgs != nil && !ext.enteredFooterMsgs[aMsg.id] {
							ext.enteredFooterMsgs[aMsg.id] = true
							completeInner.Style(
								style.Enter(style.Opacity(0)),
								ui.Animate(&ui.Transition{
									Opacity: true,
									Animation: ui.Animation{
										Duration: 180 * time.Millisecond,
										Ease:     ui.EaseOut,
									},
								}),
							)
						}
						completeInner.Children(func() {
							// AI turn footer: Copy / GitFork / SideTask / Reply icons + optional Hooks badge
							ui.Row().Key(fmt.Sprintf("wba-foot-%d", aMsg.id)).Style(
								style.Gap(4), style.Align(style.Center),
								style.Opacity(0.65), style.Hover(style.Opacity(1)),
							).Children(func() {
								quietIcon(fmt.Sprintf("wba-copy-%d", aMsg.id), fmt.Sprintf(s.tr("复制轮次 #%d 回复", "Copy turn #%d reply"), curTurn), iconCopy, func() {
									s.copyText(aMsg.text)
									s.wbNotify(s.tr("已复制回复", "Copied reply"))
									s.invalidate()
								})
								quietIcon(fmt.Sprintf("wba-fork-%d", aMsg.id), fmt.Sprintf(s.tr("从轮次 #%d 分叉工作台", "Fork workbench at turn #%d"), curTurn), lucide.GitFork(), func() {
									s.wbForkAtMessage(aMsg.id)
								})
								quietIcon(fmt.Sprintf("wba-stask-%d", aMsg.id), fmt.Sprintf(s.tr("在侧边子会话追查轮次 #%d", "Open Side Task for turn #%d"), curTurn), lucide.Columns2(), func() {
									if _, err := s.StartSideTaskFromEntry(s.sess.activeID, fmt.Sprintf(s.tr("轮次 #%d 支线", "Turn #%d Side Task"), curTurn), aMsg.entryID); err != nil {
										s.wbNotify(err.Error())
									}
								})
								quietIcon(fmt.Sprintf("wba-reply-%d", aMsg.id), fmt.Sprintf(s.tr("追问轮次 #%d", "Reply to turn #%d"), curTurn), lucide.Reply(), func() {
									s.wbSetFocusedTurn(curTurn)
									if strings.TrimSpace(s.console.inputDraft) == "" {
										prefix := fmt.Sprintf(s.tr("针对轮次 #%d 追问：", "Follow-up on turn #%d: "), curTurn)
										s.setConsoleDraft(prefix)
									}
									s.wbNotify(fmt.Sprintf(s.tr("已聚焦轮次 #%d", "Focused turn #%d"), curTurn))
									s.invalidate()
								})
								if len(aMsg.hooks) > 0 {
									var tipParts []string
									for _, hk := range aMsg.hooks {
										name := strings.TrimSpace(hk.Name)
										if name == "" {
											name = hk.Event
										}
										tipParts = append(tipParts, fmt.Sprintf("%s · %s (%dms)", hk.Event, name, hk.DurationMs))
									}
									hookLbl := fmt.Sprintf("⚓ Hooks (%d)", len(aMsg.hooks))
									ui.Box().Key(fmt.Sprintf("wba-hooks-%d", aMsg.id)).Style(
										style.Padding(2, 8), style.Radius(999), style.Background(theme.SurfaceLow),
										style.Margin(0, 0, 0, 4), style.NoShrink(true),
									).Tooltip(strings.Join(tipParts, "\n")).Children(func() {
										ui.Text(hookLbl).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
									})
								}
							})

							// Last AI turn actions: only render real actions (View Diff / Rewind).
							if aMsg.id == lastAgentMsgID {
								add, del := s.workbenchDiffTotals()
								hasDiff := len(s.console.wbDiffCache) > 0 || add > 0 || del > 0
								if hasDiff || uIDForTurn > 0 {
									ui.Row().Key(fmt.Sprintf("wb-settled-bar-%d", aMsg.id)).Style(
										style.Width(style.Fill), style.Padding(4, 0, 0, 0), style.Gap(8), style.Align(style.Center),
										style.Justify(style.End), style.Wrap(true),
									).Children(func() {
										if hasDiff {
											diffLbl := fmt.Sprintf(s.tr("查看 Diff (+%d -%d)", "View Diff (+%d -%d)"), add, del)
											ui.Box().Key("wb-settled-diff").Style(
												style.Padding(2, 6), style.Radius(6), style.Hover(style.Background(theme.Paper2)),
												style.Cursor(style.CursorPointer),
											).Role(ui.RoleButton).Label(diffLbl).Children(func() {
												ui.Text(diffLbl).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3), style.Hover(style.TextColor(accent.Primary)))
											}).OnClick(func() {
												s.console.wbRightOpen = true
												s.console.wbDetailsOpen = false
												s.console.sideTaskPaneOpen = false
												s.console.wbRightTab = "diff"
												s.refreshWorkbenchDiff()
												s.invalidate()
											})
										}

										if uIDForTurn > 0 {
											ui.Row().Key("wb-settled-rewind").Style(
												style.Padding(2, 6), style.Radius(6), style.Gap(4), style.Align(style.Center),
												style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
											).Role(ui.RoleButton).Label(s.tr("↺ 回退", "↺ Rewind")).Children(func() {
												ui.Icon(lucide.RotateCcw()).Style(style.FontSize(11), style.TextColor(theme.Ink3))
												ui.Text(s.tr("回退", "Rewind")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
											}).OnClick(func() {
												ext.rewindModalOpen = true
												ext.rewindMsgID = uIDForTurn
												ext.rewindTurnNum = curTurn
												ext.rewindPrompt = uPromptForTurn
												s.invalidate()
											})
										}
									})
								}
							}
							s.RenderInlineSkillSuggestion(s.activeSessID(), aMsg.id)
								})
							})
						})
					})
				})
			})
			s.wbAttachLiveHeightFloor(aMsg.id, func() bool {
				return streaming || !turnSettled()
			}, turnOuter, turnContent, nil)
			continue
		}
		if m.role == roleCard || m.role == roleNotice {
			s.consoleRenderMessage(m, false)
		}
	}
	if len(pendingStepMsgs) > 0 {
		flushSteps(pendingStepID, pendingStepMsgs[0], pendingTurnID, 0, s.chat.running)
	}
	return hasStreamingAgent, turnSeq
}

// ---------------------------------------------------------------------------
// 2 & 3. Floating T3 Composer + 2-Column Model/Mode/Thought/Speed Popover +
//        Context @ Chips Strip & Picker
// ---------------------------------------------------------------------------

var wbModelCatalog = []string{
	"deepseek-v4-flash",
	"deepseek-v4-pro",
}

func (s *Shell) consoleWbComposer(inSig *ui.Signal[string], focusSig *ui.Signal[bool], narrow ui.Reader[bool]) ui.Element {
	ext := wbExt(s)
	accent := s.consoleAccent()
	rec := s.activeSession()
	modelLbl, thinkLbl := s.wbEffectiveModelThinking(rec)
	permMode := s.wbPermissionMode(rec)
	activeDraftSess := s.consoleDraftSessionID()

	return ui.Column().Key("c-wb-comp-outer").Style(
		style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
		style.Padding(6, 28, 16, 46), style.When(narrow.Get, style.Padding(6, 12, 14, 12)), style.Gap(8), style.NoShrink(true),
	).Children(func() {
		// Amp-style curved green pointer arrow + dual-tone suggested replies sit
		// directly beneath the Workbench transcript before composer metadata strips.
		s.renderWorkbenchComposerSuggestions(inSig)

		// Where the session lives (only while a team server is connected)
		s.renderScopePill()
		s.renderInterruptedTurnBar()

		// Pending AppShot images (with dimensions/KB), Side Task annotations & queued status badge
		s.consoleComposerMetaStripEnhanced()
		s.renderComposerCommentPill()

		// Compact T3 Composer Card with Alma single-pass orbiting glow ring when running
		ui.Box().Key("c-wb-comp-frame").Style(style.Width(style.Fill), style.Position(style.Relative)).Children(func() {
			busySig := s.streamBusySig()
			ui.Column().Key("c-wb-comp").Style(
				style.Padding(10, 12, 8, 14), style.Radius(20), style.Gap(6),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1),
				style.Dynamic(func() style.Attr {
					_ = s.themeSig().Get()
					_ = busySig.Get()
					if s.chat.running {
						// Dim static border while running so the single-pass orbiting comet owns the perimeter!
						if theme.IsDark() {
							return style.BorderColor(theme.Line)
						}
						return style.BorderColor(theme.Outline.Alpha(0.5))
					}
					if focusSig != nil && focusSig.Get() {
						return style.BorderColor(accent.Primary)
					}
					return style.BorderColor(theme.Outline)
				}),
				style.Shadow(theme.Elev1),
			).Children(func() {
				// Context @ Chips Strip inside top of composer card
				if len(ext.chips) > 0 {
					ui.Row().Key("wb-chips-strip").KeepFocus().Style(style.MaxHeight(96), style.Overflow(style.Scroll), style.Gap(6), style.Wrap(true), style.Align(style.Center), style.Padding(0, 0, 2, 0)).Children(func() {
						for _, ch := range ext.chips {
							ch := ch
							ui.Row().Key("wb-chip-"+ch.id).Style(
								style.Padding(3, 8), style.Radius(8), style.Gap(5), style.Align(style.Center),
								style.Background(accent.Container),
							).Children(func() {
								ui.Text(ch.label).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
								ui.Box().Key("wb-chip-rm-"+ch.id).Style(
									style.Padding(0, 3), style.Radius(4), style.Cursor(style.CursorPointer),
									style.Hover(style.Background(theme.SurfaceHigh)),
								).Role(ui.RoleButton).Label("移除 " + ch.label).Children(func() {
									ui.Text("×").Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(accent.OnContainer))
								}).OnClick(func() {
									s.wbRemoveChip(ch.id)
									s.invalidate()
								})
							})
						}
					})
				}

				var wbTA *ui.TextAreaElement
				if strings.TrimSpace(s.console.replyQuoteText) != "" {
					ui.Row().Key("wb-inline-quote-row").KeepFocus().Style(style.Align(style.Center)).Children(func() {
						s.renderInlineComposerQuote("wb-inline-quote", func() {
							if wbTA != nil {
								wbTA.Focus()
							}
						})
					})
				}

				var prevSelStart, prevSelEnd int
				hasPrevSel := false
				if ext.wbTA != nil && ext.wbTASess == activeDraftSess {
					prevSelStart, prevSelEnd = ext.wbTA.TextSelection()
					hasPrevSel = true
				}
				restoreWBFocus := s.console.wbCompFocused || (ext.wbWantFocus && s.chat.running)
				ext.wbTAGen++
				wbGen := ext.wbTAGen

				wbRest := s.tr("输入工作台指令，支持 @ 上下文引用、/ 斜杠命令与代码分析…", "Ask anything in workbench… @ context · / commands · Enter to send")
				if s.chat.running {
					wbRest = s.tr("运行中：Enter 排队等待本轮结束，⌘Enter 立即插话纠偏…", "Running: Enter to queue, ⌘Enter to steer mid-flight…")
				}
				wbTA = ui.TextArea(inSig).Lines(1, 5).Placeholder(s.composerPlaceholder(wbRest)).OnChange(func() {
					v := inSig.Peek()
					s.console.inputDraft = v
					s.stashConsoleDraft(s.consoleDraftSessionID(), v)
					s.wbSyncPopoversForDraft(v)
				}).OnPaste(func(text string) bool {
					s.console.wbCompFocused = true
					ext.wbWantFocus = true
					return s.TryPasteComposerAttachmentWithText(text)
				}).OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyBackspace && k.Mods == 0 && strings.TrimSpace(s.console.replyQuoteText) != "" {
						atStart := k.Text() == ""
						if !atStart && wbTA != nil {
							a, b := wbTA.TextSelection()
							atStart = a == 0 && b == 0
						}
						if atStart {
							s.ClearDraftReplyQuote(s.DraftSessionID())
							return true
						}
					}
					if k.Key == ui.KeyEscape && (ext.slashPopOpen || ext.ctxPickerOpen || ext.modelPopOpen || s.console.wbDetailsOpen || s.console.deleteConfirmKey != "") {
						s.closeConsoleOverlays()
						s.invalidate()
						return true
					}
					if s.composerTabFill(k) {
						return true
					}
					if k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Cmd) {
						txt := strings.TrimSpace(k.Text())
						if txt != "" || strings.TrimSpace(s.console.replyQuoteText) != "" || s.hasPendingAttachments() {
							k.SetText("")
							if s.wbTryHandleSlashCommand(txt) {
								s.setConsoleDraft("")
								return true
							}
							s.wbSendWithChipsMode(txt, k.Mods == ui.Cmd)
						}
						return true
					}
					return false
				})
				wbTA.Label(wbRest)
				wbTA.Key("console-wb-ta-" + activeDraftSess).OnFocus(func(in bool) {
					if !in && ext.wbTAGen != wbGen {
						return
					}
					s.console.wbCompFocused = in
					if in {
						ext.wbWantFocus = true
						ptyExt(s).setWantFocus(false)
					} else if !s.chat.running {
						ext.wbWantFocus = false
					}
					if focusSig != nil {
						focusSig.Set(in)
					}
				}).Style(
					style.Width(style.Fill), style.MinHeight(34), style.FontSize(13), style.LineHeight(1.45),
					style.Background(style.Transparent), style.BorderWidth(0), style.Padding(2, 0),
				)
				ext.wbTA = wbTA
				ext.wbTASess = activeDraftSess
				if hasPrevSel {
					wbTA.SetTextSelection(prevSelStart, prevSelEnd)
				}
				if s.gemTakeCaretEnd() {
					n := runeLen(inSig.Peek())
					wbTA.SetTextSelection(n, n)
					restoreWBFocus = true
				}
				noModalBlocking := !ext.modelPopOpen && !ext.ctxPickerOpen && !ext.slashPopOpen &&
					!ext.rewindModalOpen && !ext.scriptModalOpen && !s.console.newWBOpen && !s.botCreateOpen() && !s.botInspectorOpen() &&
					s.console.renamingSessID == "" && s.console.reviewConfirmID == 0 && !s.explore.open && !ptyExt(s).wantsFocus()
				if s.focusInput && noModalBlocking {
					s.focusInput = false
					s.console.wbCompFocused = true
					restoreWBFocus = true
				}
				if restoreWBFocus && noModalBlocking {
					wbTA.AutoFocus(ui.FocusOptions{PreventScroll: true})
				}

				ui.Row().Style(style.Align(style.Center), style.Gap(4), style.Wrap(true)).Children(func() {
					// Paperclip trigger for @ / $ context picker
					iconBtn("wb-ctx-btn", s.tr("+ @ 上下文", "+ @ Context"), lucide.Paperclip(), iconStyle{
						size: 28, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14.5,
						on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: ext.ctxPickerOpen,
					}).OnClick(func() {
						ext.ctxPickerOpen = !ext.ctxPickerOpen
						if ext.ctxPickerOpen {
							ext.modelPopOpen = false
							ext.slashPopOpen = false
							s.console.wbDetailsOpen = false
						}
						s.invalidate()
					})
					s.uploadButton("wb-upload", 28)
					ui.Spacer()
					ui.Row().Style(style.Gap(8), style.MinWidth(0), style.Wrap(true), style.Align(style.Center)).Children(func() {
						// Quiet pill trigger for DeepSeek Model / Thinking / 3-Tier Permission Popover
						trigBg := style.Transparent
						if ext.modelPopOpen {
							trigBg = theme.SecContainer
						}
						trigText := modelLbl + " " + thinkLbl
						if permMode != string(sandbox.ModeAutoSafe) {
							trigText += " · " + permMode
						}
						ui.Row().Key("wb-model-btn").Style(
							style.Height(26), style.Padding(0, 10), style.Radius(999), style.Gap(5),
							style.Align(style.Center), style.Background(trigBg),
							style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(trigText).Children(func() {
							ui.Icon(lucide.Sparkles()).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
							ui.Text(modelLbl).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
							ui.Text(thinkLbl).Style(style.FontSize(11), style.TextColor(theme.Ink3))
							if permMode != string(sandbox.ModeAutoSafe) {
								ui.Text("· "+permMode).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
							}
						}).OnClick(func() {
							ext.modelPopOpen = !ext.modelPopOpen
							if ext.modelPopOpen {
								ext.ctxPickerOpen = false
								ext.slashPopOpen = false
								s.console.wbDetailsOpen = false
							}
							s.invalidate()
						})

						// Reactive Queue / Steer pills + in-place 150ms Send <-> Stop morph
						liveText := func() string {
							t := strings.TrimSpace(inSig.Peek())
							if t == "" {
								t = strings.TrimSpace(s.console.inputDraft)
							}
							return t
						}
						ui.Row().Key("wb-comp-actions").Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
							ui.Dynamic(func() {
								_ = s.revSig().Get()
								_ = busySig.Get()
								draft := inSig.Get()
								if !s.chat.running {
									return
								}
								if strings.TrimSpace(draft) == "" && !s.hasPendingAttachments() {
									return
								}
								ui.Box().Key("wb-queue").Style(
									style.Height(26), style.Padding(0, 10), style.Radius(999),
									style.Background(theme.SurfaceContainer), style.Hover(style.Background(theme.SurfaceHigh)),
									style.Cursor(style.CursorPointer), style.NoShrink(true), style.Align(style.Center),
									style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.92})),
									ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: curve(curveOut, 150)}),
								).Role(ui.RoleButton).Label(s.tr("排队", "Queue")).Tooltip(s.tr("Enter · 排队等待本轮结束", "Enter · Queue after current turn")).Children(func() {
									ui.Text(s.tr("排队", "Queue")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink), style.Margin(style.AutoMargin, 0))
								}).OnClick(func() {
									s.wbSendWithChipsMode(liveText(), false)
								})
								ui.Box().Key("wb-steer").Style(
									style.Height(26), style.Padding(0, 10), style.Radius(999),
									style.Background(theme.SecContainer), style.Hover(style.Background(theme.SurfaceHigh)),
									style.Cursor(style.CursorPointer), style.NoShrink(true), style.Align(style.Center),
									style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.92})),
									ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: curve(curveOut, 150)}),
								).Role(ui.RoleButton).Label(s.tr("插话纠偏", "Steer")).Tooltip(s.tr("⌘Enter · 立即插话纠偏当前执行", "⌘Enter · Steer running turn")).Children(func() {
									ui.Text(s.tr("插话纠偏", "Steer")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.Margin(style.AutoMargin, 0))
								}).OnClick(func() {
									s.wbSendWithChipsMode(liveText(), true)
								})
							})

							ui.Box().Key("wb-primary-action").Style(
								style.Width(30), style.Height(30), style.Radius(15), style.NoShrink(true),
								style.Pressed(style.Scale(0.92)),
								style.Dynamic(func() style.Attr {
									_ = s.revSig().Get()
									_ = s.themeSig().Get()
									_ = busySig.Get()
									draft := inSig.Get()
									if s.chat.running {
										return style.Of(
											style.Background(theme.Ink.Alpha(0.10)),
											style.Hover(style.Background(theme.Ink.Alpha(0.16))),
											style.Cursor(style.CursorPointer),
										)
									}
									emptyDraft := strings.TrimSpace(draft) == "" && !s.hasPendingAttachments()
									if emptyDraft {
										return style.Of(
											style.Background(theme.Ink.Alpha(0.08)),
											style.Hover(style.Background(theme.Ink.Alpha(0.08))),
											style.Cursor(style.CursorDefault),
										)
									}
									return style.Of(
										style.Background(accent.Primary),
										style.Hover(style.Background(accent.Primary)),
										style.Cursor(style.CursorPointer),
									)
								}),
								ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
							).Role(ui.RoleButton).Label(func() string {
								_ = s.revSig().Get()
								_ = busySig.Get()
								if s.chat.running {
									return s.tr("停止", "Stop")
								}
								return s.tr("发送", "Send")
							}).Children(func() {
								// Use ui.Show keyed on s.chat.running so busySig 1s ticks, draft edits,
								// and mid-turn ToolStart/Token#1 rebuilds NEVER re-mount or opacity-flicker
								// the Stop icon. Only animate Enter on actual Send<->Stop state transitions.
								ui.Show(func() bool {
									_ = s.revSig().Get()
									_ = busySig.Get()
									return s.chat.running
								}, func() {
									stopIco := ui.Icon(iconStop).Key("wb-ico-stop").Style(
										style.FontSize(11), style.TextColor(theme.TomatoD), style.Margin(style.AutoMargin),
									)
									ts := s.streamTurnStart()
									if s.panel != nil && (ts.IsZero() || time.Since(ts) < 220*time.Millisecond) {
										stopIco.Style(
											style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.84})),
											ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
										)
									}
								}, func() {
									sendIco := ui.Icon(iconSend).Key("wb-ico-send").Style(
										style.FontSize(14), style.Margin(style.AutoMargin),
										style.Dynamic(func() style.Attr {
											_ = s.themeSig().Get()
											draft := inSig.Get()
											fg := accent.OnPrimary
											if strings.TrimSpace(draft) == "" && !s.hasPendingAttachments() {
												fg = theme.Ink.Alpha(0.38)
											}
											return style.TextColor(fg)
										}),
									)
									if s.panel != nil && !ext.lastTurnDoneAt.IsZero() && time.Since(ext.lastTurnDoneAt) < 250*time.Millisecond {
										sendIco.Style(
											style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.84})),
											ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
										)
									}
								})
							}).OnClick(func() {
								if s.chat.running {
									s.stopActiveTurn()
									return
								}
								if s.gemSendGuarded() {
									return
								}
								txt := liveText()
								if txt == "" && !s.hasPendingAttachments() {
									return
								}
								if s.wbTryHandleSlashCommand(txt) {
									s.setConsoleDraft("")
									return
								}
								s.wbSendWithChips(txt)
							})
						})
					})
				})
			})
			s.consoleComposerSheen(20)
		})
	})
}

// Measure the mounted composer so attachments and multiline drafts move the
// anchor. Keep room to scroll the menu even above an expanded terminal.
type wbPopoverLayout struct {
	stage, composer ui.Reader[ui.Size]
	terminal, chips bool
}

func (p wbPopoverLayout) bottom() float32 {
	b := p.composer.Get().Height
	if b == 0 {
		b = wbPopoverBottom(p.chips, p.terminal)
	} else if p.terminal {
		b += 220
	}
	if h := p.stage.Get().Height; h > 0 {
		return min(b, max(0, h-160))
	}
	return b
}

func (p wbPopoverLayout) place(width, inset float32, right bool) style.Attr {
	return style.Dynamic(func() style.Attr {
		sz := p.stage.Get()
		bottom := p.bottom()
		// Size is zero in the first frame after a selection rebuild. Keep
		// the next item clickable before the measurement arrives.
		if sz.Width == 0 {
			sz.Width = centerMin
			sz.Height = consoleMinH - 56
		}
		x := max(10, min(inset, sz.Width-width-10))
		align := style.Left(x)
		if right {
			align = style.Right(x)
		}
		return style.Of(style.Position(style.Absolute), style.Bottom(bottom), align, style.ZIndex(40),
			style.Width(min(width, max(0, sz.Width-x-10))), style.MaxHeight(max(0, sz.Height-bottom-8)))
	})
}

// wbPopoverBottom computes the bottom anchor offset for floating composer
// popovers so they sit cleanly above the composer and NEVER collide with the
// 220px collapsible Terminal Drawer when open.
func wbPopoverBottom(hasChips, termOpen bool) float32 {
	b := float32(106)
	if hasChips {
		b = 140
	}
	if termOpen {
		b += 220
	}
	return b
}

// wbTrailingAtToken extracts a trailing "@query" token from draft if the user
// is actively typing an @-mention (at start of draft or right after space/tab).
func wbTrailingAtToken(draft string) (token string, query string, ok bool) {
	if draft == "" || strings.Contains(draft, "\n") {
		return "", "", false
	}
	lastAt := strings.LastIndex(draft, "@")
	if lastAt < 0 {
		return "", "", false
	}
	if lastAt > 0 && draft[lastAt-1] != ' ' && draft[lastAt-1] != '\t' {
		return "", "", false
	}
	tail := draft[lastAt:]
	if strings.ContainsAny(tail, " \t") {
		return "", "", false
	}
	return tail, strings.ToLower(tail[1:]), true
}

// wbSyncPopoversForDraft auto-opens and live-filters the / slash popover or @
// context picker as the user types in the Workbench composer.
func (s *Shell) wbSyncPopoversForDraft(v string) {
	ext := wbExt(s)
	changed := false

	// 1. Auto-open / live-filter Slash popover when typing "/..." (before args space)
	if strings.HasPrefix(v, "/") && !strings.ContainsAny(v, " \t\n") {
		if !ext.slashPopOpen || !ext.slashAutoOpened || ext.ctxPickerOpen || ext.modelPopOpen {
			ext.slashPopOpen = true
			ext.slashAutoOpened = true
			ext.ctxPickerOpen = false
			ext.ctxAutoOpened = false
			ext.ctxQuery = ""
			ext.modelPopOpen = false
			s.console.wbDetailsOpen = false
		}
		changed = true
	} else if ext.slashAutoOpened {
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		changed = true
	}

	// 2. Auto-open / live-filter @ Context picker when typing trailing "@..."
	if !ext.slashPopOpen {
		if _, q, ok := wbTrailingAtToken(v); ok {
			if !ext.ctxPickerOpen || !ext.ctxAutoOpened || ext.ctxQuery != q || ext.modelPopOpen {
				ext.ctxPickerOpen = true
				ext.ctxAutoOpened = true
				ext.ctxQuery = q
				ext.modelPopOpen = false
				ext.slashPopOpen = false
				s.console.wbDetailsOpen = false
			}
			changed = true
		} else if ext.ctxAutoOpened {
			ext.ctxPickerOpen = false
			ext.ctxAutoOpened = false
			ext.ctxQuery = ""
			changed = true
		}
	}

	if changed {
		s.invalidate()
	}
}

func (s *Shell) wbTryHandleSlashCommand(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	cmd := trimmed
	args := ""
	if idx := strings.IndexAny(trimmed, " \t\n"); idx > 0 {
		cmd = trimmed[:idx]
		args = strings.TrimSpace(trimmed[idx+1:])
	}
	cmd = strings.ToLower(cmd)
	ext := wbExt(s)
	switch cmd {
	case "/compact":
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		s.wbAppendLog("info", "slash /compact "+args)
		s.compactActiveSession(args)
		s.invalidate()
		return true
	case "/help":
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		msg := s.tr(
			"工作台命令：/compact [说明] 压缩上下文 · /clear 新建空白会话 · /model 切换模型 · /diff 变更 · /files 文件 · /terminal 终端 · /worktree 隔离",
			"Workbench commands: /compact [note] · /clear · /model · /diff · /files · /terminal · /worktree",
		)
		s.wbAppendLog("info", msg)
		s.wbNotify(s.tr("命令：/compact /clear /model /diff /files /terminal /worktree", "Cmds: /compact /clear /model /diff /files /terminal /worktree"))
		s.consoleToast(msg)
		s.invalidate()
		return true
	case "/clear":
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		if s.chat.running {
			s.stopActiveTurn()
		}
		if len(s.chat.msgs) == 0 && len(ext.chips) == 0 {
			s.wbNotify(s.tr("当前工作台会话已是空白", "Workbench session is already empty"))
			s.invalidate()
			return true
		}
		ext.chips = nil
		s.StartWorkbenchSession("")
		s.wbNotify(s.tr("已开启全新工作台会话", "Started fresh workbench session"))
		s.invalidate()
		return true
	case "/model":
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		if args != "" {
			q := strings.ToLower(args)
			for _, m := range wbModelCatalog {
				if strings.ToLower(m) == q || strings.HasSuffix(strings.ToLower(m), "-"+q) {
					rec := s.activeSession()
					_, curThink := s.wbEffectiveModelThinking(rec)
					s.wbApplyModelThinking(m, curThink)
					s.wbAppendLog("info", "slash /model -> "+m)
					s.wbNotify(s.tr("已切换模型：", "Switched model: ") + m)
					s.invalidate()
					return true
				}
			}
			ext.modelQuery = args
		}
		ext.modelPopOpen = true
		ext.ctxPickerOpen = false
		ext.ctxAutoOpened = false
		s.console.wbDetailsOpen = false
		s.invalidate()
		return true
	case "/diff":
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		s.console.wbRightOpen = true
		s.console.wbDetailsOpen = false
		s.console.sideTaskPaneOpen = false
		s.console.wbRightTab = "diff"
		s.refreshWorkbenchDiff()
		s.invalidate()
		return true
	case "/files":
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		s.console.wbRightOpen = true
		s.console.wbDetailsOpen = false
		s.console.sideTaskPaneOpen = false
		s.console.wbRightTab = "files"
		s.invalidate()
		return true
	case "/terminal", "/term":
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		s.console.wbTermOpen = !s.console.wbTermOpen
		if !s.console.wbTermOpen {
			ptyExt(s).setWantFocus(false)
		}
		s.invalidate()
		return true
	case "/worktree":
		ext.slashPopOpen = false
		ext.slashAutoOpened = false
		s.wbToggleWorktree()
		return true
	}
	return false
}

type wbSlashCmd struct {
	cmd  string
	desc string
	run  func()
}

func (s *Shell) wbBuiltInSlashCommands() []wbSlashCmd {
	return []wbSlashCmd{
		{"/compact", s.tr("手动压缩当前会话上下文", "Compact active session context"), func() { _ = s.wbTryHandleSlashCommand("/compact") }},
		{"/help", s.tr("查看工作台全部斜杠命令说明", "Show workbench slash command help"), func() { _ = s.wbTryHandleSlashCommand("/help") }},
		{"/clear", s.tr("清空并开启全新工作台会话", "Start a fresh empty workbench session"), func() { _ = s.wbTryHandleSlashCommand("/clear") }},
		{"/model", s.tr("切换模型与思考深度", "Switch DeepSeek model & thinking depth"), func() { _ = s.wbTryHandleSlashCommand("/model") }},
		{"/diff", s.tr("打开代码变更 Diff 面板", "Open Changes Diff panel"), func() { _ = s.wbTryHandleSlashCommand("/diff") }},
		{"/files", s.tr("浏览当前工作区文件", "Browse workspace files"), func() { _ = s.wbTryHandleSlashCommand("/files") }},
	}
}

func (s *Shell) consoleWbSlashPopover(inSig *ui.Signal[string], pop wbPopoverLayout) {
	ext := wbExt(s)
	accent := s.consoleAccent()

	draft := strings.TrimSpace(s.console.inputDraft)
	if inSig != nil {
		if live := strings.TrimSpace(inSig.Peek()); live != "" {
			draft = live
		}
	}
	filterQ := ""
	if strings.HasPrefix(draft, "/") {
		filterQ = strings.ToLower(draft)
	}
	allBuiltIn := s.wbBuiltInSlashCommands()
	var builtIn []wbSlashCmd
	for _, item := range allBuiltIn {
		if filterQ == "" || filterQ == "/" || strings.Contains(strings.ToLower(item.cmd), filterQ) || strings.Contains(strings.ToLower(item.desc), strings.TrimPrefix(filterQ, "/")) {
			builtIn = append(builtIn, item)
		}
	}
	slashQuery := "/"
	if filterQ != "" {
		slashQuery = filterQ
	}
	slashSugs, _ := s.slashSuggestions(slashQuery)
	listMaxH := float32(260)
	if s.console.wbTermOpen {
		listMaxH = 180
	}

	ui.Column().Key("c-wb-slash-pop").Role(ui.RoleGroup).Label(s.tr("选择斜杠命令", "Select command")).Style(
		pop.place(372, 46, false), style.Padding(10), style.Radius(16), style.Gap(6),
		style.Background(theme.SurfaceContainer), style.Overflow(style.Clip),
		style.Shadow(theme.PopShadow),
	).OnClick(func() {}).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
			ui.Text(s.tr("/ 工作台斜杠命令", "/ Workbench Commands")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1))
			iconBtn("wb-slash-close", s.tr("关闭斜杠命令", "Close Slash Menu"), iconClose, iconStyle{size: 22, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 12}).OnClick(func() {
				ext.slashPopOpen = false
				ext.slashAutoOpened = false
				s.invalidate()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
		ui.ScrollView().Style(style.MaxHeight(listMaxH), style.Width(style.Fill), style.Shrink(1)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Padding(0, 0, 12, 0)).Children(func() {
				if len(builtIn) == 0 && len(slashSugs) == 0 {
					ui.Text(s.tr("无匹配的斜杠命令", "No matching slash commands")).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Padding(8, 6))
					return
				}
				for _, item := range builtIn {
					item := item
					ui.Row().Key("wb-sl-"+item.cmd).Style(
						style.Padding(6, 8), style.Radius(10), style.Gap(8), style.Align(style.Center),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(item.cmd).Children(func() {
						ui.Text(item.cmd).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary), style.NoShrink(true))
						ui.Text(item.desc).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.Grow(1), style.SingleLine(true))
					}).OnClick(func() {
						if strings.HasPrefix(strings.TrimSpace(s.console.inputDraft), "/") {
							s.setConsoleDraft("")
						}
						ext.slashPopOpen = false
						ext.slashAutoOpened = false
						item.run()
					})
				}
				if len(slashSugs) > 0 {
					if len(builtIn) > 0 {
						ui.Box().Style(style.Height(1), style.Margin(4, 2), style.Background(theme.Line))
					}
					limit := min(6, len(slashSugs))
					for i := 0; i < limit; i++ {
						sg := slashSugs[i]
						ui.Row().Key(fmt.Sprintf("wb-sl-sg-%d", i)).Style(
							style.Padding(6, 8), style.Radius(10), style.Gap(8), style.Align(style.Center),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(sg.label).Children(func() {
							ui.Text(sg.label).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
							if sg.why != "" {
								ui.Text(sg.why).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true), style.NoShrink(true))
							}
						}).OnClick(func() {
							ext.slashPopOpen = false
							ext.slashAutoOpened = false
							if sg.prompt != "" {
								if sg.fill {
									s.setConsoleDraft(sg.prompt)
									s.invalidate()
								} else {
									s.setConsoleDraft("")
									s.wbSendWithChips(sg.prompt)
								}
							} else {
								s.setConsoleDraft("")
								s.pickSuggestion(sg)
							}
						})
					}
				}
			})
		})
	})
}

func (s *Shell) consoleWbModelPopover(activeModel, activeThink string, pop wbPopoverLayout) {
	ext := wbExt(s)
	accent := s.consoleAccent()
	rec := s.activeSession()
	permMode := s.wbPermissionMode(rec)

	models := append([]string(nil), wbModelCatalog...)
	q := strings.ToLower(strings.TrimSpace(ext.modelQuery))

	applyModelThinking := func(newModel, newThink string) {
		s.wbApplyModelThinking(newModel, newThink)
	}

	stacked := ui.NewMemo(func() bool { w := pop.stage.Get().Width; return w > 0 && w < 476 })
	ui.Column().Key("c-wb-model-pop").Role(ui.RoleGroup).Label(s.tr("模型和权限", "Model and permissions")).Style(
		pop.place(456, 36, true), style.Radius(16), style.Overflow(style.Scroll),
		style.Background(theme.SurfaceContainer),
		style.Shadow(theme.PopShadow),
	).OnClick(func() {}).Children(func() {
		ui.Row().Style(style.Align(style.Stretch), style.Width(style.Fill), style.NoShrink(true), style.When(stacked.Get, style.Direction(style.Vertical))).Children(func() {
			// LEFT COLUMN: DeepSeek-only models + Git Worktree isolation toggle
			ui.Column().Key("wb-mp-left").Style(style.Width(226), style.When(stacked.Get, style.Width(style.Fill)), style.Padding(8), style.Gap(4), style.NoShrink(true)).Children(func() {
				s.bindInput("wb:model-search", &ext.modelQuery, func(string) { s.invalidate() }).
					Placeholder(s.tr("搜索 DeepSeek 模型…", "Filter DeepSeek models…")).
					Key("wb-model-search").
					Style(
						style.Width(style.Fill), style.Height(28), style.Padding(4, 10), style.Radius(999),
						style.FontSize(12.5), style.Background(theme.SurfaceLowest), style.BorderWidth(0),
					)
				shown := 0
				for _, m := range models {
					m := m
					if q != "" && !strings.Contains(strings.ToLower(m), q) {
						continue
					}
					shown++
					isSel := m == activeModel
					bg, fg := style.Transparent, theme.Ink
					if isSel {
						bg, fg = theme.SecContainer, theme.OnSecContainer
					}
					ui.Row().Key("wb-mod-"+m).Style(
						style.Padding(6, 8), style.Radius(10), style.Gap(6), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(func() style.Color {
							if isSel {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(m).Children(func() {
						ui.Text(m).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
						if isSel {
							ui.Text("✓").Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary), style.NoShrink(true))
						}
					}).OnClick(func() {
						applyModelThinking(m, wbClampThinkingForModel(m, activeThink))
						s.wbAppendLog("info", "model switched to "+m)
						ext.modelPopOpen = false
						s.invalidate()
					})
				}
				if shown == 0 {
					ui.Text(s.tr("无匹配模型", "No matching models")).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Padding(8, 6))
				}
			})

			ui.Box().Style(style.Width(1), style.When(stacked.Get, style.Width(style.Fill), style.Height(1)), style.Background(theme.Line), style.NoShrink(true))

			// RIGHT COLUMN: Real Thought_level + Real 3-Tier Permission Mode (ask / auto-safe / full)
			ui.Column().Key("wb-mp-right").Style(style.Grow(1), style.MinWidth(0), style.Padding(10), style.Gap(9), style.Background(style.Transparent)).Children(func() {
				// 3-Tier Permission Mode
				ui.Column().Style(style.Gap(3)).Children(func() {
					ui.Text(s.tr("执行权限 · Permission", "Permission")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
					permOpts := []struct{ id, lbl string }{
						{string(sandbox.ModeAsk), s.tr("逐步确认 · ask", "ask")},
						{string(sandbox.ModeAutoSafe), s.tr("安全自动 · auto-safe", "auto-safe")},
						{string(sandbox.ModeFull), s.tr("完全放行 · full", "full")},
					}
					for _, po := range permOpts {
						po := po
						on := permMode == po.id
						bg, fg := style.Transparent, theme.Ink2
						if on {
							bg, fg = theme.SecContainer, theme.OnSecContainer
						}
						ui.Row().Key("wb-perm-"+po.id).Style(
							style.Padding(4, 8), style.Radius(8), style.Align(style.Center),
							style.Background(bg), style.Hover(style.Background(func() style.Color {
								if on {
									return bg
								}
								return theme.SurfaceHigh
							}())),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(po.id).Children(func() {
							ui.Text(po.lbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							if rec != nil {
								rec.PermissionMode = po.id
								s.saveSessions()
							}
							s.SyncBackendsACPConfig()
							s.wbAppendLog("info", "permission_mode -> "+po.id)
							s.invalidate()
						})
					}
				})

				// Thinking Depth (exact levels supported by active DeepSeek model in pi-go)
				ui.Column().Style(style.Gap(3)).Children(func() {
					ui.Text(s.tr("思考深度", "Thinking Depth")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
					ui.Row().Style(style.Gap(4), style.Wrap(true)).Children(func() {
						for _, lv := range wbSupportedThinkingLevels(activeModel) {
							lv := lv
							on := activeThink == lv
							bg, fg, bcol := style.Transparent, theme.Ink2, theme.Outline
							if on {
								bg, fg, bcol = theme.SecContainer, theme.OnSecContainer, style.Transparent
							}
							ui.Box().Key("wb-think-"+lv).Style(
								style.Padding(3, 8), style.Radius(999), style.Background(bg),
								style.BorderWidth(1), style.BorderColor(bcol),
								style.Hover(style.Background(func() style.Color {
									if on {
										return bg
									}
									return theme.SurfaceHigh
								}())), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label("Thought " + lv).Children(func() {
								ui.Text(lv).Style(style.Font(mono), style.FontSize(11), style.FontWeight(func() style.Weight {
									if on {
										return 600
									}
									return 500
								}()), style.TextColor(fg))
							}).OnClick(func() {
								applyModelThinking(activeModel, lv)
								s.wbAppendLog("info", "thought_level -> "+lv)
								s.invalidate()
							})
						}
					})
				})

				ui.Spacer()
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					permBg, permFg := theme.OkBg, theme.OkFg
					if permMode == string(sandbox.ModeAsk) {
						permBg, permFg = theme.WaitBg, theme.WaitFg
					} else if permMode == string(sandbox.ModeFull) {
						permBg, permFg = theme.RunBg, theme.RunFg
					}
					ui.Text(s.tr("当前策略", "Active Policy")).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1))
					ui.Box().Key("wb-perm-badge").Style(style.Padding(1, 7), style.Radius(999), style.Background(permBg)).Children(func() {
						ui.Text(permMode).Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(permFg))
					})
				})
			})
		})
	})
}

func (s *Shell) consoleWbContextPicker(pop wbPopoverLayout) {
	ext := wbExt(s)
	accent := s.consoleAccent()

	ui.Column().Key("c-wb-ctx-pop").Role(ui.RoleGroup).Label(s.tr("选择上下文", "Select context")).Style(
		pop.place(380, 46, false), style.Padding(10), style.Radius(16), style.Gap(8),
		style.Background(theme.SurfaceContainer), style.Overflow(style.Clip),
		style.Shadow(theme.PopShadow),
	).OnClick(func() {}).Children(func() {
		// Header tabs: All / Files / Projects / Skills + Close
		ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
			tabs := []struct{ id, lbl string }{
				{"all", s.tr("全部", "All")},
				{"files", s.tr("文件 @", "Files")},
				{"projects", s.tr("项目 @", "Projects")},
				{"skills", s.tr("技能 $", "Skills")},
			}
			for _, tb := range tabs {
				tb := tb
				on := ext.ctxPickerTab == tb.id
				bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
				if on {
					bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
				}
				ui.Box().Key("wb-ctxt-"+tb.id).Style(
					style.Padding(3, 9), style.Radius(999), style.Background(bg),
					style.Hover(style.Background(func() style.Color {
						if on {
							return bg
						}
						return theme.SurfaceHigh
					}())), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(tb.lbl).Children(func() {
					ui.Text(tb.lbl).Style(style.FontSize(11), style.FontWeight(fw), style.TextColor(fg))
				}).OnClick(func() {
					ext.ctxPickerTab = tb.id
					s.invalidate()
				})
			}
			ui.Spacer()
			iconBtn("wb-ctx-close", s.tr("关闭选择器", "Close Picker"), iconClose, iconStyle{size: 22, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 12}).OnClick(func() {
				ext.ctxPickerOpen = false
				s.invalidate()
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		// Gather real items from workspace files, s.mem.ListProjects(false), s.skStore.List()
		var items []wbContextChip
		if ext.ctxPickerTab == "all" || ext.ctxPickerTab == "files" {
			for _, ef := range s.listWorkspaceFiles(6) {
				items = append(items, wbContextChip{
					kind:  "file",
					id:    "file:" + ef.rel,
					label: "@" + ef.rel,
					value: ef.rel,
				})
			}
		}
		if (ext.ctxPickerTab == "all" || ext.ctxPickerTab == "projects") && s.mem != nil {
			for _, p := range s.mem.ListProjects(false) {
				items = append(items, wbContextChip{
					kind:  "project",
					id:    "proj:" + p.ID,
					label: "@" + p.Title,
					value: p.ID,
				})
			}
		}
		if (ext.ctxPickerTab == "all" || ext.ctxPickerTab == "skills") && s.skStore != nil {
			if skills, err := s.skStore.List(); err == nil {
				for i, sk := range skills {
					if i >= 6 {
						break
					}
					items = append(items, wbContextChip{
						kind:  "skill",
						id:    "skill:" + sk.ID,
						label: "$" + sk.Name,
						value: sk.ID,
					})
				}
			}
		}

		// Live-filter by @query if triggered from composer typing
		if q := strings.ToLower(strings.TrimSpace(ext.ctxQuery)); q != "" {
			filtered := items[:0]
			for _, it := range items {
				if strings.Contains(strings.ToLower(it.label), q) || strings.Contains(strings.ToLower(it.value), q) {
					filtered = append(filtered, it)
				}
			}
			items = filtered
		}

		if len(items) == 0 {
			ui.Text(s.tr("暂无可引用的工作区文件、项目或技能", "No workspace files, projects, or skills found")).Style(
				style.FontSize(11), style.TextColor(theme.Ink3), style.Padding(8, 4),
			)
			return
		}

		ctxMaxH := float32(260)
		if s.console.wbTermOpen {
			ctxMaxH = 180
		}
		ui.ScrollView().Style(style.MaxHeight(ctxMaxH), style.Width(style.Fill), style.Shrink(1)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Padding(0, 0, 12, 0)).Children(func() {
				for _, it := range items {
					it := it
					sel := s.wbHasChip(it.id)
					kindTag := "@" + it.kind
					if it.kind == "skill" {
						kindTag = "$skill"
					}
					bg := style.Transparent
					if sel {
						bg = theme.SecContainer
					}
					ui.Row().Key("wb-ctx-item-"+it.id).Style(
						style.Padding(5, 8), style.Radius(10), style.Gap(8), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(func() style.Color {
							if sel {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(it.label).Children(func() {
						ui.Box().Style(style.Padding(1, 5), style.Radius(5), style.Background(theme.SurfaceLowest), style.NoShrink(true)).Children(func() {
							ui.Text(kindTag).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3))
						})
						ui.Text(it.label).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						if sel {
							ui.Text("✓").Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary), style.NoShrink(true))
						}
					}).OnClick(func() {
						if sel {
							s.wbRemoveChip(it.id)
						} else {
							s.wbAddChip(it)
						}
						if ext.ctxAutoOpened {
							if tok, _, ok := wbTrailingAtToken(s.console.inputDraft); ok {
								trimmed := strings.TrimSuffix(s.console.inputDraft, tok)
								s.setConsoleDraft(trimmed)
							}
							ext.ctxPickerOpen = false
							ext.ctxAutoOpened = false
							ext.ctxQuery = ""
						}
						s.invalidate()
					})
				}
			})
		})
	})
}

// ---------------------------------------------------------------------------
// 4b. Rewind Confirmation Modal
// ---------------------------------------------------------------------------

func (s *Shell) consoleWbRewindModal() {
	ext := wbExt(s)
	accent := s.consoleAccent()

	closeModal := func() {
		ext.rewindModalOpen = false
		s.invalidate()
	}

	ui.Box().Key("c-wb-rewind-modal").Style(
		style.Position(style.Absolute), style.Top(0), style.Right(0), style.Bottom(0), style.Left(0),
		style.Background(style.RGBA(18, 20, 26, 0.42)), style.ZIndex(50),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(closeModal).Children(func() {
		ui.Column().Key("c-wb-rewind-card").Role(ui.RoleGroup).Label(s.tr("回退确认", "Confirm rewind")).Style(
			style.Width(400), style.MaxWidth(style.Percent(94)), style.MaxHeight(style.Percent(94)), style.Overflow(style.Scroll), style.Padding(22, 24), style.Radius(28), style.Gap(12),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.PopShadow),
		).OnClick(func() {}).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("回退检查点 · 轮次 #%d", "Rewind Checkpoint · Turn #%d"), max(1, ext.rewindTurnNum))).Style(
				style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink),
			)
			ui.Text(s.tr("将截断此轮及之后的对话记录，并把该轮指令恢复到下方输入框中，便于重新编辑发送。", "Truncates messages from this turn onward and restores its prompt into the composer.")).Style(
				style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2),
			)
			preview := truncateRunes(strings.TrimSpace(ext.rewindPrompt), 120, "…")
			ui.Box().Style(style.Padding(10, 12), style.Radius(12), style.Background(theme.SurfaceLow)).Children(func() {
				ui.Text(preview).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink))
			})
			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				ui.Box().Key("wb-rw-cancel").Style(
					style.Padding(7, 14), style.Radius(999), style.Background(style.Transparent),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("取消", "Cancel")).Children(func() {
					ui.Text(s.tr("取消", "Cancel")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				}).OnClick(closeModal)
				ui.Box().Key("wb-rw-confirm").Style(
					style.Padding(7, 16), style.Radius(999), style.Background(accent.Primary),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("确认回退", "Confirm Rewind")).Children(func() {
					ui.Text(s.tr("确认回退", "Confirm Rewind")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(accent.OnPrimary))
				}).OnClick(func() {
					s.wbConfirmRewind()
				})
			})
		})
	})
}

// ---------------------------------------------------------------------------
// 5b. Thread Details Popover (Live Git Branch + Sync + Add Workbench Script)
// ---------------------------------------------------------------------------

func (s *Shell) consoleWbDetailsCard() {
	ext := wbExt(s)
	add, del := s.workbenchDiffTotals()
	branch := s.wbGitBranch(false)
	branchDisplay := branch
	if branchDisplay == "" {
		branchDisplay = s.tr("非 Git 目录", "Not a Git repo")
	}
	wsDir := "~"
	if wd := s.wbEffectiveWorkDir(s.activeSession()); wd != "" {
		wsDir = filepath.Base(wd)
	}
	ui.Column().Key("c-wb-details").Style(
		style.Position(style.Absolute), style.Top(48), style.Right(14), style.Width(264),
		style.Padding(6), style.Radius(16), style.Gap(2), style.ZIndex(35),
		style.Background(theme.SurfaceContainer),
		style.Shadow(theme.PopShadow),
	).Children(func() {
		detRow := func(k, lbl, right string, ico *ui.SVG, fn func()) {
			ui.Row().Key(k).Style(
				style.Padding(7, 9), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(lbl).Children(func() {
				ui.Icon(ico).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.NoShrink(true))
				ui.Text(lbl).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				if right != "" {
					ui.Text(right).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
				}
			}).OnClick(fn)
		}
		detRow("wbd-ws", s.tr("工作区 · ", "Workspace · ")+wsDir, "", lucide.Folder(), func() {
			s.console.wbDetailsOpen = false
			s.consoleSwitchView(cViewFiles)
		})
		detRow("wbd-branch", s.tr("Git 分支", "Git Branch"), branchDisplay, lucide.GitBranch(), func() {
			b := s.wbGitBranch(true)
			if b == "" {
				s.wbAppendLog("sync", "active workspace is not a git repository")
				s.wbNotify(s.tr("当前目录不是 Git 仓库", "Active directory is not a Git repository"))
			} else {
				s.wbAppendLog("sync", "checked git branch: "+b)
				s.wbNotify(s.tr("当前分支：", "Branch: ") + b)
			}
			s.invalidate()
		})
		if rec := s.activeSession(); rec != nil && strings.TrimSpace(rec.WorktreePath) != "" {
			detRow("wbd-wt-rm", s.tr("移除 Worktree（自动备份补丁）", "Remove Worktree (Backup Diff)"), strings.TrimPrefix(rec.WorktreeBranch, "agentlite/"), lucide.GitBranch(), func() {
				s.console.wbDetailsOpen = false
				s.wbRemoveWorktreeWithBackup()
			})
		} else if s.wbActiveGitDir() != "" {
			detRow("wbd-wt-add", s.tr("开启 Git Worktree 隔离", "Enable Git Worktree Isolation"), "", lucide.GitBranch(), func() {
				s.console.wbDetailsOpen = false
				s.wbToggleWorktree()
			})
		}
		detRow("wbd-proj", s.tr("管理关联项目", "Manage Projects"), "", iconWindow, func() {
			s.console.wbDetailsOpen = false
			s.consoleSwitchView(cViewProjects)
		})
		ui.Box().Style(style.Height(1), style.Margin(4, 6), style.Background(theme.Line))
		ui.Row().Key("wbd-diff").Style(
			style.Padding(7, 9), style.Radius(10), style.Gap(8), style.Align(style.Center),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("查看变更 Diff", "Changes Diff")).Children(func() {
			ui.Icon(lucide.Diff()).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.NoShrink(true))
			ui.Text(s.tr("查看变更 Diff", "Changes Diff")).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
			ui.Row().Style(style.Gap(4), style.NoShrink(true)).Children(func() {
				ui.Text(fmt.Sprintf("+%d", add)).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OkFg))
				ui.Text(fmt.Sprintf("-%d", del)).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.TomatoD))
			})
		}).OnClick(func() {
			s.console.wbDetailsOpen = false
			s.console.wbRightOpen = true
			s.console.sideTaskPaneOpen = false
			s.console.wbRightTab = "diff"
			s.refreshWorkbenchDiff()
			s.invalidate()
		})
		detRow("wbd-sync", s.tr("同步 / 刷新工作区状态", "Sync Workspace State"), "", lucide.RotateCcw(), func() {
			b := s.wbGitBranch(true)
			s.refreshWorkbenchDiff()
			if b == "" {
				s.wbAppendLog("sync", "workspace synced · non-git directory")
			} else {
				s.wbAppendLog("sync", fmt.Sprintf("workspace synced · branch=%s", b))
			}
			s.wbNotify(s.tr("工作区状态已同步", "Workspace state synced"))
			s.console.wbDetailsOpen = false
			s.invalidate()
		})
		detRow("wbd-script", s.tr("添加工作台脚本", "Add Workbench Script"), "", lucide.Terminal(), func() {
			s.console.wbDetailsOpen = false
			ext.scriptModalOpen = true
			s.invalidate()
		})
	})
}

func (s *Shell) consoleWbScriptModal() {
	ext := wbExt(s)
	accent := s.consoleAccent()

	ui.Box().Key("c-wb-script-modal").Style(
		style.Position(style.Absolute), style.Top(0), style.Right(0), style.Bottom(0), style.Left(0),
		style.Background(style.RGBA(18, 20, 26, 0.42)), style.ZIndex(50),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(func() {
		ext.scriptModalOpen = false
		s.invalidate()
	}).Children(func() {
		ui.Column().Role(ui.RoleGroup).Label(s.tr("脚本设置", "Script settings")).Style(
			style.Width(410), style.MaxWidth(style.Percent(94)), style.MaxHeight(style.Percent(94)), style.Overflow(style.Scroll), style.Padding(22, 24), style.Radius(28), style.Gap(12),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.PopShadow),
		).OnClick(func() {}).Children(func() {
			ui.Text(s.tr("添加工作台脚本", "Add Workbench Script")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr("保存常用校验脚本到工作区，或直接作为指令发送给工作台 Agent 执行。", "Save a quick script to workspace or dispatch it to the workbench agent.")).Style(
				style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2),
			)
			// Quick presets
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, cmd := range []string{"git status -sb", "go test ./...", "ls -la"} {
					cmd := cmd
					ui.Box().Key("wb-sc-pre-"+cmd).Style(
						style.Padding(4, 10), style.Radius(10), style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Outline),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(cmd).Children(func() {
						ui.Text(cmd).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2))
					}).OnClick(func() {
						s.setStr("wb:script-draft", &ext.scriptDraft, cmd)
						s.invalidate()
					})
				}
			})

			s.bindInput("wb:script-draft", &ext.scriptDraft, nil).
				Placeholder(s.tr("输入命令或脚本，如 go test ./...", "Enter command or script…")).
				Key("wb-script-input").
				Style(
					style.Width(style.Fill), style.Height(36), style.Padding(6, 12), style.Radius(12),
					style.Font(mono), style.FontSize(12.5), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
				)

			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				ui.Box().Key("wb-sc-cancel").Style(
					style.Padding(7, 14), style.Radius(999), style.Background(style.Transparent),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("取消", "Cancel")).Children(func() {
					ui.Text(s.tr("取消", "Cancel")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				}).OnClick(func() {
					ext.scriptModalOpen = false
					s.invalidate()
				})
				ui.Box().Key("wb-sc-run").Style(
					style.Padding(7, 14), style.Radius(999), style.Background(theme.SecContainer),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("立即运行", "Run Now")).Children(func() {
					ui.Text(s.tr("立即运行", "Run Now")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.OnSecContainer))
				}).OnClick(func() {
					cmdTxt := strings.TrimSpace(ext.scriptDraft)
					if cmdTxt == "" {
						msg := s.tr("请先输入要运行的命令或脚本", "Please enter a command or script first")
						s.wbNotify(msg)
						s.consoleToast(msg)
						s.invalidate()
						return
					}
					s.wbAppendLog("script", "dispatched workbench script: "+cmdTxt)
					s.setStr("wb:script-draft", &ext.scriptDraft, "")
					ext.scriptModalOpen = false
					s.wbSendWithChips(fmt.Sprintf(s.tr("请执行以下脚本并汇报结果：\n```sh\n%s\n```", "Run this script and report the output:\n```sh\n%s\n```"), cmdTxt))
				})
				ui.Box().Key("wb-sc-save").Style(
					style.Padding(7, 16), style.Radius(999), style.Background(accent.Primary), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("保存脚本", "Save Script")).Children(func() {
					ui.Text(s.tr("保存脚本", "Save Script")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(accent.OnPrimary))
				}).OnClick(func() {
					cmdTxt := strings.TrimSpace(ext.scriptDraft)
					if cmdTxt == "" {
						msg := s.tr("请先输入脚本内容再保存", "Please enter a script before saving")
						s.wbNotify(msg)
						s.consoleToast(msg)
						s.invalidate()
						return
					}
					if s.mem != nil && s.mem.Root() != "" {
						p := filepath.Join(s.mem.Root(), "workbench_scripts.md")
						prev, _ := os.ReadFile(p)
						next := string(prev) + fmt.Sprintf("- `%s` (added %s)\n", cmdTxt, s.wbNow().Format("2006-01-02 15:04"))
						_ = os.WriteFile(p, []byte(next), 0o644)
					}
					s.wbAppendLog("script", "saved workbench script: "+cmdTxt)
					s.wbNotify(s.tr("已保存工作台脚本", "Saved workbench script"))
					s.setStr("wb:script-draft", &ext.scriptDraft, "")
					ext.scriptModalOpen = false
					s.invalidate()
				})
			})
		})
	})
}

// ---------------------------------------------------------------------------
// 8. Collapsible Bottom Execution Log / Terminal Drawer
// ---------------------------------------------------------------------------

func (s *Shell) consoleWbTerminalDrawer() {
	s.consolePTYTerminalDrawer(220, s.consoleWbTraceLogsView)
}

func (s *Shell) consoleWbTraceLogsView() {
	ext := wbExt(s)
	ui.Column().Key("c-wb-term").Style(
		style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Background(theme.SurfaceLow),
	).Children(func() {
		ui.ScrollView().Key("c-wb-term-body").TrackScroll(s.consoleScrollState("wb-term-logs")).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.Column().Style(style.Padding(8, 14), style.Gap(3)).Children(func() {
				type termLine struct {
					at   time.Time
					text string
				}
				var merged []termLine
				for _, t := range s.trace.turns {
					for _, ev := range t.events {
						if !ext.logsClearedAt.IsZero() && !ev.start.After(ext.logsClearedAt) {
							continue
						}
						desc := ev.name
						if desc == "" {
							desc = strings.TrimSpace(ev.text)
						}
						desc = truncateRunes(desc, 90, "…")
						merged = append(merged, termLine{
							at:   ev.start,
							text: fmt.Sprintf("[%s] %s · %s", ev.start.Format("15:04:05"), ev.kind, desc),
						})
					}
				}
				for _, lg := range ext.logs {
					merged = append(merged, termLine{
						at:   lg.at,
						text: fmt.Sprintf("[%s] %s · %s", lg.at.Format("15:04:05"), lg.kind, lg.text),
					})
				}
				sort.SliceStable(merged, func(i, j int) bool {
					return merged[i].at.Before(merged[j].at)
				})
				for i, ln := range merged {
					ui.Text(ln.text).Key(fmt.Sprintf("wblg-%d", i)).Style(
						style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2),
					)
				}
				if len(merged) == 0 {
					ui.Text(s.tr("[已清空] 等待新的工作台事件…", "[cleared] Waiting for workbench events…")).Style(
						style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3),
					)
				}
			})
		})
	})
}

// ---------------------------------------------------------------------------
// 6 & 7. Workbench right panel and workspace tabs
// ---------------------------------------------------------------------------

func (s *Shell) consoleWbRightPanel() {
	ext := wbExt(s)
	rp := ui.Column().Key("c-wb-right").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLow))
	rpSize := rp.Size()
	rp.Children(func() {
		s.consoleWbHeader(rpSize)
		switch s.console.wbRightTab {
		case "", "launcher":
			s.consoleWbLauncherSurface()
		case "files", "preview":
			hasDoc := (s.artifactUI != nil && s.artifactUI.board != nil && s.artifactUI.board.doc != nil && s.artifactUI.board.doc.session == s.activeSessID()) || s.hasActiveStudioArtifact()
			showSideBySide := ui.NewMemo(func() bool {
				if !hasDoc || !ext.explorerOpen {
					return false
				}
				w := rpSize.Get().Width
				if w > 0 {
					ext.lastRightW = w
				} else if ext.lastRightW > 0 {
					w = ext.lastRightW
				} else if s.console.rightWidth != nil && s.console.rightWidth.Peek() > 0 {
					w = s.console.rightWidth.Peek()
				} else {
					return ext.explorerSideBySide
				}
				return w >= 540
			})
			ui.DynamicOn(showSideBySide.Get, func(split bool) {
				ext.explorerSideBySide = split
				if split {
					ui.Row().Key("wbr-files-split").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
						ui.Box().Key("wbr-exp-col").Style(
							style.Width(210), style.Height(style.Fill), style.NoShrink(true),
							style.BorderWidth(0, 1, 0, 0), style.BorderColor(theme.Line),
						).Children(func() {
							s.consoleWbExplorerPane(true)
						})
						ui.Column().Key("wbr-prev-col").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
							s.consoleWbPreviewSurface()
						})
					})
					return
				}
				if s.console.wbRightTab == "preview" && hasDoc {
					s.consoleWbPreviewSurface()
				} else {
					s.consoleWbExplorerPane(false)
				}
			})
		default:
			ui.ScrollView().Key("c-wb-rp-body-"+s.console.wbRightTab).TrackScroll(s.consoleScrollState("wb-rp:"+s.console.wbRightTab)).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				switch s.console.wbRightTab {
				case "diff":
					s.consoleWbDiffSurface()
				case "outputs":
					s.consoleWbOutputsSurface()
				case "subagents":
					s.consoleWbSubagentsSurface()
				default:
					s.consoleWbExplorerPane(false)
				}
			})
		}
	})
}

func (s *Shell) wbToggleExplorerPane() {
	ext := wbExt(s)
	if ext.explorerSideBySide || (!ext.explorerOpen && s.console.wbRightTab == "preview" && s.console.rightWidth != nil && s.console.rightWidth.Peek() >= 540) {
		ext.explorerOpen = !ext.explorerOpen
		s.invalidateRight()
		return
	}
	s.wbOpenDockTab("files")
}

func (s *Shell) wbToggleTerminal() {
	s.console.wbTermOpen = false
	ptyExt(s).setWantFocus(false)
	s.invalidateRight()
}

func (s *Shell) wbOpenDockTab(id string) {
	if id == "files" && s.console.wbRightTab == "files" {
		if (s.artifactUI != nil && s.artifactUI.board != nil && s.artifactUI.board.doc != nil && s.artifactUI.board.doc.session == s.activeSessID()) || s.hasActiveStudioArtifact() {
			id = "preview"
		}
	}
	switch id {
	case "files", "diff", "outputs", "subagents", "preview":
	default:
		id = "files"
	}
	wbExt(s).headerMoreOpen.Set(false)
	s.console.wbRightTab = id
	if id == "diff" {
		s.refreshWorkbenchDiff()
	}
	s.invalidateRight()
}

type wbDockTabSpec struct {
	id  string
	zh  string
	en  string
	ico *ui.SVG
	dot bool
}

func (s *Shell) consoleWbHeader(rpSize ui.Reader[ui.Size]) {
	ext := wbExt(s)
	if ext.headerMoreOpen == nil {
		ext.headerMoreOpen = ui.NewSignal(false)
	}
	allTabs := []wbDockTabSpec{
		{id: "files", zh: "文件", en: "Files", ico: lucide.FolderTree()},
		{id: "diff", zh: "变更", en: "Changes", ico: lucide.FileDiff(), dot: len(s.console.wbDiffCache) > 0},
		{id: "outputs", zh: "成果", en: "Outputs", ico: lucide.PanelRight()},
		{id: "subagents", zh: "子代理", en: "Subagents", ico: lucide.Users(), dot: s.hasRunningSubagent()},
	}
	isActive := func(id string) bool {
		return id == s.console.wbRightTab || (id == "files" && s.console.wbRightTab == "preview")
	}

	// 3-tier responsive mode: 0=wide (icon+label), 1=medium (icon only), 2=narrow (2 icons + vertical overflow menu)
	tier := ui.NewMemo(func() int {
		w := rpSize.Get().Width
		if w > 0 {
			ext.lastRightW = w
		} else if ext.lastRightW > 0 {
			w = ext.lastRightW
		} else if s.console.rightWidth != nil && s.console.rightWidth.Peek() > 0 {
			w = s.console.rightWidth.Peek()
		}
		if w <= 0 || w >= 380 {
			return 0
		}
		if w >= 265 {
			return 1
		}
		return 2
	})

	ui.Row().Key("wbr-header").Role(ui.RoleGroup).Label(s.tr("工作台面板", "Workbench panel")).Style(
		style.Width(style.Fill), style.Height(40), style.NoShrink(true), style.Align(style.Center), style.Padding(0, 6), style.Gap(4),
		style.Background(theme.SurfaceLow), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Key("wbr-tabs").Style(style.Grow(1), style.MinWidth(0), style.Height(38), style.Gap(2), style.Align(style.Center)).Children(func() {
			ui.DynamicOn(tier.Get, func(mode int) {
				renderTab := func(t wbDockTabSpec, showText bool) {
					name := s.tr(t.zh, t.en)
					active := isActive(t.id)
					fg, bg := theme.Ink2, style.Transparent
					if active {
						fg, bg = theme.Ink, theme.SurfaceHigh
					}
					padH := float32(8)
					if !showText {
						padH = 7
					}
					b := ui.Row().Key("wbr-tab-"+t.id).Role(ui.RoleButton).Label(t.en).Tooltip(name).Focusable().Style(
						style.Align(style.Center), style.Height(28), style.Gap(5), style.Padding(0, padH), style.Radius(9), style.NoShrink(true),
						style.Background(bg), style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.SurfaceHigh)),
					).OnClick(func() { s.wbOpenDockTab(t.id) })
					if active {
						b.Current(ui.CurrentPage)
					}
					b.Children(func() {
						ui.Icon(t.ico).Style(style.TextColor(fg), style.FontSize(14), style.NoShrink(true))
						if showText {
							ui.Text(name).Style(style.SingleLine(true), style.FontSize(12.5), style.FontWeight(500), style.TextColor(fg), style.NoShrink(true))
						}
						if t.dot {
							ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(theme.Blue), style.NoShrink(true))
						}
					})
				}

				if mode < 2 {
					for _, t := range allTabs {
						renderTab(t, mode == 0)
					}
					return
				}
				// Narrow (<265px): keep 2 primary icons visible + "..." vertical icon+label popover
				visible := []wbDockTabSpec{allTabs[0], allTabs[1]}
				overflow := []wbDockTabSpec{allTabs[2], allTabs[3]}
				for i, ot := range overflow {
					if isActive(ot.id) {
						visible[1], overflow[i] = ot, visible[1]
						break
					}
				}
				for _, t := range visible {
					renderTab(t, false)
				}
				moreBtn := iconBtn("wbr-tab-more", s.tr("更多面板", "More panels"), lucide.Ellipsis(), iconStyle{
					size: 28, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14,
					on: theme.SurfaceHigh, onFg: theme.Ink, isOn: ext.headerMoreOpen.Peek(),
				}).OnClick(func() {
					ext.headerMoreOpen.Set(!ext.headerMoreOpen.Peek())
				})
				ui.PopoverBase(moreBtn, ext.headerMoreOpen, func(panel ui.Element) {
					panel.Key("wbr-tabs-more-pop").Style(
						style.Width(148), style.Padding(5), style.Radius(12), style.Gap(2),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Shadow(theme.PopShadow),
					)
					ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
						for _, ot := range overflow {
							ot := ot
							name := s.tr(ot.zh, ot.en)
							act := isActive(ot.id)
							bg, fg := style.Transparent, theme.Ink
							if act {
								bg, fg = theme.SecContainer, theme.OnSecContainer
							}
							ui.Row().Key("wbr-more-"+ot.id).Role(ui.RoleButton).Label(ot.en).Style(
								style.Width(style.Fill), style.Height(30), style.Padding(0, 9), style.Gap(8),
								style.Radius(8), style.Align(style.Center), style.Background(bg),
								style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
							).Children(func() {
								ui.Icon(ot.ico).Style(style.FontSize(14), style.TextColor(fg), style.NoShrink(true))
								ui.Text(name).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
								if ot.dot {
									ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(theme.Blue), style.NoShrink(true))
								}
							}).OnClick(func() {
								s.wbOpenDockTab(ot.id)
							})
						}
					})
				}, ui.Placement{Side: ui.SideBottom, Offset: 4, EdgeMargin: 8})
			})
		})
		iconBtn("wbr-close", s.tr("关闭右侧面板", "Close Right Panel"), iconClose,
			iconStyle{size: 24, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14}).Style(style.NoShrink(true)).OnClick(func() {
			s.console.wbRightOpen = false
			s.invalidate()
		})
	})
}

func (s *Shell) consoleWbLauncherSurface() {
	ui.Column().Key("wbr-launch").Style(
		style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Padding(24),
		style.Align(style.Center), style.Justify(style.Center), style.Gap(12), style.Overflow(style.Scroll),
	).Children(func() {
		ui.Text(s.tr("打开面板", "Open Panel")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Column().Style(style.Width(240), style.Gap(3)).Children(func() {
			row := func(id, name string, ico *ui.SVG) {
				ui.Row().Key("wbl-"+id).Role(ui.RoleButton).Label(name).Focusable().Style(
					style.Padding(8, 10), style.Radius(10), style.Gap(9), style.Align(style.Center),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Icon(ico).Style(style.FontSize(14), style.TextColor(theme.Ink2))
					ui.Text(name).Style(style.Grow(1), style.SingleLine(true), style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
				}).OnClick(func() {
					s.wbOpenDockTab(id)
				})
			}
			row("preview", s.tr("产物预览 Preview", "Preview"), lucide.Globe())
			row("files", s.tr("工作区文件 Files", "Files"), lucide.FolderTree())
			row("diff", s.tr("代码变更 Diff", "Changes"), lucide.FileDiff())
			row("outputs", s.tr("会话成果 Outputs", "Outputs"), lucide.PanelRight())
			row("subagents", s.tr("子代理 Subagents", "Subagents"), lucide.Users())
		})
	})
}

// ---------------------------------------------------------------------------
// 6. Diff Surface: Hunk Gap Separators + File-Switcher Chips + Refresh +
//    Inline Review Annotations (clean tonal cards, ZERO thick border-left!)
// ---------------------------------------------------------------------------

func (s *Shell) consoleWbDiffSurface() {
	ext := wbExt(s)
	add, del := s.workbenchDiffTotals()

	ui.Column().Key("wbr-diff").Style(style.Width(style.Fill)).Children(func() {
		// Header bar with totals + Refresh button
		ui.Row().Style(
			style.Padding(8, 12), style.Align(style.Center), style.Gap(8),
			style.Background(theme.SurfaceLow),
		).Children(func() {
			ui.Text(s.tr("相对 HEAD 的变更", "Changes vs HEAD")).Style(style.SingleLine(true), style.MinWidth(0), style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
				ui.Text(fmt.Sprintf("+%d", add)).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OkFg))
				ui.Text(fmt.Sprintf("-%d", del)).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.TomatoD))
			})
			ui.Row().Key("wb-diff-refresh").Style(
				style.Padding(3, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("刷新 Diff", "Refresh Diff")).Children(func() {
				ui.Icon(lucide.RotateCcw()).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				ui.Text(s.tr("刷新", "Refresh")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				s.refreshWorkbenchDiff()
				s.invalidateRight()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		if len(s.console.wbDiffCache) == 0 {
			ui.Column().Style(style.Padding(24, 16), style.Gap(8)).Children(func() {
				ui.Text(s.tr("当前工作区暂无未提交 Git 变更", "No uncommitted git changes in workspace")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				ui.Text(s.tr("当你在工作台让 Agent 修改代码或文档后，这里会实时展示带行号的统一 Diff。", "Edits made by the agent in this workspace appear here as line-numbered diffs.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.LineHeight(1.5))
			})
			return
		}

		// Clear stale selected file if it no longer exists in wbDiffCache so
		// neither the chip bar nor the diff list can ever get stuck blank.
		if ext.diffSelectedFile != "" {
			found := false
			for i := range s.console.wbDiffCache {
				if s.console.wbDiffCache[i].path == ext.diffSelectedFile {
					found = true
					break
				}
			}
			if !found {
				ext.diffSelectedFile = ""
			}
		}

		// Multi-file switcher chips
		if len(s.console.wbDiffCache) > 1 {
			ui.Row().Key("wb-diff-chips").Style(
				style.Padding(8, 10), style.Gap(5), style.Wrap(true), style.Background(theme.SurfaceLow),
			).Children(func() {
				allOn := ext.diffSelectedFile == ""
				allBg, allFg := theme.SurfaceLowest, theme.Ink2
				if allOn {
					allBg, allFg = theme.SecContainer, theme.OnSecContainer
				}
				ui.Box().Key("wb-df-chip-all").Style(
					style.Padding(3, 9), style.Radius(999), style.Background(allBg),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("全部 (%d)", "All (%d)"), len(s.console.wbDiffCache))).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("全部 (%d)", "All (%d)"), len(s.console.wbDiffCache))).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(allFg))
				}).OnClick(func() {
					ext.diffSelectedFile = ""
					s.invalidateRight()
				})

				for i := range s.console.wbDiffCache {
					df := s.console.wbDiffCache[i]
					on := ext.diffSelectedFile == df.path
					bg, fg := theme.SurfaceLowest, theme.Ink2
					if on {
						bg, fg = theme.SecContainer, theme.OnSecContainer
					}
					chipLbl := filepath.Base(df.path)
					ui.Box().Key(fmt.Sprintf("wb-df-chip-%d", i)).Style(
						style.Padding(3, 9), style.Radius(999), style.Background(bg),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(chipLbl).Children(func() {
						ui.Text(fmt.Sprintf("%s +%d -%d", chipLbl, df.add, df.del)).Style(style.SingleLine(true), style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(fg))
					}).OnClick(func() {
						ext.diffSelectedFile = df.path
						s.console.wbDiffCache[i].open = true
						s.invalidateRight()
					})
				}
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
		}

		for i := range s.console.wbDiffCache {
			if ext.diffSelectedFile != "" && ext.diffSelectedFile != s.console.wbDiffCache[i].path {
				continue
			}
			s.consoleWbDiffFileBlock(i)
		}
	})
}

// consoleWbDiffFileBlock renders one changed file: its header, its lines and
// its review notes.
func (s *Shell) consoleWbDiffFileBlock(idx int) {
	ext := wbExt(s)
	accent := s.consoleAccent()
	df := &s.console.wbDiffCache[idx]
	notes := ext.reviewNotes[df.path]
	ui.Column().Key(fmt.Sprintf("wbdf-%d", idx)).Style(style.Width(style.Fill)).Children(func() {
		ui.Row().Style(
			style.Padding(7, 10), style.Gap(6), style.Align(style.Center),
			style.Background(theme.Paper2), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(df.path).Children(func() {
			chev := iconNext
			if df.open {
				chev = lucide.ChevronDown()
			}
			ui.Icon(chev).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
			ui.Text(df.path).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
			ui.Row().Style(style.Gap(5), style.NoShrink(true)).Children(func() {
				ui.Text(fmt.Sprintf("+%d", df.add)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.OkFg))
				ui.Text(fmt.Sprintf("-%d", df.del)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.TomatoD))
			})
		}).OnClick(func() {
			df.open = !df.open
			s.invalidateRight()
		})
		if df.open {
			ui.Column().Style(style.Background(theme.Elevated), style.Padding(4, 0)).Children(func() {
				for li, l := range df.lines {
					if l.kind == "gap" {
						ui.Row().Key(fmt.Sprintf("wbdl-%d-%d", idx, li)).Style(
							style.Padding(3, 12), style.Background(theme.Paper2), style.Justify(style.Center),
						).Children(func() {
							ui.Text(l.text).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
						})
						continue
					}
					bg, fg, lnBg, lnFg, prefix := style.Transparent, theme.Ink2, style.Transparent, theme.Ink3, " "
					if l.kind == "add" {
						bg, fg, lnBg, lnFg, prefix = theme.OkBg.Alpha(0.50), theme.OkFg, theme.OkBg.Alpha(0.85), theme.OkFg, "+"
					} else if l.kind == "del" {
						bg, fg, lnBg, lnFg, prefix = theme.ErrBg.Alpha(0.55), theme.ErrFg, theme.ErrBg.Alpha(0.90), theme.ErrFg, "-"
					}
					ui.Row().Key(fmt.Sprintf("wbdl-%d-%d", idx, li)).Style(style.Background(bg), style.Align(style.Stretch)).Children(func() {
						if s.artifactSvc != nil && df.selection == l.ln && l.kind != "del" {
							lnBg, lnFg = theme.SecContainer, theme.OnSecContainer
						}
						number := ui.Box().Style(style.Width(36), style.Padding(1, 6), style.Background(lnBg), style.NoShrink(true)).Children(func() {
							ui.Text(fmt.Sprintf("%3d", l.ln)).Style(style.Font(mono), style.FontSize(11), style.TextColor(lnFg))
						})
						if s.artifactSvc != nil {
							if l.kind != "del" {
								number.Role(ui.RoleButton).Label(fmt.Sprintf("Select %s L%d", df.path, l.ln)).Tooltip(s.tr("选起始行，再点末行 +", "Select start, then + on end line")).Style(style.Cursor(style.CursorPointer)).OnClick(func() {
									if df.selection == l.ln {
										df.selection = 0
									} else {
										df.selection = l.ln
									}
									s.invalidateRight()
								})
							}
							commentLabel := fmt.Sprintf("Comment %s L%d", df.path, l.ln)
							if l.kind == "del" {
								commentLabel += " (deleted)"
							}
							mini(fmt.Sprintf("diff-comment-%d-%d", idx, li), "+").Style(style.Padding(0, 4), style.MinHeight(16)).Label(commentLabel).OnClick(func() {
								first := df.selection
								df.selection = 0
								s.artifactDiffComment(df.path, l, first)
							})
						}
						ui.Text(prefix+" "+l.text).Style(style.Font(mono), style.FontSize(11), style.TextColor(fg), style.Padding(1, 8), style.Grow(1), style.MinWidth(0))
					})
				}

				if s.artifactSvc != nil {
					s.artifactDiffReview(df.path)
					return
				}
				// In-memory notes for installations without an artifact store.
				ui.Column().Style(style.Padding(8, 10, 6, 10), style.Gap(6)).Children(func() {
					for _, n := range notes {
						n := n
						ui.Column().Key(fmt.Sprintf("wb-rn-%d", n.id)).Style(
							style.Padding(8, 10), style.Radius(10), style.Gap(6),
							style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
								ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(accent.Container)).Children(func() {
									ui.Text(s.tr("行内评审批注", "Review Note")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(accent.OnContainer))
								})
								ui.Text(n.createdAt.Format("15:04")).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3))
								ui.Spacer()
								ui.Box().Key(fmt.Sprintf("wb-rn-send-%d", n.id)).Style(
									style.Padding(2, 7), style.Radius(999), style.Background(theme.SurfaceLowest),
									style.BorderWidth(1), style.BorderColor(theme.Outline), style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(s.tr("发给工作台 Agent", "Send to Agent")).Children(func() {
									ui.Text(s.tr("发给工作台 Agent", "Send to Agent")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
								}).OnClick(func() {
									prompt := fmt.Sprintf(s.tr("请处理针对 %s 的代码评审批注：%s", "Please address this review note on %s: %s"), df.path, n.text)
									s.wbSendWithChips(prompt)
								})
								ui.Box().Key(fmt.Sprintf("wb-rn-del-%d", n.id)).Style(
									style.Padding(1, 5), style.Radius(5), style.Hover(style.Background(theme.Paper3)),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("删除批注 #%d", "Delete note #%d"), n.id)).Children(func() {
									ui.Text("×").Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
								}).OnClick(func() {
									cur := ext.reviewNotes[df.path]
									kept := cur[:0]
									for _, item := range cur {
										if item.id != n.id {
											kept = append(kept, item)
										}
									}
									ext.reviewNotes[df.path] = kept
									s.invalidateRight()
								})
							})
							ui.Text(n.text).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink))
						})
					}

					if ext.reviewInputFile == df.path {
						ui.Column().Key("wb-rn-form").Style(
							style.Padding(8, 10), style.Radius(10), style.Gap(6),
							style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							s.bindInput("wb:review-draft", &ext.reviewDraft, nil).
								Placeholder(s.tr("输入针对此文件的评审批注…", "Write an inline review annotation…")).
								Key("wb-rn-input").
								Style(
									style.Width(style.Fill), style.Height(30), style.Padding(5, 8), style.Radius(8),
									style.FontSize(12.5), style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
								)
							ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
								ui.Box().Key("wb-rn-cancel").Style(
									style.Padding(4, 9), style.Radius(7), style.Hover(style.Background(theme.Paper3)),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(s.tr("取消", "Cancel")).Children(func() {
									ui.Text(s.tr("取消", "Cancel")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
								}).OnClick(func() {
									ext.reviewInputFile = ""
									s.setStr("wb:review-draft", &ext.reviewDraft, "")
									s.invalidateRight()
								})
								ui.Box().Key("wb-rn-save").Style(
									style.Padding(4, 12), style.Radius(999), style.Background(accent.Primary),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(s.tr("保存批注", "Save Note")).Children(func() {
									ui.Text(s.tr("保存批注", "Save Note")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnPrimary))
								}).OnClick(func() {
									txt := strings.TrimSpace(ext.reviewDraft)
									if txt == "" {
										return
									}
									ext.nextNoteID++
									ext.reviewNotes[df.path] = append(ext.reviewNotes[df.path], wbReviewNote{
										id:        ext.nextNoteID,
										file:      df.path,
										text:      txt,
										createdAt: s.wbNow(),
									})
									ext.reviewInputFile = ""
									s.setStr("wb:review-draft", &ext.reviewDraft, "")
									s.wbAppendLog("review", fmt.Sprintf("annotated %s: %s", df.path, txt))
									s.wbNotify(s.tr("已添加评审批注", "Review note saved"))
									s.invalidateRight()
								})
							})
						})
					} else {
						ui.Box().Key(fmt.Sprintf("wb-rn-add-%d", idx)).Style(
							style.Padding(5, 9), style.Radius(8), style.Background(theme.Paper2),
							style.Hover(style.Background(accent.Container)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("+ 添加行内评审批注", "+ Add inline review note")).Children(func() {
							ui.Text(s.tr("+ 添加行内评审批注", "+ Add inline review note")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
						}).OnClick(func() {
							ext.reviewInputFile = df.path
							s.setStr("wb:review-draft", &ext.reviewDraft, "")
							s.invalidateRight()
						})
					}
				})
			})
		}
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
	})
}

// ---------------------------------------------------------------------------
// 7. Workspace files, session outputs and document preview
// ---------------------------------------------------------------------------

func (s *Shell) consoleWbFilesSurface() {
	entries := s.listWorkspaceFiles(40)
	ui.Column().Key("wbr-files").Style(style.Padding(12), style.Gap(8)).Children(func() {
		ui.Text(s.tr("工作区文件", "Workspace Files")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3), style.Padding(0, 6, 2, 6))
		if len(entries) == 0 {
			ui.Text(s.tr("工作区暂无文件", "No workspace files yet")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.Padding(8, 6))
			return
		}

		groups := map[string][]wsFileEntry{}
		var dirs []string
		for _, ef := range entries {
			d := filepath.Dir(ef.rel)
			if _, ok := groups[d]; !ok {
				dirs = append(dirs, d)
			}
			groups[d] = append(groups[d], ef)
		}
		sort.Slice(dirs, func(i, j int) bool {
			if dirs[i] == "." {
				return true
			}
			if dirs[j] == "." {
				return false
			}
			return dirs[i] < dirs[j]
		})

		for _, dir := range dirs {
			files := groups[dir]
			sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
			dirLbl := dir + "/"
			if dir == "." {
				dirLbl = s.tr("根目录 /", "root /")
			}
			ui.Column().Key("wbfg-" + dir).Style(style.Gap(2)).Children(func() {
				ui.Row().Style(style.Padding(4, 6), style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Icon(lucide.Folder()).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Text(dirLbl).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.Grow(1), style.SingleLine(true))
					ui.Text(fmt.Sprintf("%d", len(files))).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3))
				})
				for _, ef := range files {
					ef := ef
					ui.Row().Key("wbf-"+ef.rel).Style(
						style.Padding(6, 8, 6, 18), style.Radius(10), style.Gap(8), style.Align(style.Center),
						style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(ef.rel).Children(func() {
						ui.Icon(iconRule).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.NoShrink(true))
						ui.Text(filepath.Base(ef.rel)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
						ui.Text(ef.sizeStr).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
					}).OnClick(func() {
						_ = s.artifacts().Open(OpenArtifactIntent{Path: ef.abs, Origin: "files"})
					})
				}
			})
		}
	})
}

type wbOutputs struct {
	artifacts  []artifact.Artifact
	deliveries []artifact.DeliveryRecord
	err        error
}

func (s *Shell) consoleWbOutputsSurface() {
	svc, sid := s.artifactSvc, s.activeSessID()
	ui.Column().Key("wbr-outputs").Style(style.Width(style.Fill), style.Padding(12), style.Gap(6)).Children(func() {
		studioItems := s.workspaceStudioArtifacts()
		if len(studioItems) > 0 {
			lab(s.tr("工坊交互产物", "Studio Artifacts"))
			for _, stItem := range studioItems {
				stItem := stItem
				label := stItem.Title + " · " + stItem.Type
				ui.Row().Key("wbr-studio-out-"+filepath.Base(stItem.Root)).Role(ui.RoleButton).Label(label).Tooltip(stItem.Root).Focusable().Style(
					style.Padding(6, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Icon(iconRule).Style(style.FontSize(12.5), style.TextColor(theme.Tomato), style.NoShrink(true))
					ui.Text(label).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
					ui.Icon(iconNext).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.NoShrink(true))
				}).OnClick(func() {
					s.wbSelectStudioArtifact(stItem.Root)
				})
			}
		}
		// An empty session filter would list artifacts from every thread.
		if svc == nil || sid == "" {
			if len(studioItems) == 0 {
				fine(s.tr("暂无成果", "No outputs yet"))
			}
			return
		}
		load := func() wbOutputs {
			list, err := svc.List(artifact.ListFilter{SessionID: sid})
			if err != nil {
				return wbOutputs{err: err}
			}
			deliveries, err := svc.ListDeliveries(sid)
			return wbOutputs{artifacts: list, deliveries: deliveries, err: err}
		}
		render := func(out wbOutputs) {
			if out.err != nil {
				fine(out.err.Error())
				return
			}
			if len(out.artifacts)+len(out.deliveries) == 0 {
				if len(studioItems) == 0 {
					fine(s.tr("暂无成果", "No outputs yet"))
				}
				return
			}
			row := func(key, name, kind string, in OpenArtifactIntent) {
				ui.Row().Key("wbr-output-"+key).Role(ui.RoleButton).Label(name).Tooltip(name).Focusable().Style(
					style.Padding(6, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Icon(iconRule).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Text(name).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
					ui.Icon(iconNext).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.NoShrink(true))
				}).OnClick(func() {
					in.SessionID, in.Origin, in.Host = sid, "outputs", HostBoard
					_ = s.artifacts().Open(in)
				})
			}
			if len(out.artifacts) > 0 {
				lab(s.tr("会话成果", "Artifacts"))
				for _, a := range out.artifacts {
					row("artifact-"+a.ID, a.Title, a.Kind, OpenArtifactIntent{ArtifactID: a.ID})
				}
			}
			// Deliveries are immutable. Use the delivery ID even when the
			// corresponding working artifact has since changed.
			if len(out.deliveries) > 0 {
				lab(s.tr("交付文件", "Delivered files"))
				for _, d := range out.deliveries {
					name := d.Name
					if name == "" {
						name = s.tr("未命名文件", "Untitled file")
					}
					row("delivery-"+d.ID, name, d.Kind, OpenArtifactIntent{DeliveryID: d.ID})
				}
			}
		}
		if s.panel == nil {
			render(load())
			return
		}
		outputs := ui.NewAsync(nil, func(context.Context, struct{}) (wbOutputs, error) { return load(), nil })
		ui.Dynamic(func() { render(outputs.Get()) })
	})
}

func (s *Shell) consoleWbPreviewSurface() {
	// A compact card mounts Builder and Studio live in its own window. Other
	// viewers belong to the Console's window and open from a link.
	linkOnly := s.currentSurfaceHost() == HostFloatingCard && !s.isCompactCardViewport()
	if bRes, bAll, ok := s.activeBuilderAppForWorkbench(); ok {
		if s.console.xrayMode {
			fine("Slot · workbench.artifactViewer (artifacts-builder)")
		}
		if linkOnly {
			mini("av-builder-pop", bRes.Title).OnClick(func() { _ = openSafeFeedURL(bRes.ViewURL) })
			return
		}
		s.renderWorkbenchBuilderApp(bRes, bAll)
		return
	}
	if soRes, soAll, ok := s.activeStrictOfficeForWorkbench(); ok {
		if s.console.xrayMode {
			fine("Slot · workbench.artifactViewer (strict-office)")
		}
		if s.currentSurfaceHost() == HostFloatingCard {
			mini("av-strictoffice-pop", soRes.Name).OnClick(func() { _ = openSafeFeedURL(soRes.ViewURL) })
			return
		}
		s.renderWorkbenchStrictOffice(soRes, soAll)
		return
	}
	if studioRes, studioAll, ok := s.activeStudioArtifactForWorkbench(); ok {
		if s.console.xrayMode {
			fine("Slot · workbench.artifactViewer (artifact-studio)")
		}
		if linkOnly {
			mini("av-studio-pop", studioRes.Title).OnClick(func() { _ = openSafeFeedURL(studioRes.ViewURL) })
			return
		}
		s.renderWorkbenchStudioArtifact(studioRes, studioAll)
		return
	}
	h := s.artifacts().board
	if h == nil || h.doc.session != s.activeSessID() {
		emptyState(s.tr("从 Files 选择文件预览。", "Select a file in Files."))
		return
	}
	if studioAll := s.workspaceStudioArtifacts(); len(studioAll) > 0 {
		ui.Row().Key("wbr-back-to-studio").Style(
			style.Width(style.Fill), style.Padding(5, 10), style.Gap(6), style.Align(style.Center),
			style.Background(theme.SurfaceLowest), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Text(s.tr("当前工作区包含交互工坊画布：", "Studio artifacts available:")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
			for _, item := range studioAll {
				item := item
				ui.Box().Key("wbr-jump-st-"+filepath.Base(item.Root)).Role(ui.RoleButton).Label(item.Title).Style(
					style.Padding(2, 8), style.Radius(999), style.Background(theme.RunBg), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Text(item.Title).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.RunFg))
				}).OnClick(func() {
					s.wbSelectStudioArtifact(item.Root)
				})
			}
		})
	}
	if s.console.xrayMode {
		fine("Slot · workbench.artifactViewer")
	}
	// A detached Chat surface is its own native window. Leave the
	// console's editor and WebView mounted only in their owner.
	if s.currentSurfaceHost() == HostFloatingCard {
		mini("av-chat-pop", h.doc.meta.Title).OnClick(func() { _, _ = s.TearOutSurface("artifact:" + h.doc.meta.ID) })
		return
	}
	h.win = s.console.win
	// Capture the file scope only while constructing this viewer's options.
	// Conversation Markdown must keep resolving against its own session.
	prev := s.console.markdownPreview
	s.console.markdownPreview = h.doc
	defer func() { s.console.markdownPreview = prev }()
	if h.where == HostBoard && s.isWorkbenchSessionActive() && (s.console.wbRightTab == "preview" || s.console.wbRightTab == "files") {
		s.renderWorkbenchArtifact(h)
		return
	}
	s.renderArtifactViewer(h)
}

func (s *Shell) consoleWbSkillsSurface() {
	ui.Column().Key("wbr-skills").Style(style.Padding(12), style.Gap(8)).Children(func() {
		if s.skStore == nil {
			ui.Text(s.tr("技能库未初始化", "Skill store unavailable")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		skills, _ := s.skStore.List()
		disabled := map[string]bool{}
		if s.settings != nil {
			for _, id := range s.settings.get().DisabledSkills {
				disabled[id] = true
			}
		}
		if len(skills) == 0 {
			ui.Text(s.tr("暂无已安装技能", "No installed skills")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		for _, sk := range skills {
			sk := sk
			on := !disabled[sk.ID]
			ui.Row().Key("wbsk-"+sk.ID).Style(
				style.Padding(10, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
				style.Background(theme.SurfaceLowest),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(sk.Name).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
					if sk.Description != "" {
						ui.Text(sk.Description).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					}
				})
				lbl := s.tr("已启用", "On")
				bg, fg := theme.OkBg, theme.OkFg
				if !on {
					lbl = s.tr("已停用", "Off")
					bg, fg = theme.SurfaceContainer, theme.Ink3
				}
				ui.Box().Style(style.Padding(3, 9), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer), style.NoShrink(true)).Role(ui.RoleButton).Label(sk.Name).Children(func() {
					ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg))
				}).OnClick(func() {
					s.toggleSkillEnabled(sk.ID)
				})
			})
		}
	})
}

type wsFileEntry struct {
	abs     string
	rel     string
	sizeStr string
	mod     time.Time
}

func listDirFiles(root string, limit int) []wsFileEntry {
	root = strings.TrimSpace(root)
	if root == "" || limit <= 0 {
		return nil
	}
	var out []wsFileEntry
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "bg_checkpoints" || name == "bg_artifacts" || name == "sessions" || name == "wiki" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "context_receipts.jsonl" || strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".db-wal") || strings.HasSuffix(name, ".db-shm") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		info, _ := d.Info()
		sz := int64(0)
		var mod time.Time
		if info != nil {
			sz = info.Size()
			mod = info.ModTime()
		}
		szStr := fmt.Sprintf("%d B", sz)
		if sz >= 1024 {
			szStr = fmt.Sprintf("%.1f KB", float64(sz)/1024)
		}
		out = append(out, wsFileEntry{abs: path, rel: rel, sizeStr: szStr, mod: mod})
		if len(out) >= limit {
			return filepath.SkipAll
		}
		return nil
	})
	return out
}

func (s *Shell) listWorkspaceRootFiles(limit int) []wsFileEntry {
	if s.mem == nil {
		return nil
	}
	return listDirFiles(s.mem.Root(), limit)
}

func (s *Shell) listWorkspaceFiles(limit int) []wsFileEntry {
	rec := s.activeSession()
	if bound := s.explicitBoundWorkDir(rec); bound != "" {
		return listDirFiles(bound, limit)
	}
	var out []wsFileEntry
	seen := map[string]bool{}
	if sessDir := s.ActiveWorkDir(rec); sessDir != "" && (s.mem == nil || sessDir != strings.TrimSpace(s.mem.Root())) {
		for _, e := range listDirFiles(sessDir, limit) {
			if !seen[e.abs] {
				seen[e.abs] = true
				out = append(out, e)
			}
		}
	}
	if len(out) < limit && s.mem != nil {
		for _, e := range listDirFiles(s.mem.Root(), limit-len(out)) {
			if !seen[e.abs] {
				seen[e.abs] = true
				out = append(out, e)
			}
		}
	}
	return out
}

func (s *Shell) toggleSkillEnabled(id string) {
	if s.settings == nil {
		return
	}
	enabled := false
	s.settings.update(func(x *Settings) {
		if idx := slices.Index(x.DisabledSkills, id); idx >= 0 {
			x.DisabledSkills = append(x.DisabledSkills[:idx], x.DisabledSkills[idx+1:]...)
			enabled = true
		} else {
			x.DisabledSkills = append(x.DisabledSkills, id)
			enabled = false
		}
	})
	if enabled {
		s.reloadAgentAsync(s.tr("已启用技能：", "Enabled skill: ") + id)
	} else {
		s.reloadAgentAsync(s.tr("已停用技能：", "Disabled skill: ") + id)
	}
	s.invalidate()
}
