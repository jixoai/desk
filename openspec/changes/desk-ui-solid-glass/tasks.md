# Tasks

## 1. 记录与 OpenSpec

- [x] 1.1 在 `jixoai/desk#31` 记录 Owner 2026-12-19 迁移指令、范围与非目标
- [x] 1.2 建立 OpenSpec change `desk-ui-solid-glass`（proposal/design/tasks/specs）并通过 `openspec validate --strict`

## 2. 依赖、主题与门禁

- [x] 2.1 `third_party/nsh-solid-glass` submodule pin `sg-v1.6.0`（`f709e9f`），`.gitmodules` 入库
- [x] 2.2 `apps/fde2e-desk/src/ui/solid-glass.ts` 唯一 barrel 导出 `src/sg/index`
- [x] 2.3 `apps/fde2e-desk/theme.solid-glass.json` 为 stock 逐字节副本；`nsh.json` 指向它并配置 hidden titlebar / transparent window
- [x] 2.4 `scripts/solid-glass-imports.mjs --app apps/fde2e-desk`：barrel 唯一入口、禁 `nsh/base` 直连、禁遗留 emerald/amber/shadcn token；`--self-test` 通过
- [x] 2.5 CI build job checkout submodules + 运行 import gate、主题等价与 native UI 测试；README 记录 NSH runtime 无 pin（上游基线 0.10.1）
- [x] 2.6 `apps/fde2e-desk/THIRD_PARTY_NOTICES.md`；submodule LICENSE/NOTICE 随源码树保留，`install-app.sh` 打包前校验其存在，README 记录二进制分发时应在签名前放入 Resources

## 3. 主窗口与页面

- [x] 3.1 `App.tsx` 改用 `NativeShell`，品牌/标题/状态由 shell 提供；删除手写 Header/PrimaryButton/SecondaryButton/StatusChip/StepRow 外观
- [x] 3.2 「授权」页使用 SG `Section`/`Card`/`Button`/`Badge`/`Dot`/`Alert`，保留两步授权、已提交即推进、重启复检、重置授权语义
- [x] 3.3 「服务」页使用 SG `Section`/`Card`/`Row`/`Button`/`Alert`/`Spinner`，保留设备/内核/控制地址、服务启停、日志与外部实例说明
- [x] 3.4 页面路由纯函数 `src/ui-routing.ts`：全绿自动进服务页、重置回授权页、手动导航不反复抢焦点；单测覆盖
- [x] 3.5 保留 `nsh.json` 窗口/托盘/进程/TCC/launchd 能力声明与 `Window`/`Tray`/`Application` 行为

## 4. Coach 浮窗与编码芯片

- [x] 4.1 `src/CoachCard.tsx` 用 SG `Card`/`Button`/`Badge`/`Alert`；保留透明、不抢焦点、固定尺寸、轮询自动变绿
- [x] 4.2 `src/CodecChips.tsx` 用 SG `Card`/`Badge`/`Dot`；状态映射到 SG tones，删除 emerald/amber
- [x] 4.3 新增 UI 状态映射纯函数测试（授权状态、codec 实况、admission tone），不依赖 nsh 运行时
- [x] 4.4 动态 tone 走 `src/ui/status.tsx` 的 `If` 分支（SG Badge/Dot 的 tone 创建时捕获）；上游缺口登记 `jixoai/nsh-solid-glass#79`

## 5. 验证与证据

- [x] 5.1 Node 测试：`model.test.mjs` 7/7、`codec-policy.test.mjs` 22/22、theme 4/4、routing 6/6、UI 映射 9/9、import gate self-test PASS
- [x] 5.2 `openspec validate desk-ui-solid-glass --strict` 通过
- [x] 5.3 README 更新：SG 消费/pin/gate/主题/工具链限制/打包许可/macOS 实机待办
- [ ] 5.4 macOS 实机 `nsh check` / `nsh test` / `nsh build` 与截图（本机 Windows 无 NSH CLI，留 PR 后验证并记录）
- [x] 5.5 PR `jixoai/desk#32` 已打开（不合并）；branch `feat/desk-native-ui-solid-glass-wheat7`，worktree 干净
