# macOS 应用签名与公证（macos-app-signing）

## Why

Desk 原生应用（`fde2e desk.app`）的 README 已写明 Developer ID 重签与公证顺序，但实际链路不完整：`apps/fde2e-desk/scripts/install-app.sh` 的 `resign_app` 不带 `--timestamp`（Developer ID 需要安全时间戳，ad-hot 不支持）；仓库没有公证/stapling 脚本；CI `native` job 只用 `NSH_SIGN_IDENTITY=adhoc` 验证打包，没有任何签名、公证或 `spctl` 断言。

主仓已有 Apple 公证凭据加密包 `apple-notary-credentials-20261022.zip`（`.env.team` 有 `APPLE_NOTARY_ZIP_PASS` / `APPLE_P12_PASS`），CU 项目（`fde2e-cu-v0/.github/workflows/mac-build-tauri.yml`）已跑通「三件 secrets → 0700 临时目录物化 → 随机密码临时钥匙串 → 深签 → notarytool 双件提交 → staple → spctl 断言 → job 尾清扫」这条链路。Desk 复用同一套凭据与流程，避免凭据重复建设、签名身份与公证口径漂移。

## What Changes

- 新增 `apps/fde2e-desk/scripts/sign-notarize-app.sh`：把凭据（`APPLE_NOTARY_ZIP_B64`/`APPLE_NOTARY_ZIP_PASS`/`APPLE_P12_PASS` 三件，或本地已解压的 `APPLE_CREDENTIALS_DIR`）物化到 0700 临时目录，导入随机密码临时钥匙串，按 `sidecar → app` 顺序用 Developer ID + `--options runtime --timestamp` 深签 `.app`，`ditto` 打包 zip，`notarytool submit --wait --key/--key-id/--issuer` 公证，`stapler staple/validate`，`spctl` 断言 `accepted / Notarized Developer ID`，再重建并公证 `dmg`，最后清理临时钥匙串与凭据目录。key-id 从 p8 文件名推导，issuer 从 zip 内 README 解析，均不落库。
- `apps/fde2e-desk/scripts/install-app.sh`：Developer ID 重签补 `--timestamp`；支持 `CODESIGN_KEYCHAIN`（CI 临时钥匙串）与 `NSH_SIGN_IDENTITY` 覆盖；ad-hoc 路径保持不带 `--timestamp`。
- `.github/workflows/release.yml` 新增 `mac-app` job（`push tags v*` 与 `workflow_dispatch`）：按三件 secrets 是否齐全判定 SIGNED/UNSIGNED 双态（与 CU 同口径，缺凭据打 warning 不红跑），SIGNED 路径调用上述脚本产出签名公证的 zip+dmg 与 SHA256SUMS 作为 workflow artifact；UNSIGNED 路径只做 ad-hoc 打包验证。
- 仓级 secrets：`APPLE_NOTARY_ZIP_B64`、`APPLE_NOTARY_ZIP_PASS`、`APPLE_P12_PASS`（与 CU 同名同义；值来自主仓加密 zip 与 `.env.team`）。
- 文档：`apps/fde2e-desk/README.md` 补「签名与公证（本地/CI）」段，指针到 `fde2e-release` 与 CU 先例。

## Capabilities

### New Capabilities

- `macos-app-signing`：Desk macOS 原生应用的 Developer ID 签名、公证、staple 与 spctl 验收约束，以及 CI 双态凭据纪律。

## Impact

- 影响文件：`apps/fde2e-desk/scripts/install-app.sh`、新增 `apps/fde2e-desk/scripts/sign-notarize-app.sh`、`apps/fde2e-desk/README.md`、`.github/workflows/release.yml`。
- 不改变运行时代码、npm 发布、Docker 镜像、远程桌面协议。
- 聚合仓 `fde2e-releases` 的 `desk-v<ver>` 上架与 catalog 规则不在本 change 范围（需另开 change 改 `apps-catalog/scripts/sync-from-releases.mjs` 的 PRODUCTS/ASSET_RULES）。
