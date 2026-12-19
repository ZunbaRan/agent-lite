package mcpserver

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/store"
)

func listServerToolNames(t *testing.T, srv *mcp.Server) map[string]bool {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1.0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	out := make(map[string]bool, len(res.Tools))
	for _, tool := range res.Tools {
		out[tool.Name] = true
	}
	return out
}

func TestSessionServersForKind_ModeScopedToolSets(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	srv := New(data, capability.New(), nil)

	botCore, botStudio, _ := srv.SessionServersForKind("main", "main")
	botCoreTools := listServerToolNames(t, botCore)
	botStudioTools := listServerToolNames(t, botStudio)

	if !botCoreTools["todo_add"] || !botCoreTools["show_card"] {
		t.Fatalf("bot core should include personal apps and UI tools, got todo_add=%v show_card=%v", botCoreTools["todo_add"], botCoreTools["show_card"])
	}
	if !botStudioTools["chat_session"] || !botStudioTools["bot_admin"] || !botStudioTools["list_bots"] || !botStudioTools["message_bot"] {
		t.Fatalf("main chief studio must expose chat_session, bot_admin, and multi-bot tools: chat_session=%v bot_admin=%v list_bots=%v",
			botStudioTools["chat_session"], botStudioTools["bot_admin"], botStudioTools["list_bots"])
	}
	if !botStudioTools["a2a_manage"] || !botStudioTools["send_file"] || !botStudioTools["send_media"] {
		t.Fatalf("bot studio missing expected tools: a2a=%v send_file=%v send_media=%v",
			botStudioTools["a2a_manage"], botStudioTools["send_file"], botStudioTools["send_media"])
	}

	_, sideStudio, _ := srv.SessionServersForKind("side-1", "side")
	sideStudioTools := listServerToolNames(t, sideStudio)
	if sideStudioTools["chat_session"] || sideStudioTools["bot_admin"] {
		t.Fatalf("non-main side/specialist bot studio must exclude chat_session and bot_admin")
	}
	if !sideStudioTools["list_bots"] || !sideStudioTools["message_bot"] || !sideStudioTools["note_bot"] {
		t.Fatalf("non-main bot studio missing peer coordination tools")
	}

	wbCore, wbStudio, _ := srv.SessionServersForKind("wb-1", "workbench", t.TempDir())
	wbCoreTools := listServerToolNames(t, wbCore)
	wbStudioTools := listServerToolNames(t, wbStudio)

	for _, omitted := range []string{"todo_add", "reminder_set", "timer_start", "note_add", "snippet_add", "show_card", "show_chips", "open_fragment", "ui_control", "plugin_records"} {
		if wbCoreTools[omitted] {
			t.Fatalf("workbench core should omit personal/card/app tool %q", omitted)
		}
	}
	for _, kept := range []string{"skill_read", "memory", "quick_calc", "web_search"} {
		if !wbCoreTools[kept] {
			t.Fatalf("workbench core missing required tool %q", kept)
		}
	}
	for _, omitted := range []string{"a2a_manage", "inbox_manage", "ideas_manage", "calendar_manage", "schedule_manage", "plugin_create", "plugin_validate", "plugin_templates", "plugin_uninstall", "app_control", "module_control", "list_bots", "message_bot", "delegate_work", "bot_admin"} {
		if wbStudioTools[omitted] {
			t.Fatalf("workbench studio should omit card/custom-app/bot tool %q", omitted)
		}
	}
	for _, kept := range []string{"chat_session", "send_file", "send_media", "send_widget", "image_ocr", "artifact_visual_qa", "desktop_inspect", "desktop_act", "desktop_screenshot", "artifact_manage", "artifact_comment", "project_space", "rules_manage"} {
		if !wbStudioTools[kept] {
			t.Fatalf("workbench studio missing required tool %q", kept)
		}
	}
}
