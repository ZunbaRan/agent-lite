package shell

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/modules"
	"agentlite/internal/theme"
)

type hubTest struct {
	*testing.T
	*ui.Tester
	s *Shell
}

func openTestHub(t *testing.T) hubTest {
	t.Helper()
	e, ct := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { theme.SetSkin(theme.SkinPaper); moduleHubs.Delete(e.s) })
	e.s.openExtensionsTab("modules") // now 设置 → 开发者, below its other cards
	ct.Resize(consoleDefaultW, 2600)
	settle(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "developer" {
		t.Fatalf("modules opened %s/%s", e.s.console.view, viewsExt(e.s).settingsTab)
	}
	h := hubTest{t, ct, e.s}
	h.expect("重新扫描 modules/", "已安装 (", "前往商店")
	return h
}

func (h hubTest) expect(texts ...string) {
	h.Helper()
	for _, text := range texts {
		if !h.HasText(text) {
			h.Fatalf("missing %q in %s", text, strings.Join(h.Texts(), " | "))
		}
	}
}

func (h hubTest) click(text string) {
	h.Helper()
	mustClick(h.T, h.Tester, text)
}

func (h hubTest) enter(label, text string) {
	h.Helper()
	if err := h.Focus(label); err != nil {
		h.Fatal(err)
	}
	h.Type(text)
	settle(h.Tester)
}

func (h hubTest) waitFor(text string) {
	h.Helper()
	waitForUIResult(h.T, h.Tester, func() bool { return h.HasText(text) }, text)
}

func hubWrite(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func hubPackage(t *testing.T, version string) ([]byte, []byte) {
	t.Helper()
	raw := []byte(fmt.Sprintf(`{"schema_version":2,"id":"field-notes","name":"田野笔记","version":%q,
	"permissions":{"llm":{"tiers":["fast"]},"project_read":{"scope":"current"},"storage":{"max_mb":5}},
	"actions":[{"name":"notes","handler":"storage","read_only":true}]}`, version))
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.Create("field-notes/module.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return raw, b.Bytes()
}

func TestModuleMarketplaceInstallUpdateAndUninstall(t *testing.T) {
	dir := t.TempDir()
	publish := func(version string) {
		_, pkg := hubPackage(t, version)
		hubWrite(t, filepath.Join(dir, "notes.almod"), pkg)
		index := modules.RegistryIndex{SchemaVersion: 1, Modules: []modules.MarketplaceModule{
			{ID: "field-notes", Name: "田野笔记", Author: "Team Green", Description: "记录实地观察", Tags: []string{"journal"}, Releases: []modules.ReleaseSpec{
				{Version: version, DownloadURL: "notes.almod", SHA256: fmt.Sprintf("%x", sha256.Sum256(pkg))},
			}},
			{ID: "weather", Name: "天气预报", MinHostVersion: "999.0.0", Releases: []modules.ReleaseSpec{{Version: "1.0.0", URL: "weather.zip"}}},
		}}
		data, err := json.Marshal(index)
		if err != nil {
			t.Fatal(err)
		}
		hubWrite(t, filepath.Join(dir, "registry.json"), data)
	}
	server := httptest.NewTestServer(t, http.FileServer(http.Dir(dir)))
	t.Setenv("AGENT_LITE_MARKETPLACE_URL", "https://test.example/registry.json")
	h := openTestHub(t)
	s := h.s
	s.SetMarketplaceHTTPClient(server.Client())
	h.click("商店 Marketplace")
	h.waitFor("重试")
	publish("1.0.0")
	h.click("重试")
	h.waitFor("天气预报")
	h.expect("需升级宿主", "未安装", "田野笔记", "Team Green", "记录实地观察", "#journal")
	h.enter("搜索模块", "journal")
	h.click("刷新商店")
	h.waitFor("田野笔记")
	if h.HasText("天气预报") {
		t.Fatal("search did not filter by tag")
	}
	h.click("安装")
	h.waitFor("确认安装")
	h.expect("安装前权限确认", "field-notes", "v1.0.0", "项目读取 · current", "私有存储 · 5 MB", "每日 Token 上限 50K")
	if _, ok := s.moduleRegistry().Lookup("field-notes"); ok {
		t.Fatal("installed before confirmation")
	}
	h.click("授予LLM")
	h.click("确认安装")
	h.waitFor("重新扫描 modules/")
	h.Resize(consoleDefaultW, 3200)
	settle(h.Tester)
	h.expect("田野笔记", "notes · RO", "立即可用")
	if m, ok := s.moduleRegistry().Lookup("field-notes"); !ok || m.SourceKind != modules.SourceMarketplace {
		t.Fatalf("registry: %+v", m)
	}
	g := s.ModuleGrantFor("field-notes")
	if !hasGrantPermission(g, "llm") || hasGrantPermission(g, "project_read") || g.DailyTokenLimit != 50000 {
		t.Fatalf("initial grant: %+v", g)
	}
	h.click("权限与额度")
	h.expect("今日已用 0 / 50000 Token", "10K", "50K", "200K")
	h.click("授予项目读取")
	h.click("200K")
	h.click("保存")
	h.waitFor("权限与额度已更新")
	h.expect("今日已用 0 / 200000 Token")
	if g = s.ModuleGrantFor("field-notes"); !hasGrantPermission(g, "project_read") || g.DailyTokenLimit != 200000 {
		t.Fatalf("saved grant: %+v", g)
	}
	h.click("Toggle 田野笔记")
	h.click("重新扫描 modules/")
	if rec, ok, err := modules.NewStateStore(s.modulesDir()).GetInstalled("field-notes"); err != nil || !ok || rec.Enabled {
		t.Fatalf("disable not persisted: %+v %v", rec, err)
	}
	h.click("Toggle 田野笔记")
	publish("1.1.0")
	h.click("前往商店")
	h.waitFor("可更新")
	h.click("更新")
	h.waitFor("确认安装")
	h.expect("每日 Token 上限 200K")
	h.click("授予LLM")
	h.click("确认安装")
	h.waitFor("重新扫描 modules/")
	h.expect("v1.1.0")
	if g = s.ModuleGrantFor("field-notes"); hasGrantPermission(g, "llm") || !hasGrantPermission(g, "project_read") || g.DailyTokenLimit != 200000 {
		t.Fatalf("updated grant: %+v", g)
	}
	marker := filepath.Join(s.moduleDataDir("field-notes"), "data")
	hubWrite(t, marker, []byte("keep me"))
	h.click("卸载")
	h.expect("卸载（保留数据）", "卸载并清空数据", "取消")
	h.click("取消")
	if _, ok := s.moduleRegistry().Lookup("field-notes"); !ok {
		t.Fatal("uninstalled without confirming")
	}
	h.click("卸载")
	h.click("卸载（保留数据）")
	h.waitFor("已卸载")
	if _, ok := s.moduleRegistry().Lookup("field-notes"); ok {
		t.Fatal("module still installed")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
}

func TestModuleLocalImport(t *testing.T) {
	raw, pkg := hubPackage(t, "1.0.0")
	for _, kind := range []string{"folder", ".zip", ".almod"} {
		t.Run(kind, func(t *testing.T) {
			h := openTestHub(t)
			dir := t.TempDir()
			h.click("本地导入")
			if kind == "folder" {
				hubWrite(t, filepath.Join(dir, "module.json"), raw)
				h.s.pickFolder = func(string, string) (string, error) { return dir, nil }
				h.click("选择文件夹")
			} else {
				path := filepath.Join(dir, "field notes"+kind)
				hubWrite(t, path, pkg)
				h.enter("模块路径", path)
				h.click("预览")
			}
			h.waitFor("导入并安装")
			h.expect("田野笔记", "field-notes", "项目读取 · current")
			h.click("授予项目读取")
			h.click("导入并安装")
			h.waitFor("重新扫描 modules/")
			h.Resize(consoleDefaultW, 3200)
			settle(h.Tester)
			h.expect("notes · RO", "田野笔记")
			want := modules.SourceLocalZip
			if kind == "folder" {
				want = modules.SourceLocalDir
			}
			if m, ok := h.s.moduleRegistry().Lookup("field-notes"); !ok || m.SourceKind != want {
				t.Fatalf("import: %+v", m)
			}
			if g := h.s.ModuleGrantFor("field-notes"); !hasGrantPermission(g, "project_read") || hasGrantPermission(g, "llm") {
				t.Fatalf("import grant: %+v", g)
			}
			data := h.s.moduleDataDir("field-notes")
			h.click("卸载")
			h.click("卸载并清空数据")
			h.waitFor("已卸载")
			if _, err := os.Stat(data); !os.IsNotExist(err) {
				t.Fatalf("private data remains: %v", err)
			}
		})
	}
}

func TestModuleMarketplaceSources(t *testing.T) {
	h := openTestHub(t)
	h.click("来源管理")
	h.click("添加来源")
	h.expect("请填写名称和 URL")
	h.enter("来源名称", "Team")
	h.enter("来源 URL", "https://team.example/registry.json")
	h.click("添加来源")
	h.expect("商店来源已保存")
	read := func() []modules.MarketplaceSource {
		list, err := modules.NewStateStore(h.s.modulesDir()).ListSources()
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	if list := read(); len(list) != 2 || !list[0].Builtin || list[1].Name != "Team" || list[1].URL != "https://team.example/registry.json" || !list[1].Enabled || list[1].Builtin {
		t.Fatalf("saved sources: %+v", list)
	}
	h.click("切换来源 Team")
	if read()[1].Enabled {
		t.Fatal("source still enabled")
	}
	h.click("删除")
	if list := read(); len(list) != 1 || !list[0].Builtin {
		t.Fatalf("after deletion: %+v", list)
	}
	local := (&url.URL{Scheme: "file", Path: filepath.Join(t.TempDir(), "registry.json")}).String()
	h.enter("来源名称", "Local")
	h.enter("来源 URL", local)
	h.click("添加来源")
	if list := read(); len(list) != 2 || list[1].URL != local {
		t.Fatalf("file source: %+v", list)
	}
	h.enter("来源名称", "Invalid")
	h.enter("来源 URL", "http://example.org/registry.json")
	h.click("添加来源")
	h.expect("请输入有效的 https:// 或 file:// 地址")
	if len(read()) != 2 {
		t.Fatal("invalid source persisted")
	}
}

func TestModuleMarketplaceRejectsChangedPackages(t *testing.T) {
	h := openTestHub(t)
	dir := t.TempDir()
	raw, pkg := hubPackage(t, "1.0.0")
	archive := filepath.Join(dir, "notes.almod")
	hubWrite(t, archive, pkg)
	hubWrite(t, filepath.Join(dir, "registry.json"), []byte(fmt.Sprintf(`{"modules":[{"id":"field-notes","releases":[{"version":"1.0.0","url":"notes.almod","sha256":"%s"}]}]}`, strings.Repeat("0", 64))))
	src := modules.MarketplaceSource{ID: "local", Name: "Local", URL: (&url.URL{Scheme: "file", Path: filepath.Join(dir, "registry.json")}).String(), Enabled: true}
	if err := h.s.SaveMarketplaceSources([]modules.MarketplaceSource{src}); err != nil {
		t.Fatal(err)
	}
	h.click("商店 Marketplace")
	h.waitFor("未安装")
	h.click("安装")
	h.waitFor("SHA256 mismatch")
	if h.HasText("确认安装") {
		t.Fatal("review allowed a package with the wrong digest")
	}
	h.click("本地导入")
	path := filepath.Join(dir, "module.json")
	hubWrite(t, path, raw)
	h.enter("模块路径", dir)
	h.click("预览")
	h.waitFor("导入并安装")
	changed, _ := hubPackage(t, "1.1.0")
	hubWrite(t, path, changed)
	h.click("导入并安装")
	h.waitFor("请重新预览")
	if _, ok := h.s.moduleRegistry().Lookup("field-notes"); ok {
		t.Fatal("installed a different version than reviewed")
	}
}
