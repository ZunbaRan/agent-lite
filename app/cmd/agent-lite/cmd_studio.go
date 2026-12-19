package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"agentlite/internal/control"
	"agentlite/internal/modules/oabridge"
)

func (a *cliApp) cmdStudio(args []string) error {
	sub := "scan"
	rest := args
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		rest = args[1:]
	}
	switch sub {
	case "scan":
		target := "."
		if len(rest) > 0 {
			target = rest[0]
		}
		abs, err := filepath.Abs(target)
		if err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		items := oabridge.ScanWorkspaceArtifacts(abs)
		if a.opts.JSON {
			a.emitJSON(map[string]any{"ok": true, "workspace": abs, "artifacts": items})
			return nil
		}
		for _, it := range items {
			fmt.Fprintf(a.out, "%-14s  %-28s  %s\n", it.Type, it.Title, it.Root)
		}
		return nil

	case "check", "inspect":
		if len(rest) == 0 {
			return control.ErrInvalidArg("usage: agent-lite studio " + sub + " <artifact-dir>")
		}
		abs, err := filepath.Abs(rest[0])
		if err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		typ := oabridge.DetectType(abs)
		if typ == "" {
			return control.ErrNotFound("no studio artifact marker found in " + abs)
		}
		srv := oabridge.NewServer(nil, "", nil)
		defer srv.Close()

		chk, cerr := srv.Check(abs)
		if cerr != nil {
			return control.ErrInternal(cerr.Error())
		}
		title := oabridge.ReadIndexTitle(abs, typ)
		out := map[string]any{
			"ok":       chk.Problems == 0,
			"root":     abs,
			"type":     typ,
			"title":    title,
			"check":    chk,
			"comments": []oabridge.CommentThread{},
		}
		if threads, terr := srv.AgentCommentsRead(abs, true); terr == nil && threads != nil {
			out["comments"] = threads
		}
		if rawShare, rerr := os.ReadFile(filepath.Join(abs, ".sharing.json")); rerr == nil {
			var shareObj map[string]any
			if json.Unmarshal(rawShare, &shareObj) == nil {
				out["sharing"] = shareObj
			}
		}
		if sub == "inspect" {
			switch typ {
			case oabridge.TypeSheets:
				if overview, serr := srv.AgentSheetRead(abs, map[string]any{"kind": "readSheets"}, nil); serr == nil {
					out["sheet_overview"] = overview
					sheetCells := map[string]any{}
					if sheetsArr, ok := overview["sheets"].([]any); ok {
						for _, sItem := range sheetsArr {
							if sm, ok := sItem.(map[string]any); ok {
								if sName, _ := sm["name"].(string); sName != "" {
									if cells, cerr := srv.AgentSheetRead(abs, map[string]any{
										"kind":  "readCells",
										"sheet": sName,
										"range": "A1:M40",
									}, nil); cerr == nil {
										sheetCells[sName] = cells
									}
								}
							}
						}
					}
					out["sheet_cells"] = sheetCells
				}
			case oabridge.TypeWhiteboard:
				if elems, derr := srv.AgentDBRead(abs, "elements"); derr == nil {
					out["elements"] = elems
				}
				if meta, merr := srv.AgentDBRead(abs, "board/meta"); merr == nil {
					out["board_meta"] = meta
				}
			}
		}
		if a.opts.JSON {
			a.emitJSON(out)
			return nil
		}
		fmt.Fprintf(a.out, "%s (%s) — problems=%d\n", title, typ, chk.Problems)
		for _, f := range chk.Findings {
			fmt.Fprintf(a.out, "  [%s] %s: %s\n", f.Level, f.File, f.Message)
		}
		return nil

	default:
		return control.ErrInvalidArg("unknown studio subcommand: " + sub + " (expected scan, check, or inspect)")
	}
}
