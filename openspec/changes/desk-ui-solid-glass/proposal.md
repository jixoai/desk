# Desk 原生 UI 迁移到 NSH-Solid-Glass（desk-ui-solid-glass）

## Why

Desk 的原生 macOS 应用（`apps/fde2e-desk`）目前只用 `nsh` / `nsh/desktop` / `nsh/base`，界面里的按钮、状态芯片、步骤卡、警告块都是手写 `View` + shadcn 风格 class 拼出来的：`App.tsx` 硬编码 emerald/amber 色值并自定义 `PrimaryButton`/`SecondaryButton`，`src/CoachCard.tsx`、`src/CodecChips.tsx` 重复同样的手写控件。这与 Owner 已确定的「NSH-Solid-Glass 是 fde2e 唯一 UI 库、原样消费、不手绘控件」不一致，也让主题、圆角、状态语义和后续升级各自漂移。

本 change 记录问题：`jixoai/desk#31`。

## What Changes

- 以 git submodule 引入 `jixoai/nsh-solid-glass`，路径 `third_party/nsh-solid-glass`，pin 公开 tag `sg-v1.6.0`（不发布 npm，不在仓库内改上游源码）。
- 新增唯一 thin barrel `apps/fde2e-desk/src/ui/solid-glass.ts`，只导出 `third_party/nsh-solid-glass/src/sg/index`；新增 import gate（只有 barrel 可以 import `src/sg/**`，并禁止消费者直接 import `nsh/base`、遗留 emerald/amber/shadcn 颜色 token），带 self-test 与 CI。
- `apps/fde2e-desk/nsh.json` 指向 stock `theme.solid-glass.json`（应用根精确副本，无颜色/视觉覆盖），并配置 hidden titlebar + transparent window 以配合 SG 原生 shell；coach 浮窗继续使用自己的透明、不抢焦点、固定尺寸窗口。
- 主窗口改用 SG `NativeShell`，内容分为「授权」「服务」两页；保留原有自动流转语义：两项主权限全部生效后自动进入服务页，用户仍可回到授权页复查。
- 迁移 `App.tsx`、`src/CoachCard.tsx`、`src/CodecChips.tsx` 到 SG 原生组件：`Button`、`Card`/`CardHeader`/`CardTitle`/`CardDescription`/`CardContent`/`CardFooter`、`Badge`、`Dot`、`Alert`、`Empty`、`Spinner`、`Separator`、`Section`、`NativeShell`；删除手写按钮、emerald/amber 色值和 shadcn class 拼接。
- 保留窗口、托盘、进程执行、TCC 探针、launchd 服务托管、coach 浮窗行为与 `src/model.ts` / `src/codec-policy.ts` 业务逻辑不变；新增纯函数页面路由与 UI 状态映射测试。
- 文档与证据：更新 `apps/fde2e-desk/README.md`，说明 SG 消费方式、pin、gate、主题等价、NSH 工具链限制与 macOS 实机走查待办；`install-app.sh` 把 SG LICENSE/NOTICE 与含 DeepLethe MIT 全文的 `THIRD_PARTY_NOTICES.md` 写入 `.app/Contents/Resources/licenses/` 并重签/校验。

## Capabilities

### New Capabilities

- `desk-native-ui`：Desk 原生应用的 UI 源、主题、shell、控件与导入门禁约束。

### Modified Capabilities

无。远程控制、媒体、relay、Go 桥与 `packages/web` 不改变。

## Impact

- 影响代码：`apps/fde2e-desk/App.tsx`、`apps/fde2e-desk/src/CoachCard.tsx`、`apps/fde2e-desk/src/CodecChips.tsx`、`apps/fde2e-desk/src/ui/solid-glass.ts`、`apps/fde2e-desk/src/ui-routing.ts`、`apps/fde2e-desk/nsh.json`、`apps/fde2e-desk/theme.solid-glass.json`、`apps/fde2e-desk/test/*`、`apps/fde2e-desk/README.md`、`apps/fde2e-desk/scripts/install-app.sh`、`apps/fde2e-desk/THIRD_PARTY_NOTICES.md`、仓库根 `scripts/solid-glass-imports.mjs`、`.github/workflows/ci.yml`、`package.json`、`.gitmodules`、`third_party/nsh-solid-glass`。
- 新依赖：`jixoai/nsh-solid-glass@sg-v1.6.0`（MIT）；NSH runtime 上游基线为 0.10.1；本仓库没有仓库级 runtime pin（唯一 pin 是 CI `native` job 固定的 `v0.10.1`，脚本不带版本），故不需要 bump。
- 兼容性：`packages/web` 不动（React/Vite/Tailwind 无法消费 SG，见上游 `jixoai/nsh-solid-glass#75`）；`nsh` 的窗口/托盘/进程能力声明保持。
- 风险：macOS 原生 shell 的标题栏/透明窗口、TCC/托盘/coach 浮窗只能在 macOS 实机验证；CI macOS `native` job 已覆盖 0.10.1 的 `nsh check/test/build` 与 ad-hoc 打包，真实桌面与截图仍需合并前人工走查。本地 Windows 只有 nsh 0.10.0，仅作临时副本上的 partial diagnostic。
- 非目标：不改 relay / Go 桥 / agent / 远程控制协议；不强制 coach 浮窗使用 shell；不复制 SG 实现或打本地上游补丁。
