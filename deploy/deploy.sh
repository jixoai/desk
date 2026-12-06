#!/usr/bin/env bash
# 一键部署 relay 到服务器（在本地仓库根执行）。
#   ./deploy/deploy.sh            # 同步 + 构建 + 重启 + reload nginx
#   ./deploy/deploy.sh --no-build # 只同步 nginx 配置并 reload
set -euo pipefail

SERVER="${SERVER:-gaubee-cloud}"
REMOTE_DIR="${REMOTE_DIR:-/opt/devices}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
COMPOSE="docker compose -f deploy/docker-compose.yml"
NO_BUILD=0
[[ "${1:-}" == "--no-build" ]] && NO_BUILD=1

echo "==> 同步源码到 $SERVER:$REMOTE_DIR"
ssh "$SERVER" "mkdir -p $REMOTE_DIR/data && chmod 700 $REMOTE_DIR/data"
rsync -az --delete \
  --exclude node_modules --exclude dist --exclude .git --exclude .agents \
  --exclude data --exclude '.env' --exclude 'tmp-*' \
  "$REPO_ROOT"/ "$SERVER:$REMOTE_DIR/"

echo "==> 同步 nginx vhost"
scp "$REPO_ROOT/deploy/nginx/devices.gaubee.com.conf" "$SERVER:/etc/edge/conf.d/devices.gaubee.com.conf"

if [[ $NO_BUILD -eq 0 ]]; then
  echo "==> 构建镜像并启动容器"
  ssh "$SERVER" "cd $REMOTE_DIR && [ -f .env ] || cp deploy/env.example .env && \
    $COMPOSE build --build-arg BASE_IMAGE=docker.m.daocloud.io/library/node:22-alpine && \
    $COMPOSE up -d"
fi

echo "==> 校验并 reload edge nginx"
ssh "$SERVER" "docker exec edge nginx -t && docker exec edge nginx -s reload"

echo "==> 健康检查"
sleep 2
curl -fsS -m 10 https://devices.gaubee.com/api/health && echo
echo "完成。控制台: https://devices.gaubee.com"
