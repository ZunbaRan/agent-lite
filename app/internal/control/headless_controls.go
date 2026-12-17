package control

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/modules"
	"agentlite/internal/pbhost"
	"agentlite/pkg/appkit"
)

const headlessUndoJournalKey = "headless_undo_journal"

type headlessUndoRecord struct {
	LedgerID   string `json:"ledger_id"`
	AppID      string `json:"app_id"`
	ActionName string `json:"action_name"`
	ActionURI  string `json:"action_uri"`
	TargetID   string `json:"target_id,omitempty"`
	PrevBool   bool   `json:"prev_bool,omitempty"`
	Collection string `json:"collection,omitempty"`
	Timestamp  int64  `json:"timestamp"`
}

func (h *Headless) initAppContainer() {
	if h == nil {
		return
	}
	pb := pbhost.NewHost(filepath.Join(h.dataDir, "pb_data"))
	pb.DisableSubprocess()
	c := appkit.NewContainer(pb)
	c.SetActiveSessionFunc(func() string {
		sessions, err := h.ListSessions(context.Background())
		if err != nil {
			return ""
		}
		return sessions.ActiveID
	})
	c.SetConfirmFunc(func(_ context.Context, _ appkit.ConfirmPrompt) (bool, error) {
		m := h.readSettingsMap()
		if auto, ok := m["auto_approve_local"].(bool); ok && auto {
			return true, nil
		}
		return false, nil
	})

	for _, desc := range apps.BuiltinAppDescriptors(h.data) {
		_ = c.RegisterApp(desc)
	}
	h.pb = pb
	h.appKit = c
	h.loadDiskModulesIntoAppKit()

	if h.mcpSrv != nil {
		h.mcpSrv.SetPluginRuntime(filepath.Join(h.dataDir, "plugins"), pb, nil)
		h.mcpSrv.SetAppContainer(c)
	}
}

func (h *Headless) closeAppContainer() {
	if h == nil {
		return
	}
	if h.appKit != nil {
		h.appKit.Close()
		h.appKit = nil
	}
	if h.pb != nil {
		_ = h.pb.Close()
		h.pb = nil
	}
}

// AppContainer exposes the Headless backend's unified *appkit.Container for tests & eval harnesses.
func (h *Headless) AppContainer() *appkit.Container {
	if h == nil {
		return nil
	}
	h.loadDiskModulesIntoAppKit()
	return h.appKit
}

func (h *Headless) loadDiskModulesIntoAppKit() {
	if h == nil || h.appKit == nil || h.workspaceDir == "" {
		return
	}
	modDir := filepath.Join(h.workspaceDir, "modules")
	dataRoot := filepath.Join(h.workspaceDir, "modules_data")
	st := modules.NewStateStore(modDir)
	inst := modules.NewInstaller(modDir, dataRoot, AppVersion, nil, st)
	installed, err := inst.LoadInstalled()
	if err != nil {
		return
	}
	for _, im := range installed {
		if !im.Record.Enabled {
			continue
		}
		im := im
		desc := modules.ToAppDescriptor(im.Manifest, im.Dir, "", func(actx appkit.ActionContext, act modules.ActionSpec, args map[string]any) (appkit.ActionResult, error) {
			return executeHeadlessModuleAction(actx, im.Manifest, act, args)
		})
		_ = h.appKit.RegisterApp(desc)
		kvPath := filepath.Join(dataRoot, im.Manifest.ID, "kv.json")
		_, _ = h.appKit.Storage(im.Manifest.ID).MigrateLegacyKVFile(context.Background(), kvPath)
	}
}

func executeHeadlessModuleAction(actx appkit.ActionContext, m modules.ManifestV2, act modules.ActionSpec, args map[string]any) (appkit.ActionResult, error) {
	if actx.Storage != nil && actx.Storage.Host() != nil {
		col, _ := args["collection"].(string)
		if col == "" && len(m.Collections) == 1 {
			col = m.Collections[0].Name
		}
		op, _ := args["op"].(string)
		if col != "" && op != "" {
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
					Data:    map[string]any{"record": rec, "id": id, "collection": col},
					Undo: func(ctx context.Context) error {
						return st.Delete(ctx, col, id)
					},
				}, nil
			case "approve_next":
				recs, err := actx.Storage.Query(actx.Context, col, pbhost.QueryOpts{Filter: map[string]any{"approved": false}, Limit: 1})
				if err != nil {
					return appkit.ActionResult{}, err
				}
				if len(recs) == 0 {
					return appkit.ActionResult{OK: true, Summary: "no pending items"}, nil
				}
				target := recs[0]
				rec, err := actx.Storage.Update(actx.Context, col, target.ID, map[string]any{"approved": true})
				if err != nil {
					return appkit.ActionResult{}, err
				}
				st := actx.Storage
				id := target.ID
				return appkit.ActionResult{
					OK:      true,
					Summary: fmt.Sprintf("approved %s", id),
					Data:    map[string]any{"record": rec, "id": id, "collection": col},
					Undo: func(ctx context.Context) error {
						_, uerr := st.Update(ctx, col, id, map[string]any{"approved": false})
						return uerr
					},
				}, nil
			}
		}
	}
	return appkit.ActionResult{
		OK:      true,
		Summary: fmt.Sprintf("%s/%s executed", m.ID, act.Name),
		Data:    args,
	}, nil
}

// ---------- Backend Controls Endpoints ----------

func (h *Headless) ListControls(ctx context.Context, appID string) (ControlsListResponse, error) {
	c := h.AppContainer()
	if c == nil {
		return ControlsListResponse{}, ErrInternal("appkit container unavailable")
	}
	snaps, err := c.ListControls(ctx, appID)
	if err != nil {
		return ControlsListResponse{}, mapAppKitErr(err)
	}
	return ControlsListResponse{
		Controls: snaps,
		Pinned:   c.PinnedControls(),
		Count:    len(snaps),
	}, nil
}

func (h *Headless) InspectControl(ctx context.Context, controlURI string) (appkit.ControlSnapshot, error) {
	if strings.TrimSpace(controlURI) == "" {
		return appkit.ControlSnapshot{}, ErrInvalidArg("control uri is required")
	}
	c := h.AppContainer()
	if c == nil {
		return appkit.ControlSnapshot{}, ErrInternal("appkit container unavailable")
	}
	snap, err := c.InspectControl(ctx, controlURI)
	if err != nil {
		return appkit.ControlSnapshot{}, mapAppKitErr(err)
	}
	return snap, nil
}

func (h *Headless) InvokeControl(ctx context.Context, req ControlInvokeRequest) (appkit.ActionResult, error) {
	c := h.AppContainer()
	if c == nil {
		return appkit.ActionResult{}, ErrInternal("appkit container unavailable")
	}
	actx := appkit.WithInvocation(ctx, appkit.InvocationMeta{
		SessionID:  strings.TrimSpace(req.SessionID),
		Principal:  "cli",
		ControlURI: strings.TrimSpace(req.ControlURI),
	})
	var (
		res       appkit.ActionResult
		err       error
		actionURI string
	)
	switch {
	case strings.TrimSpace(req.ActionURI) != "":
		raw := strings.TrimSpace(req.ActionURI)
		if _, _, canon, ok := appkit.ResolveActionURI(req.AppID, raw); ok {
			raw = canon
		}
		actionURI = raw
		res, err = c.Bus().Dispatch(actx, raw, req.Args)
	case strings.TrimSpace(req.ControlURI) != "":
		if snap, ierr := c.InspectControl(ctx, req.ControlURI); ierr == nil {
			actionURI = snap.Action
		}
		res, err = c.Bus().InvokeControl(actx, req.ControlURI, req.Args)
	default:
		return appkit.ActionResult{}, ErrInvalidArg("provide control_uri or action_uri")
	}
	if err != nil {
		return appkit.ActionResult{}, mapAppKitErr(err)
	}
	if res.CanUndo {
		h.appendHeadlessUndoJournal(ctx, res.LedgerID, actionURI, res.Data)
	}
	return res, nil
}

func (h *Headless) PinControl(ctx context.Context, controlURI string) (appkit.ControlSnapshot, error) {
	if strings.TrimSpace(controlURI) == "" {
		return appkit.ControlSnapshot{}, ErrInvalidArg("control_uri is required")
	}
	c := h.AppContainer()
	snap, err := c.PinControl(ctx, controlURI)
	if err != nil {
		return appkit.ControlSnapshot{}, mapAppKitErr(err)
	}
	return snap, nil
}

func (h *Headless) UnpinControl(ctx context.Context, controlURI string) (ControlUnpinResponse, error) {
	if strings.TrimSpace(controlURI) == "" {
		return ControlUnpinResponse{}, ErrInvalidArg("control_uri is required")
	}
	c := h.AppContainer()
	if err := c.UnpinControl(ctx, controlURI); err != nil {
		return ControlUnpinResponse{}, mapAppKitErr(err)
	}
	return ControlUnpinResponse{
		Unpinned: controlURI,
		Pinned:   c.PinnedControls(),
	}, nil
}

func (h *Headless) UndoControl(ctx context.Context, req ControlUndoRequest) (appkit.LedgerEntry, error) {
	c := h.AppContainer()
	if c == nil {
		return appkit.LedgerEntry{}, ErrInternal("appkit container unavailable")
	}
	entry, err := c.Bus().Undo(ctx, req.LedgerID, req.AppID)
	if err == nil {
		h.popHeadlessUndoJournal(ctx, entry.ID, req.AppID)
		return entry, nil
	}
	// Cross-process headless CLI fallback: replay compensating undo from SQLite journal
	// when invoked in a separate short-lived `agent-lite --headless controls undo` process.
	if errors.Is(err, appkit.ErrUndoNotAvailable) {
		if replayed, ok, rerr := h.replayHeadlessUndoJournal(ctx, req.LedgerID, req.AppID); rerr != nil {
			return appkit.LedgerEntry{}, mapAppKitErr(rerr)
		} else if ok {
			return replayed, nil
		}
	}
	return appkit.LedgerEntry{}, mapAppKitErr(err)
}

func (h *Headless) appendHeadlessUndoJournal(ctx context.Context, ledgerID, actionURI string, data map[string]any) {
	if h.pb == nil {
		return
	}
	appID, actName, ok := appkit.ParseActionURI(actionURI)
	if !ok {
		return
	}
	targetID, _ := data["id"].(string)
	if targetID == "" {
		return
	}
	rec := headlessUndoRecord{
		LedgerID:   ledgerID,
		AppID:      appID,
		ActionName: actName,
		ActionURI:  actionURI,
		TargetID:   targetID,
		Timestamp:  time.Now().UTC().UnixNano(),
	}
	if col, ok := data["collection"].(string); ok {
		rec.Collection = col
	}
	if doneVal, ok := data["done"].(bool); ok {
		rec.PrevBool = !doneVal
	}
	sys := appkit.NewAppStorage(h.pb, "appkit_system")
	var list []headlessUndoRecord
	_, _ = sys.KVGetValue(ctx, headlessUndoJournalKey, &list)
	list = append(list, rec)
	if len(list) > 64 {
		list = list[len(list)-64:]
	}
	_ = sys.KVSetValue(ctx, headlessUndoJournalKey, list)
}

func (h *Headless) popHeadlessUndoJournal(ctx context.Context, ledgerID, appFilter string) {
	if h.pb == nil {
		return
	}
	sys := appkit.NewAppStorage(h.pb, "appkit_system")
	var list []headlessUndoRecord
	if ok, _ := sys.KVGetValue(ctx, headlessUndoJournalKey, &list); !ok || len(list) == 0 {
		return
	}
	for i := len(list) - 1; i >= 0; i-- {
		if (ledgerID != "" && list[i].LedgerID == ledgerID) || (ledgerID == "" && (appFilter == "" || list[i].AppID == appFilter)) {
			list = append(list[:i], list[i+1:]...)
			_ = sys.KVSetValue(ctx, headlessUndoJournalKey, list)
			return
		}
	}
}

func (h *Headless) replayHeadlessUndoJournal(ctx context.Context, ledgerID, appFilter string) (appkit.LedgerEntry, bool, error) {
	if h.pb == nil {
		return appkit.LedgerEntry{}, false, nil
	}
	sys := appkit.NewAppStorage(h.pb, "appkit_system")
	var list []headlessUndoRecord
	if ok, _ := sys.KVGetValue(ctx, headlessUndoJournalKey, &list); !ok || len(list) == 0 {
		return appkit.LedgerEntry{}, false, nil
	}
	idx := -1
	for i := len(list) - 1; i >= 0; i-- {
		if ledgerID != "" {
			if list[i].LedgerID == ledgerID {
				idx = i
				break
			}
			continue
		}
		if appFilter != "" && list[i].AppID != appFilter {
			continue
		}
		idx = i
		break
	}
	if idx < 0 {
		return appkit.LedgerEntry{}, false, nil
	}
	rec := list[idx]
	switch rec.AppID {
	case "timers":
		switch rec.ActionName {
		case "start_focus", "start_preset":
			h.data.Timers.Cancel([]string{rec.TargetID})
		default:
			return appkit.LedgerEntry{}, false, nil
		}
	case "todos":
		switch rec.ActionName {
		case "quick_add":
			_, _, _ = h.data.Todos.Delete([]string{rec.TargetID})
		case "complete_next", "toggle_item":
			_, _, _ = h.data.Todos.SetDone([]string{rec.TargetID}, rec.PrevBool)
		default:
			return appkit.LedgerEntry{}, false, nil
		}
	default:
		if rec.Collection != "" && h.appKit != nil {
			st := h.appKit.Storage(rec.AppID)
			switch rec.ActionName {
			case "approve_next":
				_, _ = st.Update(ctx, rec.Collection, rec.TargetID, map[string]any{"approved": false})
			default:
				_ = st.Delete(ctx, rec.Collection, rec.TargetID)
			}
		} else {
			return appkit.LedgerEntry{}, false, nil
		}
	}
	list = append(list[:idx], list[idx+1:]...)
	_ = sys.KVSetValue(ctx, headlessUndoJournalKey, list)
	return appkit.LedgerEntry{
		ID:         rec.LedgerID,
		Timestamp:  time.Unix(0, rec.Timestamp).UTC(),
		AppID:      rec.AppID,
		ActionName: rec.ActionName,
		ActionURI:  rec.ActionURI,
		Risk:       appkit.RiskWrite,
		CanUndo:    true,
		Undone:     true,
	}, true, nil
}

func mapAppKitErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, appkit.ErrAppNotFound),
		errors.Is(err, appkit.ErrActionNotFound),
		errors.Is(err, appkit.ErrControlNotFound):
		return ErrNotFound(err.Error())
	case errors.Is(err, appkit.ErrControlNotPinable),
		errors.Is(err, appkit.ErrUndoNotAvailable),
		errors.Is(err, appkit.ErrAlreadyUndone),
		errors.Is(err, appkit.ErrBGWorkerReadOnly),
		errors.Is(err, appkit.ErrConfirmRejected):
		return ErrInvalidArg(err.Error())
	default:
		return ErrInternal(err.Error())
	}
}
