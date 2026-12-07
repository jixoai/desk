#!/usr/bin/env bash
# 一键部署：本地构建 → 组装运行时 → 同步 → 服务器上 docker build → 启动 → reload nginx
#
#   ./deploy/deploy.sh              # 全量
#   ./deploy/deploy.sh --no-build   # 只同步文件/配置，不重建镜像
#
# 环境变量：SERVER(默认 gaubee-cloud) REMOTE_DIR(默认 /opt/fde2e-desk) BASE_IMAGE
set -euo pipefail

SERVER="${SERVER:-gaubee-cloud}"
REMOTE_DIR="${REMOTE_DIR:-/opt/fde2e-desk}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE_IMAGE="${BASE_IMAGE:-docker.m.daocloud.io/library/node:22-alpine}"
COMPOSE="docker compose -f deploy/docker-compose.yml"
VIEWER_DIR="/etc/edge/conf.d/devices-viewers"
BUILD=1
[[ "${1:-}" == "--no-build" ]] && BUILD=0

cd "$REPO_ROOT"
unset HTTP_PROXY HTTPS_PROXY http_proxy https_proxy ALL_PROXY all_proxy || true

if [[ $BUILD -eq 1 ]]; then
  echo "==> 本地构建"
  pnpm --filter @fde2e/desk-shared build
  pnpm --filter @fde2e/desk-web build
  pnpm --filter @fde2e/desk-relay build
  node deploy/runtime.mjs
fi

echo "==> 同步到 $SERVER:$REMOTE_DIR"
rsync -az --delete --chmod=Du=rwx,Dgo=rx,Fu=rw,Fgo=r \
  --exclude node_modules --exclude dist --exclude .runtime --exclude .git --exclude .agents \
  --exclude data --exclude '.env' --exclude 'tmp-*' \
  "$REPO_ROOT"/ "$SERVER:$REMOTE_DIR/"
if [[ $BUILD -eq 1 ]]; then
  rsync -az --delete --chmod=Du=rwx,Dgo=rx,Fu=rw,Fgo=r \
    "$REPO_ROOT/deploy/.runtime/" "$SERVER:$REMOTE_DIR/deploy/.runtime/"
  echo "==> 服务器上构建镜像（base: ${BASE_IMAGE}）"
  ssh "$SERVER" "cd $REMOTE_DIR && docker build -t fde2e-desk-relay:latest --build-arg BASE_IMAGE=${BASE_IMAGE} deploy/.runtime"
fi

echo "==> 安装 viewer 域名同步服务"
ssh "$SERVER" "set -e
  mkdir -p $REMOTE_DIR/data/nginx $REMOTE_DIR/scripts $VIEWER_DIR
  chown -R 1000:1000 $REMOTE_DIR/data
  install -m 755 $REMOTE_DIR/deploy/scripts/nginx-sync.sh $REMOTE_DIR/scripts/nginx-sync.sh
  [ -f $VIEWER_DIR/server_names.conf ] || printf 'server_name __no_devices__.gaubee.com;\n' > $VIEWER_DIR/server_names.conf
  install -m 644 $REMOTE_DIR/deploy/scripts/fde2e-desk-nginx-sync.service /etc/systemd/system/fde2e-desk-nginx-sync.service
  systemctl daemon-reload
  systemctl enable fde2e-desk-nginx-sync.service >/dev/null 2>&1 || true
  systemctl restart fde2e-desk-nginx-sync.service"

echo "==> 安装 nginx vhost 并校验"
scp -q "$REPO_ROOT/deploy/nginx/devices.gaubee.com.conf" "$SERVER:/etc/edge/conf.d/devices.gaubee.com.conf"
ssh "$SERVER" "docker exec edge nginx -t"

if [[ $BUILD -eq 1 ]]; then
  echo "==> 启动容器"
  ssh "$SERVER" "cd $REMOTE_DIR && $COMPOSE up -d"
fi

echo "==> reload edge nginx"
ssh "$SERVER" "docker exec edge nginx -s reload"

echo "==> 等待 viewer 域名同步（最多 30s）"
ssh "$SERVER" 'for i in $(seq 1 30); do grep -qv "__no_devices__" /etc/edge/conf.d/devices-viewers/server_names.conf && break; sleep 1; done'

echo "==> 健康检查"
sleep 1
curl -fsS -m 10 https://devices.gaubee.com/api/health && echo
ssh "$SERVER" "systemctl is-active fde2e-desk-nginx-sync.service; cat $VIEWER_DIR/server_names.conf" || true
echo "完成：https://devices.gaubee.com"
