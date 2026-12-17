package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/card"
	"agentlite/internal/memory"
)

func TestInlineCardRef_OpenCloseStowReopenAndDedup(t *testing.T) {
	e := newEnv(t)
	e.s.uiChinese = true
	e.s.addMsg(&message{role: roleUser, text: "打开智能建议设置", done: true})

	// 1. Agent calls open_fragment -> opens desktop card AND inserts inline cardRef bubble in stream.
	inst, _ := e.s.openAgentFragment("builtin:setting", map[string]string{"key": "smart_suggest"})
	if inst == "" {
		t.Fatalf("expected non-empty fragment instance")
	}

	// Calling again for the same card in the same turn must deduplicate.
	if inst2, _ := e.s.openAgentFragment("builtin:setting", map[string]string{"key": "smart_suggest"}); inst2 == "" {
		t.Fatalf("second openAgentFragment returned empty instance")
	}

	var refs []*inlineCardRef
	for _, m := range e.s.chat.msgs {
		if m.role == roleCard && m.cardRef != nil {
			refs = append(refs, m.cardRef)
		}
	}
	if len(refs) != 1 {
		t.Fatalf("expected exactly 1 deduplicated inlineCardRef, got %d", len(refs))
	}
	ref := refs[0]
	if !strings.Contains(ref.title, "智能建议") {
		t.Fatalf("expected resolved setting title containing 智能建议, got %q", ref.title)
	}
	if ref.category != "设置" {
		t.Fatalf("expected category 设置, got %q", ref.category)
	}

	// 2. While open, live state reports visible == true.
	if _, vis := e.s.inlineCardRefLiveState(ref); !vis {
		t.Fatalf("expected visible=true while fragment is open")
	}

	// 3. Stowing switches state to stowed; clicking restores it.
	if f := e.s.findLiveFragmentForRef(ref); f != nil {
		f.stowed = true
	}
	if status, vis := e.s.inlineCardRefLiveState(ref); vis || !strings.Contains(status, "已收起") {
		t.Fatalf("expected stowed status, got status=%q vis=%v", status, vis)
	}
	e.s.reopenInlineCardRef(ref)
	if f := e.s.findLiveFragmentForRef(ref); f == nil || f.stowed {
		t.Fatalf("expected stowed card restored on click")
	}

	// 4. Closing the card switches state to closed; clicking reopens with exact params.
	f := e.s.findLiveFragmentForRef(ref)
	e.s.closeFragment(f, "user")
	if e.s.findLiveFragmentForRef(ref) != nil {
		t.Fatalf("expected fragment closed")
	}
	if status, vis := e.s.inlineCardRefLiveState(ref); vis || !strings.Contains(status, "重新打开") {
		t.Fatalf("expected reopen status after close, got status=%q vis=%v", status, vis)
	}
	e.s.reopenInlineCardRef(ref)
	reopened := e.s.findLiveFragmentForRef(ref)
	if reopened == nil {
		t.Fatalf("expected card reopened after clicking inline cardRef")
	}
	if normalizeSettingKey(reopened.params["key"]) != "smart_suggest" && reopened.id != settingPageID("smart_suggest") {
		t.Fatalf("reopened wrong setting card: id=%q params=%v", reopened.id, reopened.params)
	}
}

func TestInlineCardRef_SessionRestoreAndClickRender(t *testing.T) {
	e := newEnv(t)
	e.s.uiChinese = true

	restored := e.s.sessionMessagesToMsgs([]agent.SessionMessage{
		{Role: "user", Text: "重新打开一次"},
		{
			Role: "assistant",
			Text: "已重新打开智能建议设置卡片。",
			Steps: []agent.SessionStep{
				{
					Kind: "tool",
					Tool: "mcp__lite__open_fragment",
					Args: `{"id":"builtin:setting","params":{"key":"smart_suggest"}}`,
				},
			},
		},
	})

	// Order must place the inlineCardRef roleCard right BEFORE the roleAgent reply.
	cardIdx, agentIdx := -1, -1
	for i, m := range restored {
		if m.role == roleCard && m.cardRef != nil {
			cardIdx = i
		}
		if m.role == roleAgent {
			agentIdx = i
		}
	}
	if cardIdx < 0 || agentIdx < 0 || cardIdx > agentIdx {
		t.Fatalf("expected inlineCardRef before agent reply, got cardIdx=%d agentIdx=%d", cardIdx, agentIdx)
	}
	cardMsg := restored[cardIdx]
	if !strings.Contains(cardMsg.cardRef.title, "智能建议") {
		t.Fatalf("restored cardRef missing localized title, got %q", cardMsg.cardRef.title)
	}

	// Render inside headless UI and click the pill to reopen the closed card.
	cardMsg.id = e.s.nextMsgID()
	tester := ui.NewTester(func() {
		e.s.renderInlineCardRefBubble(cardMsg, true)
	}, 640, 200)

	if !tester.HasText(cardMsg.cardRef.title) {
		t.Fatalf("expected inline cardRef bubble to render title %q, got texts: %v", cardMsg.cardRef.title, tester.Texts())
	}
	if err := tester.Click(cardMsg.cardRef.title); err != nil {
		t.Fatalf("clicking rendered inline cardRef bubble failed: %v", err)
	}
	if reopened := e.s.findLiveFragmentForRef(cardMsg.cardRef); reopened == nil {
		t.Fatalf("clicking rendered inline cardRef bubble did not reopen card")
	}
}

func TestRightDrawer_DeliverablesDirectOpenAndActivitySessionIsolation(t *testing.T) {
	e := newEnv(t)
	e.s.uiChinese = true
	mem := memory.Open(t.TempDir())
	_ = mem.EnsureInitialized()
	e.s.mem = mem
	svc, err := artifact.Open(filepath.Join(mem.Root(), "artifacts_v2"))
	if err != nil {
		t.Fatalf("artifact.Open: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	e.s.SetArtifactService(svc)
	e.s.console.view = cViewChat

	// 1. Seed a saved Card Artifact and a formal Deliverable File.
	savedCard, ok := e.s.data.Artifacts.RecordCard(card.Card{
		Title:  "场地对比 · 预算 930 元",
		Tone:   "iris",
		Blocks: []card.Block{{Type: "markdown", Text: "选松林厅"}},
	}, mainSessionID, "")
	if !ok {
		t.Fatalf("RecordCard returned ok=false")
	}
	artFileDir := filepath.Join(mem.Root(), "artifacts", "files")
	if err := os.MkdirAll(artFileDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	reportPath := filepath.Join(artFileDir, "venue_budget.md")
	if err := os.WriteFile(reportPath, []byte("# Venue Budget\n930"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	// Render right drawer Artifacts tab and click the card -> must open directly without navigating away to cViewResources.
	filesTester := ui.NewTester(func() {
		e.s.consoleRightDrawerFiles()
	}, 360, 600)
	if !filesTester.HasText(savedCard.Title) || !filesTester.HasText("venue_budget.md") {
		t.Fatalf("expected card and file in right drawer deliverables, got: %v", filesTester.Texts())
	}
	if err := filesTester.Click(savedCard.Title); err != nil {
		t.Fatalf("click saved card: %v", err)
	}
	if e.s.console.view != cViewChat {
		t.Fatalf("clicking deliverable card navigated away from chat to view=%v", e.s.console.view)
	}
	openedCard := false
	for _, f := range e.s.frags.open {
		if f.pinnedCard != nil && f.pinnedCard.Title == savedCard.Title {
			openedCard = true
			break
		}
	}
	if !openedCard {
		t.Fatalf("expected saved card to pop directly on desktop")
	}

	// Clicking the file deliverable must also stay in cViewChat and open directly in Artifact viewer.
	if err := filesTester.Click("venue_budget.md"); err != nil {
		t.Fatalf("click deliverable file: %v", err)
	}
	if e.s.console.view != cViewChat {
		t.Fatalf("clicking deliverable file navigated away from chat to view=%v", e.s.console.view)
	}

	// 2. Seed a global/main Inbox item and a side-session-specific Inbox item.
	_, _ = e.s.data.Inbox.Add(apps.NewInboxItem{
		Kind:      apps.InboxA2A,
		Title:     "Re: A2A 连通性测试",
		Body:      "主聊收件箱协作消息",
		SessionID: mainSessionID,
	})
	e.s.startSideChat("QA1216 看空档", "")
	sideID := e.s.activeSessID()
	_, _ = e.s.data.Inbox.Add(apps.NewInboxItem{
		Kind:      apps.InboxApproval,
		Title:     "当前旁聊专属审批",
		Body:      "仅属于本旁聊的动态",
		SessionID: sideID,
	})

	// In Side Chat: must NOT see global Inbox / LAN A2A / main inbox item; MUST see its own session item.
	sideTeamTester := ui.NewTester(func() {
		e.s.consoleRightDrawerTeam()
	}, 360, 600)
	if sideTeamTester.HasText("收件箱动态") || sideTeamTester.HasText("LAN A2A") || sideTeamTester.HasText("Re: A2A 连通性测试") {
		t.Fatalf("side chat activity tab leaked global inbox or LAN A2A: %v", sideTeamTester.Texts())
	}
	if !sideTeamTester.HasText("当前会话动态") || !sideTeamTester.HasText("当前旁聊专属审批") {
		t.Fatalf("side chat activity tab missing own session activity: %v", sideTeamTester.Texts())
	}

	// In Main Chat: MUST see global Inbox & LAN A2A.
	e.s.switchSession(mainSessionID)
	mainTeamTester := ui.NewTester(func() {
		e.s.consoleRightDrawerTeam()
	}, 360, 600)
	if !mainTeamTester.HasText("收件箱动态") || !mainTeamTester.HasText("Re: A2A 连通性测试") {
		t.Fatalf("main chat activity tab missing global inbox activity: %v", mainTeamTester.Texts())
	}
}
