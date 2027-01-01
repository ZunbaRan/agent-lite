package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/theme"
)

func TestTurnInlineWidgetResolverMultiMessageProvisionalFallbackAndQuotes(t *testing.T) {
	u1 := &message{id: 1, role: roleUser, text: "分析退款渠道", done: true}
	// Message 2: mid-loop provisional assistant bubble where mergeDelivery attached both inline widget deliveries!
	mProv := &message{
		id:          2,
		role:        roleAgent,
		provisional: true,
		done:        true,
		text:        "我先生成两张对比图。",
		parts: []agent.MessagePart{
			{
				ID:            "del-1",
				DeliveryID:    "del-1",
				Kind:          artifact.DeliveryArtifact,
				ArtifactID:    "art-1",
				RevisionID:    "rev-1",
				Name:          "渠道增量图",
				MIME:          "text/html",
				Caption:       "A vs B",
				WidgetAlias:   "refund-by-channel",
				WidgetDisplay: "inline",
			},
			{
				ID:            "del-2",
				DeliveryID:    "del-2",
				Kind:          artifact.DeliveryArtifact,
				ArtifactID:    "art-2",
				RevisionID:    "rev-2",
				Name:          "总退款率图",
				MIME:          "text/html",
				WidgetAlias:   "refund-rate",
				WidgetDisplay: "inline",
			},
		},
	}
	// Message 3: final assistant answer holding fences (1 valid primary, 1 duplicate, 1 blockquote-nested, 1 hallucinated; del-2 unreferenced -> tail fallback!).
	mFinal := &message{
		id:   3,
		role: roleAgent,
		done: false, // streaming first!
		text: "核心结论如下：\n\n" +
			"```al-widget\n\"refund-by-channel\"\n```\n\n" +
			"重复引用只展示跳转摘要：\n\n" +
			"```al-widget\nrefund-by-channel\n```\n\n" +
			"> 引用块内的围栏不能执行：\n> ```al-widget\n> refund-rate\n> ```\n\n" +
			"幻觉别名：\n\n" +
			"```al-widget\nghost-chart\n```",
	}
	msgs := []*message{u1, mProv, mFinal}

	// While streaming (!TurnDone): tail fallback MUST NOT fire prematurely, and unknown alias stays pending.
	planStreaming := resolveTurnInlineWidgets(msgs, mFinal)
	if planStreaming.TurnDone {
		t.Fatal("expected TurnDone=false while mFinal.done is false")
	}
	if len(planStreaming.TailFallbackParts) != 0 {
		t.Fatalf("expected 0 premature tail fallbacks while streaming, got %d", len(planStreaming.TailFallbackParts))
	}
	resStream := planStreaming.MsgFences[mFinal.id]
	if len(resStream) != 4 {
		t.Fatalf("expected 4 parsed fences, got %d", len(resStream))
	}
	if resStream[0].Kind != widgetFencePrimary || resStream[0].Part.DeliveryID != "del-1" {
		t.Fatalf("expected fence 0 primary del-1, got %+v", resStream[0])
	}
	if resStream[1].Kind != widgetFenceDuplicate {
		t.Fatalf("expected fence 1 duplicate, got %+v", resStream[1])
	}
	if resStream[2].Kind != widgetFenceInvalid {
		t.Fatalf("expected fence 2 inside blockquote rejected as invalid, got %+v", resStream[2])
	}
	if resStream[3].Kind != widgetFencePending {
		t.Fatalf("expected unknown alias during streaming held as pending, got %+v", resStream[3])
	}

	// Once TurnDone: ghost-chart becomes invalid, and unreferenced del-2 lands once at TailFallbackParts on mFinal!
	mFinal.done = true
	planSettled := resolveTurnInlineWidgets(msgs, mProv)
	if !planSettled.TurnDone || planSettled.TailAnchorMsgID != mFinal.id {
		t.Fatalf("expected TurnDone=true with TailAnchorMsgID=%d, got %+v", mFinal.id, planSettled)
	}
	if len(planSettled.TailFallbackParts) != 1 || planSettled.TailFallbackParts[0].DeliveryID != "del-2" {
		t.Fatalf("expected unreferenced del-2 placed once in TailFallbackParts, got %+v", planSettled.TailFallbackParts)
	}
	if planSettled.MsgFences[mFinal.id][3].Kind != widgetFenceInvalid {
		t.Fatalf("expected ghost-chart marked invalid after TurnDone, got %+v", planSettled.MsgFences[mFinal.id][3])
	}
}

func TestInlineWidgetSurfaceFallbackNoRawFenceLeakAndCopySanitization(t *testing.T) {
	e := newEnv(t)
	s := e.s
	sid := s.activeSessID()

	m := &message{
		id:   11,
		role: roleAgent,
		done: true,
		parts: []agent.MessagePart{
			{
				ID:            "del-a",
				DeliveryID:    "del-a",
				Kind:          artifact.DeliveryArtifact,
				ArtifactID:    "art-a",
				RevisionID:    "rev-a",
				Name:          "渠道季度退款增量",
				MIME:          "text/html",
				Caption:       "排除促销周前后对比",
				WidgetAlias:   "refund-by-channel",
				WidgetDisplay: "inline",
			},
		},
		text: "请看下方图表：\n\n```al-widget\nrefund-by-channel\n```\n\n补充说明完毕。",
	}
	s.chat.msgs = []*message{
		{id: 10, role: roleUser, text: "问", done: true},
		m,
	}

	// 1. Copy / Quote sanitization must strip machine fence and emit readable title + caption.
	copied := s.sanitizeMessageTextForCopy(sid, m)
	if strings.Contains(copied, "al-widget") || strings.Contains(copied, "refund-by-channel") {
		t.Fatalf("machine fence leaked into sanitized copy text:\n%s", copied)
	}
	if !strings.Contains(copied, "渠道季度退款增量") || !strings.Contains(copied, "排除促销周前后对比") {
		t.Fatalf("expected human chart summary in sanitized copy text, got:\n%s", copied)
	}

	// 2. Render across all surface modes (including Readex disabled and InlineHTMLWidgets disabled) in headless ui.Tester:
	// NEVER leak `al-widget` or `refund-by-channel`, and always show the readable summary card!
	s.SetInlineHTMLWidgetsEnabled(false)
	for _, surf := range []widgetSurfaceMode{widgetSurfaceSummary, widgetSurfaceBoardIM, widgetSurfaceWorkbench} {
		surf := surf
		tt := ui.NewTester(func() {
			ui.Column().Style().Children(func() {
				base := &markdown.Options{}
				markdown.View(m.text, s.markdownOptsForSurface(sid, m, base, surf))
				s.renderMessagePartsForSessionSized(sid, m, surf == widgetSurfaceSummary, surf)
			})
		}, 640, 480)
		settle(tt)
		if tt.HasText("refund-by-channel") {
			t.Fatalf("surface %v leaked raw machine alias refund-by-channel! texts=%q", surf, tt.Texts())
		}
		if !tt.HasText("渠道季度退款增量") {
			t.Fatalf("surface %v failed to render native summary card title! texts=%q", surf, tt.Texts())
		}
		// Must render exactly once (fence claimed del-a, so tail fallback must not duplicate it!).
		// Note: tt.Texts() includes both the accessible RoleButton Label(title) and inner ui.Text(title),
		// so count the subtitle and Open button which each appear once per card.
		openCount := 0
		subCount := 0
		for _, txt := range tt.Texts() {
			if txt == "打开" {
				openCount++
			}
			if strings.Contains(txt, "排除促销周前后对比") {
				subCount++
			}
		}
		if openCount != 1 || subCount != 1 {
			t.Fatalf("surface %v rendered summary card open=%d sub=%d times, want 1 each (zero tail duplicate); texts=%q", surf, openCount, subCount, tt.Texts())
		}
	}

	// 3. Torn-out Session Card (`sessionCardMessage`) with parts-only or fenced inline widget message.
	ttCard := ui.NewTester(func() {
		s.sessionCardMessage(sid, "sc-1", m, theme.Seed("slate"))
	}, 400, 360)
	settle(ttCard)
	if ttCard.HasText("refund-by-channel") {
		t.Fatalf("torn-out session card leaked raw al-widget fence: %q", ttCard.Texts())
	}
	if !ttCard.HasText("渠道季度退款增量") {
		t.Fatalf("torn-out session card missing native widget summary card: %q", ttCard.Texts())
	}
}
