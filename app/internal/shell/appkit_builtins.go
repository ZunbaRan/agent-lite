package shell

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modules"
	"agentlite/internal/pbhost"
	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
	"agentlite/pkg/uikit"
)

type shellAppKitState struct {
	container   *appkit.Container
	tracker     *uikit.TargetTracker
	ownPB       *pbhost.Host
	syncedMods  map[string]bool
	mu          sync.Mutex
}

var (
	appkitExtMu sync.Mutex
	appkitExts  = map[*Shell]*shellAppKitState{}
)

func getShellAppKitState(s *Shell) *shellAppKitState {
	appkitExtMu.Lock()
	st, ok := appkitExts[s]
	if ok {
		appkitExtMu.Unlock()
		return st
	}
	st = &shellAppKitState{
		tracker:    uikit.NewTargetTracker(),
		syncedMods: map[string]bool{},
	}
	appkitExts[s] = st
	appkitExtMu.Unlock()

	st.init(s)
	return st
}

func (st *shellAppKitState) init(s *Shell) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.container != nil {
		return
	}

	pb := s.pb
	if pb == nil && s.dir != nil {
		pbDir := filepath.Join(filepath.Dir(s.dir.Path()), "pb_data")
		pb = pbhost.NewHost(pbDir)
		if s.panel == nil {
			pb.DisableSubprocess()
		}
		st.ownPB = pb
	}

	c := appkit.NewContainer(pb)
	c.SetActiveSessionFunc(func() string {
		if s == nil {
			return ""
		}
		return s.activeSessID()
	})
	c.SetInvocationResolver(func(ctx context.Context) (appkit.InvocationMeta, bool) {
		inv, ok := mcpserver.InvocationFromContext(ctx)
		if !ok {
			return appkit.InvocationMeta{}, false
		}
		return appkit.InvocationMeta{
			SessionID: inv.SessionID,
			Principal: inv.Principal,
		}, true
	})
	c.SetConfirmFunc(func(ctx context.Context, prompt appkit.ConfirmPrompt) (bool, error) {
		if s == nil {
			return false, nil
		}
		// Respect user's auto-approve-local setting when running headless without interactive confirm hook.
		if s.panel == nil && s.settings != nil {
			cfg := s.settings.get()
			if cfg.AutoApproveLocal != nil && *cfg.AutoApproveLocal {
				return true, nil
			}
		}
		ok := s.UI().Confirm(ctx, mcpserver.ConfirmRequest{
			Title:  prompt.Title,
			Items:  []string{prompt.Summary},
			Verb:   "Confirm",
			Detail: prompt.ActionURI,
		})
		return ok, nil
	})

	st.tracker.BindContainer(c)
	st.tracker.SetOnFX(func(_ appkit.AgentFXEvent) {
		if s == nil {
			return
		}
		s.onMainNoInv(func() {
			s.invalidate()
			s.refreshPinDockWindow()
		})
	})

	c.OnStateChanged(func(_ string) {
		if s == nil {
			return
		}
		s.onMainNoInv(func() {
			s.invalidate()
			s.refreshPinDockWindow()
		})
	})
	c.OnPinChanged(func(_ []string) {
		if s == nil {
			return
		}
		s.onMainNoInv(func() {
			s.syncPinDockWindow()
			s.invalidate()
		})
	})
	c.OnInlineCardRef(func(ev appkit.InlineCardRefEvent) {
		if s == nil {
			return
		}
		s.onMainNoInv(func() {
			if strings.TrimSpace(ev.SessionID) == "" || ev.SessionID != s.activeSessID() {
				return
			}
			fragID := appIDToPrimaryFragmentID(s, ev.AppID)
			if fragID != "" {
				s.recordAgentFragmentCardRef(s.frags.byID(fragID), fragID, nil)
			}
		})
	})

	// Register built-in Timers & Todos AppDescriptors.
	notifyBus := func(appID, event, summary string) {
		if s == nil || s.bus == nil {
			return
		}
		var frag *fragment
		switch appID {
		case "timers":
			frag = s.frags.byID("timer:list")
		case "todos":
			frag = s.frags.byID("todo:list")
		}
		s.action(frag, event, summary)
	}
	for _, desc := range apps.BuiltinAppDescriptors(s.data, notifyBus) {
		_ = c.RegisterApp(desc)
	}

	st.container = c
}

func appIDToPrimaryFragmentID(s *Shell, appID string) string {
	switch appID {
	case "timers":
		return "timer:list"
	case "todos":
		return "todo:list"
	default:
		if s != nil {
			if mod, ok := s.moduleRegistry().Lookup(appID); ok && len(mod.Pages) > 0 {
				return fmt.Sprintf("surface:module:%s/%s", mod.ID, mod.Pages[0].ID)
			}
		}
		return ""
	}
}

// AppContainer returns the Shell's unified *appkit.Container (initializing it on first call
// and synchronizing any enabled .almod modules).
func (s *Shell) AppContainer() *appkit.Container {
	if s == nil {
		return appkit.NewContainer(nil)
	}
	st := getShellAppKitState(s)
	s.syncModulesToAppKit(st)
	return st.container
}

// UIKitTracker returns the Shell's shared *uikit.TargetTracker across Board, FloatingCards, and Pin Dock.
func (s *Shell) UIKitTracker() *uikit.TargetTracker {
	if s == nil {
		return uikit.NewTargetTracker()
	}
	return getShellAppKitState(s).tracker
}

func (s *Shell) closeAppKit() {
	if s == nil {
		return
	}
	s.closePinDock()
	appkitExtMu.Lock()
	st, ok := appkitExts[s]
	delete(appkitExts, s)
	appkitExtMu.Unlock()
	if !ok || st == nil {
		return
	}
	if st.container != nil {
		st.container.Close()
	}
	if st.ownPB != nil {
		_ = st.ownPB.Close()
	}
}

// syncModulesToAppKit projects enabled developer Modules (including .almod v3 packages
// declaring collections, actions, native controls, and WebView pages) into AppContainer.
func (s *Shell) syncModulesToAppKit(st *shellAppKitState) {
	if s == nil || st == nil || st.container == nil {
		return
	}
	modRegMu.Lock()
	reg := modRegs[s]
	modRegMu.Unlock()
	if reg == nil {
		return
	}
	mods := reg.All()

	st.mu.Lock()
	defer st.mu.Unlock()

	activeIDs := map[string]bool{}
	for _, m := range mods {
		if !m.Enabled {
			continue
		}
		activeIDs[m.ID] = true
		desc := s.buildModuleAppDescriptor(m)
		_ = st.container.RegisterApp(desc)
		st.syncedMods[m.ID] = true

		// Smoothly migrate any legacy modules_data/<id>/kv.json into <id>__kv SQLite table.
		if dataRoot := s.modulesDataRoot(); dataRoot != "" && st.container.Host() != nil {
			kvPath := filepath.Join(dataRoot, m.ID, "kv.json")
			_, _ = st.container.Storage(m.ID).MigrateLegacyKVFile(context.Background(), kvPath)
		}
	}

	for oldID := range st.syncedMods {
		if !activeIDs[oldID] {
			st.container.UnregisterApp(oldID)
			delete(st.syncedMods, oldID)
		}
	}
}

func (s *Shell) buildModuleAppDescriptor(mod AgentLiteModule) appkit.AppDescriptor {
	invoke := func(actx appkit.ActionContext, act modules.ActionSpec, args map[string]any) (appkit.ActionResult, error) {
		// Support v3 collection-backed declarative storage actions with Undo!
		if strings.EqualFold(act.Handler, "storage") && actx.Storage != nil && actx.Storage.Host() != nil {
			if col, _ := args["collection"].(string); strings.TrimSpace(col) != "" {
				return executeAppKitStorageAction(actx, col, args)
			}
		}
		res, err := s.InvokeModuleAction(actx.Context, mod.ID, act.Name, args)
		if err != nil {
			return appkit.ActionResult{}, err
		}
		return appkit.ActionResult{
			OK:      res.OK,
			Summary: res.Message,
			Data:    res.Data,
		}, nil
	}

	// If backed by an on-disk module.json (v1/v2/v3 .almod), parse full v3 controls & collections.
	if mod.SourcePath != "" {
		manifestPath := filepath.Join(mod.SourcePath, "module.json")
		if raw, err := os.ReadFile(manifestPath); err == nil {
			if parsed, perr := modules.ParseManifest(raw); perr == nil {
				return modules.ToAppDescriptor(parsed, mod.SourcePath, mod.SkillMarkdown, invoke)
			}
		}
	}

	// Fallback for in-process compiled Go AgentLiteModules.
	desc := appkit.AppDescriptor{
		ID:          mod.ID,
		Name:        mod.Name,
		Version:     mod.Version,
		Description: mod.Description,
		Seed:        mod.Seed,
		SkillMD:     mod.SkillMarkdown,
	}
	for _, a := range mod.Actions {
		a := a
		risk := appkit.RiskWrite
		if a.ReadOnly {
			risk = appkit.RiskReadOnly
		}
		desc.Actions = append(desc.Actions, appkit.ActionSpec{
			Name:        a.Name,
			Description: a.Description,
			Risk:        risk,
			ExposeAgent: a.ExposeToAgent,
			Handler: func(actx appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
				res, err := s.InvokeModuleAction(actx.Context, mod.ID, a.Name, args)
				if err != nil {
					return appkit.ActionResult{}, err
				}
				return appkit.ActionResult{OK: res.OK, Summary: res.Message, Data: res.Data}, nil
			},
		})
	}
	return desc
}

func executeAppKitStorageAction(actx appkit.ActionContext, col string, args map[string]any) (appkit.ActionResult, error) {
	op, _ := args["op"].(string)
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "create", "add":
		data, _ := args["data"].(map[string]any)
		rec, err := actx.Storage.Create(actx.Context, col, data)
		if err != nil {
			return appkit.ActionResult{}, err
		}
		st := actx.Storage
		id := rec.ID
		return appkit.ActionResult{
			OK:      true,
			Summary: fmt.Sprintf("created %s in %s", id, col),
			Data:    map[string]any{"record": rec},
			Undo: func(ctx context.Context) error {
				return st.Delete(ctx, col, id)
			},
		}, nil
	case "update":
		id, _ := args["id"].(string)
		patch, _ := args["data"].(map[string]any)
		prev, err := actx.Storage.Get(actx.Context, col, id)
		if err != nil {
			return appkit.ActionResult{}, err
		}
		rec, err := actx.Storage.Update(actx.Context, col, id, patch)
		if err != nil {
			return appkit.ActionResult{}, err
		}
		st := actx.Storage
		prevData := prev.Data
		return appkit.ActionResult{
			OK:      true,
			Summary: fmt.Sprintf("updated %s in %s", id, col),
			Data:    map[string]any{"record": rec},
			Undo: func(ctx context.Context) error {
				_, uerr := st.Update(ctx, col, id, prevData)
				return uerr
			},
		}, nil
	default:
		recs, err := actx.Storage.List(actx.Context, col)
		if err != nil {
			return appkit.ActionResult{}, err
		}
		return appkit.ActionResult{OK: true, Data: map[string]any{"records": recs, "count": len(recs)}}, nil
	}
}

func (s *Shell) appActionCtx() context.Context {
	return context.Background()
}

// notifyAppKitTypingForFragment forwards user keystrokes in Timers/Todos fragments
// to UIKitTracker so foreground Agent invocations honor the 2-second yield window.
func (s *Shell) notifyAppKitTypingForFragment(f *fragment) {
	if s == nil || f == nil {
		return
	}
	switch f.appName() {
	case "todo":
		s.UIKitTracker().NotifyUserTyping("surface:control:todos:quick-add")
	case "timer":
		s.UIKitTracker().NotifyUserTyping("surface:control:timers:focus-25")
	}
}

// attachControlTarget wires any existing MyGo element in Timers/Todos views into
// UIKitTracker for screen-rect registration, hover yield, and live AgentFX ripples.
func (f *fragment) attachControlTarget(el ui.Element, appID, controlID, actionName string, radius float32) ui.Element {
	if f == nil || f.s == nil {
		return el
	}
	host := uikit.HostFloatingCard
	if lk := curLook(); lk.Host == theme.HostBoard || lk.Host == theme.HostBoardSlot {
		host = uikit.HostBoard
	}
	uictx := uikit.NewContext(uikit.ContextConfig{
		AppID:      appID,
		Host:       host,
		InstanceID: f.inst,
		Container:  f.s.AppContainer(),
		Tracker:    f.s.UIKitTracker(),
		IsZH:       f.s.isZH(),
	})
	ctrlURI := appkit.ControlURI(appID, controlID, nil)
	actURI := ""
	if actionName != "" {
		actURI = appkit.ActionURI(appID, actionName)
	}
	el.OnHover(func(in bool) {
		f.s.UIKitTracker().SetHovered(ctrlURI, host, in)
	})
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		f.s.UIKitTracker().RegisterTarget(ctrlURI, appID, actURI, host, r)
		ripProg, hlAlpha, _, active := f.s.UIKitTracker().ActiveFX(ctrlURI, p.Now())
		if !active {
			return
		}
		lk := uictx.LiveLook()
		accent := lk.Identity.Primary
		if hlAlpha > 0 {
			p.Fill(r, accent.Alpha(0.14*hlAlpha), radius)
		}
		if ripProg > 0 && ripProg < 1 {
			p.Fill(r, accent.Alpha((1-ripProg)*0.22), radius)
		}
		p.RepaintAfter(16_000_000) // 16ms while animating
	})
	return el
}

// renderQuickPinChip renders a subtle MD3E Bright "贴到桌面" / "已贴桌面" chip inside
// Timers and Todos so users can tear out micro-controls into the single-window Pin Dock.
func (f *fragment) renderQuickPinChip(controlURI, labelZH, labelEN string) {
	if f == nil || f.s == nil {
		return
	}
	s := f.s
	pinned := s.AppContainer().IsPinned(controlURI)
	lbl := s.tr(labelZH, labelEN)
	accent := s.consoleAccent()
	bg, hoverBg, fg := theme.Paper2, theme.Paper3, theme.Ink2
	if pinned {
		lbl = s.tr("已贴磁贴栏 · 取消", "Pinned · Unpin")
		bg, hoverBg, fg = accent.Container, accent.Container.Alpha(0.85), accent.OnContainer
	}
	ui.Row().Key("qpin:" + controlURI).Style(
		style.Padding(2.5, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
		style.Background(bg), style.Cursor(style.CursorPointer), style.NoShrink(true),
		style.Hover(style.Background(hoverBg)),
	).Role(ui.RoleButton).Label(lbl).Children(func() {
		ui.Icon(lucide.Pin()).Style(style.FontSize(10.5), style.TextColor(fg))
		ui.Text(lbl).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(func() {
		if pinned {
			_ = s.UnpinControlFromDock(controlURI)
			s.consoleToast(s.tr("已从桌面磁贴栏移除", "Removed from Pin Dock"))
		} else {
			_, _ = s.PinControlToDock(controlURI)
			s.consoleToast(s.tr("已固定到屏幕右上角「桌面磁贴栏」", "Pinned to top-right Pin Dock"))
		}
	})
}
