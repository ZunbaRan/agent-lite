package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"agentlite/internal/control"
	"agentlite/pkg/appkit"
)

func (a *cliApp) cmdControls(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "list", "ls":
		fs := newFlagSet("controls list")
		appID := fs.String("app", "", "optional app ID filter")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		filter := strings.TrimSpace(*appID)
		if filter == "" && fs.NArg() > 0 {
			filter = strings.TrimSpace(fs.Arg(0))
		}
		path := control.PathWithQuery("/v1/controls", map[string]string{"app": filter})
		var res control.ControlsListResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, c := range res.Controls {
			pinTag := " "
			if c.Pinned {
				pinTag = "*"
			}
			val := ""
			if c.Value != nil {
				val = fmt.Sprintf(" val=%v", c.Value)
			}
			fmt.Fprintf(a.out, "[%s] %-42s %-8s %s%s\n", pinTag, c.URI, c.Kind, c.Label, val)
		}
		return nil

	case "inspect", "get":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite controls inspect <control-uri>")
		}
		path := control.PathWithQuery("/v1/controls/inspect", map[string]string{"uri": strings.TrimSpace(args[1])})
		var snap appkit.ControlSnapshot
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &snap); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(snap)
			return nil
		}
		fmt.Fprintf(a.out, "URI:      %s\nApp:      %s\nKind:     %s\nLabel:    %s\nSubtitle: %s\nValue:    %v\nEnabled:  %v\nPinned:   %v\nAction:   %s\n",
			snap.URI, snap.AppID, snap.Kind, snap.Label, snap.Subtitle, snap.Value, snap.Enabled, snap.Pinned, snap.Action)
		return nil

	case "invoke", "call", "run":
		fs := newFlagSet("controls invoke")
		rawArgs := fs.String("args", "", "optional JSON arguments object")
		appID := fs.String("app", "", "optional app ID")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() < 1 {
			return control.ErrInvalidArg("usage: agent-lite controls invoke [--args '<json>'] <control-or-action-uri>")
		}
		target := strings.TrimSpace(fs.Arg(0))
		var payload map[string]any
		if strings.TrimSpace(*rawArgs) != "" {
			if err := json.Unmarshal([]byte(*rawArgs), &payload); err != nil {
				return control.ErrInvalidArg("invalid --args JSON: " + err.Error())
			}
		}
		req := control.ControlInvokeRequest{
			AppID:     strings.TrimSpace(*appID),
			Args:      payload,
			SessionID: strings.TrimSpace(a.opts.Session),
		}
		if strings.HasPrefix(target, "action://") || strings.Contains(target, "/") {
			req.ActionURI = target
		} else {
			req.ControlURI = target
		}
		var res appkit.ActionResult
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/controls/invoke", req, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "ok=%v summary=%q ledger=%s can_undo=%v\n", res.OK, res.Summary, res.LedgerID, res.CanUndo)
		return nil

	case "pin":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite controls pin <control-uri>")
		}
		var snap appkit.ControlSnapshot
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/controls/pin", control.ControlPinRequest{ControlURI: strings.TrimSpace(args[1])}, &snap); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(snap)
			return nil
		}
		fmt.Fprintf(a.out, "pinned %s (%s)\n", snap.URI, snap.Label)
		return nil

	case "unpin":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite controls unpin <control-uri>")
		}
		var res control.ControlUnpinResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/controls/unpin", control.ControlPinRequest{ControlURI: strings.TrimSpace(args[1])}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "unpinned %s (%d remaining)\n", res.Unpinned, len(res.Pinned))
		return nil

	case "undo":
		fs := newFlagSet("controls undo")
		appID := fs.String("app", "", "optional app ID filter")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		ledgerID := ""
		if fs.NArg() > 0 {
			ledgerID = strings.TrimSpace(fs.Arg(0))
		}
		var entry appkit.LedgerEntry
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/controls/undo", control.ControlUndoRequest{
			LedgerID: ledgerID,
			AppID:    strings.TrimSpace(*appID),
		}, &entry); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(entry)
			return nil
		}
		fmt.Fprintf(a.out, "undone %s (%s)\n", entry.ID, entry.ActionURI)
		return nil

	default:
		return control.ErrInvalidArg("unknown controls subcommand: " + sub + " (use list|inspect|invoke|pin|unpin|undo)")
	}
}
