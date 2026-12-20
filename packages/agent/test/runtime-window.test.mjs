import assert from 'node:assert/strict';
import { test } from 'node:test';
import * as fs from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { windowCoverage, readLogDelta } from '../../../.agents/e2e/runtime-window-utils.mjs';

const baseline = '2026-12-20T00:00:00.000Z';
function samples(lastMs) {
  const first = Date.parse(baseline) + 1000;
  const rows = [];
  for (let elapsed = 0; elapsed < lastMs; elapsed += 5000) rows.push({ wall: new Date(first + elapsed).toISOString() });
  rows.push({ wall: new Date(first + lastMs).toISOString() });
  return rows;
}
test('strict observation rejects 24 hours minus 0.304 seconds even after baseline spans a day', () => {
  const coverage = windowCoverage(samples(86_399_696), baseline);
  assert.ok(coverage.baselineSeconds > 86400);
  assert.equal(coverage.sampledSeconds, 86399.696);
  assert.equal(coverage.complete, true);
  assert.equal(coverage.meetsDuration, false);
  assert.equal(windowCoverage(samples(86_400_000), baseline).meetsDuration, true);
});
test('strict observation rejects gaps, reversed timestamps and a late first sample', () => {
  const rows = samples(86_400_000);
  rows.splice(10, 6);
  assert.equal(windowCoverage(rows, baseline).complete, false);
  const reversed = samples(10000).reverse();
  assert.equal(windowCoverage(reversed, baseline).meetsDuration, false);
  assert.equal(windowCoverage(samples(86_400_000), '2026-12-19T23:59:00.000Z').complete, false);
});
test('log scanner counts split lines once and keeps rotation visible', t => {
  const dir = fs.mkdtempSync(join(tmpdir(), 'desk-log-test-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const path = join(dir, 'agent.log');
  fs.writeFileSync(path, 'old line\n');
  let state = { ino: fs.statSync(path).ino, offset: fs.statSync(path).size, carry: '' };
  fs.appendFileSync(path, 'engine not rea');
  let value = readLogDelta(path, state, fs);
  assert.equal(value.row.engineNotReady, 0);
  state = value.next;
  fs.appendFileSync(path, 'dy after 30s\n已失联\n');
  value = readLogDelta(path, state, fs);
  assert.equal(value.row.engineNotReady, 1);
  assert.equal(value.row.disconnected, 1);
  assert.equal(readLogDelta(path, value.next, fs).row.engineNotReady, 0);
  fs.renameSync(path, path + '.old');
  fs.writeFileSync(path, 'new log\n');
  assert.equal(readLogDelta(path, value.next, fs).row.rotated, true);
});
