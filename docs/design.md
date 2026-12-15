# Desk — 设计说明（冻结契约 v1）

> 目标：把局域网/公网中的个人设备注册到一个控制面，在浏览器中远程接管桌面。
> 底层采集、编码与输入由 [screen-relay](https://screen-relay.dev) 提供；本项目负责设备注册、反向隧道、
> 鉴权，并通过 desk-rtc 提供 WebRTC viewer；screen-relay 自带 viewer 保留作标准串流回退。

状态：v1 契约（2025-12-07 起）。改动需同步更新本文件与 `packages/shared/src/types.ts`。

## 1. 为什么是「每设备子域 + 反向隧道 + 独立 WebRTC viewer」

- screen-relay engine 绑 127.0.0.1，所有数据端点要 `Authorization: Bearer <token>`；
  viewer 页面 `X-Frame-Options: DENY` / `frame-ancestors 'none'`，不能被 iframe 嵌入。
- engine 校验 `Host` / `Origin`，viewer 页面也不能被 iframe 嵌入；因此每个设备给一个
  **独立 HTTPS origin**（`https://<slug>.desk.fde2e.com`），使 viewer 同源且按设备隔离；授权后的
  控制入口进入 `/__rtc/viewer`，screen-relay 自带 viewer 仍可从 `/` 访问。
- 设备在 NAT 后：设备端 agent 主动连出 WSS 到 relay，relay 把浏览器 TCP 字节流复用进这条隧道。
  agent 本地把自己伪装成「带 token 的客户端」——token 永远不离开设备。

## 2. 拓扑

**HTTPS 请求与设备隧道**

```mermaid
flowchart LR
  subgraph Browser[浏览器]
    Console[控制台<br/>desk.fde2e.com<br/>SPA / API]
    Viewer[设备 Viewer<br/>&lt;slug&gt;.desk.fde2e.com<br/>RTC 页面或标准 viewer]
  end

  subgraph Server[公网入口与服务器]
    Nginx[Edge nginx<br/>TLS :443<br/>desk.fde2e.com + 精确 viewer Host]
    Relay[Relay<br/>Node / Docker<br/>127.0.0.1:18080]
    Nginx -->|HTTP，保留 Host| Relay
  end

  subgraph Device[设备，位于 NAT 后]
    Agent[Agent CLI<br/>主动连接 WSS /agent]
    RTC[desk-rtc<br/>loopback HTTP]
    Engine[screen-relay engine<br/>127.0.0.1:8080]
    Agent -->|/__rtc/*| RTC
    Agent -->|其他 HTTP / WS<br/>/、/viewer.js、/stream 等| Engine
    RTC <-->|NSL1 / WebSocket| Engine
  end

  Console -->|HTTPS：desk.fde2e.com| Nginx
  Viewer -->|HTTPS：&lt;slug&gt;.desk.fde2e.com| Nginx
  Relay <-->|持久 WSS 隧道<br/>按请求复用 streams| Agent
```

**WebRTC 媒体与控制数据**

```mermaid
flowchart LR
  Browser[浏览器中的 RTC viewer]
  Bridge[设备上的 desk-rtc]
  Engine[screen-relay engine]
  Turn[可选 TURN server]

  Browser <-->|ICE 建连<br/>DTLS-SRTP 视频<br/>DataChannel 输入 / 事件| Bridge
  Bridge <-->|NSL1 / WebSocket| Engine
  Browser -.直连受限时经 TURN 中继媒体.-> Turn
  Turn -.-> Bridge
```

- **打开设备**：控制台调用 `POST /api/devices/:id/open` 获取带一次性 ticket 的 viewer URL；浏览器访问 `/__auth?t=...` 后，relay 设置 viewer cookie 并跳转到 `/__rtc/viewer`。
- **信令与回退**：`/__rtc/*` 的 HTTPS 信令，以及标准 viewer 的页面资源、`/stream` 视频和相关 WebSocket 请求，都经过 nginx → relay → agent 隧道。relay 按 viewer Host 找到设备；每个 HTTP 请求或 WebSocket upgrade 使用独立 tunnel stream。agent 把 `/__rtc/*` 转给 desk-rtc，其余路径转给 screen-relay engine。RTC viewer 不可用时，`/` 仍可打开 screen-relay 自带 viewer。
- **媒体与输入**：SDP/ICE 信令经过 HTTPS 隧道；协商完成后，视频和 DataChannel 在浏览器与 desk-rtc 间经 ICE 尝试直连，受限网络可配置 TURN。输入和事件经 DataChannel 到 desk-rtc，再由 NSL1/WS 交给 screen-relay engine，不经过 relay 的 HTTP 隧道。
- **本项目域名**：控制面为 `https://desk.fde2e.com`，设备 viewer 为
  `https://<slug>.desk.fde2e.com`（`APP_ORIGIN=https://desk.fde2e.com`、
  `VIEWER_DOMAIN=desk.fde2e.com`）。DNS 需解析控制面和 `*.desk.fde2e.com`；证书需包含
  `desk.fde2e.com` 及 `*.desk.fde2e.com`。`*.fde2e.com` 只覆盖一层子域，不能覆盖设备 viewer。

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
- 一个 stream 承载一条 HTTP 请求或 WebSocket upgrade 连接；浏览器侧的 HTTP keep-alive 由 relay 处理，同一 TCP 连接上的后续请求各自转成 tunnel stream。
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
  浏览器跳转 `https://<slug>.desk.fde2e.com/__auth?t=...` → relay 校验后设置
  `gd_view_<slug>` cookie（HttpOnly; Secure; SameSite=Lax; 12h）→ 302 `/__rtc/viewer`。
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
desk enroll <serverUrl> --code <CODE> [--name NAME]
desk up [-d] [--port 8080]        # 确保 engine 并连接 relay（默认前台）
desk down
desk status [--json]
desk lan [--port 8080] [--proxy-port 8081] [--bind 0.0.0.0] [--json]
desk doctor [--json] [--open]
desk service install|uninstall|status
desk logs [-n 50]
desk version
```

- 配置：`$XDG_CONFIG_HOME/fde2e-desk/config.json`（默认 `~/.config/...`，0600）：
  `{ serverUrl, deviceId, slug, token, viewerHost, name }`。
- 运行态：`$XDG_STATE_HOME/fde2e-desk/`（`agent.pid`、`agent.log`、`screen-relay/`）。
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
  （`ws`、`@fde2e/desk-shared`）组装成自包含运行时目录 `deploy/.runtime/app`；
  镜像只做 COPY，构建期不联网装依赖，可在离线 / 国内服务器完成。
- 镜像：`deploy/.runtime/Dockerfile`（`node:22-alpine`，`BASE_IMAGE` 可换成国内镜像源），
  在服务器上 `docker build -t fde2e-desk-relay:latest`。
- 服务器 `/opt/fde2e-desk/{deploy/,data/}`；compose 只发布 `127.0.0.1:18080`，`data/` 归属 uid 1000。
- edge nginx：`/opt/1panel/apps/openresty/openresty/conf/conf.d/desk.fde2e.com.conf`，两个 server block：
  - 控制面 `server_name desk.fde2e.com`；
  - viewer `server_name` 由
    `include /etc/nginx/conf.d/desk-viewers/server_names.conf` 引入**精确域名列表**。
    必须用精确名：宿主机 `alpha-wildcard.conf` 的 `*.fde2e.com` 通配优先级高于正则，正则会被主站抢走。
    两个 block 都透传 Host / Upgrade、关闭缓冲、长超时（视频流是长连接）。
- 域名列表来源：relay 在启动 / 注册 / 删除设备时原子重写
  `DATA_DIR/nginx/server_names.conf`（`NGINX_SERVER_NAMES`）；宿主机 systemd 服务
  `devices-nginx-sync` 每 10s 比对文件、`nginx -t` 通过后 reload edge。
- 一键部署：`./deploy/deploy.sh`（本地构建 → rsync → 服务器 docker build → compose up →
  安装/重启同步服务 → reload nginx → 健康检查）。
- 环境变量：`PORT=18080 DATA_DIR=/data APP_ORIGIN=https://desk.fde2e.com
  VIEWER_DOMAIN=desk.fde2e.com ADMIN_PASSWORD=... COOKIE_SECRET=...
  NGINX_SERVER_NAMES=/data/nginx/server_names.conf`
