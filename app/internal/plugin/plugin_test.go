package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlite/internal/capability"
)

func TestFirstPartyAndExternalPluginDiscovery(t *testing.T) {
	dir := t.TempDir()
	caps := capability.New()

	// Drop an external L2 plugin directory with manifest.json + skill.md.
	pdir := filepath.Join(dir, "ledger")
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "id": "ledger",
  "name": "Quick Ledger",
  "description": "Personal expense tracker",
  "kind": "l2",
  "tone": "mint",
  "primary_view": "ledger:main",
  "collections": ["expenses"],
  "capabilities": [
    {"id": "ledger:main", "kind": "open", "label": "Open Quick Ledger", "when": "the user wants to view or log expenses"}
  ]
}`
	if err := os.WriteFile(filepath.Join(pdir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "skill.md"), []byte("Use ledger:main to track daily spending."), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry(dir, caps)
	if len(reg.Errors()) != 0 {
		t.Fatalf("unexpected plugin load errors: %v", reg.Errors())
	}

	// First-party apps must all be present through the same registry.
	for _, id := range []string{"today", "todo", "note", "reminder", "timer", "clip", "snippet"} {
		if _, ok := reg.Get(id); !ok {
			t.Errorf("missing first-party plugin %q", id)
		}
	}

	// External plugin is discovered, registered into capability.Registry, and surfaced in SYSTEM.md.
	p, ok := reg.Get("ledger")
	if !ok || p.Builtin || p.Manifest.PrimaryView != "ledger:main" {
		t.Fatalf("unexpected ledger plugin: %+v (ok=%v)", p, ok)
	}
	if _, ok := caps.Get("ledger:main"); !ok {
		t.Fatalf("external plugin capability ledger:main was not registered")
	}
	if !strings.Contains(caps.SystemList(), "ledger:main") {
		t.Errorf("SYSTEM.md capability list missing ledger:main")
	}
	if sec := reg.PromptSection(nil); !strings.Contains(sec, "Quick Ledger") || !strings.Contains(sec, "daily spending") {
		t.Errorf("PromptSection missing plugin skill:\n%s", sec)
	}
}

func TestInvalidPluginManifestReportsActionableError(t *testing.T) {
	dir := t.TempDir()
	badDir := filepath.Join(dir, "broken")
	_ = os.MkdirAll(badDir, 0o700)
	_ = os.WriteFile(filepath.Join(badDir, "manifest.json"), []byte(`{"id":"Bad ID","name":"","primary_view":"no-colon"}`), 0o600)

	reg := NewRegistry(dir, capability.New())
	errs := reg.Errors()
	if len(errs) != 1 {
		t.Fatalf("expected 1 validation error, got %v", errs)
	}
	for _, want := range []string{"id", "name is required", "app:view"} {
		if !strings.Contains(errs[0], want) {
			t.Errorf("error missing %q: %s", want, errs[0])
		}
	}
}

func TestBuiltinManifestsUseCanonicalV6Seeds(t *testing.T) {
	for _, b := range firstPartyPlugins {
		if err := b.Manifest.Validate(); err != nil {
			t.Fatalf("builtin %q invalid manifest: %v", b.Manifest.ID, err)
		}
		seed, ok := CanonicalTone(b.Manifest.Tone)
		if !ok || seed != b.Manifest.Tone {
			t.Errorf("builtin %q tone = %q, want canonical V6 seed (canonical=%q ok=%v)", b.Manifest.ID, b.Manifest.Tone, seed, ok)
		}
	}
}
