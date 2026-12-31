/**
 * The viewer 的两条链路各自的状态机。
 *
 * WS 与 WebRTC 相互独立：一条在重连时，另一条照常出图。此前的实现把“链路状态”与
 * “画面是否新鲜”绑成一个全局 stale 标志，任何一条失败都会把整个界面灰掉，fallback
 * 也就失去了意义。这里把两者拆开：
 *
 *   - 每条链路自己维护 phase 与延迟；
 *   - 只要还有一条 linker 在跑，画面就是新鲜的；
 *   - 只有两条都不在跑时，才需要提示“重连中”或“已断开”，且二者语义不同。
 */

/** 单条链路的运行阶段。 */
export type LinkPhase =
  /** 本会话不使用这条链路（例如 host 没有提供 WebRTC）。 */
  | 'off'
  /** 正在建立连接。 */
  | 'connecting'
  /** 已连上并在出数据。 */
  | 'live'
  /** 已断开，正在自动重连。 */
  | 'retrying'
  /** 已断开，且不再自动重连（重试耗尽，或被管理端暂停）。 */
  | 'stopped'
  /** 本会话确定不可用（编解码不匹配等），不再尝试。 */
  | 'unavailable';

export interface LinkState {
  phase: LinkPhase;
  /** 该链路最近一次测得的延迟；未知为 null。 */
  latencyMs: number | null;
}

export interface LinksState {
  ws: LinkState;
  rtc: LinkState;
}

/** 信号格语义：0 表示无信号（未连通或不适用）。 */
export type Bars = 0 | 1 | 2 | 3 | 4;
export type Tone = 'ok' | 'warn' | 'bad' | 'idle';

export interface LinkView {
  phase: LinkPhase;
  bars: Bars;
  tone: Tone;
}

export interface LinksView {
  /** 当前承载画面的链路；两条都在跑时优先 WebRTC。 */
  active: 'ws' | 'rtc' | null;
  /** 画面是否需要灰化：仅当没有任何链路在出图时为真。 */
  stale: boolean;
  /** 两条都不可用时需要显示的提示；否则为 null。 */
  badge: 'reconnecting' | 'disconnected' | null;
  ws: LinkView;
  rtc: LinkView;
}

/** 延迟分档：低于 40ms 满格，越高越少，超过 160ms 只留一格。 */
export function barsFor(latencyMs: number | null): Bars {
  if (latencyMs === null || !Number.isFinite(latencyMs) || latencyMs < 0) return 0;
  if (latencyMs <= 40) return 4;
  if (latencyMs <= 80) return 3;
  if (latencyMs <= 160) return 2;
  return 1;
}

function toneFor(phase: LinkPhase, bars: Bars): Tone {
  switch (phase) {
    case 'live':
      return bars <= 1 ? 'warn' : 'ok';
    case 'connecting':
    case 'retrying':
      return 'warn';
    case 'stopped':
      return 'bad';
    case 'unavailable':
    case 'off':
      return 'idle';
  }
}

/** 一条链路是否算“在出图”。只有 live 才算；connecting 还没有画面。 */
function delivering(link: LinkState): boolean {
  return link.phase === 'live';
}

/** 一条链路是否仍在自动尝试（用户会期待它自己连上）。 */
function automatic(link: LinkState): boolean {
  return link.phase === 'connecting' || link.phase === 'retrying';
}

/** 把两条链路的状态折叠成界面要用的视图。 */
export function viewLinks(state: LinksState): LinksView {
  const wsActive = delivering(state.ws);
  const rtcActive = delivering(state.rtc);
  const active: 'ws' | 'rtc' | null = rtcActive ? 'rtc' : wsActive ? 'ws' : null;
  const wsBars = wsActive ? barsFor(state.ws.latencyMs) : 0;
  const rtcBars = rtcActive ? barsFor(state.rtc.latencyMs) : 0;
  // 两条都断时：只要还有一条在自己重连，就提示“重连中”；否则提示“已断开”。
  const badge = active
    ? null
    : automatic(state.ws) || automatic(state.rtc)
      ? 'reconnecting'
      : 'disconnected';
  return {
    active,
    stale: active === null,
    badge,
    ws: { phase: state.ws.phase, bars: wsBars, tone: toneFor(state.ws.phase, wsBars) },
    rtc: { phase: state.rtc.phase, bars: rtcBars, tone: toneFor(state.rtc.phase, rtcBars) },
  };
}
