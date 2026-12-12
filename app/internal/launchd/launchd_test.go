package launchd

import (
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildPlistAndXMLEscaping(t *testing.T) {
	cfg := Config{
		BinaryPath: `/Applications/Agent & Lite <Dev>.app/Contents/MacOS/agentlite`,
		Args:       []string{"--mode=daemon", "--tag=a&b<c>\"d\"'e'"},
		WorkingDir: `/Users/tester/Work & Docs`,
		KeepAlive:  true,
		RunAtLoad:  true,
		LogPath:    `/tmp/agent & lite.log`,
	}

	plist, err := BuildPlist(cfg)
	if err != nil {
		t.Fatalf("BuildPlist: %v", err)
	}

	// Verify it is well-formed XML.
	dec := xml.NewDecoder(strings.NewReader(plist))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("generated plist is not valid XML: %v\n%s", err, plist)
		}
	}

	// Check default label & escaped special characters.
	for _, want := range []string{
		"<string>" + DefaultLabel + "</string>",
		"Agent &amp; Lite &lt;Dev&gt;.app",
		"--tag=a&amp;b&lt;c&gt;&#34;d&#34;&#39;e&#39;",
		"<key>WorkingDirectory</key>",
		"Work &amp; Docs",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<true/>",
		"<key>StandardOutPath</key>",
		"<key>StandardErrorPath</key>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist missing expected fragment %q:\n%s", want, plist)
		}
	}

	// Verify parsed fields round-trip unescaped values.
	gotLabel, gotBin := parsePlistFields([]byte(plist))
	if gotLabel != DefaultLabel {
		t.Errorf("parsed label = %q, want %q", gotLabel, DefaultLabel)
	}
	if gotBin != cfg.BinaryPath {
		t.Errorf("parsed binary = %q, want %q", gotBin, cfg.BinaryPath)
	}
}

func TestBuildPlistValidationAndFalseFlags(t *testing.T) {
	if _, err := BuildPlist(Config{}); err == nil {
		t.Fatalf("expected error when BinaryPath is empty")
	}
	if _, err := BuildPlist(Config{Label: "../evil", BinaryPath: "/bin/true"}); err == nil {
		t.Fatalf("expected error for invalid label with path traversal")
	}
	if _, err := BuildPlist(Config{Label: "a/b", BinaryPath: "/bin/true"}); err == nil {
		t.Fatalf("expected error for invalid label with slash")
	}

	plist, err := BuildPlist(Config{
		Label:      "com.example.custom",
		BinaryPath: "/usr/local/bin/agentlite",
		KeepAlive:  false,
		RunAtLoad:  false,
	})
	if err != nil {
		t.Fatalf("BuildPlist valid minimal: %v", err)
	}
	if !strings.Contains(plist, "<key>RunAtLoad</key>\n\t<false/>") {
		t.Errorf("expected RunAtLoad false:\n%s", plist)
	}
	if !strings.Contains(plist, "<key>KeepAlive</key>\n\t<false/>") {
		t.Errorf("expected KeepAlive false:\n%s", plist)
	}
	if strings.Contains(plist, "WorkingDirectory") || strings.Contains(plist, "StandardOutPath") {
		t.Errorf("optional keys should be omitted when empty:\n%s", plist)
	}
}

func TestInstallStatusAndUninstall(t *testing.T) {
	dir := t.TempDir()
	label := "com.agentlite.testagent"

	// Before install -> not installed.
	stBefore := Status(dir, label, false)
	if stBefore.Installed || stBefore.Loaded {
		t.Fatalf("expected uninstalled before Install, got %+v", stBefore)
	}
	if stBefore.Label != label || stBefore.PlistPath != filepath.Join(dir, label+".plist") {
		t.Fatalf("unexpected pre-install status: %+v", stBefore)
	}

	// Install atomically without touching host launchd.
	cfg := Config{
		Label:      label,
		BinaryPath: "/opt/agentlite/bin/agentlite",
		Args:       []string{"--daemon"},
		WorkingDir: "/opt/agentlite",
		KeepAlive:  true,
		RunAtLoad:  true,
		LogPath:    filepath.Join(dir, "agent.log"),
	}
	plistPath, err := Install(dir, cfg, false)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if plistPath != filepath.Join(dir, label+".plist") {
		t.Fatalf("plistPath = %q, want %q", plistPath, filepath.Join(dir, label+".plist"))
	}

	// Verify no leftover temp files in dir.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != label+".plist" {
		t.Fatalf("expected only %s.plist in temp dir, got %d entries", label, len(entries))
	}

	// Status reports Installed and extracts BinaryPath.
	stAfter := Status(dir, label, false)
	if !stAfter.Installed || stAfter.Loaded {
		t.Fatalf("unexpected post-install status: %+v", stAfter)
	}
	if stAfter.BinaryPath != cfg.BinaryPath || stAfter.Label != label || stAfter.PlistPath != plistPath {
		t.Fatalf("status fields mismatch: %+v", stAfter)
	}

	// Re-installing with updated BinaryPath atomically replaces the plist.
	cfg.BinaryPath = "/opt/agentlite/bin/agentlite-v2"
	if _, err := Install(dir, cfg, false); err != nil {
		t.Fatalf("re-Install: %v", err)
	}
	stUpdated := Status(dir, label, false)
	if stUpdated.BinaryPath != cfg.BinaryPath {
		t.Fatalf("expected updated BinaryPath %q, got %q", cfg.BinaryPath, stUpdated.BinaryPath)
	}

	// Uninstall removes plist.
	if err := Uninstall(dir, label, false); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	stRemoved := Status(dir, label, false)
	if stRemoved.Installed || stRemoved.BinaryPath != "" {
		t.Fatalf("expected uninstalled after Uninstall, got %+v", stRemoved)
	}

	// Uninstall is idempotent.
	if err := Uninstall(dir, label, false); err != nil {
		t.Fatalf("second Uninstall should be idempotent, got: %v", err)
	}
}
