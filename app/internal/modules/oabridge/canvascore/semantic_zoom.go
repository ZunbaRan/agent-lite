package canvascore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// SemanticDensity controls how much text detail a Velvet Canvas card shows at a given zoom level.
type SemanticDensity string

const (
	SemanticDensityNone    SemanticDensity = ""
	SemanticDensityKeyword SemanticDensity = "kw"
	SemanticDensitySummary SemanticDensity = "summary"
	SemanticDensityFull    SemanticDensity = "full"

	// Sensecape semantic zoom scale thresholds.
	SemanticZoomFarThreshold = 0.48
	SemanticZoomMidThreshold = 0.82
)

// NormalizeSemanticDensity validates and normalizes a density tier string.
func NormalizeSemanticDensity(raw string) SemanticDensity {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "kw", "keyword", "headline", "far":
		return SemanticDensityKeyword
	case "summary", "mid", "conclusion":
		return SemanticDensitySummary
	case "full", "near", "detail":
		return SemanticDensityFull
	default:
		return SemanticDensityNone
	}
}

// ResolveSemanticDensity computes the active rendering density tier for a canvas card.
// A per-card lockedDensity / semanticLock always overrides live zoom scaling.
func ResolveSemanticDensity(scale float64, semanticZoomEnabled bool, lockedDensity string) SemanticDensity {
	if locked := NormalizeSemanticDensity(lockedDensity); locked != SemanticDensityNone {
		return locked
	}
	if !semanticZoomEnabled {
		return SemanticDensityFull
	}
	if scale < SemanticZoomFarThreshold {
		return SemanticDensityKeyword
	}
	if scale < SemanticZoomMidThreshold {
		return SemanticDensitySummary
	}
	return SemanticDensityFull
}

// SemanticDensityLabel returns the Chinese HUD tier badge label for a density tier.
func SemanticDensityLabel(tier SemanticDensity) string {
	switch tier {
	case SemanticDensityKeyword:
		return "远景·关键词"
	case SemanticDensitySummary:
		return "中景·结论"
	default:
		return "近景·全文"
	}
}

// ExtractSemanticText projects raw card text/markdown into the requested semantic zoom tier.
func ExtractSemanticText(raw string, tier SemanticDensity) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	if tier == SemanticDensityFull || strings.TrimSpace(norm) == "" {
		return norm
	}

	var lines []string
	for _, ln := range strings.Split(norm, "\n") {
		c := cleanSemanticLine(ln)
		if c != "" {
			lines = append(lines, c)
		}
	}
	if len(lines) == 0 {
		return strings.TrimSpace(norm)
	}

	headline := lines[0]
	if tier == SemanticDensityKeyword {
		kw := headline
		for _, sep := range []string{"：", ":", " — ", " - ", "｜", "|", "·"} {
			if idx := strings.Index(kw, sep); idx > 0 {
				prefix := strings.TrimSpace(kw[:idx])
				if utf8.RuneCountInString(prefix) >= 2 {
					kw = prefix
					break
				}
			}
		}
		return truncateRunes(kw, 16)
	}

	// Summary tier: headline + first concise conclusion sentence.
	if len(lines) == 1 {
		return firstSentence(headline, 44)
	}
	conclusion := firstSentence(lines[1], 40)
	return truncateRunes(headline, 24) + "\n" + conclusion
}

func cleanSemanticLine(line string) string {
	s := strings.TrimSpace(line)
	for strings.HasPrefix(s, "#") || strings.HasPrefix(s, ">") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "*") || strings.HasPrefix(s, "•") {
		s = strings.TrimSpace(s[1:])
	}
	s = strings.NewReplacer("**", "", "__", "", "`", "", "~~", "").Replace(s)
	return strings.TrimSpace(s)
}

func firstSentence(s string, maxRunes int) string {
	rs := []rune(strings.TrimSpace(s))
	for i, r := range rs {
		if r == '。' || r == '！' || r == '？' || r == '!' || r == '?' || (r == '.' && (i+1 == len(rs) || rs[i+1] == ' ')) {
			cut := string(rs[:i+1])
			return truncateRunes(cut, maxRunes)
		}
	}
	return truncateRunes(string(rs), maxRunes)
}

func truncateRunes(s string, maxRunes int) string {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) <= maxRunes {
		return string(rs)
	}
	return string(rs[:maxRunes]) + "…"
}

// SetCardSemanticLock persists (or clears when tier == "") `semanticLock` and `lockedDensity`
// on a Velvet Canvas card under `<absRoot>/db/elements/<shapeID>.json`.
func SetCardSemanticLock(absRoot, shapeID string, tier SemanticDensity) error {
	shapeID = strings.TrimSpace(shapeID)
	if shapeID == "" || strings.ContainsAny(shapeID, `/\`) || strings.Contains(shapeID, "..") {
		return fmt.Errorf("invalid shape id %q", shapeID)
	}
	_, _, elems, err := loadDiskCanvasElements(absRoot)
	if err != nil {
		return err
	}
	el, ok := elems[shapeID]
	if !ok {
		return fmt.Errorf("canvas element %q not found", shapeID)
	}
	norm := NormalizeSemanticDensity(string(tier))
	if norm == SemanticDensityNone {
		delete(el, "semanticLock")
		delete(el, "lockedDensity")
	} else {
		el["semanticLock"] = string(norm)
		el["lockedDensity"] = string(norm)
	}
	dst := filepath.Join(absRoot, "db", "elements", shapeID+".json")
	if _, statErr := os.Stat(dst); errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("canvas element file missing for %q", shapeID)
	}
	return writeJSONDoc(dst, el)
}

// GetCardSemanticLock reads a canvas card's persisted semantic density lock, if any.
func GetCardSemanticLock(absRoot, shapeID string) (SemanticDensity, error) {
	_, _, elems, err := loadDiskCanvasElements(absRoot)
	if err != nil {
		return SemanticDensityNone, err
	}
	el, ok := elems[strings.TrimSpace(shapeID)]
	if !ok {
		return SemanticDensityNone, fmt.Errorf("canvas element %q not found", shapeID)
	}
	raw := strVal(el, "lockedDensity")
	if raw == "" {
		raw = strVal(el, "semanticLock")
	}
	return NormalizeSemanticDensity(raw), nil
}
