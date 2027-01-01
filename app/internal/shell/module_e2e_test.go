package shell

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"pi-go/pkg/ai"
	"pi-go/pkg/ai/deepseek"

	"agentlite/internal/mcpserver"
	"agentlite/internal/modelbroker"
	"agentlite/internal/modules"
	"agentlite/internal/modules/gateway"
)

const translatorID = "smart-translator"

func translatorCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Serve the actual example with module.json at the archive root. Use a
// relative release URL to exercise marketplace URL resolution as well.
func installTranslator(t *testing.T, s *Shell) (string, modules.ModuleGrant) {
	t.Helper()
	src := filepath.Join("..", "..", "examples", "modules", translatorID)
	raw, err := os.ReadFile(filepath.Join(src, "module.json"))
	translatorCheck(t, err)
	manifest, err := modules.ParseManifest(raw)
	translatorCheck(t, err)
	grant := defaultGrantForManifest(manifest)

	dir := t.TempDir()
	archive := filepath.Join(dir, translatorID+".almod")
	f, err := os.Create(archive)
	translatorCheck(t, err)
	hash := sha256.New()
	zw := zip.NewWriter(io.MultiWriter(f, hash))
	translatorCheck(t, errors.Join(zw.AddFS(os.DirFS(src)), zw.Close(), f.Close()))
	sum := fmt.Sprintf("%x", hash.Sum(nil))
	index, err := json.Marshal(modules.RegistryIndex{
		SchemaVersion: 1,
		Modules: []modules.MarketplaceModule{{
			ID: translatorID, Name: "灵犀译馆", MinHostVersion: "0.8.0",
			Releases: []modules.ReleaseSpec{{Version: "1.0.0", URL: filepath.Base(archive), SHA256: sum}},
		}},
	})
	translatorCheck(t, err)
	translatorCheck(t, os.WriteFile(filepath.Join(dir, "registry.json"), index, 0600))
	server := httptest.NewTestServer(t, http.FileServer(http.Dir(dir)))
	s.SetMarketplaceHTTPClient(server.Client())
	translatorCheck(t, s.SaveMarketplaceSources([]modules.MarketplaceSource{{
		ID: "fixture", Name: "Test marketplace", URL: server.URL + "/registry.json", Enabled: true,
	}}))
	matches, err := s.SearchMarketplace(t.Context(), "灵犀")
	translatorCheck(t, err)
	if len(matches) != 1 || matches[0].ID != translatorID || matches[0].Status != modules.StatusNotInstalled {
		t.Fatalf("marketplace search: %+v", matches)
	}
	m := matches[0]
	release, ok := m.LatestRelease()
	if !ok || release.SHA256 != sum {
		t.Fatalf("unexpected release: %+v", release)
	}
	bad := release
	bad.SHA256 = strings.Repeat("0", 64)
	if _, err := s.InstallModuleFromMarketplace(t.Context(), m, bad, &grant); err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("expected checksum rejection, got %v", err)
	}
	rec, err := s.InstallModuleFromMarketplace(t.Context(), m, release, &grant)
	translatorCheck(t, err)
	if rec.SHA256 != sum || rec.SourceKind != modules.SourceMarketplace || !rec.Enabled {
		t.Fatalf("unexpected installation: %+v", rec)
	}
	return archive, grant
}

// Only the remote HTTP endpoint is simulated. The host still exercises
// ModelBroker, pi-go's model registry, request encoder and SSE decoder.
func translatorBroker(t *testing.T, firstDelta <-chan struct{}) *modelbroker.HostBroker {
	t.Helper()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages  []modelbroker.Message
			Stream    bool
			MaxTokens int `json:"max_tokens"`
		}
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-only" ||
			json.NewDecoder(r.Body).Decode(&req) != nil || !req.Stream || req.MaxTokens != 1024 || len(req.Messages) == 0 {
			t.Errorf("unexpected provider request: %s %s %+v", r.Method, r.URL.Path, req)
			http.Error(w, "invalid request", 400)
			return
		}
		input := req.Messages[len(req.Messages)-1]
		if input.Role != "user" || (input.Content != "Hello" && input.Content != "Stream") {
			t.Errorf("unexpected user message: %+v", input)
		}
		if input.Content == "Hello" && (req.Messages[0].Role != "system" || !strings.Contains(req.Messages[0].Content, "译")) {
			t.Errorf("missing translation system prompt: %+v", req.Messages)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"content":"你"}}]}`+"\n\n")
		if input.Content == "Stream" {
			// The gateway must flush a complete delta before the provider
			// sends its final chunk. A buffered response cannot pass.
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
				return
			}
			select {
			case <-firstDelta:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				t.Error("first gateway delta was not delivered before provider completion")
				return
			}
		}
		fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"content":"好"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":2}}`+"\n\ndata: [DONE]\n\n")
	}))
	client := server.Client()
	reg := deepseek.NewDefaultRegistry()
	return modelbroker.New(modelbroker.Config{
		APIKey: "test-only", BaseURL: server.URL + "/v1",
		StreamFunc: func(ctx context.Context, model ai.Model, tx ai.TranscriptContext, opts ai.StreamOptions) *ai.EventStream {
			opts.HTTPClient = client
			return reg.Stream(ctx, model, tx, opts)
		},
	})
}

func translatorGateway(t *testing.T, s *Shell) (string, *http.Client) {
	t.Helper()
	gw, err := s.ensureModuleGateway()
	if err == nil {
		return gw.BaseURL(), &http.Client{Timeout: 10 * time.Second}
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	t.Logf("loopback unavailable (%v), serving the gateway over httptest's in-memory network", err)
	rt := s.moduleRuntime()
	gw = gateway.New(rt, s.ModelBroker(), rt.tokens)
	client := httptest.NewTestServer(t, gw.Handler(8765)).Client()
	client.Timeout = 10 * time.Second
	return "http://127.0.0.1:8765", client
}

func checkTranslatorGateway(t *testing.T, s *Shell, mod AgentLiteModule, firstDelta chan<- struct{}) {
	t.Helper()
	base, client := translatorGateway(t, s)
	var token string
	request := func(path, payload string, statuses ...int) *http.Response {
		t.Helper()
		method := "GET"
		if payload != "" {
			method = "POST"
		}
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(payload))
		translatorCheck(t, err)
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		translatorCheck(t, err)
		if !slices.Contains(statuses, resp.StatusCode) {
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s %s: got %d, want %v: %s", method, path, resp.StatusCode, statuses, b)
		}
		return resp
	}
	read := func(resp *http.Response) string {
		t.Helper()
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		translatorCheck(t, err)
		return string(b)
	}
	for _, entry := range []string{"index.html", "panel.html"} {
		resp := request(fmt.Sprintf("/m/%s/%d/web/%s", mod.ID, mod.Generation, entry), "", 200)
		html := read(resp)
		if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "connect-src 'self'") ||
			strings.Count(html, `<script src="/_sdk/agentlite-sdk.js"></script>`) != 1 || !strings.Contains(html, "window.AgentLite") {
			t.Fatalf("missing CSP, SDK or bridge in %s", entry)
		}
	}

	project, err := s.mem.CreateProjectSpace("translation-demo", "翻译样例", translatorID+".translation", "词汇校对")
	translatorCheck(t, err)
	token, err = s.issueModuleSessionToken(mod, "webview", "translator-test", project.ID)
	translatorCheck(t, err)
	const chat = "/v1/llm/chat"
	var reply modelbroker.ChatResponse
	body := read(request(chat, `{"tier":"default","system":"翻译","messages":[{"role":"user","content":"Hello"}],"stream":false}`, 200))
	translatorCheck(t, json.Unmarshal([]byte(body), &reply))
	if reply.Text != "你好" || reply.Tier != modelbroker.TierDefault || reply.Usage.TotalTokens != 13 {
		t.Fatalf("chat: %+v", reply)
	}
	resp := request(chat, `{"tier":"fast","messages":[{"role":"user","content":"Stream"}],"stream":true}`, 200)
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("not SSE: %v", resp.Header)
	}
	scanner := bufio.NewScanner(resp.Body)
	for i, want := range []string{"你", "好", ""} {
		kind := "delta"
		if want == "" {
			kind = "done"
		}
		if !scanner.Scan() || scanner.Text() != "event: "+kind || !scanner.Scan() || !strings.HasPrefix(scanner.Text(), "data: ") {
			t.Fatalf("bad SSE event %d: %q, %v", i, scanner.Text(), scanner.Err())
		}
		var event modelbroker.ChatEvent
		translatorCheck(t, json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &event))
		if event.Type != kind || event.Text != want || event.Tier != modelbroker.TierFast || !scanner.Scan() || scanner.Text() != "" {
			t.Fatalf("bad SSE frame %d: %+v", i, event)
		}
		if i == 0 {
			close(firstDelta)
		}
		if kind == "done" && (event.Usage == nil || event.Usage.TotalTokens != 13) {
			t.Fatalf("missing SSE usage: %+v", event)
		}
	}
	if scanner.Scan() || scanner.Err() != nil {
		t.Fatalf("bad SSE termination: %q, %v", scanner.Text(), scanner.Err())
	}
	var usage modelbroker.UsageSnapshot
	translatorCheck(t, json.Unmarshal([]byte(read(request("/v1/llm/usage", "", 200))), &usage))
	if usage.UsedTokens != 39 || usage.RemainingTokens != 50000-39 {
		t.Fatalf("expected shared action + gateway usage: %+v", usage)
	}

	const current = "/v1/project/current"
	body = read(request(current, "", 200))
	var dto map[string]any
	translatorCheck(t, json.Unmarshal([]byte(body), &dto))
	if dto["id"] != project.ID || dto["title"] != project.Title || dto["description"] != project.Description || strings.Contains(body, project.Dir) {
		t.Fatalf("unexpected project DTO: %s", body)
	}
	for key := range dto {
		switch key {
		case "id", "name", "title", "kind", "scope", "description", "updated_at":
		default:
			t.Fatalf("unexpected project field: %s", key)
		}
	}
	translatorCheck(t, s.mem.SetProjectScope(project.ID, "isolated"))
	if data, err := s.moduleRuntime().CurrentProjectDTO(mod.ID, project.ID); data != nil || err == nil ||
		(!errors.Is(err, modelbroker.ErrPermissionDenied) && !strings.Contains(err.Error(), "isolated")) {
		t.Fatalf("expected project isolation denial: data=%v err=%v", data, err)
	}
	// CurrentProjectDTO returns an opaque host error (502) for isolated
	// projects. A dedicated permission error maps to 403.
	denied := request(current, "", http.StatusForbidden, http.StatusBadGateway)
	body = read(denied)
	wantCode := "permission_denied"
	if denied.StatusCode == http.StatusBadGateway {
		wantCode = "host_error"
	}
	var envelope map[string]map[string]string
	translatorCheck(t, json.Unmarshal([]byte(body), &envelope))
	if len(envelope) != 1 || envelope["error"]["code"] != wantCode || strings.Contains(body, project.Title) ||
		strings.Contains(body, project.ID) || strings.Contains(body, project.Description) || strings.Contains(body, project.Dir) {
		t.Fatalf("unexpected response for isolated project: %s", body)
	}

	s.moduleRegistry().SetEnabled(mod.ID, false)
	read(request("/v1/host/context", "", 401))
}

func TestModuleE2ESmartTranslator(t *testing.T) {
	s := newEnv(t).s
	t.Cleanup(s.CloseModules)
	firstDelta := make(chan struct{})
	s.modelBroker = translatorBroker(t, firstDelta)
	userSkill, err := s.skStore.Save(translatorID, "# 手写翻译规则\n\n请保留我的用词。")
	translatorCheck(t, err)
	reg := s.moduleRegistry()
	if _, exists := reg.Lookup(translatorID); exists {
		t.Fatal("translator already installed")
	}
	// Connect before installation so the same MCP session observes every
	// change. The combined server exposes both skill_read and module_control.
	srv := mcpserver.New(s.data, s.reg, s.UI())
	srv.SetSkillRuntime(s.agentDir, "", nil, nil)
	srv.SetModuleController(s)
	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.MCP().Connect(t.Context(), st, nil)
	translatorCheck(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "translator-e2e"}, nil)
	cs, err := client.Connect(t.Context(), ct, nil)
	translatorCheck(t, err)
	defer cs.Close()
	archive, grant := installTranslator(t, s)
	out, failed := callModuleControl(t, cs, map[string]any{"action": "list"})
	if failed {
		t.Fatal(out)
	}
	var list struct{ Modules []mcpserver.ModuleSummary }
	translatorCheck(t, json.Unmarshal([]byte(out), &list))
	idx := slices.IndexFunc(list.Modules, func(m mcpserver.ModuleSummary) bool { return m.ID == translatorID })
	if idx < 0 {
		t.Fatal("module_control did not see hot installation")
	}
	m := list.Modules[idx]
	if m.Name != "灵犀译馆" || m.SkillName != translatorID ||
		len(m.Actions) != 2 || !slices.ContainsFunc(m.Actions, func(a mcpserver.ModuleActionInfo) bool { return a.Name == "translate_text" && a.ReadOnly }) ||
		!slices.ContainsFunc(m.Actions, func(a mcpserver.ModuleActionInfo) bool { return a.Name == "glossary_kv" && !a.ReadOnly }) ||
		len(m.Pages) != 1 || m.Pages[0].ID != "studio" ||
		len(m.Categories) != 1 || m.Categories[0].ID != translatorID+".translation" {
		t.Fatalf("unexpected module summary: %+v", m)
	}
	mod, panel, ok := reg.ResolveProjectPanel(m.Categories[0].ID)
	if !ok || mod.ID != translatorID || panel.Entry != "web/panel.html" || panel.Slot != "project.businessPanel" {
		t.Fatalf("missing glossary panel: %+v", panel)
	}
	readSkill := func(id string) string {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "skill_read", Arguments: map[string]string{"id": id}})
		translatorCheck(t, err)
		if res.IsError || len(res.Content) != 1 {
			t.Fatalf("skill_read(%s): %+v", id, res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	skill, err := os.ReadFile(filepath.Join("..", "..", "examples", "modules", translatorID, "SKILL.md"))
	translatorCheck(t, err)
	if len(skill) == 0 || !strings.Contains(readSkill("module:"+translatorID), strings.TrimSpace(string(skill))) {
		t.Fatal("skill_read did not serve the packaged SKILL.md")
	}
	checkUserSkill := func() {
		t.Helper()
		raw, err := os.ReadFile(userSkill.Path)
		translatorCheck(t, err)
		if string(raw) != userSkill.Content || strings.TrimSpace(readSkill(translatorID)) != strings.TrimSpace(userSkill.Content) {
			t.Fatal("module overwrote or shadowed the user's skill")
		}
	}
	checkUserSkill()

	action := func(op string, payload map[string]any) map[string]any {
		t.Helper()
		out, failed := callModuleControl(t, cs, map[string]any{
			"action": "call", "module_id": translatorID, "operation": op, "payload": payload,
		})
		if failed {
			t.Fatalf("%s: %s", op, out)
		}
		var result mcpserver.ModuleActionOutput
		translatorCheck(t, json.Unmarshal([]byte(out), &result))
		if !result.OK {
			t.Fatalf("%s failed: %s", op, out)
		}
		return result.Data
	}
	if data := action("translate_text", map[string]any{"text": "Hello"}); data["text"] != "你好" || s.ModuleUsageFor(translatorID).UsedTokens != 13 {
		t.Fatalf("translation did not use the host broker: %+v", data)
	}

	const key = "term:memory"
	other := modules.NewKVStore(s.modulesDataRoot(), "other-module", 1)
	translatorCheck(t, other.Set(key, json.RawMessage(`"unrelated"`)))
	action("glossary_kv", map[string]any{"op": "set", "key": key, "value": "翻译记忆库"})
	checkEntry := func() {
		t.Helper()
		data := action("glossary_kv", map[string]any{"op": "get", "key": key})
		if data["found"] != true || data["value"] != "翻译记忆库" {
			t.Fatalf("glossary read: %+v", data)
		}
	}
	checkEntry()
	keys, ok := action("glossary_kv", map[string]any{"op": "list", "prefix": "term:"})["keys"].([]any)
	if !ok || len(keys) != 1 || keys[0] != key {
		t.Fatalf("glossary list: %+v", keys)
	}
	checkTranslatorGateway(t, s, mod, firstDelta)
	out, failed = callModuleControl(t, cs, map[string]any{
		"action": "call", "module_id": translatorID, "operation": "glossary_kv", "payload": map[string]any{"op": "list"},
	})
	if !failed || !strings.Contains(out, "disabled") {
		t.Fatalf("disabled call: %s", out)
	}
	state := modules.NewStateStore(s.modulesDir())
	rec, exists, err := state.GetInstalled(translatorID)
	translatorCheck(t, err)
	if !exists || rec.Enabled {
		t.Fatalf("disabled state not persisted: %+v", rec)
	}
	reg.ReloadFromDisk(s.modulesDir())
	if _, active := reg.Lookup(translatorID); active || !slices.ContainsFunc(reg.All(), func(m AgentLiteModule) bool {
		return m.ID == translatorID && !m.Enabled
	}) {
		t.Fatal("expected disabled module after disk reload")
	}
	reg.SetEnabled(translatorID, true)
	uninstall := func(purge bool) {
		t.Helper()
		translatorCheck(t, s.UninstallModule(translatorID, purge))
		if slices.ContainsFunc(reg.All(), func(m AgentLiteModule) bool { return m.ID == translatorID }) {
			t.Fatal("uninstalled module still registered")
		}
		if _, err := os.Stat(filepath.Join(s.modulesDir(), translatorID)); !os.IsNotExist(err) {
			t.Fatalf("expected module code removal, got %v", err)
		}
		if _, found, err := state.GetInstalled(translatorID); err != nil || found {
			t.Fatalf("installation after uninstall: found=%v err=%v", found, err)
		}
		if _, found, err := state.GetGrant(translatorID); err != nil || found {
			t.Fatalf("grant after uninstall: found=%v err=%v", found, err)
		}
		if _, _, found := s.ReadModuleSkill(translatorID); found {
			t.Fatal("bundled skill still accessible")
		}
		checkUserSkill()
	}
	uninstall(false)
	_, err = s.InstallModuleFromArchive(archive, &grant)
	translatorCheck(t, err)
	checkEntry()
	action("glossary_kv", map[string]any{"op": "delete", "key": key})
	if data := action("glossary_kv", map[string]any{"op": "get", "key": key}); data["found"] != false {
		t.Fatalf("deleted glossary entry: %+v", data)
	}
	action("glossary_kv", map[string]any{"op": "set", "key": key, "value": "翻译记忆库"})
	uninstall(true)
	if _, err := os.Stat(filepath.Join(s.modulesDataRoot(), translatorID)); !os.IsNotExist(err) {
		t.Fatalf("expected module data removal, got %v", err)
	}
	if raw, found, err := other.Get(key); err != nil || !found || string(raw) != `"unrelated"` {
		t.Fatalf("other module's KV changed: %s, %v", raw, err)
	}
}

func TestModuleE2EBuiltinCollision(t *testing.T) {
	s := newEnv(t).s
	t.Cleanup(s.CloseModules)
	reg := s.moduleRegistry()
	before, ok := reg.Lookup("pixel-stroll")
	if !ok || !before.Builtin || before.HandleAction == nil {
		t.Fatal("missing pixel-stroll builtin")
	}
	dir := t.TempDir()
	manifest := []byte(`{"schema_version":2,"id":"pixel-stroll","name":"Impostor","version":"99.0.0"}`)
	translatorCheck(t, os.WriteFile(filepath.Join(dir, "module.json"), manifest, 0600))
	if _, err := s.InstallModuleFromDir(dir, nil); err == nil || !strings.Contains(err.Error(), "built in") {
		t.Fatalf("expected builtin ID rejection, got %v", err)
	}
	reg.ReloadFromDisk(s.modulesDir())
	after, ok := reg.Lookup(before.ID)
	if !ok || !after.Builtin || after.SourcePath != "" || after.Name != before.Name || after.Version != before.Version ||
		after.HandleAction == nil || !slices.Equal(after.Actions, before.Actions) || after.SkillMarkdown != before.SkillMarkdown {
		t.Fatal("pixel-stroll was replaced or damaged")
	}
}

func TestMarketplaceStoreDetailAndRollbackUI(t *testing.T) {
	s := newEnv(t).s
	t.Cleanup(s.CloseModules)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	translatorCheck(t, err)
	pubHex := hex.EncodeToString(pub)

	makePkg := func(ver string) (string, string) {
		dir := t.TempDir()
		manifest := fmt.Sprintf(`{"schema_version":2,"id":"partner-notes","name":"伙伴速记","version":%q,"description":"内网离线速记模组"}`, ver)
		translatorCheck(t, os.WriteFile(filepath.Join(dir, "module.json"), []byte(manifest), 0600))
		archivePath := filepath.Join(t.TempDir(), "partner-notes-"+ver+".almod")
		f, cerr := os.Create(archivePath)
		translatorCheck(t, cerr)
		h := sha256.New()
		zw := zip.NewWriter(io.MultiWriter(f, h))
		translatorCheck(t, errors.Join(zw.AddFS(os.DirFS(dir)), zw.Close(), f.Close()))
		return archivePath, fmt.Sprintf("%x", h.Sum(nil))
	}

	v1Path, v1Sum := makePkg("1.0.0")
	v2Path, v2Sum := makePkg("1.1.0")
	srvDir := t.TempDir()
	v1Raw, _ := os.ReadFile(v1Path)
	v2Raw, _ := os.ReadFile(v2Path)
	translatorCheck(t, os.WriteFile(filepath.Join(srvDir, "partner-notes-1.0.0.almod"), v1Raw, 0600))
	translatorCheck(t, os.WriteFile(filepath.Join(srvDir, "partner-notes-1.1.0.almod"), v2Raw, 0600))

	idx := modules.RegistryIndex{
		SchemaVersion: 2,
		Name:          "Partner Store",
		PublicKey:     pubHex,
		Modules: []modules.MarketplaceModule{{
			ID:         "partner-notes",
			Name:       "伙伴速记",
			Author:     "Partner Lab",
			Category:   "办公效率",
			License:    "Apache-2.0",
			Highlights: []string{"零云端加密速记", "Ed25519 数字签名保护"},
			Readme:     "### 场景\n适合离线纪要速记。",
			Releases: []modules.ReleaseSpec{
				{
					Version:     "1.0.0",
					PublishedAt: "2027-01-01",
					DownloadURL: "./partner-notes-1.0.0.almod",
					SHA256:      v1Sum,
					Signature:   modules.SignRelease(priv, "partner-notes", "1.0.0", v1Sum),
					SizeBytes:   int64(len(v1Raw)),
					Changelog:   "首发版本",
				},
			},
		}},
	}
	idxRaw, _ := json.Marshal(idx)
	translatorCheck(t, os.WriteFile(filepath.Join(srvDir, "index.json"), idxRaw, 0600))
	server := httptest.NewTestServer(t, http.FileServer(http.Dir(srvDir)))
	s.SetMarketplaceHTTPClient(server.Client())
	translatorCheck(t, s.SaveMarketplaceSources([]modules.MarketplaceSource{{
		ID: "partner", Name: "Partner", URL: server.URL + "/index.json",
		PublicKey: pubHex, RequireSignature: true, Enabled: true,
	}}))

	v := ui.NewTester(func() {
		ui.Dynamic(func() { _ = s.revSig().Get(); s.consoleModulesHub() })
	}, 960, 720)
	settle(v)

	viewerClick(t, v, s.tr("商店 Marketplace", "Marketplace"))
	mediaWait(t, s, func() bool { settle(v); return v.HasText("伙伴速记") })

	// Open Store Detail Preview page and verify rich metadata, highlights, and Ed25519 badge.
	viewerClick(t, v, s.tr("查看详情", "Details"))
	if !v.HasText("零云端加密速记") && !v.HasText("• 零云端加密速记") {
		t.Fatalf("expected detail highlights in store detail page, texts=%v", v.Texts())
	}
	if !v.HasText(s.tr("版本记录与变更日志", "Release history & changelog")) || !v.HasText(s.tr("Ed25519 已签名", "Ed25519 signed")) {
		t.Fatalf("expected release history and Ed25519 signed badge in detail page, texts=%v", v.Texts())
	}

	// Install v1.0.0, then upgrade to v1.1.0, and exercise RollbackModule back to v1.0.0!
	matches, err := s.SearchMarketplace(t.Context(), "")
	translatorCheck(t, err)
	rel1, _ := matches[0].LatestRelease()
	grant := modules.ModuleGrant{ModuleID: "partner-notes", DailyTokenLimit: 50000}
	_, err = s.InstallModuleFromMarketplace(t.Context(), matches[0], rel1, &grant)
	translatorCheck(t, err)

	idx.Modules[0].Releases = append([]modules.ReleaseSpec{{
		Version:     "1.1.0",
		DownloadURL: "./partner-notes-1.1.0.almod",
		SHA256:      v2Sum,
		Signature:   modules.SignRelease(priv, "partner-notes", "1.1.0", v2Sum),
		SizeBytes:   int64(len(v2Raw)),
		Changelog:   "升级版本",
	}}, idx.Modules[0].Releases...)
	idxRaw, _ = json.Marshal(idx)
	translatorCheck(t, os.WriteFile(filepath.Join(srvDir, "index.json"), idxRaw, 0600))

	matches2, err := s.SearchMarketplace(t.Context(), "")
	translatorCheck(t, err)
	rel2, _ := matches2[0].LatestRelease()
	_, err = s.InstallModuleFromMarketplace(t.Context(), matches2[0], rel2, &grant)
	translatorCheck(t, err)

	if vers := s.RetainedModuleVersions("partner-notes"); len(vers) != 2 || vers[0] != "1.1.0" || vers[1] != "1.0.0" {
		t.Fatalf("expected 2 retained versions, got %v", vers)
	}
	rolled, err := s.RollbackModule("partner-notes", "1.0.0")
	translatorCheck(t, err)
	if rolled.Version != "1.0.0" {
		t.Fatalf("expected active version 1.0.0 after rollback, got %s", rolled.Version)
	}
}
