import { networkInterfaces, hostname } from 'node:os';
import { execFileSync } from 'node:child_process';
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { randomToken } from '@fde2e/desk-shared';
import type { Logger } from './log.js';
import { ensureEngine } from './engine.js';
import { startLocalProxy } from './local-proxy.js';
import { startRtcBridge } from './rtc.js';
import { isMac, stateDir } from './paths.js';

export interface LanOptions {
  port: number;
  proxyPort: number;
  bind: string;
  json: boolean;
  log: Logger;
}

function lanKey(): string {
  const dir = stateDir();
  const path = join(dir, 'lan.key');
  try {
    const existing = readFileSync(path, 'utf8').trim();
    if (existing.length >= 16) return existing;
  } catch { /* create */ }
  mkdirSync(dir, { recursive: true });
  const key = randomToken(18);
  writeFileSync(path, key + '\n', { mode: 0o600 });
  try { chmodSync(path, 0o600); } catch { /* best effort */ }
  return key;
}

function ipv4Addresses(): string[] {
  const out: string[] = [];
  for (const [name, addresses] of Object.entries(networkInterfaces())) {
    for (const address of addresses ?? []) {
      if (address.family !== 'IPv4' || address.internal) continue;
      if (name === 'utun' || name.startsWith('utun')) continue;
      out.push(address.address);
    }
  }
  return out;
}

function localHostName(): string | null {
  if (isMac) {
    try { return execFileSync('scutil', ['--get', 'LocalHostName'], { encoding: 'utf8' }).trim() || null; } catch { return null; }
  }
  const name = hostname().replace(/\.local$/i, '');
  return name || null;
}

export async function runLan(options: LanOptions, log: Logger): Promise<void> {
  const engine = await ensureEngine({ port: options.port }, log);
  const rtc = await startRtcBridge({ enginePort: engine.port, token: engine.token, log });
  if (options.proxyPort === options.port) throw new Error('--proxy-port 不能与 --port 相同');
  const key = lanKey();
  const ips = ipv4Addresses();
  const mdnshost = localHostName();
  const urls: string[] = [];
  for (const ip of ips) urls.push(`http://${ip}:${options.proxyPort}/?key=${key}`);
  if (mdnshost) urls.push(`http://${mdnshost}.local:${options.proxyPort}/?key=${key}`);

  const proxy = startLocalProxy({
    listenHost: options.bind,
    listenPort: options.proxyPort,
    enginePort: engine.port,
    rtcPort: rtc?.port,
    getEngineToken: () => engine.token,
    key,
    log,
  });

  if (options.json) {
    process.stdout.write(JSON.stringify({ port: engine.port, proxyPort: options.proxyPort, token: engine.token, key, urls }, null, 2) + '\n');
  } else {
    console.log('');
    console.log('  局域网直连已开启（保持此进程运行，Ctrl-C 结束）');
    console.log('');
    for (const url of urls) console.log(`    ${url}`);
    console.log('');
    console.log(`  engine:  http://127.0.0.1:${engine.port}（仅回环，token ${engine.token ? '已注入' : '不需要'}）`);
    if (isMac) console.log('  提示: macOS 需要在「系统设置 > 隐私与安全性」授予启动本命令的终端 App 屏幕录制与辅助功能权限。');
    console.log('');
  }

  await new Promise<void>((resolve) => {
    const shutdown = () => { proxy.close(); rtc?.stop(); resolve(); };
    process.once('SIGINT', shutdown);
    process.once('SIGTERM', shutdown);
  });
}
