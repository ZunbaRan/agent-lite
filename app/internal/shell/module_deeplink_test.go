package shell

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"agentlite/internal/modules"
	"agentlite/internal/theme"
)

func TestModuleDeepLinkSecurityOpenFileAndSDKScaffold(t *testing.T) {
	// 1. Validate ParseModuleDeepLink security rules.
	req, err := ParseModuleDeepLink("agentlite://module/install?id=field-notes&version=1.0.0")
	if err != nil || req.Action != "install_review" || req.ModuleID != "field-notes" {
		t.Fatalf("valid install deep link failed: req=%+v err=%v", req, err)
	}
	browseReq, err := ParseModuleDeepLink("agentlite://modules/marketplace?q=notes")
	if err != nil || browseReq.Action != "browse" || browseReq.Query != "notes" {
		t.Fatalf("valid browse deep link failed: req=%+v err=%v", browseReq, err)
	}

	malicious := []string{
		"https://evil.example/module/install?id=field-notes",
		"agentlite://module/install?id=field-notes&url=https://evil.example/pwn.almod",
		"agentlite://module/install?id=field-notes&download_url=https://evil.example/pwn.almod",
		"agentlite://module/install?id=field-notes&registry_url=https://evil.example/index.json",
		"agentlite://module/install?id=field-notes&file=/etc/passwd",
		"agentlite://module/install?id=../escape",
		"agentlite://module/install",
	}
	for _, bad := range malicious {
		if got, berr := ParseModuleDeepLink(bad); berr == nil {
			t.Fatalf("expected ParseModuleDeepLink(%q) to fail, got %+v", bad, got)
		}
	}

	// 2. Verify HandleOpenURL opens review screen against marketplace source and NEVER silent-installs.
	defer theme.SetSkin(theme.SkinPaper)
	dir := t.TempDir()
	_, pkg := hubPackage(t, "1.0.0")
	hubWrite(t, filepath.Join(dir, "notes.almod"), pkg)
	idxData, _ := json.Marshal(modules.RegistryIndex{
		SchemaVersion: 1,
		Modules: []modules.MarketplaceModule{{
			ID: "field-notes", Name: "田野笔记", Author: "Team Green", Description: "记录实地观察",
			Releases: []modules.ReleaseSpec{{Version: "1.0.0", DownloadURL: "notes.almod", SHA256: fmt.Sprintf("%x", sha256.Sum256(pkg))}},
		}},
	})
	hubWrite(t, filepath.Join(dir, "registry.json"), idxData)
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(srv.Close)

	t.Setenv("AGENT_LITE_MARKETPLACE_URL", srv.URL+"/registry.json")
	e, ct := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { moduleHubs.Delete(e.s) })
	e.s.SetMarketplaceHTTPClient(srv.Client())

	if err := e.s.HandleOpenURL("agentlite://module/install?id=field-notes"); err != nil {
		t.Fatalf("HandleOpenURL: %v", err)
	}
	h := hubTest{t, ct, e.s}
	h.waitFor("安装前权限确认")
	h.expect("安装前权限确认", "确认安装", "field-notes", "田野笔记")
	if _, installed := e.s.moduleRegistry().Lookup("field-notes"); installed {
		t.Fatalf("HandleOpenURL must NEVER silent-install before explicit user confirmation")
	}

	// 3. Verify ScaffoldModuleTemplate generates a valid HostBroker module & HandleOpenFile previews without silent-install.
	sdkBase := t.TempDir()
	scaffoldDir, err := e.s.ScaffoldModuleTemplate(sdkBase, "corp-ledger", "内网台账助手")
	if err != nil {
		t.Fatalf("ScaffoldModuleTemplate: %v", err)
	}
	manifest, err := localModuleManifest(scaffoldDir)
	if err != nil {
		t.Fatalf("localModuleManifest(scaffoldDir): %v", err)
	}
	if err := modules.ValidateManifest(manifest, nil); err != nil {
		t.Fatalf("ValidateManifest(scaffold): %v", err)
	}
	if _, err := os.Stat(filepath.Join(scaffoldDir, "pack-almod.sh")); err != nil {
		t.Fatalf("missing pack-almod.sh: %v", err)
	}

	// Also test HandleOpenFile on a .almod archive.
	_, pkgBytes := hubPackage(t, "1.0.0")
	almodPath := filepath.Join(t.TempDir(), "field-notes.almod")
	if err := os.WriteFile(almodPath, pkgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.s.HandleOpenFile(almodPath); err != nil {
		t.Fatalf("HandleOpenFile: %v", err)
	}
	h.expect("field-notes")
}
