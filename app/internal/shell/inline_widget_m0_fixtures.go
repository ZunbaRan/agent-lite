package shell

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/egoist/mygo"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
)

// resolveExpandedInlineWidgetGrant checks whether an artifactDocState opened in
// the right-hand Preview pane corresponds to a session inline widget delivery,
// returning its deliveryID, next single-writer epoch, and saved state JSON.
func (s *Shell) resolveExpandedInlineWidgetGrant(d *artifactDocState, x *artifactSnapshot) (deliveryID string, epoch uint64, modelJSON, privJSON []byte) {
	if s == nil || s.artifactSvc == nil || d == nil || x == nil || d.kind != "html" || d.session == "" || d.meta.ID == "" {
		return "", 0, nil, nil
	}
	list, err := s.artifactSvc.ListDeliveries(d.session)
	if err != nil {
		return "", 0, nil, nil
	}
	for i := len(list) - 1; i >= 0; i-- {
		rec := list[i]
		if rec.Role != "user" && !rec.Hidden && rec.ArtifactID == d.meta.ID &&
			(rec.RevisionID == x.rev.ID || x.rev.ID == "") &&
			rec.Widget != nil && strings.EqualFold(rec.Widget.Display, "inline") {
			deliveryID = rec.ID
			break
		}
	}
	if deliveryID == "" {
		return "", 0, nil, nil
	}
	epoch = 2
	if stRec, serr := s.artifactSvc.GetWidgetState(normalizeSessID(d.session), deliveryID, x.rev.ID); serr == nil {
		epoch = stRec.Epoch + 1
		modelJSON = stRec.ModelContent
		privJSON = stRec.PrivateContent
	}
	return deliveryID, epoch, modelJSON, privJSON
}

// watchExpandedInlineWidgetEvents pulls state & follow-up prompt events from an
// expanded inline widget inside the right-hand Preview pane (`ScrollToContainer: false`),
// persisting state under its assigned single-writer `w.inlineEpoch`.
func (s *Shell) watchExpandedInlineWidgetEvents(h *artifactHost, w *artifactWebView, targetSessID, widgetTitle string) {
	if s == nil || h == nil || w == nil || h.web != w || w.view == nil || w.view.IsDestroyed() || w.promptWatchActive || w.inlineDeliveryID == "" {
		return
	}
	w.promptWatchActive = true
	gen := w.loadGen
	sourceSnap := h.doc.current()
	wv := w.view
	go func() {
		events, err := mygo.EvalAs[[]inlineWidgetHostEvent](wv.Page(), `(typeof window.__alAwaitHostEvents === "function") ? window.__alAwaitHostEvents() : new Promise(function(){})`)
		s.onMainNoInv(func() {
			if h.web != w || w.loadGen != gen || h.doc == nil || h.doc.host != h || h.doc.current() != sourceSnap || w.view == nil || w.view.IsDestroyed() {
				return
			}
			w.promptWatchActive = false
			if err != nil {
				return
			}
			for _, ev := range events {
				if ev.Epoch != 0 && ev.Epoch != w.inlineEpoch {
					continue
				}
				switch ev.Kind {
				case "state":
					if ev.Seq > w.inlineLastSeq && s.artifactSvc != nil {
						w.inlineLastSeq = ev.Seq
						_, _ = s.artifactSvc.SaveWidgetState(artifact.WidgetStateRecord{
							SessionID:      normalizeSessID(targetSessID),
							DeliveryID:     w.inlineDeliveryID,
							RevisionID:     w.inlineRevisionID,
							Version:        1,
							Epoch:          w.inlineEpoch,
							Seq:            ev.Seq,
							ModelContent:   trimNullJSON(ev.ModelJSON),
							PrivateContent: trimNullJSON(ev.PrivJSON),
						})
					}
				case "prompt":
					if strings.TrimSpace(ev.Prompt) != "" {
						s.handleInteractiveWidgetPrompt(targetSessID, widgetTitle, ev.Prompt, string(ev.ModelJSON))
					}
				}
			}
			s.watchExpandedInlineWidgetEvents(h, w, targetSessID, widgetTitle)
		})
	}()
}

// ==================== M0 / M1 DETERMINISTIC DUAL-PLATFORM PROBE HARNESS ====================

const widgetM0ProbeSessionTitle = "M0 Inline Widget Probe"

func (s *Shell) ensureWidgetM0ProbeWorkbenchSession() string {
	for _, rec := range s.sess.records {
		if rec.Title == widgetM0ProbeSessionTitle && rec.Kind == "workbench" {
			if s.activeSessID() != rec.ID {
				s.switchSession(rec.ID)
			}
			return rec.ID
		}
	}
	dir := ""
	if s.mem != nil {
		dir = s.mem.Root()
	}
	rec := s.StartWorkbenchSession(widgetM0ProbeSessionTitle, dir)
	if rec.ID != "" {
		if s.activeSessID() != rec.ID {
			s.switchSession(rec.ID)
		}
		return rec.ID
	}
	return s.activeSessID()
}

func (s *Shell) createInlineWidgetProbeDelivery(sessID, entryID, alias, title, caption, htmlSrc string) (artifact.DeliveryRecord, error) {
	a, err := s.artifactSvc.Create(artifact.CreateInput{
		Kind:          "html",
		Title:         title,
		MIME:          "text/html",
		Language:      "html",
		SessionID:     sessID,
		SourceEntryID: entryID,
		Author:        "agent",
		Note:          "Interactive HTML widget (window.sendPrompt ready)",
		Content:       []byte(htmlSrc),
	})
	if err != nil {
		return artifact.DeliveryRecord{}, err
	}
	return s.artifactSvc.RecordDelivery(artifact.DeliveryRecord{
		SessionID:  sessID,
		Role:       "assistant",
		EntryID:    entryID,
		Kind:       artifact.DeliveryArtifact,
		ArtifactID: a.ID,
		RevisionID: a.HeadRevisionID,
		Name:       title,
		MIME:       "text/html",
		Caption:    caption,
		Widget: &artifact.WidgetMeta{
			Version: 1,
			Alias:   alias,
			Display: "inline",
		},
	})
}

func (s *Shell) runInlineWidgetM0ProbeCommand(rawCmd string) (string, error) {
	if s == nil || s.artifactSvc == nil {
		return "", fmt.Errorf("artifact service unavailable")
	}
	cmd := strings.TrimSpace(rawCmd)
	low := strings.ToLower(cmd)

	switch {
	case low == "refund":
		s.ShowConsole("cli")
		s.consoleSwitchView(cViewChat)
		sid := s.ensureWidgetM0ProbeWorkbenchSession()
		s.clearSmartSuggestions(true)
		s.evictInlineWidgetsForSession(sid)
		_ = s.artifactSvc.DeleteSessionWidgetStates(sid)

		entryID := "m0-refund-turn-1"
		d1, err := s.createInlineWidgetProbeDelivery(sid, entryID, "refund-by-channel", "渠道季度退款单数增量对比", "点击柱子下钻常规周与促销周明细", m0RefundDeltaChartHTML)
		if err != nil {
			return "", err
		}
		d2, err := s.createInlineWidgetProbeDelivery(sid, entryID, "refund-rate-breakdown", "本季度总退款率与促销周构成", "独立排除促销周并支持带筛选追问", m0RefundRateChartHTML)
		if err != nil {
			return "", err
		}
		uMsg := &message{id: s.nextMsgID(), role: roleUser, text: "哪个渠道导致本季度退款上升？如果排除促销周，结论还成立吗？", done: true}
		aMsg := &message{
			id:      s.nextMsgID(),
			role:    roleAgent,
			entryID: entryID,
			done:    true,
			parts:   []agent.MessagePart{deliveryPart(d1), deliveryPart(d2)},
			text: "本季度退款上升主要由 **渠道 A 的促销周** 驱动（单季增加 **+30 单**）；若排除促销周，渠道 A 常规周增量为 **0**，反而是 **渠道 B 常规周增加了 +10 单**。\n\n" +
				"```al-widget\nrefund-by-channel\n```\n\n" +
				"从整体费率口径看，包含促销周时本季度总退款率为 **5.36%（75 / 1400）**；排除促销周后回落至 **2.91%（32 / 1100）**。你可以直接在下方切换口径并点击追问：\n\n" +
				"```al-widget\nrefund-rate-breakdown\n```\n\n" +
				"以上两张图的状态各自独立保存，展开或切换会话后均会自动恢复。",
		}
		s.chat.msgs = []*message{uMsg, aMsg}
		wbExt(s).stickToBottom = false
		if wbExt(s).scrollState != nil {
			wbExt(s).scrollState.ScrollTo(0, 0)
		}
		s.prewarmInlineWidgetWindowIfNeeded()
		s.invalidate()
		return fmt.Sprintf("seeded refund benchmark in session %s (d1=%s d2=%s)", sid, d1.ID, d2.ID), nil

	case low == "interact_refund":
		sid := normalizeSessID(s.activeSessID())
		mgr := s.inlineWidgets()
		mgr.mu.Lock()
		var list []*inlineWidgetInstance
		for _, inst := range mgr.instances {
			if normalizeSessID(inst.key.SessionID) == sid && inst.view != nil && !inst.view.IsDestroyed() {
				list = append(list, inst)
			}
		}
		mgr.mu.Unlock()
		if len(list) == 0 {
			return "", fmt.Errorf("no live mounted inline widgets in active session %s", sid)
		}
		for _, inst := range list {
			wv := inst.view
			go func(p *mygo.Page) {
				_, _ = p.Eval(`(function(){
					var t = document.getElementById("promo-toggle");
					if (t && !t.checked) { t.click(); }
					var barB = document.getElementById("bar-ch-B");
					if (barB) { barB.dispatchEvent(new MouseEvent("click", {bubbles:true})); }
				})()`)
			}(wv.Page())
		}
		// Simulate the user's follow-up proposal confirmation flow on Chart 2.
		s.resetWidgetPromptCooldownForTest(sid)
		s.handleInteractiveWidgetPrompt(sid, "本季度总退款率与促销周构成", "排除促销周后总退款率降到了 2.91%，渠道 B 常规周上升 10 单的具体原因是什么？", `{"chart":"rate","excludePromoWeek":true,"rate":"2.91%","numerator":32,"denominator":1100}`)
		return fmt.Sprintf("triggered filter interaction across %d mounted widgets", len(list)), nil

	case low == "ratchet_and_shrink":
		s.ShowConsole("cli")
		s.consoleSwitchView(cViewChat)
		sid := s.ensureWidgetM0ProbeWorkbenchSession()
		s.clearSmartSuggestions(true)
		s.evictInlineWidgetsForSession(sid)

		entryID := "m0-height-turn-2"
		dShrink, err := s.createInlineWidgetProbeDelivery(sid, entryID, "shrink-box", "动态高度回缩探针 (460px → 148px)", "验证包裹根节点折叠回缩无空白残留", m0ShrinkProbeHTML)
		if err != nil {
			return "", err
		}
		dRatchet, err := s.createInlineWidgetProbeDelivery(sid, entryID, "ratchet-100vh", "100vh 棘轮死循环防护探针", "验证 3 次宿主改高后自动锁定高度", m0Ratchet100vhProbeHTML)
		if err != nil {
			return "", err
		}
		uMsg := &message{id: s.nextMsgID(), role: roleUser, text: "验证高度折叠回缩与 100vh 死循环锁高防护", done: true}
		aMsg := &message{
			id:      s.nextMsgID(),
			role:    roleAgent,
			entryID: entryID,
			done:    true,
			parts:   []agent.MessagePart{deliveryPart(dShrink), deliveryPart(dRatchet)},
			text: "探针 1：可折叠面板（点击按钮从 `460px` 收缩至 `148px`）：\n\n```al-widget\nshrink-box\n```\n\n" +
				"探针 2：恶意 `100vh + 24px` 节点（应在 3 次调整内自动锁死高度并显示展开栏）：\n\n```al-widget\nratchet-100vh\n```",
		}
		s.chat.msgs = []*message{uMsg, aMsg}
		s.invalidate()
		return "seeded shrink & 100vh ratchet probes", nil

	case low == "shrink_toggle":
		sid := normalizeSessID(s.activeSessID())
		mgr := s.inlineWidgets()
		mgr.mu.Lock()
		for _, inst := range mgr.instances {
			if normalizeSessID(inst.key.SessionID) == sid && inst.view != nil && !inst.view.IsDestroyed() {
				go func(p *mygo.Page) {
					_, _ = p.Eval(`var b=document.getElementById("btn-collapse"); if(b) b.click();`)
				}(inst.view.Page())
			}
		}
		mgr.mu.Unlock()
		return "toggled shrink accordion", nil

	case low == "expand_first":
		sid := s.activeSessID()
		for _, m := range s.chat.msgs {
			if m != nil && m.role == roleAgent {
				for _, p := range m.parts {
					if isInlineWidgetPart(p) {
						inst := s.ensureInlineWidgetInstance(sid, p)
						s.expandInlineWidget(sid, p, inst)
						return "expanded widget " + p.Name, nil
					}
				}
			}
		}
		return "", fmt.Errorf("no inline widget found to expand")

	case low == "close_expand":
		if s.artifactUI != nil && s.artifactUI.board != nil {
			s.artifactUI.board.closeWeb()
		}
		s.console.wbRightOpen = false
		s.invalidateRight()
		s.invalidate()
		return "closed expanded preview", nil

	case low == "rehydrate":
		sid := s.activeSessID()
		s.evictInlineWidgetsForSession(sid)
		s.invalidate()
		return "evicted live inline widgets for cold SQLite state rehydration in session " + sid, nil

	case low == "hide_console":
		s.HideConsole()
		return "hid console window", nil

	case low == "history_50":
		s.ShowConsole("cli")
		s.consoleSwitchView(cViewChat)
		sid := s.ensureWidgetM0ProbeWorkbenchSession()
		s.clearSmartSuggestions(true)
		s.evictInlineWidgetsForSession(sid)

		msgs := make([]*message, 0, 100)
		for i := 1; i <= 50; i++ {
			entryID := fmt.Sprintf("m0-50-entry-%02d", i)
			alias := fmt.Sprintf("chart-%02d", i)
			title := fmt.Sprintf("历史趋势样本 #%02d", i)
			htmlSrc := fmt.Sprintf(m0History50ItemTemplate, i, i, 28+(i*7)%65, 35+(i*11)%58)
			d, err := s.createInlineWidgetProbeDelivery(sid, entryID, alias, title, "50 图池化回收与定时器销毁压测", htmlSrc)
			if err != nil {
				return "", err
			}
			msgs = append(msgs,
				&message{id: s.nextMsgID(), role: roleUser, text: fmt.Sprintf("样本提问 #%02d", i), done: true},
				&message{
					id:      s.nextMsgID(),
					role:    roleAgent,
					entryID: entryID,
					done:    true,
					parts:   []agent.MessagePart{deliveryPart(d)},
					text:    fmt.Sprintf("第 %02d 组样本分析结论：\n\n```al-widget\n%s\n```", i, alias),
				},
			)
		}
		s.chat.msgs = msgs
		s.invalidate()
		return "seeded 50-widget history in session " + sid, nil

	case strings.HasPrefix(low, "scroll:"):
		arg := strings.TrimPrefix(low, "scroll:")
		mgr := s.inlineWidgets()
		mgr.mu.Lock()
		st := mgr.activeViewport.scrollState
		mgr.mu.Unlock()
		if st == nil {
			st = wbExt(s).scrollState
		}
		if st == nil {
			return "", fmt.Errorf("no active scrollState")
		}
		targetY := float32(0)
		switch arg {
		case "max", "bottom":
			targetY = math.MaxFloat32
		case "mid", "middle":
			targetY = st.MaxY() * 0.5
		default:
			fv, perr := strconv.ParseFloat(arg, 32)
			if perr != nil {
				return "", perr
			}
			targetY = float32(fv)
		}
		wbExt(s).stickToBottom = false
		st.ScrollTo(0, targetY)
		s.evaluateInlineWidgetViewport()
		s.invalidate()
		return fmt.Sprintf("scrolled to %.1f (cur=%.1f max=%.1f)", targetY, st.Y(), st.MaxY()), nil

	case low == "telemetry":
		sid := normalizeSessID(s.activeSessID())
		mgr := s.inlineWidgets()
		type instStat struct {
			DeliveryID    string  `json:"delivery_id"`
			Title         string  `json:"title"`
			Live          bool    `json:"live"`
			Ready         bool    `json:"ready"`
			Evicted       bool    `json:"evicted"`
			Expanded      bool    `json:"expanded"`
			RatchetLocked bool    `json:"ratchet_locked"`
			Overflow      bool    `json:"overflow"`
			Height        float32 `json:"height"`
			LoadCount     int     `json:"load_count"`
			Epoch         uint64  `json:"epoch"`
			InViewport    bool    `json:"in_viewport"`
			SavedModel    string  `json:"saved_model,omitempty"`
		}
		var stats []instStat
		liveCount := 0
		mgr.mu.Lock()
		for _, inst := range mgr.instances {
			if normalizeSessID(inst.key.SessionID) != sid {
				continue
			}
			live := inst.view != nil && !inst.view.IsDestroyed()
			if live {
				liveCount++
			}
			savedModel := ""
			if s.artifactSvc != nil {
				if rec, err := s.artifactSvc.GetWidgetState(inst.key.SessionID, inst.key.DeliveryID, inst.key.RevisionID); err == nil && len(rec.ModelContent) > 0 {
					savedModel = string(rec.ModelContent)
				}
			}
			stats = append(stats, instStat{
				DeliveryID:    inst.key.DeliveryID,
				Title:         inst.title,
				Live:          live,
				Ready:         inst.readySig.Peek(),
				Evicted:       inst.evictedSig.Peek(),
				Expanded:      inst.expandedInPreview,
				RatchetLocked: inst.ratchetLockedSig.Peek(),
				Overflow:      inst.overflowSig.Peek(),
				Height:        inst.heightSig.Peek(),
				LoadCount:     inst.loadCount,
				Epoch:         inst.epoch,
				InViewport:    inst.inViewport,
				SavedModel:    savedModel,
			})
		}
		vp := mgr.activeViewport
		mgr.mu.Unlock()
		sort.Slice(stats, func(i, j int) bool {
			return stats[i].DeliveryID < stats[j].DeliveryID
		})
		scrollY, scrollMaxY := float32(0), float32(0)
		if vp.scrollState != nil {
			scrollY = vp.scrollState.Y()
			scrollMaxY = vp.scrollState.MaxY()
		}
		payload := map[string]any{
			"session_id":              sid,
			"enabled":                 s.IsInlineHTMLWidgetsEnabled(),
			"pool_cap":                s.inlineWidgetPoolCap(),
			"total_instances":         len(stats),
			"active_live_webviews":    liveCount,
			"scroll_y":                scrollY,
			"scroll_max_y":            scrollMaxY,
			"draft_text":              s.DraftText(s.DraftSessionID()),
			"has_staged_widget_state": s.hasStagedWidgetState(sid),
			"instances":               stats,
		}
		raw, _ := json.Marshal(payload)
		return string(raw), nil

	case low == "cleanup":
		var probeID string
		for _, rec := range s.sess.records {
			if rec.Title == widgetM0ProbeSessionTitle {
				probeID = rec.ID
				break
			}
		}
		if probeID != "" {
			s.evictInlineWidgetsForSession(probeID)
			s.clearStagedWidgetFollowUpState(probeID)
			_ = s.artifactSvc.DeleteSessionWidgetStates(probeID)
			s.SetDraftText(probeID, "")
			_, _ = s.deleteWorkbenchSession(probeID)
		}
		if s.artifactUI != nil && s.artifactUI.board != nil {
			s.artifactUI.board.closeWeb()
		}
		s.console.wbRightOpen = false
		s.invalidateRight()
		s.invalidate()
		return "cleaned up M0 widget probe session", nil

	default:
		return "", fmt.Errorf("unknown widget_m0_probe command %q", rawCmd)
	}
}

const m0RefundDeltaChartHTML = `<div class="al-card" style="display:flex;flex-direction:column;gap:10px">
  <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:8px">
    <div>
      <div style="font-weight:650;font-size:14px">季度退款单数增量（本季 vs 上季）</div>
      <div id="headline" style="font-size:12px;color:var(--al-muted)">默认口径：渠道 A 增加 +30 单（促销周驱动），渠道 B 增加 +10 单</div>
    </div>
    <label style="display:inline-flex;align-items:center;gap:6px;font-size:12.5px;font-weight:500;cursor:pointer;padding:4px 10px;border-radius:999px;background:var(--al-surface)">
      <input id="promo-toggle" type="checkbox"> 排除促销周
    </label>
  </div>
  <svg id="chart-svg" viewBox="0 0 560 156" style="width:100%;height:auto;display:block"></svg>
  <div id="drill-detail" style="font-size:12px;padding:8px 10px;border-radius:8px;background:var(--al-surface);color:var(--al-ink2)" class="tabular-nums"></div>
</div>
<script>
(function(){
  var data = {
    A: { name: "渠道 A", prevReg: 12, prevPromo: 8, curReg: 12, curPromo: 38, color: "var(--al-series-1)" },
    B: { name: "渠道 B", prevReg: 10, prevPromo: 5, curReg: 20, curPromo: 5,  color: "var(--al-series-2)" }
  };
  var saved = window.widgetState || {};
  var mc = saved.modelContent || {};
  var pc = saved.privateContent || {};
  var excludePromo = !!mc.excludePromoWeek;
  var selected = (pc.selectedChannel === "B") ? "B" : "A";

  var toggle = document.getElementById("promo-toggle");
  var svg = document.getElementById("chart-svg");
  var headline = document.getElementById("headline");
  var detail = document.getElementById("drill-detail");
  toggle.checked = excludePromo;

  function deltaOf(ch) {
    var d = data[ch];
    if (excludePromo) return d.curReg - d.prevReg;
    return (d.curReg + d.curPromo) - (d.prevReg + d.prevPromo);
  }

  function persist() {
    window.setWidgetState({
      modelContent: { chart: "refund-by-channel", excludePromoWeek: excludePromo, deltaA: deltaOf("A"), deltaB: deltaOf("B"), driver: deltaOf("A") >= deltaOf("B") ? "A" : "B" },
      privateContent: { selectedChannel: selected }
    });
  }

  function render() {
    var dA = deltaOf("A"), dB = deltaOf("B");
    headline.textContent = excludePromo
      ? "已排除促销周：渠道 A 增量变为 0 单，渠道 B 常规周增加 +10 单（结论转向渠道 B）"
      : "全量口径：渠道 A 增加 +30 单，渠道 B 增加 +10 单（点击柱子查看常规/促销拆分）";
    var maxV = 35;
    function barRow(ch, idx, val) {
      var y = 22 + idx * 62;
      var w = Math.max(8, Math.round((val / maxV) * 340));
      var isSel = selected === ch;
      var stroke = isSel ? "var(--al-ink)" : "transparent";
      return '<g id="bar-ch-' + ch + '" style="cursor:pointer">' +
        '<text x="8" y="' + (y + 24) + '" fill="var(--al-ink)" font-size="13" font-weight="600">' + data[ch].name + (isSel ? ' ●' : '') + '</text>' +
        '<rect x="92" y="' + y + '" width="360" height="36" rx="8" fill="var(--al-surface)"/>' +
        '<rect x="92" y="' + y + '" width="' + w + '" height="36" rx="8" fill="' + data[ch].color + '" stroke="' + stroke + '" stroke-width="2"/>' +
        '<text x="' + (104 + w) + '" y="' + (y + 23) + '" fill="var(--al-ink)" font-size="13" font-weight="700">+' + val + ' 单</text>' +
      '</g>';
    }
    svg.innerHTML = barRow("A", 0, dA) + barRow("B", 1, dB);
    ["A", "B"].forEach(function(ch){
      var el = document.getElementById("bar-ch-" + ch);
      if (el) el.addEventListener("click", function(){ selected = ch; render(); persist(); });
    });
    var sd = data[selected];
    detail.textContent = sd.name + " 下钻明细 · 常规周：" + sd.prevReg + " → " + sd.curReg + " 单（+" + (sd.curReg - sd.prevReg) + "）｜促销周：" +
      sd.prevPromo + " → " + sd.curPromo + " 单（+" + (sd.curPromo - sd.prevPromo) + (excludePromo ? "，当前已剔除" : "") + "）";
  }

  toggle.addEventListener("change", function(){
    excludePromo = !!toggle.checked;
    render();
    persist();
  });
  render();
})();
</script>`

const m0RefundRateChartHTML = `<div class="al-card" style="display:flex;flex-direction:column;gap:10px">
  <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:8px">
    <div>
      <div style="font-weight:650;font-size:14px">本季度总退款率（退款单数 / 支付单数）</div>
      <div id="rate-sub" style="font-size:12px;color:var(--al-muted)" class="tabular-nums"></div>
    </div>
    <div style="display:flex;align-items:center;gap:8px">
      <label style="display:inline-flex;align-items:center;gap:6px;font-size:12.5px;font-weight:500;cursor:pointer;padding:4px 10px;border-radius:999px;background:var(--al-surface)">
        <input id="promo-toggle" type="checkbox"> 排除促销周
      </label>
      <button id="ask-btn" type="button" class="al-btn al-btn-primary">按当前筛选追问</button>
    </div>
  </div>
  <div style="display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:8px" class="tabular-nums">
    <div style="padding:10px;border-radius:9px;background:var(--al-surface)">
      <div style="font-size:11px;color:var(--al-muted)">总退款率</div>
      <div id="kpi-rate" style="font-size:18px;font-weight:750;color:var(--al-primary)">5.36%</div>
    </div>
    <div style="padding:10px;border-radius:9px;background:var(--al-surface)">
      <div style="font-size:11px;color:var(--al-muted)">渠道 A 费率</div>
      <div id="kpi-a" style="font-size:16px;font-weight:650">6.25%</div>
    </div>
    <div style="padding:10px;border-radius:9px;background:var(--al-surface)">
      <div style="font-size:11px;color:var(--al-muted)">渠道 B 费率</div>
      <div id="kpi-b" style="font-size:16px;font-weight:650">4.17%</div>
    </div>
  </div>
</div>
<script>
(function(){
  var saved = window.widgetState || {};
  var excludePromo = !!(saved.modelContent && saved.modelContent.excludePromoWeek);
  var toggle = document.getElementById("promo-toggle");
  var askBtn = document.getElementById("ask-btn");
  toggle.checked = excludePromo;

  function calc() {
    if (excludePromo) {
      return { num: 32, den: 1100, rate: "2.91%", a: "2.00% (12/600)", b: "4.00% (20/500)" };
    }
    return { num: 75, den: 1400, rate: "5.36%", a: "6.25% (50/800)", b: "4.17% (25/600)" };
  }

  function persist() {
    var c = calc();
    window.setWidgetState({
      modelContent: { chart: "refund-rate-breakdown", excludePromoWeek: excludePromo, rate: c.rate, numerator: c.num, denominator: c.den },
      privateContent: { lastToggled: excludePromo ? "excluded" : "included" }
    });
  }

  function render() {
    var c = calc();
    document.getElementById("kpi-rate").textContent = c.rate;
    document.getElementById("kpi-a").textContent = c.a;
    document.getElementById("kpi-b").textContent = c.b;
    document.getElementById("rate-sub").textContent = (excludePromo ? "常规周口径：" : "含促销周口径：") + c.num + " / " + c.den + " 单";
  }

  toggle.addEventListener("change", function(){
    excludePromo = !!toggle.checked;
    render();
    persist();
  });

  askBtn.addEventListener("click", function(){
    var c = calc();
    var q = excludePromo
      ? "排除促销周后总退款率变为 " + c.rate + "（" + c.num + "/" + c.den + "），请重点拆解渠道 B 常规周退款翻倍的原因。"
      : "当前含促销周总退款率为 " + c.rate + "（" + c.num + "/" + c.den + "），该如何设计促销周风控规则？";
    window.sendPrompt(q).catch(function(){});
  });

  render();
})();
</script>`

const m0ShrinkProbeHTML = `<div class="al-card">
  <div style="display:flex;justify-content:space-between;align-items:center">
    <strong>可折叠高度回缩测试</strong>
    <button id="btn-collapse" type="button" class="al-btn">折叠明细</button>
  </div>
  <div id="expandable-body" style="height:380px;margin-top:10px;border-radius:8px;background:var(--al-surface);display:flex;align-items:center;justify-content:center;color:var(--al-muted)">
    展开态内容区 (380px) — 折叠后外框应回缩至 ~148px 无底部大片空白
  </div>
</div>
<script>
(function(){
  var collapsed = false;
  var btn = document.getElementById("btn-collapse");
  var body = document.getElementById("expandable-body");
  btn.addEventListener("click", function(){
    collapsed = !collapsed;
    body.style.display = collapsed ? "none" : "flex";
    btn.textContent = collapsed ? "展开明细" : "折叠明细";
  });
})();
</script>`

const m0Ratchet100vhProbeHTML = `<div class="al-card" style="height:calc(100vh + 24px);display:flex;flex-direction:column;justify-content:space-between">
  <div><strong>100vh + 24px 棘轮防护探针</strong></div>
  <div style="font-size:12px;color:var(--al-muted)">此节点使用 calc(100vh + 24px)，宿主必须在 3 轮内检测死循环并自动锁死高度</div>
</div>`

const m0History50ItemTemplate = `<div class="al-card" style="display:flex;flex-direction:column;gap:8px">
  <div style="display:flex;justify-content:space-between;align-items:center">
    <strong>样本图表 #%02d</strong>
    <span id="tick" class="tabular-nums" style="font-size:11.5px;color:var(--al-muted)">tick 0</span>
  </div>
  <svg viewBox="0 0 480 86" style="width:100%%;height:auto">
    <rect x="0" y="10" width="%d%%" height="26" rx="6" fill="var(--al-series-1)"/>
    <rect x="0" y="46" width="%d%%" height="26" rx="6" fill="var(--al-series-3)"/>
  </svg>
</div>
<script>
(function(){
  var n = 0;
  var el = document.getElementById("tick");
  setInterval(function(){ n++; if(el && (n %% 15 === 0)) el.textContent = "样本 #%02d · frame " + n; }, 16);
})();
</script>`
