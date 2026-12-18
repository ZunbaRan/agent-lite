package sysmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Additional Connector lifecycle status for permanent OAuth grant revocation /
// incremental scope requirements (never auto-replays write mutations).
const (
	ConnReauthRequired ConnectorStatus = "reauthorization_required"
)

// ConnectorActionPolicy defines the 3-tier per-action product boundary
// decoupled from underlying OAuth scopes: Allow / Ask / Deny.
type ConnectorActionPolicy string

const (
	ActionAllow ConnectorActionPolicy = "allow" // execute directly within quota
	ActionAsk   ConnectorActionPolicy = "ask"   // prompt user approval card before running
	ActionDeny  ConnectorActionPolicy = "deny"  // hard block regardless of OAuth scope
)

// ConnectorAction declares one bounded capability inside a Connector's manifest.
// Any command/method not declared in Actions does not exist at the product boundary.
type ConnectorAction struct {
	ID            string                `json:"id"`                       // e.g. "docs.read", "docs.edit_shared"
	Group         string                `json:"group"`                    // "read" | "write" | "admin"
	Title         string                `json:"title"`                    // human-readable action label
	Description   string                `json:"description,omitempty"`    // exact scope & parameter constraints
	CLIPath       string                `json:"cli_path,omitempty"`       // controlled execution subcommand
	DefaultPolicy ConnectorActionPolicy `json:"default_policy"`           // manifest default when read_write
	ConfirmLabel  string                `json:"confirm_label,omitempty"`  // custom approval button text
	RejectLabel   string                `json:"reject_label,omitempty"`   // custom reject button text
}

// ConnectorQuota enforces dual-layer request rate limits per Connector.
type ConnectorQuota struct {
	PerMinute int  `json:"per_minute"` // max requests per 60s window (0 = unlimited)
	Burst     int  `json:"burst"`      // burst allowance
	PerDay    int  `json:"per_day"`    // max requests per 24h window (0 = unlimited)
	Enforce   bool `json:"enforce"`    // true = fail fast with connector_rate_limited; false = count only
}

// ConnectorPreapproval binds a one-off or scheduled task preapproval strictly to
// an exact (ActionID, ParamHash) pair; changing parameters invalidates coverage.
type ConnectorPreapproval struct {
	ActionID     string    `json:"action_id"`
	ParamHash    string    `json:"param_hash"`
	ParamSummary string    `json:"param_summary,omitempty"`
	GrantedBy    string    `json:"granted_by"`
	CreatedAt    time.Time `json:"created_at"`
}

// ConnectorEvalRequest describes an attempted action invocation against a Connector.
type ConnectorEvalRequest struct {
	ConnectorID  string
	ActionID     string
	ParamSummary string
	IsBackground bool   // true when called from cron / check_script / unattended background worker
	ApprovedBy   string // non-empty when user explicitly approved the Ask card for this attempt
}

// ConnectorEvalResult is the deterministic policy, lifecycle, and quota verdict.
type ConnectorEvalResult struct {
	Allowed            bool                  `json:"allowed"`
	Decision           ConnectorActionPolicy `json:"decision"` // "allow" | "ask" | "deny"
	ErrorCode          string                `json:"error_code,omitempty"`
	Reason             string                `json:"reason,omitempty"`
	ConfirmLabel       string                `json:"confirm_label,omitempty"`
	RejectLabel        string                `json:"reject_label,omitempty"`
	RetryAfterSeconds  int                   `json:"retry_after_seconds,omitempty"`
	TerminalForAttempt bool                  `json:"terminal_for_attempt,omitempty"`
	ConnectURL         string                `json:"connect_url,omitempty"`
	AutoReplayWrite    bool                  `json:"auto_replay_write"`
}

// CustomConnectorSpec defines a user- or agent-packaged custom Connector (`custom.<slug>`)
// backed by Vault surrogate credentials and an immutable HTTPS host allowlist.
type CustomConnectorSpec struct {
	Slug         string            `json:"slug"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	AuthKind     string            `json:"auth_kind"`     // ONLY "api_key" or "oauth"
	AllowedHosts []string          `json:"allowed_hosts"` // bare HTTPS domain names only (no IP literals)
	SecretRef    string            `json:"secret_ref,omitempty"`
	Actions      []ConnectorAction `json:"actions,omitempty"`
	DocMarkdown  string            `json:"doc_markdown,omitempty"`
}

// HashConnectorParams produces a stable SHA-256 digest of normalized action parameters.
func HashConnectorParams(paramSummary string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(paramSummary)))
	return hex.EncodeToString(sum[:16])
}

// NormalizeActionPolicy normalizes raw policy strings into allow/ask/deny.
func NormalizeActionPolicy(raw string) (ConnectorActionPolicy, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "allow":
		return ActionAllow, nil
	case "ask":
		return ActionAsk, nil
	case "deny":
		return ActionDeny, nil
	default:
		return "", fmt.Errorf("invalid action policy %q (expected allow, ask, or deny)", raw)
	}
}

// EffectiveActionPolicy resolves the active policy for action act on Connector conn:
//   - If conn.ActionPolicies has an explicit per-action override, it wins UNLESS
//     conn.Permission == PermReadOnly and act.Group != "read" (read-only mode forces
//     all non-read actions to Deny without requiring a read-only OAuth scope).
//   - Otherwise falls back to act.DefaultPolicy (with PermReadOnly clamping writes to Deny).
func (conn Connector) EffectiveActionPolicy(act ConnectorAction) ConnectorActionPolicy {
	isWrite := !strings.EqualFold(strings.TrimSpace(act.Group), "read")
	if conn.Permission == PermReadOnly && isWrite {
		return ActionDeny
	}
	if conn.ActionPolicies != nil {
		if ov, ok := conn.ActionPolicies[act.ID]; ok && (ov == ActionAllow || ov == ActionAsk || ov == ActionDeny) {
			return ov
		}
	}
	if act.DefaultPolicy == ActionAllow || act.DefaultPolicy == ActionAsk || act.DefaultPolicy == ActionDeny {
		return act.DefaultPolicy
	}
	if isWrite {
		return ActionAsk
	}
	return ActionAllow
}

// ReadDoc returns the Connector's CONNECTOR.md capability manifest and playbook.
// Per specification §2.1, CONNECTOR.md is ALWAYS readable regardless of connection state.
func (c *ConnectorStore) ReadDoc(id string) (string, error) {
	conn, ok := c.Get(id)
	if !ok {
		return "", fmt.Errorf("connector %q not found", id)
	}
	if conn.PluginDir != "" {
		if b, err := os.ReadFile(filepath.Join(conn.PluginDir, "CONNECTOR.md")); err == nil && len(b) > 0 {
			return string(b), nil
		}
	}
	if strings.TrimSpace(conn.DocMarkdown) != "" {
		return conn.DocMarkdown, nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s (%s)\n\n%s\n\n## Declared Actions\n", conn.Name, conn.ID, conn.Description)
	for _, a := range conn.Actions {
		pol := conn.EffectiveActionPolicy(a)
		fmt.Fprintf(&sb, "- `%s` [%s · policy=%s]: %s", a.ID, a.Group, pol, a.Title)
		if a.CLIPath != "" {
			fmt.Fprintf(&sb, " (`%s`)", a.CLIPath)
		}
		sb.WriteByte('\n')
	}
	sb.WriteString("\n> Any action not listed above is unavailable by design.\n")
	return sb.String(), nil
}

// CheckLiveStatus performs an immediate status check (never relying on conversation memory).
func (c *ConnectorStore) CheckLiveStatus(id string) (Connector, error) {
	conn, ok := c.Get(id)
	if !ok {
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	return conn, nil
}

// Search discovers connectors across the full catalog by ID, Name, Aliases, Category, or Action titles.
func (c *ConnectorStore) Search(query string) []Connector {
	q := strings.ToLower(strings.TrimSpace(query))
	all := c.List()
	if q == "" {
		return all
	}
	var out []Connector
	for _, conn := range all {
		hay := strings.ToLower(conn.ID + " " + conn.Name + " " + conn.Description + " " + conn.Category + " " + strings.Join(conn.Aliases, " "))
		for _, act := range conn.Actions {
			hay += " " + strings.ToLower(act.ID+" "+act.Title+" "+act.Description)
		}
		if strings.Contains(hay, q) {
			out = append(out, conn)
		}
	}
	return out
}

// SetActionPolicy sets an explicit Allow / Ask / Deny override for one declared Action.
// Setting a write action to Allow or Ask automatically upgrades Permission from PermReadOnly to PermReadWrite.
func (c *ConnectorStore) SetActionPolicy(id, actionID string, policy ConnectorActionPolicy) (Connector, error) {
	id = NormalizeSkillID(id)
	if policy != ActionAllow && policy != ActionAsk && policy != ActionDeny {
		return Connector{}, fmt.Errorf("invalid policy %q", policy)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	var targetAct *ConnectorAction
	for i := range conn.Actions {
		if conn.Actions[i].ID == actionID {
			targetAct = &conn.Actions[i]
			break
		}
	}
	if targetAct == nil {
		return Connector{}, fmt.Errorf("action %q is not declared in connector %q manifest", actionID, id)
	}
	if conn.ActionPolicies == nil {
		conn.ActionPolicies = map[string]ConnectorActionPolicy{}
	}
	conn.ActionPolicies[actionID] = policy
	if !strings.EqualFold(targetAct.Group, "read") && policy != ActionDeny && conn.Permission == PermReadOnly {
		conn.Permission = PermReadWrite
	}
	// If every non-read action is now Deny, reflect read_only cleanly.
	anyWriteOpen := false
	for _, act := range conn.Actions {
		if !strings.EqualFold(act.Group, "read") && conn.EffectiveActionPolicy(act) != ActionDeny {
			anyWriteOpen = true
			break
		}
	}
	if !anyWriteOpen {
		conn.Permission = PermReadOnly
	}
	c.items[id] = conn
	err := c.saveLocked()
	return conn, err
}

// SetAllowBackground toggles whether unattended scheduled/background runs may use this Connector.
func (c *ConnectorStore) SetAllowBackground(id string, allow bool) (Connector, error) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	conn.AllowBackground = allow
	c.items[id] = conn
	err := c.saveLocked()
	return conn, err
}

// SetPreferred marks or unmarks a Connector as the user's preferred integration for its category.
func (c *ConnectorStore) SetPreferred(id string, preferred bool) (Connector, error) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	conn.Preferred = preferred
	c.items[id] = conn
	err := c.saveLocked()
	return conn, err
}

// MarkReauthRequired transitions a Connector into reauthorization_required when an OAuth grant
// is permanently rejected or requires incremental scope (disabling live MCP tools until reconnected).
func (c *ConnectorStore) MarkReauthRequired(id, reason string) (Connector, error) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	conn.Status = ConnReauthRequired
	conn.ReauthReason = strings.TrimSpace(reason)
	c.syncMCPLocked(conn, false)
	c.items[id] = conn
	err := c.saveLocked()
	return conn, err
}

// GrantPreapproval records a parameter-bound preapproval for scheduled/task execution.
func (c *ConnectorStore) GrantPreapproval(id, actionID, paramSummary, grantedBy string) (Connector, error) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	ph := HashConnectorParams(paramSummary)
	conn.Preapprovals = slices.DeleteFunc(conn.Preapprovals, func(p ConnectorPreapproval) bool {
		return p.ActionID == actionID && p.ParamHash == ph
	})
	if strings.TrimSpace(grantedBy) == "" {
		grantedBy = "user"
	}
	conn.Preapprovals = append(conn.Preapprovals, ConnectorPreapproval{
		ActionID:     actionID,
		ParamHash:    ph,
		ParamSummary: strings.TrimSpace(paramSummary),
		GrantedBy:    grantedBy,
		CreatedAt:    c.now(),
	})
	c.items[id] = conn
	err := c.saveLocked()
	return conn, err
}

// EvaluateAndAuditAction enforces the complete Muse Connector boundary in order:
//  1. Live connection status (disconnected / paused / reauthorization_required)
//  2. Background sync gate (when IsBackground == true)
//  3. Closed manifest action check (undeclared actions do not exist)
//  4. Per-action Allow / Ask / Deny + parameter-bound Preapprovals
//  5. Request quota enforcement (connector_rate_limited + terminal_for_attempt)
//  6. Action-granular audit log persistence.
func (c *ConnectorStore) EvaluateAndAuditAction(req ConnectorEvalRequest) ConnectorEvalResult {
	id := NormalizeSkillID(req.ConnectorID)
	actID := strings.TrimSpace(req.ActionID)
	c.mu.Lock()
	defer c.mu.Unlock()

	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		return ConnectorEvalResult{
			Allowed:            false,
			Decision:           ActionDeny,
			ErrorCode:          "connector_not_found",
			Reason:             fmt.Sprintf("unknown connector %q", id),
			TerminalForAttempt: true,
		}
	}

	now := c.now()
	logAudit := func(decision ConnectorActionPolicy, approver, outcome string) {
		conn.LastAccessAt = &now
		if decision == ActionAllow && outcome == "ok" {
			conn.AccessCount++
		}
		entry := ConnectorAccessLog{
			At:           now,
			Action:       actID,
			ParamSummary: strings.TrimSpace(req.ParamSummary),
			Decision:     string(decision),
			Approver:     approver,
			Detail:       outcome,
		}
		conn.RecentAccess = append([]ConnectorAccessLog{entry}, conn.RecentAccess...)
		if len(conn.RecentAccess) > 25 {
			conn.RecentAccess = conn.RecentAccess[:25]
		}
		c.items[id] = conn
		_ = c.saveLocked()
	}

	// 1. Lifecycle check
	switch conn.Status {
	case ConnDisconnected:
		logAudit(ActionDeny, "", "connector_disconnected")
		return ConnectorEvalResult{
			Allowed:    false,
			Decision:   ActionDeny,
			ErrorCode:  "connector_disconnected",
			Reason:     fmt.Sprintf("%s is not connected", conn.Name),
			ConnectURL: conn.ConnectURL,
		}
	case ConnPaused:
		logAudit(ActionDeny, "", "connector_paused")
		return ConnectorEvalResult{
			Allowed:   false,
			Decision:  ActionDeny,
			ErrorCode: "connector_paused",
			Reason:    fmt.Sprintf("%s is currently paused by the user", conn.Name),
		}
	case ConnReauthRequired:
		logAudit(ActionDeny, "", "reauthorization_required")
		reason := conn.ReauthReason
		if reason == "" {
			reason = "saved OAuth authorization expired or lacks required scope; user must reconnect (do NOT auto-replay write operations)"
		}
		return ConnectorEvalResult{
			Allowed:            false,
			Decision:           ActionDeny,
			ErrorCode:          "reauthorization_required",
			Reason:             reason,
			ConnectURL:         conn.ConnectURL,
			TerminalForAttempt: true,
			AutoReplayWrite:    false,
		}
	}

	// 2. Background sync check
	if req.IsBackground && !conn.AllowBackground {
		logAudit(ActionDeny, "", "background_sync_disabled")
		return ConnectorEvalResult{
			Allowed:            false,
			Decision:           ActionDeny,
			ErrorCode:          "background_sync_disabled",
			Reason:             fmt.Sprintf("background sync is disabled for %s", conn.Name),
			TerminalForAttempt: true,
		}
	}

	// 3. Closed manifest check
	var declared *ConnectorAction
	for i := range conn.Actions {
		if conn.Actions[i].ID == actID {
			declared = &conn.Actions[i]
			break
		}
	}
	if declared == nil {
		logAudit(ActionDeny, "", "action_not_in_manifest")
		return ConnectorEvalResult{
			Allowed:            false,
			Decision:           ActionDeny,
			ErrorCode:          "action_not_in_manifest",
			Reason:             fmt.Sprintf("action %q does not exist in %s manifest", actID, conn.Name),
			TerminalForAttempt: true,
		}
	}

	// 4. Per-action Allow / Ask / Deny + parameter-bound Preapproval
	pol := conn.EffectiveActionPolicy(*declared)
	if pol == ActionDeny {
		logAudit(ActionDeny, "", "denied_by_action_policy")
		return ConnectorEvalResult{
			Allowed:   false,
			Decision:  ActionDeny,
			ErrorCode: "action_denied",
			Reason:    fmt.Sprintf("action %q is set to Deny on %s", actID, conn.Name),
		}
	}

	approver := strings.TrimSpace(req.ApprovedBy)
	if pol == ActionAsk && approver == "" {
		ph := HashConnectorParams(req.ParamSummary)
		for _, pa := range conn.Preapprovals {
			if pa.ActionID == actID && pa.ParamHash == ph {
				approver = "preapproved:" + pa.GrantedBy
				break
			}
		}
		if approver == "" {
			confirmLbl := declared.ConfirmLabel
			if confirmLbl == "" {
				confirmLbl = "批准执行"
			}
			rejectLbl := declared.RejectLabel
			if rejectLbl == "" {
				rejectLbl = "拒绝"
			}
			logAudit(ActionAsk, "", "awaiting_user_approval")
			return ConnectorEvalResult{
				Allowed:      false,
				Decision:     ActionAsk,
				ErrorCode:    "approval_required",
				Reason:       fmt.Sprintf("action %q (%s) requires user approval", declared.Title, actID),
				ConfirmLabel: confirmLbl,
				RejectLabel:  rejectLbl,
			}
		}
	}
	if approver == "" {
		approver = "policy:allow"
	}

	// 5. Request quota check (minute & day counters over RecentAccess / quota window)
	if q := conn.Quota; q != nil && (q.PerMinute > 0 || q.PerDay > 0) {
		if c.quotaTimestamps == nil {
			c.quotaTimestamps = map[string][]time.Time{}
		}
		hist := c.quotaTimestamps[id]
		dayCut := now.Add(-24 * time.Hour)
		minCut := now.Add(-1 * time.Minute)
		var kept []time.Time
		minCnt, dayCnt := 0, 0
		for _, ts := range hist {
			if ts.After(dayCut) {
				kept = append(kept, ts)
				dayCnt++
				if ts.After(minCut) {
					minCnt++
				}
			}
		}
		limitHit := (q.PerMinute > 0 && minCnt >= q.PerMinute) || (q.PerDay > 0 && dayCnt >= q.PerDay)
		if limitHit && q.Enforce {
			c.quotaTimestamps[id] = kept
			retrySec := 60
			if q.PerDay > 0 && dayCnt >= q.PerDay {
				retrySec = 3600
			}
			logAudit(ActionDeny, approver, "connector_rate_limited")
			return ConnectorEvalResult{
				Allowed:            false,
				Decision:           ActionDeny,
				ErrorCode:          "connector_rate_limited",
				Reason:             fmt.Sprintf("%s exceeded request quota; stop attempt and wait for cooldown", conn.Name),
				RetryAfterSeconds:  retrySec,
				TerminalForAttempt: true,
			}
		}
		c.quotaTimestamps[id] = append(kept, now)
	}

	logAudit(ActionAllow, approver, "ok")
	return ConnectorEvalResult{
		Allowed:  true,
		Decision: ActionAllow,
	}
}

// ValidateAllowedHTTPSHosts enforces specification §5.2: custom connectors only
// allow bare HTTPS domain names (never http://, schemes/paths, localhost IPs, or raw IP literals).
func ValidateAllowedHTTPSHosts(hosts []string) ([]string, error) {
	if len(hosts) == 0 {
		return nil, errors.New("at least one allowed HTTPS API host is required")
	}
	var out []string
	seen := map[string]bool{}
	for _, raw := range hosts {
		h := strings.ToLower(strings.TrimSpace(raw))
		h = strings.TrimPrefix(h, "https://")
		if strings.HasPrefix(h, "http://") {
			return nil, fmt.Errorf("insecure http:// host %q rejected (HTTPS domain only)", raw)
		}
		if idx := strings.IndexAny(h, "/:?#"); idx >= 0 {
			h = h[:idx]
		}
		if h == "" || !strings.Contains(h, ".") {
			return nil, fmt.Errorf("invalid domain host %q", raw)
		}
		if net.ParseIP(h) != nil {
			return nil, fmt.Errorf("direct IP literal %q rejected (bare domain name required)", raw)
		}
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out, nil
}

// RegisterCustomConnector packages a custom API/MCP integration as `custom.<slug>`
// following specification §5 (API key / OAuth 2.0 only, HTTPS domain allowlist,
// surrogate secret ref, and persisted CONNECTOR.md).
func (c *ConnectorStore) RegisterCustomConnector(spec CustomConnectorSpec) (Connector, error) {
	slug := NormalizeSkillID(strings.TrimPrefix(strings.TrimSpace(spec.Slug), "custom."))
	if slug == "" {
		slug = NormalizeSkillID(spec.Name)
	}
	if slug == "" {
		return Connector{}, errors.New("custom connector slug or name is required")
	}
	auth := strings.ToLower(strings.TrimSpace(spec.AuthKind))
	switch auth {
	case "api_key", "token":
		auth = "api_key"
	case "oauth", "oauth2":
		auth = "oauth"
	default:
		return Connector{}, fmt.Errorf("unsupported auth scheme %q: custom connectors only support api_key or oauth (passwords/cookies rejected; use browser task instead)", spec.AuthKind)
	}
	hosts, err := ValidateAllowedHTTPSHosts(spec.AllowedHosts)
	if err != nil {
		return Connector{}, err
	}

	id := "custom-" + slug
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = "Custom · " + slug
	}
	desc := strings.TrimSpace(spec.Description)
	if desc == "" {
		desc = "自定义受控连接器 · 白名单域名：" + strings.Join(hosts, ", ")
	}
	actions := spec.Actions
	if len(actions) == 0 {
		actions = []ConnectorAction{
			{ID: "api.read", Group: "read", Title: "读取接口数据", CLIPath: "connector-cli " + id + " get", DefaultPolicy: ActionAllow},
			{ID: "api.write", Group: "write", Title: "提交写入变更", CLIPath: "connector-cli " + id + " mutate", DefaultPolicy: ActionAsk, ConfirmLabel: "确认提交", RejectLabel: "取消"},
		}
	}

	var customDir string
	doc := strings.TrimSpace(spec.DocMarkdown)
	if doc == "" {
		doc = fmt.Sprintf(
			"# %s (`%s`)\n\n- Auth: `%s` (Vault surrogate, secret never enters chat/prompt)\n- Allowed HTTPS Hosts: `%s`\n\n## Actions\n- `api.read` (Allow)\n- `api.write` (Ask)\n",
			name, id, auth, strings.Join(hosts, ", "),
		)
	}
	if c.agentDir != "" {
		customDir = filepath.Join(c.agentDir, "custom-connectors", "custom."+slug)
		_ = os.MkdirAll(customDir, 0o700)
		_ = os.WriteFile(filepath.Join(customDir, "CONNECTOR.md"), []byte(doc), 0o600)
	}

	conn := Connector{
		ID:              id,
		Name:            name,
		Description:     desc,
		Category:        "custom",
		AuthKind:        auth,
		Source:          "custom",
		PluginDir:       customDir,
		Status:          ConnDisconnected,
		Permission:      PermReadOnly,
		AllowedHosts:    hosts,
		SecretRef:       strings.TrimSpace(spec.SecretRef),
		Actions:         actions,
		DocMarkdown:     doc,
		AllowBackground: false,
		Quota:           &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 1000, Enforce: true},
	}

	c.mu.Lock()
	c.items[id] = conn
	err = c.saveLocked()
	c.mu.Unlock()
	return conn, err
}
