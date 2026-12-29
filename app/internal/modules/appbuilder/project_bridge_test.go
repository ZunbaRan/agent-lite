package appbuilder

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/artifact"
)

type memProjectBridge struct {
	mu        sync.Mutex
	title     string
	members   []string
	todos     []ProjectTodoItem
	workItems []ProjectWorkItem
	artifacts []ProjectArtifactItem
}

func (b *memProjectBridge) ProjectInfo(_ context.Context, projectID string) (string, []string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if projectID != "t-launch" {
		return "", nil, false
	}
	return b.title, append([]string(nil), b.members...), true
}

func (b *memProjectBridge) ListTodos(_ context.Context, _ string) ([]ProjectTodoItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]ProjectTodoItem(nil), b.todos...), nil
}

func (b *memProjectBridge) MutateTodo(_ context.Context, _, actor, op string, item ProjectTodoItem) ([]ProjectTodoItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch op {
	case "add":
		item.ID = "td-" + strings.ToLower(strings.ReplaceAll(item.Title, " ", "-"))
		item.CreatedBy = actor
		b.todos = append(b.todos, item)
	case "toggle":
		for i := range b.todos {
			if b.todos[i].ID == item.ID {
				b.todos[i].Done = !b.todos[i].Done
			}
		}
	case "delete":
		out := b.todos[:0]
		for _, td := range b.todos {
			if td.ID != item.ID {
				out = append(out, td)
			}
		}
		b.todos = out
	}
	return append([]ProjectTodoItem(nil), b.todos...), nil
}

func (b *memProjectBridge) ListWorkItems(_ context.Context, _ string) ([]ProjectWorkItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]ProjectWorkItem(nil), b.workItems...), nil
}

func (b *memProjectBridge) MutateWorkItem(_ context.Context, _, actor, op string, item ProjectWorkItem) ([]ProjectWorkItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch op {
	case "create":
		if item.ID == "" {
			item.ID = "WI-1"
		}
		item.Status = "open"
		b.workItems = append(b.workItems, item)
	case "claim":
		for i := range b.workItems {
			if b.workItems[i].ID == item.ID {
				b.workItems[i].Status = "claimed"
				b.workItems[i].ClaimedBy = "@" + actor
				b.workItems[i].Touches = item.Touches
			}
		}
	case "release":
		for i := range b.workItems {
			if b.workItems[i].ID == item.ID {
				b.workItems[i].Status = item.Status
				b.workItems[i].ClaimedBy = ""
			}
		}
	}
	return append([]ProjectWorkItem(nil), b.workItems...), nil
}

func (b *memProjectBridge) ListArtifacts(_ context.Context, _ string) ([]ProjectArtifactItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]ProjectArtifactItem(nil), b.artifacts...), nil
}

func TestProjectBridgeRoleGovernanceLiveSSEAndTailoredUI(t *testing.T) {
	tmp := t.TempDir()
	artSvc, err := artifact.Open(filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("artifact.Open: %v", err)
	}
	defer artSvc.Close()

	bridge := &memProjectBridge{
		title:   "Q1 Multiplayer Launch",
		members: []string{"@xiaolin", "@bob"},
		artifacts: []ProjectArtifactItem{
			{ID: "art-canvas-1", Title: "Architecture Canvas", Kind: "canvas"},
		},
	}

	srv, err := NewServer(ServerConfig{
		ArtifactService: artSvc,
		ProjectBridge:   bridge,
		DataDir:         filepath.Join(tmp, "builder"),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	opened, _, err := srv.CreateOrUpdate(context.Background(), CreateOrUpdateInput{
		ProjectID: "t-launch",
		Author:    "xiaolin",
		Bundle: SourceBundle{
			AppID: "project-kanban",
			Title: "Project Sprint Kanban",
			Entry: "App.tsx",
			Files: map[string]string{
				"App.tsx": `import React from "react"; import { project } from "@builder/sdk"; export default function App() { return <div>{project.role()}</div>; }`,
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateOrUpdate: %v", err)
	}

	// Extract owner token from ViewURL (/app/<ownerTok>)
	parts := strings.Split(strings.TrimRight(opened.ViewURL, "/"), "/")
	ownerTok := parts[len(parts)-1]
	baseURL := strings.TrimSuffix(opened.ViewURL, "/app/"+ownerTok)

	// Enable LAN share as "viewer" first to test strict read-only & role-tailored UI
	lanURL, err := srv.EnableLANShare(opened.ArtifactID, true, "viewer", false)
	if err != nil {
		t.Fatalf("EnableLANShare(viewer): %v", err)
	}
	shareParts := strings.Split(strings.TrimRight(lanURL, "/"), "/")
	shareTok := shareParts[len(shareParts)-1]

	// 1. Verify Role-Tailored UI HTML & Frame Bootstrap for Viewer vs Owner
	resp, err := http.Get(baseURL + "/s/" + shareTok)
	if err != nil {
		t.Fatalf("GET viewer shell: %v", err)
	}
	viewerShellBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	viewerShell := string(viewerShellBytes)
	if !strings.Contains(viewerShell, `"guestRole":"viewer"`) || !strings.Contains(viewerShell, `tabsEl.style.display = "none"`) {
		t.Fatalf("expected role-tailored viewer shell to hide developer tabs")
	}

	fResp, err := http.Get(baseURL + "/s/" + shareTok + "/frame")
	if err != nil {
		t.Fatalf("GET viewer frame: %v", err)
	}
	frameBytes, _ := io.ReadAll(fResp.Body)
	_ = fResp.Body.Close()
	if !strings.Contains(string(frameBytes), `"role":"viewer"`) || !strings.Contains(string(frameBytes), `"projectId":"t-launch"`) {
		t.Fatalf("expected viewer frame bootstrap to carry role=viewer and projectId=t-launch, got:\n%s", string(frameBytes))
	}

	// 2. Open live SSE /project/stream as viewer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/_api/apps/"+shareTok+"/project/stream?token="+shareTok, nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	defer sseResp.Body.Close()
	sseEvents := make(chan ProjectChangeEvent, 4)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") {
				var ev ProjectChangeEvent
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
					sseEvents <- ev
				}
			}
		}
	}()

	callAPI := func(tok, method, path string, body any) (int, map[string]any) {
		var rdr io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		}
		req, _ := http.NewRequest(method, baseURL+"/_api/apps/"+tok+path, rdr)
		req.Header.Set("X-Builder-Token", tok)
		req.Header.Set("X-Builder-Actor", "xiaolin")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	// 3. Viewer can read context & artifacts (with addressable Thing deep links), CANNOT mutate todos or work-items!
	code, ctxBody := callAPI(shareTok, http.MethodGet, "/project/context", nil)
	if code != http.StatusOK || ctxBody["can_write"] != false || ctxBody["role"] != "viewer" {
		t.Fatalf("viewer context unexpected: code=%d body=%+v", code, ctxBody)
	}
	code, artBody := callAPI(shareTok, http.MethodGet, "/project/artifacts", nil)
	arts, _ := artBody["artifacts"].([]any)
	if code != http.StatusOK || len(arts) != 1 {
		t.Fatalf("viewer artifacts unexpected: code=%d body=%+v", code, artBody)
	}
	firstArt, _ := arts[0].(map[string]any)
	if firstArt["deep_link"] != "agentlite://project/t-launch/thing/art-canvas-1" {
		t.Fatalf("expected addressable Thing deep link, got %v", firstArt["deep_link"])
	}
	if code, _ := callAPI(shareTok, http.MethodPost, "/project/todos", map[string]any{"op": "add", "item": map[string]any{"title": "Blocked"}}); code != http.StatusForbidden {
		t.Fatalf("viewer todo mutation must return 403, got %d", code)
	}
	if code, _ := callAPI(shareTok, http.MethodPost, "/project/work-items", map[string]any{"op": "create", "item": map[string]any{"title": "Blocked"}}); code != http.StatusForbidden {
		t.Fatalf("viewer work-item mutation must return 403, got %d", code)
	}

	// 4. Owner adds a Todo & claims a WorkItem -> Viewer receives live SSE project_change events!
	code, todoRes := callAPI(ownerTok, http.MethodPost, "/project/todos", map[string]any{
		"op":   "add",
		"item": map[string]any{"title": "Ship Durable Rooms"},
	})
	if code != http.StatusOK || len(todoRes["todos"].([]any)) != 1 {
		t.Fatalf("owner add todo failed: code=%d res=%+v", code, todoRes)
	}

	select {
	case ev := <-sseEvents:
		if ev.ProjectID != "t-launch" || ev.Kind != "todos" {
			t.Fatalf("unexpected SSE event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for live SSE project_change event on viewer stream")
	}

	// 5. Switch LAN share role to "editor" -> Guest can now mutate WorkItems!
	if _, err := srv.EnableLANShare(opened.ArtifactID, true, "editor", false); err != nil {
		t.Fatalf("EnableLANShare(editor): %v", err)
	}
	code, wiRes := callAPI(shareTok, http.MethodPost, "/project/work-items", map[string]any{
		"op":   "create",
		"item": map[string]any{"id": "WI-7", "title": "Wire Canvas OpLog"},
	})
	if code != http.StatusOK || len(wiRes["work_items"].([]any)) != 1 {
		t.Fatalf("editor create work-item failed: code=%d res=%+v", code, wiRes)
	}
}
