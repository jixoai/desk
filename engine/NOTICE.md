# desk engine 内核来源

本目录（`engine/`）是 desk 自有远程桌面采集/编码内核，移植自
`jixoai/screen-relay` 的 `fork/hevc-lanes` 分支（上游 `vercel-labs/screen-relay`
v0.2.0 的 Apache-2.0 许可），移植基线提交 `ac44b348deae5809c47c7fb75c1d5c4711f8486f`。

本地变更（相对该基线，仅 desk 需要的最小改动）：

- `src/engine/server/config.cpp`：新增 `--version`（读取编译期 `RELAY_ENGINE_VERSION`）。
- `Makefile`：新增 `ENGINE_VERSION` 变量并把版本编进二进制。
- `viewer/index.html`：页面标题改为 `fde2e desk`。

许可与第三方声明见同目录 `LICENSE`、`LICENSES/` 与 `THIRD-PARTY-NOTICES.md`。
