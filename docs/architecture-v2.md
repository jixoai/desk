# fde2e desk 架构 v2（Go 单二进制 + WebRTC P2P）

> 状态：已定稿，进入实施。命名：显示名 `fde2e desk`，应用文件 `fde2e desk.app`，
> bundle id `dev.fde2e.desk`，命令行 `desk` / `desk-relay`，npm `@fde2e/desk`。

## 0. 目标与不变量

1. **安装即完成**：`npm i -g @fde2e/desk` 秒级；首次 `desk up` 下载预编译引擎，不在用户机器上编译任何东西。
2. **P2P 优先**：同一局域网或可打洞的 NAT 下，视频/输入直连，不经过我们的服务器。
3. **失败只降级不失败**：打洞不成功自动回落到现有 WS 中继（同一套隧道），用户无感。
4. **单文件交付**：每个平台一个自带运行时的可执行文件；引擎作为独立文件随行（GPL 边界）。
5. **我们掌控全部代码**：不再追求向上游贡献；引擎只作为「采集 + 编码黑盒」被 pin 版本使用。

## 1. 组件与数据流

```
              ┌──────────────────────────────────────────┐
   浏览器 viewer ──(1) 同源 HTTP 信令──►│ relay (Go)  desk.fde2e.com │
        │      └──────────────────────────────────────────┘
        │                                        ▲
        │                                        │ (2) WSS 隧道
        │ (3) ICE/UDP P2P（仅 STUN）              │
        ▼                                        ▼
   ┌────────────────────────────────────────────────────────────┐
   │ desk agent（Go 单二进制）                                   │
   │   隧道客户端 · 引擎守护 · pion RTC 桥 · 内嵌 viewer 资源     │
   └────────────────────────────────────────────────────────────┘
        │ (4) NSL1 over 127.0.0.1 WS
        ▼
   relay-engine（C++，上游原版，WS-only，预编译）
```

回退顺序：`P2P` → `TURN 中继` → `WS 中继`（现有隧道）。信令走已有隧道，不新增设备端口；媒体优先走 UDP 直连，受限网络使用 TURN。

## 2. 关键决策（ADR）

### ADR-1 传输：pion/webrtc H.264 媒体轨为主，WS 隧道回落

> 2026-12-08 修订：传输改由上游引擎内置 WebRTC（STUN/TURN）承担，自研桥退役，见 ADR-8。
> 本节以下内容保留为历史记录。
- **选择**：agent 内嵌 `pion/webrtc/v4`，发送真实 H.264 媒体轨；浏览器 `<video>` 原生解码。
- **放弃 libdatachannel**：Homebrew 无包（已实证），需主仓 + 4 子模块 + CMake，Windows 还要 MSYS2；与「单二进制、交叉编译」直接冲突。
- **放弃 pion/datachannel**：它没有媒体轨，只能把 NSL1 字节流塞进 DataChannel，浏览器仍走 WebCodecs，还要 shim 上游 viewer，两头的好处都拿不到。

### ADR-2 信令：同源 HTTP，经现有隧道到 agent
- viewer 页面与信令同源（`https://<slug>.desk.fde2e.com`），复用现有 cookie 鉴权，无 CORS。
- `POST /__rtc/offer`（同源、经隧道）→ agent 建 PeerConnection → 返回 answer SDP。
- ICE 默认配置 STUN；对称 NAT 或 UDP 受限网络可配置 TURN，coturn shared secret 由 desk-rtc 按小时生成临时凭据。
- 会话与 relay 票据绑定：一个 viewer 页面一个 PeerConnection，页面关闭即回收。

### ADR-3 引擎：pin 版本 + CI 预编译，agent 直接 spawn
- 不再依赖 `screen-relay` npm CLI 与它的 supervisor/session.json（已落地：`screen-relay.ts` 删除）。
- macOS 由 `desk-engine.app` 拉起内置内核；其它平台 agent 直接 spawn 发布包内置的 `relay-engine`，
  自己传 `--port`、`--token-file`、后端、fps、码率等参数。
- 内核源码 vendor 在 `engine/`（screen-relay fork `hevc-lanes`，含 HEVC/AV1 多 lane），随仓库维护与 CI 预编译。

### ADR-4 macOS 权限：CLI 现场生成 app，一次性授权

> 2026-12-31 实施更新：权限责任进程落地为独立的 **`desk-engine.app`**（bundle id `dev.fde2e.engine`，`LSUIElement`），
> 应用层 `fde2e desk.app` 只负责引导/服务托管并读取引擎壳上报的权限快照。引擎壳是稳定 launcher，
> spawn `Contents/MacOS/relay-engine-<ver>`，通过 0600 Unix socket 的 `status/permissions/request/ensure/stop`
> 控制口与 agent/应用对话。授权后重启引擎壳即可，不需要重启 `fde2e desk.app`。
- `desk app install` 在本地生成 `/Applications/fde2e desk.app`，ad-hoc 签名 `codesign -s -`。
- **不公证**：本地生成的文件没有 `com.apple.quarantine`，Gatekeeper 不拦（已验证）。
- **TCC 归因已实测**：通过 LaunchServices 启动后，屏幕录制权限归因到 `dev.fde2e.desk`，不是 Terminal。
- 结构上固定为「稳定 launcher + 版本化 engine」：
  ```
  fde2e desk.app/Contents/
    MacOS/fde2e-desk        ← 稳定主可执行文件（尽量不变，TCC 绑定它）
    MacOS/engine/<ver>/relay-engine   ← 可随版本替换
    Info.plist              ← CFBundleIdentifier=dev.fde2e.desk
  ```
- 授权是**一次性的人工开关**：TCC.db 受 SIP 保护，无法程序化写入。能做的是「一键跳到对应面板 + 检测到已授权后自动继续」。

### ADR-5 分发：GitHub Releases + fde2e.com 镜像，npm 只留壳
- 产物：`desk-<os>-<arch>.tar.zst`（含 agent）与 `engine-<os>-<arch>.tar.zst`（含引擎）。
- npm 包仅含下载器：懒下载（不放 postinstall）、sha256 校验、多源回退（GitHub → fde2e.com 镜像）、缓存到 `~/.cache/fde2e-desk/`。
- 国内必须走镜像：GitHub Releases 在国内容易不可用。

### ADR-6 协议划分
| 段 | 协议 | 归属 |
| --- | --- | --- |
| viewer ↔ agent | 自定义轻协议（信令 HTTP + DataChannel 消息，复用 20 字节 NSL1 头） | 我们 |
| agent ↔ engine | 上游 NSL1（WS） | 上游文档化，pin 版本 |
| agent ↔ relay | 现有隧道二进制帧（`[1B type][4B streamId][4B len]`） | 我们，两端同时升级 |

### ADR-7 编解码：能力协商的 codec 维度（HEVC 首选，AV1 有条件，H.264 兜底）

> 2026-12-08 修订：原 ADR-7 的结论是「全链路只有 H.264，没有可切换的默认」。该判断对当时的
> 上游产物（0.1.2 / 0.2.0）是准确的，但把「现状」误当成了「终局」。本节保留事实，推翻结论。

- **仍然成立的事实**：上游 0.2.0 的编码器候选只有 H.264 家族与 x264；
  VideoEncoder 接口与 EncoderConfig 的注释都写明「H.264 encoder backends」；
  NSL1 type 1 的载荷语义是 H.264 Annex B access unit，头部没有 codec 字段；
  rtc.cpp 只协商 H.264。**所以「只改一个默认值」确实不成立。**
- **被推翻的前提**：原结论隐含「换 codec 解决不了 4K60 硬编超预算」。
  本机 VideoToolbox 实测（4K、realtime、无 B 帧、4 帧流水）：

  | 内容 | 编码器 | 吞吐 | 单帧折算 |
  | --- | --- | --- | --- |
  | 高熵最坏情况 | HEVC HW | **77.5 fps** | ≈ 11.6 ms |
  | 高熵最坏情况 | H.264 HW | 29.1 fps | ≈ 43 ms |
  | 渐变轻负载 | H.264 HW | 55.6 fps | ≈ 16 ms |

  H.264 硬编在 4K 上任何内容都到不了 60 fps，watchdog 必然回落 x264；
  **HEVC 硬编达到 77.5 fps，是 M1 上唯一能守住 4K60 的硬件路径**。
  换 codec 恰恰是解决「4K60 硬编超预算」的手段，而不是无关项。

- **决定**：把 codec 提升为协议中显式协商的维度，默认按「宿主编码能力 ∩ 客户端解码能力」求交：
  1. **HEVC 优先**：Apple 宿主（VideoToolbox 硬编）与 Apple 客户端（Safari/iOS 原生解码）做第一梯队。
  2. **AV1 有条件**：VideoToolbox 至今没有 AV1 编码器（SDK 只有 `kCMVideoCodecType_AV1` 与解码，
     FFmpeg 也没有 `av1_videotoolbox`），所以 macOS 上 AV1 走 libav 的 `libsvtav1` 软件编码；
     Linux VAAPI 与 Windows NVENC/AMF/QSV 可走硬件路径。AV1 不作为编码默认，等硬件普及后再提优先级。
  3. **H.264 兜底**：任何一侧缺失能力时回落到 H.264，保证兼容与可恢复。
- **度量门槛（可验收）**：4K 高熵内容下，某 codec 必须同时满足
  吞吐 ≥ 60 fps 且 p95 单帧编码时间 ≤ 16.6 ms，否则该 codec 在该宿主上降级，不许强行开启。
- **落地：codec 是每路观看会话的选择，不是全局默认**。
  观看端在 `/stream?codec=hevc` 声明能力，宿主为每种被请求的 codec 起一条 **lane**
  （各自一路采集 + 编码 + generation + 流控驱动）。这样“只能解 H.264 的观察端”和
  “要 AV1 的观察端”可以同时在线，互不拖慢。
- **不新增协议字段**：NSL1 type 1 的 flags 是“关键帧 = 1”的精确值而非位掩码，加 codec 位会破坏老 viewer。
  改为 viewer 从码流参数集反推（H.264 找 SPS=7；HEVC 找 VPS=32 / SPS=33），本地生成 `avc1.*` / `hvc1.*`。
  协议因此零变更。
- **实测（M1，4K）**：`--codec h264 --codec hevc` 双 lane 并发出帧，6 秒内各 33 帧，两路各自独立编码；
  同内容 HEVC 关键帧 135 KB、30 帧均值 21.5 KB，H.264 为 231 KB、20.3 KB。AV1 lane 可启动编码，
  4K 软件编码约 10 秒/帧，未做播放验证。
- **已知代价**：每条 lane 各自开一路采集，4K 双路采集开销翻倍；下一步应改为“单采集 + 多编码器”扇出。

#### 引擎接入（desk 侧）

fork 分支 `fork/hevc-lanes`（本地克隆 `default-workspace/screen-relay`）包含三件事：多 codec lane、HEVC/AV1 编码、CLI `--codec` 透传。

desk 通过两条路径拿到它：

1. **CLI 解析**：`resolveScreenRelayCli()` 依次看 `SCREEN_RELAY_BIN` → 依赖解析 → PATH。开发机把全局
   `node_modules/screen-relay` 换成指向 fork 的软链（原包备份为 `screen-relay.orig`），PATH 里的
   `screen-relay` shim 因而解析到 fork 的 `dist/cli/relay.mjs`。
2. **引擎二进制**：`engineDirectory()` = `~/.local/share/screen-relay/engine/<version>/relay-engine`，
   换成 fork 构建产物（原厂备份 `relay-engine.orig`）。

agent 启动引擎时默认请求硬件 HEVC：

- macOS → `--codec hevc`；其它平台不传，保持引擎默认的 H.264。
- `DESK_CODEC` 可覆盖（逗号分隔，如 `hevc,h264` 开双 lane）；设为空串则回到 H.264。
- 引擎不认识 `--codec`（旧版本）时自动重试不带该参数，而不是让服务起不来。

实测（M1 / 4K 屏 / desk 服务）：`lanes: [('hevc','videotoolbox',True,'hardware_active')]`，3840×2160@60。

**遗留**：发布包还没有内置 fork。正式发布前需要把 screen-relay fork 作为依赖固定进 release
（或由 CI 构建引擎并随包分发），否则用户机器上仍是上游 0.2.0，得不到 HEVC。

## ADR-8 媒体面：保留自研 pion 桥，不采用引擎内置 RTC

> 2026-12-08 修订：原结论是「删除 desk-rtc，改用上游内置 WebRTC」。经构建实测后推翻。

- **上游 RTC 在哪**：0.2.0 的 WebRTC 传输在引擎内部（src/engine/server/rtc.cpp），
  依赖 libdatachannel。官方预编译二进制确实带 RTC（`--ice-server` 参数存在，二进制内含 stun:/turn: 字符串）。
- **但有两条硬约束**：
  1. Homebrew 没有 libdatachannel（已实测），自编需源码加子模块链；
  2. 我们要给引擎加 HEVC 就必须自己重编引擎，**重编即丢官方二进制里的 RTC**。
  换句话说：越是要改引擎，越不该把 RTC 依赖塞进引擎。
- **我们的桥反而解耦**：desk-rtc（Go 加 pion v4.2.29）与引擎独立，引擎随便重编都不影响它；
  且 pion 已原生支持 H.265（MimeTypeH265、H265Payloader），切换只需改 3 处注册点
  （bridge.go 的 RegisterCodec、codec capability、payloader）。
- **决定**：保留 desk-rtc 作为媒体传输层；不引入 libdatachannel；引擎只负责采集、编码与输入。
- **代价与收益**：我们继续拥有约 890 行 Go 的维护责任，换取引擎可自由打补丁、构建依赖简单，
  以及 codec 选择权（HEVC/AV1）握在自己手里。
- **何时重议**：上游把 RTC 依赖改成可分发（brew 可用），且我们不再需要给引擎打补丁。

## 3. RTC 桥（核心组件，保留）

> 2026-12-08 修订：ADR-8 的构建实测推翻了“删除 desk-rtc、改用引擎内置 WebRTC”的原结论。
> 本节描述现行实现；本桥保留为媒体传输层，不是待删除的历史组件。

**数据面**：engine `/stream` WS → 解析 NSL1 type 1（H.264 Annex-B access unit）→ 手动 RTP 打包
（`pion/rtp` `H264Payloader` + `TrackLocalStaticRTP`）→ viewer。**不转码**，只重打包。

**控制面**（DataChannel）：
- `input`：16 字节输入记录 → NSL1 type 3 → engine
- `events`：光标图（type 6）、剪贴板通知（type 7）、ACK（type 2）回传、统计
- 浏览器 PLI → **重开 `/stream` 连接**（协议保证首帧即关键帧）拿 IDR；限频 ≥500ms
- ACK 映射：RTP 成功写出后回 engine ACK，维持引擎自有码率控制器；检测到拥塞/丢包时抑制 ACK 促其降码率

**可靠性**：pion 默认拦截器启用 NACK，轻丢包不花屏；严重丢包才触发 PLI 重建关键帧。

## 3.1 CU 服务（desk-cu）宿主与生命周期

`desk-cu` 是独立的 Go 二进制（`go/cmd/desk-cu`，实现包 `go/internal/cu/...`），
服务 Desk↔Keel CU contract v1 的本地 API；它与 RTC 桥、engine、relay 互不依赖。

- **只绑回环**：`serve` 绑定 `127.0.0.1:0`（测试/受限环境用 `DESK_CU_PORT` 固定端口），
  不绑 `0.0.0.0`、局域网或公网。Host 必须是 `127.0.0.1:<port>` / `localhost:<port>` /
  `[::1]:<port>`，否则拒绝（防 DNS rebinding）。
- **发现文件**：启动后原子写入 `<stateDir>/cu/endpoint.json`（`stateDir` 即
  `~/.local/state/fde2e-desk`，受 `XDG_STATE_HOME` 影响），内容为 contract version、
  base URL、pid、started_at；正常退出删除。目录 `0700`、文件 `0600`（Windows 用
  仅当前用户的 ACL）。
- **父进程回收**：与 `desk-rtc` 相同的 stdin 管道看门狗。agent 以管道打开 stdin 拉起
  `desk-cu serve`；agent 退出（包括被强杀）导致 EOF，服务优雅关闭并删除发现文件。
- **自启动策略**：不安装 Windows session 0 服务（session 0 无法采集桌面或注入输入）。
  v1 由登录用户的 agent 在交互式会话内拉起并守护。Windows 的用户级登录启动继续由
  agent 既有安装方式负责（用户级启动项/计划任务），CU 自身不注册任何服务。
- **agent 接线（`packages/agent/src/cu.ts`）**：`desk up`（后台模式同样走
  `up --foreground`）在 `claimAgentPid()` 之后、engine 启动之前**并行**拉起
  `desk-cu serve`；CU 不等待 engine/rtc 就绪，engine/bridge 启动失败或运行中退出只影响
  各自能力，不会阻止 CU 启动；agent 整体退出时按下文规则一并回收 CU。二进制定位顺序为 `DESK_CU_BIN` → 发布包
  `bin/<platform>-<arch>/desk-cu[.exe]` → 仓库 `go/bin/desk-cu[.exe]` → `PATH`；
  设置了 `DESK_CU_BIN` 后不再回退，路径无效即 fail-closed；找不到时只记一条可读
  warning，`desk` 其余能力照常运行。
- **崩溃恢复**：每次非预期退出只调度一次重启（从 500ms 起指数退避，上限 30s）；连续 8 次
  未恢复则置为 disabled、清掉定时器并记 error，不再刷重启。慢启动超过 readiness 超时后
  后台继续重新发现 endpoint，避免 `baseUrl` 永久为空。重启后由服务自己重写
  `endpoint.json`；启动或重启前先读取发现文件并做 `health` 探测，健康的既有服务直接接续。
  `spawn` 的 `ENOENT`/`EACCES`/`EPERM` 等不可恢复错误会停止重启，`EAGAIN` 等瞬态错误继续退避。
- **退出回收**：只有 agent 自身的 `SIGINT`/`SIGTERM`（含 `desk down`）会回收 CU；engine、
  bridge 或 relay 隧道的错误都不会触发 CU 回收。agent 先关闭子进程 stdin（服务端优雅退出
  并删除发现文件），等待宽限后依次 `SIGTERM`、`SIGKILL`，不留下孤儿；agent 被强杀时由 OS
  关闭 stdin 管道触发同一看门狗。
- **外部服务所有权**：启动时（或重启前）发现健康 CU 时直接接续，且不把它当作本次运行的
  子进程：`desk down`/agent 退出不会杀掉它。若接续期间发现另一个 CU 已占用发现文件，本次
  已拉起的重复子进程会被关闭，避免两边互相覆盖 `endpoint.json`。
- **日志与凭据**：`desk-cu` 的 stdout/stderr 写入 `<stateDir>/cu/desk-cu.log`，写入前
  对 Bearer/Basic token、`dcu1_` 密钥、`token=`/`secret=`、`pairing_code=`/`pairing code:`/
  `配对码：` 以及 Crockford 一次性码做脱敏。子进程环境走白名单，只传路径/临时目录/
  `DESK_CU_*` 等必要变量，不传 relay/engine token、`lan.key` 或任何 provider key。
- **状态位置**：CU 可变状态在 `<stateDir>/cu/`（profiles、idempotency、frames、control、
  remote-viewer），鉴权摘要在 `<configDir>/cu/auth.json`（`configDir` 即
  `~/.config/fde2e-desk`）。`control.json` 是本机停止/恢复闸门，没有 HTTP 面，只有本机
  用户可写。`remote-viewer.json` 是 `desk-rtc` 写入、`desk-cu` 读取的远程输入所有权租约
  （3s lease，750ms 心跳；桥崩溃后自动过期）；本地用户输入与 `desk-cu stop` 优先级更高。
  桥在 claim/heartbeat 写入失败或丢失时立即关闭输入（fail closed）；续租按 session 并行，
  单轮 2s 上限，超时 session 先关闭转发、下一轮清声明；所有权切换用 `CloseNow` 直接断开
  引擎流，不再使用最坏 5s+5s 的关闭握手。没有声明的只读 viewer 关闭时不读写 store。标准
  WebSocket viewer 不经过桥，因此不写该租约，远程所有权只覆盖 WebRTC viewer 路径。
- **物理像素**：`desk-cu serve` 在启动最前启用 PerMonitorV2 DPI awareness
  （`SetProcessDpiAwarenessContext(-4)`，必要时回退 `SetProcessDpiAwareness(2)`）；
  失败则拒绝启动，避免把虚拟化坐标写进 `capture_bounds`/`monitors` 或用于输入换算。
- **与 engine 解耦**：服务启动顺序不依赖 engine；engine/bridge 不可用时 `health` 仍然
  可用，像素 Provider 返回 `backend_unavailable`。CU 不经过 viewer/WebRTC 解码回路。
  engine 启动失败时 agent 与 CU 保持常驻并按退避重试，不会因为 engine 抛错退出；运行中
  engine 丢失时后台恢复（同端口 `recoverEngine`，失败后重新 `ensureEngine`），隧道连接
  保留。bridge 退出时以有界退避重建并更新隧道的 `/__rtc/*` 端口；重建失败期间 viewer
  回退 WebSocket，agent 与 CU 不受影响。
- **当前切片边界**：已实现 health/meta、配对与 token、Profile API/存储/热更新/审计、
  任务 pin、事件流（window/focus/user_takeover/stop/profile_changed）、本地 stop/resume、
  `observe`（Windows GDI 像素帧 + 窗口/显示器/DPI 元数据 + 快照/帧读取 + CDP 只读 DOM
  与 UIA 只读语义快照）、`act`（desk_input 键鼠/文本/快捷键/滚动/拖拽、before/after、像素/窗口验证、
  幂等与取消）以及机器级输入所有权。CDP 只在浏览器 Profile 显式 `observe:["cdp"]` 时启用，
  UIA 只在具体应用 Profile 显式 `observe:["uia"]` 时启用；default/微信/未匹配 Profile 不探测
  UIA。混合链按声明顺序组合全部启用的语义 Provider；v1 字段保持首个成功 contributor 的 payload，
  多 Provider 数据只在 additive 字段（`composed`/`provider_payloads`/`all_elements` 等，`all_complete=false`
  表达 partial），动作前复查所有贡献 Provider 的 generation 并在任一变化/不可用时 fail closed；详见
  `docs/cu-provider-composition.md`。像素仍是帧源；CDP 限制见 `docs/cu-cdp-provider.md`，UIA 的
  COM 线程模型、密码遮蔽、generation 与限制见 `docs/cu-uia-provider.md`。动作后端已支持
  `uia_pattern`（Windows UIA Pattern：invoke/click/set_value/scroll）与可选的 `cdp` DOM 子集，
  按 Profile `fallback.on` 在注入前回退；错误分类、敏感字段与未支持动作见
  `docs/cu-action-backends.md`。仍未实现：动作后语义 `element_state` 验证、真实
  记事本/Office/Chrome/Edge 实机验收（任务 5.1/5.3）；不伪造能力。

## 4. 仓库结构（Go 重写）

```
cmd/desk/            agent CLI：up / down / status / doctor / enroll / app / lan / upgrade
cmd/desk-relay/      relay 服务端
cmd/desk-rtc/        WebRTC 桥二进制（当前实现）
cmd/desk-cu/         CU 本地 API 宿主与 CLI（serve/status/stop/resume/pair/token/profile）
internal/tunnel/     隧道协议编解码、流复用、背压
internal/nsli/       NSL1 报文解析与构造（20 字节头 + 各类型）
internal/rtc/        pion 桥、信令、PLI/ACK 映射
internal/engine/     引擎定位/下载/校验/守护/参数
internal/cu/         CU 宿主、配对鉴权、Profile、幂等、observe/act 与输入所有权（contract v1）
internal/app/        macOS .app 生成与签名；launchd；systemd；Windows 服务
internal/viewer/     go:embed 的前端产物
web/                 viewer 源码（无框架、原生 JS）
scripts/build-engine.sh   CI 预编译引擎
packages/npm/        薄壳（node 下载器）
```

## 5. 迁移与兼容

- 现有 relay HTTP API（登录 / 设备 / 票据 / viewer 路由）在 Go 版中保持同形，便于平滑替换。
- 配置继续读 `~/.config/fde2e-desk/config.json`，字段向后兼容。
- 旧 Node 版保留一个 release 作为回滚点；隧道协议升版本时两端同发。

## 6. 阶段

| 阶段 | 内容 | 验收 |
| --- | --- | --- |
| P0 | 引擎预编译（macOS 先行）+ app 生成 + 权限链路 | 装好的 app 一次授权后引擎常驻；`curl /capabilities` 通过 |
| P1 | Go agent：隧道 + 引擎守护 + app 安装 | 复用现有 relay，浏览器可看画面（WS 路径） |
| P2 | pion 桥 + 内嵌 viewer + 自动回落 | 同局域网 P2P 直连，RTT 与流量符合预期；断网回落正常 |
| P3 | Go relay + npm 壳 + 镜像 | 公网一键安装到可用画面 |

## 7. 风险与对策

| 风险 | 对策 |
| --- | --- |
| ~~pion H.264 与浏览器互通细节~~ | **已验证通过**，见第 8 节 |
| 引擎作为子进程时的 TCC 归因 | P1 用真实 app 实测；不行则让 engine 直接作主可执行文件 |
| x264 GPL（x264 是 GPL-2.0） | 引擎独立文件分发、随附源码链接；Go 二进制不 embed 引擎 |
| macOS 升级后 TCC 重新授权 | 稳定 launcher 设计；P1 实测升级路径 |
| 国内下载 GitHub | fde2e.com 镜像 + sha256 + 多源回退 |
| 上游 NSL1 变更 | pin 引擎版本；解析层集中在 `internal/nsli`，升级时只改一处 |

## 8. 已验证事实（2026-12-07 实测）

### 8.1 macOS app 权限链路（原型：`/Applications/fde2e desk.app`）

| 假设 | 实测结果 |
| --- | --- |
| 本地生成的 app 不需要公证 | ✅ 无 `com.apple.quarantine`，只有正常的 `com.apple.provenance` |
| CLI 能直接写入 `/Applications` | ✅ admin 用户免 sudo |
| ad-hoc 签名足以运行 | ✅ `codesign --verify --strict` 通过 |
| 权限归因到 app 而非终端 | ✅ `tccd` 日志：`AUTHREQ_SUBJECT: subject=dev.fde2e.desk`，`binary_path=/Applications/fde2e desk.app/Contents/MacOS/desk-engine` |
| 升级后授权是否保留 | ⚠️ ad-hoc 的 Designated Requirement 是 `cdhash`，**换二进制即失效**；需用「稳定 launcher + 版本化引擎」实测 |

### 8.2 pion/webrtc H.264 → 浏览器（headless Chrome，回环）

实测：`framesDecoded=260`、`framesReceived=261`、`presented≈27–29 fps`、`1280×720`、`packetsLost=0`。

四条必须遵守的实现约束（均已踩坑验证）：

1. **PT 必须取自协商结果**，不能硬编码。我们注册 PT=102，但 Chrome 的 offer/answer 落在 **108**；沿用 102 会导致 Chrome 收包但报 `No decodable frame ... requesting keyframe`。
2. **RTP 载荷预算取 1200**。用 1500 会让 pion 写路径返回 `io.ErrShortBuffer`。
3. **一个 access unit 必须等于一整帧**。x264 的 `sliced-threads` 会把一帧切成多个 slice NAL，按 NAL 切帧只会得到残帧（表现为只解关键帧、P 帧永不完整）。生产侧天然满足：**NSL1 type 1 的一条消息就是一整帧**，桥无需自行判定帧边界。
4. **PLI 必须能换到关键帧**。Chrome 收不到关键帧会持续发 PLI 并停止解码。原型验证了「回到 SPS/PPS/IDR 起点」有效；生产对应「重开 `/stream`」（协议保证首帧为关键帧），限频 ≥500ms。PLI 从发送侧 `RTPSender.ReadRTCP()` 读取。
