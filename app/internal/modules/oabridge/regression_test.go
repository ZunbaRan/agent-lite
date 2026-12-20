package oabridge

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestAgentDBWriteAutoSyncsBoardMetaOrder(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(nil, filepath.Join(tmp, "downloads"), nil)
	defer srv.Close()

	wbRoot := filepath.Join(tmp, "arch-wb")
	if _, err := srv.Open(OpenRequest{
		Root:   wbRoot,
		Type:   TypeWhiteboard,
		Title:  "分布式容灾架构",
		Create: true,
	}); err != nil {
		t.Fatalf("Open(whiteboard): %v", err)
	}

	// Exact Track 2 T15 payload: write new elements without explicitly touching board/meta.
	if _, err := srv.AgentDBWrite(wbRoot, []DbWriteOp{
		{
			Op:   "set",
			Path: "elements/n4",
			Data: map[string]any{
				"type":  "shape",
				"kind":  "rounded",
				"x":     520,
				"y":     280,
				"w":     210,
				"h":     88,
				"text":  "异地灾备节点",
				"color": "peach",
			},
		},
		{
			Op:   "set",
			Path: "elements/a3",
			Data: map[string]any{
				"type":  "arrow",
				"from":  "n2",
				"to":    "n4",
				"dash":  true,
				"label": "故障切换",
			},
		},
	}); err != nil {
		t.Fatalf("AgentDBWrite(add n4, a3): %v", err)
	}

	readOrder := func() []string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(wbRoot, "db", "board", "meta.json"))
		if err != nil {
			t.Fatalf("read db/board/meta.json: %v", err)
		}
		var doc struct {
			Order []string `json:"order"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal meta.json: %v", err)
		}
		return doc.Order
	}

	wantAfterAdd := []string{"n1", "n2", "n3", "a1", "a2", "n4", "a3"}
	if got := readOrder(); !reflect.DeepEqual(got, wantAfterAdd) {
		t.Fatalf("board/meta.order after adding elements = %v, want %v", got, wantAfterAdd)
	}

	// Deleting elements/a3 and elements/n4 without board/meta must remove them from order cleanly.
	if _, err := srv.AgentDBWrite(wbRoot, []DbWriteOp{
		{Op: "delete", Path: "elements/a3"},
		{Op: "delete", Path: "elements/n4"},
	}); err != nil {
		t.Fatalf("AgentDBWrite(delete a3, n4): %v", err)
	}
	wantAfterDel := []string{"n1", "n2", "n3", "a1", "a2"}
	if got := readOrder(); !reflect.DeepEqual(got, wantAfterDel) {
		t.Fatalf("board/meta.order after deleting elements = %v, want %v", got, wantAfterDel)
	}

	if chk, err := srv.Check(wbRoot); err != nil || chk.Problems != 0 {
		t.Fatalf("expected 0 check problems, got err=%v chk=%+v", err, chk)
	}
}

var scriptExtractRe = regexp.MustCompile(`(?is)<script\b[^>]*>(.*?)</script>`)

func TestAllSevenStudioEditorsJSSyntaxAndInteractiveRegressionGuards(t *testing.T) {
	sheetsHTML, ok := EditorHTMLForType(TypeSheets)
	if !ok {
		t.Fatal("missing sheets editor HTML")
	}
	for _, must := range []string{
		"e.target?.matches?.('input, textarea')",
		"if (e.key === 'Enter') { e.preventDefault(); e.stopPropagation();",
		"if (e.key === 'Tab') { e.preventDefault(); e.stopPropagation();",
		"if (state.editing) return;if (moveDR || moveDC)",
		"if (!state.editing) $('grid-stage').focus();",
	} {
		if !strings.Contains(sheetsHTML, must) {
			t.Fatalf("sheets_ui missing BUG-T3-1 regression guard %q", must)
		}
	}

	wbHTML, ok := EditorHTMLForType(TypeWhiteboard)
	if !ok {
		t.Fatal("missing whiteboard editor HTML")
	}
	for _, must := range []string{
		"if (act.kind === 'move' && !act.moved) {\nrenderGuidesAndOverlays();\nrenderSelectionOverlay();\nsyncInspectorUI();\nreturn;\n}",
		"act.moved = true;\nsafeCapture($('wb-svg'), act.pointerId);",
	} {
		if !strings.Contains(wbHTML, must) {
			t.Fatalf("wb_ui missing BUG-T3-2 regression guard %q", must)
		}
	}

	nodeBin, err := exec.LookPath("node")
	if err != nil {
		return
	}
	tmp := t.TempDir()
	for _, typ := range []string{TypeDocs, TypeSheets, TypeWhiteboard, TypeDesign, TypeSlides, TypeDesignSystem, TypeVerify} {
		html, ok := EditorHTMLForType(typ)
		if !ok {
			t.Fatalf("missing HTML for %s", typ)
		}
		matches := scriptExtractRe.FindAllStringSubmatch(html, -1)
		if len(matches) == 0 {
			t.Fatalf("%s editor HTML has no inline <script>", typ)
		}
		for i, m := range matches {
			jsFile := filepath.Join(tmp, typ+"_"+string(rune('0'+i))+".js")
			if err := os.WriteFile(jsFile, []byte(m[1]), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(nodeBin, "--check", jsFile).CombinedOutput(); err != nil {
				t.Fatalf("%s inline script #%d failed node --check: %v\n%s", typ, i, err, string(out))
			}
		}
	}
}
