package shell

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/artifact"
	"agentlite/internal/theme"
)

const widgetPromptHostCooldown = 1200 * time.Millisecond

type stagedWidgetState struct {
	Title     string
	ModelJSON string
}

type widgetBridgeState struct {
	mu           sync.Mutex
	lastPromptAt map[string]time.Time
	staged       map[string]stagedWidgetState
	dirtySig     *ui.Signal[uint64]
}

var (
	widgetBridgeMu  sync.Mutex
	widgetBridgeMap = map[*Shell]*widgetBridgeState{}
)

func (s *Shell) widgetBridge() *widgetBridgeState {
	if s == nil {
		return nil
	}
	widgetBridgeMu.Lock()
	defer widgetBridgeMu.Unlock()
	st := widgetBridgeMap[s]
	if st == nil {
		st = &widgetBridgeState{
			lastPromptAt: map[string]time.Time{},
			staged:       map[string]stagedWidgetState{},
			dirtySig:     ui.NewSignal[uint64](0),
		}
		widgetBridgeMap[s] = st
	}
	return st
}

func (s *Shell) closeWidgetBridge() {
	if s == nil {
		return
	}
	widgetBridgeMu.Lock()
	delete(widgetBridgeMap, s)
	widgetBridgeMu.Unlock()
}

func (st *widgetBridgeState) bumpDirty() {
	if st != nil && st.dirtySig != nil {
		st.dirtySig.Set(st.dirtySig.Peek() + 1)
	}
}

func (s *Shell) allowWidgetPromptProposal(sessID string) bool {
	st := s.widgetBridge()
	if st == nil {
		return false
	}
	sid := normalizeSessID(sessID)
	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	if last, ok := st.lastPromptAt[sid]; ok && now.Sub(last) < widgetPromptHostCooldown {
		return false
	}
	st.lastPromptAt[sid] = now
	return true
}

func (s *Shell) resetWidgetPromptCooldownForTest(sessID string) {
	st := s.widgetBridge()
	if st == nil {
		return
	}
	st.mu.Lock()
	delete(st.lastPromptAt, normalizeSessID(sessID))
	st.mu.Unlock()
}

// isTrustedInteractiveWidgetDoc reports whether d was explicitly created via
// send_widget (and not an arbitrary workspace/imported .html file).
func (s *Shell) isTrustedInteractiveWidgetDoc(d *artifactDocState) bool {
	if s == nil || d == nil || d.kind != "html" {
		return false
	}
	// Workspace files opened from disk are never interactive widget deliveries.
	if strings.TrimSpace(d.relative) != "" || strings.TrimSpace(d.meta.WorkingPath) != "" {
		return false
	}
	if cur := d.current(); cur != nil {
		if strings.EqualFold(strings.TrimSpace(cur.rev.Author), "user") {
			return false
		}
		if strings.HasPrefix(strings.TrimSpace(cur.rev.Note), "Interactive HTML widget") {
			return true
		}
	}
	for _, r := range d.versions {
		if strings.EqualFold(strings.TrimSpace(r.Author), "user") {
			return false
		}
		if strings.HasPrefix(strings.TrimSpace(r.Note), "Interactive HTML widget") {
			return true
		}
	}
	if s.artifactSvc != nil && d.session != "" && d.meta.ID != "" {
		if list, err := s.artifactSvc.ListDeliveries(d.session); err == nil {
			for _, rec := range list {
				if rec.Role != "user" && rec.ArtifactID == d.meta.ID && rec.Widget != nil {
					return true
				}
			}
		}
	}
	return false
}

// watchPreviewWidgetPrompts pulls queued window.sendPrompt proposals directly
// over mygo.EvalAs without relying on loopback HTTP POSTs (which WebKit CSP
// blocks under `sandbox allow-scripts` opaque null origins on macOS 26.4).
func (s *Shell) watchPreviewWidgetPrompts(h *artifactHost, w *artifactWebView, targetSessID, widgetTitle string) {
	if s == nil || h == nil || w == nil || h.web != w || w.view == nil || w.view.IsDestroyed() || w.promptWatchActive {
		return
	}
	w.promptWatchActive = true
	gen := w.loadGen
	sourceSnap := h.doc.current()
	go func() {
		events, err := mygo.EvalAs[[]struct {
			Kind      string          `json:"kind"`
			Prompt    string          `json:"prompt"`
			ModelJSON json.RawMessage `json:"modelContent"`
		}](w.view.Page(), `(typeof window.__alAwaitHostEvents === "function") ? window.__alAwaitHostEvents() : new Promise(function(){})`)
		s.onMainNoInv(func() {
			if h.web != w || w.loadGen != gen || h.doc == nil || h.doc.host != h || h.doc.current() != sourceSnap || w.view == nil || w.view.IsDestroyed() {
				return
			}
			w.promptWatchActive = false
			if err != nil {
				return
			}
			for _, ev := range events {
				if ev.Kind == "prompt" && strings.TrimSpace(ev.Prompt) != "" {
					s.handleInteractiveWidgetPrompt(targetSessID, widgetTitle, ev.Prompt, string(ev.ModelJSON))
				}
			}
			// Re-arm immediately for future clicks while this exact document stays mounted.
			s.watchPreviewWidgetPrompts(h, w, targetSessID, widgetTitle)
		})
	}()
}

func compactValidatedJSON(raw string, maxBytes int) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" || len(trimmed) > maxBytes {
		return "", false
	}
	var parsed any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return "", false
	}
	if jsonDepth(parsed, 0) > 16 {
		return "", false
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parsed); err != nil {
		return "", false
	}
	out := strings.TrimSpace(buf.String())
	if out == "" || out == "null" || out == "{}" || out == "[]" || len(out) > maxBytes {
		return "", false
	}
	return out, true
}

func jsonDepth(v any, cur int) int {
	if cur > 17 {
		return cur
	}
	switch x := v.(type) {
	case map[string]any:
		best := cur + 1
		for _, val := range x {
			if d := jsonDepth(val, cur+1); d > best {
				best = d
			}
		}
		return best
	case []any:
		best := cur + 1
		for _, val := range x {
			if d := jsonDepth(val, cur+1); d > best {
				best = d
			}
		}
		return best
	default:
		return cur
	}
}

func (s *Shell) stageWidgetFollowUpState(sessID, title, rawModelJSON string) {
	st := s.widgetBridge()
	if st == nil {
		return
	}
	compact, ok := compactValidatedJSON(rawModelJSON, artifact.MaxWidgetStateBytes)
	if !ok {
		return
	}
	sid := normalizeSessID(sessID)
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = s.tr("图表筛选", "Widget filter")
	}
	st.mu.Lock()
	st.staged[sid] = stagedWidgetState{
		Title:     cleanTitle,
		ModelJSON: compact,
	}
	st.mu.Unlock()
	st.bumpDirty()
}

func (s *Shell) clearStagedWidgetFollowUpState(sessID string) {
	st := s.widgetBridge()
	if st == nil {
		return
	}
	sid := normalizeSessID(sessID)
	st.mu.Lock()
	_, existed := st.staged[sid]
	delete(st.staged, sid)
	st.mu.Unlock()
	if existed {
		st.bumpDirty()
	}
}

func (s *Shell) hasStagedWidgetState(sessID string) bool {
	st := s.widgetBridge()
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	_, ok := st.staged[normalizeSessID(sessID)]
	return ok
}

func (s *Shell) consumeSessionWidgetStatePrefix(sessID string) string {
	st := s.widgetBridge()
	if st == nil {
		return ""
	}
	sid := normalizeSessID(sessID)
	st.mu.Lock()
	item, ok := st.staged[sid]
	delete(st.staged, sid)
	st.mu.Unlock()
	if !ok || item.ModelJSON == "" {
		return ""
	}
	st.bumpDirty()
	safeTitle := strings.ReplaceAll(strings.ReplaceAll(item.Title, "\n", " "), "]", ")")
	safeJSON := strings.ReplaceAll(item.ModelJSON, "[/widget_state]", "")
	return fmt.Sprintf("[widget_state title=%q]\n%s\n[/widget_state]\n\n", safeTitle, safeJSON)
}

func summarizeWidgetModelJSON(raw string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err == nil && len(m) > 0 {
		var parts []string
		for k, v := range m {
			switch tv := v.(type) {
			case string:
				if len([]rune(tv)) <= 16 {
					parts = append(parts, fmt.Sprintf("%s=%s", k, tv))
				}
			case float64, bool:
				parts = append(parts, fmt.Sprintf("%s=%v", k, tv))
			}
			if len(parts) >= 3 {
				break
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, ", ")
		}
	}
	runes := []rune(raw)
	if len(runes) > 32 {
		return string(runes[:32]) + "…"
	}
	return raw
}

func (s *Shell) renderWidgetStateComposerPill() {
	if s == nil {
		return
	}
	st := s.widgetBridge()
	if st == nil {
		return
	}
	ui.Dynamic(func() {
		_ = st.dirtySig.Get()
		sid := normalizeSessID(s.activeSessID())
		st.mu.Lock()
		item, ok := st.staged[sid]
		st.mu.Unlock()
		if !ok || item.ModelJSON == "" {
			return
		}
		label := item.Title
		if sum := summarizeWidgetModelJSON(item.ModelJSON); sum != "" {
			label += " · " + sum
		}
		accent := s.consoleAccent()
		ui.Row().Key("al-widgetstate-pill").Style(
			style.Align(style.Center), style.Padding(2, 4, 2, 9), style.Gap(5), style.Radius(999),
			style.Background(accent.Container), style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.22)),
		).Children(func() {
			ui.Icon(lucide.LayoutTemplate()).Style(style.FontSize(12), style.TextColor(accent.OnContainer))
			ui.Text(label).Style(
				style.FontSize(11.5), style.FontWeight(550), style.TextColor(accent.OnContainer),
				style.MaxWidth(280), style.SingleLine(true),
			).Tooltip(item.ModelJSON)
			iconBtn("al-widgetstate-clear", s.tr("移除附带的图表筛选", "Remove attached widget filter"), iconClose, iconStyle{
				size: 18, iconPx: 11, fg: accent.OnContainer, hover: theme.SurfaceHigh,
			}).OnClick(func() {
				s.clearStagedWidgetFollowUpState(sid)
			})
		})
	})
}
