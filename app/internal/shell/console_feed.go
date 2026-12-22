package shell

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/a2a"
	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

type feedUIState struct {
	tab            string // "posts" | "sources"
	sourceFilterID string // "" = all
	addOpen        bool
	packsOpen      bool
	newName        string
	newTarget      string
	newPreset      string // "workday_morning" | "daily_morning" | "daily_evening" | "every_2h"

	thumbMu  sync.Mutex
	thumbs   map[string]ui.ImageSource
	fetching map[string]bool
}

var (
	feedUIMu     sync.Mutex
	feedUIStates = map[*Shell]*feedUIState{}
)

func feedUI(s *Shell) *feedUIState {
	feedUIMu.Lock()
	st, ok := feedUIStates[s]
	feedUIMu.Unlock()
	if ok {
		return st
	}
	feedUIMu.Lock()
	defer feedUIMu.Unlock()
	if st, ok = feedUIStates[s]; ok {
		return st
	}
	st = &feedUIState{
		tab:       "posts",
		newPreset: "workday_morning",
		thumbs:    map[string]ui.ImageSource{},
		fetching:  map[string]bool{},
	}
	feedUIStates[s] = st
	return st
}

func isPublicFeedHTTPURL(u *url.URL) bool {
	if u == nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return false
		}
	}
	return true
}

func resolveLocalFeedImagePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		if u, err := url.Parse(trimmed); err == nil && u.Path != "" {
			trimmed = u.Path
		}
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "http://") ||
		strings.HasPrefix(strings.ToLower(trimmed), "https://") ||
		strings.HasPrefix(strings.ToLower(trimmed), "data:") {
		return ""
	}
	if info, err := os.Stat(trimmed); err == nil && !info.IsDir() {
		return trimmed
	}
	return ""
}

func openFeedImageTarget(raw string) bool {
	if local := resolveLocalFeedImagePath(raw); local != "" {
		var cmd *exec.Cmd
		switch runtime.GOOS {
		case "darwin":
			cmd = exec.Command("open", local)
		case "windows":
			cmd = exec.Command("cmd", "/c", "start", "", local)
		default:
			cmd = exec.Command("xdg-open", local)
		}
		return cmd.Start() == nil
	}
	return openSafeFeedURL(raw)
}

func feedImageShortLabel(raw string, idx int) string {
	if local := resolveLocalFeedImagePath(raw); local != "" {
		return filepath.Base(local)
	}
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Host != "" {
		base := filepath.Base(strings.TrimRight(u.Path, "/"))
		if base != "" && base != "." && base != "/" {
			return base
		}
		return u.Hostname()
	}
	return fmt.Sprintf("Image %d", idx+1)
}

func (s *Shell) feedImageThumb(fu *feedUIState, raw string) ui.ImageSource {
	if s == nil || fu == nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	if local := resolveLocalFeedImagePath(raw); local != "" {
		return s.clipThumb(local)
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !isPublicFeedHTTPURL(u) {
		return nil
	}
	key := u.String()
	fu.thumbMu.Lock()
	if src, ok := fu.thumbs[key]; ok {
		fu.thumbMu.Unlock()
		return src
	}
	if fu.fetching[key] {
		fu.thumbMu.Unlock()
		return nil
	}
	fu.fetching[key] = true
	fu.thumbMu.Unlock()

	go func(target string) {
		var decoded ui.ImageSource
		client := &http.Client{Timeout: 5 * time.Second}
		if resp, err := client.Get(target); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if data, rErr := io.ReadAll(io.LimitReader(resp.Body, 3<<20)); rErr == nil && len(data) > 0 {
					if img, dErr := ui.DecodeImage(data); dErr == nil {
						decoded = img
					}
				}
			}
		}
		fu.thumbMu.Lock()
		delete(fu.fetching, target)
		if len(fu.thumbs) >= 32 {
			evict := 16
			for k := range fu.thumbs {
				delete(fu.thumbs, k)
				evict--
				if evict <= 0 {
					break
				}
			}
		}
		fu.thumbs[target] = decoded
		fu.thumbMu.Unlock()
		if decoded != nil {
			s.onMain(func() { s.invalidate() })
		}
	}(key)
	return nil
}

func openSafeFeedURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return false
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u.String())
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u.String())
	default:
		cmd = exec.Command("xdg-open", u.String())
	}
	return cmd.Start() == nil
}

// feedUnreadBadgeCount returns the count of unread scheduled feed posts.
func (s *Shell) feedUnreadBadgeCount() int {
	if s == nil || s.data == nil || s.data.Feeds == nil {
		return 0
	}
	return s.data.Feeds.UnreadCount()
}

// triggerAllEnabledFeedSources dispatches all active FeedSource scheduled tasks immediately.
func (s *Shell) triggerAllEnabledFeedSources() int {
	if s == nil || s.data == nil || s.data.Feeds == nil || s.data.Schedules == nil {
		return 0
	}
	triggered := 0
	for _, src := range s.data.Feeds.ListSources() {
		if !src.Enabled || src.ScheduleID == "" {
			continue
		}
		if fired, err := s.data.Schedules.TriggerNow(src.ScheduleID); err == nil {
			s.scheduleFired(fired)
			triggered++
		}
	}
	return triggered
}

// consoleFeedView renders the standalone 「动态」 full-stage view in Board mode.
// Business architecture:
//   - Backed 1:1 by recurring scheduled tasks (Data.Feeds <-> Data.Schedules)
//   - Strictly decoupled from 「待办」 (Todos / Inbox)
//   - Supports rich/brief digest reading, source subscription CRUD, and instant scheduled refresh.
func (s *Shell) consoleFeedView() {
	fu := feedUI(s)
	accent := s.consoleAccent()

	var sources []apps.FeedSource
	var posts []apps.FeedPost
	var unreadCnt int
	if s.data != nil && s.data.Feeds != nil {
		sources = s.data.Feeds.ListSources()
		posts = s.data.Feeds.ListPosts(fu.sourceFilterID, false)
		unreadCnt = s.data.Feeds.UnreadCount()
	}
	enabledSources := 0
	for _, src := range sources {
		if src.Enabled {
			enabledSources++
		}
	}

	feedMode := s.console.feedMode
	if feedMode == "" {
		feedMode = "rich"
	}
	if fu.tab == "" {
		fu.tab = "posts"
	}

	ui.ScrollView().Key("c-feed-page-scroll").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest),
	).Children(func() {
		ui.Column().Key("c-feed-page").Style(
			style.MaxWidth(860), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
			style.Padding(22, 28, 44, 28), style.Gap(16),
		).Children(func() {
			// 1. Page Header
			ui.Row().Style(style.Align(style.Center), style.Gap(12), style.Wrap(true)).Children(func() {
				ui.Box().Style(
					style.Width(36), style.Height(36), style.Radius(11),
					style.Background(accent.Container), style.NoShrink(true),
				).Children(func() {
					ui.Icon(lucide.Rss()).Style(style.FontSize(17), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Text(s.tr("动态", "Feed")).Style(style.Font(theme.Display), style.FontSize(19), style.FontWeight(650), style.TextColor(theme.Ink))
						s.consolePill(
							fmt.Sprintf(s.tr("已启用 %d/%d 个定时监控源", "%d/%d scheduled sources active"), enabledSources, len(sources)),
							theme.SurfaceContainer, theme.Ink2,
						)
					})
					ui.Text(s.tr("依托周期定时任务持续巡检你关注的网站、行业与项目信息源，按「摘要 + 原文链接」独立沉淀推送。",
						"Backed by recurring scheduled tasks: monitors your subscribed sources and curates summaries with source links.")).
						Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})

				// 图文 / 简要 mode toggle
				ui.Row().Key("c-feed-mode").Style(
					style.Padding(3), style.Radius(999), style.Gap(2), style.Background(theme.SurfaceContainer), style.NoShrink(true),
				).Children(func() {
					modePill := func(id, lbl string) {
						act := feedMode == id
						bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
						if act {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						ui.Box().Key("c-feed-m-" + id).Style(
							style.Padding(5, 12), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg))
						}).OnClick(func() {
							s.console.feedMode = id
							s.invalidate()
						})
					}
					modePill("rich", s.tr("图文", "Rich"))
					modePill("brief", s.tr("简要", "Brief"))
				})

				if enabledSources > 0 {
					s.consoleQuietBtn("c-feed-run-all", s.tr("立即巡检", "Run Check Now"), func() {
						n := s.triggerAllEnabledFeedSources()
						if n > 0 {
							s.consoleToast(fmt.Sprintf(s.tr("已触发 %d 个监控源定时巡检", "Triggered %d scheduled feed checks"), n))
						}
					})
				}

				packsLbl := s.tr("场景包", "Starter Packs")
				if fu.packsOpen {
					packsLbl = s.tr("收起场景包", "Hide Packs")
				}
				s.consoleQuietBtn("c-feed-packs-btn", packsLbl, func() {
					fu.packsOpen = !fu.packsOpen
					s.invalidate()
				})

				addLbl := s.tr("+ 添加监控源", "+ Add Source")
				if fu.addOpen {
					addLbl = s.tr("取消", "Cancel")
				}
				s.consolePrimaryBtn("c-feed-add-btn", addLbl, func() {
					fu.addOpen = !fu.addOpen
					s.invalidate()
				})
			})

			if fu.packsOpen {
				s.renderStarterPacksCard(fu)
			}

			// 2. Inline "+ 添加监控源" Form (writes FeedSource + underlying ScheduledTask!)
			if fu.addOpen {
				s.renderAddFeedSourceCard(fu)
			}

			// 3. Sub-navigation bar: 动态推送 | 监控源管理  +  查看周期任务 →
			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				tabIDs := []string{"posts", "sources"}
				tabIdx := 0
				if fu.tab == "sources" {
					tabIdx = 1
				}
				postsLabel := fmt.Sprintf(s.tr("动态推送 (%d)", "Updates (%d)"), len(posts))
				sourcesLabel := fmt.Sprintf(s.tr("监控源管理 (%d)", "Sources (%d)"), len(sources))
				s.consoleFilterChips("c-feed-subtabs", []string{postsLabel, sourcesLabel}, tabIdx, func(i int) {
					fu.tab = tabIDs[i]
					s.invalidate()
				})

				ui.Spacer()

				if unreadCnt > 0 && fu.tab == "posts" {
					s.consoleQuietBtn("c-feed-mark-read", s.tr("全部标为已读", "Mark All Read"), func() {
						if s.data != nil && s.data.Feeds != nil {
							s.data.Feeds.MarkAllRead()
							s.invalidate()
						}
					})
				}

				s.consoleQuietBtn("c-feed-goto-sched", s.tr("查看周期定时任务 →", "View Scheduled Tasks →"), func() {
					s.consoleSwitchView(cViewAutomations)
				})
			})

			if fu.tab == "sources" {
				s.renderFeedSourcesSection(fu, sources)
				return
			}

			// 4. Per-source quick filter pills when multiple sources exist
			if len(sources) > 0 {
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					filterPill := func(id, lbl string) {
						act := fu.sourceFilterID == id
						bg, fg, fw := theme.SurfaceLow, theme.Ink2, style.Weight(500)
						if act {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						ui.Row().Key("c-feed-srcf-" + id).Style(
							style.Height(28), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							fu.sourceFilterID = id
							s.invalidate()
						})
					}
					filterPill("", s.tr("全部来源", "All Sources"))
					for _, src := range sources {
						filterPill(src.ID, src.Name)
					}
				})
			}

			// 5. Scheduled Monitoring Digest Stream
			s.renderFeedPostsSection(fu, posts, sources, feedMode)
		})
	})
}

func (s *Shell) renderAddFeedSourceCard(fu *feedUIState) {
	accent := s.consoleAccent()
	presets := []struct {
		id  string
		lbl string
	}{
		{"workday_morning", s.tr("每个工作日 08:30", "Workdays 08:30")},
		{"daily_morning", s.tr("每日 09:00 早报", "Daily 09:00")},
		{"daily_evening", s.tr("每日 18:00 晚报", "Daily 18:00")},
		{"every_2h", s.tr("每 2 小时巡检", "Every 2 Hours")},
	}
	if fu.newPreset == "" {
		fu.newPreset = "workday_morning"
	}

	submit := func() {
		if s.data == nil || s.data.Feeds == nil {
			return
		}
		name := strings.TrimSpace(s.strSig("feed:new:name", &fu.newName).Peek())
		target := strings.TrimSpace(s.strSig("feed:new:target", &fu.newTarget).Peek())
		if name == "" {
			s.consoleToast(s.tr("请填写监控源名称", "Please enter a source name"))
			return
		}
		src, err := s.data.Feeds.AddSource(apps.NewFeedSource{
			Name:           name,
			Target:         target,
			SchedulePreset: fu.newPreset,
		})
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		s.setStr("feed:new:name", &fu.newName, "")
		s.setStr("feed:new:target", &fu.newTarget, "")
		fu.addOpen = false
		s.consoleToast(s.tr("已添加动态监控源并创建周期定时任务：", "Added feed source & scheduled task: ") + src.Name)
		s.invalidate()
	}

	s.consoleCard("c-feed-add-card", func() {
		ui.Text(s.tr("添加动态监控源（自动同步创建周期定时任务）", "Add Monitoring Source (Backed by Scheduled Task)")).
			Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))

		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Text(s.tr("监控名称", "Source Name")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
			s.bindInput("feed:new:name", &fu.newName, nil).
				Placeholder(s.tr("例如：AI 大模型与开源技术动态", "e.g. AI & Open-Source Releases")).
				OnSubmit(submit).Key("c-feed-in-name").Style(style.Width(style.Fill), s.consoleInputStyle())
		})

		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Text(s.tr("监控网址 / 信息源与关键词", "URLs, Domains & Keywords")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
			s.bindInput("feed:new:target", &fu.newTarget, nil).
				Placeholder(s.tr("例如：github.com / news.ycombinator.com · 关键词：Agent、MCP、Go", "e.g. github.com · keywords: Agent, MCP")).
				OnSubmit(submit).Key("c-feed-in-target").Style(style.Width(style.Fill), s.consoleInputStyle())
		})

		ui.Column().Style(style.Gap(6)).Children(func() {
			ui.Text(s.tr("定时巡检与推送周期", "Scheduled Cadence")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, p := range presets {
					p := p
					act := fu.newPreset == p.id
					bg, fg := theme.SurfaceLow, theme.Ink2
					if act {
						bg, fg = accent.Container, accent.OnContainer
					}
					ui.Row().Key("c-feed-pre-" + p.id).Style(
						style.Height(30), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(p.lbl).Children(func() {
						ui.Text(p.lbl).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(fg))
					}).OnClick(func() {
						fu.newPreset = p.id
						s.invalidate()
					})
				}
			})
		})

		ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
			s.consoleQuietBtn("c-feed-add-cancel", s.tr("取消", "Cancel"), func() {
				fu.addOpen = false
				s.invalidate()
			})
			s.consolePrimaryBtn("c-feed-add-save", s.tr("保存并开启定时监控", "Save & Schedule"), submit)
		})
	})
}

func (s *Shell) renderFeedSourcesSection(fu *feedUIState, sources []apps.FeedSource) {
	if len(sources) == 0 {
		s.renderFeedStarterTemplates(fu)
		return
	}

	s.consoleCard("c-feed-sources-card", func() {
		ui.Text(s.tr("已配置的动态监控源", "Configured Monitoring Sources")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("每个监控源对应一条周期定时任务；暂停监控源会同步暂停定时抓取，绝不会混入待办清单。",
			"Each source binds 1:1 to a recurring scheduled task; pausing pauses scheduled runs.")).
			Style(style.FontSize(11.5), style.TextColor(theme.Ink3))

		s.consoleList("c-feed-src-list", len(sources), func(i int) {
			src := sources[i]
			s.consoleRow("c-feed-src-"+src.ID, nil, func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(src.Name).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
						if src.Enabled {
							s.consolePill(s.tr("定时巡检中", "Active"), theme.OkBg, theme.OkFg)
						} else {
							s.consolePill(s.tr("已暂停", "Paused"), theme.SurfaceContainer, theme.Ink3)
						}
						s.consolePill(src.ScheduleLabel, theme.SurfaceLow, theme.Ink2)
					})
					ui.Text(src.Target).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.SingleLine(true))
					if src.LastRunAt != nil {
						ui.Text(s.tr("最近巡检：", "Last checked: ") + src.LastRunAt.Format("01-02 15:04")).
							Style(style.FontSize(11), style.TextColor(theme.Ink3))
					}
				})

				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					if src.ScheduleID != "" && s.data != nil && s.data.Schedules != nil {
						s.consoleQuietBtn("c-feed-src-run-"+src.ID, s.tr("立即抓取", "Run Now"), func() {
							if fired, err := s.data.Schedules.TriggerNow(src.ScheduleID); err == nil {
								s.scheduleFired(fired)
								s.consoleToast(s.tr("已触发动态巡检：", "Triggered feed check: ") + src.Name)
							}
						})
					}
					s.consoleGhostBtn("c-feed-src-del-"+src.ID, s.tr("删除", "Delete"), func() {
						if s.data != nil && s.data.Feeds != nil {
							_ = s.data.Feeds.DeleteSource(src.ID)
							if fu.sourceFilterID == src.ID {
								fu.sourceFilterID = ""
							}
							s.consoleToast(s.tr("已删除监控源及关联定时任务：", "Deleted source & schedule: ") + src.Name)
							s.invalidate()
						}
					})
					s.consoleToggleSwitch("c-feed-src-sw-"+src.ID, src.Name, src.Enabled, func() {
						if s.data != nil && s.data.Feeds != nil {
							_, _ = s.data.Feeds.SetSourceEnabled(src.ID, !src.Enabled)
							s.invalidate()
						}
					})
				})
			})
		})
	})
}

func (s *Shell) renderFeedPostsSection(fu *feedUIState, posts []apps.FeedPost, sources []apps.FeedSource, feedMode string) {
	accent := s.consoleAccent()

	// Project & workspace updates (kept strictly separate from Todos/Inbox!)
	var projects []memory.ProjectMeta
	if s.mem != nil && fu.sourceFilterID == "" {
		projects = s.mem.ListProjects(false)
	}
	var a2aSt a2a.StatusSnapshot
	if s.a2aNode != nil {
		a2aSt = s.a2aNode.Status()
	}

	if len(posts) == 0 && len(sources) == 0 && len(projects) == 0 {
		s.renderFeedStarterTemplates(fu)
		return
	}

	if len(posts) == 0 && len(sources) > 0 {
		s.consoleCard("c-feed-await-first", func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(12)).Children(func() {
				ui.Icon(lucide.Clock()).Style(style.FontSize(20), style.TextColor(accent.Primary), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.Gap(3)).Children(func() {
					ui.Text(s.tr("监控源已就绪，等待定时巡检推送", "Monitoring sources active — awaiting scheduled digest")).
						Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("到达设定周期时，后台定时任务会自动抓取并把最新动态沉淀在这里；你也可以点击右上角「立即巡检」马上拉取最新摘要。",
						"Scheduled tasks will populate updates here automatically, or click 'Run Check Now' to fetch immediately.")).
						Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
				})
			})
		})
	}

	for _, post := range posts {
		post := post
		ts := post.CreatedAt.Format("01-02 15:04")
		if feedMode == "brief" {
			ui.Row().Key("c-fpost-" + post.ID).Style(
				style.Padding(11, 14), style.Radius(14), style.Gap(10), style.Align(style.Center),
				style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(post.Title).Children(func() {
				if !post.Read {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(accent.Primary), style.NoShrink(true))
				}
				s.consolePill(post.SourceName, accent.Container, accent.OnContainer)
				ui.Text(post.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				if len(post.Images) > 0 {
					s.consolePill(fmt.Sprintf("%d 图", len(post.Images)), theme.SurfaceContainer, theme.Ink2)
				}
				if post.URL != "" {
					ui.Text("↗").Style(style.FontSize(12), style.TextColor(accent.Primary), style.NoShrink(true))
				}
				ui.Text(ts).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
			}).OnClick(func() {
				if s.data != nil && s.data.Feeds != nil {
					s.data.Feeds.MarkRead(post.ID)
				}
				if post.URL != "" {
					_ = openSafeFeedURL(post.URL)
				}
				s.invalidate()
			})
			continue
		}

		// Rich Post Card
		ui.Column().Key("c-fpost-" + post.ID).Style(
			style.Padding(16, 18), style.Radius(18), style.Gap(9),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				if !post.Read {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(accent.Primary), style.NoShrink(true))
				}
				s.consolePill(post.SourceName, accent.Container, accent.OnContainer)
				ui.Text(ts).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				ui.Spacer()
				s.consoleQuietBtn("c-fpost-ask-"+post.ID, s.tr("转入对话深聊", "Discuss in Chat"), func() {
					if s.data != nil && s.data.Feeds != nil {
						s.data.Feeds.MarkRead(post.ID)
					}
					prompt := fmt.Sprintf("请帮我深入分析这条动态推送：\n标题：%s\n摘要：%s", post.Title, post.Overview)
					if post.URL != "" {
						prompt += "\n链接：" + post.URL
					}
					if len(post.Images) > 0 {
						prompt += "\n附图：" + strings.Join(post.Images, " , ")
					}
					s.switchSession(mainSessionID)
					s.consoleSwitchView(cViewChat)
					s.setStr("console:input", &s.console.inputDraft, prompt)
					s.SetDraftText(mainSessionID, prompt)
					s.invalidate()
				})
				s.consoleGhostBtn("c-fpost-del-"+post.ID, "×", func() {
					if s.data != nil && s.data.Feeds != nil {
						s.data.Feeds.DeletePost(post.ID)
						s.invalidate()
					}
				})
			})

			ui.Text(post.Title).Style(style.FontSize(14.5), style.FontWeight(650), style.TextColor(theme.Ink))
			if post.Overview != "" {
				ui.Text(post.Overview).Style(style.FontSize(13), style.LineHeight(1.6), style.TextColor(theme.Ink2))
			}
			if len(post.Images) > 0 {
				ui.Row().Key("c-fpost-imgs-" + post.ID).Style(
					style.Gap(8), style.Wrap(true), style.Align(style.Center),
				).Children(func() {
					for imgIdx, imgRef := range post.Images {
						imgIdx, imgRef := imgIdx, imgRef
						thumb := s.feedImageThumb(fu, imgRef)
						label := feedImageShortLabel(imgRef, imgIdx)
						if thumb != nil {
							ui.Box().Key(fmt.Sprintf("c-fpost-img-%s-%d", post.ID, imgIdx)).Style(
								style.Width(136), style.Height(88), style.Radius(12),
								style.Background(theme.SurfaceLowest),
								style.BorderWidth(1), style.BorderColor(theme.Line),
								style.Overflow(style.Clip),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(label).Children(func() {
								ui.Image(func() ui.ImageSource { return thumb }).Fit(ui.Cover).Style(
									style.Width(style.Fill), style.Height(style.Fill),
								)
							}).OnClick(func() {
								if s.data != nil && s.data.Feeds != nil {
									s.data.Feeds.MarkRead(post.ID)
								}
								_ = openFeedImageTarget(imgRef)
								s.invalidate()
							})
						} else {
							ui.Row().Key(fmt.Sprintf("c-fpost-imgchip-%s-%d", post.ID, imgIdx)).Style(
								style.Padding(6, 10), style.Radius(10), style.Gap(6), style.Align(style.Center),
								style.Background(theme.SurfaceLowest),
								style.BorderWidth(1), style.BorderColor(theme.Line),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(label).Children(func() {
								ui.Icon(lucide.Image()).Style(style.FontSize(13), style.TextColor(accent.Primary))
								ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
							}).OnClick(func() {
								if s.data != nil && s.data.Feeds != nil {
									s.data.Feeds.MarkRead(post.ID)
								}
								_ = openFeedImageTarget(imgRef)
								s.invalidate()
							})
						}
					}
				})
			}
			if post.URL != "" {
				ui.Row().Key("c-fpost-url-" + post.ID).Style(
					style.Gap(5), style.Align(style.Center), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(post.URL).Children(func() {
					ui.Icon(lucide.ExternalLink()).Style(style.FontSize(12), style.TextColor(accent.Primary))
					ui.Text(post.URL + " ↗").Style(style.FontSize(12), style.FontWeight(500), style.TextColor(accent.Primary), style.SingleLine(true))
				}).OnClick(func() {
					if s.data != nil && s.data.Feeds != nil {
						s.data.Feeds.MarkRead(post.ID)
					}
					if openSafeFeedURL(post.URL) {
						s.consoleToast(s.tr("已在浏览器打开原文链接", "Opened source link in browser"))
					}
					s.invalidate()
				})
			}
		})
	}

	// Workspace Project & LAN Peer Updates (Strictly NO Todos/Inbox!)
	if len(projects) > 0 && fu.sourceFilterID == "" {
		s.consoleCard("c-feed-proj-updates", func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(s.tr("项目与团队空间进展", "Project & Workspace Updates")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
				if a2aSt.Running {
					s.consolePill(fmt.Sprintf(s.tr("在线同伴 %d", "%d Peers Online"), a2aSt.OnlinePeers), theme.OkBg, theme.OkFg)
				}
			})
			s.consoleList("c-feed-proj-list", min(4, len(projects)), func(i int) {
				p := projects[i]
				summary := strings.TrimSpace(p.Description)
				if summary == "" {
					summary = fmt.Sprintf(s.tr("已归档 %d 份项目资料，点击进入项目空间。", "%d project sources indexed."), p.SourceCount)
				}
				s.consoleRow("c-feed-p-"+p.ID, func() {
					s.console.activeProjectID = p.ID
					s.consoleSwitchView(cViewProjectDetail)
				}, func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(p.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(consoleExcerpt(summary, 110)).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					ui.Text(p.UpdatedAt.Format("01-02 15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
				})
			})
		})
	}
}

func (s *Shell) renderFeedStarterTemplates(fu *feedUIState) {
	if fu == nil || !fu.packsOpen {
		s.renderStarterPacksCard(fu)
	}
	templates := []struct {
		id     string
		name   string
		target string
		preset string
		desc   string
	}{
		{
			id:     "ai-tech",
			name:   s.tr("AI 与 Agent 前沿技术动态", "AI & Agent Engineering Digest"),
			target: "news.ycombinator.com / github.com/trending · 关键词：AI Agent、MCP、LLM、Go",
			preset: "workday_morning",
			desc:   s.tr("每个工作日 08:30 自动巡检开源趋势与重要技术发布，整理成摘要与原文链接。", "Workdays 08:30 digest of top agent & open-source engineering releases."),
		},
		{
			id:     "github-rel",
			name:   s.tr("核心依赖与开源仓库版本巡检", "Core Dependencies & Release Monitor"),
			target: "github.com/golang/go / github.com/modelcontextprotocol · 关键词：release、security、breaking change",
			preset: "daily_morning",
			desc:   s.tr("每日 09:00 定时检查关键上游仓库新版本与安全公告。", "Daily 09:00 check for upstream releases and security advisories."),
		},
		{
			id:     "compliance",
			name:   s.tr("行业政策与数据合规公告巡检", "Industry Policy & Compliance Watch"),
			target: "cac.gov.cn / hkex.com.hk · 关键词：数据合规、AI 监管、跨境披露",
			preset: "workday_morning",
			desc:   s.tr("每个工作日 08:30 巡检监管与行业公开动态，无新变化零打扰。", "Workdays 08:30 regulatory & industry bulletin check; silent when unchanged."),
		},
	}

	s.consoleCard("c-feed-empty-templates", func() {
		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Text(s.tr("开始配置你的第一个定时动态监控源", "Set Up Your First Scheduled Feed Source")).
				Style(style.FontSize(14.5), style.FontWeight(650), style.TextColor(theme.Ink))
			ui.Text(s.tr("「动态」依托底层周期定时任务独立运行，自动为你盯住关注的网站、开源仓库或行业公告，绝不与「待办」混杂。可一键启用下方模板，或点击右上角自定义添加：",
				"Feed runs independently on recurring scheduled tasks to watch sites, repos, and bulletins without cluttering Todos.")).
				Style(style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink3))
		})

		s.consoleList("c-feed-tpl-list", len(templates), func(i int) {
			tpl := templates[i]
			s.consoleRow("c-feed-tpl-"+tpl.id, nil, func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(tpl.name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(tpl.desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
					ui.Text(tpl.target).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				s.consoleTintedBtn("c-feed-tpl-add-"+tpl.id, s.tr("一键启用", "Enable"), func() {
					if s.data == nil || s.data.Feeds == nil {
						return
					}
					src, err := s.data.Feeds.AddSource(apps.NewFeedSource{
						Name:           tpl.name,
						Target:         tpl.target,
						SchedulePreset: tpl.preset,
					})
					if err != nil {
						s.consoleToast(err.Error())
						return
					}
					fu.tab = "posts"
					s.consoleToast(s.tr("已启用监控源并写入周期任务：", "Enabled feed source & scheduled task: ") + src.Name)
					s.invalidate()
				})
			})
		})
	})
}
