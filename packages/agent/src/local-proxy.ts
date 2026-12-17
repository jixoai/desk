import net from 'node:net';
import { isForcedRetry, stripRoutingQuery } from './tunnel.js';
import { BRAND } from '@fde2e/desk-shared';
import type { Logger } from './log.js';
import { rewriteRequestHead } from './rewrite.js';

export interface LocalProxyOptions {
  listenHost: string;
  listenPort: number;
  enginePort: number;
  /** desk-rtc 监听端口；/__rtc/* 转发到这里。 */
  rtcPort?: number;
  getEngineToken: () => string | null;
  /** 局域网访问密钥：通过 ?key= 换取 cookie。 */
  key: string;
  getPaused?: () => boolean;
  log: Logger;
}

export interface LocalProxy {
  /** 实际监听的端口。 */
  readonly port: number;
  /** 停止接受新连接并释放端口。 */
  close: () => void;
  /**
   * 监听成功时 resolve，端口被占用等绑定失败时 reject。
   *
   * 绑定错误是异步事件。以前这里只打一行日志就把 server 返回给调用方，调用方以为代理
   * 已经可用，继续打印访问地址、然后永远等下去：进程不退出，还握着已经启动的 WebRTC 桥。
   * 从外面看就是「桥泄漏成孤儿」，实际是父进程卡死不退。
   */
  readonly listening: Promise<void>;
}

const HEAD_LIMIT = 64 * 1024;
const COOKIE_NAME = 'gd_lan';

function findHeadEnd(buf: Buffer): number {
  return buf.indexOf('\r\n\r\n');
}

function headerValue(head: string, name: string): string | null {
  for (const line of head.split('\r\n')) {
    const idx = line.indexOf(':');
    if (idx === -1) continue;
    if (line.slice(0, idx).trim().toLowerCase() === name) return line.slice(idx + 1).trim();
  }
  return null;
}

function hasValidCookie(head: string, key: string): boolean {
  const cookie = headerValue(head, 'cookie');
  if (!cookie) return false;
  for (const part of cookie.split(';')) {
    const [name, ...rest] = part.trim().split('=');
    if (name === COOKIE_NAME && rest.join('=') === key) return true;
  }
  return false;
}

function unauthorized(): Buffer {
  const body = `<!doctype html><meta charset="utf-8"><title>${BRAND}</title>` +
    '<body style="font:14px/1.6 system-ui;padding:48px;max-width:520px;margin:auto">' +
    '<h1 style="font-size:18px">需要访问密钥</h1>' +
    '<p style="color:#555">请使用 <code>desk lan</code> 打印的完整链接（包含 <code>?key=</code>）。</p></body>';
  return Buffer.from('HTTP/1.1 401 Unauthorized\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: ' + Buffer.byteLength(body) + '\r\nConnection: close\r\n\r\n' + body, 'utf8');
}

function redirectWithCookie(key: string): Buffer {
  return Buffer.from(`HTTP/1.1 302 Found\r\nLocation: /\r\nSet-Cookie: ${COOKIE_NAME}=${key}; Path=/; HttpOnly; SameSite=Lax; Max-Age=86400\r\nContent-Length: 0\r\nConnection: close\r\n\r\n`, 'utf8');
}

/**
 * 局域网直连代理。
 *
 * engine 只认回环 Host，因此不能直接 --bind 0.0.0.0 给别的机器用（会 403）。
 * 这个代理监听局域网地址，做三件事：cookie 鉴权、Host 改写成回环、注入 engine token。
 */
export function startLocalProxy(options: LocalProxyOptions): LocalProxy {
  const { log } = options;
  const server = net.createServer((client) => {
    let head = Buffer.alloc(0);
    const onData = (chunk: Buffer) => {
      head = Buffer.concat([head, chunk]);
      const end = findHeadEnd(head);
      if (end === -1) {
        if (head.length > HEAD_LIMIT) client.destroy();
        return;
      }
      client.off('data', onData);
      const headText = head.subarray(0, end).toString('latin1');
      // `end` points at the CRLFCRLF terminator; skip it so the request body is
      // not prefixed with a second empty line pair.
      const rest = head.subarray(end + 4);
      const [requestLine = ''] = headText.split('\r\n');
      const [method = 'GET', target = '/'] = requestLine.split(' ');

      // ?key= 换 cookie
      try {
        const url = new URL(target, 'http://local');
        const key = url.searchParams.get('key');
        if (key) {
          if (key !== options.key) { client.end(unauthorized()); return; }
          client.end(redirectWithCookie(options.key));
          return;
        }
      } catch { /* ignore */ }

      if (!hasValidCookie(headText, options.key)) { client.end(unauthorized()); return; }

      const targetPath = (target.split('?')[0] ?? '/');
      if (targetPath === '/__desk/state') {
        const body = Buffer.from(JSON.stringify({ paused: options.getPaused?.() === true, connections: 0 }));
        client.end(Buffer.concat([Buffer.from(`HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: ${body.length}\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n`), body]));
        return;
      }
      if (targetPath === '/__rtc/sessions') {
        client.end('HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n');
        return;
      }
      if (options.getPaused?.() && (targetPath === '/stream' || targetPath === '/__rtc/offer') && !isForcedRetry(target)) {
        client.end('HTTP/1.1 409 Conflict\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n{"error":"reconnect_paused"}');
        return;
      }
      const useRtc = options.rtcPort !== undefined && targetPath.startsWith('/__rtc/');
      const upstreamPort = useRtc ? options.rtcPort! : options.enginePort;
      const requestHead = Buffer.from(headText + '\r\n\r\n', 'latin1');
      const rewritten = rewriteRequestHead(targetPath === '/stream' ? stripRoutingQuery(requestHead) : requestHead, {
        token: useRtc ? null : options.getEngineToken(),
        hostOverride: `127.0.0.1:${upstreamPort}`,
        stripOrigin: true,
        // Only the first HTTP head on this socket is routed. A reused socket would send
        // engine requests to the bridge or keep using an outdated engine credential.
        closeHttp: true,
      });
      const upstream = net.connect({ host: '127.0.0.1', port: upstreamPort }, () => {
        upstream.write(rewritten);
        if (rest.length) upstream.write(rest);
        client.pipe(upstream).pipe(client);
      });
      upstream.on('error', (error) => {
        log.debug(`local proxy upstream error: ${error.message}`);
        if (!client.destroyed) client.end('HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n');
      });
      client.on('error', () => upstream.destroy());
      upstream.on('close', () => { if (!client.destroyed) client.destroy(); });
      client.on('close', () => upstream.destroy());
      void method;
    };
    client.on('data', onData);
    client.on('error', () => {});
  });
  const listening = new Promise<void>((resolve, reject) => {
    server.once('listening', () => resolve());
    server.once('error', reject);
  });
  // 开始服务之后的运行时错误不应该让进程崩溃，也不再走上面那个一次性 reject。
  void listening
    .then(() => server.on('error', (error) => log.error(`局域网代理错误: ${error.message}`)))
    .catch(() => {});
  server.listen(options.listenPort, options.listenHost);
  return { port: options.listenPort, close: () => server.close(), listening };
}
