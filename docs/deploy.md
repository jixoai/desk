# 部署手册

一台 Linux 服务器：Docker 跑 relay，宿主机 edge nginx 终止 TLS 并按 Host 分流。控制面 `https://devices.gaubee.com`，viewer `https://<slug>.gaubee.com`。构建在本机完成，镜像构建与运行在服务器。

## 0. 前置条件

- 本机（构建机）：Node.js ≥ 22、pnpm（根 `packageManager` 为 pnpm@10.0.0）、到服务器的 `ssh` + `rsync`。
- 服务器：Linux + Docker Compose v2、edge nginx（容器名 `edge`，宿主机 `/etc/edge/conf.d/` ↔ 容器内 `/etc/nginx/conf.d/`）。
- DNS：`devices.gaubee.com` 与泛解析 `*.gaubee.com`；证书覆盖 `*.gaubee.com`（默认 `/certs/gaubee.com/{fullchain,privkey}.pem`）。
- 部署目录 `/opt/fde2e-desk`，其中 `data/` 挂载为容器 `/data`。

为什么在本地构建：`deploy/runtime.mjs` 把 relay 的 `dist`（含 web）与生产依赖组装成 `deploy/.runtime/app`，并生成只做 `COPY` 的 Dockerfile，服务器 `docker build` 无需联网装依赖。

## 1. 目录布局

```
/opt/fde2e-desk/
├── .env                        # compose 变量，chmod 600
├── data/                       # 容器 /data，chmod 700，uid 1000
│   ├── state.json
│   ├── cookie-secret
│   ├── initial-password.txt    # 仅未设置 ADMIN_PASSWORD 时生成
│   └── nginx/server_names.conf # relay 生成，供宿主机同步
├── deploy/
│   ├── docker-compose.yml
│   ├── nginx/devices.gaubee.com.conf
│   ├── scripts/{nginx-sync.sh,devices-nginx-sync.service}
│   └── .runtime/               # 本地生成：Dockerfile + app/
└── scripts/                    # deploy.sh 同步 deploy/scripts/* 的落点
```

宿主机 nginx 侧还有：`/etc/edge/conf.d/devices.gaubee.com.conf`（vhost）、`/etc/edge/conf.d/devices-viewers/server_names.conf`（同步服务写入，不要手改）、`/etc/systemd/system/devices-nginx-sync.service`。

## 2. viewer 域名如何生效

edge 上已有 `server_name gaubee.com *.gaubee.com;` 的主站，而 nginx 中**通配 server_name 优先于正则**，所以 `<slug>.gaubee.com` 不能靠正则匹配，否则会被主站接走。实现分三段：

1. relay 在启动、设备注册、设备删除时，把所有设备的精确域名写成一行 `server_name ...;`，原子写入 `NGINX_SERVER_NAMES`（容器内 `/data/nginx/server_names.conf`）。
2. 宿主机 `devices-nginx-sync.service` 常驻跑 `deploy/scripts/nginx-sync.sh`：每 10 秒比对 sha256，有变化就复制到 `/etc/edge/conf.d/devices-viewers/`，先 `docker exec edge nginx -t` 校验，通过后 reload；失败保留旧配置。
3. viewer vhost 用 `include /etc/nginx/conf.d/devices-viewers/server_names.conf;` 引入该列表。

新设备注册后通常 10 秒内生效；同步服务停掉时已注册设备仍可用，新设备子域会落到主站。`deploy.sh` 用 `systemctl restart` 启动服务，如需开机自启再执行 `systemctl enable devices-nginx-sync`。

## 3. 首次部署

### 3.1 先准备 .env

`deploy.sh` 不创建 `.env`；compose 里 `ADMIN_PASSWORD` 是必填插值，缺失直接报错。

```bash
cp deploy/env.example .env.local     # 编辑：至少改 ADMIN_PASSWORD
chmod 600 .env.local
ssh gaubee-cloud 'mkdir -p /opt/fde2e-desk/data && chmod 700 /opt/fde2e-desk/data'
scp .env.local gaubee-cloud:/opt/fde2e-desk/.env
ssh gaubee-cloud 'chmod 600 /opt/fde2e-desk/.env'
```

`.env` 中 compose 消费的变量：

```ini
APP_ORIGIN=https://devices.gaubee.com
VIEWER_DOMAIN=gaubee.com
ADMIN_PASSWORD=<强密码>
COOKIE_SECRET=
```

`BASE_IMAGE` 不属于 compose，只被 `deploy.sh` / `docker build` 读取，需命令行传入。

### 3.2 一键部署

```bash
# 本地仓库根
SERVER=gaubee-cloud ./deploy/deploy.sh
# 可选：换基础镜像源
SERVER=gaubee-cloud BASE_IMAGE=docker.m.daocloud.io/library/node:22-alpine ./deploy/deploy.sh
# 只同步文件并重装 nginx 配置/同步服务，不本地构建、不重建镜像、不重启容器
./deploy/deploy.sh --no-build
```

脚本步骤：本地构建 `shared` → `web` → `relay` 并 `node deploy/runtime.mjs` → `ssh` 建 `data/nginx`、`scripts` 目录并 `chown` data → `rsync` 源码 →（全量时）`rsync` `deploy/.runtime` 并在服务器 `docker build` → 安装/刷新同步脚本与 unit（缺省写入占位 `server_name __no_devices__.gaubee.com;`）并 `systemctl restart` → `scp` vhost 并 `nginx -t` →（全量时）`docker compose up -d` → `nginx -s reload` → 最多等 20 秒让 viewer 域名同步 → 健康检查并输出同步服务状态与域名列表。

`SERVER`（默认 `gaubee-cloud`）、`REMOTE_DIR`（默认 `/opt/fde2e-desk`）、`BASE_IMAGE`（默认 daocloud 的 node:22-alpine 镜像）。

### 3.3 手动等价步骤

```bash
# 本地：构建并组装运行时
pnpm --filter @fde2e/desk-shared build
pnpm --filter @fde2e/desk-web build
pnpm --filter @fde2e/desk-relay build
node deploy/runtime.mjs

# 本地：同步（排除项与 deploy.sh 一致）
rsync -az --delete --chmod=Du=rwx,Dgo=rx,Fu=rw,Fgo=r \
  --exclude node_modules --exclude dist --exclude .runtime --exclude .git \
  --exclude .agents --exclude data --exclude '.env' --exclude 'tmp-*' \
  ./ "$SERVER:/opt/fde2e-desk/"
rsync -az --delete --chmod=Du=rwx,Dgo=rx,Fu=rw,Fgo=r \
  deploy/.runtime/ "$SERVER:/opt/fde2e-desk/deploy/.runtime/"

# 服务器：构建镜像、装同步服务、启动
ssh "$SERVER" 'cd /opt/fde2e-desk && docker build -t fde2e-desk-relay:latest \
  --build-arg BASE_IMAGE=docker.m.daocloud.io/library/node:22-alpine deploy/.runtime'
ssh "$SERVER" 'install -m 755 /opt/fde2e-desk/deploy/scripts/nginx-sync.sh /opt/fde2e-desk/scripts/nginx-sync.sh'
ssh "$SERVER" 'mkdir -p /etc/edge/conf.d/devices-viewers'
ssh "$SERVER" 'install -m 644 /opt/fde2e-desk/deploy/scripts/devices-nginx-sync.service /etc/systemd/system/'
ssh "$SERVER" 'systemctl daemon-reload && systemctl restart devices-nginx-sync.service'
ssh "$SERVER" 'cd /opt/fde2e-desk && docker compose -f deploy/docker-compose.yml up -d'
```

`deploy/Dockerfile` 是备用单阶段构建（构建期 `pnpm install`，需要联网），仅在要从源码直接建镜像时用。

### 3.4 edge nginx vhost

文件 `deploy/nginx/devices.gaubee.com.conf` → `/etc/edge/conf.d/`。它由两个 server 块组成：控制面用精确 `server_name devices.gaubee.com`；viewer 块把 `server_name` 换成 `include` 的域名列表。控制面块的核心片段（完整文件含 TLS、日志、http→https 跳转）：

```nginx
map $http_upgrade $devices_connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 80;
    listen 127.0.0.1:18443 ssl proxy_protocol;
    set_real_ip_from 127.0.0.1;
    real_ip_header proxy_protocol;
    http2 on;
    server_name devices.gaubee.com;

    location / {
        proxy_pass http://127.0.0.1:18080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $devices_connection_upgrade;
        proxy_buffering off;          # 视频流不能缓冲
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }

    ssl_certificate     /certs/gaubee.com/fullchain.pem;
    ssl_certificate_key /certs/gaubee.com/privkey.pem;
}
```

viewer 块与上面同构，唯一区别是把 `server_name devices.gaubee.com;` 替换为：

```nginx
include /etc/nginx/conf.d/devices-viewers/server_names.conf;
```

要点：

- 两个块都必须 `proxy_set_header Host $host`；用 `$proxy_host` 会让 relay 认不出 viewer 子域。
- viewer 块只能靠精确名列表匹配，不要改回正则（通配 `*.gaubee.com` 优先级更高）。
- `Upgrade` / `Connection` 必须透传，否则 WebSocket 握手失败（浏览器侧表现为 1006）。
- `include` 是容器内路径，宿主机对应 `/etc/edge/conf.d/devices-viewers/`；挂载关系不同时，同步脚本 `DST_DIR` 与 include 要一起改。
- 若 nginx 直接对公网监听 443，把 `listen 127.0.0.1:18443 ssl proxy_protocol` 改成 `listen 443 ssl` 并删掉 `set_real_ip_from` / `real_ip_header`。

### 3.5 验证

```bash
curl -fsS https://devices.gaubee.com/api/health && echo
docker logs --tail 50 desk-relay                     # listening / app / viewers / data / devices
systemctl is-active devices-nginx-sync.service          # active
cat /etc/edge/conf.d/devices-viewers/server_names.conf  # 含已注册设备的 <slug>.gaubee.com
```

登录控制台 → 添加设备 → 设备上 enroll → `up -d` → 卡片在线 → 点「控制」打开 `https://<slug>.gaubee.com`。

## 4. 环境变量

完整说明见根 README「relay 环境变量」。部署关键项：

| 变量 | 生产值 | 说明 |
| --- | --- | --- |
| `APP_ORIGIN` | `https://devices.gaubee.com` | 必须与浏览器地址完全一致，否则写请求被 CSRF 拒绝 |
| `VIEWER_DOMAIN` | `gaubee.com` | 决定 viewer host，必须被证书覆盖 |
| `ADMIN_PASSWORD` | 强密码 | compose 强制要求，缺失直接报错 |
| `COOKIE_SECRET` | 留空或 ≥16 字符 | 留空则生成并落盘；**必须随 `data/` 备份** |
| `NGINX_SERVER_NAMES` | `/data/nginx/server_names.conf` | compose 已固定；不设置则 relay 不写域名列表，viewer 无法被 nginx 匹配 |
| `EXTRA_APP_HOSTS` | 可选 | 额外控制面 Host（内网 IP、调试别名） |
| `PORT` / `DATA_DIR` | `18080` / `/data` | 容器内固定 |

## 5. 数据与备份

| 路径 | 内容 | 丢失后果 |
| --- | --- | --- |
| `state.json` | 设备记录（含 token 的 sha256）、注册码摘要 | 设备需重新注册；注册码失效 |
| `cookie-secret` | session / ticket / viewer cookie 的 HMAC 密钥 | 所有登录态与 viewer cookie 立即失效 |
| `nginx/server_names.conf` | viewer 精确域名列表 | relay 重启会重建，期间 viewer 不可用 |
| `initial-password.txt` | 仅在未设置 `ADMIN_PASSWORD` 时存在 | 只能重置密码 |

设备 token 明文不在 `DATA_DIR`（只存 sha256），恢复备份后设备**不需要**重新 enroll。

```bash
# 手动备份
tar czf /opt/backup/devices-data-$(date +%F).tgz -C /opt/fde2e-desk data

# 每日 4 点、保留 14 天（crontab -e）
0 4 * * * tar czf /opt/backup/devices-data-$(date +\%F).tgz -C /opt/fde2e-desk data && find /opt/backup -mtime +14 -name 'devices-data-*.tgz' -delete
```

恢复：`docker compose ... down` → 解包到 `/opt/fde2e-desk` → `chown -R 1000:1000 data` → `up -d`（relay 启动会重写 `server_names.conf`，同步服务随后 reload）。

## 6. 升级

```bash
# 本地仓库根；先给现有镜像打标便于回滚
ssh gaubee-cloud 'docker tag fde2e-desk-relay:latest fde2e-desk-relay:rollback-$(date +%F)'
SERVER=gaubee-cloud ./deploy/deploy.sh
```

relay 重启期间设备短暂离线，agent 自动重连。只改 nginx 配置/同步脚本时用 `./deploy/deploy.sh --no-build`。

## 7. 回滚

```bash
ssh gaubee-cloud 'docker tag fde2e-desk-relay:rollback-2025-12-07 fde2e-desk-relay:latest'
ssh gaubee-cloud 'cd /opt/fde2e-desk && docker compose -f deploy/docker-compose.yml up -d --no-build --force-recreate'
```

或从上一个提交重新执行 `deploy.sh`。`state.json` 结构为 `version: 1`，回滚代码不需改数据。

## 8. 排障命令

```bash
docker compose -f deploy/docker-compose.yml ps          # 在 /opt/fde2e-desk 执行
docker logs --tail 200 desk-relay
curl -i https://devices.gaubee.com/api/health
docker exec edge nginx -t
docker exec edge nginx -T | sed -n '/devices-viewers/,+3p'
systemctl status devices-nginx-sync.service
journalctl -u devices-nginx-sync -n 50 --no-pager
ss -lntp | grep 18080
```

- viewer 地址打开的是主站：`server_names.conf` 缺该 slug 或同步服务没跑，见 troubleshooting。
- `Web UI 未构建` 503：运行时缺 `dist/web`；本地先构建 `web` 再跑 `runtime.mjs`（缺 `relay/dist/cli.js` 时脚本直接退出）。
- `data` 不可写会让启动即失败：容器以 uid 1000 运行。

更多按症状排查见 [troubleshooting.md](troubleshooting.md)。
