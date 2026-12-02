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

type pluginValidateIn struct {
	Bundle plugindsl.Bundle `json:"bundle" jsonschema:"L2 plugin bundle with manifest, schema, views, and optional skill_md"`
}

type pluginCreateIn struct {
	Template string            `json:"template,omitempty" jsonschema:"optional golden template shortcut: ledger|habits|crm (installs immediately if bundle is omitted)"`
	Bundle   *plugindsl.Bundle `json:"bundle,omitempty" jsonschema:"custom L2 plugin bundle (manifest, schema, views, skill_md, seed_records)"`
	Open     *bool             `json:"open,omitempty" jsonschema:"open the new app card immediately after install (default true)"`
}

type pluginRecordsIn struct {
	Action     string         `json:"action" jsonschema:"list|create|update|delete"`
	Collection string         `json:"collection" jsonschema:"collection name from the plugin's schema.pb.json"`
	ID         string         `json:"id,omitempty" jsonschema:"record ID for update or delete"`
	Data       map[string]any `json:"data,omitempty" jsonschema:"field values for create or update"`
}

func (s *Server) addPluginTools() {
	add(s, "plugin_templates", "List golden L2 self-built App templates (ledger, habits, crm), or inspect one full bundle JSON to adapt.",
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

	add(s, "plugin_validate", "Validate an L2 plugin bundle (manifest + schema + views) before installing; returns actionable errors if invalid.",
		func(_ context.Context, in pluginValidateIn) (*Result, any, error) {
			if err := plugindsl.ValidateBundle(in.Bundle); err != nil {
				return fail("%v", err)
			}
			return textResult("OK: bundle is valid", map[string]any{"valid": true, "id": in.Bundle.Manifest.ID})
		})

	add(s, "plugin_create", "Create or update an L2 self-built App (manifest.json + schema.pb.json + views.json + skill.md), create its PocketBase collections, seed sample data, and open its native desktop card immediately.",
		func(ctx context.Context, in pluginCreateIn) (*Result, any, error) {
			if s.pluginsDir == "" || s.pb == nil {
				return fail("L2 plugin runtime is not configured in this session")
			}
			var bundle plugindsl.Bundle
			switch {
			case in.Bundle != nil:
				bundle = *in.Bundle
			case in.Template != "":
				found := false
				for _, t := range plugindsl.GoldenTemplates() {
					if t.Manifest.ID == in.Template {
						bundle = t
						found = true
						break
					}
				}
				if !found {
					return fail("unknown template %q; valid: ledger, habits, crm", in.Template)
				}
			default:
				return fail("provide either bundle or template (ledger|habits|crm)")
			}

			dir, err := plugindsl.InstallBundle(s.pluginsDir, bundle)
			if err != nil {
				return fail("%v", err)
			}
			if err := s.pb.EnsureSchema(ctx, bundle.Schema); err != nil {
				return fail("schema setup failed: %v", err)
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

			openNow := in.Open == nil || *in.Open
			inst := ""
			if openNow && s.UI != nil {
				inst, _, _ = s.UI.OpenFragment(bundle.Manifest.PrimaryView, nil)
			}
			return textResult(
				fmt.Sprintf("installed L2 app %q (%s) in %s (%d seed records, mode=%s)", bundle.Manifest.Name, bundle.Manifest.PrimaryView, dir, seeded, s.pb.Mode()),
				map[string]any{
					"id":           bundle.Manifest.ID,
					"primary_view": bundle.Manifest.PrimaryView,
					"instance":     inst,
					"seeded":       seeded,
					"storage_mode": s.pb.Mode(),
				},
			)
		})

	add(s, "plugin_records", "List, create, update, or delete records in an L2 plugin's collection. Delete asks the user to confirm.",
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
				return fail("action must be list|create|update|delete, got %q", in.Action)
			}
		})
}
