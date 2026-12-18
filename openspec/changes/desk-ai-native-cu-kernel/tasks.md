# Tasks

## 0. 记录与定稿

- [x] 0.1 在 `jixoai/desk#5` 记录 Owner 2026-12-18 决策、证据与范围；与 `jixoai/keel#483` 互链
- [x] 0.2 建立 OpenSpec change `desk-ai-native-cu-kernel`（proposal/design/specs/tasks）并通过 `validate --strict`
- [ ] 0.3 独立子代理复核 change 文档并由 Owner 确认定稿；定稿前不开始实现

## 1. App Capability Profile

- [ ] 1.1 定义 Profile schema（match、observe、act、constraints、fallback）与匹配优先级；Owner: agent；Files: `packages/shared/src`、Profile 模块；验收：schema/匹配单测；证据：`test-results/...`
- [ ] 1.2 实现 Profile 读取/写入/版本/回滚与热更新；任务级固定版本；用户在运行中修改下一个 observe 边界生效
- [ ] 1.3 提供用户与 AI 可修改的 Profile API/入口；带审计与校验；首期内置微信/浏览器/标准 UIA/无 AX 示例

## 2. 本地 AI-native API

- [ ] 2.1 新增本地鉴权 API：`observe` / `act` / `events` / Profile 读写；绑定回环并沿用本地 token 边界
- [ ] 2.2 `observe` 返回帧/区域、窗口与显示器元数据、DPI/缩放、snapshot_id/version、可选语义节点；`act` 返回结构化结果
- [ ] 2.3 AI 直接调用本地 API，不经过 WebRTC viewer/浏览器解码回路；远程 viewer 行为不变

## 3. 观测 Provider

- [ ] 3.1 像素视觉 Provider 契约：帧 + 元数据 → 结构化动作/归一化 bbox；Desk 坐标换算/边界校验；不引入 OCR 管线
- [ ] 3.2 CDP Provider：浏览器 DOM 语义快照（标签页/框架/滚动信息）；仅浏览器 Profile 启用；可选项与限制写入文档
- [ ] 3.3 UIA Provider：元素引用/role/name/bounds/states/actions；仅 Profile 显式启用；禁止全局自动探测；密码字段遮蔽
- [ ] 3.4 Provider 组合与快照失效/重锚定；验证不触发未启用 Provider 的探测

## 4. 动作后端与验证

- [ ] 4.1 Desk 键鼠/文本/快捷键/滚动/拖拽后端：多屏/混合 DPI/缩放坐标、焦点与目标窗口、输入所有权、释放全部按键
- [ ] 4.2 参数化宏配方：前置条件、步骤、后置验证；禁止盲坐标记录作为生产宏
- [ ] 4.3 UIA 动作后端（Pattern）与 CDP 动作后端（可选）；错误分类与 Profile 声明的回退
- [ ] 4.4 动作结果、before/after 快照、验证与超时/重试；用户接管、停止与幂等保护
- [ ] 4.5 对 UIA 会监听的应用/Profile，不触发 UIA；验证像素+Desk 路径可用

## 5. Windows 11 验收

- [ ] 5.1 Chrome/Edge：CDP 观测 + Desk 键鼠执行（多标签、iframe、文件弹窗回退、滚动/缩放/DPI）
- [ ] 5.2 微信：像素观测 + Desk 键鼠/宏（聊天输入、发送、滚动、高 DPI）
- [ ] 5.3 标准 UIA 应用（记事本/Office）：UIA 观测 + UIA 执行与失败回退
- [ ] 5.4 脚本生成 E2E 报告/截图（绑定 commit，覆盖率/负向断言）；回收进程/端口

## 6. 审查门禁

- [ ] 6.1 A 安全红队（独立子代理）：本地 API 鉴权、token/截图/日志脱敏、输入所有权、进程边界
- [ ] 6.2 B 功能与链路红队（独立子代理）：Profile、Provider 路由、动作结果/验证、回归远程 viewer/relay
- [ ] 6.3 C 视觉与设备红队（独立子代理）：多屏/混合 DPI、坐标映射、Windows 11 实机走查与证据绑定
- [ ] 6.4 独立复核 P0/P1 清零并归档；P2 登记 follow-up issue；主仓/相关指针同步
