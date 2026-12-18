# Desk ↔ Keel CU 契约（v1）

> 状态：**首期冻结**（实现基线；未列出的行为不属于 v1）
> 契约版本：`1`（HTTP 响应头 `Desk-CU-Contract: 1`）
> 适用 change：Desk `desk-ai-native-cu-kernel` / Keel `keel-cu-ownerbot-team`
> 记录：`jixoai/desk#5` / `jixoai/keel#483`；对应 Desk tasks 0.5、Keel tasks 0.5
> 基线：Desk `315a358`（Profile schema/registry 已落地，CU 服务尚未实现）
> 唯一性：本文是 Desk 与 Keel 之间唯一的共享 CU 契约。OpenSpec 负责“为什么/范围”，本文负责“字段、端点、状态机、错误与责任边界”。

## 0. 冻结范围

本契约冻结以下内容，实现不得自行改写：

1. 契约版本、命名、部署拓扑、服务发现与生命周期。
2. 本地配对 token 的签发、存储、轮换、撤销、权限范围。
3. 本地 HTTP/SSE API：`observe`、`act`、`events`、`profiles`、`snapshots`、`meta`、`auth`。
4. `observe` / `act` 的请求与响应字段、坐标空间、快照失效、幂等、超时、重试边界。
5. `computer-adapter/0.1` CLI 适配器的 argv、stdin/stdout、ActionReply 映射与退出码。
6. Keel / Desk / OwnerBot `configure_cu` 的责任边界与补偿顺序。

明确不在 v1：远程 Keel → Desk 的安全桥、OCR、Desk 内调用视觉/决策模型、把 CU 接回 WebRTC viewer 解码回路、跨机多用户共享、自动批准前台接管。

## 1. 版本与命名

| 项 | v1 值 | 说明 |
|---|---|---|
| CU 契约版本 | `1` | 路径 `/cu/v1` 为权威；响应头同时带 `Desk-CU-Contract: 1` |
| Profile schema | `schemaVersion: 1` | 逐字复用 `packages/shared/src/cu-profile.ts`，字段名保持 camelCase |
| 适配器协议 | `computer-adapter/0.1` | 不新增协议版本；Desk 只实现该协议的 CLI 面 |
| 服务二进制 | `desk-cu`（Windows `desk-cu.exe`） | 子命令：`serve` / `exec -` / `status` / `grant` / `token` / `pair` |
| 本地 API 前缀 | `/cu/v1` | 所有端点见附录 A |
| 适配器 CLI 面 | `desk-cu exec -`、`desk-cu status --json`、`desk-cu grant show --json` / `grant requests --json` / `grant apps --json` | 与 Keel `keel.computer-use` sidecar 的三种 argv 形态一一对应 |

兼容规则：

- 响应可以增加字段；客户端 MUST 忽略不认识的响应字段。
- 请求 MUST NOT 发送本文未定义的顶层字段；服务端遇到未知顶层字段返回 `400 invalid_argument`。这条规则防止拼写错误静默生效。
- 破坏性变更（删字段、改语义、改坐标空间）必须走 `/cu/v2`，不得在 v1 内静默切换。
- JSON 统一 UTF-8；时间用 RFC 3339 UTC（`2026-12-18T08:00:00Z`）；时长用整数毫秒；ID 为不透明字符串（`snap_`、`act_`、`tok_` 前缀仅供人读）。

> 命名冲突提醒：Profile 文档由既有 TypeScript schema 定义，字段是 `schemaVersion`、`revision`、`windowClass` 等 camelCase；`observe`/`act`/事件等 API 字段一律 snake_case。两层不要互相“统一”。

## 2. 部署拓扑、发现与生命周期

### 2.1 首期拓扑

```text
Windows 11（同一台机器、同一登录用户）
┌─────────────────────────────────────────────────────────────┐
│ Keel（OwnerBot / Captain / Team）                            │
│   │ 1. 读 endpoint.json 发现地址                             │
│   │ 2. Bearer token（独立配对）                              │
│   ▼                                                         │
│ Desk CU 服务 desk-cu serve  ← 127.0.0.1:<动态端口>          │
│   ├─ observe / act / events / profiles                      │
│   └─ 像素采集、UIA/CDP、键鼠/宏、验证                        │
│                                                             │
│ Desk agent（Node）── 启动/守护 desk-cu serve、engine、bridge │
│ Keel ── 通过 keel.computer-use sidecar 调 desk-cu exec -     │
└─────────────────────────────────────────────────────────────┘
```

硬约束：

- **同机、同用户、交互式会话**。CU 服务必须在登录用户的桌面会话内运行；不得装成 session 0 的 Windows 服务（session 0 无法采集桌面/注入输入）。v1 自启动走用户级登录启动项/计划任务，由 agent 拉起并守护。
- **只绑回环**：`127.0.0.1`；不得绑 `0.0.0.0`、局域网地址或公网地址。Host 头必须是 `127.0.0.1:<port>` 或 `localhost:<port>`，否则拒绝（防 DNS rebinding）。
- **不依赖 engine token / lan.key**。CU token 与 screen-relay engine token、`lan.key`、relay 设备凭据完全独立；CU 服务不把 engine 端口或 token 暴露给 Keel。
- **不经过 WebRTC viewer**。AI 观察/动作直接走本地 API；远程 viewer/relay 链路保持原样。
- 远程 Keel 不在首期范围；需要时另立安全桥 change。

### 2.2 端口与发现

- 默认动态端口：服务启动时绑定 `127.0.0.1:0`，由内核分配。开发/测试可用 `DESK_CU_PORT` 固定端口。
- 服务把实际地址写入发现文件（每次启动覆盖，退出删除）：

| 平台 | 路径 |
|---|---|
| Windows / Linux / macOS（与现有 desk agent 一致） | `<stateDir>/cu/endpoint.json`，`stateDir()` 即 `~/.local/state/fde2e-desk`（受 `XDG_STATE_HOME` 影响） |

```json
{
  "contract_version": 1,
  "base_url": "http://127.0.0.1:51342",
  "pid": 12345,
  "started_at": "2026-12-18T08:00:00Z"
}
```

- 目录 `0700`、文件 `0600`（Windows 用等价 ACL：仅当前用户）。发现文件不含 token。
- 客户端发现顺序：`DESK_CU_ENDPOINT` 环境变量 → `endpoint.json` → 失败并返回可读错误。读到文件后 MUST 校验 `base_url` 是回环地址，并请求 `health`；`health` 失败视为过期文件，不得继续使用。
- 健康检查：`GET /cu/v1/health`，无需鉴权，只返回无敏感信息的状态；用于 agent 判定就绪：

```json
{ "ok": true, "contract_version": 1, "server_version": "0.1.0", "stopped": false, "auth": "required" }
```

### 2.3 生命周期

- agent 启动后拉起 `desk-cu serve`；服务通过 stdin 管道感知父进程退出（与 `desk-rtc` 相同的 parent-death watchdog），agent 退出时回收。崩溃由 agent 重启并重新写发现文件。
- 服务启动顺序不依赖 engine；engine/bridge 失败不影响 CU API 的 `health`，但像素 Provider 会返回 `backend_unavailable`。
- 日志写 agent 日志目录；token、配对码、剪贴板内容、输入文本 MUST 脱敏或不记录。

## 3. 本地鉴权与配对

### 3.1 原则

- CU token 是**独立凭据**，不得复用 engine session token、`lan.key`、relay token、Keel provider key。
- 服务端只存 token 的 SHA-256 摘要；明文只在配对/轮换响应中出现一次。
- 所有端点（除 `health`、`pair/claim`）都要求 `Authorization: Bearer <token>`。
- SSE 也用同一请求头；**禁止**把 token 放 query string（会进日志/历史）。Keel 用 `fetch` 读流，不用浏览器 `EventSource`。
- 拒绝带 `Origin` 头的浏览器请求（`403 permission_denied`），除非显式开发开关 `DESK_CU_ALLOW_ORIGIN`；v1 没有浏览器客户端。
- 配对/鉴权失败限速：同一来源 1 分钟最多 5 次，连续 10 次失败锁定 10 分钟。

### 3.2 配对流程（用户发起）

1. 用户在本机执行 `desk cu pair --for keel --scopes cu.observe,cu.act,cu.events,cu.profile.read,cu.profile.write`（或由 agent CLI 代理）。
2. 服务生成一次性配对码：8 位 Crockford Base32，显示为 `XXXX-XXXX`，TTL 10 分钟，单次使用；服务端只存摘要。
3. Keel 调用 `POST /cu/v1/pair/claim`（无需 Bearer，仅回环）：

```json
{
  "code": "7Q3M-9WKD",
  "client": { "name": "keel", "version": "0.6.0" },
  "scopes": ["cu.observe", "cu.act", "cu.events", "cu.profile.read", "cu.profile.write"]
}
```

4. 成功返回一次性的 token 明文：

```json
{
  "ok": true,
  "token": {
    "id": "tok_7f3a1c",
    "secret": "dcu1_7f3a1c_9mS3...",
    "scopes": ["cu.observe", "cu.act", "cu.events", "cu.profile.read", "cu.profile.write"],
    "created_at": "2026-12-18T08:01:00Z"
  },
  "base_url": "http://127.0.0.1:51342"
}
```

5. Keel 把 token 存进自己的用户级安全存储；服务端只保存 `{id, sha256, scopes, client, created_at, last_used_at, revoked_at}`。

约束：claim 请求的 `scopes` 必须是配对码签发时声明 scope 的子集；超出返回 `403 permission_denied`，不能借 claim 提权。

失败：`400 invalid_pairing_code`、`410 pairing_code_expired`、`429 too_many_attempts`。配对码错误与过期不区分细节，避免枚举。

### 3.3 权限范围

| scope | 允许 |
|---|---|
| `cu.observe` | `observe`、读 `snapshots`、读帧 |
| `cu.act` | `act`、读 `tasks` pin |
| `cu.events` | 订阅 SSE |
| `cu.profile.read` | 读 profiles/history/examples |
| `cu.profile.write` | 写 profiles：PUT/DELETE/rollback（含读） |

- scope 之间无隐式升级；`cu.profile.write` 不隐含 `cu.act`。
- 缺失 scope 返回 `403 permission_denied`，错误里带 `details.required_scope`。
- 默认配对给 Keel 全部五个 scope；用户可缩减。`cu.control`（清除停止/恢复 AI）不在 v1 token scope 内，只能由本机用户操作。

### 3.4 轮换与撤销

- `POST /cu/v1/auth/rotate`（只允许当前 token）：原子地生成新 secret、删除旧摘要；旧 token 立即失效，旧 token 的 SSE 连接被关闭。响应同配对返回一次明文；scope 保持不变，不能借轮换提权。
- `POST /cu/v1/auth/revoke`（只允许当前 token）：立即失效；响应 `{"ok":true,"revoked":true}` 发出后关闭其 SSE。撤销其他 token 只能由本机用户经 CLI 操作，HTTP API 不接受任意 `token_id`。
- 本机用户也可 `desk-cu token list|rotate|revoke`；列表只显示 id、client、scopes、时间，不显示 secret。
- 服务端鉴权文件（内部实现，不是客户端契约）：`<configDir>/cu/auth.json`，`configDir()` 即 `~/.config/fde2e-desk`；目录 `0700`、文件 `0600`，Windows 等价 ACL。v1 明文摘要存储；可选 DPAPI 加密作为加固项。

## 4. HTTP 约定

### 4.1 通用

- `Content-Type: application/json`；请求体上限 1 MiB；`type_text` 文本上限 64 KiB；响应体上限 8 MiB（见 §10）。
- 每个请求可带 `request_id`（客户端 UUID）；响应回显；未带时服务生成。
- 成功响应：`{"ok": true, ...}`；错误响应：`{"ok": false, "request_id": "...", "error": {"code": "...", "message": "...", "retryable": false, "details": {...}}}`。
- HTTP 状态与 `ok` 的关系：
  - **未执行**的拒绝：4xx/5xx + `ok:false`（鉴权、校验、快照过期、冲突、不支持、服务不可用）。
  - **已执行**的动作：HTTP 200 + 完整回执，`ok` 可能为 `false`（验证失败、执行后停止/接管、投递后失败）。回执中的 `delivery` 是重试判断的权威。
  - 传输层超时/断连：客户端没有回执，MUST 视为 `delivery_uncertain`；用同一 `idempotency_key` 重取回执，而不是直接重发新动作。
- `request_id` 只用于追踪，不承担幂等；幂等只用 `idempotency_key`。

### 4.2 幂等

- `act` 与所有 Profile 写操作必须带 `idempotency_key`（8..128 字符，token 内唯一）。
- 缓存键 = `token_id + idempotency_key`；TTL 10 分钟；缓存**终态回执**（2xx 成功、执行后 `ok:false`）。`409 revision_conflict` / `409 idempotency_in_progress` 不缓存。
- 同键同请求体：返回缓存响应，附 `"idempotent_replay": true`。
- 同键不同请求体：`409 idempotency_conflict`。
- 同键仍在执行：`409 idempotency_in_progress`，`Retry-After: 1`。
- 超过 TTL 后同键视为新请求；此时若动作可能已投递，客户端必须先 `observe` 确认，再决定。

### 4.3 坐标空间
- `observe.region` 的 `normalized_0_1` 相对于**目标窗口**（无窗口时为目标显示器）的 `bounds`；`region.space:"pixels"` 相对于同一窗口/显示器的左上角。解析后的 `capture_bounds` 才是帧在虚拟桌面中的物理矩形。
- `act.target` 的 `normalized_0_1` 相对于该 `snapshot_id` 的 `capture_bounds`（即帧），不是整个虚拟桌面，也不是窗口客户区。
- `act.target.space:"pixels"` 相对于 `capture_bounds` 的物理像素；不是逻辑像素。
- 服务端换算顺序：动作坐标 → 帧物理像素 → 虚拟桌面物理像素（加 `capture_bounds` 原点）→ 目标窗口/屏幕物理坐标。
- `dpi` / `scale` 用物理像素为基准；多屏、混合 DPI 以 `monitors[]` 为准。
- 越界（`x<0`、`y<0`、`x+w>1`、`y+h>1`、宽高为 0）返回 `400 invalid_argument`，拒绝执行；不猜测、不裁剪、不使用 OCR 兜底。

### 4.4 `GET /cu/v1/meta`

Bearer 鉴权，任意有效 token（无需额外 scope）。用于适配器组装能力矩阵与客户端自检：

```json
{
  "ok": true,
  "contract_version": 1,
  "server_version": "0.1.0",
  "os": { "platform": "windows", "version": "10.0.26100" },
  "capabilities": {
    "observers": ["pixel", "uia", "cdp"],
    "backends": ["desk_input", "desk_macro", "uia_pattern", "cdp"],
    "frame_formats": ["jpeg", "png"]
  },
  "profile_revision": 12,
  "token": { "id": "tok_7f3a1c", "scopes": ["cu.observe", "cu.act", "cu.events", "cu.profile.read", "cu.profile.write"] },
  "stopped": false
}
```

- `capabilities` 是**本机实际可用性**，不是 Profile 允许的链；某应用是否允许 UIA 仍由该应用 Profile 决定。
- 未实现/未启用的 Provider 不出现在 `observers`；不得用空数组表示“未知”。

## 5. observe

`POST /cu/v1/observe`

### 5.1 请求

```json
{
  "request_id": "4b1c2f6e-4d6a-4f0e-9b0a-2d0f6a7c1e11",
  "task_id": "task-20261218-001",
  "profile_id": "wechat",
  "app": {
    "exe": "WeChat.exe",
    "window_class": "WeChatMainWndForPC",
    "window_title": "微信",
    "url": null,
    "domain": null
  },
  "window": { "window_id": 12345 },
  "region": { "space": "normalized_0_1", "x": 0.1, "y": 0.2, "w": 0.5, "h": 0.4 },
  "options": {
    "frame": "file",
    "frame_format": "jpeg",
    "frame_quality": 80,
    "frame_max_edge": 1920,
    "semantic": "auto",
    "max_nodes": 1000
  }
}
```

| 字段 | 必填 | 说明 |
|---|---|---|
| `request_id` | 否 | 追踪 ID；回显 |
| `task_id` | 否 | 提供时在首次 observe 按命中 Profile 做任务 pin；后续同 task 使用 pin 版本 |
| `profile_id` | 否 | 断言：必须等于解析结果；不等返回 `409 profile_mismatch`，不能用来强行绕过 Profile |
| `app` | 否 | 匹配提示，字段与 `CuWindowTarget` 对齐（snake_case） |
| `window.window_id` | 否 | 精确窗口；与 `app` 同时出现时以窗口为准，`app` 用于校验 |
| `region` | 否 | 捕获区域；`normalized_0_1` 相对于目标窗口/显示器 bounds，`pixels` 相对于其左上角；省略时捕获目标窗口可见区域（无目标窗口则前台窗口） |
| `options.frame` | 否 | `file`（默认）/ `inline` / `none` |
| `options.frame_format` | 否 | `jpeg`（默认）/ `png` |
| `options.frame_quality` | 否 | 1..100，默认 80；PNG 忽略 |
| `options.frame_max_edge` | 否 | 长边上限，默认 1920；0 表示原始尺寸，最大 8192 |
| `options.semantic` | 否 | `auto`（默认）/ `none`；`auto` 按 Profile observe 链调用已启用的 CDP/UIA |
| `options.max_nodes` | 否 | 语义节点上限，默认 1000，最大 5000 |

目标解析：

- `window` 优先；否则用 `app` 匹配；都没有则前台窗口。
- 未命中具体 Profile 时走 `default`（像素 + Desk 键鼠/宏），**不探测 UIA/CDP**。
- 目标窗口不存在/已关闭：`404 target_not_found`。
- 匹配优先级沿用 `cu-profile.ts`：`url`/`domain` > `windowClass`/`windowTitle` > `exe`/`process` > `default`；回执的 `profile.tier`/`specificity` 如实反映。

### 5.2 响应

```json
{
  "ok": true,
  "request_id": "4b1c2f6e-4d6a-4f0e-9b0a-2d0f6a7c1e11",
  "snapshot_id": "snap_01J9Z2Y8V3",
  "snapshot_version": 184,
  "created_at": "2026-12-18T08:02:00Z",
  "expires_at": "2026-12-18T08:02:30Z",
  "profile": {
    "kind": "app",
    "id": "wechat",
    "version": 3,
    "document_revision": 12,
    "tier": "process",
    "specificity": 1
  },
  "observers": ["pixel"],
  "target": {
    "window_id": 12345,
    "pid": 6789,
    "exe": "WeChat.exe",
    "window_class": "WeChatMainWndForPC",
    "window_title": "微信",
    "bounds": { "space": "pixels", "x": 0, "y": 0, "w": 1280, "h": 832 },
    "monitor_id": "\\\\.\\DISPLAY1",
    "dpi": 120,
    "scale": 1.25
  },
  "capture_bounds": { "space": "pixels", "x": 0, "y": 0, "w": 1280, "h": 832 },
  "normalized_space": "capture_bounds",
  "frame": {
    "mode": "file",
    "mime": "image/jpeg",
    "width": 1280,
    "height": 832,
    "bytes": 184320,
    "sha256": "3f1c...",
    "path": "C:\\Users\\me\\.local\\state\\fde2e-desk\\cu\\frames\\snap_01J9Z2Y8V3.jpg",
    "url": "http://127.0.0.1:51342/cu/v1/frames/snap_01J9Z2Y8V3",
    "expires_at": "2026-12-18T08:12:00Z"
  },
  "monitors": [
    {
      "id": "\\\\.\\DISPLAY1",
      "bounds": { "space": "pixels", "x": 0, "y": 0, "w": 2560, "h": 1440 },
      "dpi": 120,
      "scale": 1.25,
      "primary": true
    }
  ],
  "semantic": null
}
```

字段固定含义：

| 字段 | 说明 |
|---|---|
| `snapshot_id` | 本次观察的不透明 ID；`act` 必须引用 |
| `snapshot_version` | 服务内单调递增整数；与 `snapshot_id` 一起用于校验过期/乱序 |
| `profile.*` | 实际命中的 Profile（含版本与文档修订）；`kind=default` 时 `id="default"` |
| `observers` | 实际使用的 Provider 子集：`pixel` / `uia` / `cdp` |
| `target.bounds` | 窗口在虚拟桌面中的物理像素矩形（DWM 可见边界） |
| `capture_bounds` | 本次帧对应的物理像素矩形；`region` 与之对应 |
| `normalized_space` | 恒为 `capture_bounds`；明确归一化基准 |
| `frame` | `mode=file` 带 `path`/`url`；`inline` 带 `data_base64`；`none` 只有元数据，或整体为 `null` |
| `monitors[]` | 所有显示器的物理矩形、DPI、缩放；多屏换算用 |
| `semantic` | 可选语义快照；未启用/不可用时为 `null` |

`frame` 的三种模式：

```json
{ "mode": "file",  "mime": "image/jpeg", "width": 1280, "height": 832, "bytes": 184320, "sha256": "...", "path": "...", "url": "...", "expires_at": "..." }
{ "mode": "inline","mime": "image/jpeg", "width": 1280, "height": 832, "bytes": 184320, "sha256": "...", "data_base64": "/9j/4AAQ..." }
{ "mode": "none",  "mime": null, "width": 0, "height": 0, "bytes": 0, "sha256": null }
```

- `inline` 只允许在 `options.frame="inline"` 且编码后 ≤ 2 MiB 时返回；超出返回 `413 frame_too_large`（不降采样后偷偷回 inline）。
- `file` 路径由服务生成，位于 `<stateDir>/cu/frames/`，不包含用户可控文件名；`GET /cu/v1/frames/{snapshot_id}` 需要 Bearer，以流式返回字节，`Cache-Control: no-store`。
- 帧 TTL 10 分钟；服务定期清理，最多保留 200 帧或 256 MiB（先淘汰最旧）。

### 5.3 语义快照（可选）

`semantic` 结构：

```json
{
  "provider": "uia",
  "complete": true,
  "truncated": false,
  "nodes_observed": 42,
  "root": { "ref": "e0", "role": "Window", "name": "微信" },
  "elements": [
    {
      "ref": "e3",
      "role": "Edit",
      "name": "输入",
      "value": null,
      "bounds": { "space": "normalized_0_1", "x": 0.1, "y": 0.8, "w": 0.7, "h": 0.1 },
      "states": ["enabled", "focusable"],
      "actions": ["set_value", "invoke"]
    }
  ]
}
```

- `ref` 只在该 `snapshot_id` 生命周期内有效；跨快照使用返回 `410 stale_snapshot`。
- `value` 对密码/敏感字段 MUST 为 `null`，并在 `states` 标 `sensitive`。
- `bounds` 与帧使用同一 `normalized_0_1` 基准；用 `target.bounds` / `capture_bounds` 反算。
- `complete=false` / `truncated=true` 表示达到节点/深度预算；已观察部分仍可用，不伪造未观察节点。
- 未启用 UIA/CDP 的 Profile MUST 返回 `semantic: null`，且不得产生任何 UIA 探测。

### 5.4 快照失效

`snapshot` 在以下任一情况失效：

- 超过 `expires_at`（创建后 30 秒）。
- 目标窗口几何（位置/大小/DPI/缩放）变化。
- 目标窗口关闭或切换。
- 语义 Provider 报告 generation 变化（CDP 导航/重载，UIA 树根替换）。

`act` 携带过期/失效快照返回 `410 stale_snapshot`，必须重新 `observe`；不得使用旧坐标点击。

### 5.5 快照读取

`GET /cu/v1/snapshots/{snapshot_id}?frame=file|none`（默认 `none`）

- 返回 `observe` 的完整响应结构（`{ "ok": true, "snapshot": {...} }`），但 `frame` 默认省略/`null`，避免重复传输图像；`frame=file` 时只返回文件元数据与下载 URL，不内联。
- 用于 `computer-adapter/0.1` 的 `observe.ax_read` / `observe.ax_query` 在后续 CLI 调用中取回元素引用。
- 快照过期/被淘汰：`404 not_found`（`details.reason="snapshot_expired"`），客户端重新 `observe`。
- 读取快照不延长其 `expires_at`。

## 6. act

`POST /cu/v1/act`

`act` 是“观察 → 换算 → 执行 → 验证”的闭环，不是 fire-and-forget。

### 6.1 请求

```json
{
  "request_id": "9a1f6d2c-5b7e-4b7a-8c1d-3e2f4a5b6c7d",
  "task_id": "task-20261218-001",
  "idempotency_key": "task-20261218-001:step-3:click-send",
  "snapshot_id": "snap_01J9Z2Y8V3",
  "snapshot_version": 184,
  "profile_id": "wechat",
  "backend": "auto",
  "action": {
    "type": "click",
    "target": {
      "kind": "bbox",
      "space": "normalized_0_1",
      "x": 0.83,
      "y": 0.88,
      "w": 0.07,
      "h": 0.05
    },
    "button": "left",
    "click_count": 1,
    "expectation": {
      "kind": "pixel_changed",
      "bbox": { "space": "normalized_0_1", "x": 0.1, "y": 0.3, "w": 0.7, "h": 0.5 },
      "min_changed_ratio": 0.01
    }
  },
  "timeout_ms": 15000,
  "options": { "include_frames": false }
}
```

| 字段 | 必填 | 说明 |
|---|---|---|
| `task_id` | 是 | 任务 pin 的键；首次 act 若未 pin，按当前 Profile 解析并 pin |
| `idempotency_key` | 是 | 见 §4.2；重复点击/发送必须复用同一键 |
| `snapshot_id` | 是 | 必须来自 `observe`；用于坐标换算、目标校验与 before 快照 |
| `snapshot_version` | 否 | 断言；与 `snapshot_id` 对应快照的版本不符返回 `410 stale_snapshot` |
| `profile_id` | 否 | 断言，必须等于任务 pin 的 Profile id；不等 `409 profile_mismatch` |
| `backend` | 否 | `auto`（默认）或 `desk_input`/`desk_macro`/`uia_pattern`/`cdp` |
| `action.type` | 是 | 见下表 |
| `action.target` | 视类型 | `ref` / `bbox` / `point`；`type_text`/`press`/`hotkey` 可省略（默认目标窗口） |
| `timeout_ms` | 否 | 默认 15000；普通动作上限 60000，宏上限 120000 |
| `options.include_frames` | 否 | 默认 false；true 时 before/after 带帧引用（不内联） |

动作类型：

| `type` | 目标 | 关键字段 | 说明 |
|---|---|---|---|
| `click` | ref/bbox/point | `button`、`click_count`(1..3) | 指针点击；`click_count=2` 即双击 |
| `set_value` | ref | `text` | UIA/CDP 原子设值；不允许映射到键鼠 |
| `type_text` | 可选 ref/bbox | `text` | 键盘逐字输入；要求目标窗口前台 |
| `press` | 无 | `keys`（单键，如 `["enter"]`） | 单键按下/释放 |
| `hotkey` | 无 | `keys`（如 `["ctrl","s"]`） | 组合键；修饰键在前 |
| `scroll` | ref/bbox/point | `direction`、`amount`(1..50) | 在目标点滚动 |
| `drag` | 无 | `from`、`to`、`duration_ms` | 两点的 `point` 目标 |
| `macro` | 视宏 | `macro: {name, params}` | 参数化宏；后端必须是 `desk_macro` |
| `invoke` | ref | `pattern`（可选） | UIA Pattern/CDP 元素调用 |

`target` 三选一：

```json
{ "kind": "ref",   "ref": "e3" }
{ "kind": "bbox",  "space": "normalized_0_1", "x": 0.1, "y": 0.2, "w": 0.05, "h": 0.02 }
{ "kind": "point", "space": "normalized_0_1", "x": 0.1, "y": 0.2 }
```

`expectation`（可选，默认 `{"kind":"none"}`）：

```json
{ "kind": "none" }
{ "kind": "window_changed", "window_id": 12345, "field": "title", "equals": "..." }
{ "kind": "element_state", "ref": "e3", "state": "value", "equals": "..." }
{ "kind": "pixel_changed", "bbox": { "space": "normalized_0_1", "x": 0.1, "y": 0.3, "w": 0.5, "h": 0.4 }, "min_changed_ratio": 0.01 }
```

### 6.2 后端路由

- `backend:"auto"`：按任务 pin 的 Profile `act` 链顺序尝试；默认像素应用为 `desk_input → desk_macro`，UIA 只在 Profile 显式启用且 `act` 链包含 `uia_pattern` 时可用。`auto` MUST 跳过无法表达该动作的后端（例如 `set_value` 跳过 `desk_input`），不得把语义动作偷偷改写成键鼠操作。
- 显式 `backend` 必须出现在该 Profile 的 `act` 链中，否则 `403 backend_not_allowed`。
- 回退只允许按 Profile `fallback.on` 声明的错误分类，且只能在**未跨过注入点**时自动回退；`delivery_uncertain` 之后不得换后端重试。
- `uia_pattern` 只在 Profile 的 `observe` 含 `uia` 时可用；否则 `400 unsupported_capability`。Desk 不得因为调用了 `act.ax.*` 而隐式探测 UIA。
- 键盘/文本/快捷键要求目标窗口在前台；否则 `409 input_denied`（不抢焦点）。
- 指针动作需要目标在前台时，Desk 可以将目标窗口置前并在回执中标记 `window_activated:true`；Profile `constraints.foregroundOnly=true` 时改为返回 `409 input_denied`。
- `bbox` 点击/滚动使用 bbox 中心点；`point` 解析为物理像素处 1×1 的矩形，并在 `target.resolved` 中如实反映。
- 远程 viewer 操作者或用户输入拥有输入所有权时，`act` 返回 `409 input_denied`（含 `ownership:"remote"|"user"`）。用户接管后，后续 `act` 返回 `409 user_takeover`；若全局停止闸门已置位则返回 `409 stopped`，直到用户在本机显式恢复。
- `act` 引用的快照必须由与任务 pin 相同的 Profile id/version 生成；不一致返回 `410 stale_snapshot`（先按 pin 版本重新 observe），避免用旧 Profile 的坐标/元素执行新链。
- 无论成功、失败、超时、停止还是接管，执行结束后服务 MUST 释放所有按住的键鼠状态；回执在 `detail.released` 如实标记。停止/接管路径不得留下按住的修饰键。

### 6.3 成功响应

```json
{
  "ok": true,
  "request_id": "9a1f6d2c-5b7e-4b7a-8c1d-3e2f4a5b6c7d",
  "action_id": "act_01J9Z3A1Q7",
  "idempotent_replay": false,
  "action": { "type": "click", "button": "left", "click_count": 1 },
  "backend": "desk_input",
  "profile": { "id": "wechat", "version": 3, "document_revision": 12 },
  "target": {
    "ref": null,
    "bbox_normalized": { "space": "normalized_0_1", "x": 0.83, "y": 0.88, "w": 0.07, "h": 0.05 },
    "resolved": { "space": "pixels", "x": 1062, "y": 732, "w": 90, "h": 42 }
  },
  "window_activated": true,
  "before": { "snapshot_id": "snap_01J9Z2Y8V3", "snapshot_version": 184, "frame": null },
  "after":  { "snapshot_id": "snap_01J9Z3A1R2", "snapshot_version": 185, "frame": null },
  "verification": {
    "kind": "pixel_changed",
    "ok": true,
    "detail": { "changed_ratio": 0.042 }
  },
  "effect": "confirmed",
  "delivery": "delivered_verified",
  "retryable": false,
  "elapsed_ms": 218,
  "error": null
}
```

### 6.4 失败回执（已执行或执行后失败）

HTTP 200，`ok:false`：

```json
{
  "ok": false,
  "request_id": "9a1f6d2c-5b7e-4b7a-8c1d-3e2f4a5b6c7d",
  "action_id": "act_01J9Z3A1Q7",
  "idempotent_replay": false,
  "action": { "type": "click", "button": "left", "click_count": 1 },
  "backend": "desk_input",
  "profile": { "id": "wechat", "version": 3, "document_revision": 12 },
  "target": { "ref": null, "bbox_normalized": null, "resolved": null },
  "window_activated": false,
  "before": { "snapshot_id": "snap_01J9Z2Y8V3", "snapshot_version": 184, "frame": null },
  "after": null,
  "verification": { "kind": "none", "ok": null, "detail": null },
  "effect": "unverifiable",
  "delivery": "delivery_uncertain",
  "retryable": false,
  "elapsed_ms": 15001,
  "error": {
    "code": "timeout",
    "category": "timeout",
    "message": "动作在 15000ms 内未得到执行结果；可能已投递",
    "retryable": false,
    "details": { "stage": "after_injection" }
  }
}
```

- `delivery` 取值与含义（与 `computer-adapter/0.1` 对齐）：
  - `not_delivered`：未跨过注入点，动作没有发生。
  - `delivered_verified`：已投递且有确认。
  - `delivered_unverified`：已投递、无法确认（诚实负值，不等于失败）。
  - `delivery_uncertain`：可能已投递，重放可能双触发。
- `effect`：`confirmed` / `unverifiable` / `suspected_noop`。
- `error.category`：动作失败的 Profile 回退分类，取值严格来自 `CU_ACTION_ERRORS`（`element_missing` / `uia_blocked` / `cdp_unavailable` / `input_denied` / `verification_failed` / `timeout` / `unsupported` / `user_takeover` / `cancelled`）；未执行的校验/权限/冲突错误为 `null`。Profile 的 `fallback.on` 匹配的是 `category`，不是更细的 `code`。
- `retryable`：`true` 仅当 `delivery` 为 `not_delivered` **且** 错误分类允许重试。
- 验证失败（`expectation` 有断言且不成立）：`ok:false`、`error.code="verification_failed"`、`effect="suspected_noop"`、`delivery="delivered_unverified"`、`retryable=false`。
- before 快照必须尝试；after 快照在动作后必须尝试。捕获失败时对应字段为 `null`，`verification.detail.capture_error` 说明原因，不影响 `delivery` 判定。

### 6.5 超时与重试边界

- 服务端超时：普通动作默认 15s，最大 60s；宏最大 120s。超时后回执的 `delivery` 取决于是否已跨过注入点。
- 客户端（Keel）HTTP 超时：视为 `delivery_uncertain`；用**同一** `idempotency_key` 重取回执（10 分钟内安全）。取不到时先 `observe`，不得直接发新键重试。
- 允许自动重试的场景：`delivery=not_delivered` 且 `retryable=true`（如观察端短暂不可用、目标窗口刚创建）。
- 禁止自动重试：`delivered_*`、`delivery_uncertain`、`verification_failed`、`stopped`、`user_takeover`、`input_denied`、`permission_missing`。
- 破坏性动作（点击发送/提交/支付、`set_value`、宏）MUST 有调用方提供的稳定幂等键；同一逻辑步骤重试必须复用，禁止生成新键造成二次点击。

## 7. events（SSE）

`GET /cu/v1/events`，`Accept: text/event-stream`，Bearer 鉴权。

### 7.1 帧格式

```text
event: hello
id: 0
data: {"type":"hello","contract_version":1,"server_version":"0.1.0","session_id":"sess_...","resume":false}

event: window
id: 42
data: {"type":"window","seq":42,"at":"2026-12-18T08:03:00Z","window":{"window_id":12345,"pid":6789,"exe":"WeChat.exe","window_class":"WeChatMainWndForPC","window_title":"微信","bounds":{"space":"pixels","x":0,"y":0,"w":1280,"h":832}},"previous_window_id":12344}

: ping
```

- `id` 是服务级单调递增整数，同时作为 JSON 的 `seq`。
- 每 15 秒发送 SSE 注释 `: ping` 保活；客户端 45 秒无任何字节可重连。
- 支持 `Last-Event-ID`：服务保留最近 1000 条/5 分钟事件；能续传则 `hello.resume=true`，否则 `hello.gap=true`，客户端 MUST 重新 `observe`。
- 每连接有界队列 1024；溢出时发送 `event: error` `{"code":"event_overrun"}` 并关闭连接，客户端重连后按 `gap` 处理。

### 7.2 事件类型与字段

| `type` | 触发 | 字段 |
|---|---|---|
| `window` | 前台窗口切换/标题/几何变化 | `window{window_id,pid,exe,window_class,window_title,bounds}`、`previous_window_id` |
| `focus` | 焦点窗口/元素变化 | `window_id`、`focused`(bool)、`source`(`winevent`/`poll`) |
| `clipboard` | 剪贴板变化 | `format`(`text`/`image`)、`size_bytes`、`sha256`；**不含内容** |
| `user_takeover` | 用户输入/接管 | `scope`(`machine`/`window`)、`reason`(`user_input`/`remote_viewer`)、`window_id` |
| `stop` | 用户急停/策略停止 | `reason`(`user`/`remote`/`policy`)、`epoch`(递增) |
| `profile_changed` | Profile 写入/回滚/热更新 | `profile_id`、`version`、`revision`、`updated_by` |

- `profile_changed` 只在 `revision` 实际变化时发出；`mode:"ensure"` 的 no-op 不发事件，避免无意义唤醒。
| `hello` | 连接建立 | `contract_version`、`server_version`、`session_id`、`resume`、`gap` |
| `error` | 流级错误 | `code`、`message` |

语义：

- `user_takeover` / `stop` 是**取消信号**：Keel 收到后 MUST 取消当前 Captain/Team 动作、释放其输入所有权、返回可读停止结果；不得继续注入或自动重试。
- `profile_changed` 只影响新任务；运行中任务继续使用 pin 版本。
- 事件源：WinEventHook 为主，前台窗口/焦点轻量轮询兜底；事件源细节见 §14。
- token 撤销/轮换会关闭对应 SSE 连接；客户端不得用旧 token 自动重连。

## 8. profiles

Profile 文档逐字复用 `packages/shared/src/cu-profile.ts` 的 schema（camelCase）。HTTP 读写只做包装、校验、版本与幂等，不新增 Profile 字段。

### 8.1 读取

- `GET /cu/v1/profiles` → `{"ok":true,"document":{...CuProfileDocument...}}`
- `GET /cu/v1/profiles/{id}` → `{"ok":true,"profile":{...}}`；`id="default"` 返回 default。
- `GET /cu/v1/profiles/history?limit=50` → `{"ok":true,"revisions":[{"revision":12,"savedAt":...,"savedBy":"ai:ownerbot","note":"..."}]}`；不返回整份历史文档，避免无界响应。
- `GET /cu/v1/profiles/examples` → `{"ok":true,"examples":[{"id":"wechat","profile":{...draft...}}]}`。

内置示例（draft，不自动写入）：

| id | match | observe | act |
|---|---|---|---|
| `wechat` | `{"exe":"WeChat.exe"}` | `["pixel"]` | `["desk_input","desk_macro"]` |
| `browser` | `{"exe":["chrome.exe","msedge.exe"]}` | `["cdp"]` | `["desk_input","desk_macro"]` |
| `notepad-uia` | `{"exe":"notepad.exe"}` | `["uia"]` | `["uia_pattern","desk_input"]` |
| `canvas-no-ax` | `{"exe":"CanvasApp.exe"}` | `["pixel"]` | `["desk_input","desk_macro"]` |

### 8.2 写入

`PUT /cu/v1/profiles/{id}`：

```json
{
  "expected_revision": 12,
  "updated_by": "ai:ownerbot",
  "note": "configure_cu:run-20261218-01",
  "mode": "ensure",
  "idempotency_key": "configure_cu:run-20261218-01:wechat",
  "profile": {
    "id": "wechat",
    "match": { "exe": "WeChat.exe" },
    "observe": ["pixel"],
    "act": ["desk_input", "desk_macro"]
  }
}
```

- `expected_revision` 必填；与当前 `document.revision` 不符返回 `409 revision_conflict`，`details.actual_revision` 给当前值。
- `updated_by` 必填，命名约定：`user:<id>`、`ai:<bot>`、`system`、`keel.ownerbot`。
- `mode`：`apply`（默认，总是生成新版本）或 `ensure`（语义内容相同则 no-op）。`ensure` 比较忽略 `version/updatedAt/updatedBy`，用于 `configure_cu` 重复执行。
- `profile.id` 必须等于路径 `{id}`；不等返回 `400 invalid_argument`。`id="default"` 时 `profile` 使用 `CuDefaultProfileDraft`（无 `id`/`match`）。
- `default` 不允许 `DELETE`；删除返回 `400 invalid_argument`。应用 Profile 可删除，版本墓碑保留。
- 成功：`{"ok":true,"changed":true,"revision":13,"profile":{...}}`；`ensure` 命中相同内容：`changed:false`，`revision` 不变。
- 校验失败：`400 invalid_profile`，`details.issues` 为 `[{path,message}]`，直接来自 schema；不写任何状态。
- 约束（由 schema 强制，API 不得放宽）：
  - `default` 只能是 `observe:["pixel"]`、`act:["desk_input","desk_macro"]`；默认不启用 UIA/CDP。
  - 应用 Profile 的 `act` 含 `uia_pattern` 时，`observe` 必须含 `uia`。
  - 未知 Provider/后端/字段拒绝。
  - id 必须匹配 `^[a-z0-9][a-z0-9._-]{0,63}$` 且不能是 `default`。
- `constraints` 的运行时含义：`foregroundOnly=true` 时目标不在前台直接 `input_denied`（不置前）；`pauseOnUserInput=true` 时用户输入触发 `user_takeover` 并停止当前动作；`maskWindow` 只是视觉遮罩，不是安全边界。

`DELETE /cu/v1/profiles/{id}` 请求体同写操作（去掉 `profile` 与 `mode`）；成功返回删除项与新的 `revision`；版本墓碑保留，重新创建时版本继续递增。

`POST /cu/v1/profiles/rollback`：

```json
{
  "expected_revision": 13,
  "target_revision": 11,
  "updated_by": "keel.ownerbot",
  "note": "configure_cu compensation",
  "idempotency_key": "configure_cu:run-20261218-01:rollback"
}
```

- 回滚 = 把目标修订的内容作为**新修订**写入；`revision+1`，条目 `version` 继续递增，不复用旧版本号。
- 目标修订不在保留窗口：`404 revision_not_found`。

### 8.3 任务 pin

- `observe` / `act` 带 `task_id` 时，首次请求解析并 pin 命中 Profile；同 `task_id` 后续请求使用 pin 版本，Profile 热更新不影响运行中任务。
- `GET /cu/v1/tasks/{task_id}` → `{"ok":true,"pinned":true,"task_id":"...","profile":{...},"pinned_at":"..."}`；未 pin 返回 `404`。
- `DELETE /cu/v1/tasks/{task_id}` 释放 pin；新任务自然使用新版本。
- 同一 `task_id` 重复 pin 幂等，返回首次快照；要换版本必须先释放（对应“停止/重开任务”）。
- 既有 registry 的 pin 是 **一个 `task_id` 绑定一个 Profile**。一个任务需要操作多个应用时，必须按应用/阶段使用不同的 `task_id`（如 `task-123/wechat`、`task-123/browser`），不能指望同一 `task_id` 在中途切换 Profile。
- `observe` 未带 `task_id` 时不 pin，只按当前文档解析；`act` 必带 `task_id`，因此执行前一定会落到 pin 版本。

## 9. 错误码、状态与重试

### 9.1 错误码表

| code | HTTP | retryable | 默认 delivery | 说明 |
|---|---|---|---|---|
| `invalid_argument` | 400 | false | not_delivered | JSON/字段/坐标/枚举非法 |
| `invalid_profile` | 400 | false | not_delivered | Profile schema 校验失败；`details.issues` |
| `contract_version_unsupported` | 400 | false | not_delivered | 客户端契约版本不受支持 |
| `unauthenticated` | 401 | false | not_delivered | 缺失/错误/过期 token |
| `permission_denied` | 403 | false | not_delivered | scope 不足；`details.required_scope` |
| `permission_missing` | 403 | false | not_delivered | 操作系统屏幕/UIA/输入权限缺失 |
| `target_not_found` | 404 | false | not_delivered | 窗口/应用不存在 |
| `not_found` | 404 | false | not_delivered | Profile/快照/task 不存在 |
| `profile_not_found` | 404 | false | not_delivered | Profile id 不存在（既有 registry 错误码） |
| `revision_not_found` | 404 | false | not_delivered | 回滚目标修订不在保留窗口 |
| `profile_mismatch` | 409 | false | not_delivered | `profile_id` 与解析/pin 结果不符 |
| `revision_conflict` | 409 | false | not_delivered | 乐观并发失败；重新读取 |
| `idempotency_conflict` | 409 | false | not_delivered | 同键不同请求体 |
| `idempotency_in_progress` | 409 | false | not_delivered | 同键仍在执行；`Retry-After: 1` |
| `geometry_changed` | 409 | false | not_delivered | 窗口几何变化，重新 observe |
| `stale_snapshot` | 410 | false | not_delivered | 快照过期/失效 |
| `stopped` | 409 | false | not_delivered | 全局停止闸门 |
| `user_takeover` | 409 | false | not_delivered | 用户已接管 |
| `input_denied` | 409 | false | not_delivered | 输入所有权/前台条件不满足 |
| `backend_not_allowed` | 403 | false | not_delivered | 指定后端不在 Profile 链内 |
| `unsupported_capability` | 400 | false | not_delivered | 未实现/未启用能力 |
| `backend_unavailable` | 503 | true | not_delivered | Provider/窗口暂时不可用 |
| `frame_too_large` | 413 | false | not_delivered | inline 帧超限 |
| `payload_too_large` | 413 | false | not_delivered | 请求体超限 |
| `verification_failed` | 200 | false | delivered_unverified | 动作已执行但断言不成立 |
| `timeout` | 200 | false | delivery_uncertain | 动作可能已投递；按回执 `delivery` |
| `internal` | 500 | false | 视阶段 | 内部错误；`delivery` 明确 |
| `event_overrun` | SSE | false | — | 事件队列溢出，连接关闭 |

> 表中的 4xx/5xx 只适用于**未执行**的请求。`act` 一旦开始执行，无论成功/失败/停止/超时，都用 HTTP 200 返回完整回执；`code` 仍按本表，`delivery` 决定重试。

### 9.2 重试判定

客户端只按回执字段决策，不看 HTTP 状态猜：

1. `delivery=not_delivered` 且 `retryable=true`：可自动重试；`act` 必须复用 `idempotency_key`。
2. `delivery=not_delivered` 且 `retryable=false`：修参数/权限/配置，不重试。
3. `delivery=delivered_verified|delivered_unverified`：不自动重试；重新 `observe` 判断下一步。
4. `delivery=delivery_uncertain`：先用同一 `idempotency_key` 取回执（10 分钟内）；否则先 `observe` 确认现状，再决定是否换键重做。
5. `verification_failed`：不是可重试错误；重新观察，修正目标/预期。

### 9.3 超时默认值

| 操作 | 服务端默认 | 服务端上限 | 客户端建议 |
|---|---|---|---|
| `observe` | 10s | 30s | 15s |
| `act` 普通 | 15s | 60s | 服务端 + 5s |
| `act` 宏 | 30s | 120s | 服务端 + 10s |
| Profile 读写 | 5s | 15s | 10s |
| SSE 空闲 | 15s ping | — | 45s 无字节重连 |

### 9.4 动作错误分类（Profile fallback 的唯一键）

`error.code` 是给调用方/日志的细粒度码；Profile `fallback.on` 用 `error.category`。映射固定如下（未列出的执行期错误归 `unsupported`）：

| 执行期 `error.code` | `error.category` |
|---|---|
| `stale_snapshot` / `geometry_changed` / `target_not_found` | `element_missing` |
| `backend_unavailable`（`details.provider="uia"`） | `uia_blocked` |
| `backend_unavailable`（`details.provider="cdp"`） | `cdp_unavailable` |
| `input_denied` / `permission_missing` | `input_denied` |
| `verification_failed` | `verification_failed` |
| `timeout` | `timeout` |
| `unsupported_capability` / `backend_not_allowed` | `unsupported` |
| `user_takeover` | `user_takeover` |
| `stopped` | `cancelled` |

- `invalid_argument` / `invalid_profile` / `unauthenticated` / `permission_denied` / `profile_mismatch` / `revision_conflict` / `idempotency_*` / `payload_too_large` / `frame_too_large` 都是**未执行**拒绝，`category` 为 `null`，不参与 fallback。
- `backend_unavailable` MUST 在 `details.provider` 写明 `uia`/`cdp`/`desk_input`，用于选择 `uia_blocked`/`cdp_unavailable`/`unsupported`；不得让调用方猜。
- 自动回退只允许 `delivery=not_delivered` 且 `category` 在 `fallback.on` 中；`fallback.observe` 可用于重新观察，`fallback.act` 只替换动作链。回退不得跨过注入点。

## 10. 图像传递与有界内存

- 默认 `frame=file`：磁盘路径 + 回环下载 URL；服务端不把整帧 base64 放进 JSON。
- `inline` 仅在显式请求且 ≤2 MiB 时允许；上限固定，不因请求参数放大。
- 单帧编码上限 8 MiB；长边上限 8192；默认长边 1920、JPEG 质量 80。
- `semantic.max_nodes` 上限 5000；响应体上限 8 MiB；超限截断并置 `complete=false`/`truncated=true`。
- 服务端流式写帧（磁盘 → HTTP），不整图驻留堆；帧目录环形清理（200 帧 / 256 MiB）。
- 适配器永远请求 `frame=file`，只把 `path` 放进 `capture.image.path`；不得内联/base64/复制图像。
- Keel 不把图像 base64 塞进模型上下文；使用路径/引用或独立图像上传通道。
- 禁止 OCR：Desk 不建 OCR 管线、不做 OCR fallback、不根据像素猜控件。

## 11. `computer-adapter/0.1` CLI 适配器

### 11.1 调用形态

Keel `keel.computer-use` sidecar 只允许三种 argv：

```text
desk-cu exec -
desk-cu status --json
desk-cu grant show|requests|apps --json
```

- `exec -`：从 stdin 读**恰好一个** JSON 命令对象，stdout 只输出**一个** ActionReply；stderr 只放人读日志。
- `status --json` / `grant ... --json`：不读 stdin，stdout 输出一个 JSON 文档。
- 退出码：`0` 成功（`ok:true`）；`1` 结构化 `ok:false` 回执；`2` stdin 非 JSON 对象或已知命令的参数非法（仍输出完整 ActionReply）。协议解析失败不得伪装成成功。
- 适配器环境（Keel 通过 `KEEL_CU_ENV_ALLOW` 放行）：
  - `DESK_CU_ENDPOINT`：覆盖发现文件。
  - `DESK_CU_TOKEN_FILE`：包含 Bearer token 的文件（推荐；Keel 写 `0600`）。
  - `DESK_CU_TOKEN`：直接 token（仅测试，禁止写进日志）。
  - `DESK_CU_REQUEST_TIMEOUT_MS`：默认 60000。
- 适配器不继承 Keel 的 provider key、数据库 URL、隧道 token；sidecar 的环境白名单已经保证这一点。Keel 若通过环境变量传 endpoint/token 文件，必须把对应变量名加入 `KEEL_CU_ENV_ALLOW`（如 `DESK_CU_ENDPOINT,DESK_CU_TOKEN_FILE`）。

### 11.2 `exec -` 命令映射

命令名沿用 `computer-adapter/0.1` 参考面；Desk 只实现下表，未列出的返回 `UNSUPPORTED_CAPABILITY`（不静默降级）。

| 参考命令 | Desk 调用 | 映射 |
|---|---|---|
| `observe.capture` | `POST /observe` | `mode=vision` → `frame=file`；`mode=som` 或 `mode=ax` → `frame=none` + `semantic=auto`；`target.{bundle_id,pid,window_id,title}` → `window`/`app` |
| `observe.ax_read` | `GET /snapshots/{id}` | 按 `snapshot_id` 取语义快照，按 `index`/`ref` 读白名单属性；敏感值返回掩码/拒读 |
| `observe.ax_query` | `GET /snapshots/{id}` | 在快照元素中按 `role`/`title_contains`/`path_contains` 过滤，≤20 命中 |
| `observe.ax_poll` | — | `UNSUPPORTED_CAPABILITY`（v1 无 AX 订阅面） |
| `observe.diff_start` / `diff_stop` | — | `UNSUPPORTED_CAPABILITY`（v1 无 diff 事务） |
| `act.ax.click` | `POST /act` | `type=click`、`target.ref`、`click_count=count`、`backend=uia_pattern`；Profile 未启用 UIA 时拒绝 |
| `act.ax.set_text` | `POST /act` | `type=set_value`、`target.ref`、`text`、`backend=uia_pattern` |
| `act.ax.perform` | `POST /act` | `type=invoke`、`target.ref`、`pattern=action`、`backend=uia_pattern` |
| `act.vision.click` | `POST /act` | `type=click`、point 目标、`button`；`delivery=background` v1 不支持（返回 `UNSUPPORTED_CAPABILITY`），`foreground` 可用 |
| `act.vision.type` | `POST /act` | `type=type_text`、`text` |
| `act.vision.key` | `POST /act` | 单键 → `type=press`；`+` 组合 → `type=hotkey` |
| `act.vision.drag` | `POST /act` | `type=drag`、`from`/`to` |
| `act.vision.scroll` | `POST /act` | `type=scroll`、`direction`、`amount`、`at` → point |
| `meta.wait` | 本地等待 | `seconds` 钳到 0..30；返回 `detail.waited_ms`，调用方必须重新 observe |
| `meta.capabilities` | `GET /meta` | 组装 ActionReply；`detail.capabilities` 含 provider/backend 可用性；**不输出 `app_scope`**（缺失=unverified，不是 unsupported） |
| `fde2e.request_control` / `release_control` | — | `UNSUPPORTED_CAPABILITY`（v1 无审批 UI；用户接管由本机处理） |
| `batch_run` / `intent_run` | — | `UNSUPPORTED_CAPABILITY`（批/意图归 Keel，Desk 只做单动作 + 宏） |

- `observe.capture mode=som|ax`、`observe.ax_read`、`observe.ax_query` 都要求 Desk 返回非空 `semantic`；若该 Profile 未启用 UIA/CDP，适配器返回 `UNSUPPORTED_CAPABILITY`，不得用空元素表伪装成功。
- `act.vision.*` 省略 `delivery` 时按 `foreground` 处理（Desk v1 会置前并在回执标 `window_activated`）；显式 `delivery=background` 返回 `UNSUPPORTED_CAPABILITY`。
- 命令名不在参考面封闭 union 内：`E_EXECUTION`（解析层拒绝，零副作用），退出码 1；已知命令但参数形状非法：`INVALID_ARGS`，退出码 2；参考面有但 Desk v1 未实现：`UNSUPPORTED_CAPABILITY`，退出码 1。
- `KEEL_CU_TIMEOUT_MS` 必须大于本次 Desk 动作预算并留出进程启动/回执时间；宏动作（最长 120s）建议至少 140000，否则 sidecar 会先杀进程，回执变成 `delivery_uncertain`。

坐标映射：

- 参考面 `space:"normalized_1000"` → Desk `normalized_0_1`：除以 1000。
- 参考面 `space:"pixels"` → 必须带 `snapshot_id`；适配器用该快照的 `capture_bounds` 反算为 `normalized_0_1`，再交给 Desk 换算成物理坐标。没有快照时返回 `STALE_TARGET`，不猜。
- 参考面 `element{snapshot_id,index,token}` → Desk `target.ref`；适配器把 `index`/`token` 映射为 Desk 返回的元素 `ref`。

### 11.3 ActionReply 构造

适配器输出必须包含完整信封（字段可空但键存在）：

```json
{
  "id": "cmd-01J9Z3A1Q7",
  "protocol": "computer-adapter/0.1",
  "ok": true,
  "action": "act.vision.click",
  "message": "click delivered",
  "capture": {
    "snapshot_id": "snap_01J9Z3A1R2",
    "mode": "vision",
    "window_id": 12345,
    "n_elements": 0,
    "image": { "path": "C:\\...\\cu\\frames\\snap_01J9Z3A1R2.jpg", "width_px": 1280, "height_px": 832 },
    "complete": true,
    "truncated": false,
    "subtree_truncated": false,
    "nodes_observed": null
  },
  "verified": true,
  "effect": "confirmed",
  "escalation": null,
  "path": "desk_input",
  "code": null,
  "retryable": false,
  "disposition": { "delivery": "delivered_verified", "retry": "unsafe" },
  "detail": {
    "desk": {
      "request_id": "9a1f...",
      "action_id": "act_01J9Z3A1Q7",
      "profile_id": "wechat",
      "profile_version": 3,
      "delivery": "delivered_verified"
    },
    "before": { "snapshot_id": "snap_01J9Z2Y8V3", "snapshot_version": 184 },
    "after": { "snapshot_id": "snap_01J9Z3A1R2", "snapshot_version": 185 }
  }
}
```

映射规则：

- `capture` = Desk `after` 快照；`capture.image.path` 只放路径；没有帧时 `image:null`。`detail.before` 保留 before 元数据（参考面只有一个 `capture`，不能丢 before）。
- `verified` = `verification.ok === true`；无断言/无法验证时为 `false`。
- `effect` 直接取 Desk `effect`。
- `path` 取 Desk `backend`（`desk_input` / `desk_macro` / `uia_pattern` / `cdp`）。
- `disposition.delivery` 直接取 Desk `delivery`；`disposition.retry`：`not_delivered` → `safe`，其余 → `unsafe`。
- `retryable` = Desk `retryable` 且 `delivery=not_delivered`。
- `code`：成功为 `null`；失败按 §11.4 映射。
- `id`：优先用命令里的 `id`，否则生成 `cmd-<ULID>`。
- `capture.mode`：`vision`（有图）/`som`/`ax`（语义）/`none`。

### 11.4 Desk 错误 → 参考错误码

| Desk `error.code` | 参考 `code` | 备注 |
|---|---|---|
| `invalid_argument` / `invalid_profile` | `INVALID_ARGS` | 解析/参数层拒绝 |
| `stale_snapshot` / `not_found`（快照） | `STALE_TARGET` | 重新 capture |
| `target_not_found` | `E_OFFLINE` | 窗口/应用已关闭；只读不排队 |
| `profile_mismatch` | `INVALID_ARGS` | 调用方断言与 pin/解析结果不符 |
| `geometry_changed` | `GEOMETRY_CHANGED` | 重新 observe |
| `input_denied` | `INPUT_REFUSED` | 前台/所有权不满足；可带 `escalation.recommended="foreground"` |
| `user_takeover` / `stopped` | `E_STOPPED` | 停止注入；不重试 |
| `permission_denied` / `unauthenticated` / `permission_missing` | `E_PERMISSION_MISSING` | 权限/scope/凭据缺失 |
| `backend_unavailable`（窗口关闭） | `E_OFFLINE` | 只读不排队 |
| `unsupported_capability` / `backend_not_allowed` | `UNSUPPORTED_CAPABILITY` | 未实证/未启用 |
| `verification_failed` | `E_EXECUTION` | `verified:false`、`effect:"suspected_noop"` |
| `timeout` | `E_TIMEOUT` | `delivery` 按回执 |
| `payload_too_large` / `frame_too_large` | `E_EXECUTION` | 消息说明上限 |
| `internal` | `E_INTERNAL` | 不泄露堆栈 |
| 服务不可达（连接拒绝/无 endpoint） | `E_OFFLINE` | `not_delivered` + `safe`，可重试 |
| 请求已发出后断连 | `ACTION_OUTCOME_UNKNOWN` | `delivery_uncertain` + `unsafe`，禁止盲重放 |

- 上述映射的 `ok:false` 是执行核判决，**不得**在信封里加 `source`；`source` 只用于适配器自身无法得到本地事实（如 `status` 时服务不可达）。
- 权限/所有权拒绝不得标成可重试，也不得在未授权时重试硬闯。

### 11.5 `status --json`

```json
{
  "binding": {
    "bound": true,
    "status": "bound",
    "profile_id": "desk-local-cu",
    "endpoint": "http://127.0.0.1:51342",
    "bound_at": "2026-12-18T08:01:00Z"
  },
  "tcc": {
    "platform": "windows",
    "items": [
      { "id": "screen_capture", "state": "ok" },
      { "id": "uia", "state": "ok" },
      { "id": "input_injection", "state": "ok" }
    ],
    "blocking_missing": [],
    "unproven": false
  },
  "stopped": { "stopped": false, "epoch": 3, "residuals": 0, "active_intents": [] },
  "version": { "package": "0.1.0", "protocol": "computer-adapter/0.1", "contract": "1" },
  "ts": 1766044860.0
}
```

- `binding.status`：`bound` / `unpaired` / `revoked`。未配对不报错，如实返回 `bound:false`。
- `tcc` 是 Windows 权限姿态（屏幕采集、UIA、输入注入），不是 macOS TCC；`state` 取 `ok|missing|blocked|unknown`，无法实证时 `unproven:true`，不猜。
- `stopped` 来自服务全局停止闸门；`epoch` 递增。
- 服务不可达：stdout 输出 `{"ok":false,"code":"E_CU_CLI_UNAVAILABLE","message":"...","source":"desk-cu-adapter"}`，退出码 1；消费方据此判为“没拿到本地事实”，不是动作失败。
- 版本事实由 `status --json` 的 `version` 携带，不依赖 `--version` 文本解析。

### 11.6 `grant show|requests|apps --json`

Desk v1 没有审批/申请台账，三个资源都是**只读事实**，不提供批准/撤权/投递：

- `grant show`：

```json
{
  "bindings": [
    {
      "profile_id": "desk-local-cu",
      "profile_name": "Desk CU",
      "base_url": "http://127.0.0.1:51342",
      "app_scope": null,
      "list_view": { "granted": false, "entries": null, "updated_at": "", "cause": "" },
      "pending_requests": 0
    }
  ]
}
```

未配对返回 `{"bindings":[]}`。

- `grant requests`：`{"requests":[]}`。v1 没有待审批请求；空集是事实，不是“不支持”。
- `grant apps`：`{"platform":"windows","apps":[...],"windows":[]}`；`apps` 来自 Profile 注册表：

```json
{
  "platform": "windows",
  "apps": [
    { "source": "profile", "kind": "exe", "locator": "exe:WeChat.exe", "display": "wechat" },
    { "source": "profile", "kind": "exe", "locator": "exe:chrome.exe", "display": "browser" }
  ],
  "windows": []
}
```

- 未配对/服务不可达：空集或 `ok:false` 可读错误；不得伪造授权。
- `source:"profile"` 是 Desk 新增的只读来源值（参考面只有 `installed`/`window`）；消费方应容忍未知 `source`，不得据此判为不支持。
- 未知资源：`INVALID_ARGS`，退出码 2，不转发给服务。

## 12. 跨仓责任边界

| 能力 | Desk | Keel |
|---|---|---|
| 像素帧、窗口/显示器/DPI 元数据 | 提供 | 消费 |
| 语义观测（CDP/UIA） | 提供，按 Profile 显式启用 | 消费 |
| 模型 Provider（视觉大模型/Jev/本地小视觉模型） | 不调用、不持有凭据 | 调用、持有凭据、编排 |
| 归一化 bbox/动作 | 接收并换算、边界校验 | Provider 输出后原样传入 |
| 键鼠/宏/UIA/CDP 执行 | 执行、验证、输入释放 | 不直接注入 |
| App Profile 存储/版本/回滚 | 权威存储 | 通过 API 读写（`configure_cu`） |
| 配对 token 签发/轮换/撤销 | 权威 | 客户端：配对、存储、轮换、注入适配器 |
| `user_takeover`/`stop` | 产生事件 | 消费并取消 Captain/Team 动作 |
| 任务 pin | 按 `task_id` 固定 Profile 版本 | 每个任务使用稳定 `task_id` |
| `computer-adapter/0.1` | 提供 `desk-cu` 适配器 | 现有 `keel.computer-use` sidecar 唯一工具面 |
| 批/意图/队长编排 | 不做 | Captain/Team 负责 |

### 12.1 `configure_cu` 幂等与补偿

Keel OwnerBot 的 `configure_cu` 通过 profiles API 初始化/更新 Desk 默认项，必须遵守：

1. 先 `GET /cu/v1/profiles` 读取当前 `revision`。
2. 每个 Profile 用 `PUT /cu/v1/profiles/{id}`，`mode:"ensure"`，`expected_revision` 为上一步读到的修订，`idempotency_key` 用确定性值（如 `configure_cu:<run_id>:<profile_id>`）。
3. `409 revision_conflict`：重新读取、重算 `expected_revision` 后重试（最多 3 次）；冲突不缓存，不能拿旧键硬撞。
4. 任一步失败：记录 `before/after/actor` 审计；补偿顺序为**先 Desk 后 Keel**：
   - `POST /cu/v1/profiles/rollback` 到 `configure_cu` 开始前的 `revision`（生成新修订，内容恢复；不复用旧版本号）；
   - 若起始修订已被 history 窗口裁剪，改用开始时捕获的完整 before 文档做 `PUT`（`mode:"apply"`、当前 `expected_revision`），再回滚 Keel；
   - 再回滚 Keel 自身配置；
   - 返回可读失败与审计，不伪成功。
5. Desk 不可用：返回 `desk_unavailable` 可读状态；不得写入 Keel 配置后声称成功。
6. 重复执行：同一 `run_id` 的幂等键 + `mode:"ensure"` 保证不重复创建；返回 `changed:false` 或相同版本。

注意：OpenSpec 中“恢复 Desk Profile 到 previous version”在本契约中落实为“回滚到 previous revision 的内容、作为新修订写入”；版本号单调递增是既有 registry 语义，不能被解释为复用旧版本号。

OwnerBot 的默认 Harness MUST 排除 `computer_use` 等 CU 执行工具；`configure_cu` 只做配置初始化，不能替代 Captain 执行屏幕/键鼠动作。

### 12.2 凭据与数据边界

- Desk 不接收、不存储 Keel 的 Provider key；帧/语义数据只经回环 API 或本机文件交给 Keel。
- Keel 不把 token 写进日志、模型上下文、CU 命令对象或 ActionReply。
- 剪贴板事件只给元数据；v1 不提供剪贴板内容读取（见 §14）。
- 动作文本（`type_text`/`set_value`）可能含敏感信息；Desk 日志只记录长度/哈希，不记录正文。

## 13. 契约测试与验收

双方共享同一组 fixture；实现完成前，契约测试至少覆盖：

1. **鉴权**：无 token/错 token/已撤销 token → 401；缺 scope → 403；撤销后 SSE 断开；token 不出现在日志。
2. **配对**：配对码单次使用、10 分钟过期、限速、错误码不泄露细节。
3. **observe**：返回 `snapshot_id/version`、窗口/显示器/DPI/缩放、帧三种模式；default/微信 Profile `semantic=null` 且不探测 UIA；越界 region 拒绝。
4. **act**：归一化 bbox 换算、越界拒绝、过期快照 `stale_snapshot`、`verification_failed` 为失败、before/after、`delivery` 语义。
5. **幂等**：同键重放不二次点击、返回同一回执；同键不同体冲突；in-flight 409。
6. **接管/停止**：按键/拖拽中途停止释放输入；接管后 act 拒绝；SSE 事件到达。
7. **Profile**：`expected_revision` 冲突、`ensure` no-op、回滚版本单调、default UIA 拒绝、`uia_pattern` 无 UIA 拒绝、任务 pin 不受热更新影响。
8. **适配器**：三种 argv、ActionReply 信封完整、`exec -` 退出码 0/1/2、`status/grant` 形状、截图只留路径、未实现命令返回 `UNSUPPORTED_CAPABILITY`。
9. **内存**：8 MiB 响应上限、2 MiB inline 上限、5000 节点上限、适配器不内联图像。
10. **联合**：Keel sidecar 通过 `KEEL_CU_BIN=desk-cu` 跑 `computer_use`/`computer_capabilities`/`computer_status`/`computer_grant`；Desk 不可达时返回可读错误而非伪成功。

## 14. 未冻结项（Open questions）

以下不影响 v1 已冻结字段/端点，但实现前需定稿；未定稿前按本文默认值执行：

1. **帧最终编码**：v1 固定 JPEG（默认）/PNG；是否增加 WebP、原始 BGRA、或复用 engine H.264 帧作为 CU 观测输入，待评测后定。帧格式新增只允许在 v1 增加可选枚举，不改变现有语义。
2. **CDP 端口探测**：Chrome/Edge 远程调试端口发现、用户数据目录冲突、多标签/iframe 映射、文件对话框回退，待 Chrome/Edge 实机定稿。
3. **UIA 细节**：COM 线程模型、跨进程/权限级别（UIPI）、密码字段遮蔽规则、对监听 UIA 应用完全不探测的实机验证。
4. **事件源**：WinEventHook 具体 hook 集合、焦点/前台轮询频率、剪贴板监听方式；payload 已冻结，源可替换。
5. **多屏/混合 DPI**：DWM 扩展边界、窗口阴影、跨屏窗口、每显示器缩放切换的验收矩阵。
6. **token 存储加固**：v1 用用户级 ACL 文件 + SHA-256 摘要；是否上 DPAPI、是否支持多用户/RDP 会话隔离，待安全红队定。
7. **`grant apps` 的真实应用枚举**：v1 只从 Profile 注册表派生；是否枚举已安装应用/窗口，待产品需要。
8. **审批/接管 UI**：v1 只有本机 CLI/热键停止与恢复，没有 HTTP 审批面；`fde2e.request_control` 适配器返回 `UNSUPPORTED_CAPABILITY`。
9. **宏 DSL 最小字段集**：参数 schema、前置条件、步骤、后置验证的具体表示，由 Desk 宏引擎任务定稿；本文只冻结 `macro:{name,params}` 的调用面。
10. **剪贴板内容读取**：v1 事件只给元数据；是否新增受 scope 保护的读取端点，待隐私评审。
11. **远程 Keel**：需要另立安全桥 change；v1 明确不做，不因配置缺失静默暴露局域网。
12. **固定端口/服务发现**：v1 用动态端口 + `endpoint.json`；是否同时支持固定端口供受限环境使用，待运维定。

## 附录 A. 端点总表

| 方法 | 路径 | 鉴权 | scope | 说明 |
|---|---|---|---|---|
| GET | `/cu/v1/health` | 否 | — | 就绪/版本/停止状态（无敏感信息） |
| POST | `/cu/v1/pair/claim` | 配对码 | — | 用一次性码换取 token |
| POST | `/cu/v1/auth/rotate` | Bearer | 当前 token | 轮换当前 token |
| POST | `/cu/v1/auth/revoke` | Bearer | 当前 token | 撤销当前 token |
| GET | `/cu/v1/meta` | Bearer | 任意 | 版本、能力、Profile revision、token id |
| POST | `/cu/v1/observe` | Bearer | `cu.observe` | 观察 |
| GET | `/cu/v1/snapshots/{snapshot_id}` | Bearer | `cu.observe` | 取快照元数据/语义（`?frame=file` 或 `?frame=none`） |
| GET | `/cu/v1/frames/{snapshot_id}` | Bearer | `cu.observe` | 流式取帧字节 |
| POST | `/cu/v1/act` | Bearer | `cu.act` | 动作 + 验证 |
| GET | `/cu/v1/events` | Bearer | `cu.events` | SSE |
| GET | `/cu/v1/profiles` | Bearer | `cu.profile.read` | 读文档 |
| GET | `/cu/v1/profiles/{id}` | Bearer | `cu.profile.read` | 读单条 |
| GET | `/cu/v1/profiles/history` | Bearer | `cu.profile.read` | 修订摘要 |
| GET | `/cu/v1/profiles/examples` | Bearer | `cu.profile.read` | 内置示例 draft |
| PUT | `/cu/v1/profiles/{id}` | Bearer | `cu.profile.write` | 新增/更新（`apply`/`ensure`） |
| DELETE | `/cu/v1/profiles/{id}` | Bearer | `cu.profile.write` | 删除 |
| POST | `/cu/v1/profiles/rollback` | Bearer | `cu.profile.write` | 回滚为新修订 |
| GET | `/cu/v1/tasks/{task_id}` | Bearer | `cu.act` 或 `cu.observe` | 查 pin |
| DELETE | `/cu/v1/tasks/{task_id}` | Bearer | `cu.act` | 释放 pin |

## 附录 B. 最小端到端示例（Keel 视角）

```text
1. 读 endpoint.json → base_url
2. POST /pair/claim {code,...} → token（存 Keel 用户级存储）
3. GET /profiles → document.revision=12
4. PUT /profiles/wechat {expected_revision:12, mode:"ensure", ...} → changed true/false
5. GET /events（SSE，fetch）→ 订阅 window/focus/user_takeover/stop/profile_changed
6. POST /observe {task_id, app:{exe:"WeChat.exe"}, options:{frame:"file"}} → snapshot_id, frame.path
7. Keel 调视觉 Provider（Provider 凭据只在 Keel）→ {action:"click", bbox:{x,y,w,h}}（0..1）
8. POST /act {task_id, idempotency_key, snapshot_id, action:{type:"click", target:{kind:"bbox",...}}}
   → before/after、verification、delivery
9. 收到 user_takeover/stop → 取消 Captain/Team 动作，不再 act
10. sidecar 侧：KEEL_CU_BIN=desk-cu；computer_use → desk-cu exec - → ActionReply 原样返回
```

本契约的“完成”口径：双方按 §13 跑通契约测试；Desk 实现 `desk-cu` 服务与适配器；Keel 用现有 sidecar 完成一次真实任务并通过 A/B/C 复核。
