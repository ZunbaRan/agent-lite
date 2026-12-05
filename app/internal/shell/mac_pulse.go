package shell

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// ---------- Mobile-App-Mode Flagship Built-in App: Mac Pulse (disk:analyzer) ----------
// First built-in app following the "Mobile App Mode" design paradigm:
//   - Visual-first Hero Landing Page ("视觉大于功能") with expressive storage metrics
//   - Rich expandable drill-down views (Category Grid -> Ranked Storage -> Work Radar)
//   - Bottom mobile-style Tab Bar (空间 / 排行 / 工作)

type diskCategoryStat struct {
	ID       string
	NameZH   string
	NameEN   string
	Seed     string
	Bytes    int64
	Path     string
	HintZH   string
	HintEN   string
	SubItems []diskItemStat
}

type diskItemStat struct {
	Name  string
	Path  string
	Bytes int64
	IsDir bool
}

type diskScanReport struct {
	TotalBytes uint64
	FreeBytes  uint64
	UsedBytes  uint64
	UsedPct    int
	Categories []diskCategoryStat
	TopItems   []diskItemStat
	ScannedAt  time.Time
	Scanning   bool
}

type pulseState struct {
	mu       sync.Mutex
	report   diskScanReport
	scanning bool
	loaded   bool
	workSnap *DesktopContextSnapshot
	workAt   time.Time
}

func fmtBytes(b int64) string {
	const (
		kb = 1024.0
		mb = kb * 1024
		gb = mb * 1024
	)
	v := float64(b)
	switch {
	case v >= gb:
		return fmt.Sprintf("%.1f GB", v/gb)
	case v >= mb:
		return fmt.Sprintf("%.0f MB", v/mb)
	case v >= kb:
		return fmt.Sprintf("%.0f KB", v/kb)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func (s *Shell) ensureDiskScan(force bool) diskScanReport {
	s.pulse.mu.Lock()
	if s.pulse.scanning || (s.pulse.loaded && !force && time.Since(s.pulse.report.ScannedAt) < 5*time.Minute) {
		rep := s.pulse.report
		rep.Scanning = s.pulse.scanning
		s.pulse.mu.Unlock()
		return rep
	}
	s.pulse.scanning = true
	// Seed volume totals immediately so the Hero never flashes empty zeros.
	if total, free, ok := diskVolumeUsage("/"); ok && total > 0 {
		used := total - free
		s.pulse.report.TotalBytes = total
		s.pulse.report.FreeBytes = free
		s.pulse.report.UsedBytes = used
		s.pulse.report.UsedPct = int(float64(used) * 100 / float64(total))
	}
	rep := s.pulse.report
	rep.Scanning = true
	s.pulse.mu.Unlock()

	if s.panel == nil {
		// Headless unit tests: populate fast deterministic sample without touching host disk.
		s.pulse.mu.Lock()
		s.pulse.report = diskScanReport{
			TotalBytes: 500 << 30,
			FreeBytes:  184 << 30,
			UsedBytes:  316 << 30,
			UsedPct:    63,
			ScannedAt:  time.Now(),
			Categories: []diskCategoryStat{
				{ID: "dev", NameZH: "开发与构建缓存", NameEN: "Dev & Build Caches", Seed: theme.SeedIris, Bytes: 24 << 30, Path: "~/Library/Developer", HintZH: "Xcode / Go / npm 缓存", HintEN: "Xcode / Go / npm caches"},
				{ID: "downloads", NameZH: "下载与安装包", NameEN: "Downloads", Seed: theme.SeedTerracotta, Bytes: 12 << 30, Path: "~/Downloads", HintZH: "DMG / 压缩包 / 临时文件", HintEN: "DMGs & archives"},
				{ID: "docs", NameZH: "文稿与桌面", NameEN: "Documents & Desktop", Seed: theme.SeedTeal, Bytes: 18 << 30, Path: "~/Documents", HintZH: "日常项目与文档资料", HintEN: "Projects & local docs"},
				{ID: "caches", NameZH: "系统与应用缓存", NameEN: "App Caches", Seed: theme.SeedOchre, Bytes: 9 << 30, Path: "~/Library/Caches", HintZH: "可安全重建的缓存目录", HintEN: "Rebuildable app caches"},
			},
			TopItems: []diskItemStat{
				{Name: "DerivedData", Path: "~/Library/Developer/Xcode/DerivedData", Bytes: 14 << 30, IsDir: true},
				{Name: "Downloads", Path: "~/Downloads", Bytes: 12 << 30, IsDir: true},
				{Name: "Caches", Path: "~/Library/Caches", Bytes: 9 << 30, IsDir: true},
			},
		}
		s.pulse.scanning = false
		s.pulse.loaded = true
		out := s.pulse.report
		s.pulse.mu.Unlock()
		return out
	}

	go func() {
		scanned := scanLocalDisk()
		s.pulse.mu.Lock()
		s.pulse.report = scanned
		s.pulse.scanning = false
		s.pulse.loaded = true
		s.pulse.mu.Unlock()
		s.onMain(func() { s.invalidate() })
	}()
	return rep
}

func scanLocalDisk() diskScanReport {
	rep := diskScanReport{ScannedAt: time.Now()}
	if total, free, ok := diskVolumeUsage("/"); ok && total > 0 {
		used := total - free
		rep.TotalBytes = total
		rep.FreeBytes = free
		rep.UsedBytes = used
		rep.UsedPct = int(float64(used) * 100 / float64(total))
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return rep
	}

	specs := []struct {
		id, zh, en, seed, hintZH, hintEN string
		dirs                             []string
	}{
		{"dev", "开发与构建缓存", "Dev & Build Caches", theme.SeedIris, "Xcode / Go / npm / HuggingFace 缓存", "Xcode / Go / npm caches",
			[]string{
				filepath.Join(home, "Library", "Developer"),
				filepath.Join(home, "go", "pkg"),
				filepath.Join(home, ".npm"),
				filepath.Join(home, ".cache"),
			}},
		{"downloads", "下载与安装包", "Downloads", theme.SeedTerracotta, "安装包、视频与临时压缩包", "Installers & archives",
			[]string{filepath.Join(home, "Downloads")}},
		{"docs", "文稿与桌面", "Documents & Desktop", theme.SeedTeal, "项目代码、文档与桌面文件", "Projects & desktop files",
			[]string{filepath.Join(home, "Documents"), filepath.Join(home, "Desktop")}},
		{"caches", "应用缓存", "App Caches", theme.SeedOchre, "浏览器与桌面软件临时缓存", "Browser & desktop app caches",
			[]string{filepath.Join(home, "Library", "Caches")}},
	}

	var allTop []diskItemStat
	for _, sp := range specs {
		cat := diskCategoryStat{
			ID: sp.id, NameZH: sp.zh, NameEN: sp.en, Seed: sp.seed,
			Path: sp.dirs[0], HintZH: sp.hintZH, HintEN: sp.hintEN,
		}
		for _, d := range sp.dirs {
			sz, subs := shallowScanDir(d, 2500)
			cat.Bytes += sz
			cat.SubItems = append(cat.SubItems, subs...)
			allTop = append(allTop, subs...)
		}
		sort.Slice(cat.SubItems, func(i, j int) bool { return cat.SubItems[i].Bytes > cat.SubItems[j].Bytes })
		if len(cat.SubItems) > 6 {
			cat.SubItems = cat.SubItems[:6]
		}
		rep.Categories = append(rep.Categories, cat)
	}
	sort.Slice(allTop, func(i, j int) bool { return allTop[i].Bytes > allTop[j].Bytes })
	if len(allTop) > 12 {
		allTop = allTop[:12]
	}
	rep.TopItems = allTop
	return rep
}

// shallowScanDir estimates total size and top immediate children of dir, bounded
// to maxEntries so scanning never stalls the machine.
func shallowScanDir(dir string, maxEntries int) (int64, []diskItemStat) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, nil
	}
	var total int64
	var subs []diskItemStat
	visited := 0
	for _, de := range entries {
		if visited >= maxEntries {
			break
		}
		p := filepath.Join(dir, de.Name())
		if de.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !de.IsDir() {
			if info, err := de.Info(); err == nil {
				sz := info.Size()
				total += sz
				visited++
				if sz >= 20<<20 { // >= 20MB standalone file
					subs = append(subs, diskItemStat{Name: de.Name(), Path: p, Bytes: sz, IsDir: false})
				}
			}
			continue
		}
		var subTotal int64
		subLimit := max(150, (maxEntries-visited)/max(1, len(entries)))
		subCount := 0
		_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if subCount >= subLimit {
				return filepath.SkipAll
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				if info, err := d.Info(); err == nil {
					subTotal += info.Size()
				}
				subCount++
			}
			return nil
		})
		visited += subCount
		total += subTotal
		if subTotal >= 20<<20 {
			subs = append(subs, diskItemStat{Name: de.Name(), Path: p, Bytes: subTotal, IsDir: true})
		}
	}
	return total, subs
}

func (s *Shell) cachedWorkSnapshot(force bool) DesktopContextSnapshot {
	s.pulse.mu.Lock()
	if !force && s.pulse.workSnap != nil && time.Since(s.pulse.workAt) < 15*time.Second {
		cp := *s.pulse.workSnap
		s.pulse.mu.Unlock()
		return cp
	}
	s.pulse.mu.Unlock()

	snap := s.ObserveDesktopContext()
	s.pulse.mu.Lock()
	s.pulse.workSnap = &snap
	s.pulse.workAt = time.Now()
	s.pulse.mu.Unlock()
	return snap
}

func (f *fragment) macPulseView(c *ui.Context) {
	s := f.s
	rep := s.ensureDiskScan(false)
	teal := theme.Seed(theme.SeedTeal)
	iris := theme.Seed(theme.SeedIris)
	now := c.Now()

	// Scrollable main content stage (Mobile-App-Mode) above the bottom tab bar.
	ui.Scroll(c.Key("mp-body")).Grow(1).Children(func() {
		ui.Column(c).Gap(12).Padding(0, 0, 12, 0).Children(func() {
			switch f.filter {
			case 0:
				// ---------- Tab 0: Visual-First Hero Landing Page ("空间全景") ----------
				ui.Column(c.Key("mp-hero")).Padding(16).Gap(10).Radius(20).Background(teal.Container).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						kit.CloverIcon(c, "mp-ico", teal, lucide.HardDrive(), 32)
						ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
							ui.Text(c, s.tr("Mac 磁盘空间全景", "Mac Storage Overview")).Font(theme.Display).FontSize(13).FontWeight(800).TextColor(teal.OnContainer).SingleLine()
							statusSub := s.tr("实时本地体检 · 数据不上传", "Live local scan · stays on Mac")
							if rep.Scanning {
								statusSub = s.tr("正在深度扫描常用目录…", "Scanning local directories…")
							}
							ui.Text(c, statusSub).FontSize(10.5).TextColor(teal.OnContainer).Opacity(0.8).SingleLine()
						})
						if mini(c, "mp-rescan", s.tr("重扫", "Rescan")) {
							s.ensureDiskScan(true)
						}
					})

					freeLabel := "—"
					totalSub := s.tr("正在读取卷容量…", "Reading volume…")
					if rep.TotalBytes > 0 {
						freeLabel = fmt.Sprintf("%.1f GB", float64(rep.FreeBytes)/(1<<30))
						totalSub = s.tr(
							fmt.Sprintf("剩余可用 · 已用 %d%%（共 %.0f GB）", rep.UsedPct, float64(rep.TotalBytes)/(1<<30)),
							fmt.Sprintf("Available · %d%% used of %.0f GB", rep.UsedPct, float64(rep.TotalBytes)/(1<<30)),
						)
					}
					ui.Column(c).Gap(2).Children(func() {
						ui.Text(c, freeLabel).Font(theme.Display).FontSize(36).FontWeight(850).LetterSpacing(-1.2).FontFeatures("tnum").TextColor(teal.OnContainer).SingleLine()
						ui.Text(c, totalSub).FontSize(11.5).FontWeight(600).TextColor(teal.OnContainer).Opacity(0.82).SingleLine()
					})

					// Expressive wavy storage progress bar
					frac := float32(rep.UsedPct) / 100
					if frac < 0.05 {
						frac = 0.05
					}
					kit.WavyProgress(c, "mp-wave", teal, frac, rep.Scanning && s.panel != nil, now)
				})

				// Visual 2x2 Category Tiles (tappable to drill down!)
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					lab(c, s.tr("主要占用分类", "Storage Breakdown")).Grow(1)
					if !s.currentPermissions().FullDiskAccess {
						if mini(c, "mp-fda", s.tr("授权全盘深度扫描", "Grant Full Disk")) {
							s.openFragment("builtin:permissions", nil, "user")
						}
					}
				})
				for rowIdx := 0; rowIdx < len(rep.Categories); rowIdx += 2 {
					rowIdx := rowIdx
					ui.Row(c.Key(fmt.Sprintf("catrow-%d", rowIdx))).Gap(8).Children(func() {
						for j := rowIdx; j < min(rowIdx+2, len(rep.Categories)); j++ {
							cat := rep.Categories[j]
							cSeed := theme.Seed(cat.Seed)
							tile := ui.Column(c.Key("tile-"+cat.ID)).Grow(1).Basis(0).Padding(12).Gap(5).Radius(16).
								Background(theme.Paper2).Border(1, theme.Line).Cursor(ui.CursorPointer).Role(ui.RoleButton).
								Label(s.tr(cat.NameZH, cat.NameEN))
							if tile.Hovered() {
								tile.Background(cSeed.Container).Border(1, cSeed.Primary.Alpha(0.32))
							}
							if tile.Children(func() {
								ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
									ui.Box(c).Size(8, 8).Radius(4).Background(cSeed.Primary)
									ui.Text(c, s.tr(cat.NameZH, cat.NameEN)).FontSize(11.5).FontWeight(700).TextColor(theme.Ink2).SingleLine().Grow(1)
								})
								ui.Text(c, fmtBytes(cat.Bytes)).Font(theme.Display).FontSize(20).FontWeight(800).FontFeatures("tnum").TextColor(theme.Ink).SingleLine()
								ui.Text(c, s.tr(cat.HintZH, cat.HintEN)).FontSize(10.5).TextColor(theme.Ink3).SingleLine()
							}).Clicked() {
								f.selected = cat.ID
								f.filter = 1
							}
						}
					})
				}

				// 1-Click AI Cleanup / Insight CTA
				cta := ui.Row(c.Key("mp-ai-clean")).Padding(11, 14).Gap(8).Radius(16).Background(iris.Primary).
					AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).Role(ui.RoleButton).
					Label(s.tr("让助理分析可安全清理项", "Ask assistant for safe cleanup tips"))
				if cta.Children(func() {
					ui.Icon(c, iconSpark).FontSize(14).TextColor(iris.OnPrimary)
					ui.Text(c, s.tr("让助理帮我分析哪些缓存可以安全清理", "Ask assistant what's safe to clean up")).
						FontSize(12.5).FontWeight(750).TextColor(iris.OnPrimary).SingleLine()
				}).Clicked() {
					var lines []string
					for _, cat := range rep.Categories {
						lines = append(lines, fmt.Sprintf("%s: %s (%s)", s.tr(cat.NameZH, cat.NameEN), fmtBytes(cat.Bytes), cat.Path))
					}
					prompt := s.tr(
						"帮我分析一下我 Mac 上这几个目录的空间占用，告诉我哪些最值得优先安全清理、具体怎么清（先给建议卡片，不要擅自删文件）：\n"+strings.Join(lines, "\n"),
						"Analyze my Mac storage breakdown and tell me what's safest to clean up first (show a clear card; don't delete anything without asking):\n"+strings.Join(lines, "\n"),
					)
					s.showMain("mac_pulse")
					s.send(prompt, "mac_pulse")
				}

			case 1:
				// ---------- Tab 1: Ranked Drill-Down ("占用排行") ----------
				items := rep.TopItems
				heading := s.tr("空间占用排行（前 12 项）", "Largest Local Folders & Files")
				if f.selected != "" {
					for _, cat := range rep.Categories {
						if cat.ID == f.selected {
							items = cat.SubItems
							heading = s.tr(cat.NameZH+" · 明细", cat.NameEN+" · Details")
							break
						}
					}
				}
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					if f.selected != "" {
						if mini(c, "mp-back", s.tr("← 全部", "← All")) {
							f.selected = ""
						}
					}
					lab(c, heading).Grow(1)
				})
				if len(items) == 0 {
					emptyState(c, s.tr("暂无超过 20 MB 的扫描结果，或点击下方重新扫描。", "No items over 20 MB found yet."))
				}
				maxBytes := int64(1)
				for _, it := range items {
					if it.Bytes > maxBytes {
						maxBytes = it.Bytes
					}
				}
				for i, it := range items {
					it := it
					pct := max(float32(0.08), float32(it.Bytes)/float32(maxBytes))
					ui.Column(c.Key(fmt.Sprintf("di-%d-%s", i, it.Name))).Padding(10, 12).Gap(6).Radius(14).
						Background(theme.Paper2).Border(1, theme.Line).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, it.Name).FontSize(13).FontWeight(700).TextColor(theme.Ink).Grow(1).SingleLine()
							ui.Text(c, fmtBytes(it.Bytes)).Font(theme.Display).FontSize(13).FontWeight(800).FontFeatures("tnum").TextColor(teal.Primary).Shrink(0)
						})
						ui.Row(c).FillWidth().Height(5).Radius(3).Background(theme.Paper3).ClipX().Children(func() {
							ui.Box(c).Grow(pct).Basis(0).FillHeight().Radius(3).Background(teal.Primary)
							if pct < 1 {
								ui.Box(c).Grow(1 - pct).Basis(0).FillHeight()
							}
						})
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							fine(c, shortenPath(it.Path)).Grow(1).SingleLine()
							if mini(c, fmt.Sprintf("rev-%d", i), s.tr("访达", "Finder")) {
								_ = exec.Command("open", "-R", it.Path).Start()
							}
							if mini(c, fmt.Sprintf("ask-%d", i), s.tr("问 AI", "Ask AI")) {
								s.showMain("mac_pulse")
								s.send(s.tr(
									fmt.Sprintf("我 Mac 上这个路径占了 %s：`%s`。它是什么文件？能安全清理吗？", fmtBytes(it.Bytes), it.Path),
									fmt.Sprintf("This path on my Mac takes %s: `%s`. What is it and is it safe to clean?", fmtBytes(it.Bytes), it.Path),
								), "mac_pulse")
							}
						})
					})
				}

			case 2:
				// ---------- Tab 2: Live Work Radar & Todo Source Setup ("工作雷达") ----------
				snap := s.cachedWorkSnapshot(false)
				st := s.settings.get()

				ui.Column(c.Key("mp-work-hero")).Padding(14).Gap(8).Radius(18).Background(iris.Container).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						kit.CloverIcon(c, "wk-ico", iris, lucide.Activity(), 28)
						ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
							ui.Text(c, s.tr("此刻桌面工作雷达", "Live Work Radar")).Font(theme.Display).FontSize(14).FontWeight(800).TextColor(iris.OnContainer).SingleLine()
							ui.Text(c, s.tr(
								fmt.Sprintf("%s · 识别到 %d 个活跃窗口", snap.TimeOfDay, len(snap.ActiveWindows)),
								fmt.Sprintf("%s · %d active windows detected", snap.TimeOfDay, len(snap.ActiveWindows)),
							)).FontSize(11).TextColor(iris.OnContainer).Opacity(0.84).SingleLine()
						})
						if mini(c, "wk-ref", s.tr("刷新", "Refresh")) {
							s.cachedWorkSnapshot(true)
						}
					})
					if len(snap.ActiveWindows) == 0 {
						ui.Text(c, s.tr("授权「屏幕录制」后可自动识别你正在处理的窗口与项目。", "Grant Screen Recording to auto-detect your active projects.")).FontSize(11.5).TextColor(iris.OnContainer)
					} else {
						for i, w := range snap.ActiveWindows {
							if i >= 4 {
								break
							}
							ui.Row(c.Key(fmt.Sprintf("aw-%d", i))).Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Box(c).Size(6, 6).Radius(3).Background(iris.Primary).Shrink(0)
								ui.Text(c, w).FontSize(12).FontWeight(600).TextColor(iris.OnContainer).SingleLine()
							})
						}
					}
					if btnEl(c.Key("wk-todo"), s.tr("✨ 分析当前工作并生成桌面待办", "✨ Analyze current work → Todos"), btnPrimary, true).Clicked() {
						s.showMain("mac_pulse")
						s.send(s.tr(
							"根据我当前桌面上的活跃窗口，帮我分析我现在手头正在推进的工作，拆出 3 条最关键的下一步行动并问我要不要直接加入桌面待办：\n"+snap.PromptSummary(),
							"Based on my active desktop windows, summarize what I'm currently working on and propose 3 crisp next-step todos:\n"+snap.PromptSummary(),
						), "mac_pulse")
					}
				})

				// Work message source selector (Feishu CLI vs WeChat desktop capture)
				ui.Column(c.Key("wk-src")).Padding(12).Gap(8).Radius(16).Background(theme.Paper2).Border(1, theme.Line).Children(func() {
					ui.Text(c, s.tr("把日常工作消息自动变成桌面待办", "Auto-turn daily work messages into desktop Todos")).
						Font(theme.Display).FontSize(13).FontWeight(800).TextColor(theme.Ink)
					fine(c, s.tr("告诉我你日常主要在哪里收工作消息，我来为你配好最省心的抓取方式：", "Pick where your daily work messages arrive:"))

					srcChoices := []struct {
						id, titleZH, titleEN, descZH, descEN string
					}{
						{"feishu", "飞书 / Lark", "Feishu / Lark", "优先用飞书 CLI / 接口读取未读消息与任务，精准不打扰", "Use Feishu CLI / API to read unread messages cleanly"},
						{"wechat", "微信 / 企业微信", "WeChat / WeCom", "无开放读取接口，可通过定时本地桌面感知提炼重要待办", "Uses periodic local screen/window capture to extract todos"},
						{"other", "邮件 / Slack / 其他", "Email / Slack / Other", "结合浏览器自动化（agent-browser）或桌面感知整理待办", "Combine agent-browser or desktop observation"},
					}
					for _, ch := range srcChoices {
						ch := ch
						sel := st.WorkSource == ch.id
						row := ui.Row(c.Key("src-"+ch.id)).Padding(9, 10).Gap(8).Radius(12).Background(theme.Paper).
							Border(1, theme.Line).AlignItems(ui.Center).Cursor(ui.CursorPointer).Role(ui.RoleButton).Label(s.tr(ch.titleZH, ch.titleEN))
						if sel {
							row.Background(iris.Container).Border(1.5, iris.Primary)
						}
						if row.Children(func() {
							ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
								ui.Text(c, s.tr(ch.titleZH, ch.titleEN)).FontSize(12.5).FontWeight(750).TextColor(theme.Ink).SingleLine()
								ui.Text(c, s.tr(ch.descZH, ch.descEN)).FontSize(10.5).TextColor(theme.Ink3)
							})
							if sel {
								statusPill(c, s.tr("已选", "Active"), theme.OkBg, theme.OkFg)
							}
						}).Clicked() {
							s.settings.update(func(x *Settings) { x.WorkSource = ch.id })
							s.showMain("mac_pulse")
							var p string
							switch ch.id {
							case "feishu":
								p = s.tr("我日常工作消息主要在飞书，帮我规划怎么用飞书 CLI 读取消息并自动整理成桌面待办卡片。", "My daily work messages are on Feishu. Help me set up Feishu CLI message-to-todo sync on my desktop.")
							case "wechat":
								p = s.tr("我日常工作消息主要在微信，帮我配置定时桌面感知方案，把微信里的重要事项整理成桌面待办。", "My work messages are on WeChat. Help me set up periodic desktop capture to turn key items into todos.")
							default:
								p = s.tr("我平时在邮件/Slack 等工具里收工作消息，帮我设计一个自动汇总到桌面待办的方案。", "I receive work messages via Email/Slack. Help me design an automated work-to-todo workflow.")
							}
							s.send(p, "mac_pulse")
						}
					}
				})
			}
		})
	})

	// Mobile-App-Mode Bottom Tab Bar (distinct from Split-Board paradigm).
	ui.Box(c).Height(1).Background(theme.Line)
	ui.Row(c.Key("mp-tabbar")).Padding(6, 4, 0, 4).Gap(6).AlignItems(ui.Center).Shrink(0).Children(func() {
		tabs := []struct {
			idx     int
			labelZH string
			labelEN string
			icon    *ui.SVG
		}{
			{0, "空间全景", "Storage", lucide.HardDrive()},
			{1, "占用排行", "Top Items", lucide.ChartBar()},
			{2, "工作雷达", "Work Radar", lucide.Activity()},
		}
		for _, tb := range tabs {
			tb := tb
			active := f.filter == tb.idx
			b := ui.Column(c.Key(fmt.Sprintf("mpt-%d", tb.idx))).Grow(1).Basis(0).Padding(6, 4).Gap(2).Radius(12).
				AlignItems(ui.Center).Cursor(ui.CursorPointer).Role(ui.RoleTab).Label(s.tr(tb.labelZH, tb.labelEN))
			fg := theme.Ink3
			if active {
				b.Background(teal.Container)
				fg = teal.OnContainer
			} else if b.Hovered() {
				b.Background(theme.Paper2)
				fg = theme.Ink2
			}
			if b.Children(func() {
				ui.Icon(c, tb.icon).FontSize(15).TextColor(fg)
				ui.Text(c, s.tr(tb.labelZH, tb.labelEN)).FontSize(10.5).FontWeight(700).TextColor(fg).SingleLine()
			}).Clicked() {
				f.filter = tb.idx
				if tb.idx == 2 {
					s.cachedWorkSnapshot(true)
				}
			}
		}
	})
}

func shortenPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
