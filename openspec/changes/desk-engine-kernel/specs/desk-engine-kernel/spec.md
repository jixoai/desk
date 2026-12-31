# desk-engine-kernel — 规格增量

## ADDED Requirements

### Requirement: desk 自有引擎内核随发布包分发

仓库 SHALL 在 `engine/` 携带 desk 自有的采集/编码内核源码（来自 `jixoai/screen-relay` 的 `fork/hevc-lanes`，Apache-2.0）与 viewer/protocol 源，保留 `LICENSE`、`LICENSES/` 与 `THIRD-PARTY-NOTICES.md`，并在 `engine/NOTICE.md` 记录来源与本地改动。内核 SHALL 支持 `--version` 并输出编译期版本；宿主平台的 `relay-engine` 与 `viewer/` SHALL 被打入 `release/bin/<platform>-<arch>/`。agent MUST NOT 依赖或调用外部 `screen-relay` CLI、`SCREEN_RELAY_BIN` 或 `~/.local/state/screen-relay` 会话目录。

#### Scenario: 发布包携带内核

- **WHEN** 在已安装 C++ 工具链与 pkg-config 依赖的宿主上运行 `pnpm bundle`
- **THEN** `release/bin/<platform>-<arch>/relay-engine` 与 `viewer/{index.html,viewer.js}` 存在，且 `relay-engine --version` 输出包版本

#### Scenario: 缺少内核时 agent 明确失败

- **WHEN** 非 macOS 宿主上发布包没有 `relay-engine`
- **THEN** agent 报错「未找到 relay-engine 内核」并保持 CU 服务可用，而不是静默回退外部 CLI

### Requirement: macOS 由 desk-engine.app 持有 TCC 权限

macOS SHALL 提供 `desk-engine.app`（bundle id `dev.fde2e.engine`，`LSUIElement`），其稳定主可执行文件 `Contents/MacOS/desk-engine` 作为 TCC 责任进程，spawn `Contents/MacOS/relay-engine-<ver>` 并在 0600 Unix socket 上响应 `status/permissions/request/ensure/stop`。launcher SHALL 每秒写 `engine-status.json` 与 `engine-permissions.json` 到状态目录；权限只按 `dev.fde2e.engine` 记录与重置，fde2e desk.app 的探针 SHALL 读该快照而不是自身 TCC 探针。

#### Scenario: 通过 LaunchServices 启动归属引擎壳

- **WHEN** agent 用 `open -g -n -a desk-engine.app --args --socket …` 启动 launcher
- **THEN** tccd 的 `AUTHREQ_SUBJECT` 为 `dev.fde2e.engine`，且 relay-engine 子进程的责任进程为同一 bundle

#### Scenario: 权限未授予时不假装就绪

- **WHEN** `engine-permissions.json` 中 `screenRecording` 或 `accessibility` 为 false
- **THEN** 原生应用显示待授权，请求授权/打开面板/在访达中显示都指向 desk-engine.app

### Requirement: agent 直接管理引擎生命周期

agent SHALL 通过 `engine-control.ts` 与 desk-engine.app 控制口通信（macOS）或直接 spawn 内置 `relay-engine`（其它平台）；每次启动轮换 64 位十六进制 token（0600）并传给内核 `--token-file`；引擎就绪判定以 `/capabilities` 可访问为准；失败时保持 agent 与 CU 服务常驻并按退避重试；`kernelInfo.engine` 来自控制口或内核 `--version`。

#### Scenario: 引擎重启不换端口

- **WHEN** 引擎崩溃而后在同一端口重新 ensure
- **THEN** token 轮换、桥继续读取新 token，隧道与桥无需重建

#### Scenario: 同端口恢复使用新的 fps/尺寸

- **WHEN** 引擎报告启动超时或桌面尺寸变化
- **THEN** 恢复流程按 30 fps 和/或新尺寸在同一端口重试，最多 3 次
