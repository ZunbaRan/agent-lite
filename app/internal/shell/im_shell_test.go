package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/botroster"
	"agentlite/internal/control"
	"agentlite/internal/im"
	"agentlite/internal/mcpserver"
)

func TestIMCrossOwnerForeignTurnPrivacyGate(t *testing.T) {
	e, _, _, _ := openReadexUXWorkspace(t)
	e.s.SetTeamDataDir(t.TempDir())
	e.s.team.inline = true
	defer e.s.Close()

	confirmCalls := 0
	allowNext := false
	e.s.a2aConfirm = func(_ context.Context, _ mcpserver.ConfirmRequest) bool {
		confirmCalls++
		return allowNext
	}

	botSess := "im-bot-legal-dm-abc"
	endTurn := e.s.BeginIMForeignTurn(IMForeignTurnScope{
		SessionID:     botSess,
		FromName:      "大周",
		FromHandle:    "dazhou",
		FromUID:       "u-dazhou",
		ConvID:        "dm-abc",
		ConvTitle:     "大周",
		BackingProjID: "t-shared1",
		ExchangeID:    "ex-100",
		Hop:           1,
	})
	defer endTurn()

	// 1. Narrow active-conversation read/send and own-owner consult are permitted without prompting.
	if block, reason := e.s.CheckA2AToolPrivacyForSession(botSess, "mcp__lite__im_manage", map[string]any{
		"action":  "read",
		"conv_id": "dm-abc",
	}); block {
		t.Fatalf("expected active conv read to be allowed, blocked: %s", reason)
	}
	if block, reason := e.s.CheckA2AToolPrivacyForSession(botSess, "mcp__lite__im_manage", map[string]any{
		"action":  "send",
		"conv_id": "dm-abc",
		"body":    "收到",
	}); block {
		t.Fatalf("expected active conv reply within hop cap to be allowed, blocked: %s", reason)
	}
	if block, reason := e.s.CheckA2AToolPrivacyForSession(botSess, "mcp__lite__im_liaison", map[string]any{
		"action":      "consult_owner",
		"exchange_id": "ex-100",
		"question":    "周五下午有空吗？",
	}); block {
		t.Fatalf("expected consult_owner to own owner to be allowed, blocked: %s", reason)
	}
	if block, reason := e.s.CheckA2AToolPrivacyForSession(botSess, "mcp__lite__project_space", map[string]any{
		"action":     "get",
		"project_id": "t-shared1",
	}); block {
		t.Fatalf("expected read-only lookup on backing shared project to be allowed, blocked: %s", reason)
	}
	if confirmCalls != 0 {
		t.Fatalf("expected 0 owner prompts for safe narrow tools, got %d", confirmCalls)
	}

	// 2. Reading a different IM conversation, local file read, bash, or read_own_chat MUST prompt and block when declined.
	for _, tc := range []struct {
		tool  string
		input map[string]any
	}{
		{"mcp__lite__im_manage", map[string]any{"action": "read", "conv_id": "dm-secret"}},
		{"read", map[string]any{"path": "/Users/lu/.ssh/id_ed25519"}},
		{"bash", map[string]any{"command": "cat ~/.zshrc"}},
		{"mcp__lite__read_own_chat", map[string]any{"query": "salary"}},
		{"mcp__lite__project_space", map[string]any{"action": "get", "project_id": "p-private"}},
	} {
		allowNext = false
		block, _ := e.s.CheckA2AToolPrivacyForSession(botSess, tc.tool, tc.input)
		if !block {
			t.Fatalf("expected %s (%v) to be blocked when owner declines", tc.tool, tc.input)
		}
	}

	// 3. Concurrent unrelated personal Workbench session is NEVER blocked by the foreign turn!
	if block, reason := e.s.CheckA2AToolPrivacyForSession("wb-personal", "bash", map[string]any{"command": "ls"}); block {
		t.Fatalf("unrelated personal workbench session must not be blocked: %s", reason)
	}

	// 4. Child task-* session delegated from a foreign turn inherits the exact privacy gate!
	endChild := e.s.InheritIMForeignTurn(botSess, "task-child-42")
	defer endChild()
	allowNext = false
	if block, _ := e.s.CheckA2AToolPrivacyForSession("task-child-42", "read", map[string]any{"path": "/etc/hosts"}); !block {
		t.Fatal("expected inherited child task session to enforce foreign privacy gate")
	}

	// 5. Cross-owner sessions are flagged so private ownChat memory is never polluted.
	if !e.s.IsSessionCrossOwnerForeign(botSess) || !e.s.IsSessionCrossOwnerForeign("task-child-42") || !e.s.IsSessionCrossOwnerForeign("im-liaison-ex-100") {
		t.Fatal("expected cross-owner foreign sessions to be recognized")
	}
}

func TestUnifiedIMServerlessLANDirectWhisperLiaisonCollabAndUI(t *testing.T) {
	// Peer A: @xiaolin hosts :19882 LAN Direct and exposes one public Bot + one Private Bot.
	hostEnv, _, _, _ := openReadexUXWorkspace(t)
	hostDir := t.TempDir()
	hostEnv.s.SetTeamDataDir(hostDir)
	hostEnv.s.team.inline = true
	defer hostEnv.s.Close()
	_, err := hostEnv.s.SaveLocalPassportProfile("小林", "xiaolin", "#3FA796")
	if err != nil {
		t.Fatalf("host SaveLocalPassportProfile: %v", err)
	}

	hostEnv.s.initBotService()
	pubBot, err := hostEnv.s.botSvc.Roster.Create(botroster.CreateBotRequest{
		Name:         "法务审查官",
		Handle:       "legal_bot",
		Role:         "负责合同条款风险审查",
		SystemPrompt: "TOP_SECRET_LEGAL_SYSTEM_PROMPT_NEVER_LEAK",
		WorkDir:      "/Users/xiaolin/private-legal-vault",
		Exposure:     botroster.ExposureContacts,
	})
	if err != nil {
		t.Fatalf("create exposed bot: %v", err)
	}
	privBot, err := hostEnv.s.botSvc.Roster.Create(botroster.CreateBotRequest{
		Name:     "私人日记助手",
		Handle:   "diary_bot",
		Private:  true,
		Exposure: botroster.ExposureContacts, // must be clamped to ExposureNone!
	})
	if err != nil {
		t.Fatalf("create private bot: %v", err)
	}
	if privBot.IsExposedToContacts() || !pubBot.IsExposedToContacts() {
		t.Fatalf("unexpected bot exposure flags: priv=%v pub=%v", privBot.IsExposedToContacts(), pubBot.IsExposedToContacts())
	}

	hostSt, err := hostEnv.s.EnsureLANIMHost()
	if err != nil {
		t.Fatalf("host EnsureLANIMHost: %v", err)
	}
	hostEnv.s.SyncIMRuntimeHosts()
	hostBridge := NewControlBridge(hostEnv.s, hostDir, "")

	// Peer B: @dazhou knocks on @xiaolin's LAN host via Ed25519 Passport + X25519 token seal.
	mateEnv, _, _, _ := openReadexUXWorkspace(t)
	mateDir := t.TempDir()
	mateEnv.s.SetTeamDataDir(mateDir)
	mateEnv.s.team.inline = true
	defer mateEnv.s.Close()
	_, err = mateEnv.s.SaveLocalPassportProfile("大周", "dazhou", "#E07A5F")
	if err != nil {
		t.Fatalf("mate SaveLocalPassportProfile: %v", err)
	}
	mateBridge := NewControlBridge(mateEnv.s, mateDir, "")

	knockRec, err := mateBridge.IMKnock(t.Context(), control.IMKnockClientRequest{
		URL:            hostSt.LocalURL,
		TLSFingerprint: hostSt.TLSFingerprint,
		Note:           "我是产品组大周，加个局域网好友",
	})
	if err != nil || knockRec.ID == "" {
		t.Fatalf("mate IMKnock failed: rec=%+v err=%v", knockRec, err)
	}

	// Host @xiaolin lists pending knocks and approves @dazhou.
	knocks, err := hostBridge.IMListKnocks(t.Context())
	if err != nil || len(knocks) == 0 {
		t.Fatalf("host IMListKnocks: list=%+v err=%v", knocks, err)
	}
	if _, err := hostBridge.IMDecideKnock(t.Context(), knockRec.ID, true); err != nil {
		t.Fatalf("host IMDecideKnock approve: %v", err)
	}

	// Host also approves reciprocal knock on mate's LAN host so both directions are paired.
	if mateKnocks, err := mateBridge.IMListKnocks(t.Context()); err == nil {
		for _, mk := range mateKnocks {
			if mk.Status == "pending" {
				_, _ = mateBridge.IMDecideKnock(t.Context(), mk.ID, true)
			}
		}
	}
	mateEnv.s.SyncIMRuntimeHosts()
	hostEnv.s.SyncIMRuntimeHosts()

	// @dazhou lists Contacts: sees @xiaolin + exposed Bot "法务审查官", NEVER "私人日记助手" or secret prompts!
	contacts, err := mateBridge.IMContacts(t.Context())
	if err != nil {
		t.Fatalf("mate IMContacts: %v", err)
	}
	var foundXiaolin *im.Contact
	for i := range contacts {
		if contacts[i].Handle == "xiaolin" || contacts[i].DisplayName == "小林" {
			foundXiaolin = &contacts[i]
			break
		}
	}
	if foundXiaolin == nil || foundXiaolin.Trust != im.TrustAccepted {
		t.Fatalf("expected @xiaolin as accepted contact, got contacts=%+v", contacts)
	}
	if len(foundXiaolin.ExposedBots) != 1 || foundXiaolin.ExposedBots[0].Handle != "legal_bot" {
		t.Fatalf("expected exactly 1 safe exposed bot (legal_bot), got %+v", foundXiaolin.ExposedBots)
	}

	// 1:1 DM from @dazhou -> @xiaolin + Local-Only Whisper Secretary triage & stale-draft lock.
	dmConv, err := mateBridge.IMCreateConversation(t.Context(), im.CreateConversationRequest{
		Kind:         im.ConvDM,
		PeerPersonID: foundXiaolin.PersonID,
		PeerUID:      foundXiaolin.Key,
	})
	if err != nil {
		t.Fatalf("open 1:1 DM: %v", err)
	}
	sent1, err := mateBridge.IMSend(t.Context(), dmConv.ID, im.SendMessageRequest{
		Body: "周四下午的架构评审撞期了，能不能改到周五下午三点？",
	})
	if err != nil || sent1.Seq != 1 {
		t.Fatalf("IMSend 1: msg=%+v err=%v", sent1, err)
	}

	// @xiaolin syncs and runs Whisper Secretary triage (must NOT mark read on server!).
	hostEnv.s.SyncIMRuntimeHosts()
	secSnap, err := hostBridge.IMRunTriage(t.Context(), dmConv.ID)
	if err != nil {
		t.Fatalf("host IMRunTriage: %v", err)
	}
	if secSnap.DecideCount+secSnap.ReplyCount < 1 || len(secSnap.Items) == 0 {
		t.Fatalf("expected Whisper Secretary to flag scheduling question, got %+v", secSnap)
	}
	draft, hasDraft, err := hostEnv.s.IMService().GetWhisperDraft(dmConv.ID)
	if err != nil || !hasDraft || draft.Outdated || strings.TrimSpace(draft.DraftReply) == "" {
		t.Fatalf("expected active WhisperDraft, got draft=%+v has=%v err=%v", draft, hasDraft, err)
	}

	// Render ConsoleView switched to "消息" subrail and verify native Whisper bar & conversation title render!
	imRT(hostEnv.s).subrailTab = "im"
	imRT(hostEnv.s).activeConvID = dmConv.ID
	hostEnv.s.console.view = cViewChat
	hostEnv.s.console.subrailOpen = true
	ct := ui.NewTester(hostEnv.s.ConsoleView, 1280, 820)
	settle(ct)
	if !ct.HasText("仅你可见") {
		t.Fatalf("expected Whisper Draft Bar ('仅你可见') in IM conversation stage")
	}

	// Stale-draft protection: @dazhou sends a follow-up message before @xiaolin clicks Send Now!
	_, err = mateBridge.IMSend(t.Context(), dmConv.ID, im.SendMessageRequest{
		Body: "补充一下，周五上午十点其实也可以！",
	})
	if err != nil {
		t.Fatalf("IMSend 2: %v", err)
	}
	_ = hostEnv.s.IMService().SyncAll(t.Context())
	draftAfter, ok, _ := hostEnv.s.IMService().GetWhisperDraft(dmConv.ID)
	if !ok || !draftAfter.Outdated {
		t.Fatalf("expected WhisperDraft to become Outdated after new message arrived, got %+v", draftAfter)
	}
	if _, serr := hostBridge.IMSendDraft(t.Context(), control.IMDraftActionRequest{ConvID: dmConv.ID}); serr == nil {
		t.Fatal("expected IMSendDraft to refuse sending an outdated draft without regeneration/edit")
	}

	// Diplomatic Agent-to-Agent Liaison (`LaneExchange`): @dazhou's Muse negotiates with @xiaolin's Liaison!
	exMsg, err := mateBridge.IMLiaisonAsk(t.Context(), im.LiaisonAskRequest{
		Target:    foundXiaolin.Key,
		Goal:      "协商评审改期并索取新接口文档地址",
		Questions: []string{"周五下午三点评审是否方便？", "新接口文档链接在哪里？"},
	})
	if err != nil || exMsg.ExchangeID == "" || exMsg.Lane != im.LaneExchange {
		t.Fatalf("IMLiaisonAsk failed: msg=%+v err=%v", exMsg, err)
	}
	_ = hostEnv.s.IMService().SyncAll(t.Context())

	// A background sync may have received the message first. Delivery runs
	// outside the host sync lock, so wait for this exchange's own card.
	waitFor(t, 2*time.Second, "owner consult for "+exMsg.ExchangeID, func() bool {
		consults, err := hostBridge.IMLiaisonConsults(t.Context())
		if err != nil {
			t.Fatalf("IMLiaisonConsults: %v", err)
		}
		for _, consult := range consults {
			if consult.ExchangeID == exMsg.ExchangeID {
				return true
			}
		}
		return false
	})
	if _, err := hostBridge.IMAnswerLiaisonConsult(t.Context(), exMsg.ExchangeID, "周五下午三点没问题，接口文档在共享项目 OVERVIEW.md 里"); err != nil {
		t.Fatalf("IMAnswerLiaisonConsult: %v", err)
	}

	// Live Collaboration Card (`MsgCollabCard`) shared in DM!
	collabMsg, err := hostBridge.IMShareCollab(t.Context(), dmConv.ID, control.IMShareCollabRequest{
		Card: im.CollabCard{
			ArtifactKind: "doc",
			StudioRoot:   "api-spec-v2",
			Title:        "统一 IM 接口规范 v2",
			Summary:      "Artifacts Studio 实时协作文档",
		},
		Body: "这是刚整理的接口文档，直接点卡片进来一起改：",
	})
	if err != nil || collabMsg.Kind != im.MsgCollabCard {
		t.Fatalf("IMShareCollab: msg=%+v err=%v", collabMsg, err)
	}

	_ = mateEnv.s.IMService().SyncAll(t.Context())
	chatMsgs, err := mateBridge.IMMessages(t.Context(), dmConv.ID, im.LaneChat, "", 50)
	if err != nil {
		t.Fatalf("mate IMMessages(chat): %v", err)
	}
	var sawSummaryPill, sawCollabCard bool
	for _, cm := range chatMsgs {
		if cm.Kind == im.MsgExchangeSummary && cm.Exchange != nil && cm.Exchange.State == im.ExchangeSettled {
			sawSummaryPill = true
		}
		if cm.Kind == im.MsgCollabCard && cm.Collab != nil && strings.Contains(cm.Collab.Title, "统一 IM 接口规范") {
			sawCollabCard = true
		}
	}
	if !sawSummaryPill || !sawCollabCard {
		t.Fatalf("expected settled MsgExchangeSummary pill (%v) and MsgCollabCard (%v) in LaneChat; got %+v", sawSummaryPill, sawCollabCard, chatMsgs)
	}
}
