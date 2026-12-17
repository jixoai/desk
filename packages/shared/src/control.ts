import type { ConnectionRecord } from './types.js';

export interface RosterMessage {
  type: 'roster';
  paused: boolean;
  pausedUntil: null;
  connections: ConnectionRecord[];
}

export interface CommandMessage {
  type: 'command';
  id: string;
  action: 'pause' | 'resume';
}

export interface CommandResult {
  type: 'command-result';
  id: string;
  ok: boolean;
  paused: boolean;
}

const validId = (value: unknown) => typeof value === 'string' && value.length > 0 && value.length <= 128;
const optionalString = (value: unknown, max: number) => value === null || (typeof value === 'string' && value.length <= max);

function validConnection(value: unknown): value is ConnectionRecord {
  if (!value || typeof value !== 'object') return false;
  const item = value as ConnectionRecord;
  return validId(item.id) && (item.role === 'viewer' || item.role === 'media') &&
    Array.isArray(item.transports) && item.transports.length > 0 && item.transports.length <= 2 &&
    item.transports.every(t => t === 'ws' || t === 'rtc') && new Set(item.transports).size === item.transports.length &&
    Number.isSafeInteger(item.openedAt) && item.openedAt > 0 && optionalString(item.ip, 128) &&
    optionalString(item.userAgent, 512) && optionalString(item.codec, 32);
}

/** Parse bounded agent control text. Unknown messages remain compatible with older relays. */
export function parseControl(text: string): RosterMessage | CommandMessage | CommandResult | null {
  if (text.length > 512 * 1024) return null;
  let data: any;
  try { data = JSON.parse(text); } catch { return null; }
  if (data?.type === 'command' && validId(data.id) && (data.action === 'pause' || data.action === 'resume')) return data;
  if (data?.type === 'command-result' && validId(data.id) && typeof data.ok === 'boolean' && typeof data.paused === 'boolean') return data;
  if (data?.type === 'roster' && typeof data.paused === 'boolean' && data.pausedUntil === null &&
      Array.isArray(data.connections) && data.connections.length <= 512 && data.connections.every(validConnection)) return data;
  return null;
}
