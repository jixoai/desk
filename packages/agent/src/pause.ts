import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { stateDir } from './paths.js';

/** 暂停态文件。放 stateDir 下，与 pid/log 同域，重启后能读回。 */
function pausePath(): string {
  return join(stateDir(), 'reconnect-paused.json');
}

export interface PauseState {
  paused: boolean;
  /** 何时被暂停（ISO 时间），仅供展示与排障。 */
  since: string | null;
}

const ACTIVE: PauseState = { paused: false, since: null };

/**
 * 读暂停态。
 *
 * 解析失败一律按「未暂停」处理：宁可放行一次重连，也不要因为一个坏文件把设备
 * 永久锁在暂停里——那种状态下用户没有任何入口能恢复。
 */
export function readPauseState(): PauseState {
  try {
    const parsed: unknown = JSON.parse(readFileSync(pausePath(), 'utf8'));
    if (parsed !== null && typeof parsed === 'object' && (parsed as { paused?: unknown }).paused === true) {
      const since = (parsed as { since?: unknown }).since;
      return { paused: true, since: typeof since === 'string' ? since : null };
    }
    return { ...ACTIVE };
  } catch {
    return { ...ACTIVE };
  }
}

/** 写暂停态；返回实际写入的状态。 */
export function writePauseState(paused: boolean): PauseState {
  const state: PauseState = paused ? { paused: true, since: new Date().toISOString() } : { ...ACTIVE };
  try {
    mkdirSync(stateDir(), { recursive: true });
    writeFileSync(pausePath(), JSON.stringify(state));
  } catch {
    // 落盘失败不该让控制动作失效：内存态仍然生效，只是重启后不再保持。
  }
  return state;
}
