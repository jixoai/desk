# Design: desk-ui-solid-glass

## Context

`apps/fde2e-desk` 是 macOS 原生应用：nsh 负责窗口/托盘/系统能力，Rust `ext/fde2e-desk-native` 只暴露三个 TCC 探针与设置深链，屏幕采集与输入注入仍由上游引擎负责。现有 UI 是手写 shadcn 风格：`App.tsx` 的 `CHIP` 表硬编码 `emerald`/`amber`，`PrimaryButton`/`SecondaryButton` 和多个卡片/芯片用 `View` + class 拼外观；`CoachCard.tsx`、`CodecChips.tsx` 重复同类控件。`nsh.json` 没有主题、没有 shell titlebar/transparent 配置。

NSH-Solid-Glass（下称 SG）在 `sg-v1.6.0` 提供 `src/sg/index.ts` 唯一公共入口、stock `theme/solid-glass.json`、三个 shell（`AppShell`/`NativeShell`/`UnifiedShell`）与完整 kit（`Button`/`Card`/`Badge`/`Dot`/`Alert`/...）。上游 `INTEGRATION.md` 规定：git submodule pin tag、单一 thin barrel、只读 stock theme、hidden titlebar + transparent window 才能让 macOS sidebar material / Windows blur 生效。

## 决策

### D1. submodule 固定在仓库根 `third_party/nsh-solid-glass`

SG 不发布 npm，只能 pin git tag。放在仓库根而不是 `apps/fde2e-desk/third_party`，避免 `nsh check` 把 submodule 内的 demo 测试当成应用测试，也避免 Go 把根 `vendor/` 当 vendored module tree。pin `sg-v1.6.0`（`f709e9f...` tag），不跟随浮动分支。

### D2. 应用内保留 stock theme 的精确副本

`apps/fde2e-desk/theme.solid-glass.json` 是 `third_party/nsh-solid-glass/theme/solid-glass.json` 的逐字节副本；`nsh.json` 指向它。原因：NSH 主题路径按应用根解析，应用根是 `apps/fde2e-desk`，跨到仓库根 `../../third_party/...` 的写法未在 NSH 工具链验证；Keel 已在 `web/theme.solid-glass.json` 用同样做法。新增 Node 等价测试：light/dark/theme 每个 key 与 stock 完全相同，任何颜色或额外 key 都会失败。不修改 `glass-*` material token。

### D3. 主窗口使用 `NativeShell`，coach 浮窗不使用 shell

主窗口是单任务工具，但不是单页：把内容拆成「授权」「服务」两页，`NativeShell` 负责 hidden titlebar、traffic lights、sidebar/toolbar 与 macOS sidebar material。保留原有流转：主权限全部生效时自动进入「服务」页；用户可回到「授权」页复查；权限被重置时回到「授权」页。页面切换用纯函数 `routeFor` 表达并单测。

coach 浮窗必须继续 `Window.open` + `kind: "panel"` + `floating` + `transparent` + `frame: "none"` + `focusable/activate: false` + `pointerEvents: "box-none"`，不能套 shell（shell 假定普通可激活窗口与 hidden titlebar）。浮窗内部用 SG `Card`/`Button`/`Badge`/`Dot`/`Alert` 原样组件，不复制按钮外观。

### D4. 透明窗口只作用于主窗口语义

`nsh.json` 增加 `window.titleBar.style: "hidden"`、`transparent: true`、默认/最小尺寸。主窗口根由 `NativeShell` 绘制 content surface；coach 窗口本来就传 `transparent: true`，不受影响。托盘、进程、TCC、launchd 行为不变。

### D5. 单一入口 + 门禁

- `apps/fde2e-desk/src/ui/solid-glass.ts` 是唯一 barrel：`export * from "../../../../third_party/nsh-solid-glass/src/sg/index";`
- `scripts/solid-glass-imports.mjs --app apps/fde2e-desk` 扫描 `App.tsx` 与 `src/**`：
  1. 只有 barrel 可以 import `third_party/nsh-solid-glass/src/sg/**`，且必须是 public index；
  2. 消费者文件不得直接 import `nsh/base`（所有控件走 SG barrel）；
  3. 消费者文件不得出现 `bg-emerald`/`bg-amber`/`text-emerald`/`text-amber`/`bg-primary`/`text-primary-foreground`/`border-border`/`bg-card`/`bg-muted`/`rounded-*` 等旧 shadcn/手写风格 token，也不得出现字面 hex/`oklch(`/`rgb(` 颜色。
- 脚本带 `--self-test`：干净 fixture 通过，第二个 vendor 入口、drifted barrel、`nsh/base` 直连、遗留 emerald class 都会被拒绝。
- CI 的 `build` job checkout `submodules: recursive`，在 `pnpm typecheck` 前运行 gate 与 theme 等价测试。

### D6. NSH runtime 不 bump

仓库没有 runtime pin（`nsh.lock` 只记录 `ext/fde2e-desk-native`，workflows/scripts 没有 nsh 版本），本机也没有 NSH CLI。SG `sg-v1.6.0` 的上游基线是 nsh `0.10.1`（`b799cb0`）；本 change 只文档记录，不引入未经验证的 pin。

### D7. 状态语义映射到 SG tone

| 原状态 | 原视觉 | SG |
| --- | --- | --- |
| 已授权 | emerald dot/badge | `Dot tone="ok"` + `Badge tone="success"` |
| 待重启生效 | amber dot/badge | `Dot tone="warn"` + `Badge tone="warning"` |
| 待授权 | muted dot/badge | `Dot tone="muted"` + `Badge tone="secondary"` |
| 正在编码（硬编） | emerald dot | `Dot tone="ok"` |
| 软编 | amber | `Dot tone="warn"` + `Badge tone="warning"` |
| 未启用/空闲 | muted | `Dot tone="muted"` |
| 外部实例警告 | amber 边框卡片 | `Alert tone="warning"` |

所有颜色来自 SG `token()`/`toneInk()`；页面不写死颜色，不覆盖 `Card`/`Button`/`Badge` 的表面。

### D8. SG tone 是创建时属性，动态状态用 `If` 分支

SG `Badge`/`Dot`/`Button` 在组件体里把 `tone`/`variant` 读成局部常量；NSH 组件体只运行一次，所以运行中变化的 `tone={status()}` 不会更新外观。`src/ui/status.tsx` 把每种 tone 拆成独立的 `If` 分支，状态变化时以静态 tone 重新挂载 SG 组件；没有复制控件外观，也没有本地颜色覆盖。该消费方 API 限制已登记为上游 `jixoai/nsh-solid-glass#79`（不是已知 issue 的重复）。

## 风险与验证

- `nsh check/test/build` 需要 NSH CLI 与 macOS 桌面；本机（Windows）不可用，记录为未覆盖，PR 后在 macOS 实机执行并补截图。
- 原生 shell 的 titlebar/透明窗口只在 macOS 有实际材质；Web/Windows 用 SG 的 fallback。coach 浮窗保持独立窗口，不依赖 shell。
- 主题等价测试绑定 submodule 文件；升 tag 时必须同时更新副本并跑测试。
- 门禁的正则只覆盖消费者文件，不扫描 submodule；SG 自身可以用 `nsh/base` 与 class。
