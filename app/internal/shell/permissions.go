package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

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
	return macos.Permissions()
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
	}
}

// permissionsBody renders the interactive macOS permission authorization UI
// (used both inside the standalone builtin:permissions card and inline in chat).
func (s *Shell) permissionsBody(c *ui.Context, inline bool, onDone func()) {
	items := s.permissionItems()
	granted := 0
	for _, it := range items {
		if it.granted {
			granted++
		}
	}
	iris := theme.Seed(theme.SeedIris)

	ui.Column(c.Key("perm-root")).Gap(10).Children(func() {
		// Hero strip
		ui.Row(c.Key("perm-hero")).Padding(10, 12).Gap(10).Radius(16).Background(iris.Container).AlignItems(ui.Center).Children(func() {
			kit.CloverIcon(c, "perm-ico", iris, lucide.ShieldCheck(), 30)
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, s.tr(
					fmt.Sprintf("解锁 Mac 桌面感知与控制（%d/3）", granted),
					fmt.Sprintf("Unlock Mac Desktop Control (%d/3)", granted),
				)).Font(theme.Display).FontSize(13.5).FontWeight(800).TextColor(iris.OnContainer).SingleLine()
				ui.Text(c, s.tr(
					"所有权限仅在本机运行生效；授权后立刻为你分析当前工作与本机磁盘",
					"All permissions stay strictly local; unlock live workspace & disk analysis",
				)).FontSize(11).TextColor(iris.OnContainer).Opacity(0.84)
			})
		})

		for _, it := range items {
			it := it
			ui.Row(c.Key("pr-"+it.key)).Padding(10, 12).Gap(10).Radius(14).Background(theme.Paper2).
				Border(1, theme.Line).AlignItems(ui.Center).Children(func() {
				icBg, icFg := theme.WaitBg, theme.WaitFg
				if it.granted {
					icBg, icFg = theme.OkBg, theme.OkFg
				}
				ui.Box(c).Size(30, 30).Radius(10).Background(icBg).Shrink(0).Children(func() {
					ui.Icon(c, it.icon).FontSize(15).TextColor(icFg).Margin(ui.Auto)
				})
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, it.title).Font(theme.Display).FontSize(13).FontWeight(750).TextColor(theme.Ink).SingleLine()
						if it.granted {
							statusPill(c, s.tr("已授权", "Granted"), theme.OkBg, theme.OkFg)
						} else {
							statusPill(c, s.tr("未授权", "Needed"), theme.WaitBg, theme.WaitFg)
						}
					})
					ui.Text(c, it.desc).FontSize(11).TextColor(theme.Ink3)
				})
				if !it.granted {
					if btnEl(c.Key("go-"+it.key), s.tr("前往授权", "Grant"), btnPrimary, true).Clicked() {
						macos.OpenPrivacyPane(it.key)
					}
				}
			})
		}

		ui.Row(c.Key("perm-foot")).Gap(8).AlignItems(ui.Center).Children(func() {
			if btnEl(c.Key("perm-refresh"), s.tr("刷新状态", "Refresh"), btnGhost, true).Clicked() {
				s.invalidate()
			}
			ui.Spacer(c)
			cta := s.tr("稍后再说，先体验 →", "Continue for now →")
			if granted == 3 {
				cta = s.tr("已全部授权，开始感知桌面 →", "All granted, start →")
			} else if granted > 0 {
				cta = s.tr("先按当前权限开始体验 →", "Continue with granted →")
			}
			if btnEl(c.Key("perm-go"), cta, btnPrimary, true).Clicked() {
				s.settings.update(func(x *Settings) { x.PermPromptSeen = true })
				if onDone != nil {
					onDone()
				}
				s.triggerContextAwareGreeting()
			}
		})
		if inline {
			fine(c, s.tr("提示：系统设置勾选后，如未立即生效可点「刷新状态」。", "Tip: click Refresh after toggling permissions in macOS System Settings."))
		}
	})
}

func (f *fragment) permissionsView(c *ui.Context) {
	s := f.s
	ui.Scroll(c.Key("perm-scroll")).Grow(1).Children(func() {
		s.permissionsBody(c, false, func() {
			s.closeFragment(f, "user")
		})
	})
}

// ---------- Live Desktop Observation Snapshot (Context-Aware Greeting) ----------

// DesktopContextSnapshot captures what the user is actively doing on their Mac
// right now (time, frontmost & visible apps/windows, disk free space, screen capture path).
type DesktopContextSnapshot struct {
	CapturedAt      time.Time
	TimeOfDay       string
	FrontApp        string
	ActiveWindows   []string // e.g. "Antigravity — agent-lite", "Google Chrome — DeepSeek"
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
// current desktop environment (runs off the UI thread when invoked asynchronously).
func (s *Shell) ObserveDesktopContext() DesktopContextSnapshot {
	now := s.data.Now()
	snap := DesktopContextSnapshot{
		CapturedAt: now,
		TimeOfDay:  now.Format("15:04"),
		Perms:      s.currentPermissions(),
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

	snap.FrontApp = macos.FrontAppName()
	frames := macos.WindowBounds()
	seen := map[string]bool{}
	ignoreOwners := map[string]bool{
		"Agent Lite": true, "agent-lite-v6": true, "Window Server": true,
		"Dock": true, "SystemUIServer": true, "Control Center": true,
		"Notification Center": true, "Spotlight": true,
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

func (snap DesktopContextSnapshot) PromptSummary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Local time: %s (%s)\n", snap.TimeOfDay, timePeriodLabel(snap.CapturedAt))
	fmt.Fprintf(&b, "Permissions granted: screen_recording=%v, accessibility=%v, full_disk_access=%v\n",
		snap.Perms.ScreenRecording, snap.Perms.Accessibility, snap.Perms.FullDiskAccess)
	if snap.FrontApp != "" {
		fmt.Fprintf(&b, "Frontmost app: %s\n", snap.FrontApp)
	}
	if len(snap.ActiveWindows) > 0 {
		fmt.Fprintf(&b, "Visible desktop windows: %s\n", strings.Join(snap.ActiveWindows, " | "))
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

// singleSettingView renders a focused one-item floating setting micro-card
// containing ONLY the requested setting control (no 15-row clutter).
func (f *fragment) singleSettingView(c *ui.Context) {
	s := f.s
	st := s.settings.get()
	key := normalizeSettingKey(f.params["key"])

	if key == "permissions" {
		f.permissionsView(c)
		return
	}

	ui.Column(c.Key("ss-" + key)).Gap(10).Children(func() {
		switch key {
		case "model":
			model := 0
			if strings.Contains(st.Model, "pro") {
				model = 1
			}
			setRow(c, "ss-model", s.tr("模型", "Model"), st.Model, func() {
				if v, ok := seg(c, "model", model, "Flash", "Pro"); ok {
					m := Models[v]
					s.settings.update(func(x *Settings) { x.Model = m })
					go s.backend.SetModel(m, "")
				}
			})
		case "thinking":
			think := slices.Index(Thinkings, st.Thinking)
			setRow(c, "ss-thinking", s.tr("思考深度", "Thinking"), s.tr("默认低 · 关闭响应最快", "Default Low · Off is fastest"), func() {
				if v, ok := seg(c, "thinking", think, s.tr("关闭", "Off"), s.tr("低", "Low"), s.tr("中", "Mid"), s.tr("高", "High")); ok {
					t := Thinkings[v]
					s.settings.update(func(x *Settings) { x.Thinking = t })
					go s.backend.SetModel("", t)
				}
			})
		case "theme":
			skinIdx := max(0, slices.Index(theme.Skins, st.Theme))
			setRow(c, "ss-theme", s.tr("外观主题", "Theme"), s.tr("暖纸、深墨或毛玻璃风格", "Warm Paper, Dark Ink, or Frosted Glass"), func() {
				if v, ok := seg(c, "theme", skinIdx, s.tr("暖纸", "Paper"), s.tr("深墨", "Dark"), s.tr("毛玻璃", "Glass")); ok {
					sk := theme.Skins[v]
					s.settings.update(func(x *Settings) { x.Theme = sk })
					theme.SetSkin(sk)
					s.invalidate()
				}
			})
		case "language":
			langIdx := 0
			if st.Language == LangEN {
				langIdx = 1
			}
			setRow(c, "ss-lang", s.tr("语言 / Language", "Language / 语言"), s.tr("界面与新会话默认语言", "UI and new-session reply language"), func() {
				if v, ok := seg(c, "lang", langIdx, "中文", "English"); ok {
					s.setLanguage(Languages[v])
				}
			})
		case "mode":
			mode := 0
			if st.Mode == ModeLite {
				mode = 1
			}
			setRow(c, "ss-mode", s.tr("默认展开方式", "Mode"), s.tr("点击悬浮球或菜单栏时打开", "What the ball and tray open"), func() {
				if v, ok := seg(c, "mode", mode, s.tr("面板", "Panel"), s.tr("轻量", "Lite")); ok {
					s.setMode(v == 1)
				}
			})
		case "smart_suggest":
			v := st.smartSuggestEnabled()
			setRow(c, "ss-sug", s.tr("智能建议与补全", "Smart suggestions"), s.tr("对话后推荐下一步 & Tab 补全", "Next-step prompts & Tab ghost completion"), func() {
				if sw(c, "ss-sug", s.tr("智能建议与补全", "Smart suggestions"), &v) {
					val := v
					s.settings.update(func(x *Settings) { x.SmartSuggest = &val })
					if !val {
						s.clearSmartSuggestions(true)
					}
				}
			})
		case "cards_layer":
			layer := 0
			if st.CardsLayer == "floating" {
				layer = 1
			}
			setRow(c, "ss-layer", s.tr("卡片层级", "Cards layer"), s.tr("贴在桌面底层或始终悬浮置顶", "Under apps or always floating"), func() {
				if v, ok := seg(c, "layer", layer, s.tr("贴桌面", "Bottom"), s.tr("置顶悬浮", "Floating")); ok {
					s.settings.update(func(x *Settings) { x.CardsLayer = map[int]string{0: "bottom", 1: "floating"}[v] })
					s.relayer()
					s.arrange()
				}
			})
		case "card_motion":
			motionIdx := max(0, slices.Index(CardMotions, st.CardMotion))
			setRow(c, "ss-motion", s.tr("卡片出现特效", "Card entrance"), s.tr("点击即时重放当前卡片动效", "Click any style to preview live"), func() {
				if v, ok := seg(c, "motion", motionIdx,
					s.tr("3D翻折", "Hinge"),
					s.tr("反折", "Fold"),
					s.tr("渐入", "Fade"),
					s.tr("弹跳", "Pop"),
					s.tr("侧滑", "Glide"),
				); ok {
					s.setCardMotion(CardMotions[v])
				}
			})
		case "make_room":
			v := st.MakeRoom
			setRow(c, "ss-room", s.tr("自动避让其他窗口", "Make room around my apps"), s.tr("桌面卡片自动让出正在使用的应用", "Cards move out of active app windows"), func() {
				if sw(c, "ss-room", s.tr("自动避让其他窗口", "Make room"), &v) {
					s.settings.update(func(x *Settings) { x.MakeRoom = v })
					s.arrange()
				}
			})
		case "ball":
			v := st.Ball
			setRow(c, "ss-ball", s.tr("桌面悬浮球", "Floating ball"), s.tr("在屏幕角落显示常驻悬浮球", "Show floating orb on desktop"), func() {
				if sw(c, "ss-ball", s.tr("桌面悬浮球", "Floating ball"), &v) {
					s.setBall(v)
				}
			})
		case "clip_pause":
			paused := st.clipPaused(s.data.Now())
			setRow(c, "ss-clip", s.tr("暂停记录剪贴板", "Pause clipboard history"), s.tr("暂停期间复制内容不会入库", "Copies are not saved while paused"), func() {
				if sw(c, "ss-clip", s.tr("暂停记录剪贴板", "Pause history"), &paused) {
					s.setClipPaused(paused, 0)
				}
			})
		case "dev_mode":
			v := st.DeveloperMode
			setRow(c, "ss-dev", s.tr("开发者模式", "Developer mode"), s.tr("显示执行轨迹、缓存命中率与底层状态", "Show trace, cache hit rate, and diagnostics"), func() {
				if sw(c, "ss-dev", s.tr("开发者模式", "Developer mode"), &v) {
					s.settings.update(func(x *Settings) { x.DeveloperMode = v })
					s.invalidate()
				}
			})
		case "today_brief":
			v := st.TodayBrief
			setRow(c, "ss-brief", s.tr("晨间简报", "Morning brief"), s.tr("每天早上首次打开时展示今日概览", "Opens Today on first morning launch"), func() {
				if sw(c, "ss-brief", s.tr("晨间简报", "Morning brief"), &v) {
					s.settings.update(func(x *Settings) { x.TodayBrief = v })
				}
			})
		case "today_review":
			v := st.TodayReview
			setRow(c, "ss-review", s.tr("晚间回顾", "Evening review"), s.tr("每天 18:00 后提示收尾当天事项", "Offers evening wrap-up after 6 pm"), func() {
				if sw(c, "ss-review", s.tr("晚间回顾", "Evening review"), &v) {
					s.settings.update(func(x *Settings) { x.TodayReview = v })
				}
			})
		case "api_key":
			ui.Column(c).Gap(6).Children(func() {
				fine(c, s.tr("保存位置：~/.agent_lite/setting.json（明文）", "Stored in ~/.agent_lite/setting.json"))
				ui.Row(c.Key("ss-keyrow")).Gap(6).Children(func() {
					in := field(ui.TextInput(c, &f.keyDraft).Password().Placeholder("sk-…").Label("DeepSeek API key")).Grow(1)
					if (btnEl(c, s.tr("保存", "Save"), btnPrimary, true).Disabled(strings.TrimSpace(f.keyDraft) == "").Clicked() || in.Submitted()) && s.onKey != nil && strings.TrimSpace(f.keyDraft) != "" {
						if err := s.onKey(strings.TrimSpace(f.keyDraft)); err != nil {
							f.keyMsg = err.Error()
						} else {
							f.keyMsg = s.tr("已保存并重启助理。", "Saved and restarted.")
							s.SetupDone(true, false)
						}
						f.keyDraft = ""
					}
				})
				if f.keyMsg != "" {
					fine(c, f.keyMsg)
				}
			})
		default:
			fine(c, s.tr("未指定具体设置项，点击下方打开完整偏好设置。", "Open full Settings below to configure this option."))
		}

		ui.Row(c.Key("ss-foot")).AlignItems(ui.Center).Children(func() {
			fine(c, s.tr("~/.agent_lite/setting.json", "~/.agent_lite/setting.json")).Grow(1).SingleLine()
			if mini(c, "ss-all", s.tr("全部设置 →", "All settings →")) {
				s.openFragment("builtin:settings", nil, "user")
				s.closeFragment(f, "user")
			}
		})
	})
}
