package botroom

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agentlite/internal/botcoord"
	"agentlite/internal/botroster"
)

func setupRoomTestEnv(t *testing.T) (*botroster.Roster, *botcoord.Coordinator, *Manager) {
	t.Helper()
	dir := t.TempDir()
	r, err := botroster.Open(botroster.Options{
		StateDir:        dir,
		PrivateBotsRoot: filepath.Join(dir, "private-bots"),
		MainName:        "Chief-Mac",
	})
	if err != nil {
		t.Fatalf("Open roster: %v", err)
	}
	c, err := botcoord.Open(botcoord.Config{
		DBPath:          filepath.Join(dir, "bots_coord.sqlite"),
		AddressResolver: r.ResolveLogicalSession,
	})
	if err != nil {
		t.Fatalf("Open coord: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	m, err := Open(Options{
		StateDir: dir,
		Roster:   r,
		Coord:    c,
	})
	if err != nil {
		t.Fatalf("Open room manager: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return r, c, m
}

func TestThreeWayZeroEchoProtocolAndPassSilence(t *testing.T) {
	r, _, m := setupRoomTestEnv(t)

	botA, _ := r.Create(botroster.CreateBotRequest{Name: "前端Bot", Handle: "fe", WorkDir: "/tmp/proj-a"})
	botB, _ := r.Create(botroster.CreateBotRequest{Name: "后端Bot", Handle: "be", WorkDir: "/tmp/proj-a"})
	privBot, _ := r.Create(botroster.CreateBotRequest{Name: "隐私Bot", Handle: "priv", Private: true})

	// Private bot MUST be rejected from group creation and invite!
	if _, err := m.CreateGroup(CreateGroupRequest{
		Name:      "非法群",
		MemberIDs: []string{"main", privBot.ID},
	}); !errors.Is(err, ErrPrivateBotForbiddenInRoom) {
		t.Fatalf("expected ErrPrivateBotForbiddenInRoom, got %v", err)
	}

	grp, err := m.CreateGroup(CreateGroupRequest{
		Name:       "核心架构群",
		Mode:       ModeAdmin,
		AdminBotID: "main",
		MemberIDs:  []string{"main", botA.ID, botB.ID},
		ScopeKey:   botA.ScopeKey,
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if _, err := m.InviteMember(grp.ID, privBot.ID); !errors.Is(err, ErrPrivateBotForbiddenInRoom) {
		t.Fatalf("expected InviteMember(privBot) to fail, got %v", err)
	}

	// 1. User invite without @mention in Admin mode -> wakes ONLY Admin ("main").
	inv1, err := m.PostUserInvite(grp.ID, "Lu", "大家看下这次发版计划")
	if err != nil || !reflect.DeepEqual(inv1.WakeTargets, []string{"main"}) {
		t.Fatalf("Admin invite expected WakeTargets=[main], got %+v err=%v", inv1.WakeTargets, err)
	}

	// 2. User invite with explicit @fe @be -> wakes [botA, botB] in parallel.
	inv2, err := m.PostUserInvite(grp.ID, "Lu", "请 @fe 和 @be 分别评估接口耗时")
	if err != nil || !reflect.DeepEqual(inv2.WakeTargets, []string{botA.ID, botB.ID}) {
		t.Fatalf("Explicit @invite expected [%s, %s], got %+v err=%v", botA.ID, botB.ID, inv2.WakeTargets, err)
	}

	// 3. CRITICAL RED LINE: Bot visible reply containing "@be @Chief-Mac" MUST produce 0 wakeups!
	vis1, err := m.PostBotVisible(grp.ID, botA.ID, "前端已完成压测，辛苦 @be 和 @Chief-Mac 知悉！")
	if err != nil {
		t.Fatalf("PostBotVisible: %v", err)
	}
	if len(vis1.WakeTargets) != 0 {
		t.Fatalf("ECHO LOOP BUG: visible message triggered WakeTargets=%+v (MUST BE 0)!", vis1.WakeTargets)
	}
	if len(vis1.Mentions) == 0 {
		t.Fatalf("expected @mentions preserved for UI highlight pill, got empty")
	}

	// 4. Switch to Everyone mode -> un-mentioned invite wakes [main, fe, be]; [PASS] skips silently!
	_, _ = m.SetGroupMode(grp.ID, ModeEveryone)
	inv3, err := m.PostUserInvite(grp.ID, "Lu", "还有补充风险吗？")
	if err != nil || len(inv3.WakeTargets) != 3 || inv3.WakeTargets[0] != "main" {
		t.Fatalf("Everyone mode expected [main, fe, be], got %+v err=%v", inv3.WakeTargets, err)
	}
	passEntry, err := m.PostBotVisible(grp.ID, botB.ID, "  [pass] ")
	if err != nil || !passEntry.SuppressedPass || len(passEntry.WakeTargets) != 0 {
		t.Fatalf("expected [PASS] marked SuppressedPass=true with 0 wakeups, got %+v err=%v", passEntry, err)
	}
	visibleLedger, err := m.ReadLedger(grp.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range visibleLedger {
		if e.SuppressedPass {
			t.Fatalf("[PASS] entry leaked into UI visible ledger!")
		}
	}
}

func TestStructuredGroupDelegationStaleLeaveAndUnseenCursorScopeGate(t *testing.T) {
	r, c, m := setupRoomTestEnv(t)

	sameScopeBot, _ := r.Create(botroster.CreateBotRequest{Name: "同域Bot", Handle: "same", ScopeKey: "proj-alpha"})
	diffScopeBot, _ := r.Create(botroster.CreateBotRequest{Name: "异域Bot", Handle: "diff", ScopeKey: "proj-other"})

	grp, err := m.CreateGroup(CreateGroupRequest{
		Name:       "Alpha攻坚群",
		Mode:       ModeAdmin,
		AdminBotID: "main",
		MemberIDs:  []string{"main", sameScopeBot.ID, diffScopeBot.ID},
		ScopeKey:   "proj-alpha",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Post 16 messages so first-time unseen window caps at RoomFirstLook (12) and skips 4.
	for i := 1; i <= 16; i++ {
		_, err := m.PostUserInvite(grp.ID, "Lu", fmt.Sprintf("讨论议题 #%d：分布式上下文窗口测试", i))
		if err != nil {
			t.Fatal(err)
		}
	}

	// Same-scope bot gets ownChatBrief injected on first turn + 12 capped unseen messages (4 skipped).
	feedSame, err := m.BuildMemberTurnFeed(grp.ID, sameScopeBot.ID, "同项目私聊备忘：优先采用 WAL 模式")
	if err != nil {
		t.Fatal(err)
	}
	if !feedSame.InjectedOwnChatBrief || len(feedSame.Entries) != RoomFirstLook || feedSame.SkippedCount != 4 {
		t.Fatalf("same-scope first look mismatch: injected=%v len=%d skipped=%d",
			feedSame.InjectedOwnChatBrief, len(feedSame.Entries), feedSame.SkippedCount)
	}

	// Different-scope bot MUST NOT inject ownChatBrief (preventing cross-project note_bot contamination!).
	feedDiff, err := m.BuildMemberTurnFeed(grp.ID, diffScopeBot.ID, "无关项目笔记：切勿串味到 Alpha 群")
	if err != nil {
		t.Fatal(err)
	}
	if feedDiff.InjectedOwnChatBrief || strings.Contains(feedDiff.FormattedPrompt, "无关项目笔记") {
		t.Fatalf("CROSS-PROJECT CONTAMINATION: diffScopeBot leaked ownChatBrief into group!")
	}

	// Structured delegate_work fan-out in group: main delegates to [sameScopeBot, diffScopeBot].
	_, dispatched, err := m.DelegateInGroup(grp.ID, "main", []string{sameScopeBot.ID, diffScopeBot.ID}, "核查 SQLite 触发器与 FTS5 索引", "")
	if err != nil || len(dispatched) != 2 {
		t.Fatalf("DelegateInGroup: len=%d err=%v", len(dispatched), err)
	}

	// First callee finishes -> wakes NOBODY yet (fan-out barrier 1 remaining).
	resEntry1, sr1, err := m.SettleGroupCall(grp.ID, sameScopeBot.ID, dispatched[0].CallID, "main", "触发器审计通过")
	if err != nil || sr1.WokeParent || len(resEntry1.WakeTargets) != 0 {
		t.Fatalf("expected 0 wakeups on 1/2 group delegation settlement, got entry=%+v sr=%+v err=%v", resEntry1, sr1, err)
	}

	// Second callee finishes -> wakes ONLY original delegator "main" ONCE!
	resEntry2, sr2, err := m.SettleGroupCall(grp.ID, diffScopeBot.ID, dispatched[1].CallID, "main", "FTS5 索引通过")
	if err != nil || !sr2.WokeParent || !reflect.DeepEqual(resEntry2.WakeTargets, []string{"main"}) {
		t.Fatalf("expected single wake of delegator 'main', got targets=%+v sr=%+v err=%v", resEntry2.WakeTargets, sr2, err)
	}

	// Verify late receipt after delegator leaves room produces 0 foreground pollution!
	_, subDisp, err := m.DelegateInGroup(grp.ID, sameScopeBot.ID, []string{diffScopeBot.ID}, "离开群前的异步请求", "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = m.RemoveMember(grp.ID, sameScopeBot.ID)
	sameFG, _ := c.EnsureForegroundWork(sameScopeBot.ID, botroster.FormatForegroundAddr(sameScopeBot.ID), -1)

	_, lateSR, err := m.SettleGroupCall(grp.ID, diffScopeBot.ID, subDisp[0].CallID, sameScopeBot.ID, "迟到的群委派回执")
	if err != nil || lateSR.DeliveryStatus != "dropped_stale" || lateSR.WokeParent {
		t.Fatalf("expected late room receipt after member left to drop stale, got %+v err=%v", lateSR, err)
	}
	fgInbox, _ := c.DrainPreStepInbox(sameFG.WorkID)
	if len(fgInbox) != 0 {
		t.Fatalf("CRITICAL: late room receipt polluted removed member's foreground private chat: %+v", fgInbox)
	}

	// Verify FTS5 cross-vault retrieval: read_own_chat across archived segments & read_group_chat.
	_, _ = m.FTS().RecordOwnChat(sameScopeBot.ID, "sess-p1", 1, "", "assistant", "Part 1 历史决议：采用 Seatbelt 内核级沙箱隔离 private-bots")
	_, _ = m.FTS().RecordOwnChat(sameScopeBot.ID, "sess-p2", 2, "", "assistant", "Part 2 当前进展：已完成 5 表触发器")

	ownHits, err := m.ReadOwnChat(ReadOwnChatRequest{
		CallerBotID: sameScopeBot.ID,
		Mode:        "query",
		Query:       "Seatbelt 沙箱",
	})
	if err != nil || len(ownHits.Hits) != 1 || ownHits.Hits[0].PartNum != 1 {
		t.Fatalf("read_own_chat failed across Part 1 segment: %+v err=%v", ownHits, err)
	}

	grpHits, err := m.ReadGroupChat("main", ReadGroupChatRequest{
		GroupID: grp.ID,
		Mode:    "query",
		Query:   "触发器",
	})
	if err != nil || len(grpHits.Hits) == 0 {
		t.Fatalf("read_group_chat failed: %+v err=%v", grpHits, err)
	}
}
