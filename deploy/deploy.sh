#!/usr/bin/env bash
# 一键部署到 fde2e-cloud（阿里云 ECS：1Panel OpenResty 边缘 + Docker）
#
#   ./deploy/deploy.sh              # 全量：本地构建 → 同步 → 服务器构建镜像 → 启动 → 安装 vhost → reload → 健康检查
#   ./deploy/deploy.sh --no-build   # 只同步文件/配置，不重建镜像
#
# 环境变量：
#   SERVER(默认 fde2e-cloud)  REMOTE_DIR(默认 /opt/fde2e-desk)
#   EDGE_CONTAINER(默认 1Panel-openresty-uerE)
#   EDGE_CONF_DIR(默认 /opt/1panel/apps/openresty/openresty/conf/conf.d)
#   APP_ORIGIN(默认 https://desk.fde2e.com)  VIEWER_DOMAIN(默认 desk.fde2e.com)
#   BASE_IMAGE(默认 node:22-alpine)
set -euo pipefail

SERVER="${SERVER:-fde2e-cloud}"
REMOTE_DIR="${REMOTE_DIR:-/opt/fde2e-desk}"
EDGE_CONTAINER="${EDGE_CONTAINER:-1Panel-openresty-uerE}"
EDGE_CONF_DIR="${EDGE_CONF_DIR:-/opt/1panel/apps/openresty/openresty/conf/conf.d}"
APP_HOST="${APP_HOST:-desk.fde2e.com}"
VIEWER_DOMAIN="${VIEWER_DOMAIN:-desk.fde2e.com}"
BASE_IMAGE="${BASE_IMAGE:-node:22-alpine}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VIEWER_DIR="$EDGE_CONF_DIR/desk-viewers"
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

echo "==> 准备 $SERVER:$REMOTE_DIR"
ssh "$SERVER" "set -e
  sudo mkdir -p $REMOTE_DIR
  sudo chown -R \$(id -u):\$(id -g) $REMOTE_DIR"

echo "==> 同步代码"
rsync -az --delete --chmod=Du=rwx,Dgo=rx,Fu=rw,Fgo=r \
  --exclude node_modules --exclude dist --exclude .runtime --exclude .git --exclude .agents \
  --exclude data --exclude '.env' --exclude 'tmp-*' --exclude release \
  "$REPO_ROOT"/ "$SERVER:$REMOTE_DIR/"

if [[ $BUILD -eq 1 ]]; then
  rsync -az --delete --chmod=Du=rwx,Dgo=rx,Fu=rw,Fgo=r \
    "$REPO_ROOT/deploy/.runtime/" "$SERVER:$REMOTE_DIR/deploy/.runtime/"
  echo "==> 服务器上构建镜像（base: ${BASE_IMAGE}）"
  ssh "$SERVER" "cd $REMOTE_DIR && sudo docker build -t fde2e-desk-relay:latest --build-arg BASE_IMAGE=${BASE_IMAGE} deploy/.runtime"
fi

echo "==> 引导 .env / 数据目录 / 同步服务"
ADMIN_PASSWORD="$(ssh "$SERVER" "set -e
  mkdir -p $REMOTE_DIR/data/nginx $REMOTE_DIR/scripts
  chown -R 1000:1000 $REMOTE_DIR/data
  if [ ! -f $REMOTE_DIR/.env ]; then
    PW=\$(openssl rand -base64 18 | tr -d '/+=' | cut -c1-20)
    SECRET=\$(openssl rand -hex 32)
    cat > $REMOTE_DIR/.env <<EOF
APP_ORIGIN=https://$APP_HOST
VIEWER_DOMAIN=$VIEWER_DOMAIN
ADMIN_PASSWORD=\$PW
COOKIE_SECRET=\$SECRET
BASE_IMAGE=$BASE_IMAGE
EXTRA_APP_HOSTS=127.0.0.1
EOF
    chmod 600 $REMOTE_DIR/.env
    echo "\$PW"
  fi")"
if [[ -n "${ADMIN_PASSWORD:-}" ]]; then
  echo "    >>> 首次部署，管理员密码: ${ADMIN_PASSWORD}"
  echo "    （已写入 $REMOTE_DIR/.env）"
fi

echo "==> 安装 viewer 域名同步服务"
ssh "$SERVER" "set -e
  sudo mkdir -p $VIEWER_DIR
  sudo install -m 755 $REMOTE_DIR/deploy/scripts/nginx-sync.sh $REMOTE_DIR/scripts/nginx-sync.sh
  sudo install -m 644 $REMOTE_DIR/deploy/scripts/fde2e-desk-nginx-sync.service /etc/systemd/system/fde2e-desk-nginx-sync.service
  if [ ! -f $VIEWER_DIR/server_names.conf ]; then
    printf 'server_name __no_devices__.invalid;\n' | sudo tee $VIEWER_DIR/server_names.conf >/dev/null
    sudo chmod 644 $VIEWER_DIR/server_names.conf
  fi
  sudo systemctl daemon-reload
  sudo systemctl enable fde2e-desk-nginx-sync.service >/dev/null 2>&1 || true
  sudo systemctl restart fde2e-desk-nginx-sync.service"

echo "==> 安装 OpenResty vhost"
scp -q "$REPO_ROOT/deploy/nginx/desk.fde2e.com.conf" "$SERVER:/tmp/desk.fde2e.com.conf"
ssh "$SERVER" "sudo install -m 644 /tmp/desk.fde2e.com.conf $EDGE_CONF_DIR/desk.fde2e.com.conf && rm -f /tmp/desk.fde2e.com.conf"
ssh "$SERVER" "sudo docker exec $EDGE_CONTAINER /usr/local/openresty/bin/openresty -t"

echo "==> 启动容器"
# compose 默认在 compose 文件所在目录找 .env，必须显式指定
ssh "$SERVER" "cd $REMOTE_DIR && sudo docker compose --env-file $REMOTE_DIR/.env -f deploy/docker-compose.yml up -d"

echo "==> reload OpenResty"
ssh "$SERVER" "sudo docker exec $EDGE_CONTAINER /usr/local/openresty/bin/openresty -s reload"

echo "==> 等待 viewer 域名同步（最多 30s）"
ssh "$SERVER" "for i in \$(seq 1 30); do sudo grep -qv '__no_devices__' $VIEWER_DIR/server_names.conf && break; sleep 1; done" || true

echo "==> 健康检查"
sleep 1
curl -fsS -m 10 "https://$APP_HOST/api/health" && echo
ssh "$SERVER" "systemctl is-active fde2e-desk-nginx-sync.service; sudo cat $VIEWER_DIR/server_names.conf" || true
echo "完成：https://$APP_HOST"
