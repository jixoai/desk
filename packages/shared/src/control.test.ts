import test from 'node:test';
import assert from 'node:assert/strict';
import { parseControl } from './control.js';

test('control parser accepts bounded roster and command messages only', () => {
  const row = { id: 'one', role: 'viewer', transports: ['ws', 'rtc'], ip: null, userAgent: 'Chrome', openedAt: 1, codec: 'hevc' };
  const roster = { type: 'roster', connections: [row], paused: false, pausedUntil: null };
  for (const value of [roster, { type: 'command', id: 'a', action: 'pause' },
    { type: 'command-result', id: 'a', ok: true, paused: true }]) {
    assert.deepEqual(parseControl(JSON.stringify(value)), value);
  }
  for (const value of [null, {}, { type: 'hello' }, { type: 'future' },
    { type: 'command', id: 'a', action: 'unknown' }, { ...roster, paused: 'false' },
    { ...roster, connections: [{ ...row, transports: ['udp'] }] }]) {
    assert.equal(parseControl(JSON.stringify(value)), null);
  }
  assert.equal(parseControl('{'), null);
});
