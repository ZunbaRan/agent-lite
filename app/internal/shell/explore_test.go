package shell

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
)

func TestExploreSpotlightSearchPinAIAnswerAndSlash(t *testing.T) {
	e := newEnv(t)

	// Seed multi-source data: FTS5 chat history, Note, Todo, Inbox, and stubbed local file search.
	db, err := memory.OpenSessionDB(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer db.Close()
	e.s.sessDB = db
	_, _ = db.RecordMessage(memory.SessionLogEntry{
		SessionID:    "main",
		SessionKind:  "main",
		SessionTitle: "主对话",
		Role:         "user",
		Content:      "这周小盒子的尺寸标准最终定为 120x80x45mm",
		CreatedAt:    time.Now(),
	})
	_, _, _ = e.data.Notes.Add("小盒子包装规格\n内部缓冲泡沫厚度 5mm。", nil)
	_, _, _ = e.data.Todos.Add(apps.NewTodo{Title: "确认小盒子供应商打样"})
	_, _ = e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "msg-box-1",
		Kind:       apps.InboxA2A,
		Title:      "小盒子交付时间确认",
		Body:       "供应商希望下周二交付小盒子样品",
		FromName:   "老王的助理",
		FromAddr:   "10.0.0.21:19820",
	})
	e.s.explore.fileSearch = func(_ context.Context, q string) []exploreFileHit {
		if strings.Contains(q, "小盒子") {
			return []exploreFileHit{{Name: "小盒子规格书.pdf", Path: "/Users/lu/Documents/小盒子规格书.pdf", Dir: "~/Documents"}}
		}
		return nil
	}

	// 1. Empty Explore renders 4 grouped App sections & Try-it playbooks.
	e.s.openExplore()
	if !e.s.exploreOpen() {
		t.Fatalf("expected Explore hub to be open")
	}
	et := ui.NewTester(e.s.exploreView, exploreW, exploreH)
	settle(et)
	joined := strings.Join(et.Texts(), " | ")
	for _, want := range []string{"日常效率", "AI 协作与自动化", "知识与成果", "本机与系统", "日程与甘特图", "局域网 A2A"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected empty Explore view to contain %q, got %q", want, joined)
		}
	}

	// 2. Multi-source query hits chat history, notes, todos, inbox, and local Mac files.
	e.s.setExploreQuery("小盒子")
	deadline := time.Now().Add(time.Second)
	for len(e.s.explore.fileHits) == 0 && time.Now().Before(deadline) {
		e.s.runQueued()
		time.Sleep(10 * time.Millisecond)
	}
	items := e.s.collectExploreResults("小盒子", 0)
	cats := map[string]int{}
	for _, it := range items {
		cats[it.category]++
	}
	for _, wantCat := range []string{"chat", "personal", "inbox", "file"} {
		if cats[wantCat] == 0 {
			t.Fatalf("expected query '小盒子' to hit category %q, got counts=%v", wantCat, cats)
		}
	}

	// 3. Intent query finds Apps by Chinese intent synonym ("甘特图" -> calendar).
	appHits := e.s.collectExploreResults("甘特图", 1)
	foundCal := false
	for _, it := range appHits {
		if it.appID == "calendar" {
			foundCal = true
		}
	}
	if !foundCal {
		t.Fatalf("expected intent query '甘特图' to hit calendar app, got %+v", appHits)
	}

	// 4. Embedded Agent Lite 探索问答 synthesizes grounded answer + follow-up questions.
	e.s.wikiLLM = func(_ context.Context, _, _ string, _ int) (string, error) {
		return `{"answer":"根据历史聊天[1]与笔记[2]，小盒子标准尺寸已定为 120x80x45mm，内部缓冲厚度 5mm。","follow_ups":["需要同步给供应商吗？","查看小盒子规格书.pdf"]}`, nil
	}
	e.s.triggerExploreAIAnswer("小盒子的尺寸", items)
	deadline = time.Now().Add(time.Second)
	for e.s.explore.aiLoading && time.Now().Before(deadline) {
		e.s.runQueued()
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(e.s.explore.aiAnswer, "120x80x45mm") || len(e.s.explore.aiFollowUps) != 2 {
		t.Fatalf("unexpected Explore AI answer: ans=%q followUps=%v err=%q", e.s.explore.aiAnswer, e.s.explore.aiFollowUps, e.s.explore.aiErr)
	}
	settle(et)
	if !strings.Contains(strings.Join(et.Texts(), " | "), "120x80x45mm") {
		t.Fatalf("expected Explore view to render synthesized AI answer")
	}

	// 5. Explicit `/` command menu includes /explore + curated playbooks.
	e.s.hideExplore()
	e.s.setChatInput("/")
	sugs, _ := e.s.suggestions()
	if len(sugs) < 3 || sugs[0].chip.ID != "explore" {
		t.Fatalf("expected `/` menu to surface /explore + playbooks, got %+v", sugs)
	}
	e.s.pickSuggestion(sugs[0])
	if !e.s.exploreOpen() {
		t.Fatalf("picking /explore suggestion should open Explore hub")
	}
}
