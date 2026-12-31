import { networkInterfaces, hostname } from 'node:os';
import { execFileSync } from 'node:child_process';
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { randomToken } from '@fde2e/desk-shared';
import type { Logger } from './log.js';
import { ensureEngine } from './engine.js';
import { engineTokenFromFile } from './engine-control.js';
import { startLocalProxy } from './local-proxy.js';
import { startRtcBridge } from './rtc.js';
import { isMac, stateDir } from './paths.js';
import { readPauseState } from './pause.js';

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
  // 必须把 tokenFile 交给桥：引擎重启会轮换 token，而桥是长期存活的。只传启动那一刻的
  // token，引擎一重启桥就会被拒（日志里是 User code denied connection），表现为画面还能
  // 走 WebSocket、但永远建立不了 WebRTC。桥会优先读这个文件，从而跟着轮换走。
  const rtc = await startRtcBridge({
    enginePort: engine.port,
    token: engine.token,
    tokenFile: engine.status.tokenFile,
    log,
  });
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
    // 每次都重读 token 文件，而不是复用启动时的快照：引擎一旦重启就会轮换 token，
    // 代理若继续注入旧值，每个请求都会被引擎拒绝——现象是画面停在 ws-connecting，
    // 连 WebSocket 流都拿不到，看起来像服务坏了。
    getEngineToken: () => engineTokenFromFile(engine.status.tokenFile) ?? engine.token,
    key,
    getPaused: () => readPauseState().paused,
    log,
  });

  // 代理绑定可能失败（端口被占用）。必须先确认它真的在监听，再对外宣布访问地址：
  // 否则命令会打印一组打不开的 URL，然后卡在最后那个等待 SIGINT 的 Promise 里永不退出，
  // 期间一直握着已经启动的 WebRTC 桥——外部看到的就是一个来历不明的孤儿桥。
  try {
    await proxy.listening;
  } catch (error) {
    rtc?.stop();
    throw new Error('局域网代理无法监听 ' + options.bind + ':' + options.proxyPort + '：' + (error as Error).message);
  }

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
