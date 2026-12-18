import { existsSync, mkdirSync, readFileSync, renameSync, unlinkSync, writeFileSync } from 'node:fs';
import { dirname } from 'node:path';
import { randomBytes } from 'node:crypto';
import {
  CU_PROFILE_SCHEMA_VERSION,
  isValidCuProfileId,
  parseCuProfileDocument,
  type CuProfileDocument,
  type CuProfileValidationIssue,
} from './cu-profile.js';

/** 一次成功写入保存的完整快照；历史与当前文档一起持久化，重启后仍可回滚。 */
export interface CuProfileRevision {
  revision: number;
  document: CuProfileDocument;
  savedAt: number;
  savedBy: string;
  /** 变更说明，例如回滚目标。 */
  note?: string;
}

export interface CuProfileStoreSnapshot {
  schemaVersion: typeof CU_PROFILE_SCHEMA_VERSION;
  document: CuProfileDocument;
  history: CuProfileRevision[];
  /**
   * Profile id（含 `default`）已经分配过的最高 version；删除应用后保留
   * tombstone，确保同一 id 重新创建时版本号不会回退。history 可裁剪，这份
   * 高位标记不可丢。
   */
  lastVersions: Record<string, number>;
}

export interface CuProfileStoreWriteOptions {
  /**
   * 写入前存储中的修订号；用于乐观并发。存储中尚无文件时视为 0。
   * 实际比较在存储层再做一次，避免另一个进程已写入后本进程覆盖。
   */
  expectedRevision: number;
}

export interface CuProfileStore {
  read(): CuProfileStoreSnapshot | null;
  write(snapshot: CuProfileStoreSnapshot, options: CuProfileStoreWriteOptions): void;
}

/** 乐观并发失败：调用方应重新读取后再提交。 */
export class CuProfileRevisionConflictError extends Error {
  readonly code = 'revision_conflict';

  constructor(
    readonly expectedRevision: number,
    readonly actualRevision: number,
  ) {
    super(`Profile 修订冲突：期望 ${expectedRevision}，当前 ${actualRevision}；请重新读取后再保存`);
    this.name = 'CuProfileRevisionConflictError';
  }
}

export class CuProfileStoreError extends Error {
  readonly code = 'profile_store_error';

  constructor(message: string) {
    super(message);
    this.name = 'CuProfileStoreError';
  }
}

const SNAPSHOT_KEYS = ['schemaVersion', 'document', 'history', 'lastVersions'] as const;
const REVISION_KEYS = ['revision', 'document', 'savedAt', 'savedBy', 'note'] as const;

/** 从文档与历史中收集每个 id 的最高版本；删除后 id 不在文档里，由调用方保留旧标记。 */
export function collectCuProfileVersions(
  document: CuProfileDocument,
  history: readonly CuProfileRevision[] = [],
): Record<string, number> {
  const versions: Record<string, number> = {};
  const record = (current: CuProfileDocument): void => {
    versions.default = Math.max(versions.default ?? 0, current.default.version);
    for (const app of current.apps) {
      versions[app.id] = Math.max(versions[app.id] ?? 0, app.version);
    }
  };
  record(document);
  for (const entry of history) record(entry.document);
  return versions;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function formatIssues(issues: readonly CuProfileValidationIssue[]): string {
  return issues.map((issue) => `- ${issue.path}: ${issue.message}`).join('\n');
}

/**
 * 存储枚举格式校验。document 复用 Profile schema；history 的每条文档也重新
 * 校验，避免手工编辑过的历史快照绕过 UIA 约束。
 */
export function parseCuProfileStoreSnapshot(input: unknown): CuProfileStoreSnapshot {
  const issues: CuProfileValidationIssue[] = [];
  const push = (path: string, message: string): void => {
    issues.push({ path, message });
  };

  if (!isRecord(input)) {
    throw new CuProfileStoreError('Profile 存储必须是一个对象');
  }
  for (const key of Object.keys(input)) {
    if (!SNAPSHOT_KEYS.includes(key as (typeof SNAPSHOT_KEYS)[number])) {
      push(key, `未知字段 "${key}"；允许字段：${SNAPSHOT_KEYS.join('、')}`);
    }
  }
  if (input.schemaVersion !== CU_PROFILE_SCHEMA_VERSION) {
    push('schemaVersion', `必须为 ${CU_PROFILE_SCHEMA_VERSION}`);
  }

  const lastVersions: Record<string, number> = {};
  const lastVersionsValidShape = isRecord(input.lastVersions);
  if (!lastVersionsValidShape) {
    push('lastVersions', '必须是对象');
  } else {
    for (const [id, version] of Object.entries(input.lastVersions as Record<string, unknown>)) {
      if (id !== 'default' && !isValidCuProfileId(id)) {
        push(`lastVersions.${id}`, 'key 必须是合法 Profile id 或 "default"');
      }
      if (typeof version !== 'number' || !Number.isInteger(version) || version < 1) {
        push(`lastVersions.${id}`, '必须是大于等于 1 的整数');
      } else {
        lastVersions[id] = version;
      }
    }
  }

  let document: CuProfileDocument | null = null;
  try {
    document = parseCuProfileDocument(input.document);
  } catch (error) {
    if (error && typeof error === 'object' && 'issues' in error) {
      const profileIssues = (error as { issues?: readonly CuProfileValidationIssue[] }).issues ?? [];
      for (const issue of profileIssues) {
        push(`document.${issue.path.replace(/^document\./, '')}`, issue.message);
      }
    } else {
      push('document', error instanceof Error ? error.message : String(error));
    }
  }

  const history: CuProfileRevision[] = [];
  let lastRevision = -1;
  if (input.history !== undefined) {
    if (!Array.isArray(input.history)) {
      push('history', '必须是数组');
    } else {
      for (let i = 0; i < input.history.length; i++) {
        const path = `history[${i}]`;
        const entry = input.history[i];
        if (!isRecord(entry)) {
          push(path, '必须是对象');
          continue;
        }
        for (const key of Object.keys(entry)) {
          if (!REVISION_KEYS.includes(key as (typeof REVISION_KEYS)[number])) {
            push(`${path}.${key}`, `未知字段 "${key}"；允许字段：${REVISION_KEYS.join('、')}`);
          }
        }
        if (typeof entry.revision !== 'number' || !Number.isInteger(entry.revision) || entry.revision < 0) {
          push(`${path}.revision`, '必须是大于等于 0 的整数');
        }
        if (typeof entry.savedAt !== 'number' || !Number.isFinite(entry.savedAt) || entry.savedAt < 0) {
          push(`${path}.savedAt`, '必须是大于等于 0 的时间戳');
        }
        if (typeof entry.savedBy !== 'string' || !entry.savedBy.trim()) {
          push(`${path}.savedBy`, '必须是非空字符串');
        }
        if (entry.note !== undefined && typeof entry.note !== 'string') {
          push(`${path}.note`, '必须是字符串');
        }

        let revisionDocument: CuProfileDocument | null = null;
        try {
          revisionDocument = parseCuProfileDocument(entry.document);
        } catch (error) {
          if (error && typeof error === 'object' && 'issues' in error) {
            const profileIssues = (error as { issues?: readonly CuProfileValidationIssue[] }).issues ?? [];
            for (const issue of profileIssues) {
              push(`${path}.document.${issue.path.replace(/^document\./, '')}`, issue.message);
            }
          } else {
            push(`${path}.document`, error instanceof Error ? error.message : String(error));
          }
        }

        if (
          revisionDocument &&
          typeof entry.revision === 'number' &&
          entry.revision !== revisionDocument.revision
        ) {
          push(`${path}.revision`, '必须与 document.revision 一致');
        }
        if (
          document &&
          typeof entry.revision === 'number' &&
          entry.revision > document.revision
        ) {
          push(`${path}.revision`, '不能高于当前 document.revision');
        }
        if (
          typeof entry.revision === 'number' &&
          typeof entry.savedAt === 'number' &&
          typeof entry.savedBy === 'string' &&
          entry.savedBy.trim() &&
          revisionDocument &&
          entry.revision > lastRevision
        ) {
          lastRevision = entry.revision;
          history.push({
            revision: entry.revision,
            document: revisionDocument,
            savedAt: entry.savedAt,
            savedBy: entry.savedBy.trim(),
            ...(typeof entry.note === 'string' ? { note: entry.note } : {}),
          });
        } else if (typeof entry.revision === 'number' && entry.revision <= lastRevision) {
          push(`${path}.revision`, 'history 必须按 revision 严格升序');
        }
      }
    }
  }

  if (lastVersionsValidShape) {
    const checkVersionMark = (id: string, version: number, path: string): void => {
      const mark = lastVersions[id];
      if (mark === undefined) {
        push(path, `lastVersions 缺少 "${id}" 的最高版本标记`);
      } else if (mark < version) {
        push(path, `lastVersions["${id}"]=${mark} 不能低于已分配版本 ${version}`);
      }
    };

    if (document) {
      checkVersionMark('default', document.default.version, 'lastVersions.default');
      for (const app of document.apps) {
        checkVersionMark(app.id, app.version, `lastVersions.${app.id}`);
      }
    }
    for (const entry of history) {
      checkVersionMark('default', entry.document.default.version, 'lastVersions.default');
      for (const app of entry.document.apps) {
        checkVersionMark(app.id, app.version, `lastVersions.${app.id}`);
      }
    }
  }

  if (issues.length > 0 || !document) {
    throw new CuProfileStoreError(`Profile 存储校验失败：\n${formatIssues(issues)}`);
  }

  return { schemaVersion: CU_PROFILE_SCHEMA_VERSION, document, history, lastVersions };
}

function clone<T>(value: T): T {
  return structuredClone(value);
}

/** 测试与无持久化场景用的内存存储；同样执行修订号 CAS。 */
export class MemoryCuProfileStore implements CuProfileStore {
  private snapshot: CuProfileStoreSnapshot | null;

  constructor(initial?: CuProfileStoreSnapshot | null) {
    this.snapshot = initial ? clone(initial) : null;
  }

  read(): CuProfileStoreSnapshot | null {
    return this.snapshot ? clone(this.snapshot) : null;
  }

  write(snapshot: CuProfileStoreSnapshot, options: CuProfileStoreWriteOptions): void {
    const actualRevision = this.snapshot?.document.revision ?? 0;
    if (actualRevision !== options.expectedRevision) {
      throw new CuProfileRevisionConflictError(options.expectedRevision, actualRevision);
    }
    this.snapshot = clone(snapshot);
  }
}

/**
 * JSON 文件存储。写入使用同目录临时文件 + rename，避免进程崩溃留下半个
 * JSON；路径由调用方决定，最终存储位置在 change 任务 1.4 定稿。
 */
export class JsonFileCuProfileStore implements CuProfileStore {
  constructor(readonly path: string) {
    if (!path.trim()) throw new TypeError('Profile 存储路径不能为空');
  }

  read(): CuProfileStoreSnapshot | null {
    if (!existsSync(this.path)) return null;
    let text: string;
    try {
      text = readFileSync(this.path, 'utf8');
    } catch (error) {
      throw new CuProfileStoreError(
        `无法读取 Profile 存储 ${this.path}：${error instanceof Error ? error.message : String(error)}`,
      );
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(text) as unknown;
    } catch (error) {
      throw new CuProfileStoreError(
        `Profile 存储 ${this.path} 不是合法 JSON：${error instanceof Error ? error.message : String(error)}`,
      );
    }
    return parseCuProfileStoreSnapshot(parsed);
  }

  write(snapshot: CuProfileStoreSnapshot, options: CuProfileStoreWriteOptions): void {
    // 先读取一次当前文件做跨进程 CAS；随后仍可能被其他进程抢占，最终
    // 存储位置实现时若需要严格串行化应改用文件锁/数据库事务。
    const current = this.read();
    const actualRevision = current?.document.revision ?? 0;
    if (actualRevision !== options.expectedRevision) {
      throw new CuProfileRevisionConflictError(options.expectedRevision, actualRevision);
    }

    const validated = parseCuProfileStoreSnapshot(snapshot);
    mkdirSync(dirname(this.path), { recursive: true });
    const tempPath = `${this.path}.${process.pid}.${randomBytes(6).toString('hex')}.tmp`;
    try {
      writeFileSync(tempPath, `${JSON.stringify(validated, null, 2)}\n`, { mode: 0o600 });
      renameSync(tempPath, this.path);
    } catch (error) {
      try {
        unlinkSync(tempPath);
      } catch {
        /* 清理尽力而为 */
      }
      throw new CuProfileStoreError(
        `无法写入 Profile 存储 ${this.path}：${error instanceof Error ? error.message : String(error)}`,
      );
    }
  }
}

/** 常用初始值：当前文档 + 历史 + 自动收集的版本高位标记。 */
export function createCuProfileStoreSnapshot(
  document: CuProfileDocument,
  history: CuProfileRevision[] = [],
  lastVersions: Record<string, number> = collectCuProfileVersions(document, history),
): CuProfileStoreSnapshot {
  return {
    schemaVersion: CU_PROFILE_SCHEMA_VERSION,
    document,
    history,
    lastVersions,
  };
}
