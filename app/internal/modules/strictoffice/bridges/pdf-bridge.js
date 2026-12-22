// Pure-Browser window.pdfApi bridge for GenOffice PDF inside LanOffice (zero Electron)
(function () {
  'use strict';
  if (window.pdfApi) return;
  window.__LANOFFICE_APP__ = 'pdf';

  const params = new URLSearchParams(location.search);
  const fileId = params.get('doc') || '';
  let pendingConsumed = false;
  let cachedBytes = null;
  let cachedMtime = Date.now();
  let lastSavedVersion = 0;
  const noopUnsub = () => () => {};

  function getAuthor() {
    return (typeof window.__LANOFFICE_USER__ === 'function' ? window.__LANOFFICE_USER__() : (localStorage.getItem('agentlite_author') || localStorage.getItem('lanoffice_user_name'))) || '局域网成员';
  }

  async function ensureBytes() {
    if (cachedBytes) return cachedBytes;
    if (!fileId) return new Uint8Array(0);
    const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/raw?t=${Date.now()}`);
    if (!res.ok) throw new Error('HTTP ' + res.status);
    const verHdr = Number(res.headers.get('X-LanOffice-Version') || '0');
    if (verHdr > lastSavedVersion) lastSavedVersion = verHdr;
    cachedBytes = new Uint8Array(await res.arrayBuffer());
    cachedMtime = Date.now();
    return cachedBytes;
  }

  window.__LANOFFICE_LAST_SAVED_VER__ = () => lastSavedVersion;
  window.__LANOFFICE_IS_DIRTY__ = () => false;
  window.__LANOFFICE_FLUSH_SAVE__ = async () => false;
  window.__LANOFFICE_RELOAD_INPLACE__ = async () => {
    const scroller = document.querySelector('.pdf-scroll, .pdf-viewport, main');
    const prevTop = scroller ? scroller.scrollTop : 0;
    try {
      sessionStorage.setItem('lanoffice_pdf_scroll', JSON.stringify({ fileId, scrollTop: prevTop, ts: Date.now() }));
    } catch (_) {}
    location.reload();
    return true;
  };

  try {
    const saved = JSON.parse(sessionStorage.getItem('lanoffice_pdf_scroll') || 'null');
    if (saved && saved.fileId === fileId && Date.now() - saved.ts < 15000 && saved.scrollTop > 0) {
      sessionStorage.removeItem('lanoffice_pdf_scroll');
      let tries = 0;
      const restore = () => {
        tries++;
        const scroller = document.querySelector('.pdf-scroll, .pdf-viewport, main');
        if (scroller && scroller.scrollHeight >= saved.scrollTop + 200) {
          scroller.scrollTop = saved.scrollTop;
          return;
        }
        if (tries < 30) setTimeout(restore, 150);
      };
      window.addEventListener('DOMContentLoaded', () => setTimeout(restore, 200));
    }
  } catch (_) {}

  const base = {
    getLanguage: async () => 'zh',
    getTheme: async () => 'light',
    onThemeChanged: noopUnsub,
    onLanguageChanged: noopUnsub,
    getAiPanelPrefs: async () => ({ open: false }),
    onAiPanelPrefsChanged: noopUnsub,
    getAuthorName: async () => getAuthor(),
    getUsername: async () => getAuthor(),
    onAuthorNameChanged: noopUnsub,
    onUsernameChanged: noopUnsub,
    listStaticFormFills: async () => [],
    listPageImages: async () => [],
    listSignatures: async () => [],
    listStamps: async () => [],
    listRecentFiles: async () => [],
    getRecentFiles: async () => [],
    consumePending: async () => {
      if (pendingConsumed || !fileId) return null;
      pendingConsumed = true;
      const meta = await fetch(`/api/office/files/${encodeURIComponent(fileId)}`).then(r => r.ok ? r.json() : null).catch(() => null);
      if (meta && meta.version > lastSavedVersion) lastSavedVersion = meta.version;
      return meta ? meta.name : `${fileId}.pdf`;
    },
    readFile: async () => {
      const u8 = await ensureBytes();
      return u8.buffer.slice(u8.byteOffset, u8.byteOffset + u8.byteLength);
    },
    readFileChunk: async (_path, start, end) => {
      const u8 = await ensureBytes();
      const s = Math.max(0, start || 0);
      const e = Math.min(u8.byteLength, end || u8.byteLength);
      return { data: u8.slice(s, e), fileSize: u8.byteLength, mtimeMs: cachedMtime };
    },
    fileHasXfaMarker: async () => false,
    checkPdfPassword: async () => ({
      ok: true,
      neededPassword: false,
      unlockedAs: 'owner',
      permissions: { print: true, modify: true, copy: true, annotate: true, fillForms: true, assemble: true },
    }),
    getAiSettings: async () => ({}),
    aiGskStatus: async () => ({ loggedIn: false }),
    skillsList: async () => [],
    listSavedSignatures: async () => [],
    listCertificates: async () => [],
    getDefaultZoom: async () => 'width',
    setDirty: () => {},
    reportCommandState: () => {},
    save: async (req) => {
      if (!fileId || !req) return { ok: false, error: 'no file' };
      if (req.bytes) {
        const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/raw`, {
          method: 'PUT',
          headers: { 'Content-Type': 'application/pdf', 'X-LanOffice-Author': encodeURIComponent(getAuthor()) },
          body: req.bytes,
        });
        if (res.ok) {
          const updated = await res.json().catch(() => null);
          if (updated && updated.version) lastSavedVersion = updated.version;
          cachedBytes = new Uint8Array(req.bytes);
          window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__('PDF 已保存到局域网工作区', false);
          return { ok: true };
        }
      }
      return { ok: false, error: 'unsupported browser pdf save payload' };
    },
  };

  window.pdfApi = new Proxy(base, {
    get(target, prop) {
      if (prop in target) return target[prop];
      if (typeof prop === 'string' && prop.startsWith('on')) return noopUnsub;
      if (typeof prop === 'string' && /^list[A-Z]/.test(prop)) return async () => [];
      return async () => null;
    },
  });
})();
