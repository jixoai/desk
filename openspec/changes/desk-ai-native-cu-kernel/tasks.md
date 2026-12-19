# Tasks

## 0. 记录与定稿

- [x] 0.1 在 `jixoai/desk#5` 记录 Owner 2026-12-18 决策、证据与范围；与 `jixoai/keel#483` 互链
- [x] 0.2 建立 OpenSpec change `desk-ai-native-cu-kernel`（proposal/design/specs/tasks）并通过 `validate --strict`
- [x] 0.3 独立子代理复核 change 文档；修复 P0/P1 后再次独立复核（PASS）
- [x] 0.4 Owner 2026-12-18 在 issue #5 确认定稿（按会话回复执行）；`await-owner` 已摘除，可进入实现拆分
- [x] 0.5 与 Keel 冻结共享 CU contract（端点、JSON schema、配对 token、错误码、事件、版本、幂等键、截图传输）；Depends on 0.4；验收：双方文档/契约测试通过；证据：PR #8（squash `f7c0c3c`，head `f3eadad`），独立复核 2 轮后 `MERGE`（P0=0/P1=0），`docs/cu-contract.md` 1262 行；Keel task 0.5 同步勾选；契约测试由实现任务 2.x/2.5 落地

## 1. App Capability Profile

- [x] 1.1 定义 Profile schema（match、observe、act、constraints、fallback、version）与匹配优先级；default 不含 UIA；Owner: agent；Files: `packages/shared/src`、Profile 模块；验收：schema/匹配单测（含 default 与具体 Profile 非法 UIA 链被拒、default 不探测 UIA 负向用例）；证据：PR #6（squash `4fabb03`），`pnpm --filter @fde2e/desk-shared test` 54 passed；P2 见 jixoai/desk#7
- [x] 1.2 实现 Profile 读取/写入/版本/乐观并发/回滚与热更新；任务启动时 pin 版本、新任务用新版本；运行中不切版本；验收：单测覆盖运行中更新不影响旧任务、新任务取新版本（含 remove→re-add version 单调/tombstone、reload changedIds 内容比较）；证据：PR #6（squash `4fabb03`），54 passed；P2 见 jixoai/desk#7
- [x] 1.3 提供用户与 AI 可修改的 Profile API/入口；带审计与校验；首期内置微信/浏览器/标准 UIA/无 AX 示例；验收：CRUD/热更新/校验/审计测试；证据：PR #9（squash `ce42836`，head `d875833`），`desk-cu` Go Profile API/校验/4 示例/CLI 管理入口、Go 单测通过；P2 见 jixoai/desk#10
- [x] 1.4 存储位置与首期 UI/配置入口定稿并实现（本地配置/数据库）；验收：重启恢复/版本保留；证据：PR #9，`<stateDir>/cu/` 原子 JSON 存储/版本/history/tombstone/重启恢复；首期配置入口为 CLI（Web UI 未做，列为后续）；P2 见 jixoai/desk#10

## 2. 本地 CU 服务与 AI-native API

- [x] 2.1 定义宿主（Go 侧）与生命周期：端口、启动顺序、随 agent 退出回收、Windows 服务/自启动策略；验收：启动/退出/崩溃回收测试；文档状态统一（`docs/architecture-v2.md`、`docs/rtc-bridge.md`）；证据：PR #9（squash `ce42836`，head `d875833`）落地 Go 宿主/回环/endpoint/health/stdin EOF 回收与文档统一；PR #13（squash `aa27cbd`，head `5883b42`）落地 Node agent 自动拉起/常驻守护/重启退避、stdin 管道生命周期、外部健康服务采纳、打包与 `test-package` smoke，66 项 Node 测试与三平台 CI 通过，独立复核 `MERGE`（P0=0/P1=0）；P2 见 jixoai/desk#15
- [x] 2.1a 本地 API 配对鉴权：首次生成/配对码、用户级安全存储、只绑回环、轮换/撤销/权限范围、Keel 同机获取流程；验收：鉴权缺失/重放/轮换/跨进程冒用负向测试；证据：PR #9（squash `ce42836`，head `d875833`），Crockford 一次性码/TTL/限速/SHA-256 摘要/scope/rotate/revoke/SSE 关闭与 Go 测试通过；P2 见 jixoai/desk#10
- [x] 2.2 新增本地 API：`observe` / `act` / `events` / Profile 读写；事件含窗口/焦点/用户接管/停止（本地 SSE；WinEventHook 为主 + 前台/焦点轮询兜底）；`observe` 返回帧/区域、窗口与显示器元数据、DPI/缩放、snapshot_id/version、可选语义节点；`act` 返回结构化结果；证据：PR #11（squash `997b3a2`，head `b4198b7`），observe/act/snapshots/frames/SSE（window/focus/user_takeover/stop/profile_changed/error）与 Windows GDI/SendInput 后端落地，单测/边界/DPI 冒烟通过；语义节点由 3.2/3.3 Provider 提供（当前 `semantic=null`）；当前窗口/焦点事件源为轮询，WinEventHook 优化留后续
- [x] 2.2a 输入所有权互斥：远程 viewer 操作者与本地 AI 的输入归属/切换/抢占规则；用户接管优先；验收：并发操作/接管测试；证据：PR #11 已实现 AI 串行所有权、用户接管低层 hook/抢占、stop/resume；PR #26（squash `c1baacd`，head `d81890a`）落地 `desk-rtc` viewer claim/release → `desk-cu` 机器级所有权接入：私有 `remote-viewer.json`（secure 锁/原子写、3s lease/750ms heartbeat、100ms 轮询、foreign owner 409、malformed/过期可替换、不可读 fail-closed）、AI 动作唯一 generation holder 与 remote 抢占保持（旧动作清理不释放新动作/不误释放按键）、remote claim 364 拒绝/中断活跃 AI/单次 `user_takeover{reason:"remote_viewer",scope:"machine"}`、本地用户输入与 `desk-cu stop` 优先、resume 仅清本地闸门、心跳/claim/close 全路径 fail-closed 与 per-session `remoteMu` 串行、`--state-dir`/`DESK_CU_STATE_DIR` 与 agent `cuStateDir()` 对齐、viewer 错误路径延后；测试执行：`go test ./internal/cu/service`（146.8s）与其余 CU 包/`cmd/desk-rtc`、`go build ./...`、`go vet ./internal/bridge ./internal/cu/... ./cmd/...`、agent 68/68 通过；独立复核 2 轮后 `MERGE`（P0=0/P1=0）；限制：bridge 包新增测试本地未执行（UAC/firewall 约束，仅 vet 编译）；PR #28（squash `ccf80e1`，head `11c5fdb`）已新增 Ubuntu/Windows Go CI job（bridge 测试实际执行、Linux race 覆盖 bridge/service/remotestate）并完成 #27 首批硬化；剩余 P2/P3 见 jixoai/desk#27、jixoai/desk#29
- [x] 2.3 AI 直接调用本地 API，不经过 WebRTC viewer/浏览器解码回路；远程 viewer 行为不变；验收：回归测试证明 viewer 不受影响；证据：PR #11 本地 API 直连已实现且未改 WebRTC/viewer/relay；PR #26（squash `c1baacd`，head `d81890a`）增加 CU service/remotestate 不依赖 bridge/engine/nsli/pion-webrtc 的源码依赖守卫测试与 CU 侧测试；PR #28（squash `ccf80e1`，head `11c5fdb`）新增真实 viewer `/offer` 回归（H.264 video + SCTP DataChannel answer + session list/delete）、fake-engine 输入到达 input-capable 流后 release 即拒绝的回归测试，并新增 Go CI job 在 Ubuntu/Windows 实际执行 `go vet ./...`/`go test ./...`（含 internal/bridge）及 Linux `-race` bridge/service/remotestate；独立复核 `MERGE`（P0=0/P1=0）；完整 ICE/relay 实机验收留 5.5；剩余 P2/P3 见 jixoai/desk#29 与 #27
- [ ] 2.4 Keel/上层调用路径：Desk observe 提供帧/元数据；Keel 调 Provider 返回归一化 bbox/动作；Desk act 执行并验证；验收：共享 contract 测试；进展：Desk observe/act 已就绪（PR #11），Keel 侧视觉 grounding/computer_use 接线待 4.2/4.3
- [x] 2.5 实现 `computer-adapter/0.1` CLI 适配器（内部调用本地 CU API）：支持 `exec -`/`status --json`/`grant show|requests|apps --json`、ActionReply 原样透传、截图只留路径；用现有 `keel.computer-use` sidecar 做回归；验收：适配器/ sidecar 回归测试；证据：PR #12（squash `42fe7f2`，head `866e333`），`desk-cu exec -`/`status --json`/`grant show|requests|apps --json`、raw Bearer token 文件（与 Keel PR #504 跨仓格式对齐）、ActionReply 透传/只留截图路径、snapshot 绑定与拒绝冲突、真实 ULID ActionReply id、disposition/retryable 与 Desk timeout 保留、参数前移与错误分类、像素区域归一化；聚焦 Go 测试/vet/gofmt/openspec 通过，独立复核 `MERGE`（P0=0/P1=0）；P2 见 jixoai/desk#16；真实 Keel sidecar 联合回归留 tasks 5.5

## 3. 观测 Provider

- [x] 3.1 Pixel Provider：返回帧/区域 + 窗口/显示器/DPI/缩放元数据；不调用模型 Provider；接受上层传入的归一化 bbox/动作并做换算/边界校验；不引入 OCR；验收：单测/负向边界用例；证据：PR #11（squash `997b3a2`），GDI 采集 + PerMonitorV2 物理坐标、帧套餐/尺寸/上限/越界拒绝、无模型/无 OCR/GDI 冒烟测试通过
- [ ] 3.2 CDP Provider：浏览器 DOM 语义快照（标签页/框架/滚动信息）；仅浏览器 Profile 启用；明确 Chrome/Edge 调试端口、用户 profile、文件弹窗限制；验收：单测 + Chrome/Edge 实机；进展：PR #18（squash `df37706`，head `0791ea2`）落地只读 `go/internal/cu/cdp` 与 observe 集成（回环 endpoint 发现、family/exe/title/active-tab 目标选择与 fail-closed、tabs/frames/scroll/focused nodes、snapshot-scoped refs、generation stale 校验、64 MiB 语义聚合预算 + 8 MiB observe 响应上限、仅 Profile 显式 `cdp` 启用）；假 CDP/Node DOM 脚本测试、聚焦 Go 测试/vet/gofmt/openspec 与三平台 CI 通过，独立复核 `MERGE`（P0=0/P1=0）；P2 见 jixoai/desk#19；Chrome/Edge 实机验收留 5.1，完成后勾选
- [ ] 3.3 UIA Provider：元素引用/role/name/bounds/states/actions；仅 Profile 显式启用；禁止全局自动探测；密码字段遮蔽；COM 线程模型约束写入文档；验收：单测 + 标准 UIA 应用实机；进展：PR #20（squash `130bbcc`，head `1645b94`）落地只读 `go/internal/cu/uia` 与 observe 集成：Windows COM `ElementFromHandle` 目标树（修正 vtable slot/property ID、SAF array 释放、缓存 bounds 回退、单次 release、根失败 fail-closed）、Profile 显式 `uia` 门控零探测、密码值遮蔽、offscreen bounds 规则、snapshot-scoped refs/generation、统一 capture 裁剪基线与 64 MiB 语义预算、混合链首 Provider 语义；COM 常量/slot/vtable 测试 + fake tree/服务集成测试、跨平台构建、聚焦 Go 测试/vet/gofmt/openspec 与三平台 CI 通过，独立复核 `MERGE`（P0=0/P1=0）；P2/P3 见 jixoai/desk#21；标准 UIA 应用实机验收留 5.3，完成后勾选
- [x] 3.4 Provider 组合与快照失效/重锚定；验证未启用 Provider 不被调用（负向断言 default / 微信 Profile）；证据：PR #22（squash `27c1ea0`，head `f00daee`），混合 observe 链确定性语义组合（首 contributor 既有 v1 字段严格不变，`composed`/`providers`/`provider_payloads`/`all_elements`/`roots`/`focuses`/`provider_limitations`/`generations`/`all_complete`/`any_truncated` 等 additive）、provider 命名空间 ref、节点/响应/64 MiB 预算与 partial failure 诚实上报、act 按 contributor 逐个 generation 复核且 stale/不可用 410 零注入、CLI adapter 严格 v1 `detail.elements` + additive `detail.semantic`、未启用/默认/微信/`semantic=none` 零调用测试；聚焦 Go 测试/vet/gofmt/openspec 与三平台 CI 通过，独立复核 `MERGE`（P0=0/P1=0）；剩余 P2/P3 见 jixoai/desk#23

## 4. 动作后端与验证

- [ ] 4.1 Desk 键鼠/文本/快捷键/滚动/拖拽后端：多屏/混合 DPI/缩放坐标、焦点与目标窗口、输入所有权、释放全部按键；验收：单测 + Windows 11 实机；进展：PR #11 已实现 SendInput 后端、PerMonitorV2 物理坐标、焦点/目标校验、释放全部按键与单测/DPI 冒烟；真实键鼠端到端与多屏/混合 DPI 实机验收留 5.x
- [x] 4.2 参数化宏引擎（本次新建）：参数 schema、前置条件、步骤、后置验证、版本/存储；禁止盲坐标记录作为生产宏；验收：宏单测/失败负向用例；证据：PR #14（squash `5979af1`，head 复评 `ae68024` / rebase `36c8124`），`go/internal/cu/macro` 严格 schema/参数/条件校验、盲坐标拒绝、版本高水位/原子存储、`desk_macro` 后端与 `macroexec`（实时几何 guard、`MaxTotalActions=128` 展开/运行时预算、精确整数、标题脱敏、后置失败优先、纯观察语义）、CLI `macro validate|set|list|show` 与 1 MiB 输入上限；聚焦 Go 测试/vet/gofmt/openspec 与三平台 CI 通过，独立复核 `MERGE`（P0=0/P1=0）；剩余 P2 见 jixoai/desk#17；真实 Windows 11 验收留 5.x
- [ ] 4.3 UIA 动作后端（Pattern）与 CDP 动作后端（可选）；错误分类与 Profile 声明的回退；验收：单测 + 实机；进展：PR #24（squash `796efcf`，head `934859c`）落地 UIA Pattern（invoke/click/set_value/scroll，修正 ScrollAmount 枚举与 amd64/arm64 GUID ABI、COM 线程/单飞/释放、disabled/敏感值处理）、CDP 结构化 DOM 动作子集（与观测一致的 hidden walk、原始 ordinal+role/name/sensitive 身份复核、world 建失败不标记注入、post-send 失败 uncertain）、act 路由/Profile fallback（仅 pre-injection 声明 category、delivered/uncertain/verification/timeout/stop 不回退、element_missing 不回退旧坐标）、激活后 before 帧、attempts 诊断与 CLI `act.ax.*` 映射；fake UIA/真实 Node DOM 脚本/服务测试、vet/gofmt/openspec 与六发布目标 cross-build 通过，独立复核 `MERGE`（P0=0/P1=0）；P2 见 jixoai/desk#25；真实 Notepad/Office/Chrome/Edge/ARM64 实机验收留 5.1/5.3，完成后勾选
- [x] 4.4 动作结果、before/after 快照、验证与超时/重试；用户接管、停止与幂等保护；破坏性动作 retryability/幂等键；验收：单测覆盖幂等/停止/接管；证据：PR #11（squash `997b3a2`），act 结果/验证/delivery/cancel/断连/幂等重放/注入前失败/停止竞态/接管与 released 回归测试通过；真实键鼠端到端留 5.x
- [ ] 4.5 对监听 UIA 的应用/Profile，完全不触发 UIA；验收：像素+Desk 路径实机负向断言

## 5. Windows 11 验收

- [ ] 5.1 Chrome/Edge：CDP 观测 + Desk 键鼠执行（多标签、iframe、文件弹窗回退、滚动/缩放/DPI）
- [ ] 5.2 微信：像素观测 + Desk 键鼠/宏（聊天输入、发送、滚动、高 DPI）
- [ ] 5.3 标准 UIA 应用（记事本/Office）：UIA 观测 + UIA 执行与失败回退
- [ ] 5.4 无 AX 纯绘制应用：像素观测 + Desk 键鼠/宏；验证 UIA 完全不探测、坐标/DPI、停止/接管
- [ ] 5.5 脚本生成 E2E 报告/截图（绑定 commit，覆盖率/负向断言）；含 `computer-adapter/0.1` 适配器与 Keel 联合验收；回收进程/端口；文档更新（`docs/rtc-bridge.md`、`docs/architecture-v2.md` 等）

## 6. 审查门禁

- [ ] 6.1 A 安全红队（独立子代理）：本地 API 鉴权/配对 token 轮换撤销/重放、token/截图/日志脱敏、输入所有权、进程边界
- [ ] 6.2 B 功能与链路红队（独立子代理）：Profile、Provider 路由（含 default 不 UIA）、动作结果/验证、宏引擎、回归远程 viewer/relay、Keel 联合 E2E
- [ ] 6.3 C 视觉与设备红队（独立子代理）：多屏/混合 DPI、坐标映射、Windows 11 四类应用实机走查与证据绑定
- [ ] 6.4 独立复核 P0/P1 清零并归档；P2 登记 follow-up issue；主仓/相关指针同步
