package plugin

import "strings"

// IsBuiltin reports whether idOrView refers to a first-party built-in Agent
// Lite app or system card that must NEVER be uninstalled by plugin_uninstall.
func IsBuiltin(idOrView string) bool {
	s := strings.ToLower(strings.TrimSpace(idOrView))
	if s == "" {
		return false
	}
	s = strings.TrimPrefix(s, "plugin:")
	if strings.HasPrefix(s, "builtin:") {
		return true
	}
	for _, p := range firstPartyPlugins {
		if strings.EqualFold(p.Manifest.ID, s) || strings.EqualFold(p.Manifest.PrimaryView, s) {
			return true
		}
		if prefix, _, ok := strings.Cut(strings.ToLower(p.Manifest.PrimaryView), ":"); ok && prefix != "" && prefix != "builtin" {
			if s == prefix || strings.HasPrefix(s, prefix+":") {
				return true
			}
		}
	}
	return false
}

// firstPartyPlugins registers every built-in Agent Lite app and system card
// through the exact same Manifest protocol as external L2/L3 plugins.
var firstPartyPlugins = []Plugin{
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "mac-pulse", Name: "Mac Pulse", Description: "Mobile-App-Mode Mac storage analyzer, top space hogs, and live work radar",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "teal", Icon: "hard-drive",
			PrimaryView: "disk:analyzer",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "today", Name: "Today", Description: "Daily brief, overdue items, and evening review",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "teal", Icon: "sun",
			PrimaryView: "today:brief",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "todo", Name: "Todos", Description: "Personal task list with due dates, quick add, and detail editing",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "terracotta", Icon: "circle-check",
			PrimaryView: "todo:list",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "note", Name: "Notes", Description: "Quick notes with instant search and detail view",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "ochre", Icon: "file-text",
			PrimaryView: "note:list",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "reminder", Name: "Reminders", Description: "Scheduled alerts with snooze and desktop notifications",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "iris", Icon: "bell",
			PrimaryView: "reminder:list",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "timer", Name: "Timers & Focus", Description: "Countdown timers and 25-min focus sessions",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "terracotta", Icon: "timer",
			PrimaryView: "timer:list",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "clip", Name: "Clipboard", Description: "Local clipboard history (private, never sent to model)",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "rose", Icon: "clipboard-list",
			PrimaryView: "clip:history",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "snippet", Name: "Snippets", Description: "Reusable text templates with {placeholders}",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "rose", Icon: "code",
			PrimaryView: "snippet:list",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "mcp-manager", Name: "MCP Servers", Description: "Manage in-process and external MCP tool servers",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "slate", Icon: "plug",
			PrimaryView: "builtin:mcp",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "skills-manager", Name: "Skills", Description: "View, create, and toggle agent instruction skills",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "iris", Icon: "sparkles",
			PrimaryView: "builtin:skills",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "settings", Name: "Settings", Description: "Model, language, theme, shortcuts, and privacy",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "slate", Icon: "settings",
			PrimaryView: "builtin:settings",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "trace", Name: "Agent Trace", Description: "Live timeline of thoughts, hooks, and tool calls",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "iris", Icon: "activity",
			PrimaryView: "builtin:trace",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "bg-tasks", Name: "Background Tasks", Description: "Monitor, inspect deliverables, or cancel non-blocking background workers",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "iris", Icon: "cpu",
			PrimaryView: "builtin:tasks",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "calendar", Name: "Calendar & Gantt", Description: "Calendar schedule, Gantt timeline, and linked todos & reminders",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "iris", Icon: "calendar",
			PrimaryView: "calendar:view",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "ideas", Name: "Ideas", Description: "Quiet hourly read-only proactive suggestions inbox",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "ochre", Icon: "lightbulb",
			PrimaryView: "builtin:ideas",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "rules", Name: "Rules Center", Description: "3-tier Rules governance (Mandatory, Optional, Personal) and CTX-05 receipts",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "slate", Icon: "shield-check",
			PrimaryView: "builtin:rules",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "connectors", Name: "Connectors", Description: "Independent external data/service pipelines (Claude Code / Codex / MCP Plugin standard, Read-only JIT)",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "teal", Icon: "plug",
			PrimaryView: "builtin:connectors",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "artifacts", Name: "Artifacts", Description: "Unified library of Apps & Boards, Standalone Interactive UI cards, and formal deliverables",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "iris", Icon: "layers",
			PrimaryView: "builtin:artifacts",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "permissions", Name: "Mac Permissions", Description: "Guide macOS Screen Recording, Accessibility, Full Disk Access, and Notifications permissions",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "iris", Icon: "shield-check",
			PrimaryView: "builtin:permissions",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "inbox", Name: "Inbox", Description: "Unified actionable inbox for LAN A2A messages, approvals, deadline drafts, and triage",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategoryPersonal, Tone: "terracotta", Icon: "inbox",
			PrimaryView: "builtin:inbox",
		},
	},
	{
		Builtin: true,
		Manifest: Manifest{
			ID: "a2a", Name: "LAN A2A", Description: "Manual local-network Agent-to-Agent discovery, identity exposure, and direct messaging",
			Version: "1.0.0", Kind: KindFirstParty, Category: CategorySystem, Tone: "teal", Icon: "globe",
			PrimaryView: "builtin:a2a",
		},
	},
}
