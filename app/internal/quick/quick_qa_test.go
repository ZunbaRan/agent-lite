package quick

import (
	"testing"
	"time"
)

func TestP2_QuickMathAndMidnightFixes(t *testing.T) {
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 9, 30, 0, 0, sh)

	cases := []struct {
		q, text, copy string
		kind          Kind
	}{
		{"100 + 10% + 20%", "132", "132", Math},
		{"100 + 10% - 20%", "88", "88", Math},
		{"-2^2", "-4", "-4", Math},
		{"(-2)^2", "4", "4", Math},
		{"2^-3", "0.125", "0.125", Math},
		{"北京晚上12点是伦敦几点", "00:00 Beijing = 16:00 London (previous day)", "16:00", Zone},
	}
	for _, tc := range cases {
		ans, ok := Ask(tc.q, now)
		if !ok {
			t.Errorf("%q: expected answer, got none", tc.q)
			continue
		}
		if ans.Kind != tc.kind || ans.Text != tc.text || ans.Copy != tc.copy {
			t.Errorf("%q: got %q/%q (%s), want %q/%q (%s)", tc.q, ans.Text, ans.Copy, ans.Kind, tc.text, tc.copy, tc.kind)
		}
	}
}
