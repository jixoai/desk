# device-connections Specification

## ADDED Requirements

<!-- Purpose

设备端当前连接的清单：谁在连、连了几路、连了多久、走哪条传输。控制台据此展示连接数与明细；
断流排障时它是唯一的实时事实来源。


### Requirement: 连接清单汇总

设备端 MUST 汇总当前全部语义连接并上报 relay，每项包含：连接 id、角色（`viewer` / `media`）、
传输（`ws` / `rtc`）、来源 IP、User-Agent、建立时间、所属 codec（媒体连接）。

"语义连接"指用户可见的一次接管，而不是底层 socket：同一 viewer 的 WS 视频流与 WebRTC
会话 MUST 归并到同一条记录下，作为该连接的两条传输。

#### Scenario: viewer 建立接管

- **WHEN** 一个 viewer 通过 relay 打开 WS 视频流
- **THEN** 设备端新增一条 `viewer` 记录，含来源 IP 与 UA
- **AND** 若该 viewer 随后建立 WebRTC 会话，该记录增加 `rtc` 传输，而不是新增记录

#### Scenario: 连接结束

- **WHEN** viewer 关闭页面或断网导致隧道流关闭
- **THEN** 对应记录在下一个上报周期内消失
- **AND** 其 WebRTC 会话 MUST 一并关闭并释放编码 lane

### Requirement: 空清单降级

relay MUST 在设备未上报清单时表示为空，而不是错误或「未知设备」。

#### Scenario: 旧 agent

- **WHEN** 在线设备是旧版本 agent，从不发送 roster
- **THEN** 控制台该设备显示连接数 0，设备本身仍显示在线

### Requirement: 运行时视图

连接清单 MUST 被当作运行时视图：relay 重启后为空，设备的下一次上报自动恢复。

#### Scenario: relay 重启

- **WHEN** relay 进程重启而设备仍在运行
- **THEN** 设备重连后首个 roster 上报即恢复清单，无需人工干预
