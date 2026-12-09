import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtempSync, rmSync, writeFileSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

// 用临时目录模拟 stateDir：XDG_STATE_HOME 决定 paths.stateDir()。
const dir = mkdtempSync(join(tmpdir(), "desk-pause-"));
process.env.XDG_STATE_HOME = dir;

const { readPauseState, writePauseState } = await import("../dist/pause.js");

test("默认未暂停", () => {
  const state = readPauseState();
  assert.equal(state.paused, false);
  assert.equal(state.since, null);
});

test("写入暂停后能读回，并记录时间", () => {
  const written = writePauseState(true);
  assert.equal(written.paused, true);
  assert.ok(written.since !== null);
  const read = readPauseState();
  assert.equal(read.paused, true);
  assert.equal(read.since, written.since);
});

test("恢复后回到未暂停", () => {
  writePauseState(false);
  assert.equal(readPauseState().paused, false);
});

test("坏文件按未暂停处理——不能把设备锁死在暂停里", () => {
  // 这条是最重要的：暂停态读坏时若按「暂停」处理，用户没有任何入口能恢复。
  const path = join(dir, "fde2e-desk", "reconnect-paused.json");
  writeFileSync(path, "{ this is not json");
  const state = readPauseState();
  assert.equal(state.paused, false);
  assert.equal(state.since, null);
});

test("paused 不是布尔 true 时也按未暂停", () => {
  const path = join(dir, "fde2e-desk", "reconnect-paused.json");
  writeFileSync(path, JSON.stringify({ paused: "yes" }));
  assert.equal(readPauseState().paused, false);
});

test("清理临时目录", () => {
  rmSync(dir, { recursive: true, force: true });
  assert.equal(existsSync(dir), false);
});
