# 脱离 screen-relay：desk 自有引擎内核与 desk-engine.app（desk-engine-kernel）

## Why

desk 的屏幕采集与编码一直依赖外部的 screen-relay npm CLI 与它的 supervisor/session.json 模型（`SCREEN_RELAY_BIN` / `~/.local/state/screen-relay` / `~/.local/share/screen-relay/engine/<ver>/relay-engine`）。
后果有三：
1. 用户机器需要先 `npm i -g screen-relay`、再编译/下载引擎，安装不是开箱即用；引擎版本和补丁也由外部仓库决定（HEVC/AV1 多 lane 只在本地 fork 上，未发布）。
2. supervisor 与 agent 两套生命周期互相覆盖，引擎失败/重启语义散落在 CLI 与 agent 两边；日志排查得同时看 supervisor.log / engine.log / agent.log。
3. macOS TCC 权限归因到**责任进程**：现在权限挂在 fde2e desk.app（或更糟：终端/node）名下。授权后想换引擎/升级，得重启整个应用；而应用层与权限层其实应该解耦。

因此把 screen-relay 的 `fork/hevc-lanes`（v0.2.0 上游 Apache-2.0 + HEVC/AV1 多 lane + viewer 改造）作为**desk 自有内核**移植进仓（`engine/`），并新增 `desk-engine.app` 作为持有 TCC 权限的稳定 launcher，agent 通过它的控制口管理引擎。

## What Changes

- 新增 `engine/`：vendor screen-relay fork 的 C++ 采集/编码内核（`src/engine`）、viewer 源（`viewer`）与协议（`src/protocol`），保留 Apache-2.0 许可与第三方声明；仅做最小改动：`--version` 输出编译期版本、Makefile `ENGINE_VERSION`、viewer 标题改为 `fde2e desk`。来源与基线提交记录在 `engine/NOTICE.md`。
- 新增 `apps/desk-engine/`（bundle id `dev.fde2e.engine`，LSUIElement）：
  - `Contents/MacOS/desk-engine` 稳定 launcher（Objective-C/AppKit）：作为 LaunchServices 启动的 .app 运行，让屏幕录制/辅助功能归因到 `dev.fde2e.engine`；spawn `Contents/MacOS/relay-engine-<ver>`；在 0600 Unix socket 提供 `status/permissions/request/ensure/stop`；每秒写 `engine-status.json` 与 `engine-permissions.json`；
  - 版本化内核文件名 `relay-engine-<ver>`（避免嵌套 `.app` 子目录被 codesign 视为 bundle）；
  - `desk-engine.entitlements`：`com.apple.security.cs.disable-library-validation`（加载 Homebrew 独立签名的 ffmpeg/libwebsockets/opus/x264 依赖必需）；
  - `scripts/build.sh`、`scripts/build-viewer.mjs`、`scripts/install-engine-app.sh`。
- `apps/fde2e-desk`：权限探针改读 desk-engine.app 上报的 `engine-permissions.json`（权限不属于 fde2e desk.app）；请求授权/重置/在访达中显示都指向 desk-engine.app；文案改为 desk-engine。
- agent：删除 `screen-relay.ts` 与对外部 CLI 的依赖。macOS 走 `engine-control.ts` 控制口（状态/ensure/stop/权限），其它平台直接 spawn 发布包内置的 `relay-engine`（无 supervisor、无 session.json）；token 由 launcher/agent 生成（64 hex，0600）并在每次重启轮换；`kernelInfo` 的 engine 版本来自控制口或内核 `--version`；`doctor` 报告 desk-engine.app 与权限快照；`service install` 持久化新的 `DESK_ENGINE_*` 环境变量。
- 发布/构建：`scripts/build-engine.mjs` 编译宿主平台的 relay-engine + viewer 并放进 `release/bin/<platform>-<arch>/`；`pnpm bundle` 产出含内核的发布包；`scripts/install-cli.sh` 不再安装 screen-relay CLI，只检查 desk-engine.app；`test-package.mjs` 增加内核冒烟；CI 新增 `engine` job（ubuntu+macos 编译与单测、macOS 打包 desk-engine.app 并冒烟）；`release.yml` 的 `mac-app` job 构建 desk-engine.app，`sign-notarize-app.sh` 同时深签并公证两个 .app 及其 zip/dmg。
- 文档：README / agent README / 原生应用 README 更新为自有内核 + desk-engine.app 口径；spec 新增 `desk-engine-kernel`。

## Capabilities

### New Capabilities

- `desk-engine-kernel`：desk 自有采集/编码内核的构建、许可与携带方式，agent 直接管理内核生命周期（无 screen-relay CLI 依赖），以及 macOS `desk-engine.app` 作为 TCC 责任进程的控制口与权限快照约定。

## Impact

- 影响：`engine/`、`apps/desk-engine/`、`apps/fde2e-desk`、`packages/agent`、`scripts/bundle-release.mjs` / `build-engine.mjs` / `install-cli.sh` / `test-package.mjs`、`.github/workflows/ci.yml` / `release.yml`、README 三处。
- 不改变：relay 与隧道协议、WebRTC 桥（desk-rtc）、CU 服务、NSL1 协议。
- 兼容性：Alpha 阶段零兼容——`SCREEN_RELAY_BIN` 与 `~/.local/state/screen-relay` 不再被读取；发布包在缺少 C++ 工具链的宿主上可跳过内核编译（仅影响该平台本地发布包，CI 平台 job 均编译）。
