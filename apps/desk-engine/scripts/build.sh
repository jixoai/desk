#!/bin/bash
# 构建 desk-engine.app 与 relay-engine 内核。
#
# 产物布局（稳定 launcher + 版本化内核，ADR-4）：
#   .nsh/out/desk-engine.app/Contents/
#     MacOS/desk-engine                       ← 稳定主可执行（TCC 绑定它）
#     MacOS/relay-engine-<ver>                ← 可随版本替换（版本化文件名，避免嵌套 bundle）
#     Resources/viewer/{index.html,viewer.js}  ← 内嵌 viewer 资源
#     Info.plist                              ← dev.fde2e.engine
#
# 用法：apps/desk-engine/scripts/build.sh [--out-dir DIR]
set -euo pipefail

APP_DIR="$(cd "$(dirname "$0")/.." && pwd)"
REPO_ROOT="$(cd "$APP_DIR/../.." && pwd)"
OUT_DIR="$APP_DIR/.nsh/out"
VERSION="$("${NODE:-node}" -p "require('$REPO_ROOT/packages/agent/package.json').version")"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --out-dir) OUT_DIR="${2:-}"; shift 2 ;;
    -h|--help) sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "未知参数：$1" >&2; exit 2 ;;
  esac
done

mkdir -p "$OUT_DIR"
APP="$OUT_DIR/desk-engine.app"
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources/viewer"

echo "==> 编译 relay-engine（内核 ${VERSION}）"
make -C "$REPO_ROOT/engine" -j"$(sysctl -n hw.ncpu)" ENGINE_VERSION="${VERSION}" relay-engine
cp "$REPO_ROOT/engine/relay-engine" "$APP/Contents/MacOS/relay-engine-${VERSION}"
chmod 755 "$APP/Contents/MacOS/relay-engine-${VERSION}"

echo "==> 构建 viewer 资源"
"${NODE:-node}" "$REPO_ROOT/apps/desk-engine/scripts/build-viewer.mjs" "$APP/Contents/Resources/viewer"

echo "==> 编译 desk-engine（launcher）"
clang -fobjc-arc -O2 -mmacosx-version-min=12.3 \
  -Wall -Wextra \
  -o "$APP/Contents/MacOS/desk-engine" "$APP_DIR/src/desk-engine.m" \
  -framework Foundation -framework AppKit -framework CoreGraphics -framework ApplicationServices -framework IOKit -framework Security
chmod 755 "$APP/Contents/MacOS/desk-engine"
cp "$APP_DIR/Info.plist" "$APP/Contents/Info.plist"

mkdir -p "$APP/Contents/Resources/licenses"
cp "$REPO_ROOT/engine/LICENSE" "$APP/Contents/Resources/licenses/engine-LICENSE.txt"
cp "$REPO_ROOT/engine/THIRD-PARTY-NOTICES.md" "$APP/Contents/Resources/licenses/engine-THIRD_PARTY_NOTICES.md"

echo "==> 签名（ad-hoc；Developer ID 深签在 sign-notarize 阶段）"
ENT="$APP_DIR/Resources/desk-engine.entitlements"
codesign --force --options runtime --sign - --entitlements "$ENT" "$APP/Contents/MacOS/relay-engine-${VERSION}" 2>/dev/null || true
codesign --force --options runtime --sign - --entitlements "$ENT" "$APP" 2>/dev/null || codesign --force --sign - --entitlements "$ENT" "$APP"
codesign --verify --deep --strict "$APP"

echo "==> 产物：$APP"
