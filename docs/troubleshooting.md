# 排障手册

按症状查。除特别说明，命令都在**设备端**执行；relay 侧命令在服务器的 `/opt/fde2e-desk` 执行。

## 0. 先跑这三条

```bash
desk doctor            # 依赖 / macOS 权限 / engine 会话 / relay 连通性；有问题返回退出码 1
desk status            # 注册信息、后台 agent、engine 会话、relay 是否可达
desk logs -n 100       # 后台 agent 日志（= ~/.local/state/fde2e-desk/agent.log）
```

`desk doctor --json` 会输出 `screenRelayDoctor`、`session`、`enrolled`、`relayReachable` 等字段，贴 issue 时用它。relay 侧对应的是 `docker logs --tail 200 desk-relay`；viewer 域名相关问题另看 `systemctl status devices-nginx-sync.service`。

## 1. 403 Forbidden

**A. 直接访问 engine 被拒**

症状：浏览器打开 `http://<设备IP>:8080` 或 `http://127.0.0.1:8080`（非本机）得到 403；或把 engine `--bind 0.0.0.0` 后别的机器访问 403。

原因：engine 只接受回环 Host。`desk up` / `desk lan` 启动 engine 时都不传 `--public`、`--bind`，由 agent / 本地代理把请求改写成「带 token 的回环客户端」。engine 的 `--public` 又只接受 https origin，所以用 http 直连同样过不了校验。

处理：不要直连 engine。局域网访问用 `desk lan`，远程调试用 SSH 隧道（见根 README「局域网直连与 SSH 隧道」）。

**B. viewer 的 WebSocket 403**

症状：viewer 页面能打开但串流连不上；DevTools 显示 `cross-origin websocket rejected`。

原因：WS 升级请求若带 `Origin`，必须等于该设备的 viewer origin（`https://<slug>.<VIEWER_DOMAIN>`）。用 `https://<slug>.desk.fde2e.com` 以外的地址（例如改过 Host 的反代、内网 IP）访问就会失败。

**C. 改状态请求 403**

症状：登录正常、列表能看，但生成注册码/改名/删除/点控制返回 403 `forbidden`。

原因：`/api/*` 的写请求要求 `Origin === APP_ORIGIN`。常见于 `APP_ORIGIN` 配错（协议、端口、域名不一致），或经另一域名/IP 访问控制台。

处理：让 `APP_ORIGIN` 与浏览器地址栏完全一致；额外入口用 `EXTRA_APP_HOSTS`（但它只解除 Host 路由，Origin 校验仍需与 `APP_ORIGIN` 一致）。

## 2. macOS：屏幕录制权限缺失

症状：`desk up` 报 `screen-relay up 失败` 或 `screen-relay 未能就绪`；engine 日志含 `Screen capture permission is missing`；viewer 黑屏。

诊断：`desk doctor` 会执行 `screen-relay doctor`，并按 `permissions: fail` / `permission is missing` 判定失败。

处理：

1. 「系统设置 > 隐私与安全性 > 屏幕与系统音频录制」和「辅助功能」中，勾选**启动 devices 的 App**（Terminal / iTerm / DeepSeek Harness 等）。
2. 完全退出该 App 再重开（只关窗口不生效）。
3. `desk doctor --open` 会直接打开这两个设置面板。
4. 用 `desk service install` 由 launchd 启动时不经终端：先在前台跑一次 `desk up` 触发授权，再回面板确认条目已勾选。

## 3. 控制台显示设备离线

症状：设备卡片显示离线；点「控制」返回 409 `device_offline`；直接打开 viewer 显示 503「设备离线」。

排查顺序：

1. 设备端 `desk status`：`enrolled` 是否为 true、`daemon.running` 是否 true、`session.state` 是否 `ready`、`relayReachable` 是否 true。
2. `desk logs -n 100`：正常会有「已连接到 relay，等待控制请求」；断线会有「与 relay 的连接断开 (xxxx)，准备重连…」。
3. relay 日志：`设备上线: ...` / `设备离线: ...`。
4. 恢复：`desk up -d`；或 `desk service status` 后用 `launchctl` / `systemctl --user` 重启对应服务。

判定时延：relay 每 25 秒 ping 一次，连续 2 次没收到 pong 或 75 秒没有任何消息就判定离线，所以断网后卡片最长约 75 秒才变灰。反之 relay 重启后，要等 agent 重连（退避 1s→30s）才恢复在线。

设备日志出现 **「设备凭据被 relay 拒绝（401）」**：relay 不认这个 token（`data/` 丢失、设备被删除）。控制台删除该设备 → 重新生成注册码 → 重新 `desk enroll`。

## 4. viewer 打不开：链接过期 / 401 / 404

| 页面提示 | 原因 | 处理 |
| --- | --- | --- |
| 「链接无效或已过期」 | 一次性 ticket 只有 60 秒 | 回控制台重新点「控制」 |
| 「需要鉴权」 | 缺 `gd_view` cookie 或已过 12 小时 | 重新点「控制」；无痕窗口/清过 cookie 也会这样 |
| 「设备不存在」 | 该 slug 在 relay 里已删除 | 重新注册设备；确认访问的域名拼写正确 |
| 设备离线 | 隧道不在线 | 见 §3 |

若**所有浏览器同时**要求重新鉴权：`COOKIE_SECRET` 变了（容器重建且 `data/` 未持久化、或手动删了 `cookie-secret`）。恢复 `data/cookie-secret` 或重新登录即可。

viewer cookie 是 host-only 的（每个 `<slug>` 独立），所以点不同设备的「控制」互不影响。

## 5. WebSocket 1006 / 画面卡住 / 黑屏

症状：DevTools 的 WS 连接以 `1006`（abnormal closure）断开；画面停在最后一帧或一直转圈；nginx 可能伴随 504。

按链路逐段确认：

1. **nginx → relay**：`curl -i https://<slug>.desk.fde2e.com/__auth`，期望 401（缺 cookie），不应是 502/504。502 表示 relay 没起，504 表示超时。
2. **nginx 配置**：`Upgrade` / `Connection` 必须透传、`Host` 必须是原始 Host、`proxy_buffering off`、`proxy_read_timeout` 至少数百秒。用 `docker exec edge nginx -T | sed -n '/desk.fde2e.com/,/^}/p'` 看实际生效的配置。
3. **relay 日志**：`agent socket error`、`缓冲超限，已关闭`、设备上线/离线。WS 单帧上限 64 MiB，单 stream 积压上限 16 MiB，超限会关闭该 stream。
4. **设备端日志**：`与 relay 的连接断开 (1006)` 是网络抖动的正常表现，agent 会自动重连；期间该设备**所有** viewer 连接一起断（一条隧道多路复用）。
5. 局域网高带宽场景可先降低分辨率/帧率试，确认是否为吞吐问题而不是配置问题。

若 agent 日志是 `设备凭据被 relay 拒绝（401）` 或 `relay 关闭了连接: ...`（close code 1008），agent 会停止重连，按 §3 的 401 处理。

## 6. 端口被占用

症状：`screen-relay up 失败`（`EADDRINUSE`）；`desk lan` 日志 `局域网代理启动失败: listen EADDRINUSE`；relay 启动报 `relay 启动失败`。

```bash
lsof -nP -iTCP:8080 -sTCP:LISTEN        # macOS
ss -lntp | grep -E '8080|8081|18080'    # Linux
```

处理：`desk down` 停掉旧 agent 与 engine 会话；换端口 `desk up --port 8090`；`desk lan --port 8090 --proxy-port 8091`。注意 `lan` 的代理端口默认是 `--port + 1`，两个端口都要空闲，且不能相等。

## 7. relay 不可达

症状：`desk status` 的 relay 一行显示「不可达」；`desk enroll` 报 `无法连接 relay (URL): ...`；`desk doctor` 的 `relay reachable` 为 false。

```bash
curl -fsS https://desk.fde2e.com/api/health && echo
dig +short desk.fde2e.com
```

- 本机网络/代理问题：用 `curl -v` 看 TLS 与 DNS。
- 服务器：`docker compose -f deploy/docker-compose.yml ps`；`docker logs --tail 100 desk-relay`；`curl -i http://127.0.0.1:18080/api/health`（服务器上）。
- nginx：502 = relay 没起或端口不对；504 = 超时；证书问题会直接握手失败。

## 8. 注册码无效或已过期

症状：`desk enroll` 报 `注册失败: 注册码无效或已过期`（HTTP 400 `invalid_code`）。

- 注册码 10 位 Crockford Base32，**10 分钟**有效且**一次性**；relay 只存 sha256，无法找回。
- 输入会被归一化：忽略大小写与分隔符，`O→0`、`I/L→1`，所以 `ABCDE-FGHJK` 与 `abcdefghjk` 等价。
- 一个码成功用掉后再用必然失败；换个码重试前先确认第一次 enroll 是否其实已成功（看 `desk status` 是否已注册）。
- 处理：控制台重新「添加设备」生成新码。

## 9. 其他常见错误

| 现象 | 原因 / 处理 |
| --- | --- |
| 登录返回 429 `too_many_attempts` | 同一 IP 15 分钟内失败 10 次；等待或换网络 |
| 控制台 503 `Web UI 未构建` | 运行时缺 `dist/web`；仓库根重新构建 `web` → `relay` → `node deploy/runtime.mjs` 后重新部署 |
| 刚登录就变回未登录 | `COOKIE_SECRET` 变化或 `data/` 未持久化；挂载并恢复 `data` |
| 报 `unknown host: <Host>` | nginx 未透传原始 Host，或该域名既不是 `APP_ORIGIN` 也未列入 `EXTRA_APP_HOSTS` |
| 忘记管理员密码 | 首启生成的密码在 `data/initial-password.txt`，或 `docker logs desk-relay` 里搜「初始密码」；否则设置 `ADMIN_PASSWORD` 重启容器 |
| 改名后 viewer 地址没变 | slug 注册时生成且不变；改名只影响显示名 |
| 手动 `screen-relay up -d --public ...` 后 agent 不工作 | agent 要求 engine 只绑回环且无 `--public`；先 `desk down` 清理会话再 `desk up` |

## 10. viewer 地址打开的是主站 / 404

症状：打开 `https://<slug>.desk.fde2e.com` 看到主站页面或主站 404，而不是 jixoai viewer；但控制台里设备在线、点「控制」也生成了链接。

原因：edge 的主站 vhost 有 `server_name fde2e.com *.fde2e.com;`，nginx 里**通配优先于正则**，所以 viewer 子域只能靠 relay 生成的**精确** `server_name` 列表命中；列表缺失时请求落到主站。

排查：

1. `docker exec desk-relay printenv NGINX_SERVER_NAMES`：应为 `/data/nginx/server_names.conf`（compose 已配置）。
2. `cat /opt/fde2e-desk/data/nginx/server_names.conf`：应含 `server_name <slug>.desk.fde2e.com ...;`；如果还是 `__no_devices__.invalid`，说明 relay 没写（检查它是否拿到了 `NGINX_SERVER_NAMES`）。
3. `systemctl status devices-nginx-sync.service`、`journalctl -u devices-nginx-sync -n 50 --no-pager`：服务未运行就 `systemctl restart devices-nginx-sync`；日志 `nginx -t 失败，保留旧配置` 说明生成内容让 nginx 语法不通过。
4. `cat /opt/1panel/apps/openresty/openresty/conf/conf.d/desk-viewers/server_names.conf`：宿主机副本（同步服务每 10 秒拉一次）。
5. `docker exec edge nginx -T | sed -n '/desk-viewers/,+3p'`：确认生效的 include 与实际同步目录一致。

修复：新设备注册后最多等 10 秒；仍不生效则重启同步服务。不要把正则 `server_name` 加回 vhost——通配会先命中。
## 11. 画面卡顿 / relay-engine CPU 居高不下（软编回落）

症状：4K 屏下画面发顿、风扇响，`ps` 看到 `relay-engine` 长时间占用大几十个百分点 CPU。

原因有两层，先看日志分辨：

```bash
grep -E 'encoder:|x264 \[info\]|exceeded the frame budget' \
  ~/.local/state/screen-relay/default/engine.log | tail -5
```

**A. 只有 `x264 [info]: profile Constrained Baseline…`，没有 videotoolbox 行**

→ 当前解析到的 screen-relay engine 可能没有编进 `vt_encoder.mm`，编码器候选里只有软编
`x264`，`--encoder auto` 也只能落到软编。screen-relay 由部署方单独安装或通过
`SCREEN_RELAY_BIN` 指定，Desk 发布包不包含其 CLI 或引擎源码。确认 Desk 实际解析到的 CLI
版本与路径后，更新/构建对应的 screen-relay engine：

```bash
npm i -g screen-relay@latest
screen-relay install --backend macos    # 从源码编译引擎，约 1~2 分钟
desk down && desk up -d                 # 或在应用里「停止服务」再「启动本机服务」
```

**B. 先出现 `encoder: videotoolbox`，随后 `encode time exceeded the frame budget …
switching to x264`**

→ 硬编路径存在，但当前「分辨率 × 帧率」超预算（4K 下单帧 >16.6ms），watchdog 永久回落软编。
帧率阈值取决于机器、内容与编码器。当前 M2 的 4K H.264 基准约 26.6fps，30fps 也观察到
`24 of the last 30 frames` 超预算并回退 x264；不能把 30fps 当作所有主机的硬编保证。
本机降到 20fps 后，`/capabilities` 返回 `hardware_encoder:true`、`encoder_state:hardware_active`，
公网短测约 20fps、零停帧。需要同时核对这些字段和 viewer trace，启动日志中的 videotoolbox 仅代表初始选择。

```bash
SCREEN_RELAY_FPS=20 desk up -d
```

已运行的引擎会继续使用原 profile，修改环境后应先停止旧会话再启动；常驻服务的环境需要通过
`desk service install` 保存。它现在也保存 `SCREEN_RELAY_FPS`、`SCREEN_RELAY_ENCODER` 和
`SCREEN_RELAY_BITRATE_MIN/START/MAX`。不要通过强制编码器选项把不达标的 4K60 标成已通过。

公网停帧还可能来自带宽与突发排队：本机原 8Mbps 配置有 RTT 超过 1 秒及停帧，
2Mbps 起始/3Mbps 上限的 4K20、4K30 短测均无停帧。这是缓解配置，未实现自动带宽控制，也不证明原配置稳定。

screen-relay CLI 独立于 `@fde2e/desk` 安装。GUI 或服务环境找不到它时，将 screen-relay
安装到服务 PATH 可见的位置，或把 `SCREEN_RELAY_BIN` 设为 CLI 的绝对路径；若 CLI 是 Node
程序，还需确保服务启动环境能找到兼容的 Node.js。


## 12. WebRTC 重启、连接管理与延迟 trace

- Agent 启动前会占用状态目录中的 PID 文件。同一目录已有活跃 agent 时，重复执行 desk up 会失败，避免启动第二个桥。
- Engine 看门狗先用当前 token 探测。只有同一回环端口、同一会话 token 文件并明确报告 engine not ready after …s 时，才会尝试一次恢复。暂停或端口不同的会话不会被自动覆盖。
- 控制台连接抽屉显示传输方式、IP、浏览器、连接时长和 codec。显示“连接信息未上报”表示设备尚未发送新格式 roster。
- 暂停会断开现有观看者并阻止自动重连。页面出现“强制重连”后，人工操作会带 force=1。暂停状态写在 agent state 目录，重启后保留。
- viewer 的 trace 按实际采样间隔计算 fps 和码率，并记录 RTT、RTP 抖动、jitter buffer、解码耗时与桥端发帧率。首个样本没有增量时使用 null。摘要包含 p50、p95、最大值和连续停帧长度。
- viewer 打开「诊断 → 连接」可比较引擎、桥发送、浏览器三处帧率，以及目标、RTP payload 实际发送、浏览器实际接收码率。RTP payload 不含 RTP/SRTP、TURN 等头部开销，不能当作链路总带宽；不支持的统计显示为「—」。
- HEVC/AV1 的 WebRTC 应答无法应用，或 ICE 已连通但首帧解码超时，且宿主未明确排除 H.264 时，viewer 在原页面只切换一次到 H.264。诊断和 trace 保留原请求、协商结果和降级原因；刷新页面可重新尝试原 codec。
- 手动重连关闭原 peer 和会话后再连接；异常断流会写入 trace 事件，不应与重连后的稳定窗口合并验收。
- rttMs 是 ICE 候选对的往返时间，不能当作单向网络延迟。上游未提供的 networkMs、latencyMs、captureMs 和 encodeMs 保持 null。
- 上游 screen-relay 没有 lanes 能力信息时按旧协议打开默认 H.264 流，不附加 codec 查询参数。桥不会对旧宿主宣告 HEVC 或 AV1。

## 13. CU 服务不可用（desk-cu 未启动 / health 失败）

- `desk logs` 出现「未找到 desk-cu」：构建 `go/bin/desk-cu`（`go -C go build ./cmd/desk-cu`）或用
  `DESK_CU_BIN` 指向可执行文件。CU 缺失只影响 AI 观察/操作，不影响远程控制。
- 查看发现文件 `~/.local/state/fde2e-desk/cu/endpoint.json`，再用其中的 `base_url` 请求
  `GET /cu/v1/health`。health 失败说明文件已过期；下次 `desk up` 会覆盖，崩溃时 agent 会自动重启服务。
- 子进程日志在 `~/.local/state/fde2e-desk/cu/desk-cu.log`（token/配对码已脱敏）。连续重启失败会
  在 agent 日志里写 error；先修二进制或权限，再 `desk down && desk up -d`。
- engine/bridge 故障不会回收 CU：agent 会保持常驻并按退避恢复 engine/桥。只有 `desk down`
  或 SIGINT/SIGTERM 会关闭 CU。接续到的外部 CU 不属于本次 agent，`desk down` 不会杀它。
- 不要给 `desk-cu` 安装 Windows 服务：session 0 无法采集桌面或注入输入。自启动只走登录用户的
  agent（LaunchAgent / systemd user unit / 用户级启动项）。
