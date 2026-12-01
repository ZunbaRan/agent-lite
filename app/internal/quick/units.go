package quick

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

type unit struct {
	dim    string
	factor float64 // to the dimension's base unit
	name   string  // how the answer writes it
}

// units maps spellings to units. Bases: m, kg, l, m², m/s, byte; °C is
// handled apart.
var units = map[string]unit{}

func add(dim string, factor float64, name string, spellings ...string) {
	for _, s := range append(spellings, name) {
		units[strings.ToLower(s)] = unit{dim, factor, name}
	}
}

func init() {
	// length
	add("length", 0.001, "mm", "millimeter", "millimeters", "millimetre", "毫米")
	add("length", 0.01, "cm", "centimeter", "centimeters", "centimetre", "厘米")
	add("length", 1, "m", "meter", "meters", "metre", "metres", "米")
	add("length", 1000, "km", "kilometer", "kilometers", "kilometre", "公里", "千米")
	add("length", 0.0254, "in", "inch", "inches", "\"", "英寸")
	add("length", 0.3048, "ft", "foot", "feet", "'", "英尺")
	add("length", 0.9144, "yd", "yard", "yards", "码")
	add("length", 1609.344, "mi", "mile", "miles", "英里")
	add("length", 1852, "nmi", "nautical mile", "nautical miles", "海里")
	// weight
	add("weight", 0.001, "g", "gram", "grams", "克")
	add("weight", 1, "kg", "kilogram", "kilograms", "kilo", "kilos", "公斤", "千克")
	add("weight", 0.5, "斤", "jin")
	add("weight", 0.45359237, "lb", "lbs", "pound", "pounds", "磅")
	add("weight", 0.028349523125, "oz", "ounce", "ounces", "盎司")
	add("weight", 1000, "t", "tonne", "tonnes", "ton", "tons", "吨")
	// volume
	add("volume", 0.001, "ml", "milliliter", "milliliters", "millilitre", "毫升")
	add("volume", 1, "L", "l", "liter", "liters", "litre", "litres", "升")
	add("volume", 3.785411784, "gal", "gallon", "gallons", "加仑")
	add("volume", 0.0295735295625, "fl oz", "floz", "fluid ounce", "fluid ounces")
	add("volume", 0.2365882365, "cup", "cups", "杯")
	// area
	add("area", 1, "m²", "m2", "sqm", "square meter", "square meters", "平方米", "平米")
	add("area", 1e6, "km²", "km2", "square kilometer", "square kilometers", "平方公里")
	add("area", 0.09290304, "ft²", "ft2", "sqft", "square foot", "square feet", "平方英尺")
	add("area", 4046.8564224, "acre", "acres", "英亩")
	add("area", 10000, "ha", "hectare", "hectares", "公顷")
	add("area", 666.6666667, "亩", "mu")
	// speed
	add("speed", 1, "m/s", "mps")
	add("speed", 1/3.6, "km/h", "kph", "kmh", "公里每小时")
	add("speed", 0.44704, "mph", "mi/h")
	add("speed", 0.514444, "kn", "knot", "knots", "节")
	// data
	add("data", 1, "B", "byte", "bytes", "字节")
	add("data", 1e3, "KB", "kb", "kilobyte", "kilobytes")
	add("data", 1e6, "MB", "mb", "megabyte", "megabytes")
	add("data", 1e9, "GB", "gb", "gigabyte", "gigabytes")
	add("data", 1e12, "TB", "tb", "terabyte", "terabytes")
	add("data", 1024, "KiB", "kib")
	add("data", 1024*1024, "MiB", "mib")
	add("data", 1024*1024*1024, "GiB", "gib")
	add("data", 1024*1024*1024*1024, "TiB", "tib")
}

var temps = map[string]string{
	"c": "°C", "°c": "°C", "celsius": "°C", "摄氏度": "°C", "度": "°C",
	"f": "°F", "°f": "°F", "fahrenheit": "°F", "华氏度": "°F",
	"k": "K", "kelvin": "K",
}

var (
	reConvert = regexp.MustCompile(`(?i)^\s*(-?[\d.,]+)\s*([^\d\s][^\d]*?)\s+(?:in|to|into|as|=|换算成|等于多少|是多少|转|转成)\s*([^\d]+?)\s*$`)
	reConvZh  = regexp.MustCompile(`^\s*(-?[\d.,]+)\s*([^\d\s]+?)\s*(?:是|等于|换算成|转成|合)\s*多少\s*([^\d\s]+?)\s*$`)
	reTempOne = regexp.MustCompile(`(?i)^\s*(-?[\d.]+)\s*°?\s*(f|c|°f|°c|fahrenheit|celsius|华氏度|摄氏度)\s*$`)
)

func askUnit(q string, _ time.Time) (Answer, bool) {
	// "72F" alone converts to the other scale.
	if m := reTempOne.FindStringSubmatch(q); m != nil {
		v, err := parseNum(m[1])
		if err != nil {
			return Answer{}, false
		}
		from := temps[strings.ToLower(m[2])]
		to := "°C"
		if from == "°C" {
			to = "°F"
		}
		r := convertTemp(v, from, to)
		return Answer{Kind: Unit, Text: fmt.Sprintf("%s%s = %s%s", FormatNumber(v), from, FormatNumber(round(r, 1)), to), Copy: plainNumber(round(r, 1))}, true
	}
	m := reConvert.FindStringSubmatch(q)
	if m == nil {
		m = reConvZh.FindStringSubmatch(q)
	}
	if m == nil {
		return Answer{}, false
	}
	v, err := parseNum(m[1])
	if err != nil {
		return Answer{}, false
	}
	fromS, toS := strings.ToLower(strings.TrimSpace(m[2])), strings.ToLower(strings.TrimSpace(m[3]))
	if ft, ok := temps[fromS]; ok {
		if tt, ok := temps[toS]; ok {
			r := round(convertTemp(v, ft, tt), 2)
			return Answer{Kind: Unit, Text: fmt.Sprintf("%s%s = %s%s", FormatNumber(v), ft, FormatNumber(r), tt), Copy: plainNumber(r)}, true
		}
		return Answer{}, false
	}
	from, ok1 := units[fromS]
	to, ok2 := units[toS]
	if !ok1 || !ok2 || from.dim != to.dim {
		return Answer{}, false
	}
	r := v * from.factor / to.factor
	r = sig(r, 6)
	return Answer{Kind: Unit, Text: fmt.Sprintf("%s %s = %s %s", FormatNumber(v), from.name, FormatNumber(r), to.name), Copy: plainNumber(r)}, true
}

func convertTemp(v float64, from, to string) float64 {
	c := v
	switch from {
	case "°F":
		c = (v - 32) * 5 / 9
	case "K":
		c = v - 273.15
	}
	switch to {
	case "°F":
		return c*9/5 + 32
	case "K":
		return c + 273.15
	}
	return c
}

func round(v float64, places int) float64 {
	p := 1.0
	for range places {
		p *= 10
	}
	if v < 0 {
		return -float64(int64(-v*p+0.5)) / p
	}
	return float64(int64(v*p+0.5)) / p
}

// sig rounds to n significant digits.
func sig(v float64, n int) float64 {
	var r float64
	fmt.Sscanf(fmt.Sprintf("%.*g", n, v), "%g", &r)
	return r
}
