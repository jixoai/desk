# Tasks

## 1. 协议与类型

- [ ] 1.1 `packages/shared` 增加 `ConnectionRecord`、`RosterMessage`、`CommandMessage` 类型
- [ ] 1.2 约定 `/agent` 文本帧 JSON schema，二进制帧语义不变（靠 isBinary 分流）
- [ ] 1.3 单元测试：文本帧解析、未知 type 忽略、旧 relay 兼容

## 2. 设备端（agent + 桥）

- [ ] 2.1 桥新增会话列表接口（含创建时间、codec、peer），供 agent 汇总
- [ ] 2.2 agent 登记隧道流与 RTC 会话，按 viewer 归并为一条语义连接
- [ ] 2.3 agent 按周期上报 roster；连接变化时立即上报
- [ ] 2.4 agent 处理 `command`：pause / resume，持久化状态
- [x] 2.5 暂停态门禁：拒绝无 `force` 的新连接，放行 `force=1`（含单测）
- [ ] 2.6 暂停时关闭现有连接（隧道流 + 桥会话 DELETE）
- [x] 2.7 本地 `/__desk/state` 应答（绕过暂停门禁，否则被拦住的 viewer 查不到原因）

## 3. relay

- [ ] 3.1 存储 roster（按设备），时限过期自动清空
- [ ] 3.2 `GET /api/devices` 增加 `connections` 与 `paused`
- [ ] 3.3 下发命令 API，并把结果回传为 command id
- [ ] 3.4 注入 viewer 来源 IP 与 UA 到隧道请求头
- [ ] 3.5 单元测试：无 roster 降级为空、命令路由、未知设备拒绝

## 4. 控制台

- [ ] 4.1 设备卡片展示连接数；0 时显示「无连接」而不是错误
- [ ] 4.2 连接明细抽屉：角色 / 传输 / IP / UA / 建立时间 / 时长 / codec
- [ ] 4.3 暂停 / 恢复按钮，操作后乐观更新并回读真值
- [ ] 4.4 暂停态在卡片上有清晰标识（不只是一次性 toast）

## 5. viewer

- [ ] 5.1 识别暂停（409 / close 1008 / 状态查询三路任一）
- [ ] 5.2 暂停后停止自动重试并显示状态
- [ ] 5.3 「强制重连」入口，带 `force=1`
- [ ] 5.4 单元测试：暂停判定、强制重连不被拦

## 6. 验证

- [x] 6.1 `openspec validate add-connection-roster-and-reconnect-pause` 通过
- [ ] 6.2 端到端：两个 viewer 同时接管，清单显示 2 路且可分辨
- [ ] 6.3 端到端：暂停 → 自动重连被拒 → 强制重连成功
- [ ] 6.4 端到端：设备重启后暂停态仍在
- [ ] 6.5 双向兼容：新 relay + 旧 agent（无 roster 不报错）
