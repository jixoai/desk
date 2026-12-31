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

echo "==> 签名"
ENT="$APP_DIR/Resources/desk-engine.entitlements"
# 优先用本机 Developer ID（TCC 的 designated requirement 才能跨重打包稳定）；
# 没有可用证书时才退回 ad-hoc（此时每次重打包都需要重新授权）。
SIGN_ID="${NSH_SIGN_IDENTITY:-}"
if [ -z "$SIGN_ID" ] || [ "$SIGN_ID" = "adhoc" ]; then
  DEFAULT_ID="Developer ID Application: kai liao (5ZB5F9Q2M9)"
  if security find-identity -v -p codesigning 2>/dev/null | grep -qF "$DEFAULT_ID"; then
    SIGN_ID="$DEFAULT_ID"
  else
    FOUND_ID="$(security find-identity -v -p codesigning 2>/dev/null | awk -F'"' '/Developer ID Application/ { print $2; exit }')"
    if [ -n "$FOUND_ID" ]; then SIGN_ID="$FOUND_ID"; else SIGN_ID="-"; fi
  fi
fi
if [ "$SIGN_ID" = "-" ]; then
  echo "    身份：ad-hoc（每次重打包都会让 TCC 授权失效）"
  codesign --force --options runtime --sign - --entitlements "$ENT" "$APP/Contents/MacOS/relay-engine-${VERSION}" 2>/dev/null || true
  codesign --force --options runtime --sign - --entitlements "$ENT" "$APP" 2>/dev/null || codesign --force --sign - --entitlements "$ENT" "$APP"
else
  echo "    身份：$SIGN_ID"
  KC_ARGS=()
  if [ -n "${CODESIGN_KEYCHAIN:-}" ]; then KC_ARGS=(--keychain "$CODESIGN_KEYCHAIN"); fi
  if [ "${#KC_ARGS[@]}" -gt 0 ]; then
    codesign --force --options runtime --timestamp "${KC_ARGS[@]}" --sign "$SIGN_ID" --entitlements "$ENT" "$APP/Contents/MacOS/relay-engine-${VERSION}"
    codesign --force --options runtime --timestamp "${KC_ARGS[@]}" --sign "$SIGN_ID" --entitlements "$ENT" "$APP"
  else
    codesign --force --options runtime --timestamp --sign "$SIGN_ID" --entitlements "$ENT" "$APP/Contents/MacOS/relay-engine-${VERSION}"
    codesign --force --options runtime --timestamp --sign "$SIGN_ID" --entitlements "$ENT" "$APP"
  fi
fi
codesign --verify --deep --strict "$APP"

echo "==> 产物：$APP"
