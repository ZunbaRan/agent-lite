package botpool

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/botcoord"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
)

type heavyMockBackend struct {
	payload []byte // simulates a heavy 512KB in-memory agent buffer while hot
	events  chan agent.Event
	closed  bool
}

func newHeavyMockBackend() *heavyMockBackend {
	buf := make([]byte, 512*1024)
	for i := range buf {
		buf[i] = byte(i % 251)
	}
	return &heavyMockBackend{
		payload: buf,
		events:  make(chan agent.Event, 4),
	}
}

func (b *heavyMockBackend) Prompt(string) error          { return nil }
func (b *heavyMockBackend) Abort() error                 { return nil }
func (b *heavyMockBackend) NewSession() error            { return nil }
func (b *heavyMockBackend) SetModel(string, string) error { return nil }
func (b *heavyMockBackend) Events() <-chan agent.Event   { return b.events }
func (b *heavyMockBackend) Status() agent.Status         { return agent.Ready }
func (b *heavyMockBackend) Restart() error               { return nil }
func (b *heavyMockBackend) Close() error {
	b.closed = true
	b.payload = nil
	return nil
}

func TestEvictionGuardsColdZeroWakeAndPrivateOutboundGate(t *testing.T) {
	dir := t.TempDir()
	r, err := botroster.Open(botroster.Options{
		StateDir:        dir,
		PrivateBotsRoot: filepath.Join(dir, "private-bots"),
		MainName:        "Studio-Chief",
	})
	if err != nil {
		t.Fatal(err)
	}
	botA, _ := r.Create(botroster.CreateBotRequest{Name: "架构Bot", Handle: "arch"})
	privBot, _ := r.Create(botroster.CreateBotRequest{Name: "隐私Bot", Handle: "vault", Private: true})

	var mu sync.Mutex
	var reapedMCPs []string
	approveOutbound := false

	pool, err := New(Options{
		Roster:        r,
		TranscriptDir: filepath.Join(dir, "transcripts"),
		IdleTimeout:   5 * time.Minute,
		Factory: func(logicalAddr, sessionID string, bot botroster.BotProfile) (agent.Backend, []string, error) {
			return newHeavyMockBackend(), []string{"mcp-github"}, nil
		},
		OnMCPZeroRef: func(mcpName string) {
			mu.Lock()
			reapedMCPs = append(reapedMCPs, mcpName)
			mu.Unlock()
		},
		ConfirmPrivateOutbound: func(_ context.Context, fromBot, toBot botroster.BotProfile, summary string) bool {
			return approveOutbound
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// 1. Cold JSONL write + read MUST NOT instantiate any hot backend!
	fgA := botroster.FormatForegroundAddr(botA.ID)
	sessA, _ := r.ResolveLogicalSession(fgA)
	if err := pool.AppendColdMessage(sessA, ColdMessage{Seq: 1, Role: "assistant", Text: "冷态持久化历史结论"}); err != nil {
		t.Fatal(err)
	}
	coldMsgs, err := pool.ColdReadHistory(fgA, 10)
	if err != nil || len(coldMsgs) != 1 || pool.FactoryCallCount() != 0 || pool.HotCount() != 0 {
		t.Fatalf("cold read instantiated hot backend! len=%d factoryCalls=%d hot=%d",
			len(coldMsgs), pool.FactoryCallCount(), pool.HotCount())
	}

	// 2. Acquire warms slot and increments external MCP refcount.
	if _, _, err := pool.Acquire(fgA); err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if pool.HotCount() != 1 || pool.MCPRefCount("mcp-github") != 1 {
		t.Fatalf("expected 1 hot slot and mcp-github ref=1")
	}

	// Age slot past 5 min, but block eviction with each of the 4 guards!
	past := time.Now().Add(-6 * time.Minute)
	for _, tc := range []struct {
		name string
		set  func(at *bool, ow *int, as *int, df *bool)
	}{
		{"ActiveTurn", func(at *bool, ow *int, as *int, df *bool) { *at, *ow, *as, *df = true, 0, 0, false }},
		{"OpenWaits", func(at *bool, ow *int, as *int, df *bool) { *at, *ow, *as, *df = false, 1, 0, false }},
		{"ActiveStreams", func(at *bool, ow *int, as *int, df *bool) { *at, *ow, *as, *df = false, 0, 1, false }},
		{"DirtyFlushPending", func(at *bool, ow *int, as *int, df *bool) { *at, *ow, *as, *df = false, 0, 0, true }},
	} {
		pool.UpdateSlotGuards(fgA, tc.set)
		pool.Touch(fgA, past)
		if evicted := pool.EvictIdle(time.Now()); len(evicted) != 0 {
			t.Fatalf("guard %s failed to prevent eviction!", tc.name)
		}
	}

	// Clear all 4 guards -> 5-minute idle eviction succeeds and reaps external MCP!
	pool.UpdateSlotGuards(fgA, func(at *bool, ow *int, as *int, df *bool) { *at, *ow, *as, *df = false, 0, 0, false })
	pool.Touch(fgA, past)
	evicted := pool.EvictIdle(time.Now())
	if len(evicted) != 1 || pool.HotCount() != 0 || pool.MCPRefCount("mcp-github") != 0 {
		t.Fatalf("expected clean eviction, got evicted=%+v hot=%d", evicted, pool.HotCount())
	}
	mu.Lock()
	reaped := len(reapedMCPs)
	mu.Unlock()
	if reaped != 1 {
		t.Fatalf("expected mcp-github reaped on 0 ref, got %d", reaped)
	}

	// 3. Private Bot invisibility & one-way outbound UI confirm gate.
	if _, _, err := pool.CheckBotCallPermission(context.Background(), botA.ID, privBot.ID, "ping"); !errors.Is(err, ErrPrivateBotInvisible) {
		t.Fatalf("expected Private Bot invisible to ordinary peer, got %v", err)
	}
	approveOutbound = false
	if _, _, err := pool.CheckBotCallPermission(context.Background(), privBot.ID, botA.ID, "tax summary"); !errors.Is(err, ErrPrivateOutboundDenied) {
		t.Fatalf("expected unapproved Private outbound denied, got %v", err)
	}
	approveOutbound = true
	if _, _, err := pool.CheckBotCallPermission(context.Background(), privBot.ID, botA.ID, "tax summary"); err != nil {
		t.Fatalf("expected UI-approved Private outbound allowed, got %v", err)
	}
}

func TestMemoryBudget_20BotsAnd10GroupsEvictedDeltaUnder5MB(t *testing.T) {
	dir := t.TempDir()
	r, err := botroster.Open(botroster.Options{
		StateDir:        dir,
		PrivateBotsRoot: filepath.Join(dir, "private-bots"),
		MainName:        "Chief-Mac",
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := botcoord.Open(botcoord.Config{
		DBPath:          filepath.Join(dir, "bots_coord.sqlite"),
		AddressResolver: r.ResolveLogicalSession,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	rm, err := botroom.Open(botroom.Options{
		StateDir: dir,
		Roster:   r,
		Coord:    c,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rm.Close()

	pool, err := New(Options{
		Roster:           r,
		Coord:            c,
		TranscriptDir:    filepath.Join(dir, "transcripts"),
		IdleTimeout:      5 * time.Minute,
		KeepMainResident: true,
		Factory: func(logicalAddr, sessionID string, bot botroster.BotProfile) (agent.Backend, []string, error) {
			return newHeavyMockBackend(), []string{"ext-mcp-" + bot.ID}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Warm single "main" baseline and measure baseline live heap (HeapAlloc).
	if _, _, err := pool.Acquire("main"); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.GC()
	var baseMS runtime.MemStats
	runtime.ReadMemStats(&baseMS)

	// Provision 20 specialist Bots + 10 Multi-Bot Groups (50+ logical threads),
	// warm every single Bot and room session with 512KB payloads (>25 MB while hot!),
	// write cold history & FTS entries, then evict idle sessions after 5 minutes.
	var botIDs []string
	for i := 0; i < 20; i++ {
		bp, err := r.Create(botroster.CreateBotRequest{
			Name:   fmt.Sprintf("专职Bot-%02d", i),
			Handle: fmt.Sprintf("spec_%02d", i),
			Role:   "Specialist context shard",
		})
		if err != nil {
			t.Fatal(err)
		}
		botIDs = append(botIDs, bp.ID)
		fg := botroster.FormatForegroundAddr(bp.ID)
		_, sessID, err := pool.Acquire(fg)
		if err != nil {
			t.Fatal(err)
		}
		_ = pool.AppendColdMessage(sessID, ColdMessage{Seq: 1, Role: "assistant", Text: "领域沉淀结论"})
		pool.Touch(fg, time.Now().Add(-10*time.Minute))
	}

	for g := 0; g < 10; g++ {
		members := []string{"main", botIDs[(g*2)%20], botIDs[(g*2+1)%20], botIDs[(g*2+2)%20]}
		grp, err := rm.CreateGroup(botroom.CreateGroupRequest{
			Name:       fmt.Sprintf("架构协同群-%02d", g),
			Mode:       botroom.ModeAdmin,
			AdminBotID: "main",
			MemberIDs:  members,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = rm.PostUserInvite(grp.ID, "Lu", "同步当前里程碑进展")
		for _, mid := range members[1:] {
			rAddr := botroster.FormatRoomAddr(grp.ID, mid)
			if _, _, err := pool.Acquire(rAddr); err != nil {
				t.Fatal(err)
			}
			pool.Touch(rAddr, time.Now().Add(-10*time.Minute))
		}
	}

	// Evict all 20 Bots + 30 room threads (50 hot backends) while keeping "main" resident.
	evicted := pool.EvictIdle(time.Now())
	if len(evicted) != 50 || pool.HotCount() != 1 {
		t.Fatalf("expected 50 sessions evicted leaving only main hot, got evicted=%d hot=%d", len(evicted), pool.HotCount())
	}

	// Perform cold UI list + cold transcript read + FTS query -> 0 re-instantiations!
	callsBeforeCold := pool.FactoryCallCount()
	_ = r.List(true)
	_ = rm.ListGroups()
	_, _ = pool.ColdReadHistory(botroster.FormatForegroundAddr(botIDs[0]), 5)
	if pool.FactoryCallCount() != callsBeforeCold {
		t.Fatalf("cold UI/history reads re-instantiated evicted bots!")
	}

	runtime.GC()
	runtime.GC()
	var afterMS runtime.MemStats
	runtime.ReadMemStats(&afterMS)

	var deltaBytes int64
	if afterMS.HeapAlloc > baseMS.HeapAlloc {
		deltaBytes = int64(afterMS.HeapAlloc - baseMS.HeapAlloc)
	}
	const limit5MB = 5 * 1024 * 1024
	t.Logf("20 Bots + 10 Groups idle evicted HeapAlloc: baseline=%d KB, after=%d KB, delta=%d KB (limit=5120 KB)",
		baseMS.HeapAlloc/1024, afterMS.HeapAlloc/1024, deltaBytes/1024)
	if deltaBytes >= limit5MB {
		t.Fatalf("idle memory delta %d bytes (%.2f MB) exceeded < 5 MB red line!", deltaBytes, float64(deltaBytes)/(1024*1024))
	}
}
