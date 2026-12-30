# 严格运行验收工具收敛（harden-runtime-acceptance）

## Why

PR #39 的严格 24 小时验收工具（单调时钟覆盖、日志增量/轮转扫描、硬件编码连续性判定、packageSha256 产出、冻结脚本运行器与 WebDriver 入口）此前只存在于未合并分支。主分支现有 `verify-runtime-soak.mjs` 仍按墙钟判定，`audit-acceptance-criteria.mjs` 要求的字段与 `desk-public-rtc.mjs` 产出不一致，导致严格验收不可复现。用户已要求后续如需 24 小时严格验收要能复现，因此把已验证的工具收敛进 main，并用测试固定行为。

## What Changes

- 引入 `runtime-window-utils.mjs`（`windowCoverage` 与 `readLogDelta`）、`start-runtime-soak.mjs`、`run-runtime-soak.mjs`、`desk-webdriver-rtc.mjs`（Safari/Windows Chrome 入口）。
- 更新 `verify-runtime-soak.mjs`：墙钟与单调时钟（`elapsedSinceFirstSampleMs`）双覆盖、硬件编码连续性纳入 `passed`。
- 更新 `audit-acceptance-criteria.mjs`：单调窗口、健康/拓扑严格失败、静态桌面帧数不要求逐样本增长但要求窗口内有增长。
- `desk-public-rtc.mjs` 与 `desk-webdriver-rtc.mjs` 通过 `DESK_PACKAGE_TARBALL` 产生 `packageSha256`，与基线 tarball hash 对表。
- 更新 `watch-runtime-window.mjs` 记录单调 elapsed 与完整子进程枚举。
- 新增 `packages/agent/test/runtime-window.test.mjs` 回归测试（时间边界、日志扫描、单调覆盖、墙钟跳变拒绝、静态桌面）。

## Capabilities

### New Capabilities

- `runtime-acceptance`：严格运行验收的时间覆盖、日志扫描、硬件连续性、包哈希与浏览器证据一致性约束。

## Impact

- 影响脚本：`.agents/e2e/*`；测试：`packages/agent/test/runtime-window.test.mjs`；不影响运行时产品代码。
