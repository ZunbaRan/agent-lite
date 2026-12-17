package formats

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

type CellKind string

const (
	KindString         CellKind = "string"
	KindNumber         CellKind = "number"
	KindBool           CellKind = "bool"
	KindDate           CellKind = "date"
	KindError          CellKind = "error"
	KindFormula        CellKind = "formula"
	KindFormulaMissing CellKind = "formula-missing"
	KindEmpty          CellKind = "empty"
)

type Cell struct {
	Raw, Display, Formula string
	Kind                  CellKind
	StyleID               int
	HasCached             bool
}
type CellStyle struct {
	NumFmtID       int
	Format         string
	Bold           bool
	FillHex, Align string
}

// Coordinates are one-based, inclusive.
type MergeRange struct{ StartRow, StartCol, EndRow, EndCol int }

var builtins = map[int]string{
	0: "General", 1: "0", 2: "0.00", 3: "#,##0", 4: "#,##0.00",
	5: "$#,##0;($#,##0)", 6: "$#,##0;($#,##0)", 7: "$#,##0.00;($#,##0.00)", 8: "$#,##0.00;($#,##0.00)",
	9: "0%", 10: "0.00%", 11: "0.00E+00",
	14: "m/d/yy", 15: "d-mmm-yy", 16: "d-mmm", 17: "mmm-yy",
	18: "h:mm AM/PM", 19: "h:mm:ss AM/PM", 20: "h:mm", 21: "h:mm:ss", 22: "m/d/yy h:mm",
	37: "#,##0;(#,##0)", 38: "#,##0;(#,##0)", 39: "#,##0.00;(#,##0.00)", 40: "#,##0.00;(#,##0.00)",
	41: "#,##0;(#,##0)", 42: "$#,##0;($#,##0)", 43: "#,##0.00;(#,##0.00)", 44: "$#,##0.00;($#,##0.00)",
	45: "mm:ss", 46: "[h]:mm:ss", 49: "@",
}

func (a *archive) styles() ([]CellStyle, error) {
	if a.files["xl/styles.xml"] == nil {
		return nil, nil
	}
	root, err := a.part("xl/styles.xml")
	if err != nil {
		return nil, err
	}
	var fonts []bool
	var fills []string
	custom := map[int]string{}
	root.child("numFmts").walk("numFmt", func(n *node) { custom[number(n.attr("numFmtId"))] = n.attr("formatCode") })
	root.child("fonts").walk("font", func(n *node) { fonts = append(fonts, n.child("b").enabled()) })
	root.child("fills").walk("fill", func(n *node) {
		color := n.child("patternFill").child("fgColor").attr("rgb")
		if len(color) == 8 {
			color = color[2:]
		}
		fills = append(fills, rgb(color))
	})
	var styles []CellStyle
	root.child("cellXfs").walk("xf", func(n *node) {
		id := number(n.attr("numFmtId"))
		s := CellStyle{NumFmtID: id, Format: builtins[id], Align: alignment(n.child("alignment").attr("horizontal"))}
		if v, ok := custom[id]; ok {
			s.Format = v
		}
		if i := number(n.attr("fontId")); i >= 0 && i < len(fonts) {
			s.Bold = fonts[i]
		}
		if i := number(n.attr("fillId")); i >= 0 && i < len(fills) {
			s.FillHex = fills[i]
		}
		styles = append(styles, s)
	})
	return styles, nil
}

// Dates are shown unambiguously in ISO order, with the source format
// retained in CellStyle. Serial 60 has no Go time.Time representation.
func excelDate(v float64, format string, date1904 bool) (string, bool) {
	if v < 0 || v > 2958465 {
		return "", false
	}
	day := int(v)
	secs := int(math.Round((v - float64(day)) * 86400))
	if secs == 86400 {
		secs = 0
		day++
	}
	date := "1900-02-29"
	if date1904 || day != 60 {
		epoch := time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
		if date1904 {
			epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
		} else if day > 60 {
			day--
		}
		date = epoch.AddDate(0, 0, day).Format("2006-01-02")
	}
	if !strings.ContainsAny(format, "yd") {
		date = ""
	}
	if strings.ContainsAny(format, "hs") {
		hour := secs / 3600
		if strings.Contains(format, "[h]") {
			hour += int(v) * 24
		}
		clock := fmt.Sprintf("%02d:%02d", hour, secs/60%60)
		if strings.Contains(format, "s") {
			clock += fmt.Sprintf(":%02d", secs%60)
		}
		return strings.TrimSpace(date + " " + clock), true
	}
	return date, date != ""
}

// Normalize spacing directives, color tokens and the locale component
// of Excel currency tokens. Reject conditions and unknown literal units.
func cleanFormat(s string) (string, bool) {
	var b strings.Builder
	for len(s) > 0 {
		ch := s[0]
		s = s[1:]
		switch ch {
		case '_', '*':
			if s != "" {
				s = s[1:]
			}
		case '"', '\\', ' ':
		case '[':
			token, rest, ok := strings.Cut(s, "]")
			if !ok {
				return "", false
			}
			s = rest
			if strings.HasPrefix(token, "$") {
				symbol, _, _ := strings.Cut(token[1:], "-")
				b.WriteString(symbol)
			} else if strings.ContainsAny(token, "<=>") {
				return "", false
			} else if strings.EqualFold(token, "h") {
				b.WriteString("[h]")
			}
		default:
			b.WriteByte(ch)
		}
	}
	return b.String(), true
}
func formatted(raw string, style CellStyle, date1904 bool) (string, CellKind, bool) {
	f := style.Format
	if f == "General" || f == "@" || f == "" && style.NumFmtID == 0 {
		return raw, KindNumber, true
	}
	if f == "" || len(f) > 512 || len(raw) > 128 {
		return raw, KindNumber, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return raw, KindNumber, false
	}
	sections := strings.SplitN(f, ";", 4)
	section := sections[0]
	if v < 0 && len(sections) > 1 {
		section = sections[1]
	} else if v == 0 && len(sections) > 2 {
		section = sections[2]
	}
	code, ok := cleanFormat(section)
	if !ok || code == "" {
		return raw, KindNumber, false
	}
	lower := strings.ToLower(code)
	if strings.ContainsAny(lower, "ydhs") && strings.Trim(lower, "ymdhs/:.-ap[]年月日时分秒") == "" {
		if display, ok := excelDate(v, lower, date1904); ok {
			return display, KindDate, true
		}
		return raw, KindNumber, false
	}
	symbol := ""
	for _, cur := range []string{"$", "¥", "￥", "€", "£"} {
		if strings.Contains(code, cur) {
			symbol = cur
			code = strings.ReplaceAll(code, cur, "")
			break
		}
	}
	parens := v < 0 && strings.Contains(code, "(") && strings.Contains(code, ")")
	code = strings.Trim(code, "()-")
	if v == 0 && strings.Contains(section, "-") && strings.Trim(code, "?") == "" {
		return symbol + "–", KindNumber, true
	}
	percent := strings.HasSuffix(code, "%")
	if percent {
		code = strings.TrimSuffix(code, "%")
		v *= 100
	}
	scientific := strings.HasSuffix(code, "E+00")
	if scientific {
		code = strings.TrimSuffix(code, "E+00")
	}
	whole, dec, _ := strings.Cut(code, ".")
	if math.IsInf(v, 0) || strings.Trim(whole, "#,0") != "" || strings.Trim(dec, "0#") != "" || len(dec) > 15 || len(whole) > 64 || whole == "" || strings.HasSuffix(whole, ",") {
		return raw, KindNumber, false
	}
	mode := byte('f')
	if scientific {
		mode = 'E'
	}
	out := strconv.FormatFloat(math.Abs(v), mode, len(dec), 64)
	if !scientific {
		integer, frac, _ := strings.Cut(out, ".")
		if pad := strings.Count(whole, "0") - len(integer); pad > 0 {
			integer = strings.Repeat("0", pad) + integer
		}
		if strings.Contains(whole, ",") {
			var b strings.Builder
			for i, ch := range integer {
				if i != 0 && (len(integer)-i)%3 == 0 {
					b.WriteByte(',')
				}
				b.WriteRune(ch)
			}
			integer = b.String()
		}
		for len(frac) > 0 && frac[len(frac)-1] == '0' && dec[len(frac)-1] == '#' {
			frac = frac[:len(frac)-1]
		}
		out = integer
		if frac != "" {
			out += "." + frac
		}
	}
	out = symbol + out
	if percent {
		out += "%"
	}
	if parens {
		out = "(" + out + ")"
	} else if v < 0 {
		out = "-" + out
	}
	return out, KindNumber, true
}
