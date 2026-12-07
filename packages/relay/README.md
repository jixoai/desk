> 内部包（workspace）：**不单独发布到 npm**。对外只发布 `@jixo/devices`（见仓库根 README 的 `pnpm bundle`）。

# @gaubee/devices-relay

Gaubee Devices 的自托管服务端（bin：`devices-relay`）：设备注册表、反向 WSS 隧道、控制面 SPA 托管，以及按 `<slug>.<VIEWER_DOMAIN>` 分流并鉴权的 viewer 反代。

> 当前随仓库分发，未发布到公共 npm registry。完整产品说明见[仓库根 README](../../README.md)。

## 运行（Docker，推荐）

推荐用仓库的一键部署脚本（本地构建 + 组装运行时 + 服务器 `docker build`，构建期不联网装依赖）：

```bash
# 仓库根
SERVER=gaubee-cloud ./deploy/deploy.sh
```

只想在本机起镜像时，先攒运行时再构建（`deploy/runtime.mjs` 需要先有 `packages/relay/dist`）：

```bash
pnpm --filter @gaubee/devices-shared build
pnpm --filter @gaubee/devices-web build
pnpm --filter @gaubee/devices-relay build
node deploy/runtime.mjs

docker build -t gaubee-devices-relay:latest deploy/.runtime
mkdir -p data          # 容器以 uid 1000（node）运行，Linux 上必要时: sudo chown -R 1000:1000 data
docker run -d --name devices-relay --restart unless-stopped \
  -p 127.0.0.1:18080:18080 -v "$PWD/data:/data" \
  -e APP_ORIGIN=https://devices.gaubee.com -e VIEWER_DOMAIN=gaubee.com \
  -e ADMIN_PASSWORD='change-me' gaubee-devices-relay
```

`deploy/Dockerfile` 是备用的单阶段构建路径（构建期 `pnpm install`，需要联网）：`docker build -f deploy/Dockerfile -t gaubee-devices-relay .`

镜像内以非 root 的 `node` 用户运行、`DATA_DIR=/data`，并带 `/api/health` 健康检查。生产部署、compose、备份与升级见 [docs/deploy.md](../../docs/deploy.md)。

## 从源码运行

需要 Node.js ≥ 22。

```bash
pnpm install
pnpm --filter @gaubee/devices-shared build
pnpm --filter @gaubee/devices-web build
pnpm --filter @gaubee/devices-relay build     # tsc 后把 web 产物复制到 relay/dist/web

APP_ORIGIN=http://localhost:18080 VIEWER_DOMAIN=localhost ADMIN_PASSWORD=dev \
  node packages/relay/dist/cli.js
```

## 环境变量

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `PORT` | `18080` | 监听端口 |
| `HOST` | `0.0.0.0` | 监听地址 |
| `DATA_DIR` | `./data` | `state.json`、`cookie-secret`、`initial-password.txt` 所在目录 |
| `APP_ORIGIN` | `http://localhost:<PORT>` | 控制面 origin；生产必须显式设置，且与浏览器地址完全一致 |
| `VIEWER_DOMAIN` | 从 `APP_ORIGIN` 去掉第一段标签 | viewer 父域；`localhost` 场景推导为 `localhost` |
| `ADMIN_PASSWORD` | 空 | 未设置则首启生成随机初始密码到 `DATA_DIR/initial-password.txt` |
| `COOKIE_SECRET` | 空 | HMAC 密钥；未设置（或不足 16 字符）时改用 `DATA_DIR/cookie-secret`，不存在则生成 |
| `EXTRA_APP_HOSTS` | 空 | 逗号分隔的额外控制面 Host |
| `NGINX_SERVER_NAMES` | 空 | 设置后，把 viewer 的精确 `server_name` 列表写到该路径（供宿主机同步到 edge nginx；compose 固定为 `/data/nginx/server_names.conf`） |
| `RESERVED_SLUGS` | 空 | 逗号分隔的额外保留 slug |
| `WEB_DIR` | 构建产物 `dist/web` | 控制面前端静态目录 |

## 接口

- `GET /api/health`、`POST /api/login`、`POST /api/logout`、`GET /api/me`
- `GET /api/devices`、`POST /api/enroll-code`、`POST /api/devices/enroll`
- `POST /api/devices/:id/open`（发 60 秒一次性 viewer ticket）、`PATCH /api/devices/:id`（改名）、`DELETE /api/devices/:id`
- `WSS /agent`：设备隧道（`Authorization: Bearer <deviceToken>`），单连接多路复用
- `<slug>.<VIEWER_DOMAIN>`：viewer 鉴权（ticket → cookie）后把原始字节流转给设备

协议、鉴权细节与冻结 API 见 [docs/design.md](../../docs/design.md)。

## 数据

`DATA_DIR` 下只有 `state.json`（设备与注册码摘要，原子写）、`cookie-secret`、`initial-password.txt`，以及设置 `NGINX_SERVER_NAMES` 后生成的 `nginx/server_names.conf`（启动、注册、删除设备时原子重写）。设备 token 明文不落盘（只存 sha256），在线状态只在内存。

更多：[部署手册](../../docs/deploy.md)、[排障手册](../../docs/troubleshooting.md)。