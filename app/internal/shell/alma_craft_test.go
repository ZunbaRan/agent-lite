package shell

import (
	"image"
	"image/color"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

type stubTokenEconBackend struct {
	*agent.Fake
	stats agent.TokenEconSnapshot
	imgs  []agent.ContextImageItem
}

func (b *stubTokenEconBackend) SessionStats() agent.SessionUsage {
	return agent.SessionUsage{
		Input:         30_000,
		CacheRead:     24_000,
		ContextTokens: 48_000,
		ContextWindow: 96_000,
		LastInput:     4_000,
		LastCacheRead: 16_000,
	}
}

func (b *stubTokenEconBackend) TokenEconStats() agent.TokenEconSnapshot {
	return b.stats
}

func (b *stubTokenEconBackend) ContextImages() []agent.ContextImageItem {
	out := make([]agent.ContextImageItem, len(b.imgs))
	copy(out, b.imgs)
	return out
}

func (b *stubTokenEconBackend) SetContextImageOffloaded(id string, offloaded bool) error {
	for i := range b.imgs {
		if b.imgs[i].ID == id {
			b.imgs[i].Offloaded = offloaded
		}
	}
	b.recount()
	return nil
}

func (b *stubTokenEconBackend) KeepLatestContextImages(keepN int) (int, error) {
	changed := 0
	for i := range b.imgs {
		wantOff := keepN >= 0 && i < len(b.imgs)-keepN
		if b.imgs[i].Offloaded != wantOff {
			b.imgs[i].Offloaded = wantOff
			changed++
		}
	}
	b.recount()
	return changed, nil
}

func (b *stubTokenEconBackend) recount() {
	act, off := 0, 0
	for _, im := range b.imgs {
		if im.Offloaded {
			off++
		} else {
			act++
		}
	}
	b.stats.TotalImages = len(b.imgs)
	b.stats.ActiveImages = act
	b.stats.OffloadedImages = off
}

func TestAlmaCraftSoftDarkSessionNavAndContextSteward(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	// 1. SoftDark skin switch & persistence
	if err := e.s.ApplyThemeSkin("softdark"); err != nil {
		t.Fatalf("ApplyThemeSkin(softdark): %v", err)
	}
	if theme.Skin() != theme.SkinSoftDark || !theme.IsDark() || e.s.Settings().Theme != theme.SkinSoftDark {
		t.Fatalf("SoftDark state mismatch: skin=%q isDark=%v persisted=%q", theme.Skin(), theme.IsDark(), e.s.Settings().Theme)
	}

	// 2. Session Back/Forward navigation stack (⌘[ / ⌘]): main -> sideA -> botB -> back -> forward
	e.s.startSideChat("设计评审 A", "")
	sideAID := e.s.activeSessID()
	_, botRec, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "架构师",
		Handle: "arch",
		Role:   "Architecture Review",
	})
	if err != nil {
		t.Fatalf("CreateSpecialistBotSession: %v", err)
	}
	e.s.switchSession(botRec.ID)
	if sideAID == "" || botRec.ID == "" || sideAID == botRec.ID {
		t.Fatalf("expected two distinct session IDs, got %q and %q", sideAID, botRec.ID)
	}
	e.s.navigateSessionBack()
	if e.s.activeSessID() != sideAID {
		t.Fatalf("after 1st navigateSessionBack expected %s, got %s", sideAID, e.s.activeSessID())
	}
	e.s.navigateSessionBack()
	if e.s.activeSessID() != mainSessionID {
		t.Fatalf("after 2nd navigateSessionBack expected %s, got %s", mainSessionID, e.s.activeSessID())
	}
	e.s.navigateSessionForward()
	if e.s.activeSessID() != sideAID {
		t.Fatalf("after navigateSessionForward expected %s, got %s", sideAID, e.s.activeSessID())
	}
	e.s.switchSession(mainSessionID)

	// 3. Context & Steward Inspector Popover with Images-in-Context offload
	econB := &stubTokenEconBackend{
		Fake: agent.NewFake(),
		stats: agent.TokenEconSnapshot{
			SavedTokens:        12_400,
			CompressedCommands: 19,
			TotalImages:        3,
			ActiveImages:       3,
		},
		imgs: []agent.ContextImageItem{
			{ID: "e1:0", EntryID: "e1", EstTokens: 1100},
			{ID: "e2:0", EntryID: "e2", EstTokens: 1200},
			{ID: "e3:0", EntryID: "e3", EstTokens: 1300},
		},
	}
	e.s.backend = econB
	e.s.sessRT.mu.Lock()
	if e.s.sessRT.backends == nil {
		e.s.sessRT.backends = map[string]agent.Backend{}
	}
	e.s.sessRT.backends[mainSessionID] = econB
	e.s.sessRT.mu.Unlock()

	_ = e.s.SwitchMode(ModeBoard, "test")
	e.s.consoleSwitchView(cViewChat)
	ct := ui.NewTester(e.s.ConsoleView, 1180, 760)
	settle(ct)

	if err := ct.Click("上下文 50% · 48.0k/96k"); err != nil {
		t.Fatalf("open Context & Steward popover: %v", err)
	}
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"上下文与分段管家", "命令去噪已省 12.4k tok", "上下文中的图片 (3/3)", "留最近 1 张", "立即压缩", "开启新分段"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Context & Steward popover missing %q; texts=%s", want, joined)
		}
	}

	if err := ct.Click("留最近 1 张"); err != nil {
		t.Fatalf("click Keep latest 1: %v", err)
	}
	settle(ct)
	if econB.stats.ActiveImages != 1 || econB.stats.OffloadedImages != 2 {
		t.Fatalf("expected 1 active & 2 offloaded images after Keep 1, got %+v", econB.stats)
	}
}

func TestTallImageSlicerAndMermaidNativeParser(t *testing.T) {
	// 1. Tall image (>4096px) slices cleanly into Metal-safe <=2048px strips.
	tall := image.NewNRGBA(image.Rect(0, 0, 320, 5000))
	tall.SetNRGBA(10, 4990, color.NRGBA{R: 200, G: 80, B: 40, A: 255})
	strips := SliceTallImage(tall, 2048)
	if len(strips) != 3 {
		t.Fatalf("expected 3 tiles for 5000px image @ 2048px cap, got %d", len(strips))
	}
	totalH := 0
	for _, st := range strips {
		totalH += st.Bounds().Dy()
	}
	if totalH != 5000 {
		t.Fatalf("sliced strips total height = %d, want 5000", totalH)
	}

	// 2. Native Mermaid parser + SVG builder
	g, ok := parseMermaidGraph("flowchart LR\n  A[用户输入] -->|请求| B[Chief 主理人]\n  B --> C[成果交付]")
	if !ok || len(g.nodes) != 3 || len(g.edges) != 2 || g.direction != "LR" {
		t.Fatalf("unexpected parsed mermaid graph: ok=%v nodes=%d edges=%d dir=%s", ok, len(g.nodes), len(g.edges), g.direction)
	}
	svg := buildMermaidSVG(g, true)
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "Chief 主理人") {
		t.Fatalf("generated SVG missing expected content: %s", svg)
	}

	// 3. Artifact selections enable AllowSideQuestion
	d := &artifactDocState{meta: artifact.Artifact{ID: "art-1", Title: "架构方案.md"}}
	snap := &artifactSnapshot{}
	sel := artifactSelection(d, snap, artifact.Anchor{Type: "text", Quote: "关键结论"}, "markdown", "", "关键结论", ui.Rect{})
	if !sel.AllowSideQuestion {
		t.Fatalf("expected artifactSelection AllowSideQuestion == true")
	}
}
