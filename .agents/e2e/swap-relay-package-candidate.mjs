#!/usr/bin/env node
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createWriteStream, readFileSync, writeFileSync } from 'node:fs';
import { spawn } from 'node:child_process';
import { setTimeout as delay } from 'node:timers/promises';

const [oldPidArg, relayCli, origin, dataDir, cookieFile, deviceId, logFile, pidFile] = process.argv.slice(2);
assert.ok(pidFile, 'Pass old Relay PID, candidate CLI path, origin, data dir, cookie, device ID, log path and PID path');
const oldPid = Number(oldPidArg);
const oldCommand = execFileSync('ps', ['-p', String(oldPid), '-o', 'command='], { encoding: 'utf8' }).trim();
assert.ok(oldCommand.includes('/tmp/desk-current-final-package.KbaYIv/node_modules/.bin/desk-relay'), 'old Relay PID must be the identified isolated soak Relay');
const oldProcess = execFileSync('ps', ['eww', '-p', String(oldPid)], { encoding: 'utf8' });
function envValue(name) {
  const match = oldProcess.match(new RegExp('(?:^|\\s)' + name + '=([^\\s]+)'));
  assert.ok(match, `old isolated Relay environment lacks ${name}`);
  return match[1];
}
const adminPassword = envValue('ADMIN_PASSWORD');
const cookieSecret = envValue('COOKIE_SECRET');
assert.ok(oldProcess.includes('DATA_DIR=' + dataDir));
assert.ok(oldProcess.includes('APP_ORIGIN=' + origin));
assert.ok(oldProcess.includes('VIEWER_DOMAIN=localhost'), 'soak Relay used explicit loopback override');
const cookie = readFileSync(cookieFile, 'utf8').trim();

async function api(path, method = 'GET', body) {
  const response = await fetch(new URL('/api/' + path, origin), {
    method, headers: { cookie, 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(10000),
  });
  return { response, data: response.headers.get('content-type')?.includes('json') ? await response.json() : null };
}

const initial = await api('devices');
assert.equal(initial.response.status, 200);
const initialDevice = initial.data.devices.find(device => device.id === deviceId);
assert.ok(initialDevice?.online, 'isolated device must be online before Relay replacement');

process.kill(oldPid, 'SIGTERM');
let listenerReleased = false;
for (let i = 0; i < 100; i++) {
  try { execFileSync('lsof', ['-nP', '-iTCP:' + new URL(origin).port, '-sTCP:LISTEN'], { stdio: 'ignore' }); }
  catch { listenerReleased = true; break; }
  await delay(100);
}
assert.ok(listenerReleased, 'old isolated Relay must release its HTTP port before package handoff');

const env = {
  ...process.env,
  ADMIN_PASSWORD: adminPassword,
  COOKIE_SECRET: cookieSecret,
  HOST: '127.0.0.1',
  PORT: new URL(origin).port,
  APP_ORIGIN: origin,
  DATA_DIR: dataDir,
  EXTRA_APP_HOSTS: '127.0.0.1',
};
delete env.VIEWER_DOMAIN;
const log = createWriteStream(logFile, { flags: 'a' });
const relay = spawn(process.execPath, [relayCli], { env, stdio: ['ignore', 'pipe', 'pipe'] });
relay.stdout.pipe(log, { end: false });
relay.stderr.pipe(log, { end: false });
writeFileSync(pidFile, String(relay.pid) + '\n');

async function shutdown() {
  if (relay.exitCode === null) relay.kill('SIGTERM');
}
process.once('SIGTERM', shutdown);
process.once('SIGINT', shutdown);

let ready = false;
for (let i = 0; i < 120; i++) {
  if (relay.exitCode !== null) throw new Error('fixed-candidate Relay exited before health check');
  try { if ((await fetch(origin + '/api/health', { signal: AbortSignal.timeout(700) })).ok) { ready = true; break; } } catch { /* wait for server */ }
  await delay(100);
}
assert.ok(ready, 'fixed-candidate Relay must become healthy');

let device;
for (let i = 0; i < 120; i++) {
  const state = await api('devices');
  device = state.data.devices.find(item => item.id === deviceId);
  if (device?.online) break;
  await delay(250);
}
assert.ok(device?.online, 'device agent must reconnect after isolated Relay restart');
const opened = await api(`devices/${encodeURIComponent(deviceId)}/open`, 'POST', {});
assert.equal(opened.response.status, 200);
const expectedViewerHost = `http://${device.slug}.localhost:${new URL(origin).port}`;
assert.equal(opened.data.viewerHost, expectedViewerHost, 'fixed-candidate Relay must derive localhost domain without VIEWER_DOMAIN override');
console.log(JSON.stringify({ package: 'relay-domain-fixed-candidate', relayPid: relay.pid, oldRelayPid: oldPid,
  explicitViewerDomain: false, online: device.online, viewerHost: opened.data.viewerHost,
  viewerUrlHost: new URL(opened.data.url).host, expectedViewerHost }, null, 2));

await new Promise(resolve => relay.once('exit', resolve));
log.end();
