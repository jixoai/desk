import {
  CU_PROFILE_SCHEMA_VERSION,
  createDefaultCuProfileDocument,
  parseCuAppProfileDraft,
  parseCuDefaultProfileDraft,
  parseCuProfileDocument,
  resolveCuProfile,
  type CuActionBackend,
  type CuAppProfile,
  type CuDefaultProfile,
  type CuObserveProvider,
  type CuProfileConstraints,
  type CuProfileDocument,
  type CuProfileFallback,
  type CuProfileMatch,
  type CuProfileResolution,
  type CuWindowTarget,
} from './cu-profile.js';
import {
  collectCuProfileVersions,
  CuProfileRevisionConflictError,
  type CuProfileRevision,
  type CuProfileStore,
  type CuProfileStoreSnapshot,
} from './cu-profile-store.js';

export class CuProfileNotFoundError extends Error {
  readonly code = 'profile_not_found';

  constructor(readonly profileId: string) {
    super(`App Profile "${profileId}" 不存在`);
    this.name = 'CuProfileNotFoundError';
  }
}

export class CuProfileRevisionNotFoundError extends Error {
  readonly code = 'revision_not_found';

  constructor(readonly targetRevision: number) {
    super(`Profile 修订 ${targetRevision} 不存在或已超出保留窗口，无法回滚`);
    this.name = 'CuProfileRevisionNotFoundError';
  }
}

export interface CuProfileChangeEvent {
  /** local = 本注册表写入；reload = 从存储重新载入。 */
  source: 'local' | 'reload';
  previousRevision: number;
  revision: number;
  changedBy: string;
  changedIds: readonly string[];
  document: CuProfileDocument;
}

export type CuProfileListener = (event: CuProfileChangeEvent) => void;

export interface CuProfileWriteOptions {
  /** 调用方读取到的文档修订号；不一致时拒绝写入（乐观并发）。 */
  expectedRevision: number;
  /** 用户或 AI 标识，写入审计与 history。 */
  updatedBy: string;
  note?: string;
}

export interface CuProfileRegistryOptions {
  /** 持久化存储；省略时只在内存中保存。 */
  store?: CuProfileStore;
  /** 初始文档（测试/内置示例）；提供时忽略存储里的现有文档。 */
  document?: CuProfileDocument;
  /** history 最多保留多少条；默认 200。 */
  historyLimit?: number;
  now?: () => number;
}

/** 任务启动时固定的 Profile 快照；之后 Profile 更新不影响该对象。 */
export interface CuPinnedProfile {
  readonly taskId: string;
  readonly profileId: string;
  readonly kind: 'app' | 'default';
  readonly version: number;
  readonly documentRevision: number;
  readonly match: Readonly<CuProfileMatch> | null;
  readonly observe: readonly CuObserveProvider[];
  readonly act: readonly CuActionBackend[];
  readonly constraints: Readonly<CuProfileConstraints>;
  readonly fallback: Readonly<CuProfileFallback> | null;
  readonly pinnedAt: number;
}

function deepFreeze<T>(value: T): T {
  if (value && typeof value === 'object' && !Object.isFrozen(value)) {
    Object.freeze(value);
    for (const child of Object.values(value as Record<string, unknown>)) deepFreeze(child);
  }
  return value;
}

function sortedList(value: string | string[] | undefined): string[] | undefined {
  if (value === undefined) return undefined;
  return [...(Array.isArray(value) ? value : [value])].sort();
}

/**
 * 规范化后的语义内容（忽略 version/updatedAt/updatedBy）。match 条件与
 * fallback.on 是集合语义，排序后比较；observe/act 链顺序有语义，保持原样。
 */
function profileContentKey(profile: CuAppProfile | CuDefaultProfile): string {
  const match =
    'match' in profile
      ? [
          sortedList(profile.match.exe),
          sortedList(profile.match.process),
          sortedList(profile.match.windowClass),
          sortedList(profile.match.windowTitle),
          sortedList(profile.match.url),
          sortedList(profile.match.domain),
        ]
      : null;
  const constraints = profile.constraints
    ? [
        profile.constraints.foregroundOnly ?? null,
        profile.constraints.maskWindow ?? null,
        profile.constraints.pauseOnUserInput ?? null,
      ]
    : null;
  const fallback = profile.fallback
    ? [
        profile.fallback.on ? [...profile.fallback.on].sort() : null,
        profile.fallback.observe ? [...profile.fallback.observe] : null,
        profile.fallback.act ? [...profile.fallback.act] : null,
      ]
    : null;
  return JSON.stringify([match, [...profile.observe], [...profile.act], constraints, fallback]);
}

function profileStates(
  document: CuProfileDocument,
): Map<string, { version: number; content: string }> {
  const states = new Map<string, { version: number; content: string }>();
  states.set('default', {
    version: document.default.version,
    content: profileContentKey(document.default),
  });
  for (const app of document.apps) {
    states.set(app.id, { version: app.version, content: profileContentKey(app) });
  }
  return states;
}

function diffChangedIds(previous: CuProfileDocument, next: CuProfileDocument): string[] {
  const before = profileStates(previous);
  const after = profileStates(next);
  const changed: string[] = [];
  for (const id of new Set([...before.keys(), ...after.keys()])) {
    const oldState = before.get(id);
    const newState = after.get(id);
    if (
      !oldState ||
      !newState ||
      oldState.version !== newState.version ||
      oldState.content !== newState.content
    ) {
      changed.push(id);
    }
  }
  return changed;
}

function mergeVersionMarks(
  ...maps: readonly Record<string, number>[]
): Record<string, number> {
  const merged: Record<string, number> = {};
  for (const map of maps) {
    for (const [id, version] of Object.entries(map)) {
      merged[id] = Math.max(merged[id] ?? 0, version);
    }
  }
  return merged;
}

/**
 * Profile 注册表：schema 校验 + 修订号 CAS + 历史/回滚 + 热更新通知 + 任务 pin。
 *
 * 写入路径先把候选文档完整校验，再以「当前修订」作为期望值交给存储层做
 * 第二次 CAS；任一步失败都不改变内存中的已生效版本，也不会通知订阅者。
 */
export class CuProfileRegistry {
  private readonly store: CuProfileStore | undefined;
  private readonly historyLimit: number;
  private readonly now: () => number;
  private readonly listeners = new Set<CuProfileListener>();
  private readonly pins = new Map<string, CuPinnedProfile>();

  private documentValue: CuProfileDocument;
  private historyValue: readonly CuProfileRevision[];
  private lastVersionsValue: Record<string, number>;

  constructor(options: CuProfileRegistryOptions = {}) {
    this.store = options.store;
    this.now = options.now ?? (() => Date.now());

    const limit = options.historyLimit ?? 200;
    if (!Number.isInteger(limit) || limit < 1) {
      throw new TypeError('historyLimit 必须是大于等于 1 的整数');
    }
    this.historyLimit = limit;

    let document: CuProfileDocument;
    let history: CuProfileRevision[] = [];
    let lastVersions: Record<string, number>;

    if (options.document) {
      document = parseCuProfileDocument(options.document);
      lastVersions = collectCuProfileVersions(document);
    } else if (this.store) {
      const snapshot = this.store.read();
      if (snapshot) {
        document = parseCuProfileDocument(snapshot.document);
        history = snapshot.history;
        lastVersions = mergeVersionMarks(
          snapshot.lastVersions ?? {},
          collectCuProfileVersions(document, history),
        );
      } else {
        document = createDefaultCuProfileDocument({ now: this.now(), updatedBy: 'system' });
        lastVersions = collectCuProfileVersions(document);
      }
    } else {
      document = createDefaultCuProfileDocument({ now: this.now(), updatedBy: 'system' });
      lastVersions = collectCuProfileVersions(document);
    }

    document = deepFreeze(document);
    this.documentValue = document;
    this.historyValue = deepFreeze(this.normalizeHistory(history, document));
    this.lastVersionsValue = deepFreeze(lastVersions);
  }

  /** 当前文档（冻结，写入只能走 upsert/updateDefault/removeApp/rollbackTo）。 */
  current(): CuProfileDocument {
    return this.documentValue;
  }

  currentRevision(): number {
    return this.documentValue.revision;
  }

  listApps(): readonly CuAppProfile[] {
    return this.documentValue.apps;
  }

  getApp(id: string): CuAppProfile | undefined {
    return this.documentValue.apps.find((app) => app.id === id);
  }

  /** 按运行时目标解析当前应使用的 Profile；未命中返回 default。 */
  resolve(target: CuWindowTarget): CuProfileResolution {
    return resolveCuProfile(this.documentValue, target);
  }

  /** 完整 history（冻结），最后一条对应当前文档。 */
  history(): readonly CuProfileRevision[] {
    return this.historyValue;
  }

  historyEntry(revision: number): CuProfileRevision | undefined {
    return this.historyValue.find((entry) => entry.revision === revision);
  }

  subscribe(listener: CuProfileListener): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  /** 新增或更新应用 Profile。成功返回写入的条目。 */
  upsertApp(input: unknown, options: CuProfileWriteOptions): CuAppProfile {
    const { actor, note } = this.prepareWrite(options);
    const draft = parseCuAppProfileDraft(input);
    const existingIndex = this.documentValue.apps.findIndex((app) => app.id === draft.id);
    const existing = existingIndex >= 0 ? this.documentValue.apps[existingIndex]! : null;
    // lastVersions 保留已删除 id 的 tombstone；history 可能已裁剪，不能作为唯一依据。
    const versionFloor = Math.max(
      existing?.version ?? 0,
      this.lastVersionsValue[draft.id] ?? 0,
    );
    const stored: CuAppProfile = {
      ...draft,
      version: versionFloor + 1,
      updatedAt: this.now(),
      updatedBy: actor,
    };

    const apps =
      existingIndex >= 0
        ? this.documentValue.apps.map((app, index) => (index === existingIndex ? stored : app))
        : [...this.documentValue.apps, stored];

    const next = parseCuProfileDocument({
      ...this.documentValue,
      revision: this.documentValue.revision + 1,
      apps,
    });
    this.commit(next, actor, note, [stored.id]);
    return this.getApp(stored.id)!;
  }

  /** 更新 default 链；schema 仍强制像素 + Desk 键鼠/宏。 */
  updateDefault(input: unknown, options: CuProfileWriteOptions): CuDefaultProfile {
    const { actor, note } = this.prepareWrite(options);
    const draft = parseCuDefaultProfileDraft(input);
    const versionFloor = Math.max(
      this.documentValue.default.version,
      this.lastVersionsValue.default ?? 0,
    );
    const nextDefault: CuDefaultProfile = {
      ...draft,
      version: versionFloor + 1,
      updatedAt: this.now(),
      updatedBy: actor,
    };
    const next = parseCuProfileDocument({
      ...this.documentValue,
      revision: this.documentValue.revision + 1,
      default: nextDefault,
    });
    this.commit(next, actor, note, ['default']);
    return this.documentValue.default;
  }

  removeApp(id: string, options: CuProfileWriteOptions): CuAppProfile {
    const { actor, note } = this.prepareWrite(options);
    const removed = this.getApp(id);
    if (!removed) throw new CuProfileNotFoundError(id);
    const next = parseCuProfileDocument({
      ...this.documentValue,
      revision: this.documentValue.revision + 1,
      apps: this.documentValue.apps.filter((app) => app.id !== id),
    });
    this.commit(next, actor, note, [id]);
    return removed;
  }

  /**
   * 回滚到历史修订的内容，但作为新修订写入。应用/默认条目版本号单调递增，
   * 不复用旧版本号，避免任务 trace 中的版本产生歧义。
   */
  rollbackTo(targetRevision: number, options: CuProfileWriteOptions): CuProfileDocument {
    const { actor, note } = this.prepareWrite(options);
    if (!Number.isInteger(targetRevision) || targetRevision < 0) {
      throw new TypeError('targetRevision 必须是大于等于 0 的整数');
    }
    const target = this.historyEntry(targetRevision);
    if (!target) throw new CuProfileRevisionNotFoundError(targetRevision);

    const maxVersions = new Map<string, number>(Object.entries(this.lastVersionsValue));
    const record = (document: CuProfileDocument): void => {
      maxVersions.set(
        'default',
        Math.max(maxVersions.get('default') ?? 0, document.default.version),
      );
      for (const app of document.apps) {
        maxVersions.set(app.id, Math.max(maxVersions.get(app.id) ?? 0, app.version));
      }
    };
    for (const entry of this.historyValue) record(entry.document);
    record(this.documentValue);

    const now = this.now();
    const restoredDefault: CuDefaultProfile = {
      ...structuredClone(target.document.default),
      version: (maxVersions.get('default') ?? 0) + 1,
      updatedAt: now,
      updatedBy: actor,
    };
    const restoredApps: CuAppProfile[] = target.document.apps.map((app) => ({
      ...structuredClone(app),
      version: (maxVersions.get(app.id) ?? 0) + 1,
      updatedAt: now,
      updatedBy: actor,
    }));

    const changedIds = new Set<string>(['default']);
    for (const app of this.documentValue.apps) changedIds.add(app.id);
    for (const app of target.document.apps) changedIds.add(app.id);

    const next = parseCuProfileDocument({
      schemaVersion: this.documentValue.schemaVersion,
      revision: this.documentValue.revision + 1,
      default: restoredDefault,
      apps: restoredApps,
    });
    this.commit(next, actor, note ?? `回滚到修订 ${targetRevision}`, [...changedIds]);
    return this.documentValue;
  }

  /**
   * 从存储重新载入外部写入（用户/AI 经过其他进程）。只接受更高修订；
   * 相同或更低修订视为过期文件并忽略。返回是否发生热更新。
   */
  reload(): boolean {
    if (!this.store) return false;
    const snapshot = this.store.read();
    if (!snapshot) return false;
    const next = parseCuProfileDocument(snapshot.document);
    if (next.revision <= this.documentValue.revision) return false;

    const previous = this.documentValue;
    const frozen = deepFreeze(next);
    const history = this.normalizeHistory(snapshot.history, frozen);
    const lastVersions = mergeVersionMarks(
      this.lastVersionsValue,
      snapshot.lastVersions ?? {},
      collectCuProfileVersions(frozen, history),
    );
    const savedBy = history.find((entry) => entry.revision === frozen.revision)?.savedBy ?? 'store';
    this.documentValue = frozen;
    this.historyValue = deepFreeze(history);
    this.lastVersionsValue = deepFreeze(lastVersions);
    this.emit({
      source: 'reload',
      previousRevision: previous.revision,
      revision: frozen.revision,
      changedBy: savedBy,
      changedIds: diffChangedIds(previous, frozen),
      document: frozen,
    });
    return true;
  }

  /**
   * 任务启动时 pin 当前命中版本。同一 taskId 重复调用幂等，返回首次 pin
   * 的快照；要换版本必须先 releaseTask。
   */
  pinTask(taskId: string, target: CuWindowTarget): CuPinnedProfile {
    const id = taskId.trim();
    if (!id) throw new TypeError('taskId 必须是非空字符串');
    const existing = this.pins.get(id);
    if (existing) return existing;

    const resolution = this.resolve(target);
    const source = resolution.profile;
    const match = 'match' in source ? structuredClone(source.match) : null;
    const constraints = source.constraints ? structuredClone(source.constraints) : {};
    const fallback = source.fallback
      ? {
          ...(source.fallback.on ? { on: [...source.fallback.on] } : {}),
          ...(source.fallback.observe ? { observe: [...source.fallback.observe] } : {}),
          ...(source.fallback.act ? { act: [...source.fallback.act] } : {}),
        }
      : null;

    const pinned: CuPinnedProfile = deepFreeze({
      taskId: id,
      profileId: resolution.id,
      kind: resolution.kind,
      version: resolution.version,
      documentRevision: resolution.documentRevision,
      match,
      observe: [...source.observe],
      act: [...source.act],
      constraints,
      fallback,
      pinnedAt: this.now(),
    });
    this.pins.set(id, pinned);
    return pinned;
  }

  taskProfile(taskId: string): CuPinnedProfile | undefined {
    return this.pins.get(taskId.trim());
  }

  releaseTask(taskId: string): boolean {
    return this.pins.delete(taskId.trim());
  }

  private prepareWrite(options: CuProfileWriteOptions): { actor: string; note?: string } {
    if (!Number.isInteger(options.expectedRevision) || options.expectedRevision < 0) {
      throw new TypeError('expectedRevision 必须是大于等于 0 的整数');
    }
    if (options.expectedRevision !== this.documentValue.revision) {
      throw new CuProfileRevisionConflictError(
        options.expectedRevision,
        this.documentValue.revision,
      );
    }
    const actor = options.updatedBy.trim();
    if (!actor) throw new TypeError('updatedBy 必须是非空字符串');
    if (options.note !== undefined) {
      if (typeof options.note !== 'string' || !options.note.trim()) {
        throw new TypeError('note 必须是非空字符串');
      }
    }
    return {
      actor,
      ...(options.note !== undefined ? { note: options.note.trim() } : {}),
    };
  }

  private commit(
    document: CuProfileDocument,
    actor: string,
    note: string | undefined,
    changedIds: readonly string[],
  ): void {
    const previousRevision = this.documentValue.revision;
    const entry: CuProfileRevision = deepFreeze({
      revision: document.revision,
      document,
      savedAt: this.now(),
      savedBy: actor,
      ...(note !== undefined ? { note } : {}),
    });
    const history = [...this.historyValue, entry].slice(-this.historyLimit);
    // 同时合并写入前文档，确保 removeApp 删除的 id 以 tombstone 形式保留。
    const lastVersions = mergeVersionMarks(
      this.lastVersionsValue,
      collectCuProfileVersions(this.documentValue),
      collectCuProfileVersions(document),
      ...history.map((revision) => collectCuProfileVersions(revision.document)),
    );
    const snapshot: CuProfileStoreSnapshot = {
      schemaVersion: CU_PROFILE_SCHEMA_VERSION,
      document,
      history,
      lastVersions,
    };

    if (this.store) {
      this.store.write(snapshot, { expectedRevision: previousRevision });
    }

    this.documentValue = deepFreeze(document);
    this.historyValue = deepFreeze(history);
    this.lastVersionsValue = deepFreeze(lastVersions);
    this.emit({
      source: 'local',
      previousRevision,
      revision: document.revision,
      changedBy: actor,
      changedIds: [...changedIds],
      document: this.documentValue,
    });
  }

  private normalizeHistory(
    history: readonly CuProfileRevision[],
    document: CuProfileDocument,
  ): CuProfileRevision[] {
    const byRevision = new Map<number, CuProfileRevision>();
    for (const entry of history) {
      if (entry.revision <= document.revision) byRevision.set(entry.revision, entry);
    }
    if (!byRevision.has(document.revision)) {
      byRevision.set(document.revision, {
        revision: document.revision,
        document,
        savedAt: this.now(),
        savedBy: 'store',
      });
    }
    return [...byRevision.values()]
      .sort((a, b) => a.revision - b.revision)
      .slice(-this.historyLimit);
  }

  private emit(event: CuProfileChangeEvent): void {
    // 写入已经提交；订阅者异常不能反过来让调用方以为保存失败。
    for (const listener of [...this.listeners]) {
      try {
        listener(event);
      } catch {
        /* 忽略订阅者异常，避免污染已成功的写入结果 */
      }
    }
  }
}
