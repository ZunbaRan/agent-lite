package shell

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
)

type wbTreeNode struct {
	name     string
	rel      string
	abs      string
	isDir    bool
	sizeStr  string
	children []*wbTreeNode
}

func wbFileIcon(name string) *ui.SVG {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".go", ".py", ".ts", ".tsx", ".js", ".jsx", ".rs", ".c", ".cpp", ".h", ".java", ".sh", ".zsh", ".json", ".yaml", ".yml", ".toml", ".sql", ".css", ".html", ".xml":
		return lucide.FileCode()
	case ".xlsx", ".xls", ".csv", ".tsv":
		return lucide.FileSpreadsheet()
	case ".pptx", ".ppt", ".key":
		return lucide.Presentation()
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".bmp", ".ico":
		return lucide.Image()
	case ".md", ".markdown", ".txt", ".pdf", ".docx", ".doc", ".rtf", ".log":
		return lucide.FileText()
	default:
		return lucide.File()
	}
}

func (s *Shell) workspaceExplorerRoots() []string {
	rec := s.activeSession()
	if bound := s.explicitBoundWorkDir(rec); bound != "" {
		return []string{bound}
	}
	var roots []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			roots = append(roots, clean)
		}
	}
	add(s.ActiveWorkDir(rec))
	if s.mem != nil {
		add(s.mem.Root())
	}
	return roots
}

func buildWorkspaceTree(roots []string, showHidden bool, query string, maxFiles int) ([]*wbTreeNode, []string) {
	if len(roots) == 0 {
		return nil, nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	rootNode := &wbTreeNode{isDir: true}
	dirs := map[string]*wbTreeNode{"": rootNode}
	seenRel := map[string]bool{}
	var allDirRels []string

	ensureDir := func(root, relDir string) *wbTreeNode {
		if relDir == "." || relDir == "" {
			return rootNode
		}
		if n, ok := dirs[relDir]; ok {
			return n
		}
		parts := strings.Split(relDir, "/")
		cur := ""
		parent := rootNode
		for _, p := range parts {
			if cur == "" {
				cur = p
			} else {
				cur = cur + "/" + p
			}
			n, ok := dirs[cur]
			if !ok {
				n = &wbTreeNode{
					name:  p,
					rel:   cur,
					abs:   filepath.Join(root, filepath.FromSlash(cur)),
					isDir: true,
				}
				dirs[cur] = n
				parent.children = append(parent.children, n)
				allDirRels = append(allDirRels, cur)
			}
			parent = n
		}
		return parent
	}

	count := 0
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if p == root {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			name := d.Name()
			if d.IsDir() {
				if name == ".git" || name == "node_modules" || name == ".DS_Store" || name == "__pycache__" {
					return filepath.SkipDir
				}
				if !showHidden && strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				if strings.Count(relSlash, "/") >= 6 {
					return filepath.SkipDir
				}
				if q == "" {
					ensureDir(root, relSlash)
				}
				return nil
			}
			if name == ".DS_Store" {
				return nil
			}
			if !showHidden && strings.HasPrefix(name, ".") {
				return nil
			}
			if q != "" && !strings.Contains(strings.ToLower(relSlash), q) {
				return nil
			}
			if seenRel[relSlash] {
				return nil
			}
			if count >= maxFiles {
				return filepath.SkipAll
			}
			seenRel[relSlash] = true
			count++
			sizeStr := ""
			if info, ierr := d.Info(); ierr == nil {
				sizeStr = fmtBytes(info.Size())
			}
			parentRel := filepath.ToSlash(filepath.Dir(rel))
			if parentRel == "." {
				parentRel = ""
			}
			parent := ensureDir(root, parentRel)
			parent.children = append(parent.children, &wbTreeNode{
				name:    name,
				rel:     relSlash,
				abs:     p,
				isDir:   false,
				sizeStr: sizeStr,
			})
			return nil
		})
	}

	var sortTree func(nodes []*wbTreeNode)
	sortTree = func(nodes []*wbTreeNode) {
		sort.Slice(nodes, func(i, j int) bool {
			if nodes[i].isDir != nodes[j].isDir {
				return nodes[i].isDir
			}
			return strings.ToLower(nodes[i].name) < strings.ToLower(nodes[j].name)
		})
		for _, n := range nodes {
			if n.isDir && len(n.children) > 0 {
				sortTree(n.children)
			}
		}
	}
	sortTree(rootNode.children)
	return rootNode.children, allDirRels
}

func (s *Shell) activePreviewPath() string {
	if s.artifactUI == nil || s.artifactUI.board == nil {
		return ""
	}
	d := s.artifactUI.board.doc
	if d == nil || d.session != s.activeSessID() {
		return ""
	}
	if d.meta.WorkingPath != "" {
		return filepath.Clean(d.meta.WorkingPath)
	}
	return ""
}

func (s *Shell) consoleWbExplorerPane(showCollapseBtn bool) {
	ext := wbExt(s)
	if ext.explorerCollapsed == nil {
		ext.explorerCollapsed = map[string]bool{}
	}
	roots := s.workspaceExplorerRoots()
	nodes, allDirs := buildWorkspaceTree(roots, ext.explorerShowHidden, ext.explorerQuery, 400)
	activeAbs := s.activePreviewPath()

	anyExpanded := false
	for _, d := range allDirs {
		if !ext.explorerCollapsed[d] {
			anyExpanded = true
			break
		}
	}

	ui.Column().Key("wbr-explorer").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinWidth(0), style.MinHeight(0),
		style.Background(theme.SurfaceLow),
	).Children(func() {
		// Explorer 34px header bar matching desktop explorer (EXPLORER + Search / Collapse / Hidden / Refresh / Toggle)
		ui.Row().Key("wbr-exp-hd").Style(
			style.Width(style.Fill), style.Height(34), style.NoShrink(true),
			style.Padding(0, 8, 0, 10), style.Gap(2), style.Align(style.Center),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Text("EXPLORER").Style(
				style.FontSize(10.5), style.FontWeight(650), style.LetterSpacing(0.6),
				style.TextColor(theme.Ink3), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			ib := iconStyle{size: 22, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 13, on: theme.SecContainer, onFg: theme.OnSecContainer}

			searchBtn := ib
			searchBtn.isOn = ext.explorerSearchOpen
			iconBtn("wbe-search", s.tr("筛选文件", "Filter files"), lucide.Search(), searchBtn).OnClick(func() {
				ext.explorerSearchOpen = !ext.explorerSearchOpen
				if !ext.explorerSearchOpen {
					ext.explorerQuery = ""
					s.setStr("wb:explorer-query", &ext.explorerQuery, "")
				}
				s.invalidateRight()
			})

			if len(allDirs) > 0 {
				foldIco := lucide.ChevronsDownUp()
				foldTip := s.tr("折叠全部文件夹", "Collapse all folders")
				if !anyExpanded {
					foldIco = lucide.ChevronsUpDown()
					foldTip = s.tr("展开全部文件夹", "Expand all folders")
				}
				iconBtn("wbe-fold", foldTip, foldIco, ib).OnClick(func() {
					collapse := anyExpanded
					for _, d := range allDirs {
						ext.explorerCollapsed[d] = collapse
					}
					s.invalidateRight()
				})
			}

			hidBtn := ib
			hidBtn.isOn = ext.explorerShowHidden
			hidIco := lucide.EyeOff()
			hidTip := s.tr("显示隐藏文件", "Show hidden files")
			if ext.explorerShowHidden {
				hidIco = lucide.Eye()
				hidTip = s.tr("隐藏点文件", "Hide dotfiles")
			}
			iconBtn("wbe-hidden", hidTip, hidIco, hidBtn).OnClick(func() {
				ext.explorerShowHidden = !ext.explorerShowHidden
				s.invalidateRight()
			})

			iconBtn("wbe-refresh", s.tr("刷新文件树", "Refresh explorer"), lucide.RefreshCw(), ib).OnClick(func() {
				ext.explorerScanRev++
				s.invalidateRight()
			})

			if showCollapseBtn {
				iconBtn("wbe-collapse", s.tr("收起文件树", "Collapse explorer"), lucide.PanelLeftClose(), ib).OnClick(func() {
					ext.explorerOpen = false
					s.invalidateRight()
				})
			}
		})

		// Optional inline search filter row
		if ext.explorerSearchOpen {
			ui.Row().Key("wbe-search-row").Style(
				style.Width(style.Fill), style.Padding(6, 8), style.Gap(6), style.Align(style.Center),
				style.NoShrink(true), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Row().Style(
					style.Grow(1), style.MinWidth(0), style.Height(26), style.Padding(0, 8), style.Gap(5),
					style.Radius(8), style.Align(style.Center), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
				).Children(func() {
					ui.Icon(lucide.Search()).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
					s.bindInput("wb:explorer-query", &ext.explorerQuery, func(string) { s.invalidateRight() }).
						Placeholder(s.tr("输入文件名筛选…", "Filter files…")).
						Key("wbe-search-in").AutoFocus().Style(
						style.Grow(1), style.MinWidth(0), style.FontSize(11.5), style.TextColor(theme.Ink),
						style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0),
					)
					if ext.explorerQuery != "" {
						iconBtn("wbe-search-clr", s.tr("清空筛选", "Clear filter"), iconClose, iconStyle{size: 16, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 10}).OnClick(func() {
							ext.explorerQuery = ""
							s.setStr("wb:explorer-query", &ext.explorerQuery, "")
							s.invalidateRight()
						})
					}
				})
			})
		}

		// Scrollable recursive tree body
		ui.ScrollView().Key("wbr-exp-scroll").TrackScroll(s.consoleScrollState("wbr-exp")).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Key("wbr-files").Style(style.Width(style.Fill), style.Padding(6, 6, 14, 6), style.Gap(1)).Children(func() {
				if len(nodes) == 0 {
					msg := s.tr("工作区暂无文件", "No workspace files yet")
					if strings.TrimSpace(ext.explorerQuery) != "" {
						msg = s.tr("未找到匹配文件", "No matching files")
					}
					ui.Text(msg).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Padding(12, 8))
					return
				}

				var renderNodes func(list []*wbTreeNode, depth int)
				renderNodes = func(list []*wbTreeNode, depth int) {
					indent := float32(8 + depth*14)
					for _, n := range list {
						n := n
						if n.isDir {
							collapsed := ext.explorerCollapsed[n.rel] && strings.TrimSpace(ext.explorerQuery) == ""
							chev := lucide.ChevronDown()
							folderIco := lucide.FolderOpen()
							if collapsed {
								chev = lucide.ChevronRight()
								folderIco = lucide.Folder()
							}
							ui.Row().Key("wbfg-"+n.rel).Role(ui.RoleButton).Label(n.rel+"/").Style(
								style.Width(style.Fill), style.Height(26), style.Padding(0, 6, 0, indent), style.Gap(5),
								style.Radius(7), style.Align(style.Center),
								style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
							).Children(func() {
								ui.Icon(chev).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
								ui.Icon(folderIco).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.NoShrink(true))
								ui.Text(n.name).Style(
									style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink),
									style.Grow(1), style.MinWidth(0), style.SingleLine(true),
								)
							}).OnClick(func() {
								ext.explorerCollapsed[n.rel] = !collapsed
								s.invalidateRight()
							})
							if !collapsed && len(n.children) > 0 {
								renderNodes(n.children, depth+1)
							}
							continue
						}

						selected := activeAbs != "" && filepath.Clean(n.abs) == activeAbs
						bg, fg, icoFg, fw := style.Transparent, theme.Ink, theme.Ink3, style.Weight(450)
						if selected {
							bg, fg, icoFg, fw = theme.SecContainer, theme.OnSecContainer, theme.OnSecContainer, style.Weight(600)
						}
						hoverBg := theme.SurfaceHigh
						if selected {
							hoverBg = bg
						}
						ui.Row().Key("wbf-"+n.rel).Role(ui.RoleButton).Label(n.rel).Tooltip(n.rel).Style(
							style.Width(style.Fill), style.Height(26), style.Padding(0, 8, 0, indent+14), style.Gap(6),
							style.Radius(7), style.Align(style.Center),
							style.Background(bg), style.Hover(style.Background(hoverBg)), style.Cursor(style.CursorPointer),
						).Children(func() {
							ui.Icon(wbFileIcon(n.name)).Style(style.FontSize(13), style.TextColor(icoFg), style.NoShrink(true))
							ui.Text(n.name).Style(
								style.FontSize(12), style.FontWeight(fw), style.TextColor(fg),
								style.Grow(1), style.MinWidth(0), style.SingleLine(true),
							)
							if !showCollapseBtn && n.sizeStr != "" {
								ui.Text(n.sizeStr).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3), style.NoShrink(true))
							}
						}).OnClick(func() {
							_ = s.artifacts().Open(OpenArtifactIntent{Path: n.abs, Origin: "files"})
						})
					}
				}
				renderNodes(nodes, 0)
			})
		})
	})
}

func (s *Shell) consoleWbSubagentsSurface() {
	parentID := s.activeSessID()
	children := s.delegatedChildrenOf(parentID)
	sideTasks := s.sideTasksForParent(parentID)
	accent := s.consoleAccent()

	ui.Column().Key("wbr-subagents").Style(style.Width(style.Fill), style.Padding(12), style.Gap(10)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text(s.tr("子代理与支线会话", "Subagents & Side Tasks")).Style(
				style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink3), style.Grow(1),
			)
			ui.Row().Key("wbr-sub-new").Role(ui.RoleButton).Label(s.tr("新建支线", "New Side Task")).Style(
				style.Height(24), style.Padding(0, 9), style.Gap(4), style.Radius(999), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Children(func() {
				ui.Icon(lucide.Plus()).Style(style.FontSize(12), style.TextColor(theme.Ink2))
				ui.Text(s.tr("新建支线", "New")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink))
			}).OnClick(func() {
				if _, err := s.StartSideTaskFromEntry(parentID, s.tr("工作台支线", "Workbench Side Task"), ""); err != nil {
					s.wbNotify(err.Error())
				}
			})
		})

		if len(children) == 0 && len(sideTasks) == 0 {
			ui.Column().Key("wbr-sub-empty").Style(
				style.Width(style.Fill), style.Padding(24, 14), style.Radius(12), style.Gap(8),
				style.Align(style.Center), style.Background(theme.SurfaceLowest),
				style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Icon(lucide.Users()).Style(style.FontSize(18), style.TextColor(theme.Ink3))
				ui.Text(s.tr("暂无子代理任务", "No subagents yet")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("委派的子会话或侧边支线追查会实时显示在这里，可随时点击切换查看进度。", "Delegated child sessions and side tasks appear here with live status.")).Style(
					style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3),
				)
			})
			return
		}

		renderSessionCard := func(key string, rec SessionRecord, badge string, onOpen func()) {
			running := s.isSessionRunningLocked(rec.ID)
			dotColor := theme.Line
			statusText := s.tr("空闲", "Idle")
			if running {
				dotColor = accent.Primary
				statusText = s.tr("运行中", "Running")
			} else if rec.Unread {
				dotColor = theme.OkFg
				statusText = s.tr("有更新", "Updated")
			}
			ui.Column().Key(key).Role(ui.RoleButton).Label(rec.Title).Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(5),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(3.5), style.Background(dotColor), style.NoShrink(true))
					ui.Text(rec.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
					ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(theme.SurfaceLow), style.NoShrink(true)).Children(func() {
						ui.Text(badge + " · " + statusText).Style(style.FontSize(10.5), style.TextColor(theme.Ink2))
					})
				})
				if strings.TrimSpace(rec.Preview) != "" {
					ui.Text(oneLine(rec.Preview, 90)).Style(style.FontSize(11.5), style.LineHeight(1.4), style.TextColor(theme.Ink3), style.SingleLine(true))
				}
			}).OnClick(onOpen)
		}

		if len(children) > 0 {
			lab(s.tr("委派子会话", "Delegated Subagents"))
			for _, ch := range children {
				ch := ch
				renderSessionCard("wbr-sub-ch-"+ch.ID, ch, s.tr("子代理", "Subagent"), func() {
					s.switchSession(ch.ID)
					s.consoleSwitchView(cViewChat)
				})
			}
		}

		if len(sideTasks) > 0 {
			lab(s.tr("侧边支线", "Side Tasks"))
			for _, st := range sideTasks {
				st := st
				renderSessionCard("wbr-sub-st-"+st.ID, st, s.tr("支线", "Side"), func() {
					s.console.activeSideTaskID = st.ID
					s.console.sideTaskPaneOpen = true
					s.invalidate()
				})
			}
		}
	})
}

func (s *Shell) hasRunningSubagent() bool {
	parentID := s.activeSessID()
	for _, ch := range s.delegatedChildrenOf(parentID) {
		if s.isSessionRunningLocked(ch.ID) {
			return true
		}
	}
	for _, st := range s.sideTasksForParent(parentID) {
		if s.isSessionRunningLocked(st.ID) {
			return true
		}
	}
	return false
}
