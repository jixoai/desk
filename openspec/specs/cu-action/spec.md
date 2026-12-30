# cu-action Specification

## Purpose

TBD - created by archiving change desk-ai-native-cu-kernel. Update Purpose after archive.

## Requirements

### Requirement: 动作后端按 Profile 路由

Desk MUST 按 App Profile 的 `act` 链路由高层动作到可配置后端：Desk 键鼠/宏、UIA Pattern、CDP 动作。Desk 键鼠后端 MUST 支持点击、双击、右键、拖拽、滚动、文本输入、快捷键与参数化宏；执行前 MUST 校验目标窗口/焦点与屏幕边界，执行后 MUST 释放按住的键鼠状态。像素应用默认 `act` 顺序 MUST 为 Desk 键鼠 → Desk 宏 → UIA（若 Profile 允许），但 App Profile MAY 按应用覆盖该顺序；不得把单一顺序硬编码为所有应用唯一策略。

#### Scenario: 像素应用走 Desk 键鼠

- **GIVEN** Profile 的 act 链为 Desk 键鼠并给出合法目标坐标
- **WHEN** 提交点击/输入/滚动动作
- **THEN** Desk 通过键鼠后端执行并返回实际坐标与所用后端
- **AND** 不调用 UIA Pattern

#### Scenario: 标准应用走 UIA

- **GIVEN** Profile 的 act 链首位为 UIA Pattern 且目标元素仍有效
- **WHEN** 提交 invoke/set_value/click
- **THEN** Desk 使用对应 UIA Pattern 执行并返回结果
- **AND** 失败时按 Profile 声明的错误分类决定是否回退

### Requirement: 动作结果与前后验证

每个动作 MUST 返回执行结果（成功/失败/错误分类）、所用后端、目标引用或坐标、before/after 观察快照或区域、验证结果与耗时。Desk MUST 支持超时、重试策略和幂等保护；验证失败 MUST NOT 报告为成功。对点击/发送/提交等破坏性或易重复动作，MUST 定义 retryability 与幂等键，禁止重试导致二次点击或重复发送。

#### Scenario: 动作后的验证

- **WHEN** 一个动作执行完成且 Profile 声明需要验证
- **THEN** Desk 返回 before/after 快照及验证结果
- **AND** 若验证未通过则结果标记为失败并给出错误分类

### Requirement: 用户接管、停止与输入安全

Desk MUST 在用户接管、停止请求或任务取消时立即中止当前动作，释放按键/鼠标状态，并拒绝后续未授权动作。不得在用户接管后继续注入输入。

#### Scenario: 动作中途停止

- **WHEN** 用户按下停止或接管时 Desk 正在按住按键/拖拽
- **THEN** 当前动作终止并释放所有按住的输入
- **AND** 后续动作返回已停止错误

### Requirement: 宏为带条件的参数化配方

宏 MUST 定义为带参数、前置条件、步骤与后置验证的配方；MUST NOT 将盲坐标录制回放作为生产宏。

#### Scenario: 宏参数与验证

- **GIVEN** 一个搜索宏接收 `query` 参数并声明步骤与预期界面变化
- **WHEN** 调用该宏
- **THEN** Desk 执行参数化步骤并运行后置验证
- **AND** 前置条件不满足时返回失败而不盲目执行
