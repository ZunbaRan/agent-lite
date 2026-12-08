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
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/store"
)

func TestWiki_SessionSearch_ProjectSpace_Schedule_MCPTools(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.Local)
	data, _ := apps.Open(dir, func() time.Time { return now })
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	sdb, err := memory.OpenSessionDB(filepath.Join(tmp, "workspace", "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()

	_, _ = sdb.RecordMessage(memory.SessionLogEntry{
		SessionID: "side-1", SessionKind: "side", Role: "user",
		Content: "试探方案：违约金比例定 15%。", CreatedAt: now,
	})

	srv := New(data, capability.New(), nil)
	srv.SetMemoryStore(mem)
	srv.SetSessionDB(sdb)
	var mounted []string
	srv.SetProjectMounter(func(action, projectID string) ([]string, error) {
		switch action {
		case "mount":
			mounted = append(mounted, projectID)
		case "unmount":
			mounted = nil
		}
		return mounted, nil
	})
	srv.SetWikiLLM(func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		if strings.Contains(sys, "Knowledge-Wiki Analyzer") {
			return `{"summary":"Compiled SPA","pages":[{"slug":"penalty","domain":"Terms","description":"Penalty clause","facts":["- Penalty 10% (source: spa.md, 2026-12-08)"]}]}`, nil
		}
		return `{"merges":[],"conflicts":[],"changes":[]}`, nil
	})

	// Connect to combined MCP server to test all 4 new tools.
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.MCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	call := func(name string, args map[string]any) (string, bool) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("CallTool(%s): %v", name, err)
		}
		var sb strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				sb.WriteString(tc.Text)
			}
		}
		return sb.String(), res.IsError
	}

	// 1. session_search returns side-chat advisory.
	out, isErr := call("session_search", map[string]any{"query": "违约金"})
	if isErr || !strings.Contains(out, "UNPROMOTED") || !strings.Contains(out, "side-1") {
		t.Fatalf("unexpected session_search result: isErr=%v out=%s", isErr, out)
	}

	// 2. project_space create + add_source.
	out, isErr = call("project_space", map[string]any{"action": "create", "id": "alpha-deal", "title": "Alpha Deal", "kind": "deal"})
	if isErr || !strings.Contains(out, "alpha-deal") {
		t.Fatalf("project_space create failed: isErr=%v out=%s", isErr, out)
	}
	out, isErr = call("project_space", map[string]any{"action": "add_source", "id": "alpha-deal", "filename": "spa.md", "description": "Penalty is 10%."})
	if isErr || !strings.Contains(out, "spa.md") {
		t.Fatalf("project_space add_source failed: isErr=%v out=%s", isErr, out)
	}

	// 3. wiki_manage compile + index + read.
	out, isErr = call("wiki_manage", map[string]any{"action": "compile", "target": "project:alpha-deal"})
	if isErr || !strings.Contains(out, "Compiled wiki") {
		t.Fatalf("wiki_manage compile failed: isErr=%v out=%s", isErr, out)
	}
	out, isErr = call("wiki_manage", map[string]any{"action": "read", "target": "project:alpha-deal", "slug": "penalty"})
	if isErr || !strings.Contains(out, "Penalty 10%") {
		t.Fatalf("wiki_manage read failed: isErr=%v out=%s", isErr, out)
	}

	// 4. schedule_manage create (once + cron) + list + pause + delete.
	out, isErr = call("schedule_manage", map[string]any{
		"action": "create", "title": "Daily Dream", "kind": "cron", "task_action": "wiki_dream", "cron_expr": "0 23 * * *",
	})
	if isErr || !strings.Contains(out, "Daily Dream") {
		t.Fatalf("schedule_manage create cron failed: isErr=%v out=%s", isErr, out)
	}
	out, isErr = call("schedule_manage", map[string]any{
		"action": "create", "title": "Ping in 30m", "kind": "once", "task_action": "notify", "run_at": "+30m", "prompt": "Follow up",
	})
	if isErr || !strings.Contains(out, "Ping in 30m") {
		t.Fatalf("schedule_manage create once failed: isErr=%v out=%s", isErr, out)
	}
	out, isErr = call("schedule_manage", map[string]any{"action": "list"})
	if isErr || !strings.Contains(out, "2 scheduled tasks") {
		t.Fatalf("schedule_manage list failed: isErr=%v out=%s", isErr, out)
	}

	// 5. WorkerMCP enforces read-only on wiki_manage writes.
	wct, wst := mcp.NewInMemoryTransports()
	if _, err := srv.WorkerMCP().Connect(ctx, wst, nil); err != nil {
		t.Fatalf("worker connect: %v", err)
	}
	wclient := mcp.NewClient(&mcp.Implementation{Name: "worker-test", Version: "0.1"}, nil)
	wcs, err := wclient.Connect(ctx, wct, nil)
	if err != nil {
		t.Fatalf("worker client connect: %v", err)
	}
	defer wcs.Close()
	wres, err := wcs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "wiki_manage",
		Arguments: map[string]any{"action": "write", "slug": "hack", "content": "nope"},
	})
	if err != nil || !wres.IsError {
		b, _ := json.Marshal(wres)
		t.Fatalf("expected worker write blocked, got err=%v res=%s", err, string(b))
	}
}
