package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCorruptEnabledRulesFileIsNeverOverwritten(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	if _, err := st.SetOptionalRule("a", "Rule A", "- a", true); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "org", "_enabled.json")
	const bad = `{"a": true, "b": tru`
	if err := os.WriteFile(p, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := st.ToggleOptionalRule("a", false); err == nil {
		t.Fatal("toggling must fail while _enabled.json cannot be parsed")
	}
	if _, err := st.SetOptionalRule("c", "Rule C", "- c", true); err == nil {
		t.Fatal("adding a rule must fail while _enabled.json cannot be parsed")
	}
	if _, err := os.Stat(filepath.Join(root, "org", "rules", "c.md")); !os.IsNotExist(err) {
		t.Fatalf("the refused rule was still written: %v", err)
	}
	if err := st.DeleteOptionalRule("a"); err == nil {
		t.Fatal("deleting a rule must fail while _enabled.json cannot be parsed")
	}
	if _, err := os.Stat(filepath.Join(root, "org", "rules", "a.md")); err != nil {
		t.Fatalf("the refused delete still removed the rule: %v", err)
	}

	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != bad {
		t.Fatalf("_enabled.json was overwritten: %q", got)
	}
	copies, err := filepath.Glob(p + ".corrupt-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(copies) == 0 {
		t.Fatal("no copy of the corrupt file was kept")
	}
	for _, c := range copies {
		b, err := os.ReadFile(c)
		if err != nil || string(b) != bad {
			t.Fatalf("copy %s = %q, %v", c, b, err)
		}
	}

	// Reading still works, with optional rules shown as off.
	snap := st.ListRules()
	if len(snap.Optional) != 1 || snap.Optional[0].Enabled {
		t.Fatalf("optional = %+v", snap.Optional)
	}
}

func TestAppendMandatoryRuleRefusesUnreadableFile(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	if err := st.EnsureRulesInitialized(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "org", "AGENTS.md")
	// Something that exists but cannot be read as a file.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMandatoryRule("never send without asking"); err == nil {
		t.Fatal("appending over an unreadable AGENTS.md must fail")
	}
	fi, err := os.Stat(p)
	if err != nil || !fi.IsDir() {
		t.Fatalf("AGENTS.md was replaced: %v", err)
	}
}

func TestAppendMandatoryRuleKeepsExistingRules(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	p, err := st.AppendMandatoryRule("first added rule")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := "first added rule"; !strings.Contains(string(b), want) || !strings.Contains(string(b), "Global Mandatory Rules") {
		t.Fatalf("AGENTS.md = %q", b)
	}
}
