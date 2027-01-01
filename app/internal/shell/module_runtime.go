package shell

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"

	"agentlite/internal/agent"
	"agentlite/internal/control"
	"agentlite/internal/lanhub"
	"agentlite/internal/modelbroker"
	"agentlite/internal/modules"
	"agentlite/internal/modules/gateway"
	"agentlite/internal/modules/supervisor"
	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
	"path/filepath"
	"regexp"
)

var gatewayStorageKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.:-]{0,255}$`)

const legacyKVMigrationMarker = "_migrated_legacy_kv_json"

type moduleRuntime struct {
	mu          sync.Mutex
	s           *Shell
	state       *modules.StateStore
	installer   *modules.Installer
	marketplace *modules.MarketplaceClient
	tokens        *gateway.TokenManager
	gw            *gateway.Gateway
	gwStarted     bool
	lan           *lanhub.Hub
	sup           *supervisor.Supervisor
	sidecarTokens map[string]string
	kvMu          sync.Mutex
	kvStores      map[string]*modules.KVStore
	blobStores    map[string]*modules.BlobStore
}

func (s *Shell) moduleRuntime() *moduleRuntime {
	if s == nil {
		return nil
	}
	s.modRTMu.Lock()
	defer s.modRTMu.Unlock()
	if s.modRT != nil {
		return s.modRT
	}
	modDir := s.modulesDir()
	dataRoot := s.modulesDataRoot()
	st := modules.NewStateStore(modDir)
	inst := modules.NewInstaller(modDir, dataRoot, control.AppVersion, s.builtinModuleIDSet(), st)
	mp := modules.NewMarketplaceClient(inst)
	tokens := gateway.NewTokenManager()
	rt := &moduleRuntime{
		s:             s,
		state:         st,
		installer:     inst,
		marketplace:   mp,
		tokens:        tokens,
		lan:           lanhub.NewHub(),
		sup:           supervisor.New(supervisor.SupervisorConfig{}),
		sidecarTokens: map[string]string{},
		kvStores:      map[string]*modules.KVStore{},
		blobStores:    map[string]*modules.BlobStore{},
	}
	s.modRT = rt
	return rt
}

// LANHub returns the shared pure-Go LAN Realtime & Collaboration Hub for this Shell.
func (s *Shell) LANHub() *lanhub.Hub {
	rt := s.moduleRuntime()
	if rt == nil {
		return nil
	}
	return rt.lan
}

func (s *Shell) ensureModuleGateway() (*gateway.Gateway, error) {
	rt := s.moduleRuntime()
	if rt == nil {
		return nil, fmt.Errorf("module runtime unavailable")
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.gw != nil && rt.gwStarted {
		return rt.gw, nil
	}
	gw := gateway.New(rt, s.ModelBroker(), rt.tokens)
	gw.SetLANHub(rt.lan)
	if err := gw.Start(); err != nil {
		return nil, err
	}
	rt.gw = gw
	rt.gwStarted = true
	return gw, nil
}

// CloseModules tears down the local module Gateway, revokes all active session
// tokens, cancels in-flight LLM streams, and releases embedded WebViews.
func (s *Shell) CloseModules() {
	if s == nil {
		return
	}
	s.closeArtifactStudio()
	s.closeStrictOffice()
	s.closeArtifactBuilder()
	s.closeReadex()
	s.closeLoops()
	s.pixelStrollLeaveRoom()
	s.koiPondLeaveRoom()
	s.closeAppKit()
	s.closeAllModuleWebViews()
	s.modRTMu.Lock()
	rt := s.modRT
	s.modRTMu.Unlock()
	if rt == nil {
		return
	}
	rt.mu.Lock()
	gw := rt.gw
	rt.gw = nil
	rt.gwStarted = false
	lan := rt.lan
	sup := rt.sup
	rt.sidecarTokens = map[string]string{}
	rt.mu.Unlock()
	if lan != nil {
		_ = lan.Close()
	}
	if sup != nil {
		_ = sup.StopAll()
	}
	if rt.tokens != nil {
		for _, m := range s.moduleRegistry().All() {
			rt.tokens.RevokeModule(m.ID)
		}
	}
	if gw != nil {
		_ = gw.Close()
	}
}

func (rt *moduleRuntime) kvFor(modID string) *modules.KVStore {
	rt.kvMu.Lock()
	defer rt.kvMu.Unlock()
	if kv, ok := rt.kvStores[modID]; ok {
		return kv
	}
	maxMB := 10
	if mod, ok := rt.s.moduleRegistry().Lookup(modID); ok && mod.Permissions.Storage.MaxMB > 0 {
		maxMB = mod.Permissions.Storage.MaxMB
	}
	kv := modules.NewKVStore(rt.s.modulesDataRoot(), modID, maxMB)
	rt.kvStores[modID] = kv
	return kv
}

// ---------- gateway.HostHooks implementation ----------

func (rt *moduleRuntime) ResolveStaticDir(moduleID string) (string, uint64, bool) {
	mod, ok := rt.s.moduleRegistry().Lookup(moduleID)
	if !ok || strings.TrimSpace(mod.SourcePath) == "" {
		return "", 0, false
	}
	gen := mod.Generation
	if gen == 0 {
		gen = 1
	}
	return mod.SourcePath, gen, true
}

func colorToHex(c style.Color, dark bool) string {
	if l, d, ok := c.Pair(); ok {
		if dark {
			c = d
		} else {
			c = l
		}
	}
	srgb := c.SRGB()
	return fmt.Sprintf("#%02x%02x%02x", srgb.R, srgb.G, srgb.B)
}

func (rt *moduleRuntime) ThemeSnapshot(moduleID string) map[string]any {
	lk := curLook()
	acc := rt.s.consoleAccent()
	if mod, ok := rt.s.moduleRegistry().Lookup(moduleID); ok {
		if seed := rt.s.moduleSeed(mod); seed != "" {
			acc = theme.Resolve(theme.LookCtx{Seed: seed}).Accent
		}
	}
	dark := theme.IsDark()
	mode := "light"
	if dark {
		mode = "dark"
	}
	lang := "en"
	if rt.s.uiChinese {
		lang = "zh"
	}
	return map[string]any{
		"skin":            theme.Skin(),
		"mode":            mode,
		"lang":            lang,
		"canvas":          colorToHex(lk.Canvas, dark),
		"surface":         colorToHex(theme.Surface, dark),
		"surfaceLowest":   colorToHex(theme.SurfaceLowest, dark),
		"surfaceVariant":  colorToHex(theme.SurfaceContainer, dark),
		"card":            colorToHex(theme.Paper2, dark),
		"ink":             colorToHex(theme.Ink, dark),
		"ink2":            colorToHex(theme.Ink2, dark),
		"ink3":            colorToHex(theme.Ink3, dark),
		"accent":          colorToHex(acc.Primary, dark),
		"accentContainer": colorToHex(acc.Container, dark),
		"onAccent":        colorToHex(acc.OnPrimary, dark),
		"onContainer":     colorToHex(acc.OnContainer, dark),
		"border":          colorToHex(theme.Line, dark),
		"ok":              colorToHex(theme.OkFg, dark),
		"warn":            colorToHex(theme.WaitFg, dark),
		"err":             colorToHex(theme.ErrFg, dark),
	}
}

func (rt *moduleRuntime) InvokeAction(ctx context.Context, moduleID, action string, payload map[string]any) (any, error) {
	res, err := rt.s.InvokeModuleAction(ctx, moduleID, action, payload)
	if err != nil {
		return nil, err
	}
	rt.s.runOnUI(func() { rt.s.invalidate() })
	return res, nil
}

func (rt *moduleRuntime) moduleMaxMB(modID string) int {
	maxMB := modules.DefaultKVMaxMB
	if rt != nil && rt.s != nil {
		if mod, ok := rt.s.moduleRegistry().Lookup(modID); ok && mod.Permissions.Storage.MaxMB > 0 {
			maxMB = mod.Permissions.Storage.MaxMB
		}
	}
	return maxMB
}

// appStorageFor returns the unified AppKit pbhost SQLite storage for modID
// (migrating any legacy modules_data/<id>/kv.json once on first touch), or nil
// when running without a backing pbhost directory.
func (rt *moduleRuntime) appStorageFor(modID string) *appkit.AppStorage {
	if rt == nil || rt.s == nil || strings.TrimSpace(modID) == "" {
		return nil
	}
	ak := getShellAppKitState(rt.s)
	if ak == nil || ak.container == nil || ak.container.Host() == nil {
		return nil
	}
	st := ak.container.Storage(modID)
	if st == nil || st.Host() == nil {
		return nil
	}
	if dataRoot := rt.s.modulesDataRoot(); dataRoot != "" {
		kvPath := filepath.Join(dataRoot, modID, "kv.json")
		_, _ = st.MigrateLegacyKVFile(context.Background(), kvPath)
	}
	return st
}

func validateGatewayStorageKey(key string) error {
	if !gatewayStorageKeyPattern.MatchString(key) || strings.Contains(key, "..") || key == legacyKVMigrationMarker {
		return fmt.Errorf("invalid storage key %q", key)
	}
	return nil
}

func (rt *moduleRuntime) KVGet(moduleID, key string) (json.RawMessage, bool, error) {
	if err := validateGatewayStorageKey(key); err != nil {
		return nil, false, err
	}
	if st := rt.appStorageFor(moduleID); st != nil {
		return st.KVGet(context.Background(), key)
	}
	return rt.kvFor(moduleID).Get(key)
}

func (rt *moduleRuntime) KVSet(moduleID, key string, value json.RawMessage) error {
	if err := validateGatewayStorageKey(key); err != nil {
		return err
	}
	if len(value) == 0 || len(value) > modules.MaxKVValueBytes || !json.Valid(value) {
		return fmt.Errorf("storage value must be valid JSON up to %d bytes", modules.MaxKVValueBytes)
	}
	if st := rt.appStorageFor(moduleID); st != nil {
		ctx := context.Background()
		maxBytes := int64(rt.moduleMaxMB(moduleID)) * (1 << 20)
		used, err := st.Host().KVTableBytes(ctx, st.KVTableName())
		if err != nil {
			return err
		}
		prevLen := int64(0)
		if prev, ok, _ := st.KVGet(ctx, key); ok {
			prevLen = int64(len(key) + len(prev) + 6)
		}
		nextTotal := used - prevLen + int64(len(key)+len(value)+6)
		if nextTotal >= maxBytes {
			return fmt.Errorf("module storage quota of %d MiB exceeded", rt.moduleMaxMB(moduleID))
		}
		// Ensure the module's data directory exists when writing so uninstall(purge=true)
		// directory lifecycle expectations stay consistent across legacy and SQLite backends.
		if dataRoot := rt.s.modulesDataRoot(); dataRoot != "" {
			_ = os.MkdirAll(filepath.Join(dataRoot, moduleID), 0o700)
		}
		return st.KVSet(ctx, key, value)
	}
	return rt.kvFor(moduleID).Set(key, value)
}

func (rt *moduleRuntime) KVDelete(moduleID, key string) error {
	if err := validateGatewayStorageKey(key); err != nil {
		return err
	}
	if st := rt.appStorageFor(moduleID); st != nil {
		return st.KVDelete(context.Background(), key)
	}
	return rt.kvFor(moduleID).Delete(key)
}

func (rt *moduleRuntime) KVList(moduleID, prefix string) ([]string, error) {
	if st := rt.appStorageFor(moduleID); st != nil {
		keys, err := st.KVList(context.Background(), prefix)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(keys))
		for _, k := range keys {
			if k == legacyKVMigrationMarker {
				continue
			}
			out = append(out, k)
		}
		return out, nil
	}
	return rt.kvFor(moduleID).List(prefix)
}

func (rt *moduleRuntime) CurrentProjectDTO(moduleID, projectID string) (map[string]any, error) {
	if strings.TrimSpace(projectID) == "" || rt.s.mem == nil {
		return nil, fmt.Errorf("no active project")
	}
	proj, err := rt.s.mem.GetProject(projectID)
	if err != nil {
		return nil, err
	}
	// Strictly isolated projects are never exposed to external modules.
	if strings.EqualFold(strings.TrimSpace(proj.Scope), "isolated") {
		return nil, fmt.Errorf("strictly isolated project cannot be accessed by external modules")
	}
	return map[string]any{
		"id":          proj.ID,
		"name":        proj.Title,
		"title":       proj.Title,
		"kind":        proj.Kind,
		"scope":       proj.Scope,
		"description": proj.Description,
		"updated_at":  proj.UpdatedAt,
	}, nil
}

func (rt *moduleRuntime) OpenModulePage(moduleID, pageID string) error {
	return rt.s.OpenModulePage(moduleID, pageID)
}

func (rt *moduleRuntime) OpenModuleSurface(moduleID, pageID string) error {
	mod, ok := rt.s.moduleRegistry().Lookup(moduleID)
	if !ok {
		return fmt.Errorf("module %q not found or disabled", moduleID)
	}
	if strings.TrimSpace(pageID) == "" && len(mod.Pages) > 0 {
		pageID = mod.Pages[0].ID
	}
	sid := "module:" + mod.ID + "/" + pageID
	rt.s.runOnUI(func() {
		rt.s.TearOutSurface(sid)
	})
	return nil
}

func (rt *moduleRuntime) blobFor(modID string) *modules.BlobStore {
	rt.kvMu.Lock()
	defer rt.kvMu.Unlock()
	if bs, ok := rt.blobStores[modID]; ok {
		return bs
	}
	maxMB := 32
	if mod, ok := rt.s.moduleRegistry().Lookup(modID); ok && mod.Permissions.Storage.MaxMB > 0 {
		maxMB = mod.Permissions.Storage.MaxMB
	}
	bs := modules.NewBlobStore(rt.s.modulesDataRoot(), modID, maxMB)
	rt.blobStores[modID] = bs
	return bs
}

func (rt *moduleRuntime) BlobPut(moduleID string, data []byte, contentType string) (gateway.BlobDescriptor, error) {
	meta, err := rt.blobFor(moduleID).Put(data, contentType)
	if err != nil {
		return gateway.BlobDescriptor{}, err
	}
	return gateway.BlobDescriptor{
		ID:          meta.ID,
		ContentType: meta.ContentType,
		SizeBytes:   meta.SizeBytes,
	}, nil
}

func (rt *moduleRuntime) BlobGet(moduleID, blobID string) (gateway.BlobDescriptor, []byte, bool, error) {
	meta, raw, found, err := rt.blobFor(moduleID).Get(blobID)
	if err != nil || !found {
		return gateway.BlobDescriptor{}, nil, found, err
	}
	return gateway.BlobDescriptor{
		ID:          meta.ID,
		ContentType: meta.ContentType,
		SizeBytes:   meta.SizeBytes,
	}, raw, true, nil
}

func (rt *moduleRuntime) BlobList(moduleID string) ([]gateway.BlobDescriptor, error) {
	list, err := rt.blobFor(moduleID).List()
	if err != nil {
		return nil, err
	}
	out := make([]gateway.BlobDescriptor, 0, len(list))
	for _, m := range list {
		out = append(out, gateway.BlobDescriptor{
			ID:          m.ID,
			ContentType: m.ContentType,
			SizeBytes:   m.SizeBytes,
		})
	}
	return out, nil
}

func (rt *moduleRuntime) BlobDelete(moduleID, blobID string) error {
	return rt.blobFor(moduleID).Delete(blobID)
}

func (rt *moduleRuntime) WakeAgentSession(moduleID string, req gateway.AgentWakeRequest) error {
	if rt.s == nil || rt.s.quitting {
		return fmt.Errorf("host unavailable")
	}
	var imgs []agent.ImageAttachment
	bs := rt.blobFor(moduleID)
	for i, bid := range req.BlobIDs {
		if meta, ok := bs.ResolvePath(strings.TrimSpace(bid)); ok && strings.HasPrefix(meta.ContentType, "image/") {
			if raw, err := os.ReadFile(meta.FilePath); err == nil && len(raw) > 0 {
				imgs = append(imgs, agent.ImageAttachment{
					Data:     base64.StdEncoding.EncodeToString(raw),
					MimeType: meta.ContentType,
					Label:    fmt.Sprintf("%s-blob-%d", moduleID, i+1),
				})
			}
		}
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = moduleID
	}
	rt.s.onMain(func() {
		if req.Deliver == "draft" {
			rt.s.setChatInput(req.Prompt)
			rt.s.toast(rt.s.tr("已将模块内容填入输入框", "Drafted module prompt in composer"))
			rt.s.invalidate()
			return
		}
		rt.s.toast(fmt.Sprintf(rt.s.tr("收到模块回执：%s", "Received module event: %s"), title))
		rt.s.dispatchUserMessageWithImages(req.Prompt, "module-wake:"+moduleID, false, imgs)
	})
	return nil
}

func (rt *moduleRuntime) ShowToast(_ string, message string) error {
	if rt.s == nil {
		return nil
	}
	msg := strings.TrimSpace(message)
	if runes := []rune(msg); len(runes) > 180 {
		msg = string(runes[:180]) + "…"
	}
	rt.s.onMain(func() { rt.s.toast(msg) })
	return nil
}

func (rt *moduleRuntime) CopyClipboard(_ string, text string) error {
	if rt.s == nil {
		return nil
	}
	errCh := make(chan error, 1)
	rt.s.onMain(func() {
		errCh <- rt.s.UI().CopyText(text)
	})
	select {
	case err := <-errCh:
		return err
	case <-time.After(2 * time.Second):
		return nil
	}
}

func (rt *moduleRuntime) OpenExternalURL(_ string, rawURL string) error {
	if !openSafeFeedURL(rawURL) {
		return fmt.Errorf("refused unsafe or unsupported external URL")
	}
	return nil
}

func (rt *moduleRuntime) HostActorIdentity(moduleID string) (string, string) {
	id, name := "host-"+moduleID, "Agent Lite User"
	if rt.s != nil && rt.s.settings != nil {
		cfg := rt.s.settings.get()
		if cfg.AgentID != "" {
			id = cfg.AgentID
		}
		if n := strings.TrimSpace(cfg.EffectiveAgentName()); n != "" {
			name = n
		}
	}
	return id, name
}

func (rt *moduleRuntime) LANPeersSnapshot(_ string) []map[string]any {
	if rt.s == nil {
		return nil
	}
	// Do not force-start A2A if user never enabled it; read existing node if initialized.
	node := rt.s.a2aNode
	if node == nil {
		return nil
	}
	peers := node.Peers()
	out := make([]map[string]any, 0, len(peers))
	for _, p := range peers {
		out = append(out, map[string]any{
			"agent_id":   p.AgentID,
			"agent_name": p.AgentName,
			"hostname":   p.Hostname,
			"addr":       p.Addr,
			"status":     p.Status,
			"latency_ms": p.LatencyMs,
		})
	}
	return out
}

// ---------- High-level Shell APIs for Marketplace & Grants ----------

func defaultGrantForManifest(m modules.ManifestV2) modules.ModuleGrant {
	var perms []string
	perms = append(perms, "storage")
	var tiers []string
	dailyLimit := 50000
	if len(m.Permissions.LLM.Tiers) > 0 || m.Permissions.LLM.MaxOutputTokens > 0 || m.Permissions.LLM.DailyTokenLimit > 0 {
		perms = append(perms, "llm")
		if len(m.Permissions.LLM.Tiers) > 0 {
			tiers = append([]string(nil), m.Permissions.LLM.Tiers...)
		} else {
			tiers = []string{"fast", "default"}
		}
		if m.Permissions.LLM.DailyTokenLimit > 0 {
			dailyLimit = m.Permissions.LLM.DailyTokenLimit
		}
	}
	if strings.TrimSpace(m.Permissions.ProjectRead.Scope) != "" {
		perms = append(perms, "project_read")
	}
	if m.Permissions.LAN {
		perms = append(perms, "lan")
	}
	return modules.ModuleGrant{
		ModuleID:           m.ID,
		GrantedPermissions: perms,
		LLMTiers:           tiers,
		DailyTokenLimit:    dailyLimit,
		ApprovedAt:         time.Now().UTC(),
	}
}

func hasGrantPermission(g modules.ModuleGrant, perm string) bool {
	for _, p := range g.GrantedPermissions {
		if strings.EqualFold(strings.TrimSpace(p), perm) {
			return true
		}
	}
	return false
}

func parseBrokerTiers(raw []string) []modelbroker.Tier {
	var out []modelbroker.Tier
	for _, t := range raw {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "fast":
			out = append(out, modelbroker.TierFast)
		case "default":
			out = append(out, modelbroker.TierDefault)
		case "quality":
			out = append(out, modelbroker.TierQuality)
		}
	}
	if len(out) == 0 {
		return []modelbroker.Tier{modelbroker.TierFast, modelbroker.TierDefault}
	}
	return out
}

func (s *Shell) ModuleGrantFor(modID string) modules.ModuleGrant {
	rt := s.moduleRuntime()
	if rt == nil || rt.state == nil {
		return modules.ModuleGrant{ModuleID: modID, GrantedPermissions: []string{"storage"}, DailyTokenLimit: 50000}
	}
	if g, ok, err := rt.state.GetGrant(modID); err == nil && ok {
		return g
	}
	if mod, ok := s.moduleRegistry().Lookup(modID); ok && mod.SourcePath != "" {
		// Derive sensible default grant for legacy v1 disk modules that predate grants.json.
		g := modules.ModuleGrant{
			ModuleID:           modID,
			GrantedPermissions: []string{"storage"},
			DailyTokenLimit:    50000,
		}
		if len(mod.Permissions.LLM.Tiers) > 0 || mod.Permissions.LLM.MaxOutputTokens > 0 || mod.Permissions.LLM.DailyTokenLimit > 0 {
			g.GrantedPermissions = append(g.GrantedPermissions, "llm")
			g.LLMTiers = append([]string(nil), mod.Permissions.LLM.Tiers...)
			if mod.Permissions.LLM.DailyTokenLimit > 0 {
				g.DailyTokenLimit = mod.Permissions.LLM.DailyTokenLimit
			}
		} else {
			for _, a := range mod.Actions {
				if strings.TrimSpace(a.LLMPrompt) != "" {
					g.GrantedPermissions = append(g.GrantedPermissions, "llm")
					g.LLMTiers = []string{"fast", "default"}
					break
				}
			}
		}
		if strings.TrimSpace(mod.Permissions.ProjectRead.Scope) != "" {
			g.GrantedPermissions = append(g.GrantedPermissions, "project_read")
		}
		return g
	}
	return modules.ModuleGrant{ModuleID: modID, GrantedPermissions: []string{"storage"}, DailyTokenLimit: 50000}
}

func (s *Shell) UpdateModuleGrant(grant modules.ModuleGrant) error {
	rt := s.moduleRuntime()
	if rt == nil || rt.state == nil {
		return fmt.Errorf("module runtime unavailable")
	}
	if grant.ApprovedAt.IsZero() {
		grant.ApprovedAt = time.Now().UTC()
	}
	if err := rt.state.SetGrant(grant); err != nil {
		return err
	}
	// Revoke existing tokens, stop Sidecar & reload WebViews so updated permissions apply immediately.
	rt.tokens.RevokeModule(grant.ModuleID)
	s.stopModuleSidecar(grant.ModuleID)
	s.destroyModuleWebViews(grant.ModuleID)
	s.runOnUI(func() { s.invalidate() })
	return nil
}

// SidecarStatus returns the live supervisor status for a module's Sidecar backend.
func (s *Shell) SidecarStatus(modID string) supervisor.ProcessStatus {
	rt := s.moduleRuntime()
	if rt == nil || rt.sup == nil {
		return supervisor.ProcessStatus{State: "stopped"}
	}
	return rt.sup.Status(modID)
}

func (s *Shell) stopModuleSidecar(modID string) {
	if s == nil || strings.TrimSpace(modID) == "" {
		return
	}
	s.modRTMu.Lock()
	rt := s.modRT
	s.modRTMu.Unlock()
	if rt == nil {
		return
	}
	rt.mu.Lock()
	oldTok := rt.sidecarTokens[modID]
	delete(rt.sidecarTokens, modID)
	sup := rt.sup
	rt.mu.Unlock()
	if oldTok != "" && rt.tokens != nil {
		rt.tokens.RevokeToken(oldTok)
	}
	if sup != nil {
		_ = sup.Stop(modID)
	}
}

func (s *Shell) resetModuleSidecar(modID string) {
	s.stopModuleSidecar(modID)
	s.modRTMu.Lock()
	rt := s.modRT
	s.modRTMu.Unlock()
	if rt != nil && rt.sup != nil {
		_ = rt.sup.Reset(modID)
	}
}

func (s *Shell) invokeModuleSidecarAction(ctx context.Context, mod AgentLiteModule, action string, payload map[string]any) (ModuleActionResult, error) {
	if strings.TrimSpace(mod.SourcePath) == "" {
		return ModuleActionResult{}, fmt.Errorf("module %q has no installed source directory for sidecar", mod.ID)
	}
	grant := s.ModuleGrantFor(mod.ID)
	if !hasGrantPermission(grant, "native_execution") {
		return ModuleActionResult{}, fmt.Errorf("permission_denied: module %q requires explicit native_execution approval to start its local sidecar backend", mod.ID)
	}
	platformKey := runtime.GOOS + "-" + runtime.GOARCH
	execRel := strings.TrimSpace(mod.Backend.Executables[platformKey])
	if execRel == "" {
		return ModuleActionResult{}, fmt.Errorf("module %q has no sidecar executable declared for platform %s", mod.ID, platformKey)
	}
	gw, err := s.ensureModuleGateway()
	if err != nil {
		return ModuleActionResult{}, fmt.Errorf("start host gateway for sidecar: %w", err)
	}
	rt := s.moduleRuntime()
	gen := mod.Generation
	if gen == 0 {
		gen = 1
	}

	rt.mu.Lock()
	tok := rt.sidecarTokens[mod.ID]
	validTok := false
	if tok != "" && rt.tokens != nil {
		if sg, ok := rt.tokens.Lookup(tok); ok && sg.Generation == gen {
			validTok = true
		}
	}
	rt.mu.Unlock()
	if !validTok {
		newTok, tokErr := s.issueModuleSessionToken(mod, "sidecar", "sidecar:"+mod.ID, "")
		if tokErr != nil {
			return ModuleActionResult{}, tokErr
		}
		rt.mu.Lock()
		if prev := rt.sidecarTokens[mod.ID]; prev != "" && rt.tokens != nil {
			rt.tokens.RevokeToken(prev)
		}
		rt.sidecarTokens[mod.ID] = newTok
		tok = newTok
		rt.mu.Unlock()
	}

	spec := supervisor.LaunchSpec{
		ModuleID:       mod.ID,
		Generation:     gen,
		ModuleDir:      mod.SourcePath,
		ExecutableRel:  execRel,
		DataDir:        s.moduleDataDir(mod.ID),
		HostGatewayURL: gw.BaseURL(),
		ModuleToken:    tok,
		Activation:     mod.Backend.Activation,
	}
	res, err := rt.sup.InvokeAction(ctx, spec, action, payload)
	if err != nil {
		return ModuleActionResult{}, err
	}
	return ModuleActionResult{
		OK:      res.OK,
		Message: res.Message,
		Data:    res.Data,
	}, nil
}

func (s *Shell) ModuleUsageFor(modID string) modelbroker.UsageSnapshot {
	broker := s.ModelBroker()
	if broker == nil {
		return modelbroker.UsageSnapshot{ModuleID: modID}
	}
	g := s.ModuleGrantFor(modID)
	return broker.Usage(modID, g.DailyTokenLimit)
}

func (s *Shell) InstallModuleFromArchive(archivePath string, grant *modules.ModuleGrant) (modules.InstalledRecord, error) {
	rt := s.moduleRuntime()
	if rt == nil {
		return modules.InstalledRecord{}, fmt.Errorf("module runtime unavailable")
	}
	rec, err := rt.installer.InstallFromArchive(archivePath, modules.InstallOptions{
		SourceKind:   modules.SourceLocalZip,
		SourceURL:    archivePath,
		InitialGrant: grant,
	})
	if err != nil {
		return modules.InstalledRecord{}, err
	}
	s.afterModuleMutation(rec.ID)
	return rec, nil
}

func (s *Shell) InstallModuleFromDir(srcDir string, grant *modules.ModuleGrant) (modules.InstalledRecord, error) {
	rt := s.moduleRuntime()
	if rt == nil {
		return modules.InstalledRecord{}, fmt.Errorf("module runtime unavailable")
	}
	rec, err := rt.installer.InstallFromDir(srcDir, modules.InstallOptions{
		SourceKind:   modules.SourceLocalDir,
		SourceURL:    srcDir,
		InitialGrant: grant,
	})
	if err != nil {
		return modules.InstalledRecord{}, err
	}
	s.afterModuleMutation(rec.ID)
	return rec, nil
}

func (s *Shell) InstallModuleFromMarketplace(ctx context.Context, mod modules.MarketplaceModule, rel modules.ReleaseSpec, grant *modules.ModuleGrant) (modules.InstalledRecord, error) {
	rt := s.moduleRuntime()
	if rt == nil {
		return modules.InstalledRecord{}, fmt.Errorf("module runtime unavailable")
	}
	rec, err := rt.marketplace.DownloadAndInstall(ctx, mod, rel, modules.InstallOptions{
		SourceKind:   modules.SourceMarketplace,
		SourceURL:    rel.URL,
		InitialGrant: grant,
	})
	if err != nil {
		return modules.InstalledRecord{}, err
	}
	s.afterModuleMutation(rec.ID)
	return rec, nil
}

func (s *Shell) RetainedModuleVersions(modID string) []string {
	rt := s.moduleRuntime()
	if rt == nil || rt.installer == nil {
		return nil
	}
	vers, err := rt.installer.RetainedVersions(modID)
	if err != nil {
		return nil
	}
	return vers
}

func (s *Shell) RollbackModule(modID, targetVersion string) (modules.InstalledRecord, error) {
	rt := s.moduleRuntime()
	if rt == nil || rt.installer == nil {
		return modules.InstalledRecord{}, fmt.Errorf("module runtime unavailable")
	}
	rec, err := rt.installer.Rollback(modID, targetVersion)
	if err != nil {
		return modules.InstalledRecord{}, err
	}
	s.afterModuleMutation(modID)
	return rec, nil
}

func (s *Shell) UninstallModule(modID string, purgeData bool) error {
	rt := s.moduleRuntime()
	if rt == nil {
		return fmt.Errorf("module runtime unavailable")
	}
	if s.builtinModuleIDSet()[modID] {
		return fmt.Errorf("built-in module %q cannot be uninstalled", modID)
	}
	rt.tokens.RevokeModule(modID)
	s.resetModuleSidecar(modID)
	s.destroyModuleWebViews(modID)
	if err := rt.installer.Uninstall(modID, purgeData); err != nil {
		return err
	}
	if purgeData {
		if ak := getShellAppKitState(s); ak != nil && ak.container != nil && ak.container.Host() != nil {
			st := ak.container.Storage(modID)
			ctx := context.Background()
			_ = st.Host().DeleteKVTable(ctx, st.KVTableName())
			_ = st.Host().PurgeNamespaceCollections(ctx, appkit.SanitizeNamespaceIdent(modID))
		}
	}
	rt.kvMu.Lock()
	delete(rt.kvStores, modID)
	delete(rt.blobStores, modID)
	rt.kvMu.Unlock()
	s.afterModuleMutation(modID)
	return nil
}

func (s *Shell) afterModuleMutation(modID string) {
	rt := s.moduleRuntime()
	if rt != nil && rt.tokens != nil && modID != "" {
		rt.tokens.RevokeModule(modID)
	}
	if modID != "" {
		s.resetModuleSidecar(modID)
		s.destroyModuleWebViews(modID)
	}
	reg := s.moduleRegistry()
	reg.ReloadFromDisk(s.modulesDir())
	s.syncModuleSkills()
	s.runOnUI(func() { s.invalidate() })
}

func (s *Shell) MarketplaceSources() []modules.MarketplaceSource {
	rt := s.moduleRuntime()
	if rt == nil || rt.state == nil {
		return []modules.MarketplaceSource{modules.DefaultMarketplaceSource()}
	}
	list, err := rt.state.ListSources()
	if err != nil || len(list) == 0 {
		return []modules.MarketplaceSource{modules.DefaultMarketplaceSource()}
	}
	return list
}

func (s *Shell) SaveMarketplaceSources(sources []modules.MarketplaceSource) error {
	rt := s.moduleRuntime()
	if rt == nil || rt.state == nil {
		return fmt.Errorf("module runtime unavailable")
	}
	return rt.state.SetSources(sources)
}

func (s *Shell) SearchMarketplace(ctx context.Context, query string) ([]modules.MarketplaceModule, error) {
	rt := s.moduleRuntime()
	if rt == nil || rt.marketplace == nil {
		return nil, fmt.Errorf("marketplace unavailable")
	}
	sources := s.MarketplaceSources()
	return rt.marketplace.Search(ctx, sources, query)
}

func (s *Shell) SetMarketplaceHTTPClient(client *http.Client) {
	rt := s.moduleRuntime()
	if rt != nil && rt.marketplace != nil {
		rt.marketplace.HTTPClient = client
	}
}

// issueModuleSessionToken mints a scoped per-instance Bearer token for a
// WebView or Sidecar caller backed by the persisted ModuleGrant.
func (s *Shell) issueModuleSessionToken(mod AgentLiteModule, callerKind, instanceID, projectID string) (string, error) {
	rt := s.moduleRuntime()
	if rt == nil {
		return "", fmt.Errorf("module runtime unavailable")
	}
	grant := s.ModuleGrantFor(mod.ID)
	permMap := map[string]bool{}
	for _, p := range grant.GrantedPermissions {
		permMap[strings.ToLower(strings.TrimSpace(p))] = true
	}
	if len(permMap) == 0 {
		permMap["storage"] = true
	}
	maxOut := mod.Permissions.LLM.MaxOutputTokens
	if maxOut <= 0 {
		maxOut = 2048
	}
	daily := grant.DailyTokenLimit
	if daily <= 0 {
		daily = 50000
	}
	gen := mod.Generation
	if gen == 0 {
		gen = 1
	}
	return rt.tokens.Issue(gateway.SessionGrant{
		ModuleID:        mod.ID,
		Generation:      gen,
		CallerKind:      callerKind,
		InstanceID:      instanceID,
		ProjectID:       projectID,
		Permissions:     permMap,
		AllowedTiers:    parseBrokerTiers(grant.LLMTiers),
		MaxOutputTokens: maxOut,
		DailyTokenLimit: daily,
	})
}
