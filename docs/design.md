# Gaubee Devices — 设计说明（冻结契约 v1）

> 目标：把局域网/公网中的个人设备注册到一个控制面，在浏览器中远程接管桌面。
> 底层串流与输入由 [screen-relay](https://screen-relay.dev) 提供；本项目负责设备注册、反向隧道、
> 鉴权、以及把 screen-relay 自带 viewer 以每设备独立 HTTPS 源站的形式暴露出来。

状态：v1 契约（2025-12-07 起）。改动需同步更新本文件与 `packages/shared/src/types.ts`。

## 1. 为什么是「每设备子域 + 反向隧道 + 原版 viewer」

- screen-relay engine 绑 127.0.0.1，所有数据端点要 `Authorization: Bearer <token>`；
  viewer 页面 `X-Frame-Options: DENY` / `frame-ancestors 'none'`，不能被 iframe 嵌入。
- engine 校验 `Host` 必须等于 `--public` 的 authority，并校验 `Origin`；因此每个设备给一个
  **独立 HTTPS origin**（`<slug>.gaubee.com`）最省事：Host/Origin 天然匹配，浏览器同源，
  viewer 的 `/stream`、`/capabilities`、`/clipboard`、`/viewer.js` 全部原样工作，无需自研视频前端。
- 设备在 NAT 后：设备端 agent 主动连出 WSS 到 relay，relay 把浏览器 TCP 字节流复用进这条隧道。
  agent 本地把自己伪装成「带 token 的客户端」——token 永远不离开设备。

## 2. 拓扑

```
浏览器 ──https──> edge nginx (118.26.39.57:443, 通配证书 *.gaubee.com)
                    │  devices.gaubee.com            -> relay:18080（控制面 SPA + API）
                    │  <slug>.gaubee.com             -> relay:18080（viewer 代理，Host 透传）
                    ▼
                  relay (Node, Docker)  ──wss /agent──>  agent (设备端, Node CLI)
                    │                                      │ 读取本地 engine token
                    │                                      ▼
                    │                              screen-relay engine 127.0.0.1:8080
                    └── 每条浏览器连接 = 一个 tunnel stream（原始 TCP 字节管道）
```

- 域名：`APP_ORIGIN=https://devices.gaubee.com`，`VIEWER_DOMAIN=gaubee.com`（可配置；
  若将来签发 `*.devices.gaubee.com` 通配证书，改成 `devices.gaubee.com` 即可，无需改代码）。
- 为什么 viewer 不放在 `<slug>.devices.gaubee.com`：现有证书是 `*.gaubee.com`（单层通配），
  TLS 不覆盖多一层；DNS 通配是覆盖的。单层 slug 立即可用，零证书维护。

## 3. 隧道协议（relay <-> agent）

单个 WSS 连接，二进制帧：`[1B type][4B streamId BE][4B payloadLength BE][payload]`（9 字节头，自定界）。

| type | 名称 | 方向 | payload |
| ---: | --- | --- | --- |
| 1 | OPEN | relay→agent | 原始 HTTP 请求头（含 `\r\n\r\n`），latin1 字节。streamId 非 0 |
| 2 | DATA | 双向 | 原始字节 |
| 3 | END | 双向 | 空。发送方不再发送 DATA（半关闭） |
| 4 | CLOSE | 双向 | 空。结束 stream |
| 5 | ERROR | 双向 | UTF-8 错误文本（仅日志用） |

- streamId 由 relay 单调分配（uint32，非 0）。
- 一个 stream 承载一条浏览器 TCP 连接；HTTP keep-alive 天然工作（同 origin 连接复用）。
- 背压：relay 侧 socket `write()===false` 时 `ws.pause()`，`drain` 时 resume；
  agent 侧同理。单条 stream 缓冲上限 16 MiB，超限即关闭（防止内存爆炸）。
- agent 收到 OPEN 后：解析并重写请求头 →
  1) 删除客户端 `Authorization`；
  2) 若 `Upgrade: websocket`：在 `Sec-WebSocket-Protocol` 里追加 `bearer.<engineToken>`；
     否则追加 `Authorization: Bearer <engineToken>`；
  3) 原样保留 `Host`、`Origin`、`Cookie`、`Sec-WebSocket-*`；
  4) `net.connect(127.0.0.1, enginePort)`，写入改写后的头 + 后续 DATA，双向 pipe。

## 4. 鉴权

- 管理员：单用户，`ADMIN_PASSWORD`（scrypt 摘要比对，常量时间）；登录后发 HMAC 签名 cookie
  `gd_session`（HttpOnly; Secure; SameSite=Lax; 30d；payload `{"sub":"admin","exp":ts}`）。
- 设备：注册码 `code`（10 字符 Crockford Base32，TTL 10 分钟，一次性，服务端只存 sha256）→
  换取 `deviceToken`（32B base64url，服务端只存 sha256）。agent 用 `Authorization: Bearer` 连 `/agent`。
- viewer：控制面 `POST /api/devices/:id/open` 返回一次性 `viewerTicket`（HMAC，60s，含 deviceId）→
  浏览器跳转 `https://<slug>.<viewerDomain>/__auth?t=...` → relay 校验后设置
  `gd_view_<slug>` cookie（HttpOnly; Secure; SameSite=Lax; 12h）→ 302 `/`。
  viewer 域下除 `/__auth` 外全部要求该 cookie；WS 握手若有 `Origin` 必须是同源。
- 所有改状态的 `/api/*` 请求校验 `Origin === APP_ORIGIN`（CSRF）。

## 5. 控制面 API（冻结）

```
GET    /api/health                      -> {ok:true, version}
POST   /api/login        {password}     -> 204 + Set-Cookie; 401 invalid_password
POST   /api/logout                      -> 204
GET    /api/me                          -> {authenticated: boolean}
GET    /api/devices                     -> {devices: PublicDevice[]}
POST   /api/enroll-code                 -> {code, expiresAt}        (需登录)
POST   /api/devices/enroll {code,name?,hostname,platform,arch,agentVersion}
                                        -> {device: PublicDevice, token, viewerHost, serverUrl}
PATCH  /api/devices/:id  {name}         -> {device: PublicDevice}   (需登录)
DELETE /api/devices/:id                 -> 204                     (需登录)
POST   /api/devices/:id/open            -> {url}                    (需登录, 设备须在线)

PublicDevice = { id, name, slug, platform, arch, hostname, online, lastSeenAt, createdAt, viewerHost }
```

## 6. 设备端 CLI（实现）

```
devices enroll <serverUrl> --code <CODE> [--name NAME]
devices up [-d] [--port 8080]        # 确保 engine 并连接 relay（默认前台）
devices down
devices status [--json]
devices lan [--port 8080] [--proxy-port 8081] [--bind 0.0.0.0] [--json]
devices doctor [--json] [--open]
devices service install|uninstall|status
devices logs [-n 50]
devices version
```

- 配置：`$XDG_CONFIG_HOME/gaubee-devices/config.json`（默认 `~/.config/...`，0600）：
  `{ serverUrl, deviceId, slug, token, viewerHost, name }`。
- 运行态：`$XDG_STATE_HOME/gaubee-devices/`（`agent.pid`、`agent.log`、`screen-relay/`）。
- engine 由 `screen-relay` 启动且**只绑 127.0.0.1**（`screen-relay up -d --port <port>`）。
  token 位于 `<state>/screen-relay/token`：`screen-relay status --json` 不返回 tokenFile，
  需按它报告的日志目录推导。所有本地 / 隧道 / 局域网代理请求统一把 Host 改写成
  `127.0.0.1:<port>`、删除 `Origin`/`Referer`、注入 `Authorization`（WS 用
  `Sec-WebSocket-Protocol: nsl1, bearer.<token>`），因此不需要 `--public` 也不需要证书。
- `lan` 不连 relay：engine 仍只绑回环，另起局域网代理（默认 `port+1`）用 `?key=` 换
  `gd_lan` cookie，打印 `http://<lan-ip>:<proxyPort>/?key=<key>`；同网段浏览器直连，无需证书。
- 失败自愈：WS 断线指数退避（1s→30s，401 直接终止）；engine 丢失或检测到非回环则重拉。


## 7. 数据持久化

`DATA_DIR/state.json`（tmp+rename 原子写）：
```json
{ "version": 1,
  "devices": [{ "id","name","slug","platform","arch","hostname","tokenHash","createdAt","lastSeenAt" }],
  "enrollCodes": [{ "codeHash","expiresAt","createdAt" }] }
```
在线状态只在内存。`cookieSecret` 首次启动生成并写入 `DATA_DIR/secret`。

## 8. 部署（实现）

- 构建：`deploy/runtime.mjs` 在本地把 `packages/relay/dist`（含 `dist/web`）与两个生产依赖
  （`ws`、`@gaubee/devices-shared`）组装成自包含运行时目录 `deploy/.runtime/app`；
  镜像只做 COPY，构建期不联网装依赖，可在离线 / 国内服务器完成。
- 镜像：`deploy/.runtime/Dockerfile`（`node:22-alpine`，`BASE_IMAGE` 可换成国内镜像源），
  在服务器上 `docker build -t gaubee-devices-relay:latest`。
- 服务器 `/opt/devices/{deploy/,data/}`；compose 只发布 `127.0.0.1:18080`，`data/` 归属 uid 1000。
- edge nginx：`/etc/edge/conf.d/devices.gaubee.com.conf`，两个 server block：
  - 控制面 `server_name devices.gaubee.com`；
  - viewer `server_name` 由
    `include /etc/nginx/conf.d/devices-viewers/server_names.conf` 引入**精确域名列表**。
    必须用精确名：宿主机 `gaubee.conf` 的 `*.gaubee.com` 通配优先级高于正则，正则会被主站抢走。
    两个 block 都透传 Host / Upgrade、关闭缓冲、长超时（视频流是长连接）。
- 域名列表来源：relay 在启动 / 注册 / 删除设备时原子重写
  `DATA_DIR/nginx/server_names.conf`（`NGINX_SERVER_NAMES`）；宿主机 systemd 服务
  `devices-nginx-sync` 每 10s 比对文件、`nginx -t` 通过后 reload edge。
- 一键部署：`./deploy/deploy.sh`（本地构建 → rsync → 服务器 docker build → compose up →
  安装/重启同步服务 → reload nginx → 健康检查）。
- 环境变量：`PORT=18080 DATA_DIR=/data APP_ORIGIN=https://devices.gaubee.com
  VIEWER_DOMAIN=gaubee.com ADMIN_PASSWORD=... COOKIE_SECRET=...
  NGINX_SERVER_NAMES=/data/nginx/server_names.conf`

- 环境变量：`PORT=18080 DATA_DIR=/data APP_ORIGIN=https://devices.gaubee.com VIEWER_DOMAIN=gaubee.com ADMIN_PASSWORD=...`