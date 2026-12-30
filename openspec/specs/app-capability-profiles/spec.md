# app-capability-profiles Specification

## Purpose

TBD - created by archiving change desk-ai-native-cu-kernel. Update Purpose after archive.

## Requirements

### Requirement: 按应用配置观测链与动作链

Desk SHALL 支持 App Capability Profile，为每个应用分别配置观测 Provider 链和动作后端链，以及前台/后台、是否允许 UIA/CDP、窗口级遮罩/用户暂停等约束。匹配 MUST 支持可执行文件/进程、窗口类/标题、浏览器 URL/域名与默认项，并定义明确优先级。默认 Profile MUST NOT 启用 UIA；UIA 只能由具体应用 Profile 显式加入。

#### Scenario: 微信与浏览器配置不同的链

- **GIVEN** Profile 为微信配置像素观测 + Desk 键鼠执行，为浏览器配置 CDP 观测 + Desk 键鼠执行
- **WHEN** 分别对微信与浏览器执行 observe/act
- **THEN** 微信不调用 CDP/UIA，浏览器使用 CDP 观测并走 Desk 键鼠执行
- **AND** 实际命中的 Profile 与后端写入动作 trace

#### Scenario: 未匹配应用走 default 且不探测 UIA

- **GIVEN** 某应用未命中任何具体 Profile
- **WHEN** 保存/启动/执行 observe 或 act
- **THEN** 使用 default（像素 + Desk 键鼠/宏）
- **AND** 不产生任何 UIA 探测

#### Scenario: 窗口/URL 优先于进程默认

- **GIVEN** 进程匹配与某 URL/窗口匹配同时命中且链不同
- **WHEN** 执行 observe/act
- **THEN** 使用更高优先级的 URL/窗口级 Profile
- **AND** trace 记录该 Profile 的版本

### Requirement: Profile 实时更新与任务级固定

用户与 AI SHALL 能创建、修改 App Profile 并实时生效，更新 MUST 经过 schema 校验且可回滚（乐观并发/版本）。新任务 MUST 立即使用最新 Profile 版本；正在运行的任务 MUST 在启动时 pin 其命中版本，任务生命周期内不切换版本。若用户要运行中切换，应停止或重开任务。

#### Scenario: 运行中修改 Profile

- **GIVEN** 任务 A 在启动时 pin Profile v1
- **WHEN** 用户或 AI 将同一应用 Profile 更新为 v2
- **THEN** 任务 A 继续使用 v1 直至结束
- **AND** 新启动的任务 B 使用 v2
- **AND** 不发生单次动作中途切换后端

#### Scenario: 无效或回滚配置

- **WHEN** 提交缺少 match 或包含未知 Provider 的 Profile
- **THEN** Desk 拒绝保存并返回可读错误
- **AND** 已生效版本保持不变

#### Scenario: 默认或具体 Profile 冲突的 UIA 配置

- **WHEN** 提交在 default 中启用 UIA 的 Profile，或 act 链引用 uia_pattern 但 observe 未启用 UIA 的具体 Profile
- **THEN** Desk 拒绝保存并返回可读错误
- **AND** 不产生隐式 UIA 探测

### Requirement: UIA 配置负向约束

Desk MUST NOT 在 Profile 保存、启动或 default 执行时全局扫描所有应用 UIA；对于未显式启用 UIA 的应用，任何路径都不得访问 UIA Provider。

#### Scenario: 保存像素 Profile

- **WHEN** 保存 observe 仅含像素的微信 Profile
- **THEN** 保存与后续运行均不访问 UIA Provider
