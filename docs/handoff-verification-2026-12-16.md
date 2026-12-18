# Desk 交接后续验收报告

更新时间为 2026-12-18 20:47（Asia/Shanghai）

## 范围与结论

本报告只覆盖 desk 项目。未读取、修改或运行用户本地的 screen-relay fork。被测版本为 `/tmp` 隔离安装的 desk 发布包，engine 使用 npm 上游 screen-relay 0.2.0。

代码、候选发布包、回归脚本和本机浏览器证据已更新。最终候选来自提交 `5553d82`，tarball SHA-256 为 `dee49634359ce7a26f71ba36eab6eaee2fd85aee4d5d2a9acddbb67fc49b911e`，桥构建指纹为 `5553d82`。第一轮最终包观察有 23 小时 59 分 59.696 秒连续 topology 样本，桌面 agent/bridge/engine PID 和端口都未变化，日志目标计数为零。监控侧 agent 断开后出现约 53 分钟样本空档，用户要求不再重跑。运行证据很强，但不把空档内无样本的时段写成严格连续验收通过。公网只读健康接口返回 HTTP 200，浏览器 WebRTC 仍未验证。其他操作系统和特定硬件证据也不完整。

## 发布包与自动化测试

- Relay 域名修复后的候选包为 `/tmp/desk-relay-domain-fix/package-with-matching-bridges/fde2e-desk-0.1.1.tgz`，SHA-256 为 `9137d55494f9854d9a349ec30cba6b57f29ffb3f38b24efa72be154f24c6c071`。旧观察包为 `/tmp/desk-current-final-package.KbaYIv/fde2e-desk-0.1.1.tgz`，SHA-256 为 `8e70ddeaadefe62840816c652536289749ff2f03195c2562bc0223c06a5374c1`。
- 在 Apple M2、macOS 27.2.1、Chrome for Testing 156 上，用最终 tarball 内的 darwin-arm64 desk-rtc 完成了真实浏览器测试。最终 tarball 的 CLI、Relay、Web 资源和六个平台 bridge 与 release 目录内容一致。Relay bundle 增加 loopback viewer 域名推导修复。对新候选包做了隔离 Relay 与 Chrome 验收，APP_ORIGIN 为 loopback IPv4 且未设置 VIEWER_DOMAIN 时，自动生成 slug.localhost:port。Chrome 经 ticket 授权跳转并到达 viewer 路由。fake agent 只返回静态 marker 页面，这项验证不代表媒体流或公网链路。证据见 verification/desk-relay-package-loopback-domain.json，脚本为 .agents/e2e/desk-relay-package-loopback.mjs。
- pnpm typecheck、pnpm test、Go race 测试、OpenSpec 校验和 pnpm test:package 均通过。Relay 域名修复后的输出位于 verification/final-validation-2026-12-17.log 和 verification/package-smoke-2026-12-17.log。较早一轮输出仍保留在带 2026-12-16 日期的文件中。package smoke 检查六个平台 bridge、darwin-arm64 bridge 启动、CLI version/help、Relay health 与 Web 页面。

## 当前发布包和回归补充

- 候选安装包为 `/tmp/desk-committed-package/fde2e-desk-0.1.1.tgz`，SHA-256 为 `96959317cce772755531199397ef3a98903bd872809c2f62462a64e0801717c5`，桥构建指纹为 `0aa49eb`。包 smoke 见 `verification/package-smoke-committed-2026-12-17.txt`。typecheck、全套 Node 测试、Go race 测试和 OpenSpec 校验见 `verification/final-validation-committed-2026-12-17.txt`。
- 按 `0aa49eb` 重建后的最终候选包为 `/tmp/desk-committed-package/fde2e-desk-0.1.1.tgz`，SHA-256 为 `96959317cce772755531199397ef3a98903bd872809c2f62462a64e0801717c5`。桥版本上报 `0.1.1+0aa49eb`。该包的 smoke 通过。
- 修复 viewer 的暂停恢复行为。viewer 等待暂停解除期间会轮询设备状态，在控制台恢复后自动发起新 peer 协商。暂停状态下人工强制重连仍然可用。
- 用隔离发布包、Relay 和上游 screen-relay 0.2.0 做 Chrome 158 实测。连接清单显示两个独立 H.264 WebRTC viewer。控制台暂停后两边都出现强制重连提示，点击控制台恢复后两个 viewer 均自动连回 3840×2160 RTC。trace 分别是 180/180 和 73/73 个 live、connected 样本，候选对均为 `host->host`。摘要和原始 trace 见 `verification/desk-two-viewer-resume.json` 与同前缀的两个 JSONL 文件。
- 单 viewer 暂停解除和暂停期间的强制重连也以 Chrome 实测。单 viewer trace 为 49/49 live，证据见 `verification/desk-pause-resume-auto-reconnect.json` 与 JSONL。双 viewer UI 清单截图见 `verification/desk-two-viewer-roster.png`。
- 最新发布包隔离 agent 上做了引擎重启回归。screen-relay PID 从 `47745` 换为 `85012`，引擎端口 `18993` 不变。agent PID `51249`、bridge PID `51265`、bridge 端口 `50371` 保持不变，token 文件轮换。打开的 Chrome viewer 继续接收 3840×2160 画面，trace 为 180/180 live、connected，零 stalled、零 stale，尾部 8 个样本均正常。证据见 `verification/desk-engine-same-bridge-viewer.json` 与 trace JSONL。
- 基于 `0aa49eb` 的提交包也重跑了同桥引擎重启，规避先前隔离 engine 在 60 fps 时失去采集尺寸的情况后验证成功。screen-relay PID 从 `11721` 换为 `24933`，引擎端口 `18993` 不变。agent PID `12448`、bridge PID `12462`、bridge 端口 `49611` 保持不变，token 文件与 bridge 启动 token 不同。Chrome viewer 持续显示 3840×2160，trace 为 180/180 live、connected，零 stalled、零 stale。证据见 `verification/desk-engine-same-bridge-viewer-committed.json` 与 trace JSONL。
- 该隔离 engine 的初次 60 fps 回归也发生了采集失败，日志为 `Unsupported display size 0x0 for H.264 level 5.2 at 60 fps`。查询到的系统显示器仍为在线 3840×2160。以 30 fps 重启隔离 engine 后，health 正常，浏览器恢复测试通过。此为该临时上游 engine 会话的采集问题，正式 soak engine 未受影响。
- 生产只读探测中，`https://desk.fde2e.com/api/health` 返回 HTTP 200，浏览器能打开控制台但停在管理员登录页。本轮没有使用管理员凭据，也没有连接生产设备。因此公网 WebRTC 和公网 NAT 路径仍无证据。
- 最终候选包 `/tmp/desk-final-5553d82/fde2e-desk-0.1.1.tgz` 的 SHA-256 为 `dee49634359ce7a26f71ba36eab6eaee2fd85aee4d5d2a9acddbb67fc49b911e`。隔离安装、CLI smoke、全平台 bridge 打包和 Chrome 158 viewer 连接均通过。完整输出见 `verification/package-smoke-5553d82-2026-12-17.txt`、`verification/final-validation-5553d82-2026-12-17.txt`。最终包的全套构建、OpenSpec、Node、Go race 和 48 项 agent 测试均通过。

## 原三项验收标准

| 标准 | 当前结果 | 证据和缺口 |
|---|---|---|
| 一个 agent 恰好一个 `desk-rtc`，端口在会话内稳定 | 强正向证据，严格连续 24 小时样本仍未完整证明 | 最终包 SHA-256 `dee49634359ce7a26f71ba36eab6eaee2fd85aee4d5d2a9acddbb67fc49b911e`。第一轮连续段有 17,023 个样本、86,399.696 秒，PID `80049`、bridge PID `80072`、端口 `64180`、engine PID `71067` 没有变化。离 24 小时只差 0.304 秒，随后监控侧 agent 断开约 53 分钟。用户说明这是监控侧空档，并要求停止继续跑 24 小时。空档内没有样本，报告保留此证据限制。 |
| viewer trace 有 `rtc-live`、`peerConnection: connected` 和非空 `pairs` | 本机 H.264、合成 HEVC/AV1 trace 通过，公网未验证 | 最终包在 agent 重启后稳定窗口的 Chrome 158 trace 为 180/180 live、connected，3840×2160，候选对 `host->host`，零 stale/stalled。摘要和原始 trace 为 `verification/desk-final-5553d82-stable-browser.json` 与同前缀 JSONL。刚重启后的另一份 trace 保留了 4 个重新协商样本，未被用于稳定窗口结论。历史双 viewer、HEVC 与 AV1 bridge/browser trace 也均含非空 pairs。本机候选对不能证明公网 NAT 穿透。 |
| 连续 24 小时 `engine not ready` 与 `已失联` 为零 | 日志扫描通过 | 第一轮从基线字节偏移扫描了 agent 与 engine 日志，文件未轮转，扫描区间超过 24 小时，两类目标字符串都为零。日志扫描结果单独成立，不弥补第 1 项的拓扑样本空档。 |

### 两个 24 小时观察窗口需要分别解释

- 早期窗口始于 2026-12-16 13:57:34 UTC，使用 tarball `8e70ddea...`，agent PID `83367`、bridge PID `83875`、端口 `53294`。2026-12-17 05:50 UTC 时已持续约 15 小时 53 分，样本间最大间隔约 5.827 秒。进程、端口和 health 样本稳定，匹配 `engine not ready` / `已失联` 的可见日志为零。
- 早期窗口 2026-12-17 02:34 UTC 有一次计划内 Relay 包替换，agent 记录 WebSocket 1006，Relay 日志约一秒后记录设备上线。这个事件不匹配目标字符串 `已失联`，但仍是人工维护中断，已披露。
- 早期窗口 2026-12-17 02:37 UTC 经历了桌面分辨率变化，engine 尝试同端口恢复。engine 日志文件随后被重建，旧文件没有留档。因此只能确认保留日志文件及 agent 日志中的匹配计数为零，不能证明轮转前 engine log 的整个窗口没有目标事件。这条证据不能通过原标准第 3 项。
- 第一轮 `5553d82` 观察始于 2026-12-17 10:30:11 UTC，首个样本为 10:31:50.377 UTC。最长连续拓扑样本段为 86,399.696 秒，距离 24 小时差 0.304 秒。其后的约 53 分钟空档由用户说明为监控侧 agent 断开。空档前后采样的 agent PID、bridge PID、bridge 端口和 engine PID相同，未观察到 desk 运行故障。该轮还有一条 2026-12-18 06:42:58 UTC 的 900ms bridge health 请求超时，样本行中的 PID、父子关系、listener 端口、engine ready 状态与 token 均未变，前后约 5 秒探测成功。严格 verifier 将这条超时列为异常，记录保留。
- 第一轮日志基线按 agent 与 engine 文件的字节偏移开始，文件未轮转。日志增量全程被读取，扫描总区间超过 24 小时，`engine not ready` 与 `已失联` 均为零。因此第 3 项日志条件通过。第一轮严格 verifier 未通过，原因是 health 异常和拓扑采样空档。
- 用户明确要求停止后续 24 小时观察。第二轮在同一个最终包和仍运行的同一 agent/bridge 上启动约 13 分钟，150 个样本无拓扑、health、轮转或目标日志异常后停止。没有再补跑 24 小时。

观察窗口中曾按计划替换隔离 Relay 包。agent 记录了一次 `与 relay 的连接断开 (1006)`，Relay 日志在同一秒记录设备重新上线。这条日志不匹配验收要求中的 `已失联`，但它属于有意进行的 Relay 重启，统计和结论均予以披露。

整体可靠性验收不宣称严格通过。第 2 项本机 trace 通过，第 3 项日志扫描通过。第 1 项有接近 24 小时的强正向样本，但连续段短 0.304 秒，之后有监控侧断连空档。用户要求不再重跑，未将空档前后样本拼接成连续证据。旧候选 fcdb2d0、14adf73 窗口没有与最终包数据拼接。

## Relay loopback viewer 域名修复

默认域名推导先前把 `appUrl.host`（包含端口）按冒号切分。`127.0.0.1:18795` 因而被误判成公网多标签域名，产生 `<slug>.0.0.1:18795`。现改为先规范化 hostname，并把 IPv4、IPv6 和 localhost loopback 统一映射到 `.localhost`。配置单测覆盖 IPv4、IPv6、localhost、公域与显式覆盖。Relay 集成测试删除了 `VIEWER_DOMAIN=localhost` 覆盖并验证默认 viewer Host，全部通过。

## agent 与 engine 重启

### agent 重启后确认新 peer 持续出画

初轮脚本只观察到设备重新上线和帧数仍大于零，不能证明新的 RTC peer 已恢复。现有脚本比较重启前后的 `RTCPeerConnection` 对象，要求新 peer 收到新帧，并检查稳定窗口及 trace 尾部。这次修正后的测试在同一 tarball 的第二套隔离 agent/engine 上完成，没有重启正在进行 24 小时观察的 agent。

- agent PID 从 `81753` 换到 `85761`，bridge PID 从 `82819` 换到 `86230`。新 agent 下恰有一个 bridge。bridge listener 从 `50190` 换到 `51048`，engine token 轮换。
- 11.7 秒后新 peer 已连接并收到超过 20 帧。之后再观察 5 秒，解码帧数从 30 增至 750。
- trace 共 23 个样本，其中 8 个停帧样本对应刻意关闭 agent 的窗口，未被删除。尾部 8 个样本全部为 `rtc-live`、`connected` 且 fps 大于零。
- 测试后停止了隔离 agent 和 engine，并从隔离 Relay 删除临时设备。

证据位于 `verification/desk-current-final-package-agent-restart-result.json` 和 `verification/desk-current-final-package-agent-restart.jsonl`。复现脚本为 `.agents/e2e/desk-agent-restart.mjs`。

### engine 快速重启保留 bridge

viewer 保持打开时重启 engine，token 更新，bridge 端口维持 `53294`，Chrome 随后恢复 RTC 帧。该次真实重启没有越过 supervisor 的 30 秒 `engine not ready` 门槛。因此它验证快速重启路径和 bridge 端口稳定性，没有实测启动超时后的浏览器恢复。超时分支目前由策略单测覆盖。

trace 位于 `verification/desk-current-final-package-engine-restart.jsonl`，复现脚本为 `.agents/e2e/desk-engine-restart.mjs`。

### 最终包真实 engine 进程退出恢复

- 在隔离端口 `18994` 对真实 `relay-engine` 子进程发送 `SIGTERM`，没有使用状态 shim。提交 `14adf73` 的最终前一包测试中，engine PID 从 `23069` 换为 `32237`，agent PID `22980`、bridge PID `23092`、bridge 端口 `61476` 均保持，Chrome trace 尾部 8 个样本为 live、connected、新鲜画面。提交 `8a91641` 的同类测试恢复约 2.9 秒，engine PID 从 `57674` 换为 `65296`，agent PID `63429`、bridge PID `63452`、端口 `59761` 保持。详细结果见 `/tmp/desk-engine-recovery-e2e/real-engine-restart-8a91641.json`。
- 另一轮带失败状态快照的同类测试在约 7.1 秒恢复，确认 `component_failed` / `engine exited` 状态会进入同端口恢复逻辑。新增的最终日志分类回归测试随提交 `5553d82` 保留。
- 该测试证实同端口 bridge 和 token 轮换路径。故障窗口内的 stale/stalled 样本会保留在 trace 中，不能从整段 trace 宣称零停帧。

## 连接管理与 H.264 本机浏览器

两个 viewer 同时建立 H.264 WebRTC，连接抽屉显示两条独立连接。暂停后自动重连停止，强制重连恢复画面，再恢复自动重连。最终包 trace 为 16/16 live，分辨率 3840×2160，候选对 `host->host`。

该 trace 的接收 fps p50 为 31.02，engine→bridge fps p50 为 30.89，bridge RTP fps p50 为 30.84。RTT p95 为 2 ms，jitter p95 为 2 ms，jitter buffer p50 为 9.29 ms，解码耗时 p50 为 2.50 ms，丢帧为零。

trace 位于 `verification/desk-current-final-package-controls.jsonl`，脚本为 `.agents/e2e/connection-roster.mjs`。

## HEVC/AV1 bridge、Chrome 解码与控制通道合成回归

使用最终包的 `desk-rtc`，搭配 fake engine 和预编码图像流。Chrome for Testing 156 在 M2 上通过实际 WebRTC 收到了两种 codec 的画面。测试流为 640×360、15 fps 的低延迟素材，分别由 ffmpeg `libx265` 和 `libsvtav1` 软件编码后输入。fake engine capability 明确标记为 `hardware=false`、`software_active`，测试 bridge 使用 `DESK_RTC_ALLOW_SOFTWARE_CODECS=1`。

| Codec | bridge 会话 codec | 解码与 trace | 控制／数据通道证据 |
|---|---|---|---|
| HEVC | `hevc` | 6/6 live，分辨率 640×360，fps p50 14.90，RTT p95 1 ms | A 键与粘贴 V 键到达 fake engine。剪贴板写入及远端通知回读成功。光标 RGBA 事件渲染成功。fake engine 收到 165 个视频 ACK。 |
| AV1 | `av1` | 6/6 live，分辨率 640×360，fps p50 14.90，RTT p95 1 ms | A 键与粘贴 V 键到达 fake engine。剪贴板写入及远端通知回读成功。光标 RGBA 事件渲染成功。fake engine 收到 167 个视频 ACK。 |

浏览器 console errors 为零。截图、trace 与摘要分别位于：

- HEVC `verification/desk-chrome156-m2-hevc-bridge-browser.json`、`verification/desk-chrome156-m2-hevc-bridge-browser-trace.jsonl`、`verification/desk-chrome156-m2-hevc-bridge-browser.png`
- AV1 `verification/desk-chrome156-m2-av1-bridge-browser.json`、`verification/desk-chrome156-m2-av1-bridge-browser-trace.jsonl`、`verification/desk-chrome156-m2-av1-bridge-browser.png`
- 共用脚本 `.agents/e2e/desk-codec-bridge-browser.mjs`

此测试验证 bridge 的 HEVC/AV1 RTP packetization、Chrome WebRTC 解码、输入、剪贴板、光标和 engine-facing 视频 ACK。它使用软件预编码素材和 fake engine，不运行 screen-relay 桌面采集/编码，也不经过生产 Relay 隧道。因此不能证明真实 screen-relay lane、硬件编码、4K codec、生产网络或码率反馈闭环。

单独的 Chrome `MediaCapabilities` 探测报告 HEVC 4K 为 supported、smooth、power-efficient，AV1 为 supported、smooth、非 power-efficient。真实 bridge/browser 合成解码已覆盖两种 codec，但媒体能力声明不构成硬件编码实测。记录位于 `verification/desk-chrome156-m2-codec-capabilities.json`。

## 延迟尖峰诊断

双 viewer 本机 H.264 trace 的接收帧率、engine→bridge 帧率和 bridge RTP 帧率大致接近，RTT p95 分别为 2 ms 和 3 ms，jitter p95 分别为 2 ms 和 5 ms，未出现 stale 或 stalled 样本。解码耗时 p95 分别为 4.88 ms 和 8.76 ms，单样本最大值为 41.82 ms 和 46.51 ms。

从 soak agent 的同一 viewer trace 观察到另一个现象。连接开始后的前 28 个一秒样本，WebRTC `jitterBufferMs` 约为 71–99 ms，之后降到约 17–24 ms。期间 engine→bridge 帧率约 30 fps，RTT p95 为 2 ms，jitter p95 为 3 ms，解码耗时 p95 为 4.43 ms，没有 stale 或 stalled 样本。这一段更像接收端播放缓冲在连接初期的适应过程，不能据此认定网络或宿主编码发生了 100 ms 延迟。测量仍是 loopback `host->host`。

同一 24 小时观察期间，agent 记录到桌面尺寸从 3840×2160 变为 1920×1080，按 30 fps 在原引擎端口恢复。随后 engine 日志记录 VideoToolbox 最近 30 帧中有 24 帧超过预算，并切换到 x264。观察器没有发现 agent PID、bridge PID 或 bridge 端口变化，health 检查持续成功。这确认了当前构建实际走过引擎恢复和编码器回退分支，也说明宿主采集／编码压力是需要继续排查的路径。事件记录见 `verification/soak-final-package-current.json`。此事件不是历史 342 ms 尖峰的因果证明。

没有重现历史 342 ms 尖峰。显示尺寸变化回归中观察到一次 279 ms RTT 峰值，同一秒 hostFps 和 fps 为 0，随后从 3840×2160 切换至 1920×1080，符合宿主采集停顿的特征。稳定窗口的 RTT p95 为 1 ms，hostFps p95 约 30 fps。上游没有提供单向 `networkMs`、`latencyMs`、采集或编码耗时，因此这些字段为 null。RTT 是往返时间，不等同单向延迟。现有证据仍无法定位历史尖峰根因。证据见 `verification/desk-engine-process-recovery-14adf73.json` 及同前缀 trace。

## Safari、其他平台与剩余 HEVC/AV1 任务

SafariDriver 拒绝创建会话，要求启用 Safari 的「允许远程自动化」。系统命令要求管理员密码。本轮没有输入密码，Safari 设置保持原样，Safari 测试缺失。Windows 无硬解 Chrome、M6 AV1 硬件编码、真实 screen-relay 4K HEVC/AV1 链路仍未测。

额外核对了 desk 依赖的 npm `screen-relay@0.2.0`。在隔离目录按 macOS backend 重编后，`relay-engine --backend macos --check` 通过，帮助输出只有 `auto`、`x264` 和通用 encoder 名称，没有 `--codec` 选项，编译后端为 `macos`。因此本发布包使用该上游 engine 时会按 agent 的兼容逻辑回退到 H.264，HEVC/AV1 的浏览器证据仍然只代表合成 bridge 回归。机器可读证据见 `verification/screen-relay-020-capability-2026-12-18.json`。这次核对没有读取或修改用户的 screen-relay fork。

同一隔离重编 engine 直接接入最终包的 `desk-rtc` 后，Chrome 实测 6/6 个样本为 `rtc-live`、`connected`，分辨率 3840×2160，候选对 `host->host`，stale/stalled 均为零。engine 日志显示本机 4K30 的 VideoToolbox 超预算后回退 x264，所以这项补充证据证明的是“重编 engine 后 RTC/H.264 链路可用”，不是 HEVC 硬编通过。直连 bridge 页面还会请求 relay 才提供的 `/__desk/*` 辅助接口并收到 404，这些请求不影响 offer、视频帧或 trace。证据见 `verification/desk-recompiled-engine-rtc-2026-12-18.json` 和同前缀 trace。

OpenSpec 的连接清单与暂停恢复 change 已全部完成。HEVC/AV1 change 仍保留 Safari/Windows 实测、真实 engine 的 H.265 输入/剪贴板/光标/ACK/码率控制、M6 AV1 硬件编码、fork 包发布和真实 screen-relay HEVC 浏览器画面。合成 bridge/browser 回归没有把这些任务标为完成。

## 工作区和环境状态

- 源码修复提交为 `14adf73`、`8a91641`、`5553d82`，`main` 当前比 `origin/main` 超前 50 个提交，尚未推送。最终包和观察数据均存放在 `/tmp`，报告中的旧候选窗口已明确标记为过期。
- `pnpm-lock.yaml` 改动随本次工作提交保留。
- 更早隔离安装上游 engine 曾增加／升级 Homebrew 依赖，状态没有回滚。
- 初次夹具曾把 Relay 数据目录误设到仓库忽略目录 `data/`。该次单个测试 state 文件已移动到 `/tmp/desk-current-final-e2e/first-attempt-repo-data/`。后续 Relay、agent、engine 数据均位于 `/tmp`。


### 24 小时窗口最终审计与用户要求的停止

- 第一轮 `5553d82` 观察首样本为 `2026-12-17T10:31:50.377Z`。连续段包含 17,023 个样本，持续 86,399.696 秒，距离首样本加 24 小时差 0.304 秒。其后约 53 分钟无样本。用户说明该空档来自监控侧 agent 断开，并明确要求不再跑新的 24 小时窗口。空档前后的 desk 样本显示相同 agent、bridge、engine PID 与端口，但空档内没有 watcher 记录。
- 第一轮 agent 和 engine 日志均从基线字节偏移扫描，文件未轮转；扫描跨度超过 24 小时，`engine not ready` 与 `已失联` 均为零，因此日志条件通过。第一轮严格 verifier 仍因拓扑采样空档和单次 health 超时返回失败。
- 在 `2026-12-18T06:42:58.065Z`，bridge health 探测一次超过 900ms。异常样本中的 agent/bridge/engine PID、父子关系、bridge listener 端口、engine ready 状态和 token 均与前后样本一致，后续探测成功。另有 60 次 250ms 间隔的只读探测全部成功，p95 约 2.5ms。health 异常和后续探测均保留在 `verification/bridge-health-probe-2026-12-18.json`。
- 用户要求停止后，第二轮观察运行约 12 分 39 秒、150 个样本，无拓扑、health、日志轮转或目标日志异常，随后 watcher 与隔离 engine/agent 已停止。此短窗口不用于 24 小时判定，也没有与第一轮拼接。
- 逐项审计见 `verification/reliability-audit-final-2026-12-18.json`，验收状态快照见 `verification/reliability-acceptance-2026-12-17.json`。本机浏览器 criterion 2 通过，日志扫描 criterion 3 通过，criterion 1 有强正向但未形成无间断 24 小时 topology 样本。整体 reliability acceptance 不标通过。公网浏览器 WebRTC、Safari、Windows 无硬解、M6 AV1 硬件编码和真实 4K HEVC/AV1 仍未验证。
