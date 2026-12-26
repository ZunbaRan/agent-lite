package apps

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"agentlite/internal/store"
)

// FeedCitation represents one verified reference or source URL cited in a FeedPost.
type FeedCitation struct {
	Title   string `json:"title,omitempty"`
	URL     string `json:"url"`
	Domain  string `json:"domain,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

// FeedSource defines one user-subscribed external or workspace monitoring source
// powering the standalone 「动态」 feature. Every FeedSource is backed by a
// dedicated recurring ScheduledTask (Category="monitor", DeliveryMode="feed")
// so enabling, pausing, updating, or deleting a source stays 1:1 synchronized
// with the underlying scheduled task engine.
type FeedSource struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Icon           string     `json:"icon,omitempty"`           // topic glyph, e.g. "📡", "⚖️", "📈", "🌐", "🔬", "🏛️", "🛡️", "🤖"
	Target         string     `json:"target"`                   // unified prompt: topics, questions, and/or reference URLs
	URLs           []string   `json:"urls,omitempty"`           // HTTP(S) URLs auto-extracted from Target
	SchedulePreset string     `json:"schedule_preset"`          // "workday_morning" | "daily_morning" | "daily_evening" | "every_2h" | "visual" | "custom"
	Frequency      string     `json:"frequency,omitempty"`      // "daily" | "weekdays" | "weekly" | "monthly" | "interval"
	TimeOfDay      string     `json:"time_of_day,omitempty"`    // "HH:MM", e.g. "08:30"
	Weekdays       []int      `json:"weekdays,omitempty"`       // 0=Sun..6=Sat when Frequency=="weekly"
	MonthDay       int        `json:"month_day,omitempty"`       // 1..28 when Frequency=="monthly"
	IntervalHours  int        `json:"interval_hours,omitempty"` // 2 | 4 | 6 | 12 when Frequency=="interval"
	ScheduleLabel  string     `json:"schedule_label"`           // human-readable cadence summary
	CronExpr       string     `json:"cron_expr,omitempty"`      // 5-field cron when preset uses cron
	IntervalSec    int        `json:"interval_sec,omitempty"`   // interval seconds when preset uses interval
	ScheduleID     string     `json:"schedule_id,omitempty"`    // linked ScheduledTask ID in Schedules
	Enabled        bool       `json:"enabled"`
	LastRunAt      *time.Time `json:"last_run_at,omitempty"`
	LastStatus     string     `json:"last_status,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// NewFeedSource is the input to Feeds.AddSource and Feeds.UpdateSource.
type NewFeedSource struct {
	Name           string
	Icon           string
	Target         string
	SchedulePreset string // "workday_morning" | "daily_morning" | "daily_evening" | "every_2h" | "visual"
	Frequency      string // "daily" | "weekdays" | "weekly" | "monthly" | "interval"
	TimeOfDay      string // "HH:MM"
	Weekdays       []int
	MonthDay       int
	IntervalHours  int
	CronExpr       string
	Interval       time.Duration
}

// FeedPost is one structured digest item produced by a scheduled monitoring task
// and displayed exclusively inside the standalone 「动态」 view (never mixed with Todos/Inbox).
type FeedPost struct {
	ID         string         `json:"id"`
	SourceID   string         `json:"source_id,omitempty"`
	SourceName string         `json:"source_name"`
	SourceIcon string         `json:"source_icon,omitempty"`
	ScheduleID string         `json:"schedule_id,omitempty"`
	Title      string         `json:"title"`
	Overview   string         `json:"overview"`
	Body       string         `json:"body,omitempty"`      // full Markdown article body
	Takeaways  []string       `json:"takeaways,omitempty"` // key bullet takeaways
	Sources    []FeedCitation `json:"sources,omitempty"`   // cited reference URLs
	URL        string         `json:"url,omitempty"`
	Images     []string       `json:"images,omitempty"`
	Tags       []string       `json:"tags,omitempty"`
	Read       bool           `json:"read"`
	Starred    bool           `json:"starred,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
}

// EffectiveBody returns the full Markdown Body if present, otherwise Overview.
func (p FeedPost) EffectiveBody() string {
	if strings.TrimSpace(p.Body) != "" {
		return p.Body
	}
	return p.Overview
}

// EstimatedReadMins estimates reading duration in minutes (minimum 1).
func (p FeedPost) EstimatedReadMins() int {
	text := p.EffectiveBody() + " " + p.Overview
	cjk, words, inWord := 0, 0, false
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			cjk++
			inWord = false
		} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if !inWord {
				words++
				inWord = true
			}
		} else {
			inWord = false
		}
	}
	mins := int(float64(words)/220.0 + float64(cjk)/400.0 + 0.5)
	if mins < 1 {
		return 1
	}
	return mins
}

// NewFeedPost is the input to Feeds.AddPost.
type NewFeedPost struct {
	SourceID   string
	SourceName string
	SourceIcon string
	ScheduleID string
	Title      string
	Overview   string
	Body       string
	Takeaways  []string
	Sources    []FeedCitation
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

// NormalizeFeedWeekdays returns deduplicated weekdays ordered Mon(1)..Sat(6), Sun(0).
func NormalizeFeedWeekdays(in []int) []int {
	order := []int{1, 2, 3, 4, 5, 6, 0}
	set := map[int]bool{}
	for _, d := range in {
		if d == 7 {
			d = 0
		}
		if d >= 0 && d <= 6 {
			set[d] = true
		}
	}
	if len(set) == 0 {
		return []int{1}
	}
	var out []int
	for _, d := range order {
		if set[d] {
			out = append(out, d)
		}
	}
	return out
}

func parseFeedHHMM(tod string) (int, int) {
	parts := strings.Split(strings.TrimSpace(tod), ":")
	if len(parts) != 2 {
		return 8, 30
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || h < 0 || h > 23 {
		h = 8
	}
	if err2 != nil || m < 0 || m > 59 {
		m = 30
	}
	return h, m
}

// CompileFeedVisualSchedule compiles a friendly visual schedule configuration
// (no raw cron or timezone fields exposed in UI) into underlying ScheduleKind,
// CronExpr/Interval, short badge label, and human summary sentence.
func CompileFeedVisualSchedule(freq, timeOfDay string, weekdays []int, monthDay, intervalHours int, zh bool) (ScheduleKind, string, time.Duration, string, string) {
	f := strings.ToLower(strings.TrimSpace(freq))
	if f == "interval" {
		h := intervalHours
		switch h {
		case 2, 4, 6, 12:
		default:
			h = 6
		}
		if zh {
			return ScheduleInterval, "", time.Duration(h) * time.Hour,
				fmt.Sprintf("每 %d 小时", h),
				fmt.Sprintf("每 %d 小时自动巡检并汇总更新", h)
		}
		return ScheduleInterval, "", time.Duration(h) * time.Hour,
			fmt.Sprintf("Every %dh", h),
			fmt.Sprintf("Checks automatically every %d hours", h)
	}

	hh, mm := parseFeedHHMM(timeOfDay)
	tStr := fmt.Sprintf("%02d:%02d", hh, mm)

	switch f {
	case "weekdays":
		cron := fmt.Sprintf("%d %d * * 1-5", mm, hh)
		if zh {
			return ScheduleCron, cron, 0, "工作日 " + tStr, "每个工作日（周一至周五）" + tStr + " 自动搜集更新"
		}
		return ScheduleCron, cron, 0, "Weekdays " + tStr, "Updates automatically on weekdays at " + tStr

	case "weekly":
		dows := NormalizeFeedWeekdays(weekdays)
		zhNames := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
		enNames := []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
		var labels []string
		for _, d := range dows {
			if zh {
				labels = append(labels, zhNames[d])
			} else {
				labels = append(labels, enNames[d])
			}
		}
		cronNums := slices.Clone(dows)
		sort.Ints(cronNums)
		parts := make([]string, len(cronNums))
		for i, d := range cronNums {
			parts[i] = strconv.Itoa(d)
		}
		cron := fmt.Sprintf("%d %d * * %s", mm, hh, strings.Join(parts, ","))
		if zh {
			joined := strings.Join(labels, "、")
			return ScheduleCron, cron, 0, "每" + joined + " " + tStr, "每" + joined + " " + tStr + " 自动搜集更新"
		}
		joined := strings.Join(labels, ", ")
		return ScheduleCron, cron, 0, "Weekly " + joined + " " + tStr, "Updates automatically every " + joined + " at " + tStr

	case "monthly":
		dom := monthDay
		if dom < 1 {
			dom = 1
		}
		if dom > 28 {
			dom = 28
		}
		cron := fmt.Sprintf("%d %d %d * *", mm, hh, dom)
		if zh {
			return ScheduleCron, cron, 0, fmt.Sprintf("每月 %d 日 %s", dom, tStr), fmt.Sprintf("每月 %d 日 %s 自动搜集更新", dom, tStr)
		}
		return ScheduleCron, cron, 0, fmt.Sprintf("Monthly day %d · %s", dom, tStr), fmt.Sprintf("Updates automatically on day %d of each month at %s", dom, tStr)

	default: // "daily"
		cron := fmt.Sprintf("%d %d * * *", mm, hh)
		if zh {
			return ScheduleCron, cron, 0, "每天 " + tStr, "每天 " + tStr + " 自动搜集更新"
		}
		return ScheduleCron, cron, 0, "Daily " + tStr, "Updates automatically every day at " + tStr
	}
}

// ParseFeedVisualSchedule reconstructs visual picker fields from any existing FeedSource
// (including legacy preset-based or cron-based sources).
func ParseFeedVisualSchedule(src FeedSource) (freq, timeOfDay string, weekdays []int, monthDay, intervalHours int) {
	freq = strings.ToLower(strings.TrimSpace(src.Frequency))
	timeOfDay = strings.TrimSpace(src.TimeOfDay)
	weekdays = NormalizeFeedWeekdays(src.Weekdays)
	monthDay = src.MonthDay
	if monthDay < 1 || monthDay > 28 {
		monthDay = 1
	}
	intervalHours = src.IntervalHours
	if intervalHours <= 0 {
		intervalHours = 6
	}
	if freq != "" {
		if timeOfDay == "" {
			timeOfDay = "08:30"
		}
		return freq, timeOfDay, weekdays, monthDay, intervalHours
	}
	switch strings.ToLower(strings.TrimSpace(src.SchedulePreset)) {
	case "daily_morning":
		return "daily", "09:00", []int{1}, 1, 6
	case "daily_evening":
		return "daily", "18:00", []int{1}, 1, 6
	case "every_2h":
		return "interval", "08:30", []int{1}, 1, 2
	case "workday_morning":
		return "weekdays", "08:30", []int{1, 2, 3, 4, 5}, 1, 6
	}
	if src.IntervalSec >= 3600 {
		h := src.IntervalSec / 3600
		switch h {
		case 2, 4, 6, 12:
			return "interval", "08:30", []int{1}, 1, h
		}
	}
	fields := strings.Fields(strings.TrimSpace(src.CronExpr))
	if len(fields) == 5 {
		m, errM := strconv.Atoi(fields[0])
		h, errH := strconv.Atoi(fields[1])
		if errM == nil && errH == nil && m >= 0 && m <= 59 && h >= 0 && h <= 23 {
			tod := fmt.Sprintf("%02d:%02d", h, m)
			if dom, errD := strconv.Atoi(fields[2]); errD == nil && dom >= 1 && dom <= 28 {
				return "monthly", tod, []int{1}, dom, 6
			}
			if fields[4] == "1-5" {
				return "weekdays", tod, []int{1, 2, 3, 4, 5}, 1, 6
			}
			if fields[4] != "*" {
				var dows []int
				for _, seg := range strings.Split(fields[4], ",") {
					if d, errW := strconv.Atoi(strings.TrimSpace(seg)); errW == nil {
						dows = append(dows, d)
					}
				}
				if len(dows) > 0 {
					return "weekly", tod, NormalizeFeedWeekdays(dows), 1, 6
				}
			}
			return "daily", tod, []int{1}, 1, 6
		}
	}
	return "weekdays", "08:30", []int{1, 2, 3, 4, 5}, 1, 6
}

// ExtractFeedTargetURLs pulls unique http/https reference URLs out of a unified prompt string.
func ExtractFeedTargetURLs(target string) []string {
	matches := feedURLRe.FindAllString(target, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range matches {
		u := strings.TrimRight(strings.TrimSpace(raw), ".,;:!?。，；：！？\"'>)]")
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

// ResolveFeedPreset resolves a friendly preset key into (ScheduleKind, CronExpr, Interval, HumanLabel).
func ResolveFeedPreset(preset, customCron string, customInterval time.Duration) (ScheduleKind, string, time.Duration, string) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "daily_morning":
		return ScheduleCron, "0 9 * * *", 0, "每天 09:00"
	case "daily_evening":
		return ScheduleCron, "0 18 * * *", 0, "每天 18:00"
	case "every_2h":
		return ScheduleInterval, "", 2 * time.Hour, "每 2 小时"
	case "custom":
		if customInterval > 0 {
			return ScheduleInterval, "", customInterval, fmt.Sprintf("每 %s", customInterval.Round(time.Minute))
		}
		expr := strings.TrimSpace(customCron)
		if expr == "" {
			expr = "30 8 * * 1-5"
		}
		return ScheduleCron, expr, 0, "Cron · " + expr
	default: // "workday_morning"
		return ScheduleCron, "30 8 * * 1-5", 0, "工作日 08:30"
	}
}

func buildFeedMonitorPrompt(name, target string) string {
	return fmt.Sprintf(
		"请巡检关注主题「%s」（关注内容与参考来源：%s）。\n"+
			"要求：\n"+
			"1. 检索该主题最新、有实质信息增量的进展、数据或公告；若无新变化请直接输出 NO_REPLY；\n"+
			"2. 若有新动态，请整理为一篇有证据支撑的结构化简报文章：\n"+
			"   - 第一行输出 `# 标题`；\n"+
			"   - 第二段用 2-3 句话写核心导语摘要；\n"+
			"   - 使用 `- 要点：...` 列出 2-4 条核心要点；\n"+
			"   - 正文使用清晰 Markdown 小标题展开事实细节，并用 `[来源标题](https://...)` 标注引用链接；若有关键配图或图表可附 `![配图](图片URL)`。",
		name, target,
	)
}

func resolveNewFeedSourceSchedule(in NewFeedSource) (preset, freq, tod string, weekdays []int, monthDay, intervalHours int, kind ScheduleKind, cronExpr string, interval time.Duration, label string) {
	freq = strings.ToLower(strings.TrimSpace(in.Frequency))
	preset = strings.TrimSpace(in.SchedulePreset)
	if freq != "" {
		if preset == "" {
			preset = "visual"
		}
		tod = strings.TrimSpace(in.TimeOfDay)
		if tod == "" {
			tod = "08:30"
		}
		weekdays = NormalizeFeedWeekdays(in.Weekdays)
		monthDay = in.MonthDay
		if monthDay < 1 || monthDay > 28 {
			monthDay = 1
		}
		intervalHours = in.IntervalHours
		if intervalHours <= 0 {
			intervalHours = 6
		}
		kind, cronExpr, interval, label, _ = CompileFeedVisualSchedule(freq, tod, weekdays, monthDay, intervalHours, true)
		return
	}
	if preset == "" {
		preset = "workday_morning"
	}
	kind, cronExpr, interval, label = ResolveFeedPreset(preset, in.CronExpr, in.Interval)
	tmp := FeedSource{SchedulePreset: preset, CronExpr: cronExpr, IntervalSec: int(interval.Seconds())}
	freq, tod, weekdays, monthDay, intervalHours = ParseFeedVisualSchedule(tmp)
	return
}

// AddSource creates a new FeedSource and automatically provisions its underlying
// recurring ScheduledTask (Category="monitor", DeliveryMode="feed").
func (f *Feeds) AddSource(in NewFeedSource) (FeedSource, error) {
	name := strings.TrimSpace(in.Name)
	target := strings.TrimSpace(in.Target)
	if name == "" && target != "" {
		cleaned := strings.TrimSpace(feedURLRe.ReplaceAllString(target, ""))
		if cleaned == "" {
			cleaned = target
		}
		name = truncateFeedRunes(cleaned, 32)
	}
	if name == "" {
		return FeedSource{}, errors.New("监控源名称不能为空")
	}
	if target == "" {
		target = name
	}
	icon := strings.TrimSpace(in.Icon)
	if icon == "" {
		icon = "📡"
	}
	preset, freq, tod, weekdays, monthDay, intervalHours, kind, cronExpr, interval, label := resolveNewFeedSourceSchedule(in)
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
		Icon:           icon,
		Target:         target,
		URLs:           ExtractFeedTargetURLs(target),
		SchedulePreset: preset,
		Frequency:      freq,
		TimeOfDay:      tod,
		Weekdays:       weekdays,
		MonthDay:       monthDay,
		IntervalHours:  intervalHours,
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

// UpdateSource edits an existing FeedSource and synchronizes its linked ScheduledTask.
func (f *Feeds) UpdateSource(id string, in NewFeedSource) (FeedSource, error) {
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
	cur := f.sources[idx]
	f.mu.Unlock()

	name := strings.TrimSpace(in.Name)
	target := strings.TrimSpace(in.Target)
	if name == "" && target != "" {
		cleaned := strings.TrimSpace(feedURLRe.ReplaceAllString(target, ""))
		if cleaned == "" {
			cleaned = target
		}
		name = truncateFeedRunes(cleaned, 32)
	}
	if name == "" {
		name = cur.Name
	}
	if target == "" {
		target = name
	}
	icon := strings.TrimSpace(in.Icon)
	if icon == "" {
		icon = cur.Icon
	}
	if icon == "" {
		icon = "📡"
	}
	preset, freq, tod, weekdays, monthDay, intervalHours, kind, cronExpr, interval, label := resolveNewFeedSourceSchedule(in)
	prompt := buildFeedMonitorPrompt(name, target)
	schedTitle := "动态监控 · " + name

	if cur.ScheduleID != "" && f.data != nil && f.data.Schedules != nil {
		_, _ = f.data.Schedules.Update(cur.ScheduleID, UpdateSchedule{
			Title:    &schedTitle,
			Kind:     &kind,
			CronExpr: &cronExpr,
			Interval: &interval,
			Prompt:   &prompt,
		})
	}

	now := f.data.Now()
	f.mu.Lock()
	for i := range f.sources {
		if f.sources[i].ID == id {
			f.sources[i].Name = name
			f.sources[i].Icon = icon
			f.sources[i].Target = target
			f.sources[i].URLs = ExtractFeedTargetURLs(target)
			f.sources[i].SchedulePreset = preset
			f.sources[i].Frequency = freq
			f.sources[i].TimeOfDay = tod
			f.sources[i].Weekdays = weekdays
			f.sources[i].MonthDay = monthDay
			f.sources[i].IntervalHours = intervalHours
			f.sources[i].ScheduleLabel = label
			f.sources[i].CronExpr = cronExpr
			f.sources[i].IntervalSec = int(interval.Seconds())
			f.sources[i].UpdatedAt = now
			cur = f.sources[i]
			break
		}
	}
	for i := range f.posts {
		if f.posts[i].SourceID == id {
			f.posts[i].SourceName = name
			f.posts[i].SourceIcon = icon
		}
	}
	err := f.saveLocked()
	f.mu.Unlock()
	if err != nil {
		return FeedSource{}, err
	}
	f.data.changed("feed")
	return cur, nil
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
	body := strings.TrimSpace(in.Body)
	if title == "" && overview == "" && body == "" {
		return FeedPost{}, errors.New("feed post title or overview is required")
	}
	if overview == "" && body != "" {
		overview = truncateFeedRunes(plainFeedSummary(body), 200)
	}
	if title == "" {
		title = truncateFeedRunes(overview, 48)
	}
	if body == "" {
		body = overview
	}
	srcName := strings.TrimSpace(in.SourceName)
	srcIcon := strings.TrimSpace(in.SourceIcon)
	if in.SourceID != "" {
		if src, ok := f.GetSource(in.SourceID); ok {
			if srcName == "" {
				srcName = src.Name
			}
			if srcIcon == "" {
				srcIcon = src.Icon
			}
		}
	}
	if srcName == "" {
		srcName = "定时动态"
	}
	if srcIcon == "" {
		srcIcon = "📡"
	}
	sources := sanitizeFeedCitations(in.Sources, in.URL)
	primaryURL := strings.TrimSpace(in.URL)
	if primaryURL == "" && len(sources) > 0 {
		primaryURL = sources[0].URL
	}
	now := f.data.Now()
	post := FeedPost{
		ID:         NewID("fp"),
		SourceID:   strings.TrimSpace(in.SourceID),
		SourceName: srcName,
		SourceIcon: srcIcon,
		ScheduleID: strings.TrimSpace(in.ScheduleID),
		Title:      title,
		Overview:   overview,
		Body:       body,
		Takeaways:  dedupNonEmptyFeedStrings(in.Takeaways, 6),
		Sources:    sources,
		URL:        primaryURL,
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
	feedURLRe    = regexp.MustCompile(`https?://[^\s)\]>'"` + "`" + `]+`)
	feedMDImgRe  = regexp.MustCompile(`!\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	feedMDLinkRe = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
)

func hostOfFeedURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func sanitizeFeedCitations(in []FeedCitation, primaryURL string) []FeedCitation {
	seen := map[string]bool{}
	var out []FeedCitation
	add := func(c FeedCitation) {
		u := strings.TrimRight(strings.TrimSpace(c.URL), ".,;，。；！")
		if u == "" || (!strings.HasPrefix(strings.ToLower(u), "http://") && !strings.HasPrefix(strings.ToLower(u), "https://")) || isFeedImageExt(u) {
			return
		}
		if seen[u] {
			return
		}
		seen[u] = true
		dom := strings.TrimSpace(c.Domain)
		if dom == "" {
			dom = hostOfFeedURL(u)
		}
		title := strings.TrimSpace(c.Title)
		if title == "" {
			title = dom
		}
		out = append(out, FeedCitation{
			Title:   title,
			URL:     u,
			Domain:  dom,
			Snippet: strings.TrimSpace(c.Snippet),
		})
	}
	for _, c := range in {
		add(c)
	}
	if primaryURL != "" {
		add(FeedCitation{URL: primaryURL})
	}
	return out
}

func dedupNonEmptyFeedStrings(in []string, limit int) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func plainFeedSummary(md string) string {
	cleaned := feedMDImgRe.ReplaceAllString(md, "")
	cleaned = feedMDLinkRe.ReplaceAllString(cleaned, "$1")
	var parts []string
	inCode := false
	for _, raw := range strings.Split(cleaned, "\n") {
		tr := strings.TrimSpace(raw)
		if strings.HasPrefix(tr, "```") {
			inCode = !inCode
			continue
		}
		if inCode || tr == "" || strings.HasPrefix(tr, "|") {
			continue
		}
		tr = strings.TrimLeft(tr, "#>-*+• ")
		tr = strings.ReplaceAll(tr, "**", "")
		tr = strings.ReplaceAll(tr, "`", "")
		if tr != "" {
			parts = append(parts, tr)
		}
		if len(strings.Join(parts, " ")) >= 220 {
			break
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func extractFeedCitationsFromBody(body string) []FeedCitation {
	var cites []FeedCitation
	for _, m := range feedMDLinkRe.FindAllStringSubmatch(body, -1) {
		if len(m) >= 3 {
			u := strings.TrimRight(strings.TrimSpace(m[2]), ".,;，。；！")
			if !isFeedImageExt(u) {
				cites = append(cites, FeedCitation{
					Title:  strings.TrimSpace(m[1]),
					URL:    u,
					Domain: hostOfFeedURL(u),
				})
			}
		}
	}
	for _, raw := range feedURLRe.FindAllString(body, -1) {
		u := strings.TrimRight(strings.TrimSpace(raw), ".,;，。；！")
		if !isFeedImageExt(u) {
			cites = append(cites, FeedCitation{URL: u, Domain: hostOfFeedURL(u)})
		}
	}
	return sanitizeFeedCitations(cites, "")
}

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
	srcIcon := "📡"
	srcName := strings.TrimPrefix(strings.TrimSpace(sc.Title), "动态监控 · ")
	if hasSrc {
		srcID = src.ID
		srcName = src.Name
		if src.Icon != "" {
			srcIcon = src.Icon
		}
	}
	if srcName == "" {
		srcName = "定时动态"
	}

	images, firstURL := extractFeedImagesAndArticleURL(body)
	citations := extractFeedCitationsFromBody(body)
	if firstURL == "" && len(citations) > 0 {
		firstURL = citations[0].URL
	}
	cleanedBody := strings.TrimSpace(feedMDImgRe.ReplaceAllString(body, ""))
	if cleanedBody == "" {
		cleanedBody = body
	}

	lines := strings.Split(cleanedBody, "\n")
	title := ""
	var rest []string
	var takeaways []string
	var leadParas []string
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			if title != "" {
				rest = append(rest, "")
			}
			continue
		}
		clean := strings.TrimLeft(t, "#-*0123456789.、 ")
		if title == "" && clean != "" {
			title = truncateFeedRunes(strings.ReplaceAll(clean, "**", ""), 72)
			continue
		}
		rest = append(rest, ln)
		if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "• ") {
			item := strings.TrimSpace(strings.TrimLeft(t, "-*• "))
			item = strings.TrimPrefix(item, "**要点**：")
			item = strings.TrimPrefix(item, "要点：")
			item = feedMDLinkRe.ReplaceAllString(item, "$1")
			if item != "" && len(takeaways) < 4 {
				takeaways = append(takeaways, truncateFeedRunes(strings.ReplaceAll(item, "**", ""), 140))
			}
		} else if !strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "|") && !strings.HasPrefix(t, "```") && len(leadParas) < 2 {
			p := feedMDLinkRe.ReplaceAllString(t, "$1")
			p = strings.ReplaceAll(p, "**", "")
			if p != "" {
				leadParas = append(leadParas, p)
			}
		}
	}
	mdBody := strings.TrimSpace(strings.Join(rest, "\n"))
	if mdBody == "" {
		mdBody = cleanedBody
	}
	overview := strings.TrimSpace(strings.Join(leadParas, " "))
	if overview == "" {
		overview = truncateFeedRunes(plainFeedSummary(mdBody), 220)
	} else {
		overview = truncateFeedRunes(overview, 220)
	}
	if title == "" {
		title = srcName + " · 最新巡检摘要"
	}

	post, err := f.AddPost(NewFeedPost{
		SourceID:   srcID,
		SourceName: srcName,
		SourceIcon: srcIcon,
		ScheduleID: sc.ID,
		Title:      title,
		Overview:   overview,
		Body:       mdBody,
		Takeaways:  takeaways,
		Sources:    citations,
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
		p.Takeaways = slices.Clone(p.Takeaways)
		p.Sources = slices.Clone(p.Sources)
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
	f.SetRead(id, true)
}

// SetRead sets the read/unread flag on a single FeedPost.
func (f *Feeds) SetRead(id string, read bool) {
	f.mu.Lock()
	changed := false
	for i := range f.posts {
		if f.posts[i].ID == id && f.posts[i].Read != read {
			f.posts[i].Read = read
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

// SetStarred sets the starred/favorited flag on a single FeedPost.
func (f *Feeds) SetStarred(id string, starred bool) {
	f.mu.Lock()
	changed := false
	for i := range f.posts {
		if f.posts[i].ID == id && f.posts[i].Starred != starred {
			f.posts[i].Starred = starred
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

// StarredCount returns the number of starred FeedPosts.
func (f *Feeds) StarredCount() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	n := 0
	for _, p := range f.posts {
		if p.Starred {
			n++
		}
	}
	return n
}

// GetPost returns one FeedPost by ID.
func (f *Feeds) GetPost(id string) (FeedPost, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	for _, p := range f.posts {
		if p.ID == id {
			p.Images = slices.Clone(p.Images)
			p.Tags = slices.Clone(p.Tags)
			p.Takeaways = slices.Clone(p.Takeaways)
			p.Sources = slices.Clone(p.Sources)
			return p, true
		}
	}
	return FeedPost{}, false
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
