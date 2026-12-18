# cu-observation

## ADDED Requirements

### Requirement: 像素观测由视觉模型 Provider 直接产出结构化 grounding

Desk SHALL 向模型 Provider 提供屏幕像素帧与窗口/显示器元数据，并接受 Provider 返回的结构化结果（动作类型、归一化目标 bbox、可选标签/说明）。Desk MUST NOT 建立 OCR 管线或 OCR fallback 来决定动作。Desk MUST 将归一化坐标换算到物理屏幕坐标并做边界校验。

#### Scenario: 视觉模型返回目标框

- **GIVEN** 某应用 Profile 的 observe 链为像素视觉且提供了当前窗口帧
- **WHEN** 模型 Provider 返回 `{action:"click", bbox:{x,y,w,h}}`
- **THEN** Desk 输出带归一化框的观察结果与换算后的物理屏幕坐标
- **AND** 不调用任何 OCR 组件，不因 OCR 缺失而拒绝该结果

#### Scenario: 无模型结果时不伪造坐标

- **WHEN** 模型 Provider 未返回目标框或返回越界框
- **THEN** Desk 返回可读错误并拒绝执行点击
- **AND** MUST NOT 使用 OCR 或猜测坐标填充

### Requirement: 语义观测 Provider 可按应用配置

Desk SHALL 支持 CDP 与 UIA 观测 Provider，并按 App Profile 的 `observe` 链启用。每个 Provider MUST 返回带 snapshot 版本、目标引用、role/name/bounds/state、来源标识的快照；UIA MUST 仅在 Profile 显式配置时启用，MUST NOT 对未配置应用自动探测。

#### Scenario: 浏览器 CDP 观测

- **GIVEN** 浏览器 Profile 的 observe 链为 CDP
- **WHEN** 对当前页面执行 observe
- **THEN** 返回含页面/框架信息、节点引用与 bounds 的快照
- **AND** 不访问 UIA Provider

#### Scenario: UIA 未启用

- **GIVEN** 某应用 Profile 未包含 UIA
- **WHEN** 执行 observe 或 act
- **THEN** 不调用 UIA Provider，不产生 UIA 探测
- **AND** 该应用仅使用 Profile 声明的像素/其他 Provider

### Requirement: 观察快照与失效重锚定

每次观察 MUST 返回可失效的 snapshot 版本；目标在页面/窗口变化后 MUST 被重新锚定，MUST NOT 使用过期元素引用或过期坐标执行动作。观察结果 MUST 携带窗口/显示器/DPI/缩放元数据。

#### Scenario: 快照变化

- **GIVEN** 上一次观察返回 snapshot v1 与目标引用
- **WHEN** 窗口布局变化后提交使用 v1 的动作
- **THEN** Desk 返回过期引用错误并要求重新 observe
- **AND** 不点击旧坐标
