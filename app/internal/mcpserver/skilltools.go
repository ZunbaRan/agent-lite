package mcpserver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"agentlite/internal/plugin"
	"agentlite/internal/plugindsl"
	"agentlite/internal/sysmgr"
)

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
	ID string `json:"id" jsonschema:"skill ID from the Skills index (e.g. agent-lite-design, agent-lite-app-builder, agent-lite-proactive, plugin:<app-id>, or a user skill ID); omit or pass empty string to list available skills"`
}

func (s *Server) addSkillTools() {
	add(s, "skill_read", "Load the full instructions for a specialized skill or installed L2 plugin on demand (progressive disclosure). Call BEFORE designing rich cards, building/editing apps, or running proactive onboarding.",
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
				return textResult(sb.String(), nil)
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

			// 3. Actionable fallback: list valid skill IDs so the model can self-recover in 1 step
			var sb strings.Builder
			fmt.Fprintf(&sb, "unknown or disabled skill %q. Available skills:\n", id)
			sb.WriteString(store.CatalogSection(disSkills))
			if plugReg != nil {
				sb.WriteString(plugReg.CatalogSection(disApps))
			}
			return fail("%s", sb.String())
		})

	addUI(s, "bg_task_read", "Read the full deliverable file (result.md) produced by a completed background task (strictly sandboxed to the bgworker artifact folder).",
		func(_ context.Context, in struct {
			TaskID string `json:"task_id" jsonschema:"background task ID such as bg-1"`
		}) (*Result, any, error) {
			id := strings.TrimSpace(in.TaskID)
			if !validBGTaskID.MatchString(id) {
				return fail("invalid task_id %q (expected bg-<number>, e.g. bg-1)", id)
			}
			if s.bgArtifactDir == "" {
				return fail("background task artifact directory is not configured")
			}
			p := filepath.Join(s.bgArtifactDir, id, "result.md")
			b, err := os.ReadFile(p)
			if err != nil {
				return fail("could not read background task %s output: %v", id, err)
			}
			const maxRunes = 12000
			txt := string(b)
			if r := []rune(txt); len(r) > maxRunes {
				txt = string(r[:maxRunes]) + "\n…(truncated)"
			}
			return textResult(txt, map[string]any{"task_id": id, "bytes": len(b)})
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
