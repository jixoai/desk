import { spawn } from 'node:child_process';
import { createRequire } from 'node:module';
import { accessSync, constants, readFileSync } from 'node:fs';
import { delimiter, join } from 'node:path';

export interface ScreenRelayRunResult {
  code: number | null;
  stdout: string;
  stderr: string;
}

export interface ScreenRelayStatus {
  name?: string;
  state?: string;
  url?: string;
  localUrl?: string;
  port?: number;
  bind?: string;
  tokenFile?: string;
  backend?: string;
  resolution?: string | null;
  error?: { message?: string; reason?: string } | null;
  [key: string]: unknown;
}

const require_ = createRequire(import.meta.url);

/** 依次尝试：SCREEN_RELAY_BIN -> 本包依赖 -> PATH。 */
export function resolveScreenRelayCli(): string {
  const explicit = process.env.SCREEN_RELAY_BIN;
  if (explicit) {
    accessSync(explicit, constants.X_OK);
    return explicit;
  }
  try {
    const pkgJsonPath = require_.resolve('screen-relay/package.json');
    const pkg = JSON.parse(readFileSync(pkgJsonPath, 'utf8')) as { bin?: string | Record<string, string> };
    const bin = typeof pkg.bin === 'string' ? pkg.bin : pkg.bin?.['screen-relay'];
    if (bin) return join(pkgJsonPath, '..', bin);
  } catch { /* not installed as a dependency */ }
  for (const dir of (process.env.PATH || '').split(delimiter)) {
    if (!dir) continue;
    const candidate = join(dir, 'screen-relay');
    try {
      accessSync(candidate, constants.X_OK);
      return candidate;
    } catch { /* keep looking */ }
  }
  throw new Error(
    '找不到 screen-relay。请先安装: npm i -g screen-relay 或把它作为依赖安装；也可用 SCREEN_RELAY_BIN 指定路径。',
  );
}

export function runScreenRelay(args: string[], options: { timeoutMs?: number; cli?: string } = {}): Promise<ScreenRelayRunResult> {
  const cli = options.cli ?? resolveScreenRelayCli();
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [cli, ...args], {
      stdio: ['ignore', 'pipe', 'pipe'],
      env: { ...process.env, NO_COLOR: '1' },
    });
    let stdout = '';
    let stderr = '';
    const timer = setTimeout(() => { child.kill('SIGKILL'); }, options.timeoutMs ?? 120_000);
    child.stdout.on('data', (d: Buffer) => { stdout += d.toString('utf8'); });
    child.stderr.on('data', (d: Buffer) => { stderr += d.toString('utf8'); });
    child.on('error', (err) => { clearTimeout(timer); reject(err); });
    child.on('close', (code) => { clearTimeout(timer); resolve({ code, stdout, stderr }); });
  });
}

function parseJson<T>(text: string): T | null {
  const start = text.indexOf('{');
  const end = text.lastIndexOf('}');
  if (start === -1 || end === -1 || end < start) return null;
  try { return JSON.parse(text.slice(start, end + 1)) as T; } catch { return null; }
}

/** status --json 的真实形状是 { session: {...} }，这里展开成扁平对象。 */
function normalizeStatus(raw: unknown): ScreenRelayStatus | null {
  if (!raw || typeof raw !== 'object') return null;
  const record = raw as Record<string, unknown>;
  const nested = record.session;
  const session = nested && typeof nested === 'object' ? (nested as Record<string, unknown>) : null;
  if (!session) {
    // 无会话时可能只给 {state:'stopped'}；也可能没有任何可用字段
    if (typeof record.state === 'string') return record as ScreenRelayStatus;
    return null;
  }
  const logs = typeof session.logs === 'string' ? session.logs : undefined;
  const tokenFile = typeof session.tokenFile === 'string'
    ? session.tokenFile
    : logs ? join(logs, 'token') : undefined;
  return {
    ...session,
    state: typeof session.state === 'string' ? session.state : session.running === true ? 'ready' : 'stopped',
    tokenFile,
  } as ScreenRelayStatus;
}

export async function screenRelayStatus(): Promise<ScreenRelayStatus | null> {
  try {
    const result = await runScreenRelay(['status', '--json'], { timeoutMs: 30_000 });
    return normalizeStatus(parseJson<unknown>(result.stdout) ?? parseJson<unknown>(result.stderr));
  } catch {
    return null;
  }
}

/** 只有 engine 仍绑在回环、端口一致、没有 --public 覆盖时才能复用。 */
export function isLoopbackSession(status: ScreenRelayStatus | null, port: number): boolean {
  if (!status || status.state !== 'ready' || status.port !== port) return false;
  const bind = status.bind;
  if (bind && bind !== '127.0.0.1' && bind !== 'localhost' && bind !== '::1') return false;
  if (status.url && status.localUrl && status.url !== status.localUrl) return false;
  return true;
}

export function screenRelayToken(status: ScreenRelayStatus | null): string | null {
  const file = status?.tokenFile;
  if (!file) return null;
  try {
    const token = readFileSync(file, 'utf8').trim();
    return token || null;
  } catch { return null; }
}

export async function screenRelayUp(args: string[]): Promise<ScreenRelayRunResult> {
  return runScreenRelay(['up', '-d', ...args], { timeoutMs: 180_000 });
}

export async function screenRelayDown(): Promise<void> {
  try { await runScreenRelay(['down'], { timeoutMs: 30_000 }); } catch { /* ignore */ }
}

export async function waitForReady(timeoutMs = 60_000): Promise<ScreenRelayStatus | null> {
  const deadline = Date.now() + timeoutMs;
  let last: ScreenRelayStatus | null = null;
  while (Date.now() < deadline) {
    last = await screenRelayStatus();
    if (last?.state === 'ready') return last;
    if (last?.state === 'failed') return last;
    await new Promise((resolve) => setTimeout(resolve, 800));
  }
  return last;
}
