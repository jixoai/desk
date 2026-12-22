#!/usr/bin/env node
import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { mkdtempSync, existsSync, readFileSync, rmSync } from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

const root = resolve(fileURLToPath(new URL('..', import.meta.url)));
const release = join(root, 'release');
const temp = mkdtempSync(join(tmpdir(), 'desk-package-test-'));
const npmCommand = process.platform === 'win32'
  ? {
      command: process.execPath,
      prefix: [join(dirname(process.execPath), 'node_modules', 'npm', 'bin', 'npm-cli.js')],
    }
  : { command: 'npm', prefix: [] };
let relay;
let relayError = '';
let relayExited;

function get(port, path) {
  return new Promise((resolveResponse, reject) => {
    const request = http.get({
      hostname: '127.0.0.1',
      port,
      path,
      headers: { host: `localhost:${port}` },
      timeout: 5000,
    }, (response) => {
      response.resume();
      response.once('end', () => resolveResponse(response.statusCode));
    });
    request.once('error', reject);
    request.once('timeout', () => request.destroy(new Error('request timed out')));
  });
}

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { encoding: 'utf8', ...options });
  if (result.error) throw result.error;
  if (result.status !== 0) {
    throw new Error(`${command} ${args.join(' ')} failed (${result.status}): ${result.stderr}`);
  }
  return (result.stdout ?? '').trim();
}

async function freePort() {
  const server = net.createServer();
  server.listen(0, '127.0.0.1');
  await new Promise((resolveListen, reject) => {
    server.once('listening', resolveListen);
    server.once('error', reject);
  });
  const address = server.address();
  assert.ok(address && typeof address === 'object');
  await new Promise((resolveClose, reject) => server.close((error) => error ? reject(error) : resolveClose()));
  return address.port;
}

async function stopRelay() {
  if (!relay || relay.exitCode !== null) return;
  relay.kill();
  const timeout = () => new Promise((resolveTimeout) => {
    const timer = setTimeout(() => resolveTimeout(false), 3000);
    timer.unref();
  });
  if (await Promise.race([relayExited, timeout()]) === false) {
    relay.kill('SIGKILL');
    await Promise.race([relayExited, timeout()]);
  }
}

try {
  assert.ok(existsSync(join(release, 'dist/desk.js')), 'missing release; run pnpm bundle first');

  const packName = run(npmCommand.command, [...npmCommand.prefix, 'pack', '--silent', '--pack-destination', temp], { cwd: release }).split('\n').at(-1);
  const tarball = join(temp, packName);
  console.log(`tarball: ${packName}`);
  run(npmCommand.command, [...npmCommand.prefix, 'install', '--prefix', temp, '--no-audit', '--no-fund', tarball], { cwd: root });

  const packageRoot = join(temp, 'node_modules', '@fde2e', 'desk');
  const screenRelayCli = join(packageRoot, 'node_modules', 'screen-relay', 'dist', 'cli', 'relay.mjs');
  const screenRelayRevision = readFileSync(join(packageRoot, 'engine-source-revision.txt'), 'utf8').trim();
  assert.ok(existsSync(screenRelayCli), 'package is missing the bundled screen-relay CLI');
  assert.equal(screenRelayRevision, 'ac44b348deae5809c47c7fb75c1d5c4711f8486f');
  const screenRelayHelp = run(process.execPath, [screenRelayCli, 'up', '--help']);
  assert.match(screenRelayHelp, /--codec <CODEC>/, 'bundled screen-relay CLI must support codec lanes');
  console.log(`screen-relay source: ${screenRelayRevision.slice(0, 7)}; --codec: ok`);

  const supportedTargets = [
    ['darwin-arm64', 'desk-rtc'], ['darwin-x64', 'desk-rtc'],
    ['linux-arm64', 'desk-rtc'], ['linux-x64', 'desk-rtc'],
    ['win32-arm64', 'desk-rtc.exe'], ['win32-x64', 'desk-rtc.exe'],
    ['darwin-arm64', 'desk-cu'], ['darwin-x64', 'desk-cu'],
    ['linux-arm64', 'desk-cu'], ['linux-x64', 'desk-cu'],
    ['win32-arm64', 'desk-cu.exe'], ['win32-x64', 'desk-cu.exe'],
  ];
  for (const [target, executable] of supportedTargets) {
    assert.ok(existsSync(join(packageRoot, 'bin', target, executable)), `package is missing ${target}/${executable}`);
  }

  const cli = join(packageRoot, 'dist', 'desk.js');
  const version = run(process.execPath, [cli, 'version']);
  run(process.execPath, [cli, '--help'], { stdio: 'ignore' });
  console.log(`desk version: ${version}; help: ok`);

  const platform = `${process.platform}-${process.arch}`;
  const rtcName = process.platform === 'win32' ? 'desk-rtc.exe' : 'desk-rtc';
  const rtcBinary = join(packageRoot, 'bin', platform, rtcName);
  console.log(run(process.execPath, [join(root, 'scripts/test-rtc-package.mjs'), rtcBinary, version]));

  // Minimal CU smoke: the binary must start and report its version. Serving
  // would touch the desktop, which package tests must not do.
  const cuName = process.platform === 'win32' ? 'desk-cu.exe' : 'desk-cu';
  const cuBinary = join(packageRoot, 'bin', platform, cuName);
  const cuVersion = run(cuBinary, ['version']);
  assert.match(cuVersion, /^\d+\.\d+\.\d+/, `unexpected desk-cu version: ${cuVersion}`);
  console.log(`desk-cu version: ${cuVersion}`);

  const port = await freePort();
  relay = spawn(process.execPath, [join(packageRoot, 'dist', 'desk-relay.js')], {
    env: {
      ...process.env,
      APP_ORIGIN: `http://localhost:${port}`,
      ADMIN_PASSWORD: 'test',
      DATA_DIR: join(temp, 'data'),
      PORT: String(port),
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  relayExited = new Promise((resolveExit) => relay.once('exit', resolveExit));
  relay.once('error', (error) => { relayError += `${error.message}\n`; });
  relay.stderr.setEncoding('utf8');
  relay.stderr.on('data', (chunk) => { relayError += chunk; });
  relay.stdout.setEncoding('utf8');
  relay.stdout.on('data', (chunk) => { relayError += chunk; });

  let healthy = false;
  for (let attempt = 0; attempt < 40; attempt++) {
    if (relay.exitCode !== null) throw new Error(`desk-relay exited early (${relay.exitCode}): ${relayError}`);
    try {
      if (await get(port, '/api/health') === 200) {
        healthy = true;
        break;
      }
    } catch { /* relay is not ready yet */ }
    await delay(250);
  }
  assert.ok(healthy, `desk-relay health check failed: ${relayError}`);
  assert.equal(await get(port, '/'), 200, 'desk-relay web check failed');
  console.log('desk-relay health and web: ok');
  console.log('package smoke test passed');
} finally {
  await stopRelay();
  rmSync(temp, { recursive: true, force: true });
}
