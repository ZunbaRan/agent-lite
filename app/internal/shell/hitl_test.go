package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
)

func TestHITLProactiveLitePopupAndNotificationJumpToChat(t *testing.T) {
	e := newEnv(t)

	var notices []hitlNotice
	e.s.hitlNotifyHook = func(ev hitlNotice) {
		notices = append(notices, ev)
	}

	// 1. Confirm card (e.g. A2A privacy or destructive action) while Chat Panel
	//    is closed -> proactively pops up in Lite mode (with confirm card visible)
	//    AND emits a linked system notification.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		done <- e.s.confirm(ctx, mcpserver.ConfirmRequest{
			Title: "允许向「同事助理」共享本机隐私信息？",
			Items: []string{"读取 ~/Documents/plan.md"},
			Verb:  "允许读取并回复",
		})
	}()

	// Drain queued onMain callback from confirm().
	deadline := time.Now().Add(time.Second)
	for len(notices) == 0 && time.Now().Before(deadline) {
		e.s.runQueued()
		time.Sleep(5 * time.Millisecond)
	}
	if len(notices) != 1 {
		t.Fatalf("expected 1 HITL confirm notification, got %d", len(notices))
	}
	ev := notices[0]
	if !ev.PopLite || ev.Group != "hitl-confirm" || ev.MsgID <= 0 {
		t.Fatalf("unexpected confirm hitlNotice: %+v", ev)
	}
	if e.s.hitlLitePops != 1 {
		t.Fatalf("expected proactive Lite popup count = 1, got %d", e.s.hitlLitePops)
	}
	// Confirm card MUST stay visible in Lite view (never wiped by s.lite.from).
	if replyTurns, _, _, _, showCards, _ := e.s.liteViewState(); !showCards || len(replyTurns) == 0 {
		t.Fatalf("expected confirm card to be visible in Lite mode, got showCards=%v turns=%d", showCards, len(replyTurns))
	}

	// Clicking the system notification jumps directly into Chat mode!
	e.s.panelOpen = false
	e.s.jumpFromNotification(ev)
	if !e.s.panelOpen {
		t.Fatalf("clicking confirm notification must jump into Chat mode (panelOpen=true)")
	}

	// Answer the pending confirm card to release goroutine cleanly.
	for _, m := range e.s.chat.msgs {
		if m.confirm != nil && m.confirm.state == confirmPending {
			e.s.answerConfirm(m.confirm, true)
		}
	}
	if ok := <-done; !ok {
		t.Fatalf("expected confirm() to return true after approval")
	}

	// 2. Clicking a Permissions notification jumps into Chat mode AND opens builtin:permissions.
	e.s.panelOpen = false
	e.s.jumpFromNotification(hitlNotice{
		ID:         "perm-1",
		Title:      "需要系统权限授权",
		TargetCard: "builtin:permissions",
	})
	if !e.s.panelOpen {
		t.Fatalf("clicking permission notification must switch to Chat mode")
	}
	if e.s.frags.byID("builtin:permissions") == nil {
		t.Fatalf("clicking permission notification must open builtin:permissions card")
	}

	// 3. Clicking an A2A Inbox notification jumps into Chat mode, opens Inbox,
	//    AND opens that exact message's Card 3 Detail sidecar!
	it, err := e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "msg-notif-1",
		Kind:       apps.InboxA2A,
		Title:      "联调确认",
		Body:       "麻烦确认一下下午 3 点的评审材料",
		FromName:   "小王的助理",
		FromAddr:   "10.0.0.12:19820",
	})
	if err != nil {
		t.Fatalf("add inbox item: %v", err)
	}
	e.s.panelOpen = false
	e.s.jumpFromNotification(hitlNotice{
		ID:          "a2a-msg-notif-1",
		Title:       "A2A 来信 · 小王的助理",
		TargetCard:  "builtin:inbox",
		SidecarKind: "inbox_item",
		SidecarID:   it.ID,
	})
	if !e.s.panelOpen {
		t.Fatalf("clicking A2A notification must switch to Chat mode")
	}
	if e.s.frags.byID("builtin:inbox") == nil {
		t.Fatalf("clicking A2A notification must open builtin:inbox")
	}
	if kind, id, _ := e.s.SidecarOpen(); kind != "inbox_item" || id != it.ID {
		t.Fatalf("clicking A2A notification must open exact inbox_item sidecar, got kind=%q id=%q", kind, id)
	}

	// 4. Interactive decision card arriving while away surfaces proactively in Lite
	//    and its notification jumps to Chat mode + the pinned card.
	e.s.panelOpen = false
	e.s.autoPopUI = true
	beforeNotices := len(notices)
	e.s.showCard(card.Card{
		Title:  "方案评审待拍板",
		Blocks: []card.Block{{Type: "markdown", Text: "请选择方案 A 或方案 B。"}},
		Actions: []card.Action{
			{ID: "a", Label: "采用方案 A", Kind: "ask", Prompt: "采用方案 A"},
		},
	})
	if len(notices) != beforeNotices+1 {
		t.Fatalf("expected interactive decision card to emit HITL notification, got %d -> %d", beforeNotices, len(notices))
	}
	cardEv := notices[len(notices)-1]
	if !cardEv.PopLite || !strings.HasPrefix(cardEv.TargetCard, "pinned:") {
		t.Fatalf("unexpected interactive card hitlNotice: %+v", cardEv)
	}
	e.s.panelOpen = false
	e.s.jumpFromNotification(cardEv)
	if !e.s.panelOpen || e.s.frags.byID(cardEv.TargetCard) == nil {
		t.Fatalf("clicking card notification must jump to Chat mode + pinned card %q", cardEv.TargetCard)
	}
}
