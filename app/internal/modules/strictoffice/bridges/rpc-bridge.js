// Browser RPC bridge for GenOffice Slides (window.slidesApi) & Sheets (window.desktopApi)
// Forwards stateful OOXML / Rust xlsx-sidecar calls to /api/office/rpc/:app/:method when office-bridge is running,
// and provides a clean status hint + one-click fallback to built-in pure-Go Artifacts Studio when offline.
(function () {
  'use strict';
  const appKind = window.__LANOFFICE_APP__ || 'slides';
  const params = new URLSearchParams(location.search);
  const fileId = params.get('doc') || '';
  const noopUnsub = () => () => {};

  async function rpcCall(method, args) {
    try {
      const res = await fetch(`/api/office/rpc/${encodeURIComponent(appKind)}/${encodeURIComponent(method)}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ fileId, args }),
      });
      if (!res.ok) return null;
      const data = await res.json();
      return data && 'result' in data ? data.result : data;
    } catch (_) {
      return null;
    }
  }

  const common = {
    getLanguage: async () => 'zh',
    getTheme: async () => 'light',
    getDocumentTheme: async () => 'follow',
    onThemeChanged: noopUnsub,
    onDocumentThemeChanged: noopUnsub,
    onLanguageChanged: noopUnsub,
    getAiPanelPrefs: async () => ({ open: false }),
    onAiPanelPrefsChanged: noopUnsub,
    getAiSettings: async () => ({}),
    aiGskStatus: async () => ({ loggedIn: false }),
    getUserDisplayName: async () => (typeof window.__LANOFFICE_USER__ === 'function' ? window.__LANOFFICE_USER__() : '局域网成员'),
    getAuthorName: async () => (typeof window.__LANOFFICE_USER__ === 'function' ? window.__LANOFFICE_USER__() : '局域网成员'),
    hasQueuedWorkbook: async () => false,
    isHeadlessExport: async () => false,
    skillsList: async () => [],
    kbList: async () => [],
    getRecentFiles: async () => [],
    reportCommandState: () => {},
  };

  const proxy = new Proxy(common, {
    get(target, prop) {
      if (prop in target) return target[prop];
      if (typeof prop === 'string' && prop.startsWith('on')) return noopUnsub;
      return (...args) => rpcCall(String(prop), args);
    },
  });

  if (appKind === 'slides' && !window.slidesApi) {
    window.slidesApi = proxy;
  }
  if (appKind === 'sheets' && !window.desktopApi) {
    window.desktopApi = proxy;
  }
})();
