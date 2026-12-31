import { test } from 'node:test';
import assert from 'node:assert/strict';
import { backendLabel, bridgeReachable, codecLabel, hudRows, isLocalHostname } from '../../viewer/hud.ts';

const base = {
  transport: 'WebSocket', width: 3840, height: 2160, hostFps: 60,
  drawnFps: 38.4, mbps: 0.33, metrics: 'Cgroup CPU (one core): 12.5% · Cgroup RAM: 30.1 MiB',
};

test('backend identifiers become readable desktop names', () => {
  assert.equal(backendLabel('macos'), 'macOS');
  assert.equal(backendLabel('windows'), 'Windows');
  assert.equal(backendLabel('x11'), 'Linux (X11)');
  assert.equal(backendLabel('wayland'), 'Linux (Wayland)');
  assert.equal(backendLabel(''), 'unknown');
  assert.equal(backendLabel(undefined), 'unknown');
  assert.equal(backendLabel('happyland'), 'happyland');
});

test('a bridge with only private candidates is skipped for remote pages', () => {
  const local = { hasPublicAddress: false, hasTurn: false };
  assert.equal(bridgeReachable(local, 'localhost'), true);
  assert.equal(bridgeReachable(local, '127.0.0.1'), true);
  assert.equal(bridgeReachable(local, '192.168.31.50'), true);
  assert.equal(bridgeReachable(local, 'kzf-mac.local'), true);
  assert.equal(bridgeReachable(local, 'kzf.desk.fde2e.com'), false);
  assert.equal(bridgeReachable({ hasPublicAddress: true, hasTurn: false }, 'kzf.desk.fde2e.com'), true);
  assert.equal(bridgeReachable({ hasPublicAddress: false, hasTurn: true }, 'kzf.desk.fde2e.com'), true);
  // STUN alone is enough: it teaches the bridge its NAT mapping for hole punching.
  assert.equal(bridgeReachable({ hasPublicAddress: false, hasTurn: false, hasStun: true }, 'kzf.desk.fde2e.com'), true);
  assert.equal(bridgeReachable(null, 'kzf.desk.fde2e.com'), true);
});

test('private ranges are recognised without catching lookalike public hosts', () => {
  assert.equal(isLocalHostname('10.1.2.3'), true);
  assert.equal(isLocalHostname('172.16.0.1'), true);
  assert.equal(isLocalHostname('172.31.255.254'), true);
  assert.equal(isLocalHostname('172.32.0.1'), false);
  assert.equal(isLocalHostname('100.64.0.1'), false);
});

test('codec identifiers become recognisable codec names', () => {
  assert.equal(codecLabel('hevc'), 'HEVC');
  assert.equal(codecLabel('h265'), 'HEVC');
  assert.equal(codecLabel('H264'), 'H.264');
  assert.equal(codecLabel('av1'), 'AV1');
  assert.equal(codecLabel('vp9'), 'vp9');
  assert.equal(codecLabel(undefined), '');
});

test('every statistic is a labelled row instead of one run-on line', () => {
  const rows = hudRows({ ...base, codec: 'hevc', encoder: 'videotoolbox', transfer: 'zero_copy' });
  const map = new Map(rows.map((r) => [r.label, r.value]));
  assert.equal(map.get('Transport'), 'WebSocket');
  assert.equal(map.get('Codec'), 'HEVC');
  assert.equal(map.get('Encoder'), 'videotoolbox');
  assert.equal(map.get('Transfer'), 'zero_copy');
  assert.equal(map.get('Source'), '3840×2160 @ 60 fps');
  assert.equal(map.get('Drawn'), '38.4 fps');
  assert.equal(map.get('Bitrate'), '0.33 Mbps');
});

test('a WebSocket-only picture explains why instead of just saying WS', () => {
  const rows = hudRows({ ...base, transportNote: 'engine has no WebRTC; no desk bridge' });
  assert.deepEqual(rows[0], { label: 'Transport', value: 'WebSocket', warn: true });
  assert.deepEqual(rows[1], { label: 'Why', value: 'engine has no WebRTC; no desk bridge', warn: true });
});

test('a WebRTC picture carries no warning rows', () => {
  const rows = hudRows({ ...base, transport: 'WebRTC' });
  assert.equal(rows.some((r) => r.warn), false);
  assert.equal(rows.some((r) => r.label === 'Why'), false);
});

test('host metrics are split into their own rows', () => {
  const rows = hudRows(base);
  const map = new Map(rows.map((r) => [r.label, r.value]));
  assert.equal(map.get('Cgroup CPU (one core)'), '12.5%');
  assert.equal(map.get('Cgroup RAM'), '30.1 MiB');
});

test('latency is reported per stage, with a median total', () => {
  const rows = hudRows({
    ...base,
    latency: {
      frames: 12,
      latest: { captureMs: 3, encodeMs: 26, networkMs: 40, decodeMs: 5, paintMs: 2, totalMs: 76 },
      median: { captureMs: 3, encodeMs: 25, networkMs: 38, decodeMs: 4, paintMs: 1, totalMs: 71 },
    },
  });
  const map = new Map(rows.map((r) => [r.label, r.value]));
  assert.equal(map.get('Latency'), '71.0 ms median of 12');
  assert.equal(map.get('  Encode'), '25.0 ms');
  assert.equal(map.get('  Network'), '38.0 ms');
});

test('latency before any measurement says so rather than showing zeros', () => {
  const rows = hudRows(base);
  assert.equal(rows.find((r) => r.label === 'Latency')?.value, 'measuring');
});
