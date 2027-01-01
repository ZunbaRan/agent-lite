package shell

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// ==================== UNIFIED PROJECT FILES MODEL (OUTPUTS + SOURCES + CONFLICTS) ====================

type projectFileItem struct {
	Key       string
	PinID     string
	Section   string // "output" | "source" | "conflict"
	Name      string
	SubPath   string
	RelPath   string
	AbsPath   string
	Badge     string
	Size      int64
	UpdatedAt time.Time
	Pinned    bool
	InContext bool
	InlineTxt string
	HasInline bool
	CollabArt *project.Artifact
	CardArt   *apps.CardArtifact
}

type projectFileCollection struct {
	Outputs    []projectFileItem
	Sources    []projectFileItem
	Conflicts  []projectFileItem
	Budget     filesBudget
	CollabData collabData
	IsTeam     bool
}

func (c projectFileCollection) TotalCount() int {
	return len(c.Outputs) + len(c.Sources)
}

func isReservedProjectRootFile(name string) bool {
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".tmp") {
		return true
	}
	switch strings.ToLower(name) {
	case "overview.md", "agents.md", "rules.md", "memory.md", "notes.md",
		"todos.json", "biz.json", "project.json", "claude_project.json":
		return true
	}
	return false
}

func isReservedProjectWikiFile(rel string) bool {
	base := strings.ToLower(filepath.Base(rel))
	return strings.HasPrefix(base, ".") || base == "skill.md" || base == "_index.md"
}

func formatCompactBytes(n int64) string {
	switch {
	case n <= 0:
		return ""
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024.0)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024.0*1024.0))
	}
}

func (s *Shell) projectDirOnDisk(projectID string) string {
	if s == nil || s.mem == nil {
		return ""
	}
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return ""
	}
	return filepath.Join(s.mem.Root(), "projects", slug)
}

// projectTotalFileCount returns the truthful count of user-visible files in p
// (AI deliverables/wiki/reports + user-provided sources), used by both Project
// List cards and the Right-Pane 文件 tab badge.
func (s *Shell) projectTotalFileCount(p memory.ProjectMeta) int {
	if s == nil || s.mem == nil || p.ID == "" {
		return p.SourceCount
	}
	cfg := s.GetClaudeProjectConfig(p.ID)
	col := s.collectProjectFiles(p, cfg)
	return col.TotalCount()
}

func (s *Shell) collectProjectFiles(p memory.ProjectMeta, cfg ClaudeProjectConfig) projectFileCollection {
	var col projectFileCollection
	if s == nil || p.ID == "" {
		return col
	}

	isPinned := func(ids ...string) bool {
		for _, id := range ids {
			if id != "" && slices.Contains(cfg.PinnedArtifacts, id) {
				return true
			}
		}
		return false
	}

	projDir := s.projectDirOnDisk(p.ID)
	seenRel := map[string]bool{}
	seenTitle := map[string]bool{}

	addDiskFile := func(section, rel, abs, badge string, info fs.FileInfo) {
		rel = filepath.ToSlash(strings.TrimPrefix(rel, "/"))
		if rel == "" || seenRel[rel] {
			return
		}
		seenRel[rel] = true
		base := filepath.Base(rel)
		seenTitle[strings.ToLower(base)] = true
		var sz int64
		var mod time.Time
		if info != nil {
			sz = info.Size()
			mod = info.ModTime()
		}
		key := section + ":" + rel
		sub := ""
		if dir := filepath.ToSlash(filepath.Dir(rel)); dir != "." && dir != "" && dir != "deliverables" && dir != "sources" {
			sub = dir
		}
		it := projectFileItem{
			Key:       key,
			PinID:     rel,
			Section:   section,
			Name:      base,
			SubPath:   sub,
			RelPath:   rel,
			AbsPath:   abs,
			Badge:     badge,
			Size:      sz,
			UpdatedAt: mod,
			Pinned:    isPinned(rel, key),
		}
		switch section {
		case "conflict":
			col.Conflicts = append(col.Conflicts, it)
		default:
			col.Outputs = append(col.Outputs, it)
		}
	}

	if projDir != "" {
		// 1. deliverables/**
		delivDir := filepath.Join(projDir, "deliverables")
		_ = filepath.WalkDir(delivDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d == nil {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".tmp") {
				if d.IsDir() && path != delivDir {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(projDir, path)
			if rerr != nil {
				return nil
			}
			info, _ := d.Info()
			addDiskFile("output", rel, path, "", info)
			return nil
		})

		// 2. wiki/** (user/agent compiled wiki pages, excluding internal SKILL.md / _index.md)
		wikiDir := filepath.Join(projDir, "wiki")
		_ = filepath.WalkDir(wikiDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d == nil {
				return nil
			}
			if d.IsDir() {
				if path != wikiDir && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rerr := filepath.Rel(projDir, path)
			if rerr != nil || isReservedProjectWikiFile(rel) {
				return nil
			}
			info, _ := d.Info()
			addDiskFile("output", rel, path, "Wiki", info)
			return nil
		})

		// 3. Root-level output files (e.g. concurrency-bench-wiki.md written directly in project root)
		if entries, err := os.ReadDir(projDir); err == nil {
			for _, e := range entries {
				if e.IsDir() || isReservedProjectRootFile(e.Name()) {
					continue
				}
				info, _ := e.Info()
				addDiskFile("output", e.Name(), filepath.Join(projDir, e.Name()), "", info)
			}
		}

		// 4. _conflicts/** (sync conflict backups, shown only when non-empty)
		confDir := filepath.Join(projDir, "_conflicts")
		_ = filepath.WalkDir(confDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			rel, rerr := filepath.Rel(projDir, path)
			if rerr != nil {
				return nil
			}
			info, _ := d.Info()
			addDiskFile("conflict", rel, path, s.tr("冲突备份", "Conflict"), info)
			return nil
		})
	}

	// 5. Team-published shared deliverables (deduplicated against deliverables/ files)
	if d, isTeam := s.collabFor(p.ID); isTeam {
		col.CollabData = d
		col.IsTeam = true
		for _, a := range d.arts {
			aCopy := a
			lowTitle := strings.ToLower(strings.TrimSpace(a.Title))
			if seenTitle[lowTitle] {
				continue
			}
			seenTitle[lowTitle] = true
			key := "collab:" + a.ID
			col.Outputs = append(col.Outputs, projectFileItem{
				Key:       key,
				PinID:     a.ID,
				Section:   "output",
				Name:      a.Title,
				Badge:     s.tr("已发布", "Published"),
				UpdatedAt: a.UpdatedAt,
				Pinned:    isPinned(a.ID, key),
				CollabArt: &aCopy,
			})
		}
	}

	// 6. Project interactive CardArtifacts (previously stranded in the old 视图 tab)
	if s.data != nil && s.data.Artifacts != nil {
		for _, ca := range s.data.Artifacts.ListCards("", "") {
			if ca.ProjectID != p.ID && !slices.Contains(cfg.PinnedArtifacts, ca.ID) {
				continue
			}
			caCopy := ca
			key := "card:" + ca.ID
			col.Outputs = append(col.Outputs, projectFileItem{
				Key:       key,
				PinID:     ca.ID,
				Section:   "output",
				Name:      ca.Title,
				Badge:     s.tr("卡片", "Card"),
				UpdatedAt: ca.CreatedAt,
				Pinned:    isPinned(ca.ID, key),
				CardArt:   &caCopy,
			})
		}
	}

	sort.SliceStable(col.Outputs, func(i, j int) bool {
		if col.Outputs[i].Pinned != col.Outputs[j].Pinned {
			return col.Outputs[i].Pinned
		}
		if !col.Outputs[i].UpdatedAt.Equal(col.Outputs[j].UpdatedAt) {
			return col.Outputs[i].UpdatedAt.After(col.Outputs[j].UpdatedAt)
		}
		return col.Outputs[i].Name < col.Outputs[j].Name
	})

	// 7. User-provided reference sources (sources/*)
	if s.mem != nil {
		sources, _ := s.mem.LoadProjectSources(p.ID)
		col.Budget = s.projectFilesBudget(p, sources)
		names := make([]string, 0, len(sources))
		for k := range sources {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			body := sources[name]
			rel := "sources/" + name
			abs := ""
			var mod time.Time
			sz := int64(len(body))
			if projDir != "" {
				cand := filepath.Join(projDir, "sources", name)
				if st, err := os.Stat(cand); err == nil {
					abs = cand
					sz = st.Size()
					mod = st.ModTime()
				}
			}
			key := "source:" + name
			col.Sources = append(col.Sources, projectFileItem{
				Key:       key,
				PinID:     rel,
				Section:   "source",
				Name:      name,
				RelPath:   rel,
				AbsPath:   abs,
				Size:      sz,
				UpdatedAt: mod,
				Pinned:    isPinned(rel, key),
				InContext: col.Budget.InContext[rel],
				InlineTxt: body,
				HasInline: true,
			})
		}
	}

	return col
}

func formatCardBlocksMarkdown(c card.Card) string {
	var sb strings.Builder
	if strings.TrimSpace(c.Title) != "" {
		sb.WriteString("## " + strings.TrimSpace(c.Title) + "\n\n")
	}
	for _, b := range c.Blocks {
		if strings.TrimSpace(b.Text) != "" {
			sb.WriteString(strings.TrimSpace(b.Text) + "\n\n")
		}
		for _, it := range b.Items {
			line := "- " + strings.TrimSpace(it.Title)
			if strings.TrimSpace(it.Meta) != "" {
				line += "（" + strings.TrimSpace(it.Meta) + "）"
			}
			sb.WriteString(line + "\n")
		}
		for _, ch := range b.Checks {
			prefix := "- [ ] "
			if ch.Done {
				prefix = "- [x] "
			}
			sb.WriteString(prefix + strings.TrimSpace(ch.Label) + "\n")
		}
		for _, kv := range b.Pairs {
			sb.WriteString("- **" + strings.TrimSpace(kv[0]) + "**：" + strings.TrimSpace(kv[1]) + "\n")
		}
		for _, kpi := range b.KPIs {
			sb.WriteString("- **" + strings.TrimSpace(kpi.Label) + "**：" + strings.TrimSpace(kpi.Value) + "\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

func (s *Shell) readProjectFilePreviewText(p memory.ProjectMeta, it projectFileItem) (body string, isMarkdown bool, loading bool) {
	ext := strings.ToLower(filepath.Ext(it.Name))
	isMD := ext == ".md" || ext == ".markdown"
	if it.CardArt != nil {
		return formatCardBlocksMarkdown(it.CardArt.Card), true, false
	}
	if it.CollabArt != nil {
		isMD = isMD || it.CollabArt.Kind == "markdown"
		cu := &teamProj(s).cu
		if cu.artOpen != it.CollabArt.ID {
			s.collabToggleArtifact(p.ID, it.CollabArt.ID)
			if cu.artOpen == it.CollabArt.ID && cu.artText != "" {
				return cu.artText, isMD, false
			}
			return "", isMD, true
		}
		if cu.artText == "" {
			return "", isMD, true
		}
		return cu.artText, isMD, false
	}
	if it.HasInline {
		return it.InlineTxt, isMD, false
	}
	if it.AbsPath != "" {
		raw, err := os.ReadFile(it.AbsPath)
		if err != nil {
			return s.tr("无法读取文件：", "Could not read file: ") + err.Error(), false, false
		}
		if !utf8.Valid(raw) {
			return s.tr("（二进制文件，无法在面板内直接预览，请在 Finder 中打开查看）", "(Binary file — reveal in Finder to inspect)"), false, false
		}
		if len(raw) == 0 {
			return s.tr("（空文件）", "(Empty file)"), false, false
		}
		return truncateRunes(string(raw), 16000, "\n…"), isMD, false
	}
	return "", isMD, false
}

func (s *Shell) toggleProjectFilePin(projectID, pinID string) {
	if strings.TrimSpace(pinID) == "" {
		return
	}
	_, _ = s.UpdateClaudeProjectConfig(projectID, func(c *ClaudeProjectConfig) {
		if slices.Contains(c.PinnedArtifacts, pinID) {
			c.PinnedArtifacts = slices.DeleteFunc(c.PinnedArtifacts, func(x string) bool { return x == pinID })
		} else {
			c.PinnedArtifacts = append(c.PinnedArtifacts, pinID)
		}
	})
	s.invalidate()
}

// renderClaudeProjectFilesTab renders the truthful two-group 文件 tab ("AI 做好的"
// + "你提供的资料") with in-place file preview inside the Project right pane.
func (s *Shell) renderClaudeProjectFilesTab(p memory.ProjectMeta, cfg ClaudeProjectConfig) {
	st := cpUI(s)
	ve := viewsExt(s)
	col := s.collectProjectFiles(p, cfg)

	if st.openFileKey != "" {
		var picked *projectFileItem
		for _, grp := range [][]projectFileItem{col.Outputs, col.Sources, col.Conflicts} {
			for i := range grp {
				if grp[i].Key == st.openFileKey {
					picked = &grp[i]
					break
				}
			}
			if picked != nil {
				break
			}
		}
		if picked != nil {
			s.renderClaudeProjectFilePreview(p, *picked)
			return
		}
		st.openFileKey = ""
	}

	// "+ 添加资料" modal dialog
	if ve.projAddSrcOpen {
		closeAddSrc := func() {
			ve.projAddSrcOpen = false
			s.invalidate()
		}
		s.consoleModalDialog("pd-addsrc-form", s.tr("添加参考资料", "Add Reference Material"),
			s.tr("添加后保存在项目资料夹中，项目助手与后台任务都会自动参考。", "Saved in this project so the assistant and background tasks can reference it."),
			520, closeAddSrc, func() {
				s.bindInput("console:proj:srcname", &ve.projSrcName, nil).
					Placeholder(s.tr("文件名（如：需求说明.md）", "Filename (e.g. spec.md)")).
					Key("pd-src-name").Style(style.Width(style.Fill), s.consoleInputStyle())
				s.bindArea("console:proj:srcbody", &ve.projSrcBody, nil).Lines(4, 8).
					Placeholder(s.tr("输入或粘贴资料内容…", "Paste content…")).
					Key("pd-src-body").Style(modalAreaStyle(), style.Font(mono), style.FontSize(12))
				modalFooter(func() {
					s.consoleQuietBtn("psrc-cancel", s.tr("取消", "Cancel"), closeAddSrc)
					s.consolePrimaryBtn("pd-src-save", s.tr("保存资料", "Save"), func() {
						fn := strings.TrimSpace(s.strSig("console:proj:srcname", &ve.projSrcName).Peek())
						body := s.strSig("console:proj:srcbody", &ve.projSrcBody).Peek()
						if fn == "" || s.mem == nil {
							s.viewsSetNotice(s.tr("请填写文件名", "Please enter a filename"))
							return
						}
						_, err := s.mem.AddProjectSource(p.ID, fn, []byte(body))
						note, proposed := s.proposedNotice(err)
						if err != nil && !proposed {
							s.viewsSetNotice(s.teamErrText(err))
							return
						}
						s.setStr("console:proj:srcname", &ve.projSrcName, "")
						s.setStr("console:proj:srcbody", &ve.projSrcBody, "")
						ve.projAddSrcOpen = false
						if proposed {
							s.collabStale(p.ID)
							s.viewsSetNotice(note)
							return
						}
						base := filepath.Base(fn)
						st.openFileKey = "source:" + base
						s.viewsSetNotice(s.tr("已添加资料：", "Added: ") + base)
					})
				})
			})
	}

	accent := s.consoleAccent()
	cu := &teamProj(s).cu
	inf, _ := s.teamProjectInfo(p.ID)

	renderRow := func(it projectFileItem) {
		ui.Row().Key("cp-file-"+it.Key).Style(
			style.Width(style.Fill), style.Padding(9, 11), style.Radius(11), style.Gap(9),
			style.Align(style.Center), style.Background(theme.SurfaceLowest),
			style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(it.Name).Children(func() {
			icon := lucide.FileText()
			switch strings.ToLower(filepath.Ext(it.Name)) {
			case ".go", ".py", ".ts", ".js", ".tsx", ".json", ".yaml", ".yml", ".sh":
				icon = lucide.FileCode()
			case ".png", ".jpg", ".jpeg", ".webp", ".svg":
				icon = lucide.Image()
			}
			ui.Icon(icon).Style(style.FontSize(14), style.TextColor(accent.Primary), style.NoShrink(true))

			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					title := it.Name
					if it.Pinned {
						title = "📌 " + title
					}
					ui.Text(title).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
						style.SingleLine(true), style.MinWidth(0),
					)
					if it.Badge != "" {
						s.consolePill(it.Badge, theme.SurfaceContainer, theme.Ink2)
					}
					if it.InContext {
						s.consolePill(s.tr("已载入上下文", "In context"), accent.Container, accent.OnContainer)
					}
				})
				var metaParts []string
				if it.SubPath != "" {
					metaParts = append(metaParts, it.SubPath)
				}
				if sz := formatCompactBytes(it.Size); sz != "" {
					metaParts = append(metaParts, sz)
				}
				if !it.UpdatedAt.IsZero() {
					metaParts = append(metaParts, it.UpdatedAt.Local().Format("01-02 15:04"))
				}
				if len(metaParts) > 0 {
					ui.Text(strings.Join(metaParts, " · ")).Style(
						style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true),
					)
				}
			})

			ui.Text(s.tr("查看 →", "Open →")).Style(
				style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.Primary), style.NoShrink(true),
			)
		}).OnClick(func() {
			st.openFileKey = it.Key
			st.fileRawMode = false
			s.invalidate()
		})
	}

	sv := ui.ScrollView().Key("cp-files-sv-"+p.ID).TrackScroll(s.consoleScrollState("cp-files:"+p.ID)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 14, 28, 14), style.Gap(16)).Children(func() {
			// Section 1: AI 做好的 (Outputs)
			ui.Column().Key("cp-files-outputs").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("AI 做好的 · %d", "Outputs · %d"), len(col.Outputs))).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					ui.Spacer()
					if col.IsTeam && inf.MyRole.CanEdit() && s.artifactSvc != nil {
						s.consoleQuietBtn("cp-art-pub-tog", s.tr("从成果库发布", "Publish Artifact"), func() {
							cu.artPublish = !cu.artPublish
							s.invalidate()
						})
					}
				})
				if col.IsTeam && cu.artPublish && inf.MyRole.CanEdit() {
					s.collabPublishPicker(p)
				}
				if len(col.Outputs) == 0 {
					ui.Box().Style(
						style.Width(style.Fill), style.Padding(16, 14), style.Radius(12),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					).Children(func() {
						ui.Text(s.tr("还没有产出文件。在左侧和项目助手交代任务后，生成的报告、文档和代码成果会自动出现在这里。", "No deliverables yet. Files produced by the project assistant or tasks appear here automatically.")).
							Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
					})
				} else {
					for _, it := range col.Outputs {
						renderRow(it)
					}
				}
			})

			// Section 2: 你提供的资料 (Sources)
			ui.Column().Key("cp-files-sources").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("你提供的资料 · %d", "References · %d"), len(col.Sources))).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					ui.Spacer()
					s.consoleTintedBtn("cp-addsrc-btn", s.tr("+ 添加资料", "+ Add File"), func() {
						ve.projAddSrcOpen = true
						s.invalidate()
					})
				})
				if len(col.Sources) > 0 && col.Budget.OK {
					zh, en := filesBudgetText(col.Budget)
					ui.Text(s.tr(zh, en)).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				}
				if len(col.Sources) == 0 {
					ui.Box().Style(
						style.Width(style.Fill), style.Padding(14, 14), style.Radius(12),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					).Children(func() {
						ui.Text(s.tr("还没有参考资料。点「+ 添加资料」放入背景文档、规范或素材，项目内所有任务都会自动参考。", "No reference files yet. Click '+ Add File' to attach background docs or specs.")).
							Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
					})
				} else {
					for _, it := range col.Sources {
						renderRow(it)
					}
				}
			})

			// Section 3: 冲突备份 (only when sync conflict backups exist)
			if len(col.Conflicts) > 0 {
				ui.Column().Key("cp-files-conflicts").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("⚠ 多人同步冲突备份 · %d", "⚠ Conflict Backups · %d"), len(col.Conflicts))).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.WaitFg),
					)
					for _, it := range col.Conflicts {
						renderRow(it)
					}
				})
			}
		})
	})
}

func (s *Shell) renderClaudeProjectFilePreview(p memory.ProjectMeta, it projectFileItem) {
	st := cpUI(s)
	body, isMD, loading := s.readProjectFilePreviewText(p, it)

	ui.Column().Key("cp-fprev-"+it.Key).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Background(theme.Surface),
	).Children(func() {
		// Fixed 40px preview header inside right pane
		ui.Row().Key("cp-fprev-hdr").Style(
			style.Height(40), style.Padding(0, 12), style.Align(style.Center), style.Gap(8),
			style.Background(theme.SurfaceLow), style.NoShrink(true),
		).Children(func() {
			s.consoleQuietBtn("cp-fprev-back", s.tr("← 文件", "← Files"), func() {
				st.openFileKey = ""
				s.invalidate()
			})
			ui.Text(it.Name).Style(
				style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			if isMD && !loading && body != "" {
				rawLbl := s.tr("源码", "Raw")
				if st.fileRawMode {
					rawLbl = s.tr("预览", "Rendered")
				}
				s.consoleQuietBtn("cp-fprev-raw", rawLbl, func() {
					st.fileRawMode = !st.fileRawMode
					s.invalidate()
				})
			}
			if it.Section == "output" && it.PinID != "" {
				pinLbl := s.tr("置顶", "Pin")
				if it.Pinned {
					pinLbl = s.tr("取消置顶", "Unpin")
				}
				s.consoleQuietBtn("cp-fprev-pin", pinLbl, func() {
					s.toggleProjectFilePin(p.ID, it.PinID)
				})
			}
			if !loading && body != "" {
				s.consoleQuietBtn("cp-fprev-copy", s.tr("复制", "Copy"), func() {
					s.copyText(body)
					s.consoleToast(s.tr("已复制文件内容", "Copied file content"))
				})
			}
			if it.CollabArt != nil {
				art := *it.CollabArt
				s.consoleQuietBtn("cp-fprev-dl", s.tr("下载", "Download"), func() {
					s.collabDownloadArtifact(p.ID, art)
				})
			} else if it.AbsPath != "" && runtime.GOOS == "darwin" && !s.team.inline {
				s.consoleQuietBtn("cp-fprev-finder", s.tr("Finder", "Finder"), func() {
					_ = exec.Command("open", "-R", it.AbsPath).Start()
				})
			}
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		sv := ui.ScrollView().Key("cp-fprev-sv-"+it.Key).TrackScroll(s.consoleScrollState("cp-fprev:"+it.Key)).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		)
		sv.Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(16, 18, 28, 18), style.Gap(10)).Children(func() {
				if loading {
					ui.Text(s.tr("正在读取文件内容…", "Loading file…")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					return
				}
				if isMD && !st.fileRawMode {
					markdown.View(body, s.wbMarkdownOpts())
					return
				}
				ui.Box().Style(
					style.Width(style.Fill), style.Padding(12, 14), style.Radius(12),
					style.Background(theme.SurfaceLow),
				).Children(func() {
					ui.Text(body).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.58), style.TextColor(theme.Ink))
				})
			})
		})
	})
}
