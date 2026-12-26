#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

RAW_TAG="${1:-}"
if [[ -z "$RAW_TAG" ]]; then
  RAW_TAG="$(sed -n 's/.*AppVersion = "\([^"]*\)".*/\1/p' internal/config/version.go | head -n 1)"
fi
if [[ -z "$RAW_TAG" ]]; then
  echo "ERROR: could not determine version from argument or internal/config/version.go" >&2
  exit 1
fi

VER="${RAW_TAG#v}"
TAG="v${VER}"
REPO="${GITHUB_REPO:-Baicaioo1/WhiteDesk}"

echo "==> Running pre-release race tests and README check..."
MACOSX_DEPLOYMENT_TARGET=12.3 go test -race -count=1 ./...
python3 scripts/sync_readme.py --check

echo "==> Building WhiteDesk ${TAG} (macOS Universal)..."
VERSION="$VER" sh ./build.sh --mac-only

DMG_OUT="dist/WhiteDesk-macOS-Universal.dmg"
ZIP_OUT="dist/WhiteDesk-macOS-Universal.zip"
test -s "$DMG_OUT"
test -s "$ZIP_OUT"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

if gh release view "$TAG" --repo "$REPO" >/dev/null 2>&1; then
  gh release download "$TAG" -p SHA256SUMS.txt --repo "$REPO" -D "$TMP_DIR" >/dev/null 2>&1 || true
fi
(cd dist && shasum -a 256 WhiteDesk-macOS-Universal.dmg WhiteDesk-macOS-Universal.zip > "$TMP_DIR/new.txt")
python3 - "$TMP_DIR/SHA256SUMS.txt" "$TMP_DIR/new.txt" "$TMP_DIR/merged.txt" << 'PYEOF'
import pathlib, sys
entries = {}
for p in sys.argv[1:3]:
    fp = pathlib.Path(p)
    if not fp.is_file():
        continue
    for raw in fp.read_text(encoding="utf-8", errors="ignore").splitlines():
        parts = raw.strip().split(None, 1)
        if len(parts) == 2 and len(parts[0]) == 64:
            name = parts[1].lstrip("*").strip()
            if name and name != "SHA256SUMS.txt":
                entries[name] = parts[0].lower()
pathlib.Path(sys.argv[3]).write_text(
    "\n".join(f"{entries[k]}  {k}" for k in sorted(entries)) + "\n",
    encoding="utf-8",
)
PYEOF
cp -f "$TMP_DIR/merged.txt" dist/SHA256SUMS.txt
cat dist/SHA256SUMS.txt

NOTES="$TMP_DIR/release-notes.md"
if ! python3 scripts/sync_readme.py --release-notes "$TAG" > "$NOTES" || [ ! -s "$NOTES" ]; then
  printf '## WhiteDesk %s\n\n' "$TAG" > "$NOTES"
fi
cat >> "$NOTES" <<'NOTES'

---

## 安装包下载

- **Windows 安装向导版**：`WhiteDesk-Windows-x64-Setup.exe`（自动创建开始菜单与桌面快捷方式）
- **Windows 单文件便携版**：`WhiteDesk-Windows-x64-Portable.exe`（免安装，双击即用）
- **macOS 通用安装镜像**：`WhiteDesk-macOS-Universal.dmg`（支持 Apple Silicon M1–M4 与 Intel 芯片，拖拽到「应用程序」即可）
- **macOS 便携压缩包**：`WhiteDesk-macOS-Universal.zip`
- **文件校验**：`SHA256SUMS.txt`

### 首次运行提示
- **Windows**：如用于远控管理员窗口（任务管理器/安装器）或开机无登录自动待命，可在界面一键开启「开启 SYSTEM 系统级最高权限」。
- **macOS**：由于本开源版使用本地 Ad-hoc 签名而非付费 Apple Developer 公证，首次打开若提示“无法验证开发者”，请在系统设置 →「隐私与安全性」底部点击「仍要打开」；替换新版后如权限开关已开但提示未生效，点击弹窗中的「清理旧记录并重新授权」或「我已开启，立即重启」即可。
NOTES

echo "==> Uploading macOS artifacts to ${REPO} Release ${TAG}..."
if gh release view "$TAG" --repo "$REPO" >/dev/null 2>&1; then
  gh release upload "$TAG" "$DMG_OUT" "$ZIP_OUT" dist/SHA256SUMS.txt --repo "$REPO" --clobber
  gh release edit "$TAG" --repo "$REPO" --title "WhiteDesk ${TAG}" --notes-file "$NOTES"
else
  gh release create "$TAG" "$DMG_OUT" "$ZIP_OUT" dist/SHA256SUMS.txt \
    --repo "$REPO" \
    --title "WhiteDesk ${TAG}" \
    --notes-file "$NOTES"
fi

echo "==> Done: https://github.com/${REPO}/releases/tag/${TAG}"
