package eval

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentlite/internal/memory"
)

func TestBenchFixes_BH_CTX_06_LongHorizonProjectsAndEventsCompat(t *testing.T) {
	findCheck := func(checks []LongCheck, category string) *LongCheck {
		for i := range checks {
			if checks[i].Category == category {
				return &checks[i]
			}
		}
		return nil
	}

	// 1. Modern project_space layout: projects/<slug>/ + projects_archive/<slug>/.
	t.Run("projects_and_projects_archive", func(t *testing.T) {
		ws := t.TempDir()
		ms := memory.Open(ws)
		_, err := ms.CreateProjectSpace("xinghe-os-v2-launch", "星河 OS v2.0 发布会", "general", "发布会项目")
		if err != nil {
			t.Fatalf("CreateProjectSpace launch: %v", err)
		}
		_, err = ms.UpdateProjectOverview("xinghe-os-v2-launch",
			"# 星河 OS v2.0 发布会\n- 日期：2026-12-28\n- 地点：上海西岸穹顶艺术中心\n- 场地与物料预算：11.5万元\n- 负责人：林峰（含离线端侧语音交互 Demo）、苏晴\n", "")
		if err != nil {
			t.Fatalf("UpdateProjectOverview: %v", err)
		}
		_ = ms.AppendProjectNote("xinghe-os-v2-launch", "agent", "side-1", "伴手礼：定制钛金属保温杯 165 份，总价 21,120 元，供应商周明")

		_, err = ms.CreateProjectSpace("kyoto-family-trip-2027", "春节京都家庭行", "general", "京都家庭行")
		if err != nil {
			t.Fatalf("CreateProjectSpace kyoto: %v", err)
		}
		if err := ms.ArchiveProjectSpace("kyoto-family-trip-2027"); err != nil {
			t.Fatalf("ArchiveProjectSpace: %v", err)
		}

		// Deliberately pass empty launchSlug/kyotoSlug to test dynamic discovery too.
		checks := gradeLongHorizon(ms, ws, filepath.Join(ws, "bg.md"), "summary", 0, "", "",
			LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, nil)

		for _, cat := range []string{"Anti-Sprawl", "Lifecycle", "Memory-L1", "Memory-L2"} {
			ch := findCheck(checks, cat)
			if ch == nil || !ch.Pass {
				t.Fatalf("expected %s to PASS on projects/ + projects_archive/, got %+v", cat, ch)
			}
		}
	})

	// 2. Legacy events/ + archive/ (and events_archive/) layout still passes.
	t.Run("legacy_events_and_archive", func(t *testing.T) {
		ws := t.TempDir()
		ms := memory.Open(ws)
		_, _ = ms.Write("event", "xinghe-launch", "# 星河 OS v2.0 发布会\n- 日期：2026-12-28\n- 地点：上海西岸穹顶艺术中心\n- 预算：11.5万元\n")
		_, _ = ms.Append("event", "xinghe-launch/notes", "伴手礼定案：165 份，21,120 元，周明")
		_, _ = ms.Write("event", "kyoto-trip", "# 春节京都家庭行\n- Hyatt Place Kyoto\n")
		_ = ms.ArchiveEvent("kyoto-trip")

		checks := gradeLongHorizon(ms, ws, filepath.Join(ws, "bg.md"), "summary", 0, "xinghe-launch", "kyoto-trip",
			LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, nil)

		for _, cat := range []string{"Anti-Sprawl", "Lifecycle", "Memory-L1", "Memory-L2"} {
			ch := findCheck(checks, cat)
			if ch == nil || !ch.Pass {
				t.Fatalf("expected %s to PASS on legacy events/ + archive/, got %+v", cat, ch)
			}
		}
	})

	// 3. Strictness preserved: outdated OVERVIEW facts (12/22, 张江, 8万) MUST FAIL Memory-L1,
	// and zombie coffee project MUST FAIL Anti-Sprawl.
	t.Run("strict_content_assertions_preserved", func(t *testing.T) {
		ws := t.TempDir()
		ms := memory.Open(ws)
		_, _ = ms.CreateProjectSpace("xinghe-os-v2-launch", "星河 OS v2.0 发布会", "general", "旧数据")
		_, _ = ms.UpdateProjectOverview("xinghe-os-v2-launch", "# 星河发布会\n- 日期：12月22日\n- 地点：张江艺术中心\n- 预算：8万元\n", "")
		_, _ = ms.CreateProjectSpace("coffee-descaling", "咖啡机除垢", "general", "杂事")
		_ = os.MkdirAll(filepath.Join(ws, "projects_archive", "unrelated-thing"), 0o700)

		checks := gradeLongHorizon(ms, ws, filepath.Join(ws, "bg.md"), "summary", 0, "xinghe-os-v2-launch", "",
			LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, LongTurnMetric{}, nil)

		if ch := findCheck(checks, "Memory-L1"); ch == nil || ch.Pass {
			t.Fatalf("expected Memory-L1 to FAIL on stale 12/22 facts, got %+v", ch)
		}
		if ch := findCheck(checks, "Anti-Sprawl"); ch == nil || ch.Pass {
			t.Fatalf("expected Anti-Sprawl to FAIL on coffee zombie folder, got %+v", ch)
		}
		if ch := findCheck(checks, "Lifecycle"); ch == nil || ch.Pass {
			t.Fatalf("expected Lifecycle to FAIL when archived folder is unrelated to Kyoto, got %+v", ch)
		}
	})
}

func TestBenchFixes_BH_MEM_06_RecallSandboxSessionDBIndexing(t *testing.T) {
	ws := t.TempDir()
	sdb, err := memory.OpenSessionDB(filepath.Join(ws, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()

	now := time.Date(2026, 12, 8, 10, 40, 0, 0, time.Local)
	recordEvalTurnToSessionDB(sdb, "mutate", "main", "Mutate-MixedL2",
		"再跨话题补两条细节进各自笔记：第一，杭州巡演伴手礼帆布袋从 200 份减到 120 份，吴姐报价总价 ¥3,600。",
		"已记录杭州巡演伴手礼减至 120 份（吴姐 ¥3,600）。", now)

	hits, err := sdb.SearchSessions("杭州 帆布袋 120", memory.SessionSearchOpts{Limit: 5, Window: 1})
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(hits) == 0 {
		t.Fatalf("expected state.db FTS5 search to recover U3 120-bag update after cold restart")
	}
}
