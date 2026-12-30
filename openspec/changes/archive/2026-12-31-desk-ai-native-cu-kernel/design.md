# Design: desk-ai-native-cu-kernel

## Context

Desk 目前是远程控制链路：screen-relay 引擎负责采集/编码，Go desk-rtc 桥把 NSL1 视频转为 WebRTC，viewer 消费视频并通过 DataChannel 发 16 字节原始输入记录（`go/internal/nsli/nsli.go`、`go/internal/bridge/bridge.go`、`docs/rtc-bridge.md`）。它面向远程操作者，不向 AI 提供本地观察/动作、语义观测、按应用能力配置、动作结果或验证。

Owner 2026-12-18 方向：Desk 作为 CU 底座，既给像素流也给语义界面；AI 基于语义/视觉做控制，Desk 负责键鼠/宏执行；OCR 彻底放弃；视觉 grounding 由模型 Provider 完成，Provider 对接归 Keel；App Profile 可配置并实时生效。

## 架构

```text
Keel / OwnerBot / Team captain / 外部 Agent（首期同机 Windows 11）
                  │ 本地 AI-native API：配对 token、回环
                  ▼
┌──────────────────────── Desk CU Kernel ────────────────────────┐
│  Profile Registry                                               │
│   app match → { observe: [...], act: [...], constraints }       │
│                                                                 │
│  Observation                                                    │
│   ├─ pixel：frame + window/monitor/DPI metadata（不调用模型）   │
│   ├─ cdp：浏览器 DOM 语义快照（可配置）                         │
│   ├─ uia：元素引用/role/name/bounds/states/actions（仅显式启用） │
│   └─ snapshot：version + elements/regions + window/DPI          │
│                                                                 │
│  Action Router                                                  │
│   ├─ desk input backend：键鼠、滚动、拖拽、文本、快捷键         │
│   ├─ desk macro engine：参数化配方（本次新建）                  │
│   ├─ uia backend：UIA Pattern（Profile 显式启用）               │
│   └─ cdp backend：DOM/Input 动作（可选）                        │
│      → result + before/after snapshot + verification             │
│                                                                 │
│  Safety / Session                                               │
│   ├─ 输入所有权（远程操作者 vs AI 互斥）、用户接管、停止、释放   │
│   ├─ 任务启动时 pin Profile 版本；新任务用新版本                 │
│   └─ 窗口级遮罩/用户暂停；日志脱敏                              │
│                                                                 │
│  Remote transport（现有 Desk）                                  │
│   └─ WebRTC / relay / viewer（人类远程控制，保持独立）          │
└─────────────────────────────────────────────────────────────────┘

上层调用链（Keel/Captain）：
Desk observe → 像素帧/语义快照 → Keel 调模型 Provider（视觉大模型/Jev/本地小视觉模型）
             → 归一化 bbox/动作 → Desk act → 执行 + 验证
```

## 决策

### D1. Desk + Keel 双仓分工，Dive 做上层适配

- **Desk**：CU 观测/执行内核、App Profile、本地 observe/act API、像素帧与语义 Provider、坐标换算、执行与验证。
- **Keel**：OwnerBot、Captain、自由 BotTeam、模型 Provider 编排/调用（视觉大模型、Jev/decision、本地小视觉模型、本地 ASR/TTS 语音适配）、工具桥。
- **Dive**：上层产品/客户端适配，不把新 CU 内核塞回 Freefall brain。
- 首期 Keel 与 Desk **同机 Windows 11** 运行；本地 API 只绑定回环。远程 Keel 调用 Desk 不在首期范围，若要做需另立安全桥 change。
- 本 change 记录 `jixoai/desk#5`；Keel 侧 `jixoai/keel#483`。

### D2. App Capability Profile 同时配置观测与执行

Profile 是两条独立链：

```yaml
apps:
  - match: { exe: "WeChat.exe" }
    observe: [pixel]
    act: [desk_input, desk_macro]
  - match: { kind: "browser" }
    observe: [cdp]
    act: [desk_input, desk_macro]
  - match: { exe: "WINWORD.EXE" }
    observe: [uia]
    act: [uia_pattern, desk_input]
  - match: { exe: "CanvasApp.exe" }
    observe: [pixel]
    act: [desk_input, desk_macro]
  default:
    observe: [pixel]
    act: [desk_input, desk_macro]  # default 不启用 UIA
```

- 匹配优先级：URL/窗口级 > 进程/exe 级 > default。
- **default 不启用 UIA**：`default.observe=[pixel]`、`default.act=[desk_input, desk_macro]`；UIA 只能由具体应用 Profile 显式加入，避免对监听 UIA 的应用自动探测。若 `act` 链写了 `uia_pattern` 但该 Profile 未启用 UIA，则 Profile 保存校验 MUST 拒绝并返回可读错误。
- Profile 支持版本、更新者（user/AI）、校验与回滚；用户与 AI 可修改，**新任务立即使用新版本**。
- 运行中任务在**启动时固定 Profile 版本**；新配置只影响新任务。若用户要运行中切换，应停止/重开任务，避免单次动作中途切换后端导致快照不一致。
- UIA provider 默认不全局探测；对会监听 UIA 的应用，Profile 直接不配置 UIA。

### D3. 像素视觉与 grounding 边界

- 不使用 OCR 管线或 OCR fallback。
- **谁调用 Provider**：Keel/Captain 调用模型 Provider（视觉大模型/Jev decision/后续本地小视觉模型），输入来自 Desk `observe` 的像素帧/元数据（或 Keel 已获取的截图引用）；Provider 输出结构化动作/归一化 bbox 0..1。
- Desk 不持有模型 Provider 凭据，不反向依赖 Keel；Desk 接收上层传来的归一化 bbox/动作，做坐标换算（视口/窗口/显示器/DPI/缩放/多屏）、边界校验、执行与验证。
- 模型 Provider 可替换；归一化坐标与边界校验属于接口契约，不是 fallback。

### D4. 执行后端与优先级

按 Profile 的 `act` 链执行；用户口径是尽量模拟人类操作：

1. **Desk 键鼠**：像素观测应用、无 AX 应用与需要“像人”的操作优先；高层动作/策略由 AI/模型判断，底层键鼠机制由 Desk 确定性处理；
2. **Desk 宏**：鼠标键盘做不好的动作使用参数化宏；
3. **UIA Pattern**：键鼠/宏做不好且 Profile 允许 UIA 时回退；多数标准应用（如 Office）的 Profile 可直接配置 UIA 观测 + UIA 执行；
4. **CDP 动作**：浏览器 Profile 首期配置 CDP 观测 + Desk 键鼠执行（安全性优先），CDP 动作按需启用。

默认像素应用的 `act` 顺序为 Desk 键鼠 → Desk 宏 → UIA（若 Profile 允许）；App Profile 可按应用覆盖该顺序，失败时按 Profile 声明的错误分类回退。Linux/远程操作者与 AI 输入需通过输入所有权互斥，用户接管优先。

### D5. 动作不是 fire-and-forget

每个 `act` 返回：

- 使用的后端、目标引用/归一化坐标、解析后的屏幕坐标；
- before/after snapshot 或区域；
- 验证结果（像素/语义变化、预期状态、超时）；
- 错误分类（`element_missing`、`uia_blocked`、`cdp_unavailable`、`input_denied`、`verification_failed` 等）；
- 输入接管/释放/停止状态。

对破坏性/易重复动作（点击、发送、提交）MUST 定义 retryability 与幂等键，禁止因重试造成二次点击/重复发送。

### D6. 本地 AI-native API 与配对鉴权

- AI/Keel 通过本地 API 直接获取帧/语义快照并提交动作；不从浏览器 viewer 的 WebRTC 视频流解码。
- 首期新增独立**本地 CU API token/配对码**（不是 engine token、不是 lan.key）：首次启动生成/配对，写入用户级安全存储，支持轮换/撤销/权限范围，只绑定回环；Keel 通过同机配对流程获取。
- 事件流定为**本地 SSE**（HTTP 长连接，便于同机 Keel/Agent 消费），包含窗口切换、焦点变化、用户接管、停止；事件源以 **WinEventHook** 为主、前台窗口/焦点轻量轮询为兜底，并在单测/实机测试。
- AI/Keel 订阅事件；收到 `user_takeover`/`stop` 后必须取消当前 Captain/Team 动作。

### D7. 宏是参数化配方（本次新建）

Desk 仓库当前没有宏执行引擎（仅有 16 字节原始输入与剪贴板）；Owner 2026-12-18 确认宏引擎纳入本次 change 新建。宏不是盲录制坐标回放；每个宏包含参数 schema、前置条件、步骤（目标引用/视觉锚点/快捷键/文本）与后置验证，带版本/存储。首期支持少量高频配方，录制回放仅作为开发辅助。

### D8. 首期 Windows 11 验收

- Chrome/Edge：CDP 观测 + Desk 键鼠执行，验证多标签/iframe/文件弹窗的回退与坐标映射。
- 微信：像素 + Desk 键鼠/宏，验证聊天输入、发送、滚动、高 DPI。
- 一个标准 UIA 应用（如记事本/Office）：UIA 观测 + UIA 执行，验证密码/敏感字段遮蔽与失败回退。
- **一个无 AX 纯绘制应用**：像素观测 + Desk 键鼠/宏，验证 UIA 完全不探测与停止/接管。
- 明确记录 UIA 阻断应用的真实行为：不把 UIA 作为语义单点；像素路径只做窗口级遮罩/用户暂停，不做无法验收的语义密码识别承诺。

### D9. 本地 CU 服务宿主与生命周期

本地 CU API 建议放在 Go 侧（复用 bridge/engine 的 loopback 与生命周期），随 agent 启动并在 agent 退出时回收；端口/启动顺序/崩溃回收/Windows 服务自启动策略在实现任务中定义与测试。现有 `docs/architecture-v2.md` 与 `docs/rtc-bridge.md` 的桥状态描述需一并统一（前者标题“已退役”与正文/后者冲突）。

## 风险与开放项

- **坐标换算**：多屏、混合 DPI、浏览器缩放、页面滚动、iframe、Electron 窗口需独立测试矩阵。
- **CDP**：需要浏览器启用/允许调试连接；文件对话框与原生弹窗不在 CDP 内，必须由 Profile 回退到 Desk 键鼠或视觉。
- **UIA 检测**：对监听 UIA 的应用，配置中完全禁用 UIA；不自动探测。
- **模型 grounding**：不设 OCR fallback；由 Keel 侧 Provider 契约（归一化 bbox/动作/验证）保证可替换性。
- **任务固定 vs 实时**：新任务立即用新版本；在跑任务固定旧版本，用户可停止/重开切换。
- **实施前待定**：本地小视觉模型候选与评测基准、Profile 存储位置与 UI 入口、宏 DSL 最小字段集、本地 CU 服务端口/启动顺序细节、现有 architecture/rtc-bridge 文档状态统一。
- **跨仓契约**：Desk 与 Keel 需冻结一份共享的 CU contract（端点、JSON schema、token/配对、错误码、事件、版本、幂等键、截图传输）。

## 验收

- 规格与测试覆盖：Profile 匹配/热更新/任务固定、像素帧源与外部 grounding 接口、CDP/UIA Provider（含 default 不启用 UIA 的负向断言）、Desk 键鼠/宏、动作结果与前后验证、本地 API 鉴权/配对 token、事件/接管、无 AX 应用。
- Windows 11 实机走查覆盖 Chrome/Edge、微信、标准 UIA、无 AX 四类场景；证据脚本生成并绑定 commit。
- 三轴独立复核（A 安全 / B 功能链路 / C 视觉与设备）P0/P1 清零后才可归档。
