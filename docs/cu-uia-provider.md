# UIA Provider（Windows 语义观测与 Pattern 动作）

> 范围：`desk-ai-native-cu-kernel` 任务 3.3（只读观测）。任务 4.3 在同一 `go/internal/cu/uia` 包增加 UIA Pattern 写路径，见 `docs/cu-action-backends.md`；**观测路径**仍不调用 Pattern、不订阅 UIA 事件、不调用模型、不做 OCR、不截屏、不做 CDP、不注入键鼠。
>
> 实现：`go/internal/cu/uia`；接入：`POST /cu/v1/observe` 的 `semantic` 字段，与 CDP Provider 共用快照/失效/预算链路。

## 1. 启用条件：只有 Profile 显式声明才启用

UIA **只**在命中的 App Profile 的 `observe` 链包含 `"uia"` 时调用：

```json
{
  "id": "notepad-uia",
  "match": { "exe": "notepad.exe" },
  "observe": ["uia"],
  "act": ["uia_pattern", "desk_input"]
}
```

- `default`、微信、未匹配应用及其他未含 `uia` 的 Profile **不会**探测 UIA：不初始化 COM、不调用 `CoCreateInstance`、不调用 `ElementFromHandle`，也不调用 `GetRootElement`。
- `options.semantic = "none"` 时即使 Profile 含 `uia` 也不调用。
- 像素 Provider 仍是帧源：即使 `observe` 只有 `["uia"]`，`observe` 仍返回像素帧/窗口/显示器/DPI 元数据；`observers` 为 `["pixel","uia"]`。
- 语义层失败（窗口已关闭、UIPI/提权拒绝、COM/UIA 不可用、超时、Provider 不响应）不阻塞像素观测：HTTP 仍为 `200`，`semantic: null`，`observers` 只含实际成功的 Provider。
- 同一 Profile 同时声明 `uia` 与 `cdp` 时按 `docs/cu-provider-composition.md` 组合：两个 Provider 都会在共享语义预算内被调用；所有 v1 字段（`provider`/`generation`/`elements`/`nodes_observed`/`complete`/`truncated`/`limitations`/`root`/`focus` 及 provider-specific 字段）等于首个成功贡献者，全部贡献者数据只进入 additive `composed:true`/`providers`/`provider_payloads`/`all_elements`/`focuses`/`generations` 等；ref 前缀分别为 `<snapshot_id>:uia:` 与 `<snapshot_id>:cdp:`。一个失败只降级该 Provider，全部失败才返回 `semantic:null`，不伪造数据。
- `GET /cu/v1/meta` 会在 `capabilities.observers` 广告 `uia`（仅 Windows 且实现可用时；静态能力，不初始化 COM、不探测任何 Profile）。

## 2. COM 线程模型（必须遵守）

UIA 是 COM API。实现遵循以下约束（`source_windows.go`）：

- **每次观察锁定一个 OS 线程**：`runtime.LockOSThread()`，在该线程上创建、使用、释放所有 COM 对象，结束后 `UnlockOSThread()`。
- **显式初始化 MTA**：调用 `CoInitializeEx(NULL, COINIT_MULTITHREADED)`。成功（`S_OK` 或 `S_FALSE`）时在同一线程结尾 `CoUninitialize()`；线程已被其他组件以 STA 初始化（`RPC_E_CHANGED_MODE`）时沿用现有公寓且**不**调用 `CoUninitialize()`。
- **对象生命周期与线程绑定**：`IUIAutomation`、`IUIAutomationElement`、`IUIAutomationTreeWalker`、`IUIAutomationCacheRequest` 全部在同一线程创建并 `Release()`；没有 COM 对象跨越观察调用存活，也没有全局单例。
- **观察在独立 goroutine 中执行**：服务侧另加 6s 上限，Provider 默认 5s；观察 goroutine 在节点之间检查 `context`。同步 COM 调用无法被强制中断：若某个 Provider 长时间不返回，调用方仍会在超时后得到 `uia: observation timed out`，但该 goroutine 可能滞留到 COM 调用返回（这是 WIN32/UIA 的固有约束，不是轮询或后台探测）。
- **单飞（single-flight）**：Provider 用容量 1 的 gate 串行化 Observe/Generation，任何时刻最多一个 UIA/COM 调用在飞；前一个调用滞留时，后续调用在自己的超时内 fail closed，不会累积无限 goroutine。
- **STA 宿主**：`desk-cu serve` 不在 UI 线程上运行，也不需要消息泵；Provider 不注册事件处理器，因此不依赖 STA 消息循环。

## 3. 目标窗口与"禁止全局探测"

- 目标窗口由现有 `observe` 目标解析得到（`window.window_id` > `window.pid` > `app` 匹配 > 前台窗口），Provider 只接收该顶层窗口的 HWND。
- Windows 实现调用 `IUIAutomation::ElementFromHandle(hwnd)`；**从不**调用 `GetRootElement`、`ElementFromPoint` 或任何桌面级/跨进程枚举。因此不存在"自动扫描所有应用"的路径。
- 窗口句柄失效/关闭/被替换时，`ElementFromHandle` 或 generation 复查失败；`observe` 降级为 `semantic:null`，`act` 对旧快照返回 `410 stale_snapshot`（见第 6 节）。
- 提权窗口（UIPI）或安全桌面（UAC）会让低完整性客户端收到 `E_ACCESSDENIED`/元素不可用；Provider 映射为 `uia: access to the target window is denied`，不尝试绕过、不提权、不回退到像素伪造语义。

## 4. 只读遍历与"actions"的来源

- 使用 **Control View TreeWalker** 做有界深度优先遍历（最多 `max_nodes-1` 个元素、深度 ≤64），每个元素用一次 `IUIAutomationCacheRequest` 读取标量与 `BoundingRectangle` 缓存属性；缓存未命中时回退一次 `CurrentBoundingRectangle`，避免把所有元素误标 `offscreen`；只在 `IsValuePatternAvailable` 为真且非密码字段时读取一次 `ValueValue`。边界矩形按最近整数像素四舍五入。
- 只读属性：ControlType、Name、AutomationId、ClassName、BoundingRectangle、IsEnabled、IsKeyboardFocusable、HasKeyboardFocus、IsPassword、IsOffscreen、IsRequiredForForm、SelectionItem.IsSelected、Value.IsReadOnly、ToggleState、ExpandCollapseState，以及各 Pattern 的 `Is...PatternAvailable`。`ValueIsReadOnly` 只在 Value Pattern 可用时采信；ToggleState/ExpandCollapseState/SelectionItem.IsSelected 只在对应 Pattern 可用时采信，避免默认值被误报为 `readonly`/`mixed`/`selected`。
- **观测路径不调用任何 Pattern**（无 `Invoke`/`SetValue`/`SetFocus`/`Toggle`/`ExpandCollapse`/`Scroll`），**不订阅 UIA 事件**（无 StructureChanged/FocusChanged/PropertyChanged），**不调用 `SetFocus`**。Pattern 仅由独立的 `ActionSource` 写路径执行（任务 4.3）。
- `actions[]` 仅由 Pattern 可用性推导，是**能力描述**：`invoke`、`set_value`、`select`、`toggle`、`expand_collapse`、`scroll`、`scroll_into_view`。引用 `ref` 的 `act` 在 Profile `act` 链包含 `uia_pattern` 时由 Pattern 后端执行；否则仍返回结构化 `unsupported_capability`（`details.provider="uia"`）。详见 `docs/cu-action-backends.md`。
- ControlType 映射为稳定小写 role（`window`/`pane`/`document`/`edit`/`button`/`checkbox`/`combobox`/`list`/`list_item`/`tab`/`tab_item`/`tree`/`tree_item`/`table`/`data_item`/`menu`/`menu_item`/`text`/`hyperlink`/`image`/`slider`/`spinner`/`progress_bar`/`scroll_bar`/`tooltip`/`separator`/`title_bar`/`status_bar`/`tool_bar`/`header`/`header_item`/`calendar`/`split_button`/`thumb`/`app_bar`/`semantic_zoom`/`custom` 等）；未知类型为 `custom`。

## 5. 快照结构、坐标与敏感字段

`semantic` 在契约字段外增加 UIA 专用字段（消费方可忽略未知字段）：

```json
{
  "provider": "uia",
  "snapshot_id": "snap_...",
  "complete": true,
  "truncated": false,
  "nodes_observed": 42,
  "generation": "uia_18f...",
  "root": { "ref": "snap_...:e0", "role": "window", "name": "无标题 - 记事本" },
  "elements": [
    {
      "ref": "snap_...:e1",
      "role": "edit",
      "name": "文本编辑器",
      "value": "hello",
      "automation_id": "15",
      "class_name": "Edit",
      "depth": 1,
      "bounds": { "space": "normalized_0_1", "x": 0.1, "y": 0.2, "w": 0.5, "h": 0.1 },
      "states": ["enabled", "focusable", "focused"],
      "actions": ["set_value"]
    }
  ],
  "focus": { "ref": "snap_...:e1", "bounds": { "space": "normalized_0_1", "x": 0.1, "y": 0.2, "w": 0.5, "h": 0.1 } },
  "limitations": ["secure_desktop", "elevated_apps", "custom_drawn", "offscreen_bounds", "password_values_masked"]
}
```

- `ref` 是不透明字符串，当前带快照前缀（`<snapshot_id>:e3`）；跨快照使用返回 `410 stale_snapshot`（`details.reason="stale_ref"`）。同一快照的 `GET /snapshots/{id}` 返回相同 ref。
- `bounds` 统一为相对 `capture_bounds` 的 `normalized_0_1`。UIA 的 `CurrentBoundingRectangle` 是物理像素；Provider 用与帧完全相同的捕获矩形换算，不引入第二套坐标基准。
- **捕获基准一致性**：`observe` 在语义观测前先把目标窗口矩形与虚拟桌面求交（与像素 Provider 的裁剪逻辑一致）。部分移出屏幕时，`capture_bounds`、像素帧和语义 bounds 使用同一个裁剪后的矩形；若像素 Provider 返回的矩形与语义基准不一致，服务丢弃语义而不是发布错误坐标（PR #18 follow-up）。完全移出屏幕时保留原窗口矩形（保持既有 `frame=none` 行为；请求帧时像素采集仍按原逻辑返回 `backend_unavailable`），不做 404 改写。
- DPI：`desk-cu serve` 启动时已启用 PerMonitorV2；UIA 在该进程内返回物理像素。若宿主未启用 DPI awareness，Windows 可能返回虚拟化坐标，因此宿主必须先调用现有 `desktop.SetDPIAwareness()`（`desk-cu serve` 已这样做）。
- `states[]` 由只读属性推导：`enabled`/`disabled`、`focusable`、`focused`、`selected`、`checked`/`unchecked`/`mixed`、`expanded`/`collapsed`/`partially_expanded`、`readonly`、`required`、`offscreen`、`sensitive`。
- **密码/敏感字段**：`IUIAutomationElement::IsPassword` 为真时，Provider **不读取** `ValueValue`，输出的 `value` 恒为 `null`，`states` 含 `sensitive`。即使注入的 tree source 误带 value，Provider 也会剥离。`name`/`automation_id` 保留可访问名称/标识，不包含输入的值。
- `offscreen`：UIA `IsOffscreen` 为真、矩形为空/哨兵值（最小化窗口常见）或元素与 `capture_bounds` 无交集时，`bounds` 为 `null` 并标记 `offscreen`；不做坐标猜测。与 `capture_bounds` 部分相交时，bounds 裁剪到可见部分。
- `complete=false` 表示语义不完整：预算截断、元素属性读取失败或部分子树不可用；`truncated=true` 只表示达到节点/深度/载荷预算。两者可同时为真。已观察部分仍可用，不伪造未观察节点。
- `focus` 取第一个带 `focused` state 的元素；没有时若根元素聚焦则指向根 ref。
- UIA 没有 CDP 的 frame/tab 概念：本期 `semantic` 不返回 `frames`/`tabs`/`scroll`，也不承诺滚动位置；需要滚动时重新 `observe`。
- `limitations` 固定说明 UIA 看不到/不做的能力（见第 8 节）。

## 6. 快照失效与 generation

- 快照 30 秒过期、目标窗口几何变化或窗口切换时按现有契约失效。
- UIA 额外报告 `generation`：由根元素的运行时不透明 ID、ControlType/Name/AutomationId/ClassName，以及最多 32 个直接子元素的同类签名计算。窗口/根元素被替换或一级树结构变化会改变 generation；更深层变化由 30s TTL、窗口几何检查与重观察（re-observe）兜底。
- `act` 引用 UIA 快照时，服务会只读重查一次根签名：
  - generation 变化 → `410 stale_snapshot`（`details.reason = "semantic_generation_changed"`，`details.provider = "uia"`），不注入输入；
  - 重查失败（窗口关闭、提权拒绝、COM/UIA 不可用、超时）→ `410 stale_snapshot`（`details.reason = "semantic_generation_unavailable"`，`details.provider = "uia"`），同样不注入输入；无法确认未变化时 fail closed。
- 混合链（同时声明 `uia` 与 `cdp`）时，`act` 会按声明顺序复查**所有贡献 Provider** 的 generation；任一个变化/不可用都返回 `410` 并阻止输入。详见 `docs/cu-provider-composition.md`。
- generation 复查不遍历整棵树、不读取值、不调用 Pattern；根与一级子元素的属性通过缓存请求读取。
- ref 命名空间在 backend 路由之前校验：跨快照/无快照前缀的 ref 先返回 `410 stale_ref`，不会被后端能力错误掩盖。该校验位于 profile pin 与动作参数校验之后，保持既有 `400 invalid_argument` / `409 profile_mismatch` 优先级。语义快照存在但 `RefPrefix` 为空时 fail closed（拒绝任何 ref）。
- 一级子元素遍历使用统一的“获取-访问-释放”控制流：`GetNextSiblingElement` 返回 `UIA_E_ELEMENTNOTAVAILABLE` 时当前元素已释放，随后不得再次释放；实现会在错误分支清空元素指针，保证每条路径只 `Release` 一次（Observe 与 act 的 generation 复查共用）。

## 7. 有界负载、超时与错误映射

- 默认 `max_nodes=1000`，硬上限 5000（沿用契约）；`nodes_observed` 包含 root，元素预算为 `max_nodes-1`。
- 深度上限 64；单字段文本（name/value/automation_id/class_name）截断到 512 字符；最多处理 32 个直接子元素用于 generation 签名。
- 单次语义载荷默认上限 8 MiB；超过时按元素尾部减半并置 `truncated=true`，仍超限则由服务侧整体裁剪/丢弃语义。
- 整个 `observe` 响应（frame 元数据 + monitors + 语义 + inline frame）上限 8 MiB；超限时按 elements → focus → limitations 顺序裁剪并置 `truncated=true`；仍超限则丢弃语义并移除 `observers` 中的 `uia`；连基础元数据都超限时返回 `413 payload_too_large`。
- 语义总内存：snapshot store 默认最多保留 64 MiB 语义载荷（CDP/UIA 共用），超出时按最旧快照逐出。
- 超时：Provider 默认 5s，服务侧再包 6s；超时返回内部 `ErrTimeout`，`observe` 仍以像素路径成功。
- 错误为类型化 error，服务只记录日志并降级：`ErrUnavailable`（COM/UIA 不可用）、`ErrAccessDenied`（UIPI/安全桌面）、`ErrNoTarget`（窗口/元素不可用）、`ErrTimeout`、`ErrProtocol`、`ErrNotSupported`。不把错误细节或窗口内容写入面向调用方的 payload。
- 子元素/子树在遍历中途不可用（`UIA_E_ELEMENTNOTAVAILABLE`）时跳过该子树或该兄弟链并计入 `complete=false`，不因一个虚拟化节点失败丢弃整棵树。**根元素**在一级遍历时不可用（窗口关闭/根替换）是致命错误：Provider 返回错误，服务输出 `semantic:null`，不发布 root 骨架 + 空 elements。
- `GetRuntimeId` 返回的 SAFEARRAY 在成功、失败且指针非空、解析失败等所有路径都由 `SafeArrayDestroy` 释放；缓存属性与 `ValueValue` 的 VARIANT 都按 `VariantClear` 释放。
- 不发送任何输入、不截图、不做 OCR、不探测 CDP、不访问非目标窗口。

## 8. 不支持的能力与限制（严重）

UIA 不是"看到一切"：

- **安全桌面**：UAC/UAC 提示、登录/锁屏界面在独立桌面，UIA 客户端不可见。
- **更高完整性级别的应用**：低完整性 `desk-cu` 无法跨 UIPI 读取提权应用；需要用户接管或提升权限后重试。
- **自绘/无 AX 应用**：没有 UIA Provider 或只有裸窗口的应用只能看到窗口/面板，控件语义为空；必须回退像素 + Desk 键鼠/宏，禁止 OCR 猜测。
- **离屏/最小化**：元素可能没有有效 bounds；Provider 返回 `null` + `offscreen`，不伪造坐标。
- **虚拟化列表**：未实现/未实例化的项不在 UIA 树中；滚动后需要重新 observe。
- **Pattern 动作**：本期观测只报告 `actions` 可用性；Pattern 执行属于任务 4.3，仅在 Profile `act` 链显式包含 `uia_pattern` 时可用，见 `docs/cu-action-backends.md`。
- **真实应用验收**：记事本/Office 等标准 UIA 应用的实机验收属于任务 5.3，本切片不启动/控制真实桌面应用，也不做管理员/UAC/防火墙/真实输入操作。

## 9. 验证与后续

- 单测/集成测试使用可注入的 fake UIA tree（不触碰真实桌面），覆盖：notepad-uia Profile 返回 role/name/refs/bounds/states/actions；密码 value 缺失且 payload 不含密文（含仅有 `sensitive` state 的防御路径）；节点/文本/载荷裁剪；属性读取失败时 `complete=false` 且 `truncated=false`；超时与错误映射；default/微信/未匹配/`semantic=none` 零 UIA 调用；UIA 不可用/Provider 错误时 `semantic:null` 且像素帧仍在；跨快照 ref 返回 410（包括 `uia_pattern` backend 之前的顺序）；generation 变化/不可用返回 410 且不注入输入；语义总内存预算；部分离屏窗口的 capture_bounds 裁剪、完全离屏保持既有行为；`IsOffscreen` + 相交矩形仍返回 `bounds:null`；混合 `["uia","cdp"]`/`["cdp","uia"]` 按声明顺序合并、单 Provider 失败/不可用 partial、两者 generation 均复查、未声明时零调用；meta 广告 `uia` 但不探测。
- Windows COM 层有独立断言测试固定 vtable slot（AddProperty=3、FirstChild/NextSibling 的 cached/non-cached slot 等）、全部 `UIA_*PropertyId` 常量和 `comCall` 的 vtable 索引；这些测试不依赖 fake TreeSource。另有 `walkFirstLevel` 单测覆盖 `GetNextSiblingElement` 返回 `UIA_E_ELEMENTNOTAVAILABLE` 时每个元素只释放一次（不会二次 `Release`）、context 取消释放一次、根级错误向上返回，以及 `rectFromBounds` 四舍五入；service 测试覆盖 `profile_mismatch` 先于 stale ref。
- Windows COM 实现按 `windows` build tag 编译，非 Windows 返回 `ErrNotSupported`/不可用。
- 共享契约 `docs/cu-contract.md` 未修改；本文件的 UIA 补充字段与行为属于实现细节，消费方应忽略未知字段。
