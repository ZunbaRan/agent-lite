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

func findCity(s string) (zone string, ok bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.TrimSuffix(s, " time")
	s = strings.TrimSuffix(s, "时间")
	z, ok := cities[s]
	return z, ok
}

var (
	// "3pm Tokyo in Beijing", "15:00 london to new york", "9am PST in Beijing"
	reZoneConv = regexp.MustCompile(`(?i)^\s*(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\s+([a-z .ãé]+?)\s+(?:in|to|=)\s+([a-z .ãé]+?)\s*$`)
	// "time in London", "London time", "now in Tokyo", "what time is it in Paris"
	reZoneNow = regexp.MustCompile(`(?i)^\s*(?:what\s+time\s+is\s+it\s+in|(?:the\s+)?time\s+in|now\s+in)\s+([a-z .ãé]+?)\s*$|^\s*([a-z .ãé]+?)\s+time(?:\s+now)?\s*$`)
	// "伦敦现在几点", "东京时间", "纽约几点了"
	reZoneNowZh = regexp.MustCompile(`^\s*(\p{Han}+?)(?:现在)?(?:几点了?|时间|的时间)\s*$`)
	// "东京下午3点是北京几点", "北京时间15点是伦敦几点"
	reZoneConvZh = regexp.MustCompile(`^\s*(\p{Han}+?)(?:时间)?\s*(上午|早上|中午|下午|晚上)?\s*(\d{1,2})\s*[点:：]\s*(半|(\d{1,2})分?)?\s*(?:是|等于|对应)?\s*(\p{Han}+?)(?:时间)?\s*(?:几点|什么时间|多少)\s*$`)
)

func askZone(q string, now time.Time) (Answer, bool) {
	if m := reZoneConv.FindStringSubmatch(q); m != nil {
		fromZ, ok1 := findCity(m[4])
		toZ, ok2 := findCity(m[5])
		if !ok1 || !ok2 {
			return Answer{}, false
		}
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
		return convertZone(h, min, fromZ, toZ, now)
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
		if (m[2] == "下午" || m[2] == "晚上") && h < 12 {
			h += 12
		}
		return convertZone(h, min, fromZ, toZ, now)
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
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return Answer{}, false
	}
	t := now.In(loc)
	day := ""
	if d := dayOffset(t, now); d != "" {
		day = " (" + d + ")"
	}
	return Answer{Kind: Zone, Text: fmt.Sprintf("%s in %s%s", t.Format("15:04 Mon"), cityName[zone], day), Copy: t.Format("15:04")}, true
}

func convertZone(h, min int, fromZ, toZ string, now time.Time) (Answer, bool) {
	if h > 23 || min > 59 {
		return Answer{}, false
	}
	from, err1 := time.LoadLocation(fromZ)
	to, err2 := time.LoadLocation(toZ)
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
		Text: fmt.Sprintf("%s %s = %s %s%s", src.Format("15:04"), cityName[fromZ], dst.Format("15:04"), cityName[toZ], day),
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
