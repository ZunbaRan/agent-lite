package memory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutoWikiEngine_AutoRecall_WatermarkDream_And_ProjectSourceWatch(t *testing.T) {
	tmp := t.TempDir()
	store := Open(tmp)
	sdb, err := OpenSessionDB(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()

	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	eng := NewAutoWikiEngine(store, sdb, AutoWikiConfig{
		MinUncompiledMsgs: 4,
		TailProtectMsgs:   2,
		DreamCooldown:     time.Minute,
	})
	eng.SetClock(func() time.Time { return now })

	// 1. Auto-compile project when source file drops into projects/<id>/sources/.
	meta, err := store.CreateProjectSpace("xinghai-ma", "星海并购", "deal", "")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	_, _ = store.AddProjectSource(meta.ID, "spa_v1.md", []byte("Liability cap HK$3M. CONFLICT: CFO email says HK$5M."))

	compileCalls := 0
	fakeLLM := func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		compileCalls++
		if strings.Contains(sys, "Knowledge-Wiki Analyzer") {
			if strings.Contains(user, "auto-project:") {
				return `{"summary":"Compiled SPA","pages":[{"slug":"xinghai-cap","domain":"Clauses","description":"星海资本赔偿上限条款","facts":["- CONFLICT: spa_v1.md 写明赔偿上限 300 万港币; cfo-email 写明赔偿上限 500 万港币"]}]}`, nil
			}
			return `{"summary":"Dreamed main chat","profile_fact":"Always cite clause numbers","pages":[{"slug":"chen-cfo","domain":"People","description":"星海资本 CFO 陈总仲裁偏好","facts":["- 陈总明确首选香港仲裁条款 (source: main_session_delta.txt, 2026-12-08)"]}]}`, nil
		}
		return `{"merges":[],"conflicts":[],"changes":[]}`, nil
	}

	reports, err := eng.MaybeAutoCompileProjects(context.Background(), fakeLLM)
	if err != nil || len(reports) != 1 || reports[0].IndexEntries != 1 {
		t.Fatalf("expected 1 auto-compiled project report, got len=%d err=%v", len(reports), err)
	}
	// Running again with unchanged sources/ must be a 0-LLM-call no-op!
	callsBefore := compileCalls
	reports2, _ := eng.MaybeAutoCompileProjects(context.Background(), fakeLLM)
	if len(reports2) != 0 || compileCalls != callsBefore {
		t.Fatalf("expected unchanged project to skip compile, got reports=%d callsDelta=%d", len(reports2), compileCalls-callsBefore)
	}

	// 2. Watermark Auto-Dreaming with tail protection (keep latest 2 hot).
	oldTime := now.Add(-15 * time.Minute)
	for i := 0; i < 5; i++ {
		_, _ = sdb.RecordMessage(SessionLogEntry{
			SessionID: "main", SessionKind: "main", Role: "user",
			Content: "星海资本 CFO 陈总确认首选香港仲裁条款，第 " + string(rune('1'+i)) + " 轮确认。", CreatedAt: oldTime.Add(time.Duration(i) * time.Minute),
		})
	}
	// 5 total - 2 tail = 3 settled (< 4 threshold) -> must NOT fire yet.
	ran, _, err := eng.MaybeAutoDream(context.Background(), fakeLLM)
	if err != nil || ran {
		t.Fatalf("expected dream not to run below watermark, got ran=%v err=%v", ran, err)
	}
	// Add 1 more message -> 6 total - 2 tail = 4 settled (>= 4 threshold) -> fires!
	_, _ = sdb.RecordMessage(SessionLogEntry{
		SessionID: "main", SessionKind: "main", Role: "assistant",
		Content: "好的，已记下香港仲裁偏好。", CreatedAt: oldTime.Add(6 * time.Minute),
	})
	ran, rep, err := eng.MaybeAutoDream(context.Background(), fakeLLM)
	if err != nil || !ran || rep.IndexEntries == 0 {
		t.Fatalf("expected auto-dream to compile personal wiki, got ran=%v rep=%+v err=%v", ran, rep, err)
	}

	// Also add an unpromoted side-chat draft from 10m ago to verify advisory tagging in auto_recall.
	_, _ = sdb.RecordMessage(SessionLogEntry{
		SessionID: "side-7", SessionKind: "side", Role: "user", Promoted: false,
		Content: "旁聊试探：星海资本赔偿上限如果压到 200 万会怎样？", CreatedAt: now.Add(-10 * time.Minute),
	})

	// 3. Auto-Recall skips trivial chitchat, and recalls personal wiki + project wiki + past FTS5!
	if got := eng.BuildAutoRecall("好的", []string{meta.ID}); got != "" {
		t.Fatalf("expected empty auto_recall on chitchat, got:\n%s", got)
	}
	recall := eng.BuildAutoRecall("星海资本的赔偿上限和陈总的仲裁偏好是什么？", []string{meta.ID})
	if !strings.Contains(recall, "[auto_recall]") ||
		!strings.Contains(recall, "personal:[[chen-cfo]]") ||
		!strings.Contains(recall, "project:xinghai-ma [[xinghai-cap]]") ||
		!strings.Contains(recall, "[CONFLICT]") ||
		!strings.Contains(recall, "[UNPROMOTED SIDE DRAFT]") {
		t.Fatalf("expected personal wiki, project wiki [CONFLICT], and side draft advisory in auto_recall, got:\n%s", recall)
	}
}
