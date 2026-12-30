# cu-local-api Specification

## Purpose

TBD - created by archiving change desk-ai-native-cu-kernel. Update Purpose after archive.

## Requirements

### Requirement: 本地鉴权与配对 token 的 AI-native 接口

Desk SHALL 提供本地 AI-native API，至少包含观察、动作、事件订阅与 App Profile 读写；接口 MUST 只绑定回环，并使用独立的本地 CU API token/配对码（MUST NOT 复用 engine session token 或 lan.key）。该 token/配对码 MUST 支持首次配对生成、用户级安全存储、轮换、撤销与权限范围；Keel 通过同机配对流程获取。所有观察/动作请求 MUST 带可追踪的请求/snapshot/动作 id；事件 MUST 包含窗口切换、焦点变化、用户接管与停止。

#### Scenario: 鉴权缺失或错误 token 被拒

- **WHEN** 本地进程未携带有效配对 token 或使用已撤销 token 调用 observe 或 act
- **THEN** Desk 返回 401/403
- **AND** 不泄露桌面帧、窗口信息或 Profile 内容

#### Scenario: token 轮换与撤销

- **WHEN** 用户轮换或撤销本地 CU API token
- **THEN** 旧 token 立即失效，新 token 按配对流程可用
- **AND** 事件流订阅随撤销被终止

#### Scenario: 事件流

- **WHEN** 用户接管当前应用或发出停止
- **THEN** 订阅端收到对应事件，并能在后续 act 中观察到停止状态

### Requirement: 本地部署拓扑与 AI 不绕 WebRTC viewer

首期 Desk CU 服务 MUST 支持与 Keel 同机 Windows 11 部署，API 只绑定回环；远程 Keel 访问 Desk 不在首期范围。AI/Keel MUST 通过本地 AI-native API 获取观察与执行动作；MUST NOT 依赖浏览器 WebRTC viewer 的画面/延迟链路作为默认 AI 输入。现有远程 viewer 与 relay 行为 MUST 保持兼容。

#### Scenario: 本地观察不经过 viewer

- **GIVEN** 存在活动远程 viewer，也有本地 AI 客户端
- **WHEN** AI 调用本地 observe/act
- **THEN** 不建立 viewer WebRTC 会话，不消费观众视频流
- **AND** 现有 viewer 的画面与控制不受影响

#### Scenario: 远程 Keel 不被静默放行

- **WHEN** 非回环地址尝试访问本地 CU API
- **THEN** Desk 拒绝连接或返回未授权
- **AND** 不因为配置缺失而暴露到局域网

### Requirement: Profile 修改可审计可回滚

通过本地 API 修改 App Profile 的请求 MUST 记录更新者（用户/AI）、版本、时间与差异；MUST 支持乐观并发与恢复到前一版本。配置操作 MUST NOT 将密钥或敏感字段写入日志。

#### Scenario: AI 更新 Profile

- **WHEN** AI 通过本地 API 将微信 Profile 的 act 链从 UIA 改为 Desk 键鼠
- **THEN** 生成新版本并记录更新者/AI 与差异
- **AND** 可回滚到旧版本；日志不含敏感内容

### Requirement: 输入所有权与用户接管互斥

本地 AI 与远程 viewer 操作者、用户本人都可能产生输入；Desk MUST 维护输入所有权/切换规则，用户接管 MUST 优先并立即停止 AI 当前动作，远程操作者与 AI MUST NOT 同时注入冲突输入。AI 动作完成后 MUST 释放其输入所有权或按策略交还。

#### Scenario: 用户接管时 AI 正在操作

- **GIVEN** AI 持有输入所有权并正在执行拖拽
- **WHEN** 用户接管或远程操作者请求控制
- **THEN** Desk 立即中止 AI 动作并释放按住的键鼠
- **AND** 向 AI 事件流发出接管事件，后续 AI act 被拒直到重新获授权
