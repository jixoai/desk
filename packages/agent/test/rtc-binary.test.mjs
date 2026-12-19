import assert from "node:assert/strict";
import { test } from "node:test";
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const { buildRtcArgs, resolveBridgeBinary } = await import("../dist/rtc.js");
const { cuStateDir } = await import("../dist/cu.js");

const exe = process.platform === "win32" ? "desk-rtc.exe" : "desk-rtc";

function makeExecutable(path) {
  mkdirSync(join(path, ".."), { recursive: true });
  writeFileSync(path, "");
  if (process.platform !== "win32") chmodSync(path, 0o755);
}

function layout() {
  const root = mkdtempSync(join(tmpdir(), "desk-rtc-bin-"));
  const here = join(root, "release", "dist");
  mkdirSync(here, { recursive: true });
  return { root, here, cleanup: () => rmSync(root, { recursive: true, force: true }) };
}

test("the packaged platform binary wins over a stale repo go/bin build", () => {
  const { root, here, cleanup } = layout();
  const packaged = join(root, "release", "bin", process.platform + "-" + process.arch, exe);
  const repoBuild = join(root, "go", "bin", exe);
  makeExecutable(packaged);
  makeExecutable(repoBuild);
  try {
    // 安装后的 CLI 是发布目录的软链，go/bin 会解析回仓库那份旧构建；
    // 若顺序反了，桥会拿着不认识的参数启动、静默回退 WebSocket。
    assert.equal(resolveBridgeBinary(here), packaged);
  } finally {
    cleanup();
  }
});

test("source layout still falls back to the repo go/bin build", () => {
  const { root, cleanup } = layout();
  const here = join(root, "packages", "agent", "src");
  mkdirSync(here, { recursive: true });
  const repoBuild = join(root, "go", "bin", exe);
  makeExecutable(repoBuild);
  try {
    assert.equal(resolveBridgeBinary(here), repoBuild);
  } finally {
    cleanup();
  }
});

test("no binary anywhere resolves to null instead of a bogus path", () => {
  const { here, cleanup } = layout();
  try {
    assert.equal(resolveBridgeBinary(here), null);
  } finally {
    cleanup();
  }
});

test("the bridge receives the same CU state root as desk-cu", () => {
  const args = buildRtcArgs({
    enginePort: 12345,
    token: "tok",
    listen: "127.0.0.1:18082",
    platform: "win32",
    stateDir: "C:\\state\\fde2e-desk",
    stunServers: "stun:stun.example.test:3478",
  });
  const index = args.indexOf("--state-dir");
  assert.notEqual(index, -1, "missing --state-dir");
  assert.equal(args[index + 1], "C:\\state\\fde2e-desk");
  assert.deepEqual(args.slice(0, 8), [
    "--engine-port", "12345",
    "--listen", "127.0.0.1:18082",
    "--platform", "win32",
    "--state-dir", "C:\\state\\fde2e-desk",
  ]);
});

test("the bridge state root honors DESK_CU_STATE_DIR like desk-cu", () => {
  const previous = process.env.DESK_CU_STATE_DIR;
  process.env.DESK_CU_STATE_DIR = "D:\\custom-state";
  try {
    assert.equal(cuStateDir(), "D:\\custom-state");
    const args = buildRtcArgs({
      enginePort: 1,
      token: null,
      listen: "127.0.0.1:1",
      platform: "win32",
      stateDir: cuStateDir(),
    });
    assert.equal(args[args.indexOf("--state-dir") + 1], "D:\\custom-state");
  } finally {
    if (previous === undefined) delete process.env.DESK_CU_STATE_DIR;
    else process.env.DESK_CU_STATE_DIR = previous;
  }
});