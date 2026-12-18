# Desk AI-native CU 内核（desk-ai-native-cu-kernel）

## Why

Desk 已有自托管远程控制底座：屏幕采集/编码、WebRTC/NSL1 桥、浏览器 viewer、relay 设备注册与隧道、剪贴板与 16 字节键鼠输入。但这些能力面向远程操作者：只有像素流与原始输入记录，没有面向 AI 的本地观察/动作接口、语义观测 Provider、App Profile 或动作验证闭环。

Owner 2026-12-18 确定：Desk 作为 CU（Computer Use）底座，同时提供像素流和语义界面；AI 基语义/视觉控制，Desk 负责键鼠/宏执行；OCR 方案彻底放弃；视觉 grounding 由模型 Provider（前期视觉大模型/Jev 决策模型，后续本地小视觉模型）输出归一化 bbox/动作，Desk 负责坐标换算、执行与验证。模型 Provider 由 **Keel** 侧对接（Owner 决策：Keel 负责 Provider 编排），Desk 只负责像素帧/元数据与执行；首期以 Windows 11 为目标，Keel 与 Desk 同机运行，验证 Chrome/Edge、微信、一个标准 UIA 应用与一个无 AX 纯绘制应用。

本 change 的记录问题：`jixoai/desk#5`；Keel 侧配套：`jixoai/keel#483`。

## What Changes

- 新增**观测 Provider 体系**：Desk 像素帧源（帧 + 窗口/屏幕/DPI 元数据）供上层/Keel 调模型 Provider 做 grounding；CDP、UIA 作为可配置语义 Provider；不引入 OCR 管线或 OCR fallback。
- 新增**动作后端与路由**：按 App Profile 配置观测链与动作链；Desk 键鼠/参数化宏、UIA Pattern、CDP 动作可选；动作返回结构化结果、前后观测与验证，支持用户接管/停止与输入释放。
- 新增**App Capability Profile**：按可执行文件/窗口类/标题/URL 匹配，分别配置 `observe` 与 `act` 链；用户与 AI 可修改并实时生效（新任务立即使用新版本，运行中任务按任务启动时版本固定）；带版本、校验与回滚。
- 新增**本地 AI-native API**：`observe` / `act` / `events` / Profile 读写；本地配对 token 鉴权、只绑定回环；AI/Keel 不绕浏览器 WebRTC viewer 解码画面；提供 `computer-adapter/0.1` CLI 适配器供 Keel 现有 `keel.computer-use` sidecar 复用。
- 明确首期典型配置：微信=像素+Desk 键鼠/宏；浏览器=CDP 观测+Desk 键鼠执行；多数标准应用=UIA 观测+UIA 执行；纯绘制/无 AX 应用=像素+Desk 键鼠/宏。默认未匹配应用走像素+Desk（UIA 必须显式由 Profile 启用）。
- 明确像素应用默认动作链：Desk 键鼠 → Desk 宏 → UIA（若 Profile 允许）；Profile 可按应用覆盖。
- 新建参数化宏引擎（仓库当前没有宏执行引擎），不是盲坐标回放。
- 同步文档、测试与 Windows 11 验收口径；不改变现有远程 viewer/relay 主线。

## Capabilities

### New Capabilities

- `cu-observation`：像素帧源与元数据、CDP/UIA 语义观测 Provider、外部模型 grounding 输入输出契约、坐标与快照版本；无 OCR。
- `cu-action`：按 Profile 路由的动作后端（Desk 键鼠/宏、UIA、CDP）、动作结果与前后验证、超时/停止/输入释放、参数化宏配方。
- `app-capability-profiles`：按应用匹配与热更新的观测/动作能力配置及优先级、默认不启用 UIA、任务级版本固定。
- `cu-local-api`：本地配对 token 鉴权的 `observe`/`act`/`events`/Profile API，独立于远程 WebRTC viewer 链路；首期 Keel/Desk 同机 Windows 11。

### Modified Capabilities

无。现有远程控制/媒体链路保持兼容。

## Impact

- 影响代码：`go/internal/bridge`、`go/internal/engine`、`go/internal/nsli`、`packages/agent/src`、`packages/shared`、`apps/fde2e-desk`（后续设置面）、`docs/`；新增本地 CU 服务（宿主定为 Go 侧，随 agent 生命周期）、宏引擎、Profile 注册表与 Provider/动作模块。
- 新接口：本地观察/动作/事件/Profile API（含配对 token、snapshot/动作 id、事件流、错误分类）；App Profile schema；动作结果与验证结构；参数化宏 DSL。
- 跨仓契约：Desk↔Keel CU 契约（端点/schema/token/错误码/事件/版本/幂等键/截图传输）需在实现前冻结；Keel 负责模型 Provider 调用与 Captain 编排，Desk 负责像素/语义观测、坐标、执行与验证。
- 部署拓扑：首期 Keel 与 Desk 同一台 Windows 11 机器，本地 API 只绑定回环；远程部署另行设计安全桥。
- 兼容性：现有 viewer/relay/设备注册协议不变；本地 AI-native API 为增量接口。
- 依赖与边界：与 `jixoai/keel#483` 联动；Dive 作为上层产品/客户端适配，不把新内核塞回 Freefall brain。
- 首期非目标：不建设 OCR 管线；不强制 UIA（对抗性/无 AX 应用可完全只用像素+Desk）；不把 AI 接到浏览器 WebRTC 解码回路；不要求 realtime 语音模型。
