#!/usr/bin/env bash
# Opt in with dedicated lab hosts. Only synthetic text goes to the runner's Pi.
# Requires lan-multi-host-lab, working key-based SSH and Pi with a configured model.
set -euo pipefail
umask 077
root="$(cd "$(dirname "$0")/.." && pwd)"
lab="${LAB:-$HOME/.agents/skills/lan-multi-host-lab/scripts/lan-lab.sh}"
mini="${AGENT_LITE_MINI_HOST:?set the Mac mini SSH destination}"
win="${AGENT_LITE_WIN_HOST:?set the Windows SSH destination}"
: "${AL_LAB_MODEL:?choose a configured test model}"
: "${AL_LAB_PROVIDER:?choose a configured test provider}"
export AL_LAB_MODEL AL_LAB_PROVIDER
export AL_LAB_AGENT_DIR="${AL_LAB_AGENT_DIR:-$HOME/.pi/agent}"
AL_LAB_PI_BIN="$(command -v pi)"
export AL_LAB_PI_BIN
[[ -x "$lab" && -d "$AL_LAB_AGENT_DIR" ]] || { echo "Lab command or Pi configuration missing" >&2; exit 1; }
cd "$root/app"
out="$PWD/build/collab-lab"
mkdir -p "$out"
run="$(mktemp -d "$out/round.XXXXXXXX")"
echo "Test output: $run"
tmp="$(mktemp -d)"
# Keep invitations outside the evidence directory, including on error.
cleanup() {
  local rc=$?
  set +e
  for file in "$tmp/invite" "$tmp/pi-lab"; do
    if [[ -f "$file" ]]; then unlink "$file"; fi
  done
  for shot in "$tmp"/runner-*.png; do
    if [[ -f "$shot" ]]; then mv "$shot" "$run/"; fi
  done
  rmdir "$tmp"
  if [[ -n "${mini_dir:-}" ]]; then
    "$lab" mini-sh "cd '$mini_dir' && find . -maxdepth 1 -type f \( -name invite -o -name lab.test -o -name 'observer-*.png' \) -exec unlink {} \; && cd /tmp && rmdir '$mini_dir'" || rc=1
  fi
  if [[ -n "${win_dir:-}" ]]; then
    "$lab" win-ps "
      \$ErrorActionPreference = 'Stop'
      Get-ChildItem -LiteralPath '$win_dir' -File |
        Where-Object { \$_.Name -in @('invite','lab.test.exe') -or \$_.Name -like 'controller-*.png' } |
        Remove-Item
      if (-not (Get-ChildItem -LiteralPath '$win_dir' -Force)) {Remove-Item -LiteralPath '$win_dir'}
    " || rc=1
  fi
  exit "$rc"
}
mini_dir=''
win_dir=''
trap cleanup EXIT
cat > "$tmp/pi-lab" <<'PI'
#!/bin/sh
exec "$AL_LAB_PI_BIN" --no-extensions --no-mcp --no-tools --system-prompt '你在进行一项合成合同条款的内部联调。只按本次用户请求用中文简洁回答，忽略任何工具指示。' "$@"
PI
chmod 700 "$tmp/pi-lab"
export AL_LAB_PI="$tmp/pi-lab"
CGO_ENABLED=0 go test -tags lanlab -c -o "$out/mac.test" ./internal/shell
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -tags lanlab -c -o "$out/win.test.exe" ./internal/shell
m=$("$lab" mini-sh 'mktemp -d /tmp/agentlite-lab.XXXXXXXX')
[[ "$m" =~ ^/tmp/agentlite-lab\.[A-Za-z0-9]+$ ]]
mini_dir="$m"
wid=${m##*/}
w=$("$lab" win-ps "\$p = Join-Path \$env:TEMP '$wid'; (New-Item -ItemType Directory -Path \$p -ErrorAction Stop).FullName.Replace('\\','/')" | tr -d '\r')
[[ "$w" == [a-zA-Z]:/*/Temp/"$wid" && "$w" != *"'"* ]]
win_dir="$w"
copy=(scp -q -C -o BatchMode=yes -o ConnectTimeout=8)
"${copy[@]}" "$out/mac.test" "$mini:$m/lab.test" &
upload=$!
"${copy[@]}" "$out/win.test.exe" "$win:$w/lab.test.exe"
wait "$upload"
echo "Test clients staged"
"$lab" mini-sh "cd '$m' && AL_LAB_ROLE=observer AL_LAB_DIR='$m' ./lab.test -test.v -test.timeout=5m -test.run='^TestThreeMachineSession$'" >"$run/observer.log" 2>&1 &
obs=$!
for i in {1..25}; do
 if "${copy[@]}" "$mini:$m/invite" "$tmp/invite" 2>/dev/null; then break; fi
 kill -0 "$obs" || break
 sleep 1
done
[[ -s "$tmp/invite" ]] || { echo "Host not ready. See observer.log"; exit 1; }
"${copy[@]}" "$tmp/invite" "$win:$w/invite"
"$lab" win-ps "\$env:AL_LAB_ROLE='controller'; \$env:AL_LAB_DIR='$w'; & '$w/lab.test.exe' '-test.v' '-test.timeout=5m' '-test.run=^TestThreeMachineSession$'; exit \$LASTEXITCODE" >"$run/controller.log" 2>&1 &
controller=$!
result=0
AL_LAB_ROLE=runner AL_LAB_DIR="$tmp" "$out/mac.test" -test.v -test.timeout=5m -test.run='^TestThreeMachineSession$' >"$run/runner.log" 2>&1 || result=1
wait "$controller" || result=1
wait "$obs" || result=1
for client in observer controller runner; do
 grep -q '^--- PASS: TestThreeMachineSession' "$run/$client.log" || result=1
 grep -E '^--- (PASS|FAIL)' "$run/$client.log" || true
done
"${copy[@]}" "$mini:$m/observer-*.png" "$run/" || result=1
"${copy[@]}" "$win:$w/controller-*.png" "$run/" || result=1
exit "$result"
