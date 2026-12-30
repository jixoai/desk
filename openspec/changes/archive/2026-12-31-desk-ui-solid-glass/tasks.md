# Tasks

## 1. 记录与 OpenSpec

- [x] 1.1 在 `jixoai/desk#31` 记录 Owner 2026-12-19 迁移指令、范围与非目标
- [x] 1.2 建立 OpenSpec change `desk-ui-solid-glass`（proposal/design/tasks/specs）并通过 `openspec validate --strict`

## 2. 依赖、主题与门禁

- [x] 2.1 `third_party/nsh-solid-glass` submodule pin `sg-v1.6.0`（`f709e9f`），`.gitmodules` 入库
- [x] 2.2 `apps/fde2e-desk/src/ui/solid-glass.ts` 唯一 barrel 导出 `src/sg/index`
- [x] 2.3 `apps/fde2e-desk/theme.solid-glass.json` 为 stock 逐字节副本；`nsh.json` 指向它并配置 hidden titlebar / transparent window
- [x] 2.4 `scripts/solid-glass-imports.mjs --app apps/fde2e-desk`：TypeScript Program（`moduleDetection: Force`）+ AST；barrel 必须恰好一条静态 `export *`；扫描 `App.*`（含 `App.ts`）与 `src/**`（含隐藏目录、`src/vendor`、`src/third_party`；仅跳过 `.nsh`/`node_modules`/`dist`/`.git`）；app 源码严禁 Node/CJS loader（`require`/`createRequire` 标识符、字面量或常量求值结果如 `"requ"+"ire"`/模板、`node:module`/`module` import/export、ExternalModuleReference 的 `import = require`；TS namespace alias 允许；无本地例外）；`import()` ONLY 直接 inline 编译期常量（字面量/无替换 template/常量 template/常量二元 `+`/常量条件）且单一 app 内非 vendor/non-`nsh/base` 本地路径，标识符/变量/跨文件 const/调用/属性派生/复合赋值/解构/for-of/多值/未知 fail closed；常量字符串/template/拼接/条件到达 vendor/nsh-base 拒绝，未知分支/赋值/调用结果 poison；样式在 AST 字符串/模板/求值拼接/条件上检查（`text-[13px]` 及拼接不误报）；`--self-test` 覆盖全部规则、历史绕过与 clean twin；精确边界不含 eval/Function/动态计算属性混淆
- [x] 2.5 CI build job checkout submodules + 运行 import gate、主题等价与 native UI 测试；新增 macOS `native` job（`native-shell/setup-nsh` 固定 nsh `v0.10.1`，优先 runner 预装 cargo，`timeout-minutes: 90`）运行 `nsh check`/`nsh test`/`nsh build`/`install-app.sh --package-only`；README 记录无仓库级 runtime pin（唯一 pin 是该 CI job 的 `v0.10.1`，脚本不带版本）、目标基线 0.10.1
- [x] 2.6 `apps/fde2e-desk/THIRD_PARTY_NOTICES.md`（含 SG 与 DeepLethe theme MIT 全文）；submodule LICENSE/NOTICE 由 `install-app.sh` 写入 `.app/Contents/Resources/licenses/` 后重签并校验；`--package-only` 供 CI 验证

## 3. 主窗口与页面

- [x] 3.1 `App.tsx` 改用 `NativeShell`，品牌/标题/状态由 shell 提供；删除手写 Header/PrimaryButton/SecondaryButton/StatusChip/StepRow 外观
- [x] 3.2 「授权」页使用 SG `Section`/`Card`/`Button`/`Badge`/`Dot`/`Alert`，保留两步授权、已提交即推进、重启复检、重置授权语义
- [x] 3.3 「服务」页使用 SG `Section`/`Card`/`Row`/`Button`/`Alert`/`Empty`；`Spinner` 只用于 `LoadingPage`；保留设备/内核/控制地址、服务启停、日志与外部实例说明
- [x] 3.4 页面路由纯函数 `src/ui-routing.ts`：全绿自动进服务页、重置回授权页、手动导航不反复抢焦点；单测覆盖
- [x] 3.5 保留 `nsh.json` 窗口/托盘/进程/TCC/launchd 能力声明与 `Window`/`Tray`/`Application` 行为

## 4. Coach 浮窗与编码芯片

- [x] 4.1 `src/CoachCard.tsx` 用 SG `Card`/`Button`/`Badge`/`Alert`；`coach-window.tsx` 显式固定 `minSize=maxSize=460×480`、`resizable:false`，保留透明、不抢焦点、轮询自动变绿；`test/window-config.test.mjs` 静态守住
- [x] 4.2 `src/CodecChips.tsx` 用 SG `Card`/`Badge`/`Dot`；状态映射到 SG tones，删除 emerald/amber
- [x] 4.3 新增 UI 状态映射纯函数测试（授权状态、codec 实况、admission tone），不依赖 nsh 运行时
- [x] 4.4 动态 tone 走 `src/ui/status.tsx` 的 `If` 分支（SG Badge/Dot 的 tone 创建时捕获）；上游缺口登记 `jixoai/nsh-solid-glass#79`

## 5. 验证与证据

- [x] 5.1 Node 测试：`model.test.mjs` 7/7、`codec-policy.test.mjs` 22/22、theme 4/4、routing 6/6、UI 映射 9/9、window config 3/3、import gate self-test PASS；本地 nsh 0.10.0 临时副本（去掉 Rust 依赖 + stub native）`nsh check`/`nsh test` 3/3/`nsh build` 通过，并借此修复 `shell.ts` lane predicate 的 `subscribers` 类型错误
- [x] 5.2 `openspec validate desk-ui-solid-glass --strict` 通过
- [x] 5.3 README 更新：SG 消费/pin/gate/主题/工具链限制/打包许可/macOS 实机待办
- [x] 5.4 合并前 macOS 实机走查（2026-12-31，Apple M1 / macOS 27.2.1 / nsh 0.10.1）：主窗口服务页、授权页、coach 浮窗（浮于系统设置之上、不抢焦点）与托盘状态项均实机通过，前后截图见 `docs/verification/desk-native-ui-solid-glass-2026-12-31/`；Developer ID（kai liao 5ZB5F9Q2M9）带 `--timestamp` 重签、公证 `Accepted`（e6c9b79f-e81c-4f66-97e8-652d9bdf3ebf）、staple 与 `spctl`（accepted / Notarized Developer ID）全部通过
- [x] 5.6 PR 复核结论与证据回写：历史 P1（macOS 实机截图）与 P2（签名机 Developer ID/公证/staple/spctl）已由上一条实机证据关闭；P3（复合赋值/自引用赋值的静态门禁边界）已在 `design.md` 的「精确边界」中如实收窄，不新增行为承诺
- [x] 5.5 PR `jixoai/desk#32` 已打开（不合并）；branch `feat/desk-native-ui-solid-glass-wheat7`，worktree 干净
