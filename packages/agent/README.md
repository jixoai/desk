> 内部包（workspace）：**不单独发布到 npm**。对外只发布 `@jixo/devices`（见仓库根 README 的 `pnpm bundle`）。

# @gaubee/devices

Gaubee Devices 的设备端 CLI（bin：`devices`）。负责三件事：用一次性注册码把本机注册到 relay、维持到 relay 的反向 WSS 隧道、把 screen-relay engine 以「带 token 的回环客户端」方式接上。

> 当前随仓库分发，未发布到公共 npm registry。完整产品说明见[仓库根 README](../../README.md)。

## 安装

需要 Node.js ≥ 22，以及 screen-relay（提供 engine）。

```bash
pnpm install
pnpm --filter @gaubee/devices build
npm link ./packages/agent        # 之后可直接用 devices；或 node packages/agent/dist/cli.js

npm i -g screen-relay            # engine；也可用 SCREEN_RELAY_BIN 指向已有可执行文件
```

## 最小示例

```bash
devices enroll https://devices.gaubee.com --code ABCDE-FGHJK
devices up -d
devices status

# macOS 首次使用：检查依赖与屏幕录制/辅助功能权限
devices doctor
```

## 命令

| 命令 | 说明 |
| --- | --- |
| `enroll <serverUrl> --code <CODE> [--name NAME]` | 注册本机，写入 `~/.config/gaubee-devices/config.json`（0600） |
| `up [-d] [--port 8080]` | 确保 engine 在 `127.0.0.1:<port>` 就绪并连接 relay；默认前台 |
| `down` | 停止后台 agent 与 screen-relay 会话 |
| `status [--json]` | 注册信息、后台进程、engine 会话、relay 可达性 |
| `lan [--port 8080] [--proxy-port 8081] [--bind 0.0.0.0] [--json]` | 局域网直连（engine 仍只绑回环，另起局域网代理） |
| `doctor [--json] [--open]` | 自检依赖、macOS 权限、engine 会话、relay 连通性 |
| `service install`、`uninstall`、`status` | macOS LaunchAgent / Linux systemd user unit |
| `logs [-n 80]` | 后台日志尾部 |
| `version` | 版本号 |

## 文件位置

| 路径 | 内容 |
| --- | --- |
| `~/.config/gaubee-devices/config.json` | `serverUrl`、`deviceId`、`slug`、`token`、`viewerHost`、`name`（0600） |
| `~/.local/state/gaubee-devices/agent.pid` | 后台 agent pid |
| `~/.local/state/gaubee-devices/agent.log` | 后台日志 |
| `~/.local/state/gaubee-devices/lan.key` | `devices lan` 的访问密钥（0600） |

`XDG_CONFIG_HOME` / `XDG_STATE_HOME` 可改写上述根目录。

## 环境变量

| 变量 | 说明 |
| --- | --- |
| `SCREEN_RELAY_BIN` | 显式指定 screen-relay 可执行文件；否则依次尝试本包依赖、`PATH` |
| `DEVICES_DEBUG` | 设为任意值时输出 debug 日志（隧道帧、stream 生命周期） |
| `XDG_CONFIG_HOME` / `XDG_STATE_HOME` | 配置 / 运行态目录 |

## 注意

- engine 只绑 `127.0.0.1`，不要用 `--bind 0.0.0.0` 或 `--public` 直接暴露；局域网访问用 `devices lan`。
- macOS 需给「启动 devices 的 App」授予屏幕与系统音频录制、辅助功能权限，否则 engine 报 `Screen capture permission is missing`。
- 设备 token 不被 relay 认可（HTTP 401）时不会被静默重试：在控制台删除设备后重新生成注册码并 `enroll`。

更多：根 README（架构、安全模型、局域网方案）、[排障手册](../../docs/troubleshooting.md)。