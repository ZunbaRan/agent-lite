package shell

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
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

	devDirs := []string{
		filepath.Join(home, "Library", "Developer"),
		filepath.Join(home, "go", "pkg"),
		filepath.Join(home, ".npm"),
		filepath.Join(home, ".cache"),
	}
	devHintZH, devHintEN := "Xcode / Go / npm / HuggingFace 缓存", "Xcode / Go / npm caches"
	cacheDirs := []string{filepath.Join(home, "Library", "Caches")}
	if runtime.GOOS == "windows" {
		localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		if localApp == "" {
			localApp = filepath.Join(home, "AppData", "Local")
		}
		devDirs = []string{
			filepath.Join(localApp, "go-build"),
			filepath.Join(localApp, "npm-cache"),
			filepath.Join(localApp, "pip", "Cache"),
			filepath.Join(home, "go", "pkg"),
			filepath.Join(home, ".nuget", "packages"),
			filepath.Join(home, ".cargo"),
			filepath.Join(home, ".cache"),
		}
		devHintZH, devHintEN = "Go / npm / pip / NuGet / AI 模型缓存", "Go / npm / pip / NuGet caches"
		cacheDirs = []string{
			filepath.Join(localApp, "Temp"),
			filepath.Join(localApp, "Microsoft", "Edge", "User Data", "Default", "Cache"),
			filepath.Join(localApp, "Google", "Chrome", "User Data", "Default", "Cache"),
			filepath.Join(localApp, "CrashDumps"),
			filepath.Join(localApp, "D3DSCache"),
		}
	}

	specs := []struct {
		id, zh, en, seed, hintZH, hintEN string
		dirs                             []string
	}{
		{"dev", "开发与构建缓存", "Dev & Build Caches", theme.SeedIris, devHintZH, devHintEN, devDirs},
		{"downloads", "下载与安装包", "Downloads", theme.SeedTerracotta, "安装包、视频与临时压缩包", "Installers & archives",
			[]string{filepath.Join(home, "Downloads")}},
		{"docs", "文稿与桌面", "Documents & Desktop", theme.SeedTeal, "项目代码、文档与桌面文件", "Projects & desktop files",
			[]string{filepath.Join(home, "Documents"), filepath.Join(home, "Desktop")}},
		{"caches", "应用缓存", "App Caches", theme.SeedOchre, "浏览器与桌面软件临时缓存", "Browser & desktop app caches", cacheDirs},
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

func (f *fragment) macPulseView() {
	c := ui.Current()
	s := f.s
	rep := s.ensureDiskScan(false)
	teal := theme.Seed(theme.SeedTeal)
	iris := theme.Seed(theme.SeedIris)
	now := c.Now()

	// Scrollable main content stage (Mobile-App-Mode) above the bottom tab bar.
	ui.ScrollView().Key("mp-body").Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Gap(12), style.Padding(0, 0, 12, 0)).Children(func() {
			switch f.filter {
			case 0:
				// ---------- Tab 0: Visual-First Hero Landing Page ("空间全景") ----------
				ui.Column().Key("mp-hero").Style(style.Padding(16), style.Gap(10), style.Radius(20), style.Background(teal.Container)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						kit.CloverIcon("mp-ico", teal, lucide.HardDrive(), 32)
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
							heroTitle := s.tr("Mac 磁盘空间全景", "Mac Storage Overview")
							statusSub := s.tr("实时本地体检 · 数据不上传", "Live local scan · stays on Mac")
							if runtime.GOOS == "windows" {
								heroTitle = s.tr("Windows 磁盘空间全景", "Windows Storage Overview")
								statusSub = s.tr("实时本地体检 · 数据不上传", "Live local scan · stays on PC")
							}
							ui.Text(heroTitle).Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.TextColor(teal.OnContainer), style.SingleLine(true))
							if rep.Scanning {
								statusSub = s.tr("正在深度扫描常用目录…", "Scanning local directories…")
							}
							ui.Text(statusSub).Style(style.FontSize(10.5), style.TextColor(teal.OnContainer), style.Opacity(0.8), style.SingleLine(true))
						})
						mini("mp-rescan", s.tr("重扫", "Rescan")).OnClick(func() {
							s.ensureDiskScan(true)
						})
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
					ui.Column().Style(style.Gap(2)).Children(func() {
						ui.Text(freeLabel).Style(style.Font(theme.Display), style.FontSize(36), style.FontWeight(600), style.LetterSpacing(-1.2), style.FontFeatures("tnum"), style.TextColor(teal.OnContainer), style.SingleLine(true))
						ui.Text(totalSub).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(teal.OnContainer), style.Opacity(0.82), style.SingleLine(true))
					})

					// Expressive wavy storage progress bar
					frac := float32(rep.UsedPct) / 100
					if frac < 0.05 {
						frac = 0.05
					}
					kit.WavyProgress("mp-wave", teal, frac, rep.Scanning && s.panel != nil, now)
				})

				// Visual 2x2 Category Tiles (tappable to drill down!)
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					lab(s.tr("主要占用分类", "Storage Breakdown")).Style(style.Grow(1))
					if !s.currentPermissions().FullDiskAccess {
						mini("mp-fda", s.tr("授权全盘深度扫描", "Grant Full Disk")).OnClick(func() {
							s.openFragment("builtin:permissions", nil, "user")
						})
					}
				})
				for rowIdx := 0; rowIdx < len(rep.Categories); rowIdx += 2 {
					rowIdx := rowIdx
					ui.Row().Key(fmt.Sprintf("catrow-%d", rowIdx)).Style(style.Gap(8)).Children(func() {
						for j := rowIdx; j < min(rowIdx+2, len(rep.Categories)); j++ {
							cat := rep.Categories[j]
							cSeed := theme.Seed(cat.Seed)
							tile := ui.Column().Key("tile-"+cat.ID).Style(
								style.Grow(1), style.Basis(0), style.Padding(12), style.Gap(5), style.Radius(16),
								style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
								style.Hover(style.Background(cSeed.Container), style.BorderColor(cSeed.Primary.Alpha(0.32))),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(s.tr(cat.NameZH, cat.NameEN))
							tile.Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
									ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(cSeed.Primary))
									ui.Text(s.tr(cat.NameZH, cat.NameEN)).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true), style.Grow(1))
								})
								ui.Text(fmtBytes(cat.Bytes)).Style(style.Font(theme.Display), style.FontSize(20), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(theme.Ink), style.SingleLine(true))
								ui.Text(s.tr(cat.HintZH, cat.HintEN)).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
							}).OnClick(func() {
								f.selected = cat.ID
								f.filter = 1
								s.invalidate()
							})
						}
					})
				}

				// 1-Click AI Cleanup / Insight CTA
				cta := ui.Row().Key("mp-ai-clean").Style(style.Padding(11, 14), style.Gap(8), style.Radius(16), style.Background(iris.Primary), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).
					Label(s.tr("让助理分析可安全清理项", "Ask assistant for safe cleanup tips"))
				cta.Children(func() {
					ui.Icon(iconSpark).Style(style.FontSize(14), style.TextColor(iris.OnPrimary))
					ui.Text(s.tr("让助理帮我分析哪些缓存可以安全清理", "Ask assistant what's safe to clean up")).
						Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(iris.OnPrimary), style.SingleLine(true))
				}).OnClick(func() {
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
				})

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
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					if f.selected != "" {
						mini("mp-back", s.tr("← 全部", "← All")).OnClick(func() {
							f.selected = ""
							s.invalidate()
						})
					}
					lab(heading).Style(style.Grow(1))
				})
				if len(items) == 0 {
					emptyState(s.tr("暂无超过 20 MB 的扫描结果，或点击下方重新扫描。", "No items over 20 MB found yet."))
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
					ui.Column().Key(fmt.Sprintf("di-%d-%s", i, it.Name)).Style(style.Padding(10, 12), style.Gap(6), style.Radius(14), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text(it.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
							ui.Text(fmtBytes(it.Bytes)).Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(teal.Primary), style.NoShrink(true))
						})
						ui.Row().Style(style.Width(style.Fill), style.Height(5), style.Radius(3), style.Background(theme.Paper3), style.Overflow(style.ClipX)).Children(func() {
							ui.Box().Style(style.Grow(pct), style.Basis(0), style.Height(style.Fill), style.Radius(3), style.Background(teal.Primary))
							if pct < 1 {
								ui.Box().Style(style.Grow(1-pct), style.Basis(0), style.Height(style.Fill))
							}
						})
						ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
							fine(shortenPath(it.Path)).Style(style.Grow(1), style.SingleLine(true))
							mini(fmt.Sprintf("rev-%d", i), s.fileManagerName()).OnClick(func() {
								_ = revealInFileManager(it.Path)
							})
							mini(fmt.Sprintf("ask-%d", i), s.tr("问 AI", "Ask AI")).OnClick(func() {
								s.showMain("mac_pulse")
								s.send(s.tr(
									fmt.Sprintf("我 Mac 上这个路径占了 %s：`%s`。它是什么文件？能安全清理吗？", fmtBytes(it.Bytes), it.Path),
									fmt.Sprintf("This path on my Mac takes %s: `%s`. What is it and is it safe to clean?", fmtBytes(it.Bytes), it.Path),
								), "mac_pulse")
							})
						})
					})
				}

			case 2:
				// ---------- Tab 2: Live Work Radar & Todo Source Setup ("工作雷达") ----------
				snap := s.cachedWorkSnapshot(false)
				st := s.settings.get()

				ui.Column().Key("mp-work-hero").Style(style.Padding(14), style.Gap(8), style.Radius(18), style.Background(iris.Container)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						kit.CloverIcon("wk-ico", iris, lucide.Activity(), 28)
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
							ui.Text(s.tr("此刻桌面工作雷达", "Live Work Radar")).Style(style.Font(theme.Display), style.FontSize(14), style.FontWeight(600), style.TextColor(iris.OnContainer), style.SingleLine(true))
							ui.Text(s.tr(
								fmt.Sprintf("%s · 识别到 %d 个活跃窗口", snap.TimeOfDay, len(snap.ActiveWindows)),
								fmt.Sprintf("%s · %d active windows detected", snap.TimeOfDay, len(snap.ActiveWindows)),
							)).Style(style.FontSize(11), style.TextColor(iris.OnContainer), style.Opacity(0.84), style.SingleLine(true))
						})
						mini("wk-ref", s.tr("刷新", "Refresh")).OnClick(func() {
							s.cachedWorkSnapshot(true)
							s.invalidate()
						})
					})
					if len(snap.ActiveWindows) == 0 {
						ui.Text(s.tr("授权「屏幕录制」后可自动识别你正在处理的窗口与项目。", "Grant Screen Recording to auto-detect your active projects.")).Style(style.FontSize(11.5), style.TextColor(iris.OnContainer))
					} else {
						for i, w := range snap.ActiveWindows {
							if i >= 4 {
								break
							}
							ui.Row().Key(fmt.Sprintf("aw-%d", i)).Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(iris.Primary), style.NoShrink(true))
								ui.Text(w).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(iris.OnContainer), style.SingleLine(true))
							})
						}
					}
					btnEl(s.tr("✨ 分析当前工作并生成桌面待办", "✨ Analyze current work → Todos"), btnPrimary, true).Key("wk-ai").OnClick(func() {
						s.showMain("mac_pulse")
						s.send(s.tr(
							"根据我当前桌面上的活跃窗口，帮我分析我现在手头正在推进的工作，拆出 3 条最关键的下一步行动并问我要不要直接加入桌面待办：\n"+snap.PromptSummary(),
							"Based on my active desktop windows, summarize what I'm currently working on and propose 3 crisp next-step todos:\n"+snap.PromptSummary(),
						), "mac_pulse")
					})
				})

				// Work message source selector (Feishu CLI vs WeChat desktop capture)
				ui.Column().Key("wk-src").Style(style.Padding(12), style.Gap(8), style.Radius(16), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					ui.Text(s.tr("把日常工作消息自动变成桌面待办", "Auto-turn daily work messages into desktop Todos")).
						Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					fine(s.tr("告诉我你日常主要在哪里收工作消息，我来为你配好最省心的抓取方式：", "Pick where your daily work messages arrive:"))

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
						rowSt := style.Of(
							style.Padding(9, 10), style.Gap(8), style.Radius(12),
							style.Background(theme.Paper), style.BorderWidth(1), style.BorderColor(theme.Line),
							style.Align(style.Center), style.Cursor(style.CursorPointer),
						)
						if sel {
							rowSt = style.Of(rowSt, style.Background(iris.Container), style.BorderWidth(1.5), style.BorderColor(iris.Primary))
						}
						row := ui.Row().Key("src-"+ch.id).Style(rowSt).Role(ui.RoleButton).Label(s.tr(ch.titleZH, ch.titleEN))
						row.Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Text(s.tr(ch.titleZH, ch.titleEN)).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
								ui.Text(s.tr(ch.descZH, ch.descEN)).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
							})
							if sel {
								statusPill(s.tr("已选", "Active"), theme.OkBg, theme.OkFg)
							}
						}).OnClick(func() {
							s.settings.update(func(x *Settings) { x.WorkSource = ch.id })
							s.invalidate()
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
						})
					}
				})
			}
		})
	})

	// Mobile-App-Mode Bottom Tab Bar (distinct from Split-Board paradigm).
	ui.Box().Style(style.Height(1), style.Background(theme.Line))
	ui.Row().Key("mp-tabbar").Style(style.Padding(6, 4, 0, 4), style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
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
			st := style.Of(
				style.Grow(1), style.Basis(0), style.Padding(6, 4), style.Gap(2), style.Radius(12),
				style.Align(style.Center), style.Cursor(style.CursorPointer),
			)
			fg := theme.Ink3
			if active {
				st = style.Of(st, style.Background(teal.Container))
				fg = teal.OnContainer
			} else {
				st = style.Of(st, style.Hover(style.Background(theme.Paper2)))
			}
			b := ui.Column().Key(fmt.Sprintf("mpt-%d", tb.idx)).Style(st).Role(ui.RoleTab).Label(s.tr(tb.labelZH, tb.labelEN))
			b.Children(func() {
				ui.Icon(tb.icon).Style(style.FontSize(15), style.TextColor(fg))
				ui.Text(s.tr(tb.labelZH, tb.labelEN)).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
			}).OnClick(func() {
				f.filter = tb.idx
				if tb.idx == 2 {
					s.cachedWorkSnapshot(true)
				}
				s.invalidate()
			})
		}
	})
}

func shortenPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
