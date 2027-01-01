package appbuilder

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

//go:embed embedded_runtime/*.mjs embedded_runtime/*.mjs.gz
var embeddedCoreRuntimeFS embed.FS

var embeddedGzipCache sync.Map

// KnownOfflinePackages maps canonical bare ESM import specifiers to their
// served file names under `/_runtime/<file>`.
var KnownOfflinePackages = map[string]string{
	"react":                 "react.mjs",
	"react/jsx-runtime":     "react-jsx-runtime.mjs",
	"react/jsx-dev-runtime": "react-jsx-runtime.mjs",
	"react-dom":             "react-dom.mjs",
	"react-dom/client":      "react-dom-client.mjs",
	"twind":                 "twind.mjs",
	"@twind/core":           "twind.mjs",
	"lucide-react":          "lucide-react.mjs",
	"lucide":                "lucide-react.mjs",
	"recharts":              "recharts.mjs",
	"d3":                    "d3.mjs",
	"three":                 "three.mjs",
	"mermaid":               "mermaid.mjs",
	"@builder/sdk":          "builder-sdk.mjs",
	"agentlite/builder":     "builder-sdk.mjs",
}

// ResolveBuilderDist locates an installed extended offline vendor bundle directory
// (`recharts.mjs`, `three.mjs`, `d3.mjs`, `mermaid.mjs`, `lucide-react.mjs`)
// across explicit candidates, AGENTLITE_BUILDER_DIST, ~/.agent_lite/builder-dist,
// and ~/.lanoffice/builder-dist.
func ResolveBuilderDist(candidates ...string) string {
	var check []string
	for _, c := range candidates {
		c = strings.TrimSpace(c)
		if c != "" {
			check = append(check, c, filepath.Join(c, "web", "builder-dist"), filepath.Join(c, "builder-dist"))
		}
	}
	if env := strings.TrimSpace(os.Getenv("AGENTLITE_BUILDER_DIST")); env != "" {
		check = append(check, env)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		check = append(check,
			filepath.Join(home, ".agent_lite", "builder-dist"),
			filepath.Join(home, ".lanoffice", "builder-dist"),
		)
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		exeDir := filepath.Dir(exe)
		check = append(check,
			filepath.Join(exeDir, "builder-dist"),
			filepath.Join(exeDir, "..", "Resources", "builder-dist"),
		)
	}
	for _, dir := range check {
		for _, probe := range []string{"three.mjs", "d3.mjs", "mermaid.mjs", "recharts.mjs"} {
			if st, err := os.Stat(filepath.Join(dir, probe)); err == nil && !st.IsDir() {
				return dir
			}
		}
	}
	return ""
}

// ReadRuntimeAsset resolves `/_runtime/<fileName>` from either the synthesized
// SDK module, the external `builder-dist` directory, or the embedded core +
// gzip-compressed vendor runtime FS (`react`, `twind`, `lucide-react`, `recharts`).
func ReadRuntimeAsset(distDir, fileName string) ([]byte, bool) {
	clean := filepath.Base(strings.TrimSpace(fileName))
	if clean == "" || clean == "." || clean == ".." || !strings.HasSuffix(clean, ".mjs") {
		return nil, false
	}
	if clean == "builder-sdk.mjs" {
		return []byte(builderSDKModuleJS), true
	}
	// Prefer external builder-dist if present (allows hot-updating vendor packs without recompiling Go).
	if strings.TrimSpace(distDir) != "" {
		if raw, err := os.ReadFile(filepath.Join(distDir, clean)); err == nil && len(raw) > 0 {
			return raw, true
		}
	}
	// Fall back to embedded uncompressed core runtime (`react`, `react-dom`, `react-jsx-runtime`, `twind`).
	if raw, err := embeddedCoreRuntimeFS.ReadFile("embedded_runtime/" + clean); err == nil && len(raw) > 0 {
		return raw, true
	}
	// Check embedded gzip-compressed vendor runtime (`lucide-react.mjs.gz`, `recharts.mjs.gz`).
	if cached, ok := embeddedGzipCache.Load(clean); ok {
		if b, ok := cached.([]byte); ok && len(b) > 0 {
			return b, true
		}
	}
	if gzRaw, err := embeddedCoreRuntimeFS.ReadFile("embedded_runtime/" + clean + ".gz"); err == nil && len(gzRaw) > 0 {
		zr, zerr := gzip.NewReader(bytes.NewReader(gzRaw))
		if zerr == nil {
			raw, rerr := io.ReadAll(zr)
			_ = zr.Close()
			if rerr == nil && len(raw) > 0 {
				embeddedGzipCache.Store(clean, raw)
				return raw, true
			}
		}
	}
	return nil, false
}

// RuntimeAvailability reports which offline packages are currently backed by real ESM bytes.
func RuntimeAvailability(distDir string) map[string]bool {
	out := make(map[string]bool, len(KnownOfflinePackages))
	for spec, file := range KnownOfflinePackages {
		_, ok := ReadRuntimeAsset(distDir, file)
		out[spec] = ok
	}
	return out
}

// BuildImportMapJSON generates the `<script type="importmap">` JSON payload for a hosted app.
func BuildImportMapJSON(runtimeBase string) string {
	base := strings.TrimRight(strings.TrimSpace(runtimeBase), "/")
	if base == "" {
		base = "/_runtime"
	}
	imports := make(map[string]string, len(KnownOfflinePackages))
	for spec, file := range KnownOfflinePackages {
		imports[spec] = base + "/" + file
	}
	payload := map[string]any{"imports": imports}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

// builderSDKModuleJS is served at `/_runtime/builder-sdk.mjs` and also mounted
// on `window.Builder` (plus safe `window.AgentLite` subset aliases) inside the
// restricted-app iframe. It exposes the 5 stable primitives:
//   1. db      (query, get, add, set, update, delete, writeBatch, runTransaction, FieldValue, onSnapshot)
//   2. storage (get, set, del, list — scoped KV)
//   3. blobs   (upload, url, list, del — FormData & binary assets)
//   4. embed   (render — controlled sub-Artifact bidirectional mount)
//   5. ui      (requestAgent, reportError, toast, theme, onThemeChange, proposeSchedule)
const builderSDKModuleJS = `
const cfg = window.__BUILDER_BOOTSTRAP__ || {};
const apiBase = cfg.apiBase || "";
const appToken = cfg.token || "";

async function apiFetch(path, opts = {}) {
  const headers = Object.assign({ "X-Builder-Token": appToken }, opts.headers || {});
  if (opts.json !== undefined) {
    headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(opts.json);
  }
  const res = await fetch(apiBase + path, Object.assign({}, opts, { headers }));
  const ct = res.headers.get("content-type") || "";
  const isJSON = ct.includes("application/json");
  const body = isJSON ? await res.json().catch(() => ({})) : await res.text();
  if (!res.ok) {
    const err = new Error((body && body.error) || ("HTTP " + res.status));
    err.status = res.status;
    err.code = body && body.code;
    err.details = body;
    throw err;
  }
  return body;
}

export const FieldValue = Object.freeze({
  increment: (by = 1) => ({ $op: "increment", by: Number(by) }),
  serverTimestamp: () => ({ $op: "serverTimestamp" }),
  arrayUnion: (...values) => ({ $op: "arrayUnion", values }),
  arrayRemove: (...values) => ({ $op: "arrayRemove", values }),
  deleteField: () => ({ $op: "deleteField" }),
});

let sharedSSE = null;
let sseListeners = new Set();
let sseReconnectHandlers = new Set();
let lastSeq = 0;
const rootSessionId = cfg.rootSession || (Math.random().toString(36).slice(2) + Date.now().toString(36));

function broadcastSSEToChildFrames(payload) {
  const frames = document.querySelectorAll("iframe");
  for (const fr of frames) {
    try {
      if (fr.contentWindow) fr.contentWindow.postMessage(payload, "*");
    } catch (_) {}
  }
}

function dispatchIncomingSSEChange(data) {
  if (!data || typeof data !== "object") return;
  if (data.seq && data.seq > lastSeq) lastSeq = data.seq;
  if (cfg.dataSpaceId && data.data_space_id && data.data_space_id !== cfg.dataSpaceId) {
    // Belongs to a sibling or child DataSpace: forward down without triggering unrelated local queries.
    broadcastSSEToChildFrames({ __builder_sse_event: data });
    return;
  }
  for (const fn of Array.from(sseListeners)) {
    try { fn(data); } catch (_) {}
  }
  broadcastSSEToChildFrames({ __builder_sse_event: data });
}

function refreshAllSSEListeners() {
  for (const fn of Array.from(sseReconnectHandlers)) {
    try { fn(); } catch (_) {}
  }
  broadcastSSEToChildFrames({ __builder_sse_reconnect: true });
}

// Child embed frames NEVER open their own HTTP/1.1 EventSource (preventing the 6-connection-per-origin browser deadlock);
// they receive multiplexed change events from the top-level frame over postMessage and forward down recursively.
window.addEventListener("message", (ev) => {
  const d = ev && ev.data;
  if (!d || typeof d !== "object") return;
  if (d.__builder_sse_event) {
    dispatchIncomingSSEChange(d.__builder_sse_event);
  } else if (d.__builder_sse_reconnect) {
    refreshAllSSEListeners();
  }
});

function closeSSE() {
  if (sharedSSE) {
    try { sharedSSE.close(); } catch (_) {}
    sharedSSE = null;
  }
}

function ensureSSE() {
  if (cfg.isEmbed) return; // Multiplexed by top-level frame!
  if (typeof document !== "undefined" && document.hidden) return;
  if (sharedSSE || !apiBase) return;
  const url = apiBase + "/db/stream?token=" + encodeURIComponent(appToken) + "&since=" + lastSeq;
  const es = new EventSource(url);
  sharedSSE = es;
  let openedOnce = false;
  es.onopen = () => {
    if (openedOnce) {
      refreshAllSSEListeners();
    }
    openedOnce = true;
  };
  es.addEventListener("change", (ev) => {
    try {
      const data = JSON.parse(ev.data || "{}");
      dispatchIncomingSSEChange(data);
    } catch (_) {}
  });
  es.onerror = () => {
    // EventSource auto-reconnects natively; onopen refreshes listeners so zero missed updates.
  };
}

if (typeof document !== "undefined" && !cfg.isEmbed) {
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      closeSSE();
    } else if (sseListeners.size > 0) {
      ensureSSE();
      refreshAllSSEListeners();
    }
  });
}

function attachDocHelpers(row) {
  if (row && typeof row === "object" && !Array.isArray(row) && !Object.prototype.hasOwnProperty.call(row, "data")) {
    const cloneData = () => {
      const copy = {};
      for (const k of Object.keys(row)) copy[k] = row[k];
      return copy;
    };
    Object.defineProperties(row, {
      data: { value: cloneData, enumerable: false, configurable: true },
      exists: { value: true, enumerable: false, configurable: true },
    });
  }
  return row;
}

function attachSnapshotProps(rows) {
  if (Array.isArray(rows)) {
    for (let i = 0; i < rows.length; i++) attachDocHelpers(rows[i]);
    if (!Object.prototype.hasOwnProperty.call(rows, "docs")) {
      Object.defineProperties(rows, {
        docs: { value: rows, enumerable: false, configurable: true },
        size: { value: rows.length, enumerable: false, configurable: true },
        empty: { value: rows.length === 0, enumerable: false, configurable: true },
      });
    }
  }
  return rows;
}

function createCollectionRef(colName, baseState = {}) {
  const state = {
    where: Array.isArray(baseState.where) ? baseState.where.slice() : [],
    filter: Object.assign({}, baseState.filter || {}),
    orderBy: baseState.orderBy || "",
    direction: baseState.direction || "",
    limit: baseState.limit || 0,
    offset: baseState.offset || 0,
  };
  const toQueryOpts = (extra = {}) => {
    const out = {};
    if (state.where.length) out.where = state.where.slice();
    if (Object.keys(state.filter).length) out.filter = Object.assign({}, state.filter);
    if (state.orderBy) out.orderBy = state.orderBy;
    if (state.direction) out.direction = state.direction;
    if (state.limit > 0) out.limit = state.limit;
    if (state.offset > 0) out.offset = state.offset;
    return Object.assign(out, extra || {});
  };
  return {
    name: colName,
    where(fieldOrClauses, op, value) {
      const next = Array.isArray(state.where) ? state.where.slice() : [];
      const nextFilter = Object.assign({}, state.filter);
      if (Array.isArray(fieldOrClauses)) {
        next.push(...fieldOrClauses);
      } else if (fieldOrClauses && typeof fieldOrClauses === "object") {
        Object.assign(nextFilter, fieldOrClauses);
      } else if (typeof fieldOrClauses === "string") {
        next.push({ field: fieldOrClauses, op: op || "==", value });
      }
      return createCollectionRef(colName, { ...state, where: next, filter: nextFilter });
    },
    filter(filterMap) {
      return createCollectionRef(colName, { ...state, filter: Object.assign({}, state.filter, filterMap || {}) });
    },
    orderBy(field, direction = "") {
      return createCollectionRef(colName, { ...state, orderBy: String(field || ""), direction: String(direction || "") });
    },
    limit(n) {
      return createCollectionRef(colName, { ...state, limit: Number(n) || 0 });
    },
    offset(n) {
      return createCollectionRef(colName, { ...state, offset: Number(n) || 0 });
    },
    query(extraOpts = {}) {
      return db.query(colName, toQueryOpts(extraOpts));
    },
    list(extraOpts = {}) {
      return db.query(colName, toQueryOpts(extraOpts));
    },
    get(idOrOpts) {
      if (typeof idOrOpts === "string" && idOrOpts.trim() !== "") {
        return db.get(colName, idOrOpts);
      }
      return db.query(colName, toQueryOpts(idOrOpts || {}));
    },
    add(data) {
      return db.add(colName, data);
    },
    create(data) {
      return db.add(colName, data);
    },
    set(id, data, opts = { merge: false }) {
      return db.set(colName, id, data, opts);
    },
    update(id, patch) {
      return db.update(colName, id, patch);
    },
    delete(id) {
      return db.delete(colName, id);
    },
    del(id) {
      return db.delete(colName, id);
    },
    doc(id) {
      return {
        id,
        get: () => db.get(colName, id),
        set: (data, opts = { merge: false }) => db.set(colName, id, data, opts),
        update: (patch) => db.update(colName, id, patch),
        delete: () => db.delete(colName, id),
      };
    },
    onSnapshot(queryOrCb, maybeCb) {
      if (typeof queryOrCb === "function") {
        return db.onSnapshot(colName, toQueryOpts(), queryOrCb);
      }
      return db.onSnapshot(colName, toQueryOpts(queryOrCb || {}), maybeCb);
    },
  };
}

export const db = {
  FieldValue,
  collection(name) {
    return createCollectionRef(String(name || ""));
  },
  async query(collection, queryOpts = {}) {
    const res = await apiFetch("/db/query", { method: "POST", json: { collection, ...queryOpts } });
    return attachSnapshotProps(res.records || []);
  },
  async list(collection, queryOpts = {}) {
    return db.query(collection, queryOpts);
  },
  async get(collection, id) {
    const res = await apiFetch("/db/get?collection=" + encodeURIComponent(collection) + "&id=" + encodeURIComponent(id));
    return res.found ? attachDocHelpers(res.record) : null;
  },
  async add(collection, data) {
    const res = await apiFetch("/db/write", {
      method: "POST",
      json: { ops: [{ op: "create", collection, data }] },
    });
    return attachDocHelpers((res.results && res.results[0]) || null);
  },
  async create(collection, data) {
    return db.add(collection, data);
  },
  async set(collection, id, data, opts = { merge: false }) {
    const res = await apiFetch("/db/write", {
      method: "POST",
      json: { ops: [{ op: opts && opts.merge ? "update" : "set", collection, id, data }] },
    });
    return attachDocHelpers((res.results && res.results[0]) || null);
  },
  async update(collection, id, patch) {
    const res = await apiFetch("/db/write", {
      method: "POST",
      json: { ops: [{ op: "update", collection, id, data: patch }] },
    });
    return attachDocHelpers((res.results && res.results[0]) || null);
  },
  async delete(collection, id) {
    await apiFetch("/db/write", {
      method: "POST",
      json: { ops: [{ op: "delete", collection, id }] },
    });
    return true;
  },
  writeBatch() {
    const ops = [];
    return {
      create(collection, data) { ops.push({ op: "create", collection, data }); return this; },
      set(collection, id, data, opts) { ops.push({ op: opts && opts.merge ? "update" : "set", collection, id, data }); return this; },
      update(collection, id, patch) { ops.push({ op: "update", collection, id, data: patch }); return this; },
      delete(collection, id) { ops.push({ op: "delete", collection, id }); return this; },
      kvSet(key, value) { ops.push({ op: "kv_set", key, value }); return this; },
      kvDelete(key) { ops.push({ op: "kv_delete", key }); return this; },
      async commit() {
        if (ops.length === 0) return { results: [] };
        return apiFetch("/db/write", { method: "POST", json: { ops } });
      },
    };
  },
  async runTransaction(updateFn, opts = { maxAttempts: 4 }) {
    const maxAttempts = (opts && opts.maxAttempts) || 4;
    for (let attempt = 1; attempt <= maxAttempts; attempt++) {
      const readSet = [];
      const ops = [];
      const tx = {
        async get(collection, id) {
          const res = await apiFetch("/db/get?collection=" + encodeURIComponent(collection) + "&id=" + encodeURIComponent(id));
          readSet.push({ kind: "record", collection, id, etag: res.etag || "" });
          return res.found ? res.record : null;
        },
        async kvGet(key) {
          const res = await apiFetch("/kv/get?key=" + encodeURIComponent(key));
          readSet.push({ kind: "kv", key, etag: res.etag || "" });
          return res.found ? res.value : undefined;
        },
        create(collection, data) { ops.push({ op: "create", collection, data }); return tx; },
        set(collection, id, data, sOpts) { ops.push({ op: sOpts && sOpts.merge ? "update" : "set", collection, id, data }); return tx; },
        update(collection, id, patch) { ops.push({ op: "update", collection, id, data: patch }); return tx; },
        delete(collection, id) { ops.push({ op: "delete", collection, id }); return tx; },
        kvSet(key, value) { ops.push({ op: "kv_set", key, value }); return tx; },
        kvDelete(key) { ops.push({ op: "kv_delete", key }); return tx; },
      };
      const retVal = await updateFn(tx);
      try {
        await apiFetch("/db/tx", { method: "POST", json: { read_set: readSet, ops } });
        return retVal;
      } catch (err) {
        if ((err.status === 409 || err.code === "TX_CONFLICT") && attempt < maxAttempts) {
          await new Promise((r) => setTimeout(r, 15 * attempt + Math.random() * 25));
          continue;
        }
        throw err;
      }
    }
    throw new Error("Transaction failed after maximum conflict retries");
  },
  onSnapshot(collection, queryOrCb, maybeCb) {
    const queryOpts = typeof queryOrCb === "function" ? {} : (queryOrCb || {});
    const cb = typeof queryOrCb === "function" ? queryOrCb : maybeCb;
    if (typeof cb !== "function") throw new Error("onSnapshot requires a callback function");
    let active = true;
    const refresh = async () => {
      if (!active) return;
      try {
        const rows = await db.query(collection, queryOpts);
        if (active) cb(rows);
      } catch (e) {
        console.error("[Builder.db.onSnapshot]", e);
      }
    };
    refresh();
    ensureSSE();
    sseReconnectHandlers.add(refresh);
    const listener = (ev) => {
      if (!ev || !ev.collections || ev.collections.includes(collection) || ev.collections.includes("*")) {
        refresh();
      }
    };
    sseListeners.add(listener);
    return () => {
      active = false;
      sseListeners.delete(listener);
      sseReconnectHandlers.delete(refresh);
    };
  },
};

export const storage = {
  async get(key) {
    const res = await apiFetch("/kv/get?key=" + encodeURIComponent(key));
    return res.found ? res.value : null;
  },
  async set(key, value) {
    await apiFetch("/kv/set", { method: "POST", json: { key, value } });
    return true;
  },
  async del(key) {
    await apiFetch("/kv/delete", { method: "POST", json: { key } });
    return true;
  },
  async list(prefix = "") {
    const res = await apiFetch("/kv/list?prefix=" + encodeURIComponent(prefix));
    return res.keys || [];
  },
  onSnapshot(keyPrefix, cb) {
    let active = true;
    const refresh = async () => {
      if (!active) return;
      const keys = await storage.list(keyPrefix || "");
      if (active) cb(keys);
    };
    refresh();
    ensureSSE();
    sseReconnectHandlers.add(refresh);
    const listener = (ev) => {
      if (!ev || ev.kv_changed) refresh();
    };
    sseListeners.add(listener);
    return () => {
      active = false;
      sseListeners.delete(listener);
      sseReconnectHandlers.delete(refresh);
    };
  },
};

export const blobs = {
  async upload(fileOrBlob, filename = "upload.bin") {
    const fd = new FormData();
    if (fileOrBlob instanceof File) {
      fd.append("file", fileOrBlob);
    } else {
      fd.append("file", fileOrBlob, filename);
    }
    return apiFetch("/blobs", { method: "POST", body: fd });
  },
  url(blobId) {
    return apiBase + "/blobs/" + encodeURIComponent(blobId) + "?token=" + encodeURIComponent(appToken);
  },
  async list() {
    const res = await apiFetch("/blobs");
    return res.blobs || [];
  },
};

export const embed = {
  render(containerOrSelector, specOrId = {}, maybeOpts = {}) {
    const el = typeof containerOrSelector === "string"
      ? document.querySelector(containerOrSelector)
      : containerOrSelector;
    if (!el) throw new Error("embed.render: target container not found");
    const spec = typeof specOrId === "string"
      ? Object.assign({}, maybeOpts, { artifactId: specOrId })
      : Object.assign({}, specOrId);
    const artifactId = String(spec.artifactId || spec.id || "").trim();
    if (!artifactId) throw new Error("embed.render: artifactId is required");

    const fmtDim = (v, fallback) => (typeof v === "number" ? v + "px" : (v || fallback));
    const listeners = new Map();
    const emitLocal = (eventName, payload) => {
      const set = listeners.get(eventName);
      if (set) for (const fn of set) { try { fn(payload); } catch (_) {} }
    };

    const renderFallbackCard = (reason, code = "EMBED_BLOCKED") => {
      el.innerHTML = "";
      const box = document.createElement("div");
      box.style.cssText = "padding:12px 14px;border-radius:10px;border:1px dashed #d4cec3;background:#f8f6f2;color:#68635a;font-size:12px;line-height:1.5;";
      box.textContent = "无法嵌入子组件 (" + artifactId + "): " + reason;
      el.appendChild(box);
      emitLocal("error", { code, message: reason, artifactId });
    };

    const ancestors = Array.isArray(cfg.embedAncestors) ? cfg.embedAncestors.slice() : [];
    if (cfg.artifactId && !ancestors.includes(cfg.artifactId)) {
      ancestors.push(cfg.artifactId);
    }

    const frame = document.createElement("iframe");
    frame.style.width = fmtDim(spec.width, "100%");
    frame.style.height = fmtDim(spec.height, "360px");
    frame.style.border = "0";
    frame.style.borderRadius = "10px";
    frame.setAttribute("sandbox", "allow-scripts allow-same-origin allow-forms allow-modals");

    let status = "loading";
    let destroyed = false;
    const embedNonce = Math.random().toString(36).slice(2);

    const onMsg = (ev) => {
      if (destroyed || !frame.contentWindow || ev.source !== frame.contentWindow) return;
      const d = ev.data;
      if (!d || typeof d !== "object") return;
      // Bubble nested runtime errors & toasts up to the top-level shell so deep children never fail silently.
      if ((d.type === "builder:runtime_error" || d.type === "builder:toast") && window.parent && window.parent !== window) {
        window.parent.postMessage(d, "*");
        return;
      }
      if (d.__builder_embed_nonce !== embedNonce) return;
      if (d.type === "embed:ready") {
        status = "live";
        frame.contentWindow.postMessage({
          __builder_embed_nonce: embedNonce,
          type: "embed:props",
          props: spec.props || {},
        }, "*");
        emitLocal("ready", { artifactId });
      } else if (d.type === "embed:event" && d.event) {
        emitLocal(d.event, d.payload);
      } else if (d.type === "embed:resize" && d.height && !spec.height) {
        frame.style.height = Math.max(120, Math.min(2400, Number(d.height))) + "px";
      }
    };
    window.addEventListener("message", onMsg);

    // Immediate client-side ancestor cycle fast-check (backed by authoritative server check).
    if (ancestors.includes(artifactId)) {
      status = "blocked";
      window.removeEventListener("message", onMsg);
      const chainStr = ancestors.concat([artifactId]).join(" -> ");
      const reason = "检测到循环嵌套 (" + chainStr + ")";
      renderFallbackCard(reason, "EMBED_CYCLE");
      const blockedHandle = {
        frame: null,
        get status() { return status; },
        ready: Promise.resolve({ ok: false, status, code: "EMBED_CYCLE", error: reason }),
        updateProps() {},
        on(eventName, handler) {
          if (!listeners.has(eventName)) listeners.set(eventName, new Set());
          listeners.get(eventName).add(handler);
          return () => listeners.get(eventName)?.delete(handler);
        },
        destroy() { destroyed = true; },
      };
      return blockedHandle;
    }

    el.innerHTML = "";
    el.appendChild(frame);

    let issuedEmbedToken = "";
    const releaseEmbedTicket = (tok) => {
      if (!tok) return;
      apiFetch("/embed/release", { method: "POST", json: { embed_token: tok } }).catch(() => {});
    };
    const readyPromise = apiFetch("/embed", {
      method: "POST",
      json: {
        artifact_id: artifactId,
        revision_id: spec.revisionId || "",
        editable: spec.editable !== false,
        root_session: rootSessionId,
      },
    }).then((ticket) => {
      if (destroyed) {
        releaseEmbedTicket(ticket && ticket.embed_token);
        return { ok: false, status: "destroyed" };
      }
      issuedEmbedToken = (ticket && ticket.embed_token) || "";
      const sep = ticket.frame_url.includes("?") ? "&" : "?";
      frame.src = ticket.frame_url + sep + "nonce=" + encodeURIComponent(embedNonce);
      return { ok: true, status: "live", depth: ticket.depth, role: ticket.role };
    }).catch((err) => {
      if (destroyed) return { ok: false, status: "destroyed" };
      status = err && (err.code === "EMBED_CYCLE" || err.code === "EMBED_MAX_DEPTH" || err.code === "EMBED_BUDGET_EXCEEDED") ? "blocked" : "error";
      renderFallbackCard((err && err.message) || "embed failed", (err && err.code) || "EMBED_ERROR");
      return { ok: false, status, code: err && err.code, error: err && err.message };
    });

    return {
      frame,
      get status() { return status; },
      ready: readyPromise,
      updateProps(nextProps) {
        spec.props = Object.assign({}, spec.props || {}, nextProps || {});
        if (!destroyed && frame.contentWindow) {
          frame.contentWindow.postMessage({
            __builder_embed_nonce: embedNonce,
            type: "embed:props",
            props: spec.props,
          }, "*");
        }
      },
      on(eventName, handler) {
        if (!listeners.has(eventName)) listeners.set(eventName, new Set());
        listeners.get(eventName).add(handler);
        return () => listeners.get(eventName)?.delete(handler);
      },
      destroy() {
        if (destroyed) return;
        destroyed = true;
        const tok = issuedEmbedToken;
        issuedEmbedToken = "";
        releaseEmbedTicket(tok);
        window.removeEventListener("message", onMsg);
        frame.remove();
      },
    };
  },
  onProps(cb) {
    const nonce = new URLSearchParams(location.search).get("nonce") || "";
    const handler = (ev) => {
      if (ev.data && ev.data.__builder_embed_nonce === nonce && ev.data.type === "embed:props") {
        cb(ev.data.props || {});
      }
    };
    window.addEventListener("message", handler);
    if (window.parent && window.parent !== window && nonce) {
      window.parent.postMessage({ __builder_embed_nonce: nonce, type: "embed:ready" }, "*");
    }
    return () => window.removeEventListener("message", handler);
  },
  emit(event, payload) {
    const nonce = new URLSearchParams(location.search).get("nonce") || "";
    if (window.parent && window.parent !== window && nonce) {
      window.parent.postMessage({ __builder_embed_nonce: nonce, type: "embed:event", event, payload }, "*");
    }
  },
};

const themeListeners = new Set();
let currentTheme = cfg.theme || { mode: "light" };
window.addEventListener("message", (ev) => {
  if (ev.data && ev.data.type === "builder:theme") {
    currentTheme = ev.data.theme || currentTheme;
    document.documentElement.dataset.mode = currentTheme.mode || "light";
    for (const fn of themeListeners) fn(currentTheme);
    broadcastSSEToChildFrames({ type: "builder:theme", theme: currentTheme });
  }
});

export const ui = {
  theme: () => currentTheme,
  onThemeChange(cb) {
    themeListeners.add(cb);
    cb(currentTheme);
    return () => themeListeners.delete(cb);
  },
  async requestAgent(prompt, opts = { deliver: "draft" }) {
    return apiFetch("/agent/request", {
      method: "POST",
      json: { prompt: String(prompt || ""), deliver: (opts && opts.deliver) || "draft" },
    });
  },
  async proposeSchedule(spec) {
    return apiFetch("/schedules/propose", { method: "POST", json: spec });
  },
  async reportError(errInfo) {
    try {
      await apiFetch("/trace/error", { method: "POST", json: errInfo });
    } catch (_) {}
    if (window.parent && window.parent !== window) {
      window.parent.postMessage({ type: "builder:runtime_error", error: errInfo }, "*");
    }
  },
  toast(message) {
    if (window.parent && window.parent !== window) {
      window.parent.postMessage({ type: "builder:toast", message: String(message || "") }, "*");
    }
  },
};

export const llm = {
  async complete(req) {
    return apiFetch("/llm/complete", { method: "POST", json: req });
  },
};

const projectListeners = new Set();
let projectSSE = null;
function ensureProjectSSE() {
  if (projectSSE || !apiBase || !appToken || typeof EventSource === "undefined") return;
  projectSSE = new EventSource(apiBase + "/project/stream?token=" + encodeURIComponent(appToken));
  projectSSE.addEventListener("project_change", (ev) => {
    let data = {};
    try { data = JSON.parse(ev.data || "{}"); } catch (_) {}
    for (const fn of projectListeners) {
      try { fn(data); } catch (_) {}
    }
  });
}

export const project = {
  role: () => cfg.role || "owner",
  canWrite: () => (cfg.role || "owner") === "owner" || cfg.role === "editor",
  projectId: () => cfg.projectId || "",
  async context() {
    return apiFetch("/project/context");
  },
  async listTodos() {
    const res = await apiFetch("/project/todos");
    return res.todos || [];
  },
  async addTodo(item) {
    const payload = typeof item === "string" ? { title: item } : Object.assign({}, item || {});
    const res = await apiFetch("/project/todos", { method: "POST", json: { op: "add", item: payload } });
    return res.todos || [];
  },
  async toggleTodo(id) {
    const res = await apiFetch("/project/todos", { method: "POST", json: { op: "toggle", item: { id: String(id || "") } } });
    return res.todos || [];
  },
  async updateTodo(item) {
    const res = await apiFetch("/project/todos", { method: "POST", json: { op: "update", item: Object.assign({}, item || {}) } });
    return res.todos || [];
  },
  async deleteTodo(id) {
    const res = await apiFetch("/project/todos", { method: "POST", json: { op: "delete", item: { id: String(id || "") } } });
    return res.todos || [];
  },
  async listWorkItems() {
    const res = await apiFetch("/project/work-items");
    return res.work_items || [];
  },
  async createWorkItem(item) {
    const res = await apiFetch("/project/work-items", { method: "POST", json: { op: "create", item: Object.assign({}, item || {}) } });
    return res.work_items || [];
  },
  async claimWorkItem(id, touches = []) {
    const res = await apiFetch("/project/work-items", { method: "POST", json: { op: "claim", item: { id: String(id || ""), touches } } });
    return res.work_items || [];
  },
  async releaseWorkItem(id, status = "done") {
    const res = await apiFetch("/project/work-items", { method: "POST", json: { op: "release", item: { id: String(id || ""), status } } });
    return res.work_items || [];
  },
  async listArtifacts() {
    const res = await apiFetch("/project/artifacts");
    return res.artifacts || [];
  },
  todos() { return this.listTodos(); },
  workItems() { return this.listWorkItems(); },
  artifacts() { return this.listArtifacts(); },
  onChange(cb) {
    ensureProjectSSE();
    projectListeners.add(cb);
    return () => projectListeners.delete(cb);
  },
  subscribe(cb) {
    return this.onChange(cb);
  },
};

const Builder = Object.freeze({ db, storage, blobs, embed, ui, llm, project, FieldValue });
window.Builder = Builder;
window.agentLiteProject = project;
if (!window.AgentLite) {
  window.AgentLite = { storage, db, blobs, embed, ui, llm, project, onThemeChange: ui.onThemeChange };
}
if (!window.sendPrompt) {
  window.sendPrompt = (text) => ui.requestAgent(text, { deliver: "draft" });
}
export default Builder;
`
