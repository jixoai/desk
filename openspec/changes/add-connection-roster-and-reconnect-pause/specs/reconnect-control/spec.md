# reconnect-control Specification

## ADDED Requirements

<!-- Purpose

管理端对设备自动重连的控制：暂停后断开现有连接并拒绝新的自动连接，但人工强制重连仍放行。
用来止住重连风暴，同时不把管理端自己锁在门外。


### Requirement: 暂停与恢复

控制台 MUST 能对一台设备下发暂停与恢复。设备端 MUST 持久化该状态，重启后保持。

#### Scenario: 下发暂停

- **WHEN** 管理端对在线设备下发 `pause`
- **THEN** 设备端标记 `paused=true` 并持久化
- **AND** 关闭该设备当前所有连接

#### Scenario: 重启后保持

- **WHEN** 设备在暂停状态下重启
- **THEN** 暂停状态仍在，自动重连依旧被拒绝

### Requirement: 拒绝自动重连

暂停期间，不带强制标记的新连接 MUST 被拒绝，并给出可识别的错误。

#### Scenario: 浏览器自动重连被拒

- **WHEN** 暂停期间 viewer 按原逻辑自动重连
- **THEN** 设备端拒绝该请求（WS 升级前 409，或 WS 关闭码 1008）
- **AND** 拒绝原因可被 viewer 识别为「已暂停」

### Requirement: 人工强制重连仍放行

暂停 MUST NOT 阻止带 `force=1` 的请求。

#### Scenario: 强制重连

- **WHEN** 暂停期间 viewer 带 `force=1` 重连
- **THEN** 设备端照常建立连接，不要求先恢复
- **AND** 暂停状态本身不被清除

### Requirement: viewer 侧停止重试

viewer MUST 在识别到暂停后停止自动重试，并展示当前处于暂停状态与「强制重连」入口。

#### Scenario: 收到暂停

- **WHEN** viewer 的连接被拒且原因为 paused，或查询状态发现 paused
- **THEN** 停止自动重试，显示「已暂停自动重连」
- **AND** 提供「强制重连」按钮，点击即带 `force=1` 重连
