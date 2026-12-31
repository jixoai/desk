/**
 * 双链路状态灯。
 *
 * 参照手机“双卡双待”的信号区：两条链路并排各占一格，每格用自己的信号格表示连通质量，
 * 当前承载画面的那格高亮，另一格保持可读但退后。这样“WS 在跑、WebRTC 在重连”是
 * 一眼可见的两种事实，而不是把它们折叠成一个颜色。
 */

import type { LinkPhase, LinksView, Tone } from './links.js';

const PHASE_LABEL: Record<LinkPhase, string> = {
  off: '未启用',
  connecting: '连接中',
  live: '已连接',
  retrying: '重连中',
  stopped: '已断开',
  unavailable: '不可用',
};

const BARS = 4;

/** 单格：标签 + 信号格 + 相位文字。 */
function renderSlot(kind: 'ws' | 'rtc', view: LinksView['ws'], active: boolean): HTMLElement {
  const slot = document.createElement('div');
  slot.className = 'link-slot';
  slot.dataset.kind = kind;
  slot.dataset.phase = view.phase;
  slot.dataset.tone = view.tone;
  slot.dataset.bars = String(view.bars);
  if (active) slot.dataset.active = 'true';
  slot.title = `${kind === 'ws' ? 'WebSocket' : 'WebRTC'} · ${PHASE_LABEL[view.phase]}`;

  const signal = document.createElement('span');
  signal.className = 'link-signal';
  for (let index = 1; index <= BARS; index += 1) {
    const bar = document.createElement('i');
    // Paint the bars weakest-to-strongest; a filled bar is any index up to view.bars.
    bar.className = index <= view.bars ? 'bar on' : 'bar';
    signal.append(bar);
  }

  const text = document.createElement('span');
  text.className = 'link-text';
  const name = document.createElement('b');
  name.textContent = kind === 'ws' ? 'WS' : 'RTC';
  const phase = document.createElement('em');
  phase.textContent = PHASE_LABEL[view.phase];
  text.append(name, phase);

  slot.append(signal, text);
  return slot;
}

/** 把两条链路渲染进 host，并返回当前视图；调用方按需继续使用。 */
export function renderLinks(host: HTMLElement, view: LinksView): void {
  // 非 DOM 环境（单测的假 document、或将来服务端渲染）不该因为画装饰性元素而崩：
  // 状态本身是纯数据，渲染是可选的一层。
  if (typeof document === 'undefined' || typeof document.createElement !== 'function') return;
  if (host === null || host === undefined) return;
  host.replaceChildren(
    renderSlot('ws', view.ws, view.active === 'ws'),
    renderSlot('rtc', view.rtc, view.active === 'rtc'),
  );
  host.dataset.active = view.active ?? 'none';
  host.dataset.badge = view.badge ?? 'none';
}

/** 供测试与非 DOM 环境使用的纯文本摘要。 */
export function describeLinks(view: LinksView): string {
  const label = (link: LinksView['ws']) => `${PHASE_LABEL[link.phase]}${link.bars ? ` ${link.bars}/4` : ''}`;
  return `WS ${label(view.ws)} · RTC ${label(view.rtc)}`;
}

export type { Tone };
