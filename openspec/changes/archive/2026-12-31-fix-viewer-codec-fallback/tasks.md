# fix-viewer-codec-fallback — Tasks

- [x] 1.1 viewer 降级仅在 hostCodecInfo 明确含 h264 时触发；415 清 fallback 并重试原 codec 一次
- [x] 1.2 bridge strictCodec 仅在显式 codec 时生效；补测试
- [x] 1.3 docs/rtc-bridge.md 补 audioAvailable 门控与 400 降级；install-cli Node 下限对齐 >=22
- [x] 1.4 go test / node --test / openspec validate --changes --strict 通过
