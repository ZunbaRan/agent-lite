package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/artifact"
	"agentlite/internal/theme"
)

// Wave 3 Evidence & Review Views:
//   - Feature #11: Multi-Option Synchronized Key-Block Loupe (3-026 Aftershoot Culling)
//   - Feature #12: Intra-Document Paragraph Premise Dependency Red/Yellow Lights (3-053 DocuDebug)
//   - Feature #13: Consensus Evidence Meter + Conflict Auto-Downgrade to Shared Facts (3-025 + 3-072)

type evidenceState struct {
	mu sync.Mutex

	// Feature #11 — Key-Block Loupe state (scoped to sessionID + docKey)
	loupeOpen      *ui.Signal[bool]
	loupeField     *ui.Signal[ComparisonFieldKey]
	loupeRev       *ui.Signal[uint64]
	loupeSessionID string
	loupeDocKey    string
	loupeReport    ComparisonLoupe

	// Feature #12 — DocuDebug premise dependency state
	docBaselines        map[string]string
	depGraphs           map[string]*DocDependencyGraph
	depRev              *ui.Signal[uint64]
	syncingParas        map[string]bool
	syncReqGen          map[string]uint64
	asyncSyncInHeadless bool

	// Feature #13 — Consensus meter per-card toggle signals
	consensusToggles map[string]*consensusCardSignals
}

type consensusCardSignals struct {
	dedup     *ui.Signal[bool]
	downgrade *ui.Signal[bool]
}

var evidenceByShell sync.Map // *Shell -> *evidenceState

func evidenceExt(s *Shell) *evidenceState {
	if s == nil {
		return newEvidenceState()
	}
	if v, ok := evidenceByShell.Load(s); ok {
		return v.(*evidenceState)
	}
	st := newEvidenceState()
	actual, _ := evidenceByShell.LoadOrStore(s, st)
	return actual.(*evidenceState)
}

func newEvidenceState() *evidenceState {
	return &evidenceState{
		loupeOpen:        ui.NewSignal(false),
		loupeField:       ui.NewSignal(CompareFieldPrice),
		loupeRev:         ui.NewSignal[uint64](0),
		docBaselines:     make(map[string]string),
		depGraphs:        make(map[string]*DocDependencyGraph),
		depRev:           ui.NewSignal[uint64](0),
		syncingParas:     make(map[string]bool),
		syncReqGen:       make(map[string]uint64),
		consensusToggles: make(map[string]*consensusCardSignals),
	}
}

func (st *evidenceState) isSyncingPara(syncKey string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.syncingParas[syncKey]
}

// ============================================================================
// FEATURE #11 — MULTI-OPTION SYNCHRONIZED KEY-BLOCK LOUPE
// ============================================================================

// ComparisonDoc represents one candidate document/draft (quote, contract,
// proposal, or revision) fed into the synchronized Key-Block Loupe.
type ComparisonDoc struct {
	ID      string
	Title   string
	Content string
}

// ComparisonFieldKey identifies a high-risk clause axis synchronized across candidates.
type ComparisonFieldKey string

const (
	CompareFieldPrice     ComparisonFieldKey = "price"
	CompareFieldTerm      ComparisonFieldKey = "term"
	CompareFieldLiability ComparisonFieldKey = "liability"
	CompareFieldScope     ComparisonFieldKey = "scope"
)

// ComparisonFieldMeta describes a selectable Loupe focus axis.
type ComparisonFieldMeta struct {
	Key   ComparisonFieldKey
	Label string
	Icon  string
}

// ComparisonBlock holds the extracted & normalized snippet for one doc on one axis.
type ComparisonBlock struct {
	DocID         string
	DocTitle      string
	Field         ComparisonFieldKey
	Snippet       string
	Normalized    string
	NumericValue  float64
	HasValue      bool
	Warning       bool
	WarningReason string
}

// ComparisonLoupe aggregates synchronized key blocks across 2–4 candidate documents.
type ComparisonLoupe struct {
	Docs   []ComparisonDoc
	Fields []ComparisonFieldMeta
	Blocks map[ComparisonFieldKey][]ComparisonBlock
	Traps  []string
}

func defaultComparisonFields() []ComparisonFieldMeta {
	return []ComparisonFieldMeta{
		{Key: CompareFieldPrice, Label: "总价与税率", Icon: "💰"},
		{Key: CompareFieldTerm, Label: "付款账期", Icon: "🗓️"},
		{Key: CompareFieldLiability, Label: "违约上限", Icon: "⚖️"},
		{Key: CompareFieldScope, Label: "交付范围", Icon: "📦"},
	}
}

var (
	reMoneyAmount = regexp.MustCompile(`(?i)(?:¥|￥|RMB|CNY|\$|USD)\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(万|k|K)?|([0-9][0-9,]*(?:\.[0-9]+)?)\s*(万元|万|元|USD|RMB)`)
	rePrepayPct   = regexp.MustCompile(`(?i)(?:预付|首付|签约即付|先付|签约付|prepay(?:ment)?|upfront|deposit)[^\d\n]{0,12}(\d{1,3})\s*%`)
	reAnyPct      = regexp.MustCompile(`(\d{1,3})\s*%`)
	reNetDays     = regexp.MustCompile(`(?i)(?:net[\s-]*|T\+|账期|月结|验收后[^\d]{0,6})(\d{1,3})\s*(?:天|日|个工作日|days?)?`)
	reDateToken   = regexp.MustCompile(`(?:\b20\d{2}[-/年.]\d{1,2}(?:[-/月.]\d{1,2})?|\d+\s*(?:个工作日|自然日|周|个月|days?|weeks?))`)
)

func splitDocClauses(content string) []string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	var out []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "-*•#0123456789.、) "))
		if line == "" {
			continue
		}
		// Split long single lines by Chinese/ASCII semicolons or sentence stops for precision.
		parts := strings.FieldsFunc(line, func(r rune) bool {
			return r == '；' || r == ';'
		})
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func parseMoneyValue(text string) (val float64, unit string, ok bool) {
	m := reMoneyAmount.FindStringSubmatch(text)
	if len(m) == 0 {
		return 0, "", false
	}
	numStr, mult := m[1], m[2]
	if numStr == "" {
		numStr, mult = m[3], m[4]
	}
	numStr = strings.ReplaceAll(numStr, ",", "")
	v, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return 0, "", false
	}
	switch strings.ToLower(mult) {
	case "万", "万元":
		v *= 10000
	case "k":
		v *= 1000
	}
	if strings.Contains(text, "$") || strings.Contains(strings.ToUpper(text), "USD") {
		unit = "$"
	} else {
		unit = "¥"
	}
	return v, unit, true
}

func formatMoneyCompact(v float64, unit string) string {
	if unit == "" {
		unit = "¥"
	}
	if v >= 10000 && math.Mod(v, 100) == 0 {
		return fmt.Sprintf("%s%.2f万", unit, v/10000)
	}
	return fmt.Sprintf("%s%.0f", unit, v)
}

func pickMatchingClauses(clauses []string, keywords []string, maxCount int) string {
	var hits []string
	for _, cl := range clauses {
		low := strings.ToLower(cl)
		for _, kw := range keywords {
			if strings.Contains(low, strings.ToLower(kw)) {
				hits = append(hits, cl)
				break
			}
		}
		if len(hits) >= maxCount {
			break
		}
	}
	return strings.Join(hits, "；")
}

// ExtractKeyComparisonBlocks extracts and normalizes high-risk fields (price,
// term, liability, scope) across 2–4 candidate documents and automatically
// flags outliers and traps (tax-exclusive pricing, high prepayment, unilateral
// clauses, scope exclusions).
func ExtractKeyComparisonBlocks(docs []ComparisonDoc) ComparisonLoupe {
	loupe := ComparisonLoupe{
		Docs:   slices.Clone(docs),
		Fields: defaultComparisonFields(),
		Blocks: make(map[ComparisonFieldKey][]ComparisonBlock, 4),
	}
	for _, f := range loupe.Fields {
		loupe.Blocks[f.Key] = make([]ComparisonBlock, len(docs))
	}

	priceKW := []string{"总价", "报价", "费用", "金额", "含税", "不含税", "未税", "税率", "增值税", "¥", "￥", "$", "rmb", "usd", "price", "total", "tax", "vat", "万", "元"}
	termKW := []string{"付款", "账期", "预付", "首付", "尾款", "验收", "分期", "交付日期", "工期", "截止", "工作日", "net", "t+", "payment", "prepay", "upfront", "deadline", "milestone"}
	liabKW := []string{"违约", "责任", "赔偿", "上限", "间接损失", "免责", "单方", "解除", "终止", "解释权", "liability", "cap", "penalty", "indemnity", "consequential", "indirect", "unilateral", "sole discretion"}
	scopeKW := []string{"范围", "交付", "包含", "不含", "不包含", "仅含", "平台", "源码", "源代码", "部署", "运维", "培训", "前提", "依赖", "ios", "android", "web", "macos", "windows", "scope", "deliverable", "excludes", "out of scope"}

	// Pass 1: Extract raw snippets & per-doc flags.
	var validPrices []float64
	anyTaxInclusive := false
	anyIncludesSource := false

	for i, doc := range docs {
		clauses := splitDocClauses(doc.Content)
		title := doc.Title
		if title == "" {
			title = fmt.Sprintf("方案 %d", i+1)
		}

		// --- 1. Price & Tax ---
		pSnip := pickMatchingClauses(clauses, priceKW, 2)
		pBlock := ComparisonBlock{DocID: doc.ID, DocTitle: title, Field: CompareFieldPrice, Snippet: pSnip}
		pLow := strings.ToLower(pSnip)
		if val, unit, ok := parseMoneyValue(pSnip); ok {
			pBlock.NumericValue = val
			pBlock.HasValue = true
			validPrices = append(validPrices, val)
			taxNote := "税率未注明"
			if containsAnyFold(pLow, "不含税", "未税", "另计税", "税前", "tax excluded", "excl. tax", "exclusive of tax", "plus tax") {
				taxNote = "不含税（需另计税费）"
				pBlock.Warning = true
				pBlock.WarningReason = "不含税报价陷阱：实际总支出需叠加税率"
			} else if containsAnyFold(pLow, "含税", "税后", "含增值税", "tax included", "incl. tax", "inclusive of tax") {
				taxNote = "含税"
				anyTaxInclusive = true
			}
			pBlock.Normalized = fmt.Sprintf("%s · %s", formatMoneyCompact(val, unit), taxNote)
		} else if pSnip != "" {
			pBlock.Normalized = truncateRunes(pSnip, 44, "…")
			if containsAnyFold(pLow, "不含税", "未税", "另计税", "exclusive of tax", "tax excluded") {
				pBlock.Warning = true
				pBlock.WarningReason = "不含税报价陷阱：需另计税费"
			}
		} else {
			pBlock.Normalized = "未披露总价/税率"
		}
		loupe.Blocks[CompareFieldPrice][i] = pBlock

		// --- 2. Term & Payment ---
		tSnip := pickMatchingClauses(clauses, termKW, 2)
		tBlock := ComparisonBlock{DocID: doc.ID, DocTitle: title, Field: CompareFieldTerm, Snippet: tSnip}
		tLow := strings.ToLower(tSnip)
		if m := rePrepayPct.FindStringSubmatch(tSnip); len(m) >= 2 {
			pct, _ := strconv.ParseFloat(m[1], 64)
			tBlock.NumericValue = pct
			tBlock.HasValue = true
			tBlock.Normalized = fmt.Sprintf("预付 %.0f%%", pct)
			if pct >= 50 {
				tBlock.Warning = true
				tBlock.WarningReason = fmt.Sprintf("高预付风险：签约需预付 %.0f%%，买方资金敞口大", pct)
			}
		} else if containsAnyFold(tLow, "全额预付", "100%预付", "签约全款", "100% upfront", "full prepayment") {
			tBlock.NumericValue = 100
			tBlock.HasValue = true
			tBlock.Normalized = "全额预付 100%"
			tBlock.Warning = true
			tBlock.WarningReason = "高预付风险：签约即付全款，缺乏验收约束"
		}
		if dm := reNetDays.FindStringSubmatch(tSnip); len(dm) >= 2 {
			days, _ := strconv.Atoi(dm[1])
			extra := fmt.Sprintf("账期 %d 天", days)
			if tBlock.Normalized == "" {
				tBlock.Normalized = extra
			} else {
				tBlock.Normalized += " · " + extra
			}
			if days >= 90 && !tBlock.Warning {
				tBlock.Warning = true
				tBlock.WarningReason = fmt.Sprintf("长账期波动：账期达 %d 天", days)
			}
		}
		if dt := reDateToken.FindString(tSnip); dt != "" && !strings.Contains(tBlock.Normalized, dt) {
			if tBlock.Normalized == "" {
				tBlock.Normalized = "交付 " + dt
			} else {
				tBlock.Normalized += " · " + dt
			}
		}
		if tBlock.Normalized == "" {
			if tSnip != "" {
				tBlock.Normalized = truncateRunes(tSnip, 44, "…")
			} else {
				tBlock.Normalized = "未注明付款与交付节点"
			}
		}
		if containsAnyFold(tLow, "验收前付清", "无验收", "不可退款", "non-refundable") && !tBlock.Warning {
			tBlock.Warning = true
			tBlock.WarningReason = "付款条款偏向卖方：缺乏验收挂钩或不可退款"
		}
		loupe.Blocks[CompareFieldTerm][i] = tBlock

		// --- 3. Liability & Breach Cap ---
		lSnip := pickMatchingClauses(clauses, liabKW, 2)
		lBlock := ComparisonBlock{DocID: doc.ID, DocTitle: title, Field: CompareFieldLiability, Snippet: lSnip}
		lLow := strings.ToLower(lSnip)
		switch {
		case containsAnyFold(lLow, "单方解除", "单方终止", "单方修改", "最终解释权", "unilateral", "sole discretion", "without notice"):
			lBlock.Warning = true
			lBlock.WarningReason = "单方不对等条款：含单方解除/解释权"
			lBlock.Normalized = "含单方解除/解释权"
		case containsAnyFold(lLow, "免除全部责任", "不承担任何", "概不负责", "no liability", "waive all liability"):
			lBlock.Warning = true
			lBlock.WarningReason = "责任完全免除陷阱：未约定最低赔偿保障"
			lBlock.Normalized = "免除全部赔偿责任"
		case containsAnyFold(lLow, "不承担间接损失", "排除间接损失", "consequential", "indirect loss"):
			lBlock.Warning = true
			lBlock.WarningReason = "间接损失免责：需确认数据丢失/业务中断是否纳入赔付"
			lBlock.Normalized = "排除间接损失"
		}
		if pctM := reAnyPct.FindStringSubmatch(lSnip); len(pctM) >= 2 && containsAnyFold(lLow, "上限", "不超过", "cap", "赔偿") {
			pct, _ := strconv.ParseFloat(pctM[1], 64)
			lBlock.NumericValue = pct
			lBlock.HasValue = true
			capTxt := fmt.Sprintf("责任上限 %.0f%%", pct)
			if lBlock.Normalized == "" {
				lBlock.Normalized = capTxt
			} else {
				lBlock.Normalized = capTxt + " · " + lBlock.Normalized
			}
			if pct <= 20 && !lBlock.Warning {
				lBlock.Warning = true
				lBlock.WarningReason = fmt.Sprintf("责任上限过低（仅 %.0f%%），违约威慑不足", pct)
			}
		}
		if lBlock.Normalized == "" {
			if lSnip != "" {
				lBlock.Normalized = truncateRunes(lSnip, 44, "…")
			} else {
				lBlock.Normalized = "未明确违约责任上限"
			}
		}
		loupe.Blocks[CompareFieldLiability][i] = lBlock

		// --- 4. Scope & Assumptions ---
		sSnip := pickMatchingClauses(clauses, scopeKW, 2)
		sBlock := ComparisonBlock{DocID: doc.ID, DocTitle: title, Field: CompareFieldScope, Snippet: sSnip}
		sLow := strings.ToLower(sSnip)
		if containsAnyFold(sLow, "含源码", "交付源码", "提供源代码", "source code included") && !containsAnyFold(sLow, "不含源码", "不包含源码") {
			anyIncludesSource = true
		}
		if containsAnyFold(sLow, "不含源码", "不包含源码", "不含运维", "不包含运维", "不含部署", "不包含部署", "仅含", "excludes", "not included", "out of scope") {
			sBlock.Warning = true
			sBlock.WarningReason = "范围缩水预警：存在显式排除项（源码/部署/运维或平台受限）"
		}
		if sSnip != "" {
			sBlock.Normalized = truncateRunes(sSnip, 48, "…")
		} else {
			sBlock.Normalized = "未明确交付边界"
		}
		loupe.Blocks[CompareFieldScope][i] = sBlock
	}

	// Pass 2: Cross-candidate outlier & comparative trap checks.
	if len(validPrices) >= 2 {
		sorted := slices.Clone(validPrices)
		slices.Sort(sorted)
		median := sorted[len(sorted)/2]
		if len(sorted)%2 == 0 {
			median = (sorted[len(sorted)/2-1] + sorted[len(sorted)/2]) / 2
		}
		for i := range loupe.Blocks[CompareFieldPrice] {
			b := &loupe.Blocks[CompareFieldPrice][i]
			if !b.HasValue && len(validPrices) > 0 {
				b.Warning = true
				b.WarningReason = "缺失报价对比项：其他候选均已披露总价"
				continue
			}
			if b.Warning && anyTaxInclusive && strings.Contains(b.WarningReason, "不含税") {
				b.WarningReason = "不含税报价陷阱：与其余含税候选口径不一致，实际成本更高"
			} else if !b.Warning && median > 0 {
				diff := (b.NumericValue - median) / median
				if diff >= 0.25 {
					b.Warning = true
					b.WarningReason = fmt.Sprintf("报价显著偏高：高于中位价 %.0f%%", diff*100)
				} else if diff <= -0.25 {
					b.Warning = true
					b.WarningReason = fmt.Sprintf("异常低价预警：低于中位价 %.0f%%，需核查隐性增项", -diff*100)
				}
			}
		}
	}
	if anyIncludesSource {
		for i := range loupe.Blocks[CompareFieldScope] {
			b := &loupe.Blocks[CompareFieldScope][i]
			low := strings.ToLower(b.Snippet)
			if !b.Warning && !containsAnyFold(low, "源码", "源代码", "source code") && len(docs) >= 2 {
				b.Warning = true
				b.WarningReason = "交付差异：其他候选包含源码交付，本方案未明确承诺"
			}
		}
	}

	// Collect concise top-level trap summaries.
	for _, f := range loupe.Fields {
		for _, b := range loupe.Blocks[f.Key] {
			if b.Warning {
				loupe.Traps = append(loupe.Traps, fmt.Sprintf("%s · %s：%s", b.DocTitle, f.Label, b.WarningReason))
			}
		}
	}
	return loupe
}

// OpenKeyBlockLoupe extracts key comparison blocks across docs and opens the
// synchronized Loupe panel scoped to the current (sessionID, docKey) on the
// highest-priority field (first field with a trap).
func (s *Shell) OpenKeyBlockLoupe(docKey string, docs []ComparisonDoc) ComparisonLoupe {
	rep := ExtractKeyComparisonBlocks(docs)
	st := evidenceExt(s)
	sessID := ""
	if s != nil {
		sessID = s.activeSessID()
	}
	st.mu.Lock()
	st.loupeSessionID = sessID
	st.loupeDocKey = docKey
	st.loupeReport = rep
	st.mu.Unlock()

	focus := CompareFieldPrice
	for _, f := range rep.Fields {
		hasWarn := false
		for _, b := range rep.Blocks[f.Key] {
			if b.Warning {
				hasWarn = true
				break
			}
		}
		if hasWarn {
			focus = f.Key
			break
		}
	}
	st.loupeField.Set(focus)
	st.loupeOpen.Set(true)
	st.loupeRev.Set(st.loupeRev.Peek() + 1)
	return rep
}

// CloseKeyBlockLoupe hides the synchronized Key-Block Loupe panel and clears scoped state.
func (s *Shell) CloseKeyBlockLoupe() {
	st := evidenceExt(s)
	st.mu.Lock()
	st.loupeSessionID = ""
	st.loupeDocKey = ""
	st.loupeReport = ComparisonLoupe{}
	st.mu.Unlock()
	st.loupeOpen.Set(false)
	st.loupeRev.Set(st.loupeRev.Peek() + 1)
}

// isKeyBlockLoupeActiveFor reports whether the Key-Block Loupe is currently open
// for BOTH the active session and docKey.
func (s *Shell) isKeyBlockLoupeActiveFor(docKey string) bool {
	st := evidenceExt(s)
	if !st.loupeOpen.Peek() {
		return false
	}
	curSess := ""
	if s != nil {
		curSess = s.activeSessID()
	}
	st.mu.Lock()
	match := st.loupeDocKey != "" && st.loupeDocKey == docKey && st.loupeSessionID == curSess
	st.mu.Unlock()
	return match
}

// clearStaleKeyBlockLoupe resets loupe state when the user navigates to a
// different artifact or session so another document's comparison never bleeds over.
func (s *Shell) clearStaleKeyBlockLoupe(docKey string) {
	st := evidenceExt(s)
	curSess := ""
	if s != nil {
		curSess = s.activeSessID()
	}
	st.mu.Lock()
	stale := (st.loupeDocKey != "" && st.loupeDocKey != docKey) ||
		(st.loupeSessionID != "" && st.loupeSessionID != curSess)
	if stale {
		st.loupeSessionID = ""
		st.loupeDocKey = ""
		st.loupeReport = ComparisonLoupe{}
	}
	st.mu.Unlock()
	if stale && st.loupeOpen.Peek() {
		if c := safeCurrentUIContext(); c != nil {
			c.Post(func() {
				st.mu.Lock()
				stillCleared := st.loupeDocKey == ""
				st.mu.Unlock()
				if stillCleared {
					st.loupeOpen.Set(false)
					st.loupeRev.Set(st.loupeRev.Peek() + 1)
				}
			})
		} else {
			st.loupeOpen.Set(false)
			st.loupeRev.Set(st.loupeRev.Peek() + 1)
		}
	}
}

// collectComparableDocsForArtifact gathers up to 4 candidate drafts for Loupe comparison:
// the current buffer + prior artifact revisions and/or sibling text/markdown files.
func (s *Shell) collectComparableDocsForArtifact(d *artifactDocState) []ComparisonDoc {
	if d == nil {
		return nil
	}
	var docs []ComparisonDoc
	curText := ""
	if x := d.current(); x != nil {
		if x.buffer != nil {
			curText = x.buffer.String()
		} else {
			curText = string(x.raw)
		}
	}
	curTitle := d.meta.Title
	if curTitle == "" {
		curTitle = s.tr("当前版本", "Current Draft")
	}
	docs = append(docs, ComparisonDoc{
		ID:      d.meta.ID + "@cur",
		Title:   curTitle,
		Content: curText,
	})

	// 1. Add sibling markdown/txt files in the same workspace folder (great for quoteA/quoteB/quoteC).
	dir := ""
	wp := strings.TrimSpace(d.meta.WorkingPath)
	if wp != "" {
		dir = filepath.Dir(wp)
	} else {
		dir = strings.TrimSpace(s.wbEffectiveWorkDir(s.activeSession()))
	}
	seenTitles := map[string]bool{strings.ToLower(curTitle): true}
	if dir != "" {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, ent := range entries {
				if len(docs) >= 4 || ent.IsDir() {
					continue
				}
				full := filepath.Join(dir, ent.Name())
				if wp != "" && filepath.Clean(full) == filepath.Clean(wp) {
					continue
				}
				if seenTitles[strings.ToLower(ent.Name())] {
					continue
				}
				ext := strings.ToLower(filepath.Ext(ent.Name()))
				if ext != ".md" && ext != ".markdown" && ext != ".txt" {
					continue
				}
				if raw, err := os.ReadFile(full); err == nil && len(raw) > 0 && len(raw) <= 256*1024 {
					seenTitles[strings.ToLower(ent.Name())] = true
					docs = append(docs, ComparisonDoc{
						ID:      full,
						Title:   ent.Name(),
						Content: string(raw),
					})
				}
			}
		}
	}

	// 2. Add sibling markdown/text artifacts registered in the same session.
	if len(docs) < 4 && s.artifactSvc != nil {
		if list, err := s.artifactSvc.List(artifact.ListFilter{SessionID: d.session}); err == nil {
			for _, item := range list {
				if len(docs) >= 4 {
					break
				}
				if item.ID == d.meta.ID || seenTitles[strings.ToLower(item.Title)] {
					continue
				}
				kind := artifactKind(item)
				if kind != "markdown" && kind != "code" {
					continue
				}
				if vs, err := s.artifactSvc.Versions(item.ID); err == nil && len(vs) > 0 {
					for _, v := range vs {
						if v.ID == item.HeadRevisionID {
							if raw, err := s.artifactSvc.Blobs.Read(v.BlobHash); err == nil && len(raw) > 0 && len(raw) <= 256*1024 {
								seenTitles[strings.ToLower(item.Title)] = true
								docs = append(docs, ComparisonDoc{
									ID:      item.ID,
									Title:   item.Title,
									Content: string(raw),
								})
							}
							break
						}
					}
				}
			}
		}
	}

	// 3. Fall back to earlier revisions of the same artifact if we still have < 2 docs.
	if len(docs) < 2 && s.artifactSvc != nil && d.meta.ID != "" {
		versions := d.versions
		if len(versions) == 0 {
			versions, _ = s.artifactSvc.Versions(d.meta.ID)
		}
		for _, v := range versions {
			if len(docs) >= 4 {
				break
			}
			if d.current() != nil && v.ID == d.current().rev.ID {
				continue
			}
			if raw, err := s.artifactSvc.Blobs.Read(v.BlobHash); err == nil && len(raw) > 0 {
				docs = append(docs, ComparisonDoc{
					ID:      v.ID,
					Title:   fmt.Sprintf("%s (v%d)", curTitle, v.Number),
					Content: string(raw),
				})
			}
		}
	}
	return docs
}

// renderKeyBlockLoupe renders the synchronized multi-option key-block comparison
// panel ONLY when the loupe is open for BOTH the current session and docKey.
func (s *Shell) renderKeyBlockLoupe(keyPrefix, docKey string) {
	st := evidenceExt(s)
	accent := s.consoleAccent()
	lk := curLook()

	ui.Show(func() bool {
		_ = st.loupeRev.Get()
		if !st.loupeOpen.Get() {
			return false
		}
		curSess := ""
		if s != nil {
			curSess = s.activeSessID()
		}
		st.mu.Lock()
		match := st.loupeDocKey != "" && st.loupeDocKey == docKey && st.loupeSessionID == curSess
		st.mu.Unlock()
		return match
	}, func() {
		ui.Dynamic(func() {
			_ = st.loupeRev.Get()
			activeField := st.loupeField.Get()
			curSess := ""
			if s != nil {
				curSess = s.activeSessID()
			}
			st.mu.Lock()
			match := st.loupeDocKey != "" && st.loupeDocKey == docKey && st.loupeSessionID == curSess
			rep := st.loupeReport
			st.mu.Unlock()
			if !match {
				return
			}

			ui.Column().Key(keyPrefix+"-loupe-card").Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Gap(8), style.Radius(12),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
				style.NoShrink(true),
			).Children(func() {
				// Header row
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("⚖️ 对比关键块 · 同步放大镜", "⚖️ Synchronized Key-Block Loupe")).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					statusPill(fmt.Sprintf(s.tr("%d 份候选", "%d options"), len(rep.Docs)), theme.SurfaceHigh, theme.Ink2)
					if len(rep.Traps) > 0 {
						statusPill(fmt.Sprintf(s.tr("⚠️ 发现 %d 处风险", "⚠️ %d warnings"), len(rep.Traps)), theme.ErrBg, theme.ErrFg)
					}
					ui.Spacer()
					mini(keyPrefix+"-loupe-close", s.tr("收起对比", "Close")).OnClick(s.CloseKeyBlockLoupe)
				})

				// Field switcher tabs
				ui.Row().Style(style.Width(style.Fill), style.Gap(5), style.Wrap(true), style.Align(style.Center)).Children(func() {
					for _, f := range rep.Fields {
						f := f
						warnCount := 0
						for _, blk := range rep.Blocks[f.Key] {
							if blk.Warning {
								warnCount++
							}
						}
						isSel := activeField == f.Key
						bg, fg := theme.SurfaceLowest, theme.Ink2
						bd := theme.Outline
						if isSel {
							bg, fg, bd = accent.Container, accent.OnContainer, accent.Primary
						}
						lbl := f.Icon + " " + f.Label
						if warnCount > 0 {
							lbl += fmt.Sprintf(" (%d)", warnCount)
						}
						ui.Row().Key(keyPrefix+"-loupe-tab-"+string(f.Key)).Role(ui.RoleButton).Label(f.Label).Focusable().Style(
							style.Height(26), style.Padding(0, 10), style.Radius(999), style.Align(style.Center),
							style.Background(bg), style.BorderWidth(1), style.BorderColor(bd),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).Children(func() {
							ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() { st.loupeField.Set(f.Key) })
					}
				})

				// Side-by-side synchronized zoomed candidate cards
				blocks := rep.Blocks[activeField]
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true), style.Align(style.Stretch)).Children(func() {
					for idx, blk := range blocks {
						bdCol := theme.Line
						cardBg := theme.SurfaceLowest
						if blk.Warning {
							bdCol = theme.ErrFg.Alpha(0.55)
							cardBg = theme.ErrBg.Over(theme.SurfaceLowest)
						}
						ui.Column().Key(fmt.Sprintf("%s-loupe-doc-%d", keyPrefix, idx)).Style(
							style.Grow(1), style.MinWidth(200), style.Basis(0),
							style.Padding(9, 11), style.Gap(5), style.Radius(10),
							style.Background(cardBg), style.BorderWidth(1), style.BorderColor(bdCol),
						).Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(5)).Children(func() {
								ui.Text(blk.DocTitle).Style(
									style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink),
									style.Grow(1), style.MinWidth(0), style.SingleLine(true),
								)
								if blk.Warning {
									statusPill(s.tr("风险", "Risk"), theme.ErrBg, theme.ErrFg)
								}
							})
							ui.Text(blk.Normalized).Style(
								style.FontSize(12.5), style.FontWeight(600),
								style.TextColor(func() style.Color {
									if blk.Warning {
										return theme.ErrFg
									}
									return accent.Primary
								}()),
							)
							snip := strings.TrimSpace(blk.Snippet)
							if snip == "" {
								snip = s.tr("（未检索到相关条款原文）", "(No matching clause found)")
							}
							ui.Text(snip).Selectable().Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink2))
							if blk.Warning && blk.WarningReason != "" {
								ui.Text("⚠️ "+blk.WarningReason).Style(style.FontSize(11), style.FontWeight(550), style.TextColor(theme.ErrFg))
							}
						})
					}
				})
			})
		})
	})
}

// ============================================================================
// FEATURE #12 — INTRA-DOCUMENT PARAGRAPH PREMISE DEPENDENCY RED/YELLOW LIGHTS
// ============================================================================

// DocLightStatus classifies a paragraph's dependency diagnostic status.
type DocLightStatus string

const (
	DocLightNone   DocLightStatus = "none"
	DocLightRed    DocLightStatus = "conflict"      // 🔴 contradicts quoted source/constraint in doc
	DocLightYellow DocLightStatus = "stale_premise" // 🟡 downstream paragraph depends on changed upstream premise
)

// DocPremiseEdge captures a directed dependency from an upstream paragraph's
// premise concept to a downstream paragraph that relies on it.
type DocPremiseEdge struct {
	FromPara int
	ToPara   int
	Concept  string
	Reason   string
}

// DocParagraphLight describes a red or yellow diagnostic light on a paragraph.
type DocParagraphLight struct {
	ParaIdx      int
	Heading      string
	Text         string
	Status       DocLightStatus
	UpstreamPara int
	Concept      string
	Reason       string
	Resolved     bool
}

// DocDependencyGraph holds parsed paragraphs, directed premise edges, and lights.
type DocDependencyGraph struct {
	DocID       string
	Paragraphs  []mdParagraph
	Edges       []DocPremiseEdge
	Lights      map[int]*DocParagraphLight
	ChangedPara []int
}

type premiseConceptSpec struct {
	Name        string
	Keywords    []string // any presence registers involvement in this concept
	PosPolarity []string // polarity A tokens (e.g. "免登录", "纯本地", "免费")
	NegPolarity []string // polarity B tokens (e.g. "必须登录", "云端同步", "付费")
	PosLabel    string
	NegLabel    string
}

func premiseConceptSpecs() []premiseConceptSpec {
	return []premiseConceptSpec{
		{
			Name:        "准入方式",
			Keywords:    []string{"免登录", "匿名", "游客", "无需注册", "必须登录", "强制登录", "账号登录", "sso", "oauth", "企业微信", "实名", "登录态", "用户身份", "账号体系", "个人历史", "账号配额", "guest", "anonymous", "require login", "auth required", "sign in"},
			PosPolarity: []string{"免登录", "匿名", "游客", "无需注册", "无需登录", "guest", "anonymous", "no login"},
			NegPolarity: []string{"必须登录", "强制登录", "账号登录", "sso", "oauth", "实名认证", "require login", "auth required", "mandatory login", "登录后", "登录态", "绑定账号"},
			PosLabel:    "免登录/匿名访客",
			NegLabel:    "强制账号登录",
		},
		{
			Name:        "数据存储",
			Keywords:    []string{"纯本地", "零云端", "离线", "本地存储", "云端同步", "saas", "中心化服务器", "上传云端", "多端云同步", "local-only", "offline", "cloud sync", "server storage"},
			PosPolarity: []string{"纯本地", "零云端", "完全离线", "不出本地", "local-only", "zero-cloud", "offline-only"},
			NegPolarity: []string{"云端同步", "上传服务器", "中心化数据库", "saas", "云端存储", "cloud sync", "remote server"},
			PosLabel:    "纯本地/零云端",
			NegLabel:    "云端同步存储",
		},
		{
			Name:        "定价方案",
			Keywords:    []string{"免费", "开源", "付费", "订阅", "按座收费", "企业版", "收费", "定价", "计费", "pricing", "subscription", "free tier", "paid"},
			PosPolarity: []string{"完全免费", "永久免费", "免费开源", "free forever", "completely free"},
			NegPolarity: []string{"按座收费", "订阅制", "付费解锁", "企业版收费", "paid subscription", "per-seat"},
			PosLabel:    "免费/开源模式",
			NegLabel:    "付费订阅模式",
		},
		{
			Name:        "平台范围",
			Keywords:    []string{"仅 web", "纯桌面", "仅 macos", "跨平台", "windows", "macos", "linux", "ios", "android", "移动端", "小程序", "web-only", "desktop-only"},
			PosPolarity: []string{"仅 web", "仅 macos", "单平台", "web-only", "macos-only"},
			NegPolarity: []string{"跨平台", "全平台", "windows", "ios", "android", "双端同步", "cross-platform"},
			PosLabel:    "单一平台范围",
			NegLabel:    "跨平台/多端范围",
		},
		{
			Name:        "交付周期",
			Keywords:    []string{"上线时间", "排期", "交付周期", "工期", "里程碑", "截止日期", "deadline", "milestone", "q1", "q2", "q3", "q4"},
			PosPolarity: []string{"两周", "14天", "q1", "q2"},
			NegPolarity: []string{"三个月", "90天", "q3", "q4", "延期"},
			PosLabel:    "短期排期",
			NegLabel:    "长周期排期",
		},
		{
			Name:        "性能与SLA",
			Keywords:    []string{"sla", "可用性", "99.9%", "99.99%", "120hz", "延迟", "并发", "qps", "吞吐", "latency", "uptime"},
			PosPolarity: []string{"99.99%", "120hz", "毫秒级", "零延迟"},
			NegPolarity: []string{"尽力而为", "best-effort", "离线批处理", "小时级"},
			PosLabel:    "高SLA/实时指标",
			NegLabel:    "宽松/批处理指标",
		},
	}
}

type paraConceptMatch struct {
	Concept  string
	Polarity int // +1 pos, -1 neg, 0 neutral/reference
	Tokens   []string
}

func extractParaConcepts(p mdParagraph) map[string]paraConceptMatch {
	low := strings.ToLower(p.Text + " " + p.Heading)
	res := make(map[string]paraConceptMatch)
	for _, spec := range premiseConceptSpecs() {
		matched := false
		for _, kw := range spec.Keywords {
			if strings.Contains(low, strings.ToLower(kw)) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		pol := 0
		var toks []string
		for _, tok := range spec.PosPolarity {
			if strings.Contains(low, strings.ToLower(tok)) {
				pol++
				toks = append(toks, tok)
			}
		}
		for _, tok := range spec.NegPolarity {
			if strings.Contains(low, strings.ToLower(tok)) {
				pol--
				toks = append(toks, tok)
			}
		}
		normPol := 0
		if pol > 0 {
			normPol = 1
		} else if pol < 0 {
			normPol = -1
		}
		res[spec.Name] = paraConceptMatch{
			Concept:  spec.Name,
			Polarity: normPol,
			Tokens:   toks,
		}
	}
	return res
}

func isQuotedConstraintParagraph(p mdParagraph) bool {
	if p.IsQuote {
		return true
	}
	low := strings.ToLower(p.Text + " " + p.Heading)
	return containsAnyFold(low, "引用", "出处", "来源：", "法规", "合规要求", "硬约束", "合同条款", "监管要求", "compliance", "source:", "constraint:", "sla 承诺")
}

// alignParagraphsLCS aligns oldParas and newParas using Longest Common
// Subsequence over exact trimmed paragraph text so inserting or deleting
// paragraphs never falsely flags unchanged shifted paragraphs as edited.
// Unmatched gaps between LCS anchors are paired by concept/heading similarity
// so edited paragraphs map to their old counterpart (newToOld[j] >= 0) while
// newly inserted paragraphs map to -1.
func alignParagraphsLCS(
	oldParas, newParas []mdParagraph,
	oldConcepts, newConcepts []map[string]paraConceptMatch,
) (newToOld []int, editedSet map[int]bool, changedOrder []int) {
	m, n := len(oldParas), len(newParas)
	newToOld = make([]int, n)
	for j := range newToOld {
		newToOld[j] = -1
	}
	editedSet = make(map[int]bool)
	if n == 0 {
		return newToOld, editedSet, nil
	}

	oldNorm := make([]string, m)
	for i, p := range oldParas {
		oldNorm[i] = strings.TrimSpace(p.Text)
	}
	newNorm := make([]string, n)
	for j, p := range newParas {
		newNorm[j] = strings.TrimSpace(p.Text)
	}

	type anchorPair struct {
		oldIdx int
		newIdx int
	}
	var anchors []anchorPair

	// Trim common prefix and suffix for O(changed window) fast path.
	prefix := 0
	for prefix < m && prefix < n && oldNorm[prefix] == newNorm[prefix] {
		anchors = append(anchors, anchorPair{oldIdx: prefix, newIdx: prefix})
		prefix++
	}
	oldEnd, newEnd := m, n
	var suffixAnchors []anchorPair
	for oldEnd > prefix && newEnd > prefix && oldNorm[oldEnd-1] == newNorm[newEnd-1] {
		oldEnd--
		newEnd--
		suffixAnchors = append(suffixAnchors, anchorPair{oldIdx: oldEnd, newIdx: newEnd})
	}
	slices.Reverse(suffixAnchors)

	// LCS on the remaining middle window [prefix:oldEnd] vs [prefix:newEnd].
	om, nn := oldEnd-prefix, newEnd-prefix
	if om > 0 && nn > 0 {
		if int64(om)*int64(nn) <= 4_000_000 {
			dp := make([][]int, om+1)
			for i := range dp {
				dp[i] = make([]int, nn+1)
			}
			for i := om - 1; i >= 0; i-- {
				for j := nn - 1; j >= 0; j-- {
					if oldNorm[prefix+i] == newNorm[prefix+j] {
						dp[i][j] = dp[i+1][j+1] + 1
					} else if dp[i+1][j] >= dp[i][j+1] {
						dp[i][j] = dp[i+1][j]
					} else {
						dp[i][j] = dp[i][j+1]
					}
				}
			}
			i, j := 0, 0
			for i < om && j < nn {
				if oldNorm[prefix+i] == newNorm[prefix+j] {
					anchors = append(anchors, anchorPair{oldIdx: prefix + i, newIdx: prefix + j})
					i++
					j++
				} else if dp[i+1][j] >= dp[i][j+1] {
					i++
				} else {
					j++
				}
			}
		} else {
			// Guardrail fallback for giant documents: greedy ordered occurrence match.
			occ := make(map[string][]int, om)
			for i := prefix; i < oldEnd; i++ {
				occ[oldNorm[i]] = append(occ[oldNorm[i]], i)
			}
			lastOld := prefix - 1
			for j := prefix; j < newEnd; j++ {
				for _, oi := range occ[newNorm[j]] {
					if oi > lastOld {
						anchors = append(anchors, anchorPair{oldIdx: oi, newIdx: j})
						lastOld = oi
						break
					}
				}
			}
		}
	}
	anchors = append(anchors, suffixAnchors...)

	for _, a := range anchors {
		newToOld[a.newIdx] = a.oldIdx
	}

	// Process every gap between consecutive LCS anchors.
	sentinels := make([]anchorPair, 0, len(anchors)+2)
	sentinels = append(sentinels, anchorPair{oldIdx: -1, newIdx: -1})
	sentinels = append(sentinels, anchors...)
	sentinels = append(sentinels, anchorPair{oldIdx: m, newIdx: n})

	for idx := 0; idx < len(sentinels)-1; idx++ {
		oLo, oHi := sentinels[idx].oldIdx+1, sentinels[idx+1].oldIdx
		nLo, nHi := sentinels[idx].newIdx+1, sentinels[idx+1].newIdx
		for nj := nLo; nj < nHi; nj++ {
			editedSet[nj] = true
			changedOrder = append(changedOrder, nj)
		}
		if oLo >= oHi || nLo >= nHi {
			continue
		}
		// Pair modified paragraphs inside this gap using concept/heading similarity.
		usedOld := make(map[int]bool, oHi-oLo)
		oldSpan := float64(max(1, oHi-oLo))
		newSpan := float64(max(1, nHi-nLo))
		for nj := nLo; nj < nHi; nj++ {
			bestOld := -1
			bestScore := -1e9
			relNew := float64(nj-nLo) / newSpan
			for oi := oLo; oi < oHi; oi++ {
				if usedOld[oi] {
					continue
				}
				score := 0.0
				for cname := range newConcepts[nj] {
					if _, ok := oldConcepts[oi][cname]; ok {
						score += 3.0
					}
				}
				if newParas[nj].Heading != "" && newParas[nj].Heading == oldParas[oi].Heading {
					score += 2.0
				}
				if newParas[nj].IsQuote == oldParas[oi].IsQuote {
					score += 1.0
				}
				relOld := float64(oi-oLo) / oldSpan
				score -= math.Abs(relNew - relOld)
				if score > bestScore {
					bestScore = score
					bestOld = oi
				}
			}
			// Only pair when there is a meaningful match or equal-sized edit gap.
			if bestOld >= 0 && (bestScore >= 1.5 || (oHi-oLo == nHi-nLo)) {
				newToOld[nj] = bestOld
				usedOld[bestOld] = true
			}
		}
	}
	return newToOld, editedSet, changedOrder
}

// AnalyzeDocDependencies splits Markdown/PRD text into numbered paragraphs,
// extracts premise entities & directed dependency edges, and lights 🔴 red
// (conflict with quoted citation/constraint) and 🟡 yellow (downstream stale
// premise) lights when upstream paragraphs change.
func AnalyzeDocDependencies(docID, oldText, newText string) DocDependencyGraph {
	oldParas := splitMarkdownParagraphs(oldText)
	newParas := splitMarkdownParagraphs(newText)

	graph := DocDependencyGraph{
		DocID:      docID,
		Paragraphs: newParas,
		Lights:     make(map[int]*DocParagraphLight),
	}
	if len(newParas) == 0 {
		return graph
	}

	newConcepts := make([]map[string]paraConceptMatch, len(newParas))
	for i, p := range newParas {
		newConcepts[i] = extractParaConcepts(p)
	}
	oldConcepts := make([]map[string]paraConceptMatch, len(oldParas))
	for i, p := range oldParas {
		oldConcepts[i] = extractParaConcepts(p)
	}

	// 1. Build directed premise dependency graph: upstreamPara -> downstreamPara.
	// Connect each concept's upstream defining paragraph to every later paragraph
	// referencing that same concept.
	firstDefiner := make(map[string]int)
	for i := range newParas {
		for cname := range newConcepts[i] {
			if prev, exists := firstDefiner[cname]; exists && prev < i {
				graph.Edges = append(graph.Edges, DocPremiseEdge{
					FromPara: prev,
					ToPara:   i,
					Concept:  cname,
					Reason:   fmt.Sprintf("第 %d 段依赖第 %d 段定义的「%s」前提", i+1, prev+1, cname),
				})
			} else {
				firstDefiner[cname] = i
			}
		}
	}

	// 2. Detect edited/inserted paragraphs via LCS alignment so inserting or
	// deleting paragraphs does not misclassify shifted unchanged paragraphs.
	var newToOld []int
	editedSet := make(map[int]bool)
	if strings.TrimSpace(oldText) != strings.TrimSpace(newText) {
		newToOld, editedSet, graph.ChangedPara = alignParagraphsLCS(oldParas, newParas, oldConcepts, newConcepts)
	} else {
		newToOld = make([]int, len(newParas))
		for i := range newToOld {
			newToOld[i] = i
		}
	}

	// 3. Red light check (🔴 conflict):
	// Any edited paragraph (or any defining paragraph) that directly contradicts a
	// quoted source citation / hard constraint paragraph in the document lights 🔴.
	for i, np := range newParas {
		if len(editedSet) > 0 && !editedSet[i] {
			continue
		}
		if isQuotedConstraintParagraph(np) {
			continue
		}
		for cname, cm := range newConcepts[i] {
			if cm.Polarity == 0 {
				continue
			}
			for j, other := range newParas {
				if i == j || !isQuotedConstraintParagraph(other) {
					continue
				}
				if om, ok := newConcepts[j][cname]; ok && om.Polarity != 0 && om.Polarity != cm.Polarity {
					graph.Lights[i] = &DocParagraphLight{
						ParaIdx:      i,
						Heading:      np.Heading,
						Text:         np.Text,
						Status:       DocLightRed,
						UpstreamPara: j,
						Concept:      cname,
						Reason:       fmt.Sprintf("引用冲突：第 %d 段修改后的「%s」与第 %d 段引用约束相悖", i+1, cname, j+1),
					}
					break
				}
			}
		}
	}

	// 4. Yellow light propagation (🟡 stale_premise):
	// For every edited upstream paragraph u whose concept/text changed, walk
	// downstream edges and mark unedited dependent paragraphs yellow.
	if len(editedSet) > 0 {
		adj := make(map[int][]DocPremiseEdge)
		for _, e := range graph.Edges {
			adj[e.FromPara] = append(adj[e.FromPara], e)
		}
		type queueItem struct {
			para    int
			origin  int
			concept string
		}
		var queue []queueItem
		for _, u := range graph.ChangedPara {
			oldIdx := -1
			if u >= 0 && u < len(newToOld) {
				oldIdx = newToOld[u]
			}
			for _, e := range adj[u] {
				conceptChanged := false
				if oldIdx < 0 {
					// Newly inserted upstream defining paragraph with no old counterpart.
					conceptChanged = true
				} else {
					oldPol := 0
					if om, ok := oldConcepts[oldIdx][e.Concept]; ok {
						oldPol = om.Polarity
					}
					newPol := newConcepts[u][e.Concept].Polarity
					if oldPol != newPol || strings.TrimSpace(oldParas[oldIdx].Text) != strings.TrimSpace(newParas[u].Text) {
						conceptChanged = true
					}
				}
				if conceptChanged {
					queue = append(queue, queueItem{para: e.ToPara, origin: u, concept: e.Concept})
				}
			}
		}
		visited := make(map[int]bool)
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if visited[cur.para] || editedSet[cur.para] || isQuotedConstraintParagraph(newParas[cur.para]) {
				continue
			}
			visited[cur.para] = true
			if existing := graph.Lights[cur.para]; existing == nil || existing.Status != DocLightRed {
				graph.Lights[cur.para] = &DocParagraphLight{
					ParaIdx:      cur.para,
					Heading:      newParas[cur.para].Heading,
					Text:         newParas[cur.para].Text,
					Status:       DocLightYellow,
					UpstreamPara: cur.origin,
					Concept:      cur.concept,
					Reason:       fmt.Sprintf("前提已变：依赖第 %d 段「%s」", cur.origin+1, cur.concept),
				}
			}
			for _, nextEdge := range adj[cur.para] {
				if nextEdge.Concept == cur.concept && !visited[nextEdge.ToPara] {
					queue = append(queue, queueItem{para: nextEdge.ToPara, origin: cur.origin, concept: cur.concept})
				}
			}
		}
	}

	return graph
}

// SetDocDependencyBaseline initializes or updates the baseline snapshot for docID
// and refreshes its live dependency graph against currentText.
func (s *Shell) SetDocDependencyBaseline(docID, baselineText, currentText string) DocDependencyGraph {
	st := evidenceExt(s)
	st.mu.Lock()
	st.docBaselines[docID] = baselineText
	g := AnalyzeDocDependencies(docID, baselineText, currentText)
	st.depGraphs[docID] = &g
	st.mu.Unlock()
	st.depRev.Set(st.depRev.Peek() + 1)
	return g
}

// TrackDocDependencies records the initial baseline on first observation of docID,
// and re-analyzes whenever currentText diverges from the baseline.
func (s *Shell) TrackDocDependencies(docID, currentText string) DocDependencyGraph {
	st := evidenceExt(s)
	st.mu.Lock()
	base, exists := st.docBaselines[docID]
	if !exists {
		st.docBaselines[docID] = currentText
		base = currentText
	}
	if prev, ok := st.depGraphs[docID]; ok && base == currentText && len(prev.Lights) == 0 {
		cp := *prev
		st.mu.Unlock()
		return cp
	}
	g := AnalyzeDocDependencies(docID, base, currentText)
	// Preserve resolved status for lights already synced on identical paragraph text.
	if prev, ok := st.depGraphs[docID]; ok && prev != nil {
		for idx, oldLight := range prev.Lights {
			if oldLight != nil && oldLight.Resolved {
				if curLight, ok := g.Lights[idx]; ok && curLight != nil && curLight.Text == oldLight.Text {
					curLight.Resolved = true
				}
			}
		}
	}
	st.depGraphs[docID] = &g
	st.mu.Unlock()
	return g
}

func (s *Shell) activeDocDependencies(docID string) (*DocDependencyGraph, bool) {
	st := evidenceExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	g, ok := st.depGraphs[docID]
	if !ok || g == nil {
		return nil, false
	}
	for _, l := range g.Lights {
		if l != nil && !l.Resolved && l.Status != DocLightNone {
			return g, true
		}
	}
	return g, false
}

func (s *Shell) lookupDocLightContext(docID string, paraIdx int, paras []mdParagraph) (upstreamText, concept, reason string) {
	st := evidenceExt(s)
	st.mu.Lock()
	g := st.depGraphs[docID]
	var light *DocParagraphLight
	if g != nil {
		if l, ok := g.Lights[paraIdx]; ok && l != nil {
			cp := *l
			light = &cp
		}
	}
	st.mu.Unlock()
	if light != nil {
		concept = light.Concept
		reason = light.Reason
		if light.UpstreamPara >= 0 && light.UpstreamPara < len(paras) {
			upstreamText = paras[light.UpstreamPara].Text
		}
	}
	return upstreamText, concept, reason
}

func (s *Shell) computeDependentParagraphRewrite(ctx context.Context, target mdParagraph, upstreamText, concept string, paraIdx int) string {
	rewritten := ""
	if s != nil && s.wikiLLM != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
		}
		sys := "你是文档一致性同步助手。仅重写给定的单段正文，使其与上游已修改的前提保持完全一致，输出改写后的纯段落文本，不要附加解释。"
		user := fmt.Sprintf("上游前提（概念：%s）：\n%s\n\n需要同步更新的下游段落（第 %d 段）：\n%s", concept, upstreamText, paraIdx+1, target.Raw)
		if reply, err := s.wikiLLM(ctx, sys, user, 400); err == nil && strings.TrimSpace(reply) != "" {
			rewritten = strings.TrimSpace(reply)
		}
	}
	if rewritten == "" {
		rewritten = deterministicSyncParagraph(target.Raw, upstreamText, concept)
	}
	return rewritten
}

func (s *Shell) finalizeSyncedParagraph(docID string, paraIdx int, target mdParagraph, concept, reason, rewritten, updatedDoc string) ComposerComment {
	loc := fmt.Sprintf(s.tr("第 %d 段 · 前提同步", "Para #%d · Premise Sync"), paraIdx+1)
	cmt := s.addComposerComment(ComposerComment{
		SourceKind:   "markdown",
		SourceTitle:  docID,
		Location:     loc,
		SelectedText: target.Text,
		Comment:      fmt.Sprintf("[前提同步] %s → 已更新为：%s", reason, truncateRunes(rewritten, 120, "…")),
		Anchor: artifact.Anchor{
			Type:  "text",
			Quote: target.Text,
			Data:  map[string]any{"location": loc, "paragraph": paraIdx + 1, "concept": concept},
		},
	})

	st := evidenceExt(s)
	st.mu.Lock()
	if curG := st.depGraphs[docID]; curG != nil {
		if l, ok := curG.Lights[paraIdx]; ok && l != nil {
			l.Resolved = true
			l.Status = DocLightNone
		}
		// Check if all lights in this doc are now resolved; if so, advance baseline to updatedDoc.
		remaining := 0
		for _, l := range curG.Lights {
			if l != nil && !l.Resolved && l.Status != DocLightNone {
				remaining++
			}
		}
		if remaining == 0 {
			st.docBaselines[docID] = updatedDoc
		}
	}
	st.mu.Unlock()
	st.depRev.Set(st.depRev.Peek() + 1)
	return cmt
}

// SyncDependentParagraph updates a flagged downstream paragraph to align with its
// upstream premise (via s.wikiLLM when configured, or deterministic alignment
// rewrite offline), stages a targeted ComposerComment, and resolves its light!
func (s *Shell) SyncDependentParagraph(ctx context.Context, docID string, paraIdx int, currentDocText string) (string, ComposerComment, error) {
	paras := splitMarkdownParagraphs(currentDocText)
	if paraIdx < 0 || paraIdx >= len(paras) {
		return currentDocText, ComposerComment{}, fmt.Errorf("paragraph index %d out of range", paraIdx)
	}
	target := paras[paraIdx]
	upstreamText, concept, reason := s.lookupDocLightContext(docID, paraIdx, paras)
	rewritten := s.computeDependentParagraphRewrite(ctx, target, upstreamText, concept, paraIdx)
	updatedDoc := replaceParagraphInMarkdown(currentDocText, target, rewritten)
	cmt := s.finalizeSyncedParagraph(docID, paraIdx, target, concept, reason, rewritten, updatedDoc)
	return updatedDoc, cmt, nil
}

// triggerSyncDependentParagraph reads the LIVE document and buffer version at
// click time, runs wikiLLM off the UI thread when live (s.wikiLLM != nil && s.panel != nil),
// and applies the rewrite on the UI thread ONLY if the live buffer version and
// target paragraph span still match so intervening user edits are never clobbered.
func (s *Shell) triggerSyncDependentParagraph(docID string, paraIdx int, getLiveDoc func() (string, uint64), onApplyDoc func(string)) {
	if getLiveDoc == nil || onApplyDoc == nil {
		return
	}
	st := evidenceExt(s)
	syncKey := fmt.Sprintf("%s:%d", docID, paraIdx)
	if st.isSyncingPara(syncKey) {
		return
	}

	liveDoc, startVer := getLiveDoc()
	paras := splitMarkdownParagraphs(liveDoc)
	if paraIdx < 0 || paraIdx >= len(paras) {
		return
	}
	target := paras[paraIdx]
	targetHash := lensTextHash(target.Raw)

	st.mu.Lock()
	useAsync := s != nil && s.wikiLLM != nil && (s.panel != nil || st.asyncSyncInHeadless)
	st.mu.Unlock()

	if !useAsync {
		updated, _, err := s.SyncDependentParagraph(context.Background(), docID, paraIdx, liveDoc)
		if err != nil {
			return
		}
		curDoc, curVer := getLiveDoc()
		if curVer != startVer || curDoc != liveDoc {
			return
		}
		onApplyDoc(updated)
		return
	}

	upstreamText, concept, reason := s.lookupDocLightContext(docID, paraIdx, paras)

	st.mu.Lock()
	st.syncingParas[syncKey] = true
	st.syncReqGen[syncKey]++
	myGen := st.syncReqGen[syncKey]
	st.mu.Unlock()
	st.depRev.Set(st.depRev.Peek() + 1)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		rewritten := s.computeDependentParagraphRewrite(ctx, target, upstreamText, concept, paraIdx)
		s.onMainNoInv(func() {
			st.mu.Lock()
			stillGen := st.syncReqGen[syncKey] == myGen
			if stillGen {
				delete(st.syncingParas, syncKey)
			}
			st.mu.Unlock()
			if !stillGen {
				st.depRev.Set(st.depRev.Peek() + 1)
				return
			}
			// Re-verify live buffer version and exact target paragraph before applying.
			curDoc, curVer := getLiveDoc()
			if curVer != startVer {
				s.consoleToast(s.tr("文档已变更，已取消过期的段落同步", "Document changed while syncing; skipped stale rewrite"))
				st.depRev.Set(st.depRev.Peek() + 1)
				return
			}
			curParas := splitMarkdownParagraphs(curDoc)
			if paraIdx < 0 || paraIdx >= len(curParas) {
				st.depRev.Set(st.depRev.Peek() + 1)
				return
			}
			curTarget := curParas[paraIdx]
			if curTarget.StartLine != target.StartLine ||
				curTarget.EndLine != target.EndLine ||
				lensTextHash(curTarget.Raw) != targetHash {
				s.consoleToast(s.tr("目标段落已变更，已取消过期的段落同步", "Target paragraph changed while syncing; skipped stale rewrite"))
				st.depRev.Set(st.depRev.Peek() + 1)
				return
			}
			updatedDoc := replaceParagraphInMarkdown(curDoc, curTarget, rewritten)
			s.finalizeSyncedParagraph(docID, paraIdx, curTarget, concept, reason, rewritten, updatedDoc)
			onApplyDoc(updatedDoc)
		})
	}()
}

func deterministicSyncParagraph(targetRaw, upstreamText, concept string) string {
	upLow := strings.ToLower(upstreamText)
	out := targetRaw
	for _, spec := range premiseConceptSpecs() {
		if spec.Name != concept {
			continue
		}
		posHits, negHits := 0, 0
		for _, t := range spec.PosPolarity {
			if strings.Contains(upLow, strings.ToLower(t)) {
				posHits++
			}
		}
		for _, t := range spec.NegPolarity {
			if strings.Contains(upLow, strings.ToLower(t)) {
				negHits++
			}
		}
		if posHits > negHits {
			for _, oldTok := range spec.NegPolarity {
				if strings.Contains(out, oldTok) {
					out = strings.ReplaceAll(out, oldTok, spec.PosLabel)
				}
			}
			if out == targetRaw {
				out = strings.TrimSpace(out) + fmt.Sprintf("（已按上游「%s」同步调整为：%s。）", concept, spec.PosLabel)
			}
			return out
		}
		if negHits > posHits {
			for _, oldTok := range spec.PosPolarity {
				if strings.Contains(out, oldTok) {
					out = strings.ReplaceAll(out, oldTok, spec.NegLabel)
				}
			}
			if out == targetRaw {
				out = strings.TrimSpace(out) + fmt.Sprintf("（已按上游「%s」同步调整为：%s。）", concept, spec.NegLabel)
			}
			return out
		}
	}
	return strings.TrimSpace(out) + fmt.Sprintf("（已同步对齐上游「%s」前提。）", concept)
}

// lineRangeByteSpan returns the exact [startByte, endByte) byte span covering
// 1-based inclusive lines startLine..endLine in doc (excluding the line-ending
// bytes after endLine).
func lineRangeByteSpan(doc string, startLine, endLine int) (startByte, endByte int, ok bool) {
	if startLine < 1 || endLine < startLine {
		return 0, 0, false
	}
	lineNo := 1
	lineStart := 0
	foundStart := false
	for i := 0; i <= len(doc); i++ {
		if i == len(doc) || doc[i] == '\n' {
			if lineNo == startLine {
				startByte = lineStart
				foundStart = true
			}
			if lineNo == endLine {
				endByte = i
				if endByte > startByte && doc[endByte-1] == '\r' {
					endByte--
				}
				return startByte, endByte, foundStart
			}
			lineNo++
			lineStart = i + 1
		}
	}
	return 0, 0, false
}

// replaceParagraphInMarkdown replaces the exact line range (StartLine..EndLine)
// of target in doc so duplicate paragraphs never edit the wrong occurrence.
func replaceParagraphInMarkdown(doc string, target mdParagraph, replacement string) string {
	useCRLF := strings.Contains(doc, "\r\n")
	rep := strings.ReplaceAll(replacement, "\r\n", "\n")
	if useCRLF {
		rep = strings.ReplaceAll(rep, "\n", "\r\n")
	}
	if startByte, endByte, ok := lineRangeByteSpan(doc, target.StartLine, target.EndLine); ok {
		return doc[:startByte] + rep + doc[endByte:]
	}
	// Fallback only when target carries no valid line range metadata.
	norm := strings.ReplaceAll(doc, "\r\n", "\n")
	if target.Raw != "" && strings.Contains(norm, target.Raw) {
		return strings.Replace(norm, target.Raw, strings.ReplaceAll(replacement, "\r\n", "\n"), 1)
	}
	return doc
}

func (s *Shell) renderDocDependencyBanner(docID, docText string, onApplyDoc func(string)) {
	s.renderDocDependencyBannerLive(docID, func() (string, uint64) { return docText, 0 }, onApplyDoc)
}

func (s *Shell) renderDocDependencyBannerLive(docID string, getLiveDoc func() (string, uint64), onApplyDoc func(string)) {
	st := evidenceExt(s)
	ui.Dynamic(func() {
		_ = st.depRev.Get()
		g, hasActive := s.activeDocDependencies(docID)
		if !hasActive || g == nil {
			return
		}
		var redLights, yellowLights []*DocParagraphLight
		for i := 0; i < len(g.Paragraphs); i++ {
			l := g.Lights[i]
			if l == nil || l.Resolved {
				continue
			}
			switch l.Status {
			case DocLightRed:
				redLights = append(redLights, l)
			case DocLightYellow:
				yellowLights = append(yellowLights, l)
			}
		}
		if len(redLights) == 0 && len(yellowLights) == 0 {
			return
		}
		bg, bd := theme.WaitBg, theme.WaitFg.Alpha(0.45)
		if len(redLights) > 0 {
			bg, bd = theme.ErrBg, theme.ErrFg.Alpha(0.45)
		}
		ui.Column().Key("doc-dep-banner-"+docID).Style(
			style.Width(style.Fill), style.Padding(8, 12), style.Gap(6), style.Radius(10),
			style.Background(bg), style.BorderWidth(1), style.BorderColor(bd), style.NoShrink(true),
		).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
				ui.Text(s.tr("🚦 文档前提依赖检查 (DocuDebug)", "🚦 Premise Dependency Check")).Style(
					style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink),
				)
				if len(redLights) > 0 {
					statusPill(fmt.Sprintf("🔴 %d 处约束冲突", len(redLights)), theme.ErrBg, theme.ErrFg)
				}
				if len(yellowLights) > 0 {
					statusPill(fmt.Sprintf("🟡 %d 段前提过期", len(yellowLights)), theme.WaitBg, theme.WaitFg)
				}
			})
			for _, l := range append(redLights, yellowLights...) {
				l := l
				dot := "🟡"
				fg := theme.WaitFg
				if l.Status == DocLightRed {
					dot = "🔴"
					fg = theme.ErrFg
				}
				syncKey := fmt.Sprintf("%s:%d", docID, l.ParaIdx)
				syncing := st.isSyncingPara(syncKey)
				ui.Row().Key(fmt.Sprintf("doc-dep-item-%s-%d", docID, l.ParaIdx)).Style(
					style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true),
				).Children(func() {
					ui.Text(fmt.Sprintf("%s 第 %d 段 · %s", dot, l.ParaIdx+1, l.Reason)).Style(
						style.FontSize(11.5), style.FontWeight(550), style.TextColor(fg), style.Grow(1), style.MinWidth(160),
					)
					if onApplyDoc != nil {
						btnLbl := s.tr("同步更新此段", "Sync Paragraph")
						if syncing {
							btnLbl = s.tr("同步中…", "Syncing…")
						}
						mini(fmt.Sprintf("doc-dep-sync-%d", l.ParaIdx), btnLbl).Disabled(syncing).OnClick(func() {
							s.triggerSyncDependentParagraph(docID, l.ParaIdx, getLiveDoc, onApplyDoc)
						})
					}
				})
			}
		})
	})
}

func (s *Shell) renderParagraphLightBadge(docID, docText string, l *DocParagraphLight, onApplyDoc func(string)) {
	s.renderParagraphLightBadgeLive(docID, func() (string, uint64) { return docText, 0 }, l, onApplyDoc)
}

func (s *Shell) renderParagraphLightBadgeLive(docID string, getLiveDoc func() (string, uint64), l *DocParagraphLight, onApplyDoc func(string)) {
	if l == nil || l.Resolved || l.Status == DocLightNone {
		return
	}
	st := evidenceExt(s)
	dot, bg, fg := "🟡", theme.WaitBg, theme.WaitFg
	if l.Status == DocLightRed {
		dot, bg, fg = "🔴", theme.ErrBg, theme.ErrFg
	}
	syncKey := fmt.Sprintf("%s:%d", docID, l.ParaIdx)
	syncing := st.isSyncingPara(syncKey)
	ui.Row().Key(fmt.Sprintf("doc-light-%s-%d", docID, l.ParaIdx)).Style(
		style.Width(style.Fill), style.Padding(5, 9), style.Gap(8), style.Radius(8),
		style.Align(style.Center), style.Wrap(true),
		style.Background(bg), style.BorderWidth(1), style.BorderColor(fg.Alpha(0.35)),
	).Children(func() {
		ui.Text(dot+" "+l.Reason).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(fg), style.Grow(1), style.MinWidth(120))
		if onApplyDoc != nil {
			btnLbl := s.tr("同步更新此段", "Sync Paragraph")
			if syncing {
				btnLbl = s.tr("同步中…", "Syncing…")
			}
			mini(fmt.Sprintf("doc-light-sync-%s-%d", docID, l.ParaIdx), btnLbl).Disabled(syncing).OnClick(func() {
				s.triggerSyncDependentParagraph(docID, l.ParaIdx, getLiveDoc, onApplyDoc)
			})
		}
	})
}

// ============================================================================
// FEATURE #13 — CONSENSUS EVIDENCE METER + CONFLICT AUTO-DOWNGRADE
// ============================================================================

// EvidenceItem represents one cited piece of evidence with stance and optional
// OriginGroup for deduplicating syndicated reprints.
type EvidenceItem struct {
	Title       string `json:"title"`
	Source      string `json:"source"`
	PublishedAt string `json:"published_at"`
	Quote       string `json:"quote"`
	Stance      string `json:"stance"`       // "support" | "oppose" | "neutral"
	OriginGroup string `json:"origin_group"` // non-empty identical values deduped as reprints
}

// ConsensusReport is the computed consensus meter breakdown and downgraded prose.
type ConsensusReport struct {
	Question              string         `json:"question"`
	DedupReprints         bool           `json:"dedup_reprints"`
	ConservativeDowngrade bool           `json:"conservative_downgrade"`
	TotalItems            int            `json:"total_items"`
	IndependentCount      int            `json:"independent_count"`
	SyndicatedSkipped     int            `json:"syndicated_skipped"`
	SupportCount          int            `json:"support_count"`
	OpposeCount           int            `json:"oppose_count"`
	NeutralCount          int            `json:"neutral_count"`
	SupportPct            int            `json:"support_pct"`
	OpposePct             int            `json:"oppose_pct"`
	NeutralPct            int            `json:"neutral_pct"`
	HasConflict           bool           `json:"has_conflict"`
	Downgraded            bool           `json:"downgraded"`
	SharedFact            string         `json:"shared_fact"`
	MainProse             string         `json:"main_prose"`
	ContestedDetails      string         `json:"contested_details"`
	SupportItems          []EvidenceItem `json:"support_items"`
	OpposeItems           []EvidenceItem `json:"oppose_items"`
	NeutralItems          []EvidenceItem `json:"neutral_items"`
}

// ConsensusBlockPayload is the JSON schema supported inside ```consensus blocks.
type ConsensusBlockPayload struct {
	Question              string         `json:"question"`
	SharedFact            string         `json:"shared_fact,omitempty"`
	Items                 []EvidenceItem `json:"items"`
	DedupReprints         *bool          `json:"dedup_reprints,omitempty"`
	ConservativeDowngrade *bool          `json:"conservative_downgrade,omitempty"`
}

// ParseConsensusBlock parses structured JSON from a ```consensus fenced block.
func ParseConsensusBlock(raw string) (ConsensusBlockPayload, bool) {
	var p ConsensusBlockPayload
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &p); err != nil {
		return ConsensusBlockPayload{}, false
	}
	if len(p.Items) == 0 && strings.TrimSpace(p.Question) == "" {
		return ConsensusBlockPayload{}, false
	}
	return p, true
}

// BuildConsensusReport aggregates independent evidence stances, deduplicating
// syndicated reprints sharing the same OriginGroup when dedupReprints is true,
// and downgrading MainProse to the highest uncontested shared fact level when
// support & oppose both exist and conservativeDowngrade is true.
func BuildConsensusReport(question string, items []EvidenceItem, dedupReprints bool, conservativeDowngrade bool) ConsensusReport {
	return buildConsensusReportWithFact(question, items, dedupReprints, conservativeDowngrade, "")
}

func buildConsensusReportWithFact(question string, items []EvidenceItem, dedupReprints bool, conservativeDowngrade bool, explicitSharedFact string) ConsensusReport {
	rep := ConsensusReport{
		Question:              strings.TrimSpace(question),
		DedupReprints:         dedupReprints,
		ConservativeDowngrade: conservativeDowngrade,
		TotalItems:            len(items),
	}
	seenGroups := make(map[string]bool)
	for _, it := range items {
		grp := strings.ToLower(strings.TrimSpace(it.OriginGroup))
		if dedupReprints && grp != "" {
			if seenGroups[grp] {
				rep.SyndicatedSkipped++
				continue
			}
			seenGroups[grp] = true
		}
		rep.IndependentCount++
		switch strings.ToLower(strings.TrimSpace(it.Stance)) {
		case "support", "pro", "yes":
			rep.SupportCount++
			rep.SupportItems = append(rep.SupportItems, it)
		case "oppose", "con", "no", "against":
			rep.OpposeCount++
			rep.OpposeItems = append(rep.OpposeItems, it)
		default:
			rep.NeutralCount++
			rep.NeutralItems = append(rep.NeutralItems, it)
		}
	}

	if rep.IndependentCount > 0 {
		denom := float64(rep.IndependentCount)
		rep.SupportPct = int(math.Round(float64(rep.SupportCount) * 100.0 / denom))
		rep.OpposePct = int(math.Round(float64(rep.OpposeCount) * 100.0 / denom))
		if rep.NeutralCount == 0 && rep.SupportCount+rep.OpposeCount > 0 {
			rep.OpposePct = 100 - rep.SupportPct
		} else {
			if rep.SupportPct+rep.OpposePct > 100 {
				rep.OpposePct = 100 - rep.SupportPct
			}
			rep.NeutralPct = max(0, 100-rep.SupportPct-rep.OpposePct)
		}
	}

	qLabel := rep.Question
	if qLabel == "" {
		qLabel = "该议题"
	}

	rep.HasConflict = rep.SupportCount > 0 && rep.OpposeCount > 0
	if rep.HasConflict {
		if strings.TrimSpace(explicitSharedFact) != "" {
			rep.SharedFact = strings.TrimSpace(explicitSharedFact)
		} else if rep.NeutralCount > 0 {
			rep.SharedFact = fmt.Sprintf(
				"共同事实（保守降级）：关于「%s」，%d 条独立来源存在实质分歧（支持 %d 条/%d%%、反对 %d 条/%d%%、中立 %d 条/%d%%），各方共同确认的仅限于该现象存在明确边界条件，尚无一致定论。",
				qLabel, rep.IndependentCount, rep.SupportCount, rep.SupportPct, rep.OpposeCount, rep.OpposePct, rep.NeutralCount, rep.NeutralPct,
			)
		} else {
			rep.SharedFact = fmt.Sprintf(
				"共同事实（保守降级）：关于「%s」，%d 条独立来源存在实质分歧（支持 %d%% vs 反对 %d%%），各方共同确认的仅限于该现象存在明确边界条件，尚无一致定论。",
				qLabel, rep.IndependentCount, rep.SupportPct, rep.OpposePct,
			)
		}
		var detailParts []string
		if len(rep.SupportItems) > 0 {
			s0 := rep.SupportItems[0]
			detailParts = append(detailParts, fmt.Sprintf("支持方代表（%s · %s）：「%s」", s0.Source, s0.PublishedAt, truncateRunes(s0.Quote, 72, "…")))
		}
		if len(rep.OpposeItems) > 0 {
			o0 := rep.OpposeItems[0]
			detailParts = append(detailParts, fmt.Sprintf("反对方代表（%s · %s）：「%s」", o0.Source, o0.PublishedAt, truncateRunes(o0.Quote, 72, "…")))
		}
		rep.ContestedDetails = strings.Join(detailParts, "\n")

		if conservativeDowngrade {
			rep.Downgraded = true
			rep.MainProse = rep.SharedFact
		} else {
			lean := "双方观点势均力敌"
			if rep.SupportCount > rep.OpposeCount {
				lean = fmt.Sprintf("多数独立来源倾向支持（%d%% 支持 / %d%% 反对）", rep.SupportPct, rep.OpposePct)
			} else if rep.OpposeCount > rep.SupportCount {
				lean = fmt.Sprintf("多数独立来源倾向反对（%d%% 反对 / %d%% 支持）", rep.OpposePct, rep.SupportPct)
			}
			rep.MainProse = fmt.Sprintf("关于「%s」，%s，但仍存在对立一手证据需并列审阅。", qLabel, lean)
		}
	} else if rep.IndependentCount > 0 && rep.SupportCount == rep.IndependentCount {
		rep.SharedFact = fmt.Sprintf("关于「%s」，全部 %d 条独立来源方向一致（支持 100%%），暂未发现对立证据。", qLabel, rep.IndependentCount)
		rep.MainProse = rep.SharedFact
	} else if rep.IndependentCount > 0 && rep.OpposeCount == rep.IndependentCount {
		rep.SharedFact = fmt.Sprintf("关于「%s」，全部 %d 条独立来源均持反对立场（反对 100%%）。", qLabel, rep.IndependentCount)
		rep.MainProse = rep.SharedFact
	} else if rep.SupportCount > 0 {
		rep.SharedFact = fmt.Sprintf(
			"关于「%s」，%d 条独立来源中支持 %d 条（%d%%）、反对 0 条（0%%）、中立 %d 条（%d%%），暂未发现明确反对证据，但尚未形成全部一致共识。",
			qLabel, rep.IndependentCount, rep.SupportCount, rep.SupportPct, rep.NeutralCount, rep.NeutralPct,
		)
		rep.MainProse = rep.SharedFact
	} else if rep.OpposeCount > 0 {
		rep.SharedFact = fmt.Sprintf(
			"关于「%s」，%d 条独立来源中反对 %d 条（%d%%）、支持 0 条（0%%）、中立 %d 条（%d%%），暂未发现明确支持证据，但尚未形成全部一致反对。",
			qLabel, rep.IndependentCount, rep.OpposeCount, rep.OpposePct, rep.NeutralCount, rep.NeutralPct,
		)
		rep.MainProse = rep.SharedFact
	} else if rep.IndependentCount > 0 {
		rep.SharedFact = fmt.Sprintf("关于「%s」，当前仅有中立背景材料（%d 条，中立 100%%），尚无明确支持或反对证据。", qLabel, rep.IndependentCount)
		rep.MainProse = rep.SharedFact
	} else {
		rep.SharedFact = fmt.Sprintf("关于「%s」，当前暂无独立来源证据。", qLabel)
		rep.MainProse = rep.SharedFact
	}

	return rep
}

func (s *Shell) consensusSignals(key string, initDedup, initDowngrade bool) *consensusCardSignals {
	st := evidenceExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if sig, ok := st.consensusToggles[key]; ok {
		return sig
	}
	sig := &consensusCardSignals{
		dedup:     ui.NewSignal(initDedup),
		downgrade: ui.NewSignal(initDowngrade),
	}
	st.consensusToggles[key] = sig
	return sig
}

// configureMarkdownConsensus registers a native ```consensus JSON block renderer
// on opts so any Chat, Workbench, Readex, or Artifact Markdown surface renders
// live interactive Consensus Evidence Meter cards.
func (s *Shell) configureMarkdownConsensus(opts *markdown.Options) {
	if opts == nil {
		return
	}
	if opts.Code == nil {
		opts.Code = map[string]func(*markdown.CodeBlockView){}
	}
	opts.Code["consensus"] = func(b *markdown.CodeBlockView) {
		ui.Dynamic(func() {
			raw := b.Code()
			if b.Open() {
				b.Body()
				return
			}
			payload, ok := ParseConsensusBlock(raw)
			if !ok {
				b.Body()
				return
			}
			initDedup := true
			if payload.DedupReprints != nil {
				initDedup = *payload.DedupReprints
			}
			initDowngrade := true
			if payload.ConservativeDowngrade != nil {
				initDowngrade = *payload.ConservativeDowngrade
			}
			cardKey := fmt.Sprintf("consensus-%d-%s", b.SourceLine(), lensTextHash(raw))
			s.renderConsensusMeterCardWithFact(cardKey, payload.Question, payload.Items, initDedup, initDowngrade, payload.SharedFact)
		})
	}
}

// renderConsensusMeterCard renders an interactive Consensus Evidence Meter card
// with horizontal split bar, reprint deduplication & conservative downgrade
// toggles, downgraded prose summary, and side-by-side opposing evidence columns.
func (s *Shell) renderConsensusMeterCard(key, question string, items []EvidenceItem, initDedup, initDowngrade bool) {
	s.renderConsensusMeterCardWithFact(key, question, items, initDedup, initDowngrade, "")
}

func (s *Shell) renderConsensusMeterCardWithFact(key, question string, items []EvidenceItem, initDedup, initDowngrade bool, explicitSharedFact string) {
	sigs := s.consensusSignals(key, initDedup, initDowngrade)
	lk := curLook()

	ui.Dynamic(func() {
		dedup := sigs.dedup.Get()
		downgrade := sigs.downgrade.Get()
		rep := buildConsensusReportWithFact(question, items, dedup, downgrade, explicitSharedFact)

		ui.Column().Key(key).Style(
			style.Width(style.Fill), style.Padding(12, 14), style.Gap(10), style.Radius(14),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
		).Children(func() {
			// Header
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Icon(lucide.Scale()).Style(style.FontSize(14), style.TextColor(theme.Ink2))
				ui.Text(rep.Question).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(140))
				statusPill(fmt.Sprintf(s.tr("独立来源 %d 条", "%d independent"), rep.IndependentCount), theme.SurfaceHigh, theme.Ink2)
				if rep.SyndicatedSkipped > 0 {
					statusPill(fmt.Sprintf(s.tr("已剔除 %d 条转载", "%d reprints skipped"), rep.SyndicatedSkipped), theme.WaitBg, theme.WaitFg)
				}
			})

			// Horizontal Consensus Split Bar (theme.OkFg vs theme.ErrFg)
			ui.Column().Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("支持 %d%% (%d)", "Support %d%% (%d)"), rep.SupportPct, rep.SupportCount)).Style(
						style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.OkFg),
					)
					ui.Spacer()
					if rep.NeutralCount > 0 {
						ui.Text(fmt.Sprintf(s.tr("中立 %d%% (%d)", "Neutral %d%% (%d)"), rep.NeutralPct, rep.NeutralCount)).Style(
							style.FontSize(11), style.TextColor(theme.Ink3),
						)
						ui.Spacer()
					}
					ui.Text(fmt.Sprintf(s.tr("反对 %d%% (%d)", "Oppose %d%% (%d)"), rep.OpposePct, rep.OpposeCount)).Style(
						style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.ErrFg),
					)
				})
				ui.Row().Key(key+"-bar").Style(
					style.Width(style.Fill), style.Height(10), style.Radius(999),
					style.Overflow(style.Clip), style.Background(theme.SurfaceHigh), style.Gap(1),
				).Children(func() {
					if rep.SupportPct > 0 {
						ui.Box().Style(style.Grow(float32(rep.SupportPct)), style.Height(style.Fill), style.Background(theme.OkFg))
					}
					if rep.NeutralPct > 0 {
						ui.Box().Style(style.Grow(float32(rep.NeutralPct)), style.Height(style.Fill), style.Background(theme.Ink3.Alpha(0.35)))
					}
					if rep.OpposePct > 0 {
						ui.Box().Style(style.Grow(float32(rep.OpposePct)), style.Height(style.Fill), style.Background(theme.ErrFg))
					}
				})
			})

			// Interactive toggles
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(14), style.Wrap(true)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					sw(key+"-dedup", s.tr("剔除重复转载源", "Deduplicate reprints"), dedup, func(v bool) {
						sigs.dedup.Set(v)
					})
					ui.Text(s.tr("剔除重复转载源", "Deduplicate reprints")).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
				})
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					sw(key+"-downgrade", s.tr("冲突时正文退回共同事实", "Downgrade prose to shared fact"), downgrade, func(v bool) {
						sigs.downgrade.Set(v)
					})
					ui.Text(s.tr("冲突时正文退回共同事实", "Downgrade prose to shared fact")).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
				})
			})

			// MainProse (with Downgrade badge when active)
			proseBg := theme.SurfaceLow
			proseBd := theme.Line
			if rep.Downgraded {
				proseBg = theme.WaitBg.Over(theme.SurfaceLowest)
				proseBd = theme.WaitFg.Alpha(0.4)
			}
			ui.Column().Style(
				style.Width(style.Fill), style.Padding(9, 11), style.Gap(5), style.Radius(10),
				style.Background(proseBg), style.BorderWidth(1), style.BorderColor(proseBd),
			).Children(func() {
				if rep.Downgraded {
					statusPill(s.tr("🛡️ 存在冲突 · 正文已退回共同事实", "🛡️ Conflict · Downgraded to Shared Fact"), theme.WaitBg, theme.WaitFg)
				}
				ui.Text(rep.MainProse).Selectable().Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink))
				if rep.ContestedDetails != "" {
					ui.Text(rep.ContestedDetails).Selectable().Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink2))
				}
			})

			// Side-by-side Support vs Oppose source columns
			ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Wrap(true), style.Align(style.Stretch)).Children(func() {
				renderCol := func(colKey, title string, accentFg, headerBg style.Color, list []EvidenceItem) {
					ui.Column().Key(colKey).Style(
						style.Grow(1), style.MinWidth(220), style.Basis(0), style.Gap(6),
						style.Padding(8, 10), style.Radius(10), style.Background(theme.SurfaceLow),
					).Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
							statusPill(fmt.Sprintf("%s (%d)", title, len(list)), headerBg, accentFg)
						})
						if len(list) == 0 {
							fine(s.tr("暂无此类独立来源", "No independent sources"))
							return
						}
						for idx, it := range list {
							ui.Column().Key(fmt.Sprintf("%s-%d", colKey, idx)).Style(
								style.Width(style.Fill), style.Padding(7, 9), style.Gap(3), style.Radius(8),
								style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
							).Children(func() {
								ui.Text(it.Title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
								meta := strings.TrimSpace(it.Source)
								if strings.TrimSpace(it.PublishedAt) != "" {
									if meta != "" {
										meta += " · "
									}
									meta += strings.TrimSpace(it.PublishedAt)
								}
								if meta != "" {
									fine(meta)
								}
								if strings.TrimSpace(it.Quote) != "" {
									ui.Text("“"+strings.TrimSpace(it.Quote)+"”").Selectable().Style(
										style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink2),
									)
								}
							})
						}
					})
				}
				renderCol(key+"-sup", s.tr("支持证据", "Supporting"), theme.OkFg, theme.OkBg, rep.SupportItems)
				renderCol(key+"-opp", s.tr("反对证据", "Opposing"), theme.ErrFg, theme.ErrBg, rep.OpposeItems)
			})
		})
	})
}
