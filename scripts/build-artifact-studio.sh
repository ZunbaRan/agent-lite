#!/usr/bin/env bash
set -euo pipefail

# Pure-Go Zero-Bloat Verifier for Agent Lite's Self-Owned Design & Office Studio
# ("artifact-studio" / oabridge v2.0.0).
#
# Both `./scripts/build-artifact-studio.sh` and `./scripts/build-artifact-studio.sh --verify`
# validate with ZERO Node.js or external repository dependencies that:
# 1. Legacy upstream bloat (`assets.zip`, `cores_vm.go`, `wasm_sheets.go`, `studio-web`,
#    and `wazero` in `app/go.mod`) has been completely removed.
# 2. All 7 clean-room self-owned `*_ui/index.html` editors exist and total < 900 KB.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OABRIDGE_DIR="${ROOT_DIR}/app/internal/modules/oabridge"
GO_MOD="${ROOT_DIR}/app/go.mod"

verify_zero_bloat() {
  local forbidden_paths=(
    "${OABRIDGE_DIR}/assets/assets.zip"
    "${OABRIDGE_DIR}/assets"
    "${OABRIDGE_DIR}/cores_vm.go"
    "${OABRIDGE_DIR}/wasm_sheets.go"
    "${ROOT_DIR}/studio-web"
  )

  for p in "${forbidden_paths[@]}"; do
    if [[ -e "${p}" ]]; then
      echo "ERROR: legacy Studio bloat path still exists: ${p}" >&2
      exit 1
    fi
  done

  if [[ ! -s "${GO_MOD}" ]]; then
    echo "ERROR: missing ${GO_MOD}" >&2
    exit 1
  fi
  if grep -i "wazero" "${GO_MOD}" | grep -qv "// indirect"; then
    echo "ERROR: ${GO_MOD} still has a direct wazero requirement" >&2
    exit 1
  fi
  if command -v go >/dev/null 2>&1; then
    local oa_deps
    oa_deps="$(cd "${ROOT_DIR}/app" && go list -deps ./internal/modules/oabridge/...)"
    if grep -Eiq 'wazero|dop251/goja' <<<"${oa_deps}"; then
      echo "ERROR: oabridge still depends on wazero or goja" >&2
      exit 1
    fi
  fi

  local ui_files=(
    "${OABRIDGE_DIR}/docscore/docs_ui/index.html"
    "${OABRIDGE_DIR}/sheetscore/sheets_ui/index.html"
    "${OABRIDGE_DIR}/wbcore/wb_ui/index.html"
    "${OABRIDGE_DIR}/designcore/design_ui/index.html"
    "${OABRIDGE_DIR}/slidescore/slides_ui/index.html"
    "${OABRIDGE_DIR}/dscore/ds_ui/index.html"
    "${OABRIDGE_DIR}/verify_ui/index.html"
  )

  local total_bytes=0
  for f in "${ui_files[@]}"; do
    if [[ ! -s "${f}" ]]; then
      echo "ERROR: missing or empty self-owned Studio editor: ${f}" >&2
      exit 1
    fi
    local sz
    sz="$(wc -c < "${f}" | tr -d '[:space:]')"
    total_bytes=$((total_bytes + sz))
  done

  for aux in \
    "${OABRIDGE_DIR}/designcore/support.js" \
    "${OABRIDGE_DIR}/builtin_module/module.json" \
    "${OABRIDGE_DIR}/builtin_module/SKILL.md" \
    "${OABRIDGE_DIR}/builtin_module/NOTICE"; do
    if [[ ! -s "${aux}" ]]; then
      echo "ERROR: missing or empty required Studio module asset: ${aux}" >&2
      exit 1
    fi
  done

  local max_bytes=$((900 * 1024))
  if (( total_bytes >= max_bytes )); then
    echo "ERROR: 7 Studio editors total ${total_bytes} bytes (>= ${max_bytes} bytes / 900 KB budget)" >&2
    exit 1
  fi

  local total_kb=$(( (total_bytes + 1023) / 1024 ))
  echo "OK: verified 7 self-owned Studio editors (${total_bytes} bytes / ~${total_kb} KB < 900 KB, zero assets.zip, zero wazero, zero Node.js)"
}

case "${1:-}" in
  ""|"--verify")
    verify_zero_bloat
    ;;
  *)
    echo "Usage: $0 [--verify]" >&2
    exit 1
    ;;
esac
