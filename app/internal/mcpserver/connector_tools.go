package mcpserver

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"agentlite/internal/sysmgr"
)

type connectorRuntimeOpts struct {
	settingsPath string
	emailTLS     *tls.Config
}

var connectorOptsByServer sync.Map // map[*Server]*connectorRuntimeOpts

// SetConnectorSettingsPath overrides the setting.json path used by github_connector
// and email_connector on this Server (primarily for isolated tests).
func (s *Server) SetConnectorSettingsPath(path string) {
	opts := s.getConnectorOpts()
	opts.settingsPath = strings.TrimSpace(path)
}

// SetConnectorEmailTLSConfig overrides TLS verification for email_connector on
// this Server (primarily for local self-signed TLS server tests).
func (s *Server) SetConnectorEmailTLSConfig(tlsCfg *tls.Config) {
	opts := s.getConnectorOpts()
	opts.emailTLS = tlsCfg
}

func (s *Server) getConnectorOpts() *connectorRuntimeOpts {
	if v, ok := connectorOptsByServer.Load(s); ok {
		return v.(*connectorRuntimeOpts)
	}
	opts := &connectorRuntimeOpts{}
	actual, _ := connectorOptsByServer.LoadOrStore(s, opts)
	return actual.(*connectorRuntimeOpts)
}

type connectorSettingsDisk struct {
	GitHub sysmgr.GitHubConnectorConfig `json:"github"`
	Email  sysmgr.EmailConnectorConfig  `json:"email"`
}

func (s *Server) loadConnectorSettings() connectorSettingsDisk {
	path := ""
	if v, ok := connectorOptsByServer.Load(s); ok {
		path = v.(*connectorRuntimeOpts).settingsPath
	}
	if path == "" {
		path = strings.TrimSpace(os.Getenv("AGENT_LITE_CONFIG"))
	}
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			path = filepath.Join(home, ".agent_lite", "setting.json")
		}
	}
	var out connectorSettingsDisk
	if path == "" {
		return out
	}
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// SetConnectorStore connects the independent ConnectorStore (compatible with
// Claude Code / Codex / Antigravity Plugin+MCP packages) to the MCP server.
func (s *Server) SetConnectorStore(cs *sysmgr.ConnectorStore) {
	s.connStore = cs
}

func (s *Server) addConnectorTools() {
	handler := func(ctx context.Context, in struct {
		Action     string            `json:"action" jsonschema:"list, read_doc, probe, configure, request_connect, import_plugin, set_permission, pause, resume, or disconnect"`
		ID         string            `json:"id,omitempty" jsonschema:"connector ID (e.g. feishu, wechat, notion, apple-pim, obsidian, github, gitlab, jira, email, linear, slack, local-data, google-workspace, or custom-<slug>)"`
		Reason     string            `json:"reason,omitempty" jsonschema:"for request_connect: one concise sentence explaining what connecting immediately unlocks for the user"`
		PluginDir  string            `json:"plugin_dir,omitempty" jsonschema:"for import_plugin: absolute path to a standard Claude Code / Codex / Antigravity plugin directory (plugin.json + mcp.json + skills/)"`
		Permission string            `json:"permission,omitempty" jsonschema:"for set_permission: read_only or read_write"`
		Config     map[string]string `json:"config,omitempty" jsonschema:"optional config keys (e.g. vault_path, root_path, base_url, webhook_url, mcp_url)"`
	}) (*Result, any, error) {
		if s.connStore == nil {
			return fail("connector store is not configured")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "list"
		}
		if isBGWorker(ctx) && act != "list" && act != "read_doc" && act != "probe" {
			return fail("background workers have read-only access to connector_manage (action=%q blocked)", act)
		}

		switch act {
		case "list":
			list := s.connStore.List()
			var sb strings.Builder
			fmt.Fprintf(&sb, "Connectors (%d — independent external data/service pipelines, NOT apps or artifacts):\n", len(list))
			for _, c := range list {
				extra := ""
				if len(c.MCPServers) > 0 {
					extra += fmt.Sprintf(" mcp:%d", len(c.MCPServers))
				}
				if len(c.SkillIDs) > 0 {
					extra += fmt.Sprintf(" skills:%d", len(c.SkillIDs))
				}
				if c.HooksCount > 0 {
					extra += fmt.Sprintf(" hooks:%d", c.HooksCount)
				}
				fmt.Fprintf(&sb, "- [%s] %s (%s | %s | %s%s) — %s\n", c.ID, c.Name, c.Status, c.Permission, c.Source, extra, c.Description)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"connectors": list})

		case "read_doc":
			doc, err := s.connStore.ReadDoc(in.ID)
			if err != nil {
				return fail("%v", err)
			}
			conn, _ := s.connStore.Get(in.ID)
			return textResult(doc, map[string]any{"id": conn.ID, "status": conn.Status, "permission": conn.Permission, "doc": doc})

		case "probe":
			pr, err := s.connStore.ProbeEnvironment(in.ID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("[%s] ready=%v — %s", pr.ConnectorID, pr.Ready, pr.Detail), pr)

		case "configure":
			if len(in.Config) == 0 {
				return fail("config map is required for action=configure")
			}
			updated, err := s.connStore.UpdateConfig(in.ID, in.Config)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已更新连接器「%s」配置项。", updated.Name), updated)

		case "request_connect":
			// Muse-style Just-in-Time 1-Click Connector card (PRD CON-01 / CON-03).
			conn, ok := s.connStore.Get(in.ID)
			if !ok {
				return fail("unknown connector %q (call connector_manage action=\"list\" or import_plugin first)", in.ID)
			}
			if conn.Status == sysmgr.ConnConnected {
				s.connStore.RecordAccess(conn.ID, "check", "already connected")
				return textResult(fmt.Sprintf("连接器「%s」已处于连接状态（权限：%s）。", conn.Name, conn.Permission), conn)
			}
			reason := strings.TrimSpace(in.Reason)
			if reason == "" {
				reason = conn.Description
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("连接「%s」（默认仅只读）？", conn.Name),
				Items: []string{
					"本次解锁用途：" + reason,
					"默认权限档位：Read-only（仅只读，绝不自动对外发信或修改数据）",
					"随时可在「连接器」卡片一键暂停或断开并吊销凭证",
				},
				Verb:   "1-Click 连接（只读）",
				Detail: "Just-in-Time Connector（独立管道，兼容标准 Plugin/MCP 规范）。",
			}) {
				return textResult("rejected by user (do not nag again unless the user asks to connect)", map[string]any{"rejected": true})
			}
			connected, err := s.connStore.Connect(conn.ID, in.Config)
			if err != nil {
				return fail("%v", err)
			}
			s.connStore.RecordAccess(connected.ID, "connect", reason)
			return textResult(fmt.Sprintf("已按需连接「%s」（当前权限：Read-only 仅只读）。", connected.Name), connected)

		case "import_plugin":
			if strings.TrimSpace(in.PluginDir) == "" {
				return fail("plugin_dir is required for import_plugin")
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: "导入标准 Plugin/MCP 连接器？",
				Items: []string{
					"目录：" + strings.TrimSpace(in.PluginDir),
					"将解析 plugin.json / mcp.json / skills/ 并以 Read-only（仅只读）模式接入",
					"所有 MCP 工具自动设为 deferred 暴露（不增加核心上下文负担）",
				},
				Verb: "导入并连接（只读）",
			}) {
				return textResult("rejected by user", map[string]any{"rejected": true})
			}
			imp, err := s.connStore.ImportPluginDir(in.PluginDir, true)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已导入并连接标准 Plugin 连接器 [%s] %s（MCP:%d, Skills:%d, Hooks:%d, 权限:read_only）",
				imp.ID, imp.Name, len(imp.MCPServers), len(imp.SkillIDs), imp.HooksCount), imp)

		case "set_permission":
			perm := sysmgr.ConnectorPerm(strings.ToLower(strings.TrimSpace(in.Permission)))
			if perm != sysmgr.PermReadOnly && perm != sysmgr.PermReadWrite {
				return fail("permission must be read_only or read_write; got %q", in.Permission)
			}
			conn, ok := s.connStore.Get(in.ID)
			if !ok {
				return fail("unknown connector %q", in.ID)
			}
			if perm == sysmgr.PermReadWrite && conn.Permission != sysmgr.PermReadWrite {
				// PRD CON-04: escalating from read_only to read_write requires explicit confirmation.
				if !s.confirm(ctx, ConfirmRequest{
					Title: fmt.Sprintf("将连接器「%s」升档为可读写？", conn.Name),
					Items: []string{
						"从 Read-only 切换为 Read-write",
						"注意：即使升档，任何对外发信、改定稿或删除数据仍强制触发确认审批红线",
					},
					Verb: "允许可读写",
				}) {
					return textResult("rejected by user", map[string]any{"rejected": true})
				}
			}
			updated, err := s.connStore.SetPermission(conn.ID, perm)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已更新连接器「%s」权限为 %s。", updated.Name, updated.Permission), updated)

		case "pause":
			updated, err := s.connStore.Pause(in.ID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已暂停连接器「%s」（保留配置，工具已临时停用）。", updated.Name), updated)

		case "resume":
			updated, err := s.connStore.Resume(in.ID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已恢复连接器「%s」（权限：%s）。", updated.Name, updated.Permission), updated)

		case "disconnect":
			updated, err := s.connStore.Disconnect(in.ID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已断开连接器「%s」，已清除凭证并重置为只读默认状态。", updated.Name), updated)

		default:
			return fail("connector action must be list, read_doc, probe, configure, request_connect, import_plugin, set_permission, pause, resume, or disconnect; got %q", act)
		}
	}
	addOn(s, "connector_manage", "Manage independent Muse-style Just-in-Time Connectors (feishu, wechat, notion, apple-pim, obsidian, github, gitlab, jira, email, linear, slack, local-data, google-workspace, or custom connectors). Use read_doc to read CONNECTOR.md (always readable even when disconnected), probe to check local CLI/Vault readiness, or request_connect to pop a 1-Click Read-only authorization card.", handler, s.srv, s.studioSrv, s.workerSrv)

	s.addConnectorExecuteTool()
	s.addGitHubConnectorTool()
	s.addEmailConnectorTool()
}

func (s *Server) evaluateConnectorGate(ctx context.Context, connID, actionID, paramSummary string, savePreapproval bool) (bool, string, error) {
	if s.connStore == nil {
		return true, "", nil
	}
	res := s.connStore.EvaluateAndAuditAction(sysmgr.ConnectorEvalRequest{
		ConnectorID:  connID,
		ActionID:     actionID,
		ParamSummary: paramSummary,
		IsBackground: isBGWorker(ctx),
	})
	if res.Allowed {
		return true, "", nil
	}
	if res.Decision != sysmgr.ActionAsk {
		msg := res.Reason
		if res.ErrorCode != "" {
			msg = fmt.Sprintf("[%s] %s", res.ErrorCode, res.Reason)
		}
		return false, "", fmt.Errorf("%s", msg)
	}
	if isBGWorker(ctx) {
		return false, "", fmt.Errorf("[approval_required_in_background] %s requires interactive user approval or an exact parameter preapproval", actionID)
	}
	conn, _ := s.connStore.Get(connID)
	verb := res.ConfirmLabel
	if verb == "" {
		verb = "批准执行"
	}
	items := []string{
		"连接器：" + conn.Name + " (" + conn.ID + ")",
		"受控动作：" + actionID,
	}
	if strings.TrimSpace(paramSummary) != "" {
		items = append(items, "参数摘要："+paramSummary)
	}
	if !s.confirm(ctx, ConfirmRequest{
		Title:  fmt.Sprintf("允许「%s」执行 %s？", conn.Name, actionID),
		Items:  items,
		Verb:   verb,
		Detail: "Muse 受控连接器逐动作边界保护（拒绝口令：" + res.RejectLabel + "）。",
	}) {
		return false, "rejected by user", nil
	}
	if savePreapproval && strings.TrimSpace(paramSummary) != "" {
		_, _ = s.connStore.GrantPreapproval(conn.ID, actionID, paramSummary, "user")
	}
	recheck := s.connStore.EvaluateAndAuditAction(sysmgr.ConnectorEvalRequest{
		ConnectorID:  connID,
		ActionID:     actionID,
		ParamSummary: paramSummary,
		IsBackground: false,
		ApprovedBy:   "user",
	})
	if !recheck.Allowed {
		return false, "", fmt.Errorf("[%s] %s", recheck.ErrorCode, recheck.Reason)
	}
	return true, "", nil
}

func (s *Server) addConnectorExecuteTool() {
	handler := func(ctx context.Context, in struct {
		ConnectorID     string         `json:"connector_id" jsonschema:"connector ID (e.g. feishu, wechat, notion, apple-pim, obsidian, github, gitlab, jira, email, linear, slack, local-data, google-workspace, or custom-<slug>)"`
		ActionID        string         `json:"action_id" jsonschema:"declared action ID from CONNECTOR.md (e.g. docs.read, msg.send_wecom, page.search, calendar.read, vault.search, mr.list, issue.search, sqlite.query)"`
		Params          map[string]any `json:"params,omitempty" jsonschema:"action parameters object matching CONNECTOR.md"`
		SavePreapproval bool           `json:"save_preapproval,omitempty" jsonschema:"when true and user approves an Ask action, save an exact parameter-hash preapproval for future scheduled runs"`
	}) (*Result, any, error) {
		if s.connStore == nil {
			return fail("connector store is not configured")
		}
		cid := sysmgr.NormalizeSkillID(in.ConnectorID)
		aid := strings.TrimSpace(in.ActionID)
		if cid == "" || aid == "" {
			return fail("connector_id and action_id are required")
		}
		paramBytes, _ := json.Marshal(in.Params)
		paramSum := string(paramBytes)
		if len(paramSum) > 240 {
			paramSum = paramSum[:240]
		}
		ok, rejectedMsg, err := s.evaluateConnectorGate(ctx, cid, aid, paramSum, in.SavePreapproval)
		if err != nil {
			return fail("%v", err)
		}
		if !ok {
			return textResult(rejectedMsg, map[string]any{"rejected": true, "connector_id": cid, "action_id": aid})
		}
		diskCfg := s.loadConnectorSettings()
		outTxt, structured, execErr := s.connStore.ExecuteControlledAction(ctx, cid, aid, in.Params, diskCfg.GitHub, diskCfg.Email)
		if execErr != nil {
			return fail("%v", execErr)
		}
		return textResult(outTxt, structured)
	}
	addOn(s, "connector_execute", "Execute a bounded action declared in a Muse Connector's CONNECTOR.md manifest (enforcing live connection state, background sync gate, per-action Allow/Ask/Deny policy, parameter preapprovals, rate quotas, and audit logs).", handler, s.srv, s.studioSrv, s.workerSrv)
}

func (s *Server) addGitHubConnectorTool() {
	handler := func(ctx context.Context, in struct {
		Action string   `json:"action" jsonschema:"status, test_connection, list_repos, list_issues, list_prs, get_issue, create_issue, or search_code"`
		Owner  string   `json:"owner,omitempty" jsonschema:"repository owner or org (falls back to configured default_owner)"`
		Repo   string   `json:"repo,omitempty" jsonschema:"repository name (or owner/repo)"`
		State  string   `json:"state,omitempty" jsonschema:"open, closed, or all (default open)"`
		Number int      `json:"number,omitempty" jsonschema:"issue number for get_issue"`
		Title  string   `json:"title,omitempty" jsonschema:"issue title for create_issue"`
		Body   string   `json:"body,omitempty" jsonschema:"issue body for create_issue"`
		Labels []string `json:"labels,omitempty" jsonschema:"optional labels for create_issue"`
		Query  string   `json:"query,omitempty" jsonschema:"search query for search_code"`
		Limit  int      `json:"limit,omitempty" jsonschema:"max items to return (default 20)"`
	}) (*Result, any, error) {
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "status"
		}
		cfg := s.loadConnectorSettings().GitHub
		if act == "status" {
			mode := "read_write"
			if cfg.ReadOnly {
				mode = "read_only"
			}
			return textResult(
				fmt.Sprintf("GitHub connector: enabled=%v, configured=%v, mode=%s, default_owner=%q",
					cfg.Enabled, strings.TrimSpace(cfg.Token) != "", mode, cfg.DefaultOwner),
				map[string]any{
					"enabled":       cfg.Enabled,
					"configured":    strings.TrimSpace(cfg.Token) != "",
					"read_only":     cfg.ReadOnly,
					"default_owner": cfg.DefaultOwner,
					"base_url":      cfg.BaseURL,
				},
			)
		}
		if !cfg.Enabled || strings.TrimSpace(cfg.Token) == "" {
			return fail("GitHub connector is not configured or enabled. Open Extensions -> Connectors -> GitHub to set your Personal Access Token.")
		}
		if isBGWorker(ctx) && act == "create_issue" {
			return fail("background workers have read-only access to github_connector (create_issue blocked)")
		}

		client := sysmgr.NewGitHubClient(cfg)
		if s.connStore != nil {
			if ghConn, ok := s.connStore.Get("github"); ok && ghConn.Status != sysmgr.ConnDisconnected {
				mappedAct := "repo.read"
				if act == "create_issue" {
					mappedAct = "issue.create"
				}
				allowed, rejMsg, gerr := s.evaluateConnectorGate(ctx, "github", mappedAct, strings.TrimSpace(in.Owner+"/"+in.Repo+":"+in.Title), false)
				if gerr != nil {
					return fail("%v", gerr)
				}
				if !allowed {
					return textResult(rejMsg, map[string]any{"rejected": true})
				}
			} else {
				s.connStore.RecordAccess("github", act, strings.TrimSpace(in.Owner+"/"+in.Repo))
			}
		}

		switch act {
		case "test_connection":
			user, err := client.TestConnection(ctx)
			if err != nil {
				return fail("GitHub connection failed: %v", err)
			}
			return textResult(fmt.Sprintf("GitHub connected as @%s (%s)", user.Login, user.Name), user)

		case "list_repos":
			repos, err := client.ListRepos(ctx, in.Owner, in.Limit)
			if err != nil {
				return fail("%v", err)
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "GitHub repositories (%d):\n", len(repos))
			for _, r := range repos {
				vis := "public"
				if r.Private {
					vis = "private"
				}
				fmt.Fprintf(&sb, "- %s (%s, ★%d) %s\n", r.FullName, vis, r.Stars, r.Description)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"repos": repos})

		case "list_issues":
			issues, err := client.ListIssues(ctx, in.Owner, in.Repo, in.State, in.Limit)
			if err != nil {
				return fail("%v", err)
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "GitHub issues (%d):\n", len(issues))
			for _, it := range issues {
				fmt.Fprintf(&sb, "- #%d [%s] %s (@%s) %s\n", it.Number, it.State, it.Title, it.Author, it.HTMLURL)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"issues": issues})

		case "list_prs":
			prs, err := client.ListPullRequests(ctx, in.Owner, in.Repo, in.State, in.Limit)
			if err != nil {
				return fail("%v", err)
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "GitHub pull requests (%d):\n", len(prs))
			for _, pr := range prs {
				fmt.Fprintf(&sb, "- #%d [%s] %s (%s -> %s, @%s) %s\n", pr.Number, pr.State, pr.Title, pr.HeadRef, pr.BaseRef, pr.Author, pr.HTMLURL)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"pull_requests": prs})

		case "get_issue":
			issue, err := client.GetIssue(ctx, in.Owner, in.Repo, in.Number)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(
				fmt.Sprintf("#%d [%s] %s\nAuthor: @%s\nURL: %s\n\n%s", issue.Number, issue.State, issue.Title, issue.Author, issue.HTMLURL, issue.Body),
				issue,
			)

		case "create_issue":
			if cfg.ReadOnly {
				return fail("github connector is in read-only mode (create_issue blocked)")
			}
			target := strings.TrimSpace(in.Repo)
			if o := strings.TrimSpace(in.Owner); o != "" {
				target = o + "/" + target
			} else if cfg.DefaultOwner != "" && !strings.Contains(target, "/") {
				target = cfg.DefaultOwner + "/" + target
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("在 GitHub 仓库 %s 创建 Issue？", target),
				Items: []string{
					"标题：" + strings.TrimSpace(in.Title),
					"仓库：" + target,
				},
				Verb:   "创建 Issue",
				Detail: "GitHub Connector 写入操作需要你明确确认。",
			}) {
				return textResult("rejected by user", map[string]any{"rejected": true})
			}
			issue, err := client.CreateIssue(ctx, in.Owner, in.Repo, in.Title, in.Body, in.Labels)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已创建 GitHub Issue #%d: %s (%s)", issue.Number, issue.Title, issue.HTMLURL), issue)

		case "search_code":
			matches, err := client.SearchCode(ctx, in.Query, in.Limit)
			if err != nil {
				return fail("%v", err)
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "GitHub code matches (%d):\n", len(matches))
			for _, m := range matches {
				fmt.Fprintf(&sb, "- %s: %s (%s)\n", m.Repository, m.Path, m.HTMLURL)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"matches": matches})

		default:
			return fail("github_connector action must be status, test_connection, list_repos, list_issues, list_prs, get_issue, create_issue, or search_code; got %q", act)
		}
	}
	addOn(s, "github_connector", "Query repositories, issues, pull requests, search code, or create issues via the user's configured GitHub connector.", handler, s.srv, s.studioSrv, s.workerSrv)
}

func (s *Server) addEmailConnectorTool() {
	handler := func(ctx context.Context, in struct {
		Action  string   `json:"action" jsonschema:"status, test_connection, list_inbox, search_mail, read_mail, or send_mail"`
		Query   string   `json:"query,omitempty" jsonschema:"search keyword for search_mail"`
		UID     uint32   `json:"uid,omitempty" jsonschema:"IMAP message UID for read_mail"`
		Limit   int      `json:"limit,omitempty" jsonschema:"max emails to list/search (default 20)"`
		To      []string `json:"to,omitempty" jsonschema:"recipient email addresses for send_mail"`
		Subject string   `json:"subject,omitempty" jsonschema:"email subject for send_mail"`
		Body    string   `json:"body,omitempty" jsonschema:"plain-text email body for send_mail"`
	}) (*Result, any, error) {
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "status"
		}
		cfg := sysmgr.ResolveEmailConfig(s.loadConnectorSettings().Email)
		if act == "status" {
			mode := "read_write"
			if cfg.ReadOnly {
				mode = "read_only"
			}
			return textResult(
				fmt.Sprintf("Email connector: enabled=%v, email=%q, preset=%s, mode=%s",
					cfg.Enabled, cfg.Email, cfg.Preset, mode),
				map[string]any{
					"enabled":   cfg.Enabled,
					"email":     cfg.Email,
					"preset":    cfg.Preset,
					"read_only": cfg.ReadOnly,
					"imap_host": cfg.IMAPHost,
					"smtp_host": cfg.SMTPHost,
				},
			)
		}
		if !cfg.Enabled || cfg.Email == "" || cfg.Password == "" {
			return fail("Email connector is not configured or enabled. Open Extensions -> Connectors -> Email to configure your mailbox.")
		}
		if isBGWorker(ctx) && act == "send_mail" {
			return fail("background workers have read-only access to email_connector (send_mail blocked)")
		}

		if s.connStore != nil {
			if emConn, ok := s.connStore.Get("email"); ok && emConn.Status != sysmgr.ConnDisconnected {
				mappedAct := "mail.list"
				switch act {
				case "search_mail":
					mappedAct = "mail.search"
				case "read_mail":
					mappedAct = "mail.read"
				case "send_mail":
					mappedAct = "mail.send"
				}
				allowed, rejMsg, gerr := s.evaluateConnectorGate(ctx, "email", mappedAct, strings.TrimSpace(strings.Join(in.To, ",")+" "+in.Subject+" "+in.Query), false)
				if gerr != nil {
					return fail("%v", gerr)
				}
				if !allowed {
					return textResult(rejMsg, map[string]any{"rejected": true})
				}
			}
		}
		client := sysmgr.NewEmailClient(cfg)
		if v, ok := connectorOptsByServer.Load(s); ok {
			if tlsCfg := v.(*connectorRuntimeOpts).emailTLS; tlsCfg != nil {
				client.SetTLSConfig(tlsCfg)
			}
		}

		switch act {
		case "test_connection":
			res, err := client.TestConnection(ctx)
			if err != nil {
				return fail("Email connection failed: %v", err)
			}
			return textResult(res.Detail, res)

		case "list_inbox":
			msgs, err := client.ListInbox(ctx, in.Limit)
			if err != nil {
				return fail("%v", err)
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Inbox (%d recent emails):\n", len(msgs))
			for _, m := range msgs {
				fmt.Fprintf(&sb, "- [UID %d] %s | From: %s | %s\n", m.UID, m.Subject, m.From, m.Date)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"messages": msgs})

		case "search_mail":
			msgs, err := client.SearchMail(ctx, in.Query, in.Limit)
			if err != nil {
				return fail("%v", err)
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Email search results (%d):\n", len(msgs))
			for _, m := range msgs {
				fmt.Fprintf(&sb, "- [UID %d] %s | From: %s | %s\n", m.UID, m.Subject, m.From, m.Date)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"messages": msgs})

		case "read_mail":
			msg, err := client.ReadMail(ctx, in.UID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(
				fmt.Sprintf("Subject: %s\nFrom: %s\nTo: %s\nDate: %s\nUID: %d\n\n%s",
					msg.Subject, msg.From, msg.To, msg.Date, msg.UID, msg.Body),
				msg,
			)

		case "send_mail":
			if cfg.ReadOnly {
				return fail("email connector is in read-only mode (send_mail blocked)")
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("发送邮件给 %s？", strings.Join(in.To, ", ")),
				Items: []string{
					"发件人：" + cfg.Email,
					"收件人：" + strings.Join(in.To, ", "),
					"主题：" + strings.TrimSpace(in.Subject),
				},
				Verb:   "发送邮件",
				Detail: "对外发送邮件必须经你明确确认。",
			}) {
				return textResult("rejected by user", map[string]any{"rejected": true})
			}
			if err := client.SendMail(ctx, in.To, in.Subject, in.Body); err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已发送邮件至 %s（主题：%s）", strings.Join(in.To, ", "), strings.TrimSpace(in.Subject)), map[string]any{
				"sent":    true,
				"to":      in.To,
				"subject": in.Subject,
			})

		default:
			return fail("email_connector action must be status, test_connection, list_inbox, search_mail, read_mail, or send_mail; got %q", act)
		}
	}
	addOn(s, "email_connector", "Read inbox, search emails, fetch message content, or send email via the user's configured IMAP/SMTP Email connector.", handler, s.srv, s.studioSrv, s.workerSrv)
}
