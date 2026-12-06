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

## 6. 设备端 CLI（冻结）

```
devices enroll <serverUrl> --code <CODE> [--name NAME]
devices up [-d|--detach] [--port 8080] [--install]   # 确保 engine + 连 relay，默认前台
devices down
devices status [--json]
devices lan [--port 8080] [--bind 0.0.0.0] [--restart] [--json]   # 局域网直连模式（Q1）
devices doctor [--json]
devices service install|uninstall|status
devices logs
```

- 配置：`~/.config/gaubee-devices/config.json`（0600）：`{ serverUrl, deviceId, slug, token, viewerHost, name }`
- 运行态：`~/.local/state/gaubee-devices/`（pid、日志）
- engine 通过 `screen-relay` 依赖解析（`node_modules/screen-relay`）或 PATH；`up` 前
  `screen-relay up -d --public https://<viewerHost> --port <port>`，token 从
  `screen-relay status --json` 的 `tokenFile` 读取。
- `lan` 不连 relay：`--bind 0.0.0.0`，打印 `http://<lan-ip>:<port>/#token=<token>` 与 mDNS 名。
- 失败自愈：WS 断线指数退避（1s→30s）；engine 丢失则重拉。

## 7. 数据持久化

`DATA_DIR/state.json`（tmp+rename 原子写）：
```json
{ "version": 1,
  "devices": [{ "id","name","slug","platform","arch","hostname","tokenHash","createdAt","lastSeenAt" }],
  "enrollCodes": [{ "codeHash","expiresAt","createdAt" }] }
```
在线状态只在内存。`cookieSecret` 首次启动生成并写入 `DATA_DIR/secret`。

## 8. 部署

- Docker 镜像：`ghcr.io/gaubee/devices-relay:latest`（GitHub Actions 构建，linux/amd64），
  服务器用 `ghcr.nju.edu.cn/gaubee/devices-relay:latest` 拉取（现有基础设施同源镜像）。
- 服务器 `/opt/devices/{docker-compose.yml,data/}`，端口 `127.0.0.1:18080`。
- edge nginx 新增 `/etc/edge/conf.d/devices.gaubee.com.conf`：
  `devices.gaubee.com` + `~^(?<slug>[a-z0-9][a-z0-9-]*[a-z0-9])\.gaubee\.com$`，
  `proxy_pass http://127.0.0.1:18080`，透传 Host / Upgrade。
- 环境变量：`PORT=18080 DATA_DIR=/data APP_ORIGIN=https://devices.gaubee.com VIEWER_DOMAIN=gaubee.com ADMIN_PASSWORD=...`
