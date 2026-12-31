# WebRTC 桥（desk-rtc）契约

> 状态：已实现并在本机端到端验证（Chrome 解码 1280×720、输入记录到达引擎）。
> 关联：[architecture-v2.md](./architecture-v2.md) 的 ADR-1/ADR-2。

## 为什么需要它

引擎只提供 NSL1 over WebSocket（一条 H.264 帧流 + 输入/光标/剪贴板消息）。
浏览器端 WebRTC 能带来更低的缓冲与更好的拥塞表现，因此由 Go 进程 desk-rtc
把 NSL1 转成标准 WebRTC：信令、RTP、DataChannel 都在我们手里，引擎保持原样。

## 拓扑

```
浏览器 ── 同源 HTTPS ──> relay ──隧道──> agent ─┬─ /        ──> engine (NSL1/WS)
                                              └─ /__rtc/* ──> desk-rtc (WebRTC)
                                                                  └─ NSL1/WS ──> engine
```

- 不新增端口、不新增域名：复用引擎现有 origin、cookie 与鉴权。
- agent 按路径前缀分流，/__rtc/* 之外的请求行为完全不变。
- 桥只监听回环，由 agent 在引擎就绪后拉起、随 agent 退出回收。
- viewer ticket 验证成功后默认进入 `/__rtc/viewer`；`/` 保留为 screen-relay 标准串流回退。

## 与 CU 服务（desk-cu）的关系

`desk-rtc` 继续作为媒体传输层（architecture-v2 的 ADR-8：保留，不是已退役组件）。
CU 服务是另一个独立二进制：

- `desk-cu serve` 绑定自己的回环动态端口，写 `<stateDir>/cu/endpoint.json`，用 stdin EOF
  看门狗随 agent 退出；它与 `desk-rtc` 的端口、token、生命周期状态互不复用。
- CU 的 observe/act 不经过 viewer、relay 或本桥的 WebRTC 解码回路；远程 viewer 行为不变。
- 两者都由登录用户会话内的 agent 拉起并守护；都不安装 session 0 Windows 服务。
  agent 在 engine 之前**并行**启动 `desk-cu serve`，CU 不等待 engine 就绪；engine 或本桥
  启动失败只影响各自能力，不会阻止 CU 启动，也不会让 agent 退出。engine 启动失败时 agent
  常驻并按退避重试；运行中 engine 丢失时后台恢复，本桥退出时按有界退避重建并更新隧道的
  `/__rtc/*` 端口，失败期间 viewer 回退 WebSocket。`desk-cu` 非预期退出按退避重启，重启前
  先探测既有健康服务，避免重复拉起；只有 agent 自身 `SIGINT`/`SIGTERM`（含 `desk down`）
  会关闭 stdin 并等待服务删除发现文件，超时再升级到 `SIGTERM`/`SIGKILL`。子进程日志在
  `<stateDir>/cu/desk-cu.log`（脱敏）。
- 状态描述以 `docs/architecture-v2.md` 的「CU 服务（desk-cu）宿主与生命周期」为准。

## 桥的 HTTP 契约

| 方法与路径 | 作用 |
| --- | --- |
| GET /__rtc/viewer | 内置 viewer 页面（video + 输入映射） |
| GET /__rtc/ice | {"iceServers":[...]}，与桥的 --ice-server 一致 |
| POST /__rtc/offer | body 为包含完整 ICE candidates 的 SDP offer，返回 201 + 完整 SDP answer |
| POST /__rtc/sessions/{id}/claim | viewer 申请输入所有权（先写 CU 私有声明，再切引擎输入） |
| POST /__rtc/sessions/{id}/release | 释放输入所有权（先切回只读引擎连接，再删声明） |
| DELETE /__rtc/sessions/{id} | 关闭会话并释放该会话持有的输入声明 |
| GET /__rtc/healthz | {"ok":true}，供 agent 判定就绪 |

页面里的相对路径（offer、ice）在 /__rtc/ 前缀下自然解析；桥内部统一剥离前缀，
所以直接访问回环地址也走同一张路由表。

信令使用完整 SDP（非 trickle ICE）：viewer 必须等 `iceGatheringState=complete` 后才提交
offer，桥也在 gathering 完成后才返回 answer。提前提交会漏掉之后异步收集到的候选，导致
NAT 打洞结果依赖浏览器当时已收集到的候选，表现为连接时好时坏。

## 远程输入所有权（与 desk-cu 的机器级互斥）

CU 契约规定输入所有权是机器级互斥量。远程 viewer 与本地 AI 通过一个私有文件协调，
不新增任何公网/HTTP 控制面：

- viewer 申请控制时，桥先原子写入 `<stateDir>/cu/remote-viewer.json`（`secure` 跨进程锁
  + 临时文件 rename），再让引擎连接切到输入模式。写失败返回 `503`，他人持有返回 `409`，
  绝不会在未记录所有权的情况下注入输入。
- `desk-cu` 在启动、`act` 前以及 100ms 轮询中读取该声明（无 HTTP 面）。发现有效的
  `remote_viewer` 后立即取消当前 AI 动作、释放按住的键鼠、发布一次
  `user_takeover{reason:"remote_viewer",scope:"machine"}`，后续 `act` 返回
  `409 input_denied`（`details.ownership:"remote"`）。
- 声明是 3 秒租约，桥持有期间每 750ms 续租；桥崩溃或被强杀后租约过期，AI 自动恢复，
  不会被永久锁死。同一 session 的 claim 幂等；不同 session 并发 claim 返回 409，不会出现
  两个远程 owner。续租按 session 并行执行，单轮总等待上限 2 秒（小于租约），一个慢
  store/lock 不会拖住其它 session；首 claim 前即启动续租循环，claim 成功后立即唤醒一轮。
  超过单轮上限仍未完成的 session 会立刻关闭输入转发（不需要等卡住的 store 返回）；该续租
  返回后会重新检查 gate。这个重新检查与 fail-closed 关 gate 竞争 `s.mu`：若关 gate 先赢，
  续租看到 `wantInput` 已为否并立即清理声明；只有重新检查在关 gate 之前读到 `wantInput`
  仍为真时，刷新后的租约才会存活到下一轮（≤750ms+），下一轮发现 gate 已关后再清理，
  期间输入已关，无安全影响。只有 store 调用永不返回时才由 3 秒租约过期兜底，
  避免“租约已过期但 viewer 仍可注入”的窗口。每个 session 同时最多一个
  续租 goroutine：store 永久挂起时后续轮次跳过该 session，不会每个 tick 累积一个协程。
  注意 2 秒是「本轮开始」到上限，而非距上次成功续租：正常单 owner 从最后一次成功续租到
  关闭转发最多约 2.75 秒；极端多 target/慢盘下理论可能略超 3 秒租约（desk-cu 会先按租约
  过期释放所有权，桥随后 fail closed），属已知残余。
- 释放顺序固定为「先关闭引擎输入转发，再删除声明」：释放先把 `wantInput` 置否并摘除
  输入连接，数据通道从这一刻起不再转发记录（即使旧回调仍在），随即用 `CloseNow` 中止
  引擎流以打断卡住的在途写（teardown 路径使用受跟踪的异步关闭，`Server.Close` 会等待），
  再最多等 1 秒确认转发协程离开；最后删除声明。引擎客户端的
  写锁获取可被 context 取消，pump ACK 写另有 2 秒上限，所以释放不会被 10 秒的 WebSocket
  写超时拖住，也避开了关闭握手最坏 5 秒写 + 5 秒读、超过 3 秒租约的问题。声明删除失败时
  保留内部 ownership 标记：会话仍在时心跳会重试清理，会话关闭时则由租约过期兜底
  （fail closed）。关闭类路径（DELETE/reap/peer 断开/进程退出）先关 gate/连接再做有界
  drain；若 `remoteMu` 被卡住的续租持有，teardown 最多等 1 秒后放弃清理声明，交给租约。
  显式 claim/release 等待 `remoteMu` 各有 5 秒上限：同一临界区可能执行两次 store 操作
  （claim 失败路径 `Claim` 后 `Release`，续租晚到清理 `Heartbeat` 后 `Release`），每次
  本地锁与文件锁各最多等 1 秒（合计约 2 秒），两次约 4 秒再加 `icacls`/fsync 余量。
  超时后不再无限挂起 viewer 请求，而是返回 `503`（`remote_state_busy`）。release 在等待前
  就已关闭输入，超时后还会再关一次 gate；这只能保证在返回 `503` 的时刻输入是关的，
  之后晚到的 claim 仍可重新开启输入，最终归属以 claim 文件为准。claim 超时则不改动现有
  状态，由仍持锁的操作（续租/并发 claim）决定最终归属。session 被
  删除、reap、peer 断开或桥正常退出时只释放自己持有的声明；
  释放他人的声明是 no-op。没有声明（只读 viewer）的 release/close 不读写 store，store
  不可用时也不会返回 503。
- 只有 `wantInput` 为真且当前引擎连接确实是输入模式时，桥才转发 16 字节输入记录；
  只读/旧连接不会吸收记录。claim 的 store 锁在本机锁与文件锁上各自默认最多等 1 秒
  （极端合计约 2 秒）；claim 写失败立即关闭输入转发，输入 gate/连接在清理声明前就已关闭。
- 本地用户物理输入与 `desk-cu stop` 始终优先：本地接管后 `act` 返回 `user_takeover`，
  stop 闸门返回 `stopped`。`desk-cu resume` 只清本地接管/停止闸门；若远程声明仍有效，
  后续 `act` 继续 `input_denied ownership:"remote"`，若已释放则恢复为 `none`。
- viewer 的 offer/ICE/媒体/数据通道行为不变；AI 始终直连 `desk-cu` 回环 API，不经过本桥
  或 WebRTC 解码回路。

已知边界（不改变上面的协议，但需要在客户端/运维侧知晓）：

- 内置 viewer 在 claim 返回 `409`/`503` 时不会自动回滚页面上的“控制中”状态，也还没有显式
  “释放控制”按钮；失败时输入不会开启，但 UI 需要后续补齐。
- 标准 WebSocket viewer（引擎自带 `/`）不经过 `desk-rtc`，因此不写 `remote-viewer.json`；
  机器级远程所有权目前只覆盖 WebRTC viewer 路径。WebSocket 回退时仍以本地用户输入与
  `desk-cu stop` 为准。
- agent 会显式传 `--state-dir`；若旧版 `desk-rtc` 不认识该参数，桥会启动失败并回退
  WebSocket，而不是隔裂地写错目录。
- 心跳/claim 的写入在 Windows 上会经过 `icacls` 目录保护；失败时桥立即关闭输入（fail closed），
  不会保持“有输入、无 claim”的状态。单条输入记录写入（含等待引擎客户端写锁）最多等 1 秒，
  帧 pump 的 ACK 写最多等 2 秒；释放会先关闭转发闸门并 `CloseNow`，因此即使引擎连接回收在
  极端情况下滞后，也不再接受新记录。残余：若 store 调用本身永久挂起（非正常 I/O；正常实现
  的本地锁与文件锁各最多等 1 秒，极端合计约 2 秒），每个 session 最多留下一个等待中的续租
  goroutine；teardown 会在 1 秒后放弃等待 `remoteMu`，但若挂起发生在 teardown 自己的
  `Release` 调用上，Close 仍会等待它。租约过期仍会让 `desk-cu` 恢复，不会永久锁死输入。
- 释放路径刻意先 `CloseNow` 再等待在途记录：这样不会继承卡死的 socket 写，但引擎客户端
  内部已排队的一条 16 字节记录（例如 blur 触发的 release-all）可能被丢弃；回环连接下罕见，
  且输入本就正在关闭。
- claim/release/wait 中持 `remoteMu` 的同步 `CloseNow` 不在 `Server.Close` 的受跟踪异步
  关闭等待范围内；`coder/websocket` 的 `CloseNow` 很快，且 terminal teardown 已对
  `remoteMu` 有界等待，当前可接受。
- 超时 release 与并发 claim 的窄窗口：若同一 session 的 claim 已持有 `remoteMu`、在
  release 的 5 秒预算之后才完成，claim 仍是权威结果并会重新开启输入，而 release 已返回
  `503`；第二次关 gate 只保证 `503` 时刻输入关闭，晚到的 claim 之后仍可重新启用。
  反向的窄窗口也存在：claim 恰在第二次 stop 之前返回 `204`，随后 release 的第二次 stop
  关掉输入，claim 文件留待下一次心跳在发现 gate 已关后清理。因此 viewer 必须把超时
  `503` 视为“重试前状态不确定”（输入可能开也可能关；重试 release 或保留控制态），且
  不能仅凭 claim `204` 断言转发一定在开启，租约本身没有被绕过。

## 媒体

- 单路 H.264，方向 sendonly（浏览器 recvonly）。
- **RTP payload type 必须从协商后的 answer SDP 解析**，不能硬编码：
  Chrome 常把注册的 PT 换成别的动态值（实测注册 102、协商为 108）。
- 单个 RTP 包负载预算 1200 字节；一帧 = 一个完整 access unit。
- RTP 时间戳取 NSL1 的采集时间（µs → 90 kHz）：ts = captureUs * 9 / 100，保证重连后仍单调。
- 浏览器发 PLI 时，桥重开引擎 /stream 来取关键帧（引擎每连接首帧必为关键帧），
  并按 ≥500 ms 限流；RTP 序列号不重置，接收端靠 IDR 自愈。
- 每帧写完 RTP 后回 ACK（type 2，等待 0），否则引擎 3 秒判定卡死并断流。

## 数据通道

浏览器在 offer 里创建三个通道，桥按 label 接管：

| label | 方向 | 内容 |
| --- | --- | --- |
| input | 浏览器 → 桥 | 16 字节输入记录，原样转成 NSL1 type 3 |
| events | 桥 → 浏览器 | NSL1 原始消息（type 6 光标图、type 7 剪贴板变化通知） |
| clipboard | 双向 | JSON 请求/响应；文本通过 engine 的 `GET/POST /clipboard` 读取或写入 |

输入记录格式沿用引擎协议（大端）：

```
0 type(1) 1 reserved(1) 2 code(2) 4 value(int32) 8 x(2) 10 y(2) 12 buttons(2) 14 mods(2)
```

坐标 0..65535 按「可见画面」归一化（viewer 会扣掉 letterbox 区域）；
具体事件语义见 screen-relay 的 PROTOCOL.md。

剪贴板文本不放进 NSL1 type 7：type 7 只有空 payload 的“发生变化”通知。桥收到通知后读取
engine 的 `/clipboard`，去重后通过 `clipboard` DataChannel 发送给 viewer；viewer 也通过该通道
把本机文本写入远端，再发送一次远端平台对应的 `Ctrl/Cmd+V`。粘贴事件会阻止浏览器默认行为，
避免浏览器本地粘贴、远端按键和额外的 `v` 同时发生。

viewer 从 `/version` 读取被控端平台，用于跨平台主修饰键转换：macOS 的 `Cmd` 到 Windows/Linux
变成 `Ctrl`，Windows/Linux 的 `Ctrl` 到 macOS 变成 `Cmd`；显式按下另一种修饰键时保持其语义。

键盘按 `KeyboardEvent.code` 映射到 USB HID usage，覆盖字母、数字、主键盘符号、F1-F24、
方向/编辑键、数字小键盘、锁定键、音量键、菜单键以及常见国际/中日韩输入法键。浏览器和操作系统
保留的快捷键（例如 `Cmd/Ctrl+L`、`Cmd/Ctrl+Tab`、`Cmd/Ctrl+W`）可能在页面收到事件前被拦截，
这属于浏览器安全边界；要做到无条件捕获这些键，需要原生 viewer，而不是网页 viewer。

## 回退

桥未启动、协商失败或 8 秒内没有解出首帧时，viewer 提供重试与「改用标准串流画面」，
链接到 /（引擎自带 viewer）。

## 只读模式边界

viewer URL 的 `view=watch`/`readonly=1`/`#scope=watch` 会让该 PeerConnection 以只读模式建立，
bridge 对它的 claim 返回 403，viewer 也会禁用快捷键与剪贴板。但这个参数由 viewer 页面自行携带，
relay 签发的 ticket/cookie 只绑定设备、不绑定 scope；因此它是页面的会话模式，不是权限边界，
持有 device cookie 的浏览器仍可去掉参数获取控制。需要强制只读链接时应在 relay ticket/cookie
中绑定 scope（当前未实现）。

## 桌面音频

- 桥向 engine 拨号时在 `clipboard=1` 之后、`codec=` 之前追加 `audio=1`；旧 engine 不支持该
  参数（HTTP 400）时自动去掉 `audio=1` 重试（随后可再去掉默认的 `codec=h264`），视频与控制
  不受影响。
- viewer 在 offer 里增加一个 recvonly 的 audio m-section，Chrome 会提供 Opus/48000；桥只在
  offer 含 Opus 且 engine 能力报告 `audio`/`audio_info.output` 时加 sendonly 音频轨，
  不从 PCM 转码。
- 引擎 NSL1 type 8 的 payload = 8 字节 steady-clock µs + 一个 20 ms Opus 包；桥按 48 kHz
  RTP 时钟直接转发，时间戳用会话内非线性 timeline，stream 重连后不会回跳；PCM（flags bit 0）
  在桥端跳过。
- type 10（audio state）通过 events DataChannel 原样转发，viewer 用它判断远端是否提供音频输出。
- viewer 的 `<audio>` 默认静音（自动播放策略），工具栏「声音」按钮显式取消静音；连接面板显示
  音频接收包数与码率。`window.__desk.audio` 暴露 track/state/stats/muted 供验收脚本读取。

## 现状与下一步

- 已实现：媒体、PLI 关键帧、输入、光标/剪贴板转发、跨平台 Cmd/Ctrl、ICE 配置透传、回退、
  Opus 桌面音频（仅浏览器侧；麦克风回传 NSL1 type 9 尚未接）。
- 已知待补：麦克风回传（type 9 / track mask 11）、多显示器切换、fps 统计
  （当前读 inbound-rtp.framePerSecond，空闲时会显示 0）。
- 桌面音频验收证据：`docs/verification/desk-rtc-audio-2026-12-31/`（fake engine + 真实
  desk-rtc + Chrome 解码 Opus；含断开重连后音频轨仍恢复）。
- 测试夹具：go run ./cmd/fake-engine --file sample.h264 回放 NSL1，无需屏幕录制权限。
- 严格验收脚本：`.agents/e2e/start-runtime-soak.mjs <输出目录> <发布 tarball>` 启动冻结长测；
  浏览器证据脚本 `desk-public-rtc.mjs` / `desk-webdriver-rtc.mjs` 通过环境变量
  `DESK_PACKAGE_TARBALL=<发布 tarball>` 产出 `packageSha256`，供 `audit-acceptance-criteria.mjs`
  与基线包哈希对表（未设置时 `packageSha256` 为 null，审计会失败）。
