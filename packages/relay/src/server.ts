import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http';
import type { Socket } from 'node:net';
import { WebSocketServer, type WebSocket } from 'ws';
import { routeByHost } from './config.js';
import { createContext, type RelayContext } from './context.js';
import { handleApi } from './api.js';
import { serveWeb } from './web.js';
import { handleViewerHttp, handleViewerUpgrade } from './viewer.js';
import { DeviceTunnel } from './tunnel.js';
import type { Logger } from './log.js';
import { parseControl } from '@fde2e/desk-shared';

export interface Relay {
  server: Server;
  ctx: RelayContext;
  close(): Promise<void>;
}

function plain(res: ServerResponse, status: number, message: string): void {
  res.writeHead(status, { 'content-type': 'text/plain; charset=utf-8', 'cache-control': 'no-store' });
  res.end(message);
}

export function createRelay(ctx: RelayContext, log: Logger): Relay {
  const wss = new WebSocketServer({ noServer: true, perMessageDeflate: false, maxPayload: 64 * 1024 * 1024 });

  const server = createServer((req, res) => { void handleRequest(req, res); });
  server.timeout = 0;
  server.headersTimeout = 30_000;
  server.requestTimeout = 0;
  server.keepAliveTimeout = 5_000;

  async function handleRequest(req: IncomingMessage, res: ServerResponse): Promise<void> {
    try {
      const url = new URL(req.url ?? '/', `http://${req.headers.host ?? 'localhost'}`);
      const route = routeByHost(ctx.config, req.headers.host);
      if (route.kind === 'app') {
        if (url.pathname.startsWith('/api/')) {
          if (await handleApi(ctx, req, res, url)) return;
          return;
        }
        serveWeb(ctx.config, url.pathname, res);
        return;
      }
      if (route.kind === 'viewer') {
        handleViewerHttp(ctx, route.slug, req, res, url);
        return;
      }
      plain(res, 404, `unknown host: ${req.headers.host ?? '-'}`);
    } catch (error) {
      log.error(`request failed: ${(error as Error).message}`);
      if (!res.headersSent) plain(res, 500, 'Internal Server Error');
      else res.destroy();
    }
  }

  function attachAgent(req: IncomingMessage, socket: Socket, head: Buffer): void {
    const authorization = req.headers.authorization ?? '';
    const token = authorization.startsWith('Bearer ') ? authorization.slice('Bearer '.length).trim() : '';
    const device = token ? ctx.store.findDeviceByToken(token) : undefined;
    if (!device) {
      socket.write('HTTP/1.1 401 Unauthorized\r\nconnection: close\r\ncontent-length: 0\r\n\r\n');
      socket.destroy();
      return;
    }
    wss.handleUpgrade(req, socket, head, (ws: WebSocket) => {
      const tunnel = new DeviceTunnel(device, ws, log, (hello) => {
        // 老 agent 只报 agentVersion，没有 kernel：保留已有值，不要用 undefined 覆盖。
        const patch: Parameters<typeof ctx.store.updateDevice>[1] = {
          hostname: hello.hostname,
          platform: hello.platform,
          arch: hello.arch,
        };
        if (hello.kernel) patch.kernel = hello.kernel;
        ctx.store.updateDevice(device.id, patch);
      }, (text) => {
        const message = parseControl(text);
        if (!message || ctx.tunnels.get(device.id) !== tunnel) return;
        if (message.type === 'roster') ctx.rosters.set(device.id, { connections: message.connections, paused: message.paused, updatedAt: Date.now() });
        if (message.type === 'command-result') {
          const pending = ctx.commands.get(message.id);
          if (pending?.deviceId === device.id) {
            clearTimeout(pending.timer);
            ctx.commands.delete(message.id);
            const roster = ctx.rosters.get(device.id);
            if (roster) roster.paused = message.paused;
            pending.resolve({ ok: message.ok, paused: message.paused });
          }
        }
      });
      const clearDeviceState = () => {
        ctx.rosters.delete(device.id);
        for (const [id, pending] of ctx.commands) {
          if (pending.deviceId !== device.id) continue;
          clearTimeout(pending.timer);
          ctx.commands.delete(id);
          pending.resolve(null);
        }
      };
      clearDeviceState();
      ctx.tunnels.register(tunnel);
      tunnel.start();
      ctx.store.updateDevice(device.id, { lastSeenAt: Date.now() });
      const heartbeat = setInterval(() => {
        if (!tunnel.alive) { clearInterval(heartbeat); return; }
        ctx.store.updateDevice(device.id, { lastSeenAt: Date.now() });
      }, 60_000);
      ws.on('close', () => {
        if (ctx.tunnels.get(device.id) === tunnel) clearDeviceState();
        clearInterval(heartbeat);
        ctx.tunnels.unregister(tunnel);
        ctx.store.updateDevice(device.id, { lastSeenAt: Date.now() });
      });
    });
  }

  server.on('upgrade', (req: IncomingMessage, socket: Socket, head: Buffer) => {
    try {
      const url = new URL(req.url ?? '/', 'http://localhost');
      const route = routeByHost(ctx.config, req.headers.host);
      if (route.kind === 'app' && url.pathname === '/agent') { attachAgent(req, socket, head); return; }
      if (route.kind === 'viewer') { handleViewerUpgrade(ctx, route.slug, req, socket, head); return; }
      socket.write('HTTP/1.1 404 Not Found\r\nconnection: close\r\ncontent-length: 0\r\n\r\n');
      socket.destroy();
    } catch (error) {
      log.warn(`upgrade failed: ${(error as Error).message}`);
      socket.destroy();
    }
  });

  return {
    server,
    ctx,
    async close() {
      for (const deviceId of ctx.tunnels.onlineIds()) ctx.tunnels.get(deviceId)?.terminate();
      wss.close();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    },
  };
}

export { createContext };
