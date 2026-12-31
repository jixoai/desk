import test from 'node:test';
import assert from 'node:assert/strict';
import { barsFor, viewLinks } from '../../dist/viewer/links.mjs';

const link = (phase, latencyMs = null) => ({ phase, latencyMs });

test('barsFor maps latency onto four signal bars', () => {
  assert.equal(barsFor(null), 0);
  assert.equal(barsFor(Number.NaN), 0);
  assert.equal(barsFor(-1), 0);
  assert.equal(barsFor(0), 4);
  assert.equal(barsFor(40), 4);
  assert.equal(barsFor(41), 3);
  assert.equal(barsFor(80), 3);
  assert.equal(barsFor(160), 2);
  assert.equal(barsFor(161), 1);
  assert.equal(barsFor(5000), 1);
});

test('a live link keeps the picture fresh even when the other one retries', () => {
  // 这正是用户报的场景：WS 在跑，WebRTC 一直在重连。
  const view = viewLinks({ ws: link('live', 30), rtc: link('retrying') });
  assert.equal(view.active, 'ws');
  assert.equal(view.stale, false, 'WebRTC retrying must not gray out a live WS picture');
  assert.equal(view.badge, null, 'a working link means no disconnect notice');
  assert.equal(view.ws.bars, 4);
  assert.equal(view.rtc.bars, 0, 'a link that is not live has no signal bars');
});

test('WebRTC wins the active slot when both links deliver', () => {
  const view = viewLinks({ ws: link('live', 90), rtc: link('live', 20) });
  assert.equal(view.active, 'rtc');
  assert.equal(view.stale, false);
  assert.equal(view.badge, null);
  assert.equal(view.rtc.bars, 4);
  assert.equal(view.ws.bars, 2, '90ms sits in the two-bar band');
});

test('both links down and still trying reports reconnecting, not disconnected', () => {
  const view = viewLinks({ ws: link('retrying'), rtc: link('retrying') });
  assert.equal(view.active, null);
  assert.equal(view.stale, true);
  assert.equal(view.badge, 'reconnecting');
});

test('connecting counts as reconnecting while nothing delivers', () => {
  assert.equal(viewLinks({ ws: link('connecting'), rtc: link('off') }).badge, 'reconnecting');
});

test('both links down and no longer retrying reports disconnected', () => {
  const view = viewLinks({ ws: link('stopped'), rtc: link('unavailable') });
  assert.equal(view.stale, true);
  assert.equal(view.badge, 'disconnected');
});

test('a single stopped link with nothing else is disconnected, not reconnecting', () => {
  assert.equal(viewLinks({ ws: link('stopped'), rtc: link('off') }).badge, 'disconnected');
});

test('an unavailable transport is idle rather than an error', () => {
  // Windows/Edge 这类没有 H.265 的客户端：WebRTC 不可用，WS 照常。
  const view = viewLinks({ ws: link('live', 50), rtc: link('unavailable') });
  assert.equal(view.rtc.tone, 'idle');
  assert.equal(view.rtc.bars, 0);
  assert.equal(view.badge, null);
  assert.equal(view.stale, false);
});

test('tones follow phase and quality', () => {
  assert.equal(viewLinks({ ws: link('live', 20), rtc: link('off') }).ws.tone, 'ok');
  assert.equal(viewLinks({ ws: link('live', 400), rtc: link('off') }).ws.tone, 'warn');
  assert.equal(viewLinks({ ws: link('retrying'), rtc: link('off') }).ws.tone, 'warn');
  assert.equal(viewLinks({ ws: link('stopped'), rtc: link('off') }).ws.tone, 'bad');
  assert.equal(viewLinks({ ws: link('off'), rtc: link('off') }).ws.tone, 'idle');
});

test('stale depends only on whether any link delivers', () => {
  for (const ws of ['off', 'connecting', 'live', 'retrying', 'stopped', 'unavailable']) {
    for (const rtc of ['off', 'connecting', 'live', 'retrying', 'stopped', 'unavailable']) {
      const view = viewLinks({ ws: link(ws, 30), rtc: link(rtc, 30) });
      assert.equal(view.stale, ws !== 'live' && rtc !== 'live', `ws=${ws} rtc=${rtc}`);
    }
  }
});
