# macos-app-signing — Tasks

- [x] 1.1 新增 `apps/fde2e-desk/scripts/sign-notarize-app.sh`（凭据物化、临时钥匙串、深签、notarytool、staple、spctl、dmg、清扫）
- [x] 1.2 `install-app.sh`：Developer ID 重签补 `--timestamp`，支持 `CODESIGN_KEYCHAIN`；ad-hoc 不带 `--timestamp`
- [x] 1.3 `.github/workflows/release.yml` 新增 `mac-app` job（SIGNED/UNSIGNED 双态；artifact 上传 zip/dmg/SHA256SUMS）
- [x] 1.4 仓级 secrets 登记 `APPLE_NOTARY_ZIP_B64` / `APPLE_NOTARY_ZIP_PASS` / `APPLE_P12_PASS`
- [x] 1.5 文档：`apps/fde2e-desk/README.md` 更新签名与公证段
- [x] 1.6 本地验证：`APPLE_CREDENTIALS_DIR` 路径跑通签名+公证+staple+spctl（zip/dmg 双件 Accepted、staple validate、spctl accepted/Notarized Developer ID）；`openspec validate --all --strict` 12/12 通过；仓级 secrets 已登记
