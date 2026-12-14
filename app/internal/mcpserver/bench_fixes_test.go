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

func TestCoreMCPSchemaBudget(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	data, _ := apps.Open(dir, time.Now)
	srv := New(data, capability.New(), &fakeUI{})
	srv.SetMemoryStore(memory.Open(filepath.Join(tmp, "workspace")))

	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.CoreMCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect CoreMCP: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "budget-check", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect CoreMCP: %v", err)
	}
	defer cs.Close()

	res, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	b, _ := json.Marshal(res.Tools)
	t.Logf("CoreMCP schema size: %d B (%d tools)", len(b), len(res.Tools))
	if len(b) > 11500 {
		t.Fatalf("CoreMCP schema budget exceeded: %d B > 11,500 B", len(b))
	}
}

func TestBenchFixes_BH_TOOL_06_QuickCalcSemicolonAndAssignments(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	data, _ := apps.Open(dir, func() time.Time { return now })
	srv := New(data, capability.New(), &fakeUI{})

	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.CoreMCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "calc-test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	callCalc := func(expr string) (string, bool) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      "quick_calc",
			Arguments: map[string]any{"expr": expr},
		})
		if err != nil {
			t.Fatalf("CallTool(quick_calc %q): %v", expr, err)
		}
		var sb strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				sb.WriteString(tc.Text)
			}
		}
		return sb.String(), res.IsError
	}

	cases := []struct {
		expr      string
		wantParts []string
	}{
		{
			expr:      "total = 95+80+110+70; avg = total/4; share = 110/total*100",
			wantParts: []string{"total = 355", "avg = 88.75", "share = 30.9"},
		},
		{
			expr:      "150*128; 150*95; 150*(128-95)",
			wantParts: []string{"19,200", "14,250", "4,950"},
		},
		{
			expr:      "95 + 80;",
			wantParts: []string{"175"},
		},
		{
			expr:      "x = 10; x = x + 5; y = x * 2",
			wantParts: []string{"x = 10", "x = 15", "y = 30"},
		},
		{
			expr:      "a = -5; b = a * 4",
			wantParts: []string{"a = -5", "b = -20"},
		},
		{
			expr:      "15:00 Tokyo in Beijing; 150*128",
			wantParts: []string{"14:00", "19,200"},
		},
	}

	for _, tc := range cases {
		out, isErr := callCalc(tc.expr)
		if isErr {
			t.Fatalf("quick_calc(%q) returned unexpected error: %s", tc.expr, out)
		}
		for _, want := range tc.wantParts {
			if !strings.Contains(out, want) {
				t.Fatalf("quick_calc(%q) = %q, want substring %q", tc.expr, out, want)
			}
		}
	}

	// Nonsense still fails cleanly.
	if out, isErr := callCalc("not_a_valid_expression_xyz"); !isErr {
		t.Fatalf("expected invalid expr to fail, got %q", out)
	}
}

func TestBenchFixes_BH_MEM_06_L2UpdatePreservedAndSessionSearchGraceful(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	now := time.Date(2026, 12, 8, 10, 40, 0, 0, time.FixedZone("CST", 8*3600))
	data, _ := apps.Open(dir, func() time.Time { return now })
	wsDir := filepath.Join(tmp, "workspace")
	mem := memory.Open(wsDir)
	mem.SetClock(func() time.Time { return now })

	_, _ = mem.Write("event", "xinghe-hangzhou-roadshow", "# 星河 OS 杭州渠道巡演\n- 日期：2027-01-18\n- 地点：杭州未来科技城学术交流中心\n- 总预算：¥36,000\n")
	_, _ = mem.Append("event", "xinghe-hangzhou-roadshow/notes", "- 伴手礼初定：定制帆布袋 200 份，供应商吴姐 139-5710-2200")

	ui := &fakeUI{answer: func(ConfirmRequest) bool { return true }}
	srv := New(data, capability.New(), ui)
	srv.SetMemoryStore(mem)

	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.MCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "mem-test", Version: "0.1"}, nil)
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

	// 1. Even with high lexical overlap against initial note, quantitative update (200 -> 120, ¥3,600) MUST persist!
	out, isErr := call("memory", map[string]any{
		"action":  "append",
		"scope":   "event",
		"name":    "xinghe-hangzhou-roadshow/notes",
		"content": "伴手礼定制帆布袋从 200 份减到 120 份，供应商吴姐报价总价 ¥3,600",
	})
	if isErr {
		t.Fatalf("memory append failed: %s", out)
	}
	notesRaw, _, _ := mem.Read("event_notes", "xinghe-hangzhou-roadshow")
	if !strings.Contains(notesRaw, "120") || !strings.Contains(notesRaw, "3,600") {
		t.Fatalf("expected L2 notes to preserve quantitative update (120 / 3,600), got:\n%s", notesRaw)
	}

	// 2. Reading L1 OVERVIEW surfaces latest L2 note excerpt in a single-line hint
	// that memory.Store.Write cleanly strips if copied back.
	ovOut, isErr := call("memory", map[string]any{
		"action": "read",
		"scope":  "event",
		"name":   "xinghe-hangzhou-roadshow",
	})
	if isErr {
		t.Fatalf("memory read OVERVIEW failed: %s", ovOut)
	}
	if !strings.Contains(ovOut, "120") || !strings.Contains(ovOut, "(L2 detail notes available:") {
		t.Fatalf("expected L1 OVERVIEW read to surface latest L2 update (120), got:\n%s", ovOut)
	}
	if _, err := mem.Write("event", "xinghe-hangzhou-roadshow", ovOut); err != nil {
		t.Fatalf("memory.Write round-trip failed: %v", err)
	}
	ovDisk, _, _ := mem.Read("event", "xinghe-hangzhou-roadshow")
	if strings.Contains(ovDisk, "L2 detail notes available") {
		t.Fatalf("expected synthetic L2 footer stripped on write-back, got:\n%s", ovDisk)
	}

	// 3. session_search degrades gracefully (no tool error) when state.db is not configured.
	ssOut, isErr := call("session_search", map[string]any{"query": "杭州 帆布袋"})
	if isErr {
		t.Fatalf("session_search with nil state.db should return graceful empty result, got error: %s", ssOut)
	}

	// 4. Once state.db is wired, session_search retrieves verbatim U3 update.
	sdb, err := memory.OpenSessionDB(filepath.Join(wsDir, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()
	srv.SetSessionDB(sdb)
	_, _ = sdb.RecordMessage(memory.SessionLogEntry{
		SessionID: "mutate", SessionKind: "main", Role: "user",
		Content: "杭州巡演伴手礼帆布袋从 200 份减到 120 份，吴姐报价总价 ¥3,600", CreatedAt: now,
	})
	ssOut, isErr = call("session_search", map[string]any{"query": "杭州 帆布袋 120"})
	if isErr || !strings.Contains(ssOut, "120") || !strings.Contains(ssOut, "吴姐") {
		t.Fatalf("expected wired state.db session_search to return 120/吴姐 hit, got isErr=%v out=%s", isErr, ssOut)
	}

	// 5. project_space read_subpage("OVERVIEW") succeeds cleanly instead of failing.
	_, err = mem.CreateProjectSpace("xinghe-os-v2-launch", "星河 OS v2.0 发布会", "general", "12月28日 上海西岸穹顶艺术中心 11.5万元")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	subOut, isErr := call("project_space", map[string]any{
		"action":   "read_subpage",
		"id":       "xinghe-os-v2-launch",
		"filename": "OVERVIEW",
	})
	if isErr || !strings.Contains(subOut, "星河 OS v2.0 发布会") {
		t.Fatalf("expected project_space read_subpage(OVERVIEW) to succeed, got isErr=%v out=%s", isErr, subOut)
	}
}
