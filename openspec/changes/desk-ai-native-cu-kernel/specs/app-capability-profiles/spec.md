# app-capability-profiles

## ADDED Requirements

### Requirement: 按应用配置观测链与动作链

Desk SHALL 支持 App Capability Profile，为每个应用分别配置观测 Provider 链和动作后端链，以及前台/后台、是否允许 UIA/CDP、敏感字段遮蔽等约束。匹配 MUST 支持可执行文件/进程、窗口类/标题、浏览器 URL/域名与默认项，并定义明确优先级。

#### Scenario: 微信与浏览器配置不同的链

- **GIVEN** Profile 为微信配置像素观测 + Desk 键鼠执行，为浏览器配置 CDP 观测 + Desk 键鼠执行
- **WHEN** 分别对微信与浏览器执行 observe/act
- **THEN** 微信不调用 CDP/UIA，浏览器使用 CDP 观测并走 Desk 键鼠执行
- **AND** 实际命中的 Profile 与后端写入动作 trace

#### Scenario: 窗口/URL 优先于进程默认

- **GIVEN** 进程匹配与某 URL/窗口匹配同时命中且链不同
- **WHEN** 执行 observe/act
- **THEN** 使用更高优先级的 URL/窗口级 Profile
- **AND** trace 记录该 Profile 的版本

### Requirement: Profile 实时更新与任务级固定

用户与 AI SHALL 能创建、修改 App Profile 并实时生效，更新 MUST 经过 schema 校验且可回滚。运行中的任务 MUST 固定其命中版本；新配置 MUST 在下一个观察边界生效并重新锚定目标，MUST NOT 在单次动作中途切换后端。

#### Scenario: 运行中修改 Profile

- **GIVEN** 任务 A 使用 Profile v1 的 observe/act 链正在运行
- **WHEN** 用户或 AI 更新同一应用 Profile 为 v2
- **THEN** 任务 A 当前动作完成后在下一个 observe 边界切到 v2 并重新锚定
- **AND** 不因中途切换导致旧快照引用直接执行

#### Scenario: 无效或回滚配置

- **WHEN** 提交缺少 match 或包含未知 Provider 的 Profile
- **THEN** Desk 拒绝保存并返回可读错误
- **AND** 已生效版本保持不变

### Requirement: UIA 不自动探测

对于 Profile 未启用 UIA 的应用，Desk MUST NOT 探测 UIA 可用性；禁止在 Profile 保存/启动时全局扫描所有应用 UIA。

#### Scenario: 保存像素 Profile

- **WHEN** 保存 observe 仅含像素视觉的微信 Profile
- **THEN** 保存与后续运行均不访问 UIA Provider
