# CDP Provider（浏览器语义观测与 DOM 动作）

> 范围：`desk-ai-native-cu-kernel` 任务 3.2（只读观测）。任务 4.3 在同一 `go/internal/cu/cdp` 包增加可选的结构化 DOM 动作子集，见 `docs/cu-action-backends.md`；**观测路径**仍不调用模型、不做 OCR、不截屏、不把整图 base64 放进内存，也不注入坐标。
>
> 实现：`go/internal/cu/cdp`；接入：`POST /cu/v1/observe` 的 `semantic` 字段。

## 1. 启用条件：只有 Profile 显式声明才启用

CDP **只**在命中的 App Profile 的 `observe` 链包含 `"cdp"` 时调用：

```json
{
  "id": "browser",
  "match": { "exe": ["chrome.exe", "msedge.exe"] },
  "observe": ["cdp"],
  "act": ["desk_input", "desk_macro"]
}
```

- `default`、微信、未匹配应用及其他 Profile **不会**探测 CDP；它们不会发起 `/json/version`、`/json/list` 或任何 WebSocket 连接。
- `options.semantic = "none"` 时即使 Profile 含 `cdp` 也不调用。
- 像素 Provider 仍是帧源：即使 `observe` 只有 `["cdp"]`，`observe` 仍返回像素帧/窗口/显示器/DPI 元数据；`observers` 为 `["pixel","cdp"]`。
- 语义层失败（调试端口未开、连接失败、超时、页面无可用 DOM）不阻塞像素观测：HTTP 仍为 `200`，`semantic: null`，`observers` 只含实际成功的 Provider。依赖语义的 CLI 命令（如 `observe.capture mode=ax`）会按现有契约返回 `UNSUPPORTED_CAPABILITY`。
- 同一 Profile 同时声明 `cdp` 与 `uia` 时按 `docs/cu-provider-composition.md` 组合：两个 Provider 都会在共享语义预算内被调用；所有 v1 字段（`provider`/`generation`/`elements`/`nodes_observed`/`complete`/`truncated`/`limitations`/`root`/`focus` 及 `tabs`/`frames`/`scroll`）等于首个成功贡献者，全部贡献者数据只进入 additive `composed:true`/`providers`/`provider_payloads`/`all_elements`/`focuses`/`generations` 等；ref 前缀分别为 `<snapshot_id>:cdp:` 与 `<snapshot_id>:uia:`。一个失败只降级该 Provider，全部失败才返回 `semantic:null`，不伪造数据。

## 2. Chrome/Edge 调试端口、用户目录与启动方式

CDP 端点来自浏览器进程的远程调试端口。Chrome/Edge 默认**不**开启；必须显式启动：

```powershell
# Chrome
& "$env:ProgramFiles\Google\Chrome\Application\chrome.exe" `
  --remote-debugging-port=9222 `
  --remote-debugging-address=127.0.0.1 `
  --user-data-dir="$env:LOCALAPPDATA\fde2e-desk\chrome-cdp-profile"

# Edge
& "$env:ProgramFiles (x86)\Microsoft\Edge\Application\msedge.exe" `
  --remote-debugging-port=9222 `
  --remote-debugging-address=127.0.0.1 `
  --user-data-dir="$env:LOCALAPPDATA\fde2e-desk\edge-cdp-profile"
```

要点：

- **独立用户目录**：`--user-data-dir` 必须指向 Desk 专用目录。Chrome 新版本对默认用户目录开启远程调试有限制；同时可避免与用户日常浏览器实例/配置冲突。不要复用正在运行的个人浏览器实例。
- **已有实例**：如果浏览器已经在运行且没有带调试参数，再次启动同用户目录通常不会开启端口；需要先完全退出该实例，或使用独立用户目录启动新实例。
- **端口**：常用 `9222`（Chrome）与 `9223`（Edge/第二实例）。`desk-cu` 默认依次探测 `127.0.0.1:9222`、`:9223`；可用 `DESK_CU_CDP_PORTS` 覆盖。
- **绑定回环**：必须使用 `--remote-debugging-address=127.0.0.1`（或保持默认回环）。调试端口等价于浏览器的完全控制面，**禁止**绑定 `0.0.0.0`、禁止端口映射/隧道/公网暴露，也不需要为它开放防火墙入站。
- **安全**：调试端口没有认证。任何能连上该回环端口的本机进程都可控制浏览器。使用专用、低权限、无个人凭据的浏览器 Profile；任务结束后可关闭该浏览器实例。
- **Windows 11 首期**：Keel 与 Desk 同机；远程 Keel 不在本期范围。

## 3. 端点配置与发现

优先级：

1. `DESK_CU_CDP_ENDPOINT`：显式端点，例如 `http://127.0.0.1:9222`。设置后不再探测端口。
2. `DESK_CU_CDP_PORTS`：逗号/分号/空格分隔的端口列表，例如 `9222,9223`。仅当未设置显式端点时使用。
3. 默认 `9222,9223`。

约束（启动时校验，失败即配置错误）：

- 只接受 `http://`，主机必须是 `127.0.0.1`、`::1` 或解析结果全部为回环的 `localhost`，且必须带显式端口。
- 不跟随跨主机/非回环重定向；HTTP 客户端禁用代理。
- `/json/list` 返回的 `webSocketDebuggerUrl` 只接受 `ws://` 回环地址；非回环地址直接拒绝，不降级、不猜测。
- 端点发现只发生在 Profile 显式启用 `cdp` 的 `observe` 中。
- 多浏览器：探测会读取 `/json/version` 的 `Browser` 并按窗口 exe 归类（`chrome.exe`/`chromium.exe` → Chrome，`msedge.exe` → Edge）。Chrome 与 Edge 同时开启时只选择与窗口 exe 对应的端点；无法确认时 `semantic:null`（fail closed），绝不借用另一个浏览器的 DOM。显式 `DESK_CU_CDP_ENDPOINT` 由用户负责指向正确浏览器。
- 目标 tab：窗口 title hint 与 tab title 会做规范化双向包含匹配（去掉 “ - Google Chrome”/“ - Microsoft Edge” 等后缀）；URL/domain hint 作为硬过滤，匹配不到即 fail closed，不回退到 `/json/list` 第一项。多候选时优先 `document.visibilityState="visible"`（并尽量 `document.hasFocus()`）的 active tab；无法确认时按 `/json/list` 顺序取第一项。

相关环境变量会由 agent 白名单透传给 `desk-cu`：`DESK_CU_CDP_ENDPOINT`、`DESK_CU_CDP_PORTS`。

## 4. 快照结构

`semantic` 在契约字段外增加 CDP 专用字段（消费方可忽略未知字段）：

```json
{
  "provider": "cdp",
  "snapshot_id": "snap_...",
  "complete": true,
  "truncated": false,
  "nodes_observed": 42,
  "generation": "cdp_18f...",
  "root": { "ref": "snap_...:e0", "role": "document", "name": "Example App" },
  "tabs": [
    { "target_id": "...", "title": "Example App", "url": "https://example.com/app", "type": "page", "active": true }
  ],
  "frames": [
    {
      "frame_id": "F-main", "url": "https://example.com/app", "name": "main",
      "loader_id": "L1", "main": true, "observed": true, "coordinate_space": "capture",
      "scroll": { "frame_id": "F-main", "x": 0, "y": 120, "viewport_width": 1280, "viewport_height": 720, "document_width": 1280, "document_height": 2400 }
    }
  ],
  "scroll": { "frame_id": "F-main", "x": 0, "y": 120, "viewport_width": 1280, "viewport_height": 720, "document_width": 1280, "document_height": 2400 },
  "focus": { "ref": "snap_...:e3", "frame_id": "F-main", "bounds": { "space": "normalized_0_1", "x": 0.1, "y": 0.2, "w": 0.3, "h": 0.04 } },
  "elements": [
    {
      "ref": "snap_...:e3", "frame_id": "F-main", "role": "textbox", "name": "搜索", "value": null,
      "bounds": { "space": "normalized_0_1", "x": 0.1, "y": 0.2, "w": 0.3, "h": 0.04 },
      "states": ["enabled", "focusable", "focused"],
      "actions": ["click", "set_value"],
      "scroll": null
    }
  ],
  "limitations": ["file_dialog", "native_popup", "browser_chrome"]
}
```

- `ref` 是不透明字符串，但当前实现带 snapshot 前缀（单 Provider 为 `<snapshot_id>:e3`；混合链为 `<snapshot_id>:cdp:e3`），因此旧快照的 ref 不会在新快照中“碰巧”命中；`act` 收到其他快照的 ref 返回 `410 stale_snapshot`（`details.reason="stale_ref"`）。同一快照的 `GET /snapshots/{id}` 返回相同 ref。
- `bounds` 统一为相对 `capture_bounds` 的 `normalized_0_1`；用 `target.bounds`/`capture_bounds` 反算物理坐标。嵌套 iframe 内的元素当前**不提供全局 bounds**，而是 `bounds=null` 且 `states` 含 `frame_local`、对应 frame 的 `coordinate_space="frame_local"`；iframe 内偏移的精确换算留待任务 5.1 实机验收，避免给出错误全局坐标。
- `tabs[].active` 是 best-effort 浏览器 active 状态，不是“观察器选择了这个 tab”；无法确认时为 `false`。
- `scroll` 顶层为主框架；`frames[].scroll` 为各框架；`elements[].scroll` 为可滚动元素自身。
- 密码输入框 `value` 恒为 `null`，`states` 标 `sensitive`。
- `complete=false` / `truncated=true` 表示节点/框架/载荷预算被截断；已观察部分仍可用，不伪造未观察节点。
- 主框架 `Runtime.evaluate` 失败或页面 DOM 不可用时，Provider 返回错误，`observe` 的 `semantic` 为 `null`（不会返回 `provider:"cdp"` + 空元素表）。
- `limitations` 固定说明 CDP 看不到的能力（见第 6 节）。

### 4.1 坐标换算

DOM 返回的是视口 CSS 像素；窗口 `target.bounds` 是 Windows 物理像素。Provider 使用：

```text
inner/outer 窗口尺寸 + screenX/screenY + devicePixelRatio
  → 元素物理坐标 → 相对 capture_bounds 的 0..1
```

浏览器 chrome（标题栏、标签栏、地址栏）高度用 `outerHeight - innerHeight` 近似，水平方向按两侧均分近似。浏览器缩放、侧边栏、多屏/混合 DPI 的精确矩阵由任务 5.1 的 Chrome/Edge 实机验收定稿；在此之前该换算是确定性近似，不会用 OCR/像素猜测补齐。

## 5. 快照失效与重锚定

- 快照 30 秒过期、目标窗口几何变化或窗口切换时按现有契约失效。
- CDP 额外报告 `generation`：由 frame tree 的 `frameId/parentId/loaderId/url/name` 计算。主框架导航、iframe 增删/重载都会改变 generation。
- `act` 引用带 CDP generation 的快照时，服务会只读重查一次 `Page.getFrameTree`：
  - generation 变化 → `410 stale_snapshot`（`details.reason = "semantic_generation_changed"`，`details.provider = "cdp"`），不注入输入，必须重新 `observe`；
  - 重查失败（浏览器已关闭/调试端口断开）→ `410 stale_snapshot`（`details.reason = "semantic_generation_unavailable"`，`details.provider = "cdp"`），同样不注入输入；不能确认页面未变化时 fail closed。
- 混合链（同时声明 `cdp` 与 `uia`）时，`act` 会按声明顺序复查**所有贡献 Provider** 的 generation；任一个变化/不可用都返回 `410` 并阻止输入。详见 `docs/cu-provider-composition.md`。

## 6. 文件对话框与原生弹窗限制（严重）

CDP 只覆盖**网页内容**。以下操作不在 DOM 内，`semantic` 永远看不到，必须回退：

- 文件选择/保存对话框（`<input type=file>` 弹出的是 OS 原生窗口）
- 打印预览/打印对话框
- HTTP 认证、证书选择、权限/定位/摄像头/麦克风提示
- 下载 shelf、"另存为"、外部协议（`mailto:`/自定义 scheme）确认
- 原生右键菜单、扩展弹窗、浏览器设置页部分区域
- DevTools、标签栏/地址栏/书签栏等浏览器 chrome
- Windows UAC/安全桌面、其他应用的原生窗口

回退口径：

1. 浏览器 Profile 的 `act` 保持 `desk_input`/`desk_macro`；文件对话框用像素观测 + Desk 键鼠处理，或由用户接管。
2. 不得把 CDP 快照当作全应用语义单点；`semantic.limitations` 已显式列出 `file_dialog`、`native_popup`、`browser_chrome`。
3. 不使用 OCR 或像素猜测伪造控件；不承诺识别不可见/原生窗口的语义。

## 7. 有界负载、超时与错误

- 默认 `max_nodes=1000`，硬上限 5000（沿用契约）；`nodes_observed` 包含 root，元素预算为 `max_nodes-1`，因此不会超过请求上限。节点/文本/框架数超限时截断并置 `complete=false`/`truncated=true`。
- 单字段文本（name/value/url/title）截断到 512 字符；frame tree 最多处理 50 个框架。
- 单次语义 HTTP/WS 载荷上限 8 MiB；超过返回内部 `ErrPayloadTooLarge`，不截断单个 JSON 字节、不把部分帧当成功语义。
- 整个 `observe` 响应（frame 元数据 + monitors + 语义 + inline frame）上限 8 MiB。超限时按 elements → frames → tabs → scroll/focus/limitations 顺序裁剪并置 `truncated=true`；仍超限则丢弃语义并移除 `observers` 中的 `cdp`；连基础元数据都超限时返回 `413 payload_too_large`，不返回部分 JSON。
- 语义总内存：snapshot store 默认最多保留 64 MiB 语义载荷；超出时按最旧快照逐出（旧 snapshot_id 失效，不伪造语义），单条语义仍受 8 MiB 上限约束。
- 像素帧在语义观测之后捕获，缩小 frame 与 DOM 快照的状态偏差；导航仍由 generation 复查兜底。
- 超时：HTTP 默认 2s、单条 CDP 命令默认 3s、整次观察默认 5s；服务侧对语义层再包 6s 上限。超时返回内部 `ErrTimeout`，`observe` 仍以像素路径成功。
- 不发送 `Page.captureScreenshot`、`Page.captureSnapshot` 或任何截图/图像命令；CDP 数据只来自 `/json/list`、`Page.enable`、`Page.getFrameTree`、`Page.createIsolatedWorld`、`Runtime.evaluate`。
- `GET /cu/v1/meta` 会在 `capabilities.observers` 广告 `cdp`（静态能力，不打开 socket、不探测任何 Profile）；实际调用仍只在 Profile 显式启用时发生。
- 不做 OCR、不探测 UIA、不自动扫描非 Profile 声明的应用。

## 8. 验证与后续

- 单测/集成测试使用本机 fake CDP HTTP/WebSocket 端点，覆盖：浏览器 Profile 返回 tabs/frames/scroll/refs/bounds；default/微信/未匹配 Profile 零 CDP 请求；Chrome/Edge 双端口按 exe 选择；title/URL/domain hint 双向匹配与不匹配 fail-closed；active tab；iframe frame-local bounds；CDP 不可用/超时/协议错误/redirect/payload-too-large；主框架 DOM 失败 semantic=null；导航后 generation 失效与端口关闭 fail-closed；ref 跨快照 410；负载/响应/语义总内存裁剪；未变化快照 act 成功；混合链按声明顺序合并、单 Provider 失败 partial、所有贡献 Provider generation 均复查、未声明时零调用；真实 `snapshotScript` 在 Node fake DOM 上执行。
- 动作写路径（任务 4.3）只实现结构化 DOM 子集（click/invoke/set_value/scroll），在 ref 所属 frame 内按原始 visible-DOM ordinal + role/name/sensitive 校验后执行；动作脚本与观测脚本共用同一遍历/可见性规则（样式隐藏祖先停止下钻、矩形不可见元素跳过但继续下钻），因此隐藏子树不会造成 ordinal 漂移。仅左键单击可表达，disabled/readonly 返回 typed `unsupported`，select 无匹配 option 时报错而不是清空。不截图、不 OCR、不用坐标。仅在 Profile `act` 链显式包含 `cdp` 且 ref 来自 CDP 快照时可用，详见 `docs/cu-action-backends.md`。
- Chrome/Edge 真实实机验收（多标签、iframe 偏移、文件弹窗回退、滚动/缩放/DPI）属于任务 5.1，尚未完成；本切片不启动可见浏览器、不做真实桌面输入。
- 共享契约 `docs/cu-contract.md` 未做修改；本文件的 CDP 补充字段与行为属于实现细节，消费方应忽略未知字段。
