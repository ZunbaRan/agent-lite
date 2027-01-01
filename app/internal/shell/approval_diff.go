package shell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

// ==================== FEATURE #15: INLINE-EDITABLE APPROVAL + HASH DIFF RE-APPROVAL + SECRET PRE-CHECK ====================
//
// Three cohesive approval safety mechanisms kept in a dedicated per-*Shell
// sync.Map (`approvalDiffExt(s)`):
//   1. Inline-Editable Approval Parameters (`1-038 Sim Human`): edit command,
//      path, recipient, subject, date, or body right inside the approval card
//      and apply mutated values directly back into `input` inside BeforeToolCall.
//   2. Content + Attachment SHA-256 Binding & Diff Re-Approval (`1-035 Grok Bot`):
//      if recipient, subject, body hash, or any disk attachment SHA-256 changes
//      after approval, invalidate the old approval and present a red-bordered
//      re-approval card highlighting ONLY the changed items at the top.
//   3. Local Secret / Sensitive-Field Pre-Check & Redact-Resume (`3-086 OnlyCat`):
//      detect API keys, tokens, private keys, and Chinese mobile / ID numbers
//      before outbound send/share, offering one-click "一键脱敏并原地重检放行".

// Type aliases keep mcpserver and shell types seamlessly interoperable.
type EditableConfirmField = mcpserver.EditableConfirmField
type ConfirmResponse = mcpserver.ConfirmResponse

// AttachmentDigest captures a file's exact on-disk SHA-256 digest and size.
type AttachmentDigest struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// OutboundApprovalSnapshot binds the exact approved target, subject, body hash,
// and attachment digests before an outbound send/share executes.
type OutboundApprovalSnapshot struct {
	Target      string                      `json:"target"`
	Subject     string                      `json:"subject"`
	BodyHash    string                      `json:"body_hash"`
	Attachments map[string]AttachmentDigest `json:"attachments,omitempty"`
}

// ApprovalDiffItem describes one concrete change detected between approval and send.
type ApprovalDiffItem struct {
	Field    string `json:"field"`
	Label    string `json:"label"`
	OldValue string `json:"old_value"`
	NewValue string `json:"new_value"`
	Kind     string `json:"kind"` // "changed" | "added" | "removed"
}

// SecretFinding describes one local secret or sensitive field match.
type SecretFinding struct {
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Source string `json:"source"`
	Match  string `json:"match"`
	Masked string `json:"masked"`
	Line   int    `json:"line,omitempty"`
}

type confirmCardExt struct {
	sessionID       string
	draftID         string
	fields          []EditableConfirmField
	diffs           []ApprovalDiffItem
	secrets         []SecretFinding
	scanFilePaths   []string
	recheckNote     string
	respCh          chan ConfirmResponse
	snapshotToBind  *OutboundApprovalSnapshot
	contentDigest   string
}

type approvalDiffState struct {
	mu          sync.Mutex
	snapshots   map[string]OutboundApprovalSnapshot
	confirmMeta map[*confirmCard]*confirmCardExt
}

var (
	approvalDiffExts sync.Map // *Shell -> *approvalDiffState

	reSecretPrivKeyBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reSecretPrivKeyHead  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	reSecretCNMobile     = regexp.MustCompile(`(?:^|[^0-9])(1[3-9]\d{9})(?:[^0-9]|$)`)
	reSecretCNIDCard     = regexp.MustCompile(`(?:^|[^0-9A-Za-z])([1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[0-9Xx])(?:[^0-9A-Za-z]|$)`)
)

func approvalDiffExt(s *Shell) *approvalDiffState {
	if s == nil {
		return &approvalDiffState{
			snapshots:   map[string]OutboundApprovalSnapshot{},
			confirmMeta: map[*confirmCard]*confirmCardExt{},
		}
	}
	if v, ok := approvalDiffExts.Load(s); ok {
		return v.(*approvalDiffState)
	}
	st := &approvalDiffState{
		snapshots:   map[string]OutboundApprovalSnapshot{},
		confirmMeta: map[*confirmCard]*confirmCardExt{},
	}
	actual, _ := approvalDiffExts.LoadOrStore(s, st)
	return actual.(*approvalDiffState)
}

func approvalSnapKey(sessionID, draftID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = mainSessionID
	}
	return sid + "\x00" + strings.TrimSpace(draftID)
}

// HashTextSHA256 computes a deterministic lowercase hex SHA-256 digest of text.
func HashTextSHA256(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// ComputeAttachmentDigest hashes a file on disk using SHA-256 and records its byte size.
func ComputeAttachmentDigest(filePath string) (AttachmentDigest, error) {
	clean := filepath.Clean(strings.TrimSpace(filePath))
	if clean == "" || clean == "." {
		return AttachmentDigest{}, fmt.Errorf("attachment path is empty")
	}
	raw, err := os.ReadFile(clean)
	if err != nil {
		return AttachmentDigest{}, err
	}
	sum := sha256.Sum256(raw)
	return AttachmentDigest{
		Path:   clean,
		SHA256: hex.EncodeToString(sum[:]),
		Size:   int64(len(raw)),
	}, nil
}

// BuildOutboundApprovalSnapshot hashes body text and every on-disk attachment path.
func BuildOutboundApprovalSnapshot(target, subject, body string, attachmentPaths []string) (OutboundApprovalSnapshot, error) {
	snap := OutboundApprovalSnapshot{
		Target:   strings.TrimSpace(target),
		Subject:  strings.TrimSpace(subject),
		BodyHash: HashTextSHA256(body),
	}
	if len(attachmentPaths) > 0 {
		snap.Attachments = make(map[string]AttachmentDigest, len(attachmentPaths))
		for _, p := range attachmentPaths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			dig, err := ComputeAttachmentDigest(p)
			if err != nil {
				return OutboundApprovalSnapshot{}, err
			}
			snap.Attachments[filepath.Base(dig.Path)] = dig
		}
	}
	return snap, nil
}

func cloneOutboundSnapshot(snap OutboundApprovalSnapshot) OutboundApprovalSnapshot {
	cp := OutboundApprovalSnapshot{
		Target:   strings.TrimSpace(snap.Target),
		Subject:  strings.TrimSpace(snap.Subject),
		BodyHash: strings.TrimSpace(snap.BodyHash),
	}
	if len(snap.Attachments) > 0 {
		cp.Attachments = make(map[string]AttachmentDigest, len(snap.Attachments))
		for k, v := range snap.Attachments {
			if v.Path != "" {
				v.Path = filepath.Clean(v.Path)
			}
			cp.Attachments[k] = v
		}
	}
	return cp
}

func snapshotOverallDigest(snap OutboundApprovalSnapshot) string {
	b, _ := json.Marshal(cloneOutboundSnapshot(snap))
	return HashTextSHA256(string(b))
}

func shortDigestLabel(h string, size int64) string {
	h = strings.TrimSpace(h)
	if len(h) > 12 {
		h = h[:12] + "…"
	}
	if size > 0 {
		return fmt.Sprintf("sha256:%s (%d B)", h, size)
	}
	if h == "" {
		return "(empty)"
	}
	return "sha256:" + h
}

// BindOutboundApproval records an approved content + attachment SHA-256 snapshot
// for (sessionID, draftID) and returns its composite SHA-256 digest.
func (s *Shell) BindOutboundApproval(sessionID, draftID string, snap OutboundApprovalSnapshot) string {
	cp := cloneOutboundSnapshot(snap)
	// Populate any missing SHA-256 hashes from disk paths on bind.
	for k, att := range cp.Attachments {
		if att.SHA256 == "" && att.Path != "" {
			if dig, err := ComputeAttachmentDigest(att.Path); err == nil {
				cp.Attachments[k] = dig
			}
		}
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	st.snapshots[approvalSnapKey(sessionID, draftID)] = cp
	st.mu.Unlock()
	return snapshotOverallDigest(cp)
}

// VerifyOutboundApprovalBeforeSend verifies live target, subject, body hash,
// and on-disk attachment SHA-256 digests against the bound approval snapshot.
// If anything changed, it invalidates the old approval immediately and returns
// ok=false with exact human-readable diffs.
func (s *Shell) VerifyOutboundApprovalBeforeSend(sessionID, draftID string, live OutboundApprovalSnapshot) (bool, []ApprovalDiffItem) {
	key := approvalSnapKey(sessionID, draftID)
	st := approvalDiffExt(s)
	st.mu.Lock()
	approved, exists := st.snapshots[key]
	st.mu.Unlock()

	if !exists {
		return false, []ApprovalDiffItem{{
			Field:    "approval",
			Label:    s.tr("审批凭证", "Approval"),
			OldValue: s.tr("无有效授权记录", "No active approval"),
			NewValue: s.tr("需重新确认", "Re-approval required"),
			Kind:     "changed",
		}}
	}

	cur := cloneOutboundSnapshot(live)
	var diffs []ApprovalDiffItem

	if approved.Target != cur.Target {
		diffs = append(diffs, ApprovalDiffItem{
			Field:    "target",
			Label:    s.tr("收件人 / 目标", "Recipient / Target"),
			OldValue: approved.Target,
			NewValue: cur.Target,
			Kind:     "changed",
		})
	}
	if approved.Subject != cur.Subject {
		diffs = append(diffs, ApprovalDiffItem{
			Field:    "subject",
			Label:    s.tr("主题 / 标题", "Subject"),
			OldValue: approved.Subject,
			NewValue: cur.Subject,
			Kind:     "changed",
		})
	}
	if approved.BodyHash != cur.BodyHash {
		diffs = append(diffs, ApprovalDiffItem{
			Field:    "body",
			Label:    s.tr("正文内容摘要", "Body Content"),
			OldValue: shortDigestLabel(approved.BodyHash, 0),
			NewValue: shortDigestLabel(cur.BodyHash, 0),
			Kind:     "changed",
		})
	}

	attKeySet := map[string]bool{}
	for k := range approved.Attachments {
		attKeySet[k] = true
	}
	for k := range cur.Attachments {
		attKeySet[k] = true
	}
	attKeys := make([]string, 0, len(attKeySet))
	for k := range attKeySet {
		attKeys = append(attKeys, k)
	}
	sort.Strings(attKeys)

	for _, k := range attKeys {
		oldAtt, hadOld := approved.Attachments[k]
		newAtt, hasNew := cur.Attachments[k]
		if hadOld && !hasNew {
			diffs = append(diffs, ApprovalDiffItem{
				Field:    "attachment:" + k,
				Label:    fmt.Sprintf(s.tr("附件 %s", "Attachment %s"), k),
				OldValue: shortDigestLabel(oldAtt.SHA256, oldAtt.Size),
				NewValue: s.tr("已移除", "Removed"),
				Kind:     "removed",
			})
			continue
		}
		if hasNew && newAtt.Path != "" {
			if diskDig, err := ComputeAttachmentDigest(newAtt.Path); err == nil {
				// Always detect live disk tampering even if caller passed an older digest struct.
				if newAtt.SHA256 == "" || (hadOld && newAtt.SHA256 == oldAtt.SHA256 && diskDig.SHA256 != oldAtt.SHA256) {
					newAtt = diskDig
				}
			}
		}
		if !hadOld && hasNew {
			diffs = append(diffs, ApprovalDiffItem{
				Field:    "attachment:" + k,
				Label:    fmt.Sprintf(s.tr("附件 %s", "Attachment %s"), k),
				OldValue: s.tr("原授权未包含", "Not in original approval"),
				NewValue: shortDigestLabel(newAtt.SHA256, newAtt.Size),
				Kind:     "added",
			})
			continue
		}
		if oldAtt.SHA256 != newAtt.SHA256 || (oldAtt.Size > 0 && newAtt.Size > 0 && oldAtt.Size != newAtt.Size) {
			diffs = append(diffs, ApprovalDiffItem{
				Field:    "attachment:" + k,
				Label:    fmt.Sprintf(s.tr("附件 %s（SHA-256 变更）", "Attachment %s (SHA-256 changed)"), k),
				OldValue: shortDigestLabel(oldAtt.SHA256, oldAtt.Size),
				NewValue: shortDigestLabel(newAtt.SHA256, newAtt.Size),
				Kind:     "changed",
			})
		}
	}

	if len(diffs) == 0 {
		return true, nil
	}

	// Invalidate stale approval immediately so it can never be reused silently.
	st.mu.Lock()
	delete(st.snapshots, key)
	st.mu.Unlock()
	return false, diffs
}

// RequestOutboundDiffReApproval surfaces a red-bordered re-approval confirm card
// showing ONLY the changed items highlighted at the top, and re-binds the new
// snapshot if the user re-approves.
func (s *Shell) RequestOutboundDiffReApproval(ctx context.Context, sessionID, draftID string, live OutboundApprovalSnapshot, diffs []ApprovalDiffItem) ConfirmResponse {
	items := make([]string, 0, len(diffs))
	for _, d := range diffs {
		items = append(items, fmt.Sprintf("%s: %s → %s", d.Label, d.OldValue, d.NewValue))
	}
	snapCopy := cloneOutboundSnapshot(live)
	resp := s.confirmForSessionExtended(ctx, sessionID, mcpserver.ConfirmRequest{
		Title:  s.tr("内容/附件已变更 · 需重新授权发送", "Content/Attachments Changed · Re-Approval Required"),
		Verb:   s.tr("确认变更并重新放行", "Re-Approve Changed Payload"),
		Items:  items,
		Detail: s.tr("检测到外发内容或磁盘附件与此前审批不一致，原授权已自动失效。", "Outbound payload or on-disk attachment diverged from approved digest; prior approval invalidated."),
	}, &confirmCardExt{
		sessionID:      sessionID,
		draftID:        draftID,
		diffs:          slices.Clone(diffs),
		snapshotToBind: &snapCopy,
	})
	if resp.Approved {
		resp.ContentDigest = s.BindOutboundApproval(sessionID, draftID, snapCopy)
	}
	return resp
}

// ==================== SECRET / SENSITIVE-FIELD PRE-CHECK (3-086) ====================

func maskSecretPreview(kind, raw string) string {
	raw = strings.TrimSpace(raw)
	switch kind {
	case "cn_mobile":
		if len(raw) == 11 {
			return raw[:3] + "****" + raw[7:]
		}
	case "cn_id_card":
		if len(raw) == 18 {
			return raw[:6] + "********" + raw[14:]
		}
	case "private_key":
		return "[REDACTED PRIVATE KEY]"
	}
	if len(raw) <= 8 {
		return "***REDACTED***"
	}
	return raw[:4] + "****" + raw[len(raw)-4:]
}

func lineNumberAt(text string, byteOffset int) int {
	if byteOffset <= 0 {
		return 1
	}
	if byteOffset > len(text) {
		byteOffset = len(text)
	}
	return strings.Count(text[:byteOffset], "\n") + 1
}

type secretScanRule struct {
	kind  string
	label string
	re    *regexp.Regexp
	group int // capture group containing the secret value (0 = full match)
}

var outboundSecretRules = []secretScanRule{
	{kind: "private_key", label: "Private Key Block", re: reSecretPrivKeyBlock, group: 0},
	{kind: "private_key", label: "Private Key Header", re: reSecretPrivKeyHead, group: 0},
	{kind: "api_key", label: "API Key (sk-...)", re: reSecretSk, group: 0},
	{kind: "github_token", label: "GitHub Token", re: reSecretGitHub, group: 0},
	{kind: "gitlab_token", label: "GitLab Token", re: reSecretGitLab, group: 0},
	{kind: "notion_token", label: "Notion Secret", re: reSecretNotion, group: 0},
	{kind: "slack_token", label: "Slack Token", re: reSecretSlack, group: 0},
	{kind: "linear_token", label: "Linear API Key", re: reSecretLinear, group: 0},
	{kind: "google_key", label: "Google API / OAuth Token", re: reSecretGoogle, group: 0},
	{kind: "bearer_token", label: "Bearer Token", re: reSecretBearer, group: 0},
	{kind: "webhook_key", label: "Webhook Key", re: reSecretWeComKey, group: 0},
	{kind: "basic_auth_url", label: "URL Credentials", re: reSecretBasicURL, group: 0},
	{kind: "secret_kv", label: "Secret Key/Password Assignment", re: reSecretKVQuoted, group: 2},
	{kind: "secret_kv", label: "Secret Env Assignment", re: reSecretKVPlain, group: 2},
	{kind: "cn_id_card", label: "中国身份证号 / CN ID", re: reSecretCNIDCard, group: 1},
	{kind: "cn_mobile", label: "中国手机号 / CN Mobile", re: reSecretCNMobile, group: 1},
}

func scanTextForSecrets(source, text string) []SecretFinding {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []SecretFinding
	seen := map[string]bool{}
	for _, rule := range outboundSecretRules {
		locs := rule.re.FindAllStringSubmatchIndex(text, -1)
		for _, loc := range locs {
			start, end := loc[0], loc[1]
			if rule.group > 0 && len(loc) >= (rule.group+1)*2 && loc[rule.group*2] >= 0 {
				start, end = loc[rule.group*2], loc[rule.group*2+1]
			}
			if start < 0 || end <= start || end > len(text) {
				continue
			}
			match := text[start:end]
			// Avoid matching already-redacted placeholders.
			if strings.Contains(match, "REDACTED") || strings.Contains(match, "****") {
				continue
			}
			dedupeKey := source + "\x00" + rule.kind + "\x00" + match
			if seen[dedupeKey] {
				continue
			}
			seen[dedupeKey] = true
			out = append(out, SecretFinding{
				Kind:   rule.kind,
				Label:  rule.label,
				Source: source,
				Match:  match,
				Masked: maskSecretPreview(rule.kind, match),
				Line:   lineNumberAt(text, start),
			})
		}
	}
	return out
}

// ScanOutboundSecrets scans outbound text and optional local file paths for
// API keys, GitHub/GitLab/Slack/Google tokens, private keys, and Chinese
// mobile / resident ID numbers.
func ScanOutboundSecrets(text string, filePaths []string) []SecretFinding {
	var findings []SecretFinding
	findings = append(findings, scanTextForSecrets("payload", text)...)
	for _, p := range filePaths {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." {
			continue
		}
		info, err := os.Stat(clean)
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > 2<<20 {
			continue
		}
		raw, err := os.ReadFile(clean)
		if err != nil || bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		findings = append(findings, scanTextForSecrets(clean, string(raw))...)
	}
	return findings
}

// RedactOutboundSecrets masks every secret or sensitive field detected by
// ScanOutboundSecrets so re-scanning the returned text yields zero findings.
func RedactOutboundSecrets(text string) string {
	if text == "" {
		return ""
	}
	out := reSecretPrivKeyBlock.ReplaceAllString(text, "[REDACTED PRIVATE KEY]")
	out = reSecretPrivKeyHead.ReplaceAllString(out, "[REDACTED PRIVATE KEY]")
	out = SanitizeTraceText(out)
	out = reSecretCNIDCard.ReplaceAllStringFunc(out, func(seg string) string {
		m := reSecretCNIDCard.FindStringSubmatch(seg)
		if len(m) < 2 {
			return seg
		}
		return strings.Replace(seg, m[1], maskSecretPreview("cn_id_card", m[1]), 1)
	})
	out = reSecretCNMobile.ReplaceAllStringFunc(out, func(seg string) string {
		m := reSecretCNMobile.FindStringSubmatch(seg)
		if len(m) < 2 {
			return seg
		}
		return strings.Replace(seg, m[1], maskSecretPreview("cn_mobile", m[1]), 1)
	})
	return out
}

// ==================== INLINE-EDITABLE CONFIRM CARD CORE (1-038) ====================

func extractEditableConfirmFields(toolName string, input map[string]any) []EditableConfirmField {
	if len(input) == 0 {
		return nil
	}
	type spec struct {
		keys  []string
		label string
	}
	ordered := []spec{
		{keys: []string{"command", "cmd", "script"}, label: "命令 / Command"},
		{keys: []string{"path", "file_path", "file", "target"}, label: "目标路径 / Path"},
		{keys: []string{"to", "recipient", "recipients", "channel", "peer", "url"}, label: "收件人 / Target"},
		{keys: []string{"subject", "title"}, label: "主题 / Subject"},
		{keys: []string{"date", "due", "when"}, label: "日期 / Date"},
		{keys: []string{"body", "content", "message", "text"}, label: "正文 / Content"},
	}
	var fields []EditableConfirmField
	used := map[string]bool{}
	for _, sp := range ordered {
		for _, k := range sp.keys {
			if used[k] {
				continue
			}
			raw, ok := input[k]
			if !ok {
				continue
			}
			str, ok := raw.(string)
			if !ok {
				continue
			}
			used[k] = true
			fields = append(fields, EditableConfirmField{
				Key:           k,
				Label:         sp.label,
				Value:         str,
				OriginalValue: str,
			})
			break
		}
	}
	_ = toolName
	return fields
}

func extractAttachmentPathsFromInput(input map[string]any) []string {
	if len(input) == 0 {
		return nil
	}
	var paths []string
	for _, k := range []string{"attachment", "file_path", "path", "file"} {
		if str, ok := input[k].(string); ok && strings.TrimSpace(str) != "" {
			if st, err := os.Stat(str); err == nil && !st.IsDir() {
				paths = append(paths, str)
			}
		}
	}
	for _, k := range []string{"attachments", "files"} {
		switch arr := input[k].(type) {
		case []string:
			for _, p := range arr {
				if strings.TrimSpace(p) != "" {
					paths = append(paths, p)
				}
			}
		case []any:
			for _, item := range arr {
				if p, ok := item.(string); ok && strings.TrimSpace(p) != "" {
					paths = append(paths, p)
				}
			}
		}
	}
	return paths
}

func applyConfirmEditedArgs(input map[string]any, edited map[string]string) {
	if input == nil || len(edited) == 0 {
		return
	}
	for k, v := range edited {
		input[k] = v
	}
}

func (s *Shell) getConfirmMeta(cf *confirmCard) *confirmCardExt {
	if cf == nil {
		return nil
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.confirmMeta[cf]
}

func (s *Shell) ensureConfirmMeta(cf *confirmCard) *confirmCardExt {
	if cf == nil {
		return nil
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	meta := st.confirmMeta[cf]
	if meta == nil {
		meta = &confirmCardExt{}
		if len(cf.req.EditableFields) > 0 {
			meta.fields = make([]EditableConfirmField, len(cf.req.EditableFields))
			for i, f := range cf.req.EditableFields {
				if f.OriginalValue == "" {
					f.OriginalValue = f.Value
				}
				meta.fields[i] = f
			}
		}
		st.confirmMeta[cf] = meta
	}
	return meta
}

func (s *Shell) confirmHasExtendedFeatures(cf *confirmCard) bool {
	if cf == nil {
		return false
	}
	if len(cf.req.EditableFields) > 0 {
		return true
	}
	meta := s.getConfirmMeta(cf)
	if meta == nil {
		return false
	}
	return len(meta.fields) > 0 || len(meta.diffs) > 0 || len(meta.secrets) > 0
}

// SetConfirmFieldValue updates an inline-editable field inside a pending confirm card.
func (s *Shell) SetConfirmFieldValue(cf *confirmCard, key, value string) bool {
	if cf == nil || cf.state != confirmPending {
		return false
	}
	meta := s.ensureConfirmMeta(cf)
	st := approvalDiffExt(s)
	st.mu.Lock()
	found := false
	for i := range meta.fields {
		if meta.fields[i].Key == key {
			meta.fields[i].Value = value
			found = true
			break
		}
	}
	for i := range cf.req.EditableFields {
		if cf.req.EditableFields[i].Key == key {
			cf.req.EditableFields[i].Value = value
			break
		}
	}
	st.mu.Unlock()
	if found {
		sigKey := fmt.Sprintf("cf-edit-%p-%s", cf, key)
		s.setStr(sigKey, nil, value)
		s.invalidate()
	}
	return found
}

// ConfirmHasEdits reports whether any editable field differs from its OriginalValue.
func (s *Shell) ConfirmHasEdits(cf *confirmCard) bool {
	meta := s.getConfirmMeta(cf)
	if meta == nil {
		return false
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, f := range meta.fields {
		if f.Value != f.OriginalValue {
			return true
		}
	}
	return false
}

// ConfirmEditedArgs returns all key/value pairs modified by the user (or all
// fields if includeUnchanged is true).
func (s *Shell) ConfirmEditedArgs(cf *confirmCard, includeUnchanged bool) map[string]string {
	meta := s.getConfirmMeta(cf)
	if meta == nil {
		return nil
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	out := map[string]string{}
	for _, f := range meta.fields {
		if includeUnchanged || f.Value != f.OriginalValue {
			out[f.Key] = f.Value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ConfirmSecretFindings returns the current secret findings attached to cf.
func (s *Shell) ConfirmSecretFindings(cf *confirmCard) []SecretFinding {
	meta := s.getConfirmMeta(cf)
	if meta == nil {
		return nil
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(meta.secrets)
}

// ConfirmDiffItems returns the diff re-approval items attached to cf.
func (s *Shell) ConfirmDiffItems(cf *confirmCard) []ApprovalDiffItem {
	meta := s.getConfirmMeta(cf)
	if meta == nil {
		return nil
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(meta.diffs)
}

// AttachConfirmSafetyInfo attaches outbound secret findings and/or diff items to
// a confirm card (used by both live confirmation builders and tests).
func (s *Shell) AttachConfirmSafetyInfo(cf *confirmCard, secrets []SecretFinding, diffs []ApprovalDiffItem, scanFiles []string) {
	if cf == nil {
		return
	}
	meta := s.ensureConfirmMeta(cf)
	st := approvalDiffExt(s)
	st.mu.Lock()
	meta.secrets = slices.Clone(secrets)
	meta.diffs = slices.Clone(diffs)
	meta.scanFilePaths = slices.Clone(scanFiles)
	st.mu.Unlock()
	s.invalidate()
}

// RedactAndRecheckConfirm implements the one-click "一键脱敏并原地重检放行" action:
// masks all matched secrets across editable fields & card detail, re-runs
// ScanOutboundSecrets, and immediately approves with redacted EditedArgs when
// zero findings remain.
func (s *Shell) RedactAndRecheckConfirm(cf *confirmCard) (remaining []SecretFinding, approved bool) {
	if cf == nil || cf.state != confirmPending {
		return nil, false
	}
	meta := s.ensureConfirmMeta(cf)
	st := approvalDiffExt(s)
	st.mu.Lock()
	var combined strings.Builder
	for i := range meta.fields {
		redacted := RedactOutboundSecrets(meta.fields[i].Value)
		meta.fields[i].Value = redacted
		if i < len(cf.req.EditableFields) && cf.req.EditableFields[i].Key == meta.fields[i].Key {
			cf.req.EditableFields[i].Value = redacted
		}
		combined.WriteString(redacted)
		combined.WriteByte('\n')
	}
	cf.req.Detail = RedactOutboundSecrets(cf.req.Detail)
	combined.WriteString(cf.req.Detail)
	combined.WriteByte('\n')
	for i := range cf.req.Items {
		cf.req.Items[i] = RedactOutboundSecrets(cf.req.Items[i])
		combined.WriteString(cf.req.Items[i])
		combined.WriteByte('\n')
	}
	scanFiles := slices.Clone(meta.scanFilePaths)
	st.mu.Unlock()

	// Sync input signals so any visible TextInput reflects redacted text immediately.
	for _, f := range meta.fields {
		s.setStr(fmt.Sprintf("cf-edit-%p-%s", cf, f.Key), nil, f.Value)
	}

	remaining = ScanOutboundSecrets(combined.String(), scanFiles)
	st.mu.Lock()
	meta.secrets = remaining
	if len(remaining) == 0 {
		meta.recheckNote = s.tr("✓ 已脱敏并通过本地重检，原地放行", "✓ Redacted & re-checked clean; resuming")
	} else {
		meta.recheckNote = fmt.Sprintf(s.tr("⚠ 仍有 %d 处本地文件敏感内容需手动处理", "⚠ %d secret(s) remain in attached disk files"), len(remaining))
	}
	st.mu.Unlock()

	if len(remaining) == 0 {
		s.answerConfirm(cf, true)
		if s.console.reviewConfirmID != 0 {
			s.console.reviewConfirmID = 0
		}
		if s.IsConsoleVisible() {
			s.consoleToast(s.tr("✓ 已一键脱敏并原地重检放行", "✓ Redacted & approved cleanly"))
		}
		return nil, true
	}
	s.invalidate()
	return remaining, false
}

// confirmForSessionWithResponse displays an approval card (optionally carrying
// inline editable fields, outbound secret warnings, or diff re-approval items)
// and returns the full ConfirmResponse including any user-edited arguments.
func (s *Shell) confirmForSessionWithResponse(ctx context.Context, sessionID string, req mcpserver.ConfirmRequest) ConfirmResponse {
	return s.confirmForSessionExtended(ctx, sessionID, req, nil)
}

func (s *Shell) confirmForSessionExtended(ctx context.Context, sessionID string, req mcpserver.ConfirmRequest, preset *confirmCardExt) ConfirmResponse {
	// Normalize original values on editable fields so edits are always detectable.
	if len(req.EditableFields) > 0 {
		fields := make([]EditableConfirmField, len(req.EditableFields))
		for i, f := range req.EditableFields {
			if f.OriginalValue == "" {
				f.OriginalValue = f.Value
			}
			fields[i] = f
		}
		req.EditableFields = fields
	}

	cc := &confirmCard{req: req, answer: make(chan bool, 1)}
	respCh := make(chan ConfirmResponse, 1)

	meta := &confirmCardExt{
		sessionID: sessionID,
		respCh:    respCh,
	}
	if preset != nil {
		meta.draftID = preset.draftID
		meta.diffs = slices.Clone(preset.diffs)
		meta.secrets = slices.Clone(preset.secrets)
		meta.scanFilePaths = slices.Clone(preset.scanFilePaths)
		meta.snapshotToBind = preset.snapshotToBind
	}
	if len(req.EditableFields) > 0 {
		meta.fields = slices.Clone(req.EditableFields)
	}

	st := approvalDiffExt(s)
	st.mu.Lock()
	st.confirmMeta[cc] = meta
	st.mu.Unlock()

	s.onMain(func() {
		activeID := s.sess.activeID
		if activeID == "" {
			activeID = mainSessionID
		}
		targetID := strings.TrimSpace(sessionID)
		if targetID == "" {
			targetID = activeID
		}
		cc.hook = s.traceHook("before_tool · confirm_gate", stWait, fmt.Sprintf("{\n  \"session\": %q,\n  \"title\": %q,\n  \"items\": %d\n}", targetID, req.Title, len(req.Items)))

		var msg *message
		if targetID == activeID {
			msg = s.addMsg(&message{role: roleCard, confirm: cc, done: true})
			s.notifyStreamBusyChange()
		} else {
			if s.sess.cache == nil {
				s.sess.cache = map[string]*cachedChatState{}
			}
			cst := s.sess.cache[targetID]
			if cst == nil {
				cst = &cachedChatState{}
				s.sess.cache[targetID] = cst
			}
			now := time.Now()
			if s.data != nil {
				now = s.data.Now()
			}
			msg = &message{id: s.nextMsgID(), role: roleCard, confirm: cc, done: true, createdAt: now}
			cst.msgs = append(cst.msgs, msg)
			sessTitle := targetID
			if rec := s.sessionByID(targetID); rec != nil {
				rec.Unread = true
				if strings.TrimSpace(rec.Title) != "" {
					sessTitle = rec.Title
				}
				s.saveSessions()
			}
			if s.IsConsoleVisible() {
				s.consoleToast(fmt.Sprintf(s.tr("会话「%s」等待权限确认，请在「需要我」查看", "Session %q awaits permission approval in My Attention"), sessTitle))
			}
			s.invalidate()
		}
		s.activitySyncConfirm()
		s.noteTaskApproval(targetID)

		body := strings.Join(req.Items, " · ")
		if body == "" {
			body = strings.TrimSpace(req.Detail)
		}
		if body == "" {
			body = s.tr("点击前往确认或拒绝该操作", "Click to approve or reject this action")
		}
		s.surfaceHITL(hitlNotice{
			ID:        fmt.Sprintf("confirm-%d", msg.id),
			Title:     s.tr("需要你的授权确认", "Confirmation Needed"),
			Subtitle:  req.Title,
			Body:      body,
			Group:     "hitl-confirm",
			MsgID:     msg.id,
			SessionID: targetID,
			PopLite:   true,
		})
	})

	select {
	case resp := <-respCh:
		return resp
	case ok := <-cc.answer:
		return s.buildConfirmResponse(cc, ok)
	case <-ctx.Done():
		s.onMain(func() {
			if cc.state == confirmPending {
				cc.state = confirmExpired
				cc.hook.finish(stErr, "no answer in 2 minutes")
				s.activitySyncConfirm()
				s.invalidate()
			}
		})
		return ConfirmResponse{Approved: false}
	}
}

func (s *Shell) buildConfirmResponse(cc *confirmCard, approved bool) ConfirmResponse {
	resp := ConfirmResponse{Approved: approved}
	if !approved {
		return resp
	}
	edited := s.ConfirmEditedArgs(cc, false)
	if len(edited) > 0 {
		resp.EditedArgs = edited
	}
	var digestSrc strings.Builder
	digestSrc.WriteString(cc.req.Title)
	digestSrc.WriteByte('\n')
	digestSrc.WriteString(cc.req.Detail)
	if meta := s.getConfirmMeta(cc); meta != nil {
		st := approvalDiffExt(s)
		st.mu.Lock()
		for _, f := range meta.fields {
			digestSrc.WriteByte('\n')
			digestSrc.WriteString(f.Key)
			digestSrc.WriteByte('=')
			digestSrc.WriteString(f.Value)
		}
		st.mu.Unlock()
	}
	resp.ContentDigest = HashTextSHA256(digestSrc.String())
	return resp
}

// notifyConfirmExtendedResponse is called from Shell.answerConfirm so any
// caller awaiting confirmForSessionWithResponse receives edited args + digest.
func (s *Shell) notifyConfirmExtendedResponse(cc *confirmCard, yes bool) {
	meta := s.getConfirmMeta(cc)
	if meta == nil || meta.respCh == nil {
		return
	}
	resp := s.buildConfirmResponse(cc, yes)
	select {
	case meta.respCh <- resp:
	default:
	}
}

// ==================== ENHANCED APPROVAL CARD UI ====================

// renderEnhancedConsoleConfirmCard renders an inline-editable / diff-reapproval /
// secret-precheck confirmation card directly inside the Console Chat & Workbench stream.
func (s *Shell) renderEnhancedConsoleConfirmCard(m *message, cf *confirmCard) {
	accent := s.consoleAccent()
	meta := s.ensureConfirmMeta(cf)
	diffs := s.ConfirmDiffItems(cf)
	secrets := s.ConfirmSecretFindings(cf)
	hasDiff := len(diffs) > 0
	hasSecrets := len(secrets) > 0
	hasEdits := s.ConfirmHasEdits(cf)

	borderCol := theme.Outline
	borderW := float32(1)
	if hasDiff {
		borderCol = theme.Tomato
		borderW = 1.5
	} else if hasSecrets {
		borderCol = theme.WaitFg
		borderW = 1.5
	}

	ui.Column().Key(fmt.Sprintf("ccf-%d", m.id)).Style(
		style.Width(style.Fill), style.Padding(14, 16), style.Radius(14), style.Gap(10),
		style.Background(theme.SurfaceLowest), style.BorderWidth(borderW), style.BorderColor(borderCol),
	).Children(func() {
		// 1. Diff Re-Approval Banner — ONLY changed items highlighted at the very top!
		if hasDiff {
			ui.Column().Key(fmt.Sprintf("ccf-diff-%d", m.id)).Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(6),
				style.Background(theme.ErrBg), style.BorderWidth(1), style.BorderColor(theme.Tomato.Alpha(0.55)),
			).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Icon(lucide.FileDiff()).Style(style.FontSize(13), style.TextColor(theme.TomatoD), style.NoShrink(true))
					ui.Text(s.tr("⚠ 内容/附件已变更 · 原授权已失效（仅列出变更项）", "⚠ Payload/Attachment Changed · Prior Approval Invalidated (Changed Items Only)")).Style(
						style.FontSize(12), style.FontWeight(600), style.TextColor(theme.TomatoD),
					)
				})
				for i, d := range diffs {
					ui.Row().Key(fmt.Sprintf("ccf-di-%d-%d", m.id, i)).Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(d.Label + ":").Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(d.OldValue).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
						ui.Text("→").Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.TomatoD))
						ui.Text(d.NewValue).Style(style.Font(mono), style.FontSize(11), style.FontWeight(600), style.TextColor(theme.TomatoD))
					})
				}
			})
		}

		// 2. Title & badge row
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			badgeTxt := s.tr("可编辑动作确认", "Editable Confirm")
			badgeBg, badgeFg := theme.WaitBg, theme.WaitFg
			if hasDiff {
				badgeTxt = s.tr("变更重审", "Diff Re-Approval")
				badgeBg, badgeFg = theme.ErrBg, theme.TomatoD
			} else if hasSecrets {
				badgeTxt = s.tr("敏感信息拦截", "Secret Pre-Check")
				badgeBg, badgeFg = theme.ErrBg, theme.TomatoD
			}
			ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(badgeBg)).Children(func() {
				ui.Text(badgeTxt).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(badgeFg))
			})
			ui.Text(cf.req.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		})

		// 3. Secret / Sensitive-Field Pre-Check Panel + One-Click Redact-Resume
		if hasSecrets {
			ui.Column().Key(fmt.Sprintf("ccf-sec-%d", m.id)).Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(6),
				style.Background(theme.WaitBg), style.BorderWidth(1), style.BorderColor(theme.WaitFg.Alpha(0.45)),
			).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Icon(lucide.ShieldCheck()).Style(style.FontSize(13), style.TextColor(theme.TomatoD), style.NoShrink(true))
					ui.Text(fmt.Sprintf(s.tr("🔒 检测到 %d 处敏感字段/密钥，建议脱敏后放行", "🔒 %d sensitive secret(s) detected before outbound send"), len(secrets))).Style(
						style.FontSize(12), style.FontWeight(600), style.TextColor(theme.TomatoD), style.Grow(1), style.MinWidth(0),
					)
				})
				for i, f := range secrets {
					ui.Row().Key(fmt.Sprintf("ccf-sf-%d-%d", m.id, i)).Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text("• " + f.Label).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(f.Masked).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.TomatoD))
						if f.Source != "" && f.Source != "payload" {
							ui.Text("(" + filepath.Base(f.Source) + ")").Style(style.FontSize(11), style.TextColor(theme.Ink3))
						}
					})
				}
				if cf.state == confirmPending {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						s.consolePrimaryBtn(fmt.Sprintf("cf-redact-%d", m.id), s.tr("一键脱敏并原地重检放行", "Redact & Re-Check to Resume"), func() {
							s.RedactAndRecheckConfirm(cf)
						})
					})
				}
			})
		}

		// 4. Inline Editable Parameters (Quiet-M3E consoleInputStyle)
		s.renderConfirmEditableFields(fmt.Sprintf("cf-%d", m.id), cf, meta)

		// 5. Action Row
		if cf.state == confirmPending {
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Align(style.Center), style.Wrap(true)).Children(func() {
				s.consoleQuietBtn(fmt.Sprintf("cf-no-%d", m.id), s.tr("暂不", "Later"), func() {
					s.answerConfirm(cf, false)
					s.consoleToast(s.tr("已暂不执行该动作", "Action skipped"))
				})
				s.consoleQuietBtn(fmt.Sprintf("cf-review-%d", m.id), s.tr("审阅并确认", "Review & Approve"), func() {
					s.console.reviewConfirmID = m.id
					s.invalidate()
				})
				approveLbl := strings.TrimSpace(cf.req.Verb)
				if approveLbl == "" {
					approveLbl = s.tr("允许执行", "Approve")
				}
				if hasEdits {
					approveLbl = s.tr("按修改后参数放行", "Approve with Edited Args")
				} else if hasDiff {
					approveLbl = s.tr("确认变更并重新放行", "Re-Approve Changed Payload")
				}
				s.consolePrimaryBtn(fmt.Sprintf("cf-approve-%d", m.id), approveLbl, func() {
					s.answerConfirm(cf, true)
					if hasEdits {
						s.consoleToast(s.tr("✓ 已按修改后参数放行", "✓ Approved with edited parameters"))
					} else {
						s.consoleToast(s.tr("✓ 已确认并允许执行", "✓ Action approved"))
					}
				})
			})
		} else {
			statusTxt := s.tr("✓ 已允许执行", "✓ Approved")
			statusFg := accent.Primary
			if cf.state == confirmNo {
				statusTxt = s.tr("× 已暂不执行", "× Skipped")
				statusFg = theme.Ink3
			}
			ui.Text(statusTxt).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(statusFg))
		}
	})
}

func (s *Shell) renderConfirmEditableFields(prefix string, cf *confirmCard, meta *confirmCardExt) {
	if meta == nil {
		return
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	fieldCount := len(meta.fields)
	fieldsSnap := slices.Clone(meta.fields)
	st.mu.Unlock()
	if fieldCount == 0 {
		return
	}
	accent := s.consoleAccent()
	ui.Column().Key(prefix+"-edit-fields").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		for i, f := range fieldsSnap {
			idx := i
			fieldKey := f.Key
			fieldLabel := f.Label
			if fieldLabel == "" {
				fieldLabel = fieldKey
			}
			modified := f.Value != f.OriginalValue
			sigKey := fmt.Sprintf("cf-edit-%p-%s", cf, fieldKey)
			valPtr := &meta.fields[idx].Value
			ui.Column().Key(fmt.Sprintf("%s-ef-%s", prefix, fieldKey)).Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Icon(lucide.Pencil()).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Text(fieldLabel).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
					if modified {
						ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(accent.Container)).Children(func() {
							ui.Text(s.tr("已修改", "Edited")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(accent.OnContainer))
						})
					}
				})
				s.bindInput(sigKey, valPtr, func(v string) {
					st.mu.Lock()
					if idx < len(meta.fields) {
						meta.fields[idx].Value = v
					}
					for j := range cf.req.EditableFields {
						if cf.req.EditableFields[j].Key == fieldKey {
							cf.req.EditableFields[j].Value = v
							break
						}
					}
					st.mu.Unlock()
					s.invalidate()
				}).Placeholder(fieldLabel).
					Key(fmt.Sprintf("%s-in-%s", prefix, fieldKey)).
					Label(fieldLabel).
					Style(s.consoleInputStyle(), style.Width(style.Fill), style.Font(mono))
			})
		}
	})
}
