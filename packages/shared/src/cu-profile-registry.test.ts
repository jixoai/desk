import assert from 'node:assert/strict';
import { test } from 'node:test';
import { mkdtempSync, readdirSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import {
  CuProfileValidationError,
  createDefaultCuProfileDocument,
  type CuProfileDocument,
} from './cu-profile.js';
import {
  CuProfileRevisionConflictError,
  JsonFileCuProfileStore,
  MemoryCuProfileStore,
} from './cu-profile-store.js';
import {
  CuProfileNotFoundError,
  CuProfileRegistry,
  CuProfileRevisionNotFoundError,
} from './cu-profile-registry.js';

function wechat(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: 'wechat',
    match: { exe: 'WeChat.exe' },
    observe: ['pixel'],
    act: ['desk_input', 'desk_macro'],
    ...overrides,
  };
}

function clock(start = 1000): { now: () => number } {
  let value = start;
  return { now: () => value++ };
}

test('upsert increments entry version and document revision through the store', () => {
  const store = new MemoryCuProfileStore();
  const { now } = clock();
  const registry = new CuProfileRegistry({ store, now });

  const created = registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  assert.equal(created.version, 1);
  assert.equal(created.updatedBy, 'user');
  assert.equal(registry.currentRevision(), 1);
  assert.equal(registry.history().length, 2);

  const updated = registry.upsertApp(
    wechat({ observe: ['pixel', 'uia'], act: ['uia_pattern', 'desk_input'] }),
    { expectedRevision: 1, updatedBy: 'ai', note: 'enable uia' },
  );
  assert.equal(updated.version, 2);
  assert.equal(registry.currentRevision(), 2);
  assert.deepEqual(updated.observe, ['pixel', 'uia']);
  assert.equal(registry.history()[2]!.note, 'enable uia');

  const persisted = store.read();
  assert.ok(persisted);
  assert.equal(persisted.document.revision, 2);
  assert.equal(persisted.document.apps[0]!.version, 2);
  assert.equal(persisted.history.length, 3);
});

test('stale expectedRevision is rejected without changing memory or the store', () => {
  const store = new MemoryCuProfileStore();
  const registry = new CuProfileRegistry({ store, now: clock().now });
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  const before = store.read();

  assert.throws(
    () => registry.upsertApp(wechat({ observe: ['pixel', 'uia'], act: ['uia_pattern'] }), {
      expectedRevision: 0,
      updatedBy: 'ai',
    }),
    CuProfileRevisionConflictError,
  );

  assert.equal(registry.currentRevision(), 1);
  assert.equal(registry.getApp('wechat')!.version, 1);
  assert.deepEqual(store.read(), before);
});

test('invalid profile is rejected without bumping the effective version', () => {
  const store = new MemoryCuProfileStore();
  const registry = new CuProfileRegistry({ store, now: clock().now });
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  const before = store.read();

  assert.throws(
    () =>
      registry.upsertApp(wechat({ observe: ['pixel'], act: ['uia_pattern'] }), {
        expectedRevision: 1,
        updatedBy: 'ai',
      }),
    CuProfileValidationError,
  );

  assert.equal(registry.currentRevision(), 1);
  assert.equal(registry.getApp('wechat')!.version, 1);
  assert.deepEqual(store.read(), before);
});

test('new tasks use the new version while old tasks keep the pinned version', () => {
  const registry = new CuProfileRegistry({ now: clock().now });
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });

  const taskA = registry.pinTask('task-a', { exe: 'WeChat.exe' });
  assert.equal(taskA.profileId, 'wechat');
  assert.equal(taskA.version, 1);
  assert.deepEqual(taskA.observe, ['pixel']);
  assert.equal(taskA.documentRevision, 1);

  registry.upsertApp(
    wechat({ observe: ['pixel', 'uia'], act: ['uia_pattern', 'desk_input'] }),
    { expectedRevision: 1, updatedBy: 'ai' },
  );

  const current = registry.resolve({ exe: 'WeChat.exe' });
  assert.equal(current.version, 2);
  assert.deepEqual(current.profile.observe, ['pixel', 'uia']);

  const stillA = registry.taskProfile('task-a');
  assert.equal(stillA, taskA);
  assert.equal(stillA!.version, 1);
  assert.deepEqual(stillA!.observe, ['pixel']);
  assert.deepEqual(stillA!.act, ['desk_input', 'desk_macro']);
  assert.equal(stillA!.documentRevision, 1);

  const taskB = registry.pinTask('task-b', { exe: 'WeChat.exe' });
  assert.equal(taskB.version, 2);
  assert.deepEqual(taskB.observe, ['pixel', 'uia']);
  assert.equal(taskB.documentRevision, 2);

  assert.ok(Object.isFrozen(taskA));
  assert.ok(Object.isFrozen(taskA.observe));
  assert.ok(Object.isFrozen(taskA.match));
});

test('pinTask is idempotent until the task is released', () => {
  const registry = new CuProfileRegistry({ now: clock().now });
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  const first = registry.pinTask('task-a', { exe: 'WeChat.exe' });
  registry.upsertApp(wechat({ observe: ['pixel', 'uia'], act: ['uia_pattern'] }), {
    expectedRevision: 1,
    updatedBy: 'ai',
  });

  assert.equal(registry.pinTask('task-a', { exe: 'WeChat.exe' }), first);
  assert.equal(registry.pinTask('task-a', { exe: 'WeChat.exe' }).version, 1);

  assert.equal(registry.releaseTask('task-a'), true);
  assert.equal(registry.pinTask('task-a', { exe: 'WeChat.exe' }).version, 2);
  assert.equal(registry.releaseTask('missing'), false);
});

test('default updates keep the pixel/desk safety net and bump version', () => {
  const registry = new CuProfileRegistry({ now: clock().now });

  assert.throws(
    () =>
      registry.updateDefault(
        { observe: ['pixel', 'uia'], act: ['uia_pattern'], constraints: { maskWindow: true } },
        { expectedRevision: 0, updatedBy: 'ai' },
      ),
    CuProfileValidationError,
  );
  assert.equal(registry.currentRevision(), 0);

  const updated = registry.updateDefault(
    {
      observe: ['pixel'],
      act: ['desk_input', 'desk_macro'],
      constraints: { foregroundOnly: true },
    },
    { expectedRevision: 0, updatedBy: 'user' },
  );
  assert.equal(updated.version, 2);
  assert.deepEqual(updated.constraints, { foregroundOnly: true });
  assert.equal(registry.currentRevision(), 1);
});

test('removeApp bumps revision and removing a missing app fails', () => {
  const registry = new CuProfileRegistry({ now: clock().now });
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });

  const removed = registry.removeApp('wechat', { expectedRevision: 1, updatedBy: 'user' });
  assert.equal(removed.id, 'wechat');
  assert.equal(registry.getApp('wechat'), undefined);
  assert.equal(registry.currentRevision(), 2);
  assert.deepEqual(
    registry.history().map((entry) => entry.revision),
    [0, 1, 2],
  );

  assert.throws(
    () => registry.removeApp('wechat', { expectedRevision: 2, updatedBy: 'user' }),
    CuProfileNotFoundError,
  );
});

test('rollback restores content as a new monotonic version', () => {
  const registry = new CuProfileRegistry({ now: clock().now });
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  registry.upsertApp(wechat({ observe: ['pixel', 'uia'], act: ['uia_pattern'] }), {
    expectedRevision: 1,
    updatedBy: 'ai',
  });
  const pinnedBeforeRollback = registry.pinTask('task-old', { exe: 'WeChat.exe' });
  assert.equal(pinnedBeforeRollback.version, 2);

  const restored = registry.rollbackTo(1, {
    expectedRevision: 2,
    updatedBy: 'user',
    note: 'revert uia',
  });

  assert.equal(restored.revision, 3);
  assert.deepEqual(restored.apps[0]!.observe, ['pixel']);
  assert.deepEqual(restored.apps[0]!.act, ['desk_input', 'desk_macro']);
  assert.equal(restored.apps[0]!.version, 3);
  assert.equal(restored.apps[0]!.updatedBy, 'user');
  assert.equal(registry.history()[3]!.note, 'revert uia');
  assert.equal(registry.taskProfile('task-old'), pinnedBeforeRollback);
  assert.deepEqual(registry.taskProfile('task-old')!.observe, ['pixel', 'uia']);
});

test('rollback rejects unknown revisions and stale expected revisions', () => {
  const registry = new CuProfileRegistry({ now: clock().now });
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });

  assert.throws(
    () => registry.rollbackTo(99, { expectedRevision: 1, updatedBy: 'user' }),
    CuProfileRevisionNotFoundError,
  );
  assert.equal(registry.currentRevision(), 1);

  assert.throws(
    () => registry.rollbackTo(0, { expectedRevision: 0, updatedBy: 'user' }),
    CuProfileRevisionConflictError,
  );
  assert.equal(registry.currentRevision(), 1);
});

test('re-adding a removed app keeps the version strictly monotonic', () => {
  const store = new MemoryCuProfileStore();
  const registry = new CuProfileRegistry({ store, now: clock().now });
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  registry.upsertApp(wechat({ constraints: { maskWindow: true } }), {
    expectedRevision: 1,
    updatedBy: 'user',
  });
  registry.removeApp('wechat', { expectedRevision: 2, updatedBy: 'user' });

  const reAdded = registry.upsertApp(wechat(), { expectedRevision: 3, updatedBy: 'user' });
  assert.equal(reAdded.version, 3);
  assert.ok(reAdded.version > 2);
  assert.equal(store.read()!.lastVersions.wechat, 3);
});

test('cross-registry remove and re-add is reported by reload with the writer identity', () => {
  const store = new MemoryCuProfileStore();
  const writer = new CuProfileRegistry({ store, now: clock().now });
  writer.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  const reader = new CuProfileRegistry({ store, now: clock().now });
  assert.equal(reader.currentRevision(), 1);

  writer.removeApp('wechat', { expectedRevision: 1, updatedBy: 'user' });
  writer.upsertApp(wechat({ constraints: { maskWindow: true } }), {
    expectedRevision: 2,
    updatedBy: 'ai',
  });

  const events: Array<{ changedIds: readonly string[]; changedBy: string }> = [];
  reader.subscribe((event) => events.push(event));
  assert.equal(reader.reload(), true);
  assert.equal(reader.currentRevision(), 3);
  assert.equal(reader.getApp('wechat')!.version, 2);
  assert.deepEqual(events[0]!.changedIds, ['wechat']);
  assert.equal(events[0]!.changedBy, 'ai');
});

test('reload reports content changes even when the app version is unchanged', () => {
  const store = new MemoryCuProfileStore();
  const writer = new CuProfileRegistry({ store, now: clock().now });
  writer.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  const reader = new CuProfileRegistry({ store, now: clock().now });
  const snapshot = store.read()!;

  // 模拟外部写入：revision 增加，但 app version 因冲突/手工编辑保持不变。
  const nextDocument = structuredClone(snapshot.document);
  nextDocument.revision = 2;
  nextDocument.apps[0]!.constraints = { maskWindow: true };
  const history = [
    ...snapshot.history,
    { revision: 2, document: nextDocument, savedAt: 2_000, savedBy: 'external' },
  ];
  store.write(
    {
      schemaVersion: snapshot.schemaVersion,
      document: nextDocument,
      history,
      lastVersions: snapshot.lastVersions,
    },
    { expectedRevision: 1 },
  );

  const events: Array<{ changedIds: readonly string[]; changedBy: string }> = [];
  reader.subscribe((event) => events.push(event));
  assert.equal(reader.reload(), true);
  assert.deepEqual(events[0]!.changedIds, ['wechat']);
  assert.equal(events[0]!.changedBy, 'external');
});

test('json file store keeps tombstones across restart even after history trimming', () => {
  const dir = mkdtempSync(join(tmpdir(), 'desk-cu-profile-tombstone-'));
  const path = join(dir, 'cu-profiles.json');
  try {
    const first = new CuProfileRegistry({
      store: new JsonFileCuProfileStore(path),
      historyLimit: 1,
      now: clock().now,
    });
    first.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
    first.removeApp('wechat', { expectedRevision: 1, updatedBy: 'user' });

    const raw = new JsonFileCuProfileStore(path).read()!;
    assert.equal(raw.lastVersions.wechat, 1);
    assert.equal(raw.history.length, 1);
    assert.equal(raw.history[0]!.document.apps.length, 0);

    const restarted = new CuProfileRegistry({
      store: new JsonFileCuProfileStore(path),
      now: clock().now,
    });
    const reAdded = restarted.upsertApp(wechat(), {
      expectedRevision: 2,
      updatedBy: 'user',
    });
    assert.equal(reAdded.version, 2);
    assert.ok(reAdded.version > 1);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('changes are published to subscribers immediately; listener errors do not fail writes', () => {
  const registry = new CuProfileRegistry({ now: clock().now });
  const events: string[] = [];
  const unsubscribe = registry.subscribe((event) => {
    events.push(`${event.source}:${event.previousRevision}->${event.revision}:${event.changedIds.join(',')}`);
    throw new Error('subscriber failure must not abort the write');
  });

  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  assert.deepEqual(events, ['local:0->1:wechat']);
  assert.equal(registry.currentRevision(), 1);

  unsubscribe();
  registry.upsertApp(wechat({ constraints: { maskWindow: true } }), {
    expectedRevision: 1,
    updatedBy: 'user',
  });
  assert.deepEqual(events, ['local:0->1:wechat']);
});

test('reload picks up changes written through another registry', () => {
  const store = new MemoryCuProfileStore();
  const reader = new CuProfileRegistry({ store, now: clock().now });
  const writer = new CuProfileRegistry({ store, now: clock().now });
  assert.equal(reader.currentRevision(), 0);

  reader.pinTask('reader-task', { exe: 'CanvasApp.exe' });
  writer.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });

  const events: string[] = [];
  reader.subscribe((event) => events.push(`${event.source}:${event.revision}`));

  assert.equal(reader.reload(), true);
  assert.equal(reader.currentRevision(), 1);
  assert.equal(reader.getApp('wechat')!.version, 1);
  assert.deepEqual(events, ['reload:1']);
  assert.equal(reader.reload(), false);

  // 已 pin 的 default 任务不受热更新影响。
  assert.equal(reader.taskProfile('reader-task')!.kind, 'default');
  assert.equal(reader.taskProfile('reader-task')!.version, 1);
});

test('json file store survives restart and keeps history for rollback', () => {
  const dir = mkdtempSync(join(tmpdir(), 'desk-cu-profile-'));
  const path = join(dir, 'cu-profiles.json');
  try {
    const first = new CuProfileRegistry({
      store: new JsonFileCuProfileStore(path),
      now: clock().now,
    });
    first.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
    first.upsertApp(wechat({ observe: ['pixel', 'uia'], act: ['uia_pattern'] }), {
      expectedRevision: 1,
      updatedBy: 'ai',
    });

    assert.deepEqual(readdirSync(dir), ['cu-profiles.json']);

    const restarted = new CuProfileRegistry({
      store: new JsonFileCuProfileStore(path),
      now: clock().now,
    });
    assert.equal(restarted.currentRevision(), 2);
    assert.equal(restarted.getApp('wechat')!.version, 2);
    assert.deepEqual(
      restarted.history().map((entry) => entry.revision),
      [0, 1, 2],
    );

    const rolledBack = restarted.rollbackTo(1, { expectedRevision: 2, updatedBy: 'user' });
    assert.equal(rolledBack.revision, 3);
    assert.deepEqual(rolledBack.apps[0]!.observe, ['pixel']);
    assert.equal(rolledBack.apps[0]!.version, 3);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('two registries sharing one file cannot overwrite each other silently', () => {
  const dir = mkdtempSync(join(tmpdir(), 'desk-cu-profile-cas-'));
  const path = join(dir, 'cu-profiles.json');
  try {
    const a = new CuProfileRegistry({ store: new JsonFileCuProfileStore(path), now: clock().now });
    const b = new CuProfileRegistry({ store: new JsonFileCuProfileStore(path), now: clock().now });

    a.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
    assert.throws(
      () => b.upsertApp(wechat({ constraints: { maskWindow: true } }), {
        expectedRevision: 0,
        updatedBy: 'ai',
      }),
      CuProfileRevisionConflictError,
    );
    assert.equal(b.currentRevision(), 0);
    assert.equal(b.getApp('wechat'), undefined);

    assert.equal(b.reload(), true);
    const retried = b.upsertApp(wechat({ constraints: { maskWindow: true } }), {
      expectedRevision: 1,
      updatedBy: 'ai',
    });
    assert.equal(retried.version, 2);
    assert.equal(b.currentRevision(), 2);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('constructor can seed a document without touching the store', () => {
  const document: CuProfileDocument = createDefaultCuProfileDocument({ now: 7, updatedBy: 'seed' });
  const store = new MemoryCuProfileStore();
  const registry = new CuProfileRegistry({ document, store, now: clock().now });
  assert.equal(registry.currentRevision(), 0);
  assert.equal(store.read(), null);
  registry.upsertApp(wechat(), { expectedRevision: 0, updatedBy: 'user' });
  assert.equal(store.read()!.document.revision, 1);
});
