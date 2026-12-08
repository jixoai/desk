## Why

当前产品全链路只有 H.264，而 H.264 在 4K 上无法维持硬件编码：
本机 VideoToolbox 实测（4K、realtime、无 B 帧）高熵内容下 HEVC 硬件编码 77.5 fps、
H.264 仅 29.1 fps，导致引擎 watchdog 在 4K60 下永久回落到 x264（CPU 软编）。
同时 macOS 不存在 AV1 编码器，AV1 只能作为宿主具备编码器时的可选能力。

生态调研（docs/landscape-2026-12.md）显示：浏览器远程桌面已是商品化能力，
我们的差异化在控制面（设备注册、自托管 relay、控制台、agent 可控）。
因此媒体面的正确策略不是自研，而是对齐上游能力并补上 codec 维度。

## What Changes

- 引入 codec 能力协商：会话按「宿主编码能力 × 客户端解码能力」选择 HEVC / AV1 / H.264。
- 引擎侧新增 HEVC 编码器实现（macOS VideoToolbox 优先），沿用模块化 VideoEncoder 接口。
- 协议（NSL1）增加 codec 标识与参数集下发，保持向后兼容与降级能力。
- viewer 按 codec 生成解码配置（hvc1.* / av01.*），并用 isConfigSupported 探测后降级。
- 传输跟随上游内置 WebRTC（STUN/TURN），删除自研 Go 桥 desk-rtc。
- AV1 仅在有编码器的宿主启用（Linux VAAPI、Windows NVENC/AMF/QSV），macOS 不启用编码。

## Impact

- 影响规格：media-codec（新增）、media-transport（新增）。
- 影响代码：引擎 fork（vendor）、agent、Go/TS 协议层、内置 viewer、部署镜像。
- 兼容性：老客户端缺 codec 字段时按 H.264 处理；新宿主对老 viewer 自动降级。
- 风险：上游协议仍在演进，需要 commit pin 与补丁分支策略。
