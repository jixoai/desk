import assert from 'node:assert/strict';
import { test } from 'node:test';
import * as fs from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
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

test('acceptance requires matching package evidence and uninterrupted decoded-frame growth', t => {
  const dir = fs.mkdtempSync(join(tmpdir(), 'desk-acceptance-test-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const paths = ['watch', 'baseline', 'summary', 'trace'].map(name => join(dir, name));
  const sha256 = 'a'.repeat(64);
  const topology = { parent: 1, health: true, agentRtcChildren: [{ pid: 2 }], children: [{ pid: 2, port: 1234 }],
    engineBridges: [{ pid: 2, ppid: 1 }], engine: { pid: 3, port: 5678, state: 'ready' },
    logs: [{ path: 'agent.log' }, { path: 'engine.log' }] };
  fs.writeFileSync(paths[0], samples(10000).map(row => JSON.stringify({ ...row, ...topology })).join('\n'));
  fs.writeFileSync(paths[1], JSON.stringify({ startedAt: baseline, package: { sha256 },
    agent: { pid: 1, path: 'agent.log' }, bridge: { pid: 2, port: 1234 }, engine: { pid: 3, port: 5678, path: 'engine.log' } }));
  const sample = { kind: 'sample', transportState: 'rtc-live', peerConnection: 'connected', width: 3840, height: 2160,
    local: 'host', remote: 'relay', framesDecoded: 42, peerAttempt: 1 };
  const next = { ...sample, framesDecoded: 84 };
  const run = (trace, packageSha256 = sha256) => {
    const count = trace.filter(row => row.kind === 'sample').length;
    fs.writeFileSync(paths[2], JSON.stringify({ packageSha256, samples: count, liveSamples: count, connectedSamples: count }));
    fs.writeFileSync(paths[3], [{ kind: 'meta', summary: { pairs: ['host->relay'] } }, ...trace].map(JSON.stringify).join('\n'));
    const result = spawnSync(process.execPath, [fileURLToPath(new URL('../../../.agents/e2e/audit-acceptance-criteria.mjs', import.meta.url)), ...paths], { encoding: 'utf8' });
    assert.equal(result.status, 1, result.stderr);
    return JSON.parse(result.stdout).criteria.find(criterion => criterion.id === 2).passed;
  };
  assert.equal(run([sample, next]), true);
  assert.equal(run([]), false);
  assert.equal(run([sample, sample]), false);
  assert.equal(run([sample, { ...next, peerAttempt: 2 }]), false);
  assert.equal(run([sample, { kind: 'event', event: 'connection_lost' }, next]), false);
  assert.equal(run([sample, next], 'b'.repeat(64)), false);
});
