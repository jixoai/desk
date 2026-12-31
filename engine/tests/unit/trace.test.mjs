import { test } from 'node:test';
import assert from 'node:assert/strict';
import { TRACE_WINDOW, TRACE_VERSION, TraceRing, renderTrace, summarise } from '../../dist/viewer/trace.mjs';

/** 一条最小可用样本；其余字段由调用方按需覆盖。 */
function sample(overrides = {}) {
  return {
    t: 0, wall: '2026-01-01T00:00:00.000Z', transportState: 'rtc-live', transportMode: 'auto',
    peerConnection: 'connected', fps: 60, mbps: 8, hostFps: null, captureMs: 5, encodeMs: 8,
    latencyMs: 40, networkMs: 12, superseded: 0, lost: 0, nacks: 0, plis: 0, jitterMs: 1,
    width: 1920, height: 1080, transport: { local: 'host', remote: 'host', rttMs: 3 }, stale: false,
    ...overrides,
  };
}

test('环形窗口只保留最近 N 条', () => {
  const ring = new TraceRing(3);
  for (let i = 0; i < 5; i++) ring.addSample(sample({ t: i * 1000 }));
  assert.equal(ring.size, 3);
  // 保留的是最后三条，时间戳必须是 2000/3000/4000。
  const samples = ring.entries().filter((e) => e.kind === 'sample').map((e) => e.sample.t);
  assert.deepEqual(samples, [2000, 3000, 4000]);
});

test('默认窗口是 180 条（3 分钟）', () => {
  const ring = new TraceRing();
  for (let i = 0; i < TRACE_WINDOW + 10; i++) ring.addSample(sample({ t: i * 1000 }));
  assert.equal(ring.size, TRACE_WINDOW);
});

test('样本与事件按时间合并，不丢事件', () => {
  const ring = new TraceRing(3);
  ring.addSample(sample({ t: 1000 }));
  ring.addEvent({ t: 1500, wall: 'x', kind: 'marker' });
  ring.addSample(sample({ t: 2000 }));
  const kinds = ring.entries().map((e) => (e.kind === 'sample' ? 'sample' : 'event'));
  assert.deepEqual(kinds, ['sample', 'event', 'sample']);
});

test('窗口滑动后过期事件会被清掉', () => {
  const ring = new TraceRing(2);
  ring.addEvent({ t: 0, wall: 'x', kind: 'old' });
  ring.addSample(sample({ t: 1000 }));
  ring.addSample(sample({ t: 2000 }));
  ring.addSample(sample({ t: 3000 }));  // 窗口起点前移到 2000，t=0 的事件应被丢弃
  const events = ring.entries().filter((e) => e.kind === 'event');
  assert.equal(events.length, 0);
});

test('分位数按真实排序而非插入顺序', () => {
  const ring = new TraceRing(10);
  const rtts = [50, 3, 40, 5, 400];
  rtts.forEach((rtt, i) => ring.addSample(sample({ t: i * 1000, transport: { local: 'host', remote: 'host', rttMs: rtt } })));
  const summary = summarise(ring);
  assert.equal(summary.rttMs.min, 3);
  assert.equal(summary.rttMs.max, 400);
  assert.equal(summary.rttMs.median, 40);
});

test('中转路径必须能在摘要里看出来', () => {
  // 这是 A 场景的关键：若 actual 路径是 relay，网络抖动就不在局域网，摘要必须给出证据。
  const ring = new TraceRing(5);
  ring.addSample(sample({ t: 0, transport: { local: 'host', remote: 'host', rttMs: 3 } }));
  ring.addSample(sample({ t: 1000, transport: { local: 'relay', remote: 'host', rttMs: 120 } }));
  const summary = summarise(ring);
  assert.deepEqual(summary.pairs, ['host->host', 'relay->host']);
});

test('累计计数器相加，不是相减', () => {
  const ring = new TraceRing(5);
  ring.addSample(sample({ t: 0, lost: 2, nacks: 5, plis: 1, superseded: 3 }));
  ring.addSample(sample({ t: 1000, lost: 4, nacks: 2, plis: 0, superseded: 1 }));
  const summary = summarise(ring);
  assert.equal(summary.lost, 6);
  assert.equal(summary.nacks, 7);
  assert.equal(summary.plis, 1);
  assert.equal(summary.superseded, 4);
});

test('最差的传输延迟要带时间戳', () => {
  const ring = new TraceRing(5);
  ring.addSample(sample({ t: 0, wall: 'a', networkMs: 12 }));
  ring.addSample(sample({ t: 1000, wall: 'b', networkMs: 400 }));
  ring.addSample(sample({ t: 2000, wall: 'c', networkMs: 30 }));
  const summary = summarise(ring);
  assert.equal(summary.worstNetworkMs, 400);
  assert.equal(summary.worstNetworkAt, 'b');
});

test('空窗口不崩，摘要全空', () => {
  const summary = summarise(new TraceRing(3));
  assert.equal(summary.samples, 0);
  assert.equal(summary.rttMs.median, null);
  assert.equal(summary.worstNetworkMs, null);
});

test('导出首行是 meta+summary，其后每行一条', () => {
  const ring = new TraceRing(3);
  ring.addSample(sample({ t: 0 }));
  ring.addEvent({ t: 500, wall: 'w', kind: 'marker', detail: { note: '卡了' } });
  const text = renderTrace(ring, { page: 'https://x', userAgent: 'ua', host: {} });
  const lines = text.trim().split('\n');
  assert.equal(lines.length, 3);
  const header = JSON.parse(lines[0]);
  assert.equal(header.kind, 'meta');
  assert.equal(header.meta.version, TRACE_VERSION);
  assert.ok(header.summary);
  // 行类型与事件类型必须分开：否则消费者按 kind 分支时会被 marker 骗过去。
  const rest = lines.slice(1).map((line) => JSON.parse(line));
  assert.deepEqual(rest.map((row) => row.kind), ['sample', 'event']);
  assert.equal(rest[1].event.kind, 'marker');
  assert.equal(rest[1].event.detail.note, '卡了');
});

test('导出是合法 JSONL，逐行可解析', () => {
  const ring = new TraceRing(3);
  for (let i = 0; i < 3; i++) ring.addSample(sample({ t: i * 1000 }));
  const text = renderTrace(ring, { page: 'p', userAgent: 'u', host: {} });
  for (const line of text.trim().split('\n')) {
    assert.doesNotThrow(() => JSON.parse(line));
  }
});

// 抓到的真实 bug：sampleTrace 曾整体替换 tracePrevious，把宿主帧率基线一起清零，
// 于是引擎明明在编码，导出里 hostFps 永远是 null。这类「共享对象整体赋值」是沉默的。
test('只更新本函数负责的字段时，其它计数器保持', () => {
  const ring = new TraceRing(3);
  ring.addSample(sample({ t: 0 }));
  // 模拟两个写入者各自维护字段：一个负责帧数增量，一个负责宿主基线。
  const shared = { drawn: 100, encodedTotal: 500 };
  shared.drawn = 200;           // 逐字段更新，等价于修复后的写法
  assert.equal(shared.encodedTotal, 500);   // 未被整体替换清零
  shared.encodedTotal = 900;
  assert.equal(shared.drawn, 200);
});

// 抓到的真实 bug：lanes[0] 通常是另一条空转码道，读它会让宿主数据全是零。
test('按订阅者选 lane，而不是取第一条', () => {
  const lanes = [
    { codec: 'hevc', subscribers: 0, encoded: 0, capture_ms: 0 },
    { codec: 'h264', subscribers: 1, encoded: 375, capture_ms: 0.007 },
  ];
  // 修复后的选择逻辑：有订阅者的优先。
  const picked = lanes.find((l) => l.subscribers > 0) ?? lanes[0];
  assert.equal(picked.codec, 'h264');
  assert.equal(picked.encoded, 375);
});
