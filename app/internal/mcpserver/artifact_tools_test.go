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
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/store"
)

func TestArtifactManage_MCPTool(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	data, _ := apps.Open(dir, func() time.Time { return time.Date(2026, 12, 8, 23, 0, 0, 0, time.Local) })
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	ui := &fakeUI{answer: func(ConfirmRequest) bool { return true }}

	srv := New(data, capability.New(), ui)
	srv.SetMemoryStore(mem)
	var reopened string
	srv.SetArtifactCardOpener(func(c card.Card) {
		reopened = c.Title
	})

	// Seed one standalone Interactive UI card.
	ca, _ := data.Artifacts.RecordCard(card.Card{
		Title:  "合同要点卡片",
		Tone:   "iris",
		Blocks: []card.Block{{Type: "markdown", Text: "违约金 10%"}},
	}, "main", "")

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

	// 1. save_file writes formal deliverable into project deliverables/.
	out, isErr := call(t, cs, "artifact_manage", map[string]any{
		"action": "save_file", "project_id": "xinghai-ma", "filename": "opinion.md", "content": "# Legal Opinion",
	})
	if isErr || !strings.Contains(out, "opinion.md") {
		t.Fatalf("save_file failed: isErr=%v out=%s", isErr, out)
	}

	// 2. list returns both standalone card and deliverable file.
	out, isErr = call(t, cs, "artifact_manage", map[string]any{"action": "list"})
	if isErr || !strings.Contains(out, "合同要点卡片") || !strings.Contains(out, "opinion.md") {
		t.Fatalf("list failed: isErr=%v out=%s", isErr, out)
	}

	// 3. reopen_card invokes opener callback cleanly.
	out, isErr = call(t, cs, "artifact_manage", map[string]any{"action": "reopen_card", "id": ca.ID})
	if isErr || reopened != "合同要点卡片" {
		t.Fatalf("reopen_card failed: isErr=%v reopened=%q out=%s", isErr, reopened, out)
	}

	// 4. delete is confirm-gated.
	ui.answer = func(ConfirmRequest) bool { return false }
	out, isErr = call(t, cs, "artifact_manage", map[string]any{"action": "delete", "kind": "card", "id": ca.ID})
	if isErr || !strings.Contains(out, "rejected by user") {
		t.Fatalf("expected delete rejection, got isErr=%v out=%s", isErr, out)
	}
	ui.answer = func(ConfirmRequest) bool { return true }
	out, isErr = call(t, cs, "artifact_manage", map[string]any{"action": "delete", "kind": "card", "id": ca.ID})
	if isErr || !strings.Contains(out, "已删除") {
		t.Fatalf("approved delete failed: isErr=%v out=%s", isErr, out)
	}
}
