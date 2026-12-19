package quick

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// cities maps names, in English and Chinese, to time zones.
var cities = map[string]string{}

type city struct {
	zone  string
	name  string
	names []string
}

var cityList = []city{
	{"Asia/Shanghai", "Beijing", []string{"beijing", "shanghai", "china", "cst", "北京", "上海", "中国", "深圳", "广州", "杭州", "成都"}},
	{"Asia/Hong_Kong", "Hong Kong", []string{"hong kong", "hk", "香港"}},
	{"Asia/Taipei", "Taipei", []string{"taipei", "台北"}},
	{"Asia/Tokyo", "Tokyo", []string{"tokyo", "japan", "jst", "东京", "日本"}},
	{"Asia/Seoul", "Seoul", []string{"seoul", "korea", "首尔", "韩国"}},
	{"Asia/Singapore", "Singapore", []string{"singapore", "新加坡"}},
	{"Asia/Bangkok", "Bangkok", []string{"bangkok", "曼谷"}},
	{"Asia/Kolkata", "India", []string{"india", "delhi", "mumbai", "bangalore", "ist", "印度", "新德里"}},
	{"Asia/Dubai", "Dubai", []string{"dubai", "迪拜"}},
	{"Europe/Moscow", "Moscow", []string{"moscow", "莫斯科"}},
	{"Europe/Berlin", "Berlin", []string{"berlin", "germany", "柏林", "德国"}},
	{"Europe/Paris", "Paris", []string{"paris", "france", "cet", "巴黎", "法国"}},
	{"Europe/London", "London", []string{"london", "uk", "gmt", "bst", "伦敦", "英国"}},
	{"UTC", "UTC", []string{"utc", "z"}},
	{"America/New_York", "New York", []string{"new york", "nyc", "ny", "boston", "est", "edt", "eastern", "纽约", "波士顿"}},
	{"America/Chicago", "Chicago", []string{"chicago", "cdt", "central", "芝加哥"}},
	{"America/Denver", "Denver", []string{"denver", "mountain", "丹佛"}},
	{"America/Los_Angeles", "San Francisco", []string{"san francisco", "sf", "los angeles", "la", "seattle", "pst", "pdt", "pacific", "旧金山", "洛杉矶", "西雅图", "硅谷"}},
	{"America/Toronto", "Toronto", []string{"toronto", "多伦多"}},
	{"America/Vancouver", "Vancouver", []string{"vancouver", "温哥华"}},
	{"America/Sao_Paulo", "São Paulo", []string{"sao paulo", "são paulo", "brazil", "圣保罗", "巴西"}},
	{"Australia/Sydney", "Sydney", []string{"sydney", "australia", "aest", "悉尼", "澳洲", "澳大利亚"}},
	{"Pacific/Auckland", "Auckland", []string{"auckland", "new zealand", "奥克兰", "新西兰"}},
}

var cityName = map[string]string{}

func init() {
	for _, c := range cityList {
		cityName[c.zone] = c.name
		for _, n := range append(c.names, strings.ToLower(c.name)) {
			cities[n] = c.zone
		}
	}
}

var (
	reFixedOffset = regexp.MustCompile(`(?i)^(?:utc|gmt)\s*([+-])\s*(\d{1,2})(?::?(\d{2}))?$`)
	reLeadISODate = regexp.MustCompile(`(?i)^\s*(?:convert\s+)?(\d{4}-\d{2}-\d{2})\s+`)
	reInlineOnISO = regexp.MustCompile(`(?i)\s+on\s+(\d{4}-\d{2}-\d{2})\b`)
	reLeadConvert = regexp.MustCompile(`(?i)^\s*convert\s+`)
	reParenNote   = regexp.MustCompile(`\s*[（(][^）)]*[）)]\s*`)
	reClockMath   = regexp.MustCompile(`(?i)^\s*(\d{1,2}):(\d{2})\s*([+-])\s*(\d+(?:\.\d+)?)\s*(h|hr|hrs|hour|hours|小时|m|min|mins|minute|minutes|分钟)\s*$`)
)

func loadZoneLocation(zone string) (*time.Location, error) {
	if m := reFixedOffset.FindStringSubmatch(strings.TrimSpace(zone)); m != nil {
		sign := 1
		if m[1] == "-" {
			sign = -1
		}
		hh, _ := strconv.Atoi(m[2])
		mm := 0
		if m[3] != "" {
			mm, _ = strconv.Atoi(m[3])
		}
		if hh <= 14 && mm < 60 {
			lbl := fmt.Sprintf("UTC%s%d", m[1], hh)
			if mm > 0 {
				lbl = fmt.Sprintf("UTC%s%02d:%02d", m[1], hh, mm)
			}
			return time.FixedZone(lbl, sign*(hh*3600+mm*60)), nil
		}
	}
	return time.LoadLocation(zone)
}

func findCity(s string) (zone string, ok bool) {
	orig := strings.TrimSpace(reParenNote.ReplaceAllString(s, " "))
	orig = strings.Join(strings.Fields(orig), " ")
	low := strings.ToLower(orig)
	low = strings.TrimSuffix(low, " time")
	low = strings.TrimSuffix(low, "时间")
	if z, ok := cities[low]; ok {
		return z, true
	}
	if reFixedOffset.MatchString(orig) {
		return strings.ToUpper(strings.ReplaceAll(orig, " ", "")), true
	}
	// Strip trailing inline UTC/GMT annotation like "Beijing UTC+8" -> "Beijing".
	if idx := strings.Index(low, " utc"); idx > 0 {
		if z, ok := findCity(orig[:idx]); ok {
			return z, true
		}
	}
	if idx := strings.Index(low, " gmt"); idx > 0 {
		if z, ok := findCity(orig[:idx]); ok {
			return z, true
		}
	}
	// Accept canonical IANA time zone IDs directly (e.g. "Asia/Tokyo", "America/New_York").
	if strings.Contains(orig, "/") {
		if _, err := time.LoadLocation(orig); err == nil {
			return orig, true
		}
	}
	return "", false
}

func zoneDisplayName(zone string) string {
	if n, ok := cityName[zone]; ok && n != "" {
		return n
	}
	if i := strings.LastIndexByte(zone, '/'); i >= 0 && i+1 < len(zone) {
		return strings.ReplaceAll(zone[i+1:], "_", " ")
	}
	return zone
}

var (
	// "3pm Tokyo in Beijing", "15:00 london to new york", "09:30 EST (UTC-5) to Beijing UTC+8 and Tokyo UTC+9"
	reZoneConv = regexp.MustCompile(`(?i)^\s*(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\s+(.+?)\s+(?:in|to|=)\s+(.+?)\s*$`)
	// "time difference between Asia/Shanghai and Asia/Tokyo in hours"
	reZoneDiff = regexp.MustCompile(`(?i)^\s*(?:current\s+)?time\s+diff(?:erence)?\s+(?:between\s+)?([a-z0-9_/. ãé-]+?)\s+(?:and|vs\.?|to)\s+([a-z0-9_/. ãé-]+?)(?:\s+in\s+hours?)?\s*$`)
	// "TIME Tokyo in Beijing" (current time in city A compared with city B)
	reZoneRel = regexp.MustCompile(`(?i)^\s*time\s+([a-z0-9_/. ãé-]+?)\s+(?:in|to|vs\.?)\s+([a-z0-9_/. ãé-]+?)\s*$`)
	// "东京比北京快几小时", "东京时间比北京时间快几小时（Asia/Tokyo vs Asia/Shanghai）", "北京和东京时差"
	reZoneDiffZh = regexp.MustCompile(`^\s*(\p{Han}+?)(?:时间)?(?:比|和|与)(\p{Han}+?)(?:时间)?(?:快几小时|慢几小时|快多少|慢多少|时差多少?|相差几小时|差几小时)(?:[（(][^）)]*[）)])?\s*$`)
	// "time in London", "London time", "now in Tokyo", "what time is it in Paris"
	reZoneNow = regexp.MustCompile(`(?i)^\s*(?:what\s+time\s+is\s+it\s+in|(?:the\s+)?time\s+in|now\s+in)\s+([a-z0-9_/. ãé-]+?)\s*$|^\s*([a-z0-9_/. ãé-]+?)\s+time(?:\s+now)?\s*$`)
	// "伦敦现在几点", "东京时间", "纽约几点了"
	reZoneNowZh = regexp.MustCompile(`^\s*(\p{Han}+?)(?:现在)?(?:几点了?|时间|的时间)\s*$`)
	// "东京下午3点是北京几点", "北京时间15点是伦敦几点"
	reZoneConvZh = regexp.MustCompile(`^\s*(\p{Han}+?)(?:时间)?\s*(上午|早上|中午|下午|晚上)?\s*(\d{1,2})\s*[点:：]\s*(半|(\d{1,2})分?)?\s*(?:是|等于|对应)?\s*(\p{Han}+?)(?:时间)?\s*(?:几点|什么时间|多少)\s*$`)
)

func askZone(q string, now time.Time) (Answer, bool) {
	if m := reClockMath.FindStringSubmatch(q); m != nil {
		hh, _ := strconv.Atoi(m[1])
		mm, _ := strconv.Atoi(m[2])
		if hh <= 23 && mm <= 59 {
			delta, err := strconv.ParseFloat(m[4], 64)
			if err == nil {
				unit := strings.ToLower(m[5])
				mins := int(delta*60 + 0.5)
				if strings.HasPrefix(unit, "m") || unit == "分钟" {
					mins = int(delta + 0.5)
				}
				if m[3] == "-" {
					mins = -mins
				}
				base := time.Date(2000, 1, 10, hh, mm, 0, 0, time.UTC)
				res := base.Add(time.Duration(mins) * time.Minute)
				dayDiff := int(res.Sub(time.Date(2000, 1, 10, 0, 0, 0, 0, time.UTC)).Hours()/24)
				if res.Day() < 10 {
					dayDiff = res.Day() - 10
				} else {
					dayDiff = res.Day() - 10
				}
				suffix := ""
				if dayDiff > 0 {
					suffix = fmt.Sprintf(" (+%dd)", dayDiff)
				} else if dayDiff < 0 {
					suffix = fmt.Sprintf(" (%dd)", dayDiff)
				}
				out := res.Format("15:04") + suffix
				return Answer{Kind: Zone, Text: out, Copy: res.Format("15:04")}, true
			}
		}
	}
	qClean := reLeadConvert.ReplaceAllString(q, "")
	if dm := reLeadISODate.FindStringSubmatch(qClean); dm != nil {
		if parsedDay, err := time.ParseInLocation("2006-01-02", dm[1], now.Location()); err == nil {
			now = time.Date(parsedDay.Year(), parsedDay.Month(), parsedDay.Day(), 12, 0, 0, 0, now.Location())
			qClean = strings.TrimSpace(qClean[len(dm[0]):])
		}
	} else if dm := reInlineOnISO.FindStringSubmatch(qClean); dm != nil {
		if parsedDay, err := time.ParseInLocation("2006-01-02", dm[1], now.Location()); err == nil {
			now = time.Date(parsedDay.Year(), parsedDay.Month(), parsedDay.Day(), 12, 0, 0, 0, now.Location())
			qClean = strings.TrimSpace(reInlineOnISO.ReplaceAllString(qClean, " "))
		}
	}
	if m := reZoneConv.FindStringSubmatch(qClean); m != nil {
		fromZ, ok1 := findCity(m[4])
		if ok1 {
			h, _ := strconv.Atoi(m[1])
			min := 0
			if m[2] != "" {
				min, _ = strconv.Atoi(m[2])
			}
			switch strings.ToLower(m[3]) {
			case "pm":
				if h < 12 {
					h += 12
				}
			case "am":
				if h == 12 {
					h = 0
				}
			}
			if toZ, ok2 := findCity(m[5]); ok2 {
				return convertZone(h, min, fromZ, toZ, now)
			}
			// Multi-target conversion: e.g. "to Beijing UTC+8 and Tokyo UTC+9"
			if strings.Contains(strings.ToLower(m[5]), " and ") {
				rawTargets := regexp.MustCompile(`(?i)\s+and\s+`).Split(m[5], -1)
				if len(rawTargets) >= 2 && len(rawTargets) <= 5 {
					var texts, copies []string
					allOK := true
					for _, rt := range rawTargets {
						tz, okT := findCity(rt)
						if !okT {
							allOK = false
							break
						}
						ans, okC := convertZone(h, min, fromZ, tz, now)
						if !okC {
							allOK = false
							break
						}
						texts = append(texts, ans.Text)
						copies = append(copies, ans.Copy)
					}
					if allOK {
						return Answer{Kind: Zone, Text: strings.Join(texts, "; "), Copy: strings.Join(copies, "; ")}, true
					}
				}
			}
		}
	}
	if m := reZoneConvZh.FindStringSubmatch(q); m != nil {
		fromZ, ok1 := findCity(m[1])
		toZ, ok2 := findCity(m[6])
		if !ok1 || !ok2 {
			return Answer{}, false
		}
		h, _ := strconv.Atoi(m[3])
		min := 0
		if m[4] == "半" {
			min = 30
		} else if m[5] != "" {
			min, _ = strconv.Atoi(m[5])
		}
		if m[2] == "晚上" && h == 12 {
			h = 0
		} else if (m[2] == "下午" || m[2] == "晚上") && h < 12 {
			h += 12
		}
		return convertZone(h, min, fromZ, toZ, now)
	}
	if m := reZoneDiff.FindStringSubmatch(q); m != nil {
		z1, ok1 := findCity(m[1])
		z2, ok2 := findCity(m[2])
		if ok1 && ok2 {
			return diffZones(z1, z2, now)
		}
	}
	if m := reZoneRel.FindStringSubmatch(q); m != nil {
		z1, ok1 := findCity(m[1])
		z2, ok2 := findCity(m[2])
		if ok1 && ok2 {
			return diffZones(z1, z2, now)
		}
	}
	if m := reZoneDiffZh.FindStringSubmatch(q); m != nil {
		z1, ok1 := findCity(m[1])
		z2, ok2 := findCity(m[2])
		if ok1 && ok2 {
			return diffZones(z1, z2, now)
		}
	}
	if m := reZoneNow.FindStringSubmatch(q); m != nil {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if z, ok := findCity(name); ok {
			return nowIn(z, now)
		}
	}
	if m := reZoneNowZh.FindStringSubmatch(q); m != nil {
		if z, ok := findCity(m[1]); ok {
			return nowIn(z, now)
		}
	}
	return Answer{}, false
}

func nowIn(zone string, now time.Time) (Answer, bool) {
	loc, err := loadZoneLocation(zone)
	if err != nil {
		return Answer{}, false
	}
	t := now.In(loc)
	day := ""
	if d := dayOffset(t, now); d != "" {
		day = " (" + d + ")"
	}
	return Answer{Kind: Zone, Text: fmt.Sprintf("%s in %s%s", t.Format("15:04 Mon"), zoneDisplayName(zone), day), Copy: t.Format("15:04")}, true
}

func diffZones(zoneA, zoneB string, now time.Time) (Answer, bool) {
	locA, err1 := loadZoneLocation(zoneA)
	locB, err2 := loadZoneLocation(zoneB)
	if err1 != nil || err2 != nil {
		return Answer{}, false
	}
	_, offA := now.In(locA).Zone()
	_, offB := now.In(locB).Zone()
	diffH := float64(offA-offB) / 3600.0
	nameA, nameB := zoneDisplayName(zoneA), zoneDisplayName(zoneB)
	var txt, cp string
	switch {
	case diffH == 0:
		txt = fmt.Sprintf("%s and %s have the same time (0h difference)", nameA, nameB)
		cp = "0h"
	case diffH > 0:
		hStr := FormatNumber(diffH)
		txt = fmt.Sprintf("%s is %sh ahead of %s", nameA, hStr, nameB)
		cp = "+" + hStr + "h"
	default:
		hStr := FormatNumber(-diffH)
		txt = fmt.Sprintf("%s is %sh behind %s", nameA, hStr, nameB)
		cp = "-" + hStr + "h"
	}
	return Answer{Kind: Zone, Text: txt, Copy: cp}, true
}

func convertZone(h, min int, fromZ, toZ string, now time.Time) (Answer, bool) {
	if h > 23 || min > 59 {
		return Answer{}, false
	}
	from, err1 := loadZoneLocation(fromZ)
	to, err2 := loadZoneLocation(toZ)
	if err1 != nil || err2 != nil {
		return Answer{}, false
	}
	n := now.In(from)
	src := time.Date(n.Year(), n.Month(), n.Day(), h, min, 0, 0, from)
	dst := src.In(to)
	day := ""
	if d := dayOffset(dst, src); d != "" {
		day = " (" + d + ")"
	}
	return Answer{Kind: Zone,
		Text: fmt.Sprintf("%s %s = %s %s%s", src.Format("15:04"), zoneDisplayName(fromZ), dst.Format("15:04"), zoneDisplayName(toZ), day),
		Copy: dst.Format("15:04")}, true
}

// dayOffset says "next day" or "previous day" when t's calendar date in its
// own zone differs from ref's in ref's zone.
func dayOffset(t, ref time.Time) string {
	ty, tm, td := t.Date()
	ry, rm, rd := ref.Date()
	a := time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC)
	b := time.Date(ry, rm, rd, 0, 0, 0, 0, time.UTC)
	switch {
	case a.After(b):
		return "next day"
	case a.Before(b):
		return "previous day"
	}
	return ""
}
