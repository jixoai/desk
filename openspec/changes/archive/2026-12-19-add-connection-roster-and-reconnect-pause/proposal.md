## Why

控制台现在只能看到「设备在不在线」，看不到「谁在连、连了几路、连了多久」。设备端
真正持有这些事实（agent 逐条转发 viewer 请求，Go 桥持有 WebRTC 会话），但两侧都没有
对外暴露；relay 与 web 也完全没有连接模型。

同时，用户遇到断流时只能靠客户端无限重连，没有任何管理手段能叫停。管理端需要一个
「暂停自动重连」的开关：下发后设备断开现有连接并拒绝自动重连，但人工触发的强制重连
仍然放行——这样既能止住重连风暴，又不会把管理端自己锁在门外。

## What Changes

- **连接清单**：设备端把当前连接（WS 视频流 + WebRTC 会话）汇总上报，relay 聚合并通过
  API 暴露，控制台按设备展示连接数与明细（角色、传输、来源 IP/UA、建立时间、时长）。
- **暂停自动重连**：控制台下发 pause/resume，设备端持久化该状态并执行——关闭现有连接、
  拒绝新的自动连接、放行带 force 标记的手动重连。
- **控制通道**：`/agent` WS 增加双向 JSON 文本帧（此前只有 agent→relay 的 hello，
  relay→agent 方向为空），承载 roster 上报与命令下发。
- **viewer 配合**：收到暂停信号后停止重试并提示，提供「强制重连」入口。

## Impact

- 影响规格：device-connections（新增）、reconnect-control（新增）。
- 影响代码：`packages/shared`（类型/协议）、`packages/agent`（连接登记、状态门、控制帧、
  本地 state 端点）、`packages/relay`（roster 存储、控制帧、API、注入客户端 IP）、
  `packages/web`（连接数、详情抽屉、暂停/恢复）、`screen-relay/viewer`（暂停态与强制重连）、
  `go/internal/bridge`（会话列表接口与创建时间）。
- 兼容性：`/agent` 文本帧为增量协议，旧 agent 不发也不收，relay 侧按「无 roster」降级；
  旧 viewer 不认识暂停语义，只会按原逻辑重连，需要新 viewer 才完整生效。
- 风险：连接清单是运行时视图，relay 重启后为空，需在下一次上报自动恢复。
