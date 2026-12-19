// 引导浮窗的打开/关闭（命令式，nsh 的 Window.open）。
//
// 为什么不把两个 <Window> 放进同一棵树：nsh 的窗口根节点就是 <Window>，
// 多窗口的官方入口是 Window.open(component, options)。放在一个 <View> 里
// 会走到未定义路径（实测宿主段错误）。

import { displays, Window } from "nsh/desktop";
import type { WindowRef } from "nsh/desktop";
import { CoachCard } from "./CoachCard";

let coach: WindowRef | null = null;

/**
 * 浮窗落在主显示器可见区域的右侧。
 *
 * 为什么不居中：系统设置通常在屏幕中间，浮窗居中会正好压住用户要点的那个开关。
 * cu-v0 的口径也是"贴着操作区旁边"，不挡视线。
 * 用 visibleBounds 而不是写死 1920：外接屏、缩放、Dock 位置都会变。
 */
function rightSidePosition(): { x: number; y: number } {
  const list = displays();
  const target = list.find((item) => item.primary) ?? (list.length > 0 ? list[0] : null);
  if (target === null) return { x: 120, y: 120 };
  const area = target.visibleBounds;
  const width = 460;
  const margin = 40;
  const x = area.origin.x + area.size.width - width - margin;
  const y = area.origin.y + Math.max(80, Math.round(area.size.height * 0.12));
  // 位置必须是有限数：NaN / ±Infinity 会让 AppKit 设 frame 时抛 ObjC 异常直接 abort
  if (!Number.isFinite(x) || !Number.isFinite(y)) return { x: 120, y: 120 };
  return { x: Math.round(x), y: Math.round(y) };
}

/** 浮窗属性：置顶、透明、无边框、不抢焦点；只有卡片本身接管点击。 */
export function openCoachWindow(): void {
  if (coach !== null) return;
  coach = Window.open(() => <CoachCard />, {
    id: "coach",
    kind: "panel",
    // 高度给足：卡片内容随状态变化（未授权那版更高），
    // 而窗口是透明的，富余的高度看不见，不会露出空白。
    // 不用 sizeToContent："height" —— 实测它让 AppKit 设 frame 时抛 ObjC 异常 abort。
    // 固定 min=max：nsh.json 的 window.minSize 只服务首个主窗口，coach 不能
    // 被主窗口的 760×560 约束夹住。
    defaultSize: { width: 460, height: 480 },
    minSize: { width: 460, height: 480 },
    maxSize: { width: 460, height: 480 },
    resizable: false,
    defaultPosition: rightSidePosition(),
    level: "floating",
    transparent: true,
    frame: "none",
    titleBar: { style: "hidden" },
    pointerEvents: "box-none",
    movable: true,
    focusable: false,
    activate: false,
    closeOnBlur: false,
    shadow: false,
    taskbar: false,
  });
  coach.on("close", () => {
    coach = null;
  });
}

export function closeCoachWindow(): void {
  if (coach === null) return;
  coach.close();
  coach = null;
}
