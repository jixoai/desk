# Design: desk-ai-native-cu-kernel

## Context

Desk 目前是远程控制链路：screen-relay 引擎负责采集/编码，Go desk-rtc 桥把 NSL1 视频转为 WebRTC，viewer 消费视频并通过 DataChannel 发 16 字节原始输入记录（`go/internal/nsli/nsli.go`、`go/internal/bridge/bridge.go`、`docs/rtc-bridge.md`）。它面向远程操作者，不向 AI 提供本地观察/动作、语义观测、按应用能力配置、动作结果或验证。

Owner 2026-12-18 方向：Desk 作为 CU 底座，既给像素流也给语义界面；AI 基于语义/视觉做控制，Desk 负责键鼠/宏执行；OCR 彻底放弃；视觉 grounding 由模型 Provider 完成；App Profile 可配置并实时生效。

## 架构

```text
Keel / OwnerBot / Team captain / 外部 Agent
                  │ 本地 AI-native API（鉴权）
                  ▼
┌──────────────────────── Desk CU Kernel ────────────────────────┐
│  Profile Registry                                               │
│   app match → { observe: [...], act: [...], constraints }       │
│                                                                 │
│  Observation                                                    │
│   ├─ pixel provider：frame + window/monitor metadata            │
│   │    → 视觉/决策模型 Provider → normalized bbox/action        │
│   ├─ cdp provider（浏览器 DOM，可配置）                          │
│   ├─ uia provider（仅 Profile 显式启用时）                       │
│   └─ snapshot：version + elements/regions + window/DPI          │
│                                                                 │
│  Action Router                                                  │
│   ├─ desk input backend：键鼠、滚动、拖拽、文本、快捷键、宏配方   │
│   ├─ uia backend：UIA Pattern（Profile 启用）                   │
│   └─ cdp backend：DOM/Input 动作（可选）                        │
│      → result + before/after snapshot + verification             │
│                                                                 │
│  Safety / Session                                               │
│   ├─ input ownership、用户接管、停止、释放全部按键               │
│   ├─ per-task profile pinning；Profile 变更在 observe 边界生效   │
│   └─ 敏感字段/密码遮蔽、日志脱敏                                 │
│                                                                 │
│  Remote transport（现有 Desk）                                  │
│   └─ WebRTC / relay / viewer（人类远程控制，保持独立）          │
└─────────────────────────────────────────────────────────────────┘
```

## 决策

### D1. Desk + Keel 双仓分工，Dive 做上层适配

- **Desk**：CU 观测/执行内核、App Profile、本地 observe/act API；像素视觉与模型 Provider 调用边界。
- **Keel**：OwnerBot、Captain、自由 BotTeam、模型 Provider/工具编排、本地 ASR/TTS 语音封装。
- **Dive**：上层产品/客户端适配，不把新 CU 内核塞回 Freefall brain。
- 本 change 记录 `jixoai/desk#5`；Keel 侧 `jixoai/keel#483`。

### D2. App Capability Profile 同时配置观测与执行

Profile 不是单一“模式”，而是两条独立链：

```yaml
apps:
  - match: { exe: "WeChat.exe" }
    observe: [pixel_vision]
    act: [desk_input, desk_macro]
  - match: { kind: "browser" }
    observe: [cdp]
    act: [desk_input, desk_macro]
  - match: { exe: "WINWORD.EXE" }
    observe: [uia]
    act: [uia_pattern, desk_input]
  - match: { exe: "CanvasApp.exe" }
    observe: [pixel_vision]
    act: [desk_input, desk_macro]
  default:
    observe: [uia, pixel_vision]
    act: [uia_pattern, desk_input]
```

- 匹配优先级：URL/窗口级 > 进程/exe 级 > default。
- Profile 支持版本、更新者（user/AI）、校验与回滚；用户与 AI 可修改并实时生效。
- 运行中任务固定命中版本；配置变更在下一个 observe 边界生效并重新锚定目标，不允许在动作中途切换后端导致快照不一致。
- UIA provider 默认不全局探测；对会监听 UIA 的应用，Profile 直接不配置 UIA。

### D3. 像素视觉与 grounding

- 不使用 OCR 管线或 OCR fallback。
- 视觉/决策模型 Provider 直接接收像素帧与必要元数据，返回结构化结果（动作类型、归一化 bbox 0..1、目标标签/语义、可选置信度/说明）。
- Desk 只做坐标换算（视口/窗口/显示器/DPI/缩放/多屏）、边界校验、动作执行与验证；模型 Provider 可替换，前期用视觉大模型/Jev 决策模型，后续本地小视觉模型走同一契约。
- 模型输出不是直接可信的物理坐标；归一化坐标与执行前校验属于接口契约，不是 fallback。

### D4. 执行后端与优先级

按 Profile 的 `act` 链执行；用户口径是尽量模拟人类操作：

1. **Desk 键鼠**：像素观测应用、无 AX 应用与需要“像人”的操作优先；高层动作/策略由 AI/模型判断，底层键鼠机制由 Desk 确定性处理；
2. **Desk 宏**：鼠标键盘做不好的动作使用参数化宏；
3. **UIA Pattern**：键鼠/宏做不好且 Profile 允许 UIA 时回退；多数标准应用（如 Office）的 Profile 可直接配置 UIA 观测 + UIA 执行；
4. **CDP 动作**：浏览器 Profile 首期配置 CDP 观测 + Desk 键鼠执行（安全性优先），CDP 动作按需启用。

默认像素应用的 `act` 顺序为 Desk 键鼠 → Desk 宏 → UIA（若 Profile 允许）；App Profile 可按应用覆盖该顺序，失败时按 Profile 声明的错误分类回退。

### D5. 动作不是 fire-and-forget

每个 `act` 返回：

- 使用的后端、目标引用/归一化坐标、解析后的屏幕坐标；
- before/after snapshot 或区域；
- 验证结果（像素/语义变化、预期状态、超时）；
- 错误分类（`element_missing`、`uia_blocked`、`cdp_unavailable`、`input_denied`、`verification_failed` 等）；
- 输入接管/释放/停止状态。

### D6. 本地 AI-native API，不走 WebRTC 回路

AI/Keel 通过本地鉴权 API 直接获取帧/语义快照并提交动作；不从浏览器 viewer 的 WebRTC 视频流解码。现有远程 viewer/relay 保持原样，不破坏人类远程控制。

### D7. 宏是参数化配方（本次新建）

Desk 仓库当前没有宏执行引擎（仅有 16 字节原始输入与剪贴板）；Owner 2026-12-18 确认宏引擎纳入本次 change 新建。宏不是盲录制坐标回放；每个宏包含参数、前置条件、步骤（目标引用/视觉锚点/快捷键/文本）与后置验证。首期支持少量高频配方，录制回放仅作为开发辅助。

### D8. 首期 Windows 11 验收

- Chrome/Edge：CDP 观测 + Desk 键鼠执行，验证多标签/iframe/文件弹窗的回退与坐标映射。
- 微信：像素 + Desk 键鼠/宏，验证聊天输入、发送、滚动、高 DPI。
- 一个标准 UIA 应用（如记事本/Office）：UIA 观测 + UIA 执行，验证密码/敏感字段遮蔽与失败回退。
- 明确记录 UIA 阻断应用的真实行为：不把 UIA 作为语义单点。

## 风险与开放项

- **坐标换算**：多屏、混合 DPI、浏览器缩放、页面滚动、iframe、Electron 窗口需独立测试矩阵。
- **CDP**：需要浏览器启用/允许调试连接；文件对话框与原生弹窗不在 CDP 内，必须由 Profile 回退到 Desk 键鼠或视觉。
- **UIA 检测**：对监听 UIA 的应用，配置中完全禁用 UIA；不自动探测。
- **模型 grounding**：不设 OCR fallback；通过 Provider 契约（归一化 bbox/动作/验证）保证可替换性，前期用带视觉的大模型/决策模型。
- **实施前待定**：具体本地小视觉模型候选与评测基准、Profile 存储位置与 UI 入口、宏配方 DSL 最小字段集。

## 验收

- 规格与测试覆盖：Profile 匹配/热更新/任务固定、像素视觉 Provider、CDP/UIA Provider、Desk 键鼠/宏、动作结果与前后验证、本地 API 鉴权。
- Windows 11 实机走查覆盖上述三个应用场景；证据脚本生成并绑定 commit。
- 三轴独立复核（A 安全 / B 功能链路 / C 视觉与设备）P0/P1 清零后才可归档。
