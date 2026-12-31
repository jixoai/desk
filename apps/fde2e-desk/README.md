# fde2e desk（macOS 桌面应用）

> 原始需求（2026-12-07）：授权流程要打磨；现在看不到 `fde2e desk.app`；应用要提供系列流程引导；参考 `fde2e-cu-v0` 的既有实现；用 nsh 做规范 GUI。

本目录是用 **nsh**（TSX + 可选 Rust 模块）实现的原生 macOS 应用外壳，负责**首次授权引导**与**本机服务托管**。
屏幕采集与输入注入由 desk 自有 C++ 内核（`engine/`，移植自 screen-relay fork）负责；本应用负责首次授权引导与本机服务托管，权限归 `desk-engine.app`（`dev.fde2e.engine`）。

## 它解决什么问题

macOS 的隐私授权（TCC）归属于**责任进程**：谁拉起引擎，权限就记在谁身上。
从终端跑 `desk` 会让用户去给「终端」授权——错了对象。
所以权限记在 `desk-engine.app`（`dev.fde2e.engine`）名下：它是稳定 launcher，授权后随时可重启，而应用层 `fde2e desk.app` 不需要重启。本应用的探针读 desk-engine 上报的 `engine-permissions.json`。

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

这套语义在 `src/model.ts` 里是纯函数，`test/model.test.mjs` 有真断言守着（7 条）。

## 架构切分

```text
App.tsx          界面：SG NativeShell + 授权 / 服务两页
src/model.ts     纯状态机：什么算已授权、什么算收敛、何时给重启（无副作用）
src/ui-routing.ts 页面路由纯函数：全绿进服务页、重置回授权页
src/ui-state.ts  授权 / 编码 / 服务状态 → SG tone 的纯映射
src/shell.ts     副作用：探针快照、设置深链、读注册配置、落盘已提交、托管服务进程
src/ui/solid-glass.ts 唯一 barrel：只导出 third_party/nsh-solid-glass/src/sg/index
ext/…-native     Rust：只有三个 TCC 探针 + 设置深链（TSX 够不到的系统调用）
```

Rust 侧刻意做大最小：没有 UI 逻辑、没有文件 IO，只有 FFI 探针。

## UI 层：NSH-Solid-Glass（唯一 UI 库）

原生界面只消费 [NSH-Solid-Glass](https://github.com/jixoai/nsh-solid-glass) 的
public layer，pin 在 `sg-v1.6.0`（`third_party/nsh-solid-glass` submodule）：

- 所有控件从 `src/ui/solid-glass.ts` 导入；**不要**直接 import
  `third_party/nsh-solid-glass/src/sg/**`，也**不要**直接 import `nsh/base` 手写控件。
- `theme.solid-glass.json` 是 submodule 内 stock 主题的逐字节副本；`nsh.json`
  指向它，并设置 hidden titlebar / transparent window 供 `NativeShell` 绘制窗口材质。
- 状态色一律走 SG semantic tone（`Dot`/`Badge`/`Alert` 的 success/warning/muted），
  不再出现 emerald/amber 或 `bg-card`/`border-border` 一类手写 shadcn class。
  SG 的 `Badge`/`Dot` 在创建时读取 tone（NSH 组件体只运行一次），运行中变化的
  状态由 `src/ui/status.tsx` 用 `If` 分支切换静态 tone；该消费方限制见上游
  `jixoai/nsh-solid-glass#79`。
- coach 浮窗仍是独立的透明、无边框、不抢焦点 `Window.open` 面板；它用 SG
  `Card`/`Button`/`Alert` 组件，但**不套 shell**（shell 假定普通可激活窗口）。
- `NativeShell` 的控件文案走中文 `labels`；不保留外观 toggle（没有持久化偏好存储），
  外观跟随系统，避免重启后设置悄悄失效。
- 门禁：`node scripts/solid-glass-imports.mjs --app apps/fde2e-desk`（带
  `--self-test`）用 TypeScript Program（`moduleDetection: Force`）+ AST 扫描 `App.*`（含 `App.ts`）
  与 `src/**`（含隐藏目录、`src/vendor`、`src/third_party`；仅跳过 `.nsh`、`node_modules`、`dist`、
  `.git`；`.ts/.tsx/.mts/.cts/.js/.jsx/.mjs/.cjs`），解析错误 fail closed。策略是 app 源码**禁止
  Node/CJS loader**：任何名为 `require`/`createRequire` 的标识符（引用/声明/参数/类型/属性名如
  `foo.require`，无本地例外）、值为 `"require"`/`"createRequire"` 的字符串及其常量求值结果
  （如 `"requ" + "ire"`、`` `requ${"ire"}` ``）、来自 `node:module`/`module` 的 import/export、
  以及 `import x = require(...)`（仅 ExternalModuleReference；TS namespace alias `import T = N.T`
  允许）都拒绝；`import()` 只允许**直接写在调用处的 inline 编译期常量**（字符串字面量、无替换
  template、仅常量部分的 template、常量二元 `+`、常量条件表达式）且解析到单一 app 内
  non-vendor/non-`nsh/base` 本地路径；任何标识符/变量（含同文件或跨文件 const）、调用、
  属性派生参数一律按非静态拒绝，多值/未知/越权 fail closed；任何常量求值的 string/template/
  二元拼接/条件表达式到达 vendor SG 或 `nsh/base` 不论用途都拒绝，未知分支/赋值/调用结果 poison
  为 unknown、不折叠为 local；静态 import/export specifier 同样拒绝 vendor/nsh-base；唯一 barrel
  必须恰好一条静态 `export *`。样式在 AST 字符串/模板文本与求值后的常量拼接/template/条件上检查
  （注释忽略；命名/任意颜色、复合/渐变、阴影、圆角、字面颜色拒绝；非颜色 `text-[13px]` 及其拼接
  不误报）。精确边界：不承诺覆盖 `eval`/`Function`/动态计算属性键等任意混淆。
  `test/theme-stock-equivalence.test.mjs` 检查主题逐字节等于 stock。
- 许可：`install-app.sh` 在 `nsh package` 后把 submodule 的 `LICENSE`/`NOTICE` 与
  `THIRD_PARTY_NOTICES.md`（含 SG MIT 与 DeepLethe theme MIT 全文）写入
  `.app/Contents/Resources/licenses/`，按原身份、entitlements 与 runtime 选项重签，
  再 `codesign --verify --deep --strict`；`--package-only` 用于 CI 验证打包与许可、
  不安装到 `/Applications`。CI 用 ad-hoc 身份验证这条路径；Developer ID 与公证的
  顺序及核对命令见下文「许可写入、重签与公证顺序」。

### NSH runtime baseline

- 本仓库**没有仓库级（repo-wide）nsh runtime pin**：`nsh.lock` 只记录
  `ext/fde2e-desk-native` 这个 nshm；唯一固定 nsh 版本的地方是 CI `native` job
  （`native-shell/setup-nsh` 固定 `v0.10.1`），打包/安装脚本本身不带 nsh 版本号。
- SG `sg-v1.6.0` 的 `INTEGRATION.md` 基线是 **nsh 0.10.1（`b799cb0`）**；本应用的
  目标/验证版本同此。CI 的 `native` job 用 `native-shell/setup-nsh` 固定
  `v0.10.1`，跑 `nsh check`/`nsh test`/`nsh build` 与 `install-app.sh --package-only`。
- 本地 Windows 上临时安装的 nsh 0.10.0（路径因机器而异，不入仓库）只能作为清晰的
  **部分诊断**，不能当作 0.10.1 的通过证据；macOS 真机与截图仍需单独走查。
- 需要在本地固定 0.10.1 时，按 nsh 安装文档用 `NSH_VERSION=v0.10.1` 安装，或使用
  `native-shell/setup-nsh`。

## 开发与交付

```bash
git submodule update --init --recursive   # 首次或换机后
nsh run                 # 本地开发（热更新）
nsh check               # Rust 编译 + TS 类型检查
nsh test                # 原生测试（CI native job 也跑）
nsh build               # 原生打包构建
pnpm test:native-ui     # 模型/编码/主题/路由/UI 映射 + import gate（仓库根执行）
scripts/install-app.sh --package-only  # 打包 + 许可 + 重签验证，不装 /Applications
scripts/install-app.sh                 # 打包 → 安装到 /Applications
```

安装脚本先以 `nsh package --target macos --sign -` 产出 ad-hoc `.app`，写入并校验
许可后，用 Developer ID（默认 `Developer ID Application: kai liao (5ZB5F9Q2M9)`，可用
`NSH_SIGN_IDENTITY` 覆盖）带 `--timestamp` 与 hardened runtime 重签（`CODESIGN_KEYCHAIN`
可指定临时钥匙串），再替换 `/Applications/fde2e desk.app` 并注册到 LaunchServices。

### 签名与公证（本地 / CI）

凭据包与 CU 项目同源：主仓根 `apple-notary-credentials-20261022.zip`（`.env.team` 的
`APPLE_NOTARY_ZIP_PASS` / `APPLE_P12_PASS`），CI 用三个仓级 secrets
`APPLE_NOTARY_ZIP_B64` / `APPLE_NOTARY_ZIP_PASS` / `APPLE_P12_PASS`（key-id 由 p8 文件名推导、
issuer 由 zip 内 README 解析，均不入库）。`release.yml` 的 `mac-app` job 在凭据齐全时走
签名+公证全链，缺失时降级 ad-hoc 验证构建（不红跑，产物标注不可分发）。

本地 / CI 统一入口（先产出 `.app` 与许可，再深签）：

```bash
NSH_SIGN_IDENTITY=adhoc bash apps/fde2e-desk/scripts/install-app.sh --package-only
# 本机已解压凭据目录（或给三件 APPLE_NOTARY_* env）
APPLE_CREDENTIALS_DIR=/path/to/creds APPLE_P12_PASS=... \
  bash apps/fde2e-desk/scripts/sign-notarize-app.sh --out-dir dist-macos
```

脚本按 `ditto zip → notarytool submit --wait → stapler staple/validate → spctl 断言
accepted/Notarized Developer ID → 重建 dmg → 重新公证 staple dmg` 顺序执行，并在退出时
删除临时钥匙串与凭据目录。`APPLE_SKIP_NOTARY=1` 可跳过公证只验签名。

### 许可写入、重签与公证顺序（签名机复核）

写入 `Contents/Resources/licenses/` 会改变 bundle 资源，所以顺序必须是：

1. `nsh package ...` 打包；
2. 写入三份许可 → 按原身份/entitlements/runtime 重签 → `codesign --verify --deep --strict`；
3. 对外分发时，在**最终重签后**的 bundle 上公证：
   `xcrun notarytool submit <zip|dmg> --keychain-profile <profile> --wait`；
4. `xcrun stapler staple "fde2e desk.app"` → `xcrun stapler validate "fde2e desk.app"`，再安装/分发。

重签必须发生在公证/staple 之前；公证后再改资源或重签都会让封条/公证失效。

`install-app.sh` 的 Developer ID 重签已带 `--timestamp` 与 `--options runtime`（ad-hoc
不支持 `--timestamp`，CI 的 ad-hoc 路径不受影响）；对外分发请直接用
`sign-notarize-app.sh` 或 `release.yml` 的 `mac-app` job 完成签名+公证+staple 全链。示例：`codesign --force --deep --sign "$ID" --options runtime --entitlements <plist> --timestamp "fde2e desk.app"`。

Developer ID 签名机核对命令（CI `native` job 只跑
`NSH_SIGN_IDENTITY=adhoc ... --package-only`，**不覆盖** Developer ID 签名、
entitlements 在 Developer ID 下的保留、公证、staple 或 `spctl` 验收）：

```bash
codesign --verify --deep --strict --verbose=2 "fde2e desk.app"
codesign -d --entitlements :- "fde2e desk.app"       # 重签后 entitlements 仍在
codesign -d -r- "fde2e desk.app" 2>&1 | tail -1      # DR: identifier + Developer ID，不是 cdhash
codesign -dv --verbose=4 "fde2e desk.app" 2>&1 | grep -E 'Authority|TeamIdentifier|flags'
ls -l "fde2e desk.app/Contents/Resources/licenses"    # 三份许可都存在
xcrun notarytool submit <zip|dmg> --keychain-profile <profile> --wait
xcrun stapler validate "fde2e desk.app"
spctl -a -vv --type execute "fde2e desk.app"         # accepted / Notarized Developer ID
```

未公证的 Developer ID 应用在 macOS 26 上 TCC 行为更不可控（详见
`docs/macos-tcc-diagnosis.md`），对外分发前应完成公证 + staple。

## 签名必须是稳定身份（关键，别踩回去）

TCC 认应用看的是 **designated requirement（DR）**，不是「有没有签名」：

| 签名方式 | DR 的内容 | 重打包后授权 |
| --- | --- | --- |
| ad-hoc | `cdhash`（内容变则变） | **失效，必须重新授权** |
| Developer ID | `identifier + certificate leaf[subject.OU]` | **保留，只需授权一次** |

ad-hoc 的表现很像 bug：用户授权、点重启，回来探针还是 false——因为系统里勾的是"旧那一个"应用。
所以**权限相关的功能必须用稳定证书签名**。

自检（DR 里出现 `cdhash` 就是错）：

```bash
codesign -d -r- "/Applications/fde2e desk.app" 2>&1 | tail -1
```

没有可用证书时才退回 ad-hoc：`NSH_SIGN_IDENTITY=adhoc scripts/install-app.sh`，
此时必须向用户说明「每次更新都要重新授权」。

## 引导浮窗（coach）

点击「去授权」会在**屏幕右侧**浮出一张引导卡（cu-v0 口径）：

- `Window.open` 命令式创建，`kind: "panel"` + `level: "floating"`，浮在系统设置之上；
- `focusable/activate/closeOnBlur` 全 false + `pointerEvents: "box-none"`：**不抢焦点**，
  用户可以在系统设置里直接点开关，卡片本身只有按钮接管点击；
- 位置由 `displays()` 的 `visibleBounds` 算出（贴右、不写死分辨率）；
- 卡片自己轮询探针，勾上的那一刻自动变绿。

两个踩过的坑，改动时注意：

1. **`sizeToContent: "height"` 会让应用启动即崩溃**：
   AppKit 在 `-[NSWindow _setFrameCommon:] ` 抛 ObjC 异常 → SIGABRT
   （`Surface::apply_batch` 里改 frame 时触发）。透明无边框面板用**固定高度 + 透明留白**。
2. **窗口高度要按最高的那种卡片给**（未授权那版更高），否则底部文案被裁掉。

## 授权流程的三个实机结论（2026-12-08 05:25）

这三条都是真机走查出来的，改 UI 时不要退回旧假设：

1. **主动请求过的应用也不一定出现在隐私列表里。**
   `CGRequestScreenCaptureAccess()` 实测返回 `Unknown` 且 `DB Action: None`
   ——既不弹窗也不把应用加进列表。所以引导文案必须同时给"列表里有 → 打开开关"
   和"列表里没有 → 点 ＋ 或从访达拖入"两条路径，不能假设它已自动出现。

2. **旧签名记录会让授权"看着勾了、实际没生效"。**
   换签名身份后，系统里那条记录仍占着应用名，但代码要求匹配不上新二进制，
   探针会一直 false。为此提供**一键「重置授权记录」**（`tccutil reset` 三项服务
   + 清空本地 submitted），重置后重新授权即可。

3. **私有面板深链要先用新式。**
   `com.apple.preference.security?Privacy_*` 在 macOS 26 会落到「隐私与安全性」根页；
   改用 `com.apple.settings.PrivacySecurity.extension?Privacy_*` 才能直接命中面板
   （已实测命中辅助功能/屏幕录制），旧式保留为兜底。

完整证据链见 [docs/macos-tcc-diagnosis.md](docs/macos-tcc-diagnosis.md)。

## 当前状态（2026-12-08 05:25）

- **已打包安装并跑通**：`/Applications/fde2e desk.app`（`dev.fde2e.desk`，Developer ID 签名，含图标）。
- 增量重打包 2–4 秒；Rust 模块变更后需重编 host 运行时（实测约 5 分钟）。
- 真机自检：三个 TCC 探针返回真实值、设备配置读取成功、状态机正确判定到向导页。
- 窗口经 CoreGraphics 枚举确认在屏：主窗 860×732（layer 0）、浮窗 460×480（layer 3 floating）。
- 界面已按截图走查修正：状态芯片语义色、去掉误导性进度条、浮窗贴右不遮挡、按钮主次归位。
- **已实测通过**：一键重置授权记录（tccutil 三连 + submitted 清空 + 界面回退待授权）、
  新式深链直接命中辅助功能面板、主窗口与浮窗都渲染出双路径引导卡。

### 2026-12-19：UI 迁移到 NSH-Solid-Glass

- 主窗口改为 SG `NativeShell`（授权 / 服务两页），coach 浮窗改为 SG `Card`/`Button`/`Alert`；
  删除手写 `PrimaryButton`/`SecondaryButton`、emerald/amber 色值与 shadcn class。
- `theme.solid-glass.json` / `nsh.json` / barrel / import gate / 主题等价测试已落地；
  `pnpm test:native-ui` 覆盖模型、编码、主题、路由、UI tone 映射、窗口约束与 import gate。
- **已覆盖**：本机 nsh 0.10.0 在临时副本（去掉 Rust 依赖 + stub native）上跑通
  `nsh check` / `nsh test` 3/3 / `nsh build`；CI macOS `native` job 用 0.10.1 跑
  `nsh check/test/build` 与 `install-app.sh --package-only`。
- **2026-12-31 实机走查通过**：Apple M1 / macOS 27.2.1 / nsh 0.10.1；主窗口服务页、
  授权页、coach 浮窗（浮于系统设置之上、不抢焦点）与托盘状态项均实机通过；
  Developer ID（kai liao `5ZB5F9Q2M9`）`--timestamp` 重签、公证 `Accepted`、staple 与
  `spctl`（accepted / Notarized Developer ID）全部通过。前后截图与证据见
  `docs/verification/desk-native-ui-solid-glass-2026-12-31/`。

### 必须保留的能力声明

`nsh.json` 的 `capabilities.windows` **不能省**：nsh 对窗口是 deny-by-default，
缺了它 `mount(<Window/>)` 会抛 `windows of the app's own are not granted by capabilities.windows`，
应用进程起来了但没有窗口——表现就是「看不到 app」。
## 已知边界

- 本机服务（`desk up`）作为应用的子进程运行，应用退出即停止；常驻/开机自启在后续版本提供。
- 已改用 Developer ID 签名，授权跨重打包保留；若退回 ad-hoc 则每次重打包都要重新授权（见上文）。
- 需要设备已注册（`~/.config/fde2e-desk/config.json`）才能在就绪页看到控制地址。