> 内部包（workspace）：**不单独发布到 npm**。对外只发布 `@fde2e/desk`（见仓库根 README 的 `pnpm bundle`）。

# @fde2e/desk-agent

Desk 的设备端 CLI（bin：`desk`）。负责三件事：用一次性注册码把本机注册到 relay、维持到 relay 的反向 WSS 隧道、把 screen-relay engine 以「带 token 的回环客户端」方式接上。

> 当前随仓库分发，未发布到公共 npm registry。完整产品说明见[仓库根 README](../../README.md)。

## 安装

需要 Node.js ≥ 22，以及单独安装的 screen-relay CLI。Desk 不捆绑 screen-relay；可通过 `SCREEN_RELAY_BIN` 指定 CLI 路径，未指定时从可解析依赖和 `PATH` 查找。

```bash
pnpm install
pnpm --filter @fde2e/desk-agent build
npm link ./packages/agent        # 之后可直接用 devices；或 node packages/agent/dist/cli.js

SCREEN_RELAY_BIN=/path/to/screen-relay  # 可选，指定外部 screen-relay CLI
```

## 最小示例

```bash
desk enroll https://desk.fde2e.com --code ABCDE-FGHJK
desk up -d
desk status

# macOS 首次使用：检查依赖与屏幕录制/辅助功能权限
desk doctor
```

## 命令

| 命令 | 说明 |
| --- | --- |
| `enroll <serverUrl> --code <CODE> [--name NAME]` | 注册本机，写入 `~/.config/fde2e-desk/config.json`（0600） |
| `up [-d] [--port 8080]` | 确保 engine 在 `127.0.0.1:<port>` 就绪、拉起并守护 `desk-cu`，然后连接 relay；默认前台 |
| `down` | 停止后台 agent、`desk-cu` 与 screen-relay 会话 |
| `status [--json]` | 注册信息、后台进程、engine 会话、relay 可达性 |
| `lan [--port 8080] [--proxy-port 8081] [--bind 0.0.0.0] [--json]` | 局域网直连（engine 仍只绑回环，另起局域网代理） |
| `doctor [--json] [--open]` | 自检依赖、macOS 权限、engine 会话、relay 连通性 |
| `service install`、`uninstall`、`status` | macOS LaunchAgent / Linux systemd user unit |
| `logs [-n 80]` | 后台日志尾部 |
| `version` | 版本号 |

## CU 服务（desk-cu）

`desk up` 会同时拉起本地 CU 服务 `desk-cu serve`（Desk↔Keel CU contract v1）：

- 与 engine/WebRTC 桥独立启动；engine 或桥启动失败只影响各自能力，不会阻止 CU 启动，
  CU 缺失也不影响 desk 的远程控制能力（只记 warning）。engine 启动失败不会让 agent 退出：
  agent 与 CU 常驻并按退避重试；运行中 engine 丢失时后台恢复，桥退出时有界退避重建并
  更新隧道端口，失败期间回退 WebSocket。只有 agent 自身 `SIGINT`/`SIGTERM`（含 `desk down`）
  会回收 CU。
- 服务只绑 `127.0.0.1` 动态端口，把地址写入 `cu/endpoint.json`，正常退出时删除。
- agent 通过 stdin 管道看门狗持有子进程：退出时先关 stdin 等它自行清理，再按需
  `SIGTERM`/`SIGKILL`；非预期退出每次只调度一次重启（500ms 起指数退避，上限 30s），
  连续 8 次失败后停止。慢启动超时会后台重新发现，`EAGAIN` 等瞬态 spawn 错误继续退避，
  `ENOENT`/`EACCES`/`EPERM` 等不可恢复错误直接停止重启。
- 启动前会探测既有健康服务；发现已运行的 CU 直接接续，不会重复拉起。接续的外部服务
  不属于本次 agent：`desk down`/agent 退出不会杀掉它；若另一个 CU 已占用发现文件，本次
  拉起的重复子进程会被关闭。
- 子进程日志写入 `cu/desk-cu.log`，会脱敏 Bearer/Basic token、`dcu1_` 密钥、`token=`/
  `secret=`、`pairing_code=`/`pairing code:`/`配对码：` 与 Crockford 一次性码。子进程
  环境是白名单，不继承 relay/engine token 或 provider key。
- Windows 不自建 session 0 服务；自启动沿用登录用户的 agent 安装方式。

## 文件位置

| 路径 | 内容 |
| --- | --- |
| `~/.config/fde2e-desk/config.json` | `serverUrl`、`deviceId`、`slug`、`token`、`viewerHost`、`name`（0600） |
| `~/.local/state/fde2e-desk/agent.pid` | 后台 agent pid |
| `~/.local/state/fde2e-desk/agent.log` | 后台日志 |
| `~/.local/state/fde2e-desk/cu/endpoint.json` | `desk-cu` 发现文件（`base_url`/`pid`，0600；退出删除） |
| `~/.local/state/fde2e-desk/cu/desk-cu.log` | `desk-cu` 子进程日志（脱敏） |
| `~/.local/state/fde2e-desk/lan.key` | `desk lan` 的访问密钥（0600） |

`XDG_CONFIG_HOME` / `XDG_STATE_HOME` 可改写上述根目录。

## 环境变量

| 变量 | 说明 |
| --- | --- |
| `SCREEN_RELAY_BIN` | 显式指定单独安装的 screen-relay CLI；否则依次通过依赖解析和 `PATH` 查找 |
| `DESK_CU_BIN` | 显式指定 `desk-cu` 可执行文件；设置后不再回退，路径无效则 CU 不可用（fail-closed）。未设置时依次尝试发布包 `bin/<platform>-<arch>/`、仓库 `go/bin/`、`PATH` |
| `DESK_CU_PORT` | 固定 CU 回环端口（默认 `0` 由系统分配，仅调试/受限环境使用） |
| `DESK_CU_STATE_DIR` / `DESK_CU_CONFIG_DIR` | 覆盖 CU 的状态 / 配置根目录（agent 与 `desk-cu` 共用） |
| `SCREEN_RELAY_AUDIO_OUTPUT` | 默认 `auto`；`off` 禁用桌面音频。Windows 无播放设备时 Desk 会自动降级，设置为 `auto` 可强制保留并让引擎报告错误 |
| `SCREEN_RELAY_FPS` / `SCREEN_RELAY_ENCODER` | 上游引擎帧率与编码器策略；常驻服务安装时保存。已有 engine 需重启后才会采用新值 |
| `SCREEN_RELAY_BITRATE_MIN` / `SCREEN_RELAY_BITRATE_START` / `SCREEN_RELAY_BITRATE_MAX` | 上游引擎码率范围；常驻服务安装时保存，按实际公网容量设置 |
| `DEVICES_DEBUG` | 设为任意值时输出 debug 日志（隧道帧、stream 生命周期） |
| `DESK_STUN_SERVERS` | 逗号分隔的 ICE/STUN 地址；默认使用 Cloudflare 与 Google 公共 STUN，设为空可禁用 |
| `DESK_TURN_SERVER` | 可选 TURN/TURNS 地址；对称 NAT 或 UDP 受限网络可配置 |
| `DESK_TURN_USERNAME` / `DESK_TURN_CREDENTIAL` | TURN 静态账号与密码；使用静态凭据时均必填 |
| `DESK_TURN_SHARED_SECRET` | coturn REST API shared secret；按小时生成临时 TURN 凭据，可替代静态密码 |
| `DESK_RTC_FORCE_CODECS` / `DESK_RTC_ALLOW_SOFTWARE_CODECS` | WebRTC 编码器覆盖选项 |
| `XDG_CONFIG_HOME` / `XDG_STATE_HOME` | 配置 / 运行态目录 |

`desk service install` 会保存上述 ICE 与编码器设置；修改后需重新运行该命令。shared secret 与静态 TURN 凭据都会写入用户服务定义文件，该文件权限设为仅当前用户可读。

## 注意

- engine 只绑 `127.0.0.1`，不要用 `--bind 0.0.0.0` 或 `--public` 直接暴露；局域网访问用 `desk lan`。
- macOS 需给「启动 devices 的 App」授予屏幕与系统音频录制、辅助功能权限，否则 engine 报 `Screen capture permission is missing`。
- 设备 token 不被 relay 认可（HTTP 401）时不会被静默重试：在控制台删除设备后重新生成注册码并 `enroll`。

更多：根 README（架构、安全模型、局域网方案）、[排障手册](../../docs/troubleshooting.md)。
