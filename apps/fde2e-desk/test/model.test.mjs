// 向导状态机的真断言：直接跑 src/model.ts（纯 TS，无 nsh 依赖）。
// 覆盖 fde2e-cu-v0 定稿的 UX 口径，防止后续改动把"已提交即推进""全绿不给重启"弄丢。
import assert from "node:assert/strict";
import {
  MAIN_STEPS,
  allGranted,
  allResolved,
  inputMonitoringGranted,
  needsRestart,
  nextStepId,
  progressPercent,
  prunedSubmitted,
  stepState,
} from "../src/model.ts";

const probe = (ax, sr, im = 2) => ({ accessibility: ax, screenRecording: sr, inputMonitoring: im });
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

test("初始：两个主步骤都待授权，下一步是辅助功能", () => {
  const p = probe(false, false);
  assert.deepEqual(MAIN_STEPS, ["accessibility", "screen_recording"]);
  assert.equal(stepState(p, [], "accessibility"), "pending");
  assert.equal(nextStepId(p, []), "accessibility");
  assert.equal(progressPercent(p, []), 0);
  assert.equal(allResolved(p, []), false);
});

test("已提交即推进：辅助功能提交后，下一步立刻变成屏幕录制", () => {
  const p = probe(false, false);
  assert.equal(stepState(p, ["accessibility"], "accessibility"), "submitted");
  assert.equal(nextStepId(p, ["accessibility"]), "screen_recording");
  assert.equal(progressPercent(p, ["accessibility"]), 50);
});

test("两步都提交但探针未确认：收敛且要求重启，但绝不假装已授权", () => {
  const p = probe(false, false);
  const submittedIds = ["accessibility", "screen_recording"];
  assert.equal(allResolved(p, submittedIds), true);
  assert.equal(allGranted(p), false);
  assert.equal(needsRestart(p, submittedIds), true);
  assert.equal(progressPercent(p, submittedIds), 100);
});

test("重启后全绿：不给重启 CTA", () => {
  const p = probe(true, true);
  const submittedIds = ["accessibility", "screen_recording"];
  assert.equal(allGranted(p), true);
  assert.equal(allResolved(p, submittedIds), true);
  assert.equal(needsRestart(p, submittedIds), false);
});

test("只提交一步未全收敛：不显示重启", () => {
  const p = probe(false, false);
  assert.equal(needsRestart(p, ["accessibility"]), false);
});

test("输入监控缺失绝不阻断主流程", () => {
  const p = probe(false, false, 1);
  assert.equal(nextStepId(p, []), "accessibility");
  assert.equal(allResolved(p, []), false);
  assert.equal(inputMonitoringGranted(p), false);
  assert.equal(inputMonitoringGranted(probe(false, false, 0)), true);
});

test("重启后复查：仍未生效的项要退回待授权，否则流程卡死", () => {
  const p = probe(true, false);
  const submittedIds = ["accessibility", "screen_recording"];
  // 辅助功能已生效、屏幕录制没生效（例如系统里勾的是旧版本应用）
  assert.deepEqual(prunedSubmitted(p, submittedIds), ["accessibility"]);
  // 摘掉后，流程必须重新指向那一项，引导卡片才有机会再出现
  assert.equal(nextStepId(p, prunedSubmitted(p, submittedIds)), "screen_recording");
  // 两项都仍在时 nextStepId 是 null（这正是"卡死"的形态）
  assert.equal(nextStepId(p, submittedIds), null);
  // 已生效的项不会被误删
  assert.deepEqual(prunedSubmitted(probe(true, true), submittedIds), submittedIds);
});

console.log(cases.join("\n"));
console.log("\n" + cases.filter((line) => line.startsWith("ok")).length + "/" + cases.length + " passed");
