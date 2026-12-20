package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/lanhub"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/theme"
)

type cuaMockHost struct {
	extMockHost
}

func (h *cuaMockHost) ThemeSnapshot(_ string) map[string]any {
	return map[string]any{
		"skin": string(theme.Skin()),
		"mode": "dark",
		"bg":   "#1E1E22",
	}
}

func TestLiveMultiBrowserCursorsAgentTrajectoriesAndFiveSPIs(t *testing.T) {
	if os.Getenv("AGENT_LITE_LIVE_CUA") == "" {
		t.Skip("set AGENT_LITE_LIVE_CUA=1 to run live multi-browser Chromium CUA verification")
	}
	scriptPath := os.Getenv("AGENT_LITE_LIVE_CUA_SCRIPT")
	if scriptPath == "" {
		t.Skip("AGENT_LITE_LIVE_CUA_SCRIPT not set")
	}

	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinSoftDark)

	tmpDir := t.TempDir()

	// 1. Boot real oabridge Studio server with a 2-artboard Design project and LAN Share enabled.
	studioSrv := oabridge.NewServer(nil, filepath.Join(tmpDir, "downloads"), nil)
	defer studioSrv.Close()
	studioSrv.SetHostSkin("softdark")

	designDir := filepath.Join(tmpDir, "lan-collab-showcase")
	opened, err := studioSrv.Open(oabridge.OpenRequest{
		Root:   designDir,
		Type:   oabridge.TypeDesign,
		Title:  "Agent Lite 局域网实时协作与 Agent 轨迹工作台",
		Create: true,
	})
	if err != nil {
		t.Fatalf("Open design failed: %v", err)
	}

	canvasJSON := `{
  "v": 3,
  "createdOnFiles": { "v": 1, "at": "2026-12-20T02:00:00Z" },
  "title": "局域网协同评审画布",
  "launch": { "view": "canvas" },
  "pages": [],
  "boards": {
    "OptionA-Workbench.dc.html": { "x": 0, "y": 0, "w": 620, "h": 460, "title": "方案 A · 高密度协同控制台", "is_interactive": true },
    "OptionB-Editorial.dc.html": { "x": 680, "y": 0, "w": 620, "h": 460, "title": "方案 B · 明朗卡片式评审看板", "is_interactive": true }
  },
  "order": ["OptionA-Workbench.dc.html", "OptionB-Editorial.dc.html"],
  "notes": {},
  "designSystems": []
}`
	boardA := `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><script src="./support.js"></script></head>
<body><x-dc><helmet><style>
body{margin:0;font-family:-apple-system,"PingFang SC",sans-serif;background:#18191e;color:#e6e8ef;padding:28px}
.hdr{display:flex;justify-content:space-between;align-items:center;margin-bottom:18px}
.pill{background:rgba(150,181,238,0.16);color:#96b5ee;padding:4px 10px;border-radius:99px;font-size:12px;font-weight:600}
.grid{display:grid;grid-template-columns:1fr 1fr;gap:14px}
.card{background:#22242b;border:1px solid #323540;border-radius:12px;padding:16px}
.metric{font-size:26px;font-weight:700;font-variant-numeric:tabular-nums;margin-top:6px;color:#fff}
.btn{margin-top:18px;background:#3e63dd;color:#fff;border:0;border-radius:8px;padding:10px 18px;font-weight:600}
</style></helmet>
<div>
  <div class="hdr"><div style="font-size:18px;font-weight:700">局域网实时通信基座监控</div><span class="pill">30 Hz · TCP_NODELAY</span></div>
  <div class="grid">
    <div class="card"><div style="font-size:12px;color:#9da2b3">端到端帧插值抖动</div><div class="metric">0.42 ms</div></div>
    <div class="card"><div style="font-size:12px;color:#9da2b3">在线协同成员与 Agent</div><div class="metric">3 人 + 2 Agent</div></div>
  </div>
  <button class="btn">主视觉操作按钮 · AA+ 对比度</button>
</div></x-dc>
<script type="text/x-dc" data-dc-script>class Component extends DCLogic{renderVals(){return {};}}</script></body></html>`

	boardB := `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><script src="./support.js"></script></head>
<body><x-dc><helmet><style>
body{margin:0;font-family:-apple-system,"PingFang SC",sans-serif;background:#f5f6fa;color:#1a1c21;padding:28px}
.card{background:#fff;border:1px solid #e2e4ea;border-radius:14px;padding:20px;margin-bottom:14px}
.tag{display:inline-block;background:#eef2ff;color:#335cbd;padding:3px 9px;border-radius:6px;font-size:11px;font-weight:600}
</style></helmet>
<div>
  <div class="card"><span class="tag">Module Host SPI v2</span><h3 style="margin:10px 0 6px">五大宿主能力统一开放</h3><p style="margin:0;color:#44474f;font-size:13px">LAN 30Hz 联机与彩标、内容寻址二进制仓库、Agent 唤醒与轨迹上报、桌面原生交互、四套皮肤实时同步。</p></div>
  <div class="card"><div style="font-size:12px;color:#6b6e77">微风小镇与锦鲤池塘实测</div><div style="font-size:20px;font-weight:700;margin-top:4px">三次 Hermite 曲线 · 零人物闪现</div></div>
</div></x-dc>
<script type="text/x-dc" data-dc-script>class Component extends DCLogic{renderVals(){return {};}}</script></body></html>`

	if _, err := studioSrv.WriteProjectFiles(designDir, map[string]*string{
		"project/canvas.json":               &canvasJSON,
		"project/OptionA-Workbench.dc.html": &boardA,
		"project/OptionB-Editorial.dc.html": &boardB,
	}); err != nil {
		t.Fatalf("WriteProjectFiles failed: %v", err)
	}

	shareInfo, err := studioSrv.SetLANShare(designDir, true, oabridge.RoleCommenter, false)
	if err != nil {
		t.Fatalf("SetLANShare failed: %v", err)
	}
	lanHostPort := strings.Split(strings.TrimPrefix(shareInfo.URL, "http://"), "/")[0]
	lanPort := lanHostPort[strings.LastIndex(lanHostPort, ":")+1:]
	localShareURL := "http://127.0.0.1:" + lanPort + "/s/" + shareInfo.Token
	lanAPIBase := "http://127.0.0.1:" + lanPort + "/design/" + opened.Token

	// Expose a trigger endpoint so Playwright triggers multi-step Host Agent + Colleague Agent actions right after human cursors settle!
	triggerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cBody, _ := json.Marshal(map[string]any{
			"input": map[string]any{
				"anchor": "OptionA-Workbench.dc.html#0",
				"label":  "主视觉操作按钮",
				"text":   "这里已经由小林的 Agent 自动核对过对比度与圆角规范。",
			},
		})
		req, _ := http.NewRequest(http.MethodPost, lanAPIBase+"/_api/comments/create", bytes.NewReader(cBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-AgentLite-Share-Token", shareInfo.Token)
		req.Header.Set("X-AgentLite-Actor-Kind", "agent")
		req.Header.Set("X-AgentLite-Actor-Name", "设计-小林 的 Agent")
		resp, err := http.DefaultClient.Do(req)
		var created struct {
			Thread oabridge.CommentThread `json:"thread"`
		}
		if err == nil {
			_ = json.NewDecoder(resp.Body).Decode(&created)
			_ = resp.Body.Close()
		}

		act1, _ := json.Marshal(lanhub.AgentTrajectoryEvent{
			ActionKind:  "comment_create",
			TargetLabel: "方案 B · 卡片看板",
			Summary:     "添加了批注 #1：核对圆角与对比度",
			NormX:       0.66,
			NormY:       0.30,
			Phase:       "move",
		})
		reqAct1, _ := http.NewRequest(http.MethodPost, lanAPIBase+"/_api/collab/agent-act", bytes.NewReader(act1))
		reqAct1.Header.Set("Content-Type", "application/json")
		reqAct1.Header.Set("X-AgentLite-Share-Token", shareInfo.Token)
		reqAct1.Header.Set("X-AgentLite-Actor-Kind", "agent")
		reqAct1.Header.Set("X-AgentLite-Actor-Name", "设计-小林 的 Agent")
		if r1, e1 := http.DefaultClient.Do(reqAct1); e1 == nil {
			_ = r1.Body.Close()
		}
		time.Sleep(80 * time.Millisecond)

		act2, _ := json.Marshal(lanhub.AgentTrajectoryEvent{
			ActionKind:  "comment_create",
			TargetLabel: "方案 B · 卡片看板",
			Summary:     "添加了批注 #1：核对圆角与对比度",
			NormX:       0.76,
			NormY:       0.46,
			Phase:       "done",
		})
		reqAct2, _ := http.NewRequest(http.MethodPost, lanAPIBase+"/_api/collab/agent-act", bytes.NewReader(act2))
		reqAct2.Header.Set("Content-Type", "application/json")
		reqAct2.Header.Set("X-AgentLite-Share-Token", shareInfo.Token)
		reqAct2.Header.Set("X-AgentLite-Actor-Kind", "agent")
		reqAct2.Header.Set("X-AgentLite-Actor-Name", "设计-小林 的 Agent")
		if r2, e2 := http.DefaultClient.Do(reqAct2); e2 == nil {
			_ = r2.Body.Close()
		}

		if art, ok := studioSrv.GetByRoot(designDir); ok {
			art.EmitAgentTrajectoryAs("agent:host", "✦ Agent Lite", "创建者", "inspect", "", "方案 A", "正在扫描画板样式令牌…", "start", 0.24, 0.28)
			time.Sleep(70 * time.Millisecond)
			art.EmitAgentTrajectoryAs("agent:host", "✦ Agent Lite", "创建者", "write_files", "", "OptionA-Workbench.dc.html", "同步更新了主按钮 AAA 对比度", "move", 0.39, 0.44)
			time.Sleep(70 * time.Millisecond)
			if created.Thread.ID != "" {
				_, _ = studioSrv.AgentCommentsReply(designDir, created.Thread.ID, "已完成对比度与圆角对齐。", true)
			}
			art.EmitAgentTrajectoryAs("agent:host", "✦ Agent Lite", "创建者", "comment_reply", "", "#1 主视觉操作按钮", "回复并解决了批注 #1", "done", 0.51, 0.58)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer triggerSrv.Close()

	// 2. Boot real Module Gateway with strict CSP (`connect-src 'self'`) to test all 5 Host SPIs in Chromium!
	modWebDir := filepath.Join(tmpDir, "mod-web")
	if err := os.MkdirAll(modWebDir, 0o755); err != nil {
		t.Fatal(err)
	}
	modHTML := `<!doctype html><html><head><meta charset="utf-8"><title>SPI E2E</title></head><body><div id="status">running</div>
<script>
(async () => {
  const res = {};
  try {
    await window.AgentLite.ready;

    // 1. Theme 4-skin SPI
    const th = await window.AgentLite.theme();
    res.skin = th.skin;
    res.domSkin = document.documentElement.getAttribute('data-al-skin');

    // 2. LAN & Collab SPI (under strict connect-src 'self' CSP!)
    const lanInfo = await window.AgentLite.lan.info();
    res.primaryIp = lanInfo.primary_ip;
    const openedRoom = await window.AgentLite.lan.openRoom({ kind: 'game', name: 'CSP 联机测试房', tick_hz: 30 });
    const roomId = openedRoom.room?.room_id || openedRoom.room_id;
    res.roomId = roomId;
    const overlay = await window.AgentLite.collab.mountOverlay(roomId, { name: '模块测试员', showHud: true });
    res.overlayMounted = Boolean(overlay);

    // CS 1.6 JS Hermite Interpolator check
    const interp = await window.AgentLite.lan.createInterpolator({ tickHz: 30 });
    const now = Date.now();
    interp.ingest([{ id: 'p2', seq: 1, t: now - 80, x: 100, y: 50, vx: 100, vy: 0, mv: true }], 'p1', now - 80);
    interp.ingest([{ id: 'p2', seq: 2, t: now - 40, x: 104, y: 50, vx: 100, vy: 0, mv: true }], 'p1', now - 40);
    interp.ingest([{ id: 'p2', seq: 3, t: now,      x: 108, y: 50, vx: 100, vy: 0, mv: true }], 'p1', now);
    const sampled = interp.sample(now);
    res.interpCount = sampled.length;
    res.interpX = sampled[0]?.x || 0;

    // 3. Binary Blob Store SPI
    const png1x1 = new Uint8Array([137,80,78,71,13,10,26,10,0,0,0,13,73,72,68,82,0,0,0,1,0,0,0,1,8,6,0,0,0,31,21,196,137,0,0,0,13,73,68,65,84,120,156,99,248,207,192,240,31,0,5,0,1,255,137,153,61,29,0,0,0,0,73,69,78,68,174,66,96,130]);
    const put = await window.AgentLite.blobs.put(png1x1, 'image/png');
    const blobUrl = put.blob?.url || put.url;
    res.blobUrl = blobUrl;
    const blobFetch = await fetch(blobUrl);
    res.blobStatus = blobFetch.status;

    // 4. Agent Wakeup & Activity Trajectory SPI
    const actRes = await window.AgentLite.agent.reportActivity({
      action_kind: 'module_edit',
      summary: '第三方模块完成了自动排版',
      nx: 0.45,
      ny: 0.50,
      phase: 'done'
    }, roomId);
    res.actOk = actRes.ok === true;
    const wakeRes = await window.AgentLite.agent.wake({
      title: '模块草稿协同',
      prompt: '请检查刚刚上传的图表',
      deliver: 'draft',
      blobIds: [put.blob?.id || put.id]
    });
    res.wakeOk = wakeRes.ok === true;

    // 5. Desktop UI Capabilities SPI
    const toastRes = await window.AgentLite.ui.toast('SPI 测试通过');
    res.toastOk = toastRes.ok === true;

    res.allPassed = Boolean(
      res.skin === 'softdark' &&
      res.domSkin === 'softdark' &&
      res.roomId &&
      res.overlayMounted &&
      res.interpCount === 1 &&
      res.interpX > 99 &&
      res.blobStatus === 200 &&
      res.actOk &&
      res.wakeOk &&
      res.toastOk
    );
  } catch (err) {
    res.error = String(err);
    res.allPassed = false;
  }
  window.__SPI_TEST_RESULT__ = res;
  window.__SPI_TEST_DONE__ = true;
})();
</script></body></html>`
	if err := os.WriteFile(filepath.Join(modWebDir, "index.html"), []byte(modHTML), 0o644); err != nil {
		t.Fatal(err)
	}

	host := &cuaMockHost{extMockHost: extMockHost{mockHost: mockHost{dir: modWebDir, kv: map[string]json.RawMessage{}}}}
	tm := NewTokenManager()
	hub := lanhub.NewHub()
	defer hub.Close()

	gw := New(host, &fakeBroker{}, tm)
	gw.SetLANHub(hub)
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	defer gw.Close()

	tok, err := tm.Issue(SessionGrant{
		ModuleID:   "demo",
		Generation: 7,
		CallerKind: "webview",
		InstanceID: "inst-cua-1",
		Permissions: map[string]bool{
			"storage": true,
			"lan":     true,
			"llm":     true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	modURL := gw.BaseURL() + "/m/demo/7/index.html"

	shotOut := os.Getenv("AGENT_LITE_LIVE_CUA_SHOT")
	if shotOut == "" {
		shotOut = filepath.Join(tmpDir, "lan_collab_shot.png")
	}
	repOut := filepath.Join(tmpDir, "cua_report.json")
	cfgPath := filepath.Join(tmpDir, "cua_cfg.json")
	cfgBytes, _ := json.Marshal(map[string]any{
		"owner_url":         opened.ViewURL,
		"share_url":         localShareURL,
		"trigger_agent_url": triggerSrv.URL,
		"module_url":        modURL,
		"module_token":      tok,
		"screenshot_path":   shotOut,
		"report_path":       repOut,
	})
	if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("node", scriptPath, cfgPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Playwright live CUA failed: %v\nOutput:\n%s", err, string(out))
	}
	t.Logf("Playwright output:\n%s", string(out))

	if len(host.wakes) != 1 || host.toast != "SPI 测试通过" {
		t.Fatalf("unexpected host SPI side-effects: wakes=%+v toast=%q", host.wakes, host.toast)
	}
}
