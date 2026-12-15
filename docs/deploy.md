# 部署手册

一套生产部署：Docker 跑 relay，宿主机上的 1Panel OpenResty 终止 TLS 并按 Host 分流。
控制面 `https://desk.fde2e.com`，viewer `https://<slug>.desk.fde2e.com`。构建在本机完成，镜像构建与运行在服务器。

> 当前生产实例：阿里云 ECS `fde2e-cloud`（`47.117.152.3`），部署目录 `/opt/fde2e-desk`。
> viewer 证书需覆盖 `*.desk.fde2e.com`，并将 `desk.fde2e.com` 加入 SAN；证书由 acme.sh DNS-01 签发。
> 备案恢复前，**不要依赖明文 HTTP 做任何校验**：阿里云可能直接拒绝 80 端口，一律走 HTTPS。

## 0. 前置条件

- 本机（构建机）：Node.js ≥ 22、pnpm、到服务器的 `ssh` + `rsync`。
- 服务器：Linux + Docker（命令需 `sudo`）、1Panel OpenResty 边缘容器（host 网络）。
- DNS：`desk.fde2e.com` 与泛解析 `*.desk.fde2e.com` 指向该服务器；证书覆盖 `desk.fde2e.com` 和 `*.desk.fde2e.com`。设备域名是 `<slug>.desk.fde2e.com`，单独的 `*.fde2e.com` 不覆盖这一层级。
- 服务器目录 `/opt/fde2e-desk`，其中 `data/` 挂载为容器 `/data`。

为什么在本地构建：`deploy/runtime.mjs` 把 relay 的 `dist`（含 web）与生产依赖组装成 `deploy/.runtime/app`，并生成只做 `COPY` 的 Dockerfile，服务器 `docker build` 无需联网装依赖。

## 1. 目录布局

```
/opt/fde2e-desk/
├── .env                        # compose 变量，chmod 600（首次部署由 deploy.sh 生成）
├── data/                       # 容器 /data，uid 1000
│   ├── state.json
│   ├── cookie-secret
│   └── nginx/server_names.conf # relay 生成，供宿主机同步
├── deploy/
│   ├── docker-compose.yml
│   ├── nginx/desk.fde2e.com.conf
│   ├── scripts/{nginx-sync.sh,fde2e-desk-nginx-sync.service}
│   └── .runtime/               # 本地生成：Dockerfile + app/
└── scripts/                    # deploy.sh 同步 deploy/scripts/* 的落点
```

服务器上还有（由 `deploy.sh` 安装）：

| 路径 | 作用 |
| --- | --- |
| `/opt/1panel/apps/openresty/openresty/conf/conf.d/desk.fde2e.com.conf` | 边缘 vhost（控制面 + viewer），容器内路径 `/usr/local/openresty/nginx/conf/conf.d/` |
| `/opt/1panel/apps/openresty/openresty/conf/conf.d/desk-viewers/server_names.conf` | 同步服务写入的 viewer 精确域名列表，**不要手改** |
| `/etc/systemd/system/fde2e-desk-nginx-sync.service` | 域名同步常驻服务 |

边缘容器：`1Panel-openresty-uerE`（`1panel/openresty`，**host 网络**）。
所以容器内的 `127.0.0.1` 就是宿主机回环，vhost 可以直连 relay 的 `127.0.0.1:18080`。

## 2. viewer 域名如何生效

边缘上已有 `server_name fde2e.com *.fde2e.com;` 的主站（`alpha-wildcard.conf`），而 nginx 中**精确 server_name 恒压正则/通配**，但**通配优先于正则**，因此 `<slug>.desk.fde2e.com` 必须逐个列出精确名，不能靠正则。实现分三段：

1. relay 在启动、设备注册、设备删除时，把所有设备的精确域名写成一行 `server_name ...;`，原子写入 `NGINX_SERVER_NAMES`（容器内 `/data/nginx/server_names.conf`）。
2. 宿主机 `fde2e-desk-nginx-sync.service`（root）常驻跑 `deploy/scripts/nginx-sync.sh`：每 10 秒比对 sha256，有变化就复制到 `conf.d/desk-viewers/`，先 `docker exec 1Panel-openresty-uerE /usr/local/openresty/bin/openresty -t` 校验，通过后 `-s reload`；失败保留旧配置。
3. viewer vhost 用 `include .../conf.d/desk-viewers/server_names.conf;` 引入该列表。

新设备注册后通常 10 秒内生效；同步服务停掉时已注册设备仍可用，新设备子域会落到主站。

## 3. 首次部署

```bash
# 本地仓库根；脚本会自动生成 .env（含随机 ADMIN_PASSWORD）、建目录、装同步服务、装 vhost、启动容器
./deploy/deploy.sh
```

首次运行会在输出里打印 `>>> 首次部署，管理员密码: ...`（同时写入服务器 `/opt/fde2e-desk/.env`，0600）。请立刻保存。

可选环境变量：

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `SERVER` | `fde2e-cloud` | ssh 别名 |
| `REMOTE_DIR` | `/opt/fde2e-desk` | 服务器部署目录 |
| `EDGE_CONTAINER` | `1Panel-openresty-uerE` | OpenResty 容器名 |
| `EDGE_CONF_DIR` | `/opt/1panel/apps/openresty/openresty/conf/conf.d` | 宿主机 conf.d |
| `APP_HOST` / `VIEWER_DOMAIN` | `desk.fde2e.com` / `desk.fde2e.com` | 控制面与 viewer 父域 |
| `BASE_IMAGE` | `node:22-alpine` | 镜像基础（服务器上需已有或可拉取） |

`--no-build`：只同步文件并重装 vhost/同步服务、不重建镜像（仍会 `up -d` 保证容器存在）。

脚本步骤：本地构建 `shared` → `web` → `relay` 并 `node deploy/runtime.mjs` → `ssh` 建目录、`chown data` → `rsync` 源码 →（全量时）同步 `.runtime` 并在服务器 `sudo docker build` → 引导 `.env` → 安装/刷新同步脚本与 unit → `scp` vhost 并 `openresty -t` → `sudo docker compose --env-file ... up -d` → reload → 等 viewer 域名同步 → `https://desk.fde2e.com/api/health`。

## 4. edge vhost 要点

文件 `deploy/nginx/desk.fde2e.com.conf`，四个 server 块：

- `desk.fde2e.com:80` → 301 到 https
- `desk.fde2e.com:443` → 反代 `127.0.0.1:18080`
- viewer `:80` → include 域名列表，301 到 https
- viewer `:443` → include 域名列表，反代 `127.0.0.1:18080`

共同要点：

- 必须 `proxy_set_header Host $host`；用 `$proxy_host` 会让 relay 认不出 viewer 子域。
- `Upgrade` / `Connection` 必须透传，否则 WebSocket 握手失败（浏览器侧表现为 1006）。
- 视频是长连接大流量：`proxy_buffering off`、`proxy_read_timeout 3600s`。
- OpenResty 1.21 不支持 `http2 on;` 指令，用 `listen 443 ssl http2;`。
- `include` 是**容器内路径** `/usr/local/openresty/nginx/conf/conf.d/desk-viewers/server_names.conf`；宿主机对应 `EDGE_CONF_DIR/desk-viewers/server_names.conf`。

## 5. 验证

```bash
curl -fsS https://desk.fde2e.com/api/health && echo            # {"ok":true,...}
sudo docker logs --tail 50 desk-relay                          # listening / app / viewers / data / devices
systemctl is-active fde2e-desk-nginx-sync.service              # active
sudo cat /opt/1panel/apps/openresty/openresty/conf/conf.d/desk-viewers/server_names.conf
```

登录控制台 → 添加设备 → 设备上 `desk enroll https://desk.fde2e.com --code XXX` → `desk up -d` → 卡片在线 → 点「控制」打开 `https://<slug>.desk.fde2e.com`。

## 6. 环境变量

| 变量 | 生产值 | 说明 |
| --- | --- | --- |
| `APP_ORIGIN` | `https://desk.fde2e.com` | 必须与浏览器地址完全一致，否则写请求被 CSRF 拒绝 |
| `VIEWER_DOMAIN` | `desk.fde2e.com` | 设备 viewer 为 `<slug>.desk.fde2e.com`，必须被证书覆盖 |
| `ADMIN_PASSWORD` | 首次部署随机生成 | compose 强制要求，缺失直接报错 |
| `COOKIE_SECRET` | 首次部署随机生成 | **必须随 `data/` 备份** |
| `NGINX_SERVER_NAMES` | `/data/nginx/server_names.conf` | compose 已固定；不设置则 relay 不写域名列表，viewer 无法被匹配 |
| `EXTRA_APP_HOSTS` | `127.0.0.1` | 容器 HEALTHCHECK/内网探活用的额外控制面 Host |
| `PORT` / `DATA_DIR` | `18080` / `/data` | 容器内固定 |

## 7. 数据与备份

| 路径 | 内容 | 丢失后果 |
| --- | --- | --- |
| `state.json` | 设备记录（含 token 的 sha256）、注册码摘要 | 设备需重新注册；注册码失效 |
| `cookie-secret` | session / ticket / viewer cookie 的 HMAC 密钥 | 所有登录态与 viewer cookie 立即失效 |
| `nginx/server_names.conf` | viewer 精确域名列表 | relay 重启会重建，期间 viewer 不可用 |
| `initial-password.txt` | 仅在未设置 `ADMIN_PASSWORD` 时存在 | 只能重置密码 |

设备 token 明文不在 `DATA_DIR`（只存 sha256），恢复备份后设备**不需要**重新 enroll。

```bash
tar czf /opt/backup/desk-data-$(date +%F).tgz -C /opt/fde2e-desk data
```

恢复：`sudo docker compose --env-file .env -f deploy/docker-compose.yml down` → 解包到 `/opt/fde2e-desk` → `sudo chown -R 1000:1000 data` → `up -d`。

## 8. 升级与回滚

```bash
# 升级（先打回滚标签）
ssh fde2e-cloud 'sudo docker tag fde2e-desk-relay:latest fde2e-desk-relay:rollback-$(date +%F)'
./deploy/deploy.sh

# 回滚
ssh fde2e-cloud 'sudo docker tag fde2e-desk-relay:rollback-YYYY-MM-DD fde2e-desk-relay:latest'
ssh fde2e-cloud 'cd /opt/fde2e-desk && sudo docker compose --env-file .env -f deploy/docker-compose.yml up -d --force-recreate'
```

relay 重启期间设备短暂离线，agent 自动重连。只改 nginx 配置/同步脚本时用 `./deploy/deploy.sh --no-build`。

## 9. 排障

```bash
ssh fde2e-cloud 'cd /opt/fde2e-desk && sudo docker compose --env-file .env -f deploy/docker-compose.yml ps'
ssh fde2e-cloud 'sudo docker logs --tail 200 desk-relay'
curl -i https://desk.fde2e.com/api/health
ssh fde2e-cloud 'sudo docker exec 1Panel-openresty-uerE /usr/local/openresty/bin/openresty -t'
ssh fde2e-cloud 'systemctl status fde2e-desk-nginx-sync.service'
```

- viewer 地址打开的是主站：`server_names.conf` 缺该 slug 或同步服务没跑，见 troubleshooting。
- `Web UI 未构建` 503：运行时缺 `dist/web`；本地先构建 `web` 再跑 `runtime.mjs`。
- `data` 不可写会让启动即失败：容器以 uid 1000 运行。
- `ADMIN_PASSWORD is missing a value`：`docker compose` 默认在 compose 文件目录找 `.env`，必须显式 `--env-file /opt/fde2e-desk/.env`。

更多按症状排查见 [troubleshooting.md](troubleshooting.md)。
