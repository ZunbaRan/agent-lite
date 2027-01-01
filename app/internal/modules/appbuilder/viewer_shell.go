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
	ProjectID      string
	Role           string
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
	role := strings.TrimSpace(meta.Role)
	if role == "" {
		role = "owner"
	}
	boot := map[string]any{
		"token":          token,
		"apiBase":        apiBase,
		"artifactId":     meta.ArtifactID,
		"dataSpaceId":    meta.DataSpaceID,
		"projectId":      meta.ProjectID,
		"role":           role,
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
      fetch((window.__BUILDER_BOOTSTRAP__.apiBase || "") + "/trace/error", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Builder-Token": window.__BUILDER_BOOTSTRAP__.token || "" },
        body: JSON.stringify(info)
      }).catch(function(){});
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
//   - Studio-aligned in-place element picker (including nested embed.render() sub-apps),
//     red-pen region annotation crop, numbered #N pins, and unified LoComments side rail
//   - Graphical SQLite DB Browser (collections, KV store, filter, JSON inspect, add/delete/export)
//   - Source & Revision Diff (multi-file browser + unified diff + non-destructive restore)
//   - LAN Share (/s/<token> + @Agent session wakeup) & 1-Click Promote to .almod v3 Desktop Module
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
	safeBoot := strings.ReplaceAll(string(bootJSON), "</script", "<\\/script")

	r := strings.NewReplacer(
		"__HTML_MODE__", mode,
		"__PAGE_TITLE__", html.EscapeString(title),
		"__BOOT_JSON__", safeBoot,
	)
	return r.Replace(viewerShellHTMLTemplate)
}

const viewerShellHTMLTemplate = `<!doctype html>
<html lang="zh-CN" class="__HTML_MODE__" data-mode="__HTML_MODE__" data-theme="__HTML_MODE__">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>__PAGE_TITLE__ · Artifacts Builder</title>
  <link rel="stylesheet" href="/_lan/lo-comments.css">
  <script src="/_lan/lo-comments.js"></script>
  <style>
    :root {
      --bg: #f8f6f2;
      --surface: #ffffff;
      --surface-2: #f1ede6;
      --ink: #1e1c19;
      --ink-2: #68635a;
      --ink-3: #8c867c;
      --line: #e3ded4;
      --accent: #2f5fd0;
      --accent-soft: #e6edff;
      --brand: #c96442;
      --brand-soft: #fbece6;
      --ok: #237a4b;
      --ok-bg: #e1f4e8;
      --err: #c93b3b;
      --err-bg: #fdf1f1;
      --m3-lowest: var(--surface);
      --m3-low: var(--bg);
      --m3-container: var(--surface-2);
      --m3-ink: var(--ink);
      --m3-ink-2: var(--ink-2);
      --m3-ink-3: var(--ink-3);
      --m3-line: var(--line);
      --m3-primary: var(--accent);
      --m3-on-primary: #ffffff;
      --m3-primary-container: var(--accent-soft);
      --m3-elev-3: 0 14px 36px rgba(15, 23, 42, 0.16);
      --lo-rail-w-eff: min(var(--lo-rail-w, 320px), max(280px, 45vw));
    }
    html[data-mode="dark"] {
      --bg: #141413;
      --surface: #1d1c1a;
      --surface-2: #272522;
      --ink: #f3f0ea;
      --ink-2: #a39d93;
      --ink-3: #7f7a71;
      --line: #33302c;
      --accent: #8cb0f5;
      --accent-soft: rgba(140, 176, 245, 0.16);
      --brand: #e07a57;
      --brand-soft: #36221b;
      --ok: #46b879;
      --ok-bg: rgba(70, 184, 121, 0.16);
      --err: #ef6b6b;
      --err-bg: #2e1919;
      --m3-on-primary: #13213c;
      --m3-elev-3: 0 16px 40px rgba(0, 0, 0, 0.52);
    }
    * { box-sizing: border-box; }
    html, body { margin: 0; padding: 0; height: 100%; overflow: hidden; background: var(--bg); color: var(--ink); font-family: -apple-system, BlinkMacSystemFont, "PingFang SC", "Inter", system-ui, sans-serif; font-size: 13px; }
    .shell { display: flex; flex-direction: column; height: 100vh; width: 100vw; }
    .topbar { display: flex; align-items: center; gap: 7px; padding: 6px 12px; background: var(--surface); border-bottom: 1px solid var(--line); flex-shrink: 0; flex-wrap: wrap; z-index: 30; }
    .brand-title { font-weight: 650; font-size: 13.5px; max-width: 240px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
    .badge { font-size: 11px; padding: 2px 8px; border-radius: 999px; background: var(--surface-2); color: var(--ink-2); border: 1px solid var(--line); font-variant-numeric: tabular-nums; }
    .tabs, .seg-group { display: inline-flex; gap: 2px; background: var(--surface-2); padding: 2px; border-radius: 9px; border: 1px solid var(--line); align-items: center; }
    .tab-btn, .seg-btn { border: 0; background: transparent; color: var(--ink-2); padding: 4px 10px; border-radius: 6px; font-size: 12px; font-weight: 550; cursor: pointer; display: inline-flex; align-items: center; gap: 4px; white-space: nowrap; }
    .tab-btn.active, .seg-btn.active { background: var(--surface); color: var(--ink); box-shadow: 0 1px 2px rgba(0,0,0,0.08); }
    .seg-btn[data-rmode="inspect"].active { color: var(--accent); }
    .seg-btn[data-rmode="redpen"].active { color: #d93832; }
    .spacer { flex: 1; }
    .btn { border: 1px solid var(--line); background: var(--surface); color: var(--ink); padding: 4px 10px; border-radius: 7px; font-size: 12px; font-weight: 550; cursor: pointer; display: inline-flex; align-items: center; gap: 5px; white-space: nowrap; }
    .btn:hover { background: var(--surface-2); }
    .btn.active { background: var(--accent-soft); border-color: color-mix(in srgb, var(--accent) 42%, var(--line)); color: var(--accent); }
    .btn-primary { background: var(--brand); color: #fff; border-color: var(--brand); }
    .btn-primary:hover { opacity: 0.92; background: var(--brand); }
    .lo-cnt-badge { display: inline-flex; align-items: center; justify-content: center; min-width: 17px; height: 16px; padding: 0 5px; border-radius: 999px; background: var(--accent); color: var(--m3-on-primary); font-size: 11px; font-weight: 650; font-variant-numeric: tabular-nums; }
    .lo-cnt-badge[hidden] { display: none; }
    .err-banner { display: none; align-items: center; gap: 10px; padding: 8px 12px; background: var(--err-bg); color: var(--err); border-bottom: 1px solid var(--err); font-size: 12px; flex-shrink: 0; }
    .err-banner.visible { display: flex; }
    .toast { position: fixed; bottom: 38px; right: 16px; background: var(--ink); color: var(--surface); padding: 8px 14px; border-radius: 8px; font-size: 12px; display: none; z-index: 1300; box-shadow: var(--m3-elev-3); }
    .toast.show { display: block; }

    .workspace-body { flex: 1; min-height: 0; display: flex; position: relative; overflow: hidden; }
    .main-area { flex: 1; min-width: 0; min-height: 0; display: flex; position: relative; }
    .panel { display: none; flex: 1; min-height: 0; min-width: 0; overflow: auto; }
    .panel.active { display: flex; }

    /* Preview stage & Studio anchored inspection overlay */
    .preview-stage { position: relative; flex: 1; min-width: 0; height: 100%; overflow: hidden; background: var(--surface); }
    iframe.app-frame { border: 0; width: 100%; height: 100%; background: var(--surface); display: block; }
    .redpen-svg { position: absolute; inset: 0; width: 100%; height: 100%; pointer-events: none; z-index: 12; }
    .inspect-box { position: absolute; pointer-events: none; z-index: 13; border: 2px solid var(--accent); background: rgba(47, 95, 208, 0.08); border-radius: 6px; display: none; transition: left 0.05s linear, top 0.05s linear, width 0.05s linear, height 0.05s linear; }
    .inspect-box.pinned { border-style: solid; box-shadow: 0 0 0 3px rgba(47, 95, 208, 0.18); background: rgba(47, 95, 208, 0.11); }
    .inspect-tag { position: absolute; left: -2px; top: -24px; background: var(--accent); color: var(--m3-on-primary); font-size: 11px; font-weight: 600; padding: 2px 7px; border-radius: 5px; white-space: nowrap; max-width: 340px; overflow: hidden; text-overflow: ellipsis; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; box-shadow: 0 2px 8px rgba(0,0,0,0.16); }
    .stage-pins-layer { position: absolute; inset: 0; pointer-events: none; z-index: 14; overflow: hidden; }
    .comment-pin { pointer-events: auto; position: absolute; transform: translate(-50%, -50%); min-width: 24px; height: 24px; padding: 0 6px; border-radius: 999px 999px 999px 4px; border: 1.5px solid #fff; background: var(--accent); color: var(--m3-on-primary); font-size: 11px; font-weight: 700; cursor: pointer; box-shadow: 0 4px 12px rgba(15, 23, 42, 0.25); display: inline-flex; align-items: center; justify-content: center; font-variant-numeric: tabular-nums; transition: transform 0.12s ease; }
    .comment-pin:hover, .comment-pin.active { transform: translate(-50%, -50%) scale(1.12); z-index: 2; }
    .comment-pin.is-redpen { background: #d93832; color: #fff; }
    .stage-hit-layer { position: absolute; inset: 0; z-index: 15; display: none; cursor: crosshair; background: transparent; touch-action: none; }
    .stage-hit-layer.active { display: block; }
    .mode-hint-bar { position: absolute; top: 10px; left: 50%; transform: translateX(-50%); z-index: 18; display: none; align-items: center; gap: 8px; padding: 5px 12px; border-radius: 999px; background: color-mix(in srgb, var(--surface) 92%, transparent); backdrop-filter: blur(10px); border: 1px solid var(--line); box-shadow: var(--m3-elev-3); font-size: 12px; color: var(--ink); white-space: nowrap; }
    .mode-hint-bar.show { display: inline-flex; }
    .rp-tool-btn { border: 1px solid var(--line); background: var(--surface-2); color: var(--ink-2); border-radius: 999px; padding: 2px 8px; font-size: 11px; font-weight: 600; cursor: pointer; }
    .rp-tool-btn.active { background: #d93832; border-color: #d93832; color: #fff; }

    /* Studio Pin Popover */
    .pin-popover { position: fixed; z-index: 1150; width: 336px; max-width: calc(100vw - 24px); background: var(--surface); border: 1px solid var(--line); border-radius: 12px; padding: 11px; box-shadow: var(--m3-elev-3); display: none; flex-direction: column; gap: 8px; }
    .pin-popover.open { display: flex; }
    .pin-pop-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
    .anchor-code-chip { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 11px; font-weight: 600; padding: 3px 7px; border-radius: 6px; background: var(--accent-soft); color: var(--accent); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 274px; }
    .pin-icon-x { border: 0; background: transparent; color: var(--ink-2); width: 24px; height: 24px; border-radius: 6px; cursor: pointer; display: inline-grid; place-items: center; font-size: 13px; }
    .pin-icon-x:hover { background: var(--surface-2); color: var(--ink); }
    .quote-preview { font-size: 11.5px; color: var(--ink-2); background: var(--surface-2); border-left: 2.5px solid var(--accent); padding: 5px 8px; border-radius: 4px; max-height: 52px; overflow: hidden; text-overflow: ellipsis; }
    .redpen-thumb-wrap { display: none; border: 1px solid var(--line); border-radius: 8px; overflow: hidden; background: var(--surface-2); max-height: 132px; }
    .redpen-thumb-wrap.show { display: block; }
    .redpen-thumb-wrap img { display: block; width: 100%; max-height: 132px; object-fit: contain; }
    .quick-chips { display: flex; flex-wrap: wrap; gap: 5px; }
    .chip-btn { border: 1px solid var(--line); background: var(--surface-2); color: var(--ink-2); border-radius: 999px; padding: 2px 8px; font-size: 11px; cursor: pointer; }
    .chip-btn:hover { color: var(--ink); border-color: var(--accent); }
    .pin-textarea { width: 100%; min-height: 66px; max-height: 160px; resize: vertical; background: var(--bg); color: var(--ink); border: 1px solid var(--line); border-radius: 8px; padding: 7px 9px; font: 12.5px/1.45 inherit; outline: none; }
    .pin-textarea:focus { border-color: var(--accent); }

    /* Shared LoComments Right Rail */
    aside.right-rail.lo-rail { position: relative; flex: 0 0 auto; width: var(--lo-rail-w-eff, 320px); min-width: 0; min-height: 0; padding: 0; display: flex; flex-direction: column; overflow: hidden; background: var(--surface); border-left: 1px solid var(--line); }
    aside.right-rail.lo-rail.collapsed { display: none; }
    aside.right-rail.lo-rail > .lo-rail-mount { flex: 1 1 auto; min-height: 0; display: flex; flex-direction: column; }
    .lo-rail-x { width: 26px; height: 26px; padding: 0; border-radius: 7px; border: 0; background: transparent; color: var(--ink-2); display: inline-grid; place-items: center; cursor: pointer; flex-shrink: 0; margin-left: 6px; }
    .lo-rail-x:hover { background: var(--surface-2); color: var(--ink); }
    .lo-rail-resizer { position: absolute; top: 0; left: 0; bottom: 0; width: 8px; cursor: col-resize; z-index: 30; touch-action: none; background: transparent; }
    .lo-rail-resizer::after { content: ""; position: absolute; top: 0; bottom: 0; left: 0; width: 2px; background: transparent; transition: background-color 0.14s ease; }
    .lo-rail-resizer:hover::after, .lo-rail-resizer.dragging::after { background: var(--accent); }
    body.lo-rail-resizing, body.lo-rail-resizing * { user-select: none !important; cursor: col-resize !important; }
    body.lo-rail-resizing iframe { pointer-events: none !important; }
    @media (max-width: 1060px) {
      aside.right-rail.lo-rail { position: fixed; top: 43px; right: 0; bottom: 25px; z-index: 900; width: min(348px, 92vw); box-shadow: var(--m3-elev-3); }
      .lo-rail-resizer { display: none; }
    }

    .split { display: flex; width: 100%; height: 100%; min-height: 0; }
    .side-list { width: 220px; border-right: 1px solid var(--line); background: var(--surface); overflow-y: auto; padding: 8px; flex-shrink: 0; }
    .side-item { display: flex; justify-content: space-between; align-items: center; padding: 6px 9px; border-radius: 7px; cursor: pointer; font-size: 12px; color: var(--ink-2); margin-bottom: 2px; }
    .side-item.active, .side-item:hover { background: var(--surface-2); color: var(--ink); font-weight: 550; }
    .content-pane { flex: 1; min-width: 0; overflow: auto; padding: 14px; background: var(--bg); }
    pre.code-box { margin: 0; padding: 14px; background: var(--surface); border: 1px solid var(--line); border-radius: 10px; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; line-height: 1.5; overflow: auto; white-space: pre; }
    .diff-add { background: rgba(35, 122, 75, 0.14); color: var(--ok); display: block; }
    .diff-del { background: rgba(201, 59, 59, 0.14); color: var(--err); display: block; }
    table.grid { width: 100%; border-collapse: collapse; background: var(--surface); border: 1px solid var(--line); border-radius: 10px; overflow: hidden; font-size: 12px; }
    table.grid th, table.grid td { padding: 7px 10px; border-bottom: 1px solid var(--line); text-align: left; vertical-align: top; font-variant-numeric: tabular-nums; }
    table.grid th { background: var(--surface-2); font-weight: 600; color: var(--ink-2); }
    .card { background: var(--surface); border: 1px solid var(--line); border-radius: 10px; padding: 12px; margin-bottom: 10px; }
    .statusbar { display: flex; align-items: center; gap: 12px; padding: 4px 12px; background: var(--surface); border-top: 1px solid var(--line); font-size: 11px; color: var(--ink-2); flex-shrink: 0; font-variant-numeric: tabular-nums; white-space: nowrap; overflow-x: auto; }
    .statusbar > * { white-space: nowrap; flex-shrink: 0; }
    input.inp, textarea.inp, select.inp { background: var(--surface); color: var(--ink); border: 1px solid var(--line); border-radius: 7px; padding: 5px 9px; font-size: 12px; font-family: inherit; }
  </style>
</head>
<body>
<div class="shell">
  <div class="topbar">
    <span class="brand-title" id="app-title"></span>
    <span class="badge" id="rev-badge">v1</span>
    <span class="badge" id="guest-role-badge" style="display:none;"></span>
    <div class="tabs">
      <button class="tab-btn active" data-tab="preview">运行</button>
      <button class="tab-btn" data-tab="db">数据</button>
      <button class="tab-btn" data-tab="code">版本 & 源码</button>
    </div>
    <div class="spacer"></div>
    <div class="seg-group" id="review-mode-group" title="切换正常交互、点选元素批注或红笔圈画批注">
      <button type="button" class="seg-btn active" data-rmode="play">▷ 交互</button>
      <button type="button" class="seg-btn" data-rmode="inspect">◎ 点选</button>
      <button type="button" class="seg-btn" data-rmode="redpen">✎ 圈画</button>
    </div>
    <button class="btn" id="btn-reload" title="重新加载预览">↻ 刷新</button>
    <span id="share-group" style="display:inline-flex;align-items:center;gap:4px;">
      <select class="inp" id="share-role-sel" title="局域网分享权限" style="padding:3px 7px;height:28px;">
        <option value="editor" selected>协同试用 (可改数据+批注)</option>
        <option value="commenter">仅批注 (数据只读)</option>
        <option value="viewer">只读浏览</option>
      </select>
      <button class="btn" id="btn-share">局域网分享</button>
    </span>
    <button class="btn" id="btn-promote">固化为桌面模块</button>
    <button type="button" class="btn" id="btn-toggle-comments" aria-pressed="false" title="打开/收起锚定批注栏">
      <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>
      <span>批注</span>
      <span class="lo-cnt-badge" id="open-comments-count" hidden>0</span>
    </button>
    <button type="button" id="lo-identity-pill" style="display:none;"></button>
  </div>

  <div class="err-banner" id="err-banner">
    <span id="err-text" style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;"></span>
    <button class="btn btn-primary" id="btn-fix-err">发给 Agent 自动修复</button>
    <button class="btn" id="btn-dismiss-err">忽略</button>
  </div>

  <div class="workspace-body">
    <div class="main-area">
      <div class="panel active" id="panel-preview">
        <div class="preview-stage" id="preview-stage">
          <iframe class="app-frame" id="app-frame" sandbox="allow-scripts allow-same-origin allow-forms allow-downloads allow-modals"></iframe>
          <svg class="redpen-svg" id="redpen-svg"></svg>
          <div class="inspect-box" id="inspect-box"><span class="inspect-tag" id="inspect-tag"></span></div>
          <div class="stage-pins-layer" id="stage-pins-layer"></div>
          <div class="mode-hint-bar" id="mode-hint-bar">
            <span id="mode-hint-text"></span>
            <span id="redpen-tools" style="display:none;gap:4px;">
              <button type="button" class="rp-tool-btn active" data-rptool="box">矩形框</button>
              <button type="button" class="rp-tool-btn" data-rptool="free">画笔</button>
            </span>
            <button type="button" class="rp-tool-btn" id="btn-exit-mode">退出 (Esc)</button>
          </div>
          <div class="stage-hit-layer" id="stage-hit-layer"></div>
        </div>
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
              <textarea class="inp" id="db-new-json" rows="3" style="width:100%;font-family:ui-monospace,monospace;">{"title":"示例记录","amount":100}</textarea>
              <div style="margin-top:8px;display:flex;gap:8px;">
                <button class="btn btn-primary" id="btn-db-save-new">写入 SQLite</button>
                <button class="btn" id="btn-db-cancel-new">取消</button>
              </div>
            </div>
            <div id="db-table-wrap"></div>
          </div>
        </div>
      </div>
    </div>

    <aside class="right-rail lo-rail collapsed" id="right-rail">
      <div class="lo-rail-mount" id="lo-rail-mount"></div>
    </aside>
  </div>

  <div class="statusbar">
    <span>本地离线运行 · 零 CDN</span>
    <span id="stat-ds">DataSpace: -</span>
    <span id="stat-pkgs">Runtime: React 18 TSX</span>
    <div class="spacer"></div>
    <span id="stat-share"></span>
  </div>
</div>

<div class="pin-popover" id="pin-popover">
  <div class="pin-pop-head">
    <span class="anchor-code-chip" id="pin-anchor-chip">App.tsx · body</span>
    <button type="button" class="pin-icon-x" id="pin-close-btn" title="关闭">✕</button>
  </div>
  <div class="quote-preview" id="pin-quote-preview" style="display:none;"></div>
  <div class="redpen-thumb-wrap" id="pin-thumb-wrap">
    <img id="pin-thumb-img" alt="红笔圈画标注截图" />
  </div>
  <div class="quick-chips" id="pin-quick-chips">
    <button type="button" class="chip-btn" data-prompt="@Agent 请优化此组件的视觉层次与排版对齐">优化排版样式</button>
    <button type="button" class="chip-btn" data-prompt="@Agent 请完善此处的点击交互与数据联动逻辑">完善交互联动</button>
    <button type="button" class="chip-btn" data-prompt="@Agent 请解释此组件的数据来源与计算口径">解释计算逻辑</button>
  </div>
  <textarea class="pin-textarea" id="pin-comment-input" data-lo-mention placeholder="输入批注，@Agent 可直接让助手改稿或解释…（Enter 发送，Shift+Enter 换行）"></textarea>
  <div style="display:flex;align-items:center;justify-content:space-between;gap:6px;">
    <button type="button" class="btn" id="pin-at-btn" title="插入 @Agent">@Agent</button>
    <button type="button" class="btn btn-primary" id="pin-submit-btn">发布批注</button>
  </div>
</div>

<div class="toast" id="toast"></div>

<script>
(function() {
  const BOOT = __BOOT_JSON__;
  const $ = (id) => document.getElementById(id);
  $("app-title").textContent = BOOT.title || "Micro-App";
  const frame = $("app-frame");
  frame.src = BOOT.frameURL;

  const isReadOnlyViewer = Boolean(BOOT.isGuest && BOOT.guestRole === "viewer");
  const isCommenterOnly = Boolean(BOOT.isGuest && BOOT.guestRole === "commenter");
  const canWriteDB = !BOOT.isGuest || BOOT.guestRole === "editor";
  function canComment() { return !isReadOnlyViewer; }

  document.documentElement.dataset.role = BOOT.guestRole || "owner";
  if (BOOT.isGuest || BOOT.nativeHost) {
    $("btn-promote").style.display = "none";
    $("share-group").style.display = "none";
  }
  if (BOOT.isGuest) {
    const rb = $("guest-role-badge");
    rb.style.display = "inline-block";
    rb.textContent = BOOT.guestRole === "editor"
      ? "协同试用"
      : (BOOT.guestRole === "viewer" ? "只读浏览" : "仅批注 · 数据只读");
    // Pi Roam role-tailored UI: guests do not get raw source-restore developer tabs.
    const codeTab = document.querySelector('.tab-btn[data-tab="code"]');
    if (codeTab) codeTab.style.display = "none";
  }
  if (!canWriteDB) {
    $("btn-db-add").style.display = "none";
  }
  if (BOOT.nativeHost) {
    $("app-title").style.display = "none";
    $("rev-badge").style.display = "none";
  }
  if (isReadOnlyViewer || isCommenterOnly) {
    // Pure consumer App Shell for viewers & commenters: hide raw SQLite & dev status chrome.
    const tabsEl = document.querySelector(".tabs");
    if (tabsEl) tabsEl.style.display = "none";
    const statusBar = document.querySelector(".statusbar");
    if (statusBar) statusBar.style.display = "none";
    $("rev-badge").style.display = "none";
  }
  if (isReadOnlyViewer) {
    $("review-mode-group").style.display = "none";
    $("btn-toggle-comments").style.display = "none";
  }

  function showToast(msg) {
    const t = $("toast");
    t.textContent = msg;
    t.classList.add("show");
    clearTimeout(t._tm);
    t._tm = setTimeout(() => t.classList.remove("show"), 2800);
  }

  function esc(s) {
    return String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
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
  let activeTab = "preview";
  let activeFile = "";
  let activeCol = "";
  let cachedRows = [];
  let lastRuntimeErr = null;

  const reviewState = {
    mode: "play",          // "play" | "inspect" | "redpen"
    redPenTool: "box",     // "box" | "free"
    redPenMarks: [],
    activeDraw: null,
    pinnedDraft: null,
    activeAnchor: null,    // optional pending anchor set in rail composer
    threads: [],
    selectedThreadId: "",
    rail: null,
    railAutoOpened: false,
    authorName: ""
  };

  function currentAuthorName() {
    if (reviewState.authorName) return reviewState.authorName;
    if (window.LoComments && LoComments.identity) {
      const saved = LoComments.identity.saved();
      if (saved) return saved;
      if (!BOOT.isGuest) return "本机主办";
      return LoComments.identity.name();
    }
    return BOOT.isGuest ? "局域网成员" : "本机主办";
  }

  function initIdentityPill() {
    if (!window.LoComments || !LoComments.identity) return;
    const pill = $("lo-identity-pill");
    reviewState.authorName = currentAuthorName();
    pill.style.display = "inline-grid";
    LoComments.identity.paintButton(pill, reviewState.authorName);
    pill.addEventListener("click", () => {
      LoComments.identity.openPopover(pill, {
        name: reviewState.authorName,
        note: "微应用批注与 @Agent 请求会显示这个署名",
        onSave: (next) => {
          reviewState.authorName = LoComments.identity.set(next) || next;
          LoComments.identity.paintButton(pill, reviewState.authorName);
          window.dispatchEvent(new CustomEvent("lo:viewer-renamed", { detail: { name: reviewState.authorName } }));
          return reviewState.authorName;
        }
      });
    });
  }

  async function refreshMeta() {
    appMeta = await api("/meta");
    $("app-title").textContent = appMeta.title || BOOT.title;
    $("rev-badge").textContent = "v" + (appMeta.revision_number || 1);
    $("stat-ds").textContent = "DataSpace: " + (appMeta.data_space_id || "-");
    if (appMeta.imports && appMeta.imports.length) {
      $("stat-pkgs").textContent = "Imports: " + appMeta.imports.join(", ");
    }
    if (appMeta.lan_url) {
      $("stat-share").textContent = "LAN: " + appMeta.lan_url;
    }
  }

  // Tab switching
  function switchTab(tab) {
    activeTab = tab;
    document.querySelectorAll(".tab-btn").forEach((b) => b.classList.toggle("active", b.dataset.tab === tab));
    document.querySelectorAll(".panel").forEach((p) => p.classList.toggle("active", p.id === "panel-" + tab));
    if (!isReadOnlyViewer) {
      $("review-mode-group").style.display = tab === "preview" ? "inline-flex" : "none";
    }
    if (tab !== "preview" && reviewState.mode !== "play") {
      setReviewMode("play");
    }
    if (tab === "code") loadCodeAndVersions();
    if (tab === "db") loadDBBrowser();
    if (tab === "preview") schedulePinSync();
  }

  document.querySelectorAll(".tab-btn").forEach((btn) => {
    btn.addEventListener("click", () => switchTab(btn.dataset.tab));
  });

  $("btn-reload").addEventListener("click", () => {
    frame.contentWindow.location.reload();
  });

  // Runtime error self-repair bridge
  window.addEventListener("message", (ev) => {
    const d = ev.data || {};
    if (d.type === "builder:runtime_error" && d.error) {
      lastRuntimeErr = d.error;
      $("err-text").textContent = "运行异常: " + (d.error.message || "Unknown error");
      $("err-banner").classList.add("visible");
    } else if (d.type === "builder:toast" && d.message) {
      showToast(d.message);
    }
  });
  $("btn-dismiss-err").addEventListener("click", () => {
    $("err-banner").classList.remove("visible");
  });
  $("btn-fix-err").addEventListener("click", async () => {
    if (!lastRuntimeErr) return;
    const prompt = "请修复当前 Artifacts Builder 微应用的运行时错误（保留现有 DataSpace 数据）：\n" +
      (lastRuntimeErr.message || "") + "\n" + (lastRuntimeErr.stack || "");
    await api("/agent/request", { method: "POST", json: { prompt, deliver: BOOT.isGuest ? "draft" : "send" } });
    showToast(BOOT.isGuest ? "已填入主办方输入框草稿" : "已将错误堆栈发给 Agent 修复");
  });

  // ---------- Studio-Aligned Element Picker & Red-Pen Annotation ----------

  function computeCssSelector(el, doc) {
    if (!el || el.nodeType !== 1) return "body";
    const tag = el.tagName.toLowerCase();
    if (tag === "html" || tag === "body") return "body";
    if (el.id) return "#" + CSS.escape(el.id);
    const parts = [];
    let cur = el;
    while (cur && cur.nodeType === 1 && cur !== doc.documentElement && cur !== doc.body && parts.length < 4) {
      let seg = cur.tagName.toLowerCase();
      if (cur.id) {
        parts.unshift("#" + CSS.escape(cur.id));
        break;
      }
      const classes = Array.from(cur.classList || [])
        .filter((c) => c && !c.startsWith("__al") && !c.startsWith("tw-"))
        .slice(0, 2);
      if (classes.length) {
        seg += "." + classes.map((c) => CSS.escape(c)).join(".");
      }
      const parent = cur.parentElement;
      if (parent) {
        const sameSibs = Array.from(parent.children).filter((s) => s.tagName === cur.tagName);
        if (sameSibs.length > 1) {
          const idx = sameSibs.indexOf(cur) + 1;
          try {
            if (!classes.length || parent.querySelectorAll(":scope > " + seg).length > 1) {
              seg += ":nth-of-type(" + idx + ")";
            }
          } catch (_) {
            seg += ":nth-of-type(" + idx + ")";
          }
        }
      }
      parts.unshift(seg);
      const candidate = parts.join(" > ");
      try {
        if (doc.querySelectorAll(candidate).length === 1) return candidate;
      } catch (_) {}
      cur = parent;
    }
    return parts.join(" > ") || tag;
  }

  // Recursively inspects #app-frame and any nested same-origin embed.render() child iframes.
  function inspectStageAt(clientX, clientY) {
    const stage = $("preview-stage");
    const sRect = stage.getBoundingClientRect();
    const stageX = clientX - sRect.left;
    const stageY = clientY - sRect.top;
    if (stageX < 0 || stageY < 0 || stageX > sRect.width || stageY > sRect.height) return null;

    let curDoc = null;
    let curWin = null;
    try {
      curDoc = frame.contentDocument;
      curWin = frame.contentWindow;
    } catch (_) {}
    if (!curDoc || !curDoc.body) {
      return {
        selector: "point(" + Math.round(stageX) + "," + Math.round(stageY) + ")",
        shortTag: "视图坐标",
        badge: Math.round(stageX) + "," + Math.round(stageY),
        text: "",
        embedArtifactId: "",
        embedTitle: "",
        rect: { x: Math.max(0, Math.round(stageX - 28)), y: Math.max(0, Math.round(stageY - 16)), w: 56, h: 32 },
        htmlSnippet: ""
      };
    }

    let offsetX = 0;
    let offsetY = 0;
    let localX = stageX;
    let localY = stageY;
    let embedArtifactId = "";
    let embedTitle = "";
    let el = curDoc.elementFromPoint(localX, localY) || curDoc.body;

    for (let depth = 0; depth < 6 && el && el.tagName === "IFRAME"; depth++) {
      let childDoc = null;
      let childWin = null;
      try {
        childDoc = el.contentDocument;
        childWin = el.contentWindow;
      } catch (_) {}
      if (!childDoc || !childDoc.body) break;
      const ir = el.getBoundingClientRect();
      offsetX += ir.left;
      offsetY += ir.top;
      localX -= ir.left;
      localY -= ir.top;
      const boot = childWin && childWin.__BUILDER_BOOTSTRAP__;
      if (boot && boot.artifactId) {
        embedArtifactId = String(boot.artifactId);
        embedTitle = String(childDoc.title || "");
      }
      curDoc = childDoc;
      curWin = childWin;
      const inner = curDoc.elementFromPoint(localX, localY);
      if (!inner) break;
      el = inner;
    }

    if (el === curDoc.documentElement) el = curDoc.body;
    const r = el.getBoundingClientRect();
    const selector = computeCssSelector(el, curDoc);
    const cls = Array.from(el.classList || []).filter((c) => c && !c.startsWith("__al")).slice(0, 2).join(".");
    const tagBase = el.tagName.toLowerCase();
    const shortTag = tagBase + (el.id ? ("#" + el.id) : (cls ? ("." + cls) : ""));
    const prefix = embedArtifactId ? ("子应用" + (embedTitle ? ("(" + embedTitle + ")") : "") + " · ") : "";
    const badge = prefix + shortTag + " · " + Math.round(r.width) + "×" + Math.round(r.height);
    const rawText = String(el.innerText || el.value || el.getAttribute("aria-label") || el.getAttribute("placeholder") || el.getAttribute("title") || "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 120);

    return {
      selector,
      shortTag,
      badge,
      text: rawText,
      embedArtifactId,
      embedTitle,
      rect: {
        x: Math.max(0, Math.round(offsetX + r.left)),
        y: Math.max(0, Math.round(offsetY + r.top)),
        w: Math.max(14, Math.round(r.width)),
        h: Math.max(14, Math.round(r.height))
      },
      htmlSnippet: (el.outerHTML || "").slice(0, 320)
    };
  }

  function findTargetDocumentAndOffset(embedArtifactId) {
    let rootDoc = null;
    try { rootDoc = frame.contentDocument; } catch (_) {}
    if (!rootDoc) return null;
    if (!embedArtifactId) return { doc: rootDoc, offsetX: 0, offsetY: 0 };

    function walk(doc, ox, oy, depth) {
      if (depth > 6) return null;
      const iframes = Array.from(doc.querySelectorAll("iframe"));
      for (const ifr of iframes) {
        try {
          const cw = ifr.contentWindow;
          const cd = ifr.contentDocument;
          if (!cd) continue;
          const r = ifr.getBoundingClientRect();
          const nx = ox + r.left;
          const ny = oy + r.top;
          if (cw && cw.__BUILDER_BOOTSTRAP__ && cw.__BUILDER_BOOTSTRAP__.artifactId === embedArtifactId) {
            return { doc: cd, offsetX: nx, offsetY: ny };
          }
          const found = walk(cd, nx, ny, depth + 1);
          if (found) return found;
        } catch (_) {}
      }
      return null;
    }
    return walk(rootDoc, 0, 0, 0) || { doc: rootDoc, offsetX: 0, offsetY: 0 };
  }

  function showInspectBox(info, pinned) {
    const box = $("inspect-box");
    const tag = $("inspect-tag");
    if (!info || !info.rect) {
      if (!pinned) hideInspectBox();
      return;
    }
    box.style.display = "block";
    box.classList.toggle("pinned", Boolean(pinned));
    box.style.left = info.rect.x + "px";
    box.style.top = info.rect.y + "px";
    box.style.width = info.rect.w + "px";
    box.style.height = info.rect.h + "px";
    tag.textContent = info.badge || info.selector || "";
    tag.style.top = info.rect.y < 26 ? "2px" : "-24px";
  }

  function hideInspectBox() {
    const box = $("inspect-box");
    box.classList.remove("pinned");
    box.style.display = "none";
  }

  function renderRedPenSVG() {
    const svg = $("redpen-svg");
    const marks = reviewState.redPenMarks.slice();
    if (reviewState.activeDraw && reviewState.activeDraw.currentMark) {
      marks.push(reviewState.activeDraw.currentMark);
    }
    svg.innerHTML = marks.map((m) => {
      const col = "#d93832";
      if (m.kind === "box") {
        return '<rect x="' + m.x + '" y="' + m.y + '" width="' + Math.max(2, m.w) + '" height="' + Math.max(2, m.h) + '" rx="6" fill="' + col + '" fill-opacity="0.10" stroke="' + col + '" stroke-width="2.8" />';
      }
      if (m.kind === "free" && Array.isArray(m.points) && m.points.length > 1) {
        const d = m.points.map((pt, i) => (i === 0 ? "M" : "L") + pt[0].toFixed(1) + " " + pt[1].toFixed(1)).join(" ");
        return '<path d="' + d + '" fill="none" stroke="' + col + '" stroke-width="3.2" stroke-linecap="round" stroke-linejoin="round" />';
      }
      return "";
    }).join("");
  }

  function roundRectPath(ctx, x, y, w, h, r) {
    const rad = Math.max(0, Math.min(r, Math.min(w, h) / 2));
    ctx.beginPath();
    ctx.moveTo(x + rad, y);
    ctx.arcTo(x + w, y, x + w, y + h, rad);
    ctx.arcTo(x + w, y + h, x, y + h, rad);
    ctx.arcTo(x, y + h, x, y, rad);
    ctx.arcTo(x, y, x + w, y, rad);
    ctx.closePath();
  }

  function paintDocToCropCanvas(ctx, doc, win, offsetX, offsetY, cropX, cropY, cropW, cropH, depth) {
    if (!doc || !doc.body || !win || depth > 5) return;
    try {
      const bodyCS = win.getComputedStyle(doc.body);
      if (depth === 0 && bodyCS.backgroundColor && bodyCS.backgroundColor !== "rgba(0, 0, 0, 0)") {
        ctx.fillStyle = bodyCS.backgroundColor;
        ctx.fillRect(0, 0, cropW, cropH);
      }
      const nodes = Array.from(doc.body.querySelectorAll("*")).slice(0, 280);
      for (const el of nodes) {
        const r = el.getBoundingClientRect();
        const absL = offsetX + r.left;
        const absT = offsetY + r.top;
        if (r.width < 2 || r.height < 2) continue;
        if (absL + r.width < cropX || absL > cropX + cropW || absT + r.height < cropY || absT > cropY + cropH) continue;
        const cs = win.getComputedStyle(el);
        if (cs.display === "none" || cs.visibility === "hidden" || Number(cs.opacity) === 0) continue;
        const lx = absL - cropX;
        const ly = absT - cropY;
        const rad = Math.min(18, parseFloat(cs.borderRadius) || 0);
        if (cs.backgroundColor && cs.backgroundColor !== "rgba(0, 0, 0, 0)" && cs.backgroundColor !== "transparent") {
          ctx.fillStyle = cs.backgroundColor;
          roundRectPath(ctx, lx, ly, r.width, r.height, rad);
          ctx.fill();
        }
        const bw = parseFloat(cs.borderTopWidth) || 0;
        if (bw > 0 && cs.borderTopColor && cs.borderTopColor !== "rgba(0, 0, 0, 0)") {
          ctx.strokeStyle = cs.borderTopColor;
          ctx.lineWidth = Math.min(3, bw);
          roundRectPath(ctx, lx, ly, r.width, r.height, rad);
          ctx.stroke();
        }
        if (el.tagName === "CANVAS") {
          try { ctx.drawImage(el, lx, ly, r.width, r.height); } catch (_) {}
        } else if (el.tagName === "IFRAME") {
          try {
            if (el.contentDocument && el.contentWindow) {
              paintDocToCropCanvas(ctx, el.contentDocument, el.contentWindow, absL, absT, cropX, cropY, cropW, cropH, depth + 1);
            }
          } catch (_) {}
        }
        let directText = "";
        for (const cn of el.childNodes) {
          if (cn.nodeType === 3 && cn.nodeValue.trim()) directText += cn.nodeValue.trim() + " ";
        }
        directText = directText.trim();
        if (directText) {
          const fSize = Math.max(10, Math.min(28, parseFloat(cs.fontSize) || 13));
          ctx.font = (cs.fontWeight || "500") + " " + fSize + 'px -apple-system, "PingFang SC", sans-serif';
          ctx.fillStyle = cs.color || "#1e1c19";
          ctx.textBaseline = "top";
          const padL = parseFloat(cs.paddingLeft) || 0;
          const padT = parseFloat(cs.paddingTop) || 0;
          ctx.fillText(directText.slice(0, 52), lx + padL, ly + padT + 2, Math.max(24, r.width - padL));
        }
      }
    } catch (_) {}
  }

  function captureRedPenRegionPNG(bbox, marks) {
    const stageRect = $("preview-stage").getBoundingClientRect();
    const pad = 28;
    const cropX = Math.max(0, Math.floor(bbox.x - pad));
    const cropY = Math.max(0, Math.floor(bbox.y - pad));
    const cropW = Math.min(Math.max(180, stageRect.width - cropX), Math.max(180, Math.ceil(bbox.w + pad * 2)));
    const cropH = Math.min(Math.max(120, stageRect.height - cropY), Math.max(120, Math.ceil(bbox.h + pad * 2)));
    const scale = Math.min(2, Math.max(1, 920 / Math.max(cropW, cropH)));
    const canvas = document.createElement("canvas");
    canvas.width = Math.max(180, Math.round(cropW * scale));
    canvas.height = Math.max(120, Math.round(cropH * scale));
    const ctx = canvas.getContext("2d");
    ctx.scale(scale, scale);
    ctx.fillStyle = BOOT.mode === "dark" ? "#161615" : "#f8f6f2";
    ctx.fillRect(0, 0, cropW, cropH);

    try {
      paintDocToCropCanvas(ctx, frame.contentDocument, frame.contentWindow, 0, 0, cropX, cropY, cropW, cropH, 0);
    } catch (_) {}

    for (const m of marks) {
      ctx.strokeStyle = "#d93832";
      ctx.lineWidth = 3;
      ctx.lineJoin = "round";
      ctx.lineCap = "round";
      if (m.kind === "box") {
        ctx.fillStyle = "rgba(217, 56, 50, 0.10)";
        roundRectPath(ctx, m.x - cropX, m.y - cropY, m.w, m.h, 6);
        ctx.fill();
        ctx.stroke();
      } else if (m.kind === "free" && Array.isArray(m.points) && m.points.length > 1) {
        ctx.beginPath();
        m.points.forEach((pt, i) => {
          if (i === 0) ctx.moveTo(pt[0] - cropX, pt[1] - cropY);
          else ctx.lineTo(pt[0] - cropX, pt[1] - cropY);
        });
        ctx.stroke();
      }
    }
    ctx.fillStyle = "rgba(217, 56, 50, 0.94)";
    roundRectPath(ctx, 8, 8, Math.min(cropW - 16, 220), 22, 6);
    ctx.fill();
    ctx.fillStyle = "#ffffff";
    ctx.font = '600 11px -apple-system, "PingFang SC", sans-serif';
    ctx.textBaseline = "middle";
    const appTitle = (appMeta && appMeta.title) || BOOT.title || "微应用";
    ctx.fillText("红笔圈画 · " + appTitle.slice(0, 12) + " (" + Math.round(bbox.w) + "×" + Math.round(bbox.h) + ")", 14, 19);

    return {
      dataUrl: canvas.toDataURL("image/png"),
      width: Math.round(cropW),
      height: Math.round(cropH),
      frame: { x: Math.round(bbox.x), y: Math.round(bbox.y), w: Math.round(bbox.w), h: Math.round(bbox.h) }
    };
  }

  function setReviewMode(nextMode) {
    if (!canComment() && nextMode !== "play") {
      showToast("当前为只读浏览权限，无法添加批注");
      return;
    }
    reviewState.mode = nextMode;
    document.querySelectorAll("#review-mode-group .seg-btn").forEach((b) => {
      b.classList.toggle("active", b.dataset.rmode === nextMode);
    });
    const hit = $("stage-hit-layer");
    const hint = $("mode-hint-bar");
    const rpTools = $("redpen-tools");
    closePinPopover();

    if (nextMode === "play") {
      hit.classList.remove("active");
      hint.classList.remove("show");
      hideInspectBox();
      return;
    }
    if (activeTab !== "preview") switchTab("preview");
    hit.classList.add("active");
    hint.classList.add("show");
    if (nextMode === "inspect") {
      $("mode-hint-text").textContent = "◎ 点选元素：悬停识别任意组件（含嵌套子应用），点击就地批注 / @Agent";
      rpTools.style.display = "none";
    } else {
      $("mode-hint-text").textContent = "✎ 红笔圈画：拖拽框选问题区域，自动附图发给 @Agent";
      rpTools.style.display = "inline-flex";
    }
  }

  document.querySelectorAll("#review-mode-group .seg-btn").forEach((btn) => {
    btn.addEventListener("click", () => setReviewMode(btn.dataset.rmode));
  });
  document.querySelectorAll(".rp-tool-btn[data-rptool]").forEach((btn) => {
    btn.addEventListener("click", () => {
      reviewState.redPenTool = btn.dataset.rptool;
      document.querySelectorAll(".rp-tool-btn[data-rptool]").forEach((b) => b.classList.toggle("active", b === btn));
    });
  });
  $("btn-exit-mode").addEventListener("click", () => setReviewMode("play"));
  window.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      if ($("pin-popover").classList.contains("open")) {
        closePinPopover();
      } else if (reviewState.mode !== "play") {
        setReviewMode("play");
      }
    }
  });

  function openPinPopover(draft, clientX, clientY) {
    reviewState.pinnedDraft = draft;
    const pop = $("pin-popover");
    $("pin-anchor-chip").textContent = draft.anchor;
    const qEl = $("pin-quote-preview");
    if (draft.quote) {
      qEl.style.display = "block";
      qEl.textContent = draft.quote;
    } else {
      qEl.style.display = "none";
    }
    const tw = $("pin-thumb-wrap");
    if (draft.pngDataUrl) {
      $("pin-thumb-img").src = draft.pngDataUrl;
      tw.classList.add("show");
    } else {
      $("pin-thumb-img").removeAttribute("src");
      tw.classList.remove("show");
    }
    $("pin-comment-input").value = "";
    pop.classList.add("open");
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const left = Math.max(12, Math.min(vw - 348, clientX + 14));
    const top = Math.max(52, Math.min(vh - 330, clientY - 18));
    pop.style.left = left + "px";
    pop.style.top = top + "px";
    setTimeout(() => $("pin-comment-input").focus(), 20);
  }

  function closePinPopover() {
    $("pin-popover").classList.remove("open");
    reviewState.pinnedDraft = null;
    reviewState.redPenMarks = [];
    reviewState.activeDraw = null;
    renderRedPenSVG();
    hideInspectBox();
  }

  $("pin-close-btn").addEventListener("click", closePinPopover);
  $("pin-at-btn").addEventListener("click", () => {
    const ta = $("pin-comment-input");
    if (window.LoComments && LoComments.insertAgentMention) {
      LoComments.insertAgentMention(ta, "Agent");
    } else {
      ta.value = (ta.value ? ta.value + " " : "") + "@Agent ";
      ta.focus();
    }
  });
  document.querySelectorAll("#pin-quick-chips .chip-btn").forEach((chip) => {
    chip.addEventListener("click", () => {
      const ta = $("pin-comment-input");
      ta.value = chip.dataset.prompt || "";
      ta.focus();
    });
  });
  $("pin-comment-input").addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      const menuOpen = document.querySelector(".lo-cmt-mention");
      if (menuOpen) return;
      e.preventDefault();
      submitPinnedComment();
    }
  });

  async function submitPinnedComment() {
    const draft = reviewState.pinnedDraft;
    if (!draft) return;
    const text = $("pin-comment-input").value.trim();
    if (!text) {
      showToast("请输入批注或 @Agent 指令");
      $("pin-comment-input").focus();
      return;
    }
    const btn = $("pin-submit-btn");
    if (btn.disabled) return;
    btn.disabled = true;
    try {
      const res = await api("/comments/create", {
        method: "POST",
        json: {
          author: currentAuthorName(),
          input: {
            anchor: draft.anchor,
            label: draft.label,
            detail: draft.quote || "",
            location: draft.location || {},
            text,
            annotation: draft.annotation || undefined
          }
        }
      });
      closePinPopover();
      setReviewMode("play");
      if (res && res.thread) {
        reviewState.selectedThreadId = res.thread.id;
        upsertThread(res.thread);
        setRailOpen(true);
        if (reviewState.rail) reviewState.rail.reveal(res.thread.id);
      }
      const mentions = /@(agent\s*lite|agent|ai|助手)/i.test(text);
      if (mentions) {
        showToast("已提交锚定批注并唤醒 Agent");
      } else {
        showToast("已添加锚定批注");
      }
    } catch (err) {
      showToast("发布失败: " + err.message);
    } finally {
      btn.disabled = false;
    }
  }
  $("pin-submit-btn").addEventListener("click", submitPinnedComment);

  // Stage Hit Layer Pointer Events
  const hitLayer = $("stage-hit-layer");
  hitLayer.addEventListener("pointermove", (e) => {
    if (reviewState.mode === "inspect") {
      if ($("pin-popover").classList.contains("open")) return;
      const info = inspectStageAt(e.clientX, e.clientY);
      showInspectBox(info, false);
      return;
    }
    if (reviewState.mode === "redpen" && reviewState.activeDraw) {
      const sRect = $("preview-stage").getBoundingClientRect();
      const lx = Math.max(0, Math.min(sRect.width, e.clientX - sRect.left));
      const ly = Math.max(0, Math.min(sRect.height, e.clientY - sRect.top));
      const ad = reviewState.activeDraw;
      if (ad.tool === "box") {
        ad.currentMark = {
          kind: "box",
          x: Math.round(Math.min(ad.startX, lx)),
          y: Math.round(Math.min(ad.startY, ly)),
          w: Math.round(Math.abs(lx - ad.startX)),
          h: Math.round(Math.abs(ly - ad.startY))
        };
      } else {
        ad.points.push([lx, ly]);
        ad.currentMark = { kind: "free", points: ad.points };
      }
      renderRedPenSVG();
    }
  });

  hitLayer.addEventListener("pointerleave", () => {
    if (reviewState.mode === "inspect" && !$("pin-popover").classList.contains("open")) {
      hideInspectBox();
    }
  });

  hitLayer.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    if (!canComment()) {
      showToast("当前为只读浏览权限");
      return;
    }
    if (reviewState.mode === "inspect") {
      e.preventDefault();
      e.stopPropagation();
      const info = inspectStageAt(e.clientX, e.clientY);
      if (!info) return;
      showInspectBox(info, true);
      const entryFile = (appMeta && appMeta.entry) || "App.tsx";
      const scopeName = info.embedArtifactId
        ? ("子应用:" + (info.embedTitle || info.embedArtifactId.slice(0, 8)))
        : entryFile;
      openPinPopover({
        anchor: scopeName + " · " + info.selector,
        label: (info.embedArtifactId ? "子应用 · " : "") + info.shortTag,
        quote: info.text || info.badge,
        location: {
          selector: info.selector,
          embedArtifactId: info.embedArtifactId || "",
          embedTitle: info.embedTitle || "",
          rect: info.rect,
          htmlSnippet: info.htmlSnippet || ""
        }
      }, e.clientX, e.clientY);
      return;
    }
    if (reviewState.mode === "redpen") {
      e.preventDefault();
      e.stopPropagation();
      try { hitLayer.setPointerCapture(e.pointerId); } catch (_) {}
      const sRect = $("preview-stage").getBoundingClientRect();
      const lx = Math.max(0, Math.min(sRect.width, e.clientX - sRect.left));
      const ly = Math.max(0, Math.min(sRect.height, e.clientY - sRect.top));
      reviewState.activeDraw = {
        pointerId: e.pointerId,
        tool: reviewState.redPenTool,
        startX: lx,
        startY: ly,
        points: [[lx, ly]],
        currentMark: null
      };
    }
  });

  hitLayer.addEventListener("pointerup", (e) => {
    if (reviewState.mode !== "redpen" || !reviewState.activeDraw) return;
    const ad = reviewState.activeDraw;
    reviewState.activeDraw = null;
    try { hitLayer.releasePointerCapture(e.pointerId); } catch (_) {}
    if (!ad.currentMark) return;

    let bbox = { x: 0, y: 0, w: 0, h: 0 };
    if (ad.currentMark.kind === "box") {
      bbox = { x: ad.currentMark.x, y: ad.currentMark.y, w: ad.currentMark.w, h: ad.currentMark.h };
    } else {
      let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
      for (const pt of ad.currentMark.points) {
        minX = Math.min(minX, pt[0]); minY = Math.min(minY, pt[1]);
        maxX = Math.max(maxX, pt[0]); maxY = Math.max(maxY, pt[1]);
      }
      bbox = { x: Math.round(minX), y: Math.round(minY), w: Math.round(maxX - minX), h: Math.round(maxY - minY) };
    }
    if (bbox.w < 10 && bbox.h < 10) {
      renderRedPenSVG();
      return;
    }
    reviewState.redPenMarks.push(ad.currentMark);
    renderRedPenSVG();

    const sRect = $("preview-stage").getBoundingClientRect();
    const cx = sRect.left + bbox.x + bbox.w * 0.5;
    const cy = sRect.top + bbox.y + bbox.h * 0.5;
    const centerInfo = inspectStageAt(cx, cy);
    const captured = captureRedPenRegionPNG(bbox, reviewState.redPenMarks);
    const entryFile = (appMeta && appMeta.entry) || "App.tsx";
    const sel = (centerInfo && centerInfo.selector) || ("region(" + bbox.x + "," + bbox.y + "," + bbox.w + "x" + bbox.h + ")");
    openPinPopover({
      anchor: entryFile + " · " + sel,
      label: "红笔圈画 (" + bbox.w + "×" + bbox.h + ")",
      quote: centerInfo && centerInfo.text ? ("圈选区域含：「" + centerInfo.text + "」") : ("圈选区域 " + bbox.w + "×" + bbox.h),
      pngDataUrl: captured.dataUrl,
      annotation: {
        version: 1,
        frame: captured.frame,
        picture: { png: captured.dataUrl, width: captured.width, height: captured.height }
      },
      location: {
        selector: sel,
        embedArtifactId: (centerInfo && centerInfo.embedArtifactId) || "",
        embedTitle: (centerInfo && centerInfo.embedTitle) || "",
        rect: bbox,
        htmlSnippet: (centerInfo && centerInfo.htmlSnippet) || ""
      }
    }, e.clientX, e.clientY);
  });

  // ---------- Stage Comment Pins & Unified LoComments Right Rail ----------

  function resolveLiveThreadRect(t) {
    const loc = (t && t.location && typeof t.location === "object") ? t.location : {};
    const sel = String(loc.selector || "");
    if (sel && !sel.startsWith("region(") && !sel.startsWith("point(") && sel !== "body") {
      const target = findTargetDocumentAndOffset(loc.embedArtifactId || "");
      if (target && target.doc) {
        try {
          const el = target.doc.querySelector(sel);
          if (el) {
            const r = el.getBoundingClientRect();
            if (r.width > 0 && r.height > 0) {
              return {
                x: Math.round(target.offsetX + r.left),
                y: Math.round(target.offsetY + r.top),
                w: Math.round(r.width),
                h: Math.round(r.height)
              };
            }
          }
        } catch (_) {}
      }
    }
    if (loc.rect && Number.isFinite(Number(loc.rect.x))) {
      return {
        x: Number(loc.rect.x) || 0,
        y: Number(loc.rect.y) || 0,
        w: Number(loc.rect.w) || 40,
        h: Number(loc.rect.h) || 28
      };
    }
    return null;
  }

  function renderStageCommentPins() {
    const layer = $("stage-pins-layer");
    const sRect = $("preview-stage").getBoundingClientRect();
    const openPinned = reviewState.threads.filter((t) =>
      t && t.status !== "resolved" && t.anchor && t.anchor !== "app:global"
    );
    if (!openPinned.length || sRect.width < 40) {
      layer.innerHTML = "";
      return;
    }
    layer.innerHTML = openPinned.map((t, idx) => {
      const r = resolveLiveThreadRect(t);
      let px = 28 + (idx * 32) % Math.max(80, Math.round(sRect.width - 56));
      let py = 28;
      if (r) {
        px = Math.max(16, Math.min(sRect.width - 16, r.x + Math.min(24, r.w * 0.5)));
        py = Math.max(16, Math.min(sRect.height - 16, r.y + 8));
      }
      const hasRedPen = Boolean(t.messages && t.messages.some((m) => m.annotation && m.annotation.picture));
      const activeCls = t.id === reviewState.selectedThreadId ? " active" : "";
      const rpCls = hasRedPen ? " is-redpen" : "";
      return '<button type="button" class="comment-pin' + rpCls + activeCls + '" data-pin-thread="' + esc(t.id) + '" title="#' + esc(t.n) + " " + esc(t.label || "") + '" style="left:' + Math.round(px) + 'px;top:' + Math.round(py) + 'px;">#' + esc(t.n) + "</button>";
    }).join("");

    layer.querySelectorAll("[data-pin-thread]").forEach((btn) => {
      btn.addEventListener("click", (e) => {
        e.stopPropagation();
        const tid = btn.dataset.pinThread;
        setRailOpen(true);
        locateAndHighlightThread(tid);
        if (reviewState.rail) reviewState.rail.reveal(tid);
      });
    });
  }

  let pinRaf = 0;
  function schedulePinSync() {
    if (pinRaf) return;
    pinRaf = requestAnimationFrame(() => {
      pinRaf = 0;
      if (activeTab === "preview") renderStageCommentPins();
    });
  }
  window.addEventListener("resize", schedulePinSync, { passive: true });
  frame.addEventListener("load", () => {
    schedulePinSync();
    try {
      if (frame.contentDocument) {
        frame.contentDocument.addEventListener("scroll", schedulePinSync, { capture: true, passive: true });
      }
    } catch (_) {}
  });

  function locateAndHighlightThread(threadOrId) {
    const tid = typeof threadOrId === "string" ? threadOrId : (threadOrId && threadOrId.id);
    const t = reviewState.threads.find((x) => x.id === tid);
    if (!t) return;
    reviewState.selectedThreadId = t.id;
    if (activeTab !== "preview") switchTab("preview");
    renderStageCommentPins();

    const loc = (t.location && typeof t.location === "object") ? t.location : {};
    const sel = String(loc.selector || "");
    if (sel && !sel.startsWith("region(") && !sel.startsWith("point(") && sel !== "body") {
      const target = findTargetDocumentAndOffset(loc.embedArtifactId || "");
      if (target && target.doc) {
        try {
          const el = target.doc.querySelector(sel);
          if (el) {
            el.scrollIntoView({ behavior: "smooth", block: "center" });
            setTimeout(() => {
              const liveRect = resolveLiveThreadRect(t);
              if (liveRect) {
                showInspectBox({ badge: "#" + t.n + " " + (t.label || sel), rect: liveRect }, true);
                schedulePinSync();
                setTimeout(hideInspectBox, 1800);
              }
            }, 140);
            return;
          }
        } catch (_) {}
      }
    }
    const fallbackRect = resolveLiveThreadRect(t);
    if (fallbackRect) {
      showInspectBox({ badge: "#" + t.n + " " + (t.label || ""), rect: fallbackRect }, true);
      setTimeout(hideInspectBox, 1800);
    }
  }

  function setRailOpen(open) {
    const railEl = $("right-rail");
    const btn = $("btn-toggle-comments");
    railEl.classList.toggle("collapsed", !open);
    btn.classList.toggle("active", open);
    btn.setAttribute("aria-pressed", String(open));
    schedulePinSync();
  }

  $("btn-toggle-comments").addEventListener("click", () => {
    const isClosed = $("right-rail").classList.contains("collapsed");
    setRailOpen(isClosed);
  });

  function applyThreadsToRail(threads) {
    reviewState.threads = Array.isArray(threads) ? threads : [];
    if (reviewState.rail && window.LoComments) {
      const normalized = LoComments.fromStudio(reviewState.threads, { apiBase: BOOT.apiBase + "/" });
      normalized.forEach((nt) => {
        const img = nt.anchor && nt.anchor.image;
        if (img) {
          const tokSuffix = "&token=" + encodeURIComponent(BOOT.token);
          if (img.full && !img.full.includes("&token=")) img.full += tokSuffix;
          if (img.thumb && !img.thumb.includes("&token=")) img.thumb += tokSuffix;
        }
      });
      reviewState.rail.setThreads(normalized);
    }
    renderStageCommentPins();
  }

  function upsertThread(thread) {
    const next = reviewState.threads.filter((t) => t.id !== thread.id).concat([thread]);
    applyThreadsToRail(next);
  }

  async function loadComments() {
    const res = await api("/comments");
    const threads = Array.isArray(res.threads) ? res.threads : [];
    applyThreadsToRail(threads);
    const openCount = threads.filter((t) => t && t.status !== "resolved").length;
    if (openCount > 0 && !reviewState.railAutoOpened && BOOT.isGuest) {
      reviewState.railAutoOpened = true;
      setRailOpen(true);
    }
  }

  async function createGeneralRailComment(text) {
    const anc = reviewState.activeAnchor || { anchor: "app:global", label: "微应用全局", location: {} };
    const res = await api("/comments/create", {
      method: "POST",
      json: {
        author: currentAuthorName(),
        input: {
          anchor: anc.anchor,
          label: anc.label,
          detail: anc.detail || "",
          location: anc.location || {},
          text
        }
      }
    });
    reviewState.activeAnchor = null;
    if (res && res.thread) {
      upsertThread(res.thread);
      return { id: res.thread.id };
    }
    await loadComments();
    return null;
  }

  function attachRailResizer(railEl) {
    if (!railEl || railEl.dataset.loResizerInit === "1") return;
    railEl.dataset.loResizerInit = "1";
    const KEY = "agentlite_comments_width";
    const DEF = 320;
    function applyW(w, save) {
      const maxW = Math.max(280, Math.min(640, Math.round(window.innerWidth * 0.45)));
      const v = Math.min(maxW, Math.max(280, Math.round(w)));
      document.documentElement.style.setProperty("--lo-rail-w", v + "px");
      if (save) { try { localStorage.setItem(KEY, String(v)); } catch (_) {} }
    }
    try {
      const saved = parseInt(localStorage.getItem(KEY) || "", 10);
      if (Number.isFinite(saved) && saved >= 280) applyW(saved, false);
    } catch (_) {}
    const handle = document.createElement("div");
    handle.className = "lo-rail-resizer";
    handle.title = "拖拽调整批注栏宽度（双击恢复默认）";
    railEl.insertBefore(handle, railEl.firstChild);
    let startX = 0, startW = DEF, active = false;
    handle.addEventListener("pointerdown", (e) => {
      if (e.button !== 0) return;
      active = true;
      startX = e.clientX;
      startW = railEl.getBoundingClientRect().width || DEF;
      handle.classList.add("dragging");
      document.body.classList.add("lo-rail-resizing");
      try { handle.setPointerCapture(e.pointerId); } catch (_) {}
      e.preventDefault();
    });
    handle.addEventListener("pointermove", (e) => {
      if (!active) return;
      applyW(startW + (startX - e.clientX), false);
    });
    function finish(e) {
      if (!active) return;
      active = false;
      handle.classList.remove("dragging");
      document.body.classList.remove("lo-rail-resizing");
      applyW(railEl.getBoundingClientRect().width || DEF, true);
      if (e && e.pointerId != null) { try { handle.releasePointerCapture(e.pointerId); } catch (_) {} }
      schedulePinSync();
    }
    handle.addEventListener("pointerup", finish);
    handle.addEventListener("pointercancel", finish);
    handle.addEventListener("dblclick", () => { applyW(DEF, true); schedulePinSync(); });
  }

  function mountStudioCommentRail() {
    if (!window.LoComments) return;
    attachRailResizer($("right-rail"));
    reviewState.rail = LoComments.mount($("lo-rail-mount"), {
      title: "批注",
      showTitle: true,
      docKey: location.pathname,
      agentName: "Agent",
      viewer: () => ({ name: currentAuthorName(), isHost: !BOOT.isGuest }),
      canComment,
      anchor: () => reviewState.activeAnchor
        ? { label: reviewState.activeAnchor.label, clearable: true }
        : { label: "微应用全局", clearable: false },
      onClearAnchor: () => { reviewState.activeAnchor = null; if (reviewState.rail) reviewState.rail.refresh(); },
      onClose: () => setRailOpen(false),
      onCount: (n) => {
        const badge = $("open-comments-count");
        badge.textContent = String(n);
        badge.hidden = n === 0;
      },
      emptyHint: "用顶栏「◎ 点选」点击微应用或嵌套子应用中的任意组件，或用「✎ 圈画」框选区域，即可就地评论；@Agent 可让助手改稿或解释。",
      capabilities: { reply: true, reopen: true, remove: true, approve: false },
      actions: {
        create: (text) => createGeneralRailComment(text),
        reply: (threadId, text, replyTo) =>
          api("/comments/reply", { method: "POST", json: { threadId, text, author: currentAuthorName(), replyTo } }).then(loadComments),
        setResolved: (threadId, resolved) =>
          api("/comments/resolve", { method: "POST", json: { threadId, resolved, author: currentAuthorName() } }).then(loadComments),
        remove: (threadId, opt) =>
          api("/comments/remove", { method: "POST", json: { threadId }, keepalive: Boolean(opt && opt.keepalive) })
            .then(() => { if (!(opt && opt.keepalive)) return loadComments(); }),
        jump: (t) => locateAndHighlightThread(t.raw)
      }
    });
    window.addEventListener("lo:viewer-renamed", () => {
      if (reviewState.rail) reviewState.rail.refresh();
    });
  }

  // Live SSE Comment Stream (paused when hidden to conserve connections)
  let commentES = null;
  function closeCommentStream() {
    if (commentES) {
      try { commentES.close(); } catch (_) {}
      commentES = null;
    }
  }
  function openCommentStream() {
    if (commentES || document.hidden) return;
    try {
      const es = new EventSource(BOOT.apiBase + "/comments/stream?token=" + encodeURIComponent(BOOT.token));
      es.addEventListener("comments", (ev) => {
        try {
          const payload = JSON.parse(ev.data || "{}");
          if (Array.isArray(payload.threads)) applyThreadsToRail(payload.threads);
        } catch (_) {}
      });
      es.addEventListener("reload", (ev) => {
        try {
          const data = JSON.parse((ev && ev.data) || "{}");
          const changedId = data && (data.artifact_id || data.artifactId);
          const selfId = (appMeta && appMeta.artifact_id) || BOOT.artifactId || "";
          if (changedId && selfId && changedId !== selfId) return;
        } catch (_) {}
        refreshMeta().catch(() => {});
        try { frame.contentWindow.location.reload(); } catch (_) {}
      });
      commentES = es;
    } catch (_) {}
  }
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) closeCommentStream();
    else { openCommentStream(); loadComments().catch(() => {}); }
  });

  // ---------- Code & Revision Diff ----------
  async function loadCodeAndVersions() {
    await refreshMeta();
    const files = (appMeta && appMeta.files) || {};
    const names = Object.keys(files).sort();
    if (!activeFile || !files[activeFile]) activeFile = appMeta.entry || names[0] || "";
    const listEl = $("file-list");
    listEl.innerHTML = "";
    names.forEach((n) => {
      const div = document.createElement("div");
      div.className = "side-item" + (n === activeFile ? " active" : "");
      div.textContent = n;
      div.onclick = () => {
        activeFile = n;
        $("code-heading").textContent = n;
        $("code-view").textContent = files[n] || "";
        loadCodeAndVersions();
      };
      listEl.appendChild(div);
    });
    $("code-heading").textContent = activeFile || "源码";
    $("code-view").textContent = files[activeFile] || "";

    const vData = await api("/versions");
    const revs = vData.revisions || [];
    const selFrom = $("diff-from");
    const selTo = $("diff-to");
    selFrom.innerHTML = "";
    selTo.innerHTML = "";
    revs.forEach((r, idx) => {
      const label = "v" + r.number + " (" + r.id.slice(0, 8) + ")";
      selFrom.add(new Option(label, r.id, idx === Math.min(1, revs.length - 1), idx === Math.min(1, revs.length - 1)));
      selTo.add(new Option(label, r.id, idx === 0, idx === 0));
    });
  }

  $("btn-run-diff").addEventListener("click", async () => {
    const from = $("diff-from").value;
    const to = $("diff-to").value;
    const res = await api("/diff?from=" + encodeURIComponent(from) + "&to=" + encodeURIComponent(to));
    $("code-heading").textContent = "版本 Diff";
    const box = $("code-view");
    box.innerHTML = "";
    (res.diff || "(无差异)").split("\n").forEach((line) => {
      const span = document.createElement("span");
      if (line.startsWith("+") && !line.startsWith("+++")) span.className = "diff-add";
      else if (line.startsWith("-") && !line.startsWith("---")) span.className = "diff-del";
      span.textContent = line + "\n";
      box.appendChild(span);
    });
  });

  $("btn-restore-rev").addEventListener("click", async () => {
    const targetRev = $("diff-from").value;
    if (!targetRev) return;
    await api("/restore", { method: "POST", json: { revision_id: targetRev } });
    showToast("已恢复源码版本，SQLite 数据完整保留");
    await loadCodeAndVersions();
    frame.contentWindow.location.reload();
  });

  // ---------- Graphical SQLite DB Browser ----------
  async function loadDBBrowser() {
    const info = await api("/db/inspect");
    const cols = info.collections || [];
    const kv = info.kv || {};
    const listEl = $("col-list");
    listEl.innerHTML = "";
    if (!activeCol) activeCol = (cols[0] && cols[0].name) || "__kv__";

    cols.forEach((c) => {
      const div = document.createElement("div");
      div.className = "side-item" + (activeCol === c.name ? " active" : "");
      div.innerHTML = "<span>" + esc(c.name) + "</span><span class='badge'>" + c.count + "</span>";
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
      $("db-heading").textContent = "集合: " + activeCol;
      const res = await api("/db/query", { method: "POST", json: { collection: activeCol, limit: 200 } });
      cachedRows = res.records || [];
      renderCollectionRows();
    }
  }

  function renderKVTable(kv) {
    $("db-heading").textContent = "键值存储 (KV Store)";
    const wrap = $("db-table-wrap");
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
    const q = ($("db-filter").value || "").toLowerCase();
    const rows = cachedRows.filter((r) => !q || JSON.stringify(r).toLowerCase().includes(q));
    const wrap = $("db-table-wrap");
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
    if (canWriteDB) h += "<th>操作</th>";
    h += "</tr></thead><tbody>";
    rows.forEach((r) => {
      h += "<tr>";
      cols.forEach((c) => {
        const v = r[c];
        h += "<td>" + esc(typeof v === "object" && v !== null ? JSON.stringify(v) : String(v ?? "")) + "</td>";
      });
      if (canWriteDB) {
        h += "<td><button class='btn' data-del-id='" + esc(r.id) + "'>删除</button></td>";
      }
      h += "</tr>";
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

  $("db-filter").addEventListener("input", renderCollectionRows);
  $("btn-db-refresh").addEventListener("click", loadDBBrowser);
  $("btn-db-add").addEventListener("click", () => { $("db-add-box").style.display = "block"; });
  $("btn-db-cancel-new").addEventListener("click", () => { $("db-add-box").style.display = "none"; });
  $("btn-db-save-new").addEventListener("click", async () => {
    try {
      const targetCol = activeCol === "__kv__" ? "items" : activeCol;
      const obj = JSON.parse($("db-new-json").value);
      await api("/db/write", { method: "POST", json: { ops: [{ op: "create", collection: targetCol, data: obj }] } });
      activeCol = targetCol;
      $("db-add-box").style.display = "none";
      loadDBBrowser();
      showToast("已写入 " + targetCol);
    } catch (e) {
      showToast("JSON 格式错误: " + e.message);
    }
  });
  $("btn-db-export").addEventListener("click", () => {
    const blob = new Blob([JSON.stringify(cachedRows, null, 2)], { type: "application/json" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = (activeCol || "data") + ".json";
    a.click();
  });

  // ---------- LAN Share & Promote ----------
  $("btn-share").addEventListener("click", async () => {
    const role = $("share-role-sel").value || "editor";
    const res = await api("/share", { method: "POST", json: { enabled: true, role } });
    const url = res.lan_url || res.local_url || location.href;
    navigator.clipboard?.writeText(url).catch(() => {});
    $("stat-share").textContent = "LAN (" + role + "): " + url;
    showToast("已开启局域网分享并复制链接: " + url);
  });
  $("share-role-sel").addEventListener("change", async () => {
    if (!appMeta || !appMeta.lan_url) return;
    const role = $("share-role-sel").value || "editor";
    const res = await api("/share", { method: "POST", json: { enabled: true, role } });
    const url = res.lan_url || res.local_url || appMeta.lan_url;
    $("stat-share").textContent = "LAN (" + role + "): " + url;
    showToast("已切换分享权限为: " + role);
  });

  $("btn-promote").addEventListener("click", async () => {
    try {
      const res = await api("/promote", { method: "POST", json: {} });
      showToast("已导出并安装为桌面模块: " + (res.module_id || ""));
    } catch (e) {
      showToast("固化失败: " + e.message);
    }
  });

  window.__AGENTLITE_SET_SKIN__ = function(skinOrMode) {
    const s = String(skinOrMode || "").toLowerCase();
    const isDark = s === "dark" || s === "softdark" || s === "night";
    const mode = isDark ? "dark" : "light";
    const root = document.documentElement;
    root.classList.remove("light", "dark");
    root.classList.add(mode);
    root.setAttribute("data-mode", mode);
    root.setAttribute("data-theme", mode);
    try {
      if (frame && frame.contentWindow) {
        const finRoot = frame.contentDocument && frame.contentDocument.documentElement;
        if (finRoot) {
          finRoot.classList.remove("light", "dark");
          finRoot.classList.add(mode);
          finRoot.setAttribute("data-mode", mode);
          finRoot.setAttribute("data-theme", mode);
          finRoot.style.colorScheme = mode;
        }
        frame.contentWindow.postMessage({ type: "builder:theme", theme: { mode, skin: s || mode } }, "*");
      }
    } catch (_) {}
  };

  initIdentityPill();
  mountStudioCommentRail();
  refreshMeta().catch(() => {});
  loadComments().catch(() => {});
  openCommentStream();
})();
</script>
</body>
</html>`
