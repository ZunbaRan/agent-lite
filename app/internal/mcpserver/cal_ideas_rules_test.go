package mcpserver

import (
	"context"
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

func TestCalendar_Ideas_Rules_MCPTools(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	data, _ := apps.Open(dir, func() time.Time { return now })
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	ui := &fakeUI{answer: func(ConfirmRequest) bool { return true }}

	srv := New(data, capability.New(), ui)
	srv.SetMemoryStore(mem)
	srv.SetIdeasScanner(func(ctx context.Context) (string, error) {
		return "Ideas 扫描完成：无新增高价值建议", nil
	})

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

	// 1. calendar_manage add + gantt.
	out, isErr := call(t, cs, "calendar_manage", map[string]any{
		"action": "add", "title": "客户签约会", "start_at": "2026-12-09T14:00", "end_at": "2026-12-09T16:00", "category": "meeting",
	})
	if isErr || !strings.Contains(out, "客户签约会") {
		t.Fatalf("calendar add failed: isErr=%v out=%s", isErr, out)
	}
	out, isErr = call(t, cs, "calendar_manage", map[string]any{"action": "gantt", "days": 7})
	if isErr || !strings.Contains(out, "客户签约会") {
		t.Fatalf("calendar gantt failed: isErr=%v out=%s", isErr, out)
	}

	// 2. ideas_manage add + list + convert_automation + scan_now.
	out, isErr = call(t, cs, "ideas_manage", map[string]any{
		"action": "add", "title": "复查交割先决条件", "rationale": "距离签约仅剩 1 天", "source": "calendar: 客户签约会",
		"suggested_prompt": "核查签约前先决条件清单", "suggested_kind": "watch", "topic_key": "cp-check",
	})
	if isErr || !strings.Contains(out, "复查交割先决条件") {
		t.Fatalf("ideas add failed: isErr=%v out=%s", isErr, out)
	}
	ideas := data.Ideas.List(apps.IdeaActive)
	if len(ideas) != 1 {
		t.Fatalf("expected 1 active idea, got %d", len(ideas))
	}
	out, isErr = call(t, cs, "ideas_manage", map[string]any{"action": "convert_automation", "id": ideas[0].ID})
	if isErr || !strings.Contains(out, "转为自动任务") {
		t.Fatalf("convert_automation failed: isErr=%v out=%s", isErr, out)
	}
	out, isErr = call(t, cs, "ideas_manage", map[string]any{"action": "scan_now"})
	if isErr || !strings.Contains(out, "Ideas 扫描完成") {
		t.Fatalf("scan_now failed: isErr=%v out=%s", isErr, out)
	}

	// 3. rules_manage set_optional + confirm-gated propose_mandatory.
	out, isErr = call(t, cs, "rules_manage", map[string]any{
		"action": "set_optional", "slug": "cn-litigation", "title": "诉讼质证体例", "content": "- 三性一力逐项质证",
	})
	if isErr || !strings.Contains(out, "cn-litigation") {
		t.Fatalf("rules set_optional failed: isErr=%v out=%s", isErr, out)
	}
	ui.answer = func(ConfirmRequest) bool { return false }
	out, isErr = call(t, cs, "rules_manage", map[string]any{
		"action": "propose_mandatory", "content": "对外法律意见必须附适用法声明",
	})
	if isErr || !strings.Contains(out, "rejected by user") {
		t.Fatalf("expected rejected mandatory promotion, got isErr=%v out=%s", isErr, out)
	}
	ui.answer = func(ConfirmRequest) bool { return true }
	out, isErr = call(t, cs, "rules_manage", map[string]any{
		"action": "propose_mandatory", "content": "对外法律意见必须附适用法声明",
	})
	if isErr || !strings.Contains(out, "已批准并合入") {
		t.Fatalf("approved mandatory promotion failed: isErr=%v out=%s", isErr, out)
	}
}
