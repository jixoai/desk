// 授权引导浮窗的内容卡（cu-v0 的 coach 口径）。
//
// 它在系统设置之上浮动，但**不抢焦点**（窗口 focusable/activate 均为 false），
// 所以用户可以直接按卡上的指引操作，不用在应用和设置之间来回切。
// 卡片自己轮询探针：勾上的那一刻状态自己变绿，不需要用户再点「重新检测」。

import { Text, View } from "nsh";
import {
  Alert,
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
  text,
} from "./ui/solid-glass";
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

export function CoachCard() {
  const id = (): PermissionId =>
    coachStep() === "screen_recording" ? "screen_recording" : "accessibility";
  const granted = (): boolean => grantedOf(probe(), id());
  const meta = () => STEP_META[id()];
  const remaining = (): PermissionId | null => nextStepId(probe(), submitted());

  return (
    <View style={{ width: "100%", height: "100%", padding: 8, alignItems: "center", justifyContent: "center" }}>
      <Card style={{ width: "100%", maxWidth: 420 }}>
        <CardHeader
          action={<Button variant="ghost" size="sm" label="收起" onPress={() => { closeCoachWindow(); }} />}
        >
          <CardDescription>{PANE[id()]}</CardDescription>
        </CardHeader>

        <CardContent>
          <View style={{ gap: 3 }}>
            <View style={{ flexDirection: "row", alignItems: "center", gap: 6 }}>
              <CardTitle>{granted() ? meta().title + " 已授权" : "开启「" + meta().title + "」"}</CardTitle>
              {granted() ? <Badge tone="success" dot label="已生效" /> : null}
            </View>
            <CardDescription>
              {granted() ? "这项已经生效，可以继续下一步。" : meta().why}
            </CardDescription>
          </View>

          {granted() ? null : (
            <View style={{ gap: 8 }}>
              <Alert
                tone="info"
                title="列表里已经有 desk-engine"
                description="打开它右边的开关。"
              />
              <Alert
                tone="warning"
                title="列表里没有它"
                description="点列表下方的「＋」，选择「应用程序」里的 desk-engine；或者点下面的「在访达中显示」，把访达里的 desk-engine 直接拖进列表。"
              />
            </View>
          )}
        </CardContent>

        <CardFooter justify="start">
          {granted() ? (
            <Button
              variant="primary"
              label={allGranted(probe()) ? "全部完成" : "继续下一项"}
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
            <Button variant="primary" label="打开设置面板" onPress={() => { openPane(id()); }} />
          )}
          {granted() ? null : (
            <Button variant="outline" label="在访达中显示" onPress={() => { void revealApp(); }} />
          )}
        </CardFooter>

        {granted() ? null : (
          <CardContent>
            <Text style={{ fontSize: 11, lineHeight: 16, color: text.muted() }}>
              勾上后这里会自动变绿。若一直不变，说明系统还没把本应用记进列表。
            </Text>
          </CardContent>
        )}
      </Card>
    </View>
  );
}
