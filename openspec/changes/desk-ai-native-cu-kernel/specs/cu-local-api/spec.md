# cu-local-api

## ADDED Requirements

### Requirement: 本地鉴权的 AI-native 接口

Desk SHALL 提供本地 AI-native API，至少包含观察、动作、事件订阅与 App Profile 读写；接口 MUST 只绑定回环并使用本地鉴权 token。所有观察/动作请求 MUST 带可追踪的请求/snapshot/动作 id；事件 MUST 包含窗口切换、焦点变化、用户接管与停止。

#### Scenario: 鉴权缺失被拒

- **WHEN** 本地进程未携带有效 token 调用 observe 或 act
- **THEN** Desk 返回 401/403
- **AND** 不泄露桌面帧、窗口信息或 Profile 内容

#### Scenario: 事件流

- **WHEN** 用户接管当前应用或发出停止
- **THEN** 订阅端收到对应事件，并能在后续 act 中观察到停止状态

### Requirement: AI 不绕 WebRTC viewer 解码

AI/Keel MUST 通过本地 AI-native API 获取观察与执行动作；MUST NOT 依赖浏览器 WebRTC viewer 的画质/延迟链路作为默认 AI 输入。现有远程 viewer 与 relay 行为 MUST 保持兼容。

#### Scenario: 本地观察不经过 viewer

- **GIVEN** 存在活动远程 viewer，也有本地 AI 客户端
- **WHEN** AI 调用本地 observe/act
- **THEN** 不建立 viewer WebRTC 会话，不消费观众视频流
- **AND** 现有 viewer 的画面与控制不受影响

### Requirement: Profile 修改可审计可回滚

通过本地 API 修改 App Profile 的请求 MUST 记录更新者（用户/AI）、版本、时间与差异；MUST 支持恢复到前一版本。配置操作 MUST NOT 将密钥或敏感字段写入日志。

#### Scenario: AI 更新 Profile

- **WHEN** AI 通过本地 API 将微信 Profile 的 act 链从 UIA 改为 Desk 键鼠
- **THEN** 生成新版本并记录更新者/AI 与差异
- **AND** 可回滚到旧版本；日志不含敏感内容
