/**
 * 编码 lane 的准入策略与由此推出的实况。
 *
 * 这里只有三个事实层次，组件不该混用它们：
 *
 * 1. 资源：一条编码 lane 对宿主的开销只有两种——硬件编码（几乎免费）与软件编码（吃 CPU）。
 * 2. 决策：用户允许这条 lane 花多少开销。这是唯一由人决定的东西。
 * 3. 实况：当下这条 lane 在不在线、靠什么在跑。它是「决策 ∩ 宿主能力」的结果，不是决策本身。
 *
 * 所以策略不是"自动/手动"这类描述设置行为字眼，而是**代价上限**：
 * - hardware：只吃免费资源，没有硬编就不开；
 * - always：允许付 CPU，没有硬编就用软编顶上去（被控端性能有盈余时，用 CPU 换带宽，
 *   让操控端以更省的方式接入，弱网下也能守住清晰度）；
 * - never：不使用这个编码。
 */

export type CodecId = "h264" | "hevc" | "av1";

/** 允许这条 lane 花的开销上限。 */
export type Admission = "hardware" | "always" | "never";

export interface CodecMeta {
  id: CodecId;
  label: string;
  /** 这个编码本身的取舍，一句话。 */
  tradeoff: string;
}

/** 展示顺序：新到旧，最省带宽的在最前。 */
export const CODECS: readonly CodecMeta[] = [
  { id: "av1", label: "AV1", tradeoff: "同画质最省带宽" },
  { id: "hevc", label: "HEVC", tradeoff: "Apple 宿主可使用 VideoToolbox 硬编" },
  { id: "h264", label: "H.264", tradeoff: "通用兜底，任何浏览器都能解" },
];

/** 点击循环顺序：只在免费资源上用 → 肯付 CPU → 不用。 */
export const ADMISSIONS: readonly Admission[] = ["hardware", "always", "never"];

export type Policy = Record<CodecId, Admission>;

/** 默认：能免费用就用，绝不动用 CPU。 */
export const DEFAULT_POLICY: Policy = { av1: "hardware", hevc: "hardware", h264: "hardware" };

/** 宿主对某个编码的实际承载方式；unknown 表示服务没报承载方式，不猜。 */
export type Mechanism = "hardware" | "software" | "unknown" | null;

/** 一条 lane 在界面上的实况。 */
export interface LaneState {
  /** 能力层：这条 lane 是否配置好、并对外提供。和"有没有在编码"是两件事。 */
  available: boolean;
  /** 活动层：此刻是否真的在产出帧。画面静止时为 false，即使有人连接。 */
  encoding: boolean;
  /** 在用的客观判据：有人在解码这条 lane，或者正在产帧。没人连就是 false。 */
  inUse: boolean;
  /** 当前解码这条 lane 的 viewer 数；引擎没报时为 null。 */
  viewers: number | null;
  /** 靠什么承载；available 为 false 时为 null。 */
  mechanism: Mechanism;
  /** 未启用时的原因，用于告诉用户"为什么没有"，而不是只有一个灰点。 */
  reason: "off" | "no-encoder" | "not-running" | null;
}

export function cycleAdmission(admission: Admission): Admission {
  const index = ADMISSIONS.indexOf(admission);
  return ADMISSIONS[(index + 1) % ADMISSIONS.length]!;
}

/** 规范化外部读入：缺字段回落默认，非法值当"只吃免费资源"。 */
export function normalizePolicy(raw: unknown): Policy {
  const policy: Policy = { ...DEFAULT_POLICY };
  if (raw === null || typeof raw !== "object") return policy;
  for (const meta of CODECS) {
    const value = (raw as Record<string, unknown>)[meta.id];
    if (value === "hardware" || value === "always" || value === "never") policy[meta.id] = value;
  }
  return policy;
}

/**
 * 迁移旧版本存下的档位。旧模型用 auto/manual/off 描述设置行为，语义与现在等价：
 * auto → hardware，manual → always，off → never。
 */
export function migratePolicy(raw: unknown): Policy {
  if (raw === null || typeof raw !== "object") return { ...DEFAULT_POLICY };
  const mapped: Record<string, unknown> = {};
  const source = raw as Record<string, unknown>;
  for (const meta of CODECS) {
    switch (source[meta.id]) {
      case "auto": mapped[meta.id] = "hardware"; break;
      case "manual": mapped[meta.id] = "always"; break;
      case "off": mapped[meta.id] = "never"; break;
      default: mapped[meta.id] = source[meta.id];
    }
  }
  return normalizePolicy(mapped);
}

/**
 * 推导启动服务需要的环境：
 * - DESK_CODEC：要登记的 lane（非 never），顺序沿用展示顺序；
 * - DESK_RTC_FORCE_CODECS：其中允许付 CPU 的那些——没有硬编也提供。
 *
 * 全关时给空串而不是省略：agent 把空串理解为"用引擎默认"，那会让 H.264 悄悄复活。
 */
export function toEnv(policy: Policy): { DESK_CODEC: string; DESK_RTC_FORCE_CODECS: string } {
  const registered = CODECS.map((meta) => meta.id).filter((id) => policy[id] !== "never");
  const forced = registered.filter((id) => policy[id] === "always");
  return { DESK_CODEC: registered.join(","), DESK_RTC_FORCE_CODECS: forced.join(",") };
}

/** 宿主报告的一条 lane 的能力：是否提供、靠什么承载（null 表示没报）。 */
export interface LaneOffer {
  codec: string;
  hardware: boolean | null;
  /** 此刻桥是否观察到在产帧；老版本桥不报，为 null，界面按"空闲"显示而不谎称在编。 */
  encoding: boolean | null;
  /** 正在解码这条 lane 的 viewer 数；老版本引擎不报，为 null。 */
  subscribers: number | null;
}

/**
 * 由「策略 ∩ 宿主实况」推出每条 lane 的界面状态。
 *
 * mechanism 优先取硬件：即使策略允许付 CPU，宿主有硬编就没有理由烧 CPU。
 * 服务没启动时 offered 为空，此时 reason 记为 not-running——这与"宿主没有硬编"是两回事，
 * 用户需要能分辨，否则会误以为自己的设置没生效。
 */
export function laneStates(policy: Policy, offered: readonly LaneOffer[], running: boolean): Record<CodecId, LaneState> {
  const byCodec = new Map<string, LaneOffer>();
  for (const offer of offered) byCodec.set(offer.codec.toLowerCase(), offer);
  const states = {} as Record<CodecId, LaneState>;
  for (const meta of CODECS) {
    const admission = policy[meta.id];
    const offer = byCodec.get(meta.id);
    if (admission === "never") {
      states[meta.id] = { available: false, encoding: false, inUse: false, viewers: null, mechanism: null, reason: "off" };
      continue;
    }
    if (offer === undefined) {
      states[meta.id] = { available: false, encoding: false, inUse: false, viewers: null, mechanism: null, reason: running ? "no-encoder" : "not-running" };
      continue;
    }
    // 服务没报承载方式（老版本桥）时标记 unknown，不猜它花不花 CPU。
    const mechanism: Mechanism = offer.hardware === null ? "unknown" : offer.hardware ? "hardware" : "software";
    // encoding 只认桥的客观观测：策略开着、lane 已提供，都不等于编码器此刻在工作。
    const encoding = offer.encoding === true;
    const viewers = offer.subscribers;
    // 在用 = 正在产帧，或有人在解码。后者覆盖"连着但画面静止"：通道确实被占用。
    const inUse = encoding || (viewers !== null && viewers > 0);
    states[meta.id] = { available: true, encoding, inUse, viewers, mechanism, reason: null };
  }
  return states;
}

/** 有没有任何一条 lane 正在吃 CPU。界面据此提示"正在花 CPU"。 */
export function spendingCpu(policy: Policy, offered: readonly LaneOffer[], running: boolean): boolean {
  const states = laneStates(policy, offered, running);
  return CODECS.some((meta) => states[meta.id].mechanism === "software");
}
