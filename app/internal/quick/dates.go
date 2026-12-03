package quick

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var monthNames = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "sept": 9, "oct": 10, "nov": 11, "dec": 12}

var (
	reDaysUntilFrom = regexp.MustCompile(`(?i)^\s*(?:how\s+many\s+)?days?\s+(?:until|till|to|before)\s+(.+?)\s+from\s+(.+?)\s*$`)
	reDaysBetween   = regexp.MustCompile(`(?i)^\s*(?:how\s+many\s+)?days?\s+(?:between|from)\s+(.+?)\s+(?:and|to|until)\s+(.+?)\s*$`)
	reDaysUntil     = regexp.MustCompile(`(?i)^\s*(?:how\s+many\s+)?days?\s+(?:until|till|to|before)\s+(.+?)\s*$`)
	reDaysSince = regexp.MustCompile(`(?i)^\s*(?:how\s+many\s+)?days?\s+since\s+(.+?)\s*$`)
	reZhUntil   = regexp.MustCompile(`^\s*(?:距离?|离)?\s*(.+?)\s*还有(?:多少|几)天\s*$`)
	reOffset    = regexp.MustCompile(`(?i)^\s*(today|now|tomorrow|yesterday|今天|明天|昨天|\d{4}-\d{1,2}-\d{1,2}|[a-z]{3,9}\.?\s+\d{1,2}(?:,?\s+\d{4})?)\s*([+\-])\s*(\d+)\s*(days?|d|weeks?|w|months?|天|周|个月)\s*$`)
	reFromToday = regexp.MustCompile(`(?i)^\s*(\d+)\s*(days?|weeks?|months?)\s+(from\s+(?:today|now)|ago|later)\s*$`)
	reZhLater   = regexp.MustCompile(`^\s*(\d+)\s*(天|周|个月)(后|以后|之后|前|以前|之前)(?:是(?:几号|哪天|星期几))?\s*$`)
	reWhatDay   = regexp.MustCompile(`(?i)^\s*(?:what\s+day\s+(?:is|was|will\s+be)\s+)(.+?)\s*$`)
	reZhWhatDay = regexp.MustCompile(`^\s*(.+?)\s*是(?:星期几|周几|礼拜几)\s*$`)
	reISODate   = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})$`)
	reNamedDate = regexp.MustCompile(`(?i)^([a-z]{3,9})\.?\s+(\d{1,2})(?:,?\s+(\d{4}))?$`)
	reZhDate    = regexp.MustCompile(`^(?:(\d{4})年)?(\d{1,2})月(\d{1,2})[日号]?$`)
)

var holidays = map[string][2]int{
	"christmas": {12, 25}, "圣诞节": {12, 25}, "圣诞": {12, 25},
	"new year": {1, 1}, "new year's day": {1, 1}, "元旦": {1, 1},
	"valentine's day": {2, 14}, "情人节": {2, 14},
	"halloween": {10, 31},
	"国庆":        {10, 1}, "国庆节": {10, 1}, "劳动节": {5, 1}, "五一": {5, 1},
}

func parseDay(s string, now time.Time) (time.Time, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch s {
	case "today", "now", "今天":
		return today, true
	case "tomorrow", "明天":
		return today.AddDate(0, 0, 1), true
	case "yesterday", "昨天":
		return today.AddDate(0, 0, -1), true
	}
	if h, ok := holidays[s]; ok {
		d := time.Date(now.Year(), time.Month(h[0]), h[1], 0, 0, 0, 0, now.Location())
		if d.Before(today) {
			d = d.AddDate(1, 0, 0)
		}
		return d, true
	}
	if m := reISODate.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		return valid(y, mo, d, now)
	}
	if m := reZhDate.FindStringSubmatch(s); m != nil {
		y := now.Year()
		if m[1] != "" {
			y, _ = strconv.Atoi(m[1])
		}
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		t, ok := valid(y, mo, d, now)
		if ok && m[1] == "" && t.Before(today) {
			t = t.AddDate(1, 0, 0)
		}
		return t, ok
	}
	if m := reNamedDate.FindStringSubmatch(s); m != nil {
		mo, ok := monthNames[m[1][:min(len(m[1]), 3)]]
		if !ok {
			if mo2, ok2 := monthNames[m[1]]; ok2 {
				mo, ok = mo2, true
			}
		}
		if !ok {
			return time.Time{}, false
		}
		d, _ := strconv.Atoi(m[2])
		y := now.Year()
		if m[3] != "" {
			y, _ = strconv.Atoi(m[3])
		}
		t, ok := valid(y, int(mo), d, now)
		if ok && m[3] == "" && t.Before(today) {
			t = t.AddDate(1, 0, 0)
		}
		return t, ok
	}
	return time.Time{}, false
}

func valid(y, mo, d int, now time.Time) (time.Time, bool) {
	t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, now.Location())
	if t.Month() != time.Month(mo) || t.Day() != d {
		return time.Time{}, false
	}
	return t, true
}

func daysBetween(a, b time.Time) int {
	ua := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	ub := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int(ub.Sub(ua).Hours() / 24)
}

func dateText(t time.Time) string { return t.Format("Mon, Jan 2 2006") }

func plural(n int, w string) string {
	if n == 1 || n == -1 {
		return fmt.Sprintf("%d %s", n, w)
	}
	return fmt.Sprintf("%d %ss", n, w)
}

func askDate(q string, now time.Time) (Answer, bool) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if m := reDaysUntilFrom.FindStringSubmatch(q); m != nil {
		to, ok1 := parseDay(m[1], now)
		from, ok2 := parseDay(m[2], now)
		if ok1 && ok2 {
			n := daysBetween(from, to)
			return Answer{Kind: Date, Text: fmt.Sprintf("%s until %s", plural(n, "day"), dateText(to)), Copy: strconv.Itoa(n)}, true
		}
	}
	if m := reDaysBetween.FindStringSubmatch(q); m != nil {
		from, ok1 := parseDay(m[1], now)
		to, ok2 := parseDay(m[2], now)
		if ok1 && ok2 {
			n := daysBetween(from, to)
			return Answer{Kind: Date, Text: fmt.Sprintf("%s between %s and %s", plural(n, "day"), dateText(from), dateText(to)), Copy: strconv.Itoa(n)}, true
		}
	}
	if m := reDaysUntil.FindStringSubmatch(q); m != nil {
		if d, ok := parseDay(m[1], now); ok {
			n := daysBetween(today, d)
			return Answer{Kind: Date, Text: fmt.Sprintf("%s until %s", plural(n, "day"), dateText(d)), Copy: strconv.Itoa(n)}, true
		}
	}
	if m := reZhUntil.FindStringSubmatch(q); m != nil {
		if d, ok := parseDay(m[1], now); ok {
			n := daysBetween(today, d)
			return Answer{Kind: Date, Text: fmt.Sprintf("还有 %d 天（%s）", n, d.Format("2006-01-02 Mon")), Copy: strconv.Itoa(n)}, true
		}
	}
	if m := reDaysSince.FindStringSubmatch(q); m != nil {
		if d, ok := parseDay(m[1], now); ok {
			if d.After(today) {
				d = d.AddDate(-1, 0, 0)
			}
			n := daysBetween(d, today)
			return Answer{Kind: Date, Text: fmt.Sprintf("%s since %s", plural(n, "day"), dateText(d)), Copy: strconv.Itoa(n)}, true
		}
	}
	if m := reOffset.FindStringSubmatch(q); m != nil {
		base, ok := parseDay(m[1], now)
		if !ok {
			return Answer{}, false
		}
		n, _ := strconv.Atoi(m[3])
		if m[2] == "-" {
			n = -n
		}
		d := shift(base, n, m[4])
		return Answer{Kind: Date, Text: dateText(d), Copy: d.Format("2006-01-02")}, true
	}
	if m := reFromToday.FindStringSubmatch(q); m != nil {
		n, _ := strconv.Atoi(m[1])
		if strings.EqualFold(m[3], "ago") {
			n = -n
		}
		d := shift(today, n, m[2])
		return Answer{Kind: Date, Text: dateText(d), Copy: d.Format("2006-01-02")}, true
	}
	if m := reZhLater.FindStringSubmatch(q); m != nil {
		n, _ := strconv.Atoi(m[1])
		if strings.HasSuffix(m[3], "前") {
			n = -n
		}
		d := shift(today, n, m[2])
		return Answer{Kind: Date, Text: d.Format("2006-01-02 Mon"), Copy: d.Format("2006-01-02")}, true
	}
	if m := reWhatDay.FindStringSubmatch(q); m != nil {
		if d, ok := parseDay(m[1], now); ok {
			return Answer{Kind: Date, Text: dateText(d), Copy: d.Format("Monday")}, true
		}
	}
	if m := reZhWhatDay.FindStringSubmatch(q); m != nil {
		if d, ok := parseDay(m[1], now); ok {
			zh := []string{"星期日", "星期一", "星期二", "星期三", "星期四", "星期五", "星期六"}[d.Weekday()]
			return Answer{Kind: Date, Text: d.Format("2006-01-02") + " " + zh, Copy: zh}, true
		}
	}
	return Answer{}, false
}

func shift(t time.Time, n int, unit string) time.Time {
	u := strings.ToLower(unit)
	switch {
	case strings.HasPrefix(u, "w") || u == "周":
		return t.AddDate(0, 0, 7*n)
	case strings.HasPrefix(u, "mo") || u == "个月":
		return t.AddDate(0, n, 0)
	}
	return t.AddDate(0, 0, n)
}
