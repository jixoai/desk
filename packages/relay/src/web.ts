import { createReadStream, existsSync, statSync } from 'node:fs';
import { extname, join, normalize, resolve } from 'node:path';
import type { IncomingMessage, ServerResponse } from 'node:http';
import type { RelayConfig } from './config.js';

const MIME: Record<string, string> = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.webp': 'image/webp',
  '.ico': 'image/x-icon',
  '.woff2': 'font/woff2',
  '.txt': 'text/plain; charset=utf-8',
  '.map': 'application/json; charset=utf-8',
};

function sendFile(config: RelayConfig, res: ServerResponse, filePath: string, cache: string): void {
  const stat = statSync(filePath);
  res.writeHead(200, {
    'content-type': MIME[extname(filePath).toLowerCase()] ?? 'application/octet-stream',
    'content-length': stat.size,
    'cache-control': cache,
    'x-content-type-options': 'nosniff',
  });
  createReadStream(filePath).pipe(res);
}

function notFound(res: ServerResponse): void {
  res.writeHead(404, { 'content-type': 'text/plain; charset=utf-8' });
  res.end('Not Found');
}

/** 托管 packages/web 的构建产物，未知路径回退到 index.html（SPA）。 */
export function serveWeb(config: RelayConfig, pathname: string, res: ServerResponse): boolean {
  if (!existsSync(join(config.webDir, 'index.html'))) {
    res.writeHead(503, { 'content-type': 'text/plain; charset=utf-8' });
    res.end('Web UI 未构建。先运行 pnpm --filter @gaubee/devices-web build');
    return true;
  }
  const decoded = decodeURIComponent(pathname);
  if (decoded.startsWith('/assets/')) {
    const filePath = resolve(join(config.webDir, normalize(decoded)));
    if (!filePath.startsWith(resolve(config.webDir))) { notFound(res); return true; }
    if (!existsSync(filePath) || !statSync(filePath).isFile()) { notFound(res); return true; }
    sendFile(config, res, filePath, 'public, max-age=31536000, immutable');
    return true;
  }
  if (decoded === '/' || decoded === '/index.html' || !extname(decoded)) {
    sendFile(config, res, join(config.webDir, 'index.html'), 'no-cache');
    return true;
  }
  const filePath = resolve(join(config.webDir, normalize(decoded)));
  if (filePath.startsWith(resolve(config.webDir)) && existsSync(filePath) && statSync(filePath).isFile()) {
    sendFile(config, res, filePath, 'no-cache');
    return true;
  }
  notFound(res);
  return true;
}

export type { IncomingMessage };
