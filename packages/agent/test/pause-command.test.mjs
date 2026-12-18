import { test } from 'node:test';
import assert from 'node:assert/strict';
import { once } from 'node:events';
import { spawn } from 'node:child_process';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { setTimeout as wait } from 'node:timers/promises';
import { WebSocketServer } from 'ws';
import { TunnelClient } from '../dist/tunnel.js';
import { readPauseState, writePauseState } from '../dist/pause.js';
import { claimAgentPid, readPid, writePidFile } from '../dist/daemon.js';
const runFile = promisify(execFile);

const root = mkdtempSync(join(tmpdir(), 'desk-commands-'));
process.env.XDG_STATE_HOME = root;
process.once('exit', () => rmSync(root, { recursive: true, force: true }));

test('one foreground owner per state directory', () => {
  writePidFile(process.ppid);
  assert.throws(claimAgentPid, /已在运行/);
  assert.equal(readPid(), process.ppid);
  writePidFile(2147483647);
  claimAgentPid();
  assert.equal(readPid(), process.pid);
  writePidFile(process.ppid);
  claimAgentPid(process.ppid);
  assert.equal(readPid(), process.pid);
});

test('concurrent foreground starters elect exactly one PID owner', {timeout: 10000}, async () => {
  const parallel = join(root, 'parallel');
  const moduleUrl = new URL('../dist/daemon.js', import.meta.url).href;
  const source = `import { claimAgentPid } from ${JSON.stringify(moduleUrl)}; try { claimAgentPid(); await new Promise(r => setTimeout(r, 200)); } catch (error) { console.error(error.message); process.exitCode = 2; }`;
  const children = Array.from({ length: 8 }, () => new Promise((resolve, reject) => {
    const child = spawn(process.execPath, ['--input-type=module', '-e', source], { env: { ...process.env, XDG_STATE_HOME: parallel } });
    let stderr = ''; child.stderr.on('data', chunk => { stderr += chunk; });
    child.once('error', reject);
    child.once('exit', code => resolve({ code, stderr }));
  }));
  const results = await Promise.all(children);
  assert.equal(results.filter(result => result.code === 0).length, 1, JSON.stringify(results));
  assert.equal(results.filter(result => result.code === 2).length, 7, JSON.stringify(results));
});

test('concurrent desk up -d publishes the child PID before releasing the reservation', {timeout: 15000}, async () => {
  const isolated = join(root, 'parallel-detach');
  const configDir = join(isolated, 'config', 'fde2e-desk');
  mkdirSync(configDir, { recursive: true });
  writeFileSync(join(configDir, 'config.json'), JSON.stringify({
    serverUrl: 'http://127.0.0.1:1', token: 'isolated-test', slug: 'isolated', name: 'isolated', viewerHost: 'http://isolated.localhost',
  }));
  const fakeCli = join(isolated, 'screen-relay');
  writeFileSync(fakeCli, '#!/bin/sh\ncase "$1" in status) echo \'{"state":"stopped"}\' ;; up) sleep 1; echo isolated startup failure >&2; exit 1 ;; down) exit 0 ;; esac\n');
  chmodSync(fakeCli, 0o755);
  const cliUrl = new URL('../dist/cli.js', import.meta.url);
  const children = Array.from({ length: 8 }, () => new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [fileURLToPath(cliUrl), 'up', '-d', '--port', '19080'], {
      env: { ...process.env, XDG_CONFIG_HOME: join(isolated, 'config'), XDG_STATE_HOME: join(isolated, 'state'), SCREEN_RELAY_BIN: fakeCli },
      stdio: ['ignore', 'ignore', 'pipe'],
    });
    let stderr = '';
    child.stderr.on('data', chunk => { stderr += chunk; });
    child.once('error', reject);
    child.once('exit', code => resolve({ code, stderr }));
  }));
  const results = await Promise.all(children);
  assert.equal(results.filter(result => result.code === 0).length, 1, JSON.stringify(results));
  assert.equal(results.filter(result => result.code === 1).length, 7, JSON.stringify(results));
  // Engine startup failure must not terminate the agent any more: the daemon
  // stays resident and retries, so its PID remains published until desk down
  // (SIGTERM) reaps it.
  const pidFile = join(isolated, 'state', 'fde2e-desk', 'agent.pid');
  for (let attempt = 0; attempt < 100 && !existsSync(pidFile); attempt++) await wait(50);
  assert.equal(existsSync(pidFile), true, 'daemon PID should stay published while engine retries');
  await runFile(process.execPath, [fileURLToPath(cliUrl), 'down'], {
    env: { ...process.env, XDG_CONFIG_HOME: join(isolated, 'config'), XDG_STATE_HOME: join(isolated, 'state'), SCREEN_RELAY_BIN: fakeCli },
  });
  for (let attempt = 0; attempt < 200 && existsSync(pidFile); attempt++) await wait(50);
  assert.equal(existsSync(pidFile), false);
});

test('down with a stale PID does not stop an engine owned outside this agent', async () => {
  const isolated = join(root, 'stale-stop');
  const moduleUrl = new URL('../dist/daemon.js', import.meta.url).href;
  const source = `import {writePidFile,stopDaemon,readPid} from ${JSON.stringify(moduleUrl)}; writePidFile(2147483647); let calls=0; await stopDaemon({info(){},warn(){},error(){},debug(){}},async()=>{calls++}); console.log(JSON.stringify({calls,pid:readPid()}));`;
  const { stdout } = await runFile(process.execPath, ['--input-type=module', '-e', source], { env: { ...process.env, XDG_STATE_HOME: isolated } });
  assert.deepEqual(JSON.parse(stdout.trim()), { calls: 0, pid: null });
});

test('commands serialize, persist, and report cleanup errors before the next command', {timeout: 5000}, async t => {
  const server = new WebSocketServer({ host: '127.0.0.1', port: 0 });
  await once(server, 'listening');
  const events = [];
  const client = new TunnelClient({ serverUrl: 'http://127.0.0.1:' + server.address().port,
    hello: { type: 'hello' }, log: { info() {}, warn() {}, debug() {} }, deviceToken: 'test',
    paused: false, onPausedChange(value) { writePauseState(value); events.push(readPauseState().paused); },
    async onCommand() { await wait(30); events.push('cleanup'); throw new Error('failed cleanup'); },
  });
  t.after(() => { client.stop(); server.close(); });
  client.start();
  const [socket] = await once(server, 'connection');
  const results = [];
  socket.on('message', data => {
    const msg = JSON.parse(data);
    if (msg.type === 'command-result') results.push([msg.id, msg.ok, msg.paused]);
  });
  for (const action of ['pause', 'resume']) socket.send(JSON.stringify({ type: 'command', id: action, action }));
  for (let n = 0; n < 100 && results.length < 2; n++) await wait(20);
  assert.deepEqual(results, [['pause', false, true], ['resume', true, false]]);
  assert.deepEqual(events, [true, 'cleanup', false]);
});
