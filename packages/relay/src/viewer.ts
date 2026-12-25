import type { IncomingMessage, ServerResponse } from 'node:http';
import {
  buildCookie, parseCookies, VIEW_COOKIE, VIEW_COOKIE_TTL_MS, verifyViewerCookie, verifyViewerTicket, viewerCookieValue,
} from './auth.js';
import type { RelayContext } from './context.js';

function htmlPage(status: number, title: string, message: string, link?: { href: string; label: string }): { status: number; body: string } {
  const anchor = link ? `<p><a href="${link.href}">${link.label}</a></p>` : '';
  return {
    status,
    body: `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">` +
      `<title>${title}</title><body style="font:15px/1.7 system-ui,-apple-system,'PingFang SC',sans-serif;max-width:560px;margin:15vh auto;padding:0 24px;color:#111;background:#fff">` +
      `<h1 style="font-size:20px;margin:0 0 12px">${title}</h1><p style="color:#555;margin:0 0 16px">${message}</p>${anchor}</body>`,
  };
}

function sendPage(res: ServerResponse, page: { status: number; body: string }, extraHeaders: Record<string, string> = {}): void {
  res.writeHead(page.status, {
    'content-type': 'text/html; charset=utf-8',
    'cache-control': 'no-store',
    'x-frame-options': 'DENY',
    ...extraHeaders,
  });
  res.end(page.body);
}

function cookieOptions(ctx: RelayContext) {
  return { secure: ctx.config.viewerScheme === 'https', maxAge: VIEW_COOKIE_TTL_MS };
}

function viewerClientIp(req: IncomingMessage): string {
  const forwarded = req.headers['x-forwarded-for'];
  if (typeof forwarded === 'string' && forwarded) return forwarded.split(',')[0]!.trim();
  return req.socket.remoteAddress ?? 'unknown';
}

/** 构造转发给 agent 的原始请求头。 */
export function buildRawHead(req: IncomingMessage, options: { keepUpgrade: boolean; contentLength?: number }): Buffer {
  const strip = new Set(['connection', 'keep-alive', 'proxy-connection', 'te']);
  strip.add('x-desk-client-ip');
  strip.add('x-desk-client-user-agent');
  strip.add('x-desk-viewer-id');
  if (!options.keepUpgrade) {
    strip.add('upgrade');
    strip.add('transfer-encoding');
  }
  if (options.contentLength !== undefined) strip.add('content-length');
  const lines: string[] = [`${req.method} ${req.url} HTTP/1.1`];
  for (let i = 0; i < req.rawHeaders.length; i += 2) {
    const name = req.rawHeaders[i]!;
    const value = req.rawHeaders[i + 1]!;
    if (strip.has(name.toLowerCase())) continue;
    lines.push(`${name}: ${value}`);
  }
  // WS 握手必须保留 Upgrade 语义；普通 HTTP 一律短连接，简化 stream 生命周期。
  if (options.contentLength !== undefined) lines.push(`Content-Length: ${options.contentLength}`);
  lines.push(`X-Desk-Client-IP: ${viewerClientIp(req)}`);
  if (req.headers['user-agent']) lines.push(`X-Desk-Client-User-Agent: ${req.headers['user-agent']}`);
  const viewerId = new URL(req.url ?? '/', 'http://localhost').searchParams.get('viewer');
  if (viewerId && /^[A-Za-z0-9_-]{12,64}$/.test(viewerId)) lines.push(`X-Desk-Viewer-ID: ${viewerId}`);
  lines.push(options.keepUpgrade ? 'Connection: Upgrade' : 'Connection: close');
  return Buffer.from(lines.join('\r\n') + '\r\n\r\n', 'latin1');
}

/**
 * viewer 域下的所有流量：鉴权（cookie）后把原始字节隧道给设备。
 */
export function handleViewerHttp(ctx: RelayContext, slug: string, req: IncomingMessage, res: ServerResponse, url: URL): void {
  const device = ctx.store.findDeviceBySlug(slug);
  if (!device) {
    sendPage(res, htmlPage(404, '设备不存在', `没有找到 ${slug} 对应的设备，可能在控制台已被删除。`));
    return;
  }

  if (url.pathname === '/__auth') {
    const ticket = url.searchParams.get('t') ?? '';
    const deviceId = verifyViewerTicket(ctx.config.cookieSecret, ticket);
    if (deviceId !== device.id) {
      sendPage(res, htmlPage(401, '链接无效或已过期', '请回到控制台重新点击「控制」。'));
      return;
    }
    const cookie = buildCookie(VIEW_COOKIE, viewerCookieValue(ctx.config.cookieSecret, device.id), cookieOptions(ctx));
    const viewer = url.searchParams.get('viewer') ?? '';
    const redirectParams = new URLSearchParams();
    if (/^[A-Za-z0-9_-]{12,64}$/.test(viewer)) redirectParams.set('viewer', viewer);
    const codec = url.searchParams.get('codec') ?? '';
    if (['h264', 'hevc', 'h265', 'av1'].includes(codec)) redirectParams.set('codec', codec);
    if (url.searchParams.get('view') === 'watch' || url.searchParams.get('readonly') === '1' || url.searchParams.get('scope') === 'watch') {
      redirectParams.set('view', 'watch');
    }
    const suffix = redirectParams.size ? `?${redirectParams}` : '';
    res.writeHead(302, { location: '/__rtc/viewer' + suffix, 'set-cookie': cookie, 'cache-control': 'no-store' });
    res.end();
    return;
  }

  const cookies = parseCookies(req.headers.cookie);
  if (!verifyViewerCookie(ctx.config.cookieSecret, device.id, cookies[VIEW_COOKIE])) {
    sendPage(res, htmlPage(401, '需要鉴权', '这个页面只能在登录控制台后通过「控制」按钮打开，链接会过期。', { href: ctx.config.appOrigin, label: '打开控制台' }));
    return;
  }

  const tunnel = ctx.tunnels.get(device.id);
  if (!tunnel || !tunnel.alive) {
    sendPage(res, htmlPage(503, '设备离线', `${device.name} 当前不在线。请在设备上运行 desk up 或 desk service install。`, { href: ctx.config.appOrigin, label: '打开控制台' }));
    return;
  }

  const socket = req.socket;
  socket.setTimeout(0);
  socket.setNoDelay(true);
  ctx.log.debug(`viewer ${slug} ${req.method} ${req.url}`);
  forwardHttpRequest(tunnel, req, socket, (outcome) => {
    if (outcome === 'offline') sendPage(res, htmlPage(503, '设备离线', '设备连接刚刚断开，请稍后重试。'));
    else if (outcome === 'too_large') sendPage(res, htmlPage(413, '请求过大', '这个请求太大，无法通过隧道转发。'));
  });
}

/** What the relay can do with a plain HTTP request body. */
export type ForwardOutcome = 'ok' | 'offline' | 'too_large';

/** Upper bound on a buffered request body; the viewer only carries small API payloads. */
const BUFFERED_BODY_LIMIT = 4 * 1024 * 1024;

/** The tunnel operations a plain HTTP request needs; narrow so tests can fake it. */
export interface HttpForwardSink {
  openStream(head: Buffer, socket: import('node:net').Socket, options?: { readSocket?: boolean }): number | null;
  sendData(streamId: number, payload: Buffer): void;
  endStream(streamId: number): void;
}

/**
 * Forwards one plain HTTP request into a tunnel stream.
 *
 * Node hands us bodies already de-chunked, so a request that arrived chunked has no usable
 * content-length. Passing such a head on makes the upstream parser believe there is no body
 * and read the payload as the next request line, so the body is collected first and the frame
 * normalized to one content-length. The request is fed from the parsed IncomingMessage only;
 * reading the raw socket as well would forward every body twice.
 */
export function forwardHttpRequest(
  sink: HttpForwardSink,
  req: IncomingMessage,
  socket: import('node:net').Socket,
  onOutcome: (outcome: ForwardOutcome) => void,
): void {
  if (req.headers['content-length'] !== undefined) {
    const streamId = sink.openStream(buildRawHead(req, { keepUpgrade: false }), socket, { readSocket: false });
    if (streamId === null) { onOutcome('offline'); return; }
    req.on('data', (chunk: Buffer) => sink.sendData(streamId, chunk));
    // The request is never half-closed here: the engine aborts a response body when its
    // peer shuts down the write side, so closing after the head truncates every page.
    onOutcome('ok');
    return;
  }

  const chunks: Buffer[] = [];
  let size = 0;
  let overflow = false;
  let finished = false;
  const finish = () => {
    if (finished || overflow) return;
    finished = true;
    const body = Buffer.concat(chunks);
    const streamId = sink.openStream(
      buildRawHead(req, { keepUpgrade: false, contentLength: body.length }),
      socket,
      { readSocket: false },
    );
    if (streamId === null) { onOutcome('offline'); return; }
    if (body.length) sink.sendData(streamId, body);
    onOutcome('ok');
  };
  req.on('data', (chunk: Buffer) => {
    if (overflow || finished) return;
    size += chunk.length;
    if (size > BUFFERED_BODY_LIMIT) { overflow = true; onOutcome('too_large'); return; }
    chunks.push(chunk);
  });
  req.on('end', finish);
  // A bodyless request can already be complete when this handler runs and then never emits
  // end again; waiting for it would hang every GET through the tunnel.
  if (req.readableEnded) finish();
}

/** viewer 域下的 WebSocket 升级：鉴权后原样转发握手，然后双向裸管道。 */
export function handleViewerUpgrade(ctx: RelayContext, slug: string, req: IncomingMessage, socket: import('node:net').Socket, head: Buffer): void {
  const reject = (status: string, message: string) => {
    socket.write(`HTTP/1.1 ${status}\r\ncontent-type: text/plain; charset=utf-8\r\ncontent-length: ${Buffer.byteLength(message)}\r\nconnection: close\r\n\r\n${message}`);
    socket.destroy();
  };
  const device = ctx.store.findDeviceBySlug(slug);
  if (!device) { reject('404 Not Found', 'device not found'); return; }
  const cookies = parseCookies(req.headers.cookie);
  if (!verifyViewerCookie(ctx.config.cookieSecret, device.id, cookies[VIEW_COOKIE])) { reject('401 Unauthorized', 'unauthorized'); return; }
  const origin = req.headers.origin;
  if (origin && origin !== `${ctx.config.viewerScheme}://${slug}.${ctx.config.viewerDomain}${ctx.config.viewerPortSuffix}`) {
    reject('403 Forbidden', 'cross-origin websocket rejected'); return;
  }
  const tunnel = ctx.tunnels.get(device.id);
  if (!tunnel || !tunnel.alive) { reject('503 Service Unavailable', 'device offline'); return; }

  socket.setTimeout(0);
  socket.setNoDelay(true);
  const streamId = tunnel.openStream(buildRawHead(req, { keepUpgrade: true }), socket);
  if (streamId === null) { reject('503 Service Unavailable', 'device offline'); return; }
  if (head.length > 0) tunnel.sendData(streamId, head);
}
