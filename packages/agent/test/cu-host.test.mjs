import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

const {
  cuChildEnv, isLoopbackCuUrl, parseCuEndpoint, resolveCuBinary, sanitizeCuLog, startCuService,
} = await import('../dist/cu.js');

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
    for (const listener of this.exitListeners.splice(0)) listener(code, signal);
  }

  fail(error) {
    for (const listener of this.errorListeners.splice(0)) listener(error);
  }

  kill(signal) {
    this.kills.push(signal);
    queueMicrotask(() => this.exit(null, signal));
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

test('child log lines redact bearer tokens, pairing material and secrets', () => {
  const line = 'req Authorization: Bearer dcu1_abc.def token=super-secret pairing_code=ABCD-EFGH';
  const clean = sanitizeCuLog(line);
  assert.doesNotMatch(clean, /dcu1_abc/);
  assert.doesNotMatch(clean, /super-secret/);
  assert.doesNotMatch(clean, /ABCD-EFGH/);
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
