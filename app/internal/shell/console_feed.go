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
	"slices"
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
	onlyFilter     string // "all" | "unread" | "starred"
	sourceFilterID string // "" = all topics
	searchQuery    string
	readerPostID   string // non-empty when reading full article

	addOpen         bool
	editingSourceID string // non-empty when editing an existing FeedSource
	packsOpen       bool

	// Visual topic & schedule form state (LanOffice style — zero raw cron or timezone clutter)
	formIcon          string
	newName           string
	newTarget         string
	newPreset         string // legacy preset fallback
	formFrequency     string // "daily" | "weekdays" | "weekly" | "monthly" | "interval"
	formTimeOfDay     string // "HH:MM"
	formWeekdays      []int  // 0=Sun..6=Sat
	formMonthDay      int    // 1..28
	formIntervalHours int    // 2 | 4 | 6 | 12

	armedDeleteKey string // "src:<id>" | "post:<id>"

	thumbMu  sync.Mutex
	thumbs   map[string]ui.ImageSource
	fetching map[string]bool
}

var (
	feedUIMu     sync.Mutex
	feedUIStates = map[*Shell]*feedUIState{}
)

var feedIconChoices = []string{"📡", "⚖️", "📈", "🌐", "🔬", "🏛️", "🛡️", "🤖"}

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
		tab:               "posts",
		onlyFilter:        "all",
		formIcon:          "📡",
		newPreset:         "workday_morning",
		formFrequency:     "weekdays",
		formTimeOfDay:     "08:30",
		formWeekdays:      []int{1, 2, 3, 4, 5},
		formMonthDay:      1,
		formIntervalHours: 6,
		thumbs:            map[string]ui.ImageSource{},
		fetching:          map[string]bool{},
	}
	feedUIStates[s] = st
	return st
}

func feedTopicGlyphSVG(icon string) *ui.SVG {
	clean := strings.ReplaceAll(strings.TrimSpace(icon), "\uFE0F", "")
	switch clean {
	case "⚖":
		return lucide.ShieldCheck()
	case "📈":
		return lucide.ChartBar()
	case "🌐":
		return lucide.Globe()
	case "🔬":
		return lucide.Sparkles()
	case "🏛":
		return lucide.Briefcase()
	case "🛡":
		return lucide.Shield()
	case "🤖":
		return lucide.Cpu()
	default:
		return lucide.Rss()
	}
}

func feedTopicSeed(key string) theme.SeedPalette {
	seeds := []string{
		theme.SeedIris,
		theme.SeedTeal,
		theme.SeedOchre,
		theme.SeedRose,
		theme.SeedMoss,
		theme.SeedTerracotta,
	}
	var h uint32
	for i := 0; i < len(key); i++ {
		h = h*31 + uint32(key[i])
	}
	return theme.Seed(seeds[int(h)%len(seeds)])
}

func (s *Shell) feedRelativeTime(now, t time.Time) string {
	if t.IsZero() {
		return ""
	}
	diff := now.Sub(t)
	if diff < 0 {
		return t.Format("01-02 15:04")
	}
	mins := int(diff.Minutes())
	if mins < 1 {
		return s.tr("刚刚", "just now")
	}
	if mins < 60 {
		return fmt.Sprintf(s.tr("%d 分钟前", "%dm ago"), mins)
	}
	hrs := int(diff.Hours())
	if hrs < 24 {
		return fmt.Sprintf(s.tr("%d 小时前", "%dh ago"), hrs)
	}
	days := hrs / 24
	if days < 7 {
		return fmt.Sprintf(s.tr("%d 天前", "%dd ago"), days)
	}
	if t.Year() != now.Year() {
		return t.Format("2006-01-02")
	}
	return t.Format("01-02 15:04")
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

func feedURLDomain(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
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

func (s *Shell) openNewFeedSourceForm(fu *feedUIState) {
	fu.editingSourceID = ""
	fu.formIcon = "📡"
	fu.formFrequency = "weekdays"
	fu.formTimeOfDay = "08:30"
	fu.formWeekdays = []int{1, 2, 3, 4, 5}
	fu.formMonthDay = 1
	fu.formIntervalHours = 6
	s.setStr("feed:new:name", &fu.newName, "")
	s.setStr("feed:new:target", &fu.newTarget, "")
	fu.addOpen = true
	s.invalidate()
}

func (s *Shell) openEditFeedSourceForm(fu *feedUIState, src apps.FeedSource) {
	fu.editingSourceID = src.ID
	fu.formIcon = src.Icon
	if fu.formIcon == "" {
		fu.formIcon = "📡"
	}
	freq, tod, dows, dom, intv := apps.ParseFeedVisualSchedule(src)
	fu.formFrequency = freq
	fu.formTimeOfDay = tod
	fu.formWeekdays = dows
	fu.formMonthDay = dom
	fu.formIntervalHours = intv
	s.setStr("feed:new:name", &fu.newName, src.Name)
	s.setStr("feed:new:target", &fu.newTarget, src.Target)
	fu.addOpen = true
	s.invalidate()
}

func (s *Shell) filteredFeedPosts(fu *feedUIState, allPosts []apps.FeedPost) []apps.FeedPost {
	q := strings.ToLower(strings.TrimSpace(s.strSig("feed:search", &fu.searchQuery).Peek()))
	only := fu.onlyFilter
	if only == "" {
		only = "all"
	}
	out := make([]apps.FeedPost, 0, len(allPosts))
	for _, p := range allPosts {
		if fu.sourceFilterID != "" && p.SourceID != fu.sourceFilterID {
			continue
		}
		if only == "unread" && p.Read && p.ID != fu.readerPostID {
			continue
		}
		if only == "starred" && !p.Starred {
			continue
		}
		if q != "" {
			hay := strings.ToLower(p.Title + " " + p.Overview + " " + p.Body + " " + p.SourceName + " " + strings.Join(p.Takeaways, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

func (s *Shell) discussFeedPostInChat(post apps.FeedPost) {
	if s.data != nil && s.data.Feeds != nil {
		s.data.Feeds.MarkRead(post.ID)
	}
	prompt := fmt.Sprintf("请帮我深入分析这条动态简报：\n标题：%s\n摘要：%s", post.Title, post.Overview)
	if len(post.Takeaways) > 0 {
		prompt += "\n核心要点：\n- " + strings.Join(post.Takeaways, "\n- ")
	}
	if post.URL != "" {
		prompt += "\n主要来源：" + post.URL
	}
	if len(post.Images) > 0 {
		prompt += "\n附图：" + strings.Join(post.Images, " , ")
	}
	s.switchSession(mainSessionID)
	s.consoleSwitchView(cViewChat)
	s.setStr("console:input", &s.console.inputDraft, prompt)
	s.SetDraftText(mainSessionID, prompt)
	s.invalidate()
}

// consoleFeedView renders the standalone 「动态」 full-stage view in Board mode,
// upgraded with LanOffice's editorial digest stream, topic chips, visual schedule
// picker (zero raw cron or timezone fields), starring, and full-article reader.
func (s *Shell) consoleFeedView() {
	fu := feedUI(s)
	accent := s.consoleAccent()
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}

	var sources []apps.FeedSource
	var allPosts []apps.FeedPost
	if s.data != nil && s.data.Feeds != nil {
		sources = s.data.Feeds.ListSources()
		allPosts = s.data.Feeds.ListPosts("", false)
	}
	sourceByID := make(map[string]apps.FeedSource, len(sources))
	enabledSources := 0
	for _, src := range sources {
		sourceByID[src.ID] = src
		if src.Enabled {
			enabledSources++
		}
	}
	if fu.sourceFilterID != "" {
		if _, ok := sourceByID[fu.sourceFilterID]; !ok {
			fu.sourceFilterID = ""
		}
	}

	// If a post is open in the full-article reader, verify it still exists.
	if fu.readerPostID != "" {
		var openPost *apps.FeedPost
		for i := range allPosts {
			if allPosts[i].ID == fu.readerPostID {
				openPost = &allPosts[i]
				break
			}
		}
		if openPost == nil {
			fu.readerPostID = ""
		} else {
			filtered := s.filteredFeedPosts(fu, allPosts)
			s.renderFeedArticleReaderView(fu, *openPost, filtered, sourceByID, now)
			return
		}
	}

	feedMode := s.console.feedMode
	if feedMode == "" {
		feedMode = "rich"
	}
	if fu.tab == "" {
		fu.tab = "posts"
	}
	if fu.onlyFilter == "" {
		fu.onlyFilter = "all"
	}

	scopedPosts := allPosts
	if fu.sourceFilterID != "" {
		scopedPosts = scopedPosts[:0:0]
		for _, p := range allPosts {
			if p.SourceID == fu.sourceFilterID {
				scopedPosts = append(scopedPosts, p)
			}
		}
	}
	scopedUnread, scopedStarred := 0, 0
	for _, p := range scopedPosts {
		if !p.Read {
			scopedUnread++
		}
		if p.Starred {
			scopedStarred++
		}
	}
	visiblePosts := s.filteredFeedPosts(fu, allPosts)

	s.consoleModalRoot("c-feed", ui.Column().Key("c-feed-host").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0), modalHostStyle(),
	), func() {
		ui.ScrollView().Key("c-feed-page-scroll").TrackScroll(s.consoleScrollState("feed-page")).Style(
			style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest),
		).Children(func() {
			ui.Column().Key("c-feed-page").Style(
				style.MaxWidth(880), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
				style.Padding(22, 28, 52, 28), style.Gap(16),
			).Children(func() {
				// 1. Editorial Header Bar
				ui.Row().Style(style.Align(style.Center), style.Gap(12), style.Wrap(true)).Children(func() {
					ui.Box().Style(
						style.Width(38), style.Height(38), style.Radius(12),
						style.Background(accent.Container), style.NoShrink(true),
					).Children(func() {
						ui.Icon(lucide.Rss()).Style(style.FontSize(18), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(210), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text(s.tr("动态", "Feed")).Style(style.Font(theme.Display), style.FontSize(20), style.FontWeight(650), style.LetterSpacing(-0.3), style.TextColor(theme.Ink))
							s.consolePill(
								fmt.Sprintf(s.tr("已启用 %d/%d 个定时监控源", "%d/%d scheduled topics"), enabledSources, len(sources)),
								theme.SurfaceContainer, theme.Ink2,
							)
						})
						ui.Text(s.tr("依托周期定时任务持续巡检你关注的话题、网站与项目信息源，按「摘要 + 证据链文章」独立沉淀推送。",
							"Backed by recurring scheduled tasks: monitors your followed topics and curates evidence-backed articles.")).
							Style(style.FontSize(12), style.TextColor(theme.Ink3))
					})

					// Search capsule
					ui.Row().Key("c-feed-search-box").Style(
						style.Width(196), style.Height(32), style.Padding(0, 10), style.Radius(999),
						style.Align(style.Center), style.Gap(6),
						style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Icon(lucide.Search()).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
						s.bindInput("feed:search", &fu.searchQuery, func(string) { s.invalidate() }).
							Placeholder(s.tr("搜索动态…", "Search feed…")).
							Key("c-feed-search-inp").
							Style(style.Grow(1), style.MinWidth(0), style.FontSize(12), style.Background(style.Transparent), style.BorderWidth(0))
						if strings.TrimSpace(fu.searchQuery) != "" {
							ui.Box().Key("c-feed-search-clear").Style(
								style.Width(18), style.Height(18), style.Radius(9), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(s.tr("清除搜索", "Clear search")).Children(func() {
								ui.Icon(lucide.X()).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
							}).OnClick(func() {
								s.setStr("feed:search", &fu.searchQuery, "")
								s.invalidate()
							})
						}
					})

					// 图文 / 简要 density pill
					ui.Row().Key("c-feed-mode").Style(
						style.Padding(3), style.Radius(999), style.Gap(2), style.Background(theme.SurfaceContainer), style.NoShrink(true),
					).Children(func() {
						modePill := func(id, lbl string) {
							act := feedMode == id
							bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
							if act {
								bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
							}
							ui.Box().Key("c-feed-m-"+id).Style(
								style.Padding(4, 11), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(lbl).Children(func() {
								ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg))
							}).OnClick(func() {
								s.console.feedMode = id
								s.invalidate()
							})
						}
						modePill("rich", s.tr("图文", "Rich"))
						modePill("brief", s.tr("简要", "Brief"))
					})

					if enabledSources > 0 {
						s.consoleQuietBtn("c-feed-run-all", s.tr("立即巡检", "Update All"), func() {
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

					s.consolePrimaryBtn("c-feed-add-btn", s.tr("+ 添加监控源", "+ Follow Topic"), func() {
						s.openNewFeedSourceForm(fu)
					})
				})

				if fu.packsOpen {
					s.renderStarterPacksCard(fu)
				}

				// 2. Unified Visual Add / Edit Topic dialog (LanOffice visual schedule
				// picker): over the feed, the posts do not move.
				if fu.addOpen {
					s.renderAddFeedSourceCard(fu)
				}

				// 3. LanOffice Chip Strip: 全部 | 未读 | 收藏 | 监控源管理  |  Topic Chips  +  Actions
				ui.Row().Key("c-feed-chip-strip").Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
					filterChip := func(key, lbl string, count int, active bool, onClick func()) {
						bg, fg, borderC, fw := style.Transparent, theme.Ink2, theme.Line, style.Weight(500)
						if active {
							bg, fg, borderC, fw = theme.Ink, theme.SurfaceLowest, theme.Ink, style.Weight(650)
						}
						ui.Row().Key(key).Style(
							style.Height(30), style.Padding(0, 12), style.Radius(999), style.Gap(5), style.Align(style.Center),
							style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
							style.Hover(style.Background(func() style.Color {
								if active {
									return theme.Ink
								}
								return theme.SurfaceLow
							}())),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
							if count > 0 {
								cntCol := theme.Ink3
								if active {
									cntCol = theme.SurfaceLowest.Alpha(0.78)
								}
								ui.Text(fmt.Sprint(count)).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(cntCol))
							}
						}).OnClick(onClick)
					}

					filterChip("c-feed-flt-all", s.tr("全部", "All"), len(scopedPosts), fu.tab == "posts" && fu.onlyFilter == "all", func() {
						fu.tab = "posts"
						fu.onlyFilter = "all"
						s.invalidate()
					})
					filterChip("c-feed-flt-unread", s.tr("未读", "Unread"), scopedUnread, fu.tab == "posts" && fu.onlyFilter == "unread", func() {
						fu.tab = "posts"
						fu.onlyFilter = "unread"
						s.invalidate()
					})
					filterChip("c-feed-flt-starred", s.tr("收藏", "Starred"), scopedStarred, fu.tab == "posts" && fu.onlyFilter == "starred", func() {
						fu.tab = "posts"
						fu.onlyFilter = "starred"
						s.invalidate()
					})
					filterChip("c-feed-flt-sources", s.tr("监控源管理", "Topics"), len(sources), fu.tab == "sources", func() {
						fu.tab = "sources"
						s.invalidate()
					})

					if len(sources) > 0 {
						ui.Box().Style(style.Width(1), style.Height(16), style.Background(theme.Line), style.Margin(0, 3))
						for _, src := range sources {
							src := src
							act := fu.tab == "posts" && fu.sourceFilterID == src.ID
							sp := feedTopicSeed(src.ID)
							bg, fg, borderC := theme.SurfaceLow, theme.Ink2, theme.Line
							if act {
								bg, fg, borderC = sp.Container, sp.OnContainer, sp.Primary.Alpha(0.45)
							}
							srcUnread := 0
							for _, p := range allPosts {
								if p.SourceID == src.ID && !p.Read {
									srcUnread++
								}
							}
							ui.Row().Key("c-feed-topic-"+src.ID).Style(
								style.Height(30), style.Padding(0, 11), style.Radius(999), style.Gap(6), style.Align(style.Center),
								style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(src.Name).Children(func() {
								ui.Icon(feedTopicGlyphSVG(src.Icon)).Style(style.FontSize(12.5), style.TextColor(sp.Primary))
								ui.Text(oneLine(src.Name, 18)).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
								if srcUnread > 0 {
									ui.Box().Style(
										style.Padding(1, 6), style.Radius(999), style.Background(sp.Primary),
									).Children(func() {
										ui.Text(fmt.Sprint(srcUnread)).Style(style.FontSize(10), style.FontWeight(700), style.TextColor(sp.OnPrimary))
									})
								}
							}).OnClick(func() {
								fu.tab = "posts"
								if fu.sourceFilterID == src.ID {
									fu.sourceFilterID = ""
								} else {
									fu.sourceFilterID = src.ID
								}
								s.invalidate()
							})
						}
					}

					ui.Spacer()

					if scopedUnread > 0 && fu.tab == "posts" {
						s.consoleQuietBtn("c-feed-mark-read", s.tr("全部标为已读", "Mark All Read"), func() {
							if s.data != nil && s.data.Feeds != nil {
								s.data.Feeds.MarkAllRead()
								s.invalidate()
							}
						})
					}
					s.consoleQuietBtn("c-feed-goto-sched", s.tr("查看周期定时任务 →", "Scheduled Tasks →"), func() {
						s.consoleSwitchView(cViewAutomations)
					})
				})

				// 4. Active Topic Status Strip (LanOffice `mon-line` when a topic chip is selected)
				if fu.tab == "posts" && fu.sourceFilterID != "" {
					if activeSrc, ok := sourceByID[fu.sourceFilterID]; ok {
						s.renderActiveFeedTopicBar(fu, activeSrc)
					}
				}

				if fu.tab == "sources" {
					s.renderFeedSourcesSection(fu, sources, allPosts)
					return
				}

				// 5. LanOffice Editorial Feed Stream
				s.renderFeedPostsSection(fu, visiblePosts, allPosts, sources, sourceByID, feedMode, now)
			})
		})
	})
}

func (s *Shell) renderActiveFeedTopicBar(fu *feedUIState, src apps.FeedSource) {
	sp := feedTopicSeed(src.ID)
	dotCol := theme.OkFg
	stLabel := s.tr("运行中", "Active")
	if !src.Enabled {
		dotCol = theme.WaitFg
		stLabel = s.tr("已暂停", "Paused")
	}
	armed := fu.armedDeleteKey == "src:"+src.ID

	ui.Row().Key("c-feed-mon-line-"+src.ID).Style(
		style.Width(style.Fill), style.Padding(10, 14), style.Radius(13),
		style.Align(style.Center), style.Gap(10), style.Wrap(true),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Box().Style(
			style.Width(28), style.Height(28), style.Radius(8), style.Background(sp.Container), style.NoShrink(true),
		).Children(func() {
			ui.Icon(feedTopicGlyphSVG(src.Icon)).Style(style.FontSize(14), style.TextColor(sp.Primary), style.Margin(style.AutoMargin))
		})
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(dotCol))
			ui.Text(stLabel).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
		})
		ui.Row().Style(style.Align(style.Center), style.Gap(5)).Children(func() {
			ui.Icon(lucide.Clock()).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			ui.Text(src.ScheduleLabel).Style(style.FontSize(12), style.TextColor(theme.Ink2))
		})
		if len(src.URLs) > 0 {
			ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
				ui.Icon(lucide.Globe()).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				ui.Text(fmt.Sprintf(s.tr("%d 个网址", "%d URLs"), len(src.URLs))).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			})
		}
		if src.LastRunAt != nil {
			ui.Text(s.tr("最近更新：", "Last run: ")+src.LastRunAt.Format("01-02 15:04")).
				Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		}

		ui.Spacer()

		if src.ScheduleID != "" && s.data != nil && s.data.Schedules != nil {
			s.consoleTintedBtn("c-feed-bar-run-"+src.ID, s.tr("立即更新", "Update Now"), func() {
				if fired, err := s.data.Schedules.TriggerNow(src.ScheduleID); err == nil {
					s.scheduleFired(fired)
					s.consoleToast(s.tr("已触发动态搜集：", "Triggered feed update: ") + src.Name)
				}
			})
		}
		s.consoleQuietBtn("c-feed-bar-edit-"+src.ID, s.tr("编辑", "Edit"), func() {
			s.openEditFeedSourceForm(fu, src)
		})
		pauseLbl := s.tr("暂停", "Pause")
		if !src.Enabled {
			pauseLbl = s.tr("恢复", "Resume")
		}
		s.consoleQuietBtn("c-feed-bar-pause-"+src.ID, pauseLbl, func() {
			if s.data != nil && s.data.Feeds != nil {
				_, _ = s.data.Feeds.SetSourceEnabled(src.ID, !src.Enabled)
				s.invalidate()
			}
		})
		delLbl := s.tr("删除", "Delete")
		if armed {
			delLbl = s.tr("确认删除", "Confirm Delete")
		}
		s.consoleGhostBtn("c-feed-bar-del-"+src.ID, delLbl, func() {
			if !armed {
				fu.armedDeleteKey = "src:" + src.ID
				s.invalidate()
				return
			}
			fu.armedDeleteKey = ""
			if s.data != nil && s.data.Feeds != nil {
				_ = s.data.Feeds.DeleteSource(src.ID)
				fu.sourceFilterID = ""
				s.consoleToast(s.tr("已删除监控源及关联定时任务：", "Deleted topic & schedule: ") + src.Name)
				s.invalidate()
			}
		})
	})
}

func adjustFeedTimeHHMM(tod string, deltaH, deltaM int) string {
	h, m := 8, 30
	parts := strings.Split(strings.TrimSpace(tod), ":")
	if len(parts) == 2 {
		_, _ = fmt.Sscanf(parts[0], "%d", &h)
		_, _ = fmt.Sscanf(parts[1], "%d", &m)
	}
	total := (h*60 + m + deltaH*60 + deltaM) % (24 * 60)
	if total < 0 {
		total += 24 * 60
	}
	return fmt.Sprintf("%02d:%02d", total/60, total%60)
}

func (s *Shell) renderAddFeedSourceCard(fu *feedUIState) {
	accent := s.consoleAccent()
	isEditing := fu.editingSourceID != ""

	if fu.formIcon == "" {
		fu.formIcon = "📡"
	}
	if fu.formFrequency == "" {
		fu.formFrequency = "weekdays"
	}
	if fu.formTimeOfDay == "" {
		fu.formTimeOfDay = "08:30"
	}
	if len(fu.formWeekdays) == 0 {
		fu.formWeekdays = []int{1, 2, 3, 4, 5}
	}
	if fu.formMonthDay < 1 || fu.formMonthDay > 28 {
		fu.formMonthDay = 1
	}
	if fu.formIntervalHours <= 0 {
		fu.formIntervalHours = 6
	}

	submit := func() {
		if s.data == nil || s.data.Feeds == nil {
			return
		}
		name := strings.TrimSpace(s.strSig("feed:new:name", &fu.newName).Peek())
		target := strings.TrimSpace(s.strSig("feed:new:target", &fu.newTarget).Peek())
		if name == "" && target == "" {
			s.consoleToast(s.tr("请填写关注主题或关注内容与要求", "Please enter a topic name or what to follow"))
			return
		}
		in := apps.NewFeedSource{
			Name:          name,
			Icon:          fu.formIcon,
			Target:        target,
			Frequency:     fu.formFrequency,
			TimeOfDay:     fu.formTimeOfDay,
			Weekdays:      slices.Clone(fu.formWeekdays),
			MonthDay:      fu.formMonthDay,
			IntervalHours: fu.formIntervalHours,
		}
		if isEditing {
			src, err := s.data.Feeds.UpdateSource(fu.editingSourceID, in)
			if err != nil {
				s.consoleToast(err.Error())
				return
			}
			fu.addOpen = false
			fu.editingSourceID = ""
			s.consoleToast(s.tr("已更新关注主题与周期计划：", "Updated topic & schedule: ") + src.Name)
			s.invalidate()
			return
		}
		src, err := s.data.Feeds.AddSource(in)
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		s.setStr("feed:new:name", &fu.newName, "")
		s.setStr("feed:new:target", &fu.newTarget, "")
		fu.addOpen = false
		fu.editingSourceID = ""
		s.consoleToast(s.tr("已添加关注主题并创建周期定时任务：", "Added topic & scheduled task: ") + src.Name)
		s.invalidate()
	}

	_, _, _, _, previewSummary := apps.CompileFeedVisualSchedule(
		fu.formFrequency, fu.formTimeOfDay, fu.formWeekdays, fu.formMonthDay, fu.formIntervalHours, s.isZH(),
	)
	detectedURLs := apps.ExtractFeedTargetURLs(s.strSig("feed:new:target", &fu.newTarget).Peek())

	titleText := s.tr("添加关注动态", "Follow New Topic")
	if isEditing {
		titleText = s.tr("编辑关注动态", "Edit Followed Topic")
	}
	closeForm := func() {
		fu.addOpen = false
		fu.editingSourceID = ""
		s.invalidate()
	}
	s.consoleModalDialog("c-feed-add-card", titleText, "", 540, closeForm, func() {
		if len(detectedURLs) > 0 {
			ui.Row().Children(func() {
				s.consolePill(
					fmt.Sprintf(s.tr("已识别 %d 个参考网址", "%d reference URL(s)"), len(detectedURLs)),
					accent.Container, accent.OnContainer,
				)
			})
		}

		// 1. Topic Icon Picker
		ui.Column().Style(style.Gap(6)).Children(func() {
			ui.Text(s.tr("图标", "Icon")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for idx, icn := range feedIconChoices {
					icn := icn
					act := strings.ReplaceAll(fu.formIcon, "\uFE0F", "") == strings.ReplaceAll(icn, "\uFE0F", "")
					bg, fg, borderC := theme.SurfaceLow, theme.Ink2, theme.Line
					if act {
						bg, fg, borderC = accent.Container, accent.Primary, accent.Primary
					}
					ui.Box().Key(fmt.Sprintf("c-feed-ic-%d", idx)).Style(
						style.Width(34), style.Height(34), style.Radius(9),
						style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(icn).Children(func() {
						ui.Icon(feedTopicGlyphSVG(icn)).Style(style.FontSize(15), style.TextColor(fg), style.Margin(style.AutoMargin))
					}).OnClick(func() {
						fu.formIcon = icn
						s.invalidate()
					})
				}
			})
		})

		// 2. Topic Name
		ui.Column().Style(style.Gap(5)).Children(func() {
			ui.Text(s.tr("关注主题", "Topic Name")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
			s.bindInput("feed:new:name", &fu.newName, nil).
				Placeholder(s.tr("例如：跨境并购与出口管制动态 / AI Agent 开源进展", "e.g. AI Agent & Open-Source Releases")).
				OnSubmit(submit).Key("c-feed-in-name").Style(style.Width(style.Fill), s.consoleInputStyle())
		})

		// 3. Unified "What to Follow" Prompt & Reference URLs (no redundant separate URL field!)
		ui.Column().Style(style.Gap(5)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(s.tr("关注内容与要求", "What to Follow")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
				ui.Text(s.tr("· 可直接写话题、具体问题或贴入参考网址", "· Topics, questions, or reference URLs")).
					Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
			s.bindArea("feed:new:target", &fu.newTarget, func(string) { s.invalidate() }).
				Lines(3, 5).
				Placeholder(s.tr("写下希望持续跟进的话题、判断维度，或直接贴入参考网址（如 https://news.ycombinator.com 、https://github.com/trending ）…",
					"Describe topics, questions, or paste reference URLs (https://...) to follow and summarize…")).
				Key("c-feed-in-target").
				Style(style.Width(style.Fill), s.consoleInputStyle(), style.Padding(8, 11))
		})

		// 4. Visual Schedule Picker Card (zero raw cron or timezone clutter)
		ui.Column().Style(style.Gap(6)).Children(func() {
			ui.Text(s.tr("更新周期", "Update Schedule")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
			ui.Column().Key("c-feed-sched-card").Style(
				style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(11),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				// 5-way frequency segmented control
				freqs := []struct{ id, lbl string }{
					{"daily", s.tr("每天", "Daily")},
					{"weekdays", s.tr("工作日", "Weekdays")},
					{"weekly", s.tr("每周", "Weekly")},
					{"monthly", s.tr("每月", "Monthly")},
					{"interval", s.tr("按小时", "Hourly")},
				}
				ui.Row().Style(
					style.Padding(3), style.Radius(10), style.Gap(4),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					for _, f := range freqs {
						f := f
						act := fu.formFrequency == f.id
						bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(550)
						if act {
							bg, fg, fw = accent.Container, accent.OnContainer, style.Weight(650)
						}
						ui.Box().Key("c-feed-freq-"+f.id).Style(
							style.Grow(1), style.Height(28), style.Radius(7),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(f.lbl).Children(func() {
							ui.Text(f.lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.Margin(style.AutoMargin))
						}).OnClick(func() {
							fu.formFrequency = f.id
							s.invalidate()
						})
					}
				})

				// Conditional Weekly weekday selector (Mon..Sun)
				if fu.formFrequency == "weekly" {
					dowOrder := []struct {
						d   int
						lbl string
					}{
						{1, s.tr("周一", "Mon")},
						{2, s.tr("周二", "Tue")},
						{3, s.tr("周三", "Wed")},
						{4, s.tr("周四", "Thu")},
						{5, s.tr("周五", "Fri")},
						{6, s.tr("周六", "Sat")},
						{0, s.tr("周日", "Sun")},
					}
					ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
						for _, dw := range dowOrder {
							dw := dw
							on := slices.Contains(fu.formWeekdays, dw.d)
							bg, fg, borderC := theme.SurfaceLowest, theme.Ink2, theme.Line
							if on {
								bg, fg, borderC = accent.Primary, accent.OnPrimary, accent.Primary
							}
							ui.Box().Key(fmt.Sprintf("c-feed-dow-%d", dw.d)).Style(
								style.Grow(1), style.Height(30), style.Radius(8),
								style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(dw.lbl).Children(func() {
								ui.Text(dw.lbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg), style.Margin(style.AutoMargin))
							}).OnClick(func() {
								if on {
									if len(fu.formWeekdays) > 1 {
										var kept []int
										for _, x := range fu.formWeekdays {
											if x != dw.d {
												kept = append(kept, x)
											}
										}
										fu.formWeekdays = apps.NormalizeFeedWeekdays(kept)
									}
								} else {
									fu.formWeekdays = apps.NormalizeFeedWeekdays(append(fu.formWeekdays, dw.d))
								}
								s.invalidate()
							})
						}
					})
				}

				// Conditional Monthly day-of-month selector
				if fu.formFrequency == "monthly" {
					ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
						ui.Text(s.tr("每月日期", "Day of Month")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
						ui.Row().Style(
							style.Height(30), style.Padding(0, 6), style.Radius(8), style.Align(style.Center), style.Gap(6),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							s.consoleGhostBtn("c-feed-dom-prev", "‹", func() {
								fu.formMonthDay--
								if fu.formMonthDay < 1 {
									fu.formMonthDay = 28
								}
								s.invalidate()
							})
							ui.Text(fmt.Sprintf(s.tr("每月 %d 日", "Day %d"), fu.formMonthDay)).
								Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink))
							s.consoleGhostBtn("c-feed-dom-next", "›", func() {
								fu.formMonthDay++
								if fu.formMonthDay > 28 {
									fu.formMonthDay = 1
								}
								s.invalidate()
							})
						})
						for _, d := range []int{1, 10, 15, 25} {
							d := d
							act := fu.formMonthDay == d
							bg, fg := theme.SurfaceLowest, theme.Ink2
							if act {
								bg, fg = accent.Container, accent.OnContainer
							}
							lbl := fmt.Sprintf(s.tr("%d 日", "Day %d"), d)
							ui.Row().Key(fmt.Sprintf("c-feed-dom-q-%d", d)).Style(
								style.Height(26), style.Padding(0, 10), style.Radius(mgBtnRadius), style.Align(style.Center),
								style.Background(bg), style.BorderWidth(1), style.BorderColor(theme.Line),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(lbl).Children(func() {
								ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(fg))
							}).OnClick(func() {
								fu.formMonthDay = d
								s.invalidate()
							})
						}
					})
				}

				// Conditional Hourly interval pills
				if fu.formFrequency == "interval" {
					ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
						ui.Text(s.tr("间隔周期", "Repeat Every")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
						for _, h := range []int{2, 4, 6, 12} {
							h := h
							act := fu.formIntervalHours == h
							bg, fg := theme.SurfaceLowest, theme.Ink2
							if act {
								bg, fg = accent.Primary, accent.OnPrimary
							}
							lbl := fmt.Sprintf(s.tr("每 %d 小时", "Every %dh"), h)
							ui.Row().Key(fmt.Sprintf("c-feed-intv-%d", h)).Style(
								style.Height(28), style.Padding(0, 12), style.Radius(mgBtnRadius), style.Align(style.Center),
								style.Background(bg), style.BorderWidth(1), style.BorderColor(theme.Line),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(lbl).Children(func() {
								ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
							}).OnClick(func() {
								fu.formIntervalHours = h
								s.invalidate()
							})
						}
					})
				} else {
					// Time-of-day combo stepper + morning/noon/evening quick presets
					ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
						ui.Text(s.tr("更新时间", "Update Time")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
						ui.Row().Style(
							style.Height(32), style.Padding(0, 8), style.Radius(9), style.Align(style.Center), style.Gap(4),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							s.consoleGhostBtn("c-feed-tm-hm", "-1h", func() {
								fu.formTimeOfDay = adjustFeedTimeHHMM(fu.formTimeOfDay, -1, 0)
								s.invalidate()
							})
							ui.Text(fu.formTimeOfDay).Style(style.Font(mono), style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink), style.Padding(0, 4))
							s.consoleGhostBtn("c-feed-tm-hp", "+1h", func() {
								fu.formTimeOfDay = adjustFeedTimeHHMM(fu.formTimeOfDay, 1, 0)
								s.invalidate()
							})
							s.consoleGhostBtn("c-feed-tm-mp", "+15m", func() {
								fu.formTimeOfDay = adjustFeedTimeHHMM(fu.formTimeOfDay, 0, 15)
								s.invalidate()
							})
						})

						ui.Spacer()

						for _, tp := range []struct{ tod, lbl string }{
							{"08:30", s.tr("早间 08:30", "Morning 08:30")},
							{"09:00", s.tr("上午 09:00", "Morning 09:00")},
							{"12:30", s.tr("午间 12:30", "Noon 12:30")},
							{"18:00", s.tr("傍晚 18:00", "Evening 18:00")},
						} {
							tp := tp
							act := fu.formTimeOfDay == tp.tod
							bg, fg, borderC := theme.SurfaceLowest, theme.Ink2, theme.Line
							if act {
								bg, fg, borderC = accent.Container, accent.OnContainer, accent.Primary
							}
							ui.Row().Key("c-feed-tod-"+tp.tod).Style(
								style.Height(26), style.Padding(0, 10), style.Radius(mgBtnRadius), style.Align(style.Center),
								style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(tp.lbl).Children(func() {
								ui.Text(tp.lbl).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(fg))
							}).OnClick(func() {
								fu.formTimeOfDay = tp.tod
								s.invalidate()
							})
						}
					})
				}

				// Natural-language live schedule preview
				ui.Row().Key("c-feed-sched-preview").Style(
					style.Width(style.Fill), style.Padding(8, 11), style.Radius(9),
					style.Align(style.Center), style.Gap(7),
					style.Background(accent.Container.Alpha(0.65)),
				).Children(func() {
					ui.Icon(lucide.Clock()).Style(style.FontSize(13), style.TextColor(accent.OnContainer), style.NoShrink(true))
					ui.Text(previewSummary).Style(style.FontSize(12), style.FontWeight(550), style.TextColor(accent.OnContainer))
				})
			})
		})

		modalFooter(func() {
			s.consoleQuietBtn("c-feed-add-cancel", s.tr("取消", "Cancel"), closeForm)
			saveLbl := s.tr("保存并开启定时监控", "Save & Follow")
			if isEditing {
				saveLbl = s.tr("保存修改", "Save Changes")
			}
			s.consolePrimaryBtn("c-feed-add-save", saveLbl, submit)
		})
	})
}

func (s *Shell) renderFeedSourcesSection(fu *feedUIState, sources []apps.FeedSource, allPosts []apps.FeedPost) {
	if len(sources) == 0 {
		s.renderFeedStarterTemplates(fu)
		return
	}

	s.consoleCard("c-feed-sources-card", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(s.tr("正在关注的主题", "Followed Topics")).Style(style.FontSize(15), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1))
			s.consoleTintedBtn("c-feed-src-new", s.tr("+ 新增关注", "+ Follow Topic"), func() {
				s.openNewFeedSourceForm(fu)
				fu.tab = "posts"
			})
		})
		ui.Text(s.tr("每个关注主题对应一条周期定时任务；暂停或编辑会同步更新底层定时巡检，绝不会混入待办清单。",
			"Each topic binds 1:1 to a recurring scheduled task; editing or pausing synchronizes automatically.")).
			Style(style.FontSize(12), style.TextColor(theme.Ink3))

		s.consoleList("c-feed-src-list", len(sources), func(i int) {
			src := sources[i]
			sp := feedTopicSeed(src.ID)
			unread := 0
			for _, p := range allPosts {
				if p.SourceID == src.ID && !p.Read {
					unread++
				}
			}
			armed := fu.armedDeleteKey == "src:"+src.ID

			s.consoleRow("c-feed-src-"+src.ID, nil, func() {
				ui.Box().Style(
					style.Width(36), style.Height(36), style.Radius(10),
					style.Background(sp.Container), style.NoShrink(true),
				).Children(func() {
					ui.Icon(feedTopicGlyphSVG(src.Icon)).Style(style.FontSize(16), style.TextColor(sp.Primary), style.Margin(style.AutoMargin))
				})

				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(src.Name).Style(style.FontSize(13.5), style.FontWeight(650), style.TextColor(theme.Ink))
						if src.Enabled {
							s.consolePill(s.tr("运行中", "Active"), theme.OkBg, theme.OkFg)
						} else {
							s.consolePill(s.tr("已暂停", "Paused"), theme.SurfaceContainer, theme.Ink3)
						}
						s.consolePill(src.ScheduleLabel, theme.SurfaceLow, theme.Ink2)
						if unread > 0 {
							s.consolePill(fmt.Sprintf(s.tr("%d 未读", "%d unread"), unread), sp.Container, sp.OnContainer)
						}
					})
					ui.Text(oneLine(src.Target, 110)).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.SingleLine(true))
					metaParts := []string{}
					if len(src.URLs) > 0 {
						metaParts = append(metaParts, fmt.Sprintf(s.tr("%d 个参考网址", "%d URLs"), len(src.URLs)))
					}
					if src.LastRunAt != nil {
						metaParts = append(metaParts, s.tr("最近巡检：", "Last checked: ")+src.LastRunAt.Format("01-02 15:04"))
					}
					if len(metaParts) > 0 {
						ui.Text(strings.Join(metaParts, " · ")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					}
				})

				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					if src.ScheduleID != "" && s.data != nil && s.data.Schedules != nil {
						s.consoleQuietBtn("c-feed-src-run-"+src.ID, s.tr("立即更新", "Update Now"), func() {
							if fired, err := s.data.Schedules.TriggerNow(src.ScheduleID); err == nil {
								s.scheduleFired(fired)
								s.consoleToast(s.tr("已触发动态巡检：", "Triggered feed check: ") + src.Name)
							}
						})
					}
					s.consoleQuietBtn("c-feed-src-edit-"+src.ID, s.tr("编辑", "Edit"), func() {
						fu.tab = "posts"
						s.openEditFeedSourceForm(fu, src)
					})
					delLbl := s.tr("删除", "Delete")
					if armed {
						delLbl = s.tr("确认删除", "Confirm")
					}
					s.consoleGhostBtn("c-feed-src-del-"+src.ID, delLbl, func() {
						if !armed {
							fu.armedDeleteKey = "src:" + src.ID
							s.invalidate()
							return
						}
						fu.armedDeleteKey = ""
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

func (s *Shell) renderFeedPostsSection(
	fu *feedUIState,
	posts []apps.FeedPost,
	allPosts []apps.FeedPost,
	sources []apps.FeedSource,
	sourceByID map[string]apps.FeedSource,
	feedMode string,
	now time.Time,
) {
	accent := s.consoleAccent()
	rose := theme.Seed(theme.SeedRose)

	// Project & workspace updates (kept strictly separate from Todos/Inbox!)
	var projects []memory.ProjectMeta
	if s.mem != nil && fu.sourceFilterID == "" && fu.onlyFilter == "all" && strings.TrimSpace(fu.searchQuery) == "" {
		projects = s.mem.ListProjects(false)
	}
	var a2aSt a2a.StatusSnapshot
	if s.a2aNode != nil {
		a2aSt = s.a2aNode.Status()
	}

	if len(allPosts) == 0 && len(sources) == 0 && len(projects) == 0 {
		s.renderFeedStarterTemplates(fu)
		return
	}

	if len(posts) == 0 {
		s.renderFeedEmptyState(fu, allPosts, sources, sourceByID)
	}

	for idx, post := range posts {
		post := post
		srcIcon := post.SourceIcon
		if src, ok := sourceByID[post.SourceID]; ok && src.Icon != "" {
			srcIcon = src.Icon
		}
		sp := feedTopicSeed(post.SourceID + post.SourceName)
		relTs := s.feedRelativeTime(now, post.CreatedAt)

		openReader := func() {
			if s.data != nil && s.data.Feeds != nil && !post.Read {
				s.data.Feeds.MarkRead(post.ID)
			}
			fu.readerPostID = post.ID
			fu.armedDeleteKey = ""
			s.invalidate()
		}

		if feedMode == "brief" {
			ui.Row().Key("c-fpost-"+post.ID).Style(
				style.Padding(11, 14), style.Radius(14), style.Gap(10), style.Align(style.Center),
				style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(post.Title).Children(func() {
				if !post.Read {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(accent.Primary), style.NoShrink(true))
				}
				s.consolePill(post.SourceName, sp.Container, sp.OnContainer)
				ui.Text(post.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				if post.Starred {
					ui.Icon(lucide.Heart()).Style(style.FontSize(12.5), style.TextColor(rose.Primary), style.NoShrink(true))
				}
				if len(post.Sources) > 0 {
					s.consolePill(fmt.Sprintf(s.tr("%d 证据", "%d refs"), len(post.Sources)), theme.SurfaceContainer, theme.Ink2)
				}
				if len(post.Images) > 0 {
					s.consolePill(fmt.Sprintf("%d 图", len(post.Images)), theme.SurfaceContainer, theme.Ink2)
				}
				ui.Text(relTs).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
			}).OnClick(openReader)
			continue
		}

		// LanOffice Editorial Stream Entry (`40x40` left topic avatar + editorial right column)
		armedDel := fu.armedDeleteKey == "post:"+post.ID
		ui.Column().Key("c-fpost-wrap-"+post.ID).Style(
			style.Width(style.Fill), style.Gap(0),
		).Children(func() {
			if idx > 0 {
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
			}
			ui.Row().Key("c-fpost-"+post.ID).Style(
				style.Width(style.Fill), style.Padding(20, 4, 18, 4), style.Gap(14), style.Align(style.Start),
			).Children(func() {
				// Left 40x40 Tinted Topic Avatar Button
				ui.Box().Key("c-fpost-ava-"+post.ID).Style(
					style.Width(40), style.Height(40), style.Radius(12),
					style.Background(sp.Container), style.NoShrink(true),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(post.SourceName).Children(func() {
					ui.Icon(feedTopicGlyphSVG(srcIcon)).Style(style.FontSize(18), style.TextColor(sp.Primary), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if post.SourceID != "" {
						if fu.sourceFilterID == post.SourceID {
							fu.sourceFilterID = ""
						} else {
							fu.sourceFilterID = post.SourceID
						}
						s.invalidate()
					}
				})

				// Right Editorial Main Column
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(8)).Children(func() {
					// Headline + Unread Blue Dot + Relative Time
					ui.Row().Style(style.Align(style.Start), style.Gap(10)).Children(func() {
						ui.Row().Key("c-fpost-title-"+post.ID).Style(
							style.Grow(1), style.MinWidth(0), style.Gap(7), style.Align(style.Center), style.Wrap(true),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(post.Title).Children(func() {
							ui.Text(post.Title).Style(
								style.FontSize(16.5), style.FontWeight(650), style.LineHeight(1.36),
								style.LetterSpacing(-0.2), style.TextColor(theme.Ink),
							)
							if !post.Read {
								ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(accent.Primary), style.NoShrink(true))
							}
						}).OnClick(openReader)

						ui.Text(relTs).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true), style.Padding(3, 0, 0, 0))
					})

					// Summary Excerpt (clickable to open full article)
					if post.Overview != "" {
						ui.Box().Key("c-fpost-sum-"+post.ID).Style(
							style.Width(style.Fill), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("阅读全文", "Read article")).Children(func() {
							ui.Text(truncateFeedDigestExcerpt(post.Overview, 210)).
								Style(style.FontSize(14), style.LineHeight(1.62), style.TextColor(theme.Ink2))
						}).OnClick(openReader)
					}

					// Multi-image Visual Gallery
					if len(post.Images) > 0 {
						s.renderFeedPostGallery(fu, post)
					}

					// Editorial Action Footer: Star (♥) · Read Full Article (N 条证据 · 阅读全文) · Primary Domain · Discuss in Chat · Topic Tag · Delete
					ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true), style.Padding(2, 0, 0, 0)).Children(func() {
						// Star / Favorite button
						starFg := theme.Ink3
						starBg := style.Transparent
						if post.Starred {
							starFg = rose.Primary
							starBg = rose.Container.Alpha(0.65)
						}
						ui.Row().Key("c-fpost-star-"+post.ID).Style(
							style.Height(30), style.Padding(0, 10), style.Radius(999), style.Gap(5), style.Align(style.Center),
							style.Background(starBg), style.Hover(style.Background(theme.SurfaceLow)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("收藏", "Star")).Children(func() {
							ui.Icon(lucide.Heart()).Style(style.FontSize(14), style.TextColor(starFg))
							if post.Starred {
								ui.Text(s.tr("已收藏", "Starred")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(starFg))
							}
						}).OnClick(func() {
							if s.data != nil && s.data.Feeds != nil {
								s.data.Feeds.SetStarred(post.ID, !post.Starred)
								s.invalidate()
							}
						})

						// Read Full Article pill (with citation count & read minutes)
						readPillText := s.tr("阅读全文", "Read full article")
						if len(post.Sources) > 0 {
							readPillText = fmt.Sprintf(s.tr("%d 条证据 · 阅读全文", "%d sources · Read article"), len(post.Sources))
						} else if mins := post.EstimatedReadMins(); mins > 1 {
							readPillText = fmt.Sprintf(s.tr("%d 分钟 · 阅读全文", "%d min read"), mins)
						}
						ui.Row().Key("c-fpost-read-"+post.ID).Style(
							style.Height(30), style.Padding(0, 12), style.Radius(999), style.Gap(6), style.Align(style.Center),
							style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(readPillText).Children(func() {
							ui.Icon(lucide.BookOpen()).Style(style.FontSize(13.5), style.TextColor(accent.Primary))
							ui.Text(readPillText).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
						}).OnClick(openReader)

						// Primary external URL chip
						if dom := feedURLDomain(post.URL); dom != "" {
							ui.Row().Key("c-fpost-url-"+post.ID).Style(
								style.Height(28), style.Padding(0, 10), style.Radius(999), style.Gap(4), style.Align(style.Center),
								style.Hover(style.Background(theme.SurfaceLow)), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(post.URL).Children(func() {
								ui.Icon(lucide.ExternalLink()).Style(style.FontSize(11.5), style.TextColor(accent.Primary))
								ui.Text(dom).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.Primary), style.SingleLine(true))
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

						s.consoleQuietBtn("c-fpost-ask-"+post.ID, s.tr("转入对话深聊", "Discuss in Chat"), func() {
							s.discussFeedPostInChat(post)
						})

						ui.Spacer()

						// Topic attribution button
						ui.Box().Key("c-fpost-srclbl-"+post.ID).Style(
							style.Padding(3, 8), style.Radius(999), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(post.SourceName).Children(func() {
							ui.Text(post.SourceName).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
						}).OnClick(func() {
							if post.SourceID != "" {
								fu.sourceFilterID = post.SourceID
								s.invalidate()
							}
						})

						delTxt := "×"
						if armedDel {
							delTxt = s.tr("确认删除", "Confirm")
						}
						s.consoleGhostBtn("c-fpost-del-"+post.ID, delTxt, func() {
							if !armedDel {
								fu.armedDeleteKey = "post:" + post.ID
								s.invalidate()
								return
							}
							fu.armedDeleteKey = ""
							if s.data != nil && s.data.Feeds != nil {
								s.data.Feeds.DeletePost(post.ID)
								s.invalidate()
							}
						})
					})
				})
			})
		})
	}

	// Workspace Project & LAN Peer Updates (Strictly NO Todos/Inbox!)
	if len(projects) > 0 {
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

func (s *Shell) renderFeedPostGallery(fu *feedUIState, post apps.FeedPost) {
	accent := s.consoleAccent()
	ui.Row().Key("c-fpost-imgs-"+post.ID).Style(
		style.Gap(8), style.Wrap(true), style.Align(style.Center),
	).Children(func() {
		for imgIdx, imgRef := range post.Images {
			imgIdx, imgRef := imgIdx, imgRef
			thumb := s.feedImageThumb(fu, imgRef)
			label := feedImageShortLabel(imgRef, imgIdx)
			if thumb != nil {
				ui.Box().Key(fmt.Sprintf("c-fpost-img-%s-%d", post.ID, imgIdx)).Style(
					style.Width(164), style.Height(108), style.Radius(12),
					style.Background(theme.SurfaceLow),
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
					style.Background(theme.SurfaceLow),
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

func (s *Shell) renderFeedEmptyState(fu *feedUIState, allPosts []apps.FeedPost, sources []apps.FeedSource, sourceByID map[string]apps.FeedSource) {
	accent := s.consoleAccent()
	q := strings.TrimSpace(fu.searchQuery)

	s.consoleCard("c-feed-empty-state", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(12)).Children(func() {
			icon := lucide.Clock()
			title := s.tr("监控源已就绪，等待定时巡检推送", "Topics active — awaiting scheduled article")
			desc := s.tr("到达设定周期时，后台定时任务会自动抓取并把带证据链的简报文章沉淀在这里；你也可以点击「立即巡检」马上拉取最新动态。",
				"Scheduled tasks will publish updates here automatically, or click 'Update All' to collect immediately.")

			switch {
			case q != "":
				icon = lucide.Search()
				title = s.tr("没有匹配的动态", "Nothing matches")
				desc = s.tr("当前搜索词下没有找到对应内容，可以清除筛选查看全部动态。", "No feed items match the current search filter.")
			case fu.onlyFilter == "unread" && len(allPosts) > 0:
				icon = lucide.Inbox()
				title = s.tr("已全部读完", "You're all caught up")
				desc = s.tr("暂无未读动态，新一期定时简报生成后会出现在这里。", "No unread items right now.")
			case fu.onlyFilter == "starred" && len(allPosts) > 0:
				icon = lucide.Heart()
				title = s.tr("暂无收藏动态", "No starred items")
				desc = s.tr("点击动态卡片下方的爱心即可收藏，方便随时回看与深聊。", "Tap the heart on any item to keep it handy.")
			}

			ui.Box().Style(
				style.Width(42), style.Height(42), style.Radius(13),
				style.Background(accent.Container), style.NoShrink(true),
			).Children(func() {
				ui.Icon(icon).Style(style.FontSize(19), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Text(title).Style(style.FontSize(14), style.FontWeight(650), style.TextColor(theme.Ink))
				ui.Text(desc).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
			})

			if q != "" || fu.onlyFilter != "all" {
				s.consoleQuietBtn("c-feed-clear-flt", s.tr("清除筛选", "Clear Filters"), func() {
					fu.onlyFilter = "all"
					s.setStr("feed:search", &fu.searchQuery, "")
					s.invalidate()
				})
			} else if fu.sourceFilterID != "" {
				if src, ok := sourceByID[fu.sourceFilterID]; ok && src.ScheduleID != "" && s.data != nil && s.data.Schedules != nil {
					s.consoleTintedBtn("c-feed-empty-run", s.tr("立即更新", "Update Now"), func() {
						if fired, err := s.data.Schedules.TriggerNow(src.ScheduleID); err == nil {
							s.scheduleFired(fired)
							s.consoleToast(s.tr("已触发动态搜集：", "Triggered feed update: ") + src.Name)
						}
					})
				}
			} else if len(sources) == 0 {
				s.consolePrimaryBtn("c-feed-empty-new", s.tr("+ 新增关注", "+ Follow Topic"), func() {
					s.openNewFeedSourceForm(fu)
				})
			}
		})
	})
}

// ==================== LANOFFICE FULL-ARTICLE EDITORIAL READER ====================

func (s *Shell) renderFeedArticleReaderView(
	fu *feedUIState,
	post apps.FeedPost,
	list []apps.FeedPost,
	sourceByID map[string]apps.FeedSource,
	now time.Time,
) {
	accent := s.consoleAccent()
	rose := theme.Seed(theme.SeedRose)
	src, hasSrc := sourceByID[post.SourceID]
	srcIcon := post.SourceIcon
	if hasSrc && src.Icon != "" {
		srcIcon = src.Icon
	}
	sp := feedTopicSeed(post.SourceID + post.SourceName)
	armed := fu.armedDeleteKey == "post:"+post.ID

	curIdx := -1
	for i := range list {
		if list[i].ID == post.ID {
			curIdx = i
			break
		}
	}

	ui.Column().Key("c-feed-reader-shell").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest),
	).Children(func() {
		// Top Reader Bar
		ui.Row().Key("c-feed-reader-bar").Style(
			style.Width(style.Fill), style.Height(52), style.Padding(0, 22),
			style.Align(style.Center), style.Gap(8),
			style.Background(theme.Surface), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		).Children(func() {
			s.consoleQuietBtn("c-fr-back", s.tr("← 返回动态", "← Back to Feed"), func() {
				fu.readerPostID = ""
				fu.armedDeleteKey = ""
				s.invalidate()
			})

			if curIdx > 0 {
				s.consoleGhostBtn("c-fr-prev", s.tr("↑ 上一篇", "↑ Prev"), func() {
					prev := list[curIdx-1]
					fu.readerPostID = prev.ID
					if s.data != nil && s.data.Feeds != nil && !prev.Read {
						s.data.Feeds.MarkRead(prev.ID)
					}
					s.invalidate()
				})
			}
			if curIdx >= 0 && curIdx < len(list)-1 {
				s.consoleGhostBtn("c-fr-next", s.tr("↓ 下一篇", "↓ Next"), func() {
					next := list[curIdx+1]
					fu.readerPostID = next.ID
					if s.data != nil && s.data.Feeds != nil && !next.Read {
						s.data.Feeds.MarkRead(next.ID)
					}
					s.invalidate()
				})
			}

			ui.Text(post.SourceName).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true))
			ui.Spacer()

			if hasSrc && src.ScheduleID != "" && s.data != nil && s.data.Schedules != nil {
				s.consoleTintedBtn("c-fr-run", s.tr("立即更新", "Update Now"), func() {
					if fired, err := s.data.Schedules.TriggerNow(src.ScheduleID); err == nil {
						s.scheduleFired(fired)
						s.consoleToast(s.tr("已触发最新一期搜集：", "Triggered feed update: ") + src.Name)
					}
				})
			}

			starLbl := s.tr("♡ 收藏", "♡ Star")
			if post.Starred {
				starLbl = s.tr("♥ 已收藏", "♥ Starred")
			}
			ui.Row().Key("c-fr-star").Style(
				style.Height(30), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
				style.Background(func() style.Color {
					if post.Starred {
						return rose.Container
					}
					return theme.SurfaceLow
				}()),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(starLbl).Children(func() {
				ui.Text(starLbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(func() style.Color {
					if post.Starred {
						return rose.Primary
					}
					return theme.Ink2
				}()))
			}).OnClick(func() {
				if s.data != nil && s.data.Feeds != nil {
					s.data.Feeds.SetStarred(post.ID, !post.Starred)
					s.invalidate()
				}
			})

			readLbl := s.tr("标为未读", "Mark Unread")
			if !post.Read {
				readLbl = s.tr("标为已读", "Mark Read")
			}
			s.consoleQuietBtn("c-fr-read", readLbl, func() {
				if s.data != nil && s.data.Feeds != nil {
					s.data.Feeds.SetRead(post.ID, !post.Read)
					s.invalidate()
				}
			})

			s.consoleQuietBtn("c-fr-copy", s.tr("复制 Markdown", "Copy Markdown"), func() {
				md := "# " + post.Title + "\n\n" + post.EffectiveBody()
				if len(post.Sources) > 0 {
					md += "\n\n## 参考来源\n"
					for i, c := range post.Sources {
						md += fmt.Sprintf("%d. [%s](%s)\n", i+1, c.Title, c.URL)
					}
				}
				s.copyText(md)
				s.consoleToast(s.tr("已复制 Markdown 全文", "Copied Markdown"))
			})

			s.consoleQuietBtn("c-fr-chat", s.tr("转入对话深聊", "Discuss in Chat"), func() {
				fu.readerPostID = ""
				s.discussFeedPostInChat(post)
			})

			delLbl := s.tr("删除", "Delete")
			if armed {
				delLbl = s.tr("确认删除", "Confirm")
			}
			s.consoleGhostBtn("c-fr-del", delLbl, func() {
				if !armed {
					fu.armedDeleteKey = "post:" + post.ID
					s.invalidate()
					return
				}
				fu.armedDeleteKey = ""
				fu.readerPostID = ""
				if s.data != nil && s.data.Feeds != nil {
					s.data.Feeds.DeletePost(post.ID)
					s.consoleToast(s.tr("动态已删除", "Article deleted"))
					s.invalidate()
				}
			})
		})

		// Editorial Article Body Scroll
		ui.ScrollView().Key("c-feed-reader-scroll-"+post.ID).TrackScroll(s.consoleScrollState("feed-reader:"+post.ID)).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			ui.Column().Style(
				style.MaxWidth(740), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
				style.Padding(34, 32, 84, 32), style.Gap(20),
			).Children(func() {
				// 1. Kicker metadata row
				ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
					ui.Row().Style(
						style.Height(26), style.Padding(0, 10), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Background(sp.Container), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(post.SourceName).Children(func() {
						ui.Icon(feedTopicGlyphSVG(srcIcon)).Style(style.FontSize(12.5), style.TextColor(sp.Primary))
						ui.Text(post.SourceName).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(sp.OnContainer))
					}).OnClick(func() {
						if post.SourceID != "" {
							fu.sourceFilterID = post.SourceID
						}
						fu.readerPostID = ""
						s.invalidate()
					})
					ui.Text("·").Style(style.FontSize(12), style.TextColor(theme.Ink3))
					ui.Text(post.CreatedAt.Format("2006-01-02 15:04")+" ("+s.feedRelativeTime(now, post.CreatedAt)+")").
						Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					ui.Text("·").Style(style.FontSize(12), style.TextColor(theme.Ink3))
					ui.Text(fmt.Sprintf(s.tr("%d 分钟阅读", "%d min read"), post.EstimatedReadMins())).
						Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					if len(post.Sources) > 0 {
						ui.Text("·").Style(style.FontSize(12), style.TextColor(theme.Ink3))
						ui.Text(fmt.Sprintf(s.tr("%d 条证据来源", "%d sources"), len(post.Sources))).
							Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(accent.Primary))
					}
				})

				// 2. Display Headline
				ui.Text(post.Title).Style(
					style.Font(theme.Display), style.FontSize(25), style.FontWeight(700),
					style.LineHeight(1.26), style.LetterSpacing(-0.4), style.TextColor(theme.Ink),
				)

				// 3. Lead Summary
				if post.Overview != "" && post.Overview != post.EffectiveBody() {
					ui.Text(post.Overview).Style(
						style.FontSize(15.5), style.LineHeight(1.65), style.TextColor(theme.Ink2),
					)
				}

				// 4. Visual Gallery
				if len(post.Images) > 0 {
					s.renderFeedPostGallery(fu, post)
				}

				// 5. Key Takeaways Callout Box (核心要点)
				if len(post.Takeaways) > 0 {
					ui.Column().Key("c-fr-takeaways").Style(
						style.Width(style.Fill), style.Padding(16, 18), style.Radius(14), style.Gap(10),
						style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(7)).Children(func() {
							ui.Icon(lucide.Sparkles()).Style(style.FontSize(13.5), style.TextColor(accent.Primary))
							ui.Text(s.tr("核心要点", "KEY TAKEAWAYS")).
								Style(style.FontSize(11.5), style.FontWeight(700), style.LetterSpacing(0.5), style.TextColor(accent.Primary))
						})
						for _, tk := range post.Takeaways {
							ui.Row().Style(style.Align(style.Start), style.Gap(10)).Children(func() {
								ui.Box().Style(
									style.Width(6), style.Height(6), style.Radius(3),
									style.Background(accent.Primary), style.Margin(7, 0, 0, 0), style.NoShrink(true),
								)
								ui.Text(tk).Style(style.FontSize(14), style.LineHeight(1.6), style.TextColor(theme.Ink), style.Grow(1))
							})
						}
					})
				}

				// 6. Rich Structured Markdown Article Body
				s.renderFeedMarkdownBody(post.EffectiveBody())

				// 7. Evidence & Citations Cards (证据与引用来源)
				if len(post.Sources) > 0 {
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.Margin(12, 0, 4, 0))
					ui.Column().Key("c-fr-sources").Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(7)).Children(func() {
							ui.Icon(lucide.Link2()).Style(style.FontSize(13.5), style.TextColor(theme.Ink3))
							ui.Text(fmt.Sprintf(s.tr("证据与引用来源 · %d", "EVIDENCE & SOURCES · %d"), len(post.Sources))).
								Style(style.FontSize(11.5), style.FontWeight(700), style.LetterSpacing(0.5), style.TextColor(theme.Ink3))
						})
						for idx, cite := range post.Sources {
							idx, cite := idx, cite
							ui.Row().Key(fmt.Sprintf("c-fr-cite-%d", idx)).Style(
								style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(12), style.Align(style.Start),
								style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
								style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(cite.Title).Children(func() {
								ui.Box().Style(
									style.Width(24), style.Height(24), style.Radius(7),
									style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
									style.NoShrink(true),
								).Children(func() {
									ui.Text(fmt.Sprint(idx+1)).Style(style.FontSize(11.5), style.FontWeight(700), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
								})
								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
									if cite.Domain != "" {
										ui.Text(cite.Domain).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
									}
									ui.Row().Style(style.Align(style.Center), style.Gap(5)).Children(func() {
										ui.Text(cite.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0))
										ui.Icon(lucide.ExternalLink()).Style(style.FontSize(12), style.TextColor(accent.Primary), style.NoShrink(true))
									})
									if cite.Snippet != "" {
										ui.Text(cite.Snippet).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
									}
								})
							}).OnClick(func() {
								if openSafeFeedURL(cite.URL) {
									s.consoleToast(s.tr("已在浏览器打开引用来源", "Opened source in browser"))
								}
							})
						}
					})
				}
			})
		})
	})
}

func cleanFeedInlineMarkdown(raw string) string {
	s := strings.TrimSpace(raw)
	// Strip markdown link syntax [label](url) -> label (↗ domain)
	for {
		openB := strings.Index(s, "[")
		if openB < 0 {
			break
		}
		mid := strings.Index(s[openB:], "](")
		if mid < 0 {
			break
		}
		mid += openB
		closeP := strings.Index(s[mid+2:], ")")
		if closeP < 0 {
			break
		}
		closeP += mid + 2
		label := s[openB+1 : mid]
		s = s[:openB] + label + s[closeP+1:]
	}
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	return s
}

func (s *Shell) renderFeedMarkdownBody(md string) {
	accent := s.consoleAccent()
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	ui.Column().Key("c-fr-md-body").Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
		inCode := false
		var codeLines []string
		var paraLines []string

		flushPara := func() {
			if len(paraLines) == 0 {
				return
			}
			txt := cleanFeedInlineMarkdown(strings.Join(paraLines, " "))
			paraLines = nil
			if txt != "" {
				ui.Text(txt).Style(style.FontSize(15), style.LineHeight(1.75), style.TextColor(theme.Ink))
			}
		}

		for _, raw := range lines {
			tr := strings.TrimSpace(raw)
			if strings.HasPrefix(tr, "```") {
				flushPara()
				if !inCode {
					inCode = true
					codeLines = nil
				} else {
					codeTxt := strings.Join(codeLines, "\n")
					inCode = false
					codeLines = nil
					if codeTxt != "" {
						ui.Box().Style(
							style.Width(style.Fill), style.Padding(12, 14), style.Radius(10),
							style.Background(theme.SurfaceContainer), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							ui.Text(codeTxt).Style(style.Font(mono), style.FontSize(12.5), style.LineHeight(1.6), style.TextColor(theme.Ink))
						})
					}
				}
				continue
			}
			if inCode {
				codeLines = append(codeLines, raw)
				continue
			}
			if tr == "" {
				flushPara()
				continue
			}
			if tr == "---" || tr == "***" {
				flushPara()
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.Margin(6, 0))
				continue
			}
			if strings.HasPrefix(tr, "### ") {
				flushPara()
				ui.Text(cleanFeedInlineMarkdown(strings.TrimPrefix(tr, "### "))).
					Style(style.FontSize(16.5), style.FontWeight(700), style.TextColor(theme.Ink), style.Padding(6, 0, 0, 0))
				continue
			}
			if strings.HasPrefix(tr, "## ") {
				flushPara()
				ui.Text(cleanFeedInlineMarkdown(strings.TrimPrefix(tr, "## "))).
					Style(style.FontSize(19), style.FontWeight(700), style.TextColor(theme.Ink), style.Padding(10, 0, 0, 0))
				continue
			}
			if strings.HasPrefix(tr, "# ") {
				flushPara()
				ui.Text(cleanFeedInlineMarkdown(strings.TrimPrefix(tr, "# "))).
					Style(style.FontSize(21), style.FontWeight(700), style.TextColor(theme.Ink), style.Padding(10, 0, 0, 0))
				continue
			}
			if strings.HasPrefix(tr, "> ") {
				flushPara()
				quote := cleanFeedInlineMarkdown(strings.TrimPrefix(tr, "> "))
				ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Padding(4, 0)).Children(func() {
					ui.Box().Style(style.Width(3), style.Radius(2), style.Background(accent.Primary), style.NoShrink(true))
					ui.Text(quote).Style(style.FontSize(14.5), style.LineHeight(1.65), style.TextColor(theme.Ink2), style.Grow(1))
				})
				continue
			}
			if strings.HasPrefix(tr, "- ") || strings.HasPrefix(tr, "* ") || strings.HasPrefix(tr, "• ") {
				flushPara()
				item := cleanFeedInlineMarkdown(strings.TrimSpace(strings.TrimLeft(tr, "-*• ")))
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(10), style.Padding(0, 0, 0, 4)).Children(func() {
					ui.Box().Style(style.Width(5), style.Height(5), style.Radius(3), style.Background(theme.Ink3), style.Margin(8, 0, 0, 0), style.NoShrink(true))
					ui.Text(item).Style(style.FontSize(14.5), style.LineHeight(1.68), style.TextColor(theme.Ink), style.Grow(1))
				})
				continue
			}
			paraLines = append(paraLines, tr)
		}
		flushPara()
	})
}

func truncateFeedDigestExcerpt(s string, maxR int) string {
	clean := cleanFeedInlineMarkdown(strings.ReplaceAll(s, "\n", " "))
	rs := []rune(strings.TrimSpace(clean))
	if len(rs) <= maxR {
		return string(rs)
	}
	return string(rs[:maxR]) + "…"
}

func (s *Shell) renderFeedStarterTemplates(fu *feedUIState) {
	if fu == nil || !fu.packsOpen {
		s.renderStarterPacksCard(fu)
	}
	templates := []struct {
		id     string
		icon   string
		name   string
		target string
		freq   string
		tod    string
		desc   string
	}{
		{
			id:     "ai-tech",
			icon:   "🤖",
			name:   s.tr("AI 与 Agent 前沿技术动态", "AI & Agent Engineering Digest"),
			target: "关注 AI Agent、MCP 协议、LLM 推理与 Go 生态的重要开源发布与工程实践，参考 https://news.ycombinator.com 与 https://github.com/trending",
			freq:   "weekdays",
			tod:    "08:30",
			desc:   s.tr("每个工作日 08:30 自动巡检开源趋势与重要技术发布，整理成带证据链的简报文章。", "Workdays 08:30 digest of top agent & open-source engineering releases."),
		},
		{
			id:     "github-rel",
			icon:   "🛡️",
			name:   s.tr("核心依赖与开源仓库版本巡检", "Core Dependencies & Release Monitor"),
			target: "跟进关键上游仓库的新版本发布、Breaking Change 与安全公告：https://github.com/golang/go https://github.com/modelcontextprotocol",
			freq:   "daily",
			tod:    "09:00",
			desc:   s.tr("每天 09:00 定时检查关键上游仓库新版本与安全公告。", "Daily 09:00 check for upstream releases and security advisories."),
		},
		{
			id:     "compliance",
			icon:   "⚖️",
			name:   s.tr("行业政策与数据合规公告巡检", "Industry Policy & Compliance Watch"),
			target: "持续跟踪数据合规、AI 监管与跨境披露公开公告，参考 https://www.cac.gov.cn 与 https://www.hkex.com.hk",
			freq:   "weekdays",
			tod:    "08:30",
			desc:   s.tr("每个工作日 08:30 巡检监管与行业公开动态，无新变化零打扰。", "Workdays 08:30 regulatory & industry bulletin check; silent when unchanged."),
		},
	}

	s.consoleCard("c-feed-empty-templates", func() {
		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Text(s.tr("开始配置你的第一个关注动态", "Follow Your First Scheduled Topic")).
				Style(style.FontSize(14.5), style.FontWeight(650), style.TextColor(theme.Ink))
			ui.Text(s.tr("「动态」依托底层周期定时任务独立运行，自动为你盯住关注的话题、开源仓库或行业公告，绝不与「待办」混杂。可一键启用下方模板，或点击右上角「+ 添加监控源」自定义配置：",
				"Feed runs independently on recurring scheduled tasks to watch topics, repos, and bulletins without cluttering Todos.")).
				Style(style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink3))
		})

		s.consoleList("c-feed-tpl-list", len(templates), func(i int) {
			tpl := templates[i]
			sp := feedTopicSeed(tpl.id)
			s.consoleRow("c-feed-tpl-"+tpl.id, nil, func() {
				ui.Box().Style(
					style.Width(36), style.Height(36), style.Radius(10),
					style.Background(sp.Container), style.NoShrink(true),
				).Children(func() {
					ui.Icon(feedTopicGlyphSVG(tpl.icon)).Style(style.FontSize(16), style.TextColor(sp.Primary), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(tpl.name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(tpl.desc).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
					ui.Text(oneLine(tpl.target, 96)).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				s.consoleTintedBtn("c-feed-tpl-add-"+tpl.id, s.tr("一键关注", "Follow"), func() {
					if s.data == nil || s.data.Feeds == nil {
						return
					}
					src, err := s.data.Feeds.AddSource(apps.NewFeedSource{
						Name:      tpl.name,
						Icon:      tpl.icon,
						Target:    tpl.target,
						Frequency: tpl.freq,
						TimeOfDay: tpl.tod,
					})
					if err != nil {
						s.consoleToast(err.Error())
						return
					}
					fu.tab = "posts"
					s.consoleToast(s.tr("已启用关注主题并写入周期任务：", "Enabled topic & scheduled task: ") + src.Name)
					s.invalidate()
				})
			})
		})
	})
}
