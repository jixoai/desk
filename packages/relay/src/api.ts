import type { IncomingMessage, ServerResponse } from 'node:http';
import type { PublicDevice, EnrollRequest, EnrollResponse } from '@fde2e/desk-shared';
import { formatCode, randomToken, verifyPassword } from '@fde2e/desk-shared';
import { viewerHost } from './config.js';
import {
  buildCookie, clearCookie, parseCookies, SESSION_COOKIE, signSession, signViewerTicket, verifySession,
} from './auth.js';
import type { RelayContext } from './context.js';
import { writeServerNames } from './nginx.js';

const MAX_BODY = 64 * 1024;

function sendJson(res: ServerResponse, status: number, body: unknown, headers: Record<string, string | string[]> = {}): void {
  const payload = JSON.stringify(body);
  res.writeHead(status, {
    'content-type': 'application/json; charset=utf-8',
    'content-length': Buffer.byteLength(payload),
    'cache-control': 'no-store',
    ...headers,
  });
  res.end(payload);
}

async function readJson<T>(req: IncomingMessage): Promise<T | null> {
  let size = 0;
  const chunks: Buffer[] = [];
  for await (const chunk of req) {
    const buffer = chunk as Buffer;
    size += buffer.length;
    if (size > MAX_BODY) return null;
    chunks.push(buffer);
  }
  if (chunks.length === 0) return null;
  try { return JSON.parse(Buffer.concat(chunks).toString('utf8')) as T; } catch { return null; }
}

function isAuthed(ctx: RelayContext, req: IncomingMessage): boolean {
  const cookies = parseCookies(req.headers.cookie);
  return verifySession(ctx.config.cookieSecret, cookies[SESSION_COOKIE]);
}

function clientIp(req: IncomingMessage): string {
  const forwarded = req.headers['x-forwarded-for'];
  if (typeof forwarded === 'string' && forwarded) return forwarded.split(',')[0]!.trim();
  return req.socket.remoteAddress ?? 'unknown';
}

function sameOrigin(ctx: RelayContext, req: IncomingMessage): boolean {
  const origin = req.headers.origin;
  if (!origin) return true; // curl / CLI / server-to-server
  return origin === ctx.config.appOrigin;
}

export function publicDevice(ctx: RelayContext, deviceId: string): PublicDevice | null {
  const device = ctx.store.findDeviceById(deviceId);
  if (!device) return null;
  const latest = ctx.rosters.get(device.id);
  const roster = latest && Date.now() - latest.updatedAt < 10_000 ? latest : null;
  if (!roster && latest) ctx.rosters.delete(device.id);
  return {
    id: device.id,
    name: device.name,
    slug: device.slug,
    platform: device.platform,
    arch: device.arch,
    hostname: device.hostname,
    online: ctx.tunnels.isOnline(device.id),
    lastSeenAt: device.lastSeenAt,
    createdAt: device.createdAt,
    viewerHost: viewerHost(ctx.config, device.slug),
    // 设备从没上报过内核版本时为 null：控制台要显示"未知"，而不是编一个默认值。
    kernel: device.kernel ?? null,
    rosterAvailable: Boolean(roster),
    connections: roster?.connections ?? [],
    paused: roster?.paused ?? false,
  };
}

function sessionCookie(ctx: RelayContext): string {
  return buildCookie(SESSION_COOKIE, signSession(ctx.config.cookieSecret), {
    secure: ctx.config.viewerScheme === 'https',
    maxAge: 30 * 24 * 60 * 60 * 1000,
  });
}

/** 处理 /api/*；返回 true 表示已处理。 */
export async function handleApi(ctx: RelayContext, req: IncomingMessage, res: ServerResponse, url: URL): Promise<boolean> {
  const path = url.pathname;
  const method = (req.method ?? 'GET').toUpperCase();

  if (path === '/api/health' && method === 'GET') {
    sendJson(res, 200, { ok: true, version: ctx.config.version, name: 'desk-relay' });
    return true;
  }

  if (path === '/api/login' && method === 'POST') {
    const ip = clientIp(req);
    if (!ctx.limiter.allow(ip)) { sendJson(res, 429, { error: 'too_many_attempts', message: '尝试次数过多，15 分钟后再试' }); return true; }
    const body = await readJson<{ password?: string }>(req);
    if (!body?.password || !verifyPassword(body.password, ctx.config.adminPasswordHash)) {
      ctx.limiter.recordFailure(ip);
      sendJson(res, 401, { error: 'invalid_password', message: '密码错误' });
      return true;
    }
    ctx.limiter.reset(ip);
    sendJson(res, 204, null, { 'set-cookie': sessionCookie(ctx) });
    return true;
  }

  if (path === '/api/logout' && method === 'POST') {
    sendJson(res, 204, null, { 'set-cookie': clearCookie(SESSION_COOKIE) });
    return true;
  }

  if (path === '/api/me' && method === 'GET') {
    sendJson(res, 200, { authenticated: isAuthed(ctx, req) });
    return true;
  }

  // ---- 设备注册（设备端 agent 调用，无 cookie，靠一次性注册码）----
  if (path === '/api/devices/enroll' && method === 'POST') {
    const body = await readJson<EnrollRequest>(req);
    if (!body?.code) { sendJson(res, 400, { error: 'invalid_request', message: '缺少注册码' }); return true; }
    if (!sameOrigin(ctx, req)) { sendJson(res, 403, { error: 'forbidden' }); return true; }
    if (!ctx.store.consumeEnrollCode(body.code)) {
      sendJson(res, 400, { error: 'invalid_code', message: '注册码无效或已过期，请在控制台重新生成' });
      return true;
    }
    const token = randomToken(32);
    const device = ctx.store.createDevice({
      name: (body.name || '').trim().slice(0, 64),
      hostname: (body.hostname || '').slice(0, 128),
      platform: (body.platform || '').slice(0, 32),
      arch: (body.arch || '').slice(0, 32),
      token,
    });
    const response: EnrollResponse = {
      device: publicDevice(ctx, device.id)!,
      token,
      viewerHost: viewerHost(ctx.config, device.slug),
      serverUrl: ctx.config.appOrigin,
    };
    writeServerNames(ctx.config, ctx.store.devices());
    ctx.log.info(`新设备注册: ${device.name} (${device.slug}) from ${body.hostname ?? '?'}`);
    sendJson(res, 200, response);
    return true;
  }

  // ---- 以下全部需要管理员会话 ----
  if (!isAuthed(ctx, req)) { sendJson(res, 401, { error: 'unauthorized' }); return true; }
  if (method !== 'GET' && !sameOrigin(ctx, req)) { sendJson(res, 403, { error: 'forbidden', message: '跨站请求被拒绝' }); return true; }

  if (path === '/api/devices' && method === 'GET') {
    const devices = ctx.store.devices().map((device) => publicDevice(ctx, device.id)!).filter(Boolean);
    sendJson(res, 200, { devices });
    return true;
  }

  if (path === '/api/enroll-code' && method === 'POST') {
    const { code, expiresAt } = ctx.store.createEnrollCode();
    sendJson(res, 200, { code: formatCode(code), expiresAt });
    return true;
  }

  const deviceMatch = /^\/api\/devices\/([^/]+)(?:\/(open|connections\/command))?$/.exec(path);
  if (deviceMatch) {
    const deviceId = decodeURIComponent(deviceMatch[1]!);
    const device = ctx.store.findDeviceById(deviceId);
    if (!device) { sendJson(res, 404, { error: 'device_not_found' }); return true; }

    if (deviceMatch[2] && method !== 'POST') { sendJson(res, 405, { error: 'method_not_allowed' }); return true; }
    if (deviceMatch[2] === 'open' && method === 'POST') {
      if (!ctx.tunnels.isOnline(device.id)) { sendJson(res, 409, { error: 'device_offline', message: '设备离线' }); return true; }
      const { ticket } = signViewerTicket(ctx.config.cookieSecret, device.id);
      const viewerId = randomToken(18);
      const base = viewerHost(ctx.config, device.slug);
      sendJson(res, 200, { url: `${base}/__auth?t=${encodeURIComponent(ticket)}&viewer=${encodeURIComponent(viewerId)}`, viewerHost: base });
      return true;
    }

    if (deviceMatch[2] === 'connections/command' && method === 'POST') {
      const body = await readJson<{ action?: string }>(req);
      if (body?.action !== 'pause' && body?.action !== 'resume') { sendJson(res, 400, { error: 'invalid_action' }); return true; }
      const tunnel = ctx.tunnels.get(device.id);
      if (!tunnel?.alive) { sendJson(res, 409, { error: 'device_offline' }); return true; }
      const id = randomToken(18);
      const result = await new Promise<{ ok: boolean; paused: boolean } | null>((resolve) => {
        const timer = setTimeout(() => { ctx.commands.delete(id); resolve(null); }, 8000);
        ctx.commands.set(id, { deviceId: device.id, resolve, timer });
        if (!tunnel.sendControl({ type: 'command', id, action: body.action })) { clearTimeout(timer); ctx.commands.delete(id); resolve(null); }
      });
      if (!result && ctx.tunnels.get(device.id) !== tunnel) { sendJson(res, 409, { id, error: 'device_disconnected' }); return true; }
      if (!result) { sendJson(res, 504, { id, error: 'command_timeout' }); return true; }
      sendJson(res, result.ok ? 200 : 500, { id, ...result });
      return true;
    }

    if (method === 'PATCH') {
      const body = await readJson<{ name?: string }>(req);
      const name = (body?.name ?? '').trim();
      if (name.length < 1 || name.length > 64) { sendJson(res, 400, { error: 'invalid_name', message: '名称长度需在 1-64 之间' }); return true; }
      ctx.store.updateDevice(device.id, { name });
      sendJson(res, 200, { device: publicDevice(ctx, device.id) });
      return true;
    }

    if (method === 'DELETE') {
      const tunnel = ctx.tunnels.get(device.id);
      if (tunnel) tunnel.terminate();
      ctx.store.deleteDevice(device.id);
      writeServerNames(ctx.config, ctx.store.devices());
      sendJson(res, 204, null);
      return true;
    }
  }

  sendJson(res, 404, { error: 'not_found' });
  return true;
}
