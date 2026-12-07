// 授权引导浮窗的内容卡（cu-v0 的 coach 口径）。
//
// 它在系统设置之上浮动，但**不抢焦点**（窗口 focusable/activate 均为 false），
// 所以用户可以直接按卡上的指引操作，不用在应用和设置之间来回切。
// 卡片自己轮询探针：勾上的那一刻状态自己变绿，不需要用户再点「重新检测」。

import { Text, View } from "nsh";
import { Button } from "nsh/base";
import { STEP_META, allGranted, grantedOf, nextStepId } from "./model";
import type { PermissionId } from "./model";
import { closeCoachWindow } from "./coach-window";
import {
  coachStep,
  openPane,
  probe,
  requestPermission,
  revealApp,
  submitted,
} from "./shell";

const PANE: Record<PermissionId, string> = {
  accessibility: "系统设置 › 隐私与安全性 › 辅助功能",
  screen_recording: "系统设置 › 隐私与安全性 › 屏幕录制",
};

function CardButton(props: { label: string; primary?: boolean; onPress: () => void }) {
  return (
    <Button onPress={props.onPress}>
      <View
        class={
          "px-3 py-1.5 rounded-md " +
          (props.primary === true ? "bg-primary" : "border border-border")
        }
      >
        <Text
          class={
            "text-xs font-medium " +
            (props.primary === true ? "text-primary-foreground" : "text-foreground")
          }
        >
          {props.label}
        </Text>
      </View>
    </Button>
  );
}

export function CoachCard() {
  const id = (): PermissionId =>
    coachStep() === "screen_recording" ? "screen_recording" : "accessibility";
  const granted = (): boolean => grantedOf(probe(), id());
  const meta = (): { title: string; what: string; why: string } => STEP_META[id()];
  const remaining = (): PermissionId | null => nextStepId(probe(), submitted());

  return (
    <View class="w-full h-full p-2 items-center justify-center">
      <View
        class="flex flex-col gap-3 w-full p-4 rounded-xl border border-border bg-card"
        style={{ maxWidth: 420 }}
      >
        <View class="flex flex-row items-center gap-2">
          <Text class="text-xs text-muted-foreground flex-1">{PANE[id()]}</Text>
          <Button onPress={() => { closeCoachWindow(); }}>
            <View class="px-1.5 py-0.5 rounded-md bg-muted">
              <Text class="text-xs text-muted-foreground">收起</Text>
            </View>
          </Button>
        </View>

        <View class="flex flex-col gap-1">
          <Text class="text-base font-semibold text-foreground">
            {granted() ? meta().title + " 已授权" : "开启「" + meta().title + "」"}
          </Text>
          <Text class="text-xs text-muted-foreground">
            {granted() ? "这项已经生效，可以继续下一步。" : meta().why}
          </Text>
        </View>

        {granted() ? null : (
          <View class="flex flex-col gap-2 p-3 rounded-lg bg-muted">
            <Text class="text-xs font-medium text-foreground">列表里已经有 fde2e desk：打开它右边的开关。</Text>
            <View class="h-px bg-border" />
            <Text class="text-xs font-medium text-foreground">列表里没有它：</Text>
            <Text class="text-xs text-muted-foreground">
              · 点列表下方的「＋」，选择「应用程序」里的 fde2e desk；
            </Text>
            <Text class="text-xs text-muted-foreground">
              · 或者点下面的「在访达中显示」，把访达里的 fde2e desk 直接拖进列表。
            </Text>
          </View>
        )}

        <View class="flex flex-row flex-wrap gap-2">
          {granted() ? (
            <CardButton
              label={allGranted(probe()) ? "全部完成" : "继续下一项"}
              primary
              onPress={() => {
                const next = remaining();
                if (next === null) {
                  closeCoachWindow();
                } else {
                  requestPermission(next);
                }
              }}
            />
          ) : (
            <CardButton label="打开设置面板" primary onPress={() => { openPane(id()); }} />
          )}
          {granted() ? null : (
            <CardButton label="在访达中显示" onPress={() => { void revealApp(); }} />
          )}
        </View>

        {granted() ? null : (
          <Text class="text-xs text-muted-foreground">
            勾上后这里会自动变绿。若一直不变，说明系统还没把本应用记进列表。
          </Text>
        )}
      </View>
    </View>
  );
}
