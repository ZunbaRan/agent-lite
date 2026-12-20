package lanhub

// CollabOverlayJS returns the self-contained browser/WebView JavaScript SDK
// providing:
//  1. Figma-grade 60–120 FPS spring-smoothed multi-color multiplayer cursors
//     with pill nametags (`小人名`) and click ripples.
//  2. First-class AI Agent collaborative presence (`✦ Agent Lite` / `✦ <User> 的 Agent`)
//     with calm M3E SeedIris comet trajectory trails, target spotlight pulses, and live
//     action badges ("添加了评论", "更新了画板", "修改了公式", etc.).
//  3. CS 1.6-grade Cubic Hermite + dead-reckoning JS EntityInterpolator for
//     HTML5 Canvas / WebGL multiplayer game modules.
func CollabOverlayJS() string {
	return collabOverlayBundleJS
}

const collabOverlayBundleJS = `(function () {
  'use strict';
  if (window.AgentLiteCollab && window.AgentLiteCollab.__v === 2) return;

  // ---------- 1. CS 1.6-Grade Cubic Hermite JS EntityInterpolator ----------
  function createInterpolator(opts) {
    const cfg = Object.assign({
      tickHz: 30,
      minInterpMs: 55,
      maxInterpMs: 130,
      maxExtrapMs: 120,
      snapThreshold: 320,
      staleMs: 8000,
    }, opts || {});

    let clockInit = false, offsetMs = 0, rttMs = 0, jitterMs = 2;
    const tracks = new Map();

    function observePing(t0, serverTs, tRecv) {
      const rtt = Math.max(0, tRecv - t0);
      const est = serverTs - (t0 + rtt * 0.5);
      if (!clockInit) {
        clockInit = true; offsetMs = est; rttMs = rtt; jitterMs = 2;
        return;
      }
      jitterMs = jitterMs * 0.8 + Math.abs(rtt - rttMs) * 0.2;
      rttMs = rttMs * 0.8 + rtt * 0.2;
      const a = rtt <= rttMs ? 0.45 : 0.22;
      offsetMs = offsetMs * (1 - a) + est * a;
    }

    function targetRenderMs(nowMs) {
      const tickMs = 1000 / cfg.tickHz;
      const interp = Math.min(cfg.maxInterpMs, Math.max(cfg.minInterpMs, 2 * tickMs + 1.5 * jitterMs));
      return (nowMs + offsetMs) - interp;
    }

    function evalRaw(tr, renderMs) {
      const fs = tr.frames;
      const n = fs.length;
      if (!n) return null;
      if (n === 1 || renderMs <= fs[0].t) return Object.assign({}, fs[0]);
      const last = fs[n - 1];
      if (renderMs < last.t) {
        let idx = n - 2;
        for (let i = n - 2; i >= 0; i--) {
          if (fs[i].t <= renderMs) { idx = i; break; }
        }
        const a = fs[idx], b = fs[idx + 1];
        const span = b.t - a.t;
        if (span <= 0.5) return Object.assign({}, b);
        const u = Math.max(0, Math.min(1, (renderMs - a.t) / span));
        const u2 = u * u, u3 = u2 * u;
        const h00 = 2 * u3 - 3 * u2 + 1;
        const h10 = u3 - 2 * u2 + u;
        const h01 = -2 * u3 + 3 * u2;
        const h11 = u3 - u2;
        const tScale = Math.min(0.20, span / 1000);
        const out = Object.assign({}, b);
        out.x = h00 * a.x + h10 * ((a.vx || 0) * tScale) + h01 * b.x + h11 * ((b.vx || 0) * tScale);
        out.y = h00 * a.y + h10 * ((a.vy || 0) * tScale) + h01 * b.y + h11 * ((b.vy || 0) * tScale);
        return out;
      }
      const overSec = Math.min(cfg.maxExtrapMs, renderMs - last.t) / 1000;
      const damp = Math.exp(-overSec * 3.5);
      const eff = overSec * (0.5 + 0.5 * damp);
      const out = Object.assign({}, last);
      out.x = last.x + (last.vx || 0) * eff;
      out.y = last.y + (last.vy || 0) * eff;
      return out;
    }

    function ingest(entities, selfId, nowMs) {
      const now = nowMs || Date.now();
      for (const raw of (entities || [])) {
        if (!raw || !raw.id || raw.id === selfId) continue;
        const s = Object.assign({}, raw);
        let tr = tracks.get(s.id);
        if (!tr) {
          tr = { frames: [], lastSeq: 0, lastRecv: now, corrX: 0, corrY: 0, hasRendered: false, lastSample: 0 };
          tracks.set(s.id, tr);
        }
        if (s.seq && tr.lastSeq && s.seq <= tr.lastSeq) continue;
        if (!s.t) s.t = now + offsetMs;
        const n = tr.frames.length;
        if (n > 0) {
          const prev = tr.frames[n - 1];
          if (s.t <= prev.t) s.t = prev.t + 1;
          const dist = Math.hypot(s.x - prev.x, s.y - prev.y);
          if (s.tp || (s.scene && prev.scene && s.scene !== prev.scene) || dist > cfg.snapThreshold) {
            tr.frames.length = 0; tr.corrX = 0; tr.corrY = 0; tr.hasRendered = false;
          } else if (!s.vx && !s.vy && s.mv) {
            const dt = (s.t - prev.t) / 1000;
            if (dt >= 0.005 && dt <= 0.5) { s.vx = (s.x - prev.x) / dt; s.vy = (s.y - prev.y) / dt; }
          }
        }
        const rMs = targetRenderMs(now);
        const before = tr.hasRendered ? evalRaw(tr, rMs) : null;
        tr.frames.push(s);
        if (tr.frames.length > 24) tr.frames.shift();
        if (before) {
          const after = evalRaw(tr, rMs);
          if (after && Math.hypot(after.x - before.x, after.y - before.y) < cfg.snapThreshold) {
            tr.corrX += before.x - after.x;
            tr.corrY += before.y - after.y;
          }
        }
        if (s.seq) tr.lastSeq = s.seq;
        tr.lastRecv = now;
      }
    }

    function sample(nowMs) {
      const now = nowMs || Date.now();
      const rMs = targetRenderMs(now);
      const out = [];
      for (const [id, tr] of tracks.entries()) {
        if (now - tr.lastRecv > cfg.staleMs || !tr.frames.length) {
          tracks.delete(id);
          continue;
        }
        const st = evalRaw(tr, rMs);
        if (!st) continue;
        if (tr.hasRendered && tr.lastSample > 0) {
          const dt = Math.max(0, Math.min(0.1, (now - tr.lastSample) / 1000));
          const decay = Math.exp(-dt * 22);
          tr.corrX *= decay; tr.corrY *= decay;
        }
        st.x += tr.corrX;
        st.y += tr.corrY;
        tr.hasRendered = true;
        tr.lastSample = now;
        out.push(st);
      }
      return out;
    }

    return { observePing, ingest, sample, stats: () => ({ rttMs: Math.round(rttMs), jitterMs: Math.round(jitterMs) }) };
  }

  // ---------- 2. Semantic DOM Anchor Detection & Resolution ----------
  function capturePointerSemantic(clientX, clientY) {
    const vw = Math.max(1, window.innerWidth);
    const vh = Math.max(1, window.innerHeight);
    const out = {
      nx: Math.max(0, Math.min(1, clientX / vw)),
      ny: Math.max(0, Math.min(1, clientY / vh)),
      target_key: '',
      rx: 0,
      ry: 0,
      has_rel: false,
    };
    let el = null;
    try { el = document.elementFromPoint(clientX, clientY); } catch (_) {}
    while (el && el !== document.body && el !== document.documentElement) {
      let key = '';
      if (el.dataset) {
        if (el.dataset.collabAnchor) key = 'anchor:' + el.dataset.collabAnchor;
        else if (el.dataset.boardPath) key = 'board:' + el.dataset.boardPath;
        else if (el.dataset.boardId) key = 'board:' + el.dataset.boardId;
        else if (el.dataset.elementId) key = 'node:' + el.dataset.elementId;
        else if (el.dataset.slideId) key = 'slide:' + el.dataset.slideId;
        else if (el.dataset.idx !== undefined && el.classList.contains('check-card')) key = 'check:' + el.dataset.idx;
      }
      if (!key) {
        if (el.classList && el.classList.contains('open-artifacts-slide') && el.id) key = 'slide:' + el.id;
        else if (el.classList && el.classList.contains('viewport-box')) {
          const all = Array.from(document.querySelectorAll('.viewport-box'));
          const idx = all.indexOf(el);
          if (idx >= 0) key = 'verify-pane:' + idx;
        } else if (el.tagName === 'IFRAME' && el.getAttribute('src')) {
          key = 'iframe:' + el.getAttribute('src').split('?')[0];
        }
      }
      if (key) {
        const rect = el.getBoundingClientRect();
        if (rect.width > 12 && rect.height > 12) {
          out.target_key = key;
          out.rx = Math.max(0, Math.min(1, (clientX - rect.left) / rect.width));
          out.ry = Math.max(0, Math.min(1, (clientY - rect.top) / rect.height));
          out.has_rel = true;
          break;
        }
      }
      el = el.parentElement;
    }
    return out;
  }

  function findSemanticElement(targetKey) {
    if (!targetKey || typeof targetKey !== 'string') return null;
    const colon = targetKey.indexOf(':');
    if (colon < 0) return null;
    const kind = targetKey.slice(0, colon);
    const val = targetKey.slice(colon + 1);
    if (!val) return null;
    try {
      switch (kind) {
        case 'anchor':
          return document.querySelector('[data-collab-anchor="' + CSS.escape(val) + '"]');
        case 'board': {
          const direct = document.querySelector('[data-board-path="' + CSS.escape(val) + '"], [data-board-id="' + CSS.escape(val) + '"]');
          if (direct) return direct;
          const base = val.replace(/^project\//, '');
          const iframes = Array.from(document.querySelectorAll('iframe'));
          const matchFrame = iframes.find((f) => (f.getAttribute('src') || '').includes(base) || (f.title || '').includes(base));
          if (matchFrame) return matchFrame;
          // Also match board header text in design canvas
          const stem = base.replace(/\.dc\.html$/i, '');
          const labels = Array.from(document.querySelectorAll('[data-canvas-surface] div, main div'));
          return labels.find((d) => d.childElementCount === 0 && (d.textContent || '').includes(stem)) || null;
        }
        case 'node':
          return document.querySelector('[data-element-id="' + CSS.escape(val) + '"], [data-id="' + CSS.escape(val) + '"]');
        case 'slide':
          return document.getElementById(val) || document.querySelector('[data-slide-id="' + CSS.escape(val) + '"], .open-artifacts-slide');
        case 'check':
          return document.querySelector('.check-card[data-idx="' + CSS.escape(val) + '"]');
        case 'verify-pane': {
          const boxes = document.querySelectorAll('.viewport-box');
          return boxes[Number(val)] || null;
        }
        case 'iframe':
          return Array.from(document.querySelectorAll('iframe')).find((f) => (f.getAttribute('src') || '').startsWith(val)) || null;
        case 'comment': {
          const pins = Array.from(document.querySelectorAll('button, [role="button"]'));
          return pins.find((b) => (b.textContent || '').trim() === '#' + val || (b.getAttribute('aria-label') || '').includes('#' + val)) || null;
        }
      }
    } catch (_) {}
    return null;
  }

  function resolveScreenPoint(c) {
    const vw = Math.max(1, window.innerWidth);
    const vh = Math.max(1, window.innerHeight);
    if (c.target_key) {
      const el = findSemanticElement(c.target_key);
      if (el) {
        const rect = el.getBoundingClientRect();
        if (rect.width > 4 && rect.height > 4) {
          const rx = c.has_rel ? c.rx : 0.5;
          const ry = c.has_rel ? c.ry : 0.38;
          return {
            x: Math.max(8, Math.min(vw - 24, rect.left + rect.width * rx)),
            y: Math.max(8, Math.min(vh - 24, rect.top + rect.height * ry)),
            rect,
          };
        }
      }
    }
    const nx = typeof c.nx === 'number' && (c.nx > 0 || c.ny > 0) ? c.nx : 0.52;
    const ny = typeof c.ny === 'number' && (c.nx > 0 || c.ny > 0) ? c.ny : 0.44;
    return {
      x: Math.max(8, Math.min(vw - 24, nx * vw)),
      y: Math.max(8, Math.min(vh - 24, ny * vh)),
      rect: null,
    };
  }

  // ---------- 3. Multiplayer Cursor + Agent Trajectory DOM Overlay ----------
  const OVERLAY_CSS = ` + "`" + `
    #__al_collab_root__ {
      position: fixed;
      inset: 0;
      pointer-events: none;
      z-index: 2147483600;
      overflow: hidden;
      font: 12px/1.35 -apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", system-ui, sans-serif;
    }
    .__al_trail_svg {
      position: absolute;
      inset: 0;
      width: 100%;
      height: 100%;
      pointer-events: none;
    }
    .__al_cursor {
      position: absolute;
      top: 0;
      left: 0;
      will-change: transform, opacity;
      pointer-events: none;
      transition: opacity 0.25s ease;
    }
    .__al_cursor_tag {
      position: absolute;
      left: 14px;
      top: 14px;
      display: inline-flex;
      flex-direction: column;
      gap: 2px;
      padding: 3px 9px;
      border-radius: 14px;
      color: #ffffff;
      font-size: 11px;
      font-weight: 600;
      white-space: nowrap;
      box-shadow: var(--m3-elev-2, 0 8px 24px -8px rgba(26, 28, 33, 0.18));
      max-width: 280px;
    }
    .__al_cursor.is-agent .__al_cursor_tag {
      background: var(--m3-iris, #6D5A9E) !important;
      color: var(--m3-on-iris, #FFFFFF) !important;
      border-radius: 12px !important;
      padding: 4px 11px;
      box-shadow: var(--m3-elev-2, 0 8px 24px -8px rgba(26, 28, 33, 0.18));
    }
    .__al_cursor_name {
      display: flex;
      align-items: center;
      gap: 4px;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .__al_cursor_badge {
      font-size: 10.5px;
      font-weight: 500;
      opacity: 0.94;
      overflow: hidden;
      text-overflow: ellipsis;
      max-width: 260px;
    }
    .__al_ripple {
      position: absolute;
      width: 26px;
      height: 26px;
      margin-left: -13px;
      margin-top: -13px;
      border-radius: 50%;
      border: 2px solid currentColor;
      animation: __al_ripple_anim 0.52s cubic-bezier(0.16, 1, 0.3, 1) forwards;
    }
    @keyframes __al_ripple_anim {
      0% { transform: scale(0.35); opacity: 0.95; }
      100% { transform: scale(1.65); opacity: 0; }
    }
    .__al_spotlight {
      position: absolute;
      border-radius: 12px;
      border: 2px solid var(--m3-iris, #6D5A9E);
      background: rgba(109, 90, 158, 0.10);
      animation: __al_spot_anim 1.35s cubic-bezier(0.16, 1, 0.3, 1) forwards;
      pointer-events: none;
    }
    @keyframes __al_spot_anim {
      0% { opacity: 0.98; transform: scale(0.985); }
      40% { opacity: 0.92; transform: scale(1.005); }
      100% { opacity: 0; transform: scale(1.015); }
    }
    #__al_collab_hud__ {
      position: fixed;
      left: 12px;
      bottom: 12px;
      pointer-events: auto;
      z-index: 2147483601;
      display: flex;
      flex-direction: column-reverse;
      align-items: flex-start;
      gap: 6px;
      font: 11.5px/1.4 -apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", system-ui, sans-serif;
    }
    .__al_hud_pill {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      padding: 4px 10px;
      border-radius: 16px;
      max-width: 340px;
      background: rgba(24, 25, 31, 0.84);
      color: #F2F3F7;
      border: 1px solid rgba(255, 255, 255, 0.14);
      backdrop-filter: blur(10px);
      -webkit-backdrop-filter: blur(10px);
      box-shadow: 0 4px 14px rgba(0, 0, 0, 0.22);
      cursor: pointer;
      user-select: none;
    }
    #__al_hud_label__ {
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
      min-width: 0;
    }
    :root[data-theme="light"] .__al_hud_pill,
    :root[data-al-skin="paper"] .__al_hud_pill,
    :root[data-al-skin="glass"] .__al_hud_pill {
      background: rgba(255, 255, 255, 0.90);
      color: #1A1C20;
      border-color: rgba(25, 28, 35, 0.12);
      box-shadow: 0 4px 14px rgba(25, 28, 35, 0.10);
    }
    .__al_avatar_dots {
      display: inline-flex;
      align-items: center;
      flex-shrink: 0;
    }
    .__al_avatar_dot {
      width: 16px;
      height: 16px;
      border-radius: 50%;
      color: #fff;
      font-size: 9.5px;
      font-weight: 600;
      display: inline-flex;
      align-items: center;
      justify-content: center;
      margin-left: -4px;
      border: 1.5px solid rgba(24, 25, 31, 0.9);
    }
    .__al_avatar_dot:first-child { margin-left: 0; }
    .__al_hud_feed {
      width: 288px;
      max-height: 220px;
      overflow-y: auto;
      padding: 8px 10px;
      border-radius: 12px;
      background: rgba(24, 25, 31, 0.92);
      color: #E8EAF0;
      border: 1px solid rgba(255, 255, 255, 0.14);
      backdrop-filter: blur(12px);
      -webkit-backdrop-filter: blur(12px);
      box-shadow: 0 8px 24px rgba(0, 0, 0, 0.30);
      display: none;
      flex-direction: column;
      gap: 6px;
    }
    :root[data-theme="light"] .__al_hud_feed,
    :root[data-al-skin="paper"] .__al_hud_feed,
    :root[data-al-skin="glass"] .__al_hud_feed {
      background: rgba(255, 255, 255, 0.95);
      color: #1A1C20;
      border-color: rgba(25, 28, 35, 0.12);
    }
    .__al_hud_feed.open {
      display: flex;
      transform-origin: bottom left;
      animation: __al_hud_pop 0.22s cubic-bezier(0.16, 1, 0.3, 1) backwards;
    }
    @keyframes __al_hud_pop {
      0% { opacity: 0; transform: translateY(4px) scale(0.96); }
      100% { opacity: 1; transform: none; }
    }
    @media (prefers-reduced-motion: reduce) {
      .__al_hud_feed.open, .__al_ripple, .__al_spotlight { animation: none !important; }
    }
    .__al_feed_row {
      display: flex;
      align-items: flex-start;
      gap: 6px;
      font-size: 11px;
      line-height: 1.35;
    }
    .__al_feed_badge {
      flex-shrink: 0;
      padding: 1px 7px;
      border-radius: 10px;
      font-size: 10px;
      font-weight: 600;
      white-space: nowrap;
      max-width: 120px;
      overflow: hidden;
      text-overflow: ellipsis;
      color: var(--m3-on-iris, #FFFFFF);
      background: var(--m3-iris, #6D5A9E);
    }
  ` + "`" + `;

  function pointerSvgHtml(color, isAgent) {
    if (isAgent) {
      return '<svg width="22" height="22" viewBox="0 0 22 22" fill="none">' +
        '<path d="M3.2 2.6L18.4 9.1C19.3 9.5 19.2 10.8 18.3 11.1L12.1 13.1L9.8 19.1C9.4 20.0 8.1 20.0 7.8 19.0L2.2 3.8C1.9 3.0 2.5 2.3 3.2 2.6Z" fill="#6D5A9E" style="fill:var(--m3-iris, #6D5A9E)" stroke="#FFFFFF" stroke-width="1.6"/>' +
        '<circle cx="16.5" cy="5.5" r="3.0" fill="#ECE7F8" style="fill:var(--m3-iris-container, #ECE7F8)" stroke="#6D5A9E" stroke-width="1.2"/>' +
        '</svg>';
    }
    return '<svg width="20" height="20" viewBox="0 0 20 20" fill="none">' +
      '<path d="M3.1 2.4L16.9 8.7C17.7 9.1 17.6 10.3 16.8 10.6L11.1 12.4L9.0 17.9C8.7 18.7 7.5 18.7 7.2 17.8L2.1 3.5C1.8 2.8 2.4 2.1 3.1 2.4Z" fill="' + color + '" stroke="#FFFFFF" stroke-width="1.5"/>' +
      '</svg>';
  }

  function mountCollabOverlay(options) {
    const opts = Object.assign({
      wsUrl: '',
      surface: '',
      showHud: true,
      throttleMs: 32, // ~31 Hz smooth pointer stream
    }, options || {});

    if (!opts.wsUrl) return null;

    if (!document.getElementById('__al_collab_css__')) {
      const st = document.createElement('style');
      st.id = '__al_collab_css__';
      st.textContent = OVERLAY_CSS;
      (document.head || document.documentElement).appendChild(st);
    }

    let root = document.getElementById('__al_collab_root__');
    if (!root) {
      root = document.createElement('div');
      root.id = '__al_collab_root__';
      root.innerHTML = '<svg class="__al_trail_svg" id="__al_trail_svg__"></svg>';
      (document.body || document.documentElement).appendChild(root);
    }
    const trailSvg = root.querySelector('#__al_trail_svg__');

    let hud = document.getElementById('__al_collab_hud__');
    if (opts.showHud && !hud) {
      hud = document.createElement('div');
      hud.id = '__al_collab_hud__';
      hud.innerHTML =
        '<div class="__al_hud_pill" id="__al_hud_toggle__" style="display:none">' +
          '<div class="__al_avatar_dots" id="__al_hud_dots__"></div>' +
          '<span id="__al_hud_label__">协同在线</span>' +
        '</div>' +
        '<div class="__al_hud_feed" id="__al_hud_feed__"></div>';
      (document.body || document.documentElement).appendChild(hud);
      hud.querySelector('#__al_hud_toggle__').addEventListener('click', () => {
        hud.querySelector('#__al_hud_feed__').classList.toggle('open');
      });
    }

    let selfId = '';
    let peers = [];
    const cursors = new Map(); // peerId -> { el, nameEl, badgeEl, x, y, vx, vy, tx, ty, color, kind, lastUpdate, trail: [], trailPath }
    const activities = [];
    let ws = null;
    let closed = false;
    let sendSeq = 0;
    let lastSentAt = 0;
    let pendingCursor = null;
    let sendTimer = null;

    function updateHud() {
      if (!hud) return;
      const pill = hud.querySelector('#__al_hud_toggle__');
      const dots = hud.querySelector('#__al_hud_dots__');
      const lbl = hud.querySelector('#__al_hud_label__');
      const feed = hud.querySelector('#__al_hud_feed__');
      const remotePeers = peers.filter((p) => p.id !== selfId);
      const latestAct = activities[activities.length - 1];
      const recentActActive = latestAct && (Date.now() - (latestAct._localAt || Date.now()) < 14000);

      if (remotePeers.length === 0 && !recentActActive && activities.length === 0) {
        pill.style.display = 'none';
        return;
      }
      pill.style.display = 'inline-flex';
      const avatarItems = remotePeers.slice(0, 5).map((p) => {
        const isAg = p.kind === 'agent';
        const ch = isAg ? '✦' : Array.from(p.name || 'U')[0];
        const bg = isAg ? 'var(--m3-iris, #6D5A9E)' : (p.color || '#3E63DD');
        const fg = isAg ? 'var(--m3-on-iris, #FFFFFF)' : '#FFFFFF';
        return '<span class="__al_avatar_dot" style="background:' + bg + ';color:' + fg + '" title="' + escapeHtml(p.name) + '">' + escapeHtml(ch) + '</span>';
      });
      if (recentActActive && !remotePeers.some((p) => p.kind === 'agent')) {
        avatarItems.unshift('<span class="__al_avatar_dot" style="background:var(--m3-iris, #6D5A9E);color:var(--m3-on-iris, #FFFFFF)">✦</span>');
      }
      dots.innerHTML = avatarItems.join('');

      if (recentActActive) {
        lbl.textContent = (latestAct.actor_name || '✦ Agent') + ' · ' + (latestAct.summary || '');
      } else if (remotePeers.length > 0) {
        lbl.textContent = (remotePeers.length + 1) + ' 人实时协同中';
      } else {
        lbl.textContent = '协同轨迹 (' + activities.length + ')';
      }

      if (activities.length === 0) {
        feed.innerHTML = '<div style="opacity:0.7;font-size:11px;">当前在线：' +
          escapeHtml(peers.map((p) => p.name).join('、') || '仅自己') + '</div>';
      } else {
        const peerHeader = peers.length > 1
          ? '<div style="opacity:0.75;font-size:10.5px;padding-bottom:4px;border-bottom:1px solid rgba(128,128,128,0.2);">在线成员：' +
            escapeHtml(peers.map((p) => p.name).join('、')) + '</div>'
          : '';
        feed.innerHTML = peerHeader + activities.slice(-10).reverse().map((a) => {
          const useIris = !a.color || a.color.toUpperCase() === '#6D5A9E';
          const badgeStyle = useIris
            ? 'background:var(--m3-iris, #6D5A9E);color:var(--m3-on-iris, #FFFFFF)'
            : 'background:' + a.color;
          return '<div class="__al_feed_row">' +
            '<span class="__al_feed_badge" style="' + badgeStyle + '">' + escapeHtml(a.actor_name || '✦ Agent') + '</span>' +
            '<span>' + escapeHtml(a.summary || a.target_label || a.action_kind || '') + '</span>' +
          '</div>';
        }).join('');
      }
    }

    function escapeHtml(s) {
      return String(s || '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    }

    function spawnRipple(x, y, color) {
      const r = document.createElement('div');
      r.className = '__al_ripple';
      r.style.left = x + 'px';
      r.style.top = y + 'px';
      r.style.color = color || '#3E63DD';
      root.appendChild(r);
      setTimeout(() => r.remove(), 550);
    }

    function spawnSpotlight(rect) {
      if (!rect || rect.width < 6 || rect.height < 6) return;
      const sp = document.createElement('div');
      sp.className = '__al_spotlight';
      sp.style.left = Math.max(0, rect.left - 4) + 'px';
      sp.style.top = Math.max(0, rect.top - 4) + 'px';
      sp.style.width = (rect.width + 8) + 'px';
      sp.style.height = (rect.height + 8) + 'px';
      root.appendChild(sp);
      setTimeout(() => sp.remove(), 1400);
    }

    function upsertCursor(c) {
      if (!c || !c.peer_id || c.peer_id === selfId) return;
      if (c.visible === false) {
        removeCursor(c.peer_id);
        return;
      }
      const pt = resolveScreenPoint(c);
      const isAgent = c.kind === 'agent';
      const color = c.color || (isAgent ? '#6D5A9E' : '#3E63DD');
      let rec = cursors.get(c.peer_id);
      if (!rec) {
        const el = document.createElement('div');
        el.className = '__al_cursor' + (isAgent ? ' is-agent' : '');
        el.dataset.peerId = c.peer_id;
        el.innerHTML =
          pointerSvgHtml(color, isAgent) +
          '<div class="__al_cursor_tag" style="background:' + color + '">' +
            '<div class="__al_cursor_name"></div>' +
            '<div class="__al_cursor_badge" style="display:none"></div>' +
          '</div>';
        root.appendChild(el);

        let trailPath = null;
        if (isAgent && trailSvg) {
          trailPath = document.createElementNS('http://www.w3.org/2000/svg', 'path');
          trailPath.setAttribute('class', '__al_trail_path');
          trailPath.setAttribute('fill', 'none');
          trailPath.setAttribute('stroke', '#6D5A9E');
          trailPath.style.stroke = 'var(--m3-iris, #6D5A9E)';
          trailPath.setAttribute('stroke-width', '2.5');
          trailPath.setAttribute('stroke-linecap', 'round');
          trailPath.setAttribute('stroke-dasharray', '1 0');
          trailPath.setAttribute('opacity', '0.55');
          trailSvg.appendChild(trailPath);
        }

        rec = {
          el,
          nameEl: el.querySelector('.__al_cursor_name'),
          badgeEl: el.querySelector('.__al_cursor_badge'),
          x: pt.x,
          y: pt.y,
          vx: 0,
          vy: 0,
          tx: pt.x,
          ty: pt.y,
          color,
          kind: c.kind || 'human',
          lastUpdate: Date.now(),
          trail: [{ x: pt.x, y: pt.y, t: Date.now() }],
          trailPath,
        };
        el.style.transform = 'translate3d(' + pt.x.toFixed(1) + 'px,' + pt.y.toFixed(1) + 'px,0)';
        cursors.set(c.peer_id, rec);
      }

      rec.tx = pt.x;
      rec.ty = pt.y;
      rec.lastUpdate = Date.now();
      rec.el.style.opacity = '1';
      rec.nameEl.textContent = c.name || (isAgent ? '✦ Agent Lite' : '协作成员');
      if (c.badge) {
        rec.badgeEl.style.display = 'block';
        rec.badgeEl.textContent = c.badge;
      } else {
        rec.badgeEl.style.display = 'none';
      }
      if (c.clicking) {
        spawnRipple(pt.x, pt.y, color);
      }
      return pt;
    }

    function removeCursor(peerId) {
      const rec = cursors.get(peerId);
      if (!rec) return;
      rec.el.remove();
      if (rec.trailPath) rec.trailPath.remove();
      cursors.delete(peerId);
    }

    function handleAgentActivity(act) {
      if (!act) return;
      act._localAt = Date.now();
      activities.push(act);
      if (activities.length > 32) activities.shift();

      const pt = upsertCursor({
        peer_id: act.actor_id || 'agent:host',
        name: act.actor_name || '✦ Agent Lite',
        kind: 'agent',
        owner_name: act.owner_name || '',
        color: act.color || '#6D5A9E',
        target_key: act.target_key || '',
        nx: act.nx || 0.54,
        ny: act.ny || 0.42,
        rx: act.rx || 0.5,
        ry: act.ry || 0.36,
        has_rel: Boolean(act.has_rel || act.target_key),
        badge: act.summary || act.target_label || '',
        clicking: act.phase === 'act',
        visible: true,
      });

      if (pt && pt.rect && (act.phase === 'act' || act.phase === 'start')) {
        spawnSpotlight(pt.rect);
      }
      updateHud();
    }

    // 60–120 FPS Critically-Damped Spring Animation Loop
    let lastRaf = performance.now();
    function tickFrame(nowPerf) {
      if (closed) return;
      const dt = Math.min(0.064, Math.max(0.001, (nowPerf - lastRaf) / 1000));
      lastRaf = nowPerf;
      const nowWall = Date.now();

      for (const [id, rec] of cursors.entries()) {
        const ageMs = nowWall - rec.lastUpdate;
        const maxAge = rec.kind === 'agent' ? 9500 : 18000;
        if (ageMs > maxAge + 1200) {
          removeCursor(id);
          continue;
        }
        if (ageMs > maxAge) {
          rec.el.style.opacity = '0';
        }
        // Critically-damped spring (omega = 24 for human pointer, 14 for graceful Agent glide)
        const omega = rec.kind === 'agent' ? 14.0 : 26.0;
        const ax = omega * omega * (rec.tx - rec.x) - 2.0 * omega * rec.vx;
        const ay = omega * omega * (rec.ty - rec.y) - 2.0 * omega * rec.vy;
        rec.vx += ax * dt;
        rec.vy += ay * dt;
        rec.x += rec.vx * dt;
        rec.y += rec.vy * dt;
        rec.el.style.transform = 'translate3d(' + rec.x.toFixed(2) + 'px,' + rec.y.toFixed(2) + 'px,0)';

        if (rec.trailPath) {
          const lastPt = rec.trail[rec.trail.length - 1];
          if (!lastPt || Math.hypot(rec.x - lastPt.x, rec.y - lastPt.y) > 3) {
            rec.trail.push({ x: rec.x, y: rec.y, t: nowWall });
          }
          while (rec.trail.length > 0 && nowWall - rec.trail[0].t > 950) {
            rec.trail.shift();
          }
          if (rec.trail.length >= 2) {
            let d = 'M ' + rec.trail[0].x.toFixed(1) + ' ' + rec.trail[0].y.toFixed(1);
            for (let i = 1; i < rec.trail.length; i++) {
              d += ' L ' + rec.trail[i].x.toFixed(1) + ' ' + rec.trail[i].y.toFixed(1);
            }
            rec.trailPath.setAttribute('d', d);
          } else {
            rec.trailPath.setAttribute('d', '');
          }
        }
      }
      requestAnimationFrame(tickFrame);
    }
    requestAnimationFrame(tickFrame);

    // Outbound Pointer Tracking (throttled to ~31 Hz)
    function flushPointer() {
      sendTimer = null;
      if (!pendingCursor || !ws || ws.readyState !== WebSocket.OPEN) return;
      lastSentAt = performance.now();
      const payload = pendingCursor;
      pendingCursor = null;
      try {
        ws.send(JSON.stringify({ type: 'cursor', cursor: payload }));
      } catch (_) {}
    }

    function queuePointer(clientX, clientY, clicking, visible) {
      if (!ws || ws.readyState !== WebSocket.OPEN) return;
      const sem = capturePointerSemantic(clientX, clientY);
      sendSeq++;
      pendingCursor = {
        surface: opts.surface || location.pathname,
        target_key: sem.target_key,
        nx: sem.nx,
        ny: sem.ny,
        rx: sem.rx,
        ry: sem.ry,
        has_rel: sem.has_rel,
        clicking: Boolean(clicking),
        visible: visible !== false,
        seq: sendSeq,
      };
      const elapsed = performance.now() - lastSentAt;
      if (clicking || visible === false || elapsed >= opts.throttleMs) {
        if (sendTimer) { clearTimeout(sendTimer); sendTimer = null; }
        flushPointer();
      } else if (!sendTimer) {
        sendTimer = setTimeout(flushPointer, opts.throttleMs - elapsed);
      }
    }

    const onMove = (e) => queuePointer(e.clientX, e.clientY, false, true);
    const onDown = (e) => queuePointer(e.clientX, e.clientY, true, true);
    const onLeave = () => queuePointer(0, 0, false, false);

    window.addEventListener('pointermove', onMove, { passive: true, capture: true });
    window.addEventListener('pointerdown', onDown, { passive: true, capture: true });
    document.addEventListener('mouseleave', onLeave, { passive: true });

    // Also bridge pointer events from same-origin child iframes (e.g. .dc.html artboards & Verify panes!)
    const hookedFrames = new WeakSet();
    function hookChildFrames() {
      document.querySelectorAll('iframe').forEach((frame) => {
        if (hookedFrames.has(frame)) return;
        try {
          const doc = frame.contentDocument;
          if (!doc) return;
          hookedFrames.add(frame);
          doc.addEventListener('pointermove', (ev) => {
            const r = frame.getBoundingClientRect();
            queuePointer(r.left + ev.clientX, r.top + ev.clientY, false, true);
          }, { passive: true });
          doc.addEventListener('pointerdown', (ev) => {
            const r = frame.getBoundingClientRect();
            queuePointer(r.left + ev.clientX, r.top + ev.clientY, true, true);
          }, { passive: true });
        } catch (_) {}
      });
    }
    const frameHookInterval = setInterval(hookChildFrames, 1800);

    function connect() {
      if (closed) return;
      try {
        ws = new WebSocket(opts.wsUrl);
      } catch (_) {
        setTimeout(connect, 1500);
        return;
      }
      ws.addEventListener('message', (ev) => {
        let msg;
        try { msg = JSON.parse(ev.data); } catch (_) { return; }
        if (!msg || !msg.type) return;
        switch (msg.type) {
          case 'hello':
            selfId = msg.self?.id || '';
            peers = Array.isArray(msg.peers) ? msg.peers : [];
            (msg.cursors || []).forEach(upsertCursor);
            (msg.activities || []).slice(-6).forEach((a) => {
              a._localAt = Date.now() - 8000;
              activities.push(a);
            });
            updateHud();
            break;
          case 'peers':
            peers = Array.isArray(msg.peers) ? msg.peers : [];
            updateHud();
            break;
          case 'cursor':
            upsertCursor(msg.cursor);
            break;
          case 'cursor_leave':
            removeCursor(msg.peer_id);
            break;
          case 'agent_act':
            handleAgentActivity(msg.activity);
            break;
        }
      });
      ws.addEventListener('close', () => {
        if (!closed) setTimeout(connect, 1200);
      });
    }
    connect();

    return {
      reportAgentActivity(activity) {
        if (ws && ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: 'agent_act', activity }));
        }
      },
      destroy() {
        closed = true;
        clearInterval(frameHookInterval);
        window.removeEventListener('pointermove', onMove, { capture: true });
        window.removeEventListener('pointerdown', onDown, { capture: true });
        document.removeEventListener('mouseleave', onLeave);
        if (ws) try { ws.close(); } catch (_) {}
      },
    };
  }

  window.AgentLiteCollab = {
    __v: 2,
    createInterpolator,
    mountCollabOverlay,
    capturePointerSemantic,
  };
})();
`
