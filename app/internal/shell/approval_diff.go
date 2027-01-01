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
// Raw plaintext secret values are never retained; only masked previews and
// location metadata are stored.
type SecretFinding struct {
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Source string `json:"source"`
	Field  string `json:"field,omitempty"`
	Masked string `json:"masked"`
	Line   int    `json:"line,omitempty"`
}

type confirmCardExt struct {
	sessionID      string
	draftID        string
	readOnlyArgs   bool
	fields         []EditableConfirmField
	execInput      map[string]any
	inputRedacted  bool
	diffs          []ApprovalDiffItem
	secrets        []SecretFinding
	scanFilePaths  []string
	recheckNote    string
	respCh         chan ConfirmResponse
	snapshotToBind *OutboundApprovalSnapshot
	contentDigest  string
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
			diskDig, err := ComputeAttachmentDigest(newAtt.Path)
			if err != nil {
				diffs = append(diffs, ApprovalDiffItem{
					Field:    "attachment:" + k,
					Label:    fmt.Sprintf(s.tr("附件 %s（文件不可读）", "Attachment %s (unreadable on disk)"), k),
					OldValue: shortDigestLabel(oldAtt.SHA256, oldAtt.Size),
					NewValue: s.tr("文件不可读或已移除", "Unreadable or missing on disk"),
					Kind:     "changed",
				})
				continue
			}
			// Always detect live disk tampering even if caller passed an older digest struct.
			if newAtt.SHA256 == "" || (hadOld && newAtt.SHA256 == oldAtt.SHA256 && diskDig.SHA256 != oldAtt.SHA256) {
				newAtt = diskDig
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

func scanTextForSecrets(source, field, text string) []SecretFinding {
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
			// Hash match for deduplication without ever retaining plaintext.
			dedupeKey := source + "\x00" + field + "\x00" + rule.kind + "\x00" + HashTextSHA256(match)
			if seen[dedupeKey] {
				continue
			}
			seen[dedupeKey] = true
			out = append(out, SecretFinding{
				Kind:   rule.kind,
				Label:  rule.label,
				Source: source,
				Field:  field,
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
	findings = append(findings, scanTextForSecrets("payload", "", text)...)
	findings = append(findings, scanFilesForSecrets(filePaths)...)
	return findings
}

func scanFilesForSecrets(filePaths []string) []SecretFinding {
	if len(filePaths) == 0 {
		return nil
	}
	var findings []SecretFinding
	seenPath := map[string]bool{}
	for _, p := range filePaths {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." || seenPath[clean] {
			continue
		}
		seenPath[clean] = true
		info, err := os.Stat(clean)
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > 2<<20 {
			continue
		}
		raw, err := os.ReadFile(clean)
		if err != nil || bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		findings = append(findings, scanTextForSecrets(clean, "", string(raw))...)
	}
	return findings
}

// ScanOutboundInputSecrets recursively walks every string leaf in input
// (nested maps, slices, objects like payload.message, html_body, edits[].newText)
// plus any referenced disk files and extraFilePaths, without relying on any
// truncated preview.
func ScanOutboundInputSecrets(input map[string]any, extraText string, extraFilePaths []string) []SecretFinding {
	var findings []SecretFinding
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch tv := v.(type) {
		case string:
			findings = append(findings, scanTextForSecrets("payload", path, tv)...)
		case map[string]any:
			keys := make([]string, 0, len(tv))
			for k := range tv {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				child := k
				if path != "" {
					child = path + "." + k
				}
				walk(child, tv[k])
			}
		case map[string]string:
			keys := make([]string, 0, len(tv))
			for k := range tv {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				child := k
				if path != "" {
					child = path + "." + k
				}
				walk(child, tv[k])
			}
		case []map[string]any:
			for i, item := range tv {
				walk(fmt.Sprintf("%s[%d]", path, i), item)
			}
		case []any:
			for i, item := range tv {
				walk(fmt.Sprintf("%s[%d]", path, i), item)
			}
		case []string:
			for i, item := range tv {
				walk(fmt.Sprintf("%s[%d]", path, i), item)
			}
		default:
			if v != nil {
				if b, err := json.Marshal(v); err == nil && len(b) > 2 {
					findings = append(findings, scanTextForSecrets("payload", path, string(b))...)
				}
			}
		}
	}
	if len(input) > 0 {
		walk("", input)
	} else if strings.TrimSpace(extraText) != "" {
		findings = append(findings, scanTextForSecrets("payload", "", extraText)...)
	}
	allPaths := append(extractAttachmentPathsFromInput(input), extraFilePaths...)
	findings = append(findings, scanFilesForSecrets(allPaths)...)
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
	// Loop replacement so adjacent CN ID / mobile numbers sharing a single
	// delimiter (e.g. "13812345678,13987654321") are all masked cleanly.
	for i := 0; i < 6; i++ {
		next := reSecretCNIDCard.ReplaceAllStringFunc(out, func(seg string) string {
			m := reSecretCNIDCard.FindStringSubmatch(seg)
			if len(m) < 2 {
				return seg
			}
			return strings.Replace(seg, m[1], maskSecretPreview("cn_id_card", m[1]), 1)
		})
		next = reSecretCNMobile.ReplaceAllStringFunc(next, func(seg string) string {
			m := reSecretCNMobile.FindStringSubmatch(seg)
			if len(m) < 2 {
				return seg
			}
			return strings.Replace(seg, m[1], maskSecretPreview("cn_mobile", m[1]), 1)
		})
		if next == out {
			break
		}
		out = next
	}
	return out
}

func deepCloneInputValue(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		return deepCloneInputMap(tv)
	case map[string]string:
		cp := make(map[string]string, len(tv))
		for k, val := range tv {
			cp[k] = val
		}
		return cp
	case []map[string]any:
		cp := make([]map[string]any, len(tv))
		for i, item := range tv {
			cp[i] = deepCloneInputMap(item)
		}
		return cp
	case []any:
		cp := make([]any, len(tv))
		for i, item := range tv {
			cp[i] = deepCloneInputValue(item)
		}
		return cp
	case []string:
		return slices.Clone(tv)
	default:
		return v
	}
}

func deepCloneInputMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	cp := make(map[string]any, len(input))
	for k, v := range input {
		cp[k] = deepCloneInputValue(v)
	}
	return cp
}

func redactInputValue(v any) (any, bool) {
	switch tv := v.(type) {
	case string:
		redacted := RedactOutboundSecrets(tv)
		return redacted, redacted != tv
	case map[string]any:
		changed := false
		for k, val := range tv {
			nv, ch := redactInputValue(val)
			if ch {
				tv[k] = nv
				changed = true
			}
		}
		return tv, changed
	case map[string]string:
		changed := false
		for k, val := range tv {
			nv := RedactOutboundSecrets(val)
			if nv != val {
				tv[k] = nv
				changed = true
			}
		}
		return tv, changed
	case []map[string]any:
		changed := false
		for i, item := range tv {
			nv, ch := redactInputValue(item)
			if ch {
				if m, ok := nv.(map[string]any); ok {
					tv[i] = m
				}
				changed = true
			}
		}
		return tv, changed
	case []any:
		changed := false
		for i, item := range tv {
			nv, ch := redactInputValue(item)
			if ch {
				tv[i] = nv
				changed = true
			}
		}
		return tv, changed
	case []string:
		changed := false
		for i, item := range tv {
			nv := RedactOutboundSecrets(item)
			if nv != item {
				tv[i] = nv
				changed = true
			}
		}
		return tv, changed
	default:
		return v, false
	}
}

func applyConfirmMutatedInput(dst, src map[string]any) {
	if dst == nil || len(src) == 0 {
		return
	}
	for k, v := range src {
		dst[k] = deepCloneInputValue(v)
	}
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
	return extractAttachmentPathsFromInputWithRoots(input, nil)
}

func extractAttachmentPathsFromInputWithRoots(input map[string]any, roots []string) []string {
	if len(input) == 0 {
		return nil
	}
	var paths []string
	seen := map[string]bool{}
	addIfFile := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		resolved := ""
		if filepath.IsAbs(p) {
			clean := filepath.Clean(p)
			if st, err := os.Stat(clean); err == nil && !st.IsDir() {
				resolved = clean
			}
		} else {
			for _, root := range roots {
				cand := filepath.Clean(filepath.Join(root, p))
				if st, err := os.Stat(cand); err == nil && !st.IsDir() {
					resolved = cand
					break
				}
			}
			if resolved == "" {
				clean := filepath.Clean(p)
				if st, err := os.Stat(clean); err == nil && !st.IsDir() {
					resolved = clean
				}
			}
		}
		if resolved != "" && !seen[resolved] {
			seen[resolved] = true
			paths = append(paths, resolved)
		}
	}
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(tv))
			for k := range tv {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				lk := strings.ToLower(strings.TrimSpace(k))
				val := tv[k]
				switch lk {
				case "attachment", "file_path", "path", "file":
					if str, ok := val.(string); ok {
						addIfFile(str)
					}
				case "attachments", "files":
					switch arr := val.(type) {
					case []string:
						for _, p := range arr {
							addIfFile(p)
						}
					case []any:
						for _, item := range arr {
							if p, ok := item.(string); ok {
								addIfFile(p)
							} else {
								walk(item)
							}
						}
					default:
						walk(val)
					}
				default:
					walk(val)
				}
			}
		case []map[string]any:
			for _, item := range tv {
				walk(item)
			}
		case []any:
			for _, item := range tv {
				walk(item)
			}
		}
	}
	walk(input)
	return paths
}

// extractRawAttachmentSpecs returns every declared attachment/file path from an
// outbound tool input (even if the path is relative or missing on disk) so
// outbound snapshot binding fails closed when a declared file cannot be hashed.
func extractRawAttachmentSpecs(toolName string, input map[string]any) []string {
	if len(input) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	base := normalizedToolName(toolName)
	if base == "send_file" || base == "send_media" {
		if p, ok := input["path"].(string); ok {
			add(p)
		}
		if p, ok := input["file_path"].(string); ok {
			add(p)
		}
		return out
	}
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(tv))
			for k := range tv {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				lk := strings.ToLower(strings.TrimSpace(k))
				val := tv[k]
				switch lk {
				case "attachment", "file_path", "file":
					if str, ok := val.(string); ok {
						add(str)
					}
				case "attachments", "files":
					switch arr := val.(type) {
					case []string:
						for _, p := range arr {
							add(p)
						}
					case []any:
						for _, item := range arr {
							if p, ok := item.(string); ok {
								add(p)
							} else {
								walk(item)
							}
						}
					default:
						walk(val)
					}
				default:
					walk(val)
				}
			}
		case []any:
			for _, item := range tv {
				walk(item)
			}
		}
	}
	walk(input)
	return out
}

func isOutboundSendTool(toolName string, input map[string]any) bool {
	base := normalizedToolName(toolName)
	switch base {
	case "send_file", "send_media":
		return true
	case "im_manage":
		act, _ := input["action"].(string)
		switch strings.ToLower(strings.TrimSpace(act)) {
		case "send", "share_collab":
			return true
		}
		return false
	case "im_liaison":
		act, _ := input["action"].(string)
		switch strings.ToLower(strings.TrimSpace(act)) {
		case "ask", "reply":
			return true
		}
		return false
	case "a2a_manage":
		act, _ := input["action"].(string)
		return strings.EqualFold(strings.TrimSpace(act), "send")
	case "connector_execute":
		act, _ := input["action_id"].(string)
		la := strings.ToLower(strings.TrimSpace(act))
		for _, tok := range []string{"send", "post", "reply", "mail", "email", "message", "upload", "share", "publish"} {
			if strings.Contains(la, tok) {
				return true
			}
		}
		return false
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(toolName)), "mcp__") {
		lt := strings.ToLower(strings.TrimSpace(toolName))
		for _, tok := range []string{"send", "mail", "email", "post", "share", "upload", "message", "reply", "publish"} {
			if strings.Contains(lt, tok) {
				return true
			}
		}
	}
	return false
}

func (s *Shell) outboundLookupRoots(sessionID string) []string {
	seen := map[string]bool{}
	var roots []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if !seen[p] {
			seen[p] = true
			roots = append(roots, p)
		}
	}
	if s != nil {
		add(s.ActiveWorkDirForSession(sessionID))
		for _, r := range s.AllowedRootsForSession(sessionID) {
			add(r)
		}
		if s.mem != nil {
			add(s.mem.Root())
		}
	}
	return roots
}

func resolveOutboundFilePath(roots []string, rawPath string) (string, error) {
	raw := strings.TrimSpace(rawPath)
	if raw == "" {
		return "", fmt.Errorf("attachment path is empty")
	}
	if filepath.IsAbs(raw) {
		clean := filepath.Clean(raw)
		if fi, err := os.Stat(clean); err == nil && !fi.IsDir() {
			return clean, nil
		}
		return "", fmt.Errorf("attachment %q not found or unreadable", clean)
	}
	for _, root := range roots {
		cand := filepath.Clean(filepath.Join(root, raw))
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand, nil
		}
	}
	if fi, err := os.Stat(filepath.Clean(raw)); err == nil && !fi.IsDir() {
		if abs, err := filepath.Abs(raw); err == nil {
			return filepath.Clean(abs), nil
		}
		return filepath.Clean(raw), nil
	}
	return "", fmt.Errorf("attachment %q could not be resolved on disk", raw)
}

func outboundDraftKeyForSend(toolName, resolvedPath, artifactID, target, subject string) string {
	base := normalizedToolName(toolName)
	if base == "" {
		base = strings.ToLower(strings.TrimSpace(toolName))
	}
	if base == "send_file" || base == "send_media" {
		if strings.TrimSpace(resolvedPath) != "" {
			return base + ":path:" + filepath.Clean(strings.TrimSpace(resolvedPath))
		}
		if strings.TrimSpace(artifactID) != "" {
			return base + ":artifact:" + strings.TrimSpace(artifactID)
		}
		return base
	}
	return fmt.Sprintf("%s:%s:%s", base, strings.TrimSpace(target), strings.TrimSpace(subject))
}

func extractInputStringFirst(input map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if params, ok := input["params"].(map[string]any); ok {
		for _, k := range keys {
			if v, ok := params[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// BindOutboundToolApproval hashes an approved outbound tool call's payload
// and disk attachments and binds the snapshot for pre-send verification.
// Fails closed if any declared attachment cannot be resolved or hashed.
func (s *Shell) BindOutboundToolApproval(sessionID, toolName string, input map[string]any) (string, error) {
	if s == nil || !isOutboundSendTool(toolName, input) {
		return "", nil
	}
	roots := s.outboundLookupRoots(sessionID)
	rawSpecs := extractRawAttachmentSpecs(toolName, input)
	resolved := make([]string, 0, len(rawSpecs))
	for _, spec := range rawSpecs {
		p, err := resolveOutboundFilePath(roots, spec)
		if err != nil {
			return "", err
		}
		resolved = append(resolved, p)
	}
	base := normalizedToolName(toolName)
	var target, subject, body string
	artifactID := extractInputStringFirst(input, "artifact_id")
	if base == "send_file" || base == "send_media" {
		target = artifactID
		subject = ""
		body = extractInputStringFirst(input, "caption")
	} else {
		target = extractInputStringFirst(input, "to", "recipient", "recipients", "target", "channel", "peer", "conv_id", "url", "artifact_id")
		subject = extractInputStringFirst(input, "subject", "title", "action_id")
		body = extractInputStringFirst(input, "caption", "body", "content", "message", "text")
		if body == "" && len(input) > 0 {
			if b, err := json.Marshal(input); err == nil {
				body = string(b)
			}
		}
	}
	snap, err := BuildOutboundApprovalSnapshot(target, subject, body, resolved)
	if err != nil {
		return "", err
	}
	firstResolved := ""
	if len(resolved) > 0 {
		firstResolved = resolved[0]
	}
	draftID := outboundDraftKeyForSend(toolName, firstResolved, artifactID, target, subject)
	return s.BindOutboundApproval(sessionID, draftID, snap), nil
}

func (s *Shell) hasOutboundApproval(sessionID, draftID string) bool {
	if s == nil {
		return false
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	_, ok := st.snapshots[approvalSnapKey(sessionID, draftID)]
	st.mu.Unlock()
	return ok
}

// VerifyOutboundSendForMCP is wired onto mcpserver.Server via
// SetOutboundSendVerifier and runs immediately before send_file / send_media
// reads or sends file bytes. When an outbound approval snapshot is bound for
// this delivery, it verifies live target/body/SHA-256 digests and triggers
// RequestOutboundDiffReApproval on any mismatch (failing closed if declined or
// unreadable).
func (s *Shell) VerifyOutboundSendForMCP(ctx context.Context, req mcpserver.OutboundSendVerifyRequest) error {
	if s == nil {
		return nil
	}
	sid := strings.TrimSpace(req.SessionID)
	if sid == "" {
		sid = s.activeSessID()
	}
	resolvedPath := strings.TrimSpace(req.FilePath)
	if resolvedPath == "" && strings.TrimSpace(req.RawPath) != "" {
		if p, err := resolveOutboundFilePath(s.outboundLookupRoots(sid), req.RawPath); err == nil {
			resolvedPath = p
		}
	}
	draftID := outboundDraftKeyForSend(req.ToolName, resolvedPath, req.ArtifactID, "", "")
	if !s.hasOutboundApproval(sid, draftID) {
		return nil
	}

	var atts []string
	if resolvedPath != "" {
		atts = []string{resolvedPath}
	}
	target := strings.TrimSpace(req.ArtifactID)
	body := strings.TrimSpace(req.Caption)
	liveSnap, err := BuildOutboundApprovalSnapshot(target, "", body, atts)
	if err != nil {
		return fmt.Errorf("outbound pre-send verification failed closed: cannot hash attachment: %w", err)
	}
	ok, diffs := s.VerifyOutboundApprovalBeforeSend(sid, draftID, liveSnap)
	if ok {
		return nil
	}
	if s.panel != nil || s.IsConsoleVisible() {
		reappCtx := ctx
		if reappCtx == nil {
			var cancel context.CancelFunc
			reappCtx, cancel = context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
		}
		resp := s.RequestOutboundDiffReApproval(reappCtx, sid, draftID, liveSnap, diffs)
		if !resp.Approved {
			return fmt.Errorf("outbound %s blocked: file/content changed after approval and re-approval was declined", req.ToolName)
		}
		// Re-verify live disk SHA-256 right after re-approval in case the file
		// mutated again while waiting for the user.
		liveAfter, err := BuildOutboundApprovalSnapshot(target, "", body, atts)
		if err != nil {
			return fmt.Errorf("outbound pre-send verification failed closed after re-approval: %w", err)
		}
		if okAfter, _ := s.VerifyOutboundApprovalBeforeSend(sid, draftID, liveAfter); !okAfter {
			return fmt.Errorf("outbound %s blocked: file changed again during re-approval", req.ToolName)
		}
		return nil
	}
	return fmt.Errorf("outbound %s blocked: payload/attachment changed after approval (%d diff(s))", req.ToolName, len(diffs))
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
	if cf == nil || cf.state != confirmPending {
		return nil
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	meta := st.confirmMeta[cf]
	if meta == nil {
		meta = &confirmCardExt{
			readOnlyArgs: cf.req.ReadOnlyArgs,
		}
		if !cf.req.ReadOnlyArgs && len(cf.req.EditableFields) > 0 {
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

func (s *Shell) cleanupConfirmMeta(cf *confirmCard) {
	if cf == nil {
		return
	}
	st := approvalDiffExt(s)
	st.mu.Lock()
	meta, ok := st.confirmMeta[cf]
	var sigKeys []string
	if ok && meta != nil {
		for _, f := range meta.fields {
			sigKeys = append(sigKeys, fmt.Sprintf("cf-edit-%p-%s", cf, f.Key))
		}
		delete(st.confirmMeta, cf)
	}
	st.mu.Unlock()
	if len(sigKeys) > 0 && s != nil {
		s.onMainNoInv(func() {
			for _, k := range sigKeys {
				delete(s.strSigs, k)
			}
		})
	}
}

func (s *Shell) cleanupApprovalDiffState() {
	if s == nil {
		return
	}
	approvalDiffExts.Delete(s)
}

func (s *Shell) confirmHasExtendedFeatures(cf *confirmCard) bool {
	if cf == nil {
		return false
	}
	if !cf.req.ReadOnlyArgs && len(cf.req.EditableFields) > 0 {
		return true
	}
	meta := s.getConfirmMeta(cf)
	if meta == nil {
		return false
	}
	return (!cf.req.ReadOnlyArgs && len(meta.fields) > 0) || len(meta.diffs) > 0 || len(meta.secrets) > 0
}

// SetConfirmFieldValue updates an inline-editable field inside a pending confirm card.
func (s *Shell) SetConfirmFieldValue(cf *confirmCard, key, value string) bool {
	if cf == nil || cf.state != confirmPending || cf.req.ReadOnlyArgs {
		return false
	}
	meta := s.ensureConfirmMeta(cf)
	st := approvalDiffExt(s)
	st.mu.Lock()
	if meta.readOnlyArgs {
		st.mu.Unlock()
		return false
	}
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
	if found && meta.execInput != nil {
		meta.execInput[key] = value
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
// recursively redacts every string leaf in the bound execution payload + editable
// fields & card detail, re-scans BOTH the entire mutated execution input AND any
// attached disk files, and approves ONLY when zero findings remain.
func (s *Shell) RedactAndRecheckConfirm(cf *confirmCard) (remaining []SecretFinding, approved bool) {
	if cf == nil || cf.state != confirmPending {
		return nil, false
	}
	meta := s.ensureConfirmMeta(cf)
	st := approvalDiffExt(s)
	st.mu.Lock()
	if cf.req.ReadOnlyArgs || meta.readOnlyArgs {
		cur := slices.Clone(meta.secrets)
		meta.recheckNote = s.tr(
			"⚠ 外部 ACP 代理不支持修改或就地脱敏参数，请拒绝执行并在清理敏感信息后重试",
			"⚠ External ACP agents cannot accept redacted/edited args; decline and retry after removing secrets",
		)
		st.mu.Unlock()
		s.invalidate()
		return cur, false
	}
	if meta.execInput == nil && len(meta.fields) == 0 {
		cur := slices.Clone(meta.secrets)
		meta.recheckNote = s.tr(
			"⚠ 检测到无法自动改写的敏感字段，请拒绝或手动清理后再执行",
			"⚠ Secret lives in an unrewritable payload; decline or clean up manually before executing",
		)
		st.mu.Unlock()
		s.invalidate()
		return cur, false
	}

	var combined strings.Builder
	for i := range meta.fields {
		redacted := RedactOutboundSecrets(meta.fields[i].Value)
		meta.fields[i].Value = redacted
		if i < len(cf.req.EditableFields) && cf.req.EditableFields[i].Key == meta.fields[i].Key {
			cf.req.EditableFields[i].Value = redacted
		}
		if meta.execInput != nil {
			meta.execInput[meta.fields[i].Key] = redacted
		}
		combined.WriteString(redacted)
		combined.WriteByte('\n')
	}
	if meta.execInput != nil {
		redactInputValue(meta.execInput)
		meta.inputRedacted = true
	}
	cf.req.Detail = RedactOutboundSecrets(cf.req.Detail)
	combined.WriteString(cf.req.Detail)
	combined.WriteByte('\n')
	for i := range cf.req.Items {
		cf.req.Items[i] = RedactOutboundSecrets(cf.req.Items[i])
		combined.WriteString(cf.req.Items[i])
		combined.WriteByte('\n')
	}
	fieldsSnap := slices.Clone(meta.fields)
	execClone := deepCloneInputMap(meta.execInput)
	scanFiles := slices.Clone(meta.scanFilePaths)
	st.mu.Unlock()

	// Sync input signals so any visible TextInput/TextArea reflects redacted text immediately.
	for _, f := range fieldsSnap {
		s.setStr(fmt.Sprintf("cf-edit-%p-%s", cf, f.Key), nil, f.Value)
	}

	if execClone != nil {
		remaining = ScanOutboundInputSecrets(execClone, "", scanFiles)
		// JSON backstop catches any secret inside non-string/custom unrewritable types.
		if b, err := json.Marshal(execClone); err == nil && len(b) > 2 {
			if jsonRem := scanTextForSecrets("payload", "unrewritable", string(b)); len(jsonRem) > 0 {
				if len(remaining) == 0 {
					remaining = jsonRem
				}
			}
		}
	} else {
		remaining = ScanOutboundSecrets(combined.String(), scanFiles)
	}

	st.mu.Lock()
	meta.secrets = remaining
	if len(remaining) == 0 {
		meta.recheckNote = s.tr("✓ 已脱敏并通过本地重检，原地放行", "✓ Redacted & re-checked clean; resuming")
	} else {
		var locs []string
		seenLoc := map[string]bool{}
		for _, r := range remaining {
			loc := r.Field
			if r.Source != "" && r.Source != "payload" {
				loc = filepath.Base(r.Source)
			}
			if loc == "" {
				loc = r.Label
			}
			if !seenLoc[loc] {
				seenLoc[loc] = true
				locs = append(locs, loc)
			}
		}
		meta.recheckNote = fmt.Sprintf(
			s.tr("⚠ 仍有 %d 处敏感内容无法自动脱敏（位置：%s），请手动处理或拒绝执行", "⚠ %d secret(s) remain (%s); resolve manually or decline"),
			len(remaining), strings.Join(locs, ", "),
		)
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
	// Read-only transports (external ACP) must never expose editable fields.
	if req.ReadOnlyArgs {
		req.EditableFields = nil
	} else if len(req.EditableFields) > 0 {
		// Normalize original values on editable fields so edits are always detectable.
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
		sessionID:    sessionID,
		readOnlyArgs: req.ReadOnlyArgs,
		respCh:       respCh,
	}
	if preset != nil {
		meta.draftID = preset.draftID
		meta.readOnlyArgs = meta.readOnlyArgs || preset.readOnlyArgs
		meta.diffs = slices.Clone(preset.diffs)
		meta.secrets = slices.Clone(preset.secrets)
		meta.scanFilePaths = slices.Clone(preset.scanFilePaths)
		meta.snapshotToBind = preset.snapshotToBind
		if !meta.readOnlyArgs && preset.execInput != nil {
			meta.execInput = deepCloneInputMap(preset.execInput)
		}
	}
	if !meta.readOnlyArgs && len(req.EditableFields) > 0 {
		meta.fields = slices.Clone(req.EditableFields)
	}

	st := approvalDiffExt(s)
	st.mu.Lock()
	st.confirmMeta[cc] = meta
	st.mu.Unlock()
	defer s.cleanupConfirmMeta(cc)

	hasSecrets := len(meta.secrets) > 0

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
		subtitle := req.Title
		if hasSecrets || len(ScanOutboundSecrets(body+"\n"+subtitle, nil)) > 0 {
			body = s.tr("检测到敏感凭证，请回到应用内查看并脱敏审批", "Sensitive credential detected; review and redact inside Agent Lite")
			subtitle = RedactOutboundSecrets(subtitle)
		}
		if ctx.Err() == nil && cc.state == confirmPending {
			s.surfaceHITL(hitlNotice{
				ID:        fmt.Sprintf("confirm-%d", msg.id),
				Title:     s.tr("需要你的授权确认", "Confirmation Needed"),
				Subtitle:  subtitle,
				Body:      body,
				Group:     "hitl-confirm",
				MsgID:     msg.id,
				SessionID: targetID,
				PopLite:   true,
			})
		}
	})

	select {
	case resp := <-respCh:
		return resp
	case ok := <-cc.answer:
		select {
		case resp := <-respCh:
			return resp
		default:
			return s.buildConfirmResponse(cc, ok)
		}
	case <-ctx.Done():
		s.onMain(func() {
			if cc.state == confirmPending {
				cc.state = confirmExpired
				cc.hook.finish(stErr, "no answer in 2 minutes")
				s.activitySyncConfirm()
				s.invalidate()
			}
			s.cleanupConfirmMeta(cc)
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
		if meta.inputRedacted && meta.execInput != nil {
			resp.MutatedInput = deepCloneInputMap(meta.execInput)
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
	if meta == nil {
		return
	}
	if meta.respCh == nil {
		s.cleanupConfirmMeta(cc)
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
			if cf.req.ReadOnlyArgs {
				badgeTxt = s.tr("外部代理确认", "External Agent Confirm")
			}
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
			var recheckNote string
			if meta != nil {
				st := approvalDiffExt(s)
				st.mu.Lock()
				recheckNote = meta.recheckNote
				st.mu.Unlock()
			}
			ui.Column().Key(fmt.Sprintf("ccf-sec-%d", m.id)).Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(6),
				style.Background(theme.WaitBg), style.BorderWidth(1), style.BorderColor(theme.WaitFg.Alpha(0.45)),
			).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Icon(lucide.ShieldCheck()).Style(style.FontSize(13), style.TextColor(theme.TomatoD), style.NoShrink(true))
					secHeader := fmt.Sprintf(s.tr("🔒 检测到 %d 处敏感字段/密钥，建议脱敏后放行", "🔒 %d sensitive secret(s) detected before outbound send"), len(secrets))
					if cf.req.ReadOnlyArgs {
						secHeader = fmt.Sprintf(s.tr("🔒 检测到 %d 处敏感字段/密钥（外部代理不支持改写参数，建议拒绝）", "🔒 %d sensitive secret(s) detected (external agent args are read-only; decline recommended)"), len(secrets))
					}
					ui.Text(secHeader).Style(
						style.FontSize(12), style.FontWeight(600), style.TextColor(theme.TomatoD), style.Grow(1), style.MinWidth(0),
					)
				})
				for i, f := range secrets {
					ui.Row().Key(fmt.Sprintf("ccf-sf-%d-%d", m.id, i)).Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text("• " + f.Label).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(f.Masked).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.TomatoD))
						if f.Field != "" {
							ui.Text("(" + f.Field + ")").Style(style.FontSize(11), style.TextColor(theme.Ink3))
						} else if f.Source != "" && f.Source != "payload" {
							ui.Text("(" + filepath.Base(f.Source) + ")").Style(style.FontSize(11), style.TextColor(theme.Ink3))
						}
					})
				}
				if recheckNote != "" {
					ui.Text(recheckNote).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.TomatoD))
				}
				if cf.state == confirmPending && !cf.req.ReadOnlyArgs {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						s.consolePrimaryBtn(fmt.Sprintf("cf-redact-%d", m.id), s.tr("一键脱敏并原地重检放行", "Redact & Re-Check to Resume"), func() {
							s.RedactAndRecheckConfirm(cf)
						})
					})
				}
			})
		}

		// 4. Inline Editable Parameters (Quiet-M3E consoleInputStyle; skipped for read-only ACP calls)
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

func isMultilineConfirmField(f EditableConfirmField) bool {
	if strings.Contains(f.Value, "\n") || strings.Contains(f.OriginalValue, "\n") {
		return true
	}
	if len([]rune(f.Value)) > 80 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(f.Key)) {
	case "command", "cmd", "script", "body", "content", "message", "text":
		return true
	}
	return false
}

func (s *Shell) renderConfirmEditableFields(prefix string, cf *confirmCard, meta *confirmCardExt) {
	if meta == nil || cf == nil || cf.req.ReadOnlyArgs || meta.readOnlyArgs {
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
			onEdit := func(v string) {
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
				if meta.execInput != nil {
					meta.execInput[fieldKey] = v
				}
				st.mu.Unlock()
				s.invalidate()
			}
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
				if isMultilineConfirmField(f) {
					s.bindArea(sigKey, valPtr, onEdit).
						Lines(2, 6).
						Placeholder(fieldLabel).
						Key(fmt.Sprintf("%s-in-%s", prefix, fieldKey)).
						Label(fieldLabel).
						Style(s.consoleInputStyle(), style.Width(style.Fill), style.Font(mono), style.LineHeight(1.45))
				} else {
					s.bindInput(sigKey, valPtr, onEdit).
						Placeholder(fieldLabel).
						Key(fmt.Sprintf("%s-in-%s", prefix, fieldKey)).
						Label(fieldLabel).
						Style(s.consoleInputStyle(), style.Width(style.Fill), style.Font(mono))
				}
			})
		}
	})
}
