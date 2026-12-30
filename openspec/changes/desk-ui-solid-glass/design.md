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

coach 浮窗必须继续 `Window.open` + `kind: "panel"` + `floating` + `transparent` + `frame: "none"` + `focusable/activate: false` + `pointerEvents: "box-none"`，不能套 shell（shell 假定普通可激活窗口与 hidden titlebar）。浮窗内部用 SG `Card`/`Button`/`Badge`/`Dot`/`Alert` 原样组件，不复制按钮外观。`nsh.json` 的 `window.minSize` 只服务首个主窗口，因此 coach 显式声明 `minSize = maxSize = 460×480`、`resizable: false`，避免被主窗口的 760×560 夹住。

### D4. 透明窗口只作用于主窗口语义

`nsh.json` 增加 `window.titleBar.style: "hidden"`、`transparent: true`、默认/最小尺寸。主窗口根由 `NativeShell` 绘制 content surface；coach 窗口本来就传 `transparent: true`，不受影响。托盘、进程、TCC、launchd 行为不变。

### D5. 单一入口 + 门禁

- `apps/fde2e-desk/src/ui/solid-glass.ts` 是唯一 barrel：必须恰好一条 `export * from "../../../../third_party/nsh-solid-glass/src/sg/index";`，不得再导出 `nsh/base` 或 demo 文件。
- `scripts/solid-glass-imports.mjs --app apps/fde2e-desk` 用 TypeScript Program（`moduleDetection: Force`）+ AST 扫描 `App.*`（含 `App.ts`）与 `src/**`（含隐藏目录、`src/vendor`、`src/third_party`；仅跳过 `.nsh`/`node_modules`/`dist`/`.git`；扩展名 `.ts/.tsx/.mts/.cts/.js/.jsx/.mjs/.cjs`），解析错误 fail closed：
  1. 唯一 barrel 必须恰好一条静态 `export *`；只有 barrel 可以到达 `third_party/nsh-solid-glass/src/sg/**`；
  2. app 源码禁止 Node/CJS loader：任何名为 `require`/`createRequire` 的标识符（引用/声明/参数/类型/属性名，含 `foo.require`）、值为 `"require"`/`"createRequire"` 的字面量或常量求值结果（如 `"requ" + "ire"`、`` `requ${"ire"}` ``、`"create" + "Require"`）、来自 `node:module`/`module` 的 import/export、以及 `import x = require(...)`（ExternalModuleReference）一律拒绝，无本地例外；TS namespace alias `import T = N.T` 允许；`module.require`/`globalThis.require`/`global.require`/`new require`/别名/解构/返回/参数传递均由标识符禁令覆盖；
  3. 静态 import/export specifier 解析拒绝 vendor SG/nsh-base；动态 `import()` ONLY 直接写在调用处的 inline 编译期常量（字符串字面量、无替换 template、仅常量部分的 template、常量二元 `+`、常量条件表达式）且解析到单一 app 内 non-vendor/non-`nsh/base` 本地路径；任何标识符/变量（含同/跨文件 const）、调用、属性派生参数与多值/未知/越权均 fail closed；
  4. 任何常量求值的 string/template/二元拼接/条件表达式到达 vendor SG 或 `nsh/base` 不论用途都拒绝；未知分支/赋值/调用结果 poison 为 UNKNOWN，不折叠为 local；
  5. 消费者文件不得出现命名颜色、任意颜色/阴影值（含复合/渐变如 `border-[1px_solid_red]`/`bg-[linear-gradient(red,blue)]`/`bg-[red]`/`text-[#fff]`/`shadow-[...]`）、字面颜色、圆角或 `rounded-[...]`；样式在 AST 字符串/模板文本与求值后的常量拼接/template/条件表达式上检查、注释忽略；非颜色任意尺寸（`text-[13px]` 及其拼接）允许。
- 脚本带 `--self-test`：干净 fixture 通过（inline 常量 `import()`、`import T = N.T`、`text-[13px]` 及其拼接、普通 `globalThis` 引用、无 loader 代码）；fixture 使用独立匹配的 vendor 根与归一化/转义路径（不含字面 `third_party/nsh-solid-glass/src/sg` 子串）；`require`/`createRequire` 标识符或字符串、常量拼接/template 的 `require`/`createRequire`、`declare const require`、跨文件 alias/export、参数传递、`get.call`/`bind`、`new require`、`global.require`、`globalThis.require`、`node:module` namespace/default import、`module["createRequire"]`、`module["require"]`、解构/对象/返回别名、`import = require`、动态 import 的变量/identifier/跨文件 const/复合赋值/&&=/解构/for-of/未知条件/调用结果/多值、vendor/nsh-base 常量拼接/模板/转义/隐藏目录、拼接样式、barrel drift 都会被拒绝。精确边界：不承诺覆盖 `eval`/`Function`/动态计算属性等任意混淆；样式变量只跟踪直接初始化与 `=` 赋值，复合赋值（`cls += "red-500"`）与自引用赋值（`cls = cls + …`）按 UNKNOWN 处理、不折叠为已检查值（因此不额外承诺这两类写法被发现；安全写法是直接传常量或在调用处内联）。
- CI 的 `build` job checkout `submodules: recursive`，运行 gate/theme/Node 测试与 `openspec validate`；新增 macOS `native` job 用 `native-shell/setup-nsh` 固定 nsh `v0.10.1`，优先使用 runner 预装 cargo（不引入未 pin 的 rustup 安装器），`timeout-minutes: 90`，运行 `nsh check`/`nsh test`/`nsh build` 和 `install-app.sh --package-only`。

### D6. NSH runtime 不 bump

仓库没有仓库级 runtime pin（`nsh.lock` 只记录 `ext/fde2e-desk-native`）；唯一固定 nsh 版本的是 CI `native` job 通过 `native-shell/setup-nsh` 固定的 `v0.10.1`，打包/安装脚本本身不带版本号，因此不 bump 任何现有 pin。SG `sg-v1.6.0` 的上游基线是 nsh `0.10.1`（`b799cb0`）。本机 Windows 只有 nsh 0.10.0，仅作临时副本上的 partial diagnostic（去掉 Rust 依赖 + stub native），不能当作 0.10.1 证据。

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

- `nsh check`/`nsh test`/`nsh build` 已由新 macOS CI `native` job 在 0.10.1 上覆盖，另用本机 nsh 0.10.0 的临时副本（stub native、无 Rust）做 partial diagnostic：`nsh check` 曾抓到 `src/shell.ts` lane predicate 缺 `subscribers` 的真实类型错误，已修复；修复后 check/test/build 均通过。真实 macOS 桌面（TCC 提示、托盘、coach 浮窗与截图）仍需合并前人工走查。
- coach 的 460×480 固定约束已写入 `Window.open`（min=max、resizable:false），并有 `test/window-config.test.mjs` 守住；headless runner 不能证明真实 AppKit frame，留 macOS 实机确认。
- 许可文件由 `install-app.sh` 在打包后写入 `Contents/Resources/licenses/`，再按原身份/entitlements/runtime 重签并 `codesign --verify --deep --strict`；`--package-only` 让 CI 在真实 `.app` 上验证文件存在与签名，不装 `/Applications`。README 记录「打包→写入许可→重签→公证→staple」顺序、`--timestamp` 说明与 Developer ID 签名机核对命令（entitlements/DR/`spctl`/notary）；CI 只跑 ad-hoc，不覆盖 Developer ID 签名、公证、staple 或 `spctl` 验收，需签名机复核。
- 主题等价测试绑定 submodule 文件；升 tag 时必须同时更新副本并跑测试。
- 门禁的正则只覆盖消费者文件，不扫描 submodule；SG 自身可以用 `nsh/base` 与 class。
