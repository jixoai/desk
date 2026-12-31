# macos-app-signing Specification

## Purpose

Desk 原生 macOS 应用的 Developer ID 深签、公证（notarytool）、staple 与 spctl 验收，以及 CI 三件 Apple secrets 的 SIGNED/UNSIGNED 双态与凭据卫生约束。

## Requirements

### Requirement: 原生应用必须可复现地以 Developer ID 签名并公证

`apps/fde2e-desk/scripts/sign-notarize-app.sh` SHALL 在给定凭据（三件 secrets 或本地 `APPLE_CREDENTIALS_DIR`）时完成：临时 0700 凭据目录物化、随机密码临时钥匙串导入 p12、`codesign --force --options runtime --timestamp --sign <Developer ID>` 深签 `.app`（内嵌件先、外壳后）、`notarytool submit --wait` 公证 zip 与 dmg、`stapler staple/validate`、`spctl` 断言 `accepted` 且 `Notarized Developer ID`，并在退出（含失败）时删除临时钥匙串与凭据目录。key-id SHALL 从 `AuthKey_<ID>.p8` 文件名推导，issuer SHALL 从凭据包 README 解析或由 `APPLE_ISSUER` 提供；两者 MUST NOT 写入仓库。

#### Scenario: 三件 secrets 齐全时 CI 走签名公证全链

- **WHEN** `mac-app` job 检测到 `APPLE_NOTARY_ZIP_B64`、`APPLE_NOTARY_ZIP_PASS`、`APPLE_P12_PASS` 均存在
- **THEN** 它 SHALL 以 Developer ID 打包并签名、公证、staple，`spctl` 验收通过，产出 zip、dmg 与 `SHA256SUMS.txt` 附件

#### Scenario: 凭据缺失时降级为 ad-hoc 验证构建

- **WHEN** 三件 secrets 任一缺失
- **THEN** job SHALL 以 ad-hoc 身份完成打包与许可校验，输出明显的 warning 说明产物不可分发
- **AND** job 不得因缺少凭据而失败

### Requirement: 本地重签必须带安全时间戳

`install-app.sh` 的 `resign_app` 在签名身份为 Developer ID 时 SHALL 传 `--timestamp` 并保留既有 entitlements 与 hardened runtime 选项；ad-hoc 签名 MUST NOT 传 `--timestamp`。脚本 SHALL 支持通过 `CODESIGN_KEYCHAIN` 指定临时钥匙串。

#### Scenario: Developer ID 重签产生时间戳

- **WHEN** 以 `NSH_SIGN_IDENTITY="Developer ID Application: ..."` 运行 `install-app.sh --package-only`
- **THEN** 产物签名包含 `Timestamp=` 且 `codesign --verify --deep --strict` 通过

#### Scenario: ad-hoc 路径保持可用

- **WHEN** 以 `NSH_SIGN_IDENTITY=adhoc` 运行 `install-app.sh --package-only`
- **THEN** 产物以 ad-hoc 签名且不调用 `--timestamp`
