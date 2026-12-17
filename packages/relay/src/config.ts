import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { isIP } from 'node:net';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { DEFAULT_RESERVED_SLUGS, hashPassword, hostnameFromHostHeader, randomToken } from '@fde2e/desk-shared';
import { packageVersion } from './version.js';

export interface RelayConfig {
  version: string;
  port: number;
  host: string;
  dataDir: string;
  /** 形如 https://desk.fde2e.com（无尾斜杠） */
  appOrigin: string;
  appHost: string;
  /** 设备 viewer 的父域，如 fde2e.com -> <slug>.fde2e.com */
  viewerDomain: string;
  viewerScheme: 'http' | 'https';
  /** 非 443 端口时形如 :8443，否则空串 */
  viewerPortSuffix: string;
  /** 除 appHost 外，还视为控制面的 Host（如内网 IP、调试别名）。 */
  extraAppHosts: ReadonlySet<string>;
  /** 若非空，则把 viewer 的 server_name 片段写到该路径（供宿主机 nginx 同步）。 */
  serverNamesPath: string;
  cookieSecret: string;
  /** 启动时用 ADMIN_PASSWORD（或首次生成）算好的 scrypt 摘要 */
  adminPasswordHash: string;
  reservedSlugs: ReadonlySet<string>;
  webDir: string;
}

function envInt(env: NodeJS.ProcessEnv, name: string, fallback: number): number {
  const raw = env[name];
  if (!raw) return fallback;
  const value = Number(raw);
  if (!Number.isFinite(value) || value <= 0) throw new Error(`${name} 必须是正整数`);
  return value;
}

function normalizeOrigin(input: string): string {
  const url = new URL(input);
  if (url.protocol !== 'http:' && url.protocol !== 'https:') throw new Error('APP_ORIGIN 必须是 http(s)');
  url.pathname = url.pathname.replace(/\/+$/, '');
  url.search = '';
  url.hash = '';
  return url.toString().replace(/\/$/, '');
}

/** 从 device 模块位置推断构建产物里的 web 目录。 */
function defaultWebDir(): string {
  const here = dirname(fileURLToPath(import.meta.url));
  const candidates = [join(here, 'web'), join(here, '..', '..', 'web', 'dist')];
  for (const candidate of candidates) {
    if (existsSync(join(candidate, 'index.html'))) return candidate;
  }
  return candidates[0]!;
}

function deriveViewerDomain(appHost: string): string {
  const host = hostnameFromHostHeader(appHost);
  if (host === 'localhost' || host.endsWith('.localhost') || isIP(host.replace(/^\[|\]$/g, ''))) return 'localhost';
  const labels = host.split('.');
  if (labels.length <= 2) return labels.join('.');
  return labels.slice(1).join('.');
}

/** 首次启动时生成管理员密码，落盘到 DATA_DIR/initial-password.txt。 */
function resolveAdminPassword(env: NodeJS.ProcessEnv, dataDir: string): string {
  const fromEnv = env.ADMIN_PASSWORD;
  if (fromEnv && fromEnv.trim()) return fromEnv.trim();
  mkdirSync(dataDir, { recursive: true });
  const passwordFile = join(dataDir, 'initial-password.txt');
  if (existsSync(passwordFile)) {
    const saved = readFileSync(passwordFile, 'utf8').trim();
    if (saved) return saved;
  }
  const generated = randomToken(12).replace(/[-_]/g, '').slice(0, 16);
  writeFileSync(passwordFile, generated + '\n', { mode: 0o600 });
  process.stderr.write(`\n[desk-relay] 未设置 ADMIN_PASSWORD，已生成初始密码: ${generated}\n` +
    `[desk-relay] 已保存到 ${passwordFile}（登录后可忽略，或设置 ADMIN_PASSWORD 环境变量覆盖）\n\n`);
  return generated;
}

function resolveCookieSecret(env: NodeJS.ProcessEnv, dataDir: string): string {
  const fromEnv = env.COOKIE_SECRET;
  if (fromEnv && fromEnv.length >= 16) return fromEnv;
  mkdirSync(dataDir, { recursive: true });
  const secretFile = join(dataDir, 'cookie-secret');
  if (existsSync(secretFile)) {
    const saved = readFileSync(secretFile, 'utf8').trim();
    if (saved) return saved;
  }
  const secret = randomToken(32);
  writeFileSync(secretFile, secret + '\n', { mode: 0o600 });
  return secret;
}

export function loadConfig(env: NodeJS.ProcessEnv = process.env): RelayConfig {
  const port = envInt(env, 'PORT', 18080);
  const host = env.HOST || '0.0.0.0';
  const dataDir = env.DATA_DIR || join(process.cwd(), 'data');
  const appOrigin = normalizeOrigin(env.APP_ORIGIN || `http://localhost:${port}`);
  const appUrl = new URL(appOrigin);
  const viewerScheme = appUrl.protocol === 'https:' ? 'https' : 'http';
  const viewerDomain = (env.VIEWER_DOMAIN || deriveViewerDomain(appUrl.host)).toLowerCase().replace(/^\./, '');
  const viewerPortSuffix = appUrl.port && appUrl.port !== '443' && appUrl.port !== '80' ? `:${appUrl.port}` : '';
  const extraAppHosts = new Set(
    (env.EXTRA_APP_HOSTS || '').split(',').map((value) => hostnameFromHostHeader(value)).filter(Boolean),
  );
  const reserved = new Set(DEFAULT_RESERVED_SLUGS);
  for (const extra of (env.RESERVED_SLUGS || '').split(',')) {
    const slug = extra.trim().toLowerCase();
    if (slug) reserved.add(slug);
  }
  return {
    version: packageVersion(),
    port,
    host,
    dataDir,
    appOrigin,
    appHost: appUrl.host.toLowerCase(),
    viewerDomain,
    viewerScheme,
    viewerPortSuffix,
    extraAppHosts,
    serverNamesPath: env.NGINX_SERVER_NAMES || '',
    cookieSecret: resolveCookieSecret(env, dataDir),
    adminPasswordHash: hashPassword(resolveAdminPassword(env, dataDir)),
    reservedSlugs: reserved,
    webDir: env.WEB_DIR || defaultWebDir(),
  };
}

/** 由 slug 计算 viewer 的完整 origin。 */
export function viewerHost(config: RelayConfig, slug: string): string {
  return `${config.viewerScheme}://${slug}.${config.viewerDomain}${config.viewerPortSuffix}`;
}

/** 把请求 Host 解析成 { kind: 'app' | 'viewer', slug? }。 */
export function routeByHost(config: RelayConfig, hostHeader: string | undefined): { kind: 'app' } | { kind: 'viewer'; slug: string } | { kind: 'unknown' } {
  const host = hostnameFromHostHeader(hostHeader);
  if (!host) return { kind: 'unknown' };
  // Host 头不含端口，但 appHost 可能含端口；比较时都剥掉端口
  const appHostname = hostnameFromHostHeader(config.appHost);
  if (host === appHostname || config.extraAppHosts.has(host)) return { kind: 'app' };
  const suffix = `.${config.viewerDomain}`;
  if (host.endsWith(suffix)) {
    const slug = host.slice(0, -suffix.length);
    if (/^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$/.test(slug)) return { kind: 'viewer', slug };
  }
  return { kind: 'unknown' };
}
