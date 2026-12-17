package shell

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/card"
)

func openRecallFixture(s *Shell) {
	for _, id := range []string{"today:brief", "todo:list", "calendar:view", "calendar:gantt", "reminder:list"} {
		s.openFragment(id, nil, "user")
	}
	s.frags.byID("calendar:view").fields = map[string]string{"cal_sel": "2027-01-08"}
	s.frags.byID("calendar:gantt").fields = map[string]string{"gantt_zoom": "30"}
}

func TestCardRecallFromBothComposers(t *testing.T) {
	for _, mode := range []string{"lite", "chat"} {
		t.Run(mode, func(t *testing.T) {
			s := newEnv(t).s
			openRecallFixture(s)
			target := s.frags.byID("calendar:gantt")
			target.draft = "unfinished"
			s.stowAll()
			s.panelStowed = false
			var tt *ui.Tester
			if mode == "lite" {
				tt = ui.NewTester(s.LiteView, liteW+2*litePad, 640)
			} else {
				tt = ui.NewTester(s.PanelView, 340+2*panelPad, panelH+panelChipsH+2*panelPad)
			}
			settle(tt)
			// Composers stay clean: no "卡片 N", "/", or AppShot icon clutter.
			if tt.HasText("卡片 5") || tt.HasText("卡片 0") {
				t.Fatalf("composer should not show Cards pill: %q", tt.Texts())
			}
			s.openExploreTab(exploreCards)
			if !s.exploreOpen() || s.explore.tab != exploreCards {
				t.Fatal("expected direct card list")
			}
			et := ui.NewTester(s.exploreView, exploreW, exploreH)
			settle(et)
			if !et.HasText("月历 · 2027-01-08") {
				t.Fatalf("selection missing: %v", et.Texts())
			}
			if err := et.Click("甘特图 · 30 天 · 已收起"); err != nil {
				t.Fatal(err)
			}
			if s.exploreOpen() || !s.showing(target) || s.frags.byID(target.id) != target || target.draft != "unfinished" || target.ganttDays() != 30 || len(s.frags.open) != 5 {
				t.Fatal("did not restore exact original card")
			}
			for _, f := range s.frags.open {
				if f != target && !f.stowed {
					t.Fatalf("also restored %s", f.id)
				}
			}
		})
	}
}

func TestCardRecallSearchAndOrder(t *testing.T) {
	s := newEnv(t).s
	openRecallFixture(s)
	g := s.frags.byID("calendar:gantt")
	s.openExploreTab(exploreCards)
	s.setExploreQuery("30 天")
	if s.explore.fileTimer != nil || len(s.recallItems("30 天")) != 1 {
		t.Fatal("card filter must stay local")
	}
	s.setExploreQuery("")
	before := s.recallItems("")
	if len(before) != 5 || before[0].title != "提醒" || before[1].recallGroup != "calendar" || before[2].recallGroup != "calendar" {
		t.Fatalf("wrong groups: %+v", before)
	}
	s.openFragment("note:list", nil, "agent")
	after := s.recallItems("")
	if len(after) != 6 || !slices.EqualFunc(before, after[:5], func(a, b exploreActionItem) bool { return a.key == b.key }) {
		t.Fatal("background open shifted rows")
	}
	s.switchExploreTab(0)
	items := s.collectExploreResults("甘特图", 0)
	if len(items) < 2 || items[0].category != "recall" || !strings.Contains(items[0].title, "30 天") {
		t.Fatalf("unexpected results: %+v", items)
	}
	items[0].run()
	if g.z != s.frags.z || s.exploreOpen() {
		t.Fatal("did not focus original Gantt")
	}
	s.closeFragment(g, "user")
	replacement := s.openFragment(g.id, nil, "user")
	s.stowAll()
	items[0].run()
	if !replacement.stowed {
		t.Fatal("stale result focused a different instance")
	}
}

func TestCardRecallVisibility(t *testing.T) {
	s := newEnv(t).s
	f := s.openFragment("calendar:gantt", nil, "user")
	s.panelStowed = true
	one := s.recallItems("")[0]
	f.inBoard = "demo"
	if s.recallCount() != 0 {
		t.Fatal("merged views and panel must not count")
	}
	f.inBoard = ""
	s.stowAll()
	s.settings.update(func(st *Settings) { st.DisabledApps = []string{"calendar"} })
	one.run()
	if !f.stowed || s.recallCount() != 0 || len(s.recallItems("甘特图")) != 0 {
		t.Fatal("disabled view remained accessible")
	}
	s.settings.update(func(st *Settings) { st.DisabledApps = nil })
	s.setGroupHidden(s.groupOf(f), true)
	one.run()
	if !s.groupHidden(s.groupOf(f)) || s.recallCount() != 0 {
		t.Fatal("hidden group was exposed")
	}
}

func TestCardRecallSameTitleDifferentSessions(t *testing.T) {
	s := newEnv(t).s
	a := s.pinCard(&card.Card{Title: "报价"})
	stale := s.recallItems("报价")[0]
	s.sess.activeID = "side"
	b := s.pinCard(&card.Card{Title: "报价"})
	s.stowAll()
	rows := s.recallItems("报价")
	if len(rows) != 1 || rows[0].key != "recall:"+b.inst {
		t.Fatal("wrong session")
	}
	stale.run()
	if !a.stowed {
		t.Fatal("reused an old-session action")
	}
	rows[0].run()
	if b.stowed || !a.stowed {
		t.Fatal("wrong same-title card restored")
	}
}

func TestCardRecallKeyboardAndLocalOnly(t *testing.T) {
	s := newEnv(t).s
	openRecallFixture(s)
	s.openExploreTab(exploreCards)
	tt := ui.NewTester(s.exploreView, exploreW, exploreH)
	settle(tt)
	tt.Type("not-open")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !s.exploreOpen() || s.chat.running || s.explore.fileTimer != nil || s.explore.aiLoading {
		t.Fatal("an unmatched local query left card search or started a background query")
	}
	s.setExploreQuery("01-08")
	settle(tt)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	cal := s.frags.byID("calendar:view")
	if s.exploreOpen() || cal.z != s.frags.z || cal.fields["cal_sel"] != "2027-01-08" {
		t.Fatal("Enter did not restore the selected date")
	}
	s.openExplore()
	s.setExploreQuery("甘特图")
	settle(tt)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if s.exploreOpen() || s.frags.byID("calendar:gantt").z != s.frags.z || s.chat.running {
		t.Fatal("Enter should return to the open view before asking the agent")
	}
}

func TestCardRecallMountRevoked(t *testing.T) {
	s := newEnv(t).s
	rec := s.activeSession()
	if rec == nil {
		t.Fatal("missing main session")
	}
	rec.MountedProjects = []string{"quote-a"}
	f := s.pinCard(&card.Card{Title: "会议报价"})
	s.stowAll()
	rows := s.recallItems("会议报价")
	if len(rows) != 1 {
		t.Fatal("expected card in original scope")
	}
	rec.MountedProjects = []string{"quote-b"}
	if s.recallCount() != 0 || len(s.recallItems("")) != 0 {
		t.Fatal("old project still visible in new scope")
	}
	rows[0].run()
	if !f.stowed {
		t.Fatal("outdated shortcut restored a card after scope change")
	}
}

func TestCardRecallArtifactSessionIsolation(t *testing.T) {
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "brief.md", []byte("# Hello\n"))
	f, err := s.TearOutSurface("artifact:" + d.meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !f.appIsResult() {
		t.Fatalf("torn-out artifact card %q must be treated as result card", f.id)
	}
	rows := s.recallItems("brief")
	if len(rows) != 1 || rows[0].recallGroup != "artifacts" {
		t.Fatalf("expected artifact card in recall list under artifacts group, got %+v", rows)
	}
	// Switching to a different session must hide the previous session's artifact card.
	other := s.StartWorkbenchSession("Other Session")
	if other.ID == "" {
		t.Fatal("failed to start second session")
	}
	if s.recallCount() != 0 || len(s.recallItems("brief")) != 0 {
		t.Fatalf("artifact card from previous session leaked into recall list: %+v", s.recallItems(""))
	}
}
