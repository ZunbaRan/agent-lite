package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/pbhost"
	"agentlite/internal/store"
)

func callMCPTool(t *testing.T, s *Server, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ct, st := mcp.NewInMemoryTransports()
	ss, err := s.MCP().Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("call tool %s: %v", name, err)
	}
	return res
}

func resultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// TestScheduleManageRunNowInvokesTriggerCallback verifies P0-6 (MCP side):
// schedule_manage(action="run_now") updates schedule state AND invokes the
// registered OnScheduleTrigger callback so the task actually executes.
func TestScheduleManageRunNowInvokesTriggerCallback(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	srv := New(data, capability.New(), nil)

	sc, err := data.Schedules.Add(apps.NewSchedule{
		Title:    "MCP 立即执行测试",
		Kind:     apps.ScheduleInterval,
		Interval: time.Hour,
		Action:   apps.ActionPrompt,
		Prompt:   "汇总待办",
	})
	if err != nil {
		t.Fatalf("add schedule: %v", err)
	}

	var triggered []apps.ScheduledTask
	srv.SetScheduleTrigger(func(fired apps.ScheduledTask) {
		triggered = append(triggered, fired)
	})

	res := callMCPTool(t, srv, "schedule_manage", map[string]any{
		"action": "run_now",
		"id":     sc.ID,
	})
	if res.IsError {
		t.Fatalf("schedule_manage run_now failed: %s", resultText(res))
	}
	if len(triggered) != 1 || triggered[0].ID != sc.ID || triggered[0].RunCount != 1 {
		t.Fatalf("expected OnScheduleTrigger called once for %s with RunCount=1, got %+v", sc.ID, triggered)
	}
}

// TestPluginRecordsQueryAndSearchFTS5 verifies P2-4:
// plugin_records supports query and search actions wired to pbhost.Host.Query.
func TestPluginRecordsQueryAndSearchFTS5(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	pb := pbhost.NewHost(t.TempDir())
	t.Cleanup(func() { _ = pb.Close() })

	ctx := context.Background()
	schema := pbhost.Schema{
		Collections: []pbhost.CollectionSpec{{
			Name: "expenses",
			Fields: []pbhost.FieldSpec{
				{Name: "title", Type: "text"},
				{Name: "category", Type: "text"},
				{Name: "amount", Type: "number"},
			},
		}},
	}
	if err := pb.EnsureSchema(ctx, schema); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	_, _ = pb.Create(ctx, "expenses", map[string]any{"title": "团队咖啡聚餐", "category": "food", "amount": 128})
	_, _ = pb.Create(ctx, "expenses", map[string]any{"title": "云服务器续费", "category": "infra", "amount": 499})
	_, _ = pb.Create(ctx, "expenses", map[string]any{"title": "咖啡豆采购", "category": "food", "amount": 85})

	srv := New(data, capability.New(), nil)
	srv.SetPluginRuntime(t.TempDir(), pb, nil)

	// 1. FTS5 search action
	res := callMCPTool(t, srv, "plugin_records", map[string]any{
		"action":     "search",
		"collection": "expenses",
		"query":      "咖啡",
	})
	if res.IsError {
		t.Fatalf("plugin_records search failed: %s", resultText(res))
	}
	var payload struct {
		Records []pbhost.Record `json:"records"`
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal structured content: %v", err)
	}
	if len(payload.Records) != 2 {
		t.Fatalf("expected 2 FTS5 matches for 咖啡, got %d (%s)", len(payload.Records), resultText(res))
	}

	// 2. query action with exact field filter + limit
	res2 := callMCPTool(t, srv, "plugin_records", map[string]any{
		"action":     "query",
		"collection": "expenses",
		"filter":     map[string]any{"category": "infra"},
		"limit":      5,
	})
	if res2.IsError {
		t.Fatalf("plugin_records query failed: %s", resultText(res2))
	}
	payload.Records = nil
	raw2, _ := json.Marshal(res2.StructuredContent)
	if err := json.Unmarshal(raw2, &payload); err != nil {
		t.Fatalf("unmarshal query structured content: %v", err)
	}
	if len(payload.Records) != 1 || payload.Records[0].Data["title"] != "云服务器续费" {
		t.Fatalf("expected 1 infra match, got %+v", payload.Records)
	}
}
