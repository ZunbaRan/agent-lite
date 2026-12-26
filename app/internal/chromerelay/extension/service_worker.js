// Agent Lite Relay: the background half. It holds one WebSocket to Agent Lite on
// 127.0.0.1 and runs its commands, only in tabs this extension opened.
'use strict';

const RECONNECT_ALARM = 'relay-reconnect';
const STALE_MS = 45000; // Agent Lite pings every 15 seconds
const LOAD_TIMEOUT_MS = 20000;

let socket = null;
let ready = false;
let lastMessageAt = 0;

class RelayError extends Error {
  constructor(code, message) {
    super(message);
    this.code = code;
  }
}

// ---------- stored state ----------

// The credential stays out of reach of content scripts.
chrome.storage.local.setAccessLevel?.({ accessLevel: 'TRUSTED_CONTEXTS' }).catch(() => {});

const getPairing = async () => (await chrome.storage.local.get('pairing')).pairing || null;

// storage.session is emptied when Chrome quits, just when tab IDs start over.
async function browserSession() {
  const { browserSession: id } = await chrome.storage.session.get('browserSession');
  if (id) return id;
  const fresh = crypto.randomUUID();
  await chrome.storage.session.set({ browserSession: fresh });
  return fresh;
}

// Reads and writes of the agent's tabs run one after another; interleaved
// updates would lose entries.
let agentQueue = Promise.resolve();
function withAgentTabs(fn) {
  const run = agentQueue.then(async () => {
    const { agent = { tabs: [], windowId: null } } = await chrome.storage.session.get('agent');
    const result = await fn(agent);
    await chrome.storage.session.set({ agent });
    return result;
  });
  agentQueue = run.catch(() => {});
  return run;
}

async function requireAgentTab(tabId) {
  const owned = await withAgentTabs((agent) => agent.tabs.includes(tabId));
  if (!owned) throw new RelayError('not_owned', `tab ${tabId} was not opened by Agent Lite`);
  try {
    return await chrome.tabs.get(tabId);
  } catch {
    throw new RelayError('no_tab', `tab ${tabId} is closed`);
  }
}

const isWebURL = (url) => /^https?:\/\//i.test(url || '');

// ---------- connection ----------

async function connect() {
  if (socket) return;
  const pairing = await getPairing();
  if (!pairing || socket) return;

  const ws = new WebSocket(`ws://127.0.0.1:${pairing.port}/relay/ws`);
  socket = ws;
  ready = false;
  lastMessageAt = Date.now();

  ws.onopen = async () => {
    const session = await browserSession();
    if (ws.readyState !== WebSocket.OPEN) return;
    ws.send(JSON.stringify({ type: 'auth', credential: pairing.credential, browser_session: session }));
  };
  ws.onmessage = (event) => {
    lastMessageAt = Date.now();
    let msg;
    try {
      msg = JSON.parse(event.data);
    } catch {
      return;
    }
    onMessage(ws, msg, pairing);
  };
  ws.onclose = () => {
    if (socket === ws) {
      socket = null;
      ready = false;
    }
  };
}

function disconnect() {
  const ws = socket;
  socket = null;
  ready = false;
  ws?.close();
}

async function onMessage(ws, msg, pairing) {
  switch (msg.type) {
    case 'ready':
      ready = true;
      break;
    case 'ping':
      send(ws, { type: 'pong' });
      break;
    case 'bye': {
      // Agent Lite dropped this pairing. Forget it, unless a newer one was made.
      const current = await getPairing();
      if (current?.credential === pairing.credential) await chrome.storage.local.remove('pairing');
      if (socket === ws) disconnect();
      break;
    }
    case 'cmd':
      try {
        const run = commands[msg.method];
        if (!run) throw new RelayError('unknown_method', `unknown method ${msg.method}`);
        const result = await run(msg.params || {});
        send(ws, { type: 'result', id: msg.id, ok: true, result: result ?? {} });
      } catch (err) {
        send(ws, {
          type: 'result',
          id: msg.id,
          ok: false,
          error: { code: err.code || 'failed', message: String(err.message || err).slice(0, 500) },
        });
      }
      break;
  }
}

function send(ws, msg) {
  if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg));
}

// Chrome may stop this worker at any time while the app is away; the alarm
// starts it again.
chrome.alarms.create(RECONNECT_ALARM, { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name !== RECONNECT_ALARM) return;
  if (socket && Date.now() - lastMessageAt > STALE_MS) disconnect();
  connect();
});
chrome.runtime.onStartup.addListener(connect);
chrome.runtime.onInstalled.addListener(connect);
connect();

// ---------- tabs ----------

function waitForLoad(tabId) {
  return new Promise((resolve) => {
    const finish = () => {
      clearTimeout(timer);
      chrome.tabs.onUpdated.removeListener(onUpdated);
      chrome.tabs.onRemoved.removeListener(onRemoved);
      resolve();
    };
    const onUpdated = (id, info) => id === tabId && info.status === 'complete' && finish();
    const onRemoved = (id) => id === tabId && finish();
    const timer = setTimeout(finish, LOAD_TIMEOUT_MS);
    chrome.tabs.onUpdated.addListener(onUpdated);
    chrome.tabs.onRemoved.addListener(onRemoved);
    chrome.tabs.get(tabId).then((tab) => tab.status === 'complete' && isWebURL(tab.url) && finish(), finish);
  });
}

const describeTab = (tab) => ({ tab_id: tab.id, url: tab.url || tab.pendingUrl || '', title: tab.title || '', status: tab.status });

chrome.tabs.onRemoved.addListener(async (tabId) => {
  const wasAgent = await withAgentTabs((agent) => {
    const had = agent.tabs.includes(tabId);
    agent.tabs = agent.tabs.filter((id) => id !== tabId);
    return had;
  });
  if (wasAgent) send(socket, { type: 'event', event: 'tab_closed', tab_id: tabId });
});

// Fires when a page opens a tab (a link or window.open), and not when the user
// presses Cmd+T, so the user's own new tabs are never claimed.
chrome.webNavigation.onCreatedNavigationTarget.addListener(async ({ sourceTabId, tabId }) => {
  const adopted = await withAgentTabs((agent) => {
    if (!agent.tabs.includes(sourceTabId) || agent.tabs.includes(tabId)) return false;
    agent.tabs.push(tabId);
    return true;
  });
  if (adopted) send(socket, { type: 'event', event: 'tab_opened', tab_id: tabId, opener_tab_id: sourceTabId });
});

// callPage runs one request in the page's content script, injecting it first
// when this document does not have it yet.
async function callPage(tabId, method, params) {
  const tab = await requireAgentTab(tabId);
  if (!isWebURL(tab.url)) throw new RelayError('bad_page', 'only http and https pages can be used');
  try {
    await chrome.scripting.executeScript({ target: { tabId }, files: ['content.js'] });
  } catch (err) {
    throw new RelayError('bad_page', `this page cannot be used: ${err.message}`);
  }
  let reply;
  try {
    reply = await chrome.tabs.sendMessage(tabId, { relay: 1, method, params }, { frameId: 0 });
  } catch {
    // The action navigated away before the page could answer.
    if (method === 'click' || method === 'type' || method === 'select') return { navigated: true };
    throw new RelayError('page_gone', 'the page went away; take a new snapshot');
  }
  if (!reply) throw new RelayError('page_gone', 'the page did not answer; take a new snapshot');
  if (reply.error) throw new RelayError(reply.error.code, reply.error.message);
  return reply.result;
}

const inPage = (method) => ({ tab_id: tabId, ...params }) => callPage(tabId, method, params);

const commands = {
  async tabs({ tab_ids: ids = [] }) {
    const tabs = [];
    for (const id of ids) {
      try {
        tabs.push(describeTab(await requireAgentTab(id)));
      } catch {
        // closed in the meantime
      }
    }
    return { tabs };
  },

  // Agent tabs live in a window of their own, so the user's tabs, groups and
  // focus stay as they are, and screenshots don't need the user's window.
  async open({ url }) {
    if (!isWebURL(url)) throw new RelayError('bad_url', 'only http and https URLs can be opened');
    const tabId = await withAgentTabs(async (agent) => {
      let tab = null;
      if (agent.windowId !== null) {
        try {
          tab = await chrome.tabs.create({ windowId: agent.windowId, url, active: true });
        } catch {
          agent.windowId = null; // the user closed it
        }
      }
      if (!tab) {
        const win = await chrome.windows.create({ url, focused: false, type: 'normal', width: 1280, height: 900 });
        agent.windowId = win.id;
        tab = win.tabs[0];
      }
      agent.tabs.push(tab.id);
      return tab.id;
    });
    await waitForLoad(tabId);
    return describeTab(await requireAgentTab(tabId));
  },

  async close({ tab_id: tabId }) {
    await requireAgentTab(tabId);
    await chrome.tabs.remove(tabId);
    return { closed: tabId };
  },

  async screenshot({ tab_id: tabId }) {
    let tab = await requireAgentTab(tabId);
    if (!isWebURL(tab.url)) throw new RelayError('bad_page', 'only http and https pages can be captured');
    if (!tab.active) {
      const agentWindow = await withAgentTabs((agent) => agent.windowId);
      if (tab.windowId !== agentWindow) {
        throw new RelayError('not_visible', 'this tab was moved to a window of the user and is not in front there');
      }
      await chrome.tabs.update(tabId, { active: true });
      await new Promise((r) => setTimeout(r, 250));
    }
    const data = await chrome.tabs.captureVisibleTab(tab.windowId, { format: 'jpeg', quality: 85 });
    // The capture is of the window, so make sure it still showed this tab.
    tab = await requireAgentTab(tabId);
    if (!tab.active) throw new RelayError('not_visible', 'another tab came to the front during the capture');
    return { url: tab.url, title: tab.title, mime: 'image/jpeg', data: data.slice(data.indexOf(',') + 1) };
  },

  probe: inPage('probe'),
  snapshot: inPage('snapshot'),
  click: inPage('click'),
  type: inPage('type'),
  select: inPage('select'),
  scroll: inPage('scroll'),
  upload: inPage('upload'),
};

// ---------- popup ----------

async function pair({ port, code }) {
  const n = Number(port);
  if (!Number.isInteger(n) || n < 1 || n > 65535) throw new Error('Enter the port shown in Agent Lite.');
  if (!/^\d{6}$/.test(code)) throw new Error('Enter the 6-digit code shown in Agent Lite.');
  let res;
  try {
    res = await fetch(`http://127.0.0.1:${n}/relay/pair`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code, extension_id: chrome.runtime.id }),
    });
  } catch {
    throw new Error('Agent Lite did not answer on that port.');
  }
  if (!res.ok) throw new Error((await res.text()).trim() || `Pairing failed (${res.status}).`);
  const { credential } = await res.json();
  await chrome.storage.local.set({ pairing: { port: n, credential } });
  disconnect();
  await connect();
}

const popupCalls = {
  pair,
  async status() {},
  async forget() {
    await chrome.storage.local.remove('pairing');
    disconnect();
  },
};

chrome.runtime.onMessage.addListener((msg, sender, reply) => {
  // Only the popup may ask; a content script has a tab.
  if (sender.id !== chrome.runtime.id || sender.tab || !Object.hasOwn(popupCalls, msg?.popup)) return false;
  (async () => {
    try {
      await popupCalls[msg.popup](msg);
      const pairing = await getPairing();
      if (pairing) await connect();
      reply({ paired: !!pairing, port: pairing?.port, connected: ready });
    } catch (err) {
      reply({ error: err.message });
    }
  })();
  return true;
});
