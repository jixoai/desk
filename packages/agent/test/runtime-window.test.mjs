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

test('soak verdict requires monotonic coverage and rejects a wall-clock jump', t => {
  const dir = fs.mkdtempSync(join(tmpdir(), 'desk-soak-test-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const paths = ['watch.jsonl', 'soak-baseline.json'].map(name => join(dir, name));
  const first = Date.parse(baseline) + 1000;
  const rows = [];
  const total = 86_400_000;
  for (let elapsed = 0; elapsed < total; elapsed += 25_000) {
    rows.push({ wall: new Date(first + elapsed).toISOString(), elapsedSinceFirstSampleMs: elapsed,
      parent: 1, health: true, agentRtcChildren: [{ pid: 2 }], children: [{ pid: 2, port: 1234 }],
      engine: { pid: 3, port: 5678, state: 'ready', capabilities: { hardware_encoder: true, encoder: 'vt', encoder_state: 'hardware_active' } },
      logs: [{ path: 'agent.log', engineNotReady: 0, disconnected: 0 }, { path: 'engine.log', engineNotReady: 0, disconnected: 0 }] });
  }
  rows.push({ wall: new Date(first + total).toISOString(), elapsedSinceFirstSampleMs: total,
    parent: 1, health: true, agentRtcChildren: [{ pid: 2 }], children: [{ pid: 2, port: 1234 }],
    engine: { pid: 3, port: 5678, state: 'ready', capabilities: { hardware_encoder: true, encoder: 'vt', encoder_state: 'hardware_active' } },
    logs: [{ path: 'agent.log', engineNotReady: 0, disconnected: 0 }, { path: 'engine.log', engineNotReady: 0, disconnected: 0 }] });
  const baselinePath = join(dir, 'soak-baseline.json');
  fs.writeFileSync(baselinePath, JSON.stringify({ startedAt: baseline, package: { sha256: 'a'.repeat(64) },
    agent: { pid: 1, path: 'agent.log' }, bridge: { pid: 2, port: 1234 },
    engine: { pid: 3, port: 5678, state: 'ready', hardware: true, encoder: 'vt', path: 'engine.log' } }));
  const run = rowsToWrite => {
    fs.writeFileSync(paths[0], rowsToWrite.map(row => JSON.stringify(row)).join('\n'));
    const result = spawnSync(process.execPath, [fileURLToPath(new URL('../../../.agents/e2e/verify-runtime-soak.mjs', import.meta.url)), paths[0], baselinePath], { encoding: 'utf8' });
    return JSON.parse(result.stdout);
  };
  const ok = run(rows);
  assert.equal(ok.passed, true, JSON.stringify(ok.issues));
  assert.equal(ok.monotonicSampledSeconds, 86400);
  // Wall clock jumped ahead, but monotonic elapsed did not: must fail.
  const jumped = rows.map((row, index) => index === rows.length - 1 ? { ...row, elapsedSinceFirstSampleMs: 60_000 } : row);
  const rejected = run(jumped);
  assert.equal(rejected.passed, false);
  assert.equal(rejected.meets24HourWindow, false);
  // Static desktop (no decoded frame growth) is allowed in the viewer gate.
  const traceSample = { kind: 'sample', transportState: 'rtc-live', peerConnection: 'connected', width: 3840, height: 2160,
    local: 'host', remote: 'relay', framesDecoded: 42, peerAttempt: 1 };
  const auditPaths = ['watch', 'baseline', 'summary', 'trace'].map(name => join(dir, name));
  fs.writeFileSync(auditPaths[0], samples(10000).map(row => JSON.stringify({ ...row, parent: 1, health: true,
    agentRtcChildren: [{ pid: 2 }], children: [{ pid: 2, port: 1234 }], engineBridges: [{ pid: 2, ppid: 1 }],
    engine: { pid: 3, port: 5678, state: 'ready' }, logs: [{ path: 'agent.log' }, { path: 'engine.log' }],
    elapsedSinceFirstSampleMs: 1000 })).join('\n'));
  fs.writeFileSync(auditPaths[1], JSON.stringify({ startedAt: baseline, package: { sha256: 'a'.repeat(64) },
    agent: { pid: 1, path: 'agent.log' }, bridge: { pid: 2, port: 1234 },
    engine: { pid: 3, port: 5678, state: 'ready', path: 'engine.log' } }));
  fs.writeFileSync(auditPaths[2], JSON.stringify({ packageSha256: 'a'.repeat(64), samples: 2, liveSamples: 2, connectedSamples: 2 }));
  fs.writeFileSync(auditPaths[3], [{ kind: 'meta', summary: { pairs: ['host->relay'] } },
    { ...traceSample, framesDecoded: 10 }, { ...traceSample, framesDecoded: 10 }].map(JSON.stringify).join('\n'));
  const audit = spawnSync(process.execPath, [fileURLToPath(new URL('../../../.agents/e2e/audit-acceptance-criteria.mjs', import.meta.url)), ...auditPaths], { encoding: 'utf8' });
  const auditResult = JSON.parse(audit.stdout);
  // The run above has no growth (static desktop) so the viewer criterion still fails;
  // it must not fail merely because framesDecoded is equal between samples.
  assert.equal(auditResult.criteria.find(criterion => criterion.id === 2).passed, false);
  assert.equal(audit.stderr.includes('framesDecoded'), false);
});

test('audit accepts viewer summary emitted by desk-public-rtc (traceSummary shape)', t => {
  const dir = fs.mkdtempSync(join(tmpdir(), 'desk-acceptance-rtc-shape-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const paths = ['watch', 'baseline', 'summary', 'trace'].map(name => join(dir, name));
  const sha256 = 'a'.repeat(64);
  const first = Date.parse(baseline) + 1000;
  const rows = [];
  for (let elapsed = 0; elapsed < 86_400_000; elapsed += 25_000) {
    rows.push({ wall: new Date(first + elapsed).toISOString(), elapsedSinceFirstSampleMs: elapsed,
      parent: 1, health: true, agentRtcChildren: [{ pid: 2 }], children: [{ pid: 2, port: 1234 }],
      engineBridges: [{ pid: 2, ppid: 1 }], engine: { pid: 3, port: 5678, state: 'ready' },
      logs: [{ path: 'agent.log' }, { path: 'engine.log' }] });
  }
  rows.push({ wall: new Date(first + 86_400_000).toISOString(), elapsedSinceFirstSampleMs: 86_400_000,
    parent: 1, health: true, agentRtcChildren: [{ pid: 2 }], children: [{ pid: 2, port: 1234 }],
    engineBridges: [{ pid: 2, ppid: 1 }], engine: { pid: 3, port: 5678, state: 'ready' },
    logs: [{ path: 'agent.log' }, { path: 'engine.log' }] });
  fs.writeFileSync(paths[0], rows.map(row => JSON.stringify(row)).join('\n'));
  fs.writeFileSync(paths[1], JSON.stringify({ startedAt: baseline, package: { sha256 },
    agent: { pid: 1, path: 'agent.log' }, bridge: { pid: 2, port: 1234 }, engine: { pid: 3, port: 5678, state: 'ready', path: 'engine.log' } }));
  const sample = { kind: 'sample', transportState: 'rtc-live', peerConnection: 'connected', width: 3840, height: 2160,
    local: 'host', remote: 'relay', framesDecoded: 10, peerAttempt: 1 };
  fs.writeFileSync(paths[3], [{ kind: 'meta', summary: { pairs: ['host->relay'], sampleCount: 2 } },
    { ...sample, framesDecoded: 10 }, { ...sample, framesDecoded: 20 }].map(JSON.stringify).join('\n'));
  // desk-public-rtc-shaped summary: no samples/liveSamples fields, only traceSummary + connectedSamples.
  fs.writeFileSync(paths[2], JSON.stringify({ packageSha256: sha256, traceSummary: { pairs: ['host->relay'], sampleCount: 2 },
    connectedSamples: 2 }));
  const result = spawnSync(process.execPath, [fileURLToPath(new URL('../../../.agents/e2e/audit-acceptance-criteria.mjs', import.meta.url)), ...paths], { encoding: 'utf8' });
  const audit = JSON.parse(result.stdout);
  assert.equal(audit.criteria.find(criterion => criterion.id === 2).passed, true, JSON.stringify(audit.criteria));
  assert.equal(result.status, 0);
});
