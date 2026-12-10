import { Text, View } from "nsh";
import { Button } from "nsh/base";
import { ADMISSIONS, CODECS, spendingCpu } from "./codec-policy";
import type { Admission, CodecId, LaneState, Policy } from "./codec-policy";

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

const ADMISSION_LABEL: Record<Admission, string> = {
  hardware: "仅硬编",
  always: "允许软编",
  never: "不使用",
};

const ADMISSION_STYLE: Record<Admission, { box: string; text: string }> = {
  hardware: { box: "bg-muted", text: "text-muted-foreground" },
  // 允许软编意味着打算花 CPU，用暖色提示它是要付代价的选择。
  always: { box: "bg-amber-950", text: "text-amber-300" },
  never: { box: "bg-muted/40", text: "text-muted-foreground/60" },
};

/**
 * 实况文案与配色。
 *
 * 信号灯只回答一件事：这个编码器此时此刻有没有在产出帧。它不跟着策略走——
 * 策略说"允许用"不代表它正在用；没有观众连接时，只有零个编码器在工作，其余都是空闲。
 * 只有 truly 在编码时才点亮绿色；可用但空闲时给空心点，别让"配置好了"冒充"在干活"。
 */
function describeState(state: LaneState): { text: string; tone: string; dot: string } {
  const mechanismWord = state.mechanism === "hardware" ? "硬编" : state.mechanism === "software" ? "软编" : "";
  const suffix = mechanismWord === "" ? "" : " · " + mechanismWord;
  const tone = state.mechanism === "software" ? "text-amber-300" : "text-emerald-300";
  const dot = state.mechanism === "software" ? "bg-amber-400" : "bg-emerald-400";
  if (state.encoding) {
    return { text: "正在编码" + suffix, tone, dot };
  }
  if (state.inUse) {
    // 有人连着但画面静止：通道确实被占用，灯要亮，只是不说"正在产帧"。
    const count = state.viewers === null ? "" : " " + String(state.viewers);
    return { text: "使用中" + count + suffix, tone, dot };
  }
  if (state.available) {
    // 可用但没人用：客观上就是空闲，不能标成绿的。
    return { text: "已启用 · 空闲" + suffix, tone: "text-muted-foreground", dot: "bg-muted-foreground/30" };
  }
  switch (state.reason) {
    case "off":
      return { text: "未启用 · 已关闭", tone: "text-muted-foreground", dot: "bg-muted-foreground/40" };
    case "no-encoder":
      return { text: "未启用 · 缺硬编", tone: "text-muted-foreground", dot: "bg-muted-foreground/40" };
    default:
      return { text: "未启用 · 服务未启动", tone: "text-muted-foreground", dot: "bg-muted-foreground/40" };
  }
}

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
    <View class="flex flex-col gap-2">
      <View class="flex flex-row items-center justify-between">
        <Text class="text-xs text-muted-foreground">编码通道</Text>
        <Text class="text-xs text-muted-foreground">点底部策略切换：仅硬编 → 允许软编 → 不使用</Text>
      </View>

      <View class="flex flex-row gap-2">
        {CODECS.map((meta) => {
          const state = (): LaneState => props.states()[meta.id];
          const admission = (): Admission => props.policy()[meta.id];
          const view = (): { text: string; tone: string; dot: string } => describeState(state());
          return (
            <Button onPress={() => { props.onCycle(meta.id); }}>
              <View class="flex flex-col gap-2 px-3 py-2.5 rounded-lg border border-border bg-card">
                <View class="flex flex-row items-center gap-1.5">
                  <View class={"w-1.5 h-1.5 rounded-full " + view().dot} />
                  <Text class="text-sm font-medium text-foreground">{meta.label}</Text>
                </View>
                <Text class={"text-[10px] leading-3 " + view().tone}>{view().text}</Text>
                <View class={"px-1.5 py-0.5 rounded self-start " + ADMISSION_STYLE[admission()].box}>
                  <Text class={"text-[10px] leading-3 " + ADMISSION_STYLE[admission()].text}>
                    {ADMISSION_LABEL[admission()]}
                  </Text>
                </View>
              </View>
            </Button>
          );
        })}
      </View>

      <Text class="text-[11px] leading-4 text-muted-foreground">
        {software()
          ? "有通道在用软编：正在花被控端 CPU，换取操控端更轻的解码与更低带宽占用。"
          : "仅硬编：只使用机器自带的编码器，不额外占用 CPU。"}
        {"　" + CODECS.map((meta) => meta.label + " " + meta.tradeoff).join("；") + "。"}
      </Text>
    </View>
  );
}
