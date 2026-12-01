// Package quick answers small questions locally, without the model: math,
// unit conversions, time zones and date arithmetic, in English and Chinese.
// The panel shows an answer as the user types; the agent calls it through
// the quick_calc tool so it never does arithmetic in its head.
package quick

import (
	"strings"
	"time"
	_ "time/tzdata" // time zones work even where the system has none
)

// Kind is what sort of answer it is.
type Kind string

const (
	Math Kind = "math"
	Unit Kind = "unit"
	Zone Kind = "zone"
	Date Kind = "date"
)

// Answer is a local answer.
type Answer struct {
	Kind Kind
	Text string // what the panel shows: "1,088", "152.4 cm", "15:00 Tokyo = 14:00 Beijing"
	Copy string // what Enter copies: "1088", "152.4", "14:00"
}

// Answer tries every parser in turn. now is the current time and loc the
// user's zone.
func Ask(q string, now time.Time) (Answer, bool) {
	q = strings.TrimSpace(q)
	if q == "" || len([]rune(q)) > 120 {
		return Answer{}, false
	}
	q = strings.TrimRight(q, "?？=")
	q = strings.TrimSpace(q)
	for _, f := range []func(string, time.Time) (Answer, bool){askZone, askDate, askUnit, askMath} {
		if a, ok := f(q, now); ok {
			return a, true
		}
	}
	return Answer{}, false
}
