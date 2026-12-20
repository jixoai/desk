## Context

设备端是唯一能看清全部连接的地方：

```
viewer 浏览器 ──relay──▶ agent(TunnelClient.openStream) ──┬─▶ engine（WS 视频流，长连接）
                                                          └─▶ desk-rtc 桥（/__rtc/offer，会话在桥内存）
```

agent 能看到每一次 viewer 请求（含原始请求头），桥能看到 WebRTC 会话的生命周期。两边都
需要，因为 `/__rtc/offer` 请求只覆盖信令，会话本身存活到 DELETE。

## Decisions

### D1. 连接清单由 agent 汇总，而不是 relay 自己数

relay 只看到「一条 agent WS」，数不出语义连接。agent 是唯一同时能看到 WS 流与 RTC 信令
的进程，且能向本机桥查询会话。因此：agent 汇总 → 上报 relay → relay 只做存储与转发。

### D2. 控制帧走 `/agent` WS 的文本帧，不新建端口

现有 WS 已鉴权、已有 hello 文本帧先例。新增两类 JSON 文本帧：

```
agent → relay  {type:'roster', connections:[...], paused:boolean, pausedUntil:number|null}
relay → agent  {type:'command', id:string, action:'pause'|'resume'}
```

二进制帧继续只承载隧道流，二者靠 isBinary 分流，互不影响。

### D3. 暂停只约束「自动」重连，不约束「人工」

设备端维护 `paused` 状态。paused 时：

- 关闭现有连接（桥会话 DELETE + 隧道流 Close）
- 拒绝新连接，返回 `409 {error:'reconnect_paused'}`（WS 在升级前拒绝）
- 放行任意带 `force=1` 的请求

这样管理端与用户都能在暂停期间手动恢复，符合「登录即全权限」的直觉。

### D4. viewer 侧的暂停信号有两处来源

1. 连接被拒时的 409 响应（或 WS close 1008 `reconnect paused`）
2. 失败后的一次 `GET /__desk/state` 查询（agent 本地应答，不转发引擎）

任一路径判定 paused 即停止重试，展示「已暂停自动重连 · 强制重连」。

### D5. 客户端来源信息由 relay 注入

viewer 的真实 IP 只有 relay 知道（隧道对端是 relay）。`buildRawHead` 注入
`x-desk-client-ip`，原始 `user-agent` 原样透传；agent 与桥各自从请求头取用。

## Risks

- roster 是运行时视图：relay 重启后清空，靠下一次周期上报恢复（≤2s）。
- 旧版 viewer 不认识暂停语义，会在暂停期间继续重试；设备端拒绝使其停在重试退避里，
  不会真正建立连接，但版本混布期体验不完整。
- 关闭连接用 Close 帧（TCP 层），客户端看到的可能是 1006；因此 D4 的状态查询是主判据。
