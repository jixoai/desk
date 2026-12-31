#!/bin/bash
# 安装 desk-engine.app 到 /Applications（或用 DESK_ENGINE_INSTALL_DIR 指定的目录），
# 并注册到 LaunchServices，让 TCC 按 bundle id `dev.fde2e.engine` 识别权限。
#
# 用法：apps/desk-engine/scripts/install-engine-app.sh [--app <path>] [--dest <dir>]
set -euo pipefail

APP_DIR="$(cd "$(dirname "$0")/.." && pwd)"
APP=""
DEST_DIR="/Applications"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --app) APP="${2:-}"; shift 2 ;;
    --dest) DEST_DIR="${2:-}"; shift 2 ;;
    -h|--help) sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "未知参数：$1" >&2; exit 2 ;;
  esac
done

if [ -z "$APP" ]; then
  APP="$APP_DIR/.nsh/out/desk-engine.app"
fi
[ -d "$APP" ] || { echo "找不到 desk-engine.app：先跑 apps/desk-engine/scripts/build.sh" >&2; exit 1; }

TARGET="$DEST_DIR/desk-engine.app"
if [ "$(cd "$(dirname "$APP")" && pwd)/$(basename "$APP")" != "$(cd "$DEST_DIR" 2>/dev/null && pwd)/desk-engine.app" ]; then
  echo "==> 安装 desk-engine.app 到 $TARGET"
  # 替换已安装版本：先停掉旧 launcher，避免它继续占用控制口。
  pkill -f "desk-engine.app/Contents/MacOS/desk-engine" >/dev/null 2>&1 || true
  mkdir -p "$DEST_DIR"
  rm -rf "$TARGET"
  ditto "$APP" "$TARGET"
fi
LSREGISTER="/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
"$LSREGISTER" -f "$TARGET" || true
echo "==> 已安装：$TARGET"
codesign -dv --verbose=2 "$TARGET" 2>&1 | grep -E 'Identifier=|Authority=|TeamIdentifier=|Signature=' | sed 's/^/    /' || true
