#!/usr/bin/env bash
# 打包冒烟测试：release/ 打成 tarball -> 隔离安装 -> 运行两个 bin 并起 relay 探活。
# 这一步能抓到「本地目录能跑、装成包就静默失效」的问题（例如 bin 软链导致的 entry 判断失败）。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PORT="${TEST_PORT:-18199}"
TMP="$(mktemp -d)"
cleanup() { pkill -f "$TMP" >/dev/null 2>&1 || true; rm -rf "$TMP"; }
trap cleanup EXIT

[[ -f "$ROOT/release/dist/devices.js" ]] || { echo "缺少 release/，请先 pnpm bundle"; exit 1; }

cd "$ROOT/release"
TGZ="$(npm pack --silent | tail -1)"
echo "tarball: $TGZ ($(du -h "$TGZ" | cut -f1))"

npm i --prefix "$TMP" --no-audit --no-fund "$ROOT/release/$TGZ" >/dev/null
BIN="$TMP/node_modules/.bin"

echo "devices version: $("$BIN/devices" version)"
"$BIN/devices" --help >/dev/null
echo "devices --help: ok"

APP_ORIGIN="http://localhost:$PORT" ADMIN_PASSWORD=test DATA_DIR="$TMP/data" PORT="$PORT" \
  "$BIN/devices-relay" > "$TMP/relay.log" 2>&1 &
for _ in $(seq 1 40); do
  curl -sf -m 1 -H "Host: localhost:$PORT" "http://127.0.0.1:$PORT/api/health" >/dev/null 2>&1 && break
  sleep 0.25
done
curl -sf -m 5 -H "Host: localhost:$PORT" "http://127.0.0.1:$PORT/api/health" >/dev/null
echo "devices-relay health: ok"
curl -sf -m 5 -H "Host: localhost:$PORT" -o /dev/null "http://127.0.0.1:$PORT/"
echo "devices-relay web: ok"
echo "打包冒烟测试通过"
