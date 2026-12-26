package oabridge

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVelvetCanvasEndToEndDbCommentsAgentWakeAndCoexistence(t *testing.T) {
	tmp := t.TempDir()
	wakeCh := make(chan WakeEvent, 4)
	srv := NewServer(nil, filepath.Join(tmp, "downloads"), func(ev WakeEvent) {
		wakeCh <- ev
	})
	defer srv.Close()

	// 1. Open Whiteboard AND Velvet Canvas side-by-side in the same workspace
	wbDir := filepath.Join(tmp, "ws", "legacy-wb")
	cvDir := filepath.Join(tmp, "ws", "velvet-cv")

	wbRes, err := srv.Open(OpenRequest{
		Root:   wbDir,
		Type:   TypeWhiteboard,
		Title:  "原有白板",
		Create: true,
	})
	if err != nil {
		t.Fatalf("Open(whiteboard): %v", err)
	}
	cvRes, err := srv.Open(OpenRequest{
		Root:   cvDir,
		Type:   TypeCanvas,
		Title:  "Velvet 新画布",
		Create: true,
	})
	if err != nil {
		t.Fatalf("Open(canvas): %v", err)
	}

	if DetectType(wbDir) != TypeWhiteboard {
		t.Fatalf("DetectType(wbDir) = %q, want whiteboard", DetectType(wbDir))
	}
	if DetectType(cvDir) != TypeCanvas {
		t.Fatalf("DetectType(cvDir) = %q, want canvas", DetectType(cvDir))
	}
	if wbRes.Token == cvRes.Token {
		t.Fatalf("expected distinct artifact tokens")
	}

	lb := srv.LoopbackHandler(8799)

	// 2. Verify Velvet Canvas preserves Frame, Highlighter points, and multi-port Arrow bindings without wbcore mangling
	writePayload := map[string]any{
		"client": "test-client",
		"writes": []map[string]any{
			{
				"op":   "set",
				"path": "elements/hl_test",
				"data": map[string]any{
					"id":          "hl_test",
					"type":        "draw",
					"isHighlight": true,
					"x":           120,
					"y":           150,
					"points":      [][]float64{{0, 0, 0.5}, {80, 10, 0.6}},
					"color":       "yellow",
					"size":        "m",
					"dash":        "draw",
					"fill":        "none",
					"opacity":     1,
				},
			},
			{
				"op":   "set",
				"path": "elements/arr_port",
				"data": map[string]any{
					"id":             "arr_port",
					"type":           "arrow",
					"x":              0,
					"y":              0,
					"start":          map[string]any{"x": 130, "y": 220},
					"end":            map[string]any{"x": 430, "y": 220},
					"bend":           36,
					"routing":        "curved",
					"color":          "violet",
					"dash":           "solid",
					"size":           "m",
					"font":           "sans",
					"opacity":        1,
					"label":          "智能圆弧",
					"startBinding":   map[string]any{"shapeId": "n_input", "anchor": []float64{0.5, 0.5}, "side": "right", "offset": 0.4},
					"endBinding":     map[string]any{"shapeId": "n_core", "anchor": []float64{0.5, 0.5}},
					"arrowheadStart": "none",
					"arrowheadEnd":   "triangle",
				},
			},
		},
	}
	wbBytes, _ := json.Marshal(writePayload)
	wReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8799/canvas/"+cvRes.Token+"/_api/db/write", bytes.NewReader(wbBytes))
	wReq.Host = "127.0.0.1:8799"
	wRec := httptest.NewRecorder()
	lb.ServeHTTP(wRec, wReq)
	if wRec.Code != http.StatusOK {
		t.Fatalf("POST _api/db/write status=%d body=%s", wRec.Code, wRec.Body.String())
	}

	gReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8799/canvas/"+cvRes.Token+"/_api/db/get?path=elements/arr_port", nil)
	gReq.Host = "127.0.0.1:8799"
	gRec := httptest.NewRecorder()
	lb.ServeHTTP(gRec, gReq)
	if gRec.Code != http.StatusOK {
		t.Fatalf("GET _api/db/get status=%d", gRec.Code)
	}
	if !strings.Contains(gRec.Body.String(), `"startBinding"`) || !strings.Contains(gRec.Body.String(), `"bend":36`) {
		t.Fatalf("expected Velvet arrow fields preserved intact, got %s", gRec.Body.String())
	}

	mReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8799/canvas/"+cvRes.Token+"/_api/db/get?path=canvas/meta", nil)
	mReq.Host = "127.0.0.1:8799"
	mRec := httptest.NewRecorder()
	lb.ServeHTTP(mRec, mReq)
	if !strings.Contains(mRec.Body.String(), `"hl_test"`) || !strings.Contains(mRec.Body.String(), `"arr_port"`) {
		t.Fatalf("expected canvas/meta.order auto-synced, got %s", mRec.Body.String())
	}

	chk, err := srv.Check(cvDir)
	if err != nil || chk.Problems != 0 {
		t.Fatalf("Check(canvas) expected 0 problems, err=%v chk=%+v", err, chk)
	}

	svgReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8799/canvas/"+cvRes.Token+"/_api/canvas/export.svg", nil)
	svgReq.Host = "127.0.0.1:8799"
	svgRec := httptest.NewRecorder()
	lb.ServeHTTP(svgRec, svgReq)
	if svgRec.Code != http.StatusOK || !strings.Contains(svgRec.Body.String(), "<svg") {
		t.Fatalf("GET _api/canvas/export.svg failed: code=%d", svgRec.Code)
	}

	// Verify high-level AgentCanvasLayout + AgentCanvasSummary + AgentCanvasLint
	if _, err := srv.AgentCanvasLayout(cvDir, map[string]any{
		"title":     "并购审批流",
		"direction": "LR",
		"nodes": []map[string]any{
			{"id": "n1", "label": "尽调提交", "color": "blue"},
			{"id": "n2", "label": "合规审查", "kind": "diamond", "color": "violet"},
		},
		"edges": []map[string]any{
			{"from": "n1", "to": "n2", "label": "进入评审"},
		},
	}, false); err != nil {
		t.Fatalf("AgentCanvasLayout: %v", err)
	}
	if sum, err := srv.AgentCanvasSummary(cvDir); err != nil || sum == nil {
		t.Fatalf("AgentCanvasSummary: %v", err)
	}
	if lintRes, err := srv.AgentCanvasLint(cvDir, true); err != nil || lintRes == nil {
		t.Fatalf("AgentCanvasLint: %v", err)
	}

	// Verify spatial node-anchored comment with @Agent wakes Agent Lite with Velvet Canvas instructions
	cmtBody, _ := json.Marshal(map[string]any{
		"input": map[string]any{
			"anchor":   "node:n_core",
			"label":    "架构编排与拆解",
			"detail":   "架构编排与拆解",
			"location": map[string]any{"elementId": "n_core", "x": 540, "y": 220},
			"text":     "@Agent 帮我在右侧加一个 Redis 缓存节点并用折线连起来",
		},
	})
	cReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8799/canvas/"+cvRes.Token+"/_api/comments/create", bytes.NewReader(cmtBody))
	cReq.Host = "127.0.0.1:8799"
	cRec := httptest.NewRecorder()
	lb.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusOK {
		t.Fatalf("POST _api/comments/create status=%d body=%s", cRec.Code, cRec.Body.String())
	}

	select {
	case ev := <-wakeCh:
		if ev.ArtifactType != TypeCanvas {
			t.Fatalf("WakeEvent.ArtifactType = %q, want canvas", ev.ArtifactType)
		}
		if !strings.Contains(ev.Prompt, "canvas_lint") || !strings.Contains(ev.Prompt, "db/canvas/meta.json") {
			t.Fatalf("WakeEvent.Prompt missing Velvet Canvas schema hint:\n%s", ev.Prompt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for @Agent WakeEvent on Velvet Canvas comment")
	}
}
