# CU Provider 组合与快照失效/重锚定

> 范围：`desk-ai-native-cu-kernel` 任务 3.4。本文定义命中 Profile 的 `observe` 链同时声明多个语义 Provider（`cdp`、`uia`）时的组合语义，以及快照失效、动作前复查与重锚定规则。
>
> 实现：`go/internal/cu/service/{compose.go,semantic.go,observehttp.go,acthttp.go}`。共享契约 `docs/cu-contract.md` **未修改**；本文与 Provider 文档中的补充字段均为实现细节，消费方 MUST 忽略未知字段。

## 1. 启用与负向保证

- 只有命中的 App Profile `observe` 链显式声明的语义 Provider 才会被访问。实现先计算声明列表；`default`、微信、未匹配 Profile 或 `observe: ["pixel"]` 的声明列表为空，不会检查 CDP 端点、不会初始化 COM、不会发起任何 CDP HTTP/WebSocket 或 UIA/COM 调用。
- `options.semantic = "none"` 时不调用任何语义 Provider，即使 Profile 声明了 `cdp`/`uia`。
- 声明了但当前不可用（非 Windows 的 UIA、显式禁用发现且未配置端点的 CDP 等）的 Provider 不会被调用；它只出现在 `unavailable_providers`。CDP 在未显式配置端点时仍按默认端口 `9222,9223` 发现，因此“未配置端点”本身不等于不可用。
- 单 Provider 链（`["pixel","cdp"]` / `["pixel","uia"]`）保持 3.2/3.3 的原有行为：`semantic.provider` 为 `cdp`/`uia`，ref 前缀为 `<snapshot_id>:`，响应结构不变。

## 2. 组合语义

### 2.1 执行与顺序

- 声明顺序即确定性的组合顺序，例如 `["uia","cdp"]` 与 `["cdp","uia"]` 的合并结果不同。
- 多个 Provider 在一个共享的 6 秒语义预算内并行观察；总耗时不超过该预算。任一 Provider 超时/失败只影响自己。
- 成功结果按声明顺序记录；v1 字段等于首个成功贡献者，全部贡献者的数据只进入 additive 字段。失败/不可用按声明顺序记录；`observers` 只包含真正贡献的 Provider，顺序与 `providers` 一致。
- 语义失败不阻塞像素观测：HTTP 仍为 `200`，`semantic` 退化为可用部分或 `null`。

### 2.2 节点预算

- `options.max_nodes`（默认 1000，上限 5000）是**整个快照的总节点预算**，包含每个 Provider 的 root 与元素，而不是每个 Provider 各一份。
- 预算按声明顺序均分；余数给靠前的 Provider。例如 `max_nodes=9` + `["uia","cdp"]` → UIA 5、CDP 4。
- 若某个 Provider 分到 0（仅可能发生在 `max_nodes` 小于 Provider 数时），该 Provider 不被调用，记入 `skipped_providers`，并置 additive `all_complete=false`、`any_truncated=true`；不会为满足预算而伪造节点。
- 某个 Provider 不可用/失败时，它分到的预算不重新分配给其他 Provider，保证相同输入得到相同结果。

### 2.3 合并结构（additive）

单 Provider 时 `semantic` 仍是原有结构。多 Provider 声明时（即使最终只有一个贡献）返回组合结构：**所有 v1 字段逐字等于首个成功 contributor 的 payload**，多 Provider 数据只放在 additive 字段。

```json
{
  "provider": "uia",
  "generation": "uia_18f...",
  "snapshot_id": "snap_...",
  "complete": true,
  "truncated": false,
  "nodes_observed": 4,
  "root": { "ref": "snap_...:uia:e0", "role": "window", "name": "..." },
  "elements": [
    { "ref": "snap_...:uia:e1", "role": "edit", "name": "Text editor", "value": null, "bounds": { "...": "..." }, "states": ["enabled"], "actions": ["set_value"] }
  ],
  "focus": { "ref": "snap_...:uia:e1", "bounds": { "...": "..." } },
  "limitations": ["secure_desktop", "elevated_apps", "custom_drawn", "offscreen_bounds", "password_values_masked"],

  "composed": true,
  "providers": ["uia", "cdp"],
  "provider_payloads": {
    "uia": { "provider": "uia", "snapshot_id": "snap_...", "complete": true, "truncated": false, "nodes_observed": 4, "generation": "uia_18f...", "root": { "...": "..." }, "elements": [ "...": "..." ], "focus": { "...": "..." }, "limitations": ["..."] },
    "cdp": { "provider": "cdp", "snapshot_id": "snap_...", "complete": true, "truncated": false, "nodes_observed": 3, "generation": "cdp_18f...", "root": { "...": "..." }, "elements": [ "...": "..." ], "tabs": [ "...": "..." ], "frames": [ "...": "..." ], "scroll": { "...": "..." }, "focus": { "...": "..." }, "limitations": ["..."] }
  },
  "all_elements": [
    { "source": "uia", "ref": "snap_...:uia:e1", "role": "edit", "name": "Text editor", "...": "..." },
    { "source": "cdp", "ref": "snap_...:cdp:e1", "frame_id": "F-main", "role": "button", "name": "Submit", "...": "..." }
  ],
  "roots": [
    { "source": "uia", "ref": "snap_...:uia:e0", "role": "window", "name": "..." },
    { "source": "cdp", "ref": "snap_...:cdp:e0", "role": "document", "name": "..." }
  ],
  "focuses": [
    { "source": "uia", "ref": "snap_...:uia:e1", "bounds": { "...": "..." } },
    { "source": "cdp", "ref": "snap_...:cdp:e1", "frame_id": "F-main", "bounds": { "...": "..." } }
  ],
  "all_limitations": ["secure_desktop", "elevated_apps", "custom_drawn", "offscreen_bounds", "password_values_masked", "file_dialog", "native_popup", "browser_chrome"],
  "provider_limitations": {
    "uia": ["secure_desktop", "elevated_apps", "custom_drawn", "offscreen_bounds", "password_values_masked"],
    "cdp": ["file_dialog", "native_popup", "browser_chrome"]
  },
  "generations": { "uia": "uia_18f...", "cdp": "cdp_18f..." },
  "total_nodes_observed": 7,
  "all_complete": true,
  "any_truncated": false
}
```

字段规则：

- v1 字段（`provider`、`generation`、`snapshot_id`、`complete`、`truncated`、`nodes_observed`、`root`、`elements`、`focus`、`limitations` 以及 provider-specific `tabs`/`frames`/`scroll`）**逐字等于首个成功 contributor 的 v1 payload**。首个贡献者没有的字段（例如 UIA 的 `tabs`/`frames`/`scroll`，或焦点为空时的 `focus`）也不会在顶层出现。
- `composed`：组合模式标记（additive）；单 Provider 不出现该字段。
- `providers`：实际贡献的 Provider，按声明顺序。
- `provider_payloads`：每个贡献 Provider 的完整 v1 payload，key 为 `cdp`/`uia`；消费方可据此读取第二家（及所有家）的完整数据。
- `all_elements`：所有 Provider 元素的有序并集，元素增加 `source`；v1 `elements` 仍只含首个贡献者。
- `roots`/`focuses`：所有贡献 Provider 的 root/focus（带 `source`）；顶层 `root`/`focus` 仍只来自首个贡献者。
- `all_limitations`：所有 Provider limitations 的去重并集；`provider_limitations` 保留各 Provider 原始列表；v1 `limitations` 仍只含首个贡献者。
- `generations`：各贡献 Provider 的 generation；v1 `generation` 仍是首个贡献者。
- `total_nodes_observed`：所有贡献 Provider 的 `nodes_observed` 之和；v1 `nodes_observed` 仍是首个贡献者。
- `all_complete`：所有贡献 Provider `complete` 且无 `unavailable_providers`/`skipped_providers`/ref 冲突；v1 `complete` 仍是首个贡献者。
- `any_truncated`：任一 Provider 截断、节点预算跳过或 ref 冲突丢弃；v1 `truncated` 仍是首个贡献者。
- `unavailable_providers` / `skipped_providers`：声明但失败/不可用，或因节点预算未调用的 Provider；为空时字段省略（不返回空数组）。
- 不伪造未观察节点；混合链的第二家数据不会混入 v1 字段。

### 2.4 ref 命名空间与去重

- 组合模式下每个 Provider 的 ref 前缀为 `<snapshot_id>:<provider>:`，例如 `snap_abc:uia:e1`、`snap_abc:cdp:e1`；因此同一快照内不同 Provider 的 ref 不会冲突。
- 单 Provider 仍是 `<snapshot_id>:`（不改变既有契约/测试）。
- ref 只在 `snapshot_id` 生命周期内有效；跨快照使用返回 `410 stale_snapshot`（`details.reason="stale_ref"`）。
- v1 `elements` 只含首个贡献者的 ref；其余 Provider 的 ref 在 `provider_payloads` 与 `all_elements` 中。`act` 仍接受所有贡献 Provider 的 snapshot-scoped ref（按存储的 contributor parts 校验），并按 ref 归属选择对应语义动作后端。
- `act` 的 ref 会归属到具体 Provider：`uia` ref 使用 `uia_pattern`，`cdp` ref 使用 `cdp`；动作/后端无法表达时返回 `400 unsupported_capability`，`details.provider` 为 `cdp` 或 `uia`。显式 backend 请求同样优先按 ref 归属报错：若显式 backend 与 ref Provider 匹配但不在 pinned Profile 的 `act` 链内，返回 `403 backend_not_allowed`（`details.backend` 与 `details.provider` 均标明），**不是** `400`；只有 requested backend 与 ref Provider 不匹配或动作/后端无法表达才是 `400 unsupported_capability`。实现与 Profile 回退规则见 `docs/cu-action-backends.md`。
- 合并时对 ref 做去重；正常情况下命名空间保证唯一。若出现冲突，后续元素被丢弃并置 additive `any_truncated=true`/`all_complete=false`，不会把两个 Provider 的节点静默合并。

### 2.5 部分失败（无 fallback 猜测）

- 组合是“互补合并”，不是“第一个成功就停止”。每个声明的 Provider 都会被尝试（除非不可用或被预算跳过）。
- 一个 Provider 失败/不可用时：其余 Provider 的结果仍返回，v1 字段仍等于首个成功贡献者，additive `all_complete=false`，失败者列入 `unavailable_providers`。不回退到其他 Provider 的数据来伪造失败者的内容。
- 所有声明的 Provider 都失败时：`semantic=null`，`observers` 只含 `pixel`，与原有“语义不可用”口径一致。
- 观察失败只影响语义层；像素帧、窗口/显示器/DPI 元数据仍正常返回。

### 2.6 负载与内存

- 每个 Provider 仍受自身 8 MiB 语义载荷上限约束（元素尾部裁剪，`truncated=true`）。
- 整个 `observe` 响应上限 8 MiB。超限时按声明顺序的**最后一个贡献 Provider**开始裁剪（元素 → frames/tabs → scroll/focus → limitations），再裁剪前一个；仍超限则丢弃整个 `semantic` 并从 `observers` 移除全部语义 Provider。绝不返回截断的 JSON 或部分帧。
- 快照 store 仍保留最多 64 MiB 语义载荷，超出按最旧快照逐出；被逐出的 `snapshot_id` 在 `act` 中返回 `410 stale_snapshot`（`details.reason="snapshot_expired"`）。
- 单字段文本仍在 Provider 内截断到 512 字符；组合层不放大文本。
- 截断/完整性标志：v1 `complete`/`truncated` 严格属于首个成功 contributor；当只有后续 contributor 被裁剪时，v1 字段保持不变，响应级聚合由 additive `all_complete=false`/`any_truncated=true` 表达。混合链消费者 MUST 用 `any_truncated`/`all_complete` 判断整体完整性；单 Provider 继续使用 v1 `complete`/`truncated`。与冻结契约 `docs/cu-contract.md` §10（`semantic.max_nodes` 上限 5000；响应体上限 8 MiB；超限截断并置 `complete=false`/`truncated=true`）的关系：单 Provider 响应逐字保持该 v1 语义；多 Provider 组合不修改契约字段形状，v1 `complete`/`truncated` 仍逐字等于首个成功 contributor，整体截断改由 additive `all_complete=false`/`any_truncated=true` 聚合表达，消费者不得用 additive 字段改写/反推 v1 字段，也不得只看 v1 字段判断组合响应的整体完整性。

### 2.7 CLI adapter 行为

- `computer-adapter/0.1` 的 `observe.capture` 继续按冻结契约的 `semantic.elements` 编号（v1 首个 contributor），`detail.elements` 与 `capture.complete`/`truncated`/`nodes_observed`/`n_elements` 四项字段口径一致，不会把后续 contributor 的元素混入 SoM/索引基。
- additive 数据完整放在 `detail.semantic`：`composed`、`providers`、`provider_payloads`、`all_elements`、`roots`、`focuses`、`all_limitations`、`provider_limitations`、`generations`、`total_nodes_observed`、`all_complete`、`any_truncated`、`unavailable_providers`、`skipped_providers`。混合链整体完整性看 `detail.semantic.any_truncated`/`all_complete`，元素来源看 `detail.semantic.all_elements[].source` 与 `focuses[].source`。
- 敏感值遮蔽：adapter 把 Desk payload 的 additive 字段（`all_elements`、`provider_payloads`、`roots`、`focuses` 等）深拷贝进 `detail.semantic` 时递归套用与 `detail.elements` 相同的规则——`states` 含 `sensitive` 的元素其 `value` 置 `null`，非敏感值保持原样；不会因 additive 字段绕过遮蔽边界。

## 3. 快照失效与重锚定

### 3.1 失效条件

快照在以下任一情况失效：

- 超过 `expires_at`（创建后 30 秒）或被 store 逐出。
- 目标窗口几何（位置/大小/DPI/缩放）变化，或窗口关闭/被替换。
- 任一贡献语义 Provider 报告 generation 变化（CDP frame tree 导航/iframe 增删/重载；UIA 根/一级树替换）。
- 任一贡献 Provider 在复查时不可用/超时/拒绝访问（无法确认未变化时 fail closed）。

### 3.2 act 前复查（与实现一致）

`act` 在注入任何输入之前按以下顺序检查：

1. 请求/动作校验与幂等：`400`（`invalid_argument` / `unsupported_capability` 等）；幂等键冲突/进行中 `409`，幂等存储不可用 `503`；mutation 在触碰输入前登记。
2. 停止/用户接管闸门 `409`（`stopped` / `user_takeover`）。
3. 快照存在且未过期/未逐出：否则 `410 stale_snapshot`（`snapshot_expired`）。
4. `snapshot_version` 断言：不符 `410 stale_snapshot`（`snapshot_version_mismatch`）。
5. **所有贡献语义 Provider 的 generation 复查**（见 3.3）。
6. 桌面 Provider 可用性：不可用 `503 backend_unavailable`（`details.provider="pixel"`）。
7. Profile pin/版本/匹配：`409 profile_mismatch`；pin 版本与快照不一致 `410 stale_snapshot`（`profile_version_changed`）；目标不匹配 pin `409 profile_mismatch`。
8. ref 命名空间：跨快照/无前缀 `410 stale_snapshot`（`stale_ref`）。
9. 动作后端路由：显式后端不在链内 `403 backend_not_allowed`（ref 目标先按 ref 的 Provider 归属校验；请求的后端不属于该 Provider 时返回 `400 unsupported_capability` 并带 `details.provider`）；动作/后端不匹配 `400 unsupported_capability`。Profile 声明的回退在注入前按 `fallback.on` 触发，见 `docs/cu-action-backends.md`。
10. 宏准备/几何规划：参数错误 `400`。
11. 输入所有权与目标窗口：用户接管 `409 user_takeover`；窗口关闭 `410 window_closed`；几何变化 `410 geometry_changed`；前台条件不满足 `409 input_denied`。
12. 注入、释放、before/after 与验证。

因此实际优先级是：请求/动作 `400` → 幂等登记/冲突 `409`（进行中 `409`、store 不可用 `503`；`beginMutation` 在触碰输入前登记，重放直接返回已存回执）→ 停止/接管 `409` → 快照过期/版本 `410` → generation `410` → provider 可用性 `503` → **profile `409`** → **stale_ref `410`** → backend routing。generation/几何/TTL 失效都在注入前返回 `410`，不会点击旧坐标。

### 3.3 generation 复查规则

- 按声明顺序复查 `record.Generations` 中的每个贡献 Provider；使用存储的 Provider handle，不重新 discover、不遍历整棵树、不读取值、不调用 Pattern。
- generation 变化 → `410 stale_snapshot`（`details.reason="semantic_generation_changed"`，`details.provider` 标明 Provider）。
- 复查失败/不可用/超时 → `410 stale_snapshot`（`details.reason="semantic_generation_unavailable"`，`details.provider` 标明 Provider）。
- 任一致命结果立即返回，不注入输入；不会因为另一个 Provider 仍可用而忽略变化。
- 无贡献语义 Provider 的纯像素快照不做 generation 复查。

### 3.4 重锚定（re-anchor）

- 本实现不提供“原地重锚定”或自动刷新：快照失效后必须重新 `observe`，得到新的 `snapshot_id`、新 ref 与新 generation。
- 新 `observe` **不会**主动使旧快照失效；旧快照仍按契约在 30 秒 TTL、窗口几何/切换或 generation 变化时失效。未被这些条件触发的旧快照在 TTL 内仍可 act。
- 旧 ref 在新快照中使用会返回 `410 stale_ref`（新快照的 ref 命名空间不含旧前缀）；旧快照自身只有在上述失效条件成立时才拒绝动作。
- 窗口布局变化后使用旧快照的 bbox/point 目标会在 `prepareForeground` 返回 `410 geometry_changed`，不会按旧坐标点击。**ref 目标**在语义动作执行前也会用 `WindowByID` 校验窗口几何/DPI/scale，变化时返回 `410 geometry_changed`（零注入）；语义动作本身不抢焦点。若 Profile 声明回退到 `desk_input`，则该次回退仍按前台/几何规则处理。
- 运行中任务固定 Profile 版本；重锚定不跨 Profile 版本，`act` 的 pin 校验仍先于 ref/后端路由。

## 4. 与旧行为的变化

- 3.3 的混合链“只调用声明顺序第一个语义 Provider”已被本任务替换：现在按声明顺序尝试所有声明的 Provider，v1 字段取首个成功者，全部数据放入 additive 字段。
- 单一 CDP/UIA 与纯像素 Profile 的响应结构、ref 前缀、失效与整定行为不变。
- `docs/cu-contract.md` 未修改；混合链的所有 v1 字段（`provider`、`generation`、`elements`、`nodes_observed`、`complete`、`truncated`、`limitations`、`root`、`focus` 及 provider-specific 字段）逐字等于首个成功 contributor；`composed`、`providers`、`provider_payloads`、`all_elements`、`roots`、`focuses`、`all_limitations`、`provider_limitations`、`generations`、`total_nodes_observed`、`all_complete`、`any_truncated`、`unavailable_providers`、`skipped_providers` 等均为 additive 字段。

## 5. 验证

聚焦测试（fake CDP/UIA，不启动真实 Chrome/Edge/Notepad，不做真实桌面输入）：

- 混合链 `["uia","cdp"]`/`["cdp","uia"]`：v1 字段与首个成功 contributor payload 完全等价；additive `provider_payloads`/`all_elements`/`roots`/`focuses`/`all_limitations` 含全部 contributor；验证 first-declared 失败时取 first-successful。
- `max_nodes` 拆分、预算不足时 `skipped_providers` 且不调用被跳过的 Provider；CDP 实际元素预算按拆分值生效。
- 一个 Provider 失败/不可用的 partial 结果（`unavailable_providers`、`all_complete=false`，v1 `complete` 保持首个 contributor）；全部失败 `semantic=null`。
- 任一贡献 Provider generation 变化/不可用 → `410` 且零输入；未变化快照 act 成功；每个 contributor 的复查有独立 timeout。
- ref 归属与显式 backend 归属（CDP/UIA ref → `details.provider`）；ref 在窗口几何变化后的既有行为。
- 窗口几何变化、TTL 过期 → `410` 零输入；重观察不使旧快照失效（TTL 内仍可 act），旧 ref 在新 snapshot 中 → `410 stale_ref`。
- default/微信/未匹配/`semantic=none` 对 CDP/UIA 的 observe 与 act 均零调用；只声明一个 Provider 时另一个零调用。
- 组合响应的 8 MiB 裁剪（含 full drop）与 64 MiB 语义内存预算。
- CLI adapter 严格 v1：`detail.elements`/`capture.complete`/`truncated`/`nodes_observed` 使用 v1 首 contributor 且相互一致；`detail.semantic` 保留完整 additive surface（含第二家截断、partial failure、`all_elements[].source`/`focuses[].source`/`all_limitations`/`skipped_providers` 断言）；additive 字段（`all_elements`、`provider_payloads` 等）递归遮蔽 `sensitive` 元素原始值，输出不泄漏 raw value。
