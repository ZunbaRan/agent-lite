package mcpserver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/plugin"
	"agentlite/internal/plugindsl"
	"agentlite/internal/sysmgr"
)

const (
	builtinArtifactStudioCatalogLine   = "- module:artifact-studio (Artifacts Studio): Create, revise, validate, review, and share interactive Docs, Design (.html), Design System (tokens.json), Slides, Sheets, Whiteboard, and Verify artifacts via artifact_studio.\n"
	builtinArtifactsBuilderCatalogLine = "- module:artifacts-builder (Artifacts Builder): Build 100% offline pure-Go React 18 TSX + Three.js + Recharts + D3 + Mermaid + Twind + reactive SQLite micro-applications and promote them to .almod v3 desktop modules via artifact_builder.\n"
)

func normalizeModuleSkillID(id string) string {
	clean := strings.TrimSpace(id)
	for _, pfx := range []string{"module:", "plugin:", "app:"} {
		if strings.HasPrefix(clean, pfx) {
			clean = strings.TrimSpace(strings.TrimPrefix(clean, pfx))
			break
		}
	}
	switch clean {
	case "artifact-builder", "artifact_builder", "artifacts_builder":
		return appbuilder.BuiltinModuleID
	case "artifacts-studio", "artifact_studio", "artifacts_studio":
		return oabridge.BuiltinModuleID
	case "intelligent-ui", "intelligent_ui":
		return "readex"
	}
	return clean
}

func (s *Server) readBuiltinStudioSkillFallback(id string) (string, string, bool) {
	clean := normalizeModuleSkillID(id)
	switch clean {
	case oabridge.BuiltinModuleID:
		if !s.isArtifactStudioEnabled() {
			return "", "", false
		}
		files, err := oabridge.BuiltinModuleFiles()
		if err != nil || len(files["SKILL.md"]) == 0 {
			return "", "", false
		}
		return oabridge.BuiltinModuleID, string(files["SKILL.md"]), true
	case appbuilder.BuiltinModuleID:
		if !s.isArtifactBuilderEnabled() {
			return "", "", false
		}
		return appbuilder.BuiltinModuleID, appbuilder.BuiltinSkillMarkdown(), true
	default:
		return "", "", false
	}
}

func (s *Server) builtinModuleCatalogFallback() string {
	var sb strings.Builder
	if s.isArtifactStudioEnabled() {
		sb.WriteString(builtinArtifactStudioCatalogLine)
	}
	if s.isArtifactBuilderEnabled() {
		sb.WriteString(builtinArtifactsBuilderCatalogLine)
	}
	if sb.Len() == 0 {
		return ""
	}
	return "\nInstalled Modules:\n" + sb.String()
}

var validBGTaskID = regexp.MustCompile(`^bg-[0-9]{1,8}$`)

// SetSkillRuntime wires progressive on-demand skill loading (skill_read) to
// built-in skills, user skills under <agentDir>/skills/, and installed L2
// plugins under <pluginsDir>/.
func (s *Server) SetSkillRuntime(agentDir, pluginsDir string, disabledSkills, disabledApps func() map[string]bool) {
	s.agentDir = agentDir
	if pluginsDir != "" {
		s.pluginsDir = pluginsDir
	}
	s.disabledSkills = disabledSkills
	s.disabledApps = disabledApps
}

type skillReadIn struct {
	ID string `json:"id" jsonschema:"skill ID (e.g. module:artifact-studio, plugin:<id>); empty to list"`
}

func (s *Server) addSkillTools() {
	add(s, "skill_read", "Load full instructions for a skill or L2 plugin on demand.",
		func(_ context.Context, in skillReadIn) (*Result, any, error) {
			id := strings.TrimSpace(in.ID)
			var disSkills, disApps map[string]bool
			if s.disabledSkills != nil {
				disSkills = s.disabledSkills()
			}
			if s.disabledApps != nil {
				disApps = s.disabledApps()
			}
			store := sysmgr.NewSkillStore(s.agentDir)
			var plugReg *plugin.Registry
			if s.pluginsDir != "" {
				plugReg = plugin.NewRegistry(s.pluginsDir, nil)
			}

			if id == "" {
				var sb strings.Builder
				sb.WriteString("Available skills (call skill_read with one ID):\n")
				sb.WriteString(store.CatalogSection(disSkills))
				if plugReg != nil {
					sb.WriteString(plugReg.CatalogSection(disApps))
				}
				if msp, ok := s.moduleCtrl.(ModuleSkillProvider); ok {
					sb.WriteString(msp.ModuleSkillCatalogSection())
				} else {
					sb.WriteString(s.builtinModuleCatalogFallback())
				}
				if s.appContainer != nil {
					sb.WriteString(s.appContainer.SkillCatalogSection())
				}
				return textResult(sb.String(), nil)
			}

			// 0a. Unified AppKit application skill (app:<id> namespace — never overwrites user skills)
			if strings.HasPrefix(id, "app:") && s.appContainer != nil {
				if appID, content, found := s.appContainer.ReadAppSkill(id); found {
					return textResult(content, map[string]any{"id": "app:" + appID, "source": "appkit"})
				}
			}

			// 0. Installed Module bundled skill (module:<id> namespace — never overwrites user skills)
			if strings.HasPrefix(id, "module:") {
				if msp, ok := s.moduleCtrl.(ModuleSkillProvider); ok {
					if skID, content, found := msp.ReadModuleSkill(strings.TrimPrefix(id, "module:")); found {
						return textResult(content, map[string]any{"id": "module:" + skID, "source": "module"})
					}
				} else if skID, content, found := s.readBuiltinStudioSkillFallback(id); found {
					return textResult(content, map[string]any{"id": "module:" + skID, "source": "module"})
				}
			}

			// 1. Installed L2 plugin playbook (plugin:<id> or direct plugin ID)
			if plugReg != nil {
				pid := strings.TrimPrefix(id, "plugin:")
				if p, ok := plugReg.Get(pid); ok && !p.Builtin && !disApps[p.Manifest.ID] && !disApps[p.Manifest.PrimaryView] {
					return textResult(formatPluginSkill(p), map[string]any{"id": "plugin:" + p.Manifest.ID, "source": "plugin"})
				}
			}

			// 2. Built-in or user skill
			if sk, ok := store.Read(id, disSkills); ok {
				return textResult(sk.Content, map[string]any{"id": sk.ID, "source": sk.Source})
			}

			// 2b. Fallback lookup for module or appkit skill by bare ID or plugin:/module:/app: alias without overwriting user skills
			bareID := normalizeModuleSkillID(id)
			if msp, ok := s.moduleCtrl.(ModuleSkillProvider); ok {
				if skID, content, found := msp.ReadModuleSkill(bareID); found {
					return textResult(content, map[string]any{"id": "module:" + skID, "source": "module"})
				}
			} else if skID, content, found := s.readBuiltinStudioSkillFallback(bareID); found {
				return textResult(content, map[string]any{"id": "module:" + skID, "source": "module"})
			}
			if s.appContainer != nil {
				if appID, content, found := s.appContainer.ReadAppSkill(bareID); found {
					return textResult(content, map[string]any{"id": "app:" + appID, "source": "appkit"})
				}
			}

			// 3. Actionable fallback: list valid skill IDs so the model can self-recover in 1 step
			var sb strings.Builder
			fmt.Fprintf(&sb, "unknown or disabled skill %q. Available skills:\n", id)
			sb.WriteString(store.CatalogSection(disSkills))
			if plugReg != nil {
				sb.WriteString(plugReg.CatalogSection(disApps))
			}
			if msp, ok := s.moduleCtrl.(ModuleSkillProvider); ok {
				sb.WriteString(msp.ModuleSkillCatalogSection())
			} else if s.isArtifactStudioEnabled() {
				sb.WriteString("\nInstalled Modules:\n" + builtinArtifactStudioCatalogLine)
			}
			if s.appContainer != nil {
				sb.WriteString(s.appContainer.SkillCatalogSection())
			}
			return fail("%s", sb.String())
		})

	addUI(s, "bg_task_read", "Read the output deliverable file from a completed background task.",
		func(_ context.Context, in struct {
			TaskID string `json:"task_id" jsonschema:"task ID (e.g. bg-1)"`
		}) (*Result, any, error) {
			id := strings.TrimSpace(in.TaskID)
			if !validBGTaskID.MatchString(id) {
				return fail("invalid task_id %q (expected bg-<number>, e.g. bg-1)", id)
			}
			var candidates []string
			if s.bgTaskLookup != nil {
				if outPath, ok := s.bgTaskLookup(id); ok {
					outPath = filepath.Clean(strings.TrimSpace(outPath))
					if filepath.IsAbs(outPath) {
						candidates = append(candidates, outPath)
					}
				}
			}
			if s.bgArtifactDir != "" {
				candidates = append(candidates, filepath.Join(s.bgArtifactDir, id, "result.md"))
			}
			if len(candidates) == 0 {
				return fail("background task artifact directory is not configured")
			}
			var (
				b       []byte
				readErr error
				used    string
			)
			for _, p := range candidates {
				data, err := os.ReadFile(p)
				if err == nil {
					b = data
					used = p
					readErr = nil
					break
				}
				readErr = err
			}
			if readErr != nil {
				return fail("could not read background task %s output: %v", id, readErr)
			}
			const maxRunes = 12000
			txt := string(b)
			if r := []rune(txt); len(r) > maxRunes {
				txt = string(r[:maxRunes]) + "\n…(truncated)"
			}
			return textResult(txt, map[string]any{"task_id": id, "path": used, "bytes": len(b)})
		})
}

func formatPluginSkill(p plugin.Plugin) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Plugin: %s (%s)\n", p.Manifest.Name, p.Manifest.ID)
	fmt.Fprintf(&sb, "- Primary view: %s | Tone: %s\n", p.Manifest.PrimaryView, p.Manifest.Tone)
	if p.Manifest.Description != "" {
		fmt.Fprintf(&sb, "- Description: %s\n", p.Manifest.Description)
	}
	if p.SkillMD != "" {
		sb.WriteString("\n## Instructions\n")
		sb.WriteString(strings.TrimSpace(p.SkillMD))
		sb.WriteString("\n")
	}
	if p.SchemaPath != "" {
		if sch, err := plugindsl.LoadSchema(p.SchemaPath); err == nil && len(sch.Collections) > 0 {
			sb.WriteString("\n## Collections & Fields (for plugin_records / updates)\n")
			for _, col := range sch.Collections {
				var flds []string
				for _, f := range col.Fields {
					desc := f.Name + ":" + f.Type
					if len(f.Options) > 0 {
						desc += "[" + strings.Join(f.Options, "|") + "]"
					}
					flds = append(flds, desc)
				}
				fmt.Fprintf(&sb, "- %s: %s\n", col.Name, strings.Join(flds, ", "))
			}
		}
	}
	if p.ViewsPath != "" {
		if vs, err := plugindsl.LoadViews(p.ViewsPath); err == nil && len(vs.Views) > 0 {
			sb.WriteString("\n## Views\n")
			for _, vw := range vs.Views {
				fmt.Fprintf(&sb, "- %s (%s, collection=%s, title_field=%s)\n", vw.ID, vw.Template, vw.Collection, vw.TitleField)
			}
		}
	}
	return sb.String()
}
