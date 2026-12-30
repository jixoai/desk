# Desk 远程桌面基本能力补齐（desk-remote-desktop-baseline）

## Why

Desk 的远程桌面基本能力（真实画面、键鼠输入、剪贴板、光标、重连与桌面音频）此前分散在多个未归档的验收分支里：`packages/relay`/`packages/agent` 只有基础视频与输入，Go `desk-rtc` 桥不传音频，viewer 缺只读模式与完整工具栏/诊断，service 安装也不保存编码/帧率/码率/外部 CLI 路径。用户要求先把远程桌面基本功能落定，再做 SSH/多会话与 Computer Use。

本 change 把已验证可工作的部分收敛到 `main`，不包含引擎 fork、HEVC/AV1 真实链路、Windows/Safari 实机或 24 小时长测结论（这些留在 `add-hevc-av1-media-plane`）。

## What Changes

- Go `desk-rtc` 桥：
  - viewer 工具栏补齐只读观看、缩放、快捷键、截图、剪贴板、连接诊断、统计、重连；`view=watch`/`readonly=1`/`#scope=watch` 为只读会话模式（文档明确其不是 relay 权限边界）。
  - 诊断数据补齐 host/bridge/browser 帧率、codepoint、ICE 路径、RTT、jitter、decode、engine queue/ACK、目标码率与码率面板。
  - 桌面音频：桥按 engine 能力（`audio`/`audio_info.output`）决定是否附加 Opus send-only 轨，NSL1 type 8 直接转 RTP（48 kHz）；type 10 经 events 通道转发。
  - engine 客户端：`/stream` 查询按引擎要求排序 `view=1,take=1,clipboard=1,audio=1,codec=`；旧引擎 400 时自动去掉 `audio`/默认 `codec` 重试；能力读取兼容 `audio`/`audio_info` 与单路编码器。
  - 协议包 `nsli` 增加 type 8/10/11 常量、`ParseAudio` 与 PCM flag。
- viewer：只读模式、audio 元素与静音开关、音频统计/诊断、重连保持音频轨。
- agent：service 安装持久化 `SCREEN_RELAY_BIN`、`SCREEN_RELAY_FPS/ENCODER/BITRATE_*`、`DESK_CODEC` 等环境；文档同步。
- relay：viewer `/__auth` 跳转保留 `viewer`/`codec`/`view=watch` 参数；ticket 仍只绑定设备（边界如实记录）。
- 测试与证据：Go bridge/engine/nsli 音频与解码断言、Chrome 真实 desk-rtc 音频端到端（`docs/verification/desk-rtc-audio-2026-12-31/`）、viewer/relay JS 回归。

## Capabilities

### New Capabilities

- `desk-remote-desktop`：RTC viewer 基本控制、诊断、只读模式与桌面音频行为。

### Modified Capabilities

无。远程输入所有权与断线重连规格（`device-connections`、`reconnect-control`）保持不变；HEVC/AV1 媒体面仍归 `add-hevc-av1-media-plane`。

## Impact

- 影响代码：`go/internal/bridge`、`go/internal/engine`、`go/internal/nsli`、`packages/agent/src/service.ts`、`packages/relay/src/viewer.ts`、`docs/rtc-bridge.md`。
- 不包含：引擎 fork/多 lane/HEVC/AV1、真实 24 小时长测、Safari/Windows 实机、只读 scope 的 ticket/cookie 强制绑定（作为后续）。
