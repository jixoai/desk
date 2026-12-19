// 主窗口的页面路由：纯函数，不依赖 nsh / SG，供 App 与 Node 测试共用。
//
// 口径：
// - 两项主权限全部生效时进入「服务」页；
// - 权限被重置（不再全绿）时回到「授权」页；
// - 用户手动切到「授权」页复查时，不因为仍处于全绿而反复抢回「服务」。

export type PageId = "permissions" | "service";

export type PageMeta = {
  id: PageId;
  title: string;
  detail: string;
};

export const PAGES: readonly PageMeta[] = [
  { id: "permissions", title: "授权", detail: "辅助功能与屏幕录制" },
  { id: "service", title: "服务", detail: "托管与连接状态" },
];

/** 首帧该落在哪一页：权限已全绿就直接服务页，否则先走授权。 */
export function initialPage(allGranted: boolean): PageId {
  return allGranted ? "service" : "permissions";
}

/**
 * 探针快照变化后的页面：
 * - 从「未全绿」变成「全绿」且当前在授权页 → 自动进服务页（保留原来的自动流转）；
 * - 从「全绿」变成「未全绿」→ 回到授权页（重置授权后不再显示服务页）；
 * - 其余情况尊重用户当前页（手动回授权页复查不会被弹走）。
 */
export function routeFor(active: PageId, allGranted: boolean, previousAllGranted: boolean): PageId {
  if (allGranted && !previousAllGranted && active === "permissions") return "service";
  if (!allGranted && previousAllGranted) return "permissions";
  return active;
}
