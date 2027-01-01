package shell

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/lanhub"
	"agentlite/internal/readex"
	"agentlite/internal/theme"
	"agentlite/internal/uilab"
)

// readexCollabSession manages Pi Roam-style multiplayer co-reading on an
// Intelligent UI (Readex) workspace:
//   - Shared live <Lab> parameters with an explicit `[跟随讲解 | 独立试玩]`
//     (Follow Presenter vs Explore Independently) toggle per reader so two
//     teammates never unintentionally fight over the same slider.
//   - Shared append-only margin Q&A capsules across co-readers.
//   - Zero-install Web Co-Reading URL (`/collab/readex/<wsID>?token=...`) so
//     colleagues without Agent Lite installed can join in seconds via browser.
type readexCollabSession struct {
	WorkspaceID string
	ShareToken  string
	FollowMode  bool // true = follow incoming remote slider moves; false = explore independently
	Applying    bool // guard against re-broadcasting an incoming remote value update
	Room        *lanhub.Room
	PeerCount   int
}

type readexCollabHub struct {
	mu       sync.Mutex
	hub      *lanhub.Hub
	sessions map[string]*readexCollabSession // workspaceID ->
	modalWS  string                          // workspaceID whose share popover is open

	webLn   net.Listener
	webSrv  *http.Server
	webPort int
}

var (
	rxCollabMu  sync.Mutex
	rxCollabMap = map[*Shell]*readexCollabHub{}
)

func (s *Shell) readexCollab() *readexCollabHub {
	rxCollabMu.Lock()
	defer rxCollabMu.Unlock()
	ch, ok := rxCollabMap[s]
	if !ok {
		ch = &readexCollabHub{
			hub:      lanhub.NewHub(),
			sessions: map[string]*readexCollabSession{},
		}
		rxCollabMap[s] = ch
	}
	return ch
}

func newReadexShareToken() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// StartReadexLANShare starts (or returns) a live multiplayer co-reading room
// and zero-install Web portal for ws.
func (s *Shell) StartReadexLANShare(ws readex.Workspace) (*readexCollabSession, string, error) {
	ch := s.readexCollab()
	ch.mu.Lock()
	if cur, ok := ch.sessions[ws.ID]; ok && cur.Room != nil {
		url := ch.webURLForLocked(ws.ID, cur.ShareToken)
		ch.mu.Unlock()
		return cur, url, nil
	}
	if err := ch.ensureWebPortalLocked(s); err != nil {
		ch.mu.Unlock()
		return nil, "", err
	}
	tok := newReadexShareToken()
	hostMember := s.shellLocalMember()
	sess := &readexCollabSession{
		WorkspaceID: ws.ID,
		ShareToken:  tok,
		FollowMode:  true,
	}
	rm, err := ch.hub.CreateRoom(lanhub.RoomSpec{
		RoomID:      "readex-" + ws.ID,
		ModuleID:    readexModuleID,
		Kind:        "collab",
		Name:        ws.Title,
		HostID:      hostMember.Handle,
		HostName:    hostMember.DisplayName,
		DefaultRole: "editor",
		ShareToken:  tok,
		OnPeersChanged: func(peers []lanhub.Participant) {
			ch.mu.Lock()
			sess.PeerCount = len(peers)
			ch.mu.Unlock()
			s.onMainNoInv(func() {
				s.readexState().bumpWorkspaceRev()
			})
		},
		OnRoomEvent: func(peer lanhub.Participant, ev lanhub.RoomEvent) map[string]any {
			switch ev.Kind {
			case "readex.lab_values":
				if len(ev.Payload) > 0 {
					labID, _ := ev.Payload["lab_id"].(string)
					vals, _ := ev.Payload["values"].(map[string]any)
					if len(vals) > 0 {
						s.onMain(func() {
							s.ApplyRemoteReadexLabValues(ws.ID, labID, peer.Name, vals)
						})
					}
				}
			}
			return map[string]any{"ok": true}
		},
	}, false)
	if err != nil {
		ch.mu.Unlock()
		return nil, "", err
	}
	sess.Room = rm
	ch.sessions[ws.ID] = sess
	url := ch.webURLForLocked(ws.ID, tok)
	ch.mu.Unlock()
	s.readexState().bumpWorkspaceRev()
	return sess, url, nil
}

// StopReadexLANShare closes the live co-reading room for wsID.
func (s *Shell) StopReadexLANShare(wsID string) {
	ch := s.readexCollab()
	ch.mu.Lock()
	sess := ch.sessions[wsID]
	delete(ch.sessions, wsID)
	ch.mu.Unlock()
	if sess != nil && sess.Room != nil {
		ch.hub.CloseRoom(sess.Room.ID())
	}
	s.readexState().bumpWorkspaceRev()
}

// SetReadexFollowMode switches between Follow Presenter (`true`) and Explore Independently (`false`).
func (s *Shell) SetReadexFollowMode(wsID string, follow bool) {
	ch := s.readexCollab()
	ch.mu.Lock()
	sess, ok := ch.sessions[wsID]
	if !ok {
		sess = &readexCollabSession{WorkspaceID: wsID, FollowMode: follow}
		ch.sessions[wsID] = sess
	} else {
		sess.FollowMode = follow
	}
	ch.mu.Unlock()
	s.readexState().bumpWorkspaceRev()
}

// ReadexFollowMode reports whether wsID currently follows remote presenter slider updates.
func (s *Shell) ReadexFollowMode(wsID string) bool {
	ch := s.readexCollab()
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if sess, ok := ch.sessions[wsID]; ok {
		return sess.FollowMode
	}
	return true
}

// ApplyRemoteReadexLabValues applies a teammate's live <Lab> parameter update
// ONLY when FollowMode (`跟随讲解`) is active; in `独立试玩` mode the user retains
// independent control over their local sliders (Pi Roam's independent UI rule).
func (s *Shell) ApplyRemoteReadexLabValues(wsID, labID, actor string, values map[string]any) bool {
	if s == nil || wsID == "" || len(values) == 0 {
		return false
	}
	ch := s.readexCollab()
	ch.mu.Lock()
	sess := ch.sessions[wsID]
	if sess != nil && !sess.FollowMode {
		ch.mu.Unlock()
		return false
	}
	if sess != nil {
		sess.Applying = true
	}
	ch.mu.Unlock()
	defer func() {
		if sess != nil {
			ch.mu.Lock()
			sess.Applying = false
			ch.mu.Unlock()
		}
	}()

	svc := s.ReadexService()
	if svc == nil {
		return false
	}
	tabs, err := svc.ListLabTabs(wsID)
	if err != nil || len(tabs) == 0 {
		return false
	}
	target := tabs[0]
	for _, tb := range tabs {
		if tb.ID == labID {
			target = tb
			break
		}
	}
	inst := s.readexLabInstance(wsID, target)
	if inst == nil {
		return false
	}
	applyValuesMapToInstance(inst, values)
	s.readexState().bumpLabSignal(inst.Key, false)
	s.scheduleSaveWorkspaceLabValues(target.ID, inst)
	return true
}

func (s *Shell) broadcastReadexLabValues(wsID, labID string, inst *uilab.LabInstance) {
	if s == nil || wsID == "" || inst == nil {
		return
	}
	ch := s.readexCollab()
	ch.mu.Lock()
	sess := ch.sessions[wsID]
	if sess == nil || sess.Room == nil || sess.Applying {
		ch.mu.Unlock()
		return
	}
	rm := sess.Room
	ch.mu.Unlock()

	rawVals := map[string]any{}
	for k, v := range inst.ValuesCopy() {
		switch v.Kind {
		case uilab.KindNumber:
			rawVals[k] = v.Num
		case uilab.KindBool:
			rawVals[k] = v.Bool
		default:
			rawVals[k] = v.Str
		}
	}
	me := s.shellLocalMember()
	rm.EmitRoomEvent(lanhub.Participant{
		ID:   me.Handle,
		Name: me.DisplayName,
		Role: "owner",
		Kind: "human",
	}, lanhub.RoomEvent{
		Kind: "readex.lab_values",
		Payload: map[string]any{
			"workspace_id": wsID,
			"lab_id":       labID,
			"values":       rawVals,
		},
	})
}

func (ch *readexCollabHub) webURLForLocked(wsID, token string) string {
	ip := lanhub.PrimaryLANIPv4()
	if ip == "" {
		ip = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d/collab/readex/%s?token=%s", ip, ch.webPort, wsID, token)
}

func (ch *readexCollabHub) ensureWebPortalLocked(s *Shell) error {
	if ch.webLn != nil {
		return nil
	}
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		return err
	}
	ch.webLn = ln
	ch.webPort = ln.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.HandleFunc("/collab/readex/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/collab/readex/")
		parts := strings.SplitN(strings.Trim(rest, "/"), "/", 2)
		if len(parts) == 0 || parts[0] == "" {
			http.NotFound(w, r)
			return
		}
		wsID := parts[0]
		sub := ""
		if len(parts) == 2 {
			sub = parts[1]
		}
		tok := r.URL.Query().Get("token")
		if tok == "" {
			tok = r.Header.Get("X-Readex-Token")
		}
		ch.mu.Lock()
		sess := ch.sessions[wsID]
		ch.mu.Unlock()
		if sess == nil || subtle.ConstantTimeCompare([]byte(tok), []byte(sess.ShareToken)) != 1 {
			http.Error(w, "unauthorized co-reading link", http.StatusUnauthorized)
			return
		}
		if sub == "ws" && sess.Room != nil {
			sess.Room.ServeWS(w, r, "editor")
			return
		}
		svc := s.ReadexService()
		if svc == nil {
			http.Error(w, "readex unavailable", http.StatusServiceUnavailable)
			return
		}
		ws, err := svc.GetWorkspace(wsID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		tabs, _ := svc.ListLabTabs(wsID)
		cards, _ := svc.ListCards(wsID)
		if sub == "state" {
			labVals := map[string]any{}
			var labID, labTitle string
			if len(tabs) > 0 {
				chosen := tabs[0]
				for _, tb := range tabs {
					if tb.ID == ws.ActiveLabID {
						chosen = tb
						break
					}
				}
				labID, labTitle = chosen.ID, chosen.Title
				if inst := s.readexLabInstance(wsID, chosen); inst != nil {
					for k, v := range inst.ValuesCopy() {
						switch v.Kind {
						case uilab.KindNumber:
							labVals[k] = v.Num
						case uilab.KindBool:
							labVals[k] = v.Bool
						default:
							labVals[k] = v.Str
						}
					}
				}
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspace":  ws,
				"lab_id":     labID,
				"lab_title":  labTitle,
				"lab_values": labVals,
				"cards":      cards,
			})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, renderReadexWebCollabHTML(ws, tok))
	})
	srv := &http.Server{Handler: mux}
	ch.webSrv = srv
	go func() { _ = srv.Serve(ln) }()
	return nil
}

func renderReadexWebCollabHTML(ws readex.Workspace, tok string) string {
	wsIDJS, _ := json.Marshal(ws.ID)
	tokJS, _ := json.Marshal(tok)
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s · Intelligent UI 局域网共读</title>
<style>
  body { margin: 0; font-family: -apple-system, BlinkMacSystemFont, "PingFang SC", system-ui, sans-serif; background: #FAF9F6; color: #1C1B18; }
  header { height: 48px; padding: 0 18px; display: flex; align-items: center; gap: 12px; background: #FFFFFF; border-bottom: 1px solid #E6E3DC; }
  .pill { padding: 4px 10px; border-radius: 999px; font-size: 12px; font-weight: 600; background: #EEF2FF; color: #3955D1; border: none; cursor: pointer; }
  .pill.independent { background: #F3EFE6; color: #6B5D3F; }
  main { display: grid; grid-template-columns: 340px 1fr; gap: 18px; max-width: 1240px; margin: 18px auto; padding: 0 18px; }
  .card { background: #FFFFFF; border: 1px solid #E6E3DC; border-radius: 14px; padding: 16px; }
  pre.doc { white-space: pre-wrap; font-family: inherit; line-height: 1.7; font-size: 14px; margin: 0; }
  .kv { display: flex; justify-content: space-between; align-items: center; padding: 7px 0; border-bottom: 1px dashed #ECE9E2; font-size: 13px; }
  input.val { width: 92px; padding: 4px 8px; border: 1px solid #D6D2C8; border-radius: 7px; text-align: right; font-family: ui-monospace, monospace; }
</style>
</head>
<body>
<header>
  <strong>%s</strong>
  <span style="font-size:12px;color:#78756E;">Intelligent UI 免安装共读</span>
  <div style="flex:1"></div>
  <button id="follow-btn" class="pill">跟随讲解中</button>
</header>
<main>
  <section class="card">
    <div style="font-weight:600;margin-bottom:10px;" id="lab-title">交互实验台参数</div>
    <div id="lab-controls"></div>
  </section>
  <section class="card">
    <pre class="doc" id="doc-body">%s</pre>
  </section>
</main>
<script>
const WS_ID = %s, TOKEN = %s;
let follow = true, currentLabId = "", wsConn = null;
const btn = document.getElementById("follow-btn");
btn.onclick = () => {
  follow = !follow;
  btn.textContent = follow ? "跟随讲解中" : "独立试玩中";
  btn.className = follow ? "pill" : "pill independent";
};
function renderControls(vals) {
  const box = document.getElementById("lab-controls");
  box.innerHTML = "";
  Object.keys(vals || {}).sort().forEach((k) => {
    const row = document.createElement("div");
    row.className = "kv";
    const lbl = document.createElement("span");
    lbl.textContent = k;
    const inp = document.createElement("input");
    inp.className = "val";
    inp.value = String(vals[k]);
    inp.onchange = () => {
      const num = Number(inp.value);
      const next = Number.isFinite(num) && inp.value.trim() !== "" ? num : inp.value;
      if (wsConn && wsConn.readyState === 1) {
        wsConn.send(JSON.stringify({ type: "event", event: { kind: "readex.lab_values", payload: { workspace_id: WS_ID, lab_id: currentLabId, values: { [k]: next } } } }));
      }
    };
    row.append(lbl, inp);
    box.appendChild(row);
  });
}
fetch("/collab/readex/" + WS_ID + "/state?token=" + encodeURIComponent(TOKEN)).then(r => r.json()).then(st => {
  currentLabId = st.lab_id || "";
  if (st.lab_title) document.getElementById("lab-title").textContent = st.lab_title;
  renderControls(st.lab_values || {});
});
const proto = location.protocol === "https:" ? "wss://" : "ws://";
wsConn = new WebSocket(proto + location.host + "/collab/readex/" + WS_ID + "/ws?token=" + encodeURIComponent(TOKEN) + "&name=WebGuest");
wsConn.onmessage = (ev) => {
  try {
    const msg = JSON.parse(ev.data);
    if (follow && msg.type === "event" && msg.event && msg.event.kind === "readex.lab_values") {
      renderControls((msg.event.payload && msg.event.payload.values) || {});
    }
  } catch (_) {}
};
</script>
</body>
</html>`, html.EscapeString(ws.Title), html.EscapeString(ws.Title), html.EscapeString(ws.DocMarkdown), string(wsIDJS), string(tokJS))
}

func (v *readexPane) renderCollabTopBarControls() {
	s, ws := v.s, v.ws
	ch := s.readexCollab()
	ch.mu.Lock()
	sess := ch.sessions[ws.ID]
	sharing := sess != nil && sess.Room != nil
	follow := true
	peers := 0
	if sess != nil {
		follow = sess.FollowMode
		peers = sess.PeerCount
	}
	ch.mu.Unlock()

	if sharing || sess != nil {
		followLbl := s.tr("跟随讲解", "Follow")
		bg, fg := theme.OkBg, theme.OkFg
		if !follow {
			followLbl = s.tr("独立试玩", "Explore Alone")
			bg, fg = theme.SurfaceContainer, theme.Ink2
		}
		ui.Box().Key("rx-follow-tog-"+ws.ID).Role(ui.RoleButton).Label(followLbl).Style(
			style.Padding(3, 9), style.Radius(999), style.Background(bg),
			style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Children(func() {
			ui.Text(followLbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
		}).OnClick(func() {
			s.SetReadexFollowMode(ws.ID, !follow)
		})
	}

	shareLbl := s.tr("📡 共读", "📡 Share")
	if sharing {
		shareLbl = fmt.Sprintf(s.tr("📡 共读中 (%d)", "📡 Live (%d)"), max(peers, 1))
	}
	s.consoleQuietBtn("rx-lan-share-"+ws.ID, shareLbl, func() {
		ch.mu.Lock()
		ch.modalWS = ws.ID
		ch.mu.Unlock()
		if !sharing {
			_, _, _ = s.StartReadexLANShare(ws)
		} else {
			s.readexState().bumpWorkspaceRev()
		}
	})
}

func (s *Shell) renderReadexCollabModal(ws readex.Workspace) {
	ch := s.readexCollab()
	ch.mu.Lock()
	open := ch.modalWS == ws.ID && ws.ID != ""
	sess := ch.sessions[ws.ID]
	var webURL string
	sharing := sess != nil && sess.Room != nil
	if sharing {
		webURL = ch.webURLForLocked(ws.ID, sess.ShareToken)
	}
	ch.mu.Unlock()
	if !open {
		return
	}
	closeModal := func() {
		ch.mu.Lock()
		ch.modalWS = ""
		ch.mu.Unlock()
		s.readexState().bumpWorkspaceRev()
	}
	s.consoleModalDialog("rx-collab-modal", s.tr("局域网多人共读 · Intelligent UI", "LAN Co-Reading · Intelligent UI"),
		s.tr("发送下方免安装网页链接给同网段队友，对方无需安装客户端或注册账号即可同步查看参数推导；任何人都可随时切换「跟随讲解 / 独立试玩」。",
			"Share this zero-install link with teammates on LAN. Everyone can toggle Follow vs Explore Alone independently."),
		520, closeModal, func() {
			if sharing {
				ui.Text(webURL).Selectable().Style(
					style.Font(mono), style.FontSize(12), style.TextColor(theme.Ink),
					style.Padding(10, 12), style.Radius(10), style.Background(theme.SurfaceLow),
				)
			}
			modalFooter(func() {
				if sharing {
					s.consoleQuietBtn("rx-collab-stop", s.tr("停止共读", "Stop Sharing"), func() {
						s.StopReadexLANShare(ws.ID)
						closeModal()
					})
				}
				s.consolePrimaryBtn("rx-collab-done", s.tr("完成", "Done"), closeModal)
			})
		})
}
