package modules

import (
	"strings"
	"testing"
)

func TestLegacyManifest(t *testing.T) {
	m, err := ParseManifest([]byte(`{"id":"tea","version":"1.0.0","skill_name":"brew","skill_markdown":"# Brew","backend_url":"http://localhost:8000","project_categories":[{"id":"shop"}],"pages":[{"id":"board","endpoint":"/board"}],"actions":[{"name":"list"},{"name":"ask","llm_prompt":"tea?"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateManifest(m, nil); err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion != 1 || m.Skill.Name != "brew" || m.SkillMarkdown != "# Brew" || m.Backend.URL != "http://localhost:8000" || m.Categories[0].ID != "shop" || m.Actions[0].Handler != "sidecar" || !m.Actions[0].ExposeToAgent || m.Actions[1].Handler != "llm" {
		t.Fatalf("lost legacy fields: %+v", m)
	}
}

func TestManifestV2(t *testing.T) {
	m, err := ParseManifest([]byte(`{
 "schema_version":2,"id":"tea","version":"1.2.0","min_host_version":"0.8.0",
 "skill":{"name":"brew","entry":"skill/SKILL.md"},
 "backend":{"type":"sidecar","protocol":"stdio","executables":{"darwin-arm64":"bin/tea"},"activation":"lazy"},
 "categories":[{"id":"shop","label":"Tea","sort_order":2}],
 "pages":[{"id":"menu","entry":"web/main.html","board":true,"surface":{"enabled":true,"width":200,"height":300}}],
 "project_panels":[{"id":"info","slot":"detail","categories":["shop"],"entry":"web/panel.html","height":100,"scroll_to_container":true}],
 "actions":[{"name":"brew","handler":"storage","input_schema":"schemas/args.json","read_only":true}],
 "permissions":{"llm":{"tiers":["lite"],"max_output_tokens":300,"daily_token_limit":1200},"storage":{"max_mb":2},"project_read":{"scope":"current"},"network":{"hosts":["example.org"]},"lan":true,"native_execution":true}
 }`))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateManifest(m, nil); err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion != 2 || m.Pages[0].Surface.Height != 300 || m.Permissions.LLM.DailyTokenLimit != 1200 || m.Permissions.Storage.MaxMB != 2 || !m.ProjectPanels[0].ScrollToContainer || m.Actions[0].ExposeToAgent || m.Categories[0].SortOrder != 2 || m.Skill.Entry != "skill/SKILL.md" {
		t.Fatalf("lost v2 fields: %+v", m)
	}
	for _, raw := range []string{`null`, `{"schema_version":null,"id":"tea"}`, `{"schema_version":4,"id":"tea"}`, `{"id":"tea","schema_version":0}`, `{"id":"tea","categories":[],"project_categories":[]}`} {
		if _, err := ParseManifest([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestManifestV3UnifiedCollectionsControlsAndWebViewPages(t *testing.T) {
	raw := []byte(`{
  "schema_version": 3,
  "id": "invoice-pilot",
  "name": "票据管家",
  "version": "1.0.0",
  "seed": "moss",
  "icon": "wallet",
  "collections": [
    {
      "name": "invoices",
      "fields": [
        { "name": "title", "type": "text" },
        { "name": "amount", "type": "number" },
        { "name": "approved", "type": "bool" }
      ]
    }
  ],
  "actions": [
    {
      "name": "approve_next",
      "description": "审批通过下一张待处理票据",
      "handler": "sidecar",
      "risk": "write",
      "expose_to_agent": true
    }
  ],
  "controls": [
    {
      "id": "quick-approve-btn",
      "kind": "button",
      "label": "一键批下一张",
      "bind_count_query": "invoices?approved=false",
      "action": "approve_next",
      "detachable": true,
      "compact_size": [220, 72]
    }
  ],
  "pages": [
    {
      "id": "workbench",
      "title": "票据审核台",
      "entry": "web/index.html",
      "board": true,
      "surface": { "enabled": true, "width": 640, "height": 540 }
    }
  ]
}`)
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest v3: %v", err)
	}
	if err := ValidateManifest(m, nil); err != nil {
		t.Fatalf("ValidateManifest v3: %v", err)
	}
	if m.SchemaVersion != 3 || len(m.Collections) != 1 || len(m.Controls) != 1 || len(m.Pages) != 1 {
		t.Fatalf("unexpected v3 manifest counts: %+v", m)
	}
	desc := ToAppDescriptor(m, "", "# 票据管家 Skill", nil)
	if desc.ID != "invoice-pilot" || len(desc.Controls) != 1 || desc.Controls[0].BindCountQuery != "invoices?approved=false" {
		t.Fatalf("ToAppDescriptor mismatch: %+v", desc)
	}
	if len(desc.Surfaces) != 1 || desc.Surfaces[0].Kind != "webview" {
		t.Fatalf("expected webview surface in AppDescriptor, got %+v", desc.Surfaces)
	}

	// Reject control referencing undeclared action.
	bad, err := ParseManifest([]byte(`{"schema_version":3,"id":"invoice-pilot","version":"1.0.0","controls":[{"id":"b1","label":"Go","action":"missing"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateManifest(bad, nil); err == nil {
		t.Fatalf("expected error when control references undeclared action")
	}
}

func TestManifestValidation(t *testing.T) {
	for _, id := range []string{"", "-x", "Tea", "a_b", "a.b", strings.Repeat("a", 64), "builtin"} {
		if err := ValidateManifest(ManifestV2{ID: id, Version: "1"}, map[string]bool{"builtin": true}); err == nil {
			t.Errorf("accepted id %q", id)
		}
	}
	for _, v := range []string{"", " ", "..", "a/b", "../x", `C:\evil`} {
		if err := ValidateManifest(ManifestV2{ID: "tea", Version: v}, nil); err == nil {
			t.Errorf("accepted version %q", v)
		}
	}
	for _, test := range []string{
		`"icon":"file:///a"`, `"pages":[{"id":"x","icon":"/abs"}]`, `"pages":[{"id":"x","entry":"web/../a"}]`,
		`"actions":[{"name":"x","handler":"llm","input_schema":"C:\\abs"}]`, `"actions":[{"name":"x","handler":"llm","output_schema":"../evil"}]`,
		`"skill":{"entry":".."}`, `"project_panels":[{"id":"x","entry":"../a"}]`, `"backend":{"executables":{"win":"..\\evil"}}`,
		`"pages":[{"id":"a"},{"id":"a"}]`, `"actions":[{"name":"a","handler":"llm"},{"name":"a","handler":"native"}]`,
		`"categories":[{"id":"x"},{"id":"tea.x"}]`, `"actions":[{"name":"x","handler":"bad"}]`,
	} {
		m, err := ParseManifest([]byte(`{"schema_version":2,"id":"tea","version":"1",` + test + "}"))
		if err != nil {
			t.Fatal(err)
		}
		if err = ValidateManifest(m, nil); err == nil {
			t.Errorf("accepted %s", test)
		}
	}
	if NamespacedCategoryID("tea", "shop") != "tea.shop" || NamespacedCategoryID("tea", "tea.shop") != "tea.shop" {
		t.Fatal("category prefix")
	}
}

func TestHostVersionSatisfies(t *testing.T) {
	for _, tc := range []struct {
		host, min string
		want      bool
	}{
		{"0.8.12", "0.8.0", true}, {"0.8.2", "0.8.12", false}, {"v1.0.0+build", "1.0.0", true},
		{"1.0.0-rc.2", "1.0.0-rc.10", false}, {"1.0.0-alpha", "1.0.0-1", true}, {"1.0.0-rc", "1.0.0", false},
		{"1.0.0", "1.0.0-rc", true}, {"1.0.0-pre", "1.0.0-pre.1", false}, {"bad", "1.0.0", false},
		{"dev", "", true}, {"1.0.0", "1.0.0-01", false}, {"1.0.0", "1.0.bad", false},
	} {
		if got := HostVersionSatisfies(tc.host, tc.min); got != tc.want {
			t.Errorf("%q >= %q: got %t", tc.host, tc.min, got)
		}
	}
}
