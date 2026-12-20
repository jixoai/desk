# CU 动作后端：UIA Pattern 与 CDP

> 范围：`desk-ai-native-cu-kernel` 任务 4.3。实现 `go/internal/cu/uia`（Windows UI Automation Pattern 写路径）与 `go/internal/cu/cdp`（结构化 DOM 动作子集），以及服务侧 `act` 的后端路由、错误分类与 Profile 声明的回退。
>
> 本文不改变共享契约 `docs/cu-contract.md`；动作类型/错误码/`fallback.on` 均以契约为准。真实记事本/Office/Chrome/Edge 实机验收仍属于任务 5.1/5.3，本切片只用 fake UIA tree/Pattern source 与 fake CDP 端点验证，不启动真实桌面应用、不做 OCR、不做坐标猜测。

## 1. 启用条件与路由

- 动作后端仍由**任务启动时 pin 的 Profile** 的 `act` 链决定；运行中不切换 Profile 版本。
- 显式 `backend` 必须在该 Profile 的 `act` 链内，否则 `403 backend_not_allowed`；显式后端**不会**在失败后自动换成另一个后端。
- `backend:"auto"` 时：
  - `ref` 目标由 mint 该 ref 的语义 Provider 决定首选后端：`uia` → `uia_pattern`，`cdp` → `cdp`。跨 Provider 的显式后端返回 `400 unsupported_capability`，`details.provider` 为该 ref 的 Provider。
  - `bbox`/`point` 目标仍走 `desk_input`；`macro` 走 `desk_macro`。语义动作（`set_value`/`invoke`）必须带 `ref`，不会偷偷改写成键鼠操作。
  - `uia_pattern` 要求 pin 的 `observe` 含 `uia`；`cdp` 动作要求 `observe` 含 `cdp`（ref 本身即来自该快照）。
- 未声明/未启用 UIA 的 Profile（`default`、微信、未匹配应用）不会初始化 COM、不会调用 `GetCurrentPattern`、不会调用 `ElementFromHandle`。CDP 动作同样只在 Profile 显式声明 `cdp` 且 ref 属于该快照时发生。

## 2. UIA Pattern 后端（Windows）

实现：`go/internal/cu/uia`（只读观测保持不变；写路径为 `ActionSource`）。

### 2.1 支持的动作

| 契约动作 | UIA Pattern | 说明 |
|---|---|---|
| `invoke` | `Invoke`（默认）、`SelectionItem.Select`、`Toggle`、`ExpandCollapse`、`ScrollItem.ScrollIntoView` | `action.pattern` 选择具体 Pattern；缺省 `invoke`。`set_value` 必须使用独立动作，`invoke.pattern="set_value"` 被拒绝，避免无文本清空字段。未知 Pattern 返回 `unsupported`。 |
| `click`（ref） | `Invoke`，退而 `SelectionItem.Select` | CLI `act.ax.click`；仅左键单击可表达；右键/中键/多击返回结构化 `unsupported`，**不**转为坐标点击或静默降级。 |
| `set_value` | `Value.SetValue` | 只对可写 Value Pattern 生效；`readonly` 元素返回 `unsupported`；文本上限 64 KiB。 |
| `scroll`（ref） | `Scroll.Scroll` | `direction` 映射 SmallDecrement/SmallIncrement，未用轴严格使用 `NoAmount=2`（枚举实际值 0..4），`amount` 为重复次数（1..50，带 context 检查）。无 Scroll Pattern 时返回 `unsupported`，由 Profile 决定是否回退键鼠。 |

`type_text`/`press`/`hotkey` 不以 UIA 后端执行：它们本质是键盘输入，仍走 `desk_input`；`type_text` 带 ref 保持结构化 `unsupported`，不伪造 UIA 键盘能力。disabled 元素（快照 `states` 含 `disabled`）的所有 Pattern 动作返回 typed `unsupported`，不会调用 Pattern。

### 2.2 ref 解析与 fail-closed

- 观测按 Control View DFS 顺序给元素编号（root=e0，其后 e1..eN）。动作时 Provider 在同一目标 HWND 上重新遍历同一顺序，取 `eN` 对应的 ordinal，再校验快照中记录的 identity：
  - `role` 必须一致；
  - `automation_id` 优先；否则快照中出现的 `name`/`class_name` 必须各自一致（至少存在一项），没有稳定身份字段的元素 fail closed；
  - `sensitive` 必须一致。
- 没有任何稳定 identity 字段的元素视为不可安全定位，直接 `ErrNoTarget`，不会仅凭位置猜元素。
- 元素缺失、树变化、窗口关闭 → `ErrNoTarget`；服务返回 `410 stale_snapshot`（`details.reason="element_unavailable"`，`details.provider="uia"`），零注入。
- 提权/UIPI/安全桌面 → `uia_blocked`；COM/UIA 不可用或协议失败 → `uia_blocked`；超时 → `timeout`。

### 2.3 敏感字段

- `set_value` 对密码/敏感字段**允许**执行（Value Pattern 是标准自动化路径），但：
  - 动作请求文本只传给 Pattern，不进入结果、`detail`、日志或幂等回执；
  - 回执只保留 `text_length`（既有 `action` echo）与 `detail.sensitive=true`；
  - 观测侧密码值仍恒为 `null`（见 `docs/cu-uia-provider.md`）。
- 错误消息不包含输入文本。

### 2.4 COM 线程模型与并发

- 每次动作 `runtime.LockOSThread()`，在同一线程 `CoInitializeEx(COINIT_MULTITHREADED)`、创建/使用/释放全部 COM 对象，结束后 `CoUninitialize`（沿用既有 MTA/`RPC_E_CHANGED_MODE` 规则）。
- 与观测共用容量 1 的 single-flight gate；动作和观测不会并发调用 COM。Provider 在动作自己的超时后返回 `timeout`；若底层 COM 调用永久挂起，它仍会持有 gate，后续 UIA 观测/动作会在各自超时内 fail closed（不会累积无限 goroutine）。WIN32/UIA 无法强制中断同步 COM 调用，这是与观测路径相同的固有边界。
- Provider 默认动作超时 5s（`uia.DefaultActionTimeout`），服务 `act` 超时仍为最终上限；超时后因无法确认 Pattern 是否已执行，按 `delivery_uncertain` 处理，不重试、不回退。
- 每次 Pattern 调用前检查 context；`scroll` 的每个重复步之间再检查一次。所有 Pattern 接口指针用 `Release()` 恰好释放一次；`SetValue` 的 BSTR 由 `SysAllocString`/`SysFreeString` 管理。

### 2.5 COM vtable / IID

新增实现固定并测试：

- `IUIAutomationElement::GetCurrentPattern` = slot 16；
- `IUIAutomationInvokePattern.Invoke` = 3；`IUIAutomationValuePattern.SetValue` = 3；`IUIAutomationSelectionItemPattern.Select` = 3；`IUIAutomationTogglePattern.Toggle` = 3；`IUIAutomationExpandCollapsePattern` Expand/Collapse/State = 3/4/5；`IUIAutomationScrollPattern.Scroll` = 3；`IUIAutomationScrollItemPattern.ScrollIntoView` = 3；
- Pattern IID 常量见 `com_windows.go`，由 `com_windows_test.go` 固定。
- `GetCurrentPattern` 的 16 字节 `PATTERNID` GUID 按架构分别传递：windows/amd64 走指针（Win64 复合参数约定）；windows/arm64 拆成两个 64-bit word 按值传入（x1/x2），out 指针在 x3。只有这两个发布架构广告/执行 Pattern；其他 Windows 架构 `patternActionsSupported=false`，meta 不广告 `uia_pattern`，若 Profile 仍 pin 了该后端则动作返回 `400 unsupported_capability`（`details.provider="uia"`，不调用 COM/Pattern）。`guidWords` 有跨平台单测，`GOOS=windows GOARCH=arm64` 编译纳入验证。

非 Windows：`ActionsAvailable()` 为 false，meta 不广告 `uia_pattern`，动作同样返回类型化 `400 unsupported_capability`；观测行为不变。

## 3. CDP 动作后端（可选子集）

实现：`go/internal/cu/cdp`（观测保持不变；写路径为 `Provider.Execute`）。

- 只接受快照存储的 loopback `ws://` 页面目标；重新校验 loopback，不跟随跨主机。
- 在 ref 所属 frame 创建独立 world，执行一次自包含 DOM 脚本；动作脚本与观测脚本使用**同一遍历/可见性规则**：样式隐藏（`display:none` / `visibility:hidden|collapse` / `opacity:0`）的祖先停止下钻，矩形不可见元素跳过但继续下钻；因此每个可见元素的 ordinal 与观测完全一致。脚本再按 provider 记录的原始 ordinal 取元素，校验 `role`/`name`/`sensitive`。即使观测阶段因 bounds 归一化失败丢弃了前面的元素，后续 ref 仍保留原始 ordinal，不会错位；此时快照 `complete=false`。元素缺失/identity 变化 → `ErrNoTarget`（`element_missing`）；disabled/readonly/明确不支持 → `ErrNotSupported`。
- 支持的动作：
  - `click`：`element.click()`（仅左键单击；重复/非左键在路由层拒绝）；
  - `invoke`：`action.pattern` 为空/`invoke`/`click` 时 click；`focus`、`select`、`toggle`、`expand_collapse`、`scroll_into_view` 按 DOM 语义执行；不再接受 `set_value`（必须用独立动作）；
  - `set_value`：input/textarea 使用原生 setter，select 只有在匹配到 value/text 的 option 时才写入（否则 `unsupported`，不清空），contenteditable 设文本并派发 `input`+`change`；
  - `scroll`：优先滚动元素自身或最近的滚动祖先，找不到滚动容器时才 `window.scrollBy`；按 `direction`/`amount`（50px × amount）滚动。
- **不**截图、不 OCR、不使用坐标、不写剪贴板、不调用 `Page.captureScreenshot`。
- 密码输入框只返回 `sensitive=true`，不返回值/文本；错误与回执不含 `text`。
- 建 world（`Page.createIsolatedWorld`）阶段失败：表达式未发送、`Injected=false`，可按错误分类/回退。`Page.createIsolatedWorld` 协议/解析错误（含 frame 已不存在）或 ref 缺 frame → `ErrNoTarget` → `element_missing`（`410 stale_snapshot`，`details.reason="element_unavailable"`）；其他发送前失败（端点/连接不可用、无 executionContextId 等）→ `cdp_unavailable`；超时 → `timeout`。表达式发送后（`Runtime.evaluate`）超时、协议错误或结果解析失败：按 `delivery_uncertain` 处理，`Injected=true`，不重试、不回退。
- CDP 只覆盖网页 DOM：文件对话框、原生弹窗、浏览器 chrome 仍由 `docs/cu-cdp-provider.md` 的 limitations 说明，需回退像素 + 键鼠/宏。

## 4. 错误分类与 Profile 回退

### 4.1 错误映射

| 后端错误 | 回执 `code` | `category` |
|---|---|---|
| UIA/CDP 元素缺失/identity 不符/frame 消失 | `stale_snapshot`（`reason=element_unavailable`） | `element_missing` |
| UIA 不可用/UIPI/协议失败 | `backend_unavailable`（`provider=uia`） | `uia_blocked` |
| CDP 不可用/协议失败/连接断开 | `backend_unavailable`（`provider=cdp`） | `cdp_unavailable` |
| Pattern/DOM 动作无法表达 | `unsupported_capability` | `unsupported` |
| 动作超时 | `timeout`（已注入或无法判断时 `delivery_uncertain`） | `timeout` |
| 验证不成立 | `verification_failed` | `verification_failed` |
| 停止/用户接管/取消 | `stopped`/`user_takeover`/`cancelled` | `cancelled`/`user_takeover`/`cancelled` |

`backend_unavailable` 一律在 `details.provider` 写明 `uia`/`cdp`/`desk_input`，不让调用方猜。

### 4.2 回退规则

- 仅 `backend:"auto"` 且 **未跨过注入点**（`delivery=not_delivered`）的失败，且 `category` 在 pin 的 `fallback.on` 中，才尝试下一个后端。
- 回退链：`fallback.act`（若声明）；未声明时取 pin 的 `act` 链中 primary 之后的后端。只保留当前动作可表达的后端：
  - UIA/CDP ref 动作只能回退到能表达它的后端；`set_value`/`invoke` 不会回退成键鼠；
  - `click`/`scroll` 可在 ref 有可靠 bounds 时回退到 `desk_input`，使用快照 bounds 换算坐标，不猜坐标；
  - **`element_missing`（ref 元素缺失/identity 变化）禁止回退到 `desk_input`**：元素已经变化，旧 bounds 可能指向别的控件；必须重新 `observe`；
  - `desk_macro` 只表达 `macro` 动作。
- **禁止回退**：已投递（`delivered_verified`/`delivered_unverified`）、`delivery_uncertain`（含超时/取消后无法判断）、`verification_failed`、停止/用户接管、权限/前台拒绝、Profile/版本/快照/generation/stale ref 等注入前校验失败。
- 回退尝试写入最终回执的 `detail.attempts[]`（仅 `backend`/`code`/`category`/`provider`，不含参数或文本）；若链路最终以注入前 4xx/5xx 结束，同一数组放在 `error.details.attempts`。最终回执只来自真正结束链路的尝试。
- `fallback.observe` 仍参与 Profile 校验/pin，但本切片**不执行自动 re-observe**：快照/元素失效时 caller 必须显式重新 `observe`；`element_missing` 不会用旧快照坐标回退。
- 同一 `idempotency_key` 重放返回缓存回执，不会重复执行任一后端；首次执行若已投递，后续不再回退/重试。

## 5. 结果、before/after 与验证

- 语义动作同样返回 `backend`、`target.ref`、`before`/`after`、`verification`、`effect`、`delivery`、`retryable`、`elapsed_ms`、`error` 与 `detail.provider/pattern/frame_id/sensitive`。
- 语义动作**不抢焦点**：只校验目标窗口仍存在且几何/DPI/scale 未变；`constraints.foregroundOnly=true` 时要求前台。回退到 `desk_input` 时按既有前台/激活规则处理；`desk_input` 的 before 帧在 `prepareForeground`/激活**之后**捕获，避免 Desk 自己的激活满足 `pixel_changed`。
- `expectation` 支持既有的 `pixel_changed`/`window_changed`；失败返回 `verification_failed`、`delivery_uncertain`，不回退。
- UIA/CDP 动作没有键鼠按住状态；`detail.released=true`。回退到 `desk_input` 时仍调用 `ReleaseAll()` 并在回执标记。

## 6. 测试与未完成

- 单测/集成测试：fake UIA tree + fake Pattern access（覆盖 invoke/click/set_value/scroll/expand_collapse、disabled、精确注入标志、ScrollAmount 枚举、missing/unsupported/blocked、敏感文本不泄漏、stale generation/ref 零动作、stop/takeover/cancel、回退与不回退、fallback.act 尾部、未声明 category、timeout 不回退、abort 保留 attempts、幂等重放）；fake CDP HTTP/WS 端点（覆盖 click/set_value/unsupported/disabled/missing、cdp_unavailable 回退、world setup 失败/超时不注入、malformed result possibly-injected、幂等、无截图）；真实 Node fake DOM 同时执行 observation/action 脚本（ordinal/identity/sensitive/select/contenteditable/scroll ancestor/disabled，`opacity:0` 容器、`visibility:hidden` 祖先与矩形移出视口祖先下的可见子元素一致性，以及 service 生成的重复 role/name 动作脚本在 Node 实测命中正确 ordinal）；CLI `act.ax.click`→`click`、`act.ax.set_text`→`set_value`、`act.ax.perform`→`invoke(pattern)`；Windows-only COM slot/IID 常量、`walkToNth` 与 ARM64 GUID word packing 测试；`GOOS=windows GOARCH=arm64` 编译验证。ARM64 实机验证留任务 5.3。
- 不启动真实 Windows 桌面应用、不做 UAC/管理员/真实键鼠注入；真实记事本/Office（5.3）、Chrome/Edge（5.1）与 ARM64 运行时验收仍未完成，不能声称已实机验证。动态 DOM 在 observe/act 之间变化仍可能让同 role/name 元素的 ordinal 漂移，这是当前 ref 快照模型边界（后续可考虑 id/class/dom path/generation 强化）。
