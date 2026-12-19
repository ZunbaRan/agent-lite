package shell

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"agentlite/internal/modules"
	"agentlite/internal/theme"
)

func TestModuleDeepLinkSecurityOpenFileAndSDKScaffold(t *testing.T) {
	// 1. Validate ParseModuleDeepLink security rules.
	req, err := ParseModuleDeepLink("agentlite://module/install?id=smart-translator&version=1.0.0")
	if err != nil || req.Action != "install_review" || req.ModuleID != "smart-translator" {
		t.Fatalf("valid install deep link failed: req=%+v err=%v", req, err)
	}
	browseReq, err := ParseModuleDeepLink("agentlite://modules/marketplace?q=translator")
	if err != nil || browseReq.Action != "browse" || browseReq.Query != "translator" {
		t.Fatalf("valid browse deep link failed: req=%+v err=%v", browseReq, err)
	}

	malicious := []string{
		"https://evil.example/module/install?id=smart-translator",
		"agentlite://module/install?id=smart-translator&url=https://evil.example/pwn.almod",
		"agentlite://module/install?id=smart-translator&download_url=https://evil.example/pwn.almod",
		"agentlite://module/install?id=smart-translator&registry_url=https://evil.example/index.json",
		"agentlite://module/install?id=smart-translator&file=/etc/passwd",
		"agentlite://module/install?id=../escape",
		"agentlite://module/install",
	}
	for _, bad := range malicious {
		if got, berr := ParseModuleDeepLink(bad); berr == nil {
			t.Fatalf("expected ParseModuleDeepLink(%q) to fail, got %+v", bad, got)
		}
	}

	// 2. Verify HandleOpenURL opens review screen on intranet (via embedded catalog fallback) and NEVER silent-installs.
	t.Setenv("AGENT_LITE_MARKETPLACE_URL", "")
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { moduleHubs.Delete(e.s) })

	// Force offline intranet transport so embedded catalog is exercised end-to-end.
	e.s.SetMarketplaceHTTPClient(&http.Client{
		Transport: offlineRoundTripper(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	})

	if err := e.s.HandleOpenURL("agentlite://module/install?id=smart-translator"); err != nil {
		t.Fatalf("HandleOpenURL: %v", err)
	}
	h := hubTest{t, ct, e.s}
	h.waitFor("安装前权限确认")
	h.expect("安装前权限确认", "确认安装", "smart-translator", "灵犀译馆")
	if _, installed := e.s.moduleRegistry().Lookup("smart-translator"); installed {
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
	h.waitFor("导入并安装")
	h.expect("田野笔记", "field-notes")
	if _, installed := e.s.moduleRegistry().Lookup("field-notes"); installed {
		t.Fatalf("HandleOpenFile must NEVER silent-install before explicit user confirmation")
	}
}

type offlineRoundTripper func(*http.Request) (*http.Response, error)

func (f offlineRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
