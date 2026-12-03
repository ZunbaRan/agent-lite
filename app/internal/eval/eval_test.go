package eval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlite/internal/card"
)

func TestDefaultTasksGraders(t *testing.T) {
	tasks := DefaultTasks()
	if len(tasks) != 7 {
		t.Fatalf("expected 7 default benchmark tasks, got %d", len(tasks))
	}

	// Verify T1 grader passes clean calc and fails when skill_read is wasted.
	t1 := tasks[0]
	good1 := &TaskResult{
		ToolsCalled: []string{"quick_calc", "show_chips"},
		ReplyText:   "1280 打八五折是 1088。",
		ReplyRunes:  14,
	}
	score1, max1 := scoreChecks(t1.Grade(good1))
	if score1 != max1 {
		t.Errorf("T1 good score = %d/%d", score1, max1)
	}
	wasteful1 := &TaskResult{
		ToolsCalled:  []string{"skill_read", "quick_calc"},
		SkillReadIDs: []string{"agent-lite-design"},
		ReplyText:    "1088",
		ReplyRunes:   4,
	}
	if s, m := scoreChecks(t1.Grade(wasteful1)); s >= m {
		t.Errorf("T1 wasteful skill_read should be penalized, got %d/%d", s, m)
	}

	// Verify T4 grader rewards multi-card split OR tabs split, and penalizes unsplit 1-card dump.
	t4 := tasks[3]
	splitOK := &TaskResult{
		ReplyRunes: 40,
		Cards: []card.Card{
			{Title: "OKR", Tone: "teal", Blocks: []card.Block{{Type: "kpi_grid", KPIs: []card.KPI{{Label: "Q1", Value: "1"}}}}},
			{Title: "Checklist", Tone: "teal", Blocks: []card.Block{{Type: "checklist", Checks: []card.CheckItem{{Label: "Review"}}}}},
		},
	}
	if s, m := scoreChecks(t4.Grade(splitOK)); s != m {
		t.Errorf("T4 multi-card split score = %d/%d", s, m)
	}

	// Verify T6 weak-model floor rejects rainbow tone / 8 KPIs / 6-col compare / 6 blocks.
	t6 := tasks[5]
	bad6 := &TaskResult{
		Cards: []card.Card{{
			Title: "Bad",
			Tone:  "#ff00ff",
			Blocks: []card.Block{
				{Type: "kpi_grid", KPIs: make([]card.KPI, 8)},
				{Type: "compare", Compare: &card.CompareSpec{Headers: []string{"A", "B", "C", "D", "E", "F"}}},
				{Type: "markdown", Text: "1"},
				{Type: "markdown", Text: "2"},
				{Type: "markdown", Text: "3"},
				{Type: "markdown", Text: "4"},
			},
		}},
	}
	if s, m := scoreChecks(t6.Grade(bad6)); s > 30 || m != 100 {
		t.Errorf("T6 bad rainbow card should score low, got %d/%d", s, m)
	}
}

func scoreChecks(ch []Check) (score, maxScore int) {
	for _, c := range ch {
		maxScore += c.Weight
		if c.Pass {
			score += c.Weight
		}
	}
	return score, maxScore
}

// TestLiveDesignHarness runs the live DeepSeek multi-task benchmark when
// LIVE=1 and DEEPSEEK_API_KEY are set in the environment.
func TestLiveDesignHarness(t *testing.T) {
	if os.Getenv("LIVE") != "1" {
		t.Skip("set LIVE=1 and DEEPSEEK_API_KEY to run live DeepSeek design harness")
	}
	key := os.Getenv("DEEPSEEK_API_KEY")
	if key == "" {
		t.Skip("DEEPSEEK_API_KEY not set")
	}
	rawMD, err := os.ReadFile(filepath.Join("..", "..", "SYSTEM.md"))
	if err != nil {
		t.Fatalf("read SYSTEM.md: %v", err)
	}
	mode := ModeProgressive
	if os.Getenv("EVAL_MODE") == string(ModeLegacy) {
		mode = ModeLegacy
	}
	model := os.Getenv("LIVE_MODEL")
	if model == "" {
		model = "deepseek-v4-flash"
	}
	thinking := os.Getenv("LIVE_THINKING")
	if thinking == "" {
		thinking = "low"
	}
	prof := Profile{
		Name:      model + "/" + thinking + "/" + string(mode),
		Model:     model,
		Thinking:  thinking,
		Mode:      mode,
		BustCache: os.Getenv("BUST_CACHE") == "1",
	}
	var results []TaskResult
	for _, task := range DefaultTasks() {
		if f := os.Getenv("EVAL_TASK"); f != "" && !strings.Contains(task.ID, f) {
			continue
		}
		res := RunTask(context.Background(), key, string(rawMD), prof, task)
		results = append(results, res)
		t.Logf("%s: score=%d/%d turn1_in=%d cacheR=%d out=%d ttft=%dms total=%dms tools=%v errs=%v",
			res.TaskID, res.Score, res.MaxScore, res.Turn1InputTokens, res.CacheReadTokens,
			res.OutputTokens, res.TTFTMs, res.TotalMs, res.ToolsCalled, res.ToolErrors)
	}
	t.Log("\n" + FormatMarkdownTable(results))
}
