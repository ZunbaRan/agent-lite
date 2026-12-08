package shell

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bgmgr"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/store"
)

func TestExperiments_DynamicMount_ConcurrentSessions_FTS5_And_Schedules(t *testing.T) {
	tmp := t.TempDir()
	dir, err := store.Open(filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.Local)
	data, err := apps.Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	sdb, err := memory.OpenSessionDB(filepath.Join(tmp, "workspace", "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()
	bgStore, err := bgmgr.Open(filepath.Join(tmp, "workspace", "bg_checkpoints"), bgmgr.WatchdogConfig{})
	if err != nil {
		t.Fatalf("bgmgr.Open: %v", err)
	}

	// Track spawned per-session backends.
	mainFake := agent.NewFake()
	sideFakes := map[string]*agent.Fake{}
	factory := func(sessionID, sessionDir, bgArtifactDir string) (agent.Backend, error) {
		f := agent.NewFake()
		sideFakes[sessionID] = f
		return f, nil
	}

	wikiLLM := func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		if strings.Contains(sys, "Knowledge-Wiki Analyzer") {
			return `{"summary":"Compiled facts","profile_fact":"Prefer concise legal memos","pages":[{"slug":"xinghai-cap","domain":"Deals","description":"Xinghai indemnity cap","facts":["- Cap HK$5M (source: main_transcript.txt, 2026-12-08)"]}]}`, nil
		}
		return `{"merges":[],"conflicts":[],"changes":[]}`, nil
	}

	s, err := New(Options{
		Data:           data,
		Registry:       capability.New(),
		Bus:            bus.New(),
		Backend:        mainFake,
		Dir:            dir,
		Memory:         mem,
		SessionDB:      sdb,
		BGStore:        bgStore,
		WikiLLM:        wikiLLM,
		BackendFactory: factory,
		HasKey:         true,
		PiOK:           true,
	})
	if err != nil {
		t.Fatalf("shell.New: %v", err)
	}
	defer s.closeAllSessionRuntimes()

	// --- Experiment 1: Dynamic Project Mount / Unmount (KV-Cache-safe tail context) ---
	p1, err := mem.CreateProjectSpace("xinghai-ma", "星海并购", "deal", "HK SPA")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	_, _ = mem.AddProjectSource(p1.ID, "spa_v2.md", []byte("Liability cap HK$5,000,000."))
	if err := s.MountProject(mainSessionID, p1.ID); err != nil {
		t.Fatalf("MountProject: %v", err)
	}
	prefix1 := s.chatScopePrefix()
	if !strings.Contains(prefix1, "[session_context]") || !strings.Contains(prefix1, "xinghai-ma") {
		t.Fatalf("expected mounted project xinghai-ma in tail context, got:\n%s", prefix1)
	}
	// Second turn with identical mount emits NO redundant block.
	if prefix2 := s.chatScopePrefix(); prefix2 != "" {
		t.Fatalf("expected empty prefix when mount unchanged, got:\n%s", prefix2)
	}
	// Unmount immediately updates tail context on next turn.
	if err := s.UnmountProject(mainSessionID, p1.ID); err != nil {
		t.Fatalf("UnmountProject: %v", err)
	}
	prefix3 := s.chatScopePrefix()
	if strings.Contains(prefix3, "mounted_projects:") {
		t.Fatalf("expected unmounted project excluded from next turn, got:\n%s", prefix3)
	}
	_ = s.MountProject(mainSessionID, p1.ID)

	// --- Experiment 2: Multi-session Concurrent Runtime (NO abort on switch!) ---
	s.chat.running = true
	s.recordSessionActivity(true, "星海并购案赔偿上限定为 500 万港币。")

	// Open an unbound Side Chat while Main Chat is running.
	s.startSideChat("临时脑暴", "")
	sideID := s.sess.activeID
	if sideID == mainSessionID {
		t.Fatalf("expected active session to be new side chat")
	}
	if _, ok := sideFakes[sideID]; !ok {
		t.Fatalf("expected dedicated backend spawned for side chat %s", sideID)
	}
	// Verify Main Chat was NOT aborted (still cached as running=true).
	if mainCache := s.sess.cache[mainSessionID]; mainCache == nil || !mainCache.running {
		t.Fatalf("expected Main Chat to stay running in background without abort, got %+v", mainCache)
	}
	// Verify unbound Side Chat carries strict no-precipitation rule.
	sidePrefix := s.chatScopePrefix()
	if !strings.Contains(sidePrefix, "unbound side chat") {
		t.Fatalf("expected unbound side chat guard in tail context, got:\n%s", sidePrefix)
	}
	s.recordSessionActivity(true, "脑暴草稿：假设赔偿上限压到 200 万港币试探一下。")

	// Now complete Main Chat in the background while user is STILL inside Side Chat!
	s.applySessionEvent(mainSessionID, agent.Event{Kind: agent.TextDelta, Text: "已确认星海并购案赔偿上限 500 万港币。"})
	s.applySessionEvent(mainSessionID, agent.Event{Kind: agent.TurnDone})

	// Side Chat view must stay untouched; Main Chat must be done + marked Unread.
	if s.sess.activeID != sideID {
		t.Fatalf("expected active session to remain %s, got %s", sideID, s.sess.activeID)
	}
	mainRec := s.mainSession()
	if !mainRec.Unread {
		t.Fatalf("expected Main Chat marked Unread after finishing in background")
	}
	if s.sess.cache[mainSessionID].running {
		t.Fatalf("expected Main Chat cached running=false after TurnDone")
	}

	// --- Experiment 3: SQLite FTS5 session_search distinguishes main vs unpromoted side ---
	hits, err := sdb.SearchSessions("赔偿上限", memory.SessionSearchOpts{Limit: 10})
	if err != nil || len(hits) < 2 {
		t.Fatalf("expected >=2 FTS5 hits across main & side, got len=%d err=%v", len(hits), err)
	}
	sawSideAdvisory := false
	for _, h := range hits {
		if h.SessionKind == "side" && strings.Contains(h.Advisory, "UNPROMOTED") {
			sawSideAdvisory = true
		}
	}
	if !sawSideAdvisory {
		t.Fatalf("expected UNPROMOTED advisory on unpromoted side chat hit: %+v", hits)
	}

	// --- Experiment 4 & 5: Scheduled Wiki Dreaming compiles personal + project wiki ---
	sc, err := data.Schedules.Add(apps.NewSchedule{
		Title:           "Nightly Dream",
		Kind:            apps.ScheduleCron,
		Action:          apps.ActionWikiDream,
		CronExpr:        "0 23 * * *",
		MountedProjects: []string{p1.ID},
	})
	if err != nil {
		t.Fatalf("Schedules.Add: %v", err)
	}
	s.runWikiDreamForSchedule(sc)

	gotSC, _ := data.Schedules.Get(sc.ID)
	if gotSC.LastStatus != "ok" {
		t.Fatalf("expected wiki_dream schedule status ok, got %q err=%q", gotSC.LastStatus, gotSC.LastError)
	}
	if pg, err := mem.PersonalWiki().ReadPage("xinghai-cap"); err != nil || !strings.Contains(pg.Body, "HK$5M") {
		t.Fatalf("expected compiled personal wiki page xinghai-cap, got err=%v body=%q", err, pg.Body)
	}
	pw, _ := mem.ProjectWiki(p1.ID)
	if pg, err := pw.ReadPage("xinghai-cap"); err != nil || !strings.Contains(pg.Body, "HK$5M") {
		t.Fatalf("expected compiled project wiki page xinghai-cap, got err=%v body=%q", err, pg.Body)
	}
}
