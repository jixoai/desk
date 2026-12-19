#!/bin/bash
# 打包 fde2e desk 并安装到 /Applications。
#
# 用法：
#   apps/fde2e-desk/scripts/install-app.sh
#
# 签名：优先用 Developer ID（稳定身份）。原因不是「更正式」，而是 TCC 归因：
# ad-hoc 签名的 designated requirement 是 cdhash，每次重打包都会变，
# 于是「辅助功能 / 屏幕录制」的授权会一次次作废、用户被迫反复授权；
# 有证书签名后 TCC 按「证书 + 包标识」认应用，授权跨重打包保留。
# 可用 NSH_SIGN_IDENTITY 覆盖，填 adhoc 强制退回旧行为。

set -euo pipefail

APP_DIR="$(cd "$(dirname "$0")/.." && pwd)"
OUT_DIR="$APP_DIR/.nsh/out"
TARGET_APP="/Applications/fde2e desk.app"
DEFAULT_IDENTITY="Developer ID Application: kai liao (5ZB5F9Q2M9)"

cd "$APP_DIR"

# SG 是 git submodule；打包前确认许可文件在源码树里，避免分发时缺 NOTICE。
SG_DIR="$APP_DIR/../../third_party/nsh-solid-glass"
if [ ! -f "$SG_DIR/LICENSE" ] || [ ! -f "$SG_DIR/NOTICE" ]; then
  echo "缺少 NSH-Solid-Glass 的 LICENSE/NOTICE：先 git submodule update --init --recursive" >&2
  exit 1
fi

SIGN="${NSH_SIGN_IDENTITY:-$DEFAULT_IDENTITY}"
HAS_SIGN=0
if [ "$SIGN" != "adhoc" ] && security find-identity -v -p codesigning 2>/dev/null | grep -qF "$SIGN"; then
  HAS_SIGN=1
fi

package() {
  if [ "$HAS_SIGN" -eq 1 ]; then
    echo "==> 打包（macos，签名：${SIGN}）"
    nsh package --target macos -o "$OUT_DIR" --sign "$SIGN"
  else
    if [ "$SIGN" = "adhoc" ]; then
      echo "==> 打包（macos，ad-hoc 签名）"
    else
      echo "==> 找不到签名身份「${SIGN}」，退回 ad-hoc"
      echo "    注意：ad-hoc 下每次重打包都会让已授予的系统权限失效"
    fi
    nsh package --target macos -o "$OUT_DIR"
  fi
}

package

BUILT_APP="$(find "$OUT_DIR" -maxdepth 2 -name "*.app" -type d | head -1)"
if [ -z "$BUILT_APP" ]; then
  echo "打包失败：没找到 .app" >&2
  exit 1
fi
echo "==> 产物：$BUILT_APP"

# 装好后核对签名身份：TCC 就按它认应用
codesign -dv "$BUILT_APP" 2>&1 | grep -E 'Authority|Signature|TeamIdentifier' | sed 's/^/    /' || true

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
echo '打开方式：open -a "fde2e desk"    或在启动台里点图标'
