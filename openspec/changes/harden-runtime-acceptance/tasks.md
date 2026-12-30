# harden-runtime-acceptance — Tasks

- [x] 1.1 迁入 `runtime-window-utils.mjs`、`start-runtime-soak.mjs`、`run-runtime-soak.mjs`、`desk-webdriver-rtc.mjs`
- [x] 1.2 `verify-runtime-soak.mjs` 加单调时钟覆盖与硬件连续性；`audit-acceptance-criteria.mjs` 同步单调与静态桌面判定
- [x] 1.3 `desk-public-rtc.mjs` / `desk-webdriver-rtc.mjs` 通过 `DESK_PACKAGE_TARBALL` 产出 `packageSha256`
- [x] 1.4 `watch-runtime-window.mjs` 记录 `elapsedSinceFirstSampleMs` 与完整子进程枚举
- [x] 1.5 新增 `packages/agent/test/runtime-window.test.mjs`；`node --test` 5/5 通过；`openspec validate --all --strict` 通过
