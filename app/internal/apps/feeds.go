package apps

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// FeedSource defines one user-subscribed external or workspace monitoring source
// powering the standalone 「动态」 feature. Every FeedSource is backed by a
// dedicated recurring ScheduledTask (Category="monitor", DeliveryMode="feed")
// so enabling, pausing, or deleting a source stays 1:1 synchronized with the
// underlying scheduled task engine.
type FeedSource struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Target        string     `json:"target"`                   // URLs, domains, RSS, or topic keywords
	SchedulePreset string    `json:"schedule_preset"`          // "workday_morning" | "daily_morning" | "daily_evening" | "every_2h" | "custom"
	ScheduleLabel string     `json:"schedule_label"`           // human-readable cadence summary
	CronExpr      string     `json:"cron_expr,omitempty"`      // 5-field cron when preset uses cron
	IntervalSec   int        `json:"interval_sec,omitempty"`   // interval seconds when preset uses interval
	ScheduleID    string     `json:"schedule_id,omitempty"`    // linked ScheduledTask ID in Schedules
	Enabled       bool       `json:"enabled"`
	LastRunAt     *time.Time `json:"last_run_at,omitempty"`
	LastStatus    string     `json:"last_status,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// NewFeedSource is the input to Feeds.AddSource.
type NewFeedSource struct {
	Name           string
	Target         string
	SchedulePreset string // "workday_morning" | "daily_morning" | "daily_evening" | "every_2h"
	CronExpr       string
	Interval       time.Duration
}

// FeedPost is one structured digest item produced by a scheduled monitoring task
// and displayed exclusively inside the standalone 「动态」 view (never mixed with Todos/Inbox).
type FeedPost struct {
	ID         string    `json:"id"`
	SourceID   string    `json:"source_id,omitempty"`
	SourceName string    `json:"source_name"`
	ScheduleID string    `json:"schedule_id,omitempty"`
	Title      string    `json:"title"`
	Overview   string    `json:"overview"`
	URL        string    `json:"url,omitempty"`
	Images     []string  `json:"images,omitempty"`
	Tags       []string  `json:"tags,omitempty"`
	Read       bool      `json:"read"`
	CreatedAt  time.Time `json:"created_at"`
}

// NewFeedPost is the input to Feeds.AddPost.
type NewFeedPost struct {
	SourceID   string
	SourceName string
	ScheduleID string
	Title      string
	Overview   string
	URL        string
	Images     []string
	Tags       []string
}

type feedsDisk struct {
	Sources []FeedSource `json:"sources"`
	Posts   []FeedPost   `json:"posts"`
}

// Feeds persists <dataDir>/feeds.json and bridges FeedSources 1:1 with Data.Schedules.
type Feeds struct {
	data    *Data
	dir     *store.Dir
	mu      sync.RWMutex
	sources []FeedSource
	posts   []FeedPost
}

func openFeeds(d *Data, dir *store.Dir) (*Feeds, error) {
	f := &Feeds{data: d, dir: dir}
	var disk feedsDisk
	if dir != nil {
		if err := loadJSONWithBackup(dir, "feeds.json", &disk); err == nil {
			f.sources = disk.Sources
			f.posts = disk.Posts
		}
	}
	return f, nil
}

func (f *Feeds) saveLocked() error {
	if f.dir == nil {
		return nil
	}
	return f.dir.Save("feeds.json", feedsDisk{
		Sources: f.sources,
		Posts:   f.posts,
	})
}

// ResolveFeedPreset resolves a friendly preset key into (ScheduleKind, CronExpr, Interval, HumanLabel).
func ResolveFeedPreset(preset, customCron string, customInterval time.Duration) (ScheduleKind, string, time.Duration, string) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "daily_morning":
		return ScheduleCron, "0 9 * * *", 0, "每日 09:00 定时抓取推送"
	case "daily_evening":
		return ScheduleCron, "0 18 * * *", 0, "每日 18:00 晚间汇总推送"
	case "every_2h":
		return ScheduleInterval, "", 2 * time.Hour, "每 2 小时定时巡检"
	case "custom":
		if customInterval > 0 {
			return ScheduleInterval, "", customInterval, fmt.Sprintf("每 %s 定时巡检", customInterval.Round(time.Minute))
		}
		expr := strings.TrimSpace(customCron)
		if expr == "" {
			expr = "30 8 * * 1-5"
		}
		return ScheduleCron, expr, 0, "Cron · " + expr
	default: // "workday_morning"
		return ScheduleCron, "30 8 * * 1-5", 0, "每个工作日 08:30 定时抓取推送"
	}
}

func buildFeedMonitorPrompt(name, target string) string {
	return fmt.Sprintf(
		"请巡检动态监控源「%s」（监控目标与关键词：%s）。\n"+
			"要求：\n"+
			"1. 检索该监控源最新、有实质信息增量的进展或公告；若无新变化请直接输出 NO_REPLY；\n"+
			"2. 若有新动态，请按条目输出，每条包含清晰标题、核心摘要（Overview，1-2 句话点明关键变化）及原文 URL 链接；若有关键配图、图表或封面图，可附带 Markdown 图片语法 ![配图](图片URL)。",
		name, target,
	)
}

// AddSource creates a new FeedSource and automatically provisions its underlying
// recurring ScheduledTask (Category="monitor", DeliveryMode="feed").
func (f *Feeds) AddSource(in NewFeedSource) (FeedSource, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return FeedSource{}, errors.New("监控源名称不能为空")
	}
	target := strings.TrimSpace(in.Target)
	if target == "" {
		target = name
	}
	preset := strings.TrimSpace(in.SchedulePreset)
	if preset == "" {
		preset = "workday_morning"
	}
	kind, cronExpr, interval, label := ResolveFeedPreset(preset, in.CronExpr, in.Interval)
	now := f.data.Now()

	var schedID string
	if f.data != nil && f.data.Schedules != nil {
		sc, err := f.data.Schedules.Add(NewSchedule{
			Title:        "动态监控 · " + name,
			Kind:         kind,
			Action:       ActionPrompt,
			Mode:         ScheduleModePrompt,
			Category:     "monitor",
			DeliveryMode: "feed",
			CronExpr:     cronExpr,
			Interval:     interval,
			Prompt:       buildFeedMonitorPrompt(name, target),
		})
		if err != nil {
			return FeedSource{}, err
		}
		schedID = sc.ID
	}

	src := FeedSource{
		ID:             NewID("fs"),
		Name:           name,
		Target:         target,
		SchedulePreset: preset,
		ScheduleLabel:  label,
		CronExpr:       cronExpr,
		IntervalSec:    int(interval.Seconds()),
		ScheduleID:     schedID,
		Enabled:        true,
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	f.mu.Lock()
	f.sources = append([]FeedSource{src}, f.sources...)
	err := f.saveLocked()
	f.mu.Unlock()
	if err != nil {
		return FeedSource{}, err
	}
	f.data.changed("feed")
	return src, nil
}

// ListSources returns all configured FeedSources ordered newest-first.
func (f *Feeds) ListSources() []FeedSource {
	f.mu.RLock()
	out := slices.Clone(f.sources)
	f.mu.RUnlock()
	return out
}

// GetSource looks up a FeedSource by ID.
func (f *Feeds) GetSource(id string) (FeedSource, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	for _, s := range f.sources {
		if s.ID == id {
			return s, true
		}
	}
	return FeedSource{}, false
}

// SourceByScheduleID finds the FeedSource linked to scheduleID, if any.
func (f *Feeds) SourceByScheduleID(scheduleID string) (FeedSource, bool) {
	sid := strings.TrimSpace(scheduleID)
	if sid == "" {
		return FeedSource{}, false
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	for _, s := range f.sources {
		if s.ScheduleID == sid {
			return s, true
		}
	}
	return FeedSource{}, false
}

// HasSourceForSchedule reports whether scheduleID is linked to a FeedSource.
func (f *Feeds) HasSourceForSchedule(scheduleID string) bool {
	_, ok := f.SourceByScheduleID(scheduleID)
	return ok
}

// SetSourceEnabled toggles a FeedSource and synchronizes its linked ScheduledTask's paused state.
func (f *Feeds) SetSourceEnabled(id string, enabled bool) (FeedSource, error) {
	f.mu.Lock()
	idx := -1
	for i := range f.sources {
		if f.sources[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		f.mu.Unlock()
		return FeedSource{}, errors.New("feed source not found")
	}
	f.sources[idx].Enabled = enabled
	f.sources[idx].UpdatedAt = f.data.Now()
	updated := f.sources[idx]
	err := f.saveLocked()
	f.mu.Unlock()
	if err != nil {
		return FeedSource{}, err
	}
	if updated.ScheduleID != "" && f.data != nil && f.data.Schedules != nil {
		_, _ = f.data.Schedules.SetPaused(updated.ScheduleID, !enabled)
	}
	f.data.changed("feed")
	return updated, nil
}

// DeleteSource removes a FeedSource and deletes its underlying ScheduledTask.
func (f *Feeds) DeleteSource(id string) error {
	f.mu.Lock()
	idx := -1
	var schedID string
	for i := range f.sources {
		if f.sources[i].ID == id {
			idx = i
			schedID = f.sources[i].ScheduleID
			break
		}
	}
	if idx < 0 {
		f.mu.Unlock()
		return errors.New("feed source not found")
	}
	f.sources = append(f.sources[:idx], f.sources[idx+1:]...)
	err := f.saveLocked()
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if schedID != "" && f.data != nil && f.data.Schedules != nil {
		_ = f.data.Schedules.Delete(schedID)
	}
	f.data.changed("feed")
	return nil
}

// AddPost appends a structured FeedPost to the top of the standalone 动态 stream.
func (f *Feeds) AddPost(in NewFeedPost) (FeedPost, error) {
	title := strings.TrimSpace(in.Title)
	overview := strings.TrimSpace(in.Overview)
	if title == "" && overview == "" {
		return FeedPost{}, errors.New("feed post title or overview is required")
	}
	if title == "" {
		title = truncateFeedRunes(overview, 48)
	}
	srcName := strings.TrimSpace(in.SourceName)
	if srcName == "" {
		srcName = "定时动态"
	}
	now := f.data.Now()
	post := FeedPost{
		ID:         NewID("fp"),
		SourceID:   strings.TrimSpace(in.SourceID),
		SourceName: srcName,
		ScheduleID: strings.TrimSpace(in.ScheduleID),
		Title:      title,
		Overview:   overview,
		URL:        strings.TrimSpace(in.URL),
		Images:     sanitizeFeedImages(in.Images),
		Tags:       slices.Clone(in.Tags),
		Read:       false,
		CreatedAt:  now,
	}

	f.mu.Lock()
	f.posts = append([]FeedPost{post}, f.posts...)
	if len(f.posts) > 200 {
		f.posts = f.posts[:200]
	}
	if post.SourceID != "" {
		for i := range f.sources {
			if f.sources[i].ID == post.SourceID {
				t := now
				f.sources[i].LastRunAt = &t
				f.sources[i].LastStatus = "ok"
				f.sources[i].UpdatedAt = now
				break
			}
		}
	}
	err := f.saveLocked()
	f.mu.Unlock()
	if err != nil {
		return FeedPost{}, err
	}
	f.data.changed("feed")
	return post, nil
}

var (
	feedURLRe   = regexp.MustCompile(`https?://[^\s)\]>'"` + "`" + `]+`)
	feedMDImgRe = regexp.MustCompile(`!\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
)

const maxFeedPostImages = 8

func isFeedImageExt(raw string) bool {
	u := strings.ToLower(strings.TrimSpace(raw))
	if q := strings.IndexAny(u, "?#"); q >= 0 {
		u = u[:q]
	}
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".webp", ".gif", ".avif"} {
		if strings.HasSuffix(u, ext) {
			return true
		}
	}
	return false
}

func sanitizeFeedImages(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		v = strings.TrimRight(v, ".,;，。；！")
		if v == "" {
			continue
		}
		lower := strings.ToLower(v)
		valid := strings.HasPrefix(lower, "https://") ||
			strings.HasPrefix(lower, "http://") ||
			strings.HasPrefix(lower, "data:image/") ||
			strings.HasPrefix(lower, "file://") ||
			isFeedImageExt(lower)
		if !valid || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
		if len(out) >= maxFeedPostImages {
			break
		}
	}
	return out
}

func extractFeedImagesAndArticleURL(body string) (images []string, articleURL string) {
	var rawImgs []string
	imgSet := map[string]bool{}
	for _, m := range feedMDImgRe.FindAllStringSubmatch(body, -1) {
		if len(m) > 1 {
			u := strings.TrimRight(strings.TrimSpace(m[1]), ".,;，。；！")
			if u != "" {
				rawImgs = append(rawImgs, u)
				imgSet[u] = true
			}
		}
	}
	var fallbackURL string
	for _, m := range feedURLRe.FindAllString(body, -1) {
		u := strings.TrimRight(strings.TrimSpace(m), ".,;，。；！")
		if u == "" {
			continue
		}
		if fallbackURL == "" {
			fallbackURL = u
		}
		if imgSet[u] || isFeedImageExt(u) {
			rawImgs = append(rawImgs, u)
			imgSet[u] = true
			continue
		}
		if articleURL == "" {
			articleURL = u
		}
	}
	if articleURL == "" {
		articleURL = fallbackURL
	}
	return sanitizeFeedImages(rawImgs), articleURL
}

// IngestScheduleOutput parses a completed ScheduledTask's output into one or
// more structured FeedPosts (extracting title, overview, images, and primary URL)
// and updates the linked FeedSource's LastRunAt.
func (f *Feeds) IngestScheduleOutput(sc ScheduledTask, rawBody string) []FeedPost {
	body := strings.TrimSpace(rawBody)
	if body == "" || strings.EqualFold(body, "NO_REPLY") {
		return nil
	}
	src, hasSrc := f.SourceByScheduleID(sc.ID)
	srcID := ""
	srcName := strings.TrimPrefix(strings.TrimSpace(sc.Title), "动态监控 · ")
	if hasSrc {
		srcID = src.ID
		srcName = src.Name
	}
	if srcName == "" {
		srcName = "定时动态"
	}

	images, firstURL := extractFeedImagesAndArticleURL(body)
	cleanedBody := strings.TrimSpace(feedMDImgRe.ReplaceAllString(body, ""))
	if cleanedBody == "" {
		cleanedBody = body
	}

	lines := strings.Split(cleanedBody, "\n")
	title := ""
	var rest []string
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		clean := strings.TrimLeft(t, "#-*0123456789.、 ")
		if title == "" && clean != "" {
			title = truncateFeedRunes(clean, 72)
			continue
		}
		rest = append(rest, t)
	}
	overview := strings.TrimSpace(strings.Join(rest, "\n"))
	if overview == "" {
		overview = cleanedBody
	}
	if title == "" {
		title = srcName + " · 最新巡检摘要"
	}

	post, err := f.AddPost(NewFeedPost{
		SourceID:   srcID,
		SourceName: srcName,
		ScheduleID: sc.ID,
		Title:      title,
		Overview:   overview,
		URL:        firstURL,
		Images:     images,
	})
	if err != nil {
		return nil
	}
	return []FeedPost{post}
}

// ListPosts returns FeedPosts filtered optionally by sourceID and unreadOnly,
// ordered newest-first.
func (f *Feeds) ListPosts(sourceID string, unreadOnly bool) []FeedPost {
	sid := strings.TrimSpace(sourceID)
	f.mu.RLock()
	out := make([]FeedPost, 0, len(f.posts))
	for _, p := range f.posts {
		if sid != "" && p.SourceID != sid {
			continue
		}
		if unreadOnly && p.Read {
			continue
		}
		p.Images = slices.Clone(p.Images)
		p.Tags = slices.Clone(p.Tags)
		out = append(out, p)
	}
	f.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// UnreadCount returns the number of unread FeedPosts.
func (f *Feeds) UnreadCount() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	n := 0
	for _, p := range f.posts {
		if !p.Read {
			n++
		}
	}
	return n
}

// MarkRead marks a single FeedPost as read.
func (f *Feeds) MarkRead(id string) {
	f.mu.Lock()
	changed := false
	for i := range f.posts {
		if f.posts[i].ID == id && !f.posts[i].Read {
			f.posts[i].Read = true
			changed = true
			break
		}
	}
	if changed {
		_ = f.saveLocked()
	}
	f.mu.Unlock()
	if changed {
		f.data.changed("feed")
	}
}

// MarkAllRead marks all FeedPosts as read.
func (f *Feeds) MarkAllRead() {
	f.mu.Lock()
	changed := false
	for i := range f.posts {
		if !f.posts[i].Read {
			f.posts[i].Read = true
			changed = true
		}
	}
	if changed {
		_ = f.saveLocked()
	}
	f.mu.Unlock()
	if changed {
		f.data.changed("feed")
	}
}

// DeletePost removes a single FeedPost.
func (f *Feeds) DeletePost(id string) {
	f.mu.Lock()
	idx := -1
	for i := range f.posts {
		if f.posts[i].ID == id {
			idx = i
			break
		}
	}
	if idx >= 0 {
		f.posts = append(f.posts[:idx], f.posts[idx+1:]...)
		_ = f.saveLocked()
	}
	f.mu.Unlock()
	if idx >= 0 {
		f.data.changed("feed")
	}
}

func truncateFeedRunes(s string, maxR int) string {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) <= maxR {
		return string(rs)
	}
	return string(rs[:maxR]) + "…"
}
