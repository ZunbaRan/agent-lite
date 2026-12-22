// LanOffice bridge for the GenOffice apps (Docs / PDF / Slides / Sheets):
// docked 「评论」 pane, selection quick-comment, real-time auto-save (1.2s),
// one-click download / share, and the LAN presence chip.
// Strictly separates:
//   - Native Office 「批注」(inside .docx/.pdf/.xlsx/.pptx, locked to contextual paper balloons in Word, NO @Agent)
//   - Universal LAN 「评论」(the docked pane; rendered by the shared rail in /_lan/lo-comments.js, supports @Agent)
(function () {
  'use strict';
  if (window.__LANOFFICE_COLLAB_MOUNTED__) return;
  window.__LANOFFICE_COLLAB_MOUNTED__ = true;

  const LC = window.LoComments;
  if (!LC) {
    console.error('[StrictOffice] /_lan/lo-comments.js did not load; collaboration UI is unavailable.');
    return;
  }

  const params = new URLSearchParams(location.search);
  const fileId = params.get('doc') || '';
  const appKind = window.__LANOFFICE_APP__ || 'docs';

  // Inject early CSS before first paint:
  // 1) Hide native Genspark AI panels & entry buttons
  // 2) Lock Word native 「批注」 strictly to contextual paper balloons (hide 「列表」 dropdown caret & .comments-pane)
  // 3) Restyle floating selection pill (.ai-ask-trigger) into crisp Office-native 「评论」 pill
  const earlyStyle = document.createElement('style');
  earlyStyle.id = '__lanoffice_office_theme__';
  earlyStyle.textContent = `
    :root { --lo-pane-w-eff: min(var(--lo-pane-w, 340px), max(280px, 45vw)); }
    .ai-dock, aside.ai-panel, .ai-panel-resizer,
    .ribbon-group:has(.ai-entry), .rb-big.ai-entry,
    .ribbon-group:has([data-tip*="Genspark"]), button[aria-label*="Genspark"],
    .ai-ask-pop {
      display: none !important;
    }

    /* Word native 「批注」 locked exclusively to contextual balloons ("上下文"); list slot belongs to 「评论」 */
    .ribbon-mode-split > .mode-menu-wrap {
      display: none !important;
    }
    .ribbon-mode-split > .ribbon-mode-btn:first-child {
      border-radius: 6px !important;
      border-right: 1px solid var(--border, #D0D5DD) !important;
    }
    .comments-pane {
      display: none !important;
    }

    /* Transform floating selection trigger (.ai-ask-trigger) into clean Office-native 「评论」 button */
    button.ai-ask-trigger {
      background: var(--lo-c-surface) !important;
      color: var(--lo-c-ink) !important;
      border: 1px solid var(--lo-c-line) !important;
      border-radius: 7px !important;
      padding: 5px 10px !important;
      font: 500 12.5px/1.2 var(--lo-c-font) !important;
      box-shadow: 0 4px 14px rgba(15, 23, 42, 0.12) !important;
      display: inline-flex !important;
      align-items: center !important;
      gap: 5px !important;
      transition: background 0.12s ease, border-color 0.12s ease !important;
    }
    button.ai-ask-trigger:hover {
      background: var(--lo-c-accent-soft) !important;
      border-color: var(--lo-c-accent) !important;
    }
    button.ai-ask-trigger svg {
      color: var(--lo-c-accent) !important;
    }

    /* Push editor workspace left when docked Office 「评论」 pane is open so contextual balloons stay fully visible */
    body.lo-comments-open .editor-area {
      margin-right: var(--lo-pane-w-eff) !important;
      transition: margin-right 0.14s ease;
    }
    body.lo-resizing, body.lo-resizing * {
      user-select: none !important;
      cursor: col-resize !important;
    }
    body.lo-resizing .editor-area, body.lo-resizing #__lanoffice_comments_pane__ {
      transition: none !important;
    }
    body.lo-comments-open #__lanoffice_status_chip__:not(.in-ribbon) {
      right: calc(var(--lo-pane-w-eff) + 16px) !important;
    }
    #__lanoffice_status_chip__.in-ribbon {
      position: static !important;
      height: 26px !important;
      padding: 0 6px 0 8px !important;
      margin-right: 8px !important;
      box-shadow: none !important;
    }
    /* Narrow windows: the pane overlays the page instead of squeezing it */
    @media (max-width: 760px) {
      :root { --lo-pane-w-eff: min(100vw, 380px); }
      body.lo-comments-open .editor-area { margin-right: 0 !important; }
      body.lo-comments-open #__lanoffice_status_chip__:not(.in-ribbon) { right: 16px !important; }
    }
  `;
  (document.head || document.documentElement).appendChild(earlyStyle);

  // One display name across LanOffice (see LoComments.identity). `?user=` pins a
  // name for this tab until the viewer renames themselves.
  let pinnedName = (params.get('user') || '').trim();
  function getUserName() {
    return pinnedName || LC.identity.name();
  }
  function setUserName(name) {
    pinnedName = '';
    LC.identity.set(name);
  }
  window.__LANOFFICE_USER__ = getUserName;

  function buildWSUrl(roomId) {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const u = encodeURIComponent(getUserName());
    return `${proto}//${location.host}/rooms/${encodeURIComponent(roomId)}/ws?name=${u}&role=editor`;
  }

  function fallbackCopy(text) {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try { ok = document.execCommand('copy'); } catch (_) {}
    ta.remove();
    return ok;
  }

  // Capture live selection & surrounding paragraph context cleanly
  let latestSelection = { quote: '', context: '', page: 0, cellRef: '' };

  function readSelectionSnapshot() {
    try {
      const sel = window.getSelection();
      if (!sel || sel.isCollapsed) return null;
      const anchorNode = sel.anchorNode;
      const el = anchorNode ? (anchorNode.nodeType === 1 ? anchorNode : anchorNode.parentElement) : null;
      if (el && el.closest('#__lanoffice_comments_pane__, #__lanoffice_status_chip__, #__lo_sel_cmt_btn__')) {
        return null;
      }
      const txt = sel.toString().trim();
      if (txt.length < 1) return null;
      let context = '';
      let page = 0;
      if (el) {
        const para = el.closest('p, li, td, th, .doc-paragraph, [data-para-index]');
        if (para) context = (para.innerText || para.textContent || '').trim().slice(0, 320);
        const pageEl = el.closest('[data-page-number], .pdf-page, .page');
        if (pageEl) {
          const pNum = parseInt(pageEl.getAttribute('data-page-number') || pageEl.getAttribute('data-page') || '0', 10);
          if (pNum > 0) page = pNum;
        }
      }
      return { quote: txt.slice(0, 1200), context, page, cellRef: '' };
    } catch (_) {
      return null;
    }
  }

  document.addEventListener('selectionchange', () => {
    const snap = readSelectionSnapshot();
    if (snap && snap.quote.length >= 2) {
      latestSelection = snap;
    }
  });

  // Scroll & briefly highlight a quoted excerpt inside the active Word / PDF page
  function jumpToQuoteInDocument(quote) {
    const needle = String(quote || '').trim().slice(0, 64);
    if (!needle || needle.startsWith('文档级任务')) return;
    try {
      const roots = [
        document.querySelector('main.editor-scroll .ProseMirror'),
        document.querySelector('main.editor-scroll'),
        document.querySelector('.pdf-viewport, .pdf-scroll'),
        document.body,
      ].filter(Boolean);
      const root = roots[0];
      if (!root) return;
      const candidates = root.querySelectorAll('p, li, td, th, h1, h2, h3, h4, span');
      const needleLower = needle.toLowerCase();
      for (const el of candidates) {
        if (el.closest('#__lanoffice_comments_pane__, #__lanoffice_status_chip__')) continue;
        const txt = (el.innerText || el.textContent || '');
        if (txt.length >= needle.length && txt.toLowerCase().includes(needleLower)) {
          el.scrollIntoView({ behavior: 'smooth', block: 'center' });
          const prevBg = el.style.backgroundColor;
          const prevTrans = el.style.transition;
          el.style.transition = 'background-color 0.25s ease';
          el.style.backgroundColor = 'rgba(250, 204, 21, 0.35)';
          setTimeout(() => {
            el.style.backgroundColor = prevBg || '';
            setTimeout(() => { el.style.transition = prevTrans || ''; }, 300);
          }, 1600);
          return;
        }
      }
    } catch (_) {}
  }

  // Real-time 1.2s debounced auto-save for GenOffice Docs (body + native contextual comments)
  function startRealTimeAutoSave() {
    if (appKind !== 'docs' || !fileId) return;
    let isComposing = false;
    let debounceTimer = null;
    let autoSaveEnabledChecked = false;

    document.addEventListener('compositionstart', () => { isComposing = true; }, true);
    document.addEventListener('compositionend', () => {
      isComposing = false;
      scheduleAutoSave();
    }, true);

    function ensureNativeAutoSaveToggleOn() {
      if (autoSaveEnabledChecked) return;
      const cb = document.querySelector('label.autosave-toggle input[type="checkbox"]');
      if (cb) {
        autoSaveEnabledChecked = true;
        if (!cb.checked) {
          cb.click();
        }
      }
    }

    function scheduleAutoSave() {
      clearTimeout(debounceTimer);
      debounceTimer = setTimeout(() => {
        if (isComposing) {
          scheduleAutoSave();
          return;
        }
        const saveBtn = document.querySelector('button.qa-btn[aria-label*="保存"], button.qa-btn[data-tip*="保存"]');
        if (saveBtn && !saveBtn.disabled) {
          window.__LANOFFICE_SILENT_SAVE_NEXT__ = true;
          saveBtn.click();
        }
      }, 1200);
    }

    let observedBtn = null;
    let btnObserver = null;
    function attachSaveBtnObserver() {
      ensureNativeAutoSaveToggleOn();
      const saveBtn = document.querySelector('button.qa-btn[aria-label*="保存"], button.qa-btn[data-tip*="保存"]');
      if (!saveBtn || saveBtn === observedBtn) return;
      observedBtn = saveBtn;
      if (btnObserver) btnObserver.disconnect();
      btnObserver = new MutationObserver(() => {
        if (!saveBtn.disabled) {
          scheduleAutoSave();
        }
      });
      btnObserver.observe(saveBtn, { attributes: true, attributeFilter: ['disabled'] });
    }

    const rootObs = new MutationObserver(attachSaveBtnObserver);
    rootObs.observe(document.documentElement, { childList: true, subtree: true });
    setTimeout(attachSaveBtnObserver, 800);
    setTimeout(attachSaveBtnObserver, 2500);
  }

  function injectUI(fileMeta, agentStatus) {
    if (document.getElementById('__lanoffice_comments_pane__')) return;
    const agentName = (agentStatus && agentStatus.agent_name) || 'Agent';
    let isHostViewer = !!(agentStatus && agentStatus.is_host);
    let comments = [];
    let roomPeers = [];
    let pinnedAnchor = { quote: '', context: '', page: 0, cellRef: '' };
    let paneOpen = false;
    const railPref = LC.railPref('office:' + (fileId || appKind));

    // Pane width: user-resizable 280..680px, never wider than 45% of the window.
    const maxPaneWidth = () => Math.max(280, Math.min(680, Math.round(window.innerWidth * 0.45)));
    const savedWidth = parseInt((localStorage.getItem('agentlite_office_comments_width') || localStorage.getItem('lanoffice_comments_width')) || '340', 10);
    let paneWidth = Number.isFinite(savedWidth) ? Math.min(680, Math.max(280, savedWidth)) : 340;
    document.documentElement.style.setProperty('--lo-pane-w', paneWidth + 'px');

    const COMMENT_SVG = `<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.45" stroke-linecap="round" stroke-linejoin="round"><path d="M2.5 3.5A1.5 1.5 0 0 1 4 2h8a1.5 1.5 0 0 1 1.5 1.5v6A1.5 1.5 0 0 1 12 11H6.5L3.5 13.5V11H4A1.5 1.5 0 0 1 2.5 9.5v-6Z"/></svg>`;

    // Only the shell lives here; threads, replies, composer and popups are styled by /_lan/lo-comments.css.
    const style = document.createElement('style');
    style.textContent = `
      #__lanoffice_comments_pane__ {
        position: fixed;
        top: var(--lo-pane-top, 114px);
        right: 0;
        bottom: var(--lo-pane-bottom, 24px);
        width: var(--lo-pane-w-eff);
        z-index: 99985;
        background: var(--lo-c-surface);
        border-left: 1px solid var(--lo-c-line);
        display: none;
        flex-direction: column;
      }
      #__lanoffice_comments_pane__.open { display: flex; }

      .lo-pane-resizer {
        position: absolute;
        top: 0;
        left: -4px;
        bottom: 0;
        width: 8px;
        cursor: col-resize;
        z-index: 10;
      }
      .lo-pane-resizer::after {
        content: '';
        position: absolute;
        top: 0;
        bottom: 0;
        left: 3px;
        width: 2px;
        background: transparent;
        transition: background 0.12s ease;
      }
      .lo-pane-resizer:hover::after,
      body.lo-resizing .lo-pane-resizer::after { background: var(--lo-c-accent); }

      /* Slim LAN presence strip: save state, identity, download, share */
      #__lanoffice_status_chip__ {
        position: fixed;
        right: 16px;
        bottom: 30px;
        z-index: 99980;
        display: inline-flex;
        align-items: center;
        gap: 6px;
        height: 30px;
        padding: 0 8px 0 10px;
        background: var(--lo-c-surface);
        border: 1px solid var(--lo-c-line);
        border-radius: 8px;
        box-shadow: 0 2px 10px rgba(15, 23, 42, 0.08);
        font: 500 12px/1 var(--lo-c-font);
        color: var(--lo-c-ink-2);
        transition: right 0.16s ease;
      }
      #__lanoffice_status_chip__ .lo-dot {
        width: 7px;
        height: 7px;
        border-radius: 50%;
        background: var(--lo-c-ok);
      }
      #__lanoffice_status_chip__ .lo-sync-state {
        font-size: 11px;
        color: var(--lo-c-ink-3);
        padding-right: 6px;
        border-right: 1px solid var(--lo-c-line);
      }
      #__lanoffice_status_chip__ .lo-sync-state.is-error { color: var(--lo-c-danger); }
      #__lanoffice_status_chip__ .lo-chip-btn {
        border: 0;
        background: transparent;
        color: var(--lo-c-ink-2);
        border-radius: 5px;
        padding: 4px 7px;
        font: 500 11.5px/1 var(--lo-c-font);
        cursor: pointer;
        text-decoration: none;
        display: inline-flex;
        align-items: center;
      }
      #__lanoffice_status_chip__ .lo-chip-btn:hover { background: var(--lo-c-raised); color: var(--lo-c-ink); }
      #__lanoffice_status_chip__ .lo-chip-btn:disabled { opacity: 0.5; cursor: default; }
      #__lanoffice_status_chip__ .lo-chip-btn.is-accent { color: var(--lo-c-accent); }
      #__lanoffice_status_chip__ .lo-avatar-btn { width: 20px; height: 20px; font-size: 10.5px; }

      /* Top-right 「评论」 toggle for PDF / Slides / Sheets, and the selection pill */
      #__lo_universal_cmt_btn__, #__lo_sel_cmt_btn__ {
        position: fixed;
        align-items: center;
        gap: 6px;
        border: 1px solid var(--lo-c-line);
        border-radius: 7px;
        background: var(--lo-c-surface);
        color: var(--lo-c-ink);
        font: 500 12.5px/1.2 var(--lo-c-font);
        cursor: pointer;
        box-shadow: 0 4px 14px rgba(15, 23, 42, 0.12);
      }
      #__lo_universal_cmt_btn__ {
        top: 10px;
        right: 16px;
        z-index: 99988;
        height: 30px;
        padding: 0 11px;
        display: inline-flex;
        transition: right 0.16s ease;
      }
      body.lo-comments-open #__lo_universal_cmt_btn__ { right: calc(var(--lo-pane-w-eff) + 16px); }
      #__lo_universal_cmt_btn__.on,
      #__lo_universal_cmt_btn__:hover,
      #__lo_sel_cmt_btn__:hover {
        background: var(--lo-c-accent-soft);
        border-color: var(--lo-c-accent);
        color: var(--lo-c-accent);
      }
      #__lo_sel_cmt_btn__ { z-index: 99992; display: none; padding: 5px 10px; }
      .lo-toggle-count {
        min-width: 17px;
        height: 16px;
        padding: 0 5px;
        border-radius: 999px;
        background: var(--lo-c-accent);
        color: var(--lo-c-on-accent);
        font: 600 10.5px/16px var(--lo-c-font);
        text-align: center;
        font-variant-numeric: tabular-nums;
      }
      .lo-toggle-count[hidden] { display: none; }

      /* Document-level notices (remote saves, sync prompts) */
      #__lanoffice_toast__ {
        position: fixed;
        top: 52px;
        left: 50%;
        transform: translateX(-50%);
        z-index: 100000;
        max-width: min(560px, calc(100vw - 32px));
        background: #1F2329;
        color: #FFFFFF;
        padding: 8px 14px;
        border-radius: 8px;
        font: 500 12.5px/1.4 var(--lo-c-font);
        box-shadow: 0 8px 24px rgba(0, 0, 0, 0.2);
        display: none;
        align-items: center;
        gap: 10px;
      }
      #__lanoffice_toast__ button {
        border: 0;
        background: #2F5FD0;
        color: #FFFFFF;
        border-radius: 5px;
        padding: 3px 9px;
        cursor: pointer;
        font: 500 11.5px/1.4 var(--lo-c-font);
        flex-shrink: 0;
      }
    `;
    document.head.appendChild(style);

    // 1. Toast
    const toast = document.createElement('div');
    toast.id = '__lanoffice_toast__';
    toast.setAttribute('role', 'status');
    document.body.appendChild(toast);
    let toastTimer = 0;

    window.__LANOFFICE_TOAST__ = function (msg, showReload) {
      clearTimeout(toastTimer);
      toast.textContent = '';
      const text = document.createElement('span');
      text.textContent = msg;
      toast.appendChild(text);
      toast.style.display = 'flex';
      if (showReload) {
        const rb = document.createElement('button');
        rb.type = 'button';
        rb.textContent = '立即同步';
        rb.onclick = () => {
          toast.style.display = 'none';
          if (window.__LANOFFICE_RELOAD_INPLACE__) window.__LANOFFICE_RELOAD_INPLACE__();
          else location.reload();
        };
        toast.appendChild(rb);
      } else {
        toastTimer = setTimeout(() => { toast.style.display = 'none'; }, 3200);
      }
    };

    // 2. Slim LAN presence & auto-save status chip
    const chip = document.createElement('div');
    chip.id = '__lanoffice_status_chip__';
    const wsBackHref = (() => {
      const ws = params.get('ws');
      const t = params.get('t');
      if (ws && t) return `/?ws=${encodeURIComponent(ws)}&t=${encodeURIComponent(t)}`;
      return (agentStatus && agentStatus.hub_url) ? String(agentStatus.hub_url) : '';
    })();
    chip.innerHTML = `
      <span class="lo-dot" title="局域网协作已连接"></span>
      <span class="lo-sync-state" id="__lo_sync_state__" aria-live="polite">已同步</span>
      <button type="button" id="__lo_name_btn__"></button>
      ${fileId ? `<button type="button" class="lo-chip-btn" id="__lo_download_btn__" title="保存最新修改并下载原文件到本地">下载</button>` : ''}
      <button type="button" class="lo-chip-btn is-accent" id="__lo_share_btn__" title="复制局域网直达链接">分享链接</button>
      ${wsBackHref ? `<a class="lo-chip-btn" id="__lo_ws_back__" title="返回 Office 工作台">工作台</a>` : ''}
    `;
    document.body.appendChild(chip);
    if (wsBackHref) document.getElementById('__lo_ws_back__').href = wsBackHref;

    window.__LANOFFICE_SYNC_STATE__ = function (state, ver) {
      const el = document.getElementById('__lo_sync_state__');
      if (!el) return;
      el.classList.toggle('is-error', state === 'error');
      if (state === 'saving') el.textContent = '保存中…';
      else if (state === 'saved') el.textContent = ver ? `已保存 v${ver}` : '已保存';
      else if (state === 'error') el.textContent = '保存失败';
      else el.textContent = '已同步';
    };

    // Identity: avatar opens an inline rename popover; nothing reloads.
    const nameBtn = document.getElementById('__lo_name_btn__');
    LC.identity.paintButton(nameBtn, getUserName());
    nameBtn.onclick = () => {
      LC.identity.openPopover(nameBtn, {
        name: getUserName(),
        onSave(next) {
          setUserName(next);
          LC.identity.paintButton(nameBtn, next);
          rail.refresh();
          mountCollab(fileMeta);
          return next;
        },
      });
    };

    const dlBtn = document.getElementById('__lo_download_btn__');
    if (dlBtn) {
      dlBtn.onclick = async () => {
        if (!fileId) return;
        dlBtn.disabled = true;
        try {
          if (typeof window.__LANOFFICE_FLUSH_SAVE__ === 'function') {
            try { await window.__LANOFFICE_FLUSH_SAVE__(); } catch (_) {}
          }
          const a = document.createElement('a');
          a.href = `/api/office/files/${encodeURIComponent(fileId)}/raw?download=1&t=${Date.now()}`;
          if (fileMeta && fileMeta.name) a.download = fileMeta.name;
          document.body.appendChild(a);
          a.click();
          a.remove();
          window.__LANOFFICE_TOAST__('正在下载最新原件…', false);
        } finally {
          setTimeout(() => { dlBtn.disabled = false; }, 600);
        }
      };
    }

    document.getElementById('__lo_share_btn__').onclick = async () => {
      try {
        const st = await fetch('/api/v1/status').then(r => r.json());
        const base = st.lan_url || location.origin;
        const shareUrl = `${base}${location.pathname}${location.search}`;
        if (navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(shareUrl);
        } else if (!fallbackCopy(shareUrl)) {
          prompt('请复制局域网协作链接：', shareUrl);
        }
        window.__LANOFFICE_TOAST__('已复制局域网链接：' + shareUrl, false);
      } catch (_) {
        window.__LANOFFICE_TOAST__('局域网链接：' + location.href, false);
      }
    };

    // 3. Docked right-hand 「评论」 pane: a resizable shell around the shared comment rail
    const pane = document.createElement('aside');
    pane.id = '__lanoffice_comments_pane__';
    pane.innerHTML = `<div class="lo-pane-resizer" title="左右拖动调节评论栏宽度"></div>`;
    document.body.appendChild(pane);

    const commentsUrl = (suffix) => `/api/office/files/${encodeURIComponent(fileId)}/comments${suffix || ''}`;
    async function sendJSON(url, method, body, keepalive) {
      const res = await fetch(url, {
        method,
        headers: body ? { 'Content-Type': 'application/json' } : undefined,
        body: body ? JSON.stringify(body) : undefined,
        keepalive: !!keepalive,
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || `请求失败 (${res.status})`);
      return data;
    }
    // Dirty browser edits must reach disk before the agent reads the file.
    async function flushIfMentions(text) {
      if (/@/.test(text) && window.__LANOFFICE_FLUSH_SAVE__) await window.__LANOFFICE_FLUSH_SAVE__();
    }
    function anchorLabel() {
      if (!pinnedAnchor.quote) return '';
      const prefix = pinnedAnchor.page ? `第 ${pinnedAnchor.page} 页 · ` : (pinnedAnchor.cellRef ? `${pinnedAnchor.cellRef} · ` : '');
      return prefix + pinnedAnchor.quote;
    }
    function clearAnchor() {
      pinnedAnchor = { quote: '', context: '', page: 0, cellRef: '' };
    }

    const rail = LC.mount(pane, {
      title: '评论',
      docKey: 'office:' + (fileId || appKind),
      agentName,
      viewer: () => ({ name: getUserName(), isHost: isHostViewer }),
      canComment: () => !!fileId,
      roster: () => roomPeers.map((name) => ({ name, kind: 'human', sub: '在线' })),
      anchor: () => (pinnedAnchor.quote ? { label: anchorLabel(), clearable: true } : null),
      onClearAnchor: clearAnchor,
      onClose: () => setPaneOpen(false),
      onCount: syncToggleButtons,
      emptyHint: `选中文字后点「评论」可引用原文；键入 @${agentName} 可让 AI 协助。`,
      extras: [{
        title: `开启新的 ${agentName} 对话上下文`,
        icon: '<path d="M3 12a9 9 0 1 0 3-6.7"/><polyline points="3 4 3 9 8 9"/>',
        onClick: resetAgentContext,
      }],
      capabilities: { reply: true, reopen: true, remove: true, approve: true },
      actions: {
        async create(text) {
          await flushIfMentions(text);
          const created = await sendJSON(commentsUrl(), 'POST', {
            author: getUserName(),
            author_kind: 'human',
            anchor: pinnedAnchor.quote || '',
            locator: {
              surface: appKind,
              quote: pinnedAnchor.quote || '',
              context: pinnedAnchor.context || '',
              page: pinnedAnchor.page || 0,
              cell_ref: pinnedAnchor.cellRef || '',
            },
            body: text,
          });
          clearAnchor();
          await loadComments();
          return created && created.id ? { id: created.id } : null;
        },
        async reply(threadId, text, replyTo) {
          await flushIfMentions(text);
          const payload = { author: getUserName(), author_kind: 'human', body: text };
          if (replyTo) {
            payload.reply_to_id = replyTo.id;
            payload.reply_to_author = replyTo.author;
            payload.reply_to_excerpt = replyTo.excerpt;
          }
          await sendJSON(commentsUrl('/' + encodeURIComponent(threadId) + '/replies'), 'POST', payload);
          await loadComments();
        },
        async setResolved(threadId, resolved) {
          await sendJSON(commentsUrl('/' + encodeURIComponent(threadId)), 'PATCH', { resolved, actor: getUserName() });
          await loadComments();
        },
        async remove(threadId, opt) {
          const keepalive = !!(opt && opt.keepalive);
          await sendJSON(commentsUrl('/' + encodeURIComponent(threadId)), 'DELETE', null, keepalive);
          if (!keepalive) await loadComments();
        },
        async approve(runId, approve) {
          await sendJSON('/api/v1/agent/approve', 'POST', { run_id: runId, approve });
          await loadComments();
        },
        jump(thread) {
          const loc = thread.raw.locator || {};
          jumpToQuoteInDocument(loc.quote || thread.raw.anchor);
        },
      },
    });

    async function resetAgentContext() {
      if (!fileId) return;
      await fetch('/api/v1/agent/reset', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ file_id: fileId }),
      }).catch(() => {});
      rail.toast(`已重置本文件的 ${agentName} 对话上下文`);
    }

    // Left-edge drag-resize (persisted in localStorage)
    pane.querySelector('.lo-pane-resizer').addEventListener('mousedown', (e) => {
      e.preventDefault();
      const startX = e.clientX;
      const startW = Math.min(paneWidth, maxPaneWidth());
      document.body.classList.add('lo-resizing');
      const onMove = (ev) => {
        paneWidth = Math.min(maxPaneWidth(), Math.max(280, Math.round(startW + (startX - ev.clientX))));
        document.documentElement.style.setProperty('--lo-pane-w', paneWidth + 'px');
      };
      const onUp = () => {
        document.body.classList.remove('lo-resizing');
        try { localStorage.setItem('agentlite_office_comments_width', String(paneWidth)); } catch (_) {}
        window.removeEventListener('mousemove', onMove);
        window.removeEventListener('mouseup', onUp);
      };
      window.addEventListener('mousemove', onMove);
      window.addEventListener('mouseup', onUp);
    });

    // Measure exact top/bottom dock offset in Docs so pane aligns flush beneath the Ribbon
    function syncDockGeometry() {
      if (appKind === 'docs') {
        const ribbon = document.querySelector('.ribbon, .ribbon-wrap, header');
        const statusBar = document.querySelector('.status-bar, .statusbar');
        const topPx = ribbon ? Math.max(76, Math.round(ribbon.getBoundingClientRect().bottom)) : 114;
        const bottomPx = statusBar ? Math.max(20, Math.round(statusBar.getBoundingClientRect().height)) : 24;
        document.documentElement.style.setProperty('--lo-pane-top', topPx + 'px');
        document.documentElement.style.setProperty('--lo-pane-bottom', bottomPx + 'px');
      } else {
        document.documentElement.style.setProperty('--lo-pane-top', '48px');
        document.documentElement.style.setProperty('--lo-pane-bottom', '0px');
      }
    }
    window.addEventListener('resize', syncDockGeometry);
    setTimeout(syncDockGeometry, 300);
    setTimeout(syncDockGeometry, 1200);

    function toggleLabelHtml(openCount) {
      return `<span class="lo-toggle-count"${openCount > 0 ? '' : ' hidden'}>${openCount}</span>`;
    }
    function syncToggleButtons(openCount) {
      const count = typeof openCount === 'number' ? openCount : rail.openCount();
      const ribbonBtn = document.getElementById('__lo_ribbon_cmt_btn__');
      if (ribbonBtn) {
        const lbl = ribbonBtn.querySelector('.lo-ribbon-cmt-label');
        if (lbl) lbl.textContent = count > 0 ? `评论 (${count})` : '评论';
        ribbonBtn.classList.toggle('on', paneOpen);
        ribbonBtn.setAttribute('aria-pressed', String(paneOpen));
      }
      const univBtn = document.getElementById('__lo_universal_cmt_btn__');
      if (univBtn) {
        univBtn.innerHTML = `${COMMENT_SVG}<span>评论</span>${toggleLabelHtml(count)}`;
        univBtn.classList.toggle('on', paneOpen);
        univBtn.setAttribute('aria-pressed', String(paneOpen));
      }
    }

    // `remember` is false when the pane opens as a side effect, so the stored preference stays the user's own choice.
    function setPaneOpen(open, anchorSnap, focusInput, remember) {
      paneOpen = !!open;
      if (remember !== false) railPref.set(paneOpen);
      syncDockGeometry();
      pane.classList.toggle('open', paneOpen);
      document.body.classList.toggle('lo-comments-open', paneOpen);
      if (anchorSnap && anchorSnap.quote) pinnedAnchor = { ...anchorSnap };
      syncToggleButtons();
      if (!paneOpen) return;
      rail.refreshAnchor();
      loadComments();
      if (focusInput) setTimeout(() => rail.focusComposer(), 40);
    }
    const togglePane = () => setPaneOpen(!paneOpen, null, !paneOpen);

    // 4. Mount top-right Office-native 「评论」 toggle button
    function mountTopRightCommentToggle() {
      if (appKind === 'docs') {
        const cluster = document.querySelector('.ribbon-mode-cluster');
        if (!cluster) return;
        // Dock the slim presence/share chip directly inside the top tab bar (left of mode cluster) so it NEVER covers paper balloons
        const chipEl = document.getElementById('__lanoffice_status_chip__');
        if (chipEl && !chipEl.classList.contains('in-ribbon')) {
          chipEl.classList.add('in-ribbon');
          cluster.insertBefore(chipEl, cluster.firstChild);
        }
        if (document.getElementById('__lo_ribbon_cmt_btn__')) return;
        const btn = document.createElement('button');
        btn.id = '__lo_ribbon_cmt_btn__';
        btn.type = 'button';
        btn.className = 'ribbon-mode-btn';
        btn.setAttribute('data-tip', '内部协作评论（支持 @' + agentName + '，不写入文档原件）');
        btn.innerHTML = `${COMMENT_SVG}<span class="ribbon-mode-text lo-ribbon-cmt-label">评论</span>`;
        btn.onclick = togglePane;
        // Insert right after .ribbon-mode-split ("显示批注") and before "编辑"
        const split = cluster.querySelector('.ribbon-mode-split');
        if (split && split.nextSibling) cluster.insertBefore(btn, split.nextSibling);
        else cluster.appendChild(btn);
        syncToggleButtons();
      } else if (!document.getElementById('__lo_universal_cmt_btn__')) {
        const btn = document.createElement('button');
        btn.id = '__lo_universal_cmt_btn__';
        btn.type = 'button';
        btn.onclick = togglePane;
        document.body.appendChild(btn);
        syncToggleButtons();
      }
    }

    // 5. Rewrite GenOffice Docs' floating selection trigger (.ai-ask-trigger) label to 「评论」
    function relabelFloatingTriggers() {
      document.querySelectorAll('button.ai-ask-trigger').forEach((btn) => {
        if (btn.dataset.loRelabeled === '1') return;
        btn.dataset.loRelabeled = '1';
        btn.innerHTML = `${COMMENT_SVG}<span>评论</span>`;
        btn.setAttribute('title', '针对所选内容添加评论');
      });
    }

    const domObserver = new MutationObserver(() => {
      mountTopRightCommentToggle();
      relabelFloatingTriggers();
    });
    domObserver.observe(document.documentElement, { childList: true, subtree: true });
    setTimeout(mountTopRightCommentToggle, 400);
    setTimeout(mountTopRightCommentToggle, 1400);

    const commentOnSelection = () => setPaneOpen(true, readSelectionSnapshot() || latestSelection, true, false);

    // Non-docs universal floating selection 「评论」 pill (PDF / Slides / Sheets)
    if (appKind !== 'docs') {
      const selFloatBtn = document.createElement('button');
      selFloatBtn.id = '__lo_sel_cmt_btn__';
      selFloatBtn.type = 'button';
      selFloatBtn.innerHTML = `${COMMENT_SVG}<span>评论</span>`;
      selFloatBtn.onmousedown = (e) => { e.preventDefault(); e.stopPropagation(); };
      selFloatBtn.onclick = (e) => {
        e.preventDefault();
        e.stopPropagation();
        selFloatBtn.style.display = 'none';
        commentOnSelection();
      };
      document.body.appendChild(selFloatBtn);

      document.addEventListener('mouseup', () => {
        setTimeout(() => {
          const snap = readSelectionSnapshot();
          if (!snap || snap.quote.length < 2) {
            selFloatBtn.style.display = 'none';
            return;
          }
          const sel = window.getSelection();
          if (!sel || sel.rangeCount === 0) return;
          const rect = sel.getRangeAt(0).getBoundingClientRect();
          if (rect.width < 4 && rect.height < 4) return;
          selFloatBtn.style.left = Math.min(window.innerWidth - 110, Math.max(12, rect.right - 20)) + 'px';
          selFloatBtn.style.top = Math.min(window.innerHeight - 48, rect.bottom + 8) + 'px';
          selFloatBtn.style.display = 'inline-flex';
        }, 30);
      });
    }

    // Intercept Docs floating .ai-ask-trigger & top Ribbon 「AI 处理批注」 / 「AI 总结修订」
    document.addEventListener('mousedown', (e) => {
      const trigger = e.target && e.target.closest ? e.target.closest('button.ai-ask-trigger') : null;
      if (trigger) {
        e.preventDefault();
        e.stopImmediatePropagation();
        commentOnSelection();
      }
    }, true);

    document.addEventListener('click', async (e) => {
      const btn = e.target && e.target.closest ? e.target.closest('button') : null;
      if (!btn || btn.closest('#__lanoffice_comments_pane__, #__lanoffice_status_chip__')) return;

      // 1) Floating selection pill 「评论」
      if (btn.classList.contains('ai-ask-trigger')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        commentOnSelection();
        return;
      }

      // 2) Top Review ribbon 「AI 处理批注」 or 「AI 总结修订」
      if (btn.classList.contains('rb-big')) {
        const tip = btn.getAttribute('data-tip') || '';
        const text = (btn.innerText || '').trim();
        let action = '';
        if (tip.includes('AI 逐条处理') || text.includes('AI 处理批注')) {
          action = 'process_comments';
        } else if (tip.includes('AI 通读') || text.includes('AI 总结修订')) {
          action = 'summarize_revisions';
        }
        if (action && fileId) {
          e.preventDefault();
          e.stopImmediatePropagation();
          if (window.__LANOFFICE_FLUSH_SAVE__) {
            await window.__LANOFFICE_FLUSH_SAVE__();
          }
          setPaneOpen(true, null, false, false);
          window.__LANOFFICE_TOAST__(`正在交由 ${agentName} 处理…`, false);
          try {
            const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/process-docx-comments`, {
              method: 'POST',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ action, author: getUserName() }),
            });
            const data = await res.json().catch(() => ({}));
            if (!res.ok) {
              window.__LANOFFICE_TOAST__(data.error || '无法发起批注处理', false);
            } else {
              await loadComments();
            }
          } catch (err) {
            window.__LANOFFICE_TOAST__('请求失败：' + String(err), false);
          }
        }
      }
    }, true);

    async function loadComments() {
      if (!fileId) { rail.setThreads([]); return; }
      const res = await fetch(commentsUrl(`?t=${Date.now()}`)).then(r => r.ok ? r.json() : null).catch(() => null);
      if (!res) return;
      if (typeof res.is_host === 'boolean') isHostViewer = res.is_host;
      if (Array.isArray(res.peers)) roomPeers = res.peers;
      comments = res.comments || [];
      rail.setThreads(LC.fromOffice(comments));
      // Belt-and-suspenders hot-reload check: if backend file_version advanced beyond local loaded version
      const localVer = typeof window.__LANOFFICE_LAST_SAVED_VER__ === 'function' ? window.__LANOFFICE_LAST_SAVED_VER__() : 0;
      if (res.file_version && localVer && res.file_version > localVer) {
        const isDirty = typeof window.__LANOFFICE_IS_DIRTY__ === 'function' && window.__LANOFFICE_IS_DIRTY__();
        if (!isDirty && typeof window.__LANOFFICE_RELOAD_INPLACE__ === 'function') {
          window.__LANOFFICE_RELOAD_INPLACE__();
        }
      }
    }
    window.__LANOFFICE_REFRESH_COMMENTS__ = loadComments;

    // Initial load (also feeds the toggle badge) + fallback refresh while any AI job is in flight
    if (railPref.get()) setPaneOpen(true, null, false, false);
    else loadComments();
    setInterval(() => {
      if (comments.some(c => c.ai_status === 'running')) loadComments();
    }, 2500);
  }

  // LAN presence overlay (cursors, live events). Re-mounted when the viewer renames.
  let collabHandle = null;
  function mountCollab(fileMeta) {
    if (!(fileMeta && fileMeta.room_id && window.AgentLiteCollab && window.AgentLiteCollab.mountCollabOverlay)) return;
    if (collabHandle && typeof collabHandle.destroy === 'function') {
      try { collabHandle.destroy(); } catch (_) {}
    }
    collabHandle = window.AgentLiteCollab.mountCollabOverlay({
      wsUrl: buildWSUrl(fileMeta.room_id),
      surface: appKind,
      onEvent: onCollabEvent,
    });
  }

  function onCollabEvent(ev) {
    if (!ev || !ev.kind) return;
    if (ev.kind === 'office_doc_updated') {
      const localVer = typeof window.__LANOFFICE_LAST_SAVED_VER__ === 'function' ? window.__LANOFFICE_LAST_SAVED_VER__() : 0;
      if (ev.count && localVer && ev.count <= localVer) return;
      const isDirty = typeof window.__LANOFFICE_IS_DIRTY__ === 'function' && window.__LANOFFICE_IS_DIRTY__();
      if (!isDirty && typeof window.__LANOFFICE_RELOAD_INPLACE__ === 'function') {
        window.__LANOFFICE_RELOAD_INPLACE__();
        window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(`${ev.actor_name || '协作成员'} 已更新文档 (v${ev.count || '?'})`, false);
      } else {
        window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(`${ev.actor_name || '协作成员'} 保存了新版 v${ev.count || '?'}`, true);
      }
    } else if (ev.kind === 'office_comment_added' || ev.kind === 'office_comment_updated') {
      window.__LANOFFICE_REFRESH_COMMENTS__ && window.__LANOFFICE_REFRESH_COMMENTS__();
      if (ev.kind === 'office_comment_added' && ev.actor_name !== getUserName()) {
        window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(`${ev.actor_name} 发表了新评论`, false);
      }
    } else if (ev.kind === 'agent_approval_needed') {
      window.__LANOFFICE_REFRESH_COMMENTS__ && window.__LANOFFICE_REFRESH_COMMENTS__();
      window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(ev.text || '评论区有待批准的 AI 请求', false);
    }
  }

  async function boot() {
    let fileMeta = null;
    let agentStatus = null;
    try {
      const [fm, as] = await Promise.all([
        fileId ? fetch(`/api/office/files/${encodeURIComponent(fileId)}`).then(r => r.ok ? r.json() : null).catch(() => null) : null,
        fetch(`/api/v1/agent/status?file_id=${encodeURIComponent(fileId)}`).then(r => r.ok ? r.json() : null).catch(() => null),
      ]);
      fileMeta = fm;
      agentStatus = as;
    } catch (_) {}

    const ready = () => {
      injectUI(fileMeta, agentStatus);
      startRealTimeAutoSave();

      mountCollab(fileMeta);
    };
    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', ready);
    else ready();
  }

  boot();
})();
