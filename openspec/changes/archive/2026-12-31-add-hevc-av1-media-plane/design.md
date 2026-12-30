## Context

产品是 fde2e desk：设备注册 + 自托管 relay + 浏览器控制台 + agent 可编程控制。
媒体面来自上游 screen-relay 引擎（C++，NSL1 协议，原先仅 H.264）。

## Goals

- 让 4K60 在 Apple 宿主上走硬件编码（HEVC），而不是回落到 x264。
- 建立可扩展的 codec 维度，为 AV1 与原生客户端留出路径。
- 允许多个观看端以不同 codec 同时接入，而不是全站统一一种编码。

## Non-Goals

- 不实现自有 WebRTC 栈或自研 QUIC 传输。
- 不在 macOS 上依赖 AV1 硬件编码（VideoToolbox 只提供解码）。

## Decisions

### D1 codec 是每路观看会话的选择，不是全局默认

观看端在 `/stream?codec=hevc` 上声明自己要解什么；宿主按需为每种 codec 起一条编码 lane。
这样“新观看端只能解 H.264、老观看端已开 AV1”可以共存，代价是宿主同时占用多份编码资源。

### D2 不改 NSL1 线格式

type 1 的 flags 仍是“关键帧 = 1”的精确值（不是位掩码），加 codec 字段会破坏老 viewer。
改为 viewer 从码流参数集反推 codec：H.264 找 SPS(7)，HEVC 找 VPS(32)/SPS(33)，
据此生成 `avc1.*` 或 `hvc1.*` 并本地解析 profile_tier_level。协议零变更。

### D3 度量门槛写入验收

4K 高熵内容下吞吐 ≥ 60 fps、p95 单帧 ≤ 16.6 ms 才允许该 codec 在该宿主启用。
实测：HEVC 硬编 77.5 fps、H.264 硬编 29.1 fps，这是 HEVC 成为首选的直接原因。

### D4 传输保留自研桥（详见 ADR-8）

不用引擎内置 WebRTC，也不引入 libdatachannel：重编引擎会丢掉官方二进制里的 RTC，
而 pion 已自带 H.265 payloader，codec 选择权留在我们这边。

### D5 多 lane：一个 codec 一条采集 + 编码

`VideoLane` 持有自己的 `CaptureEncoder`、generation、序号与流控驱动。
不同 lane 的观看端互不影响：一路卡住不会拖慢另一路，各自等自己的 IDR。
已知代价：每条 lane 各自开一路采集，4K 双路的采集开销翻倍；
后续若要优化，应改为“单采集 + 多编码器”扇出。

### D6 AV1 先走 libav，硬件编码等 Apple

VideoToolbox 没有 AV1 编码器（SDK 只有 `kCMVideoCodecType_AV1` 与解码能力），
FFmpeg 也没有 `av1_videotoolbox`。因此 AV1 lane 用 `libsvtav1`，并补了
NV12→YUV420P 转换、EOS drain 与延迟容忍探测。M1 上 4K 软件编码约 10 秒/帧，
仅作代码路径验证；M6 到位后再决定是否接入新的硬件编码 API。

## Risks / Trade-offs

- 上游演进快：以 pin commit + 最小补丁维护，优先上游化。
- 浏览器 HEVC 支持不均：以 `isConfigSupported` 探测，不支持时明确报错（自动改连 h264 lane 待做）。
- 多 lane 资源：4K 双路采集与编码会争抢 GPU/带宽，需要按机器能力限制 lane 数量（当前上限 4）。

## Migration Plan

1. 引擎先支持 HEVC 与多 lane，默认单路 h264，行为不变。
2. 需要时用 `--codec h264 --codec hevc` 开启双路，viewer 按能力选择。
3. AV1 lane 在硬件可用前不默认启用。

## Open Questions

- 是否把 codec 暴露给用户（自动 / 强制 H.264）？
- 共享采集扇出（单采集多编码）何时做：4K 双路采集开销是否已成为瓶颈？
- RTC 链路的 H.265 payloader（desk-rtc / pion）何时接上，与 WS 链路是否共用同一 lane？
