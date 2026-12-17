import { spawn, spawnSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { accessSync, constants, existsSync, mkdirSync, readFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { delimiter, dirname, join, resolve } from 'node:path';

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
  error?: { message?: string; reason?: string; component?: string } | null;
  [key: string]: unknown;
}

export interface ScreenRelayCapabilities {
  audio_info?: { error?: unknown };
  [key: string]: unknown;
}

const require_ = createRequire(import.meta.url);

function packageBinPath(packageJsonPath: string): string | null {
  try {
    const pkg = JSON.parse(readFileSync(packageJsonPath, 'utf8')) as { bin?: string | Record<string, string> };
    const bin = typeof pkg.bin === 'string' ? pkg.bin : pkg.bin?.['screen-relay'];
    if (!bin) return null;
    const entry = resolve(dirname(packageJsonPath), bin);
    accessSync(entry, constants.F_OK);
    return entry;
  } catch {
    return null;
  }
}

/** Windows npm puts package shims beside a global prefix and the actual JS bin under node_modules. */
export function resolveWindowsScreenRelayCli(prefixes: string[]): string | null {
  for (const prefix of prefixes) {
    const entry = packageBinPath(join(prefix, 'node_modules', 'screen-relay', 'package.json'));
    if (entry) return entry;
  }
  return null;
}

/** 依次尝试：SCREEN_RELAY_BIN -> 本包依赖 -> PATH。 */
export function resolveScreenRelayCli(): string {
  const explicit = process.env.SCREEN_RELAY_BIN;
  if (explicit) {
    accessSync(explicit, constants.X_OK);
    return explicit;
  }
  try {
    const pkgJsonPath = require_.resolve('screen-relay/package.json');
    const entry = packageBinPath(pkgJsonPath);
    if (entry) return entry;
  } catch { /* not installed as a dependency */ }

  const pathDirs = (process.env.PATH || '').split(delimiter).filter(Boolean);
  if (process.platform === 'win32') {
    const prefixes = [
      process.env.npm_config_prefix,
      process.env.NPM_CONFIG_PREFIX,
      process.env.APPDATA ? join(process.env.APPDATA, 'npm') : undefined,
      ...pathDirs,
      ...pathDirs.map((dir) => dirname(dir)),
    ].filter((value): value is string => Boolean(value));
    const entry = resolveWindowsScreenRelayCli([...new Set(prefixes)]);
    if (entry) return entry;
  } else {
    for (const dir of pathDirs) {
      const candidate = join(dir, 'screen-relay');
      try {
        accessSync(candidate, constants.X_OK);
        return candidate;
      } catch { /* keep looking */ }
    }
  }
  throw new Error(
    '找不到 screen-relay。请先安装: npm i -g screen-relay 或把它作为依赖安装；也可用 SCREEN_RELAY_BIN 指定路径。',
  );
}

export function runScreenRelay(args: string[], options: { timeoutMs?: number; cli?: string; env?: NodeJS.ProcessEnv } = {}): Promise<ScreenRelayRunResult> {
  const cli = options.cli ?? resolveScreenRelayCli();
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [cli, ...args], {
      stdio: ['ignore', 'pipe', 'pipe'],
      windowsHide: true,
      env: { ...process.env, ...options.env, NO_COLOR: '1' },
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

function windowsIdentity(): string | null {
  const result = spawnSync('whoami.exe', [], { encoding: 'utf8', windowsHide: true });
  const identity = result.status === 0 ? result.stdout.trim() : '';
  if (identity) return identity;
  const domain = process.env.USERDOMAIN?.trim();
  const username = process.env.USERNAME?.trim();
  return domain && username ? `${domain}\\${username}` : username || null;
}

function applyWindowsPrivateAcl(path: string, directory: boolean, identity: string): string | null {
  const rights = directory ? '(OI)(CI)(F)' : '(F)';
  const result = spawnSync('icacls.exe', [path, '/inheritance:r', '/grant:r', `${identity}:${rights}`], {
    encoding: 'utf8',
    windowsHide: true,
  });
  if (result.status === 0) return null;
  return `${result.stderr || result.stdout || 'icacls failed'}`.trim();
}

/** screen-relay rejects token files readable through inherited sandbox/group ACLs. */
export function repairWindowsScreenRelayAcl(): string | null {
  if (process.platform !== 'win32') return null;
  const identity = windowsIdentity();
  if (!identity) return '无法确定当前 Windows 用户';
  const stateDir = join(homedir(), '.local', 'state', 'screen-relay', 'default');
  try {
    mkdirSync(stateDir, { recursive: true });
    const directoryError = applyWindowsPrivateAcl(stateDir, true, identity);
    if (directoryError) return directoryError;
    const tokenPath = join(stateDir, 'token');
    if (existsSync(tokenPath)) return applyWindowsPrivateAcl(tokenPath, false, identity);
    return null;
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
}

/** Only disable audio automatically when Windows has no default playback endpoint. */
function windowsHasAudioEndpoint(): boolean | null {
  if (process.platform !== 'win32') return null;
  const script = [
    'try {',
    '  $enumerator = New-Object -ComObject MMDeviceEnumerator',
    '  $null = $enumerator.GetDefaultAudioEndpoint(0, 0)',
    '  [Console]::Write("yes")',
    '} catch {',
    '  [Console]::Write("no")',
    '}',
  ].join('; ');
  const result = spawnSync('powershell.exe', [
    '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', script,
  ], { encoding: 'utf8', windowsHide: true });
  if (result.status !== 0) return null;
  const value = result.stdout.trim().toLowerCase();
  return value === 'yes' ? true : value === 'no' ? false : null;
}

export function shouldDisableWindowsAudio(): boolean {
  if (process.platform !== 'win32' || process.env.SCREEN_RELAY_AUDIO_OUTPUT !== undefined) return false;
  return windowsHasAudioEndpoint() === false;
}

function defaultScreenRelayEnv(): NodeJS.ProcessEnv | undefined {
  return shouldDisableWindowsAudio() ? { SCREEN_RELAY_AUDIO_OUTPUT: 'off' } : undefined;
}

export async function screenRelayUp(args: string[], env?: NodeJS.ProcessEnv): Promise<ScreenRelayRunResult> {
  return runScreenRelay(['up', '-d', ...args], { timeoutMs: 180_000, env: env ?? defaultScreenRelayEnv() });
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

export async function screenRelayCapabilities(status: ScreenRelayStatus): Promise<ScreenRelayCapabilities | null> {
  if (!status.port) return null;
  const token = screenRelayToken(status);
  try {
    const response = await fetch(`http://127.0.0.1:${status.port}/capabilities`, {
      headers: token ? { Authorization: `Bearer ${token}` } : undefined,
      signal: AbortSignal.timeout(2_000),
    });
    if (!response.ok) return null;
    return await response.json() as ScreenRelayCapabilities;
  } catch {
    return null;
  }
}

export async function screenRelayHealthy(status: ScreenRelayStatus): Promise<boolean> {
  return (await screenRelayCapabilities(status)) !== null;
}
