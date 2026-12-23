package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/botpool"
	"agentlite/internal/botroster"
	"agentlite/internal/capability"
	"agentlite/internal/store"
)

func TestIssue3CoreMCPSchemaBudgetUnchanged(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, sh)
	d, err := apps.Open(st, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	s := New(d, capability.New(), &fakeUI{})

	ct, stt := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.CoreMCP().Connect(ctx, stt, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "budget-test"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	totalBytes := 0
	for _, tl := range res.Tools {
		b, _ := json.Marshal(tl)
		totalBytes += len(b)
	}
	t.Logf("CoreMCP tools=%d, totalBytes=%d B (budget <= 11500 B)", len(res.Tools), totalBytes)
	if totalBytes > 11500 {
		t.Fatalf("CoreMCP schema budget exceeded: %d B > 11500 B", totalBytes)
	}
}

func TestStudioMCPMultiBotCoordinationTools(t *testing.T) {
	dir := t.TempDir()
	st, _ := store.Open(dir)
	d, err := apps.Open(st, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	s := New(d, capability.New(), &fakeUI{})

	svc, err := botpool.OpenService(botpool.ServiceOptions{
		StateDir:        filepath.Join(dir, "state"),
		PrivateBotsRoot: filepath.Join(dir, "private-bots"),
		MainName:        "Mac-Chief",
		PackCatalogProvider: func() []botroster.CapabilityPackSpec {
			return []botroster.CapabilityPackSpec{
				{Name: "sec-audit", Kind: "skill", Summary: "Security audit playbook", FullContent: "FULL_SEC_AUDIT_CONTENT", State: botroster.StateCatalog},
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Also add a Private Bot directly via Roster -> must stay 100% invisible to list_bots & message_bot!
	priv, err := svc.Roster.Create(botroster.CreateBotRequest{Name: "秘密Bot", Handle: "secret", Private: true})
	if err != nil {
		t.Fatal(err)
	}

	activeCaller := "main"
	s.SetBotService(svc, func(sessionID string) (string, string) {
		return activeCaller, botroster.FormatForegroundAddr(activeCaller)
	})

	_, mainStudio, _ := s.SessionServersForKind("main", "main")
	ct, stt := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := mainStudio.Connect(ctx, stt, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	// 1. Chief creates specialist Bot & group via bot_admin.
	feRaw, isErr := call(t, cs, "bot_admin", map[string]any{
		"action": "create_bot",
		"name":   "前端架构Bot",
		"handle": "fe_bot",
		"role":   "Frontend specialist",
	})
	if isErr {
		t.Fatalf("bot_admin create_bot failed: %s", feRaw)
	}
	var feBot botroster.BotProfile
	_ = json.Unmarshal([]byte(feRaw), &feBot)

	// 2. list_bots shows main + fe_bot, and NEVER shows Private Bot!
	listTxt, isErr := call(t, cs, "list_bots", map[string]any{})
	if isErr || !strings.Contains(listTxt, "fe_bot") || strings.Contains(listTxt, priv.ID) || strings.Contains(listTxt, "secret") {
		t.Fatalf("list_bots unexpected: isErr=%v txt=%s", isErr, listTxt)
	}

	// 3. message_bot to Private Bot MUST fail as not found!
	if _, isErr := call(t, cs, "message_bot", map[string]any{"target": priv.ID, "goal": "probe"}); !isErr {
		t.Fatal("expected message_bot targeting Private Bot to be rejected")
	}

	// 4. note_bot writes zero-wake note; message_bot dispatches work.
	if txt, isErr := call(t, cs, "note_bot", map[string]any{"target": "@fe_bot", "note": "Keep Radius=14 for cards."}); isErr {
		t.Fatalf("note_bot failed: %s", txt)
	}
	if txt, isErr := call(t, cs, "message_bot", map[string]any{"target": "@fe_bot", "goal": "Audit Issue #3 sidebar", "wait": false}); isErr {
		t.Fatalf("message_bot failed: %s", txt)
	}

	// 5. Group creation, post_to_group (visible @mention = 0 wakeups), read_group_chat, read_own_chat.
	grpRaw, isErr := call(t, cs, "bot_admin", map[string]any{
		"action":  "create_group",
		"name":    "UI 评审群",
		"mode":    "admin",
		"members": []string{"main", feBot.ID},
	})
	if isErr {
		t.Fatalf("create_group failed: %s", grpRaw)
	}
	var grp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(grpRaw), &grp)

	postTxt, isErr := call(t, cs, "post_to_group", map[string]any{
		"group_id": grp.ID,
		"message":  "结论已同步给 @fe_bot，无需额外唤醒。",
		"intent":   "visible",
	})
	if isErr || strings.Contains(postTxt, `"wake_targets":["`) {
		t.Fatalf("post_to_group(visible) must have 0 wake_targets: isErr=%v txt=%s", isErr, postTxt)
	}

	grpSearchTxt, isErr := call(t, cs, "read_group_chat", map[string]any{
		"group_id": grp.ID,
		"mode":     "query",
		"query":    "结论",
	})
	if isErr || !strings.Contains(grpSearchTxt, "结论已同步") {
		t.Fatalf("read_group_chat failed: isErr=%v txt=%s", isErr, grpSearchTxt)
	}

	_, _ = svc.Rooms.FTS().RecordOwnChat("main", "main", 1, "", "assistant", "主Agent私聊历史：分布式上下文分片架构")
	ownSearchTxt, isErr := call(t, cs, "read_own_chat", map[string]any{
		"mode":  "query",
		"query": "分布式上下文",
	})
	if isErr || !strings.Contains(ownSearchTxt, "分布式上下文分片") {
		t.Fatalf("read_own_chat failed: isErr=%v txt=%s", isErr, ownSearchTxt)
	}

	// 6. use_pack & drop_pack keep mid-turn PrefixMutations() == 0!
	capSess, _ := svc.CapabilitySession("main")
	_ = capSess.OnTurnStart()
	packTxt, isErr := call(t, cs, "use_pack", map[string]any{"name": "sec-audit"})
	if isErr || !strings.Contains(packTxt, "FULL_SEC_AUDIT_CONTENT") {
		t.Fatalf("use_pack failed: isErr=%v txt=%s", isErr, packTxt)
	}
	dropTxt, isErr := call(t, cs, "drop_pack", map[string]any{"name": "sec-audit"})
	if isErr || !strings.Contains(dropTxt, `"deferred_to_turn_end":true`) {
		t.Fatalf("drop_pack failed: isErr=%v txt=%s", isErr, dropTxt)
	}
	if capSess.PrefixMutations() != 0 {
		t.Fatalf("expected PrefixMutations() == 0, got %d", capSess.PrefixMutations())
	}
	capSess.OnTurnEnd()

	// 7. Non-main caller calling bot_admin MUST be rejected!
	activeCaller = feBot.ID
	if _, isErr := call(t, cs, "bot_admin", map[string]any{"action": "delete_bot", "bot_id": feBot.ID}); !isErr {
		t.Fatal("expected non-main bot blocked from calling bot_admin")
	}
}

func TestBotCallsRememberTheChatTheyWereMadeIn(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := apps.Open(st, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	s := New(d, capability.New(), &fakeUI{})
	svc, err := botpool.OpenService(botpool.ServiceOptions{
		StateDir: filepath.Join(dir, "state"), PrivateBotsRoot: filepath.Join(dir, "private-bots"), MainName: "Chief",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if _, err := svc.Roster.Create(botroster.CreateBotRequest{Name: "Archie", Handle: "arch"}); err != nil {
		t.Fatal(err)
	}
	s.SetBotService(svc, func(string) (string, string) {
		return "main", botroster.FormatForegroundAddr("main")
	})

	_, studio, _ := s.SessionServersForKind("side-7", "side")
	ct, stt := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := studio.Connect(ctx, stt, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if txt, isErr := call(t, cs, "message_bot", map[string]any{"target": "@arch", "goal": "Look at the parser", "wait": false}); isErr {
		t.Fatalf("message_bot: %s", txt)
	}
	list, err := svc.Coord.ListExchanges(0)
	if err != nil || len(list) != 1 || list[0].OriginSession != "side-7" {
		t.Fatalf("exchanges: %+v, err %v", list, err)
	}
}
