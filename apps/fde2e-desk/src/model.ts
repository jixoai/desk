// 两步授权向导的纯状态模型：不碰系统、不碰视图，界面与测试共用同一份判定。
//
// 口径沿用 fde2e-cu-v0 定稿的 UX（Owner 原话：不要 1/2/3，让我能直接下一步，
// 我全部做完再重启）：
// - 两个主步骤：辅助功能、屏幕录制；输入监控是可选随行项，不占步骤、不阻断；
// - 已提交即推进：在系统设置勾完，探针在重启前看不见（stale），所以"已提交"
//   算推进，但显示"待重启生效"、绝不装成已授权；
// - 只有存在"已提交但探针未确认"时才给重启；主步骤全绿时绝不显示重启。

export type PermissionId = "accessibility" | "screen_recording";

export const MAIN_STEPS: readonly PermissionId[] = ["accessibility", "screen_recording"];

/** 系统探针的一次快照。 */
export type Probe = {
  accessibility: boolean;
  screenRecording: boolean;
  /** 输入监控：0 已授权 / 1 被拒 / 2 未决定。 */
  inputMonitoring: number;
};

export type StepState = "granted" | "submitted" | "pending";

export type StepMeta = { title: string; what: string; why: string };

export const STEP_META: Record<PermissionId, StepMeta> = {
  accessibility: {
    title: "辅助功能",
    what: "把键鼠事件送进这台 Mac",
    why: "远程操作靠 desk-engine 模拟真实输入事件。没有它，看得到画面但点不动。",
  },
  screen_recording: {
    title: "屏幕录制",
    what: "读取屏幕画面并编码成视频流",
    why: "引擎壳 desk-engine（dev.fde2e.engine）通过系统录屏接口取画面，这是整条链路的画面来源。",
  },
};

export function grantedOf(probe: Probe, id: PermissionId): boolean {
  return id === "accessibility" ? probe.accessibility : probe.screenRecording;
}

export function stepState(probe: Probe, submitted: readonly string[], id: PermissionId): StepState {
  if (grantedOf(probe, id)) return "granted";
  return submitted.indexOf(id) >= 0 ? "submitted" : "pending";
}

/** 当前该做的主步骤；已提交的先跳过，让流程继续往前走。 */
/**
 * 复查时的修剪：只留下探针已确认的项。
 *
 * 为什么需要：`submitted` 是乐观状态且会落盘。如果某项"提交了却始终没生效"
 * （典型原因：系统里勾的是旧版本应用），而它还留在 `submitted` 里，
 * `nextStepId` 就会恒为 null —— 引导卡片再也不会出现，用户被卡死在"还差重启一次"。
 * 重启后的复查必须把它摘掉，流程才会退回"待授权"。
 */
export function prunedSubmitted(probe: Probe, submitted: readonly string[]): string[] {
  return submitted.filter((id) => grantedOf(probe, id as PermissionId));
}

export function nextStepId(probe: Probe, submitted: readonly string[]): PermissionId | null {
  for (const id of MAIN_STEPS) {
    if (stepState(probe, submitted, id) === "pending") return id;
  }
  return null;
}

/** 主步骤全部离开 pending（已授权或已提交）。 */
export function allResolved(probe: Probe, submitted: readonly string[]): boolean {
  return MAIN_STEPS.every((id) => stepState(probe, submitted, id) !== "pending");
}

/** 主步骤全部被探针确认。 */
export function allGranted(probe: Probe): boolean {
  return MAIN_STEPS.every((id) => grantedOf(probe, id));
}

/** 需要重启生效：已收敛，但有提交还没被探针确认。 */
export function needsRestart(probe: Probe, submitted: readonly string[]): boolean {
  return allResolved(probe, submitted) && !allGranted(probe);
}

export function progressPercent(probe: Probe, submitted: readonly string[]): number {
  const done = MAIN_STEPS.filter((id) => stepState(probe, submitted, id) !== "pending").length;
  return Math.round((done / MAIN_STEPS.length) * 100);
}

/** 输入监控是可选能力：只在"已授权 / 未开"两态之间表达，缺失不阻断流程。 */
export function inputMonitoringGranted(probe: Probe): boolean {
  return probe.inputMonitoring === 0;
}