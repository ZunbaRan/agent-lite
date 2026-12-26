package sandbox

import (
	"fmt"
	"strings"
)

// Tool-name classification for everything that is not one of the built-in
// filesystem / shell tools (read, write, edit, bash, ...).
//
// MCP tools reach the permission guard as mcp__<server>__<tool>. The app's own
// in-process servers are "lite" (core), "studio" (deferred) and "worker" (the
// background worker variant); pi-go may also surface lite tools with the
// "mcp__lite__" prefix trimmed, so internal tools are recognized both with an
// internal prefix and by bare name (knownInternalTools).
//
// Policy per mode (catastrophic / Private Bot vault checks run before this):
//
//	                     | ask             | auto-safe        | full
//	read-only internal   | allow (low)     | allow (low)      | allow (low)
//	other internal       | ask (medium)    | allow (medium)   | allow (medium)
//	external mcp__x__y   | ask (medium)    | allow (medium)   | allow (medium)
//	unknown bare tool    | ask (medium)    | ask (medium)     | allow (medium)
//	bg_proc_start        | bash classifier on input["command"], every mode
//	terminal_exec        | bash classifier on input["command"], every mode
//	terminal_read        | allow (low): reads the user's shared terminal
//	hashline_read/_edit  | read / write classifier on input["path"]
//
// terminal_exec types its command into the user's shared sidebar terminal,
// whose shell is wherever the user left it, not in the session's workspace,
// so no path in the command counts as inside the workspace (see
// classifyTerminalExec). The pi-go ext/hashline tools reach this file
// because they are not among the built-in filesystem tool names; they are
// classified without workspace roots too, so outside full mode they ask.
//
// Auto-safe keeps internal tools allowed because each one already runs
// through mcpserver's BeforeTool and pops its own confirm card for destructive
// operations. External MCP tools also stay allowed in auto-safe: that matches
// the effective behavior users had before (a blanket mcp__ pass-through in the
// guard), and auto-safe's contract is "ask on filesystem/shell risk", which
// the external server's own tool surface is outside of. Ask mode is the
// opt-in for confirming every external or mutating call. Bare names that are
// neither built-ins nor known internal tools (pi-go runtime tools such as
// subagent or bg_task_dispatch, or a tool added later) keep the fail-closed
// default of asking outside full mode.

// internalMCPServers are the in-process MCP servers owned by Agent Lite.
var internalMCPServers = map[string]bool{
	"lite":   true,
	"studio": true,
	"worker": true,
}

// knownInternalTools lists the tools registered by internal/mcpserver, so a
// bare (prefix-trimmed) name is still recognized as internal.
var knownInternalTools = map[string]bool{
	"a2a_manage": true, "app_control": true, "artifact_comment": true, "artifact_manage": true,
	"artifact_studio": true, "artifact_visual_qa": true, "bg_task_read": true, "bot_admin": true,
	"calendar_manage": true, "catalog_list": true, "chat_session": true, "clip_copy": true,
	"close_fragment": true, "connector_execute": true, "connector_manage": true, "delegate_work": true,
	"desktop_act": true, "desktop_inspect": true, "desktop_screenshot": true, "drop_pack": true,
	"email_connector": true, "github_connector": true, "ideas_manage": true, "image_ocr": true,
	"inbox_manage": true, "list_bots": true, "memory": true, "message_bot": true,
	"module_control": true, "note_add": true, "note_bot": true, "note_delete": true,
	"note_search": true, "open_fragment": true, "plugin_create": true, "plugin_records": true,
	"plugin_templates": true, "plugin_uninstall": true, "plugin_validate": true, "post_to_group": true,
	"project_space": true, "quick_calc": true, "read_group_chat": true, "read_own_chat": true,
	"reminder_cancel": true, "reminder_list": true, "reminder_set": true, "rules_manage": true,
	"schedule_manage": true, "send_file": true, "send_media": true, "send_widget": true,
	"session_search": true, "show_card": true, "show_chips": true, "skill_read": true,
	"snippet_add": true, "snippet_delete": true, "snippet_list": true, "strict_office": true,
	"timer_cancel": true, "timer_list": true, "timer_start": true, "todo_add": true,
	"terminal_exec": true, "terminal_read": true,
	"todo_complete": true, "todo_delete": true, "todo_list": true, "todo_update": true,
	"ui_control": true, "update_fragment": true, "use_pack": true, "web_search": true,
	"wiki_manage": true,
}

// readOnlyTools never mutate user data, run commands, or reach the network;
// they are allowed in every mode. Includes pi-go runtime status/read tools.
var readOnlyTools = map[string]bool{
	"quick_calc": true, "tool_search": true, "skill_read": true, "catalog_list": true,
	"show_chips": true, "show_card": true, "open_fragment": true, "close_fragment": true,
	"session_search": true, "note_search": true, "todo_list": true, "reminder_list": true,
	"timer_list": true, "snippet_list": true, "list_bots": true, "read_group_chat": true,
	"read_own_chat": true, "plugin_templates": true, "plugin_validate": true,
	"bg_task_read": true, "bg_task_status": true, "bg_proc_status": true, "bg_proc_logs": true,
	// Local read of the user's shared terminal: what the user already sees.
	"terminal_read": true,
}

// actionTools are internal multi-action tools whose read-only actions
// (readOnlyActions) are allowed in every mode.
var actionTools = map[string]bool{
	"memory": true, "project_space": true, "wiki_manage": true, "inbox_manage": true,
	"a2a_manage": true, "schedule_manage": true, "calendar_manage": true, "ideas_manage": true,
	"rules_manage": true, "artifact_manage": true, "artifact_comment": true,
	"connector_manage": true, "chat_session": true, "ui_control": true,
	"module_control": true, "plugin_records": true, "bot_admin": true,
}

var readOnlyActions = map[string]bool{
	"list": true, "get": true, "read": true, "search": true, "status": true,
	"index": true, "history": true, "receipts": true, "versions": true, "diff": true,
	"read_notes": true, "read_rules": true, "read_subpage": true, "read_doc": true,
	// memory's routed sub-actions
	"session_search": true, "wiki_index": true, "wiki_read": true, "wiki_search": true,
	"project_list": true, "project_notes": true,
}

// shellLikeTools run their input as a shell command line.
var shellLikeTools = map[string]bool{
	"bash": true, "shell": true, "exec": true, "run_command": true, "terminal": true,
	"bg_proc_start": true,
	// Typed into the user's shared sidebar terminal (mcpserver terminal_exec).
	"terminal_exec": true,
}

// hashlineReadTools and hashlineEditTools are the pi-go ext/hashline tools
// under their default names; with OverrideBuiltin they are "read" and
// "edit", which the built-in classifier already covers.
var (
	hashlineReadTools = map[string]bool{"hashline_read": true}
	hashlineEditTools = map[string]bool{"hashline_edit": true}
)

// builtinFSTools are the built-in filesystem tools.
var builtinFSTools = map[string]bool{
	"read": true, "read_file": true, "view_file": true, "list_dir": true, "glob": true,
	"grep": true, "search": true, "ls": true, "find": true,
	"write": true, "write_file": true, "edit": true, "edit_file": true, "patch": true,
	"replace_file_content": true, "multi_edit": true,
}

// ParseMCPToolName splits mcp__<server>__<tool>. ok is false for names that
// are not MCP-prefixed. The server is lowercased; tool may be empty.
func ParseMCPToolName(name string) (server, tool string, ok bool) {
	n := strings.ToLower(strings.TrimSpace(name))
	rest, found := strings.CutPrefix(n, "mcp__")
	if !found || rest == "" {
		return "", "", false
	}
	server, tool, _ = strings.Cut(rest, "__")
	if server == "" {
		return "", "", false
	}
	return server, tool, true
}

// NormalizeToolName lowercases and trims name and strips an internal server
// prefix (mcp__lite__, mcp__studio__, mcp__worker__). External MCP names are
// returned lowercased with their prefix intact.
func NormalizeToolName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if server, tool, ok := ParseMCPToolName(n); ok && internalMCPServers[server] && tool != "" {
		return tool
	}
	return n
}

// IsExternalMCPTool reports whether name is an mcp__<server>__<tool> from a
// server that is not one of Agent Lite's own.
func IsExternalMCPTool(name string) bool {
	server, _, ok := ParseMCPToolName(name)
	return ok && !internalMCPServers[server]
}

// IsInternalTool reports whether name is one of Agent Lite's own MCP tools,
// either with an internal server prefix or by its bare registered name.
func IsInternalTool(name string) bool {
	if server, tool, ok := ParseMCPToolName(name); ok {
		return internalMCPServers[server] && tool != ""
	}
	return knownInternalTools[NormalizeToolName(name)]
}

// IsReadOnlyToolCall reports whether a non-external tool call is read-only:
// a tool in readOnlyTools, or a multi-action tool with a read-only action.
func IsReadOnlyToolCall(name string, input map[string]any) bool {
	if IsExternalMCPTool(name) {
		return false
	}
	base := NormalizeToolName(name)
	if readOnlyTools[base] {
		return true
	}
	if actionTools[base] {
		act := strings.ToLower(extractString(input, "action"))
		return act != "" && readOnlyActions[act]
	}
	return false
}

// GrantNamespace returns the key under which a user's one-time approval of
// toolName may be remembered (and reused) for a while, and whether this
// decision may use such a grant at all. External MCP tools share one grant
// per server ("mcp__<server>"); other tools are granted by normalized name.
// Shell-like and built-in filesystem tools are never granted by namespace,
// and neither is any High or Critical risk decision: those always prompt.
func GrantNamespace(toolName string, dec Decision) (string, bool) {
	if dec.Deny || dec.RiskLevel == RiskHigh || dec.RiskLevel == RiskCritical {
		return "", false
	}
	if server, _, ok := ParseMCPToolName(toolName); ok && !internalMCPServers[server] {
		return "mcp__" + server, true
	}
	base := NormalizeToolName(toolName)
	if base == "" || shellLikeTools[base] || builtinFSTools[base] {
		return "", false
	}
	return base, true
}

// classifyNonBuiltinTool classifies MCP and other non-filesystem, non-shell
// tools; see the policy table at the top of this file.
func classifyNonBuiltinTool(mode Mode, toolName string, input map[string]any) Decision {
	if server, _, ok := ParseMCPToolName(toolName); ok && !internalMCPServers[server] {
		switch mode {
		case ModeFull:
			return allow(RiskMedium, fmt.Sprintf("full mode allows external MCP tool %q", toolName))
		case ModeAutoSafe:
			return allow(RiskMedium, fmt.Sprintf("auto-safe allows external MCP tool %q from server %q", toolName, server))
		default:
			return ask(RiskMedium, fmt.Sprintf("ask mode requires confirmation for external MCP tool %q (server %q)", toolName, server))
		}
	}
	switch base := NormalizeToolName(toolName); {
	case base == "terminal_exec":
		return classifyTerminalExec(mode, input)
	case hashlineReadTools[base]:
		return classifyReadTool(mode, "", nil, input)
	case hashlineEditTools[base]:
		return classifyWriteTool(mode, "", nil, input)
	}
	if IsReadOnlyToolCall(toolName, input) {
		return allow(RiskLow, fmt.Sprintf("read-only tool %q allowed", NormalizeToolName(toolName)))
	}
	if IsInternalTool(toolName) {
		switch mode {
		case ModeFull:
			return allow(RiskMedium, fmt.Sprintf("full mode allows tool %q", toolName))
		case ModeAutoSafe:
			return allow(RiskMedium, fmt.Sprintf("auto-safe allows Agent Lite tool %q (guarded by its own confirm cards)", toolName))
		default:
			return ask(RiskMedium, fmt.Sprintf("ask mode requires confirmation for Agent Lite tool %q", toolName))
		}
	}
	if mode == ModeFull {
		return allow(RiskMedium, fmt.Sprintf("full mode allows tool %q", toolName))
	}
	return ask(RiskMedium, fmt.Sprintf("unclassified tool %q requires confirmation in %s mode", toolName, mode))
}

// terminalRoots stands for "no workspace" when a terminal_exec command is
// classified: nothing can be inside it. An empty list of roots would not do,
// since the bash classifier skips its path checks when it has none.
var terminalRoots = []string{"/dev/null/agent-lite-shared-terminal"}

// classifyTerminalExec runs terminal_exec's "command" through the bash risk
// classifier, like bash and bg_proc_start: catastrophic commands are denied
// in every mode, ask mode asks, auto-safe allows only what it can tell is
// safe, and full mode allows the rest.
//
// The command runs in the shell of the user's shared terminal, whose
// working directory the user (or an earlier command) may have changed, so a
// path cannot be taken for one inside the workspace. Every path the
// classifier checks therefore counts as outside it: in auto-safe mode,
// reading a file by an absolute or home path, cd and redirections ask,
// where bash would allow them inside the workspace.
func classifyTerminalExec(mode Mode, input map[string]any) Decision {
	return classifyBashCommand(mode, "", terminalRoots, extractString(input, "command", "cmd", "script"))
}
