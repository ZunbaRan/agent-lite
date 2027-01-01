package appbuilder

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"

	"agentlite/internal/modules"
)

// ExportModuleResult describes a promoted .almod v3 module generated from a Builder micro-app.
type ExportModuleResult struct {
	ModuleID    string `json:"module_id"`
	Version     string `json:"version"`
	Dir         string `json:"dir"`
	ArchivePath string `json:"archive_path,omitempty"`
}

func sanitizePromotedModuleID(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			b.WriteByte(ch)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	id := strings.Trim(b.String(), "-")
	if len(id) > 48 {
		id = strings.Trim(id[:48], "-")
	}
	if id == "" {
		id = fallback
	}
	switch id {
	case "artifacts-builder", "artifact-studio", "readex", "strict-office", "koi-pond", "pixel-stroll", "legal-practice":
		id = "app-" + id
	}
	return id
}

// ExportBundleToModuleDir compiles a Builder SourceBundle into a self-contained,
// zero-CDN Agent Lite `.almod` (`schema_version: 3`) directory (and optional `.almod` zip archive)
// complete with `module.json`, `SKILL.md`, `web/index.html`, `web/bundle.js`,
// embedded `/_runtime/*.mjs` offline vendor files, `collections`, and optional native `controls`.
func ExportBundleToModuleDir(bundle SourceBundle, distDir, outDir, archivePath string) (ExportModuleResult, error) {
	return ExportBundleToModuleDirVersioned(bundle, distDir, outDir, archivePath, "1.0.0")
}

func ExportBundleToModuleDirVersioned(bundle SourceBundle, distDir, outDir, archivePath, version string) (ExportModuleResult, error) {
	norm, err := bundle.Normalized("", "", "")
	if err != nil {
		return ExportModuleResult{}, err
	}
	comp := CompileBundle(norm, distDir)
	if !comp.OK {
		return ExportModuleResult{}, fmt.Errorf("appbuilder: compile failed during module export:\n%s", comp.FormatErrors())
	}

	modID := sanitizePromotedModuleID(norm.AppID, "builder-app")
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = "1.0.0"
	}

	if err := os.MkdirAll(filepath.Join(outDir, "web", "runtime"), 0o755); err != nil {
		return ExportModuleResult{}, err
	}

	// Copy only the actually needed core + imported vendor .mjs files into web/runtime/
	neededSpecs := map[string]bool{
		"react":             true,
		"react/jsx-runtime": true,
		"react-dom":         true,
		"react-dom/client":  true,
		"twind":             true,
	}
	for _, imp := range comp.Imports {
		neededSpecs[imp] = true
	}

	localImportMap := map[string]string{}
	copiedFiles := map[string]bool{}
	for spec, file := range KnownOfflinePackages {
		if file == "builder-sdk.mjs" {
			localImportMap[spec] = "./runtime/module-sdk-adapter.mjs"
			continue
		}
		if !neededSpecs[spec] && spec != "react/jsx-dev-runtime" && spec != "@twind/core" {
			continue
		}
		raw, ok := ReadRuntimeAsset(distDir, file)
		if !ok {
			continue
		}
		if !copiedFiles[file] {
			if err := os.WriteFile(filepath.Join(outDir, "web", "runtime", file), raw, 0o644); err != nil {
				return ExportModuleResult{}, err
			}
			copiedFiles[file] = true
		}
		localImportMap[spec] = "./runtime/" + file
	}

	// Write a lightweight adapter mapping @builder/sdk onto window.AgentLite (Module Gateway SDK)
	if err := os.WriteFile(filepath.Join(outDir, "web", "runtime", "module-sdk-adapter.mjs"), []byte(promotedModuleSDKAdapterJS), 0o644); err != nil {
		return ExportModuleResult{}, err
	}

	if err := os.WriteFile(filepath.Join(outDir, "web", "bundle.mjs"), []byte(comp.JS), 0o644); err != nil {
		return ExportModuleResult{}, err
	}
	if comp.CSS != "" {
		if err := os.WriteFile(filepath.Join(outDir, "web", "bundle.css"), []byte(comp.CSS), 0o644); err != nil {
			return ExportModuleResult{}, err
		}
	}

	imBytes, _ := json.Marshal(map[string]any{"imports": localImportMap})
	cssLink := ""
	if comp.CSS != "" {
		cssLink = `<link rel="stylesheet" href="./bundle.css">`
	}
	indexHTML := fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>%s</title>
  <script type="importmap">%s</script>
  %s
  <style>html,body{margin:0;padding:0;min-height:100%%;font-family:-apple-system,BlinkMacSystemFont,"PingFang SC",system-ui,sans-serif;}#root{min-height:100vh;}</style>
</head>
<body>
  <div id="root"></div>
  <script type="module" src="./bundle.mjs"></script>
</body>
</html>
`, html.EscapeString(norm.Title), string(imBytes), cssLink)

	if err := os.WriteFile(filepath.Join(outDir, "web", "index.html"), []byte(indexHTML), 0o644); err != nil {
		return ExportModuleResult{}, err
	}

	// Build schema_version: 3 module.json
	cols := make([]map[string]any, 0, len(norm.Collections))
	for _, c := range norm.Collections {
		fields := make([]map[string]any, 0, len(c.Fields))
		for _, f := range c.Fields {
			fm := map[string]any{
				"name":     f.Name,
				"type":     string(f.Type),
				"required": f.Required,
			}
			if strings.TrimSpace(f.Label) != "" {
				fm["label"] = f.Label
			}
			if len(f.Options) > 0 {
				fm["options"] = f.Options
			}
			if f.Default != nil {
				fm["default"] = f.Default
			}
			fields = append(fields, fm)
		}
		cols = append(cols, map[string]any{
			"name":   c.Name,
			"fields": fields,
		})
	}

	var controls []modules.ControlSpec
	for i, c := range norm.Controls {
		cid := sanitizePromotedModuleID(c.ID, fmt.Sprintf("ctrl-%d", i+1))
		lbl := strings.TrimSpace(c.Label)
		if lbl == "" {
			lbl = norm.Title
		}
		act := strings.TrimSpace(c.Action)
		if act != "" && act != "app_kv" && !strings.HasPrefix(act, "action://") {
			act = ""
		}
		c.ID = cid
		c.Label = lbl
		c.Action = act
		controls = append(controls, c)
	}
	if len(controls) == 0 {
		// Provide a lightweight default detachable desktop KPI control bound to "summary_kpi" KV key
		controls = []modules.ControlSpec{{
			ID:         "status-kpi",
			Kind:       "kpi",
			Label:      norm.Title,
			BindKVKey:  "summary_kpi",
			Detachable: true,
		}}
	}

	manifestObj := map[string]any{
		"schema_version":   3,
		"id":               modID,
		"name":             norm.Title,
		"version":          ver,
		"min_host_version": "0.9.0",
		"description":      firstNonEmpty(norm.Description, norm.Title+"（由 Artifacts Builder 生成的离线微应用模块）"),
		"author":           "Artifacts Builder",
		"seed":             "amber",
		"permissions": map[string]any{
			"storage": map[string]any{"max_mb": norm.Permissions.MaxDBMB},
		},
		"pages": []map[string]any{{
			"id":       "main",
			"title":    norm.Title,
			"subtitle": "离线微应用",
			"entry":    "web/index.html",
			"board":    true,
			"surface":  map[string]any{"enabled": true, "width": 980, "height": 680},
		}},
		"collections": cols,
		"controls":    controls,
		"actions": []map[string]any{{
			"name":            "app_kv",
			"description":     "读写微应用状态键值",
			"handler":         "storage",
			"read_only":       false,
			"expose_to_agent": true,
			"params_hint":     `{"op":"list|get|set|delete","key":"summary_kpi"}`,
		}},
		"skill": map[string]any{
			"name":  modID,
			"entry": "SKILL.md",
		},
	}
	if norm.Permissions.AllowLLM {
		manifestObj["permissions"].(map[string]any)["llm"] = map[string]any{
			"tiers":              []string{"fast", "default"},
			"max_output_tokens":  1024,
			"daily_token_limit":  50000,
		}
	}

	manifestRaw, err := json.MarshalIndent(manifestObj, "", "  ")
	if err != nil {
		return ExportModuleResult{}, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "module.json"), append(manifestRaw, '\n'), 0o644); err != nil {
		return ExportModuleResult{}, err
	}

	skillMD := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n# %s\n\n由 Artifacts Builder 导出的离线微应用模块。可通过 `module_control` 打开页面 `main` 或读写 `app_kv` 状态。\n",
		modID, firstNonEmpty(norm.Description, norm.Title), norm.Title)
	if err := os.WriteFile(filepath.Join(outDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		return ExportModuleResult{}, err
	}

	// Preserve original editable SourceBundle inside src/bundle.json for future round-trip editing.
	if srcRaw, serr := norm.MarshalCanonical(); serr == nil {
		_ = os.MkdirAll(filepath.Join(outDir, "src"), 0o755)
		_ = os.WriteFile(filepath.Join(outDir, "src", "bundle.json"), srcRaw, 0o644)
	}

	if strings.TrimSpace(archivePath) != "" {
		if err := zipDirectory(outDir, archivePath); err != nil {
			return ExportModuleResult{}, err
		}
	}

	return ExportModuleResult{
		ModuleID:    modID,
		Version:     ver,
		Dir:         outDir,
		ArchivePath: archivePath,
	}, nil
}

func zipDirectory(srcDir, dstZip string) error {
	if err := os.MkdirAll(filepath.Dir(dstZip), 0o755); err != nil {
		return err
	}
	f, err := os.Create(dstZip)
	if err != nil {
		return err
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	defer zw.Close()

	return filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		base := filepath.Base(path)
		if strings.HasPrefix(base, ".") {
			return nil
		}
		rel, rerr := filepath.Rel(srcDir, path)
		if rerr != nil {
			return rerr
		}
		w, werr := zw.Create(filepath.ToSlash(rel))
		if werr != nil {
			return werr
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		_, werr = w.Write(raw)
		return werr
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

const promotedModuleSDKAdapterJS = `
const al = () => window.AgentLite || {};
export const FieldValue = Object.freeze({
  increment: (by = 1) => ({ $op: "increment", by: Number(by) }),
  serverTimestamp: () => ({ $op: "serverTimestamp" }),
  arrayUnion: (...values) => ({ $op: "arrayUnion", values }),
  arrayRemove: (...values) => ({ $op: "arrayRemove", values }),
  deleteField: () => ({ $op: "deleteField" }),
});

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

function getField(rec, path) {
  if (!rec || !path) return undefined;
  if (Object.prototype.hasOwnProperty.call(rec, path)) return rec[path];
  return String(path).split(".").reduce((acc, k) => (acc && typeof acc === "object" ? acc[k] : undefined), rec);
}

function cmpVals(a, b) {
  if (a === b) return 0;
  if (a == null) return -1;
  if (b == null) return 1;
  if (typeof a === "number" && typeof b === "number") return a < b ? -1 : 1;
  if (typeof a === "boolean" && typeof b === "boolean") return a ? 1 : -1;
  return String(a).localeCompare(String(b));
}

function evalQueryRows(rows, opts = {}) {
  let out = Array.isArray(rows) ? rows.slice() : [];
  if (opts.filter && typeof opts.filter === "object") {
    for (const [k, v] of Object.entries(opts.filter)) {
      out = out.filter((r) => JSON.stringify(getField(r, k)) === JSON.stringify(v));
    }
  }
  if (Array.isArray(opts.where)) {
    for (const cl of opts.where) {
      if (!cl || !cl.field) continue;
      const op = cl.op || "==";
      out = out.filter((r) => {
        const fv = getField(r, cl.field);
        switch (op) {
          case "==": case "=": return JSON.stringify(fv) === JSON.stringify(cl.value);
          case "!=": return JSON.stringify(fv) !== JSON.stringify(cl.value);
          case "<": return fv != null && cmpVals(fv, cl.value) < 0;
          case "<=": return fv != null && cmpVals(fv, cl.value) <= 0;
          case ">": return fv != null && cmpVals(fv, cl.value) > 0;
          case ">=": return fv != null && cmpVals(fv, cl.value) >= 0;
          case "in": return Array.isArray(cl.value) && cl.value.some((x) => JSON.stringify(x) === JSON.stringify(fv));
          case "not-in": return Array.isArray(cl.value) && !cl.value.some((x) => JSON.stringify(x) === JSON.stringify(fv));
          case "array-contains": return Array.isArray(fv) && fv.some((x) => JSON.stringify(x) === JSON.stringify(cl.value));
          default: return true;
        }
      });
    }
  }
  if (opts.orderBy) {
    let field = String(opts.orderBy);
    let desc = String(opts.direction || "").toLowerCase() === "desc";
    if (field.startsWith("-")) { desc = true; field = field.slice(1); }
    out.sort((a, b) => {
      const c = cmpVals(getField(a, field), getField(b, field));
      return desc ? -c : c;
    });
  }
  if (opts.offset > 0) out = out.slice(opts.offset);
  if (opts.limit > 0) out = out.slice(0, opts.limit);
  return attachSnapshotProps(out);
}

function applyFieldOps(base, patch) {
  const out = Object.assign({}, base || {});
  const nowISO = new Date().toISOString();
  for (const [k, v] of Object.entries(patch || {})) {
    if (k === "id" || k === "_etag" || k === "_createdAt" || k === "_updatedAt") continue;
    if (v && typeof v === "object" && !Array.isArray(v) && typeof v.$op === "string") {
      if (v.$op === "increment") out[k] = Number(out[k] || 0) + Number(v.by || 0);
      else if (v.$op === "serverTimestamp") out[k] = nowISO;
      else if (v.$op === "deleteField") delete out[k];
      else if (v.$op === "arrayUnion") {
        const cur = Array.isArray(out[k]) ? out[k].slice() : [];
        for (const item of (v.values || [])) {
          if (!cur.some((x) => JSON.stringify(x) === JSON.stringify(item))) cur.push(item);
        }
        out[k] = cur;
      } else if (v.$op === "arrayRemove") {
        const rem = v.values || [];
        out[k] = (Array.isArray(out[k]) ? out[k] : []).filter((x) => !rem.some((r) => JSON.stringify(r) === JSON.stringify(x)));
      } else out[k] = v;
    } else {
      out[k] = v;
    }
  }
  return out;
}

const colSubs = new Map();
const bc = typeof BroadcastChannel !== "undefined" ? new BroadcastChannel("agentlite_promoted_module_db") : null;
if (bc) {
  bc.onmessage = (ev) => {
    const col = ev && ev.data && ev.data.col;
    if (col) {
      const set = colSubs.get(col);
      if (set) for (const fn of Array.from(set)) fn();
    }
  };
}
function notifyCol(col) {
  const set = colSubs.get(col);
  if (set) for (const fn of Array.from(set)) fn();
  if (bc) { try { bc.postMessage({ col }); } catch (_) {} }
}

async function readCol(col) {
  const s = al().storage;
  if (!s) return attachSnapshotProps([]);
  const res = await s.get("col:" + col);
  return attachSnapshotProps(Array.isArray(res) ? res : []);
}
async function writeCol(col, rows) {
  const s = al().storage;
  if (s) await s.set("col:" + col, rows);
  notifyCol(col);
}

function createPromotedCollectionRef(colName, baseState = {}) {
  const state = {
    where: Array.isArray(baseState.where) ? baseState.where.slice() : [],
    filter: Object.assign({}, baseState.filter || {}),
    orderBy: baseState.orderBy || "",
    direction: baseState.direction || "",
    limit: baseState.limit || 0,
    offset: baseState.offset || 0,
  };
  const toQueryOpts = (extra = {}) => Object.assign({
    where: state.where.slice(),
    filter: Object.assign({}, state.filter),
    orderBy: state.orderBy,
    direction: state.direction,
    limit: state.limit,
    offset: state.offset,
  }, extra || {});
  return {
    name: colName,
    where(f, op, val) {
      const next = state.where.slice();
      const nextF = Object.assign({}, state.filter);
      if (Array.isArray(f)) next.push(...f);
      else if (f && typeof f === "object") Object.assign(nextF, f);
      else if (typeof f === "string") next.push({ field: f, op: op || "==", value: val });
      return createPromotedCollectionRef(colName, { ...state, where: next, filter: nextF });
    },
    filter(fm) { return createPromotedCollectionRef(colName, { ...state, filter: Object.assign({}, state.filter, fm || {}) }); },
    orderBy(f, dir = "") { return createPromotedCollectionRef(colName, { ...state, orderBy: String(f || ""), direction: String(dir || "") }); },
    limit(n) { return createPromotedCollectionRef(colName, { ...state, limit: Number(n) || 0 }); },
    offset(n) { return createPromotedCollectionRef(colName, { ...state, offset: Number(n) || 0 }); },
    query: (extra) => db.query(colName, toQueryOpts(extra)),
    list: (extra) => db.query(colName, toQueryOpts(extra)),
    get: (idOrOpts) => (typeof idOrOpts === "string" && idOrOpts ? db.get(colName, idOrOpts) : db.query(colName, toQueryOpts(idOrOpts))),
    add: (data) => db.add(colName, data),
    create: (data) => db.add(colName, data),
    set: (id, data, opts) => db.set(colName, id, data, opts),
    update: (id, patch) => db.update(colName, id, patch),
    delete: (id) => db.delete(colName, id),
    del: (id) => db.delete(colName, id),
    doc: (id) => ({
      id,
      get: () => db.get(colName, id),
      set: (data, opts) => db.set(colName, id, data, opts),
      update: (patch) => db.update(colName, id, patch),
      delete: () => db.delete(colName, id),
    }),
    onSnapshot: (qOrCb, maybeCb) => (typeof qOrCb === "function"
      ? db.onSnapshot(colName, toQueryOpts(), qOrCb)
      : db.onSnapshot(colName, toQueryOpts(qOrCb), maybeCb)),
  };
}

export const db = {
  FieldValue,
  collection(name) {
    return createPromotedCollectionRef(String(name || ""));
  },
  async query(col, opts = {}) { const rows = await readCol(col); return evalQueryRows(rows, opts); },
  async list(col, opts = {}) { return db.query(col, opts); },
  async get(col, id) { const rows = await readCol(col); const hit = rows.find((r) => r.id === id); return hit ? attachDocHelpers(hit) : null; },
  async add(col, data) {
    const rows = await readCol(col);
    const rec = attachDocHelpers(Object.assign(applyFieldOps(null, data), { id: (crypto.randomUUID ? crypto.randomUUID() : String(Date.now())) }));
    rows.unshift(rec);
    await writeCol(col, rows);
    return rec;
  },
  async create(col, data) { return db.add(col, data); },
  async set(col, id, data, opts = { merge: false }) {
    const rows = await readCol(col);
    const idx = rows.findIndex((r) => r.id === id);
    const base = opts && opts.merge && idx >= 0 ? rows[idx] : null;
    const rec = attachDocHelpers(Object.assign(applyFieldOps(base, data), { id }));
    if (idx >= 0) rows[idx] = rec; else rows.unshift(rec);
    await writeCol(col, rows);
    return rec;
  },
  async update(col, id, patch) {
    const rows = await readCol(col);
    const idx = rows.findIndex((r) => r.id === id);
    const rec = attachDocHelpers(Object.assign(applyFieldOps(idx >= 0 ? rows[idx] : null, patch), { id }));
    if (idx >= 0) rows[idx] = rec; else rows.unshift(rec);
    await writeCol(col, rows);
    return rec;
  },
  async delete(col, id) {
    const rows = await readCol(col);
    await writeCol(col, rows.filter((r) => r.id !== id));
    return true;
  },
  writeBatch() {
    const tasks = [];
    return {
      create(c, d) { tasks.push(() => db.add(c, d)); return this; },
      set(c, id, d, o) { tasks.push(() => db.set(c, id, d, o)); return this; },
      update(c, id, p) { tasks.push(() => db.update(c, id, p)); return this; },
      delete(c, id) { tasks.push(() => db.delete(c, id)); return this; },
      kvSet(k, v) { tasks.push(() => storage.set(k, v)); return this; },
      kvDelete(k) { tasks.push(() => storage.del(k)); return this; },
      async commit() {
        const results = [];
        for (const fn of tasks) results.push(await fn());
        return { results };
      },
    };
  },
  async runTransaction(updateFn) {
    const staged = [];
    const tx = {
      get: (c, id) => db.get(c, id),
      kvGet: (k) => storage.get(k),
      create(c, d) { staged.push(() => db.add(c, d)); return tx; },
      set(c, id, d, o) { staged.push(() => db.set(c, id, d, o)); return tx; },
      update(c, id, p) { staged.push(() => db.update(c, id, p)); return tx; },
      delete(c, id) { staged.push(() => db.delete(c, id)); return tx; },
      kvSet(k, v) { staged.push(() => storage.set(k, v)); return tx; },
      kvDelete(k) { staged.push(() => storage.del(k)); return tx; },
    };
    const ret = await updateFn(tx);
    for (const fn of staged) await fn();
    return ret;
  },
  onSnapshot(col, qOrCb, maybeCb) {
    const qOpts = typeof qOrCb === "function" ? {} : (qOrCb || {});
    const cb = typeof qOrCb === "function" ? qOrCb : maybeCb;
    let active = true;
    const refresh = () => {
      if (!active) return;
      db.query(col, qOpts).then((r) => active && cb && cb(r));
    };
    refresh();
    if (!colSubs.has(col)) colSubs.set(col, new Set());
    colSubs.get(col).add(refresh);
    return () => {
      active = false;
      colSubs.get(col)?.delete(refresh);
    };
  },
};

export const storage = {
  async get(k) { return al().storage ? al().storage.get(k) : null; },
  async set(k, v) { if (al().storage) await al().storage.set(k, v); return true; },
  async del(k) { if (al().storage) await al().storage.del(k); return true; },
  async list(p = "") { return al().storage ? al().storage.list(p) : []; },
};
export const blobs = { async upload() { throw new Error("Blobs require module blobs grant"); }, url: (id) => id, async list() { return []; } };
export const embed = { render() { throw new Error("embed.render is only available inside Builder workspace"); }, onProps: () => () => {}, emit: () => {} };
export const ui = {
  theme: () => ({ mode: document.documentElement.dataset.mode || "light" }),
  onThemeChange: (cb) => (al().onThemeChange ? al().onThemeChange(cb) : () => {}),
  requestAgent: async (prompt) => (al().agent && al().agent.draft ? al().agent.draft(String(prompt || "")) : null),
  reportError: (e) => console.error(e),
  toast: (m) => (al().ui && al().ui.toast ? al().ui.toast(m) : null),
};
export const llm = {
  async complete(req) {
    if (!al().llm) throw new Error("LLM permission not enabled");
    if (al().llm.complete) return al().llm.complete(req);
    const msgs = [];
    if (req && req.system) msgs.push({ role: "system", content: String(req.system) });
    msgs.push({ role: "user", content: String((req && req.prompt) || "") });
    const res = await al().llm.chat({ messages: msgs });
    return { text: (res && (res.text || res.content)) || "" };
  },
};
const Builder = Object.freeze({ db, storage, blobs, embed, ui, llm, FieldValue });
window.Builder = Builder;
export default Builder;
`
