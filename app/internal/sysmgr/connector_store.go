package sysmgr

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// ConnectorStatus tracks the connection lifecycle of an independent Connector
// (distinct from Apps and Artifacts — PRD 2.4.1).
type ConnectorStatus string

const (
	ConnDisconnected ConnectorStatus = "disconnected"
	ConnConnected    ConnectorStatus = "connected"
	ConnPaused       ConnectorStatus = "paused"
)

// ConnectorPerm enforces least-privilege Read-only startup (PRD CON-03 / CON-04).
type ConnectorPerm string

const (
	PermReadOnly  ConnectorPerm = "read_only"
	PermReadWrite ConnectorPerm = "read_write"
)

// ConnectorAccessLog records one action-granular audit entry through a Connector.
type ConnectorAccessLog struct {
	At           time.Time `json:"at"`
	Action       string    `json:"action"`
	ParamSummary string    `json:"param_summary,omitempty"`
	Decision     string    `json:"decision,omitempty"` // "allow" | "ask" | "deny"
	Approver     string    `json:"approver,omitempty"` // "policy:allow" | "user" | "preapproved:..."
	Detail       string    `json:"detail,omitempty"`
}

// Connector defines a bounded external service integration (MCP/API is only the
// transport; the Connector manifest defines closed Actions, per-action Allow/Ask/Deny
// policies, background sync gates, Vault/surrogate credentials, quotas, and audit).
type Connector struct {
	ID              string                           `json:"id"`
	Name            string                           `json:"name"`
	Description     string                           `json:"description"`
	Aliases         []string                         `json:"aliases,omitempty"`
	Category        string                           `json:"category"`  // "workspace" | "comms" | "dev" | "knowledge" | "local" | "plugin" | "custom"
	AuthKind        string                           `json:"auth_kind"` // "oauth" | "api_key" | "token" | "cli" | "local"
	Source          string                           `json:"source"`    // "curated" | "plugin" | "custom"
	CLIBinary       string                           `json:"cli_binary,omitempty"`
	ConnectURL      string                           `json:"connect_url,omitempty"`
	DisconnectURL   string                           `json:"disconnect_url,omitempty"`
	ReauthReason    string                           `json:"reauth_reason,omitempty"`
	PluginDir       string                           `json:"plugin_dir,omitempty"`
	Version         string                           `json:"version,omitempty"`
	Status          ConnectorStatus                  `json:"status"`
	Permission      ConnectorPerm                    `json:"permission"`
	AllowBackground bool                             `json:"allow_background"` // explicit unattended cron/background gate (default false)
	Preferred       bool                             `json:"preferred"`        // user-preferred connector for its category
	AllowedHosts    []string                         `json:"allowed_hosts,omitempty"`
	SecretRef       string                           `json:"secret_ref,omitempty"`
	Quota           *ConnectorQuota                  `json:"quota,omitempty"`
	Actions         []ConnectorAction                `json:"actions,omitempty"`
	ActionPolicies  map[string]ConnectorActionPolicy `json:"action_policies,omitempty"`
	Preapprovals    []ConnectorPreapproval           `json:"preapprovals,omitempty"`
	DocMarkdown     string                           `json:"doc_markdown,omitempty"`
	Config          map[string]string                `json:"config,omitempty"`
	MCPServers      map[string]MCPServer             `json:"mcp_servers,omitempty"`
	SkillIDs        []string                         `json:"skill_ids,omitempty"`
	HooksCount      int                              `json:"hooks_count,omitempty"`
	ConnectedAt     *time.Time                       `json:"connected_at,omitempty"`
	LastAccessAt    *time.Time                       `json:"last_access_at,omitempty"`
	AccessCount     int                              `json:"access_count,omitempty"`
	RecentAccess    []ConnectorAccessLog             `json:"recent_access,omitempty"`
}

type connectorsDisk struct {
	Items map[string]Connector `json:"items"`
}

// ConnectorStore persists <agentDir>/connectors.json and synchronizes connected
// Plugin/MCP bundles with MCPStore (deferred exposure, 0 CoreMCP bloat) and SkillStore.
type ConnectorStore struct {
	agentDir string
	mcp      *MCPStore
	skills   *SkillStore
	now      func() time.Time

	mu              sync.RWMutex
	items           map[string]Connector
	quotaTimestamps map[string][]time.Time
}

// curatedConnectors defines the Day-0 zero-config catalog of bounded first-party
// connectors. Every connector declares an explicit closed Action manifest, per-action
// Allow/Ask/Deny defaults, request quotas, and a readable CONNECTOR.md manual.
var curatedConnectors = []Connector{
	{
		ID:          "feishu",
		Name:        "飞书 / Lark",
		Description: "受控访问飞书云文档、多维表格、日历、邮箱与群聊（底层经 lark-cli 执行，支持逐动作批准档位）",
		Aliases:     []string{"lark", "feishu", "bitable", "飞书文档", "多维表格", "飞书日历"},
		Category:    "workspace",
		AuthKind:    "cli",
		Source:      "curated",
		CLIBinary:   "lark-cli",
		Status:      ConnDisconnected,
		Permission:  PermReadOnly,
		Quota:       &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 2000, Enforce: true},
		Actions: []ConnectorAction{
			{ID: "docs.read", Group: "read", Title: "读取云文档与知识库", CLIPath: "lark-cli docs +fetch", DefaultPolicy: ActionAllow},
			{ID: "calendar.read", Group: "read", Title: "查询日历与忙闲", CLIPath: "lark-cli calendar +agenda", DefaultPolicy: ActionAllow},
			{ID: "base.read", Group: "read", Title: "读取多维表格记录", CLIPath: "lark-cli base +records", DefaultPolicy: ActionAllow},
			{ID: "docs.comment", Group: "write", Title: "添加文档评论与修订建议", CLIPath: "lark-cli drive +comment", DefaultPolicy: ActionAsk, ConfirmLabel: "发表评论", RejectLabel: "不发表"},
			{ID: "docs.edit_shared", Group: "write", Title: "编辑共享云文档正文", CLIPath: "lark-cli docs +update", DefaultPolicy: ActionAsk, ConfirmLabel: "确认修改", RejectLabel: "不修改"},
			{ID: "im.send", Group: "write", Title: "发送飞书消息或卡片", CLIPath: "lark-cli im +send", DefaultPolicy: ActionAsk, ConfirmLabel: "发送消息", RejectLabel: "不发送"},
			{ID: "drive.delete", Group: "admin", Title: "删除云空间文件", CLIPath: "lark-cli drive +delete", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# 飞书 / Lark Connector (`feishu`)\n\n唯一受控执行路径：`lark-cli <domain> +<method>`。\n\n- 读能力（`docs.read` / `calendar.read` / `base.read`）默认 Allow。\n- 写能力细分为评论（`docs.comment`）、编辑共享文档（`docs.edit_shared`）与发消息（`im.send`），默认 Ask，每次执行前展示批准卡。\n- 删除云盘文件（`drive.delete`）默认 Deny。\n",
	},
	{
		ID:          "google-workspace",
		Name:        "Google Workspace",
		Description: "受控访问 Google Docs、Sheets、Gmail、Calendar 与 Drive（OAuth 授权与动作权限独立分离）",
		Aliases:     []string{"gdocs", "gsheets", "gmail", "gdrive", "gcal", "谷歌文档"},
		Category:    "workspace",
		AuthKind:    "oauth",
		Source:      "curated",
		CLIBinary:   "gws-connector",
		Status:      ConnDisconnected,
		Permission:  PermReadOnly,
		Quota:       &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 1000, Enforce: true},
		Actions: []ConnectorAction{
			{ID: "docs.read", Group: "read", Title: "读取 Google Docs / Drive 文档", DefaultPolicy: ActionAllow},
			{ID: "gmail.read", Group: "read", Title: "检索与阅读 Gmail 邮件", DefaultPolicy: ActionAllow},
			{ID: "calendar.read", Group: "read", Title: "读取 Google Calendar 日程", DefaultPolicy: ActionAllow},
			{ID: "docs.create_private", Group: "write", Title: "创建私有草稿文档", DefaultPolicy: ActionAllow, ConfirmLabel: "创建文档", RejectLabel: "不创建"},
			{ID: "docs.edit_shared", Group: "write", Title: "编辑共享 Google Docs", DefaultPolicy: ActionAsk, ConfirmLabel: "确认编辑", RejectLabel: "不编辑"},
			{ID: "gmail.send", Group: "write", Title: "发送或回复对外邮件", DefaultPolicy: ActionAsk, ConfirmLabel: "发送邮件", RejectLabel: "不发送"},
			{ID: "drive.delete", Group: "admin", Title: "删除 Drive 文件", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# Google Workspace Connector (`google-workspace`)\n\n配额上限：60 次/分钟（burst 20，1000 次/天）；请优先使用批量读取避免单条循环。\n- 编辑共享文档前必须经过用户批准；位置按 UTF-16 code unit 计算；整篇重写请先生成 Artifact 再导入。\n",
	},
	{
		ID:          "github",
		Name:        "GitHub",
		Description: "受控检索仓库代码、Pull Requests、Issues 与 CI 状态，按动作分级管控评论与推送",
		Aliases:     []string{"gh", "pr", "issue", "git", "代码仓"},
		Category:    "dev",
		AuthKind:    "token",
		Source:      "curated",
		CLIBinary:   "gh",
		Status:      ConnDisconnected,
		Permission:  PermReadOnly,
		Quota:       &ConnectorQuota{PerMinute: 80, Burst: 30, PerDay: 5000, Enforce: true},
		Actions: []ConnectorAction{
			{ID: "repo.read", Group: "read", Title: "读取仓库代码、PR 与 CI 状态", CLIPath: "gh pr/issue/run view", DefaultPolicy: ActionAllow},
			{ID: "pr.comment", Group: "write", Title: "发表 PR / Issue 评论", CLIPath: "gh pr comment", DefaultPolicy: ActionAsk, ConfirmLabel: "发表评论", RejectLabel: "取消"},
			{ID: "pr.create", Group: "write", Title: "创建 Pull Request", CLIPath: "gh pr create", DefaultPolicy: ActionAsk, ConfirmLabel: "创建 PR", RejectLabel: "取消"},
			{ID: "repo.delete", Group: "admin", Title: "删除远程分支或 Release", CLIPath: "gh api -X DELETE", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# GitHub Connector (`github`)\n\n唯一受控路径：`gh` CLI / 受控 GitHub MCP 封装。\n- 代码、Issue、PR、Actions 日志读取默认 Allow；对外评论与创建 PR 默认 Ask；远程删除默认 Deny。\n",
	},
	{
		ID:          "notion",
		Name:        "Notion",
		Description: "受控查询 Notion 页面、数据库与团队 Wiki，支持页面新建与更新分级审批",
		Aliases:     []string{"wiki", "notion-db", "知识库"},
		Category:    "knowledge",
		AuthKind:    "oauth",
		Source:      "curated",
		Status:      ConnDisconnected,
		Permission:  PermReadOnly,
		Quota:       &ConnectorQuota{PerMinute: 45, Burst: 15, PerDay: 1500, Enforce: true},
		Actions: []ConnectorAction{
			{ID: "page.read", Group: "read", Title: "读取页面与查询数据库", DefaultPolicy: ActionAllow},
			{ID: "page.create", Group: "write", Title: "新建子页面或数据库条目", DefaultPolicy: ActionAsk, ConfirmLabel: "确认新建", RejectLabel: "取消"},
			{ID: "page.update", Group: "write", Title: "修改既有页面内容", DefaultPolicy: ActionAsk, ConfirmLabel: "确认修改", RejectLabel: "取消"},
			{ID: "page.archive", Group: "admin", Title: "归档或删除页面", DefaultPolicy: ActionDeny},
		},
	},
	{
		ID:          "linear",
		Name:        "Linear",
		Description: "受控追踪 Linear 需求、项目排期与 Issue 流转状态",
		Aliases:     []string{"roadmap", "sprint", "需求看板"},
		Category:    "dev",
		AuthKind:    "oauth",
		Source:      "curated",
		Status:      ConnDisconnected,
		Permission:  PermReadOnly,
		Quota:       &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 2000, Enforce: true},
		Actions: []ConnectorAction{
			{ID: "issue.read", Group: "read", Title: "查询 Issue、Cycle 与项目进度", DefaultPolicy: ActionAllow},
			{ID: "issue.create", Group: "write", Title: "创建 Issue", DefaultPolicy: ActionAsk, ConfirmLabel: "创建 Issue", RejectLabel: "取消"},
			{ID: "issue.update", Group: "write", Title: "更新 Issue 状态或指派人", DefaultPolicy: ActionAsk, ConfirmLabel: "更新状态", RejectLabel: "取消"},
			{ID: "issue.delete", Group: "admin", Title: "删除 Issue", DefaultPolicy: ActionDeny},
		},
	},
	{
		ID:          "local-data",
		Name:        "本地数据源（目录 / SQLite）",
		Description: "以零拷贝受控边界挂载本机外部目录或 SQLite 数据库，默认严格禁止写入",
		Aliases:     []string{"sqlite", "folder", "local-db", "本地数据库"},
		Category:    "local",
		AuthKind:    "local",
		Source:      "curated",
		Status:      ConnDisconnected,
		Permission:  PermReadOnly,
		Actions: []ConnectorAction{
			{ID: "fs.read", Group: "read", Title: "只读检索外部目录文件", DefaultPolicy: ActionAllow},
			{ID: "sqlite.query", Group: "read", Title: "执行只读 SQL 查询 (SELECT)", DefaultPolicy: ActionAllow},
			{ID: "fs.write", Group: "write", Title: "写入或修改外部目录文件", DefaultPolicy: ActionDeny, ConfirmLabel: "允许写入", RejectLabel: "拒绝"},
		},
	},
}

// NewConnectorStore opens or initializes <agentDir>/connectors.json.
func NewConnectorStore(agentDir string, mcp *MCPStore, skills *SkillStore) *ConnectorStore {
	cs := &ConnectorStore{
		agentDir: agentDir,
		mcp:      mcp,
		skills:   skills,
		now:      time.Now,
		items:    map[string]Connector{},
	}
	cs.loadLocked()
	return cs
}

func (c *ConnectorStore) path() string {
	return filepath.Join(c.agentDir, "connectors.json")
}

func (c *ConnectorStore) loadLocked() {
	if c.agentDir == "" {
		return
	}
	b, err := os.ReadFile(c.path())
	if err != nil {
		return
	}
	var disk connectorsDisk
	if json.Unmarshal(b, &disk) == nil && disk.Items != nil {
		c.items = disk.Items
	}
}

func (c *ConnectorStore) saveLocked() error {
	if c.agentDir == "" {
		return nil
	}
	if err := os.MkdirAll(c.agentDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(connectorsDisk{Items: c.items}, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteAtomic(c.path(), append(b, '\n'))
}

func (c *ConnectorStore) mergedLocked() map[string]Connector {
	out := make(map[string]Connector, len(curatedConnectors)+len(c.items))
	for _, cur := range curatedConnectors {
		out[cur.ID] = cur
	}
	for id, saved := range c.items {
		if base, ok := out[id]; ok {
			// Preserve latest curated metadata if saved copy omitted it.
			if saved.Name == "" {
				saved.Name = base.Name
			}
			if saved.Description == "" {
				saved.Description = base.Description
			}
			if saved.Category == "" {
				saved.Category = base.Category
			}
			if saved.AuthKind == "" {
				saved.AuthKind = base.AuthKind
			}
			if saved.Source == "" {
				saved.Source = base.Source
			}
			if len(saved.Aliases) == 0 {
				saved.Aliases = slices.Clone(base.Aliases)
			}
			if saved.CLIBinary == "" {
				saved.CLIBinary = base.CLIBinary
			}
			if saved.Quota == nil && base.Quota != nil {
				q := *base.Quota
				saved.Quota = &q
			}
			if len(saved.Actions) == 0 {
				saved.Actions = slices.Clone(base.Actions)
			}
			if saved.DocMarkdown == "" {
				saved.DocMarkdown = base.DocMarkdown
			}
		}
		if saved.Status == "" {
			saved.Status = ConnDisconnected
		}
		if saved.Permission == "" {
			saved.Permission = PermReadOnly
		}
		out[id] = saved
	}
	return out
}

// List returns every curated and imported Plugin/MCP Connector ordered by
// status (connected -> paused -> disconnected) then ID.
func (c *ConnectorStore) List() []Connector {
	c.mu.RLock()
	m := c.mergedLocked()
	c.mu.RUnlock()

	out := make([]Connector, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	rank := func(st ConnectorStatus) int {
		switch st {
		case ConnConnected:
			return 0
		case ConnReauthRequired:
			return 1
		case ConnPaused:
			return 2
		default:
			return 3
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if ri, rj := rank(out[i].Status), rank(out[j].Status); ri != rj {
			return ri < rj
		}
		if out[i].Preferred != out[j].Preferred {
			return out[i].Preferred
		}
		if out[i].Source != out[j].Source {
			return out[i].Source == "plugin" || out[i].Source == "custom"
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Get returns a single Connector by ID.
func (c *ConnectorStore) Get(id string) (Connector, bool) {
	id = NormalizeSkillID(id)
	c.mu.RLock()
	m := c.mergedLocked()
	c.mu.RUnlock()
	v, ok := m[id]
	return v, ok
}

// Connect activates a Connector in least-privilege Read-only mode by default
// (PRD CON-03), syncing any bundled MCP servers (deferred exposure) & skills.
func (c *ConnectorStore) Connect(id string, config map[string]string) (Connector, error) {
	id = NormalizeSkillID(id)
	if id == "" {
		return Connector{}, errors.New("connector id is required")
	}
	c.mu.Lock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		c.mu.Unlock()
		return Connector{}, fmt.Errorf("unknown connector %q (import a Plugin/MCP package or pick from catalog)", id)
	}
	now := c.now()
	conn.Status = ConnConnected
	conn.ReauthReason = ""
	if conn.Permission == "" {
		conn.Permission = PermReadOnly
	}
	conn.ConnectedAt = &now
	if len(config) > 0 {
		if conn.Config == nil {
			conn.Config = map[string]string{}
		}
		for k, v := range config {
			k = strings.TrimSpace(k)
			if k != "" {
				conn.Config[k] = strings.TrimSpace(v)
			}
		}
	}
	// If user provided an MCP URL or command in config for a curated connector, register it.
	if u := conn.Config["mcp_url"]; u != "" {
		if conn.MCPServers == nil {
			conn.MCPServers = map[string]MCPServer{}
		}
		t := true
		conn.MCPServers["conn-"+conn.ID] = MCPServer{
			Name:        "conn-" + conn.ID,
			URL:         u,
			Exposure:    "deferred",
			Enabled:     &t,
			Description: conn.Name + " connector MCP",
		}
	}
	c.syncMCPLocked(conn, true)
	c.syncSkillsLocked(conn, true)
	c.items[id] = conn
	err := c.saveLocked()
	c.mu.Unlock()
	return conn, err
}

// Pause temporarily suspends a connected Connector without wiping credentials.
func (c *ConnectorStore) Pause(id string) (Connector, error) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		c.mu.Unlock()
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	conn.Status = ConnPaused
	c.syncMCPLocked(conn, false)
	c.items[id] = conn
	err := c.saveLocked()
	c.mu.Unlock()
	return conn, err
}

// Resume re-enables a paused Connector.
func (c *ConnectorStore) Resume(id string) (Connector, error) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		c.mu.Unlock()
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	conn.Status = ConnConnected
	c.syncMCPLocked(conn, true)
	c.items[id] = conn
	err := c.saveLocked()
	c.mu.Unlock()
	return conn, err
}

// Disconnect revokes credentials, resets permission to read_only, and removes
// any MCP servers & synced skills registered by this Connector (PRD CON-03).
func (c *ConnectorStore) Disconnect(id string) (Connector, error) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		c.mu.Unlock()
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	c.removeMCPLocked(conn)
	c.syncSkillsLocked(conn, false)
	conn.Status = ConnDisconnected
	conn.ReauthReason = ""
	conn.Permission = PermReadOnly
	conn.AllowBackground = false
	conn.ActionPolicies = nil
	conn.Preapprovals = nil
	conn.Config = nil
	conn.ConnectedAt = nil
	c.items[id] = conn
	err := c.saveLocked()
	c.mu.Unlock()
	return conn, err
}

// SetPermission updates a Connector's permission mode (read_only | read_write).
// Escalating to read_write should be confirm-gated by the caller (PRD CON-04).
func (c *ConnectorStore) SetPermission(id string, perm ConnectorPerm) (Connector, error) {
	id = NormalizeSkillID(id)
	if perm != PermReadOnly && perm != PermReadWrite {
		return Connector{}, fmt.Errorf("invalid permission %q (use read_only or read_write)", perm)
	}
	c.mu.Lock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		c.mu.Unlock()
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	conn.Permission = perm
	c.items[id] = conn
	err := c.saveLocked()
	c.mu.Unlock()
	return conn, err
}

// RecordAccess logs one audit access entry against a Connector.
func (c *ConnectorStore) RecordAccess(id, action, detail string) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		c.mu.Unlock()
		return
	}
	now := c.now()
	conn.LastAccessAt = &now
	conn.AccessCount++
	conn.RecentAccess = append([]ConnectorAccessLog{{At: now, Action: action, Detail: detail}}, conn.RecentAccess...)
	if len(conn.RecentAccess) > 15 {
		conn.RecentAccess = conn.RecentAccess[:15]
	}
	c.items[id] = conn
	_ = c.saveLocked()
	c.mu.Unlock()
}

// ImportPluginDir imports any industry-standard Plugin+MCP directory compatible
// with Anthropic Claude Code (.claude-plugin/plugin.json + .mcp.json + skills/ + hooks/)
// and OpenAI Codex / Google Antigravity (plugin.json + mcp.json + skills/) as a
// first-class Connector (starts disconnected & read_only unless autoConnect=true).
func (c *ConnectorStore) ImportPluginDir(dirPath string, autoConnect bool) (Connector, error) {
	clean := filepath.Clean(strings.TrimSpace(dirPath))
	if strings.HasPrefix(clean, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			clean = filepath.Join(home, clean[2:])
		}
	}
	absDir, err := filepath.Abs(clean)
	if err != nil {
		return Connector{}, err
	}
	fi, err := os.Stat(absDir)
	if err != nil || !fi.IsDir() {
		return Connector{}, fmt.Errorf("plugin directory not found: %q", absDir)
	}

	// 1. Parse plugin.json (supports .claude-plugin/plugin.json and root plugin.json).
	var manifest struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		Version     string `json:"version"`
		Description string `json:"description"`
	}
	for _, cand := range []string{
		filepath.Join(absDir, ".claude-plugin", "plugin.json"),
		filepath.Join(absDir, "plugin.json"),
	} {
		if b, rerr := os.ReadFile(cand); rerr == nil {
			if jerr := json.Unmarshal(b, &manifest); jerr != nil {
				return Connector{}, fmt.Errorf("parse %s: %w", cand, jerr)
			}
			break
		}
	}

	id := NormalizeSkillID(manifest.Name)
	if id == "" {
		id = NormalizeSkillID(filepath.Base(absDir))
	}
	if id == "" {
		return Connector{}, errors.New("could not determine plugin connector ID")
	}
	displayName := strings.TrimSpace(manifest.DisplayName)
	if displayName == "" {
		displayName = strings.TrimSpace(manifest.Name)
	}
	if displayName == "" {
		displayName = id
	}
	desc := strings.TrimSpace(manifest.Description)
	if desc == "" {
		desc = "Imported standard Plugin/MCP connector from " + filepath.Base(absDir)
	}

	// 2. Parse .mcp.json or mcp.json (replacing ${CLAUDE_PLUGIN_ROOT} & ${PLUGIN_ROOT}).
	mcpServers := map[string]MCPServer{}
	for _, cand := range []string{
		filepath.Join(absDir, ".mcp.json"),
		filepath.Join(absDir, "mcp.json"),
	} {
		b, rerr := os.ReadFile(cand)
		if rerr != nil {
			continue
		}
		expanded := strings.ReplaceAll(string(b), "${CLAUDE_PLUGIN_ROOT}", absDir)
		expanded = strings.ReplaceAll(expanded, "${PLUGIN_ROOT}", absDir)
		var wrapped struct {
			MCPServers map[string]MCPServer `json:"mcpServers"`
		}
		if json.Unmarshal([]byte(expanded), &wrapped) == nil && len(wrapped.MCPServers) > 0 {
			for k, srv := range wrapped.MCPServers {
				srv.Name = "conn-" + id + "-" + NormalizeSkillID(k)
				srv.Exposure = "deferred"
				mcpServers[srv.Name] = srv
			}
			break
		}
		var flat map[string]MCPServer
		if json.Unmarshal([]byte(expanded), &flat) == nil && len(flat) > 0 {
			for k, srv := range flat {
				if srv.URL == "" && srv.Command == "" {
					continue
				}
				srv.Name = "conn-" + id + "-" + NormalizeSkillID(k)
				srv.Exposure = "deferred"
				mcpServers[srv.Name] = srv
			}
			break
		}
	}

	// 3. Discover bundled skills/*/SKILL.md (or root SKILL.md).
	var skillIDs []string
	if entries, rerr := os.ReadDir(filepath.Join(absDir, "skills")); rerr == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			if _, serr := os.Stat(filepath.Join(absDir, "skills", e.Name(), "SKILL.md")); serr == nil {
				skillIDs = append(skillIDs, "conn-"+id+"-"+NormalizeSkillID(e.Name()))
			}
		}
	}
	if _, serr := os.Stat(filepath.Join(absDir, "SKILL.md")); serr == nil && len(skillIDs) == 0 {
		skillIDs = append(skillIDs, "conn-"+id)
	}
	slices.Sort(skillIDs)

	// 4. Count bundled hooks/* for visibility.
	hooksCount := 0
	if entries, rerr := os.ReadDir(filepath.Join(absDir, "hooks")); rerr == nil {
		for _, e := range entries {
			if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				hooksCount++
			}
		}
	}

	conn := Connector{
		ID:          id,
		Name:        displayName,
		Description: desc,
		Category:    "plugin",
		AuthKind:    "local",
		Source:      "plugin",
		PluginDir:   absDir,
		Version:     strings.TrimSpace(manifest.Version),
		Status:      ConnDisconnected,
		Permission:  PermReadOnly,
		MCPServers:  mcpServers,
		SkillIDs:    skillIDs,
		HooksCount:  hooksCount,
	}

	c.mu.Lock()
	c.items[id] = conn
	err = c.saveLocked()
	c.mu.Unlock()
	if err != nil {
		return Connector{}, err
	}
	if autoConnect {
		return c.Connect(id, nil)
	}
	return conn, nil
}

// ActiveSummaryForPrompt builds a compact summary of connected Connectors and
// their active permission tier (Read-only vs Read-write) for [session_context].
func (c *ConnectorStore) ActiveSummaryForPrompt() string {
	list := c.List()
	var lines []string
	for _, conn := range list {
		if conn.Status != ConnConnected {
			continue
		}
		permTag := "READ-ONLY (block all write/send mutations)"
		if conn.Permission == PermReadWrite {
			permTag = "READ-WRITE (external writes/sends MUST trigger confirm card)"
		}
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", conn.ID, conn.Name, permTag))
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func (c *ConnectorStore) syncMCPLocked(conn Connector, enabled bool) {
	if c.mcp == nil || len(conn.MCPServers) == 0 {
		return
	}
	en := enabled
	for name, srv := range conn.MCPServers {
		srv.Name = name
		srv.Enabled = &en
		if srv.Exposure == "" {
			srv.Exposure = "deferred"
		}
		_ = c.mcp.Upsert(srv)
	}
}

func (c *ConnectorStore) removeMCPLocked(conn Connector) {
	if c.mcp == nil || len(conn.MCPServers) == 0 {
		return
	}
	for name := range conn.MCPServers {
		_ = c.mcp.Delete(name)
	}
}

func (c *ConnectorStore) syncSkillsLocked(conn Connector, install bool) {
	if c.skills == nil || conn.PluginDir == "" {
		return
	}
	if !install {
		for _, sid := range conn.SkillIDs {
			_ = c.skills.Delete(sid)
		}
		return
	}
	// Install skills/*/SKILL.md from PluginDir into SkillStore cleanly.
	if entries, err := os.ReadDir(filepath.Join(conn.PluginDir, "skills")); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(conn.PluginDir, "skills", e.Name(), "SKILL.md")
			if b, rerr := os.ReadFile(p); rerr == nil {
				sid := "conn-" + conn.ID + "-" + NormalizeSkillID(e.Name())
				_, _ = c.skills.Save(sid, string(b))
			}
		}
	}
	if b, rerr := os.ReadFile(filepath.Join(conn.PluginDir, "SKILL.md")); rerr == nil && len(conn.SkillIDs) == 1 && conn.SkillIDs[0] == "conn-"+conn.ID {
		_, _ = c.skills.Save(conn.SkillIDs[0], string(b))
	}
}
