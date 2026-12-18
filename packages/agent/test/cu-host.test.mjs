import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

const {
  cuChildEnv, cuHealth, isLoopbackCuUrl, isLoopbackIpAddress, parseCuEndpoint, resolveCuBinary,
  sanitizeCuLog, startCuService,
} = await import('../dist/cu.js');
const { ensureEngineWithRetry } = await import('../dist/engine.js');

const exe = process.platform === 'win32' ? 'desk-cu.exe' : 'desk-cu';

function makeExecutable(path) {
  mkdirSync(join(path, '..'), { recursive: true });
  writeFileSync(path, '');
  if (process.platform !== 'win32') chmodSync(path, 0o755);
}

function layout() {
  const root = mkdtempSync(join(tmpdir(), 'desk-cu-bin-'));
  const here = join(root, 'release', 'dist');
  mkdirSync(here, { recursive: true });
  return { root, here, cleanup: () => rmSync(root, { recursive: true, force: true }) };
}

function withCleanEnv(fn) {
  const previous = process.env.DESK_CU_BIN;
  delete process.env.DESK_CU_BIN;
  try { return fn(); } finally {
    if (previous === undefined) delete process.env.DESK_CU_BIN;
    else process.env.DESK_CU_BIN = previous;
  }
}

class FakeChild {
  constructor(pid) {
    this.pid = pid;
    this.exited = false;
    this.stdin = {
      ended: false,
      end: () => {
        this.stdin.ended = true;
        queueMicrotask(() => this.exit(0, null));
      },
    };
    this.stdout = new EventEmitter();
    this.stderr = new EventEmitter();
    this.exitListeners = [];
    this.errorListeners = [];
    this.kills = [];
  }

  once(event, listener) {
    if (event === 'exit') this.exitListeners.push(listener);
    else if (event === 'error') this.errorListeners.push(listener);
    return this;
  }

  exit(code = 0, signal = null) {
    if (this.exited) return;
    this.exited = true;
    for (const listener of this.exitListeners.splice(0)) listener(code, signal);
  }

  fail(error) {
    for (const listener of this.errorListeners.splice(0)) listener(error);
  }

  kill(signal) {
    if (this.exited) return false;
    this.kills.push(signal);
    queueMicrotask(() => this.exit(null, signal));
    return true;
  }
}

class StubbornChild extends FakeChild {
  constructor(pid) {
    super(pid);
    this.stdin.end = () => { this.stdin.ended = true; };
  }

  kill(signal) {
    if (this.exited) return false;
    this.kills.push(signal);
    if (signal === 'SIGKILL') queueMicrotask(() => this.exit(null, 'SIGKILL'));
    return true;
  }
}

function statefulHarness() {
  const state = { spawns: 0, healthy: true };
  const spawned = [];
  const discover = async () => state.spawns === 0 || !state.healthy ? null : {
    endpoint: { contract_version: 1, base_url: `http://127.0.0.1:${5000 + state.spawns}`, pid: 100 + state.spawns },
    health: { ok: true, contract_version: 1 },
  };
  const spawn = (command, args, options) => {
    state.spawns += 1;
    state.healthy = true;
    const child = new FakeChild(100 + state.spawns);
    spawned.push({ child, command, args, options });
    return child;
  };
  return { state, spawned, discover, spawn };
}

function logSink() {
  const info = [];
  const warn = [];
  const error = [];
  return {
    info, warn, error,
    log: {
      info: (message) => info.push(message),
      warn: (message) => warn.push(message),
      error: (message) => error.push(message),
      debug: () => {},
    },
  };
}

const waitFor = async (predicate, timeoutMs = 1_000) => {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (predicate()) return true;
    await new Promise((done) => { setTimeout(done, 5); });
  }
  return predicate();
};

test('packaged desk-cu beats a stale repo go/bin build', () => withCleanEnv(() => {
  const { root, here, cleanup } = layout();
  try {
    const packaged = join(root, 'release', 'bin', `${process.platform}-${process.arch}`, exe);
    makeExecutable(packaged);
    makeExecutable(join(root, 'go', 'bin', exe));
    assert.equal(resolveCuBinary(here), packaged);
  } finally { cleanup(); }
}));

test('source layout falls back to go/bin and honours DESK_CU_BIN', () => {
  const { root, cleanup } = layout();
  const here = join(root, 'packages', 'agent', 'src');
  mkdirSync(here, { recursive: true });
  const repoBuild = join(root, 'go', 'bin', exe);
  makeExecutable(repoBuild);
  const override = join(root, 'custom', exe);
  makeExecutable(override);
  const previous = process.env.DESK_CU_BIN;
  try {
    delete process.env.DESK_CU_BIN;
    assert.equal(resolveCuBinary(here), repoBuild);
    process.env.DESK_CU_BIN = override;
    assert.equal(resolveCuBinary(here), override);
    process.env.DESK_CU_BIN = join(root, 'missing', exe);
    assert.equal(resolveCuBinary(here), null);
  } finally {
    if (previous === undefined) delete process.env.DESK_CU_BIN;
    else process.env.DESK_CU_BIN = previous;
    cleanup();
  }
});

test('discovery rejects non-loopback, credential and non-root endpoints', () => {
  assert.equal(isLoopbackCuUrl('http://127.0.0.1:51342'), true);
  assert.equal(isLoopbackCuUrl('http://localhost:51342/'), true);
  assert.equal(isLoopbackCuUrl('http://[::1]:51342'), true);
  for (const bad of [
    'https://127.0.0.1:51342', 'http://10.0.0.2:51342', 'http://user:pass@127.0.0.1:51342',
    'http://127.0.0.1:51342/path', 'http://127.0.0.1:51342/?x=1', 'http://127.0.0.1:51342#x',
    'http://127.0.0.1', 'not a url',
  ]) assert.equal(isLoopbackCuUrl(bad), false, bad);
  assert.equal(parseCuEndpoint('{"contract_version":2,"base_url":"http://127.0.0.1:1","pid":1}'), null);
  assert.deepEqual(
    parseCuEndpoint('{"contract_version":1,"base_url":"http://127.0.0.1:1","pid":7,"started_at":"2026-12-18T08:00:00Z"}'),
    { contract_version: 1, base_url: 'http://127.0.0.1:1', pid: 7, started_at: '2026-12-18T08:00:00Z' },
  );
  assert.equal(isLoopbackIpAddress('127.0.0.1'), true);
  assert.equal(isLoopbackIpAddress('127.8.9.10'), true);
  assert.equal(isLoopbackIpAddress('::1'), true);
  assert.equal(isLoopbackIpAddress('::ffff:127.0.0.1'), true);
  assert.equal(isLoopbackIpAddress('10.0.0.2'), false);
  assert.equal(isLoopbackIpAddress('192.168.1.1'), false);
});

test('child environment is an allowlist and never carries provider credentials', () => {
  const env = cuChildEnv({
    PATH: '/usr/bin',
    USERPROFILE: 'C:\\Users\\me',
    KEEL_TOKEN: 'keel-secret',
    OPENAI_API_KEY: 'sk-secret',
    DESK_CU_PORT: '51342',
    DESK_CU_STATE_DIR: 'C:\\state\\desk',
    DESK_CU_ENDPOINT: 'http://127.0.0.1:1',
  });
  assert.equal(env.KEEL_TOKEN, undefined);
  assert.equal(env.OPENAI_API_KEY, undefined);
  assert.equal(env.DESK_CU_ENDPOINT, undefined);
  assert.equal(env.PATH, '/usr/bin');
  assert.equal(env.USERPROFILE, 'C:\\Users\\me');
  assert.equal(env.DESK_CU_PORT, '51342');
  assert.equal(env.DESK_CU_STATE_DIR, 'C:\\state\\desk');
});

test('child log lines redact bearer/basic tokens, pairing codes and secrets', () => {
  const line = [
    'req Authorization: Bearer dcu1_abc.def',
    'Authorization: Basic dXNlcjpwYXNz',
    'token=super-secret pairing_code=ABCD-EFGH',
    'pairing code: 7Q3M-9WKD',
    '配对码：WXYZ-2345',
  ].join(' | ');
  const clean = sanitizeCuLog(line);
  assert.doesNotMatch(clean, /dcu1_abc/);
  assert.doesNotMatch(clean, /dXNlcjpwYXNz/);
  assert.doesNotMatch(clean, /super-secret/);
  assert.doesNotMatch(clean, /ABCD-EFGH/);
  assert.doesNotMatch(clean, /7Q3M-9WKD/);
  assert.doesNotMatch(clean, /WXYZ-2345/);
  assert.match(clean, /\[redacted\]/);
});

test('starts one service, keeps stdin open and reaps it gracefully on stop', async () => {
  const h = statefulHarness();
  const logs = logSink();
  const endpointPath = join(tmpdir(), `desk-cu-endpoint-${process.pid}-${Date.now()}.json`);
  const env = { PATH: '/usr/bin', DESK_CU_STATE_DIR: join(tmpdir(), 'desk-cu-state') };
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath,
    env,
    discover: h.discover,
    spawn: h.spawn,
    readinessTimeoutMs: 200,
    stopGraceMs: 100,
  });
  assert.ok(service);
  assert.equal(service.external, false);
  assert.equal(service.baseUrl, 'http://127.0.0.1:5001');
  assert.equal(h.spawned.length, 1);
  assert.deepEqual(h.spawned[0].args, ['serve']);
  assert.equal(h.spawned[0].options.stdio[0], 'pipe');
  assert.equal(h.spawned[0].options.env, env);
  assert.equal(logs.info.some((line) => line.includes('CU 服务就绪')), true);
  await service.stop();
  assert.equal(h.spawned[0].child.stdin.ended, true);
  assert.deepEqual(h.spawned[0].child.kills, []);
  assert.equal(h.state.spawns, 1);
});

test('a crashed service restarts with backoff and resumes discovery', async () => {
  const h = statefulHarness();
  const logs = logSink();
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: h.discover,
    spawn: h.spawn,
    readinessTimeoutMs: 200,
    restartBaseMs: 5,
    stopGraceMs: 100,
  });
  assert.ok(service);
  assert.equal(h.spawned.length, 1);
  h.state.healthy = false;
  h.spawned[0].child.exit(1, null);
  assert.equal(await waitFor(() => h.spawned.length === 2), true, 'service was not restarted');
  assert.equal(await waitFor(() => logs.warn.some((line) => line.includes('意外退出'))), true);
  assert.equal(service.baseUrl, 'http://127.0.0.1:5002');
  await service.stop();
});

test('restart adopts a healthy service instead of spawning a duplicate', async () => {
  const h = statefulHarness();
  const logs = logSink();
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: h.discover,
    spawn: h.spawn,
    readinessTimeoutMs: 200,
    restartBaseMs: 5,
    stopGraceMs: 100,
  });
  assert.ok(service);
  h.spawned[0].child.exit(1, null);
  // Another supervisor won the race while we were backing off.
  h.state.healthy = true;
  assert.equal(await waitFor(() => logs.info.some((line) => line.includes('接续使用'))), true);
  assert.equal(h.spawned.length, 1);
  await service.stop();
});

test('an already healthy service is adopted and never killed by this agent', async () => {
  const logs = logSink();
  let spawned = 0;
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: async () => ({
      endpoint: { contract_version: 1, base_url: 'http://127.0.0.1:6001', pid: 42 },
      health: { ok: true, contract_version: 1 },
    }),
    spawn: () => { spawned += 1; return new FakeChild(1); },
  });
  assert.ok(service);
  assert.equal(service.external, true);
  assert.equal(service.baseUrl, 'http://127.0.0.1:6001');
  await service.stop();
  assert.equal(spawned, 0);
});

test('a missing binary only warns and leaves the rest of the agent running', async () => {
  const logs = logSink();
  const service = await startCuService({
    log: logs.log,
    binary: null,
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: async () => null,
    spawn: () => { throw new Error('must not spawn'); },
  });
  assert.equal(service, null);
  assert.equal(logs.warn.length, 1);
  assert.match(logs.warn[0], /CU API 不可用/);
});

test('an invalid DESK_CU_BIN fails closed instead of falling back to another binary', async () => {
  const previous = process.env.DESK_CU_BIN;
  process.env.DESK_CU_BIN = join(tmpdir(), `missing-desk-cu-${Date.now()}`);
  const logs = logSink();
  try {
    const service = await startCuService({
      log: logs.log,
      endpointPath: join(tmpdir(), 'unused-endpoint.json'),
      env: {},
      discover: async () => null,
      spawn: () => { throw new Error('must not spawn'); },
    });
    assert.equal(service, null);
    assert.match(logs.warn.join('\n'), /DESK_CU_BIN/);
  } finally {
    if (previous === undefined) delete process.env.DESK_CU_BIN;
    else process.env.DESK_CU_BIN = previous;
  }
});

test('each crash schedules exactly one restart and maxRestarts disables the loop', async () => {
  const logs = logSink();
  const spawned = [];
  const spawn = () => {
    const child = new FakeChild(100 + spawned.length);
    spawned.push(child);
    queueMicrotask(() => child.exit(1, null));
    return child;
  };
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: async () => null,
    spawn,
    readinessTimeoutMs: 10,
    restartBaseMs: 1,
    maxRestarts: 2,
    stopGraceMs: 50,
  });
  assert.ok(service);
  assert.equal(await waitFor(() => spawned.length === 3 && logs.error.some((line) => line.includes('停止自动重启')), 500), true);
  await new Promise((done) => { setTimeout(done, 40); });
  assert.equal(spawned.length, 3, 'restart budget must not double-count an exit');
  assert.match(logs.error.join('\n'), /连续 2 次/);
  await service.stop();
});

test('a slow start is re-discovered in the background instead of leaving baseUrl null', async () => {
  const logs = logSink();
  const spawned = [];
  let healthy = false;
  const discover = async () => spawned.length === 0 || !healthy ? null : {
    endpoint: { contract_version: 1, base_url: 'http://127.0.0.1:5001', pid: 101 },
    health: { ok: true, contract_version: 1 },
  };
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover,
    spawn: () => {
      const child = new FakeChild(101);
      spawned.push(child);
      return child;
    },
    readinessTimeoutMs: 10,
    rediscoveryIntervalMs: 10,
    restartBaseMs: 5,
    stopGraceMs: 50,
  });
  assert.ok(service);
  assert.equal(service.baseUrl, null);
  assert.equal(spawned.length, 1);
  healthy = true;
  assert.equal(await waitFor(() => service.baseUrl === 'http://127.0.0.1:5001', 500), true);
  assert.equal(spawned.length, 1);
  await service.stop();
});

test('transient spawn errors keep backing off while fatal codes disable restarts', async () => {
  const transientLogs = logSink();
  const transient = [];
  const transientService = await startCuService({
    log: transientLogs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: async () => transient.length >= 2 ? {
      endpoint: { contract_version: 1, base_url: 'http://127.0.0.1:5002', pid: 102 },
      health: { ok: true, contract_version: 1 },
    } : null,
    spawn: () => {
      const child = new FakeChild(100 + transient.length);
      transient.push(child);
      if (transient.length === 1) queueMicrotask(() => child.fail(Object.assign(new Error('spawn EAGAIN'), { code: 'EAGAIN' })));
      return child;
    },
    readinessTimeoutMs: 10,
    restartBaseMs: 1,
    stopGraceMs: 50,
  });
  assert.ok(transientService);
  assert.equal(await waitFor(() => transient.length === 2, 500), true);
  assert.match(transientLogs.warn.join('\n'), /将退避重试/);
  await transientService.stop();

  const fatalLogs = logSink();
  let fatalSpawns = 0;
  const fatalService = await startCuService({
    log: fatalLogs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: async () => null,
    spawn: () => {
      fatalSpawns += 1;
      const child = new FakeChild(200 + fatalSpawns);
      queueMicrotask(() => child.fail(Object.assign(new Error('spawn ENOENT'), { code: 'ENOENT' })));
      return child;
    },
    readinessTimeoutMs: 10,
    restartBaseMs: 1,
    stopGraceMs: 50,
  });
  assert.ok(fatalService);
  await new Promise((done) => { setTimeout(done, 60); });
  assert.equal(fatalSpawns, 1);
  assert.match(fatalLogs.error.join('\n'), /不可恢复/);
  await fatalService.stop();
});

test('stop escalates stdin EOF to SIGTERM and then SIGKILL', async () => {
  const logs = logSink();
  const child = new StubbornChild(301);
  let discoveries = 0;
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: async () => {
      discoveries += 1;
      if (discoveries === 1) return null;
      return {
        endpoint: { contract_version: 1, base_url: 'http://127.0.0.1:5003', pid: 301 },
        health: { ok: true, contract_version: 1 },
      };
    },
    spawn: () => child,
    readinessTimeoutMs: 50,
    stopGraceMs: 60,
  });
  assert.ok(service);
  await service.stop();
  assert.equal(child.stdin.ended, true);
  assert.deepEqual(child.kills, ['SIGTERM', 'SIGKILL']);
});

test('a healthy external service wins the race and the in-flight child is stopped', async () => {
  const logs = logSink();
  const children = [];
  let discoveries = 0;
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: async () => {
      discoveries += 1;
      if (discoveries === 1) return null;
      return {
        endpoint: { contract_version: 1, base_url: 'http://127.0.0.1:6002', pid: 402 },
        health: { ok: true, contract_version: 1 },
      };
    },
    spawn: () => {
      const child = new FakeChild(401);
      children.push(child);
      return child;
    },
    readinessTimeoutMs: 100,
    stopGraceMs: 50,
  });
  assert.ok(service);
  assert.equal(service.external, true);
  assert.equal(service.baseUrl, 'http://127.0.0.1:6002');
  assert.equal(children.length, 1);
  assert.equal(children[0].stdin.ended, true);
  await new Promise((done) => { setTimeout(done, 260); });
  assert.deepEqual(children[0].kills, []);
  await service.stop();
});

test('engine startup failure does not stop desk-cu or close its stdin', async () => {
  const h = statefulHarness();
  const logs = logSink();
  const service = await startCuService({
    log: logs.log,
    binary: '/fake/desk-cu',
    endpointPath: join(tmpdir(), 'unused-endpoint.json'),
    env: {},
    discover: h.discover,
    spawn: h.spawn,
    readinessTimeoutMs: 50,
    stopGraceMs: 50,
  });
  assert.ok(service);
  assert.equal(service.baseUrl, 'http://127.0.0.1:5001');
  let attempts = 0;
  const engine = await ensureEngineWithRetry({
    mode: { port: 8080 },
    log: logs.log,
    isStopping: () => false,
    maxAttempts: 2,
    initialDelayMs: 1,
    sleep: async () => {},
    ensure: async () => {
      attempts += 1;
      throw new Error('screen-relay exited with code 1');
    },
  });
  assert.equal(engine, null);
  assert.equal(attempts, 2);
  const discovery = await h.discover();
  assert.equal(discovery?.health.ok, true, 'CU health must stay available after engine failure');
  assert.equal(service.baseUrl, 'http://127.0.0.1:5001');
  assert.equal(h.spawned[0].child.stdin.ended, false);
  assert.equal(h.spawned[0].child.kills.length, 0);
  await service.stop();
});

test('health probes reject redirects and accept localhost only through loopback', async () => {
  const redirect = createServer((_request, response) => {
    response.writeHead(302, { Location: 'http://example.com/cu/v1/health' });
    response.end();
  });
  const ok = createServer((_request, response) => {
    response.writeHead(200, { 'content-type': 'application/json' });
    response.end(JSON.stringify({ ok: true, contract_version: 1, server_version: '0.1.0' }));
  });
  await new Promise((done) => redirect.listen(0, '127.0.0.1', done));
  await new Promise((done) => ok.listen(0, '127.0.0.1', done));
  try {
    const redirectPort = redirect.address().port;
    const okPort = ok.address().port;
    assert.equal(await cuHealth(`http://127.0.0.1:${redirectPort}`), null);
    assert.ok(await cuHealth(`http://127.0.0.1:${okPort}`));
    // localhost must resolve to loopback before any request is sent.
    assert.ok(await cuHealth(`http://localhost:${okPort}`));
  } finally {
    await new Promise((done) => redirect.close(done));
    await new Promise((done) => ok.close(done));
  }
});
