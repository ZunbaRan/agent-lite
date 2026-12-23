package shell

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/memory"
)

func TestControlBridgeLiveUnixRoundTrip(t *testing.T) {
	e := newEnv(t)
	tmpDir := t.TempDir()
	sockPath := control.DefaultSocketPath(tmpDir)
	t.Cleanup(func() { _ = os.Remove(sockPath) })

	// Pump fake backend events onto shell just like Shell.Run() does in production.
	donePump := make(chan struct{})
	go func() {
		defer close(donePump)
		for ev := range e.fake.Events() {
			ev := ev
			e.s.runOnUI(func() {
				e.s.applyEvent(ev)
			})
			if ev.Kind == agent.StatusChg && ev.Status == agent.Offline {
				return
			}
		}
	}()

	bridge := NewControlBridge(e.s, tmpDir, sockPath)
	srv, err := control.StartServer(sockPath, bridge)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()

	cli, err := control.NewUnixClient(sockPath)
	if err != nil {
		t.Fatalf("NewUnixClient: %v", err)
	}
	defer cli.Close()

	ctx := context.Background()

	// 1. Status check
	var st control.StatusResponse
	env, err := cli.Do(ctx, http.MethodGet, "/v1/status", nil, &st)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if env.Transport != control.TransportLive || st.ActiveSessionID != "main" {
		t.Fatalf("unexpected status: env=%+v st=%+v", env, st)
	}

	// 2. Mode switching
	var modeRes control.ModeResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/mode", control.ModeRequest{Mode: "board"}, &modeRes); err != nil {
		t.Fatalf("mode board: %v", err)
	}
	if modeRes.Mode != "board" {
		t.Fatalf("mode = %q, want board", modeRes.Mode)
	}
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/mode", control.ModeRequest{Mode: "chat"}, &modeRes); err != nil {
		t.Fatalf("mode chat: %v", err)
	}
	if modeRes.Mode != "chat" {
		t.Fatalf("mode = %q, want chat", modeRes.Mode)
	}

	// 3. Surface tear-out & dock-back (module + individual setting item)
	var surf control.SurfaceStatus
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/surface/tear-out", control.SurfaceActionRequest{ID: "setting:auto-approve-local"}, &surf); err != nil {
		t.Fatalf("tear-out setting: %v", err)
	}
	if !surf.TornOut || surf.ID != "setting:auto-approve-local" {
		t.Fatalf("unexpected tear-out status: %+v", surf)
	}
	var surfs control.SurfacesResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/surfaces", nil, &surfs); err != nil {
		t.Fatalf("list surfaces: %v", err)
	}
	if len(surfs.TornOut) == 0 {
		t.Fatalf("expected at least 1 torn-out surface")
	}
	var dockRes control.SurfaceDockResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/surface/dock", control.SurfaceActionRequest{ID: "setting:auto-approve-local"}, &dockRes); err != nil {
		t.Fatalf("dock setting: %v", err)
	}
	if !dockRes.Docked {
		t.Fatalf("expected docked=true")
	}

	// 4. Settings live mutation + side effect reflection
	var setItem control.SettingItemSnapshot
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/settings/auto-approve-local", control.SetSettingRequest{Value: false}, &setItem); err != nil {
		t.Fatalf("set auto-approve-local: %v", err)
	}
	if e.s.Settings().EffectiveAutoApproveLocal() {
		t.Fatalf("expected shell settings AutoApproveLocal=false after live IPC set")
	}

	// 5. Todos, Notes, Projects, Sessions
	var td apps.Todo
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/apps/todos", control.CreateTodoRequest{Title: "Verify bridge"}, &td); err != nil {
		t.Fatalf("create todo: %v", err)
	}
	if got := e.data.Todos.List(apps.FilterOpen); len(got) != 1 || got[0].Title != "Verify bridge" {
		t.Fatalf("expected todo persisted in Shell data, got %+v", got)
	}

	var proj memory.ProjectMeta
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/projects", control.CreateProjectRequest{Name: "Bridge Project", Isolated: true}, &proj); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if !e.s.mem.IsProjectIsolated(proj.ID) {
		t.Fatalf("expected project %q isolated", proj.ID)
	}
	var mnt control.ProjectMountResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/projects/"+proj.ID+"/mount", nil, &mnt); err == nil || !strings.Contains(err.Error(), "保密项目需在独立会话中打开") {
		t.Fatalf("expected vault mount onto main v1 session to be refused, got: %v", err)
	}
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/projects/"+proj.ID+"/scope", map[string]string{"scope": "personal"}, nil); err != nil {
		t.Fatalf("set project scope to personal: %v", err)
	}
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/projects/"+proj.ID+"/mount", nil, &mnt); err != nil {
		t.Fatalf("mount personal project: %v", err)
	}
	if len(mnt.Mounted) != 1 || mnt.Mounted[0] != proj.ID {
		t.Fatalf("unexpected mounted projects: %+v", mnt)
	}

	// 6. Session create, switch, delete
	var newSess control.SessionSummary
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/sessions/new", control.NewSessionRequest{Kind: "side", Title: "CLI Side"}, &newSess); err != nil {
		t.Fatalf("new session: %v", err)
	}
	if newSess.ID == "" || newSess.Kind != "side" {
		t.Fatalf("unexpected new session: %+v", newSess)
	}
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/sessions/switch", control.SwitchSessionRequest{ID: "main"}, nil); err != nil {
		t.Fatalf("switch main: %v", err)
	}
	if _, err := cli.Do(ctx, http.MethodDelete, "/v1/sessions/"+newSess.ID, nil, nil); err != nil {
		t.Fatalf("delete side session: %v", err)
	}

	// 7. Live Chat Send (sync round-trip through live Shell + Fake backend)
	var chatRes control.ChatSendResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/chat/send", control.ChatSendRequest{Text: "ping live shell"}, &chatRes); err != nil {
		t.Fatalf("chat send: %v", err)
	}
	if !strings.Contains(chatRes.Text, "ping live shell") {
		t.Fatalf("chat reply = %q, want contains 'ping live shell'", chatRes.Text)
	}

	// 8. Card open/list/close
	var cardSum control.CardSummary
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/cards/open", control.OpenCardRequest{ID: "todo:list"}, &cardSum); err != nil {
		t.Fatalf("open card: %v", err)
	}
	var closeRes control.CloseCardResponse
	if _, err := cli.Do(ctx, http.MethodPost, "/v1/cards/close", control.CloseCardRequest{ID: cardSum.Instance}, &closeRes); err != nil {
		t.Fatalf("close card: %v", err)
	}
	if closeRes.Closed != 1 {
		t.Fatalf("closed = %d, want 1", closeRes.Closed)
	}
}
