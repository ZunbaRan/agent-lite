package modules

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	// Simulate an isolated corporate intranet with zero access to raw.githubusercontent.com:
	// Search falls back cleanly to the embedded offline catalog without failing.
	c.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	}
	results, err := c.Search(t.Context(), []MarketplaceSource{DefaultMarketplaceSource()}, "")
	mustOK(t, err)
	for _, r := range results {
		if r.ID == "smart-translator" {
			t.Fatalf("demo module smart-translator must not appear in builtin catalog: %+v", results)
		}
		if r.ID == "strict-office" && r.TrustLevel != TrustOfficial {
			t.Fatalf("expected strict-office to carry official Ed25519 trust level, got %q", r.TrustLevel)
		}
	}
}

func TestMarketplaceEd25519SigningFallbackURLsAndRollback(t *testing.T) {
	i := testInstaller(t)
	c := NewMarketplaceClient(i)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	mustOK(t, err)
	pubHex := hex.EncodeToString(pub)

	v1Archive := archiveBytes(t, zipManifest("1.0.0"))
	v2Archive := archiveBytes(t, zipManifest("1.1.0"))
	v1Sum := digest(v1Archive)
	v2Sum := digest(v2Archive)

	v1Sig := SignRelease(priv, "tea", "1.0.0", v1Sum)
	v2Sig := SignRelease(priv, "tea", "1.1.0", v2Sum)

	dir := t.TempDir()
	putFile(t, filepath.Join(dir, "mirror", "tea-1.0.0.almod"), v1Archive)
	putFile(t, filepath.Join(dir, "mirror", "tea-1.1.0.almod"), v2Archive)

	index := RegistryIndex{
		SchemaVersion: 2,
		Name:          "Signed Partner Store",
		PublicKey:     pubHex,
		Modules: []MarketplaceModule{{
			ID:         "tea",
			Name:       "Tea Suite",
			Category:   "Productivity",
			Highlights: []string{"Zero-CDN offline brewing"},
			Readme:     "### Overview\nSigned module package.",
			Releases: []ReleaseSpec{
				{
					Version:      "1.0.0",
					DownloadURL:  "./missing-cdn/tea-1.0.0.almod",
					FallbackURLs: []string{"./mirror/tea-1.0.0.almod"},
					SHA256:       v1Sum,
					Signature:    v1Sig,
				},
			},
		}},
	}
	idxBytes, err := json.Marshal(index)
	mustOK(t, err)
	putFile(t, filepath.Join(dir, "index.json"), idxBytes)

	srv := httptest.NewTestServer(t, http.FileServer(http.Dir(dir)))
	c.HTTPClient = srv.Client()
	base := "https://example.com"
	sources := []MarketplaceSource{{
		ID:               "partner",
		Name:             "Partner",
		URL:              base + "/index.json",
		PublicKey:        pubHex,
		RequireSignature: true,
		Enabled:          true,
	}}

	results, err := c.Search(t.Context(), sources, "productivity")
	mustOK(t, err)
	if len(results) != 1 || results[0].TrustLevel != TrustSigned {
		t.Fatalf("expected TrustSigned result, got %+v", results)
	}
	mod := results[0]
	rel, _ := mod.LatestRelease()

	// Tampered signature or stripped signature must be rejected before install.
	tampered := rel
	tampered.Signature = strings.Repeat("00", ed25519.SignatureSize)
	if _, err := c.DownloadAndInstall(t.Context(), mod, tampered, InstallOptions{}); err == nil {
		t.Fatal("accepted tampered Ed25519 signature")
	}
	stripped := rel
	stripped.Signature = ""
	if _, err := c.DownloadAndInstall(t.Context(), mod, stripped, InstallOptions{}); err == nil {
		t.Fatal("accepted stripped signature on RequireSignature source")
	}

	// Primary CDN returns 404, FallbackURLs seamlessly serves and installs v1.0.0!
	rec1, err := c.DownloadAndInstall(t.Context(), mod, rel, InstallOptions{})
	mustOK(t, err)
	if rec1.Version != "1.0.0" || rec1.TrustLevel != TrustSigned || !strings.HasSuffix(rec1.SourceURL, "/mirror/tea-1.0.0.almod") {
		t.Fatalf("unexpected v1 install record: %+v", rec1)
	}

	// Publish v1.1.0, upgrade, verify RetainedVersions, and Rollback to v1.0.0.
	index.Modules[0].Releases = append([]ReleaseSpec{{
		Version:      "1.1.0",
		DownloadURL:  "./mirror/tea-1.1.0.almod",
		SHA256:       v2Sum,
		Signature:    v2Sig,
	}}, index.Modules[0].Releases...)
	idxBytes, err = json.Marshal(index)
	mustOK(t, err)
	putFile(t, filepath.Join(dir, "index.json"), idxBytes)

	results, err = c.Search(t.Context(), sources, "")
	mustOK(t, err)
	if len(results) != 1 || results[0].Status != StatusUpdateAvailable {
		t.Fatalf("expected update available: %+v", results)
	}
	rel2, _ := results[0].LatestRelease()
	rec2, err := c.DownloadAndInstall(t.Context(), results[0], rel2, InstallOptions{})
	mustOK(t, err)
	if rec2.Version != "1.1.0" {
		t.Fatalf("expected v1.1.0 active, got %s", rec2.Version)
	}

	retained, err := i.RetainedVersions("tea")
	mustOK(t, err)
	if len(retained) != 2 || retained[0] != "1.1.0" || retained[1] != "1.0.0" {
		t.Fatalf("unexpected retained versions: %v", retained)
	}
	rolled, err := i.Rollback("tea", "1.0.0")
	mustOK(t, err)
	if rolled.Version != "1.0.0" || rolled.TrustLevel != TrustSigned {
		t.Fatalf("unexpected rollback record: %+v", rolled)
	}
}

func TestOfficialMarketplaceIndexSignatureValid(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "marketplace", "index.json"))
	mustOK(t, err)
	var idx RegistryIndex
	mustOK(t, json.Unmarshal(raw, &idx))
	if len(idx.Modules) == 0 {
		t.Fatal("expected at least one module in marketplace/index.json")
	}
	for _, m := range idx.Modules {
		m.SourceBuiltin = true
		m.SourcePublicKey = OfficialMarketplacePublicKeyHex
		m.SourceRequireSig = true
		for _, r := range m.Releases {
			trust, verr := VerifyReleaseSignature(m, r)
			if verr != nil || trust != TrustOfficial {
				t.Fatalf("official marketplace entry %s@%s failed Ed25519 verification: trust=%q err=%v", m.ID, r.Version, trust, verr)
			}
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
