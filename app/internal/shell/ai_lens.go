package shell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/artifact"
	"agentlite/internal/theme"
)

// Feature #04 — Draggable / Attachable Prompt Lenses (3-066 AI-Instruments).
//
// Lenses inspect individual paragraphs non-destructively: hovering, clicking,
// or dragging a lens onto a paragraph shows a transient dashed-border overlay
// cached by (docKey, paraIdx, lensID, textHash). Moving the lens away restores
// untouched original prose; only clicking "采纳为正式批注" creates a real
// ComposerComment anchored to that paragraph.

// AILens defines an attachable/draggable reading inspection lens.
type AILens struct {
	ID     string
	Name   string
	Icon   string
	Label  string
	Prompt string
	Custom bool
}

// AILensInspection holds one cached non-destructive paragraph inspection result.
type AILensInspection struct {
	DocKey    string
	ParaIdx   int
	ParaText  string
	LensID    string
	LensLabel string
	TextHash  string
	Analysis  string
	Bullets   []string
	UsedLLM   bool
	FromCache bool
	Loading   bool
}

type aiLensCacheKey struct {
	docKey   string
	paraIdx  int
	lensID   string
	textHash string
}

const defaultAILensHoverDebounce = 300 * time.Millisecond

type aiLensState struct {
	mu           sync.Mutex
	customLenses []AILens
	nextCustomID int
	cache        map[aiLensCacheKey]AILensInspection

	// Reactive UI signals (updated on main thread / ui.Tester thread).
	armedLensID *ui.Signal[string]
	dragLensID  *ui.Signal[string]
	dragPt      *ui.Signal[ui.Point]
	inspectRev  *ui.Signal[uint64]
	lensesRev   *ui.Signal[uint64]

	activeDocKey string
	activePara   int
	activePinned bool // true when activated via click or drop (stays open until dismissed)
	activeResult *AILensInspection
	loadingKey   string

	// Async request coordination, cancellation, and hover debounce state (guarded by mu).
	reqGen          uint64
	cancelInFlight  context.CancelFunc
	hoverTimer      *time.Timer
	hoverGen        uint64
	hoverDocKey     string
	hoverPara       int
	hoverDebounce   time.Duration
	asyncInHeadless bool

	// Live window-space bounds of rendered paragraphs per docKey for drag-drop hit-testing.
	paraRects map[string]map[int]ui.Rect
}

// cancelPending stops any pending hover debounce timer, cancels any in-flight
// inspection request, and advances reqGen so late completions are discarded.
func (st *aiLensState) cancelPending() uint64 {
	st.mu.Lock()
	if st.hoverTimer != nil {
		st.hoverTimer.Stop()
		st.hoverTimer = nil
	}
	st.hoverGen++
	st.hoverDocKey = ""
	st.hoverPara = -1
	if st.cancelInFlight != nil {
		st.cancelInFlight()
		st.cancelInFlight = nil
	}
	st.reqGen++
	gen := st.reqGen
	st.mu.Unlock()
	return gen
}

func (st *aiLensState) cancelHoverTimerLocked() {
	if st.hoverTimer != nil {
		st.hoverTimer.Stop()
		st.hoverTimer = nil
	}
	st.hoverGen++
	st.hoverDocKey = ""
	st.hoverPara = -1
}

var aiLensByShell sync.Map // *Shell -> *aiLensState

func aiLensExt(s *Shell) *aiLensState {
	if s == nil {
		return newAILensState()
	}
	if v, ok := aiLensByShell.Load(s); ok {
		return v.(*aiLensState)
	}
	st := newAILensState()
	actual, _ := aiLensByShell.LoadOrStore(s, st)
	return actual.(*aiLensState)
}

func newAILensState() *aiLensState {
	return &aiLensState{
		cache:       make(map[aiLensCacheKey]AILensInspection),
		armedLensID: ui.NewSignal(""),
		dragLensID:  ui.NewSignal(""),
		dragPt:      ui.NewSignal(ui.Point{}),
		inspectRev:  ui.NewSignal[uint64](0),
		lensesRev:   ui.NewSignal[uint64](0),
		activePara:  -1,
		hoverPara:   -1,
		paraRects:   make(map[string]map[int]ui.Rect),
	}
}

func builtInAILenses() []AILens {
	return []AILens{
		{
			ID:     "counter",
			Name:   "找反例",
			Icon:   "🔍",
			Label:  "🔍 找反例",
			Prompt: "针对该段落的核心主张，找出最有力的反例、边界失效条件或替代解释，用 2-3 条简明要点列出。",
		},
		{
			ID:     "source",
			Name:   "查出处",
			Icon:   "📎",
			Label:  "📎 查出处",
			Prompt: "核查该段落的事实依据：检查是否给出样本量、时间范围、一手来源或量化指标，指出缺失的举证点。",
		},
		{
			ID:     "plain",
			Name:   "大白话",
			Icon:   "💬",
			Label:  "💬 大白话",
			Prompt: "去掉行业黑话与复杂长句，用 1-2 句最直白的话说明这段话真正想表达的意思与实际影响。",
		},
		{
			ID:     "risk",
			Name:   "挑漏洞",
			Icon:   "⚠️",
			Label:  "⚠️ 挑漏洞",
			Prompt: "审视该段落的隐含前提、缺失的回滚/兜底方案、边界责任或潜在合同与执行陷阱，列出关键风险点。",
		},
	}
}

// AILenses returns all built-in lenses followed by user-defined custom lenses.
func (s *Shell) AILenses() []AILens {
	st := aiLensExt(s)
	st.mu.Lock()
	custom := slices.Clone(st.customLenses)
	st.mu.Unlock()
	out := builtInAILenses()
	out = append(out, custom...)
	return out
}

// FindAILens resolves a lens by ID (built-in or custom).
func (s *Shell) FindAILens(id string) (AILens, bool) {
	id = strings.TrimSpace(id)
	for _, l := range s.AILenses() {
		if l.ID == id {
			return l, true
		}
	}
	return AILens{}, false
}

// AddCustomLens registers a user-defined prompt lens for this Shell.
func (s *Shell) AddCustomLens(name, prompt string) AILens {
	name = strings.TrimSpace(name)
	prompt = strings.TrimSpace(prompt)
	if name == "" {
		name = s.tr("自定义镜片", "Custom Lens")
	}
	if prompt == "" {
		prompt = fmt.Sprintf("以「%s」视角审视该段落并给出 2-3 条精炼要点。", name)
	}
	st := aiLensExt(s)
	st.mu.Lock()
	st.nextCustomID++
	lens := AILens{
		ID:     fmt.Sprintf("custom-%d", st.nextCustomID),
		Name:   name,
		Icon:   "✨",
		Label:  "✨ " + name,
		Prompt: prompt,
		Custom: true,
	}
	st.customLenses = append(st.customLenses, lens)
	st.mu.Unlock()
	st.lensesRev.Set(st.lensesRev.Peek() + 1)
	return lens
}

// ArmAILens selects a lens as active for click/hover/drop paragraph inspection.
func (s *Shell) ArmAILens(lensID string) {
	st := aiLensExt(s)
	lensID = strings.TrimSpace(lensID)
	if st.armedLensID.Peek() == lensID {
		s.DisarmAILens()
		return
	}
	st.armedLensID.Set(lensID)
	if st.activeResult != nil && st.activeResult.LensID != lensID && st.activeDocKey != "" && st.activePara >= 0 {
		if _, ok := s.FindAILens(lensID); ok {
			// Re-inspect currently active paragraph under the newly chosen lens
			// without blocking the UI thread when wikiLLM is live.
			s.activateLensOnParagraph(st.activeDocKey, "", st.activePara, st.activeResult.ParaText, lensID, "", "", st.activePinned)
			return
		}
	}
	st.cancelPending()
	st.inspectRev.Set(st.inspectRev.Peek() + 1)
}

// DisarmAILens turns off the active lens and restores untouched original prose.
func (s *Shell) DisarmAILens() {
	st := aiLensExt(s)
	st.cancelPending()
	st.armedLensID.Set("")
	st.dragLensID.Set("")
	st.activeDocKey = ""
	st.activePara = -1
	st.activePinned = false
	st.activeResult = nil
	st.loadingKey = ""
	st.inspectRev.Set(st.inspectRev.Peek() + 1)
}

// ArmedAILensID returns the currently armed lens ID, or "".
func (s *Shell) ArmedAILensID() string {
	return aiLensExt(s).armedLensID.Peek()
}

// ClearActiveLensInspection dismisses the transient paragraph lens overlay
// without touching original prose or creating any comment.
func (s *Shell) ClearActiveLensInspection() {
	st := aiLensExt(s)
	st.cancelPending()
	st.activeDocKey = ""
	st.activePara = -1
	st.activePinned = false
	st.activeResult = nil
	st.loadingKey = ""
	st.inspectRev.Set(st.inspectRev.Peek() + 1)
}

// ActiveLensInspection returns the currently shown transient inspection for docKey.
func (s *Shell) ActiveLensInspection(docKey string) (*AILensInspection, bool) {
	st := aiLensExt(s)
	if st.activeResult == nil || st.activeDocKey != docKey {
		return nil, false
	}
	cp := *st.activeResult
	return &cp, true
}

func lensTextHash(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(sum[:8])
}

// InspectParagraphWithLens computes a non-destructive lens analysis for a single
// paragraph using s.wikiLLM when configured, with a high-quality deterministic
// heuristic fallback when offline or in headless tests. Results are cached by
// (docKey, paraIdx, lens.ID, textHash) so moving a lens back and forth is instant.
func (s *Shell) InspectParagraphWithLens(ctx context.Context, docKey string, paraIdx int, paraText string, lens AILens) AILensInspection {
	trimmed := strings.TrimSpace(paraText)
	h := lensTextHash(trimmed)
	key := aiLensCacheKey{
		docKey:   docKey,
		paraIdx:  paraIdx,
		lensID:   lens.ID,
		textHash: h,
	}

	st := aiLensExt(s)
	st.mu.Lock()
	if cached, ok := st.cache[key]; ok && (cached.UsedLLM || s == nil || s.wikiLLM == nil) {
		st.mu.Unlock()
		cached.FromCache = true
		return cached
	}
	st.mu.Unlock()

	lbl := strings.TrimSpace(lens.Label)
	if lbl == "" {
		lbl = strings.TrimSpace(lens.Icon + " " + lens.Name)
	}

	var analysis string
	var bullets []string
	usedLLM := false
	llmFailed := false

	if s != nil && s.wikiLLM != nil && trimmed != "" {
		if ctx == nil {
			ctx = context.Background()
		}
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
		}
		sys := "你是精读审校镜片助手（AI Lens）。仅针对用户给定的单段文字，按指定镜片视角输出 2-3 条高密度短要点，不要改写原文、不要客套。"
		user := fmt.Sprintf("镜片：%s\n指令：%s\n\n目标段落（第 %d 段）：\n%s", lbl, lens.Prompt, paraIdx+1, trimmed)
		if reply, err := s.wikiLLM(ctx, sys, user, 360); err == nil && strings.TrimSpace(reply) != "" {
			analysis = strings.TrimSpace(reply)
			bullets = extractLensBullets(analysis)
			usedLLM = true
		} else {
			llmFailed = true
		}
	}

	if !usedLLM {
		analysis, bullets = deterministicLensAnalysis(trimmed, lens)
	}

	res := AILensInspection{
		DocKey:    docKey,
		ParaIdx:   paraIdx,
		ParaText:  trimmed,
		LensID:    lens.ID,
		LensLabel: lbl,
		TextHash:  h,
		Analysis:  analysis,
		Bullets:   bullets,
		UsedLLM:   usedLLM,
		FromCache: false,
	}

	// Never cache fallback heuristic results when wikiLLM was configured and failed,
	// so retrying actually retries the LLM instead of serving stale fallback text.
	if !llmFailed {
		st.mu.Lock()
		st.cache[key] = res
		st.mu.Unlock()
	}
	return res
}

// AdoptLensAsComment explicitly promotes a transient lens inspection into a
// real ComposerComment anchored to the inspected paragraph.
func (s *Shell) AdoptLensAsComment(docTitle string, res AILensInspection, artifactID, revisionID string) ComposerComment {
	sourceKind := "markdown"
	if strings.HasPrefix(res.DocKey, "readex:") {
		sourceKind = "readex"
	}
	if strings.TrimSpace(docTitle) == "" {
		docTitle = s.tr("文档", "Document")
	}
	loc := fmt.Sprintf(s.tr("第 %d 段 · %s", "Para #%d · %s"), res.ParaIdx+1, res.LensLabel)
	body := fmt.Sprintf("[%s] %s", res.LensLabel, strings.TrimSpace(res.Analysis))
	c := s.addComposerComment(ComposerComment{
		SourceKind:   sourceKind,
		SourceTitle:  docTitle,
		Location:     loc,
		SelectedText: res.ParaText,
		Comment:      body,
		ArtifactID:   artifactID,
		RevisionID:   revisionID,
		Anchor: artifact.Anchor{
			Type:  "text",
			Quote: res.ParaText,
			Data: map[string]any{
				"location":  loc,
				"paragraph": res.ParaIdx + 1,
				"lens_id":   res.LensID,
			},
		},
	})
	s.persistComposerComment(c)
	return c
}

func extractLensBullets(text string) []string {
	var out []string
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		line = strings.TrimLeft(line, "-*•· ")
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	if len(out) == 0 && strings.TrimSpace(text) != "" {
		out = []string{strings.TrimSpace(text)}
	}
	return out
}

var (
	reLensNumber = regexp.MustCompile(`\d+(?:\.\d+)?\s*(?:%|倍|万|亿|ms|秒|天|周|月|年|GB|MB|QPS|x)?`)
	reLensDate   = regexp.MustCompile(`(?:\b20\d{2}[-/年.]\d{1,2}(?:[-/月.]\d{1,2})?|\b20\d{2}\s*年?|\bQ[1-4]\b)`)
	reLensCite   = regexp.MustCompile(`(?:https?://|\[[0-9]+\]|论文|报告|白皮书|来源|统计|调查|study|benchmark|RFC|DOI)`)
)

func deterministicLensAnalysis(para string, lens AILens) (string, []string) {
	if para == "" {
		msg := "当前段落为空，暂无可透视的实质内容。"
		return msg, []string{msg}
	}
	low := strings.ToLower(para)
	nums := reLensNumber.FindAllString(para, 3)
	dates := reLensDate.FindAllString(para, 2)
	hasCite := reLensCite.MatchString(para)
	shortQuote := truncateRunes(strings.Join(strings.Fields(para), " "), 42, "…")

	var bullets []string
	switch lens.ID {
	case "counter":
		hasAbsolute := containsAnyFold(low, "必然", "一定", "总是", "全部", "所有", "唯一", "100%", "绝对", "always", "never", "all", "every", "guaranteed", "only")
		if hasAbsolute {
			bullets = append(bullets, fmt.Sprintf("绝对化断言预警：对「%s」存在明显反例——在弱网、冷启动、长尾用户或极端并发场景下该结论往往不成立。", shortQuote))
		} else {
			bullets = append(bullets, fmt.Sprintf("反方边界：针对「%s」，若核心前提发生逆转（如流量突增或依赖方策略变化），预期收益可能被抵消。", shortQuote))
		}
		if len(nums) > 0 {
			bullets = append(bullets, fmt.Sprintf("量级反证：文中数值（%s）未区分平均值与 P99 尾部表现，极端样本下可能显著偏离。", strings.Join(nums, " / ")))
		} else {
			bullets = append(bullets, "替代解释：目前缺乏对照组或基线对比，观察到的现象可能由同期外部变量驱动，而非该单一措施。")
		}

	case "source":
		if hasCite {
			bullets = append(bullets, "出处线索：段落包含参考来源线索，但仍需核对原始链接是否为一手数据而非二手转述。")
		} else {
			bullets = append(bullets, "缺失一手出处：该段未给出可追溯的原始报告、实验日志或官方文档引用。")
		}
		if len(dates) == 0 {
			bullets = append(bullets, "缺失时间锚点：未标注数据采集日期或版本区间，存在引用过时结论的风险。")
		} else {
			bullets = append(bullets, fmt.Sprintf("时间范围核查：提及时间（%s），建议确认最新基准是否已发生变化。", strings.Join(dates, "、")))
		}
		if len(nums) > 0 && !containsAnyFold(low, "样本", "n=", "sample", "受访", "案例", "次测试") {
			bullets = append(bullets, fmt.Sprintf("样本量未明：出现量化数据（%s），但未交代样本规模与统计口径。", strings.Join(nums, " / ")))
		}

	case "plain":
		firstClause := para
		if idx := strings.IndexAny(firstClause, "。！？.!?\n"); idx > 0 {
			firstClause = strings.TrimSpace(firstClause[:idx])
		}
		bullets = append(bullets, fmt.Sprintf("一句话大白话：核心意思是「%s」。", truncateRunes(firstClause, 56, "…")))
		if containsAnyFold(low, "架构", "协同", "范式", "解耦", "一致性", "幂等", "异步", "latency", "throughput", "pipeline", "sla") {
			bullets = append(bullets, "去术语翻译：说白了就是把关键流程拆清职责、减少卡顿和出错，让实际使用更稳更快。")
		} else {
			bullets = append(bullets, "实际影响：这段直接决定了后续怎么落地执行，以及哪些成本或限制必须提前接受。")
		}

	case "risk":
		if !containsAnyFold(low, "回滚", "降级", "兜底", "容灾", "rollback", "fallback", "retry") {
			bullets = append(bullets, "缺失回滚/兜底机制：段落只描述了正常路径，未说明失败或上线异常时如何快速恢复。")
		}
		if containsAnyFold(low, "不含税", "未税", "预付", "单方", "免责", "不承担", "exclusive", "unilateral") {
			bullets = append(bullets, "商业/条款陷阱：检测到税费、预付比例或单方免责相关措辞，落地前需逐条锁死上限与验收条件。")
		} else if containsAnyFold(low, "免登录", "匿名", "云端", "本地", "同步", "权限", "登录") {
			bullets = append(bullets, "隐含前置假设：涉及身份准入或数据存放假设，若上下游章节前提不一致将直接导致方案返工。")
		} else {
			bullets = append(bullets, fmt.Sprintf("隐含假设漏洞：围绕「%s」，需补齐边界条件、验收指标与责任归属。", shortQuote))
		}

	default:
		bullets = append(bullets, fmt.Sprintf("「%s」视角洞察：针对段落「%s」，建议按「%s」核查其核心论据与边界条件。",
			lens.Name, shortQuote, truncateRunes(lens.Prompt, 48, "…")))
		if len(nums) > 0 {
			bullets = append(bullets, fmt.Sprintf("关注锚点：重点复核文中关键指标 %s 是否满足目标约束。", strings.Join(nums, " / ")))
		}
	}

	return strings.Join(bullets, "\n"), bullets
}

func containsAnyFold(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, strings.ToLower(n)) {
			return true
		}
	}
	return false
}

// ==================== SHARED MARKDOWN PARAGRAPH SPLITTER ====================

type mdParagraph struct {
	Index     int
	Heading   string
	Text      string // plain readable text
	Raw       string // raw markdown snippet
	StartLine int    // 1-based inclusive
	EndLine   int    // 1-based inclusive
	IsQuote   bool   // true when blockquote / citation block
}

// splitMarkdownParagraphs splits Markdown prose into numbered logical paragraphs
// while skipping fenced code blocks and tracking the current section heading.
func splitMarkdownParagraphs(src string) []mdParagraph {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	lines := strings.Split(src, "\n")
	var out []mdParagraph
	curHeading := ""
	inFence := false
	fenceChar := byte(0)

	var buf []string
	startLine := 0
	flush := func(endLine int) {
		if len(buf) == 0 {
			return
		}
		raw := strings.TrimSpace(strings.Join(buf, "\n"))
		buf = nil
		if raw == "" {
			return
		}
		isQuote := strings.HasPrefix(raw, ">")
		plain := stripMarkdownDecorators(raw)
		if strings.TrimSpace(plain) == "" {
			return
		}
		out = append(out, mdParagraph{
			Index:     len(out),
			Heading:   curHeading,
			Text:      plain,
			Raw:       raw,
			StartLine: startLine,
			EndLine:   endLine,
			IsQuote:   isQuote,
		})
	}

	for idx, line := range lines {
		lineNo := idx + 1
		trimmed := strings.TrimSpace(line)
		if !inFence && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
			flush(lineNo - 1)
			inFence = true
			fenceChar = trimmed[0]
			continue
		}
		if inFence {
			if len(trimmed) >= 3 && trimmed[0] == fenceChar && strings.TrimLeft(trimmed, string(fenceChar)) == "" {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		if trimmed == "" {
			flush(lineNo - 1)
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			flush(lineNo - 1)
			curHeading = strings.TrimSpace(strings.TrimLeft(trimmed, "# "))
			continue
		}
		if trimmed == "---" || trimmed == "***" || trimmed == "___" {
			flush(lineNo - 1)
			continue
		}
		if len(buf) == 0 {
			startLine = lineNo
		}
		buf = append(buf, line)
	}
	flush(len(lines))
	return out
}

func stripMarkdownDecorators(raw string) string {
	var lines []string
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		t = strings.TrimLeft(t, "> ")
		t = strings.TrimSpace(t)
		t = strings.ReplaceAll(t, "**", "")
		t = strings.ReplaceAll(t, "__", "")
		t = strings.ReplaceAll(t, "`", "")
		if t != "" {
			lines = append(lines, t)
		}
	}
	return strings.Join(lines, " ")
}

// ==================== UI: AI LENS STRIP & DASHED PARAGRAPH OVERLAY ====================

// paintDashedRect draws a crisp dashed accent border around r using ui.Painter.
func paintDashedRect(p *ui.Painter, r ui.Rect, dash, gap, strokeW float32, col style.Color) {
	if r.W <= 4 || r.H <= 4 || dash <= 0 {
		return
	}
	drawEdge := func(x0, y0, x1, y1 float32) {
		dx, dy := x1-x0, y1-y0
		dist := float32(math.Hypot(float64(dx), float64(dy)))
		if dist <= 0.5 {
			return
		}
		ux, uy := dx/dist, dy/dist
		step := dash + gap
		for d := float32(0); d < dist; d += step {
			end := min(d+dash, dist)
			p.StrokePolyline([][2]float32{
				{x0 + ux*d, y0 + uy*d},
				{x0 + ux*end, y0 + uy*end},
			}, strokeW, col)
		}
	}
	ins := strokeW * 0.5
	x0, y0 := r.X+ins, r.Y+ins
	x1, y1 := r.X+r.W-ins, r.Y+r.H-ins
	drawEdge(x0, y0, x1, y0)
	drawEdge(x1, y0, x1, y1)
	drawEdge(x1, y1, x0, y1)
	drawEdge(x0, y1, x0, y0)
}

func (s *Shell) activateLensOnParagraph(docKey, docTitle string, paraIdx int, paraText, lensID, artifactID, revisionID string, pinned bool) {
	lens, ok := s.FindAILens(lensID)
	if !ok {
		return
	}
	st := aiLensExt(s)
	reqGen := st.cancelPending()
	st.activeDocKey = docKey
	st.activePara = paraIdx
	if pinned {
		st.activePinned = true
	}

	trimmed := strings.TrimSpace(paraText)
	paraHash := lensTextHash(trimmed)
	cacheKey := aiLensCacheKey{docKey: docKey, paraIdx: paraIdx, lensID: lens.ID, textHash: paraHash}

	st.mu.Lock()
	cachedRes, cached := st.cache[cacheKey]
	validCache := cached && (cachedRes.UsedLLM || s.wikiLLM == nil)
	useAsync := s.wikiLLM != nil && (s.panel != nil || st.asyncInHeadless)
	st.mu.Unlock()

	// Fast synchronous path for cache hit, offline mode, or deterministic headless tests.
	if validCache {
		cachedRes.FromCache = true
		st.activeResult = &cachedRes
		st.loadingKey = ""
		st.inspectRev.Set(st.inspectRev.Peek() + 1)
		return
	}
	if !useAsync {
		res := s.InspectParagraphWithLens(context.Background(), docKey, paraIdx, paraText, lens)
		cp := res
		st.activeResult = &cp
		st.loadingKey = ""
		st.inspectRev.Set(st.inspectRev.Peek() + 1)
		return
	}

	// Live desktop with wikiLLM: compute asynchronously via a cancellable context
	// with monotonic reqGen so UI thread never blocks and stale completions cannot win.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	st.mu.Lock()
	if st.reqGen != reqGen {
		st.mu.Unlock()
		cancel()
		return
	}
	st.cancelInFlight = cancel
	st.mu.Unlock()

	loadTag := fmt.Sprintf("%d:%s:%d:%s:%s", reqGen, docKey, paraIdx, lens.ID, paraHash)
	st.loadingKey = loadTag
	st.activeResult = &AILensInspection{
		DocKey:    docKey,
		ParaIdx:   paraIdx,
		ParaText:  trimmed,
		LensID:    lens.ID,
		LensLabel: lens.Label,
		TextHash:  paraHash,
		Analysis:  s.tr("镜片透视分析中…", "Inspecting paragraph…"),
		Loading:   true,
	}
	st.inspectRev.Set(st.inspectRev.Peek() + 1)
	go func() {
		defer cancel()
		res := s.InspectParagraphWithLens(ctx, docKey, paraIdx, paraText, lens)
		if errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		s.onMainNoInv(func() {
			st.mu.Lock()
			stillGen := st.reqGen == reqGen
			if stillGen {
				st.cancelInFlight = nil
			}
			st.mu.Unlock()
			if !stillGen ||
				st.loadingKey != loadTag ||
				st.activeDocKey != docKey ||
				st.activePara != paraIdx ||
				st.activeResult == nil ||
				st.activeResult.LensID != lens.ID ||
				st.activeResult.TextHash != paraHash ||
				(st.armedLensID.Peek() != "" && st.armedLensID.Peek() != lens.ID) {
				return
			}
			cp := res
			st.activeResult = &cp
			st.loadingKey = ""
			st.inspectRev.Set(st.inspectRev.Peek() + 1)
		})
	}()
}

// scheduleHoverLensOnParagraph applies a ~300ms hover debounce before triggering
// an async wikiLLM request, cancelling any pending timer or unpinned in-flight
// request when the pointer moves to a different paragraph.
func (s *Shell) scheduleHoverLensOnParagraph(docKey, docTitle string, paraIdx int, paraText, lensID, artifactID, revisionID string) {
	lens, ok := s.FindAILens(lensID)
	if !ok {
		return
	}
	st := aiLensExt(s)
	trimmed := strings.TrimSpace(paraText)
	cacheKey := aiLensCacheKey{docKey: docKey, paraIdx: paraIdx, lensID: lens.ID, textHash: lensTextHash(trimmed)}

	st.mu.Lock()
	cachedRes, cached := st.cache[cacheKey]
	validCache := cached && (cachedRes.UsedLLM || s.wikiLLM == nil)
	useAsync := s.wikiLLM != nil && (s.panel != nil || st.asyncInHeadless)
	st.mu.Unlock()

	if validCache || !useAsync {
		s.activateLensOnParagraph(docKey, docTitle, paraIdx, paraText, lensID, artifactID, revisionID, false)
		return
	}

	// Cancel any prior pending debounce timer or unpinned in-flight LLM call.
	st.mu.Lock()
	st.cancelHoverTimerLocked()
	if !st.activePinned && st.cancelInFlight != nil {
		st.cancelInFlight()
		st.cancelInFlight = nil
		st.reqGen++
	}
	st.hoverGen++
	myHoverGen := st.hoverGen
	st.hoverDocKey = docKey
	st.hoverPara = paraIdx
	delay := st.hoverDebounce
	if delay <= 0 {
		delay = defaultAILensHoverDebounce
	}
	st.hoverTimer = time.AfterFunc(delay, func() {
		s.onMainNoInv(func() {
			st.mu.Lock()
			ok := st.hoverGen == myHoverGen && st.hoverDocKey == docKey && st.hoverPara == paraIdx
			if ok {
				st.hoverTimer = nil
			}
			st.mu.Unlock()
			if !ok {
				return
			}
			if st.armedLensID.Peek() != lens.ID {
				return
			}
			if st.activePinned && st.activePara != paraIdx {
				return
			}
			s.activateLensOnParagraph(docKey, docTitle, paraIdx, paraText, lens.ID, artifactID, revisionID, false)
		})
	})
	st.mu.Unlock()
}

func (s *Shell) cancelHoverLensForParagraph(docKey string, paraIdx int) {
	st := aiLensExt(s)
	st.mu.Lock()
	if st.hoverDocKey == docKey && st.hoverPara == paraIdx {
		st.cancelHoverTimerLocked()
	}
	st.mu.Unlock()
	if !st.activePinned && st.activeDocKey == docKey && st.activePara == paraIdx {
		s.ClearActiveLensInspection()
	}
}

// renderAILensStrip renders the compact selectable + draggable AI Lens pill bar
// for Readex and Markdown Artifact Viewer.
func (s *Shell) renderAILensStrip(docKey, docTitle, docText, artifactID, revisionID string, extraTrailing func()) {
	lk := curLook()
	ui.Row().Key("ai-lens-strip-"+docKey).Style(
		style.Width(style.Fill), style.Padding(5, 10), style.Gap(5),
		style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
		style.Background(theme.SurfaceLow), style.BorderWidth(0, 0, 1, 0), style.BorderColor(lk.Divider),
	).Children(func() {
		ui.Text(s.tr("透视镜片", "AI Lens")).Style(
			style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3), style.NoShrink(true), style.SingleLine(true),
		)
		s.renderAILensPills(docKey, docTitle, docText, artifactID, revisionID, true)
		if extraTrailing != nil {
			ui.Spacer()
			extraTrailing()
		}
	})
}

// renderAILensPills renders the inline selectable + draggable lens pills so
// they can sit inside a standalone strip or directly inside a top bar with 0px
// extra vertical footprint.
func (s *Shell) renderAILensPills(docKey, docTitle, docText, artifactID, revisionID string, showHint bool) {
	st := aiLensExt(s)
	accent := s.consoleAccent()

	ui.Dynamic(func() {
		_ = st.lensesRev.Get()
		armed := st.armedLensID.Get()
		lenses := s.AILenses()

		ui.Row().Key("ai-lens-pills-"+docKey).Style(
			style.Gap(4), style.Align(style.Center), style.NoShrink(true),
		).Children(func() {
			for _, lens := range lenses {
				lens := lens
				isArmed := armed == lens.ID
				bg, fg := theme.SurfaceLowest, theme.Ink2
				bd := theme.Outline
				if isArmed {
					bg, fg, bd = accent.Container, accent.OnContainer, accent.Primary
				}
				var pressed, dragging, wasDrag bool
				var startPt ui.Point
				pill := ui.Row().Key("ai-lens-pill-"+lens.ID).Role(ui.RoleButton).Label(lens.Label).Tooltip(lens.Prompt).Focusable().Style(
					style.Height(24), style.Padding(0, 8), style.Radius(999), style.Gap(4),
					style.Align(style.Center), style.NoShrink(true), style.Cursor(style.CursorGrab),
					style.Background(bg), style.BorderWidth(1), style.BorderColor(bd),
					style.Hover(style.Background(theme.SurfaceHigh)),
				).Children(func() {
					ui.Text(lens.Label).Style(
						style.FontSize(11.5), style.FontWeight(550), style.TextColor(fg), style.SingleLine(true),
					)
				})
				pill.OnPointer(func(ev ui.PointerEvent) {
					switch ev.Kind {
					case ui.PointerPress:
						if ev.Button != 0 {
							return
						}
						pressed, dragging, wasDrag = true, false, false
						startPt = ev.Window
					case ui.PointerMove:
						if pressed && (math.Abs(float64(ev.Window.X-startPt.X)) > 6 || math.Abs(float64(ev.Window.Y-startPt.Y)) > 6) {
							if !dragging {
								dragging = true
								st.armedLensID.Set(lens.ID)
								st.dragLensID.Set(lens.ID)
							}
							st.dragPt.Set(ev.Window)
						}
					case ui.PointerRelease:
						pressed = false
						if dragging {
							dragging = false
							wasDrag = true
							st.dragLensID.Set("")
							// Hit-test rendered paragraph bounds for drag-and-drop lens placement.
							st.mu.Lock()
							rectsCopy := make(map[int]ui.Rect, len(st.paraRects[docKey]))
							for idx, r := range st.paraRects[docKey] {
								rectsCopy[idx] = r
							}
							st.mu.Unlock()
							if len(rectsCopy) > 0 {
								paras := splitMarkdownParagraphs(docText)
								for idx, r := range rectsCopy {
									if r.Contains(ev.Window) && idx >= 0 && idx < len(paras) {
										s.activateLensOnParagraph(docKey, docTitle, idx, paras[idx].Text, lens.ID, artifactID, revisionID, true)
										break
									}
								}
							}
						}
					case ui.PointerCancel:
						pressed, dragging = false, false
						st.dragLensID.Set("")
					}
				})
				pill.OnClick(func() {
					if wasDrag {
						wasDrag = false
						return
					}
					s.ArmAILens(lens.ID)
				})
			}

			// Compact Popover for adding a custom lens (zero push-down forms).
			addOpen := ui.NewSignal(false)
			addName := ui.NewSignal("")
			addPrompt := ui.NewSignal("")
			addBtn := ui.Row().Key("ai-lens-add-"+docKey).Role(ui.RoleButton).Label(s.tr("自定义镜片", "Custom Lens")).Focusable().Style(
				style.Height(24), style.Padding(0, 8), style.Radius(999), style.Align(style.Center),
				style.Background(style.Transparent), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Children(func() {
				ui.Text("+").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
			}).OnClick(func() { addOpen.Set(!addOpen.Peek()) })

			ui.PopoverBase(addBtn, addOpen, func(panel ui.Element) {
				panel.Key("ai-lens-add-pop").Style(
					style.Width(272), style.Padding(10), style.Gap(8), style.Radius(14),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Shadow(theme.Elev2),
				)
				ui.Column().Style(style.Width(style.Fill), style.Gap(7)).Children(func() {
					ui.Text(s.tr("新建自定义透视镜片", "New Custom Prompt Lens")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.TextInput(addName).Placeholder(s.tr("镜片名称（如：查合规）", "Lens name (e.g. Compliance)")).Key("ai-lens-new-name").Style(fieldStyle(), style.Width(style.Fill))
					ui.TextArea(addPrompt).Lines(2, 4).Placeholder(s.tr("输入透视提示词…", "Prompt instruction…")).Key("ai-lens-new-prompt").Style(fieldStyle(), style.Width(style.Fill))
					ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(6)).Children(func() {
						mini("ai-lens-new-cancel", s.tr("取消", "Cancel")).OnClick(func() { addOpen.Set(false) })
						primaryButton(s.tr("添加镜片", "Add Lens")).OnClick(func() {
							created := s.AddCustomLens(addName.Peek(), addPrompt.Peek())
							addName.Set("")
							addPrompt.Set("")
							addOpen.Set(false)
							s.ArmAILens(created.ID)
						})
					})
				})
			}, ui.Placement{Side: ui.SideBottom, Offset: 6, EdgeMargin: 8})

			if armed != "" {
				if showHint {
					ui.Text(s.tr("点击/悬停段落透视 · 移开恢复原文", "Click or hover any paragraph")).Style(
						style.FontSize(11), style.TextColor(accent.Primary), style.SingleLine(true),
					)
				}
				mini("ai-lens-disarm-"+docKey, s.tr("收起镜片", "Close Lens")).OnClick(s.DisarmAILens)
			}
		})
	})
}

// renderLensOverlayCard renders the transient dashed-border lens overlay panel
// below the inspected paragraph with "采纳为正式批注" and "收起镜片".
func (s *Shell) renderLensOverlayCard(docKey, docTitle, artifactID, revisionID string, res AILensInspection) {
	accent := s.consoleAccent()
	ui.Column().Key(fmt.Sprintf("ai-lens-ov-%s-%d-%s", docKey, res.ParaIdx, res.LensID)).Style(
		style.Width(style.Fill), style.Padding(10, 12), style.Gap(6), style.Radius(10),
		style.Background(theme.SurfaceLow), style.Margin(4, 0, 2, 0),
	).DrawOver(func(p *ui.Painter, r ui.Rect) {
		paintDashedRect(p, r, 6, 4, 1.4, accent.Primary.Alpha(0.75))
	}).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			statusPill(res.LensLabel, accent.Container, accent.OnContainer)
			ui.Text(fmt.Sprintf(s.tr("第 %d 段 · 非破坏性透视", "Para #%d · Non-destructive"), res.ParaIdx+1)).Style(
				style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1),
			)
			if res.Loading {
				statusPill(s.tr("分析中…", "Analyzing…"), theme.SurfaceHigh, theme.Ink2)
			} else {
				if !res.UsedLLM {
					statusPill(s.tr("离线启发式", "Offline heuristic"), theme.WaitBg, theme.WaitFg)
				}
				if res.FromCache {
					statusPill(s.tr("命中缓存", "Cached"), theme.SurfaceHigh, theme.Ink2)
				}
			}
		})
		if len(res.Bullets) > 0 {
			ui.Column().Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
				for _, b := range res.Bullets {
					ui.Text("• "+b).Selectable().Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink))
				}
			})
		} else if strings.TrimSpace(res.Analysis) != "" {
			ui.Text(res.Analysis).Selectable().Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink))
		}
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Margin(2, 0, 0, 0)).Children(func() {
			if !res.Loading {
				ui.Row().Key(fmt.Sprintf("ai-lens-adopt-%d", res.ParaIdx)).Role(ui.RoleButton).Label(s.tr("采纳为正式批注", "Adopt as Comment")).Focusable().Style(
					style.Height(26), style.Padding(0, 10), style.Radius(999), style.Gap(4),
					style.Align(style.Center), style.Background(accent.Primary),
					style.Hover(style.Background(accent.Primary.Alpha(0.9))), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Icon(lucide.MessageSquarePlus()).Style(style.FontSize(12), style.TextColor(accent.OnPrimary))
					ui.Text(s.tr("采纳为正式批注", "Adopt as Comment")).Style(
						style.FontSize(11.5), style.FontWeight(550), style.TextColor(accent.OnPrimary), style.SingleLine(true),
					)
				}).OnClick(func() {
					s.AdoptLensAsComment(docTitle, res, artifactID, revisionID)
					s.ClearActiveLensInspection()
				})
			}
			mini(fmt.Sprintf("ai-lens-dismiss-%d", res.ParaIdx), s.tr("收起镜片", "Close Lens")).OnClick(s.ClearActiveLensInspection)
		})
	})
}

func normalizeParaMatchText(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// buildBlockToParaMap deterministically maps every top-level parser.Paragraph
// block index in d to its logical mdParagraph index in paras using normalized
// text hashes and occurrence order so repeated MyGo re-renders never drift.
func buildBlockToParaMap(d *parser.Document, paras []mdParagraph) map[int]int {
	if d == nil || len(paras) == 0 {
		return nil
	}
	normParas := make([]string, len(paras))
	occByHash := make(map[string][]int, len(paras))
	for i, p := range paras {
		np := normalizeParaMatchText(p.Text)
		normParas[i] = np
		if !p.IsQuote {
			h := lensTextHash(np)
			occByHash[h] = append(occByHash[h], i)
		}
	}

	mapping := make(map[int]int)
	used := make([]bool, len(paras))
	cursor := 0
	for i := 0; i < d.Len(); i++ {
		b := d.Block(i)
		if b.Kind != parser.Paragraph {
			continue
		}
		if b.Parent >= 0 && b.Parent < d.Len() && d.Block(b.Parent).Kind != parser.Root {
			continue
		}
		plain := normalizeParaMatchText(parser.PlainText(d.Inlines(i)))
		if plain == "" {
			continue
		}
		pIdx := -1
		// 1. Exact normalized text hash occurrence match at or after cursor.
		if occs := occByHash[lensTextHash(plain)]; len(occs) > 0 {
			for _, idx := range occs {
				if idx >= cursor && !used[idx] {
					pIdx = idx
					break
				}
			}
			if pIdx < 0 {
				for _, idx := range occs {
					if !used[idx] {
						pIdx = idx
						break
					}
				}
			}
		}
		// 2. Fallback substring match (handles minor markdown link/inline normalization diffs).
		if pIdx < 0 {
			for k := cursor; k < len(paras); k++ {
				if used[k] || paras[k].IsQuote {
					continue
				}
				if strings.Contains(normParas[k], plain) || strings.Contains(plain, normParas[k]) {
					pIdx = k
					break
				}
			}
		}
		// 3. Final positional fallback to next unassigned non-quote paragraph.
		if pIdx < 0 {
			for k := cursor; k < len(paras); k++ {
				if !used[k] && !paras[k].IsQuote {
					pIdx = k
					break
				}
			}
		}
		if pIdx >= 0 {
			used[pIdx] = true
			mapping[i] = pIdx
			if pIdx+1 > cursor {
				cursor = pIdx + 1
			}
		}
	}
	return mapping
}

// configureMarkdownReviewBlocks hooks opts.Block cleanly when an AI Lens is
// armed/active OR DocuDebug lights exist for docKey. When neither is active,
// it returns base untouched with zero overhead (preserving 100% existing
// selection and rendering behavior).
func (s *Shell) configureMarkdownReviewBlocks(
	base *markdown.Options,
	docKey, docTitle, docText, artifactID, revisionID string,
	onApplyDoc func(string),
) *markdown.Options {
	return s.configureMarkdownReviewBlocksLive(base, docKey, docTitle, func() (string, uint64) { return docText, 0 }, artifactID, revisionID, onApplyDoc)
}

func (s *Shell) configureMarkdownReviewBlocksLive(
	base *markdown.Options,
	docKey, docTitle string,
	getLiveDoc func() (string, uint64),
	artifactID, revisionID string,
	onApplyDoc func(string),
) *markdown.Options {
	if base == nil || getLiveDoc == nil {
		return base
	}
	lensSt := aiLensExt(s)
	armed := lensSt.armedLensID.Peek()
	hasActiveLens := armed != "" || (lensSt.activeResult != nil && lensSt.activeDocKey == docKey)
	depGraph, hasLights := s.activeDocDependencies(docKey)
	if !hasActiveLens && !hasLights {
		return base
	}

	docText, _ := getLiveDoc()
	paras := splitMarkdownParagraphs(docText)
	if len(paras) == 0 {
		return base
	}

	lensSt.mu.Lock()
	lensSt.paraRects[docKey] = make(map[int]ui.Rect, len(paras))
	lensSt.mu.Unlock()

	innerOpts := cloneMarkdownOptions(base)
	innerOpts.Block = nil
	innerOpts.ShareSelection = true

	wrapped := cloneMarkdownOptions(base)
	prevBlock := base.Block

	var mapMu sync.Mutex
	var cachedDoc *parser.Document
	var blockMap map[int]int

	wrapped.Block = func(d *parser.Document, i int) bool {
		if prevBlock != nil && prevBlock(d, i) {
			return true
		}
		b := d.Block(i)
		if b.Kind != parser.Paragraph {
			return false
		}
		// Only wrap top-level prose paragraphs so list items remain compact.
		if b.Parent >= 0 && b.Parent < d.Len() && d.Block(b.Parent).Kind != parser.Root {
			return false
		}

		mapMu.Lock()
		if cachedDoc != d {
			cachedDoc = d
			blockMap = buildBlockToParaMap(d, paras)
		}
		pIdx, matched := blockMap[i]
		mapMu.Unlock()
		if !matched || pIdx < 0 || pIdx >= len(paras) {
			return false
		}

		pInfo := paras[pIdx]
		var light *DocParagraphLight
		if hasLights && depGraph != nil {
			if l, ok := depGraph.Lights[pIdx]; ok && l != nil && !l.Resolved && l.Status != DocLightNone {
				light = l
			}
		}
		if !hasActiveLens && light == nil {
			return false
		}

		var wrapper ui.Element
		wrapper = ui.Column().Key(fmt.Sprintf("md-rev-p-%s-%d", docKey, pIdx)).Style(
			style.Width(style.Fill), style.Gap(4), style.Radius(8),
			style.When(hasActiveLens, style.Cursor(style.CursorPointer), style.Padding(3, 6), style.Hover(style.Background(theme.SurfaceLow.Alpha(0.65)))),
		)
		wrapper.DrawOver(func(_ *ui.Painter, r ui.Rect) {
			lensSt.mu.Lock()
			if lensSt.paraRects[docKey] == nil {
				lensSt.paraRects[docKey] = make(map[int]ui.Rect, len(paras))
			}
			lensSt.paraRects[docKey][pIdx] = r
			lensSt.mu.Unlock()
		})
		if hasActiveLens {
			wrapper.OnHover(func(in bool) {
				curArmed := lensSt.armedLensID.Peek()
				if in && curArmed != "" {
					if !lensSt.activePinned || lensSt.activePara == pIdx {
						s.scheduleHoverLensOnParagraph(docKey, docTitle, pIdx, pInfo.Text, curArmed, artifactID, revisionID)
					}
				} else if !in {
					s.cancelHoverLensForParagraph(docKey, pIdx)
				}
			})
			wrapper.OnClick(func() {
				curArmed := lensSt.armedLensID.Peek()
				if curArmed == "" {
					return
				}
				s.activateLensOnParagraph(docKey, docTitle, pIdx, pInfo.Text, curArmed, artifactID, revisionID, true)
			})
		}

		wrapper.Children(func() {
			markdown.View(normalizeDigitLeadingInlineMath(pInfo.Raw), innerOpts)
			if light != nil {
				s.renderParagraphLightBadgeLive(docKey, getLiveDoc, light, onApplyDoc)
			}
			ui.Dynamic(func() {
				_ = lensSt.inspectRev.Get()
				if lensSt.activeResult != nil && lensSt.activeDocKey == docKey && lensSt.activePara == pIdx {
					s.renderLensOverlayCard(docKey, docTitle, artifactID, revisionID, *lensSt.activeResult)
				}
			})
		})
		return true
	}
	return wrapped
}
