// 编码准入策略的真断言：策略→环境变量→实况推导这条链不能靠肉眼。
import assert from "node:assert/strict";
import {
  CODECS,
  DEFAULT_POLICY,
  cycleAdmission,
  laneStates,
  migratePolicy,
  normalizePolicy,
  spendingCpu,
  toEnv,
} from "../src/codec-policy.ts";

let failures = 0;
function test(name, fn) {
  try {
    fn();
    console.log("ok   " + name);
  } catch (error) {
    failures += 1;
    console.log("FAIL " + name + "\n     " + String(error).split("\n")[0]);
  }
}

const lane = (codec, hardware, encoding = false, subscribers = null) => ({ codec, hardware, encoding, subscribers });
const M1 = [lane("hevc", true), lane("h264", true)];

test("默认只在免费资源上用，绝不动用 CPU", () => {
  assert.deepEqual(DEFAULT_POLICY, { av1: "hardware", hevc: "hardware", h264: "hardware" });
});

test("点击循环：只吃免费 → 肯付 CPU → 不用 → 回到起点", () => {
  assert.equal(cycleAdmission("hardware"), "always");
  assert.equal(cycleAdmission("always"), "never");
  assert.equal(cycleAdmission("never"), "hardware");
});

test("never 的编码不登记 lane", () => {
  const env = toEnv({ ...DEFAULT_POLICY, av1: "never" });
  assert.equal(env.DESK_CODEC, "hevc,h264");
  assert.equal(env.DESK_RTC_FORCE_CODECS, "");
});

test("always 的编码登记并强制提供（没有硬编也要有）", () => {
  const env = toEnv({ ...DEFAULT_POLICY, av1: "always" });
  assert.equal(env.DESK_CODEC, "av1,hevc,h264");
  assert.equal(env.DESK_RTC_FORCE_CODECS, "av1");
});

test("hardware 既不强制也不关闭：交给宿主能力决定", () => {
  const env = toEnv(DEFAULT_POLICY);
  assert.equal(env.DESK_CODEC, "av1,hevc,h264");
  assert.equal(env.DESK_RTC_FORCE_CODECS, "");
});

test("全关给空串，避免 agent 回落默认把 H.264 复活", () => {
  const env = toEnv({ av1: "never", hevc: "never", h264: "never" });
  assert.equal(env.DESK_CODEC, "");
  assert.equal(env.DESK_RTC_FORCE_CODECS, "");
});

test("实况区分硬编与软编，而不是只分开关", () => {
  // 宿主有硬编：即使策略肯付 CPU，也没理由烧 CPU。
  const withHardware = laneStates(DEFAULT_POLICY, [lane("av1", true), ...M1], true);
  assert.equal(withHardware.av1.available, true);
  assert.equal(withHardware.av1.mechanism, "hardware");
  assert.equal(withHardware.av1.reason, null);
});

test("肯付 CPU 但没有硬编时，实况是软编并标记出来", () => {
  const forced = laneStates({ ...DEFAULT_POLICY, av1: "always" }, [lane("av1", false), ...M1], true);
  assert.equal(forced.av1.available, true);
  assert.equal(forced.av1.mechanism, "software");
  assert.equal(spendingCpu({ ...DEFAULT_POLICY, av1: "always" }, [lane("av1", false), ...M1], true), true);
});

test("只吃免费资源又缺硬编：未启用，原因是缺编码器（不是被关掉）", () => {
  const states = laneStates(DEFAULT_POLICY, M1, true);
  assert.equal(states.av1.available, false);
  assert.equal(states.av1.reason, "no-encoder");
});

test("服务没跑时未启用，原因是未启动（不是缺编码器）", () => {
  const states = laneStates(DEFAULT_POLICY, [], false);
  assert.equal(states.av1.available, false);
  assert.equal(states.av1.reason, "not-running");
  assert.equal(states.h264.reason, "not-running");
});

test("被关掉的编码，即使宿主编好了也显示关闭", () => {
  const states = laneStates({ ...DEFAULT_POLICY, h264: "never" }, [lane("av1", true), ...M1], true);
  assert.equal(states.h264.available, false);
  assert.equal(states.h264.reason, "off");
});

test("策略开着、lane 已提供，但没人连接时 encoding 必须为 false", () => {
  // 这是本轮修的核心：灯跟着"有没有在编"走，不跟着"策略开没开"走。
  const idle = laneStates(DEFAULT_POLICY, M1, true);
  assert.equal(idle.hevc.available, true);
  assert.equal(idle.hevc.encoding, false);
});

test("只有桥观测到在产帧时 encoding 才为 true", () => {
  const busy = laneStates(DEFAULT_POLICY, [lane("hevc", true, true), lane("h264", true, false)], true);
  assert.equal(busy.hevc.encoding, true);
  assert.equal(busy.h264.encoding, false);
  // 同一条 lane：可用 ≠ 在编码。
  assert.equal(busy.h264.available, true);
});

test("老版本桥不报 encoding(null) 时按未编码处理，不谎称在工作", () => {
  const unknown = laneStates(DEFAULT_POLICY, [{ codec: "hevc", hardware: true, encoding: null }], true);
  assert.equal(unknown.hevc.available, true);
  assert.equal(unknown.hevc.encoding, false);
});

test("被关掉的编码无论桥报什么都算未启用", () => {
  const off = laneStates({ ...DEFAULT_POLICY, av1: "never" }, [lane("av1", true, true)], true);
  assert.equal(off.av1.available, false);
  assert.equal(off.av1.encoding, false);
  assert.equal(off.av1.reason, "off");
});

test("有人连着但画面静止：算在用，灯要亮", () => {
  // 这是用户明确要的那条：连接在，编码通道就被占用，不能显示成空闲。
  const states = laneStates(DEFAULT_POLICY, [lane("hevc", true, false, 1), lane("h264", true, false, 0)], true);
  assert.equal(states.hevc.inUse, true);
  assert.equal(states.hevc.encoding, false);
  assert.equal(states.hevc.viewers, 1);
  assert.equal(states.h264.inUse, false);
});

test("没人连 = 空闲，即使 lane 配置完好", () => {
  const states = laneStates(DEFAULT_POLICY, [lane("hevc", true, false, 0)], true);
  assert.equal(states.hevc.available, true);
  assert.equal(states.hevc.inUse, false);
});

test("引擎不报订阅者数时不猜在用", () => {
  const states = laneStates(DEFAULT_POLICY, [lane("hevc", true, false, null)], true);
  assert.equal(states.hevc.viewers, null);
  assert.equal(states.hevc.inUse, false);
});

test("多个 viewer 时显示数量", () => {
  const states = laneStates(DEFAULT_POLICY, [lane("hevc", true, false, 3)], true);
  assert.equal(states.hevc.viewers, 3);
  assert.equal(states.hevc.inUse, true);
});

test("旧档位会被迁移成新语义", () => {
  assert.equal(migratePolicy({ av1: "manual" }).av1, "always");
  assert.equal(migratePolicy({ av1: "auto" }).av1, "hardware");
  assert.equal(migratePolicy({ av1: "off" }).av1, "never");
  assert.equal(migratePolicy(null).av1, "hardware");
});

test("非法值回落为只吃免费资源", () => {
  assert.deepEqual(normalizePolicy({ av1: "bogus" }), DEFAULT_POLICY);
});

test("每个编码都有可显示的取舍说明", () => {
  for (const meta of CODECS) {
    assert.ok(meta.label.length > 0);
    assert.ok(meta.tradeoff.length > 0);
  }
  assert.deepEqual(CODECS.map((meta) => meta.id), ["av1", "hevc", "h264"]);
});

if (failures > 0) {
  console.log("\n失败 " + failures + " 项");
  process.exit(1);
}
console.log("\n全部通过");
