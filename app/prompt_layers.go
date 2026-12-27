package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/plugin"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
	"agentlite/internal/shell"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
)

// The 4-layer prompt layout for sessions anchored to a project (spec 9):
//
//	L1  canonical system text: no USER.md, no user catalog, same for everyone
//	L2  the project's frozen <project_context> block of one prefix revision
//	L3  [member_profile], delivered as the first transcript message
//	L4  [project_update] and the rest of the dynamic tail
//
// The system prompt is L1 + "\n\n" + L2 and never changes during a session;
// L3 and L4 are appended to the transcript by pigo's prefix-freeze extension.

const artifactStudioCatalogLine = "- module:artifact-studio (Artifacts Studio): Create, revise, validate, review, and share Design (.dc.html), Design System, Slides, Sheets, Whiteboard, and Verify studio artifacts via artifact_studio.\n"

// buildCanonicalSystemPrompt renders L1 for profile ("bot" or "workbench").
// It reads nothing a member can change: {{skills}} is the built-in skill
// catalog, {{memory}} a constant pointing at [member_profile], and
// {{capabilities}} the built-in capability list.
func buildCanonicalSystemPrompt(profile string) string {
	tmpl := systemPrompt
	var excluded map[string]bool
	if profile == "workbench" {
		tmpl = workbenchSystemPrompt
		excluded = workbenchExcludedSkills
	}
	prompt := strings.Replace(tmpl, "{{skills}}", sysmgr.BuiltinSkillCatalog(excluded), 1)
	prompt = strings.Replace(prompt, "{{memory}}", promptlayer.CanonicalMemoryPlaceholder, 1)
	prompt = strings.Replace(prompt, "{{capabilities}}", capability.New().SystemList(), 1)
	return prompt
}

// buildPersonalAdditions renders the member's own catalog, which a canonical
// L1 leaves out: installed skills, the plugin and module catalogs, and the
// built-in skills the member turned off.
func buildPersonalAdditions(profile, agentDir, pluginsDir, settingPath string, dir *store.Dir, reg *capability.Registry, sh *shell.Shell) string {
	disabledSkills := loadDisabledSet(settingPath, dir, "skills")
	disabledApps := loadDisabledSet(settingPath, dir, "apps")
	var sb strings.Builder
	if user := sysmgr.NewSkillStore(agentDir).UserCatalogSection(disabledSkills); user != "" {
		sb.WriteString("Installed skills (load with skill_read):\n" + user)
	}
	if profile != "workbench" {
		if reg != nil {
			if cat := plugin.NewRegistry(pluginsDir, reg).CatalogSection(disabledApps); cat != "" {
				sb.WriteString("Installed plugins:\n" + cat)
			}
		}
		if sh != nil {
			if modCat := strings.TrimSpace(sh.ModuleSkillCatalogSection()); modCat != "" {
				sb.WriteString(modCat + "\n")
			}
		}
	} else if sh == nil {
		sb.WriteString(artifactStudioCatalogLine)
	} else if _, _, ok := sh.ReadModuleSkill(oabridge.BuiltinModuleID); ok {
		sb.WriteString(artifactStudioCatalogLine)
	}
	if off := sysmgr.DisabledBuiltinSkills(disabledSkills); len(off) > 0 {
		sb.WriteString("Built-in skills turned off (do not use): " + strings.Join(off, ", ") + "\n")
	}
	return strings.TrimSpace(sb.String())
}

// projectPromptLayers is what the backend factory needs for an anchored session.
type projectPromptLayers struct {
	// SystemPrompt is L1 + "\n\n" + L2, frozen for the session's life.
	SystemPrompt string
	// MemberProfile renders L3 from the current USER.md and project state.
	MemberProfile func() string
	// ProjectUpdate renders the [project_update] block, "" when nothing changed.
	ProjectUpdate func() string
}

// buildProjectPromptLayers assembles the layers of a session anchored to a
// project. An error means the frozen revision cannot be honoured; the caller
// then falls back to the v1 prompt.
func buildProjectPromptLayers(a shell.SessionAnchor, promptProfile, agentDir, pluginsDir, settingPath string, dir *store.Dir, memStore *memory.Store, reg *capability.Registry, sh *shell.Shell, projects project.Registry) (projectPromptLayers, error) {
	if !a.Anchored() {
		return projectPromptLayers{}, errors.New("session is not anchored to a project")
	}
	if memStore == nil || projects == nil {
		return projectPromptLayers{}, errors.New("project registry is not available")
	}
	st := projects.For(a.ProjectID)
	if st == nil {
		return projectPromptLayers{}, fmt.Errorf("project %q has no store", a.ProjectID)
	}
	// The enforced scope decides vault behaviour; a Kind-only label does not.
	inf, err := project.EnforcedInfoOf(context.Background(), st, a.ProjectID)
	if err != nil {
		return projectPromptLayers{}, err
	}
	block, err := st.Prefix(context.Background(), inf.ID, a.PrefixRev)
	if err != nil {
		return projectPromptLayers{}, err
	}
	if strings.TrimSpace(block.Text) == "" {
		return projectPromptLayers{}, fmt.Errorf("prefix revision %q of project %q is empty", a.PrefixRev, inf.ID)
	}

	// A project that became isolated after the thread was created is treated
	// as a vault for everything that is not frozen yet.
	layout := a.Layout
	if inf.EffScope == project.ScopeIsolated {
		layout = promptlayer.LayoutP2Vault
	}
	additions := ""
	if layout != promptlayer.LayoutP2Vault {
		// Read once: like the v1 system prompt, the catalog is fixed at spawn.
		additions = buildPersonalAdditions(promptProfile, agentDir, pluginsDir, settingPath, dir, reg, sh)
	}
	projectID, projectDir, rev := inf.ID, inf.Dir, block.Rev
	me := projects.Me()
	privateNotes := filepath.Join(memStore.Root(), "project_state", projectID, "private_notes.md")
	workDir := ""
	if a.Kind == "workbench" {
		workDir = a.WorkDir
	}
	role := func() string {
		if cur, err := st.Info(context.Background(), projectID); err == nil && cur.MyRole != "" {
			return string(cur.MyRole)
		}
		return string(inf.MyRole)
	}

	return projectPromptLayers{
		SystemPrompt: promptlayer.JoinPrefix(buildCanonicalSystemPrompt(promptProfile), block.Text),
		MemberProfile: func() string {
			opts := promptlayer.MemberProfileOpts{
				Layout:       layout,
				Handle:       me.Handle,
				DisplayName:  me.DisplayName,
				Role:         role(),
				ProjectDir:   projectDir,
				PrivateNotes: privateNotes,
				WorkDir:      workDir,
			}
			for _, f := range memStore.ListExternalFolders(projectID) {
				opts.ExternalFolders = append(opts.ExternalFolders, promptlayer.ExternalFolder{Label: f.Label, Path: f.Path})
			}
			if layout != promptlayer.LayoutP2Vault {
				opts.UserProfile = memStore.StaticUserPrompt()
				opts.PersonalAdditions = additions
			}
			return promptlayer.BuildMemberProfile(opts)
		},
		ProjectUpdate: func() string {
			return promptlayer.BuildProjectUpdate(promptlayer.CollectProjectUpdate(projectDir, projectID, rev, role(), me.Handle))
		},
	}, nil
}

const (
	projectDistillNotesTailRunes = 1500
	projectDistillFallbackRunes  = 1200
)

// runProjectCompactionMemory is boundary distillation for a session whose
// memory target is a project (spec 10.2). The distiller sees the project's
// overview and recent notes as its index and no USER.md; its plan is applied
// to the project: the note is appended with source "distill", an overview
// update is attempted with the hash read here and falls back to a note on
// conflict. Nothing is written to personal memory and the personal wiki is
// not compiled.
func runProjectCompactionMemory(memStore *memory.Store, distiller memory.Distiller, tgt project.MemoryTarget, inf project.Info, sessionID, sessionLabel, summary string) {
	if memStore == nil || tgt.Project == "" || strings.TrimSpace(summary) == "" {
		return
	}
	if tgt.Role != "" && !tgt.Role.CanEdit() {
		return // a viewer's thread cannot write the project
	}
	projectID := tgt.Project
	overview, overviewHash := project.ReadOverview(inf.Dir)
	notesTail := project.NotesTail(inf.Dir, projectDistillNotesTailRunes)

	var plan memory.DistillPlan
	distilled := false
	if distiller != nil {
		title := strings.TrimSpace(inf.Title)
		if title == "" {
			title = projectID
		}
		dctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		got, err := distiller.DistillMemory(dctx, memory.DistillInput{
			SourceLabel:       "项目会话压缩(" + sessionID + ") · " + sessionLabel,
			BoundEvent:        projectID,
			ExistingOverview:  overview,
			ExistingNotesTail: notesTail,
			AllowNewEvent:     false,
			ActiveIndex:       "- " + projectID + " — " + title + " (the project this conversation belongs to)",
			Transcript:        summary,
		})
		cancel()
		if err == nil {
			plan, distilled = got, true
		}
	}
	if !distilled {
		// No distiller, or it failed: keep the knowledge as a clipped note.
		_ = memStore.AppendProjectNote(projectID, "agent", "distill", "Compaction summary ("+sessionLabel+"): "+clipRunes(collapseSpaces(summary), projectDistillFallbackRunes))
		return
	}
	if strings.EqualFold(strings.TrimSpace(plan.Action), "discard") {
		return
	}
	if note := strings.TrimSpace(plan.Note); note != "" {
		_ = memStore.AppendProjectNote(projectID, "agent", "distill", note)
	}
	if next := strings.TrimSpace(plan.OverviewUpdate); next != "" {
		next = keepOverviewTitle(overview, next)
		if _, err := memStore.UpdateProjectOverview(projectID, next, overviewHash); err != nil {
			// Someone edited the overview meanwhile (or it is open in the editor):
			// never overwrite, keep the proposed change as a note instead.
			_ = memStore.AppendProjectNote(projectID, "agent", "distill", "Overview update not applied ("+err.Error()+"): "+clipRunes(collapseSpaces(next), projectDistillFallbackRunes))
		}
	}
}

// keepOverviewTitle makes sure a distilled overview keeps the existing "# Title" line.
func keepOverviewTitle(existing, next string) string {
	first := strings.TrimSpace(strings.SplitN(strings.TrimSpace(existing), "\n", 2)[0])
	if !strings.HasPrefix(first, "# ") {
		return next
	}
	if strings.HasPrefix(strings.TrimSpace(next), "# ") {
		return next
	}
	return first + "\n\n" + next
}

func collapseSpaces(s string) string { return strings.Join(strings.Fields(s), " ") }

func clipRunes(s string, limit int) string {
	rs := []rune(s)
	if limit <= 0 || len(rs) <= limit {
		return s
	}
	return string(rs[:limit-1]) + "…"
}
