import { hmacSign, hmacVerify, nowMs, sha256hex, randomToken } from '@gaubee/devices-shared';

const SESSION_TTL_MS = 30 * 24 * 60 * 60 * 1000;
const TICKET_TTL_MS = 60 * 1000;
const VIEW_COOKIE_TTL_MS = 12 * 60 * 60 * 1000;

export interface SessionPayload { sub: 'admin'; exp: number }

function b64url(input: string): string { return Buffer.from(input, 'utf8').toString('base64url'); }
function fromB64url(input: string): string | null {
  try { return Buffer.from(input, 'base64url').toString('utf8'); } catch { return null; }
}

export function signSession(secret: string): string {
  const payload: SessionPayload = { sub: 'admin', exp: nowMs() + SESSION_TTL_MS };
  const body = b64url(JSON.stringify(payload));
  return `${body}.${hmacSign(secret, body)}`;
}

export function verifySession(secret: string, cookieValue: string | undefined): boolean {
  if (!cookieValue) return false;
  const dot = cookieValue.lastIndexOf('.');
  if (dot <= 0) return false;
  const body = cookieValue.slice(0, dot);
  const signature = cookieValue.slice(dot + 1);
  if (!hmacVerify(secret, body, signature)) return false;
  const payload = JSON.parse(fromB64url(body) || 'null') as SessionPayload | null;
  return Boolean(payload && payload.sub === 'admin' && payload.exp > nowMs());
}

/** 一次性 viewer ticket：exp.sig */
export function signViewerTicket(secret: string, deviceId: string): { ticket: string; expiresAt: number } {
  const expiresAt = nowMs() + TICKET_TTL_MS;
  const body = `${deviceId}.${expiresAt}`;
  const signature = hmacSign(secret, `ticket:${body}`);
  return { ticket: `${Buffer.from(body, 'utf8').toString('base64url')}.${signature}`, expiresAt };
}

export function verifyViewerTicket(secret: string, ticket: string): string | null {
  const dot = ticket.lastIndexOf('.');
  if (dot <= 0) return null;
  const encoded = ticket.slice(0, dot);
  const signature = ticket.slice(dot + 1);
  const body = fromB64url(encoded);
  if (!body) return null;
  if (!hmacVerify(secret, `ticket:${body}`, signature)) return null;
  const [deviceId, expiresRaw] = body.split('.');
  const expiresAt = Number(expiresRaw);
  if (!deviceId || !Number.isFinite(expiresAt) || expiresAt < nowMs()) return null;
  return deviceId;
}

export function viewerCookieValue(secret: string, deviceId: string): string {
  return `${deviceId}.${hmacSign(secret, `view:${deviceId}`)}`;
}

export function verifyViewerCookie(secret: string, deviceId: string, value: string | undefined): boolean {
  if (!value) return false;
  const dot = value.lastIndexOf('.');
  if (dot <= 0) return false;
  if (value.slice(0, dot) !== deviceId) return false;
  return hmacVerify(secret, `view:${deviceId}`, value.slice(dot + 1));
}

export function parseCookies(header: string | undefined): Record<string, string> {
  const out: Record<string, string> = {};
  if (!header) return out;
  for (const part of header.split(';')) {
    const eq = part.indexOf('=');
    if (eq <= 0) continue;
    const name = part.slice(0, eq).trim();
    const value = part.slice(eq + 1).trim();
    if (name) out[name] = decodeURIComponent(value);
  }
  return out;
}

export interface CookieOptions { maxAge?: number; secure?: boolean; httpOnly?: boolean; sameSite?: string; path?: string }

export function buildCookie(name: string, value: string, options: CookieOptions = {}): string {
  const parts = [`${name}=${encodeURIComponent(value)}`];
  parts.push(`Path=${options.path ?? '/'}`);
  if (options.maxAge !== undefined) parts.push(`Max-Age=${Math.floor(options.maxAge / 1000)}`);
  if (options.httpOnly !== false) parts.push('HttpOnly');
  parts.push(`SameSite=${options.sameSite ?? 'Lax'}`);
  if (options.secure) parts.push('Secure');
  return parts.join('; ');
}

export function clearCookie(name: string): string {
  return `${name}=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax`;
}

export const SESSION_COOKIE = 'gd_session';
export const VIEW_COOKIE = 'gd_view';
export { SESSION_TTL_MS, VIEW_COOKIE_TTL_MS, TICKET_TTL_MS };

/** 简单登录限速：同一 IP 15 分钟内最多 10 次失败。 */
export class LoginLimiter {
  private readonly attempts = new Map<string, number[]>();

  allow(ip: string): boolean {
    const now = nowMs();
    const list = (this.attempts.get(ip) ?? []).filter((time) => now - time < 15 * 60 * 1000);
    this.attempts.set(ip, list);
    return list.length < 10;
  }

  recordFailure(ip: string): void {
    const list = this.attempts.get(ip) ?? [];
    list.push(nowMs());
    this.attempts.set(ip, list);
  }

  reset(ip: string): void { this.attempts.delete(ip); }
}

export { sha256hex, randomToken };
