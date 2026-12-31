# 修复 viewer H.264 降级 415 循环（fix-viewer-codec-fallback）

## Why

独立复核发现：`viewer.html` 的 H.264 降级在 `hostCodecInfo` 尚未加载时（`null`）也会触发，随后令牌式固定 `codec=h264&strictCodec=1`。如果宿主没有 H.264 lane（单 HEVC 引擎或策略过滤），桥返回 415，`codecFallbackReason` 不清除，页面陷入永久重试直到刷新。`strictCodec=1` 与缺省 `codec=auto` 组合在桥端也恒 415。另有两处主分支文档/脚本偏差：`docs/rtc-bridge.md` 音频门控描述落后，`scripts/install-cli.sh` 仍要求 Node >= 20 而包要求 >= 22。

## What Changes

- viewer：只在 `hostCodecInfo.codecs` 明确包含 `h264` 时进入降级；收到 415 时清除降级标记并回退原 codec 重试一次；`strictCodec` 仅在显式 codec 参数且 fallback 时发送。
- bridge：`strictCodec=1` 只在 `requested != auto` 时生效（缺省或 auto 不触发严格不匹配 415）。
- 文档：`docs/rtc-bridge.md` 增加 `audioAvailable()` 能力门控与旧引擎 400 降级重试说明。
- `scripts/install-cli.sh`：Node 版本下限对齐 `engines >= 22`。

## Capabilities

### Modified Capabilities

- `desk-remote-desktop`：补充 codec 降级不循环、严格 codec 语义约束。

## Impact

- 影响代码：`go/internal/bridge/viewer.html`、`go/internal/bridge/bridge.go`、测试与文档、`scripts/install-cli.sh`。
