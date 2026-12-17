package modules

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"agentlite/pkg/appkit"
)

// ManifestActionInvoker bridges a declared module ActionSpec to its runtime handler
// (in-process native Go, sidecar supervisor, storage engine, or LLM prompt).
type ManifestActionInvoker func(ctx appkit.ActionContext, action ActionSpec, args map[string]any) (appkit.ActionResult, error)

// ToAppDescriptor projects a parsed ManifestV2 (v1, v2, or v3 .almod) into a unified
// appkit.AppDescriptor so collections, actions, native detachable controls, WebView
// pages, and SKILL.md mount automatically into appkit.Container.
func ToAppDescriptor(m ManifestV2, moduleDir, skillMD string, invoke ManifestActionInvoker) appkit.AppDescriptor {
	if strings.TrimSpace(skillMD) == "" {
		skillMD = strings.TrimSpace(m.SkillMarkdown)
		if skillMD == "" && moduleDir != "" {
			rel := strings.TrimSpace(m.Skill.Entry)
			if rel == "" {
				rel = "SKILL.md"
			}
			if safePath(rel) {
				if raw, err := os.ReadFile(filepath.Join(moduleDir, filepath.FromSlash(rel))); err == nil {
					skillMD = strings.TrimSpace(string(raw))
				}
			}
		}
	}

	desc := appkit.AppDescriptor{
		ID:          m.ID,
		Name:        m.Name,
		Version:     m.Version,
		Description: m.Description,
		Seed:        m.Seed,
		Icon:        m.Icon,
		Collections: m.Collections,
		SkillMD:     skillMD,
	}
	if desc.Name == "" {
		desc.Name = m.ID
	}

	for _, act := range m.Actions {
		act := act
		risk := appkit.NormalizeRisk(appkit.RiskTier(act.Risk), act.ReadOnly)
		var inSchema json.RawMessage
		if moduleDir != "" && act.InputSchema != "" && safePath(act.InputSchema) {
			if raw, err := os.ReadFile(filepath.Join(moduleDir, filepath.FromSlash(act.InputSchema))); err == nil && json.Valid(raw) {
				inSchema = raw
			}
		}
		desc.Actions = append(desc.Actions, appkit.ActionSpec{
			Name:        act.Name,
			Description: act.Description,
			InputSchema: inSchema,
			Risk:        risk,
			ExposeAgent: act.ExposeToAgent,
			Handler: func(ctx appkit.ActionContext, args map[string]any) (appkit.ActionResult, error) {
				if invoke != nil {
					return invoke(ctx, act, args)
				}
				return appkit.ActionResult{
					OK:      true,
					Summary: act.Name + " executed",
					Data:    args,
				}, nil
			},
		})
	}

	for _, ctrl := range m.Controls {
		desc.Controls = append(desc.Controls, appkit.ControlSpec{
			ID:             ctrl.ID,
			Kind:           ctrl.Kind,
			Label:          ctrl.Label,
			Subtitle:       ctrl.Subtitle,
			Action:         ctrl.Action,
			DefaultArgs:    ctrl.DefaultArgs,
			BindKVKey:      ctrl.BindKVKey,
			BindCountQuery: ctrl.BindCountQuery,
			Detachable:     ctrl.Detachable,
			CompactSize:    ctrl.CompactSize,
		})
	}

	for _, pg := range m.Pages {
		kind := "native"
		if strings.TrimSpace(pg.Entry) != "" {
			kind = "webview"
		}
		desc.Surfaces = append(desc.Surfaces, appkit.SurfaceViewSpec{
			ID:         pg.ID,
			Title:      pg.Title,
			Subtitle:   pg.Subtitle,
			Kind:       kind,
			Entry:      pg.Entry,
			Board:      pg.Board,
			Detachable: pg.Surface.Enabled,
			DefaultW:   pg.Surface.Width,
			DefaultH:   pg.Surface.Height,
		})
	}

	return desc
}
