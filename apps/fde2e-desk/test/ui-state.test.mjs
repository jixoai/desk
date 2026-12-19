// UI 状态 → SG tone 的纯断言：颜色语义不能再回到手写 emerald/amber。
import assert from "node:assert/strict";
import { DEFAULT_POLICY, laneStates } from "../src/codec-policy.ts";
import {
  admissionPresentation,
  inputMonitoringPresentation,
  lanePresentation,
  servicePresentation,
  stepPresentation,
} from "../src/ui-state.ts";

const cases = [];
function test(name, fn) {
  try {
    fn();
    cases.push("ok   " + name);
  } catch (error) {
    cases.push("FAIL " + name + " -> " + error.message);
    process.exitCode = 1;
  }
}

test("授权步骤：已授权/待重启/待授权映射到 success/warning/secondary", () => {
  assert.deepEqual(stepPresentation("granted"), { label: "已授权", dot: "ok", badgeTone: "success", action: "查看" });
  assert.deepEqual(stepPresentation("submitted"), { label: "待重启生效", dot: "warn", badgeTone: "warning", action: "去设置" });
  assert.deepEqual(stepPresentation("pending"), { label: "待授权", dot: "muted", badgeTone: "secondary", action: "去设置" });
});

test("输入监控是可选随行项：已开/未开只影响自己的状态", () => {
  assert.equal(inputMonitoringPresentation(true).dot, "ok");
  assert.equal(inputMonitoringPresentation(true).badgeTone, "success");
  assert.equal(inputMonitoringPresentation(false).dot, "muted");
  assert.equal(inputMonitoringPresentation(false).badgeTone, "secondary");
  assert.ok(inputMonitoringPresentation(false).detail.includes("不影响远程操作"));
});

test("编码实况：正在产帧且硬编是 ok/success", () => {
  const state = laneStates(DEFAULT_POLICY, [{ codec: "hevc", hardware: true, encoding: true, subscribers: 1 }], true).hevc;
  const view = lanePresentation(state);
  assert.equal(view.text, "正在编码 · 硬编");
  assert.equal(view.dot, "ok");
  assert.equal(view.badgeTone, "success");
});

test("编码实况：软编用 warning，提醒正在花 CPU", () => {
  const state = laneStates({ ...DEFAULT_POLICY, hevc: "always" }, [{ codec: "hevc", hardware: false, encoding: true, subscribers: 1 }], true).hevc;
  const view = lanePresentation(state);
  assert.equal(view.text, "正在编码 · 软编");
  assert.equal(view.dot, "warn");
  assert.equal(view.badgeTone, "warning");
});

test("编码实况：有人连但画面静止仍显示使用中，不冒充产帧", () => {
  const state = laneStates(DEFAULT_POLICY, [{ codec: "hevc", hardware: true, encoding: false, subscribers: 2 }], true).hevc;
  const view = lanePresentation(state);
  assert.equal(view.text, "使用中 2 · 硬编");
  assert.equal(view.dot, "ok");
  assert.equal(view.badgeTone, "success");
});

test("编码实况：可用但没人用是空闲，不用绿色冒充在干活", () => {
  const state = laneStates(DEFAULT_POLICY, [{ codec: "hevc", hardware: true, encoding: false, subscribers: 0 }], true).hevc;
  const view = lanePresentation(state);
  assert.equal(view.text, "已启用 · 空闲 · 硬编");
  assert.equal(view.dot, "muted");
  assert.equal(view.badgeTone, "secondary");
});

test("未启用的三种原因都走 muted，不混用 warning", () => {
  const off = laneStates({ ...DEFAULT_POLICY, hevc: "never" }, [], true).hevc;
  const noEncoder = laneStates(DEFAULT_POLICY, [], true).hevc;
  const notRunning = laneStates(DEFAULT_POLICY, [], false).hevc;
  assert.deepEqual(lanePresentation(off), { text: "未启用 · 已关闭", dot: "muted", badgeTone: "secondary" });
  assert.deepEqual(lanePresentation(noEncoder), { text: "未启用 · 缺硬编", dot: "muted", badgeTone: "secondary" });
  assert.deepEqual(lanePresentation(notRunning), { text: "未启用 · 服务未启动", dot: "muted", badgeTone: "secondary" });
});

test("准入策略：仅硬编/允许软编/不使用", () => {
  assert.deepEqual(admissionPresentation("hardware"), { label: "仅硬编", badgeTone: "secondary" });
  assert.deepEqual(admissionPresentation("always"), { label: "允许软编", badgeTone: "warning" });
  assert.deepEqual(admissionPresentation("never"), { label: "不使用", badgeTone: "outline" });
});

test("服务状态：在线/无主实例/未启动", () => {
  assert.deepEqual(servicePresentation(true, false), { label: "服务在线", dot: "ok", badgeTone: "success" });
  assert.deepEqual(servicePresentation(false, true), { label: "无主实例", dot: "warn", badgeTone: "warning" });
  assert.deepEqual(servicePresentation(false, false), { label: "服务未启动", dot: "muted", badgeTone: "secondary" });
});

console.log(cases.join("\n"));
console.log("\n" + cases.filter((line) => line.startsWith("ok")).length + "/" + cases.length + " passed");
