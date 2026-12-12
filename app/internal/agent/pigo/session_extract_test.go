package pigo

import (
	"strings"
	"testing"

	"pi-go/pkg/ai"
)

func TestExtractMessagesFromSlicePreservesThinkingToolsAndMergesTurn(t *testing.T) {
	dur := int64(820)
	msgs := []ai.Message{
		{
			Role:      ai.RoleUser,
			RawText:   "[chat_scope: side]\n帮我查一下 git status 和 README",
			Timestamp: 1700000000000,
		},
		{
			Role:            ai.RoleAssistant,
			Model:           "deepseek-v4-flash",
			ContentIsBlocks: true,
			Timestamp:       1700000000400,
			Content: []ai.ContentBlock{
				ai.ThinkingBlock("Check git status first, then read README.md.", ""),
				ai.TextBlock("我先帮你查一下 git 状态。"),
				ai.ToolCallBlock("tc-1", "bash", map[string]any{"command": "git status -sb"}),
			},
		},
		{
			Role:            ai.RoleToolResult,
			ToolCallID:      "tc-1",
			ToolName:        "bash",
			DurationMs:      &dur,
			ContentIsBlocks: true,
			Timestamp:       1700000001220,
			Content:         []ai.ContentBlock{ai.TextBlock("## main\n M console.go")},
		},
		{
			Role:            ai.RoleAssistant,
			Model:           "deepseek-v4-flash",
			ContentIsBlocks: true,
			Timestamp:       1700000002100,
			Content: []ai.ContentBlock{
				ai.ThinkingBlock("Summarize the clean status for the user.", ""),
				ai.TextBlock("检查完成：当前分支 `main`，仅 `console.go` 有改动。"),
				ai.ToolCallBlock("tc-2", "mcp__lite__show_chips", map[string]any{"chips": []string{"继续"}}),
			},
		},
		{
			Role:            ai.RoleToolResult,
			ToolCallID:      "tc-2",
			ToolName:        "mcp__lite__show_chips",
			ContentIsBlocks: true,
			Timestamp:       1700000002150,
			Content:         []ai.ContentBlock{ai.TextBlock("ok")},
		},
	}

	got := extractMessagesFromSlice(msgs)
	if len(got) != 2 {
		t.Fatalf("expected 2 merged messages (1 user + 1 assistant), got %d: %+v", len(got), got)
	}
	if got[0].Role != "user" || got[0].Text != "帮我查一下 git status 和 README" {
		t.Fatalf("unexpected user message: %+v", got[0])
	}
	asst := got[1]
	if asst.Role != "assistant" || asst.Model != "deepseek-v4-flash" {
		t.Fatalf("unexpected assistant metadata: %+v", asst)
	}
	if !strings.Contains(asst.Text, "检查完成") || strings.Contains(asst.Text, "我先帮你查一下") {
		t.Fatalf("expected final answer replacing pre-tool narration, got: %q", asst.Text)
	}
	if len(asst.Steps) != 3 {
		t.Fatalf("expected 3 steps (think + bash + think; show_chips omitted), got %d: %+v", len(asst.Steps), asst.Steps)
	}
	if asst.Steps[0].Kind != "think" || !strings.Contains(asst.Steps[0].Text, "Check git status") {
		t.Fatalf("unexpected step 0: %+v", asst.Steps[0])
	}
	if asst.Steps[1].Kind != "tool" || asst.Steps[1].Tool != "bash" || !strings.Contains(asst.Steps[1].Args, "git status -sb") || !strings.Contains(asst.Steps[1].Result, "## main") || asst.Steps[1].DurationMs != 820 {
		t.Fatalf("unexpected step 1: %+v", asst.Steps[1])
	}
	if asst.Steps[2].Kind != "think" || !strings.Contains(asst.Steps[2].Text, "Summarize") {
		t.Fatalf("unexpected step 2: %+v", asst.Steps[2])
	}
	if asst.ElapsedMs < 2000 {
		t.Fatalf("expected elapsed >= 2000ms, got %d", asst.ElapsedMs)
	}
}
