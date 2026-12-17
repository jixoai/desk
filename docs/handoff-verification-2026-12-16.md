# Desk 交接后续验收报告

更新时间为 2026-12-17 12:00（Asia/Shanghai）

## 范围与结论

本报告只覆盖 desk 项目。未读取、修改或运行用户本地的 screen-relay fork。被测版本为 `/tmp` 隔离安装的 desk 发布包，engine 使用 npm 上游 screen-relay 0.2.0。

代码、候选发布包、回归脚本和本机浏览器证据已更新。当前候选 SHA-256 为 `8ecb667063c3a9434493564af03d16f9c5ad81555139b7d859b5b1273ee931ca`，包含 Relay loopback viewer 域名修复和 viewer 恢复自动重连修复。24 小时窗口仍在运行，但观察包的 `desk-rtc` 早于最近的 viewer HTML 改动。生产公网只读检查成功，浏览器 WebRTC 仍未验证。其他操作系统和特定硬件证据也不完整。

## 发布包与自动化测试

- Relay 域名修复后的候选包为 `/tmp/desk-relay-domain-fix/package-with-matching-bridges/fde2e-desk-0.1.1.tgz`，SHA-256 为 `9137d55494f9854d9a349ec30cba6b57f29ffb3f38b24efa72be154f24c6c071`。旧观察包为 `/tmp/desk-current-final-package.KbaYIv/fde2e-desk-0.1.1.tgz`，SHA-256 为 `8e70ddeaadefe62840816c652536289749ff2f03195c2562bc0223c06a5374c1`。
- 在 Apple M2、macOS 27.2.1、Chrome for Testing 156 上，用最终 tarball 内的 darwin-arm64 desk-rtc 完成了真实浏览器测试。最终 tarball 的 CLI、Relay、Web 资源和六个平台 bridge 与 release 目录内容一致。Relay bundle 增加 loopback viewer 域名推导修复。对新候选包做了隔离 Relay 与 Chrome 验收，APP_ORIGIN 为 loopback IPv4 且未设置 VIEWER_DOMAIN 时，自动生成 slug.localhost:port。Chrome 经 ticket 授权跳转并到达 viewer 路由。fake agent 只返回静态 marker 页面，这项验证不代表媒体流或公网链路。证据见 verification/desk-relay-package-loopback-domain.json，脚本为 .agents/e2e/desk-relay-package-loopback.mjs。
- pnpm typecheck、pnpm test、Go race 测试、OpenSpec 校验和 pnpm test:package 均通过。Relay 域名修复后的输出位于 verification/final-validation-2026-12-17.log 和 verification/package-smoke-2026-12-17.log。较早一轮输出仍保留在带 2026-12-16 日期的文件中。package smoke 检查六个平台 bridge、darwin-arm64 bridge 启动、CLI version/help、Relay health 与 Web 页面。

## 当前发布包和回归补充

- 最新构建的安装包为 `/tmp/desk-resume-e2e/fde2e-desk-0.1.1.tgz`，SHA-256 为 `8ecb667063c3a9434493564af03d16f9c5ad81555139b7d859b5b1273ee931ca`。包内 smoke 检查通过。输出位于 `verification/package-smoke-pause-resume-2026-12-17.log`。最新 typecheck、全套 Node 测试、Go race 测试和 OpenSpec 校验输出位于 `verification/final-validation-pause-resume-2026-12-17.log`。
- 修复 viewer 的暂停恢复行为。viewer 等待暂停解除期间会轮询设备状态，在控制台恢复后自动发起新 peer 协商。暂停状态下人工强制重连仍然可用。
- 用隔离发布包、Relay 和上游 screen-relay 0.2.0 做 Chrome 158 实测。连接清单显示两个独立 H.264 WebRTC viewer。控制台暂停后两边都出现强制重连提示，点击控制台恢复后两个 viewer 均自动连回 3840×2160 RTC。trace 分别是 180/180 和 73/73 个 live、connected 样本，候选对均为 `host->host`。摘要和原始 trace 见 `verification/desk-two-viewer-resume.json` 与同前缀的两个 JSONL 文件。
- 单 viewer 暂停解除和暂停期间的强制重连也以 Chrome 实测。单 viewer trace 为 49/49 live，证据见 `verification/desk-pause-resume-auto-reconnect.json` 与 JSONL。双 viewer UI 清单截图见 `verification/desk-two-viewer-roster.png`。
- 最新发布包隔离 agent 上做了引擎重启回归。screen-relay PID 从 `47745` 换为 `85012`，引擎端口 `18993` 不变。agent PID `51249`、bridge PID `51265`、bridge 端口 `50371` 保持不变，token 文件轮换。打开的 Chrome viewer 继续接收 3840×2160 画面，trace 为 180/180 live、connected，零 stalled、零 stale，尾部 8 个样本均正常。证据见 `verification/desk-engine-same-bridge-viewer.json` 与 trace JSONL。
- 生产只读探测中，`https://desk.fde2e.com/api/health` 返回 HTTP 200，浏览器能打开控制台但停在管理员登录页。本轮没有使用管理员凭据，也没有连接生产设备。因此公网 WebRTC 和公网 NAT 路径仍无证据。

## 原三项验收标准

| 标准 | 当前结果 | 证据和缺口 |
|---|---|---|
| 一个 agent 恰好一个 `desk-rtc`，端口在会话内稳定 | 已观测 13 小时 54 分，尚未满 24 小时 | 观察始于 2026-12-16 13:57:34 UTC。最新样本时间为 2026-12-17 03:51:53 UTC，共 9,793 个样本，最大间隔 5.827 秒。agent PID `83367`、bridge PID `83875`、端口 `53294` 全程未变，每个样本恰好一个 bridge，health 失败为零。当前候选的 agent CLI 与观察包字节一致，六个平台的 bridge 已重建，嵌入 viewer 自动恢复补丁。当前观察不能代表当前 tarball 的完整 24 小时运行。包内容比较见 `verification/package-candidates-2026-12-17.json`。统计见 `verification/soak-final-package-current.json`。 |
| viewer trace 有 `rtc-live`、`peerConnection: connected` 和非空 `pairs` | 本机 H.264、合成 HEVC/AV1 trace 通过，公网未验证 | 历史双 viewer trace 为 16/16 live。最新 Chrome 158 双 viewer trace 为 180/180 和 73/73 live、connected，3840×2160，候选对均为 `host->host`。另从同一 soak agent PID `83367`、bridge PID `83875` 导出了 180/180 live trace。HEVC 与 AV1 bridge/browser trace 各为 6/6 live。均含非空 pairs。本机候选对不能证明公网 NAT 穿透。 |
| 连续 24 小时 `engine not ready` 与 `已失联` 为零 | 尚未通过 | 截至 2026-12-17 03:51:53 UTC 的观察时长为 13 小时 54 分。agent、supervisor、engine 日志中的两类消息计数均为零。需要等观察达到 24 小时后再统计。观察期间没有拼接其他 agent 窗口。 |

观察窗口中曾按计划替换隔离 Relay 包。agent 记录了一次 `与 relay 的连接断开 (1006)`，Relay 日志在同一秒记录设备重新上线。这条日志不匹配验收要求中的 `已失联`，但它属于有意进行的 Relay 重启，统计和结论均予以披露。

原可靠性验收保持未通过。当前统计见 `verification/soak-final-package-current.json`，包差异与观察范围见 `verification/package-candidates-2026-12-17.json`。逐样本原始记录暂存于 `/tmp/desk-current-final-e2e/final-package-8e70-after-agent-restart.jsonl`。满 24 小时后将复制完整记录到 `verification/` 并更新结论。即便计时结束，因最新 viewer 补丁不在观察包内，也不会将这段窗口表述为当前完整 tarball 的 24 小时验收。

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

没有重现历史 342 ms 尖峰。上游没有提供单向 `networkMs`、`latencyMs`、采集或编码耗时，因此这些字段为 null。RTT 是往返时间，不等同单向延迟。现有证据无法定位历史尖峰根因。

## Safari、其他平台与剩余 HEVC/AV1 任务

SafariDriver 拒绝创建会话，要求启用 Safari 的「允许远程自动化」。系统命令要求管理员密码。本轮没有输入密码，Safari 设置保持原样，Safari 测试缺失。Windows 无硬解 Chrome、M6 AV1 硬件编码、真实 screen-relay 4K HEVC/AV1 链路仍未测。

OpenSpec 的连接清单与暂停恢复 change 已全部完成。HEVC/AV1 change 仍保留 Safari/Windows 实测、重新编译 engine 后的 RTC 回归、真实 engine 的 H.265 输入/剪贴板/光标/ACK/码率控制、M6 AV1 硬件编码、fork 包发布和真实 screen-relay HEVC 浏览器画面。合成 bridge/browser 回归没有把这些任务标为完成。

## 工作区和环境状态

- 源码、回归脚本和当前证据已提交为 `8b9033b feat(desk): 完成连接管理与 RTC 恢复回归`。`main` 当前比 `origin/main` 超前一个提交，尚未推送。24 小时观察结束后的最终报告会单独更新提交。
- `pnpm-lock.yaml` 改动随本次工作提交保留。
- 更早隔离安装上游 engine 曾增加／升级 Homebrew 依赖，状态没有回滚。
- 初次夹具曾把 Relay 数据目录误设到仓库忽略目录 `data/`。该次单个测试 state 文件已移动到 `/tmp/desk-current-final-e2e/first-attempt-repo-data/`。后续 Relay、agent、engine 数据均位于 `/tmp`。
