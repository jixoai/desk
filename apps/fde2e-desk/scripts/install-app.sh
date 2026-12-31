#!/bin/bash
# 打包 fde2e desk 并安装到 /Applications。
#
# 用法：
#   apps/fde2e-desk/scripts/install-app.sh [--package-only]
#
# 签名：优先用 Developer ID（稳定身份）。原因不是「更正式」，而是 TCC 归因：
# ad-hoc 签名的 designated requirement 是 cdhash，每次重打包都会变，
# 于是「辅助功能 / 屏幕录制」的授权会一次次作废、用户被迫反复授权；
# 有证书签名后 TCC 按「证书 + 包标识」认应用，授权跨重打包保留。
# 可用 NSH_SIGN_IDENTITY 覆盖，填 adhoc 强制退回旧行为。
#
# 顺序：打包 → 写入许可 → 重签（更新封条）→ 校验；对外分发时公证/staple 必须
# 在最终重签之后。Developer ID 的 --timestamp 与签名机核对命令见 README。

set -euo pipefail

APP_DIR="$(cd "$(dirname "$0")/.." && pwd)"
OUT_DIR="$APP_DIR/.nsh/out"
TARGET_APP="/Applications/fde2e desk.app"
DEFAULT_IDENTITY="Developer ID Application: kai liao (5ZB5F9Q2M9)"

INSTALL=1
if [ "$#" -gt 1 ]; then
  echo "参数过多：$*（只支持 --package-only）" >&2
  exit 2
fi
case "${1:-}" in
  "") ;;
  --package-only) INSTALL=0 ;;
  *)
    echo "未知参数：$1（只支持 --package-only）" >&2
    exit 2
    ;;
esac

cd "$APP_DIR"

TMP_ENTITLEMENTS=""
cleanup_tmp_entitlements() {
  if [ -n "${TMP_ENTITLEMENTS:-}" ]; then
    rm -f "$TMP_ENTITLEMENTS"
  fi
}
trap cleanup_tmp_entitlements EXIT

# SG 是 git submodule；打包前确认许可文件在源码树里，避免分发时缺 NOTICE。
SG_DIR="$APP_DIR/../../third_party/nsh-solid-glass"
if [ ! -f "$SG_DIR/LICENSE" ] || [ ! -f "$SG_DIR/NOTICE" ]; then
  echo "缺少 NSH-Solid-Glass 的 LICENSE/NOTICE：先 git submodule update --init --recursive" >&2
  exit 1
fi

install_notices() {
  local app="$1"
  local resources="$app/Contents/Resources"
  local licenses="$resources/licenses"
  mkdir -p "$licenses"
  cp "$APP_DIR/THIRD_PARTY_NOTICES.md" "$licenses/THIRD_PARTY_NOTICES.md"
  cp "$SG_DIR/LICENSE" "$licenses/nsh-solid-glass-LICENSE.txt"
  cp "$SG_DIR/NOTICE" "$licenses/nsh-solid-glass-NOTICE.txt"
  for file in THIRD_PARTY_NOTICES.md nsh-solid-glass-LICENSE.txt nsh-solid-glass-NOTICE.txt; do
    if [ ! -s "$licenses/$file" ]; then
      echo "打包产物缺少许可文件：$licenses/$file" >&2
      exit 1
    fi
  done
}

# 写入许可文件会改变 bundle 资源；必须重新签名，否则 Developer ID 的封条失效。
resign_app() {
  local app="$1"
  local sign_id="$2"
  local entitlements
  TMP_ENTITLEMENTS="$(mktemp "${TMPDIR:-/tmp}/fde2e-desk-entitlements.XXXXXX")"
  entitlements="$TMP_ENTITLEMENTS"
  local has_entitlements=0
  if codesign -d --entitlements :- "$app" > "$entitlements" 2>/dev/null && [ -s "$entitlements" ]; then
    has_entitlements=1
  fi
  local flags
  flags="$(codesign -dv "$app" 2>&1 || true)"
  local runtime=0
  if printf '%s' "$flags" | grep -q 'flags=.*runtime'; then
    runtime=1
  fi
  local args=(--force --deep --sign "$sign_id")
  # Developer ID 需要安全时间戳（ad-hoc 不支持 --timestamp）
  if [ "$sign_id" != "-" ]; then
    args+=(--timestamp)
    if [ -n "$KEYCHAIN" ]; then
      args+=(--keychain "$KEYCHAIN")
    fi
  fi
  if [ "$has_entitlements" -eq 1 ]; then
    args+=(--entitlements "$entitlements")
  fi
  # Developer ID 必须带 hardened runtime：nsh package --sign - 产出的是 ad-hoc
  # 签名（flags 只有 0x2(adhoc)），不能靠检测原 flags 推断 runtime。
  if [ "$sign_id" != "-" ] || [ "$runtime" -eq 1 ]; then
    args+=(--options runtime)
  fi
  codesign "${args[@]}" "$app"
  rm -f "$entitlements"
  TMP_ENTITLEMENTS=""
  codesign --verify --deep --strict "$app"
}

SIGN="${NSH_SIGN_IDENTITY:-$DEFAULT_IDENTITY}"
KEYCHAIN="${CODESIGN_KEYCHAIN:-}"
HAS_SIGN=0
if [ "$SIGN" != "adhoc" ]; then
  if [ -n "$KEYCHAIN" ]; then
    if security find-identity -v -p codesigning "$KEYCHAIN" 2>/dev/null | grep -qF "$SIGN"; then
      HAS_SIGN=1
    fi
  elif security find-identity -v -p codesigning 2>/dev/null | grep -qF "$SIGN"; then
    HAS_SIGN=1
  fi
fi

package() {
  if [ "$HAS_SIGN" -eq 1 ]; then
    echo "==> 打包（macos，最终签名：${SIGN}）"
    # nsh 的 --sign 不带 --keychain/--timestamp；先以 ad-hoc 产出 .app，随后由
    # resign_app 以 Developer ID + --timestamp 做最终深签（与 README 的
    #「打包 → 写许可 → 重签 → 校验」顺序一致，也避免 nsh 在临时钥匙串下找不到身份）。
    nsh package --target macos -o "$OUT_DIR" --sign -
  else
    if [ "$SIGN" = "adhoc" ]; then
      echo "==> 打包（macos，ad-hoc 签名）"
    else
      echo "==> 找不到签名身份「${SIGN}」，退回 ad-hoc"
      echo "    注意：ad-hoc 下每次重打包都会让已授予的系统权限失效"
    fi
    nsh package --target macos --sign - -o "$OUT_DIR"
  fi
}

package

BUILT_APP="$(find "$OUT_DIR" -maxdepth 2 -name "*.app" -type d | head -1)"
if [ -z "$BUILT_APP" ]; then
  echo "打包失败：没找到 .app" >&2
  exit 1
fi
echo "==> 产物：$BUILT_APP"

echo "==> 写入第三方许可到 Contents/Resources/licenses"
install_notices "$BUILT_APP"

echo "==> 重新签名（写入资源后封条必须更新）"
if [ "$HAS_SIGN" -eq 1 ]; then
  resign_app "$BUILT_APP" "$SIGN"
else
  resign_app "$BUILT_APP" "-"
fi

# 装好后核对签名身份：TCC 就按它认应用
codesign -dv "$BUILT_APP" 2>&1 | grep -E 'Authority|Signature|TeamIdentifier' | sed 's/^/    /' || true

if [ "$INSTALL" -eq 0 ]; then
  echo
  echo "==> --package-only：已打包、已写入许可并验证签名；跳过 /Applications 安装"
  exit 0
fi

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
