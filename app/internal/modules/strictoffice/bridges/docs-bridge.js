// Pure-Browser window.desktop bridge for GenOffice Docs inside LanOffice (zero Electron)
// Includes real-time auto-save flush coordination and scroll-preserving in-place hot-reload.
(function () {
  'use strict';
  if (window.desktop) return;
  window.__LANOFFICE_APP__ = 'docs';

  const params = new URLSearchParams(location.search);
  const fileId = params.get('doc') || '';
  let pendingConsumed = false;
  let currentFileMeta = null;
  let lastSavedVersion = 0;
  let inflightSavePromise = null;
  const openDocxListeners = [];
  const noopUnsub = () => () => {};

  function getAuthor() {
    return (typeof window.__LANOFFICE_USER__ === 'function' ? window.__LANOFFICE_USER__() : (localStorage.getItem('agentlite_author') || localStorage.getItem('lanoffice_user_name'))) || '局域网作者';
  }

  async function resolveMeta(forceFresh) {
    if (currentFileMeta && !forceFresh) return currentFileMeta;
    if (fileId) {
      const r = await fetch(`/api/office/files/${encodeURIComponent(fileId)}?t=${Date.now()}`);
      if (r.ok) {
        currentFileMeta = await r.json();
        if (currentFileMeta && currentFileMeta.version > lastSavedVersion) {
          lastSavedVersion = currentFileMeta.version;
        }
        return currentFileMeta;
      }
    }
    return null;
  }

  function restoreScrollPosition(targetTop, targetLeft) {
    if (!(targetTop > 0 || targetLeft > 0)) return;
    let attempts = 0;
    const apply = () => {
      attempts++;
      const scroller = document.querySelector('main.editor-scroll');
      if (scroller && scroller.scrollHeight >= targetTop + 200) {
        scroller.scrollTop = targetTop;
        if (targetLeft > 0) scroller.scrollLeft = targetLeft;
        // Re-confirm once more after layout settles
        if (attempts < 18 && Math.abs(scroller.scrollTop - targetTop) > 12) {
          setTimeout(apply, 100);
        }
        return;
      }
      if (attempts < 35) {
        setTimeout(apply, 120);
      } else if (scroller) {
        scroller.scrollTop = targetTop;
      }
    };
    requestAnimationFrame(() => setTimeout(apply, 60));
  }

  // Restore scroll if we arrived via fallback full-page reload
  try {
    const saved = JSON.parse(sessionStorage.getItem('lanoffice_restore_scroll') || 'null');
    if (saved && saved.fileId === fileId && Date.now() - saved.ts < 15000) {
      sessionStorage.removeItem('lanoffice_restore_scroll');
      window.addEventListener('DOMContentLoaded', () => restoreScrollPosition(saved.scrollTop || 0, saved.scrollLeft || 0));
    }
  } catch (_) {}

  window.__LANOFFICE_LAST_SAVED_VER__ = () => lastSavedVersion;

  window.__LANOFFICE_IS_DIRTY__ = () => {
    const saveBtn = document.querySelector('button.qa-btn[aria-label*="保存"], button.qa-btn[data-tip*="保存"]');
    return Boolean(saveBtn && !saveBtn.disabled);
  };

  window.__LANOFFICE_FLUSH_SAVE__ = async () => {
    if (inflightSavePromise) {
      try { await inflightSavePromise; } catch (_) {}
    }
    const saveBtn = document.querySelector('button.qa-btn[aria-label*="保存"], button.qa-btn[data-tip*="保存"]');
    if (!saveBtn || saveBtn.disabled) return false;
    window.__LANOFFICE_SILENT_SAVE_NEXT__ = true;
    saveBtn.click();
    const start = Date.now();
    while (Date.now() - start < 3500) {
      if (inflightSavePromise) {
        try { await inflightSavePromise; } catch (_) {}
        return true;
      }
      if (saveBtn.disabled) return true;
      await new Promise((r) => setTimeout(r, 80));
    }
    return false;
  };

  let reloading = false;
  window.__LANOFFICE_RELOAD_INPLACE__ = async () => {
    if (!fileId || reloading) return false;
    reloading = true;
    try {
      const scroller = document.querySelector('main.editor-scroll');
      const prevTop = scroller ? scroller.scrollTop : 0;
      const prevLeft = scroller ? scroller.scrollLeft : 0;

      const meta = await resolveMeta(true);
      if (meta && openDocxListeners.length > 0) {
        const payload = {
          path: `/api/office/files/${meta.id}/raw`,
          name: meta.name,
          dataUrl: `/api/office/files/${meta.id}/raw?t=${Date.now()}`,
          hash: (meta.sha256 || ('lan-' + meta.id)) + '-v' + (meta.version || Date.now()),
        };
        try {
          for (const fn of openDocxListeners) {
            fn(payload);
          }
          restoreScrollPosition(prevTop, prevLeft);
          return true;
        } catch (_) {}
      }

      try {
        sessionStorage.setItem('lanoffice_restore_scroll', JSON.stringify({
          fileId,
          scrollTop: prevTop,
          scrollLeft: prevLeft,
          ts: Date.now(),
        }));
      } catch (_) {}
      location.reload();
      return true;
    } finally {
      setTimeout(() => { reloading = false; }, 1200);
    }
  };

  function triggerDownload(name, buf) {
    const blob = new Blob([buf], { type: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = name.endsWith('.docx') ? name : name + '.docx';
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 4000);
  }

  const base = {
    getLanguage: async () => 'zh',
    getTheme: async () => 'light',
    getDocumentTheme: async () => 'follow',
    onThemeChanged: noopUnsub,
    onDocumentThemeChanged: noopUnsub,
    getMeasurementUnit: async () => 'cm',
    setMeasurementUnit: async () => {},
    onMeasurementUnitChanged: noopUnsub,
    getAiPanelPrefs: async () => ({ open: false }),
    onAiPanelPrefsChanged: noopUnsub,
    getAuthorName: async () => getAuthor(),
    onAuthorNameChanged: noopUnsub,
    onOpenDocx: (cb) => {
      if (typeof cb === 'function') openDocxListeners.push(cb);
      return () => {
        const idx = openDocxListeners.indexOf(cb);
        if (idx >= 0) openDocxListeners.splice(idx, 1);
      };
    },
    consumePendingOpenDocx: async () => {
      if (pendingConsumed || !fileId) return null;
      pendingConsumed = true;
      const meta = await resolveMeta(false);
      if (!meta) return null;
      return {
        path: `/api/office/files/${meta.id}/raw`,
        name: meta.name,
        dataUrl: `/api/office/files/${meta.id}/raw?t=${Date.now()}`,
        hash: meta.sha256 || ('lan-' + meta.id),
      };
    },
    consumeNewBlankDoc: async () => !fileId,
    consumeAiDocContent: async () => null,
    consumeHeadlessExport: async () => null,
    headlessExportDone: () => {},
    saveDocx: async (_path, arrayBuffer, auto) => {
      if (!fileId) return { ok: false, error: 'no file id' };
      const silent = Boolean(auto || window.__LANOFFICE_SILENT_SAVE_NEXT__);
      window.__LANOFFICE_SILENT_SAVE_NEXT__ = false;
      const task = (async () => {
        try {
          if (typeof window.__LANOFFICE_SYNC_STATE__ === 'function') {
            window.__LANOFFICE_SYNC_STATE__('saving');
          }
          const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/raw`, {
            method: 'PUT',
            headers: {
              'Content-Type': 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
              'X-LanOffice-Author': encodeURIComponent(getAuthor()),
            },
            body: arrayBuffer,
          });
          if (!res.ok) return { ok: false, error: 'HTTP ' + res.status };
          const updated = await res.json();
          currentFileMeta = updated;
          if (updated && updated.version) {
            lastSavedVersion = updated.version;
          }
          if (typeof window.__LANOFFICE_SYNC_STATE__ === 'function') {
            window.__LANOFFICE_SYNC_STATE__('saved', updated.version);
          }
          if (!silent && window.__LANOFFICE_TOAST__) {
            window.__LANOFFICE_TOAST__(`已保存至工作区（v${updated.version}）`, false);
          }
          return { ok: true, path: `/api/office/files/${updated.id}/raw` };
        } catch (e) {
          if (typeof window.__LANOFFICE_SYNC_STATE__ === 'function') {
            window.__LANOFFICE_SYNC_STATE__('error');
          }
          return { ok: false, error: String(e) };
        }
      })();
      inflightSavePromise = task;
      try {
        return await task;
      } finally {
        if (inflightSavePromise === task) inflightSavePromise = null;
      }
    },
    saveDocxNew: async (defaultName, arrayBuffer) => {
      const name = defaultName || '新建文档.docx';
      const fd = new FormData();
      fd.append('file', new Blob([arrayBuffer]), name.endsWith('.docx') ? name : name + '.docx');
      fd.append('author', getAuthor());
      const res = await fetch('/api/office/files/upload', { method: 'POST', body: fd });
      if (!res.ok) return { ok: false, error: 'HTTP ' + res.status };
      const created = await res.json();
      history.replaceState(null, '', `/office/docs/?doc=${encodeURIComponent(created.id)}`);
      window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__('已保存到工作区：' + created.name, false);
      return { ok: true, path: `/api/office/files/${created.id}/raw` };
    },
    saveDocxAs: async (defaultName, arrayBuffer) => {
      triggerDownload(defaultName || (currentFileMeta && currentFileMeta.name) || 'document.docx', arrayBuffer);
      return { ok: true, path: defaultName || 'document.docx' };
    },
    writeRecoveryCopy: async () => ({ ok: true }),
    getRecentFiles: async () => [],
    getSystemLocale: async () => 'zh-CN',
    listTemplates: async () => [],
    listThemes: async () => [],
    listDocsTabs: async () => [],
    listPrinters: async () => [],
    keyCatalog: async () => [],
    getKeyOverrides: async () => ({}),
    skillsList: async () => [],
    kbList: async () => [],
    getAiSettings: async () => ({}),
    aiGskStatus: async () => ({ loggedIn: false }),
    fontMetrics: async () => null,
    fontAliases: async () => ({}),
    spellLanguages: async () => ({ enabled: false, languages: [] }),
    spellIsMisspelled: () => false,
    spellSuggestions: () => [],
    docPasswordIntentRevision: () => 0,
    armContextMenu: () => {},
    claimContextMenu: () => {},
    reportCloseCheck: () => {},
    reportCloseSaveResult: () => {},
    reportCommandState: () => {},
    reportMcpResult: () => {},
    signalMcpReady: () => {},
    offerLinkSource: () => {},
    setDocumentKeyOverrides: () => {},
    getPathForFile: (f) => (f && f.name) || '',
    exportHtml: async (name, html) => {
      const blob = new Blob([html], { type: 'text/html;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url; a.download = (name || 'document') + '.html'; a.click();
      return { ok: true };
    },
    exportMarkdown: async (name, md) => {
      const blob = new Blob([md], { type: 'text/markdown;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url; a.download = (name || 'document') + '.md'; a.click();
      return { ok: true };
    },
  };

  window.desktop = new Proxy(base, {
    get(target, prop) {
      if (prop in target) return target[prop];
      if (typeof prop === 'string' && prop.startsWith('on')) return noopUnsub;
      return async () => null;
    },
  });
})();
