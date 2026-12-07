# macOS 26 TCC 授权诊断（fde2e desk）

> 2026-12-08 05:20 CST · macOS 27.2.1 / Apple Silicon · 应用：/Applications/fde2e desk.app（Developer ID: kai liao 5ZB5F9Q2M9，bundle id dev.fde2e.desk，flags=0x10000(runtime)，未公证）

## 结论：一句话

`AXIsProcessTrusted()` / `CGPreflightScreenCaptureAccess()` 探针**本身是准确的**；
"授权后重启仍不生效"的根因是 **TCC 里没有一条能匹配当前二进制的记录**，
而 `CGRequestScreenCaptureAccess()` / `AXIsProcessTrustedWithOptions(prompt)`
在这台机器上**既不弹窗、也不把应用写进隐私列表**（`DB Action: None`），
于是用户在面板里**根本看不到本应用**，无从勾选。

## 证据链

### 1. 探针是活的，读数可信
- `tccutil reset ListenEvent dev.fde2e.desk` 后，应用重启的 boot 标记
  `inputMonitoring` 从 `1(被拒)` 变为 `2(未决定)` —— 说明探针实时反映 TCC 状态。
- 启动期 tccd 日志有本应用的 `kTCCServiceListenEvent` / `kTCCServiceScreenCapture` 请求。

### 2. 授权记录写过 Allowed，但应用读不到
- `05:04:50  Update Access Record: kTCCServiceAccessibility for dev.fde2e.desk to Allowed`
- `05:09:55  Update Access Record: kTCCServiceScreenCapture  for dev.fde2e.desk to Allowed`
- 但随后（05:06:41、05:15:23）应用自己的请求结果是
  `ReqResult(Auth Right: Unknown (None), ...)` —— **TCC 查不到匹配记录**。
- 结论：Allowed 记录存在，但 **csreq（代码要求）与运行中的二进制不匹配**，
  典型成因是"面板里那一行绑定的是切换签名（ad-hoc → Developer ID）之前的旧代码身份"。

### 3. 对照实验：TCC 按 responsible process 判定
用**同 bundle id、同 Developer ID 签名**的最小 .app（只打印三个探针）：

| 启动方式 | responsible | 结果 |
| --- | --- | --- |
| 由 shell/DSH 直接 `exec` | DSH（本身有授权） | `accessibility=true screenRecording=true inputMonitoring=0` |
| `open -a`（launchd 拉起，等同真实应用） | 自己 | `accessibility=false screenRecording=false inputMonitoring=1` |

→ 同一二进制、同一 bundle id，只因 responsible process 不同而结果相反。
**开发者不能靠"从终端启动测试"来判断授权是否生效**（会误判成已授权）。

### 4. 真正的产品缺陷：请求 API 不登记应用
`05:15:23` 点击「打开系统设置」后：
```
AUTHREQ_SUBJECT: msgID=45918.9, subject=dev.fde2e.desk
Handling access request to kTCCServiceScreenCapture, from Sub:{dev.fde2e.desk}
ReqResult(Auth Right: Unknown (None), promptType: 1, DB Action:None)
```
`DB Action: None` + 面板 AX 树里没有 `fde2e desk` 行（只有菜单项）
⇒ **系统没有把本应用加进列表**，用户在"屏幕录制"面板里找不到可勾的开关。

## 修复方向（按优先级）

1. **不要假设应用会自动出现在列表里**：UI 文案从"列表里有本应用，打开右边开关"
   改为分两条路径：(a) 列表里已有 → 打开开关；(b) 列表里没有 → 点 `+`
   选择 `/Applications/fde2e desk.app`，或用"在访达中显示"把 app 拖进去。
2. **授权前先做身份归零**：检测到"记录存在但探针仍 false"时，
   提示用户 `tccutil reset` 后重新加入（或提供一键重置按钮），
   避免旧签名记录占位导致永远勾不上。
3. **深链不可靠**：`x-apple.systempreferences:...?Privacy_Accessibility` 在 macOS 26
   会落到 "Privacy & Security" 根页；`?Privacy_ScreenCapture` 可用。
   需要按面板逐个验证 + 失败时退化为"打开隐私与安全性"并在 UI 里给出文字路径。
4. **公证**：未公证的 Developer ID 应用在 TCC 上行为更不可控；发布版应
   `notarytool submit` + `stapler`（当前 macOS 26 上探针行为异常的诱因之一）。

## 自动化注意事项（写测试/自走查时会踩）

- System Settings 列表里的开关，`AXValue` 在部分面板里**不可靠**（视觉为关却报 1）。
  盲目 `AXPress` 会把记录写成 **Denied**（日志可见 `to Denied (System Set)`）。
  正确姿势：先读 `AXValue`，**仅在为 0 时**再按，按完读回确认变 1。
- 屏幕坐标换算：本机 `screencapture` 预览像素与 CGWindow bounds **1:1**（
  `CGWindowListCopyWindowInfo` 的 origin/size 与截图预览中的位置逐像素吻合），
  不要再乘 0.7033 之类系数，否则点击全部偏移。
