package gateway

// The host calls __AGENTLITE_BOOTSTRAP__ from OnDOMReady after checking
// the webview's current module URL. Never embed a bearer in the document.
const sdkJS = `(() => {
  'use strict';
  if (window.AgentLite) return;

  let token, resolveReady, rejectReady, settled = false;
  const ready = new Promise((resolve, reject) => {
    resolveReady = resolve;
    rejectReady = reject;
  });
  ready.catch(() => {}); // A page may never use the bridge.
  const timeout = setTimeout(() => {
    settled = true;
    delete window.__AGENTLITE_BOOTSTRAP__;
    rejectReady(new Error('AgentLite bootstrap timed out'));
  }, 5000);

  const listeners = new Map();
  function on(event, fn) {
    if (!listeners.has(event)) listeners.set(event, new Set());
    const set = listeners.get(event);
    set.add(fn);
    return () => set.delete(fn);
  }

  let themeVersion = 0;
  function applyTheme(theme) {
    if (!theme) return;
    themeVersion++;
    if (typeof theme.skin === 'string' && theme.skin) {
      document.documentElement.setAttribute('data-al-skin', theme.skin);
    }
    if (typeof theme.mode === 'string' && (theme.mode === 'dark' || theme.mode === 'light')) {
      document.documentElement.setAttribute('data-theme', theme.mode);
      document.documentElement.style.colorScheme = theme.mode;
    }
    const vars = theme.cssVars || theme.css_vars || theme.vars || theme.css || theme.colors || theme;
    for (const [key, value] of Object.entries(vars)) {
      if (typeof value !== 'string' && typeof value !== 'number') continue;
      const name = key.startsWith('--al-') ? key : '--al-' + key.replace(/_/g, '-');
      if (/^--al-[\w-]+$/.test(name)) document.documentElement.style.setProperty(name, String(value));
    }
  }

  window.__AGENTLITE_EMIT__ = (event, payload) => {
    if (['theme', 'themeChange', 'theme_changed', 'theme.change', 'theme.changed'].includes(event)) {
      applyTheme(payload);
      event = 'theme';
    }
    for (const fn of listeners.get(event) || []) fn(payload);
  };

  window.__AGENTLITE_BOOTSTRAP__ = (secret, initData = {}) => {
    if (settled) return;
    settled = true;
    delete window.__AGENTLITE_BOOTSTRAP__;
    clearTimeout(timeout);
    if (typeof secret !== 'string' || !secret) {
      rejectReady(new Error('Invalid AgentLite bootstrap'));
      return;
    }
    token = secret;
    applyTheme(initData?.theme);
    resolveReady(initData);
    if (!initData?.theme) host.theme().catch(() => {});
  };

  async function request(path, method = 'GET', body, signal) {
    await ready;
    const headers = {Authorization: 'Bearer ' + token};
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    const response = await fetch('/v1/' + path, {
      method, headers, signal, body: JSON.stringify(body), mode: 'same-origin',
      redirect: 'error', credentials: 'omit', cache: 'no-store'
    });
    if (!response.ok) {
      const {error} = await response.json();
      throw Object.assign(new Error(error.message), {code: error.code, status: response.status});
    }
    return response;
  }
  const json = async (...args) => (await request(...args)).json();

  async function* events(req, signal) {
    const response = await request('llm/chat', 'POST', {...req, stream: true}, signal);
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    try {
      for (;;) {
        const {done, value} = await reader.read();
        if (done) throw new Error('AgentLite stream ended before a terminal event');
        buffer += decoder.decode(value, {stream: true});
        let end;
        while ((end = buffer.indexOf('\n\n')) !== -1) {
          const frame = buffer.slice(0, end);
          buffer = buffer.slice(end + 2);
          const data = frame.split('\n').find(line => line.startsWith('data:'));
          if (!data) continue;
          const event = JSON.parse(data.slice(5));
          yield event;
          if (event.type === 'done' || event.type === 'error') return;
        }
      }
    } finally {
      await reader.cancel().catch(() => {});
      reader.releaseLock();
    }
  }

  // Callback mode starts immediately. The same request can be awaited or
  // iterated, and breaking a for-await loop closes the underlying reader.
  function stream(req, onEvent) {
    if (!onEvent) return events(req);
    const controller = new AbortController();
    const source = events(req, controller.signal);
    let queue, wake, ended = false, failure;
    const completion = (async () => {
      try {
        for await (const event of source) {
          queue?.push(event);
          wake?.();
          await onEvent(event);
        }
      } catch (err) {
        failure = err;
        throw err;
      } finally {
        ended = true;
        wake?.();
      }
    })();
    completion.catch(() => {});
    const iterator = (async function* () {
      // Callback-only consumers need no second copy of the event history.
      queue = [];
      try {
        while (!ended || queue.length) {
          if (queue.length) yield queue.shift();
          else await new Promise(resolve => { wake = resolve; });
        }
        if (failure) throw failure;
      } finally {
        queue = undefined;
        if (!ended) controller.abort();
      }
    })();
    iterator.then = completion.then.bind(completion);
    return iterator;
  }

  let collabScriptPromise = null;
  function ensureCollabRuntime() {
    if (window.AgentLiteCollab) return Promise.resolve(window.AgentLiteCollab);
    if (collabScriptPromise) return collabScriptPromise;
    collabScriptPromise = new Promise((resolve, reject) => {
      const s = document.createElement('script');
      s.src = '/_sdk/agentlite-collab.js';
      s.onload = () => resolve(window.AgentLiteCollab);
      s.onerror = () => reject(new Error('Failed to load agentlite-collab.js'));
      (document.head || document.documentElement).appendChild(s);
    });
    return collabScriptPromise;
  }

  function toBase64(bytes) {
    let bin = '';
    const u8 = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
    for (let i = 0; i < u8.length; i += 0x8000) {
      bin += String.fromCharCode.apply(null, u8.subarray(i, i + 0x8000));
    }
    return btoa(bin);
  }

  const keyPath = key => 'storage/kv/' + encodeURIComponent(key);
  const host = {
    ready, on,
    onThemeChange: fn => on('theme', fn),
    context: () => json('host/context'),
    async theme() {
      const version = themeVersion;
      const theme = await json('host/theme');
      if (version === themeVersion) applyTheme(theme);
      return theme;
    },
    llm: {
      capabilities: () => json('llm/capabilities'),
      chat: req => json('llm/chat', 'POST', {...req, stream: false}),
      stream,
      usage: () => json('llm/usage')
    },
    actions: {call: (name, payload = {}) => json('actions/' + encodeURIComponent(name), 'POST', payload)},
    storage: {
      async get(key) {
        const {value, found} = await json(keyPath(key));
        return found ? value : undefined;
      },
      set: (key, value) => json(keyPath(key), 'PUT', {value}),
      del: key => json(keyPath(key), 'DELETE'),
      list: async (prefix = '') => (await json('storage/kv?prefix=' + encodeURIComponent(prefix))).keys
    },
    blobs: {
      async put(data, contentType = 'application/octet-stream') {
        if (typeof Blob !== 'undefined' && data instanceof Blob) {
          const buf = await data.arrayBuffer();
          return json('storage/blobs', 'POST', {data_base64: toBase64(buf), content_type: data.type || contentType});
        }
        if (typeof data === 'string') {
          return json('storage/blobs', 'POST', {data_base64: data, content_type: contentType});
        }
        return json('storage/blobs', 'POST', {data_base64: toBase64(data), content_type: contentType});
      },
      list: async () => (await json('storage/blobs')).blobs,
      del: id => json('storage/blobs/' + encodeURIComponent(id), 'DELETE'),
    },
    agent: {
      wake: ({title = '', prompt, deliver = 'send', blobIds = []}) =>
        json('agent/wake', 'POST', {title, prompt, deliver, blob_ids: blobIds}),
      draft: (prompt, title = '') =>
        json('agent/wake', 'POST', {title, prompt, deliver: 'draft'}),
      reportActivity: (activity, roomId = '') =>
        json('agent/activity', 'POST', {room_id: roomId, activity}),
    },
    lan: {
      info: () => json('lan/info'),
      rooms: () => json('lan/rooms'),
      discover: () => json('lan/rooms/discover', 'POST', {}),
      openRoom: (opts = {}) => json('lan/rooms/open', 'POST', opts),
      closeRoom: roomId => json('lan/rooms/' + encodeURIComponent(roomId), 'DELETE'),
      async wsUrlForRoom(roomIdOrRemoteWsUrl, name = '') {
        const {ticket} = await json('lan/ws-ticket', 'POST', {name});
        const proto = location.protocol === 'https:' ? 'wss://' : 'ws://';
        if (/^wss?:\/\//i.test(roomIdOrRemoteWsUrl)) {
          return proto + location.host + '/v1/lan/ws/_remote?ticket=' + encodeURIComponent(ticket) + '&ws_url=' + encodeURIComponent(roomIdOrRemoteWsUrl);
        }
        return proto + location.host + '/v1/lan/ws/' + encodeURIComponent(roomIdOrRemoteWsUrl) + '?ticket=' + encodeURIComponent(ticket);
      },
      async createInterpolator(opts) {
        const rt = await ensureCollabRuntime();
        return rt.createInterpolator(opts);
      },
    },
    collab: {
      async mountOverlay(roomIdOrWsUrl, opts = {}) {
        const rt = await ensureCollabRuntime();
        let wsUrl = roomIdOrWsUrl;
        if (!/^wss?:\/\//i.test(wsUrl)) {
          wsUrl = await host.lan.wsUrlForRoom(roomIdOrWsUrl, opts.name || '');
        }
        return rt.mountCollabOverlay({...opts, wsUrl});
      },
      reportAgentActivity: (activity, roomId = '') =>
        json('agent/activity', 'POST', {room_id: roomId, activity}),
    },
    project: {current: () => json('project/current')},
    ui: {
      openPage: page_id => json('ui/open-page', 'POST', {page_id}),
      openSurface: page_id => json('ui/open-surface', 'POST', {page_id}),
      toast: message => json('ui/toast', 'POST', {message}),
      copyText: text => json('ui/clipboard', 'POST', {text}),
      openExternal: url => json('ui/open-external', 'POST', {url}),
    }
  };
  window.AgentLite = {...host, host};
})();`
