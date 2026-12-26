package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/modules"
	"agentlite/internal/modules/gateway"
	"agentlite/internal/theme"
)

func installWebViewTestModule(t *testing.T, s *Shell) AgentLiteModule {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "web"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"module.json": `{
			"schema_version": 2, "id": "shop-demo", "name": "零售模块", "version": "1.2.3",
			"project_categories": [{"id":"store","label":"商店"}],
			"pages":[{"id":"sales","title":"销售概览","entry":"web/index.html","board":true,
				"surface":{"enabled":true,"width":676,"height":456}}],
			"project_panels":[{"id":"stock","categories":["store"],"slot":"project.businessPanel",
				"entry":"web/stock.html","height":248,"scroll_to_container":true}],
			"permissions":{"project_read":{"scope":"current"}}
		}`,
		"web/index.html": "<html><head></head><body>Sales</body></html>",
		"web/stock.html": "<html><head></head><body>Stock</body></html>",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := s.InstallModuleFromDir(dir, &modules.ModuleGrant{GrantedPermissions: []string{"storage", "project_read"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.CloseModules)
	mod, ok := s.moduleRegistry().Lookup(rec.ID)
	if !ok || mod.Generation == 0 {
		t.Fatal("installed module missing from registry")
	}
	return mod
}

func requireWebViewText(t *testing.T, view *ui.Tester, want ...string) {
	t.Helper()
	settle(view)
	all := strings.Join(view.Texts(), " | ")
	for _, part := range want {
		if !strings.Contains(all, part) {
			t.Fatalf("missing %q in %s", part, all)
		}
	}
}

func TestModuleWebViewConsoleAndSurface(t *testing.T) {
	e, ct := newConsoleViewsTestEnv(t)
	s := e.s
	mod := installWebViewTestModule(t, s)
	if err := s.OpenModulePage(mod.ID, "sales"); err != nil {
		t.Fatal(err)
	}
	requireWebViewText(t, ct, "销售概览", "零售模块", "v1.2.3", "web/index.html", "storage", "project_read", "当前环境不支持 WebView")
	if err := ct.Click("弹出悬浮窗"); err != nil {
		t.Fatal(err)
	}
	const sid = "module:shop-demo/sales"
	spec, ok := s.LookupSurface(sid)
	if !ok || spec.DefaultW != 676 || spec.DefaultH != 456 {
		t.Fatalf("wrong module surface: %+v", spec)
	}
	f := s.frags.byID(SurfaceFragmentID(sid))
	if f == nil || !s.IsSurfaceTornOut(sid) {
		t.Fatal("pop out did not open the module surface")
	}
	card := ui.NewTester(f.view, 720, 540)
	requireWebViewText(t, card, "销售概览", "零售模块", "web/index.html", "当前环境不支持 WebView")
	if card.HasText("← 返回模块") {
		t.Fatal("floating card contains console controls")
	}
	settle(ct)
	if err := ct.Click("← 返回模块"); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if s.console.view != cViewSettings || viewsExt(s).settingsTab != "developer" || !s.IsSurfaceTornOut(sid) {
		t.Fatal("back should leave the separate surface open")
	}
	if err := s.DockSurfaceToBoard(sid); err != nil {
		t.Fatal(err)
	}
	requireWebViewText(t, ct, "web/index.html")
	if s.moduleRuntime().gw != nil || len(s.moduleWebViews().views) != 0 {
		t.Fatal("headless render started a gateway or created a view")
	}
}

func TestModuleWebViewProjectPanel(t *testing.T) {
	e, ct := newConsoleViewsTestEnv(t)
	s := e.s
	mod := installWebViewTestModule(t, s)
	p, err := s.mem.CreateProjectSpace("test-shop", "第一分店", mod.ID+".store", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OpenModuleProject(p.ID); err != nil {
		t.Fatal(err)
	}
	requireWebViewText(t, ct, "第一分店", "零售模块", "web/stock.html", p.ID, "project_read")
	f, err := s.TearOutSurface("project:" + p.ID)
	if err != nil {
		t.Fatal(err)
	}
	requireWebViewText(t, ui.NewTester(f.view, 720, 840), "零售模块", "web/stock.html", p.ID)
}

func TestModuleWebViewWindowAndInstanceIsolation(t *testing.T) {
	s := &Shell{}
	s.console.win, s.board.win = new(mygo.Window), new(mygo.Window)
	f := &fragment{inst: "f7", win: new(mygo.Window)}
	console := s.moduleSurfaceContext(HostBoard, nil)
	card := s.moduleSurfaceContext(HostFloatingCard, f)
	f.inBoard, f.win = "merged", nil
	merged := s.moduleSurfaceContext(HostFloatingCard, f)
	if console.Window != s.console.win || card.Window == nil || card.Window == console.Window ||
		merged.Window != s.board.win || merged.InstanceID != "f7" || card.InstanceID != "f7" {
		t.Fatal("wrong native window or fragment identity")
	}
	mod := AgentLiteModule{ID: "shop"}
	base := moduleWebViewKey(card, mod, "stock")
	if base.generation != 1 {
		t.Fatalf("implicit generation = %d", base.generation)
	}
	seen := map[moduleViewKey]bool{base: true}
	for _, change := range []func(*moduleViewKey){
		func(k *moduleViewKey) { k.win = merged.Window },
		func(k *moduleViewKey) { k.moduleID = "other" },
		func(k *moduleViewKey) { k.generation++ },
		func(k *moduleViewKey) { k.pageID = "sales" },
		func(k *moduleViewKey) { k.slot = "project.businessPanel" },
		func(k *moduleViewKey) { k.projectID = "test-shop" },
		func(k *moduleViewKey) { k.instanceID = "f8" },
	} {
		k := base
		change(&k)
		if seen[k] {
			t.Fatal("distinct views share a key")
		}
		seen[k] = true
	}
}

func TestModuleWebViewCleanupAndThemes(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	s := e.s
	mod := installWebViewTestModule(t, s)
	h := s.moduleWebViews()
	tokens := s.moduleRuntime().tokens
	win1, win2 := new(mygo.Window), new(mygo.Window)
	add := func(win *mygo.Window, mod AgentLiteModule) *moduleWebViewEntry {
		t.Helper()
		rc := moduleRenderCtx{Window: win, Host: HostBoard, InstanceID: "same-id", Slot: "board.page"}
		token, err := s.issueModuleSessionToken(mod, "webview", rc.InstanceID, "")
		if err != nil {
			t.Fatal(err)
		}
		entry := &moduleWebViewEntry{moduleID: mod.ID, token: token, host: rc.Host}
		h.views[moduleWebViewKey(rc, mod, "sales")] = entry
		return entry
	}
	a, b := add(win1, mod), add(win2, mod)
	other := AgentLiteModule{ID: "other"}
	c, d := add(win1, other), add(win2, other)
	s.syncModuleWebViewThemes()
	light := a.themeJSON
	if !strings.Contains(light, `"mode":"light"`) || light != b.themeJSON {
		t.Fatalf("initial themes: %s and %s", light, b.themeJSON)
	}
	s.syncModuleWebViewThemes()
	if light != a.themeJSON {
		t.Fatal("unchanged theme was unstable")
	}
	theme.SetSkin(theme.SkinDark)
	s.syncModuleWebViewThemes()
	if !strings.Contains(a.themeJSON, `"mode":"dark"`) || a.themeJSON != b.themeJSON || c.themeJSON != d.themeJSON {
		t.Fatal("theme did not reach all windows")
	}
	s.destroyModuleWebViews(mod.ID)
	check := func(entry *moduleWebViewEntry, want bool) {
		t.Helper()
		if _, valid := tokens.Lookup(entry.token); valid != want {
			t.Fatalf("%s token valid=%t, want %t", entry.moduleID, valid, want)
		}
	}
	check(a, false)
	check(b, false)
	check(c, true)
	check(d, true)
	if len(h.views) != 2 {
		t.Fatal("module cleanup removed unrelated entries")
	}
	s.destroyWindowModuleWebViews(win1)
	check(c, false)
	check(d, true)
	if len(h.views) != 1 {
		t.Fatal("window cleanup did not isolate the other window")
	}
	var wg sync.WaitGroup
	for _, fn := range []func(){s.closeAllModuleWebViews, func() { s.destroyModuleWebViews(other.ID) }, func() { s.destroyWindowModuleWebViews(win2) }} {
		wg.Go(fn)
	}
	wg.Wait()
	check(d, false)
	if len(h.views) != 0 {
		t.Fatal("leaked cache entries")
	}
}

func TestModuleWebViewBootstrapScopeAndEscaping(t *testing.T) {
	const root = "http://127.0.0.1:1234/m/shop/1/"
	current := root + "web/index.html#overview"
	if !moduleDocumentAllowed(root, current) {
		t.Fatal("entry URL rejected")
	}
	for _, raw := range []string{
		root + "../2/web/index.html", root + "%2e%2e/2/page", root + "web/..\\other",
		"http://127.0.0.1:1234/m/shop/10/web/index.html", "http://127.0.0.1:1234/m/other/1/web/index.html",
		"https://example.org/?" + root, "about:blank",
	} {
		if moduleDocumentAllowed(root, raw) {
			t.Fatalf("allowed %q", raw)
		}
	}
	const unsafe = "\");</script>\n\u2028"
	grant := gateway.SessionGrant{Token: unsafe, ModuleID: "shop", Generation: 1, ProjectID: unsafe, Permissions: map[string]bool{"storage": true}}
	snapshot, _ := json.Marshal(map[string]string{"accent": unsafe})
	script, err := moduleBootstrapScript(current, grant, moduleViewKey{pageID: unsafe}, HostBoard, string(snapshot))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(script, "<\n\u2028") || !strings.Contains(script, "window.location.href === ") {
		t.Fatalf("unsafe bootstrap: %s", script)
	}
	_, args, ok := strings.Cut(script, "window.__AGENTLITE_BOOTSTRAP__(")
	var got []json.RawMessage
	if !ok || json.Unmarshal([]byte("["+strings.TrimSuffix(args, ")")+"]"), &got) != nil || len(got) != 2 {
		t.Fatalf("expected two JSON arguments: %s", script)
	}
	var secret string
	var meta struct {
		Context struct {
			ProjectID   string `json:"project_id"`
			PageID      string `json:"page_id"`
			Permissions map[string]bool
		}
		Theme map[string]string
	}
	if json.Unmarshal(got[0], &secret) != nil || json.Unmarshal(got[1], &meta) != nil || secret != unsafe ||
		meta.Context.ProjectID != unsafe || meta.Context.PageID != unsafe || !meta.Context.Permissions["storage"] || meta.Theme["accent"] != unsafe {
		t.Fatal("bootstrap arguments did not round trip")
	}
}
