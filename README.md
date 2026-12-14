# Desk

自建设备远程控制：把 NAT 后的个人设备注册到你自己域名下的 relay，在浏览器里远程控制桌面。

[![npm](https://img.shields.io/npm/v/@fde2e/desk)](https://www.npmjs.com/package/@fde2e/desk) · [github.com/jixoai/desk](https://github.com/jixoai/desk)

`npm i -g @fde2e/desk` → 得到 `desk`（设备端）与 `desk-relay`（服务端）两个命令。

把 NAT 后的个人设备注册到自建 relay，在浏览器里远程控制桌面。串流由 [screen-relay](https://screen-relay.dev) 提供（H.264 over WebSocket，自带 viewer）；本仓库只负责设备注册、反向 WSS 隧道，以及把 engine 以「每设备独立 HTTPS 源站」的形式鉴权后暴露出来。

## 自建（通用，不绑定任何域名）

跑起来只需要三样东西：

1. **域名 + 两条 DNS**：`devices.example.com`（控制面）与 `*.example.com`（每台设备一个 viewer 子域）。
2. **单层通配证书**：覆盖 `*.example.com` 与 `example.com`。Let's Encrypt 可用 DNS-01 签发；Caddy / Traefik 可自动。
3. **一个反向代理**：把这两个 Host 都转给 relay（relay 只监听 `127.0.0.1:18080`，TLS 由它终结）。

然后设置 `APP_ORIGIN=https://devices.example.com` 与 `VIEWER_DOMAIN=example.com` 即可，代码里没有硬编码域名。

> 本文用 `fde2e.com` 作示例。如果你的域名下**已经**有 `*.example.com` 通配站点：
> nginx 的**通配 server_name 优先于正则**，viewer 子域只能用精确名匹配，
> 才需要 `devices-nginx-sync`（relay 生成 server_name 列表、宿主机同步并 reload）。
> 干净域名只要写一个通配 vhost，可以完全不用这个同步服务。

## 架构

```
browser ── https ──► edge nginx（TLS：*.fde2e.com）
                     │  desk.fde2e.com   -> 控制面（SPA + /api/*）
                     │  <slug>.fde2e.com    -> viewer（Host 原样透传）
                     ▼
                   relay（Node，Docker，127.0.0.1:18080）
                     │  按 Host 分流；viewer cookie 鉴权；把浏览器 TCP 字节流转成 tunnel stream
                     │
                     └── wss /agent（设备主动连出，单连接多路复用）──► agent（设备端 CLI）
                                                                       │ 改写 Host / 删除 Origin / 注入 engine token
                                                                       ▼
                                                                 screen-relay engine 127.0.0.1:8080
```

- 隧道帧：`[1B type][4B streamId BE][4B payloadLength BE][payload]`，type 为 `1 OPEN / 2 DATA / 3 END / 4 CLOSE / 5 ERROR`；一条 stream 对应一条浏览器 TCP 连接，因此 HTTP keep-alive 天然可用。
- 设备与注册码持久化在 `DATA_DIR/state.json`（tmp+rename 原子写）；在线状态只在 relay 内存。

## 为什么这样设计

1. **每设备独立 origin**。screen-relay engine 校验 `Host` / `Origin`，且 viewer 页面禁止 iframe。给每个设备一个 `<slug>.fde2e.com` 后，Host 与 Origin 天然匹配、浏览器同源，engine 自带的 `/stream`、`/capabilities`、`/clipboard`、`/viewer.js` 全部原样工作，不需要自研视频前端。
2. **鉴权集中在 relay，凭据分级**。管理员只有一个密码（scrypt 比对 + HMAC 签名 cookie）；设备用一次性注册码换长期 token（relay 只存 sha256，token 不离开设备）；浏览器用 60 秒一次性 ticket 换 12 小时 viewer cookie。engine 不暴露公网，relay 是唯一校验点。
3. **agent 把 engine 当「回环可信客户端」**。engine 永远只绑 `127.0.0.1`（不传 `--public` / `--bind`）；agent 和局域网代理负责把请求 Host 改写成 `127.0.0.1:<port>`、删除 Origin、注入 engine token。同一份 engine 配置既能服务公网 relay，也能服务同网段直连。

## 快速开始

### 1. 服务端

前置：本机 Node.js ≥ 22 + pnpm（构建与组装在本地完成）；服务器 Linux + Docker（compose）、edge nginx、`desk.fde2e.com` 与 `*.fde2e.com` 的 DNS、覆盖 `*.fde2e.com` 的证书。服务器上需先有 `/opt/fde2e-desk/.env`：compose 强制要求 `ADMIN_PASSWORD`，缺失会直接报错。

```bash
# 本地仓库根：本地构建 -> 组装运行时 -> 同步 -> 服务器构建镜像 -> 启动 -> reload nginx -> 健康检查
SERVER=fde2e-cloud ./deploy/deploy.sh
```

镜像由服务器 `docker build` 完成，构建期不联网装依赖（`deploy/runtime.mjs` 在本地把 dist 与生产依赖组装成 `deploy/.runtime/`）。`deploy.sh` 还会安装 `devices-nginx-sync` 服务：relay 生成每台设备的精确 `server_name` 列表，宿主机每 10 秒同步给 edge nginx——edge 上若有 `*.fde2e.com` 通配主站，通配优先于正则，viewer 子域只能用精确名匹配。`.env` 准备、手动等价步骤与排障见 [docs/deploy.md](docs/deploy.md)。relay 在宿主机只暴露 `127.0.0.1:18080`，TLS 与路由由 edge nginx 负责。

### 2. 生成注册码

打开 `https://desk.fde2e.com`，用 `ADMIN_PASSWORD` 登录（未设置该变量时，首次启动会生成密码到 `DATA_DIR/initial-password.txt` 并打印到容器日志），点「添加设备」生成形如 `ABCDE-FGHJK` 的注册码（对话框同时给出可直接复制的 enroll 命令）：10 位 Crockford Base32，10 分钟内一次性有效。

### 3. 注册设备

设备需要 Node.js ≥ 22，以及 screen-relay（engine）。

```bash
# engine：全局安装，或用 SCREEN_RELAY_BIN 指向已有可执行文件
npm i -g screen-relay

# 设备端 CLI（一个包 @fde2e/desk，内含 desk 与 desk-relay 两个命令）
npm i -g @fde2e/desk

desk enroll https://desk.fde2e.com --code ABCDE-FGHJK
desk up -d
```

只有 `desk` 一个 npm 包：agent 与 relay 共用同一条隧道协议，必须版本一致，拆包会造成版本漂移；打包产物约 120 KB（依赖仅 `ws`）。服务端可以直接跑 `desk-relay`（环境变量同下），也可以用本仓库的 Docker 镜像。从源码构建：

```bash
pnpm install && pnpm build && pnpm bundle   # 产出 release/（可直接 npm publish 或 npm i -g ./release）
```

### 4. 常驻运行

```bash
desk up -d              # 后台运行（pid/日志在 ~/.local/state/fde2e-desk/）
desk service install    # 开机自启（macOS LaunchAgent / Linux systemd user unit，推荐）
desk status             # 注册信息、后台进程、engine 会话、relay 可达性
```

### 5. 控制

控制台里设备在线时点「控制」，会新开 `https://<slug>.fde2e.com` 的 viewer 标签页；之后的访问由该 origin 下的 12 小时 cookie 维持。

## CLI

| 命令 | 说明 |
| --- | --- |
| `desk enroll <serverUrl> --code <CODE> [--name NAME]` | 用一次性注册码注册本机，写入 `~/.config/fde2e-desk/config.json`（0600） |
| `desk up [-d] [--port 8080]` | 确保 engine 在回环就绪并连接 relay；默认前台，`-d` 后台 |
| `desk down` | 停止后台 agent 与 screen-relay 会话 |
| `desk status [--json]` | 查看注册 / 在线 / engine 会话 / relay 可达性 |
| `desk lan [--port 8080] [--proxy-port 8081] [--bind 0.0.0.0] [--json]` | 局域网直连：engine 仍只绑回环，另起局域网代理 |
| `desk doctor [--json] [--open]` | 自检依赖、macOS 权限、engine 会话、relay 连通性 |
| `desk service install`、`uninstall`、`status` | 开机自启 / 卸载 / 查看状态 |
| `desk logs [-n 80]` | 查看后台日志尾部（默认 80 行） |
| `desk version` | 版本号 |

`--foreground` 是 daemon / service 内部使用的参数，不作为用户接口。

设备端环境变量：

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `SCREEN_RELAY_BIN` | 空 | 显式指定 screen-relay 可执行文件；否则依次找本包依赖、`PATH` |
| `DEVICES_DEBUG` | 空 | 设为任意值时输出 debug 日志 |
| `XDG_CONFIG_HOME` / `XDG_STATE_HOME` | `~/.config` / `~/.local/state` | 配置与运行态目录 |

文件位置：配置 `~/.config/fde2e-desk/config.json`（0600）；pid、日志、`lan.key` 在 `~/.local/state/fde2e-desk/`。

## relay 环境变量

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `PORT` | `18080` | 监听端口 |
| `HOST` | `0.0.0.0` | 监听地址；生产用 compose 只映射到 `127.0.0.1` |
| `DATA_DIR` | `./data` | `state.json`、`cookie-secret`、`initial-password.txt` 所在目录 |
| `APP_ORIGIN` | `http://localhost:<PORT>` | 控制面 origin，如 `https://desk.fde2e.com`；**生产必须显式设置** |
| `VIEWER_DOMAIN` | 从 `APP_ORIGIN` 去掉第一段标签 | viewer 父域，如 `fde2e.com` → `<slug>.fde2e.com`；`localhost` 场景推导为 `localhost` |
| `NGINX_SERVER_NAMES` | 空 | 设置后 relay 把 viewer 的精确 `server_name` 列表写到该路径（compose 固定为 `/data/nginx/server_names.conf`）；不设置则宿主机 nginx 无法匹配 viewer 子域 |
| `ADMIN_PASSWORD` | 空 | 未设置则首次启动生成随机初始密码到 `DATA_DIR/initial-password.txt` 并打印到 stderr |
| `COOKIE_SECRET` | 空 | cookie/ticket 的 HMAC 密钥；未设置（或不足 16 字符）时改用 `DATA_DIR/cookie-secret`，不存在则生成 |
| `EXTRA_APP_HOSTS` | 空 | 逗号分隔的额外控制面 Host（内网 IP、调试别名等） |
| `RESERVED_SLUGS` | 空 | 逗号分隔的额外保留 slug，避免设备占用已有子域 |
| `WEB_DIR` | `dist/web` 或 `packages/web/dist` | 控制面前端静态目录 |

## 局域网直连与 SSH 隧道

engine 只认回环 Host，所以「`--bind 0.0.0.0` 直接给别的机器访问」会 403；而 engine 的 `--public` 只接受 https origin，http 直连同样过不了校验。`desk lan` 的做法是：engine 继续只绑回环，另起一个局域网代理（默认 `--port + 1`），用 `?key=` 换 cookie 后改写 Host、删除 Origin 并注入 token。

```bash
desk lan                                  # engine :8080（仅回环），代理 :8081，监听 0.0.0.0
desk lan --port 8080 --proxy-port 8081 --bind 0.0.0.0
desk lan --json                           # 输出 urls / key / engine token，勿外传
```

访问 `http://192.168.1.23:8081/?key=<key>`（首次带 key，换取 24 小时 `gd_lan` cookie），或 `http://<hostname>.local:8081/?key=<key>`。key 保存在 state 目录 `lan.key`（0600）。

| 方案 | 前提 | 访问方式 | 鉴权 | 说明 |
| --- | --- | --- | --- | --- |
| `desk lan` | 同网段、代理端口可达 | `http://<lan-ip>:8081/?key=...` | 24 小时 cookie | 明文 HTTP，无需证书；只应在可信网段使用 |
| SSH 隧道 | 能 SSH 到设备 | `ssh -N -L 8080:127.0.0.1:8080 user@host`，浏览器开 `http://127.0.0.1:8080` | engine 自身 token（`screen-relay status --json` 的 `tokenFile`） | 不额外起进程，但需自行携带 token；适合临时调试 |

## macOS 权限

engine 需要「屏幕与系统音频录制」与「辅助功能」权限。未授权时 engine 报 `Screen capture permission is missing`，表现为 `desk up` 起不来或 viewer 黑屏。

1. 打开「系统设置 > 隐私与安全性」，给**启动 devices 的那个 App**（Terminal / iTerm / DeepSeek Harness 等）勾选：屏幕与系统音频录制、辅助功能。
2. 完全退出并重新打开该 App（只关窗口不生效），再运行 `desk up` / `desk lan`。
3. `desk doctor` 会执行 `screen-relay doctor` 并给出结论；`desk doctor --open` 直接打开对应设置面板。

`desk service install` 由 launchd 启动、不经终端：先在前台跑一次 `desk up` 触发授权，再回到上述面板确认条目已勾选。

## 安全模型

| 对象 | 凭据 | 生命周期 | 存储 |
| --- | --- | --- | --- |
| 管理员 | 单个密码 | 长期 | `ADMIN_PASSWORD`，进程内只保留 scrypt 摘要 |
| 浏览器会话 | HMAC 签名 cookie `gd_session` | 30 天 | HttpOnly；HTTPS 下 Secure；SameSite=Lax |
| 设备 | 32B token，`Authorization: Bearer` 连 `/agent` | 长期 | relay 只存 sha256；设备端 `config.json` 0600 |
| 注册码 | 10 位 Crockford Base32 | 10 分钟、一次性 | relay 只存 sha256 |
| viewer | 一次性 ticket → `gd_view` cookie | ticket 60 秒 / cookie 12 小时 | host-only（无 Domain 属性），按设备子域天然隔离 |

- 设备 token 只出现在设备→relay 的 WSS 请求头中，永远不发给浏览器。
- 除 `/__auth` 外，viewer 域下所有请求都要求 `gd_view` cookie；WS 升级若带 `Origin`，必须等于该 viewer origin（浏览器一定会带）。
- 所有改状态的 `/api/*` 校验 `Origin === APP_ORIGIN`（无 Origin 的 CLI/curl 放行，设备注册走这条通道）。
- 登录失败按 IP 限速：15 分钟内 10 次后返回 429。
- viewer 页面不可 iframe（engine 与 relay 的错误页都带 `X-Frame-Options: DENY`）。

## 已知限制

- 单管理员：没有多用户、角色或审计；日志只到进程 stdout（容器按 json-file 轮转）。
- viewer 域名受证书约束：单层通配 `*.fde2e.com` 只能承载 `<slug>.fde2e.com`；换层级需要自备覆盖该层级的证书并设置 `VIEWER_DOMAIN`。
- viewer 子域依赖 relay 生成的精确 `server_name` 列表与宿主机同步服务；edge 上存在通配 `*.fde2e.com` 主站时通配优先于正则，列表未同步前 viewer 地址会落到主站。
- Clipboard API 需要安全上下文：`https://<slug>...` 可用；`http://<lan-ip>` 下不可用（`localhost` 例外）。
- 在线状态只在内存：relay 重启后要等 agent 重连（退避上限 30 秒）才恢复在线显示。
- 单 relay 实例：`state.json` 是本地文件，没有多实例共享。
- 设备 token 没有轮换接口：凭据泄露时在控制台删除设备并重新注册。
- 隧道是单连接：agent 与 relay 断开时该设备所有 viewer 连接同时中断，agent 自动重连（1s→30s 指数退避）。
- 单条 stream 缓冲上限 16 MiB，超限关闭该 stream。

## 开发

### 目录结构

```
devices/
├── packages/            以下四个是内部 workspace 包，都不单独发布
│   ├── shared/          隧道帧协议、类型、品牌常量
│   ├── agent/           设备端 CLI（bin: desk）
│   ├── relay/           服务端（bin: desk-relay）
│   └── web/             控制面 React 前端
├── scripts/             bundle-release.mjs（合成单包）、test-package.sh（打包冒烟测试）
├── deploy/              Dockerfile、docker-compose.yml、nginx vhost、deploy.sh
├── release/             pnpm bundle 的产物：唯一发布物 @fde2e/desk
└── docs/                design.md（冻结契约）、deploy.md、troubleshooting.md
```

### 构建

```bash
pnpm install
pnpm --filter @fde2e/desk-shared build
pnpm --filter @fde2e/desk-web build
pnpm --filter @fde2e/desk-relay build     # tsc 后运行 sync-web，把 web 产物复制到 relay/dist/web
pnpm --filter @fde2e/desk-agent build           # 设备端 CLI
pnpm bundle                                    # 合成发布包 release/（2 个 bin + web 控制台）
pnpm test:package                              # 打 tarball、隔离安装、跑两个 bin
```

### PR 预览包

PR 的 CI 全部通过后会用 pkg.pr.new 发布该 commit 对应的 `@fde2e/desk` 预览，并在 PR 中更新安装评论。需要在 GitHub 仓库安装 [pkg.pr.new GitHub App](https://github.com/apps/pkg-pr-new)。预览不发布到 npm，也不会移动正式版本标签。

仓库协作者可在 PR 对话中单独评论 `/pkg-pr-new` 重新构建当前 head；也可以从 Actions 手动运行 `pkg-pr-new preview` 并填写 PR 编号。评论命令只接受新建、内容完全匹配的评论；构建固定到解析时的 PR head SHA，PR 代码只获得只读权限。

PR 评论会附上可直接复制执行的全局安装命令；安装后可使用 `desk` 与 `desk-relay` 两个 CLI。每个 PR commit 对应独立预览，不会覆盖 npm 正式版本。

`issue_comment` workflow 由默认分支上的定义触发，因此本功能的 slash command 要在包含 workflow 的 PR 合并后生效；当前 PR 的自动 CI 预览不受此限制。

relay 构建时若 `packages/web/dist` 不存在，`sync-web` 会跳过（relay 仍能启动，但控制台返回 503）。`deploy/deploy.sh` 会按上面顺序构建，随后运行 `deploy/runtime.mjs` 组装部署运行时。

### 本地联调

```bash
# 终端 1：relay + 控制面（本机 http 场景，cookie 不带 Secure）
APP_ORIGIN=http://localhost:18080 VIEWER_DOMAIN=localhost ADMIN_PASSWORD=dev \
  node packages/relay/dist/cli.js

# 终端 2：设备端
node packages/agent/dist/cli.js enroll http://localhost:18080 --code <CODE>
node packages/agent/dist/cli.js up --port 8080
```

- 控制台：`http://localhost:18080`
- viewer：`http://<slug>.localhost:18080`（浏览器把 `*.localhost` 解析到 127.0.0.1）
- 改了前端：重新构建 web 后，用 `WEB_DIR=$PWD/packages/web/dist` 启动 relay，否则会读到 `relay/dist/web` 里的旧副本。

## 文档

- [docs/design.md](docs/design.md)：设计说明与冻结契约（协议、API、鉴权）
- [docs/deploy.md](docs/deploy.md)：服务器部署、备份、升级、回滚
- [docs/troubleshooting.md](docs/troubleshooting.md)：按症状排查
- [packages/agent](packages/agent/README.md) / [packages/relay](packages/relay/README.md) / [packages/shared](packages/shared/README.md)：分包文档

MIT License，见 [LICENSE](LICENSE)。
