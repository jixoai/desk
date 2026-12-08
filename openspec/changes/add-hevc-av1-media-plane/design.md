## Context

产品是 fde2e desk：设备注册 + 自托管 relay + 浏览器控制台 + agent 可编程控制。
媒体面来自上游 screen-relay 引擎（C++，NSL1 协议，当前仅 H.264）。

## Goals

- 让 4K60 在 Apple 宿主上走硬件编码（HEVC），而不是回落到 x264。
- 建立可扩展的 codec 维度，为 AV1 与原生客户端留出路径。
- 删除重复实现的媒体组件，降低维护面。

## Non-Goals

- 不实现自有 WebRTC 栈或自研 QUIC 传输。
- 不在 macOS 上启用 AV1 编码（无编码器）。
- 不改变控制面（relay、注册、控制台）的职责边界。

## Decisions

### D1 codec 作为协商维度，而非全局默认

会话建立时求交：宿主可编码集合 ∩ 客户端可解码集合。优先级 hevc > av1 > h264，
但受平台约束（macOS 无 AV1 编码）。这样既满足 Apple 优先 HEVC，又不会在
Windows 无硬解浏览器上强行开 HEVC。

### D2 参数集随协议下发

viewer 需要 hvc1.* 的完整参数（VPS/SPS/PPS）才能构建 VideoDecoder 配置。
引擎在 ready 消息中下发参数集字节，viewer 本地拼装 codec string，避免各自解析分叉。

### D3 度量门槛写入验收

以 4K 高熵内容为基准：吞吐 ≥ 60 fps、p95 单帧 ≤ 16.6 ms 才允许该 codec 在该宿主启用；
不达标自动降级，不允许"看起来能开"就开。

### D4 传输跟随上游

使用引擎内置 WebRTC（STUN/TURN、grant、WS 回落），删除 desk-rtc。
H.265 使用 libdatachannel 的 H265NalUnit 打包；Go 侧如仍需桥接，用 pion H265Payloader。

## Risks / Trade-offs

- 上游演进快：以 pin commit + 最小补丁维护，优先上游化。
- 浏览器 HEVC 支持不均：以能力探测 + 降级链兜底，并在 UI 标注当前 codec。
- 协议兼容：老客户端缺省 h264，保证不断线。

## Migration Plan

1. 协议与引擎并行支持新旧两条路径。
2. 新链路验证通过后，默认切到内置 WebRTC + HEVC。
3. 观察一个版本周期，删除 desk-rtc 与旧回退分支。

## Open Questions

- 是否需要把 codec 选择暴露给用户（自动 / 强制 H.264）？
- 多观看者场景下不同客户端能力不同，是否允许按 viewer 分别协商？
