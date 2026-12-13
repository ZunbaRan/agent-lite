package apps

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func startOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.In(a.Location()).Date()
	return ay == by && am == bm && ad == bd
}

// DayLabel writes a date relative to now: "today 16:00", "tomorrow",
// "yesterday", "Fri", "Nov 20", "Nov 20 2027".
func DayLabel(t time.Time, withTime bool, now time.Time) string {
	t = t.In(now.Location())
	ty, tm, td := t.Date()
	ny, nm, nd := now.Date()
	// Compute calendar-day delta in UTC midnight so 23h/25h DST transitions never skew days.
	days := int(time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC).Sub(time.Date(ny, nm, nd, 0, 0, 0, 0, time.UTC)) / (24 * time.Hour))
	var s string
	switch {
	case days == 0:
		s = "today"
	case days == 1:
		s = "tomorrow"
	case days == -1:
		s = "yesterday"
	case days > 1 && days < 7:
		s = t.Format("Mon")
	case t.Year() == now.Year():
		s = t.Format("Jan 2")
	default:
		s = t.Format("Jan 2 2006")
	}
	if withTime {
		s += " " + t.Format("15:04")
	}
	return s
}

// ParsedDate is a date or time found in text.
type ParsedDate struct {
	At      time.Time
	HasTime bool
	Rest    string // the text with the date phrase removed
}

var (
	reInRel     = regexp.MustCompile(`(?i)\bin\s+(\d+|an?|half an)\s*(min|mins|minutes?|m|hours?|hrs?|h|days?|d|weeks?|w)\b`)
	reZhRel     = regexp.MustCompile(`(\d+|半)\s*(分钟|小时|个小时|天|周)(以?后|之后)`)
	reClock     = regexp.MustCompile(`(?i)\b(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)\b|\b(?:at\s+)?([01]?\d|2[0-3]):([0-5]\d)\b`)
	reZhClock   = regexp.MustCompile(`(上午|早上|中午|下午|晚上|今晚)?\s*(\d{1,2})\s*[点:：]\s*(半|(\d{1,2})\s*分?)?`)
	reISO       = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	reMonthDay  = regexp.MustCompile(`(?i)\b(jan|feb|mar|apr|may|jun|jul|aug|sep|sept|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})\b`)
	reWeekday   = regexp.MustCompile(`(?i)\b(?:(next|this)\s+)?(mon|tue|tues|wed|thu|thur|thurs|fri|sat|sun)(?:day|nesday|rsday|urday|sday)?\b`)
	reZhWeekday = regexp.MustCompile(`(下|这|本)?(?:周|星期|礼拜)([一二三四五六日天])`)
	reDayWord   = regexp.MustCompile(`(?i)\b(today|tonight|tomorrow|tmr|tmrw)\b|(今天|今晚|明天|后天)`)
)

var monthNum = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "sept": 9, "oct": 10, "nov": 11, "dec": 12}
var weekdayNum = map[string]time.Weekday{"sun": 0, "mon": 1, "tue": 2, "tues": 2, "wed": 3, "thu": 4, "thur": 4, "thurs": 4, "fri": 5, "sat": 6}
var zhWeekday = map[string]time.Weekday{"一": 1, "二": 2, "三": 3, "四": 4, "五": 5, "六": 6, "日": 0, "天": 0}

// ParseDate finds a due date or time in text, in English or Chinese:
// "tomorrow 4pm", "in 2 hours", "周五", "下午4点半", "10分钟后", "Dec 25",
// "2026-12-01". It reports false when the text has none.
func ParseDate(text string, now time.Time) (ParsedDate, bool) {
	rest := text
	cut := func(loc []int) {
		rest = rest[:loc[0]] + " " + rest[loc[1]:]
	}

	// Relative offsets carry their own time.
	if m := reInRel.FindStringSubmatchIndex(rest); m != nil {
		nStr := strings.ToLower(rest[m[2]:m[3]])
		unit := strings.ToLower(rest[m[4]:m[5]])
		n := 1.0
		switch nStr {
		case "a", "an":
		case "half an":
			n = 0.5
		default:
			v, _ := strconv.Atoi(nStr)
			n = float64(v)
		}
		at := addUnit(now, n, unit)
		cut(m[:2])
		return ParsedDate{At: at, HasTime: !strings.HasPrefix(unit, "d") && !strings.HasPrefix(unit, "w"), Rest: clean(rest)}, true
	}
	if m := reZhRel.FindStringSubmatchIndex(rest); m != nil {
		nStr, unit := rest[m[2]:m[3]], rest[m[4]:m[5]]
		n := 0.5
		if nStr != "半" {
			v, _ := strconv.Atoi(nStr)
			n = float64(v)
		}
		u := map[string]string{"分钟": "min", "小时": "hour", "个小时": "hour", "天": "day", "周": "week"}[unit]
		at := addUnit(now, n, u)
		cut(m[:2])
		return ParsedDate{At: at, HasTime: u == "min" || u == "hour", Rest: clean(rest)}, true
	}

	day := startOfDay(now)
	found := false
	evening := false

	if m := reDayWord.FindStringSubmatchIndex(rest); m != nil {
		w := strings.ToLower(rest[m[0]:m[1]])
		switch w {
		case "tomorrow", "tmr", "tmrw", "明天":
			day = day.AddDate(0, 0, 1)
		case "后天":
			day = day.AddDate(0, 0, 2)
		case "tonight", "今晚":
			evening = true
		}
		found = true
		cut(m[:2])
	} else if m := reISO.FindStringSubmatchIndex(rest); m != nil {
		y, _ := strconv.Atoi(rest[m[2]:m[3]])
		mo, _ := strconv.Atoi(rest[m[4]:m[5]])
		d, _ := strconv.Atoi(rest[m[6]:m[7]])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			cand := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, now.Location())
			if cand.Year() == y && int(cand.Month()) == mo && cand.Day() == d {
				day = cand
				found = true
				cut(m[:2])
			}
		}
	} else if m := reMonthDay.FindStringSubmatchIndex(rest); m != nil {
		mo := monthNum[strings.ToLower(rest[m[2]:m[3]])]
		d, _ := strconv.Atoi(rest[m[4]:m[5]])
		if d >= 1 && d <= 31 {
			cand := time.Date(now.Year(), mo, d, 0, 0, 0, 0, now.Location())
			if cand.Month() == mo && cand.Day() == d {
				day = cand
				if day.Before(startOfDay(now)) {
					day = day.AddDate(1, 0, 0)
				}
				found = true
				cut(m[:2])
			}
		}
	} else if m := reWeekday.FindStringSubmatchIndex(rest); m != nil {
		next := m[2] >= 0 && strings.EqualFold(rest[m[2]:m[3]], "next")
		day = nextWeekday(now, weekdayNum[strings.ToLower(rest[m[4]:m[5]])], next)
		found = true
		cut(m[:2])
	} else if m := reZhWeekday.FindStringSubmatchIndex(rest); m != nil {
		next := m[2] >= 0 && rest[m[2]:m[3]] == "下"
		day = nextWeekday(now, zhWeekday[rest[m[4]:m[5]]], next)
		found = true
		cut(m[:2])
	}

	hasTime := false
	hour, minute := 0, 0
	if m := reClock.FindStringSubmatchIndex(rest); m != nil {
		if m[2] >= 0 { // 4pm, 4:30 pm
			hour, _ = strconv.Atoi(rest[m[2]:m[3]])
			if m[4] >= 0 {
				minute, _ = strconv.Atoi(rest[m[4]:m[5]])
			}
			pm := strings.EqualFold(rest[m[6]:m[7]], "pm")
			if hour == 12 {
				hour = 0
			}
			if pm {
				hour += 12
			}
		} else { // 16:00
			hour, _ = strconv.Atoi(rest[m[8]:m[9]])
			minute, _ = strconv.Atoi(rest[m[10]:m[11]])
		}
		if hour < 24 && minute < 60 {
			hasTime = true
			cut(m[:2])
		}
	} else if m := findZhClockMatch(rest); m != nil {
		hour, _ = strconv.Atoi(rest[m[4]:m[5]])
		if m[6] >= 0 {
			if rest[m[6]:m[7]] == "半" {
				minute = 30
			} else if m[8] >= 0 {
				minute, _ = strconv.Atoi(rest[m[8]:m[9]])
			}
		}
		part := ""
		if m[2] >= 0 {
			part = rest[m[2]:m[3]]
		}
		if (part == "晚上" || part == "今晚") && hour == 12 {
			hour = 0
		} else if (part == "下午" || part == "晚上" || part == "今晚" || evening) && hour < 12 {
			hour += 12
		}
		if part == "中午" && hour < 11 {
			hour += 12
		}
		if hour < 24 && minute < 60 {
			hasTime = true
			cut(m[:2])
		}
	}
	if evening && !hasTime {
		hour, hasTime = 20, true
	}
	if !found && !hasTime {
		return ParsedDate{}, false
	}
	at := day
	if hasTime {
		at = time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, now.Location())
		// A bare time already past today means tomorrow.
		if !found && at.Before(now) {
			at = at.AddDate(0, 0, 1)
		}
	}
	return ParsedDate{At: at, HasTime: hasTime, Rest: clean(rest)}, true
}

// findZhClockMatch finds the first Chinese clock phrase in s, skipping ordinal
// list markers like "第3点" / "共3点" that lack a time-of-day prefix.
func findZhClockMatch(s string) []int {
	for _, m := range reZhClock.FindAllStringSubmatchIndex(s, -1) {
		if m[2] < 0 && m[0] > 0 {
			prev, _ := utf8.DecodeLastRuneInString(s[:m[0]])
			if prev == '第' || prev == '共' || prev == '.' {
				continue
			}
		}
		return m
	}
	return nil
}

func addUnit(now time.Time, n float64, unit string) time.Time {
	switch {
	case strings.HasPrefix(unit, "m"):
		return now.Add(time.Duration(n * float64(time.Minute)))
	case strings.HasPrefix(unit, "h"):
		return now.Add(time.Duration(n * float64(time.Hour)))
	case strings.HasPrefix(unit, "d"):
		return startOfDay(now).AddDate(0, 0, int(n))
	default:
		return startOfDay(now).AddDate(0, 0, 7*int(n))
	}
}

// nextWeekday returns the next day that is wd, today excluded; with next,
// the one in the following week.
func nextWeekday(now time.Time, wd time.Weekday, next bool) time.Time {
	d := startOfDay(now)
	delta := (int(wd) - int(d.Weekday()) + 7) % 7
	if delta == 0 {
		delta = 7
	}
	if next && delta < 7 {
		// "next Friday" on a Monday means the Friday after this week's.
		monday := d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
		target := monday.AddDate(0, 0, 7+(int(wd)+6)%7)
		return target
	}
	return d.AddDate(0, 0, delta)
}

var reSpaces = regexp.MustCompile(`\s+`)

func clean(s string) string {
	s = reSpaces.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, " ,，;")
	for _, w := range []string{" by", " on", " due", " at", " before"} {
		s = strings.TrimSuffix(s, w)
	}
	return strings.TrimSpace(s)
}
