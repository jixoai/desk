# Tasks

## 1. 基线与决策固化

- [ ] 1.1 复现上游引擎本地构建（已完成：macOS 依赖齐全，make 通过，产物可运行）
- [ ] 1.2 记录 fork 税：重编引擎会丢官方二进制内的 RTC，除非自编 libdatachannel（见 ADR-8）
- [ ] 1.3 在 docs/architecture-v2.md 固化 ADR-7 / ADR-8（已完成）

## 2. 协议：codec 协商

- [ ] 2.1 定义 codec 标识（h264 / hevc / av1）与参数集字段，写入 PROTOCOL 文档
- [ ] 2.2 NSL1 扩展：ready 消息下发 codec 与参数集；老客户端缺省按 h264
- [ ] 2.3 协议兼容测试：新宿主 + 老 viewer、老宿主 + 新 viewer 双向降级

## 3. 引擎：HEVC 编码

- [ ] 3.1 VideoEncoder 接口增加 codec 描述与参数集导出（VPS/SPS/PPS）
- [ ] 3.2 macOS vt_encoder.mm 支持 HEVC（Annex-B 与 hvcC 双向转换、关键帧判定）
- [ ] 3.3 编码器选择链：HEVC 硬编 -> H.264 硬编 -> x264，按度量门槛判定
- [ ] 3.4 4K60 验收：高熵内容吞吐 >= 60 fps 且 p95 单帧 <= 16.6 ms

## 4. 观看端：解码与降级

- [ ] 4.1 viewer 按 codec 生成 hvc1.* / av01.* 配置，isConfigSupported 探测
- [ ] 4.2 解码失败时自动请求 H.264 回落（重连或重新协商）
- [ ] 4.3 Safari / Chrome(macOS) / Chrome(Windows 无硬解) 三组实测记录

## 5. 传输：保留自研桥，承载 H.265

- [ ] 5.1 desk-rtc 抽象 payloader 选择：按协商 codec 注册 H264/H265 并使用对应 payloader
- [ ] 5.2 验证引擎重编后 RTC 不受影响（重编引擎仍能 WebRTC 出画面）
- [ ] 5.3 记录不引入 libdatachannel 的决策与触发重议条件（ADR-8）
- [ ] 5.4 回归：输入、剪贴板、光标、ACK 与码率控制在 H.265 链路下正常

## 6. AV1（后置）

- [ ] 6.1 libav 编码路径支持 av1_nvenc / av1_vaapi / av1_qsv
- [ ] 6.2 宿主编码器探测，macOS 明确不启用 AV1 编码
- [ ] 6.3 与 HEVC 的同码率质量对比，决定优先级顺序

## 7. 验证与交付

- [ ] 7.1 openspec validate 通过
- [ ] 7.2 端到端走查：应用启动 -> 授权 -> 启动服务 -> 浏览器控制
- [ ] 7.3 更新 docs/troubleshooting.md 与发布说明
