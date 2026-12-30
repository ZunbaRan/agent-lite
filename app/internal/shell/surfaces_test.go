package shell

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// Compile-time verification against the exact cross-boundary IPC interface
// declared in docs/UNIFIED_LITE_CHAT_BOARD_CLI_ARCH.md §4.
var _ interface {
	TearOutSurface(id string) (*fragment, error)
	DockSurfaceToBoard(id string) error
	SurfaceCatalogJSON() []byte
	ActiveSurfacesJSON() []byte
	SettingsSnapshotJSON() []byte
	GetSettingJSON(id string) ([]byte, bool)
	SetSettingAnyJSON(id string, value any) ([]byte, error)
} = (*Shell)(nil)

func TestSurfaceNormalizeAndFragmentIDs(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"overview", "overview"},
		{"  surface:Overview  ", "overview"},
		{"settings", "settings:models"},
		{"surface:settings:privacy", "settings:privacy"},
		{"setting:model-thinking", "setting:default-model"},
		{"surface:setting:thinking", "setting:default-model"},
		{"setting:theme", "setting:theme-skin"},
		{"setting:ball", "setting:floating-ball"},
		{"setting:dock-icon", "setting:floating-ball"},
		{"setting:lang", "setting:language"},
		{"setting:api_key", "setting:api-key"},
		{"setting:devmode", "setting:developer-mode"},
		{"setting:smart_suggest", "setting:smart-suggest"},
		{"setting:auto_approve_local", "setting:auto-approve-local"},
		{"setting:permissions", "setting:perm-screen"},
		{"setting:clip_paused", "setting:clip-record"},
		{"setting:today_brief", "setting:morning-brief"},
		{"setting:today_review", "setting:evening-review"},
		{"setting:agent_name", "setting:a2a-name"},
		{"setting:make_room", "setting:make-room"},
		{"setting:updates", "setting:update-alerts"},
		{"setting:launchd", "setting:channels-launchd"},
		{"project:Alpha", "project:alpha"},
	}
	for _, tc := range cases {
		if got := NormalizeSurfaceID(tc.raw); got != tc.want {
			t.Errorf("NormalizeSurfaceID(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		fid := SurfaceFragmentID(tc.raw)
		if fid != "surface:"+tc.want {
			t.Errorf("SurfaceFragmentID(%q) = %q, want %q", tc.raw, fid, "surface:"+tc.want)
		}
		sid, ok := ParseSurfaceFragmentID(fid)
		if !ok || sid != tc.want {
			t.Errorf("ParseSurfaceFragmentID(%q) = (%q, %v), want (%q, true)", fid, sid, ok, tc.want)
		}
	}
	if _, ok := ParseSurfaceFragmentID("todo:list"); ok {
		t.Fatalf("ParseSurfaceFragmentID(todo:list) should be false")
	}
}

func TestSurfaceCatalogAndBoardModulesTearOutAndDock(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	e.s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "figma-dev", Command: "npx", Args: []string{"-y", "figma-mcp"}, Exposure: "direct"})
	proj, err := e.s.mem.CreateProjectSpace("alpha", "Alpha Launch", "product-dev", "Q4 launch plan")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	_, _, _ = e.data.Todos.Add(apps.NewTodo{Title: "准备周会演示"})
	_, _ = e.data.Inbox.Add(apps.NewInboxItem{ExternalID: "surf-ibx-1", Kind: apps.InboxApproval, Title: "审批上线清单"})

	// Verify catalog includes all 13 modules, active project, 9 settings categories, 21 static settings + dynamic mcp.
	cat := e.s.SurfaceCatalog()
	byID := map[string]SurfaceSpec{}
	for _, sp := range cat {
		byID[sp.ID] = sp
	}
	required := []string{
		"chat", "attention", "inbox", "files", "projects", "tasks",
		"calendar", "ideas", "automations", "hooks", "skills", "resources", "feed",
		"project:" + proj.ID,
		"settings:appearance", "settings:models", "settings:shortcuts", "settings:privacy",
		"settings:bots", "settings:channels", "settings:connectors", "settings:mcp",
		"settings:skills", "settings:rules", "settings:briefings", "settings:hooks",
		"settings:memory", "settings:plugins", "settings:agents", "settings:apps",
		"settings:modules", "settings:team", "settings:developer",
		"setting:default-model", "setting:api-key", "setting:smart-suggest",
		"setting:theme-skin", "setting:language", "setting:make-room", "setting:floating-ball",
		"setting:update-alerts", "setting:developer-mode", "setting:global-hotkeys",
		"setting:morning-brief", "setting:evening-review", "setting:mcp-list", "setting:conn-feishu",
		"setting:auto-approve-local", "setting:perm-screen", "setting:clip-record",
		"setting:domain-modules", "setting:channels-launchd", "setting:a2a-name", "setting:rules-optional",
		"setting:mcp-figma-dev",
	}
	if got := NormalizeSurfaceID("settings:domains"); got != "settings:developer" {
		t.Fatalf("NormalizeSurfaceID(settings:domains) = %q, want settings:developer", got)
	}
	for _, id := range required {
		if _, ok := byID[id]; !ok {
			t.Errorf("SurfaceCatalog missing required surface %q", id)
		}
	}

	// Tear out every Board module + project + settings category, render non-empty UI with Dock button, then dock back.
	toExercise := []struct {
		id         string
		wantView   string
		wantProjID string
		wantTab    string
	}{
		{"chat", cViewChat, "", ""},
		{"attention", cViewAttention, "", ""},
		{"inbox", cViewInbox, "", ""},
		{"files", cViewFiles, "", ""},
		{"projects", cViewProjects, "", ""},
		{"project:" + proj.ID, cViewProjectDetail, proj.ID, ""},
		{"tasks", cViewTasks, "", ""},
		{"calendar", cViewCalendar, "", ""},
		{"ideas", cViewIdeas, "", ""},
		{"automations", cViewAutomations, "", ""},
		{"hooks", cViewHooks, "", ""},
		{"skills", cViewSkills, "", ""},
		{"resources", cViewResources, "", ""},
		{"settings:privacy", cViewSettings, "", "privacy"},
	}

	for _, tc := range toExercise {
		f, err := e.s.TearOutSurface(tc.id)
		if err != nil {
			t.Fatalf("TearOutSurface(%q): %v", tc.id, err)
		}
		if f.id != SurfaceFragmentID(tc.id) {
			t.Fatalf("fragment id = %q, want %q", f.id, SurfaceFragmentID(tc.id))
		}
		if !e.s.IsSurfaceTornOut(tc.id) {
			t.Fatalf("IsSurfaceTornOut(%q) = false", tc.id)
		}

		// Calling TearOutSurface again focuses existing fragment without duplicating.
		f2, err := e.s.TearOutSurface(tc.id)
		if err != nil || f2 != f {
			t.Fatalf("re-TearOutSurface(%q) created duplicate or errored: f2=%v err=%v", tc.id, f2, err)
		}

		w, h := cardSize(f.id)
		tt := ui.NewTester(f.view, float32(w), float32(h))
		settle(tt)
		texts := strings.Join(tt.Texts(), " | ")
		if len(tt.Texts()) == 0 {
			t.Fatalf("surface %q rendered empty UI", tc.id)
		}
		if !strings.Contains(texts, "放回看板") {
			t.Fatalf("surface %q missing '放回看板' header button; texts=%s", tc.id, texts)
		}

		// Click the header Dock button and verify floating card closes and Board navigates to exact target.
		if err := tt.Click("放回看板"); err != nil {
			t.Fatalf("click 放回看板 on %q: %v", tc.id, err)
		}
		settle(tt)
		if e.s.IsSurfaceTornOut(tc.id) {
			t.Fatalf("surface %q still torn out after clicking 放回看板", tc.id)
		}
		if !e.s.IsConsoleVisible() {
			t.Fatalf("Board should be visible after docking %q", tc.id)
		}
		if e.s.console.view != tc.wantView {
			t.Fatalf("after docking %q, console.view = %q, want %q", tc.id, e.s.console.view, tc.wantView)
		}
		if tc.wantProjID != "" && e.s.console.activeProjectID != tc.wantProjID {
			t.Fatalf("after docking %q, activeProjectID = %q, want %q", tc.id, e.s.console.activeProjectID, tc.wantProjID)
		}
		if tc.wantTab != "" && viewsExt(e.s).settingsTab != tc.wantTab {
			t.Fatalf("after docking %q, settingsTab = %q, want %q", tc.id, viewsExt(e.s).settingsTab, tc.wantTab)
		}
	}

	if _, err := e.s.TearOutSurface("nonexistent:xyz"); err == nil {
		t.Fatalf("expected error tearing out unknown surface")
	}
	if err := e.s.DockSurfaceToBoard("nonexistent:xyz"); err == nil {
		t.Fatalf("expected error docking unknown surface")
	}
}

func TestSurfaceIndividualSettingItemsLiveSyncAndBoardTearOutButton(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	e.s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "figma-dev", Command: "npx", Args: []string{"-y", "figma-mcp"}, Exposure: "direct"})

	// 1. From Board Settings -> Privacy, Board itself renders zero "拆出卡片" buttons,
	// while TearOutSurface API/CLI cleanly opens the compact floating setting card!
	e.s.NavigateToConsoleSetting("privacy", "auto-approve-local", cViewOverview)
	settle(ct)
	if strings.Contains(strings.Join(ct.Texts(), " | "), "拆出卡片") {
		t.Fatalf("Board settings must not render 拆出卡片 buttons")
	}
	if _, err := e.s.TearOutSurface("setting:auto-approve-local"); err != nil {
		t.Fatalf("TearOutSurface(setting:auto-approve-local): %v", err)
	}
	settle(ct)
	if !e.s.IsSurfaceTornOut("setting:auto-approve-local") {
		t.Fatalf("expected setting:auto-approve-local to be torn out")
	}

	// Render the torn-out floating setting card and toggle it live.
	af := e.s.frags.byID("surface:setting:auto-approve-local")
	if af == nil {
		t.Fatalf("missing fragment surface:setting:auto-approve-local")
	}
	aw, ah := cardSize(af.id)
	if aw != 380 || ah != 210 {
		t.Fatalf("compact setting card size = %dx%d, want 380x210", aw, ah)
	}
	at := ui.NewTester(af.view, float32(aw), float32(ah))
	settle(at)
	if !e.s.settings.get().EffectiveAutoApproveLocal() {
		t.Fatalf("expected auto-approve-local true initially")
	}
	if err := at.Click("切换本地操作免审批模式"); err != nil {
		t.Fatalf("toggle auto-approve inside floating card: %v", err)
	}
	settle(at)
	settle(ct)
	if e.s.settings.get().EffectiveAutoApproveLocal() {
		t.Fatalf("expected auto-approve-local false after toggling floating card")
	}
	// Verify immediate reflection in Board & GetSettingSnapshot.
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "逐条确认") {
		t.Fatalf("expected Board Settings to reflect '逐条确认' immediately; texts=%s", strings.Join(ct.Texts(), " | "))
	}
	if snap, ok := e.s.GetSettingSnapshot("auto-approve-local"); !ok || snap.Value != false {
		t.Fatalf("GetSettingSnapshot(auto-approve-local) = (%+v, %v), want false", snap, ok)
	}

	// Dock back from floating card -> closes card and highlights auto-approve-local in Board!
	if err := at.Click("放回看板"); err != nil {
		t.Fatalf("click 放回看板 on setting card: %v", err)
	}
	settle(at)
	settle(ct)
	if e.s.IsSurfaceTornOut("setting:auto-approve-local") {
		t.Fatalf("expected setting:auto-approve-local closed after Dock")
	}
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "privacy" || iaExt(e.s).highlightSettingID != "auto-approve-local" {
		t.Fatalf("dock routing mismatch: view=%q tab=%q hl=%q", e.s.console.view, viewsExt(e.s).settingsTab, iaExt(e.s).highlightSettingID)
	}

	// 2. Tear out setting:default-model via alias "setting:model-thinking", switch to Pro in floating card.
	mf, err := e.s.TearOutSurface("setting:model-thinking")
	if err != nil {
		t.Fatalf("TearOutSurface(setting:model-thinking): %v", err)
	}
	if mf.id != "surface:setting:default-model" {
		t.Fatalf("alias normalized fragment id = %q, want surface:setting:default-model", mf.id)
	}
	mw, mh := cardSize(mf.id)
	mt := ui.NewTester(mf.view, float32(mw), float32(mh))
	settle(mt)
	if err := mt.Click("deepseek-v4-pro"); err != nil {
		t.Fatalf("click deepseek-v4-pro in floating model card: %v (texts=%s)", err, strings.Join(mt.Texts(), " | "))
	}
	settle(mt)
	if got := e.s.settings.get().Model; got != "deepseek-v4-pro" {
		t.Fatalf("expected model deepseek-v4-pro, got %q", got)
	}

	// 3. Tear out setting:theme-skin via alias "setting:theme", switch to Dark in floating card.
	tf, err := e.s.TearOutSurface("setting:theme")
	if err != nil {
		t.Fatalf("TearOutSurface(setting:theme): %v", err)
	}
	tw, th := cardSize(tf.id)
	tt := ui.NewTester(tf.view, float32(tw), float32(th))
	settle(tt)
	if err := tt.Click("深墨"); err != nil {
		t.Fatalf("click 深墨 in floating theme card: %v", err)
	}
	settle(tt)
	if theme.Skin() != theme.SkinDark || e.s.settings.get().Theme != theme.SkinDark {
		t.Fatalf("expected Dark skin after floating card click, got skin=%q setting=%q", theme.Skin(), e.s.settings.get().Theme)
	}

	// 4. Tear out setting:floating-ball and toggle headless-safely (zero OS windows created).
	bf, err := e.s.TearOutSurface("setting:floating-ball")
	if err != nil {
		t.Fatalf("TearOutSurface(setting:floating-ball): %v", err)
	}
	bw, bh := cardSize(bf.id)
	bt := ui.NewTester(bf.view, float32(bw), float32(bh))
	settle(bt)
	wasBall := e.s.settings.get().Ball
	if err := bt.Click("显示桌面悬浮球"); err != nil {
		t.Fatalf("toggle floating ball inside floating card: %v", err)
	}
	settle(bt)
	if e.s.settings.get().Ball == wasBall {
		t.Fatalf("expected Ball setting toggled from %v", wasBall)
	}

	// 5. Tear out dynamic MCP server setting:mcp-figma-dev and switch exposure in floating card.
	mcpf, err := e.s.TearOutSurface("setting:mcp-figma-dev")
	if err != nil {
		t.Fatalf("TearOutSurface(setting:mcp-figma-dev): %v", err)
	}
	mcpt := ui.NewTester(mcpf.view, 380, 210)
	settle(mcpt)
	if err := mcpt.Click("figma-dev Hide · 隐藏"); err != nil {
		t.Fatalf("switch figma-dev exposure in floating card: %v (texts=%s)", err, strings.Join(mcpt.Texts(), " | "))
	}
	settle(mcpt)
	srvs, _ := e.s.mcpStore.List()
	foundHidden := false
	for _, srv := range srvs {
		if srv.Name == "figma-dev" && srv.EffectiveExposure() == "hidden" {
			foundHidden = true
		}
	}
	if !foundHidden {
		t.Fatalf("expected figma-dev exposure updated to hidden")
	}

	// ActiveTornOutSurfaces reports all 4 currently torn-out setting cards.
	active := e.s.ActiveTornOutSurfaces()
	if len(active) != 4 {
		t.Fatalf("expected 4 active torn-out surfaces, got %d (%+v)", len(active), active)
	}
}

func TestSurfaceProgrammaticSettingsAPIAndJSONBridge(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	e.s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	_ = e.s.mcpStore.Upsert(sysmgr.MCPServer{Name: "figma-dev", Command: "npx", Args: []string{"-y", "figma-mcp"}, Exposure: "direct"})

	// 1. SetSettingValue exercises real side effects across all setting types.
	if _, err := e.s.SetSettingValue("model-thinking", "deepseek-v4-pro:high"); err != nil {
		t.Fatalf("SetSettingValue(model-thinking): %v", err)
	}
	if st := e.s.settings.get(); st.Model != "deepseek-v4-pro" || st.Thinking != "high" {
		t.Fatalf("model/thinking not updated: %q / %q", st.Model, st.Thinking)
	}

	if _, err := e.s.SetSettingValue("theme-skin", "glass"); err != nil {
		t.Fatalf("SetSettingValue(theme-skin): %v", err)
	}
	if theme.Skin() != theme.SkinGlass || e.s.settings.get().Theme != theme.SkinGlass {
		t.Fatalf("theme side effect missed: skin=%q setting=%q", theme.Skin(), e.s.settings.get().Theme)
	}

	if _, err := e.s.SetSettingValue("language", "en"); err != nil {
		t.Fatalf("SetSettingValue(language): %v", err)
	}
	if e.s.uiChinese || e.s.settings.get().Language != LangEN {
		t.Fatalf("language side effect missed: uiChinese=%v lang=%q", e.s.uiChinese, e.s.settings.get().Language)
	}
	_, _ = e.s.SetSettingValue("language", "zh")

	e.s.sug.draftGhost = "stale ghost"
	if _, err := e.s.SetSettingValue("smart-suggest", false); err != nil {
		t.Fatalf("SetSettingValue(smart-suggest): %v", err)
	}
	if e.s.sug.draftGhost != "" {
		t.Fatalf("expected smart-suggest=false to clear draftGhost, got %q", e.s.sug.draftGhost)
	}

	if _, err := e.s.SetSettingValue("make-room", false); err != nil {
		t.Fatalf("SetSettingValue(make-room): %v", err)
	}
	if e.s.settings.get().MakeRoom {
		t.Fatalf("expected MakeRoom=false")
	}

	if _, err := e.s.SetSettingValue("floating-ball", false); err != nil {
		t.Fatalf("SetSettingValue(floating-ball): %v", err)
	}
	if e.s.settings.get().Ball {
		t.Fatalf("expected Ball=false")
	}

	if _, err := e.s.SetSettingValue("clip-record", false); err != nil {
		t.Fatalf("SetSettingValue(clip-record): %v", err)
	}
	if !e.s.settings.get().ClipPaused {
		t.Fatalf("expected clip-record=false to set ClipPaused=true")
	}

	if _, err := e.s.SetSettingValue("developer-mode", true); err != nil {
		t.Fatalf("SetSettingValue(developer-mode): %v", err)
	}
	if !e.s.settings.get().DeveloperMode {
		t.Fatalf("expected DeveloperMode=true")
	}

	if _, err := e.s.SetSettingValue("a2a-name", "星河助理"); err != nil {
		t.Fatalf("SetSettingValue(a2a-name): %v", err)
	}
	if got := e.s.settings.get().EffectiveAgentName(); got != "星河助理" {
		t.Fatalf("EffectiveAgentName = %q, want 星河助理", got)
	}

	keySnap, err := e.s.SetSettingValue("api-key", "sk-test-secret-9876")
	if err != nil {
		t.Fatalf("SetSettingValue(api-key): %v", err)
	}
	if e.s.settings.get().DeepSeekAPIKey != "sk-test-secret-9876" {
		t.Fatalf("DeepSeekAPIKey not saved")
	}
	if sVal, _ := keySnap.Value.(string); strings.Contains(sVal, "secret") || !strings.HasSuffix(sVal, "9876") {
		t.Fatalf("expected masked api-key snapshot, got %q", sVal)
	}

	if _, err := e.s.SetSettingValue("mcp-figma-dev", "codemode"); err != nil {
		t.Fatalf("SetSettingValue(mcp-figma-dev): %v", err)
	}

	// 2. JSON bridge helpers serialize cleanly.
	_, _ = e.s.TearOutSurface("inbox")

	var catSpecs []SurfaceSpec
	if err := json.Unmarshal(e.s.SurfaceCatalogJSON(), &catSpecs); err != nil || len(catSpecs) < 40 {
		t.Fatalf("SurfaceCatalogJSON unmarshal failed: len=%d err=%v", len(catSpecs), err)
	}

	var activeStatuses []SurfaceStatus
	if err := json.Unmarshal(e.s.ActiveSurfacesJSON(), &activeStatuses); err != nil || len(activeStatuses) != 1 || activeStatuses[0].ID != "inbox" {
		t.Fatalf("ActiveSurfacesJSON mismatch: %+v err=%v", activeStatuses, err)
	}

	var allSettings []SettingItemSnapshot
	if err := json.Unmarshal(e.s.SettingsSnapshotJSON(), &allSettings); err != nil || len(allSettings) < 22 {
		t.Fatalf("SettingsSnapshotJSON mismatch: len=%d err=%v", len(allSettings), err)
	}

	rawOne, ok := e.s.GetSettingJSON("setting:theme")
	if !ok {
		t.Fatalf("GetSettingJSON(setting:theme) returned false")
	}
	var oneSnap SettingItemSnapshot
	if err := json.Unmarshal(rawOne, &oneSnap); err != nil || oneSnap.ID != "theme-skin" || oneSnap.Value != theme.SkinGlass {
		t.Fatalf("GetSettingJSON mismatch: %+v err=%v", oneSnap, err)
	}

	rawUpdated, err := e.s.SetSettingAnyJSON("setting:auto_approve", false)
	if err != nil {
		t.Fatalf("SetSettingAnyJSON(auto_approve): %v", err)
	}
	var updSnap SettingItemSnapshot
	if err := json.Unmarshal(rawUpdated, &updSnap); err != nil || updSnap.ID != "auto-approve-local" || updSnap.Value != false {
		t.Fatalf("SetSettingAnyJSON mismatch: %+v err=%v", updSnap, err)
	}

	if _, err := e.s.SetSettingAnyJSON("setting:does-not-exist", true); err == nil {
		t.Fatalf("expected error for unknown setting")
	}
}

func TestDockFragmentToBoardResolvesEveryBuiltinIncludingCatalog(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())

	allDockable := []string{
		"builtin:catalog",
		"builtin:apps",
		"builtin:artifacts",
		"builtin:inbox",
		"calendar:view",
		"builtin:tasks",
		"builtin:ideas",
		"builtin:skills",
		"builtin:workspace",
		"builtin:settings",
		"builtin:permissions",
		"builtin:connectors",
		"builtin:mcp",
		"builtin:rules",
		"builtin:a2a",
		"todo:list",
		"note:list",
		"reminder:list",
		"timer:list",
		"clip:history",
		"snippet:list",
		"disk:analyzer",
	}
	for _, fragID := range allDockable {
		f := e.s.openFragment(fragID, nil, "test")
		if f == nil {
			t.Fatalf("openFragment(%q) returned nil", fragID)
		}
		if err := e.s.DockFragmentToBoard(f); err != nil {
			t.Fatalf("DockFragmentToBoard(%q) failed: %v", fragID, err)
		}
		if !e.s.IsConsoleVisible() {
			t.Fatalf("DockFragmentToBoard(%q) must open/show Board Console", fragID)
		}
		if fragID == "builtin:catalog" || fragID == "builtin:apps" {
			if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "apps" {
				t.Fatalf("expected %q to dock into 设置 → 应用, got view=%q tab=%q", fragID, e.s.console.view, viewsExt(e.s).settingsTab)
			}
		}
	}
}
