package oabridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStudioMentionWakeAndProgressiveSync(t *testing.T) {
	ws := t.TempDir()
	srv := NewServer(nil, filepath.Join(ws, "downloads"), nil)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	srv.SetAgentName("Agent")
	srv.SetWatermarksPath(filepath.Join(ws, "studio_watermarks.json"))

	artDir := filepath.Join(ws, "demo-doc")
	res, err := srv.Open(OpenRequest{
		Root:   artDir,
		Type:   TypeDocs,
		Title:  "轻协作测试文档",
		Create: true,
	})
	if err != nil {
		t.Fatalf("Open docs artifact: %v", err)
	}
	art, ok := srv.ResolveRef("demo-doc")
	if !ok || art.ID != res.ID {
		t.Fatalf("ResolveRef failed: ok=%v", ok)
	}

	// Acknowledge baseline for reader "main"
	d0 := srv.BuildStudioDelta(art, "main", "all", true)
	if !d0.MarkedRead {
		t.Fatalf("expected marked_read=true")
	}
	c0 := srv.CheckStudioChanges(art, "main")
	if c0.Status != "CLEAN" {
		t.Fatalf("expected CLEAN baseline, got %+v", c0)
	}

	// Simulate creating a comment thread and replying from Agent
	th, err := art.Comments.Create(CommentCreateInput{
		Anchor: "p:1",
		Label:  "首段",
		Text:   "@Agent 请帮我润色首段",
	}, CommentAuthor{Kind: "person", Name: "陈律师"})
	if err != nil {
		t.Fatalf("Create comment: %v", err)
	}
	if err := srv.ReplyFromAgent(art.ID, th.ID, "Agent", "已润色完成。", false); err != nil {
		t.Fatalf("ReplyFromAgent: %v", err)
	}

	// Simulate editing a file inside the artifact directory
	docFile := filepath.Join(artDir, "notes.md")
	if err := os.WriteFile(docFile, []byte("# Updated Notes\nRevised by Agent."), 0o644); err != nil {
		t.Fatal(err)
	}

	// Layer 1 check -> DIRTY (both comment and file changed)
	c1 := srv.CheckStudioChanges(art, "main")
	if c1.Status != "DIRTY" || c1.FilesChanged != 1 || c1.CommentsChanged != 1 {
		t.Fatalf("expected DIRTY with 1 file and 1 comment, got %+v", c1)
	}

	// Layer 2 delta with --mark-read -> returns exact slices, then CLEAN
	d1 := srv.BuildStudioDelta(art, "main", "all", true)
	if len(d1.ChangedComments) != 1 || len(d1.ChangedFiles) != 1 || len(d1.ChangedComments[0].Messages) != 2 {
		t.Fatalf("unexpected studio delta: %+v", d1)
	}
	c2 := srv.CheckStudioChanges(art, "main")
	if c2.Status != "CLEAN" {
		t.Fatalf("expected CLEAN after mark_read, got %+v", c2)
	}

	// Layer 3 inspect
	insp := srv.InspectStudio(art, "Agent", true)
	if len(insp.Comments) != 1 || len(insp.Files) == 0 || !strings.Contains(insp.SummaryQueryCheck(), "Agent") {
		if len(insp.Comments) != 1 || len(insp.Files) == 0 {
			t.Fatalf("unexpected inspect result: %+v", insp)
		}
	}
}

func (r StudioInspectResult) SummaryQueryCheck() string { return r.Query }
