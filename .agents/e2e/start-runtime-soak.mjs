#!/usr/bin/env node
import assert from 'node:assert/strict';
import { spawn, execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { copyFileSync, readFileSync, writeFileSync, mkdirSync, openSync, closeSync } from 'node:fs';
import { homedir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const [outputDir, packageTarball, rawDuration = '86400'] = process.argv.slice(2);
assert.ok(outputDir && packageTarball, 'usage: node start-runtime-soak.mjs OUTPUT_DIR PACKAGE.tgz [DURATION_SECONDS]');
const durationSeconds = Number(rawDuration);
assert.ok(Number.isFinite(durationSeconds) && durationSeconds > 0);
assert.equal(process.platform, 'darwin', 'this process/listener collector currently supports macOS');
const root = resolve(outputDir);
const stateRoot = process.env.XDG_STATE_HOME || join(homedir(), '.local/state');
const sessionFile = process.env.DESK_SOAK_SESSION_FILE || join(stateRoot, 'screen-relay/default/session.json');
const deskRoot = join(stateRoot, 'fde2e-desk');
const desk = process.env.DESK_SOAK_CLI || join(homedir(), '.local/bin/desk');
const exec = (bin, args) => execFileSync(bin, args, { encoding: 'utf8', timeout: 15000, stdio: ['ignore', 'pipe', 'pipe'] }).trim();
const sha256 = path => createHash('sha256').update(readFileSync(path)).digest('hex');
const status = JSON.parse(exec(desk, ['status', '--json']));
assert.equal(status.daemon.running, true, 'agent must be running');
const parent = status.daemon.pid;
const session = JSON.parse(readFileSync(sessionFile, 'utf8'));
assert.equal(session.state, 'ready', 'engine must be ready');
const processes = exec('ps', ['-ax', '-o', 'pid=,ppid=,comm=,args=']).split('\n').map(line => {
  const [pid, ppid, comm, ...args] = line.trim().split(/\s+/);
  return { pid: Number(pid), ppid: Number(ppid), comm, args: args.join(' ') };
});
const bridgeChildren = processes.filter(row => row.ppid === parent && /desk-rtc/.test(row.comm + ' ' + row.args));
assert.equal(bridgeChildren.length, 1, 'agent must have exactly one desk-rtc child');
const bridge = bridgeChildren[0];
const enginePort = session.port;
assert.ok(new RegExp('(?:^|\\s)--engine-port\\s+' + enginePort + '(?:\\s|$)').test(bridge.args));
const engineBridges = processes.filter(row => /desk-rtc/.test(row.comm + ' ' + row.args) &&
  new RegExp('(?:^|\\s)--engine-port\\s+' + enginePort + '(?:\\s|$)').test(row.args));
assert.equal(engineBridges.length, 1, 'engine must have exactly one bridge');
const listener = exec('lsof', ['-nP', '-a', '-p', String(bridge.pid), '-iTCP', '-sTCP:LISTEN']);
const port = Number(listener.match(/:(\d+)\s+\(LISTEN\)/)?.[1]);
assert.ok(port, 'bridge listener must exist');
const health = await fetch(`http://127.0.0.1:${port}/healthz`, { signal: AbortSignal.timeout(900) });
assert.equal(health.ok && (await health.json()).ok, true);
const version = await fetch(`http://127.0.0.1:${port}/version`, { signal: AbortSignal.timeout(1500) }).then(r => r.json());
const tokenFile = session.tokenFile || join(dirname(sessionFile), 'token');
const token = readFileSync(tokenFile, 'utf8').trim();
const capabilities = await fetch(`http://127.0.0.1:${enginePort}/capabilities`, {
  headers: { Authorization: 'Bearer ' + token }, signal: AbortSignal.timeout(1500),
}).then(r => { assert.equal(r.ok, true); return r.json(); });
const agentLog = join(deskRoot, 'agent.log');
const engineLog = join(dirname(sessionFile), 'engine.log');
const enginePid = session.components?.engine?.pid;
assert.ok(enginePid && processes.some(row => row.pid === enginePid), 'engine process must exist');
const tarball = resolve(packageTarball);
const baseline = {
  startedAt: new Date().toISOString(), durationSeconds,
  package: { tarball, sha256: sha256(tarball), buildCommit: version.commit, version: version.version },
  agent: { pid: parent, path: agentLog, byteOffset: readFileSync(agentLog).length },
  bridge: { pid: bridge.pid, port, processCount: 1 },
  engine: { pid: enginePid, port: enginePort, state: session.state, tokenFile, path: engineLog,
    byteOffset: readFileSync(engineLog).length, tokenSha256: sha256(tokenFile),
    fps: session.fps, resolution: session.resolution, encoder: capabilities.encoder,
    hardware: capabilities.hardware_encoder, encoderState: capabilities.encoder_state },
  sessionFile,
};
mkdirSync(root, { mode: 0o700 });
const scripts = ['watch-runtime-window.mjs', 'runtime-window-utils.mjs', 'verify-runtime-soak.mjs', 'run-runtime-soak.mjs'];
const here = dirname(fileURLToPath(import.meta.url));
for (const script of scripts) copyFileSync(join(here, script), join(root, script));
writeFileSync(join(root, 'soak-baseline.json'), JSON.stringify(baseline, null, 2) + '\n', { mode: 0o600 });
writeFileSync(join(root, 'agent.pid'), String(parent) + '\n', { mode: 0o600 });
const log = openSync(join(root, 'runner.log'), 'a', 0o600);
const child = spawn('/usr/bin/caffeinate', ['-i', process.execPath, join(root, 'run-runtime-soak.mjs'), root], {
  detached: true, stdio: ['ignore', log, log],
});
child.once('error', error => { console.error(error.message); process.exitCode = 1; });
child.unref();
closeSync(log);
console.log(JSON.stringify({ root, runnerPid: child.pid, baseline,
  note: 'Acceptance remains pending until verification.json reports passed after the full sample window.' }, null, 2));
