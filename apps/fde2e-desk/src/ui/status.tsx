// Solid Glass 的 Badge/Dot 在创建时读取 tone（组件体只运行一次），所以
// 运行中变化的状态不能直接传 tone：那样只会画出挂载时的颜色。
//
// 这里按 tone 分支挂载静态 tone 的 SG 组件；状态变化时 If 换一支，新组件
// 以正确的 tone 创建。没有重画控件，也没有本地颜色/圆角覆盖。

import { Badge, Dot } from "./solid-glass";
import type { BadgeTone, DotTone } from "../ui-state";

export function ToneDot(props: { tone: () => DotTone }) {
  return (
    <>
      <If when={props.tone() === "ok"}><Dot tone="ok" /></If>
      <If when={props.tone() === "warn"}><Dot tone="warn" /></If>
      <If when={props.tone() === "bad"}><Dot tone="bad" /></If>
      <If when={props.tone() === "busy"}><Dot tone="busy" /></If>
      <If when={props.tone() === "muted"}><Dot tone="muted" /></If>
    </>
  );
}

export function StatusBadge(props: {
  tone: () => BadgeTone;
  label: () => string;
  size?: "sm" | "md";
  dot?: boolean;
}) {
  const branch = (tone: BadgeTone) => (
    <If when={props.tone() === tone}>
      <Badge tone={tone} label={props.label()} size={props.size} dot={props.dot} />
    </If>
  );
  return (
    <>
      {branch("default")}
      {branch("secondary")}
      {branch("outline")}
      {branch("destructive")}
      {branch("success")}
      {branch("warning")}
    </>
  );
}
