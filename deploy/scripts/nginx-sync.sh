#!/usr/bin/env bash
# 把 relay 生成的 viewer server_name 片段同步给 edge nginx，并在变化时 reload。
# 由 systemd 服务 devices-nginx-sync.service 常驻运行。
set -uo pipefail

SRC="${SRC:-/opt/devices/data/nginx/server_names.conf}"
DST_DIR="${DST_DIR:-/etc/edge/conf.d/devices-viewers}"
DST="$DST_DIR/server_names.conf"
EDGE_CONTAINER="${EDGE_CONTAINER:-edge}"

mkdir -p "$DST_DIR"
if [[ ! -f "$DST" ]]; then
  printf 'server_name __no_devices__.gaubee.com;\n' > "$DST"
  chmod 644 "$DST"
fi

last=""
while true; do
  if [[ -f "$SRC" ]]; then
    current="$(sha256sum "$SRC" | cut -d' ' -f1)"
    if [[ "$current" != "$last" ]]; then
      if cp "$SRC" "$DST.tmp" && chmod 644 "$DST.tmp" && mv "$DST.tmp" "$DST"; then
        if docker exec "$EDGE_CONTAINER" nginx -t >/dev/null 2>&1; then
          docker exec "$EDGE_CONTAINER" nginx -s reload >/dev/null 2>&1
          last="$current"
          echo "$(date -Is) reloaded: $(grep -c 'server_name' "$DST" 2>/dev/null || echo 0) line(s)"
        else
          echo "$(date -Is) nginx -t 失败，保留旧配置" >&2
        fi
      fi
    fi
  fi
  sleep 10
done
