#!/usr/bin/env node
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { readFileSync, writeFileSync, renameSync } from 'node:fs';
import { join } from 'node:path';

const [root] = process.argv.slice(2);
assert.ok(root, 'usage: node run-runtime-soak.mjs OUTPUT_DIR');
const baseline = JSON.parse(readFileSync(join(root, 'soak-baseline.json'), 'utf8'));
const run = 'runtime';
function state(value) {
  const path = join(root, 'status.json');
  writeFileSync(path + '.tmp', JSON.stringify({ updatedAt: new Date().toISOString(), ...value }, null, 2) + '\n');
  renameSync(path + '.tmp', path);
}
function execute(script, args, output) {
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [join(root, script), ...args], {
      env: { ...process.env, WORK: root }, stdio: ['ignore', 'pipe', 'pipe'],
    });
    let stdout = '', stderr = '';
    child.stdout.on('data', chunk => { stdout += chunk; });
    child.stderr.on('data', chunk => { stderr += chunk; });
    child.once('error', reject);
    child.once('close', code => {
      writeFileSync(join(root, output), stdout);
      if (stderr) writeFileSync(join(root, output + '.stderr'), stderr);
      resolve({ code, stdout });
    });
  });
}
try {
  state({ state: 'running', acceptancePassed: false, startedAt: baseline.startedAt, durationSeconds: baseline.durationSeconds });
  const watched = await execute('watch-runtime-window.mjs', [run, 'agent.pid', String(baseline.durationSeconds),
    String(baseline.engine.port), baseline.sessionFile, baseline.agent.path, baseline.engine.path, 'soak-baseline.json'], 'monitor-result.json');
  if (watched.code !== 0) throw new Error('runtime monitor exited ' + watched.code);
  const verified = await execute('verify-runtime-soak.mjs', [join(root, run + '.jsonl'), join(root, 'soak-baseline.json')], 'verification.json');
  const verification = JSON.parse(verified.stdout);
  state({ state: 'completed', acceptancePassed: verified.code === 0 && verification.passed === true,
    runtimeAcceptancePassed: verified.code === 0 && verification.passed === true,
    hardwareEncodingContinuityPassed: verification.hardwareEncodingContinuityPassed,
    startedAt: baseline.startedAt, verification: 'verification.json',
    note: 'Runtime topology, health and log acceptance only. Codec, browser and public media quality require their own evidence.' });
  process.exitCode = verified.code === 0 ? 0 : 1;
} catch (error) {
  state({ state: 'failed', acceptancePassed: false, error: error.message });
  process.exitCode = 1;
}
