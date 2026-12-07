#!/usr/bin/env bash
# 把 relay 生成的 viewer server_name 片段同步给 1Panel OpenResty，并在变化时 reload。
# 由 systemd 服务 fde2e-desk-nginx-sync.service 以 root 常驻运行。
set -uo pipefail

SRC="${SRC:-/opt/fde2e-desk/data/nginx/server_names.conf}"
DST_DIR="${DST_DIR:-/opt/1panel/apps/openresty/openresty/conf/conf.d/desk-viewers}"
DST="$DST_DIR/server_names.conf"
EDGE_CONTAINER="${EDGE_CONTAINER:-1Panel-openresty-uerE}"
OPENRESTY="/usr/local/openresty/bin/openresty"

mkdir -p "$DST_DIR"
if [[ ! -f "$DST" ]]; then
  printf 'server_name __no_devices__.invalid;\n' > "$DST"
  chmod 644 "$DST"
fi

last=""
while true; do
  if [[ -f "$SRC" ]]; then
    current="$(sha256sum "$SRC" | cut -d' ' -f1)"
    if [[ "$current" != "$last" ]]; then
      if cp "$SRC" "$DST.tmp" && chmod 644 "$DST.tmp" && mv "$DST.tmp" "$DST"; then
        if docker exec "$EDGE_CONTAINER" "$OPENRESTY" -t >/dev/null 2>&1; then
          docker exec "$EDGE_CONTAINER" "$OPENRESTY" -s reload >/dev/null 2>&1
          last="$current"
          echo "$(date -Is) reloaded: $(grep -c 'server_name' "$DST" 2>/dev/null || echo 0) line(s)"
        else
          echo "$(date -Is) openresty -t 失败，保留旧配置" >&2
        fi
      fi
    fi
  fi
  sleep 10
done
