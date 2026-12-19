# desk-native-ui

## ADDED Requirements

### Requirement: NSH-Solid-Glass 是原生应用唯一 UI 源

`apps/fde2e-desk` SHALL 只通过 `src/ui/solid-glass.ts` 这一 thin barrel 消费 `third_party/nsh-solid-glass/src/sg/index`。除该 barrel 外，应用源码 MUST NOT 直接 import `third_party/nsh-solid-glass/src/sg/**`，也 MUST NOT 直接 import `nsh/base` 来手写按钮、芯片、卡片等控件外观。应用 MUST 使用 SG 的 stock 主题与 material，不得在应用内覆盖 `glass-*`、`primary*`、圆角或阴影 recipe。

#### Scenario: 只有 barrel 能触达 vendored SG

- **GIVEN** 应用源码与 `third_party/nsh-solid-glass` submodule 都在工作区
- **WHEN** import gate 扫描 `apps/fde2e-desk/App.tsx` 与 `apps/fde2e-desk/src/**`
- **THEN** 只有 `src/ui/solid-glass.ts` 可以 import public `src/sg/index`
- **AND** 任何第二个 vendor 入口、drifted barrel、`nsh/base` 直连或遗留 emerald/amber/shadcn 颜色 token 都会使 gate 非零退出

#### Scenario: 主题是 stock 的精确副本

- **GIVEN** submodule pin 在 `sg-v1.6.0`
- **WHEN** 比较 `apps/fde2e-desk/theme.solid-glass.json` 与 `third_party/nsh-solid-glass/theme/solid-glass.json`
- **THEN** light/dark/theme 的每个 key 与值完全一致
- **AND** 任何新增颜色 key、视觉覆盖或旧 hex 都会使测试失败

### Requirement: 原生窗口与 shell 保留系统语义

主窗口 SHALL 使用 SG `NativeShell` 并使用 `nsh.json` 的 hidden titlebar / transparent window 配置；coach 引导浮窗 MUST 继续使用独立的透明、无边框、不抢焦点、固定尺寸 `Window.open` 面板，不套 shell。窗口、托盘、`process`、TCC 探针、launchd 服务托管与 coach 浮窗行为 MUST 保持不变。

#### Scenario: 主窗口迁移后仍可被托盘找回

- **GIVEN** 用户关闭主窗口
- **WHEN** 用户点击托盘图标或「打开窗口」
- **THEN** 主窗口重新显示并获得焦点
- **AND** 服务进程与 launchd 状态不受窗口关闭影响

#### Scenario: coach 浮窗不抢焦点

- **GIVEN** 用户点击「去授权」
- **WHEN** 系统设置与 coach 浮窗同时出现
- **THEN** coach 浮窗仍为 floating panel、transparent、frame none、focusable/activate false
- **AND** 用户可直接在系统设置里操作，卡片自己轮询探针并在授权后变绿

### Requirement: 授权与服务状态语义不变

UI 迁移 MUST 保留 `src/model.ts` 与 `src/codec-policy.ts` 的业务判定：已提交即推进、重启前不假装已授权、全绿不给重启、重启后未生效退回待授权、输入监控不阻断主流程、编码策略与宿主实况分离。状态颜色 MUST 使用 SG semantic tones（success/warning/muted 等），不得硬编码 emerald/amber。

#### Scenario: 两项主权限已提交但未生效

- **GIVEN** 辅助功能与屏幕录制都已提交，探针仍为 false
- **WHEN** 渲染授权页
- **THEN** 两项显示「待重启生效」的 warning tone，而不是已授权
- **AND** 页面给出一次重启 CTA

#### Scenario: 全部生效后自动进入服务页

- **GIVEN** 应用启动时两项主权限都已生效
- **WHEN** 主窗口完成首帧
- **THEN** 当前页为「服务」
- **AND** 用户仍可导航到「授权」页复查

#### Scenario: 编码通道实况不冒充策略

- **GIVEN** 某编码策略开着但宿主没有硬编或没有 viewer
- **WHEN** 渲染编码芯片
- **THEN** 空闲/未启用使用 muted tone，软编使用 warning tone
- **AND** 只有正在产帧或有人连接时才显示 in-use 状态
