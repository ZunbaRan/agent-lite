package botroster

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMachineNameResolutionAndCaching(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"strips .local", "Lu-MacBook-Pro.local", "Lu-MacBook-Pro"},
		{"strips .lan and trailing dot", "Studio-Mini.lan.", "Studio-Mini"},
		{"strips .home.arpa", "OfficeDesk.home.arpa", "OfficeDesk"},
		{"strips invisible format runes", "\u200b\ufeffLu's\tMac\n\r.local\u200d", "Lu's Mac"},
		{"truncates over 32 runes", "的超长机器名称测试一二三四五六七八九十甲乙丙丁戊己庚辛壬癸子丑寅卯辰巳.local", "的超长机器名称测试一二三四五六七八九十甲乙丙丁戊己庚辛壬癸子丑寅"},
		{"empty fallback", "   \u200b.local  ", FallbackAgentName},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CleanMachineAgentName(tc.input)
			if got != tc.want {
				t.Fatalf("CleanMachineAgentName(%q) = %q, want %q", tc.input, got, tc.want)
			}
			if len([]rune(got)) > MaxAgentNameRunes {
				t.Fatalf("expected <= %d runes, got %d (%q)", MaxAgentNameRunes, len([]rune(got)), got)
			}
		})
	}

	// Verify scutil LocalHostName -> ComputerName -> os.Hostname fallback priority.
	got := ResolveMachineAgentNameWith(
		func(key string) string {
			if key == "ComputerName" {
				return "Lu-Studio-M4.local"
			}
			return ""
		},
		func() (string, error) { return "dhcp-192-168-1-55.lan", nil },
	)
	if got != "Lu-Studio-M4" {
		t.Fatalf("expected ComputerName priority over polluted DHCP hostname, got %q", got)
	}

	gotFallback := ResolveMachineAgentNameWith(
		func(string) string { return "" },
		func() (string, error) { return "", errors.New("hostname unavailable") },
	)
	if gotFallback != FallbackAgentName {
		t.Fatalf("expected %q on total failure, got %q", FallbackAgentName, gotFallback)
	}

	// Prime Once and verify cached steady-state lookup is < 1ms.
	_ = ResolveMachineAgentName()
	start := time.Now()
	for i := 0; i < 1000; i++ {
		if n := ResolveMachineAgentName(); n == "" {
			t.Fatal("empty machine agent name")
		}
	}
	if dur := time.Since(start); dur > 5*time.Millisecond {
		t.Fatalf("cached ResolveMachineAgentName too slow: 1000 calls took %v", dur)
	}
}

func TestRosterCRUDPrivateDisjointnessAndNoFallbackAddressing(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	privRoot := filepath.Join(base, "private-bots")
	globalWS := filepath.Join(base, "workspace")

	activeRooms := map[string]map[string]bool{
		"grp-1": {"main": true},
	}
	var stoppedBots []string

	r, err := Open(Options{
		StateDir:        stateDir,
		PrivateBotsRoot: privRoot,
		MainName:        "Lu-Mac",
		GlobalWorkspace: globalWS,
		RoomChecker: func(roomID, botID string) bool {
			return activeRooms[roomID][botID]
		},
		OnStopBot: func(botID string) {
			stoppedBots = append(stoppedBots, botID)
		},
	})
	if err != nil {
		t.Fatalf("Open roster: %v", err)
	}

	if err := r.Delete(MainBotID); !errors.Is(err, ErrCannotDeleteMain) {
		t.Fatalf("expected ErrCannotDeleteMain, got %v", err)
	}
	tVal := true
	if _, err := r.Update(MainBotID, UpdateBotPatch{Private: &tVal}); !errors.Is(err, ErrMainCannotBePrivate) {
		t.Fatalf("expected ErrMainCannotBePrivate, got %v", err)
	}

	feBot, err := r.Create(CreateBotRequest{
		Name:         "前端架构师",
		Handle:       "@fe_arch",
		Role:         "UI architecture & GPU motion review",
		SystemPrompt: "Focus on 120Hz MD3E UI.",
		MCPStates:    map[string]CapabilityState{"figma": StateAlways, "github": StateCatalog},
		SkillStates:  map[string]CapabilityState{"design": StateAlways, "legacy": StateOff},
	})
	if err != nil {
		t.Fatalf("Create feBot: %v", err)
	}
	if feBot.Handle != "fe_arch" {
		t.Fatalf("unexpected handle %q", feBot.Handle)
	}
	activeRooms["grp-1"][feBot.ID] = true

	// Create Private Bot -> auto-provisions disjoint symlink-evaluated workspace & hides from peer list.
	privBot, err := r.Create(CreateBotRequest{
		Name:    "私人财务顾问",
		Handle:  "wealth_priv",
		Role:    "Personal tax & asset ledger",
		Private: true,
	})
	if err != nil {
		t.Fatalf("Create privBot: %v", err)
	}
	if !privBot.Private || !strings.Contains(privBot.WorkDir, privBot.ID) {
		t.Fatalf("expected disjoint private workspace, got %+v", privBot)
	}
	if len(r.List(false)) != 2 { // main + feBot ONLY
		t.Fatalf("Private bot leaked into peer List(false): %+v", r.List(false))
	}
	if _, ok := r.Get(privBot.ID, false); ok {
		t.Fatalf("Private bot leaked into peer Get(..., false)")
	}
	if len(r.List(true)) != 3 {
		t.Fatalf("UI List(true) should show 3 bots, got %d", len(r.List(true)))
	}

	// Non-private bot attempting to point WorkDir inside privateRoot must fail disjointness check.
	if _, err := r.Create(CreateBotRequest{
		Name:    "越界Bot",
		WorkDir: filepath.Join(privRoot, "sneaky"),
	}); !errors.Is(err, ErrDisjointWorkspaceReq) {
		t.Fatalf("expected ErrDisjointWorkspaceReq, got %v", err)
	}

	// Verify Logical Addressing & STRICT No-Cross-Context-Fallback Invariant.
	if sid, ok := r.ResolveLogicalSession("main"); !ok || sid != "main" {
		t.Fatalf("Resolve main = (%q, %v)", sid, ok)
	}
	if sid, ok := r.ResolveLogicalSession(FormatForegroundAddr(feBot.ID)); !ok || sid == "" {
		t.Fatalf("Resolve foreground = (%q, %v)", sid, ok)
	}

	taskSess := r.RegisterTaskThread("W-101", feBot.ID, "")
	if sid, ok := r.ResolveLogicalSession("task:W-101"); !ok || sid != taskSess {
		t.Fatalf("Resolve active task = (%q, %v), want %q", sid, ok, taskSess)
	}
	r.TerminateTaskThread("W-101")
	if sid, ok := r.ResolveLogicalSession("task:W-101"); ok || sid != "" {
		t.Fatalf("CRITICAL VIOLATION: terminated task:W-101 fell back to (%q, %v)!", sid, ok)
	}

	roomAddr := FormatRoomAddr("grp-1", feBot.ID)
	roomSess, ok := r.ResolveLogicalSession(roomAddr)
	if !ok || roomSess == "" {
		t.Fatalf("Resolve active room member = (%q, %v)", roomSess, ok)
	}
	// Remove feBot from room -> must strictly return ("", false), NEVER foreground:<feBot>!
	delete(activeRooms["grp-1"], feBot.ID)
	r.RemoveRoomThread("grp-1", feBot.ID)
	if sid, ok := r.ResolveLogicalSession(roomAddr); ok || sid != "" {
		t.Fatalf("CRITICAL VIOLATION: removed room member %s fell back to (%q, %v)!", roomAddr, sid, ok)
	}

	// Stop bot triggers cascade callback and blocks foreground resolution.
	if _, err := r.Stop(feBot.ID); err != nil {
		t.Fatalf("Stop feBot: %v", err)
	}
	if len(stoppedBots) != 1 || stoppedBots[0] != feBot.ID {
		t.Fatalf("expected cascade OnStopBot(%s), got %+v", feBot.ID, stoppedBots)
	}
	if sid, ok := r.ResolveLogicalSession(FormatForegroundAddr(feBot.ID)); ok || sid != "" {
		t.Fatalf("stopped bot foreground should not resolve, got (%q, %v)", sid, ok)
	}
}

func TestStewardWatermarksAndPartRollover(t *testing.T) {
	r, err := Open(Options{StateDir: t.TempDir(), MainName: "Studio-Mac"})
	if err != nil {
		t.Fatal(err)
	}
	bot, err := r.Create(CreateBotRequest{Name: "巡检Bot"})
	if err != nil {
		t.Fatal(err)
	}
	fgAddr := FormatForegroundAddr(bot.ID)
	origSess, ok := r.ResolveLogicalSession(fgAddr)
	if !ok {
		t.Fatal("expected initial foreground session")
	}

	// 1. Mid-task at 84% (>80% soft watermark) with open tool call -> Compact ([Checkpoint 1]).
	midTurns := []TranscriptTurn{
		{Role: "user", Text: "排查线上延迟抖动"},
		{Role: "assistant", Text: "正在拉取 p99 指标", ToolName: "metrics_query", HasPendingToolCall: true},
	}
	decMid := EvaluateSteward(0.84, midTurns, false, 1)
	if decMid.Action != StewardCompact || !strings.Contains(decMid.CheckpointHeader, "[Checkpoint 1]") {
		t.Fatalf("expected StewardCompact with [Checkpoint 1], got %+v", decMid)
	}

	// 2. Clean paragraph boundary at 85% -> Switch (PushThreadPart).
	cleanTurns := []TranscriptTurn{
		{Role: "user", Text: "排查线上延迟抖动"},
		{Role: "assistant", Text: "已定位到连接池耗尽并输出修复补丁。"},
	}
	decSwitch := EvaluateSteward(0.85, cleanTurns, false, 1)
	if decSwitch.Action != StewardSwitch {
		t.Fatalf("expected StewardSwitch at clean boundary >= 80%%, got %+v", decSwitch)
	}

	roll, err := r.PushThreadPart(fgAddr, "定位连接池泄漏，已给出 PR 方案", 28, 102400)
	if err != nil {
		t.Fatalf("PushThreadPart: %v", err)
	}
	if roll.LogicalAddress != fgAddr || roll.PreviousSessionID != origSess || roll.NewSessionID == origSess || roll.NewPartNumber != 2 {
		t.Fatalf("unexpected rollover result: %+v", roll)
	}
	if !strings.Contains(roll.HandoffPrompt, "[Handoff · part 2]") {
		t.Fatalf("missing [Handoff · part 2] header: %q", roll.HandoffPrompt)
	}

	// Logical address resolves seamlessly to new Part session while Segments archives Part 1!
	nowSess, ok := r.ResolveLogicalSession(fgAddr)
	if !ok || nowSess != roll.NewSessionID {
		t.Fatalf("logical address %s did not resolve to new session %s (got %s)", fgAddr, roll.NewSessionID, nowSess)
	}
	active, segs, ok := r.SegmentsForLogicalAddress(fgAddr)
	if !ok || active != roll.NewSessionID || len(segs) != 1 || segs[0].SessionID != origSess {
		t.Fatalf("unexpected segments chain: active=%q segs=%+v", active, segs)
	}
}

func TestZeroPrefixJitterPromptAndDeferredDropPack(t *testing.T) {
	r, err := Open(Options{StateDir: t.TempDir(), MainName: "Chief-Mac"})
	if err != nil {
		t.Fatal(err)
	}
	botA, err := r.Create(CreateBotRequest{
		Name:         "法务Bot",
		Handle:       "legal",
		Role:         "Contract compliance review",
		SystemPrompt: "Flag indemnity & IP clauses.",
		SkillStates: map[string]CapabilityState{
			"contract-audit": StateAlways,
			"gdpr-pack":      StateCatalog,
			"unused-pack":    StateOff,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	packs := []CapabilityPackSpec{
		{Name: "contract-audit", Kind: "skill", Summary: "Core contract review rules", FullContent: "FULL_CONTRACT_PLAYBOOK"},
		{Name: "gdpr-pack", Kind: "skill", Summary: "EU GDPR checklist", FullContent: "FULL_GDPR_PLAYBOOK"},
		{Name: "unused-pack", Kind: "skill", Summary: "Disabled pack", FullContent: "SHOULD_NEVER_APPEAR"},
	}

	capSess := NewTurnCapabilitySession(botA, packs, func(_ context.Context, name string) (string, error) {
		return "DYNAMICALLY_LOADED_" + name, nil
	})
	p1 := capSess.OnTurnStart()
	if !strings.HasPrefix(p1, TEAM_RULES) {
		t.Fatalf("TEAM_RULES must sit at byte 0 of Bot SystemPrompt")
	}
	if strings.Contains(p1, "SHOULD_NEVER_APPEAR") || strings.Contains(p1, "unused-pack") {
		t.Fatalf("Off pack leaked into prompt")
	}
	if strings.Contains(p1, "FULL_GDPR_PLAYBOOK") || !strings.Contains(p1, "- gdpr-pack (skill): EU GDPR checklist") {
		t.Fatalf("Catalog pack must render 1-line summary only, got:\n%s", p1)
	}

	// Create, rename, and delete other Bots mid-turn -> botA's prompt MUST NOT change by a single byte!
	botB, err := r.Create(CreateBotRequest{Name: "安全Bot", Role: "SecOps"})
	if err != nil {
		t.Fatal(err)
	}
	newName := "安全审计专家"
	_, _ = r.Update(botB.ID, UpdateBotPatch{Name: &newName})

	// Shared capability write protection: botA (non-Main) cannot edit shared skill "gdpr-pack", Main CAN.
	if err := r.CheckSharedCapabilityWrite(botA.ID, "skill", "gdpr-pack"); !errors.Is(err, ErrSharedCapabilityProtected) {
		t.Fatalf("expected non-Main bot blocked from editing shared skill, got %v", err)
	}
	if err := r.CheckSharedCapabilityWrite(MainBotID, "skill", "gdpr-pack"); err != nil {
		t.Fatalf("expected Main Chief allowed to edit shared skill, got %v", err)
	}

	_ = r.Delete(botB.ID)

	// Mid-turn UsePack + DropPack -> prompt prefix MUST remain 100% frozen (PrefixMutations() == 0)!
	loaded, err := capSess.UsePack(context.Background(), "gdpr-pack")
	if err != nil || loaded != "DYNAMICALLY_LOADED_gdpr-pack" {
		t.Fatalf("UsePack failed: loaded=%q err=%v", loaded, err)
	}
	deferred, err := capSess.DropPack("gdpr-pack")
	if err != nil || !deferred {
		t.Fatalf("expected DropPack deferred during active turn: deferred=%v err=%v", deferred, err)
	}
	if len(capSess.PendingDrops()) != 1 || capSess.PendingDrops()[0] != "gdpr-pack" {
		t.Fatalf("expected gdpr-pack in pendingDrops, got %+v", capSess.PendingDrops())
	}

	pMidTurn := capSess.CurrentSystemPrompt()
	if pMidTurn != p1 || capSess.PrefixMutations() != 0 {
		t.Fatalf("mid-turn prefix mutated! PrefixMutations=%d", capSess.PrefixMutations())
	}

	// Also verify rebuild for botA directly after teammate churn is 100% identical to p1!
	if fresh := BuildBotSystemPrompt(botA, packs); fresh != p1 {
		t.Fatalf("teammate churn altered botA's BuildBotSystemPrompt!")
	}

	dropped := capSess.OnTurnEnd()
	if len(dropped) != 1 || dropped[0] != "gdpr-pack" {
		t.Fatalf("expected OnTurnEnd to drain gdpr-pack, got %+v", dropped)
	}
	if capSess.PrefixMutations() != 0 {
		t.Fatalf("expected PrefixMutations() == 0 after OnTurnEnd, got %d", capSess.PrefixMutations())
	}
}
