package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/store"
)

type stubEarlySamplesCtrl struct {
	lastSess string
	lastReq  EarlySamplesRequest
}

func (c *stubEarlySamplesCtrl) ReportEarlySamples(_ context.Context, sessionID string, req EarlySamplesRequest) (string, error) {
	c.lastSess = sessionID
	c.lastReq = req
	return "published ok", nil
}

type stubTakeoverCtrl struct {
	lastSess string
	lastReq  TakeoverRequest
}

func (c *stubTakeoverCtrl) RequestTakeoverTool(_ context.Context, sessionID string, req TakeoverRequest) (TakeoverResult, error) {
	c.lastSess = sessionID
	c.lastReq = req
	return TakeoverResult{
		Completed:    true,
		HandbackNote: "已选企业版·年付",
		ResumedAt:    time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
	}, nil
}

func TestControlTools_ReportEarlySamplesAndRequestTakeoverBindTrustedSession(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	data, _ := apps.Open(dir, time.Now)
	srv := New(data, capability.New(), &fakeUI{})

	es := &stubEarlySamplesCtrl{}
	to := &stubTakeoverCtrl{}
	srv.SetEarlySamplesController(es)
	srv.SetTakeoverController(to)

	_, studio, _ := srv.SessionServersForKind("wb-trusted-42", "workbench", tmp)
	ct, st := mcp.NewInMemoryTransports()
	if _, err := studio.Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect StudioMCP: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "wave2-test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// 1. report_early_samples binds trusted session ID and strips spoofed session_id.
	res1, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "report_early_samples",
		Arguments: map[string]any{
			"session_id": "spoofed-session",
			"criteria":   "仅收录 2026 年可公开访问的开源框架",
			"samples": []map[string]any{
				{"title": "Alpha", "status": "included", "summary": "开源可运行"},
				{"title": "Beta", "status": "borderline", "summary": "仅预览版"},
			},
			"alternatives": []map[string]any{
				{"id": "ga", "label": "只要正式版", "steer_instruction": "只保留 GA 正式版", "affected_titles": []string{"Beta"}},
			},
		},
	})
	if err != nil || res1.IsError {
		t.Fatalf("report_early_samples failed: err=%v res=%+v", err, res1)
	}
	if es.lastSess != "wb-trusted-42" {
		t.Fatalf("expected trusted session wb-trusted-42, got %q", es.lastSess)
	}
	if len(es.lastReq.Samples) != 2 || len(es.lastReq.Alternatives) != 1 {
		t.Fatalf("unexpected parsed EarlySamplesRequest: %+v", es.lastReq)
	}

	// 2. request_takeover binds trusted session ID and returns structured TakeoverResult.
	res2, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "request_takeover",
		Arguments: map[string]any{
			"session_id":   "spoofed-session",
			"reason":       "需要手动完成 SSO 登录",
			"target_url":   "https://sso.example.com",
			"instructions": "请登录后点击交还",
		},
	})
	if err != nil || res2.IsError {
		t.Fatalf("request_takeover failed: err=%v res=%+v", err, res2)
	}
	if to.lastSess != "wb-trusted-42" || to.lastReq.TargetURL != "https://sso.example.com" {
		t.Fatalf("unexpected takeover invocation: sess=%q req=%+v", to.lastSess, to.lastReq)
	}
	var outText strings.Builder
	for _, c := range res2.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			outText.WriteString(tc.Text)
		}
	}
	var parsed TakeoverResult
	if err := json.Unmarshal([]byte(outText.String()), &parsed); err != nil {
		t.Fatalf("unmarshal takeover result %q: %v", outText.String(), err)
	}
	if !parsed.Completed || parsed.HandbackNote != "已选企业版·年付" {
		t.Fatalf("unexpected TakeoverResult: %+v", parsed)
	}
}
