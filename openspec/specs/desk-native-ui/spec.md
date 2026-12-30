# desk-native-ui Specification

## Purpose

TBD - created by archiving change desk-ui-solid-glass. Update Purpose after archive.

## Requirements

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

### Requirement: 导入与风格门禁覆盖全部绕过路径

门禁 MUST 用 TypeScript Program（`moduleDetection: Force`）+ AST 扫描 `App.*` 与 `src/**`（含隐藏/vendor 目录），解析错误 fail closed。app 源码 MUST NOT 出现 `require`/`createRequire` 名称、`node:module`/`module` import/export 或外部 `import = require`。动态 `import()` ONLY 直接 inline 单一编译期常量；常量与未知传播、样式检查 MUST 按下方场景执行。`--self-test` MUST 覆盖规则。

#### Scenario: Node/CJS loader 在 app 源码中一律拒绝

- **GIVEN** 消费者文件（含 `App.ts`、`src/vendor/**`、`src/third_party/**`、`src/.hidden/**`、`.tsx`/`.jsx`）出现 `require`/`createRequire` 标识符、字面量或常量求值结果（含 `"requ" + "ire"`、模板拼接、`declare const require`、跨文件 alias/export、参数传递、`get.call`/`bind`、`new require`、`global.require`/`globalThis.require`、`module["createRequire"]`、解构/对象/返回别名）、`node:module`/`module` import/export 或外部模块 `import = require`
- **WHEN** 运行 import gate
- **THEN** 不论是否调用、是否有本地同名声明，每个命中文件都产生非零退出与可定位违规
- **AND** clean fixture（inline 常量 `import()`、TS namespace alias `import T = N.T`、`text-[13px]` 及拼接、普通 `globalThis` 引用）通过
- **AND** 本策略不承诺覆盖 `eval`/`Function`/动态计算属性等任意混淆

#### Scenario: 动态 import 仅接受直接 inline 常量且未知值 fail closed

- **GIVEN** 消费者文件使用 `import(variable)`、同/跨文件 const 标识符、`import(cond ? "./local" : getPath())`、`target += dyn`/`target &&= dyn`、`[target] = [dyn]`、`({x: target} = {x: dyn})`、`for (target of dyns)` 或 `import(cond ? "./local-a" : "./local-b")`
- **WHEN** 运行 import gate
- **THEN** 这些非 inline/变量/未知/多值参数全部 fail closed
- **AND** 仅直接写在调用处的单一 inline 常量（字面量、常量 template、常量二元 `+`、常量条件）且解析到 app 内非 vendor 路径的 `import()` 通过

#### Scenario: 第二入口与 vendor 常量绕过都被拒绝

- **GIVEN** 消费者文件使用归一化/转义路径、template 插值、二元/模板拼接、正则含引号、JSX 文本撇号等写法，指向 vendored SG 或 `nsh/base`
- **WHEN** 运行 import gate
- **THEN** 相对路径先解析到匹配的 vendor 根（fixture 用独立 vendor 根与归一化/转义路径，不靠字面 vendor 子串），隐藏目录也被扫描，每个文件都产生非零退出与违规

#### Scenario: barrel 漂移被拒绝

- **GIVEN** barrel 导出 `src/sg/ui` 或额外 `nsh/base`
- **WHEN** 运行 import gate
- **THEN** gate 报 barrel 必须恰好一条 public index export，不得额外导出 `nsh/base` 或 demo

#### Scenario: 命名/任意颜色与阴影被拒绝

- **GIVEN** 消费者文件使用 `bg-black`、`text-red-500`、`border-gray-200`、`bg-[red]`、`text-[#fff]`、`border-[1px_solid_red]`、`bg-[linear-gradient(red,blue)]`、`shadow-[...]`、`rounded-[...]`、字面 hex/`oklch()`/`rgb()`，或常量拼接/template/条件表达式求值后命中这些 token
- **WHEN** 运行 import gate
- **THEN** 每条样式命中的文件都产生违规
- **AND** 仅使用 `text-[13px]`、`border-[1.5px]` 及其常量拼接/template 的 clean fixture 通过

### Requirement: 二进制分发包含 MIT notices

`install-app.sh` SHALL 在 `nsh package` 后把 NSH-Solid-Glass `LICENSE`/`NOTICE` 与含 SG、DeepLethe theme MIT 全文的 `THIRD_PARTY_NOTICES.md` 写入 `.app/Contents/Resources/licenses/`，随后按原身份、entitlements 与 runtime 选项重签，并 `codesign --verify --deep --strict`。`--package-only` MUST 在 CI 中验证真实 `.app` 的这些文件存在且签名有效，不安装 `/Applications`。README MUST 记录重签在公证/staple 之前的顺序、`--timestamp` 说明与 Developer ID 签名机核对命令；ad-hoc CI 不验证 Developer ID、公证、staple 或 `spctl`。

#### Scenario: 打包产物含许可且签名有效

- **WHEN** CI 在 macOS 上运行 `NSH_SIGN_IDENTITY=adhoc install-app.sh --package-only`
- **THEN** 产物 `.app/Contents/Resources/licenses/` 含三份文件
- **AND** `codesign --verify --deep --strict` 通过

### Requirement: 原生 toolchain 与窗口约束

CI MUST 在 macOS runner 上用 `native-shell/setup-nsh` 固定 nsh `0.10.1` 运行 `nsh check`/`nsh test`/`nsh build`，优先使用 runner 预装 cargo 而不是未 pin 的 rustup 安装器。coach `Window.open` MUST 显式声明 `minSize = maxSize = 460×480` 且 `resizable: false`，不得继承主窗口 `window.minSize` 的 760×560 约束。

#### Scenario: 主窗口最小尺寸不夹住 coach

- **GIVEN** `nsh.json` 主窗口 minSize 为 760×560
- **WHEN** coach 以 panel 打开
- **THEN** coach 的 per-window 约束固定为 460×480
- **AND** `apps/fde2e-desk/test/window-config.test.mjs` 作为 source-text drift guard 守住该配置（不运行 AppKit；真实约束由 macOS 实机走查确认）
