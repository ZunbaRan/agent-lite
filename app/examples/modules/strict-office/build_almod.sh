#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../../../.." && pwd)"
OFFICE_DIST_SRC="${OFFICE_DIST_SRC:-/Users/lu/Documents/data/local/lanoffice/web/office-dist}"
OUT_PKG="${REPO_ROOT}/marketplace/packages/strict-office-1.0.0.almod"

if [[ ! -f "${OFFICE_DIST_SRC}/docs/index.html" ]]; then
  echo "ERROR: GenOffice static bundle not found at ${OFFICE_DIST_SRC}/docs/index.html" >&2
  echo "Set OFFICE_DIST_SRC=/path/to/office-dist and re-run." >&2
  exit 1
fi

mkdir -p "$(dirname "${OUT_PKG}")"

python3 - "${SCRIPT_DIR}" "${OFFICE_DIST_SRC}" "${OUT_PKG}" "${REPO_ROOT}" <<'PY'
import hashlib, json, os, sys, zipfile

mod_dir, dist_src, out_pkg, repo_root = sys.argv[1:5]

with zipfile.ZipFile(out_pkg, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=6) as zf:
    for rel in ["module.json", "SKILL.md", "LICENSE", "NOTICE", "web/index.html"]:
        full = os.path.join(mod_dir, rel)
        zf.write(full, rel)

    for root, dirs, files in os.walk(dist_src):
        dirs.sort()
        files.sort()
        for fn in files:
            if fn.startswith(".DS_Store"):
                continue
            full = os.path.join(root, fn)
            rel_inside = os.path.relpath(full, dist_src).replace(os.sep, "/")
            arcname = f"web/office-dist/{rel_inside}"
            zf.write(full, arcname)

with open(out_pkg, "rb") as f:
    raw = f.read()
sha = hashlib.sha256(raw).hexdigest()
size_bytes = len(raw)

# Update marketplace/index.json
mkt_index_path = os.path.join(repo_root, "marketplace", "index.json")
with open(mkt_index_path, "r", encoding="utf-8") as f:
    mkt = json.load(f)

entry_mkt = {
    "id": "strict-office",
    "name": "严谨 Office 协作套件",
    "author": "Agent Lite Official (Apache-2.0 · GenOffice)",
    "description": "基于 Apache-2.0 GenOffice 引擎与内网协作底座的高保真 Office 模块：支持复杂 Word (.docx) 红线修订与页边批注气泡、Excel (.xlsx)、PPT (.pptx)、PDF 原位无损编辑、三层渐进增量读取与内网 @Agent 楼中楼评论。",
    "tags": ["Office", "Word", "合同审阅", "OOXML", "局域网协作", "Apache-2.0"],
    "min_host_version": "0.10.0",
    "latest_version": "1.0.0",
    "releases": [
        {
            "version": "1.0.0",
            "min_host_version": "0.10.0",
            "download_url": "./packages/strict-office-1.0.0.almod",
            "sha256": sha,
            "size_bytes": size_bytes,
            "changelog": "首发可选安装包（不占用 12MB 基础安装包体积）：集成 GenOffice 四大渲染引擎（Docs/Sheets/Slides/PDF）、1.2s 自动保存、页边批注气泡无损写入、三层渐进增量读取与内网 @Agent 楼中楼评论。"
        }
    ]
}
mkt["modules"] = [m for m in mkt.get("modules", []) if m.get("id") != "strict-office"] + [entry_mkt]
with open(mkt_index_path, "w", encoding="utf-8") as f:
    json.dump(mkt, f, ensure_ascii=False, indent=2)
    f.write("\n")

print(f"Built {out_pkg} ({size_bytes} bytes, sha256={sha})")
PY
