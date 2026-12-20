# Desk 交接后续验收报告

更新时间为 2026-12-20 12:18（Asia/Shanghai）

## 范围与结论

本报告只覆盖 desk 项目。用户已明确本地 screen-relay fork 是独立实验，与此项目无关；本轮早期只读检查该目录，没有修改或构建，之后不再使用它，且其结果不计入 desk 验收。原 24 小时窗口使用 `/tmp` 隔离安装的 desk 发布包；2026-12-20 的启动权限与公网测试使用本机安装的 desk。engine 均使用 npm 上游 screen-relay 0.2.0。

当前本机采用 4K20、起始 2Mbps/上限 3Mbps，保持 VideoToolbox 硬编；公网 Linux Chrome 19/19 样本、macOS Chrome 同包 34/34 样本均连接且零停帧。原 4K60/8Mbps 仍未通过，4K30 也曾回退 x264。用户本轮重新要求补齐严格验收，PR #39 的新完整 24 小时观察已开始，最早结束于 2026-12-21 04:14:27 UTC；尚未满时长，不能标记通过。Safari、Windows 和真实 HEVC/AV1 引擎链路仍有缺口。

## PR #39：固定提交后的持续验收

- 本轮代码已提交至 `codex/desk-handoff-media-acceptance`，在 [draft PR #39](https://github.com/jixoai/desk/pull/39) 继续提交和测试。运行候选来自源码提交 `b942e33`；后续仅报告更新不会改动这套被测二进制。
- PR 包已重建、通过 `pnpm test:package` 并安装。本机 CLI、darwin-arm64 的 desk-rtc 与 desk-cu 均与候选 tarball 逐字节一致；运行桥 `/version` 返回 `b942e33`，`/codecs` 返回 H.264、`videotoolbox`、`hardware_active`。候选 SHA-256 为 `62d4aa46957eac5cf1122dffda2b8d3f61f253e157cf5474134e47984a079597`。
- 原 `/tmp/desk-strict-24h-20261220` 窗口在升级包前停止，时长不足，仍为未通过；不与新窗口拼接。新观察目录为 `/tmp/desk-pr39-b942e33-24h-20261220`，首样本 `2026-12-20T04:14:27.766Z`，至少采样至 `2026-12-21T04:14:27.766Z`。完成后自动核验并生成 `verification.json`，当前状态为 running/pending。
- 新包的本地 `pnpm test`、`pnpm typecheck`、全量 `go test -race ./...`、`go vet ./...`、六平台打包和安装 smoke 均通过，OpenSpec strict/archived 校验通过。GitHub Actions 继续在 PR 上运行；Windows/Linux 构建测试不代替真实桌面跨平台浏览器验收。
- 前述 4K20 短时浏览器证据来自先前候选，仍按各自包哈希保留。PR 包的 24 小时结果、Safari/Windows 浏览器与真实 HEVC/AV1 引擎链路都需要后续证据，不能因 PR 已创建而标记完成。

## 2026-12-20 11:40 补充：硬编运行基线与新严格长测（以下为前一候选的历史记录）

- npm registry 最新 screen-relay 仍为 0.2.0，没有 `--codec`、HEVC/AV1 lane。M2 的 VideoToolbox 编码器基准为 HEVC 82.1fps、H.264 26.6fps（4K 高熵、40Mbps、120 帧、4 帧并行）。这是编码器基准，不是 8Mbps 浏览器 4K60 证据；AV1 硬件编码器不在该机器 VideoToolbox 列表中。详见 `verification/desk-upstream-media-readiness-2026-12-20.json`。
- desk `/codecs` 已修复旧引擎硬编状态：读取上游顶层 `hardware_encoder`、`encoder`、`encoder_state`。手动强制 codec 单独显示为 `forced`，不再把软件编码标成硬件；有硬编、回退 x264、强制软件 AV1 的回归测试均通过。服务定义还会保存帧率、编码器和码率环境变量。
- 本机从停止的 screen-relay 会话恢复到 3840×2160@20fps，VideoToolbox `hardware_active`。公网 Chrome 159 为 19/19 connected/live，零 stalled，RTT p95 71ms；macOS Chrome 通过生产 ticket 打开 viewer 后为 34/34 connected/live、零 stalled，fps p50 19.99、RTT p95 4ms。公网与本机证据分别为 `verification/desk-public-rtc-4k20-2026-12-20.json`、`verification/desk-macos-chrome-4k20-2026-12-20.json` 及对应 trace。
- 当前安装包候选 SHA-256 为 `b8cce64b9cac2bf8f12f24bf414ece9760bf7a96b159a1bdc9de4223446b7561`。已逐字节确认安装的 CLI、desk-rtc、desk-cu 与该 tarball 一致；桥指纹为 `9bf3ebf` 加本轮未提交的状态修复。全量 Node 测试、bridge/engine race、跨平台打包与安装 smoke 通过。
- 新长测首样本为 `2026-12-20T03:26:03.141Z`，目录 `/tmp/desk-strict-24h-20261220`。目录中 `status.json` 表示运行状态，`runtime.jsonl` 连续采样，完成后自动生成 `verification.json`。长测脚本已冻结并脱离终端运行，使用 caffeinate 防止空闲睡眠；采集至首个样本后至少 86,400 秒的末样本。启动快照见 `verification/desk-strict-soak-active-2026-12-20.json`，它不是最终通过报告。
- 修复原长测工具的首样本时间缺口、整文件重复读日志和进程参数泄露问题。新回归确保 86,399.696 秒不能通过，样本缺口、反向时间、日志轮转均失败；短 runner smoke 只有 10.212 秒，因此正确返回未通过。监控还独立记录硬编是否全程保持，不把进程存活等同于视频交付。
- 用户已打开 Safari 菜单中的远程自动化；SafariDriver `/status` 正常，但新会话约 30 秒后返回 `session not created`。系统级 `safaridriver --enable` 仍要求管理员认证，待用户完成。Windows 保存的 `BFS-windows` Rex endpoint 仍经 SSH 认证失败；用户说明另有可用 Rex 连接，其地址待确认。已补标准 WebDriver 验收脚本，Chrome 测试显式关闭硬件视频解码，结果仍需实际目标机证据。
- 已纠正 OpenSpec 与架构文档中把独立 fork 的引擎、多 lane、自带 viewer 实验当作本项目完成项的记录。真实 HEVC/AV1 仍需要受支持、可复现分发的引擎来源，本机编码器能力和合成桥测试均不能替代该交付。

## 2026-12-20 补充：公网 TURN 与动态凭据

- 本机 `desk` 已安装到 `~/.local/bin/desk`。用户开启 Accessibility 后，launchd 重启与实际 engine 退出恢复均已复测：旧 engine 退出后，launchd 下的 agent 约 8.06 秒内在原端口 8080 拉起新 engine，agent、CU 与 RTC 桥 PID 保持不变。新 engine 截屏为 `3840×2160`；无点击地移动指针到 `(998, 518)` 并恢复 `(960, 540)`，实际位置由 CoreGraphics 读回。CU/RTC health 返回 200，证明当前登录会话下 launchd 创建 engine 的屏幕采集与 Accessibility 输入均可用。本轮未重启 macOS。详见 `verification/desk-launchagent-accessibility-2026-12-20.json`。
- 通过公网 ticket 打开设备 viewer，在独立公网 Linux Chrome for Testing 159 环境中完成两轮实测。最终动态 shared-secret 配置使用 `DESK_TURN_SHARED_SECRET`，没有保存静态 `DESK_TURN_CREDENTIAL`。
- 部署前一轮解码 `3840x2160`，累计解码 308 帧；13 个 trace 样本中 12 个为 `rtc-live`、13 个为 `connected`、零 stalled，ICE 选中 `relay->prflx` UDP pair，RTT 约 `64ms`。证据见 `verification/desk-public-rtc-2026-12-20-trace.jsonl` 与摘要 JSON。
- 生产 Relay 更新后，健康接口和 `/__rtc/viewer` 均返回 HTTP 200。复测有 14/14 个样本处于 `rtc-live` 与 `connected`，ICE 仍选中 `relay->prflx`，但 10 个样本标记为 stalled，采样末尾只累计 13 个解码帧。它证明公网 TURN 建链与 4K 视频帧到达，但媒体稳定性未通过；摘要见 `verification/desk-public-rtc-postdeploy-2026-12-20.json`。
- launchd 创建新 engine 后按原 4K60、8Mbps 配置再次公网测试。21/21 样本保持连接，10 个 stalled，末尾累计 58 个解码帧；RTT p95 为 1040ms，jitter p95 为 475ms，engine ACK RTT p95 为 30.5ms。这些诊断显示链路存在明显排队或拥塞特征，但尚不能据此确定根因。完整 viewer trace 与摘要见 `verification/desk-public-rtc-recovered-2026-12-20-trace.jsonl` 和同前缀 JSON。
- 本机新增 `~/.config/screen-relay/config.yaml`，采用 30fps、码率 min/start/max 为 1/2/3Mbps，分辨率仍为 3840×2160；LaunchAgent 从停止的 engine 状态重新启动成功。两轮公网短测各 19/19 样本连接、零 stale/stalled，累计解码分别为 448、449 帧。第二轮接收 fps p50 为 24.13、p95 为 29.00，RTT p95 为 66ms，jitter p95 为 10ms，jitter buffer p95 为 40.67ms，页面错误为零；浏览器清理成功，脚本退出 0。第一轮媒体通过，但浏览器关闭超过旧脚本 10 秒上限，退出 1，因此只记媒体检查通过。证据为 `verification/desk-public-rtc-tuned-2026-12-20.json`、`verification/desk-public-rtc-tuned-repeat-2026-12-20.json` 及对应 trace。
- 降低发送压力后停帧消失，是当前网络容量不足或排队的支持证据；本次同时调整了 fps 和码率，不能把改善单独归因于其中一个参数。未宣称拥塞控制已自动实现，也未宣称历史 342ms 尖峰根因已经确认。本机保留上述缓解配置，仓库的默认编码参数没有因此修改。
- 收尾只读检查时 CU、RTC health 均为 200，engine 为 `ready`、3840×2160、30fps；编码器已自动回退到 `x264`。因此短测结果不作为 VideoToolbox 持续硬编或 HEVC 的验收证据。viewer 3 项回归、OpenSpec 全部规范/change 严格校验、归档任务校验和 `git diff --check` 通过，新增 JSON 与 trace 样本计数一致。
- 为真实公网路径补了 ICE gather 超时容错：已有候选时提交当前 SDP；没有候选时才报错。desk-rtc 支持 coturn REST shared-secret，按小时用 HMAC 生成短时 TURN 凭据；本机 LaunchAgent 使用该模式，没有保存静态 TURN 密码。
- `add-connection-roster-and-reconnect-pause` 已归档，生成 `device-connections` 与 `reconnect-control` 主规范；HEVC/AV1 change 仍有 6 项待完成。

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
- 2026-12-17 的生产只读探测仅确认健康接口 HTTP 200 和控制台登录页，未连接生产设备；该旧探测不作为媒体验收。2026-12-20 新增的公网 TURN 证据与其媒体质量限制见前述补充。
- 最终候选包 `/tmp/desk-final-5553d82/fde2e-desk-0.1.1.tgz` 的 SHA-256 为 `dee49634359ce7a26f71ba36eab6eaee2fd85aee4d5d2a9acddbb67fc49b911e`。隔离安装、CLI smoke、全平台 bridge 打包和 Chrome 158 viewer 连接均通过。完整输出见 `verification/package-smoke-5553d82-2026-12-17.txt`、`verification/final-validation-5553d82-2026-12-17.txt`。最终包的全套构建、OpenSpec、Node、Go race 和 48 项 agent 测试均通过。

## 原三项验收标准

| 标准 | 当前结果 | 证据和缺口 |
|---|---|---|
| 一个 agent 恰好一个 `desk-rtc`，端口在会话内稳定 | 强正向证据，严格连续 24 小时样本仍未完整证明 | 最终包 SHA-256 `dee49634359ce7a26f71ba36eab6eaee2fd85aee4d5d2a9acddbb67fc49b911e`。第一轮连续段有 17,023 个样本、86,399.696 秒，PID `80049`、bridge PID `80072`、端口 `64180`、engine PID `71067` 没有变化。离 24 小时只差 0.304 秒，随后监控侧 agent 断开约 53 分钟。用户说明这是监控侧空档，并要求停止继续跑 24 小时。空档内没有样本，报告保留此证据限制。 |
| viewer trace 有 `rtc-live`、`peerConnection: connected` 和非空 `pairs` | 本机通过；公网 4K30/3Mbps 上限的短测通过，原 4K60 未通过 | 本机 H.264 trace 为 180/180 live、connected。公网原配置两轮分别有 10/14、10/21 stalled；降低 fps 和码率后两轮各 19/19 connected、零 stalled，候选对均为 `relay->prflx`。第二轮完整脚本退出 0，累计解码 449 帧。这里 `rtc-live` 是传输态，媒体质量另外按 `videoState` 判定。 |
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

OpenSpec 的连接清单与暂停恢复 change 已全部完成并归档。HEVC/AV1 change 仍保留 Safari/Windows 实测、真实 engine 的 H.265 输入/剪贴板/光标/ACK/码率控制、M6 AV1 硬件编码、fork 包发布和真实 screen-relay HEVC 浏览器画面。合成 bridge/browser 回归没有把这些任务标为完成。

## 工作区和环境状态

- 24 小时观察窗口对应的源码修复提交为 `14adf73`、`8a91641`、`5553d82`。早前复测结束时 HEAD 为 `d28489d`，本地代码和验收证据尚未提交；随后在提交前同步远端至 `ac52eee`，保留远端输入所有权与超时修复，并合入本地 TURN、诊断、安装与规范归档改动。历史候选包留在 `/tmp`，脱敏公网 trace 与摘要已复制至 `docs/verification/`。
- 同步后的 `pnpm test`、`pnpm typecheck`、全量 `go test -race ./...`、`go vet ./...`、`pnpm bundle` 与 `pnpm test:package` 均通过；OpenSpec 全部 change/spec 严格校验、归档任务校验、脚本语法与 `git diff --check` 通过。这些是同步后的代码与打包检查，未重新运行桌面或公网端到端测试，不替代前述实际运行证据。
- `pnpm-lock.yaml` 改动随本次工作提交保留。
- 更早隔离安装上游 engine 曾增加／升级 Homebrew 依赖，状态没有回滚。
- 初次夹具曾把 Relay 数据目录误设到仓库忽略目录 `data/`。该次单个测试 state 文件已移动到 `/tmp/desk-current-final-e2e/first-attempt-repo-data/`。后续 Relay、agent、engine 数据均位于 `/tmp`。


### 24 小时窗口最终审计与用户要求的停止

- 第一轮 `5553d82` 观察首样本为 `2026-12-17T10:31:50.377Z`。连续段包含 17,023 个样本，持续 86,399.696 秒，距离首样本加 24 小时差 0.304 秒。其后约 53 分钟无样本。用户说明该空档来自监控侧 agent 断开，并明确要求不再跑新的 24 小时窗口。空档前后的 desk 样本显示相同 agent、bridge、engine PID 与端口，但空档内没有 watcher 记录。
- 第一轮 agent 和 engine 日志均从基线字节偏移扫描，文件未轮转；扫描跨度超过 24 小时，`engine not ready` 与 `已失联` 均为零，因此日志条件通过。第一轮严格 verifier 仍因拓扑采样空档和单次 health 超时返回失败。
- 在 `2026-12-18T06:42:58.065Z`，bridge health 探测一次超过 900ms。异常样本中的 agent/bridge/engine PID、父子关系、bridge listener 端口、engine ready 状态和 token 均与前后样本一致，后续探测成功。另有 60 次 250ms 间隔的只读探测全部成功，p95 约 2.5ms。health 异常和后续探测均保留在 `verification/bridge-health-probe-2026-12-18.json`。
- 用户要求停止后，第二轮观察运行约 12 分 39 秒、150 个样本，无拓扑、health、日志轮转或目标日志异常，随后 watcher 与隔离 engine/agent 已停止。此短窗口不用于 24 小时判定，也没有与第一轮拼接。
- 逐项审计见 `verification/reliability-audit-final-2026-12-18.json`，旧验收快照见 `verification/reliability-acceptance-2026-12-17.json`。本机浏览器 criterion 2 通过；公网在降低至 4K30、3Mbps 上限后通过短测，原 4K60/8Mbps 仍有停帧。日志扫描 criterion 3 通过，criterion 1 有强正向但未形成无间断 24 小时 topology 样本。整体 reliability acceptance 不标通过。Safari、Windows 无硬解、M6 AV1 硬件编码和真实 4K HEVC/AV1 仍未验证。

### 后续工作补齐（2026-12-20）

- 公网 TURN 已能在本机缓解配置 4K30、3Mbps 上限下通过短测，两轮各 19 个样本零停帧。原 4K60/8Mbps 与公网长期质量仍未通过。原 24 小时 topology 连续样本仍少 0.304 秒并有监控空档，按用户此前要求不重跑，整体严格可靠性验收仍未通过。
- 历史 `342ms` 尖峰未复现，根因仍未知。viewer trace 新增宿主帧间隔、capture timestamp 帧间隔、bridge RTP 写入耗时、engine sender queue、ACK RTT、oldest frame 与 target bitrate，供后续复现时分段定位；旧上游 `captureMs`、`encodeMs`、单向 `networkMs`、`latencyMs` 仍不可得。
- 本机 `.local/bin/desk` 已安装；LaunchAgent 重启、实际 engine 退出后同端口恢复、4K 截屏和 Accessibility 指针输入均已复测通过。生产 Relay 已更新，`/api/health` 与 `/__rtc/viewer` 返回 HTTP 200；本机保留 4K30、3Mbps 上限的缓解配置，原 4K60 配置的停帧尚未解决。
- Safari、Windows 无硬解、真实 H.265 engine 控制闭环、M6 AV1 硬件编码及真实 HEVC/AV1 桌面链路仍待完成。
