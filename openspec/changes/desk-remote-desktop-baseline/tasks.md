# desk-remote-desktop-baseline — Tasks

## 1. 收敛与实现

- [x] 1.1 从 `codex/desk-handoff-media-acceptance`（PR #39）筛出远程桌面基本能力代码，剥离引擎 fork/HEVC/AV1 与个人环境证据
- [x] 1.2 viewer 工具栏/只读模式/连接诊断/统计/trace/截图/剪贴板/重连回归（`viewer-trace.test.mjs` + bridge 测试）
- [x] 1.3 Go bridge 桌面音频（Opus send-only 轨、能力门控、type 8→RTP、跳过 PCM、type 10 转发、重连时间戳单调）
- [x] 1.4 engine 客户端查询顺序 `view/take/clipboard/audio/codec`、旧引擎 400 降级重试、能力解析兼容 `audio`/`audio_info`/单路编码器
- [x] 1.5 agent service 安装持久化 `SCREEN_RELAY_BIN`/FPS/ENCODER/BITRATE/DESK_CODEC/TURN 等环境
- [x] 1.6 relay viewer `/__auth` 保留 `viewer`/`codec`/`view=watch` 参数；文档明确只读不是权限边界

## 2. 验证

- [x] 2.1 `go test ./internal/bridge ./internal/engine ./internal/nsli ./cmd/desk-rtc` 通过
- [x] 2.2 `go test -race ./internal/bridge ./internal/engine` 通过
- [x] 2.3 `node --test packages/agent/test/*.test.mjs packages/relay/test/*.test.mjs` 通过
- [x] 2.4 Chrome 真实 desk-rtc 端到端：H.264 视频 + Opus 音频解码 + 静音切换 + 输入/剪贴板/光标 + 重连后音频恢复（`docs/verification/desk-rtc-audio-2026-12-31/`）
- [x] 2.5 `openspec validate desk-remote-desktop-baseline --strict` 通过

## 3. 后续（不在本 change）

- [ ] 3.1 只读 scope 在 relay ticket/cookie 中强制绑定
- [ ] 3.2 麦克风回传（NSL1 type 9 / track mask 11）
- [ ] 3.3 HEVC/AV1 真实引擎链路与 24 小时长测 → 继续在 `add-hevc-av1-media-plane`
