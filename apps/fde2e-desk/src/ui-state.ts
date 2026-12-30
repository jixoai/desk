// UI 状态到 Solid Glass tone 的纯映射：不依赖 nsh 运行时，Node 测试可直接跑。
//
// 原实现把 emerald/amber 直接写进 class。这里把"状态语义"与"视觉 tone"分开：
// 业务判定仍由 model.ts / codec-policy.ts 负责，本文件只决定 SG 的 tone 词汇。

import type { Admission, LaneState } from "./codec-policy";
import type { StepState } from "./model";

export type BadgeTone = "default" | "secondary" | "outline" | "destructive" | "success" | "warning";
export type DotTone = "ok" | "warn" | "bad" | "muted" | "busy";

export type StepPresentation = {
  label: string;
  dot: DotTone;
  badgeTone: BadgeTone;
  action: string;
};

/** 授权步骤：已授权 / 待重启生效 / 待授权。 */
export function stepPresentation(state: StepState): StepPresentation {
  if (state === "granted") {
    return { label: "已授权", dot: "ok", badgeTone: "success", action: "查看" };
  }
  if (state === "submitted") {
    return { label: "待重启生效", dot: "warn", badgeTone: "warning", action: "去设置" };
  }
  return { label: "待授权", dot: "muted", badgeTone: "secondary", action: "去设置" };
}

export type LanePresentation = {
  text: string;
  dot: DotTone;
  badgeTone: BadgeTone;
};

/**
 * 编码 lane 实况：灯只回答"此刻在不在产帧/被占用"，
 * 不跟着策略开关走；软编用 warning tone 提醒正在花 CPU。
 */
export function lanePresentation(state: LaneState): LanePresentation {
  const mechanismWord = state.mechanism === "hardware" ? "硬编" : state.mechanism === "software" ? "软编" : "";
  const suffix = mechanismWord === "" ? "" : " · " + mechanismWord;
  const active = state.mechanism === "software"
    ? { dot: "warn" as const, badgeTone: "warning" as const }
    : { dot: "ok" as const, badgeTone: "success" as const };
  if (state.encoding) {
    return { text: "正在编码" + suffix, ...active };
  }
  if (state.inUse) {
    const count = state.viewers === null ? "" : " " + String(state.viewers);
    return { text: "使用中" + count + suffix, ...active };
  }
  if (state.available) {
    return { text: "已启用 · 空闲" + suffix, dot: "muted", badgeTone: "secondary" };
  }
  switch (state.reason) {
    case "off":
      return { text: "未启用 · 已关闭", dot: "muted", badgeTone: "secondary" };
    case "no-encoder":
      return { text: "未启用 · 缺硬编", dot: "muted", badgeTone: "secondary" };
    default:
      return { text: "未启用 · 服务未启动", dot: "muted", badgeTone: "secondary" };
  }
}

export type AdmissionPresentation = { label: string; badgeTone: BadgeTone };

/** 准入策略：仅硬编 / 允许软编（要付 CPU，warning）/ 不使用。 */
export function admissionPresentation(admission: Admission): AdmissionPresentation {
  if (admission === "always") return { label: "允许软编", badgeTone: "warning" };
  if (admission === "never") return { label: "不使用", badgeTone: "outline" };
  return { label: "仅硬编", badgeTone: "secondary" };
}

export type InputMonitoringPresentation = { label: string; dot: DotTone; badgeTone: BadgeTone; detail: string };

/** 输入监控是可选随行项：不阻断主流程，只表达已开/未开。 */
export function inputMonitoringPresentation(granted: boolean): InputMonitoringPresentation {
  return granted
    ? { label: "输入监控", dot: "ok", badgeTone: "success", detail: "已随面板授权，快捷键捕获可用。" }
    : { label: "输入监控", dot: "muted", badgeTone: "secondary", detail: "未开启不影响远程操作，只是本机快捷键捕获不可用。" };
}

export type ServicePresentation = { label: string; dot: DotTone; badgeTone: BadgeTone };

/** 服务状态：launchd 托管在线 / 有手动实例 / 未启动。 */
export function servicePresentation(running: boolean, external: boolean): ServicePresentation {
  if (running) return { label: "服务在线", dot: "ok", badgeTone: "success" };
  if (external) return { label: "无主实例", dot: "warn", badgeTone: "warning" };
  return { label: "服务未启动", dot: "muted", badgeTone: "secondary" };
}
