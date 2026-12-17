package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/store"
)

func TestArtifactManage_MCPTool(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	data, _ := apps.Open(dir, func() time.Time { return time.Date(2026, 12, 8, 23, 0, 0, 0, time.Local) })
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	ui := &fakeUI{answer: func(ConfirmRequest) bool { return true }}

	srv := New(data, capability.New(), ui)
	srv.SetMemoryStore(mem)
	var reopened string
	srv.SetArtifactCardOpener(func(c card.Card) {
		reopened = c.Title
	})

	// Seed one standalone Interactive UI card.
	ca, _ := data.Artifacts.RecordCard(card.Card{
		Title:  "合同要点卡片",
		Tone:   "iris",
		Blocks: []card.Block{{Type: "markdown", Text: "违约金 10%"}},
	}, "main", "")

	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.MCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// 1. save_file writes formal deliverable into project deliverables/.
	out, isErr := call(t, cs, "artifact_manage", map[string]any{
		"action": "save_file", "project_id": "xinghai-ma", "filename": "opinion.md", "content": "# Legal Opinion",
	})
	if isErr || !strings.Contains(out, "opinion.md") {
		t.Fatalf("save_file failed: isErr=%v out=%s", isErr, out)
	}

	// 2. list returns both standalone card and deliverable file.
	out, isErr = call(t, cs, "artifact_manage", map[string]any{"action": "list"})
	if isErr || !strings.Contains(out, "合同要点卡片") || !strings.Contains(out, "opinion.md") {
		t.Fatalf("list failed: isErr=%v out=%s", isErr, out)
	}

	// 3. reopen_card invokes opener callback cleanly.
	out, isErr = call(t, cs, "artifact_manage", map[string]any{"action": "reopen_card", "id": ca.ID})
	if isErr || reopened != "合同要点卡片" {
		t.Fatalf("reopen_card failed: isErr=%v reopened=%q out=%s", isErr, reopened, out)
	}

	// 4. delete is confirm-gated.
	ui.answer = func(ConfirmRequest) bool { return false }
	out, isErr = call(t, cs, "artifact_manage", map[string]any{"action": "delete", "kind": "card", "id": ca.ID})
	if isErr || !strings.Contains(out, "rejected by user") {
		t.Fatalf("expected delete rejection, got isErr=%v out=%s", isErr, out)
	}
	ui.answer = func(ConfirmRequest) bool { return true }
	out, isErr = call(t, cs, "artifact_manage", map[string]any{"action": "delete", "kind": "card", "id": ca.ID})
	if isErr || !strings.Contains(out, "已删除") {
		t.Fatalf("approved delete failed: isErr=%v out=%s", isErr, out)
	}
}

func artifactServer(t *testing.T) *Server {
	t.Helper()
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	s := New(data, capability.New(), &fakeUI{})
	s.SetMemoryStore(memory.Open(t.TempDir()))
	s.SetArtifactService(svc)
	return s
}

func scopedClient(t *testing.T, srv *mcp.Server, inv Invocation) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(WithInvocation(t.Context(), inv), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "scoped"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func toolResult(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("%s %v: %v", tool, args["action"], res.Content[0].(*mcp.TextContent).Text)
	}
	return res
}

func artifactCall(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) map[string]any {
	t.Helper()
	res := toolResult(t, cs, tool, args)
	out, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("missing structured response: %#v", res)
	}
	return out
}

// Revisions are pinned on read/open, stale writes fail, and restore appends history.
func TestArtifactManageRevisions(t *testing.T) {
	s := artifactServer(t)
	inv := Invocation{SessionID: "chat", TurnID: "turn", Principal: "editor"}
	s.SetInvocationResolver(func(context.Context) Invocation { return inv })
	opened := make(chan [4]string, 1)
	s.SetArtifactOpener(func(s, a, r, m string) { opened <- [4]string{s, a, r, m} })
	cs := connectInMemMCP(t, s.StudioMCP())
	var id string
	manage := func(act string, args map[string]any) map[string]any {
		t.Helper()
		if args == nil {
			args = map[string]any{}
		}
		args["action"], args["artifact_id"], args["session_id"] = act, id, "forged"
		return artifactCall(t, cs, "artifact_manage", args)
	}
	first := manage("create", map[string]any{"title": "Report", "kind": "markdown", "content": "# 一\n"})
	id = first["artifact_id"].(string)
	r1 := first["revision_id"].(string)
	a, err := s.artifactSvc.Get(id)
	if err != nil || a.SessionID != inv.SessionID || a.SourceEntryID != inv.TurnID || a.HeadRevisionID != r1 || a.MIME != "text/markdown" {
		t.Fatalf("bad record: %+v %v", a, err)
	}
	if got := manage("read", map[string]any{"max_bytes": 4}); got["content"] != "# " || got["truncated"] != true {
		t.Fatal(got)
	}
	r2 := manage("update", map[string]any{"expected_revision_id": r1, "content": "# 二\n"})["revision_id"].(string)
	for _, expected := range []string{"", r1} {
		msg, bad := call(t, cs, "artifact_manage", map[string]any{"action": "update", "artifact_id": id, "expected_revision_id": expected, "content": "oops"})
		if !bad || expected != "" && !strings.Contains(msg, "conflict") {
			t.Fatalf("stale update: %s", msg)
		}
	}
	if got := manage("read", nil); got["content"] != "# 二\n" || got["revision_id"] != r2 {
		t.Fatal(got)
	}
	if got := manage("read", map[string]any{"revision_id": r1}); got["content"] != "# 一\n" {
		t.Fatal(got)
	}
	diff := manage("diff", map[string]any{"from_revision_id": r1, "to_revision_id": r2})["diff"].(string)
	if !strings.Contains(diff, "@@") || !strings.Contains(diff, "-# 一\n+# 二") {
		t.Fatal(diff)
	}
	r3 := manage("restore", map[string]any{"revision_id": r1, "expected_revision_id": r2})["revision_id"].(string)
	if r3 == r1 || r3 == r2 || manage("read", nil)["content"] != "# 一\n" {
		t.Fatal("restore did not append a snapshot")
	}
	versions := manage("versions", nil)["versions"].([]any)
	if len(versions) != 3 || versions[0].(map[string]any)["parent_id"] != r2 {
		t.Fatal(versions)
	}
	for _, step := range [][2]string{{"settle", artifact.Settled}, {"unsettle", artifact.Working}} {
		if got := manage(step[0], nil); got["state"] != step[1] || got["revision_id"] != r3 {
			t.Fatal(got)
		}
	}
	manage("open", map[string]any{"mode": "code", "revision_id": r2})
	select {
	case got := <-opened:
		if got != [4]string{"chat", id, r2, "code"} {
			t.Fatal(got)
		}
	default:
		t.Fatal("missing open intent")
	}
	long := strings.Repeat("📌", 20000)
	manage("update", map[string]any{"expected_revision_id": r3, "content": long})
	if got := manage("read", map[string]any{"max_bytes": 999999}); got["truncated"] != true || got["content"] != long[:64<<10] {
		t.Fatal("read escaped the byte limit")
	}
	saved := manage("save_file", map[string]any{"filename": "old.md", "content": "snapshot"})
	data, err := os.ReadFile(saved["path"].(string))
	if err != nil || string(data) != "snapshot" {
		t.Fatalf("legacy file: %s %v", data, err)
	}
	data, err = s.artifactSvc.ReadContent(saved["artifact_id"].(string))
	if err != nil || string(data) != "snapshot" {
		t.Fatalf("registered file: %s %v", data, err)
	}
	if _, ok := s.Data.Artifacts.RecordCard(card.Card{Title: "Card", Blocks: []card.Block{{Type: "markdown", Text: "Hi"}}}, "chat", ""); !ok {
		t.Fatal("missing legacy card")
	}
	list := manage("list", nil)
	if len(list["cards"].([]any)) != 1 || len(list["files"].([]any)) != 1 || len(list["artifacts"].([]any)) != 2 {
		t.Fatal(list)
	}
}

// Reads and thread state changes must never consume comments for any principal.
func TestArtifactCommentCursors(t *testing.T) {
	s := artifactServer(t)
	a, err := s.artifactSvc.Create(artifact.CreateInput{Title: "shared", Content: []byte("draft")})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.artifactSvc.AddComment(artifact.CommentInput{ArtifactID: a.ID, Author: "user", Body: "revise"})
	if err != nil {
		t.Fatal(err)
	}
	cs := scopedClient(t, s.MCP(), Invocation{SessionID: "one", Principal: "bot"})
	comment := func(cs *mcp.ClientSession, act string) map[string]any {
		t.Helper()
		return artifactCall(t, cs, "artifact_comment", map[string]any{
			"action": act, "session_id": "two", "consumer_id": "other", "artifact_id": a.ID,
			"comment_id": c.ID, "thread_id": c.ThreadID, "seq": c.Seq, "body": "on it",
		})
	}
	if got := comment(cs, "list")["comments"].([]any); len(got) != 1 || got[0].(map[string]any)["comment_id"] != c.ID {
		t.Fatal(got)
	}
	if got := comment(cs, "read"); got["body"] != "revise" {
		t.Fatal(got)
	}
	unseen := func(cs *mcp.ClientSession) []any { return comment(cs, "unseen")["comments"].([]any) }
	if len(unseen(cs)) != 1 || len(unseen(cs)) != 1 {
		t.Fatal("read advanced cursor")
	}
	comment(cs, "resolve")
	if got := comment(cs, "read"); got["status"] != artifact.ThreadResolved || len(unseen(cs)) != 1 {
		t.Fatal(got)
	}
	comment(cs, "reopen")
	if got := comment(cs, "read"); got["status"] != artifact.ThreadOpen {
		t.Fatal(got)
	}
	comment(cs, "acknowledge")
	if len(unseen(cs)) != 0 {
		t.Fatal("explicit ack ignored")
	}
	for _, inv := range []Invocation{{SessionID: "two", Principal: "bot"}, {SessionID: "one", Principal: "other"}} {
		if len(unseen(scopedClient(t, s.MCP(), inv))) != 1 {
			t.Fatalf("ack leaked into %+v", inv)
		}
	}
	reply := comment(cs, "reply")
	if reply["author"] != "bot" || reply["reply_to"] != c.ID || reply["thread_id"] != c.ThreadID {
		t.Fatal(reply)
	}
	if got := unseen(cs); len(got) != 1 || got[0].(map[string]any)["comment_id"] != reply["comment_id"] {
		t.Fatal(got)
	}
	other, err := s.artifactSvc.Create(artifact.CreateInput{Title: "other"})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"resolve", "reply", "read"} {
		if _, bad := call(t, cs, "artifact_comment", map[string]any{"action": action, "artifact_id": other.ID, "thread_id": c.ThreadID, "comment_id": c.ID, "body": "wrong"}); !bad {
			t.Fatalf("cross-artifact %s", action)
		}
	}
}

// Both tools send exactly one persisted UI record and a four-field text receipt.
func TestMediaDelivery(t *testing.T) {
	s := artifactServer(t)
	root := s.memStore.Root()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 11, 7))); err != nil {
		t.Fatal(err)
	}
	payload := base64.StdEncoding.EncodeToString(buf.Bytes())
	for name, data := range map[string][]byte{"pic.png": buf.Bytes(), "file.txt": []byte(payload)} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.artifactSvc.Create(artifact.CreateInput{SessionID: "own", Title: "draft", Content: []byte(payload)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.artifactSvc.Update(artifact.UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: a.HeadRevisionID, Content: []byte("new")}); err != nil {
		t.Fatal(err)
	}
	events := make(chan artifact.DeliveryRecord, 8)
	s.SetDeliveryHandler(func(rec artifact.DeliveryRecord) { events <- rec })
	s.SetInvocationResolver(func(context.Context) Invocation { return Invocation{SessionID: "fallback"} })
	cs := scopedClient(t, s.MCP(), Invocation{SessionID: "own", TurnID: "turn", ToolCallID: "tc"})
	for _, tc := range []struct {
		tool, kind string
		args       map[string]any
	}{
		{"send_media", "image", map[string]any{"path": "pic.png"}},
		{"send_file", "file", map[string]any{"path": filepath.Join(root, "file.txt")}},
		{"send_media", "artifact", map[string]any{"artifact_id": a.ID, "revision_id": a.HeadRevisionID}},
		{"send_file", "artifact", map[string]any{"artifact_id": a.ID}},
	} {
		tc.args["caption"], tc.args["session_id"] = payload, "forged"
		tc.args["turn_id"], tc.args["tool_call_id"] = "forged", "forged"
		res := toolResult(t, cs, tc.tool, tc.args)
		if res.StructuredContent != nil || len(res.Content) != 1 {
			t.Fatalf("unexpected extra payload: %#v", res)
		}
		txt, ok := res.Content[0].(*mcp.TextContent)
		if !ok || len(txt.Text) > 256 || strings.Contains(txt.Text, payload) || strings.Contains(txt.Text, "base64") {
			t.Fatalf("not a compact receipt: %#v", res)
		}
		var receipt map[string]string
		if err := json.Unmarshal([]byte(txt.Text), &receipt); err != nil {
			t.Fatal(err)
		}
		var rec artifact.DeliveryRecord
		select {
		case rec = <-events:
		default:
			t.Fatal("missing delivery")
		}
		if rec.ID == "" || rec.SessionID != "own" || rec.Role != "assistant" || rec.EntryID != "turn" || rec.ToolCallID != "tc" || rec.Caption != payload || rec.Kind != tc.kind || rec.AssetID == "" {
			t.Fatalf("bad routing: %+v", rec)
		}
		if _, ok := receipt["artifact_id"]; !ok || len(receipt) != 4 || receipt["kind"] != tc.kind || receipt["name"] != rec.Name || receipt["delivery_id"] != rec.ID || receipt["artifact_id"] != rec.ArtifactID {
			t.Fatal(receipt)
		}
		if tc.kind == "image" && (rec.Width != 11 || rec.Height != 7 || rec.AssetID != artifact.Hash(buf.Bytes())) {
			t.Fatal(rec)
		}
		if tc.kind == "artifact" && (rec.ArtifactID != a.ID || (tc.tool == "send_media") != (rec.RevisionID == a.HeadRevisionID)) {
			t.Fatal(rec)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../outside", "sub/../pic.png", `..\pic.png`, outside, "escape", "."} {
		if _, bad := call(t, cs, "send_file", map[string]any{"path": path}); !bad {
			t.Fatalf("accepted %q", path)
		}
	}
	for _, who := range []string{"", "other"} {
		other := scopedClient(t, s.MCP(), Invocation{SessionID: who})
		for _, tool := range []string{"send_media", "send_file", "artifact_manage"} {
			args := map[string]any{"artifact_id": a.ID, "session_id": "own"}
			if tool == "artifact_manage" {
				args["action"] = "read"
			}
			if _, bad := call(t, other, tool, args); !bad {
				t.Fatalf("%q accessed another session's artifact via %s", who, tool)
			}
		}
	}
	if len(events) != 0 {
		t.Fatal("rejected call reached the UI")
	}
	for session, want := range map[string]int{"own": 4, "forged": 0, "fallback": 0, "other": 0} {
		got, err := s.artifactSvc.ListDeliveries(session)
		if err != nil || len(got) != want {
			t.Fatalf("%q: %d deliveries, want %d: %v", session, len(got), want, err)
		}
	}
}

// Even a malicious artifact title must not echo an image into a receipt.
func TestDeliveryEncodedTitle(t *testing.T) {
	s := artifactServer(t)
	cs := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "one"})
	payload := strings.Repeat("iVBORw0KGgoAAAANSUhEUg", 5)
	for _, title := range []string{payload, "data:image/png;base64," + payload} {
		a, err := s.artifactSvc.Create(artifact.CreateInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		res := toolResult(t, cs, "send_media", map[string]any{"artifact_id": a.ID})
		text := res.Content[0].(*mcp.TextContent).Text
		if strings.Contains(text, payload[:16]) || strings.Contains(text, "base64") {
			t.Fatal("encoded title leaked into receipt")
		}
	}
}

// Connections sharing a server keep their trusted destinations even during concurrent calls.
func TestArtifactConcurrentRouting(t *testing.T) {
	s := artifactServer(t)
	if err := os.WriteFile(filepath.Join(s.memStore.Root(), "report"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	clients := map[string]*mcp.ClientSession{}
	for _, id := range []string{"left", "right"} {
		clients[id] = scopedClient(t, s.MCP(), Invocation{SessionID: id})
	}
	done := make(chan error, 2)
	for id, cs := range clients {
		go func() {
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "send_file", Arguments: map[string]any{"path": "report", "caption": id, "session_id": "forged"}})
			if err == nil && res.IsError {
				t.Errorf("%s delivery rejected", id)
			}
			done <- err
		}()
	}
	for range clients {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	for id := range clients {
		recs, err := s.artifactSvc.ListDeliveries(id)
		if err != nil || len(recs) != 1 || recs[0].Caption != id {
			t.Fatalf("%s: %+v %v", id, recs, err)
		}
	}
}

// Workers may inspect records but cannot deliver, open, acknowledge or write.
func TestArtifactWorkerAccess(t *testing.T) {
	s := artifactServer(t)
	a, err := s.artifactSvc.Create(artifact.CreateInput{Title: "shared", Content: []byte("hello")})
	if err != nil {
		t.Fatal(err)
	}
	cs := scopedClient(t, s.WorkerMCP(), Invocation{SessionID: "worker"})
	if got, bad := call(t, cs, "artifact_manage", map[string]any{"action": "read", "artifact_id": a.ID}); bad || got != "hello" {
		t.Fatal(got)
	}
	for tool, actions := range map[string][]string{
		"artifact_manage":  {"save_file", "assign_project", "delete", "reopen_card", "create", "open", "update", "restore", "settle", "unsettle"},
		"artifact_comment": {"acknowledge", "reply", "resolve", "reopen"},
	} {
		for _, act := range actions {
			msg, bad := call(t, cs, tool, map[string]any{"action": act, "artifact_id": a.ID})
			if !bad || !strings.Contains(msg, "read-only") {
				t.Fatalf("%s %s: %s", tool, act, msg)
			}
		}
	}
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name == "send_file" || tool.Name == "send_media" {
			t.Errorf("worker exposes %s", tool.Name)
		}
	}
}
