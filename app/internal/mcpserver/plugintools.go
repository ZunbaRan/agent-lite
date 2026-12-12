package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agentlite/internal/pbhost"
	"agentlite/internal/plugindsl"
)

// SetPluginRuntime enables L2 self-built App tools (plugin_create,
// plugin_records) backed by pluginsDir and the on-demand pbhost runtime.
func (s *Server) SetPluginRuntime(pluginsDir string, pb *pbhost.Host, onReload func()) {
	s.pluginsDir = pluginsDir
	s.pb = pb
	s.onPluginReload = onReload
}

type pluginTemplatesIn struct {
	Template string `json:"template,omitempty" jsonschema:"optional template ID to inspect in full: ledger|habits|crm"`
}

type pluginRecordsIn struct {
	Action     string         `json:"action" jsonschema:"list|query|search|create|update|delete"`
	Collection string         `json:"collection" jsonschema:"collection"`
	ID         string         `json:"id,omitempty" jsonschema:"record ID"`
	Data       map[string]any `json:"data,omitempty" jsonschema:"fields"`
	Query      string         `json:"query,omitempty" jsonschema:"FTS5 search"`
	Filter     map[string]any `json:"filter,omitempty" jsonschema:"field filters"`
	Limit      int            `json:"limit,omitempty" jsonschema:"max rows"`
	Offset     int            `json:"offset,omitempty" jsonschema:"skip rows"`
}

type pluginUninstallIn struct {
	ID         string `json:"id" jsonschema:"user-created custom app ID to uninstall (e.g. reading-list, ledger); built-in apps are rejected"`
	DeleteData *bool  `json:"delete_data,omitempty" jsonschema:"also delete this app's exclusive local data collections (default true)"`
}

// Compact forgiving schemas for plugin_validate and plugin_create (zero
// additionalProperties:false rejection on harmless extra fields like view.label).
var pluginValidateSchema = json.RawMessage(`{
  "type": "object",
  "required": ["bundle"],
  "properties": {
    "bundle": {"type": "object", "description": "L2 plugin bundle: {manifest, schema, views, skill_md?, seed_records?}"}
  }
}`)

var pluginCreateSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "template": {"type": "string", "description": "optional golden template shortcut: ledger|habits|crm"},
    "bundle": {
      "type": "object",
      "description": "custom L2 bundle: {manifest:{id,name,description?,tone(V6 Seed),icon(Lucide icon: wallet|flame|book-open|droplet|briefcase|calendar|chart-bar|heart|shopping-cart|utensils|dumbbell|plane|music|camera|bookmark|target|lightbulb|coffee|folder|star|zap|users|clock|tag|layers),primary_view?(Card 2 functional view),splash_view?(Card 1 poster splash view, e.g. <id>:home),board?:{id,title,desc?,slots:[{fragment_id,label,row,col_span}]}}, schema:{collections:[{name,fields:[{name,type:text|number|bool|date|select,options?}]}]}, views:{views:[{id,title,template:splash|master_detail|summary,collection?,preferred_width?(360 mobile or 480-620 wide),kicker?,headline?,subtitle?,cta_label?,target_view?,art_kind?,quick_links?:[{label,target_view}],title_field?,subtitle_field?,badge_field?,value_field?,value_prefix?,check_field?,filter_field?,summary_kpis?:[{label,op:count|sum|avg|count_true|max|min,field?,prefix?,suffix?}],quick_add?:[{field,placeholder?}],detail_fields?:[]}]}, skill_md?, seed_records?:{<collection>:[{...}]}}"
    },
    "open": {"type": "boolean", "description": "open primary view after install (default true)"},
    "dry_run": {"type": "boolean", "description": "if true, only normalize & validate without installing"}
  }
}`)

func (s *Server) addPluginTools() {
	addStudio(s, "plugin_templates", "List golden L2 self-built App templates (ledger, habits, crm), or inspect one full bundle JSON to adapt.",
		func(_ context.Context, in pluginTemplatesIn) (*Result, any, error) {
			tpls := plugindsl.GoldenTemplates()
			if in.Template != "" {
				for _, t := range tpls {
					if t.Manifest.ID == in.Template {
						b, _ := json.MarshalIndent(t, "", "  ")
						return textResult(string(b), t)
					}
				}
				return fail("unknown template %q; valid: ledger, habits, crm", in.Template)
			}
			var lines []string
			for _, t := range tpls {
				lines = append(lines, fmt.Sprintf("- %s (%s): %s [view=%s]", t.Manifest.ID, t.Manifest.Name, t.Manifest.Description, t.Manifest.PrimaryView))
			}
			return textResult(strings.Join(lines, "\n"), nil)
		})

	validateHandler := func(_ context.Context, raw json.RawMessage) (*Result, error) {
		var env struct {
			Bundle json.RawMessage `json:"bundle"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || len(env.Bundle) == 0 {
			res, _, _ := fail("bundle is required")
			return res, nil
		}
		bundle, _, err := plugindsl.ParseBundleFlexible(env.Bundle)
		if err != nil {
			res, _, _ := fail("%v", err)
			return res, nil
		}
		if err := plugindsl.ValidateBundle(bundle); err != nil {
			res, _, _ := fail("%v", err)
			return res, nil
		}
		res, _, _ := textResult("OK: bundle is valid", map[string]any{"valid": true, "id": bundle.Manifest.ID})
		return res, nil
	}
	addStudioRaw(s, "plugin_validate", "Validate an L2 plugin bundle (manifest + schema + views) before installing; returns actionable errors if invalid.", pluginValidateSchema, validateHandler)
	addWorkerRaw(s, "plugin_validate", "Validate an L2 plugin bundle (manifest + schema + views) before installing; returns actionable errors if invalid.", pluginValidateSchema, validateHandler)

	makeCreateHandler := func(defaultOpen bool) func(context.Context, json.RawMessage) (*Result, error) {
		return func(ctx context.Context, raw json.RawMessage) (*Result, error) {
			var env struct {
				Template string          `json:"template"`
				Bundle   json.RawMessage `json:"bundle"`
				Open     *bool           `json:"open"`
				DryRun   bool            `json:"dry_run"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				res, _, _ := fail("invalid plugin_create arguments: %v", err)
				return res, nil
			}
			if !env.DryRun && (s.pluginsDir == "" || s.pb == nil) {
				res, _, _ := fail("L2 plugin runtime is not configured in this session")
				return res, nil
			}
			var bundle plugindsl.Bundle
			switch {
			case len(env.Bundle) > 0 && string(env.Bundle) != "null":
				var err error
				bundle, _, err = plugindsl.ParseBundleFlexible(env.Bundle)
				if err != nil {
					res, _, _ := fail("%v", err)
					return res, nil
				}
			case env.Template != "":
				found := false
				for _, t := range plugindsl.GoldenTemplates() {
					if t.Manifest.ID == env.Template {
						bundle = t
						found = true
						break
					}
				}
				if !found {
					res, _, _ := fail("unknown template %q; valid: ledger, habits, crm", env.Template)
					return res, nil
				}
				plugindsl.NormalizeBundle(&bundle)
			default:
				res, _, _ := fail("provide either bundle or template (ledger|habits|crm)")
				return res, nil
			}

			if env.DryRun {
				if err := plugindsl.ValidateBundle(bundle); err != nil {
					res, _, _ := fail("%v", err)
					return res, nil
				}
				res, _, _ := textResult("OK: bundle is valid (dry_run)", map[string]any{"valid": true, "id": bundle.Manifest.ID})
				return res, nil
			}

			dir, err := plugindsl.InstallBundle(s.pluginsDir, bundle)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			if err := s.pb.EnsureSchema(ctx, bundle.Schema); err != nil {
				res, _, _ := fail("schema setup failed: %v", err)
				return res, nil
			}

			seeded := 0
			for col, rows := range bundle.SeedRecords {
				existing, _ := s.pb.List(ctx, col)
				if len(existing) > 0 {
					continue // idempotent: never duplicate seed records on updates
				}
				for _, row := range rows {
					if _, err := s.pb.Create(ctx, col, row); err == nil {
						seeded++
					}
				}
			}

			if s.onPluginReload != nil {
				s.onPluginReload()
			}

			openNow := defaultOpen
			if env.Open != nil {
				openNow = *env.Open
			}
			inst := ""
			if openNow && s.UI != nil {
				inst, _, _ = s.UI.OpenFragment(bundle.Manifest.PrimaryView, nil)
			}
			res, _, _ := textResult(
				fmt.Sprintf("installed L2 app %q (%s) in %s (%d seed records, mode=%s)", bundle.Manifest.Name, bundle.Manifest.PrimaryView, dir, seeded, s.pb.Mode()),
				map[string]any{
					"id":           bundle.Manifest.ID,
					"primary_view": bundle.Manifest.PrimaryView,
					"instance":     inst,
					"seeded":       seeded,
					"storage_mode": s.pb.Mode(),
				},
			)
			return res, nil
		}
	}
	addStudioRaw(s, "plugin_create", "Create or update an L2 self-built App (manifest.json + schema.pb.json + views.json + skill.md), create its PocketBase collections, seed sample data, and open its native desktop card immediately.", pluginCreateSchema, makeCreateHandler(true))
	addWorkerRaw(s, "plugin_create", "Create or update an L2 self-built App in the background (manifest.json + schema.pb.json + views.json + skill.md), set up PocketBase collections, and seed sample data without stealing foreground focus.", pluginCreateSchema, makeCreateHandler(false))

	addStudioUI(s, "plugin_uninstall", "Uninstall a user-created custom L2 App cleanly (removes plugin files, unregisters capabilities, closes open windows, and optionally removes its exclusive data collections). Strictly refuses built-in first-party apps; asks the user to confirm.",
		func(ctx context.Context, in pluginUninstallIn) (*Result, any, error) {
			if strings.TrimSpace(in.ID) == "" {
				return fail("id is required")
			}
			if s.pluginsDir == "" {
				return fail("L2 plugin runtime is not configured in this session")
			}
			info, err := plugindsl.InspectInstalledBundle(s.pluginsDir, in.ID)
			if err != nil {
				return fail("%v", err)
			}
			deleteData := true
			if in.DeleteData != nil {
				deleteData = *in.DeleteData
			}
			items := []string{
				fmt.Sprintf("Custom app: %s (%s)", info.Name, info.ID),
			}
			if deleteData && len(info.ExclusiveCollections) > 0 {
				items = append(items, "Delete data collections: "+strings.Join(info.ExclusiveCollections, ", "))
			} else if len(info.AllCollections) > 0 {
				items = append(items, "Keep data collections on disk: "+strings.Join(info.AllCollections, ", "))
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("Uninstall custom app %q?", info.Name),
				Items: items,
				Verb:  "Uninstall",
			}) {
				return textResult("rejected by user", nil)
			}
			removed, err := plugindsl.UninstallBundle(s.pluginsDir, info.ID)
			if err != nil {
				return fail("%v", err)
			}
			var deletedCols []string
			if deleteData && s.pb != nil {
				for _, col := range removed.ExclusiveCollections {
					if err := s.pb.DeleteCollection(ctx, col); err != nil {
						return fail("plugin files removed, but failed to delete collection %q: %v", col, err)
					}
					deletedCols = append(deletedCols, col)
				}
			}
			if s.onPluginReload != nil {
				s.onPluginReload()
			}
			msg := fmt.Sprintf("uninstalled custom app %q (%s)", removed.Name, removed.ID)
			if len(deletedCols) > 0 {
				msg += fmt.Sprintf(" and deleted collections: %s", strings.Join(deletedCols, ", "))
			} else if !deleteData && len(removed.AllCollections) > 0 {
				msg += " (data collections kept on disk)"
			}
			return textResult(msg, map[string]any{
				"id":                  removed.ID,
				"name":                removed.Name,
				"deleted_collections": deletedCols,
				"data_deleted":        deleteData,
			})
		})

	add(s, "plugin_records", "List, query/search, create, update, or delete L2 plugin records. Delete asks to confirm.",
		func(ctx context.Context, in pluginRecordsIn) (*Result, any, error) {
			if s.pb == nil {
				return fail("L2 storage runtime is not configured")
			}
			if strings.TrimSpace(in.Collection) == "" {
				return fail("collection is required")
			}
			switch in.Action {
			case "list":
				recs, err := s.pb.List(ctx, in.Collection)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(recs)
				return textResult(fmt.Sprintf("%d records in %s: %s", len(recs), in.Collection, string(b)), map[string]any{"records": recs})
			case "query", "search":
				recs, err := s.pb.Query(ctx, in.Collection, pbhost.QueryOpts{
					Search: in.Query,
					Filter: in.Filter,
					Limit:  in.Limit,
					Offset: in.Offset,
				})
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(recs)
				return textResult(fmt.Sprintf("%d matching records in %s: %s", len(recs), in.Collection, string(b)), map[string]any{"records": recs})
			case "create":
				rec, err := s.pb.Create(ctx, in.Collection, in.Data)
				if err != nil {
					return fail("%v", err)
				}
				return textResult(fmt.Sprintf("created record %s in %s", rec.ID, in.Collection), rec)
			case "update":
				if in.ID == "" {
					return fail("id is required for update")
				}
				rec, err := s.pb.Update(ctx, in.Collection, in.ID, in.Data)
				if err != nil {
					return fail("%v", err)
				}
				return textResult(fmt.Sprintf("updated record %s in %s", rec.ID, in.Collection), rec)
			case "delete":
				if in.ID == "" {
					return fail("id is required for delete")
				}
				if !s.confirm(ctx, ConfirmRequest{
					Title: fmt.Sprintf("Delete record in %s?", in.Collection),
					Items: []string{in.ID},
					Verb:  "Delete",
				}) {
					return textResult("rejected by user", nil)
				}
				if err := s.pb.Delete(ctx, in.Collection, in.ID); err != nil {
					return fail("%v", err)
				}
				return textResult(fmt.Sprintf("deleted record %s from %s", in.ID, in.Collection), nil)
			default:
				return fail("action must be list|query|search|create|update|delete, got %q", in.Action)
			}
		})
}
