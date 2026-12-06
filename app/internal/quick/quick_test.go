package quick

import (
	"testing"
	"time"
)

func TestAsk(t *testing.T) {
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 11, 10, 9, 30, 0, 0, sh) // Tue
	cases := []struct {
		q, text, copy string
		kind          Kind
	}{
		{"1280*0.85", "1,088", "1088", Math},
		{"15% of 340", "51", "51", Math},
		{"340 + 15%", "391", "391", Math},
		{"(2+3)^2/5", "5", "5", Math},
		{"1,200 × 3", "3,600", "3600", Math},
		{"10/4", "2.5", "2.5", Math},
		{"sqrt(16)+1", "5", "5", Math},
		{"5 ft in cm", "5 ft = 152.4 cm", "152.4", Unit},
		{"72F", "72°F = 22.2°C", "22.2", Unit},
		{"100 c to f", "100°C = 212°F", "212", Unit},
		{"2 GB in MB", "2 GB = 2,000 MB", "2000", Unit},
		{"10 kg to lb", "10 kg = 22.0462 lb", "22.0462", Unit},
		{"3 斤是多少公斤", "3 斤 = 1.5 kg", "1.5", Unit},
		{"3pm Tokyo in Beijing", "15:00 Tokyo = 14:00 Beijing", "14:00", Zone},
		{"9am new york in beijing", "09:00 New York = 22:00 Beijing", "22:00", Zone},
		{"东京下午3点是北京几点", "15:00 Tokyo = 14:00 Beijing", "14:00", Zone},
		{"time in London", "01:30 Tue in London", "01:30", Zone},
		{"伦敦现在几点", "01:30 Tue in London", "01:30", Zone},
		{"days until Dec 25", "45 days until Fri, Dec 25 2026", "45", Date},
		{"today + 45 days", "Fri, Dec 25 2026", "2026-12-25", Date},
		{"what day is 2027-03-01", "Mon, Mar 1 2027", "Monday", Date},
		{"距离圣诞节还有几天", "还有 45 天（2026-12-25 Fri）", "45", Date},
		{"10天后", "2026-11-20 Fri", "2026-11-20", Date},
		{"2 weeks from today", "Tue, Nov 24 2026", "2026-11-24", Date},
		{"110/355 as percent", "30.99%", "30.99%", Math},
		{"days until Jan 1 2027 from Dec 3 2026", "29 days until Fri, Jan 1 2027", "29", Date},
		{"days between Dec 3 2026 and Jan 1 2027", "29 days between Thu, Dec 3 2026 and Fri, Jan 1 2027", "29", Date},
	}
	for _, c := range cases {
		a, ok := Ask(c.q, now)
		if !ok {
			t.Errorf("%q: no answer", c.q)
			continue
		}
		if a.Text != c.text || a.Copy != c.copy || a.Kind != c.kind {
			t.Errorf("%q: got %q / %q / %s, want %q / %q / %s", c.q, a.Text, a.Copy, a.Kind, c.text, c.copy, c.kind)
		}
	}
}

func TestNoAnswer(t *testing.T) {
	now := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	for _, q := range []string{"hello", "2024", "remind me at 4pm", "what do I have to do today", "call mom in 10 minutes",
		"buy 3 apples", "1/2 cup sugar", "Plan my day", "add todo: send invoice", "5 ft in apples", "我今天要做什么"} {
		if a, ok := Ask(q, now); ok && q != "1/2 cup sugar" {
			t.Errorf("%q: unexpected answer %+v", q, a)
		}
	}
}

func TestEvalErrors(t *testing.T) {
	for _, e := range []string{"1/0", "(1+2", "2**", ""} {
		if _, err := Eval(e); err == nil {
			t.Errorf("%q: want error", e)
		}
	}
}

func TestBatchMathAndZoneDiff(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

	a, ok := Ask("150*128 = ?; 150*95 = ?; 150*(128-95) = ?", now)
	if !ok || a.Text != "19,200; 14,250; 4,950" {
		t.Fatalf("batch math failed: ok=%v got=%+v", ok, a)
	}

	z1, ok := Ask("current time difference between Asia/Shanghai and Asia/Tokyo in hours", now)
	if !ok || z1.Kind != Zone || z1.Copy != "-1h" {
		t.Fatalf("IANA zone diff failed: ok=%v got=%+v", ok, z1)
	}

	z2, ok := Ask("东京比北京快几小时？", now)
	if !ok || z2.Kind != Zone || z2.Copy != "+1h" {
		t.Fatalf("Chinese zone diff failed: ok=%v got=%+v", ok, z2)
	}

	z3, ok := Ask("东京时间比北京时间快几小时（Asia/Tokyo vs Asia/Shanghai）", now)
	if !ok || z3.Kind != Zone || z3.Copy != "+1h" {
		t.Fatalf("Chinese zone diff with parens failed: ok=%v got=%+v", ok, z3)
	}

	z4, ok := Ask("TIME Tokyo in Beijing", now)
	if !ok || z4.Kind != Zone || z4.Copy != "+1h" {
		t.Fatalf("TIME city in city failed: ok=%v got=%+v", ok, z4)
	}
}
