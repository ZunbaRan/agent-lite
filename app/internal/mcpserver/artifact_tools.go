package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"agentlite/internal/card"
)

// SetArtifactCardOpener registers the Shell callback that re-pops a persisted
// standalone Interactive UI card onto the desktop.
func (s *Server) SetArtifactCardOpener(fn func(c card.Card)) {
	s.artifactCardOpener = fn
}

func (s *Server) addArtifactTools() {
	handler := func(ctx context.Context, in struct {
		Action    string `json:"action" jsonschema:"list, save_file, reopen_card, assign_project, or delete"`
		Kind      string `json:"kind,omitempty" jsonschema:"for list: all, app, card, or file; for delete/assign_project: card, file, or app"`
		ID        string `json:"id,omitempty" jsonschema:"card artifact ID, app ID, or file path (for reopen_card/assign_project/delete)"`
		ProjectID string `json:"project_id,omitempty" jsonschema:"optional project slug filter or assignment target"`
		Filename  string `json:"filename,omitempty" jsonschema:"deliverable filename (for save_file)"`
		Content   string `json:"content,omitempty" jsonschema:"deliverable file content (for save_file)"`
		Query     string `json:"query,omitempty" jsonschema:"optional search keyword (for list)"`
	}) (*Result, any, error) {
		if s.Data == nil || s.Data.Artifacts == nil {
			return fail("artifacts store is not configured")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "list"
		}
		if isBGWorker(ctx) && act != "list" {
			return fail("background workers have read-only access to artifact_manage (bg_artifacts/result.md stays separate; main agent promotes finished deliverables)")
		}
		wsRoot := ""
		if s.memStore != nil {
			wsRoot = s.memStore.Root()
		}

		switch act {
		case "list":
			kind := strings.ToLower(strings.TrimSpace(in.Kind))
			if kind == "" {
				kind = "all"
			}
			var cards []any
			var files []any
			var sb strings.Builder
			fmt.Fprintf(&sb, "Artifacts Library (kind=%s, project=%q; note: bg_artifacts/ scratch drafts excluded):\n", kind, in.ProjectID)
			if kind == "all" || kind == "card" {
				cs := s.Data.Artifacts.ListCards(in.ProjectID, in.Query)
				fmt.Fprintf(&sb, "\nStandalone Interactive UI Cards (%d):\n", len(cs))
				for _, c := range cs {
					cards = append(cards, c)
					proj := ""
					if c.ProjectID != "" {
						proj = " #" + c.ProjectID
					}
					fmt.Fprintf(&sb, "- [%s] %s (%s%s, %s)\n", c.ID, c.Title, strings.Join(c.BlockTypes, ","), proj, c.UpdatedAt.Format("01-02 15:04"))
				}
			}
			if kind == "all" || kind == "file" {
				fs := s.Data.Artifacts.ListFiles(wsRoot, in.ProjectID, in.Query)
				fmt.Fprintf(&sb, "\nFormal Deliverables & Files (%d):\n", len(fs))
				for _, f := range fs {
					files = append(files, f)
					proj := "standalone"
					if f.ProjectID != "" {
						proj = "#" + f.ProjectID
					}
					fmt.Fprintf(&sb, "- [%s] %s (%s, %d bytes, %s)\n", f.ID, f.Name, proj, f.Size, f.Path)
				}
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"cards": cards, "files": files})

		case "save_file":
			if wsRoot == "" {
				return fail("workspace root is not configured")
			}
			fa, err := s.Data.Artifacts.SaveFile(wsRoot, in.ProjectID, in.Filename, []byte(in.Content))
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已正式归档产物文件：%s -> %s", fa.Name, fa.Path), fa)

		case "reopen_card":
			ca, ok := s.Data.Artifacts.GetCard(in.ID)
			if !ok {
				return fail("card artifact %q not found", in.ID)
			}
			if s.artifactCardOpener != nil {
				s.artifactCardOpener(ca.Card)
			}
			return textResult(fmt.Sprintf("已在桌面重新弹出独立卡片：%s", ca.Title), ca)

		case "assign_project":
			kind := strings.ToLower(strings.TrimSpace(in.Kind))
			if kind == "app" {
				if err := s.Data.Artifacts.AssignAppProject(in.ID, in.ProjectID); err != nil {
					return fail("%v", err)
				}
				return textResult(fmt.Sprintf("已将应用 %q 关联到项目 #%s", in.ID, in.ProjectID), map[string]any{"app_id": in.ID, "project_id": in.ProjectID})
			}
			ca, err := s.Data.Artifacts.AssignCardProject(in.ID, in.ProjectID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已将独立卡片「%s」归入项目 #%s", ca.Title, in.ProjectID), ca)

		case "delete":
			kind := strings.ToLower(strings.TrimSpace(in.Kind))
			if kind == "file" {
				if !s.confirm(ctx, ConfirmRequest{
					Title: "删除正式交付产物文件？",
					Items: []string{in.ID},
					Verb:  "删除产物",
				}) {
					return textResult("rejected by user", map[string]any{"rejected": true})
				}
				if err := s.Data.Artifacts.DeleteFile(wsRoot, in.ID); err != nil {
					return fail("%v", err)
				}
				return textResult("已删除产物文件："+in.ID, map[string]any{"deleted": in.ID})
			}
			ca, ok := s.Data.Artifacts.GetCard(in.ID)
			if !ok {
				return fail("card artifact %q not found", in.ID)
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("删除独立卡片产物「%s」？", ca.Title),
				Items: []string{fmt.Sprintf("[%s] %s", ca.ID, ca.Title)},
				Verb:  "删除卡片",
			}) {
				return textResult("rejected by user", map[string]any{"rejected": true})
			}
			if err := s.Data.Artifacts.DeleteCard(in.ID); err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已删除独立卡片产物「%s」", ca.Title), map[string]any{"deleted": ca.ID})

		default:
			return fail("artifact action must be list, save_file, reopen_card, assign_project, or delete; got %q", act)
		}
	}
	addOn(s, "artifact_manage", "Manage the unified Artifacts library: Apps/Boards (mobile-app & splittable boards), Standalone Interactive UI cards (auto-persisted from show_card), and formal deliverable files (projects/<id>/deliverables/ & artifacts/files/; strictly excludes bg_artifacts/ scratch drafts).", handler, s.srv, s.studioSrv, s.workerSrv)
}
