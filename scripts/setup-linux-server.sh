#!/usr/bin/env bash
# Provision a Linux server for `agent-lite serve` hybrid sandboxing:
#   - Linux kernel primitives: bubblewrap (bwrap), socat, ripgrep (rg)
#   - Node.js >= 20.10 (Node 22 LTS) + @anthropic-ai/sandbox-runtime (srt)
#   - Ubuntu 24.04+ AppArmor profile for unprivileged bwrap user namespaces
#   - Optional systemd service (`--systemd`)
set -euo pipefail

DATA_DIR="${AGENT_LITE_DATA_DIR:-/var/lib/agent-lite/team-server}"
LISTEN_ADDR="${AGENT_LITE_LISTEN:-:19880}"
SERVER_NAME="${AGENT_LITE_SERVER_NAME:-Agent Lite Linux Server}"
BIN_PATH="${AGENT_LITE_BIN:-$(command -v agent-lite || true)}"
INSTALL_SYSTEMD=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --data-dir)
      DATA_DIR="$2"
      shift 2
      ;;
    --bin)
      BIN_PATH="$2"
      shift 2
      ;;
    --listen)
      LISTEN_ADDR="$2"
      shift 2
      ;;
    --name)
      SERVER_NAME="$2"
      shift 2
      ;;
    --systemd)
      INSTALL_SYSTEMD=1
      shift
      ;;
    *)
      echo "Usage: $0 [--data-dir /path] [--bin /path/to/agent-lite] [--listen :19880] [--name 'Server'] [--systemd]" >&2
      exit 2
      ;;
  esac
done

if [[ "$(uname -s)" != "Linux" ]]; then
  echo "error: setup-linux-server.sh targets Linux servers (detected $(uname -s))." >&2
  exit 1
fi

SUDO=""
if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
  if command -v sudo >/dev/null 2>&1; then
    SUDO="sudo"
  else
    echo "error: root or sudo is required to install OS packages." >&2
    exit 1
  fi
fi

need_node22() {
  if ! command -v node >/dev/null 2>&1 || ! command -v npm >/dev/null 2>&1; then
    return 0
  fi
  local ver major minor
  ver="$(node -p 'process.versions.node' 2>/dev/null || echo '0.0.0')"
  major="${ver%%.*}"
  minor="$(echo "$ver" | cut -d. -f2)"
  if [[ "$major" -lt 20 ]] || { [[ "$major" -eq 20 ]] && [[ "$minor" -lt 10 ]]; }; then
    return 0
  fi
  return 1
}

echo "==> [1/4] Installing Linux sandbox & runtime packages (bubblewrap, socat, ripgrep, git, curl)…"
if command -v apt-get >/dev/null 2>&1; then
  $SUDO apt-get update -y
  $SUDO apt-get install -y bubblewrap socat ripgrep git curl ca-certificates gnupg
  if need_node22; then
    echo "==> Installing Node.js 22 LTS via NodeSource…"
    curl -fsSL https://deb.nodesource.com/setup_22.x | $SUDO -E bash -
    $SUDO apt-get install -y nodejs
  fi
elif command -v dnf >/dev/null 2>&1; then
  $SUDO dnf install -y bubblewrap socat ripgrep git curl ca-certificates
  if need_node22; then
    $SUDO dnf install -y nodejs npm
  fi
elif command -v pacman >/dev/null 2>&1; then
  $SUDO pacman -Sy --noconfirm bubblewrap socat ripgrep git curl ca-certificates nodejs npm
elif command -v apk >/dev/null 2>&1; then
  $SUDO apk add --no-cache bash bubblewrap socat ripgrep git curl ca-certificates nodejs npm
else
  echo "warning: unknown package manager; verify bubblewrap, socat, ripgrep, node (>=20.10), and npm are installed." >&2
fi

echo "==> [2/4] Checking Ubuntu 24.04+ AppArmor user-namespace policy for bwrap…"
if [[ -f /proc/sys/kernel/apparmor_restrict_unprivileged_userns ]] && \
   [[ "$(cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns 2>/dev/null || echo 0)" == "1" ]]; then
  BWRAP_REAL="$(readlink -f "$(command -v bwrap)")"
  if ! bwrap --unshare-user --ro-bind / / true >/dev/null 2>&1; then
    echo "==> Installing AppArmor userns profile for ${BWRAP_REAL} (/etc/apparmor.d/bwrap)…"
    $SUDO tee /etc/apparmor.d/bwrap >/dev/null <<EOF
abi <abi/4.0>,
include <tunables/global>

profile bwrap ${BWRAP_REAL} flags=(unconfined) {
  userns,
  include if exists <local/bwrap>
}
EOF
    if command -v apparmor_parser >/dev/null 2>&1; then
      $SUDO apparmor_parser -r /etc/apparmor.d/bwrap
    fi
  fi
fi

echo "==> [3/4] Provisioning @anthropic-ai/sandbox-runtime in ${DATA_DIR}…"
$SUDO mkdir -p "${DATA_DIR}"
if [[ "${INSTALL_SYSTEMD}" -eq 1 ]]; then
  if ! id -u agentlite >/dev/null 2>&1; then
    $SUDO useradd --system --create-home --home-dir /var/lib/agent-lite --shell /usr/sbin/nologin agentlite
  fi
  $SUDO chown -R agentlite:agentlite "$(dirname "${DATA_DIR}")" "${DATA_DIR}"
else
  $SUDO chown -R "$(id -un):$(id -gn)" "${DATA_DIR}"
fi

if [[ -n "${BIN_PATH}" && -x "${BIN_PATH}" ]]; then
  if [[ "${INSTALL_SYSTEMD}" -eq 1 ]]; then
    $SUDO -u agentlite "${BIN_PATH}" --data-dir "${DATA_DIR}" serve --install-sandbox
  else
    "${BIN_PATH}" --data-dir "${DATA_DIR}" serve --install-sandbox
  fi
else
  echo "==> agent-lite binary not yet specified; installing @anthropic-ai/sandbox-runtime@0.0.84 directly…"
  mkdir -p "${DATA_DIR}/sandbox-runtime"
  npm install --prefix "${DATA_DIR}/sandbox-runtime" --no-audit --no-fund @anthropic-ai/sandbox-runtime@0.0.84
fi

if [[ "${INSTALL_SYSTEMD}" -eq 1 ]]; then
  if [[ -z "${BIN_PATH}" || ! -x "${BIN_PATH}" ]]; then
    echo "error: --systemd requires --bin /path/to/agent-lite (or agent-lite in PATH)." >&2
    exit 1
  fi
  echo "==> [4/4] Installing systemd unit /etc/systemd/system/agent-lite-serve.service…"
  $SUDO tee /etc/systemd/system/agent-lite-serve.service >/dev/null <<EOF
[Unit]
Description=Agent Lite Hybrid Cloud Server (Go + SRT Linux Sandbox)
After=network-online.target tailscaled.service
Wants=network-online.target

[Service]
Type=simple
User=agentlite
Group=agentlite
WorkingDirectory=/var/lib/agent-lite
ExecStart=${BIN_PATH} --data-dir ${DATA_DIR} serve --listen ${LISTEN_ADDR} --name "${SERVER_NAME}" --server-shell on --sandbox-driver srt
Restart=on-failure
RestartSec=3
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
  $SUDO systemctl daemon-reload
  $SUDO systemctl enable --now agent-lite-serve.service
  $SUDO systemctl status --no-pager agent-lite-serve.service || true
else
  echo "==> [4/4] Done. Start the hybrid Linux server with:"
  echo "  ${BIN_PATH:-agent-lite} --data-dir ${DATA_DIR} serve --listen ${LISTEN_ADDR} --server-shell on --sandbox-driver srt"
fi
