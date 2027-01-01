package shell

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestUpdaterPicksReleaseAsset(t *testing.T) {
	all := []string{
		"SHA256SUMS.txt",
		"agent-lite-1.0.0-amd64.dmg",
		"agent-lite-1.0.0-arm64.dmg",
		"agent-lite-1.0.0-linux-amd64.zip",
		"agent-lite-1.0.0-windows-amd64.zip",
		"agent-lite-1.0.0-windows-arm64-setup.exe",
		"agent-lite-1.0.0-windows-amd64-setup.exe",
	}
	for _, c := range []struct {
		goos, goarch string
		names        []string
		want         string
	}{
		{"darwin", "arm64", all, "agent-lite-1.0.0-arm64.dmg"},
		{"darwin", "arm64", []string{"Agent Lite.dmg"}, "Agent Lite.dmg"},
		{"windows", "amd64", all, "agent-lite-1.0.0-windows-amd64-setup.exe"},
		{"windows", "arm64", all, "agent-lite-1.0.0-windows-arm64-setup.exe"},
		{"windows", "amd64", all[:5], "agent-lite-1.0.0-windows-amd64.zip"},
		{"windows", "amd64", []string{"Agent Lite Setup.exe", "x-windows-amd64.zip"}, "Agent Lite Setup.exe"},
		{"windows", "amd64", all[:4], ""},
		{"linux", "amd64", all, ""},
	} {
		got := ""
		if i := pickReleaseAsset(c.goos, c.goarch, c.names); i >= 0 {
			got = c.names[i]
		}
		if got != c.want {
			t.Errorf("%s/%s picked %q, want %q", c.goos, c.goarch, got, c.want)
		}
	}
}

func TestUpdaterDownloadsPackage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/Setup.exe" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("installer"))
	}))
	defer srv.Close()
	dir := t.TempDir()

	file, err := downloadUpdatePackage(context.Background(), srv.URL+"/v1/Setup.exe?x=1", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if file != filepath.Join(dir, "Setup.exe") {
		t.Errorf("saved as %q", file)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "installer" {
		t.Errorf("saved %q, %v", b, err)
	}

	for _, bad := range []string{"/v1/missing.exe", "/v1/notes.txt", "/v1/..%5Cevil.exe", "/"} {
		if file, err := downloadUpdatePackage(context.Background(), srv.URL+bad, dir, nil); err == nil {
			t.Errorf("%s was saved as %q", bad, file)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("failed downloads left files behind: %v %v", entries, err)
	}
}

func TestUpdaterReadyAction(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)
	for file, want := range map[string]string{
		"":                     "Restart to Update",
		"/d/Setup.exe":         "Quit and Install",
		"/d/windows-amd64.zip": "Show Download",
	} {
		e.s.upd.downloadPath = file
		if got := e.s.updateReadyAction(); got != want {
			t.Errorf("%q: %q, want %q", file, got, want)
		}
	}
}
