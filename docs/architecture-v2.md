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

回退顺序：`P2P` → `WS 中继`（现有隧道）。没有 TURN，也不需要有：WS 中继本身就是中继。
信令走已有隧道，不新增端口与域名；媒体走 UDP 直连。

## 2. 关键决策（ADR）

### ADR-1 传输：pion/webrtc H.264 媒体轨为主，WS 隧道回落
- **选择**：agent 内嵌 `pion/webrtc/v4`，发送真实 H.264 媒体轨；浏览器 `<video>` 原生解码。
- **放弃 libdatachannel**：Homebrew 无包（已实证），需主仓 + 4 子模块 + CMake，Windows 还要 MSYS2；与「单二进制、交叉编译」直接冲突。
- **放弃 pion/datachannel**：它没有媒体轨，只能把 NSL1 字节流塞进 DataChannel，浏览器仍走 WebCodecs，还要 shim 上游 viewer，两头的好处都拿不到。

### ADR-2 信令：同源 HTTP，经现有隧道到 agent
- viewer 页面与信令同源（`https://<slug>.desk.fde2e.com`），复用现有 cookie 鉴权，无 CORS。
- `POST /__rtc/offer`（同源、经隧道）→ agent 建 PeerConnection → 返回 answer SDP。
- ICE 仅配置 STUN；打不通即回落。**不部署 TURN。**
- 会话与 relay 票据绑定：一个 viewer 页面一个 PeerConnection，页面关闭即回收。

### ADR-3 引擎：pin 版本 + CI 预编译，agent 直接 spawn
- 不再依赖 `screen-relay` npm CLI 与它的 supervisor/session.json。
- agent 直接以子进程拉起 `relay-engine`，自己传 `--port`、`--token-file`、后端、fps、码率等参数。
- 引擎保持上游原样（WS-only），无 fork 行为改动；上游升级＝换二进制 + 跑一遍回归。

### ADR-4 macOS 权限：CLI 现场生成 app，一次性授权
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

### ADR-7 编解码：全链路只有 H.264，没有可切换的默认

- **引擎侧**（核对 0.1.2 产物与 0.2.0 源码）：编码器候选表只有
  `h264_videotoolbox` / `h264_nvenc` / `h264_qsv` / `h264_amf` / `h264_vaapi` 与软编 `x264`；
  `relay-engine --encoder auto|x264|NAME` 是内部偏好，`auto` 先试硬件、失败才回落 x264。
  上游 CLI（`screen-relay up`）不透传该参数，也不存在 codec 选项。
- **版本决定有没有硬件路径（已踩过）**：0.1.2 的 Makefile 压根没有 `vt_encoder.mm`，
  装出来的引擎只有 x264——`engine.log` 里是 `x264 [info]: profile Constrained Baseline`，
  4K60 全靠 CPU 软编（用户直接感到风扇/掉帧）。0.2.0 起 `ENCODER_PLATFORM_SRCS` 才把
  macOS 原生 VideoToolbox 编进去（零拷贝 CVPixelBuffer）。升级并重启后实测日志：
  `encoder: videotoolbox (native input, inflight=3)`，viewer 仍正常出画面。
  **所以「编解码默认」这条线上唯一有意义的修正是版本下限，不是换 codec。**
- **但 4K60 硬编撑不住（实测）**：0.2.0 先选 VideoToolbox，随后 watchdog 报
  `encode time exceeded the frame budget on 30 of the last 30 frames; switching to x264`，
  永久回落软编——本机 3840×2160 下 VT 单帧超过 16.6ms 预算。把帧率降到 **30fps**
  （`SCREEN_RELAY_FPS=30`）后同一条路径稳定：不回落、`encoder: videotoolbox`、
  引擎 CPU 约 7%（软编 60fps 时约 30~40%）。**45fps 仍超预算（26/30 帧）**。
  取舍点就在这里：要硬编就必须 ≤30fps，60fps 只能软编；换 codec 名解决不了。
- **协议与 viewer 同样锁死 H.264**：NSL1 type 1 的语义就是 H.264 Annex-B access unit，
  viewer 用 `h264Codec()` 解 SPS 拼出 `avc1.PPCCLL` 再交给 `VideoDecoder`。
- **我们的 RTC 桥只重打包**：`RegisterCodec(MimeTypeH264)` + `codecs.H264Payloader`，不转码。
- **因此「把默认编解码改成 H.256」不成立**：标准里只有 H.264 / H.265(HEVC) / H.266(VVC) / AV1，
  没有 H.256；当前也没有任何一处可以「只是改默认值」。
- **真要更省带宽**，两条路各有代价：
  1. 透传编码器偏好（工作量小）：给 `desk up` 加 `--encoder`，绕过 screen-relay 直接拉引擎；
     只影响软/硬编选择与码率策略，仍是 H.264，viewer 无需改。
  2. 换 HEVC（工作量大）：需 fork 引擎补 `hevc_videotoolbox` 候选、给 NSL1 增加 codec 标识、
     viewer 按 codec 分支生成 `hvc1.*` 配置，并保留 H.264 回落——macOS 上 Safari/Chrome 可硬解 HEVC，
     Linux/Windows 浏览器支持参差，跨平台不能一刀切。

## 3. RTC 桥（核心组件）

**数据面**：engine `/stream` WS → 解析 NSL1 type 1（H.264 Annex-B access unit）→ 手动 RTP 打包
（`pion/rtp` `H264Payloader` + `TrackLocalStaticRTP`）→ viewer。**不转码**，只重打包。

**控制面**（DataChannel）：
- `input`：16 字节输入记录 → NSL1 type 3 → engine
- `events`：光标图（type 6）、剪贴板通知（type 7）、ACK（type 2）回传、统计
- 浏览器 PLI → **重开 `/stream` 连接**（协议保证首帧即关键帧）拿 IDR；限频 ≥500ms
- ACK 映射：RTP 成功写出后回 engine ACK，维持引擎自有码率控制器；检测到拥塞/丢包时抑制 ACK 促其降码率

**可靠性**：pion 默认拦截器启用 NACK，轻丢包不花屏；严重丢包才触发 PLI 重建关键帧。

## 4. 仓库结构（Go 重写）

```
cmd/desk/            agent CLI：up / down / status / doctor / enroll / app / lan / upgrade
cmd/desk-relay/      relay 服务端
internal/tunnel/     隧道协议编解码、流复用、背压
internal/nsli/       NSL1 报文解析与构造（20 字节头 + 各类型）
internal/rtc/        pion 桥、信令、PLI/ACK 映射
internal/engine/     引擎定位/下载/校验/守护/参数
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
