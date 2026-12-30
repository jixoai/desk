# Tasks

## 1. 基线与决策固化

- [x] 1.1 复现上游引擎本地构建（macOS 依赖齐全，make 通过，产物可运行）
- [x] 1.2 记录 fork 税：重编引擎会丢官方二进制内的 RTC，除非自编 libdatachannel（见 ADR-8）
- [x] 1.3 在 docs/architecture-v2.md 固化 ADR-7 / ADR-8

## 2. 协议：codec 选择

- [x] 2.1 codec 标识定为 h264 / hevc / av1，通过 `/stream?codec=` 表达
- [x] 2.2 不改线格式：type 1 的 flags 仍是“关键帧 = 1”的精确值，老 viewer 不受影响
- [x] 2.3 viewer 从码流参数集反推 codec（H.264 SPS=7 / HEVC VPS=32、SPS=33），无需服务端字段
- [x] 2.4 协议兼容测试：新宿主 + 老 viewer、老宿主 + 新 viewer 双向降级（已人工验证前者）

## 3. 引擎：HEVC 编码（已完成，M1 实测）

- [x] 3.1 VideoEncoder / EncoderConfig 增加 codec 维度与 `codec()` 查询
- [x] 3.2 vt_encoder.mm 支持 HEVC：`kCMVideoCodecType_HEVC`、`kVTProfileLevel_HEVC_Main_AutoLevel`、`CMVideoFormatDescriptionGetHEVCParameterSetAtIndex`
- [x] 3.3 探测与关键帧校验按 codec 解析 NAL（HEVC 为 2 字节头：VPS/SPS/PPS 32/33/34，IDR 19/20）
- [x] 3.4 profile_level_id 仅对 H.264 提取，避免把 HEVC SPS 当 avcC
- [x] 3.5 4K 实测：同内容 HEVC 关键帧 135 KB / 30 帧平均 21.5 KB，H.264 为 231 KB / 20.3 KB

## 4. 引擎：多 codec 并发 lane（已完成，本轮核心）

- [x] 4.1 `VideoLane` = 一路 `CaptureEncoder` + 独立 generation / 序号 / 流控驱动
- [x] 4.2 StreamHub 持有 lane 数组；订阅者按请求 codec 绑定 lane，帧、光标、流控均按 lane 路由
- [x] 4.3 `--codec` 可重复（最多 4 路），每路独立采集与编码，硬件同时工作
- [x] 4.4 双路实测：`--codec h264 --codec hevc` 两路各自独立出帧（4K，6 秒各 33 帧并发）
- [x] 4.5 评估共享采集扇出：**结论是不做**。指标显示 capture_ms ≈ 0.003、convert_ms ≈ 0，瓶颈完全在 encode（4K 单帧 34 ms），合并采集省不到东西
- [x] 4.6 每 lane 指标上报：/capabilities 的 `lanes` 数组给出 codec、编码器、硬件标志、状态与 capture/convert/encode 均耗时
- [x] 4.7 多 lane 按并发数切分宏块预算并自动缩放（2 路 4K → 2880x1620），否则两路硬编互相拖垮后会双双降到软件
- [x] 4.8 libx265 软回退改 ultrafast + zerolatency + rc-lookahead=0，修掉“encoder dropped frame”连败

## 5. 观看端：解码与降级

- [x] 5.1 `videoCodecString(bytes)` 输出 `avc1.*` / `hvc1.*`，HEVC 走 BitReader 解析 profile_tier_level
- [x] 5.2 configure 前 `isConfigSupported` 探测，不支持时给出明确错误
- [x] 5.3 不支持时的自动降级：解码器探测/配置/解码失败时自动改连 `codec=h264` 的 lane，保留其余参数与鉴权，仅降级一次
- [ ] 5.4 Safari / Chrome(macOS) / Chrome(Windows 无硬解) 三组实测记录

## 6. 传输：保留自研桥，承载 H.265

- [x] 6.1 desk-rtc 抽象 payloader 选择：按协商 codec 注册 H264/H265 并使用对应 payloader
- [x] 6.2 验证引擎重编后 RTC 不受影响（重编引擎仍能 WebRTC 出画面；证据见 `docs/verification/desk-recompiled-engine-rtc-2026-12-18.json`）
- [x] 6.3 记录不引入 libdatachannel 的决策与触发重议条件（ADR-8）
- [ ] 6.4 回归：输入、剪贴板、光标、ACK 与码率控制在 H.265 链路下正常

## 7. AV1

- [x] 7.1 macOS 无 AV1 编码器：VideoToolbox 只有解码，FFmpeg 也无 `av1_videotoolbox`
- [x] 7.2 AV1 lane 走 libav `libsvtav1`，新增 NV12→YUV420P 转换、EOS drain、延迟容忍探测
- [x] 7.3 VT 路径显式拒绝 AV1，避免落到 H.264 分支
- [ ] 7.4 M1 上 4K 软件编码约 10 秒/帧，无法做播放验证；待 M6 硬件编码实测
- [ ] 7.5 M6 到位后决定是否仍走 libsvtav1，或接入新的硬件编码 API

## 8. 验证与交付

- [x] 8.1 引擎单元测试通过（make test，含新增 codec 用例）
- [x] 8.2 viewer/协议单元测试通过（353 项，含 H.264/HEVC codec string 用例）
- [x] 8.3 openspec validate 通过
- [x] 8.4 端到端走查：desk 服务以硬件 HEVC lane 启动（3840×2160@60，`hardware_active`）
- [ ] 8.4b 发布包内置 fork（阻塞：fork 的包名仍是 screen-relay、版本同为 0.2.0，与上游无法区分；需改名为 @fde2e/screen-relay 并发布后，在 desk 依赖里指向它）
- [ ] 8.4c 浏览器侧实画面确认（需在支持 HEVC 硬解的浏览器里走一次完整控制）
- [x] 8.5 更新 docs/troubleshooting.md 与发布说明（排障说明和 docs/release-notes/2026-12-16.md 已更新）

## 9. 2026-12-20 起的 PR #39 运行基线、监测与 reviewer 修补

- [x] 9.1 确认 npm 上游 0.2.0 与 M2 编码器能力，记录 H.264/HEVC 基准及 AV1 硬编缺失
- [x] 9.2 修复旧引擎硬编状态展示；强制软件 codec 不再误标为硬编
- [x] 9.3 公网 H.264 4K20 VideoToolbox 短测零停帧，macOS Chrome 同包 trace 通过
- [x] 9.4 严格长测从首样本计时，支持单调时钟覆盖、日志增量/轮转扫描与输出凭据脱敏；硬件连续性纳入最终判定（head `71a5df2` 后修补）
- [x] 9.5 浏览器验收脚本可用 `DESK_PACKAGE_TARBALL` 生成与 tarball 匹配的 `packageSha256`（public-rtc / webdriver-rtc）
- [ ] 9.6 新完整 24 小时 topology/health/log 窗口通过（历史窗口未通过，当前无有效运行中窗口）
- [ ] 9.7 Safari 和 Windows Chrome 软件解码实测通过
- [ ] 9.8 原 4K60/8Mbps profile 稳定，且无不期望的软件编码回退
