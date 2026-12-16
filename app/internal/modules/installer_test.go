package modules

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func testInstaller(t *testing.T) *Installer {
	t.Helper()
	root := t.TempDir()
	return NewInstaller(filepath.Join(root, "modules"), filepath.Join(root, "data"), "0.8.12", map[string]bool{"builtin": true}, nil)
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func putFile(t *testing.T, path string, b []byte) {
	t.Helper()
	mustOK(t, os.MkdirAll(filepath.Dir(path), 0700))
	mustOK(t, os.WriteFile(path, b, 0600))
}

func manifestJSON(id, ver string) string {
	return fmt.Sprintf(`{"schema_version":2,"id":%q,"version":%q}`, id, ver)
}

func packageDir(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	putFile(t, filepath.Join(dir, "module.json"), []byte(manifestJSON("tea", version)))
	return dir
}

type zipEntry struct {
	name, content string
	mode          os.FileMode
}

func archiveBytes(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		header := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		header.SetMode(e.mode)
		dst, err := w.CreateHeader(header)
		mustOK(t, err)
		_, err = io.WriteString(dst, e.content)
		mustOK(t, err)
	}
	mustOK(t, w.Close())
	return buf.Bytes()
}

func zipManifest(ver string) zipEntry { return zipEntry{"module.json", manifestJSON("tea", ver), 0600} }

func TestArchiveValidation(t *testing.T) {
	i := testInstaller(t)
	for _, tc := range []struct {
		name  string
		files []zipEntry
		sum   string
	}{
		{"traversal", []zipEntry{zipManifest("1"), {"a/../../outside", "x", 0600}}, ""},
		{"backslash", []zipEntry{zipManifest("1"), {`..\evil`, "x", 0600}}, ""},
		{"absolute", []zipEntry{zipManifest("1"), {"/abs", "x", 0600}}, ""},
		{"drive", []zipEntry{zipManifest("1"), {"C:/abs", "x", 0600}}, ""},
		{"link", []zipEntry{zipManifest("1"), {"link", "other", os.ModeSymlink | 0777}}, ""},
		{"duplicate", []zipEntry{zipManifest("1"), zipManifest("2")}, ""},
		{"builtin", []zipEntry{{"module.json", manifestJSON("builtin", "1"), 0600}}, ""},
		{"host", []zipEntry{{"module.json", `{"id":"tea","version":"1","min_host_version":"0.8.13"}`, 0600}}, ""},
		{"hash", []zipEntry{zipManifest("1")}, strings.Repeat("0", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.zip")
			putFile(t, path, archiveBytes(t, tc.files...))
			if _, err := i.InstallFromArchive(path, InstallOptions{ExpectedSHA256: tc.sum}); err == nil {
				t.Fatal("unsafe package installed")
			}
			all, err := i.LoadInstalled()
			mustOK(t, err)
			if len(all) != 0 {
				t.Fatal("failed install published")
			}
			files, err := os.ReadDir(filepath.Join(i.modulesDir, ".staging"))
			mustOK(t, err)
			if len(files) != 0 {
				t.Fatal("staging leaked")
			}
		})
	}
}

func TestPackageLimits(t *testing.T) {
	for _, tc := range []struct {
		files int
		total int64
		size  uint64
	}{
		{MaxModuleFiles, 0, 1}, {0, MaxUnpackedBytes - 1, 2}, {0, 0, MaxUnpackedBytes + 1},
	} {
		w := packageWriter{root: t.TempDir(), files: tc.files, bytes: tc.total}
		if err := w.add("limit", 0600, tc.size, func() (io.ReadCloser, error) { t.Fatal("read past limit"); return nil, nil }); err == nil {
			t.Fatal("accepted oversized package")
		}
	}
}

func TestArchiveLayoutAndLegacyScan(t *testing.T) {
	i := testInstaller(t)
	b := archiveBytes(t, zipEntry{"__MACOSX/._junk", "junk", 0600}, zipEntry{"wrapper/module.json", manifestJSON("tea", "1.0.0"), 0600}, zipEntry{"wrapper/bin/start", "hello", 0755})
	path := filepath.Join(t.TempDir(), "tea.almod")
	putFile(t, path, b)
	r, err := i.InstallFromArchive(path, InstallOptions{ExpectedSHA256: digest(b)})
	mustOK(t, err)
	if r.SHA256 != digest(b) || r.SourceKind != SourceLocalZip {
		t.Fatalf("bad record: %+v", r)
	}
	putFile(t, filepath.Join(i.modulesDir, "legacy", "module.json"), []byte(`{"id":"legacy","version":"0.1.0"}`))
	putFile(t, filepath.Join(i.modulesDir, "legacy", "SKILL.md"), []byte("# Legacy"))
	putFile(t, filepath.Join(i.modulesDir, "builtin", "module.json"), []byte("malformed"))
	all, err := i.LoadInstalled()
	mustOK(t, err)
	if len(all) != 2 || all[0].Manifest.SkillMarkdown != "# Legacy" || all[0].Manifest.Skill.Name != "legacy" || all[1].Dir != filepath.Join(i.modulesDir, "tea", "versions", "1.0.0") {
		t.Fatalf("scan: %+v", all)
	}
	contents, err := os.ReadFile(filepath.Join(all[1].Dir, "bin", "start"))
	mustOK(t, err)
	if string(contents) != "hello" {
		t.Fatal("missing content")
	}
	if err := i.Uninstall("builtin", true); err == nil {
		t.Fatal("builtin removed")
	}
}

func TestDirectorySymlinkAndTamper(t *testing.T) {
	i := testInstaller(t)
	dir := packageDir(t, "1")
	if err := os.Symlink("module.json", filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if _, err := i.InstallFromDir(dir, InstallOptions{}); err == nil {
		t.Fatal("accepted directory symlink")
	}
	mustOK(t, os.Remove(filepath.Join(dir, "link")))
	_, err := i.InstallFromDir(dir, InstallOptions{})
	mustOK(t, err)
	putFile(t, filepath.Join(i.modulesDir, "tea", "versions", "1", "module.json"), []byte(manifestJSON("tea", "1")+" "))
	if all, err := i.LoadInstalled(); err == nil || len(all) > 0 {
		t.Fatal("accepted modified manifest")
	}
}

func TestUpgradePendingRollbackAndUninstall(t *testing.T) {
	i := testInstaller(t)
	original, err := i.InstallFromDir(packageDir(t, "1.0.0"), InstallOptions{InitialGrant: &ModuleGrant{LLMTiers: []string{"lite"}, GrantedPermissions: []string{"llm"}}})
	mustOK(t, err)
	mustOK(t, i.state.SetEnabled("tea", false))
	check := func(version string) {
		t.Helper()
		list, err := i.LoadInstalled()
		mustOK(t, err)
		if len(list) != 1 || list[0].Manifest.Version != version || list[0].Record.Enabled {
			t.Fatalf("wrong active version/state: %+v", list)
		}
		r, ok, err := i.state.GetInstalled("tea")
		mustOK(t, err)
		if !ok || r.Version != version || r.Enabled || !r.InstalledAt.Equal(original.InstalledAt) {
			t.Fatalf("state: %+v", r)
		}
		grant, ok, err := i.state.GetGrant("tea")
		mustOK(t, err)
		if !ok || !slices.Equal(grant.LLMTiers, []string{"lite"}) || grant.ApprovedAt.IsZero() {
			t.Fatal("lost approval")
		}
	}
	_, err = i.InstallFromDir(packageDir(t, "1.1.0"), InstallOptions{})
	mustOK(t, err)
	check("1.1.0")
	_, err = i.InstallFromDir(packageDir(t, "1.1.0"), InstallOptions{})
	if err == nil {
		t.Fatal("overwrote active version")
	}
	check("1.1.0")
	_, err = i.Rollback("tea", "1.0.0")
	mustOK(t, err)
	check("1.0.0")
	pending, err := i.InstallFromDir(packageDir(t, "2.0.0"), InstallOptions{PendingRestart: true})
	mustOK(t, err)
	if pending.PendingVersion != "2.0.0" || !pending.PendingRestart {
		t.Fatalf("pending: %+v", pending)
	}
	check("1.0.0")
	i = NewInstaller(i.modulesDir, i.dataRoot, i.hostVersion, i.builtinIDs, nil)
	n, err := i.ActivatePending()
	mustOK(t, err)
	if n != 1 {
		t.Fatalf("activated %d", n)
	}
	check("2.0.0")
	n, err = i.ActivatePending()
	mustOK(t, err)
	if n != 0 {
		t.Fatal("pending replayed")
	}
	kv := NewKVStore(i.dataRoot, "tea", 0)
	mustOK(t, kv.Set("saved", json.RawMessage("42")))
	mustOK(t, i.Uninstall("tea", false))
	if _, ok, err := i.state.GetGrant("tea"); err != nil || ok {
		t.Fatal("approval remained")
	}
	if _, ok, err := i.state.GetInstalled("tea"); err != nil || ok {
		t.Fatal("record remained")
	}
	if list, err := i.LoadInstalled(); err != nil || len(list) != 0 {
		t.Fatal("module remained")
	}
	if b, ok, err := kv.Get("saved"); err != nil || !ok || string(b) != "42" {
		t.Fatal("data removed")
	}
	_, err = i.InstallFromDir(packageDir(t, "2.0.0"), InstallOptions{})
	mustOK(t, err)
	mustOK(t, i.Uninstall("tea", true))
	if _, err := os.Stat(filepath.Join(i.dataRoot, "tea")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("data remained")
	}
}

func TestFailedPublishRestoresRegistry(t *testing.T) {
	i := testInstaller(t)
	_, err := i.InstallFromDir(packageDir(t, "1"), InstallOptions{})
	mustOK(t, err)
	// Simulate a failed pointer update after installed.json has been replaced.
	current := filepath.Join(i.modulesDir, "tea", "current.json")
	mustOK(t, os.Rename(current, current+".saved"))
	mustOK(t, os.Mkdir(current, 0700))
	if _, err := i.InstallFromDir(packageDir(t, "2"), InstallOptions{}); err == nil {
		t.Fatal("unexpected publish success")
	}
	mustOK(t, os.Remove(current))
	mustOK(t, os.Rename(current+".saved", current))
	if r, ok, err := i.state.GetInstalled("tea"); err != nil || !ok || r.Version != "1" {
		t.Fatalf("registry rollback: %+v %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(i.modulesDir, "tea", "versions", "2")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed version remained")
	}
	_, err = i.InstallFromDir(packageDir(t, "2"), InstallOptions{})
	mustOK(t, err)
}

func TestKVQuotaAndIsolation(t *testing.T) {
	root := t.TempDir()
	kv := NewKVStore(root, "tea", 1)
	for _, key := range []string{"", "../a", "a/b", "a b", "x\x00"} {
		if err := kv.Set(key, []byte("1")); err == nil {
			t.Errorf("accepted key %q", key)
		}
	}
	if err := NewKVStore(root, "../tea", 1).Set("x", []byte("1")); err == nil {
		t.Fatal("accepted unsafe module id")
	}
	if err := kv.Set("x", []byte("non-json")); err == nil {
		t.Fatal("accepted invalid JSON")
	}
	v := []byte(`"` + strings.Repeat("x", MaxKVValueBytes-2) + `"`)
	if err := kv.Set("x", append(v, ' ')); err == nil {
		t.Fatal("accepted oversized key")
	}
	for _, k := range []string{"x", "y", "z"} {
		mustOK(t, kv.Set(k, v))
	}
	if err := kv.Set("overflow", v); err == nil {
		t.Fatal("ignored quota")
	}
	keys, err := kv.List("")
	mustOK(t, err)
	if !slices.Equal(keys, []string{"x", "y", "z"}) {
		t.Fatal(keys)
	}
	if _, ok, err := NewKVStore(root, "other", 1).Get("x"); ok || err != nil {
		t.Fatal("data crossed modules")
	}
	mustOK(t, kv.Delete("x"))
	mustOK(t, kv.Set("x2", v))
	keys, err = kv.List("x")
	mustOK(t, err)
	if !slices.Equal(keys, []string{"x2"}) {
		t.Fatal(keys)
	}
}

func TestConcurrentStoreHandles(t *testing.T) {
	root := t.TempDir()
	var wg sync.WaitGroup
	for j := range 12 {
		wg.Go(func() {
			id := fmt.Sprintf("key-%d", j)
			if err := NewKVStore(root, "test", 0).Set(id, []byte("true")); err != nil {
				t.Error(err)
			}
			if err := NewStateStore(root).SetInstalled(InstalledRecord{ID: id, Version: "1"}); err != nil {
				t.Error(err)
			}
			if err := NewStateStore(root).SetGrant(ModuleGrant{ModuleID: id}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	keys, err := NewKVStore(root, "test", 0).List("")
	mustOK(t, err)
	records, err := NewStateStore(root).ListInstalled()
	mustOK(t, err)
	if len(keys) != 12 || len(records) != 12 {
		t.Fatal("lost concurrent updates")
	}
	for id := range records {
		if _, ok, err := NewStateStore(root).GetGrant(id); !ok || err != nil {
			t.Fatal("lost grant", id)
		}
	}
}

func TestPendingTamperLeavesActiveRelease(t *testing.T) {
	i := testInstaller(t)
	_, err := i.InstallFromDir(packageDir(t, "1"), InstallOptions{})
	mustOK(t, err)
	_, err = i.InstallFromDir(packageDir(t, "2"), InstallOptions{PendingRestart: true})
	mustOK(t, err)
	putFile(t, filepath.Join(i.modulesDir, "tea", "versions", "2", "module.json"), []byte(manifestJSON("tea", "2")+" "))
	if n, err := i.ActivatePending(); n != 0 || err == nil {
		t.Fatal("published a changed release")
	}
	active, err := i.LoadInstalled()
	mustOK(t, err)
	if len(active) != 1 || active[0].Manifest.Version != "1" || active[0].Record.PendingVersion != "2" {
		t.Fatalf("lost active or pending state: %+v", active)
	}
}

func TestInstallAndKVRejectLinkedDestinations(t *testing.T) {
	i := testInstaller(t)
	outside := t.TempDir()
	for _, root := range []string{i.modulesDir, i.dataRoot} {
		mustOK(t, os.MkdirAll(root, 0700))
		if err := os.Symlink(outside, filepath.Join(root, "tea")); err != nil {
			t.Skip(err)
		}
	}
	if _, err := i.InstallFromDir(packageDir(t, "1"), InstallOptions{}); err == nil {
		t.Fatal("followed linked install directory")
	}
	if err := NewKVStore(i.dataRoot, "tea", 0).Set("x", []byte("1")); err == nil {
		t.Fatal("followed linked data directory")
	}
	entries, err := os.ReadDir(outside)
	mustOK(t, err)
	if len(entries) != 0 {
		t.Fatal("wrote outside module root")
	}
}

func TestConcurrentUpgradeAndScan(t *testing.T) {
	i := testInstaller(t)
	_, err := i.InstallFromDir(packageDir(t, "1"), InstallOptions{})
	mustOK(t, err)
	other := NewInstaller(i.modulesDir, i.dataRoot, i.hostVersion, nil, nil)
	var wg sync.WaitGroup
	for j := range 5 {
		dir := packageDir(t, fmt.Sprint(j+2))
		wg.Go(func() {
			if _, err := i.InstallFromDir(dir, InstallOptions{}); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			for range 5 {
				all, err := other.LoadInstalled()
				if err != nil || len(all) != 1 || all[0].Manifest.Version != all[0].Record.Version || filepath.Base(all[0].Dir) != all[0].Manifest.Version {
					t.Errorf("inconsistent module during upgrade: %+v, %v", all, err)
					return
				}
			}
		})
	}
	wg.Wait()
}
