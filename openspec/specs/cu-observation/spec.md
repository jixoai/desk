# cu-observation Specification

## Purpose

TBD - created by archiving change desk-ai-native-cu-kernel. Update Purpose after archive.

## Requirements

### Requirement: Pixel Provider 返回帧与元数据，不调用模型 Provider

Desk SHALL 提供像素观测 Provider：返回屏幕/区域帧与窗口、显示器、DPI、缩放元数据。Desk MUST NOT 在像素 Provider 内调用视觉/决策模型 Provider 或持有其凭据；模型 grounding 由 Keel/上层 Agent 调用外部 Provider 完成。上层可把模型返回的归一化 bbox/动作传给 Desk，Desk MUST 换算到物理屏幕坐标并做边界校验。Desk MUST NOT 建立 OCR 管线或 OCR fallback。

#### Scenario: 像素帧供上层调用模型

- **GIVEN** 某应用 Profile 的 observe 链为像素
- **WHEN** 上层调用本地 observe
- **THEN** Desk 返回当前帧/区域与窗口/显示器/DPI/缩放元数据和 snapshot_id
- **AND** Desk 不发起任何模型 Provider 请求、不调用 OCR

#### Scenario: 上层传回归一化框

- **GIVEN** 上层 Provider 返回 `{action:"click", bbox:{x,y,w,h}}`（归一化 0..1）
- **WHEN** 上层调用 Desk act
- **THEN** Desk 换算为物理屏幕坐标并校验边界后执行
- **AND** 越界框返回可读错误并拒绝执行

#### Scenario: 无模型结果时不伪造坐标

- **WHEN** 上层未提供目标框/动作或提供越界框
- **THEN** Desk 返回可读错误并拒绝执行
- **AND** MUST NOT 使用 OCR 或猜测坐标填充

### Requirement: 语义观测 Provider 可按应用配置

Desk SHALL 支持 CDP 与 UIA 观测 Provider，并按 App Profile 的 `observe` 链启用。每个 Provider MUST 返回带 snapshot 版本、目标引用、role/name/bounds/state、来源标识的快照；UIA MUST 仅在 Profile 显式配置时启用，MUST NOT 对未配置应用自动探测。

#### Scenario: 浏览器 CDP 观测

- **GIVEN** 浏览器 Profile 的 observe 链为 CDP
- **WHEN** 对当前页面执行 observe
- **THEN** 返回含页面/框架信息、节点引用与 bounds 的快照
- **AND** 不访问 UIA Provider

#### Scenario: default / 未启用 UIA 不探测

- **GIVEN** 应用使用 default Profile 或任一未包含 UIA 的 Profile
- **WHEN** 执行 observe 或 act
- **THEN** 不调用 UIA Provider，不产生 UIA 探测
- **AND** 该应用仅使用 Profile 声明的像素/其他 Provider

### Requirement: 观察快照与失效重锚定

每次观察 MUST 返回可失效的 snapshot 版本；目标在页面/窗口变化后 MUST 被重新锚定，MUST NOT 使用过期元素引用或过期坐标执行动作。观察结果 MUST 携带窗口/显示器/DPI/缩放元数据与 Profile 版本。

#### Scenario: 快照变化

- **GIVEN** 上一次观察返回 snapshot v1 与目标引用
- **WHEN** 窗口布局变化后提交使用 v1 的动作
- **THEN** Desk 返回过期引用错误并要求重新 observe
- **AND** 不点击旧坐标
