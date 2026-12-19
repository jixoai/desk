import { Text, View } from "nsh";
import { Card, CardContent, text } from "./ui/solid-glass";
import { StatusBadge, ToneDot } from "./ui/status";
import { CODECS } from "./codec-policy";
import type { Admission, CodecId, LaneState, Policy } from "./codec-policy";
import { admissionPresentation, lanePresentation } from "./ui-state";

/**
 * 编码芯片。
 *
 * 一个芯片同时承载两个层次的事实，刻意分开显示：
 * - 实况（顶部）：这条 lane 现在在不在线、靠硬编还是软编、没启用是因为什么；
 * - 策略（底部，可点）：用户允许它为宿主花多少开销。
 *
 * 把两件事合成一个开关就会撒谎：同样是"开着"，硬编与软编对被控端的意义完全不同；
 * 同样是"没开"，"缺硬编"与"被你关掉"要采取的动作也不同。
 */
export function CodecChips(props: {
  policy: () => Policy;
  states: () => Record<CodecId, LaneState>;
  onCycle: (id: CodecId) => void;
}) {
  const software = (): boolean => {
    const states = props.states();
    return CODECS.some((meta) => states[meta.id].mechanism === "software");
  };

  return (
    <View style={{ gap: 10 }}>
      <View style={{ flexDirection: "row", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap" }}>
        <Text style={{ fontSize: 12, color: text.muted() }}>编码通道</Text>
        <Text style={{ fontSize: 12, color: text.muted() }}>点底部策略切换：仅硬编 → 允许软编 → 不使用</Text>
      </View>

      <View style={{ flexDirection: "row", gap: 8 }}>
        {CODECS.map((meta) => {
          const state = (): LaneState => props.states()[meta.id];
          const admission = (): Admission => props.policy()[meta.id];
          const view = () => lanePresentation(state());
          const policy = () => admissionPresentation(admission());
          return (
            <Card
              onPress={() => { props.onCycle(meta.id); }}
              accessibilityLabel={meta.label + "：" + view().text + "；" + policy().label}
              style={{ flex: 1, minWidth: 0 }}
            >
              <CardContent style={{ gap: 6, paddingHorizontal: 12 }}>
                <View style={{ flexDirection: "row", alignItems: "center", gap: 6 }}>
                  <ToneDot tone={() => view().dot} />
                  <Text style={{ fontSize: 14, fontWeight: "500", color: text.body() }}>{meta.label}</Text>
                </View>
                <StatusBadge size="sm" tone={() => view().badgeTone} label={() => view().text} />
                <StatusBadge size="sm" tone={() => policy().badgeTone} label={() => policy().label} />
              </CardContent>
            </Card>
          );
        })}
      </View>

      <Text style={{ fontSize: 11, lineHeight: 16, color: text.muted() }}>
        {software()
          ? "有通道在用软编：正在花被控端 CPU，换取操控端更轻的解码与更低带宽占用。"
          : "仅硬编：只使用机器自带的编码器，不额外占用 CPU。"}
        {"　" + CODECS.map((meta) => meta.label + " " + meta.tradeoff).join("；") + "。"}
      </Text>
    </View>
  );
}
