# Desk CU 参数化宏 DSL（v1 最小冻结集）

> 状态：**本任务定稿**（`desk-ai-native-cu-kernel` task 4.2）
> 契约位置：`docs/cu-contract.md` §6.1 冻结 `action.type="macro"` 的调用面 `macro:{name,params}`；§14 第 9 项把 DSL 字段集留给本任务。本文定义该 DSL、存储与执行语义。
> 边界：不新增 `/cu/v1` 公开 HTTP 端点；宏只能通过 `POST /cu/v1/act` 的 `action.type:"macro"` + `backend:"desk_macro"` 执行。宏的管理入口是本机 CLI（`desk-cu macro ...`）与内部 Go 存储 API。

## 1. 原则

- **参数化配方，不是盲坐标录制**：宏由参数、真实前置条件、复用既有动作原语的步骤与后置验证组成。
- **无模型、无 OCR**：宏引擎不调用视觉/决策模型，不做 OCR，不根据像素猜控件。
- **禁止绝对像素坐标**：目标只能是窗口相对归一化框/点、参数化框/点，或语义元素引用。保存/导入时拒绝 `space:"pixels"`、`kind:"absolute"` 及任何坐标追踪记录；没有录制/导入轨迹的入口。
- **复用 act 内核**：执行宏与普通 `act` 共用快照、坐标换算、前台检查、输入所有权、停止/接管、取消、超时、幂等与审计。

## 2. 存储

| 项 | 值 |
|---|---|
| 路径 | `<stateDir>/cu/macros/macros.json`（目录 `0700`，Windows 用户 ACL） |
| 写 | 读取-校验-临时文件 + rename 原子写；跨进程文件锁 |
| 读 | 全量严格校验；未知字段/非法 schema/损坏文件失败关闭，不静默降级 |
| 版本 | 每个 `name` 单调递增；重启/删除后由 `lastVersions` 高水位继续递增 |
| 审计 | `version`、`createdAt`、`updatedAt`（epoch 毫秒）、`updatedBy` |

> v1 没有删除命令：`lastVersions` 只用于重启后保持版本单调，不存在通过 CLI 删除宏的路径；不要声称已支持删除。`desk-cu macro validate|set FILE` 读取的草稿文件最大 1 MiB，超过即拒绝。

管理命令：

```text
desk-cu macro validate FILE
desk-cu macro set FILE [--by user:local]
desk-cu macro list [--json]
desk-cu macro show NAME [--json]
```

`set` 只接受草稿；版本/时间戳由存储赋值，调用方写入的 `version` 被忽略。

## 3. 文档字段

```json
{
  "schemaVersion": 1,
  "name": "wechat.search.send",
  "version": 3,
  "description": "搜索并发送消息",
  "params": {
    "query":  { "type": "string", "required": true, "minLength": 1, "maxLength": 200 },
    "target": { "type": "bbox", "default": { "x": 0.1, "y": 0.82, "w": 0.6, "h": 0.08 } }
  },
  "preconditions": [
    { "kind": "window", "field": "title_contains", "value": "微信" },
    { "kind": "profile", "value": "wechat" }
  ],
  "steps": [
    { "kind": "action", "action": { "type": "click", "target": { "kind": "param", "param": "target" } } },
    { "kind": "action", "action": { "type": "type_text", "text_param": "query" } },
    { "kind": "action", "action": { "type": "press", "keys": ["enter"] } },
    { "kind": "wait_until", "timeout_ms": 2000, "poll_ms": 100,
      "condition": { "kind": "pixel_changed",
                     "bbox": { "kind": "normalized", "x": 0.1, "y": 0.3, "w": 0.8, "h": 0.4 } } }
  ],
  "postconditions": [
    { "kind": "window", "field": "title_contains", "value": "微信" }
  ],
  "createdAt": 1766044800000,
  "updatedAt": 1766044800000,
  "updatedBy": "user:local"
}
```

- `name`：`^[a-z0-9][a-z0-9._-]{0,63}$`。
- `description`：≤500 字符。
- 文档级未知字段一律拒绝。

## 4. 参数 schema

`params` 是 `name -> ParamSpec`，最多 32 个；参数名同 `name` 规则。

| `type` | 值 | 约束 |
|---|---|---|
| `string` | 字符串 | `minLength`/`maxLength`；≤64 KiB |
| `enum` | 字符串 | 非空 `enum` 数组，值唯一；≤64 个值，每个值 ≤256 字符 |
| `integer` | 整数 | `minimum`/`maximum`；必须是 `±2^53` 内可精确表示的整数（超出拒绝，避免 float→int 截断） |
| `number` | 数字 | `minimum`/`maximum` |
| `boolean` | 布尔 | — |
| `point` | `{x,y}` | 归一化 0..1 |
| `bbox` | `{x,y,w,h}` | 归一化、`w/h>0`、不越界 |

- `required:true` 且声明 `default` 非法。
- 被步骤/条件引用的参数必须是 `required` 或有 `default`。
- 调用时未知参数、缺失必填、类型/范围/枚举不符均返回 `400 invalid_argument`（`details.issues`）。
- 保存时用平台 `ValidateKeys` 校验 `press`/`hotkey` 的键名；若宿主输入后端不支持键名校验，含按键步骤的宏失败关闭（拒绝保存）。
- 回执/日志只出现参数名，不回显参数值（文本可能敏感）。

## 5. 目标

```json
{ "kind": "normalized", "space": "normalized_0_1", "x": 0.5, "y": 0.5, "w": 0.1, "h": 0.1 }
{ "kind": "normalized", "x": 0.5, "y": 0.5 }
{ "kind": "param", "param": "target" }
{ "kind": "ref", "ref": "e3" }
```

- `normalized` 相对本次快照的 `capture_bounds`，沿用 act 坐标空间；点无 `w/h`。
- `param` 引用 `point`/`bbox` 参数；`drag` 的 `from`/`to` 必须是点。
- `ref` 是语义元素引用；本切片无 UIA/CDP Provider，执行时返回 `unsupported_capability`，但 schema 保留。
- **拒绝**：`space:"pixels"`、`kind:"absolute"`、任何绝对坐标或坐标序列。

## 6. 前置/后置条件

| `kind` | 字段 | 语义 |
|---|---|---|
| `window` | `field: exe_equals/class_equals/title_contains` | 读当前目标窗口 |
| `window` | `field: foreground` | 目标是否前台（bool） |
| `window` | `field: width_min/height_min` | 当前窗口几何 |
| `profile` | `value` | 任务 pin 的 Profile id |
| `param` | `param`、`op`、`value` | `equals/contains/min/max/one_of` |
| `pixel_changed` / `pixel_unchanged` | `bbox?`、`min_changed_ratio?` | 与捕获基线比较 |

- **前置条件**只用 `window`/`profile`/`param`；不满足时在注入前失败（`409 stale_snapshot`/`409 input_denied`/`400 invalid_argument`），不盲目执行。`window` 标题不匹配按快照失效映射为 `409 stale_snapshot`（`details.field`/`precondition_index` 指明位置）。
- **后置条件**可用全部类型；像素条件比较宏执行前/后的帧。不成立返回 `verification_failed`（`effect:"suspected_noop"`、`delivery:"delivery_uncertain"`）。显式失败优先于“不可验证”：即使另一个像素条件因捕获失败无法比较，也返回 `verification_failed` / `ok:false`。
- `pixel_changed`/`pixel_unchanged` 在 `wait_until` 中以等待开始时的捕获为基线轮询。
- 像素条件的 `bbox` 必须是显式矩形（`normalized` 带正 `w/h`，或 `bbox` 类型参数）；点目标/点参数被拒绝，避免退化为 1×1 采样。
- 条件结果里的窗口标题只暴露 `actual_title_length`/`title_present`，不回显原始标题（避免泄露聊天名等敏感信息）。

## 7. 步骤

| `kind` | 字段 | 说明 |
|---|---|---|
| `action` | `action:{type,...}` | 复用 `click/type_text/press/hotkey/scroll/drag` 原语 |
| `wait` | `wait_ms` | 0..30000；等价 `meta.wait` |
| `repeat` | `times` 或 `times_param`，`steps` | 1..20 次 |
| `if` | `condition`，`steps`，`else?` | 仅 `window`/`profile`/`param` 条件 |
| `wait_until` | `condition`，`timeout_ms?`，`poll_ms?` | 1..30000ms，轮询 50..5000ms |

动作字段：

- `click`：`target`，`button`（默认 left），`click_count` 1..3。
- `type_text`：`text` 或 `text_param` 二选一，可选 `target`（先点击聚焦）。
- `press`：`keys` 恰好 1 个。
- `hotkey`：`keys` ≥2，修饰键在前。
- `scroll`：`target`、`direction`、`amount` 1..50。
- `drag`：`from`/`to` 两个点，`duration_ms` 0..60000。

限制：顶层步骤 ≤64，展开后动作 ≤128，嵌套深度 ≤8。展开动作数按 `repeat` 次数连乘计算；`times_param` 用参数声明的 `maximum`（未声明时按 DSL 硬上限 20）作为上界，因此 `repeat(20)[repeat(20)[...]]` 在保存时即被拒绝。运行时另有全局动作预算 `MaxTotalActions=128`（含 `times_param`），校验过的文档也不会在 30s 超时内执行无界动作。

## 8. 执行语义

- 调用：`POST /cu/v1/act`，`action:{ "type":"macro", "macro":{ "name":"...", "params":{...} } }`；`macro` 不接受其他动作字段。
- 后端：`backend` 省略/`auto` 时，若 Profile `act` 链含 `desk_macro` 则路由到 `desk_macro`；否则 `400 unsupported_capability`。显式 `backend:"desk_macro"` 必须在链内，否则 `403 backend_not_allowed`。
- 超时：默认 30000ms，上限 120000ms（普通动作仍为 15000/60000）。
- 幂等：与普通 act 共用 `idempotency_key`/`request_id`/JCS 哈希/回执缓存；重放不二次注入。
- 所有权/取消/停止：整个宏持有一次 AI 输入所有权；每步前后检查停止/接管/取消；取消/接管/超时立即停止注入并 `ReleaseAll`，最终回执记录 `released`。
- 结果：`action` 只回显 `{type:"macro",name}`；`detail.macro` 带 `name/version/schema_version/param_names`；`detail.steps` 是每步摘要（不含文本/参数值，`index` 为执行序号、`path` 为结构路径）；`detail.preconditions`/`postconditions` 是条件结果。
- 失败回执：返回 `ok:false`、`delivery`（未注入 `not_delivered`，已注入 `delivery_uncertain`）、`effect`、`retryable` 与结构化 `error`；`retryable` 只在未注入且错误分类允许时为 true。任何 `ok:false` 都带结构化 `error`，不会出现 `ok:false` + `error:null`。
- 纯等待/观察配方（没有注入步骤）允许保存；成功时返回 `ok:true`、`effect:"unverifiable"`、`delivery:"delivered_unverified"`，`verification.ok` 如实反映后置条件是否成立。若后置条件不成立，仍返回 `verification_failed`。
- 几何实时校验：执行前、每个等待/轮询循环、像素比较前后置条件前都重新比对目标窗口 `ID/PID/bounds/DPI/scale`；窗口移动/缩放/DPI 变化返回 `stale_snapshot`（`details.reason="geometry_changed"`），且不再用旧矩形捕获 after 帧。
- 注入前失败（如前置条件/首步失败）返回 4xx，并在 `error.details` 保留 `macro`、`stage:"before_injection"`、`category`、`step`（含 `index`/`path`）、已执行的 `steps` 摘要与 `preconditions` 结果。
- 无模型/OCR：宏引擎不引入任何模型或 OCR 依赖。
