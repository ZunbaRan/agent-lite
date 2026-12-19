#!/usr/bin/env bash
set -euo pipefail

# Build & package the static frontend bundle for Agent Lite's built-in
# Design & Office Studio ("artifact-studio" / oabridge).
#
# Upstream static editors & *-core models come from JimLiu/open-artifact
# (Apache-2.0). No Node.js is required at runtime on user machines; this
# script is only run at compile/update time by maintainers.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
UPSTREAM_DIR="${OPEN_ARTIFACT_UPSTREAM:-/Users/lu/.gemini/antigravity/brain/c5cd9de3-bcb2-46f6-97a3-23abd6f76bc5/scratch/open-artifact-upstream}"
OUT_DIR="${ROOT_DIR}/app/internal/modules/oabridge/assets"
BUILTIN_MOD_DIR="${ROOT_DIR}/app/internal/modules/oabridge/builtin_module"
VERIFY_HTML="${ROOT_DIR}/app/internal/modules/oabridge/verify_ui/index.html"

if [[ ! -d "${UPSTREAM_DIR}/packages/sheets-core" ]]; then
  echo "ERROR: OPEN_ARTIFACT_UPSTREAM not found at ${UPSTREAM_DIR}" >&2
  echo "Clone https://github.com/JimLiu/open-artifact (Apache-2.0) and run 'npm ci' first." >&2
  exit 1
fi

if [[ ! -f "${UPSTREAM_DIR}/dist/server/support.js" || ! -d "${UPSTREAM_DIR}/dist/server/editors/design" ]]; then
  echo "==> Building upstream support.js & static editors..."
  (
    cd "${UPSTREAM_DIR}"
    node scripts/build.mjs --only support
    node scripts/build.mjs --only editors
  )
fi

STAGE_DIR="$(mktemp -d)"
trap 'rm -rf "${STAGE_DIR}" "${UPSTREAM_DIR}/.agentlite-cores-entry.ts"' EXIT

echo "==> Bundling platform-neutral *-core models for pure-Go goja runtime..."
cat > "${UPSTREAM_DIR}/.agentlite-cores-entry.ts" <<'EOF'
import * as design from './packages/design-core/src/index.ts';
import * as designSystem from './packages/design-system-core/src/index.ts';
import * as slides from './packages/slides-core/src/index.ts';
import * as sheets from './packages/sheets-core/src/index.ts';

export {
  design,
  designSystem,
  slides,
  sheets,
};

export const whiteboard = {
  BOARD_META_PATH: 'board/meta',
  BOARD_INKS_PATH: 'board/inks',
  checkBoardDocuments(docs: Map<string, Record<string, unknown>>, opts?: { describe?: (p: string) => string; blobExists?: (id: string) => boolean }) {
    const desc = opts?.describe ?? ((p: string) => `db/${p}.json`);
    const findings: Array<{ path: string; level: 'error' | 'warning' | 'info'; message: string }> = [];
    const meta = docs.get('board/meta');
    if (!meta) {
      findings.push({ path: 'board/meta', level: 'error', message: `Missing ${desc('board/meta')}.` });
      return findings;
    }
    if (!Array.isArray(meta.order)) {
      findings.push({ path: 'board/meta', level: 'error', message: 'board/meta.order must be an array of element ids.' });
    }
    const validTypes = new Set(['shape', 'note', 'container', 'text', 'arrow', 'image', 'stroke']);
    for (const [docPath, doc] of docs.entries()) {
      if (!docPath.startsWith('elements/')) continue;
      const expectedId = docPath.slice('elements/'.length);
      if (typeof doc.type !== 'string' || !doc.type) {
        findings.push({ path: docPath, level: 'error', message: 'Element is missing a string "type".' });
        continue;
      }
      if (!validTypes.has(doc.type)) {
        findings.push({ path: docPath, level: 'error', message: `Unsupported whiteboard element type "${String(doc.type)}" (expected shape, note, container, text, arrow, image, or stroke).` });
      }
      if (doc.id !== undefined && doc.id !== expectedId) {
        findings.push({ path: docPath, level: 'warning', message: `Element id "${String(doc.id)}" differs from document path "${expectedId}".` });
      }
      if (doc.type === 'shape' && typeof doc.kind !== 'string') {
        findings.push({ path: docPath, level: 'error', message: 'Shape element requires string "kind" (e.g. "rect", "rounded", "ellipse", "diamond").' });
      }
      if (doc.type === 'arrow') {
        for (const epKey of ['from', 'to'] as const) {
          const ep = doc[epKey];
          if (typeof ep === 'string') {
            if (!docs.has(`elements/${ep}`)) {
              findings.push({ path: docPath, level: 'warning', message: `Arrow ${epKey} references missing element "${ep}".` });
            }
          } else if (!Array.isArray(ep) || ep.length !== 2) {
            findings.push({ path: docPath, level: 'error', message: `Arrow requires "${epKey}" as an element id string or [x, y] coordinate pair.` });
          }
        }
      }
      if (doc.type === 'image' && typeof doc.src === 'string' && opts?.blobExists) {
        const m = /^\/?_blob\/([0-9a-f]{32})$/.exec(doc.src);
        if (m && !opts.blobExists(m[1]!)) {
          findings.push({ path: docPath, level: 'error', message: `Image upload ${doc.src} does not exist.` });
        }
      }
    }
    return findings;
  },
};
EOF

(
  cd "${UPSTREAM_DIR}"
  npx esbuild .agentlite-cores-entry.ts \
    --bundle \
    --target=es2020 \
    --format=iife \
    --global-name=__OACores \
    --minify \
    --outfile="${STAGE_DIR}/oa_cores.bundle.js"
)

echo "==> Staging 5 Apache-2.0 editors + clean-room Verify viewer + LICENSE/NOTICE..."
mkdir -p "${STAGE_DIR}/editors/verify" "${OUT_DIR}" "${BUILTIN_MOD_DIR}"
cp "${UPSTREAM_DIR}/dist/server/support.js" "${STAGE_DIR}/support.js"
for editor in design design-system slides sheets whiteboard; do
  cp -R "${UPSTREAM_DIR}/dist/server/editors/${editor}" "${STAGE_DIR}/editors/${editor}"
done
cp "${VERIFY_HTML}" "${STAGE_DIR}/editors/verify/index.html"
cp "${UPSTREAM_DIR}/LICENSE" "${STAGE_DIR}/LICENSE"
cp "${UPSTREAM_DIR}/NOTICE" "${STAGE_DIR}/NOTICE"
cp "${UPSTREAM_DIR}/LICENSE" "${BUILTIN_MOD_DIR}/LICENSE"
cp "${UPSTREAM_DIR}/NOTICE" "${BUILTIN_MOD_DIR}/NOTICE"

rm -f "${OUT_DIR}/assets.zip"
(
  cd "${STAGE_DIR}"
  find . -name '.DS_Store' -delete
  zip -9 -q -r "${OUT_DIR}/assets.zip" \
    support.js \
    oa_cores.bundle.js \
    LICENSE \
    NOTICE \
    editors
)

echo "==> Packaged ${OUT_DIR}/assets.zip ($(du -h "${OUT_DIR}/assets.zip" | awk '{print $1}'))"
