package capability

// builtins are the MVP capabilities (plan §7.2). Prompts that act on text
// put it in {text}, which only the user's click supplies.
var builtins = []Capability{
	{ID: "builtin:catalog", Kind: Open, App: "builtin", Label: "What can you do?",
		When: "the user asks what you can do or seems unsure where to start"},

	// Calendar & Gantt (linked with Todos & Reminders, also independently openable)
	{ID: "calendar:view", Kind: Open, App: "calendar", Label: "Calendar & schedule",
		When: "the user wants to view or manage calendar events, meetings, or schedule linked with todos and reminders"},
	{ID: "calendar:gantt", Kind: Open, App: "calendar", Label: "Gantt timeline",
		When: "the user wants to view a Gantt chart timeline across calendar events, todos, reminders, and projects"},

	// Todos
	{ID: "todo:list", Kind: Open, App: "todo", Label: "Review open todos",
		When: "the user wants to see their todos"},
	{ID: "todo:add", Kind: Ask, App: "todo", Label: "Add a todo",
		Prompt: "I want to add a todo. Ask me what it is in one short line.",
		When:   "the user mentions something they need to do"},
	{ID: "todo:plan-day", Kind: Ask, App: "todo", Label: "Plan my day",
		Prompt: "Plan my day: look at my open todos and today's reminders, suggest an order in a few lines, and offer to set due times.",
		When:   "morning, or the user asks what to do first"},
	{ID: "todo:from-text", Kind: Ask, App: "todo", Label: "Make todos from this",
		Prompt: "Make todos from this text. Split it into separate tasks, keep them short, add due dates only when the text gives them, and add them all in one todo_add call:\n\n{text}",
		Needs:  []string{"text"}},
	{ID: "todo:clean-done", Kind: Ask, App: "todo", Label: "Clear finished todos",
		Prompt: "Delete all my finished todos.",
		When:   "there are several finished todos"},

	// Notes
	{ID: "note:capture", Kind: Ask, App: "note", Label: "Save a quick note",
		Prompt: "I want to save a quick note. Ask me what to write in one short line.",
		When:   "the user wants to remember a piece of information"},
	{ID: "note:list", Kind: Open, App: "note", Label: "Recent notes",
		When: "the user wants to find or read a note"},

	// Reminders and timers
	{ID: "reminder:set", Kind: Ask, App: "reminder", Label: "Remind me in 10 minutes",
		Prompt: "Remind me in 10 minutes. Ask me what about in one short line.",
		When:   "the user mentions a time they must not miss"},
	{ID: "reminder:list", Kind: Open, App: "reminder", Label: "Upcoming reminders",
		When: "the user wants to see what reminders are set"},
	{ID: "timer:start", Kind: Ask, App: "timer", Label: "Focus for 25 minutes",
		Prompt: "Start a 25-minute focus session. Ask me in one short line what I'm focusing on, then start it.",
		When:   "the user wants to concentrate on something or needs a countdown"},
	{ID: "timer:list", Kind: Open, App: "timer", Label: "Running timers",
		When: "the user asks how long is left on a timer"},

	// Clipboard history
	{ID: "clip:history", Kind: Open, App: "clip", Label: "Clipboard history",
		When: "the user is looking for something they copied earlier"},
	{ID: "clip:act-latest", Kind: Ask, App: "clip", Label: "Rewrite copied text",
		Prompt: "{action}:\n\n{text}", Needs: []string{"text", "action"}},

	// Snippets
	{ID: "snippet:list", Kind: Open, App: "snippet", Label: "Snippets",
		When: "the user pastes the same text often, such as an address or a standard reply"},
	{ID: "snippet:add", Kind: Ask, App: "snippet", Label: "Save as snippet",
		Prompt: "Save this as a snippet with a short title. Replace parts that change each time with {placeholders}:\n\n{text}",
		Needs:  []string{"text"}},

	// Today
	{ID: "today:brief", Kind: Open, App: "today", Label: "Today",
		When: "the user asks about their day"},
	{ID: "today:review", Kind: Open, App: "today", Label: "Review today",
		When: "evening, or the user wants to wrap up the day"},

	// Text tools
	{ID: "text:rewrite-clipboard", Kind: Ask, App: "text", Label: "Rewrite clipboard text",
		Prompt: "Rewrite this text so it reads clearly. Keep its language and meaning. Reply with a result card holding the new text and a Copy action:\n\n{text}",
		Needs:  []string{"text"}},
	{ID: "text:translate-clipboard", Kind: Ask, App: "text", Label: "Translate clipboard text",
		Prompt: "Translate this text ({direction}). Reply with a result card holding the translation and a Copy action:\n\n{text}",
		Needs:  []string{"text", "direction"}},
	{ID: "text:act", Kind: Ask, App: "text", Label: "Summarize copied text",
		Prompt: "{action}:\n\n{text}", Needs: []string{"text", "action"}},

	{ID: "disk:analyzer", Kind: Open, App: "disk", Label: "Mac Pulse (Disk & Work)",
		When: "the user wants to analyze Mac disk usage, find large caches, or inspect their current desktop work"},

	{ID: "builtin:mcp", Kind: Open, App: "builtin", Label: "MCP servers",
		When: "the user wants to view, add, toggle, or configure MCP servers and tool exposure"},
	{ID: "builtin:skills", Kind: Open, App: "builtin", Label: "Skills",
		When: "the user wants to view, create, edit, or toggle agent skills"},
	{ID: "builtin:apps", Kind: Open, App: "builtin", Label: "Apps",
		When: "the user wants to browse, open, or manage built-in apps and cards"},
	{ID: "builtin:tasks", Kind: Open, App: "builtin", Label: "Background tasks & automations",
		When: "the user wants to view, monitor, inspect reports of, or cancel running background tasks, condition watches, or Prompt-driven web monitoring"},
	{ID: "builtin:ideas", Kind: Open, App: "builtin", Label: "Ideas inbox",
		When: "the user wants to view quiet proactive Ideas from the hourly read-only background analyzer"},
	{ID: "builtin:rules", Kind: Open, App: "builtin", Label: "Rules & evidence receipts",
		When: "the user wants to view or manage 3-tier Rules (Global Mandatory, Optional Domain Rules, Personal/Project) or inspect CTX-05 context assembly receipts"},
	{ID: "builtin:connectors", Kind: Open, App: "builtin", Label: "Connectors (Plugin / MCP)",
		When: "the user wants to view, connect, pause, disconnect, or import Just-in-Time Connectors (compatible with Claude Code / Codex / MCP Plugin packages; independent of Apps and Artifacts)"},
	{ID: "builtin:artifacts", Kind: Open, App: "builtin", Label: "Artifacts library",
		When: "the user wants to browse, filter, reopen, or manage formal Artifacts across Apps/Boards, Standalone Interactive UI cards, and deliverable files (excluding bg_artifacts/ scratch drafts)"},
	{ID: "builtin:inbox", Kind: Open, App: "builtin", Label: "Inbox",
		When: "the user wants to review pending Inbox items including LAN A2A messages, approvals, deadline drafts, and unfiled items"},
	{ID: "builtin:a2a", Kind: Open, App: "builtin", Label: "LAN A2A",
		When: "the user wants to toggle local-network Agent-to-Agent communication, scan LAN peers, or message another Agent Lite"},
	{ID: "builtin:permissions", Kind: Open, App: "builtin", Label: "Mac permissions",
		When: "the user wants to check or grant macOS Screen Recording, Accessibility, Full Disk Access, or Notifications permissions"},
	{ID: "builtin:setting", Kind: Open, App: "builtin", Label: "Quick setting",
		When: "the user wants to view or adjust a single specific setting (pass params.key: model|thinking|theme|language|mode|smart_suggest|cards_layer|make_room|ball|clip_pause|dev_mode|permissions|api_key)"},
	{ID: "builtin:workspace", Kind: Open, App: "builtin", Label: "Workspace & side chats",
		When: "the user wants to switch between Main Workspace chat and Side Chats, manage projects, or inspect/edit local Markdown memory"},
	{ID: "builtin:settings", Kind: Open, App: "builtin", Label: "Settings",
		When: "the user wants to change the model, shortcut or other settings"},
}

// TextAction is one action of the text tools.
type TextAction struct {
	ID     string
	Label  string // chip and menu label
	Prompt string // instruction placed before the text
}

// TextActions are the actions offered on any text (plan §5.8).
var TextActions = []TextAction{
	{"rewrite", "Rewrite", "Rewrite this text so it reads clearly. Keep its language and meaning. Reply with a result card holding the new text and a Copy action"},
	{"shorter", "Shorter", "Make this text shorter, keeping what matters. Reply with a result card holding the new text and a Copy action"},
	{"formal", "More formal", "Rewrite this text in a more formal tone. Reply with a result card holding the new text and a Copy action"},
	{"friendly", "Friendlier", "Rewrite this text in a friendlier tone. Reply with a result card holding the new text and a Copy action"},
	{"fix", "Fix spelling and grammar", "Fix the spelling and grammar of this text, changing nothing else. Reply with a result card holding the corrected text and a Copy action"},
	{"translate", "Translate", "Translate this text: Chinese to English, any other language to Chinese. Reply with a result card holding the translation and a Copy action"},
	{"summarize", "Summarize", "Summarize this text in a few short lines. Reply with a result card holding the summary and a Copy action"},
	{"reply", "Draft a reply", "Draft a short reply to this message, in its language. Reply with a result card holding the draft and a Copy action"},
	{"todos", "Make todos", "Make todos from this text. Split it into separate tasks, keep them short, add due dates only when the text gives them, and add them all in one todo_add call"},
}

// Action returns a text action by ID.
func Action(id string) (TextAction, bool) {
	for _, a := range TextActions {
		if a.ID == id {
			return a, true
		}
	}
	return TextAction{}, false
}
