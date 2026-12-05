package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryStoreLifecycleAndSearch(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	fixed := time.Date(2026, 12, 5, 14, 30, 0, 0, time.FixedZone("CST", 8*3600))
	st.SetClock(func() time.Time { return fixed })

	// Skeleton files & directories exist.
	for _, rel := range []string{"USER.md", "MEMORY.md", "memory/daily", "memory/projects", "projects", "inbox", "artifacts"} {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("missing initialized path %s: %v", rel, err)
		}
	}

	// Secret guardrail rejects API keys.
	if _, err := st.Append("core", "", "my key is sk-1234567890abcdef123456"); err == nil {
		t.Fatal("expected secret guardrail to reject API key")
	}

	// Create a project and verify it auto-indexes in MEMORY.md.
	entry, err := st.CreateProject("Agent Lite v0.2", "实现主聊+旁聊与透明记忆层")
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if entry.Name != "agent-lite-v0-2" {
		t.Fatalf("unexpected slug %q", entry.Name)
	}
	coreText, _, err := st.Read("core", "")
	if err != nil || !strings.Contains(coreText, "memory/projects/agent-lite-v0-2.md") {
		t.Fatalf("expected project indexed in MEMORY.md, got: %q (err=%v)", coreText, err)
	}

	// Append daily log & compaction flush.
	if _, err := st.Append("daily", "today", "决定接入 DeepSeek Search REST API"); err != nil {
		t.Fatalf("Append daily: %v", err)
	}
	if err := st.FlushCompactionSummary("主聊", "完成了联网检索并讨论了单工作区记忆架构"); err != nil {
		t.Fatalf("FlushCompactionSummary: %v", err)
	}

	// Search works in Chinese & English.
	hits := st.Search("DeepSeek 联网检索", 5)
	if len(hits) == 0 {
		t.Fatal("expected search hits for Chinese+English query")
	}
	if hits[0].Scope != "daily" {
		t.Errorf("expected top hit from daily log, got %+v", hits[0])
	}

	// PromptSnapshot includes core, project index, and today's log.
	snap := st.PromptSnapshot(2400)
	for _, want := range []string{"MEMORY.md", "agent-lite-v0-2", "2026-12-05", "DeepSeek"} {
		if !strings.Contains(snap, want) {
			t.Errorf("PromptSnapshot missing %q:\n%s", want, snap)
		}
	}

	// Archive project moves it out of active projects.
	if err := st.ArchiveProject("agent-lite-v0-2"); err != nil {
		t.Fatalf("ArchiveProject: %v", err)
	}
	sum := st.List()
	if len(sum.Projects) != 0 || len(sum.Archives) != 1 {
		t.Errorf("expected 0 active projects and 1 archive, got projects=%d archives=%d", len(sum.Projects), len(sum.Archives))
	}
}
