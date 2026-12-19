package modules

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func localURL(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func TestStaticMarketplace(t *testing.T) {
	i := testInstaller(t)
	c := NewMarketplaceClient(i)
	archive := archiveBytes(t, zipManifest("1.0.0"))
	index := RegistryIndex{SchemaVersion: 1, Modules: []MarketplaceModule{
		{ID: "tea", Name: "Tea Shop", Tags: []string{"brewing"}, Releases: []ReleaseSpec{{Version: "1.0.0", DownloadURL: "./tea.almod", SHA256: digest(archive)}}},
		{ID: "coffee", Releases: []ReleaseSpec{{Version: "2.0.0", URL: "coffee.zip", MinHostVersion: "0.9.0"}}},
		{ID: "builtin"},
	}}
	dir := t.TempDir()
	b, err := json.Marshal(index)
	mustOK(t, err)
	putFile(t, filepath.Join(dir, "index.json"), b)
	putFile(t, filepath.Join(dir, "tea.almod"), archive)
	srv := httptest.NewTestServer(t, http.FileServer(http.Dir(dir)))
	c.HTTPClient = srv.Client()
	ctx := t.Context()
	base := "https://example.com"
	sources := []MarketplaceSource{{ID: "static", URL: base + "/index.json", Enabled: true}, {ID: "disabled", URL: "bad://host"}}
	results, err := c.Search(ctx, sources, "BREW")
	mustOK(t, err)
	if len(results) != 1 || results[0].Status != StatusNotInstalled || results[0].ID != "tea" {
		t.Fatalf("search: %+v", results)
	}
	mod := results[0]
	rel, ok := mod.LatestRelease()
	if !ok || rel.URL != base+"/tea.almod" {
		t.Fatalf("relative URL: %+v", rel)
	}
	bad := rel
	for _, sum := range []string{"", "oops", strings.Repeat("a", 64)} {
		bad.SHA256 = sum
		if _, err = c.DownloadAndInstall(ctx, mod, bad, InstallOptions{}); err == nil {
			t.Errorf("accepted bad hash %q", sum)
		}
	}
	bad = rel
	bad.Version = "2.0.0"
	if _, err := c.DownloadAndInstall(ctx, mod, bad, InstallOptions{}); err == nil {
		t.Fatal("accepted mismatched version")
	}
	if _, err := c.DownloadAndInstall(ctx, MarketplaceModule{ID: "other"}, rel, InstallOptions{}); err == nil {
		t.Fatal("accepted mismatched ID")
	}
	if all, err := i.LoadInstalled(); err != nil || len(all) > 0 {
		t.Fatal("failed download published")
	}
	r, err := c.DownloadAndInstall(ctx, mod, rel, InstallOptions{})
	mustOK(t, err)
	if r.SourceKind != SourceMarketplace || r.SourceURL != rel.URL || r.SHA256 != rel.SHA256 || r.Version != "1.0.0" {
		t.Fatalf("installation: %+v", r)
	}
	results, err = c.Search(ctx, sources, "")
	mustOK(t, err)
	if len(results) != 2 || results[0].Status != StatusHostTooOld || results[1].Status != StatusInstalled || results[1].InstalledVersion != "1.0.0" {
		t.Fatalf("states: %+v", results)
	}
	if _, err := c.FetchIndex(ctx, srv.URL+"/missing.json"); err == nil {
		t.Fatal("accepted 404")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.FetchIndex(canceled, srv.URL+"/index.json"); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestLocalSourcesMergeAndUpdates(t *testing.T) {
	i := testInstaller(t)
	c := NewMarketplaceClient(i)
	dir := t.TempDir()
	archive := archiveBytes(t, zipManifest("1.0.12"))
	putFile(t, filepath.Join(dir, "tea package.zip"), archive)
	primary := filepath.Join(dir, "main.json")
	secondary := filepath.Join(dir, "additional.json")
	putFile(t, primary, []byte(`{"modules":[{"id":"tea","releases":[{"version":"1.0.12","url":"tea%20package.zip","sha256":"`+digest(archive)+`"},{"version":"1.0.2","url":"old.zip"}]}]}`))
	putFile(t, secondary, []byte(`{"modules":[{"id":"tea","releases":[{"version":"9.0.0","url":"other.zip"}]},{"id":"coffee"}]}`))
	t.Setenv("AGENT_LITE_MARKETPLACE_URL", localURL(primary))
	src, err := i.state.ListSources()
	mustOK(t, err)
	if len(src) != 1 || src[0].URL != localURL(primary) || !src[0].Builtin {
		t.Fatal("default source")
	}
	src = append(src, MarketplaceSource{URL: localURL(secondary), ID: "extra", Enabled: true})
	mustOK(t, i.state.SetSources(src))
	_, err = i.InstallFromDir(packageDir(t, "1.0.2"), InstallOptions{})
	mustOK(t, err)
	results, err := c.Search(t.Context(), nil, "")
	mustOK(t, err)
	if len(results) != 2 || results[1].Status != StatusUpdateAvailable || results[1].LatestVersion != "1.0.12" || results[1].SourceID != src[0].ID {
		t.Fatalf("merge: %+v", results)
	}
	rel, _ := results[1].LatestRelease()
	r, err := c.DownloadAndInstall(t.Context(), results[1], rel, InstallOptions{})
	mustOK(t, err)
	if r.Version != "1.0.12" {
		t.Fatal("incorrect update")
	}
	src[0].Enabled = false
	src[0].Name = "Edited"
	mustOK(t, i.state.SetSources(src))
	results, err = c.Search(t.Context(), nil, "tea")
	mustOK(t, err)
	if len(results) != 1 || results[0].SourceID != "extra" {
		t.Fatal("disabled source included")
	}
	sources, err := NewStateStore(i.modulesDir).ListSources()
	mustOK(t, err)
	if sources[0].Enabled || sources[0].Name != "Edited" {
		t.Fatal("lost source preferences")
	}
}

func TestMarketplaceBoundaries(t *testing.T) {
	c := NewMarketplaceClient(testInstaller(t))
	path := filepath.Join(t.TempDir(), "index.json")
	putFile(t, path, []byte(`{"modules":[]}`+strings.Repeat(" ", maxIndexBytes)))
	for _, location := range []string{localURL(path), "file://remote/foo", "ftp://host"} {
		if _, err := c.FetchIndex(t.Context(), location); err == nil {
			t.Error("unexpected acceptance", location)
		}
	}
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"modules":[{"id":"tea","releases":[{"version":"1","url":"file:///tmp/local.zip"}]}]}`))
	}))
	c.HTTPClient = srv.Client()
	if _, err := c.FetchIndex(t.Context(), srv.URL); err == nil {
		t.Fatal("network index referenced local file")
	}
}

func TestBuiltinIntranetOfflineCatalogFallback(t *testing.T) {
	t.Setenv("AGENT_LITE_MARKETPLACE_URL", "")
	i := testInstaller(t)
	c := NewMarketplaceClient(i)
	// Simulate an isolated corporate intranet with zero access to raw.githubusercontent.com.
	c.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	}
	results, err := c.Search(t.Context(), []MarketplaceSource{DefaultMarketplaceSource()}, "")
	mustOK(t, err)
	if len(results) == 0 || results[0].ID != "smart-translator" {
		t.Fatalf("expected embedded offline fallback module smart-translator, got: %+v", results)
	}
	rel, ok := results[0].LatestRelease()
	if !ok {
		t.Fatal("missing latest release in embedded catalog")
	}
	rec, err := c.DownloadAndInstall(t.Context(), results[0], rel, InstallOptions{})
	mustOK(t, err)
	if rec.ID != "smart-translator" || rec.Version != "1.0.0" {
		t.Fatalf("unexpected offline install record: %+v", rec)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
