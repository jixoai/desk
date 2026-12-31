# desk-engine-kernel — Tasks

- [x] 1.1 vendor screen-relay fork（engine/viewer/protocol/许可）到 `engine/`，加 `--version`、`ENGINE_VERSION`、viewer 标题
- [x] 1.2 `apps/desk-engine`：Objective-C launcher（TCC 责任进程、控制口、engine-status/permissions 心跳）、Info.plist、entitlements、build/build-viewer/install 脚本
- [x] 1.3 agent 改造：删除 screen-relay CLI 依赖，macOS 走 desk-engine.app 控制口，其它平台直跑内置 relay-engine；token 轮换；kernelInfo/doctor/daemon/lan/service 更新
- [x] 1.4 `apps/fde2e-desk` 权限探针改读 desk-engine.app 快照，请求/重置/文案指向 desk-engine
- [x] 1.5 发布链路：`build-engine`、bundle 含内核、install-cli 去 screen-relay、test-package 内核冒烟、CI engine job、release.yml + sign-notarize 双 app
- [x] 1.6 测试/文档：agent 单测（engine-control 新测试、pause/engine-watch 适配）、README 三处
- [ ] 1.7 本地验证：编译内核并重启本机 desk 服务 ready；desk-engine.app 在 TCC 面板可见并确认权限归因到 dev.fde2e.engine；`openspec validate --all --strict` 通过
