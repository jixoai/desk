#!/bin/bash
# 打包 fde2e desk 并安装到 /Applications。
#
# 用法：
#   apps/fde2e-desk/scripts/install-app.sh
#
# 打包是离线的（用 nsh 自带的预编译运行时），不编译 Rust。

set -euo pipefail

APP_DIR="$(cd "$(dirname "$0")/.." && pwd)"
OUT_DIR="$APP_DIR/.nsh/out"
TARGET_APP="/Applications/fde2e desk.app"

cd "$APP_DIR"

echo "==> 打包（macos, ad-hoc 签名）"
nsh package --target macos -o "$OUT_DIR"

BUILT_APP="$(find "$OUT_DIR" -maxdepth 2 -name '*.app' -type d | head -1)"
if [ -z "$BUILT_APP" ]; then
  echo "打包失败：没找到 .app" >&2
  exit 1
fi
echo "==> 产物：$BUILT_APP"

if [ -d "$TARGET_APP" ]; then
  echo "==> 替换旧的 $TARGET_APP"
  rm -rf "$TARGET_APP"
fi
ditto "$BUILT_APP" "$TARGET_APP"

echo "==> 注册到 LaunchServices"
LSREGISTER="/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
"$LSREGISTER" -f "$TARGET_APP" || true

echo
echo "已安装：$TARGET_APP"
echo "打开方式：open -a \"fde2e desk\"    或在启动台里点图标"
