package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/macos"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// ---------- macOS Permission Onboarding Card (builtin:permissions) ----------

type permItem struct {
	key     string
	title   string
	desc    string
	granted bool
	icon    *ui.SVG
}

func (s *Shell) currentPermissions() macos.PermissionStatus {
	if s.panel == nil {
		// Headless unit tests: return deterministic status unless overridden.
		return s.testPerms
	}
	// Cache TCC probes for 3 seconds so render loops (Settings, Splash, Petals,
	// Mac Pulse) never repeat filesystem/TCC checks on every frame.
	if !s.permCachedAt.IsZero() && time.Since(s.permCachedAt) < 3*time.Second {
		return s.permCache
	}
	s.permCache = macos.Permissions()
	s.permCachedAt = time.Now()
	return s.permCache
}

func (s *Shell) refreshPermissionsNow() {
	s.permCachedAt = time.Time{}
	_ = s.currentPermissions()
	s.invalidate()
}

func (s *Shell) permissionItems() []permItem {
	p := s.currentPermissions()
	return []permItem{
		{
			key:     "screen",
			title:   s.tr("屏幕录制", "Screen Recording"),
			desc:    s.tr("看懂你此刻在忙什么，开场自动识别当前工作并生成桌面卡片", "See what you're working on right now for context-aware greetings & cards"),
			granted: p.ScreenRecording,
			icon:    lucide.Monitor(),
		},
		{
			key:     "accessibility",
			title:   s.tr("辅助功能与隐私", "Accessibility"),
			desc:    s.tr("允许助理跨软件读取窗口结构并模拟操作其他桌面应用", "Allow the assistant to inspect and operate desktop apps alongside you"),
			granted: p.Accessibility,
			icon:    lucide.MousePointer(),
		},
		{
			key:     "disk",
			title:   s.tr("完全磁盘访问", "Full Disk Access"),
			desc:    s.tr("用于本机磁盘空间深度体检、定位大缓存与整理本地工作区", "Enable deep local disk analysis, cache cleanup insights, and workspace scans"),
			granted: p.FullDiskAccess,
			icon:    lucide.HardDrive(),
		},
		{
			key:     "notifications",
			title:   s.tr("通知权限", "Notifications"),
			desc:    s.tr("用于定时提醒、后台任务完成、收件箱与局域网 A2A 新消息提醒", "Deliver reminders, background completions, Inbox alerts, and LAN A2A messages"),
			granted: p.Notifications,
			icon:    lucide.Bell(),
		},
	}
}

// permissionsBody renders the interactive macOS permission authorization UI
// (used both inside the standalone builtin:permissions card and inline in chat).
func (s *Shell) permissionsBody(inline bool, onDone func()) {
	items := s.permissionItems()
	granted := 0
	for _, it := range items {
		if it.granted {
			granted++
		}
	}
	iris := theme.Seed(theme.SeedIris)

	ui.Column().Key("perm-root").Style(style.Gap(10)).Children(func() {
		// Hero strip
		ui.Row().Key("perm-hero").Style(style.Padding(10, 12), style.Gap(10), style.Radius(16), style.Background(iris.Container), style.Align(style.Center)).Children(func() {
			kit.CloverIcon("perm-ico", iris, lucide.ShieldCheck(), 30)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(s.tr(
					fmt.Sprintf("解锁 Mac 桌面感知与控制（%d/%d）", granted, len(items)),
					fmt.Sprintf("Unlock Mac Desktop Control (%d/%d)", granted, len(items)),
				)).Style(style.Font(theme.Display), style.FontSize(13.5), style.FontWeight(600), style.TextColor(iris.OnContainer), style.SingleLine(true))
				ui.Text(s.tr(
					"所有权限仅在本机运行生效；授权后立刻为你分析当前工作与本机磁盘",
					"All permissions stay strictly local; unlock live workspace & disk analysis",
				)).Style(style.FontSize(11), style.TextColor(iris.OnContainer), style.Opacity(0.84))
			})
		})

		for _, it := range items {
			it := it
			ui.Row().Key("pr-"+it.key).Style(style.Padding(10, 12), style.Gap(10), style.Radius(14), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line), style.Align(style.Center)).Children(func() {
				icBg, icFg := theme.WaitBg, theme.WaitFg
				if it.granted {
					icBg, icFg = theme.OkBg, theme.OkFg
				}
				ui.Box().Style(style.Width(30), style.Height(30), style.Radius(10), style.Background(icBg), style.NoShrink(true)).Children(func() {
					ui.Icon(it.icon).Style(style.FontSize(15), style.TextColor(icFg), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(it.title).Style(style.Font(theme.Display), style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						if it.granted {
							statusPill(s.tr("已授权", "Granted"), theme.OkBg, theme.OkFg)
						} else {
							statusPill(s.tr("未授权", "Needed"), theme.WaitBg, theme.WaitFg)
						}
					})
					ui.Text(it.desc).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				if !it.granted {
					btnEl(s.tr("前往授权", "Grant"), btnPrimary, true).Key("grant-" + it.key).OnClick(func() {
						macos.OpenPrivacyPane(it.key)
						s.startPermissionWatch(onDone)
					})
				}
			})
		}

		ui.Row().Key("perm-foot").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			btnEl(s.tr("刷新状态", "Refresh"), btnGhost, true).Key("perm-refresh").OnClick(func() {
				macos.RefreshNotificationsGranted()
				s.permResetNote = ""
				s.permCachedAt = time.Time{}
				if p := s.currentPermissions(); p.ScreenRecording || p.Accessibility {
					s.settings.update(func(x *Settings) { x.PermPromptSeen = true })
					if onDone != nil {
						onDone()
					}
					s.completePermissionGuidance()
					return
				}
				s.invalidate()
			})
			resetLbl := s.tr("重置旧授权", "Reset Stale")
			if s.permResetting {
				resetLbl = s.tr("重置中…", "Resetting…")
			}
			btnEl(resetLbl, btnGhost, true).Key("perm-reset").Tooltip(s.tr(
				"更新版本后若系统设置已勾选但仍显示未授权，点击清理旧签名残留后重新授权",
				"Clear stale macOS TCC records after an app update when System Settings shows ON but access is still denied",
			)).OnClick(func() {
				if s.permResetting {
					return
				}
				s.permResetting = true
				s.permResetNote = ""
				s.invalidate()
				go func() {
					err := macos.ResetPermissions("all")
					s.onMain(func() {
						s.permResetting = false
						s.permCachedAt = time.Time{}
						_ = s.currentPermissions()
						if err != nil {
							s.permResetNote = s.tr(
								"部分权限受系统保护，请在系统设置中选中旧的 Agent Lite 点左下角「-」移除后再重新勾选。",
								"Some macOS TCC records are system-protected: select Agent Lite in System Settings, click '-' to remove the stale entry, then re-add.",
							)
						} else {
							s.permResetNote = s.tr(
								"已清理旧授权残留。请点上方「前往授权」重新勾选（若系统设置里仍有旧条目，请先点左下角「-」删掉再勾选）。",
								"Cleared stale TCC entries. Click Grant above to re-authorize (if a stale row remains in System Settings, remove it with '-' first).",
							)
						}
						s.invalidate()
						s.startPermissionWatch(onDone)
					})
				}()
			})
			ui.Spacer()
			cta := s.tr("暂不开启，直接问候 →", "Skip for now, greet me →")
			if granted == len(items) {
				cta = s.tr("已全部授权，开始问候 →", "All granted, start →")
			} else if granted > 0 {
				cta = s.tr("已开启授权，开始问候 →", "Continue with granted →")
			}
			btnEl(cta, btnPrimary, true).Key("perm-cta").OnClick(func() {
				s.settings.update(func(x *Settings) { x.PermPromptSeen = true })
				if onDone != nil {
					onDone()
				}
				s.completePermissionGuidance()
			})
		})
		if s.permResetNote != "" {
			ui.Row().Key("perm-reset-note").Style(style.Padding(8, 10), style.Radius(12), style.Background(theme.WaitBg), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Icon(lucide.RotateCcw()).Style(style.FontSize(12), style.TextColor(theme.WaitFg), style.NoShrink(true))
				ui.Text(s.permResetNote).Style(style.FontSize(11), style.TextColor(theme.WaitFg), style.Grow(1))
			})
		}
		if inline {
			fine(s.tr("提示：系统设置勾选「屏幕录制」或「辅助功能」后会自动感知并开始问候，也可点「刷新状态」或先跳过。", "Tip: once Screen Recording or Accessibility is toggled on in System Settings, greeting starts automatically."))
		}
	})
}

func (f *fragment) permissionsView() {
	s := f.s
	ui.ScrollView().Key("perm-scroll").Style(style.Grow(1)).Children(func() {
		s.permissionsBody(false, func() {
			s.closeFragment(f, "user")
		})
	})
}

// ---------- Live Desktop Observation Snapshot (Context-Aware Greeting) ----------

// DesktopContextSnapshot captures what the user is actively doing on their Mac
// right now (time, active browser page, frontmost & visible apps/windows,
// personal memory/wiki/projects, open todos & upcoming reminders/schedules).
type DesktopContextSnapshot struct {
	CapturedAt      time.Time
	TimeOfDay       string
	FrontApp        string
	BrowserPage     macos.BrowserPage
	ActiveWindows   []string // e.g. "Antigravity — agent-lite", "Google Chrome — DeepSeek"
	MemoryBrief     string
	MountedProjects []string
	OpenTodos       []string
	UpcomingItems   []string
	HasFeishu       bool
	HasWeChat       bool
	DiskUsedGB      float64
	DiskFreeGB      float64
	DiskTotalGB     float64
	DiskUsedPct     int
	ScreenImagePath string
	Perms           macos.PermissionStatus
}

// ObserveDesktopContext collects a fast, privacy-local snapshot of the user's
// current browser/window environment, memory/wiki, projects, todos & schedules
// (runs off the UI thread when invoked asynchronously; NEVER reads clipboard).
func (s *Shell) ObserveDesktopContext() DesktopContextSnapshot {
	return s.observeDesktopContextWith(s.SessionMountedProjects(s.sess.activeID), s.currentPermissions())
}

func (s *Shell) observeDesktopContextWith(mountedProjects []string, perms macos.PermissionStatus) DesktopContextSnapshot {
	if s.observeContextFn != nil {
		return s.observeContextFn()
	}
	now := s.data.Now()
	snap := DesktopContextSnapshot{
		CapturedAt:      now,
		TimeOfDay:       now.Format("15:04"),
		Perms:           perms,
		MountedProjects: mountedProjects,
	}
	// Always gather local memory, mounted projects, open todos & upcoming schedules
	// so greetings stay grounded even when macOS desktop permissions were declined.
	snap.MemoryBrief = s.buildGreetingMemoryBrief()
	if s.data != nil {
		if s.data.Todos != nil {
			for i, td := range s.data.Todos.List(apps.FilterOpen) {
				if i >= 4 {
					break
				}
				line := oneLine(td.Title, 48)
				if td.Due != nil && !td.Due.IsZero() {
					line += " (" + td.Due.Format("01-02 15:04") + ")"
				}
				snap.OpenTodos = append(snap.OpenTodos, line)
			}
		}
		if s.data.Reminders != nil {
			for i, rm := range s.data.Reminders.Upcoming() {
				if i >= 3 {
					break
				}
				snap.UpcomingItems = append(snap.UpcomingItems, fmt.Sprintf("%s @ %s", oneLine(rm.Text, 40), rm.At.Format("01-02 15:04")))
			}
		}
		if s.data.Schedules != nil {
			for i, sc := range s.data.Schedules.List(false) {
				if i >= 2 {
					break
				}
				if !sc.Enabled {
					continue
				}
				spec := string(sc.Kind)
				if sc.CronExpr != "" {
					spec = sc.CronExpr
				} else if sc.RunAt != nil && !sc.RunAt.IsZero() {
					spec = sc.RunAt.Format("01-02 15:04")
				}
				snap.UpcomingItems = append(snap.UpcomingItems, fmt.Sprintf("Schedule: %s (%s)", oneLine(sc.Title, 36), spec))
			}
		}
	}
	if total, free, ok := diskVolumeUsage("/"); ok && total > 0 {
		snap.DiskTotalGB = float64(total) / (1 << 30)
		snap.DiskFreeGB = float64(free) / (1 << 30)
		snap.DiskUsedGB = snap.DiskTotalGB - snap.DiskFreeGB
		snap.DiskUsedPct = int((snap.DiskUsedGB / snap.DiskTotalGB) * 100)
	}
	if s.panel == nil {
		return snap
	}

	// Only observe live macOS desktop windows / browser tabs when permitted.
	if !snap.Perms.ScreenRecording && !snap.Perms.Accessibility {
		return snap
	}

	snap.FrontApp = macos.FrontAppName()
	frames := macos.WindowBounds()
	seen := map[string]bool{}
	var browserOwners []string
	seenBrowser := map[string]bool{}
	ignoreOwners := map[string]bool{
		"Agent Lite": true, "agent-lite-v6": true, "Window Server": true,
		"Dock": true, "SystemUIServer": true, "Control Center": true,
		"Notification Center": true, "Spotlight": true,
	}
	if snap.FrontApp != "" && !ignoreOwners[snap.FrontApp] {
		browserOwners = append(browserOwners, snap.FrontApp)
		seenBrowser[strings.ToLower(snap.FrontApp)] = true
	}
	for _, fr := range frames {
		if fr.Layer != 0 || fr.W < 180 || fr.H < 120 {
			continue
		}
		owner := strings.TrimSpace(fr.Owner)
		if owner == "" || ignoreOwners[owner] {
			continue
		}
		low := strings.ToLower(owner)
		if !seenBrowser[low] {
			seenBrowser[low] = true
			browserOwners = append(browserOwners, owner)
		}
		if strings.Contains(low, "feishu") || strings.Contains(low, "lark") || strings.Contains(owner, "飞书") {
			snap.HasFeishu = true
		}
		if strings.Contains(low, "wechat") || strings.Contains(owner, "微信") {
			snap.HasWeChat = true
		}
		title := strings.TrimSpace(fr.Name)
		entry := owner
		if title != "" && !strings.EqualFold(title, owner) {
			entry = owner + " — " + oneLine(title, 48)
		}
		// Prefer titled entries over bare app names and avoid duplicates like "飞书" + "飞书 — 飞书".
		if entry == owner && seen["owner:"+owner] {
			continue
		}
		if !seen[entry] {
			seen[entry] = true
			if entry != owner {
				seen["owner:"+owner] = true
				// Replace an earlier bare owner entry with the richer titled entry.
				if idx := slices.Index(snap.ActiveWindows, owner); idx >= 0 {
					snap.ActiveWindows[idx] = entry
					continue
				}
			}
			snap.ActiveWindows = append(snap.ActiveWindows, entry)
			if len(snap.ActiveWindows) >= 6 {
				break
			}
		}
	}
	// Observe active browser tab (frontmost running browser only, 800ms timeout, query-stripped URL).
	snap.BrowserPage = macos.ActiveBrowserPage(browserOwners)

	// Check installed IM apps even if not frontmost right now.
	if !snap.HasFeishu {
		if _, err := os.Stat("/Applications/Feishu.app"); err == nil {
			snap.HasFeishu = true
		} else if _, err := os.Stat("/Applications/Lark.app"); err == nil {
			snap.HasFeishu = true
		}
	}
	if !snap.HasWeChat {
		if _, err := os.Stat("/Applications/WeChat.app"); err == nil {
			snap.HasWeChat = true
		}
	}
	if snap.Perms.ScreenRecording && s.dir != nil {
		outPath := filepath.Join(s.dir.Path(), "last_screen.jpg")
		if err := macos.CaptureScreen(outPath); err == nil {
			snap.ScreenImagePath = outPath
		}
	}
	return snap
}

func (s *Shell) buildGreetingMemoryBrief() string {
	if s.mem == nil {
		return ""
	}
	var parts []string
	if u := strings.TrimSpace(s.mem.StaticUserPrompt()); u != "" {
		parts = append(parts, "USER.md: "+oneLine(u, 180))
	}
	if w := s.mem.PersonalWiki(); w != nil {
		if idx := strings.TrimSpace(w.ReadNavigationDigest(6)); idx != "" {
			lines := strings.Split(idx, "\n")
			var kept []string
			for _, ln := range lines {
				ln = strings.TrimSpace(ln)
				if ln == "" || strings.HasPrefix(ln, "#") || strings.HasPrefix(ln, "<!--") {
					continue
				}
				kept = append(kept, oneLine(ln, 72))
				if len(kept) >= 4 {
					break
				}
			}
			if len(kept) > 0 {
				parts = append(parts, "Personal Wiki: "+strings.Join(kept, " ; "))
			}
		}
	}
	if projs := s.mem.ListProjects(false); len(projs) > 0 {
		var names []string
		for i, p := range projs {
			if i >= 4 {
				break
			}
			names = append(names, p.Title+" ("+p.ID+")")
		}
		parts = append(parts, "Projects: "+strings.Join(names, ", "))
	}
	return strings.Join(parts, "\n")
}

func (snap DesktopContextSnapshot) PromptSummary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Local time: %s (%s)\n", snap.TimeOfDay, timePeriodLabel(snap.CapturedAt))
	fmt.Fprintf(&b, "Permissions granted: screen_recording=%v, accessibility=%v, full_disk_access=%v\n",
		snap.Perms.ScreenRecording, snap.Perms.Accessibility, snap.Perms.FullDiskAccess)
	if !snap.Perms.ScreenRecording && !snap.Perms.Accessibility {
		b.WriteString("Desktop observation status: macOS Screen Recording/Accessibility not granted; greet warmly using available memory, todos, projects, and time of day without claiming to see their screen.\n")
	}
	if snap.BrowserPage.Title != "" || snap.BrowserPage.URL != "" {
		fmt.Fprintf(&b, "Active browser page: %s — %s", snap.BrowserPage.Browser, oneLine(snap.BrowserPage.Title, 80))
		if snap.BrowserPage.URL != "" {
			fmt.Fprintf(&b, " (%s)", snap.BrowserPage.URL)
		}
		b.WriteString("\n")
	}
	if snap.FrontApp != "" {
		fmt.Fprintf(&b, "Frontmost app: %s\n", snap.FrontApp)
	}
	if len(snap.ActiveWindows) > 0 {
		fmt.Fprintf(&b, "Visible desktop windows: %s\n", strings.Join(snap.ActiveWindows, " | "))
	}
	if len(snap.MountedProjects) > 0 {
		fmt.Fprintf(&b, "Mounted projects in this session: %s\n", strings.Join(snap.MountedProjects, ", "))
	}
	if snap.MemoryBrief != "" {
		fmt.Fprintf(&b, "Personal memory & wiki snapshot:\n%s\n", snap.MemoryBrief)
	}
	if len(snap.OpenTodos) > 0 {
		fmt.Fprintf(&b, "Open todos: %s\n", strings.Join(snap.OpenTodos, " | "))
	}
	if len(snap.UpcomingItems) > 0 {
		fmt.Fprintf(&b, "Upcoming reminders & schedules: %s\n", strings.Join(snap.UpcomingItems, " | "))
	}
	if snap.DiskTotalGB > 0 && (snap.DiskUsedPct >= 82 || snap.DiskFreeGB < 30) {
		fmt.Fprintf(&b, "Mac disk space warning (low!): %.1f GB free / %.0f GB total (%d%% used)\n",
			snap.DiskFreeGB, snap.DiskTotalGB, snap.DiskUsedPct)
	}
	if snap.HasFeishu || snap.HasWeChat {
		fmt.Fprintf(&b, "Detected IM apps: feishu=%v, wechat=%v\n", snap.HasFeishu, snap.HasWeChat)
	}
	if snap.ScreenImagePath != "" {
		fmt.Fprintf(&b, "Latest local screen capture saved at: %s\n", snap.ScreenImagePath)
	}
	return b.String()
}

func timePeriodLabel(t time.Time) string {
	h := t.Hour()
	switch {
	case h < 5:
		return "late night / 深夜"
	case h < 9:
		return "early morning / 清晨"
	case h < 12:
		return "morning / 上午"
	case h < 14:
		return "midday / 中午"
	case h < 18:
		return "afternoon / 下午"
	case h < 22:
		return "evening / 晚上"
	default:
		return "late evening / 深夜"
	}
}

// ---------- Single-Setting Micro-Card (builtin:setting?key=...) ----------

func (s *Shell) singleSettingTitle(key string) string {
	switch normalizeSettingKey(key) {
	case "model":
		return s.tr("模型设置", "Model")
	case "thinking":
		return s.tr("思考深度", "Thinking depth")
	case "theme":
		return s.tr("外观主题", "Theme")
	case "language":
		return s.tr("界面与对话语言", "Language")
	case "mode":
		return s.tr("默认展开方式", "Default mode")
	case "smart_suggest":
		return s.tr("智能建议与补全", "Smart suggestions")
	case "cards_layer":
		return s.tr("桌面卡片层级", "Cards layer")
	case "make_room":
		return s.tr("自动避让窗口", "Make room")
	case "ball":
		return s.tr("桌面悬浮球", "Floating ball")
	case "clip_pause":
		return s.tr("剪贴板记录", "Clipboard history")
	case "dev_mode":
		return s.tr("开发者模式", "Developer mode")
	case "today_brief":
		return s.tr("晨间简报", "Morning brief")
	case "today_review":
		return s.tr("晚间回顾", "Evening review")
	case "permissions":
		return s.tr("系统权限授权", "Permissions")
	case "api_key":
		return s.tr("DeepSeek API 密钥", "DeepSeek API key")
	default:
		if spec, ok := s.LookupSurface("setting:" + key); ok {
			return spec.Title
		}
		return s.tr("快捷设置", "Quick Setting")
	}
}

func normalizeSettingKey(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	switch k {
	case "lang", "language", "语言":
		return "language"
	case "model", "模型":
		return "model"
	case "thinking", "think", "思考", "思考深度":
		return "thinking"
	case "theme", "skin", "外观", "主题":
		return "theme"
	case "mode", "lite", "panel", "模式":
		return "mode"
	case "smart_suggest", "suggest", "suggestions", "智能建议":
		return "smart_suggest"
	case "cards_layer", "layer", "层级":
		return "cards_layer"
	case "make_room", "room", "避让":
		return "make_room"
	case "ball", "悬浮球":
		return "ball"
	case "clip_pause", "clipboard", "剪贴板":
		return "clip_pause"
	case "dev_mode", "developer", "developer_mode", "开发者":
		return "dev_mode"
	case "today_brief", "brief", "晨间简报":
		return "today_brief"
	case "today_review", "review", "晚间回顾":
		return "today_review"
	case "permissions", "permission", "perm", "权限":
		return "permissions"
	case "api_key", "key", "apikey":
		return "api_key"
	}
	return k
}

// singleSettingView delegates legacy builtin:setting?key=... directly to the
// unified canonical setting item renderer (setting_items.go).
func (f *fragment) singleSettingView() {
	f.s.renderSingleSettingSurface(f.params["key"], f)
}
