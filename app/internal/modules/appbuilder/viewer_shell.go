package appbuilder

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"
)

// AppFrameBootstrap carries runtime metadata injected into an app or embedded sub-artifact frame.
type AppFrameBootstrap struct {
	ArtifactID     string
	DataSpaceID    string
	EmbedDepth     int
	EmbedAncestors []string
	IsEmbed        bool
	RootSession    string
}

// RenderAppFrameHTML generates the isolated inner iframe HTML document that runs
// the compiled React 18 / Three.js / Recharts / D3 / Mermaid / Twind bundle offline.
func RenderAppFrameHTML(title, token, apiBase, compiledJS, compiledCSS string, embedDepth int, dark bool) string {
	return RenderAppFrameHTMLWithMeta(title, token, apiBase, compiledJS, compiledCSS, AppFrameBootstrap{
		EmbedDepth: embedDepth,
		IsEmbed:    embedDepth > 0,
	}, dark)
}

func RenderAppFrameHTMLWithMeta(title, token, apiBase, compiledJS, compiledCSS string, meta AppFrameBootstrap, dark bool) string {
	mode := "light"
	bg := "#ffffff"
	fg := "#1c1b18"
	if dark {
		mode = "dark"
		bg = "#161615"
		fg = "#f2efe9"
	}
	anc := meta.EmbedAncestors
	if anc == nil {
		anc = []string{}
	}
	boot := map[string]any{
		"token":          token,
		"apiBase":        apiBase,
		"artifactId":     meta.ArtifactID,
		"dataSpaceId":    meta.DataSpaceID,
		"embedDepth":     meta.EmbedDepth,
		"embedAncestors": anc,
		"isEmbed":        meta.IsEmbed,
		"rootSession":    meta.RootSession,
		"theme":          map[string]any{"mode": mode},
	}
	bootJSON, _ := json.Marshal(boot)
	importMap := BuildImportMapJSON("/_runtime")
	safeJS := strings.ReplaceAll(compiledJS, "</script", "<\\/script")
	safeCSS := strings.ReplaceAll(compiledCSS, "</style", "<\\/style")

	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN" class="%s" data-mode="%s">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>%s</title>
  <script type="importmap">%s</script>
  <style>
    *, *::before, *::after { box-sizing: border-box; }
    html, body { margin: 0; padding: 0; min-height: 100%%; background: %s; color: %s; font-family: -apple-system, BlinkMacSystemFont, "PingFang SC", "Inter", system-ui, sans-serif; -webkit-font-smoothing: antialiased; }
    #root { min-height: 100vh; }
    %s
  </style>
  <script>
    window.__BUILDER_BOOTSTRAP__ = %s;
    window.addEventListener("error", function(ev) {
      var info = { message: String(ev.message || "Uncaught error"), file: String(ev.filename || ""), line: ev.lineno || 0, col: ev.colno || 0, stack: String((ev.error && ev.error.stack) || "") };
      if (window.parent && window.parent !== window) {
        window.parent.postMessage({ type: "builder:runtime_error", error: info }, "*");
      }
      fetch((window.__BUILDER_BOOTSTRAP__.apiBase || "") + "/trace/error", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Builder-Token": window.__BUILDER_BOOTSTRAP__.token || "" },
        body: JSON.stringify(info)
      }).catch(function(){});
    });
    window.addEventListener("unhandledrejection", function(ev) {
      var r = ev.reason;
      var info = { message: "Unhandled Promise Rejection: " + String((r && r.message) || r), stack: String((r && r.stack) || "") };
      if (window.parent && window.parent !== window) {
        window.parent.postMessage({ type: "builder:runtime_error", error: info }, "*");
      }
    });
  </script>
</head>
<body>
  <div id="root"></div>
  <script type="module">
%s
  </script>
</body>
</html>`,
		mode, mode,
		html.EscapeString(title),
		importMap,
		bg, fg,
		safeCSS,
		string(bootJSON),
		safeJS,
	)
}

// RenderViewerShellHTML generates the outer Developer Viewer Shell hosting:
//   - Preview (live sandboxed React/3D/Charts app + runtime crash self-repair bar)
//   - Source & Revision Diff (multi-file browser + unified diff + non-destructive restore)
//   - Graphical SQLite DB Browser (collections, KV store, filter, JSON inspect, add/delete/export)
//   - Trace & Data Lineage (provenance sources + real-time query/tx/compile/blob timeline)
//   - Comments & LAN Share (/s/<token> + @Agent session wakeup)
//   - 1-Click Promote to .almod v3 Desktop Module
func RenderViewerShellHTML(title, token, apiBase, frameURL string, isGuest bool, guestRole string, dark bool, nativeHostOpts ...bool) string {
	mode := "light"
	if dark {
		mode = "dark"
	}
	nativeHost := len(nativeHostOpts) > 0 && nativeHostOpts[0]
	shellBoot := map[string]any{
		"title":      title,
		"token":      token,
		"apiBase":    apiBase,
		"frameURL":   frameURL,
		"isGuest":    isGuest,
		"guestRole":  guestRole,
		"mode":       mode,
		"nativeHost": nativeHost,
	}
	bootJSON, _ := json.Marshal(shellBoot)

	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN" data-mode="%s">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>%s · Artifacts Builder</title>
  <style>
    :root {
      --bg: #f8f6f2;
      --surface: #ffffff;
      --surface-2: #f1ede6;
      --ink: #1e1c19;
      --ink-2: #68635a;
      --line: #e3ded4;
      --accent: #c96442;
      --accent-soft: #fbece6;
      --ok: #237a4b;
      --err: #c93b3b;
      --err-bg: #fdf1f1;
    }
    html[data-mode="dark"] {
      --bg: #141413;
      --surface: #1d1c1a;
      --surface-2: #272522;
      --ink: #f3f0ea;
      --ink-2: #a39d93;
      --line: #33302c;
      --accent: #e07a57;
      --accent-soft: #36221b;
      --ok: #46b879;
      --err: #ef6b6b;
      --err-bg: #2e1919;
    }
    * { box-sizing: border-box; }
    html, body { margin: 0; padding: 0; height: 100%%; overflow: hidden; background: var(--bg); color: var(--ink); font-family: -apple-system, BlinkMacSystemFont, "PingFang SC", "Inter", system-ui, sans-serif; font-size: 13px; }
    .shell { display: flex; flex-direction: column; height: 100vh; width: 100vw; }
    .topbar { display: flex; align-items: center; gap: 8px; padding: 7px 12px; background: var(--surface); border-bottom: 1px solid var(--line); flex-shrink: 0; flex-wrap: wrap; }
    .brand-title { font-weight: 650; font-size: 13.5px; max-width: 240px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .badge { font-size: 11px; padding: 2px 8px; border-radius: 999px; background: var(--surface-2); color: var(--ink-2); border: 1px solid var(--line); font-variant-numeric: tabular-nums; }
    .tabs { display: flex; gap: 3px; background: var(--surface-2); padding: 3px; border-radius: 9px; border: 1px solid var(--line); }
    .tab-btn { border: 0; background: transparent; color: var(--ink-2); padding: 4px 10px; border-radius: 6px; font-size: 12px; font-weight: 550; cursor: pointer; }
    .tab-btn.active { background: var(--surface); color: var(--ink); box-shadow: 0 1px 2px rgba(0,0,0,0.06); }
    .spacer { flex: 1; }
    .btn { border: 1px solid var(--line); background: var(--surface); color: var(--ink); padding: 4px 10px; border-radius: 7px; font-size: 12px; font-weight: 550; cursor: pointer; }
    .btn:hover { background: var(--surface-2); }
    .btn-primary { background: var(--accent); color: #fff; border-color: var(--accent); }
    .btn-primary:hover { opacity: 0.92; background: var(--accent); }
    .err-banner { display: none; align-items: center; gap: 10px; padding: 8px 12px; background: var(--err-bg); color: var(--err); border-bottom: 1px solid var(--err); font-size: 12px; flex-shrink: 0; }
    .err-banner.visible { display: flex; }
    .toast { position: fixed; bottom: 38px; right: 16px; background: var(--ink); color: var(--surface); padding: 8px 14px; border-radius: 8px; font-size: 12px; display: none; z-index: 50; }
    .toast.show { display: block; }
    .main-area { flex: 1; min-height: 0; display: flex; position: relative; }
    .panel { display: none; flex: 1; min-height: 0; min-width: 0; overflow: auto; }
    .panel.active { display: flex; }
    iframe.app-frame { border: 0; width: 100%%; height: 100%%; background: var(--surface); }
    .split { display: flex; width: 100%%; height: 100%%; min-height: 0; }
    .side-list { width: 220px; border-right: 1px solid var(--line); background: var(--surface); overflow-y: auto; padding: 8px; flex-shrink: 0; }
    .side-item { display: flex; justify-content: space-between; align-items: center; padding: 6px 9px; border-radius: 7px; cursor: pointer; font-size: 12px; color: var(--ink-2); margin-bottom: 2px; }
    .side-item.active, .side-item:hover { background: var(--surface-2); color: var(--ink); font-weight: 550; }
    .content-pane { flex: 1; min-width: 0; overflow: auto; padding: 14px; background: var(--bg); }
    pre.code-box { margin: 0; padding: 14px; background: var(--surface); border: 1px solid var(--line); border-radius: 10px; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; line-height: 1.5; overflow: auto; white-space: pre; }
    .diff-add { background: rgba(35, 122, 75, 0.14); color: var(--ok); display: block; }
    .diff-del { background: rgba(201, 59, 59, 0.14); color: var(--err); display: block; }
    table.grid { width: 100%%; border-collapse: collapse; background: var(--surface); border: 1px solid var(--line); border-radius: 10px; overflow: hidden; font-size: 12px; }
    table.grid th, table.grid td { padding: 7px 10px; border-bottom: 1px solid var(--line); text-align: left; vertical-align: top; font-variant-numeric: tabular-nums; }
    table.grid th { background: var(--surface-2); font-weight: 600; color: var(--ink-2); }
    .card { background: var(--surface); border: 1px solid var(--line); border-radius: 10px; padding: 12px; margin-bottom: 10px; }
    .statusbar { display: flex; align-items: center; gap: 12px; padding: 4px 12px; background: var(--surface); border-top: 1px solid var(--line); font-size: 11px; color: var(--ink-2); flex-shrink: 0; font-variant-numeric: tabular-nums; }
    input.inp, textarea.inp, select.inp { background: var(--surface); color: var(--ink); border: 1px solid var(--line); border-radius: 7px; padding: 5px 9px; font-size: 12px; font-family: inherit; }
  </style>
</head>
<body>
<div class="shell">
  <div class="topbar">
    <span class="brand-title" id="app-title"></span>
    <span class="badge" id="rev-badge">v1</span>
    <div class="tabs">
      <button class="tab-btn active" data-tab="preview">运行</button>
      <button class="tab-btn" data-tab="db">数据</button>
      <button class="tab-btn" data-tab="code">版本 & 源码</button>
    </div>
    <div class="spacer"></div>
    <button class="btn" id="btn-reload" title="重新加载预览">↻ 刷新</button>
    <button class="btn" id="btn-share">局域网分享</button>
    <button class="btn" id="btn-promote">固化为桌面模块</button>
  </div>

  <div class="err-banner" id="err-banner">
    <span id="err-text" style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;"></span>
    <button class="btn btn-primary" id="btn-fix-err">发给 Agent 自动修复</button>
    <button class="btn" id="btn-dismiss-err">忽略</button>
  </div>

  <div class="main-area">
    <div class="panel active" id="panel-preview">
      <iframe class="app-frame" id="app-frame" sandbox="allow-scripts allow-same-origin allow-forms allow-downloads"></iframe>
    </div>

    <div class="panel" id="panel-code">
      <div class="split">
        <div class="side-list" id="file-list"></div>
        <div class="content-pane">
          <div style="display:flex;gap:8px;align-items:center;margin-bottom:10px;flex-wrap:wrap;">
            <strong id="code-heading">源码文件</strong>
            <div class="spacer"></div>
            <label style="font-size:12px;color:var(--ink-2);">版本对比:</label>
            <select class="inp" id="diff-from"></select>
            <span>→</span>
            <select class="inp" id="diff-to"></select>
            <button class="btn" id="btn-run-diff">查看 Diff</button>
            <button class="btn" id="btn-restore-rev">恢复选中版本 (保留数据)</button>
          </div>
          <pre class="code-box" id="code-view"></pre>
        </div>
      </div>
    </div>

    <div class="panel" id="panel-db">
      <div class="split">
        <div class="side-list" id="col-list"></div>
        <div class="content-pane">
          <div style="display:flex;gap:8px;align-items:center;margin-bottom:10px;flex-wrap:wrap;">
            <strong id="db-heading">SQLite 数据集合</strong>
            <input class="inp" id="db-filter" placeholder="关键词过滤记录..." style="width:200px;">
            <div class="spacer"></div>
            <button class="btn" id="btn-db-add">+ 新增 JSON 记录</button>
            <button class="btn" id="btn-db-export">导出 JSON</button>
            <button class="btn" id="btn-db-refresh">刷新</button>
          </div>
          <div id="db-add-box" class="card" style="display:none;">
            <div style="margin-bottom:6px;font-weight:600;">新增记录 (JSON 对象)</div>
            <textarea class="inp" id="db-new-json" rows="3" style="width:100%%;font-family:ui-monospace,monospace;">{"title":"示例记录","amount":100}</textarea>
            <div style="margin-top:8px;display:flex;gap:8px;">
              <button class="btn btn-primary" id="btn-db-save-new">写入 SQLite</button>
              <button class="btn" id="btn-db-cancel-new">取消</button>
            </div>
          </div>
          <div id="db-table-wrap"></div>
        </div>
      </div>
    </div>

    <div class="panel" id="panel-trace">
      <div class="content-pane">
        <div class="card">
          <div style="font-weight:650;margin-bottom:6px;">数据血缘与上游引用 (Provenance)</div>
          <div id="prov-list" style="color:var(--ink-2);font-size:12px;"></div>
        </div>
        <div style="display:flex;align-items:center;margin-bottom:8px;">
          <strong>运行时操作与 SQLite 事务日志 (Trace)</strong>
          <div class="spacer"></div>
          <button class="btn" id="btn-trace-refresh">刷新</button>
        </div>
        <div id="trace-table-wrap"></div>
      </div>
    </div>

    <div class="panel" id="panel-comments">
      <div class="content-pane" style="max-width:760px;margin:0 auto;">
        <div class="card">
          <div style="font-weight:650;margin-bottom:6px;">审阅批注 & @Agent 迭代指令</div>
          <div style="color:var(--ink-2);font-size:12px;margin-bottom:8px;">输入修改意见（包含 @Agent 将自动发送回当前对话让 AI 更新下一版源码，SQLite 业务数据自动保留）：</div>
          <div style="display:flex;gap:8px;margin-bottom:8px;">
            <input class="inp" id="comment-author" placeholder="你的名字" style="width:140px;" value="Owner">
            <input class="inp" id="comment-input" placeholder="例如：@Agent 给图表增加按季度筛选，并支持导出 CSV" style="flex:1;">
            <button class="btn btn-primary" id="btn-comment-send">发送批注</button>
          </div>
        </div>
        <div id="comments-list"></div>
      </div>
    </div>
  </div>

  <div class="statusbar">
    <span>本地离线运行 · 零 CDN</span>
    <span id="stat-ds">DataSpace: -</span>
    <span id="stat-pkgs">Runtime: React 18 TSX</span>
    <div class="spacer"></div>
    <span id="stat-share"></span>
  </div>
</div>
<div class="toast" id="toast"></div>

<script>
(function() {
  const BOOT = %s;
  document.getElementById("app-title").textContent = BOOT.title || "Micro-App";
  const frame = document.getElementById("app-frame");
  frame.src = BOOT.frameURL;

  if (BOOT.isGuest || BOOT.nativeHost) {
    document.getElementById("btn-promote").style.display = "none";
    document.getElementById("btn-share").style.display = "none";
  }
  if (BOOT.nativeHost) {
    document.getElementById("app-title").style.display = "none";
    document.getElementById("rev-badge").style.display = "none";
  }
  if (BOOT.isGuest && BOOT.guestRole === "viewer") {
    const codeTab = document.querySelector('.tab-btn[data-tab="code"]');
    if (codeTab) codeTab.style.display = "none";
  }

  function showToast(msg) {
    const t = document.getElementById("toast");
    t.textContent = msg;
    t.classList.add("show");
    clearTimeout(t._tm);
    t._tm = setTimeout(() => t.classList.remove("show"), 2800);
  }

  async function api(path, opts = {}) {
    const headers = Object.assign({ "X-Builder-Token": BOOT.token }, opts.headers || {});
    if (opts.json !== undefined) {
      headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(opts.json);
    }
    const res = await fetch(BOOT.apiBase + path, Object.assign({}, opts, { headers }));
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || ("HTTP " + res.status));
    return data;
  }

  let appMeta = null;
  let activeFile = "";
  let activeCol = "";
  let cachedRows = [];
  let lastRuntimeErr = null;

  async function refreshMeta() {
    appMeta = await api("/meta");
    document.getElementById("app-title").textContent = appMeta.title || BOOT.title;
    document.getElementById("rev-badge").textContent = "v" + (appMeta.revision_number || 1);
    document.getElementById("stat-ds").textContent = "DataSpace: " + (appMeta.data_space_id || "-");
    if (appMeta.imports && appMeta.imports.length) {
      document.getElementById("stat-pkgs").textContent = "Imports: " + appMeta.imports.join(", ");
    }
    if (appMeta.lan_url) {
      document.getElementById("stat-share").textContent = "LAN: " + appMeta.lan_url;
    }
  }

  // Tab switching
  document.querySelectorAll(".tab-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll(".tab-btn").forEach((b) => b.classList.remove("active"));
      document.querySelectorAll(".panel").forEach((p) => p.classList.remove("active"));
      btn.classList.add("active");
      const tab = btn.dataset.tab;
      document.getElementById("panel-" + tab).classList.add("active");
      if (tab === "code") loadCodeAndVersions();
      if (tab === "db") loadDBBrowser();
      if (tab === "trace") loadTrace();
      if (tab === "comments") loadComments();
    });
  });

  document.getElementById("btn-reload").addEventListener("click", () => {
    frame.contentWindow.location.reload();
  });

  // Runtime error self-repair bridge
  window.addEventListener("message", (ev) => {
    const d = ev.data || {};
    if (d.type === "builder:runtime_error" && d.error) {
      lastRuntimeErr = d.error;
      document.getElementById("err-text").textContent = "运行异常: " + (d.error.message || "Unknown error");
      document.getElementById("err-banner").classList.add("visible");
    } else if (d.type === "builder:toast" && d.message) {
      showToast(d.message);
    }
  });
  document.getElementById("btn-dismiss-err").addEventListener("click", () => {
    document.getElementById("err-banner").classList.remove("visible");
  });
  document.getElementById("btn-fix-err").addEventListener("click", async () => {
    if (!lastRuntimeErr) return;
    const prompt = "请修复当前 Artifacts Builder 微应用的运行时错误（保留现有 DataSpace 数据）：\n" +
      (lastRuntimeErr.message || "") + "\n" + (lastRuntimeErr.stack || "");
    await api("/agent/request", { method: "POST", json: { prompt, deliver: "send" } });
    showToast("已将错误堆栈发给 Agent 修复");
  });

  // Code & Revision Diff
  async function loadCodeAndVersions() {
    await refreshMeta();
    const files = (appMeta && appMeta.files) || {};
    const names = Object.keys(files).sort();
    if (!activeFile || !files[activeFile]) activeFile = appMeta.entry || names[0] || "";
    const listEl = document.getElementById("file-list");
    listEl.innerHTML = "";
    names.forEach((n) => {
      const div = document.createElement("div");
      div.className = "side-item" + (n === activeFile ? " active" : "");
      div.textContent = n;
      div.onclick = () => {
        activeFile = n;
        document.getElementById("code-heading").textContent = n;
        document.getElementById("code-view").textContent = files[n] || "";
        loadCodeAndVersions();
      };
      listEl.appendChild(div);
    });
    document.getElementById("code-heading").textContent = activeFile || "源码";
    document.getElementById("code-view").textContent = files[activeFile] || "";

    const vData = await api("/versions");
    const revs = vData.revisions || [];
    const selFrom = document.getElementById("diff-from");
    const selTo = document.getElementById("diff-to");
    selFrom.innerHTML = "";
    selTo.innerHTML = "";
    revs.forEach((r, idx) => {
      const label = "v" + r.number + " (" + r.id.slice(0, 8) + ")";
      selFrom.add(new Option(label, r.id, idx === Math.min(1, revs.length - 1), idx === Math.min(1, revs.length - 1)));
      selTo.add(new Option(label, r.id, idx === 0, idx === 0));
    });
  }

  document.getElementById("btn-run-diff").addEventListener("click", async () => {
    const from = document.getElementById("diff-from").value;
    const to = document.getElementById("diff-to").value;
    const res = await api("/diff?from=" + encodeURIComponent(from) + "&to=" + encodeURIComponent(to));
    document.getElementById("code-heading").textContent = "版本 Diff";
    const box = document.getElementById("code-view");
    box.innerHTML = "";
    (res.diff || "(无差异)").split("\n").forEach((line) => {
      const span = document.createElement("span");
      if (line.startsWith("+") && !line.startsWith("+++")) span.className = "diff-add";
      else if (line.startsWith("-") && !line.startsWith("---")) span.className = "diff-del";
      span.textContent = line + "\n";
      box.appendChild(span);
    });
  });

  document.getElementById("btn-restore-rev").addEventListener("click", async () => {
    const targetRev = document.getElementById("diff-from").value;
    if (!targetRev) return;
    await api("/restore", { method: "POST", json: { revision_id: targetRev } });
    showToast("已恢复源码版本，SQLite 数据完整保留");
    await loadCodeAndVersions();
    frame.contentWindow.location.reload();
  });

  // Graphical SQLite DB Browser
  async function loadDBBrowser() {
    const info = await api("/db/inspect");
    const cols = info.collections || [];
    const kv = info.kv || {};
    const listEl = document.getElementById("col-list");
    listEl.innerHTML = "";
    if (!activeCol) activeCol = (cols[0] && cols[0].name) || "__kv__";

    cols.forEach((c) => {
      const div = document.createElement("div");
      div.className = "side-item" + (activeCol === c.name ? " active" : "");
      div.innerHTML = "<span>" + c.name + "</span><span class='badge'>" + c.count + "</span>";
      div.onclick = () => { activeCol = c.name; loadDBBrowser(); };
      listEl.appendChild(div);
    });
    const kvDiv = document.createElement("div");
    kvDiv.className = "side-item" + (activeCol === "__kv__" ? " active" : "");
    kvDiv.innerHTML = "<span>KV Store</span><span class='badge'>" + Object.keys(kv).length + "</span>";
    kvDiv.onclick = () => { activeCol = "__kv__"; renderKVTable(kv); };
    listEl.appendChild(kvDiv);

    if (activeCol === "__kv__") {
      renderKVTable(kv);
    } else {
      document.getElementById("db-heading").textContent = "集合: " + activeCol;
      const res = await api("/db/query", { method: "POST", json: { collection: activeCol, limit: 200 } });
      cachedRows = res.records || [];
      renderCollectionRows();
    }
  }

  function renderKVTable(kv) {
    document.getElementById("db-heading").textContent = "键值存储 (KV Store)";
    const wrap = document.getElementById("db-table-wrap");
    const entries = Object.entries(kv);
    if (!entries.length) {
      wrap.innerHTML = "<div class='card' style='color:var(--ink-2);'>当前 KV 为空</div>";
      return;
    }
    let h = "<table class='grid'><thead><tr><th>Key</th><th>JSON Value</th></tr></thead><tbody>";
    entries.forEach(([k, v]) => {
      h += "<tr><td><code>" + esc(k) + "</code></td><td><code>" + esc(JSON.stringify(v)) + "</code></td></tr>";
    });
    h += "</tbody></table>";
    wrap.innerHTML = h;
  }

  function renderCollectionRows() {
    const q = (document.getElementById("db-filter").value || "").toLowerCase();
    const rows = cachedRows.filter((r) => !q || JSON.stringify(r).toLowerCase().includes(q));
    const wrap = document.getElementById("db-table-wrap");
    if (!rows.length) {
      wrap.innerHTML = "<div class='card' style='color:var(--ink-2);'>暂无匹配记录</div>";
      return;
    }
    const cols = ["id"];
    rows.slice(0, 25).forEach((r) => {
      Object.keys(r).forEach((k) => {
        if (!k.startsWith("_") && k !== "id" && !cols.includes(k)) cols.push(k);
      });
    });
    let h = "<table class='grid'><thead><tr>";
    cols.forEach((c) => { h += "<th>" + esc(c) + "</th>"; });
    h += "<th>操作</th></tr></thead><tbody>";
    rows.forEach((r) => {
      h += "<tr>";
      cols.forEach((c) => {
        const v = r[c];
        h += "<td>" + esc(typeof v === "object" && v !== null ? JSON.stringify(v) : String(v ?? "")) + "</td>";
      });
      h += "<td><button class='btn' data-del-id='" + esc(r.id) + "'>删除</button></td></tr>";
    });
    h += "</tbody></table>";
    wrap.innerHTML = h;
    wrap.querySelectorAll("[data-del-id]").forEach((b) => {
      b.onclick = async () => {
        if (!confirm("确认删除记录 " + b.dataset.delId + "？")) return;
        await api("/db/write", { method: "POST", json: { ops: [{ op: "delete", collection: activeCol, id: b.dataset.delId }] } });
        loadDBBrowser();
      };
    });
  }

  document.getElementById("db-filter").addEventListener("input", renderCollectionRows);
  document.getElementById("btn-db-refresh").addEventListener("click", loadDBBrowser);
  document.getElementById("btn-db-add").addEventListener("click", () => {
    document.getElementById("db-add-box").style.display = "block";
  });
  document.getElementById("btn-db-cancel-new").addEventListener("click", () => {
    document.getElementById("db-add-box").style.display = "none";
  });
  document.getElementById("btn-db-save-new").addEventListener("click", async () => {
    try {
      const targetCol = activeCol === "__kv__" ? "items" : activeCol;
      const obj = JSON.parse(document.getElementById("db-new-json").value);
      await api("/db/write", { method: "POST", json: { ops: [{ op: "create", collection: targetCol, data: obj }] } });
      activeCol = targetCol;
      document.getElementById("db-add-box").style.display = "none";
      loadDBBrowser();
      showToast("已写入 " + targetCol);
    } catch (e) {
      showToast("JSON 格式错误: " + e.message);
    }
  });
  document.getElementById("btn-db-export").addEventListener("click", () => {
    const blob = new Blob([JSON.stringify(cachedRows, null, 2)], { type: "application/json" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = (activeCol || "data") + ".json";
    a.click();
  });

  // Trace & Data Lineage
  async function loadTrace() {
    const data = await api("/trace");
    const prov = data.provenance || [];
    const provEl = document.getElementById("prov-list");
    if (!prov.length) {
      provEl.textContent = "当前微应用未声明外部文件来源（纯应用内 SQLite 数据空间）。";
    } else {
      provEl.innerHTML = prov.map((p) =>
        "<div style='margin-bottom:4px;'>• <strong>" + esc(p.label || p.path || p.artifact_id) + "</strong>" +
        (p.range ? " <code>[" + esc(p.range) + "]</code>" : "") +
        (p.revision_id ? " (rev: " + esc(p.revision_id) + ")" : "") +
        (p.note ? " — " + esc(p.note) : "") + "</div>"
      ).join("");
    }
    const evs = (data.events || []).slice().reverse();
    const wrap = document.getElementById("trace-table-wrap");
    if (!evs.length) {
      wrap.innerHTML = "<div class='card' style='color:var(--ink-2);'>尚无操作记录</div>";
      return;
    }
    let h = "<table class='grid'><thead><tr><th>#</th><th>类型</th><th>目标</th><th>摘要</th><th>行数</th><th>耗时</th></tr></thead><tbody>";
    evs.forEach((e) => {
      h += "<tr><td>" + e.seq + "</td><td><span class='badge'>" + esc(e.kind) + "</span></td><td><code>" +
        esc(e.target || "-") + "</code></td><td>" + esc(e.summary || e.error || "") + "</td><td>" +
        (e.rows || 0) + "</td><td>" + (e.duration_ms ? e.duration_ms.toFixed(2) + " ms" : "-") + "</td></tr>";
    });
    h += "</tbody></table>";
    wrap.innerHTML = h;
  }
  document.getElementById("btn-trace-refresh").addEventListener("click", loadTrace);

  // Comments & LAN Share
  async function loadComments() {
    const res = await api("/comments");
    const list = res.comments || [];
    const wrap = document.getElementById("comments-list");
    if (!list.length) {
      wrap.innerHTML = "<div class='card' style='color:var(--ink-2);'>暂无审阅批注</div>";
      return;
    }
    wrap.innerHTML = list.map((c) =>
      "<div class='card'><div style='display:flex;justify-content:space-between;margin-bottom:4px;'><strong>" +
      esc(c.author || "成员") + "</strong><span style='color:var(--ink-2);font-size:11px;'>" + esc(c.created_at || "") +
      "</span></div><div>" + esc(c.text || "") + "</div></div>"
    ).join("");
  }

  document.getElementById("btn-comment-send").addEventListener("click", async () => {
    const author = document.getElementById("comment-author").value || "成员";
    const text = document.getElementById("comment-input").value.trim();
    if (!text) return;
    await api("/comments", { method: "POST", json: { author, text } });
    document.getElementById("comment-input").value = "";
    loadComments();
    showToast(text.toLowerCase().includes("@agent") ? "已提交并唤醒 Agent 处理" : "批注已保存");
  });

  document.getElementById("btn-share").addEventListener("click", async () => {
    const res = await api("/share", { method: "POST", json: { enabled: true } });
    const url = res.lan_url || res.local_url || location.href;
    navigator.clipboard?.writeText(url).catch(() => {});
    document.getElementById("stat-share").textContent = "LAN: " + url;
    showToast("已开启局域网分享并复制链接: " + url);
  });

  document.getElementById("btn-promote").addEventListener("click", async () => {
    try {
      const res = await api("/promote", { method: "POST", json: {} });
      showToast("已导出并安装为桌面模块: " + (res.module_id || ""));
    } catch (e) {
      showToast("固化失败: " + e.message);
    }
  });

  function esc(s) {
    return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
  }

  refreshMeta().catch(() => {});
})();
</script>
</body>
</html>`,
		mode,
		html.EscapeString(title),
		string(bootJSON),
	)
}
