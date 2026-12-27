#!/usr/bin/env bash
set -euo pipefail

# Builds the 100% offline ESM runtime pack (builder-dist) for Agent Lite & LanOffice Artifacts Builder.
# Zero CDN required at runtime. React is externalized across peer libraries (recharts, lucide-react)
# so every module resolves to one singleton React 18 instance via importmap.

OUT_DIR="${1:-$HOME/.agent_lite/builder-dist}"
CORE_EMBED_DIR="${2:-}"

WORK_DIR="${TMPDIR:-/tmp}/agentlite-builder-dist-cache"
mkdir -p "$WORK_DIR"
echo "[builder-dist] Preparing workspace in $WORK_DIR ..."
cd "$WORK_DIR"

cat > package.json <<'EOF'
{
  "name": "agentlite-builder-runtime-pack",
  "private": true,
  "type": "module",
  "dependencies": {
    "@twind/core": "1.1.3",
    "@twind/preset-autoprefix": "1.0.7",
    "@twind/preset-tailwind": "1.1.4",
    "d3": "7.9.0",
    "esbuild": "0.25.0",
    "lucide-react": "0.468.0",
    "mermaid": "11.4.1",
    "react": "18.3.1",
    "react-dom": "18.3.1",
    "react-is": "18.3.1",
    "recharts": "2.15.0",
    "three": "0.170.0"
  }
}
EOF

if [[ ! -d node_modules/react || ! -d node_modules/recharts || ! -d node_modules/three ]]; then
  npm install --no-audit --no-fund --silent
fi

rm -rf entries dist
mkdir -p entries dist

cat > entries/react.js <<'EOF'
import React from "react";
export const {
  Children,
  Component,
  Fragment,
  Profiler,
  PureComponent,
  StrictMode,
  Suspense,
  cloneElement,
  createContext,
  createElement,
  createFactory,
  createRef,
  forwardRef,
  isValidElement,
  lazy,
  memo,
  startTransition,
  useCallback,
  useContext,
  useDebugValue,
  useDeferredValue,
  useEffect,
  useId,
  useImperativeHandle,
  useInsertionEffect,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  useSyncExternalStore,
  useTransition,
  version,
} = React;
export default React;
EOF

cat > entries/react-jsx-runtime.js <<'EOF'
import JSXRuntime from "react/jsx-runtime";
export const Fragment = JSXRuntime.Fragment;
export const jsx = JSXRuntime.jsx;
export const jsxs = JSXRuntime.jsxs;
export const jsxDEV = JSXRuntime.jsx;
export default JSXRuntime;
EOF

cat > entries/react-dom.js <<'EOF'
import ReactDOM from "react-dom";
export const {
  createPortal,
  createRoot,
  findDOMNode,
  flushSync,
  hydrate,
  hydrateRoot,
  render,
  unmountComponentAtNode,
  unstable_batchedUpdates,
  version,
} = ReactDOM;
export default ReactDOM;
EOF

cat > entries/react-dom-client.js <<'EOF'
import ReactDOM from "react-dom";
export const createRoot = ReactDOM.createRoot;
export const hydrateRoot = ReactDOM.hydrateRoot;
export default { createRoot: ReactDOM.createRoot, hydrateRoot: ReactDOM.hydrateRoot };
EOF

cat > entries/twind.js <<'EOF'
import { install, tw, css, cx, keyframes, injectGlobal } from "@twind/core";
import presetAutoprefix from "@twind/preset-autoprefix";
import presetTailwind from "@twind/preset-tailwind";

let installed = false;
export function setupTwind(customConfig = {}) {
  if (installed) return tw;
  installed = true;
  install({
    presets: [presetAutoprefix(), presetTailwind()],
    darkMode: "class",
    ...customConfig,
  });
  return tw;
}

export { install, tw, css, cx, keyframes, injectGlobal, presetAutoprefix, presetTailwind };
export default setupTwind;
EOF

cat > build.mjs <<'EOF'
import * as esbuild from "esbuild";
import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";

function exactExternalsPlugin(exactList) {
  const set = new Set(exactList);
  return {
    name: "exact-externals",
    setup(build) {
      if (set.size === 0) return;
      build.onResolve({ filter: /.*/ }, (args) => {
        if (set.has(args.path)) {
          return { path: args.path, external: true };
        }
        return null;
      });
    },
  };
}

const common = {
  bundle: true,
  format: "esm",
  target: ["es2022"],
  minify: true,
  legalComments: "none",
  define: {
    "process.env.NODE_ENV": '"production"',
    "global": "globalThis",
  },
};

const targets = [
  { name: "react", entry: "entries/react.js", out: "dist/react.mjs", exactExternal: [], tier: "core", version: "18.3.1" },
  { name: "react/jsx-runtime", entry: "entries/react-jsx-runtime.js", out: "dist/react-jsx-runtime.mjs", exactExternal: ["react"], tier: "core", version: "18.3.1" },
  { name: "react-dom", entry: "entries/react-dom.js", out: "dist/react-dom.mjs", exactExternal: ["react"], tier: "core", version: "18.3.1" },
  { name: "react-dom/client", entry: "entries/react-dom-client.js", out: "dist/react-dom-client.mjs", exactExternal: ["react", "react-dom"], tier: "core", version: "18.3.1" },
  { name: "twind", entry: "entries/twind.js", out: "dist/twind.mjs", exactExternal: [], tier: "core", version: "1.1.3" },
  { name: "lucide-react", entry: "node_modules/lucide-react/dist/esm/lucide-react.js", out: "dist/lucide-react.mjs", exactExternal: ["react"], tier: "extended", version: "0.468.0" },
  { name: "recharts", entry: "node_modules/recharts/es6/index.js", out: "dist/recharts.mjs", exactExternal: ["react", "react-dom", "react/jsx-runtime"], tier: "extended", version: "2.15.0" },
  { name: "d3", entry: "node_modules/d3/src/index.js", out: "dist/d3.mjs", exactExternal: [], tier: "extended", version: "7.9.0" },
  { name: "three", entry: "node_modules/three/build/three.module.js", out: "dist/three.mjs", exactExternal: [], tier: "extended", version: "0.170.0" },
  { name: "mermaid", entry: "node_modules/mermaid/dist/mermaid.esm.min.mjs", out: "dist/mermaid.mjs", exactExternal: [], tier: "extended", version: "11.4.1" },
];

const manifest = {
  schema_version: 1,
  built_at: new Date().toISOString(),
  packages: {},
  importmap: {},
};

function makeCjsExternalBanner(exactList) {
  if (!exactList || exactList.length === 0) return undefined;
  const imports = exactList
    .map((spec, idx) => `import __cjs_ext_${idx}__ from ${JSON.stringify(spec)};`)
    .join("");
  const entries = exactList
    .map((spec, idx) => `${JSON.stringify(spec)}:__cjs_ext_${idx}__`)
    .join(",");
  return {
    js: `${imports}const __cjs_ext_map__={${entries}};const require=(id)=>{if(Object.prototype.hasOwnProperty.call(__cjs_ext_map__,id))return __cjs_ext_map__[id];throw new Error('Dynamic require of "'+id+'" is not supported');};`,
  };
}

for (const t of targets) {
  const res = await esbuild.build({
    ...common,
    entryPoints: [t.entry],
    outfile: t.out,
    metafile: true,
    banner: t.tier === "core" ? makeCjsExternalBanner(t.exactExternal) : undefined,
    plugins: [exactExternalsPlugin(t.exactExternal)],
  });
  const buf = fs.readFileSync(t.out);
  const text = buf.toString("utf8");
  // Guard against self-referential circular ESM re-exports
  if (text.includes(`from"${t.name}"`) || text.includes(`from '${t.name}'`)) {
    throw new Error(`Circular self-import detected in ${t.out} for ${t.name}`);
  }
  const outMeta = Object.values(res.metafile.outputs)[0];
  if (!outMeta || !outMeta.exports || outMeta.exports.length === 0) {
    throw new Error(`Zero ESM exports detected in ${t.out}`);
  }
  const sha256 = crypto.createHash("sha256").update(buf).digest("hex");
  const file = path.basename(t.out);
  manifest.packages[t.name] = {
    file,
    version: t.version,
    tier: t.tier,
    size_bytes: buf.length,
    sha256,
    exports_count: outMeta.exports.length,
  };
  manifest.importmap[t.name] = `/_runtime/${file}`;
}

manifest.importmap["react/jsx-dev-runtime"] = "/_runtime/react-jsx-runtime.mjs";
manifest.importmap["@twind/core"] = "/_runtime/twind.mjs";
manifest.importmap["lucide"] = "/_runtime/lucide-react.mjs";

fs.writeFileSync("dist/manifest.json", JSON.stringify(manifest, null, 2) + "\n");
console.log("[builder-dist] Verified ESM packages:");
for (const [k, v] of Object.entries(manifest.packages)) {
  console.log(`  - ${k.padEnd(20)} ${v.file.padEnd(26)} ${(v.size_bytes / 1024).toFixed(1).padStart(8)} KiB  exports=${String(v.exports_count).padEnd(5)} (${v.tier})`);
}
EOF

node build.mjs

mkdir -p "$OUT_DIR"
cp -f dist/*.mjs dist/manifest.json "$OUT_DIR/"
echo "[builder-dist] Installed full offline runtime pack -> $OUT_DIR"

if [[ -n "$CORE_EMBED_DIR" ]]; then
  mkdir -p "$CORE_EMBED_DIR"
  cp -f dist/react.mjs dist/react-jsx-runtime.mjs dist/react-dom.mjs dist/react-dom-client.mjs dist/twind.mjs "$CORE_EMBED_DIR/"
  echo "[builder-dist] Synced core embedded runtime -> $CORE_EMBED_DIR"
fi
