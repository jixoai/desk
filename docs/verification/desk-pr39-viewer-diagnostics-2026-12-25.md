# PR #39：Viewer 诊断与验收复查（2026-12-25）

`main` 的 HUD、trace、自动/强制重连与连接清单没有从本分支移除。`768f635` 在此基础上补上独立工具栏、只读控制、截图、缩放和剪贴板。后续复查发现：隐藏提示浮层会拦截工具栏点击；工具栏手动重连没有显式关闭原 peer；面板也未区分发送、接收和目标码率。本次修改修复这些问题，并保留断流和一次性 H.264 降级的 trace 记录。

| 验收项 | 本次证据与边界 |
| --- | --- |
| B1 / B4 | 本机真实桌面 HEVC，`hevc_videotoolbox` / `hardware_active`，引擎配置 60 fps、8 Mbps，macOS Chrome 156、`host->host`，收到 3840×2160、330 帧。8 个 live 样本、约 7 秒，零 stale/stalled；浏览器 / 引擎 / 桥发送 fps 中位数分别是 42.0 / 42.0 / 43.0，RTP payload 实发 / 浏览器实收码率的中位数均约 2.69 Mbps。**不是 4K60/8 Mbps 通过证据**，也不是同包公网或高熵编码准入测试。 |
| C3 / B7 | 独立 Chrome + 合成 HEVC 回归验证旧 peer 关闭、bridge 仅留新会话、新画面继续出帧。诊断面板显示独立发送/接收码率；键盘、剪贴板往返、光标和 ACK 均在合成链路通过。不是双 viewer 暂停测试，也不是 B7 真实引擎的完整控制证据。 |
| A2 / C6 | A2 核验现在要求同包哈希、至少两条同 peer 解码增长记录、原始 ICE 路径且无断流事件。面板现在显示采集与宿主帧间隔、RTP 写入、引擎队列/ACK RTT/最旧帧，不把 RTT 当单程延迟。短测未复现 342ms 峰值，不能归因。 |
| 其他 | 本机隔离短测不替代 24 小时严格观察、公网 TURN、真实 AV1、Safari、Windows Chrome 软件解码、并发 lane、恢复和系统开机测试。未停止、重启或替换现有 desk 常驻服务。 |

本地原始短测 trace：`/tmp/desk-pr39-diagnostics.UHjZjd/exported-trace.jsonl`（SHA-256 `50ef151ad77b38658ed0eb0030c7a6bf09b911594d223e25a2732f1a7369c780`）。使用本地构建的 bridge，不是发布 tarball；Chrome 本次未上报解码器实现或省电标志，不能据此认定硬解。
