import { spawn } from 'node:child_process';
import { accessSync, constants } from 'node:fs';
import net from 'node:net';
import { delimiter, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { cuStateDir } from './cu.js';
import type { Logger } from './log.js';

/** desk-rtc 是 Go 写的 WebRTC 桥；它只监听回环，由隧道把 /__rtc/* 转发进来。 */
export interface RtcBridge {
  port: number;
  stop: () => void;
  /** 桥在做任何正常停止之外消失时的回调；隧道仍指向它的端口，调用方应结束本次运行。 */
  onExit?: (code: number | null) => void;
}

const HEALTH_TIMEOUT_MS = 6000;

/**
 * 依次尝试：DESK_RTC_BIN -> 当前平台包内二进制 -> 仓库 go/bin -> PATH。
 *
 * 顺序是有约束的，不能随意调整：安装后的 CLI 常是指向发布目录的软链，
 * 这时 go/bin 会解析回仓库里给本地开发用的那份构建，可能是任意旧版本。
 * 打包产物必须排在它前面，否则新参数会让旧二进制直接退出。
 *
 * here 可注入：测试要构造两种布局的冲突，而不是依赖本文件所在位置。
 */
export function resolveBridgeBinary(
  here: string = fileURLToPath(new URL('.', import.meta.url)),
): string | null {
  const candidates: string[] = [];
  const executable = process.platform === 'win32' ? 'desk-rtc.exe' : 'desk-rtc';
  if (process.env.DESK_RTC_BIN) candidates.push(process.env.DESK_RTC_BIN);
  // 打包产物优先。安装后的 CLI 常常是指向发布目录的软链，此时 go/bin 会解析回仓库里
  // 那份给本地开发用的构建——它可能停在任意旧版本（比如不认识新加的 --platform），
  // 于是桥启动即退、静默回退 WebSocket，表现为「WebRTC 永远建不起来」。
  candidates.push(resolve(here, `../bin/${process.platform}-${process.arch}/${executable}`));
  // 源码布局（packages/agent/src）与打包布局（release/dist）距仓库根的层数不同，
  // 两种深度都要试，否则开发时永远找不到 go/bin/desk-rtc，只能退回 WebSocket。
  candidates.push(resolve(here, `../../../go/bin/${executable}`));
  candidates.push(resolve(here, `../../go/bin/${executable}`));
  for (const dir of (process.env.PATH || '').split(delimiter)) {
    if (dir) candidates.push(join(dir, executable));
  }
  for (const candidate of candidates) {
    try {
      accessSync(candidate, process.platform === 'win32' ? constants.F_OK : constants.X_OK);
      return candidate;
    } catch { /* keep looking */ }
  }
  return null;
}

function freePort(): Promise<number> {
  return new Promise((resolvePort, reject) => {
    const server = net.createServer();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const address = server.address();
      const port = typeof address === 'object' && address ? address.port : 0;
      server.close(() => resolvePort(port));
    });
  });
}

async function waitHealthy(port: number): Promise<boolean> {
  const deadline = Date.now() + HEALTH_TIMEOUT_MS;
  while (Date.now() < deadline) {
    try {
      const response = await fetch(`http://127.0.0.1:${port}/healthz`, { signal: AbortSignal.timeout(800) });
      if (response.ok) return true;
    } catch { /* not up yet */ }
    await new Promise((r) => setTimeout(r, 150));
  }
  return false;
}

/**
 * 启动 WebRTC 桥。失败时返回 null，viewer 自动回退到 WebSocket 串流。
 * 桥依赖 engine 的端口与 token，所以必须在 engine 就绪后调用。
 */
/** Public STUN used by default so hole punching can work across NATs. */
const DEFAULT_STUN_SERVERS = 'stun:stun.cloudflare.com:3478,stun:stun.l.google.com:19302';

export interface RtcArgsOptions {
  enginePort: number;
  token: string | null;
  tokenFile?: string | null;
  listen: string;
  platform: string;
  /**
   * Desk state root shared with desk-cu. The bridge writes the remote input
   * claim under <stateDir>/cu/remote-viewer.json so desk-cu aborts AI before a
   * remote viewer injects input.
   */
  stateDir: string;
  stunServers?: string;
  turnServer?: string;
}

/**
 * Build the desk-rtc argv. Extracted so the --state-dir wiring is testable
 * without spawning the bridge.
 */
export function buildRtcArgs(options: RtcArgsOptions): string[] {
  const args = [
    '--engine-port', String(options.enginePort),
    '--listen', options.listen,
    '--platform', options.platform,
    '--state-dir', options.stateDir,
  ];
  if (options.token) args.push('--token', options.token);
  if (options.tokenFile) args.push('--token-file', options.tokenFile);
  // Without STUN the bridge only gathers host candidates on private addresses, which a
  // browser on another network can never reach. Public STUN lets both sides learn their
  // NAT mapping so ICE can punch a direct path; DESK_STUN_SERVERS overrides the list and an
  // empty value disables it.
  const stun = options.stunServers ?? DEFAULT_STUN_SERVERS;
  for (const server of stun.split(',')) {
    if (server.trim()) args.push('--ice-server', server.trim());
  }
  if (options.turnServer?.trim()) args.push('--ice-server', options.turnServer.trim());
  return args;
}

export async function startRtcBridge(options: {
  enginePort: number;
  token: string | null;
  /** Read for every engine connection: the engine rotates it when it restarts. */
  tokenFile?: string | null;
  log: Logger;
}): Promise<RtcBridge | null> {
  const binary = resolveBridgeBinary();
  if (!binary) {
    options.log.warn('未找到 desk-rtc，实时画面将使用 WebSocket 模式');
    return null;
  }

  const port = await freePort();
  const args = buildRtcArgs({
    enginePort: options.enginePort,
    token: options.token,
    tokenFile: options.tokenFile,
    listen: `127.0.0.1:${port}`,
    platform: process.platform,
    // The bridge and desk-cu must agree on the claim path; route both through
    // the same resolver instead of each inventing a default.
    stateDir: cuStateDir(),
    stunServers: process.env.DESK_STUN_SERVERS ?? DEFAULT_STUN_SERVERS,
    turnServer: process.env.DESK_TURN_SERVER,
  });

  // stdin stays an open pipe for the bridge's parent-death watchdog: closing it (or the
  // agent dying) makes the bridge exit instead of lingering as an orphan.
  const child = spawn(binary, args, { stdio: ['pipe', 'pipe', 'pipe'], windowsHide: true });
  child.stderr?.on('data', (chunk: Buffer) => options.log.debug(`desk-rtc: ${chunk.toString().trim()}`));
  child.stdout?.on('data', (chunk: Buffer) => options.log.debug(`desk-rtc: ${chunk.toString().trim()}`));

  if (!(await waitHealthy(port))) {
    child.kill('SIGTERM');
    options.log.warn(`desk-rtc 启动失败（${binary}），回退 WebSocket 模式`);
    return null;
  }

  let stopped = false;
  // 进程退出时兜底关桥：正常路径会显式 stop()，但未捕获异常、别处提前 process.exit()
  // 这类退出不会走到那里，留下的桥就成了孤儿。SIGKILL 拦不住，那种情况由桥侧的
  // stdin EOF 兜底（已实测有效）。
  const killOnExit = () => {
    if (!stopped) child.kill('SIGTERM');
  };
  process.once('exit', killOnExit);

  const bridge: RtcBridge = {
    port,
    stop: () => {
      if (stopped) return;
      stopped = true;
      process.off('exit', killOnExit);
      child.kill('SIGTERM');
    },
  };
  child.once('exit', (code) => {
    if (stopped) return;
    options.log.warn(`desk-rtc 已退出 (code ${code})`);
    bridge.onExit?.(code);
  });

  return bridge;
}
