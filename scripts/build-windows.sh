#!/usr/bin/env bash
set -euo pipefail

# Build Agent Lite Desktop Client + CLI for Windows (windows/amd64).
# Can be run directly on macOS/Linux (zero-CGO cross-compile -> portable zip)
# or on Windows (also builds the NSIS setup installer .exe).
#
# Usage:
#   ./scripts/build-windows.sh                  # build Agent Lite.exe + agent-lite.exe + portable .zip
#   ./scripts/build-windows.sh --with-installer # also build NSIS setup .exe (default on Windows)

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
APP_DIR="$ROOT_DIR/app"
OUT_DIR="$APP_DIR/build/windows-amd64"

HOST_OS="$(uname -s 2>/dev/null || echo Unknown)"
SKIP_INSTALLER=1
case "$HOST_OS" in
  MINGW*|MSYS*|CYGWIN*|Windows_NT) SKIP_INSTALLER=0 ;;
esac

for arg in "$@"; do
  case "$arg" in
    --with-installer) SKIP_INSTALLER=0 ;;
    --skip-installer) SKIP_INSTALLER=1 ;;
  esac
done

cd "$APP_DIR"
VERSION="$(sed -nE 's/^[[:space:]]*"version":[[:space:]]*"([^"]+)".*/\1/p' mygo.json | head -n 1)"
if [[ -z "$VERSION" ]]; then
  echo "ERROR: could not read version from app/mygo.json" >&2
  exit 1
fi

export MYGO_INSPECTOR="${MYGO_INSPECTOR:-1}"
if [[ "$SKIP_INSTALLER" == "1" ]]; then
  echo "→ Building Agent Lite GUI for windows/amd64 (portable, skip NSIS installer)..."
  go tool mygo build -platform windows/amd64 -skip-installer
else
  echo "→ Building Agent Lite GUI + NSIS installer for windows/amd64..."
  go tool mygo build -platform windows/amd64
fi

echo "→ Building agent-lite.exe CLI for windows/amd64..."
mkdir -p "$OUT_DIR"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o "$OUT_DIR/agent-lite.exe" ./cmd/agent-lite

ZIP_NAME="agent-lite-${VERSION}-windows-amd64.zip"
ZIP_PATH="$APP_DIR/build/$ZIP_NAME"
rm -f "$ZIP_PATH"

echo "→ Packaging portable archive build/$ZIP_NAME..."
python3 - "$OUT_DIR" "$ZIP_PATH" <<'PY'
import os, sys, zipfile
src_dir, zip_path = sys.argv[1], sys.argv[2]
skip_prefixes = ("agent-lite-setup-",)
with zipfile.ZipFile(zip_path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
    for root, _, files in os.walk(src_dir):
        for fn in sorted(files):
            if fn == ".mygo-files" or fn.startswith(skip_prefixes):
                continue
            full = os.path.join(root, fn)
            rel = os.path.relpath(full, src_dir)
            zf.write(full, os.path.join("Agent Lite", rel))
print(f"  ✓ Created {zip_path} ({os.path.getsize(zip_path) / (1024*1024):.1f} MB)")
PY
