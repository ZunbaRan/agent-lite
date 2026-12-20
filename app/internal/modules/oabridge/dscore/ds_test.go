package dscore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readAllProjectFilesForTest(t *testing.T, root string) (map[string]string, []string) {
	t.Helper()
	projDir := filepath.Join(root, "project")
	files := map[string]string{}
	var allPaths []string
	err := filepath.WalkDir(projDir, func(full string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(projDir, full)
		if rerr != nil {
			return rerr
		}
		slash := filepath.ToSlash(rel)
		raw, rerr := os.ReadFile(full)
		if rerr != nil {
			return rerr
		}
		files[slash] = string(raw)
		allPaths = append(allPaths, "project/"+slash)
		return nil
	})
	if err != nil {
		t.Fatalf("walk project dir: %v", err)
	}
	return files, allPaths
}

func countErrors(findings []Finding) int {
	n := 0
	for _, f := range findings {
		if f.Level == "error" {
			n++
		}
	}
	return n
}

func TestScaffoldAndCheck(t *testing.T) {
	dir := t.TempDir()
	if err := Scaffold(dir, "星云品牌设计系统"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	if !IsDesignSystemFolder(dir) {
		t.Fatalf("expected IsDesignSystemFolder == true")
	}
	if got := ReadTitle(dir); got != "星云品牌设计系统" {
		t.Fatalf("ReadTitle = %q, want %q", got, "星云品牌设计系统")
	}

	for _, rel := range []string{
		"project/design-system.json",
		"project/tokens.json",
		"project/README.md",
		"project/tokens.css",
		"project/manifest.json",
		"project/api/Button.md",
	} {
		st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || st.Size() == 0 {
			t.Fatalf("expected non-empty %s, err=%v", rel, err)
		}
	}

	files, allPaths := readAllProjectFilesForTest(t, dir)
	findings := Check(files, nil, allPaths)
	if errs := countErrors(findings); errs != 0 {
		t.Fatalf("expected 0 check errors on scaffolded DS, got %+v", findings)
	}

	// Test missing /_blob/<id> detection in both assetGroups and component HTML
	blobID := "aabbccddeeff00112233445566778899"
	files["components/Logo.html"] = `<img src="/_blob/` + blobID + `" alt="logo">`
	findingsMissing := Check(files, nil, allPaths)
	if countErrors(findingsMissing) == 0 {
		t.Fatalf("expected error for missing /_blob/ reference, got %+v", findingsMissing)
	}
	findingsOK := Check(files, []string{blobID}, allPaths)
	if countErrors(findingsOK) != 0 {
		t.Fatalf("expected 0 errors once blobID is provided, got %+v", findingsOK)
	}

	// Test malformed JSON detection
	files["tokens.json"] = "{ invalid json"
	if countErrors(Check(files, []string{blobID}, allPaths)) == 0 {
		t.Fatalf("expected error on invalid tokens.json")
	}
}

func TestCompileDesignSystemStructuredAndDTCG(t *testing.T) {
	// 1. Structured tokens.json matching oabridge_test.go & SKILL.md
	atelierTokens := `{
  "name": "Atelier",
  "version": 1,
  "color": {
    "themes": [{"id": "light", "name": "Light"}, {"id": "dark", "name": "Dark"}],
    "tokens": [
      {"name": "surface", "value": {"light": "#f8f6f1", "dark": "#181715"}, "usage": "Canvas surface."},
      {"name": "ink", "value": {"light": "#1e1c19", "dark": "#f2efe9"}, "usage": "Primary text."}
    ]
  },
  "spacing": {"tokens": [{"name": "space-4", "value": "16px", "usage": "Card padding."}]}
}`
	out, err := CompileDesignSystem(map[string]string{
		"tokens.json": atelierTokens,
		"README.md":   "# Atelier Brand System\n\nWarm editorial craft.\n",
	}, "atelier")
	if err != nil {
		t.Fatalf("CompileDesignSystem(structured): %v", err)
	}
	cssPtr := out["tokens.css"]
	if cssPtr == nil {
		t.Fatalf("missing tokens.css output")
	}
	css := *cssPtr
	for _, want := range []string{
		"--surface: #f8f6f1;",
		"--atelier-surface: #f8f6f1;",
		"--ink: #1e1c19;",
		"--space-4: 16px;",
		`[data-theme="dark"]`,
		"--surface: #181715;",
		"--atelier-surface: #181715;",
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("tokens.css missing %q:\n%s", want, css)
		}
	}
	if out["README.md"] == nil || !strings.Contains(*out["README.md"], "BEGIN GENERATED TOKENS") {
		t.Fatalf("expected updated README.md token block")
	}

	// 2. Nested W3C DTCG tokens with $value, $extensions.mode.dark, alias references & components/*
	dtcgTokens := `{
  "name": "Nebula",
  "color": {
    "$type": "color",
    "brand": {
      "primary": {
        "$value": "#2952B3",
        "$extensions": { "mode": { "dark": "#8EB0F5" } },
        "$description": "Brand primary"
      },
      "cta": {
        "$value": "{color.brand.primary}"
      }
    }
  },
  "radius": {
    "card": { "value": "14px" }
  }
}`
	out2, err := CompileDesignSystem(map[string]string{
		"tokens.json":                  dtcgTokens,
		"components/Card/preview.html": `<div style="background:var(--color-brand-primary);border-radius:var(--radius-card)">Card</div>`,
		"components/Card/README.md":    "# Card\n\n通用信息承载卡片。",
		"api/StaleWidget.md":           "# Old",
	}, "nebula")
	if err != nil {
		t.Fatalf("CompileDesignSystem(DTCG): %v", err)
	}
	css2 := *out2["tokens.css"]
	for _, want := range []string{
		"--color-brand-primary: #2952B3;",
		"--nebula-color-brand-primary: #2952B3;",
		"--color-brand-cta: var(--color-brand-primary);",
		"--radius-card: 14px;",
		"--nebula-color-brand-primary: #8EB0F5;",
	} {
		if !strings.Contains(css2, want) {
			t.Fatalf("DTCG tokens.css missing %q:\n%s", want, css2)
		}
	}
	if out2["api/Card.md"] == nil || !strings.Contains(*out2["api/Card.md"], "--color-brand-primary") {
		t.Fatalf("expected generated api/Card.md referencing CSS variables, got %v", out2["api/Card.md"])
	}
	if ptr, exists := out2["api/StaleWidget.md"]; !exists || ptr != nil {
		t.Fatalf("expected stale api/StaleWidget.md to be marked nil for deletion")
	}

	var manifest map[string]any
	if err := json.Unmarshal([]byte(*out2["manifest.json"]), &manifest); err != nil {
		t.Fatalf("manifest.json invalid JSON: %v", err)
	}
	if manifest["namespace"] != "nebula" {
		t.Fatalf("manifest namespace = %v, want nebula", manifest["namespace"])
	}
}

func TestEditorHTML(t *testing.T) {
	html := EditorHTML()
	if len(html) < 20000 {
		t.Fatalf("expected rich self-owned ds_ui/index.html, got %d bytes", len(html))
	}
	for _, want := range []string{
		"色彩与对比度",
		"字体与排版",
		"间距与圆角",
		"品牌素材 (_blobs)",
		"组件多态沙盒",
		"CSS 变量预览",
		"WCAG",
		"_api/ds/generate",
		"_api/events",
		"_api/comments",
		"局域网共享",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("ds_ui/index.html missing %q", want)
		}
	}
	if strings.Contains(html, "https://cdn.") || strings.Contains(html, "unpkg.com") || strings.Contains(html, "jsdelivr.net") {
		t.Fatalf("ds_ui/index.html must have zero external CDN dependencies")
	}
}
