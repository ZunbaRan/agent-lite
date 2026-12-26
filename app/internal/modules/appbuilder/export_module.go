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

// ExportBundleToModuleDir compiles a Builder SourceBundle into a self-contained,
// zero-CDN Agent Lite `.almod` (`schema_version: 3`) directory (and optional `.almod` zip archive)
// complete with `module.json`, `SKILL.md`, `web/index.html`, `web/bundle.js`,
// embedded `/_runtime/*.mjs` offline vendor files, `collections`, and optional native `controls`.
func ExportBundleToModuleDir(bundle SourceBundle, distDir, outDir, archivePath string) (ExportModuleResult, error) {
	norm, err := bundle.Normalized("", "", "")
	if err != nil {
		return ExportModuleResult{}, err
	}
	comp := CompileBundle(norm, distDir)
	if !comp.OK {
		return ExportModuleResult{}, fmt.Errorf("appbuilder: compile failed during module export:\n%s", comp.FormatErrors())
	}

	modID := NormalizeSlug(norm.AppID, "builder-app")
	ver := "1.0.0"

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
			fields = append(fields, map[string]any{
				"name":     f.Name,
				"type":     string(f.Type),
				"required": f.Required,
			})
		}
		cols = append(cols, map[string]any{
			"name":   c.Name,
			"fields": fields,
		})
	}

	controls := norm.Controls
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

async function readCol(col) {
  const s = al().storage;
  if (!s) return [];
  const res = await s.get("col:" + col);
  return Array.isArray(res) ? res : [];
}
async function writeCol(col, rows) {
  const s = al().storage;
  if (s) await s.set("col:" + col, rows);
}

export const db = {
  FieldValue,
  async query(col) { return readCol(col); },
  async list(col) { return readCol(col); },
  async get(col, id) { const rows = await readCol(col); return rows.find((r) => r.id === id) || null; },
  async add(col, data) {
    const rows = await readCol(col);
    const rec = Object.assign({}, data, { id: (crypto.randomUUID ? crypto.randomUUID() : String(Date.now())) });
    rows.unshift(rec);
    await writeCol(col, rows);
    return rec;
  },
  async create(col, data) { return db.add(col, data); },
  async set(col, id, data) {
    const rows = await readCol(col);
    const idx = rows.findIndex((r) => r.id === id);
    const rec = Object.assign({}, data, { id });
    if (idx >= 0) rows[idx] = rec; else rows.unshift(rec);
    await writeCol(col, rows);
    return rec;
  },
  async update(col, id, patch) {
    const rows = await readCol(col);
    const idx = rows.findIndex((r) => r.id === id);
    const rec = Object.assign({}, idx >= 0 ? rows[idx] : {}, patch, { id });
    if (idx >= 0) rows[idx] = rec; else rows.unshift(rec);
    await writeCol(col, rows);
    return rec;
  },
  async delete(col, id) {
    const rows = await readCol(col);
    await writeCol(col, rows.filter((r) => r.id !== id));
    return true;
  },
  onSnapshot(col, qOrCb, maybeCb) {
    const cb = typeof qOrCb === "function" ? qOrCb : maybeCb;
    readCol(col).then((r) => cb && cb(r));
    return () => {};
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
  requestAgent: async (prompt) => (al().agent && al().agent.draft ? al().agent.draft({ prompt }) : null),
  reportError: (e) => console.error(e),
  toast: (m) => (al().ui && al().ui.toast ? al().ui.toast(m) : null),
};
export const llm = {
  async complete(req) {
    if (!al().llm) throw new Error("LLM permission not enabled");
    return al().llm.complete(req);
  },
};
const Builder = Object.freeze({ db, storage, blobs, embed, ui, llm, FieldValue });
window.Builder = Builder;
export default Builder;
`
