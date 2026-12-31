#!/bin/bash
# 给 fde2e desk.app 做 Developer ID 深签、公证、staple 与 spctl 验收，并产出
# 可分发的 zip + dmg。与 fde2e-cu-v0/.github/workflows/mac-build-tauri.yml 同源
# （三件 secrets → 0700 临时凭据目录 → 随机密码临时钥匙串 → 深签 → notarytool
# 双件 --wait → staple → spctl 断言 → 清扫）。
#
# 用法：
#   apps/fde2e-desk/scripts/sign-notarize-app.sh [--app <path>] [--out-dir <dir>]
#
# 前置：先跑 `apps/fde2e-desk/scripts/install-app.sh --package-only`（产出 .app 与
# 许可文件；ad-hoc 即可，本脚本会重新用 Developer ID 深签）。
#
# 凭据（二选一）：
#   A. CI/远端：APPLE_NOTARY_ZIP_B64 + APPLE_NOTARY_ZIP_PASS + APPLE_P12_PASS
#      同 CU 先例：zip 字节以 base64 secret 下发，密码与 p12 导入密码走 secrets。
#   B. 本机已解压：APPLE_CREDENTIALS_DIR=<含 AuthKey_*.p8 / *.p12 / README* 的目录>
#      本机手动验证最省事；只读取该目录，不修改。
#      两种路径都必须提供 APPLE_P12_PASS（p12 导入密码）。
# 可选：
#   身份名取临时钥匙串里找到的 Developer ID Application 身份（默认证书即
#   "Developer ID Application: kai liao (5ZB5F9Q2M9)"）
#   APPLE_KEY_ID         覆盖从 p8 文件名推导的 key-id
#   APPLE_ISSUER         覆盖从 README 解析的 issuer
#   APPLE_SKIP_NOTARY=1  只做签名+校验（本地快速验证，不提交公证）
# 输出：<out-dir>/FDE2E-Desk-macos-arm64.zip、.dmg 与 SHA256SUMS.txt（默认 out-dir=$PWD/dist-macos）
#
# 卫生：zip/p12/p8 只在 0700 临时目录存活；钥匙串＝随机密码临时件，trap EXIT 必删；
# 不与 login 钥匙串混用（codesign 全部显式 --keychain；search list 临时注册后
# trap 恢复原值）。

set -euo pipefail

APP_DIR="$(cd "$(dirname "$0")/.." && pwd)"
APP=""
OUT_DIR="$PWD/dist-macos"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --app) APP="${2:-}"; shift 2 ;;
    --out-dir) OUT_DIR="${2:-}"; shift 2 ;;
    -h|--help)
      sed -n '2,27p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *) echo "未知参数：$1" >&2; exit 2 ;;
  esac
done

if [ -z "$APP" ]; then
  APP="$(find "$APP_DIR/.nsh/out" -maxdepth 2 -name "*.app" -type d 2>/dev/null | head -1 || true)"
fi
[ -n "$APP" ] && [ -d "$APP" ] || {
  echo "找不到 .app：先跑 apps/fde2e-desk/scripts/install-app.sh --package-only，或用 --app 指定" >&2
  exit 1
}
[ -f "$APP/Contents/Resources/licenses/THIRD_PARTY_NOTICES.md" ] || {
  echo "许可文件缺失：先跑 install-app.sh --package-only（写入 licenses 后再签名）" >&2
  exit 1
}

mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"

TMP_CREDS=""
OLD_KEYCHAINS=""
KC=""
ORIG_ENT=""
STAGE=""
MNT=""

cleanup() {
  if [ -n "$MNT" ] && [ -d "$MNT" ]; then
    hdiutil detach "$MNT" > /dev/null 2>&1 || true
    rmdir "$MNT" 2>/dev/null || true
  fi
  if [ -n "$STAGE" ] && [ -d "$STAGE" ]; then
    rm -rf "$STAGE"
  fi
  if [ -n "$ORIG_ENT" ] && [ -f "$ORIG_ENT" ]; then
    rm -f "$ORIG_ENT"
  fi
  if [ -n "$KC" ] && [ -f "$KC" ]; then
    security delete-keychain "$KC" 2>/dev/null || rm -f "$KC"
  fi
  if [ -n "$OLD_KEYCHAINS" ]; then
    # shellcheck disable=SC2086
    security list-keychains -d user -s $OLD_KEYCHAINS > /dev/null 2>&1 || true
  fi
  if [ -n "$TMP_CREDS" ] && [ -d "$TMP_CREDS" ]; then
    rm -rf "$TMP_CREDS"
  fi
}
trap cleanup EXIT

# ---- 1. 凭据物化 ----
CREDS_DIR=""
if [ -n "${APPLE_CREDENTIALS_DIR:-}" ]; then
  CREDS_DIR="$APPLE_CREDENTIALS_DIR"
  [ -d "$CREDS_DIR" ] || { echo "APPLE_CREDENTIALS_DIR 不存在：$CREDS_DIR" >&2; exit 1; }
else
  for v in APPLE_NOTARY_ZIP_B64 APPLE_NOTARY_ZIP_PASS APPLE_P12_PASS; do
    eval "val=\${$v:-}"
    [ -n "$val" ] || { echo "凭据不完整：缺 $v（或改用 APPLE_CREDENTIALS_DIR）" >&2; exit 1; }
  done
  TMP_CREDS="$(mktemp -d "${TMPDIR:-/tmp}/fde2e-desk-notary-XXXXXX")"
  chmod 700 "$TMP_CREDS"
  printf '%s' "$APPLE_NOTARY_ZIP_B64" | base64 --decode > "$TMP_CREDS/creds.zip"
  unzip -P "$APPLE_NOTARY_ZIP_PASS" -o "$TMP_CREDS/creds.zip" -d "$TMP_CREDS" > /dev/null
  rm -f "$TMP_CREDS/creds.zip"
  CREDS_DIR="$TMP_CREDS"
fi

P8="$(ls "$CREDS_DIR"/AuthKey_*.p8 2>/dev/null | head -1 || true)"
P12="$(ls "$CREDS_DIR"/*.p12 2>/dev/null | head -1 || true)"
[ -n "$P8" ] && [ -f "$P8" ] || { echo "凭据目录里没有 AuthKey_*.p8：$CREDS_DIR" >&2; exit 1; }
[ -n "$P12" ] && [ -f "$P12" ] || { echo "凭据目录里没有 *.p12：$CREDS_DIR" >&2; exit 1; }

KEY_ID="${APPLE_KEY_ID:-$(basename "$P8" .p8)}"
KEY_ID="${KEY_ID#AuthKey_}"
ISSUER="${APPLE_ISSUER:-}"
if [ -z "$ISSUER" ]; then
  README="$(ls "$CREDS_DIR"/README* 2>/dev/null | head -1 || true)"
  [ -n "$README" ] && [ -f "$README" ] || { echo "缺少 APPLE_ISSUER 且凭据目录里没有 README：无法解析 issuer" >&2; exit 1; }
  ISSUER="$(awk -F': ' '/^[[:space:]]*Issuer ID/ { print $2; exit }' "$README" | tr -d '[:space:]')"
fi
case "$KEY_ID" in
  ""|*[!A-Za-z0-9]*) echo "key-id 推导失败：'$KEY_ID'" >&2; exit 1 ;;
esac
[ -n "$ISSUER" ] || { echo "无法解析 issuer（README 里没有 Issuer ID 行）；可用 APPLE_ISSUER 显式传入" >&2; exit 1; }
echo "==> 凭据就绪（key-id 与 issuer 已解析，不打印）"

# ---- 2. 临时钥匙串导入 p12 ----
OLD_KEYCHAINS="$(security list-keychains -d user | tr -d '"' | tr '\n' ' ')"
KC="$HOME/Library/Keychains/fde2e-desk-ci.keychain-db"
security delete-keychain "$KC" 2>/dev/null || true
KC_PASS="$(openssl rand -hex 24)"
security create-keychain -p "$KC_PASS" "$KC"
security unlock-keychain -p "$KC_PASS" "$KC"
security set-keychain-settings -u -t 7200 "$KC"
[ -n "${APPLE_P12_PASS:-}" ] || { echo "缺 APPLE_P12_PASS（p12 导入密码）" >&2; exit 1; }
security import "$P12" -k "$KC" -P "$APPLE_P12_PASS" -T /usr/bin/codesign -T /usr/bin/security > /dev/null
security set-key-partition-list -S apple-tool:,apple: -s -k "$KC_PASS" "$KC" > /dev/null
# codesign 需要能在 --keychain 下解析身份；search list 临时注册，trap 恢复
# shellcheck disable=SC2086
security list-keychains -d user -s "$KC" $OLD_KEYCHAINS > /dev/null

IDENTITY_IN_KC="$(security find-identity -v -p codesigning "$KC" | awk -F'"' '/Developer ID Application/ { print $2; exit }')"
[ -n "$IDENTITY_IN_KC" ] || { echo "临时钥匙串里没有 Developer ID Application 身份（p12 是否配对？）" >&2; exit 1; }
SIGN_IDENTITY="$IDENTITY_IN_KC"
echo "==> 签名身份：$SIGN_IDENTITY"

# ---- 3. 深签 .app（内嵌 Mach-O 先、外壳后） ----
echo "==> 深签：$APP"
ORIG_ENT="$(mktemp "${TMPDIR:-/tmp}/fde2e-desk-entitlements.XXXXXX")"
if codesign -d --entitlements :- "$APP" > "$ORIG_ENT" 2>/dev/null && [ -s "$ORIG_ENT" ]; then
  ENT_ARGS=(--entitlements "$ORIG_ENT")
else
  ENT_ARGS=()
fi
APP_EXEC="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleExecutable' "$APP/Contents/Info.plist" 2>/dev/null || basename "${APP%.app}")"
# 先签 bundle 内所有非外壳的 Mach-O（框架/插件/辅助二进制），再签外壳
while IFS= read -r -d '' file; do
  case "$file" in
    "$APP/Contents/MacOS/$APP_EXEC") continue ;;
  esac
  if file -b "$file" | grep -q "Mach-O"; then
    codesign --force --options runtime --timestamp --sign "$SIGN_IDENTITY" --keychain "$KC" "$file"
  fi
done < <(find "$APP" -type f \( -perm -100 -o -name "*.dylib" -o -name "*.so" \) -print0 2>/dev/null)

if [ ${#ENT_ARGS[@]} -gt 0 ]; then
  codesign --force --options runtime --timestamp --sign "$SIGN_IDENTITY" --keychain "$KC" --entitlements "$ORIG_ENT" "$APP"
else
  codesign --force --options runtime --timestamp --sign "$SIGN_IDENTITY" --keychain "$KC" "$APP"
fi
rm -f "$ORIG_ENT"
codesign --verify --deep --strict --verbose=2 "$APP"
codesign -dv --verbose=4 "$APP" 2>&1 | grep -E 'Authority|TeamIdentifier|Timestamp|Identifier=' | sed 's/^/    /'

# ---- 4. 打包 zip（notarytool 不接受裸 .app） ----
APP_BASENAME="$(basename "$APP" .app)"
ARCH="$(uname -m)"
SUFFIX=""
if [ "${APPLE_SKIP_NOTARY:-0}" = "1" ]; then SUFFIX="-UNNOTARIZED"; fi
ZIP="$OUT_DIR/FDE2E-Desk-macos-${ARCH}${SUFFIX}.zip"
DMG="$OUT_DIR/FDE2E-Desk-macos-${ARCH}${SUFFIX}.dmg"
rm -f "$ZIP" "$DMG" "$OUT_DIR/SHA256SUMS.txt"
ditto -c -k --keepParent --sequesterRsrc "$APP" "$ZIP"

# ---- 5. 公证 zip ----
if [ "${APPLE_SKIP_NOTARY:-0}" = "1" ]; then
  echo "==> 跳过公证（APPLE_SKIP_NOTARY=1），仅完成签名与校验"
else
  echo "==> 公证 app.zip（notarytool --wait）…"
  xcrun notarytool submit "$ZIP" --key "$P8" --key-id "$KEY_ID" --issuer "$ISSUER" --wait
  echo "==> staple .app（离线票写进 bundle，再打 dmg）"
  xcrun stapler staple "$APP"
  xcrun stapler validate "$APP"
fi

# ---- 6. 用已 staple 的 app 重建 dmg，再公证 dmg ----
STAGE="$(mktemp -d "${TMPDIR:-/tmp}/fde2e-desk-dmg-XXXXXX")"
cp -R "$APP" "$STAGE/"
ln -s /Applications "$STAGE/Applications"
hdiutil create -volname "fde2e desk" -srcfolder "$STAGE" -ov -format UDZO "$DMG" > /dev/null
rm -rf "$STAGE"
if [ "${APPLE_SKIP_NOTARY:-0}" != "1" ]; then
  echo "==> 公证 dmg（notarytool --wait）…"
  xcrun notarytool submit "$DMG" --key "$P8" --key-id "$KEY_ID" --issuer "$ISSUER" --wait
  xcrun stapler staple "$DMG"
  xcrun stapler validate "$DMG"
fi

# ---- 7. spctl 断言（离线验收） ----
if [ "${APPLE_SKIP_NOTARY:-0}" != "1" ]; then
  MNT="$(mktemp -d "${TMPDIR:-/tmp}/fde2e-desk-mnt-XXXXXX")"
  hdiutil attach -nobrowse -readonly -mountpoint "$MNT" "$DMG" > /dev/null
  xcrun stapler validate "$MNT/$APP_BASENAME.app"
  hdiutil detach "$MNT" > /dev/null
  rmdir "$MNT" 2>/dev/null || true
  spctl_out="$(spctl -a -t exec -vv "$APP" 2>&1 || true)"
  echo "$spctl_out"
  printf '%s' "$spctl_out" | grep -q "accepted" || { echo "spctl 未 accepted" >&2; exit 1; }
  printf '%s' "$spctl_out" | grep -q "Notarized Developer ID" || { echo "spctl 未 Notarized Developer ID——公证/staple 链断了" >&2; exit 1; }
  echo "==> 验收：accepted / Notarized Developer ID"
fi

# ---- 8. 校验和 ----
( cd "$OUT_DIR" && shasum -a 256 "$(basename "$ZIP")" "$(basename "$DMG")" > SHA256SUMS.txt )
cat "$OUT_DIR/SHA256SUMS.txt"
echo "==> 产物：$ZIP | $DMG | $OUT_DIR/SHA256SUMS.txt"
# cleanup() 统一删临时钥匙串/凭据目录并恢复 search list
