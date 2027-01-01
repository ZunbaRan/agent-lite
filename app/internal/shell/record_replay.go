package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const skillCaptureRingMax = 20

// RecordedStep captures one semantic user/tool action without brittle pixel coordinates.
type RecordedStep struct {
	Seq            int       `json:"seq"`
	Timestamp      time.Time `json:"timestamp"`
	Kind           string    `json:"kind"` // "app_focus" | "control_input" | "control_click" | "tool_call" | "file_export"
	App            string    `json:"app,omitempty"`
	Window         string    `json:"window,omitempty"`
	ControlLabel   string    `json:"controlLabel,omitempty"`
	RawValue       string    `json:"rawValue,omitempty"`
	SemanticIntent string    `json:"semanticIntent,omitempty"`
	Sensitive      bool      `json:"sensitive,omitempty"`
}

// SkillParam describes one auto-extracted reusable parameter in a synthesized SKILL.md.
type SkillParam struct {
	Name        string `json:"name"`        // e.g. "month", "date", "output_path", "target"
	Placeholder string `json:"placeholder"` // e.g. "{{month}}"
	Example     string `json:"example"`
	Format      string `json:"format"`
	Description string `json:"description"`
}

// RecordedSkillStepTemplate holds one parameterized semantic step derived from a RecordedStep.
type RecordedSkillStepTemplate struct {
	Seq             int    `json:"seq"`
	Kind            string `json:"kind"`
	App             string `json:"app,omitempty"`
	Window          string `json:"window,omitempty"`
	ControlLabel    string `json:"controlLabel,omitempty"`
	TemplateValue   string `json:"templateValue,omitempty"`
	TemplateAction  string `json:"templateAction"`
	RequiresConfirm bool   `json:"requiresConfirm,omitempty"`
	GuardReason     string `json:"guardReason,omitempty"`
}

// RecordedSkillDraft is the editable skill draft synthesized from recorded or post-hoc captured steps.
type RecordedSkillDraft struct {
	ID            string                      `json:"id"`
	Name          string                      `json:"name"`
	Description   string                      `json:"description"`
	Params        []SkillParam                `json:"params"`
	Steps         []RecordedSkillStepTemplate `json:"steps"`
	Markdown      string                      `json:"markdown"`
	RedactedCount int                         `json:"redactedCount"`
}

// ReplayPlanStep is one concrete, substituted step previewed during Dry-Run replay.
type ReplayPlanStep struct {
	Seq              int    `json:"seq"`
	Kind             string `json:"kind"`
	App              string `json:"app,omitempty"`
	ControlLabel     string `json:"controlLabel,omitempty"`
	SubstitutedValue string `json:"substitutedValue,omitempty"`
	RenderedAction   string `json:"renderedAction"`
	RequiresConfirm  bool   `json:"requiresConfirm"`
	GuardWarning     string `json:"guardWarning,omitempty"`
}

// ReplayPlan is the dry-run preview produced by DryRunReplaySkill before saving or executing.
type ReplayPlan struct {
	SkillID       string            `json:"skillId"`
	Variables     map[string]string `json:"variables"`
	MissingParams []string          `json:"missingParams,omitempty"`
	Warnings      []string          `json:"warnings,omitempty"`
	Steps         []ReplayPlanStep  `json:"steps"`
	Ready         bool              `json:"ready"`
}

// SkillRecorder manages explicit skill recording sessions and the rolling 20-step capture ring.
type SkillRecorder struct {
	mu            sync.Mutex
	recording     bool
	sessionTitle  string
	nextSeq       int
	ring          []RecordedStep
	activeSteps   []RecordedStep
	redactedCount int
}

// NewSkillRecorder returns an initialized semantic action recorder.
func NewSkillRecorder() *SkillRecorder {
	return &SkillRecorder{}
}

var (
	reOpaqueAXRef = regexp.MustCompile(`^(?:[a-zA-Z]{0,3}[-_#]?\d+|ax[-_][a-z0-9_-]*\d+|ref[-_][a-z0-9_-]+|[0-9a-f]{8,}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)
	rePinWord     = regexp.MustCompile(`\b(?:pin|otp|totp|2fa|mfa|cvv|ssn)\b`)
)

// IsSensitiveStep detects explicitly flagged sensitive steps or credential/password inputs
// that must never be stored in the rolling ring or persisted into SKILL.md.
func IsSensitiveStep(step RecordedStep) bool {
	if step.Sensitive {
		return true
	}
	hay := strings.ToLower(step.ControlLabel + " " + step.SemanticIntent + " " + step.Window)
	for _, kw := range []string{
		"password", "passwd", "passcode", "securetextfield", "axsecuretextfield",
		"secret", "api_key", "api key", "apikey", "credential",
		"token", "pin码", "pin code", "密码", "口令", "验证码", "私钥", "密钥", "银行卡",
	} {
		if strings.Contains(hay, kw) {
			return true
		}
	}
	if rePinWord.MatchString(hay) {
		return true
	}
	valLower := strings.ToLower(strings.TrimSpace(step.RawValue))
	if strings.HasPrefix(valLower, "sk-") || strings.HasPrefix(valLower, "ghp_") || strings.HasPrefix(valLower, "bearer ") {
		return true
	}
	return false
}

func isSensitiveDesktopControl(role, label, window, ref string) bool {
	hay := strings.ToLower(strings.TrimSpace(role + " " + label + " " + window + " " + ref))
	if hay == "" {
		return false
	}
	for _, kw := range []string{
		"axsecuretextfield", "securetextfield", "secure",
		"password", "passwd", "passcode", "secret", "api_key", "api key", "apikey",
		"token", "credential", "pin码", "pin code", "密码", "口令", "验证码", "私钥", "密钥", "银行卡",
	} {
		if strings.Contains(hay, kw) {
			return true
		}
	}
	return rePinWord.MatchString(hay)
}

func isOpaqueAXRef(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return true
	}
	return reOpaqueAXRef.MatchString(t)
}

// isConfirmedSafeDesktopInput returns true ONLY when a desktop text-entry
// target is positively identified as a safe non-sensitive control (such as a
// search/filter box, document editor body, title, or date/month filter) and
// is neither an opaque AX ref (like "e14") nor a secure/unknown input control.
func isConfirmedSafeDesktopInput(role, explicitLabel, ref string) bool {
	if isSensitiveDesktopControl(role, explicitLabel, "", ref) {
		return false
	}
	roleLow := strings.ToLower(strings.TrimSpace(role))
	if roleLow == "axsearchfield" || roleLow == "searchfield" {
		return true
	}
	candidate := strings.TrimSpace(explicitLabel)
	if candidate == "" {
		candidate = strings.TrimSpace(ref)
	}
	if candidate == "" || isOpaqueAXRef(candidate) {
		return false
	}
	low := strings.ToLower(candidate)
	for _, safeKW := range []string{
		"search", "filter", "query", "find",
		"editor", "body", "note", "notes", "document", "markdown", "draft", "memo",
		"title", "subject", "headline", "heading", "comment", "caption", "summary",
		"month", "date", "year", "period", "range",
		"team", "project", "department", "filename", "file name", "folder", "path", "url", "address",
		"搜索", "筛选", "过滤", "查询", "查找",
		"正文", "笔记", "文档", "草稿", "备忘", "标题", "主题", "批注", "备注", "摘要",
		"月份", "日期", "周期", "团队", "项目", "部门", "文件名", "路径",
	} {
		if strings.Contains(low, safeKW) {
			return true
		}
	}
	return false
}

// RecordObservedStep appends a non-sensitive step to the rolling capture ring (max 20)
// and, if an explicit recording is active, also to the active recording session.
// Sensitive steps are silently dropped and never stored.
func (r *SkillRecorder) RecordObservedStep(step RecordedStep) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if IsSensitiveStep(step) {
		r.redactedCount++
		return false
	}
	r.nextSeq++
	if step.Seq <= 0 {
		step.Seq = r.nextSeq
	}
	if step.Timestamp.IsZero() {
		step.Timestamp = time.Now().UTC()
	}
	step.Sensitive = false
	r.ring = append(r.ring, step)
	if len(r.ring) > skillCaptureRingMax {
		r.ring = append([]RecordedStep(nil), r.ring[len(r.ring)-skillCaptureRingMax:]...)
	}
	if r.recording {
		r.activeSteps = append(r.activeSteps, step)
	}
	return true
}

// StartSkillRecording begins an explicit recording session.
func (r *SkillRecorder) StartSkillRecording(title string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recording = true
	r.sessionTitle = strings.TrimSpace(title)
	r.activeSteps = nil
}

// StopSkillRecording ends the active recording session and returns the sanitized steps.
func (r *SkillRecorder) StopSkillRecording() []RecordedStep {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recording = false
	out := make([]RecordedStep, len(r.activeSteps))
	copy(out, r.activeSteps)
	return out
}

// IsRecording reports whether an explicit skill recording session is currently active.
func (r *SkillRecorder) IsRecording() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recording
}

// CaptureRecentSteps extracts up to the last n non-sensitive actions from the rolling capture ring
// (Ableton-style post-hoc capture when the user forgot to click Record beforehand).
func (r *SkillRecorder) CaptureRecentSteps(n int) []RecordedStep {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ring) == 0 {
		return nil
	}
	if n <= 0 || n > len(r.ring) {
		n = len(r.ring)
	}
	start := len(r.ring) - n
	out := make([]RecordedStep, n)
	copy(out, r.ring[start:])
	return out
}

// RingLen returns the number of sanitized steps currently buffered in the rolling capture ring.
func (r *SkillRecorder) RingLen() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ring)
}

// RedactedCount returns how many sensitive steps have been excluded so far.
func (r *SkillRecorder) RedactedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.redactedCount
}

var (
	reISODate     = regexp.MustCompile(`\b(20\d{2}-\d{2}-\d{2})\b`)
	reYearMonth   = regexp.MustCompile(`\b(20\d{2}-\d{2})\b`)
	reOutputPath  = regexp.MustCompile(`(?:~\/|\/(?:Users|home|tmp|var|opt|mnt)\/|[A-Za-z]:\\|\.?\/?(?:exports|reports|output|Desktop|Documents)\/)[^\s"'<>|]+`)
	reExtFileName = regexp.MustCompile(`\b[A-Za-z0-9_\-\x{4e00}-\x{9fa5}]+\.(?:xlsx|csv|pdf|docx|md|json|png)\b`)
)

func isEntityControl(step RecordedStep) bool {
	hay := strings.ToLower(step.ControlLabel + " " + step.SemanticIntent)
	for _, kw := range []string{"team", "project", "target", "client", "recipient", "department", "entity", "search", "query", "团队", "项目", "客户", "对象", "部门", "收件人", "联系人", "名称"} {
		if strings.Contains(hay, kw) {
			return true
		}
	}
	return false
}

func stepRequiresSafetyConfirm(step RecordedStep) (bool, string) {
	if step.Kind == "file_export" {
		return true, "导出或覆写文件前需展示目标参数和保存位置并等待本机用户确认；若文件已存在则先核查，不重复写入"
	}
	hay := strings.ToLower(step.ControlLabel + " " + step.SemanticIntent + " " + step.RawValue)
	for _, kw := range []string{"export", "overwrite", "delete", "remove", "send", "publish", "submit", "pay", "transfer", "导出", "覆盖", "覆写", "删除", "发送", "发布", "提交", "转账"} {
		if strings.Contains(hay, kw) {
			return true, "涉及外部发送、导出或覆盖写入，执行前必须先展示目标参数并等待本机用户确认"
		}
	}
	return false, ""
}

// SynthesizeRecordedSkill analyzes sanitized recorded steps, extracts variable literals into
// reusable placeholders (`{{date}}`, `{{month}}`, `{{output_path}}`, `{{target}}`), and emits
// an editable SKILL.md draft adhering to Agent Lite's semantic skill contract.
func SynthesizeRecordedSkill(name, description string, steps []RecordedStep) RecordedSkillDraft {
	paramOrder := []string{}
	paramsByName := map[string]SkillParam{}
	registerParam := func(pName, example, format, desc string) {
		if _, exists := paramsByName[pName]; exists {
			return
		}
		paramOrder = append(paramOrder, pName)
		paramsByName[pName] = SkillParam{
			Name:        pName,
			Placeholder: "{{" + pName + "}}",
			Example:     example,
			Format:      format,
			Description: desc,
		}
	}

	parameterizeString := func(raw string, allowEntity bool) string {
		s := strings.TrimSpace(raw)
		if s == "" {
			return ""
		}
		// 1. File paths first (so dates embedded inside paths don't split the path)
		if loc := reOutputPath.FindString(s); loc != "" {
			registerParam("output_path", loc, "文件路径", fmt.Sprintf("保存位置 {{output_path}}（示例：%s）", loc))
			s = strings.ReplaceAll(s, loc, "{{output_path}}")
		} else if loc := reExtFileName.FindString(s); loc != "" && strings.Contains(s, ".") {
			registerParam("output_path", loc, "文件名或路径", fmt.Sprintf("输出文件 {{output_path}}（示例：%s）", loc))
			s = strings.ReplaceAll(s, loc, "{{output_path}}")
		}
		// 2. Full ISO date YYYY-MM-DD before YYYY-MM
		if m := reISODate.FindStringSubmatch(s); len(m) > 1 {
			registerParam("date", m[1], "YYYY-MM-DD", fmt.Sprintf("日期 {{date}}，格式 YYYY-MM-DD（示例：%s）", m[1]))
			s = strings.ReplaceAll(s, m[1], "{{date}}")
		}
		// 3. Year-Month YYYY-MM
		if m := reYearMonth.FindStringSubmatch(s); len(m) > 1 {
			registerParam("month", m[1], "YYYY-MM", fmt.Sprintf("月份 {{month}}，格式 YYYY-MM（示例：%s）", m[1]))
			s = strings.ReplaceAll(s, m[1], "{{month}}")
		}
		// 4. Entity / team / project name when control suggests a variable subject and still concrete
		if allowEntity && !strings.Contains(s, "{{") && len([]rune(s)) >= 2 && len([]rune(s)) <= 48 {
			registerParam("target", s, "名称/主体", fmt.Sprintf("目标对象 {{target}}（示例：%s）", s))
			return "{{target}}"
		}
		return s
	}

	var cleanSteps []RecordedStep
	redacted := 0
	for _, st := range steps {
		if IsSensitiveStep(st) {
			redacted++
			continue
		}
		cleanSteps = append(cleanSteps, st)
	}

	templates := make([]RecordedSkillStepTemplate, 0, len(cleanSteps))
	hasFileExport := false
	primaryApp := ""
	primaryWindow := ""

	for i, st := range cleanSteps {
		if primaryApp == "" && strings.TrimSpace(st.App) != "" {
			primaryApp = strings.TrimSpace(st.App)
		}
		if primaryWindow == "" && strings.TrimSpace(st.Window) != "" {
			primaryWindow = strings.TrimSpace(st.Window)
		}
		allowEntity := st.Kind == "control_input" && isEntityControl(st)
		tplVal := parameterizeString(st.RawValue, allowEntity)
		reqConfirm, guardReason := stepRequiresSafetyConfirm(st)
		if st.Kind == "file_export" {
			hasFileExport = true
		}

		action := renderSemanticStepTemplate(st, tplVal, reqConfirm)
		templates = append(templates, RecordedSkillStepTemplate{
			Seq:             i + 1,
			Kind:            st.Kind,
			App:             strings.TrimSpace(st.App),
			Window:          strings.TrimSpace(st.Window),
			ControlLabel:    strings.TrimSpace(st.ControlLabel),
			TemplateValue:   tplVal,
			TemplateAction:  action,
			RequiresConfirm: reqConfirm,
			GuardReason:     guardReason,
		})
	}

	skillID := sysmgr.NormalizeSkillID(name)
	if skillID == "" {
		skillID = "recorded-workflow"
	}
	desc := strings.TrimSpace(description)
	if desc == "" {
		if primaryWindow != "" {
			desc = fmt.Sprintf("按参数在「%s」中复现录制的操作流并核对结果。", primaryWindow)
		} else if primaryApp != "" {
			desc = fmt.Sprintf("按参数在 %s 中复现录制的工作流并核对结果。", primaryApp)
		} else {
			desc = "按用户指定参数复现录制的操作流程并核对结果。"
		}
	}

	params := make([]SkillParam, 0, len(paramOrder))
	for _, k := range paramOrder {
		params = append(params, paramsByName[k])
	}

	var md strings.Builder
	md.WriteString("---\n")
	md.WriteString("name: " + skillID + "\n")
	md.WriteString("description: " + desc + "\n")
	md.WriteString("---\n\n")

	md.WriteString("## 所需输入\n")
	if len(params) == 0 {
		md.WriteString("- 本流程暂无额外必填参数；执行前先确认目标窗口可用。\n")
	} else {
		for _, p := range params {
			md.WriteString("- " + p.Description + "。缺少时先询问。\n")
		}
	}
	if primaryWindow != "" || primaryApp != "" {
		targetLabel := strings.TrimSpace(primaryWindow)
		if targetLabel == "" {
			targetLabel = primaryApp
		}
		md.WriteString(fmt.Sprintf("- 用户确认的「%s」窗口与运行上下文。\n", targetLabel))
	}

	md.WriteString("\n## 操作\n")
	if len(templates) == 0 {
		md.WriteString("1. 识别目标窗口与控件。目标不唯一或不可用时暂停并询问用户。\n")
	} else {
		for _, tpl := range templates {
			md.WriteString(fmt.Sprintf("%d. %s\n", tpl.Seq, tpl.TemplateAction))
		}
		if hasFileExport {
			md.WriteString(fmt.Sprintf("%d. 若目标文件已存在或导出结果未知，先请用户核查，不重复写入。\n", len(templates)+1))
		}
	}

	md.WriteString("\n## 验收\n")
	if hasFileExport {
		md.WriteString("核对导出文件存在、关键参数一致以及非空数据结果。缺少证据时报告未核验。\n")
	} else {
		md.WriteString("回读界面关键状态与输出结果，确认与输入参数一致。缺少证据时报告未核验。\n")
	}

	return RecordedSkillDraft{
		ID:            skillID,
		Name:          skillID,
		Description:   desc,
		Params:        params,
		Steps:         templates,
		Markdown:      md.String(),
		RedactedCount: redacted,
	}
}

func renderSemanticStepTemplate(st RecordedStep, tplVal string, reqConfirm bool) string {
	targetWin := strings.TrimSpace(st.Window)
	if targetWin == "" {
		targetWin = strings.TrimSpace(st.App)
	}
	ctrl := strings.TrimSpace(st.ControlLabel)
	intent := strings.TrimSpace(st.SemanticIntent)

	switch st.Kind {
	case "app_focus":
		if targetWin != "" {
			return fmt.Sprintf("识别并定位「%s」窗口。目标不唯一或不可用时暂停。", targetWin)
		}
		return "识别并定位目标应用窗口。目标不唯一或不可用时暂停。"

	case "control_input":
		if ctrl != "" && tplVal != "" {
			return fmt.Sprintf("将「%s」设为 %s，回读筛选或输入结果。", ctrl, tplVal)
		}
		if intent != "" && tplVal != "" {
			return fmt.Sprintf("%s（值：%s），并回读确认。", intent, tplVal)
		}
		if ctrl != "" {
			return fmt.Sprintf("在「%s」中输入参数并回读确认。", ctrl)
		}
		return "填写目标控件参数并回读结果。"

	case "file_export":
		dest := tplVal
		if dest == "" {
			dest = "用户指定的保存位置"
		}
		label := ctrl
		if label == "" {
			label = "导出"
		}
		return fmt.Sprintf("显示导出参数与目标位置（%s），等待本机用户确认后再点击「%s」。", dest, label)

	case "control_click":
		label := ctrl
		if label == "" {
			label = intent
		}
		if label == "" {
			label = "目标按钮"
		}
		if reqConfirm {
			return fmt.Sprintf("向本机用户展示将要执行的操作并等待确认，再点击「%s」。", label)
		}
		return fmt.Sprintf("点击「%s」并确认界面状态更新。", label)

	case "tool_call":
		toolName := ctrl
		if toolName == "" {
			toolName = intent
		}
		if tplVal != "" {
			if reqConfirm {
				return fmt.Sprintf("展示调用参数（%s）并等待用户确认，再执行 %s。", tplVal, toolName)
			}
			return fmt.Sprintf("调用 %s（参数：%s）并校验返回结果。", toolName, tplVal)
		}
		if reqConfirm {
			return fmt.Sprintf("等待本机用户确认后再执行 %s。", toolName)
		}
		return fmt.Sprintf("执行 %s 并校验返回结果。", toolName)

	default:
		if intent != "" {
			if tplVal != "" {
				return fmt.Sprintf("%s（%s）。", intent, tplVal)
			}
			return intent + "。"
		}
		return "执行语义操作并校验结果。"
	}
}

// DryRunReplaySkill substitutes a brand-new set of variable values into a RecordedSkillDraft
// so the user can inspect every concrete action and safety confirmation gate before executing or saving.
func DryRunReplaySkill(draft RecordedSkillDraft, vars map[string]string) ReplayPlan {
	plan := ReplayPlan{
		SkillID:   draft.ID,
		Variables: map[string]string{},
		Steps:     make([]ReplayPlanStep, 0, len(draft.Steps)),
	}

	missingSet := map[string]bool{}
	for _, p := range draft.Params {
		val := strings.TrimSpace(vars[p.Name])
		if val == "" {
			missingSet[p.Name] = true
			plan.MissingParams = append(plan.MissingParams, p.Name)
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("缺少必填参数 %s（%s）", p.Placeholder, p.Format))
		} else {
			plan.Variables[p.Name] = val
		}
	}
	for k, v := range vars {
		if _, exists := plan.Variables[k]; !exists && strings.TrimSpace(v) != "" {
			plan.Variables[k] = strings.TrimSpace(v)
		}
	}

	substitute := func(s string) string {
		out := s
		for k, v := range plan.Variables {
			out = strings.ReplaceAll(out, "{{"+k+"}}", v)
		}
		return out
	}

	for _, st := range draft.Steps {
		rendered := substitute(st.TemplateAction)
		subVal := substitute(st.TemplateValue)
		warn := ""
		if st.RequiresConfirm {
			warn = st.GuardReason
			if warn == "" {
				warn = "此步骤涉及导出/覆写或外发，回放前需本机用户确认"
			}
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("步骤 %d 安全确认：%s", st.Seq, warn))
		}
		plan.Steps = append(plan.Steps, ReplayPlanStep{
			Seq:              st.Seq,
			Kind:             st.Kind,
			App:              st.App,
			ControlLabel:     st.ControlLabel,
			SubstitutedValue: subVal,
			RenderedAction:   rendered,
			RequiresConfirm:  st.RequiresConfirm,
			GuardWarning:     warn,
		})
	}

	plan.Ready = len(plan.MissingParams) == 0 && len(plan.Steps) > 0
	return plan
}

// SaveRecordedSkillDraft persists the synthesized SKILL.md into the Shell's SkillStore.
func SaveRecordedSkillDraft(s *Shell, draft RecordedSkillDraft) (sysmgr.Skill, error) {
	if s == nil || s.skStore == nil {
		return sysmgr.Skill{}, errors.New("skill store unavailable")
	}
	id := sysmgr.NormalizeSkillID(draft.ID)
	if id == "" {
		id = sysmgr.NormalizeSkillID(draft.Name)
	}
	if id == "" {
		return sysmgr.Skill{}, errors.New("skill ID is required")
	}
	if strings.TrimSpace(draft.Markdown) == "" {
		return sysmgr.Skill{}, errors.New("SKILL.md content is empty")
	}
	return s.skStore.Save(id, draft.Markdown)
}

// ==================== PER-SHELL RECORD & REPLAY STATE + MODAL UI ====================

type recordReplayUIState struct {
	mu         sync.Mutex
	recorder   *SkillRecorder // main/default session recorder (alias of recorders[mainSessionID] for backward compat)
	recorders  map[string]*SkillRecorder
	modalOpen  bool
	draft      RecordedSkillDraft
	hasDraft   bool
	draftID    string
	draftDesc  string
	draftMD    string
	dryRunVars map[string]*string
	lastPlan   *ReplayPlan
	statusMsg  string
	errMsg     string
}

var (
	rrExtMu  sync.Mutex
	rrExtMap = map[*Shell]*recordReplayUIState{}
)

func recordReplayExt(s *Shell) *recordReplayUIState {
	rrExtMu.Lock()
	defer rrExtMu.Unlock()
	st, ok := rrExtMap[s]
	if !ok {
		mainRec := NewSkillRecorder()
		st = &recordReplayUIState{
			recorder:   mainRec,
			recorders:  map[string]*SkillRecorder{mainSessionID: mainRec},
			dryRunVars: map[string]*string{},
		}
		rrExtMap[s] = st
	}
	return st
}

func (st *recordReplayUIState) recorderForSession(sessionID string) *SkillRecorder {
	sid := normalizeSessID(sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.recorders == nil {
		st.recorders = map[string]*SkillRecorder{}
	}
	if st.recorder != nil && st.recorders[mainSessionID] == nil {
		st.recorders[mainSessionID] = st.recorder
	}
	if rec, ok := st.recorders[sid]; ok && rec != nil {
		return rec
	}
	rec := NewSkillRecorder()
	st.recorders[sid] = rec
	if sid == mainSessionID && st.recorder == nil {
		st.recorder = rec
	}
	return rec
}

func (s *Shell) skillRecorderForSession(sessionID string) *SkillRecorder {
	if s == nil {
		return nil
	}
	return recordReplayExt(s).recorderForSession(sessionID)
}

// RecordSkillStep feeds an observed semantic desktop/tool step into the active
// session's rolling capture ring and explicit recording session (automatically
// skipping sensitive steps and private bot sessions).
func (s *Shell) RecordSkillStep(step RecordedStep) bool {
	if s == nil {
		return false
	}
	return s.RecordSkillStepForSession(s.activeSessID(), step)
}

// RecordSkillStepForSession feeds an observed semantic step into the specific
// sessionID's rolling capture ring and active recording session. Private Bot
// sessions are always excluded.
func (s *Shell) RecordSkillStepForSession(sessionID string, step RecordedStep) bool {
	if s == nil || s.IsPrivateBotSession(sessionID) {
		return false
	}
	return recordReplayExt(s).recorderForSession(sessionID).RecordObservedStep(step)
}

func isIgnoredSkillRecorderTool(base string) bool {
	switch base {
	case "", "show_chips", "show_card", "open_fragment", "update_fragment", "close_fragment",
		"report_early_samples", "request_takeover", "bg_task_read", "skill_read", "memory", "catalog_list":
		return true
	default:
		return false
	}
}

func firstNonEmptyMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

// observeToolEndForSkillRecorder automatically feeds completed non-sensitive tool calls
// from live chat/workbench turns into the owning session's rolling 20-step skill capture
// ring and active recording session, excluding private bot sessions and redacting/dropping
// credentials or unconfirmed desktop text inputs.
func (s *Shell) observeToolEndForSkillRecorder(sessionID, toolName, argsJSON, result string, isErr bool) {
	if s == nil || isErr {
		return
	}
	sid := normalizeSessID(sessionID)
	if s.IsPrivateBotSession(sid) {
		return
	}
	base := normalizedToolName(toolName)
	if isIgnoredSkillRecorderTool(base) {
		return
	}
	var args map[string]any
	if strings.TrimSpace(argsJSON) != "" {
		_ = json.Unmarshal([]byte(argsJSON), &args)
	}
	rec := recordReplayExt(s).recorderForSession(sid)
	// Never capture steps whose arguments contain API keys, bearer tokens, private keys, or passwords.
	if strings.TrimSpace(argsJSON) != "" && len(ScanOutboundSecrets(argsJSON, nil)) > 0 {
		rec.mu.Lock()
		rec.redactedCount++
		rec.mu.Unlock()
		return
	}

	step := RecordedStep{
		Kind:         "tool_call",
		ControlLabel: base,
		Timestamp:    time.Now().UTC(),
	}

	switch base {
	case "desktop_act":
		action := strings.ToLower(firstNonEmptyMapString(args, "action"))
		if action == "desktop_guide" {
			return
		}
		step.App = firstNonEmptyMapString(args, "app")
		step.Window = firstNonEmptyMapString(args, "window", "window_title")
		role := firstNonEmptyMapString(args, "role", "ax_role")
		explicitLabel := firstNonEmptyMapString(args, "label", "title", "control_label", "description")
		ref := firstNonEmptyMapString(args, "ref")
		// Always inspect explicit label/title/description BEFORE falling back to opaque ref.
		controlLabel := explicitLabel
		if controlLabel == "" {
			controlLabel = ref
		}
		if controlLabel == "" {
			controlLabel = action
		}
		step.ControlLabel = controlLabel
		rawVal := firstNonEmptyMapString(args, "text", "value", "keys")

		if isSensitiveDesktopControl(role, explicitLabel, step.Window, ref) {
			step.Sensitive = true
			_ = s.RecordSkillStepForSession(sid, step)
			return
		}

		switch action {
		case "type_text", "ax_set_value":
			step.Kind = "control_input"
			if isConfirmedSafeDesktopInput(role, explicitLabel, ref) {
				step.RawValue = rawVal
				step.SemanticIntent = fmt.Sprintf("在 %s 的「%s」输入内容", step.App, step.ControlLabel)
			} else {
				// Never retain plaintext values typed into opaque AX refs (e.g. "e14")
				// or unconfirmed/unknown desktop controls.
				step.RawValue = ""
				step.SemanticIntent = fmt.Sprintf("在 %s 的「%s」输入参数", step.App, step.ControlLabel)
				if rawVal != "" {
					rec.mu.Lock()
					rec.redactedCount++
					rec.mu.Unlock()
				}
			}
		default:
			step.Kind = "control_click"
			step.RawValue = rawVal
			step.SemanticIntent = fmt.Sprintf("在 %s 执行 %s（%s）", step.App, action, step.ControlLabel)
		}
	case "desktop_inspect":
		step.Kind = "app_focus"
		step.App = firstNonEmptyMapString(args, "app")
		step.ControlLabel = "inspect"
		step.SemanticIntent = fmt.Sprintf("检查桌面应用 %s 窗口状态", step.App)
	case "write", "edit", "artifact_manage", "artifact_studio", "strict_office", "send_file", "send_media":
		step.Kind = "file_export"
		pathOrTitle := firstNonEmptyMapString(args, "path", "file_path", "output_path", "title", "name", "root")
		step.RawValue = pathOrTitle
		if pathOrTitle != "" {
			step.SemanticIntent = fmt.Sprintf("通过 %s 生成或写入 %s", base, pathOrTitle)
		} else {
			step.SemanticIntent = fmt.Sprintf("通过 %s 导出产物", base)
		}
	case "bash":
		cmd := firstNonEmptyMapString(args, "command", "cmd")
		if len([]rune(cmd)) > 160 {
			cmd = string([]rune(cmd)[:160]) + "…"
		}
		step.RawValue = cmd
		step.SemanticIntent = fmt.Sprintf("执行终端命令：%s", cmd)
	case "web_search":
		q := firstNonEmptyMapString(args, "query", "url")
		step.RawValue = q
		step.SemanticIntent = fmt.Sprintf("检索或抓取网页：%s", q)
	default:
		val := firstNonEmptyMapString(args, "path", "file_path", "query", "url", "target", "title", "to", "recipient", "command", "text")
		if len([]rune(val)) > 140 {
			val = string([]rune(val)[:140]) + "…"
		}
		step.RawValue = val
		if val != "" {
			step.SemanticIntent = fmt.Sprintf("调用 %s（%s）", base, val)
		} else {
			step.SemanticIntent = fmt.Sprintf("调用工具 %s", base)
		}
	}
	if len(ScanOutboundSecrets(step.RawValue+" "+step.SemanticIntent, nil)) > 0 {
		step.Sensitive = true
	}
	_ = s.RecordSkillStepForSession(sid, step)
}

// StartSkillRecording starts an explicit skill recording session on the active session.
func (s *Shell) StartSkillRecording(title string) {
	if s == nil {
		return
	}
	s.StartSkillRecordingForSession(s.activeSessID(), title)
}

// StartSkillRecordingForSession starts an explicit skill recording session for sessionID.
func (s *Shell) StartSkillRecordingForSession(sessionID, title string) {
	if s == nil || s.IsPrivateBotSession(sessionID) {
		return
	}
	st := recordReplayExt(s)
	st.recorderForSession(sessionID).StartSkillRecording(title)
	st.statusMsg = s.tr("正在录制语义操作流（密码与敏感输入会自动忽略）…", "Recording semantic actions (passwords & secrets auto-excluded)…")
	st.errMsg = ""
	s.invalidate()
}

// StopSkillRecording stops the active session's recording and synthesizes an editable SKILL.md draft.
func (s *Shell) StopSkillRecording(skillName, description string) RecordedSkillDraft {
	if s == nil {
		return RecordedSkillDraft{}
	}
	return s.StopSkillRecordingForSession(s.activeSessID(), skillName, description)
}

// StopSkillRecordingForSession stops sessionID's recording and synthesizes an editable SKILL.md draft.
func (s *Shell) StopSkillRecordingForSession(sessionID, skillName, description string) RecordedSkillDraft {
	if s == nil {
		return RecordedSkillDraft{}
	}
	st := recordReplayExt(s)
	steps := st.recorderForSession(sessionID).StopSkillRecording()
	draft := SynthesizeRecordedSkill(skillName, description, steps)
	st.applyDraft(s, draft)
	s.invalidate()
	return draft
}

// CaptureRecentSkillSteps performs Ableton-style post-hoc capture on the active session's last N buffered steps.
func (s *Shell) CaptureRecentSkillSteps(n int, skillName, description string) RecordedSkillDraft {
	if s == nil {
		return RecordedSkillDraft{}
	}
	return s.CaptureRecentSkillStepsForSession(s.activeSessID(), n, skillName, description)
}

// CaptureRecentSkillStepsForSession performs Ableton-style post-hoc capture on sessionID's last N buffered steps.
func (s *Shell) CaptureRecentSkillStepsForSession(sessionID string, n int, skillName, description string) RecordedSkillDraft {
	if s == nil {
		return RecordedSkillDraft{}
	}
	st := recordReplayExt(s)
	steps := st.recorderForSession(sessionID).CaptureRecentSteps(n)
	draft := SynthesizeRecordedSkill(skillName, description, steps)
	st.applyDraft(s, draft)
	s.invalidate()
	return draft
}

func (st *recordReplayUIState) applyDraft(s *Shell, draft RecordedSkillDraft) {
	st.draft = draft
	st.hasDraft = true
	st.draftID = draft.ID
	st.draftDesc = draft.Description
	st.draftMD = draft.Markdown
	st.lastPlan = nil
	st.errMsg = ""
	st.dryRunVars = map[string]*string{}
	for _, p := range draft.Params {
		v := p.Example
		st.dryRunVars[p.Name] = &v
		s.setStr("rr:var:"+p.Name, st.dryRunVars[p.Name], p.Example)
	}
	s.setStr("rr:skill:id", &st.draftID, draft.ID)
	s.setStr("rr:skill:md", &st.draftMD, draft.Markdown)
}

func (s *Shell) openSkillRecorderModal() {
	st := recordReplayExt(s)
	st.modalOpen = true
	st.errMsg = ""
	s.invalidate()
}

func (s *Shell) renderSkillRecorderModal() {
	st := recordReplayExt(s)
	if !st.modalOpen {
		return
	}
	closeModal := func() {
		st.modalOpen = false
		st.errMsg = ""
		s.invalidate()
	}

	s.consoleModalDialogWithFooter("csk-record-modal",
		s.tr("录制技能 · 捕捉与参数化回放", "Record Skill · Capture & Parameterized Replay"),
		s.tr("显式录制或事后捕捉最近操作，自动抽取变量生成可审阅、可 Dry-Run 预演的 SKILL.md（自动跳过密码等敏感输入）。",
			"Record or post-hoc capture recent steps, extract variables into a reviewable SKILL.md with dry-run replay (passwords excluded)."),
		580, closeModal, func() {
			rec := st.recorderForSession(s.activeSessID())
			isRec := rec.IsRecording()
			ringLen := rec.RingLen()

			ui.Row().Key("rr-ctrl-row").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				if !isRec {
					mgBtn("rr-start-btn", s.tr("开始录制技能", "Start Recording"), mgPrimary, false, func() {
						s.StartSkillRecording(st.draftID)
					})
				} else {
					mgBtn("rr-stop-btn", s.tr("停止录制并生成草稿", "Stop & Synthesize"), mgPrimary, false, func() {
						s.StopSkillRecording(st.draftID, st.draftDesc)
					})
				}
				capN := min(5, max(1, ringLen))
				capLbl := fmt.Sprintf(s.tr("捕捉刚才 %d 步", "Capture Last %d Steps"), capN)
				mgBtn("rr-capture-btn", capLbl, mgOutline, false, func() {
					if rec.RingLen() == 0 {
						st.errMsg = s.tr("暂未捕捉到最近的操作步骤，可先开始录制。", "No buffered steps available to capture yet.")
						s.invalidate()
						return
					}
					s.CaptureRecentSkillSteps(capN, st.draftID, st.draftDesc)
				})
				ui.Spacer()
				fine(fmt.Sprintf(s.tr("缓冲 %d/%d 步 · 已脱敏跳过 %d", "Ring %d/%d · Redacted %d"), ringLen, skillCaptureRingMax, rec.RedactedCount()))
			})

			if st.statusMsg != "" {
				ui.Text(st.statusMsg).Key("rr-status").Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
			}
			if st.errMsg != "" {
				ui.Text(st.errMsg).Key("rr-err").Style(style.FontSize(11.5), style.TextColor(theme.TomatoD))
			}

			if st.hasDraft {
				modalFieldLabel(s.tr("技能标识 (ID)", "Skill ID"))
				s.bindInput("rr:skill:id", &st.draftID, nil).
					Placeholder("review-monthly-report").Key("rr-id-in").
					Style(style.Width(style.Fill), sgInputStyle())

				if len(st.draft.Params) > 0 {
					modalFieldLabel(s.tr("自动提取的变量参数（Dry-Run 替换试跑）", "Auto-Extracted Parameters (Dry-Run Preview)"))
					ui.Column().Key("rr-params-box").Style(style.Width(style.Fill), style.Gap(6), style.Padding(8), style.Radius(10), style.Background(theme.SurfaceLow)).Children(func() {
						for _, p := range st.draft.Params {
							p := p
							ptr := st.dryRunVars[p.Name]
							if ptr == nil {
								v := p.Example
								ptr = &v
								st.dryRunVars[p.Name] = ptr
							}
							ui.Row().Key("rr-p-"+p.Name).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
								ui.Text(p.Placeholder).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.OnSecContainer), style.Width(116), style.NoShrink(true))
								s.bindInput("rr:var:"+p.Name, ptr, nil).Placeholder(p.Example).Key("rr-var-in-"+p.Name).Style(style.Grow(1), sgInputStyle())
							})
						}
						ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
							mgBtn("rr-dryrun-btn", s.tr("预演回放 (Dry-Run)", "Dry-Run Preview"), mgOutline, false, func() {
								draftCopy := st.draft
								draftCopy.ID = strings.TrimSpace(s.strSig("rr:skill:id", &st.draftID).Peek())
								vars := make(map[string]string, len(st.draft.Params))
								for _, p := range st.draft.Params {
									if ptr := st.dryRunVars[p.Name]; ptr != nil {
										vars[p.Name] = strings.TrimSpace(s.strSig("rr:var:"+p.Name, ptr).Peek())
									}
								}
								plan := DryRunReplaySkill(draftCopy, vars)
								st.lastPlan = &plan
								s.invalidate()
							})
						})
					})
				}

				if st.lastPlan != nil {
					ui.Column().Key("rr-plan-box").Style(
						style.Width(style.Fill), style.Gap(4), style.Padding(8), style.Radius(10),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Text(s.tr("Dry-Run 预演步骤清单", "Dry-Run Step Preview")).Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.Ink))
						for _, step := range st.lastPlan.Steps {
							ui.Row().Key(fmt.Sprintf("rr-step-%d", step.Seq)).Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Text(fmt.Sprintf("%d. %s", step.Seq, step.RenderedAction)).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.Grow(1))
								if step.RequiresConfirm {
									statusPill(s.tr("需确认", "Confirm"), theme.RunBg, theme.RunFg)
								}
							})
						}
						for i, w := range st.lastPlan.Warnings {
							ui.Text("⚠ "+w).Key(fmt.Sprintf("rr-warn-%d", i)).Style(style.FontSize(11), style.TextColor(theme.ErrFg))
						}
					})
				}

				modalFieldLabel("SKILL.md")
				s.bindArea("rr:skill:md", &st.draftMD, nil).Lines(5, 9).
					Placeholder("---\nname: ...\n---").Key("rr-md-area").
					Style(modalAreaStyle(), style.Font(mono), style.FontSize(11.5))
			}
		}, func() {
			mgBtn("rr-cancel", s.tr("取消", "Cancel"), mgOutline, false, closeModal)
			if st.hasDraft {
				mgBtn("rr-save", s.tr("保存到技能库", "Save to Skills"), mgPrimary, false, func() {
					draftCopy := st.draft
					draftCopy.ID = strings.TrimSpace(s.strSig("rr:skill:id", &st.draftID).Peek())
					draftCopy.Markdown = strings.TrimSpace(s.strSig("rr:skill:md", &st.draftMD).Peek())
					saved, err := SaveRecordedSkillDraft(s, draftCopy)
					if err != nil {
						st.errMsg = err.Error()
						s.invalidate()
						return
					}
					st.modalOpen = false
					st.errMsg = ""
					s.savedSkillDraft(saved.ID, saved.Content)
					s.reloadAgentAsync(s.tr("已保存录制技能：", "Saved recorded skill: ") + saved.Name)
				})
			}
		})
}
