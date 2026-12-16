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
    project: {current: () => json('project/current')},
    ui: {
      openPage: page_id => json('ui/open-page', 'POST', {page_id}),
      openSurface: page_id => json('ui/open-surface', 'POST', {page_id})
    }
  };
  window.AgentLite = {...host, host};
})();`
