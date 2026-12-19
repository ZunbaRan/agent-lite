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

// ConnectorConfigField declares one optional setup/auth input field rendered in
// Settings -> Connectors for intranet URLs, webhook keys, local Vault paths, or tokens.
type ConnectorConfigField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Placeholder string `json:"placeholder,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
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
	AuthKind        string                           `json:"auth_kind"` // "oauth" | "api_key" | "token" | "cli" | "local" | "webhook"
	Source          string                           `json:"source"`    // "curated" | "plugin" | "custom"
	IntranetMode    string                           `json:"intranet_mode,omitempty"` // "local_offline" | "intranet_self_hosted" | "outbound_only"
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
	ConfigFields    []ConnectorConfigField           `json:"config_fields,omitempty"`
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
		ID:           "feishu",
		Name:         "飞书 / Lark",
		Description:  "受控访问飞书云文档、多维表格、日历、邮箱与群聊（本机 lark-cli 登录态直连，无需公网 IP）",
		Aliases:      []string{"lark", "feishu", "bitable", "飞书文档", "多维表格", "飞书日历"},
		Category:     "workspace",
		AuthKind:     "cli",
		Source:       "curated",
		IntranetMode: "outbound_only",
		CLIBinary:    "lark-cli",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 2000, Enforce: true},
		Actions: []ConnectorAction{
			{ID: "docs.read", Group: "read", Title: "读取云文档与知识库", CLIPath: "lark-cli docs +fetch", DefaultPolicy: ActionAllow},
			{ID: "calendar.read", Group: "read", Title: "查询日历与忙闲", CLIPath: "lark-cli calendar +agenda", DefaultPolicy: ActionAllow},
			{ID: "base.read", Group: "read", Title: "读取多维表格记录", CLIPath: "lark-cli base +records", DefaultPolicy: ActionAllow},
			{ID: "mail.read", Group: "read", Title: "检索与查看飞书邮件", CLIPath: "lark-cli mail +list", DefaultPolicy: ActionAllow},
			{ID: "docs.comment", Group: "write", Title: "添加文档评论与修订建议", CLIPath: "lark-cli drive +comment", DefaultPolicy: ActionAsk, ConfirmLabel: "发表评论", RejectLabel: "不发表"},
			{ID: "docs.edit_shared", Group: "write", Title: "编辑共享云文档正文", CLIPath: "lark-cli docs +update", DefaultPolicy: ActionAsk, ConfirmLabel: "确认修改", RejectLabel: "不修改"},
			{ID: "im.send", Group: "write", Title: "发送飞书消息或卡片", CLIPath: "lark-cli im +send", DefaultPolicy: ActionAsk, ConfirmLabel: "发送消息", RejectLabel: "不发送"},
			{ID: "drive.delete", Group: "admin", Title: "删除云空间文件", CLIPath: "lark-cli drive +delete", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# 飞书 / Lark Connector (`feishu`)\n\n唯一受控执行入口：`connector_execute(connector_id=\"feishu\", ...)`（底层绑定本机 `lark-cli`，零公网回调依赖）。\n\n- 读能力（`docs.read` / `calendar.read` / `base.read` / `mail.read`）默认 Allow。\n- 写能力细分为评论（`docs.comment`）、编辑共享文档（`docs.edit_shared`）与发消息（`im.send`），默认 Ask，每次执行前展示批准卡。\n- 删除云盘文件（`drive.delete`）默认 Deny。\n",
	},
	{
		ID:           "wechat",
		Name:         "微信 / 企业微信",
		Description:  "支持企业微信群机器人 Webhook 出站推送与个人微信本机 iLink 扫码长轮询桥接（零公网 IP，内网可用）",
		Aliases:      []string{"weixin", "wecom", "wxwork", "企业微信", "企微", "微信机器人"},
		Category:     "comms",
		AuthKind:     "webhook",
		Source:       "curated",
		IntranetMode: "intranet_self_hosted",
		CLIBinary:    "openclaw-weixin",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 20, Burst: 10, PerDay: 500, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "webhook_url", Label: "企业微信机器人 Webhook URL", Placeholder: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...", Secret: true},
			{Key: "cli_bin", Label: "个人微信本地长轮询 CLI（可选）", Placeholder: "openclaw-weixin"},
		},
		Actions: []ConnectorAction{
			{ID: "msg.read_recent", Group: "read", Title: "读取本地桥接最近会话摘要", CLIPath: "openclaw-weixin messages list", DefaultPolicy: ActionAllow},
			{ID: "contact.search", Group: "read", Title: "检索本地微信会话联系人", CLIPath: "openclaw-weixin contacts search", DefaultPolicy: ActionAllow},
			{ID: "msg.send_wecom", Group: "write", Title: "推送企业微信群机器人消息 / Markdown", DefaultPolicy: ActionAsk, ConfirmLabel: "发送企微消息", RejectLabel: "取消发送"},
			{ID: "msg.send_wechat", Group: "write", Title: "发送个人微信文本消息", CLIPath: "openclaw-weixin messages send", DefaultPolicy: ActionAsk, ConfirmLabel: "发送微信", RejectLabel: "不发送"},
		},
		DocMarkdown: "# 微信 / 企业微信 Connector (`wechat`)\n\n专为无公网 IP 的桌面/内网环境设计：\n1. **企业微信群机器人**：配置 `webhook_url` 后纯出站 HTTPS 推送（`msg.send_wecom`，默认每次询问确认）。\n2. **个人微信 iLink 扫码长轮询**：通过本机 `openclaw-weixin` 客户端出站长轮询收发（`msg.read_recent` / `msg.send_wechat`），无需公网服务器或开放端口。\n",
	},
	{
		ID:           "notion",
		Name:         "Notion",
		Description:  "通过 Notion Internal Integration Token 纯出站受控查询页面、数据库与知识库（无需公网回调）",
		Aliases:      []string{"wiki", "notion-db", "知识库"},
		Category:     "knowledge",
		AuthKind:     "token",
		Source:       "curated",
		IntranetMode: "outbound_only",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 45, Burst: 15, PerDay: 1500, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "token", Label: "Notion Integration Token", Placeholder: "ntn_... 或 secret_...", Secret: true},
		},
		Actions: []ConnectorAction{
			{ID: "page.search", Group: "read", Title: "全局检索授权页面与数据库", DefaultPolicy: ActionAllow},
			{ID: "page.read", Group: "read", Title: "读取页面正文块 (Blocks)", DefaultPolicy: ActionAllow},
			{ID: "database.query", Group: "read", Title: "查询 Notion 数据库条目", DefaultPolicy: ActionAllow},
			{ID: "page.create", Group: "write", Title: "新建子页面或数据库记录", DefaultPolicy: ActionAsk, ConfirmLabel: "确认新建", RejectLabel: "取消"},
			{ID: "page.append", Group: "write", Title: "向既有页面追加段落块", DefaultPolicy: ActionAsk, ConfirmLabel: "确认追加", RejectLabel: "取消"},
			{ID: "page.archive", Group: "admin", Title: "归档或删除页面", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# Notion Connector (`notion`)\n\n使用 Notion Internal Integration Token（`ntn_...`）纯出站调用 `api.notion.com/v1`，无需公网 OAuth 回调域名。\n- 支持 `page.search`（关键词 `query`）、`page.read`（`page_id`）、`database.query`（`database_id`）、`page.create`（`parent_page_id`, `title`, `content`）、`page.append`（`page_id`, `content`）。\n",
	},
	{
		ID:           "apple-pim",
		Name:         "macOS 日历 / 提醒 / 备忘录",
		Description:  "100% 纯本机离线直连 Apple 日历、提醒事项与备忘录（断网与纯隔离内网均可直接使用）",
		Aliases:      []string{"apple-calendar", "apple-notes", "reminders", "苹果日历", "备忘录", "提醒事项"},
		Category:     "local",
		AuthKind:     "local",
		Source:       "curated",
		IntranetMode: "local_offline",
		CLIBinary:    "osascript",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 3000, Enforce: true},
		Actions: []ConnectorAction{
			{ID: "calendar.read", Group: "read", Title: "读取近期 macOS 日历日程", DefaultPolicy: ActionAllow},
			{ID: "reminders.read", Group: "read", Title: "读取未完成的提醒事项", DefaultPolicy: ActionAllow},
			{ID: "notes.read", Group: "read", Title: "检索与读取 Apple 备忘录", DefaultPolicy: ActionAllow},
			{ID: "calendar.create", Group: "write", Title: "写入新日历日程", DefaultPolicy: ActionAsk, ConfirmLabel: "创建日程", RejectLabel: "取消"},
			{ID: "reminders.create", Group: "write", Title: "新建系统提醒事项", DefaultPolicy: ActionAsk, ConfirmLabel: "创建提醒", RejectLabel: "取消"},
			{ID: "notes.create", Group: "write", Title: "新建 Apple 备忘录", DefaultPolicy: ActionAsk, ConfirmLabel: "新建备忘录", RejectLabel: "取消"},
			{ID: "pim.delete", Group: "admin", Title: "删除系统日程或备忘录", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# macOS 原生个人信息套件 (`apple-pim`)\n\n纯本机进程间受控调用，零外网依赖、纯内网开箱即用。\n- 读能力（`calendar.read` / `reminders.read` / `notes.read`）默认 Allow；新建能力默认 Ask；删除能力默认 Deny。\n",
	},
	{
		ID:           "obsidian",
		Name:         "Obsidian 本地笔记库",
		Description:  "100% 纯本机受控接入 Obsidian Markdown Vault，自动识别已打开笔记库并保护原稿不被静默改写",
		Aliases:      []string{"vault", "markdown-kb", "双链笔记", "本地知识库"},
		Category:     "knowledge",
		AuthKind:     "local",
		Source:       "curated",
		IntranetMode: "local_offline",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		ConfigFields: []ConnectorConfigField{
			{Key: "vault_path", Label: "Obsidian Vault 本地目录（留空则自动探测）", Placeholder: "/Users/.../Documents/MyVault"},
		},
		Actions: []ConnectorAction{
			{ID: "vault.search", Group: "read", Title: "检索笔记标题与全文片段", DefaultPolicy: ActionAllow},
			{ID: "note.read", Group: "read", Title: "读取指定 Markdown 笔记全文", DefaultPolicy: ActionAllow},
			{ID: "note.create_daily", Group: "write", Title: "向今日 Daily Note 追加记录", DefaultPolicy: ActionAsk, ConfirmLabel: "追加日记", RejectLabel: "取消"},
			{ID: "note.edit", Group: "write", Title: "新建或更新指定笔记文件", DefaultPolicy: ActionAsk, ConfirmLabel: "保存笔记", RejectLabel: "不保存"},
			{ID: "note.delete", Group: "admin", Title: "删除 Vault 内笔记文件", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# Obsidian 本地笔记库 (`obsidian`)\n\n纯本机目录沙箱（严格防符号链接越界），零网络依赖。\n- `vault.search`（`query`）、`note.read`（`path`）、`note.create_daily`（`content`）、`note.edit`（`path`, `content`）。\n",
	},
	{
		ID:           "github",
		Name:         "GitHub / GitHub Enterprise",
		Description:  "受控检索仓库代码、PR、Issues 与 CI 状态（支持公有云与企业内网 GitHub Enterprise BaseURL）",
		Aliases:      []string{"gh", "pr", "issue", "git", "代码仓"},
		Category:     "dev",
		AuthKind:     "token",
		Source:       "curated",
		IntranetMode: "intranet_self_hosted",
		CLIBinary:    "gh",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 80, Burst: 30, PerDay: 5000, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "token", Label: "Personal Access Token（或复用本机 gh 登录态）", Placeholder: "ghp_... / github_pat_...", Secret: true},
			{Key: "base_url", Label: "Enterprise 内网 API 地址（可选）", Placeholder: "https://api.github.com"},
			{Key: "default_owner", Label: "默认 Owner / Org（可选）", Placeholder: "my-org"},
		},
		Actions: []ConnectorAction{
			{ID: "repo.read", Group: "read", Title: "读取仓库代码、Issue、PR 与 CI 状态", CLIPath: "gh pr/issue/run view", DefaultPolicy: ActionAllow},
			{ID: "issue.create", Group: "write", Title: "创建 GitHub Issue", CLIPath: "gh issue create", DefaultPolicy: ActionAsk, ConfirmLabel: "创建 Issue", RejectLabel: "取消"},
			{ID: "pr.comment", Group: "write", Title: "发表 PR / Issue 评论", CLIPath: "gh pr comment", DefaultPolicy: ActionAsk, ConfirmLabel: "发表评论", RejectLabel: "取消"},
			{ID: "pr.create", Group: "write", Title: "创建 Pull Request", CLIPath: "gh pr create", DefaultPolicy: ActionAsk, ConfirmLabel: "创建 PR", RejectLabel: "取消"},
			{ID: "repo.delete", Group: "admin", Title: "删除远程分支或 Release", CLIPath: "gh api -X DELETE", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# GitHub / GitHub Enterprise Connector (`github`)\n\n支持公有 GitHub 与内网自建 GitHub Enterprise（自定义 `base_url`）。代码、Issue、PR 读取默认 Allow；创建 Issue/PR 与发表评论默认 Ask；远程删除默认 Deny。\n",
	},
	{
		ID:           "gitlab",
		Name:         "GitLab（含企业内网自建）",
		Description:  "原生支持企业内网自建 GitLab 实例（REST API v4 / glab CLI），受控管理项目、Merge Request 与 Issue",
		Aliases:      []string{"glab", "mr", "内网代码仓", "gitlab-ce", "gitlab-ee"},
		Category:     "dev",
		AuthKind:     "token",
		Source:       "curated",
		IntranetMode: "intranet_self_hosted",
		CLIBinary:    "glab",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 80, Burst: 30, PerDay: 5000, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "base_url", Label: "内网或云端 GitLab 地址", Placeholder: "https://gitlab.internal.corp"},
			{Key: "token", Label: "GitLab Private / Personal Access Token", Placeholder: "glpat-...", Secret: true},
		},
		Actions: []ConnectorAction{
			{ID: "repo.read", Group: "read", Title: "查询项目列表与仓库文件", DefaultPolicy: ActionAllow},
			{ID: "mr.list", Group: "read", Title: "读取 Merge Requests 与流水线状态", DefaultPolicy: ActionAllow},
			{ID: "issue.list", Group: "read", Title: "读取项目 Issues", DefaultPolicy: ActionAllow},
			{ID: "mr.comment", Group: "write", Title: "在 Merge Request 发表评审评论", DefaultPolicy: ActionAsk, ConfirmLabel: "发表评审", RejectLabel: "取消"},
			{ID: "issue.create", Group: "write", Title: "创建 GitLab Issue", DefaultPolicy: ActionAsk, ConfirmLabel: "创建 Issue", RejectLabel: "取消"},
			{ID: "repo.delete", Group: "admin", Title: "删除分支或项目资源", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# GitLab 内网/云端 Connector (`gitlab`)\n\n专为企业内网自建 GitLab 打造：填写内网 `base_url` 与 `glpat-...` Token 即可纯内网直连 REST API v4。\n",
	},
	{
		ID:           "jira",
		Name:         "Jira（含企业内网自建）",
		Description:  "支持企业内网 Jira Server / Data Center 与 Jira Cloud，按 JQL 受控检索需求缺陷并审批流转",
		Aliases:      []string{"atlassian", "jql", "缺陷库", "需求单"},
		Category:     "dev",
		AuthKind:     "token",
		Source:       "curated",
		IntranetMode: "intranet_self_hosted",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 2500, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "base_url", Label: "内网或云端 Jira 地址", Placeholder: "https://jira.internal.corp"},
			{Key: "email", Label: "账号邮箱（Cloud Basic 鉴权可选；内网 PAT 可留空）", Placeholder: "dev@company.com"},
			{Key: "token", Label: "Personal Access Token / API Token", Placeholder: "PAT 或 API Token", Secret: true},
		},
		Actions: []ConnectorAction{
			{ID: "issue.search", Group: "read", Title: "按 JQL 检索工单与迭代进度", DefaultPolicy: ActionAllow},
			{ID: "issue.read", Group: "read", Title: "读取单个工单详情与评论", DefaultPolicy: ActionAllow},
			{ID: "issue.create", Group: "write", Title: "新建需求或缺陷工单", DefaultPolicy: ActionAsk, ConfirmLabel: "创建工单", RejectLabel: "取消"},
			{ID: "issue.comment", Group: "write", Title: "添加工单备注评论", DefaultPolicy: ActionAsk, ConfirmLabel: "发表备注", RejectLabel: "取消"},
			{ID: "issue.transition", Group: "write", Title: "流转工单状态", DefaultPolicy: ActionAsk, ConfirmLabel: "确认流转", RejectLabel: "取消"},
			{ID: "issue.delete", Group: "admin", Title: "删除工单", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# Jira 内网/云端 Connector (`jira`)\n\n兼容企业内网 Jira Server/DC（Bearer PAT）与 Jira Cloud（Email + API Token）。JQL 查询默认 Allow，建单、评论与状态流转默认 Ask。\n",
	},
	{
		ID:           "email",
		Name:         "企业内网 / 个人邮箱 (IMAP/SMTP)",
		Description:  "纯 Go 直连企业内网邮件服务器（Exchange / 自建 IMAP）或主流邮箱，发信强制触发人工审批",
		Aliases:      []string{"imap", "smtp", "mail", "exchange", "企业邮箱"},
		Category:     "comms",
		AuthKind:     "token",
		Source:       "curated",
		IntranetMode: "intranet_self_hosted",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 30, Burst: 10, PerDay: 500, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "email", Label: "邮箱地址", Placeholder: "you@company.internal"},
			{Key: "password", Label: "客户端专用密码 / 授权码", Placeholder: "应用专用密码", Secret: true},
			{Key: "imap_host", Label: "IMAP 服务器（如 mail.internal.corp:993）", Placeholder: "imap.company.com:993"},
			{Key: "smtp_host", Label: "SMTP 服务器（如 mail.internal.corp:465）", Placeholder: "smtp.company.com:465"},
		},
		Actions: []ConnectorAction{
			{ID: "mail.list", Group: "read", Title: "列出收件箱最新邮件", DefaultPolicy: ActionAllow},
			{ID: "mail.search", Group: "read", Title: "按关键词搜索邮件", DefaultPolicy: ActionAllow},
			{ID: "mail.read", Group: "read", Title: "读取单封邮件正文", DefaultPolicy: ActionAllow},
			{ID: "mail.send", Group: "write", Title: "发送或回复对外邮件", DefaultPolicy: ActionAsk, ConfirmLabel: "发送邮件", RejectLabel: "不发送"},
			{ID: "mail.delete", Group: "admin", Title: "删除服务器邮件", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# 企业内网 / 个人邮箱 Connector (`email`)\n\n纯本地直连指定 IMAP/SMTP 地址（支持纯内网邮件系统，无云中转）。读信与搜索默认 Allow，对外发信（`mail.send`）强制 Ask 审批。\n",
	},
	{
		ID:           "linear",
		Name:         "Linear",
		Description:  "通过 API Key 纯出站追踪 Linear 需求、Cycle 排期与 Issue 流转状态（无需公网 IP）",
		Aliases:      []string{"roadmap", "sprint", "需求看板"},
		Category:     "dev",
		AuthKind:     "api_key",
		Source:       "curated",
		IntranetMode: "outbound_only",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 2000, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "token", Label: "Linear Personal API Key", Placeholder: "lin_api_...", Secret: true},
		},
		Actions: []ConnectorAction{
			{ID: "issue.read", Group: "read", Title: "查询 Issue、Cycle 与项目进度", DefaultPolicy: ActionAllow},
			{ID: "issue.create", Group: "write", Title: "创建 Issue", DefaultPolicy: ActionAsk, ConfirmLabel: "创建 Issue", RejectLabel: "取消"},
			{ID: "issue.update", Group: "write", Title: "更新 Issue 状态或指派人", DefaultPolicy: ActionAsk, ConfirmLabel: "更新状态", RejectLabel: "取消"},
			{ID: "issue.delete", Group: "admin", Title: "删除 Issue", DefaultPolicy: ActionDeny},
		},
	},
	{
		ID:           "slack",
		Name:         "Slack",
		Description:  "通过 Bot Token 或 Incoming Webhook 纯出站读取频道摘要或受控投递消息（无需公网回调）",
		Aliases:      []string{"slackbot", "频道消息"},
		Category:     "comms",
		AuthKind:     "token",
		Source:       "curated",
		IntranetMode: "outbound_only",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 40, Burst: 15, PerDay: 1200, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "token", Label: "Slack Bot / User Token（可选）", Placeholder: "xoxb-...", Secret: true},
			{Key: "webhook_url", Label: "Incoming Webhook URL（可选）", Placeholder: "https://hooks.slack.com/services/...", Secret: true},
		},
		Actions: []ConnectorAction{
			{ID: "channel.read", Group: "read", Title: "列出频道并读取最近讨论", DefaultPolicy: ActionAllow},
			{ID: "message.search", Group: "read", Title: "检索历史讨论消息", DefaultPolicy: ActionAllow},
			{ID: "message.post", Group: "write", Title: "在频道发送消息", DefaultPolicy: ActionAsk, ConfirmLabel: "发送消息", RejectLabel: "取消"},
		},
	},
	{
		ID:           "local-data",
		Name:         "本地数据源（目录 / SQLite）",
		Description:  "100% 纯本机内网可用：以零拷贝受控边界挂载外部共享目录或只读查询 SQLite 数据库",
		Aliases:      []string{"sqlite", "folder", "local-db", "本地数据库", "nas"},
		Category:     "local",
		AuthKind:     "local",
		Source:       "curated",
		IntranetMode: "local_offline",
		CLIBinary:    "sqlite3",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		ConfigFields: []ConnectorConfigField{
			{Key: "root_path", Label: "受控目录路径（支持本机或已挂载内网 NAS 目录）", Placeholder: "/Users/.../SharedDocs"},
			{Key: "db_path", Label: "只读 SQLite 数据库文件路径（可选）", Placeholder: "/Users/.../analytics.db"},
		},
		Actions: []ConnectorAction{
			{ID: "fs.read", Group: "read", Title: "只读检索与读取受控目录文件", DefaultPolicy: ActionAllow},
			{ID: "sqlite.query", Group: "read", Title: "执行只读 SQL 查询 (SELECT)", DefaultPolicy: ActionAllow},
			{ID: "fs.write", Group: "write", Title: "写入或修改受控目录文件", DefaultPolicy: ActionDeny, ConfirmLabel: "允许写入", RejectLabel: "拒绝"},
		},
	},
	{
		ID:           "google-workspace",
		Name:         "Google Workspace（Docs / Calendar / Gmail）",
		Description:  "采用桌面端 127.0.0.1 本机回环授权或 Access Token，无需公网 IP（需客户端可出站访问 Google API；纯隔离内网请改用飞书/Obsidian/本机套件）",
		Aliases:      []string{"gdocs", "gsheets", "gmail", "gdrive", "gcal", "谷歌文档"},
		Category:     "workspace",
		AuthKind:     "oauth",
		Source:       "curated",
		IntranetMode: "outbound_only",
		CLIBinary:    "gws-connector",
		Status:       ConnDisconnected,
		Permission:   PermReadOnly,
		Quota:        &ConnectorQuota{PerMinute: 60, Burst: 20, PerDay: 1000, Enforce: true},
		ConfigFields: []ConnectorConfigField{
			{Key: "token", Label: "OAuth Access Token（或通过本机 gws-connector 回环登录）", Placeholder: "ya29....", Secret: true},
		},
		Actions: []ConnectorAction{
			{ID: "docs.read", Group: "read", Title: "读取 Google Docs / Drive 文档", DefaultPolicy: ActionAllow},
			{ID: "gmail.read", Group: "read", Title: "检索与阅读 Gmail 邮件", DefaultPolicy: ActionAllow},
			{ID: "calendar.read", Group: "read", Title: "读取 Google Calendar 日程", DefaultPolicy: ActionAllow},
			{ID: "docs.create_private", Group: "write", Title: "创建私有草稿文档", DefaultPolicy: ActionAllow, ConfirmLabel: "创建文档", RejectLabel: "不创建"},
			{ID: "docs.edit_shared", Group: "write", Title: "编辑共享 Google Docs", DefaultPolicy: ActionAsk, ConfirmLabel: "确认编辑", RejectLabel: "不编辑"},
			{ID: "gmail.send", Group: "write", Title: "发送或回复对外邮件", DefaultPolicy: ActionAsk, ConfirmLabel: "发送邮件", RejectLabel: "不发送"},
			{ID: "drive.delete", Group: "admin", Title: "删除 Drive 文件", DefaultPolicy: ActionDeny},
		},
		DocMarkdown: "# Google Workspace Connector (`google-workspace`)\n\n- **内网与无公网说明**：桌面端采用 `http://127.0.0.1:<随机端口>` Loopback OAuth 或 Bearer Token 出站调用 `docs.googleapis.com` / `www.googleapis.com`，**完全不需要公网服务器或回调域名**；但若所在内网完全阻断外网访问 Google，该连接器会自动提示不可达，请改用飞书、本机日历/备忘录、Obsidian 或内网邮箱。\n- 编辑共享文档前必须经过用户批准；删除默认 Deny。\n",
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
			if saved.IntranetMode == "" {
				saved.IntranetMode = base.IntranetMode
			}
			if len(saved.ConfigFields) == 0 && len(base.ConfigFields) > 0 {
				saved.ConfigFields = slices.Clone(base.ConfigFields)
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
		ri, okI := curatedRank(out[i].ID)
		rj, okJ := curatedRank(out[j].ID)
		if okI && okJ && ri != rj {
			return ri < rj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func curatedRank(id string) (int, bool) {
	for idx, cc := range curatedConnectors {
		if cc.ID == id {
			return idx, true
		}
	}
	return 0, false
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
