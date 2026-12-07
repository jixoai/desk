import { createHash, createHmac, randomBytes, scryptSync, timingSafeEqual } from 'node:crypto';

export function randomToken(bytes = 32): string {
  return randomBytes(bytes).toString('base64url');
}

export function sha256hex(input: string): string {
  return createHash('sha256').update(input).digest('hex');
}

/** HMAC 签名（base64url，无填充），用于 cookie / viewer ticket。 */
export function hmacSign(secret: string, data: string): string {
  return createHmac('sha256', secret).update(data).digest('base64url');
}

export function hmacVerify(secret: string, data: string, signature: string): boolean {
  const expected = Buffer.from(hmacSign(secret, data));
  const actual = Buffer.from(signature);
  return expected.length === actual.length && timingSafeEqual(expected, actual);
}

export function safeEqual(a: string, b: string): boolean {
  const ba = Buffer.from(a);
  const bb = Buffer.from(b);
  return ba.length === bb.length && timingSafeEqual(ba, bb);
}

export function nowMs(): number { return Date.now(); }

const CROCKFORD = '0123456789ABCDEFGHJKMNPQRSTVWXYZ';

/** 一次性注册码：10 位 Crockford Base32，约 50 bit 熵。 */
export function randomCode(length = 10): string {
  const bytes = randomBytes(length);
  let out = '';
  for (let i = 0; i < length; i++) out += CROCKFORD[bytes[i]! % 32];
  return out;
}

/** 去掉分隔符并统一大小写，便于用户手抄。 */
export function normalizeCode(input: string): string {
  return input.trim().toUpperCase().replace(/[^0-9A-Z]/g, '').replace(/O/g, '0').replace(/[IL]/g, '1');
}

export function formatCode(code: string): string {
  const c = normalizeCode(code);
  return c.length > 5 ? `${c.slice(0, 5)}-${c.slice(5)}` : c;
}

/** 把任意名称变成 DNS 标签安全片段。 */
export function slugify(input: string, maxLength = 24): string {
  const ascii = input
    .normalize('NFKD')
    .replace(/[\u0300-\u036f]/g, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '');
  return (ascii || 'device').slice(0, maxLength).replace(/^-+|-+$/g, '') || 'device';
}

/** 生成唯一 slug：<name>-<4 位随机>；避开保留名。 */
export function makeSlug(name: string, taken: ReadonlySet<string>, reserved: ReadonlySet<string> = new Set()): string {
  const base = slugify(name);
  for (let i = 0; i < 100; i++) {
    const suffix = randomBytes(3).toString('hex').slice(0, 4);
    const candidate = `${base}-${suffix}`.slice(0, 40).replace(/-+$/g, '');
    if (!taken.has(candidate) && !reserved.has(candidate)) return candidate;
  }
  return `device-${Date.now().toString(36)}`;
}

/** 密码摘要：scrypt$<salt>$<hash>。 */
export function hashPassword(password: string): string {
  const salt = randomBytes(16);
  const hash = scryptSync(password, salt, 64);
  return `scrypt$${salt.toString('hex')}$${hash.toString('hex')}`;
}

export function verifyPassword(password: string, stored: string): boolean {
  const [scheme, saltHex, hashHex] = stored.split('$');
  if (scheme !== 'scrypt' || !saltHex || !hashHex) return false;
  const expected = Buffer.from(hashHex, 'hex');
  const actual = scryptSync(password, Buffer.from(saltHex, 'hex'), expected.length);
  return timingSafeEqual(expected, actual);
}

/** 从 Host 头里取纯主机名（小写，去端口）。 */
export function hostnameFromHostHeader(hostHeader: string | undefined): string {
  if (!hostHeader) return '';
  const host = hostHeader.trim().toLowerCase();
  if (host.startsWith('[')) {
    const end = host.indexOf(']');
    return end === -1 ? host : host.slice(0, end + 1);
  }
  const colon = host.indexOf(':');
  return colon === -1 ? host : host.slice(0, colon);
}

export function hostFromOrigin(origin: string): string {
  try { return new URL(origin).host.toLowerCase(); } catch { return ''; }
}

export function isValidSlug(slug: string): boolean {
  return /^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$/.test(slug);
}

export const DEFAULT_RESERVED_SLUGS: readonly string[] = [
  'www', 'api', 'app', 'apps', 'admin', 'mail', 'smtp', 'imap', 'pop', 'ns', 'ns1', 'ns2', 'dns',
  'ftp', 'sftp', 'ssh', 'vpn', 'cdn', 'static', 'assets', 'img', 'images', 'media', 'video', 'file',
  'files', 'download', 'upload', 'dev', 'staging', 'test', 'beta', 'status', 'health', 'monitor',
  'grafana', 'prometheus', 'git', 'gitlab', 'github', 'registry', 'docker', 'auth', 'login', 'sso',
  'account', 'user', 'support', 'help', 'docs', 'blog', 'news', 'about', 'contact', 'devices',
  'device', 'desk', 'relay', 'agent', 'screen', 'screen-relay', 'x', 'xmt', 'iweb',
  'hive', 'omni', 'console', 'echo', 'livekit', 'frps', 'fde2e',
  'ml', 'ai', 'llm', 'chat', 'r', 'r2', 's', 's3', 'c', 't', 'm', 'w', 'e',
];
