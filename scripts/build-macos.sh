#!/usr/bin/env bash
set -euo pipefail

# Build Agent Lite for macOS with a stable local or Developer ID code-signing
# identity when present in Keychain (so macOS TCC permissions persist across
# in-place updates instead of resetting on every rebuild).
#
# Usage:
#   ./scripts/build-macos.sh            # build signed .app + .dmg
#   ./scripts/build-macos.sh --install  # build + in-place ditto update + relaunch

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
APP_DIR="$ROOT_DIR/app"
INSTALL=0
FORCE_FG=0
for arg in "$@"; do
  case "$arg" in
    --install) INSTALL=1 ;;
    --foreground) FORCE_FG=1 ;;
  esac
done

IDENT="${AGENT_LITE_SIGN_IDENTITY:-}"
if [[ -z "$IDENT" ]]; then
  if security find-identity -v -p codesigning 2>/dev/null | grep -q '"Developer ID Application:'; then
    IDENT="$(security find-identity -v -p codesigning 2>/dev/null | awk -F'"' '/Developer ID Application:/ {print $2; exit}')"
  elif security find-identity -v -p codesigning 2>/dev/null | grep -q '"Agent Lite Dev"'; then
    IDENT="Agent Lite Dev"
  fi
fi

cd "$APP_DIR"
# Keep MyGo's built-in Native UI Inspector (Elements / Styles / 120-frame Performance / Issues)
# available via Opt+Cmd+I / F12 and Developer Mode unless explicitly disabled with MYGO_INSPECTOR=0.
export MYGO_INSPECTOR="${MYGO_INSPECTOR:-1}"
if [[ -n "$IDENT" ]]; then
  echo "→ Signing with identity: $IDENT (MYGO_INSPECTOR=$MYGO_INSPECTOR)"
  go tool mygo build -sign "$IDENT"
else
  echo "→ No valid Code Signing identity found; falling back to ad-hoc signing (MYGO_INSPECTOR=$MYGO_INSPECTOR)"
  go tool mygo build
fi

# Bundle heavy extended Builder offline vendor packs (d3, three, mermaid) into
# Contents/Resources/builder-dist when available on the build host; lucide-react
# and recharts are already embedded directly inside the Go binary.
HOST_BUILDER_DIST="${AGENTLITE_BUILDER_DIST:-$HOME/.agent_lite/builder-dist}"
APP_BUNDLE="$APP_DIR/build/darwin-arm64/Agent Lite.app"
if [[ -d "$HOST_BUILDER_DIST" && -d "$APP_BUNDLE" ]]; then
  RES_DIST="$APP_BUNDLE/Contents/Resources/builder-dist"
  mkdir -p "$RES_DIST"
  COPIED_EXT=0
  for pkg in d3.mjs three.mjs mermaid.mjs; do
    if [[ -f "$HOST_BUILDER_DIST/$pkg" ]]; then
      install -m 0644 "$HOST_BUILDER_DIST/$pkg" "$RES_DIST/$pkg"
      COPIED_EXT=1
    fi
  done
  if [[ "$COPIED_EXT" == "1" ]]; then
    echo "→ Bundled extended Builder vendor packs (d3/three/mermaid) into Resources/builder-dist"
    if [[ -n "$IDENT" ]]; then
      codesign --force --options runtime --sign "$IDENT" "$APP_BUNDLE" || true
    else
      codesign --force --sign - "$APP_BUNDLE" || true
    fi
  fi
fi

echo "→ Building agent-lite CLI binary..."
mkdir -p "$APP_DIR/build/darwin-arm64"
go build -o "$APP_DIR/build/darwin-arm64/agent-lite" ./cmd/agent-lite
if [[ -n "$IDENT" ]]; then
  codesign --force --options runtime --sign "$IDENT" "$APP_DIR/build/darwin-arm64/agent-lite" || true
fi

if [[ "$INSTALL" == "1" ]]; then
  echo "→ Updating /Applications/Agent Lite.app in-place via ditto..."
  FRONT_APP="$(osascript -e 'tell application "System Events" to get name of first application process whose frontmost is true' 2>/dev/null || true)"
  pkill -x "Agent Lite" || true
  for _ in 1 2 3 4 5; do
    pgrep -x "Agent Lite" >/dev/null 2>&1 || break
    sleep 0.3
  done
  if pgrep -x "Agent Lite" >/dev/null 2>&1; then
    pkill -9 -x "Agent Lite" || true
    sleep 0.5
  fi
  ditto "$APP_DIR/build/darwin-arm64/Agent Lite.app" "/Applications/Agent Lite.app"
  rm -f "/Applications/Agent Lite.app/Contents/MacOS/agent-lite-cli" "$HOME/.local/bin/agent-lite"
  install -m 0755 "$APP_DIR/build/darwin-arm64/agent-lite" "/Applications/Agent Lite.app/Contents/MacOS/agent-lite-cli"
  if [[ -n "$IDENT" ]]; then
    codesign --force --options runtime --sign "$IDENT" "/Applications/Agent Lite.app/Contents/MacOS/agent-lite-cli" || true
    codesign --force --options runtime --sign "$IDENT" "/Applications/Agent Lite.app" || true
  else
    codesign --force --sign - "/Applications/Agent Lite.app/Contents/MacOS/agent-lite-cli" || true
    codesign --force --sign - "/Applications/Agent Lite.app" || true
  fi
  mkdir -p "$HOME/.local/bin"
  install -m 0755 "$APP_DIR/build/darwin-arm64/agent-lite" "$HOME/.local/bin/agent-lite"
  if [[ "$FORCE_FG" == "1" || "$FRONT_APP" == "Agent Lite" ]]; then
    open "/Applications/Agent Lite.app"
  else
    echo "→ Relaunching Agent Lite silently in background (preserving active app: ${FRONT_APP:-other})..."
    open -g -j --env AGENT_LITE_BG_LAUNCH=1 "/Applications/Agent Lite.app"
  fi
fi
