# Desk Viewer 工具与只读权限核查

日期：2026-12-23（Asia/Shanghai）

## 核查结论

Desk 的 Go viewer 历史版本已有键鼠输入、剪贴板粘贴、全屏快捷键、trace 下载和重连入口。历史记录没有显示完整的 watch/control 工具栏曾经存在于 Desk viewer 中，因此无法据此认定它是在近期变更里被删除。交接所指的完整 toolbar、watch scope、stats、快捷键、缩放、截图和剪贴板面板曾在 2026-12-23 的分支验证所用 screen-relay viewer 中。该验证版本不代表 Desk 发布包会附带 screen-relay；Desk bridge 使用独立的 RTC 页面，之前没有把这些入口迁移过来。

## 当前补齐

- `view=watch`、`readonly=1` 和旧 viewer 风格的 `scope=watch` 都打开只读会话。普通页面保留自动申请控制权，也可以在连接面板中释放或重新获取。
- bridge 对只读会话拒绝控制申请，并在没有有效控制租约时拒绝剪贴板读写。浏览器端只读状态也会禁用快捷键和剪贴板操作。
- 工具栏提供全屏、适应窗口/原始尺寸/锐利像素、常用远程快捷键、截图、剪贴板同步、连接诊断、统计固定、trace 下载和重连。
- 连接诊断显示实际协商 codec、浏览器 decoder、宿主 encoder/hardware state、分辨率/FPS、ICE candidate pair、RTT、engine queue/ACK 与目标码率。trace 和复制诊断均带入请求 codec、协商 codec、host lane 和只读/控制状态。
- 修正上游可能把软件 lane 标为 `hardware_active` 的状态矛盾。`hardware=false` 且上游 state 为 `hardware_active` 时，bridge 归一为 `software_active`。

## 能力边界

- Desk 当前 RTC bridge 协商视频与输入、事件、剪贴板 DataChannel，没有协商 audio track。上游 viewer 的音频输出、麦克风和后台音频控件因此没有移植。
- M2 没有 AV1 硬件编码。显式允许软件 AV1 的隔离实测使用 `libsvtav1`，15 秒没有解码帧，engine 日志出现 `Viewer capture or flow failed`。默认配置过滤软件 AV1。状态修正让 UI 如实标明软件编码，但不表示该设备上的 AV1 播放已可用。
- 真实 HEVC 浏览器验证使用 3840×2160、约 20fps、loopback `host->host`。这不是 4K60/8Mbps、公网、Safari、Windows 或长时间验收。

## 验证证据

- Chrome 156 通过真实 HEVC engine 测试默认 URL（没有 `codec` 参数），自动协商 `hevc`，解码 `3840×2160`，约 `19.9fps`。host lane 为 VideoToolbox hardware active，trace 为 `host->host`，该短窗口 stale/stalled 均为零。
- 只读 viewer 收到 121 帧；bridge 控制申请返回 HTTP 403，快捷键和剪贴板按钮均禁用。普通 viewer 的获取/释放控制、视频帧、缩放模式、截图下载、统计固定、trace 下载及重连均通过浏览器实测。
- 最终 release bridge 对旧格式 `#scope=watch` hash 链接也完成实测，收到 118 帧，控制申请仍返回 HTTP 403。
- `pnpm typecheck`、`pnpm test`（agent 75 项、relay 4 项）、`go vet ./...`、`go test -race ./...`、`pnpm bundle`、`pnpm test:package`、`openspec validate --all --no-interactive` 均通过。
- 历史快照：当时的 `scripts/install-cli.sh` 在独立临时 prefix 安装通过，生成的 `screen-relay` launcher 报告 source `ac44b34`，`up --help` 含 `--codec`。后续恢复外部 screen-relay 安装方式后，此结果不再描述当前 Desk 发布包。
- browser/engine/bridge 测试均使用独立 `/tmp` 路径和端口。没有停止或重启用户已有的 desk 常驻服务，也没有读取、修改或执行用户本地 screen-relay fork。
