package shell

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
)

var (
	reSecretSk        = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{12,}\b`)
	reSecretGitHub    = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{12,}|github_pat_[A-Za-z0-9_]{12,})\b`)
	reSecretGitLab    = regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{10,}\b`)
	reSecretNotion    = regexp.MustCompile(`\b(?:ntn_[A-Za-z0-9_]{12,}|secret_[A-Za-z0-9_]{16,})\b`)
	reSecretSlack     = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)
	reSecretLinear    = regexp.MustCompile(`\blin_api_[A-Za-z0-9]{12,}\b`)
	reSecretGoogle    = regexp.MustCompile(`\b(?:AIza[0-9A-Za-z_-]{20,}|ya29\.[0-9A-Za-z_-]{16,})\b`)
	reSecretBearer    = regexp.MustCompile(`(?i)(\bBearer\s+)[A-Za-z0-9._~+/-]{10,}=*`)
	reSecretWeComKey  = regexp.MustCompile(`(?i)(webhook/send\?key=)[A-Za-z0-9_-]{8,}`)
	reSecretBasicURL  = regexp.MustCompile(`(https?://[^/\s:@]+:)([^@\s/]+)(@)`)
	reSecretKVQuoted  = regexp.MustCompile(`(?i)("?(?:api[_-]?key|access[_-]?token|refresh[_-]?token|app[_-]?secret|client[_-]?secret|password|pat|token|secret|webhook[_-]?url)"?\s*[:=]\s*)"([^"\r\n]{4,})"`)
	reSecretKVPlain   = regexp.MustCompile(`(?i)(\b(?:DEEPSEEK_API_KEY|OPENAI_API_KEY|ANTHROPIC_API_KEY|GITHUB_TOKEN|GITLAB_TOKEN|NOTION_TOKEN|JIRA_PAT|PASSWORD|API_KEY|SECRET_KEY)\s*=\s*)([^\s"']{4,})`)
	reASCIIWordSlug   = regexp.MustCompile(`[a-z0-9]+`)
)

// SanitizeTraceText scrubs API keys, PATs, OAuth tokens, passwords, webhook keys,
// basic-auth URL credentials, and the local OS home path prefix from text.
func SanitizeTraceText(raw string) string {
	if raw == "" {
		return ""
	}
	s := raw
	s = reSecretSk.ReplaceAllString(s, "sk-***REDACTED***")
	s = reSecretGitHub.ReplaceAllString(s, "gh_***REDACTED***")
	s = reSecretGitLab.ReplaceAllString(s, "glpat-***REDACTED***")
	s = reSecretNotion.ReplaceAllString(s, "ntn_***REDACTED***")
	s = reSecretSlack.ReplaceAllString(s, "xox-***REDACTED***")
	s = reSecretLinear.ReplaceAllString(s, "lin_api_***REDACTED***")
	s = reSecretGoogle.ReplaceAllString(s, "gcp_***REDACTED***")
	s = reSecretBearer.ReplaceAllString(s, "${1}***REDACTED***")
	s = reSecretWeComKey.ReplaceAllString(s, "${1}***REDACTED***")
	s = reSecretBasicURL.ReplaceAllString(s, "${1}***REDACTED***${3}")
	s = reSecretKVQuoted.ReplaceAllString(s, `${1}"***REDACTED***"`)
	s = reSecretKVPlain.ReplaceAllString(s, `${1}***REDACTED***`)
	if home, err := os.UserHomeDir(); err == nil && len(home) > 3 {
		s = strings.ReplaceAll(s, home, "~")
	}
	return s
}

// SanitizedTraceToolStep captures one scrubbed tool call inside a diagnostic trace.
type SanitizedTraceToolStep struct {
	Kind          string `json:"kind,omitempty"`
	Tool          string `json:"tool"`
	Label         string `json:"label,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
	IsError       bool   `json:"is_error,omitempty"`
	ArgsPreview   string `json:"args_preview,omitempty"`
	ResultPreview string `json:"result_preview,omitempty"`
}

// SanitizedTraceTurn captures one scrubbed message or tool step group.
type SanitizedTraceTurn struct {
	Seq       int                      `json:"seq"`
	Role      string                   `json:"role"`
	Text      string                   `json:"text,omitempty"`
	Model     string                   `json:"model,omitempty"`
	ElapsedMs int64                    `json:"elapsed_ms,omitempty"`
	IsError   bool                     `json:"is_error,omitempty"`
	CreatedAt string                   `json:"created_at,omitempty"`
	Steps     []SanitizedTraceToolStep `json:"steps,omitempty"`
}

// SanitizedConnectorSummary exposes non-secret connector status in diagnostic bundles.
type SanitizedConnectorSummary struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Autonomy string `json:"autonomy"`
}

// SanitizedSessionTrace is the portable Beta diagnostic JSON structure.
type SanitizedSessionTrace struct {
	ProtocolVersion string                      `json:"protocol_version"`
	ExportedAt      string                      `json:"exported_at"`
	OS              string                      `json:"os"`
	Arch            string                      `json:"arch"`
	SessionID       string                      `json:"session_id"`
	SessionKind     string                      `json:"session_kind"`
	SessionTitle    string                      `json:"session_title"`
	Model           string                      `json:"model,omitempty"`
	Thinking        string                      `json:"thinking,omitempty"`
	PermissionMode  string                      `json:"permission_mode,omitempty"`
	Connectors      []SanitizedConnectorSummary `json:"connectors,omitempty"`
	ToolChain       []string                    `json:"tool_chain,omitempty"`
	Turns           []SanitizedTraceTurn        `json:"turns"`
}

func (s *Shell) collectSessionSnapshot(sessionID string) (rec SessionRecord, msgs []*message, coldTurns []SanitizedTraceTurn) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = s.activeSessID()
	}
	if sid == "" {
		sid = mainSessionID
	}
	if r := s.sessionByID(sid); r != nil {
		rec = *r
	} else {
		rec = SessionRecord{ID: sid, Kind: "main", Title: "Main Chat"}
	}

	if sid == s.activeSessID() {
		msgs = s.chat.msgs
	} else if cached := s.sess.cache[sid]; cached != nil {
		msgs = cached.msgs
	}

	if len(msgs) == 0 && strings.TrimSpace(rec.SessionFile) != "" {
		diskMsgs := pigo.ReadSessionFileMessages(rec.SessionFile)
		for idx, dm := range diskMsgs {
			ts := ""
			if dm.Timestamp > 0 {
				ts = time.UnixMilli(dm.Timestamp).Format(time.RFC3339)
			}
			coldTurns = append(coldTurns, SanitizedTraceTurn{
				Seq:       idx + 1,
				Role:      dm.Role,
				Text:      SanitizeTraceText(strings.TrimSpace(dm.Text)),
				Model:     dm.Model,
				ElapsedMs: dm.ElapsedMs,
				CreatedAt: ts,
			})
		}
	}
	return rec, msgs, coldTurns
}

func (s *Shell) sessionHasUserTurn(sessionID string) bool {
	if s == nil {
		return false
	}
	rec, msgs, cold := s.collectSessionSnapshot(sessionID)
	for _, m := range msgs {
		if m != nil && m.role == roleUser && strings.TrimSpace(m.text) != "" {
			return true
		}
	}
	for _, ct := range cold {
		if ct.Role == "user" && strings.TrimSpace(ct.Text) != "" {
			return true
		}
	}
	if rec.Kind == "bot_group" && rec.GroupID != "" && s.botSvc != nil && s.botSvc.Rooms != nil {
		if entries, err := s.botSvc.Rooms.ReadLedger(rec.GroupID, false); err == nil && len(entries) > 0 {
			return true
		}
	}
	return false
}

func clipRunes(str string, maxRunes int) string {
	rs := []rune(strings.TrimSpace(str))
	if len(rs) <= maxRunes {
		return string(rs)
	}
	return string(rs[:maxRunes]) + "…(truncated)"
}

// BuildSanitizedSessionTrace constructs an in-memory scrubbed diagnostic bundle for sessionID.
func (s *Shell) BuildSanitizedSessionTrace(sessionID string) (SanitizedSessionTrace, error) {
	if s == nil {
		return SanitizedSessionTrace{}, errors.New("shell is nil")
	}
	rec, msgs, cold := s.collectSessionSnapshot(sessionID)

	model := rec.Model
	thinking := rec.Thinking
	if s.settings != nil {
		st := s.settings.get()
		if model == "" {
			model = st.Model
		}
		if thinking == "" {
			thinking = st.Thinking
		}
	}

	trace := SanitizedSessionTrace{
		ProtocolVersion: control.AppVersion,
		ExportedAt:      time.Now().Format(time.RFC3339),
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		SessionID:       rec.ID,
		SessionKind:     rec.Kind,
		SessionTitle:    SanitizeTraceText(rec.Title),
		Model:           model,
		Thinking:        thinking,
		PermissionMode:  rec.PermissionMode,
	}

	if s.connStore != nil {
		for _, c := range s.connStore.List() {
			if c.Status == sysmgr.ConnDisconnected && c.Permission == sysmgr.PermReadOnly {
				continue
			}
			trace.Connectors = append(trace.Connectors, SanitizedConnectorSummary{
				ID:       c.ID,
				Status:   string(c.Status),
				Autonomy: string(c.Permission),
			})
		}
	}

	seenTools := map[string]bool{}
	seq := 0
	for _, m := range msgs {
		if m == nil {
			continue
		}
		switch m.role {
		case roleUser:
			seq++
			ts := ""
			if !m.createdAt.IsZero() {
				ts = m.createdAt.Format(time.RFC3339)
			}
			trace.Turns = append(trace.Turns, SanitizedTraceTurn{
				Seq:       seq,
				Role:      "user",
				Text:      clipRunes(SanitizeTraceText(m.text), 2000),
				CreatedAt: ts,
			})
		case roleAgent:
			seq++
			ts := ""
			if !m.createdAt.IsZero() {
				ts = m.createdAt.Format(time.RFC3339)
			}
			trace.Turns = append(trace.Turns, SanitizedTraceTurn{
				Seq:       seq,
				Role:      "assistant",
				Text:      clipRunes(SanitizeTraceText(m.text), 2400),
				Model:     m.model,
				ElapsedMs: m.elapsed.Milliseconds(),
				IsError:   m.isErr,
				CreatedAt: ts,
			})
		case roleNotice:
			if strings.TrimSpace(m.text) == "" {
				continue
			}
			seq++
			trace.Turns = append(trace.Turns, SanitizedTraceTurn{
				Seq:     seq,
				Role:    "notice",
				Text:    clipRunes(SanitizeTraceText(m.text), 800),
				IsError: m.isErr,
			})
		case roleStep:
			var steps []SanitizedTraceToolStep
			for _, st := range m.steps {
				if st.kind == "think" {
					continue
				}
				tName := strings.TrimSpace(st.tool)
				if tName == "" {
					tName = st.kind
				}
				if tName != "" && !seenTools[tName] {
					seenTools[tName] = true
					trace.ToolChain = append(trace.ToolChain, tName)
				}
				steps = append(steps, SanitizedTraceToolStep{
					Kind:          st.kind,
					Tool:          tName,
					Label:         clipRunes(SanitizeTraceText(st.doneL), 200),
					DurationMs:    st.dur.Milliseconds(),
					IsError:       st.isErr,
					ArgsPreview:   clipRunes(SanitizeTraceText(st.args), 500),
					ResultPreview: clipRunes(SanitizeTraceText(st.result), 600),
				})
			}
			if len(steps) > 0 {
				seq++
				trace.Turns = append(trace.Turns, SanitizedTraceTurn{
					Seq:   seq,
					Role:  "tool_steps",
					Steps: steps,
				})
			}
		}
	}

	if len(trace.Turns) == 0 && len(cold) > 0 {
		trace.Turns = cold
	}
	if len(trace.Turns) == 0 && rec.Kind == "bot_group" && rec.GroupID != "" && s.botSvc != nil && s.botSvc.Rooms != nil {
		if entries, err := s.botSvc.Rooms.ReadLedger(rec.GroupID, false); err == nil {
			for idx, e := range entries {
				r := "assistant"
				if e.SenderKind == "user" {
					r = "user"
				}
				trace.Turns = append(trace.Turns, SanitizedTraceTurn{
					Seq:       idx + 1,
					Role:      r,
					Text:      clipRunes(SanitizeTraceText(e.Text), 2000),
					CreatedAt: e.CreatedAt.Format(time.RFC3339),
				})
			}
		}
	}
	return trace, nil
}

// ExportSanitizedSessionTrace writes a scrubbed session diagnostic JSON file to outDir
// (defaulting to ~/Downloads or os.TempDir() if ~/Downloads does not exist).
func (s *Shell) ExportSanitizedSessionTrace(sessionID, outDir string) (string, error) {
	trace, err := s.BuildSanitizedSessionTrace(sessionID)
	if err != nil {
		return "", err
	}
	if len(trace.Turns) == 0 {
		return "", errors.New(s.tr("当前会话暂无可导出的对话记录", "Current session has no messages to export"))
	}

	dir := strings.TrimSpace(outDir)
	if dir == "" {
		if home, herr := os.UserHomeDir(); herr == nil && home != "" {
			dl := filepath.Join(home, "Downloads")
			if st, serr := os.Stat(dl); serr == nil && st.IsDir() {
				dir = dl
			}
		}
	}
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	safeSess := sysmgr.NormalizeSkillID(trace.SessionID)
	if safeSess == "" {
		safeSess = "session"
	}
	fname := fmt.Sprintf("agent-lite-trace-%s-%s.json", safeSess, time.Now().Format("20060102-150405"))
	outPath := filepath.Join(dir, fname)

	raw, err := json.MarshalIndent(trace, "", "  ")
	if err != nil {
		return "", err
	}
	if err := store.WriteAtomic(outPath, append(raw, '\n')); err != nil {
		return "", err
	}
	return outPath, nil
}

// deriveWorkflowSkillID produces a collision-free lowercase ASCII skill slug.
func deriveWorkflowSkillID(title, firstPrompt string) string {
	words := reASCIIWordSlug.FindAllString(strings.ToLower(title+" "+firstPrompt), 4)
	var clean []string
	for _, w := range words {
		if len(w) >= 2 && w != "http" && w != "https" {
			clean = append(clean, w)
		}
		if len(clean) >= 3 {
			break
		}
	}
	h := sha1.Sum([]byte(strings.TrimSpace(title) + "\n" + strings.TrimSpace(firstPrompt)))
	shortHash := hex.EncodeToString(h[:])[:6]
	if len(clean) > 0 {
		slug := sysmgr.NormalizeSkillID("wf-" + strings.Join(clean, "-") + "-" + shortHash[:4])
		if len(slug) > 38 {
			slug = strings.Trim(slug[:38], "-")
		}
		if slug != "" {
			return slug
		}
	}
	return "workflow-" + shortHash
}

// SolidifySessionAsSkill distills a session's goal, user instructions, and tool execution chain
// into a reusable personal SKILL.md saved in SkillStore.
func (s *Shell) SolidifySessionAsSkill(sessionID string) (sysmgr.Skill, error) {
	if s == nil {
		return sysmgr.Skill{}, errors.New("shell is nil")
	}
	skStore := s.skStore
	if skStore == nil && s.dir != nil {
		skStore = sysmgr.NewSkillStore(s.dir.Path())
		s.skStore = skStore
	}
	if skStore == nil {
		return sysmgr.Skill{}, errors.New("skill store unavailable")
	}

	trace, err := s.BuildSanitizedSessionTrace(sessionID)
	if err != nil {
		return sysmgr.Skill{}, err
	}

	var userPrompts []string
	var lastAssistant string
	for _, t := range trace.Turns {
		switch t.Role {
		case "user":
			if txt := strings.TrimSpace(t.Text); txt != "" {
				userPrompts = append(userPrompts, oneLine(txt, 240))
			}
		case "assistant":
			if txt := strings.TrimSpace(t.Text); txt != "" && !t.IsError {
				lastAssistant = clipRunes(txt, 500)
			}
		}
	}
	if len(userPrompts) == 0 {
		return sysmgr.Skill{}, errors.New(s.tr("当前会话暂无可提炼的用户指令", "Current session has no user instructions to solidify"))
	}

	rawTitle := strings.TrimSpace(trace.SessionTitle)
	if rawTitle == "" || rawTitle == "Main Chat" || rawTitle == "主聊天" {
		rawTitle = oneLine(userPrompts[0], 32)
	}
	skillID := deriveWorkflowSkillID(rawTitle, userPrompts[0])
	desc := fmt.Sprintf("从实战对话固化的可复用流程：%s", oneLine(userPrompts[0], 72))

	var sb strings.Builder
	sb.WriteString("---\n")
	fmt.Fprintf(&sb, "name: %q\n", rawTitle)
	fmt.Fprintf(&sb, "description: %q\n", desc)
	sb.WriteString("---\n\n")
	fmt.Fprintf(&sb, "# %s\n\n", rawTitle)
	sb.WriteString("## 适用场景\n")
	fmt.Fprintf(&sb, "- 当用户提出类似需求时启用本技能：`%s`\n", userPrompts[0])
	if len(userPrompts) > 1 {
		sb.WriteString("- 常见补充追问与约束：\n")
		limit := min(4, len(userPrompts))
		for i := 1; i < limit; i++ {
			fmt.Fprintf(&sb, "  - %s\n", userPrompts[i])
		}
	}

	sb.WriteString("\n## 标准执行步骤\n")
	if len(trace.ToolChain) > 0 {
		fmt.Fprintf(&sb, "1. 按已验证工具链路推进：`%s`。\n", strings.Join(trace.ToolChain, "` → `"))
	} else {
		sb.WriteString("1. 先明确输入上下文与目标格式，避免未经核实直接假设。\n")
	}
	sb.WriteString("2. 对涉及外部连接器或本机文件修改的步骤，遵循最小权限与审批确认门，不绕过受控网关。\n")
	sb.WriteString("3. 按清晰结构化格式交付核心结论与下一步行动项。\n")

	if lastAssistant != "" {
		sb.WriteString("\n## 参考交付范例\n")
		sb.WriteString("> ")
		sb.WriteString(strings.ReplaceAll(oneLine(lastAssistant, 320), "\n", " "))
		sb.WriteString("\n")
	}

	sk, err := skStore.Save(skillID, sb.String())
	if err != nil {
		return sysmgr.Skill{}, err
	}
	s.invalidate()
	return sk, nil
}

// SolidifySessionAsFeed turns a session's topic into a recurring FeedSource in Data.Feeds.
func (s *Shell) SolidifySessionAsFeed(sessionID, schedulePreset string) (apps.FeedSource, error) {
	if s == nil || s.data == nil || s.data.Feeds == nil {
		return apps.FeedSource{}, errors.New("feeds store unavailable")
	}
	trace, err := s.BuildSanitizedSessionTrace(sessionID)
	if err != nil {
		return apps.FeedSource{}, err
	}
	var firstUser string
	for _, t := range trace.Turns {
		if t.Role == "user" && strings.TrimSpace(t.Text) != "" {
			firstUser = oneLine(t.Text, 120)
			break
		}
	}
	if firstUser == "" {
		return apps.FeedSource{}, errors.New(s.tr("当前会话暂无可转为动态监控的主题", "Current session has no topic to turn into a feed"))
	}
	name := strings.TrimSpace(trace.SessionTitle)
	if name == "" || name == "Main Chat" || name == "主聊天" {
		name = oneLine(firstUser, 28)
	}
	preset := strings.TrimSpace(schedulePreset)
	if preset == "" {
		preset = "daily_morning"
	}
	src, err := s.data.Feeds.AddSource(apps.NewFeedSource{
		Name:           name,
		Target:         firstUser,
		SchedulePreset: preset,
	})
	if err != nil {
		return apps.FeedSource{}, err
	}
	s.invalidate()
	return src, nil
}

func (s *Shell) solidifyActiveSessionSkillFromUI() {
	notify := func(msg string) {
		s.consoleToast(msg)
		if !s.IsConsoleVisible() {
			s.toast(msg)
		}
	}
	sk, err := s.SolidifySessionAsSkill(s.activeSessID())
	if err != nil {
		notify(err.Error())
		return
	}
	notify(fmt.Sprintf(s.tr("已固化为个人技能：%s (%s)", "Saved as personal skill: %s (%s)"), sk.Name, sk.ID))
}

func (s *Shell) solidifyActiveSessionFeedFromUI() {
	notify := func(msg string) {
		s.consoleToast(msg)
		if !s.IsConsoleVisible() {
			s.toast(msg)
		}
	}
	src, err := s.SolidifySessionAsFeed(s.activeSessID(), "daily_morning")
	if err != nil {
		notify(err.Error())
		return
	}
	notify(s.tr("已转为每日动态监控源：", "Converted to daily Feed source: ") + src.Name)
}

func (s *Shell) exportActiveSessionTraceFromUI() {
	notify := func(msg string) {
		s.consoleToast(msg)
		if !s.IsConsoleVisible() {
			s.toast(msg)
		}
	}
	outPath, err := s.ExportSanitizedSessionTrace(s.activeSessID(), "")
	if err != nil {
		notify(err.Error())
		return
	}
	s.copyText(outPath)
	notify(s.tr("已导出脱敏诊断 Trace（路径已复制）：", "Exported sanitized trace (path copied): ") + filepath.Base(outPath))
}
