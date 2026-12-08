# 竞品与生态调研（2026-12）

> 目的：在软件成型前确认「哪些轮子已经有人造好」，据此重定编解码与媒体面的优化方向。
> 证据来源：GitHub starred 全量（1865 项，gh api user/starred）、候选仓库元数据与源码（GitHub API）、
> caniuse 特性数据（features-json/{hevc,av1,webcodecs}.json）、本机 VideoToolbox 实测（/tmp/vtbench.swift）。

## 结论先行

1. **「浏览器远程桌面」已是红海**：rustdesk、crossdesk、airhand、tailremote、billd-desk 都在做，且大多已支持 HEVC 或 AV1。
2. **我们的独特性不在媒体面，而在控制面**：设备注册 + 自托管 relay + 零安装 Web 控制台 + agent 可控（截图/点击/输入 API）。媒体面是商品化能力。
3. **HEVC 在 Apple 上是唯一正确的默认**：本机实测 4K 高熵硬编 HEVC 77.5 fps，H.264 仅 29.1 fps——H.264 根本守不住 4K60，这正是 ADR-7 里 watchdog 永久回落 x264 的根因。
4. **AV1 在 macOS 宿主上不存在编码器**（VideoToolbox 枚举只有 h264/hevc/prores/jpeg），因此 AV1 只能是「宿主具备编码器时启用」的能力协商项，不能作为 Apple 默认。
5. **上游 0.2.0 已补齐我们手搓的东西**：模块化 VideoEncoder 接口、内置 WebRTC 传输（STUN/TURN）、StreamHub 单采集多观看——我们的 desk-rtc Go 桥已是重复实现。

## 一、你收藏里的相关项目

### 应用层（直接竞品）

| 项目 | ★ | 语言/许可 | 编解码 | 与我们重合 |
| --- | --- | --- | --- | --- |
| rustdesk/rustdesk | 133895 | Rust / AGPL-3.0 | libs/scrap；H.264/H.265/AV1（平台相关） | 全栈远程桌面，含自建 relay |
| Genymobile/scrcpy | 156832 | C / Apache-2.0 | H.264（设备端编码） | 仅 Android，非同类但采集/传输可参考 |
| kunkundi/crossdesk | 12485 | C++ / NOASSERTION | MiniRTC：H264/AV1 软硬编 + Opus + SRTP + Web 客户端 | **高度重合**：WebRTC + Web 客户端 + 自建信令 |
| galaxy-s10/billd-desk | 9861 | TS / MIT | NVENC/AMF/QSV：H264/H265/AV1；Apple VT 只有 H264 | 重合：Vue3 + WebRTC + Flutter 客户端 |
| sqlpxc/airhand | 2407 | Rust / MIT | **AV1 > HEVC > H.264**，GPU 硬编，QUIC，120fps，全平台含浏览器 | **最接近终态**：自托管 relay + 6 位码配对 + NAT 打洞 + E2E 加密 |
| t8y2/motty | 3596 | Go | SSH/SFTP/VNC/RDP 原生窗口 | 终端与远程访问聚合，非流媒体 |
| LewisOrton/tailremote | 359 | C++ / AGPL-3.0 | **HEVC/H.264 硬件编码**，自研 0.46MB TailRTC（纯 C WebRTC） | 重合：浏览器 viewer + 硬件 HEVC |

### 传输与媒体基座

| 项目 | ★ | 用途 | 状态 |
| --- | --- | --- | --- |
| pion/webrtc | 16945 | 纯 Go WebRTC | 已支持 H265（internal/fmtp/h265.go、pkg/media/h265writer） |
| webrtc-rs/webrtc | 5195 | Rust WebRTC | 可作为原生客户端基座 |
| paullouisageneau/libdatachannel | 2805 | C/C++ WebRTC，datachannel 为主 | **上游引擎用的就是它**；含 H265NalUnit |
| coturn/coturn | 14619 | TURN/STUN | P2P 失败时的中继兜底 |
| bluenviron/mediamtx | 20861 | 多协议媒体服务器 | 可做旁路分发，非低延迟桌面首选 |
| AlexxIT/go2rtc | 14845 | 低延迟媒体网关 | 协议转换参考 |

### 打洞与组网

| 项目 | ★ | 说明 |
| --- | --- | --- |
| EasyTier/EasyTier | 15368 | 去中心化 mesh VPN，Rust |
| n0-computer/iroh | 13259 | QUIC + NAT 穿透，按 key 拨号 |
| fatedier/frp | 111093 | 反向代理，暴露内网 |
| snltty/p2p-tunnel | 470 | .NET 的 UDP/TCP 打洞与转发 |

### 我们 fork 的上游

| 项目 | ★ | 说明 |
| --- | --- | --- |
| vercel-labs/screen-relay | 507 | C++ 引擎 + NSL1 协议 + WebCodecs viewer；**设计上只做 H.264** |

## 二、外部标杆（未收藏但必须知道）

| 项目 | 许可 | 关键能力 | 对我们的意义 |
| --- | --- | --- | --- |
| LizardByte/Sunshine + Moonlight | GPL-3.0 | 游戏串流，HEVC/AV1 硬编，P2P，低延迟 | 主机侧编码与串流调度的成熟参考 |
| selkies-project/selkies | MPL-2.0 | 容器内 GPU 桌面 → WebRTC 浏览器 | 「无客户端浏览器观看」的成熟实现 |
| m1k1o/neko | Apache-2.0 | 虚拟浏览器/桌面 → WebRTC | 虚拟会话与多观看者模型 |

### QuickDesk：和我们打同一句话的产品（2026-12 补充）

| 事实 | 数据 |
| --- | --- |
| 仓库 | barry-ran/QuickDesk，MIT，**633★** / 102 fork，2026-01 创建，2026-12 仍在活跃（近 30 天 65 commit，v4.3.2.0） |
| 定位 | 原话：“首款 AI 原生远程桌面”，**内置 MCP Server**，让任何 AI Agent 看到并操控远程电脑 |
| 引擎 | **Chromium Remoting**（Chrome Remote Desktop 的同一套栈），WebRTC ICE/STUN/TURN + coturn |
| 编解码 | H.264 / VP8 / VP9 / AV1 —— **没有 H.265/HEVC** |
| 客户端 | Qt 6 + QML（Windows/macOS），另有 Android 目录与 WebClient |
| 服务端 | Go + Gin + PostgreSQL + Redis 信令，coturn 中继，9 位设备 ID + 临时访问码 |
| Agent 接口 | MCP（Rust 桥）：stdio 与 HTTP/SSE 双模式，40+ 工具、Resources、9 个 Prompts、事件驱动 wait 工具 |
| 观测能力 | 端上 **PP-OCRv4** 直接读原始视频帧（无需截图），UI 元素检测，帧哈希缓存 |
| 主机侧 | skill host：把 get_system_info / read_file / run_command 作为结构化工具暴露给 Agent |
| 平台特权功能 | 隐私屏（黑屏物理显示器 + 阻断本地输入）、IDD 虚拟显示器 —— **仅 Windows 10 2004+** |
| 维护结构 | 单主作者（264/282 commit），29 open issues |

**判断**

1. “AI 原生 + 内置 MCP”这个心智位已经被占。我们不能再把它当成差异化叙事，只能当**基线能力**补齐。
2. 它的软肋正好在我们刚做完的地方：**协议栈没有 HEVC**。Chromium Remoting 的编码档位是 VP8/VP9/AV1/H264，
   Apple 上 4K60 只能靠 HEVC 硬件编码守住——这不是偏好问题，是本机实测 H.264 硬编 29 fps 的硬约束。
3. 我们的“结构化观测”还停在讨论阶段，对手已经把 OCR、元素检测、wait_for_screen_change 做成了工具。
   这块不再是“可以慢慢想”，而是已经被证明有需求。
4. 我们的真实资产只剩两条：**自有设备网络与身份**（域名 slug + 自托管 relay + 注册表），
   以及**浏览器零安装直连**；但它也提供 WebClient 与完整私有化部署，所以这两条不是护城河，只是起跑位置。

**对我们的动作**

- 立刻补 desk 的 MCP server（薄封装现有 CLI/SDK），否则在 Agent 侧我们连“可被选择”都做不到。
- 把 HEVC + 多 lane 当作性能楔子（4K60 是它结构上做不到的），而不是文档里的一行参数。
- 不在原生 GUI 特权功能上跟它硬碰（隐私屏、虚拟显示器都是 Windows 深度绑定），那是另一个战场。

## 三、编解码支持矩阵（浏览器侧，caniuse 原始数据）

| 特性 | Chrome | Safari | Firefox | Edge | iOS Safari |
| --- | --- | --- | --- | --- | --- |
| HEVC 解码 | 107+ 部分（需平台硬解） | **13+ 完整** | 137+ 部分 | 107+ 部分 | **11+ 完整** |
| AV1 解码 | **70+ 完整** | 17+ 部分（需硬解，M3/iPhone 15 Pro+） | **67+ 完整** | 121+ 完整 | 17+ 部分 |
| WebCodecs | 94+ 完整 | 26 完整（16.4 部分） | 130+ 完整 | 94+ 完整 | 26 完整（16.4 部分） |

推论：
- **HEVC 走 WebCodecs 在 Apple 全系可行**（Safari/iOS 完整，Chrome 依赖平台硬解，macOS 上可用）；Windows Chrome 只有在具备硬解时才行。
- **AV1 是 Chrome/Firefox/Edge 的主场**，但 Safari 只在 M3+/iPhone 15 Pro+ 可用——不能当作通用 Web 默认。
- 因此 Web 端必须**能力协商 + 降级链**，不能单点押注。

## 四、本机实测：VideoToolbox 4K 编码

机器：Mac mini M1 / 16GB / macOS 26.2.1。

VideoToolbox 编码器枚举（节选）：

    Apple H.264 (HW) [avc1] hw=YES
    Apple HEVC  (HW) [hvc1] hw=YES
    Apple HEVC  (SW) [hvc1] hw=no
    （无 AV1 编码器；ProRes/JPEG 与本产品无关）

4K（3840×2160）编码基准，realtime、无 B 帧、40 Mbps 目标、4 帧流水：

| 内容 | 编码器 | 吞吐 | 单帧折算 | 平均延迟 | p95 |
| --- | --- | --- | --- | --- | --- |
| 高熵最坏情况 | HEVC HW | **77.5 fps** | ≈ 11.6 ms | 46.5 ms | 56.8 ms |
| 高熵最坏情况 | H.264 HW | 29.1 fps | ≈ 43 ms | 127.5 ms | 182.0 ms |
| 渐变轻负载 | HEVC HW | 73.5 fps | ≈ 10.3 ms | 41.3 ms | 45.3 ms |
| 渐变轻负载 | H.264 HW | 55.6 fps | ≈ 16 ms | 64.4 ms | 67.2 ms |

**结论**：M1 的媒体引擎在 4K 上 HEVC 比 H.264 快约 2.7 倍（最坏情况）。H.264 硬编在任何内容下都到不了 60 fps，这解释了 ADR-7 里「4K60 VideoToolbox 30/30 帧超预算 → 永久回落 x264」的现象；**改 HEVC 不是换编码格式，而是恢复硬件路径**。

## 五、上游 0.2.0 的三个关键变化

核对 vercel-labs/screen-relay 的 main 与 PR：

| 变化 | 证据 | 影响 |
| --- | --- | --- |
| 模块化 VideoEncoder 接口 | src/engine/core/encoder.hpp、EncoderController、PR #85 | 加 codec 有明确扩展点，不必改整体架构 |
| 内置 WebRTC 传输（STUN/TURN、grant、WS 回落） | src/engine/server/rtc.cpp、PR #87/#88 | 我们的 desk-rtc（Go/pion）**成为重复实现** |
| 单采集多观看（StreamHub） | PR #86 | 多 viewer/多观看者成为引擎能力 |

仍存在的事实约束：
- VideoEncoder 注释与 EncoderConfig 都写明「H.264 encoder backends」——codec 维度尚不存在。
- rtc.cpp 只协商 H.264（addH264Codec / H264RtpPacketizer，SDP format != "H264" 直接跳过）。
- NSL1 type 1 的载荷语义固定为 **H.264 Annex B access unit**，头部只有 keyframe 标志位，没有 codec 字段。

## 六、重合度判断：什么是商品，什么是我们的

| 能力 | 是否商品化 | 我们的取舍 |
| --- | --- | --- |
| 屏幕采集 + 硬件编码 | 是（Sunshine/airhand/crossdesk） | 不自研，跟随上游/复用成熟实现 |
| WebRTC 传输 + 打洞 | 是（pion/libdatachannel/上游 0.2.0） | 用上游或成熟库，**删掉自研桥** |
| 自托管 relay | 是（airhand/rustdesk） | 保留，但只做薄控制面 |
| Web 零安装 viewer | 是（selkies/neko/airhand） | 保留，作为获客入口 |
| **设备注册 + 域名化控制台** | 弱（rustdesk 有 ID/中继，但控制台偏弱） | **保留并强化** |
| **agent 可编程控制（截图/点击/输入）** | **几乎没有** | **这是真正的差异化** |
| **GUI 授权引导（nsh）** | 罕见 | 保留，做体验壁垒 |

## 七、对上位决策的影响

1. **编解码方向成立且必须改**：目标应是「HEVC 首选（Apple 硬编）+ AV1 可选（宿主有编码器）+ H.264 兜底」，通过协议能力协商表达，而不是全局默认值。
2. **媒体面不要自研**：上游 0.2.0 已经把 WebRTC、单采集多观看、编码器接口做出来了；我们的 desk-rtc 应退役。
3. **两条路线可评估**：
   - **A（推荐）对齐上游**：fork 引擎，按 VideoEncoder 接口加 HEVC，协议加 codec 标识，viewer 按 codec 分支；删 desk-rtc，改用上游 WebRTC。保留全部控制面资产。
   - **B 采用 airhand 媒体内核**：MIT，已有 HEVC/AV1/QUIC/P2P/E2E，但需替换整套媒体与配对模型，且项目处于 WIP（协议 v10），迁移面大。
4. **desk-rtc 的存在理由已消失**，继续维护等于重复造轮子。