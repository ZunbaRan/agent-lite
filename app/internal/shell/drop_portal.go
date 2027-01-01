package shell

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/macos"
	"agentlite/internal/theme"
)

// Canonical content kinds recognized by the Screen-Edge Adaptive Drop Portal.
const (
	DropKindSheet = "sheet"
	DropKindImage = "image"
	DropKindAudio = "audio"
	DropKindLink  = "link"
	DropKindCode  = "code"
	DropKindDoc   = "doc"
	DropKindFile  = "file"
	DropKindText  = "text"
)

// DropItem is one material staged inside the Temporary Material Tray.
type DropItem struct {
	ID      string
	Kind    string // "sheet"|"image"|"audio"|"link"|"code"|"doc"|"file"|"text"
	Name    string
	Path    string
	Text    string
	AddedAt time.Time
}

// PortalAction is a content-adaptive instant action offered by the Drop Portal.
type PortalAction struct {
	ID     string
	Kind   string
	Label  string
	Prompt string
}

type dropPortalState struct {
	mu      sync.Mutex
	open    bool
	items   []DropItem
	note    string
	nextID  int
	win     *mygo.Window
	noteSig *ui.Signal[string]
}

var (
	dropPortalMu     sync.Mutex
	dropPortalStates = map[*Shell]*dropPortalState{}
)

func dropPortalExt(s *Shell) *dropPortalState {
	dropPortalMu.Lock()
	st, ok := dropPortalStates[s]
	if !ok {
		st = &dropPortalState{
			noteSig: ui.NewSignal(""),
		}
		dropPortalStates[s] = st
	}
	dropPortalMu.Unlock()
	return st
}

// dropPathBase extracts the filename cleanly for both POSIX and Windows paths.
func dropPathBase(raw string) string {
	s := strings.TrimRight(raw, `/\`)
	if s == "" {
		return raw
	}
	if i := strings.LastIndexAny(s, `/\`); i >= 0 && i+1 < len(s) {
		return s[i+1:]
	}
	return filepath.Base(s)
}

// ClassifyDropItem inspects a dropped local file path, URL, or raw text snippet
// and classifies it into one of the 7 adaptive portal kinds.
func ClassifyDropItem(pathOrText string) DropItem {
	raw := strings.TrimSpace(pathOrText)
	now := time.Now()
	if raw == "" {
		return DropItem{Kind: DropKindText, AddedAt: now}
	}

	// 1. Web links (http:// or https://)
	low := strings.ToLower(raw)
	if !strings.ContainsAny(raw, "\r\n") && (strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")) {
		name := raw
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			name = u.Host
			if p := strings.Trim(u.Path, "/"); p != "" {
				name += "/" + oneLine(p, 24)
			}
		}
		return DropItem{
			Kind:    DropKindLink,
			Name:    oneLine(name, 38),
			Text:    raw,
			AddedAt: now,
		}
	}

	// 2. File path extension classification (single-line inputs with known extension)
	if !strings.ContainsAny(raw, "\r\n") {
		base := dropPathBase(raw)
		ext := strings.ToLower(filepath.Ext(base))
		if ext != "" && len(base) > len(ext) {
			kind := ""
			switch ext {
			case ".xlsx", ".xls", ".csv", ".tsv", ".numbers":
				kind = DropKindSheet
			case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".heic", ".heif", ".tif", ".tiff", ".svg":
				kind = DropKindImage
			case ".m4a", ".mp3", ".wav", ".flac", ".ogg", ".aac", ".opus":
				kind = DropKindAudio
			case ".go", ".ts", ".tsx", ".py", ".js", ".jsx", ".rs", ".java", ".c", ".cpp", ".h", ".hpp", ".rb", ".swift", ".kt", ".sh", ".sql", ".json", ".yaml", ".yml", ".toml":
				kind = DropKindCode
			case ".pdf", ".docx", ".doc", ".md", ".markdown", ".txt", ".rtf", ".pptx", ".ppt", ".epub":
				kind = DropKindDoc
			}
			if kind != "" {
				return DropItem{
					Kind:    kind,
					Name:    base,
					Path:    raw,
					AddedAt: now,
				}
			}
		}
		// Existing local file or folder with unknown/no extension (e.g. .zip, .log, .html, Makefile, dir)
		// must stay classified as a file attachment rather than plain text with an empty Path.
		if _, err := os.Stat(raw); err == nil {
			cleaned := filepath.Clean(raw)
			return DropItem{
				Kind:    DropKindFile,
				Name:    dropPathBase(cleaned),
				Path:    cleaned,
				AddedAt: now,
			}
		}
	}

	// 3. Raw text fallback
	return DropItem{
		Kind:    DropKindText,
		Name:    oneLine(raw, 28),
		Text:    raw,
		AddedAt: now,
	}
}

// classifyDropFilePath classifies an explicit file/folder path dropped onto
// Agent Lite, guaranteeing Path is always populated and assigning DropKindFile
// for folders or unrecognized extensions (.zip, .log, .html, Makefile, etc.).
func classifyDropFilePath(rawPath string) DropItem {
	raw := strings.TrimSpace(rawPath)
	if raw == "" {
		return DropItem{}
	}
	cleaned := filepath.Clean(raw)
	item := ClassifyDropItem(cleaned)
	switch item.Kind {
	case DropKindSheet, DropKindImage, DropKindAudio, DropKindCode, DropKindDoc, DropKindFile:
		item.Path = cleaned
		item.Text = ""
		if item.Name == "" {
			item.Name = dropPathBase(cleaned)
		}
		return item
	default:
		return DropItem{
			Kind:    DropKindFile,
			Name:    dropPathBase(cleaned),
			Path:    cleaned,
			AddedAt: time.Now(),
		}
	}
}

// PortalActionsForKind returns 3 content-adaptive instant actions for kind.
func PortalActionsForKind(kind string, zh bool) []PortalAction {
	switch kind {
	case DropKindSheet:
		if zh {
			return []PortalAction{
				{ID: "sheet-dedup", Kind: kind, Label: "查重与异常", Prompt: "检查表格中的重复行、缺失值与异常指标，并给出修复清单。"},
				{ID: "sheet-dashboard", Kind: kind, Label: "生成交互看板", Prompt: "基于该表格生成清晰的核心指标汇总与交互看板视图。"},
				{ID: "sheet-compare", Kind: kind, Label: "拆成对比表", Prompt: "将表格关键维度拆解为结构化对比表并标出核心差异。"},
			}
		}
		return []PortalAction{
			{ID: "sheet-dedup", Kind: kind, Label: "Duplicates & Outliers", Prompt: "Audit the sheet for duplicates, missing values, and outliers with a cleanup list."},
			{ID: "sheet-dashboard", Kind: kind, Label: "Interactive Dashboard", Prompt: "Summarize key KPIs from this sheet into an interactive dashboard view."},
			{ID: "sheet-compare", Kind: kind, Label: "Comparison Table", Prompt: "Split key dimensions into a structured comparison table highlighting major deltas."},
		}
	case DropKindImage:
		if zh {
			return []PortalAction{
				{ID: "img-ocr-table", Kind: kind, Label: "OCR 提表格", Prompt: "识别图片中的文字与表格数据，整理成可直接复制的 Markdown 表格。"},
				{ID: "img-ui-audit", Kind: kind, Label: "找界面问题", Prompt: "从布局、排版、对齐、可读性与交互层级角度找出截图中的界面问题并给出修改建议。"},
				{ID: "img-annotate", Kind: kind, Label: "多锚点标注", Prompt: "按区域拆分图片关键元素，逐项列出锚点位置与优化建议。"},
			}
		}
		return []PortalAction{
			{ID: "img-ocr-table", Kind: kind, Label: "OCR Extract Table", Prompt: "Extract text and tabular data from the image into clean Markdown tables."},
			{ID: "img-ui-audit", Kind: kind, Label: "Spot UI Issues", Prompt: "Audit layout, spacing, typography, hierarchy, and visual polish defects in this screenshot."},
			{ID: "img-annotate", Kind: kind, Label: "Multi-Anchor Annotate", Prompt: "Break down key visual regions with structured anchor annotations and feedback."},
		}
	case DropKindAudio:
		if zh {
			return []PortalAction{
				{ID: "audio-todos", Kind: kind, Label: "转写提待办", Prompt: "转写音频内容并提炼负责人、截止时间与明确待办清单。"},
				{ID: "audio-concerns", Kind: kind, Label: "摘录原话顾虑", Prompt: "逐条摘录发言人原话中的担忧、异议与未决风险。"},
				{ID: "audio-brief", Kind: kind, Label: "语音速览", Prompt: "用 3-5 条高密度要点总结这段语音的核心结论与下一步。"},
			}
		}
		return []PortalAction{
			{ID: "audio-todos", Kind: kind, Label: "Transcribe & Todos", Prompt: "Transcribe the audio and extract owners, due dates, and concrete action items."},
			{ID: "audio-concerns", Kind: kind, Label: "Quote Key Concerns", Prompt: "Quote verbatim speaker concerns, objections, and unresolved risks."},
			{ID: "audio-brief", Kind: kind, Label: "Audio Quick Brief", Prompt: "Summarize the audio into 3-5 crisp takeaways and next steps."},
		}
	case DropKindLink:
		if zh {
			return []PortalAction{
				{ID: "link-archive", Kind: kind, Label: "归档并核验", Prompt: "读取该链接核心内容，归档摘要并核验关键数据与出处。"},
				{ID: "link-watch", Kind: kind, Label: "盯梢变化", Prompt: "提炼该页面当前的关键基准状态，并建议后续需要跟踪的变化点。"},
				{ID: "link-compare", Kind: kind, Label: "和现有方案对比", Prompt: "将该链接内容与我们当前方案做逐维对比，指出优劣与可借鉴点。"},
			}
		}
		return []PortalAction{
			{ID: "link-archive", Kind: kind, Label: "Archive & Fact-Check", Prompt: "Read and archive the core claims from this link, verifying key figures and sources."},
			{ID: "link-watch", Kind: kind, Label: "Watch for Changes", Prompt: "Capture the current baseline of this page and list key fields to monitor for updates."},
			{ID: "link-compare", Kind: kind, Label: "Compare with Plan", Prompt: "Compare this link against our current approach, highlighting pros, cons, and takeaways."},
		}
	case DropKindCode:
		if zh {
			return []PortalAction{
				{ID: "code-audit", Kind: kind, Label: "排查隐患与缺陷", Prompt: "审阅该代码文件中的边界条件、并发隐患与潜在 Bug，按严重程度排序。"},
				{ID: "code-trace", Kind: kind, Label: "梳理调用链路", Prompt: "用清晰的结构梳理该代码的核心模块职责、数据流与调用链路。"},
				{ID: "code-tests", Kind: kind, Label: "补齐单元测试", Prompt: "针对该代码的关键逻辑与异常分支编写可直接运行的单元测试。"},
			}
		}
		return []PortalAction{
			{ID: "code-audit", Kind: kind, Label: "Audit Bugs & Risks", Prompt: "Review edge cases, concurrency hazards, and potential bugs sorted by severity."},
			{ID: "code-trace", Kind: kind, Label: "Trace Call Flow", Prompt: "Explain key responsibilities, data flow, and execution paths cleanly."},
			{ID: "code-tests", Kind: kind, Label: "Generate Unit Tests", Prompt: "Write focused unit tests covering core behavior and failure branches."},
		}
	case DropKindDoc:
		if zh {
			return []PortalAction{
				{ID: "doc-summary", Kind: kind, Label: "提炼执行摘要", Prompt: "提炼该文档的核心结论、关键数据与一页纸执行摘要。"},
				{ID: "doc-actions", Kind: kind, Label: "抽取决策与待办", Prompt: "从文档中抽取已敲定决策、待拍板事项与行动清单。"},
				{ID: "doc-risks", Kind: kind, Label: "逐条审阅风险", Prompt: "逐段审阅该文档中的逻辑漏洞、模糊条款与执行风险。"},
			}
		}
		return []PortalAction{
			{ID: "doc-summary", Kind: kind, Label: "Executive Summary", Prompt: "Distill key conclusions, numbers, and a crisp one-page executive summary."},
			{ID: "doc-actions", Kind: kind, Label: "Decisions & Actions", Prompt: "Extract finalized decisions, open questions, and concrete follow-up actions."},
			{ID: "doc-risks", Kind: kind, Label: "Review Risks", Prompt: "Review the document for gaps, ambiguities, and execution risks."},
		}
	case DropKindFile:
		if zh {
			return []PortalAction{
				{ID: "file-inspect", Kind: kind, Label: "解析文件内容", Prompt: "查看并解析所附文件或目录的结构、关键内容与核心信息。"},
				{ID: "file-summary", Kind: kind, Label: "提炼结构与要点", Prompt: "梳理这些附件的核心要点、关键配置或重要条目并给出简明摘要。"},
				{ID: "file-audit", Kind: kind, Label: "检查风险与异常", Prompt: "检查所附文件或目录中的异常、错误日志、遗漏项与潜在风险。"},
			}
		}
		return []PortalAction{
			{ID: "file-inspect", Kind: kind, Label: "Inspect File Contents", Prompt: "Inspect the attached file or folder structure and summarize its key contents."},
			{ID: "file-summary", Kind: kind, Label: "Summarize Key Details", Prompt: "Extract the most important entries, configuration, and takeaways from these attachments."},
			{ID: "file-audit", Kind: kind, Label: "Audit Issues & Risks", Prompt: "Check the attached file or folder for errors, anomalies, missing pieces, and risks."},
		}
	default:
		if zh {
			return []PortalAction{
				{ID: "text-distill", Kind: DropKindText, Label: "提炼核心要点", Prompt: "提炼以下文字的核心要点与隐含诉求，保持简洁清晰。"},
				{ID: "text-polish", Kind: DropKindText, Label: "改写润色表达", Prompt: "保留原意，将以下内容改写得更清晰、自然、有条理。"},
				{ID: "text-plan", Kind: DropKindText, Label: "转为行动清单", Prompt: "将以下信息拆解为按优先级排序的可执行待办清单。"},
			}
		}
		return []PortalAction{
			{ID: "text-distill", Kind: DropKindText, Label: "Distill Key Points", Prompt: "Distill the main points and underlying intent concisely."},
			{ID: "text-polish", Kind: DropKindText, Label: "Polish & Rewrite", Prompt: "Rewrite the text cleanly while preserving all facts and tone."},
			{ID: "text-plan", Kind: DropKindText, Label: "Action Plan", Prompt: "Turn this material into a prioritized, actionable checklist."},
		}
	}
}

func (s *Shell) stageDropItem(item DropItem) DropItem {
	if s == nil || (item.Path == "" && item.Text == "") {
		return DropItem{}
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	// Avoid staging exact duplicates back-to-back.
	for _, existing := range st.items {
		if (item.Path != "" && existing.Path == item.Path) || (item.Path == "" && existing.Text == item.Text) {
			st.mu.Unlock()
			return existing
		}
	}
	st.nextID++
	item.ID = fmt.Sprintf("drop-%d", st.nextID)
	st.items = append(st.items, item)
	st.mu.Unlock()
	s.invalidate()
	return item
}

// AddTrayItem classifies and stages a file path, link, or text snippet into the
// Temporary Material Tray WITHOUT immediately firing a prompt.
func (s *Shell) AddTrayItem(pathOrText string) DropItem {
	if s == nil {
		return DropItem{}
	}
	return s.stageDropItem(ClassifyDropItem(pathOrText))
}

// AddTrayFiles stages multiple dropped local file/folder paths into the
// Temporary Material Tray without firing a prompt, preserving Path and a file
// kind even for unknown extensions (.zip, .log, .html, Makefile) and folders.
func (s *Shell) AddTrayFiles(paths []string) []DropItem {
	var added []DropItem
	for _, p := range paths {
		if it := s.stageDropItem(classifyDropFilePath(p)); it.ID != "" {
			added = append(added, it)
		}
	}
	return added
}

// RemoveTrayItem removes a single staged item by ID.
func (s *Shell) RemoveTrayItem(id string) bool {
	if s == nil {
		return false
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	for i, it := range st.items {
		if it.ID == id {
			st.items = append(st.items[:i], st.items[i+1:]...)
			st.mu.Unlock()
			s.invalidate()
			return true
		}
	}
	st.mu.Unlock()
	return false
}

// ClearTray removes all staged items and clears the correction note.
func (s *Shell) ClearTray() {
	if s == nil {
		return
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	st.items = nil
	st.note = ""
	sig := st.noteSig
	st.mu.Unlock()
	if sig != nil && sig.Peek() != "" {
		sig.Set("")
	}
	s.invalidate()
}

// SetTrayNote updates the user's correction / merging instruction for the tray.
func (s *Shell) SetTrayNote(note string) {
	if s == nil {
		return
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	st.note = note
	sig := st.noteSig
	st.mu.Unlock()
	if sig != nil && sig.Peek() != note {
		sig.Set(note)
	}
	s.invalidate()
}

// TrayNote returns the current staged correction note.
func (s *Shell) TrayNote() string {
	if s == nil {
		return ""
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.note
}

// TrayItems returns a snapshot slice of all staged items.
func (s *Shell) TrayItems() []DropItem {
	if s == nil {
		return nil
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]DropItem, len(st.items))
	copy(out, st.items)
	return out
}

// TrayCount returns the number of items currently staged in the Material Tray.
func (s *Shell) TrayCount() int {
	if s == nil {
		return 0
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.items)
}

// TrayPrimaryKind returns the most recently staged item's kind (or "text" when empty).
func (s *Shell) TrayPrimaryKind() string {
	items := s.TrayItems()
	if len(items) == 0 {
		return DropKindText
	}
	return items[len(items)-1].Kind
}

// FormatTrayDispatchPrompt builds the clean merged multi-source prompt for all
// staged tray items, optional adaptive action directive, and user correction note.
func (s *Shell) FormatTrayDispatchPrompt(actionPrompt string) string {
	items := s.TrayItems()
	note := strings.TrimSpace(s.TrayNote())
	actionPrompt = strings.TrimSpace(actionPrompt)

	var sb strings.Builder
	if s.uiChinese {
		sb.WriteString("请将以下素材按同一对象合并处理")
		if note != "" {
			sb.WriteString("；补充更正：")
			sb.WriteString(note)
		}
		sb.WriteString("。")
	} else {
		sb.WriteString("Please merge and process the following materials as one unified subject")
		if note != "" {
			sb.WriteString("; correction note: ")
			sb.WriteString(note)
		}
		sb.WriteString(".")
	}
	if actionPrompt != "" {
		sb.WriteString("\n\n")
		sb.WriteString(actionPrompt)
	}
	if len(items) > 0 {
		sb.WriteString("\n")
		for i, it := range items {
			switch {
			case it.Path != "":
				fmt.Fprintf(&sb, "\n%d. [%s] %s (%s)", i+1, it.Kind, it.Name, it.Path)
			case it.Kind == DropKindLink:
				fmt.Fprintf(&sb, "\n%d. [link] %s", i+1, it.Text)
			default:
				fmt.Fprintf(&sb, "\n%d. [%s] %s", i+1, it.Kind, it.Text)
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

// DispatchTrayToActiveSession attaches all staged files/images to the active
// session, formats the merged multi-source prompt with the correction note,
// dispatches it, and clears the tray.
func (s *Shell) DispatchTrayToActiveSession() bool {
	return s.dispatchTrayInternal("")
}

// DispatchTrayWithAction dispatches the staged tray with one of the adaptive
// portal action prompts, clearing the tray afterwards.
func (s *Shell) DispatchTrayWithAction(act PortalAction) bool {
	return s.dispatchTrayInternal(act.Prompt)
}

func (s *Shell) dispatchTrayInternal(actionPrompt string) bool {
	if s == nil {
		return false
	}
	items := s.TrayItems()
	note := strings.TrimSpace(s.TrayNote())
	if len(items) == 0 && note == "" {
		return false
	}

	prompt := s.FormatTrayDispatchPrompt(actionPrompt)

	// Partition existing local tray paths into images and files directly without
	// mutating or consuming unrelated composer drafts/attachments.
	var trayFiles []string
	var trayImages []agent.ImageAttachment
	for _, it := range items {
		if it.Path == "" {
			continue
		}
		abs, err := filepath.Abs(it.Path)
		if err != nil {
			abs = filepath.Clean(it.Path)
		}
		info, err := os.Stat(abs)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			mime, needsConvert := imageMimeForPath(abs)
			if mime != "" || needsConvert {
				if att, ok := loadImageAttachmentFromFile(abs); ok {
					if !slices.ContainsFunc(trayImages, func(x agent.ImageAttachment) bool { return x.FilePath == att.FilePath }) {
						trayImages = append(trayImages, att)
					}
					continue
				}
			}
		}
		if !slices.Contains(trayFiles, abs) {
			trayFiles = append(trayFiles, abs)
		}
	}

	if !s.dispatchUserMessageWithAttachments(prompt, "drop-portal", false, trayFiles, trayImages) {
		return false
	}
	s.ClearTray()
	s.CloseDropPortal()
	return true
}

// IsDropPortalOpen reports whether the Drop Portal / Material Tray drawer is open.
func (s *Shell) IsDropPortalOpen() bool {
	if s == nil {
		return false
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.open
}

// OpenDropPortal opens the Screen-Edge Drop Portal / Material Tray surface
// without holding st.mu across window creation/show calls or stealing focus.
func (s *Shell) OpenDropPortal() {
	if s == nil {
		return
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	st.open = true
	win := st.win
	st.mu.Unlock()

	// Open a floating screen-edge portal window when invoked outside Board/Lite.
	openStandalone := s.panel != nil && !s.IsConsoleVisible() && !s.liteVisible()
	if openStandalone {
		if win == nil {
			wa := mygo.Screen.PrimaryDisplay().WorkArea
			w, h := 360, 420
			x := wa.X + wa.Width - w - 24
			y := wa.Y + (wa.Height-h)/2
			if s.ball != nil && s.ball.IsVisible() {
				b := s.ballDisc()
				x = clamp(b.X+b.Width-w, wa.X+12, wa.X+wa.Width-w-12)
				y = clamp(b.Y-h-14, wa.Y+12, wa.Y+wa.Height-h-12)
			}
			created := mygo.NewWindow(mygo.WindowOptions{
				Title:         s.tr("任意门 · 临时收集筐", "Drop Portal · Material Tray"),
				Panel:         true,
				Hidden:        true,
				Frameless:     true,
				Transparent:   true,
				AlwaysOnTop:   true,
				SkipTaskbar:   true,
				DisableShadow: true,
				X:             x,
				Y:             y,
				Width:         w,
				Height:        h,
				Content:       ui.View(s.dropPortalView),
			})
			created.OnClose(func(e *mygo.CloseEvent) {
				if s.quitting || s.isQuitting() {
					return
				}
				e.PreventDefault()
				s.CloseDropPortal()
			})
			created.OnFileDrop(func(e *mygo.FileDropEvent) {
				if e != nil && len(e.Paths) > 0 {
					s.AddTrayFiles(e.Paths)
				}
			})
			macos.DisableWindowAnimation(created.NativeHandle())
			macos.SetFloatLayer(created.NativeHandle())

			var redundant *mygo.Window
			stillOpen := false
			st.mu.Lock()
			if st.win == nil {
				st.win = created
				win = created
			} else {
				win = st.win
				redundant = created
			}
			stillOpen = st.open
			st.mu.Unlock()
			if redundant != nil {
				redundant.Destroy()
			}
			if !stillOpen {
				s.invalidate()
				return
			}
		}
		if win != nil {
			win.ShowInactive()
		}
	}
	s.invalidate()
}

// CloseDropPortal hides the Drop Portal / Material Tray surface (preserving staged items).
func (s *Shell) CloseDropPortal() {
	if s == nil {
		return
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	wasOpen := st.open
	st.open = false
	win := st.win
	st.mu.Unlock()
	if win != nil {
		win.Hide()
	}
	if wasOpen {
		s.invalidate()
	}
}

// ToggleDropPortal toggles the Drop Portal / Material Tray open or closed.
func (s *Shell) ToggleDropPortal() {
	if s.IsDropPortalOpen() {
		s.CloseDropPortal()
		return
	}
	s.OpenDropPortal()
}

func (s *Shell) cleanupDropPortal() {
	if s == nil {
		return
	}
	st := dropPortalExt(s)
	st.mu.Lock()
	w := st.win
	st.win = nil
	st.open = false
	st.mu.Unlock()
	if w != nil {
		w.Destroy()
	}
}

func dropKindIcon(kind string) *ui.SVG {
	switch kind {
	case DropKindSheet:
		return lucide.FileSpreadsheet()
	case DropKindImage:
		return lucide.Image()
	case DropKindAudio:
		return lucide.Headphones()
	case DropKindLink:
		return lucide.Link2()
	case DropKindCode:
		return lucide.Layers()
	case DropKindDoc:
		return lucide.FileText()
	case DropKindFile:
		return lucide.FileUp()
	default:
		return lucide.Type()
	}
}

func (s *Shell) dropKindLabel(kind string) string {
	switch kind {
	case DropKindSheet:
		return s.tr("表格", "Sheet")
	case DropKindImage:
		return s.tr("图片", "Image")
	case DropKindAudio:
		return s.tr("音频", "Audio")
	case DropKindLink:
		return s.tr("链接", "Link")
	case DropKindCode:
		return s.tr("代码", "Code")
	case DropKindDoc:
		return s.tr("文档", "Doc")
	case DropKindFile:
		return s.tr("文件", "File")
	default:
		return s.tr("文本", "Text")
	}
}

// dropPortalView is the standalone tearable/floating Drop Portal window view.
func (s *Shell) dropPortalView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))

	ui.Shortcut(0, ui.KeyEscape, s.CloseDropPortal)

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(10), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			s.dropPortalInlineCard(true)
		})
	})
}

// dropPortalInlineCard renders the Drop Portal + Temporary Material Tray card
// inside Lite, Console drawer, or the standalone floating portal window.
func (s *Shell) dropPortalInlineCard(draggable bool) {
	items := s.TrayItems()
	primaryKind := s.TrayPrimaryKind()
	actions := PortalActionsForKind(primaryKind, s.uiChinese)
	accent := s.consoleAccent()
	st := dropPortalExt(s)
	noteSig := st.noteSig
	if curNote := s.TrayNote(); noteSig.Peek() != curNote {
		noteSig.Set(curNote)
	}

	ui.Column().Key("drop-portal-card").Style(
		style.Width(style.Fill), style.Radius(20), style.Overflow(style.Clip),
		style.Background(theme.SurfaceLowest),
		style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Shadow(theme.Elev3),
	).Children(func() {
		hdr := ui.Row().Key("dp-hdr").Style(
			style.Padding(10, 12), style.Gap(8), style.Align(style.Center),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		)
		if draggable {
			hdr.DragWindow()
		}
		hdr.Children(func() {
			ui.Box().Style(
				style.Width(26), style.Height(26), style.Radius(13),
				style.Background(accent.Container), style.NoShrink(true),
			).Children(func() {
				ui.Icon(lucide.Inbox()).Style(style.FontSize(13.5), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
				ui.Text(s.tr("任意门 · 临时收集筐", "Drop Portal · Material Tray")).Style(
					style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true),
				)
				sub := s.tr("拖入多份文件/图片/链接暂存，不立即发送", "Stage files, images, links or notes before sending")
				if len(items) > 0 {
					sub = fmt.Sprintf(s.tr("已暂存 %d 项 · 当前识别：%s", "%d staged · Primary: %s"), len(items), s.dropKindLabel(primaryKind))
				}
				ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
			if len(items) > 0 {
				ui.Box().Key("dp-clear").Style(
					style.Padding(3, 8), style.Radius(999),
					style.Background(theme.SurfaceContainer), style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("清空收集筐", "Clear tray")).Children(func() {
					ui.Text(s.tr("清空", "Clear")).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				}).OnClick(s.ClearTray)
			}
			iconBtn("dp-close", s.tr("收起收集筐", "Close Drop Portal"), iconClose, iconStyle{size: 24, fg: theme.Ink3, hover: theme.SurfaceHigh, turn: 90, iconPx: 12}).OnClick(s.CloseDropPortal)
		})

		// Staged materials list (or empty drop cue).
		ui.Column().Key("dp-body").Style(style.Padding(10, 12), style.Gap(8)).Children(func() {
			if len(items) == 0 {
				ui.Row().Key("dp-empty").Style(
					style.Padding(14, 12), style.Radius(14), style.Gap(8), style.Align(style.Center), style.Justify(style.Center),
					style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Icon(lucide.Magnet()).Style(style.FontSize(15), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Text(s.tr("拖拽表格、截图、音频或链接到这里暂存", "Drop sheets, screenshots, audio, or links here to stage")).Style(
						style.FontSize(11.5), style.TextColor(theme.Ink3),
					)
				})
			} else {
				ui.Column().Key("dp-items").Style(style.Gap(5), style.MaxHeight(140)).Children(func() {
					for _, it := range items {
						it := it
						ui.Row().Key("dp-it-"+it.ID).Style(
							style.Padding(6, 9), style.Radius(12), style.Gap(7), style.Align(style.Center),
							style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							ui.Icon(dropKindIcon(it.Kind)).Style(style.FontSize(13), style.TextColor(accent.Primary), style.NoShrink(true))
							ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(theme.SecContainer), style.NoShrink(true)).Children(func() {
								ui.Text(s.dropKindLabel(it.Kind)).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.OnSecContainer))
							})
							ui.Text(oneLine(it.Name, 32)).Style(
								style.FontSize(12), style.TextColor(theme.Ink), style.SingleLine(true), style.Grow(1), style.MinWidth(0),
							)
							iconBtn("dp-rm-"+it.ID, s.tr("移除", "Remove"), iconClose, iconStyle{size: 20, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 10}).OnClick(func() {
								s.RemoveTrayItem(it.ID)
							})
						})
					}
				})
			}

			// 3 Content-Adaptive Instant Actions for the current primary material kind.
			ui.Column().Key("dp-actions-wrap").Style(style.Gap(5)).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("任意门直达动作 · %s", "Adaptive Portal Actions · %s"), s.dropKindLabel(primaryKind))).Style(
					style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink3),
				)
				ui.Row().Key("dp-actions").Style(style.Wrap(true), style.Gap(6)).Children(func() {
					for _, act := range actions {
						act := act
						ui.Row().Key("dp-act-"+act.ID).Style(
							style.Padding(5, 10), style.Radius(999), style.Gap(5), style.Align(style.Center),
							style.Background(theme.SecContainer),
							style.Hover(style.Background(accent.Container)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(act.Label).Children(func() {
							ui.Icon(lucide.Sparkles()).Style(style.FontSize(11), style.TextColor(accent.Primary), style.NoShrink(true))
							ui.Text(act.Label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
						}).OnClick(func() {
							s.DispatchTrayWithAction(act)
						})
					}
				})
			})

			// Correction note input + Merge & Send button.
			ui.Row().Key("dp-footer").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.TextInput(noteSig).
					Placeholder(s.tr("补充更正或合并要求（可选）…", "Add correction note (optional)…")).
					OnChange(func() {
						s.SetTrayNote(noteSig.Peek())
					}).
					OnSubmit(func() {
						s.SetTrayNote(noteSig.Peek())
						s.DispatchTrayToActiveSession()
					}).
					Key("dp-note-input").
					Label(s.tr("补充更正", "Correction note")).
					Style(
						style.Grow(1), style.MinWidth(0), style.Height(34),
						style.Padding(6, 11), style.Radius(999),
						style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
						style.FontSize(12), style.PlaceholderColor(theme.Ink3),
					)
				canSend := len(items) > 0 || strings.TrimSpace(s.TrayNote()) != ""
				bg, fg := accent.Primary, accent.OnPrimary
				if !canSend {
					bg, fg = theme.SurfaceContainer, theme.Ink3
				}
				ui.Row().Key("dp-merge-send").Style(
					style.Height(34), style.Padding(0, 14), style.Radius(999), style.Gap(5), style.Align(style.Center),
					style.Background(bg), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("合并发送", "Merge & Send")).Children(func() {
					ui.Icon(iconSend).Style(style.FontSize(12.5), style.TextColor(fg))
					ui.Text(s.tr("合并发送", "Merge & Send")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
				}).OnClick(func() {
					if canSend {
						s.DispatchTrayToActiveSession()
					}
				})
			})
		})
	})
}
