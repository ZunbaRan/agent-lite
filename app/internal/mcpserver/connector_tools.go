package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"agentlite/internal/sysmgr"
)

// SetConnectorStore connects the independent ConnectorStore (compatible with
// Claude Code / Codex / Antigravity Plugin+MCP packages) to the MCP server.
func (s *Server) SetConnectorStore(cs *sysmgr.ConnectorStore) {
	s.connStore = cs
}

func (s *Server) addConnectorTools() {
	handler := func(ctx context.Context, in struct {
		Action     string            `json:"action" jsonschema:"list, request_connect, import_plugin, set_permission, pause, resume, or disconnect"`
		ID         string            `json:"id,omitempty" jsonschema:"connector ID (e.g. feishu, google-workspace, github, notion, linear, local-data, or imported plugin ID)"`
		Reason     string            `json:"reason,omitempty" jsonschema:"for request_connect: one concise sentence explaining what connecting immediately unlocks for the user"`
		PluginDir  string            `json:"plugin_dir,omitempty" jsonschema:"for import_plugin: absolute path to a standard Claude Code / Codex / Antigravity plugin directory (plugin.json + mcp.json + skills/)"`
		Permission string            `json:"permission,omitempty" jsonschema:"for set_permission: read_only or read_write"`
		Config     map[string]string `json:"config,omitempty" jsonschema:"optional config keys such as mcp_url"`
	}) (*Result, any, error) {
		if s.connStore == nil {
			return fail("connector store is not configured")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "list"
		}
		if isBGWorker(ctx) && act != "list" {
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
			return fail("connector action must be list, request_connect, import_plugin, set_permission, pause, resume, or disconnect; got %q", act)
		}
	}
	addOn(s, "connector_manage", "Manage independent Just-in-Time Connectors (compatible with Claude Code / Codex / Antigravity Plugin+MCP packages; NOT apps or artifacts). Use request_connect to pop a 1-Click Read-only authorization card when an unconnected external service is needed.", handler, s.srv, s.studioSrv, s.workerSrv)
}
