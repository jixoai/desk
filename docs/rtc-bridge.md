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
| GET /__rtc/healthz | {"ok":true}，供 agent 判定就绪 |

页面里的相对路径（offer、ice）在 /__rtc/ 前缀下自然解析；桥内部统一剥离前缀，
所以直接访问回环地址也走同一张路由表。

信令使用完整 SDP（非 trickle ICE）：viewer 必须等 `iceGatheringState=complete` 后才提交
offer，桥也在 gathering 完成后才返回 answer。提前提交会漏掉之后异步收集到的候选，导致
NAT 打洞结果依赖浏览器当时已收集到的候选，表现为连接时好时坏。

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

浏览器在 offer 里创建两个通道，桥按 label 接管：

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
链接到 /（引擎自带 viewer）。当前 RTC viewer 只传视频与控制数据，暂不传系统音频；需要音频时可使用该标准 viewer。

## 现状与下一步

- 已实现：媒体、PLI 关键帧、输入、光标/剪贴板转发、跨平台 Cmd/Ctrl、ICE 配置透传、回退。
- 已知待补：音频（NSL1 type 8–11）、多显示器切换、fps 统计
  （当前读 inbound-rtp.framePerSecond，空闲时会显示 0）。
- 测试夹具：go run ./cmd/fake-engine --file sample.h264 回放 NSL1，无需屏幕录制权限。
