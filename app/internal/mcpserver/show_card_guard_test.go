package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestShowCardLargeAndMalformedSelfHealingGuards(t *testing.T) {
	cs, _, _ := setup(t)
	ctx := context.Background()

	// 1. Oversized (> 10 KB) payload returns an actionable split-card error instead of silently breaking UI.
	hugeBody := strings.Repeat("这是一个很长的分析段落用于触发体积保护。", 400)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "show_card",
		Arguments: map[string]any{
			"title": "超大报告",
			"blocks": []map[string]any{
				{"type": "markdown", "text": hugeBody},
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected IsError=true for oversized show_card payload")
	}
	txt := toolResultText(res)
	if !strings.Contains(txt, "too large") || !strings.Contains(txt, "split") {
		t.Fatalf("expected actionable oversized card error, got: %q", txt)
	}

	// 2. Too many blocks (> 8) returns an actionable split-card hint.
	blocks := make([]map[string]any, 9)
	for i := range blocks {
		blocks[i] = map[string]any{"type": "markdown", "text": "section"}
	}
	res2, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "show_card",
		Arguments: map[string]any{
			"title":  "过多区块",
			"blocks": blocks,
		},
	})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if !res2.IsError || !strings.Contains(toolResultText(res2), "too many blocks") {
		t.Fatalf("expected too many blocks error, got isErr=%v text=%q", res2.IsError, toolResultText(res2))
	}
}

func toolResultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}
