# fde2e desk（macOS 桌面应用）

> 原始需求（2026-12-07）：授权流程要打磨；现在看不到 `fde2e desk.app`；应用要提供系列流程引导；参考 `fde2e-cu-v0` 的既有实现；用 nsh 做规范 GUI。

本目录是用 **nsh**（TSX + 可选 Rust 模块）实现的原生 macOS 应用外壳，负责**首次授权引导**与**本机服务托管**。
屏幕采集与输入注入仍由上游 C++ 引擎（screen-relay / `relay-engine`）负责，本应用不重复造。

## 它解决什么问题

macOS 的隐私授权（TCC）归属于**责任进程**：谁拉起引擎，权限就记在谁身上。
从终端跑 `desk` 会让用户去给「终端」授权——错了对象。
所以本应用要成为引擎的**父进程**，让权限记在 `fde2e desk.app` 名下。

## 授权模型

只有两个主步骤，顺序无关、可跳着点：

| 步骤 | 用途 | 探针 |
| --- | --- | --- |
| 辅助功能 | 把键鼠事件送进这台 Mac | `AXIsProcessTrusted()` |
| 屏幕录制 | 读取屏幕画面并编码 | `CGPreflightScreenCaptureAccess()` |

`输入监控` 是**可选随行项**：不占步骤、不阻断流程，缺了只是本机快捷键捕获不可用。

### 已提交即推进（关键口径）

macOS 在应用重启前，探针看不到刚勾选的授权（stale）。因此：

- 用户点了「去授权」→ 记下 *已提交*，卡片立刻推进到下一步，不让流程卡住；
- 但状态只显示中性的「待重启生效」，**绝不装成已授权**；
- 两步都收敛后，只给**一次**「重启生效」CTA；若全部已被探针确认，则不给重启按钮。

这套语义在 `src/model.ts` 里是纯函数，`test/model.test.mjs` 有真断言守着（6 条）。

## 架构切分

```text
App.tsx          界面：两步向导 / 就绪页 / 服务日志
src/model.ts     纯状态机：什么算已授权、什么算收敛、何时给重启（无副作用）
src/shell.ts     副作用：探针快照、设置深链、读注册配置、落盘已提交、托管服务进程
ext/…-native     Rust：只有三个 TCC 探针 + 设置深链（TSX 够不到的系统调用）
```

Rust 侧刻意做大最小：没有 UI 逻辑、没有文件 IO，只有 FFI 探针。

## 开发与交付

```bash
nsh run                 # 本地开发（热更新）
nsh check               # Rust 编译 + TS 类型检查
node test/model.test.mjs  # 状态机断言
scripts/install-app.sh  # 打包 → 安装到 /Applications
```

安装脚本会 `nsh package --target macos`（ad-hoc 签名，无需 notarize），
再替换 `/Applications/fde2e desk.app` 并注册到 LaunchServices。

## 当前状态（2026-12-08 03:00）

- **已打包安装并跑通**：`/Applications/fde2e desk.app`（`dev.fde2e.desk`，ad-hoc 签名，含图标）。
- 增量重打包约 2 秒（runner 已缓存）；首次构建 host 运行时约 20 分钟。
- 真机自检（应用日志）：三个 TCC 探针返回真实值、设备配置读取成功、状态机正确判定到向导页。
- 窗口经 CoreGraphics 枚举确认在屏：860×732、layer=0、owner `fde2e desk`。

### 必须保留的能力声明

`nsh.json` 的 `capabilities.windows` **不能省**：nsh 对窗口是 deny-by-default，
缺了它 `mount(<Window/>)` 会抛 `windows of the app's own are not granted by capabilities.windows`，
应用进程起来了但没有窗口——表现就是「看不到 app」。
## 已知边界

- 本机服务（`desk up`）作为应用的子进程运行，应用退出即停止；常驻/开机自启在后续版本提供。
- ad-hoc 签名下 TCC 按 `cdhash` 归属，**每次重新打包都要重新授权**；正式分发需要开发者证书。
- 需要设备已注册（`~/.config/fde2e-desk/config.json`）才能在就绪页看到控制地址。