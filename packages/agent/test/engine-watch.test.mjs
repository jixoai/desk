import assert from 'node:assert/strict';
import { test } from 'node:test';
import { checkEngine } from '../dist/engine.js';

const engine = { port: 8001, token: null, status: { state: 'ready', port: 8001, bind: '127.0.0.1' } };

function run(health) {
  const calls = [];
  return checkEngine(engine, {
    healthy: async info => {
      assert.equal(info, engine.status);
      calls.push('probe');
      return health.shift() ?? false;
    },
    wait: async ms => { calls.push(ms); },
  }).then(ok => ({ ok, calls }));
}

test('a healthy engine needs one probe and no CLI calls', async () => {
  assert.deepEqual(await run([true]), { ok: true, calls: ['probe'] });
});

test('a restart between health checks keeps the agent and bridge running', async () => {
  assert.deepEqual(await run([false, false, true]), {
    ok: true, calls: ['probe', 500, 'probe', 1000, 'probe'],
  });
});

test('an unhealthy engine fails after bounded retries', async () => {
  assert.deepEqual(await run([]), {
    ok: false, calls: ['probe', 500, 'probe', 1000, 'probe'],
  });
});

test('a stale ready marker cannot mask a listener that never becomes healthy', async () => {
  assert.equal((await run([false, false, false, false])).ok, false);
});

import { recoverEngine } from '../dist/engine.js';
const local = { ...engine.status, tokenFile: '/test/session-token' };
const failure = { ...local, state: 'failed', error: { message: 'engine not ready after 30s' } };
async function recovery(statuses, next = local, healthy = true, failures = []) {
  const handle = { ...engine, status: local };
  const starts = [];
  const ok = await recoverEngine(handle, { warn() {}, info() {} }, {
    status: async () => statuses.shift(), wait: async () => {}, healthy: async () => healthy,
    start: async ({ port, fps, resolution }) => {
      starts.push({ fps: fps ?? null, resolution: resolution ?? null });
      if (starts.length <= failures.length) throw new Error(failures[starts.length - 1]);
      return { port, status: next, token: 'new' };
    },
  });
  return [ok, starts, handle.token];
}

test('retry a timed out same-port startup once, retaining the bridge and reading the new token', async () => {
  assert.deepEqual(await recovery([{ ...local, state: 'starting' }, failure]), [true, [{ fps: null, resolution: null }], 'new']);
  assert.deepEqual(await recovery([failure], local, false), [false, [{ fps: null, resolution: null }], null]);
  assert.deepEqual(await recovery([failure], { ...local, port: 8002 }), [false, [{ fps: null, resolution: null }], null]);
});

test('after a second explicit startup timeout retries once with a 30 fps ceiling', async () => {
  assert.deepEqual(await recovery([failure], local, true, ['screen-relay 未能就绪: engine not ready after 30s']), [true, [{ fps: null, resolution: null }, { fps: 30, resolution: null }], 'new']);
});

test('a transient macOS 0x0 capture size retries the same engine port once at 30 fps', async () => {
  const captureFailure = { ...failure, error: { message: 'engine exited with code 1: capture: Unsupported display size 0x0 for H.264 level 5.2 at 60 fps' } };
  assert.deepEqual(await recovery([captureFailure]), [true, [{ fps: 30, resolution: null }], 'new']);
});

test('a second 0x0 capture failure ends the bounded recovery attempt', async () => {
  const captureFailure = { ...failure, error: { message: 'engine exited with code 1: capture: Unsupported display size 0x0 for H.264 level 5.2 at 60 fps' } };
  assert.deepEqual(await recovery([captureFailure], local, true, [
    'engine exited with code 1: capture: Unsupported display size 0x0 for H.264 level 5.2 at 30 fps',
    'engine exited with code 1: capture: Screen capture stopped: no displays (-3815)',
    'engine exited with code 1: capture: Screen capture stopped: no displays (-3815)',
  ]), [false, [
    { fps: 30, resolution: null },
    { fps: 30, resolution: null },
    { fps: 30, resolution: null },
  ], null]);
});

test('a temporarily stopped screen capture retries at 30 fps on the original port', async () => {
  const captureFailure = { ...failure, error: { message: 'engine exited with code 1: capture worker stopped: Screen capture stopped: no displays (-3815)' } };
  assert.deepEqual(await recovery([captureFailure]), [true, [{ fps: 30, resolution: null }], 'new']);
});

test('an unexpected engine process exit retries with its existing mode and keeps the bridge port', async () => {
  const processFailure = {
    ...failure,
    fps: 30,
    resolution: '3840x2160',
    error: { reason: 'component_failed', component: 'engine', message: 'engine exited with code 0: relay stopped' },
  };
  assert.deepEqual(await recovery([processFailure]), [true, [{ fps: 30, resolution: '3840x2160' }], 'new']);
});

test('an engine process exit keeps its failure classification when the old resolution is present', async () => {
  const processFailure = {
    ...failure,
    fps: 30,
    resolution: '3840x2160',
    error: { reason: 'component_failed', component: 'engine', message: 'engine exited with code 0: relay stopped' },
  };
  const warnings = [];
  const handle = { ...engine, status: local };
  await recoverEngine(handle, { warn: message => warnings.push(message), info() {} }, {
    status: async () => processFailure,
    wait: async () => {},
    healthy: async () => true,
    start: async ({ port }) => ({ port, status: local, token: 'new' }),
  });
  assert.equal(warnings[0], '检测到 engine 进程退出，保留原端口与 WebRTC 桥尝试恢复');
});

test('a missing matching loopback engine is not adopted after session failure', async () => {
  const captureFailure = { ...failure, error: { message: 'capture: Screen capture stopped: no displays (-3815)' } };
  assert.deepEqual(await recovery([{ ...captureFailure, tokenFile: null }]), [false, [], null]);
  assert.deepEqual(await recovery([{ ...captureFailure, bind: '0.0.0.0' }]), [false, [], null]);
});

test('a reported desktop dimension change retries at its concrete new resolution', async () => {
  const sizeFailure = { ...failure, error: { message: 'capture failed: The display changed from 3840x2160 to 1920x1080 or moved' } };
  assert.deepEqual(await recovery([sizeFailure]), [true, [{ fps: 30, resolution: '1920x1080' }], 'new']);
});

test('a 30 fps recovery that detects a new display size retries with the new dimensions', async () => {
  assert.deepEqual(await recovery([failure], local, true, [
    'screen-relay 未能就绪: engine not ready after 30s',
    'screen-relay 未能就绪: capture failed: The display changed from 3840x2160 to 1920x1080 or moved',
  ]), [true, [
    { fps: null, resolution: null },
    { fps: 30, resolution: null },
    { fps: 30, resolution: '1920x1080' },
  ], 'new']);
});

test('watchdog ignores stopped, unrelated, public or unconfirmed failures', async () => {
  for (const patch of [{ state: 'stopped' }, { bind: '0.0.0.0' }, { tokenFile: 'changed' }, { port: 8002 }, { error: null }, { error: { message: 'some unrelated engine failure' } }]) {
    assert.deepEqual(await recovery([{ ...failure, ...patch }]), [false, [], null]);
  }
  assert.deepEqual(await recovery([{ ...failure, error: { reason: 'component_failed', component: 'rtc', message: 'engine exited with code 0' } }]), [false, [], null]);
  assert.deepEqual(await recovery([local], local, false), [false, [], null]);
});
